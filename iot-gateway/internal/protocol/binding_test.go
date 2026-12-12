package protocol

import (
	"testing"
	"time"
)

func TestDisabledBoundTemplateNeverUsesSameVersion(t *testing.T) {
	reg := NewDefaultRegistry()
	tpl, _ := reg.GetStrict(DefaultTemplate14ID)
	tpl.ID = "disabled"
	tpl.IsActive = false
	reg.Upsert(tpl)
	raw, err := EncodeFrame(tpl, 0x0204, CmdTelemetryReport14, 1, []float64{23, .3, 1, 2, 1, 0, 120, 31})
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(dev string) DeviceBinding {
		return DeviceBinding{Bound: true, ProtocolVersion: Version14Plus4N, TemplateID: tpl.ID}
	}
	frames, logs := DecodeDatagram(reg, "local", raw, lookup)
	if len(frames) != 0 || len(logs) != 1 || logs[0].Reason != AnomalyBindingMismatch {
		t.Fatalf("wrong UDP template accepted: %+v %+v", frames, logs)
	}
	d := NewStreamDecoder(reg, "local", "tcp", lookup)
	frames, logs = d.Push(raw)
	if len(frames) != 0 || len(logs) != 1 || logs[0].Reason != AnomalyBindingMismatch {
		t.Fatalf("wrong TCP template accepted: %+v %+v", frames, logs)
	}
}

func TestBigEndianFragmentedAndDatagramBound(t *testing.T) {
	reg := NewDefaultRegistry()
	tpl, _ := reg.GetStrict(DefaultTemplate14ID)
	tpl.ID = "big"
	tpl.Endianness = EndianBig
	reg.Upsert(tpl)
	raw, err := EncodeFrame(tpl, 0x1234, CmdTelemetryReport14, 0x2345, []float64{23, .3, 1, 2, 1, 0, 120, 31})
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(dev string) DeviceBinding {
		return DeviceBinding{Bound: dev == "0x1234", ProtocolVersion: Version14Plus4N, TemplateID: tpl.ID}
	}
	check := func(frames []*DecodedFrame, logs []FrameAnomalyLog) {
		t.Helper()
		if len(logs) != 0 || len(frames) != 1 || frames[0].TemplateID != tpl.ID || frames[0].DeviceAddr != "0x1234" || frames[0].SeqID != 0x2345 {
			t.Fatalf("unexpected endian frame: %+v %+v", frames, logs)
		}
	}
	check(DecodeDatagram(reg, "local", raw, lookup))
	for i := 1; i < len(raw); i++ {
		d := NewStreamDecoder(reg, "local", "tcp", lookup)
		if fs, logs := d.Push(raw[:i]); len(fs)+len(logs) != 0 {
			t.Fatalf("premature decode at %d: %+v", i, logs)
		}
		check(d.Push(raw[i:]))
	}
}

func TestAllUnboundLegacySplitPoints(t *testing.T) {
	reg := NewDefaultRegistry()
	tpl, _ := reg.GetStrict(DefaultTemplate10ID)
	now := time.Now()
	for _, addr := range []uint16{10, 19, 46, 900, 0x0204} {
		raw, err := EncodeFrame(tpl, addr, CmdLegacyReport4, 0, []float64{23.1, .28, 24, 1})
		if err != nil {
			t.Fatal(err)
		}
		for i := 1; i < len(raw); i++ {
			d := NewStreamDecoder(reg, "local", "tcp", nil)
			if f, a := d.PushAt(raw[:i], now); len(f)+len(a) != 0 {
				t.Fatalf("first chunk rejected addr=%04x split=%d: %+v", addr, i, a)
			}
			f, a := d.PushAt(raw[i:], now.Add(time.Millisecond))
			if len(f) != 1 || len(a) != 0 || f[0].DeviceAddrID != addr {
				t.Fatalf("wrong frame addr=%04x split=%d: %+v", addr, i, a)
			}
		}
	}
}

func BenchmarkDecodeExactFrame(b *testing.B) {
	tpl := DefaultTemplates()[0]
	raw, _ := EncodeFrame(tpl, 0x0101, CmdTelemetryReport14, 0, []float64{24.6, .42, 128.5, 380.2, 1, 0, 120.1551, 30.2741})
	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := DecodeExactFrame(tpl, raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkStreamDecoder(b *testing.B) {
	reg := NewDefaultRegistry()
	tpl, _ := reg.GetStrict(DefaultTemplate14ID)
	raw, _ := EncodeFrame(tpl, 0x0101, CmdTelemetryReport14, 0, []float64{24.6, .42, 128.5, 380.2, 1, 0, 120.1551, 30.2741})
	d := NewStreamDecoder(reg, "bench", "tcp", func(addr string) DeviceBinding {
		return DeviceBinding{Bound: true, ProtocolVersion: Version14Plus4N, TemplateID: DefaultTemplate14ID}
	})
	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if f, a := d.Push(raw); len(f) != 1 || len(a) != 0 {
			b.Fatalf("invalid decode: %+v", a)
		}
	}
}

func TestLegacyAddressNeverUsesOpaqueSuffix(t *testing.T) {
	for _, opaque := range []string{"T-0001", "DEV-1", "65537", "0x10001", "00001", "R1"} {
		if NormalizeDeviceAddr(opaque) == "0x0001" {
			t.Errorf("aliased address %q", opaque)
		}
		if _, err := ParseDeviceAddrUint16(opaque); err == nil {
			t.Errorf("legacy wire accepted %q", opaque)
		}
	}
	for _, legacy := range []string{"1", "0001", "0X01", "0x0001"} {
		if NormalizeDeviceAddr(legacy) != "0x0001" {
			t.Errorf("bad address %q", legacy)
		}
	}
}
