package usbgadget

import (
	"sync/atomic"
	"time"
)

// lastUserInputNow holds the boot time until the first report arrives, so a
// fresh gadget has a sane activity clock instead of the zero time.
var lastUserInputNow = atomic.Int64{}

func init() {
	lastUserInputNow.Store(time.Now().UnixNano())
}

func (u *UsbGadget) resetUserInputTime() {
	u.lastUserInput.Store(time.Now().UnixNano())
}

// GetLastUserInputTime reports when the device last sent a HID report, which is
// what "the user is operating the device" means here.
func (u *UsbGadget) GetLastUserInputTime() time.Time {
	if ns := u.lastUserInput.Load(); ns != 0 {
		return time.Unix(0, ns)
	}
	return time.Unix(0, lastUserInputNow.Load())
}
