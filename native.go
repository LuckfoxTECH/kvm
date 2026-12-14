package kvm

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"time"

	"github.com/pion/webrtc/v4/pkg/media"

	"kvm/internal/nativeipc"
)

// The kvm_video, kvm_audio, kvm_display and kvm_vpn helper binaries all speak the
// same wire protocol, implemented by pkg/nativeipc: a unixpacket socket carrying
// seq tagged requests, their replies and unsolicited events. What differs between the
// four services is the declaration below; everything video, audio, display and vpn
// specific about what the events mean lives in this package, not in nativeipc.

type CtrlAction = nativeipc.Action
type CtrlResponse = nativeipc.Response
type EventHandler = nativeipc.EventHandler

// appCtxFunc exposes the application context lazily: main() assigns appCtx after this
// package's variables are initialised, so the services must read it when they run,
// not when they are declared.
func appCtxFunc() context.Context { return appCtx }

var videoNative = nativeipc.New(nativeipc.Options{
	Name:          "video",
	SocketPath:    "/var/run/kvm_ctrl.sock",
	BinaryPath:    "/userdata/picokvm/bin/kvm_video",
	CtrlType:      "ctrl",
	Logger:        videoLogger,
	AppCtx:        appCtxFunc,
	Start:         nativeipc.Launcher(videoLogger),
	Timeout:       5 * time.Second,
	RestartDelay:  10 * time.Second,
	SerializeCall: true,
	// dropDuplicate and logDropped keep their zero values for video.
})

// jpegReadyCh is written by the ctrl socket event handler and read by captureScreenshot.
// Buffered to 1 so the jpeg thread doesn't block if captureScreenshot has already timed out.
var jpegReadyCh = make(chan struct{}, 1)

// jpegFailedCh carries the reason a pending snapshot can never complete. Native sends
// it from every path that would otherwise stay silent: encoder not running,
// VENC_GetStream giving up, unwritable spool file, uninitialised JPEG channel.
var jpegFailedCh = make(chan string, 1)

// The EDID write makes the host re-read the descriptor, which can trigger a
// re-enumeration. It has to run once per boot, not once per ctrl-socket
// reconnect, so it is gated on an explicit success flag rather than sync.Once:
// a connection that dies while the retries are still running should leave the
// job pending for the next connection instead of marking it done.
var (
	edidRestoreMu sync.Mutex
	edidRestored  bool
)

func handleVideoNativeEvent(ctrlResp CtrlResponse) {
	switch ctrlResp.Event {
	case "video_input_state":
		HandleVideoStateMessage(ctrlResp)
	case "jpeg_ready":
		select {
		case jpegReadyCh <- struct{}{}:
		default:
		}
	case "jpeg_failed":
		reason := "native reported a failed capture"
		if ctrlResp.Data != nil {
			var payload struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(ctrlResp.Data, &payload) == nil && payload.Error != "" {
				reason = payload.Error
			}
		}
		select {
		case jpegFailedCh <- reason:
		default:
		}
	}
}

var videoCtrlSocketListener net.Listener //nolint:unused
var videoSocketListener net.Listener     //nolint:unused

func CallCtrlAction(action string, params map[string]interface{}) (*CtrlResponse, error) {
	return videoNative.Call(action, params)
}

func WriteCtrlMessage(message []byte) error {
	return videoNative.Write(message)
}

func StartVideoSocketServer(socketPath string, handleClient func(net.Conn), isCtrl bool) net.Listener {
	return videoNative.StartServer(socketPath, handleClient, isCtrl)
}

func StartVideoCtrlSocketServer() {
	videoCtrlSocketListener = StartVideoSocketServer("/var/run/kvm_ctrl.sock", handleCtrlClient, true)
	videoLogger.Debug().Msg("native app ctrl sock started")
}

func StartVideoDataSocketServer() {
	videoSocketListener = StartVideoSocketServer("/var/run/kvm_video.sock", handleVideoClient, false)
	videoLogger.Debug().Msg("native app video sock started")
}

func handleCtrlClient(conn net.Conn) {
	videoNative.HandleCtrl(conn)
}

func handleVideoClient(conn net.Conn) {
	defer conn.Close()

	scopedLogger := videoLogger.With().
		Str("addr", conn.RemoteAddr().String()).
		Str("type", "video").
		Logger()

	scopedLogger.Info().Msg("native video socket client connected")

	inboundPacket := make([]byte, maxFrameSize)
	lastFrame := time.Now()
	for {
		n, err := conn.Read(inboundPacket)
		if err != nil {
			scopedLogger.Warn().Err(err).Msg("error during read")
			return
		}
		now := time.Now()
		sinceLastFrame := now.Sub(lastFrame)
		lastFrame = now

		// Broadcast to HTTP clients
		videoBroadcaster.Broadcast(inboundPacket[:n])

		if session := currentSession.Load(); session != nil {
			err := session.VideoTrack.WriteSample(media.Sample{Data: inboundPacket[:n], Duration: sinceLastFrame})
			if err != nil {
				scopedLogger.Warn().Err(err).Msg("error writing sample")
			}
		}
	}
}

func ExtractAndRunVideoBin() error {
	return videoNative.Run()
}

// Restore the HDMI EDID from the config. The app is the source of truth: the
// controller may ship its own EDID, and it is overwritten here so the configured
// value always wins. On first boot there is no configured value yet, so the
// built-in default is written to the config and used from then on.
func restoreHdmiEdid() bool {
	edid := config.EdidString
	if edid == "" {
		edid = defaultEdidHex
		config.EdidString = edid
		if err := SaveConfig(); err != nil {
			videoLogger.Warn().Err(err).Msg("Failed to persist default HDMI EDID")
		} else {
			videoLogger.Info().Msg("Persisted default HDMI EDID to config")
		}
	}

	// The controller may not be ready right after the socket connects.
	for attempt := 1; attempt <= 3; attempt++ {
		_, err := CallCtrlAction("set_edid", map[string]interface{}{"edid": edid})
		if err == nil {
			videoLogger.Info().Int("attempt", attempt).Msg("Applied HDMI EDID from config")
			return true
		}
		videoLogger.Warn().Err(err).Int("attempt", attempt).Msg("Failed to apply HDMI EDID")
		if attempt < 3 {
			time.Sleep(time.Duration(attempt) * time.Second)
		}
	}
	videoLogger.Error().Msg("Giving up on applying HDMI EDID from config")
	return false
}

// restoreHdmiEdidOnce applies the configured EDID at most once per boot.
func restoreHdmiEdidOnce() {
	edidRestoreMu.Lock()
	defer edidRestoreMu.Unlock()

	if edidRestored {
		return
	}
	if restoreHdmiEdid() {
		edidRestored = true
	}
}

// audio

var audioNative = nativeipc.New(nativeipc.Options{
	Name:          "audio",
	SocketPath:    "/var/run/kvm_audio.sock",
	BinaryPath:    "/userdata/picokvm/bin/kvm_audio",
	CtrlType:      "audio_ctrl",
	Logger:        audioLogger,
	AppCtx:        appCtxFunc,
	Start:         nativeipc.Launcher(audioLogger),
	Timeout:       5 * time.Second,
	RestartDelay:  10 * time.Second,
	SerializeCall: true,
})

var audioCtrlSocketListener net.Listener

func CallAudioCtrlAction(action string, params map[string]interface{}) (*CtrlResponse, error) {
	return audioNative.Call(action, params)
}

func StartAudioSocketServer(socketPath string, handleClient func(net.Conn), isCtrl bool) net.Listener {
	return audioNative.StartServer(socketPath, handleClient, isCtrl)
}

func StartAudioCtrlSocketServer() {
	audioCtrlSocketListener = StartAudioSocketServer("/var/run/kvm_audio.sock", handleAudioCtrlClient, true)
	audioLogger.Debug().Msg("audio ctrl sock started")
}

func handleAudioCtrlClient(conn net.Conn) {
	audioNative.HandleCtrl(conn)
}

func ExtractAndRunAudioBin() error {
	return audioNative.Run()
}

// display

var displayNative = nativeipc.New(nativeipc.Options{
	Name:          "display",
	SocketPath:    "/var/run/kvm_display.sock",
	BinaryPath:    "/userdata/picokvm/bin/kvm_display",
	CtrlType:      "display_ctrl",
	Logger:        displayLogger,
	AppCtx:        appCtxFunc,
	Start:         nativeipc.Launcher(displayLogger),
	Timeout:       3 * time.Second,
	RestartDelay:  10 * time.Second,
	SerializeCall: true,
	DropDuplicate: true,
})

var displayCtrlSocketListener net.Listener

func CallDisplayCtrlAction(action string, params map[string]interface{}) (*CtrlResponse, error) {
	return displayNative.Call(action, params)
}

func waitDisplayCtrlClientConnected() {
	displayNative.WaitConnected()
}

func StartDisplaySocketServer(socketPath string, handleClient func(net.Conn), isCtrl bool) net.Listener {
	return displayNative.StartServer(socketPath, handleClient, isCtrl)
}

func StartDisplayCtrlSocketServer() {
	displayCtrlSocketListener = StartDisplaySocketServer("/var/run/kvm_display.sock", handleDisplayCtrlClient, true)
	displayLogger.Debug().Msg("display ctrl sock started")
}

func handleDisplayCtrlClient(conn net.Conn) {
	displayNative.HandleCtrl(conn)
}

func ExtractAndRunDisplayBin() error {
	return displayNative.Run()
}

// vpn

var vpnNative = nativeipc.New(nativeipc.Options{
	Name:          "vpn",
	SocketPath:    "/var/run/kvm_vpn.sock",
	BinaryPath:    "/userdata/picokvm/bin/kvm_vpn",
	CtrlType:      "vpn_ctrl",
	Logger:        vpnLogger,
	AppCtx:        appCtxFunc,
	Start:         nativeipc.Launcher(vpnLogger),
	Timeout:       30 * time.Second,
	RestartDelay:  10 * time.Second,
	SerializeCall: false,
	DropDuplicate: true,
	LogDropped:    true,
})

var vpnCtrlSocketListener net.Listener

func CallVpnCtrlAction(action string, params map[string]interface{}) (*CtrlResponse, error) {
	return vpnNative.Call(action, params)
}

func waitVpnCtrlClientConnected() {
	vpnNative.WaitConnected()
}

func StartVpnSocketServer(socketPath string, handleClient func(net.Conn), isCtrl bool) net.Listener {
	return vpnNative.StartServer(socketPath, handleClient, isCtrl)
}

func StartVpnCtrlSocketServer() {
	vpnCtrlSocketListener = StartVpnSocketServer("/var/run/kvm_vpn.sock", handleVpnCtrlClient, true)
	vpnLogger.Debug().Msg("vpn ctrl sock started")
}

func handleVpnCtrlClient(conn net.Conn) {
	vpnNative.HandleCtrl(conn)
}

func ExtractAndRunVpnBin() error {
	return vpnNative.Run()
}

// The hooks are wired here instead of in the service declarations: those callbacks
// reach back into the wrappers above (restoreHdmiEdidOnce -> CallCtrlAction ->
// videoNative), which Go rejects as an initialization cycle when it happens inside a
// package level variable declaration.
func init() {
	videoNative.SetOnConnect(func() { go restoreHdmiEdidOnce() })
	videoNative.SetOnEvent(handleVideoNativeEvent)

	audioNative.SetOnEvent(func(ctrlResp CtrlResponse) {
		if ctrlResp.Event == "audio_input_state" {
			HandleAudioStateMessage(ctrlResp)
		}
	})

	displayNative.SetOnEvent(func(ctrlResp CtrlResponse) {
		if ctrlResp.Event == "display_action" {
			HandleDisplayActionMessage(ctrlResp)
		}
	})

	vpnNative.SetOnEvent(func(ctrlResp CtrlResponse) {
		if ctrlResp.Event == "vpn_display_update" {
			HandleVpnDisplayUpdateMessage(ctrlResp)
		}
	})
}
