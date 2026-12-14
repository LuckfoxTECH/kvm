package cli

// Keyboard commands: single key, key combination and text typing.

import (
	"fmt"

	"github.com/spf13/cobra"
)

func keyboardCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "keyboard",
		Short: "Keyboard control commands",
	}
}

func keyboardKeyCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "key [keyname]",
		Short: "Press a key",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.apiPost("/keyboard/key", map[string]interface{}{
				"key": args[0],
			})
		},
	}
}

func keyboardComboCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "combo [keys...]",
		Short: "Press a key combination",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.apiPost("/keyboard/combo", map[string]interface{}{
				"keys": args,
			})
		},
	}
}

func keyboardTypeCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "type [text]",
		Short: "Type a text string",
		Long: `Type an ASCII text string into the remote host.

	A short delay is inserted between two keystrokes because the remote USB HID
	stack drops keys when reports are sent back to back. --delay overrides it,
	0 types as fast as the stack accepts.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload := map[string]interface{}{"text": args[0]}
			if cmd.Flags().Changed("delay") {
				delay, _ := cmd.Flags().GetInt("delay")
				payload["delayMs"] = delay
			}
			resp, err := c.apiPostJSON("/keyboard/type", payload)
			if err != nil {
				return err
			}
			// the server knows the final rhythm (it clamps the delay and applies the
			// default), so report what actually happened rather than what was asked
			if message, ok := resp["message"].(string); ok {
				fmt.Println(message)
			}
			return nil
		},
	}
}
