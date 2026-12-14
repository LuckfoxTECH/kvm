// Helper process launching. A helper is a long lived child of this process: it
// has to die with the parent even when the parent is killed, and its output has
// to land in the log of its own subsystem instead of the console.

package nativeipc

import (
	"fmt"
	"os/exec"
	"sync"

	"github.com/rs/zerolog"
)

// Launcher returns a Start hook for New that runs the helper binary with its
// stdout and stderr routed into logger.
func Launcher(logger *zerolog.Logger) func(binaryPath string) (*exec.Cmd, error) {
	return func(binaryPath string) (*exec.Cmd, error) {
		cmd := exec.Command(binaryPath)

		// One lock for both pipes: two goroutines appending to the same logger
		// must not interleave a line.
		outputLock := &sync.Mutex{}
		cmd.Stdout = &pipeLogger{mu: outputLock, logger: logger, pipe: "stdout"}
		cmd.Stderr = &pipeLogger{mu: outputLock, logger: logger, pipe: "stderr"}
		cmd.SysProcAttr = procAttr()

		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("failed to start binary: %w", err)
		}
		return cmd, nil
	}
}

// pipeLogger turns one line of helper output into one log entry.
type pipeLogger struct {
	mu     *sync.Mutex
	logger *zerolog.Logger
	pipe   string
}

// Write logs one chunk the helper wrote. A nil logger falls back to a no-op so a
// caller does not have to pass one.
func (w *pipeLogger) Write(p []byte) (n int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.logger == nil {
		return len(p), nil
	}

	// zerolog.Event may only be used until Msg, so the event is built here rather
	// than stored: every child write gets its own.
	w.logger.Info().Str("pipe", w.pipe).Msg(string(p))
	return len(p), nil
}
