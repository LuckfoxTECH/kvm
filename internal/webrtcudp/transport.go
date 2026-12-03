// Package webrtcudp configures the device-side WebRTC ICE UDP transport.
package webrtcudp

import (
	"errors"
	"fmt"
	"net"

	"github.com/pion/ice/v4"
	"github.com/pion/logging"
	"github.com/pion/webrtc/v4"
)

type Mode string

const (
	Dynamic Mode = "dynamic"
	Single  Mode = "single"
	Range   Mode = "range"
)

// Ports is a startup snapshot of the two UDP port settings.
type Ports struct {
	Min, Max uint16
}

func (p Ports) Validate() error {
	switch {
	case p.Min == 0 && p.Max == 0:
		return nil
	case p.Min == 0 || p.Max == 0:
		return fmt.Errorf("invalid WebRTC UDP port range: set both webrtc_udp_port_min and webrtc_udp_port_max (got %d/%d), or leave both at 0", p.Min, p.Max)
	case p.Min > p.Max:
		return fmt.Errorf("invalid WebRTC UDP port range: min %d > max %d", p.Min, p.Max)
	default:
		return nil
	}
}

// Mode must be used on a validated pair.
func (p Ports) Mode() Mode {
	switch {
	case p.Min == 0:
		return Dynamic
	case p.Min == p.Max:
		return Single
	default:
		return Range
	}
}

// ErrNoListenAddresses indicates that the host may still be waiting for an IP
// address. Unlike a bind error, it can be retried after the network comes up.
var ErrNoListenAddresses = errors.New("no eligible WebRTC UDP listen addresses")

// Transport is created once, before accepting offers. The per-peer setting
// engines use the same mux; a peer closing must not close the shared sockets.
type Transport struct {
	ports  Ports
	engine webrtc.SettingEngine
	mux    ice.UDPMux
}

func New(ports Ports, factory logging.LoggerFactory) (*Transport, error) {
	return newTransport(ports, factory)
}

func newTransport(ports Ports, factory logging.LoggerFactory, options ...ice.UDPMuxFromPortOption) (*Transport, error) {
	if err := ports.Validate(); err != nil {
		return nil, err
	}

	t := &Transport{ports: ports, engine: webrtc.SettingEngine{LoggerFactory: factory}}
	t.engine.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6})
	switch ports.Mode() {
	case Range:
		if err := t.engine.SetEphemeralUDPPortRange(ports.Min, ports.Max); err != nil {
			return nil, fmt.Errorf("configure WebRTC UDP port range %d-%d: %w", ports.Min, ports.Max, err)
		}
	case Single:
		muxOptions := []ice.UDPMuxFromPortOption{
			// Pion does not advertise IPv6 link-local host candidates in its
			// default mDNS query-only mode. Do not bind unadvertised addresses.
			ice.UDPMuxFromPortWithIPFilter(func(ip net.IP) bool {
				return ip.To4() != nil || (!ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast())
			}),
		}
		if factory != nil {
			muxOptions = append(muxOptions, ice.UDPMuxFromPortWithLogger(factory.NewLogger("ice-udp-mux")))
		}
		mux, err := ice.NewMultiUDPMuxFromPort(int(ports.Min), append(muxOptions, options...)...)
		if err != nil {
			// Pion closes any partially created listeners. Do not include
			// interface addresses in startup diagnostics.
			var opErr *net.OpError
			if errors.As(err, &opErr) {
				err = opErr.Err
			}
			return nil, fmt.Errorf("bind WebRTC UDP port %d: %w", ports.Min, err)
		}
		if len(mux.GetListenAddresses()) == 0 {
			_ = mux.Close()
			return nil, fmt.Errorf("bind WebRTC UDP port %d: %w", ports.Min, ErrNoListenAddresses)
		}
		t.mux = mux
		t.engine.SetICEUDPMux(mux)
	}

	return t, nil
}

func (t *Transport) Ports() Ports {
	return t.ports
}

func (t *Transport) SettingEngine() webrtc.SettingEngine {
	return t.engine
}

// Close releases the shared sockets at process shutdown.
func (t *Transport) Close() error {
	if t.mux != nil {
		return t.mux.Close()
	}
	return nil
}
