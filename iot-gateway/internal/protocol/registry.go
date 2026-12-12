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

	// Golden V2.0 Command Codes (identical across Go, PG16 seed, Node simulator, Web Portal, and README)
	CmdTelemetryReport14 uint16 = 0x0001
	CmdControlDownlink14 uint16 = 0x0101
	CmdControlReceipt14  uint16 = 0x8101

	CmdLegacyReport4    uint16 = 0x0002
	CmdLegacyStatusOnly uint16 = 0x0003
	CmdLegacyControl1   uint16 = 0x0102
)

// Registry manages active and editable protocol templates in memory.
type Registry struct {
	mu        sync.RWMutex
	templates map[string]ProtocolTemplate
	enabled   []ProtocolTemplate
	order     []string
}

// NewDefaultRegistry initializes the dual-protocol registry with V2.0 Golden 14+4N and 10+4N templates.
func NewDefaultRegistry() *Registry {
	r := &Registry{
		templates: make(map[string]ProtocolTemplate),
	}
	for _, t := range DefaultTemplates() {
		r.Upsert(t)
	}
	return r
}

// DefaultTemplates returns the V2.0 Golden 14+4N and 10+4N protocol templates.
func DefaultTemplates() []ProtocolTemplate {
	now := time.Now().UTC()

	// tpl-14n-default:
	//   0x0001 (uplink, 8 slots = 32B, FrameLen=46B)
	//   0x0101 (downlink, 2 slots = 8B, FrameLen=22B, capabilities=["pump_switch","set_pressure"], paired=0x8101)
	//   0x8101 (receipt, 2 slots = 8B, FrameLen=22B, paired=0x0101: exec_code 1=success, applied_pressure)
	slots14Up := []SlotDef{
		{SlotIndex: 0, FieldKey: "temperature", Label: "水体温度", DataType: SlotTypeFloat32, Scale: 1.0, Offset: 0, Unit: "°C"},
		{SlotIndex: 1, FieldKey: "pressure", Label: "管网压力", DataType: SlotTypeFloat32, Scale: 1.0, Offset: 0, Unit: "MPa"},
		{SlotIndex: 2, FieldKey: "flow_rate", Label: "瞬时流量", DataType: SlotTypeFloat32, Scale: 1.0, Offset: 0, Unit: "m³/h"},
		{SlotIndex: 3, FieldKey: "voltage", Label: "供电电压", DataType: SlotTypeFloat32, Scale: 1.0, Offset: 0, Unit: "V"},
		{SlotIndex: 4, FieldKey: "pump_running", Label: "水泵运行状态", DataType: SlotTypeUint32, Scale: 1.0, Offset: 0, Unit: ""},
		{SlotIndex: 5, FieldKey: "alarm_code", Label: "告警状态码", DataType: SlotTypeUint32, Scale: 1.0, Offset: 0, Unit: ""},
		{SlotIndex: 6, FieldKey: "lon", Label: "GPS经度", DataType: SlotTypeFloat32, Scale: 1.0, Offset: 0, Unit: "°E", GpsRole: "lon", GpsFormat: GPSFormatFloatDeg, CoordSystem: CoordWGS84},
		{SlotIndex: 7, FieldKey: "lat", Label: "GPS纬度", DataType: SlotTypeFloat32, Scale: 1.0, Offset: 0, Unit: "°N", GpsRole: "lat", GpsFormat: GPSFormatFloatDeg, CoordSystem: CoordWGS84},
	}

	minZero, maxOne := 0.0, 1.0
	minPress, maxPress := 0.05, 2.50
	switchLabels := map[string]string{"0": "停机", "1": "启动"}

	slots14Down := []SlotDef{
		{SlotIndex: 0, FieldKey: "pump_switch", Label: "水泵启停开关", DataType: SlotTypeUint32, Scale: 1.0, Unit: "", ControlKind: "switch", ControlWidget: "switch", Min: &minZero, Max: &maxOne, EnumLabels: switchLabels},
		{SlotIndex: 1, FieldKey: "target_pressure", Label: "目标压力设定", DataType: SlotTypeFloat32, Scale: 1.0, Unit: "MPa", Tolerance: 0.02, ControlKind: "number", ControlWidget: "number", Min: &minPress, Max: &maxPress},
	}

	slots14Ack := []SlotDef{
		{SlotIndex: 0, FieldKey: "exec_code", Label: "执行结果码(1=成功,0=拒绝,>=2=硬件错误)", DataType: SlotTypeUint32, Scale: 1.0, Unit: ""},
		{SlotIndex: 1, FieldKey: "applied_pressure", Label: "实际生效压力回读", DataType: SlotTypeFloat32, Scale: 1.0, Unit: "MPa", Tolerance: 0.02},
	}

	tpl14 := NormalizeTemplate(ProtocolTemplate{
		ID:              DefaultTemplate14ID,
		Name:            "新版 14+4N 标准双向带序号协议模板",
		VersionType:     Version14Plus4N,
		HeaderHex:       "AA55",
		TailHex:         "55AA",
		Endianness:      EndianLittle,
		ChecksumAlgo:    ChecksumCRC16Modbus,
		SpecStatus:      SpecStatusPendingBoardLock,
		SpecStatusLabel: SpecStatusLabelPending,
		IsActive:        true,
		UpdatedAt:       now,
		Commands: []CommandDef{
			{
				CmdHex:        FormatCmdHex(CmdTelemetryReport14),
				Name:          "综合遥测含经纬度周期上报",
				Direction:     "uplink",
				ExpectedSlots: 8,
				Slots:         slots14Up,
			},
			{
				CmdHex:        FormatCmdHex(CmdControlDownlink14),
				Name:          "远程启停与目标压力控制下发",
				Direction:     "downlink",
				ExpectedSlots: 2,
				IsControl:     true,
				PairedCmdHex:  FormatCmdHex(CmdControlReceipt14),
				Capabilities:  []string{CapabilityPumpSwitch, CapabilitySetPressure},
				Slots:         slots14Down,
			},
			{
				CmdHex:        FormatCmdHex(CmdControlReceipt14),
				Name:          "终端同号控制执行回执",
				Direction:     "receipt",
				ExpectedSlots: 2,
				IsReceipt:     true,
				PairedCmdHex:  FormatCmdHex(CmdControlDownlink14),
				Slots:         slots14Ack,
			},
		},
	})

	// tpl-10n-legacy:
	//   0x0002 (uplink, 4 slots = 16B, Total=26B, no alarm_code, no GPS)
	//   0x0003 (uplink, 1 slot = 4B, Total=14B, status-only pump_running)
	//   0x0102 (downlink, 1 slot = 4B, Total=14B, capabilities=["pump_switch"] ONLY)
	slots10Up4 := []SlotDef{
		{SlotIndex: 0, FieldKey: "temperature", Label: "水体温度", DataType: SlotTypeFloat32, Scale: 1.0, Unit: "°C"},
		{SlotIndex: 1, FieldKey: "pressure", Label: "管网压力", DataType: SlotTypeFloat32, Scale: 1.0, Unit: "MPa"},
		{SlotIndex: 2, FieldKey: "voltage", Label: "供电电压", DataType: SlotTypeFloat32, Scale: 1.0, Unit: "V"},
		{SlotIndex: 3, FieldKey: "pump_running", Label: "水泵运行状态", DataType: SlotTypeUint32, Scale: 1.0, Unit: ""},
	}
	slots10Status1 := []SlotDef{
		{SlotIndex: 0, FieldKey: "pump_running", Label: "水泵运行状态", DataType: SlotTypeUint32, Scale: 1.0, Unit: ""},
	}
	slots10Down1 := []SlotDef{
		{SlotIndex: 0, FieldKey: "pump_switch", Label: "水泵启停开关", DataType: SlotTypeUint32, Scale: 1.0, Unit: "", ControlKind: "switch", ControlWidget: "switch", Min: &minZero, Max: &maxOne, EnumLabels: switchLabels},
	}

	tpl10 := NormalizeTemplate(ProtocolTemplate{
		ID:              DefaultTemplate10ID,
		Name:            "旧版 10+4N 存量兼容协议模板",
		VersionType:     Version10Plus4N,
		HeaderHex:       "AA55",
		TailHex:         "55AA",
		Endianness:      EndianLittle,
		ChecksumAlgo:    ChecksumCRC16Modbus,
		SpecStatus:      SpecStatusPendingBoardLock,
		SpecStatusLabel: SpecStatusLabelPending,
		IsActive:        true,
		UpdatedAt:       now,
		Commands: []CommandDef{
			{
				CmdHex:        FormatCmdHex(CmdLegacyReport4),
				Name:          "存量设备基础四遥上报(无告警码/无GPS)",
				Direction:     "uplink",
				ExpectedSlots: 4,
				Slots:         slots10Up4,
			},
			{
				CmdHex:        FormatCmdHex(CmdLegacyStatusOnly),
				Name:          "存量设备单槽位状态上报",
				Direction:     "uplink",
				ExpectedSlots: 1,
				Slots:         slots10Status1,
			},
			{
				CmdHex:        FormatCmdHex(CmdLegacyControl1),
				Name:          "存量设备无序号启停控制(仅支持启停)",
				Direction:     "downlink",
				ExpectedSlots: 1,
				IsControl:     true,
				Capabilities:  []string{CapabilityPumpSwitch},
				Slots:         slots10Down1,
			},
		},
	})

	return []ProtocolTemplate{tpl14, tpl10}
}

// Upsert inserts or updates a protocol template cleanly using an immutable deep copy.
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
	r.rebuildEnabled()
	return CloneTemplate(norm)
}

// ReplaceAll replaces registry templates atomically on DB sync using deep-copied immutable templates.
func (r *Registry) ReplaceAll(list []ProtocolTemplate) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.templates = make(map[string]ProtocolTemplate, len(list))
	r.order = make([]string, 0, len(list))
	for _, t := range list {
		norm := NormalizeTemplate(t)
		r.templates[norm.ID] = norm
		r.order = append(r.order, norm.ID)
	}
	r.rebuildEnabled()
}

// List returns deep-copied immutable templates in deterministic insertion order.
func (r *Registry) List() []ProtocolTemplate {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ProtocolTemplate, 0, len(r.order))
	for _, id := range r.order {
		if t, ok := r.templates[id]; ok {
			out = append(out, CloneTemplate(t))
		}
	}
	return out
}

// Registry writes publish a new immutable slice. The decoder can share an
// old view without cloning every slot and label map for every TCP fragment.
func (r *Registry) rebuildEnabled() {
	enabled := make([]ProtocolTemplate, 0, len(r.order))
	for _, id := range r.order {
		if t, ok := r.templates[id]; ok && t.IsActive {
			enabled = append(enabled, t)
		}
	}
	r.enabled = enabled
}

func (r *Registry) activeView() []ProtocolTemplate {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.enabled
}

// ActiveTemplates returns independent, externally editable template copies.
func (r *Registry) ActiveTemplates() []ProtocolTemplate {
	view := r.activeView()
	out := make([]ProtocolTemplate, len(view))
	for i, t := range view {
		out[i] = CloneTemplate(t)
	}
	return out
}

// GetStrict fetches a deep-copied template strictly by exact template ID without silent fallback.
func (r *Registry) GetStrict(templateID string) (ProtocolTemplate, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.templates[strings.TrimSpace(templateID)]
	if !ok {
		return ProtocolTemplate{}, false
	}
	return CloneTemplate(t), true
}

// Get fetches a deep-copied template by ID, or returns the active template for a versionType ("14+4N" / "10+4N").
func (r *Registry) Get(idOrVersion string) (ProtocolTemplate, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	key := strings.TrimSpace(idOrVersion)
	if t, ok := r.templates[key]; ok {
		return CloneTemplate(t), true
	}
	for _, id := range r.order {
		t := r.templates[id]
		if t.IsActive && strings.EqualFold(t.VersionType, key) {
			return CloneTemplate(t), true
		}
	}
	return ProtocolTemplate{}, false
}

// PresetSamples generates the 5 canonical 1-click hex examples aligned 1:1 with V2.0 Golden Spec.
func (r *Registry) PresetSamples() []PresetSample {
	// Presets always describe the canonical wire examples, never a replacement template.
	defaults := DefaultTemplates()
	tpl14, tpl10 := defaults[0], defaults[1]
	report14, _ := EncodeFrame(tpl14, 0x0101, CmdTelemetryReport14, 0, []float64{24.6, 0.42, 128.5, 380.2, 1, 0, 120.1551, 30.2741})
	ctrl14, _ := EncodeFrame(tpl14, 0x0101, CmdControlDownlink14, 42, []float64{1, 0.48})
	rcpt14, _ := EncodeFrame(tpl14, 0x0101, CmdControlReceipt14, 42, []float64{1, 0.48})
	report10, _ := EncodeFrame(tpl10, 0x0203, CmdLegacyReport4, 0, []float64{27.8, 0.36, 24.2, 1})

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
			Description: "新版 14+4N 终端 0101 上报 8 槽位遥测与 WGS-84 经纬度 (Cmd=0x0001, FrameLen=46B)",
		},
		{
			Key:         "14n_control_downlink",
			Label:       "14+4N 控制下发样例",
			TemplateID:  tpl14.ID,
			VersionType: Version14Plus4N,
			RawHex:      FormatHexSpaced(ctrl14),
			Description: "新版 14+4N 平台下发启泵与目标稳压 0.48 MPa 指令 (Cmd=0x0101, SeqID=42, FrameLen=22B)",
		},
		{
			Key:         "14n_control_receipt",
			Label:       "14+4N 同号执行回执样例",
			TemplateID:  tpl14.ID,
			VersionType: Version14Plus4N,
			RawHex:      FormatHexSpaced(rcpt14),
			Description: "新版 14+4N 终端同号回执确认已生效 (Cmd=0x8101, SeqID=42, exec_code=1, applied_pressure=0.48 MPa)",
		},
		{
			Key:         "10n_legacy_report",
			Label:       "10+4N 老设备上报样例",
			TemplateID:  tpl10.ID,
			VersionType: Version10Plus4N,
			RawHex:      FormatHexSpaced(report10),
			Description: "旧版 10+4N 存量终端 0203 四遥上报 (Cmd=0x0002, N=4, 总长 26B)",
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
