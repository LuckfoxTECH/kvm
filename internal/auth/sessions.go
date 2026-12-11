// Local web sessions: one token per login, kept in memory and indexed by
// the hash of the token.

package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// sessions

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

func (a *Authenticator) HashLocalSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// revokeLocalSessionLocked also wakes connections bound to the session.
// Caller holds a.localSessionsMu.

func (a *Authenticator) RevokeLocalSessionLocked(key string) {
	if session, ok := a.localSessions[key]; ok {
		delete(a.localSessions, key)
		session.timer.Stop()
		close(session.revoked)
	}
}

// dropExpiredSessionsLocked removes expired entries. Caller holds the mutex.

func (a *Authenticator) DropExpiredSessionsLocked(now time.Time) {
	for key, session := range a.localSessions {
		if !now.Before(session.expiresAt) {
			a.RevokeLocalSessionLocked(key)
		}
	}
}

// newLocalSession creates a session and returns its token.

func (a *Authenticator) NewLocalSession() (string, error) {
	buf := make([]byte, localSessionTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}

	token := hex.EncodeToString(buf)
	now := time.Now()

	a.localSessionsMu.Lock()
	a.DropExpiredSessionsLocked(now)
	key := a.HashLocalSessionToken(token)
	session := &localSession{
		expiresAt: now.Add(localSessionTTL),
		revoked:   make(chan struct{}),
	}
	a.localSessions[key] = session
	session.timer = time.AfterFunc(time.Until(session.expiresAt), func() {
		a.localSessionsMu.Lock()
		defer a.localSessionsMu.Unlock()
		if a.localSessions[key] == session {
			a.RevokeLocalSessionLocked(key)
		}
	})
	a.localSessionsMu.Unlock()

	return token, nil
}

// validLocalSession reports whether a token belongs to a live session.

func (a *Authenticator) ValidLocalSession(token string) bool {
	if token == "" {
		return false
	}

	now := time.Now()
	key := a.HashLocalSessionToken(token)

	a.localSessionsMu.Lock()
	defer a.localSessionsMu.Unlock()

	session, ok := a.localSessions[key]
	if !ok {
		return false
	}
	if !now.Before(session.expiresAt) {
		a.RevokeLocalSessionLocked(key)
		return false
	}
	return true
}

// localSessionRevocation binds a connection to its authentication lifetime.
// Caller holds a.lock so an authentication change cannot race admission.

func (a *Authenticator) LocalSessionRevocation(token string) (<-chan struct{}, bool) {
	a.localSessionsMu.Lock()
	defer a.localSessionsMu.Unlock()

	if a.cfg.LocalAuthMode() == "noPassword" {
		return a.anonymousSessionRevoked, true
	}
	key := a.HashLocalSessionToken(token)
	session, ok := a.localSessions[key]
	if !ok {
		return nil, false
	}
	if !time.Now().Before(session.expiresAt) {
		a.RevokeLocalSessionLocked(key)
		return nil, false
	}
	return session.revoked, true
}

// dropLocalSession invalidates one session (logout).

func (a *Authenticator) DropLocalSession(token string) {
	if token == "" {
		return
	}

	key := a.HashLocalSessionToken(token)
	a.localSessionsMu.Lock()
	a.RevokeLocalSessionLocked(key)
	a.localSessionsMu.Unlock()
}

// dropAllLocalSessions invalidates every session, used when the password
// changes: a password rotation has to log out anybody holding an old session.

func (a *Authenticator) DropAllLocalSessions() {
	a.localSessionsMu.Lock()
	for key := range a.localSessions {
		a.RevokeLocalSessionLocked(key)
	}
	close(a.anonymousSessionRevoked)
	a.anonymousSessionRevoked = make(chan struct{})
	a.localSessionsMu.Unlock()
}

// setAuthCookie stores a session token in the browser. The cookie is httpOnly,
// Secure whenever the request came in over TLS, and SameSite=Lax so a page on
// another site cannot drive the device with the ambient cookie.

func SetAuthCookie(c *gin.Context, token string) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie("authToken", token, 0, "/", "", c.Request.TLS != nil, true)
}

// clearAuthCookie removes the session cookie from the browser.

func ClearAuthCookie(c *gin.Context) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie("authToken", "", -1, "/", "", c.Request.TLS != nil, true)
}

// cookieValue returns a cookie value, or "" when the cookie is absent.

func CookieValue(c *gin.Context, name string) string {
	value, err := c.Cookie(name)
	if err != nil {
		return ""
	}
	return value
}
