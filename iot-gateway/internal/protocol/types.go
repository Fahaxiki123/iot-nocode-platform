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

	AnomalyBadLength       = "bad_length"
	AnomalyCRCMismatch     = "crc_mismatch"
	AnomalyTailMismatch    = "tail_mismatch"
	AnomalyUnknownCmd10N   = "unknown_cmd_10n"
	AnomalyStaleSeqReceipt = "stale_seq_receipt"
	AnomalyCIDRRejected    = "cidr_rejected"
	AnomalyAuthRejected    = "auth_rejected"

	MinFrame14Len = 14
	MaxFrame14Len = 512
	MaxSlotCount  = 124
)

// SlotDef defines one 4-byte slot inside the N*4B payload of a 10+4N or 14+4N frame.
type SlotDef struct {
	SlotIndex   int     `json:"slotIndex"`
	FieldKey    string  `json:"fieldKey"`
	Label       string  `json:"label"`
	DataType    string  `json:"dataType"`              // int32 | uint32 | float32
	Scale       float64 `json:"scale"`                 // default 1.0 if 0
	Offset      float64 `json:"offset"`                // value = raw * scale + offset
	Unit        string  `json:"unit"`                  // e.g. °C, MPa, m3/h, V
	GpsRole     string  `json:"gpsRole,omitempty"`     // "" | "lon" | "lat"
	GpsFormat   string  `json:"gpsFormat,omitempty"`   // "" | "float_deg" | "ddmm"
	CoordSystem string  `json:"coordSystem,omitempty"` // WGS84 | GCJ02 | BD09
}

// CommandDef defines a command code (2B) and its expected N*4B slot layout.
type CommandDef struct {
	CmdHex        string    `json:"cmdHex"`        // e.g. "0x0101"
	Name          string    `json:"name"`          // human-readable description
	Direction     string    `json:"direction"`     // "uplink" | "downlink" | "receipt"
	ExpectedSlots int       `json:"expectedSlots"` // required for 10+4N framing; 0..124
	IsReceipt     bool      `json:"isReceipt"`
	IsControl     bool      `json:"isControl"`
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

// ProtocolTemplate represents a web-configurable binary framing template.
type ProtocolTemplate struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	VersionType  string       `json:"versionType"`  // "10+4N" | "14+4N"
	HeaderHex    string       `json:"headerHex"`    // default "AA55"
	TailHex      string       `json:"tailHex"`      // default "55AA"
	Endianness   string       `json:"endianness"`   // "little" | "big"
	ChecksumAlgo string       `json:"checksumAlgo"` // CRC16-MODBUS | CRC16-CCITT | SUM16 | XOR16
	Commands     []CommandDef `json:"commands"`
	IsActive     bool         `json:"isActive"`
	UpdatedAt    time.Time    `json:"updatedAt"`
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
	TemplateID   string             `json:"templateId"`
	VersionType  string             `json:"versionType"`
	RawBytes     []byte             `json:"-"`
	RawHex       string             `json:"rawHex"`
	FrameLen     int                `json:"frameLen"`
	SlotCount    int                `json:"slotCount"`
	HeaderHex    string             `json:"headerHex"`
	TailHex      string             `json:"tailHex"`
	DeviceAddr   string             `json:"deviceAddr"`
	DeviceAddrID uint16             `json:"deviceAddrId"`
	CmdCode      uint16             `json:"cmdCode"`
	CmdHex       string             `json:"cmdHex"`
	CmdName      string             `json:"cmdName"`
	Direction    string             `json:"direction"`
	IsReceipt    bool               `json:"isReceipt"`
	SeqID        uint16             `json:"seqId"`
	ChecksumAlgo string             `json:"checksumAlgo"`
	ChecksumHex  string             `json:"checksumHex"`
	Fields       []DecodedField     `json:"fields"`
	Values       map[string]float64 `json:"decodedValues"`
	GPS          GPSPoint           `json:"gps"`
	ReceivedAt   time.Time          `json:"receivedAt"`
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

// FrameAnomalyLog records rejected/resynchronized malformed packets.
type FrameAnomalyLog struct {
	ID         int64     `json:"id"`
	OccurredAt time.Time `json:"occurredAt"`
	SourceAddr string    `json:"sourceAddr"`
	Transport  string    `json:"transport"` // tcp | udp | api
	Reason     string    `json:"reason"`    // bad_length | crc_mismatch | tail_mismatch | ...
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
