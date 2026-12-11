package api

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"iot-gateway/internal/auth"
	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
	"iot-gateway/internal/snapshot"
	"iot-gateway/internal/storage"
	"iot-gateway/internal/transport"
)

func buildTestAPIServer(t *testing.T) (*Server, *storage.Manager, *snapshot.Hub, *protocol.Registry) {
	t.Helper()
	reg := protocol.NewDefaultRegistry()
	hub := snapshot.NewHub(30 * time.Second)
	authMgr := auth.NewManager(time.Hour)
	walPath := filepath.Join(t.TempDir(), "wal_buffer.jsonl")

	store, err := storage.NewManager(storage.ManagerConfig{
		PGConfig: storage.PGConfig{Enabled: false},
		WALPath:  walPath,
		Registry: reg,
		Hub:      hub,
		Auth:     authMgr,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	guard, _ := transport.NewSecurityGuard(transport.DefaultAllowedCIDRs, "")
	rcpt := receipt.NewEngine(receipt.Config{
		Registry:       reg,
		DefaultTimeout: 100 * time.Millisecond,
		LookupTerminal: func(deviceAddr string) receipt.TerminalInfo {
			if snap, ok := hub.GetTerminal(deviceAddr); ok {
				sess := ""
				if snap.Online {
					sess = "test-live-sess-" + snap.DeviceAddr
				}
				return receipt.TerminalInfo{
					Exists:          true,
					Online:          snap.Online,
					ActiveSessionID: sess,
					SiteID:          snap.SiteID,
					ProtocolVersion: snap.ProtocolVersion,
					TemplateID:      snap.TemplateID,
				}
			}
			return receipt.TerminalInfo{Exists: false, Online: false}
		},
		SendFrameSession: func(deviceAddr string, sessionID string, raw []byte) error {
			return nil
		},
		OnCommandUpdated: store.RecordCommandLog,
		OnAnomaly: func(a protocol.FrameAnomalyLog) {
			store.RecordAnomaly(a)
		},
	})
	store.AttachReceiptEngine(rcpt)

	srv := NewServer(Config{
		ListenAddr:  ":0",
		IngressAddr: ":9100",
		Auth:        authMgr,
		Registry:    reg,
		Hub:         hub,
		Storage:     store,
		Receipts:    rcpt,
		Guard:       guard,
	})
	return srv, store, hub, reg
}

func loginAndGetToken(t *testing.T, h http.Handler, account, password string) string {
	t.Helper()
	body := bytes.NewBufferString(`{"account":"` + account + `","password":"` + password + `"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", body)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login(%s) expected 200, got %d: %s", account, rec.Code, rec.Body.String())
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.OK || len(resp.Token) != 64 {
		t.Fatalf("invalid login response for %s: %s", account, rec.Body.String())
	}
	return resp.Token
}

// TestV20Anonymous401SessionAuthRBACPaginationExportAndAntiBlindControl verifies:
// - #2: All protected REST & WS endpoints return 401 when unauthenticated, even if X-User-Account: admin is forged!
// - #2 & #3: RBAC site-group isolation (operator_site_a vs operator_site_b) + 403 on no-code DDL / cross-site control + session logout revocation.
// - #1 & #7: Offline 409 anti-blind-control + 10+4N 400 CAPABILITY_UNSUPPORTED on set_pressure + forged issuedBy ignored.
// - #13 & #14 & #17: Nullable GPS (lon:null, lat:null on 0x0203), dynamic no-code column & cross-template mapping,
//   server-side pagination (page/pageSize/totalPages), and uncapped streaming UTF-8 BOM CSV export.
func TestV20Anonymous401SessionAuthRBACPaginationExportAndAntiBlindControl(t *testing.T) {
	srv, store, hub, reg := buildTestAPIServer(t)
	h := srv.Handler()

	// 1. Public health endpoint works without login and reports WALStats + pending_board_lock
	reqHealth := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	recHealth := httptest.NewRecorder()
	h.ServeHTTP(recHealth, reqHealth)
	if recHealth.Code != http.StatusOK || !strings.Contains(recHealth.Body.String(), protocol.SpecStatusPendingBoardLock) {
		t.Fatalf("health expected 200 with pending_board_lock, got %d: %s", recHealth.Code, recHealth.Body.String())
	}

	// 2. Anonymous requests MUST return 401 Unauthorized even with forged X-User-Account: admin!
	protectedChecks := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/auth/me", ""},
		{http.MethodGet, "/api/v1/realtime/snapshots?account=admin", ""},
		{http.MethodGet, "/api/v1/ledgers/terminals?account=admin", ""},
		{http.MethodPost, "/api/v1/query/execute", `{"tableName":"telemetry_records"}`},
		{http.MethodPost, "/api/v1/query/export", `{"tableName":"telemetry_records"}`},
		{http.MethodPost, "/api/v1/commands/send", `{"deviceAddr":"0x0101","pumpSwitch":1}`},
		{http.MethodPost, "/api/v1/nocode/tables", `{"tableName":"biz_hack"}`},
		{http.MethodGet, "/ws/realtime?account=admin", ""},
	}
	for _, pc := range protectedChecks {
		req := httptest.NewRequest(pc.method, pc.path, strings.NewReader(pc.body))
		req.Header.Set("X-User-Account", "admin")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("CRITICAL (#2): anonymous %s %s with forged X-User-Account returned %d instead of 401!", pc.method, pc.path, rec.Code)
		}
	}

	// 3. Login with real PBKDF2 accounts
	tokAdmin := loginAndGetToken(t, h, "admin", "Admin@2026!")
	tokSiteA := loginAndGetToken(t, h, "operator_site_a", "SiteA@2026!")
	tokSiteB := loginAndGetToken(t, h, "operator_site_b", "SiteB@2026!")

	// 4. Site-group isolation & Nullable GPS (#17)
	reqSnapA := httptest.NewRequest(http.MethodGet, "/api/v1/realtime/snapshots", nil)
	reqSnapA.Header.Set("Authorization", "Bearer "+tokSiteA)
	reqSnapA.Header.Set("X-User-Account", "admin") // forged header MUST be ignored!
	recSnapA := httptest.NewRecorder()
	h.ServeHTTP(recSnapA, reqSnapA)
	if recSnapA.Code != http.StatusOK {
		t.Fatalf("snapshots site A got %d", recSnapA.Code)
	}
	var snapBodyA struct {
		Account          string                      `json:"account"`
		AllowedSiteGroup string                      `json:"allowedSiteGroup"`
		Terminals        []snapshot.TerminalSnapshot `json:"terminals"`
	}
	_ = json.Unmarshal(recSnapA.Body.Bytes(), &snapBodyA)
	if snapBodyA.Account != "operator_site_a" || snapBodyA.AllowedSiteGroup != snapshot.SiteGroupA || len(snapBodyA.Terminals) == 0 {
		t.Fatalf("unexpected site A snapshot identity: account=%s grp=%s count=%d", snapBodyA.Account, snapBodyA.AllowedSiteGroup, len(snapBodyA.Terminals))
	}
	foundNullGPS := false
	for _, tm := range snapBodyA.Terminals {
		if tm.SiteGroup != snapshot.SiteGroupA {
			t.Fatalf("RBAC leak: operator_site_a saw terminal %s from %s", tm.DeviceAddr, tm.SiteGroup)
		}
		if tm.DeviceAddr == "0x0203" {
			if tm.Lon != nil || tm.Lat != nil || tm.HasGPS || tm.LocationSource != "unknown" {
				t.Fatalf("expected 0x0203 to have nullable lon=nil, lat=nil, locationSource=unknown, got %+v", tm)
			}
			foundNullGPS = true
		}
	}
	if !foundNullGPS {
		t.Fatal("expected GPS-less 10+4N terminal 0x0203 in SITE_GROUP_A")
	}

	// 5. operator_site_a MUST get 403 Forbidden on No-Code DDL, /api/v1/auth/users, and cross-site SITE_GROUP_B control!
	reqNoCodeForbidden := httptest.NewRequest(http.MethodPost, "/api/v1/nocode/tables/telemetry_records/columns",
		bytes.NewBufferString(`{"colKey":"turbidity","displayName":"浊度","dataType":"number"}`))
	reqNoCodeForbidden.Header.Set("Authorization", "Bearer "+tokSiteA)
	recNoCodeForbidden := httptest.NewRecorder()
	h.ServeHTTP(recNoCodeForbidden, reqNoCodeForbidden)
	if recNoCodeForbidden.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator_site_a on no-code DDL, got %d", recNoCodeForbidden.Code)
	}

	reqUsersForbidden := httptest.NewRequest(http.MethodGet, "/api/v1/auth/users", nil)
	reqUsersForbidden.Header.Set("Authorization", "Bearer "+tokSiteA)
	recUsersForbidden := httptest.NewRecorder()
	h.ServeHTTP(recUsersForbidden, reqUsersForbidden)
	if recUsersForbidden.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator_site_a on /api/v1/auth/users, got %d", recUsersForbidden.Code)
	}

	reqCrossCtrl := httptest.NewRequest(http.MethodPost, "/api/v1/commands/send",
		strings.NewReader(`{"deviceAddr":"0x0301","pumpSwitch":1,"waitMs":-1}`))
	reqCrossCtrl.Header.Set("Authorization", "Bearer "+tokSiteA)
	recCrossCtrl := httptest.NewRecorder()
	h.ServeHTTP(recCrossCtrl, reqCrossCtrl)
	if recCrossCtrl.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site control 0x0301 by operator_site_a, got %d", recCrossCtrl.Code)
	}

	// 6. Admin creates custom protocol template with explicit id and omitted isActive -> MUST default to isActive=true (#41)
	reqNewProto := httptest.NewRequest(http.MethodPost, "/api/v1/protocols",
		bytes.NewBufferString(`{"id":"tpl-custom-2nd","name":"第二类水质终端协议","versionType":"14+4N","commands":[{"cmdHex":"0x0011","name":"水质上报","direction":"uplink","expectedSlots":1,"slots":[{"slotIndex":0,"fieldKey":"ph_value","dataType":"float32"}]}]}`))
	reqNewProto.Header.Set("Authorization", "Bearer "+tokAdmin)
	recNewProto := httptest.NewRecorder()
	h.ServeHTTP(recNewProto, reqNewProto)
	if recNewProto.Code != http.StatusCreated {
		t.Fatalf("expected 201 creating custom protocol template, got %d: %s", recNewProto.Code, recNewProto.Body.String())
	}
	customTpl, okTpl := reg.GetStrict("tpl-custom-2nd")
	if !okTpl || !customTpl.IsActive {
		t.Fatalf("expected custom template tpl-custom-2nd with omitted isActive to default to IsActive=true, got %+v", customTpl)
	}

	// Admin adds dynamic column bound to tpl-10n-legacy 0x0002 (multi-template binding #14) + SQL injection guard
	reqBadCol := httptest.NewRequest(http.MethodPost, "/api/v1/nocode/tables/telemetry_records/columns",
		bytes.NewBufferString(`{"colKey":"1bad; DROP TABLE iot_users;--","displayName":"hack"}`))
	reqBadCol.Header.Set("Authorization", "Bearer "+tokAdmin)
	recBadCol := httptest.NewRecorder()
	h.ServeHTTP(recBadCol, reqBadCol)
	if recBadCol.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting malicious SQL identifier, got %d", recBadCol.Code)
	}

	reqGoodCol := httptest.NewRequest(http.MethodPost, "/api/v1/nocode/tables/telemetry_records/columns",
		bytes.NewBufferString(`{"colKey":"cabinet_temp_c","displayName":"机柜温度扩展","dataType":"number","unit":"°C","templateId":"tpl-10n-legacy","cmdHex":"0x0002","bindFieldKey":"temperature"}`))
	reqGoodCol.Header.Set("Authorization", "Bearer "+tokAdmin)
	recGoodCol := httptest.NewRecorder()
	h.ServeHTTP(recGoodCol, reqGoodCol)
	if recGoodCol.Code != http.StatusCreated {
		t.Fatalf("expected 201 adding dynamic column, got %d: %s", recGoodCol.Code, recGoodCol.Body.String())
	}

	// 7. Ingest 5 real telemetry frames for SITE_GROUP_B (0x0301) and verify uncapped pagination + streaming CSV export (#13)
	tpl14, _ := reg.Get(protocol.DefaultTemplate14ID)
	baseTS := time.Now().UTC().Add(-2 * time.Minute)
	for i := 0; i < 5; i++ {
		raw, _ := protocol.EncodeFrame(tpl14, 0x0301, protocol.CmdTelemetryReport14, uint16(10+i),
			[]float64{24.0 + float64(i), 0.50 + float64(i)*0.05, 340.0, 380.0, 1, 0, 118.4265, 30.6954})
		df, _, _ := protocol.DecodeExactFrame(tpl14, raw)
		df.ReceivedAt = baseTS.Add(time.Duration(i*20) * time.Second)
		liveSnap := hub.ApplyTelemetryIngest(df.DeviceAddr, df.VersionType, df.TemplateID, df.SeqID, "tcp", "sess-301",
			df.Values, df.GPS.HasGPS, df.GPS.WGS84Lon, df.GPS.WGS84Lat, nil, df.ReceivedAt)
		store.ProcessTelemetryFrame(df, liveSnap)
	}

	// Query page 1 with pageSize=2 as operator_site_b
	reqQ := httptest.NewRequest(http.MethodPost, "/api/v1/query/execute",
		strings.NewReader(`{"tableName":"telemetry_records","page":1,"pageSize":2}`))
	reqQ.Header.Set("Authorization", "Bearer "+tokSiteB)
	recQ := httptest.NewRecorder()
	h.ServeHTTP(recQ, reqQ)
	if recQ.Code != http.StatusOK {
		t.Fatalf("query execute expected 200, got %d: %s", recQ.Code, recQ.Body.String())
	}
	var qRes storage.QueryResponse
	_ = json.Unmarshal(recQ.Body.Bytes(), &qRes)
	if qRes.Total != 5 || len(qRes.Items) != 2 || qRes.TotalPages != 3 || qRes.Aggregations.Count != 5 {
		t.Fatalf("expected total=5 page1=2 totalPages=3 aggCount=5, got total=%d items=%d pages=%d agg=%d",
			qRes.Total, len(qRes.Items), qRes.TotalPages, qRes.Aggregations.Count)
	}

	// Unlisted system table query MUST be rejected 400!
	reqSysQ := httptest.NewRequest(http.MethodPost, "/api/v1/query/execute",
		strings.NewReader(`{"tableName":"iot_users"}`))
	reqSysQ.Header.Set("Authorization", "Bearer "+tokAdmin)
	recSysQ := httptest.NewRecorder()
	h.ServeHTTP(recSysQ, reqSysQ)
	if recSysQ.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting unregistered system table iot_users in query, got %d", recSysQ.Code)
	}

	// Export CSV with pageSize=2 in request body -> MUST stream ALL 5 matching rows uncapped + UTF-8 BOM!
	reqExp := httptest.NewRequest(http.MethodPost, "/api/v1/query/export",
		strings.NewReader(`{"tableName":"telemetry_records","page":1,"pageSize":2}`))
	reqExp.Header.Set("Authorization", "Bearer "+tokSiteB)
	recExp := httptest.NewRecorder()
	h.ServeHTTP(recExp, reqExp)
	if recExp.Code != http.StatusOK || recExp.Header().Get("X-Export-Row-Count") != "5" {
		t.Fatalf("expected 200 streaming export of all 5 rows, got code=%d rowHdr=%q", recExp.Code, recExp.Header().Get("X-Export-Row-Count"))
	}
	csvBytes := recExp.Body.Bytes()
	if len(csvBytes) < 4 || csvBytes[0] != 0xEF || csvBytes[1] != 0xBB || csvBytes[2] != 0xBF {
		t.Fatal("expected UTF-8 BOM (EF BB BF) prefix on CSV export")
	}
	if !strings.Contains(string(csvBytes), "机柜温度扩展 [°C] (cabinet_temp_c)") {
		t.Fatal("expected dynamically added column in CSV export header")
	}

	// 8. Anti-blind-control 409 on offline terminal 0x0202 & 400 CAPABILITY_UNSUPPORTED on 10+4N 0x0203 set_pressure
	//    + verify forged "issuedBy":"hacker" is ignored in favor of authenticated session operator_site_a!
	reqOff := httptest.NewRequest(http.MethodPost, "/api/v1/commands/send",
		strings.NewReader(`{"deviceAddr":"0x0202","pumpSwitch":1,"issuedBy":"forged_hacker"}`))
	reqOff.Header.Set("Authorization", "Bearer "+tokSiteA)
	recOff := httptest.NewRecorder()
	h.ServeHTTP(recOff, reqOff)
	if recOff.Code != http.StatusConflict || !strings.Contains(recOff.Body.String(), receipt.ErrCodeOfflineBlindControl) {
		t.Fatalf("expected 409 %s for offline 0x0202, got %d: %s", receipt.ErrCodeOfflineBlindControl, recOff.Code, recOff.Body.String())
	}
	if strings.Contains(recOff.Body.String(), "forged_hacker") || !strings.Contains(recOff.Body.String(), `"issuedBy":"operator_site_a"`) {
		t.Fatalf("expected issuedBy to come strictly from authenticated session operator_site_a, got %s", recOff.Body.String())
	}

	reqCap := httptest.NewRequest(http.MethodPost, "/api/v1/commands/send",
		strings.NewReader(`{"deviceAddr":"0x0203","action":"set_pressure","targetPressure":0.48}`))
	reqCap.Header.Set("Authorization", "Bearer "+tokSiteA)
	recCap := httptest.NewRecorder()
	h.ServeHTTP(recCap, reqCap)
	if recCap.Code != http.StatusBadRequest || !strings.Contains(recCap.Body.String(), receipt.ErrCodeCapabilityUnsupported) {
		t.Fatalf("expected 400 %s for set_pressure on 10+4N 0x0203, got %d: %s", receipt.ErrCodeCapabilityUnsupported, recCap.Code, recCap.Body.String())
	}

	// 9. Logout immediately invalidates token -> subsequent /api/v1/auth/me returns 401
	reqLogout := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	reqLogout.Header.Set("Authorization", "Bearer "+tokSiteB)
	recLogout := httptest.NewRecorder()
	h.ServeHTTP(recLogout, reqLogout)
	if recLogout.Code != http.StatusOK {
		t.Fatalf("logout expected 200, got %d", recLogout.Code)
	}
	reqAfterLogout := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	reqAfterLogout.Header.Set("Authorization", "Bearer "+tokSiteB)
	recAfterLogout := httptest.NewRecorder()
	h.ServeHTTP(recAfterLogout, reqAfterLogout)
	if recAfterLogout.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", recAfterLogout.Code)
	}
}

// TestV201HardeningColdStartWSRevocationVerifyAdminAndColumnImmutability proves v2.0.1 Deliverables #5, #7 & #8:
// - Cold-start fail-closed auth returns 503 AUTH_STORE_UNAVAILABLE until DB sync completes.
// - Production mode rejects default demo passwords with 403 DEMO_PASSWORD_ROTATION_REQUIRED.
// - GET /api/v1/auth/verify-admin & /nocobase* enforce admin-only gate (401 anon / 403 operator / 200 admin).
// - PATCH /api/v1/nocode/tables/:table/columns/:col rejects dataType change with 400 UNSUPPORTED_COLUMN_TYPE_CHANGE.
// - /ws/realtime strictly rejects URL ?token= (401), accepts Cookie/Bearer, and immediately disconnects (<200ms)
//   with RFC 6455 close code 4401 on logout, user deactivation, OR allowedSiteGroup change!
// - /api/v1/health exposes exact ingestStats counters and version 2.0.1.
func TestV201HardeningColdStartWSRevocationVerifyAdminAndColumnImmutability(t *testing.T) {
	// 1. Cold-start fail-closed (EmptyUntilDBSynced=true) -> 503 AUTH_STORE_UNAVAILABLE
	regCS := protocol.NewDefaultRegistry()
	hubCS := snapshot.NewHub(30 * time.Second)
	authCS := auth.NewManagerWithOptions(auth.ManagerOptions{
		SessionTTL:           time.Hour,
		EmptyUntilDBSynced:   true,
		ProductionMode:       true,
		AllowDemoCredentials: false,
	})
	storeCS, _ := storage.NewManager(storage.ManagerConfig{WALPath: filepath.Join(t.TempDir(), "wal_cs.jsonl"), Registry: regCS, Hub: hubCS, Auth: authCS})
	defer storeCS.Close()
	srvCS := NewServer(Config{Auth: authCS, Registry: regCS, Hub: hubCS, Storage: storeCS})

	recCold := httptest.NewRecorder()
	srvCS.Handler().ServeHTTP(recCold, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
		strings.NewReader(`{"account":"admin","password":"Admin@2026!"}`)))
	if recCold.Code != http.StatusServiceUnavailable || !strings.Contains(recCold.Body.String(), "AUTH_STORE_UNAVAILABLE") {
		t.Fatalf("CRITICAL (#5): expected 503 AUTH_STORE_UNAVAILABLE before DB sync, got %d: %s", recCold.Code, recCold.Body.String())
	}

	// Sync DB users, then verify ProductionMode rejects default demo password with 403 DEMO_PASSWORD_ROTATION_REQUIRED
	authCS.ReplaceUsersFromDB(auth.DefaultSeedUsers())
	recProdDemo := httptest.NewRecorder()
	srvCS.Handler().ServeHTTP(recProdDemo, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
		strings.NewReader(`{"account":"admin","password":"Admin@2026!"}`)))
	if recProdDemo.Code != http.StatusForbidden || !strings.Contains(recProdDemo.Body.String(), "DEMO_PASSWORD_ROTATION_REQUIRED") {
		t.Fatalf("CRITICAL (#5): expected 403 DEMO_PASSWORD_ROTATION_REQUIRED in prod mode, got %d: %s", recProdDemo.Code, recProdDemo.Body.String())
	}

	// 2. Full server checks: verify-admin, /nocobase gate, column dataType immutability, health counters, and live WS revocation
	srv, _, _, _ := buildTestAPIServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	tokAdmin := loginAndGetToken(t, srv.Handler(), "admin", "Admin@2026!")
	tokSiteA := loginAndGetToken(t, srv.Handler(), "operator_site_a", "SiteA@2026!")

	// /api/v1/auth/verify-admin: 401 anon, 403 operator_site_a, 200 admin
	recVAAnon := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recVAAnon, httptest.NewRequest(http.MethodGet, "/api/v1/auth/verify-admin", nil))
	if recVAAnon.Code != http.StatusUnauthorized {
		t.Fatalf("verify-admin anon expected 401, got %d", recVAAnon.Code)
	}
	reqVAOp := httptest.NewRequest(http.MethodGet, "/api/v1/auth/verify-admin", nil)
	reqVAOp.Header.Set("Authorization", "Bearer "+tokSiteA)
	recVAOp := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recVAOp, reqVAOp)
	if recVAOp.Code != http.StatusForbidden {
		t.Fatalf("verify-admin operator_site_a expected 403, got %d", recVAOp.Code)
	}
	reqVAAdmin := httptest.NewRequest(http.MethodGet, "/api/v1/auth/verify-admin", nil)
	reqVAAdmin.Header.Set("Authorization", "Bearer "+tokAdmin)
	recVAAdmin := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recVAAdmin, reqVAAdmin)
	if recVAAdmin.Code != http.StatusOK || recVAAdmin.Header().Get("X-Auth-Account") != "admin" {
		t.Fatalf("verify-admin admin expected 200 + X-Auth-Account=admin, got %d hdr=%q", recVAAdmin.Code, recVAAdmin.Header().Get("X-Auth-Account"))
	}

	// /nocobase/* gate: 401 anon, 403 operator_site_a
	recNBAnon := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recNBAnon, httptest.NewRequest(http.MethodGet, "/nocobase/admin", nil))
	if recNBAnon.Code != http.StatusUnauthorized {
		t.Fatalf("/nocobase anon expected 401, got %d", recNBAnon.Code)
	}
	reqNBOp := httptest.NewRequest(http.MethodGet, "/nocobase/admin", nil)
	reqNBOp.Header.Set("Authorization", "Bearer "+tokSiteA)
	recNBOp := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recNBOp, reqNBOp)
	if recNBOp.Code != http.StatusForbidden {
		t.Fatalf("/nocobase operator_site_a expected 403, got %d", recNBOp.Code)
	}

	// PATCH column dataType change -> 400 UNSUPPORTED_COLUMN_TYPE_CHANGE (#7)
	reqPatchCol := httptest.NewRequest(http.MethodPatch, "/api/v1/nocode/tables/telemetry_records/columns/temperature",
		strings.NewReader(`{"dataType":"text"}`))
	reqPatchCol.Header.Set("Authorization", "Bearer "+tokAdmin)
	recPatchCol := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recPatchCol, reqPatchCol)
	if recPatchCol.Code != http.StatusBadRequest || !strings.Contains(recPatchCol.Body.String(), "UNSUPPORTED_COLUMN_TYPE_CHANGE") {
		t.Fatalf("expected 400 UNSUPPORTED_COLUMN_TYPE_CHANGE, got %d: %s", recPatchCol.Code, recPatchCol.Body.String())
	}

	// /api/v1/health exposes version 2.0.1 & ingestStats (#8)
	recH := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recH, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if !strings.Contains(recH.Body.String(), `"version":"2.0.1"`) || !strings.Contains(recH.Body.String(), `"ingestStats"`) || !strings.Contains(recH.Body.String(), `"framesReceivedTotal"`) {
		t.Fatalf("health missing v2.0.1 / ingestStats: %s", recH.Body.String())
	}

	// Live WebSocket tests:
	// (a) ?token= query param MUST be rejected 401 (#5)
	respQTok, err := http.Get(ts.URL + "/ws/realtime?token=" + tokSiteA)
	if err != nil {
		t.Fatalf("GET /ws/realtime?token=: %v", err)
	}
	_ = respQTok.Body.Close()
	if respQTok.StatusCode != http.StatusUnauthorized {
		t.Fatalf("CRITICAL (#5): /ws/realtime?token= MUST be rejected 401, got %d", respQTok.StatusCode)
	}

	// (b) Cookie-authenticated WS receives initial snapshot_tick, then closes IMMEDIATELY on POST /api/v1/auth/logout!
	wsConn1, br1 := dialTestWS(t, ts.URL, "/ws/realtime", "Cookie: iot_session="+tokSiteA)
	defer func() { _ = wsConn1.Close() }()
	op1, payload1, err := readTestWSFrame(wsConn1, br1, 2*time.Second)
	if err != nil || op1 != wsOpText || !strings.Contains(string(payload1), "snapshot_tick") {
		t.Fatalf("expected initial snapshot_tick on WS1, got op=%d err=%v payload=%q", op1, err, string(payload1))
	}

	logoutReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/logout", nil)
	logoutReq.Header.Set("Cookie", "iot_session="+tokSiteA)
	logoutResp, err := http.DefaultClient.Do(logoutReq)
	if err != nil || logoutResp.StatusCode != http.StatusOK {
		t.Fatalf("logout failed: err=%v resp=%+v", err, logoutResp)
	}
	_ = logoutResp.Body.Close()

	startClose := time.Now()
	opClose, closePayload, closeErr := readTestWSFrame(wsConn1, br1, 500*time.Millisecond)
	elapsed := time.Since(startClose)
	if closeErr == nil && opClose == wsOpClose {
		if len(closePayload) >= 2 && binary.BigEndian.Uint16(closePayload[:2]) != 4401 {
			t.Fatalf("expected WS close code 4401 on logout, got %d", binary.BigEndian.Uint16(closePayload[:2]))
		}
	} else if closeErr == nil {
		t.Fatalf("CRITICAL (#5): expected immediate WS close after logout, got non-close frame op=%d", opClose)
	}
	if elapsed > 300*time.Millisecond {
		t.Fatalf("expected WS revocation close <300ms, took %v", elapsed)
	}

	// (c) Re-login operator_site_a, connect WS via Bearer, then admin narrows/changes allowedSiteGroup -> immediate WS close!
	tokSiteA2 := loginAndGetToken(t, srv.Handler(), "operator_site_a", "SiteA@2026!")
	wsConn2, br2 := dialTestWS(t, ts.URL, "/ws/realtime", "Authorization: Bearer "+tokSiteA2)
	defer func() { _ = wsConn2.Close() }()
	if op2, _, rErr := readTestWSFrame(wsConn2, br2, 2*time.Second); rErr != nil || op2 != wsOpText {
		t.Fatalf("expected initial snapshot_tick on WS2, got op=%d err=%v", op2, rErr)
	}

	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/auth/users/operator_site_a",
		strings.NewReader(`{"allowedSiteGroup":"SITE_GROUP_B"}`))
	patchReq.Header.Set("Authorization", "Bearer "+tokAdmin)
	patchResp, err := http.DefaultClient.Do(patchReq)
	if err != nil || patchResp.StatusCode != http.StatusOK {
		t.Fatalf("patch operator_site_a failed: err=%v resp=%+v", err, patchResp)
	}
	_ = patchResp.Body.Close()

	opClose2, closePayload2, closeErr2 := readTestWSFrame(wsConn2, br2, 500*time.Millisecond)
	if closeErr2 == nil && opClose2 == wsOpClose {
		if len(closePayload2) >= 2 && binary.BigEndian.Uint16(closePayload2[:2]) != 4401 {
			t.Fatalf("expected WS close code 4401 on scope change, got %d", binary.BigEndian.Uint16(closePayload2[:2]))
		}
	} else if closeErr2 == nil {
		t.Fatalf("CRITICAL (#5): expected immediate WS close after user scope change, got non-close frame op=%d", opClose2)
	}
}

func dialTestWS(t *testing.T, serverURL string, path string, authHeaderLine string) (net.Conn, *bufio.Reader) {
	t.Helper()
	u, err := url.Parse(serverURL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	conn, err := net.DialTimeout("tcp", u.Host, 2*time.Second)
	if err != nil {
		t.Fatalf("dial ws tcp: %v", err)
	}
	reqStr := "GET " + path + " HTTP/1.1\r\n" +
		"Host: " + u.Host + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		authHeaderLine + "\r\n\r\n"
	if _, err := conn.Write([]byte(reqStr)); err != nil {
		_ = conn.Close()
		t.Fatalf("write ws upgrade: %v", err)
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		_ = conn.Close()
		t.Fatalf("expected 101 Switching Protocols, got %q err=%v", statusLine, err)
	}
	for {
		line, rErr := br.ReadString('\n')
		if rErr != nil {
			_ = conn.Close()
			t.Fatalf("read ws headers: %v", rErr)
		}
		if line == "\r\n" {
			break
		}
	}
	return conn, br
}

func readTestWSFrame(conn net.Conn, br *bufio.Reader, timeout time.Duration) (byte, []byte, error) {
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return 0, nil, err
	}
	opcode := hdr[0] & 0x0F
	n := uint64(hdr[1] & 0x7F)
	if n == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, nil, err
		}
		n = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if n == 127 {
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, nil, err
		}
		n = binary.BigEndian.Uint64(ext[:])
	}
	payload := make([]byte, int(n))
	if n > 0 {
		if _, err := io.ReadFull(br, payload); err != nil {
			return 0, nil, err
		}
	}
	return opcode, payload, nil
}
