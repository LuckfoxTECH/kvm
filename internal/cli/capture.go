package cli

// Capture command: one JPEG screenshot to a file or to stdout.

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

func captureCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "capture",
		Short: "Capture a JPEG screenshot",
		Long: "Capture screenshot using hardware JPEG encoder and save it to a timestamped file.\n" +
			"Use --output to pick the path, or --output - to write the JPEG to stdout.",
		RunE: func(cmd *cobra.Command, args []string) error {
			data, err := c.apiGetBytes("/capture")
			if err != nil {
				return err
			}

			if c.captureOutputPath == "-" {
				if _, err := os.Stdout.Write(data); err != nil {
					return fmt.Errorf("failed to write to stdout: %w", err)
				}
				return nil
			}

			path := c.captureOutputPath
			if path == "" {
				path, err = c.persistSnapshot(data)
				if err != nil {
					return err
				}
			} else if err := os.WriteFile(path, data, 0o644); err != nil {
				return fmt.Errorf("failed to write %s: %w", path, err)
			}

			fmt.Printf("Screenshot saved to %s (%d bytes)\n", path, len(data))
			return nil
		},
	}
}
