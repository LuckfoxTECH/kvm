// Key tables: names and printable ASCII characters to USB HID usage IDs. They
// live next to the code that resolves names, so a key name means the same thing
// in a combo, a single key press and a typed string.
package hidinput

import (
	"strings"
)

// keyNameToCode maps a key name to its USB HID usage ID. The table is static,
// treat it as read-only.
var keyNameToCode = map[string]uint8{
	"a": 0x04, "b": 0x05, "c": 0x06, "d": 0x07,
	"e": 0x08, "f": 0x09, "g": 0x0A, "h": 0x0B,
	"i": 0x0C, "j": 0x0D, "k": 0x0E, "l": 0x0F,
	"m": 0x10, "n": 0x11, "o": 0x12, "p": 0x13,
	"q": 0x14, "r": 0x15, "s": 0x16, "t": 0x17,
	"u": 0x18, "v": 0x19, "w": 0x1A, "x": 0x1B,
	"y": 0x1C, "z": 0x1D,
	"1": 0x1E, "2": 0x1F, "3": 0x20, "4": 0x21,
	"5": 0x22, "6": 0x23, "7": 0x24, "8": 0x25,
	"9": 0x26, "0": 0x27,
	"Enter":      0x28,
	"Escape":     0x29,
	"Backspace":  0x2A,
	"Tab":        0x2B,
	"Space":      0x2C,
	"Minus":      0x2D,
	"Equal":      0x2E,
	"LeftBrace":  0x2F,
	"RightBrace": 0x30,
	"Backslash":  0x31,
	"Semicolon":  0x33,
	"Quote":      0x34,
	"Grave":      0x35,
	"Comma":      0x36,
	"Dot":        0x37,
	"Slash":      0x38,
	"CapsLock":   0x39,
	"F1":         0x3A, "F2": 0x3B, "F3": 0x3C, "F4": 0x3D,
	"F5": 0x3E, "F6": 0x3F, "F7": 0x40, "F8": 0x41,
	"F9": 0x42, "F10": 0x43, "F11": 0x44, "F12": 0x45,
	"PrintScreen": 0x46,
	"ScrollLock":  0x47,
	"Pause":       0x48,
	"Insert":      0x49,
	"Home":        0x4A,
	"PageUp":      0x4B,
	"Delete":      0x4C,
	"End":         0x4D,
	"PageDown":    0x4E,
	"Right":       0x4F,
	"Left":        0x50,
	"Down":        0x51,
	"Up":          0x52,
}

// shiftedSymbols maps every printable ASCII character that needs Shift on a US
// layout to the usage ID of the key it sits on. Without this table charToKeyCode
// silently dropped all of them, so `echo a > f && cat f` arrived as
// `echo a f cat f`: the redirect and the && never reached the host.
var shiftedSymbols = map[uint8]uint8{
	'!': 0x1E, '@': 0x1F, '#': 0x20, '$': 0x21, '%': 0x22,
	'^': 0x23, '&': 0x24, '*': 0x25, '(': 0x26, ')': 0x27,
	'_': 0x2D, '+': 0x2E, '{': 0x2F, '}': 0x30, '|': 0x31,
	':': 0x33, '"': 0x34, '~': 0x35, '<': 0x36, '>': 0x37, '?': 0x38,
}

// charToKeyCode resolves one printable ASCII character to the usage ID and the
// modifier bit it needs.
func charToKeyCode(char uint8) (keyCode uint8, modifier uint8, ok bool) {
	if char >= 'a' && char <= 'z' {
		return keyNameToCode[string(char)], 0, true
	}
	if char >= 'A' && char <= 'Z' {
		return keyNameToCode[strings.ToLower(string(char))], 0x02, true
	}
	if char >= '0' && char <= '9' {
		return keyNameToCode[string(char)], 0, true
	}
	if char == ' ' {
		return 0x2C, 0, true
	}
	switch char {
	case '-':
		return 0x2D, 0, true
	case '=':
		return 0x2E, 0, true
	case '[':
		return 0x2F, 0, true
	case ']':
		return 0x30, 0, true
	case '\\':
		return 0x31, 0, true
	case ';':
		return 0x33, 0, true
	case '\'':
		return 0x34, 0, true
	case '`':
		return 0x35, 0, true
	case ',':
		return 0x36, 0, true
	case '.':
		return 0x37, 0, true
	case '/':
		return 0x38, 0, true
	}

	// Shifted punctuation. The table is keyed by the character itself, so the
	// caller does not have to know which key it sits on.
	if code, found := shiftedSymbols[char]; found {
		return code, 0x02, true
	}

	return 0, 0, false
}
