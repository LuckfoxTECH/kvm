package kvm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"kvm/internal/firewall"
)

var currentScreen = "ui_Boot_Screen"
var backlightState = 0 // 0 - NORMAL, 1 - DIMMED, 2 - OFF

var (
	dimTicker *time.Ticker
	offTicker *time.Ticker
)

// backlightFadeMu serialises backlight ramps so two fades cannot interleave.
var backlightFadeMu sync.Mutex

// backlightOffSince stores the unix nano timestamp of the last fade to black, or 0
// when the display is lit. Touch events inside displayOffTouchGuard are ignored so
// the finger that switched the display off cannot wake it up again.
var backlightOffSince atomic.Int64

const (
	touchscreenDevice     string = "/dev/input/event0"
	backlightControlClass string = "/sys/class/backlight/backlight/brightness"

	// displayFadeDuration is how long the backlight takes to ramp to the target
	// level when the display is switched off.
	displayFadeDuration = 200 * time.Millisecond
	// displayFadeStep is the delay between two brightness writes of a fade.
	displayFadeStep = 20 * time.Millisecond
	// displayOffTouchGuard ignores touch input right after the display went dark.
	displayOffTouchGuard = time.Second
)

func switchToScreen(screen string) {
	_, err := CallDisplayCtrlAction("lv_scr_load", map[string]interface{}{"obj": screen})
	if err != nil {
		displayLogger.Warn().Err(err).Str("screen", screen).Msg("failed to switch to screen")
		return
	}
	currentScreen = screen
}

var displayedTexts = make(map[string]string)

func lvObjSetState(objName string, state string) (*CtrlResponse, error) {
	return CallDisplayCtrlAction("lv_obj_set_state", map[string]interface{}{"obj": objName, "state": state})
}

func lvObjAddFlag(objName string, flag string) (*CtrlResponse, error) {
	return CallDisplayCtrlAction("lv_obj_add_flag", map[string]interface{}{"obj": objName, "flag": flag})
}

func lvObjClearFlag(objName string, flag string) (*CtrlResponse, error) {
	return CallDisplayCtrlAction("lv_obj_clear_flag", map[string]interface{}{"obj": objName, "flag": flag})
}

func lvObjHide(objName string) (*CtrlResponse, error) {
	return lvObjAddFlag(objName, "LV_OBJ_FLAG_HIDDEN")
}

func lvObjShow(objName string) (*CtrlResponse, error) {
	return lvObjClearFlag(objName, "LV_OBJ_FLAG_HIDDEN")
}

func lvObjSetOpacity(objName string, opacity int) (*CtrlResponse, error) { // nolint:unused
	return CallDisplayCtrlAction("lv_obj_set_style_opa_layered", map[string]interface{}{"obj": objName, "opa": opacity})
}

func lvObjFadeIn(objName string, duration uint32) (*CtrlResponse, error) {
	return CallDisplayCtrlAction("lv_obj_fade_in", map[string]interface{}{"obj": objName, "time": duration})
}

func lvObjFadeOut(objName string, duration uint32) (*CtrlResponse, error) {
	return CallDisplayCtrlAction("lv_obj_fade_out", map[string]interface{}{"obj": objName, "time": duration})
}

func lvLabelSetText(objName string, text string) (*CtrlResponse, error) {
	return CallDisplayCtrlAction("lv_label_set_text", map[string]interface{}{"obj": objName, "text": text})
}

func lvImgSetSrc(objName string, src string) (*CtrlResponse, error) {
	return CallDisplayCtrlAction("lv_img_set_src", map[string]interface{}{"obj": objName, "src": src})
}

func lvDispSetRotation(rotation string) (*CtrlResponse, error) {
	return CallDisplayCtrlAction("lv_disp_set_rotation", map[string]interface{}{"rotation": rotation})
}

func lvObjSetStyleBgColor(objName string, color string) (*CtrlResponse, error) {
	return CallDisplayCtrlAction("lv_obj_set_style_bg_color", map[string]interface{}{"obj": objName, "color": color})
}

func updateLabelIfChanged(objName string, newText string) {
	if newText != "" && newText != displayedTexts[objName] {
		_, _ = lvLabelSetText(objName, newText)
		displayedTexts[objName] = newText
	}
}

func switchToScreenIfDifferent(screenName string) {
	if currentScreen != screenName {
		displayLogger.Info().Str("from", currentScreen).Str("to", screenName).Msg("switching screen")
		switchToScreen(screenName)
	}
}

var (
	cloudBlinkLock    sync.Mutex = sync.Mutex{}
	cloudBlinkStopped bool
	cloudBlinkTicker  *time.Ticker
)

func updateDisplay() {
	updateLabelIfChanged("Version_Hostname_Label", hwBox.Hostname())

	usbStateValue := getUSBStateCached()
	if usbStateValue == "configured" {
		_, _ = lvObjSetState("Main", "USB_CONNECTED")
	} else {
		_, _ = lvObjSetState("Main", "USB_DISCONNECTED")
	}
	_ = os.WriteFile("/userdata/usb_state", []byte(usbStateValue), 0644)

	if lastVideoState.Ready {
		_, _ = lvObjSetState("Main", "HDMI_CONNECTED")
		_ = os.WriteFile("/userdata/hdmi_state", []byte("connected"), 0644)
	} else {
		_, _ = lvObjSetState("Main", "HDMI_DISCONNECTED")
		_ = os.WriteFile("/userdata/hdmi_state", []byte("disconnected"), 0644)
	}

	pushMainNetworkState()
	pushNetworkDetail()
	pushUsbDetail()
}

var (
	displayInited     = false
	displayUpdateLock = sync.Mutex{}
	waitDisplayUpdate = sync.Mutex{}
)

func requestDisplayUpdate(shouldWakeDisplay bool) {
	displayUpdateLock.Lock()
	defer displayUpdateLock.Unlock()

	if !displayInited {
		displayLogger.Info().Msg("display not inited, skipping updates")
		return
	}
	go func() {
		if shouldWakeDisplay {
			wakeDisplay(false)
		}
		displayLogger.Debug().Msg("display updating")
		//TODO: only run once regardless how many pending updates
		updateDisplay()
	}()
}

func waitCtrlAndRequestDisplayUpdate(shouldWakeDisplay bool) {
	waitDisplayUpdate.Lock()
	defer waitDisplayUpdate.Unlock()

	waitDisplayCtrlClientConnected()
	requestDisplayUpdate(shouldWakeDisplay)
}

func updateStaticContents() {
	//contents that never change
	_, appVersion, err := GetLocalVersion()
	if err == nil {
		updateLabelIfChanged("Version_App_Version_Label", appVersion.String())
	}
}

// readDisplayBrightness returns the current hardware backlight level, it returns
// false when the backlight class cannot be read.
func readDisplayBrightness() (int, bool) {
	data, err := os.ReadFile(backlightControlClass)
	if err != nil {
		return 0, false
	}
	level, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, false
	}
	return level, true
}

// writeDisplayBrightness writes a raw backlight level without logging.
func writeDisplayBrightness(brightness int) error {
	if brightness > 200 || brightness < 0 {
		return errors.New("brightness value out of bounds, must be between 0 and 200")
	}

	if _, err := os.Stat(backlightControlClass); errors.Is(err, os.ErrNotExist) {
		return errors.New("brightness value cannot be set, possibly not running on KVM hardware")
	}

	return os.WriteFile(backlightControlClass, []byte(strconv.Itoa(brightness)), 0644)
}

// fadeDisplayBrightness ramps the backlight from its current level to target in
// small steps, so switching the display off fades out instead of snapping.
func fadeDisplayBrightness(target int, duration time.Duration) error {
	backlightFadeMu.Lock()
	defer backlightFadeMu.Unlock()

	from, ok := readDisplayBrightness()
	if !ok {
		return writeDisplayBrightness(target)
	}
	if from == target {
		return nil
	}

	steps := int(duration / displayFadeStep)
	if steps < 1 {
		steps = 1
	}

	for i := 1; i <= steps; i++ {
		level := from + (target-from)*i/steps
		if err := writeDisplayBrightness(level); err != nil {
			return err
		}
		time.Sleep(displayFadeStep)
	}

	return nil
}

// switchDisplayOff fades the backlight out and arms the touch guard so the
// releasing finger cannot switch the display back on.
func switchDisplayOff() {
	if err := fadeDisplayBrightness(0, displayFadeDuration); err != nil {
		displayLogger.Warn().Err(err).Msg("failed to switch display off")
	}

	// Make sure the panel is really dark even when the fade could not read the
	// current level.
	if err := writeDisplayBrightness(0); err != nil {
		displayLogger.Warn().Err(err).Msg("failed to switch display off")
	}

	backlightOffSince.Store(time.Now().UnixNano())
	backlightState = 2

	notifyDisplayState(false)
}

// setDisplayBrightness sets /sys/class/backlight/backlight/brightness to alter
// the backlight brightness of the KVM hardware's display.
func setDisplayBrightness(brightness int) error {
	// NOTE: The actual maximum value for this is 255, but out-of-the-box, the value is set to 64.
	// The maximum set here is set to 100 to reduce the risk of drawing too much power (and besides, 255 is very bright!).
	if err := writeDisplayBrightness(brightness); err != nil {
		return err
	}

	displayLogger.Info().Int("brightness", brightness).Msg("set brightness")
	return nil
}

// tick_displayDim() is called when when dim ticker expires, it simply reduces the brightness
// of the display by half of the max brightness.
func tick_displayDim() {
	err := setDisplayBrightness(displayConfiguredBrightnessLevel() / 2)
	if err != nil {
		displayLogger.Warn().Err(err).Msg("failed to dim display")
	}

	dimTicker.Stop()

	backlightState = 1
}

// tick_displayOff() is called when the off ticker expires, it fades the display out
// by ramping the brightness down to zero.
func tick_displayOff() {
	switchDisplayOff()

	offTicker.Stop()
}

// wakeDisplay sets the display brightness back to the configured percentage and stores the time the display
// last woke, ready for displayTimeoutTick to put the display back in the dim/off states.
// Set force to true to skip the backlight state check, this should be done if altering the tickers.
func wakeDisplay(force bool) {
	if backlightState == 0 && !force {
		return
	}

	// Don't try to wake up if the display is turned off.
	if config.DisplayBrightnessPercent == 0 {
		return
	}

	err := setDisplayBrightness(displayConfiguredBrightnessLevel())
	if err != nil {
		displayLogger.Warn().Err(err).Msg("failed to wake display")
	}

	if config.DisplayDimAfterSec != 0 {
		dimTicker.Reset(time.Duration(config.DisplayDimAfterSec) * time.Second)
	}

	if config.DisplayOffAfterSec != 0 {
		offTicker.Reset(time.Duration(config.DisplayOffAfterSec) * time.Second)
	}
	backlightOffSince.Store(0)
	backlightState = 0

	notifyDisplayState(true)
}

// watchTsEvents monitors the touchscreen for events and simply calls wakeDisplay() to ensure the
// touchscreen interface still works even with LCD dimming/off.
func watchTsEvents() {
	ts, err := os.OpenFile(touchscreenDevice, os.O_RDONLY, 0666)
	if err != nil {
		displayLogger.Warn().Err(err).Msg("failed to open touchscreen device")
		return
	}

	defer ts.Close()

	// This buffer is set to 24 bytes as that's the normal size of events on /dev/input
	// Reference: https://www.kernel.org/doc/Documentation/input/input.txt
	// This could potentially be set higher, to require multiple events to wake the display.
	buf := make([]byte, 24)
	for {
		_, err := ts.Read(buf)
		if err != nil {
			displayLogger.Warn().Err(err).Msg("failed to read from touchscreen device")
			return
		}

		// Ignore the touches that belong to the gesture which switched the display
		// off, otherwise the panel lights up again immediately.
		if offSince := backlightOffSince.Load(); offSince != 0 &&
			time.Since(time.Unix(0, offSince)) < displayOffTouchGuard {
			continue
		}

		wakeDisplay(false)
	}
}

// startBacklightTickers starts the two tickers for dimming and switching off the display
// if they're not already set. This is done separately to the init routine as the "never dim"
// option has the value set to zero, but time.NewTicker only accept positive values.
func startBacklightTickers() {
	// Don't start the tickers if the display is switched off.
	// Set the display to off if that's the case.
	if config.DisplayBrightnessPercent == 0 {
		_ = setDisplayBrightness(0)
		return
	}

	// Stop existing tickers to prevent multiple active instances on repeated calls
	if dimTicker != nil {
		dimTicker.Stop()
	}

	if offTicker != nil {
		offTicker.Stop()
	}

	if config.DisplayDimAfterSec != 0 {
		displayLogger.Info().Msg("dim_ticker has started")
		dimTicker = time.NewTicker(time.Duration(config.DisplayDimAfterSec) * time.Second)

		go func() {
			for { //nolint:staticcheck
				select {
				case <-dimTicker.C:
					tick_displayDim()
				}
			}
		}()
	}

	if config.DisplayOffAfterSec != 0 {
		displayLogger.Info().Msg("off_ticker has started")
		offTicker = time.NewTicker(time.Duration(config.DisplayOffAfterSec) * time.Second)

		go func() {
			for { //nolint:staticcheck
				select {
				case <-offTicker.C:
					tick_displayOff()
				}
			}
		}()
	}
}

func initDisplay() {
	go func() {
		waitDisplayCtrlClientConnected()
		displayLogger.Info().Msg("setting initial display contents")
		time.Sleep(500 * time.Millisecond)
		_, _ = lvDispSetRotation(config.DisplayRotation)
		pushBacklightToDisplay(config.DisplayBrightnessPercent)
		updateStaticContents()
		initTimeZone()
		displayInited = true
		displayLogger.Info().Msg("display inited")
		startBacklightTickers()
		wakeDisplay(true)
		requestDisplayUpdate(true)
	}()

	go watchTsEvents()
}

// display_settings

// displayActions are the touchscreen requests sent by kvm_display over the
// display control socket.
const (
	displayActionPowerPress    = "power_press"
	displayActionPowerRelease  = "power_release"
	displayActionResetPress    = "reset_press"
	displayActionResetRelease  = "reset_release"
	displayActionRotationCycle = "rotation_cycle"
	displayActionDisplayOff    = "display_off"
	displayActionBacklight     = "backlight"
	displayActionFactoryReset  = "factory_reset"
	displayActionNetworkReset  = "network_reset"
	displayActionUsbReinit     = "usb_reinit"
	// displayActionRotationChanged is reported after the display rotated itself.
	displayActionRotationChanged = "rotation_changed"
)

// backlightFullScale is the documented hardware maximum of the backlight class.
// The touchscreen slider is expressed in percent of that range.
const backlightFullScale = 200

// ioHoldSafetyTimeout releases a power/reset line that was left high, e.g. when
// the touchscreen stopped sending the release event.
const ioHoldSafetyTimeout = 10 * time.Second

type displayActionPayload struct {
	Action string `json:"action"`
	Value  int    `json:"value"`
}

// displaySettingsMu serialises backlight, rotation and power/reset changes that
// come from the touchscreen and from the web UI, so both happen to know the
// current state and cannot overwrite each other.
var displaySettingsMu sync.Mutex

var ioHoldTimers = struct {
	sync.Mutex
	timers map[string]*time.Timer
}{timers: map[string]*time.Timer{}}

// HandleDisplayActionMessage dispatches an action requested from the touchscreen.
func HandleDisplayActionMessage(resp CtrlResponse) {
	payload := displayActionPayload{}
	if len(resp.Data) == 0 {
		displayLogger.Warn().Msg("display action without payload")
		return
	}
	if err := json.Unmarshal(resp.Data, &payload); err != nil {
		displayLogger.Warn().Err(err).Str("data", string(resp.Data)).Msg("failed to parse display action")
		return
	}

	switch payload.Action {
	case displayActionPowerPress:
		holdIO("power", true)
	case displayActionPowerRelease:
		holdIO("power", false)
	case displayActionResetPress:
		holdIO("reset", true)
	case displayActionResetRelease:
		holdIO("reset", false)
	case displayActionRotationCycle:
		// Kept for display builds that still let the host drive the rotation.
		cycleDisplayRotation()
	case displayActionRotationChanged:
		storeDisplayRotation(payload.Value)
	case displayActionDisplayOff:
		turnDisplayOff()
	case displayActionBacklight:
		applyBacklightPercent(payload.Value)
	case displayActionFactoryReset:
		displayLogger.Warn().Msg("factory reset requested from touchscreen")
		resetConfigFileAndReboot()
	case displayActionNetworkReset:
		displayLogger.Info().Msg("network reset requested from touchscreen")
		if err := rpcRestartDHCPClient(); err != nil {
			displayLogger.Warn().Err(err).Msg("failed to restart dhcp client")
			flashActionFailure(displayActionNetworkReset)
		}
	case displayActionUsbReinit:
		displayLogger.Info().Msg("usb reinit requested from touchscreen")
		if err := rpcReinitializeUsbGadget(); err != nil {
			displayLogger.Warn().Err(err).Msg("failed to reinitialize usb gadget")
			flashActionFailure(displayActionUsbReinit)
		}
	default:
		displayLogger.Warn().Str("action", payload.Action).Msg("unknown display action")
	}
}

// holdIO drives the power / reset line while the touchscreen button is pressed.
func holdIO(name string, high bool) {
	if err := rpcSetIOStatus(name, high); err != nil {
		displayLogger.Warn().Err(err).Str("io", name).Bool("high", high).Msg("failed to drive io line")
		return
	}

	ioHoldTimers.Lock()
	defer ioHoldTimers.Unlock()

	if timer, ok := ioHoldTimers.timers[name]; ok {
		timer.Stop()
		delete(ioHoldTimers.timers, name)
	}

	if !high {
		return
	}

	ioName := name
	ioHoldTimers.timers[name] = time.AfterFunc(ioHoldSafetyTimeout, func() {
		displayLogger.Warn().Str("io", ioName).Msg("io line held too long, releasing")
		if err := rpcSetIOStatus(ioName, false); err != nil {
			displayLogger.Warn().Err(err).Str("io", ioName).Msg("failed to release io line")
		}
		ioHoldTimers.Lock()
		delete(ioHoldTimers.timers, ioName)
		ioHoldTimers.Unlock()
	})
}

// storeDisplayRotation persists the orientation the display already applied on its
// own. No command is sent back: the panel is the source of truth.
func storeDisplayRotation(degrees int) {
	rotation := strconv.Itoa(degrees)

	displaySettingsMu.Lock()
	defer displaySettingsMu.Unlock()

	if config.DisplayRotation == rotation {
		return
	}

	config.DisplayRotation = rotation
	SaveConfig()
	displayLogger.Info().Str("rotation", rotation).Msg("display rotated on the touchscreen")
}

// displayRotationOrder lists the supported orientations in cycle order.
var displayRotationOrder = []string{"0", "90", "180", "270"}

// cycleDisplayRotation advances to the next orientation in displayRotationOrder.
func cycleDisplayRotation() {
	displaySettingsMu.Lock()
	defer displaySettingsMu.Unlock()

	next := displayRotationOrder[0]
	for i, rotation := range displayRotationOrder {
		if rotation == config.DisplayRotation {
			next = displayRotationOrder[(i+1)%len(displayRotationOrder)]
			break
		}
	}

	if _, err := lvDispSetRotation(next); err != nil {
		displayLogger.Warn().Err(err).Str("rotation", next).Msg("failed to rotate display")
		return
	}

	config.DisplayRotation = next
	if err := SaveConfig(); err != nil {
		displayLogger.Warn().Err(err).Msg("failed to save display rotation")
	}
	displayLogger.Info().Str("rotation", next).Msg("display rotated from touchscreen")
}

// turnDisplayOff fades the backlight out, the next touch wakes it up again
// through watchTsEvents once the anti mis-touch guard has elapsed.
func turnDisplayOff() {
	displaySettingsMu.Lock()
	defer displaySettingsMu.Unlock()

	switchDisplayOff()
}

// toggleDisplayPower switches the panel between dark and the configured
// brightness. It returns true when the display is now lit.
func toggleDisplayPower() bool {
	displaySettingsMu.Lock()
	defer displaySettingsMu.Unlock()

	if backlightState == 2 {
		wakeDisplay(true)
		return true
	}

	switchDisplayOff()
	return false
}

// notifyDisplayState tells the web UI whether the panel is lit, so a one click
// display off button does not go out of sync with the touchscreen.
func notifyDisplayState(on bool) {
	session := currentSession.Load()
	if session == nil {
		return
	}

	writeJSONRPCEvent("displayState", map[string]interface{}{
		"on": on,
	}, session)
}

// displayBacklightPercent converts a hardware brightness level to slider percent.
func displayBacklightPercent(level int) int {
	if level <= 0 {
		return 0
	}
	percent := level * 100 / backlightFullScale
	if percent > 100 {
		percent = 100
	}
	return percent
}

// backlightMinPercent is the darkest position the sliders allow. Zero is
// reserved for the dedicated display off action so the panel can always be
// brought back up with a touch.
const backlightMinPercent = 10

// displayBacklightLevel converts slider percent to a hardware brightness level.
func displayBacklightLevel(percent int) int {
	if percent <= 0 {
		return 0
	}
	if percent > 100 {
		percent = 100
	}
	return percent * backlightFullScale / 100
}

// pushBacklightToDisplay keeps the touchscreen slider in sync with the config.
func pushBacklightToDisplay(percent int) {
	_, err := CallDisplayCtrlAction("lv_slider_set_value", map[string]interface{}{
		"obj":   "Settings_Backlight_Slider",
		"value": percent,
	})
	if err != nil {
		displayLogger.Warn().Err(err).Msg("failed to sync backlight slider")
	}
}

// notifyBacklightChanged tells the web UI the brightness the touchscreen just set,
// so an open settings page does not keep showing the previous value.
func notifyBacklightChanged(percent int) {
	writeJSONRPCEvent("backlightChanged", map[string]interface{}{
		"max_brightness": percent,
	}, currentSession.Load())
}

// actionFailureTiles maps the one shot actions to the touchscreen tile that
// triggered them, along with that tile's resting background colour.
var actionFailureTiles = map[string]struct {
	obj          string
	defaultColor string
}{
	displayActionNetworkReset: {obj: "NetDetail_Reset_Cont", defaultColor: "232124"},
	displayActionUsbReinit:    {obj: "UsbDetail_Reset_Cont", defaultColor: "232124"},
}

// flashActionFailure tints the tile that requested a failing action red for a
// moment. The touchscreen plays its success animation unconditionally, so
// without this the user would assume the action worked.
func flashActionFailure(action string) {
	tile, ok := actionFailureTiles[action]
	if !ok {
		return
	}

	go func() {
		setTileColor(tile.obj, "ff3b30")
		time.Sleep(800 * time.Millisecond)
		setTileColor(tile.obj, tile.defaultColor)
	}()
}

func setTileColor(obj, color string) {
	_, err := CallDisplayCtrlAction("lv_obj_set_style_bg_color", map[string]interface{}{
		"obj":   obj,
		"color": color,
	})
	if err != nil {
		displayLogger.Debug().Err(err).Str("obj", obj).Msg("failed to tint action tile")
	}
}

// displayConfiguredBrightnessLevel converts the configured percentage to the raw
// level the backlight class expects.
func displayConfiguredBrightnessLevel() int {
	return displayBacklightLevel(config.DisplayBrightnessPercent)
}

// applyBacklightPercent applies a backlight change requested from the touchscreen
// slider and stores it as the new maximum brightness, mirroring the web UI setting.
func applyBacklightPercent(percent int) {
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}

	displaySettingsMu.Lock()
	config.DisplayBrightnessPercent = percent
	if err := SaveConfig(); err != nil {
		displayLogger.Warn().Err(err).Msg("failed to save backlight setting")
	}
	displaySettingsMu.Unlock()

	// Let an open web UI settings page follow the touchscreen slider.
	notifyBacklightChanged(percent)

	if percent == 0 {
		switchDisplayOff()
		return
	}

	// wakeDisplay writes the new brightness and restarts the dim / off tickers.
	wakeDisplay(true)
}

// resetConfigFileAndReboot deletes the persisted config, syncs the filesystem and
// reboots the device. It is triggered by the touchscreen when the boot key was
// held long enough on the factory reset screen.
func resetConfigFileAndReboot() {
	firewall.ResetForFactory()

	if err := os.Remove(configPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		displayLogger.Error().Err(err).Str("path", configPath).Msg("failed to delete config file")
	} else {
		displayLogger.Warn().Str("path", configPath).Msg("config file deleted")
	}

	unix.Sync()
	time.Sleep(200 * time.Millisecond)

	if err := unix.Reboot(unix.LINUX_REBOOT_CMD_RESTART); err != nil {
		displayLogger.Error().Err(err).Msg("syscall reboot failed, trying /sbin/reboot")
		_ = exec.Command("/sbin/reboot", "-f").Run()
		_ = exec.Command("reboot", "-f").Run()
	}
}

// pushMainNetworkState updates the network card on the main screen.
func pushMainNetworkState() {
	connected := false
	text := "Disconnected"

	if networkState != nil {
		connected = networkState.IsUp()
		switch {
		case !connected:
			text = "Disconnected"
		case networkState.HasIPAssigned() && networkState.IPv4() != nil:
			text = networkState.IPv4String()
		default:
			text = "Connected"
		}
	}

	_, err := CallDisplayCtrlAction("lv_obj_set_main_network", map[string]interface{}{
		"connected": connected,
		"text":      text,
	})
	if err != nil {
		displayLogger.Warn().Err(err).Msg("failed to update main network card")
	}
}

// humanSize renders a byte count for the slow-panel detail screens.
func humanSize(n int64) string {
	if n <= 0 {
		return "--"
	}
	units := []string{"B", "KB", "MB", "GB"}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f %s", f, units[i])
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

// pushNetworkDetail updates the network detail screen (IP / MAC / state).
func pushNetworkDetail() {
	ip := ""
	mac := ""
	connected := false

	if networkState != nil {
		connected = networkState.IsUp()
		mac = networkState.MACString()
		if connected && networkState.HasIPAssigned() {
			ip = networkState.IPv4String()
		}
	}

	_, err := CallDisplayCtrlAction("lv_obj_set_network_detail", map[string]interface{}{
		"ip":        ip,
		"mac":       mac,
		"connected": connected,
	})
	if err != nil {
		displayLogger.Warn().Err(err).Msg("failed to update network detail")
	}
}

// pushUsbDetail updates the USB detail screen (image name / size / mount state).
func pushUsbDetail() {
	name := ""
	size := "--"
	mounted := false

	state, err := rpcGetVirtualMediaState()
	if err != nil {
		displayLogger.Warn().Err(err).Msg("failed to read virtual media state")
	}
	if state != nil {
		mounted = true
		switch {
		case state.Filename != "":
			name = state.Filename
		case state.Path != "":
			name = filepath.Base(state.Path)
		case state.URL != "":
			name = state.URL
		}
		size = humanSize(state.Size)
	}

	_, err = CallDisplayCtrlAction("lv_obj_set_usb_detail", map[string]interface{}{
		"name":    name,
		"size":    size,
		"mounted": mounted,
	})
	if err != nil {
		displayLogger.Warn().Err(err).Msg("failed to update usb detail")
	}
}
