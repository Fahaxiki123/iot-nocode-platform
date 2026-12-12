package protocol

import (
	"testing"
)

func TestAuditBigEndianInteroperability(t *testing.T) {
	const example = "AA 55 00 16 01 01 01 01 00 2A 00 00 00 01 3E F5 C2 8F 92 E5 55 AA"
	tpl := DefaultTemplates()[0]
	tpl.Endianness = EndianBig
	raw, _ := EncodeFrame(tpl, 0x0101, 0x0101, 42, []float64{1, .48})
	r := PreviewHex(tpl, example)
	t.Logf("Go output=%s; JS output=%s; Go accepted JS=%v; reason=%s, len=%d", FormatHexSpaced(raw), example, r.Valid, r.AnomalyReason, r.FrameLen)
	if !r.Valid || FormatHexSpaced(raw) != example {
		t.Error("big-endian codecs disagree")
	}
}
