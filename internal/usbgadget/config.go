package usbgadget

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"
)

type gadgetConfigItem struct {
	order       uint
	device      string
	path        []string
	attrs       gadgetAttributes
	configAttrs gadgetAttributes
	configPath  []string
	reportDesc  []byte
}

type gadgetAttributes map[string]string

type gadgetConfigItemWithKey struct {
	key  string
	item gadgetConfigItem
}

type orderedGadgetConfigItems []gadgetConfigItemWithKey

var defaultGadgetConfig = map[string]gadgetConfigItem{
	"base": {
		order: 0,
		attrs: gadgetAttributes{
			"bcdUSB":    "0x0200", // USB 2.0
			"idVendor":  "0x1d6b", // The Linux Foundation
			"idProduct": "0104",   // Multifunction Composite Gadget
			"bcdDevice": "0100",
		},
		configAttrs: gadgetAttributes{
			"MaxPower":     "250",  // in unit of 2mA
			"bmAttributes": "0xa0", // 0x80 = bus-powered, 0xa0 = bus-powered + remote wakeup
		},
	},
	"base_info": {
		order:      1,
		path:       []string{"strings", "0x409"},
		configPath: []string{"strings", "0x409"},
		attrs: gadgetAttributes{
			"serialnumber": "",
			"manufacturer": "KVM",
			"product":      "KVM USB Emulation Device",
		},
		configAttrs: gadgetAttributes{
			"configuration": "Config 1: HID",
		},
	},
	// mtp
	"mtp": mtpConfig,
	// keyboard HID
	"keyboard": keyboardConfig,
	// mouse HID
	"absolute_mouse": absoluteMouseConfig,
	// relative mouse HID
	"relative_mouse": relativeMouseConfig,
	// pen and touch screen HID
	"pen_touch": penTouchConfig,
	// mass storage
	"mass_storage_base": massStorageBaseConfig,
	"mass_storage_lun0": massStorageLun0Config,
	// audio
	"audio": {
		order:      4000,
		device:     "uac1.usb0",
		path:       []string{"functions", "uac1.usb0"},
		configPath: []string{"uac1.usb0"},
		attrs: gadgetAttributes{
			"p_chmask":         "3",
			"p_srate":          "48000",
			"p_ssize":          "2",
			"p_volume_present": "0",
			"c_chmask":         "3",
			"c_srate":          "48000",
			"c_ssize":          "2",
			"c_volume_present": "0",
		},
	},
}

// Input modes are mutually exclusive. dwc3 on this SoC exposes ep1in..ep9in,
// but only five of them get enough TX FIFO depth to clear the Rockchip
// maxpacket halving in dwc3_gadget_init_in_endpoint(), so a sixth IN endpoint
// cannot be allocated at all: usb_ep_autoconfig() returns NULL for that
// function, the composite bind fails with -ENODEV and every HID and storage
// node disappears. Audio needs one of those five, so the pointer-like modes
// have to take turns instead of piling up.
const (
	inputModeNone          = ""
	inputModeAbsoluteMouse = "absolute_mouse"
	inputModeRelativeMouse = "relative_mouse"
	inputModeAbsoluteTouch = "pen_touch"
)

// activeInputMode returns the one pointer/touch mode that will actually be
// registered. Absolute mouse wins by default because it is what a KVM screen
// maps to; the others only take over when it is switched off.
func (u *UsbGadget) activeInputMode() string {
	switch {
	case u.enabledDevices.AbsoluteMouse:
		return inputModeAbsoluteMouse
	case u.enabledDevices.RelativeMouse:
		return inputModeRelativeMouse
	case u.enabledDevices.AbsoluteTouch:
		return inputModeAbsoluteTouch
	default:
		return inputModeNone
	}
}

func (u *UsbGadget) isGadgetConfigItemEnabled(itemKey string) bool {
	switch itemKey {
	case "absolute_mouse":
		return u.activeInputMode() == inputModeAbsoluteMouse
	case "relative_mouse":
		return u.activeInputMode() == inputModeRelativeMouse
	case "pen_touch":
		return u.activeInputMode() == inputModeAbsoluteTouch
	case "keyboard":
		return u.enabledDevices.Keyboard
	case "mass_storage_base":
		return u.enabledDevices.MassStorage
	case "mass_storage_lun0":
		return u.enabledDevices.MassStorage
	case "mtp":
		return u.enabledDevices.Mtp
	case "audio":
		return u.enabledDevices.Audio
	default:
		return true
	}
}

// HidgNodePath returns the /dev/hidgN node backing one HID function.
//
// The number can be derived neither from the function name (hid.usbN) nor from
// the creation order: the kernel hands the minor out from a global ida in
// hidg_bind(), so once the gadget has been torn down and rebuilt the numbers
// drift. Seeing "hidg0 hidg3" for a keyboard plus a relative mouse is normal.
// Reading back the minor the kernel actually assigned is the only mapping that
// survives a rebuild.
func (u *UsbGadget) HidgNodePath(itemKey string) string {
	item, ok := u.configMap[itemKey]
	if !ok || item.device == "" {
		return ""
	}

	// <gadget>/functions/hid.usbN/dev holds "<major>:<minor>". Before bind the
	// minor is -1, which is reported as such and means the node does not exist.
	content, err := os.ReadFile(path.Join(u.kvmGadgetPath, "functions", item.device, "dev"))
	if err != nil {
		return ""
	}
	_, minor, found := strings.Cut(strings.TrimSpace(string(content)), ":")
	if !found || strings.HasPrefix(minor, "-") {
		return ""
	}
	return path.Join("/dev", "hidg"+minor)
}

func (u *UsbGadget) loadGadgetConfig() {
	if u.customConfig.isEmpty {
		u.log.Trace().Msg("using default gadget config")
		return
	}

	u.configMap["base"].attrs["idVendor"] = u.customConfig.VendorId
	u.configMap["base"].attrs["idProduct"] = u.customConfig.ProductId

	u.configMap["base_info"].attrs["serialnumber"] = u.customConfig.SerialNumber
	u.configMap["base_info"].attrs["manufacturer"] = u.customConfig.Manufacturer
	u.configMap["base_info"].attrs["product"] = u.customConfig.Product
}

func (u *UsbGadget) SetGadgetConfig(config *Config) {
	u.configLock.Lock()
	defer u.configLock.Unlock()

	if config == nil {
		return // nothing to do
	}

	u.customConfig = *config
	u.loadGadgetConfig()
}

// DisableEmulation serializes shutdown with configuration and watchdog recovery.
func (u *UsbGadget) DisableEmulation() error {
	u.configLock.Lock()
	defer u.configLock.Unlock()

	u.emulationEnabled = false
	return u.withHIDRebind(u.detachEmulation)
}

func (u *UsbGadget) detachEmulation() error {
	u.stopMtpDaemon()
	gadgetErr := u.UnbindUDC()
	controllerErr := u.UnbindUDCToDWC3()
	return errors.Join(gadgetErr, controllerErr)
}

// EnableEmulation attaches only after the entire configuration is ready.
func (u *UsbGadget) EnableEmulation() error {
	u.configLock.Lock()
	defer u.configLock.Unlock()

	u.emulationEnabled = true
	if err := u.configureUsbGadget(true); err != nil {
		u.emulationEnabled = false
		// A failed configuration may already have restored an attachment.
		// Do not leave that attachment running under a disabled intent.
		if cleanupErr := u.withHIDRebind(u.detachEmulation); cleanupErr != nil {
			return errors.Join(err, fmt.Errorf("failed to detach after enable failure: %w", cleanupErr))
		}
		return err
	}
	if err := u.OpenKeyboardHidFile(); err != nil {
		u.log.Warn().Err(err).Msg("failed to reopen keyboard hid file after enable")
	}
	return nil
}

// NormalizeInputMode enforces the one-pointer-mode rule. A mode that was just
// switched on wins over the ones that were already on, so moving the pointer
// slot from one mode to another takes effect instead of the old mode winning on
// priority alone and bouncing the switch back in the UI.
func NormalizeInputMode(devices *Devices, previous *Devices) {
	justEnabled := func(now, before bool) bool { return now && !before }

	switch {
	case justEnabled(devices.AbsoluteMouse, previous.AbsoluteMouse):
		devices.RelativeMouse = false
		devices.AbsoluteTouch = false
	case justEnabled(devices.RelativeMouse, previous.RelativeMouse):
		devices.AbsoluteMouse = false
		devices.AbsoluteTouch = false
	case justEnabled(devices.AbsoluteTouch, previous.AbsoluteTouch):
		devices.AbsoluteMouse = false
		devices.RelativeMouse = false
	case devices.AbsoluteMouse:
		// Nothing newly enabled: keep the highest-priority mode that is on.
		devices.RelativeMouse = false
		devices.AbsoluteTouch = false
	case devices.RelativeMouse:
		devices.AbsoluteTouch = false
	}
}

func (u *UsbGadget) SetGadgetDevices(devices *Devices) {
	u.configLock.Lock()
	defer u.configLock.Unlock()

	if devices == nil {
		return // nothing to do
	}

	next := *devices
	// Settle the pointer-mode choice here as well as at the RPC boundary:
	// configs written before the modes became exclusive carry every mode as
	// enabled, and building the gadget from that would register a mode the UI
	// does not show.
	NormalizeInputMode(&next, &u.enabledDevices)
	u.enabledDevices = next
}

// GetConfigPath returns the path to the config item.
func (u *UsbGadget) GetConfigPath(itemKey string) (string, error) {
	item, ok := u.configMap[itemKey]
	if !ok {
		return "", fmt.Errorf("config item %s not found", itemKey)
	}
	return joinPath(u.kvmGadgetPath, item.configPath), nil
}

// GetPath returns the path to the item.
func (u *UsbGadget) GetPath(itemKey string) (string, error) {
	item, ok := u.configMap[itemKey]
	if !ok {
		return "", fmt.Errorf("config item %s not found", itemKey)
	}
	return joinPath(u.kvmGadgetPath, item.path), nil
}

// OverrideGadgetConfig overrides the gadget config for the given item and attribute.
// It returns an error if the item is not found or the attribute is not found.
// It returns true if the attribute is overridden, false otherwise.
func (u *UsbGadget) OverrideGadgetConfig(itemKey string, itemAttr string, value string) (error, bool) {
	u.configLock.Lock()
	defer u.configLock.Unlock()

	// get it as a pointer
	_, ok := u.configMap[itemKey]
	if !ok {
		return fmt.Errorf("config item %s not found", itemKey), false
	}

	if u.configMap[itemKey].attrs[itemAttr] == value {
		return nil, false
	}

	u.configMap[itemKey].attrs[itemAttr] = value
	u.log.Info().Str("itemKey", itemKey).Str("itemAttr", itemAttr).Str("value", value).Msg("overriding gadget config")

	return nil, true
}

func mountConfigFS(path string) error {
	err := exec.Command("mount", "-t", "configfs", "none", path).Run()
	if err != nil {
		return fmt.Errorf("failed to mount configfs: %w", err)
	}
	return nil
}

// mountFunctionFS rebuilds the functionfs instance behind the MTP function and
// starts a daemon that writes its descriptors.
//
// A functionfs mount belongs to one gadget generation: unbinding the gadget
// releases the descriptors, which makes umtprd drop ep0 and exit, while the
// mount entry itself survives in /proc/mounts. Re-entering this path used to
// skip the mount for that reason, start a daemon against a mount whose ffs_data
// held no descriptors, and then the UDC write failed with -ENOTSUPP from
// _ffs_func_bind(), which only looks at ffs->fs_descs_count. Remounting hands
// back a fresh ffs_data so the descriptors get written again.
func mountFunctionFS(path string) error {
	if err := os.MkdirAll(functionFSPath, 0755); err != nil {
		return fmt.Errorf("failed to create mtp dev dir: %w", err)
	}

	// The daemon holds ep0 open, so it has to go before the umount.
	stopUmtprd()

	if isFunctionFSMounted() {
		if err := exec.Command("umount", path).Run(); err != nil {
			return fmt.Errorf("failed to unmount functionfs: %w", err)
		}
	}

	if err := exec.Command("mount", "-t", "functionfs", "mtp", path).Run(); err != nil {
		return fmt.Errorf("failed to mount functionfs: %w", err)
	}

	umtprd := exec.Command(umtprdPath)
	if err := umtprd.Start(); err != nil {
		return fmt.Errorf("failed to exec binary: %w", err)
	}
	// Every configuration change restarts this daemon, so it has to be reaped:
	// an unwaited child stays a zombie, and its name keeps matching pgrep, which
	// leaves the next stopUmtprd() waiting on a process that is already dead.
	go func() { _ = umtprd.Wait() }()

	// Give the daemon a moment to open ep0 and write the descriptors; the UDC
	// write that follows this change fails immediately otherwise.
	time.Sleep(300 * time.Millisecond)

	return nil
}

// isFunctionFSMounted reports whether a functionfs is currently mounted.
func isFunctionFSMounted() bool {
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return false
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), functionFSPath) {
			return true
		}
	}
	return false
}

// stopUmtprd terminates the MTP daemon and waits for it to go away, so a
// following umount does not race the process still holding ep0.
func stopUmtprd() {
	if !umtprdRunning() {
		return
	}

	_ = exec.Command("killall", "umtprd").Run()

	for i := 0; i < 20; i++ {
		if !umtprdRunning() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// umtprdRunning reports whether umtprd is alive.
func umtprdRunning() bool {
	out, err := exec.Command("pgrep", "-x", "umtprd").Output()
	return err == nil && len(out) > 0
}

func (u *UsbGadget) Init() error {
	u.configLock.Lock()
	defer u.configLock.Unlock()

	u.loadGadgetConfig()

	udcs := getUdcs()
	if len(udcs) < 1 {
		u.log.Warn().Msg("no UDC found, skipping USB stack init")
		return u.logWarn("no udc found, skipping USB stack init", nil)
	}

	u.udc = udcs[0]

	if err := u.ensureGadgetUnbound(); err != nil {
		u.log.Warn().Err(err).Msg("failed to ensure gadget is unbound, will continue")
	} else {
		u.log.Info().Msg("gadget unbind check completed")
	}

	err := u.configureUsbGadget(false)
	if err != nil {
		u.log.Error().Err(err).
			Str("udc", u.udc).
			Interface("enabled_devices", u.enabledDevices).
			Msg("USB gadget initialization FAILED")
		return u.logError("unable to initialize USB stack", err)
	}

	// Configuring the gadget recreates the hidg nodes and drops the descriptors
	// that pointed at the previous generation, so the keyboard has to be
	// reacquired here rather than waiting for the next report to notice.
	if u.emulationEnabled {
		if err := u.OpenKeyboardHidFile(); err != nil {
			u.log.Warn().Err(err).Msg("failed to open keyboard hid file after init")
		}
	}

	return nil
}

func (u *UsbGadget) ensureGadgetUnbound() error {
	udcPath := path.Join(u.kvmGadgetPath, "UDC")

	if _, err := os.Stat(u.kvmGadgetPath); os.IsNotExist(err) {
		return nil
	}

	udcContent, err := os.ReadFile(udcPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to read UDC file: %w", err)
	}

	currentUDC := strings.TrimSpace(string(udcContent))
	if currentUDC == "" || currentUDC == "none" {
		return nil
	}

	u.log.Info().
		Str("current_udc", currentUDC).
		Str("target_udc", u.udc).
		Msg("unbinding existing UDC before reconfiguration")

	if err := u.UnbindUDC(); err != nil {
		u.log.Warn().Err(err).Msg("failed to unbind via UDC file, trying DWC3")
		if err := u.UnbindUDCToDWC3(); err != nil {
			return fmt.Errorf("failed to unbind UDC: %w", err)
		}
	}

	time.Sleep(200 * time.Millisecond)

	if content, err := os.ReadFile(udcPath); err == nil {
		if strings.TrimSpace(string(content)) != "none" {
			u.log.Warn().Msg("UDC still bound after unbind attempt")
		}
	}

	return nil
}

func (u *UsbGadget) UpdateGadgetConfig() error {
	u.configLock.Lock()
	defer u.configLock.Unlock()

	u.loadGadgetConfig()

	err := u.configureUsbGadget(true)
	if err != nil {
		return u.logError("unable to update gadget config", err)
	}

	// Same reason as in Init: the rebind recreated the hidg nodes, and nothing
	// else reopens the keyboard on this path, so the input devices stayed dead
	// after a config change that otherwise succeeded.
	if u.emulationEnabled {
		if err := u.OpenKeyboardHidFile(); err != nil {
			u.log.Warn().Err(err).Msg("failed to reopen keyboard hid file after config update")
		}
	}

	return nil
}

func (u *UsbGadget) configureUsbGadget(resetUsb bool) error {
	u.log.Info().
		Bool("reset_usb", resetUsb).
		Msg("configuring USB gadget via transaction")

	return u.withHIDRebind(func() error {
		u.stopMtpDaemon()
		if err := u.ensureGadgetUnbound(); err != nil {
			return err
		}

		err := u.WithTransaction(func() error {
			u.log.Info().Msg("Transaction: Mounting configfs")
			u.tx.MountConfigFS()

			u.log.Info().Msg("Transaction: Creating config path")
			u.tx.CreateConfigPath()

			u.log.Info().Msg("Transaction: Writing gadget configuration")
			u.tx.WriteGadgetConfig()

			return nil
		})
		if err == nil {
			if !u.emulationEnabled {
				return u.UnbindUDCToDWC3()
			}

			// The transaction only writes configuration. Controller registration
			// and attachment happen afterwards, never against a half-written gadget.
			if resetUsb {
				if err := u.rebindUsb(true); err != nil {
					return err
				}
			}
			if err := u.ensureControllerBound(); err != nil {
				return err
			}

			if attachErr := u.BindUDC(); attachErr != nil {
				// Unlike a configuration failure, this can be recovered without
				// claiming that an unfinished transaction succeeded.
				u.log.Warn().Err(attachErr).Msg("configured gadget failed to attach, rebinding controller")
				if rebindErr := u.rebindUsb(true); rebindErr != nil {
					return fmt.Errorf("failed to rebind controller after attach failure: %w", rebindErr)
				}
				return u.BindUDC()
			}
			return nil
		}

		// A failed transaction leaves configfs half applied and can drop the
		// controller's UDC registration entirely: later writes then fail with
		// -ENODEV because usb_gadget_probe_driver() walks udc_list and no longer
		// finds the controller, while /sys/class/udc entries linger from an
		// earlier device_unregister. sysfs cannot tell those two states apart, so
		// rebind the platform driver and attach again rather than inspecting it.
		u.log.Warn().Err(err).Msg("gadget transaction failed, rebinding controller and re-attaching")

		if !u.emulationEnabled {
			// Nothing to re-attach while emulation is off, and rebinding the
			// controller would put the device back on the bus. Surface the write
			// failure on its own.
			return err
		}

		if rebindErr := u.rebindUsb(true); rebindErr != nil {
			u.log.Error().Err(rebindErr).Msg("failed to rebind controller after gadget transaction failure")
			return err
		}

		if attachErr := u.BindUDC(); attachErr != nil {
			u.log.Error().Err(attachErr).Msg("failed to re-attach gadget after controller rebind")
			return err
		}

		// The device is back on the bus, but that says nothing about the
		// configuration: the transaction failed before it finished writing
		// properties, so reporting success here would claim a change the host
		// never received.
		u.log.Warn().Msg("gadget re-attached after a failed transaction, configuration was not applied")
		return fmt.Errorf("gadget re-attach succeeded but the gadget transaction failed: %w", err)
	})
}

func (u *UsbGadget) VerifyMassStorage() error {
	if !u.enabledDevices.MassStorage {
		return nil
	}

	massStoragePath := path.Join(u.kvmGadgetPath, "functions/mass_storage.usb0")
	if _, err := os.Stat(massStoragePath); err != nil {
		return fmt.Errorf("mass_storage function not found: %w", err)
	}

	lunPath := path.Join(massStoragePath, "lun.0")
	if _, err := os.Stat(lunPath); err != nil {
		return fmt.Errorf("mass_storage LUN not found: %w", err)
	}

	configLink := path.Join(u.configC1Path, "mass_storage.usb0")
	if _, err := os.Lstat(configLink); err != nil {
		return fmt.Errorf("mass_storage symlink not found: %w", err)
	}

	u.log.Info().Msg("mass storage verified")
	return nil
}
