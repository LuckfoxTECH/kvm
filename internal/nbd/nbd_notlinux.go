//go:build !linux

package nbd

// The nbd driver only exists on Linux. The stubs keep the package compiling for
// a host build and fail loudly in the log instead of taking the process down.

// runClientConn reports that this platform has no nbd client.
func (d *Device) runClientConn() {
	if d.l != nil {
		d.l.Error().Msg("nbd: platform not supported")
	}
}

// Close releases what Start opened; there is nothing to release here.
func (d *Device) Close() {}
