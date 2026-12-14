//go:build linux

package nbd

import (
	"github.com/pojntfx/go-nbd/pkg/client"
)

// runClientConn connects the kernel block device to the socket the server side
// listens on, which is what makes the backend visible as a disk.
func (d *Device) runClientConn() {
	err := client.Connect(d.clientConn, d.dev, &client.Options{
		ExportName: d.opts.ExportName,
		BlockSize:  uint32(4 * 1024),
	})
	d.logInfo(err, "nbd client exited")
}

// Close detaches the block device and closes every socket. It is safe to call on
// a device that never started.
func (d *Device) Close() {
	if d.dev != nil {
		if err := client.Disconnect(d.dev); err != nil {
			d.logWarn(err, "error disconnecting nbd client")
		}
		_ = d.dev.Close()
		d.dev = nil
	}
	if d.listener != nil {
		_ = d.listener.Close()
	}
	if d.clientConn != nil {
		_ = d.clientConn.Close()
	}
	if d.serverConn != nil {
		_ = d.serverConn.Close()
	}
}
