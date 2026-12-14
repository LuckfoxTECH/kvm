// Package hw talks to the board the application runs on: the SoC serial number,
// the power / reset GPIO lines, the front panel LEDs, the hardware watchdog and
// the /proc and /sys counters behind the system monitor.
//
// The package never reads the application config. Board state that comes from
// the config is passed in through Init, and everything else is reported as the
// board sees it.
package hw

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"kvm/internal/logging"

	"github.com/rs/zerolog"
)

// LED identifies one front panel LED.
type LED string

// Front panel LEDs.
const (
	LEDGreen  LED = "green"
	LEDYellow LED = "yellow"
)

// Settings is the board state the host persisted in its config.
type Settings struct {
	IO0           bool
	IO1           bool
	LEDGreenMode  string
	LEDYellowMode string
}

// Options is what the host application provides. Every field is optional.
type Options struct {
	// AppCtx returns the application context; the watchdog is disarmed when it
	// is cancelled. Optional, the watchdog then runs forever.
	AppCtx func() context.Context
	// Logger receives board events. Optional, defaults to a subsystem logger.
	Logger *zerolog.Logger
	// WatchdogLogger receives watchdog events. Optional, defaults to Logger.
	WatchdogLogger *zerolog.Logger
}

// Box is the board of one host application. The zero value is not usable, build
// one with New.
type Box struct {
	appCtx         func() context.Context
	logger         *zerolog.Logger
	watchdogLogger *zerolog.Logger

	// deviceIDOnce guards deviceID: the SoC serial number does not change.
	deviceIDOnce sync.Once
	deviceID     string

	// bootStorageOnce guards bootStorage: the boot medium does not change.
	bootStorageOnce sync.Once
	bootStorage     BootStorageType

	// statsMu guards the previous monitor sample. Keeping it in memory instead
	// of sleeping lets a caller poll once per second and get a 1 s window.
	statsMu         sync.Mutex
	cpuPrevTimes    cpuTimes
	cpuPrevAt       time.Time
	cpuLastUsage    float64
	netPrevCounters netCounters
	netPrevAt       time.Time
	netLastDown     float64
	netLastUp       float64
}

// New builds a Box. The returned value is safe for concurrent use.
func New(opts *Options) *Box {
	if opts == nil {
		opts = &Options{}
	}

	b := &Box{
		appCtx:         opts.AppCtx,
		logger:         opts.Logger,
		watchdogLogger: opts.WatchdogLogger,
	}
	if b.logger == nil {
		b.logger = logging.GetSubsystemLogger("hw")
	}
	if b.watchdogLogger == nil {
		b.watchdogLogger = b.logger
	}
	return b
}

// Init applies the persisted GPIO and LED settings. Call it once at startup,
// after the config has been loaded.
func (b *Box) Init(settings Settings) {
	// IO0: GPIO58 IO1: GPIO59
	_ = setGPIOValue(IOPower, settings.IO0)
	_ = setGPIOValue(IOReset, settings.IO1)

	// IO2: GPIO0 IO3: GPIO1 - Input
	_ = setGPIODirection(IOLedPower, "in")
	_ = setGPIODirection(IOLedHDD, "in")

	if settings.LEDYellowMode != "" {
		_ = setLEDMode(ledYellowPath, settings.LEDYellowMode)
	}
	if settings.LEDGreenMode != "" {
		_ = setLEDMode(ledGreenPath, settings.LEDGreenMode)
	}
}

// SetLED applies one LED mode.
func (b *Box) SetLED(led LED, mode string) error {
	switch led {
	case LEDGreen:
		return setLEDMode(ledGreenPath, mode)
	case LEDYellow:
		return setLEDMode(ledYellowPath, mode)
	default:
		return fmt.Errorf("unknown LED: %s", led)
	}
}

// StartWatchdog feeds /dev/watchdog until the application context is cancelled,
// then disarms it with the magic close character. Run it in its own goroutine.
func (b *Box) StartWatchdog() {
	file, err := os.OpenFile("/dev/watchdog", os.O_WRONLY, 0)
	if err != nil {
		b.watchdogLogger.Warn().Err(err).Msg("unable to open /dev/watchdog, skipping watchdog reset")
		return
	}
	defer file.Close()

	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if _, err := file.Write([]byte{0}); err != nil {
				b.watchdogLogger.Warn().Err(err).Msg("error writing to /dev/watchdog, system may reboot")
			}
		case <-b.done():
			//disarm watchdog with magic value
			if _, err := file.Write([]byte("V")); err != nil {
				b.watchdogLogger.Warn().Err(err).Msg("failed to disarm watchdog, system may reboot")
			}
			return
		}
	}
}

func (b *Box) done() <-chan struct{} {
	if b.appCtx == nil {
		// Nothing to cancel against, the watchdog keeps feeding.
		return nil
	}
	return b.appCtx().Done()
}
