package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
