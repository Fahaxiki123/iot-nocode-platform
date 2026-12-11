package receipt

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"iot-gateway/internal/protocol"
)

// TestOfflineTerminalAntiBlindControlRejected409 verifies mandatory anti-blind-control:
// offline terminals immediately reject control with TERMINAL_OFFLINE_BLIND_CONTROL_FORBIDDEN and transmit 0 packets.
func TestOfflineTerminalAntiBlindControlRejected409(t *testing.T) {
	reg := protocol.NewDefaultRegistry()
	var sentPackets atomic.Int32

	eng := NewEngine(Config{
		Registry:       reg,
		DefaultTimeout: 100 * time.Millisecond,
		LookupTerminal: func(deviceAddr string) TerminalInfo {
			return TerminalInfo{
				Exists:          true,
				Online:          false, // OFFLINE!
				ProtocolVersion: protocol.Version14Plus4N,
				TemplateID:      protocol.DefaultTemplate14ID,
			}
		},
		SendFrame: func(deviceAddr string, raw []byte) error {
			sentPackets.Add(1)
			return nil
		},
	})

	cmdLog, err := eng.IssueCommand(SendCommandRequest{
		DeviceAddr:  "0004",
		ActionLabel: "离线阀井启泵测试",
		SlotValues:  []float64{1, 1},
		WaitMs:      -1,
	})
	if err == nil {
		t.Fatal("expected OfflineControlError for offline terminal, got nil")
	}
	var offErr *OfflineControlError
	if !errors.As(err, &offErr) {
		t.Fatalf("expected *OfflineControlError, got %T: %v", err, err)
	}
	if offErr.Code != ErrCodeOfflineBlindControl || cmdLog.ReceiptStatus != StatusRejectedOffline {
		t.Fatalf("unexpected error/status: code=%s status=%s", offErr.Code, cmdLog.ReceiptStatus)
	}
	if sentPackets.Load() != 0 {
		t.Fatalf("expected 0 packets sent to offline terminal, got %d", sentPackets.Load())
	}
}

// TestScenario4_StaleSeqReceiptDiscardedAndSameSeqRetryIdempotent verifies Appendix Scenario 4:
// 1) Stale/late receipt carrying an older timed-out SeqID is discarded & logged without marking a newer command applied_confirmed.
// 2) Retrying the active command reuses the exact same SeqID, terminal deduplicator executes once, and duplicate receipts confirm idempotently.
func TestScenario4_StaleSeqReceiptDiscardedAndSameSeqRetryIdempotent(t *testing.T) {
	reg := protocol.NewDefaultRegistry()
	tpl14, _ := reg.Get(protocol.DefaultTemplate14ID)

	var anomalies []protocol.FrameAnomalyLog
	var wireSent [][]byte

	eng := NewEngine(Config{
		Registry:       reg,
		DefaultTimeout: 45 * time.Millisecond,
		LookupTerminal: func(deviceAddr string) TerminalInfo {
			return TerminalInfo{
				Exists:          true,
				Online:          true,
				ProtocolVersion: protocol.Version14Plus4N,
				TemplateID:      protocol.DefaultTemplate14ID,
			}
		},
		SendFrame: func(deviceAddr string, raw []byte) error {
			cp := append([]byte{}, raw...)
			wireSent = append(wireSent, cp)
			return nil
		},
		OnAnomaly: func(a protocol.FrameAnomalyLog) {
			anomalies = append(anomalies, a)
		},
	})

	// Step 1: Issue Command #1 and let it time out.
	cmd1, err := eng.IssueCommand(SendCommandRequest{
		CommandUID:  "cmd-seq-old",
		DeviceAddr:  "0001",
		ActionLabel: "旧指令1",
		SlotValues:  []float64{1, 1},
		TimeoutMs:   35,
		WaitMs:      -1,
	})
	if err != nil {
		t.Fatalf("issue cmd1: %v", err)
	}
	if cmd1.SeqID != 1 {
		t.Fatalf("expected cmd1 SeqID=1, got %d", cmd1.SeqID)
	}
	time.Sleep(60 * time.Millisecond)
	if got1 := eng.GetCommand("cmd-seq-old"); got1.ReceiptStatus != StatusUnknownOrTimeout {
		t.Fatalf("expected cmd1 timed out (%s), got %s", StatusUnknownOrTimeout, got1.ReceiptStatus)
	}

	// Step 2: Issue newer Command #2 (remains pending with longer timeout).
	cmd2, err := eng.IssueCommand(SendCommandRequest{
		CommandUID:  "cmd-seq-new",
		DeviceAddr:  "0001",
		ActionLabel: "新指令2",
		SlotValues:  []float64{1, 0},
		TimeoutMs:   800,
		WaitMs:      -1,
	})
	if err != nil {
		t.Fatalf("issue cmd2: %v", err)
	}
	if cmd2.SeqID != 2 || cmd2.ReceiptStatus != StatusPending {
		t.Fatalf("expected cmd2 SeqID=2 pending, got seq=%d status=%s", cmd2.SeqID, cmd2.ReceiptStatus)
	}

	// Step 3: Inject late/stale receipt carrying OLD SeqID=1!
	staleRaw, _ := protocol.EncodeFrame(tpl14, 0x0001, protocol.CmdControlReceipt, cmd1.SeqID, []float64{0, 1})
	staleDecoded, _, _ := protocol.DecodeExactFrame(tpl14, staleRaw)
	if !eng.OnIncomingFrame(staleDecoded) {
		t.Fatal("expected stale receipt frame to be recognized as receipt")
	}

	// Verify Command #2 was NOT falsely marked applied_confirmed, and Command #1 was NOT resurrected!
	afterStale2 := eng.GetCommand("cmd-seq-new")
	if afterStale2.ReceiptStatus != StatusPending {
		t.Fatalf("CRITICAL: stale SeqID=1 receipt corrupted newer SeqID=2 state to %s", afterStale2.ReceiptStatus)
	}
	afterStale1 := eng.GetCommand("cmd-seq-old")
	if afterStale1.ReceiptStatus != StatusUnknownOrTimeout {
		t.Fatalf("expected timed-out cmd1 to stay unknown_or_timeout, got %s", afterStale1.ReceiptStatus)
	}
	if eng.StaleReceiptCount() != 1 || len(anomalies) != 1 || anomalies[0].Reason != protocol.AnomalyStaleSeqReceipt {
		t.Fatalf("expected 1 stale_seq_receipt anomaly, got count=%d anomalies=%+v", eng.StaleReceiptCount(), anomalies)
	}

	// Step 4: Retry Command #2 twice reusing the exact same SeqID=2 (idempotent terminal execution!).
	dedup := NewTerminalSeqDeduplicator(64)
	var actuatorExecutions atomic.Int32

	retriedA, err := eng.IssueCommand(SendCommandRequest{
		RetryOfCommandUID: "cmd-seq-new",
		DeviceAddr:        "0001",
		WaitMs:            -1,
	})
	if err != nil {
		t.Fatalf("retry A failed: %v", err)
	}
	retriedB, err := eng.ResendSameSeq("cmd-seq-new")
	if err != nil {
		t.Fatalf("retry B failed: %v", err)
	}
	if retriedA.SeqID != 2 || retriedB.SeqID != 2 || retriedB.RetryCount != 2 {
		t.Fatalf("expected retries to reuse SeqID=2 with RetryCount=2, got seqA=%d seqB=%d retries=%d",
			retriedA.SeqID, retriedB.SeqID, retriedB.RetryCount)
	}

	// Simulate terminal receiving both duplicate SeqID=2 frames: executes once, echoes matching SeqID=2 receipt twice.
	for attempt := 0; attempt < 2; attempt++ {
		rcptBytes, wasDup := dedup.ExecuteOnce(cmd2.SeqID, func() []byte {
			actuatorExecutions.Add(1)
			b, _ := protocol.EncodeFrame(tpl14, 0x0001, protocol.CmdControlReceipt, cmd2.SeqID, []float64{0, 0})
			return b
		})
		if attempt == 0 && wasDup {
			t.Fatal("first SeqID=2 execution should not be marked duplicate")
		}
		if attempt == 1 && !wasDup {
			t.Fatal("second SeqID=2 retry must be deduplicated as duplicate")
		}
		rcptFrame, _, _ := protocol.DecodeExactFrame(tpl14, rcptBytes)
		eng.OnIncomingFrame(rcptFrame)
	}

	if actuatorExecutions.Load() != 1 {
		t.Fatalf("expected terminal actuator to execute exactly once on duplicate SeqID retries, got %d", actuatorExecutions.Load())
	}

	final2 := eng.GetCommand("cmd-seq-new")
	if final2.ReceiptStatus != StatusAppliedConfirmed || final2.ReceiptLabel != LabelAppliedConfirmed {
		t.Fatalf("expected cmd2 applied_confirmed (已生效), got %s (%s)", final2.ReceiptStatus, final2.ReceiptLabel)
	}
	if final2.DuplicateReceipts != 1 {
		t.Fatalf("expected 1 duplicate receipt recorded idempotently, got %d", final2.DuplicateReceipts)
	}
}

// TestLegacy10NReadbackVerificationAndTimeout verifies old 10+4N SeqID=0 readback verification ("verified_readback")
// vs mismatch/timeout ("unknown_or_timeout").
func TestLegacy10NReadbackVerificationAndTimeout(t *testing.T) {
	reg := protocol.NewDefaultRegistry()
	tpl10, _ := reg.Get(protocol.DefaultTemplate10ID)

	eng := NewEngine(Config{
		Registry:       reg,
		DefaultTimeout: 50 * time.Millisecond,
		LookupTerminal: func(deviceAddr string) TerminalInfo {
			return TerminalInfo{
				Exists:          true,
				Online:          true,
				ProtocolVersion: protocol.Version10Plus4N,
				TemplateID:      protocol.DefaultTemplate10ID,
			}
		},
		SendFrame: func(deviceAddr string, raw []byte) error { return nil },
	})

	expOne := 1.0
	cmdMatch, err := eng.IssueCommand(SendCommandRequest{
		CommandUID:      "cmd-10n-ok",
		DeviceAddr:      "00A1",
		ProtocolVersion: protocol.Version10Plus4N,
		TargetField:     "pump_running",
		ExpectedValue:   &expOne,
		SlotValues:      []float64{1, 1},
		TimeoutMs:       500,
		WaitMs:          -1,
	})
	if err != nil {
		t.Fatalf("issue 10+4N cmd: %v", err)
	}
	if cmdMatch.SeqID != 0 {
		t.Fatalf("10+4N must use SeqID=0, got %d", cmdMatch.SeqID)
	}

	// Send uplink 10+4N telemetry reporting pump_running = 1
	repRaw, _ := protocol.EncodeFrame(tpl10, 0x00A1, protocol.CmdLegacyReport, 0, []float64{21.8, 0.36, 95.2, 1, 119.9128, 31.0254})
	repDecoded, _, _ := protocol.DecodeExactFrame(tpl10, repRaw)
	eng.OnIncomingFrame(repDecoded)

	gotOK := eng.GetCommand("cmd-10n-ok")
	if gotOK.ReceiptStatus != StatusVerifiedReadback || gotOK.ReceiptLabel != LabelVerifiedReadback {
		t.Fatalf("expected verified_readback (当前值已核对), got %s (%s)", gotOK.ReceiptStatus, gotOK.ReceiptLabel)
	}

	// Now issue a second 10+4N command whose readback mismatches / times out
	expZero := 0.0
	_, err = eng.IssueCommand(SendCommandRequest{
		CommandUID:            "cmd-10n-mismatch",
		DeviceAddr:            "00A1",
		ProtocolVersion:       protocol.Version10Plus4N,
		TargetField:           "pump_running",
		ExpectedValue:         &expZero,
		FailOnFirstMismatch10: true,
		SlotValues:            []float64{1, 0},
		TimeoutMs:             50,
		WaitMs:                -1,
	})
	if err != nil {
		t.Fatalf("issue 10+4N mismatch cmd: %v", err)
	}
	// Report still shows pump_running = 1 (mismatch!)
	eng.OnIncomingFrame(repDecoded)

	gotMismatch := eng.GetCommand("cmd-10n-mismatch")
	if gotMismatch.ReceiptStatus != StatusUnknownOrTimeout {
		t.Fatalf("expected unknown_or_timeout on 10+4N readback mismatch, got %s", gotMismatch.ReceiptStatus)
	}
}
