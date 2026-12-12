package receipt

import (
	"bytes"
	"iot-gateway/internal/protocol"
	"testing"
	"time"
)

func auditSetup(tplid, version string) (*Engine, *protocol.Registry, *[][]byte) {
	reg := protocol.NewDefaultRegistry()
	var sends [][]byte
	eng := NewEngine(Config{
		Registry: reg, DefaultTimeout: 5 * time.Second,
		LookupTerminal: func(string) TerminalInfo {
			return TerminalInfo{Exists: true, Online: true, ActiveSessionID: "A", TemplateID: tplid, ProtocolVersion: version}
		},
		SendFrameSession: func(dev, sid string, b []byte) error { sends = append(sends, b); return nil },
	})
	return eng, reg, &sends
}
func TestAuditLegacyEcho(t *testing.T) {
	eng, reg, ss := auditSetup(protocol.DefaultTemplate10ID, protocol.Version10Plus4N)
	cmd, err := eng.IssueCommand(SendCommandRequest{DeviceAddr: "0203", CmdHex: "0102", SlotValues: []float64{1}, WaitMs: -1}, "op")
	if err != nil {
		t.Fatal(err)
	}
	sd := protocol.NewStreamDecoder(reg, "unit", "tcp", func(dev string) protocol.DeviceBinding {
		return protocol.DeviceBinding{Bound: dev == "0x0203", TemplateID: protocol.DefaultTemplate10ID, ProtocolVersion: protocol.Version10Plus4N}
	})
	frames, anoms := sd.PushAt((*ss)[0], cmd.IssuedAt.Add(50*time.Millisecond))
	if len(frames) != 1 {
		t.Fatal(anoms)
	}
	f := frames[0]
	receipt := eng.OnIncomingFrame(f, "A")
	log := eng.GetCommand(cmd.CommandUID)
	t.Logf("NO uplink, only exact echo: decoded direction=%s, fields=%v, status=%s, routed_to_telemetry=%v", f.Direction, f.Values, log.ReceiptStatus, !receipt)
	if log.ReceiptStatus == StatusVerifiedReadback {
		t.Error("echo was treated as verified readback")
	}
}
func TestAuditSupersededReplay(t *testing.T) {
	eng, _, ss := auditSetup(protocol.DefaultTemplate14ID, protocol.Version14Plus4N)
	prev, err := eng.IssueCommand(SendCommandRequest{DeviceAddr: "0101", CmdHex: "0101", SlotValues: []float64{1, 0.6}, WaitMs: -1}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	cur, err := eng.IssueCommand(SendCommandRequest{DeviceAddr: "0101", CmdHex: "0101", SlotValues: []float64{0, 0.6}, WaitMs: -1}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	issued, err := eng.IssueCommand(SendCommandRequest{DeviceAddr: "0101", RetryOfCommandUID: prev.CommandUID, WaitMs: -1}, "bob")
	t.Logf("first seq=%d retry status=%s issuedBy=%s; second seq=%d status=%s; total writes=%d; err=%v", prev.SeqID, issued.ReceiptStatus, issued.IssuedBy, cur.SeqID, eng.GetCommand(cur.CommandUID).ReceiptStatus, len(*ss), err)
	if len(*ss) > 2 && bytes.Equal((*ss)[0], (*ss)[2]) {
		t.Error("exact stale command was re-sent")
	}
}
func TestAuditLegacyExpectedValue(t *testing.T) {
	eng, reg, _ := auditSetup(protocol.DefaultTemplate10ID, protocol.Version10Plus4N)
	zero := 0.0
	cmd, err := eng.IssueCommand(SendCommandRequest{DeviceAddr: "0203", CmdHex: "0102", SlotValues: []float64{1}, ExpectedValue: &zero, WaitMs: -1}, "op")
	if err != nil {
		t.Fatal(err)
	}
	tpl, _ := reg.GetStrict(protocol.DefaultTemplate10ID)
	b, _ := protocol.EncodeFrame(tpl, 0x0203, 0x0003, 0, []float64{0})
	f, _, _ := protocol.DecodeExactFrame(tpl, b)
	f.ReceivedAt = cmd.IssuedAt.Add(time.Millisecond)
	eng.OnIncomingFrame(f, "A")
	log := eng.GetCommand(cmd.CommandUID)
	t.Logf("request=1, expectedValue=0, fields=%v, status=%s", f.Values, log.ReceiptStatus)
	if log.ReceiptStatus == StatusVerifiedReadback {
		t.Error("opposite state was treated as verified readback")
	}
}
func TestAuditIntegerCoercion(t *testing.T) {
	eng, reg, ss := auditSetup("enum", protocol.Version14Plus4N)
	tpl := reg.Upsert(protocol.ProtocolTemplate{ID: "enum", IsActive: true, VersionType: protocol.Version14Plus4N, Commands: []protocol.CommandDef{{CmdHex: "0103", Direction: "downlink", Slots: []protocol.SlotDef{{FieldKey: "mode", DataType: "uint32", EnumLabels: map[string]string{"1": "A", "3": "B"}}}}}})
	var accepted int
	for _, v := range []float64{2, 2.6, 4294967296} {
		_, err := eng.IssueCommand(SendCommandRequest{DeviceAddr: "0101", CmdHex: "0103", SlotValues: []float64{v}, WaitMs: -1}, "op")
		if err != nil {
			t.Log(err)
			continue
		}
		f, _, _ := protocol.DecodeExactFrame(tpl, (*ss)[len(*ss)-1])
		accepted++
		t.Logf("mode enum permits 1 or 3, requested=%v; encoded=%v", v, f.Values["mode"])
	}
	if accepted > 0 {
		t.Errorf("accepted %d invalid enum/type requests", accepted)
	}
}
func TestAuditBinding(t *testing.T) {
	reg := protocol.NewDefaultRegistry()
	lookup := func(dev string) protocol.DeviceBinding {
		return protocol.DeviceBinding{Bound: dev == "0x0203", TemplateID: protocol.DefaultTemplate10ID, ProtocolVersion: protocol.Version10Plus4N}
	}
	tpl14, _ := reg.GetStrict(protocol.DefaultTemplate14ID)
	b, _ := protocol.EncodeFrame(tpl14, 0x0203, 0x0001, 1, []float64{12, 0.2, 23, 12, 1, 0, 120, 33})
	sd := protocol.NewStreamDecoder(reg, "unit", "tcp", lookup)
	tcp, ta := sd.PushAt(b, time.Now())
	udp, ua := protocol.DecodeDatagram(reg, "unit", b, lookup)
	t.Logf("device 0203 bound 10+4N; 14+4N packet accepted tcp=%d udp=%d anomalies=%d/%d", len(tcp), len(udp), len(ta), len(ua))
	if len(tcp)+len(udp) > 0 {
		t.Error("frame did not match binding")
	}
}
func TestAuditSplitLegacy(t *testing.T) {
	reg := protocol.NewDefaultRegistry()
	tpl10, _ := reg.GetStrict(protocol.DefaultTemplate10ID)
	b, _ := protocol.EncodeFrame(tpl10, 0x0204, 0x0002, 0, []float64{12, 0.2, 23, 1})
	for i := 3; i <= 6; i++ {
		sd := protocol.NewStreamDecoder(reg, "unit", "tcp", func(string) protocol.DeviceBinding { return protocol.DeviceBinding{} })
		now := time.Now()
		first, a := sd.PushAt(b[:i], now)
		second, aa := sd.PushAt(b[i:], now.Add(time.Millisecond))
		t.Logf("new unbound legacy, cut after byte %d, decoded=%d anomalies=%v %v", i, len(first)+len(second), a, aa)
		if len(first)+len(second) != 1 {
			t.Errorf("lost valid frame split=%d", i)
		}
	}
}
