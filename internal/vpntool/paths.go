package vpntool

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func vpnToolDir(spec vpnToolSpec) string {
	return filepath.Join(vpnToolsRoot, spec.Name)
}
func vpnToolVersionsDir(spec vpnToolSpec) string {
	return filepath.Join(vpnToolDir(spec), "versions")
}
func vpnToolCurrentDir(spec vpnToolSpec) string {
	return filepath.Join(vpnToolDir(spec), "current")
}
func managedBinaryPath(spec vpnToolSpec, binaryName string) string {
	return filepath.Join(vpnToolCurrentDir(spec), binaryName)
}
func findExecutablePath(binary string) (string, error) {
	if strings.Contains(binary, "/") {
		info, err := os.Stat(binary)
		if err != nil {
			return "", err
		}
		if info.Mode().IsRegular() || (info.Mode()&os.ModeSymlink) != 0 {
			return binary, nil
		}
		return "", fmt.Errorf("not executable file: %s", binary)
	}
	return exec.LookPath(binary)
}
func ResolveBinary(tool, defaultBinary string) string {
	spec, err := getVpnToolSpec(tool)
	if err != nil {
		return defaultBinary
	}
	managed := managedBinaryPath(spec, defaultBinary)
	if _, err := os.Stat(managed); err == nil {
		return managed
	}
	if vendor := findVendorBinary(spec, defaultBinary); vendor != "" {
		return vendor
	}
	return defaultBinary
}

// findVendorBinary returns the first vendor path that holds the binary, allowing
// tools baked into the image to be reported and started like managed installs.
func findVendorBinary(spec vpnToolSpec, binaryName string) string {
	for _, path := range spec.VendorPaths {
		if filepath.Base(path) != binaryName {
			continue
		}
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path
		}
	}
	return ""
}

// vpnToolVersionMatches accepts both tag spellings: "v1.2.16" and "1.2.16".
func vpnToolVersionMatches(tag, pinned string) bool {
	tag = strings.TrimSpace(tag)
	pinned = strings.TrimSpace(pinned)
	if pinned == "" {
		return true
	}
	return tag == pinned || tag == strings.TrimPrefix(pinned, "v")
}

// cmdVersionCache caches version probe results keyed by binary path, mtime, size
// and flags. Probing forks a process per flag set, which is far too expensive to
// repeat on every status query of a low-end SoC.
