package kvm

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// Local web sessions.
//
// The device has a single account, and a single shared token meant every new
// login kicked the previous browser out while the token itself had to be
// persisted in the config file to survive a restart. Sessions are kept in
// memory instead: each login gets its own token, they expire on their own, and
// a restart simply asks everyone to log in again.
//
// Sessions are indexed by the SHA-256 of the token, so the tokens the browser
// holds are never stored verbatim in the process and no comparison of a secret
// is done at all: a lookup either finds the hash or it does not.

const (
	// localSessionTTL bounds how long a session stays valid after login.
	localSessionTTL = 24 * time.Hour
	// localSessionTokenBytes is the entropy of a session token.
	localSessionTokenBytes = 32
)

type localSession struct {
	expiresAt time.Time
	revoked   chan struct{}
	timer     *time.Timer
}

var (
	localSessionsMu sync.Mutex
	// localSessions maps SHA-256(token) -> session, so a stolen config file or a
	// core dump does not hand out live sessions.
	localSessions = make(map[string]*localSession)
	// Password creation also revokes RTC connections opened without a password.
	anonymousSessionRevoked = make(chan struct{})
)

// hashLocalSessionToken returns the map key for a token.
func hashLocalSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// revokeLocalSessionLocked also wakes connections bound to the session.
// Caller holds localSessionsMu.
func revokeLocalSessionLocked(key string) {
	if session, ok := localSessions[key]; ok {
		delete(localSessions, key)
		session.timer.Stop()
		close(session.revoked)
	}
}

// dropExpiredSessionsLocked removes expired entries. Caller holds the mutex.
func dropExpiredSessionsLocked(now time.Time) {
	for key, session := range localSessions {
		if !now.Before(session.expiresAt) {
			revokeLocalSessionLocked(key)
		}
	}
}

// newLocalSession creates a session and returns its token.
func newLocalSession() (string, error) {
	buf := make([]byte, localSessionTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}

	token := hex.EncodeToString(buf)
	now := time.Now()

	localSessionsMu.Lock()
	dropExpiredSessionsLocked(now)
	key := hashLocalSessionToken(token)
	session := &localSession{
		expiresAt: now.Add(localSessionTTL),
		revoked:   make(chan struct{}),
	}
	localSessions[key] = session
	session.timer = time.AfterFunc(time.Until(session.expiresAt), func() {
		localSessionsMu.Lock()
		defer localSessionsMu.Unlock()
		if localSessions[key] == session {
			revokeLocalSessionLocked(key)
		}
	})
	localSessionsMu.Unlock()

	return token, nil
}

// validLocalSession reports whether a token belongs to a live session.
func validLocalSession(token string) bool {
	if token == "" {
		return false
	}

	now := time.Now()
	key := hashLocalSessionToken(token)

	localSessionsMu.Lock()
	defer localSessionsMu.Unlock()

	session, ok := localSessions[key]
	if !ok {
		return false
	}
	if !now.Before(session.expiresAt) {
		revokeLocalSessionLocked(key)
		return false
	}
	return true
}

// localSessionRevocation binds a connection to its authentication lifetime.
// Caller holds configLock so an authentication change cannot race admission.
func localSessionRevocation(token string) (<-chan struct{}, bool) {
	localSessionsMu.Lock()
	defer localSessionsMu.Unlock()

	if config.LocalAuthMode == "noPassword" {
		return anonymousSessionRevoked, true
	}
	key := hashLocalSessionToken(token)
	session, ok := localSessions[key]
	if !ok {
		return nil, false
	}
	if !time.Now().Before(session.expiresAt) {
		revokeLocalSessionLocked(key)
		return nil, false
	}
	return session.revoked, true
}

// dropLocalSession invalidates one session (logout).
func dropLocalSession(token string) {
	if token == "" {
		return
	}

	key := hashLocalSessionToken(token)
	localSessionsMu.Lock()
	revokeLocalSessionLocked(key)
	localSessionsMu.Unlock()
}

// dropAllLocalSessions invalidates every session, used when the password
// changes: a password rotation has to log out anybody holding an old session.
func dropAllLocalSessions() {
	localSessionsMu.Lock()
	for key := range localSessions {
		revokeLocalSessionLocked(key)
	}
	close(anonymousSessionRevoked)
	anonymousSessionRevoked = make(chan struct{})
	localSessionsMu.Unlock()
}

// setAuthCookie stores a session token in the browser. The cookie is httpOnly,
// Secure whenever the request came in over TLS (under a different name, since a
// browser will not let an HTTP response replace a Secure cookie), and
// SameSite=Strict so neither cross-site fetches nor linked navigations carry
// the ambient cookie. Port of upstream #1886.
func setAuthCookie(c *gin.Context, token string) {
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(localAuthCookieName(c.Request), token, 0, "/", "", c.Request.TLS != nil, true)
}

// clearAuthCookie removes the session cookie from the browser.
func clearAuthCookie(c *gin.Context) {
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(localAuthCookieName(c.Request), "", -1, "/", "", c.Request.TLS != nil, true)
}

// cookieValue returns a cookie value, or "" when the cookie is absent.
func cookieValue(c *gin.Context, name string) string {
	value, err := c.Cookie(name)
	if err != nil {
		return ""
	}
	return value
}
