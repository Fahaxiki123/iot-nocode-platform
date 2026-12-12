package receipt

import (
	"encoding/json"
	"iot-gateway/internal/protocol"
	"testing"
	"time"
)

func TestAuditMissingSwitch(t *testing.T) {
	e, reg, packets := auditSetup(protocol.DefaultTemplate14ID, protocol.Version14Plus4N)
	var request SendCommandRequest
	err := json.Unmarshal([]byte(`{"deviceAddr":"0x0101","cmdHex":"0x0101","slotValues":[null,0.61],"waitMs":-1}`), &request)
	if err != nil {
		return
	}
	_, err = e.IssueCommand(request, "mock")
	if len(*packets) > 0 {
		tpl, _ := reg.GetStrict(protocol.DefaultTemplate14ID)
		f, _, ok := protocol.DecodeExactFrame(tpl, (*packets)[0])
		if f == nil {
			t.Fatal("nonempty packet", ok)
		}
		t.Errorf("Expected no packet on null. Observed %d bytes, %v, status err=%v", len((*packets)[0]), f.Values, err)
	}
}
func TestAuditConflictingSwitchFeedback(t *testing.T) {
	e, reg, _ := auditSetup("lamp", protocol.Version14Plus4N)
	tpl := reg.Upsert(protocol.ProtocolTemplate{ID: "lamp", VersionType: protocol.Version14Plus4N, IsActive: true, Commands: []protocol.CommandDef{
		{CmdHex: "0104", Direction: "downlink", IsControl: true, PairedCmdHex: "8104", Slots: []protocol.SlotDef{{FieldKey: "target_light", DataType: "uint32", ControlKind: "switch"}}},
		{CmdHex: "8104", Direction: "receipt", IsReceipt: true, PairedCmdHex: "0104", Slots: []protocol.SlotDef{{FieldKey: "exec_code", DataType: "uint32"}, {SlotIndex: 1, FieldKey: "applied_light", DataType: "uint32"}}},
	}})
	command, err := e.IssueCommand(SendCommandRequest{DeviceAddr: "0101", CmdHex: "0104", SlotValues: []float64{1}, WaitMs: -1}, "mock")
	if err != nil {
		t.Fatal(err)
	}
	bytes, err := protocol.EncodeFrame(tpl, 0x0101, 0x8104, command.SeqID, []float64{1, 0})
	if err != nil {
		t.Fatal(err)
	}
	ack, _, _ := protocol.DecodeExactFrame(tpl, bytes)
	if ack == nil {
		t.Fatal("invalid test data")
	}
	ack.ReceivedAt = command.IssuedAt.Add(time.Millisecond)
	e.OnIncomingFrame(ack, "A")
	log := e.GetCommand(command.CommandUID)
	if log.ReceiptStatus == StatusAppliedConfirmed {
		t.Errorf("Expected a readback mismatch for lamp=1, actual %v reported %s", ack.Values, log.ReceiptStatus)
	}
}
