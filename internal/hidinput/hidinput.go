// Package hidinput turns high level pointer and keyboard requests into HID
// reports. It is the single place where the HTTP surfaces (the local CLI API and
// the MCP server) touch the keyboard and pointer, so a fix or a safety check
// lands in both of them at once.
//
// What lives here is the mapping and the timing: pixels to HID units, button and
// key names to usage IDs, text to keystrokes, and the pauses a remote USB host
// needs between two reports. What cannot live here -- the RPC calls that carry a
// report to the gadget and the current video geometry -- is injected through
// Options by the host application.
package hidinput

import (
	"fmt"
	"time"
)

const (
	// absMax is the logical maximum of the absolute pointer axes.
	absMax = 32767

	// MouseModeAbsolute and MouseModeRelative are the mouse_mode values of the
	// API. The device picks the report channel from the gadget capabilities (see
	// the wheel report handler), so the mode is advisory only: it stays in the
	// signature so the MCP and HTTP contracts do not change, but it must not be
	// forwarded, because the report handlers reject unknown parameters.
	MouseModeAbsolute = "absolute"
	MouseModeRelative = "relative"

	// reportGap separates a press report from its release report. The gadget
	// coalesces two reports that arrive inside the same USB frame, and the remote
	// host then sees only one of them: the keystroke disappears or the key stays
	// held down and repeats forever. Waiting longer than one frame (1 ms) costs
	// nothing noticeable but removes both failure modes.
	reportGap = 15 * time.Millisecond

	// maxRelativeStep is the largest delta one HID relative report can carry.
	maxRelativeStep = 127

	// maxRelativeMove bounds a single call, so the split loop below cannot be
	// turned into a long spin by an absurd argument.
	maxRelativeMove = 2047
)

// Options is what the host application provides. Every report callback is
// required; the rest is optional.
type Options struct {
	// AbsMouseReport moves the absolute pointer and sets the given buttons.
	AbsMouseReport func(x, y int, buttons uint8) error
	// RelMouseReport moves the relative pointer and sets the given buttons.
	RelMouseReport func(dx, dy int8, buttons uint8) error
	// WheelReport sends a single wheel report, in vertical and horizontal steps.
	WheelReport func(wheelY, wheelX int8) error
	// KeyboardReport sends one keyboard report without releasing it.
	KeyboardReport func(modifier uint8, keys []uint8) error

	// AbsPosition returns the pointer position the gadget currently holds.
	AbsPosition func() (int, int)
	// VideoSize reports the incoming video geometry, so pixel coordinates can be
	// mapped onto the HID axes of the same screen.
	VideoSize func() (width, height int, err error)

	// MaxTextLength caps a single TypeText call. Optional, zero keeps the default
	// of 1000 characters, which stops one request from keeping the remote
	// keyboard busy for minutes.
	MaxTextLength int
}

// Input converts pointer and keyboard requests into HID reports. Build one with
// New; the zero value is not usable.
type Input struct {
	opts Options
}

// New builds an Input around the callbacks of the host application.
func New(opts *Options) *Input {
	if opts == nil {
		opts = &Options{}
	}
	if opts.MaxTextLength <= 0 {
		opts.MaxTextLength = defaultMaxTextLength
	}
	return &Input{opts: *opts}
}

// MaxTextLength is the length cap a caller has to respect.
func (in *Input) MaxTextLength() int { return in.opts.MaxTextLength }

// AbsPosition returns where the pointer currently is.
func (in *Input) AbsPosition() (int, int) { return in.opts.AbsPosition() }

// absMouse moves the absolute pointer to HID coordinates and sets the buttons.
func (in *Input) absMouse(x, y int, buttons uint8) error {
	return in.opts.AbsMouseReport(x, y, buttons)
}

// relMouse moves the relative pointer and sets the buttons.
func (in *Input) relMouse(dx, dy int8, buttons uint8) error {
	return in.opts.RelMouseReport(dx, dy, buttons)
}

// Scroll sends wheel steps. The mode argument is advisory, see MouseModeAbsolute.
func (in *Input) Scroll(steps int8, wheelX int8, _ string) error {
	return in.opts.WheelReport(steps, wheelX)
}

// mouseButtonBit maps a button name to its HID button bit.
func mouseButtonBit(button string) (uint8, error) {
	switch button {
	case "left":
		return 1, nil
	case "right":
		return 2, nil
	case "middle":
		return 4, nil
	}
	return 0, fmt.Errorf("unknown button: %s", button)
}

// Click clicks where the absolute pointer already is. Absolute HID reports
// always carry a position, so sending (0, 0) would teleport the remote cursor
// into the top-left corner instead of clicking in place.
func (in *Input) Click(button string, clicks int) error {
	bit, err := mouseButtonBit(button)
	if err != nil {
		return err
	}
	if clicks < 1 {
		clicks = 1
	}
	if clicks > 5 {
		return fmt.Errorf("clicks must be between 1 and 5")
	}

	x, y := in.opts.AbsPosition()
	for i := 0; i < clicks; i++ {
		if err := in.absMouse(x, y, bit); err != nil {
			return err
		}
		// a release in the same USB frame as the press is coalesced away, the
		// click is then lost or the button stays pressed
		time.Sleep(reportGap)
		if err := in.absMouse(x, y, 0); err != nil {
			return err
		}
		if i < clicks-1 {
			time.Sleep(reportGap)
		}
	}
	return nil
}

// MoveToPixel moves the absolute pointer to a pixel coordinate of the video
// input and returns the coordinate after clamping to the visible area.
func (in *Input) MoveToPixel(x, y int) (px, py int, err error) {
	width, height, err := in.opts.VideoSize()
	if err != nil {
		return 0, 0, err
	}
	if width < 2 || height < 2 {
		return 0, 0, fmt.Errorf("video resolution unknown (%dx%d), cannot map pixel coordinates", width, height)
	}

	maxX, maxY := width-1, height-1
	px = clampInt(x, 0, maxX)
	py = clampInt(y, 0, maxY)

	// scale pixels to HID logical units, rounded instead of truncated
	absX := (px*absMax + maxX/2) / maxX
	absY := (py*absMax + maxY/2) / maxY
	if err := in.absMouse(absX, absY, 0); err != nil {
		return 0, 0, err
	}
	return px, py, nil
}

// RelReport sends one relative report, buttons included, so a caller can drag
// with a button held. The caller owns the range: the fields are signed 8-bit.
func (in *Input) RelReport(dx, dy int8, buttons uint8) error {
	return in.relMouse(dx, dy, buttons)
}

// MoveRelative moves the pointer by a signed pixel delta, split into as many HID
// reports as the delta needs: the report field is signed 8-bit, so a 1000 px move
// is eight reports, not a silent clamp to 127. It returns the delta that was
// actually applied.
func (in *Input) MoveRelative(dx, dy int) (int, int, error) {
	appliedX := clampInt(dx, -maxRelativeMove, maxRelativeMove)
	appliedY := clampInt(dy, -maxRelativeMove, maxRelativeMove)

	remainingX, remainingY := appliedX, appliedY
	for remainingX != 0 || remainingY != 0 {
		stepX := clampInt(remainingX, -maxRelativeStep, maxRelativeStep)
		stepY := clampInt(remainingY, -maxRelativeStep, maxRelativeStep)
		if err := in.relMouse(int8(stepX), int8(stepY), 0); err != nil {
			return 0, 0, err
		}
		remainingX -= stepX
		remainingY -= stepY
		if remainingX != 0 || remainingY != 0 {
			// the remote USB HID stack drops reports sent back to back
			time.Sleep(2 * time.Millisecond)
		}
	}
	return appliedX, appliedY, nil
}

func clampInt(value, low, high int) int {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}
