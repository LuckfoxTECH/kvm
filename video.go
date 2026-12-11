package kvm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// max frame size for 1080p video, specified in mpp venc setting
const maxFrameSize = 1920 * 1080 / 2

func writeCtrlAction(action string) error {
	actionMessage := map[string]string{
		"action": action,
	}
	jsonMessage, err := json.Marshal(actionMessage)
	if err != nil {
		return err
	}
	err = WriteCtrlMessage(jsonMessage)
	return err
}

type VideoInputState struct {
	Ready          bool    `json:"ready"`
	Error          string  `json:"error,omitempty"` // no_signal, no_lock, out_of_range
	Width          int     `json:"width"`
	Height         int     `json:"height"`
	FramePerSecond float64 `json:"frame_per_second"`
}

var lastVideoState VideoInputState

func triggerVideoStateUpdate() {
	go func() {
		writeJSONRPCEvent("videoInputState", lastVideoState, currentSession.Load())
	}()
}

func HandleVideoStateMessage(event CtrlResponse) {
	videoState := VideoInputState{}
	err := json.Unmarshal(event.Data, &videoState)
	if err != nil {
		logger.Warn().Err(err).Msg("Error parsing video state json")
		return
	}
	lastVideoState = videoState
	triggerVideoStateUpdate()
	requestDisplayUpdate(true)
}

func rpcGetVideoState() (VideoInputState, error) {
	return lastVideoState, nil
}

func setForceHpd() error {
	err := rpcSetForceHpd(config.ForceHpd)
	return err
}

func setNpuAppStatus() error {
	err := rpcSetNpuAppStatus(config.NpuAppEnabled)
	return err
}

// stream_broadcaster

type VideoFrame struct {
	data []byte
	refs atomic.Int32
	pool *sync.Pool
}

func (f *VideoFrame) Data() []byte {
	return f.data
}

func (f *VideoFrame) Release() {
	if f.refs.Add(-1) == 0 {
		f.data = f.data[:cap(f.data)]
		f.pool.Put(f.data)
	}
}

var framePool = sync.Pool{
	New: func() interface{} {
		return make([]byte, maxFrameSize)
	},
}

type VideoBroadcaster struct {
	subscribers       map[string]chan *VideoFrame
	subscriberList    []chan *VideoFrame // cached flat slice, rebuilt on Subscribe/Unsubscribe
	count             atomic.Int32       // len(subscribers) as atomic for fast Broadcast check
	lock              sync.RWMutex
	onFirstSubscribe  func()
	onLastUnsubscribe func()
}

var videoBroadcaster = &VideoBroadcaster{
	subscribers: make(map[string]chan *VideoFrame),
}

func (b *VideoBroadcaster) rebuildList() {
	list := make([]chan *VideoFrame, 0, len(b.subscribers))
	for _, ch := range b.subscribers {
		list = append(list, ch)
	}
	b.subscriberList = list
}

func (b *VideoBroadcaster) Subscribe() (string, chan *VideoFrame) {
	b.lock.Lock()
	defer b.lock.Unlock()
	id := uuid.New().String()
	ch := make(chan *VideoFrame, 200)
	wasEmpty := len(b.subscribers) == 0
	b.subscribers[id] = ch
	b.rebuildList()
	b.count.Store(int32(len(b.subscribers)))
	if wasEmpty && b.onFirstSubscribe != nil {
		b.onFirstSubscribe()
	}
	return id, ch
}

func (b *VideoBroadcaster) Unsubscribe(id string) {
	b.lock.Lock()
	defer b.lock.Unlock()
	if ch, ok := b.subscribers[id]; ok {
		close(ch)
		delete(b.subscribers, id)
		b.rebuildList()
		b.count.Store(int32(len(b.subscribers)))
		if len(b.subscribers) == 0 && b.onLastUnsubscribe != nil {
			b.onLastUnsubscribe()
		}
	}
}

// SubscriberCount returns the number of active video stream subscribers.
func (b *VideoBroadcaster) SubscriberCount() int {
	return int(b.count.Load())
}

func (b *VideoBroadcaster) Broadcast(data []byte) {
	// atomic check avoids acquiring RLock on every video frame when no HTTP clients are connected
	if b.count.Load() == 0 {
		return
	}

	b.lock.RLock()
	subscribers := b.subscriberList
	subscriberCount := len(subscribers)
	if subscriberCount == 0 {
		b.lock.RUnlock()
		return
	}

	buf := framePool.Get().([]byte)
	if cap(buf) < len(data) {
		buf = make([]byte, len(data))
	}
	n := copy(buf, data)

	frame := &VideoFrame{
		data: buf[:n],
		pool: &framePool,
	}
	frame.refs.Store(int32(subscriberCount + 1))

	for _, ch := range subscribers {
		select {
		case ch <- frame:
		default:
			frame.Release()
		}
	}
	b.lock.RUnlock()
	frame.Release()
}

// snapshot

// Screenshot storage.
//
// The native JPEG encoder always writes the same spool file and emits a single
// ready signal, and its target path cannot be parameterized. The Go side
// therefore treats that file as a spool: every capture is copied to its own
// timestamped file, so concurrent captures cannot delete each other's file and
// the history is kept for later inspection.

const (
	// snapshotDir holds every screenshot.
	snapshotDir = "/userdata/picokvm/screenshot"

	// snapshotSpoolPath is the fixed path owned by the native encoder.
	snapshotSpoolPath = snapshotDir + "/kvm_screenshot.jpg"

	// snapshotKeep is how many timestamped screenshots are kept on disk.
	snapshotKeep = 20
)

// snapshotMu serializes captures. The native encoder has one spool file and one
// ready channel, so two concurrent captures would delete each other's file and
// steal each other's signal: one of them then falls back to polling and waits
// seconds for nothing.
var snapshotMu sync.Mutex

// newSnapshotPath returns a unique path inside snapshotDir.
func newSnapshotPath() (string, error) {
	if err := os.MkdirAll(snapshotDir, 0o755); err != nil {
		return "", fmt.Errorf("failed to create snapshot directory: %w", err)
	}
	// nanoseconds keep two captures inside the same second apart
	name := fmt.Sprintf("kvm_screenshot_%s.jpg", time.Now().Format("20060102_150405.000000000"))
	return filepath.Join(snapshotDir, name), nil
}

// persistSnapshot stores one capture under its own file name and returns the
// path, so a caller can report it back instead of only handing out bytes.
func persistSnapshot(data []byte) (string, error) {
	path, err := newSnapshotPath()
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", fmt.Errorf("failed to write %s: %w", path, err)
	}
	pruneSnapshots()
	return path, nil
}

// pruneSnapshots keeps only the newest snapshotKeep timestamped screenshots.
func pruneSnapshots() {
	entries, err := os.ReadDir(snapshotDir)
	if err != nil {
		return
	}

	type snapshotFile struct {
		path    string
		modTime time.Time
	}
	files := make([]snapshotFile, 0, len(entries))
	for _, entry := range entries {
		// the spool file is "kvm_screenshot.jpg", it does not match the prefix
		if entry.IsDir() ||
			!strings.HasPrefix(entry.Name(), "kvm_screenshot_") ||
			!strings.HasSuffix(entry.Name(), ".jpg") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		files = append(files, snapshotFile{
			path:    filepath.Join(snapshotDir, entry.Name()),
			modTime: info.ModTime(),
		})
	}

	if len(files) <= snapshotKeep {
		return
	}

	sort.Slice(files, func(i, j int) bool { return files[i].modTime.After(files[j].modTime) })
	for _, old := range files[snapshotKeep:] {
		if err := os.Remove(old.path); err != nil {
			logger.Warn().Err(err).Str("path", old.path).Msg("failed to prune old screenshot")
		}
	}
}
