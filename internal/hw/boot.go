package hw

// Boot medium detection. The SoC boots from either the internal eMMC or the SD
// card; the kernel command line names which one in root=.

import (
	"os"
	"strings"
)

// BootStorageType is the medium the system booted from.
type BootStorageType string

const (
	BootStorageUnknown BootStorageType = "unknown"
	BootStorageEMMC    BootStorageType = "emmc"
	BootStorageSD      BootStorageType = "sd"
)

// BootStorage returns the boot medium. The value is detected once and cached.
func (b *Box) BootStorage() BootStorageType {
	b.bootStorageOnce.Do(func() {
		b.bootStorage = detectBootStorageType()
	})
	return b.bootStorage
}

// IsBootFromSD reports whether the system booted from the SD card.
func (b *Box) IsBootFromSD() bool {
	return b.BootStorage() == BootStorageSD
}

func detectBootStorageType() BootStorageType {
	cmdlineBytes, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return BootStorageUnknown
	}

	cmdline := strings.TrimSpace(string(cmdlineBytes))
	for _, field := range strings.Fields(cmdline) {
		if !strings.HasPrefix(field, "root=") {
			continue
		}
		root := strings.TrimPrefix(field, "root=")
		switch {
		case strings.HasPrefix(root, "/dev/mmcblk0"):
			return BootStorageEMMC
		case strings.HasPrefix(root, "/dev/mmcblk1"):
			return BootStorageSD
		default:
			return BootStorageUnknown
		}
	}

	return BootStorageUnknown
}
