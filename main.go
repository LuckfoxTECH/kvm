package kvm

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/gwatts/rootcerts"
	"kvm/internal/logging"
	"kvm/internal/mcp"
	"kvm/internal/webrtcudp"
)

var appCtx context.Context

func Main() {
	SyncConfigSD(true)
	if err := LoadConfig(); err != nil {
		logger.Error().Err(err).Msg("failed to load configuration")
		os.Exit(1)
	}
	// Capture the validated values before starting any network services. Raw
	// config edits are saved immediately but only the next startup uses them.
	udpPorts := config.webRTCUDPPorts()
	signalCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	cleanupStaleLocalPackageOnStartup()
	disableDevModeOnStartup()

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

	go runWatchdog()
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

	if err := ApplyFirewallConfig(config.Firewall); err != nil {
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
		if actionSessions.Load() == 0 {
			logger.Info().Msg("First HTTP video subscriber connected, starting video stream")
			_ = writeCtrlAction("start_video")
		}
	}
	// When last HTTP subscriber disconnects and there's no WebRTC session, stop video
	videoBroadcaster.onLastUnsubscribe = func() {
		if actionSessions.Load() == 0 {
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
	initGPIO()

	// initialize display
	initDisplay()

	// Initialize VPN
	initVPN()

	// Bind against the interfaces after network setup, but before HTTP(S) can
	// accept WebRTC offers.
	transport, transportErr := startWebRTCUDPTransport(signalCtx, udpPorts)
	if transportErr != nil {
		if signalCtx.Err() != nil {
			return
		}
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
		startWebSecureServer()
	}

	initSerialPort()
	<-signalCtx.Done()
	logger.Info().Msg("KVM Shutting Down")
	//if fuseServer != nil {
	//	err := setMassStorageImage(" ")
	//	if err != nil {
	//		logger.Infof("Failed to unmount mass storage image: %v", err)
	//	}
	//	err = fuseServer.Unmount()
	//	if err != nil {
	//		logger.Infof("Failed to unmount fuse: %v", err)
	//	}

	// os.Exit(0)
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
