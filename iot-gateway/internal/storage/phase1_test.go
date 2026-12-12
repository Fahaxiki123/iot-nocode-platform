package storage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"iot-gateway/internal/auth"
	"iot-gateway/internal/protocol"
	"path/filepath"
)

// Called before optional seed data is loaded, exclusively inside the disposable
// database created by TestLivePostgreSQL16EphemeralDBMultiRoleRLSAndHardening.
func testEmptyBootstrapAndRecovery(t *testing.T, ctx context.Context, cfg PGConfig) {
	if !strings.HasPrefix(cfg.Database, "iot_platform_gotest_") {
		t.Fatal("bootstrap test needs a dedicated ephemeral database")
	}
	a := auth.NewManagerWithOptions(auth.ManagerOptions{
		SessionTTL: time.Hour, EmptyUntilDBSynced: true, ProductionMode: true,
	})
	m, err := NewManager(ManagerConfig{PGConfig: cfg, Auth: a, WALPath: filepath.Join(t.TempDir(), "bootstrap.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	a.SetSessionStore(m, "temporary-unique-session-key-for-local-test")
	if err := m.BootstrapAdmin(ctx, "", false); err == nil {
		t.Fatal("empty first password accepted")
	}
	const first = "TestOnly-first-credential-777"
	const recovery = "TestOnly-restored-credential-888"
	if err := m.BootstrapAdmin(ctx, first, false); err != nil {
		t.Fatal(err)
	}
	if err := m.BootstrapAdmin(ctx, recovery, false); err != nil {
		t.Fatal(err)
	}
	if err := m.SyncAuthUsersFromPG(ctx); err != nil {
		t.Fatal(err)
	}
	session, err := a.Login("admin", first)
	if err != nil || !auth.IsAdmin(session.User) {
		t.Fatalf("first admin login failed: %v", err)
	}
	if _, err := m.ddlPG.Exec(ctx, "UPDATE public.iot_users SET is_active=false WHERE account='admin'"); err != nil {
		t.Fatal(err)
	}
	rows, err := m.ddlPG.Query(ctx, "SELECT COUNT(*) FROM public.iot_sessions")
	if err != nil || len(rows.Rows) != 1 || derefInt64(rows.Rows[0][0]) != 0 {
		t.Fatalf("locked administrator retained a session: %v", err)
	}
	if err := m.BootstrapAdmin(ctx, recovery, true); err != nil {
		t.Fatal(err)
	}
	if err := m.SyncAuthUsersFromPG(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Login("admin", recovery); err != nil {
		t.Fatalf("recovered administrator did not log in: %v", err)
	}
	if _, err := m.ddlPG.Exec(ctx, "DELETE FROM public.iot_users WHERE account='admin'"); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyPartialEditPreservesOtherRules(t *testing.T) {
	p := DefaultStoragePolicy()
	p.Mode = PolicyHighFreq
	p.HighFreqIntervalMs = 600
	p.AlarmImmediate = false
	p.WALEnabled = false
	p.OnChangeEnabled = false
	p.DeltaThresholds["height"] = 0.125
	if err := json.Unmarshal([]byte(`{"retentionDays":93}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.RetentionDays != 93 || p.Mode != PolicyHighFreq || p.HighFreqIntervalMs != 600 || p.AlarmImmediate || p.WALEnabled || p.OnChangeEnabled || p.DeltaThresholds["height"] != 0.125 {
		t.Fatalf("partial edit overwrote another rule: %+v", p)
	}
	if err := json.Unmarshal([]byte(`{"deltaThresholds":{}}`), &p); err != nil || len(p.DeltaThresholds) != 0 {
		t.Fatalf("explicitly clearing a rule failed: %+v, %v", p, err)
	}
}

func testNoCodeColumnAtomicRename(t *testing.T, ctx context.Context, m *Manager) {
	const table = "biz_test_rename"
	const from = "rh_value"
	const to = "relative_humidity"
	bind := FieldMapping{TemplateID: protocol.DefaultTemplate14ID, CmdHex: "0x0001", FieldKey: "temperature", TargetTable: table, TargetColumn: from}
	_, err := m.CreateNoCodeTable(ctx, table, "Rename", nil, []NoCodeColumn{
		{ColKey: from, DataType: "number"}, {ColKey: "occupied", DataType: "number"}, {ColKey: "logged_at", DataType: "timestamp"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.UpsertMapping(ctx, bind); err != nil {
		t.Fatalf("valid mapping: %v", err)
	}
	invalid := bind
	invalid.TargetColumn = "logged_at"
	if _, err = m.UpsertMapping(ctx, invalid); !errors.Is(err, ErrInvalidIdentifier) {
		t.Fatalf("numeric to timestamp accepted: %v", err)
	}
	if _, err = m.AddNoCodeColumn(ctx, table, NoCodeColumn{ColKey: "bad_time", DataType: "timestamp"}, &bind); !errors.Is(err, ErrInvalidIdentifier) {
		t.Fatalf("inline mismatch was not rejected: %v", err)
	}
	if _, err = m.PatchNoCodeColumn(ctx, "telemetry_records", "temperature", "new_temp", nil, nil, nil, nil); !errors.Is(err, ErrInvalidIdentifier) {
		t.Fatalf("protected main column renamed: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	tbl, _ := m.GetNoCodeTable(table)
	row := TelemetryRow{TableName: table, DeviceAddr: "0x0101", TerminalID: 1, SiteID: 1, RecordUID: "first", RecordedAt: now, TriggerReason: "periodic", Metrics: map[string]any{from: 3.25}}
	row.ColumnIDs = targetColumnIDs(tbl, row.Metrics)
	if len(row.ColumnIDs) != 1 {
		t.Fatal("no stable column ID")
	}
	if err = m.insertTelemetryPG(ctx, row); err != nil {
		t.Fatal(err)
	}
	row.RecordUID = "second"
	row.RecordedAt = now.Add(time.Second)
	row.Metrics = map[string]any{from: 4.75}
	if err = m.wal.Append(WALRecord{Kind: "telemetry", Telemetry: &row, RecordUID: row.RecordUID}); err != nil {
		t.Fatal(err)
	}
	if _, err = m.PatchNoCodeColumn(ctx, table, from, to, nil, nil, nil, nil); err != nil {
		t.Fatalf("free target must succeed despite the ALTER event trigger: %v", err)
	}
	if err = m.syncNoCodeMetadataFromPG(ctx); err != nil {
		t.Fatal(err)
	}
	m.replayWAL(ctx)
	if m.wal.Count() != 0 || m.wal.Stats().QuarantinedCount != 0 {
		t.Fatalf("in-flight column rename: %+v", m.wal.Stats())
	}
	var pgErr *PGError
	if _, err = m.PatchNoCodeColumn(ctx, table, to, "occupied", nil, nil, nil, nil); !errors.As(err, &pgErr) || pgErr.Code != "42701" {
		t.Fatalf("expected a real conflict: %v", err)
	}
	if _, err = m.ddlPG.Exec(ctx, `SELECT public.nocode_rename_column('biz_test_rename','relative_humidity','occupied','collision','',2)`); !errors.As(err, &pgErr) || pgErr.Code != "42701" {
		t.Fatalf("database conflict failed: %v", err)
	}
	// Simulate failure after DDL and mapping UPDATE: metadata label exceeds VARCHAR(128).
	if _, err = m.PatchNoCodeColumn(ctx, table, to, "unused", ptrString(strings.Repeat("z", 150)), nil, nil, nil); !errors.As(err, &pgErr) || pgErr.Code != "22001" {
		t.Fatalf("late rollback was not tested: %v", err)
	}
	check, err := m.ingestPG.Query(ctx, `SELECT
   (SELECT COUNT(*) FROM public.nocode_columns WHERE table_name='biz_test_rename' AND col_key IN ('bad_time','rh_value','unused')),
   (SELECT COUNT(*) FROM public.field_mappings WHERE target_table='biz_test_rename' AND target_column='relative_humidity'),
   COUNT(*), AVG(relative_humidity), MAX((metrics->>'relative_humidity')::NUMERIC), COUNT(*) FILTER (WHERE metrics ? 'relative_humidity' AND NOT metrics ? 'rh_value') FROM public.biz_test_rename`)
	if err != nil || len(check.Rows) != 1 {
		t.Fatalf("physical verification: %+v %v", check, err)
	}
	r := check.Rows[0]
	if derefInt64(r[0]) != 0 || derefInt64(r[1]) != 1 || derefInt64(r[2]) != 2 || derefFloat(r[3]) != 4 || derefFloat(r[4]) != 4.75 || derefInt64(r[5]) != 2 {
		t.Fatalf("metadata, mapping, SQL or WAL diverged: %+v", check)
	}
	row.RecordUID = "rejected"
	row.Metrics = map[string]any{to: 68.5, "logged_at": "not-a-timestamp"}
	row.ColumnIDs = nil
	if err = m.insertTelemetryPG(ctx, row); err == nil || !IsPermanentDataError(err) {
		t.Fatalf("failed extension write silently succeeded: %v", err)
	}
	req := QueryRequest{TableName: table}
	res, err := m.ExecuteQuery(ctx, "admin", req)
	if err != nil || res.Total != 2 || res.Aggregations.Metrics[to].Avg != 4 || len(res.Rows) != 2 {
		t.Fatalf("unexpected aggregate: %+v err=%v", res, err)
	}
	csv, _, err := m.ExportCSV(ctx, "admin", req)
	if err != nil || !strings.Contains(string(csv), to) || !strings.Contains(string(csv), "3.25") || !strings.Contains(string(csv), "4.75") || strings.Contains(string(csv), "68.5") {
		t.Fatalf("CSV mismatch: %s err=%v", csv, err)
	}
	t.Logf("physical records=%d, average=%g; rename + queued replay + conflict + late rollback + rejects + CSV passed", res.Total, res.Aggregations.Metrics[to].Avg)
}

func ptrString(s string) *string { return &s }

func testScopedRLSAndLegacyReadOnly(t *testing.T, ctx context.Context, m *Manager, admin *PGPool) {
	_, err := m.ddlPG.Exec(ctx, `
  INSERT INTO public.iot_users(account,display_name,role,password_hash,is_active) VALUES
   ('multiscope','Test','operator','locked',TRUE),('hq_reader','HQ','viewer','locked',TRUE);
  INSERT INTO public.iot_site_permissions(account,role,allowed_site_group,can_control,can_manage_assets,can_edit_nocode) VALUES
   ('multiscope','operator','SITE_GROUP_A',TRUE,TRUE,TRUE),
   ('multiscope','operator','SITE_GROUP_B',FALSE,FALSE,FALSE),
   ('hq_reader','viewer','ALL',FALSE,FALSE,FALSE);
  INSERT INTO public.sites(project_id,code,name,site_group) VALUES(1,'TEST-C','third','SITE_GROUP_C');
  INSERT INTO public.terminals(device_addr,name,claim_status) VALUES('0x7777','pending','pending_claim');
  INSERT INTO public.ui_layouts(site_group,layout_key,title) VALUES ('SITE_GROUP_A','same','A'),('SITE_GROUP_B','same','B'),('SITE_GROUP_C','same','C');
  INSERT INTO public.frame_anomaly_logs(transport,reason,source_addr,raw_hex,site_id) VALUES ('tcp','bad_length','fixture','00',1),('tcp','bad_length','fixture','00',NULL);
 `)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		account, sql string
		want         int64
	}{
		{"multiscope", "SELECT COUNT(*) FROM public.sites", 3},
		{"multiscope", "SELECT COUNT(*) FROM public.ui_layouts WHERE layout_key='same'", 2},
		{"multiscope", "SELECT COUNT(*) FROM public.frame_anomaly_logs", 1},
		{"hq_reader", "SELECT COUNT(*) FROM public.sites", 4},
		{"hq_reader", "SELECT COUNT(*) FROM public.terminals WHERE claim_status='pending_claim'", 0},
		{"admin", "SELECT COUNT(*) FROM public.terminals WHERE claim_status='pending_claim'", 1},
		{"multiscope", "WITH changed AS (UPDATE public.ui_layouts SET title='changed' WHERE layout_key='same' RETURNING 1) SELECT COUNT(*) FROM changed", 1},
		{"multiscope", "WITH changed AS (UPDATE public.sites SET address='changed' RETURNING 1) SELECT COUNT(*) FROM changed", 2},
		{"hq_reader", "WITH changed AS (UPDATE public.sites SET address='changed' RETURNING 1) SELECT COUNT(*) FROM changed", 0},
	} {
		result, err := m.appPG.QueryAsAccount(ctx, tc.account, tc.sql)
		if err != nil || len(result.Rows) != 1 || derefInt64(result.Rows[0][0]) != tc.want {
			t.Fatalf("account=%s, query=%s expected=%d, got %+v, err=%v", tc.account, tc.sql, tc.want, result, err)
		}
	}
	if _, err = m.ddlPG.Exec(ctx, "SELECT * FROM public.ensure_telemetry_partitions(9)"); err != nil {
		t.Fatal(err)
	}
	rows, err := admin.Query(ctx, `SELECT count(*) FROM pg_class c WHERE c.relnamespace='public'::regnamespace AND c.relkind IN ('r','p')
   AND (c.relname IN ('terminals','sites','biz_water_quality','biz_test_rename','telemetry_records','telemetry_records_default') OR c.relname LIKE 'telemetry_records_y%')
   AND (NOT relrowsecurity OR NOT relforcerowsecurity OR NOT has_table_privilege('nocobase_user',c.oid,'SELECT') OR has_table_privilege('nocobase_user',c.oid,'INSERT,UPDATE,DELETE,TRUNCATE'))`)
	if err != nil || len(rows.Rows) != 1 || derefInt64(rows.Rows[0][0]) != 0 {
		t.Fatalf("legacy table access: %+v err=%v", rows, err)
	}
	rows, err = admin.Query(ctx, `SELECT count(*) FROM pg_proc p WHERE proname IN ('nocode_create_business_table','nocode_add_or_update_column','nocode_rename_column','ensure_telemetry_partitions','prune_expired_telemetry_partitions') AND has_function_privilege('nocobase_user',p.oid,'EXECUTE')`)
	if err != nil || len(rows.Rows) != 1 || derefInt64(rows.Rows[0][0]) != 0 {
		t.Fatalf("legacy function access: %+v err=%v", rows, err)
	}
}
