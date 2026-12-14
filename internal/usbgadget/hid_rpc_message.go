package usbgadget

import (
	"encoding/binary"
	"fmt"
)

// HIDRPCMessage ..
type HIDRPCMessage struct {
	t HIDRPCMessageType
	d []byte
}

// Marshal marshals the message to a byte array.
func (m *HIDRPCMessage) Marshal() ([]byte, error) {
	return MarshalHIDRPCMessage(m)
}

func (m *HIDRPCMessage) Type() HIDRPCMessageType {
	return m.t
}

// Version returns the protocol version carried by a handshake message.
func (m *HIDRPCMessage) Version() (byte, error) {
	if m.t != HIDRPCTypeHandshake {
		return 0, fmt.Errorf("invalid message type: %d", m.t)
	}
	if len(m.d) < 1 {
		return 0, fmt.Errorf("invalid handshake payload length: %d", len(m.d))
	}

	return m.d[0], nil
}

func (m *HIDRPCMessage) String() string {
	switch m.t {
	case HIDRPCTypeHandshake:
		return "Handshake"
	case HIDRPCTypeKeypressReport:
		if len(m.d) < 2 {
			return fmt.Sprintf("KeypressReport{Malformed: %v}", m.d)
		}
		return fmt.Sprintf("KeypressReport{Key: %d, Press: %v}", m.d[0], m.d[1] == uint8(1))
	case HIDRPCTypeKeyboardReport:
		if len(m.d) < 2 {
			return fmt.Sprintf("KeyboardReport{Malformed: %v}", m.d)
		}
		return fmt.Sprintf("KeyboardReport{Modifier: %d, Keys: %v}", m.d[0], m.d[1:])
	case HIDRPCTypePointerReport:
		if len(m.d) < 9 {
			return fmt.Sprintf("PointerReport{Malformed: %v}", m.d)
		}
		return fmt.Sprintf("PointerReport{X: %d, Y: %d, Button: %d}", m.d[0:4], m.d[4:8], m.d[8])
	case HIDRPCTypeMouseReport:
		if len(m.d) < 3 {
			return fmt.Sprintf("MouseReport{Malformed: %v}", m.d)
		}
		return fmt.Sprintf("MouseReport{DX: %d, DY: %d, Button: %d}", m.d[0], m.d[1], m.d[2])
	case HIDRPCTypePenReport:
		if len(m.d) < 10 {
			return fmt.Sprintf("PenReport{Malformed: %v}", m.d)
		}
		return fmt.Sprintf("PenReport{X: %d, Y: %d, Flags: %d, Pressure: %d}",
			hidRPCInt(m.d[0:4]), hidRPCInt(m.d[4:8]), m.d[8], m.d[9])
	case HIDRPCTypeTouchReport:
		if len(m.d) < 1 {
			return fmt.Sprintf("TouchReport{Malformed: %v}", m.d)
		}
		return fmt.Sprintf("TouchReport{ContactCount: %d}", m.d[0])
	case HIDRPCTypeKeypressKeepAliveReport:
		return "KeypressKeepAliveReport"
	case HIDRPCTypeKeyboardMacroReport:
		if len(m.d) < 5 {
			return fmt.Sprintf("KeyboardMacroReport{Malformed: %v}", m.d)
		}
		return fmt.Sprintf("KeyboardMacroReport{IsPaste: %v, Length: %d}", m.d[0] == uint8(1), binary.BigEndian.Uint32(m.d[1:5]))
	default:
		return fmt.Sprintf("Unknown{Type: %d, Data: %v}", m.t, m.d)
	}
}

// HIDRPCKeypressReport ..
type HIDRPCKeypressReport struct {
	Key   byte
	Press bool
}

// KeypressReport returns the keypress report from the message.
func (m *HIDRPCMessage) KeypressReport() (HIDRPCKeypressReport, error) {
	if m.t != HIDRPCTypeKeypressReport {
		return HIDRPCKeypressReport{}, fmt.Errorf("invalid message type: %d", m.t)
	}
	if len(m.d) != 2 {
		return HIDRPCKeypressReport{}, fmt.Errorf("invalid keypress payload length: %d", len(m.d))
	}

	return HIDRPCKeypressReport{
		Key:   m.d[0],
		Press: m.d[1] == uint8(1),
	}, nil
}

// HIDRPCKeyboardReport ..
type HIDRPCKeyboardReport struct {
	Modifier byte
	Keys     []byte
}

// KeyboardReport returns the keyboard report from the message.
func (m *HIDRPCMessage) KeyboardReport() (HIDRPCKeyboardReport, error) {
	if m.t != HIDRPCTypeKeyboardReport {
		return HIDRPCKeyboardReport{}, fmt.Errorf("invalid message type: %d", m.t)
	}
	if len(m.d) < 1 || len(m.d) > 1+HIDRPCKeyBufferSize {
		return HIDRPCKeyboardReport{}, fmt.Errorf("invalid keyboard payload length: %d", len(m.d))
	}

	return HIDRPCKeyboardReport{
		Modifier: m.d[0],
		Keys:     m.d[1:],
	}, nil
}

// Macro ..
type HIDRPCKeyboardMacroStep struct {
	Modifier byte   // 1 byte
	Keys     []byte // 6 bytes: hidKeyBufferSize
	Delay    uint16 // 2 bytes
}
type HIDRPCKeyboardMacroReport struct {
	IsPaste   bool
	StepCount uint32
	Steps     []HIDRPCKeyboardMacroStep
}

// HIDRPCKeyBufferSize is the size of the keys buffer in the keyboard report.
const HIDRPCKeyBufferSize = 6

// KeyboardMacroReport returns the keyboard macro report from the message.
func (m *HIDRPCMessage) KeyboardMacroReport() (HIDRPCKeyboardMacroReport, error) {
	if m.t != HIDRPCTypeKeyboardMacroReport {
		return HIDRPCKeyboardMacroReport{}, fmt.Errorf("invalid message type: %d", m.t)
	}
	if len(m.d) < 5 {
		return HIDRPCKeyboardMacroReport{}, fmt.Errorf("invalid macro payload length: %d", len(m.d))
	}

	isPaste := m.d[0] == uint8(1)
	stepCount := binary.BigEndian.Uint32(m.d[1:5])

	// Derive the count from the payload to avoid count multiplication overflowing
	// an int on the device's 32-bit architecture.
	if (len(m.d)-5)%9 != 0 || uint64(stepCount) != uint64((len(m.d)-5)/9) {
		return HIDRPCKeyboardMacroReport{}, fmt.Errorf("invalid macro length: %d for %d steps", len(m.d), stepCount)
	}

	steps := make([]HIDRPCKeyboardMacroStep, 0, int(stepCount))
	offset := 5
	for i := 0; i < int(stepCount); i++ {
		steps = append(steps, HIDRPCKeyboardMacroStep{
			Modifier: m.d[offset],
			Keys:     m.d[offset+1 : offset+7],
			Delay:    binary.BigEndian.Uint16(m.d[offset+7 : offset+9]),
		})

		offset += 1 + HIDRPCKeyBufferSize + 2
	}

	return HIDRPCKeyboardMacroReport{
		IsPaste:   isPaste,
		Steps:     steps,
		StepCount: stepCount,
	}, nil
}

// HIDRPCPointerReport ..
type HIDRPCPointerReport struct {
	X      int
	Y      int
	Button uint8
}

func hidRPCInt(b []byte) int {
	return int(b[0])<<24 + int(b[1])<<16 + int(b[2])<<8 + int(b[3])<<0
}

// PointerReport returns the point report from the message.
func (m *HIDRPCMessage) PointerReport() (HIDRPCPointerReport, error) {
	if m.t != HIDRPCTypePointerReport {
		return HIDRPCPointerReport{}, fmt.Errorf("invalid message type: %d", m.t)
	}

	if len(m.d) != 9 {
		return HIDRPCPointerReport{}, fmt.Errorf("invalid message length: %d", len(m.d))
	}

	return HIDRPCPointerReport{
		X:      hidRPCInt(m.d[0:4]),
		Y:      hidRPCInt(m.d[4:8]),
		Button: uint8(m.d[8]),
	}, nil
}

// HIDRPCMouseReport ..
type HIDRPCMouseReport struct {
	DX     int8
	DY     int8
	Button uint8
}

// MouseReport returns the mouse report from the message.
func (m *HIDRPCMessage) MouseReport() (HIDRPCMouseReport, error) {
	if m.t != HIDRPCTypeMouseReport {
		return HIDRPCMouseReport{}, fmt.Errorf("invalid message type: %d", m.t)
	}
	if len(m.d) != 3 {
		return HIDRPCMouseReport{}, fmt.Errorf("invalid mouse payload length: %d", len(m.d))
	}

	return HIDRPCMouseReport{
		DX:     int8(m.d[0]),
		DY:     int8(m.d[1]),
		Button: uint8(m.d[2]),
	}, nil
}

// Pen report flag bits, matching the pen collection descriptor in
// internal/usbgadget/hid_mouse_absolute.go.
const (
	HIDRPCPenFlagTip     uint8 = 0x01
	HIDRPCPenFlagBarrel  uint8 = 0x02
	HIDRPCPenFlagInRange uint8 = 0x04

	HIDRPCTouchFlagTip     uint8 = 0x01
	HIDRPCTouchFlagInRange uint8 = 0x02
)

// HIDRPCMaxTouchContacts is the number of finger collections the touch screen reports.
const HIDRPCMaxTouchContacts = 10

// HIDRPCPenReport is one stylus report: an absolute position plus its switches.
type HIDRPCPenReport struct {
	X        int
	Y        int
	Flags    uint8
	Pressure uint8
}

func (r HIDRPCPenReport) IsTip() bool     { return r.Flags&HIDRPCPenFlagTip != 0 }
func (r HIDRPCPenReport) IsBarrel() bool  { return r.Flags&HIDRPCPenFlagBarrel != 0 }
func (r HIDRPCPenReport) IsInRange() bool { return r.Flags&HIDRPCPenFlagInRange != 0 }

// PenReport returns the pen report from the message. The payload is the position
// as two big-endian int32s, the flag byte and the tip pressure.
func (m *HIDRPCMessage) PenReport() (HIDRPCPenReport, error) {
	if m.t != HIDRPCTypePenReport {
		return HIDRPCPenReport{}, fmt.Errorf("invalid message type: %d", m.t)
	}
	if len(m.d) != 10 {
		return HIDRPCPenReport{}, fmt.Errorf("invalid pen payload length: %d", len(m.d))
	}

	return HIDRPCPenReport{
		X:        hidRPCInt(m.d[0:4]),
		Y:        hidRPCInt(m.d[4:8]),
		Flags:    m.d[8],
		Pressure: m.d[9],
	}, nil
}

// HIDRPCTouchContact is one finger of a touch screen report.
type HIDRPCTouchContact struct {
	ID    uint8
	X     int
	Y     int
	Flags uint8
}

func (c HIDRPCTouchContact) IsDown() bool { return c.Flags&HIDRPCTouchFlagTip != 0 }

// IsInRange reports whether the host should keep following the contact's position
// even though the tip is up; a lift is announced as tip=0, inRange=1.
func (c HIDRPCTouchContact) IsInRange() bool { return c.Flags&HIDRPCTouchFlagInRange != 0 }

// HIDRPCTouchReport is the set of fingers currently on the surface.
type HIDRPCTouchReport struct {
	Contacts []HIDRPCTouchContact
}

// TouchReport returns the touch report from the message. The payload is the
// contact count followed by that many contacts, each a contact ID, the position
// as two big-endian int32s and the flag byte.
func (m *HIDRPCMessage) TouchReport() (HIDRPCTouchReport, error) {
	if m.t != HIDRPCTypeTouchReport {
		return HIDRPCTouchReport{}, fmt.Errorf("invalid message type: %d", m.t)
	}
	if len(m.d) < 1 {
		return HIDRPCTouchReport{}, fmt.Errorf("invalid touch payload length: %d", len(m.d))
	}

	count := int(m.d[0])
	if count > HIDRPCMaxTouchContacts {
		return HIDRPCTouchReport{}, fmt.Errorf("too many touch contacts: %d", count)
	}
	if len(m.d) != 1+count*10 {
		return HIDRPCTouchReport{}, fmt.Errorf("invalid touch payload length: %d for %d contacts", len(m.d), count)
	}

	contacts := make([]HIDRPCTouchContact, 0, count)
	for i := 0; i < count; i++ {
		offset := 1 + i*10
		contacts = append(contacts, HIDRPCTouchContact{
			ID:    m.d[offset],
			X:     hidRPCInt(m.d[offset+1 : offset+5]),
			Y:     hidRPCInt(m.d[offset+5 : offset+9]),
			Flags: m.d[offset+9],
		})
	}

	return HIDRPCTouchReport{Contacts: contacts}, nil
}

type HIDRPCKeyboardMacroState struct {
	State   bool
	IsPaste bool
}

// KeyboardMacroState returns the keyboard macro state report from the message.
func (m *HIDRPCMessage) KeyboardMacroState() (HIDRPCKeyboardMacroState, error) {
	if m.t != HIDRPCTypeKeyboardMacroState {
		return HIDRPCKeyboardMacroState{}, fmt.Errorf("invalid message type: %d", m.t)
	}
	if len(m.d) != 2 {
		return HIDRPCKeyboardMacroState{}, fmt.Errorf("invalid macro state payload length: %d", len(m.d))
	}

	return HIDRPCKeyboardMacroState{
		State:   m.d[0] == uint8(1),
		IsPaste: m.d[1] == uint8(1),
	}, nil
}
