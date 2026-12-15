// Package tls is everything the device does with TLS: it stores the certificates,
// mints the self-signed CA and the per-hostname certificates signed by it, and
// runs the optional HTTPS listener that serves them.
//
// The listener is not just a socket: TLS can be enabled and disabled at runtime
// from the management API, so it blocks in Run until a start signal arrives, can
// be stopped and started again without a process restart, and derives the
// certificate per handshake through the callback the daemon supplies (the choice
// depends on the TLS mode the user picked, which lives in the daemon config).
package tls

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"sync"

	"github.com/rs/zerolog"
	"kvm/internal/logging"
)

// ServerOptions are the listener settings and the device hooks it needs.
type ServerOptions struct {
	// Listen is the address the listener binds, e.g. ":443".
	Listen string

	// ListenFunc, when set, overrides Listen and is consulted every time the
	// listener is brought up. The daemon uses it to resolve the bind address
	// from its configuration, which is only loaded after the manager that
	// owns this server has been constructed (port of upstream #1090).
	ListenFunc func() string

	// GetCertificate picks the certificate for one handshake. Returning a nil
	// certificate with a nil error means TLS is disabled in the current config and
	// the handshake is expected to fail.
	GetCertificate func(*tls.ClientHelloInfo) (*tls.Certificate, error)

	// Logger is injected by the daemon so the listener logs into the same
	// subsystem as the rest of the web stack.
	Logger *zerolog.Logger
}

// Server is the optional HTTPS listener. The zero value is not usable, call NewServer.
type Server struct {
	opts ServerOptions

	// handler builds the handler one listener serves. It is called once per
	// listener lifetime rather than handed a shared instance, so the daemon's
	// per-listener setup runs as often as it did before.
	handler func() http.Handler

	// mu serialises lifecycle requests, including a stop waiting for the listener
	// to release its port before another start can proceed.
	mu     sync.Mutex
	active *serverRun
	start  chan *serverRun
}

// Each listener owns its signals so a stopped listener cannot consume a later
// listener's shutdown request.
type serverRun struct {
	stop chan struct{}
	done chan struct{}
}

// New builds a stopped server.
func NewServer(opts ServerOptions) *Server {
	return &Server{
		opts:  opts,
		start: make(chan *serverRun),
	}
}

// Run blocks for the lifetime of the server, serving handler again every time a
// start signal arrives. The handler is a callback so the daemon can hand over the
// same builder it uses for the plain HTTP listener, and so this package never has
// to know which router library that builder uses.
func (s *Server) Run(handler func() http.Handler) {
	s.handler = handler
	for run := range s.start {
		s.logger().Info().Msg("Starting websecure server, as we have received a start signal")
		go s.serve(run)
	}
}

// Start asks a running Run loop to bring the listener up. It is a no-op when the
// listener is already up.
func (s *Server) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil {
		s.logger().Info().Msg("Websecure server is already running, not starting it again")
		return
	}
	run := &serverRun{
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	s.active = run
	s.start <- run
}

// Stop asks the listener to shut down. It is a no-op when the listener is not up.
func (s *Server) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		s.logger().Info().Msg("Websecure server is not running, not stopping it")
		return
	}
	close(s.active.stop)
	<-s.active.done
	s.active = nil
}

// serve owns one listener from bind to shutdown.
func (s *Server) serve(run *serverRun) {
	defer func() {
		// Unblock Stop before taking mu, which Stop holds while waiting.
		close(run.done)
		s.mu.Lock()
		if s.active == run {
			s.active = nil
		}
		s.mu.Unlock()
	}()

	listen := s.opts.Listen
	if s.opts.ListenFunc != nil {
		listen = s.opts.ListenFunc()
	}

	server := &http.Server{
		Addr:    listen,
		Handler: s.handler(),
		TLSConfig: &tls.Config{
			MaxVersion:       tls.VersionTLS13,
			CurvePreferences: []tls.CurveID{},
			GetCertificate:   s.opts.GetCertificate,
		},
	}
	s.logger().Info().Str("listen", listen).Msg("Starting websecure server")

	go func() {
		select {
		case <-run.stop:
			s.logger().Info().Msg("Shutting down websecure server")
			if err := server.Shutdown(context.Background()); err != nil {
				s.logger().Error().Err(err).Msg("failed to shutdown websecure server")
			}
		case <-run.done:
		}
	}()

	err := server.ListenAndServeTLS("", "")
	if !errors.Is(err, http.ErrServerClosed) {
		// A TLS listener that cannot bind leaves the device unreachable over HTTPS,
		// which the operator has to see. The daemon treats this as fatal.
		panic(err)
	}
}

func (s *Server) logger() *zerolog.Logger {
	if s.opts.Logger == nil {
		return logging.GetDefaultLogger()
	}
	return s.opts.Logger
}
