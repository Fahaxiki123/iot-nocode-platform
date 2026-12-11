package protocol

import (
	"encoding/binary"
	"math"
	"sync"
	"testing"
	"time"
)

// TestScenario1_HalfFrameFragmentation verifies Appendix Scenario 1:
// splitting a 14+4N frame across delayed half-frame TCP chunks (and 1-byte chunks) decodes 100% cleanly.
func TestScenario1_HalfFrameFragmentation(t *testing.T) {
	reg := NewDefaultRegistry()
	tpl14, ok := reg.Get(DefaultTemplate14ID)
	if !ok {
		t.Fatal("missing default 14+4N template")
	}

	raw, err := EncodeFrame(tpl14, 0x0101, CmdTelemetryReport14, 42, []float64{24.5, 0.45, 132.0, 24.0, 1, 0, 120.1551, 30.8672})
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
	if got.DeviceAddr != "0x0101" || got.SeqID != 42 || got.SlotCount != 8 {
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

	// IEEE-754 float32 0x4215AA55 (~37.41634) has little-endian low bytes 0x55, 0xAA!
	collidingFloat := float64(math.Float32frombits(0x4215AA55))

	frameA, err := EncodeFrame(tpl14, 0x0101, CmdTelemetryReport14, 201, []float64{collidingFloat, collidingFloat, 100.0, 24.0, 1, 0, 120.1551, 30.8672})
	if err != nil {
		t.Fatalf("encode frameA: %v", err)
	}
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

	frameB, err := EncodeFrame(tpl14, 0x0102, CmdTelemetryReport14, 202, []float64{19.25, 0.38, 88.5, 24.2, 0, 0, 118.4352, 29.8674})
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
	if frames[0].DeviceAddr != "0x0101" || frames[0].SeqID != 201 {
		t.Fatalf("frame[0] mismatch: %+v", frames[0])
	}
	if frames[1].DeviceAddr != "0x0102" || frames[1].SeqID != 202 {
		t.Fatalf("frame[1] mismatch: %+v", frames[1])
	}
}

// TestScenario3_BadLengthAndCRCOneByteSlidingRecovery verifies Appendix Scenario 3:
// injecting FrameLen=10 (<14), FrameLen=900 (>512), non-4B-aligned FrameLen=19, bad CRC, and truncated fake header
// immediately followed by a valid 14+4N frame logs anomalies and recovers the valid frame via 1-byte sliding resync.
func TestScenario3_BadLengthAndCRCOneByteSlidingRecovery(t *testing.T) {
	reg := NewDefaultRegistry()
	tpl14, _ := reg.Get(DefaultTemplate14ID)

	badLen10 := []byte{0xAA, 0x55, 0x0A, 0x00, 0x01, 0x01, 0x01, 0x00, 0x55, 0xAA}

	var badLen900 [14]byte
	badLen900[0], badLen900[1] = 0xAA, 0x55
	binary.LittleEndian.PutUint16(badLen900[2:4], 900)
	badLen900[12], badLen900[13] = 0x55, 0xAA

	var badLen19 [14]byte
	badLen19[0], badLen19[1] = 0xAA, 0x55
	binary.LittleEndian.PutUint16(badLen19[2:4], 19)

	validBase, err := EncodeFrame(tpl14, 0x0101, CmdControlDownlink14, 301, []float64{1, 0.48})
	if err != nil {
		t.Fatalf("encode base: %v", err)
	}
	badCRC := append([]byte{}, validBase...)
	badCRC[len(badCRC)-4] ^= 0xFF

	truncatedFake := []byte{0xAA, 0x55, 0x16, 0x00, 0xDE, 0xAD}

	validTrailing, err := EncodeFrame(tpl14, 0x0301, CmdTelemetryReport14, 305, []float64{18.4, 0.49, 110.3, 24.3, 1, 0, 118.4352, 29.8674})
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
	if frames[0].DeviceAddr != "0x0301" || frames[0].SeqID != 305 {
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

// TestTruncatedLegalFrameLen502BAssemblyTimeoutAndRecovery verifies Review Finding #10:
// a truncated frame declaring a legal 14+4N FrameLen=502 (14 + 4*122 <= 512) followed by a valid 46B frame
// does NOT stall subsequent frames forever: after 500ms assemblyTimeout, ExpireStale logs incomplete_frame_timeout
// and slides 1 byte to recover the trailing 46B valid frame!
func TestTruncatedLegalFrameLen502BAssemblyTimeoutAndRecovery(t *testing.T) {
	reg := NewDefaultRegistry()
	tpl14, _ := reg.Get(DefaultTemplate14ID)

	// 20-byte truncated packet declaring legal FrameLen = 502 (0x01F6)
	truncated502 := make([]byte, 20)
	truncated502[0], truncated502[1] = 0xAA, 0x55
	binary.LittleEndian.PutUint16(truncated502[2:4], 502) // legal 14 + 4*122!
	binary.LittleEndian.PutUint16(truncated502[4:6], 0x0101)
	binary.LittleEndian.PutUint16(truncated502[6:8], CmdTelemetryReport14)

	valid46, err := EncodeFrame(tpl14, 0x0101, CmdTelemetryReport14, 555, []float64{22.4, 0.42, 385.6, 381.2, 1, 0, 120.1086, 30.8924})
	if err != nil {
		t.Fatalf("EncodeFrame: %v", err)
	}

	combined := append(append([]byte{}, truncated502...), valid46...)
	t0 := time.Now().UTC()

	dec := NewStreamDecoderWithTimeout(reg, "127.0.0.1:50010", "tcp", nil, 500*time.Millisecond)

	// At t0: total buffer is 66B (< 502B), so decoder waits inside assembly window without mis-cutting.
	f0, a0 := dec.PushAt(combined, t0)
	if len(f0) != 0 || len(a0) != 0 {
		t.Fatalf("at t0 expected wait (0 frames, 0 anomalies), got frames=%d anomalies=%+v", len(f0), a0)
	}

	// At t0 + 200ms (< 500ms): still within assembly window.
	f200, a200 := dec.ExpireStale(t0.Add(200 * time.Millisecond))
	if len(f200) != 0 || len(a200) != 0 {
		t.Fatalf("at t0+200ms expected wait, got frames=%d anomalies=%+v", len(f200), a200)
	}

	// At t0 + 550ms (> 500ms): deadline expires! Must emit incomplete_frame_timeout, slide 1 byte, and recover valid46!
	f550, a550 := dec.ExpireStale(t0.Add(550 * time.Millisecond))
	if len(a550) != 1 || a550[0].Reason != AnomalyIncompleteFrameTimeout {
		t.Fatalf("expected 1 incomplete_frame_timeout anomaly at t0+550ms, got %+v", a550)
	}
	if len(f550) != 1 || f550[0].SeqID != 555 || f550[0].DeviceAddr != "0x0101" {
		t.Fatalf("expected valid 46B frame SeqID=555 to be recovered after timeout slide, got %+v", f550)
	}
}

// TestDeviceBoundTemplateLookupNoFallbackSlotsNaNAndUDPBounds verifies Review Findings #10, #11 & #32:
// 1) Device-bound 10+4N vs 14+4N template lookup (including fragmented 10+4N TCP wait)
// 2) Unknown Cmd rejection (no fallbackSlots!)
// 3) IEEE-754 NaN / ±Inf float32 payload rejection with invalid_float_nan_inf
// 4) UDP datagram oversize & truncated anomaly detection.
func TestDeviceBoundTemplateLookupNoFallbackSlotsNaNAndUDPBounds(t *testing.T) {
	reg := NewDefaultRegistry()
	tpl14, _ := reg.Get(DefaultTemplate14ID)
	tpl10, _ := reg.Get(DefaultTemplate10ID)

	lookup := func(deviceAddr string) DeviceBinding {
		if NormalizeDeviceAddr(deviceAddr) == "0x0203" {
			return DeviceBinding{Bound: true, ProtocolVersion: Version10Plus4N, TemplateID: DefaultTemplate10ID}
		}
		if NormalizeDeviceAddr(deviceAddr) == "0x0101" {
			return DeviceBinding{Bound: true, ProtocolVersion: Version14Plus4N, TemplateID: DefaultTemplate14ID}
		}
		return DeviceBinding{Bound: false}
	}

	// 1) Fragmented 10+4N frame on bound terminal 0x0203 followed by 14+4N frame on 0x0101
	raw10, err := EncodeFrame(tpl10, 0x0203, CmdLegacyReport4, 0, []float64{23.1, 0.28, 380.0, 1})
	if err != nil || len(raw10) != 26 {
		t.Fatalf("expected 26B 10+4N frame, got len=%d err=%v", len(raw10), err)
	}
	raw14, _ := EncodeFrame(tpl14, 0x0101, CmdTelemetryReport14, 77, []float64{22.4, 0.42, 385.6, 381.2, 1, 0, 120.1086, 30.8924})

	dec := NewStreamDecoder(reg, "127.0.0.1:50011", "tcp", lookup)
	if fs, as := dec.Push(raw10[:9]); len(fs) != 0 || len(as) != 0 {
		t.Fatalf("expected fragmented 10+4N half-frame to wait cleanly, got fs=%d as=%+v", len(fs), as)
	}
	fs, as := dec.Push(append(append([]byte{}, raw10[9:]...), raw14...))
	if len(as) != 0 || len(fs) != 2 {
		t.Fatalf("expected 2 clean frames (10+4N + 14+4N) and 0 anomalies, got fs=%d as=%+v", len(fs), as)
	}
	if fs[0].VersionType != Version10Plus4N || fs[0].DeviceAddr != "0x0203" || fs[0].GPS.HasGPS {
		t.Fatalf("unexpected 10+4N frame: %+v", fs[0])
	}
	if fs[1].VersionType != Version14Plus4N || fs[1].DeviceAddr != "0x0101" || fs[1].SeqID != 77 {
		t.Fatalf("unexpected 14+4N frame: %+v", fs[1])
	}

	// 2) Unknown command 0x9999 MUST be rejected (no fallbackSlots!)
	unknownCmdFrame := make([]byte, 18)
	unknownCmdFrame[0], unknownCmdFrame[1] = 0xAA, 0x55
	binary.LittleEndian.PutUint16(unknownCmdFrame[2:4], 18)
	binary.LittleEndian.PutUint16(unknownCmdFrame[4:6], 0x0101)
	binary.LittleEndian.PutUint16(unknownCmdFrame[6:8], 0x9999)
	binary.LittleEndian.PutUint16(unknownCmdFrame[8:10], 1)
	crcU := ComputeChecksum(ChecksumCRC16Modbus, EndianLittle, unknownCmdFrame[:14])
	chkU := EncodeChecksum(ChecksumCRC16Modbus, EndianLittle, crcU)
	copy(unknownCmdFrame[14:16], chkU[:])
	unknownCmdFrame[16], unknownCmdFrame[17] = 0x55, 0xAA

	_, reasonU, errU := DecodeExactFrame(tpl14, unknownCmdFrame)
	if errU == nil || reasonU != AnomalyUnknownCmd {
		t.Fatalf("expected unknown_cmd rejection without fallbackSlots, got reason=%q err=%v", reasonU, errU)
	}

	// 3) NaN float32 in slot 0 MUST be rejected as invalid_float_nan_inf
	nanFrame := append([]byte{}, raw14...)
	binary.LittleEndian.PutUint32(nanFrame[10:14], 0x7FC00001) // quiet NaN
	crcNaN := ComputeChecksum(ChecksumCRC16Modbus, EndianLittle, nanFrame[:42])
	chkNaN := EncodeChecksum(ChecksumCRC16Modbus, EndianLittle, crcNaN)
	copy(nanFrame[42:44], chkNaN[:])

	_, reasonNaN, errNaN := DecodeExactFrame(tpl14, nanFrame)
	if errNaN == nil || reasonNaN != AnomalyInvalidFloat {
		t.Fatalf("expected invalid_float_nan_inf for IEEE-754 NaN payload, got reason=%q err=%v", reasonNaN, errNaN)
	}

	// 4) UDP oversize (>512B) & UDP truncated datagrams
	_, anomOver := DecodeDatagram(reg, "127.0.0.1:60001", make([]byte, 600), lookup)
	if len(anomOver) != 1 || anomOver[0].Reason != AnomalyUDPOversize {
		t.Fatalf("expected udp_oversize anomaly, got %+v", anomOver)
	}
	_, anomTrunc := DecodeDatagram(reg, "127.0.0.1:60002", raw14[:20], lookup)
	if len(anomTrunc) != 1 || anomTrunc[0].Reason != AnomalyUDPTruncated {
		t.Fatalf("expected udp_truncated anomaly, got %+v", anomTrunc)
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
			if df.DeviceAddr != "0x00A1" || math.Abs(df.Values["temperature"]-23.5) > 1e-3 {
				t.Fatalf("[%s/%s] unexpected 10+4N values: addr=%s vals=%+v", algo, endian, df.DeviceAddr, df.Values)
			}
			if !df.GPS.HasGPS {
				t.Fatalf("[%s/%s] expected GPS extracted", algo, endian)
			}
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

// TestConcurrentDecodeAndRegistryHotReloadNoDataRace proves v2.0.1 Deliverable #1:
// Registry returns deep-cloned immutable templates and NormalizeTemplate/DecodeExactFrame/EncodeFrame
// never mutate shared slice backing arrays concurrently under `go test -race`.
func TestConcurrentDecodeAndRegistryHotReloadNoDataRace(t *testing.T) {
	reg := NewDefaultRegistry()
	tpl14, ok := reg.GetStrict(DefaultTemplate14ID)
	if !ok {
		t.Fatal("missing default 14+4N template")
	}
	raw14, err := EncodeFrame(tpl14, 0x0101, CmdTelemetryReport14, 42, []float64{24.5, 0.52, 320.0, 380.0, 1, 0, 120.11, 30.89})
	if err != nil {
		t.Fatalf("encode 14+4N: %v", err)
	}
	tpl10, _ := reg.GetStrict(DefaultTemplate10ID)
	raw10, err := EncodeFrame(tpl10, 0x0203, CmdLegacyReport4, 0, []float64{21.2, 0.31, 379.5, 1})
	if err != nil {
		t.Fatalf("encode 10+4N: %v", err)
	}

	var wg sync.WaitGroup
	for w := 0; w < 24; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				if cur14, ok := reg.GetStrict(DefaultTemplate14ID); ok {
					if _, _, dErr := DecodeExactFrame(cur14, raw14); dErr != nil {
						t.Errorf("worker %d decode14 failed: %v", id, dErr)
						return
					}
					if _, eErr := EncodeFrame(cur14, 0x0101, CmdControlDownlink14, uint16(i+1), []float64{1, 0.55}); eErr != nil {
						t.Errorf("worker %d encode14 failed: %v", id, eErr)
						return
					}
				}
				if cur10, ok := reg.GetStrict(DefaultTemplate10ID); ok {
					if _, _, dErr := DecodeExactFrame(cur10, raw10); dErr != nil {
						t.Errorf("worker %d decode10 failed: %v", id, dErr)
						return
					}
				}
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				list := reg.List()
				reg.ReplaceAll(list)
				if cur, ok := reg.GetStrict(DefaultTemplate14ID); ok {
					cur.Name = "hot-reloaded-template"
					reg.Upsert(cur)
				}
			}
		}()
	}
	wg.Wait()
}

// TestCoexistingLegacy0x002EAndNew46ByteFrames proves v2.0.1 Deliverable #3:
// When a bound 10+4N device uses address 0x002E (LE bytes [0x2E, 0x00] == 46), BOTH TCP (concatenated
// and 1-byte fragmented) and UDP unambiguously decode BOTH the 10+4N 0x002E 26B frame AND a 14+4N 46B
// 8-slot telemetry frame without misframing or dropping either frame.
func TestCoexistingLegacy0x002EAndNew46ByteFrames(t *testing.T) {
	reg := NewDefaultRegistry()
	tpl10, _ := reg.GetStrict(DefaultTemplate10ID)
	tpl14, _ := reg.GetStrict(DefaultTemplate14ID)

	frame10, err := EncodeFrame(tpl10, 0x002E, CmdLegacyReport4, 0, []float64{22.0, 0.35, 380.0, 1})
	if err != nil {
		t.Fatalf("encode 10+4N 0x002E: %v", err)
	}
	if len(frame10) != 26 || frame10[2] != 0x2E || frame10[3] != 0x00 {
		t.Fatalf("expected 10+4N 0x002E bytes[2:4]=2E 00 len=26, got len=%d hdr=%X", len(frame10), frame10[:6])
	}

	frame14, err := EncodeFrame(tpl14, 0x0101, CmdTelemetryReport14, 77, []float64{25.5, 0.61, 410.0, 381.0, 1, 0, 120.11, 30.89})
	if err != nil {
		t.Fatalf("encode 14+4N 46B: %v", err)
	}
	if len(frame14) != 46 || frame14[2] != 0x2E || frame14[3] != 0x00 {
		t.Fatalf("expected 14+4N 46B bytes[2:4]=2E 00 len=46, got len=%d hdr=%X", len(frame14), frame14[:6])
	}

	lookup := func(deviceAddr string) DeviceBinding {
		switch NormalizeDeviceAddr(deviceAddr) {
		case "0x002E":
			return DeviceBinding{Bound: true, ProtocolVersion: Version10Plus4N, TemplateID: DefaultTemplate10ID}
		case "0x0101":
			return DeviceBinding{Bound: true, ProtocolVersion: Version14Plus4N, TemplateID: DefaultTemplate14ID}
		default:
			return DeviceBinding{}
		}
	}

	parser := NewStreamDecoder(reg, "127.0.0.1:41000", "tcp", lookup)
	combined := append(append(append([]byte{}, frame14...), frame10...), frame14...)

	var decoded []*DecodedFrame
	var anomalies []FrameAnomalyLog
	for i := 0; i < len(combined); i++ {
		fList, aList := parser.Push(combined[i : i+1])
		decoded = append(decoded, fList...)
		anomalies = append(anomalies, aList...)
	}
	if len(anomalies) != 0 {
		t.Fatalf("expected 0 anomalies on 0x002E + 46B TCP stream, got %+v", anomalies)
	}
	if len(decoded) != 3 {
		t.Fatalf("expected 3 decoded TCP frames, got %d", len(decoded))
	}
	if decoded[0].VersionType != Version14Plus4N || decoded[0].DeviceAddr != "0x0101" ||
		decoded[1].VersionType != Version10Plus4N || decoded[1].DeviceAddr != "0x002E" ||
		decoded[2].VersionType != Version14Plus4N || decoded[2].DeviceAddr != "0x0101" {
		t.Fatalf("unexpected TCP coexistence sequence: %s/%s, %s/%s, %s/%s",
			decoded[0].VersionType, decoded[0].DeviceAddr,
			decoded[1].VersionType, decoded[1].DeviceAddr,
			decoded[2].VersionType, decoded[2].DeviceAddr)
	}

	dfs10, anoms10 := DecodeDatagram(reg, "127.0.0.1:42000", frame10, lookup)
	if len(anoms10) != 0 || len(dfs10) != 1 || dfs10[0].VersionType != Version10Plus4N || dfs10[0].DeviceAddr != "0x002E" {
		t.Fatalf("UDP 10+4N 0x002E failed: dfs=%+v anoms=%+v", dfs10, anoms10)
	}
	dfs14, anoms14 := DecodeDatagram(reg, "127.0.0.1:42001", frame14, lookup)
	if len(anoms14) != 0 || len(dfs14) != 1 || dfs14[0].VersionType != Version14Plus4N || dfs14[0].DeviceAddr != "0x0101" {
		t.Fatalf("UDP 14+4N 46B failed: dfs=%+v anoms=%+v", dfs14, anoms14)
	}
}
