package terminal

// Serial transport for /dev/ttyS0: line settings, port lifetime and the fan-out
// pump that feeds every attached viewer.

import (
	"errors"
	"io"
	"sync"
	"time"

	"kvm/internal/logging"

	"github.com/rs/zerolog"
	"go.bug.st/serial"
)

// ErrSerialClosed is returned when the device is not open.
var ErrSerialClosed = errors.New("serial port is not open")

const (
	// defaultPortPath is the console header the device exposes.
	defaultPortPath = "/dev/ttyS0"

	// serialSubscriberQueue is how many 1 KiB chunks are queued per viewer.
	serialSubscriberQueue = 64
)

// SerialOptions is what the host application provides. Every field is optional and
// falls back to the /dev/ttyS0 defaults.
type SerialOptions struct {
	// Path is the serial device to open. Optional, defaults to /dev/ttyS0.
	Path string
	// Mode is the line mode used for the first open. Optional, defaults to
	// 115200 8N1. The value is copied, the caller keeps ownership of its own.
	Mode *serial.Mode
	// Connected is the persisted user intent at startup: when true Start reopens
	// the port so the serial line survives reboots.
	Connected bool
	// Logger receives port events. Optional, defaults to a subsystem logger.
	Logger *zerolog.Logger
}

// DefaultSerialMode is the 115200 8N1 line mode the device ships with.
func DefaultSerialMode() *serial.Mode {
	return &serial.Mode{
		BaudRate: 115200,
		DataBits: 8,
		Parity:   serial.NoParity,
		StopBits: serial.OneStopBit,
	}
}

// SerialPort owns the serial line of one host application: the open handle, the user
// intent and the fan-out that feeds every attached viewer.
//
// Exactly one goroutine reads the device and fans the bytes out to every
// viewer. The tty layer hands each byte to only one reader, so per-connection
// readers would steal bytes from each other and make every viewer see a partial
// stream. The port lifetime follows the user intent (connectSerial /
// disconnectSerial), never the viewers.
type SerialPort struct {
	path   string
	logger *zerolog.Logger

	// enabled and mode hold the persisted user intent. They are written from the
	// RPC handlers only.
	enabled bool
	mode    *serial.Mode

	openMu sync.Mutex
	mu     sync.Mutex
	port   serial.Port
	subs   map[int]chan []byte
	nextID int
}

// NewSerialPort builds a SerialPort. The returned value is safe for concurrent use.
func NewSerialPort(opts *SerialOptions) *SerialPort {
	if opts == nil {
		opts = &SerialOptions{}
	}

	p := &SerialPort{
		path:    opts.Path,
		logger:  opts.Logger,
		enabled: opts.Connected,
		mode:    opts.Mode,
		subs:    make(map[int]chan []byte),
	}
	if p.path == "" {
		p.path = defaultPortPath
	}
	if p.logger == nil {
		p.logger = logging.GetSubsystemLogger("serial")
	}
	if p.mode == nil {
		p.mode = DefaultSerialMode()
	} else {
		mode := *p.mode
		p.mode = &mode
	}
	return p
}

// Start launches the single reader goroutine and reopens the port when the user
// left it connected, so the serial line survives reboots. A fresh install keeps
// the port closed until Connect is called.
func (p *SerialPort) Start() {
	go p.run()

	if p.enabled {
		if err := p.reopen(); err != nil {
			p.logger.Error().Err(err).Msg("Failed to restore serial port connection")
		}
	}
}

// Connected reports whether the user left the serial port connected.
func (p *SerialPort) Connected() bool { return p.enabled }

// SetConnected records the user intent.
func (p *SerialPort) SetConnected(v bool) { p.enabled = v }

// Mode returns the current serial line mode.
func (p *SerialPort) Mode() *serial.Mode { return p.mode }

// SetMode replaces the serial line mode. It only records the setting, reopening
// the device is up to the caller.
func (p *SerialPort) SetMode(m *serial.Mode) { p.mode = m }

// Device returns the current shared serial port, or nil when closed.
func (p *SerialPort) Device() serial.Port { return p.get() }

// IsOpen reports whether the device is currently open.
func (p *SerialPort) IsOpen() bool { return p.get() != nil }

// Write sends data to the serial device. It refuses without an open device so a
// viewer cannot reopen the line behind the user's back.
func (p *SerialPort) Write(b []byte) (int, error) {
	dev := p.get()
	if dev == nil {
		return 0, ErrSerialClosed
	}
	return dev.Write(b)
}

// Close closes and clears the shared serial port. Safe to call when the port is
// already closed.
func (p *SerialPort) Close() { p.closePort() }

// EnsureOpen opens the port only when it is closed. Reopening a port
// that is already open would drop whatever the kernel has already buffered.
func (p *SerialPort) EnsureOpen() error {
	p.openMu.Lock()
	defer p.openMu.Unlock()

	if p.get() != nil {
		return nil
	}
	return p.reopen()
}

func (p *SerialPort) reopen() error {
	p.closePort()

	dev, err := serial.Open(p.path, p.mode)
	if err != nil {
		p.logger.Error().
			Err(err).
			Str("path", p.path).
			Interface("mode", p.mode).
			Msg("Error opening serial port")
		return err
	}

	p.mu.Lock()
	p.port = dev
	p.mu.Unlock()

	p.logger.Info().
		Str("path", p.path).
		Interface("mode", p.mode).
		Msg("Serial port opened successfully")
	return nil
}

func (p *SerialPort) get() serial.Port {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.port
}

func (p *SerialPort) closePort() {
	p.mu.Lock()
	dev := p.port
	p.port = nil
	p.mu.Unlock()

	if dev != nil {
		_ = dev.Close()
	}
}

// run is the only reader of the serial port for the whole process lifetime.
func (p *SerialPort) run() {
	buf := make([]byte, 1024)
	for {
		dev := p.get()
		if dev == nil {
			// SerialPort closed (disconnected or no viewer yet).
			time.Sleep(20 * time.Millisecond)
			continue
		}

		n, err := dev.Read(buf)
		if err != nil {
			if err != io.EOF {
				p.logger.Warn().Err(err).Msg("Failed to read from serial port")
			}
			// The handle may have been replaced by a reopen; wait a moment and
			// pick up the current one instead of exiting.
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if n == 0 {
			continue
		}

		p.broadcast(buf[:n])
	}
}

// broadcast fans one chunk out to every viewer. It never blocks: a viewer that
// cannot keep up loses its oldest queued chunk instead of stalling the port.
func (p *SerialPort) broadcast(data []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(p.subs) == 0 {
		return
	}

	// buf is reused by the reader, so subscribers get their own copy.
	payload := make([]byte, len(data))
	copy(payload, data)

	for _, ch := range p.subs {
		select {
		case ch <- payload:
		default:
			// Slow viewer: drop the oldest chunk, keep the newest bytes.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- payload:
			default:
			}
		}
	}
}

// Attach registers a viewer and returns its id and the channel carrying device
// output. The channel is closed by Detach, so a viewer that goes away always
// releases its queue slot.
func (p *SerialPort) Attach() (int, <-chan []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.nextID++
	id := p.nextID
	ch := make(chan []byte, serialSubscriberQueue)
	p.subs[id] = ch

	return id, ch
}

// Detach removes a viewer. The port stays open: its lifetime follows the
// persisted user intent, so reloading the page must not drop the serial line.
func (p *SerialPort) Detach(id int) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if ch, ok := p.subs[id]; ok {
		delete(p.subs, id)
		close(ch)
	}
}
