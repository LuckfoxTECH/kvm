// The authenticator: the slice of the device config this package owns, the
// daemon hooks it needs, and the in-memory tables (sessions, TOTP challenges,
// rate-limit records) it keeps for the lifetime of the process.

package auth

import (
	"fmt"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"kvm/internal/logging"
)

// ConfigStore is the slice of the device config this package owns: the local
// credentials, the TOTP enrolment and the mode switch. The daemon keeps the
// values in its config file and supplies them through this interface, so the
// package never reaches into the daemon config directly.
//
// Every call happens while the daemon config lock is held. The implementation
// must not take any lock of its own.
type ConfigStore interface {
	HashedPassword() string
	SetHashedPassword(string)

	LocalAuthMode() string
	SetLocalAuthMode(string)

	LocalAuthToken() string
	SetLocalAuthToken(string)

	TotpEnabled() bool
	SetTotpEnabled(bool)

	TotpSecret() string
	SetTotpSecret(string)

	TotpLastStep() int64
	SetTotpLastStep(int64)

	TotpRecoveryCodes() []string
	SetTotpRecoveryCodes([]string)

	// Save writes the current config to disk. It is called with the config lock
	// held, on the same terms the daemon used before this package existed.
	Save() error
}

// Options are the daemon hooks the authenticator needs.
type Options struct {
	// Logger collects every authentication log line. A nil logger falls back to
	// the shared default logger.
	Logger *zerolog.Logger

	// Config is the credential slice of the device config. Required.
	Config ConfigStore

	// ConfigLock is the daemon config mutex. The package locks it around every
	// config read-modify-write pair so an authentication change cannot race the
	// admission checks the daemon runs on the same lock.
	ConfigLock *sync.Mutex
}

// Authenticator holds the local authentication state: the session table, the
// TOTP challenges, the per-IP and global failure counters and the developer
// mode tickets. All of it used to be package-level state in the daemon.
type Authenticator struct {
	log  *zerolog.Logger
	cfg  ConfigStore
	lock *sync.Mutex

	totpChallengesMu        sync.Mutex
	totpChallenges          map[string]time.Time
	totpPendingMu           sync.Mutex
	totpPendingSecret       string
	totpPendingExpiresAt    time.Time
	totpPendingOwner        string
	localSessionsMu         sync.Mutex
	localSessions           map[string]*localSession
	anonymousSessionRevoked chan struct{}
	ipRateLimits            map[string]*RateLimitInfo
	ipRateLimitsMu          sync.Mutex
	globalRateLimitMu       sync.Mutex
	globalFailures          int
	globalBlockUntil        time.Time
	globalPenaltyDuration   time.Duration
	devUnlockMu             sync.Mutex
	devUnlockTickets        map[string]devUnlockTicket
}

// New returns an authenticator backed by opts. It starts the background sweep
// that drops expired rate-limit records, which the package used to start from
// its own init function.
func New(opts *Options) (*Authenticator, error) {
	if opts == nil {
		return nil, fmt.Errorf("auth: options are required")
	}
	if opts.Config == nil {
		return nil, fmt.Errorf("auth: config store is required")
	}
	if opts.ConfigLock == nil {
		return nil, fmt.Errorf("auth: config lock is required")
	}
	logger := opts.Logger
	if logger == nil {
		logger = logging.GetDefaultLogger()
	}
	a := &Authenticator{
		log:                     logger,
		cfg:                     opts.Config,
		lock:                    opts.ConfigLock,
		totpChallenges:          make(map[string]time.Time),
		localSessions:           make(map[string]*localSession),
		anonymousSessionRevoked: make(chan struct{}),
		ipRateLimits:            make(map[string]*RateLimitInfo),
		globalPenaltyDuration:   BaseGlobalPenalty,
		devUnlockTickets:        make(map[string]devUnlockTicket),
	}
	a.startCleanup()
	return a, nil
}
