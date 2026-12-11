package protocol

import (
	"encoding/binary"
	"math"
	"testing"
)

// TestScenario1_HalfFrameFragmentation verifies Appendix Scenario 1:
// splitting a 14+4N frame across delayed half-frame TCP chunks (and 1-byte chunks) decodes 100% cleanly.
func TestScenario1_HalfFrameFragmentation(t *testing.T) {
	reg := NewDefaultRegistry()
	tpl14, ok := reg.Get(DefaultTemplate14ID)
	if !ok {
		t.Fatal("missing default 14+4N template")
	}

	raw, err := EncodeFrame(tpl14, 0x0001, CmdTelemetryReport, 42, []float64{24.5, 0.45, 132.0, 24.0, 1, 0, 120.1551, 30.8672})
	if err != nil {
		t.Fatalf("EncodeFrame failed: %v", err)
	}
	if len(raw) != 46 {
		t.Fatalf("expected FrameLen=46 (14+4*8), got %d", len(raw))
	}

	dec := NewStreamDecoder(reg, "127.0.0.1:50001", "tcp", nil)

	// First TCP chunk: partial 11 bytes (half-frame)
	frames1, anom1 := dec.Push(raw[:11])
	if len(frames1) != 0 || len(anom1) != 0 {
		t.Fatalf("expected 0 frames and 0 anomalies on half-frame chunk 1, got frames=%d anomalies=%d", len(frames1), len(anom1))
	}
	if dec.BufferedLen() != 11 {
		t.Fatalf("expected 11 buffered bytes, got %d", dec.BufferedLen())
	}

	// Second TCP chunk: remaining 35 bytes
	frames2, anom2 := dec.Push(raw[11:])
	if len(anom2) != 0 {
		t.Fatalf("unexpected anomalies on chunk 2: %+v", anom2)
	}
	if len(frames2) != 1 {
		t.Fatalf("expected 1 decoded frame after reassembly, got %d", len(frames2))
	}

	got := frames2[0]
	if got.DeviceAddr != "0001" || got.SeqID != 42 || got.SlotCount != 8 {
		t.Fatalf("unexpected header fields: addr=%s seq=%d slots=%d", got.DeviceAddr, got.SeqID, got.SlotCount)
	}
	if math.Abs(got.Values["temperature"]-24.5) > 1e-3 || !got.GPS.HasGPS || math.Abs(got.GPS.WGS84Lon-120.1551) > 1e-4 {
		t.Fatalf("unexpected decoded telemetry/GPS: values=%+v gps=%+v", got.Values, got.GPS)
	}

	// Also verify extreme 1-byte-at-a-time streaming
	decByte := NewStreamDecoder(reg, "127.0.0.1:50002", "tcp", nil)
	var total []*DecodedFrame
	for i := 0; i < len(raw); i++ {
		fs, as := decByte.Push(raw[i : i+1])
		if len(as) != 0 {
			t.Fatalf("unexpected anomaly at byte %d: %+v", i, as)
		}
		total = append(total, fs...)
	}
	if len(total) != 1 {
		t.Fatalf("expected 1 frame from 1-byte stream, got %d", len(total))
	}
}

// TestScenario2_StickyPacketWithTailBytesInPayload verifies Appendix Scenario 2:
// two concatenated 14+4N frames sent in one TCP packet where payload bytes intentionally contain 0x55 0xAA tail markers.
func TestScenario2_StickyPacketWithTailBytesInPayload(t *testing.T) {
	reg := NewDefaultRegistry()
	tpl14, _ := reg.Get(DefaultTemplate14ID)

	// Construct a float32 whose IEEE-754 little-endian representation contains 0x55, 0xAA, 0x55, 0xAA!
	// Wait: non-NaN IEEE-754 float32 with bytes 55 AA 15 42 -> 0x4215AA55 (~37.41634) has low bytes 0x55, 0xAA!
	collidingFloat := float64(math.Float32frombits(0x4215AA55))

	frameA, err := EncodeFrame(tpl14, 0x0001, CmdTelemetryReport, 201, []float64{collidingFloat, collidingFloat, 100.0, 24.0, 1, 0, 120.1551, 30.8672})
	if err != nil {
		t.Fatalf("encode frameA: %v", err)
	}
	// Confirm payload genuinely contains 0x55 0xAA inside Data segment!
	foundTailInPayload := false
	for i := 10; i+1 < len(frameA)-4; i++ {
		if frameA[i] == 0x55 && frameA[i+1] == 0xAA {
			foundTailInPayload = true
			break
		}
	}
	if !foundTailInPayload {
		t.Fatalf("expected frameA payload to contain 0x55 0xAA collision bytes: %s", FormatHexSpaced(frameA))
	}

	frameB, err := EncodeFrame(tpl14, 0x0002, CmdTelemetryReport, 202, []float64{19.25, 0.38, 88.5, 24.2, 0, 0, 118.4352, 29.8674})
	if err != nil {
		t.Fatalf("encode frameB: %v", err)
	}

	sticky := append(append([]byte{}, frameA...), frameB...)

	dec := NewStreamDecoder(reg, "127.0.0.1:50003", "tcp", nil)
	frames, anomalies := dec.Push(sticky)
	if len(anomalies) != 0 {
		t.Fatalf("expected 0 anomalies on sticky packet with payload 55AA, got %+v", anomalies)
	}
	if len(frames) != 2 {
		t.Fatalf("expected both concatenated frames decoded (2), got %d", len(frames))
	}
	if frames[0].DeviceAddr != "0001" || frames[0].SeqID != 201 {
		t.Fatalf("frame[0] mismatch: %+v", frames[0])
	}
	if frames[1].DeviceAddr != "0002" || frames[1].SeqID != 202 {
		t.Fatalf("frame[1] mismatch: %+v", frames[1])
	}
}

// TestScenario3_BadLengthAndCRCOneByteSlidingRecovery verifies Appendix Scenario 3:
// injecting FrameLen=10 (<14), FrameLen=900 (>512), non-4B-aligned FrameLen=19, bad CRC, and truncated fake header
// immediately followed by a valid 14+4N frame logs anomalies and recovers the valid frame via 1-byte sliding resync.
func TestScenario3_BadLengthAndCRCOneByteSlidingRecovery(t *testing.T) {
	reg := NewDefaultRegistry()
	tpl14, _ := reg.Get(DefaultTemplate14ID)

	// 1) FrameLen = 10 (< 14)
	badLen10 := []byte{0xAA, 0x55, 0x0A, 0x00, 0x01, 0x00, 0x01, 0x01, 0x55, 0xAA}

	// 2) FrameLen = 900 (> 512)
	var badLen900 [14]byte
	badLen900[0], badLen900[1] = 0xAA, 0x55
	binary.LittleEndian.PutUint16(badLen900[2:4], 900)
	badLen900[12], badLen900[13] = 0x55, 0xAA

	// 3) FrameLen = 19 (not 14+4N aligned)
	var badLen19 [14]byte
	badLen19[0], badLen19[1] = 0xAA, 0x55
	binary.LittleEndian.PutUint16(badLen19[2:4], 19)

	// 4) Corrupted CRC frame (valid length & tail, flipped CRC byte)
	validBase, err := EncodeFrame(tpl14, 0x0001, CmdControlDownlink, 301, []float64{1, 1})
	if err != nil {
		t.Fatalf("encode base: %v", err)
	}
	badCRC := append([]byte{}, validBase...)
	badCRC[len(badCRC)-4] ^= 0xFF

	// 5) Truncated fake 22-byte header (6 bytes) immediately preceding the real valid frame!
	// Only 1-byte sliding (NOT 22-byte skipping!) can avoid swallowing the valid frame that follows at byte 6!
	truncatedFake := []byte{0xAA, 0x55, 0x16, 0x00, 0xDE, 0xAD}

	// 6) Trailing valid 14+4N telemetry frame
	validTrailing, err := EncodeFrame(tpl14, 0x00B1, CmdTelemetryReport, 305, []float64{18.4, 0.49, 110.3, 24.3, 1, 0, 118.4352, 29.8674})
	if err != nil {
		t.Fatalf("encode trailing valid frame: %v", err)
	}

	var stream []byte
	stream = append(stream, badLen10...)
	stream = append(stream, badLen900[:]...)
	stream = append(stream, badLen19[:]...)
	stream = append(stream, badCRC...)
	stream = append(stream, truncatedFake...)
	stream = append(stream, validTrailing...)

	dec := NewStreamDecoder(reg, "127.0.0.1:50004", "tcp", nil)
	frames, anomalies := dec.Push(stream)

	if len(frames) != 1 {
		t.Fatalf("expected trailing valid frame to be recovered (1), got %d (anomalies=%+v)", len(frames), anomalies)
	}
	if frames[0].DeviceAddr != "00B1" || frames[0].SeqID != 305 {
		t.Fatalf("recovered wrong frame: %+v", frames[0])
	}

	reasonCounts := map[string]int{}
	for _, a := range anomalies {
		reasonCounts[a.Reason]++
	}
	if reasonCounts[AnomalyBadLength] < 3 {
		t.Fatalf("expected at least 3 bad_length anomalies (10, 900, 19), got %+v", reasonCounts)
	}
	if reasonCounts[AnomalyCRCMismatch] < 1 {
		t.Fatalf("expected at least 1 crc_mismatch anomaly, got %+v", reasonCounts)
	}
	if reasonCounts[AnomalyTailMismatch] < 1 {
		t.Fatalf("expected at least 1 tail_mismatch anomaly from truncated fake frame, got %+v", reasonCounts)
	}
}

// TestDualProtocol10NAndChecksumsAndGPS verifies legacy 10+4N framing, all 4 checksums, big/little endianness,
// NMEA ddmm degree-minute conversion, and GCJ02/BD09 -> WGS84 alignment.
func TestDualProtocol10NAndChecksumsAndGPS(t *testing.T) {
	algos := []string{ChecksumCRC16Modbus, ChecksumCRC16CCITT, ChecksumSUM16, ChecksumXOR16}
	endians := []string{EndianLittle, EndianBig}

	for _, algo := range algos {
		for _, endian := range endians {
			tpl := NormalizeTemplate(ProtocolTemplate{
				ID:           "tpl-test-10n",
				VersionType:  Version10Plus4N,
				HeaderHex:    "AA55",
				TailHex:      "55AA",
				Endianness:   endian,
				ChecksumAlgo: algo,
				IsActive:     true,
				Commands: []CommandDef{
					{
						CmdHex:        "0x1001",
						Name:          "10+4N DDMM GPS Report",
						ExpectedSlots: 3,
						Slots: []SlotDef{
							{SlotIndex: 0, FieldKey: "temperature", DataType: SlotTypeInt32, Scale: 0.1, Offset: 0, Unit: "°C"},
							{SlotIndex: 1, FieldKey: "lon", DataType: SlotTypeFloat32, Scale: 1.0, GpsRole: "lon", GpsFormat: GPSFormatDDMM, CoordSystem: CoordGCJ02},
							{SlotIndex: 2, FieldKey: "lat", DataType: SlotTypeFloat32, Scale: 1.0, GpsRole: "lat", GpsFormat: GPSFormatDDMM, CoordSystem: CoordGCJ02},
						},
					},
				},
			})

			// 120 deg 09.306 min = 12009.306 -> 120.1551 deg; 30 deg 52.032 min = 3052.032 -> 30.8672 deg
			raw, err := EncodeFrame(tpl, 0x00A1, 0x1001, 0, []float64{23.5, 12009.306, 3052.032})
			if err != nil {
				t.Fatalf("[%s/%s] EncodeFrame 10+4N failed: %v", algo, endian, err)
			}
			if len(raw) != 22 {
				t.Fatalf("[%s/%s] expected 10+4*3 = 22 bytes, got %d", algo, endian, len(raw))
			}

			df, reason, err := DecodeExactFrame(tpl, raw)
			if err != nil || reason != "" {
				t.Fatalf("[%s/%s] DecodeExactFrame failed: reason=%s err=%v", algo, endian, reason, err)
			}
			if df.DeviceAddr != "00A1" || math.Abs(df.Values["temperature"]-23.5) > 1e-3 {
				t.Fatalf("[%s/%s] unexpected 10+4N values: %+v", algo, endian, df.Values)
			}
			if !df.GPS.HasGPS {
				t.Fatalf("[%s/%s] expected GPS extracted", algo, endian)
			}
			// Raw decimal degrees should be ~120.1551, 30.8672 and GCJ02->WGS84 shifted slightly (~0.002..0.006 deg)
			if math.Abs(df.GPS.RawLon-120.1551) > 1e-3 || math.Abs(df.GPS.RawLat-30.8672) > 1e-3 {
				t.Fatalf("[%s/%s] DDMM conversion mismatch: %+v", algo, endian, df.GPS)
			}
			if df.GPS.WGS84Lon == df.GPS.RawLon || math.Abs(df.GPS.WGS84Lon-df.GPS.RawLon) > 0.02 {
				t.Fatalf("[%s/%s] expected GCJ02->WGS84 delta shift, got raw=%f wgs=%f", algo, endian, df.GPS.RawLon, df.GPS.WGS84Lon)
			}

			prev := PreviewHex(tpl, FormatHexSpaced(raw))
			if !prev.Valid || !prev.ChecksumValid || !prev.TailValid {
				t.Fatalf("[%s/%s] PreviewHex should be valid: %+v", algo, endian, prev)
			}
		}
	}
}
