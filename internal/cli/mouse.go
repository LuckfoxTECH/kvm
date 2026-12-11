package cli

// Mouse commands: absolute and relative pointer motion, buttons and wheel.

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"
)

func mouseCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "mouse",
		Short: "Mouse control commands",
	}
}

func mouseMoveCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "move [x] [y]",
		Short: "Move mouse to a pixel position",
		Long: `Move the mouse.

	Without --relative, x and y are pixels of the current video input, the same unit
	the MCP mouse_move tool takes; values outside the screen are clamped and the
	coordinate is scaled to HID logical units internally.

	With --relative, x and y are HID steps instead: one signed 8-bit report, clamped
	to -127..127. A pixel offset is meaningless there because the target applies its
	own pointer acceleration.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			x, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid x coordinate: %w", err)
			}
			y, err := strconv.Atoi(args[1])
			if err != nil {
				return fmt.Errorf("invalid y coordinate: %w", err)
			}

			relative, _ := cmd.Flags().GetBool("relative")
			if relative {
				resp, err := c.apiPostJSON("/mouse/relative", map[string]interface{}{
					"dx": x, "dy": y,
				})
				if err != nil {
					return err
				}
				fmt.Printf("Mouse moved by (%v, %v)\n", resp["dx"], resp["dy"])
				return nil
			}

			resp, err := c.apiPostJSON("/mouse/absolute", map[string]interface{}{
				"x": x, "y": y,
			})
			if err != nil {
				return err
			}
			fmt.Printf("Mouse moved to pixel (%v, %v)\n", resp["x"], resp["y"])
			return nil
		},
	}
}

func mouseClickCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "click [button]",
		Short: "Click a mouse button",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.apiPost("/mouse/click", map[string]interface{}{
				"button": args[0],
			})
		},
	}
}

func mouseScrollCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "scroll [delta]",
		Short: "Scroll mouse wheel",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			delta, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid delta: %w", err)
			}
			return c.apiPost("/mouse/scroll", map[string]interface{}{
				"delta": delta,
			})
		},
	}
}

func mouseDownCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "down [button]",
		Short: "Press and hold a mouse button",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// API doesn't support hold yet, simulate with click
			return c.apiPost("/mouse/click", map[string]interface{}{
				"button": args[0],
			})
		},
	}
}

func mouseUpCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "up",
		Short: "Release all mouse buttons",
		RunE: func(cmd *cobra.Command, args []string) error {
			// API doesn't support hold yet, no-op
			return nil
		},
	}
}
