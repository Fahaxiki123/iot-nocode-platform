package protocol

import (
	"bytes"
	"encoding/binary"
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

	templates := d.registry.ActiveTemplates()
	var all14 []ProtocolTemplate
	var all10 []ProtocolTemplate
	for _, t := range templates {
		if t.VersionType == Version10Plus4N {
			all10 = append(all10, t)
		} else {
			all14 = append(all14, t)
		}
	}

	for len(d.buf) > 0 {
		if len(d.buf) < 2 {
			if d.isWaitExpired(now) {
				anomalies = append(anomalies, FrameAnomalyLog{
					OccurredAt: now,
					SourceAddr: d.sourceAddr,
					Transport:  d.transport,
					Reason:     AnomalyIncompleteFrameTimeout,
					RawHex:     FormatHexSpaced(d.buf),
					Detail:     "incomplete 1-byte trailing fragment expired assembly deadline; dropped 1 byte",
				})
				d.buf = d.buf[:0]
				d.waitStartedAt = time.Time{}
			} else if d.waitStartedAt.IsZero() {
				d.waitStartedAt = now
			}
			break
		}

		matched14 := matchHeaderTemplates(d.buf[0:2], all14)
		matched10 := matchHeaderTemplates(d.buf[0:2], all10)

		if len(matched14) == 0 && len(matched10) == 0 {
			// Non-header byte: slide 1 byte forward looking for next frame header.
			d.buf = d.buf[1:]
			d.waitStartedAt = time.Time{}
			continue
		}

		// A. Multi-candidate bound 10+4N check (DeviceAddr at [2:4], Cmd at [4:6]).
		// CRITICAL (#3): If a bound 10+4N address equals a valid 14+4N FrameLen (e.g. 0x002E == 46B),
		// DO NOT reject & slide on 10+4N failure — fall through cleanly to evaluate 14+4N candidates too!
		var bound10FailReason, bound10FailDetail string
		var bound10FailSample []byte
		hadBound10Attempt := false

		if len(matched10) > 0 {
			if len(d.buf) < 4 {
				if len(matched14) == 0 {
					if d.expirePartialIfDue(&anomalies, now, 4, "10+4N header+addr") {
						continue
					}
					break
				}
			} else {
				bound10Tpls, isBound10 := d.resolveBound10NTemplates(matched10)
				if isBound10 || len(matched14) == 0 {
					candidateTpls := matched10
					if isBound10 {
						candidateTpls = bound10Tpls
					}
					df, waitNeed, failReason, failDetail, failSample := d.eval10NCandidate(candidateTpls)
					if df != nil {
						df.ReceivedAt = now
						frames = append(frames, df)
						d.waitStartedAt = time.Time{}
						continue
					}
					if waitNeed > 0 {
						// Check if an already-complete 14+4N frame sits at offset 0 before waiting for 10+4N!
						if len(matched14) > 0 {
							if df14 := d.tryComplete14NAtOffset0(matched14); df14 != nil {
								df14.ReceivedAt = now
								frames = append(frames, df14)
								d.waitStartedAt = time.Time{}
								continue
							}
						}
						if d.expirePartialIfDue(&anomalies, now, waitNeed, "10+4N partial frame") {
							continue
						}
						break
					}
					// If only 10+4N templates exist OR bytes[2:4] cannot be a valid 14+4N FrameLen, reject now.
					declared14 := int(binary.LittleEndian.Uint16(d.buf[2:4]))
					valid14Len := len(matched14) > 0 && declared14 >= MinFrame14Len && declared14 <= MaxFrame14Len && (declared14-MinFrame14Len)%4 == 0
					if !valid14Len {
						anomalies = append(anomalies, FrameAnomalyLog{
							OccurredAt: now,
							SourceAddr: d.sourceAddr,
							Transport:  d.transport,
							Reason:     failReason,
							RawHex:     FormatHexSpaced(failSample),
							Detail:     failDetail,
						})
						d.buf = d.buf[1:]
						d.waitStartedAt = time.Time{}
						continue
					}
					// Otherwise save 10+4N failure diagnostics and fall through to evaluate 14+4N (e.g. 0x002E == 46B)!
					hadBound10Attempt = true
					bound10FailReason = failReason
					bound10FailDetail = failDetail
					bound10FailSample = failSample
				}
			}
		}

		// B. Evaluate 14+4N framing (Header at [0:2], FrameLen uint16_le at [2:4], DeviceAddr at [4:6], Cmd at [6:8]).
		if len(matched14) > 0 {
			if len(d.buf) < 4 {
				if d.expirePartialIfDue(&anomalies, now, 4, "14+4N FrameLen") {
					continue
				}
				break
			}

			declaredLen := int(binary.LittleEndian.Uint16(d.buf[2:4]))
			valid14Len := declaredLen >= MinFrame14Len && declaredLen <= MaxFrame14Len && (declaredLen-MinFrame14Len)%4 == 0

			if !valid14Len {
				// Before declaring 14+4N bad_length, check if an unbound/shared-header 10+4N command matches at [4:6]!
				if len(matched10) > 0 {
					df, waitNeed, _, _, _ := d.eval10NCandidate(matched10)
					if df != nil {
						df.ReceivedAt = now
						frames = append(frames, df)
						d.waitStartedAt = time.Time{}
						continue
					}
					if waitNeed > 0 && d.looksLikeUnbound10NHeader(matched10) {
						if d.expirePartialIfDue(&anomalies, now, waitNeed, "10+4N fragmented frame") {
							continue
						}
						break
					}
				}

				sampleLen := len(d.buf)
				if sampleLen > 16 {
					sampleLen = 16
				}
				anomalies = append(anomalies, FrameAnomalyLog{
					OccurredAt: now,
					SourceAddr: d.sourceAddr,
					Transport:  d.transport,
					Reason:     AnomalyBadLength,
					RawHex:     FormatHexSpaced(d.buf[:sampleLen]),
					Detail:     fmt.Sprintf("invalid 14+4N FrameLen=%d (expected 14..512 and (FrameLen-14)%%4==0); slid 1 byte", declaredLen),
				})
				d.buf = d.buf[1:]
				d.waitStartedAt = time.Time{}
				continue
			}

			// Valid 14+4N FrameLen: wait for full declaredLen bytes unless assemblyTimeout has expired!
			if len(d.buf) < declaredLen {
				// Also check if an already-complete 10+4N frame sits at offset 0 whose addr [2:4] happened to look like a large FrameLen
				if len(matched10) > 0 {
					if df, _, _, _, _ := d.eval10NCandidateNoWait(matched10); df != nil {
						df.ReceivedAt = now
						frames = append(frames, df)
						d.waitStartedAt = time.Time{}
						continue
					}
				}
				if d.expirePartialIfDue(&anomalies, now, declaredLen, fmt.Sprintf("14+4N declared FrameLen=%d (buffered=%d)", declaredLen, len(d.buf))) {
					continue
				}
				break
			}

			candidate := d.buf[:declaredLen]
			candidateTpls14 := d.resolveBound14NTemplates(matched14, candidate)

			var decoded *DecodedFrame
			lastReason := AnomalyCRCMismatch
			lastDetail := ""

			for _, tpl := range candidateTpls14 {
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
				lastDetail = fmt.Sprintf("14+4N template %s rejected frame (%v); slid 1 byte", tpl.ID, err)
			}

			if decoded != nil {
				decoded.ReceivedAt = now
				frames = append(frames, decoded)
				d.buf = d.buf[declaredLen:]
				d.waitStartedAt = time.Time{}
				continue
			}

			// Fallback check for complete unbound 10+4N frame
			if len(matched10) > 0 {
				if df, _, _, _, _ := d.eval10NCandidateNoWait(matched10); df != nil {
					df.ReceivedAt = now
					frames = append(frames, df)
					d.waitStartedAt = time.Time{}
					continue
				}
			}

			if hadBound10Attempt && lastReason == AnomalyUnknownCmd && bound10FailReason != "" {
				lastReason = bound10FailReason
				lastDetail = bound10FailDetail
				if len(bound10FailSample) > 0 {
					candidate = bound10FailSample
				}
			}

			anomalies = append(anomalies, FrameAnomalyLog{
				OccurredAt: now,
				SourceAddr: d.sourceAddr,
				Transport:  d.transport,
				Reason:     lastReason,
				RawHex:     FormatHexSpaced(candidate),
				Detail:     lastDetail,
			})
			d.buf = d.buf[1:]
			d.waitStartedAt = time.Time{}
		}
	}

	if len(d.buf) == 0 {
		d.waitStartedAt = time.Time{}
	}
	return frames, anomalies
}

// DecodeDatagram parses a discrete UDP datagram enforcing device-bound template selection and UDP bounds anomalies.
func DecodeDatagram(registry *Registry, sourceAddr string, packet []byte, lookupBinding DeviceBindingLookup) ([]*DecodedFrame, []FrameAnomalyLog) {
	if registry == nil {
		registry = NewDefaultRegistry()
	}
	now := time.Now().UTC()
	if len(packet) == 0 {
		return nil, nil
	}
	if len(packet) > MaxFrame14Len {
		sample := packet[:64]
		return nil, []FrameAnomalyLog{{
			OccurredAt: now,
			SourceAddr: sourceAddr,
			Transport:  "udp",
			Reason:     AnomalyUDPOversize,
			RawHex:     FormatHexSpaced(sample),
			Detail:     fmt.Sprintf("UDP datagram length %d exceeds max frame size %d", len(packet), MaxFrame14Len),
		}}
	}
	if len(packet) < 10 {
		return nil, []FrameAnomalyLog{{
			OccurredAt: now,
			SourceAddr: sourceAddr,
			Transport:  "udp",
			Reason:     AnomalyUDPTruncated,
			RawHex:     FormatHexSpaced(packet),
			Detail:     fmt.Sprintf("truncated UDP datagram (%d bytes < minimum 10 bytes)", len(packet)),
		}}
	}

	// 1. Multi-candidate device-bound template evaluation (NEVER let a colliding 10+4N address like 0x002E == 46B
	//    short-circuit and reject a valid 46-byte 14+4N datagram! #3)
	var boundAnom *FrameAnomalyLog
	if lookupBinding != nil {
		// Candidate 1A: bound 10+4N device (DeviceAddr at [2:4])
		addr10LE := FormatDeviceAddr(binary.LittleEndian.Uint16(packet[2:4]))
		if b10 := lookupBinding(addr10LE); b10.Bound && b10.ProtocolVersion == Version10Plus4N {
			if tpl, ok := registry.Get(firstNonEmptyStr(b10.TemplateID, Version10Plus4N)); ok && tpl.VersionType == Version10Plus4N {
				if df, reason, err := DecodeExactFrame(tpl, packet); err == nil {
					df.ReceivedAt = now
					return []*DecodedFrame{df}, nil
				} else {
					if reason == AnomalyBadLength && len(packet) >= 6 {
						cmdCode := byteOrderFor(tpl.Endianness).Uint16(packet[4:6])
						if cmdDef, hasCmd := FindCommand(tpl, cmdCode); hasCmd && len(packet) < 10+4*cmdDef.ExpectedSlots {
							reason = AnomalyUDPTruncated
						}
					}
					boundAnom = &FrameAnomalyLog{
						OccurredAt: now,
						SourceAddr: sourceAddr,
						Transport:  "udp",
						Reason:     reason,
						RawHex:     FormatHexSpaced(packet),
						Detail:     fmt.Sprintf("bound 10+4N device %s datagram rejected: %v", addr10LE, err),
					}
				}
			}
		}
		// Candidate 1B: bound 14+4N device (DeviceAddr at [4:6])
		if len(packet) >= MinFrame14Len {
			addr14LE := FormatDeviceAddr(binary.LittleEndian.Uint16(packet[4:6]))
			if b14 := lookupBinding(addr14LE); b14.Bound && b14.ProtocolVersion == Version14Plus4N {
				if tpl, ok := registry.Get(firstNonEmptyStr(b14.TemplateID, Version14Plus4N)); ok && tpl.VersionType == Version14Plus4N {
					if df, reason, err := DecodeExactFrame(tpl, packet); err == nil {
						df.ReceivedAt = now
						return []*DecodedFrame{df}, nil
					} else {
						declared14 := int(binary.LittleEndian.Uint16(packet[2:4]))
						if reason == AnomalyBadLength && declared14 >= MinFrame14Len && declared14 <= MaxFrame14Len && (declared14-MinFrame14Len)%4 == 0 && len(packet) < declared14 {
							reason = AnomalyUDPTruncated
						}
						boundAnom = &FrameAnomalyLog{
							OccurredAt: now,
							SourceAddr: sourceAddr,
							Transport:  "udp",
							Reason:     reason,
							RawHex:     FormatHexSpaced(packet),
							Detail:     fmt.Sprintf("bound 14+4N device %s datagram rejected: %v", addr14LE, err),
						}
					}
				}
			}
		}
	}

	// 2. Active template exact single-frame match (catches unbound 14+4N devices whose FrameLen collides with a bound 10+4N addr like 0x002E!)
	for _, tpl := range registry.ActiveTemplates() {
		if tpl.VersionType == Version14Plus4N {
			if df, _, err := DecodeExactFrame(tpl, packet); err == nil {
				df.ReceivedAt = now
				return []*DecodedFrame{df}, nil
			}
		}
	}
	for _, tpl := range registry.ActiveTemplates() {
		if tpl.VersionType == Version10Plus4N {
			if df, _, err := DecodeExactFrame(tpl, packet); err == nil {
				df.ReceivedAt = now
				return []*DecodedFrame{df}, nil
			}
		}
	}

	if boundAnom != nil {
		return nil, []FrameAnomalyLog{*boundAnom}
	}

	// 3. Multi-frame UDP datagram or detailed anomaly diagnosis.
	sd := NewStreamDecoder(registry, sourceAddr, "udp", lookupBinding)
	frames, anomalies := sd.PushAt(packet, now)
	if sd.BufferedLen() > 0 {
		anomalies = append(anomalies, FrameAnomalyLog{
			OccurredAt: now,
			SourceAddr: sourceAddr,
			Transport:  "udp",
			Reason:     AnomalyUDPTruncated,
			RawHex:     FormatHexSpaced(sd.buf),
			Detail:     fmt.Sprintf("truncated UDP datagram (%d residual bytes < declared frame length)", sd.BufferedLen()),
		})
	}
	return frames, anomalies
}

// BufferedLen returns the count of unconsumed partial-frame bytes waiting in the TCP reassembly buffer.
func (d *StreamDecoder) BufferedLen() int {
	return len(d.buf)
}

func (d *StreamDecoder) isWaitExpired(now time.Time) bool {
	return !d.waitStartedAt.IsZero() && now.Sub(d.waitStartedAt) >= d.assemblyTimeout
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

func (d *StreamDecoder) resolveBound10NTemplates(matched10 []ProtocolTemplate) ([]ProtocolTemplate, bool) {
	if d.lookupBinding == nil || len(d.buf) < 4 {
		return nil, false
	}
	var out []ProtocolTemplate
	for _, tpl := range matched10 {
		addr := FormatDeviceAddr(byteOrderFor(tpl.Endianness).Uint16(d.buf[2:4]))
		b := d.lookupBinding(addr)
		if b.Bound && b.ProtocolVersion == Version10Plus4N {
			if b.TemplateID == "" || b.TemplateID == tpl.ID {
				out = append(out, tpl)
			}
		}
	}
	return out, len(out) > 0
}

func (d *StreamDecoder) tryComplete14NAtOffset0(matched14 []ProtocolTemplate) *DecodedFrame {
	if len(d.buf) < MinFrame14Len {
		return nil
	}
	declaredLen := int(binary.LittleEndian.Uint16(d.buf[2:4]))
	if declaredLen < MinFrame14Len || declaredLen > MaxFrame14Len || (declaredLen-MinFrame14Len)%4 != 0 || len(d.buf) < declaredLen {
		return nil
	}
	candidate := d.buf[:declaredLen]
	for _, tpl := range d.resolveBound14NTemplates(matched14, candidate) {
		if df, _, err := DecodeExactFrame(tpl, candidate); err == nil {
			d.buf = d.buf[declaredLen:]
			return df
		}
	}
	return nil
}

func (d *StreamDecoder) resolveBound14NTemplates(matched14 []ProtocolTemplate, candidate []byte) []ProtocolTemplate {
	if d.lookupBinding == nil || len(candidate) < 6 {
		return matched14
	}
	var bound []ProtocolTemplate
	for _, tpl := range matched14 {
		addr := FormatDeviceAddr(byteOrderFor(tpl.Endianness).Uint16(candidate[4:6]))
		b := d.lookupBinding(addr)
		if b.Bound && b.ProtocolVersion == Version14Plus4N {
			if b.TemplateID == "" || b.TemplateID == tpl.ID {
				bound = append(bound, tpl)
			}
		}
	}
	if len(bound) > 0 {
		return bound
	}
	return matched14
}

func (d *StreamDecoder) looksLikeUnbound10NHeader(matched10 []ProtocolTemplate) bool {
	if len(d.buf) < 6 {
		return false
	}
	declared14 := int(binary.LittleEndian.Uint16(d.buf[2:4]))
	// Do not stall obvious bad-length 14+4N probes (<14 or >512 when DeviceAddr isn't bound to 10+4N unless Cmd matches a 10+4N command AND addr isn't 10/900)
	if declared14 == 10 || declared14 == 900 {
		return false
	}
	for _, tpl := range matched10 {
		order := byteOrderFor(tpl.Endianness)
		addr := FormatDeviceAddr(order.Uint16(d.buf[2:4]))
		if d.lookupBinding != nil {
			b := d.lookupBinding(addr)
			if b.Bound && b.ProtocolVersion != Version10Plus4N {
				continue
			}
		}
		cmdCode := order.Uint16(d.buf[4:6])
		if _, ok := FindCommand(tpl, cmdCode); ok {
			return true
		}
	}
	return false
}

func (d *StreamDecoder) eval10NCandidate(tpls10 []ProtocolTemplate) (*DecodedFrame, int, string, string, []byte) {
	if len(d.buf) < 6 {
		return nil, 6, "", "", nil
	}
	var lastReason = AnomalyUnknownCmd
	var lastDetail string
	var lastSample []byte

	for _, tpl := range tpls10 {
		order := byteOrderFor(tpl.Endianness)
		cmdCode := order.Uint16(d.buf[4:6])
		cmdDef, hasCmd := FindCommand(tpl, cmdCode)
		if !hasCmd {
			n := minIntSlice(len(d.buf), 14)
			lastSample = d.buf[:n]
			lastDetail = fmt.Sprintf("unknown 10+4N Cmd 0x%04X in template %s; slid 1 byte", cmdCode, tpl.ID)
			continue
		}
		expectedLen := 10 + 4*cmdDef.ExpectedSlots
		if len(d.buf) < expectedLen {
			return nil, expectedLen, "", "", nil
		}
		candidate := d.buf[:expectedLen]
		df, reason, err := DecodeExactFrame(tpl, candidate)
		if err == nil {
			d.buf = d.buf[expectedLen:]
			return df, 0, "", "", nil
		}
		lastReason = reason
		lastDetail = fmt.Sprintf("10+4N validation failed (%v); slid 1 byte", err)
		lastSample = candidate
	}
	if len(lastSample) == 0 {
		lastSample = d.buf[:minIntSlice(len(d.buf), 14)]
	}
	return nil, 0, lastReason, lastDetail, lastSample
}

func (d *StreamDecoder) eval10NCandidateNoWait(tpls10 []ProtocolTemplate) (*DecodedFrame, int, string, string, []byte) {
	if len(d.buf) < 10 {
		return nil, 0, "", "", nil
	}
	for _, tpl := range tpls10 {
		order := byteOrderFor(tpl.Endianness)
		addr := FormatDeviceAddr(order.Uint16(d.buf[2:4]))
		if d.lookupBinding != nil {
			b := d.lookupBinding(addr)
			if b.Bound && b.ProtocolVersion != Version10Plus4N {
				continue
			}
		}
		cmdCode := order.Uint16(d.buf[4:6])
		cmdDef, hasCmd := FindCommand(tpl, cmdCode)
		if !hasCmd {
			continue
		}
		expectedLen := 10 + 4*cmdDef.ExpectedSlots
		if len(d.buf) < expectedLen {
			continue
		}
		candidate := d.buf[:expectedLen]
		if df, _, err := DecodeExactFrame(tpl, candidate); err == nil {
			d.buf = d.buf[expectedLen:]
			return df, 0, "", "", nil
		}
	}
	return nil, 0, "", "", nil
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

func firstNonEmptyStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func minIntSlice(a, b int) int {
	if a < b {
		return a
	}
	return b
}
