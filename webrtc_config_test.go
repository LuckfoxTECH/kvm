package kvm

import (
	"os"
	"path/filepath"
	"testing"

	"kvm/internal/webrtcudp"

	"github.com/stretchr/testify/require"
)

func TestWebRTCUDPConfigFileRoundTrip(t *testing.T) {
	for _, tt := range []struct {
		name, fields string
		want         webrtcudp.Ports
		mode         webrtcudp.Mode
	}{
		{"old config", "", webrtcudp.Ports{}, webrtcudp.Dynamic},
		{"explicit zero", `,"webrtc_udp_port_min":0,"webrtc_udp_port_max":0`, webrtcudp.Ports{}, webrtcudp.Dynamic},
		{"single", `,"webrtc_udp_port_min":50000,"webrtc_udp_port_max":50000`, webrtcudp.Ports{Min: 50000, Max: 50000}, webrtcudp.Single},
		{"range", `,"webrtc_udp_port_min":50000,"webrtc_udp_port_max":50010`, webrtcudp.Ports{Min: 50000, Max: 50010}, webrtcudp.Range},
		{"bounds", `,"webrtc_udp_port_min":1,"webrtc_udp_port_max":65535`, webrtcudp.Ports{Min: 1, Max: 65535}, webrtcudp.Range},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "kvm_config.json")
			raw := `{"localAuthMode":"password","stun":"stun:example.test:3478","display_max_brightness":100` + tt.fields + "}"
			require.NoError(t, os.WriteFile(path, []byte(raw), 0600))
			var cfg Config
			loaded, migrated, err := loadConfigFile(path, &cfg)
			require.NoError(t, err)
			require.True(t, loaded)
			require.True(t, migrated)
			require.Equal(t, tt.want, cfg.webRTCUDPPorts())
			require.Equal(t, tt.mode, cfg.webRTCUDPPorts().Mode())
			require.Equal(t, "password", cfg.LocalAuthMode)
			require.Equal(t, "stun:example.test:3478", cfg.STUN)
			require.Positive(t, cfg.DisplayBrightnessPercent)

			migratedRaw, err := os.ReadFile(path)
			require.NoError(t, err)
			require.NotContains(t, string(migratedRaw), "display_max_brightness")
			for _, data := range []string{string(migratedRaw), saveAndReadConfig(t, path, &cfg)} {
				reloadedPath := filepath.Join(t.TempDir(), "kvm_config.json")
				require.NoError(t, os.WriteFile(reloadedPath, []byte(data), 0600))
				var reloaded Config
				loaded, _, err := loadConfigFile(reloadedPath, &reloaded)
				require.NoError(t, err)
				require.True(t, loaded)
				require.Equal(t, tt.want, reloaded.webRTCUDPPorts())
				require.Equal(t, cfg.LocalAuthMode, reloaded.LocalAuthMode)
				require.Equal(t, cfg.STUN, reloaded.STUN)
			}
		})
	}
}

func TestWebRTCUDPMissingConfigFile(t *testing.T) {
	cfg := *defaultConfig
	loaded, migrated, err := loadConfigFile(filepath.Join(t.TempDir(), "kvm_config.json"), &cfg)
	require.NoError(t, err)
	require.False(t, loaded)
	require.False(t, migrated)
	require.Equal(t, webrtcudp.Dynamic, cfg.webRTCUDPPorts().Mode())
	require.Equal(t, DefaultSTUN, cfg.STUN)
}

func TestWebRTCUDPConfigRejectsInvalidPorts(t *testing.T) {
	for _, tt := range []struct{ name, fields, want string }{
		{"min only", `"webrtc_udp_port_min":50000`, "set both"},
		{"max only", `"webrtc_udp_port_max":50000`, "set both"},
		{"one zero", `"webrtc_udp_port_min":50000,"webrtc_udp_port_max":0`, "set both"},
		{"reversed", `"webrtc_udp_port_min":50010,"webrtc_udp_port_max":50000`, "min 50010 > max 50000"},
		{"negative", `"webrtc_udp_port_min":-1,"webrtc_udp_port_max":50000`, "integers from 0 to 65535"},
		{"overflow", `"webrtc_udp_port_min":50000,"webrtc_udp_port_max":65536`, "integers from 0 to 65535"},
		{"string", `"webrtc_udp_port_min":"do-not-log-this"`, "integers from 0 to 65535"},
		{"fraction", `"webrtc_udp_port_min":50000.5`, "integers from 0 to 65535"},
		{"null", `"webrtc_udp_port_min":null,"webrtc_udp_port_max":0`, "integers from 0 to 65535"},
		{"boolean", `"webrtc_udp_port_max":true`, "integers from 0 to 65535"},
		{"array", `"webrtc_udp_port_min":[50000]`, "integers from 0 to 65535"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw := `{"display_max_brightness":100,` + tt.fields + "}"
			path := filepath.Join(t.TempDir(), "kvm_config.json")
			require.NoError(t, os.WriteFile(path, []byte(raw), 0600))
			var cfg Config
			loaded, migrated, err := loadConfigFile(path, &cfg)
			require.ErrorContains(t, err, tt.want)
			require.NotContains(t, err.Error(), "do-not-log-this")
			require.False(t, loaded)
			require.False(t, migrated)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, raw, string(data))
			require.NoFileExists(t, path+".corrupt")

			// The developer-only editor validates before replacing or saving
			// config. Exercise the parser without enabling developer mode.
			previous := config
			decoded, err := decodeRawConfig(raw)
			require.Nil(t, decoded)
			require.ErrorContains(t, err, tt.want)
			require.NotContains(t, err.Error(), "do-not-log-this")
			require.True(t, previous == config)
		})
	}
}

func TestWebRTCUDPRestrictedConfigWithInvalidLegacyField(t *testing.T) {
	const raw = `{"webrtc_udp_port_min":50000,"webrtc_udp_port_max":50000,"hdmi_edid_string":false}`
	path := filepath.Join(t.TempDir(), "kvm_config.json")
	require.NoError(t, os.WriteFile(path, []byte(raw), 0600))
	var cfg Config
	loaded, migrated, err := loadConfigFile(path, &cfg)
	require.ErrorContains(t, err, "invalid configuration with restricted WebRTC UDP ports")
	require.False(t, loaded)
	require.False(t, migrated)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, raw, string(data))
}

func TestNullConfigObjectIsNotLoaded(t *testing.T) {
	const raw = `null`
	path := filepath.Join(t.TempDir(), "kvm_config.json")
	require.NoError(t, os.WriteFile(path, []byte(raw), 0600))
	var cfg Config
	loaded, migrated, err := loadConfigFile(path, &cfg)
	require.ErrorContains(t, err, "expected a config JSON object")
	require.False(t, loaded)
	require.False(t, migrated)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, raw, string(data))
	decoded, err := decodeRawConfig(raw)
	require.Nil(t, decoded)
	require.ErrorContains(t, err, "expected a config JSON object")
}

func saveAndReadConfig(t *testing.T, path string, cfg *Config) string {
	t.Helper()
	require.NoError(t, saveConfigFile(path, cfg))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(raw)
}
