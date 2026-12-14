// Package uploadlimit bounds the request bodies the HTTP layer will read.
//
// Two kinds of route need different caps: the JSON API only has to keep one
// request from exhausting memory, while the streaming uploads write straight to
// a fixed medium and are bound by that medium's free space. Resolving the second
// cap needs the pending upload the start RPC registered, so this package asks the
// daemon for it through the functions in Options instead of importing it.
package uploadlimit

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
)

// StorageUploadRoute serves two media: the eMMC share folder and the SD card. Its
// body cap is therefore resolved per request from the medium the pending upload
// was opened on, instead of from the route.
const StorageUploadRoute = "/storage/upload"

// PendingInfo is what the limiter needs to know about an in-flight upload.
type PendingInfo struct {
	// Dir is the medium the upload targets.
	Dir string
	// Size is the total body size announced when the upload started.
	Size int64
	// AlreadyUploadedBytes is how much of it reached the medium already.
	AlreadyUploadedBytes int64
	// AllowLowSpace relaxes the free space requirement.
	AllowLowSpace bool
}

// Options are the limits and the device hooks the limiter resolves them with.
type Options struct {
	// UploadCap caps the streaming upload routes that write to a fixed medium.
	// Their handlers write straight to disk instead of buffering, so the cap only
	// bounds how much a single session can put on that medium, not memory.
	UploadCap int64

	// StorageCap is the ceiling for the storage uploads, whose real cap is the
	// free space of the medium they target. The ceiling keeps one request from
	// reserving the whole of a very large card.
	StorageCap int64

	// Routes maps a gin route pattern to its body cap. Upload routes stream their
	// bodies to disk and therefore get the upload cap instead of the JSON one.
	Routes map[string]int64

	// DefaultDir is the medium assumed when the pending upload is unknown.
	DefaultDir string

	// Pending resolves the upload the start RPC registered.
	Pending func(uploadID string) (PendingInfo, bool)

	// Release drops the pending entry after a rejected body, so its descriptor is
	// not leaked. The partial file stays on disk and the client can resume it.
	Release func(uploadID string)

	// Capacity reports the free space left on a medium.
	Capacity func(dir, exclude string, allowLowSpace bool) (int64, error)

	// FormatBytes renders a byte count for the rejection message.
	FormatBytes func(int64) string
}

// Limiter applies the caps to the routes it is given.
type Limiter struct {
	opts Options
}

// New builds a limiter. The routes map is copied so a caller that later mutates
// its own map cannot change the caps under a running server.
func New(opts Options) *Limiter {
	routes := make(map[string]int64, len(opts.Routes))
	for route, cap := range opts.Routes {
		routes[route] = cap
	}
	opts.Routes = routes
	return &Limiter{opts: opts}
}

// Handler rejects oversized requests and hard-caps the reader so a body sent
// without Content-Length (chunked) is bounded as well.
func (l *Limiter) Handler(defaultLimit int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit := defaultLimit
		storageUpload := false
		if routeLimit, ok := l.opts.Routes[c.FullPath()]; ok {
			limit = routeLimit
		} else if c.FullPath() == StorageUploadRoute {
			storageUpload = true
			limit = l.storageLimit(c.Query("uploadId"))
		}

		if c.Request.ContentLength > limit {
			if storageUpload {
				uploadID := c.Query("uploadId")
				// The start RPC has already opened the .incomplete file. Releasing the
				// entry here keeps the descriptor from leaking; the partial file stays on
				// disk so the client can resume it. Build the message first, it needs the
				// entry to resolve the medium.
				message := l.RejectedMessage(uploadID)
				l.opts.Release(uploadID)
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

// storageLimit returns the body cap for a storage upload. The medium is read from
// the pending upload the start RPC registered, so an eMMC share folder upload is
// limited by /userdata and an SD card upload by the card. An unknown uploadID
// falls back to the generic upload cap; the handler rejects such a body anyway.
func (l *Limiter) storageLimit(uploadID string) int64 {
	info, ok := l.opts.Pending(uploadID)
	if !ok {
		return l.opts.UploadCap
	}
	capacity, err := l.opts.Capacity(info.Dir, uploadID, info.AllowLowSpace)
	if err != nil {
		return l.opts.UploadCap
	}
	if capacity > l.opts.StorageCap {
		capacity = l.opts.StorageCap
	}
	// The body carries only the bytes still missing, so a client that names a size
	// smaller than the medium's free space cannot stream the difference.
	if remaining := info.Size - info.AlreadyUploadedBytes; remaining > 0 && remaining < capacity {
		capacity = remaining
	}
	return capacity
}

// RejectedMessage explains a refused storage upload. Free space on the target
// medium is the only reason the limiter turns one away before the handler runs,
// so the message names that medium and what is left on it.
func (l *Limiter) RejectedMessage(uploadID string) string {
	dir := l.opts.DefaultDir
	allowLowSpace := false
	if info, ok := l.opts.Pending(uploadID); ok {
		dir = info.Dir
		allowLowSpace = info.AllowLowSpace
	}
	capacity, err := l.opts.Capacity(dir, uploadID, allowLowSpace)
	if err != nil {
		return "not enough free space on " + dir
	}
	return fmt.Sprintf("not enough free space on %s: %s available", dir, l.opts.FormatBytes(capacity))
}

// IsBodyTooLarge reports whether a bind error was caused by the body limit rather
// than by malformed input, so the client gets 413 instead of 400.
func IsBodyTooLarge(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}
