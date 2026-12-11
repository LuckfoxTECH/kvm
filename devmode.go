package kvm

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

// Developer mode is the only way to reach /bin/sh over the terminal channel and
// the pprof metrics endpoints, so turning it on costs a full password + second
// factor check even though the caller is already logged in. The check hands out
// a short lived ticket that the setDevModeState RPC has to present, so a stolen
// session cookie alone is not enough to open a shell.
//
// The ticket only exists in memory: a device restart drops every unlock and, as
// a second layer, the devmode marker file is removed at startup.
const devUnlockTTL = 15 * time.Minute

// devUnlockTicket is one successful verification. Tickets are tied to the
// session that asked for them, so a ticket cannot be lifted from one login and
// replayed from another.
type devUnlockTicket struct {
	session     string
	expires     time.Time
	totpEnabled bool
	totpSecret  string
}

var (
	devUnlockMu      sync.Mutex
	devUnlockTickets = make(map[string]devUnlockTicket)
	devModeMu        sync.Mutex
	devTerminals     = make(map[*terminalSession]struct{})
)

// issueDevUnlockTicket mints a ticket under configLock and drops expired ones.
// Enrollment changes invalidate tickets verified against the old second factor.
func issueDevUnlockTicket(session string) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	ticket := hex.EncodeToString(raw)
	expires := time.Now().Add(devUnlockTTL)

	devUnlockMu.Lock()
	defer devUnlockMu.Unlock()
	now := time.Now()
	for key, entry := range devUnlockTickets {
		if now.After(entry.expires) || !validLocalSession(entry.session) {
			delete(devUnlockTickets, key)
		}
	}
	devUnlockTickets[ticket] = devUnlockTicket{
		session: session, expires: expires,
		totpEnabled: config.TotpEnabled, totpSecret: config.TotpSecret,
	}
	return ticket, expires, nil
}

// devUnlockTicketValid requires configLock and checks the ticket's owner,
// expiry and second-factor enrollment against the current authentication state.
func devUnlockTicketValid(ticket, session string) bool {
	if ticket == "" || session == "" {
		return false
	}
	devUnlockMu.Lock()
	defer devUnlockMu.Unlock()
	entry, ok := devUnlockTickets[ticket]
	if !ok {
		return false
	}
	if time.Now().After(entry.expires) || !validLocalSession(entry.session) ||
		entry.totpEnabled != config.TotpEnabled || entry.totpSecret != config.TotpSecret {
		delete(devUnlockTickets, ticket)
		return false
	}
	return entry.session == session
}

// looksLikeTotpCode mirrors the rule the login form applies: six digits is an
// authenticator code, everything else is treated as a recovery code.
func looksLikeTotpCode(code string) bool {
	code = strings.TrimSpace(code)
	if len(code) != totpDigits {
		return false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// devModeEnabled reports whether the developer mode marker file exists. A stat
// failure other than "missing" keeps the feature closed.
func devModeEnabled() bool {
	_, err := os.Stat(devModeFile)
	return err == nil
}

// disableDevModeOnStartup clears the developer mode marker on every boot. The
// shell and the pprof endpoints must never come back by themselves after a
// restart: whoever wants them has to pass the password + second factor check
// again.
func disableDevModeOnStartup() {
	if !devModeEnabled() {
		return
	}
	if err := writeDevModeState(false); err != nil {
		logger.Warn().Err(err).Msg("failed to clear developer mode on startup")
		return
	}
	logger.Info().Msg("developer mode cleared on startup")
}

// Admission and marker updates share a lock, so disabling also revokes terminals
// that were accepted just before the marker was removed.
func writeDevModeState(enabled bool) error {
	devModeMu.Lock()
	if enabled {
		defer devModeMu.Unlock()
		return os.WriteFile(devModeFile, []byte{}, 0644)
	}
	if err := os.Remove(devModeFile); err != nil && !os.IsNotExist(err) {
		devModeMu.Unlock()
		return err
	}
	terminals := make([]*terminalSession, 0, len(devTerminals))
	for terminal := range devTerminals {
		terminals = append(terminals, terminal)
	}
	devTerminals = make(map[*terminalSession]struct{})
	devModeMu.Unlock()

	// Closing channels may invoke callbacks that unregister the terminal.
	for _, terminal := range terminals {
		terminal.close()
	}
	return nil
}

// devModeRequiredMiddleware refuses the request with 404 when developer mode is
// off, so the endpoint does not advertise its existence.
func devModeRequiredMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !devModeEnabled() {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		c.Next()
	}
}

type devUnlockRequest struct {
	Password string `json:"password"`
	// Code carries the six digit authenticator code; anything else is treated as
	// a recovery code, exactly like the second login step.
	Code string `json:"code"`
}

// handleDevUnlock verifies the password and, when enrolled, the second factor.
// It deliberately reuses the login failure budgets: neither factor may be
// guessed faster here than at the login form.
func handleDevUnlock(c *gin.Context) {
	var req devUnlockRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if !lockLocalAuthConfig(c) {
		return
	}
	defer configLock.Unlock()

	if config.LocalAuthMode != "password" {
		// Without password protection there is nothing to verify and no limit to
		// enforce, so the caller is simply told it is unlocked.
		c.JSON(http.StatusOK, gin.H{"unlocked": true})
		return
	}

	ip := c.ClientIP()
	if !checkAuthRateLimit(c) {
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(config.HashedPassword), []byte(req.Password)); err != nil {
		RecordFailure(ip)
		RecordGlobalFailure()
		logger.Warn().Str("ip", ip).Str("remoteAddr", c.Request.RemoteAddr).Msg("developer mode unlock failed: invalid password")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid password"})
		return
	}

	if config.TotpEnabled {
		if req.Code == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Enter the code from your authenticator app"})
			return
		}

		backup := snapshotLocalAuth()
		verified := false
		if looksLikeTotpCode(req.Code) {
			if step, ok := verifyTOTP(config.TotpSecret, req.Code, config.TotpLastStep, time.Now()); ok {
				verified = true
				// Persist the consumed step, otherwise the same code could be
				// replayed for the rest of its window.
				config.TotpLastStep = step
			}
		} else if remaining, err := consumeRecoveryCode(config.TotpRecoveryCodes, req.Code); err == nil {
			verified = true
			config.TotpRecoveryCodes = remaining
		}

		if !verified {
			RecordFailure(ip)
			RecordGlobalFailure()
			logger.Warn().Str("ip", ip).Str("remoteAddr", c.Request.RemoteAddr).Msg("developer mode unlock failed: invalid second factor")
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid code"})
			return
		}
		if err := saveConfigLocked(); err != nil {
			backup.restore()
			logger.Error().Err(err).Msg("failed to persist consumed second factor")
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save configuration"})
			return
		}
	}

	RecordSuccess(ip)
	RecordGlobalSuccess()

	ticket, expires, err := issueDevUnlockTicket(cookieValue(c, localAuthCookieName(c.Request)))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create unlock ticket"})
		return
	}
	logger.Info().Str("ip", ip).Time("expiresAt", expires).Msg("developer mode unlocked")

	c.JSON(http.StatusOK, gin.H{
		"ticket":    ticket,
		"expiresAt": expires.Format(time.RFC3339),
	})
}
