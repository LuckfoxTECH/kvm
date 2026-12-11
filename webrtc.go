package kvm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"kvm/internal/mcp"
	"kvm/internal/usbgadget"
	"kvm/internal/webrtcudp"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gin-gonic/gin"
	"github.com/pion/webrtc/v4"
	"github.com/rs/zerolog"
)

type Session struct {
	peerConnection *webrtc.PeerConnection
	authSession    string
	authRevoked    <-chan struct{}
	VideoTrack     *webrtc.TrackLocalStaticSample
	AudioTrack     *webrtc.TrackLocalStaticRTP
	//AudioTrack               *webrtc.TrackLocalStaticSample
	ControlChannel           *webrtc.DataChannel
	RPCChannel               *webrtc.DataChannel
	DiskChannel              *webrtc.DataChannel
	HidChannel               *webrtc.DataChannel
	shouldUmountVirtualMedia bool

	// hidRPCAvailable is set once the client completes the HID RPC handshake.
	hidRPCAvailable bool
	hidQueue        []chan hidQueueMessage

	// keysDownStateQueue carries device-truth keyboard state to the client.
	keysDownStateQueue chan usbgadget.KeysDownState

	// keep-alive jitter tracking (see handleHidRPCKeypressKeepAlive)
	keepAliveJitterLock      sync.Mutex
	lastKeepAliveArrivalTime time.Time
	lastTimerResetTime       time.Time
	keepAliveActive          bool

	macroLock sync.Mutex
	macroTask *hidMacroTask

	done      chan struct{}
	closeOnce sync.Once
}

// closeSignals releases the HID worker goroutines. Called on every terminal ICE
// state so a closed session does not leak one goroutine per HID queue.
func (s *Session) closeSignals() {
	s.closeOnce.Do(func() {
		close(s.done)
		s.cancelHidMacro()
	})
}

type hidMacroTask struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// Register at admission so cancellation also reaches a macro still in the queue.
func (s *Session) newHidMacro() *hidMacroTask {
	s.macroLock.Lock()
	defer s.macroLock.Unlock()
	if s.macroTask != nil {
		s.macroTask.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	task := &hidMacroTask{ctx: ctx, cancel: cancel}
	s.macroTask = task
	if s.isClosed() {
		cancel()
	}
	return task
}

func (s *Session) cancelHidMacro() {
	s.macroLock.Lock()
	defer s.macroLock.Unlock()
	if s.macroTask != nil {
		s.macroTask.cancel()
	}
}

func (s *Session) finishHidMacro(task *hidMacroTask) {
	task.cancel()
	s.macroLock.Lock()
	defer s.macroLock.Unlock()
	if s.macroTask == task {
		s.macroTask = nil
	}
}

func (s *Session) isClosed() bool {
	select {
	case <-s.done:
		return true
	case <-s.authRevoked:
		return true
	default:
		return false
	}
}

const (
	hidQueueCount = 4
	hidQueueSize  = 256
)

// initHidQueues creates one ordered worker queue per HID traffic class (see
// usbgadget.HIDRPCQueueIndex) and starts a worker goroutine for each.
func (s *Session) initHidQueues() {
	s.hidQueue = make([]chan hidQueueMessage, 0, hidQueueCount)
	for i := 0; i < hidQueueCount; i++ {
		s.hidQueue = append(s.hidQueue, make(chan hidQueueMessage, hidQueueSize))
	}
	for _, queue := range s.hidQueue {
		go s.handleHidQueue(queue)
	}

	s.keysDownStateQueue = make(chan usbgadget.KeysDownState, hidQueueSize)
	go s.handleKeysDownStateQueue()
}

// handleKeysDownStateQueue pushes keyboard state changes to the client. A single
// worker keeps ordering and drops (instead of blocking) when the client is slow.
func (s *Session) handleKeysDownStateQueue() {
	for {
		select {
		case <-s.done:
			return
		case state := <-s.keysDownStateQueue:
			s.reportHidRPCKeysDownState(state)
		}
	}
}

func (s *Session) enqueueKeysDownState(state usbgadget.KeysDownState) {
	if s == nil || s.isClosed() || s.keysDownStateQueue == nil {
		return
	}

	select {
	case s.keysDownStateQueue <- state:
	case <-s.done:
	default:
		// The client is not draining state updates; dropping the oldest keeps the
		// queue bounded without stalling the USB HID write path.
		select {
		case <-s.keysDownStateQueue:
		default:
		}
		select {
		case s.keysDownStateQueue <- state:
		default:
		}
	}
}

func (s *Session) handleHidQueue(queue <-chan hidQueueMessage) {
	for {
		select {
		case <-s.done:
			return
		case msg := <-queue:
			if s.isClosed() {
				return
			}
			onHidMessage(msg, s)
		}
	}
}

func (s *Session) enqueueHidMessage(queueIndex int, msg hidQueueMessage) bool {
	if s == nil || s.isClosed() {
		return false
	}
	if queueIndex < 0 || queueIndex >= len(s.hidQueue) {
		return false
	}

	queue := s.hidQueue[queueIndex]
	if queue == nil {
		return false
	}

	select {
	case queue <- msg:
		return true
	case <-s.done:
		return false
	}
}

type SessionConfig struct {
	ICEServers  []string
	LocalIP     string
	authSession string
	ws          *websocket.Conn
	Logger      *zerolog.Logger
}

const DefaultSTUN = "stun:stun.l.google.com:19302"

func buildICEServers() []webrtc.ICEServer {
	if config == nil {
		LoadConfig()
	}

	stunURL := config.STUN
	if stunURL == "" {
		stunURL = DefaultSTUN
	}

	servers := []webrtc.ICEServer{{URLs: []string{stunURL}}}
	for _, turnServer := range config.TurnServers {
		if turnServer.URL == "" {
			continue
		}
		servers = append(servers, webrtc.ICEServer{
			URLs:       []string{turnServer.URL},
			Username:   turnServer.Username,
			Credential: turnServer.Credential,
		})
	}

	return servers
}

func (s *Session) ExchangeOffer(offerStr string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(offerStr)
	if err != nil {
		return "", err
	}
	offer := webrtc.SessionDescription{}
	err = json.Unmarshal(b, &offer)
	if err != nil {
		return "", err
	}
	// Set the remote SessionDescription
	if err = s.peerConnection.SetRemoteDescription(offer); err != nil {
		return "", err
	}

	// Create answer
	answer, err := s.peerConnection.CreateAnswer(nil)
	if err != nil {
		return "", err
	}

	// Sets the LocalDescription, and starts our UDP listeners
	if err = s.peerConnection.SetLocalDescription(answer); err != nil {
		return "", err
	}

	localDescription, err := json.Marshal(s.peerConnection.LocalDescription())
	if err != nil {
		return "", err
	}

	return base64.StdEncoding.EncodeToString(localDescription), nil
}

// Assigned once by Main, before publishing the signaling handlers.
var webRTCUDPTransport *webrtcudp.Transport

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

func newSession(sessionConfig SessionConfig) (*Session, error) {
	configLock.Lock()
	revoked, authorized := authn.LocalSessionRevocation(sessionConfig.authSession)
	configLock.Unlock()
	if !authorized {
		return nil, errors.New("local authentication session expired")
	}

	var scopedLogger *zerolog.Logger
	if sessionConfig.Logger != nil {
		l := sessionConfig.Logger.With().Str("component", "webrtc").Logger()
		scopedLogger = &l
	} else {
		scopedLogger = webrtcLogger
	}

	// The shared transport owns the UDP sockets and the port policy. Each session
	// takes a copy so the address mapping below only applies to this session.
	settingEngine := webRTCUDPTransport.SettingEngine()

	// When the browser reached the device through another IPv4 address (NAT that forwards the same UDP
	// port), advertise the host candidates with that address while still listening on the interface
	// address. This only applies to the session that came in through that address; direct access to
	// the device's own address is unchanged. (pion/webrtc v4.0 has no ICEAddressRewriteRules, so the
	// 1:1 address mapping is used.)
	if externalIP := net.ParseIP(sessionConfig.LocalIP); externalIP != nil && externalIP.To4() != nil {
		settingEngine.SetNAT1To1IPs([]string{externalIP.String()}, webrtc.ICECandidateTypeHost)
		scopedLogger.Info().Str("externalIP", externalIP.String()).Msg("advertising the browser-facing address for this session")
	}

	iceServers := buildICEServers()

	api := webrtc.NewAPI(webrtc.WithSettingEngine(settingEngine))
	peerConnection, err := api.NewPeerConnection(webrtc.Configuration{
		ICEServers: iceServers,
	})
	if err != nil {
		return nil, err
	}
	session := &Session{
		peerConnection: peerConnection,
		authSession:    sessionConfig.authSession,
		authRevoked:    revoked,
		done:           make(chan struct{}),
	}
	session.initHidQueues()

	peerConnection.OnDataChannel(func(d *webrtc.DataChannel) {
		if session.isClosed() {
			_ = d.Close()
			return
		}
		scopedLogger.Info().Str("label", d.Label()).Uint16("id", *d.ID()).Msg("New DataChannel")
		switch d.Label() {
		case "hidrpc":
			session.HidChannel = d
			d.OnMessage(getOnHidMessageHandler(session, scopedLogger, "hidrpc"))
			d.OnClose(session.cancelHidMacro)
		// the two unreliable channels are inbound only; nothing is sent on them
		case "hidrpc-unreliable-ordered":
			d.OnMessage(getOnHidMessageHandler(session, scopedLogger, "hidrpc-unreliable-ordered"))
		case "hidrpc-unreliable-nonordered":
			d.OnMessage(getOnHidMessageHandler(session, scopedLogger, "hidrpc-unreliable-nonordered"))
		case "rpc":
			session.RPCChannel = d
			d.OnMessage(func(msg webrtc.DataChannelMessage) {
				go onRPCMessage(msg, session)
			})
			triggerOTAStateUpdate()
			triggerVideoStateUpdate()
			triggerUSBStateUpdate()
		case "disk":
			session.DiskChannel = d
			d.OnMessage(onDiskMessage)
		case "terminal":
			// The KVM terminal is a root shell on the device. Developer mode is the
			// gate, and it is checked here as well so a client that never asked the
			// UI cannot open one behind its back. The serial channel below is the
			// attached machine's console, not this device, so it stays open.
			if !devModeEnabled() {
				scopedLogger.Warn().Msg("Rejected terminal data channel: developer mode is disabled")
				_ = d.Close()
				break
			}
			handleDevTerminalChannel(d)
		case "serial":
			handleSerialChannel(d)
		default:
			if strings.HasPrefix(d.Label(), uploadIdPrefix) {
				go handleUploadChannel(d)
			}
		}
	})

	if streamEncodecType == "hevc" {
		session.VideoTrack, err = webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH265}, "video", "kvm")
	} else {
		session.VideoTrack, err = webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264}, "video", "kvm")
	}
	if err != nil {
		return nil, err
	}

	session.AudioTrack, err = webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus}, "audio", "kvm")
	if err != nil {
		return nil, err
	}

	rtpSender, err := peerConnection.AddTrack(session.VideoTrack)
	if err != nil {
		return nil, err
	}

	audioRtpSender, err := peerConnection.AddTrack(session.AudioTrack)
	if err != nil {
		return nil, err
	}

	// Read incoming RTCP packets
	// Before these packets are returned they are processed by interceptors. For things
	// like NACK this needs to be called.
	go func() {
		rtcpBuf := make([]byte, 1500)
		for {
			if _, _, rtcpErr := rtpSender.Read(rtcpBuf); rtcpErr != nil {
				return
			}
		}
	}()

	go func() {
		audioRtcpBuf := make([]byte, 1500)
		for {
			if _, _, rtcpErr := audioRtpSender.Read(audioRtcpBuf); rtcpErr != nil {
				return
			}
		}
	}()

	var isConnected bool

	peerConnection.OnICECandidate(func(candidate *webrtc.ICECandidate) {
		scopedLogger.Info().Interface("candidate", candidate).Msg("WebRTC peerConnection has a new ICE candidate")
		if candidate != nil && sessionConfig.ws != nil {
			err := wsjson.Write(context.Background(), sessionConfig.ws, gin.H{"type": "new-ice-candidate", "data": candidate.ToJSON()})
			if err != nil {
				scopedLogger.Warn().Err(err).Msg("failed to write new-ice-candidate to WebRTC signaling channel")
			}
		}
	})

	peerConnection.OnICEConnectionStateChange(func(connectionState webrtc.ICEConnectionState) {
		scopedLogger.Info().Str("connectionState", connectionState.String()).Msg("ICE Connection State has changed")
		if connectionState == webrtc.ICEConnectionStateConnected {
			if !isConnected {
				isConnected = true
				activeSessions := incrActiveSessions()
				onActiveSessionsChanged()
				setNpuAppStatus()
				if activeSessions == 1 {
					onFirstSessionConnected()
				}
			}
		}
		//state changes on closing browser tab disconnected->failed, we need to manually close it
		if connectionState == webrtc.ICEConnectionStateFailed {
			scopedLogger.Debug().Msg("ICE Connection State is failed, closing peerConnection")
			session.closeSignals()
			_ = peerConnection.Close()
		}
		if connectionState == webrtc.ICEConnectionStateClosed {
			scopedLogger.Debug().Msg("ICE Connection State is closed, unmounting virtual media")
			session.closeSignals()
			// No key-up is coming from this browser. Guarded on the pointer still
			// holding this session so a handover doesn't clear the new one's keys.
			if currentSession.CompareAndSwap(session, nil) {
				_ = rpcKeyboardReport(0, keyboardClearStateKeys)
			}
			if session.shouldUmountVirtualMedia {
				err := unmountImage(false)
				scopedLogger.Warn().Err(err).Msg("unmount image failed on connection close")
			}
			if isConnected {
				isConnected = false
				activeSessions := decrActiveSessions()
				onActiveSessionsChanged()
				if activeSessions == 0 {
					onLastSessionDisconnected()
				}
			}
		}
	})

	select {
	case <-revoked:
		session.closeSignals()
		_ = peerConnection.Close()
		return nil, errors.New("local authentication session expired")
	default:
	}
	go func() {
		select {
		case <-revoked:
			scopedLogger.Info().Msg("Authentication session revoked, closing RTC connection")
			session.closeSignals()
			// The signaling connection retains the old token as well.
			if sessionConfig.ws != nil {
				_ = sessionConfig.ws.CloseNow()
			}
			_ = peerConnection.Close()
		case <-session.done:
		}
	}()
	return session, nil
}

var (
	actionSessions      = 0
	activeSessionsMutex sync.Mutex
)

// incrActiveSessions, decrActiveSessions and getActiveSessions guard the
// active session counter. It is mutated from pion's ICE state-change
// callbacks, which run on per-PeerConnection goroutines, and read from the
// HTTP video broadcaster callbacks, so a bare int is a data race.
func incrActiveSessions() int {
	activeSessionsMutex.Lock()
	defer activeSessionsMutex.Unlock()

	actionSessions++
	return actionSessions
}

func decrActiveSessions() int {
	activeSessionsMutex.Lock()
	defer activeSessionsMutex.Unlock()

	actionSessions--
	return actionSessions
}

func getActiveSessions() int {
	activeSessionsMutex.Lock()
	defer activeSessionsMutex.Unlock()

	return actionSessions
}

func onActiveSessionsChanged() {
	requestDisplayUpdate(true)
}

func onFirstSessionConnected() {
	_ = writeCtrlAction("start_video")
	if config.AudioMode != "disabled" {
		StartNtpAudioServer(handleAudioClient)
	}
}

func onLastSessionDisconnected() {
	// keep the native stream running when HTTP /video/stream subscribers are still watching
	if videoBroadcaster.SubscriberCount() == 0 {
		_ = writeCtrlAction("stop_video")
	}
	StopNtpAudioServer()

	// Release keys still held when the last client goes away, and cancel pending
	// auto-release timers first so a racing timer cannot reintroduce stale state
	// after the clear.
	if gadget != nil {
		gadget.CancelAllAutoReleaseTimers()
		_ = gadget.KeyboardReport(0, make([]uint8, 6))
	}
}

// hidrpc

// hidQueueMessage is the envelope handed to the per-session HID worker queue.
type hidQueueMessage struct {
	webrtc.DataChannelMessage
	channel string
	macro   *hidMacroTask
}

func handleHidRPCMessage(message usbgadget.HIDRPCMessage, session *Session, task *hidMacroTask) {
	var rpcErr error

	switch message.Type() {
	case usbgadget.HIDRPCTypeHandshake:
		if session.HidChannel == nil {
			return
		}
		clientVersion, err := message.Version()
		if err != nil {
			hidRPCLogger.Warn().Err(err).Msg("failed to read handshake version")
			return
		}
		if clientVersion != usbgadget.HIDRPCVersion {
			hidRPCLogger.Warn().
				Uint8("client", clientVersion).
				Uint8("server", usbgadget.HIDRPCVersion).
				Msg("hidrpc protocol version mismatch, closing channel")
			if err := session.HidChannel.Close(); err != nil {
				hidRPCLogger.Warn().Err(err).Msg("failed to close hid channel")
			}
			return
		}
		reply, err := usbgadget.NewHIDRPCHandshakeMessage().Marshal()
		if err != nil {
			hidRPCLogger.Warn().Err(err).Msg("failed to marshal handshake message")
			return
		}
		if err := session.HidChannel.Send(reply); err != nil {
			hidRPCLogger.Warn().Err(err).Msg("failed to send handshake message")
			return
		}
		session.hidRPCAvailable = true
		hidRPCLogger.Info().Uint8("version", clientVersion).Msg("HID RPC handshake completed")
	case usbgadget.HIDRPCTypeKeypressReport, usbgadget.HIDRPCTypeKeyboardReport:
		rpcErr = handleHidRPCKeyboardInput(message, session)
	case usbgadget.HIDRPCTypeKeyboardMacroReport:
		keyboardMacroReport, err := message.KeyboardMacroReport()
		if err != nil {
			hidRPCLogger.Warn().Err(err).Msg("failed to get keyboard macro report")
			return
		}
		if task != nil {
			defer session.finishHidMacro(task)
			rpcErr = rpcExecuteKeyboardMacro(session, task, keyboardMacroReport)
		}
	case usbgadget.HIDRPCTypeCancelKeyboardMacroReport:
		// Cancels are normally intercepted before enqueueing; this is the
		// fallback for a cancel that did reach the worker.
		session.cancelHidMacro()
	case usbgadget.HIDRPCTypeKeypressKeepAliveReport:
		rpcErr = handleHidRPCKeypressKeepAlive(session)
	case usbgadget.HIDRPCTypePointerReport:
		pointerReport, err := message.PointerReport()
		if err != nil {
			hidRPCLogger.Warn().Err(err).Msg("failed to get pointer report")
			return
		}
		rpcErr = rpcAbsMouseReport(pointerReport.X, pointerReport.Y, pointerReport.Button)
	case usbgadget.HIDRPCTypeMouseReport:
		mouseReport, err := message.MouseReport()
		if err != nil {
			hidRPCLogger.Warn().Err(err).Msg("failed to get mouse report")
			return
		}
		rpcErr = rpcRelMouseReport(mouseReport.DX, mouseReport.DY, mouseReport.Button)
	case usbgadget.HIDRPCTypePenReport:
		penReport, err := message.PenReport()
		if err != nil {
			hidRPCLogger.Warn().Err(err).Msg("failed to get pen report")
			return
		}
		rpcErr = rpcPenReport(
			penReport.X, penReport.Y,
			penReport.IsTip(), penReport.IsBarrel(), penReport.IsInRange(),
			penReport.Pressure,
		)
	case usbgadget.HIDRPCTypeTouchReport:
		touchReport, err := message.TouchReport()
		if err != nil {
			hidRPCLogger.Warn().Err(err).Msg("failed to get touch report")
			return
		}
		contacts := make([]usbgadget.TouchContact, 0, len(touchReport.Contacts))
		for _, contact := range touchReport.Contacts {
			contacts = append(contacts, usbgadget.TouchContact{
				ID:      contact.ID,
				X:       contact.X,
				Y:       contact.Y,
				Down:    contact.IsDown(),
				InRange: contact.IsInRange(),
			})
		}
		rpcErr = rpcTouchReport(contacts)
	default:
		hidRPCLogger.Warn().Uint8("type", uint8(message.Type())).Msg("unknown HID RPC message type")
	}

	// Benign HID errors are expected when a function is switched off: the device
	// file is gone by design, so there is nothing to report as a failure.
	if rpcErr != nil && !usbgadget.IsHIDBenignError(rpcErr) {
		hidRPCLogger.Warn().Err(rpcErr).Msg("failed to handle HID RPC message")
	}
}

func onHidMessage(msg hidQueueMessage, session *Session) {
	data := msg.Data

	scopedLogger := hidRPCLogger.With().
		Str("channel", msg.channel).
		Bytes("data", data).
		Logger()
	scopedLogger.Trace().Msg("HID RPC message received")

	if len(data) < 1 {
		scopedLogger.Warn().Int("length", len(data)).Msg("received empty data in HID RPC message handler")
		return
	}

	var message usbgadget.HIDRPCMessage
	if err := usbgadget.UnmarshalHIDRPCMessage(data, &message); err != nil {
		scopedLogger.Warn().Err(err).Msg("failed to unmarshal HID RPC message")
		return
	}

	if scopedLogger.GetLevel() <= zerolog.DebugLevel {
		scopedLogger = scopedLogger.With().Str("descr", message.String()).Logger()
	}

	t := time.Now()
	handleHidRPCMessage(message, session, msg.macro)
	d := time.Since(t)

	if d > 200*time.Millisecond {
		scopedLogger.Warn().Dur("duration", d).Msg("HID RPC message slow")
	} else {
		scopedLogger.Debug().Dur("duration", d).Msg("HID RPC message handled")
	}
}

// getOnHidMessageHandler returns a DataChannel handler that routes messages into
// one of the per-session ordered worker queues instead of spawning a goroutine
// per message. Mouse traffic alone can reach 1000 messages per second, so a
// goroutine per message would dominate the device CPU.
func getOnHidMessageHandler(session *Session, l *zerolog.Logger, channel string) func(msg webrtc.DataChannelMessage) {
	return func(msg webrtc.DataChannelMessage) {
		if len(msg.Data) < 1 {
			l.Warn().Str("channel", channel).Msg("received empty HID RPC message")
			return
		}

		// Cancel before admitting the next message on this channel: the macro
		// worker is busy sleeping, so routing the cancel through the queue would
		// deliver it only after the macro it is meant to stop has already run.
		if usbgadget.HIDRPCMessageType(msg.Data[0]) == usbgadget.HIDRPCTypeCancelKeyboardMacroReport {
			if !session.isClosed() {
				session.cancelHidMacro()
			} else {
				l.Debug().Str("channel", channel).Msg("dropping keyboard macro cancel for closed session")
			}
			return
		}

		queueIndex := usbgadget.HIDRPCQueueIndex(usbgadget.HIDRPCMessageType(msg.Data[0]))
		if queueIndex >= len(session.hidQueue) || queueIndex < 0 {
			l.Warn().Int("queueIndex", queueIndex).Msg("HID RPC queue index out of range, falling back to queue 3")
			queueIndex = 3
		}

		var task *hidMacroTask
		if usbgadget.HIDRPCMessageType(msg.Data[0]) == usbgadget.HIDRPCTypeKeyboardMacroReport {
			var message usbgadget.HIDRPCMessage
			if err := usbgadget.UnmarshalHIDRPCMessage(msg.Data, &message); err != nil {
				return
			}
			if _, err := message.KeyboardMacroReport(); err != nil {
				l.Warn().Err(err).Msg("invalid keyboard macro")
				return
			}
			task = session.newHidMacro()
		}
		if ok := session.enqueueHidMessage(queueIndex, hidQueueMessage{
			DataChannelMessage: msg,
			channel:            channel,
			macro:              task,
		}); !ok {
			if task != nil {
				session.finishHidMacro(task)
			}
			l.Warn().Int("queueIndex", queueIndex).Msg("HID RPC queue unavailable, dropping message")
		}
	}
}

// Keep-alive timing model. The client re-sends a keep-alive every
// expectedRate while a key is held; each valid tick pushes the auto-release
// deadline out. Timing mirrors real typing: the OS auto-repeat delay is 250ms
// on Linux (https://man.archlinux.org/man/kbdrate.8.en) and 1s on Windows
// (HKEY_CURRENT_USER\Control Panel\Accessibility\Keyboard Response\AutoRepeatDelay).
const expectedRate = 50 * time.Millisecond       // expected keepalive interval
const maxLateness = 50 * time.Millisecond        // jitter budget we still accept
const baseExtension = expectedRate + maxLateness // 100ms extension on a perfect tick
const maxStaleness = 225 * time.Millisecond      // discard ancient packets outright

// handleHidRPCKeypressKeepAlive extends the key auto-release window while the
// client keeps reporting that the key is still held.
//
// A late tick is not treated as "still held": small jitter (within maxLateness)
// shrinks the extension so total hold time still matches client intent, and
// large lateness (retransmit stall, ordering delay) is rejected outright. Ticks
// arriving after maxStaleness are ignored entirely so a zombie keep-alive
// cannot revive a key that should already be released.
func handleHidRPCKeypressKeepAlive(session *Session) error {
	if session == nil {
		return nil
	}

	session.keepAliveJitterLock.Lock()
	defer session.keepAliveJitterLock.Unlock()

	now := time.Now()

	if !session.keepAliveActive {
		return nil
	}
	if !session.lastTimerResetTime.IsZero() && now.Sub(session.lastTimerResetTime) > maxStaleness {
		session.keepAliveActive = false
		return nil
	}

	validTick := true
	timerExtension := baseExtension

	if !session.lastKeepAliveArrivalTime.IsZero() {
		lateness := now.Sub(session.lastKeepAliveArrivalTime) - expectedRate

		if lateness > 0 {
			if lateness <= maxLateness {
				// Normal network jitter: shrink the extension so the total hold
				// time stays aligned with what the client actually intends.
				timerExtension -= lateness
			} else {
				// Retransmit stall or ordering delay: reject the tick and leave
				// the deadline alone so auto-release still fires on time.
				validTick = false
			}
		}
	}

	if !validTick {
		session.lastKeepAliveArrivalTime = now
		return nil
	}

	release, err := mcp.AcquireInput(mcp.OwnerWeb, mcp.DefaultInputHold)
	if err != nil {
		return err
	}
	defer release()

	session.lastKeepAliveArrivalTime = now
	session.lastTimerResetTime = now

	if gadget != nil {
		gadget.DelayAutoReleaseWithDuration(timerExtension)
	}

	return nil
}

func handleHidRPCKeyboardInput(message usbgadget.HIDRPCMessage, session *Session) error {
	release, err := mcp.AcquireInput(mcp.OwnerWeb, mcp.DefaultInputHold)
	if err != nil {
		return err
	}
	defer release()

	switch message.Type() {
	case usbgadget.HIDRPCTypeKeypressReport:
		keypressReport, err := message.KeypressReport()
		if err != nil {
			hidRPCLogger.Warn().Err(err).Msg("failed to get keypress report")
			return err
		}
		if err := rpcKeypressReport(keypressReport.Key, keypressReport.Press); err != nil {
			return err
		}
		if keypressReport.Press {
			session.keepAliveJitterLock.Lock()
			session.keepAliveActive = true
			session.lastKeepAliveArrivalTime = time.Time{}
			session.lastTimerResetTime = time.Now()
			session.keepAliveJitterLock.Unlock()
		}
		return nil
	case usbgadget.HIDRPCTypeKeyboardReport:
		keyboardReport, err := message.KeyboardReport()
		if err != nil {
			hidRPCLogger.Warn().Err(err).Msg("failed to get keyboard report")
			return err
		}
		err = rpcKeyboardReport(keyboardReport.Modifier, keyboardReport.Keys)
		if err == nil {
			session.keepAliveJitterLock.Lock()
			session.keepAliveActive = false
			session.keepAliveJitterLock.Unlock()
		}
		return err
	}

	return fmt.Errorf("unknown HID RPC message type: %d", message.Type())
}

func reportHidRPC(params any, session *Session) {
	if session == nil || session.isClosed() {
		hidRPCLogger.Debug().Msg("session is nil, skipping reportHidRPC")
		return
	}

	if !session.hidRPCAvailable || session.HidChannel == nil {
		// Expected during the WebRTC handshake, before the HID channel is ready.
		hidRPCLogger.Trace().
			Bool("hidRPCAvailable", session.hidRPCAvailable).
			Bool("HidChannel", session.HidChannel != nil).
			Msg("HID RPC is not available, skipping reportHidRPC")
		return
	}

	var (
		message []byte
		err     error
	)
	switch params := params.(type) {
	case usbgadget.KeyboardState:
		message, err = usbgadget.NewHIDRPCKeyboardLedMessage(params).Marshal()
	case usbgadget.KeysDownState:
		message, err = usbgadget.NewHIDRPCKeydownStateMessage(params).Marshal()
	case usbgadget.HIDRPCKeyboardMacroState:
		message, err = usbgadget.NewHIDRPCKeyboardMacroStateMessage(params.State, params.IsPaste).Marshal()
	default:
		err = fmt.Errorf("unknown HID RPC message type: %T", params)
	}

	if err != nil {
		hidRPCLogger.Warn().Err(err).Msg("failed to marshal HID RPC message")
		return
	}

	if message == nil {
		hidRPCLogger.Warn().Msg("failed to marshal HID RPC message")
		return
	}

	if err := session.HidChannel.Send(message); err != nil {
		if errors.Is(err, io.ErrClosedPipe) {
			hidRPCLogger.Debug().Err(err).Msg("HID RPC channel closed, skipping reportHidRPC")
			return
		}
		hidRPCLogger.Warn().Err(err).Msg("failed to send HID RPC message")
	}
}

// reportHidRPCKeyboardLedState pushes the host LED state to the client. It falls
// back to the legacy JSON-RPC event while the client has no HID RPC channel.
func (s *Session) reportHidRPCKeyboardLedState(state usbgadget.KeyboardState) {
	if !s.hidRPCAvailable {
		writeJSONRPCEvent("keyboardLedState", state, s)
	}
	reportHidRPC(state, s)
}

// reportHidRPCKeysDownState pushes the modifier/pressed-key state to the client.
// This is what lets the frontend highlight the exact side of a modifier key.
func (s *Session) reportHidRPCKeysDownState(state usbgadget.KeysDownState) {
	if !s.hidRPCAvailable {
		writeJSONRPCEvent("keysDownState", state, s)
	}
	reportHidRPC(state, s)
}

// reportHidRPCKeyboardMacroState pushes keyboard macro progress to the client.
func (s *Session) reportHidRPCKeyboardMacroState(state usbgadget.HIDRPCKeyboardMacroState) {
	if !s.hidRPCAvailable {
		writeJSONRPCEvent("keyboardMacroState", state, s)
	}
	reportHidRPC(state, s)
}
