package storage

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

// DiskWAL provides a durable append-only JSONL buffer (data/wal_buffer.jsonl)
// that queues telemetry, command audit, and anomaly writes during DB outages
// and replays them automatically upon PostgreSQL reconnection.
type DiskWAL struct {
	mu       sync.Mutex
	filePath string
	count    atomic.Int64
	maxLines int
}

// NewDiskWAL opens or initializes the local WAL buffer file.
func NewDiskWAL(filePath string) (*DiskWAL, error) {
	if strings.TrimSpace(filePath) == "" {
		filePath = filepath.Join("data", "wal_buffer.jsonl")
	}
	dir := filepath.Dir(filePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	w := &DiskWAL{
		filePath: filePath,
		maxLines: 100000,
	}
	w.count.Store(int64(w.countExistingLines()))
	return w, nil
}

// Path returns the configured WAL file location.
func (w *DiskWAL) Path() string {
	return w.filePath
}

// Count returns the current number of buffered WAL entries awaiting DB backfill.
func (w *DiskWAL) Count() int {
	if w == nil {
		return 0
	}
	return int(w.count.Load())
}

// Append writes a WALRecord atomically to disk.
func (w *DiskWAL) Append(rec WALRecord) error {
	if w == nil {
		return nil
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	w.mu.Lock()
	defer w.mu.Unlock()

	if int(w.count.Load()) >= w.maxLines {
		// Evict oldest 10% if disk protection cap is hit during multi-day outage
		w.compactOldestLocked(w.maxLines / 10)
	}

	f, err := os.OpenFile(w.filePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, wErr := f.Write(line)
	sErr := f.Sync()
	cErr := f.Close()
	if wErr != nil {
		return wErr
	}
	if sErr != nil {
		return sErr
	}
	if cErr != nil {
		return cErr
	}
	w.count.Add(1)
	return nil
}

// Replay drains buffered WAL records through handler; any record for which handler returns an error
// is preserved on disk for the next reconnect retry cycle.
func (w *DiskWAL) Replay(handler func(rec WALRecord) error) (replayed int, remaining int, err error) {
	if w == nil || w.Count() == 0 {
		return 0, 0, nil
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	f, err := os.Open(w.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			w.count.Store(0)
			return 0, 0, nil
		}
		return 0, int(w.count.Load()), err
	}

	var records []WALRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var rec WALRecord
		if uErr := json.Unmarshal([]byte(raw), &rec); uErr == nil {
			records = append(records, rec)
		}
	}
	_ = f.Close()

	if len(records) == 0 {
		_ = os.Truncate(w.filePath, 0)
		w.count.Store(0)
		return 0, 0, nil
	}

	var failed []WALRecord
	stopReplay := false
	for _, rec := range records {
		if stopReplay {
			failed = append(failed, rec)
			continue
		}
		if hErr := handler(rec); hErr != nil {
			failed = append(failed, rec)
			stopReplay = true
			err = hErr
		} else {
			replayed++
		}
	}

	if errRewrite := w.rewriteLocked(failed); errRewrite != nil && err == nil {
		err = errRewrite
	}
	return replayed, len(failed), err
}

func (w *DiskWAL) rewriteLocked(records []WALRecord) error {
	if len(records) == 0 {
		if tErr := os.Truncate(w.filePath, 0); tErr != nil && !os.IsNotExist(tErr) {
			return tErr
		}
		w.count.Store(0)
		return nil
	}
	tmpPath := w.filePath + ".tmp"
	tf, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(tf)
	for _, r := range records {
		if b, mErr := json.Marshal(r); mErr == nil {
			_, _ = bw.Write(b)
			_ = bw.WriteByte('\n')
		}
	}
	_ = bw.Flush()
	_ = tf.Sync()
	_ = tf.Close()
	if rErr := os.Rename(tmpPath, w.filePath); rErr != nil {
		return rErr
	}
	w.count.Store(int64(len(records)))
	return nil
}

func (w *DiskWAL) compactOldestLocked(dropCount int) {
	f, err := os.Open(w.filePath)
	if err != nil {
		return
	}
	var kept []WALRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	idx := 0
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		idx++
		if idx <= dropCount {
			continue
		}
		var rec WALRecord
		if json.Unmarshal([]byte(raw), &rec) == nil {
			kept = append(kept, rec)
		}
	}
	_ = f.Close()
	_ = w.rewriteLocked(kept)
}

func (w *DiskWAL) countExistingLines() int {
	f, err := os.Open(w.filePath)
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	cnt := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) != "" {
			cnt++
		}
	}
	return cnt
}
