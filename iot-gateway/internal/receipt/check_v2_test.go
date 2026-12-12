package receipt

import (
	"iot-gateway/internal/protocol"
	"testing"
	"time"
)

func TestV2TemplateDelivery(t *testing.T) {
	for _, mode := range []string{"valid", "empty", "all-disabled", "deleted-binding", "shared-type-other-id"} {
		t.Run(mode, func(t *testing.T) {
			reg := protocol.NewDefaultRegistry()
			tid := protocol.DefaultTemplate14ID
			switch mode {
			case "empty":
				reg.ReplaceAll([]protocol.ProtocolTemplate{})
			case "all-disabled":
				a := reg.List()
				for i := range a {
					a[i].IsActive = false
				}
				reg.ReplaceAll(a)
			case "deleted-binding":
				tid = "deleted-id"
			case "shared-type-other-id":
				a := reg.List()
				for i := range a {
					if a[i].ID == tid {
						a[i].ID = "new-template"
					}
				}
				reg.ReplaceAll(a)
			}
			sent := 0
			engine := NewEngine(Config{Registry: reg, DefaultTimeout: 5 * time.Second,
				LookupTerminal: func(string) TerminalInfo {
					return TerminalInfo{Exists: true, Online: true, ActiveSessionID: "synthetic", TemplateID: tid, ProtocolVersion: protocol.Version14Plus4N}
				},
				SendFrameSession: func(dev, sid string, data []byte) error { sent += len(data); return nil },
			})
			result, err := engine.IssueCommand(SendCommandRequest{DeviceAddr: "0x0101", CmdHex: "0x0101", SlotValues: []float64{0, 0.61}, WaitMs: -1}, "test-operator")
			t.Logf("%s: registry=%d, active=%d, bound=%s, logged=%s, mock_bytes=%d err=%v", mode, len(reg.List()), len(reg.ActiveTemplates()), tid, result.TemplateID, sent, err)
			if mode == "valid" {
				if err != nil || sent != 22 {
					t.Errorf("positive control required 22 bytes, got %d, %v", sent, err)
				}
			} else {
				if err == nil || sent != 0 {
					t.Errorf("invalid binding should be rejected and transmit zero bytes, got %d", sent)
				}
				if (mode == "empty" || mode == "all-disabled") && len(reg.ActiveTemplates()) != 0 {
					t.Error("active templates should be empty")
				}
			}
		})
	}
}
