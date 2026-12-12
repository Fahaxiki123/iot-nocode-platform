package protocol

import (
	"bytes"
	"fmt"
	"time"
)

// StreamDecoder reassembles TCP byte streams supporting:
//   - Arbitrary half-frame fragmentation (waits for FrameLen bytes without mis-cutting payload bytes matching 0xAA55/0x55AA)
//   - Per-frame assembly deadline (default 500ms) + ExpireStale(now) sweep so truncated frames declaring legal FrameLen (e.g. 502B)
//     expire cleanly into incomplete_frame_timeout and slide 1 byte to recover trailing good frames
//   - Device-bound template resolution (deviceAddr -> terminal.template_id & protocol_version)
//   - 1-byte sliding bad-frame recovery on bad_length, tail_mismatch, crc_mismatch, unknown_cmd, and invalid_float_nan_inf
type StreamDecoder struct {
	registry        *Registry
	sourceAddr      string
	transport       string
	lookupBinding   DeviceBindingLookup
	assemblyTimeout time.Duration
	buf             []byte
	waitStartedAt   time.Time
	maxBufferBytes  int
}

// NewStreamDecoder constructs a stateful stream frame assembler for one TCP connection.
func NewStreamDecoder(registry *Registry, sourceAddr string, transport string, lookupBinding DeviceBindingLookup) *StreamDecoder {
	return NewStreamDecoderWithTimeout(registry, sourceAddr, transport, lookupBinding, DefaultFrameAssemblyTimeout)
}

// NewStreamDecoderWithTimeout constructs a StreamDecoder with an explicit partial-frame assembly deadline.
func NewStreamDecoderWithTimeout(
	registry *Registry,
	sourceAddr string,
	transport string,
	lookupBinding DeviceBindingLookup,
	assemblyTimeout time.Duration,
) *StreamDecoder {
	if registry == nil {
		registry = NewDefaultRegistry()
	}
	if assemblyTimeout <= 0 {
		assemblyTimeout = DefaultFrameAssemblyTimeout
	}
	return &StreamDecoder{
		registry:        registry,
		sourceAddr:      sourceAddr,
		transport:       transport,
		lookupBinding:   lookupBinding,
		assemblyTimeout: assemblyTimeout,
		buf:             make([]byte, 0, 2048),
		maxBufferBytes:  64 * 1024,
	}
}

// Push appends incoming bytes using time.Now().UTC() and extracts all complete valid frames plus anomaly logs.
func (d *StreamDecoder) Push(chunk []byte) ([]*DecodedFrame, []FrameAnomalyLog) {
	return d.PushAt(chunk, time.Now().UTC())
}

// ExpireStale evaluates whether an incomplete partial frame sitting in d.buf has exceeded assemblyTimeout,
// sliding past the expired partial header and immediately decoding any complete valid frames behind it!
func (d *StreamDecoder) ExpireStale(now time.Time) ([]*DecodedFrame, []FrameAnomalyLog) {
	if len(d.buf) == 0 {
		return nil, nil
	}
	return d.PushAt(nil, now)
}

// PushAt appends chunk (may be nil during idle sweep) at timestamp now and runs the framing + deadline state machine.
func (d *StreamDecoder) PushAt(chunk []byte, now time.Time) ([]*DecodedFrame, []FrameAnomalyLog) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if len(chunk) > 0 {
		d.buf = append(d.buf, chunk...)
		if len(d.buf) > d.maxBufferBytes {
			drop := len(d.buf) - d.maxBufferBytes
			d.buf = d.buf[drop:]
			d.waitStartedAt = time.Time{}
		}
	}

	var frames []*DecodedFrame
	var anomalies []FrameAnomalyLog
	templates := d.registry.activeView()
	for len(d.buf) > 0 {
		if len(d.buf) < 2 {
			if d.expirePartialIfDue(&anomalies, now, 2, "frame header") {
				continue
			}
			break
		}
		c := evaluateCandidates(d.buf, templates, d.lookupBinding)
		if c.frame != nil {
			c.frame.ReceivedAt = now
			frames = append(frames, c.frame)
			d.buf = d.buf[c.frame.FrameLen:]
			d.waitStartedAt = time.Time{}
			continue
		}
		if c.need > 0 {
			if d.expirePartialIfDue(&anomalies, now, c.need, "fragmented frame") {
				continue
			}
			break
		}
		advance := 1
		if c.reason != "" {
			size := min(len(d.buf), max(16, c.size))
			if c.reason == AnomalyBindingMismatch && c.size > 0 {
				// The checksum delimits the wrong binding exactly. Do not parse its
				// payload as a second, possibly valid frame for a different device.
				advance = c.size
				size = c.size
			}
			anomalies = append(anomalies, FrameAnomalyLog{DeviceAddr: c.deviceAddr, OccurredAt: now, SourceAddr: d.sourceAddr, Transport: d.transport, Reason: c.reason, Detail: c.detail, RawHex: FormatHexSpaced(d.buf[:size])})
		}
		d.buf = d.buf[advance:]
		d.waitStartedAt = time.Time{}
	}
	if len(d.buf) == 0 {
		d.waitStartedAt = time.Time{}
	}
	return frames, anomalies
}

type candidateResult struct {
	deviceAddr     string
	frame          *DecodedFrame
	need, size     int
	reason, detail string
}

// A legacy address may look exactly like a length, including 0x002e.
// Validate all matching headers, byte orders and bindings before committing
// to either layout. Never slide a 4/5-byte fragment before seeing its Cmd.
func evaluateCandidates(buf []byte, templates []ProtocolTemplate, lookup DeviceBindingLookup) candidateResult {
	var result candidateResult
	var mismatch *DecodedFrame
	var provisional *DecodedFrame
	for _, tpl := range templates {
		header, err := ParseHexBytes(tpl.HeaderHex)
		if err != nil || !bytes.Equal(header, buf[:2]) {
			continue
		}
		order := byteOrderFor(tpl.Endianness)
		var n int
		legacy := tpl.VersionType == Version10Plus4N
		if legacy {
			if len(buf) < 6 {
				result.need = 6
				continue
			}
			cmd, ok := FindCommand(tpl, order.Uint16(buf[4:6]))
			if !ok {
				if result.reason == "" {
					result.reason = AnomalyUnknownCmd
					result.detail = "unknown legacy command"
				}
				continue
			}
			if cmd.ExpectedSlots < 0 || cmd.ExpectedSlots > MaxSlotCount {
				result.reason = AnomalyBadLength
				result.detail = "invalid legacy slot count"
				continue
			}
			n = 10 + cmd.ExpectedSlots*4
		} else {
			if len(buf) < 4 {
				result.need = 4
				continue
			}
			n = int(order.Uint16(buf[2:4]))
			if n < MinFrame14Len || n > MaxFrame14Len || (n-MinFrame14Len)%4 != 0 {
				if result.reason == "" || result.reason == AnomalyUnknownCmd {
					result.reason = AnomalyBadLength
					result.detail = fmt.Sprintf("invalid 14+4N FrameLen=%d", n)
				}
				continue
			}
		}
		if len(buf) < n {
			if result.need == 0 || n < result.need {
				result.need = n
			}
			continue
		}
		frame, why, err := DecodeExactFrame(tpl, buf[:n])
		if err != nil {
			if result.reason == "" || result.reason == AnomalyBadLength || result.reason == AnomalyUnknownCmd || why == AnomalyCRCMismatch || why == AnomalyInvalidFloat {
				result.reason = why
				result.detail = err.Error()
				result.size = n
			}
			continue
		}
		if lookup != nil {
			b := lookup(frame.DeviceAddr)
			if b.Bound {
				if b.ProtocolVersion != frame.VersionType || (b.TemplateID != "" && b.TemplateID != frame.TemplateID) {
					mismatch = frame
					continue
				}
				return candidateResult{frame: frame}
			}
		}
		if provisional == nil {
			provisional = frame
		}
	}
	if mismatch != nil {
		return candidateResult{deviceAddr: mismatch.DeviceAddr, reason: AnomalyBindingMismatch, size: mismatch.FrameLen, detail: fmt.Sprintf("terminal %s does not use %s / %s", mismatch.DeviceAddr, mismatch.VersionType, mismatch.TemplateID)}
	}
	if provisional != nil {
		return candidateResult{frame: provisional}
	}
	return result
}

// DecodeDatagram uses the same binding decisions as TCP without waiting for
// data beyond the datagram. UDP fragments are never joined across packets.
func DecodeDatagram(registry *Registry, sourceAddr string, packet []byte, lookupBinding DeviceBindingLookup) ([]*DecodedFrame, []FrameAnomalyLog) {
	if len(packet) == 0 {
		return nil, nil
	}
	now := time.Now().UTC()
	if len(packet) > MaxFrame14Len || len(packet) < 10 {
		reason := AnomalyUDPTruncated
		if len(packet) > MaxFrame14Len {
			reason = AnomalyUDPOversize
		}
		return nil, []FrameAnomalyLog{{OccurredAt: now, SourceAddr: sourceAddr, Transport: "udp", Reason: reason, Detail: fmt.Sprintf("UDP datagram length %d", len(packet)), RawHex: FormatHexSpaced(packet[:min(len(packet), 64)])}}
	}
	d := NewStreamDecoder(registry, sourceAddr, "udp", lookupBinding)
	frames, anomalies := d.PushAt(packet, now)
	if d.BufferedLen() > 0 {
		anomalies = append(anomalies, FrameAnomalyLog{OccurredAt: now, SourceAddr: sourceAddr, Transport: "udp", Reason: AnomalyUDPTruncated, Detail: fmt.Sprintf("truncated UDP frame (%d bytes)", len(d.buf)), RawHex: FormatHexSpaced(d.buf)})
	}
	return frames, anomalies
}

// BufferedLen returns the count of unconsumed partial-frame bytes waiting in the TCP reassembly buffer.
func (d *StreamDecoder) BufferedLen() int {
	return len(d.buf)
}

func (d *StreamDecoder) expirePartialIfDue(anomalies *[]FrameAnomalyLog, now time.Time, expectedBytes int, label string) bool {
	if d.waitStartedAt.IsZero() {
		d.waitStartedAt = now
		return false
	}
	if now.Sub(d.waitStartedAt) < d.assemblyTimeout {
		return false
	}
	sampleLen := len(d.buf)
	if sampleLen > 24 {
		sampleLen = 24
	}
	*anomalies = append(*anomalies, FrameAnomalyLog{
		OccurredAt: now,
		SourceAddr: d.sourceAddr,
		Transport:  d.transport,
		Reason:     AnomalyIncompleteFrameTimeout,
		RawHex:     FormatHexSpaced(d.buf[:sampleLen]),
		Detail:     fmt.Sprintf("incomplete frame assembly timeout (%v >= %v) waiting for %d bytes (%s); slid 1 byte", now.Sub(d.waitStartedAt).Round(time.Millisecond), d.assemblyTimeout, expectedBytes, label),
	})
	d.buf = d.buf[1:]
	d.waitStartedAt = time.Time{}
	return true
}
