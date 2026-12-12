package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"iot-gateway/internal/protocol"
	"iot-gateway/internal/storage"
)

func TestProductionRequiresIsolatedRoles(t *testing.T) {
	role := func(user string) storage.PGConfig {
		return storage.PGConfig{User: user, Password: randomKey(), Enabled: true}
	}
	cfg := storage.MultiRolePGConfigs{App: role("iot_app"), Ingest: role("iot_ingestor"), Migrator: role("iot_migrator")}
	secret := randomKey()
	if err := checkProduction(cfg, secret, ""); err != nil {
		t.Fatal(err)
	}
	if checkProduction(cfg, secret, "Admin@2026!") == nil || checkProduction(cfg, "", "") == nil {
		t.Fatal("example admin or missing key accepted")
	}
	cfg.App = cfg.Migrator
	if checkProduction(cfg, secret, "") == nil {
		t.Fatal("owner role used for application")
	}
}
func randomKey() string {
	var r [24]byte
	if _, err := rand.Read(r[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(r[:])
}

func loopback(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

// Only starts local child processes and never consumes a supplied database URL.
// Every run owns its random cluster, directories, credentials, ports and WAL.
func TestGatewayProcessPG16(t *testing.T) {
	if os.Getenv("IOT_TEST_GATEWAY_PG16") != "1" {
		t.Skip("enable local process test with IOT_TEST_GATEWAY_PG16=1 (PG16 tools on PATH)")
	}
	dir := t.TempDir()
	pgDir := filepath.Join(dir, "pg")
	pgAddr, httpAddr, ingress := loopback(t), loopback(t), loopback(t)
	_, port, _ := net.SplitHostPort(pgAddr)
	bin := filepath.Join(dir, "gateway")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %s", out)
	}
	var clean []string
	for _, name := range []string{"PATH", "SystemRoot", "ComSpec", "TEMP", "TMP", "USERPROFILE", "HOME", "LD_LIBRARY_PATH", "LANG", "SYSTEMDRIVE", "WINDIR", "PATHEXT"} {
		if val := os.Getenv(name); val != "" {
			clean = append(clean, name+"="+val)
		}
	}
	super, app, ingest, ddl, legacy, admin, operator := randomKey(), randomKey(), randomKey(), randomKey(), randomKey(), randomKey(), randomKey()
	pgenv := append(clean, "PGHOST=127.0.0.1", "PGPORT="+port, "PGUSER=postgres", "PGDATABASE=postgres", "PGPASSWORD="+super, "PGCLIENTENCODING=UTF8", "PGOPTIONS=-c client_min_messages=warning")
	run := func(stdin, program string, args ...string) string {
		t.Helper()
		cmd := exec.Command(program, args...)
		cmd.Env = pgenv
		if program == "pg_ctl" {
			// Windows: do not give the long-lived server inherited Go output pipes.
			if err := cmd.Run(); err != nil {
				t.Fatalf("%s failed: %v", program, err)
			}
			return ""
		}
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s failed: %v %s", program, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if !strings.Contains(run("", "initdb", "--version"), " 16.") {
		t.Fatal("requires PG16")
	}
	pwFile := filepath.Join(dir, "pw")
	if err := os.WriteFile(pwFile, []byte(super), 0600); err != nil {
		t.Fatal(err)
	}
	run("", "initdb", "-D", pgDir, "-U", "postgres", "--pwfile="+pwFile, "--locale=C", "--encoding=UTF8", "--auth=scram-sha-256")
	run("", "pg_ctl", "-D", pgDir, "-l", filepath.Join(dir, "pg.log"), "-o", "-h 127.0.0.1 -p "+port, "-w", "start")
	defer run("", "pg_ctl", "-D", pgDir, "-w", "-m", "fast", "stop")
	db := func(sql string) string { t.Helper(); return run(sql, "psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1") }
	init := fmt.Sprintf("\\set iot_app_pwd %s\n\\set iot_ingestor_pwd %s\n\\set iot_migrator_pwd %s\n\\set nocobase_pwd %s\n", app, ingest, ddl, legacy)
	for _, file := range []string{"00_roles", "01_schema", "02_partitions", "03_nocode_bridge", "04_seed_bootstrap"} {
		src, err := os.ReadFile(filepath.Join("..", "..", "..", "db", "init", file+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		db(init + string(src))
	}
	env := append(clean, "APP_ENV=production", "DB_NAME=postgres", "DB_HOST=127.0.0.1", "DB_PORT="+port, "DB_MIGRATOR_PASSWORD="+ddl, "DB_APP_PASSWORD="+app, "DB_INGEST_PASSWORD="+ingest, "SESSION_SECRET="+randomKey(), "BOOTSTRAP_ADMIN_PASSWORD="+admin, "HTTP_ADDR="+httpAddr, "INGRESS_ADDR="+ingress, "ALLOWED_CIDRS=127.0.0.1/32", "WAL_DIR="+dir)
	var gw *exec.Cmd
	var logs bytes.Buffer
	stop := func() {
		if gw != nil {
			_ = gw.Process.Kill()
			_ = gw.Wait()
			gw = nil
		}
	}
	defer func() {
		stop()
		if t.Failed() {
			t.Log(logs.String())
		}
	}()
	base := "http://" + httpAddr + "/api/v1/"
	client := http.Client{Timeout: 5 * time.Second}
	wait := func(label string, ok func() bool) {
		t.Helper()
		until := time.Now().Add(15 * time.Second)
		for time.Now().Before(until) {
			if ok() {
				return
			}
			time.Sleep(60 * time.Millisecond)
		}
		t.Fatal("timeout: " + label)
	}
	start := func() {
		gw = exec.Command(bin)
		gw.Dir = dir
		gw.Env = env
		gw.Stdout = &logs
		gw.Stderr = &logs
		if err := gw.Start(); err != nil {
			t.Fatal(err)
		}
		wait("production health", func() bool {
			resp, err := client.Get(base + "health")
			if err != nil {
				return false
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return resp.StatusCode == 200 && bytes.Contains(b, []byte(`"templatesReady":true`)) && bytes.Contains(b, []byte(`"authStoreReady":true`))
		})
	}
	type M = map[string]any
	api := func(actor, method, path string, payload any, status int) M {
		t.Helper()
		body, _ := json.Marshal(payload)
		req, _ := http.NewRequest(method, base+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+actor)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != status {
			t.Fatalf("%s %s: got %d, expected %d: %.420s", method, path, resp.StatusCode, status, b)
		}
		if path == "auth/login" && status == 200 && !strings.Contains(resp.Header.Get("Set-Cookie"), "Secure") {
			t.Fatal("missing secure cookie")
		}
		if path == "query/export" {
			return M{"csv": string(b)}
		}
		var v M
		if err = json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	login := func(user, password string) string {
		return api("", "POST", "auth/login", M{"account": user, "password": password}, 200)["token"].(string)
	}
	start()
	root := login("admin", admin)
	if db("SELECT count(*) FROM public.iot_sessions WHERE length(token_hash)=64") != "1" || db("SELECT token_hash FROM public.iot_sessions") == root {
		t.Fatal("session digest")
	}
	if api(root, "GET", "protocols", nil, 200)["total"] != float64(0) {
		t.Fatal("blank install loaded demo templates")
	}
	t.Log("PASS empty production bootstrap, login, secure cookie and persisted session digest")
	tpl := protocol.DefaultTemplates()[0]
	api(root, "POST", "protocols", tpl, 201)
	api(root, "POST", "ledgers/projects", M{"code": "project", "name": "验收"}, 201)
	for _, g := range []string{"GROUP_A", "GROUP_B", "GROUP_C"} {
		api(root, "POST", "ledgers/sites", M{"projectId": 1, "siteGroup": g, "code": g, "name": g}, 201)
	}
	grants := []M{{"siteGroup": "GROUP_A", "canControl": true, "canEditNocode": true, "canManageAssets": true}, {"siteGroup": "GROUP_B"}}
	api(root, "POST", "auth/users", M{"account": "inspector", "role": "site_operator", "password": operator, "scopes": grants}, 201)
	actor := login("inspector", operator)
	page := M{"siteGroup": "GROUP_A", "layoutKey": "test", "mode": "grid", "configJson": M{"background": "A"}}
	api(actor, "POST", "layouts", page, 200)
	page["siteGroup"] = "GROUP_B"
	page["configJson"] = M{"background": "B"}
	api(actor, "POST", "layouts", page, 403)
	api(root, "POST", "layouts", page, 200)
	page["siteGroup"] = "GROUP_C"
	page["configJson"] = M{"background": "C"}
	api(root, "POST", "layouts", page, 200)
	if api(actor, "GET", "layouts", nil, 200)["total"] != float64(2) {
		t.Fatal("layout scope")
	}
	api(actor, "PUT", "protocols/"+tpl.ID, tpl, 403)
	api(actor, "POST", "layouts", M{"siteGroup": "GROUP_A", "configJson": M{"background": strings.Repeat("x", 2<<20)}}, 413)
	t.Log("PASS scoped layouts/backgrounds, 2 MiB bound, shared template edit denied")
	api(root, "POST", "nocode/tables", M{"tableName": "biz_readings", "displayName": "读数", "columns": []M{{"colKey": "value_old", "dataType": "number"}, {"colKey": "taken", "dataType": "number"}, {"colKey": "sample_time", "dataType": "timestamp"}}}, 201)
	mapping := M{"templateId": tpl.ID, "cmdHex": "0x0001", "fieldKey": "temperature", "targetTable": "biz_readings", "targetColumn": "value_old"}
	api(actor, "POST", "mappings", mapping, 403)
	api(root, "POST", "mappings", mapping, 201)
	mapping["targetColumn"] = "sample_time"
	api(root, "POST", "mappings", mapping, 400)
	term := func(id int) M {
		return M{"siteId": id, "projectId": 1, "name": fmt.Sprint("test-", id), "deviceAddr": fmt.Sprintf("0x%04X", id), "templateId": tpl.ID, "protocolVersion": tpl.VersionType, "commMode": "low_freq_short_conn", "reportIntervalSec": 900, "maxMissedReports": 2, "graceSec": 180}
	}
	report := func(id int) net.Conn {
		t.Helper()
		frame, err := protocol.EncodeFrame(tpl, uint16(id), protocol.CmdTelemetryReport14, 1, []float64{24.6, 0.42, 128.5, 380.2, 1, 0, 120.1551, 30.2741})
		if err != nil {
			t.Fatal(err)
		}
		if id == 1 {
			preview := api(root, "POST", "protocols/preview", M{"templateId": tpl.ID, "rawHex": hex.EncodeToString(frame)}, 200)
			if preview["valid"] != true || len(preview["frames"].([]any)) != 1 || len(preview["fields"].([]any)) != 8 {
				t.Fatal("empty protocol preview")
			}
		}
		c, err := net.DialTimeout("tcp", ingress, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = c.Write(frame); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	snapshots := func(who string) []any { return api(who, "GET", "realtime/snapshots", nil, 200)["terminals"].([]any) }
	first := report(1)
	wait("pending claim", func() bool {
		xs := snapshots(root)
		return len(xs) == 1 && xs[0].(M)["claimStatus"] == "pending_claim" && xs[0].(M)["id"] == float64(1)
	})
	if len(snapshots(actor)) != 0 || db("SELECT count(*) FROM telemetry_records") != "0" {
		t.Fatal("unclaimed data escaped")
	}
	api(actor, "POST", "ledgers/terminals/1/claim", term(1), 403)
	api(root, "POST", "ledgers/terminals/1/claim", term(1), 200)
	first.Close()
	for id := 2; id <= 3; id++ {
		api(root, "POST", "ledgers/terminals", term(id), 201)
		report(id)
	}
	api(actor, "PUT", "ledgers/terminals/2", term(2), 403)
	online := func() bool {
		xs := snapshots(actor)
		if len(xs) != 2 {
			return false
		}
		for _, item := range xs {
			v := item.(M)
			if v["deviceAddr"] == "0x0001" && v["downlinkSessionAvailable"] == true {
				return true
			}
		}
		return false
	}
	board := report(1)
	wait("route", online)
	wait("scoped history", func() bool { return db("SELECT count(*) FROM telemetry_records") == "3" })
	history := api(actor, "POST", "query/execute", M{"tableName": "telemetry_records"}, 200)
	if history["total"] != float64(2) {
		t.Fatalf("expected 2 scoped history rows; total=%v", history["total"])
	}
	csv := api(actor, "POST", "query/export", M{"tableName": "telemetry_records"}, 200)["csv"].(string)
	if !strings.Contains(csv, "0x0001") || !strings.Contains(csv, "0x0002") || strings.Contains(csv, "0x0003") {
		t.Fatal("bad CSV scope")
	}
	t.Log("PASS preview, pending isolation, explicit claim, A+B snapshots/history/CSV, C hidden")
	wait("mapped rows", func() bool { return db("SELECT count(*) FROM biz_readings WHERE value_old IS NOT NULL") == "3" })
	api(root, "PATCH", "nocode/tables/biz_readings/columns/value_old", M{"newColKey": "value_new"}, 200)
	api(root, "PATCH", "nocode/tables/biz_readings/columns/value_new", M{"newColKey": "taken"}, 409)
	if db("SELECT count(*) FROM biz_readings WHERE value_new IS NOT NULL AND metrics ? 'value_new'") != "3" {
		t.Fatal("rename rollback")
	}
	if !strings.Contains(api(actor, "POST", "query/export", M{"tableName": "biz_readings"}, 200)["csv"].(string), "value_new") {
		t.Fatal("renamed CSV")
	}
	t.Log("PASS typed mapping rejection, HTTP 200 rename and 409 conflict preserves 3 rows and CSV")
	req := M{"commandUid": "once", "deviceAddr": "0x0001", "cmdHex": "0x0101", "templateId": tpl.ID, "templateRevision": 1, "slotValues": []any{0, 0.61}, "waitForReceipt": false}
	send := func(status int) M { return api(actor, "POST", "commands/send", req, status) }
	req["deviceAddr"] = "0x0002"
	send(403)
	req["deviceAddr"] = "0x0001"
	req["slotValues"] = []any{nil, 0.61}
	send(400)
	req["slotValues"] = []any{0, 0.61}
	req["templateRevision"] = 2
	send(409)
	noBytes := func(conn net.Conn) {
		t.Helper()
		conn.SetReadDeadline(time.Now().Add(180 * time.Millisecond))
		var b [1]byte
		n, e := conn.Read(b[:])
		if ne, ok := e.(net.Error); n != 0 || !ok || !ne.Timeout() {
			t.Fatalf("expected 0 bytes on live stream; got %d: %v", n, e)
		}
	}
	noBytes(board)
	req["templateRevision"] = 1
	send(202)
	board.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(board, make([]byte, 22)); err != nil {
		t.Fatal(err)
	}
	stop()
	start()
	api(root, "GET", "auth/me", nil, 200)
	board = report(1)
	wait("reconnect", online)
	result := send(200)
	if result["receiptStatus"] != "session_disconnected" {
		t.Fatalf("replay outcome: %v", result["receiptStatus"])
	}
	req["slotValues"] = []any{1, 0.61}
	if send(409)["code"] != "IDEMPOTENCY_KEY_CONFLICT" {
		t.Fatal("UID conflict")
	}
	noBytes(board)
	t.Log("PASS 22 bytes once, abrupt gateway process kill before receipt, session restored, replay unknown, changed params conflict, 0 further bytes")
	board.Close()
	wait("sleeping", func() bool {
		for _, item := range snapshots(actor) {
			v := item.(M)
			if v["deviceAddr"] == "0x0001" && v["onlineStatus"] == "sleeping" {
				last, _ := time.Parse(time.RFC3339, v["lastRegularAt"].(string))
				due, _ := time.Parse(time.RFC3339, v["offlineDeadlineAt"].(string))
				return v["downlinkSessionAvailable"] == false && due.Sub(last) == 48*time.Minute
			}
		}
		return false
	})
	req["commandUid"] = "sleep"
	send(409)
	api(root, "PUT", "protocols/"+tpl.ID, tpl, 200)
	api(root, "PUT", "protocols/"+tpl.ID, tpl, 409)
	board = report(1)
	wait("route after edit", online)
	req["commandUid"] = "revision-test"
	if send(409)["code"] != "TEMPLATE_STALE" {
		t.Fatal("expected stale template")
	}
	api(root, "PUT", "protocols/"+tpl.ID, M{"revision": 2, "isActive": false}, 200)
	req["templateRevision"] = 3
	if send(409)["code"] != "TEMPLATE_STALE" {
		t.Fatal("expected disabled template")
	}
	noBytes(board)
	t.Log("PASS stale and disabled template after portal refresh: 0 bytes")
	api(root, "PATCH", "auth/users/inspector", M{"scopes": []M{{"siteGroup": "GROUP_B"}}}, 200)
	api(actor, "GET", "auth/me", nil, 401)
	t.Log("PASS planned sleep 48m, no downlink, template CAS, durable user revocation")
	stop()
	if db("UPDATE iot_users SET password_hash='LOCKED_REQUIRE_RESET',is_active=false WHERE account='admin' RETURNING 1") != "1" {
		t.Fatal("lock fixture")
	}
	reset := exec.Command(bin, "-reset-admin")
	reset.Dir = dir
	reset.Env = env
	changed := randomKey()
	reset.Stdin = strings.NewReader(changed + "\n")
	if out, err := reset.CombinedOutput(); err != nil {
		t.Fatalf("recovery: %v %s", err, out)
	}
	start()
	api(root, "GET", "auth/me", nil, 401)
	login("admin", changed)
	t.Log("PASS locked administrator recovery via local CLI, old session rejected")
}
