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

	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
	"iot-gateway/internal/snapshot"
	"iot-gateway/internal/storage"
	"iot-gateway/internal/transport"
)

func buildTestAPIServer(t *testing.T) (*Server, *storage.Manager) {
	t.Helper()
	reg := protocol.NewDefaultRegistry()
	hub := snapshot.NewHub(30 * time.Second)
	walPath := filepath.Join(t.TempDir(), "wal_buffer.jsonl")

	store, err := storage.NewManager(storage.ManagerConfig{
		PGConfig: storage.PGConfig{Enabled: false},
		WALPath:  walPath,
		Registry: reg,
		Hub:      hub,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	guard, _ := transport.NewSecurityGuard(transport.DefaultAllowedCIDRs, "")
	rcpt := receipt.NewEngine(receipt.Config{
		Registry:       reg,
		DefaultTimeout: 100 * time.Millisecond,
		LookupTerminal: func(deviceAddr string) receipt.TerminalInfo {
			if snap, ok := hub.GetTerminal(deviceAddr); ok {
				return receipt.TerminalInfo{
					Exists:          true,
					Online:          snap.Online,
					ProtocolVersion: snap.ProtocolVersion,
					TemplateID:      snap.TemplateID,
				}
			}
			return receipt.TerminalInfo{Exists: false, Online: false}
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
		Registry:    reg,
		Hub:         hub,
		Storage:     store,
		Receipts:    rcpt,
		Guard:       guard,
	})
	return srv, store
}

func TestRESTContractSiteIsolationNoCodeExportAndOffline409(t *testing.T) {
	srv, _ := buildTestAPIServer(t)
	h := srv.Handler()

	// 1. Health endpoint
	reqHealth := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	recHealth := httptest.NewRecorder()
	h.ServeHTTP(recHealth, reqHealth)
	if recHealth.Code != http.StatusOK {
		t.Fatalf("health expected 200, got %d", recHealth.Code)
	}

	// 2. Two-account site data isolation (operator_site_a vs operator_site_b)
	reqSnapA := httptest.NewRequest(http.MethodGet, "/api/v1/realtime/snapshots", nil)
	reqSnapA.Header.Set("X-User-Account", "operator_site_a")
	recSnapA := httptest.NewRecorder()
	h.ServeHTTP(recSnapA, reqSnapA)
	if recSnapA.Code != http.StatusOK {
		t.Fatalf("snapshots site A got %d", recSnapA.Code)
	}
	var snapBodyA struct {
		AllowedSiteGroup string                      `json:"allowedSiteGroup"`
		Terminals        []snapshot.TerminalSnapshot `json:"terminals"`
	}
	_ = json.Unmarshal(recSnapA.Body.Bytes(), &snapBodyA)
	if snapBodyA.AllowedSiteGroup != snapshot.SiteGroupA || len(snapBodyA.Terminals) == 0 {
		t.Fatalf("unexpected site A response: %+v", snapBodyA)
	}
	for _, tm := range snapBodyA.Terminals {
		if tm.SiteGroup != snapshot.SiteGroupA {
			t.Fatalf("RBAC leak: operator_site_a saw terminal %s from %s", tm.DeviceAddr, tm.SiteGroup)
		}
	}

	// 3. Dynamic No-Code column edit + SQL injection identifier guard
	badColBody := bytes.NewBufferString(`{"colKey":"1bad; DROP TABLE terminals;--","displayName":"hack","dataType":"number"}`)
	reqBadCol := httptest.NewRequest(http.MethodPost, "/api/v1/nocode/tables/telemetry_records/columns", badColBody)
	recBadCol := httptest.NewRecorder()
	h.ServeHTTP(recBadCol, reqBadCol)
	if recBadCol.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting malicious SQL identifier, got %d", recBadCol.Code)
	}

	goodColBody := bytes.NewBufferString(`{"colKey":"turbidity","displayName":"原水浊度","dataType":"number","unit":"NTU","sourceFieldKey":"turbidity"}`)
	reqGoodCol := httptest.NewRequest(http.MethodPost, "/api/v1/nocode/tables/telemetry_records/columns", goodColBody)
	recGoodCol := httptest.NewRecorder()
	h.ServeHTTP(recGoodCol, reqGoodCol)
	if recGoodCol.Code != http.StatusCreated {
		t.Fatalf("expected 201 adding dynamic column turbidity, got %d: %s", recGoodCol.Code, recGoodCol.Body.String())
	}

	// 4. Same-criteria Query & UTF-8 BOM Excel CSV Export
	qPayload := `{"tableName":"telemetry_records","limit":50}`
	reqQueryB := httptest.NewRequest(http.MethodPost, "/api/v1/query/execute", strings.NewReader(qPayload))
	reqQueryB.Header.Set("X-User-Account", "operator_site_b")
	recQueryB := httptest.NewRecorder()
	h.ServeHTTP(recQueryB, reqQueryB)
	if recQueryB.Code != http.StatusOK {
		t.Fatalf("query execute expected 200, got %d", recQueryB.Code)
	}
	var qRes storage.QueryResponse
	_ = json.Unmarshal(recQueryB.Body.Bytes(), &qRes)
	if qRes.Total == 0 {
		t.Fatal("expected seeded historical rows for operator_site_b")
	}

	reqExportB := httptest.NewRequest(http.MethodPost, "/api/v1/query/export", strings.NewReader(qPayload))
	reqExportB.Header.Set("X-User-Account", "operator_site_b")
	recExportB := httptest.NewRecorder()
	h.ServeHTTP(recExportB, reqExportB)
	if recExportB.Code != http.StatusOK {
		t.Fatalf("query export expected 200, got %d", recExportB.Code)
	}
	csvBytes := recExportB.Body.Bytes()
	if len(csvBytes) < 4 || csvBytes[0] != 0xEF || csvBytes[1] != 0xBB || csvBytes[2] != 0xBF {
		t.Fatal("expected UTF-8 BOM (EF BB BF) prefix on CSV export for Excel compatibility")
	}
	if !strings.Contains(string(csvBytes), "原水浊度 [NTU] (turbidity)") {
		t.Fatal("expected newly added no-code column '原水浊度 [NTU] (turbidity)' in CSV export header")
	}

	// 5. Offline terminal control MUST return HTTP 409 TERMINAL_OFFLINE_BLIND_CONTROL_FORBIDDEN
	offlineCmd := `{"deviceAddr":"0004","actionLabel":"启泵","slotValues":[1,1]}`
	reqCmdOff := httptest.NewRequest(http.MethodPost, "/api/v1/commands/send", strings.NewReader(offlineCmd))
	reqCmdOff.Header.Set("X-User-Account", "operator_site_a")
	recCmdOff := httptest.NewRecorder()
	h.ServeHTTP(recCmdOff, reqCmdOff)
	if recCmdOff.Code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 for offline terminal 0004, got %d: %s", recCmdOff.Code, recCmdOff.Body.String())
	}
	if !strings.Contains(recCmdOff.Body.String(), receipt.ErrCodeOfflineBlindControl) {
		t.Fatalf("expected %s in 409 response: %s", receipt.ErrCodeOfflineBlindControl, recCmdOff.Body.String())
	}
}
