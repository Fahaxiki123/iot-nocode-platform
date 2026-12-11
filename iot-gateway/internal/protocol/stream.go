package protocol

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"time"
)

// Known10NLookup is an optional predicate returning true if a DeviceAddr (e.g. "00A1")
// is registered specifically as an old 10+4N terminal.
type Known10NLookup func(deviceAddr string) bool

// StreamDecoder reassembles TCP byte streams (or multi-frame buffers) supporting:
//   - Arbitrary half-frame fragmentation (waits for FrameLen bytes without mis-cutting payload bytes matching 0x55 0xAA)
//   - Multi-frame sticky packets
//   - 1-byte sliding bad-frame recovery on bad_length (<14, >512, or (FrameLen-14)%4!=0), tail_mismatch, and crc_mismatch
//   - Dual 14+4N and 10+4N protocol templates
type StreamDecoder struct {
	registry       *Registry
	sourceAddr     string
	transport      string
	isKnown10N     Known10NLookup
	buf            []byte
	maxBufferBytes int
}

// NewStreamDecoder constructs a stateful stream frame assembler for one TCP connection.
func NewStreamDecoder(registry *Registry, sourceAddr string, transport string, isKnown10N Known10NLookup) *StreamDecoder {
	if registry == nil {
		registry = NewDefaultRegistry()
	}
	return &StreamDecoder{
		registry:       registry,
		sourceAddr:     sourceAddr,
		transport:      transport,
		isKnown10N:     isKnown10N,
		buf:            make([]byte, 0, 2048),
		maxBufferBytes: 64 * 1024,
	}
}

// Push appends incoming bytes and extracts all complete valid frames plus any bad-frame anomaly logs
// encountered during 1-byte sliding resynchronization.
func (d *StreamDecoder) Push(chunk []byte) ([]*DecodedFrame, []FrameAnomalyLog) {
	if len(chunk) > 0 {
		d.buf = append(d.buf, chunk...)
		if len(d.buf) > d.maxBufferBytes {
			// Guard against unbounded memory growth on hostile streams
			drop := len(d.buf) - d.maxBufferBytes
			d.buf = d.buf[drop:]
		}
	}

	var frames []*DecodedFrame
	var anomalies []FrameAnomalyLog

	templates := d.registry.ActiveTemplates()
	var tpls14 []ProtocolTemplate
	var tpls10 []ProtocolTemplate
	for _, t := range templates {
		if t.VersionType == Version10Plus4N {
			tpls10 = append(tpls10, t)
		} else {
			tpls14 = append(tpls14, t)
		}
	}

	for len(d.buf) >= 2 {
		// 1. Check if d.buf[0:2] matches any active template header.
		matched14 := matchHeaderTemplates(d.buf[0:2], tpls14)
		matched10 := matchHeaderTemplates(d.buf[0:2], tpls10)

		if len(matched14) == 0 && len(matched10) == 0 {
			// Slide 1 byte forward looking for next frame header.
			d.buf = d.buf[1:]
			continue
		}

		// 2. If 14+4N templates match this header, evaluate 14+4N framing rules first.
		if len(matched14) > 0 {
			// Need at least 4 bytes to inspect FrameLen (uint16_le at [2:4]).
			if len(d.buf) < 4 {
				break
			}

			// Check if this device is explicitly registered as a 10+4N terminal first when matched10 also shares this header.
			if len(matched10) > 0 && d.isKnown10N != nil {
				if df, waitMore, ok := d.tryDecode10N(matched10, true, true); waitMore {
					break
				} else if ok {
					frames = append(frames, df)
					continue
				}
			}

			declaredLen := int(binary.LittleEndian.Uint16(d.buf[2:4]))
			valid14Len := declaredLen >= MinFrame14Len && declaredLen <= MaxFrame14Len && (declaredLen-MinFrame14Len)%4 == 0

			if !valid14Len {
				// Before rejecting as 14+4N bad_length, check if a complete valid 10+4N frame is already present at offset 0.
				if len(matched10) > 0 {
					if df, _, ok := d.tryDecode10N(matched10, false, false); ok {
						frames = append(frames, df)
						continue
					}
				}
				// Record bad_length anomaly and slide forward 1 byte to resynchronize!
				sampleLen := len(d.buf)
				if sampleLen > 16 {
					sampleLen = 16
				}
				anomalies = append(anomalies, FrameAnomalyLog{
					OccurredAt: time.Now().UTC(),
					SourceAddr: d.sourceAddr,
					Transport:  d.transport,
					Reason:     AnomalyBadLength,
					RawHex:     FormatHexSpaced(d.buf[:sampleLen]),
					Detail:     fmt.Sprintf("invalid 14+4N FrameLen=%d (expected 14..512 and (FrameLen-14)%%4==0); slid 1 byte", declaredLen),
				})
				d.buf = d.buf[1:]
				continue
			}

			// Valid 14+4N FrameLen: wait for full declaredLen bytes if fragmented (half-frame safe!).
			if len(d.buf) < declaredLen {
				break
			}

			candidate := d.buf[:declaredLen]
			var decoded *DecodedFrame
			lastReason := AnomalyCRCMismatch
			lastDetail := ""

			for _, tpl := range matched14 {
				tailBytes, _ := ParseHexBytes(tpl.TailHex)
				if !bytes.Equal(candidate[declaredLen-2:declaredLen], tailBytes) {
					lastReason = AnomalyTailMismatch
					lastDetail = fmt.Sprintf("14+4N tail mismatch at offset %d (got %s, expected %s); slid 1 byte",
						declaredLen-2, FormatHexCompact(candidate[declaredLen-2:declaredLen]), tpl.TailHex)
					continue
				}
				df, reason, err := DecodeExactFrame(tpl, candidate)
				if err == nil {
					decoded = df
					break
				}
				lastReason = reason
				lastDetail = fmt.Sprintf("14+4N %s validation failed (%v); slid 1 byte", tpl.ChecksumAlgo, err)
			}

			if decoded != nil {
				frames = append(frames, decoded)
				d.buf = d.buf[declaredLen:]
				continue
			}

			// Fallback check: could offset 0 be a complete valid 10+4N frame that happened to have [2:4] look like a valid 14+4N length?
			if len(matched10) > 0 {
				if df, _, ok := d.tryDecode10N(matched10, false, false); ok {
					frames = append(frames, df)
					continue
				}
			}

			// Corrupted 14+4N frame (tail_mismatch or crc_mismatch): log anomaly and slide forward ONLY 1 byte!
			anomalies = append(anomalies, FrameAnomalyLog{
				OccurredAt: time.Now().UTC(),
				SourceAddr: d.sourceAddr,
				Transport:  d.transport,
				Reason:     lastReason,
				RawHex:     FormatHexSpaced(candidate),
				Detail:     lastDetail,
			})
			d.buf = d.buf[1:]
			continue
		}

		// 3. Only 10+4N templates match this header.
		if len(d.buf) < 6 {
			break
		}
		df, waitMore, ok := d.tryDecode10N(matched10, true, false)
		if waitMore {
			break
		}
		if ok {
			frames = append(frames, df)
			continue
		}

		// No valid 10+4N command/checksum/tail at offset 0 -> record anomaly & slide 1 byte.
		reason, detail, sample := d.diagnose10NFailure(matched10[0])
		anomalies = append(anomalies, FrameAnomalyLog{
			OccurredAt: time.Now().UTC(),
			SourceAddr: d.sourceAddr,
			Transport:  d.transport,
			Reason:     reason,
			RawHex:     FormatHexSpaced(sample),
			Detail:     detail,
		})
		d.buf = d.buf[1:]
	}

	return frames, anomalies
}

// DecodeDatagram parses a discrete UDP datagram (supporting either 14+4N or 10+4N, including exact-length 10+4N packets).
func DecodeDatagram(registry *Registry, sourceAddr string, packet []byte) ([]*DecodedFrame, []FrameAnomalyLog) {
	if registry == nil {
		registry = NewDefaultRegistry()
	}
	if len(packet) == 0 {
		return nil, nil
	}

	// Fast path for single exact-frame UDP datagram (checks active 14+4N first, then active 10+4N).
	for _, tpl := range registry.ActiveTemplates() {
		if tpl.VersionType == Version14Plus4N {
			if df, _, err := DecodeExactFrame(tpl, packet); err == nil {
				return []*DecodedFrame{df}, nil
			}
		}
	}
	for _, tpl := range registry.ActiveTemplates() {
		if tpl.VersionType == Version10Plus4N {
			if df, _, err := DecodeExactFrame(tpl, packet); err == nil {
				return []*DecodedFrame{df}, nil
			}
		}
	}

	// Fallback to stream decoder for multi-frame UDP datagrams or detailed anomaly extraction + sliding recovery.
	sd := NewStreamDecoder(registry, sourceAddr, "udp", nil)
	frames, anomalies := sd.Push(packet)
	if len(frames) == 0 && len(anomalies) == 0 && sd.BufferedLen() > 0 {
		anomalies = append(anomalies, FrameAnomalyLog{
			OccurredAt: time.Now().UTC(),
			SourceAddr: sourceAddr,
			Transport:  "udp",
			Reason:     AnomalyBadLength,
			RawHex:     FormatHexSpaced(packet),
			Detail:     fmt.Sprintf("incomplete UDP datagram (%d bytes)", len(packet)),
		})
	}
	return frames, anomalies
}

// BufferedLen returns the count of unconsumed partial-frame bytes waiting for the next TCP chunk.
func (d *StreamDecoder) BufferedLen() int {
	return len(d.buf)
}

func (d *StreamDecoder) tryDecode10N(tpls10 []ProtocolTemplate, allowWait bool, requireKnown10N bool) (*DecodedFrame, bool, bool) {
	if len(d.buf) < 4 {
		return nil, false, false
	}
	for _, tpl := range tpls10 {
		order := byteOrderFor(tpl.Endianness)
		addrID := order.Uint16(d.buf[2:4])
		addrStr := FormatDeviceAddr(addrID)
		if requireKnown10N && (d.isKnown10N == nil || !d.isKnown10N(addrStr)) {
			continue
		}
		if len(d.buf) < 6 {
			if allowWait {
				return nil, true, false
			}
			continue
		}
		cmdCode := order.Uint16(d.buf[4:6])
		cmdDef, hasCmd := findCommand(tpl, cmdCode)
		if !hasCmd {
			continue
		}
		expectedLen := 10 + 4*cmdDef.ExpectedSlots
		if len(d.buf) < expectedLen {
			if allowWait && (!requireKnown10N || (d.isKnown10N != nil && d.isKnown10N(addrStr))) {
				return nil, true, false
			}
			continue
		}
		candidate := d.buf[:expectedLen]
		if df, _, err := DecodeExactFrame(tpl, candidate); err == nil {
			d.buf = d.buf[expectedLen:]
			return df, false, true
		}
	}
	return nil, false, false
}

func (d *StreamDecoder) diagnose10NFailure(tpl ProtocolTemplate) (string, string, []byte) {
	order := byteOrderFor(tpl.Endianness)
	cmdCode := order.Uint16(d.buf[4:6])
	cmdDef, hasCmd := findCommand(tpl, cmdCode)
	if !hasCmd {
		n := len(d.buf)
		if n > 14 {
			n = 14
		}
		return AnomalyBadLength, fmt.Sprintf("unknown 10+4N Cmd 0x%04X; slid 1 byte", cmdCode), d.buf[:n]
	}
	expectedLen := 10 + 4*cmdDef.ExpectedSlots
	if len(d.buf) < expectedLen {
		return AnomalyBadLength, fmt.Sprintf("truncated 10+4N frame (%d < %d)", len(d.buf), expectedLen), d.buf
	}
	candidate := d.buf[:expectedLen]
	_, reason, err := DecodeExactFrame(tpl, candidate)
	if reason == "" {
		reason = AnomalyCRCMismatch
	}
	return reason, fmt.Sprintf("10+4N %v; slid 1 byte", err), candidate
}

func matchHeaderTemplates(hdr []byte, list []ProtocolTemplate) []ProtocolTemplate {
	var out []ProtocolTemplate
	for _, t := range list {
		hb, err := ParseHexBytes(t.HeaderHex)
		if err == nil && len(hb) == 2 && bytes.Equal(hdr, hb) {
			out = append(out, t)
		}
	}
	return out
}
