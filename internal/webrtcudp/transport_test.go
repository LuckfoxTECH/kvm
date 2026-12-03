package webrtcudp

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/rtp"
	"github.com/pion/stun/v3"
	"github.com/pion/webrtc/v4"
	"github.com/stretchr/testify/require"
)

var loopback4 = net.IPv4(127, 0, 0, 1)

func TestDynamicUsesEphemeralHostPorts(t *testing.T) {
	transport, err := New(Ports{}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, transport.Close()) })
	first := connectPeers(t, transport, loopback4)
	second := connectPeers(t, transport, loopback4)
	require.NotEqual(t, first.hostPort, second.hostPort)
	first.roundTrip(t, "dynamic first")
	second.roundTrip(t, "dynamic second")
}

func TestSingleSharesPortAcrossPeersAndReconnect(t *testing.T) {
	port, held := reserveUDPPorts(t, 1)
	closeUDPPorts(t, held)
	transport := singleTransport(t, port, loopback4)

	first := connectPeers(t, transport, loopback4)
	second := connectPeers(t, transport, loopback4)
	require.Equal(t, port, first.hostPort)
	require.Equal(t, port, second.hostPort)
	first.roundTrip(t, "first with both peers open")
	second.roundTrip(t, "second with both peers open")
	first.receiveMedia(t)
	second.receiveMedia(t)

	require.NoError(t, first.server.Close())
	require.NoError(t, first.client.Close())
	second.roundTrip(t, "second after first closed")

	reconnected := connectPeers(t, transport, loopback4)
	require.Equal(t, port, reconnected.hostPort)
	reconnected.roundTrip(t, "reconnected")
	second.roundTrip(t, "second after reconnect")
}

func TestSingleDualStack(t *testing.T) {
	// Pion v4.0.10 does not gather ::1 or link-local IPv6 host candidates
	// in query-only mode. A non-link-local IPv6 address is needed here.
	addrs, err := net.InterfaceAddrs()
	require.NoError(t, err)
	for _, addr := range addrs {
		ipnet, ok := addr.(*net.IPNet)
		if !ok || ipnet.IP.To4() != nil || !ipnet.IP.IsGlobalUnicast() {
			continue
		}
		conn, err := net.ListenUDP("udp6", &net.UDPAddr{IP: ipnet.IP})
		if err != nil {
			continue
		}
		port := uint16(conn.LocalAddr().(*net.UDPAddr).Port)
		ip4Conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loopback4, Port: int(port)})
		require.NoError(t, conn.Close())
		require.NoError(t, err)
		require.NoError(t, ip4Conn.Close())
		transport, err := newTransport(Ports{port, port}, nil,
			ice.UDPMuxFromPortWithLoopback(),
			ice.UDPMuxFromPortWithIPFilter(func(ip net.IP) bool {
				return loopback4.Equal(ip) || ipnet.IP.Equal(ip)
			}))
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, transport.Close()) })
		ipv4 := connectPeers(t, transport, loopback4)
		ipv6 := connectPeers(t, transport, ipnet.IP)
		require.Equal(t, port, ipv4.hostPort)
		require.Equal(t, port, ipv6.hostPort)
		ipv4.roundTrip(t, "IPv4")
		ipv6.roundTrip(t, "IPv6")
		return
	}
	t.Skip("no bindable global or unique-local IPv6 address")
}

func TestSinglePortConflictAndShutdown(t *testing.T) {
	port, held := reserveUDPPorts(t, 1)
	defer closeUDPPorts(t, held)
	opts := []ice.UDPMuxFromPortOption{
		ice.UDPMuxFromPortWithLoopback(),
		ice.UDPMuxFromPortWithIPFilter(loopback4.Equal),
	}
	transport, err := newTransport(Ports{port, port}, nil, opts...)
	require.Nil(t, transport)
	require.ErrorContains(t, err, "bind WebRTC UDP port")

	closeUDPPorts(t, held)
	transport = singleTransport(t, port, loopback4)
	require.NoError(t, transport.Close())
	rebound, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loopback4, Port: int(port)})
	require.NoError(t, err, "shutdown must release the port")
	require.NoError(t, rebound.Close())
}

func TestSingleWithoutEligibleAddresses(t *testing.T) {
	transport, err := newTransport(Ports{50000, 50000}, nil,
		ice.UDPMuxFromPortWithIPFilter(func(net.IP) bool { return false }))
	require.Nil(t, transport)
	require.ErrorIs(t, err, ErrNoListenAddresses)
}

func TestRangeConstrainsHostCandidates(t *testing.T) {
	min, held := reserveUDPPorts(t, 4)
	closeUDPPorts(t, held)
	max := min + 3
	transport, err := New(Ports{min, max}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, transport.Close()) })

	first := connectPeers(t, transport, loopback4)
	second := connectPeers(t, transport, loopback4)
	for _, peer := range []*peerPair{first, second} {
		require.GreaterOrEqual(t, peer.hostPort, min)
		require.LessOrEqual(t, peer.hostPort, max)
		peer.roundTrip(t, "ranged peer")
	}
	require.NotEqual(t, first.hostPort, second.hostPort)
	require.NoError(t, first.server.Close())
	require.NoError(t, first.client.Close())
	reconnected := connectPeers(t, transport, loopback4)
	require.GreaterOrEqual(t, reconnected.hostPort, min)
	require.LessOrEqual(t, reconnected.hostPort, max)
	reconnected.roundTrip(t, "ranged reconnect")
	second.roundTrip(t, "ranged survivor")
}

func TestRangeExhaustionDoesNotFallBack(t *testing.T) {
	min, held := reserveUDPPorts(t, 2)
	defer closeUDPPorts(t, held)
	transport, err := New(Ports{min, min + 1}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, transport.Close()) })

	peer := newLocalPeer(t, transport.SettingEngine(), loopback4)
	_, err = peer.CreateDataChannel("test", nil)
	require.NoError(t, err)
	offer, err := peer.CreateOffer(nil)
	require.NoError(t, err)
	require.Empty(t, gatheredCandidates(t, gather(t, peer, offer)),
		"with every configured UDP port occupied Pion must not use another port")

	closeUDPPorts(t, held)
	reconnected := connectPeers(t, transport, loopback4)
	require.Contains(t, []uint16{min, min + 1}, reconnected.hostPort)
	reconnected.roundTrip(t, "range available again")
}

func TestPinnedPionHostAndSTUNPorts(t *testing.T) {
	stunServer, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loopback4})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, stunServer.Close()) })
	go func() {
		var buf [1024]byte
		for {
			n, from, err := stunServer.ReadFromUDP(buf[:])
			if err != nil {
				return
			}
			request := stun.Message{Raw: buf[:n]}
			if request.Decode() != nil || request.Type != stun.BindingRequest {
				continue
			}
			// No NAT: return the real local address and port.
			reply := stun.MustBuild(stun.BindingSuccess, stun.NewTransactionIDSetter(request.TransactionID),
				stun.XORMappedAddress{IP: from.IP, Port: from.Port})
			_, _ = stunServer.WriteToUDP(reply.Raw, from)
		}
	}()
	server := webrtc.ICEServer{URLs: []string{"stun:" + stunServer.LocalAddr().String()}}
	for _, mode := range []Mode{Dynamic, Single, Range} {
		t.Run(string(mode), func(t *testing.T) {
			min, held := reserveUDPPorts(t, 4)
			closeUDPPorts(t, held)
			var transport *Transport
			switch mode {
			case Single:
				transport = singleTransport(t, min, loopback4)
			case Dynamic, Range:
				ports := Ports{}
				if mode == Range {
					ports = Ports{min, min + 3}
				}
				var err error
				transport, err = New(ports, nil)
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, transport.Close()) })
			}
			peer := newLocalPeer(t, transport.SettingEngine(), loopback4, server)
			_, err := peer.CreateDataChannel("test", nil)
			require.NoError(t, err)
			offer, err := peer.CreateOffer(nil)
			require.NoError(t, err)

			var host, srflx int
			for _, c := range gatheredCandidates(t, gather(t, peer, offer)) {
				switch c.Type() {
				case ice.CandidateTypeHost:
					host = c.Port()
				case ice.CandidateTypeServerReflexive:
					srflx = c.Port()
					require.Equal(t, c.Port(), c.RelatedAddress().Port)
				}
			}
			require.Positive(t, host)
			require.Positive(t, srflx, "the configured STUN server must still be used")
			switch mode {
			case Single:
				require.Equal(t, int(min), host)
				// SetICEUDPMux in WebRTC v4.0.16 only muxes host ICE.
				require.NotEqual(t, host, srflx)
			case Range:
				for _, port := range []int{host, srflx} {
					require.GreaterOrEqual(t, port, int(min))
					require.LessOrEqual(t, port, int(min)+3)
				}
			}
		})
	}
}

func singleTransport(t *testing.T, port uint16, ip net.IP) *Transport {
	t.Helper()
	transport, err := newTransport(Ports{port, port}, nil,
		ice.UDPMuxFromPortWithLoopback(), ice.UDPMuxFromPortWithIPFilter(ip.Equal))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, transport.Close()) })
	return transport
}

// Reserve a short contiguous range using an OS-chosen base port to avoid
// claiming a fixed development-machine port. Tests release it only as needed.
func reserveUDPPorts(t *testing.T, count int) (uint16, []*net.UDPConn) {
	t.Helper()
	for range 30 {
		first, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loopback4})
		require.NoError(t, err)
		base := first.LocalAddr().(*net.UDPAddr).Port
		sockets := []*net.UDPConn{first}
		for i := 1; i < count && base+i <= 65535; i++ {
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loopback4, Port: base + i})
			if err != nil {
				break
			}
			sockets = append(sockets, conn)
		}
		if len(sockets) == count {
			return uint16(base), sockets
		}
		closeUDPPorts(t, sockets)
	}
	t.Fatal("could not reserve contiguous loopback UDP ports")
	return 0, nil
}

func closeUDPPorts(t *testing.T, sockets []*net.UDPConn) {
	t.Helper()
	for i, conn := range sockets {
		if conn != nil {
			require.NoError(t, conn.Close())
			sockets[i] = nil
		}
	}
}

func newLocalPeer(t *testing.T, setting webrtc.SettingEngine, ip net.IP, servers ...webrtc.ICEServer) *webrtc.PeerConnection {
	t.Helper()
	kind := webrtc.NetworkTypeUDP4
	if ip.To4() == nil {
		kind = webrtc.NetworkTypeUDP6
	}
	setting.SetNetworkTypes([]webrtc.NetworkType{kind})
	setting.SetIncludeLoopbackCandidate(true)
	setting.SetIPFilter(ip.Equal)
	setting.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	peer, err := webrtc.NewAPI(webrtc.WithSettingEngine(setting)).NewPeerConnection(webrtc.Configuration{
		ICEServers: servers,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, peer.Close()) })
	return peer
}

func gather(t *testing.T, pc *webrtc.PeerConnection, sd webrtc.SessionDescription) webrtc.SessionDescription {
	t.Helper()
	done := webrtc.GatheringCompletePromise(pc)
	require.NoError(t, pc.SetLocalDescription(sd))
	await(t, done, "ICE gathering")
	return *pc.LocalDescription()
}

func gatheredCandidates(t *testing.T, sd webrtc.SessionDescription) []ice.Candidate {
	t.Helper()
	var candidates []ice.Candidate
	for _, line := range strings.Split(sd.SDP, "\r\n") {
		if value, ok := strings.CutPrefix(line, "a=candidate:"); ok {
			candidate, err := ice.UnmarshalCandidate(value)
			require.NoError(t, err)
			candidates = append(candidates, candidate)
		}
	}
	return candidates
}

type peerPair struct {
	server, client *webrtc.PeerConnection
	channel        *webrtc.DataChannel
	echo           chan string
	track          *webrtc.TrackLocalStaticRTP
	rtpPayload     chan []byte
	hostPort       uint16
}

func connectPeers(t *testing.T, transport *Transport, ip net.IP) *peerPair {
	t.Helper()
	p := &peerPair{
		server:     newLocalPeer(t, transport.SettingEngine(), ip),
		client:     newLocalPeer(t, webrtc.SettingEngine{}, ip),
		echo:       make(chan string, 1),
		rtpPayload: make(chan []byte, 1),
	}
	p.server.OnDataChannel(func(d *webrtc.DataChannel) {
		d.OnMessage(func(msg webrtc.DataChannelMessage) { _ = d.SendText(string(msg.Data)) })
	})
	var err error
	p.channel, err = p.client.CreateDataChannel("test", nil)
	require.NoError(t, err)
	p.channel.OnMessage(func(msg webrtc.DataChannelMessage) { p.echo <- string(msg.Data) })
	open := make(chan struct{})
	p.channel.OnOpen(func() { close(open) })

	_, err = p.client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo,
		webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	require.NoError(t, err)
	p.track, err = webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264}, "video", "test")
	require.NoError(t, err)
	_, err = p.server.AddTrack(p.track)
	require.NoError(t, err)
	p.client.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if packet, _, err := track.ReadRTP(); err == nil {
			p.rtpPayload <- packet.Payload
		}
	})

	offer, err := p.client.CreateOffer(nil)
	require.NoError(t, err)
	require.NoError(t, p.server.SetRemoteDescription(gather(t, p.client, offer)))
	answer, err := p.server.CreateAnswer(nil)
	require.NoError(t, err)
	description := gather(t, p.server, answer)
	candidates := gatheredCandidates(t, description)
	require.NotEmpty(t, candidates)
	for _, candidate := range candidates {
		require.Equal(t, ice.CandidateTypeHost, candidate.Type())
		require.False(t, candidate.NetworkType().IsTCP())
		require.Positive(t, candidate.Port())
		if ports := transport.Ports(); ports.Mode() != Dynamic {
			require.GreaterOrEqual(t, candidate.Port(), int(ports.Min))
			require.LessOrEqual(t, candidate.Port(), int(ports.Max))
		}
	}

	require.NoError(t, p.client.SetRemoteDescription(description))
	await(t, open, "DTLS/SCTP data channel open")
	pair, err := p.client.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	require.NoError(t, err)
	require.NotNil(t, pair)
	require.Equal(t, webrtc.ICECandidateTypeHost, pair.Remote.Typ)
	require.Equal(t, webrtc.ICEProtocolUDP, pair.Remote.Protocol)
	require.True(t, ip.Equal(net.ParseIP(pair.Remote.Address)))
	p.hostPort = pair.Remote.Port
	return p
}

func (p *peerPair) roundTrip(t *testing.T, text string) {
	t.Helper()
	require.NoError(t, p.channel.SendText(text))
	require.Equal(t, text, await(t, p.echo, "data channel echo"))
}

func (p *peerPair) receiveMedia(t *testing.T) {
	t.Helper()
	payload := []byte{0x65, 0x88, 0x84}
	require.NoError(t, p.track.WriteRTP(&rtp.Packet{
		Header:  rtp.Header{Version: 2, SequenceNumber: 1, Timestamp: 90000, Marker: true},
		Payload: payload,
	}))
	require.Equal(t, payload, await(t, p.rtpPayload, "SRTP video payload"))
}

func await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(8 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}
