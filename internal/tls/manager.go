// TLS configuration for the optional HTTPS endpoint: which certificate to serve,
// where it comes from and how the mode is switched at runtime.
//
// The manager owns the certificate store, the self signer and the listener, so a
// host only supplies the three facts it alone knows: the current mode, the way to
// persist a new one, and whether the clock is trustworthy enough to mint a self
// signed certificate.

package tls

import (
	"crypto/tls"
	"encoding/pem"
	"fmt"
	"net/http"
	"sync"

	"github.com/rs/zerolog"
)

const (
	// defaultStorePath keeps the certificate material off a read-only rootfs.
	defaultStorePath = "/userdata/picokvm/tls"
	// defaultListen is the HTTPS port.
	defaultListen = ":443"

	// Defaults for the self signed certificate. A browser shows the domain, the
	// organization and the CA name in the warning dialog.
	defaultDomain             = "kvm.local"
	defaultOrganization       = "KVM"
	defaultOrganizationalUnit = "KVM Self-Signed"
	defaultCAName             = "KVM Self-Signed CA"

	// defaultCustomCertName is the file name a user supplied certificate is
	// stored under.
	defaultCustomCertName = "user-defined"
)

// Mode is the configured TLS mode. The zero value means the endpoint is off.
const (
	ModeDisabled   = ""
	ModeSelfSigned = "self-signed"
	ModeCustom     = "custom"
	// StateDisabled is what the wire form reports for a disabled endpoint; the
	// stored mode is the empty string, but the UI has a word for it.
	StateDisabled = "disabled"
)

// State is the wire form of the TLS configuration: what the UI reads and writes.
type State struct {
	Mode        string `json:"mode"`
	Certificate string `json:"certificate"`
	PrivateKey  string `json:"privateKey"`
}

// ManagerOptions is what the host provides.
type ManagerOptions struct {
	// Logger receives the mode transitions and certificate problems. Optional.
	Logger *zerolog.Logger

	// GetMode reports the configured mode. Required when SetState is used.
	GetMode func() string
	// SetMode stores a new mode without persisting it; SaveConfig does that.
	// Required when SetState is used.
	SetMode func(mode string)
	// SaveConfig persists the configuration after a mode change. Optional.
	SaveConfig func() error
	// ClockReady reports whether the clock is synced enough to mint a self signed
	// certificate: a certificate that starts before the current time is rejected by
	// every browser. Optional; nil means the clock is always trusted.
	ClockReady func() bool

	// StorePath, Listen and CustomCertName override the defaults. Optional.
	StorePath      string
	Listen         string
	CustomCertName string

	// ListenFunc, when set, overrides Listen every time the listener is
	// brought up, so the bind address can be resolved from configuration
	// that is loaded after this manager is constructed. Optional.
	ListenFunc func() string

	// Self signed certificate fields. Optional.
	Domain             string
	Organization       string
	OrganizationalUnit string
	CAName             string
}

// Manager owns the HTTPS endpoint.
type Manager struct {
	opts     ManagerOptions
	logr     *zerolog.Logger
	server   *Server
	store    *CertStore
	signer   *SelfSigner
	initOnce sync.Once
}

// NewManager prepares the endpoint. Nothing is read from disk until Run or
// Start.
func NewManager(opts *ManagerOptions) *Manager {
	if opts == nil {
		opts = &ManagerOptions{}
	}

	m := &Manager{opts: *opts}
	if m.opts.Logger != nil {
		m.logr = opts.Logger
	}
	if m.opts.StorePath == "" {
		m.opts.StorePath = defaultStorePath
	}
	if m.opts.Listen == "" {
		m.opts.Listen = defaultListen
	}
	if m.opts.CustomCertName == "" {
		m.opts.CustomCertName = defaultCustomCertName
	}
	if m.opts.Domain == "" {
		m.opts.Domain = defaultDomain
	}
	if m.opts.Organization == "" {
		m.opts.Organization = defaultOrganization
	}
	if m.opts.OrganizationalUnit == "" {
		m.opts.OrganizationalUnit = defaultOrganizationalUnit
	}
	if m.opts.CAName == "" {
		m.opts.CAName = defaultCAName
	}

	m.server = NewServer(ServerOptions{
		Listen:         m.opts.Listen,
		ListenFunc:     m.opts.ListenFunc,
		GetCertificate: m.Certificate,
		Logger:         m.logr,
	})
	return m
}

// Init loads the certificate store. It runs once and is safe to call from the
// request path, because the mode can be switched over JSON-RPC before the
// listener ever started.
func (m *Manager) Init() {
	m.initOnce.Do(func() {
		m.store = NewCertStore(m.opts.StorePath, m.logr)
		m.store.LoadCertificates()

		m.signer = NewSelfSigner(
			m.store,
			m.logr,
			m.opts.Domain,
			m.opts.Organization,
			m.opts.OrganizationalUnit,
			m.opts.CAName,
		)
	})
}

// Certificate picks the certificate for one handshake. A self signed certificate
// is refused before the clock is synced, a custom one is used as uploaded.
func (m *Manager) Certificate(info *tls.ClientHelloInfo) (*tls.Certificate, error) {
	m.Init()

	switch m.mode() {
	case ModeSelfSigned:
		if m.opts.ClockReady != nil && !m.opts.ClockReady() {
			return nil, fmt.Errorf("time is not synced")
		}
		return m.signer.GetCertificate(info)
	case ModeCustom:
		return m.store.GetCertificate(m.opts.CustomCertName), nil
	}

	m.info("TLS mode is disabled but WebSecure is running, returning nil")
	return nil, nil
}

// State reports the current mode and, for a custom certificate, the PEM the UI
// displays.
func (m *Manager) State() State {
	m.Init()

	state := State{}
	switch m.mode() {
	case ModeCustom:
		state.Mode = ModeCustom
		cert := m.store.GetCertificate(m.opts.CustomCertName)
		if cert != nil {
			var certPEM []byte
			for _, der := range cert.Certificate {
				certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{
					Type:  "CERTIFICATE",
					Bytes: der,
				})...)
			}
			state.Certificate = string(certPEM)
		}
	case ModeSelfSigned:
		state.Mode = ModeSelfSigned
	default:
		state.Mode = StateDisabled
	}
	return state
}

// SetState applies a mode coming from the UI: it stores an uploaded certificate,
// persists the configuration and starts or stops the listener. A mode that is
// already active is a no-op.
func (m *Manager) SetState(state State) error {
	m.Init()

	changed := false
	switch state.Mode {
	case StateDisabled:
		if m.mode() != ModeDisabled {
			changed = true
		}
		m.setMode(ModeDisabled)
	case ModeCustom:
		if m.mode() == ModeDisabled {
			changed = true
		}
		// The hostname is unknown at this point, so the certificate is only
		// checked for being a usable pair, not for the names it carries.
		if err, _ := m.store.ValidateAndSaveCertificate(
			m.opts.CustomCertName, state.Certificate, state.PrivateKey, true,
		); err != nil {
			return fmt.Errorf("failed to save certificate: %w", err)
		}
		m.setMode(ModeCustom)
	case ModeSelfSigned:
		if m.mode() == ModeDisabled {
			changed = true
		}
		m.setMode(ModeSelfSigned)
	default:
		return fmt.Errorf("invalid TLS mode: %s", state.Mode)
	}

	if !changed {
		m.info("TLS enabled state is not changed, not starting/stopping websecure server")
		return nil
	}

	if m.opts.SaveConfig != nil {
		if err := m.opts.SaveConfig(); err != nil {
			return fmt.Errorf("failed to save TLS config: %w", err)
		}
	}

	if m.mode() == ModeDisabled {
		m.info("Stopping websecure server, as TLS mode is disabled")
		m.Stop()
	} else {
		m.info("Starting websecure server, as TLS mode is enabled")
		m.Start()
	}
	return nil
}

// Start starts the HTTPS listener.
func (m *Manager) Start() { m.server.Start() }

// Stop stops the HTTPS listener.
func (m *Manager) Stop() { m.server.Stop() }

// Run loads the store and serves HTTPS for as long as the process lives, starting
// and stopping the listener as the mode changes. handler is built once per
// listener lifetime, not at start up, so the host router can be assembled after
// the manager exists.
func (m *Manager) Run(handler func() http.Handler) {
	if handler == nil {
		m.warn("no handler configured, HTTPS endpoint not started")
		return
	}
	// Load eagerly so a mode switch works over JSON-RPC even before the listener
	// came up.
	m.Init()
	m.server.Run(handler)
}

// mode reports the configured mode, treating a missing getter as disabled.
func (m *Manager) mode() string {
	if m.opts.GetMode == nil {
		return ModeDisabled
	}
	return m.opts.GetMode()
}

// setMode stores a mode through the injected setter.
func (m *Manager) setMode(mode string) {
	if m.opts.SetMode != nil {
		m.opts.SetMode(mode)
	}
}

// info logs a mode transition. A caller that passes no logger stays silent.
func (m *Manager) info(msg string) {
	if m.logr != nil {
		m.logr.Info().Msg(msg)
	}
}

// warn logs a configuration problem.
func (m *Manager) warn(msg string) {
	if m.logr != nil {
		m.logr.Warn().Msg(msg)
	}
}
