package terminal

// Resize payload shared by both terminal UIs (the developer-mode shell and the
// serial console). It carries no input and must never reach the shell or the
// serial device.

import (
	"bytes"
	"encoding/json"
)

// Size is the resize payload both terminal UIs send.
type Size struct {
	Rows int `json:"rows"`
	Cols int `json:"cols"`
}

// ParseSize reports whether data is a JSON terminal-size payload and returns it.
func ParseSize(data []byte) (Size, bool) {
	maybeJSON := bytes.TrimSpace(data)
	if len(maybeJSON) <= 1 || maybeJSON[0] != '{' || maybeJSON[len(maybeJSON)-1] != '}' {
		return Size{}, false
	}
	var size Size
	if err := json.Unmarshal(maybeJSON, &size); err != nil {
		return Size{}, false
	}
	return size, true
}
