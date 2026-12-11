// Two-factor enrollment and login state: the pending secret of an
// enrollment in progress and the login challenges handed out between the
// password step and the code step.

package auth

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// Two-factor enrollment and login state.
//
// Two short-lived secrets live here instead of in the config file:
//
//   - the pending secret of an enrollment in progress, so a half-finished
//     enrollment never lands on flash and never survives a restart;
//   - the login challenges handed out between the password step and the code
//     step, because a challenge is worthless after a reboot and would only
//     accumulate as junk in the config.
//
// Login challenges and enrollment owners are indexed by SHA-256 tokens.

const (
	// totpChallengeTTL bounds how long the second login step may be taken.
	totpChallengeTTL = 5 * time.Minute
	// totpChallengeBytes is the entropy of a login challenge token.
	totpChallengeBytes = 32
	// totpPendingTTL bounds how long a scanned-but-unconfirmed secret stays
	// valid. Scanning a QR code and typing the code takes well under this.
	totpPendingTTL = 10 * time.Minute
)

var (
	totpChallengesMu sync.Mutex
	// totpChallenges maps SHA-256(challenge) -> expiry.
	totpChallenges = make(map[string]time.Time)

	totpPendingMu        sync.Mutex
	totpPendingSecret    string
	totpPendingExpiresAt time.Time
	totpPendingOwner     string
)

// localAuthState groups the fields that must roll back together on save failure.
// snapshotLocalAuth and restore require configLock.

type localAuthState struct {
	passwordHash  string
	token         string
	mode          string
	totpEnabled   bool
	totpSecret    string
	totpLastStep  int64
	recoveryCodes []string
}

func (a *Authenticator) SnapshotLocalAuth() localAuthState {
	return localAuthState{
		passwordHash: a.cfg.HashedPassword(), token: a.cfg.LocalAuthToken(),
		mode: a.cfg.LocalAuthMode(), totpEnabled: a.cfg.TotpEnabled(),
		totpSecret: a.cfg.TotpSecret(), totpLastStep: a.cfg.TotpLastStep(),
		recoveryCodes: a.cfg.TotpRecoveryCodes(),
	}
}

func (a *Authenticator) RestoreLocalAuth(s localAuthState) {
	a.cfg.SetHashedPassword(s.passwordHash)
	a.cfg.SetLocalAuthToken(s.token)
	a.cfg.SetLocalAuthMode(s.mode)
	a.cfg.SetTotpEnabled(s.totpEnabled)
	a.cfg.SetTotpSecret(s.totpSecret)
	a.cfg.SetTotpLastStep(s.totpLastStep)
	a.cfg.SetTotpRecoveryCodes(s.recoveryCodes)
}

func (a *Authenticator) ClearTotpConfigLocked() {
	a.cfg.SetTotpEnabled(false)
	a.cfg.SetTotpSecret("")
	a.cfg.SetTotpLastStep(0)
	a.cfg.SetTotpRecoveryCodes(nil)
}

func (a *Authenticator) HashTotpToken(token string) string {
	return a.HashLocalSessionToken(token)
}

// newTotpChallenge creates a login challenge and returns its token.

func (a *Authenticator) NewTotpChallenge() (string, error) {
	buf := make([]byte, totpChallengeBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}

	token := hex.EncodeToString(buf)
	now := time.Now()

	a.totpChallengesMu.Lock()
	a.DropExpiredTotpChallengesLocked(now)
	a.totpChallenges[a.HashTotpToken(token)] = now.Add(totpChallengeTTL)
	a.totpChallengesMu.Unlock()

	return token, nil
}

func (a *Authenticator) DropExpiredTotpChallengesLocked(now time.Time) {
	for key, expiresAt := range a.totpChallenges {
		if now.After(expiresAt) {
			delete(a.totpChallenges, key)
		}
	}
}

// validTotpChallenge reports whether a challenge is still usable. It does not
// consume it: the caller drops it once the code has been accepted, so a typo
// does not force the user back to the password form.

func (a *Authenticator) ValidTotpChallenge(token string) bool {
	if token == "" {
		return false
	}

	now := time.Now()
	key := a.HashTotpToken(token)

	a.totpChallengesMu.Lock()
	defer a.totpChallengesMu.Unlock()

	expiresAt, ok := a.totpChallenges[key]
	if !ok {
		return false
	}
	if now.After(expiresAt) {
		delete(a.totpChallenges, key)
		return false
	}

	return true
}

// dropTotpChallenge invalidates one challenge, used once the login succeeded.

func (a *Authenticator) DropTotpChallenge(token string) {
	if token == "" {
		return
	}

	a.totpChallengesMu.Lock()
	delete(a.totpChallenges, a.HashTotpToken(token))
	a.totpChallengesMu.Unlock()
}

// dropAllTotpChallenges invalidates every pending login, used when the second
// factor is turned off or the password changes.

func (a *Authenticator) DropAllTotpChallenges() {
	a.totpChallengesMu.Lock()
	a.totpChallenges = make(map[string]time.Time)
	a.totpChallengesMu.Unlock()
}

// setPendingTotpSecret stores the secret of an enrollment in progress.

func (a *Authenticator) SetPendingTotpSecret(secret, owner string) {
	a.totpPendingMu.Lock()
	defer a.totpPendingMu.Unlock()
	a.totpPendingSecret = secret
	a.totpPendingExpiresAt = time.Now().Add(totpPendingTTL)
	a.totpPendingOwner = a.HashTotpToken(owner)
}

// pendingTotpSecret returns the enrollment secret, if any is still fresh.

func (a *Authenticator) PendingTotpSecret(owner string) (string, bool) {
	a.totpPendingMu.Lock()
	defer a.totpPendingMu.Unlock()

	if a.totpPendingSecret == "" || time.Now().After(a.totpPendingExpiresAt) {
		a.totpPendingSecret = ""
		a.totpPendingOwner = ""
		return "", false
	}
	if a.totpPendingOwner != a.HashTotpToken(owner) {
		return "", false
	}

	return a.totpPendingSecret, true
}

// clearPendingTotpSecret forgets an enrollment, on success or on cancel.

func (a *Authenticator) ClearPendingTotpSecret() {
	a.totpPendingMu.Lock()
	a.totpPendingSecret = ""
	a.totpPendingExpiresAt = time.Time{}
	a.totpPendingOwner = ""
	a.totpPendingMu.Unlock()
}
