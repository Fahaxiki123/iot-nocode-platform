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
		case (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F'):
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

// ParseUint16Hex parses "0x0101", "0101", or decimal fallback into uint16.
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

// FormatDeviceAddr formats a 16-bit device address consistently as "0001".
func FormatDeviceAddr(addr uint16) string {
	return fmt.Sprintf("%04X", addr)
}

// ParseDeviceAddrUint16 converts "0001", "0x0001", "T-0001", "DEV-012", etc. into uint16.
func ParseDeviceAddrUint16(addr string) (uint16, error) {
	clean := strings.TrimSpace(addr)
	if clean == "" {
		return 0, errors.New("empty device address")
	}
	if strings.HasPrefix(clean, "0x") || strings.HasPrefix(clean, "0X") {
		v, err := strconv.ParseUint(clean[2:], 16, 16)
		return uint16(v), err
	}
	isAllHex := len(clean) <= 4
	for i := 0; i < len(clean) && isAllHex; i++ {
		c := clean[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			isAllHex = false
		}
	}
	if isAllHex {
		v, err := strconv.ParseUint(clean, 16, 16)
		return uint16(v), err
	}
	// Fallback: extract trailing decimal digits (e.g. "TERM-0012" -> 12)
	start := len(clean)
	for start > 0 && clean[start-1] >= '0' && clean[start-1] <= '9' {
		start--
	}
	if start < len(clean) {
		v, err := strconv.ParseUint(clean[start:], 10, 16)
		if err == nil {
			return uint16(v), nil
		}
	}
	return 0, fmt.Errorf("cannot convert deviceAddr %q to uint16", addr)
}

// NormalizeTemplate ensures default header/tail/endianness/checksum values are populated.
func NormalizeTemplate(tpl ProtocolTemplate) ProtocolTemplate {
	if strings.TrimSpace(tpl.VersionType) == "" {
		tpl.VersionType = Version14Plus4N
	}
	if strings.TrimSpace(tpl.HeaderHex) == "" {
		tpl.HeaderHex = "AA55"
	} else {
		if hb, err := ParseHexBytes(tpl.HeaderHex); err == nil && len(hb) == 2 {
			tpl.HeaderHex = FormatHexCompact(hb)
		}
	}
	if strings.TrimSpace(tpl.TailHex) == "" {
		tpl.TailHex = "55AA"
	} else {
		if tb, err := ParseHexBytes(tpl.TailHex); err == nil && len(tb) == 2 {
			tpl.TailHex = FormatHexCompact(tb)
		}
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
	for i := range tpl.Commands {
		if code, err := ParseUint16Hex(tpl.Commands[i].CmdHex); err == nil {
			tpl.Commands[i].CmdHex = FormatCmdHex(code)
			if code&0x8000 != 0 {
				tpl.Commands[i].IsReceipt = true
			}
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
		}
	}
	if tpl.UpdatedAt.IsZero() {
		tpl.UpdatedAt = time.Now().UTC()
	}
	return tpl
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
		c.ExpectedSlots = intAny(m, "expectedSlots", "expected_slots", "expectedN", "expected_n", "slotCount", "slot_count", "n")
		c.IsReceipt = boolAny(m, "isReceipt", "is_receipt") || strings.EqualFold(c.Direction, "receipt")
		c.IsControl = boolAny(m, "isControl", "is_control") || strings.EqualFold(c.Direction, "downlink")
		rawSlots, ok := m["slots"]
		if !ok || rawSlots == nil {
			rawSlots = m["fields"]
		}
		if rawSlots != nil {
			sb, _ := json.Marshal(rawSlots)
			var slotMaps []map[string]any
			if json.Unmarshal(sb, &slotMaps) == nil {
				for idx, sm := range slotMaps {
					sd := SlotDef{
						SlotIndex:   intAnyDefault(sm, idx, "slotIndex", "slot_index", "index"),
						FieldKey:    strAny(sm, "fieldKey", "field_key", "key"),
						Label:       strAny(sm, "label", "name", "displayName", "display_name"),
						DataType:    strAny(sm, "dataType", "data_type", "type"),
						Scale:       floatAnyDefault(sm, 1.0, "scale"),
						Offset:      floatAnyDefault(sm, 0.0, "offset"),
						Unit:        strAny(sm, "unit"),
						GpsRole:     strAny(sm, "gpsRole", "gps_role"),
						GpsFormat:   strAny(sm, "gpsFormat", "gps_format"),
						CoordSystem: strAny(sm, "coordSystem", "coord_system"),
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

func findCommand(tpl ProtocolTemplate, cmdCode uint16) (*CommandDef, bool) {
	for i := range tpl.Commands {
		c, err := ParseUint16Hex(tpl.Commands[i].CmdHex)
		if err == nil && c == cmdCode {
			return &tpl.Commands[i], true
		}
	}
	return nil, false
}

// IsLikelyReceiptCmd returns true if cmdCode is marked as receipt in template or uses the 0x8000 receipt bit.
func IsLikelyReceiptCmd(tpl ProtocolTemplate, cmdCode uint16) bool {
	if cmdDef, ok := findCommand(tpl, cmdCode); ok {
		if cmdDef.IsReceipt || strings.EqualFold(cmdDef.Direction, "receipt") {
			return true
		}
	}
	return (cmdCode&0x8000) != 0 || cmdCode == 0x0103 || cmdCode == 0x0202
}

// EncodeFrame builds a byte-exact 10+4N or 14+4N binary frame from slot values.
func EncodeFrame(tpl ProtocolTemplate, deviceAddr uint16, cmdCode uint16, seqID uint16, slotValues []float64) ([]byte, error) {
	tpl = NormalizeTemplate(tpl)
	if len(slotValues) > MaxSlotCount {
		return nil, fmt.Errorf("slot count %d exceeds max %d", len(slotValues), MaxSlotCount)
	}
	header, err := ParseHexBytes(tpl.HeaderHex)
	if err != nil || len(header) != 2 {
		header = []byte{0xAA, 0x55}
	}
	tail, err := ParseHexBytes(tpl.TailHex)
	if err != nil || len(tail) != 2 {
		tail = []byte{0x55, 0xAA}
	}
	order := byteOrderFor(tpl.Endianness)
	cmdDef, _ := findCommand(tpl, cmdCode)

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
		encodeSlotBytes(dataBytes[i*4:(i+1)*4], val, slot, order)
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

	// Default: 14+4N
	frameLen := uint16(14 + 4*n)
	buf := make([]byte, int(frameLen))
	copy(buf[0:2], header)
	binary.LittleEndian.PutUint16(buf[2:4], frameLen)
	order.PutUint16(buf[4:6], deviceAddr)
	order.PutUint16(buf[6:8], cmdCode)
	binary.LittleEndian.PutUint16(buf[8:10], seqID)
	copy(buf[10:10+4*n], dataBytes)
	crc := ComputeChecksum(tpl.ChecksumAlgo, tpl.Endianness, buf[0:10+4*n])
	chk := EncodeChecksum(tpl.ChecksumAlgo, tpl.Endianness, crc)
	copy(buf[10+4*n:12+4*n], chk[:])
	copy(buf[12+4*n:14+4*n], tail)
	return buf, nil
}

func encodeSlotBytes(dst []byte, val float64, slot SlotDef, order binary.ByteOrder) {
	scale := slot.Scale
	if scale == 0 {
		scale = 1.0
	}
	rawVal := (val - slot.Offset) / scale
	switch strings.ToLower(strings.TrimSpace(slot.DataType)) {
	case SlotTypeInt32:
		i32 := int32(math.Round(rawVal))
		order.PutUint32(dst, uint32(i32))
	case SlotTypeUint32:
		if rawVal < 0 {
			rawVal = 0
		}
		u32 := uint32(math.Round(rawVal))
		order.PutUint32(dst, u32)
	case SlotTypeFloat32:
		fallthrough
	default:
		order.PutUint32(dst, math.Float32bits(float32(rawVal)))
	}
}

func decodeSlotBytes(src []byte, slotIndex int, slot *SlotDef, order binary.ByteOrder) DecodedField {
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
			rawVal = 0
		} else {
			rawVal = float64(f32)
		}
	}
	val := math.Round((rawVal*scale+offset)*1e6) / 1e6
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
	}
}

// DecodeExactFrame validates and decodes a single complete 14+4N or 10+4N frame buffer against tpl.
// Returns (decodedFrame, anomalyReason, error).
func DecodeExactFrame(tpl ProtocolTemplate, raw []byte) (*DecodedFrame, string, error) {
	tpl = NormalizeTemplate(tpl)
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
		cmdDef, hasCmd := findCommand(tpl, cmdCode)
		if hasCmd && cmdDef.ExpectedSlots > 0 && cmdDef.ExpectedSlots != n {
			return nil, AnomalyBadLength, fmt.Errorf("10+4N slot mismatch: got %d expected %d", n, cmdDef.ExpectedSlots)
		}
		if !bytes.Equal(raw[len(raw)-2:], tail) {
			return nil, AnomalyTailMismatch, errors.New("tail mismatch")
		}
		expectedCRC := ComputeChecksum(tpl.ChecksumAlgo, tpl.Endianness, raw[:len(raw)-4])
		expectedWire := EncodeChecksum(tpl.ChecksumAlgo, tpl.Endianness, expectedCRC)
		if !bytes.Equal(raw[len(raw)-4:len(raw)-2], expectedWire[:]) {
			return nil, AnomalyCRCMismatch, errors.New("checksum mismatch")
		}
		return buildDecodedFrame(tpl, raw, addrID, cmdCode, 0, raw[6:len(raw)-4], raw[len(raw)-4:len(raw)-2], cmdDef, order), "", nil
	}

	// 14+4N
	if len(raw) < MinFrame14Len {
		return nil, AnomalyBadLength, fmt.Errorf("frame shorter than 14 bytes (%d)", len(raw))
	}
	if !bytes.Equal(raw[0:2], header) {
		return nil, AnomalyBadLength, errors.New("header mismatch")
	}
	declaredLen := int(binary.LittleEndian.Uint16(raw[2:4]))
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
	seqID := binary.LittleEndian.Uint16(raw[8:10])
	cmdDef, _ := findCommand(tpl, cmdCode)
	return buildDecodedFrame(tpl, raw, addrID, cmdCode, seqID, raw[10:declaredLen-4], raw[declaredLen-4:declaredLen-2], cmdDef, order), "", nil
}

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
) *DecodedFrame {
	n := len(dataPayload) / 4
	fields := make([]DecodedField, 0, n)
	values := make(map[string]float64, n)

	var hasLon, hasLat bool
	var rawLon, rawLat float64
	gpsFormat := GPSFormatFloatDeg
	coordSys := CoordWGS84

	// Fallback slot metadata: if exact Cmd not found in template, borrow primary uplink telemetry slots for convenience.
	var fallbackSlots []SlotDef
	if cmdDef == nil && len(tpl.Commands) > 0 {
		for i := range tpl.Commands {
			if !tpl.Commands[i].IsReceipt && len(tpl.Commands[i].Slots) > 0 {
				fallbackSlots = tpl.Commands[i].Slots
				break
			}
		}
	}

	for i := 0; i < n; i++ {
		var slotPtr *SlotDef
		if cmdDef != nil && i < len(cmdDef.Slots) {
			slotPtr = &cmdDef.Slots[i]
		} else if len(fallbackSlots) > 0 && i < len(fallbackSlots) {
			slotPtr = &fallbackSlots[i]
		}
		df := decodeSlotBytes(dataPayload[i*4:(i+1)*4], i, slotPtr, order)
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
		if role == "" {
			if df.Key == "lon" || df.Key == "longitude" {
				role = "lon"
			} else if df.Key == "lat" || df.Key == "latitude" {
				role = "lat"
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

	cmdName := "自定义功能码"
	dir := "uplink"
	isReceipt := IsLikelyReceiptCmd(tpl, cmdCode)
	if cmdDef != nil {
		if cmdDef.Name != "" {
			cmdName = cmdDef.Name
		}
		if cmdDef.Direction != "" {
			dir = cmdDef.Direction
		}
	} else if isReceipt {
		cmdName = "控制执行回执"
		dir = "receipt"
	}

	rawCopy := make([]byte, len(raw))
	copy(rawCopy, raw)

	return &DecodedFrame{
		TemplateID:   tpl.ID,
		VersionType:  tpl.VersionType,
		RawBytes:     rawCopy,
		RawHex:       FormatHexSpaced(rawCopy),
		FrameLen:     len(rawCopy),
		SlotCount:    n,
		HeaderHex:    FormatHexCompact(rawCopy[0:2]),
		TailHex:      FormatHexCompact(rawCopy[len(rawCopy)-2:]),
		DeviceAddr:   FormatDeviceAddr(addrID),
		DeviceAddrID: addrID,
		CmdCode:      cmdCode,
		CmdHex:       FormatCmdHex(cmdCode),
		CmdName:      cmdName,
		Direction:    dir,
		IsReceipt:    isReceipt,
		SeqID:        seqID,
		ChecksumAlgo: tpl.ChecksumAlgo,
		ChecksumHex:  FormatHexCompact(chkWire),
		Fields:       fields,
		Values:       values,
		GPS:          gps,
		ReceivedAt:   time.Now().UTC(),
	}
}

// PreviewHex inspects a hex frame string against tpl and produces a full visual diagnostic breakdown
// even when CRC, Tail, or FrameLen is corrupted.
func PreviewHex(tpl ProtocolTemplate, rawHex string) PreviewResult {
	tpl = NormalizeTemplate(tpl)
	res := PreviewResult{
		OK:            true,
		VersionType:   tpl.VersionType,
		TemplateID:    tpl.ID,
		ChecksumAlgo:  tpl.ChecksumAlgo,
		DecodedValues: map[string]float64{},
		Segments:      []FrameSegment{},
		Fields:        []DecodedField{},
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
		cmdDef, _ := findCommand(tpl, cmdCode)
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
			res.Message = fmt.Sprintf("10+4N 帧长 %d 不符合 10+4N 4字节对齐约束", len(raw))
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

		df := buildDecodedFrame(tpl, raw, addrID, cmdCode, 0, raw[6:6+4*n], actWire, cmdDef, order)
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
			res.Message = "帧尾不匹配，需触发1字节滑动重同步"
		case !res.ChecksumValid:
			res.Valid = false
			res.AnomalyReason = AnomalyCRCMismatch
			res.Message = fmt.Sprintf("%s 校验不匹配 (实际 %s != 期望 %s)", tpl.ChecksumAlgo, res.ActualChecksumHex, res.ExpectedChecksumHex)
		default:
			res.Valid = true
			res.Message = "10+4N 报文校验通过"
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
	declaredLen := int(binary.LittleEndian.Uint16(raw[2:4]))
	res.FrameLen = declaredLen

	res.Segments = append(res.Segments,
		FrameSegment{Name: "Header", Offset: 0, Length: 2, Hex: res.HeaderHex, Meaning: fmt.Sprintf("帧头 (期望 %s)", tpl.HeaderHex)},
		FrameSegment{Name: "FrameLen", Offset: 2, Length: 2, Hex: FormatHexCompact(raw[2:4]), Meaning: fmt.Sprintf("声明帧长 %d 字节 (uint16_le)", declaredLen)},
	)

	if declaredLen < MinFrame14Len || declaredLen > MaxFrame14Len || (declaredLen-MinFrame14Len)%4 != 0 {
		res.Valid = false
		res.AnomalyReason = AnomalyBadLength
		res.Message = fmt.Sprintf("非法 FrameLen=%d: 必须满足 14<=FrameLen<=512 且 (FrameLen-14)%%4==0，触发1字节滑动恢复", declaredLen)
		return res
	}
	if len(raw) < MinFrame14Len || len(raw) != declaredLen {
		res.Valid = false
		res.AnomalyReason = AnomalyBadLength
		res.Message = fmt.Sprintf("实际字节数 %d 与声明 FrameLen %d 不一致 (半帧或粘包未对齐)", len(raw), declaredLen)
		return res
	}

	addrID := order.Uint16(raw[4:6])
	cmdCode := order.Uint16(raw[6:8])
	seqID := binary.LittleEndian.Uint16(raw[8:10])
	res.DeviceAddr = FormatDeviceAddr(addrID)
	res.CmdHex = FormatCmdHex(cmdCode)
	res.SeqID = seqID
	res.TailHex = FormatHexCompact(raw[declaredLen-2 : declaredLen])
	res.TailValid = bytes.Equal(raw[declaredLen-2:declaredLen], expectedTail)

	cmdDef, _ := findCommand(tpl, cmdCode)
	if cmdDef != nil {
		res.CmdName = cmdDef.Name
	}

	n := (declaredLen - 14) / 4
	res.SlotCount = n

	res.Segments = append(res.Segments,
		FrameSegment{Name: "DeviceAddr", Offset: 4, Length: 2, Hex: FormatHexCompact(raw[4:6]), Meaning: fmt.Sprintf("终端地址 %s", res.DeviceAddr)},
		FrameSegment{Name: "Cmd", Offset: 6, Length: 2, Hex: FormatHexCompact(raw[6:8]), Meaning: fmt.Sprintf("功能码 %s %s", res.CmdHex, res.CmdName)},
		FrameSegment{Name: "SeqID", Offset: 8, Length: 2, Hex: FormatHexCompact(raw[8:10]), Meaning: fmt.Sprintf("请求序号 #%d (uint16_le)", seqID)},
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

	df := buildDecodedFrame(tpl, raw, addrID, cmdCode, seqID, raw[10:10+4*n], actWire, cmdDef, order)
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
		res.Message = "帧尾不匹配，需触发1字节滑动重同步"
	case !res.ChecksumValid:
		res.Valid = false
		res.AnomalyReason = AnomalyCRCMismatch
		res.Message = fmt.Sprintf("%s 校验失败 (实际 %s != 期望 %s)，将丢弃并记录异常日志", tpl.ChecksumAlgo, res.ActualChecksumHex, res.ExpectedChecksumHex)
	default:
		res.Valid = true
		res.Message = "14+4N 报文解析与 CRC 校验通过"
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
