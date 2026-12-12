package storage

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
)

// Run inside the isolated PG16 test fixture. Distinct receipt engines share no
// in-memory lock: PostgreSQL must choose exactly one writer for the request.
func testCommandReservationsAndAudit(t *testing.T, ctx context.Context, m *Manager) {
	const uid = "pg-reservation"
	const actor = "operator_site_a"
	tpl, ok := m.registry.GetStrict(protocol.DefaultTemplate14ID)
	if !ok {
		t.Fatal("demo fixture missing")
	}
	req := receipt.SendCommandRequest{
		DeviceAddr: "0x0101", CommandUID: uid, TemplateID: tpl.ID, TemplateRevision: tpl.Revision, CmdHex: "0x0101",
		SlotValues: []float64{0, 0.61}, WaitMs: -1,
	}
	var sends, owners atomic.Int32
	cfg := receipt.Config{
		Registry: m.registry, RequireTemplateRevision: true, DefaultTimeout: time.Minute,
		LookupTerminal: func(addr string) receipt.TerminalInfo {
			return receipt.TerminalInfo{
				Exists: true, Online: true, ActiveSessionID: "session-test-1", SiteID: 1, ProtocolVersion: tpl.VersionType, TemplateID: tpl.ID,
			}
		},
		ReserveCommand: m.ReserveCommand,
		// Bypass the preliminary lookup to force every contender through INSERT.
		SendFrameSession: func(_, _ string, raw []byte) error {
			sends.Add(1)
			prior, err := m.LookupCommand(uid)
			if err != nil || prior == nil || prior.IssuedBy != actor || prior.RequestFingerprint == "" || prior.SiteID != 1 ||
				prior.TemplateID != tpl.ID || prior.TemplateRevision != tpl.Revision || prior.ReceiptStatus != receipt.StatusPending || len(raw) != 22 {
				t.Errorf("transmission before complete durable reservation: %+v err=%v bytes=%d", prior, err, len(raw))
			}
			return nil
		},
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			log, err := receipt.NewEngine(cfg).IssueCommand(req, actor)
			if err != nil || log.CommandUID != uid {
				t.Errorf("concurrent insert failed: %+v %v", log, err)
				return
			}
			if !log.IdempotentReplay {
				owners.Add(1)
			}
		}()
	}
	wg.Wait()
	if sends.Load() != 1 || owners.Load() != 1 {
		t.Fatalf("transmissions=%d owners=%d", sends.Load(), owners.Load())
	}
	// No update callback persisted a result, as after abrupt power loss.
	cfg.LookupCommand = m.LookupCommand
	restarted := receipt.NewEngine(cfg)
	got, err := restarted.IssueCommand(req, actor)
	if err != nil || !got.IdempotentReplay || got.ReceiptStatus != receipt.StatusSessionDisconnected {
		t.Fatalf("cold replay %+v err=%v", got, err)
	}
	bad := req
	bad.SlotValues = []float64{1, 0.61}
	_, err = restarted.IssueCommand(bad, actor)
	var paramErr *receipt.ParamValidationError
	if !errors.As(err, &paramErr) || paramErr.Code != "IDEMPOTENCY_KEY_CONFLICT" || sends.Load() != 1 {
		t.Fatalf("UID conflict: %v, sends=%d", err, sends.Load())
	}
	t.Logf("independent engines=16 reservations=%d transmissions=%d cold replay=%s changed payload=%s", owners.Load(), sends.Load(), got.ReceiptStatus, paramErr.Code)

	pending, err := m.LookupCommand(uid)
	if err != nil || pending == nil {
		t.Fatalf("lookup failed: %v", err)
	}
	stale := *pending
	stale.CommandUID = "stale-version"
	stale.TemplateRevision++
	if _, err := m.ReserveCommand(stale); !errors.Is(err, ErrForbiddenSiteGroup) {
		t.Fatalf("stale template allowed: %v", err)
	}
	if staleRow, err := m.LookupCommand(stale.CommandUID); err != nil || staleRow != nil {
		t.Fatalf("failed insert not rolled back: %+v %v", staleRow, err)
	}
	lost := *pending
	lost.CommandUID = "foreign-site"
	lost.IssuedBy = "operator_site_b"
	if _, err := m.ReserveCommand(lost); !errors.Is(err, ErrForbiddenSiteGroup) {
		t.Fatalf("foreign binding allowed: %v", err)
	}

	terminal := *pending
	terminal.StateVersion = 4
	terminal.ReceiptStatus = receipt.StatusAppliedConfirmed
	terminal.ReceiptLabel = receipt.LabelAppliedConfirmed
	terminal.Detail = "durable test"
	terminal.DuplicateReceipts = 1
	now := time.Now().UTC().Truncate(time.Microsecond)
	terminal.ConfirmedAt = &now
	late := *pending
	late.StateVersion = 3
	obsolete := terminal
	obsolete.StateVersion = 2
	obsolete.Detail = "earlier notification"
	// Recover a final callback that was only fsynced to the WAL before
	// shutdown, then verify the freshly seeded in-memory replay as well.
	if err := m.wal.Append(WALRecord{Kind: "command_log", RecordUID: uid, CommandLog: &terminal}); err != nil {
		t.Fatal(err)
	}
	seeded := receipt.NewEngine(cfg)
	m.AttachReceiptEngine(seeded)
	m.replayAndRestoreCommands(ctx)
	m.AttachReceiptEngine(nil)
	if restored := seeded.GetCommand(uid); restored.ReceiptStatus != terminal.ReceiptStatus || m.wal.Count() != 0 {
		t.Fatalf("WAL did not precede history warmup: %+v", restored)
	}
	for _, event := range []receipt.CommandLog{late, obsolete} {
		if err := m.persistWALRecordToPG(ctx, WALRecord{Kind: "command_log", CommandLog: &event}); err != nil {
			t.Fatal(err)
		}
	}
	current, err := m.LookupCommand(uid)
	if err != nil || current == nil || current.StateVersion != 4 || current.ReceiptStatus != terminal.ReceiptStatus ||
		current.Detail != terminal.Detail || current.ConfirmedAt == nil || !current.ConfirmedAt.Equal(now) || current.DuplicateReceipts != 1 {
		t.Fatalf("out of order audit updates: %+v %v", current, err)
	}
	replayed, err := receipt.NewEngine(cfg).IssueCommand(req, actor)
	if err != nil || !replayed.IdempotentReplay || replayed.ReceiptStatus != terminal.ReceiptStatus || sends.Load() != 1 {
		t.Fatalf("final result replay: %+v %v", replayed, err)
	}

	// A newer event from B must not push an older event from A off page 1.
	for i := range 3 {
		next := *pending
		next.CommandUID = []string{"page-one", "page-two", "page-other"}[i]
		next.IssuedAt = now.Add(time.Duration(i+1) * time.Second)
		if i == 2 {
			next.SiteID = 3
			next.DeviceAddr = "0x0301"
			next.IssuedBy = "operator_site_b"
		}
		if prior, err := m.ReserveCommand(next); err != nil || prior != nil {
			t.Fatalf("page setup: %+v %v", prior, err)
		}
	}
	for i, want := range []string{"page-two", "page-one", uid} {
		r, err := m.ListCommandLogsFor(ctx, actor, 1, i)
		if err != nil || len(r) != 1 || r[0].CommandUID != want || r[0].SiteID != 1 {
			t.Fatalf("page %d: %+v %v", i, r, err)
		}
		if i < 2 && r[0].ReceiptStatus != receipt.StatusSessionDisconnected {
			t.Fatal("orphan pending not marked unknown")
		}
	}
	if r, err := m.ListCommandLogsFor(ctx, "operator_site_b", 10, 0, "0101"); err != nil || len(r) != 0 {
		t.Fatalf("device filter crossed site: %+v %v", r, err)
	}

	for i, addr := range []string{"0x0101", "0x0301", ""} {
		anomaly := m.RecordAnomaly(protocol.FrameAnomalyLog{
			OccurredAt: now.Add(time.Duration(i+1) * time.Second), DeviceAddr: addr, SourceAddr: "127.0.0.1:12345",
			Reason: "test", Detail: "audit test", SiteID: 999,
		})
		if anomaly.SiteID != []int64{1, 3, 0}[i] {
			t.Fatalf("bad event attribution %+v", anomaly)
		}
		if err := m.persistWALRecordToPG(ctx, WALRecord{Kind: "anomaly", Anomaly: &anomaly}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		account, addr string
		siteID        int64
	}{{actor, "0x0101", 1}, {"operator_site_b", "0x0301", 3}, {"admin", "", 0}} {
		page, err := m.ListAnomaliesFor(ctx, tc.account, 1, 0)
		if err != nil || len(page) != 1 || page[0].SiteID != tc.siteID || page[0].DeviceAddr != tc.addr || page[0].Detail != "audit test" {
			t.Fatalf("anomalies for %s: %+v %v", tc.account, page, err)
		}
	}
	t.Log("command and anomaly RLS verified before pagination, unknown origins restricted to administrator")
}
