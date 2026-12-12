package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"iot-gateway/internal/protocol"
)

// This test never reads a DSN or an existing PostgreSQL data directory.
// It is opt-in because it starts and stops its own PostgreSQL 16 processes.
// Put the PostgreSQL 16 bin directory on PATH, set IOT_TEST_WAL_PG16=1,
// then run go test -count=1 -race -v ./internal/storage -run '^TestWALPrivatePG16Outage$'.
func TestWALPrivatePG16Outage(t *testing.T) {
	if os.Getenv("IOT_TEST_WAL_PG16") != "1" {
		t.Skip("set IOT_TEST_WAL_PG16=1 to run a private PostgreSQL 16 cluster")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	db := newPrivateWALCluster(t)
	db.start()
	db.initSchema()
	var managers []*Manager
	// Stop this cluster first to release any blocking LISTEN read on shutdown.
	defer func() {
		cancel()
		db.stop()
		for _, m := range managers {
			m.Close()
		}
	}()
	openManager := func(path string) *Manager {
		t.Helper()
		m, err := NewManager(ManagerConfig{PGConfigs: db.roles, WALPath: path})
		if err != nil {
			t.Fatal(err)
		}
		managers = append(managers, m)
		m.Start(ctx)
		if !m.PGEnabled() || !m.IsDBConnected() || !m.TemplatesReady() {
			t.Fatal("real PG16 gateway startup failed")
		}
		return m
	}
	walPath := filepath.Join(t.TempDir(), "wal.jsonl")
	m := openManager(walPath)
	tpl, ok := m.registry.GetStrict("wal-test")
	if !ok {
		t.Fatal("test protocol was not loaded from PostgreSQL")
	}
	_, err := m.CreateNoCodeTable(ctx, "biz_wal", "WAL", nil, []NoCodeColumn{{ColKey: "reading", DataType: "number"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.UpsertMapping(ctx, FieldMapping{TemplateID: tpl.ID, CmdHex: "0x0001", FieldKey: "temperature", TargetTable: "biz_wal", TargetColumn: "reading"})
	if err != nil {
		t.Fatal(err)
	}
	// Simulated spacing exceeds the default periodic policy. PG downtime,
	// connection loss and the watchdog recovery are real, not clock overrides.
	base := time.Now().UTC().Truncate(time.Second).Add(-40 * time.Second)
	values := []float64{18.25, 19.5, 21.75}
	ingest := func(index int) {
		t.Helper()
		raw, err := protocol.EncodeFrame(tpl, 0x0611, 1, uint16(index+1), []float64{values[index]})
		if err != nil {
			t.Fatal(err)
		}
		frame, _, err := protocol.DecodeExactFrame(tpl, raw)
		if err != nil {
			t.Fatal(err)
		}
		frame.ReceivedAt = base.Add(time.Duration(index) * 20 * time.Second)
		projected := m.ProjectMappedAliases(frame.TemplateID, frame.CmdHex, frame.Values)
		snap := m.hub.ApplyFrameIngest(frame, "tcp", "local-fixture", projected, nil, true)
		if snap.SiteID != 1 || snap.ID != 1 || snap.LatestMetrics["reading"] != values[index] {
			t.Fatalf("invalid fixture or mapping: %+v", snap)
		}
		m.ProcessTelemetryFrame(frame, snap)
	}
	wait := func(label string, done func() bool) {
		t.Helper()
		until := time.Now().Add(30 * time.Second)
		for !done() {
			if ctx.Err() != nil || time.Now().After(until) {
				t.Fatalf("timeout: %s, connected=%v, WAL=%+v, stats=%+v", label, m.IsDBConnected(), m.WALStats(), m.IngestStats())
			}
			time.Sleep(80 * time.Millisecond)
		}
	}
	wantUID := map[string]float64{}
	verify := func(label string, n int) {
		t.Helper()
		for _, item := range []struct{ table, col string }{{"telemetry_records", "temperature"}, {"biz_wal", "reading"}} {
			rows, err := m.ingestPG.Query(ctx, fmt.Sprintf(`SELECT record_uid,%[1]s,(metrics->>'%[1]s')::numeric,site_id,terminal_id,device_addr,EXTRACT(epoch FROM recorded_at)::bigint
          FROM public.%[2]s ORDER BY recorded_at`, item.col, item.table))
			if err != nil || len(rows.Rows) != n {
				t.Fatalf("%s %s: rows=%d want=%d err=%v", label, item.table, len(rows.Rows), n, err)
			}
			seen := map[string]bool{}
			for i, row := range rows.Rows {
				uid := derefStr(row[0])
				if uid == "" || seen[uid] || derefFloat(row[1]) != values[i] || derefFloat(row[2]) != values[i] || derefInt64(row[3]) != 1 || derefInt64(row[4]) != 1 || derefStr(row[5]) != "0x0611" || derefInt64(row[6]) != base.Unix()+20*int64(i) || (i > 0 && wantUID[item.table+"/"+uid] != values[i]) {
					t.Fatalf("%s %s record %d inconsistent with decoded sample or WAL, uid=%q", label, item.table, i, uid)
				}
				seen[uid] = true
			}
			t.Logf("%s %s rows=%d: column, JSON, time, terminal/site and UIDs match %v", label, item.table, n, values[:n])
		}
	}
	ingest(0)
	wait("first write to both physical tables", func() bool {
		rows, err := m.ingestPG.Query(ctx, "SELECT COUNT(*) FROM public.biz_wal")
		return err == nil && len(rows.Rows) == 1 && derefInt64(rows.Rows[0][0]) == 1 && m.IngestStats().PersistedRows == 1
	})
	verify("before stop", 1)
	db.stop()
	probe := NewPGPool(db.roles.Ingest)
	if err := probe.Ping(ctx); err == nil {
		probe.Close()
		t.Fatal("private database still reachable after stop")
	}
	probe.Close()
	t.Log("new PG connection failed as expected")
	// Exercise the first failed write while connections may still be pooled,
	// followed by a second write after the manager observed the outage.
	ingest(1)
	wait("gateway detects outage and fsyncs first sample", func() bool { return !m.IsDBConnected() && m.WALBufferedCount() == 2 })
	ingest(2)
	wait("second sample on disk", func() bool { return m.WALBufferedCount() == 4 })
	backup, err := os.ReadFile(walPath)
	if err != nil {
		t.Fatal(err)
	}
	var historyOnly bytes.Buffer
	var primary WALRecord
	for _, line := range bytes.Split(bytes.TrimSpace(backup), []byte("\n")) {
		var rec WALRecord
		if err := json.Unmarshal(line, &rec); err != nil || rec.Kind != "telemetry" || rec.Telemetry == nil || rec.RecordUID == "" || rec.RecordUID != rec.Telemetry.RecordUID {
			t.Fatalf("invalid WAL row: %v", err)
		}
		row := rec.Telemetry
		key := row.TableName + "/" + rec.RecordUID
		field := "temperature"
		if row.TableName == "biz_wal" {
			field = "reading"
		}
		v, ok := row.Metrics[field].(float64)
		if !ok || (v != values[1] && v != values[2]) {
			t.Fatalf("wrong buffered value in %s", key)
		}
		wantUID[key] = v
		if isPrimaryTelemetryRecord(rec) {
			if rec.Runtime == nil || bytes.Contains(line, []byte("local-fixture")) {
				t.Fatal("missing WAL runtime or embedded session")
			}
			primary = rec
		} else if rec.Runtime != nil {
			t.Fatal("duplicate runtime on secondary WAL entry")
		}
		// Reconstruct the prior JSONL contract without runtime checkpoints.
		rec.Runtime = nil
		if err := json.NewEncoder(&historyOnly).Encode(rec); err != nil {
			t.Fatal(err)
		}
	}
	if len(wantUID) != 4 || m.IngestStats().WALQueued != 2 {
		t.Fatalf("unexpected disk backlog: %v, stats=%+v", wantUID, m.IngestStats())
	}
	t.Logf("during outage: disk WAL contains %d distinct telemetry/target rows, %d bytes", len(wantUID), len(backup))
	db.start()
	// Use the production four-second DB watchdog, never call replay or
	// override the database status manually.
	wait("automatic watchdog replay", func() bool { return m.IsDBConnected() && m.WALBufferedCount() == 0 })
	verify("after automatic replay", 3)
	if live, ok := m.hub.GetTerminal("0x0611"); !ok || live.LatestMetrics["temperature"] != values[2] || live.LatestMetrics["reading"] != values[2] {
		t.Fatalf("reconnecting to PostgreSQL replaced the latest in-memory sample: %+v", live)
	}
	stats, wal := m.IngestStats(), m.WALStats()
	if stats.TotalFramesReceived != 3 || stats.PersistedRows != 3 || stats.WALQueued != 0 || stats.FailedFrames != 0 || stats.ThrottledByPolicy != 0 ||
		wal.TotalReplayed != 4 || wal.DroppedEvicted != 0 || wal.QuarantinedCount != 0 || wal.WriteErrors != 0 {
		t.Fatalf("reconciliation failed: %+v %+v", stats, wal)
	}
	t.Logf("gateway counters: %+v, WAL replayed=%d, quarantine=%d, write errors=%d", stats, wal.TotalReplayed, wal.QuarantinedCount, wal.WriteErrors)
	if b, err := os.ReadFile(walPath); err != nil || len(b) != 0 {
		t.Fatalf("WAL on disk not drained: %d bytes, err=%v", len(b), err)
	}
	// Simulate a gateway restart after the DB commit but before the local
	// checkpoint: another manager receives a copy of the original WAL.
	old := filepath.Join(t.TempDir(), "old-checkpoint.jsonl")
	if err := os.WriteFile(old, backup, 0600); err != nil {
		t.Fatal(err)
	}
	restarted := openManager(old)
	if w := restarted.WALStats(); w.TotalReplayed != 4 || w.PendingCount != 0 || w.QuarantinedCount != 0 {
		t.Fatalf("startup replay failed: %+v", w)
	}
	verify("after duplicate startup replay", 3)
	latest, _ := restarted.hub.GetTerminal("0x0611")
	t.Logf("separate check: latest sample after cold start=%v, latest recorded history=%v", latest.LatestMetrics["temperature"], values[2])
	last := base.Add(40 * time.Second)
	if latest.LatestMetrics["temperature"] != values[2] || latest.LatestMetrics["reading"] != values[2] ||
		!latest.MetricCollectedAt["reading"].Equal(last) || latest.MetricCommands["temperature"] != "0x0001" ||
		latest.LastRegularAt == nil || !latest.LastRegularAt.Equal(last) || latest.LastCollectedAt == nil || !latest.LastCollectedAt.Equal(last) ||
		latest.DownlinkSessionAvailable || latest.ActiveSessionID != "" {
		t.Fatalf("stale metrics or phantom live route after restart: %+v", latest)
	}
	// Control: restore the ledger to its pre-outage value in this test DB,
	// and compare a historical-only WAL with a current checkpoint. Both
	// restore the same history, but only the latter carries proven sample ages.
	db.sql(`UPDATE public.terminals SET last_seen_at=(SELECT MIN(recorded_at) FROM public.telemetry_records),
	      last_regular_at=NULL,last_collected_at=NULL,metric_collected_at='{}',metric_commands='{}',
	      latest_metrics='{"temperature":18.25,"reading":18.25}' WHERE id=1;`)
	loadCheckpoint := func(data []byte) *Manager {
		t.Helper()
		path := filepath.Join(t.TempDir(), "copy.jsonl")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		loaded := openManager(path)
		if stats := loaded.WALStats(); stats.TotalReplayed != 4 || stats.PendingCount != 0 || stats.QuarantinedCount != 0 {
			t.Fatalf("checkpoint failure: %+v", stats)
		}
		return loaded
	}
	legacy, _ := loadCheckpoint(historyOnly.Bytes()).hub.GetTerminal("0x0611")
	if legacy.LatestMetrics["temperature"] != values[0] || legacy.LastCollectedAt != nil {
		t.Fatalf("legacy record invented a timestamp: %+v", legacy)
	}
	verify("old-format WAL control", 3)
	recovered := loadCheckpoint(backup)
	newer, _ := recovered.hub.GetTerminal("0x0611")
	if newer.LatestMetrics["temperature"] != values[2] || !newer.MetricCollectedAt["reading"].Equal(last) || newer.DownlinkSessionAvailable {
		t.Fatalf("cold replay failed: %+v", newer)
	}
	t.Logf("same pre-outage ledger: history-only WAL leaves %v, WAL with timestamps restores %v", legacy.LatestMetrics["temperature"], newer.LatestMetrics["temperature"])
	// Replay out of order or against a different site or template revision.
	for _, tc := range []string{"earlier", "wrong site", "different revision"} {
		row, r := *primary.Telemetry, *primary.Runtime
		row.RecordedAt = last.Add(time.Minute)
		r.Metrics = json.RawMessage(`{"temperature":-1}`)
		switch tc {
		case "earlier":
			row.RecordedAt = base
		case "wrong site":
			row.SiteID++
		case "different revision":
			r.Revision++
		}
		if err := recovered.restoreWALRuntime(ctx, &row, &r); err != nil {
			t.Fatal(err)
		}
		if got := db.sql("SELECT latest_metrics->>'temperature' FROM public.terminals WHERE id=1;"); got != "21.75" {
			t.Fatalf("%s replaced a valid reading with %s", tc, got)
		}
	}
	t.Log("old observations, different sites and changed revisions preserved the latest sample")
}

// All process-control paths are generated here. No user-supplied URL,
// service name, PGDATA or port can serve as a shutdown target.
type privateWALCluster struct {
	t                         *testing.T
	root, data, adminPassword string
	port                      int
	roles                     MultiRolePGConfigs
}

func newPrivateWALCluster(t *testing.T) *privateWALCluster {
	t.Helper()
	root := t.TempDir()
	db := &privateWALCluster{t: t, root: root, data: filepath.Join(root, "pgdata")}
	version := db.run("pg_ctl", "", "--version")
	if !strings.Contains(version, "(PostgreSQL) 16.") {
		t.Fatalf("requires PostgreSQL 16: %s", version)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	db.port = listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	db.adminPassword = walSecret()
	pwFile := filepath.Join(root, "admin.pw")
	if err := os.WriteFile(pwFile, []byte(db.adminPassword+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	db.run("initdb", "", "-D", db.data, "-U", "postgres", "--encoding=UTF8", "--locale=C", "--auth=scram-sha-256", "--pwfile="+pwFile)
	if err := os.Remove(pwFile); err != nil {
		t.Fatal(err)
	}
	conf := fmt.Sprintf("listen_addresses='127.0.0.1'\nport=%d\nunix_socket_directories=''\n", db.port)
	if err := os.WriteFile(filepath.Join(db.data, "postgresql.auto.conf"), []byte(conf), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := func(name string) PGConfig {
		return PGConfig{Enabled: true, Host: "127.0.0.1", Port: db.port, Database: "postgres", User: name, Password: walSecret(), SSLMode: "disable"}
	}
	db.roles = MultiRolePGConfigs{App: cfg("iot_app"), Ingest: cfg("iot_ingestor"), Migrator: cfg("iot_migrator")}
	t.Cleanup(db.stop)
	t.Logf("%s fresh temporary cluster on 127.0.0.1:%d, SCRAM, no demo seed", strings.TrimSpace(version), db.port)
	return db
}

func walSecret() string {
	var buf [24]byte
	rand.Read(buf[:])
	return hex.EncodeToString(buf[:])
}

func (db *privateWALCluster) run(binary, stdin string, args ...string) string {
	db.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	// Ignore all inherited libpq defaults, especially PGHOSTADDR and PGSERVICE.
	for _, e := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(e), "PG") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	if binary == "psql" {
		cmd.Env = append(cmd.Env, "PGPASSWORD="+db.adminPassword, "PGCLIENTENCODING=UTF8", "PGOPTIONS=-c client_min_messages=warning")
		cmd.Stdin = strings.NewReader(stdin)
	}
	// On Windows postgres can inherit pg_ctl's pipes. Do not wait for EOF
	// from the long-lived server: it writes to its private log instead.
	if binary == "pg_ctl" && args[len(args)-1] == "start" {
		if err := cmd.Run(); err != nil {
			db.t.Fatalf("private cluster startup failed: %v", err)
		}
		return ""
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		detail := string(output)
		for _, s := range []string{db.adminPassword, db.roles.App.Password, db.roles.Ingest.Password, db.roles.Migrator.Password} {
			if s != "" {
				detail = strings.ReplaceAll(detail, s, "[redacted]")
			}
		}
		db.t.Fatalf("private PG16: %s: %v\n%s", binary, err, detail)
	}
	return strings.TrimSpace(string(output))
}

func (db *privateWALCluster) sql(script string) string {
	return db.run("psql", script, "-X", "-qAt", "-w", "-v", "ON_ERROR_STOP=1", "-h", "127.0.0.1", "-p", strconv.Itoa(db.port), "-U", "postgres", "-d", "postgres", "-f", "-")
}

func (db *privateWALCluster) start() {
	db.t.Helper()
	db.run("pg_ctl", "", "-D", db.data, "-l", filepath.Join(db.root, "pg.log"), "-t", "25", "-w", "start")
	expected, err := os.Stat(db.data)
	if err != nil {
		db.t.Fatal(err)
	}
	actual, err := os.Stat(db.sql("SHOW data_directory;\n"))
	if err != nil || !os.SameFile(expected, actual) {
		db.t.Fatalf("unexpected PostgreSQL cluster: %v", err)
	}
	db.t.Logf("started verified private data directory, server %s", db.sql("SHOW server_version;\n"))
}

func (db *privateWALCluster) stop() {
	db.t.Helper()
	if _, err := os.Stat(filepath.Join(db.data, "postmaster.pid")); os.IsNotExist(err) {
		return
	}
	db.run("pg_ctl", "", "-D", db.data, "-t", "25", "-m", "fast", "-w", "stop")
	db.t.Log("stopped verified private cluster")
}

func (db *privateWALCluster) initSchema() {
	db.t.Helper()
	vars := fmt.Sprintf("\\set iot_migrator_pwd %s\n\\set iot_ingestor_pwd %s\n\\set iot_app_pwd %s\n\\set nocobase_pwd %s\n", db.roles.Migrator.Password, db.roles.Ingest.Password, db.roles.App.Password, walSecret())
	for _, file := range []string{"00_roles.sql", "01_schema.sql", "02_partitions.sql", "03_nocode_bridge.sql", "04_seed_bootstrap.sql"} {
		script, err := os.ReadFile(filepath.Join("..", "..", "..", "db", "init", file))
		if err != nil {
			db.t.Fatal(err)
		}
		db.sql(vars + strings.TrimPrefix(string(script), "\ufeff"))
		vars = ""
	}
	db.sql(`INSERT INTO public.projects(code,name) VALUES('WAL','fixture');
 INSERT INTO public.sites(project_id,code,name,site_group) VALUES (1,'WAL','fixture','SITE_WAL');
 INSERT INTO public.protocol_templates(id,name,version_type,commands) VALUES ('wal-test','WAL','14+4N',
 '[{"cmdHex":"0x0001","name":"report","direction":"uplink","expectedSlots":1,"slots":[{"slotIndex":0,"fieldKey":"temperature","dataType":"float32"}]}]');
 INSERT INTO public.terminals(device_addr,project_id,site_id,name,template_id) VALUES('0x0611',1,1,'fixture','wal-test');`)
}
