package vpntool

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func SystemInfo() (VpnToolSystemInfo, error) {
	unameArch := runtime.GOARCH
	if out, err := exec.Command("uname", "-m").Output(); err == nil {
		unameArch = strings.TrimSpace(string(out))
	}
	archLabel := normalizeArchLabel(unameArch)
	if archLabel == "" {
		archLabel = normalizeArchLabel(runtime.GOARCH)
	}

	return VpnToolSystemInfo{
		GOOS:         runtime.GOOS,
		GOARCH:       runtime.GOARCH,
		UnameArch:    unameArch,
		ArchLabel:    archLabel,
		ArchKeywords: archKeywords(archLabel),
	}, nil
}
func Status(tool string) (VpnToolStatus, error) {
	spec, err := getVpnToolSpec(tool)
	if err != nil {
		return VpnToolStatus{}, err
	}

	status := VpnToolStatus{
		Tool:            spec.Name,
		Installed:       false,
		Source:          "none",
		CurrentVersion:  currentManagedVersion(spec),
		DetectedVersion: "",
		ManagedVersions: listManagedVersions(spec),
	}

	primaryBinary := spec.Binaries[0]
	versionBinary := spec.VersionBinary
	if strings.TrimSpace(versionBinary) == "" {
		versionBinary = primaryBinary
	}

	managedPrimary := managedBinaryPath(spec, primaryBinary)
	managedVersionBinary := managedBinaryPath(spec, versionBinary)
	if _, err := os.Stat(managedPrimary); err == nil {
		status.Installed = true
		status.Source = "managed"
		status.DetectedVersion = detectCommandVersion(managedVersionBinary, spec.VersionFlags)
		if status.CurrentVersion == "" {
			status.CurrentVersion = "managed"
		}
		return status, nil
	}

	primaryLookedUp, primaryErr := findExecutablePath(primaryBinary)
	if primaryErr == nil {
		status.Installed = true
		status.Source = "system"
		_ = primaryLookedUp
		versionLookedUp, versionErr := findExecutablePath(versionBinary)
		if versionErr == nil {
			status.DetectedVersion = detectCommandVersion(versionLookedUp, spec.VersionFlags)
		}
	}
	if !status.Installed {
		// The image may ship the binary outside PATH; npc needs ./conf beside it.
		if vendor := findVendorBinary(spec, versionBinary); vendor != "" {
			status.Installed = true
			status.Source = "system"
			status.DetectedVersion = detectCommandVersion(vendor, spec.VersionFlags)
		}
	}
	return status, nil
}
func ListReleases(tool string) ([]VpnToolRelease, error) {
	spec, err := getVpnToolSpec(tool)
	if err != nil {
		return nil, err
	}
	systemInfo, err := SystemInfo()
	if err != nil {
		return nil, err
	}

	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/releases?per_page=20", spec.Repo)
	req, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodGet,
		apiURL,
		nil,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to build release request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "kvm-vpn-tool-manager")

	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch releases: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("fetch releases failed with status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var ghReleases []githubRelease
	if err := json.NewDecoder(resp.Body).Decode(&ghReleases); err != nil {
		return nil, fmt.Errorf("failed to parse release json: %w", err)
	}

	keywords := systemInfo.ArchKeywords
	results := make([]VpnToolRelease, 0, len(ghReleases))
	for _, rel := range ghReleases {
		if rel.Draft {
			continue
		}
		if spec.PinnedVersion != "" && !vpnToolVersionMatches(rel.TagName, spec.PinnedVersion) {
			continue
		}
		releaseItem := VpnToolRelease{
			TagName: strings.TrimSpace(rel.TagName),
			Assets:  make([]VpnToolReleaseAsset, 0, len(rel.Assets)),
		}
		for _, asset := range rel.Assets {
			nameLower := strings.ToLower(strings.TrimSpace(asset.Name))
			if !assetNameMatchesSpec(nameLower, spec) {
				continue
			}
			if spec.AssetPrefix != "" {
				if !strings.HasPrefix(nameLower, strings.ToLower(spec.AssetPrefix)) {
					continue
				}
				// Signature files are not installable packages.
				if strings.HasSuffix(nameLower, ".sha256") || strings.HasSuffix(nameLower, ".sig") || strings.HasSuffix(nameLower, ".asc") {
					continue
				}
			}
			isLinux := strings.Contains(nameLower, "linux")
			archMatch := false
			for _, kw := range keywords {
				if strings.Contains(nameLower, strings.ToLower(kw)) {
					archMatch = true
					break
				}
			}
			if !isLinux || !assetArchPlausible(nameLower, systemInfo.ArchLabel) {
				archMatch = false
			}
			releaseItem.Assets = append(releaseItem.Assets, VpnToolReleaseAsset{
				Name:      asset.Name,
				URL:       strings.TrimSpace(asset.BrowserDownloadURL),
				ArchMatch: archMatch,
			})
		}
		if releaseItem.TagName != "" {
			results = append(results, releaseItem)
		}
	}
	return results, nil
}
func Install(tool, version, assetName, downloadURL string) error {
	spec, err := getVpnToolSpec(tool)
	if err != nil {
		return err
	}
	version = strings.TrimSpace(version)
	if version == "" {
		return fmt.Errorf("version is required")
	}
	if spec.PinnedVersion != "" && !vpnToolVersionMatches(version, spec.PinnedVersion) {
		return fmt.Errorf("%s install is temporarily pinned to %s", spec.Name, spec.PinnedVersion)
	}
	downloadURL = strings.TrimSpace(downloadURL)
	if downloadURL == "" {
		return fmt.Errorf("downloadURL is required")
	}

	versionDir := filepath.Join(vpnToolVersionsDir(spec), version)
	appendVpnToolInstallLog(tool, "Preparing version directory...")
	updateVpnToolInstallTask(tool, 0.05, "preparing")
	if err := os.MkdirAll(versionDir, 0755); err != nil {
		return fmt.Errorf("failed to create version directory: %w", err)
	}

	tmpFile, err := os.CreateTemp("", "vpn-tool-*")
	if err != nil {
		return fmt.Errorf("failed to create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	tmpFile.Close()
	defer os.Remove(tmpPath)

	appendVpnToolInstallLog(tool, "Downloading release package...")
	if err := downloadFileToPath(downloadURL, tmpPath, func(downloaded int64, total int64) {
		if total > 0 {
			ratio := float64(downloaded) / float64(total)
			updateVpnToolInstallTask(tool, 0.1+ratio*0.65, "downloading")
			return
		}
		// Unknown total size, keep showing progress moving slowly.
		updateVpnToolInstallTask(tool, 0.4, "downloading")
	}); err != nil {
		return err
	}
	appendVpnToolInstallLog(tool, "Download completed.")

	assetLower := strings.ToLower(strings.TrimSpace(assetName))
	if assetLower == "" {
		assetLower = strings.ToLower(strings.TrimSpace(downloadURL))
	}

	found := map[string]bool{}
	updateVpnToolInstallTask(tool, 0.8, "extracting")
	appendVpnToolInstallLog(tool, "Extracting package...")
	switch {
	case strings.HasSuffix(assetLower, ".tar.gz") || strings.HasSuffix(assetLower, ".tgz"):
		found, err = extractFromTarGz(tmpPath, spec.Binaries, versionDir)
		if err != nil {
			return fmt.Errorf("failed to extract tar.gz: %w", err)
		}
	case strings.HasSuffix(assetLower, ".zip"):
		found, err = extractFromZip(tmpPath, spec.Binaries, versionDir)
		if err != nil {
			return fmt.Errorf("failed to extract zip: %w", err)
		}
	default:
		if len(spec.Binaries) != 1 {
			return fmt.Errorf("single binary install is not supported for %s", spec.Name)
		}
		dstPath := filepath.Join(versionDir, spec.Binaries[0])
		input, err := os.Open(tmpPath)
		if err != nil {
			return err
		}
		defer input.Close()
		output, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			return err
		}
		if _, err := io.Copy(output, input); err != nil {
			output.Close()
			return err
		}
		if err := output.Close(); err != nil {
			return err
		}
		found[spec.Binaries[0]] = true
	}

	appendVpnToolInstallLog(tool, "Validating installed binaries...")
	updateVpnToolInstallTask(tool, 0.92, "validating")
	if err := ensureBinariesInstalled(found, spec.Binaries); err != nil {
		return err
	}
	appendVpnToolInstallLog(tool, "Switching to installed version...")
	updateVpnToolInstallTask(tool, 0.97, "activating")
	if err := setupCurrentSymlinks(spec, version); err != nil {
		return err
	}
	updateVpnToolInstallTask(tool, 1, "completed")
	return nil
}
func StartInstall(tool, version, assetName, downloadURL string) error {
	_, err := getVpnToolSpec(tool)
	if err != nil {
		return err
	}

	vpnToolInstallTaskMu.Lock()
	if task, ok := vpnToolInstallTasks[tool]; ok && task.Running {
		vpnToolInstallTaskMu.Unlock()
		return fmt.Errorf("install task is already running for %s", tool)
	}
	vpnToolInstallTaskMu.Unlock()

	initVpnToolInstallTask(tool, version)
	go func() {
		err := Install(tool, version, assetName, downloadURL)
		finishVpnToolInstallTask(tool, err)
	}()
	return nil
}
func UseVersion(tool, version string) error {
	spec, err := getVpnToolSpec(tool)
	if err != nil {
		return err
	}
	version = strings.TrimSpace(version)
	if version == "" {
		return fmt.Errorf("version is required")
	}
	versionDir := filepath.Join(vpnToolVersionsDir(spec), version)
	info, err := os.Stat(versionDir)
	if err != nil {
		return fmt.Errorf("version is not installed: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("invalid version directory")
	}
	for _, b := range spec.Binaries {
		if _, err := os.Stat(filepath.Join(versionDir, b)); err != nil {
			return fmt.Errorf("binary %s is missing in version %s", b, version)
		}
	}
	if err := setupCurrentSymlinks(spec, version); err != nil {
		return err
	}
	logger.Info().Str("tool", tool).Str("version", version).Msg("switched vpn tool version")
	return nil
}
func UninstallVersion(tool, version string) error {
	spec, err := getVpnToolSpec(tool)
	if err != nil {
		return err
	}
	version = strings.TrimSpace(version)
	if version == "" {
		return fmt.Errorf("version is required")
	}
	versionDir := filepath.Join(vpnToolVersionsDir(spec), version)
	if err := os.RemoveAll(versionDir); err != nil {
		return fmt.Errorf("failed to uninstall version: %w", err)
	}
	logger.Info().Str("tool", tool).Str("version", version).Msg("uninstalled vpn tool version")
	if currentManagedVersion(spec) == version {
		currentDir := vpnToolCurrentDir(spec)
		for _, b := range spec.Binaries {
			_ = os.Remove(filepath.Join(currentDir, b))
		}
	}

	remaining := listManagedVersions(spec)
	if len(remaining) > 0 {
		// Automatically switch to latest remaining managed version.
		if err := setupCurrentSymlinks(spec, remaining[0]); err != nil {
			return err
		}
	}
	return nil
}
