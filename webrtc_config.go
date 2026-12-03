package kvm

import (
	"encoding/json"
	"errors"

	"kvm/internal/webrtcudp"
)

var errInvalidWebRTCUDPPort = errors.New("invalid WebRTC UDP port: webrtc_udp_port_min and webrtc_udp_port_max must be integers from 0 to 65535")

// Unlike a bare uint16, this rejects explicit JSON null as well as overflow
// and other non-integer values. Omitted fields still default to zero.
type webRTCUDPPort uint16

func (p *webRTCUDPPort) UnmarshalJSON(raw []byte) error {
	var value *uint16
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return errInvalidWebRTCUDPPort
	}
	*p = webRTCUDPPort(*value)
	return nil
}

// Embedded in Config so these are optional top-level fields in the existing
// config file and in the raw JSON editor.
type webRTCUDPConfig struct {
	WebRTCUDPPortMin webRTCUDPPort `json:"webrtc_udp_port_min,omitempty"`
	WebRTCUDPPortMax webRTCUDPPort `json:"webrtc_udp_port_max,omitempty"`
}

func (c webRTCUDPConfig) webRTCUDPPorts() webrtcudp.Ports {
	return webrtcudp.Ports{Min: uint16(c.WebRTCUDPPortMin), Max: uint16(c.WebRTCUDPPortMax)}
}
