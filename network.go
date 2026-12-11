package kvm

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"kvm/internal/network"

	"github.com/guregu/null/v6"
)

const (
	NetIfName = "eth0"
)

var (
	networkState *network.NetworkInterfaceState
)

func setProxyEnvVar(key, value string) {
	value = strings.TrimSpace(value)
	upperKey := strings.ToUpper(key)
	if value == "" {
		_ = os.Unsetenv(key)
		_ = os.Unsetenv(upperKey)
		return
	}
	_ = os.Setenv(key, value)
	_ = os.Setenv(upperKey, value)
}

func applyProxyEnvironment(networkConfig *network.NetworkConfig) {
	if networkConfig == nil {
		return
	}
	setProxyEnvVar("http_proxy", networkConfig.HTTPProxy.String)
	setProxyEnvVar("https_proxy", networkConfig.HTTPSProxy.String)
	setProxyEnvVar("all_proxy", networkConfig.ALLProxy.String)
}

func networkStateChanged() {
	// do not block the main thread
	go waitCtrlAndRequestDisplayUpdate(true)

	// always restart mDNS when the network state changes
	if mDNS != nil {
		_ = mDNS.SetListenOptions(config.NetworkConfig.GetMDNSMode())
		_ = mDNS.SetLocalNames([]string{
			networkState.GetHostname(),
			networkState.GetFQDN(),
		}, true)
	}
}

func initNetwork() error {
	ensureConfigLoaded()
	applyProxyEnvironment(config.NetworkConfig)

	state, err := network.NewNetworkInterfaceState(&network.NetworkInterfaceOptions{
		DefaultHostname: hwBox.DefaultHostname(),
		InterfaceName:   NetIfName,
		NetworkConfig:   config.NetworkConfig,
		Logger:          networkLogger,
		OnStateChange: func(state *network.NetworkInterfaceState) {
			networkStateChanged()
		},
		OnInitialCheck: func(state *network.NetworkInterfaceState) {
			networkStateChanged()
		},
		OnDhcpLeaseChange: func(lease *network.DHCPLease) {
			networkStateChanged()

			current := currentSession.Load()
			if current == nil {
				return
			}

			writeJSONRPCEvent("networkState", networkState.RpcGetNetworkState(), current)
		},
		OnConfigChange: func(networkConfig *network.NetworkConfig) {
			config.NetworkConfig = networkConfig
			config.AppliedNetworkConfig = networkConfig
			networkStateChanged()
		},
	})

	if state == nil {
		if err == nil {
			return fmt.Errorf("failed to create NetworkInterfaceState")
		}
		return err
	}

	if err := state.Run(); err != nil {
		return err
	}

	networkState = state

	if config != nil && config.NetworkConfig != nil {
		if config.NetworkConfig.PendingReboot.Valid && config.NetworkConfig.PendingReboot.Bool {
			if config.AppliedNetworkConfig != nil && network.IsSame(config.AppliedNetworkConfig, *config.NetworkConfig) {
				config.NetworkConfig.PendingReboot = null.BoolFrom(false)
				_ = SaveConfig()
			}
		}
	}

	if config != nil && config.NetworkConfig != nil {
		if config.NetworkConfig.PendingReboot.Valid && config.NetworkConfig.PendingReboot.Bool {
			config.NetworkConfig.PendingReboot = null.BoolFrom(false)
			_ = SaveConfig()
		}
	}

	return nil
}

func rpcGetNetworkState() network.RpcNetworkState {
	return networkState.RpcGetNetworkState()
}

func rpcGetNetworkSettings() network.RpcNetworkSettings {
	rpcSettings := networkState.RpcGetNetworkSettings()
	hostname := hwBox.Hostname()
	rpcSettings.Hostname = null.NewString(hostname, hostname != "")
	return rpcSettings
}

func rpcSetNetworkSettings(settings network.RpcNetworkSettings) (*network.RpcNetworkSettings, error) {
	current := networkState.RpcGetNetworkSettings()
	changedCore := !network.IsSame(current.NetworkConfig, settings.NetworkConfig)
	if changedCore {
		settings.NetworkConfig.PendingReboot = null.BoolFrom(true)
	}

	s := networkState.RpcSetNetworkSettings(settings)
	if s != nil {
		return nil, s
	}
	applied := networkState.RpcGetNetworkSettings()
	config.NetworkConfig = &applied.NetworkConfig
	// If we just reverted to the same core config as applied, clear pending_reboot
	if config.AppliedNetworkConfig != nil {
		// create copies ignoring PendingReboot
		a := *config.AppliedNetworkConfig
		b := applied.NetworkConfig
		a.PendingReboot = null.Bool{}
		b.PendingReboot = null.Bool{}
		if network.IsSame(a, b) {
			config.NetworkConfig.PendingReboot = null.BoolFrom(false)
		}
	}
	if err := SaveConfig(); err != nil {
		return nil, err
	}
	applyProxyEnvironment(config.NetworkConfig)

	// refresh time sync server lists so custom servers take effect immediately
	if timeSync != nil {
		timeSync.SetNetworkConfig(config.NetworkConfig)
	}

	return &network.RpcNetworkSettings{NetworkConfig: *config.NetworkConfig}, nil
}

func rpcGetTimeSyncServers() map[string]interface{} {
	return map[string]interface{}{
		"ntp":  network.DefaultNTPServers(),
		"http": network.DefaultHTTPUrls(),
	}
}

func rpcRenewDHCPLease() error {
	return networkState.RpcRenewDHCPLease()
}

// rpcRestartDHCPClient drops the current lease and runs a fresh DHCP discover.
func rpcRestartDHCPClient() error {
	return networkState.RpcRestartDHCPClient()
}

func rpcRequestDHCPAddress(ip string) error {
	return networkState.RpcRequestDHCPAddress(ip)
}

const ethernetMacAddressPath = "/userdata/ethaddr.txt"

func rpcSetEthernetMacAddress(macAddress string) (interface{}, error) {
	normalized, err := networkState.SetMACAddress(macAddress)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(ethernetMacAddressPath, []byte(normalized+"\n"), 0644); err != nil {
		return nil, fmt.Errorf("failed to write %s: %w", ethernetMacAddressPath, err)
	}
	return networkState.RpcGetNetworkState(), nil
}

// wol

// SendWOLMagicPacket sends a Wake-on-LAN magic packet to the specified MAC address
func rpcSendWOLMagicPacket(macAddress string) error {
	// Parse the MAC address
	mac, err := net.ParseMAC(macAddress)
	if err != nil {
		return ErrorfL(wolLogger, "invalid MAC address", err)
	}

	// Create the magic packet
	packet := createMagicPacket(mac)

	// Set up UDP connection
	conn, err := net.Dial("udp", "255.255.255.255:9")
	if err != nil {
		return ErrorfL(wolLogger, "failed to establish UDP connection", err)
	}
	defer conn.Close()

	// Send the packet
	_, err = conn.Write(packet)
	if err != nil {
		return ErrorfL(wolLogger, "failed to send WOL packet", err)
	}

	wolLogger.Info().Str("mac", macAddress).Msg("WOL packet sent")

	return nil
}

// createMagicPacket creates a Wake-on-LAN magic packet
func createMagicPacket(mac net.HardwareAddr) []byte {
	var buf bytes.Buffer

	// Write 6 bytes of 0xFF
	buf.Write(bytes.Repeat([]byte{0xFF}, 6))

	// Write the target MAC address 16 times
	for i := 0; i < 16; i++ {
		_ = binary.Write(&buf, binary.BigEndian, mac)
	}

	return buf.Bytes()
}

// mdns

var mDNS *network.MDNS

func initMdns() error {
	m, err := network.NewMDNS(&network.MDNSOptions{
		Logger: logger,
		LocalNames: []string{
			networkState.GetHostname(),
			networkState.GetFQDN(),
		},
		ListenOptions: &network.MDNSListenOptions{
			IPv4: true,
			IPv6: true,
		},
	})
	if err != nil {
		return err
	}

	// do not start the server yet, as we need to wait for the network state to be set
	mDNS = m

	return nil
}

// timesync

var (
	timeSync       *network.TimeSync
	builtTimestamp string
)

func isTimeSyncNeeded() bool {
	if builtTimestamp == "" {
		timesyncLogger.Warn().Msg("built timestamp is not set, time sync is needed")
		return true
	}

	ts, err := strconv.Atoi(builtTimestamp)
	if err != nil {
		timesyncLogger.Warn().Str("error", err.Error()).Msg("failed to parse built timestamp")
		return true
	}

	// builtTimestamp is UNIX timestamp in seconds
	builtTime := time.Unix(int64(ts), 0)
	now := time.Now()

	if now.Sub(builtTime) < 0 {
		timesyncLogger.Warn().
			Str("built_time", builtTime.Format(time.RFC3339)).
			Str("now", now.Format(time.RFC3339)).
			Msg("system time is behind the built time, time sync is needed")
		return true
	}

	return false
}

func initTimeSync() {
	timeSync = network.NewTimeSync(&network.TimeSyncOptions{
		Logger:        timesyncLogger,
		NetworkConfig: config.NetworkConfig,
		PreCheckFunc: func() (bool, error) {
			if !networkState.IsOnline() {
				return false, nil
			}
			return true, nil
		},
	})
}

func initTimeZone() {
	LoadConfig()
	_, err := CallDisplayCtrlAction("set_timezone", map[string]interface{}{"timezone": config.TimeZone})
	if err != nil {
		timesyncLogger.Error().Err(err).Msg("failed to set time zone")
	}
}
