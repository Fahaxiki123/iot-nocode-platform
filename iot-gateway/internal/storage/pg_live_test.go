package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"iot-gateway/internal/auth"
	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
	"iot-gateway/internal/snapshot"
)

// TestLivePostgreSQL16EphemeralDBMultiRoleRLSAndHardening runs ONLY when IOT_TEST_PG_URL is explicitly set
// (e.g. `postgres://postgres@127.0.0.1:15432/postgres`), creates a dedicated ephemeral database
// `iot_platform_gotest_<pid>_<rand>`, executes db/init/01..04 into that isolated database, and DROPs it in t.Cleanup.
// NEVER connects to or mutates the live `iot_platform` database (#8)!
func TestLivePostgreSQL16EphemeralDBMultiRoleRLSAndHardening(t *testing.T) {
	adminDSN := strings.TrimSpace(os.Getenv("IOT_TEST_PG_URL"))
	if adminDSN == "" {
		t.Skip("skipping live PostgreSQL 16 ephemeral DB test (set IOT_TEST_PG_URL=postgres://postgres@127.0.0.1:15432/postgres to run)")
	}
	adminCfg, err := ParsePGDSN(adminDSN)
	if err != nil {
		t.Fatalf("parse IOT_TEST_PG_URL: %v", err)
	}
	if strings.EqualFold(adminCfg.Database, "iot_platform") {
		adminCfg.Database = "postgres"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	maintPool := NewPGPool(adminCfg)
	defer maintPool.Close()
	if err := maintPool.Ping(ctx); err != nil {
		t.Fatalf("failed to connect to maintenance PG (%s:%d): %v", adminCfg.Host, adminCfg.Port, err)
	}

	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	ephemeralDB := fmt.Sprintf("iot_platform_gotest_%d_%s", os.Getpid(), hex.EncodeToString(rnd[:]))

	if _, err := maintPool.Exec(ctx, fmt.Sprintf(`CREATE DATABASE "%s"`, ephemeralDB)); err != nil {
		t.Fatalf("CREATE DATABASE %s: %v", ephemeralDB, err)
	}
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer dropCancel()
		_, _ = maintPool.Exec(dropCtx, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, ephemeralDB))
	})

	// Bootstrap least-privilege roles & grants inside the ephemeral database ONLY (never alters existing role passwords)
	ephemeralAdminCfg := adminCfg
	ephemeralAdminCfg.Database = ephemeralDB
	ephemeralAdminPool := NewPGPool(ephemeralAdminCfg)
	defer ephemeralAdminPool.Close()

	roleGrantSQL := fmt.Sprintf(`
DO $$
DECLARE
    v_role TEXT;
    v_pwd  TEXT;
BEGIN
    FOREACH v_role IN ARRAY ARRAY['iot_migrator', 'iot_ingestor', 'iot_app', 'nocobase_user'] LOOP
        v_pwd := v_role || '_2026';
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = v_role) THEN
            EXECUTE format('CREATE ROLE %%I WITH LOGIN PASSWORD %%L NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS', v_role, v_pwd);
        END IF;
    END LOOP;
END $$;
GRANT CONNECT, TEMPORARY ON DATABASE "%s" TO iot_migrator, iot_ingestor, iot_app, nocobase_user;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE, CREATE ON SCHEMA public TO iot_migrator, nocobase_user;
GRANT USAGE ON SCHEMA public TO iot_ingestor, iot_app;
ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO iot_app, iot_ingestor, nocobase_user;
ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO iot_app, iot_ingestor, nocobase_user;
ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO iot_app, iot_ingestor, nocobase_user;
`, ephemeralDB)
	if _, err := ephemeralAdminPool.Exec(ctx, roleGrantSQL); err != nil {
		t.Fatalf("bootstrap ephemeral roles/grants: %v", err)
	}

	initDir := filepath.Clean(filepath.Join("..", "..", "..", "db", "init"))
	for _, fname := range []string{"01_schema.sql", "02_partitions.sql", "03_nocode_bridge.sql", "04_seed_bootstrap.sql", "../seeds/demo_water_legacy.sql"} {
		if fname == "../seeds/demo_water_legacy.sql" {
			rows, err := ephemeralAdminPool.Query(ctx, "SELECT schema_version, init_complete, (SELECT COUNT(*) FROM public.iot_users), (SELECT COUNT(*) FROM public.terminals) FROM public.iot_schema_meta WHERE id=1")
			if err != nil || len(rows.Rows) != 1 || derefStr(rows.Rows[0][0]) != "2.0.2" || derefStr(rows.Rows[0][1]) != "t" || derefStr(rows.Rows[0][2]) != "0" || derefStr(rows.Rows[0][3]) != "0" {
				t.Fatalf("empty bootstrap must be healthy before optional demo fixtures: %+v err=%v", rows, err)
			}
			cfg := ephemeralAdminCfg
			cfg.User, cfg.Password = "iot_migrator", envStrOrDefault("IOT_MIGRATOR_PASSWORD", "iot_migrator_2026")
			if !t.Run("EmptyBootstrapAndRecovery", func(t *testing.T) {
				testEmptyBootstrapAndRecovery(t, ctx, cfg)
			}) {
				t.FailNow()
			}
		}
		sqlBytes, rErr := os.ReadFile(filepath.Join(initDir, fname))
		if rErr != nil {
			t.Fatalf("read %s: %v", fname, rErr)
		}
		if _, eErr := ephemeralAdminPool.Exec(ctx, string(sqlBytes)); eErr != nil {
			t.Fatalf("exec %s into ephemeral DB %s: %v", fname, ephemeralDB, eErr)
		}
	}

	appPwd := envStrOrDefault("IOT_APP_PASSWORD", "iot_app_2026")
	ingestPwd := envStrOrDefault("IOT_INGESTOR_PASSWORD", "iot_ingestor_2026")
	migratorPwd := envStrOrDefault("IOT_MIGRATOR_PASSWORD", "iot_migrator_2026")

	roleConfig := func(user, password string) PGConfig {
		cfg := ephemeralAdminCfg // retain the same TLS requirements for all three roles
		cfg.User, cfg.Password = user, password
		return cfg
	}
	roles := MultiRolePGConfigs{
		App:      roleConfig("iot_app", appPwd),
		Ingest:   roleConfig("iot_ingestor", ingestPwd),
		Migrator: roleConfig("iot_migrator", migratorPwd),
	}

	reg := protocol.NewDefaultRegistry()
	hub := snapshot.NewHub(30 * time.Second)
	authMgr := auth.NewManagerWithOptions(auth.ManagerOptions{
		SessionTTL:           time.Hour,
		EmptyUntilDBSynced:   true,
		ProductionMode:       false,
		AllowDemoCredentials: true,
	})
	// Cold-start fail-closed check before DB sync (#5)
	if _, err := authMgr.Login("admin", "Admin@2026!"); !errors.Is(err, auth.ErrAuthBackendUnavailable) {
		t.Fatalf("expected ErrAuthBackendUnavailable before DB sync, got %v", err)
	}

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

	// 1. Verify PBKDF2 login succeeds ONLY after DB sync
	if _, err := authMgr.Login("admin", "Admin@2026!"); err != nil {
		t.Fatalf("DB-synced admin PBKDF2 login failed: %v", err)
	}
	if _, err := authMgr.Login("operator_site_a", "SiteA@2026!"); err != nil {
		t.Fatalf("DB-synced operator_site_a PBKDF2 login failed: %v", err)
	}

	// 2. Verify FORCE RLS on iot_app pool: unscoped raw query without set_config MUST return 0 rows!
	unscopedRows, uErr := mgr.appPG.Query(ctx, `SELECT id FROM public.terminals`)
	if uErr != nil || len(unscopedRows.Rows) != 0 {
		t.Fatalf("CRITICAL (#3): unscoped iot_app query returned %d rows (err=%v), expected 0 under FORCE RLS!", len(unscopedRows.Rows), uErr)
	}

	rawA, err := mgr.ListLedger(ctx, "operator_site_a", "terminals")
	if err != nil {
		t.Fatalf("ListLedger(operator_site_a): %v", err)
	}
	if n := len(rawA.([]TerminalLedger)); n != 7 {
		t.Fatalf("expected 7 terminals for group A, got %d", n)
	}
	for _, tl := range rawA.([]TerminalLedger) {
		if tl.SiteGroup != "SITE_GROUP_A" {
			t.Fatalf("RLS leak: operator_site_a saw terminal %s in %s", tl.DeviceAddr, tl.SiteGroup)
		}
	}

	rawB, err := mgr.ListLedger(ctx, "operator_site_b", "terminals")
	if err != nil {
		t.Fatalf("ListLedger(operator_site_b): %v", err)
	}
	if n := len(rawB.([]TerminalLedger)); n != 3 {
		t.Fatalf("expected 3 terminals for group B, got %d", n)
	}
	for _, tl := range rawB.([]TerminalLedger) {
		if tl.SiteGroup != "SITE_GROUP_B" {
			t.Fatalf("RLS leak: operator_site_b saw terminal %s in %s", tl.DeviceAddr, tl.SiteGroup)
		}
	}

	// 3. Monotonic command_logs SQL upsert (#4): terminal status MUST NOT regress to pending!
	now := time.Now().UTC().Truncate(time.Microsecond)
	confTS := now.Add(5 * time.Millisecond)
	cmdUID := "cmd-sql-monotonic-test"
	if err := mgr.persistWALRecordToPG(ctx, WALRecord{
		RecordUID: cmdUID,
		Kind:      "command_log",
		QueuedAt:  confTS,
		CommandLog: &receipt.CommandLog{
			CommandUID:      cmdUID,
			DeviceAddr:      "0x0101",
			SiteID:          1,
			SessionID:       "sess-mono-1",
			ProtocolVersion: protocol.Version14Plus4N,
			CmdHex:          "0x0101",
			SeqID:           9,
			ActionLabel:     "monotonic test",
			PayloadJSON:     map[string]any{"pumpSwitch": 1, "targetPressure": 0.55},
			RawHex:          "AA 55",
			ReceiptStatus:   receipt.StatusAppliedConfirmed,
			ReceiptLabel:    receipt.LabelAppliedConfirmed,
			IssuedBy:        "admin",
			IssuedAt:        now,
			ConfirmedAt:     &confTS,
		},
	}); err != nil {
		t.Fatalf("insert confirmed command_log: %v", err)
	}
	// Late out-of-order pending write MUST be ignored by SQL WHERE clause!
	if err := mgr.persistWALRecordToPG(ctx, WALRecord{
		RecordUID: cmdUID,
		Kind:      "command_log",
		QueuedAt:  now,
		CommandLog: &receipt.CommandLog{
			CommandUID:      cmdUID,
			DeviceAddr:      "0x0101",
			SiteID:          1,
			SessionID:       "sess-mono-1",
			ProtocolVersion: protocol.Version14Plus4N,
			CmdHex:          "0x0101",
			SeqID:           9,
			ActionLabel:     "monotonic test",
			PayloadJSON:     map[string]any{"pumpSwitch": 1, "targetPressure": 0.55},
			RawHex:          "AA 55",
			ReceiptStatus:   receipt.StatusPending,
			ReceiptLabel:    receipt.LabelPending14N,
			IssuedBy:        "admin",
			IssuedAt:        now,
		},
	}); err != nil {
		t.Fatalf("late pending command_log upsert: %v", err)
	}
	chkCmd, cErr := mgr.ingestPG.Query(ctx, `SELECT receipt_status FROM public.command_logs WHERE command_uid = $1`, cmdUID)
	if cErr != nil || len(chkCmd.Rows) != 1 || derefStr(chkCmd.Rows[0][0]) != receipt.StatusAppliedConfirmed {
		t.Fatalf("CRITICAL (#4): command_logs regressed from applied_confirmed! rows=%+v err=%v", chkCmd.Rows, cErr)
	}

	// 4. Insert legacy 10+4N row with SQL NULL columns + idempotent duplicate test + uncapped CSV export
	testUID := "go-ephemeral-10n-null-idempotent"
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
		FlowRate:      nil,
		Voltage:       &volt,
		PumpRunning:   &pump,
		AlarmCode:     nil,
		Lon:           nil,
		Lat:           nil,
		Metrics:       map[string]any{"temperature": temp, "pressure": press, "voltage": volt, "pump_running": pump},
		TriggerReason: "periodic",
	}
	if err := mgr.insertTelemetryPG(ctx, row10N); err != nil {
		t.Fatalf("insertTelemetryPG 10+4N nullable row failed: %v", err)
	}
	if err := mgr.insertTelemetryPG(ctx, row10N); err != nil {
		t.Fatalf("duplicate record_uid insertTelemetryPG failed: %v", err)
	}

	qResA, err := mgr.ExecuteQuery(ctx, "operator_site_a", QueryRequest{TableName: "telemetry_records", Page: 1, PageSize: 5})
	if err != nil || qResA.Total == 0 {
		t.Fatalf("ExecuteQuery(operator_site_a): total=%d err=%v", qResA.Total, err)
	}
	csvBytes, _, err := mgr.ExportCSV(ctx, "operator_site_a", QueryRequest{TableName: "telemetry_records", Page: 1, PageSize: 2})
	if err != nil {
		t.Fatalf("ExportCSV(operator_site_a): %v", err)
	}
	csvLines := strings.Split(strings.TrimSpace(string(csvBytes)), "\n")
	if len(csvLines) != qResA.Total+1 {
		t.Fatalf("expected uncapped CSV export (%d lines) matching total=%d, got %d", qResA.Total+1, qResA.Total, len(csvLines))
	}

	// 5. Verify RunPartitionMaintenance via iot_migrator
	pmRes, err := mgr.RunPartitionMaintenance(ctx, 6, 180)
	if err != nil || !strings.Contains(pmRes.EnsuredResult, "checked=") {
		t.Fatalf("RunPartitionMaintenance failed: res=%+v err=%v", pmRes, err)
	}
	t.Run("NoCodeColumnAtomicRenameAndReject", func(t *testing.T) {
		testNoCodeColumnAtomicRename(t, ctx, mgr)
	})
	t.Run("ScopedRLSAndLegacyReadOnly", func(t *testing.T) {
		testScopedRLSAndLegacyReadOnly(t, ctx, mgr, ephemeralAdminPool)
	})
	t.Run("CommandReservationsAndAudit", func(t *testing.T) {
		testCommandReservationsAndAudit(t, ctx, mgr)
	})
}

func envStrOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
