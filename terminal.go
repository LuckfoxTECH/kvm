package kvm

// Transport adapters for the two terminal UIs: the developer-mode shell
// and the serial console. internal/terminal owns their separate lifetimes and
// knows nothing about WebSockets or WebRTC data channels; the bridging lives here.

import (
	"io"

	"kvm/internal/terminal"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/pion/webrtc/v4"
)

// ---------------------------------------------------------------------------
// developer-mode terminal
// ---------------------------------------------------------------------------

func handleDevTerminalChannel(d *webrtc.DataChannel) {
	scopedLogger := terminalLogger.With().
		Uint16("data_channel_id", *d.ID()).Logger()

	session, err := devTerminal.NewSession()
	if err != nil {
		scopedLogger.Warn().Err(err).Msg("Failed to register terminal session")
		_ = d.Close()
		return
	}
	closeSession := func() {
		_ = session.Close()
	}

	d.OnOpen(func() {
		if err := session.Start(); err != nil {
			scopedLogger.Warn().Err(err).Msg("Failed to start terminal session")
			closeSession()
			_ = d.Close()
			return
		}

		go func() {
			defer closeSession()
			buf := make([]byte, 1024)
			for {
				n, err := session.Read(buf)
				if err != nil {
					if err != io.EOF {
						scopedLogger.Warn().Err(err).Msg("Failed to read from pty")
					}
					return
				}
				if err := d.Send(buf[:n]); err != nil {
					scopedLogger.Warn().Err(err).Msg("Failed to send pty output")
					return
				}
			}
		}()
	})

	d.OnMessage(func(msg webrtc.DataChannelMessage) {
		if msg.IsString {
			if size, ok := terminal.ParseSize(msg.Data); ok {
				if err := session.Resize(size.Rows, size.Cols); err == nil {
					scopedLogger.Info().Int("rows", size.Rows).Int("cols", size.Cols).Msg("Set terminal size")
					return
				}
				scopedLogger.Warn().Msg("Failed to set terminal size")
			}
		}
		if _, err := session.Write(msg.Data); err != nil {
			scopedLogger.Warn().Err(err).Msg("Failed to write to pty")
		}
	})

	d.OnClose(func() {
		closeSession()
		scopedLogger.Info().Msg("Terminal channel closed")
	})

	d.OnError(func(err error) {
		scopedLogger.Warn().Err(err).Msg("Terminal channel error")
	})

	go func() {
		<-session.Done()
		_ = d.Close()
	}()
}

func handleDevTerminalWS(c *gin.Context) {
	scopedLogger := terminalLogger.With().
		Str("transport", "websocket").
		Str("source", c.ClientIP()).
		Logger()

	wsCon, err := websocket.Accept(c.Writer, c.Request, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		c.Status(500)
		return
	}
	defer func() { _ = wsCon.CloseNow() }()

	session, err := devTerminal.Open()
	if err != nil {
		scopedLogger.Warn().Err(err).Msg("Failed to start terminal session")
		_ = wsCon.Close(websocket.StatusInternalError, "")
		return
	}
	defer func() { _ = session.Close() }()

	go func() {
		<-session.Done()
		_ = wsCon.CloseNow()
	}()

	ctx := c.Request.Context()

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = session.Close() }()
		buf := make([]byte, 1024)
		for {
			n, readErr := session.Read(buf)
			if readErr != nil {
				if readErr != io.EOF {
					scopedLogger.Warn().Err(readErr).Msg("Failed to read from pty")
				}
				return
			}
			if writeErr := wsCon.Write(ctx, websocket.MessageBinary, buf[:n]); writeErr != nil {
				return
			}
		}
	}()

	for {
		msgType, data, readErr := wsCon.Read(ctx)
		if readErr != nil {
			break
		}

		if msgType == websocket.MessageText {
			if size, ok := terminal.ParseSize(data); ok {
				if err := session.Resize(size.Rows, size.Cols); err == nil {
					continue
				}
			}
		}

		if _, err := session.Write(data); err != nil {
			break
		}
	}

	_ = session.Close()
	<-done
}

// ---------------------------------------------------------------------------
// serial console
// ---------------------------------------------------------------------------

func handleSerialChannel(d *webrtc.DataChannel) {
	scopedLogger := serialLogger.With().
		Uint16("data_channel_id", *d.ID()).Logger()

	sub := serialPort.Subscribe()

	d.OnOpen(func() {
		// The port is opened by an explicit Connect only; attaching a viewer must
		// not open the serial line behind the user's back.
		ch, ok := sub.Attach()
		if !ok {
			return
		}

		go func() {
			for data := range ch {
				if err := d.Send(data); err != nil {
					scopedLogger.Warn().Err(err).Msg("Failed to send serial output")
					sub.Detach()
					return
				}
			}
		}()
	})

	d.OnMessage(func(msg webrtc.DataChannelMessage) {
		if err := sub.WriteClientData(msg.IsString, msg.Data); err != nil {
			scopedLogger.Warn().Err(err).Msg("Failed to write to serial")
		}
	})

	d.OnError(func(err error) {
		scopedLogger.Warn().Err(err).Msg("Serial channel error")
	})

	d.OnClose(func() {
		sub.Detach()
		scopedLogger.Info().Msg("Serial channel closed")
	})
}

func handleSerialWS(c *gin.Context) {
	scopedLogger := serialLogger.With().
		Str("transport", "websocket").
		Str("source", c.ClientIP()).
		Logger()

	wsCon, err := websocket.Accept(c.Writer, c.Request, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		c.Status(500)
		return
	}
	defer func() { _ = wsCon.Close(websocket.StatusNormalClosure, "") }()

	scopedLogger.Info().Msg("Serial websocket connected")

	sub := serialPort.Subscribe()
	ch, ok := sub.Attach()
	if !ok {
		_ = wsCon.Close(websocket.StatusInternalError, "")
		return
	}
	defer sub.Detach()

	ctx := c.Request.Context()

	// serial -> websocket
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for data := range ch {
			if err := wsCon.Write(ctx, websocket.MessageBinary, data); err != nil {
				return
			}
		}
	}()

	// websocket -> serial
	for {
		msgType, data, readErr := wsCon.Read(ctx)
		if readErr != nil {
			break
		}
		if err := sub.WriteClientData(msgType == websocket.MessageText, data); err != nil {
			break
		}
	}

	// Detach first so the writer loop ends, then close the connection to unblock
	// a write that is already in flight.
	sub.Detach()
	_ = wsCon.Close(websocket.StatusNormalClosure, "")
	<-writerDone
}
