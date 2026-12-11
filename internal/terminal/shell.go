package terminal

// Developer-mode terminal sessions. Each session owns a PTY running a shell and
// is gated on developer mode being enabled by the host application. The package
// knows nothing about the transport: the host bridges the session to a WebSocket
// or a WebRTC data channel.

import (
	"errors"
	"os"
	"os/exec"
	"sync"

	"kvm/internal/logging"

	"github.com/creack/pty"
	"github.com/rs/zerolog"
	"golang.org/x/sys/unix"
)

// ErrDevModeDisabled is returned by Open when developer mode is switched off.
var ErrDevModeDisabled = errors.New("developer mode is disabled")

// ShellOptions is what the host application provides. DevModeEnabled is the only
// required field, the others fall back to package defaults.
type ShellOptions struct {
	// DevModeEnabled gates every new session. A nil gate refuses every session.
	DevModeEnabled func() bool
	// Logger receives session events. Optional, defaults to a subsystem logger.
	Logger *zerolog.Logger
	// Shell is the program started in each PTY. Optional, defaults to /bin/sh.
	Shell string
}

// Shell owns the developer-mode terminal sessions of one host application.
// The zero value is not usable, build one with NewShell.
type Shell struct {
	devModeEnabled func() bool
	logger         *zerolog.Logger
	shell          string

	// sessionsMu guards sessions. sessions tracks the terminal sessions that
	// belong to developer mode so they can be killed when it is switched off.
	sessionsMu sync.Mutex
	sessions   map[*ShellSession]struct{}
}

// NewShell builds a Shell. The returned value is safe for concurrent use.
func NewShell(opts *ShellOptions) *Shell {
	if opts == nil {
		opts = &ShellOptions{}
	}

	t := &Shell{
		devModeEnabled: opts.DevModeEnabled,
		logger:         opts.Logger,
		shell:          opts.Shell,
		sessions:       make(map[*ShellSession]struct{}),
	}
	if t.devModeEnabled == nil {
		t.devModeEnabled = func() bool { return false }
	}
	if t.logger == nil {
		t.logger = logging.GetSubsystemLogger("terminal")
	}
	if t.shell == "" {
		t.shell = "/bin/sh"
	}
	return t
}

// Open starts a shell in a new PTY and returns the session owning it. It returns
// ErrDevModeDisabled when developer mode is switched off.
func (t *Shell) Open() (*ShellSession, error) {
	session, err := t.NewSession()
	if err != nil {
		return nil, err
	}
	if err := session.Start(); err != nil {
		_ = session.Close()
		return nil, err
	}
	return session, nil
}

// NewSession registers a session before its transport opens, so disabling
// developer mode also revokes sessions that have not started a shell yet.
func (t *Shell) NewSession() (*ShellSession, error) {
	t.sessionsMu.Lock()
	defer t.sessionsMu.Unlock()

	if !t.devModeEnabled() {
		return nil, ErrDevModeDisabled
	}

	session := &ShellSession{
		owner: t,
		done:  make(chan struct{}),
	}
	t.sessions[session] = struct{}{}
	return session, nil
}

// CloseSessions closes every terminal session owned by developer mode.
func (t *Shell) CloseSessions() {
	t.sessionsMu.Lock()
	sessions := make([]*ShellSession, 0, len(t.sessions))
	for s := range t.sessions {
		sessions = append(sessions, s)
	}
	t.sessions = make(map[*ShellSession]struct{})
	t.sessionsMu.Unlock()

	// Closing may invoke callbacks that unregister the session, so the lock is
	// released first.
	for _, s := range sessions {
		_ = s.Close()
	}
}

func (t *Shell) forgetSession(s *ShellSession) {
	t.sessionsMu.Lock()
	delete(t.sessions, s)
	t.sessionsMu.Unlock()
}

// ShellSession is one shell running in a PTY. The host pumps it between the shell and
// whatever transport the client connected with.
type ShellSession struct {
	owner  *Shell
	mu     sync.Mutex
	ptmx   *os.File
	cmd    *exec.Cmd
	closed bool
	done   chan struct{}
}

// Done is closed when the session ends, so the host can tear down its transport.
func (s *ShellSession) Done() <-chan struct{} { return s.done }

// Read reads shell output.
func (s *ShellSession) Read(b []byte) (int, error) {
	ptmx := s.pty()
	if ptmx == nil {
		return 0, os.ErrClosed
	}
	return ptmx.Read(b)
}

// Write writes client input to the shell.
func (s *ShellSession) Write(b []byte) (int, error) {
	ptmx := s.pty()
	if ptmx == nil {
		return 0, os.ErrClosed
	}
	return ptmx.Write(b)
}

// Resize applies a new window size to the PTY.
func (s *ShellSession) Resize(rows, cols int) error {
	ptmx := s.pty()
	if ptmx == nil {
		return os.ErrClosed
	}
	return pty.Setsize(ptmx, &pty.Winsize{
		Rows: uint16(rows),
		Cols: uint16(cols),
	})
}

// Close terminates the shell and releases the PTY. Safe to call more than once.
func (s *ShellSession) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	if s.ptmx != nil {
		// Interactive shells give foreground commands their own process group.
		// Use SyscallConn rather than Fd(), which would restore blocking mode.
		if raw, err := s.ptmx.SyscallConn(); err == nil {
			_ = raw.Control(func(fd uintptr) {
				if group, err := unix.IoctlGetInt(int(fd), unix.TIOCGPGRP); err == nil && group > 0 {
					_ = unix.Kill(-group, unix.SIGKILL)
				}
			})
		}
		_ = s.ptmx.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = unix.Kill(-s.cmd.Process.Pid, unix.SIGKILL)
		_ = s.cmd.Process.Kill()
		go func() { _ = s.cmd.Wait() }()
	}
	s.mu.Unlock()

	s.owner.forgetSession(s)
	close(s.done)
	return nil
}

func (s *ShellSession) pty() *os.File {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	return s.ptmx
}

// Start spawns the shell once the transport opens. A revoked session stays
// closed even if developer mode has since been enabled again.
func (s *ShellSession) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return os.ErrClosed
	}
	if !s.owner.devModeEnabled() {
		return ErrDevModeDisabled
	}
	if s.ptmx != nil {
		return nil
	}

	cmd := exec.Command(s.owner.shell)
	ptmx, err := pty.Start(cmd)
	if err != nil {
		return err
	}
	// PTYs default to blocking I/O; nonblocking mode lets Close interrupt Read.
	if err := unix.SetNonblock(int(ptmx.Fd()), true); err != nil {
		_ = cmd.Process.Kill()
		_ = ptmx.Close()
		_ = cmd.Wait()
		return err
	}
	s.cmd, s.ptmx = cmd, ptmx
	return nil
}
