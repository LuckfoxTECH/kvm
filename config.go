package kvm

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"kvm/internal/firewall"
	"kvm/internal/logging"
	"kvm/internal/network"
	"kvm/internal/usbgadget"
)

type WakeOnLanDevice struct {
	Name       string `json:"name"`
	MacAddress string `json:"macAddress"`
}

type TurnServer struct {
	URL        string `json:"url"`
	Username   string `json:"username"`
	Credential string `json:"credential"`
}

// Constants for keyboard macro limits
const (
	MaxMacrosPerDevice = 25
	MaxStepsPerMacro   = 10
	MaxKeysPerStep     = 10
	MinStepDelay       = 50
	MaxStepDelay       = 2000
)

type KeyboardMacroStep struct {
	Keys      []string `json:"keys"`
	Modifiers []string `json:"modifiers"`
	Delay     int      `json:"delay"`
}

func (s *KeyboardMacroStep) Validate() error {
	if len(s.Keys) > MaxKeysPerStep {
		return fmt.Errorf("too many keys in step (max %d)", MaxKeysPerStep)
	}

	if s.Delay < MinStepDelay {
		s.Delay = MinStepDelay
	} else if s.Delay > MaxStepDelay {
		s.Delay = MaxStepDelay
	}

	return nil
}

type KeyboardMacro struct {
	ID        string              `json:"id"`
	Name      string              `json:"name"`
	Steps     []KeyboardMacroStep `json:"steps"`
	SortOrder int                 `json:"sortOrder,omitempty"`
}

func (m *KeyboardMacro) Validate() error {
	if m.Name == "" {
		return fmt.Errorf("macro name cannot be empty")
	}

	if len(m.Steps) == 0 {
		return fmt.Errorf("macro must have at least one step")
	}

	if len(m.Steps) > MaxStepsPerMacro {
		return fmt.Errorf("too many steps in macro (max %d)", MaxStepsPerMacro)
	}

	for i := range m.Steps {
		if err := m.Steps[i].Validate(); err != nil {
			return fmt.Errorf("invalid step %d: %w", i+1, err)
		}
	}

	return nil
}

type Config struct {
	webRTCUDPConfig
	STUN                 string       `json:"stun"`
	TurnServers          []TurnServer `json:"turn_servers"`
	JigglerEnabled       bool         `json:"jiggler_enabled"`
	UpdateDownloadProxy  string       `json:"update_download_proxy"`
	HashedPassword       string       `json:"hashed_password"`
	LocalAuthToken       string       `json:"local_auth_token"`
	LocalAuthMode        string       `json:"localAuthMode"` // TODO: fix it with migration
	LocalLoopbackOnly    bool         `json:"local_loopback_only"`
	UsbEnhancedDetection bool         `json:"usb_enhanced_detection"`
	// UsbEmulationEnabled is the user's intent, not the observed state. configfs
	// clears udc_name whenever an attach fails, so "no gadget attached" cannot
	// tell a deliberate shutdown apart from a broken attach. The watchdog needs
	// the intent to know which of the two it is looking at.
	UsbEmulationEnabled bool              `json:"usb_emulation_enabled"`
	WakeOnLanDevices    []WakeOnLanDevice `json:"wake_on_lan_devices"`
	KeyboardMacros      []KeyboardMacro   `json:"keyboard_macros"`
	KeyboardLayout      string            `json:"keyboard_layout"`
	// KeyboardFormFactor is the physical key arrangement the user types on: ANSI
	// (US), ISO (Europe), JIS (Japan), JIS_MAC (Apple Japan) or ABNT2 (Brazil). It
	// decides which keys the on-screen keyboard shows and which HID report
	// descriptor the board needs. KeyboardLayout stays independent and decides the
	// character each key produces, so JIS_MAC + ja_JP and ABNT2 + pt_BR are the two
	// combinations that reproduce those boards exactly.
	KeyboardFormFactor string `json:"keyboard_form_factor"`
	EdidString         string `json:"hdmi_edid_string"`
	ForceHpd           bool   `json:"force_hpd"`
	ActiveExtension    string `json:"active_extension"`
	DisplayRotation    string `json:"display_rotation"`
	// DisplayBrightnessPercent is the backlight percentage (0-100), the same unit the
	// touchscreen slider and the web UI slider use.
	DisplayBrightnessPercent   int                      `json:"display_brightness_percent"`
	DisplayDimAfterSec         int                      `json:"display_dim_after_sec"`
	DisplayOffAfterSec         int                      `json:"display_off_after_sec"`
	TLSMode                    string                   `json:"tls_mode"` // options: "self-signed", "user-defined", ""
	UsbConfig                  *usbgadget.Config        `json:"usb_config"`
	UsbDevices                 *usbgadget.Devices       `json:"usb_devices"`
	NetworkConfig              *network.NetworkConfig   `json:"network_config"`
	AppliedNetworkConfig       *network.NetworkConfig   `json:"applied_network_config,omitempty"`
	DefaultLogLevel            string                   `json:"default_log_level"`
	TailScaleAutoStart         bool                     `json:"tailscale_autostart"`
	TailScaleXEdge             bool                     `json:"tailscale_xedge"`
	ZeroTierNetworkID          string                   `json:"zerotier_network_id"`
	ZeroTierAutoStart          bool                     `json:"zerotier_autostart"`
	FrpcAutoStart              bool                     `json:"frpc_autostart"`
	FrpcToml                   string                   `json:"frpc_toml"`
	NpcAutoStart               bool                     `json:"npc_autostart"`
	NpcArgs                    string                   `json:"npc_args"`
	CloudflaredAutoStart       bool                     `json:"cloudflared_autostart"`
	CloudflaredToken           string                   `json:"cloudflared_token"`
	IO0Status                  bool                     `json:"io0_status"`
	IO1Status                  bool                     `json:"io1_status"`
	AudioMode                  string                   `json:"audio_mode"`
	TimeZone                   string                   `json:"time_zone"`
	LEDGreenMode               string                   `json:"led_green_mode"`
	LEDYellowMode              string                   `json:"led_yellow_mode"`
	AutoMountImage             *AutoMountImageConfig    `json:"auto_mount_image"`
	EasytierAutoStart          bool                     `json:"easytier_autostart"`
	EasytierConfig             EasytierConfig           `json:"easytier_config"`
	VntAutoStart               bool                     `json:"vnt_autostart"`
	VntConfig                  VntConfig                `json:"vnt_config"`
	Vnt2AutoStart              bool                     `json:"vnt2_autostart"`
	Vnt2Config                 Vnt2Config               `json:"vnt2_config"`
	WireguardAutoStart         bool                     `json:"wireguard_autostart"`
	WireguardConfig            WireguardConfig          `json:"wireguard_config"`
	NetbirdAutoStart           bool                     `json:"netbird_autostart"`
	NetbirdManagementURL       string                   `json:"netbird_management_url"`
	NpuAppEnabled              bool                     `json:"npu_app_enabled"`
	Firewall                   *firewall.FirewallConfig `json:"firewall"`
	APIKey                     string                   `json:"api_key"`                // MCP-only API key, used by mcp.go
	MCPDisabled                bool                     `json:"mcp_disabled,omitempty"` // MCP server off; the zero value keeps it enabled for existing configs
	PersistedVirtualMediaState *VirtualMediaState       `json:"persisted_virtual_media_state,omitempty"`
	SerialBaudRate             int                      `json:"serial_baud_rate,omitempty"`
	SerialDataBits             int                      `json:"serial_data_bits,omitempty"`
	SerialStopBits             string                   `json:"serial_stop_bits,omitempty"`    // "1", "1.5", "2"
	SerialParity               string                   `json:"serial_parity,omitempty"`       // "none", "odd", "even", "mark", "space"
	SerialPortEnabled          bool                     `json:"serial_port_enabled,omitempty"` // user intent: keep the serial port open across reloads and reboots
	// UILanguage is the interface language every client should render. It lives
	// in the device config rather than browser storage so a fresh browser -- or a
	// brand new device profile -- opens in the language the owner picked, and so
	// an uploaded language pack applies before login. Empty means English.
	UILanguage string `json:"ui_language,omitempty"`

	// MobileVirtualMouse holds the mobile virtual mouse overlay layout so the
	// widget positions survive reloads and are shared by every browser.
	MobileVirtualMouse *MobileVirtualMouseConfig `json:"mobile_virtual_mouse,omitempty"`

	// TotpEnabled turns the second factor on for local logins. TotpSecret is the
	// base32 key the authenticator app holds, TotpLastStep is the highest time
	// step already accepted (replay guard), and TotpRecoveryCodes holds the
	// sha256 hashes of the single-use recovery codes. Only hashes are stored: a
	// leaked config file must not hand out usable codes.
	TotpEnabled       bool     `json:"totp_enabled"`
	TotpSecret        string   `json:"totp_secret"`
	TotpLastStep      int64    `json:"totp_last_step"`
	TotpRecoveryCodes []string `json:"totp_recovery_codes"`
}

// MobileVirtualMouseConfig is the persisted virtual mouse overlay layout.
type MobileVirtualMouseConfig struct {
	Enabled bool                                `json:"enabled"` // master switch: show the widgets at all
	Speed   float64                             `json:"speed"`   // joystick speed multiplier
	Widgets map[string]MobileVirtualMouseWidget `json:"widgets"`
}

// MobileVirtualMouseWidget is one widget's placement and appearance. Positions
// are fractions of the overlay area so the layout survives any screen size.
type MobileVirtualMouseWidget struct {
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Scale   float64 `json:"scale"`
	Opacity float64 `json:"opacity"`
	Enabled bool    `json:"enabled"`
}

type AutoMountImageConfig struct {
	Filename string `json:"filename"` // e.g. "ubuntu-24.04.iso"
	Source   string `json:"source"`   // "kvm" or "sd"
}

type VntConfig struct {
	Token      string `json:"token"`
	DeviceId   string `json:"device_id"`
	Name       string `json:"name"`
	ServerAddr string `json:"server_addr"`
	ConfigMode string `json:"config_mode"` // "params" or "file"
	ConfigFile string `json:"config_file"`
	Model      string `json:"model"`
	Password   string `json:"password"`
}

// Vnt2Config is the config for vnt2 (vnt 2.x). It is completely separate from
// VntConfig: the two tools never share state.
type Vnt2Config struct {
	NetworkCode string `json:"network_code"`
	DeviceId    string `json:"device_id"`
	Name        string `json:"name"`
	ServerAddr  string `json:"server_addr"`
	ConfigMode  string `json:"config_mode"` // "params" | "file" | "sub"
	ConfigFile  string `json:"config_file"` // TOML text, not INI
	SubLink     string `json:"sub_link"`    // server-issued subscription link, used by "sub" mode
	Password    string `json:"password"`
	// CtrlPort nil means never configured (fall back to vnt2DefaultCtrlPort),
	// 0 means explicitly disabled so vnt2_ctrl has nothing to talk to.
	CtrlPort *int `json:"ctrl_port,omitempty"`
}

func (c Vnt2Config) effectiveCtrlPort() int {
	if c.CtrlPort == nil {
		return vnt2DefaultCtrlPort
	}
	return *c.CtrlPort
}

type WireguardConfig struct {
	NetworkName string `json:"network_name"`
	ConfigFile  string `json:"config_file"`
}

const (
	configPath   = "/userdata/kvm_config.json"
	sdConfigPath = "/mnt/sdcard/kvm_config.json"
)

// builtOtaPublicKey is the hex-encoded Ed25519 public key for OTA signature verification,
// injected via -ldflags at build time. Empty string disables signature verification.
var builtOtaPublicKey = ""

var defaultConfig = &Config{
	STUN:                     "stun:stun.l.google.com:19302",
	TurnServers:              []TurnServer{},
	ActiveExtension:          "",
	KeyboardMacros:           []KeyboardMacro{},
	DisplayRotation:          "180",
	TimeZone:                 "UTC-8",
	KeyboardLayout:           "en_US",
	KeyboardFormFactor:       "ANSI",
	DisplayBrightnessPercent: 32,
	DisplayDimAfterSec:       120,  // 2 minutes
	DisplayOffAfterSec:       1800, // 30 minutes
	TLSMode:                  "",
	ForceHpd:                 false,
	UsbEnhancedDetection:     true,
	UsbEmulationEnabled:      true,
	UsbConfig: &usbgadget.Config{
		VendorId:     "0x1d6b", // The Linux Foundation
		ProductId:    "0x0104", // Multifunction Composite Gadget
		SerialNumber: "",
		Manufacturer: "KVM",
		Product:      "USB Emulation Device",
	},
	UsbDevices: &usbgadget.Devices{
		AbsoluteMouse: true,
		// Only one pointer/touch mode is registered at a time, so enabling both
		// by default would silently drop one of them. Absolute mouse is the
		// default KVM pointer, touch stays off until it is asked for.
		RelativeMouse: false,
		AbsoluteTouch: false,
		Keyboard:      true,
		MassStorage:   true,
		Audio:         false, // At any given time, only one of Audio and Mtp can be set to true
		Mtp:           false,
	},
	NetworkConfig:        &network.NetworkConfig{},
	AppliedNetworkConfig: nil,
	DefaultLogLevel:      "INFO",
	ZeroTierAutoStart:    false,
	TailScaleAutoStart:   false,
	TailScaleXEdge:       false,
	FrpcAutoStart:        false,
	NpcAutoStart:         false,
	CloudflaredAutoStart: false,
	IO0Status:            false,
	IO1Status:            false,
	AudioMode:            "disabled",
	LEDGreenMode:         "network-rx",
	LEDYellowMode:        "kernel-activity",
	AutoMountImage:       &AutoMountImageConfig{Filename: systemInfoImageFilename, Source: "kvm"},
	WireguardAutoStart:   false,
	NpuAppEnabled:        false,
	Firewall: &firewall.FirewallConfig{
		Base: firewall.FirewallBaseRule{
			InputPolicy:   "accept",
			OutputPolicy:  "accept",
			ForwardPolicy: "accept",
		},
		Rules:        []firewall.FirewallRule{},
		PortForwards: []firewall.FirewallPortRule{},
	},
}

var (
	config     *Config
	configLock = &sync.Mutex{}
)

type ConfigMigrationFunc func(raw json.RawMessage) (json.RawMessage, error)

var configMigrations = []ConfigMigrationFunc{
	migrateLocalAuthMode,
	migrateDisplayBrightnessPercent,
	migrateLegacyTruncatedEdid,
	migrateJapaneseMacLayout,
}

// migrateJapaneseMacLayout folds the "ja-JP-mac" language layout into the pair
// that replaced it: the ja-JP character layout plus the JIS_MAC form factor. A
// language layout could not express the Apple JIS key set, so it became a
// structure of its own; a config that still carries the old layout would fall
// back to en-US and lose the yen and IME keys.
func migrateJapaneseMacLayout(raw json.RawMessage) (json.RawMessage, error) {
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		return nil, fmt.Errorf("migrateJapaneseMacLayout: failed to parse config JSON: %w", err)
	}

	layoutRaw, exists := rawMap["keyboard_layout"]
	if !exists {
		return json.Marshal(rawMap)
	}

	var layout string
	if err := json.Unmarshal(layoutRaw, &layout); err != nil {
		return nil, fmt.Errorf("migrateJapaneseMacLayout: failed to parse keyboard_layout: %w", err)
	}
	// The registry declared the hyphenated form and the stored value the
	// underscored one, so both reach the device.
	if strings.ToLower(strings.ReplaceAll(layout, "_", "-")) != "ja-jp-mac" {
		return json.Marshal(rawMap)
	}

	layoutJSON, err := json.Marshal("ja_JP")
	if err != nil {
		return nil, fmt.Errorf("migrateJapaneseMacLayout: failed to encode keyboard_layout: %w", err)
	}
	formFactorJSON, err := json.Marshal("JIS_MAC")
	if err != nil {
		return nil, fmt.Errorf("migrateJapaneseMacLayout: failed to encode keyboard_form_factor: %w", err)
	}
	rawMap["keyboard_layout"] = layoutJSON
	rawMap["keyboard_form_factor"] = formFactorJSON

	return json.Marshal(rawMap)
}

// migrateLegacyTruncatedEdid replaces the legacy 128-byte default EDID (base
// block only, while byte 126 still announced one extension block) with the full
// 256-byte default. A custom EDID set by the user is left untouched.
func migrateLegacyTruncatedEdid(raw json.RawMessage) (json.RawMessage, error) {
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		return nil, fmt.Errorf("migrateLegacyTruncatedEdid: failed to parse config JSON: %w", err)
	}

	edidRaw, exists := rawMap["hdmi_edid_string"]
	if !exists {
		return json.Marshal(rawMap)
	}

	var edid string
	if err := json.Unmarshal(edidRaw, &edid); err != nil {
		return nil, fmt.Errorf("migrateLegacyTruncatedEdid: failed to parse hdmi_edid_string: %w", err)
	}
	if !strings.EqualFold(edid, legacyTruncatedEdidHex) {
		return json.Marshal(rawMap)
	}

	encoded, err := json.Marshal(defaultEdidHex)
	if err != nil {
		return nil, fmt.Errorf("migrateLegacyTruncatedEdid: failed to encode default EDID: %w", err)
	}
	rawMap["hdmi_edid_string"] = encoded
	return json.Marshal(rawMap)
}

// migrateDisplayBrightnessPercent replaces the legacy raw backlight level
// (display_max_brightness, 0-200) with a percentage (display_brightness_percent),
// so the web UI, the touchscreen slider and the config all share one unit.
func migrateDisplayBrightnessPercent(raw json.RawMessage) (json.RawMessage, error) {
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		return nil, fmt.Errorf("migrateDisplayBrightnessPercent: failed to parse config JSON: %w", err)
	}

	if _, exists := rawMap["display_brightness_percent"]; exists {
		delete(rawMap, "display_max_brightness")
		return json.Marshal(rawMap)
	}

	percent := defaultConfig.DisplayBrightnessPercent
	if levelRaw, exists := rawMap["display_max_brightness"]; exists {
		var level int
		if err := json.Unmarshal(levelRaw, &level); err == nil {
			percent = displayBacklightPercent(level)
		}
		delete(rawMap, "display_max_brightness")
	}

	// The darkest slider position is backlightMinPercent, a legacy "0" level
	// would leave the panel dark with no way to bring it back from the UI.
	if percent < backlightMinPercent {
		percent = backlightMinPercent
	}

	percentRaw, err := json.Marshal(percent)
	if err != nil {
		return nil, fmt.Errorf("migrateDisplayBrightnessPercent: failed to marshal percent: %w", err)
	}
	rawMap["display_brightness_percent"] = percentRaw

	result, err := json.Marshal(rawMap)
	if err != nil {
		return nil, fmt.Errorf("migrateDisplayBrightnessPercent: failed to marshal migrated config: %w", err)
	}
	return result, nil
}

func migrateLocalAuthMode(raw json.RawMessage) (json.RawMessage, error) {
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		return nil, fmt.Errorf("migrateLocalAuthMode: failed to parse config JSON: %w", err)
	}

	if authModeRaw, exists := rawMap["localAuthMode"]; exists {
		var authMode string
		if err := json.Unmarshal(authModeRaw, &authMode); err == nil {
			if authMode != "" {
				validModes := map[string]bool{"password": true, "noPassword": true}
				if !validModes[authMode] {
					rawMap["localAuthMode"] = json.RawMessage(`"password"`)
				}
			}
		} else {
			delete(rawMap, "localAuthMode")
		}
	}

	result, err := json.Marshal(rawMap)
	if err != nil {
		return nil, fmt.Errorf("migrateLocalAuthMode: failed to marshal migrated config: %w", err)
	}
	return result, nil
}

func runMigrations(raw json.RawMessage) (json.RawMessage, bool, error) {
	current := raw
	didMigrate := false
	for i, migration := range configMigrations {
		migrated, err := migration(current)
		if err != nil {
			return current, didMigrate, fmt.Errorf("migration %d failed: %w", i, err)
		}
		if string(migrated) != string(current) {
			didMigrate = true
			logger.Info().Int("migration", i).Msg("config migrated")
		}
		current = migrated
	}
	return current, didMigrate, nil
}

func writeRawConfig(path string, raw json.RawMessage) error {
	var indented bytes.Buffer
	if err := json.Indent(&indented, raw, "", "  "); err != nil {
		return fmt.Errorf("failed to indent config JSON: %w", err)
	}
	indented.WriteByte('\n')

	// Keep the last good config intact until the new credentials are fully written.
	file, err := os.CreateTemp(filepath.Dir(path), ".kvm_config-*")
	if err != nil {
		return fmt.Errorf("failed to create config file: %w", err)
	}
	defer file.Close()
	defer os.Remove(file.Name())

	if _, err := indented.WriteTo(file); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("failed to sync config file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("failed to close config file: %w", err)
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return fmt.Errorf("failed to replace config file: %w", err)
	}

	// Rename is the commit point; a later sync error must not roll memory back
	// to credentials that no longer match the file.
	dir, err := os.Open(filepath.Dir(path))
	if err == nil {
		err = dir.Sync()
		dir.Close()
	}
	if err != nil {
		logger.Warn().Err(err).Msg("failed to sync config directory")
	}

	return nil
}

func LoadConfig() error {
	configLock.Lock()
	defer configLock.Unlock()

	if config != nil {
		logger.Debug().Msg("config already loaded, skipping")
		return nil
	}

	if defaultConfig.UsbConfig.SerialNumber == "" {
		serialNumber, err := hwBox.SerialNumber()
		if err != nil {
			logger.Warn().Err(err).Msg("failed to extract serial number")
		} else {
			defaultConfig.UsbConfig.SerialNumber = serialNumber
		}
	}
	loadedConfig := *defaultConfig
	loaded, savedMigration, err := loadConfigFile(configPath, &loadedConfig)
	if err != nil {
		return err
	}
	config = &loadedConfig
	if !loaded {
		return nil
	}
	if savedMigration {
		SyncConfigSD(false)
	}

	if loadedConfig.UsbConfig == nil {
		loadedConfig.UsbConfig = defaultConfig.UsbConfig
	}

	if loadedConfig.UsbDevices == nil {
		copied := *defaultConfig.UsbDevices
		loadedConfig.UsbDevices = &copied
	}
	// Configs written before the pointer modes became exclusive carry every mode
	// as enabled. Settle the choice once here so the value the UI reads back is
	// the one the gadget actually registers.
	usbgadget.NormalizeInputMode(loadedConfig.UsbDevices, &usbgadget.Devices{})

	if loadedConfig.NetworkConfig == nil {
		loadedConfig.NetworkConfig = defaultConfig.NetworkConfig
	}

	if loadedConfig.Firewall == nil {
		loadedConfig.Firewall = defaultConfig.Firewall
	}

	if loadedConfig.TurnServers == nil {
		loadedConfig.TurnServers = []TurnServer{}
	}

	// Load serial port settings from config
	loadSerialSettingsFromConfig()

	logging.GetRootLogger().UpdateLogLevel(config.DefaultLogLevel)

	logger.Info().Str("path", configPath).Msg("config loaded")
	return nil
}

func loadConfigFile(path string, cfg *Config) (loaded, savedMigration bool, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return false, false, fmt.Errorf("read config: %w", err)
		}
		logger.Debug().Msg("config file does not exist, using default")
		return false, false, nil
	}

	// Validate the new fields before migrating or writing anything. A bad
	// port setting must not be renamed away and become dynamic on the next boot.
	var udpConfig *webRTCUDPConfig
	err = json.Unmarshal(raw, &udpConfig)
	if errors.Is(err, errInvalidWebRTCUDPPort) {
		return false, false, err
	}
	if udpConfig == nil {
		// Guard the migrations, which expect a JSON object and not null.
		if err == nil {
			return false, false, errors.New("expected a config JSON object")
		}
		udpConfig = &webRTCUDPConfig{}
	}
	ports := udpConfig.webRTCUDPPorts()
	if portErr := ports.Validate(); portErr != nil {
		return false, false, portErr
	}

	if err == nil {
		var migrated json.RawMessage
		var didMigrate bool
		migrated, didMigrate, err = runMigrations(raw)
		if err == nil {
			err = json.Unmarshal(migrated, cfg)
		}
		if err == nil {
			if err := cfg.webRTCUDPPorts().Validate(); err != nil {
				return false, false, err
			}
			if didMigrate {
				if writeErr := writeRawConfig(path, migrated); writeErr != nil {
					logger.Warn().Err(writeErr).Msg("failed to write migrated config, continuing with in-memory version")
				} else {
					logger.Info().Msg("migrated config saved to disk")
					savedMigration = true
				}
			}
			return true, savedMigration, nil
		}
	}

	if ports.Min != 0 {
		return false, false, errors.New("invalid configuration with restricted WebRTC UDP ports; correct the config file before restarting")
	}
	logger.Warn().Err(err).Msg("config file parsing or migration failed, preserving corrupt file")
	corruptPath := path + ".corrupt"
	_ = os.Rename(path, corruptPath)
	logger.Info().Str("corrupt_path", corruptPath).Msg("corrupt config preserved for diagnosis")
	return false, false, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := out.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}

	if err := out.Sync(); err != nil {
		return err
	}

	return nil
}

func SyncConfigSD(isUpdate bool) {
	resp, err := rpcGetSDMountStatus()
	if err != nil {
		logger.Error().Err(err).Msg("failed to get sd mount status")
		return
	}

	if resp.Status == SDMountOK {
		if _, err := os.Stat(configPath); err != nil {
			if err := SaveConfig(); err != nil {
				logger.Error().Err(err).Msg("failed to create kvm_config.json")
				return
			}
		}

		if isUpdate {
			if _, err := os.Stat(sdConfigPath); err == nil {
				if err := copyFile(sdConfigPath, configPath); err != nil {
					logger.Error().Err(err).Msg("failed to copy kvm_config.json from sdcard to userdata")
					return
				}
			} else {
				if err := copyFile(configPath, sdConfigPath); err != nil {
					logger.Error().Err(err).Msg("failed to copy kvm_config.json from userdata to sdcard")
					return
				}
			}
		} else {
			if err := copyFile(configPath, sdConfigPath); err != nil {
				logger.Error().Err(err).Msg("failed to copy kvm_config.json from userdata to sdcard")
				return
			}
		}
	}
}

func SaveConfig() error {
	configLock.Lock()
	defer configLock.Unlock()

	return saveConfigLocked()
}

// saveConfigLocked lets authentication verify, persist and consume credentials
// under the same configLock. The caller must hold configLock.
func saveConfigLocked() error {
	logger.Trace().Str("path", configPath).Msg("Saving config")

	raw, err := json.Marshal(config)
	if err != nil {
		return fmt.Errorf("failed to encode config: %w", err)
	}
	if err := writeRawConfig(configPath, raw); err != nil {
		return err
	}

	SyncConfigSD(false)

	return nil
}

// apiKeyPrefix marks MCP API keys so a leaked key is recognizable on sight.
// Keys generated before this prefix existed stay valid as they are.
const apiKeyPrefix = "lfk_mcp_"

func generateAPIKey() (string, error) {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return apiKeyPrefix + hex.EncodeToString(bytes), nil
}

func ensureConfigLoaded() {
	if config == nil {
		LoadConfig()
	}
}

var systemInfoWriteLock sync.Mutex

// systemInfoImageFilename is the image auto-mounted by default. Kept in one place
// because the auto-mount logic and the image writer must agree on the name.
const systemInfoImageFilename = "system_info.img"

func writeSystemInfoImg() error {
	systemInfoWriteLock.Lock()
	defer systemInfoWriteLock.Unlock()

	imgPath := filepath.Join(imagesFolder, systemInfoImageFilename)
	unverifiedimgPath := imgPath + ".unverified"
	mountPoint := "/mnt/system_info"

	run := func(cmd string, args ...string) error {
		c := exec.Command(cmd, args...)
		c.Stdout = os.Stdout
		c.Stderr = os.Stderr
		return c.Run()
	}

	if _, err := os.Stat(unverifiedimgPath); err == nil {
		err := os.Rename(unverifiedimgPath, imgPath)
		if err != nil {
			return fmt.Errorf("failed to rename %s to %s: %v", unverifiedimgPath, imgPath, err)
		}
		return nil
	}

	isMounted := false
	if f, err := os.Open("/proc/mounts"); err == nil {
		defer f.Close()
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if len(fields) >= 2 && fields[1] == mountPoint {
				isMounted = true
				break
			}
		}
	}

	if isMounted {
		logger.Info().Msgf("%s is mounted, umounting...\n", mountPoint)
		_ = run("umount", mountPoint)
	}

	if _, err := os.Stat(mountPoint); err == nil {
		if err := os.Remove(mountPoint); err != nil {
			return fmt.Errorf("failed to remove %s: %v", mountPoint, err)
		}
	}

	if _, err := os.Stat(imgPath); err == nil {
		if err := copyFile(imgPath, unverifiedimgPath); err != nil {
			logger.Error().Err(err).Msg("failed to copy system_info.img")
			return err
		}
	} else {
		if err := run("dd", "if=/dev/zero", "of="+unverifiedimgPath, "bs=1M", "count=4"); err != nil {
			return fmt.Errorf("dd failed: %v", err)
		}

		if err := run("mkfs.vfat", unverifiedimgPath); err != nil {
			return fmt.Errorf("mkfs.vfat failed: %v", err)
		}
	}

	if err := os.MkdirAll(mountPoint, 0o755); err != nil {
		return fmt.Errorf("mkdir failed: %v", err)
	}

	if err := run("mount", "-o", "loop", unverifiedimgPath, mountPoint); err != nil {
		return fmt.Errorf("mount failed: %v", err)
	}

	if err := run("cp", "/etc/hostname", mountPoint+"/hostname.txt"); err != nil {
		return fmt.Errorf("copy hostname failed: %v", err)
	}
	if err := run("sh", "-c", "ip addr show > "+mountPoint+"/network_info.txt"); err != nil {
		return fmt.Errorf("write network info failed: %v", err)
	}

	_ = run("umount", mountPoint)
	if err := os.RemoveAll(mountPoint); err != nil {
		return fmt.Errorf("failed to remove %s: %v", mountPoint, err)
	}

	if err := os.Rename(unverifiedimgPath, imgPath); err != nil {
		return fmt.Errorf("failed to rename %s to %s: %v", unverifiedimgPath, imgPath, err)
	}

	logger.Info().Msg("system_info.img update successfully")
	return nil
}

// authConfigStore is the slice of the device config internal/auth owns: the
// local credentials, the TOTP enrolment and the auth mode switch.
//
// It reads and writes the daemon config directly and never takes a lock. The
// authenticator holds configLock around every read-modify-write pair, on the
// same lock the admission checks in this package use, so a login cannot race a
// config save.
type authConfigStore struct{}

func (authConfigStore) HashedPassword() string     { return config.HashedPassword }
func (authConfigStore) SetHashedPassword(v string) { config.HashedPassword = v }

func (authConfigStore) LocalAuthMode() string     { return config.LocalAuthMode }
func (authConfigStore) SetLocalAuthMode(v string) { config.LocalAuthMode = v }

func (authConfigStore) LocalAuthToken() string     { return config.LocalAuthToken }
func (authConfigStore) SetLocalAuthToken(v string) { config.LocalAuthToken = v }

func (authConfigStore) TotpEnabled() bool     { return config.TotpEnabled }
func (authConfigStore) SetTotpEnabled(v bool) { config.TotpEnabled = v }

func (authConfigStore) TotpSecret() string     { return config.TotpSecret }
func (authConfigStore) SetTotpSecret(v string) { config.TotpSecret = v }

func (authConfigStore) TotpLastStep() int64     { return config.TotpLastStep }
func (authConfigStore) SetTotpLastStep(v int64) { config.TotpLastStep = v }

func (authConfigStore) TotpRecoveryCodes() []string     { return config.TotpRecoveryCodes }
func (authConfigStore) SetTotpRecoveryCodes(v []string) { config.TotpRecoveryCodes = v }

// Save persists the config. The authenticator calls it with configLock held, on
// the same terms the daemon used when this code lived in the root package.
func (authConfigStore) Save() error { return saveConfigLocked() }
