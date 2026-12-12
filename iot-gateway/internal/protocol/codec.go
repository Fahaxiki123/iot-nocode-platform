package protocol

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// ParseHexBytes parses hex strings with optional spaces, "0x" prefixes, colons, or hyphens.
func ParseHexBytes(s string) ([]byte, error) {
	clean := strings.TrimSpace(s)
	clean = strings.ReplaceAll(clean, "0x", "")
	clean = strings.ReplaceAll(clean, "0X", "")
	var b strings.Builder
	b.Grow(len(clean))
	for i := 0; i < len(clean); i++ {
		ch := clean[i]
		switch {
		case (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && cLowerHex(ch)):
			b.WriteByte(ch)
		case ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' || ch == ':' || ch == '-' || ch == ',':
			continue
		default:
			return nil, fmt.Errorf("invalid hex character %q", ch)
		}
	}
	hexStr := b.String()
	if len(hexStr) == 0 {
		return nil, errors.New("empty hex input")
	}
	if len(hexStr)%2 != 0 {
		return nil, fmt.Errorf("odd hex length %d", len(hexStr))
	}
	return hex.DecodeString(hexStr)
}

func cLowerHex(ch byte) bool {
	return ch <= 'F'
}

// FormatHexCompact formats bytes as uppercase contiguous hex (e.g. "AA55").
func FormatHexCompact(b []byte) string {
	return strings.ToUpper(hex.EncodeToString(b))
}

// FormatHexSpaced formats bytes as uppercase space-separated hex (e.g. "AA 55 16 00").
func FormatHexSpaced(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.Grow(len(b)*3 - 1)
	const digits = "0123456789ABCDEF"
	for i, v := range b {
		if i > 0 {
			sb.WriteByte(' ')
		}
		sb.WriteByte(digits[v>>4])
		sb.WriteByte(digits[v&0x0F])
	}
	return sb.String()
}

// ParseUint16Hex parses "0x0101" or "0101" into uint16.
func ParseUint16Hex(s string) (uint16, error) {
	clean := strings.TrimSpace(s)
	if clean == "" {
		return 0, errors.New("empty uint16")
	}
	if strings.HasPrefix(clean, "0x") || strings.HasPrefix(clean, "0X") {
		v, err := strconv.ParseUint(clean[2:], 16, 16)
		return uint16(v), err
	}
	v, err := strconv.ParseUint(clean, 16, 16)
	if err != nil {
		return 0, err
	}
	return uint16(v), nil
}

// FormatCmdHex formats a 16-bit command code consistently as "0x0101".
func FormatCmdHex(cmd uint16) string {
	return fmt.Sprintf("0x%04X", cmd)
}

// FormatDeviceAddr formats a 16-bit device address canonically as "0x0101" (aligned across PG seed, simulator, and Web Portal).
func FormatDeviceAddr(addr uint16) string {
	return fmt.Sprintf("0x%04X", addr)
}

// NormalizeDeviceAddr preserves opaque IDs. Legacy binary addresses alone
// are hexadecimal 1..4 digit values, optionally prefixed by 0x. Never turn
// the numeric suffix of an unrelated asset ID into a downlink address.
func NormalizeDeviceAddr(addr string) string {
	clean := strings.TrimSpace(addr)
	if u16, err := ParseDeviceAddrUint16(clean); err == nil {
		return FormatDeviceAddr(u16)
	}
	if len(clean) > 2 && (strings.HasPrefix(clean, "0X") || strings.HasPrefix(clean, "0x")) {
		return "0x" + strings.ToUpper(clean[2:])
	}
	return strings.ToUpper(clean)
}

func ParseDeviceAddrUint16(addr string) (uint16, error) {
	clean := strings.TrimSpace(addr)
	if strings.HasPrefix(clean, "0x") || strings.HasPrefix(clean, "0X") {
		clean = clean[2:]
	}
	if clean == "" || len(clean) > 4 {
		return 0, fmt.Errorf("invalid legacy device address %q", addr)
	}
	v, err := strconv.ParseUint(clean, 16, 16)
	if err != nil {
		return 0, fmt.Errorf("invalid legacy device address %q", addr)
	}
	return uint16(v), nil
}

// CloneTemplate returns a deep copy of tpl with completely independent slices, maps, and pointers
// so concurrent readers/decoders and registry hot-reloads NEVER share mutable state (#1 Data Race fix).
func CloneTemplate(tpl ProtocolTemplate) ProtocolTemplate {
	cp := tpl
	if len(tpl.Commands) > 0 {
		cp.Commands = make([]CommandDef, len(tpl.Commands))
		for i, c := range tpl.Commands {
			cc := c
			if len(c.Capabilities) > 0 {
				cc.Capabilities = make([]string, len(c.Capabilities))
				copy(cc.Capabilities, c.Capabilities)
			} else {
				cc.Capabilities = nil
			}
			if len(c.Slots) > 0 {
				cc.Slots = make([]SlotDef, len(c.Slots))
				for j, s := range c.Slots {
					sc := s
					if s.Min != nil {
						v := *s.Min
						sc.Min = &v
					}
					if s.Max != nil {
						v := *s.Max
						sc.Max = &v
					}
					if len(s.EnumLabels) > 0 {
						sc.EnumLabels = make(map[string]string, len(s.EnumLabels))
						for k, v := range s.EnumLabels {
							sc.EnumLabels[k] = v
						}
					} else {
						sc.EnumLabels = nil
					}
					cc.Slots[j] = sc
				}
			} else {
				cc.Slots = nil
			}
			cp.Commands[i] = cc
		}
	} else {
		cp.Commands = nil
	}
	return cp
}

// NormalizeTemplate deep-copies tpl and populates defaults without EVER mutating the caller's slices/maps in-place.
func NormalizeTemplate(tpl ProtocolTemplate) ProtocolTemplate {
	tpl = CloneTemplate(tpl)
	if tpl.Revision < 1 {
		tpl.Revision = 1
	}
	if strings.TrimSpace(tpl.VersionType) == "" {
		tpl.VersionType = Version14Plus4N
	}
	if strings.TrimSpace(tpl.HeaderHex) == "" {
		tpl.HeaderHex = "AA55"
	} else if hb, err := ParseHexBytes(tpl.HeaderHex); err == nil && len(hb) == 2 {
		tpl.HeaderHex = FormatHexCompact(hb)
	}
	if strings.TrimSpace(tpl.TailHex) == "" {
		tpl.TailHex = "55AA"
	} else if tb, err := ParseHexBytes(tpl.TailHex); err == nil && len(tb) == 2 {
		tpl.TailHex = FormatHexCompact(tb)
	}
	if !strings.EqualFold(tpl.Endianness, EndianBig) {
		tpl.Endianness = EndianLittle
	} else {
		tpl.Endianness = EndianBig
	}
	if strings.TrimSpace(tpl.ChecksumAlgo) == "" {
		tpl.ChecksumAlgo = ChecksumCRC16Modbus
	} else {
		tpl.ChecksumAlgo = strings.ToUpper(strings.TrimSpace(tpl.ChecksumAlgo))
	}
	if strings.TrimSpace(tpl.SpecStatus) == "" {
		tpl.SpecStatus = SpecStatusPendingBoardLock
	}
	if strings.TrimSpace(tpl.SpecStatusLabel) == "" {
		tpl.SpecStatusLabel = SpecStatusLabelPending
	}

	for i := range tpl.Commands {
		dir := strings.ToLower(strings.TrimSpace(tpl.Commands[i].Direction))
		// An explicit direction wins over stale flags retained by older editors.
		if dir == "" {
			switch {
			case tpl.Commands[i].IsControl:
				dir = "downlink"
			case tpl.Commands[i].IsReceipt:
				dir = "receipt"
			default:
				code, _ := ParseUint16Hex(tpl.Commands[i].CmdHex)
				if code&0x8000 != 0 {
					dir = "receipt"
				} else {
					dir = "uplink"
				}
			}
		}
		switch dir {
		case "up":
			dir = "uplink"
		case "down", "control":
			dir = "downlink"
		case "ack":
			dir = "receipt"
		}
		tpl.Commands[i].Direction = dir
		tpl.Commands[i].IsControl = dir == "downlink"
		tpl.Commands[i].IsReceipt = dir == "receipt"
		if code, err := ParseUint16Hex(tpl.Commands[i].CmdHex); err == nil {
			tpl.Commands[i].CmdHex = FormatCmdHex(code)
			if tpl.Commands[i].PairedCmdHex == "" && tpl.VersionType == Version14Plus4N {
				switch dir {
				case "receipt":
					tpl.Commands[i].PairedCmdHex = FormatCmdHex(code &^ 0x8000)
				case "downlink":
					tpl.Commands[i].PairedCmdHex = FormatCmdHex(code | 0x8000)
				}
			}
		}
		if pCode, err := ParseUint16Hex(tpl.Commands[i].PairedCmdHex); err == nil {
			tpl.Commands[i].PairedCmdHex = FormatCmdHex(pCode)
		}
		if tpl.Commands[i].ExpectedSlots == 0 && len(tpl.Commands[i].Slots) > 0 {
			tpl.Commands[i].ExpectedSlots = len(tpl.Commands[i].Slots)
		}
		for j := range tpl.Commands[i].Slots {
			if tpl.Commands[i].Slots[j].Scale == 0 {
				tpl.Commands[i].Slots[j].Scale = 1.0
			}
			if tpl.Commands[i].Slots[j].DataType == "" {
				tpl.Commands[i].Slots[j].DataType = SlotTypeFloat32
			}
			if strings.EqualFold(tpl.Commands[i].Slots[j].GpsRole, "none") {
				tpl.Commands[i].Slots[j].GpsRole = ""
			}
			// Sync ControlKind <-> ControlWidget metadata cleanly
			ck := strings.ToLower(strings.TrimSpace(tpl.Commands[i].Slots[j].ControlKind))
			cw := strings.ToLower(strings.TrimSpace(tpl.Commands[i].Slots[j].ControlWidget))
			if ck == "" && cw != "" {
				ck = cw
			}
			if cw == "" && ck != "" {
				cw = ck
			}
			tpl.Commands[i].Slots[j].ControlKind = ck
			tpl.Commands[i].Slots[j].ControlWidget = cw
		}
		// Infer capabilities for downlink control commands if not explicitly set
		if tpl.Commands[i].IsControl && len(tpl.Commands[i].Capabilities) == 0 {
			var caps []string
			for _, s := range tpl.Commands[i].Slots {
				fk := strings.ToLower(s.FieldKey)
				if strings.Contains(fk, "pump") || strings.Contains(fk, "switch") {
					caps = appendCapUnique(caps, CapabilityPumpSwitch)
				}
				if strings.Contains(fk, "pressure") || strings.Contains(fk, "setpoint") {
					caps = appendCapUnique(caps, CapabilitySetPressure)
				}
			}
			tpl.Commands[i].Capabilities = caps
		}
	}
	if tpl.UpdatedAt.IsZero() {
		tpl.UpdatedAt = time.Now().UTC()
	}
	tpl.normalized = true
	return tpl
}

func appendCapUnique(list []string, val string) []string {
	for _, x := range list {
		if x == val {
			return list
		}
	}
	return append(list, val)
}

// ParseCommandsJSON flexibly parses commands JSONB supporting both camelCase and snake_case keys.
func ParseCommandsJSON(raw []byte) ([]CommandDef, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	var generic []map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return nil, err
	}
	cmds := make([]CommandDef, 0, len(generic))
	for _, m := range generic {
		var c CommandDef
		c.CmdHex = strAny(m, "cmdHex", "cmd_hex", "cmd")
		c.Name = strAny(m, "name", "label", "title")
		c.Direction = strAny(m, "direction", "dir")
		c.EventOnly = boolAny(m, "eventOnly", "event_only")
		c.ExpectedSlots = intAny(m, "expectedSlots", "expected_slots", "expectedN", "expected_n", "slotCount", "slot_count", "n")
		c.PairedCmdHex = strAny(m, "pairedCmdHex", "paired_cmd_hex", "pairedAckCmdHex", "pairedDownCmdHex", "pairedCmd", "ackCmdHex", "ack_cmd_hex")
		c.IsReceipt = boolAny(m, "isReceipt", "is_receipt") || strings.EqualFold(c.Direction, "receipt") || strings.EqualFold(c.Direction, "ack")
		c.IsControl = boolAny(m, "isControl", "is_control") || strings.EqualFold(c.Direction, "downlink") || strings.EqualFold(c.Direction, "down")

		if rawCaps, ok := m["capabilities"]; ok && rawCaps != nil {
			if capArr, ok2 := rawCaps.([]any); ok2 {
				for _, item := range capArr {
					if s, ok3 := item.(string); ok3 && strings.TrimSpace(s) != "" {
						c.Capabilities = appendCapUnique(c.Capabilities, strings.TrimSpace(s))
					}
				}
			}
		}

		rawSlots, ok := m["slots"]
		if !ok || rawSlots == nil {
			rawSlots = m["fields"]
		}
		if rawSlots != nil {
			sb, _ := json.Marshal(rawSlots)
			var slotMaps []map[string]any
			if json.Unmarshal(sb, &slotMaps) == nil {
				for idx, sm := range slotMaps {
					role := strAny(sm, "gpsRole", "gps_role")
					if strings.EqualFold(role, "none") {
						role = ""
					}
					ck := strAny(sm, "controlKind", "control_kind")
					cw := strAny(sm, "controlWidget", "control_widget")
					if ck == "" {
						ck = cw
					}
					if cw == "" {
						cw = ck
					}
					var enumLabels map[string]string
					if rawEnum, okE := sm["enumLabels"]; okE && rawEnum != nil {
						if em, okM := rawEnum.(map[string]any); okM && len(em) > 0 {
							enumLabels = make(map[string]string, len(em))
							for k, v := range em {
								if s, okS := v.(string); okS {
									enumLabels[k] = s
								}
							}
						}
					} else if rawEnum, okE := sm["enum_labels"]; okE && rawEnum != nil {
						if em, okM := rawEnum.(map[string]any); okM && len(em) > 0 {
							enumLabels = make(map[string]string, len(em))
							for k, v := range em {
								if s, okS := v.(string); okS {
									enumLabels[k] = s
								}
							}
						}
					}
					sd := SlotDef{
						AckFieldKey:   strAny(sm, "ackFieldKey", "ack_field_key"),
						SlotIndex:     intAnyDefault(sm, idx, "slotIndex", "slot_index", "index"),
						FieldKey:      strAny(sm, "fieldKey", "field_key", "key"),
						Label:         strAny(sm, "label", "name", "displayName", "display_name"),
						DataType:      strAny(sm, "dataType", "data_type", "type"),
						Scale:         floatAnyDefault(sm, 1.0, "scale"),
						Offset:        floatAnyDefault(sm, 0.0, "offset"),
						Unit:          strAny(sm, "unit"),
						Tolerance:     floatAnyDefault(sm, 0.0, "tolerance"),
						ControlKind:   ck,
						ControlWidget: cw,
						Min:           floatPtrAny(sm, "min", "minValue", "min_value"),
						Max:           floatPtrAny(sm, "max", "maxValue", "max_value"),
						EnumLabels:    enumLabels,
						GpsRole:       role,
						GpsFormat:     strAny(sm, "gpsFormat", "gps_format"),
						CoordSystem:   strAny(sm, "coordSystem", "coord_system"),
					}
					if sd.GpsRole == "" {
						if sd.FieldKey == "lon" || sd.FieldKey == "longitude" {
							sd.GpsRole = "lon"
						} else if sd.FieldKey == "lat" || sd.FieldKey == "latitude" {
							sd.GpsRole = "lat"
						}
					}
					c.Slots = append(c.Slots, sd)
				}
			}
		}
		if c.ExpectedSlots == 0 && len(c.Slots) > 0 {
			c.ExpectedSlots = len(c.Slots)
		}
		cmds = append(cmds, c)
	}
	return cmds, nil
}

// FindCommand looks up cmdCode inside tpl.Commands.
func FindCommand(tpl ProtocolTemplate, cmdCode uint16) (*CommandDef, bool) {
	for i := range tpl.Commands {
		c, err := ParseUint16Hex(tpl.Commands[i].CmdHex)
		if err == nil && c == cmdCode {
			return &tpl.Commands[i], true
		}
	}
	return nil, false
}

// EncodeFrame builds a byte-exact 10+4N or 14+4N binary frame from slot values.
func EncodeFrame(tpl ProtocolTemplate, deviceAddr uint16, cmdCode uint16, seqID uint16, slotValues []float64) ([]byte, error) {
	if !tpl.normalized {
		tpl = NormalizeTemplate(tpl)
	}
	if len(slotValues) > MaxSlotCount {
		return nil, fmt.Errorf("slot count %d exceeds max %d", len(slotValues), MaxSlotCount)
	}
	for i, v := range slotValues {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("slot %d contains NaN or Inf", i)
		}
	}
	header, err := ParseHexBytes(tpl.HeaderHex)
	if err != nil || len(header) != 2 {
		return nil, errors.New("invalid template header")
	}
	tail, err := ParseHexBytes(tpl.TailHex)
	if err != nil || len(tail) != 2 {
		return nil, errors.New("invalid template tail")
	}
	order := byteOrderFor(tpl.Endianness)
	cmdDef, found := FindCommand(tpl, cmdCode)
	if !found || cmdDef.ExpectedSlots != len(slotValues) {
		return nil, fmt.Errorf("unknown command or wrong slot count for 0x%04X", cmdCode)
	}
	n := len(slotValues)
	dataBytes := make([]byte, n*4)
	for i, val := range slotValues {
		var slot SlotDef
		slot.DataType = SlotTypeFloat32
		slot.Scale = 1.0
		if cmdDef != nil && i < len(cmdDef.Slots) {
			slot = cmdDef.Slots[i]
			if slot.Scale == 0 {
				slot.Scale = 1.0
			}
		}
		if err := encodeSlotBytes(dataBytes[i*4:(i+1)*4], val, slot, order); err != nil {
			return nil, fmt.Errorf("slot %d: %w", i, err)
		}
	}

	if tpl.VersionType == Version10Plus4N {
		totalLen := 10 + 4*n
		buf := make([]byte, totalLen)
		copy(buf[0:2], header)
		order.PutUint16(buf[2:4], deviceAddr)
		order.PutUint16(buf[4:6], cmdCode)
		copy(buf[6:6+4*n], dataBytes)
		crc := ComputeChecksum(tpl.ChecksumAlgo, tpl.Endianness, buf[0:6+4*n])
		chk := EncodeChecksum(tpl.ChecksumAlgo, tpl.Endianness, crc)
		copy(buf[6+4*n:8+4*n], chk[:])
		copy(buf[8+4*n:10+4*n], tail)
		return buf, nil
	}

	// 14+4N
	frameLen := uint16(14 + 4*n)
	buf := make([]byte, int(frameLen))
	copy(buf[0:2], header)
	order.PutUint16(buf[2:4], frameLen)
	order.PutUint16(buf[4:6], deviceAddr)
	order.PutUint16(buf[6:8], cmdCode)
	order.PutUint16(buf[8:10], seqID)
	copy(buf[10:10+4*n], dataBytes)
	crc := ComputeChecksum(tpl.ChecksumAlgo, tpl.Endianness, buf[0:10+4*n])
	chk := EncodeChecksum(tpl.ChecksumAlgo, tpl.Endianness, crc)
	copy(buf[10+4*n:12+4*n], chk[:])
	copy(buf[12+4*n:14+4*n], tail)
	return buf, nil
}

// EncodedValue validates the actual wire quantity. Engineering values can be
// negative or fractional even for unsigned raw slots with a scale and offset.
func EncodedValue(val float64, slot SlotDef) (float64, error) {
	scale := slot.Scale
	if scale == 0 {
		scale = 1
	}
	raw := (val - slot.Offset) / scale
	if math.IsNaN(raw) || math.IsInf(raw, 0) {
		return 0, errors.New("non-finite wire value")
	}
	switch strings.ToLower(strings.TrimSpace(slot.DataType)) {
	case SlotTypeInt32, SlotTypeUint32:
		whole := math.Round(raw)
		// Permit only roundoff from converting scaled decimal engineering units.
		if scale == 1 && slot.Offset == 0 && whole != raw || math.Abs(raw-whole) > 4*math.Abs(math.Nextafter(raw, math.Inf(1))-raw) {
			return 0, errors.New("fractional integer wire value")
		}
		if strings.EqualFold(strings.TrimSpace(slot.DataType), SlotTypeUint32) {
			if whole < 0 || whole > math.MaxUint32 {
				return 0, errors.New("uint32 out of range")
			}
		} else if whole < math.MinInt32 || whole > math.MaxInt32 {
			return 0, errors.New("int32 out of range")
		}
		return whole, nil
	case "", SlotTypeFloat32:
		if math.Abs(raw) > math.MaxFloat32 {
			return 0, errors.New("float32 out of range")
		}
		return float64(float32(raw)), nil
	default:
		return 0, fmt.Errorf("unsupported slot type %q", slot.DataType)
	}
}

func encodeSlotBytes(dst []byte, val float64, slot SlotDef, order binary.ByteOrder) error {
	raw, err := EncodedValue(val, slot)
	if err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(slot.DataType)) {
	case SlotTypeInt32:
		order.PutUint32(dst, uint32(int32(raw)))
	case SlotTypeUint32:
		order.PutUint32(dst, uint32(raw))
	default:
		order.PutUint32(dst, math.Float32bits(float32(raw)))
	}
	return nil
}

func decodeSlotBytes(src []byte, slotIndex int, slot *SlotDef, order binary.ByteOrder) (DecodedField, error) {
	u32 := order.Uint32(src[:4])
	dt := SlotTypeFloat32
	scale := 1.0
	offset := 0.0
	key := fmt.Sprintf("slot_%d", slotIndex)
	label := fmt.Sprintf("槽位 #%d", slotIndex)
	unit := ""
	if slot != nil {
		if slot.DataType != "" {
			dt = strings.ToLower(strings.TrimSpace(slot.DataType))
		}
		if slot.Scale != 0 {
			scale = slot.Scale
		}
		offset = slot.Offset
		if slot.FieldKey != "" {
			key = slot.FieldKey
		}
		if slot.Label != "" {
			label = slot.Label
		}
		unit = slot.Unit
	}
	var rawVal float64
	switch dt {
	case SlotTypeInt32:
		rawVal = float64(int32(u32))
	case SlotTypeUint32:
		rawVal = float64(u32)
	default:
		dt = SlotTypeFloat32
		f32 := math.Float32frombits(u32)
		if math.IsNaN(float64(f32)) || math.IsInf(float64(f32), 0) {
			return DecodedField{}, fmt.Errorf("slot %d (%s) contains IEEE-754 NaN/Inf (0x%08X)", slotIndex, key, u32)
		}
		rawVal = float64(f32)
	}
	scaled := rawVal*scale + offset
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) {
		return DecodedField{}, fmt.Errorf("slot %d (%s) scaled value overflowed NaN/Inf", slotIndex, key)
	}
	val := math.Round(scaled*1e6) / 1e6
	return DecodedField{
		SlotIndex: slotIndex,
		Key:       key,
		Label:     label,
		DataType:  dt,
		RawHex:    FormatHexCompact(src[:4]),
		RawUint32: u32,
		RawValue:  math.Round(rawVal*1e6) / 1e6,
		Value:     val,
		Unit:      unit,
	}, nil
}

// DecodeExactFrame validates and decodes a single complete 14+4N or 10+4N frame buffer against tpl.
// Strictly requires a defined command in tpl with matching ExpectedSlots, and rejects NaN/Inf floats.
func DecodeExactFrame(tpl ProtocolTemplate, raw []byte) (*DecodedFrame, string, error) {
	if !tpl.normalized {
		tpl = NormalizeTemplate(tpl)
	}
	header, _ := ParseHexBytes(tpl.HeaderHex)
	tail, _ := ParseHexBytes(tpl.TailHex)
	order := byteOrderFor(tpl.Endianness)

	if tpl.VersionType == Version10Plus4N {
		if len(raw) < 10 || len(raw) > 10+4*MaxSlotCount || (len(raw)-10)%4 != 0 {
			return nil, AnomalyBadLength, fmt.Errorf("invalid 10+4N length %d", len(raw))
		}
		if !bytes.Equal(raw[0:2], header) {
			return nil, AnomalyBadLength, errors.New("header mismatch")
		}
		n := (len(raw) - 10) / 4
		addrID := order.Uint16(raw[2:4])
		cmdCode := order.Uint16(raw[4:6])
		cmdDef, hasCmd := FindCommand(tpl, cmdCode)
		if !hasCmd {
			return nil, AnomalyUnknownCmd, fmt.Errorf("unknown 10+4N command 0x%04X in template %s", cmdCode, tpl.ID)
		}
		if cmdDef.ExpectedSlots != n {
			return nil, AnomalyBadLength, fmt.Errorf("10+4N slot mismatch for 0x%04X: got %d expected %d", cmdCode, n, cmdDef.ExpectedSlots)
		}
		if !bytes.Equal(raw[len(raw)-2:], tail) {
			return nil, AnomalyTailMismatch, errors.New("tail mismatch")
		}
		expectedCRC := ComputeChecksum(tpl.ChecksumAlgo, tpl.Endianness, raw[:len(raw)-4])
		expectedWire := EncodeChecksum(tpl.ChecksumAlgo, tpl.Endianness, expectedCRC)
		if !bytes.Equal(raw[len(raw)-4:len(raw)-2], expectedWire[:]) {
			return nil, AnomalyCRCMismatch, errors.New("checksum mismatch")
		}
		df, err := buildDecodedFrame(tpl, raw, addrID, cmdCode, 0, raw[6:len(raw)-4], raw[len(raw)-4:len(raw)-2], cmdDef, order, false)
		if err != nil {
			return nil, AnomalyInvalidFloat, err
		}
		return df, "", nil
	}

	// 14+4N
	if len(raw) < MinFrame14Len {
		return nil, AnomalyBadLength, fmt.Errorf("frame shorter than 14 bytes (%d)", len(raw))
	}
	if !bytes.Equal(raw[0:2], header) {
		return nil, AnomalyBadLength, errors.New("header mismatch")
	}
	declaredLen := int(order.Uint16(raw[2:4]))
	if declaredLen < MinFrame14Len || declaredLen > MaxFrame14Len || (declaredLen-MinFrame14Len)%4 != 0 {
		return nil, AnomalyBadLength, fmt.Errorf("invalid 14+4N FrameLen=%d", declaredLen)
	}
	if len(raw) != declaredLen {
		return nil, AnomalyBadLength, fmt.Errorf("buffer length %d != declared FrameLen %d", len(raw), declaredLen)
	}
	if !bytes.Equal(raw[declaredLen-2:declaredLen], tail) {
		return nil, AnomalyTailMismatch, errors.New("tail mismatch")
	}
	expectedCRC := ComputeChecksum(tpl.ChecksumAlgo, tpl.Endianness, raw[:declaredLen-4])
	expectedWire := EncodeChecksum(tpl.ChecksumAlgo, tpl.Endianness, expectedCRC)
	if !bytes.Equal(raw[declaredLen-4:declaredLen-2], expectedWire[:]) {
		return nil, AnomalyCRCMismatch, errors.New("checksum mismatch")
	}

	addrID := order.Uint16(raw[4:6])
	cmdCode := order.Uint16(raw[6:8])
	seqID := order.Uint16(raw[8:10])
	n := (declaredLen - 14) / 4

	cmdDef, hasCmd := FindCommand(tpl, cmdCode)
	if !hasCmd {
		return nil, AnomalyUnknownCmd, fmt.Errorf("unknown 14+4N command 0x%04X in template %s", cmdCode, tpl.ID)
	}
	if cmdDef.ExpectedSlots != n {
		return nil, AnomalyBadLength, fmt.Errorf("14+4N slot mismatch for 0x%04X: got %d expected %d", cmdCode, n, cmdDef.ExpectedSlots)
	}

	df, err := buildDecodedFrame(tpl, raw, addrID, cmdCode, seqID, raw[10:declaredLen-4], raw[declaredLen-4:declaredLen-2], cmdDef, order, false)
	if err != nil {
		return nil, AnomalyInvalidFloat, err
	}
	return df, "", nil
}

// buildDecodedFrame decodes slots strictly from cmdDef.Slots (ZERO fallbackSlots borrowing across different commands!).
func buildDecodedFrame(
	tpl ProtocolTemplate,
	raw []byte,
	addrID uint16,
	cmdCode uint16,
	seqID uint16,
	dataPayload []byte,
	chkWire []byte,
	cmdDef *CommandDef,
	order binary.ByteOrder,
	lenientPreview bool,
) (*DecodedFrame, error) {
	n := len(dataPayload) / 4
	fields := make([]DecodedField, 0, n)
	values := make(map[string]float64, n)

	var hasLon, hasLat bool
	var rawLon, rawLat float64
	gpsFormat := GPSFormatFloatDeg
	coordSys := CoordWGS84

	for i := 0; i < n; i++ {
		var slotPtr *SlotDef
		if cmdDef != nil && i < len(cmdDef.Slots) {
			slotPtr = &cmdDef.Slots[i]
		}
		df, err := decodeSlotBytes(dataPayload[i*4:(i+1)*4], i, slotPtr, order)
		if err != nil {
			if !lenientPreview {
				return nil, err
			}
			df = DecodedField{
				SlotIndex: i,
				Key:       fmt.Sprintf("slot_%d", i),
				Label:     "非法浮点(NaN/Inf)",
				DataType:  SlotTypeFloat32,
				RawHex:    FormatHexCompact(dataPayload[i*4 : (i+1)*4]),
			}
		}
		fields = append(fields, df)
		values[df.Key] = df.Value

		role := ""
		if slotPtr != nil {
			role = strings.ToLower(strings.TrimSpace(slotPtr.GpsRole))
			if slotPtr.GpsFormat != "" {
				gpsFormat = slotPtr.GpsFormat
			}
			if slotPtr.CoordSystem != "" {
				coordSys = slotPtr.CoordSystem
			}
		}
		if role == "lon" {
			rawLon = ConvertGPSFormat(df.Value, gpsFormat)
			hasLon = true
		} else if role == "lat" {
			rawLat = ConvertGPSFormat(df.Value, gpsFormat)
			hasLat = true
		}
	}

	var gps GPSPoint
	if hasLon && hasLat && IsValidGPS(rawLon, rawLat) {
		wLon, wLat := AlignToWGS84(rawLon, rawLat, coordSys)
		gps = GPSPoint{
			HasGPS:            true,
			RawLon:            roundCoord(rawLon),
			RawLat:            roundCoord(rawLat),
			SourceCoordSystem: coordSys,
			WGS84Lon:          wLon,
			WGS84Lat:          wLat,
			Format:            gpsFormat,
		}
		values["lon"] = wLon
		values["lat"] = wLat
	}

	cmdName := "未注册命令码"
	dir := "uplink"
	isReceipt := false
	pairedCmd := ""
	if cmdDef != nil {
		if cmdDef.Name != "" {
			cmdName = cmdDef.Name
		}
		if cmdDef.Direction != "" {
			dir = cmdDef.Direction
		}
		isReceipt = cmdDef.IsReceipt || strings.EqualFold(cmdDef.Direction, "receipt")
		pairedCmd = cmdDef.PairedCmdHex
	}

	rawCopy := make([]byte, len(raw))
	copy(rawCopy, raw)

	return &DecodedFrame{
		TemplateID:       tpl.ID,
		TemplateRevision: tpl.Revision,
		VersionType:      tpl.VersionType,
		RawBytes:         rawCopy,
		RawHex:           FormatHexSpaced(rawCopy),
		FrameLen:         len(rawCopy),
		SlotCount:        n,
		HeaderHex:        FormatHexCompact(rawCopy[0:2]),
		TailHex:          FormatHexCompact(rawCopy[len(rawCopy)-2:]),
		DeviceAddr:       FormatDeviceAddr(addrID),
		DeviceAddrID:     addrID,
		CmdCode:          cmdCode,
		CmdHex:           FormatCmdHex(cmdCode),
		CmdName:          cmdName,
		Direction:        dir,
		IsReceipt:        isReceipt,
		PairedCmdHex:     pairedCmd,
		SeqID:            seqID,
		ChecksumAlgo:     tpl.ChecksumAlgo,
		ChecksumHex:      FormatHexCompact(chkWire),
		Fields:           fields,
		Values:           values,
		GPS:              gps,
		ReceivedAt:       time.Now().UTC(),
	}, nil
}

// PreviewHex inspects a hex frame string against tpl and produces a full visual diagnostic breakdown.
func PreviewHex(tpl ProtocolTemplate, rawHex string) PreviewResult {
	if !tpl.normalized {
		tpl = NormalizeTemplate(tpl)
	}
	res := PreviewResult{
		OK:              true,
		VersionType:     tpl.VersionType,
		TemplateID:      tpl.ID,
		SpecStatus:      tpl.SpecStatus,
		SpecStatusLabel: tpl.SpecStatusLabel,
		ChecksumAlgo:    tpl.ChecksumAlgo,
		DecodedValues:   map[string]float64{},
		Segments:        []FrameSegment{},
		Fields:          []DecodedField{},
	}

	raw, err := ParseHexBytes(rawHex)
	if err != nil {
		res.OK = false
		res.Valid = false
		res.AnomalyReason = "invalid_hex"
		res.Message = fmt.Sprintf("十六进制解析失败: %v", err)
		return res
	}

	res.RawHex = FormatHexSpaced(raw)
	res.ByteLength = len(raw)

	expectedHeader, _ := ParseHexBytes(tpl.HeaderHex)
	expectedTail, _ := ParseHexBytes(tpl.TailHex)
	order := byteOrderFor(tpl.Endianness)

	if tpl.VersionType == Version10Plus4N {
		if len(raw) < 10 {
			res.Valid = false
			res.AnomalyReason = AnomalyBadLength
			res.Message = fmt.Sprintf("10+4N 报文长度不足: 当前 %d 字节，最少 10 字节", len(raw))
			return res
		}
		res.HeaderHex = FormatHexCompact(raw[0:2])
		res.HeaderValid = bytes.Equal(raw[0:2], expectedHeader)
		res.TailHex = FormatHexCompact(raw[len(raw)-2:])
		res.TailValid = bytes.Equal(raw[len(raw)-2:], expectedTail)
		res.FrameLen = len(raw)

		addrID := order.Uint16(raw[2:4])
		cmdCode := order.Uint16(raw[4:6])
		res.DeviceAddr = FormatDeviceAddr(addrID)
		res.CmdHex = FormatCmdHex(cmdCode)
		cmdDef, hasCmd := FindCommand(tpl, cmdCode)
		if cmdDef != nil {
			res.CmdName = cmdDef.Name
		}

		res.Segments = append(res.Segments,
			FrameSegment{Name: "Header", Offset: 0, Length: 2, Hex: FormatHexCompact(raw[0:2]), Meaning: fmt.Sprintf("帧头 (期望 %s)", tpl.HeaderHex)},
			FrameSegment{Name: "DeviceAddr", Offset: 2, Length: 2, Hex: FormatHexCompact(raw[2:4]), Meaning: fmt.Sprintf("终端地址 %s", res.DeviceAddr)},
			FrameSegment{Name: "Cmd", Offset: 4, Length: 2, Hex: FormatHexCompact(raw[4:6]), Meaning: fmt.Sprintf("功能码 %s %s", res.CmdHex, res.CmdName)},
		)

		if (len(raw)-10)%4 != 0 || len(raw) > 10+4*MaxSlotCount {
			res.Valid = false
			res.AnomalyReason = AnomalyBadLength
			res.Message = fmt.Sprintf("10+4N 帧长 %d 不符合 4字节对齐约束", len(raw))
			return res
		}

		n := (len(raw) - 10) / 4
		res.SlotCount = n
		if n > 0 {
			res.Segments = append(res.Segments, FrameSegment{
				Name:    "Data",
				Offset:  6,
				Length:  4 * n,
				Hex:     FormatHexSpaced(raw[6 : 6+4*n]),
				Meaning: fmt.Sprintf("%d 个 4B 载荷数据槽位", n),
			})
		}

		expCRC := ComputeChecksum(tpl.ChecksumAlgo, tpl.Endianness, raw[:6+4*n])
		expWire := EncodeChecksum(tpl.ChecksumAlgo, tpl.Endianness, expCRC)
		actWire := raw[6+4*n : 8+4*n]
		res.ExpectedChecksumHex = FormatHexCompact(expWire[:])
		res.ActualChecksumHex = FormatHexCompact(actWire)
		res.ChecksumValid = bytes.Equal(actWire, expWire[:])

		chkStatus := "校验通过"
		if !res.ChecksumValid {
			chkStatus = fmt.Sprintf("校验失败 (期望 %s)", res.ExpectedChecksumHex)
		}
		res.Segments = append(res.Segments,
			FrameSegment{Name: "Checksum", Offset: 6 + 4*n, Length: 2, Hex: res.ActualChecksumHex, Meaning: fmt.Sprintf("%s %s", tpl.ChecksumAlgo, chkStatus)},
			FrameSegment{Name: "Tail", Offset: 8 + 4*n, Length: 2, Hex: res.TailHex, Meaning: fmt.Sprintf("帧尾 (期望 %s)", tpl.TailHex)},
		)

		df, floatErr := buildDecodedFrame(tpl, raw, addrID, cmdCode, 0, raw[6:6+4*n], actWire, cmdDef, order, false)
		if floatErr != nil {
			dfLenient, _ := buildDecodedFrame(tpl, raw, addrID, cmdCode, 0, raw[6:6+4*n], actWire, cmdDef, order, true)
			res.Fields = dfLenient.Fields
			res.Valid = false
			res.AnomalyReason = AnomalyInvalidFloat
			res.Message = floatErr.Error()
			return res
		}
		res.Fields = df.Fields
		res.DecodedValues = df.Values
		res.GPS = df.GPS
		res.CmdName = df.CmdName

		switch {
		case !res.HeaderValid:
			res.Valid = false
			res.AnomalyReason = AnomalyBadLength
			res.Message = "帧头不匹配"
		case !res.TailValid:
			res.Valid = false
			res.AnomalyReason = AnomalyTailMismatch
			res.Message = "帧尾不匹配，触发 1 字节滑动重同步"
		case !res.ChecksumValid:
			res.Valid = false
			res.AnomalyReason = AnomalyCRCMismatch
			res.Message = fmt.Sprintf("%s 校验不匹配 (实际 %s != 期望 %s)", tpl.ChecksumAlgo, res.ActualChecksumHex, res.ExpectedChecksumHex)
		case !hasCmd:
			res.Valid = false
			res.AnomalyReason = AnomalyUnknownCmd
			res.Message = fmt.Sprintf("模板 %s 未定义命令码 %s", tpl.ID, res.CmdHex)
		case cmdDef.ExpectedSlots != n:
			res.Valid = false
			res.AnomalyReason = AnomalyBadLength
			res.Message = fmt.Sprintf("槽位数不匹配: 当前 %d 个，命令 %s 期望 %d 个", n, res.CmdHex, cmdDef.ExpectedSlots)
		default:
			res.Valid = true
			res.Message = "10+4N 报文校验与模板语义核对通过"
		}
		return res
	}

	// 14+4N Preview
	if len(raw) < 4 {
		res.Valid = false
		res.AnomalyReason = AnomalyBadLength
		res.Message = "报文不足 4 字节，无法读取 Header 与 FrameLen"
		return res
	}
	res.HeaderHex = FormatHexCompact(raw[0:2])
	res.HeaderValid = bytes.Equal(raw[0:2], expectedHeader)
	declaredLen := int(order.Uint16(raw[2:4]))
	res.FrameLen = declaredLen

	res.Segments = append(res.Segments,
		FrameSegment{Name: "Header", Offset: 0, Length: 2, Hex: res.HeaderHex, Meaning: fmt.Sprintf("帧头 (期望 %s)", tpl.HeaderHex)},
		FrameSegment{Name: "FrameLen", Offset: 2, Length: 2, Hex: FormatHexCompact(raw[2:4]), Meaning: fmt.Sprintf("声明帧长 %d 字节 (uint16)", declaredLen)},
	)

	if declaredLen < MinFrame14Len || declaredLen > MaxFrame14Len || (declaredLen-MinFrame14Len)%4 != 0 {
		res.Valid = false
		res.AnomalyReason = AnomalyBadLength
		res.Message = fmt.Sprintf("非法 FrameLen=%d: 必须满足 14<=FrameLen<=512 且 (FrameLen-14)%%4==0，触发1字节滑动恢复", declaredLen)
		return res
	}
	if len(raw) != declaredLen {
		res.Valid = false
		res.AnomalyReason = AnomalyBadLength
		res.Message = fmt.Sprintf("实际字节数 %d 与声明 FrameLen %d 不一致", len(raw), declaredLen)
		return res
	}

	addrID := order.Uint16(raw[4:6])
	cmdCode := order.Uint16(raw[6:8])
	seqID := order.Uint16(raw[8:10])
	res.DeviceAddr = FormatDeviceAddr(addrID)
	res.CmdHex = FormatCmdHex(cmdCode)
	res.SeqID = seqID
	res.TailHex = FormatHexCompact(raw[declaredLen-2 : declaredLen])
	res.TailValid = bytes.Equal(raw[declaredLen-2:declaredLen], expectedTail)

	cmdDef, hasCmd := FindCommand(tpl, cmdCode)
	if cmdDef != nil {
		res.CmdName = cmdDef.Name
	}

	n := (declaredLen - 14) / 4
	res.SlotCount = n

	res.Segments = append(res.Segments,
		FrameSegment{Name: "DeviceAddr", Offset: 4, Length: 2, Hex: FormatHexCompact(raw[4:6]), Meaning: fmt.Sprintf("终端地址 %s", res.DeviceAddr)},
		FrameSegment{Name: "Cmd", Offset: 6, Length: 2, Hex: FormatHexCompact(raw[6:8]), Meaning: fmt.Sprintf("功能码 %s %s", res.CmdHex, res.CmdName)},
		FrameSegment{Name: "SeqID", Offset: 8, Length: 2, Hex: FormatHexCompact(raw[8:10]), Meaning: fmt.Sprintf("请求序号 #%d (uint16)", seqID)},
	)
	if n > 0 {
		res.Segments = append(res.Segments, FrameSegment{
			Name:    "Data",
			Offset:  10,
			Length:  4 * n,
			Hex:     FormatHexSpaced(raw[10 : 10+4*n]),
			Meaning: fmt.Sprintf("%d 个 4B 载荷数据槽位", n),
		})
	}

	expCRC := ComputeChecksum(tpl.ChecksumAlgo, tpl.Endianness, raw[:10+4*n])
	expWire := EncodeChecksum(tpl.ChecksumAlgo, tpl.Endianness, expCRC)
	actWire := raw[10+4*n : 12+4*n]
	res.ExpectedChecksumHex = FormatHexCompact(expWire[:])
	res.ActualChecksumHex = FormatHexCompact(actWire)
	res.ChecksumValid = bytes.Equal(actWire, expWire[:])

	chkStatus := "校验通过"
	if !res.ChecksumValid {
		chkStatus = fmt.Sprintf("校验失败 (期望 %s)", res.ExpectedChecksumHex)
	}
	res.Segments = append(res.Segments,
		FrameSegment{Name: "CRC16", Offset: 10 + 4*n, Length: 2, Hex: res.ActualChecksumHex, Meaning: fmt.Sprintf("%s %s", tpl.ChecksumAlgo, chkStatus)},
		FrameSegment{Name: "Tail", Offset: 12 + 4*n, Length: 2, Hex: res.TailHex, Meaning: fmt.Sprintf("帧尾 (期望 %s)", tpl.TailHex)},
	)

	df, floatErr := buildDecodedFrame(tpl, raw, addrID, cmdCode, seqID, raw[10:10+4*n], actWire, cmdDef, order, false)
	if floatErr != nil {
		dfLenient, _ := buildDecodedFrame(tpl, raw, addrID, cmdCode, seqID, raw[10:10+4*n], actWire, cmdDef, order, true)
		res.Fields = dfLenient.Fields
		res.Valid = false
		res.AnomalyReason = AnomalyInvalidFloat
		res.Message = floatErr.Error()
		return res
	}
	res.Fields = df.Fields
	res.DecodedValues = df.Values
	res.GPS = df.GPS
	res.CmdName = df.CmdName

	switch {
	case !res.HeaderValid:
		res.Valid = false
		res.AnomalyReason = AnomalyBadLength
		res.Message = "帧头不匹配"
	case !res.TailValid:
		res.Valid = false
		res.AnomalyReason = AnomalyTailMismatch
		res.Message = "帧尾不匹配，触发 1 字节滑动重同步"
	case !res.ChecksumValid:
		res.Valid = false
		res.AnomalyReason = AnomalyCRCMismatch
		res.Message = fmt.Sprintf("%s 校验失败 (实际 %s != 期望 %s)，将丢弃并记录异常日志", tpl.ChecksumAlgo, res.ActualChecksumHex, res.ExpectedChecksumHex)
	case !hasCmd:
		res.Valid = false
		res.AnomalyReason = AnomalyUnknownCmd
		res.Message = fmt.Sprintf("模板 %s 未定义命令码 %s", tpl.ID, res.CmdHex)
	case cmdDef.ExpectedSlots != n:
		res.Valid = false
		res.AnomalyReason = AnomalyBadLength
		res.Message = fmt.Sprintf("槽位数不匹配: 当前 %d 个，命令 %s 期望 %d 个", n, res.CmdHex, cmdDef.ExpectedSlots)
	default:
		res.Valid = true
		res.Message = "14+4N 报文解析、CRC 校验与模板语义核对通过"
	}
	return res
}

func strAny(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s, ok := v.(string); ok {
				return s
			}
			return fmt.Sprintf("%v", v)
		}
	}
	return ""
}

func intAny(m map[string]any, keys ...string) int {
	return intAnyDefault(m, 0, keys...)
}

func intAnyDefault(m map[string]any, def int, keys ...string) int {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			switch n := v.(type) {
			case float64:
				return int(n)
			case int:
				return n
			case int64:
				return int(n)
			case string:
				if p, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
					return p
				}
			}
		}
	}
	return def
}

func floatAnyDefault(m map[string]any, def float64, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			switch n := v.(type) {
			case float64:
				return n
			case int:
				return float64(n)
			case string:
				if p, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
					return p
				}
			}
		}
	}
	return def
}

func floatPtrAny(m map[string]any, keys ...string) *float64 {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			var parsed float64
			var valid bool
			switch n := v.(type) {
			case float64:
				parsed, valid = n, true
			case float32:
				parsed, valid = float64(n), true
			case int:
				parsed, valid = float64(n), true
			case int64:
				parsed, valid = float64(n), true
			case string:
				if p, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
					parsed, valid = p, true
				}
			}
			if valid && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
				out := parsed
				return &out
			}
		}
	}
	return nil
}

func boolAny(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			switch b := v.(type) {
			case bool:
				return b
			case float64:
				return b != 0
			case string:
				return strings.EqualFold(b, "true") || b == "1"
			}
		}
	}
	return false
}
