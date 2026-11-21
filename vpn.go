package kvm

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type TailScaleSettings struct {
	State    string `json:"state"`
	LoginUrl string `json:"loginUrl"`
	IP       string `json:"ip"`
	XEdge    bool   `json:"xEdge"`
}

type VpnAutoStartStatus struct {
	Tool       string `json:"tool"`
	Status     string `json:"status"` // retrying, failed, succeeded
	Attempts   int    `json:"attempts"`
	MaxRetries int    `json:"maxRetries"`
	LastError  string `json:"lastError"`
}

var (
	vpnAutoStartStatusMu  sync.RWMutex
	vpnAutoStartStatusMap = make(map[string]VpnAutoStartStatus)
)

func setVpnAutoStartStatus(status VpnAutoStartStatus) {
	vpnAutoStartStatusMu.Lock()
	defer vpnAutoStartStatusMu.Unlock()
	vpnAutoStartStatusMap[status.Tool] = status
}

func rpcGetVpnAutoStartStatus() map[string]VpnAutoStartStatus {
	vpnAutoStartStatusMu.RLock()
	defer vpnAutoStartStatusMu.RUnlock()

	result := make(map[string]VpnAutoStartStatus, len(vpnAutoStartStatusMap))
	for tool, status := range vpnAutoStartStatusMap {
		result[tool] = status
	}
	return result
}

func startVpnAutoStartTask(tool string, fn func() error) {
	const retryDelay = 10 * time.Second
	const maxAttempts = 3

	go func() {
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			err := fn()
			if err == nil {
				setVpnAutoStartStatus(VpnAutoStartStatus{
					Tool:       tool,
					Status:     "succeeded",
					Attempts:   attempt,
					MaxRetries: maxAttempts - 1,
				})
				return
			}

			status := VpnAutoStartStatus{
				Tool:       tool,
				Status:     "failed",
				Attempts:   attempt,
				MaxRetries: maxAttempts - 1,
				LastError:  err.Error(),
			}

			if attempt < maxAttempts {
				status.Status = "retrying"
				setVpnAutoStartStatus(status)
				vpnLogger.Error().Err(err).Str("tool", tool).Int("attempt", attempt).Dur("retry_after", retryDelay).Msg("VPN auto start failed, retry scheduled")
				time.Sleep(retryDelay)
				continue
			}

			setVpnAutoStartStatus(status)
			vpnLogger.Error().Err(err).Str("tool", tool).Int("attempt", attempt).Msg("VPN auto start failed after retries")
		}
	}()
}

func rpcCancelTailScale() error {
	_, err := CallVpnCtrlAction("cancel_tailscale", map[string]interface{}{"type": "no_param"})
	if err != nil {
		return err
	}
	return nil
}

func rpcLoginTailScale(xEdge bool) (TailScaleSettings, error) {
	settings := TailScaleSettings{
		State:    "connecting",
		XEdge:    xEdge,
		LoginUrl: "",
		IP:       "",
	}

	_, err := CallVpnCtrlAction("login_tailscale", map[string]interface{}{"xEdge": xEdge})
	if err != nil {
		return settings, err
	}

	for i := 0; i < 15; i++ {
		time.Sleep(2 * time.Second)

		resp, err := CallVpnCtrlAction("get_tailscale_state", map[string]interface{}{"type": "no_param"})
		if err != nil {
			return settings, err
		}
		if resp.Event == "tailscale_state" {
			if _, ok := resp.Result["state"]; ok {
				settings.State = resp.Result["state"].(string)
			}
			if _, ok := resp.Result["ip"]; ok {
				settings.IP = resp.Result["ip"].(string)
			}
			if _, ok := resp.Result["loginUrl"]; ok {
				settings.LoginUrl = resp.Result["loginUrl"].(string)
			}
			if _, ok := resp.Result["xEdge"]; ok {
				settings.XEdge = resp.Result["xEdge"].(bool)
			}
		}

		switch settings.State {
		case "logined":
			config.TailScaleAutoStart = true
			config.TailScaleXEdge = settings.XEdge
			err := SaveConfig()
			if err != nil {
				vpnLogger.Error().Err(err).Msg("failed to save config")
			}
			return settings, err
		case "connected":
			config.TailScaleAutoStart = true
			config.TailScaleXEdge = settings.XEdge
			err = SaveConfig()
			if err != nil {
				vpnLogger.Error().Err(err).Msg("failed to save config")
			}
			return settings, err
		case "connecting":
			if i >= 10 {
				settings.State = "disconnected"
			} else {
				settings.State = "connecting"
			}
		case "cancel":
			err := rpcLogoutTailScale()
			if err != nil {
				vpnLogger.Error().Err(err).Msg("failed to logout tailscale")
			}
			settings.State = "disconnected"
			return settings, nil
		default:
			settings.State = "disconnected"
		}
	}

	return settings, nil
}

func rpcLogoutTailScale() error {
	_, err := CallVpnCtrlAction("logout_tailscale", map[string]interface{}{"type": "no_param"})
	if err != nil {
		return err
	}
	config.TailScaleAutoStart = false

	if err := SaveConfig(); err != nil {
		return err
	}

	return nil
}

func rpcGetTailScaleSettings() (TailScaleSettings, error) {
	settings := TailScaleSettings{}

	resp, err := CallVpnCtrlAction("get_tailscale_state", map[string]interface{}{"type": "no_param"})
	if err != nil {
		return settings, err
	}
	if resp.Event == "tailscale_state" {
		if _, ok := resp.Result["state"]; ok {
			settings.State = resp.Result["state"].(string)
		}
		if _, ok := resp.Result["ip"]; ok {
			settings.IP = resp.Result["ip"].(string)
		}
		if _, ok := resp.Result["loginUrl"]; ok {
			settings.LoginUrl = resp.Result["loginUrl"].(string)
		}
		if _, ok := resp.Result["xEdge"]; ok {
			settings.XEdge = resp.Result["xEdge"].(bool)
		}
	}

	return settings, nil
}

type ZeroTierSettings struct {
	State     string `json:"state"`
	NetworkID string `json:"networkID"`
	IP        string `json:"ip"`
}

func rpcLoginZeroTier(networkID string) (ZeroTierSettings, error) {
	LoadConfig()
	settings := ZeroTierSettings{
		State:     "connecting",
		NetworkID: networkID,
		IP:        "",
	}

	resp, err := CallVpnCtrlAction("login_zerotier", map[string]interface{}{
		"network_id":        networkID,
		"config_network_id": config.ZeroTierNetworkID,
	})
	if err != nil {
		return ZeroTierSettings{}, err
	}
	if resp.Event == "zerotier_state" {
		if _, ok := resp.Result["state"]; ok {
			settings.State = resp.Result["state"].(string)
		}
		if _, ok := resp.Result["network_id"]; ok {
			settings.NetworkID = resp.Result["network_id"].(string)
		}
		if _, ok := resp.Result["ip"]; ok {
			settings.IP = resp.Result["ip"].(string)
		}
	}

	switch settings.State {
	case "closed":
		config.ZeroTierAutoStart = false
		config.ZeroTierNetworkID = ""
		if err := SaveConfig(); err != nil {
			vpnLogger.Error().Err(err).Msg("failed to save config")
		}
	case "connected", "logined":
		config.ZeroTierAutoStart = true
		config.ZeroTierNetworkID = settings.NetworkID
		if err := SaveConfig(); err != nil {
			vpnLogger.Error().Err(err).Msg("failed to save config")
		}
	}
	/* disconnected - does not handle */

	return settings, nil
}

func rpcLogoutZeroTier(networkID string) error {
	_, err := CallVpnCtrlAction("logout_zerotier", map[string]interface{}{
		"network_id": networkID,
	})
	if err != nil {
		return err
	}

	config.ZeroTierAutoStart = false
	config.ZeroTierNetworkID = ""
	if err := SaveConfig(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

func rpcGetZeroTierSettings() (ZeroTierSettings, error) {
	LoadConfig()
	configNetworkID := fmt.Sprintf("%v", config.ZeroTierNetworkID)
	settings := ZeroTierSettings{
		State:     "disconnected",
		NetworkID: configNetworkID,
		IP:        "",
	}

	resp, err := CallVpnCtrlAction("get_zerotier_state", map[string]interface{}{
		"network_id": configNetworkID,
	})
	if err != nil {
		return settings, err
	}
	if resp.Event == "zerotier_state" {
		if _, ok := resp.Result["state"]; ok {
			settings.State = resp.Result["state"].(string)
		}
		if _, ok := resp.Result["network_id"]; ok {
			settings.NetworkID = resp.Result["network_id"].(string)
		}
		if _, ok := resp.Result["ip"]; ok {
			settings.IP = resp.Result["ip"].(string)
		}
	}

	return settings, nil
}

type VpnUpdateDisplayState struct {
	TailScaleState string `json:"tailscale_state"`
	ZeroTierState  string `json:"zerotier_state"`
	Error          string `json:"error,omitempty"` //no_signal, no_lock, out_of_range
}

func HandleVpnDisplayUpdateMessage(event CtrlResponse) {
	waitDisplayUpdate.Lock()
	defer waitDisplayUpdate.Unlock()
	waitDisplayCtrlClientConnected()

	vpnUpdateDisplayState := VpnUpdateDisplayState{}
	err := json.Unmarshal(event.Data, &vpnUpdateDisplayState)
	if err != nil {
		vpnLogger.Warn().Err(err).Msg("Error parsing vpn state json")
		return
	}

	// The display firmware in use no longer defines these two labels, so every
	// update is answered with "object not found" and the ctrl channel is flooded
	// with identical lv_label_set_text commands. Left commented out rather than
	// deleted so the wiring is obvious if the labels are ever added back to the UI.
	//
	// switch vpnUpdateDisplayState.TailScaleState {
	// case "connected":
	// 	updateLabelIfChanged("Network_TailScale_Label", "Connected")
	// case "logined":
	// 	updateLabelIfChanged("Network_TailScale_Label", "Logined")
	// default:
	// 	updateLabelIfChanged("Network_TailScale_Label", "Disconnected")
	// }
	//
	// switch vpnUpdateDisplayState.ZeroTierState {
	// case "connected":
	// 	updateLabelIfChanged("Network_ZeroTier_Label", "Connected")
	// case "logined":
	// 	updateLabelIfChanged("Network_ZeroTier_Label", "Logined")
	// default:
	// 	updateLabelIfChanged("Network_ZeroTier_Label", "Disconnected")
	// }
}

type FrpcStatus struct {
	Running bool `json:"running"`
}

var (
	frpcTomlPath = "/userdata/frpc/frpc.toml"
	frpcLogPath  = "/tmp/frpc.log"
)

func frpcRunning() bool {
	return commRunning("frpc")
}

func rpcGetFrpcLog() (string, error) {
	f, err := os.Open(frpcLogPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("frpc log file not exist")
		}
		return "", err
	}
	defer f.Close()

	const want = 30
	lines := make([]string, 0, want+10)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > want {
			lines = lines[1:]
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}

	var buf []byte
	for _, l := range lines {
		buf = append(buf, l...)
		buf = append(buf, '\n')
	}
	return string(buf), nil
}

func rpcGetFrpcToml() (string, error) {
	return config.FrpcToml, nil
}

func rpcStartFrpc(frpcToml string) error {
	if frpcRunning() {
		_ = exec.Command("pkill", "-x", "frpc").Run()
	}

	if frpcToml != "" {
		_ = os.MkdirAll(filepath.Dir(frpcTomlPath), 0700)
		if err := os.WriteFile(frpcTomlPath, []byte(frpcToml), 0600); err != nil {
			return err
		}
		cmd := exec.Command(resolveVpnToolBinary("frpc", "frpc"), "-c", frpcTomlPath)
		cmd.Stdout = nil
		cmd.Stderr = nil
		logFile, err := os.OpenFile(frpcLogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		if err != nil {
			return err
		}
		defer logFile.Close()
		cmd.Stdout = logFile
		cmd.Stderr = logFile

		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

		if err := cmd.Start(); err != nil {
			return fmt.Errorf("start frpc failed: %w", err)
		} else {
			config.FrpcAutoStart = true
			config.FrpcToml = frpcToml
			if err := SaveConfig(); err != nil {
				return fmt.Errorf("failed to save config: %w", err)
			}
		}
	} else {
		return fmt.Errorf("frpcToml is empty")
	}

	return nil
}

func rpcStopFrpc() error {
	if frpcRunning() {
		err := exec.Command("pkill", "-x", "frpc").Run()
		if err != nil {
			return fmt.Errorf("failed to stop frpc: %w", err)
		}
	}

	config.FrpcAutoStart = false
	err := SaveConfig()
	if err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

func rpcGetFrpcStatus() (FrpcStatus, error) {
	return FrpcStatus{Running: frpcRunning()}, nil
}

type NpcStatus struct {
	Running bool `json:"running"`
}

var (
	npcLogPath     = "/tmp/npc.log"
	npcLegacyPath  = "/usr/bin/npc/npc"
	npcLogTailSize = 50
)

func npcRunning() bool {
	return commRunning("npc")
}

// resolveNpcBinary prefers the managed (downloaded) binary, then the vendor path
// shipped on the device image, and finally falls back to PATH lookup. The vendor
// path is registered on the npc tool spec, so both the version manager and the
// launcher agree on where the binary is.
func resolveNpcBinary() string {
	return resolveVpnToolBinary("npc", "npc")
}

func rpcGetNpcLog() (string, error) {
	f, err := os.Open(npcLogPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("npc log file not exist")
		}
		return "", err
	}
	defer f.Close()

	lines := make([]string, 0, npcLogTailSize+10)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > npcLogTailSize {
			lines = lines[1:]
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}

	var buf []byte
	for _, l := range lines {
		buf = append(buf, l...)
		buf = append(buf, '\n')
	}
	return string(buf), nil
}

func rpcGetNpcArgs() (string, error) {
	return config.NpcArgs, nil
}

// splitNpcArgs splits a command line tail into argv, honouring single/double
// quotes so pasted nps launch strings such as -launch="npc://...&k=v" stay whole.
func splitNpcArgs(raw string) ([]string, error) {
	var (
		args    []string
		current strings.Builder
		quote   rune
		escaped bool
		hasArg  bool
	)

	for _, r := range raw {
		switch {
		case escaped:
			// A backslash makes the next character literal, so a pasted
			// `-launch=\"npc://...\"` keeps its quotes instead of opening a
			// quoted section.
			current.WriteRune(r)
			escaped = false
			hasArg = true
		case r == '\\':
			escaped = true
		case quote != 0:
			if r == quote {
				quote = 0
				continue
			}
			current.WriteRune(r)
			hasArg = true
		case r == '\'' || r == '"':
			quote = r
			hasArg = true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if hasArg {
				args = append(args, current.String())
				current.Reset()
				hasArg = false
			}
		default:
			current.WriteRune(r)
			hasArg = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("npc arguments contain an unterminated quote")
	}
	if hasArg {
		args = append(args, current.String())
	}

	// Tolerate a pasted full command line: drop a leading npc executable path.
	if len(args) > 0 && filepath.Base(args[0]) == "npc" {
		args = args[1:]
	}
	if len(args) == 0 {
		return nil, fmt.Errorf("npc arguments is empty")
	}
	return args, nil
}

// npcStartupProbe is how long a freshly started process has to stay alive before
// the autostart flag is persisted. A wrong command line makes npc exit at once,
// and remembering that as "enabled" would retry the same bad config on every boot.
const npcStartupProbe = 2 * time.Second

func rpcStartNpc(args string) error {
	if npcRunning() {
		_ = exec.Command("pkill", "-x", "npc").Run()
	}

	npcArgs, err := splitNpcArgs(args)
	if err != nil {
		return err
	}

	logFile, err := os.OpenFile(npcLogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	defer logFile.Close()

	npcBinary := resolveNpcBinary()
	cmd := exec.Command(npcBinary, npcArgs...)
	// npc resolves its `conf` directory against the working directory, and the
	// image keeps the binary inside its own directory, so run it from there.
	if dir := filepath.Dir(npcBinary); dir != "." && dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start npc failed: %w", err)
	}

	time.Sleep(npcStartupProbe)
	if !npcRunning() {
		logTail, _ := rpcGetNpcLog()
		return fmt.Errorf("npc exited right after start: %s", strings.TrimSpace(logTail))
	}

	config.NpcAutoStart = true
	config.NpcArgs = args
	if err := SaveConfig(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

func rpcStopNpc() error {
	if npcRunning() {
		if err := exec.Command("pkill", "-x", "npc").Run(); err != nil {
			return fmt.Errorf("failed to stop npc: %w", err)
		}
	}

	config.NpcAutoStart = false
	if err := SaveConfig(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

func rpcGetNpcStatus() (NpcStatus, error) {
	return NpcStatus{Running: npcRunning()}, nil
}

type CloudflaredStatus struct {
	Running bool `json:"running"`
}

func cloudflaredRunning() bool {
	// Only treat long-running tunnel process as running.
	// This avoids false positives from short-lived version checks like `cloudflared -v`.
	return scanProc().hasCmdline("cloudflared", "cloudflared", "tunnel", "run")
}

var (
	cloudflaredLogPath = "/tmp/cloudflared.log"
)

func rpcStartCloudflared(token string) error {
	if cloudflaredRunning() {
		_ = exec.Command("pkill", "-x", "cloudflared").Run()
	}
	if token == "" {
		return fmt.Errorf("cloudflared token is empty")
	}
	cmd := exec.Command(resolveVpnToolBinary("cloudflared", "cloudflared"), "tunnel", "run", "--token", token)
	logFile, err := os.OpenFile(cloudflaredLogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	defer logFile.Close()
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start cloudflared failed: %w", err)
	}
	config.CloudflaredAutoStart = true
	config.CloudflaredToken = token
	if err := SaveConfig(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

func rpcStopCloudflared() error {
	if cloudflaredRunning() {
		err := exec.Command("pkill", "-x", "cloudflared").Run()
		if err != nil {
			return fmt.Errorf("failed to stop cloudflared: %w", err)
		}
	}
	config.CloudflaredAutoStart = false
	if err := SaveConfig(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

func rpcGetCloudflaredStatus() (CloudflaredStatus, error) {
	return CloudflaredStatus{Running: cloudflaredRunning()}, nil
}

func rpcGetCloudflaredLog() (string, error) {
	f, err := os.Open(cloudflaredLogPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("cloudflared log file not exist")
		}
		return "", err
	}
	defer f.Close()

	const want = 30
	lines := make([]string, 0, want+10)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > want {
			lines = lines[1:]
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}

	var buf []byte
	for _, l := range lines {
		buf = append(buf, l...)
		buf = append(buf, '\n')
	}
	return string(buf), nil
}

type EasytierStatus struct {
	Running bool `json:"running"`
}

type EasytierConfig struct {
	ConfigMode string `json:"config_mode"`
	Name       string `json:"name"`
	Secret     string `json:"secret"`
	Node       string `json:"node"`
	ConfigFile string `json:"config_file"`
}

var (
	easytierLogPath        = "/tmp/easytier.log"
	easytierConfigFilePath = "/userdata/easytier/config.toml"
)

func easytierRunning() bool {
	return commRunning("easytier-core")
}

func rpcGetEasyTierLog() (string, error) {
	f, err := os.Open(easytierLogPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("easytier log file not exist")
		}
		return "", err
	}
	defer f.Close()

	const want = 30
	lines := make([]string, 0, want+10)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > want {
			lines = lines[1:]
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}

	var buf []byte
	for _, l := range lines {
		buf = append(buf, l...)
		buf = append(buf, '\n')
	}
	return string(buf), nil
}

func rpcGetEasyTierNodeInfo() (string, error) {
	cmd := exec.Command(resolveVpnToolBinary("easytier", "easytier-cli"), "node")
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to get easytier node info: %w", err)
	}

	return string(output), nil
}

func rpcGetEasyTierConfig() (EasytierConfig, error) {
	return config.EasytierConfig, nil
}

// buildEasyTierArgs builds the easytier-core arguments for the selected config
// mode. In config file mode easytier-core ignores every other CLI flag, so the
// file is the single source of truth; in params mode only the network name is
// mandatory, the secret and the peer node are optional.
func buildEasyTierArgs(configMode, name, secret, node, configFile string) ([]string, error) {
	if configMode == "file" {
		if configFile == "" {
			return nil, fmt.Errorf("easytier config file is required in file mode")
		}
		if err := os.MkdirAll(filepath.Dir(easytierConfigFilePath), 0700); err != nil {
			return nil, fmt.Errorf("failed to create easytier config dir: %w", err)
		}
		if err := os.WriteFile(easytierConfigFilePath, []byte(configFile), 0600); err != nil {
			return nil, fmt.Errorf("failed to write easytier config file: %w", err)
		}
		return []string{"-c", easytierConfigFilePath}, nil
	}

	if name == "" {
		return nil, fmt.Errorf("easytier network name is required in params mode")
	}

	// -d lets easytier pick a free address in the network subnet
	args := []string{"-d", "--network-name", name}
	if secret != "" {
		args = append(args, "--network-secret", secret)
	}
	if node != "" {
		args = append(args, "-p", node)
	}
	return args, nil
}

func rpcStartEasyTier(configMode, name, secret, node, configFile string) error {
	if easytierRunning() {
		_ = exec.Command("pkill", "-x", "easytier-core").Run()
	}

	if configMode == "" {
		configMode = "params"
	}

	args, err := buildEasyTierArgs(configMode, name, secret, node, configFile)
	if err != nil {
		return err
	}

	cmd := exec.Command(resolveVpnToolBinary("easytier", "easytier-core"), args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	logFile, err := os.OpenFile(easytierLogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("failed to open easytier log file: %w", err)
	}
	defer logFile.Close()
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start easytier failed: %w", err)
	} else {
		config.EasytierAutoStart = true
		config.EasytierConfig = EasytierConfig{
			ConfigMode: configMode,
			Name:       name,
			Secret:     secret,
			Node:       node,
			ConfigFile: configFile,
		}
		if err := SaveConfig(); err != nil {
			return fmt.Errorf("failed to save config: %w", err)
		}
	}

	return nil
}

func rpcStopEasyTier() error {
	if easytierRunning() {
		err := exec.Command("pkill", "-x", "easytier-core").Run()
		if err != nil {
			return fmt.Errorf("failed to stop easytier: %w", err)
		}
	}

	config.EasytierAutoStart = false
	err := SaveConfig()
	if err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

func rpcGetEasyTierStatus() (EasytierStatus, error) {
	return EasytierStatus{Running: easytierRunning()}, nil
}

type VntStatus struct {
	Running bool `json:"running"`
}

var (
	vntLogPath        = "/tmp/vnt.log"
	vntConfigFilePath = "/userdata/vnt/vnt.ini"
)

func vntRunning() bool {
	return commRunning("vnt-cli")
}

func rpcGetVntLog() (string, error) {
	f, err := os.Open(vntLogPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("vnt log file not exist")
		}
		return "", err
	}
	defer f.Close()

	const want = 30
	lines := make([]string, 0, want+10)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > want {
			lines = lines[1:]
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}

	var buf []byte
	for _, l := range lines {
		buf = append(buf, l...)
		buf = append(buf, '\n')
	}
	return string(buf), nil
}

func rpcGetVntInfo() (string, error) {
	cmd := exec.Command(resolveVpnToolBinary("vnt", "vnt-cli"), "--info")
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to get vnt info: %w", err)
	}

	return string(output), nil
}

func rpcGetVntConfig() (VntConfig, error) {
	return config.VntConfig, nil
}

func rpcGetVntConfigFile() (string, error) {
	return config.VntConfig.ConfigFile, nil
}

func rpcStartVnt(configMode, token, deviceId, name, serverAddr, configFile string, model string, password string) error {
	if vntRunning() {
		_ = exec.Command("pkill", "-x", "vnt-cli").Run()
	}

	var args []string

	if configMode == "file" {
		// Use config file mode
		if configFile == "" {
			return fmt.Errorf("vnt config file is required in file mode")
		}

		// Save config file
		_ = os.MkdirAll(filepath.Dir(vntConfigFilePath), 0700)
		if err := os.WriteFile(vntConfigFilePath, []byte(configFile), 0600); err != nil {
			return fmt.Errorf("failed to write vnt config file: %w", err)
		}

		args = []string{"-f", vntConfigFilePath}
	} else {
		// Use params mode (default)
		if token == "" {
			return fmt.Errorf("vnt token is required in params mode")
		}

		args = []string{"-k", token}

		if deviceId != "" {
			args = append(args, "-d", deviceId)
		}

		if name != "" {
			args = append(args, "-n", name)
		}

		if serverAddr != "" {
			args = append(args, "-s", serverAddr)
		}

		// Encryption model and password
		if model != "" {
			args = append(args, "--model", model)
		}
		if password != "" {
			args = append(args, "-w", password)
		}

		args = append(args, "--compressor", "lz4")
	}

	cmd := exec.Command(resolveVpnToolBinary("vnt", "vnt-cli"), args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	logFile, err := os.OpenFile(vntLogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("failed to open vnt log file: %w", err)
	}
	defer logFile.Close()
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start vnt failed: %w", err)
	} else {
		config.VntAutoStart = true
		config.VntConfig = VntConfig{
			ConfigMode: configMode,
			Token:      token,
			DeviceId:   deviceId,
			Name:       name,
			ServerAddr: serverAddr,
			ConfigFile: configFile,
			Model:      model,
			Password:   password,
		}
		if err := SaveConfig(); err != nil {
			return fmt.Errorf("failed to save config: %w", err)
		}
	}

	return nil
}

func rpcStopVnt() error {
	if vntRunning() {
		err := exec.Command("pkill", "-x", "vnt-cli").Run()
		if err != nil {
			return fmt.Errorf("failed to stop vnt: %w", err)
		}
	}

	config.VntAutoStart = false
	err := SaveConfig()
	if err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

func rpcGetVntStatus() (VntStatus, error) {
	return VntStatus{Running: vntRunning()}, nil
}

// vnt2 (VNT 2.x) is managed as a separate tool: its own binaries, config file,
// log, process name and RPC methods. Nothing here is shared with vnt1 above.
const vnt2DefaultCtrlPort = 29871

type Vnt2Status struct {
	Running bool `json:"running"`
}

var (
	vnt2LogPath        = "/tmp/vnt2.log"
	vnt2ConfigFilePath = "/userdata/vnt2/vnt.toml"
)

func vnt2Running() bool {
	return commRunning("vnt2_cli")
}

func readLogTail(path string, want int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("log file not exist: %s", path)
		}
		return "", err
	}
	defer f.Close()

	lines := make([]string, 0, want+10)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > want {
			lines = lines[1:]
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}

	var buf []byte
	for _, l := range lines {
		buf = append(buf, l...)
		buf = append(buf, '\n')
	}
	return string(buf), nil
}

func rpcGetVnt2Log() (string, error) {
	return readLogTail(vnt2LogPath, 30)
}

func rpcGetVnt2Info() (string, error) {
	port := config.Vnt2Config.effectiveCtrlPort()
	if port <= 0 {
		return "", fmt.Errorf("vnt2 control service is disabled, set a control port to use info")
	}
	cmd := exec.Command(
		resolveVpnToolBinary("vnt2", "vnt2_ctrl"),
		"--port", strconv.Itoa(port),
		"info",
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("failed to get vnt2 info: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return string(output), nil
}

func rpcGetVnt2Config() (Vnt2Config, error) {
	return config.Vnt2Config, nil
}

func rpcGetVnt2ConfigFile() (string, error) {
	return config.Vnt2Config.ConfigFile, nil
}

func buildVnt2Args(configMode, networkCode, deviceId, name, serverAddr, configFile, password, subLink string) ([]string, error) {
	switch configMode {
	case "file":
		if configFile == "" {
			return nil, fmt.Errorf("vnt2 config file is required in file mode")
		}
		_ = os.MkdirAll(filepath.Dir(vnt2ConfigFilePath), 0700)
		if err := os.WriteFile(vnt2ConfigFilePath, []byte(configFile), 0600); err != nil {
			return nil, fmt.Errorf("failed to write vnt2 config file: %w", err)
		}
		return []string{"--conf", vnt2ConfigFilePath}, nil
	case "sub":
		// The subscription link carries network code, password, server and the
		// device identity issued by the dashboard, so --sub alone is all that is
		// needed: overriding the identity here would disagree with the server.
		if subLink == "" {
			return nil, fmt.Errorf("vnt2 subscription link is required in subscription mode")
		}
		return []string{"--sub", subLink}, nil
	default: // params
		if networkCode == "" {
			return nil, fmt.Errorf("vnt2 network code is required in params mode")
		}
		args := []string{"--network-code", networkCode}
		if deviceId != "" {
			args = append(args, "--device-id", deviceId)
		}
		if name != "" {
			args = append(args, "--device-name", name)
		}
		if serverAddr != "" {
			args = append(args, "--server", serverAddr)
		}
		if password != "" {
			args = append(args, "--password", password)
		}
		// vnt2 has no --compressor flag; --compress enables LZ4.
		args = append(args, "--compress")
		return args, nil
	}
}

func rpcStartVnt2(configMode, networkCode, deviceId, name, serverAddr, configFile, password, subLink string, ctrlPort int) error {
	if ctrlPort < 0 || ctrlPort > 65535 {
		return fmt.Errorf("invalid vnt2 control port: %d", ctrlPort)
	}

	if vnt2Running() {
		_ = exec.Command("pkill", "-x", "vnt2_cli").Run()
	}

	args, err := buildVnt2Args(configMode, networkCode, deviceId, name, serverAddr, configFile, password, subLink)
	if err != nil {
		return err
	}
	args = append(args, "--ctrl-port", strconv.Itoa(ctrlPort))

	cmd := exec.Command(resolveVpnToolBinary("vnt2", "vnt2_cli"), args...)
	logFile, err := os.OpenFile(vnt2LogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("failed to open vnt2 log file: %w", err)
	}
	defer logFile.Close()
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start vnt2 failed: %w", err)
	}

	config.Vnt2AutoStart = true
	config.Vnt2Config = Vnt2Config{
		NetworkCode: networkCode,
		DeviceId:    deviceId,
		Name:        name,
		ServerAddr:  serverAddr,
		ConfigMode:  configMode,
		ConfigFile:  configFile,
		SubLink:     subLink,
		Password:    password,
		CtrlPort:    &ctrlPort,
	}
	if err := SaveConfig(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}

	return nil
}

func rpcStopVnt2() error {
	if vnt2Running() {
		if err := exec.Command("pkill", "-x", "vnt2_cli").Run(); err != nil {
			return fmt.Errorf("failed to stop vnt2: %w", err)
		}
	}

	config.Vnt2AutoStart = false
	if err := SaveConfig(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

func rpcGetVnt2Status() (Vnt2Status, error) {
	return Vnt2Status{Running: vnt2Running()}, nil
}

type WireguardStatus struct {
	Running bool `json:"running"`
}

var (
	wireguardLogPath  = "/tmp/wireguard.log"
	wireguardConfPath = "/etc/wireguard/wg0.conf"
)

func wireguardRunning() bool {
	_, err := os.Stat(wireguardInterfacePath)
	return err == nil
}

func rpcGetWireguardLog() (string, error) {
	f, err := os.Open(wireguardLogPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("wireguard log file not exist")
		}
		return "", err
	}
	defer f.Close()

	const want = 30
	lines := make([]string, 0, want+10)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > want {
			lines = lines[1:]
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}

	var buf []byte
	for _, l := range lines {
		buf = append(buf, l...)
		buf = append(buf, '\n')
	}
	return string(buf), nil
}

func rpcGetWireguardConfig() (WireguardConfig, error) {
	return config.WireguardConfig, nil
}

func rpcStartWireguard(configFile string) error {
	if wireguardRunning() {
		_ = exec.Command("wg-quick", "down", wireguardConfPath).Run()
	}

	if configFile == "" {
		return fmt.Errorf("wireguard config file is required")
	}

	_ = os.MkdirAll(filepath.Dir(wireguardConfPath), 0700)
	if err := os.WriteFile(wireguardConfPath, []byte(configFile), 0600); err != nil {
		return fmt.Errorf("failed to write wireguard config file: %w", err)
	}

	cmd := exec.Command("wg-quick", "up", wireguardConfPath)
	logFile, err := os.OpenFile(wireguardLogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("failed to open wireguard log file: %w", err)
	}
	defer logFile.Close()
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("start wireguard failed: %w", err)
	}

	config.WireguardAutoStart = true
	config.WireguardConfig.ConfigFile = configFile
	if err := SaveConfig(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}

	return nil
}

func rpcStopWireguard() error {
	if wireguardRunning() {
		cmd := exec.Command("wg-quick", "down", wireguardConfPath)
		logFile, err := os.OpenFile(wireguardLogPath, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0644)
		if err == nil {
			defer logFile.Close()
			cmd.Stdout = logFile
			cmd.Stderr = logFile
		}

		if err := cmd.Run(); err != nil {
			return fmt.Errorf("failed to stop wireguard: %w", err)
		}
	}

	config.WireguardAutoStart = false
	if err := SaveConfig(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

func rpcGetWireguardStatus() (WireguardStatus, error) {
	return WireguardStatus{Running: wireguardRunning()}, nil
}

func rpcGetWireguardInfo() (string, error) {
	cmd := exec.Command("wg", "show")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("failed to get wireguard info: %w", err)
	}
	return string(output), nil
}

func initVPN() {
	waitVpnCtrlClientConnected()
	go func() {
		for {
			if !networkState.IsOnline() {
				vpnLogger.Warn().Msg("waiting for network to be online, will retry in 3 seconds")
				time.Sleep(3 * time.Second)
				continue
			} else {
				break
			}
		}

		if config.TailScaleAutoStart {
			startVpnAutoStartTask("tailscale", func() error {
				_, err := rpcLoginTailScale(config.TailScaleXEdge)
				return err
			})
		}

		if config.ZeroTierAutoStart && config.ZeroTierNetworkID != "" {
			if _, err := rpcLoginZeroTier(config.ZeroTierNetworkID); err != nil {
				vpnLogger.Error().Err(err).Msg("Failed to auto start ZeroTier")
			}
		}

		if config.FrpcAutoStart && config.FrpcToml != "" {
			if err := rpcStartFrpc(config.FrpcToml); err != nil {
				vpnLogger.Error().Err(err).Msg("Failed to auto start frpc")
			}
		}

		if config.NpcAutoStart && config.NpcArgs != "" {
			if err := rpcStartNpc(config.NpcArgs); err != nil {
				vpnLogger.Error().Err(err).Msg("Failed to auto start npc")
			}
		}

		if config.EasytierAutoStart && config.EasytierConfig.Name != "" && config.EasytierConfig.Secret != "" && config.EasytierConfig.Node != "" {
			if err := rpcStartEasyTier(config.EasytierConfig.ConfigMode, config.EasytierConfig.Name, config.EasytierConfig.Secret, config.EasytierConfig.Node, config.EasytierConfig.ConfigFile); err != nil {
				vpnLogger.Error().Err(err).Msg("Failed to auto start easytier")
			}
		}

		if config.VntAutoStart {
			if config.VntConfig.ConfigMode == "file" && config.VntConfig.ConfigFile != "" {
				if err := rpcStartVnt("file", "", "", "", "", config.VntConfig.ConfigFile, config.VntConfig.Model, config.VntConfig.Password); err != nil {
					vpnLogger.Error().Err(err).Msg("Failed to auto start vnt (file mode)")
				}
			} else if config.VntConfig.Token != "" {
				if err := rpcStartVnt("params", config.VntConfig.Token, config.VntConfig.DeviceId, config.VntConfig.Name, config.VntConfig.ServerAddr, "", config.VntConfig.Model, config.VntConfig.Password); err != nil {
					vpnLogger.Error().Err(err).Msg("Failed to auto start vnt (params mode)")
				}
			}
		}

		if config.Vnt2AutoStart {
			vnt2 := config.Vnt2Config
			shouldStart := false
			switch vnt2.ConfigMode {
			case "file":
				shouldStart = vnt2.ConfigFile != ""
			case "sub":
				shouldStart = vnt2.SubLink != ""
			default:
				shouldStart = vnt2.NetworkCode != ""
			}
			if shouldStart {
				if err := rpcStartVnt2(vnt2.ConfigMode, vnt2.NetworkCode, vnt2.DeviceId, vnt2.Name, vnt2.ServerAddr, vnt2.ConfigFile, vnt2.Password, vnt2.SubLink, vnt2.effectiveCtrlPort()); err != nil {
					vpnLogger.Error().Err(err).Msg("Failed to auto start vnt2")
				}
			}
		}

		if config.CloudflaredAutoStart && config.CloudflaredToken != "" {
			if err := rpcStartCloudflared(config.CloudflaredToken); err != nil {
				vpnLogger.Error().Err(err).Msg("Failed to auto start cloudflared")
			}
		}

		if config.WireguardAutoStart && config.WireguardConfig.ConfigFile != "" {
			if err := rpcStartWireguard(config.WireguardConfig.ConfigFile); err != nil {
				vpnLogger.Error().Err(err).Msg("Failed to auto start wireguard")
			}
		}

		if config.NetbirdAutoStart && config.NetbirdManagementURL != "" {
			if err := rpcStartNetbird(); err != nil {
				vpnLogger.Error().Err(err).Msg("Failed to auto start netbird")
			}
			if _, err := rpcNetbirdUp(config.NetbirdManagementURL); err != nil {
				vpnLogger.Error().Err(err).Msg("Failed to auto connect netbird")
			}
		}
	}()

	go func() {
		for {
			var status syscall.WaitStatus
			var rusage syscall.Rusage
			pid, err := syscall.Wait4(-1, &status, syscall.WNOHANG, &rusage)
			if pid <= 0 || err != nil {
				time.Sleep(5 * time.Second)
			}
		}
	}()
}

// Netbird support
type NetbirdStatus struct {
	Running       bool   `json:"running"`
	Connected     bool   `json:"connected"`
	State         string `json:"state"` // down, starting, needs_auth, connected_no_port, connected, unknown
	IP            string `json:"ip"`
	FQDN          string `json:"fqdn"`
	SSOLoginURL   string `json:"ssoLoginUrl"`
	Version       string `json:"version"`
	ManagementURL string `json:"managementUrl"`
	UnknownReason string `json:"unknownReason"`
	StatusOutput  string `json:"statusOutput"`
}

var (
	netbirdLogPath    = "/tmp/netbird.log"
	netbirdUpLogPath  = "/tmp/netbird-up.log"
	netbirdCmdLock    sync.Mutex
	netbirdUpCancel   context.CancelFunc
	netbirdSSOURLExpr = regexp.MustCompile(`https://\S+user_code=\S+`)
)

func netbirdRunning() bool {
	return commRunning("netbird")
}

func extractNetbirdSSOLoginURL(line string) string {
	match := netbirdSSOURLExpr.FindString(line)
	if match == "" {
		return ""
	}
	return strings.Trim(match, "`'\"")
}

func sanitizeNetbirdManagementURL(url string) string {
	url = strings.TrimSpace(url)
	url = strings.Trim(url, "`'\"")
	return strings.TrimSpace(url)
}

func getNetbirdSSOLoginURL() (string, error) {
	f, err := os.Open(netbirdUpLogPath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	var ssoLoginURL string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if url := extractNetbirdSSOLoginURL(sc.Text()); url != "" {
			ssoLoginURL = url
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return ssoLoginURL, nil
}

func clearNetbirdUpState() {
	if netbirdUpCancel != nil {
		netbirdUpCancel()
		netbirdUpCancel = nil
	}
	_ = os.Remove(netbirdUpLogPath)
}

// parseNetbirdStatus parses the output of netbird status and returns the state.
func parseNetbirdStatus(output string) (string, bool, string, string, string) {
	// state: down, disconnected, needs_auth, connected_no_port, connected, unknown
	// connected, ip, fqdn, unknown reason

	lines := strings.Split(output, "\n")

	// Check for daemon starting / unavailable state.
	for _, line := range lines {
		if strings.Contains(line, "/var/run/netbird.sock") ||
			strings.Contains(line, "failed to connect to daemon") ||
			strings.Contains(line, "context deadline exceeded") {
			return "starting", false, "", "", ""
		}
	}

	// Check for down state (NeedsLogin or LoginFailed)
	for _, line := range lines {
		if strings.Contains(line, "Daemon status: NeedsLogin") || strings.Contains(line, "Daemon status: LoginFailed") {
			return "down", false, "", "", ""
		}
	}

	// Check for disconnected state (PermissionDenied)
	for _, line := range lines {
		if strings.Contains(line, "PermissionDenied") || strings.Contains(line, "no peer auth method provided") {
			return "disconnected", false, "", "", ""
		}
	}

	// Parse Management and Signal status
	managementConnected := false
	signalConnected := false
	var ip, fqdn string
	wireguardPort := "N/A"

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Management:") {
			if strings.Contains(line, "Connected") {
				managementConnected = true
			}
		} else if strings.HasPrefix(line, "Signal:") {
			if strings.Contains(line, "Connected") {
				signalConnected = true
			}
		} else if strings.HasPrefix(line, "NetBird IP:") {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) == 2 {
				ip = strings.TrimSpace(parts[1])
			}
		} else if strings.HasPrefix(line, "FQDN:") {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) == 2 {
				fqdn = strings.TrimSpace(parts[1])
			}
		} else if strings.HasPrefix(line, "Wireguard port:") {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) == 2 {
				wireguardPort = strings.TrimSpace(parts[1])
			}
		}
	}

	// Determine state
	if managementConnected && signalConnected {
		if wireguardPort != "N/A" && wireguardPort != "" {
			return "connected", true, ip, fqdn, ""
		}
		return "connected_no_port", true, ip, fqdn, ""
	}

	// Check for disconnected state (Management and Signal both Disconnected)
	managementDisconnected := false
	signalDisconnected := false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Management:") && strings.Contains(line, "Disconnected") {
			managementDisconnected = true
		} else if strings.HasPrefix(line, "Signal:") && strings.Contains(line, "Disconnected") {
			signalDisconnected = true
		}
	}
	if managementDisconnected && signalDisconnected {
		return "disconnected", false, "", "", ""
	}

	// Treat partial Management/Signal transitions as starting.
	if managementConnected || signalConnected || managementDisconnected || signalDisconnected {
		return "starting", false, "", "", ""
	}

	nonEmptyLines := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			nonEmptyLines = append(nonEmptyLines, line)
		}
	}

	unknownReason := fmt.Sprintf(
		"Unknown parse result: management_connected=%t, signal_connected=%t, management_disconnected=%t, signal_disconnected=%t, wireguard_port=%q, non_empty_lines=%d",
		managementConnected,
		signalConnected,
		managementDisconnected,
		signalDisconnected,
		wireguardPort,
		len(nonEmptyLines),
	)
	return "unknown", false, "", "", unknownReason
}

func rpcInstallNetbird() error {
	cmd := exec.Command("netbird", "service", "install")
	output, err := cmd.CombinedOutput()
	if err != nil {
		if strings.Contains(string(output), "Init already exists") {
			vpnLogger.Info().Msg("Netbird service already installed")
			return nil
		}
		return fmt.Errorf("failed to install netbird service: %w", err)
	}
	vpnLogger.Info().Msg("Netbird service installed")
	return nil
}

func rpcStartNetbird() error {
	rpcInstallNetbird()

	cmd := exec.Command("netbird", "service", "start")
	output, err := cmd.CombinedOutput()
	if err != nil {
		// Some environments return a non-zero exit even though the daemon is already running.
		if netbirdRunning() {
			vpnLogger.Warn().Err(err).Str("output", string(output)).Msg("Netbird start returned non-zero exit but daemon is running")
		} else {
			return fmt.Errorf("failed to start netbird service: %w, output: %s", err, string(output))
		}
	}
	if !netbirdRunning() {
		return fmt.Errorf("failed to start netbird service: %w, output: %s", err, string(output))
	}
	vpnLogger.Info().Msg("Netbird service started")
	config.NetbirdAutoStart = true
	if err := SaveConfig(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

func rpcStopNetbird() error {
	netbirdCmdLock.Lock()
	defer netbirdCmdLock.Unlock()

	clearNetbirdUpState()

	cmd := exec.Command("netbird", "service", "stop")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to stop netbird service: %w, output: %s", err, string(output))
	}
	vpnLogger.Info().Msg("Netbird service stopped")
	config.NetbirdAutoStart = false
	if err := SaveConfig(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	return nil
}

func rpcGetNetbirdStatus() (NetbirdStatus, error) {
	netbirdCmdLock.Lock()
	defer netbirdCmdLock.Unlock()

	status := NetbirdStatus{
		Running:       netbirdRunning(),
		ManagementURL: sanitizeNetbirdManagementURL(config.NetbirdManagementURL),
	}

	if !status.Running {
		status.State = "down"
		return status, nil
	}

	cmd := exec.Command("netbird", "status")
	output, err := cmd.CombinedOutput()
	outputStr := string(output)

	// Parse output even on error (netbird returns non-zero for NeedsLogin/PermissionDenied)
	status.Running = true
	state, connected, ip, fqdn, unknownReason := parseNetbirdStatus(outputStr)
	status.State = state
	status.Connected = connected
	status.IP = ip
	status.FQDN = fqdn
	status.UnknownReason = unknownReason
	status.StatusOutput = strings.TrimSpace(outputStr)

	if err != nil && state == "unknown" {
		status.State = "unknown"
		if status.UnknownReason == "" {
			status.UnknownReason = "netbird status returned an error and did not match any known parser branch"
		}
	}

	if !status.Connected {
		ssoLoginURL, ssoErr := getNetbirdSSOLoginURL()
		if ssoErr == nil && ssoLoginURL != "" {
			status.State = "needs_auth"
			status.SSOLoginURL = ssoLoginURL
		}
	}

	return status, nil
}
func rpcGetNetbirdLog() (string, error) {
	f, err := os.Open(netbirdLogPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("netbird log file not exist")
		}
		return "", err
	}
	defer f.Close()

	const want = 30
	lines := make([]string, 0, want+10)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > want {
			lines = lines[1:]
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}

	var buf []byte
	for _, l := range lines {
		buf = append(buf, l...)
		buf = append(buf, '\n')
	}
	return string(buf), nil
}

func rpcNetbirdUp(managementURL string) (NetbirdStatus, error) {
	netbirdCmdLock.Lock()
	defer netbirdCmdLock.Unlock()

	status := NetbirdStatus{
		Running: true,
	}

	managementURL = sanitizeNetbirdManagementURL(managementURL)
	if managementURL == "" {
		return status, fmt.Errorf("management URL is empty")
	}

	clearNetbirdUpState()

	// Redirect output to log file
	logFile, err := os.OpenFile(netbirdUpLogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return status, fmt.Errorf("failed to open log file: %w", err)
	}
	// Don't close logFile here - let the goroutine close it when process exits

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Minute)
	netbirdUpCancel = cancel

	// Start netbird up in background (non-blocking)
	cmd := exec.CommandContext(ctx, "netbird", "up", "--management-url", managementURL)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		logFile.Close()
		cancel()
		return status, fmt.Errorf("failed to start netbird up: %w", err)
	}

	// Clean up when process exits
	go func() {
		_ = cmd.Wait()
		logFile.Close()
		cancel()
	}()

	vpnLogger.Info().Str("management_url", managementURL).Msg("Netbird up started in background")
	config.NetbirdManagementURL = managementURL
	if err := SaveConfig(); err != nil {
		return status, fmt.Errorf("failed to save config: %w", err)
	}

	return status, nil
}
func rpcGetNetbirdUpLog() (NetbirdStatus, error) {
	status := NetbirdStatus{
		Running:       netbirdRunning(),
		ManagementURL: sanitizeNetbirdManagementURL(config.NetbirdManagementURL),
	}

	ssoLoginURL, err := getNetbirdSSOLoginURL()
	if err != nil && !os.IsNotExist(err) {
		return status, err
	}
	if ssoLoginURL != "" {
		status.SSOLoginURL = ssoLoginURL
		status.State = "needs_auth"
	}

	// Check if netbird is connected
	if status.Running {
		netbirdStatus, _ := rpcGetNetbirdStatus()
		status.Running = netbirdStatus.Running
		status.State = netbirdStatus.State
		status.Connected = netbirdStatus.Connected
		status.IP = netbirdStatus.IP
		status.FQDN = netbirdStatus.FQDN
		if status.SSOLoginURL == "" {
			status.SSOLoginURL = netbirdStatus.SSOLoginURL
		}
		if status.SSOLoginURL != "" && !status.Connected {
			status.State = "needs_auth"
		}

		// Enable autostart when connected
		if netbirdStatus.Connected && !config.NetbirdAutoStart {
			config.NetbirdAutoStart = true
			if err := SaveConfig(); err != nil {
				vpnLogger.Error().Err(err).Msg("Failed to save config after netbird connected")
			}
		}
	}

	return status, nil
}
func rpcNetbirdDown() error {
	netbirdCmdLock.Lock()
	defer netbirdCmdLock.Unlock()

	clearNetbirdUpState()

	cmd := exec.Command("netbird", "down")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to disconnect netbird: %w, output: %s", err, string(output))
	}
	vpnLogger.Info().Msg("Netbird disconnected")
	return nil
}

func rpcGetNetbirdStatusText() (string, error) {
	cmd := exec.Command("netbird", "status", "-d")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return string(output), fmt.Errorf("failed to get netbird status: %w", err)
	}
	return string(output), nil
}

// Tunnel process detection
//
// Reading /proc/<pid>/comm costs about a millisecond, while fork+exec (pgrep, ip)
// costs tens of milliseconds on this SoC and preempts the VENC capture thread,
// which shows up as visible frame pacing jitter in the video stream.

// wireguardInterfacePath answers "is wg0 up" without shelling out to `ip link`.
var wireguardInterfacePath = "/sys/class/net/wg0"

// procEntry is one live process as seen in a single procfs pass.
type procEntry struct {
	pid  string
	comm string
}

// procSnapshot is the result of one /proc enumeration.
type procSnapshot struct {
	entries []procEntry
}

// scanProc enumerates every live process exactly once.
func scanProc() procSnapshot {
	dirEntries, err := os.ReadDir("/proc")
	if err != nil {
		return procSnapshot{}
	}
	snapshot := procSnapshot{entries: make([]procEntry, 0, len(dirEntries))}
	for _, dirEntry := range dirEntries {
		pid := dirEntry.Name()
		if _, err := strconv.Atoi(pid); err != nil {
			continue // skip non-numeric entries such as "self", "net", "sys"
		}
		data, err := os.ReadFile(filepath.Join("/proc", pid, "comm"))
		if err != nil {
			continue // the process exited between ReadDir and ReadFile
		}
		snapshot.entries = append(snapshot.entries, procEntry{
			pid:  pid,
			comm: strings.TrimSpace(string(data)),
		})
	}
	return snapshot
}

// hasComm reports whether a live process uses the given kernel task name, which
// is what `pgrep -x` matches against.
func (s procSnapshot) hasComm(comm string) bool {
	for _, entry := range s.entries {
		if entry.comm == comm {
			return true
		}
	}
	return false
}

// hasCmdline is the fork-free equivalent of `pgrep -f`: it reports whether the
// command line of a process whose task name starts with commPrefix contains all
// tokens in order. An empty commPrefix matches every process.
func (s procSnapshot) hasCmdline(commPrefix string, tokens ...string) bool {
	for _, entry := range s.entries {
		if commPrefix != "" && !strings.HasPrefix(entry.comm, commPrefix) {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", entry.pid, "cmdline"))
		if err != nil || len(data) == 0 {
			continue // kernel threads and processes without an argv
		}
		if containsInOrder(strings.ReplaceAll(string(data), "\x00", " "), tokens) {
			return true
		}
	}
	return false
}

// containsInOrder reports whether every token appears in haystack, in the given
// order and without overlapping.
func containsInOrder(haystack string, tokens []string) bool {
	offset := 0
	for _, token := range tokens {
		index := strings.Index(haystack[offset:], token)
		if index < 0 {
			return false
		}
		offset += index + len(token)
	}
	return true
}

// commRunning reports whether a process with the given task name is alive.
// Prefer this over `pgrep -x`: it never forks.
func commRunning(comm string) bool {
	return scanProc().hasComm(comm)
}

// tunnelStates holds the running flag of every remote tunnel that reports
// nothing more than "up or down".
type tunnelStates struct {
	wireguard   bool
	easytier    bool
	vnt         bool
	vnt2        bool
	frpc        bool
	npc         bool
	cloudflared bool
	netbird     bool
}

// detectTunnelStates derives every flag-only tunnel status from a single procfs
// pass, so a full refresh costs roughly one millisecond instead of eight forks.
func detectTunnelStates() tunnelStates {
	snapshot := scanProc()
	_, wireguardErr := os.Stat(wireguardInterfacePath)
	return tunnelStates{
		wireguard:   wireguardErr == nil,
		easytier:    snapshot.hasComm("easytier-core"),
		vnt:         snapshot.hasComm("vnt-cli"),
		vnt2:        snapshot.hasComm("vnt2_cli"),
		frpc:        snapshot.hasComm("frpc"),
		npc:         snapshot.hasComm("npc"),
		cloudflared: snapshot.hasCmdline("cloudflared", "cloudflared", "tunnel", "run"),
		netbird:     snapshot.hasComm("netbird"),
	}
}

// TunnelStates is the aggregate status of every flag-only remote tunnel.
type TunnelStates struct {
	Wireguard   bool `json:"wireguard"`
	Easytier    bool `json:"easytier"`
	Vnt         bool `json:"vnt"`
	Vnt2        bool `json:"vnt2"`
	Frpc        bool `json:"frpc"`
	Npc         bool `json:"npc"`
	Cloudflared bool `json:"cloudflared"`
	Netbird     bool `json:"netbird"`
}

// rpcGetTunnelStates answers every tunnel status in one round trip.
func rpcGetTunnelStates() (TunnelStates, error) {
	states := detectTunnelStates()
	return TunnelStates{
		Wireguard:   states.wireguard,
		Easytier:    states.easytier,
		Vnt:         states.vnt,
		Vnt2:        states.vnt2,
		Frpc:        states.frpc,
		Npc:         states.npc,
		Cloudflared: states.cloudflared,
		Netbird:     states.netbird,
	}, nil
}
