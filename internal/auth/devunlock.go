// Developer mode: the only way to reach a shell over the terminal channel
// and the pprof endpoints, unlocked by a short lived ticket.

package auth

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

// devmode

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
)

// issueDevUnlockTicket mints a ticket under configLock and drops expired ones.
// Enrollment changes invalidate tickets verified against the old second factor.

func (a *Authenticator) IssueDevUnlockTicket(session string) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	ticket := hex.EncodeToString(raw)
	expires := time.Now().Add(devUnlockTTL)

	a.devUnlockMu.Lock()
	defer a.devUnlockMu.Unlock()
	now := time.Now()
	for key, entry := range a.devUnlockTickets {
		if now.After(entry.expires) || !a.ValidLocalSession(entry.session) {
			delete(a.devUnlockTickets, key)
		}
	}
	a.devUnlockTickets[ticket] = devUnlockTicket{
		session: session, expires: expires,
		totpEnabled: a.cfg.TotpEnabled(), totpSecret: a.cfg.TotpSecret(),
	}
	return ticket, expires, nil
}

// devUnlockTicketValid requires a.lock and checks the ticket's owner,
// expiry and second-factor enrollment against the current authentication state.

func (a *Authenticator) DevUnlockTicketValid(ticket, session string) bool {
	if ticket == "" || session == "" {
		return false
	}
	a.devUnlockMu.Lock()
	defer a.devUnlockMu.Unlock()
	entry, ok := a.devUnlockTickets[ticket]
	if !ok {
		return false
	}
	if time.Now().After(entry.expires) || !a.ValidLocalSession(entry.session) ||
		entry.totpEnabled != a.cfg.TotpEnabled() || entry.totpSecret != a.cfg.TotpSecret() {
		delete(a.devUnlockTickets, ticket)
		return false
	}
	return entry.session == session
}

// looksLikeTotpCode mirrors the rule the login form applies: six digits is an
// authenticator code, everything else is treated as a recovery code.

func LooksLikeTotpCode(code string) bool {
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

type devUnlockRequest struct {
	Password string `json:"password"`
	// Code carries the six digit authenticator code; anything else is treated as
	// a recovery code, exactly like the second login step.
	Code string `json:"code"`
}

// handleDevUnlock verifies the password and, when enrolled, the second factor.
// It deliberately reuses the login failure budgets: neither factor may be
// guessed faster here than at the login form.

func (a *Authenticator) HandleDevUnlock(c *gin.Context) {
	var req devUnlockRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if !a.LockLocalAuthConfig(c) {
		return
	}
	defer a.lock.Unlock()

	if a.cfg.LocalAuthMode() != "password" {
		// Without password protection there is nothing to verify and no limit to
		// enforce, so the caller is simply told it is unlocked.
		c.JSON(http.StatusOK, gin.H{"unlocked": true})
		return
	}

	ip := c.ClientIP()
	if !a.CheckAuthRateLimit(c) {
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(a.cfg.HashedPassword()), []byte(req.Password)); err != nil {
		a.RecordFailure(ip)
		a.RecordGlobalFailure()
		a.log.Warn().Str("ip", ip).Str("remoteAddr", c.Request.RemoteAddr).Msg("developer mode unlock failed: invalid password")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid password"})
		return
	}

	if a.cfg.TotpEnabled() {
		if req.Code == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Enter the code from your authenticator app"})
			return
		}

		backup := a.SnapshotLocalAuth()
		verified := false
		if LooksLikeTotpCode(req.Code) {
			if step, ok := a.VerifyTOTP(a.cfg.TotpSecret(), req.Code, a.cfg.TotpLastStep(), time.Now()); ok {
				verified = true
				// Persist the consumed step, otherwise the same code could be
				// replayed for the rest of its window.
				a.cfg.SetTotpLastStep(step)
			}
		} else if remaining, err := a.ConsumeRecoveryCode(a.cfg.TotpRecoveryCodes(), req.Code); err == nil {
			verified = true
			a.cfg.SetTotpRecoveryCodes(remaining)
		}

		if !verified {
			a.RecordFailure(ip)
			a.RecordGlobalFailure()
			a.log.Warn().Str("ip", ip).Str("remoteAddr", c.Request.RemoteAddr).Msg("developer mode unlock failed: invalid second factor")
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid code"})
			return
		}
		if err := a.cfg.Save(); err != nil {
			a.RestoreLocalAuth(backup)
			a.log.Error().Err(err).Msg("failed to persist consumed second factor")
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save configuration"})
			return
		}
	}

	a.RecordSuccess(ip)
	a.RecordGlobalSuccess()

	ticket, expires, err := a.IssueDevUnlockTicket(CookieValue(c, "authToken"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create unlock ticket"})
		return
	}
	a.log.Info().Str("ip", ip).Time("expiresAt", expires).Msg("developer mode unlocked")

	c.JSON(http.StatusOK, gin.H{
		"ticket":    ticket,
		"expiresAt": expires.Format(time.RFC3339),
	})
}

// CheckAuthRateLimit is the gate every unauthenticated auth endpoint calls
// before touching credentials. It answers the request itself when the caller is
// over the limit and reports whether the caller may continue.
func (a *Authenticator) CheckAuthRateLimit(c *gin.Context) bool {
	if allowed, wait := a.CheckRateLimit(c.ClientIP()); !allowed {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": fmt.Sprintf("Too many failed attempts. Please try again in %s", wait.Round(time.Second)),
		})
		return false
	}
	if allowed, wait := a.CheckGlobalRateLimit(); !allowed {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": fmt.Sprintf("Too many failed attempts on this device. Please try again in %s", wait.Round(time.Second)),
		})
		return false
	}
	return true
}

// LockLocalAuthConfig takes the config lock and rechecks the session inside the
// same critical section: the session may have been revoked since the request
// passed the auth middleware. On success the caller must unlock via the config
// lock it was handed in Options.
func (a *Authenticator) LockLocalAuthConfig(c *gin.Context) bool {
	a.lock.Lock()
	if a.cfg.LocalAuthMode() != "noPassword" && !a.ValidLocalSession(CookieValue(c, "authToken")) {
		a.lock.Unlock()
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return false
	}
	return true
}
