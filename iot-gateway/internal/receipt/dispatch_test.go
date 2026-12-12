package receipt

import (
	"encoding/json"
	"errors"
	"iot-gateway/internal/protocol"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func combo(uid string) SendCommandRequest {
	return SendCommandRequest{DeviceAddr: "0x0101", CommandUID: uid, TemplateID: protocol.DefaultTemplate14ID, TemplateRevision: 1, CmdHex: "0x0101", SlotValues: []float64{0, 0.61}, WaitMs: -1}
}

func assertErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	var ve *ParamValidationError
	if !errors.As(err, &ve) || ve.Code != code {
		t.Fatalf("expected %s, got %v", code, err)
	}
}

func TestOffsetUint32AndNullableInputs(t *testing.T) {
	eng, reg, packets := auditSetup("offset", protocol.Version14Plus4N)
	tpl := reg.Upsert(protocol.ProtocolTemplate{ID: "offset", IsActive: true, VersionType: protocol.Version14Plus4N, Commands: []protocol.CommandDef{
		{CmdHex: "0104", Direction: "downlink", Slots: []protocol.SlotDef{{FieldKey: "target_temp", DataType: "uint32", Offset: -40, Scale: 0.5}}},
	}})
	for _, raw := range []string{
		`{"slots":[{}]}`, `{"slots":[null]}`, `{"slots":[{"value":null}]}`, `{"slotValues":[null]}`,
		`{"expectedValue":1}`, `{"slotValues":[-40.1]}`, `{"slotValues":[-18.2]}`, `{"slotValues":[-41]}`,
		`{"slotValues":[-18],"slots":[{"value":1}]}`,
	} {
		var r SendCommandRequest
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			continue
		}
		r.DeviceAddr = "0101"
		r.WaitMs = -1
		if _, err := eng.IssueCommand(r, "op"); err == nil || len(*packets) != 0 {
			t.Fatalf("invalid command accepted %s %v", raw, err)
		}
	}
	for _, val := range []float64{-18, 0, -40} {
		encoded, _ := json.Marshal(map[string]any{"slots": []map[string]float64{{"value": val}}, "deviceAddr": "0101", "waitMs": -1})
		var req SendCommandRequest
		if err := json.Unmarshal(encoded, &req); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.IssueCommand(req, "op"); err != nil {
			t.Fatal(err)
		}
		f, _, err := protocol.DecodeExactFrame(tpl, (*packets)[len(*packets)-1])
		if err != nil || f.Fields[0].RawValue != (val+40)*2 || f.Values["target_temp"] != val {
			t.Errorf("wrong wire engineering value %+v, %v", f, err)
		}
	}
}

func TestConfirmOnlyDeclaredReadbacks(t *testing.T) {
	eng, reg, _ := auditSetup("custom", protocol.Version14Plus4N)
	tpl := reg.Upsert(protocol.ProtocolTemplate{ID: "custom", IsActive: true, VersionType: protocol.Version14Plus4N, Commands: []protocol.CommandDef{
		{CmdHex: "0104", Direction: "downlink", Slots: []protocol.SlotDef{{FieldKey: "enable", DataType: "uint32", ControlKind: "switch", AckFieldKey: "board_state"}}},
		{CmdHex: "8104", Direction: "receipt", Slots: []protocol.SlotDef{{FieldKey: "exec_code", DataType: "uint32"}, {FieldKey: "board_state", DataType: "uint32", Tolerance: 2}}},
	}})
	cmd, err := eng.IssueCommand(SendCommandRequest{DeviceAddr: "0101", SlotValues: []float64{1}, WaitMs: -1}, "op")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := protocol.EncodeFrame(tpl, 0x0101, 0x8104, cmd.SeqID, []float64{1, 0})
	ack, _, _ := protocol.DecodeExactFrame(tpl, raw)
	eng.OnIncomingFrame(ack, "A")
	if got := eng.GetCommand(cmd.CommandUID); got.ReceiptStatus != StatusReadbackMismatch {
		t.Fatalf("incorrect switch result: %+v", got)
	}
}

func TestDurableCommandReservationReplayAndFailure(t *testing.T) {
	init, _, _ := auditSetup(protocol.DefaultTemplate14ID, protocol.Version14Plus4N)
	cfg := init.cfg
	cfg.RequireTemplateRevision = true
	var mu sync.Mutex
	var db *CommandLog
	var sends, reservations atomic.Int32
	cfg.LookupCommand = func(id string) (*CommandLog, error) {
		mu.Lock()
		defer mu.Unlock()
		if db == nil || db.CommandUID != id {
			return nil, nil
		}
		return db, nil
	}
	cfg.ReserveCommand = func(l CommandLog) (*CommandLog, error) {
		mu.Lock()
		defer mu.Unlock()
		if db != nil {
			return db, nil
		}
		if l.RequestFingerprint == "" || l.RawHex == "" || l.IssuedBy != "op" || l.TemplateRevision != 1 || l.ReceiptStatus != StatusPending {
			t.Errorf("incomplete reservation: %+v", l)
		}
		// Simulate a restart before the final outcome was committed, with only
		// existing database columns and metadata in JSONB available for recovery.
		l.RequestFingerprint = ""
		l.TemplateID = ""
		l.TemplateRevision = 0
		db = &l
		reservations.Add(1)
		return nil, nil
	}
	cfg.SendFrameSession = func(string, string, []byte) error {
		if reservations.Load() != 1 {
			t.Error("wire write preceded durable reservation")
		}
		sends.Add(1)
		return nil
	}
	req := combo("durable")
	e := NewEngine(cfg)
	var wg sync.WaitGroup
	var original atomic.Int32
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := e.IssueCommand(req, "op")
			if err != nil || l.CommandUID != req.CommandUID {
				t.Errorf("concurrent duplicate: %+v %v", l, err)
			}
			if !l.IdempotentReplay {
				original.Add(1)
			}
		}()
	}
	wg.Wait()
	if sends.Load() != 1 || original.Load() != 1 || reservations.Load() != 1 {
		t.Fatalf("sends=%d original=%d reservations=%d", sends.Load(), original.Load(), reservations.Load())
	}
	for _, seed := range []bool{false, true} {
		restarted := NewEngine(cfg)
		if seed {
			restarted.SeedLogs([]CommandLog{*db})
		}
		l, err := restarted.IssueCommand(req, "op")
		if err != nil || !l.IdempotentReplay || l.ReceiptStatus != StatusSessionDisconnected || l.TemplateID != req.TemplateID || l.TemplateRevision != 1 {
			t.Fatalf("restart must not reissue: %+v, %v", l, err)
		}
		bad := req
		bad.SlotValues = []float64{1, 0.61}
		_, err = restarted.IssueCommand(bad, "op")
		assertErrorCode(t, err, "IDEMPOTENCY_KEY_CONFLICT")
		_, err = restarted.IssueCommand(req, "another")
		assertErrorCode(t, err, "IDEMPOTENCY_KEY_CONFLICT")
	}
	cfg.LookupCommand = nil
	// A conflicting database insert after a cache miss also cannot resend.
	l, err := NewEngine(cfg).IssueCommand(req, "op")
	if err != nil || !l.IdempotentReplay {
		t.Fatalf("reserve conflict: %+v %v", l, err)
	}
	cfg.ReserveCommand = func(CommandLog) (*CommandLog, error) { return nil, errors.New("offline") }
	_, err = NewEngine(cfg).IssueCommand(req, "op")
	assertErrorCode(t, err, "COMMAND_PERSISTENCE_UNAVAILABLE")
	if sends.Load() != 1 {
		t.Fatalf("restart or database failure caused additional writes %d", sends.Load())
	}
}

func TestRetryRechecksActiveTemplateAndPermission(t *testing.T) {
	for _, mode := range []string{"disabled", "revision", "removed", "permission", "unclaimed", "rebound"} {
		t.Run(mode, func(t *testing.T) {
			eng, reg, _ := auditSetup(protocol.DefaultTemplate14ID, protocol.Version14Plus4N)
			var permitted, unclaimed, rebound atomic.Bool
			permitted.Store(true)
			var writes atomic.Int32
			eng.cfg.RequireTemplateRevision = true
			eng.cfg.SendFrameSession = func(string, string, []byte) error { writes.Add(1); return nil }
			orig := eng.cfg.LookupTerminal
			eng.cfg.LookupTerminal = func(dev string) TerminalInfo {
				info := orig(dev)
				info.Unclaimed = unclaimed.Load()
				if rebound.Load() {
					info.TemplateID = "other"
				}
				return info
			}
			eng.cfg.CanControl = func(account, addr string) bool { return permitted.Load() }
			req := combo("safety-" + mode)
			req.AutoRetries = 1
			req.RetryIntervalMs = 200
			cmd, err := eng.IssueCommand(req, "op")
			if err != nil {
				t.Fatal(err)
			}
			tpl, _ := reg.GetStrict(req.TemplateID)
			switch mode {
			case "disabled":
				tpl.IsActive = false
				reg.Upsert(tpl)
			case "revision":
				tpl.Revision++
				reg.Upsert(tpl)
			case "removed":
				reg.ReplaceAll(nil)
			case "permission":
				permitted.Store(false)
			case "unclaimed":
				unclaimed.Store(true)
			case "rebound":
				rebound.Store(true)
			}
			if _, err := eng.ResendSameSeq(cmd.CommandUID, "A"); err == nil {
				t.Fatal("direct retry accepted")
			}
			if _, err := eng.IssueCommand(SendCommandRequest{DeviceAddr: req.DeviceAddr, RetryOfCommandUID: cmd.CommandUID}, "op"); err == nil {
				t.Fatal("manual retry accepted")
			}
			time.Sleep(250 * time.Millisecond)
			if writes.Load() != 1 {
				t.Fatalf("unsolicited send after %s", mode)
			}
		})
	}
}

func TestStaleTemplateAndDirectionNeverSend(t *testing.T) {
	e, reg, packets := auditSetup(protocol.DefaultTemplate14ID, protocol.Version14Plus4N)
	e.cfg.RequireTemplateRevision = true
	for _, key := range []string{"missing", "stale", "cmd", "direction"} {
		req := combo(key)
		switch key {
		case "missing":
			req.TemplateRevision = 0
		case "stale":
			req.TemplateRevision = 2
		case "cmd":
			req.CmdHex = ""
		case "direction":
			tpl, _ := reg.GetStrict(req.TemplateID)
			tpl.Commands[1].Direction = "uplink"
			reg.Upsert(tpl)
		}
		if _, err := e.IssueCommand(req, "op"); err == nil || len(*packets) != 0 {
			t.Fatalf("unsafe send: %s", key)
		}
	}
}
