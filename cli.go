package kvm

// Local CLI API.
//
// The command line tool itself lives in internal/cli; this file owns the API
// server it talks to, plus the handlers behind it. Both surfaces drive the very
// same primitives in internal/hidinput that the MCP tools use, so a fix on one
// can never miss the other. The server listens on a unix socket instead of a TCP
// port: nothing to scan from the network, no CORS, and the filesystem permission
// is the access control.

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"kvm/internal/cli"
	"kvm/internal/hidinput"
	"kvm/internal/mcp"
)

// cliTool is the command line client of this device. It is pointed at the API
// server below, so the tool and the server always agree on the socket.
var cliTool = cli.New(&cli.Options{
	SocketPath:   cliAPISocketPath,
	PublicKeyHex: builtOtaPublicKey,
	Snapshot:     persistSnapshot,
})

// RunCLI runs one command line of the CLI tool.
func RunCLI(args []string) {
	cliTool.Run(args)
}

// hidInput is the pointer and keyboard layer both HTTP surfaces and the MCP
// tools go through. The reports travel over the same RPC calls the JSON-RPC
// layer uses, and the pixel mapping reads the live video geometry.
var hidInput = hidinput.New(&hidinput.Options{
	AbsMouseReport: rpcAbsMouseReport,
	RelMouseReport: rpcRelMouseReport,
	WheelReport:    rpcWheelReport,
	KeyboardReport: rpcKeyboardReport,
	AbsPosition: func() (int, int) {
		return gadget.GetAbsMousePosition()
	},
	VideoSize: func() (int, int, error) {
		state, err := rpcGetVideoState()
		return state.Width, state.Height, err
	},
	MaxTextLength: maxTypeTextLen,
})

// maxTypeTextLen caps a single typed string on this device.
const maxTypeTextLen = 1000

// cliAPISocketPath is where the local CLI API listens.
const cliAPISocketPath = "/var/run/kvm_cli.sock"

// StartAPIServer runs the local CLI API. It is intentionally unauthenticated:
// every caller is a process on this device that can already open the socket.
// Remote callers must use the MCP server instead.
func StartAPIServer(socketPath string) {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())

	r.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"status":  "ok",
			"device":  hwBox.DeviceID(),
			"version": builtAppVersion,
		})
	})

	api := r.Group("/api/lan")
	{
		// Mouse
		api.POST("/mouse/absolute", handleAPIMouseAbsolute)
		api.POST("/mouse/relative", handleAPIMouseRelative)
		api.POST("/mouse/click", handleAPIMouseClick)
		api.POST("/mouse/scroll", handleAPIMouseScroll)

		// Keyboard
		api.POST("/keyboard/key", handleAPIKeyboardKey)
		api.POST("/keyboard/combo", handleAPIKeyboardCombo)
		api.POST("/keyboard/type", handleAPIKeyboardType)

		// Capture
		api.GET("/capture", handleAPICapture)

		// Status
		api.GET("/status", handleAPIStatus)
		api.GET("/video/state", handleAPIVideoState)

		// MCP management. The web server exposes the same three endpoints behind
		// the login session; this copy lets a local operator inspect the state,
		// disable the server or rotate the key when the Web UI is unreachable.
		// The 0600 socket is the access control here.
		api.GET("/mcp/config", handleMCPGetConfig)
		api.POST("/mcp/config", handleMCPSetConfig)
		api.POST("/mcp/key/regenerate", handleMCPRegenerateKey)
	}

	// a socket file left behind by a previous run would make Listen fail
	_ = os.Remove(socketPath)
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		logger.Error().Err(err).Str("socket", socketPath).Msg("local CLI API listener failed")
		return
	}
	// only processes running as the daemon's user may drive the HID gadget
	if err := os.Chmod(socketPath, 0o600); err != nil {
		logger.Warn().Err(err).Str("socket", socketPath).Msg("failed to restrict CLI API socket permissions")
	}

	logger.Info().Str("socket", socketPath).Msg("Starting local CLI API server")
	if err := http.Serve(listener, r); err != nil {
		logger.Error().Err(err).Msg("local CLI API server failed")
	}
}

// === Local CLI API handlers ===

// handleAPIMouseAbsolute moves the pointer to a pixel position of the video
// input. Coordinates are pixels in the current video resolution, the same unit
// the MCP mouse_move tool takes; they are clamped to the screen and scaled to HID
// logical units internally, so a caller never has to know the 0..32767 protocol.
// clampInt bounds value to the [low, high] range.
func clampInt(value, low, high int) int {
	return min(max(value, low), high)
}

func handleAPIMouseAbsolute(c *gin.Context) {
	var req struct {
		X int `json:"x" binding:"required"`
		Y int `json:"y" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	px, py, err := hidInput.MoveToPixel(req.X, req.Y)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"success": true, "x": px, "y": py})
}

// handleAPIMouseRelative moves the pointer by a signed step. The unit is the HID
// relative field itself (-127..127 per report), which is what the MCP mouse_move
// mode=relative tool takes as well: a pixel offset has no meaning here without
// knowing the target's pointer acceleration. Out-of-range values are clamped
// instead of wrapping.
func handleAPIMouseRelative(c *gin.Context) {
	var req struct {
		Dx      int   `json:"dx" binding:"required"`
		Dy      int   `json:"dy" binding:"required"`
		Buttons uint8 `json:"buttons"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// clamp instead of letting the cast wrap around, the HID field is signed 8-bit
	dx := int8(clampInt(req.Dx, -127, 127))
	dy := int8(clampInt(req.Dy, -127, 127))
	if err := hidInput.RelReport(dx, dy, req.Buttons); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "dx": dx, "dy": dy})
}

func handleAPIMouseClick(c *gin.Context) {
	var req struct {
		Button string `json:"button" binding:"required"`
		Double bool   `json:"double"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	clicks := 1
	if req.Double {
		clicks = 2
	}
	if err := hidInput.Click(req.Button, clicks); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "button": req.Button, "clicks": clicks})
}

func handleAPIMouseScroll(c *gin.Context) {
	var req struct {
		Delta  int8 `json:"delta" binding:"required"`
		WheelX int8 `json:"wheelX"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := hidInput.Scroll(req.Delta, req.WheelX, hidinput.MouseModeAbsolute); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "delta": req.Delta, "wheelX": req.WheelX})
}

func handleAPIKeyboardKey(c *gin.Context) {
	var req struct {
		Key    string `json:"key" binding:"required"`
		Action string `json:"action"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	keyCode, ok := hidInput.KeyCode(req.Key)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("unknown key: %s", req.Key)})
		return
	}

	action := strings.ToLower(req.Action)
	if action == "" {
		action = "press"
	}

	// the input lease is shared with the MCP tools and the Web UI, so a local
	// operator cannot interleave keystrokes with a remote typed string
	release, err := mcp.AcquireInput(mcp.OwnerCLI, mcp.DefaultInputHold)
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	defer release()

	switch action {
	case "press":
		err = hidInput.TapKeys(0, []uint8{keyCode})
	case "down":
		err = hidInput.KeyboardReport(0, []uint8{keyCode})
	case "up":
		err = hidInput.ReleaseKeys()
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("unknown action: %s", req.Action)})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "key": req.Key, "action": action})
}

func handleAPIKeyboardCombo(c *gin.Context) {
	var req struct {
		Keys []string `json:"keys" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	modifier, keys, err := hidInput.ParseCombo(req.Keys)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	release, err := mcp.AcquireInput(mcp.OwnerCLI, mcp.DefaultInputHold)
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	defer release()

	if err := hidInput.TapKeys(modifier, keys); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "keys": req.Keys})
}

func handleAPIKeyboardType(c *gin.Context) {
	var req struct {
		Text string `json:"text" binding:"required"`
		// nil means "use the default rhythm", an explicit 0 types as fast as
		// the HID stack accepts
		DelayMs *int `json:"delayMs"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	delayMs := mcp.DefaultTypeDelayMs
	if req.DelayMs != nil {
		delayMs = clampInt(*req.DelayMs, 0, mcp.MaxTypeDelayMs)
	}
	delay := time.Duration(delayMs) * time.Millisecond
	// a long string keeps the keyboard for as long as it takes to type it
	release, err := mcp.AcquireInput(mcp.OwnerCLI, mcp.HoldForText(len([]rune(req.Text)), delay))
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	defer release()

	if err := hidInput.TypeText(req.Text, delay); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"text":    req.Text,
		"message": fmt.Sprintf("Typed %d characters with %dms between keystrokes",
			len([]rune(req.Text)), delayMs),
	})
}

// handleAPICapture returns raw JPEG bytes, the CLI writes them to a file.
func handleAPICapture(c *gin.Context) {
	data, err := captureScreenshot("jpeg")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.Data(http.StatusOK, "image/jpeg", data)
}

func handleAPIStatus(c *gin.Context) {
	state, err := rpcGetVideoState()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"video": gin.H{
			"ready":  state.Ready,
			"width":  state.Width,
			"height": state.Height,
			"fps":    state.FramePerSecond,
			"error":  state.Error,
		},
		"device": gin.H{
			"name":    "PicoKVM",
			"version": builtAppVersion,
		},
	})
}

func handleAPIVideoState(c *gin.Context) {
	state, err := rpcGetVideoState()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ready":  state.Ready,
		"width":  state.Width,
		"height": state.Height,
		"fps":    state.FramePerSecond,
		"error":  state.Error,
	})
}

// === MCP management (local socket copies) ===

func handleMCPGetConfig(c *gin.Context) {
	c.JSON(http.StatusOK, mcp.ConfigView())
}

func handleMCPSetConfig(c *gin.Context) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Enabled == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "enabled (bool) is required"})
		return
	}
	if err := mcp.SetEnabled(*req.Enabled); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	logger.Info().Bool("enabled", *req.Enabled).Msg("MCP server toggled via local CLI API")
	c.JSON(http.StatusOK, mcp.ConfigView())
}

func handleMCPRegenerateKey(c *gin.Context) {
	key, err := mcp.RegenerateKey()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	logger.Info().Msg("MCP API key regenerated via local CLI API")
	c.JSON(http.StatusOK, gin.H{"apiKey": key})
}

// mcp_bridge

// mcp_bridge.go wires the MCP package to the daemon. The package reaches the
// device only through the three interfaces below; everything here is a thin
// adapter onto the same primitives in input.go that the local CLI API
// calls, so a fix on one surface can never miss the other.

// mcpInput adapts the pointer and keyboard layer to the MCP interface. Every
// call but the two state queries is promoted from *hidinput.Input, so the MCP
// server and the local CLI API run the same code.
type mcpInput struct{ *hidinput.Input }

// KeysDownState exposes what the HID layer actually holds, so a test can assert
// on the real modifier byte instead of inferring it from the reports it sent.
func (mcpInput) KeysDownState() (uint8, []uint8) {
	state := gadget.GetKeysDownState()
	keys := make([]uint8, 0, len(state.Keys))
	for _, code := range state.Keys {
		// the report is a fixed six-slot array; the padding zeros are not keys
		if code != 0 {
			keys = append(keys, code)
		}
	}
	return state.Modifier, keys
}

// KeyboardLedState exposes the LED byte the host last sent, so a caller can tell
// whether the lock lights it sees are the host's or just the default zero.
func (mcpInput) KeyboardLedState() mcp.KeyboardLeds {
	state := gadget.GetKeyboardState()
	return mcp.KeyboardLeds{
		Raw:        state.Byte(),
		Reported:   state.Reported,
		NumLock:    state.NumLock,
		CapsLock:   state.CapsLock,
		ScrollLock: state.ScrollLock,
		Compose:    state.Compose,
		Kana:       state.Kana,
		Shift:      state.Shift,
	}
}

// mcpScreen adapts the capture path.
type mcpScreen struct{}

func (mcpScreen) Capture(timeout time.Duration) ([]byte, error) {
	// run the blocking capture in the background so a stuck encoder cannot hold
	// the tool call open
	type shot struct {
		data []byte
		err  error
	}
	done := make(chan shot, 1)
	go func() {
		data, err := captureScreenshot("jpeg")
		done <- shot{data: data, err: err}
	}()

	select {
	case result := <-done:
		return result.data, result.err
	case <-time.After(timeout):
		return nil, fmt.Errorf("screenshot timed out after %dms", timeout.Milliseconds())
	}
}

func (mcpScreen) Save(data []byte) (string, error) { return persistSnapshot(data) }

func (mcpScreen) State() (mcp.VideoState, error) {
	state, err := rpcGetVideoState()
	if err != nil {
		return mcp.VideoState{}, err
	}
	return mcp.VideoState{
		Width:  state.Width,
		Height: state.Height,
		FPS:    state.FramePerSecond,
		Ready:  state.Ready,
		Error:  state.Error,
	}, nil
}

// mcpKeyStore adapts the saved configuration.
type mcpKeyStore struct{}

func (mcpKeyStore) APIKey() string { return config.APIKey }
func (mcpKeyStore) Enabled() bool  { return !config.MCPDisabled }

func (mcpKeyStore) SetEnabled(enabled bool) error {
	config.MCPDisabled = !enabled
	return SaveConfig()
}

func (mcpKeyStore) RegenerateKey() (string, error) {
	key, err := generateAPIKey()
	if err != nil {
		return "", err
	}
	config.APIKey = key
	if err := SaveConfig(); err != nil {
		return "", err
	}
	return key, nil
}

// mcpAuditPath receives one JSON line per MCP tool call. It lives next to the
// config so it lands on the same writable partition and survives reboots.
const mcpAuditPath = "/userdata/picokvm/mcp_audit.jsonl"

// initMCP installs the device side of the MCP package. It must run before the
// management API is reachable, so the last call happens early in main.
func initMCP() {
	mcp.Configure(mcp.Deps{
		Input:     mcpInput{hidInput},
		Screen:    mcpScreen{},
		Key:       mcpKeyStore{},
		Log:       mcpLogger,
		AuditPath: mcpAuditPath,
	})

	// seed the live state early: the server itself starts in a goroutine, but
	// the management API can be queried before that
	mcp.ApplyAPIKey(config.APIKey)
	mcp.PublishEnabled(!config.MCPDisabled)
}
