// Package jiggler keeps a remote host from going to sleep.
//
// When nobody is operating the device, the package moves the remote pointer by
// one pixel and back. The move has to be a real change of position: a report that
// repeats the current coordinates is not seen as activity by the host, so the
// pointer goes out and comes back on every nudge.
//
// The package does not know how a pointer report reaches the gadget, and it does
// not decide what counts as user activity -- both are injected, so it fits any
// HID surface that can report an absolute position.
package jiggler

import (
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
)

const (
	// defaultIdleThreshold is how long the device must have been untouched before
	// the pointer is nudged.
	defaultIdleThreshold = 20 * time.Second
	// defaultTickInterval is how often the idle check runs. It bounds the delay
	// between the device going idle and the first nudge.
	defaultTickInterval = 20 * time.Second

	// nudgeTo is the position the pointer is moved to, back is where it returns.
	// One pixel away from the origin is enough to produce a position report the
	// host counts as activity.
	nudgeTo = 1
	back    = 0
)

// Options is what the caller provides.
type Options struct {
	// Move reports one absolute pointer position, in the raw HID range the caller
	// uses. Required.
	Move func(x, y int) error
	// LastInput reports when the device last sent a HID report. Optional; when
	// nil every tick is treated as idle.
	LastInput func() time.Time
	// Logger receives a failed nudge. Optional, a failure is then silent.
	Logger *zerolog.Logger

	// IdleThreshold and TickInterval override the defaults. Optional.
	IdleThreshold time.Duration
	TickInterval  time.Duration
}

// Jiggler is one background nudge loop. Build it with New, then call Start once.
type Jiggler struct {
	opts      Options
	threshold time.Duration
	interval  time.Duration

	enabled atomic.Bool
}

// New prepares a jiggler. Nothing runs until Start.
func New(opts *Options) *Jiggler {
	if opts == nil {
		opts = &Options{}
	}

	j := &Jiggler{
		opts:      *opts,
		threshold: opts.IdleThreshold,
		interval:  opts.TickInterval,
	}
	if j.threshold <= 0 {
		j.threshold = defaultIdleThreshold
	}
	if j.interval <= 0 {
		j.interval = defaultTickInterval
	}
	return j
}

// SetEnabled turns the loop on or off. It is safe to call from a request handler
// while the loop runs.
func (j *Jiggler) SetEnabled(enabled bool) { j.enabled.Store(enabled) }

// Enabled reports whether the loop is allowed to nudge.
func (j *Jiggler) Enabled() bool { return j.enabled.Load() }

// Start launches the nudge loop and returns immediately. The loop itself never
// returns; the process is expected to live as long as the device does.
func (j *Jiggler) Start() {
	go j.run()
}

// run nudges the pointer on every tick where the device is enabled and idle.
func (j *Jiggler) run() {
	for {
		if j.enabled.Load() && j.idle() {
			j.nudge()
		}
		time.Sleep(j.interval)
	}
}

// idle reports whether the device has been untouched for the configured
// threshold.
func (j *Jiggler) idle() bool {
	if j.opts.LastInput == nil {
		return true
	}
	return time.Since(j.opts.LastInput()) > j.threshold
}

// nudge moves the pointer away and puts it back. The two reports are logged
// separately because the second one failing leaves the remote pointer offset,
// which is visible to the user.
func (j *Jiggler) nudge() {
	if j.opts.Move == nil {
		return
	}
	if err := j.opts.Move(nudgeTo, nudgeTo); err != nil {
		j.warn(err, "failed to move the remote pointer")
		return
	}
	if err := j.opts.Move(back, back); err != nil {
		j.warn(err, "failed to reset the remote pointer")
	}
}

// warn logs a failed nudge step.
func (j *Jiggler) warn(err error, msg string) {
	if j.opts.Logger == nil {
		return
	}
	j.opts.Logger.Warn().Err(err).Msg(msg)
}
