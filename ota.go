package kvm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"kvm/internal/ota"
)

type UpdateMetadata struct {
	AppVersion    string `json:"appVersion"`
	AppUrl        string `json:"appUrl"`
	AppHash       string `json:"appHash"`
	SystemVersion string `json:"systemVersion"`
	SystemUrl     string `json:"systemUrl"`
	SystemHash    string `json:"systemHash"`
}

type LocalMetadata struct {
	AppVersion    string `json:"appVersion"`
	SystemVersion string `json:"systemVersion"`
}

type LocalPackageInfo struct {
	AppVersion    string `json:"appVersion"`
	SystemVersion string `json:"systemVersion"`
	HasApp        bool   `json:"hasApp"`
	HasSystem     bool   `json:"hasSystem"`
}

func GetLocalPackageInfo() (*LocalPackageInfo, error) {
	pkgDir := localPackageDir
	// Read version.txt
	versionPath := filepath.Join(pkgDir, "version.txt")
	data, err := os.ReadFile(versionPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read version.txt: %w", err)
	}

	// Parse version.txt
	appVersion, systemVersion, err := ota.ParseVersionTxt(string(data))
	if err != nil {
		return nil, fmt.Errorf("failed to parse version.txt: %w", err)
	}

	// Check if firmware files exist
	_, appErr := os.Stat(filepath.Join(pkgDir, "kvm_app"))
	_, sysErr := os.Stat(filepath.Join(pkgDir, "update_system.zip"))

	return &LocalPackageInfo{
		AppVersion:    appVersion,
		SystemVersion: systemVersion,
		HasApp:        appErr == nil,
		HasSystem:     sysErr == nil,
	}, nil
}

type UpdateStatus struct {
	Local                  *LocalMetadata      `json:"local"`
	Remote                 *ota.RemoteMetadata `json:"remote"`
	SystemUpdateAvailable  bool                `json:"systemUpdateAvailable"`
	AppUpdateAvailable     bool                `json:"appUpdateAvailable"`
	AppSignatureMissing    bool                `json:"appSignatureMissing,omitempty"`
	SystemSignatureMissing bool                `json:"systemSignatureMissing,omitempty"`

	// for backwards compatibility
	Error string `json:"error,omitempty"`
}

var UpdateGithubAppReleaseUrls = []string{
	"https://api.github.com/repos/LuckfoxTECH/kvm/releases/latest",
	"https://api.github.com/repos/LuckfoxTECH/kvm_app/releases/latest",
	"https://api.github.com/repos/luckfox-eng29/kvm/releases/latest",
	"https://api.github.com/repos/luckfox-eng29/kvm_app/releases/latest",
}

var UpdateGiteeAppReleaseUrls = []string{
	"https://gitee.com/api/v5/repos/LuckfoxTECH/kvm/releases/latest",
	"https://gitee.com/api/v5/repos/LuckfoxTECH/kvm_app/releases/latest",
	"https://gitee.com/api/v5/repos/luckfox-eng29/kvm/releases/latest",
	"https://gitee.com/api/v5/repos/luckfox-eng29/kvm_app/releases/latest",
}

var UpdateGithubSystemReleaseUrls = []string{
	"https://api.github.com/repos/LuckfoxTECH/kvm_system/releases/latest",
	"https://api.github.com/repos/luckfox-eng29/kvm_system/releases/latest",
}

var UpdateGiteeSystemReleaseUrls = []string{
	"https://gitee.com/api/v5/repos/LuckfoxTECH/kvm_system/releases/latest",
	"https://gitee.com/api/v5/repos/luckfox-eng29/kvm_system/releases/latest",
}

var UpdateGiteeSystemZipUrls = []string{
	"https://gitee.com/LuckfoxTECH/kvm_system/archive/refs/tags/",
	"https://gitee.com/luckfox-eng29/kvm_system/archive/refs/tags/",
}

const cdnUpdateBaseURL = "https://cdn.picokvm.top/luckfox_picokvm_firmware/lastest/"

// r2UpdateBaseURL is the object storage mirror behind the r2 update source. The
// source is a preset variant of custom: the operator picks the mirror, the URL
// itself stays fixed.
const r2UpdateBaseURL = "https://picokvm.top/luckfox_picokvm_firmware/lastest/"

var builtAppVersion = "0.1.6+dev"

const (
	updateSourceGithub = "github"
	updateSourceGitee  = "gitee"
	updateSourceCDN    = "cdn"
	updateSourceR2     = "r2"
	updateSourceCustom = "custom"
	updateSourceLocal  = "local"
	localPackageDir    = "/userdata/picokvm/ota_local_pkg"
)

// otaUploadMutex prevents concurrent uploads and updates
var otaUploadMutex sync.Mutex

// otaClient is the update client. The release channels, the local package
// directory and the signing key are deployment settings and stay in this file;
// internal/ota receives them once here so it never needs to know how they are
// configured.
var otaClient = ota.New(&ota.Options{
	GithubAppReleaseURLs:    UpdateGithubAppReleaseUrls,
	GiteeAppReleaseURLs:     UpdateGiteeAppReleaseUrls,
	GithubSystemReleaseURLs: UpdateGithubSystemReleaseUrls,
	GiteeSystemReleaseURLs:  UpdateGiteeSystemReleaseUrls,
	GiteeSystemZipURLs:      UpdateGiteeSystemZipUrls,
	CDNBaseURL:              cdnUpdateBaseURL,
	R2BaseURL:               r2UpdateBaseURL,
	LocalPackageDir:         localPackageDir,
	PublicKeyHex:            builtOtaPublicKey,
	Source:                  updateSourceGithub,
	Logger:                  otaLogger,
	DownloadProxy: func() string {
		if config == nil {
			return ""
		}
		return config.UpdateDownloadProxy
	},
	StateChanged: triggerOTAStateUpdate,
})

// updateSourceIsOfficial reports whether the source ships signed packages from
// the project's own release channels. Those installs are routine updates; the
// custom URL and local upload paths accept arbitrary packages, so only they
// require developer mode.
func updateSourceIsOfficial(source string) bool {
	switch source {
	case updateSourceGithub, updateSourceGitee, updateSourceCDN, updateSourceR2:
		return true
	}
	return false
}

// rpcSetUpdateSource records the channel the user selected. The channel is state
// of otaClient, so this package never keeps a copy that could disagree with the
// fetch machinery that acts on it.
func rpcSetUpdateSource(source string) error {
	switch source {
	case updateSourceGithub, updateSourceGitee, updateSourceCDN, updateSourceR2, updateSourceCustom, updateSourceLocal:
	default:
		return fmt.Errorf("invalid update source: %s", source)
	}
	otaClient.SetSource(source)
	return nil
}

func GetLocalVersion() (systemVersion *semver.Version, appVersion *semver.Version, err error) {
	appVersion, err = semver.NewVersion(builtAppVersion)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid built-in app version: %w", err)
	}

	systemVersionBytes, err := os.ReadFile("/version")
	if err != nil {
		return nil, appVersion, fmt.Errorf("error reading system version: %w", err)
	}

	systemVersion, err = semver.NewVersion(strings.TrimSpace(string(systemVersionBytes)))
	if err != nil {
		return nil, appVersion, fmt.Errorf("invalid system version: %w", err)
	}

	return systemVersion, appVersion, nil
}

type OTAState struct {
	Updating                   bool       `json:"updating"`
	Error                      string     `json:"error,omitempty"`
	MetadataFetchedAt          *time.Time `json:"metadataFetchedAt,omitempty"`
	AppUpdatePending           bool       `json:"appUpdatePending"`
	SystemUpdatePending        bool       `json:"systemUpdatePending"`
	AppDownloadProgress        float32    `json:"appDownloadProgress,omitempty"` // TODO: implement for progress bar
	AppDownloadSpeedBps        float32    `json:"appDownloadSpeedBps"`
	AppDownloadFinishedAt      *time.Time `json:"appDownloadFinishedAt,omitempty"`
	SystemDownloadProgress     float32    `json:"systemDownloadProgress,omitempty"` // TODO: implement for progress bar
	SystemDownloadSpeedBps     float32    `json:"systemDownloadSpeedBps"`
	SystemDownloadFinishedAt   *time.Time `json:"systemDownloadFinishedAt,omitempty"`
	AppVerificationProgress    float32    `json:"appVerificationProgress,omitempty"`
	AppVerifiedAt              *time.Time `json:"appVerifiedAt,omitempty"`
	SystemVerificationProgress float32    `json:"systemVerificationProgress,omitempty"`
	SystemVerifiedAt           *time.Time `json:"systemVerifiedAt,omitempty"`
	AppSignatureVerified       bool       `json:"appSignatureVerified,omitempty"`
	SystemSignatureVerified    bool       `json:"systemSignatureVerified,omitempty"`
	AppSignatureMissing        bool       `json:"appSignatureMissing,omitempty"`
	SystemSignatureMissing     bool       `json:"systemSignatureMissing,omitempty"`
	AppUpdateProgress          float32    `json:"appUpdateProgress,omitempty"` // TODO: implement for progress bar
	AppUpdatedAt               *time.Time `json:"appUpdatedAt,omitempty"`
	SystemUpdateProgress       float32    `json:"systemUpdateProgress,omitempty"` // TODO: port rk_ota, then implement
	SystemUpdatedAt            *time.Time `json:"systemUpdatedAt,omitempty"`
}

var otaState = OTAState{}

func triggerOTAStateUpdate() {
	go func() {
		session := currentSession.Load()
		if session == nil {
			logger.Info().Msg("No active RPC session, skipping update state update")
			return
		}
		writeJSONRPCEvent("otaState", otaState, session)
	}()
}

func cleanupLocalPackage() {
	if err := os.RemoveAll(localPackageDir); err != nil && !os.IsNotExist(err) {
		otaLogger.Warn().Err(err).Str("path", localPackageDir).Msg("failed to cleanup local package")
	}
}

func cleanupStaleLocalPackageOnStartup() {
	if _, err := os.Stat(localPackageDir); os.IsNotExist(err) {
		return
	} else if err != nil {
		otaLogger.Warn().Err(err).Str("path", localPackageDir).Msg("failed to stat local package directory on startup")
		return
	}

	otaLogger.Info().Str("path", localPackageDir).Msg("cleaning up stale local package on startup")
	cleanupLocalPackage()
}

func TryUpdate(ctx context.Context, deviceId string) error {
	if !otaUploadMutex.TryLock() {
		return fmt.Errorf("upload in progress, cannot start update")
	}
	otaUploadMutex.Unlock()

	scopedLogger := otaLogger.With().
		Str("deviceId", deviceId).
		Logger()

	scopedLogger.Info().Msg("Trying to update...")
	if otaState.Updating {
		return fmt.Errorf("update already in progress")
	}

	ota.CleanupUpdateTempFiles(&scopedLogger)

	otaState = OTAState{
		Updating: true,
	}
	triggerOTAStateUpdate()

	defer func() {
		otaState.Updating = false
		triggerOTAStateUpdate()
	}()

	// Pin the source and custom URL together for metadata, downloads and unpacking.
	client := otaClient.Snapshot()
	source := client.Source()

	// Check for local update
	if source == updateSourceLocal {
		return tryLocalUpdate(ctx, &scopedLogger)
	}

	updateStatus, err := getUpdateStatus(ctx, deviceId, client)
	if err != nil {
		otaState.Error = fmt.Sprintf("Error checking for updates: %v", err)
		scopedLogger.Error().Err(err).Msg("Error checking for updates")
		return fmt.Errorf("error checking for updates: %w", err)
	}

	now := time.Now()
	otaState.MetadataFetchedAt = &now
	otaState.AppUpdatePending = updateStatus.AppUpdateAvailable
	otaState.SystemUpdatePending = updateStatus.SystemUpdateAvailable
	triggerOTAStateUpdate()

	local := updateStatus.Local
	remote := updateStatus.Remote
	appUpdateAvailable := updateStatus.AppUpdateAvailable
	systemUpdateAvailable := updateStatus.SystemUpdateAvailable

	rebootNeeded := false

	if appUpdateAvailable {
		scopedLogger.Info().
			Str("local", local.AppVersion).
			Str("remote", remote.AppVersion).
			Msg("App update available")

		err := client.DownloadFile(
			ctx,
			"/userdata/picokvm/bin/kvm_app",
			remote.AppUrl,
			&otaState.AppDownloadProgress,
			&otaState.AppDownloadSpeedBps,
		)
		if err != nil {
			otaState.Error = fmt.Sprintf("Error downloading app update: %v", err)
			scopedLogger.Error().Err(err).Msg("Error downloading app update")
			triggerOTAStateUpdate()
			return err
		}
		downloadFinished := time.Now()
		otaState.AppDownloadFinishedAt = &downloadFinished
		otaState.AppDownloadProgress = 1
		triggerOTAStateUpdate()

		err = client.VerifyFile(
			ctx,
			"/userdata/picokvm/bin/kvm_app",
			remote.AppHash,
			remote.AppSigUrl,
			&otaState.AppVerificationProgress,
			&scopedLogger,
		)
		if err != nil {
			otaState.Error = fmt.Sprintf("Error verifying app update hash: %v", err)
			scopedLogger.Error().Err(err).Msg("Error verifying app update hash")
			triggerOTAStateUpdate()
			return err
		}
		verifyFinished := time.Now()
		otaState.AppVerifiedAt = &verifyFinished
		otaState.AppVerificationProgress = 1
		otaState.AppSignatureVerified = strings.TrimSpace(remote.AppSigUrl) != ""
		otaState.AppUpdatedAt = &verifyFinished
		otaState.AppUpdateProgress = 1
		triggerOTAStateUpdate()

		scopedLogger.Info().Msg("App update downloaded")
		rebootNeeded = true
	} else {
		scopedLogger.Info().Msg("App is up to date")
	}

	if systemUpdateAvailable {
		scopedLogger.Info().
			Str("local", local.SystemVersion).
			Str("remote", remote.SystemVersion).
			Msg("System update available")

		systemTarPath := "/userdata/picokvm/update_system.tar"
		if source == updateSourceGithub || source == updateSourceGitee {
			err := client.PrepareSystemUpdateTarFromKvmSystemZip(
				ctx,
				remote.SystemUrl,
				systemTarPath,
				&otaState.SystemDownloadProgress,
				&otaState.SystemDownloadSpeedBps,
				&otaState.SystemVerificationProgress,
				remote.SystemSigUrl,
				remote.SystemHash,
				&scopedLogger,
			)
			if err != nil {
				otaState.Error = fmt.Sprintf("Error preparing system update: %v", err)
				scopedLogger.Error().Err(err).Msg("Error preparing system update")
				triggerOTAStateUpdate()
				return err
			}
		} else {
			systemZipPath := "/userdata/picokvm/update_system.zip"
			err := client.DownloadFile(
				ctx,
				systemZipPath,
				remote.SystemUrl,
				&otaState.SystemDownloadProgress,
				&otaState.SystemDownloadSpeedBps,
			)
			if err != nil {
				otaState.Error = fmt.Sprintf("Error downloading system update: %v", err)
				scopedLogger.Error().Err(err).Msg("Error downloading system update")
				triggerOTAStateUpdate()
				return err
			}

			err = client.VerifyFile(ctx, systemZipPath, remote.SystemHash, remote.SystemSigUrl, &otaState.SystemVerificationProgress, &scopedLogger)
			if err != nil {
				otaState.Error = fmt.Sprintf("Error preparing system update archive: %v", err)
				scopedLogger.Error().Err(err).Msg("Error preparing system update archive")
				triggerOTAStateUpdate()
				return err
			}

			if err := client.ExtractUpdateSystemTarFromZip(systemZipPath, systemTarPath); err != nil {
				otaState.Error = fmt.Sprintf("Error extracting system update tar: %v", err)
				scopedLogger.Error().Err(err).Msg("Error extracting system update tar")
				triggerOTAStateUpdate()
				return err
			}
		}
		downloadFinished := time.Now()
		otaState.SystemDownloadFinishedAt = &downloadFinished
		otaState.SystemDownloadProgress = 1
		triggerOTAStateUpdate()

		scopedLogger.Info().Msg("System update downloaded")
		verifyFinished := time.Now()
		otaState.SystemVerifiedAt = &verifyFinished
		otaState.SystemVerificationProgress = 1
		otaState.SystemSignatureVerified = strings.TrimSpace(remote.SystemSigUrl) != ""
		triggerOTAStateUpdate()

		scopedLogger.Info().Msg("Starting rk_ota command")
		if _, statErr := os.Stat(systemTarPath); statErr != nil {
			otaState.Error = fmt.Sprintf("System update archive not found: %s (%v)", systemTarPath, statErr)
			scopedLogger.Error().Err(statErr).Str("path", systemTarPath).Msg("System update archive missing")
			triggerOTAStateUpdate()
			return fmt.Errorf("system update archive not found: %s: %w", systemTarPath, statErr)
		}

		cmd := exec.Command("rk_ota", "--misc=update", "--tar_path="+systemTarPath, "--save_dir=/userdata/picokvm/ota_save", "--partition=all")
		var b bytes.Buffer
		cmd.Stdout = &b
		cmd.Stderr = &b
		err = cmd.Start()
		if err != nil {
			otaState.Error = fmt.Sprintf("Error starting rk_ota command: %v", err)
			scopedLogger.Error().Err(err).Msg("Error starting rk_ota command")
			triggerOTAStateUpdate()
			return fmt.Errorf("error starting rk_ota command: %w", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		go func() {
			ticker := time.NewTicker(1800 * time.Millisecond)
			defer ticker.Stop()

			for {
				select {
				case <-ticker.C:
					if otaState.SystemUpdateProgress >= 0.99 {
						return
					}
					otaState.SystemUpdateProgress += 0.01
					if otaState.SystemUpdateProgress > 0.99 {
						otaState.SystemUpdateProgress = 0.99
					}
					triggerOTAStateUpdate()
				case <-ctx.Done():
					return
				}
			}
		}()

		err = cmd.Wait()
		cancel()
		output := b.String()
		if err != nil {
			otaState.Error = fmt.Sprintf("Error executing rk_ota command: %v\nOutput: %s", err, output)
			scopedLogger.Error().
				Err(err).
				Str("output", output).
				Int("exitCode", cmd.ProcessState.ExitCode()).
				Msg("Error executing rk_ota command")
			triggerOTAStateUpdate()
			return fmt.Errorf("error executing rk_ota command: %w\nOutput: %s", err, output)
		}
		scopedLogger.Info().Str("output", output).Msg("rk_ota success")
		updatedAt := time.Now()
		otaState.SystemUpdateProgress = 1
		otaState.SystemUpdatedAt = &updatedAt
		triggerOTAStateUpdate()
		rebootNeeded = true
	} else {
		scopedLogger.Info().Msg("System is up to date")
	}

	if rebootNeeded {
		ota.CleanupUpdateTempFiles(&scopedLogger)
		scopedLogger.Info().Msg("System Rebooting in 10s")
		time.Sleep(10 * time.Second)
		cmd := exec.Command("reboot")
		err := cmd.Start()
		if err != nil {
			otaState.Error = fmt.Sprintf("Failed to start reboot: %v", err)
			scopedLogger.Error().Err(err).Msg("Failed to start reboot")
			return fmt.Errorf("failed to start reboot: %w", err)
		} else {
			os.Exit(0)
		}
	}

	return nil
}

func GetUpdateStatus(ctx context.Context, deviceId string) (*UpdateStatus, error) {
	return getUpdateStatus(ctx, deviceId, otaClient.Snapshot())
}

func getUpdateStatus(ctx context.Context, deviceId string, client *ota.Client) (*UpdateStatus, error) {
	updateStatus := &UpdateStatus{}

	// Get local versions
	systemVersionLocal, appVersionLocal, err := GetLocalVersion()
	if err != nil {
		return updateStatus, fmt.Errorf("error getting local version: %w", err)
	}
	updateStatus.Local = &LocalMetadata{
		AppVersion:    appVersionLocal.String(),
		SystemVersion: systemVersionLocal.String(),
	}

	// Get remote metadata
	remoteMetadata, err := client.FetchUpdateMetadata(ctx, deviceId)
	if err != nil {
		return updateStatus, fmt.Errorf("error checking for updates: %w", err)
	}
	updateStatus.Remote = remoteMetadata

	// Get remote versions
	systemVersionRemote, err := semver.NewVersion(remoteMetadata.SystemVersion)
	if err != nil {
		return updateStatus, fmt.Errorf("error parsing remote system version: %w", err)
	}
	appVersionRemote, err := semver.NewVersion(remoteMetadata.AppVersion)
	if err != nil {
		return updateStatus, fmt.Errorf("error parsing remote app version: %w, %s", err, remoteMetadata.AppVersion)
	}

	updateStatus.SystemUpdateAvailable = systemVersionRemote.GreaterThan(systemVersionLocal)
	updateStatus.AppUpdateAvailable = appVersionRemote.GreaterThan(appVersionLocal)

	updateStatus.AppSignatureMissing = strings.TrimSpace(remoteMetadata.AppSigUrl) == ""
	updateStatus.SystemSignatureMissing = strings.TrimSpace(remoteMetadata.SystemSigUrl) == ""

	return updateStatus, nil
}

func IsUpdatePending() bool {
	return otaState.Updating
}

// make sure our current a/b partition is set as default
func confirmCurrentSystem() {
	output, err := exec.Command("rk_ota", "--misc=now").CombinedOutput()
	if err != nil {
		logger.Warn().Str("output", string(output)).Msg("failed to set current partition in A/B setup")
	}
}

type SignatureUpdateResult struct {
	AppSignatureUpdated    bool   `json:"appSignatureUpdated"`
	SystemSignatureUpdated bool   `json:"systemSignatureUpdated"`
	AppSignatureValid      bool   `json:"appSignatureValid"`
	SystemSignatureValid   bool   `json:"systemSignatureValid"`
	Error                  string `json:"error,omitempty"`
}

func UpdateSignatures(ctx context.Context) (*SignatureUpdateResult, error) {
	result := &SignatureUpdateResult{}

	remoteMetadata, err := otaClient.FetchUpdateMetadata(ctx, "")
	if err != nil {
		result.Error = fmt.Sprintf("failed to fetch remote metadata: %v", err)
		return result, fmt.Errorf("failed to fetch remote metadata: %w", err)
	}

	publicKey := otaClient.GetOTAPublicKey()

	appBinPath := "/userdata/picokvm/bin/kvm_app"
	appSigPath := appBinPath + ".sig"

	if strings.TrimSpace(remoteMetadata.AppSigUrl) != "" {
		err := otaClient.DownloadFile(ctx, appSigPath, remoteMetadata.AppSigUrl, nil, nil)
		if err != nil {
			result.Error = fmt.Sprintf("failed to download app signature: %v", err)
			return result, fmt.Errorf("failed to download app signature: %w", err)
		}
		result.AppSignatureUpdated = true

		sigUnverified := appSigPath + ".unverified"
		if _, statErr := os.Stat(sigUnverified); statErr == nil {
			_ = os.Remove(appSigPath)
			if renameErr := os.Rename(sigUnverified, appSigPath); renameErr != nil {
				result.Error = fmt.Sprintf("failed to rename app signature: %v", renameErr)
				return result, fmt.Errorf("failed to rename app signature: %w", renameErr)
			}
		}

		if publicKey != nil {
			result.AppSignatureValid = ota.VerifyLocalFileSignature(appBinPath, appSigPath, publicKey)
		}
	}

	return result, nil
}

// Stream multipart uploads directly to persistent storage to avoid /tmp temp files on low-memory devices.
func streamMultipartUploadToFile(r *http.Request, fieldName string, targetPath string, validateFilename func(string) error) (string, int64, int, error) {
	reader, err := r.MultipartReader()
	if err != nil {
		return "", 0, http.StatusBadRequest, fmt.Errorf("invalid multipart upload: %w", err)
	}

	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", 0, http.StatusBadRequest, fmt.Errorf("failed to read upload stream: %w", err)
		}

		if part.FormName() != fieldName || part.FileName() == "" {
			_, _ = io.Copy(io.Discard, part)
			_ = part.Close()
			continue
		}

		filename := part.FileName()
		if validateFilename != nil {
			if err := validateFilename(filename); err != nil {
				_ = part.Close()
				return filename, 0, http.StatusBadRequest, err
			}
		}

		out, err := os.Create(targetPath)
		if err != nil {
			_ = part.Close()
			return filename, 0, http.StatusInternalServerError, fmt.Errorf("failed to create target file: %w", err)
		}

		written, copyErr := io.Copy(out, part)
		closeErr := out.Close()
		_ = part.Close()
		if copyErr != nil {
			_ = os.Remove(targetPath)
			return filename, written, http.StatusInternalServerError, fmt.Errorf("failed to save file: %w", copyErr)
		}
		if closeErr != nil {
			_ = os.Remove(targetPath)
			return filename, written, http.StatusInternalServerError, fmt.Errorf("failed to finalize file: %w", closeErr)
		}

		return filename, written, http.StatusOK, nil
	}

	return "", 0, http.StatusBadRequest, fmt.Errorf("no file uploaded")
}

func handleOTAUploadHttp(c *gin.Context) {
	otaUploadMutex.Lock()
	defer otaUploadMutex.Unlock()

	updateType := c.Query("type")
	if updateType != "app" && updateType != "system" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid type parameter, must be 'app' or 'system'"})
		return
	}

	// Check if update is in progress
	if otaState.Updating {
		c.JSON(http.StatusConflict, gin.H{"error": "Update already in progress"})
		return
	}

	// Create upload directory if it doesn't exist
	uploadDir := "/userdata/picokvm/ota_uploads"
	if err := os.MkdirAll(uploadDir, 0o755); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create upload directory"})
		return
	}

	// Determine target filename
	var targetFilename string
	if updateType == "app" {
		targetFilename = "kvm_app.zip"
	} else {
		targetFilename = "update_system.tar"
	}
	targetPath := filepath.Join(uploadDir, targetFilename)

	// Stream the uploaded file directly to persistent storage.
	_, written, statusCode, err := streamMultipartUploadToFile(c.Request, "file", targetPath, func(filename string) error {
		lowerName := strings.ToLower(filename)
		if updateType == "app" && !strings.HasSuffix(lowerName, ".zip") {
			return fmt.Errorf("app firmware must be a .zip file")
		}
		if updateType == "system" && !strings.HasSuffix(lowerName, ".tar") {
			return fmt.Errorf("system firmware must be a .tar file")
		}
		return nil
	})
	if err != nil {
		_ = os.Remove(targetPath)
		c.JSON(statusCode, gin.H{"error": err.Error()})
		return
	}

	// Verify file content
	if updateType == "app" {
		// Verify zip contains kvm_app binary
		if err := ota.VerifyAppZipContent(targetPath); err != nil {
			os.Remove(targetPath)
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Invalid app firmware: %v", err)})
			return
		}
	} else {
		// Verify tar is valid
		if err := ota.VerifySystemTarContent(targetPath); err != nil {
			os.Remove(targetPath)
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Invalid system firmware: %v", err)})
			return
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"message":  "Upload completed",
		"filePath": targetPath,
		"size":     written,
	})
}

func handleLocalPackageUploadHttp(c *gin.Context) {
	otaUploadMutex.Lock()
	defer otaUploadMutex.Unlock()

	// Check if update is in progress
	if otaState.Updating {
		c.JSON(http.StatusConflict, gin.H{"error": "Update already in progress"})
		return
	}

	// Clean up any existing package
	cleanupLocalPackage()

	// Create temp directory
	if err := os.MkdirAll(localPackageDir, 0o755); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create temp directory"})
		return
	}

	// Save ZIP file
	zipPath := filepath.Join(localPackageDir, "pkg.zip")
	_, _, statusCode, err := streamMultipartUploadToFile(c.Request, "file", zipPath, func(filename string) error {
		if !strings.HasSuffix(strings.ToLower(filename), ".zip") {
			return fmt.Errorf("file must be a .zip archive")
		}
		return nil
	})
	if err != nil {
		cleanupLocalPackage()
		c.JSON(statusCode, gin.H{"error": err.Error()})
		return
	}

	// Extract ZIP
	if err := ota.UnzipArchive(zipPath, localPackageDir); err != nil {
		cleanupLocalPackage()
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Failed to extract ZIP: %v", err)})
		return
	}

	// Remove the uploaded archive after extraction to reduce peak storage usage.
	if err := os.Remove(zipPath); err != nil && !os.IsNotExist(err) {
		otaLogger.Warn().Err(err).Str("path", zipPath).Msg("failed to remove uploaded local package archive")
	}

	// Validate version.txt exists
	versionPath := filepath.Join(localPackageDir, "version.txt")
	if _, err := os.Stat(versionPath); os.IsNotExist(err) {
		cleanupLocalPackage()
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid package: version.txt not found"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"success": true})
}

func tryLocalUpdate(ctx context.Context, scopedLogger *zerolog.Logger) error {
	pkgDir := localPackageDir

	// Get package info
	info, err := GetLocalPackageInfo()
	if err != nil {
		return fmt.Errorf("failed to get package info: %w", err)
	}

	scopedLogger.Info().
		Str("appVersion", info.AppVersion).
		Str("systemVersion", info.SystemVersion).
		Bool("hasApp", info.HasApp).
		Bool("hasSystem", info.HasSystem).
		Msg("Local package info")

	// Process App update
	if info.HasApp {
		appPath := filepath.Join(pkgDir, "kvm_app")
		scopedLogger.Info().Str("path", appPath).Msg("Processing local app update")

		otaState.AppUpdatePending = true
		triggerOTAStateUpdate()

		appBinPath := "/userdata/picokvm/bin/kvm_app"
		appBinUnverifiedPath := appBinPath + ".unverified"

		// Stage the new binary at a temporary path before atomically replacing the running app.
		if err := copyFile(appPath, appBinUnverifiedPath); err != nil {
			otaState.Error = fmt.Sprintf("Failed to copy app: %v", err)
			triggerOTAStateUpdate()
			return err
		}

		if err := os.Chmod(appBinUnverifiedPath, 0o755); err != nil {
			otaState.Error = fmt.Sprintf("Failed to chmod app: %v", err)
			triggerOTAStateUpdate()
			return err
		}

		otaState.AppDownloadProgress = 1
		triggerOTAStateUpdate()

		// Verify hash if sha256 file exists
		hashPath := filepath.Join(pkgDir, "kvm_app.sha256")
		if _, err := os.Stat(hashPath); err == nil {
			if err := ota.VerifyLocalPackageHash(appBinUnverifiedPath, hashPath, scopedLogger); err != nil {
				otaState.Error = fmt.Sprintf("Failed to verify app hash: %v", err)
				triggerOTAStateUpdate()
				return err
			}
		}

		otaState.AppVerificationProgress = 1
		now := time.Now()
		otaState.AppVerifiedAt = &now
		triggerOTAStateUpdate()

		if err := os.Rename(appBinUnverifiedPath, appBinPath); err != nil {
			otaState.Error = fmt.Sprintf("Failed to finalize app update: %v", err)
			triggerOTAStateUpdate()
			return err
		}

		otaState.AppUpdatedAt = &now
		otaState.AppUpdateProgress = 1
		triggerOTAStateUpdate()
	}

	// Process System update
	if info.HasSystem {
		systemPath := filepath.Join(pkgDir, "update_system.zip")
		scopedLogger.Info().Str("path", systemPath).Msg("Processing local system update")

		otaState.SystemUpdatePending = true
		triggerOTAStateUpdate()

		systemTarPath := "/userdata/picokvm/update_system.tar"
		systemTarUnverifiedPath := systemTarPath + ".unverified"

		// Extract the tarball to a temporary path first, matching the remote update flow.
		if err := otaClient.ExtractUpdateSystemTarFromZip(systemPath, systemTarUnverifiedPath); err != nil {
			otaState.Error = fmt.Sprintf("Failed to extract system update: %v", err)
			triggerOTAStateUpdate()
			return err
		}

		otaState.SystemDownloadProgress = 1
		triggerOTAStateUpdate()

		// Verify hash if sha256 file exists
		hashPath := filepath.Join(pkgDir, "update_system.zip.sha256")
		if _, err := os.Stat(hashPath); err == nil {
			if err := ota.VerifyLocalPackageHash(systemPath, hashPath, scopedLogger); err != nil {
				otaState.Error = fmt.Sprintf("Failed to verify system hash: %v", err)
				triggerOTAStateUpdate()
				return err
			}
		}

		otaState.SystemVerificationProgress = 1
		now := time.Now()
		otaState.SystemVerifiedAt = &now
		triggerOTAStateUpdate()

		if err := os.Rename(systemTarUnverifiedPath, systemTarPath); err != nil {
			otaState.Error = fmt.Sprintf("Failed to finalize system update: %v", err)
			triggerOTAStateUpdate()
			return err
		}

		// Run rk_ota
		scopedLogger.Info().Msg("Starting rk_ota command")
		cmd := exec.Command("rk_ota", "--misc=update", "--tar_path="+systemTarPath, "--save_dir=/userdata/picokvm/ota_save", "--partition=all")
		var b bytes.Buffer
		cmd.Stdout = &b
		cmd.Stderr = &b
		err = cmd.Run()
		if err != nil {
			output := b.String()
			otaState.Error = fmt.Sprintf("Error executing rk_ota: %v\nOutput: %s", err, output)
			triggerOTAStateUpdate()
			return fmt.Errorf("error executing rk_ota: %w\nOutput: %s", err, output)
		}

		now = time.Now()
		otaState.SystemUpdatedAt = &now
		otaState.SystemUpdateProgress = 1
		triggerOTAStateUpdate()
	}

	// Clean up local package
	cleanupLocalPackage()

	// Reboot
	scopedLogger.Info().Msg("Local update completed, rebooting in 10s")
	time.Sleep(10 * time.Second)
	rebootCmd := exec.Command("reboot")
	if err := rebootCmd.Start(); err != nil {
		return fmt.Errorf("failed to start reboot: %w", err)
	}
	os.Exit(0)
	return nil
}
