package cli

// MCP commands: inspect, enable, disable and rotate the key of the MCP server.

import (
	"fmt"

	"github.com/spf13/cobra"
)

func mcpCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Inspect and manage the MCP server",
		Long: `Inspect and manage the MCP server over the local socket.

	These commands exist so the MCP endpoint can be inspected, disabled or have its
	key rotated when the Web UI is unreachable. The same operations are available in
	the Web UI; the socket permissions (0600, root) are the access control here.`,
	}
}

func mcpStatusCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show MCP server state",
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := c.apiGetJSON("/mcp/config")
			if err != nil {
				return err
			}

			enabled, _ := resp["enabled"].(bool)
			listening, _ := resp["listening"].(bool)
			keySet, _ := resp["apiKeySet"].(bool)
			port := 0
			if v, ok := resp["port"].(float64); ok {
				port = int(v)
			}

			fmt.Printf("MCP Server:\n")
			fmt.Printf("  Enabled:   %v\n", enabled)
			fmt.Printf("  Listening: %v (port %d)\n", listening, port)
			if keySet {
				masked, _ := resp["apiKey"].(string)
				fmt.Printf("  API Key: %s (masked)\n", masked)
			} else {
				fmt.Printf("  API Key: not set, every request is refused\n")
			}
			return nil
		},
	}
}

func mcpEnableCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "enable",
		Short: "Start accepting MCP connections",
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.setMCPEnabled(true)
		},
	}
}

func mcpDisableCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "disable",
		Short: "Refuse MCP connections and close the listener",
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.setMCPEnabled(false)
		},
	}
}

func mcpRegenerateCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "regenerate",
		Short: "Rotate the MCP API key and print the new one",
		Long: `Rotate the MCP API key.

	The new key is printed once. Every connected MCP client has to be updated, the
	old key stops working immediately.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := c.apiPostJSON("/mcp/key/regenerate", map[string]interface{}{})
			if err != nil {
				return err
			}

			key, _ := resp["apiKey"].(string)
			fmt.Printf("New MCP API key: %s\n", key)
			fmt.Printf("Clients using the old key are refused from now on.\n")
			return nil
		},
	}
}

func (c *CLI) setMCPEnabled(enabled bool) error {
	resp, err := c.apiPostJSON("/mcp/config", map[string]interface{}{"enabled": enabled})
	if err != nil {
		return err
	}

	state, _ := resp["enabled"].(bool)
	if state == enabled {
		fmt.Printf("MCP server %s\n", map[bool]string{true: "enabled", false: "disabled"}[enabled])
		return nil
	}
	return fmt.Errorf("API reported enabled=%v after asking for %v", state, enabled)
}
