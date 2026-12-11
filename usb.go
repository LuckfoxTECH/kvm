package kvm

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kvm/internal/jiggler"
	"kvm/internal/mcp"
	"kvm/internal/usbgadget"
)

var gadget *usbgadget.UsbGadget
var reinitLock sync.Mutex
var isReinitializing bool

// system_info.img generation and mounting are separate steps that run
// concurrently at boot. Auto-mount waits on this channel so the image is never
// mounted while writeSystemInfoImg is still rewriting it.
var (
	systemInfoImgReadyMu sync.Mutex
	systemInfoImgReady   chan struct{}
)

// resetSystemInfoImgReady publishes a fresh readiness channel for the current
// writeSystemInfoImg run and returns it for the writer to close on completion.
func resetSystemInfoImgReady() chan struct{} {
	systemInfoImgReadyMu.Lock()
	defer systemInfoImgReadyMu.Unlock()
	systemInfoImgReady = make(chan struct{})
	return systemInfoImgReady
}

// waitSystemInfoImgReady blocks until the current system_info.img write finishes
// or the timeout expires.
func waitSystemInfoImgReady(timeout time.Duration) {
	systemInfoImgReadyMu.Lock()
	ready := systemInfoImgReady
	systemInfoImgReadyMu.Unlock()

	if ready == nil {
		return
	}

	select {
	case <-ready:
	case <-time.After(timeout):
		usbLogger.Warn().Msg("timed out waiting for system_info.img to be written")
	}
}

var reinitStartedAt time.Time
var reinitGeneration uint64

// reinitStaleTimeout is how long a rebuild may hold the reinitialization lock
// before another rebuild treats it as hung. A rebuild that blocks forever (for
// example waiting on hidLifecycle while a write never returns) used to latch the
// flag for the whole process lifetime, so every later rebuild - automatic or
// manual - was skipped until the program was restarted.
const reinitStaleTimeout = 45 * time.Second

const (
	// maxAutoReinitAttempts bounds how many gadget rebuilds the HID watchdog may
	// trigger without a single successful HID write in between. A persistent failure
	// (for example a host that rejects the keyboard report descriptor and never
	// configures the interface) would otherwise rebuild the gadget forever and keep
	// the bus re-enumerating.
	maxAutoReinitAttempts = 3
	// autoReinitMinInterval collapses the callbacks of a single outage into one
	// rebuild. Every HID device reports itself missing separately, so without this
	// three callbacks would burn the whole budget before a rebuild ever ran.
	autoReinitMinInterval = 5 * time.Second
	// autoReinitForgetAfter drops an old streak, so two outages half an hour apart
	// cannot add up into a brake.
	autoReinitForgetAfter = 30 * time.Minute
)

type autoReinitDecision int

const (
	autoReinitNow autoReinitDecision = iota
	autoReinitSkip
	autoReinitStop
)

var (
	autoReinitLock     sync.Mutex
	autoReinitAttempts int
	autoReinitLast     time.Time
)

// decideAutoReinit reports whether the HID watchdog may start another rebuild, and
// consumes one attempt when it may.
func decideAutoReinit() autoReinitDecision {
	autoReinitLock.Lock()
	defer autoReinitLock.Unlock()

	now := time.Now()
	if !autoReinitLast.IsZero() {
		if now.Sub(autoReinitLast) < autoReinitMinInterval {
			return autoReinitSkip
		}
		if now.Sub(autoReinitLast) > autoReinitForgetAfter {
			autoReinitAttempts = 0
		}
	}

	if autoReinitAttempts >= maxAutoReinitAttempts {
		return autoReinitStop
	}

	autoReinitAttempts++
	autoReinitLast = now
	return autoReinitNow
}

// resetAutoReinitBrake clears the streak. A HID write that reached the host proves
// the interface is configured again, and a manual rebuild is the way out when the
// brake did engage.
func resetAutoReinitBrake() {
	autoReinitLock.Lock()
	defer autoReinitLock.Unlock()

	autoReinitAttempts = 0
	autoReinitLast = time.Time{}
}

// onHidDeviceMissing notifies the client and, while the watchdog still has budget,
// rebuilds the gadget.
func onHidDeviceMissing(device string, err error) {
	usbLogger.Error().
		Str("device", device).
		Err(err).
		Msg("HID device missing, sending notification to client")

	if session := currentSession.Load(); session != nil {
		writeJSONRPCEvent("hidDeviceMissing", map[string]interface{}{
			"device": device,
			"error":  err.Error(),
		}, session)
	}

	switch decideAutoReinit() {
	case autoReinitSkip:
		usbLogger.Debug().Str("device", device).Msg("USB gadget rebuild already covers this outage, skipping HID watchdog request")
	case autoReinitStop:
		usbLogger.Error().
			Str("device", device).
			Int("attempts", maxAutoReinitAttempts).
			Msg("HID still missing after repeated USB gadget rebuilds, giving up until a HID write succeeds or the gadget is rebuilt manually")
	default:
		go func() {
			usbLogger.Info().Str("device", device).Msg("Attempting to reinitialize USB gadget due to missing HID device")
			if err := rpcReinitializeUsbGadget(); err != nil {
				usbLogger.Error().Err(err).Msg("Failed to auto-reinitialize USB gadget")
			}
		}()
	}
}

// initUsbGadget initializes the USB gadget.
// call it only after the config is loaded.
func initUsbGadget() {
	// report_desc is only read when the keyboard function is bound, so the
	// descriptor the persisted arrangement needs has to be selected before the
	// gadget is created.
	usbgadget.ApplyKeyboardReportDescForFormFactor(config.KeyboardFormFactor)

	resp, _ := rpcGetSDMountStatus()
	if resp.Status == SDMountOK {
		if err := writeUmtprdConfFile(true); err != nil {
			usbLogger.Error().Err(err).Msg("failed to write umtprd conf file")
		}
	} else {
		if err := writeUmtprdConfFile(false); err != nil {
			usbLogger.Error().Err(err).Msg("failed to write umtprd conf file")
		}
	}

	gadget = usbgadget.NewUsbGadget(
		"kvm",
		config.UsbDevices,
		config.UsbConfig,
		config.UsbEmulationEnabled,
		usbLogger,
	)

	gadget.SetOnKeyboardStateChange(func(state usbgadget.KeyboardState) {
		if session := currentSession.Load(); session != nil {
			writeJSONRPCEvent("keyboardLedState", state, session)
		}
	})

	// Device-truth keyboard state: the client highlights keys from this, not from
	// what it believes it sent, so left/right modifiers stay distinct.
	gadget.SetOnKeysDownChange(func(state usbgadget.KeysDownState) {
		if session := currentSession.Load(); session != nil {
			session.enqueueKeysDownState(state)
		}
	})

	// Set callback for HID device missing errors
	gadget.SetOnHidDeviceMissing(onHidDeviceMissing)

	// open the keyboard hid file to listen for keyboard events
	if err := gadget.OpenKeyboardHidFile(); err != nil && !usbgadget.IsHIDBenignError(err) {
		usbLogger.Error().Err(err).Msg("failed to open keyboard hid file")
	}

	go func() {
		for {
			checkUSBState()
			time.Sleep(2500 * time.Millisecond)
		}
	}()

	usbLogger.Info().Msgf("USB gadget initialized: %s", usbFingerprintText())
	startUsbHeartbeat()
	startUsbWatchdog()
}

// usbWatchdogInterval is how often the gadget attachment is re-checked. The
// recovery it performs is a couple of sysfs writes, so a short interval is
// cheap; waiting longer only leaves the host staring at a device that stopped
// responding.
const usbWatchdogInterval = 15 * time.Second

// startUsbWatchdog re-attaches the gadget when it drops while the user wants it
// on. Every attach path in this package can end with configfs holding a gadget
// that has no udc_name, and nothing retries on its own: the host then keeps a
// device that silently stopped answering until the gadget is rebuilt by hand.
func startUsbWatchdog() {
	go func() {
		for {
			time.Sleep(usbWatchdogInterval)
			runUsbWatchdogTick()
		}
	}()
}

func runUsbWatchdogTick() {
	currentGadget := gadget
	if currentGadget == nil || !currentGadget.EmulationEnabled() {
		return
	}

	bound, err := currentGadget.IsUDCBound()
	if err != nil {
		usbLogger.Warn().Err(err).Msg("USB watchdog: failed to read gadget attachment")
		return
	}
	if bound {
		return
	}

	usbLogger.Warn().Msg("USB watchdog: gadget is detached while emulation is enabled, re-attaching")
	if err := currentGadget.RecoverUdcAttachment(); err != nil {
		usbLogger.Error().Err(err).Msg("USB watchdog: failed to re-attach gadget")
	}
}

func initSystemInfo() {
	ready := resetSystemInfoImgReady()
	go func() {
		defer close(ready)
		for {
			if !networkState.HasIPAssigned() {
				vpnLogger.Warn().Msg("waiting for network get IPv4 address, will retry in 3 seconds")
				time.Sleep(3 * time.Second)
				continue
			} else {
				break
			}
		}
		err := writeSystemInfoImg()
		if err != nil {
			usbLogger.Error().Err(err).Msg("failed to create system_info.img")
		}
	}()
}

func initAutoMountImage() {
	if config.AutoMountImage == nil || config.AutoMountImage.Filename == "" {
		return
	}

	go func() {
		// Wait for network to be ready (max 30s)
		for i := 0; i < 10; i++ {
			if !networkState.HasIPAssigned() {
				vpnLogger.Warn().Msg("waiting for network for auto-mount, will retry in 3 seconds")
				time.Sleep(3 * time.Second)
				continue
			}
			break
		}

		// Snapshot the config: it can be cleared from the UI while we wait below,
		// and dereferencing config.AutoMountImage after that would panic.
		autoMount := config.AutoMountImage
		if autoMount == nil || autoMount.Filename == "" {
			usbLogger.Info().Msg("auto-mount config cleared meanwhile, skipping")
			return
		}

		// If source is SD, wait for SD card to be available (max 30s)
		if autoMount.Source == "sd" {
			sdReady := false
			for i := 0; i < 10; i++ {
				sdStatus, err := rpcGetSDMountStatus()
				if err == nil && sdStatus.Status == SDMountOK {
					sdReady = true
					break
				}
				usbLogger.Warn().Int("attempt", i+1).Msg("waiting for SD card for auto-mount")
				time.Sleep(3 * time.Second)
			}
			if !sdReady {
				usbLogger.Warn().Msg("SD card not available for auto-mount after 30s, skipping")
				return
			}
		}

		// Check if there's already a mounted image
		mediaState, _ := rpcGetVirtualMediaState()
		if mediaState != nil && mediaState.Filename != "" {
			usbLogger.Info().Msgf("auto-mount skipped: %s is already mounted", mediaState.Filename)
			return
		}

		// system_info.img is regenerated on every boot by writeSystemInfoImg; wait for
		// that to finish so the host never sees a half-written image.
		if autoMount.Filename == systemInfoImageFilename {
			waitSystemInfoImgReady(60 * time.Second)
		}

		// Determine mode from file extension
		mode := Disk
		if strings.HasSuffix(strings.ToLower(autoMount.Filename), ".iso") {
			mode = CDROM
		}

		// Retry briefly: system_info.img may not be on disk yet when the network
		// comes up before the image writer finished.
		const autoMountAttempts = 5
		var err error
		for attempt := 0; attempt < autoMountAttempts; attempt++ {
			if attempt > 0 {
				time.Sleep(3 * time.Second)
			}
			if autoMount.Source == "sd" {
				err = rpcMountWithSDStorage(autoMount.Filename, mode)
			} else {
				err = rpcMountWithStorage(autoMount.Filename, mode)
			}
			if err == nil {
				break
			}
			// Only a missing file is worth retrying; anything else is a hard error.
			if !strings.Contains(err.Error(), "file does not exist") && !strings.Contains(err.Error(), "no such file") {
				break
			}
			usbLogger.Warn().Err(err).Int("attempt", attempt+1).Msg("auto-mount failed, retrying")
		}
		if err != nil {
			usbLogger.Error().Err(err).Msgf("failed to auto-mount %s", autoMount.Filename)
			// Clear auto-mount config if file not found
			if strings.Contains(err.Error(), "file does not exist") || strings.Contains(err.Error(), "no such file") {
				usbLogger.Warn().Msg("auto-mount image not found, clearing auto-mount config")
				config.AutoMountImage = nil
				SaveConfig()
			}
		} else {
			usbLogger.Info().Msgf("auto-mounted %s as %s from %s", autoMount.Filename, mode, autoMount.Source)
		}
	}()
}

// USB evidence logging.
//
// The failures reaching this device are rare and leave nothing behind once the
// gadget is rebuilt, so the facts that separate them are emitted through the
// normal logger and can be copied off the terminal:
//   - usb_state / udc / configfs_udc / hidg nodes: which layer broke
//   - dropped reports: reports thrown away while the gadget was not ready, which
//     is why a lit but dead USB port used to be invisible
//   - write failures: the endpoint refused the report
var (
	usbDropCount     atomic.Uint64
	usbDropLastLog   atomic.Int64
	usbWriteErrCount atomic.Uint64
	usbWriteErrLast  atomic.Int64
)

// usbLogWindow limits how often a repeating symptom is logged, so a dead gadget
// cannot flood the console while still leaving the first occurrence in place.
const usbLogWindow = 5 * time.Second

// readSysFileText returns a sysfs/procfs value with the trailing newline removed.
func readSysFileText(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "<unreadable: " + err.Error() + ">"
	}
	return strings.TrimSpace(string(data))
}

// usbFingerprintText describes the USB layers that a report has to pass through.
// A host that sees nothing can fail at any of them, and they look identical from
// the outside: no UDC bound by configfs, a UDC the kernel reports as not attached,
// or a configured gadget whose /dev/hidgN nodes are missing.
func usbFingerprintText() string {
	parts := []string{"usb_state=" + getUSBStateCached()}

	if entries, err := os.ReadDir("/sys/class/udc"); err == nil {
		states := make([]string, 0, len(entries))
		for _, entry := range entries {
			name := entry.Name()
			states = append(states, name+":"+readSysFileText("/sys/class/udc/"+name+"/state"))
		}
		if len(states) == 0 {
			states = append(states, "<none>")
		}
		parts = append(parts, "udc=["+strings.Join(states, " ")+"]")
	} else {
		parts = append(parts, "udc=<error: "+err.Error()+">")
	}

	parts = append(parts, "configfs_udc="+readSysFileText("/sys/kernel/config/usb_gadget/kvm/UDC"))

	if gadget != nil {
		nodes := make([]string, 0, 4)
		for _, key := range []string{"keyboard", "absolute_mouse", "relative_mouse", "pen_touch"} {
			path := gadget.HidgNodePath(key)
			if path == "" {
				nodes = append(nodes, key+"=<unbound>")
				continue
			}
			if _, err := os.Stat(path); err != nil {
				path += "(absent)"
			}
			nodes = append(nodes, path)
		}
		parts = append(parts, "hidg=["+strings.Join(nodes, " ")+"]")
	} else {
		parts = append(parts, "hidg=<no gadget>")
	}

	return strings.Join(parts, " ")
}

// noteHidReportDropped records a report discarded because the gadget could not
// accept it. These drops are silent by design, so without this line a port that
// looks powered but moves nothing produces no evidence at all.
func noteHidReportDropped(device string) {
	total := usbDropCount.Add(1)
	now := time.Now().UnixNano()
	last := usbDropLastLog.Load()
	if now-last < int64(usbLogWindow) || !usbDropLastLog.CompareAndSwap(last, now) {
		return
	}
	usbLogger.Warn().
		Str("device", device).
		Str("usb_state", getUSBStateCached()).
		Uint64("dropped_total", total).
		Msgf("dropping HID reports, gadget not ready: %s", usbFingerprintText())
}

// noteHidWriteError records a report the endpoint refused. The first failure of a
// burst is logged with the state that produced it; the rest only bump the counter.
func noteHidWriteError(device string, err error) {
	total := usbWriteErrCount.Add(1)
	now := time.Now().UnixNano()
	last := usbWriteErrLast.Load()
	if now-last < int64(usbLogWindow) || !usbWriteErrLast.CompareAndSwap(last, now) {
		return
	}
	usbLogger.Warn().
		Err(err).
		Str("device", device).
		Str("usb_state", getUSBStateCached()).
		Uint64("failed_total", total).
		Msgf("HID report write failed: %s", usbFingerprintText())
}

// startUsbHeartbeat emits the USB fingerprint every 30s at debug level, so a
// capture taken while the console is being watched shows the state before a
// failure as well as after it. Enable it with the usb subsystem log level.
func startUsbHeartbeat() {
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				usbLogger.Debug().Msgf("USB heartbeat: %s dropped=%d write_failed=%d", usbFingerprintText(), usbDropCount.Load(), usbWriteErrCount.Load())
			case <-appCtx.Done():
				return
			}
		}
	}()
}

// rpcHidReport runs a HID write, skipping it while the gadget is detached and
// swallowing the transient errors produced by detach/rebind. device names the
// HID function for the diagnostics, so a dropped report is attributable.
func rpcHidReport(device string, fn func() error) error {
	if !usbReadyForHidReports() {
		noteHidReportDropped(device)
		return nil
	}

	err := fn()
	if err != nil {
		if usbgadget.IsHIDTemporarilyUnavailableError(err) {
			return nil
		}
		noteHidWriteError(device, err)
		return err
	}

	// The write reached the host, so the interface is configured and whatever made
	// HID disappear is over.
	resetAutoReinitBrake()
	return nil
}

func rpcKeyboardReport(modifier uint8, keys []uint8) error {
	return rpcHidReport("keyboard", func() error { return gadget.KeyboardReport(modifier, keys) })
}

func rpcKeypressReport(key uint8, press bool) error {
	return rpcHidReport("keyboard", func() error { return gadget.KeypressReport(key, press) })
}

func rpcKeypressKeepAlive() error {
	return rpcHidReport("keyboard", func() error { return gadget.KeypressKeepAlive() })
}

func rpcAbsMouseReport(x, y int, buttons uint8) error {
	return rpcHidReport("absolute_mouse", func() error { return gadget.AbsMouseReport(x, y, buttons) })
}

// rpcPenReport drives the pen collection of the pen/touch HID function. tip is a
// left click, barrel a right click, and inRange keeps the host tracking the
// position as a hover instead of ending the stroke.
func rpcPenReport(x, y int, tip, barrel, inRange bool, pressure uint8) error {
	return rpcHidReport("pen_touch", func() error {
		return gadget.PenReport(x, y, tip, barrel, inRange, pressure)
	})
}

// rpcTouchReport drives the touch screen collection of the pen/touch HID function.
// The contacts are the complete set of fingers currently down, so an empty slice
// releases everything.
func rpcTouchReport(contacts []usbgadget.TouchContact) error {
	return rpcHidReport("pen_touch", func() error { return gadget.TouchReport(contacts) })
}

func rpcRelMouseReport(dx, dy int8, buttons uint8) error {
	return rpcHidReport("relative_mouse", func() error { return gadget.RelMouseReport(dx, dy, buttons, 0) })
}

// rpcWheelReport sends a wheel report on whichever mouse function the gadget
// actually enabled, so the host never receives a report for a missing device.
// wheelY scrolls vertically, wheelX horizontally.
func rpcWheelReport(wheelY int8, wheelX int8) error {
	return rpcHidReport("wheel", func() error {
		if gadget.HasAbsoluteMouse() {
			return gadget.AbsMouseWheelReport(wheelY, wheelX)
		}
		return gadget.RelMouseWheelReport(wheelY, wheelX)
	})
}

func rpcGetKeyboardLedState() (state usbgadget.KeyboardState) {
	return gadget.GetKeyboardState()
}

const (
	usbStateNotAttached = "not attached"
	usbStateUnknown     = "unknown"
)

var (
	usbStateLock sync.RWMutex
	usbState     = usbStateUnknown
)

func getUSBStateCached() string {
	usbStateLock.RLock()
	defer usbStateLock.RUnlock()
	return usbState
}

// usbReadyForHidReports reports whether the gadget is enumerated and able to
// accept HID writes. Writing while detached only produces EPIPE noise.
func usbReadyForHidReports() bool {
	state := getUSBStateCached()
	return state != usbStateNotAttached && state != usbStateUnknown
}

func rpcGetUSBState() (state string) {
	return gadget.GetUsbState(config.UsbEnhancedDetection)
}

func triggerUSBStateUpdate() {
	state := getUSBStateCached()
	go func() {
		session := currentSession.Load()
		if session == nil {
			usbLogger.Info().Msg("No active RPC session, skipping update state update")
			return
		}
		writeJSONRPCEvent("usbState", state, session)
	}()
}

// ledRestoreBackoff throttles the LED-listener restore below. Opening the HID node
// can block for the full open timeout, and the state poll only runs every 2.5s, so
// retrying on every tick would both flood the log with a failure chain and starve
// the gadget rebind that has to run to bring the node back.
const ledRestoreBackoff = 30 * time.Second

var ledRestoreLastAttempt time.Time

func checkUSBState() {
	newState := gadget.GetUsbState(config.UsbEnhancedDetection)

	// Configuration updates recreate hidg nodes after the initial LED reader
	// starts. Restore it without waiting for the next keyboard input.
	if newState == usbgadget.USBStateConfigured && gadget.HasKeyboard() {
		if time.Since(ledRestoreLastAttempt) >= ledRestoreBackoff {
			ledRestoreLastAttempt = time.Now()
			if err := gadget.OpenKeyboardHidFile(); err != nil && !usbgadget.IsHIDBenignError(err) {
				usbLogger.Warn().Err(err).Msg("failed to restore keyboard LED listener")
			}
		}
	}

	usbStateLock.Lock()
	prevState := usbState
	changed := newState != prevState
	usbState = newState
	usbStateLock.Unlock()

	if !changed {
		return
	}

	usbLogger.Info().Str("from", prevState).Str("to", newState).Msg("USB state changed")
	if newState == usbgadget.USBStateNotAttached || newState == usbgadget.USBStateUnknown {
		// This is the moment the host stops seeing a usable device. The fingerprint
		// is the only record left once the automatic rebuild has run. "suspended" is
		// deliberately excluded: the host parking the bus is a normal sleep, not a
		// lost device, and the fingerprint dump would bury the real faults.
		usbLogger.Warn().Msgf("USB left the configured state: %s", usbFingerprintText())
	}
	requestDisplayUpdate(true)
	triggerUSBStateUpdate()
}

const (
	// The link comes back in tens of milliseconds, so poll rather than sleep a fixed
	// amount: the report is only deliverable once dwc3 reads the link as awake, and
	// a write issued before that blocks until its deadline and is dropped.
	usbWakeLinkPollInterval = 20 * time.Millisecond
	usbWakeLinkTimeout      = 500 * time.Millisecond
)

// rpcSendUsbWakeupSignal wakes the host over USB: a remote wakeup resume signal
// first, then a real keypress, because a resume alone does not power every
// host's display back up. There is no retry: a host on its way into S3 may still
// keep the link in U0 and refuse the resume, but the kernel already discards the
// result of usb_gadget_wakeup(), so a second write learns nothing new and only
// keeps the RPC dispatch blocked for another round of sleeps.
func rpcSendUsbWakeupSignal() error {
	currentGadget := gadget
	if currentGadget == nil {
		return fmt.Errorf("USB gadget is not initialized")
	}

	// The cached state only refreshes on the checkUSBState() poll, so it can still
	// say "not attached" for a host that has just come back, and dwc3 keeps the UDC
	// at "configured" for the whole sleep. Neither reading identifies the one state
	// this RPC exists for, so it deliberately sends unconditionally: the resume
	// request and the report are harmless when nobody is listening, and gating on a
	// stale reading dropped legitimate wakes.

	// The wake report below is injected input. Without the lease it could land in
	// the middle of a string typed by an MCP tool and scramble the text. A held
	// lease must not block the wake itself though: it only means somebody is
	// typing, and the report carries no keys.
	release, leaseErr := mcp.AcquireInput(mcp.OwnerWeb, mcp.DefaultInputHold)
	if leaseErr == nil {
		defer release()
	} else {
		usbLogger.Debug().Err(leaseErr).Msg("wake sent without the input lease")
	}

	// There is no retry: a host on its way into S3 may still keep the link in U0
	// and refuse the resume, but the kernel already discards the result of
	// usb_gadget_wakeup(), so a second write learns nothing new and only keeps the
	// RPC dispatch blocked for another round of sleeps.
	wakeErr := currentGadget.WakeHost()
	if wakeErr != nil {
		// dwc3 discards the wakeup result, so this error says more about timing than
		// about the host. The report below is independent of it and may still wake it.
		usbLogger.Warn().Err(wakeErr).Msg("USB remote wakeup request failed, sending the wake report anyway")
	}

	// f_hid has no wakeup_on_write on this kernel, so nothing reconnects the resume
	// with the transfer that follows it: waiting is the caller's job. Poll until the
	// host has the link back in U0 instead of sleeping a fixed guess.
	deadline := time.Now().Add(usbWakeLinkTimeout)
	for currentGadget.HostLinkSuspended() && time.Now().Before(deadline) {
		time.Sleep(usbWakeLinkPollInterval)
	}

	// Without the keyboard function there is no node to report on, and asking for
	// one would fail the whole wake even though the resume already went out.
	if !currentGadget.HasKeyboard() {
		usbLogger.Info().Err(wakeErr).Msg("sent USB remote wakeup (keyboard function disabled, no wake report)")
		return nil
	}

	if currentGadget.HostLinkSuspended() {
		usbLogger.Info().Err(wakeErr).Msg("sent USB remote wakeup (link still suspended, wake report skipped)")
		return nil
	}

	// An empty report, not a keypress: a key that is still down when the host
	// resumes is a stuck key on the freshly woken machine, and the key-up after it
	// cannot be delivered while the endpoint is still parked.
	reportErr := currentGadget.WakeReport()
	if reportErr != nil && !errors.Is(reportErr, usbgadget.ErrHIDDeviceNotConfigured) {
		return fmt.Errorf("send USB wake report: %w", reportErr)
	}
	resetAutoReinitBrake()

	usbLogger.Info().Err(wakeErr).Msg("sent USB remote wakeup and empty HID report")
	return nil
}

// rpcReinitializeUsbGadgetManually is the RPC entry point for a rebuild. It also
// releases the automatic-rebuild brake, which is the way out of a persistent HID
// failure without restarting the device.
func rpcReinitializeUsbGadgetManually() error {
	resetAutoReinitBrake()
	usbLogger.Info().Msgf("manual USB reinit requested: %s", usbFingerprintText())
	// A manual rebuild is the operator's way out of a wedged state, so it must not
	// be held back by the marker of a rebuild that never returned. Taking the lock
	// over immediately beats asking the user to pick a better moment: by then the
	// device is already unusable. Bumping the generation keeps the old attempt from
	// clearing the flag on behalf of this one if it ever wakes up.
	reinitLock.Lock()
	if isReinitializing {
		usbLogger.Warn().
			Dur("age", time.Since(reinitStartedAt)).
			Msg("manual rebuild takes over an in-flight USB gadget reinitialization")
		isReinitializing = false
		reinitGeneration++
	}
	reinitLock.Unlock()

	return rpcReinitializeUsbGadget()
}

// rpcReinitializeUsbGadget reinitializes the USB gadget
func rpcReinitializeUsbGadget() error {
	reinitLock.Lock()
	if isReinitializing {
		// A rebuild that never returns must not lock the device out of every future
		// rebuild until a restart. Once the marker is older than the stale timeout,
		// take the lock over and let this attempt run.
		if time.Since(reinitStartedAt) < reinitStaleTimeout {
			reinitLock.Unlock()
			usbLogger.Warn().Msg("USB gadget reinitialization already in progress, skipping")
			return nil
		}
		usbLogger.Warn().
			Dur("age", time.Since(reinitStartedAt)).
			Msg("stale USB gadget reinitialization detected, taking over")
	}
	isReinitializing = true
	reinitStartedAt = time.Now()
	// Generations keep a hung attempt that eventually returns from clearing the
	// flag that a newer attempt has already taken over.
	reinitGeneration++
	myGeneration := reinitGeneration
	reinitLock.Unlock()

	defer func() {
		reinitLock.Lock()
		if reinitGeneration == myGeneration {
			isReinitializing = false
		}
		reinitLock.Unlock()
	}()

	usbLogger.Info().Msg("reinitializing USB gadget (hard)")

	if gadget == nil {
		return fmt.Errorf("USB gadget not initialized")
	}

	// Log the state before teardown: after this point the old gadget is gone and
	// nothing can be recovered from it.
	usbLogger.Info().Msgf("USB state before reinit: %s", usbFingerprintText())

	mediaState, _ := rpcGetVirtualMediaState()
	if mediaState != nil && (mediaState.Filename != "" || mediaState.URL != "") {
		usbLogger.Info().Interface("mediaState", mediaState).Msg("virtual media mounted, unmounting before USB reinit")
		if err := unmountImage(false); err != nil {
			usbLogger.Warn().Err(err).Msg("failed to unmount virtual media before USB reinit")
		}
	}

	// Retire the old instance under its lifecycle lock. A queued watchdog task
	// must not resurrect it after a replacement has been constructed.
	if err := gadget.DisableEmulation(); err != nil {
		return fmt.Errorf("failed to detach USB gadget before reinitialization: %w", err)
	}

	// Recreate the gadget instance similar to program restart
	gadget = usbgadget.NewUsbGadget(
		"kvm",
		config.UsbDevices,
		config.UsbConfig,
		config.UsbEmulationEnabled,
		usbLogger,
	)

	// Reapply callbacks
	gadget.SetOnKeyboardStateChange(func(state usbgadget.KeyboardState) {
		if session := currentSession.Load(); session != nil {
			writeJSONRPCEvent("keyboardLedState", state, session)
		}
	})
	// The keys-down callback lives on the gadget instance, so a recreated gadget
	// must carry it over or the client stops receiving device-truth key state.
	gadget.SetOnKeysDownChange(func(state usbgadget.KeysDownState) {
		if session := currentSession.Load(); session != nil {
			session.enqueueKeysDownState(state)
		}
	})
	gadget.SetOnHidDeviceMissing(onHidDeviceMissing)

	// A deliberately detached gadget has no HID nodes to reopen.
	if config.UsbEmulationEnabled {
		if err := gadget.OpenKeyboardHidFile(); err != nil {
			usbLogger.Warn().Err(err).Msg("failed to open keyboard hid file after reinit")
		}
	}

	// Force a USB state update notification
	triggerUSBStateUpdate()

	initSystemInfo()
	initAutoMountImage()

	// A rebuild that never reached the host must not be announced as a success:
	// the gadget keeps the failure of its own Init and nothing else reports it.
	if err := gadget.InitError(); err != nil {
		usbLogger.Error().Err(err).Msg("USB gadget reinit failed: gadget was not rebuilt")
		return fmt.Errorf("USB gadget reinit failed: %w", err)
	}

	usbLogger.Info().Msg("USB gadget reinitialized successfully")
	usbLogger.Info().Msgf("USB state after reinit: %s", usbFingerprintText())
	return nil
}

// jiggler

// inputJiggler keeps the remote host awake while the device is enabled for it, but
// only when nobody is operating the device: the activity clock is the one the gadget
// resets on every HID report it actually sends, so a local operator and a remote MCP
// client both count as activity. The nudge goes through the same RPC call a client
// would use, which also refreshes that clock and keeps the pointer from being
// reported as inactive right after a jiggle.
var inputJiggler = jiggler.New(&jiggler.Options{
	Move: func(x, y int) error { return rpcAbsMouseReport(x, y, 0) },
	LastInput: func() time.Time {
		return gadget.GetLastUserInputTime()
	},
	Logger: logger,
})

// initJiggler starts the background nudge loop.
func initJiggler() {
	inputJiggler.Start()
}

// rpcSetJigglerState toggles the nudge loop.
func rpcSetJigglerState(enabled bool) {
	inputJiggler.SetEnabled(enabled)
}

// rpcGetJigglerState reports whether the nudge loop is allowed to run.
func rpcGetJigglerState() bool {
	return inputJiggler.Enabled()
}
