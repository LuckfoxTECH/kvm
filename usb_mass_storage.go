package kvm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"kvm/internal/nbd"
	"kvm/internal/uploadlimit"
	"kvm/resource"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pion/webrtc/v4"
	"github.com/psanford/httpreadat"
)

func writeFile(path string, data string) error {
	return os.WriteFile(path, []byte(data), 0644)
}

func getMassStorageImage() (string, error) {
	massStorageFunctionPath, err := gadget.GetPath("mass_storage_lun0")
	if err != nil {
		return "", fmt.Errorf("failed to get mass storage path: %w", err)
	}

	imagePath, err := os.ReadFile(path.Join(massStorageFunctionPath, "file"))
	if err != nil {
		return "", fmt.Errorf("failed to get mass storage image path: %w", err)
	}
	return strings.TrimSpace(string(imagePath)), nil
}

func setMassStorageImage(imagePath string) error {
	massStorageFunctionPath, err := gadget.GetPath("mass_storage_lun0")
	if err != nil {
		return fmt.Errorf("failed to get mass storage path: %w", err)
	}

	if err := writeFile(path.Join(massStorageFunctionPath, "file"), imagePath); err != nil {
		return fmt.Errorf("failed to set image path: %w", err)
	}
	return nil
}

// isMassStorageBusy reports whether configfs refused the write because the host
// still holds the medium open.
func isMassStorageBusy(err error) bool {
	return errors.Is(err, syscall.EBUSY) ||
		strings.Contains(err.Error(), "device or resource busy")
}

// massStorageThreadName is the comm of the f_mass_storage worker thread, set by
// kthread_create(fsg_main_thread, common, "file-storage") in
// drivers/usb/gadget/function/f_mass_storage.c.
const massStorageThreadName = "file-storage"

// forceEjectMassStorageLun asks the kernel to drop the medium on the host side.
// A plain write of an empty backing file is refused with EBUSY for as long as the
// host keeps the LUN open - a mounted filesystem, or a write cache it has not
// flushed - and clearing lun.0/file alone can never succeed in that state.
//
// Kernels from v6.0 expose forced_eject for this (commit 421c8d9a20da, "usb:
// gadget: f_mass_storage: forced_eject attribute"). Older kernels such as the
// 5.10 LTS have no such attribute, but their mass storage thread still handles
// SIGUSR1: handle_exception() cancels the in-flight transfers and clears
// prevent_medium_removal, which is the very flag fsg_store_file() checks before
// refusing the write. That was the documented workaround before forced_eject
// existed, so signal the thread rather than tearing the whole gadget down.
func forceEjectMassStorageLun() error {
	lunPath, err := gadget.GetPath("mass_storage_lun0")
	if err != nil {
		return fmt.Errorf("failed to get mass storage path: %w", err)
	}

	ejectPath := path.Join(lunPath, "forced_eject")
	if _, statErr := os.Stat(ejectPath); statErr == nil {
		if err := writeFile(ejectPath, "1"); err != nil {
			return fmt.Errorf("failed to force eject lun: %w", err)
		}
		return nil
	}

	return signalMassStorageThread()
}

// signalMassStorageThread makes the f_mass_storage thread run handle_exception()
// by sending it SIGUSR1. That is the only eject mechanism kernels before v6.0
// offer; it releases the medium without unbinding the gadget.
func signalMassStorageThread() error {
	pid, err := findMassStorageThread()
	if err != nil {
		return err
	}

	if err := syscall.Kill(pid, syscall.SIGUSR1); err != nil {
		return fmt.Errorf("failed to signal %s thread %d: %w", massStorageThreadName, pid, err)
	}

	// handle_exception() runs on that thread; give it a moment to cancel the
	// pending transfers and clear prevent_medium_removal before the caller
	// retries the write that failed with EBUSY.
	time.Sleep(100 * time.Millisecond)

	return nil
}

// findMassStorageThread locates the f_mass_storage kernel thread.
func findMassStorageThread() (int, error) {
	if out, err := exec.Command("pgrep", "-x", massStorageThreadName).Output(); err == nil {
		if fields := strings.Fields(string(out)); len(fields) > 0 {
			if pid, convErr := strconv.Atoi(fields[0]); convErr == nil {
				return pid, nil
			}
		}
	}

	// pgrep is not guaranteed to be on every image, and the thread is visible
	// under /proc regardless, so fall back to matching its comm.
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, fmt.Errorf("failed to list /proc: %w", err)
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		comm, readErr := os.ReadFile("/proc/" + entry.Name() + "/comm")
		if readErr != nil || strings.TrimSpace(string(comm)) != massStorageThreadName {
			continue
		}

		pid, convErr := strconv.Atoi(entry.Name())
		if convErr != nil {
			continue
		}

		return pid, nil
	}

	return 0, fmt.Errorf("no %s kernel thread found", massStorageThreadName)
}

func setMassStorageMode(cdrom bool) error {
	mode := "0"
	if cdrom {
		mode = "1"
	}

	err, changed := gadget.OverrideGadgetConfig("mass_storage_lun0", "cdrom", mode)
	if err != nil {
		return fmt.Errorf("failed to set cdrom mode: %w", err)
	}

	if !changed {
		return nil
	}

	return gadget.UpdateGadgetConfig()
}

func onDiskMessage(msg webrtc.DataChannelMessage) {
	logger.Info().Int("len", len(msg.Data)).Msg("Disk Message")
	diskReadChan <- msg.Data
}

func mountImage(imagePath string) error {
	err := setMassStorageImage("")
	if err != nil {
		return fmt.Errorf("remove mass storage image error: %w", err)
	}
	err = setMassStorageImage(imagePath)
	if err != nil {
		return fmt.Errorf("set mass storage image error: %w", err)
	}
	err = setMassStorageImage(imagePath)
	if err != nil {
		return fmt.Errorf("set Mass Storage Image Error: %w", err)
	}
	return nil
}

var nbdDevice *nbd.Device

const imagesFolder = "/userdata/picokvm/share"
const SDImagesFolder = "/mnt/sdcard"

// uploadFreeSpaceReserve is the headroom kept free on the medium an upload lands
// on. On an eMMC boot it protects /userdata, which also carries the OTA package,
// the config and the binaries; on an SD card it keeps the filesystem usable
// instead of leaving it with no room for its own metadata. When the system boots
// from the card the share folder sits on that card too, so local uploads get the
// same protection there.
const uploadFreeSpaceReserve = 128 << 20

// uploadPendingBytes reports how many bytes the pending uploads on dir still have
// to write, ignoring exclude. Reservations have to be counted: bytes accepted but
// not yet on disk are missing from the free space figure, so without this two
// concurrent uploads could both claim the same room.
func uploadPendingBytes(dir, exclude string) int64 {
	pendingUploadsMutex.Lock()
	defer pendingUploadsMutex.Unlock()
	var total int64
	for uploadId, upload := range pendingUploads {
		if uploadId == exclude || upload.Dir != dir {
			continue
		}
		if remaining := upload.Size - upload.AlreadyUploadedBytes; remaining > 0 {
			total += remaining
		}
	}
	return total
}

// uploadCapacity reports how many more bytes fit on the filesystem holding dir,
// minus the reserve and what the other pending uploads there still expect to
// write. Bavail is used rather than Bfree so the blocks the kernel keeps for root
// are not counted as writable. allowLowSpace drops the reserve for users who
// accepted the warning about eating the headroom the system keeps for itself.
func uploadCapacity(dir, exclude string, allowLowSpace bool) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, fmt.Errorf("failed to read free space of %s: %w", dir, err)
	}
	free := int64(stat.Bavail) * int64(stat.Bsize)
	if !allowLowSpace {
		free -= uploadFreeSpaceReserve
	}
	free -= uploadPendingBytes(dir, exclude)
	if free <= 0 {
		return 0, nil
	}
	return free, nil
}

// checkUploadFits rejects an upload whose remaining bytes cannot land on dir.
// Only the bytes still to be streamed are compared, so resuming a partially
// uploaded image needs the remainder free, not the whole file.
func checkUploadFits(dir string, remaining int64, allowLowSpace bool) error {
	if remaining <= 0 {
		return nil
	}
	// The upload being started is not registered yet, so nothing is excluded.
	capacity, err := uploadCapacity(dir, "", allowLowSpace)
	if err != nil {
		return err
	}
	if remaining > capacity {
		return fmt.Errorf("not enough free space on %s: upload needs %s more, %s available",
			dir, formatByteCount(remaining), formatByteCount(capacity))
	}
	return nil
}

// checkResumableUpload rejects a resume that can never finish. A .incomplete left
// behind that is already at least as large as the file the client names would
// stream nothing, never match the expected size, and stay on disk forever, so the
// user is asked to clear it instead.
func checkResumableUpload(filename string, size, alreadyUploadedBytes int64) error {
	if alreadyUploadedBytes < size {
		return nil
	}
	return fmt.Errorf("stale partial upload of %q holds %s, delete %s.incomplete and retry",
		filename, formatByteCount(alreadyUploadedBytes), filename)
}

// formatByteCount renders a byte count for the messages the UI shows verbatim.
func formatByteCount(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func initImagesFolder() error {
	err := os.MkdirAll(imagesFolder, 0755)
	if err != nil {
		return fmt.Errorf("failed to create images folder: %w", err)
	}
	return nil
}

func rpcMountBuiltInImage(filename string) error {
	logger.Info().Str("filename", filename).Msg("Mount Built-In Image")
	if err := initImagesFolder(); err != nil {
		return err
	}

	filename, err := sanitizeFilename(filename)
	if err != nil {
		return fmt.Errorf("invalid filename: %w", err)
	}

	imagePath := filepath.Join(imagesFolder, filename)

	// Check if the file exists in the imagesFolder
	if _, err := os.Stat(imagePath); err == nil {
		return mountImage(imagePath)
	}

	// If not, try to find it in ResourceFS
	file, err := resource.ResourceFS.Open(filename)
	if err != nil {
		return fmt.Errorf("image %s not found in built-in resources: %w", filename, err)
	}
	defer file.Close()

	// Create the file in imagesFolder
	outFile, err := os.Create(imagePath)
	if err != nil {
		return fmt.Errorf("failed to create image file: %w", err)
	}
	defer outFile.Close()

	// Copy the content
	_, err = io.Copy(outFile, file)
	if err != nil {
		return fmt.Errorf("failed to write image file: %w", err)
	}

	// Mount the newly created image
	return mountImage(imagePath)
}

func getMassStorageCDROMEnabled() (bool, error) {
	massStorageFunctionPath, err := gadget.GetPath("mass_storage_lun0")
	if err != nil {
		return false, fmt.Errorf("failed to get mass storage path: %w", err)
	}
	data, err := os.ReadFile(path.Join(massStorageFunctionPath, "cdrom"))
	if err != nil {
		return false, fmt.Errorf("failed to read cdrom mode: %w", err)
	}
	// Trim any whitespace characters. It has a newline at the end
	trimmedData := strings.TrimSpace(string(data))
	return trimmedData == "1", nil
}

type VirtualMediaUrlInfo struct {
	Usable bool
	Reason string //only populated if Usable is false
	Size   int64
}

func rpcCheckMountUrl(url string) (*VirtualMediaUrlInfo, error) {
	return nil, errors.New("not implemented")
}

type VirtualMediaSource string

const (
	WebRTC    VirtualMediaSource = "WebRTC"
	HTTP      VirtualMediaSource = "HTTP"
	Storage   VirtualMediaSource = "Storage"
	SDStorage VirtualMediaSource = "SDStorage"
)

type VirtualMediaMode string

const (
	CDROM VirtualMediaMode = "CDROM"
	Disk  VirtualMediaMode = "Disk"
)

type VirtualMediaState struct {
	Source   VirtualMediaSource `json:"source"`
	Mode     VirtualMediaMode   `json:"mode"`
	Filename string             `json:"filename,omitempty"`
	URL      string             `json:"url,omitempty"`
	Path     string             `json:"path,omitempty"`
	Size     int64              `json:"size"`
}

var currentVirtualMediaState *VirtualMediaState
var virtualMediaStateMutex sync.RWMutex

func rpcGetVirtualMediaState() (*VirtualMediaState, error) {
	virtualMediaStateMutex.RLock()
	defer virtualMediaStateMutex.RUnlock()
	return currentVirtualMediaState, nil
}

// detachMassStorageImage clears the LUN backing file. It returns an EBUSY error
// when the host keeps the medium open and this kernel offers no way to eject it.
func detachMassStorageImage() error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		lastErr = setMassStorageImage("\n")
		if lastErr == nil {
			return nil
		}
		if !isMassStorageBusy(lastErr) {
			return lastErr
		}

		if attempt == 0 {
			if ejectErr := forceEjectMassStorageLun(); ejectErr != nil {
				// Neither forced_eject nor the mass storage thread accepted the eject,
				// so retrying the same write can never succeed. Hand the EBUSY back
				// and let the caller rebuild the gadget.
				logger.Info().
					Err(ejectErr).
					Msg("forced_eject unavailable, the gadget must be rebuilt to release the medium")
				return lastErr
			}
			logger.Info().Msg("forced eject of mass storage LUN succeeded, retrying detach")
			// The host needs a moment to let go of the medium.
			time.Sleep(100 * time.Millisecond)
			continue
		}

		logger.Warn().Err(lastErr).Int("attempt", attempt+1).Msg("unmount attempt failed, retrying...")
		time.Sleep(time.Duration(attempt+1) * 500 * time.Millisecond)
	}
	return lastErr
}

// rpcUnmountImage detaches the current mass storage image on behalf of the user
// and drops the auto-mount entry when it points to that image, otherwise the
// image would be mounted again on the next boot.
func rpcUnmountImage() error {
	return unmountImage(true)
}

// unmountImage detaches the current mass storage image. clearAutoMount is only set
// for user-initiated unmounts; internal paths (USB reinit, session close, gadget
// device change) must keep the configured auto-mount image.
func unmountImage(clearAutoMount bool) error {
	virtualMediaStateMutex.Lock()

	unmounted := currentVirtualMediaState

	detachErr := detachMassStorageImage()
	needGadgetRebuild := detachErr != nil && isMassStorageBusy(detachErr)
	if detachErr != nil && !needGadgetRebuild {
		virtualMediaStateMutex.Unlock()
		logger.Warn().Err(detachErr).Msg("Remove Mass Storage Image Error")
		return fmt.Errorf("failed to detach mass storage image: %w", detachErr)
	}

	// Clear the state before any gadget rebuild: rpcReinitializeUsbGadget unmounts a
	// mounted image by calling back into this function, and this mutex is not
	// reentrant, so leaving the state set would deadlock on itself.
	currentVirtualMediaState = nil
	clearPersistedVirtualMediaState()
	virtualMediaStateMutex.Unlock()

	if nbdDevice != nil {
		nbdDevice.Close()
		nbdDevice = nil
	}

	if clearAutoMount {
		clearAutoMountForUnmountedImage(unmounted)
	}

	if !needGadgetRebuild {
		return nil
	}

	// rpcReinitializeUsbGadget detaches the image before rebuilding, so landing here
	// from inside a rebuild means that rebuild already owns the recovery: it is about
	// to replace the gadget anyway, and detaching the UDC underneath it would only
	// fight it.
	reinitLock.Lock()
	rebuilding := isReinitializing
	reinitLock.Unlock()
	if rebuilding {
		logger.Warn().Msg("gadget rebuild already in progress, leaving the mass storage detach to it")
		return nil
	}

	// The host refuses to release the medium and this kernel cannot force an eject.
	// Detaching the gadget from the UDC makes the host drop its handle, and the
	// rebuild is what brings it back: unbinding alone leaves the HID nodes dead
	// (/dev/hidg1 disappears) so the keyboard and mouse stay disconnected.
	logger.Warn().Msg("mass storage is held by the host, detaching the gadget and rebuilding USB")
	if err := gadget.UnbindUDC(); err != nil {
		logger.Warn().Err(err).Msg("failed to unbind UDC")
		return fmt.Errorf("failed to release mass storage: %w", err)
	}

	time.Sleep(200 * time.Millisecond)

	if err := setMassStorageImage("\n"); err != nil {
		logger.Warn().Err(err).Msg("failed to clear mass storage image after UDC unbind")
	}

	if err := rpcReinitializeUsbGadget(); err != nil {
		logger.Error().Err(err).Msg("failed to rebuild USB gadget after mass storage detach")
		return fmt.Errorf("failed to release mass storage: %w", err)
	}

	// rpcReinitializeUsbGadget recreates the configfs gadget but does not attach it,
	// so bind the new instance by its UDC name or the host never sees it again. The
	// dwc3 driver bind used by the emulation switch is the wrong half here: dwc3 is
	// still bound, only the configfs UDC attachment was dropped.
	if err := gadget.BindUDC(); err != nil {
		logger.Error().Err(err).Msg("failed to rebind UDC after gadget rebuild")
		return fmt.Errorf("failed to release mass storage: %w", err)
	}

	logger.Info().Msg("USB gadget rebuilt after releasing the mass storage medium")
	return nil
}

var httpRangeReader *httpreadat.RangeReader

func getInitialVirtualMediaState() (*VirtualMediaState, error) {
	cdromEnabled, err := getMassStorageCDROMEnabled()
	if err != nil {
		return nil, fmt.Errorf("failed to get mass storage cdrom enabled: %w", err)
	}

	diskPath, err := getMassStorageImage()
	if err != nil {
		return nil, fmt.Errorf("failed to get mass storage image: %w", err)
	}

	initialState := &VirtualMediaState{
		Source: Storage,
		Mode:   Disk,
	}

	if cdromEnabled {
		initialState.Mode = CDROM
	}

	// TODO: check if it's WebRTC or HTTP
	switch diskPath {
	case "":
		return nil, nil
	case "/dev/nbd0":
		initialState.Source = HTTP
		initialState.URL = "/"
		initialState.Size = 1
	default:
		initialState.Filename = filepath.Base(diskPath)
		// get size from file
		logger.Info().Str("diskPath", diskPath).Msg("getting file size")
		info, err := os.Stat(diskPath)
		if err != nil {
			return nil, fmt.Errorf("[rpcGetInitialVirtualMediaState]failed to get file info: %w", err)
		}
		initialState.Size = info.Size()
	}

	return initialState, nil
}

func setInitialVirtualMediaState() error {
	virtualMediaStateMutex.Lock()
	defer virtualMediaStateMutex.Unlock()
	initialState, err := getInitialVirtualMediaState()
	if err != nil {
		return fmt.Errorf("failed to get initial virtual media state: %w", err)
	}

	// system_info.img is provided through auto-mount only. If the user disabled
	// auto-mount (auto_mount_image: null) the gadget may still expose it after an
	// app restart, so detach it instead of resurrecting it.
	if initialState != nil && initialState.Filename == systemInfoImageFilename && config.AutoMountImage == nil {
		logger.Info().Msg("auto-mount disabled, detaching system_info.img from the gadget")
		if err := setMassStorageImage("\n"); err != nil {
			logger.Warn().Err(err).Msg("failed to detach system_info.img from the gadget")
		} else {
			clearPersistedVirtualMediaState()
		}
		currentVirtualMediaState = nil
		return nil
	}

	currentVirtualMediaState = initialState

	logger.Info().Interface("initial_virtual_media_state", initialState).Msg("initial virtual media state set")
	return nil
}

// clearAutoMountForUnmountedImage clears the auto-mount entry when it points to
// the image the user just unmounted.
func clearAutoMountForUnmountedImage(unmounted *VirtualMediaState) {
	if unmounted == nil || config.AutoMountImage == nil {
		return
	}

	source := "kvm"
	if unmounted.Source == SDStorage {
		source = "sd"
	}

	if config.AutoMountImage.Filename != unmounted.Filename || config.AutoMountImage.Source != source {
		return
	}

	config.AutoMountImage = nil
	if err := SaveConfig(); err != nil {
		logger.Warn().Err(err).Msg("failed to clear auto-mount config after unmount")
	}
}

// clearPersistedAutoMountState drops the persisted virtual media entry when it
// points to the image configured for auto-mount, so that disabling auto-mount also
// stops the image from being remounted after a restart. Callers persist the config.
func clearPersistedAutoMountState(autoMount *AutoMountImageConfig, persisted *VirtualMediaState) bool {
	if autoMount == nil || persisted == nil {
		return false
	}

	source := "kvm"
	if persisted.Source == SDStorage {
		source = "sd"
	}

	if persisted.Filename != autoMount.Filename || source != autoMount.Source {
		return false
	}

	config.PersistedVirtualMediaState = nil
	return true
}

func persistVirtualMediaState(state *VirtualMediaState) {
	config.PersistedVirtualMediaState = state
	if err := SaveConfig(); err != nil {
		logger.Error().Err(err).Msg("failed to persist virtual media state")
	}
}

func clearPersistedVirtualMediaState() {
	config.PersistedVirtualMediaState = nil
	if err := SaveConfig(); err != nil {
		logger.Error().Err(err).Msg("failed to clear persisted virtual media state")
	}
}

func remountPersistedVirtualMediaState() {
	if config.PersistedVirtualMediaState == nil {
		return
	}

	state := config.PersistedVirtualMediaState

	// system_info.img is tracked by auto_mount_image only. Its persisted entry must
	// not resurrect it: when the user disabled auto-mount (auto_mount_image: null)
	// it has to stay unmounted, and when auto-mount is enabled initAutoMountImage
	// mounts it anyway, after writeSystemInfoImg finished.
	if state.Filename == systemInfoImageFilename {
		logger.Info().Msg("dropping persisted virtual media state of system_info.img, auto-mount owns it")
		clearPersistedVirtualMediaState()
		return
	}

	logger.Info().Interface("state", state).Msg("attempting to remount persisted virtual media")

	var err error
	switch state.Source {
	case Storage:
		err = rpcMountWithStorage(state.Filename, state.Mode)
	case SDStorage:
		err = rpcMountWithSDStorage(state.Filename, state.Mode)
	default:
		logger.Warn().Str("source", string(state.Source)).Msg("unsupported source for auto-remount, clearing state")
		clearPersistedVirtualMediaState()
		return
	}

	if err != nil {
		logger.Error().Err(err).Msg("failed to remount persisted virtual media, clearing state")
		clearPersistedVirtualMediaState()
	}
}

func rpcMountWithHTTP(url string, mode VirtualMediaMode) error {
	virtualMediaStateMutex.Lock()
	if currentVirtualMediaState != nil {
		virtualMediaStateMutex.Unlock()
		return fmt.Errorf("another virtual media is already mounted")
	}
	httpRangeReader = httpreadat.New(url)
	n, err := httpRangeReader.Size()
	if err != nil {
		virtualMediaStateMutex.Unlock()
		return fmt.Errorf("failed to use http url: %w", err)
	}
	logger.Info().Str("url", url).Int64("size", n).Msg("using remote url")

	if err := setMassStorageMode(mode == CDROM); err != nil {
		return fmt.Errorf("failed to set mass storage mode: %w", err)
	}

	currentVirtualMediaState = &VirtualMediaState{
		Source: HTTP,
		Mode:   mode,
		URL:    url,
		Size:   n,
	}
	virtualMediaStateMutex.Unlock()

	logger.Debug().Msg("Starting nbd device")
	nbdDevice = newNBDDevice()
	err = nbdDevice.Start()
	if err != nil {
		logger.Warn().Err(err).Msg("failed to start nbd device")
		return err
	}
	logger.Debug().Msg("nbd device started")
	//TODO: replace by polling on block device having right size
	time.Sleep(1 * time.Second)
	err = setMassStorageImage("/dev/nbd0")
	if err != nil {
		return err
	}
	logger.Info().Msg("usb mass storage mounted")
	return nil
}

func rpcMountWithWebRTC(filename string, size int64, mode VirtualMediaMode) error {
	virtualMediaStateMutex.Lock()
	if currentVirtualMediaState != nil {
		virtualMediaStateMutex.Unlock()
		return fmt.Errorf("another virtual media is already mounted")
	}
	currentVirtualMediaState = &VirtualMediaState{
		Source:   WebRTC,
		Mode:     mode,
		Filename: filename,
		Size:     size,
	}
	virtualMediaStateMutex.Unlock()

	if err := setMassStorageMode(mode == CDROM); err != nil {
		return fmt.Errorf("failed to set mass storage mode: %w", err)
	}

	logger.Debug().Interface("currentVirtualMediaState", currentVirtualMediaState).Msg("currentVirtualMediaState")
	logger.Debug().Msg("Starting nbd device")
	nbdDevice = newNBDDevice()
	err := nbdDevice.Start()
	if err != nil {
		logger.Warn().Err(err).Msg("failed to start nbd device")
		return err
	}
	logger.Debug().Msg("nbd device started")
	//TODO: replace by polling on block device having right size
	time.Sleep(1 * time.Second)
	err = setMassStorageImage("/dev/nbd0")
	if err != nil {
		return err
	}
	logger.Info().Msg("usb mass storage mounted")
	return nil
}

func rpcMountWithStorage(filename string, mode VirtualMediaMode) error {
	filename, err := sanitizeFilename(filename)
	if err != nil {
		return err
	}

	virtualMediaStateMutex.Lock()
	defer virtualMediaStateMutex.Unlock()
	if currentVirtualMediaState != nil {
		// Auto-unmount before mounting new image
		logger.Info().Msg("auto-unmounting current image before mounting new one")
		if err := setMassStorageImage("\n"); err != nil {
			logger.Warn().Err(err).Msg("failed to unmount current image")
		}
		time.Sleep(500 * time.Millisecond)
		if nbdDevice != nil {
			nbdDevice.Close()
			nbdDevice = nil
		}
		currentVirtualMediaState = nil
		clearPersistedVirtualMediaState()
	}

	fullPath := filepath.Join(imagesFolder, filename)
	fileInfo, err := os.Stat(fullPath)
	if err != nil {
		return fmt.Errorf("[rpcMountWithStorage]failed to get file info: %w", err)
	}

	if err := setMassStorageMode(mode == CDROM); err != nil {
		return fmt.Errorf("failed to set mass storage mode: %w", err)
	}

	err = setMassStorageImage(fullPath)
	if err != nil {
		return fmt.Errorf("failed to set mass storage image: %w", err)
	}
	currentVirtualMediaState = &VirtualMediaState{
		Source:   Storage,
		Mode:     mode,
		Filename: filename,
		Path:     fullPath,
		Size:     fileInfo.Size(),
	}
	// system_info.img is persisted through auto_mount_image only; a persisted entry
	// would bypass the explicit null "disabled" marker after a restart.
	if filename != systemInfoImageFilename {
		persistVirtualMediaState(currentVirtualMediaState)
	}
	return nil
}

func rpcMountWithSDStorage(filename string, mode VirtualMediaMode) error {
	filename, err := sanitizeFilename(filename)
	if err != nil {
		return err
	}

	virtualMediaStateMutex.Lock()
	defer virtualMediaStateMutex.Unlock()
	if currentVirtualMediaState != nil {
		// Auto-unmount before mounting new image
		logger.Info().Msg("auto-unmounting current image before mounting new one")
		if err := setMassStorageImage("\n"); err != nil {
			logger.Warn().Err(err).Msg("failed to unmount current image")
		}
		time.Sleep(500 * time.Millisecond)
		if nbdDevice != nil {
			nbdDevice.Close()
			nbdDevice = nil
		}
		currentVirtualMediaState = nil
		clearPersistedVirtualMediaState()
	}

	fullPath := filepath.Join(SDImagesFolder, filename)
	fileInfo, err := os.Stat(fullPath)
	if err != nil {
		return fmt.Errorf("[rpcMountWithSDStorage]failed to get file info: %w", err)
	}

	if err := setMassStorageMode(mode == CDROM); err != nil {
		return fmt.Errorf("failed to set mass storage mode: %w", err)
	}

	err = setMassStorageImage(fullPath)
	if err != nil {
		return fmt.Errorf("failed to set mass storage image: %w", err)
	}
	currentVirtualMediaState = &VirtualMediaState{
		Source:   SDStorage,
		Mode:     mode,
		Filename: filename,
		Path:     fullPath,
		Size:     fileInfo.Size(),
	}
	persistVirtualMediaState(currentVirtualMediaState)
	return nil
}

// newNBDDevice builds the block device with this daemon's logger and the virtual
// media backend.
func newNBDDevice() *nbd.Device {
	return nbd.New(&nbd.Options{
		Backend:  remoteImageBackend{},
		Logger:   nbdLogger,
		ReadOnly: true,
	})
}

type StorageSpace struct {
	BytesUsed  int64 `json:"bytesUsed"`
	BytesFree  int64 `json:"bytesFree"`
	BytesAvail int64 `json:"bytesAvail"`
}

// storageSpaceOf reports the space of the filesystem holding dir in the same terms
// the upload limiter uses: the reserve an upload may not touch counts as used, so
// the bar the UI draws and the file size it accepts cannot disagree. BytesAvail is
// the same figure without the reserve, so a client can tell an upload that fits
// only by eating into it from one that cannot fit at all.
func storageSpaceOf(dir string) (*StorageSpace, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return nil, err
	}
	blockSize := int64(stat.Bsize)
	totalSpace := int64(stat.Blocks) * blockSize
	// Bavail is what a non-root writer may actually use.
	availSpace := int64(stat.Bavail) * blockSize
	if availSpace < 0 {
		availSpace = 0
	}
	freeSpace := availSpace - uploadFreeSpaceReserve
	if freeSpace <= 0 {
		freeSpace = 0
	}
	return &StorageSpace{
		BytesUsed:  totalSpace - freeSpace,
		BytesFree:  freeSpace,
		BytesAvail: availSpace,
	}, nil
}

func rpcGetStorageSpace() (*StorageSpace, error) {
	space, err := storageSpaceOf(imagesFolder)
	if err != nil {
		return nil, fmt.Errorf("failed to get storage stats: %v", err)
	}
	return space, nil
}

type StorageFile struct {
	Filename  string    `json:"filename"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"createdAt"`
}

type StorageFiles struct {
	Files []StorageFile `json:"files"`
}

func rpcListStorageFiles() (*StorageFiles, error) {
	files, err := os.ReadDir(imagesFolder)
	if err != nil {
		return nil, fmt.Errorf("failed to read directory: %v", err)
	}

	storageFiles := make([]StorageFile, 0)
	for _, file := range files {
		if file.IsDir() {
			continue
		}

		info, err := file.Info()
		if err != nil {
			return nil, fmt.Errorf("failed to get file info: %v", err)
		}

		storageFiles = append(storageFiles, StorageFile{
			Filename:  file.Name(),
			Size:      info.Size(),
			CreatedAt: info.ModTime(),
		})
	}

	return &StorageFiles{Files: storageFiles}, nil
}

func sanitizeFilename(filename string) (string, error) {
	cleanPath := filepath.Clean(filename)
	if filepath.IsAbs(cleanPath) || strings.Contains(cleanPath, "..") {
		return "", errors.New("invalid filename")
	}
	sanitized := filepath.Base(cleanPath)
	if sanitized == "." || sanitized == string(filepath.Separator) {
		return "", errors.New("invalid filename")
	}
	return sanitized, nil
}

func rpcDeleteStorageFile(filename string) error {
	sanitizedFilename, err := sanitizeFilename(filename)
	if err != nil {
		return err
	}

	fullPath := filepath.Join(imagesFolder, sanitizedFilename)

	if _, err := os.Stat(fullPath); os.IsNotExist(err) {
		return fmt.Errorf("file does not exist: %s", filename)
	}

	err = os.Remove(fullPath)
	if err != nil {
		return fmt.Errorf("failed to delete file: %v", err)
	}
	releasePendingUploadsFor(imagesFolder, sanitizedFilename)

	// Clear auto-mount config if the deleted file was set for auto-mount
	if config.AutoMountImage != nil && config.AutoMountImage.Filename == sanitizedFilename && config.AutoMountImage.Source == "kvm" {
		config.AutoMountImage = nil
		if err := SaveConfig(); err != nil {
			usbLogger.Warn().Err(err).Msg("failed to clear auto-mount config after file deletion")
		}
	}

	return nil
}

type StorageFileUpload struct {
	AlreadyUploadedBytes int64  `json:"alreadyUploadedBytes"`
	DataChannel          string `json:"dataChannel"`
}

const uploadIdPrefix = "upload_"

func rpcStartStorageFileUpload(filename string, size int64, allowLowSpace bool) (*StorageFileUpload, error) {
	sanitizedFilename, err := sanitizeFilename(filename)
	if err != nil {
		return nil, err
	}

	filePath := path.Join(imagesFolder, sanitizedFilename)
	uploadPath := filePath + ".incomplete"

	if _, err := os.Stat(filePath); err == nil {
		return nil, fmt.Errorf("file already exists: %s", sanitizedFilename)
	}

	// An interrupted transfer may still hold a descriptor on this exact .incomplete
	// file. Resuming while it does would give the medium two appenders and let the
	// stale handler rename a file the new one is still writing. Dropping it here
	// also takes its reservation out of the capacity check, so the bytes already on
	// disk are not charged to the resume twice.
	releasePendingUploadsFor(imagesFolder, sanitizedFilename)

	var alreadyUploadedBytes int64 = 0
	if stat, err := os.Stat(uploadPath); err == nil {
		alreadyUploadedBytes = stat.Size()
	}
	if err := checkResumableUpload(sanitizedFilename, size, alreadyUploadedBytes); err != nil {
		return nil, err
	}

	// The share folder sits on /userdata: the eMMC one on an eMMC boot, the card's
	// own userdata when the system boots from the SD card.
	if err := checkUploadFits(imagesFolder, size-alreadyUploadedBytes, allowLowSpace); err != nil {
		return nil, err
	}

	file, err := os.OpenFile(uploadPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return nil, fmt.Errorf("failed to open file for upload: %v", err)
	}
	uploadId := registerPendingUpload(uploadIdPrefix, file, imagesFolder, size, alreadyUploadedBytes, allowLowSpace)
	return &StorageFileUpload{
		AlreadyUploadedBytes: alreadyUploadedBytes,
		DataChannel:          uploadId,
	}, nil
}

type pendingUpload struct {
	File                 *os.File
	Size                 int64
	AlreadyUploadedBytes int64
	// Dir is the medium the .incomplete file was opened on. The request body cap
	// and the free space check both follow it, so the eMMC share folder and the
	// SD card are limited independently.
	Dir string
	// AllowLowSpace records that the user accepted uploading into the reserve. The
	// body cap has to use the same relaxed capacity the admission check used, or
	// the transfer the device just agreed to would end in a 413.
	AllowLowSpace bool
	// LastActivity is refreshed as bytes arrive; the reaper drops the handles of
	// uploads that were accepted and then abandoned.
	LastActivity time.Time
}

var pendingUploads = make(map[string]*pendingUpload)
var pendingUploadsMutex sync.Mutex

// registerPendingUpload records an accepted upload. The caller has already
// opened the file, so a failure on that path leaves no entry behind.
func registerPendingUpload(prefix string, file *os.File, dir string, size, alreadyUploadedBytes int64, allowLowSpace bool) string {
	uploadId := prefix + uuid.New().String()
	pendingUploadsMutex.Lock()
	pendingUploads[uploadId] = &pendingUpload{
		File:                 file,
		Size:                 size,
		AlreadyUploadedBytes: alreadyUploadedBytes,
		Dir:                  dir,
		AllowLowSpace:        allowLowSpace,
		LastActivity:         time.Now(),
	}
	pendingUploadsMutex.Unlock()
	return uploadId
}

// pendingUploadInfo is an immutable view of a pending upload for callers that
// only ask about sizes and media. AlreadyUploadedBytes advances while bytes
// stream, so it must never be read off the live entry without the lock.
type pendingUploadInfo struct {
	Dir                  string
	Size                 int64
	AlreadyUploadedBytes int64
	AllowLowSpace        bool
}

// pendingUploadInfoByID returns the view of uploadId, or false when the id is
// unknown or the upload has already been released.
func pendingUploadInfoByID(uploadId string) (pendingUploadInfo, bool) {
	pendingUploadsMutex.Lock()
	defer pendingUploadsMutex.Unlock()
	upload, ok := pendingUploads[uploadId]
	if !ok {
		return pendingUploadInfo{}, false
	}
	return pendingUploadInfo{
		Dir:                  upload.Dir,
		Size:                 upload.Size,
		AlreadyUploadedBytes: upload.AlreadyUploadedBytes,
		AllowLowSpace:        upload.AllowLowSpace,
	}, true
}

// pendingUploadByID returns the entry for uploadId, or nil when the id is
// unknown or the upload has already been released.
func pendingUploadByID(uploadId string) *pendingUpload {
	pendingUploadsMutex.Lock()
	defer pendingUploadsMutex.Unlock()
	return pendingUploads[uploadId]
}

// touchPendingUpload records progress: the reaper is kept off a live transfer and
// the bytes already on disk stop counting as pending, so the room a concurrent
// upload is told it may use stays accurate instead of being reserved twice.
func touchPendingUpload(uploadId string, written int64) {
	pendingUploadsMutex.Lock()
	if upload, ok := pendingUploads[uploadId]; ok {
		upload.LastActivity = time.Now()
		upload.AlreadyUploadedBytes = written
	}
	pendingUploadsMutex.Unlock()
}

// releasePendingUpload drops the entry for uploadId and closes its file handle.
// The partial .incomplete file stays on disk so the next start request resumes
// it. Both upload handlers and the request body limiter use this: a request the
// limiter rejects never reaches the handler that would otherwise own cleanup.
func releasePendingUpload(uploadId string) {
	pendingUploadsMutex.Lock()
	upload, ok := pendingUploads[uploadId]
	if ok {
		delete(pendingUploads, uploadId)
	}
	pendingUploadsMutex.Unlock()
	if ok {
		_ = upload.File.Close()
	}
}

// releasePendingUploadsFor drops every pending upload that writes the .incomplete
// file of filename in dir. Deleting that file cancels the transfer behind it;
// leaving the entry alone would keep a descriptor on an unlinked file and let its
// handler act on a path that a later upload may already own.
func releasePendingUploadsFor(dir, filename string) {
	target := filename
	if !strings.HasSuffix(target, ".incomplete") {
		target += ".incomplete"
	}
	target = path.Join(dir, target)
	pendingUploadsMutex.Lock()
	targets := make([]string, 0, len(pendingUploads))
	for uploadId, upload := range pendingUploads {
		if upload.File.Name() == target {
			targets = append(targets, uploadId)
		}
	}
	pendingUploadsMutex.Unlock()
	for _, uploadId := range targets {
		releasePendingUpload(uploadId)
	}
}

// releasePendingUploadsInDir drops every pending upload writing to dir. Called
// when the medium goes away itself (unmount, reset, format): the handlers would
// otherwise keep writing to a device that no longer carries the filesystem the
// bytes were accepted against.
func releasePendingUploadsInDir(dir string) {
	pendingUploadsMutex.Lock()
	targets := make([]string, 0, len(pendingUploads))
	for uploadId, upload := range pendingUploads {
		if upload.Dir == dir {
			targets = append(targets, uploadId)
		}
	}
	pendingUploadsMutex.Unlock()
	for _, uploadId := range targets {
		releasePendingUpload(uploadId)
	}
}

// pendingUploadIdleTimeout is how long an accepted upload may go without
// receiving bytes. The start RPC opens the file before any body arrives, so an
// upload abandoned at that point would keep a descriptor until the next restart.
const pendingUploadIdleTimeout = 10 * time.Minute

func init() {
	go func() {
		for {
			time.Sleep(time.Minute)
			reapIdlePendingUploads()
		}
	}()
}

func reapIdlePendingUploads() {
	now := time.Now()
	stale := make([]*pendingUpload, 0)
	pendingUploadsMutex.Lock()
	for uploadId, upload := range pendingUploads {
		if now.Sub(upload.LastActivity) > pendingUploadIdleTimeout {
			stale = append(stale, upload)
			delete(pendingUploads, uploadId)
		}
	}
	pendingUploadsMutex.Unlock()
	for _, upload := range stale {
		logger.Warn().Str("file", upload.File.Name()).Msg("releasing idle pending upload")
		_ = upload.File.Close()
	}
}

type UploadProgress struct {
	Size                 int64
	AlreadyUploadedBytes int64
}

func handleUploadChannel(d *webrtc.DataChannel) {
	defer d.Close()
	uploadId := d.Label()
	pendingUpload := pendingUploadByID(uploadId)
	if pendingUpload == nil {
		logger.Warn().Str("uploadId", uploadId).Msg("upload channel opened for unknown upload")
		return
	}
	totalBytesWritten := pendingUpload.AlreadyUploadedBytes
	defer func() {
		if totalBytesWritten == pendingUpload.Size {
			newName := strings.TrimSuffix(pendingUpload.File.Name(), ".incomplete")
			err := os.Rename(pendingUpload.File.Name(), newName)
			if err != nil {
				logger.Warn().Err(err).Str("uploadId", uploadId).Msg("failed to rename uploaded file")
			} else {
				logger.Debug().Str("uploadId", uploadId).Str("newName", newName).Msg("successfully renamed uploaded file")
			}
		} else {
			logger.Warn().Str("uploadId", uploadId).Msg("uploaded ended before the complete file received")
		}
		releasePendingUpload(uploadId)
	}()
	uploadComplete := make(chan struct{})
	var uploadCompleteOnce sync.Once
	finish := func() {
		uploadCompleteOnce.Do(func() { close(uploadComplete) })
	}
	lastProgressTime := time.Now()
	d.OnMessage(func(msg webrtc.DataChannelMessage) {
		bytesWritten, err := pendingUpload.File.Write(msg.Data)
		if err != nil {
			logger.Warn().Err(err).Str("uploadId", uploadId).Msg("failed to write to file")
			finish()
			return
		}
		totalBytesWritten += int64(bytesWritten)
		touchPendingUpload(uploadId, totalBytesWritten)

		sendProgress := time.Since(lastProgressTime) >= 200*time.Millisecond
		if totalBytesWritten >= pendingUpload.Size {
			sendProgress = true
			finish()
		}

		if sendProgress {
			progress := UploadProgress{
				Size:                 pendingUpload.Size,
				AlreadyUploadedBytes: totalBytesWritten,
			}
			progressJSON, err := json.Marshal(progress)
			if err != nil {
				logger.Warn().Err(err).Str("uploadId", uploadId).Msg("failed to marshal upload progress")
			} else {
				err = d.SendText(string(progressJSON))
				if err != nil {
					logger.Warn().Err(err).Str("uploadId", uploadId).Msg("failed to send upload progress")
				}
			}
			lastProgressTime = time.Now()
		}
	})

	// A channel the client closes before the last byte, or one the session tears
	// down, never calls OnMessage again: without this the handler would keep the
	// file handle until the idle reaper notices, which is a minute of leak per
	// abandoned transfer.
	d.OnClose(finish)

	// Block until upload is complete
	<-uploadComplete
}

func handleUploadHttp(c *gin.Context) {
	uploadId := c.Query("uploadId")
	pendingUpload := pendingUploadByID(uploadId)
	if pendingUpload == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Upload not found"})
		return
	}

	totalBytesWritten := pendingUpload.AlreadyUploadedBytes
	defer func() {
		if totalBytesWritten == pendingUpload.Size {
			newName := strings.TrimSuffix(pendingUpload.File.Name(), ".incomplete")
			err := os.Rename(pendingUpload.File.Name(), newName)
			if err != nil {
				logger.Warn().Err(err).Str("uploadId", uploadId).Msg("failed to rename uploaded file")
			} else {
				logger.Debug().Str("uploadId", uploadId).Str("newName", newName).Msg("successfully renamed uploaded file")
			}
		} else {
			logger.Warn().Str("uploadId", uploadId).Msg("uploaded ended before the complete file received")
		}
		releasePendingUpload(uploadId)
	}()

	reader := c.Request.Body
	buffer := make([]byte, 32*1024)
	for {
		n, err := reader.Read(buffer)
		if err != nil && err != io.EOF {
			if uploadlimit.IsBodyTooLarge(err) {
				// A body sent without a Content-Length is only cut off here, after the
				// limiter has already let the request through.
				c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": uploadLimit.RejectedMessage(uploadId)})
				return
			}
			logger.Warn().Err(err).Str("uploadId", uploadId).Msg("failed to read from request body")
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to read upload data"})
			return
		}

		if n > 0 {
			bytesWritten, err := pendingUpload.File.Write(buffer[:n])
			if err != nil {
				logger.Warn().Err(err).Str("uploadId", uploadId).Msg("failed to write to file")
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to write upload data"})
				return
			}
			totalBytesWritten += int64(bytesWritten)
			touchPendingUpload(uploadId, totalBytesWritten)
		}

		if err == io.EOF {
			break
		}
	}

	c.JSON(http.StatusOK, gin.H{"message": "Upload completed"})
}

func handleDownloadHttp(c *gin.Context) {
	filename := c.Query("file")
	if filename == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "missing file parameter"})
		return
	}

	sanitizedFilename, err := sanitizeFilename(filename)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid filename"})
		return
	}

	fullPath := filepath.Join(imagesFolder, sanitizedFilename)

	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", sanitizedFilename))
	c.FileAttachment(fullPath, sanitizedFilename)
}

// SD Card
func rpcGetSDStorageSpace() (*StorageSpace, error) {
	space, err := storageSpaceOf(SDImagesFolder)
	if err != nil {
		return nil, fmt.Errorf("failed to get SD storage stats: %v", err)
	}
	return space, nil
}

func rpcResetSDStorage() error {
	// Reset unbinds the controller, so anything still streaming to the card loses
	// its device underneath it.
	releasePendingUploadsInDir(SDImagesFolder)
	err := os.WriteFile("/sys/bus/platform/drivers/dwmmc_rockchip/unbind", []byte("ffaa0000.mmc"), 0644)
	if err != nil {
		logger.Error().Err(err).Msg("failed to unbind mmc")
	}
	time.Sleep(100 * time.Millisecond)
	err = os.WriteFile("/sys/bus/platform/drivers/dwmmc_rockchip/bind", []byte("ffaa0000.mmc"), 0644)
	if err != nil {
		logger.Error().Err(err).Msg("failed to bind mmc")
	}
	time.Sleep(500 * time.Millisecond)

	err = updateMtpWithSDStatus()
	if err != nil {
		return err
	}

	return nil
}

func rpcMountSDStorage() error {
	err := os.WriteFile("/sys/bus/platform/drivers/dwmmc_rockchip/bind", []byte("ffaa0000.mmc"), 0644)
	if err != nil {
		logger.Error().Err(err).Msg("failed to bind mmc")
	}
	time.Sleep(500 * time.Millisecond)

	err = updateMtpWithSDStatus()
	if err != nil {
		return err
	}

	return nil
}

func rpcUnmountSDStorage() error {
	releasePendingUploadsInDir(SDImagesFolder)
	err := os.WriteFile("/sys/bus/platform/drivers/dwmmc_rockchip/unbind", []byte("ffaa0000.mmc"), 0644)
	if err != nil {
		logger.Error().Err(err).Msg("failed to unbind mmc")
	}
	time.Sleep(500 * time.Millisecond)

	err = updateMtpWithSDStatus()
	if err != nil {
		return err
	}

	return nil
}

func rpcFormatSDStorage(confirm bool, fsType string) error {
	validFsTypes := map[string]bool{"exfat": true, "fat32": true}
	if !validFsTypes[fsType] {
		fsType = "fat32"
	}
	if !confirm {
		return fmt.Errorf("format not confirmed")
	}
	// Formatting replaces the filesystem: an upload still holding bytes for the old
	// one would either fail mid-way or write into a partition being rewritten.
	releasePendingUploadsInDir(SDImagesFolder)
	if _, err := os.Stat("/dev/mmcblk1"); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("sd device not found: /dev/mmcblk1")
		}
		return fmt.Errorf("failed to stat sd device: %w", err)
	}

	if err := updateMtp(false); err != nil {
		logger.Error().Err(err).Msg("failed to update mtp before formatting sd")
	}

	if out, err := exec.Command("mount").Output(); err == nil {
		if strings.Contains(string(out), " on /mnt/sdcard") {
			if umOut, umErr := exec.Command("umount", "/mnt/sdcard").CombinedOutput(); umErr != nil {
				return fmt.Errorf("failed to unmount sdcard: %w: %s", umErr, strings.TrimSpace(string(umOut)))
			}
		}
	}

	if err := os.MkdirAll(SDImagesFolder, 0755); err != nil {
		return fmt.Errorf("failed to ensure mount point: %w", err)
	}

	if _, err := os.Stat("/dev/mmcblk1p1"); os.IsNotExist(err) {
		var lastErr error
		if _, err := exec.LookPath("sfdisk"); err == nil {
			sfdiskInput := "label: dos\nunit: sectors\n\n2048,,c,*\n"
			cmd := exec.Command("sfdisk", "/dev/mmcblk1")
			cmd.Stdin = bytes.NewBufferString(sfdiskInput)
			partOut, partErr := cmd.CombinedOutput()
			if partErr != nil {
				lastErr = fmt.Errorf("sfdisk failed: %w: %s", partErr, strings.TrimSpace(string(partOut)))
			} else {
				lastErr = nil
			}
		} else if _, err := exec.LookPath("fdisk"); err == nil {
			fdiskScript := "o\nn\np\n1\n2048\n\nt\n1\nc\na\n1\nw\n"
			cmd := exec.Command("fdisk", "/dev/mmcblk1")
			cmd.Stdin = bytes.NewBufferString(fdiskScript)
			partOut, partErr := cmd.CombinedOutput()
			if partErr != nil {
				lastErr = fmt.Errorf("fdisk failed: %w: %s", partErr, strings.TrimSpace(string(partOut)))
			} else {
				lastErr = nil
			}
		} else if _, err := exec.LookPath("parted"); err == nil {
			partedOut, partedErr := exec.Command("parted", "-s", "/dev/mmcblk1", "mklabel", "msdos", "mkpart", "primary", "fat32", "1MiB", "100%").CombinedOutput()
			if partedErr != nil {
				lastErr = fmt.Errorf("parted failed: %w: %s", partedErr, strings.TrimSpace(string(partedOut)))
			} else {
				lastErr = nil
			}
		} else {
			return fmt.Errorf("no partitioning tool found (need sfdisk, fdisk, or parted)")
		}

		if lastErr != nil {
			return fmt.Errorf("failed to create sd partition: %w", lastErr)
		}

		if _, err := exec.LookPath("partprobe"); err == nil {
			if _, err := exec.Command("partprobe", "/dev/mmcblk1").CombinedOutput(); err != nil {
				time.Sleep(800 * time.Millisecond)
			} else {
				time.Sleep(300 * time.Millisecond)
			}
		} else {
			time.Sleep(800 * time.Millisecond)
		}
	}

	if _, err := os.Stat("/dev/mmcblk1p1"); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("sd partition not found after partitioning: /dev/mmcblk1p1")
		}
		return fmt.Errorf("failed to stat sd partition: %w", err)
	}

	var mkfsCmd *exec.Cmd
	if fsType == "exfat" {
		mkfsCmd = exec.Command("mkfs.exfat", "-n", "PICOKVM", "/dev/mmcblk1p1")
	} else {
		mkfsCmd = exec.Command("mkfs.vfat", "-F", "32", "-n", "PICOKVM", "/dev/mmcblk1p1")
	}
	mkfsOut, mkfsErr := mkfsCmd.CombinedOutput()
	if mkfsErr != nil {
		return fmt.Errorf("failed to format sdcard: %w: %s", mkfsErr, strings.TrimSpace(string(mkfsOut)))
	}

	mountOut, mountErr := exec.Command("mount", "/dev/mmcblk1p1", SDImagesFolder).CombinedOutput()
	if mountErr != nil {
		return fmt.Errorf("failed to mount sdcard after format: %w: %s", mountErr, strings.TrimSpace(string(mountOut)))
	}

	SyncConfigSD(false)

	if err := updateMtp(true); err != nil {
		return fmt.Errorf("failed to update mtp after formatting sd: %w", err)
	}

	return nil
}

func rpcListSDStorageFiles() (*StorageFiles, error) {
	files, err := os.ReadDir(SDImagesFolder)
	if err != nil {
		time.Sleep(500 * time.Millisecond)
		files, err = os.ReadDir(SDImagesFolder)
		if err != nil {
			return nil, fmt.Errorf("failed to read directory: %v", err)
		}
	}

	storageFiles := make([]StorageFile, 0)
	for _, file := range files {
		if file.IsDir() {
			continue
		}

		info, err := file.Info()
		if err != nil {
			return nil, fmt.Errorf("[rpcListSDStorageFiles]failed to get file info: %v", err)
		}

		storageFiles = append(storageFiles, StorageFile{
			Filename:  file.Name(),
			Size:      info.Size(),
			CreatedAt: info.ModTime(),
		})
	}

	return &StorageFiles{Files: storageFiles}, nil
}

func rpcDeleteSDStorageFile(filename string) error {
	sanitizedFilename, err := sanitizeFilename(filename)
	if err != nil {
		return err
	}

	fullPath := filepath.Join(SDImagesFolder, sanitizedFilename)

	if _, err := os.Stat(fullPath); os.IsNotExist(err) {
		return fmt.Errorf("file does not exist: %s", filename)
	}

	err = os.Remove(fullPath)
	if err != nil {
		return fmt.Errorf("failed to delete file: %v", err)
	}
	releasePendingUploadsFor(SDImagesFolder, sanitizedFilename)

	// Clear auto-mount config if the deleted file was set for auto-mount
	if config.AutoMountImage != nil && config.AutoMountImage.Filename == sanitizedFilename && config.AutoMountImage.Source == "sd" {
		config.AutoMountImage = nil
		if err := SaveConfig(); err != nil {
			usbLogger.Warn().Err(err).Msg("failed to clear auto-mount config after file deletion")
		}
	}

	return nil
}

type SDMountStatus string

const (
	SDMountOK   SDMountStatus = "ok"
	SDMountNone SDMountStatus = "none"
	SDMountFail SDMountStatus = "fail"
)

type SDMountStatusResponse struct {
	Status SDMountStatus `json:"status"`
	Reason string        `json:"reason,omitempty"`
}

func rpcGetSDMountStatus() (*SDMountStatusResponse, error) {
	// If system is booting from SD card, SD storage is not available as separate mount
	if hwBox.IsBootFromSD() {
		return &SDMountStatusResponse{Status: SDMountFail, Reason: "boot_device"}, nil
	}

	if _, err := os.Stat("/dev/mmcblk1"); os.IsNotExist(err) {
		return &SDMountStatusResponse{Status: SDMountNone}, nil
	}

	if _, err := os.Stat("/dev/mmcblk1p1"); os.IsNotExist(err) {
		return &SDMountStatusResponse{Status: SDMountFail, Reason: "no_partition"}, nil
	}

	output, err := exec.Command("mount").Output()
	if err != nil {
		return &SDMountStatusResponse{Status: SDMountFail, Reason: "check_mount_failed"}, fmt.Errorf("failed to check mount status: %v", err)
	}

	mountOutput := string(output)
	if strings.Contains(mountOutput, "/dev/mmcblk1p1 on /mnt/sdcard") {
		return &SDMountStatusResponse{Status: SDMountOK}, nil
	}

	err = exec.Command("mount", "/dev/mmcblk1p1", "/mnt/sdcard").Run()
	if err != nil {
		return &SDMountStatusResponse{Status: SDMountFail, Reason: "mount_failed"}, fmt.Errorf("failed to mount SD card: %v", err)
	}

	output, err = exec.Command("mount").Output()
	if err != nil {
		return &SDMountStatusResponse{Status: SDMountFail, Reason: "check_mount_after_failed"}, fmt.Errorf("failed to check mount status after mounting: %v", err)
	}

	if strings.Contains(string(output), "/dev/mmcblk1p1 on /mnt/sdcard") {
		return &SDMountStatusResponse{Status: SDMountOK}, nil
	}

	return &SDMountStatusResponse{Status: SDMountFail, Reason: "mount_unknown"}, nil
}

type SDStorageFileUpload struct {
	AlreadyUploadedBytes int64  `json:"alreadyUploadedBytes"`
	DataChannel          string `json:"dataChannel"`
}

const SDUploadIdPrefix = "upload_"

func rpcStartSDStorageFileUpload(filename string, size int64, allowLowSpace bool) (*SDStorageFileUpload, error) {
	sanitizedFilename, err := sanitizeFilename(filename)
	if err != nil {
		return nil, err
	}

	filePath := path.Join(SDImagesFolder, sanitizedFilename)
	uploadPath := filePath + ".incomplete"

	if _, err := os.Stat(filePath); err == nil {
		return nil, fmt.Errorf("file already exists: %s", sanitizedFilename)
	}

	// Same as the share folder: a stale handler on this .incomplete file has to go
	// before the resume opens its own descriptor on it.
	releasePendingUploadsFor(SDImagesFolder, sanitizedFilename)

	var alreadyUploadedBytes int64 = 0
	if stat, err := os.Stat(uploadPath); err == nil {
		alreadyUploadedBytes = stat.Size()
	}
	if err := checkResumableUpload(sanitizedFilename, size, alreadyUploadedBytes); err != nil {
		return nil, err
	}

	// The card has to be mounted before its free space means anything: an unmounted
	// /mnt/sdcard resolves to the eMMC rootfs, and the upload would fill that.
	// Every way the check can fail is folded into one message so the UI never has to
	// tell a raw Go error from a reason token.
	status, statusErr := rpcGetSDMountStatus()
	if statusErr != nil {
		logger.Warn().Err(statusErr).Msg("failed to check sd card for upload")
	}
	if status == nil || statusErr != nil || status.Status != SDMountOK {
		reason := "mount_failed"
		if status != nil && status.Reason != "" {
			reason = status.Reason
		}
		return nil, fmt.Errorf("sd card is not available: %s", reason)
	}
	if err := checkUploadFits(SDImagesFolder, size-alreadyUploadedBytes, allowLowSpace); err != nil {
		return nil, err
	}

	file, err := os.OpenFile(uploadPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return nil, fmt.Errorf("failed to open file for upload: %v", err)
	}
	uploadId := registerPendingUpload(SDUploadIdPrefix, file, SDImagesFolder, size, alreadyUploadedBytes, allowLowSpace)
	return &SDStorageFileUpload{
		AlreadyUploadedBytes: alreadyUploadedBytes,
		DataChannel:          uploadId,
	}, nil
}

func handleSDDownloadHttp(c *gin.Context) {
	filename := c.Query("file")
	if filename == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "missing file parameter"})
		return
	}

	sanitizedFilename, err := sanitizeFilename(filename)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid filename"})
		return
	}

	fullPath := filepath.Join(SDImagesFolder, sanitizedFilename)

	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", sanitizedFilename))
	c.FileAttachment(fullPath, sanitizedFilename)
}

const umtprdConfPath = "/etc/umtprd/umtprd.conf"

var umtprdWriteLock sync.Mutex

func writeUmtprdConfFile(withSD bool) error {
	umtprdWriteLock.Lock()
	defer umtprdWriteLock.Unlock()

	if err := os.MkdirAll(filepath.Dir(umtprdConfPath), 0755); err != nil {
		return fmt.Errorf("failed to create umtprd.conf dir: %w", err)
	}

	conf := `loop_on_disconnect 1

storage "/userdata/picokvm/share" "share folder" "rw"
`
	if withSD {
		conf += `storage "/mnt/sdcard" "sdcard folder" "rw"
`
	}

	conf += fmt.Sprintf(`
manufacturer "%s"
product "%s"
serial "%s"

usb_vendor_id   %s
usb_product_id  %s

usb_functionfs_mode 0x1

usb_dev_path   "/dev/ffs-mtp/ep0"
usb_epin_path  "/dev/ffs-mtp/ep1"
usb_epout_path "/dev/ffs-mtp/ep2"
usb_epint_path "/dev/ffs-mtp/ep3"
usb_max_packet_size 0x200
`,
		config.UsbConfig.Manufacturer,
		config.UsbConfig.Product,
		config.UsbConfig.SerialNumber,
		config.UsbConfig.VendorId,
		config.UsbConfig.ProductId,
	)

	return os.WriteFile(umtprdConfPath, []byte(conf), 0644)
}

func updateMtp(withSD bool) error {
	if err := writeUmtprdConfFile(withSD); err != nil {
		logger.Error().Err(err).Msg("failed to write umtprd conf file")
	}
	if config.UsbDevices.Mtp {
		// Stop umtprd before unbinding: while it holds /dev/ffs-mtp/ep0 open the
		// ffs function keeps its own reference, and tearing the binding out from
		// under it leaves the restart below racing a half-closed function.
		if out, err := exec.Command("pgrep", "-x", "umtprd").Output(); err == nil && len(out) > 0 {
			cmd := exec.Command("killall", "umtprd")
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("failed to killall umtprd: %w", err)
			}
		}

		if err := gadget.UnbindUDC(); err != nil {
			logger.Error().Err(err).Msg("failed to unbind gadget from UDC")
		}

		cmd := exec.Command("umtprd")
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("failed to exec binary: %w", err)
		}

		var lastErr error
		for attempt := 0; attempt < 6; attempt++ {
			if err := rpcSetUsbDevices(*config.UsbDevices); err == nil {
				lastErr = nil
				break
			} else {
				lastErr = err
				logger.Warn().
					Int("attempt", attempt+1).
					Err(err).
					Msg("failed to re-apply usb devices after mtp update, retrying")
				time.Sleep(time.Duration(300*(attempt+1)) * time.Millisecond)
			}
		}
		if lastErr != nil {
			return fmt.Errorf("failed to set usb devices after mtp update: %w", lastErr)
		}
	}

	return nil
}

func updateMtpWithSDStatus() error {
	resp, _ := rpcGetSDMountStatus()
	return updateMtp(resp.Status == SDMountOK)
}

// nbd backend

// remoteImageBackend serves whatever virtual media is mounted right now to the
// block device, so the kernel sees the remote image as a disk.
type remoteImageBackend struct{}

func (r remoteImageBackend) ReadAt(p []byte, off int64) (n int, err error) {
	virtualMediaStateMutex.RLock()
	logger.Debug().Interface("currentVirtualMediaState", currentVirtualMediaState).Msg("currentVirtualMediaState")
	logger.Debug().Int64("read size", int64(len(p))).Int64("off", off).Msg("read size and off")
	if currentVirtualMediaState == nil {
		return 0, errors.New("image not mounted")
	}
	source := currentVirtualMediaState.Source
	mountedImageSize := currentVirtualMediaState.Size
	virtualMediaStateMutex.RUnlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	readLen := int64(len(p))
	if off+readLen > mountedImageSize {
		readLen = mountedImageSize - off
	}
	var data []byte
	switch source {
	case WebRTC:
		data, err = webRTCDiskReader.Read(ctx, off, readLen)
		if err != nil {
			return 0, err
		}
		n = copy(p, data)
		return n, nil
	case HTTP:
		return httpRangeReader.ReadAt(p, off)
	default:
		return 0, errors.New("unknown image source")
	}
}

func (r remoteImageBackend) WriteAt(p []byte, off int64) (n int, err error) {
	return 0, errors.New("not supported")
}

func (r remoteImageBackend) Size() (int64, error) {
	virtualMediaStateMutex.Lock()
	defer virtualMediaStateMutex.Unlock()
	if currentVirtualMediaState == nil {
		return 0, errors.New("no virtual media state")
	}
	return currentVirtualMediaState.Size, nil
}

func (r remoteImageBackend) Sync() error {
	return nil
}

// ---------------------------------------------------------------------------
// WebRTC disk reads
// ---------------------------------------------------------------------------

// DiskReadRequest is the payload sent to the browser to read a byte range of the
// mounted WebRTC image.
type DiskReadRequest struct {
	Start uint64 `json:"start"`
	End   uint64 `json:"end"`
}

// diskReadChan carries the browser's reply for the read currently in flight.
var diskReadChan = make(chan []byte, 1)

// WebRTCDiskReader reads the mounted WebRTC image through the browser: the peer
// connection owns the image bytes, so every read is a request/reply on the disk
// data channel.
type WebRTCDiskReader struct{}

var webRTCDiskReader WebRTCDiskReader

func (w *WebRTCDiskReader) Read(ctx context.Context, offset int64, size int64) ([]byte, error) {
	virtualMediaStateMutex.RLock()
	if currentVirtualMediaState == nil {
		virtualMediaStateMutex.RUnlock()
		return nil, errors.New("image not mounted")
	}
	if currentVirtualMediaState.Source != WebRTC {
		virtualMediaStateMutex.RUnlock()
		return nil, errors.New("image not mounted from webrtc")
	}
	mountedImageSize := currentVirtualMediaState.Size
	virtualMediaStateMutex.RUnlock()
	end := offset + size
	if end > mountedImageSize {
		end = mountedImageSize
	}
	req := DiskReadRequest{
		Start: uint64(offset),
		End:   uint64(end),
	}
	jsonBytes, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	session := currentSession.Load()
	if session == nil || session.DiskChannel == nil {
		return nil, errors.New("not active session")
	}

	logger.Debug().Str("request", string(jsonBytes)).Msg("reading from webrtc")
	err = session.DiskChannel.SendText(string(jsonBytes))
	if err != nil {
		return nil, err
	}
	var buf []byte
	for {
		select {
		case data := <-diskReadChan:
			buf = data[16:]
		case <-ctx.Done():
			return nil, context.Canceled
		}
		if len(buf) >= int(end-offset) {
			break
		}
	}
	return buf, nil
}
