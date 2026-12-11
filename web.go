package kvm

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/http/pprof"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kvm/internal/logging"

	"kvm/internal/mcp"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	gin_logger "github.com/gin-contrib/logger"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pion/webrtc/v4"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/rs/zerolog"
	"golang.org/x/crypto/bcrypt"
)

//nolint:typecheck
//go:embed all:static
var staticFiles embed.FS

type WebRTCSessionRequest struct {
	Sd         string   `json:"sd"`
	OidcGoogle string   `json:"OidcGoogle,omitempty"`
	IP         string   `json:"ip,omitempty"`
	ICEServers []string `json:"iceServers,omitempty"`
}

type SetPasswordRequest struct {
	Password string `json:"password"`
}

type LoginRequest struct {
	Password string `json:"password"`
}

// LoginResponse is either a plain success, or the first half of a two-factor
// login: the password was right, the code is still missing. When TotpRequired
// is set the client must post the challenge back with the six digit code.
type LoginResponse struct {
	Message      string `json:"message"`
	TotpRequired bool   `json:"totpRequired,omitempty"`
	Challenge    string `json:"challenge,omitempty"`
}

// TotpLoginRequest completes a two-factor login. Exactly one of Code or
// RecoveryCode is expected.
type TotpLoginRequest struct {
	Challenge    string `json:"challenge"`
	Code         string `json:"code,omitempty"`
	RecoveryCode string `json:"recoveryCode,omitempty"`
}

// TotpSetupRequest starts an enrollment. It asks for the password again so a
// session left open on someone else's screen cannot silently bind a new phone.
type TotpSetupRequest struct {
	Password string `json:"password"`
}

// TotpSetupResponse carries what the authenticator app needs. OtpauthURL is
// the QR payload; Secret is shown as text for manual entry; DeviceTime lets the
// user notice a clock that is far off, which is the usual cause of rejected
// codes.
type TotpSetupResponse struct {
	OtpauthURL string `json:"otpauthUrl"`
	Secret     string `json:"secret"`
	DeviceTime string `json:"deviceTime"`
}

// TotpActivateRequest confirms an enrollment with a code from the app, proving
// the secret really reached the phone.
type TotpActivateRequest struct {
	Code string `json:"code"`
}

// TotpActivateResponse returns the recovery codes, the only time they are ever
// visible: only their hashes are stored.
type TotpActivateResponse struct {
	RecoveryCodes []string `json:"recoveryCodes"`
}

// TotpDisableRequest turns the second factor off. A valid code or a recovery
// code is required, otherwise a stolen session could disable it.
type TotpDisableRequest struct {
	Code         string `json:"code,omitempty"`
	RecoveryCode string `json:"recoveryCode,omitempty"`
}

// PasswordWithTotpRequest removes the password. Removing it also disables the
// second factor, so the code has to be presented in the same request.
type PasswordWithTotpRequest struct {
	Password     string `json:"password"`
	Code         string `json:"code,omitempty"`
	RecoveryCode string `json:"recoveryCode,omitempty"`
}

type TotpStatusResponse struct {
	Enabled           bool   `json:"enabled"`
	RecoveryCodesLeft int    `json:"recoveryCodesLeft"`
	DeviceTime        string `json:"deviceTime"`
}

type ChangePasswordRequest struct {
	OldPassword string `json:"oldPassword"`
	NewPassword string `json:"newPassword"`
}

type LocalDevice struct {
	AuthMode     *string `json:"authMode"`
	DeviceID     string  `json:"deviceId"`
	LoopbackOnly bool    `json:"loopbackOnly"`
	TotpEnabled  bool    `json:"totpEnabled"`
}

type DeviceStatus struct {
	IsSetup bool `json:"isSetup"`
}

type SetupRequest struct {
	LocalAuthMode string `json:"localAuthMode"`
	Password      string `json:"password,omitempty"`
}

func setupRouter() *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	gin.DisableConsoleColor()
	r := gin.Default()

	// Do not trust any forwarding header: gin otherwise believes X-Forwarded-For
	// from any peer, which would let a client pick its own ClientIP() -- that is
	// what the login rate limiter buckets on, and what the audit log records.
	// If the device is ever put behind a reverse proxy, narrow this to that
	// proxy's address instead of trusting everyone.
	_ = r.SetTrustedProxies(nil)

	r.Use(limitRequestBody(maxRequestBodyBytes))
	// Port of upstream #1886: reject cross-origin state-changing requests.
	r.Use(sameOriginMiddleware())
	r.Use(gin_logger.SetLogger(
		gin_logger.WithLogger(func(*gin.Context, zerolog.Logger) zerolog.Logger {
			return *ginLogger
		}),
	))
	staticFS, _ := fs.Sub(staticFiles, "static")

	// Security headers middleware
	r.Use(func(c *gin.Context) {
		c.Header("X-Frame-Options", "DENY")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-XSS-Protection", "1; mode=block")
		c.Next()
	})

	// Add a custom middleware to set cache headers for images
	// This is crucial for optimizing the initial welcome screen load time
	// By enabling caching, we ensure that pre-loaded images are stored in the browser cache
	// This allows for a smoother enter animation and improved user experience on the welcome screen
	r.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-cache, no-store, must-revalidate")
		c.Header("Pragma", "no-cache")
		c.Header("Expires", "0")

		if strings.HasPrefix(c.Request.URL.Path, "/static/") {
			ext := filepath.Ext(c.Request.URL.Path)
			if ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".gif" || ext == ".webp" {
				c.Header("Cache-Control", "public, max-age=300") // Cache for 5 minutes
				c.Header("Pragma", "")
				c.Header("Expires", "")
			}
		}
		c.Next()
	})

	r.StaticFS("/static", http.FS(staticFS))
	r.POST("/auth/login-local", jsonBodyMiddleware(), handleLogin)
	// Second step of a two-factor login. Public on purpose: it replaces the
	// password step, which is public too, and it only accepts a challenge that
	// the password step already handed out.
	r.POST("/auth/login-local/totp", jsonBodyMiddleware(), handleTotpLogin)

	// MCP management: enable/disable the MCP server and rotate its API key
	mcp.RegisterManagementRoutes(r, protectedMiddleware())

	// We use this to determine if the device is setup
	r.GET("/device/status", handleDeviceStatus)

	// The interface language, dictionary included, for clients that have no
	// session yet: the login page must be readable before it can authenticate.
	r.GET("/ui-language", handleUILanguageBootstrap)

	// We use this to provide the UI with the device configuration
	//r.GET("/device/ui-config.js", handleDeviceUIConfig)

	// We use this to setup the device in the welcome page
	r.POST("/device/setup", jsonBodyMiddleware(), handleSetup)

	// Debug endpoints (pprof + Prometheus metrics) are registered here but gated per
	// request by devModeOnlyMiddleware: they answer 404 unless developer mode is on.
	debugRouter := r.Group("/", devModeOnlyMiddleware())
	{
		// pprof. Durations are capped because one long CPU profile pegs the single
		// Cortex-A7 core and makes the device unresponsive.
		debugRouter.GET("/debug/pprof/", gin.WrapF(pprof.Index))
		debugRouter.GET("/debug/pprof/cmdline", gin.WrapF(pprof.Cmdline))
		debugRouter.GET("/debug/pprof/profile", clampProfileSeconds(pprof.Profile, maxProfileSeconds))
		debugRouter.POST("/debug/pprof/symbol", gin.WrapF(pprof.Symbol))
		debugRouter.GET("/debug/pprof/symbol", gin.WrapF(pprof.Symbol))
		debugRouter.GET("/debug/pprof/trace", clampProfileSeconds(pprof.Trace, maxProfileSeconds))
		debugRouter.GET("/debug/pprof/allocs", gin.WrapH(pprof.Handler("allocs")))
		debugRouter.GET("/debug/pprof/block", gin.WrapH(pprof.Handler("block")))
		debugRouter.GET("/debug/pprof/goroutine", gin.WrapH(pprof.Handler("goroutine")))
		debugRouter.GET("/debug/pprof/heap", gin.WrapH(pprof.Handler("heap")))
		debugRouter.GET("/debug/pprof/mutex", gin.WrapH(pprof.Handler("mutex")))
		debugRouter.GET("/debug/pprof/threadcreate", gin.WrapH(pprof.Handler("threadcreate")))

		// A Prometheus metrics endpoint.
		debugRouter.GET("/metrics", gin.WrapH(promhttp.Handler()))
	}

	// Developer mode protected routes
	developerModeRouter := r.Group("/developer/")
	developerModeRouter.Use(basicAuthProtectedMiddleware(true))
	{
		logging.AttachSSEHandler(developerModeRouter)
	}

	// Protected routes (allows both password and noPassword modes)
	protected := r.Group("/")
	protected.Use(protectedMiddleware())
	{
		/*
		 * Legacy WebRTC session endpoint
		 *
		 * This endpoint is maintained for backward compatibility when users upgrade from a version
		 * using the legacy HTTP-based signaling method to the new WebSocket-based signaling method.
		 *
		 * During the upgrade process, when the "Rebooting device after update..." message appears,
		 * the browser still runs the previous JavaScript code which polls this endpoint to establish
		 * a new WebRTC session. Once the session is established, the page will automatically reload
		 * with the updated code.
		 *
		 * Without this endpoint, the stale JavaScript would fail to establish a connection,
		 * causing users to see the "Rebooting device after update..." message indefinitely
		 * until they manually refresh the page, leading to a confusing user experience.
		 */
		protected.POST("/webrtc/session", handleWebRTCSession)
		protected.GET("/webrtc/signaling/client", handleLocalWebRTCSignal)
		protected.GET("/device", handleDevice)
		protected.POST("/auth/logout", handleLogout)

		// Two-factor enrollment and management. Every one of these lives behind
		// protectedMiddleware, so they are only reachable from a logged-in session
		// (and, for the frontend flow, still ask for the password again).
		protected.GET("/auth/totp", handleTotpStatus)
		protected.POST("/auth/totp/setup", jsonBodyMiddleware(), handleTotpSetup)
		protected.POST("/auth/totp/activate", jsonBodyMiddleware(), handleTotpActivate)
		protected.DELETE("/auth/totp", jsonBodyMiddleware(), handleTotpDisable)

		// Developer mode unlock: verifies the password and, when enrolled, the
		// second factor before handing out a short lived ticket.
		protected.POST("/auth/dev/unlock", jsonBodyMiddleware(), handleDevUnlock)

		protected.POST("/auth/password-local", jsonBodyMiddleware(), handleCreatePassword)
		protected.PUT("/auth/password-local", jsonBodyMiddleware(), handleUpdatePassword)
		protected.DELETE("/auth/local-password", jsonBodyMiddleware(), handleDeletePassword)
		protected.POST("/storage/upload", handleUploadHttp)
		// Both package install paths are behind the developer mode gate: each one
		// ends with a package written to the system partitions.
		protected.POST("/ota/upload", devModeRequiredMiddleware(), handleOTAUploadHttp)
		protected.POST("/ota/upload-local-pkg", devModeRequiredMiddleware(), handleLocalPackageUploadHttp)
		protected.GET("/storage/download", handleDownloadHttp)
		protected.GET("/storage/sd-download", handleSDDownloadHttp)
		protected.POST("/api/rpc", handleRpcRequest)
		protected.GET("/api/ice-servers", handleGetIceServers)

		// UI language packs: uploaded JSON files that extend the interface
		// language beyond the built-in en/zh dictionaries. Storage lives in
		// /userdata/picokvm/language-packs, see language.go.
		protected.GET("/language-packs", handleLanguagePackList)
		protected.GET("/language-packs/:code", handleLanguagePackGet)
		protected.POST("/language-packs", handleLanguagePackUpload)
		protected.DELETE("/language-packs/:code", handleLanguagePackDelete)
		// Persisting the choice is what makes a fresh browser open in the right
		// language; the public read side is /ui-language above.
		protected.POST("/ui-language", handleUILanguageSet)
		protected.GET("/terminal/ws", devModeRequiredMiddleware(), handleTerminalWS)
		protected.GET("/serial/ws", handleSerialWS)
		protected.GET("/video/stream", handleVideoStream)
	}

	// Catch-all route for SPA
	r.NoRoute(func(c *gin.Context) {
		if c.Request.Method == "GET" && c.NegotiateFormat(gin.MIMEHTML) == gin.MIMEHTML {
			c.FileFromFS("/", http.FS(staticFS))
			return
		}
		c.Status(http.StatusNotFound)
	})

	return r
}

// Written by the signaling handlers and read from pion callbacks, gadget callbacks and
// video/audio goroutines, so it is loaded through an atomic pointer rather than read bare.
var currentSession atomic.Pointer[Session]

var (
	currentHTTPSessionID    string
	httpSessionToNotify     string
	httpSessionMu           sync.Mutex
	httpSessionLockVersion  int64
	httpSessionSeenVersions map[string]int64
	invalidHTTPSessions     map[string]bool
)

func handleWebRTCSession(c *gin.Context) {
	var req WebRTCSessionRequest

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}

	session, err := newSession(SessionConfig{authSession: cookieValue(c, localAuthCookieName(c.Request))})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err})
		return
	}

	sd, err := session.ExchangeOffer(req.Sd)
	if err != nil {
		_ = session.peerConnection.Close()
		c.JSON(http.StatusInternalServerError, gin.H{"error": err})
		return
	}
	if previous := currentSession.Swap(session); previous != nil {
		writeJSONRPCEvent("otherSessionConnected", nil, previous)
		peerConn := previous.peerConnection
		go func() {
			time.Sleep(1 * time.Second)
			_ = peerConn.Close()
		}()
	}
	c.JSON(http.StatusOK, gin.H{"sd": sd})
}

var (
	pingMessage = []byte("ping")
	pongMessage = []byte("pong")
)

// WebsocketPingInterval is the interval at which the websocket client sends ping messages
const WebsocketPingInterval = 15 * time.Second

// Password bounds (ported from upstream #1185/#1290): 72 is bcrypt's input limit.
const MinPasswordLength = 8
const MaxPasswordLength = 72

var (
	metricConnectionLastPingTimestamp = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "kvm_connection_last_ping_timestamp_seconds",
			Help: "The timestamp when the last ping response was received",
		},
		[]string{"type", "source"},
	)
	metricConnectionLastPingReceivedTimestamp = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "kvm_connection_last_ping_received_timestamp_seconds",
			Help: "The timestamp when the last ping request was received",
		},
		[]string{"type", "source"},
	)
	metricConnectionLastPingDuration = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "kvm_connection_last_ping_duration_seconds",
			Help: "The duration of the last ping response",
		},
		[]string{"type", "source"},
	)
	metricConnectionPingDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name: "kvm_connection_ping_duration_seconds",
			Help: "The duration of the ping response",
			Buckets: []float64{
				0.1, 0.5, 1, 10,
			},
		},
		[]string{"type", "source"},
	)
	metricConnectionTotalPingSentCount = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "kvm_connection_ping_sent_total",
			Help: "The total number of pings sent to the connection",
		},
		[]string{"type", "source"},
	)
	metricConnectionTotalPingReceivedCount = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "kvm_connection_ping_received_total",
			Help: "The total number of pings received from the connection",
		},
		[]string{"type", "source"},
	)
	metricConnectionSessionRequestCount = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "kvm_connection_session_requests_total",
			Help: "The total number of session requests received",
		},
		[]string{"type", "source"},
	)
	metricConnectionSessionRequestDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name: "kvm_connection_session_request_duration_seconds",
			Help: "The duration of session requests",
			Buckets: []float64{
				0.1, 0.5, 1, 10,
			},
		},
		[]string{"type", "source"},
	)
	metricConnectionLastSessionRequestTimestamp = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "kvm_connection_last_session_request_timestamp_seconds",
			Help: "The timestamp of the last session request",
		},
		[]string{"type", "source"},
	)
	metricConnectionLastSessionRequestDuration = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "kvm_connection_last_session_request_duration",
			Help: "The duration of the last session request",
		},
		[]string{"type", "source"},
	)
)

func handleLocalWebRTCSignal(c *gin.Context) {
	// get the source from the request
	source := c.ClientIP()

	connectionID := c.Query("id")
	if connectionID == "" {
		connectionID = uuid.New().String()
	}

	scopedLogger := websocketLogger.With().
		Str("component", "websocket").
		Str("source", source).
		Str("sourceType", "local").
		Str("connectionID", connectionID).
		Logger()

	scopedLogger.Info().Msg("new websocket connection established")

	// Origin check left enabled (upstream #1886): the library accepts a
	// handshake without an Origin header or one whose Origin host equals
	// Host, and refuses everything else.
	wsOptions := &websocket.AcceptOptions{
		OnPingReceived: func(ctx context.Context, payload []byte) bool {
			scopedLogger.Debug().Bytes("payload", payload).Msg("ping frame received")

			metricConnectionTotalPingReceivedCount.WithLabelValues("local", source).Inc()
			metricConnectionLastPingReceivedTimestamp.WithLabelValues("local", source).SetToCurrentTime()

			return true
		},
	}

	wsCon, err := websocket.Accept(c.Writer, c.Request, wsOptions)
	if err != nil {
		scopedLogger.Warn().Err(err).Msg("failed to accept websocket connection")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to establish WebSocket connection"})
		return
	}

	// Now use conn for websocket operations
	defer wsCon.Close(websocket.StatusNormalClosure, "")

	err = wsjson.Write(context.Background(), wsCon, gin.H{
		"type": "device-metadata",
		"data": gin.H{"deviceVersion": builtAppVersion, "connectionID": connectionID},
	})
	if err != nil {
		scopedLogger.Warn().Err(err).Msg("failed to write device metadata")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to send device metadata"})
		return
	}

	// The address the browser used to reach this device, taken from the Host header. When it is not one
	// of the device's own addresses (for example a NAT address with a port forward), the WebRTC session
	// advertises it, because that is the only address the browser can reach the media through.
	externalIP := externalIPFromHost(c.Request.Host, ownIPAddrs())
	if externalIP != "" {
		scopedLogger.Info().Str("externalIP", externalIP).Msg("browser reached the device through a different address")
	}
	err = handleWebRTCSignalWsMessages(wsCon, source, connectionID, cookieValue(c, localAuthCookieName(c.Request)), externalIP, &scopedLogger)
	if err != nil {
		scopedLogger.Warn().Err(err).Msg("websocket session ended with error")
	}
}

// ownIPAddrs returns the IP addresses configured on the device's network interfaces.
// It returns nil when the interfaces cannot be read.
func ownIPAddrs() []netip.Addr {
	ifaceAddrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	addrs := make([]netip.Addr, 0, len(ifaceAddrs))
	for _, ifaceAddr := range ifaceAddrs {
		ipNet, ok := ifaceAddr.(*net.IPNet)
		if !ok {
			continue
		}
		if addr, ok := netip.AddrFromSlice(ipNet.IP); ok {
			addrs = append(addrs, addr.Unmap())
		}
	}
	return addrs
}

// externalIPFromHost returns the IPv4 address in host (a Host header, with or without a port)
// when it is not one of the device's own addresses. A hostname, an IPv6 literal, one of the
// device's own addresses, an unknown set of own addresses or an invalid header give "".
//
// A browser that opens the local web UI through a NAT address (for example a port forward on a
// router) can only reach the KVM through that address, so it is passed on to the WebRTC session
// and advertised there. Direct access (own address or hostname) is unchanged.
func externalIPFromHost(host string, ownAddrs []netip.Addr) string {
	if hostOnly, _, err := net.SplitHostPort(host); err == nil {
		host = hostOnly
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !addr.Is4() || len(ownAddrs) == 0 || slices.Contains(ownAddrs, addr) {
		return ""
	}
	return addr.String()
}

func handleWebRTCSignalWsMessages(
	wsCon *websocket.Conn,
	source string,
	connectionID string,
	authSession string,
	localExternalIP string,
	scopedLogger *zerolog.Logger,
) error {
	runCtx, cancelRun := context.WithCancel(context.Background())
	defer func() {
		cancelRun()
	}()

	// connection type
	var sourceType = "local"

	l := scopedLogger.With().
		Str("source", source).
		Str("sourceType", sourceType).
		Str("connectionID", connectionID).
		Logger()

	l.Info().Msg("new websocket connection established")

	go func() {
		for {
			time.Sleep(WebsocketPingInterval)

			if ctxErr := runCtx.Err(); ctxErr != nil {
				if !errors.Is(ctxErr, context.Canceled) {
					l.Warn().Str("error", ctxErr.Error()).Msg("websocket connection closed")
				} else {
					l.Trace().Str("error", ctxErr.Error()).Msg("websocket connection closed as the context was canceled")
				}
				return
			}

			// set the timer for the ping duration
			timer := prometheus.NewTimer(prometheus.ObserverFunc(func(v float64) {
				metricConnectionLastPingDuration.WithLabelValues(sourceType, source).Set(v)
				metricConnectionPingDuration.WithLabelValues(sourceType, source).Observe(v)
			}))

			l.Trace().Msg("sending ping frame")
			err := wsCon.Ping(runCtx)

			if err != nil {
				l.Warn().Str("error", err.Error()).Msg("websocket ping error")
				cancelRun()
				return
			}

			// dont use `defer` here because we want to observe the duration of the ping
			duration := timer.ObserveDuration()

			metricConnectionTotalPingSentCount.WithLabelValues(sourceType, source).Inc()
			metricConnectionLastPingTimestamp.WithLabelValues(sourceType, source).SetToCurrentTime()

			l.Trace().Str("duration", duration.String()).Msg("received pong frame")
		}
	}()

	for {
		typ, msg, err := wsCon.Read(runCtx)
		if err != nil {
			l.Warn().Str("error", err.Error()).Msg("websocket read error")
			return err
		}
		if typ != websocket.MessageText {
			// ignore non-text messages
			continue
		}

		var message struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		}

		if bytes.Equal(msg, pingMessage) {
			l.Info().Str("message", string(msg)).Msg("ping message received")
			err = wsCon.Write(context.Background(), websocket.MessageText, pongMessage)
			if err != nil {
				l.Warn().Str("error", err.Error()).Msg("unable to write pong message")
				return err
			}

			metricConnectionTotalPingReceivedCount.WithLabelValues(sourceType, source).Inc()
			metricConnectionLastPingReceivedTimestamp.WithLabelValues(sourceType, source).SetToCurrentTime()

			continue
		}

		err = json.Unmarshal(msg, &message)
		if err != nil {
			l.Warn().Str("error", err.Error()).Msg("unable to parse ws message")
			continue
		}

		if message.Type == "offer" {
			l.Info().Msg("new session request received")
			var req WebRTCSessionRequest
			err = json.Unmarshal(message.Data, &req)
			if err != nil {
				l.Warn().Str("error", err.Error()).Msg("unable to parse session request data")
				continue
			}

			if req.OidcGoogle != "" {
				l.Info().Str("oidcGoogle", req.OidcGoogle).Msg("new session request with OIDC Google")
			}

			// The local UI does not send the ip field. When the browser reached the device through a
			// different address, the session must advertise that address; it is derived from the Host
			// header above, so a client-sent value is never used for local sessions.
			if localExternalIP != "" {
				req.IP = localExternalIP
			}

			metricConnectionSessionRequestCount.WithLabelValues(sourceType, source).Inc()
			metricConnectionLastSessionRequestTimestamp.WithLabelValues(sourceType, source).SetToCurrentTime()
			err = handleSessionRequest(runCtx, wsCon, req, source, authSession, &l)
			if err != nil {
				l.Warn().Str("error", err.Error()).Msg("error starting new session")
				continue
			}
		} else if message.Type == "new-ice-candidate" {
			l.Info().Str("data", string(message.Data)).Msg("The client sent us a new ICE candidate")
			var candidate webrtc.ICECandidateInit

			// Attempt to unmarshal as a ICECandidateInit
			if err := json.Unmarshal(message.Data, &candidate); err != nil {
				l.Warn().Str("error", err.Error()).Msg("unable to parse incoming ICE candidate data")
				continue
			}

			if candidate.Candidate == "" {
				l.Warn().Msg("empty incoming ICE candidate, skipping")
				continue
			}

			l.Info().Str("data", fmt.Sprintf("%v", candidate)).Msg("unmarshalled incoming ICE candidate")

			current := currentSession.Load()
			if current == nil {
				l.Warn().Msg("no current session, skipping incoming ICE candidate")
				continue
			}

			l.Info().Str("data", fmt.Sprintf("%v", candidate)).Msg("adding incoming ICE candidate to current session")
			if err = current.peerConnection.AddICECandidate(candidate); err != nil {
				l.Warn().Str("error", err.Error()).Msg("failed to add incoming ICE candidate to our peer connection")
			}
		}
	}
}

func checkAuthRateLimit(c *gin.Context) bool {
	if allowed, wait := CheckRateLimit(c.ClientIP()); !allowed {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": fmt.Sprintf("Too many failed attempts. Please try again in %s", wait.Round(time.Second)),
		})
		return false
	}
	if allowed, wait := CheckGlobalRateLimit(); !allowed {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": fmt.Sprintf("Too many failed attempts on this device. Please try again in %s", wait.Round(time.Second)),
		})
		return false
	}
	return true
}

// Recheck the session inside the transaction: it may have been revoked since
// protectedMiddleware ran. On success the caller must unlock configLock.
func lockLocalAuthConfig(c *gin.Context) bool {
	configLock.Lock()
	if config.LocalAuthMode != "noPassword" && !validLocalSession(cookieValue(c, localAuthCookieName(c.Request))) {
		configLock.Unlock()
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return false
	}
	return true
}

func handleLogin(c *gin.Context) {
	var req LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}

	configLock.Lock()
	defer configLock.Unlock()

	if config.LocalAuthMode == "noPassword" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Login is disabled in noPassword mode"})
		return
	}

	ip := c.ClientIP()
	if !checkAuthRateLimit(c) {
		return
	}

	err := bcrypt.CompareHashAndPassword([]byte(config.HashedPassword), []byte(req.Password))
	if err != nil {
		RecordFailure(ip)
		RecordGlobalFailure()
		// record the address the connection actually came from, the headers are
		// client-controlled metadata
		logger.Warn().Str("ip", ip).Str("remoteAddr", c.Request.RemoteAddr).Msg("local login failed")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid password"})
		return
	}

	// A correct password is only half of a two-factor login. Neither
	// RecordSuccess nor RecordGlobalSuccess runs here on purpose: the failure
	// budgets must keep counting until the code is verified too, otherwise
	// submitting the right password would reset them on every try and hand out an
	// unlimited number of guesses at the second factor.
	if config.TotpEnabled {
		challenge, challengeErr := newTotpChallenge()
		if challengeErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create login challenge"})
			return
		}

		c.JSON(http.StatusOK, LoginResponse{
			Message:      "Password accepted, enter the code from your authenticator app",
			TotpRequired: true,
			Challenge:    challenge,
		})
		return
	}

	RecordSuccess(ip)
	RecordGlobalSuccess()

	token, err := newLocalSession()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create session"})
		return
	}

	setAuthCookie(c, token)

	c.JSON(http.StatusOK, gin.H{"message": "Login successful"})
}

func handleLogout(c *gin.Context) {
	if !lockLocalAuthConfig(c) {
		return
	}
	defer configLock.Unlock()

	if _, ok := pendingTotpSecret(cookieValue(c, localAuthCookieName(c.Request))); ok {
		clearPendingTotpSecret()
	}
	dropLocalSession(cookieValue(c, localAuthCookieName(c.Request)))
	clearAuthCookie(c)
	c.JSON(http.StatusOK, gin.H{"message": "Logout successful"})
}

// handleTotpLogin verifies the second login step. The password step handed out
// a challenge; this step consumes it together with either a six digit code or
// one of the recovery codes. Codes and recovery codes are checked against the
// same failure budgets as a password, so neither can be brute forced faster
// than the other.
func handleTotpLogin(c *gin.Context) {
	var req TotpLoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if (req.Code == "") == (req.RecoveryCode == "") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Provide exactly one verification code or recovery code"})
		return
	}

	configLock.Lock()
	defer configLock.Unlock()

	if config.LocalAuthMode == "noPassword" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Login is disabled in noPassword mode"})
		return
	}
	if !config.TotpEnabled {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Two-factor authentication is not enabled"})
		return
	}

	ip := c.ClientIP()
	if !checkAuthRateLimit(c) {
		return
	}

	// The challenge lives in memory only, so it is gone after a restart and no
	// half-finished login survives one.
	if !validTotpChallenge(req.Challenge) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Login attempt expired, please sign in again"})
		return
	}

	backup := snapshotLocalAuth()
	verified := false
	if req.RecoveryCode != "" {
		remaining, err := consumeRecoveryCode(config.TotpRecoveryCodes, req.RecoveryCode)
		if err == nil {
			verified = true
			config.TotpRecoveryCodes = remaining
		}
	} else if step, ok := verifyTOTP(config.TotpSecret, req.Code, config.TotpLastStep, time.Now()); ok {
		verified = true
		// Persist the step that was just consumed. Without it the same code
		// would stay valid for the rest of its window and could be replayed.
		config.TotpLastStep = step
	}

	if !verified {
		RecordFailure(ip)
		RecordGlobalFailure()
		logger.Warn().Str("ip", ip).Str("remoteAddr", c.Request.RemoteAddr).Msg("local login: invalid two-factor code")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid code"})
		return
	}
	if err := saveConfigLocked(); err != nil {
		backup.restore()
		logger.Error().Err(err).Msg("failed to persist consumed second factor")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save configuration"})
		return
	}
	if req.RecoveryCode != "" {
		logger.Warn().Str("ip", ip).Int("remaining", len(config.TotpRecoveryCodes)).Msg("local login: recovery code used")
	}

	RecordSuccess(ip)
	RecordGlobalSuccess()
	// Single use: a challenge that already produced a session must not produce a
	// second one. A typo keeps the challenge alive, the budgets above still
	// bound how often it may be tried.
	dropTotpChallenge(req.Challenge)

	token, err := newLocalSession()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create session"})
		return
	}

	setAuthCookie(c, token)

	c.JSON(http.StatusOK, gin.H{"message": "Login successful"})
}

func handleTotpStatus(c *gin.Context) {
	if !lockLocalAuthConfig(c) {
		return
	}
	defer configLock.Unlock()

	c.JSON(http.StatusOK, TotpStatusResponse{
		Enabled:           config.TotpEnabled,
		RecoveryCodesLeft: len(config.TotpRecoveryCodes),
		DeviceTime:        time.Now().Format(time.RFC3339),
	})
}

// handleTotpSetup starts an enrollment and returns the otpauth URI to scan. The
// secret is held in memory until a code from the app proves it arrived; a
// half-finished enrollment therefore never touches flash.
func handleTotpSetup(c *gin.Context) {
	var req TotpSetupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if !lockLocalAuthConfig(c) {
		return
	}
	defer configLock.Unlock()

	if config.LocalAuthMode != "password" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Two-factor authentication requires password mode"})
		return
	}
	if config.TotpEnabled {
		c.JSON(http.StatusConflict, gin.H{"error": "Two-factor authentication is already enabled"})
		return
	}
	if !checkAuthRateLimit(c) {
		return
	}

	// Asking for the password again keeps a session left open on someone else's
	// screen from silently binding a new phone.
	ip := c.ClientIP()
	if err := bcrypt.CompareHashAndPassword([]byte(config.HashedPassword), []byte(req.Password)); err != nil {
		RecordFailure(ip)
		RecordGlobalFailure()
		logger.Warn().Str("ip", ip).Msg("totp setup rejected: invalid password")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid password"})
		return
	}
	secret, err := generateTOTPSecret()
	if err != nil {
		logger.Error().Err(err).Msg("failed to generate totp secret")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate secret"})
		return
	}

	setPendingTotpSecret(secret, cookieValue(c, localAuthCookieName(c.Request)))

	c.JSON(http.StatusOK, TotpSetupResponse{
		OtpauthURL: totpProvisioningURI(secret, GetDeviceID()),
		Secret:     secret,
		DeviceTime: time.Now().Format(time.RFC3339),
	})
}

// handleTotpActivate confirms the enrollment. It is the point where the second
// factor actually turns on, and the only time the recovery codes are returned:
// only their hashes are stored.
func handleTotpActivate(c *gin.Context) {
	var req TotpActivateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if !lockLocalAuthConfig(c) {
		return
	}
	defer configLock.Unlock()

	if config.LocalAuthMode != "password" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Two-factor authentication requires password mode"})
		return
	}
	if config.TotpEnabled {
		c.JSON(http.StatusConflict, gin.H{"error": "Two-factor authentication is already enabled"})
		return
	}
	if !checkAuthRateLimit(c) {
		return
	}

	secret, ok := pendingTotpSecret(cookieValue(c, localAuthCookieName(c.Request)))
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No two-factor enrollment in progress"})
		return
	}

	ip := c.ClientIP()
	// lastAccepted is 0 here: the code proves the secret arrived, it is not a
	// login, so the replay guard does not apply yet.
	step, valid := verifyTOTP(secret, req.Code, 0, time.Now())
	if !valid {
		RecordFailure(ip)
		RecordGlobalFailure()
		logger.Warn().Str("ip", ip).Msg("totp activation rejected: invalid code")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid code"})
		return
	}

	codes, hashes, err := generateRecoveryCodes()
	if err != nil {
		logger.Error().Err(err).Msg("failed to generate recovery codes")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate recovery codes"})
		return
	}

	backup := snapshotLocalAuth()
	config.TotpEnabled = true
	config.TotpSecret = secret
	config.TotpLastStep = step
	config.TotpRecoveryCodes = hashes
	if err := saveConfigLocked(); err != nil {
		backup.restore()
		logger.Error().Err(err).Msg("failed to persist totp enrollment")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save configuration"})
		return
	}

	clearPendingTotpSecret()
	RecordSuccess(ip)
	RecordGlobalSuccess()
	logger.Info().Msg("two-factor authentication enabled")

	c.JSON(http.StatusOK, TotpActivateResponse{RecoveryCodes: codes})
}

// handleTotpDisable turns the second factor off. It requires a valid code, or a
// recovery code, so a stolen session alone cannot remove the factor it exists
// to stop.
func handleTotpDisable(c *gin.Context) {
	var req TotpDisableRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if !lockLocalAuthConfig(c) {
		return
	}
	defer configLock.Unlock()

	if !config.TotpEnabled {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Two-factor authentication is not enabled"})
		return
	}
	if !checkAuthRateLimit(c) {
		return
	}

	ip := c.ClientIP()
	// lastAccepted is 0 so the code from the login that just happened still
	// works here; the request is already behind a logged-in session.
	if !verifySecondFactor(req.Code, req.RecoveryCode) {
		RecordFailure(ip)
		RecordGlobalFailure()
		logger.Warn().Str("ip", ip).Msg("totp disable rejected: invalid code")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid code"})
		return
	}

	backup := snapshotLocalAuth()
	clearTotpConfigLocked()
	if err := saveConfigLocked(); err != nil {
		backup.restore()
		logger.Error().Err(err).Msg("failed to persist totp removal")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save configuration"})
		return
	}

	dropAllTotpChallenges()
	clearPendingTotpSecret()
	RecordSuccess(ip)
	RecordGlobalSuccess()
	logger.Info().Msg("two-factor authentication disabled")

	c.JSON(http.StatusOK, gin.H{"message": "Two-factor authentication disabled"})
}

// verifySecondFactor reports whether code or recoveryCode matches the stored
// second factor. It consumes nothing: it answers "is this the right credential"
// for the management endpoints, where the caller decides what to persist. Both
// checks ignore the replay guard on purpose, the requests are already behind an
// authenticated session.
func verifySecondFactor(code, recoveryCode string) bool {
	if (code == "") == (recoveryCode == "") {
		return false
	}
	if recoveryCode != "" {
		_, err := consumeRecoveryCode(config.TotpRecoveryCodes, recoveryCode)
		return err == nil
	}

	_, ok := verifyTOTP(config.TotpSecret, code, 0, time.Now())
	return ok
}

// maxProfileSeconds caps how long /debug/pprof/profile and /debug/pprof/trace may
// sample the CPU. The device has a single core, so a long profile makes it unusable.
const maxProfileSeconds = 10

// devModeOnlyMiddleware gates the debug endpoints (pprof, metrics). Developer mode
// must be enabled. Password-protected setups additionally require the WebUI session
// cookie, while noPassword setups are let through so the debug panel stays usable.
func devModeOnlyMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		devModeState, err := rpcGetDevModeState()
		if err != nil || !devModeState.Enabled {
			// Answer 404 so the endpoints do not advertise their existence.
			c.AbortWithStatus(http.StatusNotFound)
			return
		}

		configLock.Lock()
		allowed := config.LocalAuthMode == "noPassword" || validLocalSession(cookieValue(c, localAuthCookieName(c.Request)))
		configLock.Unlock()
		if !allowed {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}

		c.Next()
	}
}

// clampProfileSeconds rewrites the seconds query parameter so a single request cannot
// sample the CPU for longer than maxSeconds. pprof defaults to 30s when the parameter
// is missing, so the default has to be clamped as well.
func clampProfileSeconds(handler http.HandlerFunc, maxSeconds int) gin.HandlerFunc {
	return func(c *gin.Context) {
		query := c.Request.URL.Query()
		seconds := maxSeconds
		if raw := query.Get("seconds"); raw != "" {
			if requested, err := strconv.Atoi(raw); err == nil && requested > 0 && requested < seconds {
				seconds = requested
			}
		}
		query.Set("seconds", strconv.Itoa(seconds))
		c.Request.URL.RawQuery = query.Encode()

		handler(c.Writer, c.Request)
	}
}

func protectedMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		configLock.Lock()
		allowed := config.LocalAuthMode == "noPassword" || validLocalSession(cookieValue(c, localAuthCookieName(c.Request)))
		configLock.Unlock()
		if !allowed {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			c.Abort()
			return
		}

		c.Next()
	}
}

func sendErrorJsonThenAbort(c *gin.Context, status int, message string) {
	c.JSON(status, gin.H{"error": message})
	c.Abort()
}

// Port of upstream #1886: origin and content-type hardening for the JSON API.

func localAuthCookieName(r *http.Request) string {
	if r.TLS != nil {
		return "__Secure-authToken"
	}
	return "authToken"
}

func sameOriginMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if !originMatchesHost(c.Request) {
				sendErrorJsonThenAbort(c, http.StatusForbidden, "Requests from another origin are not accepted")
				return
			}
		}
		c.Next()
	}
}

func originMatchesHost(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

func jsonBodyMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
		if err != nil || mediaType != gin.MIMEJSON {
			sendErrorJsonThenAbort(c, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
			return
		}
		c.Next()
	}
}

func basicAuthProtectedMiddleware(requireDeveloperMode bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if requireDeveloperMode {
			devModeState, err := rpcGetDevModeState()
			if err != nil {
				sendErrorJsonThenAbort(c, http.StatusInternalServerError, "Failed to get developer mode state")
				return
			}

			if !devModeState.Enabled {
				sendErrorJsonThenAbort(c, http.StatusUnauthorized, "Developer mode is not enabled")
				return
			}
		}

		if !checkBasicAuth(c) {
			return
		}

		c.Next()
	}
}

func checkBasicAuth(c *gin.Context) bool {
	configLock.Lock()
	defer configLock.Unlock()

	if config.LocalAuthMode == "noPassword" {
		sendErrorJsonThenAbort(c, http.StatusForbidden, "The resource is not available in noPassword mode")
		return false
	}
	if config.TotpEnabled {
		sendErrorJsonThenAbort(c, http.StatusForbidden, "The resource is not available while two-factor authentication is enabled")
		return false
	}
	_, password, ok := c.Request.BasicAuth()
	if !ok {
		c.Header("WWW-Authenticate", "Basic realm=\"KVM\"")
		sendErrorJsonThenAbort(c, http.StatusUnauthorized, "Basic auth is required")
		return false
	}
	if !checkAuthRateLimit(c) {
		c.Abort()
		return false
	}
	ip := c.ClientIP()
	if err := bcrypt.CompareHashAndPassword([]byte(config.HashedPassword), []byte(password)); err != nil {
		RecordFailure(ip)
		RecordGlobalFailure()
		sendErrorJsonThenAbort(c, http.StatusUnauthorized, "Invalid password")
		return false
	}
	RecordSuccess(ip)
	return true
}

func getBindAddress(listenPort int) string {
	// Determine the binding address based on the config
	bindAddress := fmt.Sprintf(":%d", listenPort) // Default to all interfaces
	if config.LocalLoopbackOnly {
		bindAddress = fmt.Sprintf("localhost:%d", listenPort) // Loopback only (both IPv4 and IPv6)
	}
	return bindAddress
}

func RunWebServer() {
	r := setupRouter()

	// Determine the binding address based on the config
	bindAddress := getBindAddress(80) // default port

	logger.Info().Str("bindAddress", bindAddress).Bool("loopbackOnly", config.LocalLoopbackOnly).Msg("Starting web server")
	err := r.Run(bindAddress)
	if err != nil {
		panic(err)
	}
}

func handleDevice(c *gin.Context) {
	configLock.Lock()
	defer configLock.Unlock()

	response := LocalDevice{
		AuthMode:     &config.LocalAuthMode,
		DeviceID:     GetDeviceID(),
		LoopbackOnly: config.LocalLoopbackOnly,
		TotpEnabled:  config.TotpEnabled,
	}

	c.JSON(http.StatusOK, response)
}

func handleCreatePassword(c *gin.Context) {
	var req SetPasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.Password == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	if !lockLocalAuthConfig(c) {
		return
	}
	defer configLock.Unlock()

	if config.HashedPassword != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Password already set"})
		return
	}

	// We only allow users with noPassword mode to set a new password
	// Users with password mode are not allowed to set a new password without providing the old password
	// We have a PUT endpoint for changing the password, use that instead
	if config.LocalAuthMode != "noPassword" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Password mode is not enabled"})
		return
	}

	if len(req.Password) > MaxPasswordLength {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Password must be at most 72 characters"})
		return
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to hash password"})
		return
	}

	backup := snapshotLocalAuth()
	config.HashedPassword = string(hashedPassword)
	config.LocalAuthToken = ""
	config.LocalAuthMode = "password"
	clearTotpConfigLocked()
	if err := saveConfigLocked(); err != nil {
		backup.restore()
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save configuration"})
		return
	}
	dropAllLocalSessions()
	dropAllTotpChallenges()
	clearPendingTotpSecret()

	token, err := newLocalSession()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create session"})
		return
	}
	setAuthCookie(c, token)

	c.JSON(http.StatusCreated, gin.H{"message": "Password set successfully"})
}

func handleUpdatePassword(c *gin.Context) {
	var req ChangePasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.OldPassword == "" || req.NewPassword == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	if !lockLocalAuthConfig(c) {
		return
	}
	defer configLock.Unlock()

	if config.HashedPassword == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Password is not set"})
		return
	}

	// We only allow users with password mode to change their password
	// Users with noPassword mode are not allowed to change their password
	if config.LocalAuthMode != "password" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Password mode is not enabled"})
		return
	}
	if !checkAuthRateLimit(c) {
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(config.HashedPassword), []byte(req.OldPassword)); err != nil {
		RecordFailure(c.ClientIP())
		RecordGlobalFailure()
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Incorrect old password"})
		return
	}

	if len(req.NewPassword) > MaxPasswordLength {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Password must be at most 72 characters"})
		return
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to hash new password"})
		return
	}

	backup := snapshotLocalAuth()
	config.HashedPassword = string(hashedPassword)
	config.LocalAuthToken = ""
	if err := saveConfigLocked(); err != nil {
		backup.restore()
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save configuration"})
		return
	}

	// rotating the password must log out every session opened with the old one
	dropAllLocalSessions()
	dropAllTotpChallenges()
	clearPendingTotpSecret()
	// A password-only management request must not reset the second-factor budget.
	if !config.TotpEnabled {
		RecordSuccess(c.ClientIP())
		RecordGlobalSuccess()
	}

	token, err := newLocalSession()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create session"})
		return
	}
	setAuthCookie(c, token)

	c.JSON(http.StatusOK, gin.H{"message": "Password updated successfully"})
}

func handleDeletePassword(c *gin.Context) {
	var req PasswordWithTotpRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.Password == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	if !lockLocalAuthConfig(c) {
		return
	}
	defer configLock.Unlock()

	if config.HashedPassword == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Password is not set"})
		return
	}

	if config.LocalAuthMode != "password" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Password mode is not enabled"})
		return
	}
	if !checkAuthRateLimit(c) {
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(config.HashedPassword), []byte(req.Password)); err != nil {
		RecordFailure(c.ClientIP())
		RecordGlobalFailure()
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Incorrect password"})
		return
	}

	// Turning password mode off disables the second factor with it, so the code
	// is part of this request. Otherwise the password alone would be enough to
	// drop the factor that exists to stop exactly that.
	if config.TotpEnabled && !verifySecondFactor(req.Code, req.RecoveryCode) {
		RecordFailure(c.ClientIP())
		RecordGlobalFailure()
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid code"})
		return
	}

	// Disable password
	backup := snapshotLocalAuth()
	config.HashedPassword = ""
	config.LocalAuthToken = ""
	config.LocalAuthMode = "noPassword"
	// The second factor cannot guard a login that no longer asks for a password.
	clearTotpConfigLocked()
	if err := saveConfigLocked(); err != nil {
		backup.restore()
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save configuration"})
		return
	}

	dropAllLocalSessions()
	dropAllTotpChallenges()
	clearPendingTotpSecret()
	RecordSuccess(c.ClientIP())
	RecordGlobalSuccess()
	clearAuthCookie(c)

	c.JSON(http.StatusOK, gin.H{"message": "Password disabled successfully"})
}

func handleDeviceStatus(c *gin.Context) {
	configLock.Lock()
	defer configLock.Unlock()

	response := DeviceStatus{
		IsSetup: config.LocalAuthMode != "",
	}

	c.JSON(http.StatusOK, response)
}

func handleDeviceUIConfig(c *gin.Context) {
	config, _ := json.Marshal(gin.H{
		"DEVICE_VERSION": builtAppVersion,
	})
	if config == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to marshal config"})
		return
	}

	response := fmt.Sprintf("window.KVM_CONFIG = %s;", config)

	c.Data(http.StatusOK, "text/javascript; charset=utf-8", []byte(response))
}

func handleSetup(c *gin.Context) {
	// Port of upstream #1271: the setup endpoint is publicly reachable on
	// unconfigured devices, so rate-limit failed attempts with the same
	// per-IP limiter used for login.
	ip := c.ClientIP()
	if allowed, retryAfter := CheckRateLimit(ip); !allowed {
		secs := int(retryAfter.Seconds())
		c.Header("Retry-After", fmt.Sprintf("%d", secs))
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error":       "Too many failed attempts. Please try again later.",
			"retry_after": secs,
		})
		return
	}

	var req SetupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		RecordFailure(ip)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}

	configLock.Lock()
	defer configLock.Unlock()

	// Check if the device is already set up
	if config.LocalAuthMode != "" || config.HashedPassword != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Device is already set up"})
		return
	}

	if req.LocalAuthMode != "password" && req.LocalAuthMode != "noPassword" {
		RecordFailure(ip)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid localAuthMode"})
		return
	}

	var passwordHash string
	if req.LocalAuthMode == "password" {
		if req.Password == "" {
			RecordFailure(ip)
			c.JSON(http.StatusBadRequest, gin.H{"error": "Password is required for password mode"})
			return
		}

		// Port of upstream #1185/#1290 bounds (72 is bcrypt's input limit).
		if len(req.Password) < MinPasswordLength {
			RecordFailure(ip)
			c.JSON(http.StatusBadRequest, gin.H{"error": "Password must be at least 8 characters"})
			return
		}
		if len(req.Password) > MaxPasswordLength {
			RecordFailure(ip)
			c.JSON(http.StatusBadRequest, gin.H{"error": "Password must be at most 72 characters"})
			return
		}

		// Hash the password
		hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to hash password"})
			return
		}

		passwordHash = string(hashedPassword)
	}

	backup := snapshotLocalAuth()
	config.LocalAuthMode = req.LocalAuthMode
	config.HashedPassword = passwordHash
	config.LocalAuthToken = ""
	clearTotpConfigLocked()
	err := saveConfigLocked()
	if err != nil {
		backup.restore()
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save config"})
		return
	}
	dropAllLocalSessions()
	dropAllTotpChallenges()
	clearPendingTotpSecret()

	if config.LocalAuthMode == "password" {
		token, tokenErr := newLocalSession()
		if tokenErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create session"})
			return
		}
		setAuthCookie(c, token)
	}

	c.JSON(http.StatusOK, gin.H{"message": "Device setup completed successfully"})
}

func handleRpcRequest(c *gin.Context) {
	var req JSONRPCRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		if isBodyTooLarge(err) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body too large"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON RPC request"})
		return
	}
	sessionID := c.GetHeader("X-Session-ID")
	if sessionID == "" {
		var err error
		sessionID, err = c.Cookie("httpSessionId")
		if err != nil || sessionID == "" {
			sessionID = uuid.New().String()
			c.SetCookie("httpSessionId", sessionID, 7*24*60*60, "/", "", false, false)
		}
	}

	var event *JSONRPCEvent

	httpSessionMu.Lock()
	if httpSessionSeenVersions == nil {
		httpSessionSeenVersions = make(map[string]int64)
	}

	if invalidHTTPSessions == nil {
		invalidHTTPSessions = make(map[string]bool)
	}

	invalid := false

	if req.Method == "confirmOtherSession" {
		httpSessionLockVersion++
		currentHTTPSessionID = sessionID
		httpSessionToNotify = ""
		httpSessionSeenVersions[sessionID] = httpSessionLockVersion

		for id := range httpSessionSeenVersions {
			if id == sessionID {
				delete(invalidHTTPSessions, id)
				continue
			}
			invalidHTTPSessions[id] = true
		}

		//logger.Info().
		//	Str("sessionID", sessionID).
		//	Str("currentHTTPSessionID", currentHTTPSessionID).
		//	Str("httpSessionToNotify", httpSessionToNotify).
		//	Int64("httpSessionLockVersion", httpSessionLockVersion).
		//	Str("rpcMethod", req.Method).
		//	Msg("handleRpcRequest confirmOtherSession")
	} else {
		if invalidHTTPSessions[sessionID] {
			invalid = true
			event = &JSONRPCEvent{
				JSONRPC: "2.0",
				Method:  "sessionInvalidated",
			}
		} else {
			if _, ok := httpSessionSeenVersions[sessionID]; !ok {
				httpSessionSeenVersions[sessionID] = httpSessionLockVersion
			}

			//logger.Info().
			//	Str("sessionID", sessionID).
			//	Str("currentHTTPSessionID", currentHTTPSessionID).
			//	Str("httpSessionToNotify", httpSessionToNotify).
			//	Int64("httpSessionLockVersion", httpSessionLockVersion).
			//	Str("rpcMethod", req.Method).
			//	Msg("handleRpcRequest before session check")

			if currentHTTPSessionID == "" {
				currentHTTPSessionID = sessionID
			} else if sessionID == httpSessionToNotify {
				event = &JSONRPCEvent{
					JSONRPC: "2.0",
					Method:  "otherSessionConnected",
				}
				httpSessionToNotify = ""
			} else if sessionID != currentHTTPSessionID {
				if version, ok := httpSessionSeenVersions[sessionID]; ok && version >= httpSessionLockVersion {
					httpSessionToNotify = currentHTTPSessionID
					currentHTTPSessionID = sessionID
				}
			}

			//logger.Info().
			//	Str("sessionID", sessionID).
			//	Str("currentHTTPSessionID", currentHTTPSessionID).
			//	Str("httpSessionToNotify", httpSessionToNotify).
			//	Int64("httpSessionLockVersion", httpSessionLockVersion).
			//	Bool("hasEvent", event != nil).
			//	Str("rpcMethod", req.Method).
			//	Msg("handleRpcRequest after session check")
		}
	}
	httpSessionMu.Unlock()

	if invalid {
		if isJSONRPCNotification(req) {
			c.Status(http.StatusNoContent)
			return
		}

		response := JSONRPCResponse{
			JSONRPC: "2.0",
			Error: map[string]interface{}{
				"code":    -32001,
				"message": "Session invalidated",
			},
			ID: req.ID,
		}

		if event != nil {
			c.JSON(http.StatusOK, gin.H{
				"response": response,
				"event":    event,
			})
			return
		}

		c.JSON(http.StatusOK, response)
		return
	}

	response, _ := DispatchRPCRequest(req, cookieValue(c, localAuthCookieName(c.Request)))

	if isJSONRPCNotification(req) {
		c.Status(http.StatusNoContent)
		return
	}

	if event != nil {
		c.JSON(http.StatusOK, gin.H{
			"response": response,
			"event":    event,
		})
		return
	}

	c.JSON(http.StatusOK, response)
}

func handleGetIceServers(c *gin.Context) {
	LoadConfig()
	servers, err := rpcGetIceServers()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"iceServers": servers})
}

func handleVideoStream(c *gin.Context) {
	logger.Info().Msg("HTTP video stream request received")

	c.Header("Content-Type", "video/x-h264")
	c.Writer.Header().Set("X-Content-Type-Options", "nosniff")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")

	// Flush headers immediately so client knows the connection is established
	c.Writer.Flush()
	logger.Info().Msg("HTTP video stream headers flushed, waiting for video data")

	id, ch := videoBroadcaster.Subscribe()
	logger.Info().Str("subscriber_id", id).Msg("subscribed to video broadcaster")
	defer func() {
		videoBroadcaster.Unsubscribe(id)
		logger.Info().Str("subscriber_id", id).Msg("unsubscribed from video broadcaster")
	}()

	ctx := c.Request.Context()
	frameCount := 0

	for {
		select {
		case frame, ok := <-ch:
			if !ok {
				logger.Info().Int("total_frames", frameCount).Msg("video broadcaster channel closed")
				return
			}
			data := frame.Data()
			frameCount++
			if frameCount == 1 {
				logger.Info().Int("size", len(data)).Msg("first video frame received")
			}
			if _, err := c.Writer.Write(data); err != nil {
				logger.Warn().Err(err).Int("total_frames", frameCount).Msg("error writing video data")
				frame.Release()
				return
			}
			c.Writer.Flush()
			frame.Release()
		case <-ctx.Done():
			logger.Info().Int("total_frames", frameCount).Msg("client disconnected")
			return
		}
	}
}

func handleSessionRequest(
	ctx context.Context,
	c *websocket.Conn,
	req WebRTCSessionRequest,
	source string,
	authSession string,
	scopedLogger *zerolog.Logger,
) error {
	var sourceType = "local"

	timer := prometheus.NewTimer(
		prometheus.ObserverFunc(func(v float64) {
			metricConnectionLastSessionRequestDuration.WithLabelValues(sourceType, source).Set(v)
			metricConnectionSessionRequestDuration.WithLabelValues(sourceType, source).Observe(v)
		}),
	)
	defer timer.ObserveDuration()

	session, err := newSession(SessionConfig{
		ws:          c,
		authSession: authSession,
		LocalIP:     req.IP,
		ICEServers:  req.ICEServers,
		Logger:      scopedLogger,
	})
	if err != nil {
		_ = wsjson.Write(context.Background(), c, gin.H{"error": err})
		return err
	}

	sd, err := session.ExchangeOffer(req.Sd)
	if err != nil {
		_ = session.peerConnection.Close()
		_ = wsjson.Write(context.Background(), c, gin.H{"error": err})
		return err
	}
	if previous := currentSession.Swap(session); previous != nil {
		writeJSONRPCEvent("otherSessionConnected", nil, previous)
		peerConn := previous.peerConnection
		go func() {
			time.Sleep(1 * time.Second)
			_ = peerConn.Close()
		}()
	}

	logger.Info().Interface("session", session).Msg("new session accepted")
	logger.Trace().Interface("session", session).Msg("new session accepted")
	_ = wsjson.Write(context.Background(), c, gin.H{"type": "answer", "data": sd})
	return nil
}

// maxRequestBodyBytes caps how much of a request body the server will read.
// Every JSON control request is a few KiB; the largest legitimate JSON payload
// is a base64 storage paste of a few hundred KiB, so 1 MiB is generous. Without
// a cap a client can make the device buffer an arbitrary amount of memory, and
// the oversized body is rejected before authentication runs so it costs no
// cycles.
const maxRequestBodyBytes = 1 << 20

// maxUploadBytes caps the streaming upload routes that write to a fixed medium.
// Their handlers write straight to disk instead of buffering, so the cap only
// bounds how much a single session can put on that medium, not memory. Firmware
// images are tens of MiB.
const maxUploadBytes = 512 << 20

// maxStorageUploadBytes is the ceiling for the storage uploads, whose real cap is
// the free space of the medium they target. The ceiling keeps one request from
// reserving the whole of a very large card.
const maxStorageUploadBytes = 64 << 30

// storageUploadRoute serves two media: the eMMC share folder and the SD card. Its
// body cap is therefore resolved per request from the medium the pending upload
// was opened on, instead of from the route.
const storageUploadRoute = "/storage/upload"

// uploadRoutes stream their bodies to disk and therefore get the upload cap
// instead of the JSON one. Keyed by gin's route pattern.
var uploadRoutes = map[string]int64{
	"/ota/upload":           maxUploadBytes,
	"/ota/upload-local-pkg": maxUploadBytes,
}

// storageUploadLimit returns the body cap for a storage upload. The medium is
// read from the pending upload the start RPC registered, so an eMMC share folder
// upload is limited by /userdata and an SD card upload by the card. An unknown
// uploadId falls back to the generic upload cap; the handler rejects such a body
// anyway.
func storageUploadLimit(uploadId string) int64 {
	info, ok := pendingUploadInfoByID(uploadId)
	if !ok {
		return maxUploadBytes
	}
	capacity, err := uploadCapacity(info.Dir, uploadId, info.AllowLowSpace)
	if err != nil {
		return maxUploadBytes
	}
	if capacity > maxStorageUploadBytes {
		capacity = maxStorageUploadBytes
	}
	// The body carries only the bytes still missing, so a client that names a size
	// smaller than the medium's free space cannot stream the difference.
	if remaining := info.Size - info.AlreadyUploadedBytes; remaining > 0 && remaining < capacity {
		capacity = remaining
	}
	return capacity
}

// storageUploadRejectedMessage explains a refused storage upload. Free space on
// the target medium is the only reason the limiter turns one away before the
// handler runs, so the message names that medium and what is left on it.
func storageUploadRejectedMessage(uploadId string) string {
	dir := imagesFolder
	allowLowSpace := false
	if info, ok := pendingUploadInfoByID(uploadId); ok {
		dir = info.Dir
		allowLowSpace = info.AllowLowSpace
	}
	capacity, err := uploadCapacity(dir, uploadId, allowLowSpace)
	if err != nil {
		return "not enough free space on " + dir
	}
	return fmt.Sprintf("not enough free space on %s: %s available", dir, formatByteCount(capacity))
}

// limitRequestBody rejects oversized requests and hard-caps the reader so a
// body sent without Content-Length (chunked) is bounded as well.
func limitRequestBody(defaultLimit int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit := defaultLimit
		storageUpload := false
		if routeLimit, ok := uploadRoutes[c.FullPath()]; ok {
			limit = routeLimit
		} else if c.FullPath() == storageUploadRoute {
			storageUpload = true
			limit = storageUploadLimit(c.Query("uploadId"))
		}

		if c.Request.ContentLength > limit {
			if storageUpload {
				uploadId := c.Query("uploadId")
				// The start RPC has already opened the .incomplete file. Releasing the
				// entry here keeps the descriptor from leaking; the partial file stays on
				// disk so the client can resume it. Build the message first, it needs the
				// entry to resolve the medium.
				message := storageUploadRejectedMessage(uploadId)
				releasePendingUpload(uploadId)
				c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"error": message})
				return
			}
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body too large"})
			return
		}
		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		}
		c.Next()
	}
}

// isBodyTooLarge reports whether a bind error was caused by the body limit
// rather than by malformed input, so the client gets 413 instead of 400.
func isBodyTooLarge(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}
