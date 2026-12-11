package protocol

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	DefaultTemplate14ID = "tpl-14n-default"
	DefaultTemplate10ID = "tpl-10n-legacy"

	CmdTelemetryReport uint16 = 0x0101
	CmdControlDownlink uint16 = 0x0201
	CmdControlReceipt  uint16 = 0x8201
	CmdLegacyReport    uint16 = 0x1001
	CmdLegacyControl   uint16 = 0x1002
)

// Registry manages active and editable protocol templates in memory.
type Registry struct {
	mu        sync.RWMutex
	templates map[string]ProtocolTemplate
	order     []string
}

// NewDefaultRegistry initializes the dual-protocol registry with V1.2 default 14+4N and 10+4N templates.
func NewDefaultRegistry() *Registry {
	r := &Registry{
		templates: make(map[string]ProtocolTemplate),
	}
	for _, t := range DefaultTemplates() {
		r.Upsert(t)
	}
	return r
}

// DefaultTemplates returns the built-in V1.2 14+4N and 10+4N protocol templates.
func DefaultTemplates() []ProtocolTemplate {
	now := time.Now().UTC()
	standardTelemetrySlots := []SlotDef{
		{SlotIndex: 0, FieldKey: "temperature", Label: "水体温度", DataType: SlotTypeFloat32, Scale: 1.0, Offset: 0, Unit: "°C"},
		{SlotIndex: 1, FieldKey: "pressure", Label: "管网压力", DataType: SlotTypeFloat32, Scale: 1.0, Offset: 0, Unit: "MPa"},
		{SlotIndex: 2, FieldKey: "flow_rate", Label: "瞬时流量", DataType: SlotTypeFloat32, Scale: 1.0, Offset: 0, Unit: "m³/h"},
		{SlotIndex: 3, FieldKey: "voltage", Label: "供电电压", DataType: SlotTypeFloat32, Scale: 1.0, Offset: 0, Unit: "V"},
		{SlotIndex: 4, FieldKey: "pump_running", Label: "水泵运行状态", DataType: SlotTypeUint32, Scale: 1.0, Offset: 0, Unit: ""},
		{SlotIndex: 5, FieldKey: "alarm_code", Label: "告警状态码", DataType: SlotTypeUint32, Scale: 1.0, Offset: 0, Unit: ""},
		{SlotIndex: 6, FieldKey: "lon", Label: "GPS经度", DataType: SlotTypeFloat32, Scale: 1.0, Offset: 0, Unit: "°", GpsRole: "lon", GpsFormat: GPSFormatFloatDeg, CoordSystem: CoordWGS84},
		{SlotIndex: 7, FieldKey: "lat", Label: "GPS纬度", DataType: SlotTypeFloat32, Scale: 1.0, Offset: 0, Unit: "°", GpsRole: "lat", GpsFormat: GPSFormatFloatDeg, CoordSystem: CoordWGS84},
	}

	controlSlots := []SlotDef{
		{SlotIndex: 0, FieldKey: "target_Code", Label: "控制寄存器码", DataType: SlotTypeUint32, Scale: 1.0, Unit: ""},
		{SlotIndex: 1, FieldKey: "target_value", Label: "设定目标值", DataType: SlotTypeFloat32, Scale: 1.0, Unit: ""},
	}
	controlSlots[0].FieldKey = "control_target"

	receiptSlots := []SlotDef{
		{SlotIndex: 0, FieldKey: "exec_code", Label: "执行结果码(0=成功)", DataType: SlotTypeUint32, Scale: 1.0, Unit: ""},
		{SlotIndex: 1, FieldKey: "applied_value", Label: "生效当前值", DataType: SlotTypeFloat32, Scale: 1.0, Unit: ""},
	}

	tpl14 := NormalizeTemplate(ProtocolTemplate{
		ID:           DefaultTemplate14ID,
		Name:         "新版 14+4N 标准双向带序号协议模板",
		VersionType:  Version14Plus4N,
		HeaderHex:    "AA55",
		TailHex:      "55AA",
		Endianness:   EndianLittle,
		ChecksumAlgo: ChecksumCRC16Modbus,
		IsActive:     true,
		UpdatedAt:    now,
		Commands: []CommandDef{
			{
				CmdHex:        FormatCmdHex(CmdTelemetryReport),
				Name:          "终端周期遥测上报(含经纬度)",
				Direction:     "uplink",
				ExpectedSlots: 8,
				Slots:         standardTelemetrySlots,
			},
			{
				CmdHex:        FormatCmdHex(CmdControlDownlink),
				Name:          "平台远程控制/参数设定下发",
				Direction:     "downlink",
				ExpectedSlots: 2,
				IsControl:     true,
				Slots:         controlSlots,
			},
			{
				CmdHex:        FormatCmdHex(CmdControlReceipt),
				Name:          "终端同号控制执行回执",
				Direction:     "receipt",
				ExpectedSlots: 2,
				IsReceipt:     true,
				Slots:         receiptSlots,
			},
		},
	})

	legacySlots := []SlotDef{
		{SlotIndex: 0, FieldKey: "temperature", Label: "水体温度", DataType: SlotTypeFloat32, Scale: 1.0, Unit: "°C"},
		{SlotIndex: 1, FieldKey: "pressure", Label: "管网压力", DataType: SlotTypeFloat32, Scale: 1.0, Unit: "MPa"},
		{SlotIndex: 2, FieldKey: "flow_rate", Label: "瞬时流量", DataType: SlotTypeFloat32, Scale: 1.0, Unit: "m³/h"},
		{SlotIndex: 3, FieldKey: "pump_running", Label: "水泵运行状态", DataType: SlotTypeUint32, Scale: 1.0, Unit: ""},
		{SlotIndex: 4, FieldKey: "lon", Label: "GPS经度", DataType: SlotTypeFloat32, Scale: 1.0, Unit: "°", GpsRole: "lon", GpsFormat: GPSFormatFloatDeg, CoordSystem: CoordWGS84},
		{SlotIndex: 5, FieldKey: "lat", Label: "GPS纬度", DataType: SlotTypeFloat32, Scale: 1.0, Unit: "°", GpsRole: "lat", GpsFormat: GPSFormatFloatDeg, CoordSystem: CoordWGS84},
	}

	tpl10 := NormalizeTemplate(ProtocolTemplate{
		ID:           DefaultTemplate10ID,
		Name:         "旧版 10+4N 存量兼容协议模板",
		VersionType:  Version10Plus4N,
		HeaderHex:    "AA55",
		TailHex:      "55AA",
		Endianness:   EndianLittle,
		ChecksumAlgo: ChecksumCRC16Modbus,
		IsActive:     true,
		UpdatedAt:    now,
		Commands: []CommandDef{
			{
				CmdHex:        FormatCmdHex(CmdLegacyReport),
				Name:          "老设备周期遥测/状态读回上报",
				Direction:     "uplink",
				ExpectedSlots: 6,
				Slots:         legacySlots,
			},
			{
				CmdHex:        FormatCmdHex(CmdLegacyControl),
				Name:          "老设备无序号控制下发",
				Direction:     "downlink",
				ExpectedSlots: 2,
				IsControl:     true,
				Slots:         controlSlots,
			},
		},
	})

	return []ProtocolTemplate{tpl14, tpl10}
}

// Upsert inserts or updates a protocol template cleanly.
func (r *Registry) Upsert(tpl ProtocolTemplate) ProtocolTemplate {
	r.mu.Lock()
	defer r.mu.Unlock()

	if strings.TrimSpace(tpl.ID) == "" {
		tpl.ID = fmt.Sprintf("tpl-%d", time.Now().UnixMilli())
	}
	norm := NormalizeTemplate(tpl)
	if _, exists := r.templates[norm.ID]; !exists {
		r.order = append(r.order, norm.ID)
	}
	r.templates[norm.ID] = norm
	return norm
}

// ReplaceAll replaces registry templates atomically (e.g. on DB sync), keeping built-in defaults if DB is empty.
func (r *Registry) ReplaceAll(list []ProtocolTemplate) {
	if len(list) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.templates = make(map[string]ProtocolTemplate, len(list))
	r.order = make([]string, 0, len(list))
	for _, t := range list {
		norm := NormalizeTemplate(t)
		r.templates[norm.ID] = norm
		r.order = append(r.order, norm.ID)
	}
}

// List returns all templates in deterministic insertion order.
func (r *Registry) List() []ProtocolTemplate {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ProtocolTemplate, 0, len(r.order))
	for _, id := range r.order {
		if t, ok := r.templates[id]; ok {
			out = append(out, t)
		}
	}
	return out
}

// ActiveTemplates returns only enabled templates, preferring 14+4N templates first.
func (r *Registry) ActiveTemplates() []ProtocolTemplate {
	all := r.List()
	out := make([]ProtocolTemplate, 0, len(all))
	for _, t := range all {
		if t.IsActive {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return all
	}
	return out
}

// Get fetches a template by ID, or returns the default template for a versionType ("14+4N" / "10+4N").
func (r *Registry) Get(idOrVersion string) (ProtocolTemplate, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if t, ok := r.templates[idOrVersion]; ok {
		return t, true
	}
	for _, id := range r.order {
		t := r.templates[id]
		if strings.EqualFold(t.VersionType, idOrVersion) {
			return t, true
		}
	}
	if len(r.order) > 0 {
		return r.templates[r.order[0]], true
	}
	return ProtocolTemplate{}, false
}

// PresetSamples generates the 5 canonical 1-click hex examples for Protocol Studio.
func (r *Registry) PresetSamples() []PresetSample {
	tpl14, ok14 := r.Get(DefaultTemplate14ID)
	if !ok14 {
		tpl14 = DefaultTemplates()[0]
	}
	tpl10, ok10 := r.Get(DefaultTemplate10ID)
	if !ok10 {
		tpl10 = DefaultTemplates()[1]
	}

	report14, _ := EncodeFrame(tpl14, 0x0001, CmdTelemetryReport, 101, []float64{23.6, 0.42, 128.5, 24.1, 1, 0, 120.1551, 30.2741})
	ctrl14, _ := EncodeFrame(tpl14, 0x0001, CmdControlDownlink, 102, []float64{1, 1})
	rcpt14, _ := EncodeFrame(tpl14, 0x0001, CmdControlReceipt, 102, []float64{0, 1})
	report10, _ := EncodeFrame(tpl10, 0x00A1, CmdLegacyReport, 0, []float64{21.8, 0.36, 95.2, 1, 118.3725, 29.7142})

	badCRC := make([]byte, len(report14))
	copy(badCRC, report14)
	if len(badCRC) >= 4 {
		badCRC[len(badCRC)-4] ^= 0xFF
		badCRC[len(badCRC)-3] ^= 0x5A
	}

	return []PresetSample{
		{
			Key:         "14n_telemetry_gps",
			Label:       "14+4N 含经纬度上报样例",
			TemplateID:  tpl14.ID,
			VersionType: Version14Plus4N,
			RawHex:      FormatHexSpaced(report14),
			Description: "新版 14+4N 终端 0001 上报温度/压力/流量/电压/泵状态/告警码及 WGS-84 经纬度 (SeqID=101)",
		},
		{
			Key:         "14n_control_downlink",
			Label:       "14+4N 控制下发样例",
			TemplateID:  tpl14.ID,
			VersionType: Version14Plus4N,
			RawHex:      FormatHexSpaced(ctrl14),
			Description: "新版 14+4N 平台下发启泵指令 (SeqID=102, Cmd=0x0201)",
		},
		{
			Key:         "14n_control_receipt",
			Label:       "14+4N 同号执行回执样例",
			TemplateID:  tpl14.ID,
			VersionType: Version14Plus4N,
			RawHex:      FormatHexSpaced(rcpt14),
			Description: "新版 14+4N 终端同号回执确认已生效 (SeqID=102, Cmd=0x8201, exec_code=0)",
		},
		{
			Key:         "10n_legacy_report",
			Label:       "10+4N 老设备上报样例",
			TemplateID:  tpl10.ID,
			VersionType: Version10Plus4N,
			RawHex:      FormatHexSpaced(report10),
			Description: "旧版 10+4N 存量终端 00A1 遥测与经纬度上报 (Cmd=0x1001, N=6)",
		},
		{
			Key:         "14n_bad_crc",
			Label:       "坏CRC异常帧样例",
			TemplateID:  tpl14.ID,
			VersionType: Version14Plus4N,
			RawHex:      FormatHexSpaced(badCRC),
			Description: "模拟链路翻转导致 CRC16-MODBUS 校验失败，网关自动丢弃并触发 1 字节滑动恢复",
		},
	}
}
