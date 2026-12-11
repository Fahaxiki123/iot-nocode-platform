package storage

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
	"iot-gateway/internal/snapshot"
)

var ErrForbiddenSiteGroup = errors.New("forbidden: cross-site-group access denied by RBAC isolation policy")
var ErrNotFound = errors.New("record not found")
var ErrInvalidIdentifier = errors.New("invalid SQL identifier: must match ^[a-z][a-z0-9_]{1,47}$ and not be a reserved keyword")

var sqlReservedWords = map[string]bool{
	"select": true, "insert": true, "update": true, "delete": true, "drop": true,
	"alter": true, "create": true, "table": true, "column": true, "index": true,
	"where": true, "from": true, "join": true, "group": true, "order": true,
	"limit": true, "offset": true, "union": true, "grant": true, "revoke": true,
	"user": true, "role": true, "database": true, "schema": true, "trigger": true,
	"function": true, "view": true, "primary": true, "foreign": true, "references": true,
	"constraint": true, "default": true, "null": true, "true": true, "false": true,
	"having": true, "into": true, "values": true, "truncate": true, "execute": true,
}

// ValidateSQLIdentifier strictly validates dynamic no-code table/column names against SQL injection
// (aligned 1:1 with nocode_assert_valid_ident in 03_nocode_bridge.sql).
func ValidateSQLIdentifier(ident string) error {
	if len(ident) < 2 || len(ident) > 63 {
		return fmt.Errorf("%w: %q", ErrInvalidIdentifier, ident)
	}
	for i := 0; i < len(ident); i++ {
		c := ident[i]
		if i == 0 {
			if c < 'a' || c > 'z' {
				return fmt.Errorf("%w: %q must start with lowercase a-z", ErrInvalidIdentifier, ident)
			}
		} else {
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
				return fmt.Errorf("%w: %q contains disallowed char %q", ErrInvalidIdentifier, ident, c)
			}
		}
	}
	if strings.HasPrefix(ident, "pg_") || strings.HasPrefix(ident, "sql_") || strings.HasPrefix(ident, "information_schema") {
		return fmt.Errorf("%w: %q uses reserved database catalog prefix", ErrInvalidIdentifier, ident)
	}
	if sqlReservedWords[ident] {
		return fmt.Errorf("%w: %q is a reserved SQL keyword", ErrInvalidIdentifier, ident)
	}
	return nil
}

type policyTrackerState struct {
	lastSavedAt   time.Time
	lastValues    map[string]float64
	lastAlarmCode int
}

type terminalRuntimeUpdate struct {
	deviceAddr        string
	onlineStatus      string
	lon               float64
	lat               float64
	hasGPS            bool
	seenAt            time.Time
	latestMetricsJSON []byte
}

// Manager coordinates PostgreSQL 16 persistence, dynamic No-Code DDL, storage policies,
// local disk WAL buffering, and in-memory relational caches.
type Manager struct {
	pg       *PGPool
	wal      *DiskWAL
	registry *protocol.Registry
	hub      *snapshot.Hub
	receipts *receipt.Engine

	dbConnected atomic.Bool

	mu                 sync.RWMutex
	projects           map[int64]Project
	sites              map[int64]Site
	terminals          map[int64]TerminalLedger
	terminalIDByAddr   map[string]int64
	maintenanceRecords map[int64]MaintenanceRecord
	tables             map[string]NoCodeTable
	mappings           []FieldMapping
	layouts            map[string]UILayout
	anomalies          []protocol.FrameAnomalyLog
	telemetryHistory   []TelemetryRow

	nextProjectID     int64
	nextSiteID        int64
	nextTerminalID    int64
	nextMaintID       int64
	nextColumnID      int64
	nextMappingID     int64
	nextLayoutID      int64
	nextAnomalyID     int64
	nextTelemetryID   int64
	maxTelemetryCache int
	maxAnomalyCache   int

	policyMu      sync.Mutex
	policyTracker map[string]*policyTrackerState // key: tableName + "#" + deviceAddr

	writeCh         chan WALRecord
	terminalStateCh chan terminalRuntimeUpdate
}

// ManagerConfig wires storage dependencies.
type ManagerConfig struct {
	PGConfig PGConfig
	WALPath  string
	Registry *protocol.Registry
	Hub      *snapshot.Hub
}

// NewManager initializes the storage manager with V1.2 seed defaults, WAL buffer, and optional PostgreSQL pool.
func NewManager(cfg ManagerConfig) (*Manager, error) {
	if cfg.Registry == nil {
		cfg.Registry = protocol.NewDefaultRegistry()
	}
	if cfg.Hub == nil {
		cfg.Hub = snapshot.NewHub(30 * time.Second)
	}
	wal, err := NewDiskWAL(cfg.WALPath)
	if err != nil {
		return nil, err
	}
	m := &Manager{
		pg:                 NewPGPool(cfg.PGConfig),
		wal:                wal,
		registry:           cfg.Registry,
		hub:                cfg.Hub,
		projects:           make(map[int64]Project),
		sites:              make(map[int64]Site),
		terminals:          make(map[int64]TerminalLedger),
		terminalIDByAddr:   make(map[string]int64),
		maintenanceRecords: make(map[int64]MaintenanceRecord),
		tables:             make(map[string]NoCodeTable),
		layouts:            make(map[string]UILayout),
		policyTracker:      make(map[string]*policyTrackerState),
		maxTelemetryCache:  20000,
		maxAnomalyCache:    1000,
		writeCh:            make(chan WALRecord, 4096),
		terminalStateCh:    make(chan terminalRuntimeUpdate, 2048),
	}
	m.seedDefaultsLocked()
	m.syncHubTerminals()
	m.hub.SetStorageStatusProvider(func() (bool, int) {
		return m.IsDBConnected(), m.WALBufferedCount()
	})
	return m, nil
}

// AttachReceiptEngine links the receipt engine so startup DB logs can be restored into it.
func (m *Manager) AttachReceiptEngine(eng *receipt.Engine) {
	m.mu.Lock()
	m.receipts = eng
	m.mu.Unlock()
}

// Start connects to PostgreSQL if configured, starts background batch writers, WAL backfill, and LISTEN watcher.
func (m *Manager) Start(ctx context.Context) {
	if m.pg.Enabled() {
		pingCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		if err := m.pg.Ping(pingCtx); err == nil {
			m.dbConnected.Store(true)
			_ = m.syncFromPostgres(ctx)
			m.replayWAL(ctx)
		}
		cancel()

		go m.pg.ListenChannel(ctx, "nocode_schema_changed", func(_ string) {
			syncCtx, c := context.WithTimeout(ctx, 5*time.Second)
			_ = m.syncNoCodeMetadataFromPG(syncCtx)
			c()
		})
	}

	go m.runBatchWorker(ctx)
	go m.runDBWatchdog(ctx)
}

// Close flushes pending writes and closes the PostgreSQL pool.
func (m *Manager) Close() {
	if m.pg != nil {
		m.pg.Close()
	}
}

// IsDBConnected reports whether PostgreSQL is currently reachable.
func (m *Manager) IsDBConnected() bool {
	return m.dbConnected.Load()
}

// WALBufferedCount returns the count of local WAL entries awaiting backfill.
func (m *Manager) WALBufferedCount() int {
	return m.wal.Count()
}

// ProcessTelemetryFrame evaluates per-table storage policies (15s periodic, delta on_change, immediate alarm, high_freq),
// updates terminal GPS/status, caches historical telemetry, and queues decoupled DB/WAL persistence.
func (m *Manager) ProcessTelemetryFrame(frame *protocol.DecodedFrame, snap snapshot.TerminalSnapshot) {
	if frame == nil {
		return
	}
	now := frame.ReceivedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}

	// 1. Queue terminal runtime status & WGS-84 GPS update
	metricsBytes, _ := json.Marshal(snap.LatestMetrics)
	select {
	case m.terminalStateCh <- terminalRuntimeUpdate{
		deviceAddr:        snap.DeviceAddr,
		onlineStatus:      snap.OnlineStatus,
		lon:               snap.Lon,
		lat:               snap.Lat,
		hasGPS:            frame.GPS.HasGPS && !snap.ManualCoordOverride,
		seenAt:            now,
		latestMetricsJSON: metricsBytes,
	}:
	default:
	}

	// Update in-memory terminal ledger entry without blocking ingestion
	m.mu.Lock()
	if tid, ok := m.terminalIDByAddr[snap.DeviceAddr]; ok {
		if tl, ok2 := m.terminals[tid]; ok2 {
			ts := now
			tl.OnlineStatus = snap.OnlineStatus
			tl.LastSeenAt = &ts
			tl.LatestMetrics = snap.LatestMetrics
			if frame.GPS.HasGPS && !tl.ManualCoordOverride {
				tl.Lon = snap.Lon
				tl.Lat = snap.Lat
				tl.CoordSystem = "WGS84"
				tl.LocationUpdatedAt = &ts
			}
			tl.UpdatedAt = now
			m.terminals[tid] = tl
		}
	} else {
		// Auto-register discovered terminal into ledger cache
		m.nextTerminalID++
		tid := m.nextTerminalID
		ts := now
		var locTs *time.Time
		if frame.GPS.HasGPS {
			locTs = &ts
		}
		m.terminals[tid] = TerminalLedger{
			ID:                tid,
			DeviceAddr:        snap.DeviceAddr,
			Name:              snap.Name,
			ProjectID:         snap.ProjectID,
			ProjectName:       snap.ProjectName,
			SiteID:            snap.SiteID,
			SiteName:          snap.SiteName,
			SiteGroup:         snap.SiteGroup,
			ProtocolVersion:   snap.ProtocolVersion,
			TemplateID:        snap.TemplateID,
			Lon:               snap.Lon,
			Lat:               snap.Lat,
			CoordSystem:       "WGS84",
			LocationUpdatedAt: locTs,
			OnlineStatus:      "online",
			LastSeenAt:        &ts,
			LatestMetrics:     snap.LatestMetrics,
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		m.terminalIDByAddr[snap.DeviceAddr] = tid
	}

	// 2. Map decoded slot values onto target tables via field_mappings
	perTableValues := make(map[string]map[string]float64)
	for _, mp := range m.mappings {
		if mp.TemplateID != "" && !strings.EqualFold(mp.TemplateID, frame.TemplateID) {
			continue
		}
		if mp.CmdHex != "" && !sameCmdHex(mp.CmdHex, frame.CmdHex) {
			continue
		}
		if val, ok := frame.Values[mp.FieldKey]; ok {
			tbl := mp.TargetTable
			if tbl == "" {
				tbl = "telemetry_records"
			}
			if tbl == "terminals" {
				// terminals ledger table is already updated directly above
				continue
			}
			if perTableValues[tbl] == nil {
				perTableValues[tbl] = make(map[string]float64)
			}
			col := mp.TargetColumn
			if col == "" {
				col = mp.FieldKey
			}
			perTableValues[tbl][col] = val
		}
	}
	// Always carry unmapped decoded fields into telemetry_records metrics JSONB (and matching dynamic columns!)
	if perTableValues["telemetry_records"] == nil {
		perTableValues["telemetry_records"] = make(map[string]float64)
	}
	for k, v := range frame.Values {
		if _, exists := perTableValues["telemetry_records"][k]; !exists {
			perTableValues["telemetry_records"][k] = v
		}
	}

	tablesSnapshot := make(map[string]NoCodeTable, len(perTableValues))
	for tbl := range perTableValues {
		if meta, ok := m.tables[tbl]; ok {
			tablesSnapshot[tbl] = meta
		} else {
			tablesSnapshot[tbl] = NoCodeTable{
				TableName:     tbl,
				StoragePolicy: DefaultStoragePolicy(),
			}
		}
	}
	m.mu.Unlock()

	// 3. Evaluate per-table storage policy and persist qualifying rows
	for tbl, vals := range perTableValues {
		policy := tablesSnapshot[tbl].StoragePolicy
		shouldSave, reason := m.evaluatePolicy(tbl, snap.DeviceAddr, policy, vals, now)
		if !shouldSave {
			continue
		}
		row := buildTelemetryRow(tbl, frame, snap, vals, reason, now)
		m.appendTelemetryMemory(&row)

		rec := WALRecord{
			Kind:      "telemetry",
			QueuedAt:  now,
			Telemetry: &row,
		}
		select {
		case m.writeCh <- rec:
		default:
			if policy.WALEnabled {
				_ = m.wal.Append(rec)
			}
		}
	}
}

// RecordCommandLog persists or updates a CommandLog in memory and queues PostgreSQL/WAL persistence.
func (m *Manager) RecordCommandLog(logEntry receipt.CommandLog) {
	rec := WALRecord{
		Kind:       "command_log",
		QueuedAt:   time.Now().UTC(),
		CommandLog: &logEntry,
	}
	select {
	case m.writeCh <- rec:
	default:
		_ = m.wal.Append(rec)
	}
}

// RecordAnomaly stores a FrameAnomalyLog in memory and queues PostgreSQL/WAL persistence.
func (m *Manager) RecordAnomaly(a protocol.FrameAnomalyLog) protocol.FrameAnomalyLog {
	if a.OccurredAt.IsZero() {
		a.OccurredAt = time.Now().UTC()
	}
	m.mu.Lock()
	m.nextAnomalyID++
	a.ID = m.nextAnomalyID
	m.anomalies = append(m.anomalies, a)
	if len(m.anomalies) > m.maxAnomalyCache {
		m.anomalies = m.anomalies[len(m.anomalies)-m.maxAnomalyCache:]
	}
	m.mu.Unlock()

	cp := a
	rec := WALRecord{
		Kind:     "anomaly",
		QueuedAt: a.OccurredAt,
		Anomaly:  &cp,
	}
	select {
	case m.writeCh <- rec:
	default:
		_ = m.wal.Append(rec)
	}
	return a
}

// ListAnomalies returns recent frame anomaly logs newest-first.
func (m *Manager) ListAnomalies(limit int) []protocol.FrameAnomalyLog {
	if limit <= 0 {
		limit = 100
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]protocol.FrameAnomalyLog, 0, min(limit, len(m.anomalies)))
	for i := len(m.anomalies) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, m.anomalies[i])
	}
	return out
}

// SaveProtocolTemplate upserts a ProtocolTemplate in protocol.Registry and PostgreSQL.
func (m *Manager) SaveProtocolTemplate(ctx context.Context, tpl protocol.ProtocolTemplate) (protocol.ProtocolTemplate, error) {
	saved := m.registry.Upsert(tpl)
	if m.IsDBConnected() {
		cmdsJSON, _ := json.Marshal(saved.Commands)
		_, err := m.pg.Exec(ctx, `
			INSERT INTO protocol_templates (id, name, version_type, header_hex, tail_hex, endianness, checksum_algo, commands, is_active, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10)
			ON CONFLICT (id) DO UPDATE SET
				name = EXCLUDED.name,
				version_type = EXCLUDED.version_type,
				header_hex = EXCLUDED.header_hex,
				tail_hex = EXCLUDED.tail_hex,
				endianness = EXCLUDED.endianness,
				checksum_algo = EXCLUDED.checksum_algo,
				commands = EXCLUDED.commands,
				is_active = EXCLUDED.is_active,
				updated_at = EXCLUDED.updated_at
		`, saved.ID, saved.Name, saved.VersionType, saved.HeaderHex, saved.TailHex, saved.Endianness, saved.ChecksumAlgo, string(cmdsJSON), saved.IsActive, saved.UpdatedAt)
		if err != nil {
			m.dbConnected.Store(false)
		}
	}
	return saved, nil
}

// --- Dynamic No-Code Tables, Columns, Policies & Field Mappings ---

// ListNoCodeTables returns all registered system & user-created no-code tables sorted consistently.
func (m *Manager) ListNoCodeTables() []NoCodeTable {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]NoCodeTable, 0, len(m.tables))
	for _, t := range m.tables {
		cp := t
		cp.Columns = make([]NoCodeColumn, len(t.Columns))
		copy(cp.Columns, t.Columns)
		sort.Slice(cp.Columns, func(i, j int) bool {
			if cp.Columns[i].SortOrder != cp.Columns[j].SortOrder {
				return cp.Columns[i].SortOrder < cp.Columns[j].SortOrder
			}
			return cp.Columns[i].ID < cp.Columns[j].ID
		})
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsSystem != out[j].IsSystem {
			return out[i].IsSystem
		}
		return out[i].TableName < out[j].TableName
	})
	return out
}

// CreateNoCodeTable validates identifiers and creates a dynamic business table in PostgreSQL + live memory without interrupting ingestion.
func (m *Manager) CreateNoCodeTable(ctx context.Context, tableName string, displayName string, policy *StoragePolicy, initialCols []NoCodeColumn) (NoCodeTable, error) {
	tableName = strings.ToLower(strings.TrimSpace(tableName))
	if err := ValidateSQLIdentifier(tableName); err != nil {
		return NoCodeTable{}, err
	}
	if strings.TrimSpace(displayName) == "" {
		displayName = tableName
	}
	pol := DefaultStoragePolicy()
	if policy != nil {
		pol = normalizePolicy(*policy)
	}

	now := time.Now().UTC()
	for i := range initialCols {
		initialCols[i].ColKey = strings.ToLower(strings.TrimSpace(initialCols[i].ColKey))
		if err := ValidateSQLIdentifier(initialCols[i].ColKey); err != nil {
			return NoCodeTable{}, err
		}
		initialCols[i].TableName = tableName
		initialCols[i].DataType = normalizeNoCodeDataType(initialCols[i].DataType)
		if initialCols[i].DisplayName == "" {
			initialCols[i].DisplayName = initialCols[i].ColKey
		}
		if initialCols[i].SortOrder == 0 {
			initialCols[i].SortOrder = (i + 1) * 10
		}
		initialCols[i].UpdatedAt = now
	}

	if m.IsDBConnected() {
		polJSON, _ := json.Marshal(pol)
		// Try helper PL/pgSQL function nocode_create_business_table first; fallback to safe validated DDL
		_, fnErr := m.pg.Exec(ctx, `SELECT nocode_create_business_table($1, $2, $3::jsonb)`, tableName, displayName, string(polJSON))
		if fnErr != nil {
			ddl := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
				id BIGSERIAL PRIMARY KEY,
				recorded_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
				device_addr VARCHAR(16) NOT NULL DEFAULT '',
				terminal_id BIGINT,
				site_id BIGINT,
				metrics JSONB NOT NULL DEFAULT '{}'::jsonb,
				trigger_reason VARCHAR(24) NOT NULL DEFAULT 'periodic',
				created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
				updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
			)`, tableName)
			if _, err := m.pg.Exec(ctx, ddl); err != nil {
				return NoCodeTable{}, err
			}
			_, _ = m.pg.Exec(ctx, `
				INSERT INTO nocode_tables (table_name, display_name, is_system, storage_policy, created_at, updated_at)
				VALUES ($1, $2, FALSE, $3::jsonb, $4, $4)
				ON CONFLICT (table_name) DO UPDATE SET display_name = EXCLUDED.display_name, storage_policy = EXCLUDED.storage_policy, updated_at = EXCLUDED.updated_at
			`, tableName, displayName, string(polJSON), now)
		}
	}

	m.mu.Lock()
	tbl := NoCodeTable{
		TableName:     tableName,
		DisplayName:   displayName,
		IsSystem:      false,
		StoragePolicy: pol,
		Columns:       make([]NoCodeColumn, 0, len(initialCols)),
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	for _, c := range initialCols {
		m.nextColumnID++
		c.ID = m.nextColumnID
		tbl.Columns = append(tbl.Columns, c)
	}
	m.tables[tableName] = tbl
	m.mu.Unlock()

	for _, c := range initialCols {
		_, _ = m.AddNoCodeColumn(ctx, tableName, c, "")
	}
	return m.getTable(tableName), nil
}

// AddNoCodeColumn dynamically runs ALTER TABLE ADD COLUMN IF NOT EXISTS and updates live metadata atomically.
func (m *Manager) AddNoCodeColumn(ctx context.Context, tableName string, col NoCodeColumn, bindFieldKey string) (NoCodeColumn, error) {
	tableName = strings.ToLower(strings.TrimSpace(tableName))
	col.ColKey = strings.ToLower(strings.TrimSpace(col.ColKey))
	if err := ValidateSQLIdentifier(tableName); err != nil {
		return NoCodeColumn{}, err
	}
	if err := ValidateSQLIdentifier(col.ColKey); err != nil {
		return NoCodeColumn{}, err
	}

	col.TableName = tableName
	col.DataType = normalizeNoCodeDataType(col.DataType)
	if strings.TrimSpace(col.DisplayName) == "" {
		col.DisplayName = col.ColKey
	}
	now := time.Now().UTC()
	col.UpdatedAt = now

	if m.IsDBConnected() {
		pgType := sqlColumnTypeFor(col.DataType)
		_, fnErr := m.pg.Exec(ctx, `SELECT nocode_add_or_update_column($1, $2, $3, $4, $5, $6)`,
			tableName, col.ColKey, col.DisplayName, col.DataType, col.Unit, col.SortOrder)
		if fnErr != nil {
			alterSQL := fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s %s", tableName, col.ColKey, pgType)
			if _, err := m.pg.Exec(ctx, alterSQL); err != nil {
				return NoCodeColumn{}, err
			}
			_, _ = m.pg.Exec(ctx, `
				INSERT INTO nocode_columns (table_name, col_key, display_name, data_type, unit, sort_order, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7)
				ON CONFLICT (table_name, col_key) DO UPDATE SET
					display_name = EXCLUDED.display_name,
					data_type = EXCLUDED.data_type,
					unit = EXCLUDED.unit,
					sort_order = EXCLUDED.sort_order,
					updated_at = EXCLUDED.updated_at
			`, tableName, col.ColKey, col.DisplayName, col.DataType, col.Unit, col.SortOrder, now)
		}
	}

	m.mu.Lock()
	tbl, exists := m.tables[tableName]
	if !exists {
		tbl = NoCodeTable{
			TableName:     tableName,
			DisplayName:   tableName,
			StoragePolicy: DefaultStoragePolicy(),
			CreatedAt:     now,
			UpdatedAt:     now,
		}
	}
	found := false
	for i := range tbl.Columns {
		if tbl.Columns[i].ColKey == col.ColKey {
			col.ID = tbl.Columns[i].ID
			if col.SortOrder == 0 {
				col.SortOrder = tbl.Columns[i].SortOrder
			}
			tbl.Columns[i] = col
			found = true
			break
		}
	}
	if !found {
		m.nextColumnID++
		col.ID = m.nextColumnID
		if col.SortOrder == 0 {
			col.SortOrder = (len(tbl.Columns) + 1) * 10
		}
		tbl.Columns = append(tbl.Columns, col)
	}
	tbl.UpdatedAt = now
	m.tables[tableName] = tbl
	m.mu.Unlock()

	if strings.TrimSpace(bindFieldKey) != "" {
		_, _ = m.UpsertMapping(ctx, FieldMapping{
			TemplateID:   protocol.DefaultTemplate14ID,
			CmdHex:       protocol.FormatCmdHex(protocol.CmdTelemetryReport),
			FieldKey:     strings.TrimSpace(bindFieldKey),
			TargetTable:  tableName,
			TargetColumn: col.ColKey,
		})
	}
	return col, nil
}

// PatchNoCodeColumn updates displayName, unit, sortOrder, or safely renames a non-system column without dropping data.
func (m *Manager) PatchNoCodeColumn(ctx context.Context, tableName string, colKey string, newColKey string, displayName *string, unit *string, sortOrder *int) (NoCodeColumn, error) {
	tableName = strings.ToLower(strings.TrimSpace(tableName))
	colKey = strings.ToLower(strings.TrimSpace(colKey))
	if err := ValidateSQLIdentifier(tableName); err != nil {
		return NoCodeColumn{}, err
	}
	if err := ValidateSQLIdentifier(colKey); err != nil {
		return NoCodeColumn{}, err
	}
	targetKey := colKey
	if strings.TrimSpace(newColKey) != "" && !strings.EqualFold(newColKey, colKey) {
		targetKey = strings.ToLower(strings.TrimSpace(newColKey))
		if err := ValidateSQLIdentifier(targetKey); err != nil {
			return NoCodeColumn{}, err
		}
	}

	m.mu.Lock()
	tbl, ok := m.tables[tableName]
	if !ok {
		m.mu.Unlock()
		return NoCodeColumn{}, ErrNotFound
	}
	idx := -1
	for i := range tbl.Columns {
		if tbl.Columns[i].ColKey == colKey {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return NoCodeColumn{}, ErrNotFound
	}
	col := tbl.Columns[idx]
	if displayName != nil && strings.TrimSpace(*displayName) != "" {
		col.DisplayName = strings.TrimSpace(*displayName)
	}
	if unit != nil {
		col.Unit = strings.TrimSpace(*unit)
	}
	if sortOrder != nil {
		col.SortOrder = *sortOrder
	}
	col.ColKey = targetKey
	col.UpdatedAt = time.Now().UTC()
	tbl.Columns[idx] = col
	tbl.UpdatedAt = col.UpdatedAt
	m.tables[tableName] = tbl

	if targetKey != colKey {
		for i := range m.mappings {
			if m.mappings[i].TargetTable == tableName && m.mappings[i].TargetColumn == colKey {
				m.mappings[i].TargetColumn = targetKey
			}
		}
	}
	m.mu.Unlock()

	if m.IsDBConnected() {
		if targetKey != colKey {
			_, _ = m.pg.Exec(ctx, fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s", tableName, colKey, targetKey))
			_, _ = m.pg.Exec(ctx, `UPDATE field_mappings SET target_column = $1, updated_at = $2 WHERE target_table = $3 AND target_column = $4`,
				targetKey, col.UpdatedAt, tableName, colKey)
		}
		_, _ = m.pg.Exec(ctx, `
			UPDATE nocode_columns
			SET col_key = $1, display_name = $2, unit = $3, sort_order = $4, updated_at = $5
			WHERE table_name = $6 AND col_key = $7
		`, targetKey, col.DisplayName, col.Unit, col.SortOrder, col.UpdatedAt, tableName, colKey)
	}
	return col, nil
}

// UpdateStoragePolicy updates the decoupled persistence policy for tableName.
func (m *Manager) UpdateStoragePolicy(ctx context.Context, tableName string, policy StoragePolicy) (NoCodeTable, error) {
	tableName = strings.ToLower(strings.TrimSpace(tableName))
	if err := ValidateSQLIdentifier(tableName); err != nil {
		return NoCodeTable{}, err
	}
	norm := normalizePolicy(policy)
	now := time.Now().UTC()

	m.mu.Lock()
	tbl, ok := m.tables[tableName]
	if !ok {
		m.mu.Unlock()
		return NoCodeTable{}, ErrNotFound
	}
	tbl.StoragePolicy = norm
	tbl.UpdatedAt = now
	m.tables[tableName] = tbl
	m.mu.Unlock()

	if m.IsDBConnected() {
		pBytes, _ := json.Marshal(norm)
		_, _ = m.pg.Exec(ctx, `UPDATE nocode_tables SET storage_policy = $1::jsonb, updated_at = $2 WHERE table_name = $3`,
			string(pBytes), now, tableName)
	}
	return tbl, nil
}

// ListMappings returns all active protocol-field-to-column mappings.
func (m *Manager) ListMappings() []FieldMapping {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]FieldMapping, len(m.mappings))
	copy(out, m.mappings)
	return out
}

// UpsertMapping creates or updates a protocol field mapping.
func (m *Manager) UpsertMapping(ctx context.Context, fm FieldMapping) (FieldMapping, error) {
	fm.TargetTable = strings.ToLower(strings.TrimSpace(fm.TargetTable))
	if fm.TargetTable == "" {
		fm.TargetTable = "telemetry_records"
	}
	fm.TargetColumn = strings.ToLower(strings.TrimSpace(fm.TargetColumn))
	if fm.TargetColumn == "" {
		fm.TargetColumn = strings.ToLower(strings.TrimSpace(fm.FieldKey))
	}
	if err := ValidateSQLIdentifier(fm.TargetTable); err != nil {
		return FieldMapping{}, err
	}
	if err := ValidateSQLIdentifier(fm.TargetColumn); err != nil {
		return FieldMapping{}, err
	}
	if fm.TemplateID == "" {
		fm.TemplateID = protocol.DefaultTemplate14ID
	}
	if code, err := protocol.ParseUint16Hex(fm.CmdHex); err == nil {
		fm.CmdHex = protocol.FormatCmdHex(code)
	} else if fm.CmdHex == "" {
		fm.CmdHex = protocol.FormatCmdHex(protocol.CmdTelemetryReport)
	}
	if fm.TargetColumn == "lon" || fm.TargetColumn == "lat" {
		fm.SyncToLedgerGPS = true
	}
	fm.UpdatedAt = time.Now().UTC()

	m.mu.Lock()
	updated := false
	for i := range m.mappings {
		cur := m.mappings[i]
		if (fm.ID > 0 && cur.ID == fm.ID) ||
			(cur.TemplateID == fm.TemplateID && sameCmdHex(cur.CmdHex, fm.CmdHex) && cur.FieldKey == fm.FieldKey && cur.TargetTable == fm.TargetTable) {
			fm.ID = cur.ID
			m.mappings[i] = fm
			updated = true
			break
		}
	}
	if !updated {
		m.nextMappingID++
		fm.ID = m.nextMappingID
		m.mappings = append(m.mappings, fm)
	}
	m.mu.Unlock()

	if m.IsDBConnected() {
		_, _ = m.pg.Exec(ctx, `
			INSERT INTO field_mappings (template_id, cmd_hex, field_key, target_table, target_column, sync_to_ledger_gps, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (template_id, cmd_hex, field_key, target_table, target_column) DO UPDATE SET
				sync_to_ledger_gps = EXCLUDED.sync_to_ledger_gps,
				updated_at = EXCLUDED.updated_at
		`, fm.TemplateID, fm.CmdHex, fm.FieldKey, fm.TargetTable, fm.TargetColumn, fm.SyncToLedgerGPS, fm.UpdatedAt)
	}
	return fm, nil
}

// --- Relational Ledgers CRUD (projects, sites, terminals, maintenance_records) with RBAC Site-Group Isolation ---

// ListLedger returns RBAC-scoped ledger items for entity ("projects" | "sites" | "terminals" | "maintenance_records").
func (m *Manager) ListLedger(account string, entity string) (any, error) {
	allowedGrp := m.hub.AllowedSiteGroup(account)
	m.mu.RLock()
	defer m.mu.RUnlock()

	switch entity {
	case "projects":
		allowedProjectIDs := make(map[int64]bool)
		if allowedGrp != snapshot.SiteGroupAll {
			for _, s := range m.sites {
				if strings.EqualFold(s.SiteGroup, allowedGrp) {
					allowedProjectIDs[s.ProjectID] = true
				}
			}
		}
		list := make([]Project, 0, len(m.projects))
		for _, p := range m.projects {
			if allowedGrp != snapshot.SiteGroupAll && !allowedProjectIDs[p.ID] {
				continue
			}
			list = append(list, p)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		return list, nil

	case "sites":
		list := make([]Site, 0, len(m.sites))
		for _, s := range m.sites {
			if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(s.SiteGroup, allowedGrp) {
				continue
			}
			if p, ok := m.projects[s.ProjectID]; ok {
				s.ProjectName = p.Name
			}
			list = append(list, s)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		return list, nil

	case "terminals":
		list := make([]TerminalLedger, 0, len(m.terminals))
		for _, t := range m.terminals {
			s := m.sites[t.SiteID]
			grp := t.SiteGroup
			if s.SiteGroup != "" {
				grp = s.SiteGroup
			}
			if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(grp, allowedGrp) {
				continue
			}
			t.SiteGroup = grp
			t.SiteName = s.Name
			if p, ok := m.projects[t.ProjectID]; ok {
				t.ProjectName = p.Name
			}
			if live, ok := m.hub.GetTerminal(t.DeviceAddr); ok {
				t.OnlineStatus = live.OnlineStatus
				t.LastSeenAt = live.LastSeenAt
				t.LatestMetrics = live.LatestMetrics
				if !t.ManualCoordOverride && (live.Lon != 0 || live.Lat != 0) {
					t.Lon = live.Lon
					t.Lat = live.Lat
					t.LocationUpdatedAt = live.LocationUpdatedAt
				}
			}
			list = append(list, t)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].DeviceAddr < list[j].DeviceAddr })
		return list, nil

	case "maintenance_records":
		list := make([]MaintenanceRecord, 0, len(m.maintenanceRecords))
		for _, r := range m.maintenanceRecords {
			s := m.sites[r.SiteID]
			t := m.terminals[r.TerminalID]
			grp := s.SiteGroup
			if grp == "" {
				grp = m.sites[t.SiteID].SiteGroup
			}
			if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(grp, allowedGrp) {
				continue
			}
			r.SiteGroup = grp
			r.SiteName = s.Name
			r.DeviceAddr = t.DeviceAddr
			r.TerminalName = t.Name
			list = append(list, r)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].HandledAt.After(list[j].HandledAt) })
		return list, nil

	default:
		return nil, fmt.Errorf("unknown ledger entity %q", entity)
	}
}

// CreateLedger creates a row in projects, sites, terminals, or maintenance_records enforcing RBAC site isolation.
func (m *Manager) CreateLedger(ctx context.Context, account string, entity string, rawJSON []byte) (any, error) {
	allowedGrp := m.hub.AllowedSiteGroup(account)
	now := time.Now().UTC()

	switch entity {
	case "projects":
		if allowedGrp != snapshot.SiteGroupAll {
			return nil, ErrForbiddenSiteGroup
		}
		var p Project
		if err := json.Unmarshal(rawJSON, &p); err != nil {
			return nil, err
		}
		m.mu.Lock()
		m.nextProjectID++
		p.ID = m.nextProjectID
		if p.Code == "" {
			p.Code = fmt.Sprintf("PRJ-%03d", p.ID)
		}
		p.CreatedAt = now
		p.UpdatedAt = now
		m.projects[p.ID] = p
		m.mu.Unlock()

		if m.IsDBConnected() {
			_, _ = m.pg.Exec(ctx, `INSERT INTO projects (code, name, region, owner_org, remark, created_at, updated_at) VALUES ($1,$2,$3,$4,$5,$6,$6)`,
				p.Code, p.Name, p.Region, p.OwnerOrg, p.Remark, now)
		}
		return p, nil

	case "sites":
		var s Site
		if err := json.Unmarshal(rawJSON, &s); err != nil {
			return nil, err
		}
		if s.SiteGroup == "" {
			if allowedGrp != snapshot.SiteGroupAll {
				s.SiteGroup = allowedGrp
			} else {
				s.SiteGroup = snapshot.SiteGroupA
			}
		}
		if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(s.SiteGroup, allowedGrp) {
			return nil, ErrForbiddenSiteGroup
		}
		m.mu.Lock()
		m.nextSiteID++
		s.ID = m.nextSiteID
		if s.ProjectID == 0 {
			s.ProjectID = 1
		}
		if s.Code == "" {
			s.Code = fmt.Sprintf("SITE-%03d", s.ID)
		}
		s.ProjectName = m.projects[s.ProjectID].Name
		s.CreatedAt = now
		s.UpdatedAt = now
		m.sites[s.ID] = s
		m.mu.Unlock()

		if m.IsDBConnected() {
			_, _ = m.pg.Exec(ctx, `INSERT INTO sites (project_id, code, name, address, site_group, contact_person, created_at, updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$7)`,
				s.ProjectID, s.Code, s.Name, s.Address, s.SiteGroup, s.ContactPerson, now)
		}
		return s, nil

	case "terminals":
		var t TerminalLedger
		if err := json.Unmarshal(rawJSON, &t); err != nil {
			return nil, err
		}
		t.DeviceAddr = strings.ToUpper(strings.TrimSpace(t.DeviceAddr))
		if u16, err := protocol.ParseDeviceAddrUint16(t.DeviceAddr); err == nil && len(t.DeviceAddr) <= 6 {
			t.DeviceAddr = protocol.FormatDeviceAddr(u16)
		}
		if t.DeviceAddr == "" {
			return nil, errors.New("deviceAddr is required")
		}
		m.mu.Lock()
		if t.SiteID == 0 {
			for _, s := range m.sites {
				if allowedGrp == snapshot.SiteGroupAll || strings.EqualFold(s.SiteGroup, allowedGrp) {
					t.SiteID = s.ID
					t.ProjectID = s.ProjectID
					break
				}
			}
		}
		site, hasSite := m.sites[t.SiteID]
		if hasSite && allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(site.SiteGroup, allowedGrp) {
			m.mu.Unlock()
			return nil, ErrForbiddenSiteGroup
		}
		if t.ProjectID == 0 && hasSite {
			t.ProjectID = site.ProjectID
		}
		if t.ProtocolVersion != protocol.Version10Plus4N {
			t.ProtocolVersion = protocol.Version14Plus4N
		}
		if t.TemplateID == "" {
			if t.ProtocolVersion == protocol.Version10Plus4N {
				t.TemplateID = protocol.DefaultTemplate10ID
			} else {
				t.TemplateID = protocol.DefaultTemplate14ID
			}
		}
		if t.CoordSystem == "" {
			t.CoordSystem = "WGS84"
		}
		if t.OnlineStatus == "" {
			t.OnlineStatus = "offline"
		}
		if t.LatestMetrics == nil {
			t.LatestMetrics = map[string]any{}
		}
		if t.Lon != 0 || t.Lat != 0 {
			t.Lon, t.Lat = protocol.AlignToWGS84(t.Lon, t.Lat, t.CoordSystem)
			t.CoordSystem = "WGS84"
			t.LocationUpdatedAt = &now
		}
		m.nextTerminalID++
		t.ID = m.nextTerminalID
		t.SiteGroup = site.SiteGroup
		t.SiteName = site.Name
		t.ProjectName = m.projects[t.ProjectID].Name
		t.CreatedAt = now
		t.UpdatedAt = now
		m.terminals[t.ID] = t
		m.terminalIDByAddr[t.DeviceAddr] = t.ID
		m.mu.Unlock()

		m.syncSingleHubTerminal(t)

		if m.IsDBConnected() {
			_, _ = m.pg.Exec(ctx, `
				INSERT INTO terminals (device_addr, name, project_id, site_id, protocol_version, template_id, lon, lat, coord_system, manual_coord_override, location_updated_at, online_status, firmware_ver, remark, created_at, updated_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$15)
			`, t.DeviceAddr, t.Name, t.ProjectID, t.SiteID, t.ProtocolVersion, t.TemplateID, t.Lon, t.Lat, t.CoordSystem, t.ManualCoordOverride, t.LocationUpdatedAt, t.OnlineStatus, t.FirmwareVer, t.Remark, now)
		}
		return t, nil

	case "maintenance_records":
		var r MaintenanceRecord
		if err := json.Unmarshal(rawJSON, &r); err != nil {
			return nil, err
		}
		m.mu.Lock()
		if r.TerminalID == 0 && r.DeviceAddr != "" {
			r.TerminalID = m.terminalIDByAddr[strings.ToUpper(strings.TrimSpace(r.DeviceAddr))]
		}
		term := m.terminals[r.TerminalID]
		if r.SiteID == 0 {
			r.SiteID = term.SiteID
		}
		site := m.sites[r.SiteID]
		if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(site.SiteGroup, allowedGrp) {
			m.mu.Unlock()
			return nil, ErrForbiddenSiteGroup
		}
		if r.HandledAt.IsZero() {
			r.HandledAt = now
		}
		r.CreatedAt = now
		m.nextMaintID++
		r.ID = m.nextMaintID
		r.SiteGroup = site.SiteGroup
		r.SiteName = site.Name
		r.DeviceAddr = term.DeviceAddr
		r.TerminalName = term.Name
		m.maintenanceRecords[r.ID] = r
		m.mu.Unlock()

		if m.IsDBConnected() {
			_, _ = m.pg.Exec(ctx, `INSERT INTO maintenance_records (terminal_id, site_id, maintainer, record_type, summary, handled_at, created_at) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
				r.TerminalID, r.SiteID, r.Maintainer, r.RecordType, r.Summary, r.HandledAt, now)
		}
		return r, nil

	default:
		return nil, fmt.Errorf("unknown ledger entity %q", entity)
	}
}

// UpdateLedger updates an existing ledger row enforcing RBAC site-group isolation.
func (m *Manager) UpdateLedger(ctx context.Context, account string, entity string, id int64, rawJSON []byte) (any, error) {
	allowedGrp := m.hub.AllowedSiteGroup(account)
	now := time.Now().UTC()

	switch entity {
	case "projects":
		if allowedGrp != snapshot.SiteGroupAll {
			return nil, ErrForbiddenSiteGroup
		}
		m.mu.Lock()
		cur, ok := m.projects[id]
		if !ok {
			m.mu.Unlock()
			return nil, ErrNotFound
		}
		if err := json.Unmarshal(rawJSON, &cur); err != nil {
			m.mu.Unlock()
			return nil, err
		}
		cur.ID = id
		cur.UpdatedAt = now
		m.projects[id] = cur
		m.mu.Unlock()

		if m.IsDBConnected() {
			_, _ = m.pg.Exec(ctx, `UPDATE projects SET code=$1, name=$2, region=$3, owner_org=$4, remark=$5, updated_at=$6 WHERE id=$7`,
				cur.Code, cur.Name, cur.Region, cur.OwnerOrg, cur.Remark, now, id)
		}
		return cur, nil

	case "sites":
		m.mu.Lock()
		cur, ok := m.sites[id]
		if !ok {
			m.mu.Unlock()
			return nil, ErrNotFound
		}
		if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(cur.SiteGroup, allowedGrp) {
			m.mu.Unlock()
			return nil, ErrForbiddenSiteGroup
		}
		if err := json.Unmarshal(rawJSON, &cur); err != nil {
			m.mu.Unlock()
			return nil, err
		}
		if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(cur.SiteGroup, allowedGrp) {
			m.mu.Unlock()
			return nil, ErrForbiddenSiteGroup
		}
		cur.ID = id
		cur.UpdatedAt = now
		cur.ProjectName = m.projects[cur.ProjectID].Name
		m.sites[id] = cur
		m.mu.Unlock()
		m.syncHubTerminals()

		if m.IsDBConnected() {
			_, _ = m.pg.Exec(ctx, `UPDATE sites SET project_id=$1, code=$2, name=$3, address=$4, site_group=$5, contact_person=$6, updated_at=$7 WHERE id=$8`,
				cur.ProjectID, cur.Code, cur.Name, cur.Address, cur.SiteGroup, cur.ContactPerson, now, id)
		}
		return cur, nil

	case "terminals":
		m.mu.Lock()
		cur, ok := m.terminals[id]
		if !ok {
			m.mu.Unlock()
			return nil, ErrNotFound
		}
		origSite := m.sites[cur.SiteID]
		if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(origSite.SiteGroup, allowedGrp) {
			m.mu.Unlock()
			return nil, ErrForbiddenSiteGroup
		}
		oldAddr := cur.DeviceAddr
		if err := json.Unmarshal(rawJSON, &cur); err != nil {
			m.mu.Unlock()
			return nil, err
		}
		cur.DeviceAddr = strings.ToUpper(strings.TrimSpace(cur.DeviceAddr))
		if u16, err := protocol.ParseDeviceAddrUint16(cur.DeviceAddr); err == nil && cur.DeviceAddr != "" && len(cur.DeviceAddr) <= 6 {
			cur.DeviceAddr = protocol.FormatDeviceAddr(u16)
		}
		newSite := m.sites[cur.SiteID]
		if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(newSite.SiteGroup, allowedGrp) {
			m.mu.Unlock()
			return nil, ErrForbiddenSiteGroup
		}
		cur.ID = id
		if cur.CoordSystem != "" && (cur.Lon != 0 || cur.Lat != 0) {
			cur.Lon, cur.Lat = protocol.AlignToWGS84(cur.Lon, cur.Lat, cur.CoordSystem)
			cur.CoordSystem = "WGS84"
			cur.LocationUpdatedAt = &now
		}
		cur.SiteGroup = newSite.SiteGroup
		cur.SiteName = newSite.Name
		cur.ProjectName = m.projects[cur.ProjectID].Name
		cur.UpdatedAt = now
		if oldAddr != cur.DeviceAddr {
			delete(m.terminalIDByAddr, oldAddr)
		}
		m.terminals[id] = cur
		m.terminalIDByAddr[cur.DeviceAddr] = id
		m.mu.Unlock()

		if oldAddr != cur.DeviceAddr {
			m.hub.RemoveTerminal(oldAddr)
		}
		m.syncSingleHubTerminal(cur)

		if m.IsDBConnected() {
			_, _ = m.pg.Exec(ctx, `
				UPDATE terminals SET device_addr=$1, name=$2, project_id=$3, site_id=$4, protocol_version=$5, template_id=$6,
				lon=$7, lat=$8, coord_system=$9, manual_coord_override=$10, location_updated_at=$11, online_status=$12, firmware_ver=$13, remark=$14, updated_at=$15
				WHERE id=$16
			`, cur.DeviceAddr, cur.Name, cur.ProjectID, cur.SiteID, cur.ProtocolVersion, cur.TemplateID,
				cur.Lon, cur.Lat, cur.CoordSystem, cur.ManualCoordOverride, cur.LocationUpdatedAt, cur.OnlineStatus, cur.FirmwareVer, cur.Remark, now, id)
		}
		return cur, nil

	case "maintenance_records":
		m.mu.Lock()
		cur, ok := m.maintenanceRecords[id]
		if !ok {
			m.mu.Unlock()
			return nil, ErrNotFound
		}
		site := m.sites[cur.SiteID]
		if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(site.SiteGroup, allowedGrp) {
			m.mu.Unlock()
			return nil, ErrForbiddenSiteGroup
		}
		if err := json.Unmarshal(rawJSON, &cur); err != nil {
			m.mu.Unlock()
			return nil, err
		}
		cur.ID = id
		m.maintenanceRecords[id] = cur
		m.mu.Unlock()

		if m.IsDBConnected() {
			_, _ = m.pg.Exec(ctx, `UPDATE maintenance_records SET terminal_id=$1, site_id=$2, maintainer=$3, record_type=$4, summary=$5, handled_at=$6 WHERE id=$7`,
				cur.TerminalID, cur.SiteID, cur.Maintainer, cur.RecordType, cur.Summary, cur.HandledAt, id)
		}
		return cur, nil

	default:
		return nil, fmt.Errorf("unknown ledger entity %q", entity)
	}
}

// DeleteLedger removes a ledger row enforcing RBAC site-group isolation.
func (m *Manager) DeleteLedger(ctx context.Context, account string, entity string, id int64) error {
	allowedGrp := m.hub.AllowedSiteGroup(account)

	switch entity {
	case "projects":
		if allowedGrp != snapshot.SiteGroupAll {
			return ErrForbiddenSiteGroup
		}
		m.mu.Lock()
		if _, ok := m.projects[id]; !ok {
			m.mu.Unlock()
			return ErrNotFound
		}
		delete(m.projects, id)
		m.mu.Unlock()
		if m.IsDBConnected() {
			_, _ = m.pg.Exec(ctx, `DELETE FROM projects WHERE id = $1`, id)
		}
		return nil

	case "sites":
		m.mu.Lock()
		cur, ok := m.sites[id]
		if !ok {
			m.mu.Unlock()
			return ErrNotFound
		}
		if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(cur.SiteGroup, allowedGrp) {
			m.mu.Unlock()
			return ErrForbiddenSiteGroup
		}
		delete(m.sites, id)
		m.mu.Unlock()
		if m.IsDBConnected() {
			_, _ = m.pg.Exec(ctx, `DELETE FROM sites WHERE id = $1`, id)
		}
		return nil

	case "terminals":
		m.mu.Lock()
		cur, ok := m.terminals[id]
		if !ok {
			m.mu.Unlock()
			return ErrNotFound
		}
		site := m.sites[cur.SiteID]
		if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(site.SiteGroup, allowedGrp) {
			m.mu.Unlock()
			return ErrForbiddenSiteGroup
		}
		delete(m.terminals, id)
		delete(m.terminalIDByAddr, cur.DeviceAddr)
		m.mu.Unlock()
		m.hub.RemoveTerminal(cur.DeviceAddr)
		if m.IsDBConnected() {
			_, _ = m.pg.Exec(ctx, `DELETE FROM terminals WHERE id = $1`, id)
		}
		return nil

	case "maintenance_records":
		m.mu.Lock()
		cur, ok := m.maintenanceRecords[id]
		if !ok {
			m.mu.Unlock()
			return ErrNotFound
		}
		site := m.sites[cur.SiteID]
		if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(site.SiteGroup, allowedGrp) {
			m.mu.Unlock()
			return ErrForbiddenSiteGroup
		}
		delete(m.maintenanceRecords, id)
		m.mu.Unlock()
		if m.IsDBConnected() {
			_, _ = m.pg.Exec(ctx, `DELETE FROM maintenance_records WHERE id = $1`, id)
		}
		return nil

	default:
		return fmt.Errorf("unknown ledger entity %q", entity)
	}
}

// --- UI Layouts (Mode A Grid & Mode B Free Canvas SCADA) ---

// ListLayouts returns saved Mode A and Mode B layouts.
func (m *Manager) ListLayouts(mode string) []UILayout {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]UILayout, 0, len(m.layouts))
	for _, l := range m.layouts {
		if mode != "" && !strings.EqualFold(l.Mode, mode) {
			continue
		}
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LayoutKey < out[j].LayoutKey })
	return out
}

// SaveLayout upserts a Mode A or Mode B UI layout configuration.
func (m *Manager) SaveLayout(ctx context.Context, layout UILayout) (UILayout, error) {
	layout.LayoutKey = strings.TrimSpace(layout.LayoutKey)
	if layout.LayoutKey == "" {
		if layout.Mode == "" {
			layout.Mode = "grid"
		}
		layout.LayoutKey = fmt.Sprintf("layout-%s-%d", layout.Mode, time.Now().UnixMilli())
	}
	if layout.Mode == "" {
		layout.Mode = "grid"
	}
	if layout.Title == "" {
		layout.Title = layout.LayoutKey
	}
	if layout.ConfigJSON == nil {
		layout.ConfigJSON = map[string]any{}
	}
	layout.UpdatedAt = time.Now().UTC()

	m.mu.Lock()
	if existing, ok := m.layouts[layout.LayoutKey]; ok {
		layout.ID = existing.ID
	} else {
		m.nextLayoutID++
		layout.ID = m.nextLayoutID
	}
	m.layouts[layout.LayoutKey] = layout
	m.mu.Unlock()

	if m.IsDBConnected() {
		cfgBytes, _ := json.Marshal(layout.ConfigJSON)
		_, _ = m.pg.Exec(ctx, `
			INSERT INTO ui_layouts (layout_key, mode, title, config_json, updated_at)
			VALUES ($1, $2, $3, $4::jsonb, $5)
			ON CONFLICT (layout_key) DO UPDATE SET
				mode = EXCLUDED.mode,
				title = EXCLUDED.title,
				config_json = EXCLUDED.config_json,
				updated_at = EXCLUDED.updated_at
		`, layout.LayoutKey, layout.Mode, layout.Title, string(cfgBytes), layout.UpdatedAt)
	}
	return layout, nil
}

// --- No-Code Query & Same-Criteria UTF-8 BOM CSV/Excel Export ---

// ExecuteQuery runs RBAC-isolated filtering, sorting, pagination, and aggregations across telemetry/no-code tables.
func (m *Manager) ExecuteQuery(ctx context.Context, account string, req QueryRequest) (QueryResponse, error) {
	allowedGrp := m.hub.AllowedSiteGroup(account)
	tableName := strings.ToLower(strings.TrimSpace(req.TableName))
	if tableName == "" {
		tableName = "telemetry_records"
	}
	if err := ValidateSQLIdentifier(tableName); err != nil {
		return QueryResponse{}, err
	}

	limit := req.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 50000 {
		limit = 50000
	}
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}

	tblMeta := m.getTable(tableName)
	cols := tblMeta.Columns

	var startTS, endTS time.Time
	if strings.TrimSpace(req.StartTime) != "" {
		startTS, _ = parseFlexibleTime(req.StartTime)
	}
	if strings.TrimSpace(req.EndTime) != "" {
		endTS, _ = parseFlexibleTime(req.EndTime)
	}
	devFilter := strings.ToUpper(strings.TrimSpace(req.DeviceAddr))
	if u16, err := protocol.ParseDeviceAddrUint16(devFilter); err == nil && devFilter != "" && len(devFilter) <= 6 {
		devFilter = protocol.FormatDeviceAddr(u16)
	}
	kw := strings.ToLower(strings.TrimSpace(req.Keyword))

	// Gather matching rows (preferring PostgreSQL when connected and rows exist, merged/backed by in-memory recent telemetry)
	allMatching := m.queryMatchingRows(ctx, tableName, allowedGrp, req.ProjectID, req.SiteID, devFilter, startTS, endTS, kw, req.AlarmOnly)

	// Sort
	asc := strings.EqualFold(strings.TrimSpace(req.SortDir), "asc")
	sortBy := strings.TrimSpace(req.SortBy)
	sort.Slice(allMatching, func(i, j int) bool {
		if sortBy != "" && sortBy != "recorded_at" && sortBy != "recordedAt" {
			vi, oki := numFromMap(allMatching[i], sortBy)
			vj, okj := numFromMap(allMatching[j], sortBy)
			if oki && okj && vi != vj {
				if asc {
					return vi < vj
				}
				return vi > vj
			}
		}
		ti, _ := allMatching[i]["recordedAt"].(string)
		tj, _ := allMatching[j]["recordedAt"].(string)
		if asc {
			return ti < tj
		}
		return ti > tj
	})

	// Compute aggregations over ALL matching rows (exact same filter criteria!)
	agg := computeAggregations(allMatching, cols)

	total := len(allMatching)
	var page []map[string]any
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		page = allMatching[offset:end]
	} else {
		page = []map[string]any{}
	}

	return QueryResponse{
		OK:               true,
		Account:          account,
		AllowedSiteGroup: allowedGrp,
		TableName:        tableName,
		Columns:          cols,
		Items:            page,
		Rows:             page,
		Total:            total,
		Aggregations:     agg,
	}, nil
}

// ExportCSV generates a UTF-8 BOM (.csv) download using the exact same filter + RBAC criteria as ExecuteQuery.
func (m *Manager) ExportCSV(ctx context.Context, account string, req QueryRequest) ([]byte, string, error) {
	exportReq := req
	if exportReq.Limit <= 0 || exportReq.Limit > 50000 {
		exportReq.Limit = 50000
	}
	exportReq.Offset = 0

	qRes, err := m.ExecuteQuery(ctx, account, exportReq)
	if err != nil {
		return nil, "", err
	}

	var buf bytes.Buffer
	// UTF-8 BOM so Microsoft Excel on Windows displays Chinese column names and units cleanly!
	buf.Write([]byte{0xEF, 0xBB, 0xBF})

	cw := csv.NewWriter(&buf)

	type exportCol struct {
		key    string
		header string
	}
	fixedCols := []exportCol{
		{key: "recordedAt", header: "采集时间 (recorded_at)"},
		{key: "deviceAddr", header: "终端地址 (device_addr)"},
		{key: "terminalName", header: "终端名称 (terminal_name)"},
		{key: "siteName", header: "所属站点 (site_name)"},
		{key: "siteGroup", header: "站点分组 (site_group)"},
	}
	for _, c := range qRes.Columns {
		hdr := c.DisplayName
		if hdr == "" {
			hdr = c.ColKey
		}
		if c.Unit != "" {
			hdr = fmt.Sprintf("%s [%s] (%s)", hdr, c.Unit, c.ColKey)
		} else {
			hdr = fmt.Sprintf("%s (%s)", hdr, c.ColKey)
		}
		fixedCols = append(fixedCols, exportCol{key: c.ColKey, header: hdr})
	}
	fixedCols = append(fixedCols, exportCol{key: "triggerReason", header: "入库触发策略 (trigger_reason)"})

	headers := make([]string, len(fixedCols))
	for i, fc := range fixedCols {
		headers[i] = fc.header
	}
	_ = cw.Write(headers)

	for _, row := range qRes.Items {
		record := make([]string, len(fixedCols))
		for i, fc := range fixedCols {
			val, exists := row[fc.key]
			if !exists {
				// Check camelCase / snake_case alias
				val = row[snakeToCamel(fc.key)]
			}
			record[i] = formatCSVCell(val)
		}
		_ = cw.Write(record)
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return nil, "", err
	}

	filename := fmt.Sprintf("iot_export_%s_%s.csv", qRes.TableName, time.Now().UTC().Format("20060102_150405"))
	return buf.Bytes(), filename, nil
}

// --- Internal Policy Evaluation, PostgreSQL Sync & Batch Persistence ---

// DefaultStoragePolicy returns V1.2's default 15s periodic + immediate alarm + 180-day retention + local WAL policy.
func DefaultStoragePolicy() StoragePolicy {
	return StoragePolicy{
		Mode:                  PolicyPeriodic,
		IntervalSec:           15,
		DefaultDeltaThreshold: 0.5,
		DeltaThresholds: map[string]float64{
			"temperature": 0.5,
			"pressure":    0.05,
			"flow_rate":   2.0,
			"voltage":     0.5,
		},
		AlarmImmediate:     true,
		HighFreqIntervalMs: 1000,
		RetentionDays:      180,
		WALEnabled:         true,
	}
}

func normalizePolicy(p StoragePolicy) StoragePolicy {
	switch p.Mode {
	case PolicyPeriodic, PolicyOnChange, PolicyOnAlarm, PolicyHighFreq:
	default:
		p.Mode = PolicyPeriodic
	}
	if p.IntervalSec <= 0 {
		p.IntervalSec = 15
	}
	if p.DefaultDeltaThreshold <= 0 {
		p.DefaultDeltaThreshold = 0.5
	}
	if p.DeltaThresholds == nil {
		p.DeltaThresholds = map[string]float64{}
	}
	if p.RetentionDays <= 0 {
		p.RetentionDays = 180
	}
	return p
}

func (m *Manager) evaluatePolicy(tableName string, deviceAddr string, policy StoragePolicy, vals map[string]float64, now time.Time) (bool, string) {
	key := tableName + "#" + deviceAddr
	alarmCode := int(vals["alarm_code"])

	m.policyMu.Lock()
	defer m.policyMu.Unlock()

	st, exists := m.policyTracker[key]
	if !exists {
		st = &policyTrackerState{
			lastValues: make(map[string]float64, len(vals)),
		}
		m.policyTracker[key] = st
	}

	recordSave := func(reason string) (bool, string) {
		st.lastSavedAt = now
		st.lastAlarmCode = alarmCode
		for k, v := range vals {
			st.lastValues[k] = v
		}
		return true, reason
	}

	// Immediate alarm trigger when alarm_code transitions to active non-zero code
	if (policy.AlarmImmediate || policy.Mode == PolicyOnAlarm) && alarmCode > 0 && alarmCode != st.lastAlarmCode {
		return recordSave("alarm")
	}

	switch policy.Mode {
	case PolicyHighFreq:
		if policy.HighFreqIntervalMs > 0 && !st.lastSavedAt.IsZero() {
			if now.Sub(st.lastSavedAt) < time.Duration(policy.HighFreqIntervalMs)*time.Millisecond {
				return false, ""
			}
		}
		return recordSave("high_freq")

	case PolicyOnAlarm:
		if alarmCode > 0 {
			return recordSave("on_alarm")
		}
		return false, ""

	case PolicyOnChange:
		if st.lastSavedAt.IsZero() {
			return recordSave("initial")
		}
		for k, v := range vals {
			if k == "lon" || k == "lat" {
				continue
			}
			prev, had := st.lastValues[k]
			if !had {
				return recordSave("on_change")
			}
			thresh := policy.DefaultDeltaThreshold
			if custom, ok := policy.DeltaThresholds[k]; ok && custom > 0 {
				thresh = custom
			}
			if math.Abs(v-prev) >= thresh {
				return recordSave("on_change")
			}
		}
		// Heartbeat safety write every 5 minutes even when flatlined
		if now.Sub(st.lastSavedAt) >= 300*time.Second {
			return recordSave("heartbeat")
		}
		return false, ""

	case PolicyPeriodic:
		fallthrough
	default:
		interval := time.Duration(policy.IntervalSec) * time.Second
		if interval <= 0 {
			interval = 15 * time.Second
		}
		if st.lastSavedAt.IsZero() || now.Sub(st.lastSavedAt) >= interval {
			return recordSave("periodic")
		}
		return false, ""
	}
}

func buildTelemetryRow(tableName string, frame *protocol.DecodedFrame, snap snapshot.TerminalSnapshot, vals map[string]float64, reason string, now time.Time) TelemetryRow {
	metrics := make(map[string]any, len(vals))
	for k, v := range vals {
		metrics[k] = v
	}
	row := TelemetryRow{
		TableName:     tableName,
		RecordedAt:    now,
		DeviceAddr:    snap.DeviceAddr,
		TerminalID:    snap.ID,
		TerminalName:  snap.Name,
		ProjectID:     snap.ProjectID,
		SiteID:        snap.SiteID,
		SiteName:      snap.SiteName,
		SiteGroup:     snap.SiteGroup,
		CmdHex:        frame.CmdHex,
		SeqID:         frame.SeqID,
		Metrics:       metrics,
		TriggerReason: reason,
	}
	if v, ok := vals["temperature"]; ok {
		cp := v
		row.Temperature = &cp
	}
	if v, ok := vals["pressure"]; ok {
		cp := v
		row.Pressure = &cp
	}
	if v, ok := vals["flow_rate"]; ok {
		cp := v
		row.FlowRate = &cp
	}
	if v, ok := vals["voltage"]; ok {
		cp := v
		row.Voltage = &cp
	}
	if v, ok := vals["pump_running"]; ok {
		b := v >= 0.5
		row.PumpRunning = &b
		metrics["pump_running"] = b
	}
	if v, ok := vals["alarm_code"]; ok {
		ac := int(v)
		row.AlarmCode = &ac
		metrics["alarm_code"] = ac
	}
	if snap.Lon != 0 || snap.Lat != 0 {
		lon := snap.Lon
		lat := snap.Lat
		row.Lon = &lon
		row.Lat = &lat
		metrics["lon"] = lon
		metrics["lat"] = lat
	}
	return row
}

func (m *Manager) appendTelemetryMemory(row *TelemetryRow) {
	m.mu.Lock()
	m.nextTelemetryID++
	row.ID = m.nextTelemetryID
	m.telemetryHistory = append(m.telemetryHistory, *row)
	if len(m.telemetryHistory) > m.maxTelemetryCache {
		m.telemetryHistory = m.telemetryHistory[len(m.telemetryHistory)-m.maxTelemetryCache:]
	}
	m.mu.Unlock()
}

func (m *Manager) runBatchWorker(ctx context.Context) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	batch := make([]WALRecord, 0, 64)
	runtimeUpdates := make(map[string]terminalRuntimeUpdate, 64)

	flush := func() {
		if len(runtimeUpdates) > 0 && m.pg.Enabled() && m.IsDBConnected() {
			for _, u := range runtimeUpdates {
				pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				st := u.onlineStatus
				if st == "" {
					st = "online"
				}
				if u.hasGPS {
					_, _ = m.pg.Exec(pCtx, `
						UPDATE terminals
						SET lon = CASE WHEN manual_coord_override THEN lon ELSE $1 END,
						    lat = CASE WHEN manual_coord_override THEN lat ELSE $2 END,
						    coord_system = 'WGS84',
						    location_updated_at = CASE WHEN manual_coord_override THEN location_updated_at ELSE $3 END,
						    online_status = $6,
						    last_seen_at = $3,
						    latest_metrics = $4::jsonb,
						    updated_at = $3
						WHERE device_addr = $5
					`, u.lon, u.lat, u.seenAt, string(u.latestMetricsJSON), u.deviceAddr, st)
				} else {
					_, _ = m.pg.Exec(pCtx, `
						UPDATE terminals
						SET online_status = $4,
						    last_seen_at = $1,
						    latest_metrics = $2::jsonb,
						    updated_at = $1
						WHERE device_addr = $3
					`, u.seenAt, string(u.latestMetricsJSON), u.deviceAddr, st)
				}
				cancel()
			}
		}
		for k := range runtimeUpdates {
			delete(runtimeUpdates, k)
		}

		if len(batch) == 0 {
			return
		}
		for _, rec := range batch {
			if !m.pg.Enabled() {
				// Standalone mode without Postgres configured: only buffer to WAL when explicitly testing DB outage
				continue
			}
			if !m.IsDBConnected() {
				_ = m.wal.Append(rec)
				continue
			}
			if err := m.persistWALRecordToPG(ctx, rec); err != nil {
				m.dbConnected.Store(false)
				_ = m.wal.Append(rec)
			}
		}
		batch = batch[:0]
	}

	for {
		select {
		case <-ctx.Done():
			flush()
			return
		case u := <-m.terminalStateCh:
			runtimeUpdates[u.deviceAddr] = u
		case rec := <-m.writeCh:
			batch = append(batch, rec)
			if len(batch) >= 64 {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

func (m *Manager) runDBWatchdog(ctx context.Context) {
	if !m.pg.Enabled() {
		return
	}
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()

	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ticks++
			pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			err := m.pg.Ping(pCtx)
			cancel()
			if err != nil {
				m.dbConnected.Store(false)
				continue
			}
			wasOffline := !m.dbConnected.Swap(true)
			if wasOffline {
				_ = m.syncFromPostgres(ctx)
			} else if ticks%3 == 0 {
				// Periodic lightweight schema sync in case NocoBase updated metadata without trigger
				sCtx, sc := context.WithTimeout(ctx, 3*time.Second)
				_ = m.syncNoCodeMetadataFromPG(sCtx)
				sc()
			}
			if m.wal.Count() > 0 {
				m.replayWAL(ctx)
			}
		}
	}
}

func (m *Manager) replayWAL(ctx context.Context) {
	if !m.pg.Enabled() || !m.IsDBConnected() || m.wal.Count() == 0 {
		return
	}
	_, _, err := m.wal.Replay(func(rec WALRecord) error {
		return m.persistWALRecordToPG(ctx, rec)
	})
	if err != nil {
		m.dbConnected.Store(false)
	}
}

func (m *Manager) persistWALRecordToPG(ctx context.Context, rec WALRecord) error {
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	switch rec.Kind {
	case "telemetry":
		if rec.Telemetry == nil {
			return nil
		}
		return m.insertTelemetryPG(pCtx, *rec.Telemetry)

	case "command_log":
		if rec.CommandLog == nil {
			return nil
		}
		cl := rec.CommandLog
		payloadBytes, _ := json.Marshal(cl.PayloadJSON)
		_, err := m.pg.Exec(pCtx, `
			INSERT INTO command_logs (command_uid, device_addr, protocol_version, cmd_hex, seq_id, action_label, payload_json, raw_hex, receipt_status, receipt_label, retry_count, issued_by, issued_at, confirmed_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, $9, $10, $11, $12, $13, $14)
			ON CONFLICT (command_uid) DO UPDATE SET
				receipt_status = EXCLUDED.receipt_status,
				receipt_label = EXCLUDED.receipt_label,
				retry_count = EXCLUDED.retry_count,
				confirmed_at = EXCLUDED.confirmed_at
		`, cl.CommandUID, cl.DeviceAddr, cl.ProtocolVersion, cl.CmdHex, int(cl.SeqID), cl.ActionLabel, string(payloadBytes), cl.RawHex, cl.ReceiptStatus, cl.ReceiptLabel, cl.RetryCount, cl.IssuedBy, cl.IssuedAt, cl.ConfirmedAt)
		return err

	case "anomaly":
		if rec.Anomaly == nil {
			return nil
		}
		a := rec.Anomaly
		tr := "tcp"
		if strings.EqualFold(a.Transport, "udp") {
			tr = "udp"
		}
		_, err := m.pg.Exec(pCtx, `
			INSERT INTO frame_anomaly_logs (occurred_at, source_addr, transport, reason, raw_hex)
			VALUES ($1, $2, $3, $4, $5)
		`, a.OccurredAt, a.SourceAddr, tr, a.Reason, a.RawHex)
		return err
	}
	return nil
}

func (m *Manager) insertTelemetryPG(ctx context.Context, row TelemetryRow) error {
	tbl := row.TableName
	if tbl == "" {
		tbl = "telemetry_records"
	}
	if err := ValidateSQLIdentifier(tbl); err != nil {
		return nil
	}
	metricsBytes, _ := json.Marshal(row.Metrics)

	if tbl == "telemetry_records" {
		// Check for any dynamically added user columns on telemetry_records
		extraCols, extraArgs := m.collectExtraColumnValues(tbl, row.Metrics, map[string]bool{
			"temperature": true, "pressure": true, "flow_rate": true, "voltage": true,
			"pump_running": true, "alarm_code": true, "lon": true, "lat": true,
		})

		colNames := []string{
			"recorded_at", "device_addr", "terminal_id", "site_id", "cmd_hex", "seq_id",
			"temperature", "pressure", "flow_rate", "voltage", "pump_running", "alarm_code",
			"lon", "lat", "metrics", "trigger_reason",
		}
		args := []any{
			row.RecordedAt, row.DeviceAddr, nullZeroID(row.TerminalID), nullZeroID(row.SiteID),
			row.CmdHex, int(row.SeqID), row.Temperature, row.Pressure, row.FlowRate, row.Voltage,
			row.PumpRunning, row.AlarmCode, row.Lon, row.Lat, string(metricsBytes), row.TriggerReason,
		}
		colNames = append(colNames, extraCols...)
		args = append(args, extraArgs...)

		sqlStr := buildInsertSQL(tbl, colNames, 14) // index 14 is metrics::jsonb
		_, err := m.pg.Exec(ctx, sqlStr, args...)
		if err != nil && len(extraCols) > 0 {
			// Fallback to core columns + metrics JSONB if physical column migration is still in flight
			baseSQL := buildInsertSQL(tbl, colNames[:16], 14)
			_, err = m.pg.Exec(ctx, baseSQL, args[:16]...)
		}
		return err
	}

	// Custom No-Code Business Table (aligned 1:1 with nocode_create_business_table in 03_nocode_bridge.sql)
	extraCols, extraArgs := m.collectExtraColumnValues(tbl, row.Metrics, map[string]bool{})
	colNames := []string{
		"recorded_at", "device_addr", "terminal_id", "site_id", "metrics", "trigger_reason",
	}
	args := []any{
		row.RecordedAt, row.DeviceAddr, nullZeroID(row.TerminalID), nullZeroID(row.SiteID),
		string(metricsBytes), row.TriggerReason,
	}
	colNames = append(colNames, extraCols...)
	args = append(args, extraArgs...)

	sqlStr := buildInsertSQL(tbl, colNames, 4) // index 4 is metrics::jsonb
	_, err := m.pg.Exec(ctx, sqlStr, args...)
	if err != nil && len(extraCols) > 0 {
		baseSQL := buildInsertSQL(tbl, colNames[:6], 4)
		_, err = m.pg.Exec(ctx, baseSQL, args[:6]...)
	}
	return err
}

func (m *Manager) collectExtraColumnValues(tableName string, metrics map[string]any, skip map[string]bool) ([]string, []any) {
	m.mu.RLock()
	tbl, ok := m.tables[tableName]
	m.mu.RUnlock()
	if !ok || len(metrics) == 0 {
		return nil, nil
	}
	var cols []string
	var vals []any
	for _, c := range tbl.Columns {
		if skip[c.ColKey] {
			continue
		}
		if ValidateSQLIdentifier(c.ColKey) != nil {
			continue
		}
		if v, exists := metrics[c.ColKey]; exists && v != nil {
			cols = append(cols, c.ColKey)
			vals = append(vals, v)
		}
	}
	return cols, vals
}

func buildInsertSQL(tableName string, cols []string, jsonbIdx int) string {
	placeholders := make([]string, len(cols))
	for i := range cols {
		if i == jsonbIdx {
			placeholders[i] = fmt.Sprintf("$%d::jsonb", i+1)
		} else {
			placeholders[i] = fmt.Sprintf("$%d", i+1)
		}
	}
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		tableName, strings.Join(cols, ", "), strings.Join(placeholders, ", "))
}

func (m *Manager) queryMatchingRows(
	ctx context.Context,
	tableName string,
	allowedGrp string,
	projectID int64,
	siteID int64,
	devFilter string,
	startTS time.Time,
	endTS time.Time,
	kw string,
	alarmOnly bool,
) []map[string]any {
	// If PostgreSQL is connected, query committed historical rows from PostgreSQL first.
	if m.IsDBConnected() {
		if pgRows, err := m.queryPostgresRows(ctx, tableName, allowedGrp, projectID, siteID, devFilter, startTS, endTS, kw, alarmOnly); err == nil && len(pgRows) > 0 {
			return pgRows
		}
	}

	// Fallback / live in-memory telemetry cache
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]map[string]any, 0, 128)
	for i := len(m.telemetryHistory) - 1; i >= 0; i-- {
		r := m.telemetryHistory[i]
		if r.TableName != tableName {
			continue
		}
		grp := r.SiteGroup
		if grp == "" {
			grp = m.sites[r.SiteID].SiteGroup
		}
		if allowedGrp != snapshot.SiteGroupAll && !strings.EqualFold(grp, allowedGrp) {
			continue
		}
		if projectID > 0 && r.ProjectID != projectID && m.sites[r.SiteID].ProjectID != projectID {
			continue
		}
		if siteID > 0 && r.SiteID != siteID {
			continue
		}
		if devFilter != "" && !strings.EqualFold(r.DeviceAddr, devFilter) {
			continue
		}
		if !startTS.IsZero() && r.RecordedAt.Before(startTS) {
			continue
		}
		if !endTS.IsZero() && r.RecordedAt.After(endTS) {
			continue
		}
		if alarmOnly && (r.AlarmCode == nil || *r.AlarmCode == 0) {
			continue
		}
		item := telemetryRowToMap(r)
		if kw != "" && !rowMatchesKeyword(item, kw) {
			continue
		}
		out = append(out, item)
	}
	return out
}

func (m *Manager) queryPostgresRows(
	ctx context.Context,
	tableName string,
	allowedGrp string,
	projectID int64,
	siteID int64,
	devFilter string,
	startTS time.Time,
	endTS time.Time,
	kw string,
	alarmOnly bool,
) ([]map[string]any, error) {
	var conds []string
	var args []any
	nextArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	if allowedGrp != snapshot.SiteGroupAll {
		conds = append(conds, fmt.Sprintf("s.site_group = %s", nextArg(allowedGrp)))
	}
	if projectID > 0 {
		conds = append(conds, fmt.Sprintf("s.project_id = %s", nextArg(projectID)))
	}
	if siteID > 0 {
		conds = append(conds, fmt.Sprintf("tr.site_id = %s", nextArg(siteID)))
	}
	if devFilter != "" {
		conds = append(conds, fmt.Sprintf("UPPER(tr.device_addr) = %s", nextArg(devFilter)))
	}
	if !startTS.IsZero() {
		conds = append(conds, fmt.Sprintf("tr.recorded_at >= %s", nextArg(startTS)))
	}
	if !endTS.IsZero() {
		conds = append(conds, fmt.Sprintf("tr.recorded_at <= %s", nextArg(endTS)))
	}
	if alarmOnly {
		conds = append(conds, "COALESCE((tr.metrics->>'alarm_code')::int, 0) > 0")
	}

	whereClause := ""
	if len(conds) > 0 {
		whereClause = "WHERE " + strings.Join(conds, " AND ")
	}

	qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	sqlStr := fmt.Sprintf(`
		SELECT tr.*, COALESCE(tm.name, tr.device_addr) AS _terminal_name,
		       COALESCE(s.name, '') AS _site_name, COALESCE(s.site_group, '') AS _site_group,
		       COALESCE(s.project_id, 0) AS _project_id
		FROM %s tr
		LEFT JOIN terminals tm ON tm.device_addr = tr.device_addr
		LEFT JOIN sites s ON s.id = COALESCE(tr.site_id, tm.site_id)
		%s
		ORDER BY tr.recorded_at DESC
		LIMIT 10000
	`, tableName, whereClause)

	rows, err := m.pg.Query(qCtx, sqlStr, args...)
	if err != nil {
		return nil, err
	}

	out := make([]map[string]any, 0, len(rows.Rows))
	for _, mr := range rows.MapRows() {
		item := make(map[string]any, len(mr)+8)
		if metricsStr := derefStr(mr["metrics"]); metricsStr != "" {
			var mMap map[string]any
			if json.Unmarshal([]byte(metricsStr), &mMap) == nil {
				for k, v := range mMap {
					item[k] = v
				}
			}
		}
		for col, valPtr := range mr {
			if valPtr == nil {
				continue
			}
			val := *valPtr
			switch col {
			case "id":
				item["id"], _ = strconv.ParseInt(val, 10, 64)
			case "recorded_at":
				if ts, err := parseFlexibleTime(val); err == nil {
					item["recordedAt"] = ts.UTC().Format(time.RFC3339)
					item["recorded_at"] = item["recordedAt"]
				} else {
					item["recordedAt"] = val
				}
			case "device_addr":
				item["deviceAddr"] = val
				item["device_addr"] = val
			case "_terminal_name":
				item["terminalName"] = val
			case "_site_name":
				item["siteName"] = val
			case "_site_group":
				item["siteGroup"] = val
			case "_project_id":
				item["projectId"], _ = strconv.ParseInt(val, 10, 64)
			case "site_id":
				item["siteId"], _ = strconv.ParseInt(val, 10, 64)
			case "terminal_id":
				item["terminalId"], _ = strconv.ParseInt(val, 10, 64)
			case "cmd_hex":
				item["cmdHex"] = val
			case "seq_id":
				item["seqId"], _ = strconv.Atoi(val)
			case "trigger_reason":
				item["triggerReason"] = val
				item["trigger_reason"] = val
			case "pump_running":
				b := val == "t" || strings.EqualFold(val, "true") || val == "1"
				item["pump_running"] = b
				item["pumpRunning"] = b
			case "metrics":
				// already unpacked above
			default:
				if f, fErr := strconv.ParseFloat(val, 64); fErr == nil {
					item[col] = f
					item[snakeToCamel(col)] = f
				} else {
					item[col] = val
				}
			}
		}
		if kw != "" && !rowMatchesKeyword(item, kw) {
			continue
		}
		out = append(out, item)
	}
	return out, nil
}

func (m *Manager) syncFromPostgres(ctx context.Context) error {
	sCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	// 1. Site permissions
	if pRows, err := m.pg.Query(sCtx, `SELECT account, allowed_site_group FROM site_permissions`); err == nil {
		perms := make(map[string]string)
		for _, r := range pRows.MapRows() {
			acct := derefStr(r["account"])
			grp := derefStr(r["allowed_site_group"])
			if acct != "" && grp != "" {
				perms[acct] = grp
			}
		}
		if len(perms) > 0 {
			m.hub.SetAccountPermissions(perms)
		}
	}

	// 2. Protocol templates
	if tRows, err := m.pg.Query(sCtx, `SELECT id, name, version_type, header_hex, tail_hex, endianness, checksum_algo, commands, is_active, updated_at FROM protocol_templates ORDER BY id`); err == nil && len(tRows.Rows) > 0 {
		var tpls []protocol.ProtocolTemplate
		for _, r := range tRows.MapRows() {
			cmds, _ := protocol.ParseCommandsJSON([]byte(derefStr(r["commands"])))
			ts, _ := parseFlexibleTime(derefStr(r["updated_at"]))
			tpls = append(tpls, protocol.ProtocolTemplate{
				ID:           derefStr(r["id"]),
				Name:         derefStr(r["name"]),
				VersionType:  derefStr(r["version_type"]),
				HeaderHex:    derefStr(r["header_hex"]),
				TailHex:      derefStr(r["tail_hex"]),
				Endianness:   derefStr(r["endianness"]),
				ChecksumAlgo: derefStr(r["checksum_algo"]),
				Commands:     cmds,
				IsActive:     derefBool(r["is_active"], true),
				UpdatedAt:    ts,
			})
		}
		m.registry.ReplaceAll(tpls)
	}

	// 3. Projects, Sites, Terminals, Maintenance Records
	m.mu.Lock()
	if prjRows, err := m.pg.Query(sCtx, `SELECT id, code, name, region, owner_org, remark, created_at, updated_at FROM projects ORDER BY id`); err == nil && len(prjRows.Rows) > 0 {
		m.projects = make(map[int64]Project)
		for _, r := range prjRows.MapRows() {
			id := derefInt64(r["id"])
			ca, _ := parseFlexibleTime(derefStr(r["created_at"]))
			ua, _ := parseFlexibleTime(derefStr(r["updated_at"]))
			m.projects[id] = Project{
				ID: id, Code: derefStr(r["code"]), Name: derefStr(r["name"]),
				Region: derefStr(r["region"]), OwnerOrg: derefStr(r["owner_org"]),
				Remark: derefStr(r["remark"]), CreatedAt: ca, UpdatedAt: ua,
			}
			if id > m.nextProjectID {
				m.nextProjectID = id
			}
		}
	}

	if siteRows, err := m.pg.Query(sCtx, `SELECT id, project_id, code, name, address, site_group, contact_person, created_at, updated_at FROM sites ORDER BY id`); err == nil && len(siteRows.Rows) > 0 {
		m.sites = make(map[int64]Site)
		for _, r := range siteRows.MapRows() {
			id := derefInt64(r["id"])
			pid := derefInt64(r["project_id"])
			ca, _ := parseFlexibleTime(derefStr(r["created_at"]))
			ua, _ := parseFlexibleTime(derefStr(r["updated_at"]))
			m.sites[id] = Site{
				ID: id, ProjectID: pid, ProjectName: m.projects[pid].Name,
				Code: derefStr(r["code"]), Name: derefStr(r["name"]),
				Address: derefStr(r["address"]), SiteGroup: derefStr(r["site_group"]),
				ContactPerson: derefStr(r["contact_person"]), CreatedAt: ca, UpdatedAt: ua,
			}
			if id > m.nextSiteID {
				m.nextSiteID = id
			}
		}
	}

	if termRows, err := m.pg.Query(sCtx, `SELECT id, device_addr, name, project_id, site_id, protocol_version, template_id, lon, lat, coord_system, manual_coord_override, location_updated_at, online_status, last_seen_at, latest_metrics, firmware_ver, remark, created_at, updated_at FROM terminals ORDER BY id`); err == nil && len(termRows.Rows) > 0 {
		m.terminals = make(map[int64]TerminalLedger)
		m.terminalIDByAddr = make(map[string]int64)
		for _, r := range termRows.MapRows() {
			id := derefInt64(r["id"])
			pid := derefInt64(r["project_id"])
			sid := derefInt64(r["site_id"])
			addr := strings.ToUpper(strings.TrimSpace(derefStr(r["device_addr"])))
			if u16, err := protocol.ParseDeviceAddrUint16(addr); err == nil && len(addr) <= 6 {
				addr = protocol.FormatDeviceAddr(u16)
			}
			var locAt, seenAt *time.Time
			if ts, err := parseFlexibleTime(derefStr(r["location_updated_at"])); err == nil && !ts.IsZero() {
				locAt = &ts
			}
			if ts, err := parseFlexibleTime(derefStr(r["last_seen_at"])); err == nil && !ts.IsZero() {
				seenAt = &ts
			}
			metrics := map[string]any{}
			if ms := derefStr(r["latest_metrics"]); ms != "" {
				_ = json.Unmarshal([]byte(ms), &metrics)
			}
			ca, _ := parseFlexibleTime(derefStr(r["created_at"]))
			ua, _ := parseFlexibleTime(derefStr(r["updated_at"]))
			site := m.sites[sid]
			m.terminals[id] = TerminalLedger{
				ID: id, DeviceAddr: addr, Name: derefStr(r["name"]),
				ProjectID: pid, ProjectName: m.projects[pid].Name,
				SiteID: sid, SiteName: site.Name, SiteGroup: site.SiteGroup,
				ProtocolVersion: derefStr(r["protocol_version"]), TemplateID: derefStr(r["template_id"]),
				Lon: derefFloat(r["lon"]), Lat: derefFloat(r["lat"]),
				CoordSystem: derefStrDefault(r["coord_system"], "WGS84"),
				ManualCoordOverride: derefBool(r["manual_coord_override"], false),
				LocationUpdatedAt: locAt, OnlineStatus: derefStrDefault(r["online_status"], "offline"),
				LastSeenAt: seenAt, LatestMetrics: metrics,
				FirmwareVer: derefStr(r["firmware_ver"]), Remark: derefStr(r["remark"]),
				CreatedAt: ca, UpdatedAt: ua,
			}
			m.terminalIDByAddr[addr] = id
			if id > m.nextTerminalID {
				m.nextTerminalID = id
			}
		}
	}

	if maintRows, err := m.pg.Query(sCtx, `SELECT id, terminal_id, site_id, maintainer, record_type, summary, handled_at, created_at FROM maintenance_records ORDER BY id`); err == nil && len(maintRows.Rows) > 0 {
		m.maintenanceRecords = make(map[int64]MaintenanceRecord)
		for _, r := range maintRows.MapRows() {
			id := derefInt64(r["id"])
			tid := derefInt64(r["terminal_id"])
			sid := derefInt64(r["site_id"])
			ha, _ := parseFlexibleTime(derefStr(r["handled_at"]))
			ca, _ := parseFlexibleTime(derefStr(r["created_at"]))
			m.maintenanceRecords[id] = MaintenanceRecord{
				ID: id, TerminalID: tid, SiteID: sid,
				Maintainer: derefStr(r["maintainer"]), RecordType: derefStr(r["record_type"]),
				Summary: derefStr(r["summary"]), HandledAt: ha, CreatedAt: ca,
			}
			if id > m.nextMaintID {
				m.nextMaintID = id
			}
		}
	}

	if layRows, err := m.pg.Query(sCtx, `SELECT id, layout_key, mode, title, config_json, updated_at FROM ui_layouts ORDER BY id`); err == nil && len(layRows.Rows) > 0 {
		for _, r := range layRows.MapRows() {
			id := derefInt64(r["id"])
			key := derefStr(r["layout_key"])
			cfg := map[string]any{}
			if cs := derefStr(r["config_json"]); cs != "" {
				_ = json.Unmarshal([]byte(cs), &cfg)
			}
			ua, _ := parseFlexibleTime(derefStr(r["updated_at"]))
			m.layouts[key] = UILayout{
				ID: id, LayoutKey: key, Mode: derefStr(r["mode"]),
				Title: derefStr(r["title"]), ConfigJSON: cfg, UpdatedAt: ua,
			}
			if id > m.nextLayoutID {
				m.nextLayoutID = id
			}
		}
	}
	receiptsEng := m.receipts
	m.mu.Unlock()

	_ = m.syncNoCodeMetadataFromPG(sCtx)
	m.syncHubTerminals()

	if receiptsEng != nil {
		if cRows, err := m.pg.Query(sCtx, `SELECT id, command_uid, device_addr, protocol_version, cmd_hex, seq_id, action_label, payload_json, raw_hex, receipt_status, receipt_label, retry_count, issued_by, issued_at, confirmed_at FROM command_logs ORDER BY id ASC LIMIT 500`); err == nil && len(cRows.Rows) > 0 {
			var logs []receipt.CommandLog
			for _, r := range cRows.MapRows() {
				ia, _ := parseFlexibleTime(derefStr(r["issued_at"]))
				var caPtr *time.Time
				if ca, err := parseFlexibleTime(derefStr(r["confirmed_at"])); err == nil && !ca.IsZero() {
					caPtr = &ca
				}
				pm := map[string]any{}
				if ps := derefStr(r["payload_json"]); ps != "" {
					_ = json.Unmarshal([]byte(ps), &pm)
				}
				logs = append(logs, receipt.CommandLog{
					ID:              derefInt64(r["id"]),
					CommandUID:      derefStr(r["command_uid"]),
					DeviceAddr:      derefStr(r["device_addr"]),
					ProtocolVersion: derefStr(r["protocol_version"]),
					CmdHex:          derefStr(r["cmd_hex"]),
					SeqID:           uint16(derefInt64(r["seq_id"])),
					ActionLabel:     derefStr(r["action_label"]),
					PayloadJSON:     pm,
					RawHex:          derefStr(r["raw_hex"]),
					ReceiptStatus:   derefStr(r["receipt_status"]),
					ReceiptLabel:    derefStr(r["receipt_label"]),
					RetryCount:      int(derefInt64(r["retry_count"])),
					IssuedBy:        derefStr(r["issued_by"]),
					IssuedAt:        ia,
					ConfirmedAt:     caPtr,
				})
			}
			receiptsEng.SeedLogs(logs)
		}
	}

	return nil
}

func (m *Manager) syncNoCodeMetadataFromPG(ctx context.Context) error {
	tRows, err := m.pg.Query(ctx, `SELECT table_name, display_name, is_system, storage_policy, created_at, updated_at FROM nocode_tables ORDER BY table_name`)
	if err != nil || len(tRows.Rows) == 0 {
		return err
	}
	cRows, _ := m.pg.Query(ctx, `SELECT id, table_name, col_key, display_name, data_type, unit, sort_order, updated_at FROM nocode_columns ORDER BY sort_order, id`)
	mRows, _ := m.pg.Query(ctx, `SELECT id, template_id, cmd_hex, field_key, target_table, target_column, sync_to_ledger_gps, updated_at FROM field_mappings ORDER BY id`)

	newTables := make(map[string]NoCodeTable)
	for _, r := range tRows.MapRows() {
		tn := derefStr(r["table_name"])
		pol := DefaultStoragePolicy()
		if ps := derefStr(r["storage_policy"]); ps != "" {
			_ = json.Unmarshal([]byte(ps), &pol)
			pol = normalizePolicy(pol)
		}
		ca, _ := parseFlexibleTime(derefStr(r["created_at"]))
		ua, _ := parseFlexibleTime(derefStr(r["updated_at"]))
		newTables[tn] = NoCodeTable{
			TableName:     tn,
			DisplayName:   derefStr(r["display_name"]),
			IsSystem:      derefBool(r["is_system"], false),
			StoragePolicy: pol,
			Columns:       []NoCodeColumn{},
			CreatedAt:     ca,
			UpdatedAt:     ua,
		}
	}

	var maxColID int64
	for _, r := range cRows.MapRows() {
		id := derefInt64(r["id"])
		if id > maxColID {
			maxColID = id
		}
		tn := derefStr(r["table_name"])
		tbl, ok := newTables[tn]
		if !ok {
			continue
		}
		ua, _ := parseFlexibleTime(derefStr(r["updated_at"]))
		tbl.Columns = append(tbl.Columns, NoCodeColumn{
			ID:          id,
			TableName:   tn,
			ColKey:      derefStr(r["col_key"]),
			DisplayName: derefStr(r["display_name"]),
			DataType:    derefStr(r["data_type"]),
			Unit:        derefStr(r["unit"]),
			SortOrder:   int(derefInt64(r["sort_order"])),
			UpdatedAt:   ua,
		})
		newTables[tn] = tbl
	}

	var newMappings []FieldMapping
	var maxMapID int64
	for _, r := range mRows.MapRows() {
		id := derefInt64(r["id"])
		if id > maxMapID {
			maxMapID = id
		}
		ua, _ := parseFlexibleTime(derefStr(r["updated_at"]))
		newMappings = append(newMappings, FieldMapping{
			ID:              id,
			TemplateID:      derefStr(r["template_id"]),
			CmdHex:          derefStr(r["cmd_hex"]),
			FieldKey:        derefStr(r["field_key"]),
			TargetTable:     derefStr(r["target_table"]),
			TargetColumn:    derefStr(r["target_column"]),
			SyncToLedgerGPS: derefBool(r["sync_to_ledger_gps"], false),
			UpdatedAt:       ua,
		})
	}

	m.mu.Lock()
	m.tables = newTables
	if maxColID > m.nextColumnID {
		m.nextColumnID = maxColID
	}
	if len(newMappings) > 0 {
		m.mappings = newMappings
		if maxMapID > m.nextMappingID {
			m.nextMappingID = maxMapID
		}
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) syncHubTerminals() {
	m.mu.RLock()
	list := make([]TerminalLedger, 0, len(m.terminals))
	for _, t := range m.terminals {
		site := m.sites[t.SiteID]
		t.SiteGroup = site.SiteGroup
		t.SiteName = site.Name
		t.ProjectName = m.projects[t.ProjectID].Name
		list = append(list, t)
	}
	m.mu.RUnlock()

	for _, t := range list {
		m.syncSingleHubTerminal(t)
	}
}

func (m *Manager) syncSingleHubTerminal(t TerminalLedger) {
	m.mu.RLock()
	site := m.sites[t.SiteID]
	prj := m.projects[t.ProjectID]
	m.mu.RUnlock()

	m.hub.UpsertTerminal(snapshot.TerminalSnapshot{
		ID:                  t.ID,
		DeviceAddr:          t.DeviceAddr,
		Name:                t.Name,
		ProjectID:           t.ProjectID,
		ProjectName:         prj.Name,
		SiteID:              t.SiteID,
		SiteCode:            site.Code,
		SiteName:            site.Name,
		SiteGroup:           site.SiteGroup,
		ProtocolVersion:     t.ProtocolVersion,
		TemplateID:          t.TemplateID,
		Lon:                 t.Lon,
		Lat:                 t.Lat,
		CoordSystem:         t.CoordSystem,
		ManualCoordOverride: t.ManualCoordOverride,
		LocationUpdatedAt:   t.LocationUpdatedAt,
		OnlineStatus:        t.OnlineStatus,
		LastSeenAt:          t.LastSeenAt,
		LatestMetrics:       t.LatestMetrics,
		FirmwareVer:         t.FirmwareVer,
		Remark:              t.Remark,
	})
}

func (m *Manager) getTable(tableName string) NoCodeTable {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if t, ok := m.tables[tableName]; ok {
		return t
	}
	return NoCodeTable{
		TableName:     tableName,
		DisplayName:   tableName,
		StoragePolicy: DefaultStoragePolicy(),
	}
}

func (m *Manager) seedDefaultsLocked() {
	now := time.Now().UTC()
	recentTs := now.Add(-5 * time.Second)
	offlineTs := now.Add(-25 * time.Minute)

	m.projects = map[int64]Project{
		1: {ID: 1, Code: "PRJ-ZJ-01", Name: "浙北智慧水务一期", Region: "浙江省湖州市", OwnerOrg: "浙北水务集团", Remark: "200台分散加压泵站及管网遥测", CreatedAt: now, UpdatedAt: now},
		2: {ID: 2, Code: "PRJ-WN-02", Name: "皖南山区泵站群", Region: "安徽省黄山市", OwnerOrg: "皖南农饮水管理处", Remark: "跨山区4G物联网远程监控与防盲控改造", CreatedAt: now, UpdatedAt: now},
	}
	m.nextProjectID = 2

	m.sites = map[int64]Site{
		1: {ID: 1, ProjectID: 1, ProjectName: "浙北智慧水务一期", Code: "SITE-A01", Name: "太湖南岸1号加压泵站", Address: "湖州市吴兴区滨湖街道", SiteGroup: snapshot.SiteGroupA, ContactPerson: "张工 (13800001001)", CreatedAt: now, UpdatedAt: now},
		2: {ID: 2, ProjectID: 1, ProjectName: "浙北智慧水务一期", Code: "SITE-A02", Name: "苕溪东路管网监测站", Address: "湖州市长兴县太湖街道", SiteGroup: snapshot.SiteGroupA, ContactPerson: "陈工 (13800001002)", CreatedAt: now, UpdatedAt: now},
		3: {ID: 3, ProjectID: 2, ProjectName: "皖南山区泵站群", Code: "SITE-B01", Name: "新安江上游二级泵站", Address: "黄山市歙县徽城镇", SiteGroup: snapshot.SiteGroupB, ContactPerson: "王工 (13900002001)", CreatedAt: now, UpdatedAt: now},
	}
	m.nextSiteID = 3

	seedTerms := []TerminalLedger{
		{
			ID: 1, DeviceAddr: "0001", Name: "太湖1号主泵控制器", ProjectID: 1, SiteID: 1,
			ProtocolVersion: protocol.Version14Plus4N, TemplateID: protocol.DefaultTemplate14ID,
			Lon: 120.1551, Lat: 30.8672, CoordSystem: "WGS84", LocationUpdatedAt: &recentTs,
			OnlineStatus: "online", LastSeenAt: &recentTs, FirmwareVer: "v2.4.1-14N",
			LatestMetrics: map[string]any{"temperature": 23.6, "pressure": 0.42, "flow_rate": 128.5, "voltage": 24.1, "pump_running": true, "alarm_code": 0},
			Remark: "14+4N 新协议主控终端", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 2, DeviceAddr: "0002", Name: "太湖2号备用泵终端", ProjectID: 1, SiteID: 1,
			ProtocolVersion: protocol.Version14Plus4N, TemplateID: protocol.DefaultTemplate14ID,
			Lon: 120.1624, Lat: 30.8715, CoordSystem: "WGS84", LocationUpdatedAt: &recentTs,
			OnlineStatus: "online", LastSeenAt: &recentTs, FirmwareVer: "v2.4.1-14N",
			LatestMetrics: map[string]any{"temperature": 26.8, "pressure": 0.58, "flow_rate": 142.0, "voltage": 23.9, "pump_running": true, "alarm_code": 1},
			Remark: "高压预警演示终端", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 3, DeviceAddr: "00A1", Name: "苕溪老管网存量RTU", ProjectID: 1, SiteID: 2,
			ProtocolVersion: protocol.Version10Plus4N, TemplateID: protocol.DefaultTemplate10ID,
			Lon: 119.9128, Lat: 31.0254, CoordSystem: "WGS84", LocationUpdatedAt: &recentTs,
			OnlineStatus: "online", LastSeenAt: &recentTs, FirmwareVer: "v1.1.0-10N",
			LatestMetrics: map[string]any{"temperature": 21.8, "pressure": 0.36, "flow_rate": 95.2, "pump_running": true, "alarm_code": 0},
			Remark: "旧版 10+4N 读回核对存量终端", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 4, DeviceAddr: "0004", Name: "苕溪末端离线检修阀井", ProjectID: 1, SiteID: 2,
			ProtocolVersion: protocol.Version14Plus4N, TemplateID: protocol.DefaultTemplate14ID,
			Lon: 119.9340, Lat: 31.0120, CoordSystem: "WGS84", LocationUpdatedAt: &offlineTs,
			OnlineStatus: "offline", LastSeenAt: &offlineTs, FirmwareVer: "v2.4.0-14N",
			LatestMetrics: map[string]any{"temperature": 19.5, "pressure": 0.21, "flow_rate": 0.0, "voltage": 22.1, "pump_running": false, "alarm_code": 0},
			Remark: "离线失联终端 (用于验证 409 防盲控强制拦截)", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 5, DeviceAddr: "00B1", Name: "新安江1号山区提水站", ProjectID: 2, SiteID: 3,
			ProtocolVersion: protocol.Version14Plus4N, TemplateID: protocol.DefaultTemplate14ID,
			Lon: 118.4352, Lat: 29.8674, CoordSystem: "WGS84", LocationUpdatedAt: &recentTs,
			OnlineStatus: "online", LastSeenAt: &recentTs, FirmwareVer: "v2.4.1-14N",
			LatestMetrics: map[string]any{"temperature": 18.4, "pressure": 0.49, "flow_rate": 110.3, "voltage": 24.3, "pump_running": true, "alarm_code": 0},
			Remark: "二区 SITE_GROUP_B 主力泵站终端", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 6, DeviceAddr: "00B2", Name: "新安江2号高山蓄水池", ProjectID: 2, SiteID: 3,
			ProtocolVersion: protocol.Version14Plus4N, TemplateID: protocol.DefaultTemplate14ID,
			Lon: 118.4510, Lat: 29.8820, CoordSystem: "WGS84", LocationUpdatedAt: &offlineTs,
			OnlineStatus: "offline", LastSeenAt: &offlineTs, FirmwareVer: "v2.3.9-14N",
			LatestMetrics: map[string]any{"temperature": 17.9, "pressure": 0.31, "flow_rate": 0.0, "voltage": 21.6, "pump_running": false, "alarm_code": 0},
			Remark: "二区 SITE_GROUP_B 离线蓄水终端", CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, tl := range seedTerms {
		site := m.sites[tl.SiteID]
		tl.SiteGroup = site.SiteGroup
		tl.SiteName = site.Name
		tl.ProjectName = m.projects[tl.ProjectID].Name
		m.terminals[tl.ID] = tl
		m.terminalIDByAddr[tl.DeviceAddr] = tl.ID
		m.nextTerminalID = tl.ID
	}

	m.maintenanceRecords = map[int64]MaintenanceRecord{
		1: {ID: 1, TerminalID: 4, SiteID: 2, Maintainer: "陈工", RecordType: "通信巡检", Summary: "4G APN 天线馈线受潮检修，挂牌离线禁控", HandledAt: now.Add(-20 * time.Minute), CreatedAt: now},
		2: {ID: 2, TerminalID: 5, SiteID: 3, Maintainer: "王工", RecordType: "压力变送器校准", Summary: "新安江山区二级泵站出口压力零点标定完成", HandledAt: now.Add(-2 * time.Hour), CreatedAt: now},
	}
	m.nextMaintID = 2

	cols := []NoCodeColumn{
		{ID: 1, TableName: "telemetry_records", ColKey: "temperature", DisplayName: "水体温度", DataType: "number", Unit: "°C", SortOrder: 10, UpdatedAt: now},
		{ID: 2, TableName: "telemetry_records", ColKey: "pressure", DisplayName: "管网压力", DataType: "number", Unit: "MPa", SortOrder: 20, UpdatedAt: now},
		{ID: 3, TableName: "telemetry_records", ColKey: "flow_rate", DisplayName: "瞬时流量", DataType: "number", Unit: "m³/h", SortOrder: 30, UpdatedAt: now},
		{ID: 4, TableName: "telemetry_records", ColKey: "voltage", DisplayName: "供电电压", DataType: "number", Unit: "V", SortOrder: 40, UpdatedAt: now},
		{ID: 5, TableName: "telemetry_records", ColKey: "pump_running", DisplayName: "水泵状态", DataType: "boolean", Unit: "", SortOrder: 50, UpdatedAt: now},
		{ID: 6, TableName: "telemetry_records", ColKey: "alarm_code", DisplayName: "告警码", DataType: "integer", Unit: "", SortOrder: 60, UpdatedAt: now},
		{ID: 7, TableName: "telemetry_records", ColKey: "lon", DisplayName: "GPS经度", DataType: "coordinate", Unit: "°", SortOrder: 70, UpdatedAt: now},
		{ID: 8, TableName: "telemetry_records", ColKey: "lat", DisplayName: "GPS纬度", DataType: "coordinate", Unit: "°", SortOrder: 80, UpdatedAt: now},
	}
	m.nextColumnID = 8

	m.tables["telemetry_records"] = NoCodeTable{
		TableName:     "telemetry_records",
		DisplayName:   "终端核心遥测历史主表 (PG16原生按月分区)",
		IsSystem:      true,
		StoragePolicy: DefaultStoragePolicy(),
		Columns:       cols,
		CreatedAt:     now,
		UpdatedAt:     now,
	}

	fieldKeys := []string{"temperature", "pressure", "flow_rate", "voltage", "pump_running", "alarm_code", "lon", "lat"}
	for _, fk := range fieldKeys {
		m.nextMappingID++
		m.mappings = append(m.mappings, FieldMapping{
			ID:              m.nextMappingID,
			TemplateID:      protocol.DefaultTemplate14ID,
			CmdHex:          protocol.FormatCmdHex(protocol.CmdTelemetryReport),
			FieldKey:        fk,
			TargetTable:     "telemetry_records",
			TargetColumn:    fk,
			SyncToLedgerGPS: fk == "lon" || fk == "lat",
			UpdatedAt:       now,
		})
	}
	for _, fk := range []string{"temperature", "pressure", "flow_rate", "pump_running", "lon", "lat"} {
		m.nextMappingID++
		m.mappings = append(m.mappings, FieldMapping{
			ID:              m.nextMappingID,
			TemplateID:      protocol.DefaultTemplate10ID,
			CmdHex:          protocol.FormatCmdHex(protocol.CmdLegacyReport),
			FieldKey:        fk,
			TargetTable:     "telemetry_records",
			TargetColumn:    fk,
			SyncToLedgerGPS: fk == "lon" || fk == "lat",
			UpdatedAt:       now,
		})
	}

	// Seed initial historical telemetry samples across SITE_GROUP_A and SITE_GROUP_B so queries & CSV exports return data immediately
	for step := 5; step >= 0; step-- {
		ts := now.Add(-time.Duration(step*15) * time.Second)
		for _, tl := range seedTerms {
			temp, _ := tl.LatestMetrics["temperature"].(float64)
			pres, _ := tl.LatestMetrics["pressure"].(float64)
			flow, _ := tl.LatestMetrics["flow_rate"].(float64)
			volt, _ := tl.LatestMetrics["voltage"].(float64)
			pump, _ := tl.LatestMetrics["pump_running"].(bool)
			ac, _ := tl.LatestMetrics["alarm_code"].(int)
			tAdj := math.Round((temp+float64(step)*0.1)*100) / 100
			pAdj := math.Round((pres+float64(step)*0.005)*1000) / 1000
			lon := tl.Lon
			lat := tl.Lat
			m.nextTelemetryID++
			m.telemetryHistory = append(m.telemetryHistory, TelemetryRow{
				ID:            m.nextTelemetryID,
				TableName:     "telemetry_records",
				RecordedAt:    ts,
				DeviceAddr:    tl.DeviceAddr,
				TerminalID:    tl.ID,
				TerminalName:  tl.Name,
				ProjectID:     tl.ProjectID,
				SiteID:        tl.SiteID,
				SiteName:      tl.SiteName,
				SiteGroup:     tl.SiteGroup,
				CmdHex:        "0x0101",
				SeqID:         uint16(100 - step),
				Temperature:   &tAdj,
				Pressure:      &pAdj,
				FlowRate:      &flow,
				Voltage:       &volt,
				PumpRunning:   &pump,
				AlarmCode:     &ac,
				Lon:           &lon,
				Lat:           &lat,
				TriggerReason: "periodic",
				Metrics: map[string]any{
					"temperature":  tAdj,
					"pressure":     pAdj,
					"flow_rate":    flow,
					"voltage":      volt,
					"pump_running": pump,
					"alarm_code":   ac,
					"lon":          lon,
					"lat":          lat,
				},
			})
		}
	}

	m.layouts["default-grid-mode-a"] = UILayout{
		ID:        1,
		LayoutKey: "default-grid-mode-a",
		Mode:      "grid",
		Title:     "模式A 智慧水务响应式积木监控页",
		UpdatedAt: now,
		ConfigJSON: map[string]any{
			"columns": 4,
			"widgets": []map[string]any{
				{"id": "w-temp", "type": "metric_card", "title": "1号主泵水温", "deviceAddr": "0001", "field": "temperature", "unit": "°C", "span": 1},
				{"id": "w-pres", "type": "ring_gauge", "title": "管网出口压力", "deviceAddr": "0001", "field": "pressure", "unit": "MPa", "min": 0, "max": 1.0, "span": 1},
				{"id": "w-ctrl", "type": "control_button", "title": "主泵远程启停", "deviceAddr": "0001", "actionLabel": "主泵启停控制", "span": 2},
				{"id": "w-trend", "type": "trend_chart", "title": "流量与压力实时曲线", "deviceAddr": "0001", "fields": []string{"flow_rate", "pressure"}, "span": 4},
			},
		},
	}
	m.layouts["default-scada-mode-b"] = UILayout{
		ID:        2,
		LayoutKey: "default-scada-mode-b",
		Mode:      "scada",
		Title:     "模式B 加压泵站工业组态自由画布",
		UpdatedAt: now,
		ConfigJSON: map[string]any{
			"canvasWidth":  1200,
			"canvasHeight": 640,
			"nodes": []map[string]any{
				{"id": "n-led-1", "type": "status_lamp", "label": "1号主泵状态灯", "deviceAddr": "0001", "x": 240, "y": 190},
				{"id": "n-val-1", "type": "live_readout", "label": "出口压力", "deviceAddr": "0001", "field": "pressure", "unit": "MPa", "x": 460, "y": 160},
				{"id": "n-btn-1", "type": "scada_control", "label": "远程启泵", "deviceAddr": "0001", "x": 240, "y": 320},
				{"id": "n-btn-off", "type": "scada_control", "label": "离线阀井控制(禁控测试)", "deviceAddr": "0004", "x": 760, "y": 320},
			},
		},
	}
	m.nextLayoutID = 2
}

// --- Helpers ---

func normalizeNoCodeDataType(dt string) string {
	switch strings.ToLower(strings.TrimSpace(dt)) {
	case "number", "float", "float32", "float64", "double", "double precision", "numeric", "decimal", "数值":
		return "number"
	case "integer", "int", "int32", "int64", "bigint", "smallint", "整数":
		return "integer"
	case "boolean", "bool", "switch", "开关":
		return "boolean"
	case "datetime", "timestamp", "timestamptz", "date", "time", "时间":
		return "timestamp"
	case "coordinate", "coord", "gps", "lonlat", "经纬度":
		return "gps"
	case "json", "jsonb":
		return "jsonb"
	case "text", "string", "varchar", "文本":
		return "text"
	default:
		return "number"
	}
}

func sqlColumnTypeFor(dataType string) string {
	switch normalizeNoCodeDataType(dataType) {
	case "integer":
		return "BIGINT"
	case "boolean":
		return "BOOLEAN"
	case "timestamp", "datetime":
		return "TIMESTAMPTZ"
	case "jsonb":
		return "JSONB"
	case "text":
		return "TEXT"
	case "gps", "coordinate", "number":
		fallthrough
	default:
		return "DOUBLE PRECISION"
	}
}

func sameCmdHex(a, b string) bool {
	ca, ea := protocol.ParseUint16Hex(a)
	cb, eb := protocol.ParseUint16Hex(b)
	if ea == nil && eb == nil {
		return ca == cb
	}
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func telemetryRowToMap(r TelemetryRow) map[string]any {
	m := make(map[string]any, len(r.Metrics)+16)
	for k, v := range r.Metrics {
		m[k] = v
		m[snakeToCamel(k)] = v
	}
	recISO := r.RecordedAt.UTC().Format(time.RFC3339)
	m["id"] = r.ID
	m["recordedAt"] = recISO
	m["recorded_at"] = recISO
	m["deviceAddr"] = r.DeviceAddr
	m["device_addr"] = r.DeviceAddr
	m["terminalId"] = r.TerminalID
	m["terminalName"] = r.TerminalName
	m["projectId"] = r.ProjectID
	m["siteId"] = r.SiteID
	m["siteName"] = r.SiteName
	m["siteGroup"] = r.SiteGroup
	m["cmdHex"] = r.CmdHex
	m["seqId"] = r.SeqID
	m["triggerReason"] = r.TriggerReason
	m["trigger_reason"] = r.TriggerReason
	if r.Temperature != nil {
		m["temperature"] = *r.Temperature
	}
	if r.Pressure != nil {
		m["pressure"] = *r.Pressure
	}
	if r.FlowRate != nil {
		m["flow_rate"] = *r.FlowRate
		m["flowRate"] = *r.FlowRate
	}
	if r.Voltage != nil {
		m["voltage"] = *r.Voltage
	}
	if r.PumpRunning != nil {
		m["pump_running"] = *r.PumpRunning
		m["pumpRunning"] = *r.PumpRunning
	}
	if r.AlarmCode != nil {
		m["alarm_code"] = *r.AlarmCode
		m["alarmCode"] = *r.AlarmCode
	}
	if r.Lon != nil {
		m["lon"] = *r.Lon
	}
	if r.Lat != nil {
		m["lat"] = *r.Lat
	}
	return m
}

func computeAggregations(rows []map[string]any, cols []NoCodeColumn) QueryAggregations {
	agg := QueryAggregations{
		Count:   len(rows),
		Metrics: make(map[string]MetricAgg),
	}
	for _, c := range cols {
		if c.DataType != "number" && c.DataType != "integer" && c.DataType != "coordinate" && c.DataType != "gps" {
			continue
		}
		var sum, minV, maxV float64
		cnt := 0
		for _, r := range rows {
			v, ok := numFromMap(r, c.ColKey)
			if !ok {
				v, ok = numFromMap(r, snakeToCamel(c.ColKey))
			}
			if !ok {
				continue
			}
			if cnt == 0 {
				minV = v
				maxV = v
			} else {
				if v < minV {
					minV = v
				}
				if v > maxV {
					maxV = v
				}
			}
			sum += v
			cnt++
		}
		if cnt > 0 {
			agg.Metrics[c.ColKey] = MetricAgg{
				Avg:   math.Round((sum/float64(cnt))*1000) / 1000,
				Min:   math.Round(minV*1000) / 1000,
				Max:   math.Round(maxV*1000) / 1000,
				Count: cnt,
			}
		}
	}
	return agg
}

func numFromMap(m map[string]any, key string) (float64, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func rowMatchesKeyword(row map[string]any, kw string) bool {
	for _, key := range []string{"deviceAddr", "terminalName", "siteName", "triggerReason", "cmdHex"} {
		if s, ok := row[key].(string); ok && strings.Contains(strings.ToLower(s), kw) {
			return true
		}
	}
	return false
}

func formatCSVCell(v any) string {
	if v == nil {
		return ""
	}
	switch val := v.(type) {
	case string:
		return val
	case bool:
		if val {
			return "运行 (true)"
		}
		return "停止 (false)"
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case uint16:
		return strconv.FormatUint(uint64(val), 10)
	default:
		return fmt.Sprintf("%v", val)
	}
}

func snakeToCamel(s string) string {
	parts := strings.Split(s, "_")
	if len(parts) <= 1 {
		return s
	}
	var sb strings.Builder
	sb.WriteString(parts[0])
	for _, p := range parts[1:] {
		if len(p) > 0 {
			sb.WriteString(strings.ToUpper(p[:1]) + p[1:])
		}
	}
	return sb.String()
}

func parseFlexibleTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, errors.New("empty time")
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999-07",
		"2006-01-02 15:04:05.999999+00",
		"2006-01-02 15:04:05-07",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04",
		"2006-01-02",
	}
	for _, l := range layouts {
		if ts, err := time.Parse(l, s); err == nil {
			return ts.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot parse time %q", s)
}

func nullZeroID(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func derefStrDefault(p *string, def string) string {
	if p == nil || *p == "" {
		return def
	}
	return *p
}

func derefInt64(p *string) int64 {
	if p == nil {
		return 0
	}
	v, _ := strconv.ParseInt(strings.TrimSpace(*p), 10, 64)
	return v
}

func derefFloat(p *string) float64 {
	if p == nil {
		return 0
	}
	v, _ := strconv.ParseFloat(strings.TrimSpace(*p), 64)
	return v
}

func derefBool(p *string, def bool) bool {
	if p == nil {
		return def
	}
	s := strings.ToLower(strings.TrimSpace(*p))
	if s == "t" || s == "true" || s == "1" {
		return true
	}
	if s == "f" || s == "false" || s == "0" {
		return false
	}
	return def
}
