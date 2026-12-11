// Verification: SHA-256 hashing and ed25519 signature checks for downloaded
// packages and for the local upload path.
package ota

import (
	"archive/tar"
	"archive/zip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/rs/zerolog"
)

func (c *Client) VerifyFile(ctx context.Context, path string, expectedHash string, sigURL string, verifyProgress *float32, scopedLogger *zerolog.Logger) error {
	if scopedLogger == nil {
		scopedLogger = c.logger
	}

	unverifiedPath := path + ".unverified"

	if strings.TrimSpace(sigURL) == "" && strings.TrimSpace(expectedHash) == "" {
		return fmt.Errorf("refusing to flash unverified firmware: no signature URL and no hash provided")
	}

	if strings.TrimSpace(sigURL) != "" {
		sigBasePath := path + ".sig"
		sigDownloadErr := c.DownloadFile(ctx, sigBasePath, sigURL, nil, nil)
		sigPath := sigBasePath + ".unverified"
		if sigDownloadErr != nil {
			scopedLogger.Warn().Err(sigDownloadErr).Str("sigURL", sigURL).Msg("failed to download signature file, falling back to hash-only verification")
		} else {
			sigPresent, sigErr := c.verifyFileSignature(unverifiedPath, sigPath, scopedLogger)
			_ = os.Remove(sigPath)
			if sigPresent && sigErr != nil {
				return fmt.Errorf("signature verification failed: %w", sigErr)
			}
			if sigPresent && sigErr == nil {
				scopedLogger.Info().Str("path", path).Msg("firmware signature verified, proceeding to hash check")
			}
		}
	} else {
		scopedLogger.Info().Str("path", path).Msg("no signature URL provided, skipping signature verification")
	}

	if strings.TrimSpace(expectedHash) == "" {
		if err := os.Rename(unverifiedPath, path); err != nil {
			return fmt.Errorf("error renaming file: %w", err)
		}
		if err := os.Chmod(path, 0o755); err != nil {
			return fmt.Errorf("error making file executable: %w", err)
		}
		return nil
	}

	fileToHash, err := os.Open(unverifiedPath)
	if err != nil {
		return fmt.Errorf("error opening file for hashing: %w", err)
	}
	defer fileToHash.Close()

	hash := sha256.New()
	fileInfo, err := fileToHash.Stat()
	if err != nil {
		return fmt.Errorf("error getting file info: %w", err)
	}
	totalSize := fileInfo.Size()

	buf := make([]byte, 32*1024)
	verified := int64(0)

	for {
		nr, er := fileToHash.Read(buf)
		if nr > 0 {
			nw, ew := hash.Write(buf[0:nr])
			if nw < nr {
				return fmt.Errorf("short write: %d < %d", nw, nr)
			}
			verified += int64(nw)
			if ew != nil {
				return fmt.Errorf("error writing to hash: %w", ew)
			}
			progress := float32(verified) / float32(totalSize)
			if progress-*verifyProgress >= 0.01 {
				*verifyProgress = progress
				c.notifyStateChanged()
			}
		}
		if er != nil {
			if er == io.EOF {
				break
			}
			return fmt.Errorf("error reading file: %w", er)
		}
	}

	hashSum := hash.Sum(nil)
	scopedLogger.Info().Str("path", path).Str("hash", hex.EncodeToString(hashSum)).Msg("SHA256 hash of")

	if hex.EncodeToString(hashSum) != expectedHash {
		return fmt.Errorf("hash mismatch: %x != %s", hashSum, expectedHash)
	}

	if err := os.Rename(unverifiedPath, path); err != nil {
		return fmt.Errorf("error renaming file: %w", err)
	}

	if err := os.Chmod(path, 0o755); err != nil {
		return fmt.Errorf("error making file executable: %w", err)
	}

	return nil
}

func (c *Client) GetOTAPublicKey() ed25519.PublicKey {
	keyStr := strings.TrimSpace(c.opts.PublicKeyHex)
	if keyStr == "" {
		return nil
	}
	keyBytes, err := hex.DecodeString(keyStr)
	if err != nil {
		c.logger.Warn().Err(err).Msg("invalid OTA public key hex in binary")
		return nil
	}
	if len(keyBytes) != ed25519.PublicKeySize {
		c.logger.Warn().Int("size", len(keyBytes)).Msg("OTA public key wrong size, expected 32 bytes")
		return nil
	}
	return ed25519.PublicKey(keyBytes)
}

func hashFileSHA256(filePath string) ([32]byte, error) {
	var fileHash [32]byte

	file, err := os.Open(filePath)
	if err != nil {
		return fileHash, fmt.Errorf("error opening file for hashing: %w", err)
	}
	defer file.Close()

	hasher := sha256.New()
	buf := make([]byte, 32*1024)
	if _, err := io.CopyBuffer(hasher, file, buf); err != nil {
		return fileHash, fmt.Errorf("error hashing file: %w", err)
	}

	sum := hasher.Sum(nil)
	copy(fileHash[:], sum)
	return fileHash, nil
}

func (c *Client) verifyFileSignature(
	unverifiedPath string,
	sigPath string,
	scopedLogger *zerolog.Logger,
) (signaturePresent bool, err error) {
	if scopedLogger == nil {
		scopedLogger = c.logger
	}

	if _, err := os.Stat(sigPath); os.IsNotExist(err) {
		scopedLogger.Info().Str("path", sigPath).Msg("signature file not found, skipping signature verification")
		return false, nil
	}

	sigBytes, err := os.ReadFile(sigPath)
	if err != nil {
		return true, fmt.Errorf("error reading signature file: %w", err)
	}

	if len(sigBytes) != ed25519.SignatureSize {
		return true, fmt.Errorf("invalid signature file size: got %d bytes, expected %d", len(sigBytes), ed25519.SignatureSize)
	}

	publicKey := c.GetOTAPublicKey()
	if publicKey == nil {
		return true, fmt.Errorf("signature present but no public key embedded in binary")
	}

	fileHash, err := hashFileSHA256(unverifiedPath)
	if err != nil {
		return true, err
	}
	if !ed25519.Verify(publicKey, fileHash[:], sigBytes) {
		return true, fmt.Errorf("Ed25519 signature verification failed for %s", unverifiedPath)
	}

	scopedLogger.Info().Str("path", unverifiedPath).Msg("Ed25519 signature verification passed")
	return true, nil
}

func IsSigFileAbsent(sigPath string) bool {
	_, err := os.Stat(sigPath)
	return os.IsNotExist(err)
}

func VerifyLocalFileSignature(filePath string, sigPath string, publicKey ed25519.PublicKey) bool {
	sigBytes, err := os.ReadFile(sigPath)
	if err != nil {
		return false
	}
	if len(sigBytes) != ed25519.SignatureSize {
		return false
	}

	fileHash, err := hashFileSHA256(filePath)
	if err != nil {
		return false
	}

	return ed25519.Verify(publicKey, fileHash[:], sigBytes)
}

func VerifyAppZipContent(zipPath string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("failed to open zip: %w", err)
	}
	defer r.Close()

	for _, f := range r.File {
		if f.Name == "kvm_app" || f.Name == "kvm_app.exe" {
			return nil
		}
	}

	return fmt.Errorf("kvm_app binary not found in zip")
}

func VerifySystemTarContent(tarPath string) error {
	f, err := os.Open(tarPath)
	if err != nil {
		return fmt.Errorf("failed to open tar: %w", err)
	}
	defer f.Close()

	// Try to read tar header
	tr := tar.NewReader(f)
	_, err = tr.Next()
	if err != nil {
		return fmt.Errorf("invalid tar file: %w", err)
	}

	return nil
}

func calculateFileSHA256(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

func VerifyLocalPackageHash(filePath string, hashFilePath string, scopedLogger *zerolog.Logger) error {
	hashFileBytes, err := os.ReadFile(hashFilePath)
	if err != nil {
		return fmt.Errorf("failed to read hash file: %w", err)
	}

	expectedHash, err := parseSHA256Text(string(hashFileBytes))
	if err != nil {
		return fmt.Errorf("failed to parse hash file: %w", err)
	}

	actualHash, err := calculateFileSHA256(filePath)
	if err != nil {
		return fmt.Errorf("failed to calculate file hash: %w", err)
	}

	if scopedLogger != nil {
		scopedLogger.Info().
			Str("path", filePath).
			Str("expectedHash", expectedHash).
			Str("actualHash", actualHash).
			Msg("Verified local package hash")
	}

	if actualHash != expectedHash {
		return fmt.Errorf("hash mismatch: %s != %s", actualHash, expectedHash)
	}

	return nil
}
