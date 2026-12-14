package kvm

import (
	"net/http"
	"os"
	"sync"

	"github.com/gin-gonic/gin"
)

// Developer mode is a single marker file: its existence is the whole state. The
// shell over the terminal channel, the package-install routes and the pprof
// endpoints all stay closed unless it is present, so the check lives here with
// the rest of the host state instead of inside the auth package.

// devModeMu serialises marker updates, so a disable cannot interleave with an
// enable that is still writing the file.
var devModeMu sync.Mutex

// devModeState reports the marker state. A stat failure other than "missing" is
// returned because the WebUI shows the RPC error instead of silently closing the
// feature.
func devModeState() (bool, error) {
	if _, err := os.Stat(devModeFile); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// devModeEnabled reports whether the marker file exists. A stat failure other
// than "missing" keeps the feature closed.
func devModeEnabled() bool {
	enabled, _ := devModeState()
	return enabled
}

// setDevModeState writes or removes the marker. Disabling also revokes live
// terminal sessions, because the capability they were admitted for is gone.
func setDevModeState(enabled bool) error {
	devModeMu.Lock()
	defer devModeMu.Unlock()
	if enabled {
		return os.WriteFile(devModeFile, []byte{}, 0644)
	}
	if err := os.Remove(devModeFile); err != nil && !os.IsNotExist(err) {
		return err
	}

	// Keep re-enabling blocked until pending and live sessions are revoked.
	devTerminal.CloseSessions()
	return nil
}

// clearDevModeOnStartup removes the marker on every boot. The shell and the
// pprof endpoints must never come back by themselves after a restart: whoever
// wants them has to pass the password + second factor check again.
func clearDevModeOnStartup() {
	if !devModeEnabled() {
		return
	}
	if err := setDevModeState(false); err != nil {
		authLogger.Warn().Err(err).Msg("failed to clear developer mode on startup")
		return
	}
	authLogger.Info().Msg("developer mode cleared on startup")
}

// devModeGate refuses the request with 404 when developer mode is off, so the
// endpoint does not advertise its existence.
func devModeGate() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !devModeEnabled() {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		c.Next()
	}
}
