package storage

import (
	"context"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"iot-gateway/internal/auth"
	"iot-gateway/internal/protocol"
	"iot-gateway/internal/snapshot"
)

// TestLivePostgreSQL16MultiRoleRLSAndIdempotentNullable10N runs against the live local PostgreSQL 16.8 instance
// on 127.0.0.1:15432 when reachable (and cleanly skips inside isolated container image builds where PG is absent).
// Proves:
//   - #3: iot_app FORCE RLS isolates operator_site_a (SITE_GROUP_A) vs operator_site_b (SITE_GROUP_B) vs admin (ALL),
//         with zero session bleed across pooled connections.
//   - #2 & #16: SyncAuthUsersFromPG loads public.iot_users + public.iot_site_permissions and verifies PBKDF2 login.
//   - #9 & #12: iot_ingestor inserts a legacy 10+4N telemetry row with alarm_code=NULL, flow_rate=NULL, lon=NULL, lat=NULL,
//         deduplicates duplicate record_uid via ON CONFLICT (record_uid, recorded_at) DO NOTHING, and cleans up after itself.
//   - #13: ExecuteQuery & ExportCSV execute uncapped REPEATABLE READ SQL pagination & streaming CSV export.
//   - #19: RunPartitionMaintenance executes ensure_telemetry_partitions & WAL-aware prune_expired_telemetry_partitions via iot_migrator.
func TestLivePostgreSQL16MultiRoleRLSAndIdempotentNullable10N(t *testing.T) {
	probe, err := net.DialTimeout("tcp", "127.0.0.1:15432", 400*time.Millisecond)
	if err != nil {
		t.Skip("skipping live PostgreSQL 16 integration test (127.0.0.1:15432 not running in this build environment)")
	}
	_ = probe.Close()

	roles := MultiRolePGConfigs{
		App:      PGConfig{Host: "127.0.0.1", Port: 15432, User: "iot_app", Password: "iot_app_2026", Database: "iot_platform", Enabled: true},
		Ingest:   PGConfig{Host: "127.0.0.1", Port: 15432, User: "iot_ingestor", Password: "iot_ingestor_2026", Database: "iot_platform", Enabled: true},
		Migrator: PGConfig{Host: "127.0.0.1", Port: 15432, User: "iot_migrator", Password: "iot_migrator_2026", Database: "iot_platform", Enabled: true},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Verify schema sentinel is initialized
	checkPool := NewPGPool(roles.Ingest)
	defer checkPool.Close()
	metaRows, mErr := checkPool.Query(ctx, `SELECT init_complete FROM public.iot_schema_meta WHERE id = 1`)
	if mErr != nil || len(metaRows.Rows) == 0 || !derefBool(metaRows.Rows[0][0], false) {
		t.Skipf("skipping live PG16 test: iot_schema_meta not yet initialized (%v)", mErr)
	}

	reg := protocol.NewDefaultRegistry()
	hub := snapshot.NewHub(30 * time.Second)
	authMgr := auth.NewManager(time.Hour)
	mgr, err := NewManager(ManagerConfig{
		PGConfigs: roles,
		WALPath:   filepath.Join(t.TempDir(), "wal_live.jsonl"),
		Registry:  reg,
		Hub:       hub,
		Auth:      authMgr,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	mgr.dbConnected.Store(true)
	if err := mgr.syncFromPostgres(ctx); err != nil {
		t.Fatalf("syncFromPostgres: %v", err)
	}

	// 1. Verify PBKDF2 login against DB-loaded iot_users
	if _, err := authMgr.Login("admin", "Admin@2026!"); err != nil {
		t.Fatalf("DB-synced admin PBKDF2 login failed: %v", err)
	}
	if _, err := authMgr.Login("operator_site_a", "SiteA@2026!"); err != nil {
		t.Fatalf("DB-synced operator_site_a PBKDF2 login failed: %v", err)
	}

	// 2. Verify FORCE RLS on iot_app pool: unscoped raw query without set_config MUST return 0 rows!
	unscopedRows, uErr := mgr.appPG.Query(ctx, `SELECT id FROM public.terminals`)
	if uErr != nil || len(unscopedRows.Rows) != 0 {
		t.Fatalf("CRITICAL (#3): unscoped iot_app query returned %d rows (err=%v), expected 0 under FORCE RLS Deny-All!", len(unscopedRows.Rows), uErr)
	}

	// Scoped ledger queries via iot_app FORCE RLS
	rawA, err := mgr.ListLedger(ctx, "operator_site_a", "terminals")
	if err != nil {
		t.Fatalf("ListLedger(operator_site_a): %v", err)
	}
	termsA := rawA.([]TerminalLedger)
	if len(termsA) == 0 {
		t.Fatal("expected SITE_GROUP_A terminals for operator_site_a")
	}
	for _, tl := range termsA {
		if tl.SiteGroup != "SITE_GROUP_A" {
			t.Fatalf("RLS leak: operator_site_a saw terminal %s in %s", tl.DeviceAddr, tl.SiteGroup)
		}
	}

	rawB, err := mgr.ListLedger(ctx, "operator_site_b", "terminals")
	if err != nil {
		t.Fatalf("ListLedger(operator_site_b): %v", err)
	}
	termsB := rawB.([]TerminalLedger)
	if len(termsB) == 0 {
		t.Fatal("expected SITE_GROUP_B terminals for operator_site_b")
	}
	for _, tl := range termsB {
		if tl.SiteGroup != "SITE_GROUP_B" {
			t.Fatalf("RLS leak: operator_site_b saw terminal %s in %s", tl.DeviceAddr, tl.SiteGroup)
		}
	}

	// 3. Insert legacy 10+4N row with typed-nil AlarmCode, FlowRate, Lon, Lat + idempotent duplicate RecordUID test (#9, #12)
	now := time.Now().UTC().Truncate(time.Microsecond)
	testUID := "go-live-test-10n-null-idempotent"
	t.Cleanup(func() {
		cleanCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_, _ = mgr.ingestPG.Exec(cleanCtx, `DELETE FROM public.telemetry_records WHERE record_uid = $1`, testUID)
	})

	temp, press, volt := 23.1, 0.28, 380.0
	pump := true
	row10N := TelemetryRow{
		RecordUID:     testUID,
		TableName:     "telemetry_records",
		RecordedAt:    now,
		DeviceAddr:    "0x0203",
		TerminalID:    7,
		SiteID:        2,
		CmdHex:        "0x0002",
		SeqID:         0,
		Temperature:   &temp,
		Pressure:      &press,
		FlowRate:      nil, // SQL NULL!
		Voltage:       &volt,
		PumpRunning:   &pump,
		AlarmCode:     nil, // SQL NULL (*int typed nil)!
		Lon:           nil, // SQL NULL!
		Lat:           nil, // SQL NULL!
		Metrics:       map[string]any{"temperature": temp, "pressure": press, "voltage": volt, "pump_running": pump},
		TriggerReason: "periodic",
	}
	if err := mgr.insertTelemetryPG(ctx, row10N); err != nil {
		t.Fatalf("insertTelemetryPG 10+4N nullable row failed: %v", err)
	}
	// Second insert with identical (record_uid, recorded_at) MUST succeed idempotently with 0 duplicate rows!
	if err := mgr.insertTelemetryPG(ctx, row10N); err != nil {
		t.Fatalf("duplicate record_uid insertTelemetryPG failed: %v", err)
	}

	verifyNulls, vErr := mgr.ingestPG.Query(ctx, `
		SELECT COUNT(*)::INT AS cnt,
		       BOOL_AND(alarm_code IS NULL AND flow_rate IS NULL AND lon IS NULL AND lat IS NULL) AS all_null
		FROM public.telemetry_records
		WHERE record_uid = $1
	`, testUID)
	if vErr != nil || len(verifyNulls.Rows) == 0 {
		t.Fatalf("verify 10+4N row failed: %v", vErr)
	}
	if derefInt64(verifyNulls.Rows[0][0]) != 1 || !derefBool(verifyNulls.Rows[0][1], false) {
		t.Fatalf("expected count=1 and alarm_code/flow_rate/lon/lat IS NULL, got cnt=%s all_null=%s",
			derefStr(verifyNulls.Rows[0][0]), derefStr(verifyNulls.Rows[0][1]))
	}

	// 4. Verify ExecuteQuery pagination & StreamExportCSV on live PostgreSQL 16
	qResA, err := mgr.ExecuteQuery(ctx, "operator_site_a", QueryRequest{TableName: "telemetry_records", Page: 1, PageSize: 5})
	if err != nil {
		t.Fatalf("ExecuteQuery(operator_site_a): %v", err)
	}
	if qResA.Total < len(qResA.Items) || len(qResA.Items) == 0 {
		t.Fatalf("expected non-empty paginated PG query results for operator_site_a, got total=%d items=%d", qResA.Total, len(qResA.Items))
	}
	csvBytes, _, err := mgr.ExportCSV(ctx, "operator_site_a", QueryRequest{TableName: "telemetry_records", Page: 1, PageSize: 2})
	if err != nil {
		t.Fatalf("ExportCSV(operator_site_a): %v", err)
	}
	csvLines := strings.Split(strings.TrimSpace(string(csvBytes)), "\n")
	if len(csvLines) != qResA.Total+1 {
		t.Fatalf("expected uncapped CSV export (%d header+rows) matching total=%d despite PageSize=2, got %d lines",
			qResA.Total+1, qResA.Total, len(csvLines))
	}

	// 5. Verify RunPartitionMaintenance via iot_migrator
	pmRes, err := mgr.RunPartitionMaintenance(ctx, 6, 180)
	if err != nil || !strings.Contains(pmRes.EnsuredResult, "checked=") {
		t.Fatalf("RunPartitionMaintenance failed: res=%+v err=%v", pmRes, err)
	}
}
