package vpntool

import (
	"fmt"
	"strings"
)

const npcLegacyPath = "/usr/bin/npc/npc"
const vpnToolsRoot = "/userdata/vpn-tools"
const vntPinnedVersion = "v1.2.16"
const vnt2PinnedVersion = "v2.0.11"

type vpnToolSpec struct {
	Name          string
	Repo          string
	Binaries      []string
	VersionBinary string
	VersionFlags  [][]string
	// PinnedVersion limits the tool to a single release tag (empty = no limit).
	PinnedVersion string
	// AssetPrefix filters release assets by filename prefix (empty = no filter).
	// vnt2 releases share the repo with Android/desktop artifacts, so this keeps
	// vnt-jni-*.so and VNT.Desktop_*.exe out of the install asset list.
	AssetPrefix string
	// AssetMustContain filters release assets down to the ones usable by this tool,
	// e.g. nps ships client and server packages side by side.
	AssetMustContain []string
	// VendorPaths lists fixed locations the device image may ship the binary at.
	// They are checked after the managed install and before PATH, because a tool
	// that needs files beside its binary (npc reads ./conf) lives in its own
	// directory instead of on PATH.
	VendorPaths []string
}

var vpnToolSpecs = map[string]vpnToolSpec{
	"frpc": {
		Name:          "frpc",
		Repo:          "fatedier/frp",
		Binaries:      []string{"frpc"},
		VersionBinary: "frpc",
		VersionFlags:  [][]string{{"-v"}, {"--version"}, {"version"}},
	},
	"npc": {
		Name:          "npc",
		Repo:          "ehang-io/nps",
		Binaries:      []string{"npc"},
		VersionBinary: "npc",
		VersionFlags:  [][]string{{"-version"}, {"--version"}, {"-v"}},
		// nps releases contain both `*_client.tar.gz` (npc) and `*_server.tar.gz` (nps).
		AssetMustContain: []string{"_client"},
		// npc loads ./conf relative to its own directory, so the image ships it as
		// /usr/bin/npc/npc rather than on PATH.
		VendorPaths: []string{npcLegacyPath},
	},
	"easytier": {
		Name:          "easytier",
		Repo:          "EasyTier/EasyTier",
		Binaries:      []string{"easytier-core", "easytier-cli"},
		VersionBinary: "easytier-cli",
		VersionFlags:  [][]string{{"--version"}, {"-V"}, {"version"}},
	},
	"vnt": {
		Name:          "vnt",
		Repo:          "vnt-dev/vnt",
		Binaries:      []string{"vnt-cli"},
		VersionBinary: "vnt-cli",
		VersionFlags:  [][]string{{}, {"--version"}, {"-V"}, {"version"}},
		PinnedVersion: vntPinnedVersion,
	},
	"vnt2": {
		Name:          "vnt2",
		Repo:          "vnt-dev/vnt",
		Binaries:      []string{"vnt2_cli", "vnt2_ctrl"},
		VersionBinary: "vnt2_cli",
		// No empty-args entry: running vnt2_cli bare tries to join a network.
		VersionFlags:  [][]string{{"--version"}, {"-V"}},
		PinnedVersion: vnt2PinnedVersion,
		AssetPrefix:   "vnt2-",
	},
	"cloudflared": {
		Name:          "cloudflared",
		Repo:          "cloudflare/cloudflared",
		Binaries:      []string{"cloudflared"},
		VersionBinary: "cloudflared",
		VersionFlags:  [][]string{{"-v"}, {"version"}, {"--version"}},
	},
	"netbird": {
		Name:          "netbird",
		Repo:          "netbirdio/netbird",
		Binaries:      []string{"netbird"},
		VersionBinary: "netbird",
		VersionFlags:  [][]string{{"version"}},
	},
}

func getVpnToolSpec(tool string) (vpnToolSpec, error) {
	spec, ok := vpnToolSpecs[strings.ToLower(strings.TrimSpace(tool))]
	if !ok {
		return vpnToolSpec{}, fmt.Errorf("unsupported vpn tool: %s", tool)
	}
	return spec, nil
}
func normalizeArchLabel(arch string) string {
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	case "armv7l", "armv7", "armhf":
		return "armv7"
	case "armv6l", "armv6":
		return "armv6"
	case "i386", "i686", "386", "x86":
		return "386"
	default:
		return strings.ToLower(strings.TrimSpace(arch))
	}
}
func archKeywords(archLabel string) []string {
	switch archLabel {
	case "amd64":
		return []string{"amd64", "x86_64", "x64"}
	case "arm64":
		return []string{"arm64", "aarch64"}
	case "armv7":
		return []string{"armv7", "armv7l", "armhf", "arm"}
	case "armv6":
		return []string{"armv6", "armv6l", "arm"}
	case "386":
		return []string{"386", "i386", "x86"}
	default:
		if archLabel == "" {
			return []string{}
		}
		return []string{archLabel}
	}
}
func assetNameMatchesSpec(assetNameLower string, spec vpnToolSpec) bool {
	for _, must := range spec.AssetMustContain {
		if !strings.Contains(assetNameLower, strings.ToLower(must)) {
			return false
		}
	}
	return true
}

// assetArchPlausible rejects packages that look like a different arm variant,
// because plain "arm" substring matching would pick arm_v5/arm_v6/arm64 packages
// for an arm_v7 device and vice versa. Asset names use both "arm_v7" (nps) and
// "armv7" (easytier), so every foreign variant is matched in both spellings.
func assetArchPlausible(assetNameLower, archLabel string) bool {
	foreign := map[string][]string{
		"armv7": {"arm64", "arm_v5", "armv5", "arm_v6", "armv6"},
		"armv6": {"arm64", "arm_v5", "armv5", "arm_v7", "armv7"},
		"arm64": {"arm_v5", "armv5", "arm_v6", "armv6", "arm_v7", "armv7"},
	}
	for _, variant := range foreign[archLabel] {
		if strings.Contains(assetNameLower, variant) {
			return false
		}
	}
	return true
}
