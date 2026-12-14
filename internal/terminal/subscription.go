package terminal

// Viewer lifetime on top of Attach/Detach: a viewer that goes away must always
// release its queue slot exactly once, whatever order the transport closes in.

import "sync"

// SerialSubscription couples a viewer with the port.
type SerialSubscription struct {
	port *SerialPort

	mu     sync.Mutex
	id     int
	closed bool
}

// Subscribe returns a subscription bound to the port.
func (p *SerialPort) Subscribe() *SerialSubscription {
	return &SerialSubscription{port: p}
}

// Attach registers the viewer and returns the channel carrying device output.
// It reports false once the subscription has been released.
func (s *SerialSubscription) Attach() (<-chan []byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil, false
	}

	id, ch := s.port.Attach()
	s.id = id
	return ch, true
}

// Detach releases the viewer. Safe to call when it was never attached and safe
// to call more than once.
func (s *SerialSubscription) Detach() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return
	}
	s.closed = true

	if s.id != 0 {
		s.port.Detach(s.id)
		s.id = 0
	}
}

// WriteClientData forwards client input to the device, dropping resize payloads.
// It is a no-op while the device is closed, so a viewer can never reopen the
// serial line behind the user's back.
func (s *SerialSubscription) WriteClientData(isString bool, data []byte) error {
	if isString {
		if _, ok := ParseSize(data); ok {
			return nil
		}
	}
	if !s.port.IsOpen() {
		return nil
	}
	_, err := s.port.Write(data)
	return err
}
