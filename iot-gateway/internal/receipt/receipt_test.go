package receipt

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"iot-gateway/internal/protocol"
)

// TestOfflineOrSessionlessTerminalRejected409 verifies mandatory V2.0 anti-blind-control (#1, #32):
// both offline terminals AND cached-online terminals lacking an active live transport sessionID
// immediately reject control with TERMINAL_OFFLINE_BLIND_CONTROL_FORBIDDEN and transmit 0 packets.
func TestOfflineOrSessionlessTerminalRejected409(t *testing.T) {
	reg := protocol.NewDefaultRegistry()
	var sentPackets atomic.Int32
	hasSession := false
	isOnline := false

	eng := NewEngine(Config{
		Registry:       reg,
		DefaultTimeout: 100 * time.Millisecond,
		LookupTerminal: func(deviceAddr string) TerminalInfo {
			sess := ""
			if hasSession {
				sess = "tcp-live-1"
			}
			return TerminalInfo{
				Exists:          true,
				Online:          isOnline,
				ActiveSessionID: sess,
				ProtocolVersion: protocol.Version14Plus4N,
				TemplateID:      protocol.DefaultTemplate14ID,
			}
		},
		SendFrameSession: func(deviceAddr string, sessionID string, raw []byte) error {
			sentPackets.Add(1)
			return nil
		},
	})

	pumpOn := 1
	// Case A: Offline terminal
	cmdLog, err := eng.IssueCommand(SendCommandRequest{
		DeviceAddr:  "0x0202",
		ActionLabel: "离线阀井启泵测试",
		PumpSwitch:  &pumpOn,
		WaitMs:      -1,
	}, "operator_site_a")
	var offErr *OfflineControlError
	if !errors.As(err, &offErr) || offErr.Code != ErrCodeOfflineBlindControl || cmdLog.ReceiptStatus != StatusRejectedOffline {
		t.Fatalf("expected OfflineControlError rejected_offline, got log=%+v err=%v", cmdLog, err)
	}

	// Case B: Cached Online=true, but NO live TCP/UDP session (ActiveSessionID == "") -> MUST ALSO reject 409!
	isOnline = true
	hasSession = false
	cmdLog2, err2 := eng.IssueCommand(SendCommandRequest{
		DeviceAddr: "0x0202",
		PumpSwitch: &pumpOn,
		WaitMs:     -1,
	}, "operator_site_a")
	if !errors.As(err2, &offErr) || cmdLog2.ReceiptStatus != StatusRejectedOffline {
		t.Fatalf("expected sessionless terminal to be rejected 409, got log=%+v err=%v", cmdLog2, err2)
	}
	if sentPackets.Load() != 0 {
		t.Fatalf("expected 0 packets sent, got %d", sentPackets.Load())
	}

	// Case C: Online with session, but missing explicit control parameters -> MUST NOT fabricate {1.0, 1.0}!
	hasSession = true
	_, errMissingParams := eng.IssueCommand(SendCommandRequest{
		DeviceAddr: "0x0202",
		WaitMs:     -1,
	}, "operator_site_a")
	var paramErr *ParamValidationError
	if !errors.As(errMissingParams, &paramErr) {
		t.Fatalf("expected ParamValidationError when control parameters omitted, got %v", errMissingParams)
	}

	// Case D: Caller tries to override bound protocolVersion -> MUST reject 400 PROTOCOL_OVERRIDE_FORBIDDEN!
	_, errOverride := eng.IssueCommand(SendCommandRequest{
		DeviceAddr:      "0x0202",
		ProtocolVersion: protocol.Version10Plus4N,
		PumpSwitch:      &pumpOn,
		WaitMs:          -1,
	}, "operator_site_a")
	if !errors.As(errOverride, &paramErr) || paramErr.Code != "PROTOCOL_OVERRIDE_FORBIDDEN" {
		t.Fatalf("expected PROTOCOL_OVERRIDE_FORBIDDEN, got %v", errOverride)
	}
}

// TestScenario4_StaleSeqReceiptDiscardedAndSameSeqRetryIdempotent verifies Appendix Scenario 4 + V2.0 Golden Spec:
// 1) Stale/late receipt carrying an older timed-out SeqID is discarded & logged without marking a newer command applied_confirmed.
// 2) Retrying the active command on the SAME session reuses the exact same SeqID, terminal deduplicator executes once,
//    and exec_code=1 + matching applied_pressure confirms idempotently.
func TestScenario4_StaleSeqReceiptDiscardedAndSameSeqRetryIdempotent(t *testing.T) {
	reg := protocol.NewDefaultRegistry()
	tpl14, _ := reg.Get(protocol.DefaultTemplate14ID)

	var mu sync.Mutex
	var anomalies []protocol.FrameAnomalyLog

	eng := NewEngine(Config{
		Registry:       reg,
		DefaultTimeout: 45 * time.Millisecond,
		LookupTerminal: func(deviceAddr string) TerminalInfo {
			return TerminalInfo{
				Exists:          true,
				Online:          true,
				ActiveSessionID: "tcp-sess-100",
				ProtocolVersion: protocol.Version14Plus4N,
				TemplateID:      protocol.DefaultTemplate14ID,
			}
		},
		SendFrameSession: func(deviceAddr string, sessionID string, raw []byte) error {
			return nil
		},
		OnAnomaly: func(a protocol.FrameAnomalyLog) {
			mu.Lock()
			anomalies = append(anomalies, a)
			mu.Unlock()
		},
	})

	pumpOn := 1
	pTarget := 0.48

	// Step 1: Issue Command #1 and let it time out.
	cmd1, err := eng.IssueCommand(SendCommandRequest{
		CommandUID:     "cmd-seq-old",
		DeviceAddr:     "0x0101",
		ActionLabel:    "旧指令1",
		PumpSwitch:     &pumpOn,
		TargetPressure: &pTarget,
		TimeoutMs:      35,
		WaitMs:         -1,
	}, "admin")
	if err != nil {
		t.Fatalf("issue cmd1: %v", err)
	}
	if cmd1.SeqID != 1 || cmd1.IssuedBy != "admin" {
		t.Fatalf("expected cmd1 SeqID=1 issuedBy=admin, got seq=%d by=%s", cmd1.SeqID, cmd1.IssuedBy)
	}
	time.Sleep(60 * time.Millisecond)
	if got1 := eng.GetCommand("cmd-seq-old"); got1.ReceiptStatus != StatusUnknownOrTimeout {
		t.Fatalf("expected cmd1 timed out (%s), got %s", StatusUnknownOrTimeout, got1.ReceiptStatus)
	}

	// Step 2: Issue newer Command #2 (remains pending with longer timeout).
	cmd2, err := eng.IssueCommand(SendCommandRequest{
		CommandUID:     "cmd-seq-new",
		DeviceAddr:     "0x0101",
		ActionLabel:    "新指令2",
		PumpSwitch:     &pumpOn,
		TargetPressure: &pTarget,
		TimeoutMs:      800,
		WaitMs:         -1,
	}, "admin")
	if err != nil {
		t.Fatalf("issue cmd2: %v", err)
	}
	if cmd2.SeqID != 2 || cmd2.ReceiptStatus != StatusPending {
		t.Fatalf("expected cmd2 SeqID=2 pending, got seq=%d status=%s", cmd2.SeqID, cmd2.ReceiptStatus)
	}

	// Step 3: Inject late/stale receipt carrying OLD SeqID=1!
	staleRaw, _ := protocol.EncodeFrame(tpl14, 0x0101, protocol.CmdControlReceipt14, cmd1.SeqID, []float64{1, 0.48})
	staleDecoded, _, _ := protocol.DecodeExactFrame(tpl14, staleRaw)
	if !eng.OnIncomingFrame(staleDecoded, "tcp-sess-100") {
		t.Fatal("expected stale receipt frame to be recognized as dedicated receipt")
	}

	afterStale2 := eng.GetCommand("cmd-seq-new")
	if afterStale2.ReceiptStatus != StatusPending {
		t.Fatalf("CRITICAL: stale SeqID=1 receipt corrupted newer SeqID=2 state to %s", afterStale2.ReceiptStatus)
	}
	mu.Lock()
	anomCnt := len(anomalies)
	mu.Unlock()
	if eng.StaleReceiptCount() != 1 || anomCnt != 1 {
		t.Fatalf("expected 1 stale_seq_receipt anomaly, got count=%d anomCnt=%d", eng.StaleReceiptCount(), anomCnt)
	}

	// Step 4: Retry Command #2 twice on the SAME session reusing SeqID=2 (idempotent terminal execution!).
	dedup := NewTerminalSeqDeduplicator(64)
	var actuatorExecutions atomic.Int32

	retriedA, err := eng.IssueCommand(SendCommandRequest{
		RetryOfCommandUID: "cmd-seq-new",
		DeviceAddr:        "0x0101",
		WaitMs:            -1,
	}, "admin")
	if err != nil {
		t.Fatalf("retry A failed: %v", err)
	}
	retriedB, err := eng.ResendSameSeq("cmd-seq-new", "tcp-sess-100")
	if err != nil {
		t.Fatalf("retry B failed: %v", err)
	}
	if retriedA.SeqID != 2 || retriedB.SeqID != 2 || retriedB.RetryCount != 2 {
		t.Fatalf("expected retries to reuse SeqID=2 with RetryCount=2, got seqA=%d seqB=%d retries=%d",
			retriedA.SeqID, retriedB.SeqID, retriedB.RetryCount)
	}

	for attempt := 0; attempt < 2; attempt++ {
		rcptBytes, wasDup := dedup.ExecuteOnce(cmd2.SeqID, func() []byte {
			actuatorExecutions.Add(1)
			b, _ := protocol.EncodeFrame(tpl14, 0x0101, protocol.CmdControlReceipt14, cmd2.SeqID, []float64{1, 0.48})
			return b
		})
		if attempt == 0 && wasDup {
			t.Fatal("first SeqID=2 execution should not be duplicate")
		}
		if attempt == 1 && !wasDup {
			t.Fatal("second SeqID=2 retry must be deduplicated")
		}
		rcptFrame, _, _ := protocol.DecodeExactFrame(tpl14, rcptBytes)
		eng.OnIncomingFrame(rcptFrame, "tcp-sess-100")
	}

	if actuatorExecutions.Load() != 1 {
		t.Fatalf("expected terminal actuator to execute once, got %d", actuatorExecutions.Load())
	}
	final2 := eng.GetCommand("cmd-seq-new")
	if final2.ReceiptStatus != StatusAppliedConfirmed || final2.ReceiptLabel != LabelAppliedConfirmed {
		t.Fatalf("expected cmd2 applied_confirmed (已生效), got %s (%s)", final2.ReceiptStatus, final2.ReceiptLabel)
	}
	if final2.DuplicateReceipts != 1 {
		t.Fatalf("expected 1 duplicate receipt recorded idempotently, got %d", final2.DuplicateReceipts)
	}
}

// TestStrictV20PairedAckExecCodeAndSetpointTolerance verifies Review Finding #4 & Addendum #32:
// - target 0.48 MPa vs actual 0.15 MPa -> readback_mismatch ("回读值不符"), NEVER applied_confirmed!
// - exec_code = 0 (refused) or 2 (hardware fault) -> exec_failed ("设备执行失败")!
// - echoed downlink 0x0101 frame -> NOT treated as receipt!
// - 0-slot malformed receipt -> invalid_receipt ("回执格式异常")!
func TestStrictV20PairedAckExecCodeAndSetpointTolerance(t *testing.T) {
	reg := protocol.NewDefaultRegistry()
	tpl14, _ := reg.Get(protocol.DefaultTemplate14ID)

	eng := NewEngine(Config{
		Registry:       reg,
		DefaultTimeout: 800 * time.Millisecond,
		LookupTerminal: func(deviceAddr string) TerminalInfo {
			return TerminalInfo{
				Exists:          true,
				Online:          true,
				ActiveSessionID: "tcp-sess-200",
				ProtocolVersion: protocol.Version14Plus4N,
				TemplateID:      protocol.DefaultTemplate14ID,
			}
		},
		SendFrameSession: func(deviceAddr string, sessionID string, raw []byte) error { return nil },
	})

	pumpOn := 1
	pTarget := 0.48

	// 1) Target 0.48 MPa, echoed downlink 0x0101 MUST be ignored, then 0x8101 with applied_pressure=0.15 -> readback_mismatch!
	cmdMis, err := eng.IssueCommand(SendCommandRequest{
		CommandUID:     "cmd-press-mismatch",
		DeviceAddr:     "0x0101",
		Action:         "set_pressure",
		PumpSwitch:     &pumpOn,
		TargetPressure: &pTarget,
		WaitMs:         -1,
	}, "admin")
	if err != nil {
		t.Fatalf("issue set_pressure: %v", err)
	}

	echoRaw, _ := protocol.EncodeFrame(tpl14, 0x0101, protocol.CmdControlDownlink14, cmdMis.SeqID, []float64{1, 0.48})
	echoFrame, _, _ := protocol.DecodeExactFrame(tpl14, echoRaw)
	if eng.OnIncomingFrame(echoFrame, "tcp-sess-200") {
		t.Fatal("echoed downlink 0x0101 must NEVER be treated as a receipt")
	}
	if eng.GetCommand("cmd-press-mismatch").ReceiptStatus != StatusPending {
		t.Fatal("command must remain pending after echoed downlink 0x0101")
	}

	ack015Raw, _ := protocol.EncodeFrame(tpl14, 0x0101, protocol.CmdControlReceipt14, cmdMis.SeqID, []float64{1, 0.15})
	ack015Frame, _, _ := protocol.DecodeExactFrame(tpl14, ack015Raw)
	eng.OnIncomingFrame(ack015Frame, "tcp-sess-200")

	gotMis := eng.GetCommand("cmd-press-mismatch")
	if gotMis.ReceiptStatus != StatusReadbackMismatch {
		t.Fatalf("CRITICAL (#4): target 0.48 vs applied 0.15 MUST be %s, got %s (%s)", StatusReadbackMismatch, gotMis.ReceiptStatus, gotMis.Detail)
	}

	// 2) exec_code = 0 -> exec_failed!
	cmdFail, _ := eng.IssueCommand(SendCommandRequest{
		CommandUID:     "cmd-exec-zero",
		DeviceAddr:     "0x0101",
		PumpSwitch:     &pumpOn,
		TargetPressure: &pTarget,
		WaitMs:         -1,
	}, "admin")
	ackZeroRaw, _ := protocol.EncodeFrame(tpl14, 0x0101, protocol.CmdControlReceipt14, cmdFail.SeqID, []float64{0, 0.48})
	ackZeroFrame, _, _ := protocol.DecodeExactFrame(tpl14, ackZeroRaw)
	eng.OnIncomingFrame(ackZeroFrame, "tcp-sess-200")
	if st := eng.GetCommand("cmd-exec-zero").ReceiptStatus; st != StatusExecFailed {
		t.Fatalf("expected exec_code=0 to mark %s, got %s", StatusExecFailed, st)
	}

	// 3) Receipt missing exec_code slot -> invalid_receipt!
	cmdInv, _ := eng.IssueCommand(SendCommandRequest{
		CommandUID: "cmd-inv-rcpt",
		DeviceAddr: "0x0101",
		PumpSwitch: &pumpOn,
		WaitMs:     -1,
	}, "admin")
	syntheticEmptyReceipt := &protocol.DecodedFrame{
		TemplateID:  protocol.DefaultTemplate14ID,
		VersionType: protocol.Version14Plus4N,
		DeviceAddr:  "0x0101",
		CmdCode:     protocol.CmdControlReceipt14,
		CmdHex:      "0x8101",
		IsReceipt:   true,
		SeqID:       cmdInv.SeqID,
		SlotCount:   0,
		Values:      map[string]float64{},
		ReceivedAt:  time.Now().UTC(),
	}
	eng.OnIncomingFrame(syntheticEmptyReceipt, "tcp-sess-200")
	if st := eng.GetCommand("cmd-inv-rcpt").ReceiptStatus; st != StatusInvalidReceipt {
		t.Fatalf("expected 0-slot receipt to mark %s, got %s", StatusInvalidReceipt, st)
	}
}

// TestSessionEpochDisconnectAbortsAutoRetriesAndBlocksCrossSessionRetry verifies Review Finding #5:
// TCP disconnect/reconnect immediately aborts pending auto-retries (session_disconnected), transmits 0 retries
// onto the new session, blocks manual cross-session retry, and SeedLogs aborts pre-restart pending logs.
func TestSessionEpochDisconnectAbortsAutoRetriesAndBlocksCrossSessionRetry(t *testing.T) {
	reg := protocol.NewDefaultRegistry()

	var sessMu sync.Mutex
	curSess := "tcp-epoch-1"
	var sentToEpoch2 atomic.Int32

	eng := NewEngine(Config{
		Registry:       reg,
		DefaultTimeout: 2 * time.Second,
		LookupTerminal: func(deviceAddr string) TerminalInfo {
			sessMu.Lock()
			s := curSess
			sessMu.Unlock()
			return TerminalInfo{
				Exists:          true,
				Online:          s != "",
				ActiveSessionID: s,
				ProtocolVersion: protocol.Version14Plus4N,
				TemplateID:      protocol.DefaultTemplate14ID,
			}
		},
		SendFrameSession: func(deviceAddr string, sessionID string, raw []byte) error {
			if sessionID == "tcp-epoch-2" {
				sentToEpoch2.Add(1)
			}
			return nil
		},
	})

	pumpOff := 0
	cmd, err := eng.IssueCommand(SendCommandRequest{
		CommandUID:      "cmd-epoch-test",
		DeviceAddr:      "0x0101",
		PumpSwitch:      &pumpOff,
		AutoRetries:     5,
		RetryIntervalMs: 200,
		WaitMs:          -1,
	}, "admin")
	if err != nil || cmd.ReceiptStatus != StatusPending {
		t.Fatalf("expected pending command on tcp-epoch-1, got %+v err=%v", cmd, err)
	}

	// Simulate terminal disconnecting from tcp-epoch-1 and reconnecting on tcp-epoch-2!
	sessMu.Lock()
	curSess = "tcp-epoch-2"
	sessMu.Unlock()
	eng.OnSessionBroken("0x0101", "tcp-epoch-1")

	if st := eng.GetCommand("cmd-epoch-test").ReceiptStatus; st != StatusSessionDisconnected {
		t.Fatalf("expected immediate %s on session break, got %s", StatusSessionDisconnected, st)
	}

	// Wait past retry interval to prove 0 auto-retries leaked onto tcp-epoch-2!
	time.Sleep(260 * time.Millisecond)
	if sentToEpoch2.Load() != 0 {
		t.Fatalf("CRITICAL (#5): %d auto-retry frames leaked onto new session tcp-epoch-2!", sentToEpoch2.Load())
	}

	// Manual retry across new session MUST be rejected with CROSS_SESSION_RETRY_FORBIDDEN!
	_, retryErr := eng.IssueCommand(SendCommandRequest{
		RetryOfCommandUID: "cmd-epoch-test",
		DeviceAddr:        "0x0101",
		WaitMs:            -1,
	}, "admin")
	var paramErr *ParamValidationError
	if !errors.As(retryErr, &paramErr) || paramErr.Code != "CROSS_SESSION_RETRY_FORBIDDEN" {
		t.Fatalf("expected CROSS_SESSION_RETRY_FORBIDDEN on manual retry after reconnect, got %v", retryErr)
	}

	// Verify SeedLogs marks pre-restart pending logs session_disconnected and restores DESC high SeqID
	eng.SeedLogs([]CommandLog{
		{ID: 602, CommandUID: "seed-desc-602", DeviceAddr: "0x0102", ProtocolVersion: protocol.Version14Plus4N, SeqID: 602, ReceiptStatus: StatusPending},
		{ID: 601, CommandUID: "seed-desc-601", DeviceAddr: "0x0102", ProtocolVersion: protocol.Version14Plus4N, SeqID: 601, ReceiptStatus: StatusAppliedConfirmed},
	})
	if st := eng.GetCommand("seed-desc-602").ReceiptStatus; st != StatusSessionDisconnected {
		t.Fatalf("expected seeded pre-restart pending log to become %s, got %s", StatusSessionDisconnected, st)
	}
	nextCmd, err := eng.IssueCommand(SendCommandRequest{
		DeviceAddr: "0x0102",
		PumpSwitch: &pumpOff,
		WaitMs:     -1,
	}, "admin")
	if err != nil || nextCmd.SeqID != 603 {
		t.Fatalf("expected per-device SeqID=603 after seeding 602 DESC, got seq=%d err=%v", nextCmd.SeqID, err)
	}
}

// TestLegacy10NCapabilityGateAndPostIssuanceReadback verifies Review Finding #7:
// 1) 10+4N tpl-10n-legacy rejects set_pressure with CapabilityError (CAPABILITY_UNSUPPORTED).
// 2) 10+4N pump_switch ignores pre-IssuedAt stale telemetry and marks verified_readback ONLY on post-IssuedAt uplink.
func TestLegacy10NCapabilityGateAndPostIssuanceReadback(t *testing.T) {
	reg := protocol.NewDefaultRegistry()
	tpl10, _ := reg.Get(protocol.DefaultTemplate10ID)

	eng := NewEngine(Config{
		Registry:       reg,
		DefaultTimeout: 200 * time.Millisecond,
		LookupTerminal: func(deviceAddr string) TerminalInfo {
			return TerminalInfo{
				Exists:          true,
				Online:          true,
				ActiveSessionID: "udp-10n-1",
				ProtocolVersion: protocol.Version10Plus4N,
				TemplateID:      protocol.DefaultTemplate10ID,
			}
		},
		SendFrameSession: func(deviceAddr string, sessionID string, raw []byte) error { return nil },
	})

	// 1) set_pressure on 10+4N MUST fail with CAPABILITY_UNSUPPORTED!
	pVal := 0.45
	_, capErr := eng.IssueCommand(SendCommandRequest{
		DeviceAddr:     "0x0203",
		Action:         "set_pressure",
		TargetPressure: &pVal,
		WaitMs:         -1,
	}, "operator_site_a")
	var ce *CapabilityError
	if !errors.As(capErr, &ce) || ce.Code != ErrCodeCapabilityUnsupported {
		t.Fatalf("expected CapabilityError CAPABILITY_UNSUPPORTED for set_pressure on 10+4N, got %v", capErr)
	}

	// 2) Valid pump_switch on 10+4N (SeqID=0)
	pumpOn := 1
	cmdMatch, err := eng.IssueCommand(SendCommandRequest{
		CommandUID: "cmd-10n-ok",
		DeviceAddr: "0x0203",
		PumpSwitch: &pumpOn,
		TimeoutMs:  600,
		WaitMs:     -1,
	}, "operator_site_a")
	if err != nil || cmdMatch.SeqID != 0 {
		t.Fatalf("expected 10+4N SeqID=0 command, got seq=%d err=%v", cmdMatch.SeqID, err)
	}

	repRaw, _ := protocol.EncodeFrame(tpl10, 0x0203, protocol.CmdLegacyReport4, 0, []float64{23.1, 0.28, 380.0, 1})
	staleDecoded, _, _ := protocol.DecodeExactFrame(tpl10, repRaw)
	staleDecoded.ReceivedAt = cmdMatch.IssuedAt.Add(-50 * time.Millisecond) // BEFORE IssuedAt!
	eng.OnIncomingFrame(staleDecoded, "udp-10n-1")
	if st := eng.GetCommand("cmd-10n-ok").ReceiptStatus; st != StatusPending {
		t.Fatalf("pre-IssuedAt uplink must NOT confirm 10+4N command, got %s", st)
	}

	freshDecoded, _, _ := protocol.DecodeExactFrame(tpl10, repRaw)
	freshDecoded.ReceivedAt = cmdMatch.IssuedAt.Add(25 * time.Millisecond) // STRICTLY AFTER IssuedAt!
	eng.OnIncomingFrame(freshDecoded, "udp-10n-1")
	gotOK := eng.GetCommand("cmd-10n-ok")
	if gotOK.ReceiptStatus != StatusVerifiedReadback || gotOK.ReceiptLabel != LabelVerifiedReadback {
		t.Fatalf("expected verified_readback (%s), got %s (%s)", LabelVerifiedReadback, gotOK.ReceiptStatus, gotOK.ReceiptLabel)
	}
}
