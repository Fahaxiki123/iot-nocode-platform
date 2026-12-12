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

// IngestStats exposes exact per-frame ingestion accounting for 100% stress reconciliation (#8).
type IngestStats struct {
	TotalFramesReceived int64 `json:"totalFramesReceived"`
	PersistedRows       int64 `json:"persistedRows"`
	ThrottledByPolicy   int64 `json:"throttledByPolicy"`
	WALQueued           int64 `json:"walQueued"`
	FailedFrames        int64 `json:"failedFrames"`
	InFlightQueue       int   `json:"inFlightQueue"`
}

// StoragePolicy defines per-table decoupled persistence rules (supporting combined periodic + onChange + onAlarm).
type StoragePolicy struct {
	Mode                  string             `json:"mode"`                  // periodic | on_change | on_alarm | high_freq
	IntervalSec           int                `json:"intervalSec"`           // default 15s
	OnChangeEnabled       bool               `json:"onChangeEnabled"`       // when true in periodic mode, delta spikes also persist immediately!
	DeltaThresholds       map[string]float64 `json:"deltaThresholds"`       // per-field delta trigger
	DefaultDeltaThreshold float64            `json:"defaultDeltaThreshold"` // fallback delta trigger
	AlarmImmediate        bool               `json:"alarmImmediate"`        // immediate write on alarm trigger & recovery
	HighFreqIntervalMs    int                `json:"highFreqIntervalMs"`    // throttle for high_freq
	RetentionDays         int                `json:"retentionDays"`         // default 180
	WALEnabled            bool               `json:"walEnabled"`            // local disk WAL on DB outage
}

// MarshalJSON emits both V1.2/V2.0 camelCase and UI alias keys so Web Portal, NocoBase, and PG16 JSONB stay 100% aligned.
func (p StoragePolicy) MarshalJSON() ([]byte, error) {
	type wirePolicy struct {
		Mode                  string             `json:"mode"`
		IntervalSec           int                `json:"intervalSec"`
		PeriodicIntervalSec   int                `json:"periodicIntervalSec"`
		OnChangeEnabled       bool               `json:"onChangeEnabled"`
		DeltaThresholds       map[string]float64 `json:"deltaThresholds"`
		DefaultDeltaThreshold float64            `json:"defaultDeltaThreshold"`
		DeltaThreshold        float64            `json:"deltaThreshold"`
		AlarmImmediate        bool               `json:"alarmImmediate"`
		OnAlarmImmediate      bool               `json:"onAlarmImmediate"`
		HighFreqIntervalMs    int                `json:"highFreqIntervalMs"`
		RetentionDays         int                `json:"retentionDays"`
		WALEnabled            bool               `json:"walEnabled"`
		OfflineWALBackfill    bool               `json:"offlineWalBackfill"`
	}
	dt := p.DeltaThresholds
	if dt == nil {
		dt = map[string]float64{}
	}
	return json.Marshal(wirePolicy{
		Mode:                  p.Mode,
		IntervalSec:           p.IntervalSec,
		PeriodicIntervalSec:   p.IntervalSec,
		OnChangeEnabled:       p.OnChangeEnabled,
		DeltaThresholds:       dt,
		DefaultDeltaThreshold: p.DefaultDeltaThreshold,
		DeltaThreshold:        p.DefaultDeltaThreshold,
		AlarmImmediate:        p.AlarmImmediate,
		OnAlarmImmediate:      p.AlarmImmediate,
		HighFreqIntervalMs:    p.HighFreqIntervalMs,
		RetentionDays:         p.RetentionDays,
		WALEnabled:            p.WALEnabled,
		OfflineWALBackfill:    p.WALEnabled,
	})
}

// UnmarshalJSON accepts both camelCase (Web Portal API) and snake_case (01_schema.sql / 04_seed_demo.sql).
func (p *StoragePolicy) UnmarshalJSON(data []byte) error {
	type rawPolicy struct {
		Mode                  string             `json:"mode"`
		IntervalSec           *int               `json:"intervalSec"`
		IntervalSecSnake      *int               `json:"interval_sec"`
		PeriodicIntervalSec   *int               `json:"periodicIntervalSec"`
		OnChangeEnabled       *bool              `json:"onChangeEnabled"`
		OnChangeEnabledSnake  *bool              `json:"on_change_enabled"`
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
	// An existing policy is a patch target. Omitted flags and thresholds
	// must survive a retention-only edit, including explicit false values.
	fresh := p.Mode == ""
	if r.Mode != "" {
		p.Mode = r.Mode
	}
	if r.IntervalSec != nil {
		p.IntervalSec = *r.IntervalSec
	} else if r.PeriodicIntervalSec != nil {
		p.IntervalSec = *r.PeriodicIntervalSec
	} else if r.IntervalSecSnake != nil {
		p.IntervalSec = *r.IntervalSecSnake
	}
	if r.DeltaThresholds != nil {
		p.DeltaThresholds = r.DeltaThresholds
	} else if r.DeltaThresholdsSnake != nil {
		p.DeltaThresholds = r.DeltaThresholdsSnake
	}
	hasDeltaField := false
	switch {
	case r.DefaultDeltaThreshold != nil:
		p.DefaultDeltaThreshold = *r.DefaultDeltaThreshold
		hasDeltaField = *r.DefaultDeltaThreshold > 0
	case r.DeltaThreshold != nil:
		p.DefaultDeltaThreshold = *r.DeltaThreshold
		hasDeltaField = *r.DeltaThreshold > 0
	case r.DeltaThresholdSnake != nil:
		p.DefaultDeltaThreshold = *r.DeltaThresholdSnake
		hasDeltaField = *r.DeltaThresholdSnake > 0
	}
	switch {
	case r.OnChangeEnabled != nil:
		p.OnChangeEnabled = *r.OnChangeEnabled
	case r.OnChangeEnabledSnake != nil:
		p.OnChangeEnabled = *r.OnChangeEnabledSnake
	case r.Mode == PolicyOnChange:
		p.OnChangeEnabled = true
	case fresh:
		p.OnChangeEnabled = hasDeltaField || len(p.DeltaThresholds) > 0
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
	case fresh:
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
	case fresh:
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
	DataType    string    `json:"dataType"` // number | integer | text | boolean | timestamp | gps | jsonb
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

// TerminalLedger represents a row in the relational terminals ledger with nullable *float64 Lon/Lat (#17).
type TerminalLedger struct {
	ClaimStatus         string               `json:"claimStatus"`
	CommMode            string               `json:"commMode"`
	ReportIntervalSec   int                  `json:"reportIntervalSec"`
	MaxMissedReports    int                  `json:"maxMissedReports"`
	GraceSec            int                  `json:"graceSec"`
	LastRegularAt       *time.Time           `json:"lastRegularAt,omitempty"`
	LastCollectedAt     *time.Time           `json:"lastCollectedAt,omitempty"`
	MetricCollectedAt   map[string]time.Time `json:"metricCollectedAt,omitempty"`
	MetricCommands      map[string]string    `json:"metricCommands,omitempty"`
	ID                  int64                `json:"id"`
	DeviceAddr          string               `json:"deviceAddr"`
	Name                string               `json:"name"`
	ProjectID           int64                `json:"projectId"`
	ProjectName         string               `json:"projectName,omitempty"`
	SiteID              int64                `json:"siteId"`
	SiteName            string               `json:"siteName,omitempty"`
	SiteGroup           string               `json:"siteGroup,omitempty"`
	ProtocolVersion     string               `json:"protocolVersion"` // "14+4N" | "10+4N"
	TemplateID          string               `json:"templateId"`
	Lon                 *float64             `json:"lon"`
	Lat                 *float64             `json:"lat"`
	HasGPS              bool                 `json:"hasGps"`
	LocationSource      string               `json:"locationSource"`
	CoordSystem         string               `json:"coordSystem"`
	ManualCoordOverride bool                 `json:"manualCoordOverride"`
	LocationUpdatedAt   *time.Time           `json:"locationUpdatedAt,omitempty"`
	OnlineStatus        string               `json:"onlineStatus"`
	LastSeenAt          *time.Time           `json:"lastSeenAt,omitempty"`
	LatestMetrics       map[string]any       `json:"latestMetrics"`
	FirmwareVer         string               `json:"firmwareVer"`
	Remark              string               `json:"remark"`
	CreatedAt           time.Time            `json:"createdAt"`
	UpdatedAt           time.Time            `json:"updatedAt"`
}

// MaintenanceRecord represents an O&M ledger entry linked to terminals and sites.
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
	SiteGroup    string         `json:"siteGroup"`
	OwnerAccount string         `json:"ownerAccount"`
	IsGlobal     bool           `json:"isGlobal"`
	ID           int64          `json:"id"`
	LayoutKey    string         `json:"layoutKey"`
	Mode         string         `json:"mode"` // "grid" | "scada"
	Title        string         `json:"title"`
	ConfigJSON   map[string]any `json:"configJson"`
	UpdatedAt    time.Time      `json:"updatedAt"`
}

// TelemetryRow represents one persisted historical telemetry record with deterministic RecordUID (#12).
type TelemetryRow struct {
	ID            int64            `json:"id"`
	RecordUID     string           `json:"recordUid"`
	TableName     string           `json:"tableName"`
	RecordedAt    time.Time        `json:"recordedAt"`
	DeviceAddr    string           `json:"deviceAddr"`
	TerminalID    int64            `json:"terminalId"`
	TerminalName  string           `json:"terminalName,omitempty"`
	ProjectID     int64            `json:"projectId,omitempty"`
	SiteID        int64            `json:"siteId"`
	SiteName      string           `json:"siteName,omitempty"`
	SiteGroup     string           `json:"siteGroup,omitempty"`
	CmdHex        string           `json:"cmdHex"`
	SeqID         uint16           `json:"seqId"`
	Temperature   *float64         `json:"temperature,omitempty"`
	Pressure      *float64         `json:"pressure,omitempty"`
	FlowRate      *float64         `json:"flowRate,omitempty"`
	Voltage       *float64         `json:"voltage,omitempty"`
	PumpRunning   *bool            `json:"pumpRunning,omitempty"`
	AlarmCode     *int             `json:"alarmCode,omitempty"`
	Lon           *float64         `json:"lon,omitempty"`
	Lat           *float64         `json:"lat,omitempty"`
	Metrics       map[string]any   `json:"metrics"`
	ColumnIDs     map[string]int64 `json:"columnIds,omitempty"` // stable targets for in-flight writes and WAL across renames
	TriggerReason string           `json:"triggerReason"`
}

// QueryRequest defines the shared filter/sort/page payload for /api/v1/query/execute and /api/v1/query/export.
type QueryRequest struct {
	TableName  string `json:"tableName"`
	Table      string `json:"table,omitempty"`
	ProjectID  int64  `json:"projectId,omitempty"`
	SiteID     int64  `json:"siteId,omitempty"`
	DeviceAddr string `json:"deviceAddr,omitempty"`
	StartTime  string `json:"startTime,omitempty"`
	EndTime    string `json:"endTime,omitempty"`
	Keyword    string `json:"keyword,omitempty"`
	AlarmOnly  bool   `json:"alarmOnly,omitempty"`
	SortBy     string `json:"sortBy,omitempty"`
	SortDir    string `json:"sortDir,omitempty"`
	Page       int    `json:"page,omitempty"`
	PageSize   int    `json:"pageSize,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	Offset     int    `json:"offset,omitempty"`
}

// MetricAgg reports average, min, max, and sample count across ALL filtered query results.
type MetricAgg struct {
	Avg   float64 `json:"avg"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Count int     `json:"count"`
}

// QueryAggregations summarizes filtered rows across the entire uncapped result set (#13).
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
	Page             int               `json:"page"`
	PageSize         int               `json:"pageSize"`
	TotalPages       int               `json:"totalPages"`
	Total            int               `json:"total"`
	Aggregations     QueryAggregations `json:"aggregations"`
	Summary          QueryAggregations `json:"summary"`
}

// WALRecord persists pending database writes on local disk during PostgreSQL unavailability.
type WALRecord struct {
	RecordUID  string                    `json:"recordUid"`
	Kind       string                    `json:"kind"` // "telemetry" | "command_log" | "anomaly"
	QueuedAt   time.Time                 `json:"queuedAt"`
	Telemetry  *TelemetryRow             `json:"telemetry,omitempty"`
	Runtime    *walRuntime               `json:"runtime,omitempty"`
	CommandLog *receipt.CommandLog       `json:"commandLog,omitempty"`
	Anomaly    *protocol.FrameAnomalyLog `json:"anomaly,omitempty"`
}

// WALStats exposes complete WAL queue watermarks, write errors, evictions, and quarantine diagnostics (#12).
type WALStats struct {
	FilePath         string     `json:"filePath"`
	QuarantinePath   string     `json:"quarantinePath"`
	PendingCount     int        `json:"pendingCount"`
	HighWatermark    int64      `json:"highWatermark"`
	TotalAppended    int64      `json:"totalAppended"`
	TotalReplayed    int64      `json:"totalReplayed"`
	WriteErrors      int64      `json:"writeErrors"`
	DroppedEvicted   int64      `json:"droppedEvicted"`
	QuarantinedCount int64      `json:"quarantinedCount"`
	MinUnreplayedAt  *time.Time `json:"minUnreplayedAt,omitempty"`
	LastError        string     `json:"lastError,omitempty"`
}

// PartitionMaintenanceResult summarizes ensure_telemetry_partitions & prune_expired_telemetry_partitions execution (#19).
type PartitionMaintenanceResult struct {
	ExecutedAt      time.Time  `json:"executedAt"`
	MonthsAhead     int        `json:"monthsAhead"`
	RetentionDays   int        `json:"retentionDays"`
	MinUnreplayedAt *time.Time `json:"minUnreplayedAt,omitempty"`
	EnsuredResult   string     `json:"ensuredResult"`
	PrunedResult    string     `json:"prunedResult"`
}
