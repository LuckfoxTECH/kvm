// Package nbd exports a byte backend as a local block device.
//
// The device is a pair of unix sockets and the kernel's nbd driver: the package
// serves the backend over one socket with the NBD protocol and connects the
// kernel client to it over the other, so the backend appears as /dev/nbd0. It
// knows nothing about what the bytes mean -- pass any Backend and it becomes a
// disk.
package nbd

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"

	"github.com/pojntfx/go-nbd/pkg/server"
	"github.com/rs/zerolog"
)

const (
	// defaultSocketPath is the unix socket the server and the kernel client meet
	// on.
	defaultSocketPath = "/var/run/nbd.socket"
	// defaultDevicePath is the kernel block device the client attaches to.
	defaultDevicePath = "/dev/nbd0"
	// defaultExportName is the name the export is published under. The client has
	// to ask for the same one.
	defaultExportName = "kvm"
)

// Backend is the storage an export serves. WriteAt is part of the interface
// because the NBD protocol negotiates it, an export can still be read-only: see
// Options.ReadOnly.
type Backend interface {
	io.ReaderAt
	io.WriterAt
	Size() (int64, error)
	Sync() error
}

// Options is what the caller provides.
type Options struct {
	// Backend is the storage to export. Required.
	Backend Backend
	// Logger receives the connection lifecycle of both ends. Required.
	Logger *zerolog.Logger

	// SocketPath and DevicePath override the defaults. Optional.
	SocketPath string
	DevicePath string
	// ExportName overrides the name the export is published under. Optional.
	ExportName string

	// ReadOnly denies writes to the export. Optional, a write from the kernel
	// then fails instead of reaching the backend.
	ReadOnly bool
}

// Device serves one backend as one block device. Build it with New, then call
// Start once.
type Device struct {
	opts Options

	listener   net.Listener
	serverConn net.Conn
	clientConn net.Conn
	dev        *os.File

	l *zerolog.Logger
}

// New prepares a device. Nothing is opened until Start.
func New(opts *Options) *Device {
	if opts == nil {
		opts = &Options{}
	}
	if opts.SocketPath == "" {
		opts.SocketPath = defaultSocketPath
	}
	if opts.DevicePath == "" {
		opts.DevicePath = defaultDevicePath
	}
	if opts.ExportName == "" {
		opts.ExportName = defaultExportName
	}

	d := &Device{opts: *opts}
	if d.opts.Logger != nil {
		scoped := opts.Logger.With().
			Str("socket_path", d.opts.SocketPath).
			Str("device_path", d.opts.DevicePath).
			Logger()
		d.l = &scoped
	}
	return d
}

// socketPath is where the two ends of this device meet.
func (d *Device) socketPath() string { return d.opts.SocketPath }

// Start attaches the backend to the block device and returns once both ends are
// connected. It fails the same way for a missing driver, a backend that cannot
// report its size and a socket that cannot be created.
func (d *Device) Start() error {
	if d.opts.Backend == nil {
		return errors.New("nbd: no backend")
	}
	if _, err := d.opts.Backend.Size(); err != nil {
		return fmt.Errorf("nbd: backend has no size: %w", err)
	}

	if _, err := os.Stat(d.opts.DevicePath); os.IsNotExist(err) {
		return fmt.Errorf("nbd: device %s does not exist, is the nbd module loaded", d.opts.DevicePath)
	}

	dev, err := os.Open(d.opts.DevicePath)
	if err != nil {
		return fmt.Errorf("nbd: cannot open %s: %w", d.opts.DevicePath, err)
	}
	d.dev = dev

	// a socket file left behind by a previous run would make Listen fail
	if _, err := os.Stat(d.opts.SocketPath); err == nil {
		if err := os.Remove(d.opts.SocketPath); err != nil {
			_ = d.dev.Close()
			d.dev = nil
			return fmt.Errorf("nbd: cannot remove stale socket %s: %w", d.opts.SocketPath, err)
		}
	}

	d.listener, err = net.Listen("unix", d.opts.SocketPath)
	if err != nil {
		_ = d.dev.Close()
		d.dev = nil
		return fmt.Errorf("nbd: cannot listen on %s: %w", d.opts.SocketPath, err)
	}

	d.clientConn, err = net.Dial("unix", d.opts.SocketPath)
	if err != nil {
		_ = d.listener.Close()
		return fmt.Errorf("nbd: cannot dial %s: %w", d.opts.SocketPath, err)
	}

	d.serverConn, err = d.listener.Accept()
	if err != nil {
		_ = d.clientConn.Close()
		_ = d.listener.Close()
		return fmt.Errorf("nbd: cannot accept on %s: %w", d.opts.SocketPath, err)
	}

	go d.runServerConn()
	go d.runClientConn()
	return nil
}

// runServerConn serves the backend to the kernel client until the connection
// closes.
func (d *Device) runServerConn() {
	err := server.Handle(
		d.serverConn,
		[]*server.Export{
			{
				Name:        d.opts.ExportName,
				Description: "",
				Backend:     d.opts.Backend,
			},
		},
		&server.Options{
			ReadOnly:           d.opts.ReadOnly,
			MinimumBlockSize:   uint32(1024),
			PreferredBlockSize: uint32(4 * 1024),
			MaximumBlockSize:   uint32(16 * 1024),
			SupportsMultiConn:  false,
		})

	d.logInfo(err, "nbd server exited")
}

// logInfo reports a connection that ended. A nil logger is tolerated so a caller
// that does not care about the lifecycle does not have to pass one.
func (d *Device) logInfo(err error, msg string) {
	if d.l == nil {
		return
	}
	d.l.Info().Err(err).Msg(msg)
}

// logWarn reports a teardown problem.
func (d *Device) logWarn(err error, msg string) {
	if d.l == nil {
		return
	}
	d.l.Warn().Err(err).Msg(msg)
}
