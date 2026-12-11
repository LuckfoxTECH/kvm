// Login rate limiting: per-IP and global failure counters with an
// escalating penalty.

package auth

import (
	"sync"
	"time"
)

// ratelimit

type RateLimitInfo struct {
	Failures       int
	BlockUntil     time.Time
	PenaltySeconds int
	LastSeen       time.Time
}

var (
	ipRateLimits   = make(map[string]*RateLimitInfo)
	ipRateLimitsMu sync.Mutex
)

const (
	MaxFailures      = 5
	BasePenalty      = 10 * 60 // 10 minutes in seconds
	CleanupInterval  = 1 * time.Hour
	RecordExpiration = 24 * time.Hour
)

func (a *Authenticator) startCleanup() {
	go func() {
		for {
			time.Sleep(CleanupInterval)
			a.CleanupRateLimits()
		}
	}()
}

func (a *Authenticator) CleanupRateLimits() {
	a.ipRateLimitsMu.Lock()
	defer a.ipRateLimitsMu.Unlock()

	now := time.Now()
	for ip, info := range a.ipRateLimits {
		if now.Sub(info.LastSeen) > RecordExpiration {
			delete(a.ipRateLimits, ip)
		}
	}
}

// CheckRateLimit checks if the IP is allowed to attempt login.
// Returns allowed (bool) and waitDuration (time.Duration) if blocked.

func (a *Authenticator) CheckRateLimit(ip string) (bool, time.Duration) {
	a.ipRateLimitsMu.Lock()
	defer a.ipRateLimitsMu.Unlock()

	info, exists := a.ipRateLimits[ip]
	if !exists {
		return true, 0
	}

	if time.Now().Before(info.BlockUntil) {
		return false, info.BlockUntil.Sub(time.Now())
	}

	return true, 0
}

// RecordFailure records a failed login attempt for the IP.

func (a *Authenticator) RecordFailure(ip string) {
	a.ipRateLimitsMu.Lock()
	defer a.ipRateLimitsMu.Unlock()

	info, exists := a.ipRateLimits[ip]
	if !exists {
		info = &RateLimitInfo{
			PenaltySeconds: BasePenalty,
		}
		a.ipRateLimits[ip] = info
	}

	info.LastSeen = time.Now()
	info.Failures++

	if info.Failures >= MaxFailures {
		info.BlockUntil = time.Now().Add(time.Duration(info.PenaltySeconds) * time.Second)

		// Extend penalty for next time. Doubling the penalty.
		info.PenaltySeconds *= 2
	}
}

// RecordSuccess resets the rate limit for the IP.

func (a *Authenticator) RecordSuccess(ip string) {
	a.ipRateLimitsMu.Lock()
	defer a.ipRateLimitsMu.Unlock()
	delete(a.ipRateLimits, ip)
}

/*
 * Device-wide failure budget.
 *
 * The device has exactly one account, so a per-client-IP limit alone does not
 * bound online password guessing: a client can rotate source addresses, and a
 * forwarding header is client-controlled metadata we no longer trust. The total
 * number of failures across all clients is therefore capped as well, with a
 * penalty that grows on every lockout and resets on a successful login. This
 * keeps the guessing bound independent of anything an attacker can set.
 */

const (
	// MaxGlobalFailures is the device-wide failure budget.
	MaxGlobalFailures = 10
	// BaseGlobalPenalty is the first device-wide lockout.
	BaseGlobalPenalty = 30 * time.Second
	// MaxGlobalPenalty caps the escalation.
	MaxGlobalPenalty = 15 * time.Minute
)

var (
	globalRateLimitMu     sync.Mutex
	globalFailures        int
	globalBlockUntil      time.Time
	globalPenaltyDuration = BaseGlobalPenalty
)

// CheckGlobalRateLimit reports whether authentication is allowed device-wide.

func (a *Authenticator) CheckGlobalRateLimit() (bool, time.Duration) {
	a.globalRateLimitMu.Lock()
	defer a.globalRateLimitMu.Unlock()

	if time.Now().Before(a.globalBlockUntil) {
		return false, time.Until(a.globalBlockUntil)
	}
	return true, 0
}

// RecordGlobalFailure counts one failed authentication, locking the device-wide
// budget and escalating the penalty once the budget is spent.

func (a *Authenticator) RecordGlobalFailure() {
	a.globalRateLimitMu.Lock()
	defer a.globalRateLimitMu.Unlock()

	a.globalFailures++
	if a.globalFailures < MaxGlobalFailures {
		return
	}

	a.globalBlockUntil = time.Now().Add(a.globalPenaltyDuration)
	a.globalFailures = 0
	a.globalPenaltyDuration *= 2
	if a.globalPenaltyDuration > MaxGlobalPenalty {
		a.globalPenaltyDuration = MaxGlobalPenalty
	}
}

// RecordGlobalSuccess clears the device-wide budget after a valid login.

func (a *Authenticator) RecordGlobalSuccess() {
	a.globalRateLimitMu.Lock()
	defer a.globalRateLimitMu.Unlock()

	a.globalFailures = 0
	a.globalPenaltyDuration = BaseGlobalPenalty
}
