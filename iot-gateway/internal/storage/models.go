package storage

import (
	"encoding/json"
	"time"

	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
)

const (
	PolicyPeriodic = "periodic"
	PolicyOnChange = "on_change"
	PolicyOnAlarm  = "on_alarm"
	PolicyHighFreq = "high_freq"
)

// StoragePolicy defines per-table decoupled persistence rules.
type StoragePolicy struct {
	Mode                  string             `json:"mode"`                  // periodic | on_change | on_alarm | high_freq
	IntervalSec           int                `json:"intervalSec"`           // default 15s
	DeltaThresholds       map[string]float64 `json:"deltaThresholds"`       // per-field delta trigger
	DefaultDeltaThreshold float64            `json:"defaultDeltaThreshold"` // fallback delta trigger
	AlarmImmediate        bool               `json:"alarmImmediate"`        // immediate write on alarm_code != 0
	HighFreqIntervalMs    int                `json:"highFreqIntervalMs"`    // throttle for high_freq
	RetentionDays         int                `json:"retentionDays"`         // default 180
	WALEnabled            bool               `json:"walEnabled"`            // local disk WAL on DB outage
}

// UnmarshalJSON accepts both camelCase (Web Portal API) and snake_case (01_schema.sql / 04_seed_demo.sql).
func (p *StoragePolicy) UnmarshalJSON(data []byte) error {
	type rawPolicy struct {
		Mode                  string             `json:"mode"`
		IntervalSec           *int               `json:"intervalSec"`
		IntervalSecSnake      *int               `json:"interval_sec"`
		PeriodicIntervalSec   *int               `json:"periodicIntervalSec"`
		DeltaThresholds       map[string]float64 `json:"deltaThresholds"`
		DeltaThresholdsSnake  map[string]float64 `json:"delta_thresholds"`
		DefaultDeltaThreshold *float64           `json:"defaultDeltaThreshold"`
		DeltaThreshold        *float64           `json:"deltaThreshold"`
		DeltaThresholdSnake   *float64           `json:"delta_threshold"`
		AlarmImmediate        *bool              `json:"alarmImmediate"`
		OnAlarmImmediate      *bool              `json:"onAlarmImmediate"`
		OnAlarm               *bool              `json:"onAlarm"`
		OnAlarmSnake          *bool              `json:"on_alarm"`
		HighFreqIntervalMs    *int               `json:"highFreqIntervalMs"`
		HighFreqIntervalSnake *int               `json:"high_freq_interval_ms"`
		RetentionDays         *int               `json:"retentionDays"`
		RetentionDaysSnake    *int               `json:"retention_days"`
		WALEnabled            *bool              `json:"walEnabled"`
		OfflineWALBackfill    *bool              `json:"offlineWalBackfill"`
		WALBackfill           *bool              `json:"walBackfill"`
		WALBackfillSnake      *bool              `json:"wal_backfill"`
	}
	var r rawPolicy
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	p.Mode = r.Mode
	if r.IntervalSec != nil {
		p.IntervalSec = *r.IntervalSec
	} else if r.PeriodicIntervalSec != nil {
		p.IntervalSec = *r.PeriodicIntervalSec
	} else if r.IntervalSecSnake != nil {
		p.IntervalSec = *r.IntervalSecSnake
	}
	if len(r.DeltaThresholds) > 0 {
		p.DeltaThresholds = r.DeltaThresholds
	} else if len(r.DeltaThresholdsSnake) > 0 {
		p.DeltaThresholds = r.DeltaThresholdsSnake
	}
	switch {
	case r.DefaultDeltaThreshold != nil:
		p.DefaultDeltaThreshold = *r.DefaultDeltaThreshold
	case r.DeltaThreshold != nil:
		p.DefaultDeltaThreshold = *r.DeltaThreshold
	case r.DeltaThresholdSnake != nil:
		p.DefaultDeltaThreshold = *r.DeltaThresholdSnake
	}
	switch {
	case r.AlarmImmediate != nil:
		p.AlarmImmediate = *r.AlarmImmediate
	case r.OnAlarmImmediate != nil:
		p.AlarmImmediate = *r.OnAlarmImmediate
	case r.OnAlarm != nil:
		p.AlarmImmediate = *r.OnAlarm
	case r.OnAlarmSnake != nil:
		p.AlarmImmediate = *r.OnAlarmSnake
	default:
		p.AlarmImmediate = true
	}
	if r.HighFreqIntervalMs != nil {
		p.HighFreqIntervalMs = *r.HighFreqIntervalMs
	} else if r.HighFreqIntervalSnake != nil {
		p.HighFreqIntervalMs = *r.HighFreqIntervalSnake
	}
	if r.RetentionDays != nil {
		p.RetentionDays = *r.RetentionDays
	} else if r.RetentionDaysSnake != nil {
		p.RetentionDays = *r.RetentionDaysSnake
	}
	switch {
	case r.WALEnabled != nil:
		p.WALEnabled = *r.WALEnabled
	case r.OfflineWALBackfill != nil:
		p.WALEnabled = *r.OfflineWALBackfill
	case r.WALBackfill != nil:
		p.WALEnabled = *r.WALBackfill
	case r.WALBackfillSnake != nil:
		p.WALEnabled = *r.WALBackfillSnake
	default:
		p.WALEnabled = true
	}
	return nil
}

// NoCodeColumn describes a user-configurable column in a system or dynamic business table.
type NoCodeColumn struct {
	ID          int64     `json:"id"`
	TableName   string    `json:"tableName"`
	ColKey      string    `json:"colKey"`
	DisplayName string    `json:"displayName"`
	DataType    string    `json:"dataType"` // number | integer | text | boolean | datetime | coordinate
	Unit        string    `json:"unit"`
	SortOrder   int       `json:"sortOrder"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// NoCodeTable describes a telemetry or no-code business table managed without writing SQL.
type NoCodeTable struct {
	TableName     string         `json:"tableName"`
	DisplayName   string         `json:"displayName"`
	IsSystem      bool           `json:"isSystem"`
	StoragePolicy StoragePolicy  `json:"storagePolicy"`
	Columns       []NoCodeColumn `json:"columns"`
	CreatedAt     time.Time      `json:"createdAt"`
	UpdatedAt     time.Time      `json:"updatedAt"`
}

// FieldMapping binds a decoded protocol slot key to a database table column.
type FieldMapping struct {
	ID              int64     `json:"id"`
	TemplateID      string    `json:"templateId"`
	CmdHex          string    `json:"cmdHex"`
	FieldKey        string    `json:"fieldKey"`
	TargetTable     string    `json:"targetTable"`
	TargetColumn    string    `json:"targetColumn"`
	SyncToLedgerGPS bool      `json:"syncToLedgerGps"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

// Project represents a row in the relational projects ledger.
type Project struct {
	ID        int64     `json:"id"`
	Code      string    `json:"code"`
	Name      string    `json:"name"`
	Region    string    `json:"region"`
	OwnerOrg  string    `json:"ownerOrg"`
	Remark    string    `json:"remark"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Site represents a row in the relational sites ledger (scoped by SiteGroup for RBAC isolation).
type Site struct {
	ID            int64     `json:"id"`
	ProjectID     int64     `json:"projectId"`
	ProjectName   string    `json:"projectName,omitempty"`
	Code          string    `json:"code"`
	Name          string    `json:"name"`
	Address       string    `json:"address"`
	SiteGroup     string    `json:"siteGroup"` // SITE_GROUP_A | SITE_GROUP_B
	ContactPerson string    `json:"contactPerson"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// TerminalLedger represents a row in the relational terminals ledger.
type TerminalLedger struct {
	ID                  int64          `json:"id"`
	DeviceAddr          string         `json:"deviceAddr"`
	Name                string         `json:"name"`
	ProjectID           int64          `json:"projectId"`
	ProjectName         string         `json:"projectName,omitempty"`
	SiteID              int64          `json:"siteId"`
	SiteName            string         `json:"siteName,omitempty"`
	SiteGroup           string         `json:"siteGroup,omitempty"`
	ProtocolVersion     string         `json:"protocolVersion"` // "14+4N" | "10+4N"
	TemplateID          string         `json:"templateId"`
	Lon                 float64        `json:"lon"`
	Lat                 float64        `json:"lat"`
	CoordSystem         string         `json:"coordSystem"`
	ManualCoordOverride bool           `json:"manualCoordOverride"`
	LocationUpdatedAt   *time.Time     `json:"locationUpdatedAt,omitempty"`
	OnlineStatus        string         `json:"onlineStatus"`
	LastSeenAt          *time.Time     `json:"lastSeenAt,omitempty"`
	LatestMetrics       map[string]any `json:"latestMetrics"`
	FirmwareVer         string         `json:"firmwareVer"`
	Remark              string         `json:"remark"`
	CreatedAt           time.Time      `json:"createdAt"`
	UpdatedAt           time.Time      `json:"updatedAt"`
}

// MaintenanceRecord represents an artificial O&M ledger entry linked to terminals and sites.
type MaintenanceRecord struct {
	ID           int64     `json:"id"`
	TerminalID   int64     `json:"terminalId"`
	DeviceAddr   string    `json:"deviceAddr,omitempty"`
	TerminalName string    `json:"terminalName,omitempty"`
	SiteID       int64     `json:"siteId"`
	SiteName     string    `json:"siteName,omitempty"`
	SiteGroup    string    `json:"siteGroup,omitempty"`
	Maintainer   string    `json:"maintainer"`
	RecordType   string    `json:"recordType"`
	Summary      string    `json:"summary"`
	HandledAt    time.Time `json:"handledAt"`
	CreatedAt    time.Time `json:"createdAt"`
}

// UILayout stores Mode A (grid) and Mode B (scada/canvas) visual screen definitions.
type UILayout struct {
	ID         int64          `json:"id"`
	LayoutKey  string         `json:"layoutKey"`
	Mode       string         `json:"mode"` // "grid" | "scada"
	Title      string         `json:"title"`
	ConfigJSON map[string]any `json:"configJson"`
	UpdatedAt  time.Time      `json:"updatedAt"`
}

// TelemetryRow represents one persisted historical telemetry record.
type TelemetryRow struct {
	ID            int64          `json:"id"`
	TableName     string         `json:"tableName"`
	RecordedAt    time.Time      `json:"recordedAt"`
	DeviceAddr    string         `json:"deviceAddr"`
	TerminalID    int64          `json:"terminalId"`
	TerminalName  string         `json:"terminalName,omitempty"`
	ProjectID     int64          `json:"projectId,omitempty"`
	SiteID        int64          `json:"siteId"`
	SiteName      string         `json:"siteName,omitempty"`
	SiteGroup     string         `json:"siteGroup,omitempty"`
	CmdHex        string         `json:"cmdHex"`
	SeqID         uint16         `json:"seqId"`
	Temperature   *float64       `json:"temperature,omitempty"`
	Pressure      *float64       `json:"pressure,omitempty"`
	FlowRate      *float64       `json:"flowRate,omitempty"`
	Voltage       *float64       `json:"voltage,omitempty"`
	PumpRunning   *bool          `json:"pumpRunning,omitempty"`
	AlarmCode     *int           `json:"alarmCode,omitempty"`
	Lon           *float64       `json:"lon,omitempty"`
	Lat           *float64       `json:"lat,omitempty"`
	Metrics       map[string]any `json:"metrics"`
	TriggerReason string         `json:"triggerReason"`
}

// QueryRequest defines the shared filter/sort payload for /api/v1/query/execute and /api/v1/query/export.
type QueryRequest struct {
	TableName  string `json:"tableName"`
	ProjectID  int64  `json:"projectId,omitempty"`
	SiteID     int64  `json:"siteId,omitempty"`
	DeviceAddr string `json:"deviceAddr,omitempty"`
	StartTime  string `json:"startTime,omitempty"`
	EndTime    string `json:"endTime,omitempty"`
	Keyword    string `json:"keyword,omitempty"`
	AlarmOnly  bool   `json:"alarmOnly,omitempty"`
	SortBy     string `json:"sortBy,omitempty"`
	SortDir    string `json:"sortDir,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	Offset     int    `json:"offset,omitempty"`
}

// MetricAgg reports average, min, max, and sample count across filtered query results.
type MetricAgg struct {
	Avg   float64 `json:"avg"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Count int     `json:"count"`
}

// QueryAggregations summarizes filtered rows for No-Code Report views.
type QueryAggregations struct {
	Count   int                  `json:"count"`
	Metrics map[string]MetricAgg `json:"metrics"`
}

// QueryResponse is returned by POST /api/v1/query/execute.
type QueryResponse struct {
	OK               bool              `json:"ok"`
	Account          string            `json:"account"`
	AllowedSiteGroup string            `json:"allowedSiteGroup"`
	TableName        string            `json:"tableName"`
	Columns          []NoCodeColumn    `json:"columns"`
	Items            []map[string]any  `json:"items"`
	Rows             []map[string]any  `json:"rows"`
	Total            int               `json:"total"`
	Aggregations     QueryAggregations `json:"aggregations"`
}

// WALRecord persists pending database writes on local disk during PostgreSQL unavailability.
type WALRecord struct {
	Kind       string                    `json:"kind"` // "telemetry" | "command_log" | "anomaly"
	QueuedAt   time.Time                 `json:"queuedAt"`
	Telemetry  *TelemetryRow             `json:"telemetry,omitempty"`
	CommandLog *receipt.CommandLog       `json:"commandLog,omitempty"`
	Anomaly    *protocol.FrameAnomalyLog `json:"anomaly,omitempty"`
}
