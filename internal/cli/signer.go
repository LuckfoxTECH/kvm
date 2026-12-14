package cli

// Signer commands: Ed25519 key generation, firmware signing and verification.

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

func signerCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "signer",
		Short: "OTA firmware signing tool",
		Long:  "Generate keys, sign, and verify OTA firmware using Ed25519",
	}
}

func signerKeygenCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "keygen",
		Short: "Generate Ed25519 key pair",
		RunE: func(cmd *cobra.Command, args []string) error {
			outputDir, _ := cmd.Flags().GetString("output-dir")

			pubKeyPath := filepath.Join(outputDir, "ota_ed25519.pub")
			privKeyPath := filepath.Join(outputDir, "ota_ed25519.key")

			if _, err := os.Stat(privKeyPath); err == nil {
				return fmt.Errorf("private key already exists at %s, refusing to overwrite", privKeyPath)
			}

			publicKey, privateKey, err := ed25519.GenerateKey(nil)
			if err != nil {
				return fmt.Errorf("generating key pair: %w", err)
			}

			if err := os.MkdirAll(outputDir, 0755); err != nil {
				return fmt.Errorf("creating output directory: %w", err)
			}

			if err := os.WriteFile(privKeyPath, privateKey, 0600); err != nil {
				return fmt.Errorf("writing private key: %w", err)
			}

			if err := os.WriteFile(pubKeyPath, publicKey, 0644); err != nil {
				return fmt.Errorf("writing public key: %w", err)
			}

			fmt.Println(hex.EncodeToString(publicKey))
			fmt.Fprintf(os.Stderr, "Private key: %s\n", privKeyPath)
			fmt.Fprintf(os.Stderr, "Public key:  %s\n", pubKeyPath)
			return nil
		},
	}
}

func signerSignCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "sign --key <private-key> <firmware-file>",
		Short: "Sign a firmware file",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			keyArg, _ := cmd.Flags().GetString("key")
			filePath := args[0]

			if keyArg == "" {
				return fmt.Errorf("--key is required")
			}

			privateKey, err := os.ReadFile(keyArg)
			if err != nil {
				privateKey, err = hex.DecodeString(keyArg)
				if err != nil {
					return fmt.Errorf("invalid private key: not a valid file path or hex string")
				}
			}

			if len(privateKey) != ed25519.PrivateKeySize {
				return fmt.Errorf("invalid private key size: got %d bytes, expected %d", len(privateKey), ed25519.PrivateKeySize)
			}

			fileData, err := os.ReadFile(filePath)
			if err != nil {
				return fmt.Errorf("reading firmware file: %w", err)
			}

			fileHash := sha256.Sum256(fileData)
			signature := ed25519.Sign(ed25519.PrivateKey(privateKey), fileHash[:])

			sigPath := filePath + ".sig"
			if err := os.WriteFile(sigPath, signature, 0644); err != nil {
				return fmt.Errorf("writing signature: %w", err)
			}

			hash := sha256.Sum256(fileData)
			fmt.Println(hex.EncodeToString(hash[:]))
			fmt.Fprintf(os.Stderr, "Signature written to: %s\n", sigPath)
			return nil
		},
	}
}

func signerVerifyCommand(c *CLI) *cobra.Command {
	return &cobra.Command{
		Use:   "verify [--pubkey <pubkey-path-or-hex>] <firmware-file> [<sig-file>]",
		Short: "Verify firmware signature",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pubKeyArg, _ := cmd.Flags().GetString("pubkey")
			filePath := args[0]
			sigPath := ""
			if len(args) > 1 {
				sigPath = args[1]
			}

			if sigPath == "" {
				sigPath = filePath + ".sig"
			}

			var publicKey ed25519.PublicKey

			if pubKeyArg == "" {
				keyStr := strings.TrimSpace(c.opts.PublicKeyHex)
				if keyStr == "" {
					return fmt.Errorf("no --pubkey provided and no OTA public key embedded in binary")
				}
				keyBytes, err := hex.DecodeString(keyStr)
				if err != nil {
					return fmt.Errorf("decoding embedded public key hex: %w", err)
				}
				publicKey = ed25519.PublicKey(keyBytes)
			} else if _, err := os.Stat(pubKeyArg); err == nil {
				keyBytes, err := os.ReadFile(pubKeyArg)
				if err != nil {
					return fmt.Errorf("reading public key file: %w", err)
				}
				publicKey = ed25519.PublicKey(keyBytes)
			} else {
				keyBytes, err := hex.DecodeString(pubKeyArg)
				if err != nil {
					return fmt.Errorf("decoding public key hex: %w", err)
				}
				publicKey = ed25519.PublicKey(keyBytes)
			}

			if len(publicKey) != ed25519.PublicKeySize {
				return fmt.Errorf("invalid public key size: got %d bytes, expected %d", len(publicKey), ed25519.PublicKeySize)
			}

			fileData, err := os.ReadFile(filePath)
			if err != nil {
				return fmt.Errorf("reading firmware file: %w", err)
			}

			sigBytes, err := os.ReadFile(sigPath)
			if err != nil {
				return fmt.Errorf("reading signature file: %w", err)
			}

			if len(sigBytes) != ed25519.SignatureSize {
				return fmt.Errorf("invalid signature size: got %d bytes, expected %d", len(sigBytes), ed25519.SignatureSize)
			}

			fileHash := sha256.Sum256(fileData)
			if !ed25519.Verify(publicKey, fileHash[:], sigBytes) {
				return fmt.Errorf("VERIFICATION FAILED: signature is invalid")
			}

			fmt.Fprintf(os.Stderr, "VERIFICATION OK: signature is valid\n")
			fmt.Fprintf(os.Stderr, "SHA256: %s\n", hex.EncodeToString(fileHash[:]))
			return nil
		},
	}
}
