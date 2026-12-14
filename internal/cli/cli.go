// Package cli is the command line client of the device. It drives the local CLI
// API over a unix socket: mouse and keyboard input, screen capture, MCP server
// control and the OTA firmware signing tool.
//
// The API address, the socket path and the screenshot storage are host settings
// and are handed over once through New, so the package never needs to know how
// the host configured them.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"

	"github.com/spf13/cobra"
)

const (
	// defaultAPIBaseURL is only a placeholder host: the client always dials the
	// unix socket, so the host part is never resolved and no TCP port is opened.
	defaultAPIBaseURL = "http://unix/api/lan"

	// defaultSocketPath is where the local CLI API listens.
	defaultSocketPath = "/var/run/kvm_cli.sock"
)

// Options is what the host application provides.
type Options struct {
	// APIBaseURL is the URL prefix of the local CLI API. Optional, defaults to
	// http://unix/api/lan.
	APIBaseURL string
	// SocketPath is the unix socket the API listens on. Optional, defaults to
	// /var/run/kvm_cli.sock.
	SocketPath string
	// PublicKeyHex is the OTA public key compiled into the binary. It is used by
	// `cli signer verify` when no --pubkey is given.
	PublicKeyHex string
	// Snapshot stores one JPEG capture and returns the path it wrote. Required by
	// `cli capture`; when nil that command only supports --output.
	Snapshot func(data []byte) (string, error)
}

// CLI is one command line client. The zero value is not usable, build one with
// New.
type CLI struct {
	opts   Options
	client *http.Client
	root   *cobra.Command

	// captureOutputPath backs the --output flag of `cli capture`.
	captureOutputPath string
}

// New builds a CLI together with the cobra command tree behind it.
func New(opts *Options) *CLI {
	if opts == nil {
		opts = &Options{}
	}

	c := &CLI{opts: *opts}
	if c.opts.APIBaseURL == "" {
		c.opts.APIBaseURL = defaultAPIBaseURL
	}
	if c.opts.SocketPath == "" {
		c.opts.SocketPath = defaultSocketPath
	}
	c.client = &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "unix", c.opts.SocketPath)
			},
		},
	}
	c.root = c.newRootCommand()
	return c
}

// Run executes one command line. A failure is printed to stderr and exits 1, the
// way a command line tool is expected to behave.
func (c *CLI) Run(args []string) {
	c.root.SetArgs(args)
	if err := c.root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// persistSnapshot stores a capture and returns the path it wrote.
func (c *CLI) persistSnapshot(data []byte) (string, error) {
	if c.opts.Snapshot == nil {
		return "", fmt.Errorf("no snapshot storage configured, use --output")
	}
	return c.opts.Snapshot(data)
}
func (c *CLI) connectionError(err error) error {
	return fmt.Errorf("failed to connect to kvm_app at %s: %w\nIs kvm_app running?", c.opts.SocketPath, err)
}

func (c *CLI) apiPost(path string, body interface{}) error {
	_, err := c.apiPostJSON(path, body)
	return err
}

// apiPostJSON posts a command and decodes the JSON answer, for the endpoints
// that return state instead of a bare acknowledgement.
func (c *CLI) apiPostJSON(path string, body interface{}) (map[string]interface{}, error) {
	jsonBody, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	resp, err := c.client.Post(c.opts.APIBaseURL+path, "application/json", bytes.NewReader(jsonBody))
	if err != nil {
		return nil, c.connectionError(err)
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != 200 {
		var errResp map[string]interface{}
		if json.Unmarshal(bodyBytes, &errResp) == nil {
			if msg, ok := errResp["error"].(string); ok {
				return nil, fmt.Errorf("API error: %s", msg)
			}
		}
		return nil, fmt.Errorf("API error: HTTP %d - %s", resp.StatusCode, string(bodyBytes))
	}

	var result map[string]interface{}
	if len(bodyBytes) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(bodyBytes, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *CLI) apiGetBytes(path string) ([]byte, error) {
	resp, err := c.client.Get(c.opts.APIBaseURL + path)
	if err != nil {
		return nil, c.connectionError(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API error: HTTP %d - %s", resp.StatusCode, string(bodyBytes))
	}
	return io.ReadAll(resp.Body)
}

func (c *CLI) apiGetJSON(path string) (map[string]interface{}, error) {
	resp, err := c.client.Get(c.opts.APIBaseURL + path)
	if err != nil {
		return nil, c.connectionError(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API error: HTTP %d - %s", resp.StatusCode, string(bodyBytes))
	}

	var result map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *CLI) ShowHelp() {
	fmt.Println(`PicoKVM - Remote KVM over IP

Usage:
  kvm_app                    Start the main web service (default)
  kvm_app cli <command>     Run CLI commands for HID control

Commands:
  cli    HID control via unix socket (mouse, keyboard, capture, status, signer, mcp)

Examples:
  kvm_app cli mouse move 100 200
  kvm_app cli mouse click left
  kvm_app cli keyboard type "Hello World"
  kvm_app cli capture
  kvm_app cli status
  kvm_app cli mcp status
  kvm_app cli mcp regenerate
  kvm_app cli signer keygen
  kvm_app cli signer sign --key ota_ed25519.key firmware.bin
  kvm_app cli signer verify --pubkey ota_ed25519.pub firmware.bin

For more help on a specific command, use:
  kvm_app cli --help`)
} // === Mouse Commands ===

// newRootCommand builds the command tree. Every command is built fresh, so two
// CLI values never share flag state.

func (c *CLI) newRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "kvm_app cli",
		Short:         "PicoKVM CLI tools",
		Long:          `Command line interface for controlling HID devices via API`,
		SilenceErrors: true,
		SilenceUsage:  true,
	}

	mouseMove := mouseMoveCommand(c)
	mouseMove.Flags().Bool("relative", false, "Use relative positioning")

	mouse := mouseCommand(c)
	mouse.AddCommand(
		mouseMove,
		mouseClickCommand(c),
		mouseScrollCommand(c),
		mouseDownCommand(c),
		mouseUpCommand(c),
	)

	keyboardType := keyboardTypeCommand(c)
	keyboardType.Flags().Int("delay", 30, "Delay between two keystrokes in ms, 0..1000")

	keyboard := keyboardCommand(c)
	keyboard.AddCommand(
		keyboardKeyCommand(c),
		keyboardComboCommand(c),
		keyboardType,
	)

	capture := captureCommand(c)
	capture.Flags().StringVarP(&c.captureOutputPath, "output", "o", "",
		"Output path for the JPEG (default: timestamped file in the screenshot directory, - for stdout)")

	signerKeygen := signerKeygenCommand(c)
	signerKeygen.Flags().String("output-dir", ".", "Directory for key output")

	signerSign := signerSignCommand(c)
	signerSign.Flags().String("key", "", "Path to private key")

	signerVerify := signerVerifyCommand(c)
	signerVerify.Flags().String("pubkey", "", "Path to public key file or hex-encoded public key")

	signer := signerCommand(c)
	signer.AddCommand(signerKeygen, signerSign, signerVerify)

	mcp := mcpCommand(c)
	mcp.AddCommand(
		mcpStatusCommand(c),
		mcpEnableCommand(c),
		mcpDisableCommand(c),
		mcpRegenerateCommand(c),
	)

	root.AddCommand(mouse, keyboard, capture, statusCommand(c), signer, mcp)
	return root
}
