package vpntool

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func downloadFileToPath(url, targetPath string, onProgress func(downloaded int64, total int64)) error {
	if strings.TrimSpace(url) == "" {
		return fmt.Errorf("empty download url")
	}
	req, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodGet,
		url,
		nil,
	)
	if err != nil {
		return fmt.Errorf("failed to create download request: %w", err)
	}
	req.Header.Set("User-Agent", "kvm-vpn-tool-manager")
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to download file: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("download failed with status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	out, err := os.Create(targetPath)
	if err != nil {
		return fmt.Errorf("failed to create target file: %w", err)
	}
	defer out.Close()
	total := resp.ContentLength
	var downloaded int64
	buf := make([]byte, 64*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			written, writeErr := out.Write(buf[:n])
			if writeErr != nil {
				return fmt.Errorf("failed to write target file: %w", writeErr)
			}
			if written != n {
				return fmt.Errorf("short write while saving downloaded file")
			}
			downloaded += int64(n)
			if onProgress != nil {
				onProgress(downloaded, total)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return fmt.Errorf("failed to read download stream: %w", readErr)
		}
	}
	return nil
}
func extractFromTarGz(archivePath string, targetBinaryNames []string, outDir string) (map[string]bool, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gzReader, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gzReader.Close()
	tr := tar.NewReader(gzReader)

	need := make(map[string]bool, len(targetBinaryNames))
	found := make(map[string]bool, len(targetBinaryNames))
	for _, b := range targetBinaryNames {
		need[b] = true
		found[b] = false
	}

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return found, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := filepath.Base(hdr.Name)
		if !need[base] {
			continue
		}
		dstPath := filepath.Join(outDir, base)
		dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			return found, err
		}
		if _, err := io.Copy(dst, tr); err != nil {
			dst.Close()
			return found, err
		}
		if err := dst.Close(); err != nil {
			return found, err
		}
		found[base] = true
	}
	return found, nil
}
func extractFromZip(archivePath string, targetBinaryNames []string, outDir string) (map[string]bool, error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()

	need := make(map[string]bool, len(targetBinaryNames))
	found := make(map[string]bool, len(targetBinaryNames))
	for _, b := range targetBinaryNames {
		need[b] = true
		found[b] = false
	}

	for _, f := range zr.File {
		base := filepath.Base(f.Name)
		if !need[base] {
			continue
		}
		src, err := f.Open()
		if err != nil {
			return found, err
		}
		dstPath := filepath.Join(outDir, base)
		dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			src.Close()
			return found, err
		}
		if _, err := io.Copy(dst, src); err != nil {
			src.Close()
			dst.Close()
			return found, err
		}
		src.Close()
		if err := dst.Close(); err != nil {
			return found, err
		}
		found[base] = true
	}
	return found, nil
}
func ensureBinariesInstalled(found map[string]bool, required []string) error {
	missing := make([]string, 0)
	for _, b := range required {
		if !found[b] {
			missing = append(missing, b)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("required binaries are missing in package: %s", strings.Join(missing, ", "))
	}
	return nil
}
func setupCurrentSymlinks(spec vpnToolSpec, version string) error {
	currentDir := vpnToolCurrentDir(spec)
	versionDir := filepath.Join(vpnToolVersionsDir(spec), version)
	if err := os.MkdirAll(currentDir, 0755); err != nil {
		return err
	}
	for _, b := range spec.Binaries {
		currentLink := filepath.Join(currentDir, b)
		_ = os.Remove(currentLink)
		target := filepath.Join(versionDir, b)
		if err := os.Symlink(target, currentLink); err != nil {
			return fmt.Errorf("failed to update current binary symlink for %s: %w", b, err)
		}
	}
	return nil
}
