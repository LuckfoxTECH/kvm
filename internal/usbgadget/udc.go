package usbgadget

import (
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"syscall"
	"time"
)

func getUdcs() []string {
	var udcs []string

	files, err := os.ReadDir("/sys/devices/platform/usbdrd")
	if err != nil {
		return nil
	}

	for _, file := range files {
		if !file.IsDir() || !strings.HasSuffix(file.Name(), ".usb") {
			continue
		}
		udcs = append(udcs, file.Name())
	}

	return udcs
}

func rebindUsb(udc string, ignoreUnbindError bool) error {
	err := os.WriteFile(path.Join(dwc3Path, "unbind"), []byte(udc), 0644)
	if err != nil && !ignoreUnbindError {
		return err
	}
	err = os.WriteFile(path.Join(dwc3Path, "bind"), []byte(udc), 0644)
	if err != nil {
		return err
	}
	return nil
}

func (u *UsbGadget) rebindUsb(ignoreUnbindError bool) error {
	u.log.Info().Str("udc", u.udc).Msg("rebinding USB gadget to UDC")
	return rebindUsb(u.udc, ignoreUnbindError)
}

// RebindUsb rebinds the USB gadget to the UDC.
func (u *UsbGadget) RebindUsb(ignoreUnbindError bool) error {
	u.configLock.Lock()
	defer u.configLock.Unlock()

	return u.withHIDRebind(func() error {
		return u.rebindUsb(ignoreUnbindError)
	})
}

// withHIDRebind excludes HID access for the duration of a controller rebind and
// waits for in-flight opens to drain, so no descriptor from the old generation
// survives into the new one.
func (u *UsbGadget) withHIDRebind(rebind func() error) error {
	u.hidLifecycle.Lock()
	defer u.hidLifecycle.Unlock()

	if err := u.hidOpens.wait(hidOpenDrainTimeout); err != nil {
		return err
	}

	// Rebinding recreates hidg nodes. Cached descriptors and their readers
	// belong to the previous controller generation even if they stay open.
	u.ResetHIDFiles()
	return rebind()
}

// usb2PhyDiscFile is the RV1106 usb2 phy disconnect flag. It reports link level
// disconnects, but it is not a reliable source for the gadget state: it has been
// observed reading DISCONNECTED while the host had already CONFIGURED the device.
const usb2PhyDiscFile = "/sys/devices/platform/ff3e0000.usb2-phy/disc"

// usbLinkStateFile is the dwc3 debugfs node naming the current link state ("On",
// "Suspend", ...). It is the only node that reflects a host suspend: the UDC
// state file keeps reading "configured" for the whole sleep, because the gadget
// stays enumerated and only the bus is suspended.
func usbLinkStateFile(udc string) string {
	return path.Join("/sys/kernel/debug/usb", udc, "link_state")
}

// usbLinkSuspended reports whether dwc3 currently sees the bus suspended. A
// missing debugfs node means "cannot tell" and reads as not suspended, so a
// kernel built without the dwc3 debugfs support keeps the old behaviour.
func usbLinkSuspended(udc string) bool {
	if udc == "" {
		return false
	}

	linkBytes, err := os.ReadFile(usbLinkStateFile(udc))
	if err != nil {
		return false
	}

	switch strings.TrimSpace(string(linkBytes)) {
	case "Suspend", "Suspended", "suspend", "suspended", "U3", "u3":
		return true
	default:
		return false
	}
}

// GetUsbState returns the current state of the USB gadget.
//
// The kernel's udc state is authoritative. The phy "disc" flag is only consulted
// when the kernel reports nothing useful, because using it first silently muted
// the whole input path: the host had CONFIGURED the gadget, every /dev/hidgN node
// existed, and the flag still said DISCONNECTED - so the app believed the device
// was unplugged and discarded every HID report until a reinit re-synced the phy.
func (u *UsbGadget) GetUsbState(enhancedDetection bool) (state string) {
	stateFile := path.Join("/sys/class/udc", u.udc, "state")
	stateBytes, err := os.ReadFile(stateFile)
	switch {
	case err == nil:
		state = strings.TrimSpace(string(stateBytes))
		if state == "" {
			// An empty read is as useless as a failed one, and returning it would
			// claim the gadget is ready and skip the fallback below.
			state = USBStateUnknown
		}
	case os.IsNotExist(err):
		state = USBStateNotAttached
	default:
		u.log.Trace().Err(err).Msg("failed to read usb state")
		state = USBStateUnknown
	}

	// A suspended bus is reported as its own state instead of "configured": the
	// host has stopped polling, so claiming it is connected keeps the status
	// indicator green while the machine is asleep. Only the endpoints are still
	// valid, which is exactly what the callers of the enhanced lookup need.
	if enhancedDetection && state == USBStateConfigured && usbLinkSuspended(u.udc) {
		return USBStateSuspended
	}

	if !enhancedDetection || (state != USBStateNotAttached && state != USBStateUnknown) {
		return state
	}

	// Nothing usable from the kernel: the phy flag at least separates "cable
	// unplugged" from "host has not configured us yet".
	discBytes, discErr := os.ReadFile(usb2PhyDiscFile)
	if discErr != nil {
		return state
	}
	if strings.TrimSpace(string(discBytes)) == "DISCONNECTED" {
		return USBStateNotAttached
	}
	return state
}

// WakeHost asks the UDC to signal a remote wakeup resume towards the host.
// The kernel's srp_store() discards the return value of usb_gadget_wakeup(), so
// a successful write only means the request was accepted.
func (u *UsbGadget) WakeHost() error {
	if u.udc == "" {
		return fmt.Errorf("no UDC bound to the gadget")
	}

	srpPath := path.Join("/sys/class/udc", u.udc, "srp")
	if err := os.WriteFile(srpPath, []byte("1"), 0); err != nil {
		return fmt.Errorf("write %s: %w", srpPath, err)
	}

	return nil
}

// HostLinkSuspended reports whether the host has the bus suspended. The UDC state
// cannot answer this (see GetUsbState), so callers that need to sequence a write
// against the resume have to ask dwc3 directly.
func (u *UsbGadget) HostLinkSuspended() bool {
	return usbLinkSuspended(u.udc)
}

// IsUDCBound reports whether USB emulation is actually available to the host.
//
// The dwc3 platform binding alone only proves the controller exists: configfs
// can still have no gadget bound to it, in which case every function stays
// invisible and the UDC reports "not attached". Both layers have to be present.
func (u *UsbGadget) IsUDCBound() (bool, error) {
	controllerPath := path.Join(dwc3Path, u.udc)
	if _, err := os.Stat(controllerPath); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("error checking USB emulation state: %w", err)
	}

	content, err := os.ReadFile(udcPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("error checking USB gadget UDC binding: %w", err)
	}

	bound := strings.TrimSpace(string(content))
	return bound != "" && bound != "none", nil
}

// ensureControllerBound makes sure the dwc3 controller is registered with its
// gadget side before anything tries to attach a gadget to it.
//
// Every recovery path in this package unbinds the controller at some point, and
// the configfs attach that follows then fails with -ENODEV. configfs reacts by
// clearing udc_name (gadget_dev_desc_UDC_store, drivers/usb/gadget/configfs.c),
// which also drops the driver off the pending list, so a later controller
// rebind does not bring the gadget back. Re-binding the controller first keeps
// that failure mode out of reach.
func (u *UsbGadget) ensureControllerBound() error {
	controllerPath := path.Join(dwc3Path, u.udc)

	if _, err := os.Stat(controllerPath); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("failed to stat dwc3 binding: %w", err)
	}

	u.log.Warn().
		Str("udc", u.udc).
		Msg("dwc3 controller is not bound, rebinding it before attaching the gadget")

	if err := u.BindUDCToDWC3(); err != nil {
		return fmt.Errorf("failed to rebind dwc3 controller %s: %w", u.udc, err)
	}

	return nil
}

// verifyUdcAttachment makes sure the gadget really ended up attached to the
// controller and repairs it when it did not.
//
// The transaction layer treats a failed attach as one more error to report, but
// configfs has already thrown the gadget away by then: udc_name is NULL and the
// driver is no longer on the pending list, so nothing retries on its own. One
// explicit write is enough to recover, which is cheaper than the full gadget
// rebuild this state used to require.
func (u *UsbGadget) verifyUdcAttachment() error {
	content, err := os.ReadFile(udcPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to read UDC binding: %w", err)
	}

	current := strings.TrimSpace(string(content))
	if current == u.udc {
		return nil
	}

	u.log.Warn().
		Str("current", current).
		Str("expected", u.udc).
		Msg("gadget is not attached to the UDC after configuration, binding it explicitly")

	if err := u.BindUDC(); err != nil {
		return fmt.Errorf("failed to attach gadget to UDC %s: %w", u.udc, err)
	}

	return nil
}

// RecoverUdcAttachment re-attaches the gadget to its controller without
// rebuilding it. It is the cheap path the watchdog uses: ensureControllerBound
// covers a controller that was left unbound, and verifyUdcAttachment covers a
// gadget that lost its udc_name to a failed attach.
func (u *UsbGadget) RecoverUdcAttachment() error {
	u.configLock.Lock()
	defer u.configLock.Unlock()

	// A watchdog task may have been admitted just before shutdown. The intent
	// must be checked under the same lock as DisableEmulation.
	if !u.emulationEnabled {
		return nil
	}

	// Re-attaching recreates the hidg nodes, so this path takes the same
	// exclusion a controller rebind takes. Without it an in-flight open or a
	// cached mouse descriptor from the previous generation survives into the
	// new one and silently swallows every report written through it.
	if err := u.withHIDRebind(func() error {
		if err := u.ensureControllerBound(); err != nil {
			return err
		}
		return u.verifyUdcAttachment()
	}); err != nil {
		return err
	}

	// The rebind cleared every HID descriptor. The keyboard is the one this
	// package owns and can reopen itself; opening it inside withHIDRebind would
	// deadlock, since openKeyboardHidFile takes hidLifecycle for reading.
	if err := u.OpenKeyboardHidFile(); err != nil {
		u.log.Warn().Err(err).Msg("failed to reopen keyboard hid file after recovery")
	}

	return nil
}

// BindUDC attaches the gadget to the controller.
//
// A plain write fails with -ENOTSUPP when the gadget carries a functionfs
// function that no daemon has written descriptors for yet: _ffs_func_bind()
// computes "full | high | super" from ffs->fs_descs_count and rejects the bind
// when all three are zero (drivers/usb/gadget/function/f_fs.c). That is exactly
// the state a controller rebind leaves behind - the rebind unbinds the ffs
// function, umtprd loses ep0 and exits, and the descriptors go with it - so with
// MTP enabled the attach has to bring a fresh daemon back and let it rewrite
// them before retrying. An already attached gadget reports -EBUSY instead, which
// bindUDCOnce treats as the state this call wants to reach.
func (u *UsbGadget) BindUDC() error {
	err := u.bindUDCOnce()
	if err == nil || !u.isGadgetConfigItemEnabled("mtp") {
		return err
	}

	u.log.Warn().Err(err).Msg("UDC attach failed with MTP enabled, restarting umtprd")
	u.restartMtpDaemon()

	lastErr := err
	for attempt := 0; attempt < 5; attempt++ {
		time.Sleep(time.Duration(200*(attempt+1)) * time.Millisecond)
		if lastErr = u.bindUDCOnce(); lastErr == nil {
			return nil
		}
	}
	return lastErr
}

func (u *UsbGadget) bindUDCOnce() error {
	err := os.WriteFile(udcPath, []byte(u.udc), 0644)
	if err == nil {
		return nil
	}

	if errors.Is(err, syscall.EBUSY) {
		// EBUSY covers two different situations: this gadget is already attached,
		// or another gadget owns the controller (usb_gadget_probe_driver() returns
		// it when udc->driver is set). Only the first is the state this call wants
		// to reach, so read the binding back instead of trusting the errno.
		if content, readErr := os.ReadFile(udcPath); readErr == nil {
			if strings.TrimSpace(string(content)) == u.udc {
				return nil
			}
		}
	}

	return fmt.Errorf("error binding UDC: %w", err)
}

// restartMtpDaemon rebuilds functionfs and starts a daemon that writes the
// descriptors the next UDC attach needs.
func (u *UsbGadget) restartMtpDaemon() {
	if err := mountFunctionFS(functionFSPath); err != nil {
		u.log.Error().Err(err).Msg("failed to restart umtprd on a fresh functionfs")
	}
}

// stopMtpDaemon stops umtprd if it is running.
func (u *UsbGadget) stopMtpDaemon() {
	stopUmtprd()
}

func (u *UsbGadget) BindUDCToDWC3() error {
	err := os.WriteFile(path.Join(dwc3Path, "bind"), []byte(u.udc), 0644)
	if err != nil {
		return fmt.Errorf("error binding UDC: %w", err)
	}
	return nil
}

// UnbindUDC detaches the gadget from the UDC.
//
// configfs reports -ENODEV from unregister_gadget() when the gadget is not
// attached to any controller (drivers/usb/gadget/configfs.c). That is exactly
// the state this call wants to reach, so it is not a failure.
func (u *UsbGadget) UnbindUDC() error {
	err := os.WriteFile(udcPath, []byte("none"), 0644)
	if err != nil {
		if errors.Is(err, syscall.ENODEV) || errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("error unbinding UDC: %w", err)
	}
	return nil
}

func (u *UsbGadget) UnbindUDCToDWC3() error {
	if _, err := os.Stat(path.Join(dwc3Path, u.udc)); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("error checking USB controller binding: %w", err)
	}
	err := os.WriteFile(path.Join(dwc3Path, "unbind"), []byte(u.udc), 0644)
	if err != nil {
		return fmt.Errorf("error unbinding UDC: %w", err)
	}
	return nil
}
