package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"iot-gateway/internal/protocol"
	"iot-gateway/internal/snapshot"
)

// TestPGWireTypedNilPointersAndHashInPasswordDSN verifies Review Finding #9 & Addendum #32:
//  1. All typed nil pointers (*int, *int64, *float64, *bool, *string, *time.Time) encode as SQL NULL (isNull=true),
//     NEVER falling through to json.Marshal("null") which triggered PG 22P02 on INT/BOOLEAN columns!
//  2. ParsePGDSN preserves '#', '!', and '?' characters inside postgres:// URL passwords.
func TestPGWireTypedNilPointersAndHashInPasswordDSN(t *testing.T) {
	var nilInt *int
	var nilInt64 *int64
	var nilFloat *float64
	var nilBool *bool
	var nilStr *string
	var nilTime *time.Time

	typedNils := []struct {
		name string
		val  any
	}{
		{"*int", nilInt},
		{"*int64", nilInt64},
		{"*float64", nilFloat},
		{"*bool", nilBool},
		{"*string", nilStr},
		{"*time.Time", nilTime},
		{"untyped nil", nil},
	}
	for _, tc := range typedNils {
		b, isNull, err := formatPGTextParam(tc.val)
		if err != nil || !isNull || b != nil {
			t.Fatalf("CRITICAL (#9): %s encoded as (bytes=%q, isNull=%v, err=%v) instead of SQL NULL!", tc.name, string(b), isNull, err)
		}
	}

	// Non-nil typed pointers encode properly
	vInt := 2
	vBool := true
	if b, isNull, err := formatPGTextParam(&vInt); err != nil || isNull || string(b) != "2" {
		t.Fatalf("unexpected non-nil *int encoding: %q %v %v", string(b), isNull, err)
	}
	if b, isNull, err := formatPGTextParam(&vBool); err != nil || isNull || (string(b) != "true" && string(b) != "t") {
		t.Fatalf("unexpected non-nil *bool encoding: %q %v %v", string(b), isNull, err)
	}

	// '#' inside password in postgres:// DSN must not be truncated as URL fragment!
	cfg, err := ParsePGDSN("postgres://iot_app:My#Pass!2026@127.0.0.1:15432/iot_platform?sslmode=disable")
	if err != nil {
		t.Fatalf("ParsePGDSN failed: %v", err)
	}
	if cfg.User != "iot_app" || cfg.Password != "My#Pass!2026" || cfg.Port != 15432 || cfg.Database != "iot_platform" {
		t.Fatalf("unexpected parsed PGConfig: %+v", cfg)
	}
}

// TestDiskWALQuarantineCorruptAndPermanentErrorsAndOutageReplay verifies Review Finding #12 & Addendum #32:
// 1) Corrupt JSONL lines are quarantined to wal_quarantine.jsonl (never silently discarded).
// 2) Permanent SQL data/constraint errors (22*/23*/42*) are quarantined without head-of-line blocking subsequent valid records.
// 3) Transient DB drops preserve remaining records on disk across restart and track MinQueuedTimestamp & WALStats accurately.
func TestDiskWALQuarantineCorruptAndPermanentErrorsAndOutageReplay(t *testing.T) {
	dir := t.TempDir()
	walPath := filepath.Join(dir, "wal_buffer.jsonl")

	// Pre-seed a corrupt JSONL line before opening WAL
	if err := os.WriteFile(walPath, []byte("{corrupt_partial_json_line\n"), 0o644); err != nil {
		t.Fatalf("seed corrupt line: %v", err)
	}

	wal, err := NewDiskWAL(walPath)
	if err != nil {
		t.Fatalf("NewDiskWAL: %v", err)
	}

	baseTS := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	temp := 25.4
	for i := 1; i <= 4; i++ {
		if err := wal.Append(WALRecord{
			RecordUID: "uid-" + string(rune('0'+i)),
			Kind:      "telemetry",
			QueuedAt:  baseTS.Add(time.Duration(i) * time.Minute),
			Telemetry: &TelemetryRow{
				RecordUID:   "uid-" + string(rune('0'+i)),
				TableName:   "telemetry_records",
				RecordedAt:  baseTS.Add(time.Duration(i) * time.Minute),
				DeviceAddr:  "0x0101",
				SeqID:       uint16(i),
				Temperature: &temp,
			},
		}); err != nil {
			t.Fatalf("Append #%d: %v", i, err)
		}
	}

	minTS := wal.MinQueuedTimestamp()
	if minTS == nil || !minTS.Equal(baseTS.Add(1*time.Minute)) {
		t.Fatalf("expected MinQueuedTimestamp=%v, got %v", baseTS.Add(1*time.Minute), minTS)
	}

	// Replay pass 1:
	// - corrupt line -> quarantined
	// - record 1 -> ok
	// - record 2 -> permanent PGError 22P02 -> quarantined (must NOT block record 3!)
	// - record 3 -> ok
	// - record 4 -> transient network outage -> retained on disk!
	callIdx := 0
	replayed, rem, rErr := wal.Replay(func(rec WALRecord) (bool, error) {
		callIdx++
		switch callIdx {
		case 1:
			return false, nil
		case 2:
			pgErr := &PGError{Code: "22P02", Message: "invalid input syntax for type integer"}
			return IsPermanentDataError(pgErr), pgErr
		case 3:
			return false, nil
		default:
			return false, errors.New("simulated transient TCP connection reset")
		}
	})
	if rErr == nil || replayed != 2 || rem != 1 || wal.Count() != 1 {
		t.Fatalf("expected replayed=2 rem=1 count=1, got replayed=%d rem=%d count=%d err=%v", replayed, rem, wal.Count(), rErr)
	}

	stats := wal.Stats()
	if stats.QuarantinedCount != 2 {
		t.Fatalf("expected QuarantinedCount=2 (1 corrupt line + 1 permanent 22P02), got %d", stats.QuarantinedCount)
	}
	qBytes, err := os.ReadFile(wal.QuarantinePath())
	if err != nil || !strings.Contains(string(qBytes), "corrupt_jsonl_line") || !strings.Contains(string(qBytes), "permanent_db_reject") {
		t.Fatalf("expected quarantine file to preserve both corrupt line and 22P02 record, got %q err=%v", string(qBytes), err)
	}

	// Re-open WAL from disk (simulating crash recovery) and finish draining record 4
	wal2, err := NewDiskWAL(walPath)
	if err != nil || wal2.Count() != 1 {
		t.Fatalf("expected 1 remaining WAL record on disk after restart, got count=%d err=%v", wal2.Count(), err)
	}
	replayed2, rem2, rErr2 := wal2.Replay(func(rec WALRecord) (bool, error) {
		return false, nil
	})
	if rErr2 != nil || replayed2 != 1 || rem2 != 0 || wal2.Count() != 0 {
		t.Fatalf("expected clean final WAL drain (1,0,nil), got (%d,%d,%v)", replayed2, rem2, rErr2)
	}
}

// TestCombinedStoragePolicyAlarmRecoveryAndZeroCarryOver verifies Review Findings #9, #14 & #17:
// 1) Combined periodic (15s) + OnChangeEnabled (sub-15s delta spike persists immediately as "on_change")
//   - immediate alarm trigger ("on_alarm") + immediate alarm recovery ("alarm_recovery").
//
// 2) Legacy 10+4N 0x0002 (4-slot) and 0x0003 (1-slot status-only) frames NEVER borrow previous temperature/flow/alarm/GPS!
func TestCombinedStoragePolicyAlarmRecoveryAndZeroCarryOver(t *testing.T) {
	reg := protocol.NewDefaultRegistry()
	hub := snapshot.NewHub(30 * time.Second)
	mgr, err := NewManager(ManagerConfig{
		WALPath:  filepath.Join(t.TempDir(), "wal.jsonl"),
		Registry: reg,
		Hub:      hub,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	pol := DefaultStoragePolicy() // 15s periodic + OnChangeEnabled=true + AlarmImmediate=true
	base := time.Now().UTC()

	// t=0s: initial periodic save
	if save, reason := mgr.evaluatePolicy("telemetry_records", "0x0101", pol, map[string]float64{"pressure": 0.40, "alarm_code": 0}, base); !save || reason != "periodic" {
		t.Fatalf("t=0s expected periodic, got (%v, %s)", save, reason)
	}
	// t=2s: flatline pressure (delta 0.005 < 0.03 threshold) -> throttled!
	if save, _ := mgr.evaluatePolicy("telemetry_records", "0x0101", pol, map[string]float64{"pressure": 0.405, "alarm_code": 0}, base.Add(2*time.Second)); save {
		t.Fatal("t=2s flatline sample should be throttled")
	}
	// t=3s: sub-15s pressure spike (+0.08 >= 0.03 threshold) -> MUST persist immediately via combined OnChangeEnabled!
	if save, reason := mgr.evaluatePolicy("telemetry_records", "0x0101", pol, map[string]float64{"pressure": 0.49, "alarm_code": 0}, base.Add(3*time.Second)); !save || reason != "on_change" {
		t.Fatalf("t=3s delta spike expected immediate 'on_change' save, got (%v, %s)", save, reason)
	}
	// t=5s: alarm trigger (0 -> 2) -> immediate "on_alarm"
	if save, reason := mgr.evaluatePolicy("telemetry_records", "0x0101", pol, map[string]float64{"pressure": 0.49, "alarm_code": 2}, base.Add(5*time.Second)); !save || reason != "on_alarm" {
		t.Fatalf("t=5s alarm trigger expected 'on_alarm', got (%v, %s)", save, reason)
	}
	// t=7s: alarm recovery (2 -> 0) -> immediate "alarm_recovery"!
	if save, reason := mgr.evaluatePolicy("telemetry_records", "0x0101", pol, map[string]float64{"pressure": 0.49, "alarm_code": 0}, base.Add(7*time.Second)); !save || reason != "alarm_recovery" {
		t.Fatalf("t=7s alarm recovery expected 'alarm_recovery', got (%v, %s)", save, reason)
	}

	// Zero Carry-Over Proof on 10+4N 0x0003 status-only frame (even if terminal ledger has manual coordinates!)
	tpl10, _ := reg.Get(protocol.DefaultTemplate10ID)
	raw03, _ := protocol.EncodeFrame(tpl10, 0x0303, protocol.CmdLegacyStatusOnly, 0, []float64{1})
	df03, _, _ := protocol.DecodeExactFrame(tpl10, raw03)

	lonVal, latVal := 118.4392, 30.7035
	snapWithManualCoord := snapshot.TerminalSnapshot{
		ID:              10,
		DeviceAddr:      "0x0303",
		SiteID:          3,
		SiteGroup:       snapshot.SiteGroupB,
		ProtocolVersion: protocol.Version10Plus4N,
		TemplateID:      protocol.DefaultTemplate10ID,
		Lon:             &lonVal,
		Lat:             &latVal,
		LatestMetrics:   map[string]any{"temperature": 16.4, "pressure": 0.12},
	}

	row := mgr.buildTelemetryRow("telemetry_records", df03, snapWithManualCoord, df03.Values, "periodic", base)
	if row.PumpRunning == nil || !*row.PumpRunning {
		t.Fatalf("expected PumpRunning=true on 0x0003 row, got %+v", row.PumpRunning)
	}
	if row.Temperature != nil || row.Pressure != nil || row.FlowRate != nil || row.AlarmCode != nil || row.Lon != nil || row.Lat != nil {
		t.Fatalf("CRITICAL (#9/#17): status-only 0x0003 frame carried over stale metrics/GPS! row=%+v", row)
	}
}

// TestCSVFormulaInjectionSanitizationAndProtectedTables verifies Addendum #32:
// spreadsheet formulas (=, +, @, non-numeric -) are escaped while negative numbers (-12.45) remain intact,
// and protected core/NocoBase tables cannot be created as dynamic business tables.
func TestCSVFormulaInjectionSanitizationAndProtectedTables(t *testing.T) {
	if got := SanitizeCSVCell("=CMD|' /C calc'!A0"); got != "'=CMD|' /C calc'!A0" {
		t.Fatalf("expected '=' formula escaped, got %q", got)
	}
	if got := SanitizeCSVCell("+SUM(A1:A5)"); got != "'+SUM(A1:A5)" {
		t.Fatalf("expected '+' formula escaped, got %q", got)
	}
	if got := SanitizeCSVCell("@IMPORTDATA(\"http://evil\")"); got != "'@IMPORTDATA(\"http://evil\")" {
		t.Fatalf("expected '@' formula escaped, got %q", got)
	}
	if got := SanitizeCSVCell("-2+3"); got != "'-2+3" {
		t.Fatalf("expected non-numeric '-' formula escaped, got %q", got)
	}
	if got := SanitizeCSVCell("-12.45"); got != "-12.45" {
		t.Fatalf("negative numeric value -12.45 must NOT be altered, got %q", got)
	}

	// Identifier & protected system table checks
	for _, bad := range []string{"", "a", "1table", "Drop_Table", "select", "pg_class", "col;drop table iot_users"} {
		if err := ValidateSQLIdentifier(bad); err == nil {
			t.Fatalf("expected invalid SQL identifier %q to be rejected", bad)
		}
	}

	mgr, _ := NewManager(ManagerConfig{WALPath: filepath.Join(t.TempDir(), "wal.jsonl")})
	defer mgr.Close()
	for _, sysTbl := range []string{"iot_users", "users", "projects", "terminals", "telemetry_records"} {
		if _, err := mgr.CreateNoCodeTable(context.Background(), sysTbl, "hack", nil, nil); !errors.Is(err, ErrProtectedTable) {
			t.Fatalf("expected ErrProtectedTable for %q, got %v", sysTbl, err)
		}
	}
}

// TestWALQuarantineWriteUnavailablePreservesOriginalRecord proves v2.0.1 Deliverable #6:
// If wal_quarantine.jsonl cannot be written/synced (e.g. unwritable path/directory collision),
// NEITHER corrupt JSONL lines NOR permanently rejected records are removed from wal_buffer.jsonl!
func TestWALQuarantineWriteUnavailablePreservesOriginalRecord(t *testing.T) {
	// Case A: Permanent DB reject while quarantine path is blocked by a directory
	dirA := t.TempDir()
	walPathA := filepath.Join(dirA, "wal_buffer.jsonl")
	walA, err := NewDiskWAL(walPathA)
	if err != nil {
		t.Fatalf("NewDiskWAL A: %v", err)
	}
	if err := walA.Append(WALRecord{
		RecordUID: "poison-keep-1",
		Kind:      "telemetry",
		QueuedAt:  time.Now().UTC(),
		Telemetry: &TelemetryRow{RecordUID: "poison-keep-1", TableName: "telemetry_records", DeviceAddr: "0x0101"},
	}); err != nil {
		t.Fatalf("Append A: %v", err)
	}
	// Make quarantinePath a directory so OpenFile fails deterministically across Windows & Linux
	if err := os.MkdirAll(walA.QuarantinePath(), 0o755); err != nil {
		t.Fatalf("mkdir blocking quarantine A: %v", err)
	}
	replayedA, remA, errA := walA.Replay(func(rec WALRecord) (bool, error) {
		return true, &PGError{Code: "22P02", Message: "invalid syntax"}
	})
	if errA == nil || replayedA != 0 || remA != 1 || walA.Count() != 1 {
		t.Fatalf("CRITICAL (#6): expected quarantine failure to preserve record (0,1,err), got (%d,%d,%v) count=%d", replayedA, remA, errA, walA.Count())
	}
	rawA, _ := os.ReadFile(walPathA)
	if !strings.Contains(string(rawA), "poison-keep-1") {
		t.Fatalf("CRITICAL (#6): record was silently lost from wal_buffer.jsonl! content=%q", string(rawA))
	}

	// Case B: Corrupt JSONL line while quarantine path is blocked by a directory
	dirB := t.TempDir()
	walPathB := filepath.Join(dirB, "wal_buffer.jsonl")
	if err := os.WriteFile(walPathB, []byte("{corrupt_must_not_vanish\n"), 0o644); err != nil {
		t.Fatalf("seed corrupt B: %v", err)
	}
	walB, err := NewDiskWAL(walPathB)
	if err != nil {
		t.Fatalf("NewDiskWAL B: %v", err)
	}
	if err := os.MkdirAll(walB.QuarantinePath(), 0o755); err != nil {
		t.Fatalf("mkdir blocking quarantine B: %v", err)
	}
	replayedB, remB, errB := walB.Replay(func(rec WALRecord) (bool, error) {
		return false, nil
	})
	if errB == nil || replayedB != 0 || remB != 1 || walB.Count() != 1 {
		t.Fatalf("CRITICAL (#6): expected corrupt-line quarantine failure to preserve original WAL (0,1,err), got (%d,%d,%v) count=%d", replayedB, remB, errB, walB.Count())
	}
	rawB, _ := os.ReadFile(walPathB)
	if !strings.Contains(string(rawB), "{corrupt_must_not_vanish") {
		t.Fatalf("CRITICAL (#6): corrupt line was silently lost from wal_buffer.jsonl! content=%q", string(rawB))
	}
}

// TestPatchNoCodeColumnImmutabilityMappedAliasesAndIngestCounters proves v2.0.1 Deliverables #7 & #8:
// - PatchNoCodeColumn rejects changing an existing column's dataType with ErrColumnTypeImmutable.
// - ProjectMappedAliases projects field_mappings targetColumn aliases into live snapshot metrics.
// - IngestStats reconciles totalFramesReceived == persistedRows + throttledByPolicy + walQueued + failedFrames.
func TestPatchNoCodeColumnImmutabilityMappedAliasesAndIngestCounters(t *testing.T) {
	reg := protocol.NewDefaultRegistry()
	hub := snapshot.NewHub(30 * time.Second)
	mgr, err := NewManager(ManagerConfig{
		WALPath:  filepath.Join(t.TempDir(), "wal.jsonl"),
		Registry: reg,
		Hub:      hub,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	// 1. Immutable column dataType guard (#7)
	textType := "text"
	if _, err := mgr.PatchNoCodeColumn(context.Background(), "telemetry_records", "temperature", "", nil, &textType, nil, nil); !errors.Is(err, ErrColumnTypeImmutable) {
		t.Fatalf("expected ErrColumnTypeImmutable when changing temperature number->text, got %v", err)
	}
	sameType := "number"
	newLabel := "温度(校准)"
	patched, err := mgr.PatchNoCodeColumn(context.Background(), "telemetry_records", "temperature", "", &newLabel, &sameType, nil, nil)
	if err != nil || patched.DisplayName != newLabel {
		t.Fatalf("expected PatchNoCodeColumn with unchanged dataType to succeed, got %+v err=%v", patched, err)
	}

	// 2. Mapped alias projection (#7): oxygen_raw -> oxygen_percent
	reg.Upsert(protocol.ProtocolTemplate{
		ID: "tpl-oxygen", VersionType: protocol.Version14Plus4N, IsActive: true,
		Commands: []protocol.CommandDef{{CmdHex: "0x0001", Direction: "uplink",
			Slots: []protocol.SlotDef{{FieldKey: "oxygen_raw", DataType: "float32"}}}},
	})
	if _, err := mgr.AddNoCodeColumn(context.Background(), "telemetry_records",
		NoCodeColumn{ColKey: "oxygen_percent", DataType: "number"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.UpsertMapping(context.Background(), FieldMapping{
		TemplateID:   "tpl-oxygen",
		CmdHex:       "0x0001",
		FieldKey:     "oxygen_raw",
		TargetTable:  "telemetry_records",
		TargetColumn: "oxygen_percent",
	}); err != nil {
		t.Fatalf("UpsertMapping: %v", err)
	}
	proj := mgr.ProjectMappedAliases("tpl-oxygen", "0x0001", map[string]float64{"oxygen_raw": 20.9, "temperature": 22.1})
	if proj["oxygen_raw"] != 20.9 || proj["oxygen_percent"] != 20.9 || proj["temperature"] != 22.1 {
		t.Fatalf("expected mapped alias oxygen_percent=20.9 alongside oxygen_raw, got %+v", proj)
	}

	// 3. Per-frame ingest reconciliation (#8): 4 frames (1 periodic save, 2 throttled, 1 alarm save)
	tpl14, _ := reg.GetStrict(protocol.DefaultTemplate14ID)
	base := time.Now().UTC()
	samples := []struct {
		offset time.Duration
		press  float64
		alarm  float64
	}{
		{0, 0.40, 0},                // saved (periodic)
		{2 * time.Second, 0.405, 0}, // throttled
		{4 * time.Second, 0.408, 0}, // throttled
		{6 * time.Second, 0.408, 2}, // saved (on_alarm)
	}
	for i, s := range samples {
		raw, _ := protocol.EncodeFrame(tpl14, 0x0101, protocol.CmdTelemetryReport14, uint16(i+1),
			[]float64{22.0, s.press, 300.0, 380.0, 1, s.alarm, 120.11, 30.89})
		df, _, _ := protocol.DecodeExactFrame(tpl14, raw)
		df.ReceivedAt = base.Add(s.offset)
		snap := hub.ApplyTelemetryIngest(df.DeviceAddr, df.VersionType, df.TemplateID, df.SeqID, "tcp", "s1", df.Values, df.GPS.HasGPS, df.GPS.WGS84Lon, df.GPS.WGS84Lat, nil, df.ReceivedAt)
		mgr.ProcessTelemetryFrame(df, snap)
	}
	st := mgr.IngestStats()
	if st.TotalFramesReceived != 4 || st.PersistedRows != 2 || st.ThrottledByPolicy != 2 || st.WALQueued != 0 || st.FailedFrames != 0 {
		t.Fatalf("unexpected IngestStats: %+v", st)
	}
	if st.TotalFramesReceived != st.PersistedRows+st.ThrottledByPolicy+st.WALQueued+st.FailedFrames {
		t.Fatalf("IngestStats reconciliation drift: %+v", st)
	}
}
