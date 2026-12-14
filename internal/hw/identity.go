package hw

// Board identity: the SoC serial number and the hostname the device answers to.

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

// unknownDeviceID is reported when the board has no readable serial number, i.e.
// when the program is not running on the expected SoC.
const unknownDeviceID = "unknown_device_id"

// DeviceID returns the SoC serial number, or "unknown_device_id" when it cannot
// be read. The value is read once and cached.
func (b *Box) DeviceID() string {
	b.deviceIDOnce.Do(func() {
		serial, err := extractSerialNumber()
		if err != nil {
			b.logger.Warn().Msg("unknown serial number, the program likely not running on RV1106")
			b.deviceID = unknownDeviceID
			return
		}
		b.deviceID = serial
	})
	return b.deviceID
}

// DefaultHostname returns the hostname the device ships with.
func (b *Box) DefaultHostname() string {
	//deviceId := GetDeviceID()
	//if deviceId == "unknown_device_id" {
	//	return "kvm"
	//}

	//return fmt.Sprintf("kvm-%s", strings.ToLower(deviceId))
	return "picokvm"
}

// Hostname returns the configured hostname, falling back to DefaultHostname when
// /etc/hostname cannot be read.
func (b *Box) Hostname() string {
	content, err := os.ReadFile("/etc/hostname")
	if err != nil {
		return b.DefaultHostname()
	}

	return strings.TrimSpace(string(content))
}

func extractSerialNumber() (string, error) {
	content, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return "", err
	}

	r, err := regexp.Compile(`Serial\s*:\s*(\S+)`)
	if err != nil {
		return "", fmt.Errorf("failed to compile regex: %w", err)
	}

	matches := r.FindStringSubmatch(string(content))
	if len(matches) < 2 {
		return "", fmt.Errorf("no serial found")
	}

	return matches[1], nil
}

func readOtpEntropy() ([]byte, error) { //nolint:unused
	content, err := os.ReadFile("/sys/bus/nvmem/devices/rockchip-otp0/nvmem")
	if err != nil {
		return nil, err
	}
	return content[0x17:0x1C], nil
}

// SerialNumber reads the SoC serial number. Unlike DeviceID it reports the
// failure instead of falling back to a placeholder.
func (b *Box) SerialNumber() (string, error) {
	return extractSerialNumber()
}
