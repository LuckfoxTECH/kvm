package cli

// Status command: the current video state of the device.

import (
	"fmt"

	"github.com/spf13/cobra"
)

func statusCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show device status",
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := c.apiGetJSON("/video/state")
			if err != nil {
				return err
			}

			fmt.Printf("Video State:\n")
			fmt.Printf("  Ready:  %v\n", resp["ready"])
			fmt.Printf("  Error:  %s\n", resp["error"])
			fmt.Printf("  Size:   %dx%d\n", int(resp["width"].(float64)), int(resp["height"].(float64)))
			fmt.Printf("  FPS:    %.1f\n", resp["fps"])
			return nil
		},
	}
}
