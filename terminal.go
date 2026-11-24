package kvm

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"sync"

	"github.com/coder/websocket"
	"github.com/creack/pty"
	"github.com/gin-gonic/gin"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/unix"
)

type TerminalSize struct {
	Rows int `json:"rows"`
	Cols int `json:"cols"`
}

type terminalSession struct {
	mu           sync.Mutex
	ptmx         *os.File
	cmd          *exec.Cmd
	closed       bool
	closeChannel func()
}

func newTerminalSession(closeChannel func()) *terminalSession {
	devModeMu.Lock()
	defer devModeMu.Unlock()
	if !devModeEnabled() {
		return nil
	}
	session := &terminalSession{closeChannel: closeChannel}
	devTerminals[session] = struct{}{}
	return session
}

func (s *terminalSession) start() (*os.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, os.ErrClosed
	}
	cmd := exec.Command("/bin/sh")
	ptmx, err := pty.Start(cmd)
	if err != nil {
		return nil, err
	}
	// PTYs default to blocking I/O; nonblocking mode lets Close interrupt Read.
	if err := unix.SetNonblock(int(ptmx.Fd()), true); err != nil {
		_ = cmd.Process.Kill()
		_ = ptmx.Close()
		_ = cmd.Wait()
		return nil, err
	}
	s.cmd, s.ptmx = cmd, ptmx
	return ptmx, nil
}

func (s *terminalSession) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.ptmx != nil {
		// Interactive shells give foreground commands their own process group.
		// Use SyscallConn rather than Fd(), which would restore blocking mode.
		if raw, err := s.ptmx.SyscallConn(); err == nil {
			_ = raw.Control(func(fd uintptr) {
				if group, err := unix.IoctlGetInt(int(fd), unix.TIOCGPGRP); err == nil && group > 0 {
					_ = unix.Kill(-group, unix.SIGKILL)
				}
			})
		}
		_ = s.ptmx.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = unix.Kill(-s.cmd.Process.Pid, unix.SIGKILL)
		_ = s.cmd.Process.Kill()
		go func() { _ = s.cmd.Wait() }()
	}
	s.mu.Unlock()

	devModeMu.Lock()
	delete(devTerminals, s)
	devModeMu.Unlock()
	s.closeChannel()
}

func handleTerminalChannel(d *webrtc.DataChannel) {
	scopedLogger := terminalLogger.With().
		Uint16("data_channel_id", *d.ID()).Logger()

	session := newTerminalSession(func() { _ = d.Close() })
	if session == nil {
		_ = d.Close()
		return
	}
	d.OnOpen(func() {
		ptmx, err := session.start()
		if err != nil {
			scopedLogger.Warn().Err(err).Msg("Failed to start pty")
			session.close()
			return
		}

		go func() {
			defer session.close()
			buf := make([]byte, 1024)
			for {
				n, err := ptmx.Read(buf)
				if err != nil {
					if err != io.EOF {
						scopedLogger.Warn().Err(err).Msg("Failed to read from pty")
					}
					break
				}
				err = d.Send(buf[:n])
				if err != nil {
					scopedLogger.Warn().Err(err).Msg("Failed to send pty output")
					break
				}
			}
		}()
	})

	d.OnMessage(func(msg webrtc.DataChannelMessage) {
		session.mu.Lock()
		ptmx := session.ptmx
		closed := session.closed
		session.mu.Unlock()
		if ptmx == nil || closed {
			return
		}
		if msg.IsString {
			maybeJson := bytes.TrimSpace(msg.Data)
			// Cheap check to see if this resembles JSON
			if len(maybeJson) > 1 && maybeJson[0] == '{' && maybeJson[len(maybeJson)-1] == '}' {
				var size TerminalSize
				err := json.Unmarshal(maybeJson, &size)
				if err == nil {
					err = pty.Setsize(ptmx, &pty.Winsize{
						Rows: uint16(size.Rows),
						Cols: uint16(size.Cols),
					})
					if err == nil {
						scopedLogger.Info().Int("rows", size.Rows).Int("cols", size.Cols).Msg("Set terminal size")
						return
					}
				}
				scopedLogger.Warn().Err(err).Msg("Failed to parse terminal size")
			}
		}
		_, err := ptmx.Write(msg.Data)
		if err != nil {
			scopedLogger.Warn().Err(err).Msg("Failed to write to pty")
		}
	})

	d.OnClose(func() {
		session.close()
		scopedLogger.Info().Msg("Terminal channel closed")
	})

	d.OnError(func(err error) {
		scopedLogger.Warn().Err(err).Msg("Terminal channel error")
	})
}

func handleTerminalWS(c *gin.Context) {
	source := c.ClientIP()
	scopedLogger := terminalLogger.With().
		Str("transport", "websocket").
		Str("source", source).
		Logger()

	wsCon, err := websocket.Accept(c.Writer, c.Request, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		c.Status(500)
		return
	}
	session := newTerminalSession(func() { _ = wsCon.CloseNow() })
	if session == nil {
		_ = wsCon.CloseNow()
		return
	}
	defer session.close()

	ptmx, err := session.start()
	if err != nil {
		scopedLogger.Warn().Err(err).Msg("Failed to start pty")
		wsCon.Close(websocket.StatusInternalError, "")
		return
	}

	ctx := c.Request.Context()

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer session.close()
		buf := make([]byte, 1024)
		for {
			n, readErr := ptmx.Read(buf)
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
			maybeJson := bytes.TrimSpace(data)
			if len(maybeJson) > 1 && maybeJson[0] == '{' && maybeJson[len(maybeJson)-1] == '}' {
				var size TerminalSize
				if err := json.Unmarshal(maybeJson, &size); err == nil {
					if err := pty.Setsize(ptmx, &pty.Winsize{
						Rows: uint16(size.Rows),
						Cols: uint16(size.Cols),
					}); err == nil {
						continue
					}
				}
			}
		}

		if _, err := ptmx.Write(data); err != nil {
			break
		}
	}

	session.close()
	<-done
}
