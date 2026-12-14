// Package nativeipc is the parent side of the control protocol spoken by the kvm_*
// helper processes: a unixpacket socket carrying sequence tagged requests and their
// replies, plus unsolicited events pushed by the child.
//
// The package lives under internal/ because the module path "kvm" is not importable
// from another module anyway. It is self contained on purpose: no dependency on the
// kvm application, so another project reuses it by copying this one file. The only
// external import is zerolog.
//
// Wire protocol, one JSON object per unixpacket datagram:
//
//	parent -> child   Action{action, seq, params}
//	child  -> parent  Response{seq, error, errno, result}    // a reply, seq != 0
//	child  -> parent  Response{event, data}                  // an event, seq == 0
//
// A reply and an event never share one message: a message with a seq is routed to
// the caller waiting for it and is never dispatched as an event.
package nativeipc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
)

// Action is one request sent to the helper process.
type Action struct {
	Action string                 `json:"action"`
	Seq    int32                  `json:"seq,omitempty"`
	Params map[string]interface{} `json:"params,omitempty"`
}

// Response is either the reply to an Action (Seq != 0) or an unsolicited event
// pushed by the helper process (Event != "").
type Response struct {
	Seq    int32                  `json:"seq,omitempty"`
	Error  string                 `json:"error,omitempty"`
	Errno  int32                  `json:"errno,omitempty"`
	Result map[string]interface{} `json:"result,omitempty"`
	Event  string                 `json:"event,omitempty"`
	Data   json.RawMessage        `json:"data,omitempty"`
}

// EventHandler receives an unsolicited event from the helper process.
type EventHandler func(event Response)

var seq int32 = 1

// nextSeq hands out the next control request sequence number. It is atomic because
// several control sockets reserve sequence numbers from concurrent goroutines.
func nextSeq() int32 {
	return atomic.AddInt32(&seq, 1)
}

const (
	defaultTimeout      = 5 * time.Second
	defaultRestartDelay = 10 * time.Second
	defaultMaxMessage   = 4096
)

// Options configures one helper service. Only Name is required in practice; the
// paths default to the kvm layout when left empty.
type Options struct {
	Name       string
	SocketPath string
	BinaryPath string
	CtrlType   string

	// Logger defaults to a no-op logger.
	Logger *zerolog.Logger

	// AppCtx returns the context that cancels the binary supervisor and kills the
	// helper process. It is a function, not a value, because a host usually builds
	// its context in main() while services are declared as package variables: read
	// lazily so the assignment in main() is visible. Defaults to
	// context.Background().
	AppCtx func() context.Context

	// Timeout bounds one request/reply round trip. Defaults to 5s.
	Timeout time.Duration
	// RestartDelay is the pause before restarting a helper that exited.
	// Defaults to 10s.
	RestartDelay time.Duration
	// MaxMessage bounds one protocol message. Defaults to 4096, the size the kvm
	// helper processes assume; a helper that sends larger replies needs more.
	MaxMessage int

	// SerializeCall holds the round trip lock for the whole request, for helpers
	// that cannot handle overlapping requests.
	SerializeCall bool
	// DropDuplicate discards a late reply instead of blocking the socket reader.
	DropDuplicate bool
	// LogDropped logs dropped replies; noisy for helpers that reply twice.
	LogDropped bool

	// Start launches the helper binary. It is the platform hook: a project that
	// needs process groups, log redirection or rlimits sets it here. Defaults to a
	// plain exec.Command.
	Start func(binaryPath string) (*exec.Cmd, error)

	// OnConnect runs once the ctrl client is registered.
	OnConnect func()
	// OnEvent dispatches an unsolicited event from the helper binary.
	OnEvent func(Response)
}

// Service owns one helper binary and its control socket.
type Service struct {
	name       string
	socketPath string
	binaryPath string
	ctrlType   string
	logger     *zerolog.Logger
	ctx        func() context.Context

	// start launches the helper binary. It is platform specific: see
	// startVideoBinary and friends in the host application.
	start func(binaryPath string) (*exec.Cmd, error)

	// Behaviour switches. Each one exists because the services did not agree when
	// the code was duplicated; the Options values reproduce the previous
	// per-service semantics.
	timeout       time.Duration // how long to wait for a reply
	restartDelay  time.Duration // pause before restarting a binary that exited
	serializeCall bool          // hold callMu for the whole round trip
	dropDuplicate bool          // drop a late reply instead of blocking the reader
	logDropped    bool          // log dropped replies (noisy services opt in)
	maxMessage    int           // read buffer size for one protocol message

	// onConnect runs once the ctrl client is registered.
	onConnect func()
	// onEvent dispatches an unsolicited event from the helper binary.
	onEvent func(Response)

	// callMu serializes round trips for services that cannot handle overlapping
	// requests. reqMu only guards the pending request table.
	callMu sync.Mutex
	reqMu  sync.Mutex
	// connMu guards the current connection independently of blocking writes, so
	// reconnecting can close the old socket and unblock its writer.
	connMu sync.Mutex
	// writeMu serializes writes on the socket.
	writeMu sync.Mutex

	conn    net.Conn
	ongoing map[int32]chan *Response

	cmd   *exec.Cmd
	cmdMu sync.Mutex

	listener  net.Listener
	connected chan struct{}
}

// New builds a service from opts, filling in the defaults described on Options.
func New(opts Options) *Service {
	s := &Service{
		name:          opts.Name,
		socketPath:    opts.SocketPath,
		binaryPath:    opts.BinaryPath,
		ctrlType:      opts.CtrlType,
		logger:        opts.Logger,
		ctx:           opts.AppCtx,
		start:         opts.Start,
		timeout:       opts.Timeout,
		restartDelay:  opts.RestartDelay,
		serializeCall: opts.SerializeCall,
		dropDuplicate: opts.DropDuplicate,
		logDropped:    opts.LogDropped,
		maxMessage:    opts.MaxMessage,
		onConnect:     opts.OnConnect,
		onEvent:       opts.OnEvent,
		ongoing:       make(map[int32]chan *Response),
		connected:     make(chan struct{}),
	}

	if s.logger == nil {
		nop := zerolog.Nop()
		s.logger = &nop
	}
	if s.ctx == nil {
		s.ctx = context.Background
	}
	if s.timeout <= 0 {
		s.timeout = defaultTimeout
	}
	if s.restartDelay <= 0 {
		s.restartDelay = defaultRestartDelay
	}
	if s.maxMessage <= 0 {
		s.maxMessage = defaultMaxMessage
	}
	if s.start == nil {
		s.start = func(binaryPath string) (*exec.Cmd, error) {
			return exec.Command(binaryPath), nil
		}
	}

	return s
}

// Name reports the service name used in log lines.
func (s *Service) Name() string { return s.name }

// SocketPath reports the control socket path the service was declared with.
func (s *Service) SocketPath() string { return s.socketPath }

// SetOnConnect replaces the connect hook. It exists so the host can wire hooks that
// reference the service variable itself without creating an initialization cycle.
func (s *Service) SetOnConnect(fn func()) { s.onConnect = fn }

// SetOnEvent replaces the event hook.
func (s *Service) SetOnEvent(fn func(Response)) { s.onEvent = fn }

// Call sends one control action and waits for its reply.
func (s *Service) Call(action string, params map[string]interface{}) (*Response, error) {
	if s.serializeCall {
		s.callMu.Lock()
		defer s.callMu.Unlock()
	}

	ctrlAction := Action{
		Action: action,
		Seq:    nextSeq(),
		Params: params,
	}

	responseChan := make(chan *Response, 1)
	s.reqMu.Lock()
	s.ongoing[ctrlAction.Seq] = responseChan
	s.reqMu.Unlock()

	jsonData, err := json.Marshal(ctrlAction)
	if err != nil {
		s.drop(ctrlAction.Seq)
		return nil, fmt.Errorf("error marshaling ctrl action: %w", err)
	}

	scopedLogger := s.logger.With().
		Str("action", ctrlAction.Action).
		Interface("params", ctrlAction.Params).Logger()

	scopedLogger.Debug().Msg("sending " + s.name + " ctrl action")

	if err := s.Write(jsonData); err != nil {
		s.drop(ctrlAction.Seq)
		return nil, errorfL(&scopedLogger, "error writing "+s.name+" ctrl message", err)
	}

	select {
	case response := <-responseChan:
		s.drop(ctrlAction.Seq)
		if response.Error != "" {
			return nil, errorfL(
				&scopedLogger,
				"error "+s.name+" response: %s",
				errors.New(response.Error),
			)
		}
		return response, nil
	case <-time.After(s.timeout):
		// The channel is never closed: a late reply must be dropped, not sent on a
		// closed channel (that panics the whole app).
		s.drop(ctrlAction.Seq)
		return nil, errorfL(&scopedLogger, "timeout waiting for response", nil)
	}
}

// drop unregisters a pending request. A reply arriving afterwards is discarded by
// deliver.
func (s *Service) drop(ctrlSeq int32) {
	s.reqMu.Lock()
	delete(s.ongoing, ctrlSeq)
	s.reqMu.Unlock()
}

// deliver hands a reply to the goroutine waiting for it. The channel is buffered, so
// the socket reader never blocks and never panics.
func (s *Service) deliver(ctrlSeq int32, response *Response) {
	s.reqMu.Lock()
	responseChan, ok := s.ongoing[ctrlSeq]
	s.reqMu.Unlock()
	if !ok {
		return
	}

	if !s.dropDuplicate {
		responseChan <- response
		return
	}

	select {
	case responseChan <- response:
	default:
		if s.logDropped {
			s.logger.Warn().Int32("seq", ctrlSeq).Msg("dropping " + s.name + " response for completed request")
		}
	}
}

// Write sends one already encoded protocol message on the ctrl socket.
func (s *Service) Write(message []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.connMu.Lock()
	conn := s.conn
	s.connMu.Unlock()

	if conn == nil {
		return fmt.Errorf("%s socket not connected", s.name)
	}
	_, err := conn.Write(message)
	return err
}

// WaitConnected blocks until a ctrl client has registered.
func (s *Service) WaitConnected() {
	<-s.connected
}

// StartServer listens on a unixpacket socket and hands every accepted connection to
// handleClient in its own goroutine.
func (s *Service) StartServer(socketPath string, handleClient func(net.Conn), isCtrl bool) net.Listener {
	scopedLogger := s.logger.With().
		Str("socket_path", socketPath).
		Logger()

	// Remove the socket file if it already exists
	if _, err := os.Stat(socketPath); err == nil {
		if err := os.Remove(socketPath); err != nil {
			scopedLogger.Warn().Err(err).Msg("failed to remove existing socket file")
			os.Exit(1)
		}
	}

	listener, err := net.Listen("unixpacket", socketPath)
	if err != nil {
		scopedLogger.Warn().Err(err).Msg("failed to start server")
		os.Exit(1)
	}

	scopedLogger.Info().Msg("server listening")

	go func() {
		for {
			scopedLogger.Debug().Msg("waiting for client connection")
			conn, err := listener.Accept()

			if err != nil {
				scopedLogger.Warn().Err(err).Msg("failed to accept socket")
				continue
			}
			scopedLogger.Info().Str("remote_addr", conn.RemoteAddr().String()).Msg("new client connection accepted")
			if isCtrl {
				// check if the channel is closed
				select {
				case <-s.connected:
					scopedLogger.Debug().Msg(s.name + " ctrl client reconnected")
				default:
					close(s.connected)
					scopedLogger.Debug().Msg("first " + s.name + " ctrl socket client connected")
				}
			}

			go handleClient(conn)
		}
	}()

	return listener
}

// HandleCtrl serves one ctrl socket connection: replies are routed to the waiting
// caller and unsolicited events are dispatched to the event hook.
func (s *Service) HandleCtrl(conn net.Conn) {
	defer func() {
		s.connMu.Lock()
		if s.conn == conn {
			s.conn = nil
		}
		s.connMu.Unlock()
		_ = conn.Close()
	}()

	scopedLogger := s.logger.With().
		Str("addr", conn.RemoteAddr().String()).
		Str("type", s.ctrlType).
		Logger()

	scopedLogger.Info().Msg(s.name + " socket client connected")

	s.connMu.Lock()
	oldConn := s.conn
	s.conn = conn
	s.connMu.Unlock()

	if oldConn != nil {
		scopedLogger.Debug().Msg("closing existing " + s.name + " socket connection")
		_ = oldConn.Close()
	}

	if s.onConnect != nil {
		s.onConnect()
	}

	readBuf := make([]byte, s.maxMessage)
	for {
		n, err := conn.Read(readBuf)
		if err != nil {
			scopedLogger.Warn().Err(err).Msg("error reading from " + s.name + " sock")
			break
		}

		ctrlResp := Response{}
		if err := json.Unmarshal(readBuf[:n], &ctrlResp); err != nil {
			scopedLogger.Warn().Err(err).Str("data", string(readBuf[:n])).Msg("error parsing " + s.name + " sock msg")
			continue
		}
		scopedLogger.Trace().Interface("data", ctrlResp).Msg(s.name + " sock msg")

		if ctrlResp.Seq != 0 {
			s.deliver(ctrlResp.Seq, &ctrlResp)
		}

		// A reply is never an event; dispatching it as one would feed it into the
		// event handler as an unknown action.
		if ctrlResp.Event == "" {
			continue
		}
		if s.onEvent != nil {
			s.onEvent(ctrlResp)
		}
	}

	scopedLogger.Debug().Msg(s.name + " sock disconnected")
}

// StartBinary launches the helper binary and records the process.
func (s *Service) StartBinary(binaryPath string) (*exec.Cmd, error) {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()

	cmd, err := s.start(binaryPath)
	if err != nil {
		return nil, err
	}
	s.cmd = cmd
	return cmd, nil
}

// RestartBinary waits restartDelay and launches the helper binary again.
func (s *Service) RestartBinary(binaryPath string) error {
	time.Sleep(s.restartDelay)
	// restart the binary
	s.logger.Info().Msg("restarting " + s.name + " binary")
	cmd, err := s.start(binaryPath)
	if err != nil {
		s.logger.Warn().Err(err).Msg("failed to restart binary")
	}
	s.cmd = cmd
	return err
}

// Supervise blocks until the running helper exits and restarts it.
func (s *Service) Supervise(binaryPath string) error {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()

	if s.cmd == nil || s.cmd.Process == nil {
		return s.RestartBinary(binaryPath)
	}

	err := s.cmd.Wait()

	if err == nil {
		s.logger.Info().Err(err).Msg("kvm_" + s.name + " binary exited with no error")
	} else if exiterr, ok := err.(*exec.ExitError); ok {
		s.logger.Warn().Int("exit_code", exiterr.ExitCode()).Msg("kvm_" + s.name + " binary exited with error")
	} else {
		s.logger.Warn().Err(err).Msg("kvm_" + s.name + " binary exited with unknown error")
	}

	return s.RestartBinary(binaryPath)
}

// Run starts the helper binary, supervises it in the background and kills it when the
// app context is cancelled.
func (s *Service) Run() error {
	binaryPath := s.binaryPath
	ctx := s.ctx()

	// Make the binary executable
	if err := os.Chmod(binaryPath, 0755); err != nil {
		return fmt.Errorf("failed to make binary executable: %w", err)
	}
	// Run the binary in the background
	cmd, err := s.StartBinary(binaryPath)
	if err != nil {
		return fmt.Errorf("failed to start binary: %w", err)
	}

	// check if the binary is still running every 10 seconds
	go func() {
		for {
			select {
			case <-ctx.Done():
				s.logger.Info().Msg("stopping " + s.name + " binary supervisor")
				return
			default:
				err := s.Supervise(binaryPath)
				if err != nil {
					s.logger.Warn().Err(err).Msg("failed to supervise " + s.name + " binary")
					time.Sleep(1 * time.Second) // Add a short delay to prevent rapid successive calls
				}
			}
		}
	}()

	go func() {
		<-ctx.Done()
		s.logger.Info().Int("pid", cmd.Process.Pid).Msg("killing process")
		err := cmd.Process.Kill()
		if err != nil {
			s.logger.Warn().Err(err).Msg("failed to kill process")
			return
		}
	}()

	s.logger.Info().Int("pid", cmd.Process.Pid).Msg("kvm_" + s.name + " binary started")

	return nil
}

// errorfL logs err with the scoped logger and returns an error that carries it. It is
// a copy of the host application helper so this file stays free of host imports.
func errorfL(l *zerolog.Logger, format string, err error, args ...interface{}) error {
	if l == nil {
		nop := zerolog.Nop()
		l = &nop
	}

	l.Error().Err(err).Msgf(format, args...)

	if err == nil {
		return fmt.Errorf(format, args...)
	}

	errMsg := err.Error() + ": %v"
	errArgs := append(args, err)

	return fmt.Errorf(errMsg, errArgs...)
}
