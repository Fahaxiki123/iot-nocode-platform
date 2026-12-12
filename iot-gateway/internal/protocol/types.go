package protocol

import "time"

const (
	Version10Plus4N = "10+4N"
	Version14Plus4N = "14+4N"

	EndianLittle = "little"
	EndianBig    = "big"

	ChecksumCRC16Modbus = "CRC16-MODBUS"
	ChecksumCRC16CCITT  = "CRC16-CCITT"
	ChecksumSUM16       = "SUM16"
	ChecksumXOR16       = "XOR16"

	SlotTypeInt32   = "int32"
	SlotTypeUint32  = "uint32"
	SlotTypeFloat32 = "float32"

	GPSFormatNone     = ""
	GPSFormatFloatDeg = "float_deg"
	GPSFormatDDMM     = "ddmm"

	CoordWGS84 = "WGS84"
	CoordGCJ02 = "GCJ02"
	CoordBD09  = "BD09"

	SpecStatusPendingBoardLock = "pending_board_lock"
	SpecStatusLabelPending     = "待与真机板端最终锁定"

	CapabilityPumpSwitch  = "pump_switch"
	CapabilitySetPressure = "set_pressure"

	AnomalyBindingMismatch        = "binding_mismatch"
	AnomalyBadLength              = "bad_length"
	AnomalyCRCMismatch            = "crc_mismatch"
	AnomalyTailMismatch           = "tail_mismatch"
	AnomalyUnknownCmd             = "unknown_cmd"
	AnomalyInvalidFloat           = "invalid_float_nan_inf"
	AnomalyIncompleteFrameTimeout = "incomplete_frame_timeout"
	AnomalyUDPOversize            = "udp_oversize"
	AnomalyUDPTruncated           = "udp_truncated"
	AnomalyStaleSeqReceipt        = "stale_seq_receipt"
	AnomalyCIDRRejected           = "cidr_rejected"
	AnomalyAuthRejected           = "auth_rejected"

	MinFrame14Len = 14
	MaxFrame14Len = 512
	MaxSlotCount  = 124

	DefaultFrameAssemblyTimeout = 500 * time.Millisecond
)

// SlotDef defines one 4-byte slot inside the N*4B payload of a 10+4N or 14+4N frame.
type SlotDef struct {
	AckFieldKey   string            `json:"ackFieldKey,omitempty"`
	SlotIndex     int               `json:"slotIndex"`
	FieldKey      string            `json:"fieldKey"`
	Label         string            `json:"label"`
	DataType      string            `json:"dataType"`                // int32 | uint32 | float32
	Scale         float64           `json:"scale"`                   // default 1.0 if 0
	Offset        float64           `json:"offset"`                  // value = raw * scale + offset
	Unit          string            `json:"unit"`                    // e.g. °C, MPa, m³/h, V
	Tolerance     float64           `json:"tolerance,omitempty"`     // e.g. 0.02 MPa or 0.1 °C readback tolerance
	ControlKind   string            `json:"controlKind,omitempty"`   // "" | "switch" | "number"
	ControlWidget string            `json:"controlWidget,omitempty"` // "" | "switch" | "number" (alias of ControlKind)
	Min           *float64          `json:"min,omitempty"`           // inclusive lower bound for numeric control slots
	Max           *float64          `json:"max,omitempty"`           // inclusive upper bound for numeric control slots
	EnumLabels    map[string]string `json:"enumLabels,omitempty"`    // e.g. {"0":"停机","1":"启动"}
	GpsRole       string            `json:"gpsRole,omitempty"`       // "" | "lon" | "lat"
	GpsFormat     string            `json:"gpsFormat,omitempty"`     // "" | "float_deg" | "ddmm"
	CoordSystem   string            `json:"coordSystem,omitempty"`   // WGS84 | GCJ02 | BD09
}

// CommandDef defines a command code (2B), capabilities, paired receipt command, and exact N*4B slot layout.
type CommandDef struct {
	EventOnly     bool      `json:"eventOnly,omitempty"`
	CmdHex        string    `json:"cmdHex"`                 // e.g. "0x0001", "0x0101", "0x8101"
	Name          string    `json:"name"`                   // human-readable description
	Direction     string    `json:"direction"`              // "uplink" | "downlink" | "receipt"
	ExpectedSlots int       `json:"expectedSlots"`          // exact N slots (0..124)
	IsReceipt     bool      `json:"isReceipt"`              // true for ACK/receipt frames (e.g. 0x8101)
	IsControl     bool      `json:"isControl"`              // true for downlink control frames
	PairedCmdHex  string    `json:"pairedCmdHex,omitempty"` // e.g. "0x8101" on 0x0101, "0x0101" on 0x8101
	Capabilities  []string  `json:"capabilities,omitempty"` // e.g. ["pump_switch", "set_pressure"]
	Slots         []SlotDef `json:"slots"`
}

// UnmarshalJSON accepts both Web Portal ("slots"/"expectedSlots") and DB seed ("fields"/"expectedN"/"slotCount") schemas.
func (c *CommandDef) UnmarshalJSON(data []byte) error {
	parsed, err := ParseCommandsJSON([]byte("[" + string(data) + "]"))
	if err != nil {
		return err
	}
	if len(parsed) > 0 {
		*c = parsed[0]
	}
	return nil
}

// HasCapability checks whether cmd declares capName (e.g. "pump_switch" or "set_pressure").
func (c CommandDef) HasCapability(capName string) bool {
	for _, item := range c.Capabilities {
		if item == capName {
			return true
		}
	}
	return false
}

// ProtocolTemplate represents a web-configurable binary framing template.
type ProtocolTemplate struct {
	Revision        int          `json:"revision"`
	ID              string       `json:"id"`
	Name            string       `json:"name"`
	VersionType     string       `json:"versionType"`     // "10+4N" | "14+4N"
	HeaderHex       string       `json:"headerHex"`       // default "AA55"
	TailHex         string       `json:"tailHex"`         // default "55AA"
	Endianness      string       `json:"endianness"`      // "little" | "big"
	ChecksumAlgo    string       `json:"checksumAlgo"`    // CRC16-MODBUS | CRC16-CCITT | SUM16 | XOR16
	SpecStatus      string       `json:"specStatus"`      // "pending_board_lock" | "board_locked"
	SpecStatusLabel string       `json:"specStatusLabel"` // "待与真机板端最终锁定"
	Commands        []CommandDef `json:"commands"`
	IsActive        bool         `json:"isActive"`
	UpdatedAt       time.Time    `json:"updatedAt"`
	normalized      bool
}

// DecodedField captures a single decoded 4-byte slot.
type DecodedField struct {
	SlotIndex int     `json:"slotIndex"`
	Key       string  `json:"key"`
	Label     string  `json:"label"`
	DataType  string  `json:"dataType"`
	RawHex    string  `json:"rawHex"`
	RawUint32 uint32  `json:"rawUint32"`
	RawValue  float64 `json:"rawValue"`
	Value     float64 `json:"value"`
	Unit      string  `json:"unit"`
}

// GPSPoint holds extracted and WGS-84 aligned terminal coordinates.
type GPSPoint struct {
	HasGPS            bool    `json:"hasGps"`
	RawLon            float64 `json:"rawLon"`
	RawLat            float64 `json:"rawLat"`
	SourceCoordSystem string  `json:"sourceCoordSystem"`
	WGS84Lon          float64 `json:"wgs84Lon"`
	WGS84Lat          float64 `json:"wgs84Lat"`
	Format            string  `json:"format"`
}

// DecodedFrame represents a successfully validated and parsed 10+4N or 14+4N frame.
type DecodedFrame struct {
	TemplateRevision int                `json:"templateRevision,omitempty"`
	TemplateID       string             `json:"templateId"`
	VersionType      string             `json:"versionType"`
	RawBytes         []byte             `json:"-"`
	RawHex           string             `json:"rawHex"`
	FrameLen         int                `json:"frameLen"`
	SlotCount        int                `json:"slotCount"`
	HeaderHex        string             `json:"headerHex"`
	TailHex          string             `json:"tailHex"`
	DeviceAddr       string             `json:"deviceAddr"`
	DeviceAddrID     uint16             `json:"deviceAddrId"`
	CmdCode          uint16             `json:"cmdCode"`
	CmdHex           string             `json:"cmdHex"`
	CmdName          string             `json:"cmdName"`
	Direction        string             `json:"direction"`
	IsReceipt        bool               `json:"isReceipt"`
	PairedCmdHex     string             `json:"pairedCmdHex,omitempty"`
	SeqID            uint16             `json:"seqId"`
	ChecksumAlgo     string             `json:"checksumAlgo"`
	ChecksumHex      string             `json:"checksumHex"`
	Fields           []DecodedField     `json:"fields"`
	Values           map[string]float64 `json:"decodedValues"`
	GPS              GPSPoint           `json:"gps"`
	ReceivedAt       time.Time          `json:"receivedAt"`
}

// FrameSegment describes a byte range inside a frame for the visual protocol studio previewer.
type FrameSegment struct {
	Name    string `json:"name"`
	Offset  int    `json:"offset"`
	Length  int    `json:"length"`
	Hex     string `json:"hex"`
	Meaning string `json:"meaning"`
}

// PreviewResult is returned by POST /api/v1/protocols/preview.
type PreviewResult struct {
	OK                  bool               `json:"ok"`
	Valid               bool               `json:"valid"`
	VersionType         string             `json:"versionType"`
	TemplateID          string             `json:"templateId"`
	SpecStatus          string             `json:"specStatus"`
	SpecStatusLabel     string             `json:"specStatusLabel"`
	RawHex              string             `json:"rawHex"`
	ByteLength          int                `json:"byteLength"`
	FrameLen            int                `json:"frameLen"`
	SlotCount           int                `json:"slotCount"`
	HeaderHex           string             `json:"headerHex"`
	TailHex             string             `json:"tailHex"`
	HeaderValid         bool               `json:"headerValid"`
	TailValid           bool               `json:"tailValid"`
	DeviceAddr          string             `json:"deviceAddr"`
	CmdHex              string             `json:"cmdHex"`
	CmdName             string             `json:"cmdName"`
	SeqID               uint16             `json:"seqId"`
	ChecksumAlgo        string             `json:"checksumAlgo"`
	ExpectedChecksumHex string             `json:"expectedChecksumHex"`
	ActualChecksumHex   string             `json:"actualChecksumHex"`
	ChecksumValid       bool               `json:"checksumValid"`
	Segments            []FrameSegment     `json:"segments"`
	Fields              []DecodedField     `json:"fields"`
	DecodedValues       map[string]float64 `json:"decodedValues"`
	GPS                 GPSPoint           `json:"gps"`
	AnomalyReason       string             `json:"anomalyReason,omitempty"`
	Message             string             `json:"message,omitempty"`
}

// FrameAnomalyLog records rejected/resynchronized malformed packets with deterministic RecordUID for WAL idempotency.
type FrameAnomalyLog struct {
	DeviceAddr string    `json:"deviceAddr,omitempty"`
	SiteID     int64     `json:"siteId,omitempty"`
	ID         int64     `json:"id"`
	RecordUID  string    `json:"recordUid"`
	OccurredAt time.Time `json:"occurredAt"`
	SourceAddr string    `json:"sourceAddr"`
	Transport  string    `json:"transport"` // tcp | udp
	Reason     string    `json:"reason"`    // bad_length | crc_mismatch | tail_mismatch | incomplete_frame_timeout | ...
	RawHex     string    `json:"rawHex"`
	Detail     string    `json:"detail,omitempty"`
}

// PresetSample provides built-in 1-click hex examples for Protocol Studio.
type PresetSample struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	TemplateID  string `json:"templateId"`
	VersionType string `json:"versionType"`
	RawHex      string `json:"rawHex"`
	Description string `json:"description"`
}

// DeviceBinding describes which protocol version and template ID a deviceAddr is registered to in terminals ledger.
type DeviceBinding struct {
	Bound           bool
	ProtocolVersion string
	TemplateID      string
}

// DeviceBindingLookup resolves a terminal's bound protocol version and template ID by canonical deviceAddr (e.g. "0101").
type DeviceBindingLookup func(deviceAddr string) DeviceBinding
