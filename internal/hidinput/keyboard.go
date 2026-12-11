// Keyboard side of the package: reports, key name resolution, combos and typing.

package hidinput

import (
	"fmt"
	"strings"
	"time"
)

// defaultMaxTextLength caps a single TypeText call so one request cannot keep
// the remote keyboard busy for minutes.
const defaultMaxTextLength = 1000

var modifierBits = map[string]uint8{
	// Bare names keep working and mean the left side, so existing callers and
	// trained models keep behaving the same.
	"ctrl":    0x01,
	"control": 0x01,
	"shift":   0x02,
	"alt":     0x04,
	"meta":    0x08,
	"win":     0x08,
	"cmd":     0x08,

	// Per-side names. The modifier byte has a distinct bit per side, so a right
	// shift or a right Alt (AltGr on JIS layouts) cannot be expressed by the bare
	// names at all, no matter how the caller spells them.
	"ctrlleft":     0x01,
	"controlleft":  0x01,
	"shiftleft":    0x02,
	"altleft":      0x04,
	"metaleft":     0x08,
	"winleft":      0x08,
	"cmdleft":      0x08,
	"ctrlright":    0x10,
	"controlright": 0x10,
	"shiftright":   0x20,
	"altright":     0x40, // AltGr on JIS and most European layouts
	"altgr":        0x40,
	"metaright":    0x80,
	"winright":     0x80,
	"cmdright":     0x80,
}

// KeyboardReport sends a keyboard report without releasing it, so a caller can
// hold keys down across several requests.
func (in *Input) KeyboardReport(modifier uint8, keys []uint8) error {
	return in.opts.KeyboardReport(modifier, keys)
}

// TapKeys presses the given keys and releases everything again. The two reports
// are separated by reportGap: writing them back to back lets the gadget merge
// them into one, which drops the keystroke or leaves the key held down.
func (in *Input) TapKeys(modifier uint8, keys []uint8) error {
	if err := in.KeyboardReport(modifier, keys); err != nil {
		return err
	}
	time.Sleep(reportGap)
	return in.ReleaseKeys()
}

// ReleaseKeys releases every pressed key.
func (in *Input) ReleaseKeys() error {
	return in.KeyboardReport(0, []uint8{})
}

// KeyCode resolves a key name to a bare HID code, case-insensitively. A single
// punctuation character means the key it sits on, so "-" is Minus. A character
// that needs Shift is rejected here instead of returning the unshifted key,
// because this result carries no modifier: use ParseCombo, which folds the Shift
// bit in.
func (in *Input) KeyCode(name string) (uint8, bool) {
	code, shift, ok := lookupKeyCodeWithShift(name)
	if !ok || shift != 0 {
		return 0, false
	}
	return code, true
}

// ModifierBit resolves a modifier name to its report bit, so a caller can press
// and hold a modifier on its own.
func (in *Input) ModifierBit(name string) (uint8, bool) {
	bit, ok := modifierBits[strings.ToLower(name)]
	return bit, ok
}

// ParseCombo splits key names into modifier bits and HID key codes.
func (in *Input) ParseCombo(keyNames []string) (modifier uint8, keys []uint8, err error) {
	for _, name := range keyNames {
		if bit, ok := in.ModifierBit(name); ok {
			modifier |= bit
			continue
		}
		code, shift, ok := lookupKeyCodeWithShift(name)
		if !ok {
			return 0, nil, fmt.Errorf("unknown key: %s", name)
		}
		// A character that sits on a shifted key brings its own Shift bit: ctrl and
		// "+" is Ctrl+Shift+= on a US layout, which is what zooms a browser in.
		modifier |= shift
		keys = append(keys, code)
	}
	return modifier, keys, nil
}

// TypeText types the text one character at a time. The whole string is validated
// first, so a rejected character never leaves half of the text already typed on
// the remote host. A non-zero delay is inserted between two keystrokes because
// the remote USB HID stack drops keys when reports are sent back to back.
func (in *Input) TypeText(text string, delay time.Duration) error {
	runes := []rune(text)
	if len(runes) > in.opts.MaxTextLength {
		return fmt.Errorf("text is longer than %d characters", in.opts.MaxTextLength)
	}

	codes := make([]uint8, 0, len(runes))
	modifiers := make([]uint8, 0, len(runes))
	for i, char := range runes {
		if char > 0x7F {
			return fmt.Errorf("unsupported non-ASCII character %q at index %d, only ASCII text can be typed", char, i)
		}
		code, modifier, ok := charToKeyCode(uint8(char))
		if !ok {
			continue
		}
		codes = append(codes, code)
		modifiers = append(modifiers, modifier)
	}

	for i := range codes {
		if err := in.TapKeys(modifiers[i], []uint8{codes[i]}); err != nil {
			return err
		}
		// TapKeys already waited reportGap after the press, so only the rest of the
		// requested rhythm has to be added
		if gap := delay - reportGap; gap > 0 && i < len(codes)-1 {
			time.Sleep(gap)
		}
	}
	return nil
}

// lowercaseKeyCodes mirrors keyNameToCode with lower case names, so a caller that
// writes "enter" or "pageup" is understood instead of punished. Models spell key
// names however the vendor they were trained on spelled them.
var lowercaseKeyCodes = func() map[string]uint8 {
	codes := make(map[string]uint8, len(keyNameToCode))
	for name, code := range keyNameToCode {
		lower := strings.ToLower(name)
		// single letters keep their meaning; the shift modifier decides the case
		if _, taken := codes[lower]; !taken {
			codes[lower] = code
		}
	}
	return codes
}()

// lookupKeyCodeWithShift resolves a key name and also reports the Shift bit a
// character needs. Named keys (Enter, Minus, F1) never need one; punctuation
// falls through to charToKeyCode, the same table TypeText uses.
func lookupKeyCodeWithShift(name string) (keyCode uint8, shift uint8, ok bool) {
	if code, found := keyNameToCode[name]; found {
		return code, 0, true
	}
	if code, found := lowercaseKeyCodes[strings.ToLower(name)]; found {
		return code, 0, true
	}
	if runes := []rune(name); len(runes) == 1 && runes[0] <= 0x7F {
		return charToKeyCode(uint8(runes[0]))
	}
	return 0, 0, false
}
