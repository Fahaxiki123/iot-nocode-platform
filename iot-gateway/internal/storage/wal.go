package storage

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type quarantineEntry struct {
	QuarantinedAt time.Time `json:"quarantinedAt"`
	Reason        string    `json:"reason"`
	RawLine       string    `json:"rawLine,omitempty"`
	Record        any       `json:"record,omitempty"`
}

// DiskWAL provides a durable append-only JSONL buffer (data/wal_buffer.jsonl)
// with corrupt/poisoned record quarantine (wal_quarantine.jsonl), checkpointed replay,
// checked write/flush/sync/close before rename, and observable watermark/error counters (#12).
type DiskWAL struct {
	mu               sync.Mutex
	filePath         string
	quarantinePath   string
	count            atomic.Int64
	highWatermark    atomic.Int64
	totalAppended    atomic.Int64
	totalReplayed    atomic.Int64
	writeErrors      atomic.Int64
	droppedEvicted   atomic.Int64
	quarantinedCount atomic.Int64
	lastError        string
	maxLines         int
}

// NewDiskWAL opens or initializes the local WAL buffer and quarantine files.
func NewDiskWAL(filePath string) (*DiskWAL, error) {
	if strings.TrimSpace(filePath) == "" {
		filePath = filepath.Join("data", "wal_buffer.jsonl")
	}
	dir := filepath.Dir(filePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	qPath := filepath.Join(dir, "wal_quarantine.jsonl")
	w := &DiskWAL{
		filePath:       filePath,
		quarantinePath: qPath,
		maxLines:       100000,
	}
	initial := int64(countJSONLLines(filePath))
	w.count.Store(initial)
	w.highWatermark.Store(initial)
	w.quarantinedCount.Store(int64(countJSONLLines(qPath)))
	return w, nil
}

// Path returns the configured WAL file location.
func (w *DiskWAL) Path() string {
	return w.filePath
}

// QuarantinePath returns the quarantine JSONL path for corrupt/poisoned records.
func (w *DiskWAL) QuarantinePath() string {
	return w.quarantinePath
}

// Count returns the current number of buffered WAL entries awaiting DB backfill.
func (w *DiskWAL) Count() int {
	if w == nil {
		return 0
	}
	return int(w.count.Load())
}

// Stats returns full observable WAL metrics for /api/v1/health and reconciliation tests.
func (w *DiskWAL) Stats() WALStats {
	if w == nil {
		return WALStats{}
	}
	minTS := w.MinQueuedTimestamp()
	w.mu.Lock()
	lastErr := w.lastError
	w.mu.Unlock()
	return WALStats{
		FilePath:         w.filePath,
		QuarantinePath:   w.quarantinePath,
		PendingCount:     int(w.count.Load()),
		HighWatermark:    w.highWatermark.Load(),
		TotalAppended:    w.totalAppended.Load(),
		TotalReplayed:    w.totalReplayed.Load(),
		WriteErrors:      w.writeErrors.Load(),
		DroppedEvicted:   w.droppedEvicted.Load(),
		QuarantinedCount: w.quarantinedCount.Load(),
		MinUnreplayedAt:  minTS,
		LastError:        lastErr,
	}
}

// Append writes a WALRecord durably to disk, recording any I/O failure in WriteErrors/LastError.
func (w *DiskWAL) Append(rec WALRecord) error {
	if w == nil {
		return nil
	}
	if rec.QueuedAt.IsZero() {
		rec.QueuedAt = time.Now().UTC()
	}
	line, err := json.Marshal(rec)
	if err != nil {
		w.recordWriteErr(err)
		return err
	}
	line = append(line, '\n')

	w.mu.Lock()
	defer w.mu.Unlock()

	if int(w.count.Load()) >= w.maxLines {
		w.evictOldestToQuarantineLocked(w.maxLines / 10)
	}

	f, err := os.OpenFile(w.filePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		w.writeErrors.Add(1)
		w.lastError = err.Error()
		return err
	}
	_, wErr := f.Write(line)
	sErr := f.Sync()
	cErr := f.Close()
	if wErr != nil {
		w.writeErrors.Add(1)
		w.lastError = wErr.Error()
		return wErr
	}
	if sErr != nil {
		w.writeErrors.Add(1)
		w.lastError = sErr.Error()
		return sErr
	}
	if cErr != nil {
		w.writeErrors.Add(1)
		w.lastError = cErr.Error()
		return cErr
	}

	newCnt := w.count.Add(1)
	w.totalAppended.Add(1)
	for {
		hwm := w.highWatermark.Load()
		if newCnt <= hwm || w.highWatermark.CompareAndSwap(hwm, newCnt) {
			break
		}
	}
	return nil
}

// Replay drains buffered WAL records through handler:
//   - Corrupt JSONL lines are quarantined to wal_quarantine.jsonl (never silently discarded!).
//   - If handler returns (permanentReject=true, err), that poisoned record is quarantined and replay continues.
//   - If handler returns (permanentReject=false, err) (transient DB outage), replay stops and preserves remaining records.
//   - Checkpoints progress every 100 records with full Write/Flush/Sync/Close verification before os.Rename!
func (w *DiskWAL) Replay(handler func(rec WALRecord) (permanentReject bool, err error)) (replayed int, remaining int, err error) {
	if w == nil {
		return 0, 0, nil
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	f, openErr := os.Open(w.filePath)
	if openErr != nil {
		if os.IsNotExist(openErr) {
			w.count.Store(0)
			return 0, 0, nil
		}
		w.writeErrors.Add(1)
		w.lastError = openErr.Error()
		return 0, int(w.count.Load()), openErr
	}

	var rawLines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		rawLines = append(rawLines, raw)
	}
	scanErr := sc.Err()
	_ = f.Close()

	if scanErr != nil {
		// Never truncate or overwrite WAL if scanner encountered a read/buffer error!
		w.writeErrors.Add(1)
		w.lastError = "wal scan error: " + scanErr.Error()
		return 0, int(w.count.Load()), scanErr
	}

	var records []WALRecord
	for i, raw := range rawLines {
		var rec WALRecord
		if uErr := json.Unmarshal([]byte(raw), &rec); uErr != nil {
			// Sync-first quarantine invariant (#6): NEVER remove/discard a corrupt line unless quarantine write+sync succeeded!
			if qErr := w.appendQuarantineLocked(quarantineEntry{
				QuarantinedAt: time.Now().UTC(),
				Reason:        "corrupt_jsonl_line: " + uErr.Error(),
				RawLine:       raw,
			}); qErr != nil {
				if i > 0 {
					// Preserve this corrupt line + all unread lines + already parsed valid records cleanly.
					keptRaw := make([]string, 0, len(records)+len(rawLines)-i)
					for _, validRec := range records {
						if b, mErr := json.Marshal(validRec); mErr == nil {
							keptRaw = append(keptRaw, string(b))
						}
					}
					keptRaw = append(keptRaw, rawLines[i:]...)
					_ = w.rewriteRawLinesLocked(keptRaw)
					return 0, len(keptRaw), qErr
				}
				w.count.Store(int64(len(rawLines)))
				return 0, len(rawLines), qErr
			}
			continue
		}
		records = append(records, rec)
	}

	if len(records) == 0 {
		if rwErr := w.rewriteLocked(nil); rwErr != nil {
			return 0, int(w.count.Load()), rwErr
		}
		return 0, 0, nil
	}

	const checkpointBatch = 100
	sinceCheckpoint := 0

	for idx := 0; idx < len(records); idx++ {
		rec := records[idx]
		permReject, hErr := handler(rec)
		if hErr == nil {
			replayed++
			w.totalReplayed.Add(1)
			sinceCheckpoint++
			if sinceCheckpoint >= checkpointBatch && idx+1 < len(records) {
				if cpErr := w.rewriteLocked(records[idx+1:]); cpErr != nil {
					return replayed, len(records) - (idx + 1), cpErr
				}
				sinceCheckpoint = 0
			}
			continue
		}

		if permReject {
			// Sync-first quarantine invariant (#6): persist to wal_quarantine.jsonl BEFORE removing from wal_buffer.jsonl!
			if qErr := w.appendQuarantineLocked(quarantineEntry{
				QuarantinedAt: time.Now().UTC(),
				Reason:        "permanent_db_reject: " + hErr.Error(),
				Record:        rec,
			}); qErr != nil {
				kept := records[idx:]
				if rwErr := w.rewriteLocked(kept); rwErr != nil {
					return replayed, len(kept), rwErr
				}
				return replayed, len(kept), qErr
			}
			continue
		}

		// Transient connection error: keep records[idx:] intact on disk for next reconnect!
		failed := records[idx:]
		if rwErr := w.rewriteLocked(failed); rwErr != nil {
			return replayed, len(failed), rwErr
		}
		return replayed, len(failed), hErr
	}

	if rwErr := w.rewriteLocked(nil); rwErr != nil {
		return replayed, 0, rwErr
	}
	return replayed, 0, nil
}

// QuarantineRecord writes a permanently rejected WALRecord to wal_quarantine.jsonl so it is never silently lost (#12).
func (w *DiskWAL) QuarantineRecord(reason string, rec WALRecord) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.appendQuarantineLocked(quarantineEntry{
		QuarantinedAt: time.Now().UTC(),
		Reason:        reason,
		Record:        rec,
	})
}

// MinQueuedTimestamp inspects the buffered WAL and returns the earliest telemetry RecordedAt (or QueuedAt)
// so partition retention pruning never drops partitions containing un-replayed WAL samples (#19).
func (w *DiskWAL) MinQueuedTimestamp() *time.Time {
	if w == nil || w.Count() == 0 {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	f, err := os.Open(w.filePath)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	var minTS time.Time
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var rec WALRecord
		if json.Unmarshal([]byte(raw), &rec) != nil {
			continue
		}
		ts := rec.QueuedAt
		if rec.Telemetry != nil && !rec.Telemetry.RecordedAt.IsZero() {
			ts = rec.Telemetry.RecordedAt
		}
		if !ts.IsZero() && (minTS.IsZero() || ts.Before(minTS)) {
			minTS = ts
		}
	}
	if minTS.IsZero() {
		return nil
	}
	return &minTS
}

func (w *DiskWAL) rewriteLocked(records []WALRecord) error {
	tmpPath := w.filePath + ".tmp"
	tf, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		w.writeErrors.Add(1)
		w.lastError = err.Error()
		return err
	}
	bw := bufio.NewWriter(tf)
	for _, r := range records {
		b, mErr := json.Marshal(r)
		if mErr != nil {
			_ = tf.Close()
			_ = os.Remove(tmpPath)
			w.writeErrors.Add(1)
			w.lastError = mErr.Error()
			return mErr
		}
		if _, wErr := bw.Write(b); wErr != nil {
			_ = tf.Close()
			_ = os.Remove(tmpPath)
			w.writeErrors.Add(1)
			w.lastError = wErr.Error()
			return wErr
		}
		if bErr := bw.WriteByte('\n'); bErr != nil {
			_ = tf.Close()
			_ = os.Remove(tmpPath)
			w.writeErrors.Add(1)
			w.lastError = bErr.Error()
			return bErr
		}
	}
	if fErr := bw.Flush(); fErr != nil {
		_ = tf.Close()
		_ = os.Remove(tmpPath)
		w.writeErrors.Add(1)
		w.lastError = fErr.Error()
		return fErr
	}
	if sErr := tf.Sync(); sErr != nil {
		_ = tf.Close()
		_ = os.Remove(tmpPath)
		w.writeErrors.Add(1)
		w.lastError = sErr.Error()
		return sErr
	}
	if cErr := tf.Close(); cErr != nil {
		_ = os.Remove(tmpPath)
		w.writeErrors.Add(1)
		w.lastError = cErr.Error()
		return cErr
	}
	if rErr := os.Rename(tmpPath, w.filePath); rErr != nil {
		w.writeErrors.Add(1)
		w.lastError = rErr.Error()
		return rErr
	}
	w.count.Store(int64(len(records)))
	return nil
}

func (w *DiskWAL) rewriteRawLinesLocked(lines []string) error {
	tmpPath := w.filePath + ".tmp"
	tf, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		w.writeErrors.Add(1)
		w.lastError = err.Error()
		return err
	}
	bw := bufio.NewWriter(tf)
	for _, line := range lines {
		if _, wErr := bw.WriteString(line); wErr != nil {
			_ = tf.Close()
			_ = os.Remove(tmpPath)
			w.writeErrors.Add(1)
			w.lastError = wErr.Error()
			return wErr
		}
		if bErr := bw.WriteByte('\n'); bErr != nil {
			_ = tf.Close()
			_ = os.Remove(tmpPath)
			w.writeErrors.Add(1)
			w.lastError = bErr.Error()
			return bErr
		}
	}
	if fErr := bw.Flush(); fErr != nil {
		_ = tf.Close()
		_ = os.Remove(tmpPath)
		w.writeErrors.Add(1)
		w.lastError = fErr.Error()
		return fErr
	}
	if sErr := tf.Sync(); sErr != nil {
		_ = tf.Close()
		_ = os.Remove(tmpPath)
		w.writeErrors.Add(1)
		w.lastError = sErr.Error()
		return sErr
	}
	if cErr := tf.Close(); cErr != nil {
		_ = os.Remove(tmpPath)
		w.writeErrors.Add(1)
		w.lastError = cErr.Error()
		return cErr
	}
	if rErr := os.Rename(tmpPath, w.filePath); rErr != nil {
		w.writeErrors.Add(1)
		w.lastError = rErr.Error()
		return rErr
	}
	w.count.Store(int64(len(lines)))
	return nil
}

func (w *DiskWAL) evictOldestToQuarantineLocked(dropCount int) {
	f, err := os.Open(w.filePath)
	if err != nil {
		return
	}
	var kept []WALRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	idx := 0
	quarantineFailed := false
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		idx++
		if idx <= dropCount {
			if qErr := w.appendQuarantineLocked(quarantineEntry{
				QuarantinedAt: time.Now().UTC(),
				Reason:        "max_capacity_evicted",
				RawLine:       raw,
			}); qErr != nil {
				quarantineFailed = true
				break
			}
			w.droppedEvicted.Add(1)
			continue
		}
		var rec WALRecord
		if uErr := json.Unmarshal([]byte(raw), &rec); uErr == nil {
			kept = append(kept, rec)
		} else {
			if qErr := w.appendQuarantineLocked(quarantineEntry{
				QuarantinedAt: time.Now().UTC(),
				Reason:        "corrupt_jsonl_line: " + uErr.Error(),
				RawLine:       raw,
			}); qErr != nil {
				quarantineFailed = true
				break
			}
		}
	}
	scanErr := sc.Err()
	_ = f.Close()
	if scanErr == nil && !quarantineFailed {
		_ = w.rewriteLocked(kept)
	}
}

func (w *DiskWAL) appendQuarantineLocked(entry quarantineEntry) error {
	b, err := json.Marshal(entry)
	if err != nil {
		w.writeErrors.Add(1)
		w.lastError = err.Error()
		return err
	}
	b = append(b, '\n')
	qf, err := os.OpenFile(w.quarantinePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		w.writeErrors.Add(1)
		w.lastError = err.Error()
		return err
	}
	_, wErr := qf.Write(b)
	sErr := qf.Sync()
	cErr := qf.Close()
	if wErr != nil {
		w.writeErrors.Add(1)
		w.lastError = wErr.Error()
		return wErr
	}
	if sErr != nil {
		w.writeErrors.Add(1)
		w.lastError = sErr.Error()
		return sErr
	}
	if cErr != nil {
		w.writeErrors.Add(1)
		w.lastError = cErr.Error()
		return cErr
	}
	w.quarantinedCount.Add(1)
	return nil
}

func (w *DiskWAL) recordWriteErr(err error) {
	w.writeErrors.Add(1)
	w.mu.Lock()
	w.lastError = err.Error()
	w.mu.Unlock()
}

func countJSONLLines(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	cnt := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) != "" {
			cnt++
		}
	}
	return cnt
}
