// Package ota holds the transport and verification machinery of the update flow.
// The release URLs, the update channel and the OTA signing key are deployment
// settings owned by the host package (ota.go); they are handed over once through
// New so the update channels can be retargeted without touching this package.
//
// The package is split by stage of the update: fetch.go discovers a release,
// download.go fetches the package, archive.go unpacks it and verify.go checks
// its hash and signature.
package ota

import (
	"sync"

	"github.com/rs/zerolog"
)

// Options is what the host application provides. Every field is a deployment
// setting, none of them is required: a zero Options talks to no channel at all.
type Options struct {
	GithubAppReleaseURLs    []string
	GiteeAppReleaseURLs     []string
	GithubSystemReleaseURLs []string
	GiteeSystemReleaseURLs  []string
	GiteeSystemZipURLs      []string
	CDNBaseURL              string
	R2BaseURL               string
	LocalPackageDir         string
	PublicKeyHex            string
	// Source is the update channel the user selected. Optional, defaults to
	// SourceGithub.
	Source string
	// Logger receives update events. Optional, a nil logger disables log output.
	Logger *zerolog.Logger

	// DownloadProxy returns the proxy prefix prepended to mirrored downloads. It
	// is a callback because the operator can change it at runtime.
	DownloadProxy func() string

	// StateChanged is called whenever download or verification progress moved, so
	// the host can push the update state to the connected clients.
	StateChanged func()
}

// Update channels. The host keeps the user facing names, these are the values
// the download code compares against.
const (
	SourceGithub = "github"
	SourceGitee  = "gitee"
	SourceCDN    = "cdn"
	SourceR2     = "r2"
	SourceCustom = "custom"
	SourceLocal  = "local"
)

// Client runs the update flow against one deployment's channels. The zero value
// is not usable, build one with New.
type Client struct {
	opts   Options
	logger *zerolog.Logger

	// source and customBaseURL hold the channel the user selected. They move at
	// runtime, which is why they are not part of opts, and mu guards them: an RPC
	// can switch the channel while an update is reading it.
	mu            sync.RWMutex
	source        string
	customBaseURL string
}

// New builds a Client. The returned value is safe for concurrent use.
func New(opts *Options) *Client {
	if opts == nil {
		opts = &Options{}
	}

	c := &Client{
		opts:   *opts,
		logger: opts.Logger,
		source: opts.Source,
	}
	if c.logger == nil {
		nopLogger := zerolog.Nop()
		c.logger = &nopLogger
	}
	if c.source == "" {
		c.source = SourceGithub
	}
	return c
}

// Source returns the update channel currently in use.
func (c *Client) Source() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.source
}

// SetSource records the update channel the user selected.
func (c *Client) SetSource(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.source = s
}

// CustomBaseURL returns the mirror base URL of the custom channel.
func (c *Client) CustomBaseURL() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.customBaseURL
}

// SetCustomBaseURL records the mirror base URL of the custom channel.
func (c *Client) SetCustomBaseURL(u string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.customBaseURL = u
}

// channel snapshots the mutable channel settings, so one fetch flow cannot mix
// two channels when the user switches while it runs.
func (c *Client) channel() (source string, customBaseURL string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.source, c.customBaseURL
}

// Snapshot returns an independent client with the current channel settings.
// Deployment options and callbacks are preserved without copying the mutex.
func (c *Client) Snapshot() *Client {
	source, customBaseURL := c.channel()
	return &Client{
		opts:          c.opts,
		logger:        c.logger,
		source:        source,
		customBaseURL: customBaseURL,
	}
}

// notifyStateChanged reports progress to the host, which owns the update state
// and the client notification transport.
func (c *Client) notifyStateChanged() {
	if c.opts.StateChanged != nil {
		c.opts.StateChanged()
	}
}

type RemoteMetadata struct {
	AppVersion    string `json:"appVersion"`
	AppUrl        string `json:"appUrl"`
	AppHash       string `json:"appHash"`
	AppSigUrl     string `json:"appSigUrl,omitempty"`
	SystemUrl     string `json:"systemUrl"`
	SystemHash    string `json:"systemHash,omitempty"`
	SystemSigUrl  string `json:"systemSigUrl,omitempty"`
	SystemVersion string `json:"systemVersion"`
}
