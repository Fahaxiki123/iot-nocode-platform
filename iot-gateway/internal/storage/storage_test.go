package storage

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"iot-gateway/internal/protocol"
	"iot-gateway/internal/snapshot"
)

func TestDiskWALOutageQueueAndAutoBackfillReplay(t *testing.T) {
	walPath := filepath.Join(t.TempDir(), "wal_buffer.jsonl")
	wal, err := NewDiskWAL(walPath)
	if err != nil {
		t.Fatalf("NewDiskWAL: %v", err)
	}
	if wal.Count() != 0 {
		t.Fatalf("expected empty WAL initially, got %d", wal.Count())
	}

	now := time.Now().UTC()
	temp := 25.4
	for i := 1; i <= 3; i++ {
		if err := wal.Append(WALRecord{
			Kind:     "telemetry",
			QueuedAt: now,
			Telemetry: &TelemetryRow{
				TableName:   "telemetry_records",
				RecordedAt:  now.Add(time.Duration(i) * time.Second),
				DeviceAddr:  "0001",
				SeqID:       uint16(i),
				Temperature: &temp,
			},
		}); err != nil {
			t.Fatalf("Append #%d: %v", i, err)
		}
	}
	if wal.Count() != 3 {
		t.Fatalf("expected WAL count=3, got %d", wal.Count())
	}

	// Simulate partial DB outage after 1st record during replay: remaining 2 must stay buffered on disk!
	seen := 0
	replayed, rem, rErr := wal.Replay(func(rec WALRecord) error {
		seen++
		if seen == 2 {
			return errors.New("simulated transient DB drop")
		}
		return nil
	})
	if rErr == nil || replayed != 1 || rem != 2 || wal.Count() != 2 {
		t.Fatalf("expected replayed=1 remaining=2, got replayed=%d rem=%d count=%d err=%v", replayed, rem, wal.Count(), rErr)
	}

	// Re-open WAL from disk (simulating process restart) and complete backfill!
	wal2, err := NewDiskWAL(walPath)
	if err != nil {
		t.Fatalf("reopen WAL: %v", err)
	}
	if wal2.Count() != 2 {
		t.Fatalf("expected 2 persisted WAL records across restart, got %d", wal2.Count())
	}
	replayed2, rem2, rErr2 := wal2.Replay(func(rec WALRecord) error { return nil })
	if rErr2 != nil || replayed2 != 2 || rem2 != 0 || wal2.Count() != 0 {
		t.Fatalf("expected full WAL drain (2,0,nil), got (%d,%d,%v)", replayed2, rem2, rErr2)
	}
}

func TestStoragePolicyPeriodicThrottlingAndAlarmImmediate(t *testing.T) {
	reg := protocol.NewDefaultRegistry()
	hub := snapshot.NewHub(30 * time.Second)
	mgr, err := NewManager(ManagerConfig{
		PGConfig: PGConfig{Enabled: false},
		WALPath:  filepath.Join(t.TempDir(), "wal.jsonl"),
		Registry: reg,
		Hub:      hub,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	pol := DefaultStoragePolicy() // 15s periodic + alarmImmediate=true
	base := time.Now().UTC()

	// t=0s: initial frame -> MUST save ("periodic")
	save0, reason0 := mgr.evaluatePolicy("telemetry_records", "0099", pol, map[string]float64{"temperature": 22.0, "alarm_code": 0}, base)
	if !save0 || reason0 != "periodic" {
		t.Fatalf("t=0s expected periodic save, got (%v, %s)", save0, reason0)
	}

	// t=1s..5s: normal 1s frames within 15s window -> MUST NOT hit DB (decoupled from 1s WS snapshot!)
	save3, _ := mgr.evaluatePolicy("telemetry_records", "0099", pol, map[string]float64{"temperature": 22.1, "alarm_code": 0}, base.Add(3*time.Second))
	if save3 {
		t.Fatal("t=3s normal frame within 15s periodic window should not trigger DB write")
	}

	// t=4s: sudden alarm_code=1 -> MUST bypass 15s periodic throttle and persist immediately ("alarm")!
	saveAlarm, reasonAlarm := mgr.evaluatePolicy("telemetry_records", "0099", pol, map[string]float64{"temperature": 22.2, "alarm_code": 1}, base.Add(4*time.Second))
	if !saveAlarm || reasonAlarm != "alarm" {
		t.Fatalf("t=4s alarm frame expected immediate save ('alarm'), got (%v, %s)", saveAlarm, reasonAlarm)
	}

	// t=20s (>= 15s after t=4s): next periodic window -> MUST save ("periodic")
	save20, reason20 := mgr.evaluatePolicy("telemetry_records", "0099", pol, map[string]float64{"temperature": 22.3, "alarm_code": 1}, base.Add(20*time.Second))
	if !save20 || reason20 != "periodic" {
		t.Fatalf("t=20s expected periodic save, got (%v, %s)", save20, reason20)
	}
}

func TestValidateSQLIdentifierStrictGuard(t *testing.T) {
	valid := []string{"telemetry_records", "pump_station_logs", "turbidity_ntu", "water_level_m2"}
	for _, id := range valid {
		if err := ValidateSQLIdentifier(id); err != nil {
			t.Fatalf("expected valid identifier %q, got %v", id, err)
		}
	}
	invalid := []string{
		"", "a", "1table", "Drop_Table", "select", "table", "user",
		"col;drop table users", "col-name", "col.name", "col'1",
	}
	for _, id := range invalid {
		if err := ValidateSQLIdentifier(id); err == nil {
			t.Fatalf("expected invalid identifier %q to be rejected", id)
		}
	}
}
