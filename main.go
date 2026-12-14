package kvm

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"kvm/internal/auth"
	"kvm/internal/firewall"
	"kvm/internal/hw"
	"kvm/internal/logging"
	"kvm/internal/mcp"
	"kvm/internal/terminal"
	"kvm/internal/webrtcudp"

	"github.com/Masterminds/semver/v3"
	"github.com/gwatts/rootcerts"
	"github.com/prometheus/client_golang/prometheus"
	versioncollector "github.com/prometheus/client_golang/prometheus/collectors/version"
	"github.com/prometheus/common/version"
)

var appCtx context.Context

// Daemon-wide singletons. Package initialisation orders them by dependency: the
// loggers and the config lock are leaves, the terminal reads the developer-mode
// marker, and the authenticator owns the session table every other component
// validates against.

// devTerminal is the developer-mode shell terminal. The developer-mode gate is
// host state, so the terminal asks the daemon for it on every call.
var devTerminal = terminal.NewShell(&terminal.ShellOptions{
	DevModeEnabled: devModeEnabled,
	Logger:         terminalLogger,
})

// authn is the local authentication state: the session table, the TOTP
// challenges, the failure counters and the developer-mode tickets. It is a
// daemon-wide singleton because a session minted on one endpoint has to be
// accepted on every other one.
var authn = newAuthenticator()

// serialPort is the console serial line. The line mode and the persisted
// connect intent are filled in from the config by loadSerialSettingsFromConfig
// before Start runs.
var serialPort = terminal.NewSerialPort(&terminal.SerialOptions{
	Logger: serialLogger,
})

// hwBox is the board this program runs on. The persisted IO and LED state is
// applied once the config has been loaded, before the rest of main runs.
var hwBox = hw.New(&hw.Options{
	AppCtx:         func() context.Context { return appCtx },
	Logger:         logger,
	WatchdogLogger: watchdogLogger,
})

// newAuthenticator builds the singleton. A bad wiring is a programming mistake,
// not a runtime condition, so it fails loudly at startup.
func newAuthenticator() *auth.Authenticator {
	a, err := auth.New(&auth.Options{
		Logger:     authLogger,
		Config:     authConfigStore{},
		ConfigLock: configLock,
	})
	if err != nil {
		panic(err)
	}
	return a
}

func Main() {
	SyncConfigSD(true)
	if err := LoadConfig(); err != nil {
		logger.Error().Err(err).Msg("failed to load configuration")
		os.Exit(1)
	}
	// Capture the validated values before starting any network services. Raw
	// config edits are saved immediately but only the next startup uses them.
	udpPorts := config.webRTCUDPPorts()
	cleanupStaleLocalPackageOnStartup()
	clearDevModeOnStartup()

	if config.APIKey == "" {
		key, err := generateAPIKey()
		if err != nil {
			logger.Warn().Err(err).Msg("failed to generate API key")
		} else {
			config.APIKey = key
			if err := SaveConfig(); err != nil {
				logger.Warn().Err(err).Msg("failed to save API key to config")
			} else {
				logger.Info().Msg("generated new API key")
			}
		}
	}

	// Seed the MCP live state early: the server itself starts in a goroutine, but
	// the management API can be queried before that.
	initMCP()

	var cancel context.CancelFunc
	appCtx, cancel = context.WithCancel(context.Background())
	defer cancel()

	systemVersionLocal, appVersionLocal, err := GetLocalVersion()
	if err != nil {
		logger.Warn().Err(err).Msg("failed to get local version")
	}

	minRequiredSystemVersion := semver.MustParse("0.1.4")
	isNewEnoughSystem := systemVersionLocal != nil && !systemVersionLocal.LessThan(minRequiredSystemVersion)

	logger.Info().
		Interface("system_version", systemVersionLocal).
		Interface("app_version", appVersionLocal).
		Msg("starting KVM")

	go hwBox.StartWatchdog()
	go confirmCurrentSystem() //A/B system
	if isNewEnoughSystem {
		go setForceHpd()
	}

	http.DefaultClient.Timeout = 1 * time.Minute

	err = rootcerts.UpdateDefaultTransport()
	if err != nil {
		logger.Warn().Err(err).Msg("failed to load Root CA certificates")
	}
	logger.Info().
		Int("ca_certs_loaded", len(rootcerts.Certs())).
		Msg("loaded Root CA certificates")

	// Initialize network
	if err := initNetwork(); err != nil {
		logger.Error().Err(err).Msg("failed to initialize network")
		os.Exit(1)
	}

	if err := firewall.ApplyFirewallConfig(config.Firewall); err != nil {
		logger.Warn().Err(err).Msg("failed to apply firewall config")
	}

	// Initialize time sync
	initTimeSync()
	timeSync.Start()

	// Initialize mDNS
	if err := initMdns(); err != nil {
		logger.Error().Err(err).Msg("failed to initialize mDNS")
		os.Exit(1)
	}
	//if mDNS != nil {
	//	_ = mDNS.SetListenOptions(config.NetworkConfig.GetMDNSMode())
	//	_ = mDNS.SetLocalNames([]string{
	//		networkState.GetHostname(),
	//		networkState.GetFQDN(),
	//	}, true)
	//}

	// Initialize native ctrl socket server
	StartVideoCtrlSocketServer()

	// Initialize native video socket server
	StartVideoDataSocketServer()

	// Set up callbacks for HTTP video stream subscribers
	// When first HTTP subscriber connects and there's no WebRTC session, start video
	videoBroadcaster.onFirstSubscribe = func() {
		if getActiveSessions() == 0 {
			logger.Info().Msg("First HTTP video subscriber connected, starting video stream")
			_ = writeCtrlAction("start_video")
		}
	}
	// When last HTTP subscriber disconnects and there's no WebRTC session, stop video
	videoBroadcaster.onLastUnsubscribe = func() {
		if getActiveSessions() == 0 {
			logger.Info().Msg("Last HTTP video subscriber disconnected, stopping video stream")
			_ = writeCtrlAction("stop_video")
		}
	}

	// Initialize native audio socket server
	StartAudioCtrlSocketServer()

	StartVpnCtrlSocketServer()

	StartDisplayCtrlSocketServer()

	initPrometheus()

	go func() {
		err = ExtractAndRunVideoBin()
		if err != nil {
			logger.Warn().Err(err).Msg("failed to extract and run video bin")
			//TODO: prepare an error message screen buffer to show on kvm screen
		}

		err = ExtractAndRunDisplayBin()
		if err != nil {
			logger.Warn().Err(err).Msg("failed to extract and run display bin")
			//TODO: prepare an error message screen buffer to show on kvm screen
		}

		err = ExtractAndRunAudioBin()
		if err != nil {
			logger.Warn().Err(err).Msg("failed to extract and run audio bin")
			//TODO: prepare an error message screen buffer to show on kvm screen
		}

		err = ExtractAndRunVpnBin()
		if err != nil {
			logger.Warn().Err(err).Msg("failed to extract and run vpn bin")
			//TODO: prepare an error message screen buffer to show on kvm screen
		}
	}()

	if isNewEnoughSystem {
		// initialize usb gadget
		initUsbGadget()

		if err := setInitialVirtualMediaState(); err != nil {
			logger.Warn().Err(err).Msg("failed to set initial virtual media state")
		}

		if err := initImagesFolder(); err != nil {
			logger.Warn().Err(err).Msg("failed to init images folder")
		}
		remountPersistedVirtualMediaState()
		initJiggler()

		initSystemInfo()
		initAutoMountImage()
	}
	// initialize GPIO
	hwBox.Init(hw.Settings{
		IO0:           config.IO0Status,
		IO1:           config.IO1Status,
		LEDGreenMode:  config.LEDGreenMode,
		LEDYellowMode: config.LEDYellowMode,
	})

	// initialize display
	initDisplay()

	// Initialize VPN
	initVPN()

	// Bind against the interfaces after network setup, but before HTTP(S) can
	// accept WebRTC offers.
	transport, transportErr := startWebRTCUDPTransport(context.Background(), udpPorts)
	if transportErr != nil {
		logger.Error().Err(transportErr).Msg("failed to initialize WebRTC UDP transport")
		os.Exit(1)
	}
	webRTCUDPTransport = transport
	defer func() {
		if err := transport.Close(); err != nil {
			logger.Warn().Err(err).Msg("failed to close shared WebRTC UDP listener")
		}
	}()
	logger.Info().Str("mode", string(udpPorts.Mode())).
		Uint16("port_min", udpPorts.Min).Uint16("port_max", udpPorts.Max).
		Msg("WebRTC UDP transport configured")

	go RunWebServer()

	// Local CLI API (unix socket, no auth) and the MCP server (API key auth)
	go func() {
		StartAPIServer(cliAPISocketPath)
	}()

	go func() {
		mcp.Start(mcp.DefaultPort, false)
	}()

	go RunWebSecureServer()
	// Web secure server is started only if TLS mode is enabled
	if config.TLSMode != "" {
		tlsManager.Start()
	}

	serialPort.Start()
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	<-sigs
	logger.Info().Msg("KVM Shutting Down")
}

func startWebRTCUDPTransport(ctx context.Context, ports webrtcudp.Ports) (*webrtcudp.Transport, error) {
	// DHCP can be asynchronous. Only retry when Pion found no usable
	// addresses; a port conflict is reported immediately, without fallback.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		transport, err := webrtcudp.New(ports, logging.GetPionDefaultLoggerFactory())
		if !errors.Is(err, webrtcudp.ErrNoListenAddresses) {
			return transport, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-ticker.C:
		}
	}
}

// prometheus

func initPrometheus() {
	// A Prometheus metrics endpoint.
	version.Version = builtAppVersion
	prometheus.MustRegister(versioncollector.NewCollector("kvm"))
}
