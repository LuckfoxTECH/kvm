package usbgadget

import "fmt"

// HIDRPCMessageType is the type of the HID RPC message
type HIDRPCMessageType byte

const (
	HIDRPCTypeHandshake                 HIDRPCMessageType = 0x01
	HIDRPCTypeKeyboardReport            HIDRPCMessageType = 0x02
	HIDRPCTypePointerReport             HIDRPCMessageType = 0x03
	HIDRPCTypeWheelReport               HIDRPCMessageType = 0x04
	HIDRPCTypeKeypressReport            HIDRPCMessageType = 0x05
	HIDRPCTypeKeypressKeepAliveReport   HIDRPCMessageType = 0x09
	HIDRPCTypePenReport                 HIDRPCMessageType = 0x0A
	HIDRPCTypeTouchReport               HIDRPCMessageType = 0x0B
	HIDRPCTypeMouseReport               HIDRPCMessageType = 0x06
	HIDRPCTypeKeyboardMacroReport       HIDRPCMessageType = 0x07
	HIDRPCTypeCancelKeyboardMacroReport HIDRPCMessageType = 0x08
	HIDRPCTypeKeyboardLedState          HIDRPCMessageType = 0x32
	HIDRPCTypeKeydownState              HIDRPCMessageType = 0x33
	HIDRPCTypeKeyboardMacroState        HIDRPCMessageType = 0x34
)

const (
	// HIDRPCVersion is the HID RPC wire protocol version. It is exchanged in the
	// handshake and must match on both sides; the payload layouts of 0x01 and
	// 0x02 are not compatible. 0x01 was the pre-rewrite layout removed in
	// b1090c9.
	HIDRPCVersion byte = 0x02
)

// HIDRPCQueueIndex returns the index of the queue to which the message should be enqueued.
func HIDRPCQueueIndex(messageType HIDRPCMessageType) int {
	switch messageType {
	case HIDRPCTypeHandshake:
		return 0
	case HIDRPCTypeKeyboardReport, HIDRPCTypeKeypressReport, HIDRPCTypeKeypressKeepAliveReport, HIDRPCTypeKeyboardMacroReport, HIDRPCTypeKeyboardLedState, HIDRPCTypeKeydownState, HIDRPCTypeKeyboardMacroState:
		return 1
	case HIDRPCTypePointerReport, HIDRPCTypeMouseReport, HIDRPCTypeWheelReport, HIDRPCTypePenReport, HIDRPCTypeTouchReport:
		return 2
	// we don't want to block the queue for this message
	case HIDRPCTypeCancelKeyboardMacroReport:
		return 3
	default:
		return 3
	}
}

// UnmarshalHIDRPCMessage unmarshals the HID RPC message from the data.
func UnmarshalHIDRPCMessage(data []byte, message *HIDRPCMessage) error {
	l := len(data)
	if l < 1 {
		return fmt.Errorf("invalid data length: %d", l)
	}

	message.t = HIDRPCMessageType(data[0])
	message.d = data[1:]
	return nil
}

// MarshalHIDRPCMessage marshals the HID RPC message to the data.
func MarshalHIDRPCMessage(message *HIDRPCMessage) ([]byte, error) {
	if message.t == 0 {
		return nil, fmt.Errorf("invalid message type: %d", message.t)
	}

	data := make([]byte, len(message.d)+1)
	data[0] = byte(message.t)
	copy(data[1:], message.d)

	return data, nil
}

// NewHIDRPCHandshakeMessage creates a new handshake message.
func NewHIDRPCHandshakeMessage() *HIDRPCMessage {
	return &HIDRPCMessage{
		t: HIDRPCTypeHandshake,
		d: []byte{HIDRPCVersion},
	}
}

// NewHIDRPCKeyboardReportMessage creates a new keyboard report message.
func NewHIDRPCKeyboardReportMessage(keys []byte, modifier uint8) *HIDRPCMessage {
	return &HIDRPCMessage{
		t: HIDRPCTypeKeyboardReport,
		d: append([]byte{modifier}, keys...),
	}
}

// NewHIDRPCKeyboardLedMessage creates a new keyboard LED message.
func NewHIDRPCKeyboardLedMessage(state KeyboardState) *HIDRPCMessage {
	return &HIDRPCMessage{
		t: HIDRPCTypeKeyboardLedState,
		d: []byte{state.Byte()},
	}
}

// NewHIDRPCKeydownStateMessage creates a new keydown state message.
func NewHIDRPCKeydownStateMessage(state KeysDownState) *HIDRPCMessage {
	data := make([]byte, len(state.Keys)+1)
	data[0] = state.Modifier
	copy(data[1:], state.Keys[:])

	return &HIDRPCMessage{
		t: HIDRPCTypeKeydownState,
		d: data,
	}
}

// NewHIDRPCKeyboardMacroStateMessage creates a new keyboard macro state message.
func NewHIDRPCKeyboardMacroStateMessage(state bool, isPaste bool) *HIDRPCMessage {
	data := make([]byte, 2)
	if state {
		data[0] = 1
	}
	if isPaste {
		data[1] = 1
	}

	return &HIDRPCMessage{
		t: HIDRPCTypeKeyboardMacroState,
		d: data,
	}
}
