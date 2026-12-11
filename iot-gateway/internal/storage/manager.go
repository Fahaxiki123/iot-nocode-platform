package storage

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"iot-gateway/internal/auth"
	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
	"iot-gateway/internal/snapshot"
)

var (
	ErrForbiddenSiteGroup  = errors.New("forbidden: cross-site-group access denied by RBAC isolation policy")
	ErrNotFound            = errors.New("record not found")
	ErrInvalidIdentifier   = errors.New("invalid SQL identifier: must match ^[a-z][a-z0-9_]{1,62}$ and not be a reserved keyword")
	ErrProtectedTable      = errors.New("protected core or system table cannot be created or altered as a dynamic business table")
	ErrInvalidQueryTable   = errors.New("unknown or non-queryable table: tableName must be registered in nocode_tables")
	ErrDatabaseUnavailable = errors.New("postgresql database is currently unavailable")
	ErrDuplicateAccount    = errors.New("user account already exists")
	ErrDuplicateTable      = errors.New("no-code table already exists")
	ErrColumnTypeImmutable = errors.New("UNSUPPORTED_COLUMN_TYPE_CHANGE: existing column dataType is immutable; create a new column instead")
)

var sqlReservedWords = map[string]bool{
	"select": true, "insert": true, "update": true, "delete": true, "drop": true,
	"alter": true, "create": true, "table": true, "column": true, "index": true,
	"where": true, "from": true, "join": true, "group": true, "order": true,
	"limit": true, "offset": true, "union": true, "intersect": true, "except": true,
	"grant": true, "revoke": true, "user": true, "role": true, "database": true,
	"schema": true, "trigger": true, "function": true, "procedure": true, "view": true,
	"primary": true, "foreign": true, "references": true, "constraint": true,
	"default": true, "null": true, "true": true, "false": true, "having": true,
	"into": true, "values": true, "truncate": true, "execute": true,
}

var protectedSystemTables = map[string]bool{
	"iot_users": true, "iot_site_permissions": true, "iot_schema_meta": true,
	"users": true, "roles": true, "roles_users": true, "collections": true,
	"fields": true, "ui_schemas": true, "projects": true, "sites": true,
	"terminals": true, "maintenance_records": true, "protocol_templates": true,
	"nocode_tables": true, "nocode_columns": true, "field_mappings": true,
	"command_logs": true, "frame_anomaly_logs": true, "ui_layouts": true,
	"telemetry_records": true, "telemetry_records_default": true,
}

var protectedCoreColumns = map[string]bool{
	"id": true, "record_uid": true, "recorded_at": true, "device_addr": true,
	"terminal_id": true, "site_id": true, "cmd_hex": true, "seq_id": true,
	"metrics": true, "trigger_reason": true, "created_at": true, "updated_at": true,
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
	name              string
	protocolVersion   string
	templateID        string
	onlineStatus      string
	lon               *float64
	lat               *float64
	hasGPS            bool
	seenAt            time.Time
	latestMetricsJSON []byte
}

// Manager coordinates role-separated PostgreSQL 16 pools (iot_app / iot_ingestor / iot_migrator),
// controlled SECURITY DEFINER No-Code DDL, combined storage policies, idempotent local disk WAL buffering,
// uncapped SQL pushdown pagination & streaming CSV export, and partition retention maintenance.
type Manager struct {
	appPG    *PGPool // iot_app (FORCE RLS via transaction-local app.current_account)
	ingestPG *PGPool // iot_ingestor (background batch ingest, WAL replay, LISTEN)
	ddlPG    *PGPool // iot_migrator (SECURITY DEFINER DDL, partitions, auth user sync)

	wal               *DiskWAL
	registry          *protocol.Registry
	hub               *snapshot.Hub
	receipts          *receipt.Engine
	auth              *auth.Manager
	partitionInterval time.Duration

	dbConnected atomic.Bool
	uidSeq      atomic.Uint64

	framesReceivedTotal  atomic.Int64
	framesPersistedTotal atomic.Int64
	framesThrottledTotal atomic.Int64
	framesWALQueuedTotal atomic.Int64
	framesFailedTotal    atomic.Int64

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
	telemetryHistory   []TelemetryRow // used ONLY when PostgreSQL is NOT configured (!appPG.Enabled())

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

	stopOnce sync.Once
	stopCh   chan struct{}
	closing  atomic.Bool
	workerWG sync.WaitGroup
}

// ManagerConfig wires storage dependencies and separated PostgreSQL role pools.
type ManagerConfig struct {
	PGConfigs         MultiRolePGConfigs
	PGConfig          PGConfig // backwards-compatible single config fallback
	WALPath           string
	Registry          *protocol.Registry
	Hub               *snapshot.Hub
	Auth              *auth.Manager
	PartitionInterval time.Duration
}

// NewManager initializes the V2.0 storage manager with role-separated pools, WAL buffer, and clean bootstrap metadata.
func NewManager(cfg ManagerConfig) (*Manager, error) {
	if cfg.Registry == nil {
		cfg.Registry = protocol.NewDefaultRegistry()
	}
	if cfg.Hub == nil {
		cfg.Hub = snapshot.NewHub(30 * time.Second)
	}
	if cfg.PartitionInterval <= 0 {
		cfg.PartitionInterval = 6 * time.Hour
	}

	roles := cfg.PGConfigs
	if !roles.App.Enabled && !roles.Ingest.Enabled && !roles.Migrator.Enabled && cfg.PGConfig.Enabled {
		roles = MultiRolePGConfigs{
			App:      cfg.PGConfig,
			Ingest:   cfg.PGConfig,
			Migrator: cfg.PGConfig,
		}
	}
	if !roles.Ingest.Enabled && roles.App.Enabled {
		roles.Ingest = roles.App
	}
	if !roles.Migrator.Enabled && roles.Ingest.Enabled {
		roles.Migrator = roles.Ingest
	}
	if !roles.App.Enabled && roles.Ingest.Enabled {
		roles.App = roles.Ingest
	}

	wal, err := NewDiskWAL(cfg.WALPath)
	if err != nil {
		return nil, err
	}

	m := &Manager{
		appPG:              NewPGPool(roles.App),
		ingestPG:           NewPGPool(roles.Ingest),
		ddlPG:              NewPGPool(roles.Migrator),
		wal:                wal,
		registry:           cfg.Registry,
		hub:                cfg.Hub,
		auth:               cfg.Auth,
		partitionInterval:  cfg.PartitionInterval,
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
		stopCh:             make(chan struct{}),
	}

	if m.PGEnabled() {
		// When PostgreSQL is configured, NEVER seed boot demo terminals or synthetic telemetry rows (#13, #32 Extra #6)!
		m.seedSchemaMetadataOnlyLocked()
	} else {
		// Standalone / unit-test mode without PostgreSQL configured: seed V2.0 Golden ledger metadata (zero fake telemetryHistory!).
		m.seedStandaloneDefaultsLocked()
		m.syncHubTerminals()
	}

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

// AttachAuthManager links the authentication manager so iot_users & iot_site_permissions sync seamlessly with PostgreSQL.
func (m *Manager) AttachAuthManager(am *auth.Manager) {
	m.mu.Lock()
	m.auth = am
	m.mu.Unlock()
}

// PGEnabled reports whether PostgreSQL persistence is configured.
func (m *Manager) PGEnabled() bool {
	return m.appPG.Enabled() || m.ingestPG.Enabled() || m.ddlPG.Enabled()
}

// IsDBConnected reports whether PostgreSQL is currently reachable.
func (m *Manager) IsDBConnected() bool {
	return m.dbConnected.Load()
}

// WALBufferedCount returns the count of local WAL entries awaiting backfill.
func (m *Manager) WALBufferedCount() int {
	return m.wal.Count()
}

// WALStats returns complete WAL queue watermarks, write errors, evictions, and quarantine diagnostics (#12).
func (m *Manager) WALStats() WALStats {
	return m.wal.Stats()
}

// IngestStats returns exact per-frame telemetry ingestion accounting for stress reconciliation (#8).
func (m *Manager) IngestStats() IngestStats {
	return IngestStats{
		TotalFramesReceived: m.framesReceivedTotal.Load(),
		PersistedRows:       m.framesPersistedTotal.Load(),
		ThrottledByPolicy:   m.framesThrottledTotal.Load(),
		WALQueued:           m.framesWALQueuedTotal.Load(),
		FailedFrames:        m.framesFailedTotal.Load(),
		InFlightQueue:       len(m.writeCh),
	}
}

func isPrimaryTelemetryRecord(rec WALRecord) bool {
	return rec.Kind == "telemetry" && rec.Telemetry != nil && (rec.Telemetry.TableName == "" || rec.Telemetry.TableName == "telemetry_records")
}

func decAtomicNonNeg(a *atomic.Int64) {
	for {
		cur := a.Load()
		if cur <= 0 {
			return
		}
		if a.CompareAndSwap(cur, cur-1) {
			return
		}
	}
}

func (m *Manager) ensureV12SchemaMigrated(ctx context.Context) {
	if !m.ddlPG.Enabled() {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	rows, err := m.ddlPG.Query(checkCtx, `
		SELECT (to_regclass('public.iot_schema_meta') IS NOT NULL) AS has_meta,
		       (to_regclass('public.projects') IS NOT NULL) AS has_projects
	`)
	cancel()
	if err != nil || len(rows.Rows) == 0 {
		return
	}
	r := rows.MapRows()[0]
	hasMeta := derefBool(r["has_meta"], false)
	hasProjects := derefBool(r["has_projects"], false)
	if hasMeta || !hasProjects {
		return
	}

	candidates := []string{
		strings.TrimSpace(os.Getenv("MIGRATION_SQL_PATH")),
		"../db/migrations/migrate_v1_2_to_v2.sql",
		"/app/db/migrations/migrate_v1_2_to_v2.sql",
		"db/migrations/migrate_v1_2_to_v2.sql",
	}
	var sqlPath string
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if fi, sErr := os.Stat(c); sErr == nil && !fi.IsDir() {
			sqlPath = c
			break
		}
	}
	if sqlPath == "" {
		log.Printf("[iot-gateway] detected v1.2 schema without iot_schema_meta, but migrate_v1_2_to_v2.sql was not found; skipping auto-migration")
		return
	}
	rawSQL, rErr := os.ReadFile(sqlPath)
	if rErr != nil {
		log.Printf("[iot-gateway] failed to read migration script %s: %v", sqlPath, rErr)
		return
	}
	migCtx, migCancel := context.WithTimeout(ctx, 30*time.Second)
	defer migCancel()
	if _, mErr := m.ddlPG.Exec(migCtx, string(rawSQL)); mErr != nil {
		log.Printf("[iot-gateway] v1.2->v2.0.1 auto-migration from %s failed: %v", sqlPath, mErr)
		return
	}
	log.Printf("[iot-gateway] applied v1.2->v2.0.1 schema migration automatically from %s", sqlPath)
}

// Start connects to PostgreSQL if configured, runs v1.2->v2.0.1 migration if needed, syncs authoritative metadata,
// replays WAL, runs partition maintenance, and starts background batch writers, watchdog, and LISTEN hot-reload watcher.
func (m *Manager) Start(ctx context.Context) {
	if m.PGEnabled() {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := m.ingestPG.Ping(pingCtx); err == nil {
			m.dbConnected.Store(true)
			m.ensureV12SchemaMigrated(ctx)
			_ = m.syncFromPostgres(ctx)
			m.replayWAL(ctx)
			_, _ = m.RunPartitionMaintenance(ctx, 6, 0)
		}
		cancel()

		m.workerWG.Add(1)
		go func() {
			defer m.workerWG.Done()
			listenCtx, cancelListen := context.WithCancel(ctx)
			go func() {
				select {
				case <-ctx.Done():
				case <-m.stopCh:
				}
				cancelListen()
			}()
			m.ingestPG.ListenChannel(listenCtx, "nocode_schema_changed", func(_ string) {
				syncCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
				_ = m.syncNoCodeMetadataFromPG(syncCtx)
				_ = m.syncProtocolTemplatesFromPG(syncCtx)
				c()
			})
		}()
	}

	m.workerWG.Add(1)
	go func() {
		defer m.workerWG.Done()
		m.runBatchWorker(ctx)
	}()

	if m.PGEnabled() {
		m.workerWG.Add(2)
		go func() {
			defer m.workerWG.Done()
			m.runDBWatchdog(ctx)
		}()
		go func() {
			defer m.workerWG.Done()
			m.runPartitionScheduler(ctx)
		}()
	}
}

// Close cleanly stops background workers, drains all in-flight writeCh records to PostgreSQL or DiskWAL, and closes PG pools.
func (m *Manager) Close() {
	m.closing.Store(true)
	m.stopOnce.Do(func() {
		close(m.stopCh)
	})
	m.workerWG.Wait()
	m.drainRemainingToWAL()
	if m.appPG != nil {
		m.appPG.Close()
	}
	if m.ingestPG != nil {
		m.ingestPG.Close()
	}
	if m.ddlPG != nil {
		m.ddlPG.Close()
	}
}

func (m *Manager) drainRemainingToWAL() {
	for {
		select {
		case rec := <-m.writeCh:
			if m.PGEnabled() {
				isPrimary := isPrimaryTelemetryRecord(rec)
				pCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				if m.IsDBConnected() {
					if err := m.persistWALRecordToPG(pCtx, rec); err == nil {
						if isPrimary {
							m.framesPersistedTotal.Add(1)
						}
						cancel()
						continue
					} else if IsPermanentDataError(err) {
						_ = m.wal.QuarantineRecord("permanent_db_reject_on_close: "+err.Error(), rec)
						if isPrimary {
							m.framesFailedTotal.Add(1)
						}
						cancel()
						continue
					}
				}
				cancel()
				if err := m.wal.Append(rec); err == nil {
					if isPrimary {
						m.framesWALQueuedTotal.Add(1)
					}
				} else if isPrimary {
					m.framesFailedTotal.Add(1)
				}
			}
		default:
			return
		}
	}
}

// --- Auth Directory Persistence (public.iot_users + public.iot_site_permissions) ---

// SyncAuthUsersFromPG loads authoritative users and site permissions from PostgreSQL into auth.Manager and snapshot.Hub.
func (m *Manager) SyncAuthUsersFromPG(ctx context.Context) error {
	if !m.ddlPG.Enabled() {
		return nil
	}
	rows, err := m.ddlPG.Query(ctx, `
		SELECT u.id, u.account, u.display_name, u.role, u.password_hash, u.is_active, u.updated_at,
		       COALESCE(sp.allowed_site_group, 'SITE_GROUP_A') AS allowed_site_group,
		       COALESCE(sp.can_control, FALSE) AS can_control,
		       COALESCE(sp.can_edit_nocode, FALSE) AS can_edit_nocode
		FROM public.iot_users u
		LEFT JOIN public.iot_site_permissions sp ON sp.account = u.account
		ORDER BY u.id ASC
	`)
	if err != nil {
		return err
	}
	if len(rows.Rows) == 0 {
		return nil
	}

	users := make([]auth.User, 0, len(rows.Rows))
	perms := make(map[string]string, len(rows.Rows))
	seen := make(map[string]bool, len(rows.Rows))
	for _, r := range rows.MapRows() {
		acct := strings.ToLower(strings.TrimSpace(derefStr(r["account"])))
		if acct == "" || seen[acct] {
			continue
		}
		seen[acct] = true
		ua, _ := parseFlexibleTime(derefStr(r["updated_at"]))
		grp := strings.ToUpper(strings.TrimSpace(derefStrDefault(r["allowed_site_group"], snapshot.SiteGroupA)))
		u := auth.User{
			ID:               derefInt64(r["id"]),
			Account:          acct,
			DisplayName:      derefStr(r["display_name"]),
			Role:             derefStr(r["role"]),
			AllowedSiteGroup: grp,
			CanControl:       derefBool(r["can_control"], false),
			CanEditNocode:    derefBool(r["can_edit_nocode"], false),
			IsActive:         derefBool(r["is_active"], true),
			PasswordHash:     derefStr(r["password_hash"]),
			UpdatedAt:        ua,
		}
		users = append(users, u)
		perms[acct] = grp
	}

	m.mu.RLock()
	am := m.auth
	m.mu.RUnlock()
	if am != nil && len(users) > 0 {
		am.ReplaceUsersFromDB(users)
	}
	if len(perms) > 0 {
		m.hub.SetAccountPermissions(perms)
	}
	return nil
}

// SaveAuthUser creates or updates an operator account in public.iot_users & public.iot_site_permissions and syncs live sessions.
func (m *Manager) SaveAuthUser(ctx context.Context, u auth.User, isCreate bool) (auth.User, error) {
	u.Account = strings.ToLower(strings.TrimSpace(u.Account))
	if err := ValidateSQLIdentifier(u.Account); err != nil || len(u.Account) < 3 {
		return auth.User{}, fmt.Errorf("%w: account %q must be 3..63 lowercase alphanumeric/underscore chars", ErrInvalidIdentifier, u.Account)
	}
	if u.AllowedSiteGroup == "" {
		u.AllowedSiteGroup = snapshot.SiteGroupA
	} else {
		u.AllowedSiteGroup = strings.ToUpper(strings.TrimSpace(u.AllowedSiteGroup))
	}
	if u.Role == "" {
		if u.AllowedSiteGroup == snapshot.SiteGroupAll {
			u.Role = "global_admin"
		} else {
			u.Role = "site_operator"
		}
	}
	if strings.TrimSpace(u.DisplayName) == "" {
		u.DisplayName = u.Account
	}
	now := time.Now().UTC()
	u.UpdatedAt = now

	m.mu.RLock()
	am := m.auth
	m.mu.RUnlock()

	if am != nil {
		if existing, exists := am.GetUserWithHash(u.Account); exists {
			if isCreate && !m.ddlPG.Enabled() {
				return auth.User{}, ErrDuplicateAccount
			}
			if u.ID == 0 {
				u.ID = existing.ID
			}
			if u.PasswordHash == "" {
				u.PasswordHash = existing.PasswordHash
			}
		} else if !isCreate && !m.ddlPG.Enabled() {
			return auth.User{}, ErrNotFound
		}
	}

	if m.ddlPG.Enabled() {
		if !m.IsDBConnected() {
			return auth.User{}, ErrDatabaseUnavailable
		}
		if isCreate {
			insRows, err := m.ddlPG.Query(ctx, `
				INSERT INTO public.iot_users (account, display_name, role, password_hash, is_active, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6, $6)
				RETURNING id
			`, u.Account, u.DisplayName, u.Role, u.PasswordHash, u.IsActive, now)
			if err != nil {
				var pgErr *PGError
				if errors.As(err, &pgErr) && pgErr.Code == "23505" {
					return auth.User{}, ErrDuplicateAccount
				}
				return auth.User{}, err
			}
			if len(insRows.Rows) > 0 && len(insRows.Rows[0]) > 0 {
				u.ID = derefInt64(insRows.Rows[0][0])
			}
		} else {
			updRows, err := m.ddlPG.Query(ctx, `
				UPDATE public.iot_users
				SET display_name = $1,
				    role = $2,
				    password_hash = CASE WHEN $3 <> '' THEN $3 ELSE password_hash END,
				    is_active = $4,
				    updated_at = $5
				WHERE account = $6
				RETURNING id, password_hash
			`, u.DisplayName, u.Role, u.PasswordHash, u.IsActive, now, u.Account)
			if err != nil {
				return auth.User{}, err
			}
			if len(updRows.Rows) == 0 {
				return auth.User{}, ErrNotFound
			}
			u.ID = derefInt64(updRows.Rows[0][0])
			if len(updRows.Rows[0]) > 1 && u.PasswordHash == "" {
				u.PasswordHash = derefStr(updRows.Rows[0][1])
			}
		}

		// Keep iot_site_permissions strictly single-row per account when allowed_site_group changes
		_, _ = m.ddlPG.Exec(ctx, `DELETE FROM public.iot_site_permissions WHERE account = $1 AND allowed_site_group <> $2`, u.Account, u.AllowedSiteGroup)
		if _, err := m.ddlPG.Exec(ctx, `
			INSERT INTO public.iot_site_permissions (account, role, allowed_site_group, can_control, can_edit_nocode, created_at)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (account, allowed_site_group) DO UPDATE SET
				role = EXCLUDED.role,
				can_control = EXCLUDED.can_control,
				can_edit_nocode = EXCLUDED.can_edit_nocode
		`, u.Account, u.Role, u.AllowedSiteGroup, u.CanControl, u.CanEditNocode, now); err != nil {
			return auth.User{}, err
		}
	}

	m.hub.SetAccountPermissions(map[string]string{u.Account: u.AllowedSiteGroup})
	if am != nil {
		return am.UpsertUser(u), nil
	}
	u.PasswordHash = ""
	return u, nil
}

// --- Decoupled Telemetry Ingestion, Combined Policy Engine & WAL Persistence ---

// ProjectMappedAliases copies decoded frame values and adds every mapped targetColumn alias
// from field_mappings (e.g. oxygen_raw -> oxygen_percent) so live snapshots & terminals.latest_metrics reflect custom columns immediately (#7).
func (m *Manager) ProjectMappedAliases(templateID string, cmdHex string, vals map[string]float64) map[string]float64 {
	if len(vals) == 0 {
		return nil
	}
	out := make(map[string]float64, len(vals)+4)
	for k, v := range vals {
		out[k] = v
	}
	m.mu.RLock()
	for _, mp := range m.mappings {
		if mp.TemplateID != "" && !strings.EqualFold(mp.TemplateID, templateID) {
			continue
		}
		if mp.CmdHex != "" && !sameCmdHex(mp.CmdHex, cmdHex) {
			continue
		}
		if mp.TargetColumn == "" {
			continue
		}
		if val, ok := vals[mp.FieldKey]; ok {
			out[mp.TargetColumn] = val
		}
	}
	m.mu.RUnlock()
	return out
}

// ProcessTelemetryFrame evaluates per-table combined storage policies (15s periodic + delta onChange + alarm trigger/recovery + high_freq),
// updates terminal runtime status & WGS-84 GPS without fake carry-over, and persists to PostgreSQL or durable DiskWAL.
func (m *Manager) ProcessTelemetryFrame(frame *protocol.DecodedFrame, snap snapshot.TerminalSnapshot) {
	if frame == nil {
		return
	}
	m.framesReceivedTotal.Add(1)
	now := frame.ReceivedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	snap.DeviceAddr = protocol.NormalizeDeviceAddr(snap.DeviceAddr)

	// 1. Queue terminal runtime status & WGS-84 GPS update
	metricsBytes, _ := json.Marshal(snap.LatestMetrics)
	var frameLonPtr, frameLatPtr *float64
	hasNewGPS := frame.GPS.HasGPS && !snap.ManualCoordOverride && protocol.IsValidGPS(frame.GPS.WGS84Lon, frame.GPS.WGS84Lat)
	if hasNewGPS {
		lonV := frame.GPS.WGS84Lon
		latV := frame.GPS.WGS84Lat
		frameLonPtr = &lonV
		frameLatPtr = &latV
	}

	rtUpdate := terminalRuntimeUpdate{
		deviceAddr:        snap.DeviceAddr,
		name:              snap.Name,
		protocolVersion:   snap.ProtocolVersion,
		templateID:        snap.TemplateID,
		onlineStatus:      snap.OnlineStatus,
		lon:               frameLonPtr,
		lat:               frameLatPtr,
		hasGPS:            hasNewGPS,
		seenAt:            now,
		latestMetricsJSON: metricsBytes,
	}
	if !m.closing.Load() {
		select {
		case m.terminalStateCh <- rtUpdate:
		default:
		}
	}

	// Update in-memory terminal ledger entry if already registered (NEVER fabricate fake 1000+ DB IDs when PG is enabled! #32 Extra #4)
	m.mu.Lock()
	if tid, ok := m.terminalIDByAddr[snap.DeviceAddr]; ok && tid > 0 {
		if tl, ok2 := m.terminals[tid]; ok2 {
			ts := now
			tl.OnlineStatus = snap.OnlineStatus
			tl.LastSeenAt = &ts
			tl.LatestMetrics = snap.LatestMetrics
			if hasNewGPS && !tl.ManualCoordOverride {
				tl.Lon = cloneFloat64Ptr(frameLonPtr)
				tl.Lat = cloneFloat64Ptr(frameLatPtr)
				tl.HasGPS = true
				tl.LocationSource = "gps_auto"
				tl.CoordSystem = "WGS84"
				tl.LocationUpdatedAt = &ts
			}
			tl.UpdatedAt = now
			m.terminals[tid] = tl
			snap.ID = tid
			if snap.SiteID == 0 {
				snap.SiteID = tl.SiteID
			}
			if snap.ProjectID == 0 {
				snap.ProjectID = tl.ProjectID
			}
			if tl.SiteGroup != "" {
				snap.SiteGroup = tl.SiteGroup
			}
		}
	} else if !m.PGEnabled() {
		// Pure standalone mode without PG: assign local sequential ID
		m.nextTerminalID++
		tid := m.nextTerminalID
		ts := now
		var locTs *time.Time
		if hasNewGPS {
			locTs = &ts
		}
		tl := TerminalLedger{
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
			Lon:               cloneFloat64Ptr(frameLonPtr),
			Lat:               cloneFloat64Ptr(frameLatPtr),
			HasGPS:            hasNewGPS,
			LocationSource:    locationSourceFor(frameLonPtr, frameLatPtr, false),
			CoordSystem:       "WGS84",
			LocationUpdatedAt: locTs,
			OnlineStatus:      "online",
			LastSeenAt:        &ts,
			LatestMetrics:     snap.LatestMetrics,
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		m.terminals[tid] = tl
		m.terminalIDByAddr[snap.DeviceAddr] = tid
		snap.ID = tid
	}

	// 2. Map decoded slot values of THIS frame onto target tables via field_mappings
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
	// Always carry THIS frame's decoded fields into telemetry_records (zero carry-over from previous frames! #9)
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

	// 3. Evaluate per-table combined storage policy and persist qualifying rows
	for tbl, vals := range perTableValues {
		policy := tablesSnapshot[tbl].StoragePolicy
		shouldSave, reason := m.evaluatePolicy(tbl, snap.DeviceAddr, policy, vals, now)
		if !shouldSave {
			if tbl == "telemetry_records" {
				m.framesThrottledTotal.Add(1)
			}
			continue
		}
		row := m.buildTelemetryRow(tbl, frame, snap, vals, reason, now)
		if !m.PGEnabled() {
			m.appendTelemetryMemory(&row)
			if tbl == "telemetry_records" {
				m.framesPersistedTotal.Add(1)
			}
			continue
		}

		rec := WALRecord{
			RecordUID: row.RecordUID,
			Kind:      "telemetry",
			QueuedAt:  now,
			Telemetry: &row,
		}
		m.enqueueOrPersistWAL(rec, policy.WALEnabled)
	}
}

// RecordCommandLog persists or updates a CommandLog in PostgreSQL or DiskWAL.
func (m *Manager) RecordCommandLog(logEntry receipt.CommandLog) {
	logEntry.DeviceAddr = protocol.NormalizeDeviceAddr(logEntry.DeviceAddr)
	uid := logEntry.CommandUID
	if uid == "" {
		uid = fmt.Sprintf("cmdlog-%d-%d", time.Now().UTC().UnixNano(), m.uidSeq.Add(1))
	}
	rec := WALRecord{
		RecordUID:  uid,
		Kind:       "command_log",
		QueuedAt:   time.Now().UTC(),
		CommandLog: &logEntry,
	}
	m.enqueueOrPersistWAL(rec, true)
}

// RecordAnomaly assigns a deterministic RecordUID, stores FrameAnomalyLog in memory, and persists to PostgreSQL or DiskWAL.
func (m *Manager) RecordAnomaly(a protocol.FrameAnomalyLog) protocol.FrameAnomalyLog {
	if a.OccurredAt.IsZero() {
		a.OccurredAt = time.Now().UTC()
	}
	tr := "tcp"
	if strings.EqualFold(a.Transport, "udp") {
		tr = "udp"
	}
	a.Transport = tr
	if strings.TrimSpace(a.RecordUID) == "" {
		a.RecordUID = fmt.Sprintf("anom-%d-%s-%s-%d", a.OccurredAt.UTC().UnixNano(), tr, a.Reason, m.uidSeq.Add(1))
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
		RecordUID: a.RecordUID,
		Kind:      "anomaly",
		QueuedAt:  a.OccurredAt,
		Anomaly:   &cp,
	}
	m.enqueueOrPersistWAL(rec, true)
	return a
}

func (m *Manager) enqueueOrPersistWAL(rec WALRecord, walEnabled bool) {
	if !m.PGEnabled() {
		return
	}
	isPrimary := isPrimaryTelemetryRecord(rec)
	// When DB is offline or manager is shutting down, write synchronously to DiskWAL before returning (#12)!
	if !m.IsDBConnected() || m.closing.Load() {
		if walEnabled {
			if err := m.wal.Append(rec); err == nil {
				if isPrimary {
					m.framesWALQueuedTotal.Add(1)
				}
			} else if isPrimary {
				m.framesFailedTotal.Add(1)
			}
		} else if isPrimary {
			m.framesFailedTotal.Add(1)
		}
		return
	}
	select {
	case m.writeCh <- rec:
	default:
		if walEnabled {
			if err := m.wal.Append(rec); err == nil {
				if isPrimary {
					m.framesWALQueuedTotal.Add(1)
				}
			} else if isPrimary {
				m.framesFailedTotal.Add(1)
			}
		} else if isPrimary {
			m.framesFailedTotal.Add(1)
		}
	}
}

// ListAnomalies returns recent frame anomaly logs newest-first, querying PostgreSQL when connected.
func (m *Manager) ListAnomalies(ctx context.Context, limit int) []protocol.FrameAnomalyLog {
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	if m.ingestPG.Enabled() && m.IsDBConnected() {
		qCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		rows, err := m.ingestPG.Query(qCtx, `
			SELECT id, COALESCE(record_uid, '') AS record_uid, occurred_at, source_addr, transport, reason, raw_hex
			FROM public.frame_anomaly_logs
			ORDER BY occurred_at DESC, id DESC
			LIMIT $1
		`, limit)
		cancel()
		if err == nil {
			out := make([]protocol.FrameAnomalyLog, 0, len(rows.Rows))
			for _, r := range rows.MapRows() {
				ts, _ := parseFlexibleTime(derefStr(r["occurred_at"]))
				out = append(out, protocol.FrameAnomalyLog{
					ID:         derefInt64(r["id"]),
					RecordUID:  derefStr(r["record_uid"]),
					OccurredAt: ts,
					SourceAddr: derefStr(r["source_addr"]),
					Transport:  derefStr(r["transport"]),
					Reason:     derefStr(r["reason"]),
					RawHex:     derefStr(r["raw_hex"]),
				})
			}
			return out
		}
	}

	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]protocol.FrameAnomalyLog, 0, min(limit, len(m.anomalies)))
	for i := len(m.anomalies) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, m.anomalies[i])
	}
	return out
}

// SaveProtocolTemplate upserts a ProtocolTemplate in PostgreSQL (via ddlPG) and protocol.Registry.
func (m *Manager) SaveProtocolTemplate(ctx context.Context, tpl protocol.ProtocolTemplate) (protocol.ProtocolTemplate, error) {
	norm := protocol.NormalizeTemplate(tpl)
	if norm.SpecStatus == "" {
		norm.SpecStatus = protocol.SpecStatusPendingBoardLock
	}
	if m.ddlPG.Enabled() {
		if !m.IsDBConnected() {
			return protocol.ProtocolTemplate{}, ErrDatabaseUnavailable
		}
		cmdsJSON, _ := json.Marshal(norm.Commands)
		_, err := m.ddlPG.Exec(ctx, `
			INSERT INTO public.protocol_templates (id, name, version_type, header_hex, tail_hex, endianness, checksum_algo, commands, is_active, updated_at, spec_status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, $11)
			ON CONFLICT (id) DO UPDATE SET
				name = EXCLUDED.name,
				version_type = EXCLUDED.version_type,
				header_hex = EXCLUDED.header_hex,
				tail_hex = EXCLUDED.tail_hex,
				endianness = EXCLUDED.endianness,
				checksum_algo = EXCLUDED.checksum_algo,
				commands = EXCLUDED.commands,
				is_active = EXCLUDED.is_active,
				updated_at = EXCLUDED.updated_at,
				spec_status = EXCLUDED.spec_status
		`, norm.ID, norm.Name, norm.VersionType, norm.HeaderHex, norm.TailHex, norm.Endianness, norm.ChecksumAlgo, string(cmdsJSON), norm.IsActive, time.Now().UTC(), norm.SpecStatus)
		if err != nil {
			return protocol.ProtocolTemplate{}, err
		}
	}
	saved := m.registry.Upsert(norm)
	return saved, nil
}

// --- Controlled Dynamic No-Code Tables, Columns, Policies & Field Mappings (#14, #32 Extra #2) ---

// ListNoCodeTables returns all registered system & user-created no-code tables sorted consistently.
func (m *Manager) ListNoCodeTables() []NoCodeTable {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]NoCodeTable, 0, len(m.tables))
	for _, t := range m.tables {
		if t.TableName == "terminals" {
			continue
		}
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

// GetNoCodeTable fetches a registered NoCodeTable by name.
func (m *Manager) GetNoCodeTable(tableName string) (NoCodeTable, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tables[strings.ToLower(strings.TrimSpace(tableName))]
	return t, ok
}

// CreateNoCodeTable validates identifiers and invokes ONLY the controlled SECURITY DEFINER `nocode_create_business_table`
// function (NEVER falling back to raw CREATE TABLE that could bypass protected system-table guards! #32 Extra #2).
func (m *Manager) CreateNoCodeTable(ctx context.Context, tableName string, displayName string, policy *StoragePolicy, initialCols []NoCodeColumn) (NoCodeTable, error) {
	tableName = strings.ToLower(strings.TrimSpace(tableName))
	if err := ValidateSQLIdentifier(tableName); err != nil {
		return NoCodeTable{}, err
	}
	if protectedSystemTables[tableName] {
		return NoCodeTable{}, fmt.Errorf("%w: %q", ErrProtectedTable, tableName)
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

	if m.ddlPG.Enabled() {
		if !m.IsDBConnected() {
			return NoCodeTable{}, ErrDatabaseUnavailable
		}
		polJSON, _ := json.Marshal(pol)
		if _, err := m.ddlPG.Exec(ctx, `SELECT public.nocode_create_business_table($1, $2, $3::jsonb)`, tableName, displayName, string(polJSON)); err != nil {
			return NoCodeTable{}, err
		}
	} else {
		m.mu.RLock()
		_, exists := m.tables[tableName]
		m.mu.RUnlock()
		if exists {
			return NoCodeTable{}, fmt.Errorf("%w: %q", ErrDuplicateTable, tableName)
		}
	}

	m.mu.Lock()
	tbl := NoCodeTable{
		TableName:     tableName,
		DisplayName:   displayName,
		IsSystem:      false,
		StoragePolicy: pol,
		Columns:       []NoCodeColumn{},
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	m.tables[tableName] = tbl
	m.mu.Unlock()

	for _, c := range initialCols {
		if _, err := m.AddNoCodeColumn(ctx, tableName, c, nil); err != nil {
			return NoCodeTable{}, err
		}
	}
	if m.ddlPG.Enabled() {
		_ = m.syncNoCodeMetadataFromPG(ctx)
	}
	out, _ := m.GetNoCodeTable(tableName)
	return out, nil
}

// AddNoCodeColumn invokes ONLY the controlled SECURITY DEFINER `nocode_add_or_update_column` function
// and optionally binds ANY (templateId, cmdHex, fieldKey) protocol slot to the column (#14, #32 Extra #2).
func (m *Manager) AddNoCodeColumn(ctx context.Context, tableName string, col NoCodeColumn, bind *FieldMapping) (NoCodeColumn, error) {
	tableName = strings.ToLower(strings.TrimSpace(tableName))
	col.ColKey = strings.ToLower(strings.TrimSpace(col.ColKey))
	if err := ValidateSQLIdentifier(tableName); err != nil {
		return NoCodeColumn{}, err
	}
	if err := ValidateSQLIdentifier(col.ColKey); err != nil {
		return NoCodeColumn{}, err
	}

	m.mu.RLock()
	_, tableRegistered := m.tables[tableName]
	m.mu.RUnlock()
	if !tableRegistered {
		return NoCodeColumn{}, fmt.Errorf("%w: table %q is not registered in nocode_tables", ErrNotFound, tableName)
	}

	col.TableName = tableName
	col.DataType = normalizeNoCodeDataType(col.DataType)
	if strings.TrimSpace(col.DisplayName) == "" {
		col.DisplayName = col.ColKey
	}
	now := time.Now().UTC()
	col.UpdatedAt = now
	if col.SortOrder == 0 {
		col.SortOrder = 100
	}

	if m.ddlPG.Enabled() {
		if !m.IsDBConnected() {
			return NoCodeColumn{}, ErrDatabaseUnavailable
		}
		if _, err := m.ddlPG.Exec(ctx, `SELECT public.nocode_add_or_update_column($1, $2, $3, $4, $5, $6)`,
			tableName, col.ColKey, col.DisplayName, col.DataType, col.Unit, col.SortOrder); err != nil {
			return NoCodeColumn{}, err
		}
	}

	m.mu.Lock()
	tbl := m.tables[tableName]
	found := false
	for i := range tbl.Columns {
		if tbl.Columns[i].ColKey == col.ColKey {
			col.ID = tbl.Columns[i].ID
			tbl.Columns[i] = col
			found = true
			break
		}
	}
	if !found {
		m.nextColumnID++
		col.ID = m.nextColumnID
		tbl.Columns = append(tbl.Columns, col)
	}
	tbl.UpdatedAt = now
	m.tables[tableName] = tbl
	m.mu.Unlock()

	if bind != nil && strings.TrimSpace(bind.FieldKey) != "" {
		fm := *bind
		fm.TargetTable = tableName
		fm.TargetColumn = col.ColKey
		if _, err := m.UpsertMapping(ctx, fm); err != nil {
			return col, err
		}
	}
	if m.ddlPG.Enabled() {
		_ = m.syncNoCodeMetadataFromPG(ctx)
	}
	return col, nil
}

// PatchNoCodeColumn updates displayName, unit, sortOrder, or safely renames a non-core column on a registered no-code table.
// Changing an existing column's dataType is explicitly rejected with ErrColumnTypeImmutable (HTTP 400 UNSUPPORTED_COLUMN_TYPE_CHANGE, #7).
func (m *Manager) PatchNoCodeColumn(ctx context.Context, tableName string, colKey string, newColKey string, displayName *string, dataType *string, unit *string, sortOrder *int) (NoCodeColumn, error) {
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
		if protectedCoreColumns[colKey] || protectedCoreColumns[targetKey] {
			return NoCodeColumn{}, fmt.Errorf("%w: core column %q cannot be renamed", ErrInvalidIdentifier, colKey)
		}
	}

	m.mu.RLock()
	tbl, ok := m.tables[tableName]
	if !ok {
		m.mu.RUnlock()
		return NoCodeColumn{}, ErrNotFound
	}
	idx := -1
	var col NoCodeColumn
	for i := range tbl.Columns {
		if tbl.Columns[i].ColKey == colKey {
			idx = i
			col = tbl.Columns[i]
			break
		}
	}
	m.mu.RUnlock()
	if idx < 0 {
		return NoCodeColumn{}, ErrNotFound
	}

	if dataType != nil && strings.TrimSpace(*dataType) != "" {
		reqType := normalizeNoCodeDataType(*dataType)
		curType := normalizeNoCodeDataType(col.DataType)
		if reqType != curType {
			return NoCodeColumn{}, fmt.Errorf("%w: column %s.%s is %q and cannot be altered to %q", ErrColumnTypeImmutable, tableName, colKey, curType, reqType)
		}
	}

	if displayName != nil && strings.TrimSpace(*displayName) != "" {
		col.DisplayName = strings.TrimSpace(*displayName)
	}
	if unit != nil {
		col.Unit = strings.TrimSpace(*unit)
	}
	if sortOrder != nil {
		col.SortOrder = *sortOrder
	}
	now := time.Now().UTC()

	if m.ddlPG.Enabled() {
		if !m.IsDBConnected() {
			return NoCodeColumn{}, ErrDatabaseUnavailable
		}
		if targetKey == colKey {
			if _, err := m.ddlPG.Exec(ctx, `SELECT public.nocode_add_or_update_column($1, $2, $3, $4, $5, $6)`,
				tableName, colKey, col.DisplayName, col.DataType, col.Unit, col.SortOrder); err != nil {
				return NoCodeColumn{}, err
			}
		} else {
			if _, err := m.ddlPG.Exec(ctx, fmt.Sprintf("ALTER TABLE public.%s RENAME COLUMN %s TO %s", tableName, colKey, targetKey)); err != nil {
				return NoCodeColumn{}, err
			}
			_, _ = m.ddlPG.Exec(ctx, `UPDATE public.field_mappings SET target_column = $1, updated_at = $2 WHERE target_table = $3 AND target_column = $4`,
				targetKey, now, tableName, colKey)
			if _, err := m.ddlPG.Exec(ctx, `
				UPDATE public.nocode_columns
				SET col_key = $1, display_name = $2, unit = $3, sort_order = $4, updated_at = $5
				WHERE table_name = $6 AND col_key = $7
			`, targetKey, col.DisplayName, col.Unit, col.SortOrder, now, tableName, colKey); err != nil {
				return NoCodeColumn{}, err
			}
		}
	}

	m.mu.Lock()
	if tblCur, ok2 := m.tables[tableName]; ok2 {
		for i := range tblCur.Columns {
			if tblCur.Columns[i].ColKey == colKey {
				col.ColKey = targetKey
				col.UpdatedAt = now
				tblCur.Columns[i] = col
				break
			}
		}
		tblCur.UpdatedAt = now
		m.tables[tableName] = tblCur
	}
	if targetKey != colKey {
		for i := range m.mappings {
			if m.mappings[i].TargetTable == tableName && m.mappings[i].TargetColumn == colKey {
				m.mappings[i].TargetColumn = targetKey
			}
		}
	}
	m.mu.Unlock()
	return col, nil
}

// UpdateStoragePolicy updates the combined decoupled persistence policy for tableName.
func (m *Manager) UpdateStoragePolicy(ctx context.Context, tableName string, policy StoragePolicy) (NoCodeTable, error) {
	tableName = strings.ToLower(strings.TrimSpace(tableName))
	if err := ValidateSQLIdentifier(tableName); err != nil {
		return NoCodeTable{}, err
	}
	norm := normalizePolicy(policy)
	now := time.Now().UTC()

	m.mu.RLock()
	_, exists := m.tables[tableName]
	m.mu.RUnlock()
	if !exists {
		return NoCodeTable{}, ErrNotFound
	}

	if m.ddlPG.Enabled() {
		if !m.IsDBConnected() {
			return NoCodeTable{}, ErrDatabaseUnavailable
		}
		pBytes, _ := json.Marshal(norm)
		if _, err := m.ddlPG.Exec(ctx, `UPDATE public.nocode_tables SET storage_policy = $1::jsonb, updated_at = $2 WHERE table_name = $3`,
			string(pBytes), now, tableName); err != nil {
			return NoCodeTable{}, err
		}
	}

	m.mu.Lock()
	tbl := m.tables[tableName]
	tbl.StoragePolicy = norm
	tbl.UpdatedAt = now
	m.tables[tableName] = tbl
	m.mu.Unlock()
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

// UpsertMapping creates or updates a protocol field mapping across ANY templateId and cmdHex (#14).
func (m *Manager) UpsertMapping(ctx context.Context, fm FieldMapping) (FieldMapping, error) {
	fm.TargetTable = strings.ToLower(strings.TrimSpace(fm.TargetTable))
	if fm.TargetTable == "" {
		fm.TargetTable = "telemetry_records"
	}
	fm.TargetColumn = strings.ToLower(strings.TrimSpace(fm.TargetColumn))
	if fm.TargetColumn == "" {
		fm.TargetColumn = strings.ToLower(strings.TrimSpace(fm.FieldKey))
	}
	fm.FieldKey = strings.TrimSpace(fm.FieldKey)
	if fm.FieldKey == "" {
		return FieldMapping{}, fmt.Errorf("%w: fieldKey is required", ErrInvalidIdentifier)
	}
	if err := ValidateSQLIdentifier(fm.TargetTable); err != nil {
		return FieldMapping{}, err
	}
	if err := ValidateSQLIdentifier(fm.TargetColumn); err != nil {
		return FieldMapping{}, err
	}
	if strings.TrimSpace(fm.TemplateID) == "" {
		fm.TemplateID = protocol.DefaultTemplate14ID
	}
	if code, err := protocol.ParseUint16Hex(fm.CmdHex); err == nil {
		fm.CmdHex = protocol.FormatCmdHex(code)
	} else if strings.TrimSpace(fm.CmdHex) == "" {
		if strings.EqualFold(fm.TemplateID, protocol.DefaultTemplate10ID) {
			fm.CmdHex = protocol.FormatCmdHex(protocol.CmdLegacyReport4)
		} else {
			fm.CmdHex = protocol.FormatCmdHex(protocol.CmdTelemetryReport14)
		}
	}
	if fm.TargetColumn == "lon" || fm.TargetColumn == "lat" {
		fm.SyncToLedgerGPS = true
	}
	fm.UpdatedAt = time.Now().UTC()

	if m.ddlPG.Enabled() {
		if !m.IsDBConnected() {
			return FieldMapping{}, ErrDatabaseUnavailable
		}
		rows, err := m.ddlPG.Query(ctx, `
			INSERT INTO public.field_mappings (template_id, cmd_hex, field_key, target_table, target_column, sync_to_ledger_gps, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (template_id, cmd_hex, field_key, target_table, target_column) DO UPDATE SET
				sync_to_ledger_gps = EXCLUDED.sync_to_ledger_gps,
				updated_at = EXCLUDED.updated_at
			RETURNING id
		`, fm.TemplateID, fm.CmdHex, fm.FieldKey, fm.TargetTable, fm.TargetColumn, fm.SyncToLedgerGPS, fm.UpdatedAt)
		if err != nil {
			return FieldMapping{}, err
		}
		if len(rows.Rows) > 0 && len(rows.Rows[0]) > 0 {
			fm.ID = derefInt64(rows.Rows[0][0])
		}
	}

	m.mu.Lock()
	updated := false
	for i := range m.mappings {
		cur := m.mappings[i]
		if (fm.ID > 0 && cur.ID == fm.ID) ||
			(cur.TemplateID == fm.TemplateID && sameCmdHex(cur.CmdHex, fm.CmdHex) && cur.FieldKey == fm.FieldKey && cur.TargetTable == fm.TargetTable && cur.TargetColumn == fm.TargetColumn) {
			if fm.ID == 0 {
				fm.ID = cur.ID
			}
			m.mappings[i] = fm
			updated = true
			break
		}
	}
	if !updated {
		if fm.ID == 0 {
			m.nextMappingID++
			fm.ID = m.nextMappingID
		} else if fm.ID > m.nextMappingID {
			m.nextMappingID = fm.ID
		}
		m.mappings = append(m.mappings, fm)
	}
	m.mu.Unlock()
	return fm, nil
}

// DeleteMapping removes a field mapping by ID.
func (m *Manager) DeleteMapping(ctx context.Context, id int64) error {
	if m.ddlPG.Enabled() {
		if !m.IsDBConnected() {
			return ErrDatabaseUnavailable
		}
		if _, err := m.ddlPG.Exec(ctx, `DELETE FROM public.field_mappings WHERE id = $1`, id); err != nil {
			return err
		}
	}
	m.mu.Lock()
	filtered := m.mappings[:0]
	found := false
	for _, item := range m.mappings {
		if item.ID == id {
			found = true
			continue
		}
		filtered = append(filtered, item)
	}
	m.mappings = filtered
	m.mu.Unlock()
	if !found && !m.ddlPG.Enabled() {
		return ErrNotFound
	}
	return nil
}

// --- Relational Ledgers CRUD (projects, sites, terminals, maintenance_records) via RLS-Enforced appPG (#3, #17, #32) ---

// ListLedger returns RBAC-scoped ledger items for entity ("projects" | "sites" | "terminals" | "maintenance_records").
// When PostgreSQL is enabled, executes via iot_app (`QueryAsAccount`) so PostgreSQL FORCE ROW LEVEL SECURITY filters at the DB layer!
func (m *Manager) ListLedger(ctx context.Context, account string, entity string) (any, error) {
	if m.appPG.Enabled() {
		return m.listLedgerFromPG(ctx, account, entity)
	}
	return m.listLedgerInMemory(account, entity)
}

func (m *Manager) listLedgerFromPG(ctx context.Context, account string, entity string) (any, error) {
	qCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	switch entity {
	case "projects":
		rows, err := m.appPG.QueryAsAccount(qCtx, account, `
			SELECT id, code, name, region, owner_org, remark, created_at, updated_at
			FROM public.projects
			ORDER BY id ASC
		`)
		if err != nil {
			return nil, err
		}
		list := make([]Project, 0, len(rows.Rows))
		for _, r := range rows.MapRows() {
			ca, _ := parseFlexibleTime(derefStr(r["created_at"]))
			ua, _ := parseFlexibleTime(derefStr(r["updated_at"]))
			list = append(list, Project{
				ID:        derefInt64(r["id"]),
				Code:      derefStr(r["code"]),
				Name:      derefStr(r["name"]),
				Region:    derefStr(r["region"]),
				OwnerOrg:  derefStr(r["owner_org"]),
				Remark:    derefStr(r["remark"]),
				CreatedAt: ca,
				UpdatedAt: ua,
			})
		}
		return list, nil

	case "sites":
		rows, err := m.appPG.QueryAsAccount(qCtx, account, `
			SELECT s.id, s.project_id, COALESCE(p.name, '') AS project_name, s.code, s.name, s.address, s.site_group, s.contact_person, s.created_at, s.updated_at
			FROM public.sites s
			LEFT JOIN public.projects p ON p.id = s.project_id
			ORDER BY s.id ASC
		`)
		if err != nil {
			return nil, err
		}
		list := make([]Site, 0, len(rows.Rows))
		for _, r := range rows.MapRows() {
			ca, _ := parseFlexibleTime(derefStr(r["created_at"]))
			ua, _ := parseFlexibleTime(derefStr(r["updated_at"]))
			list = append(list, Site{
				ID:            derefInt64(r["id"]),
				ProjectID:     derefInt64(r["project_id"]),
				ProjectName:   derefStr(r["project_name"]),
				Code:          derefStr(r["code"]),
				Name:          derefStr(r["name"]),
				Address:       derefStr(r["address"]),
				SiteGroup:     derefStr(r["site_group"]),
				ContactPerson: derefStr(r["contact_person"]),
				CreatedAt:     ca,
				UpdatedAt:     ua,
			})
		}
		return list, nil

	case "terminals":
		rows, err := m.appPG.QueryAsAccount(qCtx, account, `
			SELECT t.id, t.device_addr, t.name, COALESCE(t.project_id, 0) AS project_id, COALESCE(p.name, '') AS project_name,
			       COALESCE(t.site_id, 0) AS site_id, COALESCE(s.name, '') AS site_name, COALESCE(s.site_group, '') AS site_group,
			       t.protocol_version, COALESCE(t.template_id, '') AS template_id,
			       t.lon, t.lat, t.coord_system, t.manual_coord_override, t.location_updated_at,
			       t.online_status, t.last_seen_at, t.latest_metrics, t.firmware_ver, t.remark, t.created_at, t.updated_at
			FROM public.terminals t
			LEFT JOIN public.sites s ON s.id = t.site_id
			LEFT JOIN public.projects p ON p.id = COALESCE(t.project_id, s.project_id)
			ORDER BY t.device_addr ASC
		`)
		if err != nil {
			return nil, err
		}
		list := make([]TerminalLedger, 0, len(rows.Rows))
		for _, r := range rows.MapRows() {
			tl := parseTerminalLedgerMapRow(r)
			if live, ok := m.hub.GetTerminal(tl.DeviceAddr); ok {
				tl.OnlineStatus = live.OnlineStatus
				if live.LastSeenAt != nil && (tl.LastSeenAt == nil || live.LastSeenAt.After(*tl.LastSeenAt)) {
					tl.LastSeenAt = live.LastSeenAt
				}
				if len(live.LatestMetrics) > 0 {
					tl.LatestMetrics = live.LatestMetrics
				}
				if !tl.ManualCoordOverride && live.Lon != nil && live.Lat != nil {
					tl.Lon = cloneFloat64Ptr(live.Lon)
					tl.Lat = cloneFloat64Ptr(live.Lat)
					tl.HasGPS = true
					tl.LocationSource = "gps_auto"
					tl.LocationUpdatedAt = live.LocationUpdatedAt
				}
			}
			list = append(list, tl)
		}
		return list, nil

	case "maintenance_records":
		rows, err := m.appPG.QueryAsAccount(qCtx, account, `
			SELECT mr.id, mr.terminal_id, COALESCE(t.device_addr, '') AS device_addr, COALESCE(t.name, '') AS terminal_name,
			       COALESCE(mr.site_id, t.site_id, 0) AS site_id, COALESCE(s.name, '') AS site_name, COALESCE(s.site_group, '') AS site_group,
			       mr.maintainer, mr.record_type, mr.summary, mr.handled_at, mr.created_at
			FROM public.maintenance_records mr
			LEFT JOIN public.terminals t ON t.id = mr.terminal_id
			LEFT JOIN public.sites s ON s.id = COALESCE(mr.site_id, t.site_id)
			ORDER BY mr.handled_at DESC, mr.id DESC
		`)
		if err != nil {
			return nil, err
		}
		list := make([]MaintenanceRecord, 0, len(rows.Rows))
		for _, r := range rows.MapRows() {
			ha, _ := parseFlexibleTime(derefStr(r["handled_at"]))
			ca, _ := parseFlexibleTime(derefStr(r["created_at"]))
			list = append(list, MaintenanceRecord{
				ID:           derefInt64(r["id"]),
				TerminalID:   derefInt64(r["terminal_id"]),
				DeviceAddr:   protocol.NormalizeDeviceAddr(derefStr(r["device_addr"])),
				TerminalName: derefStr(r["terminal_name"]),
				SiteID:       derefInt64(r["site_id"]),
				SiteName:     derefStr(r["site_name"]),
				SiteGroup:    derefStr(r["site_group"]),
				Maintainer:   derefStr(r["maintainer"]),
				RecordType:   derefStr(r["record_type"]),
				Summary:      derefStr(r["summary"]),
				HandledAt:    ha,
				CreatedAt:    ca,
			})
		}
		return list, nil

	default:
		return nil, fmt.Errorf("unknown ledger entity %q", entity)
	}
}

func (m *Manager) listLedgerInMemory(account string, entity string) (any, error) {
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
			if !snapshot.IsSiteGroupAllowed(allowedGrp, s.SiteGroup) {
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
			if !snapshot.IsSiteGroupAllowed(allowedGrp, grp) {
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
				if !t.ManualCoordOverride && live.Lon != nil && live.Lat != nil {
					t.Lon = cloneFloat64Ptr(live.Lon)
					t.Lat = cloneFloat64Ptr(live.Lat)
					t.LocationUpdatedAt = live.LocationUpdatedAt
				}
			}
			t.HasGPS = t.Lon != nil && t.Lat != nil && protocol.IsValidGPS(*t.Lon, *t.Lat)
			t.LocationSource = locationSourceFor(t.Lon, t.Lat, t.ManualCoordOverride)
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
			if !snapshot.IsSiteGroupAllowed(allowedGrp, grp) {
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

// CreateLedger creates a row in projects, sites, terminals, or maintenance_records using RETURNING id (#32 Extra #4)
// and enforcing both app-level RBAC and PostgreSQL iot_app FORCE ROW LEVEL SECURITY (#3).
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
		if strings.TrimSpace(p.Name) == "" {
			p.Name = "新建项目"
		}
		if strings.TrimSpace(p.Code) == "" {
			p.Code = fmt.Sprintf("PRJ-%d", now.UnixMilli()%1000000)
		}
		p.CreatedAt = now
		p.UpdatedAt = now

		if m.appPG.Enabled() {
			rows, err := m.appPG.QueryAsAccount(ctx, account, `
				INSERT INTO public.projects (code, name, region, owner_org, remark, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6, $6)
				RETURNING id
			`, p.Code, p.Name, p.Region, p.OwnerOrg, p.Remark, now)
			if err != nil {
				return nil, mapRLSError(err)
			}
			if len(rows.Rows) > 0 && len(rows.Rows[0]) > 0 {
				p.ID = derefInt64(rows.Rows[0][0])
			}
		}

		m.mu.Lock()
		if p.ID == 0 {
			m.nextProjectID++
			p.ID = m.nextProjectID
		} else if p.ID > m.nextProjectID {
			m.nextProjectID = p.ID
		}
		m.projects[p.ID] = p
		m.mu.Unlock()
		return p, nil

	case "sites":
		var s Site
		if err := json.Unmarshal(rawJSON, &s); err != nil {
			return nil, err
		}
		if s.SiteGroup == "" {
			if allowedGrp != snapshot.SiteGroupAll && allowedGrp != "" {
				s.SiteGroup = allowedGrp
			} else {
				s.SiteGroup = snapshot.SiteGroupA
			}
		} else {
			s.SiteGroup = strings.ToUpper(strings.TrimSpace(s.SiteGroup))
		}
		if !snapshot.IsSiteGroupAllowed(allowedGrp, s.SiteGroup) {
			return nil, ErrForbiddenSiteGroup
		}
		if strings.TrimSpace(s.Name) == "" {
			s.Name = "新建站点"
		}
		if strings.TrimSpace(s.Code) == "" {
			s.Code = fmt.Sprintf("SITE-%d", now.UnixMilli()%1000000)
		}
		m.mu.RLock()
		if s.ProjectID == 0 {
			for _, st := range m.sites {
				if strings.EqualFold(st.SiteGroup, s.SiteGroup) {
					s.ProjectID = st.ProjectID
					break
				}
			}
			if s.ProjectID == 0 {
				s.ProjectID = 1
			}
		}
		s.ProjectName = m.projects[s.ProjectID].Name
		m.mu.RUnlock()
		s.CreatedAt = now
		s.UpdatedAt = now

		if m.appPG.Enabled() {
			rows, err := m.appPG.QueryAsAccount(ctx, account, `
				INSERT INTO public.sites (project_id, code, name, address, site_group, contact_person, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $7)
				RETURNING id
			`, s.ProjectID, s.Code, s.Name, s.Address, s.SiteGroup, s.ContactPerson, now)
			if err != nil {
				return nil, mapRLSError(err)
			}
			if len(rows.Rows) > 0 && len(rows.Rows[0]) > 0 {
				s.ID = derefInt64(rows.Rows[0][0])
			}
		}

		m.mu.Lock()
		if s.ID == 0 {
			m.nextSiteID++
			s.ID = m.nextSiteID
		} else if s.ID > m.nextSiteID {
			m.nextSiteID = s.ID
		}
		m.sites[s.ID] = s
		m.mu.Unlock()
		return s, nil

	case "terminals":
		var t TerminalLedger
		if err := json.Unmarshal(rawJSON, &t); err != nil {
			return nil, err
		}
		t.DeviceAddr = protocol.NormalizeDeviceAddr(t.DeviceAddr)
		if t.DeviceAddr == "" {
			return nil, errors.New("deviceAddr is required")
		}
		if strings.TrimSpace(t.Name) == "" {
			t.Name = "终端 " + t.DeviceAddr
		}

		m.mu.RLock()
		if t.SiteID == 0 {
			for _, s := range m.sites {
				if snapshot.IsSiteGroupAllowed(allowedGrp, s.SiteGroup) {
					t.SiteID = s.ID
					t.ProjectID = s.ProjectID
					break
				}
			}
		}
		site, hasSite := m.sites[t.SiteID]
		if hasSite && !snapshot.IsSiteGroupAllowed(allowedGrp, site.SiteGroup) {
			m.mu.RUnlock()
			return nil, ErrForbiddenSiteGroup
		}
		if t.ProjectID == 0 && hasSite {
			t.ProjectID = site.ProjectID
		}
		prjName := m.projects[t.ProjectID].Name
		m.mu.RUnlock()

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
		if t.Lon != nil && t.Lat != nil && protocol.IsValidGPS(*t.Lon, *t.Lat) {
			alignedLon, alignedLat := protocol.AlignToWGS84(*t.Lon, *t.Lat, t.CoordSystem)
			t.Lon = &alignedLon
			t.Lat = &alignedLat
			t.HasGPS = true
			t.LocationSource = locationSourceFor(t.Lon, t.Lat, t.ManualCoordOverride)
			t.CoordSystem = "WGS84"
			t.LocationUpdatedAt = &now
		} else {
			t.Lon = nil
			t.Lat = nil
			t.HasGPS = false
			t.LocationSource = "unknown"
			t.LocationUpdatedAt = nil
		}
		if t.FirmwareVer == "" {
			t.FirmwareVer = "v2.4.1"
		}
		t.SiteGroup = site.SiteGroup
		t.SiteName = site.Name
		t.ProjectName = prjName
		t.CreatedAt = now
		t.UpdatedAt = now

		if m.appPG.Enabled() {
			rows, err := m.appPG.QueryAsAccount(ctx, account, `
				INSERT INTO public.terminals (
					device_addr, name, project_id, site_id, protocol_version, template_id,
					lon, lat, coord_system, manual_coord_override, location_updated_at,
					online_status, firmware_ver, remark, created_at, updated_at
				)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$15)
				RETURNING id
			`, t.DeviceAddr, t.Name, nullZeroID(t.ProjectID), nullZeroID(t.SiteID), t.ProtocolVersion, t.TemplateID,
				t.Lon, t.Lat, t.CoordSystem, t.ManualCoordOverride, t.LocationUpdatedAt,
				t.OnlineStatus, t.FirmwareVer, t.Remark, now)
			if err != nil {
				return nil, mapRLSError(err)
			}
			if len(rows.Rows) > 0 && len(rows.Rows[0]) > 0 {
				t.ID = derefInt64(rows.Rows[0][0])
			}
		}

		m.mu.Lock()
		if t.ID == 0 {
			m.nextTerminalID++
			t.ID = m.nextTerminalID
		} else if t.ID > m.nextTerminalID {
			m.nextTerminalID = t.ID
		}
		m.terminals[t.ID] = t
		m.terminalIDByAddr[t.DeviceAddr] = t.ID
		m.mu.Unlock()

		m.syncSingleHubTerminal(t)
		return t, nil

	case "maintenance_records":
		var r MaintenanceRecord
		if err := json.Unmarshal(rawJSON, &r); err != nil {
			return nil, err
		}
		m.mu.RLock()
		if r.TerminalID == 0 && r.DeviceAddr != "" {
			r.TerminalID = m.terminalIDByAddr[protocol.NormalizeDeviceAddr(r.DeviceAddr)]
		}
		term := m.terminals[r.TerminalID]
		if r.SiteID == 0 {
			r.SiteID = term.SiteID
		}
		site, hasSite := m.sites[r.SiteID]
		m.mu.RUnlock()

		if hasSite && !snapshot.IsSiteGroupAllowed(allowedGrp, site.SiteGroup) {
			return nil, ErrForbiddenSiteGroup
		}
		if r.HandledAt.IsZero() {
			r.HandledAt = now
		}
		if strings.TrimSpace(r.Maintainer) == "" {
			r.Maintainer = account
		}
		if strings.TrimSpace(r.RecordType) == "" {
			r.RecordType = "routine"
		}
		r.CreatedAt = now
		r.SiteGroup = site.SiteGroup
		r.SiteName = site.Name
		if term.DeviceAddr != "" {
			r.DeviceAddr = term.DeviceAddr
		} else {
			r.DeviceAddr = protocol.NormalizeDeviceAddr(r.DeviceAddr)
		}
		r.TerminalName = term.Name

		if m.appPG.Enabled() {
			rows, err := m.appPG.QueryAsAccount(ctx, account, `
				INSERT INTO public.maintenance_records (terminal_id, site_id, maintainer, record_type, summary, handled_at, created_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7)
				RETURNING id
			`, r.TerminalID, nullZeroID(r.SiteID), r.Maintainer, r.RecordType, r.Summary, r.HandledAt, now)
			if err != nil {
				return nil, mapRLSError(err)
			}
			if len(rows.Rows) > 0 && len(rows.Rows[0]) > 0 {
				r.ID = derefInt64(rows.Rows[0][0])
			}
		}

		m.mu.Lock()
		if r.ID == 0 {
			m.nextMaintID++
			r.ID = m.nextMaintID
		} else if r.ID > m.nextMaintID {
			m.nextMaintID = r.ID
		}
		m.maintenanceRecords[r.ID] = r
		m.mu.Unlock()
		return r, nil

	default:
		return nil, fmt.Errorf("unknown ledger entity %q", entity)
	}
}

// UpdateLedger updates an existing ledger row enforcing RBAC site-group isolation and PostgreSQL FORCE RLS.
func (m *Manager) UpdateLedger(ctx context.Context, account string, entity string, id int64, rawJSON []byte) (any, error) {
	allowedGrp := m.hub.AllowedSiteGroup(account)
	now := time.Now().UTC()

	switch entity {
	case "projects":
		if allowedGrp != snapshot.SiteGroupAll {
			return nil, ErrForbiddenSiteGroup
		}
		m.mu.RLock()
		cur, ok := m.projects[id]
		m.mu.RUnlock()
		if !ok && !m.appPG.Enabled() {
			return nil, ErrNotFound
		}
		if err := json.Unmarshal(rawJSON, &cur); err != nil {
			return nil, err
		}
		cur.ID = id
		cur.UpdatedAt = now

		if m.appPG.Enabled() {
			rows, err := m.appPG.QueryAsAccount(ctx, account, `
				UPDATE public.projects
				SET code=$1, name=$2, region=$3, owner_org=$4, remark=$5, updated_at=$6
				WHERE id=$7
				RETURNING id
			`, cur.Code, cur.Name, cur.Region, cur.OwnerOrg, cur.Remark, now, id)
			if err != nil {
				return nil, mapRLSError(err)
			}
			if len(rows.Rows) == 0 {
				return nil, ErrNotFound
			}
		}

		m.mu.Lock()
		m.projects[id] = cur
		m.mu.Unlock()
		return cur, nil

	case "sites":
		m.mu.RLock()
		cur, ok := m.sites[id]
		m.mu.RUnlock()
		if !ok && !m.appPG.Enabled() {
			return nil, ErrNotFound
		}
		if ok && !snapshot.IsSiteGroupAllowed(allowedGrp, cur.SiteGroup) {
			return nil, ErrForbiddenSiteGroup
		}
		if err := json.Unmarshal(rawJSON, &cur); err != nil {
			return nil, err
		}
		if !snapshot.IsSiteGroupAllowed(allowedGrp, cur.SiteGroup) {
			return nil, ErrForbiddenSiteGroup
		}
		cur.ID = id
		cur.UpdatedAt = now

		if m.appPG.Enabled() {
			rows, err := m.appPG.QueryAsAccount(ctx, account, `
				UPDATE public.sites
				SET project_id=$1, code=$2, name=$3, address=$4, site_group=$5, contact_person=$6, updated_at=$7
				WHERE id=$8
				RETURNING id
			`, cur.ProjectID, cur.Code, cur.Name, cur.Address, cur.SiteGroup, cur.ContactPerson, now, id)
			if err != nil {
				return nil, mapRLSError(err)
			}
			if len(rows.Rows) == 0 {
				return nil, ErrNotFound
			}
		}

		m.mu.Lock()
		cur.ProjectName = m.projects[cur.ProjectID].Name
		m.sites[id] = cur
		m.mu.Unlock()
		m.syncHubTerminals()
		return cur, nil

	case "terminals":
		m.mu.RLock()
		cur, ok := m.terminals[id]
		origSite := m.sites[cur.SiteID]
		m.mu.RUnlock()
		if !ok && !m.appPG.Enabled() {
			return nil, ErrNotFound
		}
		if ok && origSite.SiteGroup != "" && !snapshot.IsSiteGroupAllowed(allowedGrp, origSite.SiteGroup) {
			return nil, ErrForbiddenSiteGroup
		}
		oldAddr := cur.DeviceAddr

		// Check if rawJSON explicitly clears lon/lat to null
		var rawFields map[string]json.RawMessage
		_ = json.Unmarshal(rawJSON, &rawFields)

		if err := json.Unmarshal(rawJSON, &cur); err != nil {
			return nil, err
		}
		if rawLon, hasLonKey := rawFields["lon"]; hasLonKey && string(bytes.TrimSpace(rawLon)) == "null" {
			cur.Lon = nil
		}
		if rawLat, hasLatKey := rawFields["lat"]; hasLatKey && string(bytes.TrimSpace(rawLat)) == "null" {
			cur.Lat = nil
		}

		cur.DeviceAddr = protocol.NormalizeDeviceAddr(cur.DeviceAddr)
		m.mu.RLock()
		newSite, hasNewSite := m.sites[cur.SiteID]
		prjName := m.projects[cur.ProjectID].Name
		m.mu.RUnlock()
		if hasNewSite && !snapshot.IsSiteGroupAllowed(allowedGrp, newSite.SiteGroup) {
			return nil, ErrForbiddenSiteGroup
		}

		cur.ID = id
		if cur.CoordSystem == "" {
			cur.CoordSystem = "WGS84"
		}
		if cur.Lon != nil && cur.Lat != nil && protocol.IsValidGPS(*cur.Lon, *cur.Lat) {
			aLon, aLat := protocol.AlignToWGS84(*cur.Lon, *cur.Lat, cur.CoordSystem)
			cur.Lon = &aLon
			cur.Lat = &aLat
			cur.CoordSystem = "WGS84"
			cur.HasGPS = true
			cur.LocationSource = locationSourceFor(cur.Lon, cur.Lat, cur.ManualCoordOverride)
			cur.LocationUpdatedAt = &now
		} else {
			cur.Lon = nil
			cur.Lat = nil
			cur.HasGPS = false
			cur.LocationSource = "unknown"
			cur.LocationUpdatedAt = nil
		}
		cur.SiteGroup = newSite.SiteGroup
		cur.SiteName = newSite.Name
		cur.ProjectName = prjName
		cur.UpdatedAt = now

		if m.appPG.Enabled() {
			rows, err := m.appPG.QueryAsAccount(ctx, account, `
				UPDATE public.terminals
				SET device_addr=$1, name=$2, project_id=$3, site_id=$4, protocol_version=$5, template_id=$6,
				    lon=$7, lat=$8, coord_system=$9, manual_coord_override=$10, location_updated_at=$11,
				    online_status=$12, firmware_ver=$13, remark=$14, updated_at=$15
				WHERE id=$16
				RETURNING id
			`, cur.DeviceAddr, cur.Name, nullZeroID(cur.ProjectID), nullZeroID(cur.SiteID), cur.ProtocolVersion, cur.TemplateID,
				cur.Lon, cur.Lat, cur.CoordSystem, cur.ManualCoordOverride, cur.LocationUpdatedAt,
				cur.OnlineStatus, cur.FirmwareVer, cur.Remark, now, id)
			if err != nil {
				return nil, mapRLSError(err)
			}
			if len(rows.Rows) == 0 {
				return nil, ErrNotFound
			}
		}

		m.mu.Lock()
		if oldAddr != "" && oldAddr != cur.DeviceAddr {
			delete(m.terminalIDByAddr, oldAddr)
		}
		m.terminals[id] = cur
		m.terminalIDByAddr[cur.DeviceAddr] = id
		m.mu.Unlock()

		if oldAddr != "" && oldAddr != cur.DeviceAddr {
			m.hub.RemoveTerminal(oldAddr)
		}
		m.syncSingleHubTerminal(cur)
		return cur, nil

	case "maintenance_records":
		m.mu.RLock()
		cur, ok := m.maintenanceRecords[id]
		site := m.sites[cur.SiteID]
		m.mu.RUnlock()
		if !ok && !m.appPG.Enabled() {
			return nil, ErrNotFound
		}
		if ok && site.SiteGroup != "" && !snapshot.IsSiteGroupAllowed(allowedGrp, site.SiteGroup) {
			return nil, ErrForbiddenSiteGroup
		}
		if err := json.Unmarshal(rawJSON, &cur); err != nil {
			return nil, err
		}
		cur.ID = id

		if m.appPG.Enabled() {
			rows, err := m.appPG.QueryAsAccount(ctx, account, `
				UPDATE public.maintenance_records
				SET terminal_id=$1, site_id=$2, maintainer=$3, record_type=$4, summary=$5, handled_at=$6
				WHERE id=$7
				RETURNING id
			`, cur.TerminalID, nullZeroID(cur.SiteID), cur.Maintainer, cur.RecordType, cur.Summary, cur.HandledAt, id)
			if err != nil {
				return nil, mapRLSError(err)
			}
			if len(rows.Rows) == 0 {
				return nil, ErrNotFound
			}
		}

		m.mu.Lock()
		m.maintenanceRecords[id] = cur
		m.mu.Unlock()
		return cur, nil

	default:
		return nil, fmt.Errorf("unknown ledger entity %q", entity)
	}
}

// DeleteLedger removes a ledger row enforcing RBAC site-group isolation and PostgreSQL FORCE RLS.
func (m *Manager) DeleteLedger(ctx context.Context, account string, entity string, id int64) error {
	allowedGrp := m.hub.AllowedSiteGroup(account)

	switch entity {
	case "projects":
		if allowedGrp != snapshot.SiteGroupAll {
			return ErrForbiddenSiteGroup
		}
		if m.appPG.Enabled() {
			rows, err := m.appPG.QueryAsAccount(ctx, account, `DELETE FROM public.projects WHERE id = $1 RETURNING id`, id)
			if err != nil {
				return mapRLSError(err)
			}
			if len(rows.Rows) == 0 {
				return ErrNotFound
			}
		}
		m.mu.Lock()
		if _, ok := m.projects[id]; !ok && !m.appPG.Enabled() {
			m.mu.Unlock()
			return ErrNotFound
		}
		delete(m.projects, id)
		m.mu.Unlock()
		return nil

	case "sites":
		m.mu.RLock()
		cur, ok := m.sites[id]
		m.mu.RUnlock()
		if ok && !snapshot.IsSiteGroupAllowed(allowedGrp, cur.SiteGroup) {
			return ErrForbiddenSiteGroup
		}
		if m.appPG.Enabled() {
			rows, err := m.appPG.QueryAsAccount(ctx, account, `DELETE FROM public.sites WHERE id = $1 RETURNING id`, id)
			if err != nil {
				return mapRLSError(err)
			}
			if len(rows.Rows) == 0 {
				return ErrNotFound
			}
		} else if !ok {
			return ErrNotFound
		}
		m.mu.Lock()
		delete(m.sites, id)
		m.mu.Unlock()
		return nil

	case "terminals":
		m.mu.RLock()
		cur, ok := m.terminals[id]
		site := m.sites[cur.SiteID]
		m.mu.RUnlock()
		if ok && site.SiteGroup != "" && !snapshot.IsSiteGroupAllowed(allowedGrp, site.SiteGroup) {
			return ErrForbiddenSiteGroup
		}
		var deletedAddr string
		if m.appPG.Enabled() {
			rows, err := m.appPG.QueryAsAccount(ctx, account, `DELETE FROM public.terminals WHERE id = $1 RETURNING device_addr`, id)
			if err != nil {
				return mapRLSError(err)
			}
			if len(rows.Rows) == 0 {
				return ErrNotFound
			}
			if len(rows.Rows[0]) > 0 {
				deletedAddr = protocol.NormalizeDeviceAddr(derefStr(rows.Rows[0][0]))
			}
		} else if !ok {
			return ErrNotFound
		}
		if deletedAddr == "" {
			deletedAddr = cur.DeviceAddr
		}
		m.mu.Lock()
		delete(m.terminals, id)
		if deletedAddr != "" {
			delete(m.terminalIDByAddr, deletedAddr)
		}
		m.mu.Unlock()
		if deletedAddr != "" {
			m.hub.RemoveTerminal(deletedAddr)
		}
		return nil

	case "maintenance_records":
		m.mu.RLock()
		cur, ok := m.maintenanceRecords[id]
		site := m.sites[cur.SiteID]
		m.mu.RUnlock()
		if ok && site.SiteGroup != "" && !snapshot.IsSiteGroupAllowed(allowedGrp, site.SiteGroup) {
			return ErrForbiddenSiteGroup
		}
		if m.appPG.Enabled() {
			rows, err := m.appPG.QueryAsAccount(ctx, account, `DELETE FROM public.maintenance_records WHERE id = $1 RETURNING id`, id)
			if err != nil {
				return mapRLSError(err)
			}
			if len(rows.Rows) == 0 {
				return ErrNotFound
			}
		} else if !ok {
			return ErrNotFound
		}
		m.mu.Lock()
		delete(m.maintenanceRecords, id)
		m.mu.Unlock()
		return nil

	default:
		return fmt.Errorf("unknown ledger entity %q", entity)
	}
}

func mapRLSError(err error) error {
	var pgErr *PGError
	if errors.As(err, &pgErr) && pgErr.Code == "42501" {
		return fmt.Errorf("%w: %s", ErrForbiddenSiteGroup, pgErr.Message)
	}
	return err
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
		layout.LayoutKey = fmt.Sprintf("layout_%s_%d", layout.Mode, time.Now().UnixMilli())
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

	if m.ddlPG.Enabled() {
		if !m.IsDBConnected() {
			return UILayout{}, ErrDatabaseUnavailable
		}
		cfgBytes, _ := json.Marshal(layout.ConfigJSON)
		rows, err := m.ddlPG.Query(ctx, `
			INSERT INTO public.ui_layouts (layout_key, mode, title, config_json, updated_at)
			VALUES ($1, $2, $3, $4::jsonb, $5)
			ON CONFLICT (layout_key) DO UPDATE SET
				mode = EXCLUDED.mode,
				title = EXCLUDED.title,
				config_json = EXCLUDED.config_json,
				updated_at = EXCLUDED.updated_at
			RETURNING id
		`, layout.LayoutKey, layout.Mode, layout.Title, string(cfgBytes), layout.UpdatedAt)
		if err != nil {
			return UILayout{}, err
		}
		if len(rows.Rows) > 0 && len(rows.Rows[0]) > 0 {
			layout.ID = derefInt64(rows.Rows[0][0])
		}
	}

	m.mu.Lock()
	if existing, ok := m.layouts[layout.LayoutKey]; ok && layout.ID == 0 {
		layout.ID = existing.ID
	} else if layout.ID == 0 {
		m.nextLayoutID++
		layout.ID = m.nextLayoutID
	} else if layout.ID > m.nextLayoutID {
		m.nextLayoutID = layout.ID
	}
	m.layouts[layout.LayoutKey] = layout
	m.mu.Unlock()
	return layout, nil
}

// --- True Uncapped SQL Pushdown Pagination & Streaming UTF-8 BOM CSV Export (#13, #32) ---

func (m *Manager) resolveWhitelistedQueryTable(req QueryRequest) (string, NoCodeTable, error) {
	tableName := strings.ToLower(strings.TrimSpace(req.TableName))
	if tableName == "" {
		tableName = strings.ToLower(strings.TrimSpace(req.Table))
	}
	if tableName == "" {
		tableName = "telemetry_records"
	}
	if err := ValidateSQLIdentifier(tableName); err != nil {
		return "", NoCodeTable{}, err
	}
	m.mu.RLock()
	tblMeta, exists := m.tables[tableName]
	m.mu.RUnlock()
	if !exists || tableName == "terminals" {
		return "", NoCodeTable{}, fmt.Errorf("%w: %q", ErrInvalidQueryTable, tableName)
	}
	return tableName, tblMeta, nil
}

// ExecuteQuery runs RBAC-isolated filtering, uncapped SQL COUNT/aggregations, and deterministic `(recorded_at DESC, id DESC)` pagination (#13).
// When PostgreSQL is configured, NEVER silently falls back to synthetic in-memory data on DB error or 0 rows!
func (m *Manager) ExecuteQuery(ctx context.Context, account string, req QueryRequest) (QueryResponse, error) {
	allowedGrp := m.hub.AllowedSiteGroup(account)
	tableName, tblMeta, err := m.resolveWhitelistedQueryTable(req)
	if err != nil {
		return QueryResponse{}, err
	}

	pageSize := req.PageSize
	if pageSize <= 0 {
		pageSize = req.Limit
	}
	if pageSize <= 0 {
		pageSize = 50
	}
	if pageSize > 1000 {
		pageSize = 1000
	}
	page := req.Page
	offset := req.Offset
	if page > 0 {
		offset = (page - 1) * pageSize
	} else {
		if offset < 0 {
			offset = 0
		}
		page = (offset / pageSize) + 1
	}

	cols := tblMeta.Columns

	var startTS, endTS time.Time
	if strings.TrimSpace(req.StartTime) != "" {
		startTS, _ = parseFlexibleTime(req.StartTime)
	}
	if strings.TrimSpace(req.EndTime) != "" {
		endTS, _ = parseFlexibleTime(req.EndTime)
	}
	devFilter := protocol.NormalizeDeviceAddr(req.DeviceAddr)
	kw := strings.TrimSpace(req.Keyword)

	if m.appPG.Enabled() {
		return m.executeQueryPostgres(ctx, account, allowedGrp, tableName, cols, req, devFilter, startTS, endTS, kw, page, pageSize, offset)
	}

	// Standalone unit-test mode ONLY (when PostgreSQL is NOT configured)
	return m.executeQueryStandaloneMemory(account, allowedGrp, tableName, cols, req, devFilter, startTS, endTS, strings.ToLower(kw), page, pageSize, offset), nil
}

func (m *Manager) buildTelemetryWhereSQL(
	tableName string,
	req QueryRequest,
	devFilter string,
	startTS time.Time,
	endTS time.Time,
	kw string,
) (string, []any) {
	var conds []string
	var args []any
	nextArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	if req.ProjectID > 0 {
		conds = append(conds, fmt.Sprintf("s.project_id = %s", nextArg(req.ProjectID)))
	}
	if req.SiteID > 0 {
		conds = append(conds, fmt.Sprintf("COALESCE(tr.site_id, tm.site_id) = %s", nextArg(req.SiteID)))
	}
	if devFilter != "" {
		conds = append(conds, fmt.Sprintf("UPPER(tr.device_addr) = UPPER(%s)", nextArg(devFilter)))
	}
	if !startTS.IsZero() {
		conds = append(conds, fmt.Sprintf("tr.recorded_at >= %s", nextArg(startTS)))
	}
	if !endTS.IsZero() {
		conds = append(conds, fmt.Sprintf("tr.recorded_at <= %s", nextArg(endTS)))
	}
	if req.AlarmOnly {
		if tableName == "telemetry_records" {
			conds = append(conds, "COALESCE(tr.alarm_code, 0) > 0")
		} else {
			conds = append(conds, "COALESCE(public.safe_json_numeric(tr.metrics->>'alarm_code'), 0) > 0")
		}
	}
	if kw != "" {
		pat := "%" + kw + "%"
		ph := nextArg(pat)
		conds = append(conds, fmt.Sprintf("(tr.device_addr ILIKE %s OR COALESCE(tm.name, '') ILIKE %s OR COALESCE(s.name, '') ILIKE %s OR tr.trigger_reason ILIKE %s)", ph, ph, ph, ph))
	}

	if len(conds) == 0 {
		return "", args
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

func resolveValidatedSortOrder(tableName string, cols []NoCodeColumn, sortBy string, sortDir string) string {
	dir := "DESC"
	if strings.EqualFold(strings.TrimSpace(sortDir), "asc") {
		dir = "ASC"
	}
	sb := strings.ToLower(strings.TrimSpace(sortBy))
	switch sb {
	case "", "recorded_at", "recordedat":
		return fmt.Sprintf("tr.recorded_at %s, tr.id %s", dir, dir)
	case "id":
		return fmt.Sprintf("tr.id %s", dir)
	case "device_addr", "deviceaddr":
		return fmt.Sprintf("tr.device_addr %s, tr.recorded_at DESC, tr.id DESC", dir)
	case "seq_id", "seqid":
		if tableName == "telemetry_records" {
			return fmt.Sprintf("tr.seq_id %s, tr.recorded_at DESC, tr.id DESC", dir)
		}
	}
	for _, c := range cols {
		if strings.EqualFold(c.ColKey, sb) || strings.EqualFold(snakeToCamel(c.ColKey), sortBy) {
			if ValidateSQLIdentifier(c.ColKey) == nil {
				return fmt.Sprintf("tr.%s %s NULLS LAST, tr.recorded_at DESC, tr.id DESC", c.ColKey, dir)
			}
		}
	}
	return fmt.Sprintf("tr.recorded_at %s, tr.id %s", dir, dir)
}

func (m *Manager) executeQueryPostgres(
	ctx context.Context,
	account string,
	allowedGrp string,
	tableName string,
	cols []NoCodeColumn,
	req QueryRequest,
	devFilter string,
	startTS time.Time,
	endTS time.Time,
	kw string,
	page int,
	pageSize int,
	offset int,
) (QueryResponse, error) {
	whereClause, baseArgs := m.buildTelemetryWhereSQL(tableName, req, devFilter, startTS, endTS, kw)
	orderClause := resolveValidatedSortOrder(tableName, cols, req.SortBy, req.SortDir)

	var numCols []NoCodeColumn
	var aggSelects []string
	aggSelects = append(aggSelects, "COUNT(*)::BIGINT AS _total_count")
	for idx, c := range cols {
		if (c.DataType == "number" || c.DataType == "integer" || c.DataType == "gps" || c.DataType == "coordinate") && ValidateSQLIdentifier(c.ColKey) == nil {
			numCols = append(numCols, c)
			aggSelects = append(aggSelects,
				fmt.Sprintf("AVG(tr.%s::DOUBLE PRECISION) AS _avg_%d", c.ColKey, idx),
				fmt.Sprintf("MIN(tr.%s::DOUBLE PRECISION) AS _min_%d", c.ColKey, idx),
				fmt.Sprintf("MAX(tr.%s::DOUBLE PRECISION) AS _max_%d", c.ColKey, idx),
				fmt.Sprintf("COUNT(tr.%s)::BIGINT AS _cnt_%d", c.ColKey, idx),
			)
		}
	}
	// build compact index aliases matching numCols position
	aggSelects = aggSelects[:1]
	for idx, c := range numCols {
		aggSelects = append(aggSelects,
			fmt.Sprintf("AVG(tr.%s::DOUBLE PRECISION) AS _avg_%d", c.ColKey, idx),
			fmt.Sprintf("MIN(tr.%s::DOUBLE PRECISION) AS _min_%d", c.ColKey, idx),
			fmt.Sprintf("MAX(tr.%s::DOUBLE PRECISION) AS _max_%d", c.ColKey, idx),
			fmt.Sprintf("COUNT(tr.%s)::BIGINT AS _cnt_%d", c.ColKey, idx),
		)
	}

	fromJoin := fmt.Sprintf(`
		FROM public.%s tr
		LEFT JOIN public.terminals tm ON tm.device_addr = tr.device_addr
		LEFT JOIN public.sites s ON s.id = COALESCE(tr.site_id, tm.site_id)
		%s
	`, tableName, whereClause)

	aggSQL := fmt.Sprintf("SELECT %s %s", strings.Join(aggSelects, ", "), fromJoin)

	pageArgs := make([]any, len(baseArgs)+2)
	copy(pageArgs, baseArgs)
	pageArgs[len(baseArgs)] = pageSize
	pageArgs[len(baseArgs)+1] = offset
	limPlaceholder := fmt.Sprintf("$%d", len(baseArgs)+1)
	offPlaceholder := fmt.Sprintf("$%d", len(baseArgs)+2)

	pageSQL := fmt.Sprintf(`
		SELECT tr.*, COALESCE(tm.name, tr.device_addr) AS _terminal_name,
		       COALESCE(s.name, '') AS _site_name, COALESCE(s.site_group, '') AS _site_group,
		       COALESCE(s.project_id, 0) AS _project_id
		%s
		ORDER BY %s
		LIMIT %s OFFSET %s
	`, fromJoin, orderClause, limPlaceholder, offPlaceholder)

	qCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	var total int
	agg := QueryAggregations{Metrics: make(map[string]MetricAgg)}
	var pageItems []map[string]any

	txErr := m.appPG.RunAsAccountRepeatableRead(qCtx, account, func(queryFn func(sql string, args ...any) (PGRows, error)) error {
		aggRows, aErr := queryFn(aggSQL, baseArgs...)
		if aErr != nil {
			return aErr
		}
		if len(aggRows.Rows) > 0 {
			mr := aggRows.MapRows()[0]
			total = int(derefInt64(mr["_total_count"]))
			agg.Count = total
			for idx, c := range numCols {
				cnt := int(derefInt64(mr[fmt.Sprintf("_cnt_%d", idx)]))
				if cnt > 0 {
					avgV := derefFloat(mr[fmt.Sprintf("_avg_%d", idx)])
					minV := derefFloat(mr[fmt.Sprintf("_min_%d", idx)])
					maxV := derefFloat(mr[fmt.Sprintf("_max_%d", idx)])
					agg.Metrics[c.ColKey] = MetricAgg{
						Avg:   math.Round(avgV*1000) / 1000,
						Min:   math.Round(minV*1000) / 1000,
						Max:   math.Round(maxV*1000) / 1000,
						Count: cnt,
					}
				}
			}
		}

		pRows, pErr := queryFn(pageSQL, pageArgs...)
		if pErr != nil {
			return pErr
		}
		pageItems = decodePGTelemetryMapRows(pRows)
		return nil
	})
	if txErr != nil {
		return QueryResponse{}, txErr
	}

	m.dbConnected.Store(true)
	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}

	return QueryResponse{
		OK:               true,
		Account:          account,
		AllowedSiteGroup: allowedGrp,
		TableName:        tableName,
		Columns:          cols,
		Items:            pageItems,
		Rows:             pageItems,
		Page:             page,
		PageSize:         pageSize,
		TotalPages:       totalPages,
		Total:            total,
		Aggregations:     agg,
		Summary:          agg,
	}, nil
}

// StreamExportCSV streams an UNCAPPED UTF-8 BOM CSV file across ALL matching rows in constant-memory 2,000-row chunks
// inside a single REPEATABLE READ RLS-scoped snapshot transaction, escaping formula-injection characters (#13, #32).
// `openWriter` is invoked ONLY AFTER table validation and DB connectivity/count succeed, so DB errors cleanly return HTTP 400/503 JSON!
func (m *Manager) StreamExportCSV(
	ctx context.Context,
	account string,
	req QueryRequest,
	openWriter func(filename string, totalRows int) io.Writer,
) error {
	tableName, tblMeta, err := m.resolveWhitelistedQueryTable(req)
	if err != nil {
		return err
	}
	cols := tblMeta.Columns

	type exportCol struct {
		key    string
		header string
	}
	exportCols := []exportCol{
		{key: "recordedAt", header: "采集时间 (recorded_at)"},
		{key: "deviceAddr", header: "终端地址 (device_addr)"},
		{key: "terminalName", header: "终端名称 (terminal_name)"},
		{key: "siteName", header: "所属站点 (site_name)"},
		{key: "siteGroup", header: "站点分组 (site_group)"},
	}
	for _, c := range cols {
		hdr := c.DisplayName
		if hdr == "" {
			hdr = c.ColKey
		}
		if c.Unit != "" {
			hdr = fmt.Sprintf("%s [%s] (%s)", hdr, c.Unit, c.ColKey)
		} else {
			hdr = fmt.Sprintf("%s (%s)", hdr, c.ColKey)
		}
		exportCols = append(exportCols, exportCol{key: c.ColKey, header: hdr})
	}
	exportCols = append(exportCols, exportCol{key: "triggerReason", header: "入库触发策略 (trigger_reason)"})

	headers := make([]string, len(exportCols))
	for i, ec := range exportCols {
		headers[i] = SanitizeCSVCell(ec.header)
	}
	filename := fmt.Sprintf("iot_export_%s_%s_%s.csv", tableName, account, time.Now().UTC().Format("20060102_150405"))

	writeRowsToCSV := func(cw *csv.Writer, rows []map[string]any) error {
		record := make([]string, len(exportCols))
		for _, row := range rows {
			for i, ec := range exportCols {
				val, exists := row[ec.key]
				if !exists {
					val = row[snakeToCamel(ec.key)]
				}
				record[i] = formatCSVCell(val)
			}
			if wErr := cw.Write(record); wErr != nil {
				return wErr
			}
		}
		cw.Flush()
		return cw.Error()
	}

	var startTS, endTS time.Time
	if strings.TrimSpace(req.StartTime) != "" {
		startTS, _ = parseFlexibleTime(req.StartTime)
	}
	if strings.TrimSpace(req.EndTime) != "" {
		endTS, _ = parseFlexibleTime(req.EndTime)
	}
	devFilter := protocol.NormalizeDeviceAddr(req.DeviceAddr)
	kw := strings.TrimSpace(req.Keyword)

	if m.appPG.Enabled() {
		whereClause, baseArgs := m.buildTelemetryWhereSQL(tableName, req, devFilter, startTS, endTS, kw)
		orderClause := resolveValidatedSortOrder(tableName, cols, req.SortBy, req.SortDir)
		fromJoin := fmt.Sprintf(`
			FROM public.%s tr
			LEFT JOIN public.terminals tm ON tm.device_addr = tr.device_addr
			LEFT JOIN public.sites s ON s.id = COALESCE(tr.site_id, tm.site_id)
			%s
		`, tableName, whereClause)

		countSQL := "SELECT COUNT(*)::BIGINT AS _total_count " + fromJoin
		limIdx := len(baseArgs) + 1
		offIdx := len(baseArgs) + 2
		chunkSQL := fmt.Sprintf(`
			SELECT tr.*, COALESCE(tm.name, tr.device_addr) AS _terminal_name,
			       COALESCE(s.name, '') AS _site_name, COALESCE(s.site_group, '') AS _site_group,
			       COALESCE(s.project_id, 0) AS _project_id
			%s
			ORDER BY %s
			LIMIT $%d OFFSET $%d
		`, fromJoin, orderClause, limIdx, offIdx)

		eCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()

		return m.appPG.RunAsAccountRepeatableRead(eCtx, account, func(queryFn func(sql string, args ...any) (PGRows, error)) error {
			cRows, cErr := queryFn(countSQL, baseArgs...)
			if cErr != nil {
				return cErr
			}
			totalRows := 0
			if len(cRows.Rows) > 0 && len(cRows.Rows[0]) > 0 {
				totalRows = int(derefInt64(cRows.Rows[0][0]))
			}

			w := openWriter(filename, totalRows)
			// UTF-8 BOM for Microsoft Excel compatibility
			if _, bErr := w.Write([]byte{0xEF, 0xBB, 0xBF}); bErr != nil {
				return bErr
			}
			cw := csv.NewWriter(w)
			if hErr := cw.Write(headers); hErr != nil {
				return hErr
			}
			cw.Flush()
			if err := cw.Error(); err != nil {
				return err
			}

			const chunkSize = 2000
			chunkArgs := make([]any, len(baseArgs)+2)
			copy(chunkArgs, baseArgs)
			for off := 0; off < totalRows; off += chunkSize {
				chunkArgs[len(baseArgs)] = chunkSize
				chunkArgs[len(baseArgs)+1] = off
				pRows, pErr := queryFn(chunkSQL, chunkArgs...)
				if pErr != nil {
					return pErr
				}
				decoded := decodePGTelemetryMapRows(pRows)
				if len(decoded) == 0 {
					break
				}
				if wErr := writeRowsToCSV(cw, decoded); wErr != nil {
					return wErr
				}
			}
			return nil
		})
	}

	// Standalone unit-test mode (no PG configured): export ALL matching in-memory rows without UI page cap
	allowedGrp := m.hub.AllowedSiteGroup(account)
	allMatching := m.filterStandaloneMemoryRows(tableName, allowedGrp, req.ProjectID, req.SiteID, devFilter, startTS, endTS, strings.ToLower(kw), req.AlarmOnly)
	sortStandaloneRows(allMatching, req.SortBy, req.SortDir)

	w := openWriter(filename, len(allMatching))
	if _, bErr := w.Write([]byte{0xEF, 0xBB, 0xBF}); bErr != nil {
		return bErr
	}
	cw := csv.NewWriter(w)
	if hErr := cw.Write(headers); hErr != nil {
		return hErr
	}
	return writeRowsToCSV(cw, allMatching)
}

// ExportCSV materializes StreamExportCSV into a byte slice for callers/unit tests.
func (m *Manager) ExportCSV(ctx context.Context, account string, req QueryRequest) ([]byte, string, error) {
	var buf bytes.Buffer
	var outFilename string
	err := m.StreamExportCSV(ctx, account, req, func(filename string, _ int) io.Writer {
		outFilename = filename
		return &buf
	})
	if err != nil {
		return nil, "", err
	}
	return buf.Bytes(), outFilename, nil
}

// --- Background Partition Creation & WAL-Aware Retention Maintenance (#19) ---

// RunPartitionMaintenance invokes ensure_telemetry_partitions and WAL-timestamp-aware prune_expired_telemetry_partitions via ddlPG.
func (m *Manager) RunPartitionMaintenance(ctx context.Context, monthsAhead int, retentionDays int) (PartitionMaintenanceResult, error) {
	if monthsAhead <= 0 {
		monthsAhead = 6
	}
	if retentionDays <= 0 {
		retentionDays = m.getTable("telemetry_records").StoragePolicy.RetentionDays
		if retentionDays <= 0 {
			retentionDays = 180
		}
	}
	minWALTS := m.wal.MinQueuedTimestamp()
	res := PartitionMaintenanceResult{
		ExecutedAt:      time.Now().UTC(),
		MonthsAhead:     monthsAhead,
		RetentionDays:   retentionDays,
		MinUnreplayedAt: minWALTS,
	}

	if !m.ddlPG.Enabled() {
		res.EnsuredResult = "standalone_noop"
		res.PrunedResult = "standalone_noop"
		return res, nil
	}
	if !m.IsDBConnected() {
		return res, ErrDatabaseUnavailable
	}

	mCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	eRows, eErr := m.ddlPG.Query(mCtx, `
		SELECT COUNT(*)::INT AS total_checked,
		       COUNT(*) FILTER (WHERE created_new)::INT AS newly_created
		FROM public.ensure_telemetry_partitions($1)
	`, monthsAhead)
	if eErr != nil {
		return res, eErr
	}
	if len(eRows.Rows) > 0 {
		mr := eRows.MapRows()[0]
		res.EnsuredResult = fmt.Sprintf("checked=%d, created=%d", derefInt64(mr["total_checked"]), derefInt64(mr["newly_created"]))
	}

	pRows, pErr := m.ddlPG.Query(mCtx, `
		SELECT public.prune_expired_telemetry_partitions($1, $2) AS dropped_partitions
	`, retentionDays, minWALTS)
	if pErr != nil {
		return res, pErr
	}
	if len(pRows.Rows) > 0 && len(pRows.Rows[0]) > 0 {
		res.PrunedResult = fmt.Sprintf("dropped=%d", derefInt64(pRows.Rows[0][0]))
	}
	return res, nil
}

func (m *Manager) runPartitionScheduler(ctx context.Context) {
	ticker := time.NewTicker(m.partitionInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return
		case <-ticker.C:
			if m.IsDBConnected() {
				_, _ = m.RunPartitionMaintenance(ctx, 6, 0)
			}
		}
	}
}

// --- Combined Storage Policy Engine, Zero Carry-Over Row Builder & Batch Workers ---

// DefaultStoragePolicy returns V2.0's default combined 15s periodic + delta onChange + immediate alarm/recovery + 180-day retention + WAL policy.
func DefaultStoragePolicy() StoragePolicy {
	return StoragePolicy{
		Mode:                  PolicyPeriodic,
		IntervalSec:           15,
		OnChangeEnabled:       true,
		DefaultDeltaThreshold: 0.5,
		DeltaThresholds: map[string]float64{
			"temperature": 1.5,
			"pressure":    0.03,
			"flow_rate":   15.0,
			"voltage":     8.0,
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
	alarmRaw, hasAlarmField := vals["alarm_code"]
	alarmCode := int(math.Round(alarmRaw))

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
		if hasAlarmField {
			st.lastAlarmCode = alarmCode
		}
		for k, v := range vals {
			st.lastValues[k] = v
		}
		return true, reason
	}

	// 1. Immediate alarm trigger AND alarm recovery (>0 -> 0) (#14, #32)
	if hasAlarmField && (policy.AlarmImmediate || policy.Mode == PolicyOnAlarm) {
		if alarmCode > 0 && alarmCode != st.lastAlarmCode {
			return recordSave("on_alarm")
		}
		if alarmCode == 0 && st.lastAlarmCode > 0 {
			return recordSave("alarm_recovery")
		}
	}

	hasDeltaSpike := func() bool {
		for k, v := range vals {
			if k == "lon" || k == "lat" || k == "alarm_code" {
				continue
			}
			prev, had := st.lastValues[k]
			if !had {
				return true
			}
			thresh := policy.DefaultDeltaThreshold
			if custom, ok := policy.DeltaThresholds[k]; ok && custom > 0 {
				thresh = custom
			}
			if thresh > 0 && math.Abs(v-prev) >= thresh {
				return true
			}
		}
		return false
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
		if hasAlarmField && alarmCode > 0 {
			return recordSave("on_alarm")
		}
		return false, ""

	case PolicyOnChange:
		if st.lastSavedAt.IsZero() {
			return recordSave("initial")
		}
		if hasDeltaSpike() {
			return recordSave("on_change")
		}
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
		// Combined rule (#14): when OnChangeEnabled is active, sub-interval delta spikes also persist immediately!
		if policy.OnChangeEnabled && hasDeltaSpike() {
			return recordSave("on_change")
		}
		return false, ""
	}
}

func (m *Manager) buildTelemetryRow(tableName string, frame *protocol.DecodedFrame, snap snapshot.TerminalSnapshot, vals map[string]float64, reason string, now time.Time) TelemetryRow {
	metrics := make(map[string]any, len(vals))
	for k, v := range vals {
		if k == "lon" || k == "lat" {
			continue
		}
		metrics[k] = v
	}
	recUID := fmt.Sprintf("tel-%d-%s-%s-%d-%d", now.UTC().UnixNano(), snap.DeviceAddr, frame.CmdHex, frame.SeqID, m.uidSeq.Add(1))
	row := TelemetryRow{
		RecordUID:     recUID,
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
		ac := int(math.Round(v))
		row.AlarmCode = &ac
		metrics["alarm_code"] = ac
	}
	// STRICT ZERO CARRY-OVER (#9, #17): populate Lon/Lat ONLY if THIS frame genuinely decoded GPS!
	if frame.GPS.HasGPS && protocol.IsValidGPS(frame.GPS.WGS84Lon, frame.GPS.WGS84Lat) {
		lon := frame.GPS.WGS84Lon
		lat := frame.GPS.WGS84Lat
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
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	batch := make([]WALRecord, 0, 64)
	runtimeUpdates := make(map[string]terminalRuntimeUpdate, 64)

	flush := func(flushCtx context.Context) {
		if len(runtimeUpdates) > 0 && m.ingestPG.Enabled() && m.IsDBConnected() {
			for _, u := range runtimeUpdates {
				m.upsertTerminalRuntimePG(flushCtx, u)
			}
		}
		for k := range runtimeUpdates {
			delete(runtimeUpdates, k)
		}

		if len(batch) == 0 {
			return
		}
		for _, rec := range batch {
			if !m.ingestPG.Enabled() {
				continue
			}
			isPrimary := isPrimaryTelemetryRecord(rec)
			if !m.IsDBConnected() {
				if err := m.wal.Append(rec); err == nil {
					if isPrimary {
						m.framesWALQueuedTotal.Add(1)
					}
				} else if isPrimary {
					m.framesFailedTotal.Add(1)
				}
				continue
			}
			if err := m.persistWALRecordToPG(flushCtx, rec); err != nil {
				if IsPermanentDataError(err) {
					// Quarantine poisoned record so it never blocks valid writes or falsely marks DB offline (#12)!
					_ = m.wal.QuarantineRecord("permanent_db_reject: "+err.Error(), rec)
					if isPrimary {
						m.framesFailedTotal.Add(1)
					}
					continue
				}
				m.dbConnected.Store(false)
				if aErr := m.wal.Append(rec); aErr == nil {
					if isPrimary {
						m.framesWALQueuedTotal.Add(1)
					}
				} else if isPrimary {
					m.framesFailedTotal.Add(1)
				}
				continue
			}
			if isPrimary {
				m.framesPersistedTotal.Add(1)
			}
		}
		batch = batch[:0]
	}

	drainAndExit := func() {
		for {
			select {
			case u := <-m.terminalStateCh:
				runtimeUpdates[u.deviceAddr] = u
			default:
				goto drainWrites
			}
		}
	drainWrites:
		for {
			select {
			case rec := <-m.writeCh:
				batch = append(batch, rec)
			default:
				flush(context.Background())
				return
			}
		}
	}

	for {
		select {
		case <-ctx.Done():
			drainAndExit()
			return
		case <-m.stopCh:
			drainAndExit()
			return
		case u := <-m.terminalStateCh:
			runtimeUpdates[u.deviceAddr] = u
		case rec := <-m.writeCh:
			batch = append(batch, rec)
			if len(batch) >= 64 {
				flush(ctx)
			}
		case <-ticker.C:
			flush(ctx)
		}
	}
}

func (m *Manager) defaultSiteForAutoDiscovery() (siteID int64, projectID int64, siteGroup string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, s := range m.sites {
		if strings.EqualFold(s.SiteGroup, snapshot.SiteGroupA) {
			return s.ID, s.ProjectID, s.SiteGroup
		}
	}
	for _, s := range m.sites {
		return s.ID, s.ProjectID, s.SiteGroup
	}
	return 0, 0, snapshot.SiteGroupA
}

func (m *Manager) upsertTerminalRuntimePG(ctx context.Context, u terminalRuntimeUpdate) {
	pCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	st := u.onlineStatus
	if st == "" {
		st = "online"
	}

	m.mu.RLock()
	knownID := m.terminalIDByAddr[u.deviceAddr]
	m.mu.RUnlock()

	if knownID > 0 {
		if u.hasGPS && u.lon != nil && u.lat != nil {
			_, _ = m.ingestPG.Exec(pCtx, `
				UPDATE public.terminals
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
			_, _ = m.ingestPG.Exec(pCtx, `
				UPDATE public.terminals
				SET online_status = $4,
				    last_seen_at = $1,
				    latest_metrics = $2::jsonb,
				    updated_at = $1
				WHERE device_addr = $3
			`, u.seenAt, string(u.latestMetricsJSON), u.deviceAddr, st)
		}
		return
	}

	// Auto-discovered unregistered 2nd device (#14, #32 Extra #4): upsert into PG terminals RETURNING real BIGSERIAL id!
	defSiteID, defPrjID, defGrp := m.defaultSiteForAutoDiscovery()
	protoVer := u.protocolVersion
	if protoVer != protocol.Version10Plus4N {
		protoVer = protocol.Version14Plus4N
	}
	tplID := u.templateID
	if tplID == "" {
		if protoVer == protocol.Version10Plus4N {
			tplID = protocol.DefaultTemplate10ID
		} else {
			tplID = protocol.DefaultTemplate14ID
		}
	}
	name := u.name
	if name == "" {
		name = "自动发现终端 " + u.deviceAddr
	}
	var locAt *time.Time
	if u.hasGPS && u.lon != nil && u.lat != nil {
		ts := u.seenAt
		locAt = &ts
	}

	rows, err := m.ingestPG.Query(pCtx, `
		INSERT INTO public.terminals (
			device_addr, name, project_id, site_id, protocol_version, template_id,
			lon, lat, coord_system, manual_coord_override, location_updated_at,
			online_status, last_seen_at, latest_metrics, created_at, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'WGS84', FALSE, $9, $10, $11, $12::jsonb, $11, $11)
		ON CONFLICT (device_addr) DO UPDATE SET
			online_status = EXCLUDED.online_status,
			last_seen_at = EXCLUDED.last_seen_at,
			latest_metrics = EXCLUDED.latest_metrics,
			lon = CASE WHEN terminals.manual_coord_override OR EXCLUDED.lon IS NULL THEN terminals.lon ELSE EXCLUDED.lon END,
			lat = CASE WHEN terminals.manual_coord_override OR EXCLUDED.lat IS NULL THEN terminals.lat ELSE EXCLUDED.lat END,
			location_updated_at = CASE WHEN terminals.manual_coord_override OR EXCLUDED.location_updated_at IS NULL THEN terminals.location_updated_at ELSE EXCLUDED.location_updated_at END,
			updated_at = EXCLUDED.last_seen_at
		RETURNING id, COALESCE(site_id, 0) AS site_id, COALESCE(project_id, 0) AS project_id
	`, u.deviceAddr, name, nullZeroID(defPrjID), nullZeroID(defSiteID), protoVer, tplID, u.lon, u.lat, locAt, st, u.seenAt, string(u.latestMetricsJSON))
	if err != nil || len(rows.Rows) == 0 {
		return
	}

	mr := rows.MapRows()[0]
	dbID := derefInt64(mr["id"])
	sid := derefInt64(mr["site_id"])
	pid := derefInt64(mr["project_id"])
	if dbID <= 0 {
		return
	}

	m.mu.Lock()
	site := m.sites[sid]
	grp := site.SiteGroup
	if grp == "" {
		grp = defGrp
	}
	var metricsMap map[string]any
	_ = json.Unmarshal(u.latestMetricsJSON, &metricsMap)
	seenCopy := u.seenAt
	m.terminals[dbID] = TerminalLedger{
		ID:                dbID,
		DeviceAddr:        u.deviceAddr,
		Name:              name,
		ProjectID:         pid,
		ProjectName:       m.projects[pid].Name,
		SiteID:            sid,
		SiteName:          site.Name,
		SiteGroup:         grp,
		ProtocolVersion:   protoVer,
		TemplateID:        tplID,
		Lon:               cloneFloat64Ptr(u.lon),
		Lat:               cloneFloat64Ptr(u.lat),
		HasGPS:            u.lon != nil && u.lat != nil,
		LocationSource:    locationSourceFor(u.lon, u.lat, false),
		CoordSystem:       "WGS84",
		LocationUpdatedAt: locAt,
		OnlineStatus:      st,
		LastSeenAt:        &seenCopy,
		LatestMetrics:     metricsMap,
		CreatedAt:         u.seenAt,
		UpdatedAt:         u.seenAt,
	}
	m.terminalIDByAddr[u.deviceAddr] = dbID
	if dbID > m.nextTerminalID {
		m.nextTerminalID = dbID
	}
	m.mu.Unlock()

	m.hub.BindTerminalDatabaseID(u.deviceAddr, dbID, sid, pid, grp)
}

func (m *Manager) runDBWatchdog(ctx context.Context) {
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()

	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return
		case <-ticker.C:
			ticks++
			pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			err := m.ingestPG.Ping(pCtx)
			cancel()
			if err != nil {
				m.dbConnected.Store(false)
				continue
			}
			wasOffline := !m.dbConnected.Swap(true)
			if wasOffline {
				_ = m.syncFromPostgres(ctx)
			} else if ticks%3 == 0 {
				sCtx, sc := context.WithTimeout(ctx, 4*time.Second)
				_ = m.syncNoCodeMetadataFromPG(sCtx)
				_ = m.syncProtocolTemplatesFromPG(sCtx)
				_ = m.SyncAuthUsersFromPG(sCtx)
				sc()
			}
			if m.wal.Count() > 0 {
				m.replayWAL(ctx)
			}
		}
	}
}

func (m *Manager) replayWAL(ctx context.Context) {
	if !m.ingestPG.Enabled() || !m.IsDBConnected() || m.wal.Count() == 0 {
		return
	}
	_, _, err := m.wal.Replay(func(rec WALRecord) (bool, error) {
		isPrimary := isPrimaryTelemetryRecord(rec)
		pErr := m.persistWALRecordToPG(ctx, rec)
		if pErr == nil {
			if isPrimary {
				m.framesPersistedTotal.Add(1)
				decAtomicNonNeg(&m.framesWALQueuedTotal)
			}
			return false, nil
		}
		if IsPermanentDataError(pErr) {
			if isPrimary {
				m.framesFailedTotal.Add(1)
				decAtomicNonNeg(&m.framesWALQueuedTotal)
			}
			return true, pErr
		}
		return false, pErr
	})
	if err != nil {
		m.dbConnected.Store(false)
	}
}

func (m *Manager) persistWALRecordToPG(ctx context.Context, rec WALRecord) error {
	pCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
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
		addr := protocol.NormalizeDeviceAddr(cl.DeviceAddr)
		sid := cl.SiteID
		if sid <= 0 {
			m.mu.RLock()
			if tid := m.terminalIDByAddr[addr]; tid > 0 {
				sid = m.terminals[tid].SiteID
			}
			m.mu.RUnlock()
		}
		payloadBytes, _ := json.Marshal(cl.PayloadJSON)
		_, err := m.ingestPG.Exec(pCtx, `
			INSERT INTO public.command_logs (
				command_uid, device_addr, protocol_version, cmd_hex, seq_id,
				action_label, payload_json, raw_hex, receipt_status, receipt_label,
				retry_count, issued_by, issued_at, confirmed_at, site_id, session_id
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, $9, $10, $11, $12, $13, $14, $15, $16)
			ON CONFLICT (command_uid) DO UPDATE SET
				receipt_status = EXCLUDED.receipt_status,
				receipt_label = EXCLUDED.receipt_label,
				retry_count = GREATEST(command_logs.retry_count, EXCLUDED.retry_count),
				confirmed_at = COALESCE(EXCLUDED.confirmed_at, command_logs.confirmed_at),
				site_id = COALESCE(EXCLUDED.site_id, command_logs.site_id),
				session_id = CASE WHEN EXCLUDED.session_id <> '' THEN EXCLUDED.session_id ELSE command_logs.session_id END
			WHERE command_logs.receipt_status = 'pending'
			   OR (EXCLUDED.receipt_status = command_logs.receipt_status AND EXCLUDED.retry_count > command_logs.retry_count)
		`, cl.CommandUID, addr, cl.ProtocolVersion, cl.CmdHex, int(cl.SeqID),
			cl.ActionLabel, string(payloadBytes), cl.RawHex, cl.ReceiptStatus, cl.ReceiptLabel,
			cl.RetryCount, cl.IssuedBy, cl.IssuedAt, cl.ConfirmedAt, nullZeroID(sid), cl.SessionID)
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
		uid := a.RecordUID
		if uid == "" {
			uid = rec.RecordUID
		}
		if uid == "" {
			uid = fmt.Sprintf("anom-wal-%d-%d", a.OccurredAt.UTC().UnixNano(), m.uidSeq.Add(1))
		}
		_, err := m.ingestPG.Exec(pCtx, `
			INSERT INTO public.frame_anomaly_logs (record_uid, occurred_at, source_addr, transport, reason, raw_hex)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (record_uid) DO NOTHING
		`, uid, a.OccurredAt, a.SourceAddr, tr, a.Reason, a.RawHex)
		return err
	}
	return nil
}

func (m *Manager) resolveVerifiedTerminalAndSite(addr string, rowTerminalID int64, rowSiteID int64) (int64, int64) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if tid, ok := m.terminalIDByAddr[addr]; ok && tid > 0 {
		tl := m.terminals[tid]
		sid := rowSiteID
		if sid <= 0 {
			sid = tl.SiteID
		}
		return tid, sid
	}
	// Never pass an unverified positive terminal_id that isn't confirmed in terminals (#32 Extra #4)!
	var sid int64
	if rowSiteID > 0 {
		if _, ok := m.sites[rowSiteID]; ok {
			sid = rowSiteID
		}
	}
	if sid == 0 {
		for _, s := range m.sites {
			if strings.EqualFold(s.SiteGroup, snapshot.SiteGroupA) {
				sid = s.ID
				break
			}
		}
	}
	return 0, sid
}

func (m *Manager) insertTelemetryPG(ctx context.Context, row TelemetryRow) error {
	tbl := row.TableName
	if tbl == "" {
		tbl = "telemetry_records"
	}
	if err := ValidateSQLIdentifier(tbl); err != nil {
		return err
	}
	row.DeviceAddr = protocol.NormalizeDeviceAddr(row.DeviceAddr)
	if row.RecordUID == "" {
		row.RecordUID = fmt.Sprintf("tel-wal-%d-%s-%d", row.RecordedAt.UTC().UnixNano(), row.DeviceAddr, m.uidSeq.Add(1))
	}

	// Ensure auto-discovered device is registered before inserting telemetry so terminal_id & site_id are accurate and FK-safe!
	tid, sid := m.resolveVerifiedTerminalAndSite(row.DeviceAddr, row.TerminalID, row.SiteID)
	if tid == 0 {
		mb, _ := json.Marshal(row.Metrics)
		m.upsertTerminalRuntimePG(ctx, terminalRuntimeUpdate{
			deviceAddr:        row.DeviceAddr,
			name:              row.TerminalName,
			onlineStatus:      "online",
			lon:               row.Lon,
			lat:               row.Lat,
			hasGPS:            row.Lon != nil && row.Lat != nil,
			seenAt:            row.RecordedAt,
			latestMetricsJSON: mb,
		})
		tid, sid = m.resolveVerifiedTerminalAndSite(row.DeviceAddr, row.TerminalID, row.SiteID)
	}

	metricsBytes, _ := json.Marshal(row.Metrics)

	if tbl == "telemetry_records" {
		extraCols, extraArgs := m.collectExtraColumnValues(tbl, row.Metrics, map[string]bool{
			"temperature": true, "pressure": true, "flow_rate": true, "voltage": true,
			"pump_running": true, "alarm_code": true, "lon": true, "lat": true,
		})

		colNames := []string{
			"record_uid", "recorded_at", "device_addr", "terminal_id", "site_id", "cmd_hex", "seq_id",
			"temperature", "pressure", "flow_rate", "voltage", "pump_running", "alarm_code",
			"lon", "lat", "metrics", "trigger_reason",
		}
		args := []any{
			row.RecordUID, row.RecordedAt, row.DeviceAddr, nullZeroID(tid), nullZeroID(sid),
			row.CmdHex, int(row.SeqID), row.Temperature, row.Pressure, row.FlowRate, row.Voltage,
			row.PumpRunning, row.AlarmCode, row.Lon, row.Lat, string(metricsBytes), row.TriggerReason,
		}
		colNames = append(colNames, extraCols...)
		args = append(args, extraArgs...)

		sqlStr := buildIdempotentInsertSQL(tbl, colNames, 15, "(record_uid, recorded_at)")
		_, err := m.ingestPG.Exec(ctx, sqlStr, args...)
		if err != nil && len(extraCols) > 0 {
			baseSQL := buildIdempotentInsertSQL(tbl, colNames[:17], 15, "(record_uid, recorded_at)")
			_, err = m.ingestPG.Exec(ctx, baseSQL, args[:17]...)
		}
		return err
	}

	// Custom No-Code Business Table (created by nocode_create_business_table with record_uid UNIQUE)
	extraCols, extraArgs := m.collectExtraColumnValues(tbl, row.Metrics, map[string]bool{})
	colNames := []string{
		"record_uid", "recorded_at", "device_addr", "terminal_id", "site_id", "metrics", "trigger_reason",
	}
	args := []any{
		row.RecordUID, row.RecordedAt, row.DeviceAddr, nullZeroID(tid), nullZeroID(sid),
		string(metricsBytes), row.TriggerReason,
	}
	colNames = append(colNames, extraCols...)
	args = append(args, extraArgs...)

	sqlStr := buildIdempotentInsertSQL(tbl, colNames, 5, "(record_uid)")
	_, err := m.ingestPG.Exec(ctx, sqlStr, args...)
	if err != nil && len(extraCols) > 0 {
		baseSQL := buildIdempotentInsertSQL(tbl, colNames[:7], 5, "(record_uid)")
		_, err = m.ingestPG.Exec(ctx, baseSQL, args[:7]...)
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
		if skip[c.ColKey] || protectedCoreColumns[c.ColKey] {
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

func buildIdempotentInsertSQL(tableName string, cols []string, jsonbIdx int, conflictTarget string) string {
	placeholders := make([]string, len(cols))
	for i := range cols {
		if i == jsonbIdx {
			placeholders[i] = fmt.Sprintf("$%d::jsonb", i+1)
		} else {
			placeholders[i] = fmt.Sprintf("$%d", i+1)
		}
	}
	return fmt.Sprintf("INSERT INTO public.%s (%s) VALUES (%s) ON CONFLICT %s DO NOTHING",
		tableName, strings.Join(cols, ", "), strings.Join(placeholders, ", "), conflictTarget)
}

// --- Authoritative PostgreSQL Metadata Sync (Purges Any Boot State!) ---

func (m *Manager) syncProtocolTemplatesFromPG(ctx context.Context) error {
	tRows, err := m.ingestPG.Query(ctx, `
		SELECT id, name, version_type, header_hex, tail_hex, endianness, checksum_algo, commands, is_active, updated_at, COALESCE(spec_status, 'pending_board_lock') AS spec_status
		FROM public.protocol_templates
		ORDER BY id
	`)
	if err != nil || len(tRows.Rows) == 0 {
		return err
	}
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
			SpecStatus:   derefStrDefault(r["spec_status"], protocol.SpecStatusPendingBoardLock),
			Commands:     cmds,
			IsActive:     derefBool(r["is_active"], true),
			UpdatedAt:    ts,
		})
	}
	m.registry.ReplaceAll(tpls)
	return nil
}

func (m *Manager) syncFromPostgres(ctx context.Context) error {
	sCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	// 1. Auth directory & site permissions (public.iot_users + public.iot_site_permissions)
	_ = m.SyncAuthUsersFromPG(sCtx)

	// 2. Protocol templates
	_ = m.syncProtocolTemplatesFromPG(sCtx)

	// 3. Query Projects, Sites, Terminals, Maintenance Records, UI Layouts BEFORE swapping in-memory state
	prjRows, prjErr := m.ingestPG.Query(sCtx, `SELECT id, code, name, region, owner_org, remark, created_at, updated_at FROM public.projects ORDER BY id`)
	siteRows, siteErr := m.ingestPG.Query(sCtx, `SELECT id, project_id, code, name, address, site_group, contact_person, created_at, updated_at FROM public.sites ORDER BY id`)
	termRows, termErr := m.ingestPG.Query(sCtx, `SELECT id, device_addr, name, project_id, site_id, protocol_version, template_id, lon, lat, coord_system, manual_coord_override, location_updated_at, online_status, last_seen_at, latest_metrics, firmware_ver, remark, created_at, updated_at FROM public.terminals ORDER BY id`)
	maintRows, maintErr := m.ingestPG.Query(sCtx, `SELECT id, terminal_id, site_id, maintainer, record_type, summary, handled_at, created_at FROM public.maintenance_records ORDER BY id`)
	layRows, layErr := m.ingestPG.Query(sCtx, `SELECT id, layout_key, mode, title, config_json, updated_at FROM public.ui_layouts ORDER BY id`)

	// Purge any boot / pre-sync state cleanly (#32 Extra #6)
	m.mu.Lock()
	m.telemetryHistory = nil
	if prjErr == nil {
		m.projects = make(map[int64]Project, len(prjRows.Rows))
		m.nextProjectID = 0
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

	if siteErr == nil {
		m.sites = make(map[int64]Site, len(siteRows.Rows))
		m.nextSiteID = 0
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

	if termErr == nil {
		m.terminals = make(map[int64]TerminalLedger, len(termRows.Rows))
		m.terminalIDByAddr = make(map[string]int64, len(termRows.Rows))
		m.nextTerminalID = 0
		for _, r := range termRows.MapRows() {
			tl := parseTerminalLedgerMapRow(r)
			site := m.sites[tl.SiteID]
			tl.SiteName = site.Name
			tl.SiteGroup = site.SiteGroup
			tl.ProjectName = m.projects[tl.ProjectID].Name
			m.terminals[tl.ID] = tl
			m.terminalIDByAddr[tl.DeviceAddr] = tl.ID
			if tl.ID > m.nextTerminalID {
				m.nextTerminalID = tl.ID
			}
		}
	}

	if maintErr == nil {
		m.maintenanceRecords = make(map[int64]MaintenanceRecord, len(maintRows.Rows))
		m.nextMaintID = 0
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

	if layErr == nil {
		m.layouts = make(map[string]UILayout, len(layRows.Rows))
		m.nextLayoutID = 0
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

	if termErr == nil {
		m.hub.PurgeAll()
		m.syncHubTerminals()
	}

	// 4. Restore LATEST 500 command logs (`ORDER BY id DESC LIMIT 500` -> fixes SeqID wrap/reuse after 500+ commands #5!)
	if receiptsEng != nil {
		if cRows, err := m.ingestPG.Query(sCtx, `
			SELECT id, command_uid, device_addr, protocol_version, cmd_hex, seq_id, action_label,
			       payload_json, raw_hex, receipt_status, receipt_label, retry_count, issued_by,
			       issued_at, confirmed_at, COALESCE(site_id, 0) AS site_id, COALESCE(session_id, '') AS session_id
			FROM public.command_logs
			ORDER BY id DESC
			LIMIT 500
		`); err == nil && len(cRows.Rows) > 0 {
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
					DeviceAddr:      protocol.NormalizeDeviceAddr(derefStr(r["device_addr"])),
					SiteID:          derefInt64(r["site_id"]),
					SessionID:       derefStr(r["session_id"]),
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
	tRows, err := m.ingestPG.Query(ctx, `SELECT table_name, display_name, is_system, storage_policy, created_at, updated_at FROM public.nocode_tables ORDER BY table_name`)
	if err != nil || len(tRows.Rows) == 0 {
		return err
	}
	cRows, _ := m.ingestPG.Query(ctx, `SELECT id, table_name, col_key, display_name, data_type, unit, sort_order, updated_at FROM public.nocode_columns ORDER BY sort_order, id`)
	mRows, _ := m.ingestPG.Query(ctx, `SELECT id, template_id, cmd_hex, field_key, target_table, target_column, sync_to_ledger_gps, updated_at FROM public.field_mappings ORDER BY id`)

	newTables := make(map[string]NoCodeTable, len(tRows.Rows))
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
	if mRows.Columns != nil {
		m.mappings = newMappings
		if maxMapID > m.nextMappingID {
			m.nextMappingID = maxMapID
		}
	}
	m.mu.Unlock()
	return nil
}

func parseTerminalLedgerMapRow(r map[string]*string) TerminalLedger {
	id := derefInt64(r["id"])
	pid := derefInt64(r["project_id"])
	sid := derefInt64(r["site_id"])
	addr := protocol.NormalizeDeviceAddr(derefStr(r["device_addr"]))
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
	lonPtr := derefFloatPtr(r["lon"])
	latPtr := derefFloatPtr(r["lat"])
	manual := derefBool(r["manual_coord_override"], false)
	hasGPS := lonPtr != nil && latPtr != nil && protocol.IsValidGPS(*lonPtr, *latPtr)
	if !hasGPS {
		lonPtr = nil
		latPtr = nil
	}
	ca, _ := parseFlexibleTime(derefStr(r["created_at"]))
	ua, _ := parseFlexibleTime(derefStr(r["updated_at"]))
	return TerminalLedger{
		ID:                  id,
		DeviceAddr:          addr,
		Name:                derefStr(r["name"]),
		ProjectID:           pid,
		ProjectName:         derefStr(r["project_name"]),
		SiteID:              sid,
		SiteName:            derefStr(r["site_name"]),
		SiteGroup:           derefStr(r["site_group"]),
		ProtocolVersion:     derefStrDefault(r["protocol_version"], protocol.Version14Plus4N),
		TemplateID:          derefStr(r["template_id"]),
		Lon:                 lonPtr,
		Lat:                 latPtr,
		HasGPS:              hasGPS,
		LocationSource:      locationSourceFor(lonPtr, latPtr, manual),
		CoordSystem:         derefStrDefault(r["coord_system"], "WGS84"),
		ManualCoordOverride: manual,
		LocationUpdatedAt:   locAt,
		OnlineStatus:        derefStrDefault(r["online_status"], "offline"),
		LastSeenAt:          seenAt,
		LatestMetrics:       metrics,
		FirmwareVer:         derefStr(r["firmware_ver"]),
		Remark:              derefStr(r["remark"]),
		CreatedAt:           ca,
		UpdatedAt:           ua,
	}
}

func (m *Manager) syncHubTerminals() {
	m.mu.RLock()
	list := make([]TerminalLedger, 0, len(m.terminals))
	for _, t := range m.terminals {
		site := m.sites[t.SiteID]
		if site.SiteGroup != "" {
			t.SiteGroup = site.SiteGroup
		}
		if site.Name != "" {
			t.SiteName = site.Name
		}
		if p, ok := m.projects[t.ProjectID]; ok {
			t.ProjectName = p.Name
		}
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

	grp := site.SiteGroup
	if grp == "" {
		grp = t.SiteGroup
	}
	sName := site.Name
	if sName == "" {
		sName = t.SiteName
	}
	pName := prj.Name
	if pName == "" {
		pName = t.ProjectName
	}

	m.hub.UpsertTerminal(snapshot.TerminalSnapshot{
		ID:                  t.ID,
		DeviceAddr:          t.DeviceAddr,
		Name:                t.Name,
		ProjectID:           t.ProjectID,
		ProjectName:         pName,
		SiteID:              t.SiteID,
		SiteCode:            site.Code,
		SiteName:            sName,
		SiteGroup:           grp,
		ProtocolVersion:     t.ProtocolVersion,
		TemplateID:          t.TemplateID,
		Lon:                 cloneFloat64Ptr(t.Lon),
		Lat:                 cloneFloat64Ptr(t.Lat),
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

// --- Bootstrap Metadata & Standalone Unit-Test Seed (Aligned 1:1 with V2.0 Golden Spec & 04_seed_demo.sql) ---

func (m *Manager) seedSchemaMetadataOnlyLocked() {
	now := time.Now().UTC()
	cols := []NoCodeColumn{
		{ID: 1, TableName: "telemetry_records", ColKey: "temperature", DisplayName: "水温/机柜温度", DataType: "number", Unit: "°C", SortOrder: 10, UpdatedAt: now},
		{ID: 2, TableName: "telemetry_records", ColKey: "pressure", DisplayName: "管网出水压力", DataType: "number", Unit: "MPa", SortOrder: 20, UpdatedAt: now},
		{ID: 3, TableName: "telemetry_records", ColKey: "flow_rate", DisplayName: "瞬时供水流量", DataType: "number", Unit: "m³/h", SortOrder: 30, UpdatedAt: now},
		{ID: 4, TableName: "telemetry_records", ColKey: "voltage", DisplayName: "终端供电电压", DataType: "number", Unit: "V", SortOrder: 40, UpdatedAt: now},
		{ID: 5, TableName: "telemetry_records", ColKey: "pump_running", DisplayName: "水泵运行状态", DataType: "boolean", Unit: "", SortOrder: 50, UpdatedAt: now},
		{ID: 6, TableName: "telemetry_records", ColKey: "alarm_code", DisplayName: "告警状态码", DataType: "integer", Unit: "", SortOrder: 60, UpdatedAt: now},
		{ID: 7, TableName: "telemetry_records", ColKey: "lon", DisplayName: "WGS84经度", DataType: "gps", Unit: "°E", SortOrder: 70, UpdatedAt: now},
		{ID: 8, TableName: "telemetry_records", ColKey: "lat", DisplayName: "WGS84纬度", DataType: "gps", Unit: "°N", SortOrder: 80, UpdatedAt: now},
	}
	m.nextColumnID = 8
	m.tables["telemetry_records"] = NoCodeTable{
		TableName:     "telemetry_records",
		DisplayName:   "核心终端遥测分区主表",
		IsSystem:      true,
		StoragePolicy: DefaultStoragePolicy(),
		Columns:       cols,
		CreatedAt:     now,
		UpdatedAt:     now,
	}

	for _, fk := range []string{"temperature", "pressure", "flow_rate", "voltage", "pump_running", "alarm_code", "lon", "lat"} {
		m.nextMappingID++
		m.mappings = append(m.mappings, FieldMapping{
			ID:              m.nextMappingID,
			TemplateID:      protocol.DefaultTemplate14ID,
			CmdHex:          protocol.FormatCmdHex(protocol.CmdTelemetryReport14),
			FieldKey:        fk,
			TargetTable:     "telemetry_records",
			TargetColumn:    fk,
			SyncToLedgerGPS: fk == "lon" || fk == "lat",
			UpdatedAt:       now,
		})
	}
	for _, fk := range []string{"temperature", "pressure", "voltage", "pump_running"} {
		m.nextMappingID++
		m.mappings = append(m.mappings, FieldMapping{
			ID:              m.nextMappingID,
			TemplateID:      protocol.DefaultTemplate10ID,
			CmdHex:          protocol.FormatCmdHex(protocol.CmdLegacyReport4),
			FieldKey:        fk,
			TargetTable:     "telemetry_records",
			TargetColumn:    fk,
			SyncToLedgerGPS: false,
			UpdatedAt:       now,
		})
	}
	m.nextMappingID++
	m.mappings = append(m.mappings, FieldMapping{
		ID:              m.nextMappingID,
		TemplateID:      protocol.DefaultTemplate10ID,
		CmdHex:          protocol.FormatCmdHex(protocol.CmdLegacyStatusOnly),
		FieldKey:        "pump_running",
		TargetTable:     "telemetry_records",
		TargetColumn:    "pump_running",
		SyncToLedgerGPS: false,
		UpdatedAt:       now,
	})
}

func (m *Manager) seedStandaloneDefaultsLocked() {
	m.seedSchemaMetadataOnlyLocked()
	now := time.Now().UTC()
	recentTs := now.Add(-2 * time.Second)
	offlineTs := now.Add(-4 * time.Hour)

	m.projects = map[int64]Project{
		1: {ID: 1, Code: "PRJ-ZB-WATER-01", Name: "浙北智慧水务一期", Region: "浙江省湖州/嘉兴片区", OwnerOrg: "浙北水务集团调度中心", Remark: "覆盖太湖南岸取水加压与杭嘉湖平原管网调蓄节点", CreatedAt: now, UpdatedAt: now},
		2: {ID: 2, Code: "PRJ-WN-PUMP-02", Name: "皖南山区泵站群", Region: "安徽省宣城/黄山山区", OwnerOrg: "皖南引水工程运维管理处", Remark: "山区多级高扬程提水泵站群", CreatedAt: now, UpdatedAt: now},
	}
	m.nextProjectID = 2

	m.sites = map[int64]Site{
		1: {ID: 1, ProjectID: 1, ProjectName: "浙北智慧水务一期", Code: "SITE-ZB-A01", Name: "太湖南岸一号加压站", Address: "浙江省湖州市吴兴区滨湖大道 108 号", SiteGroup: snapshot.SiteGroupA, ContactPerson: "张工 (13805720101)", CreatedAt: now, UpdatedAt: now},
		2: {ID: 2, ProjectID: 1, ProjectName: "浙北智慧水务一期", Code: "SITE-ZB-A02", Name: "杭嘉湖平原二号调蓄站", Address: "浙江省嘉兴市秀洲区运河西路 66 号", SiteGroup: snapshot.SiteGroupA, ContactPerson: "李工 (13805730202)", CreatedAt: now, UpdatedAt: now},
		3: {ID: 3, ProjectID: 2, ProjectName: "皖南山区泵站群", Code: "SITE-WN-B01", Name: "皖南青弋江三级高位泵站", Address: "安徽省宣城市泾县青弋江东路 19 号", SiteGroup: snapshot.SiteGroupB, ContactPerson: "王工 (13905630301)", CreatedAt: now, UpdatedAt: now},
	}
	m.nextSiteID = 3

	fPtr := func(v float64) *float64 { return &v }

	seedTerms := []TerminalLedger{
		{
			ID: 1, DeviceAddr: "0x0101", Name: "太湖取水口1#变频主泵终端", ProjectID: 1, SiteID: 1,
			ProtocolVersion: protocol.Version14Plus4N, TemplateID: protocol.DefaultTemplate14ID,
			Lon: fPtr(120.1086), Lat: fPtr(30.8924), HasGPS: true, LocationSource: "gps_auto", CoordSystem: "WGS84", LocationUpdatedAt: &recentTs,
			OnlineStatus: "online", LastSeenAt: &recentTs, FirmwareVer: "v2.4.1",
			LatestMetrics: map[string]any{"temperature": 22.4, "pressure": 0.42, "flow_rate": 385.6, "voltage": 381.2, "pump_running": true, "alarm_code": 0},
			Remark: "主供水变频泵组，GPS自动定位", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 2, DeviceAddr: "0x0102", Name: "太湖取水口2#恒压备泵终端", ProjectID: 1, SiteID: 1,
			ProtocolVersion: protocol.Version14Plus4N, TemplateID: protocol.DefaultTemplate14ID,
			Lon: fPtr(120.1125), Lat: fPtr(30.8941), HasGPS: true, LocationSource: "gps_auto", CoordSystem: "WGS84", LocationUpdatedAt: &recentTs,
			OnlineStatus: "online", LastSeenAt: &recentTs, FirmwareVer: "v2.4.1",
			LatestMetrics: map[string]any{"temperature": 21.8, "pressure": 0.41, "flow_rate": 362.0, "voltage": 380.5, "pump_running": true, "alarm_code": 0},
			Remark: "双泵并联运行备泵", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 3, DeviceAddr: "0x0103", Name: "南岸出厂主干管超压监测终端", ProjectID: 1, SiteID: 1,
			ProtocolVersion: protocol.Version14Plus4N, TemplateID: protocol.DefaultTemplate14ID,
			Lon: fPtr(120.1168), Lat: fPtr(30.8895), HasGPS: true, LocationSource: "gps_auto", CoordSystem: "WGS84", LocationUpdatedAt: &recentTs,
			OnlineStatus: "alarm", LastSeenAt: &recentTs, FirmwareVer: "v2.4.1",
			LatestMetrics: map[string]any{"temperature": 26.9, "pressure": 0.78, "flow_rate": 412.3, "voltage": 379.0, "pump_running": true, "alarm_code": 2},
			Remark: "管网高压告警(alarm_code=2)", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 4, DeviceAddr: "0x0104", Name: "滨湖大道1#地下阀门井终端", ProjectID: 1, SiteID: 1,
			ProtocolVersion: protocol.Version14Plus4N, TemplateID: protocol.DefaultTemplate14ID,
			Lon: fPtr(120.1210), Lat: fPtr(30.8862), HasGPS: true, LocationSource: "manual_locked", ManualCoordOverride: true, CoordSystem: "WGS84", LocationUpdatedAt: &recentTs,
			OnlineStatus: "online", LastSeenAt: &recentTs, FirmwareVer: "v2.3.8",
			LatestMetrics: map[string]any{"temperature": 19.5, "pressure": 0.39, "flow_rate": 210.4, "voltage": 24.2, "pump_running": false, "alarm_code": 0},
			Remark: "已开启 manual_coord_override 锁定人工测绘 WGS-84 坐标", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 5, DeviceAddr: "0x0201", Name: "秀洲调蓄池进水总管测控终端", ProjectID: 1, SiteID: 2,
			ProtocolVersion: protocol.Version14Plus4N, TemplateID: protocol.DefaultTemplate14ID,
			Lon: fPtr(120.7352), Lat: fPtr(30.7685), HasGPS: true, LocationSource: "gps_auto", CoordSystem: "WGS84", LocationUpdatedAt: &recentTs,
			OnlineStatus: "online", LastSeenAt: &recentTs, FirmwareVer: "v2.4.1",
			LatestMetrics: map[string]any{"temperature": 20.6, "pressure": 0.35, "flow_rate": 295.8, "voltage": 380.1, "pump_running": true, "alarm_code": 0},
			Remark: "平原调蓄进水主力监测点", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 6, DeviceAddr: "0x0202", Name: "运河支线末端离线检修终端", ProjectID: 1, SiteID: 2,
			ProtocolVersion: protocol.Version14Plus4N, TemplateID: protocol.DefaultTemplate14ID,
			Lon: fPtr(120.7420), Lat: fPtr(30.7630), HasGPS: true, LocationSource: "gps_auto", CoordSystem: "WGS84", LocationUpdatedAt: &offlineTs,
			OnlineStatus: "offline", LastSeenAt: &offlineTs, FirmwareVer: "v2.4.0",
			LatestMetrics: map[string]any{"temperature": 18.2, "pressure": 0.00, "flow_rate": 0.0, "voltage": 0.0, "pump_running": false, "alarm_code": 0},
			Remark: "离线终端样本：用于验证 HTTP 409 离线禁止盲控保护", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 7, DeviceAddr: "0x0203", Name: "调蓄站存量10+4N排污泵终端（无GPS模块）", ProjectID: 1, SiteID: 2,
			ProtocolVersion: protocol.Version10Plus4N, TemplateID: protocol.DefaultTemplate10ID,
			Lon: nil, Lat: nil, HasGPS: false, LocationSource: "unknown", CoordSystem: "WGS84", LocationUpdatedAt: nil,
			OnlineStatus: "online", LastSeenAt: &recentTs, FirmwareVer: "v1.1.2-legacy",
			LatestMetrics: map[string]any{"temperature": 23.1, "pressure": 0.28, "voltage": 380.0, "pump_running": true},
			Remark: "老协议 10+4N 无 GPS 终端 (#17 样本1)：lon/lat 为 NULL", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 8, DeviceAddr: "0x0301", Name: "青弋江一级高扬程提水主泵终端", ProjectID: 2, SiteID: 3,
			ProtocolVersion: protocol.Version14Plus4N, TemplateID: protocol.DefaultTemplate14ID,
			Lon: fPtr(118.4265), Lat: fPtr(30.6954), HasGPS: true, LocationSource: "gps_auto", CoordSystem: "WGS84", LocationUpdatedAt: &recentTs,
			OnlineStatus: "online", LastSeenAt: &recentTs, FirmwareVer: "v2.4.1",
			LatestMetrics: map[string]any{"temperature": 24.7, "pressure": 0.64, "flow_rate": 340.2, "voltage": 382.4, "pump_running": true, "alarm_code": 0},
			Remark: "二区 SITE_GROUP_B 核心泵站", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 9, DeviceAddr: "0x0302", Name: "皖南高位清水池存量10+4N终端（无GPS模块）", ProjectID: 2, SiteID: 3,
			ProtocolVersion: protocol.Version10Plus4N, TemplateID: protocol.DefaultTemplate10ID,
			Lon: nil, Lat: nil, HasGPS: false, LocationSource: "unknown", CoordSystem: "WGS84", LocationUpdatedAt: nil,
			OnlineStatus: "online", LastSeenAt: &recentTs, FirmwareVer: "v1.0.9-legacy",
			LatestMetrics: map[string]any{"temperature": 19.8, "pressure": 0.51, "voltage": 379.5, "pump_running": true},
			Remark: "老协议 10+4N 无 GPS 终端 (#17 样本2)：lon/lat 为 NULL", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: 10, DeviceAddr: "0x0303", Name: "山区远端减压阀室离线10+4N终端", ProjectID: 2, SiteID: 3,
			ProtocolVersion: protocol.Version10Plus4N, TemplateID: protocol.DefaultTemplate10ID,
			Lon: fPtr(118.4392), Lat: fPtr(30.7035), HasGPS: true, LocationSource: "manual_locked", ManualCoordOverride: true, CoordSystem: "WGS84", LocationUpdatedAt: &offlineTs,
			OnlineStatus: "offline", LastSeenAt: &offlineTs, FirmwareVer: "v1.0.8-legacy",
			LatestMetrics: map[string]any{"temperature": 16.4, "pressure": 0.12, "voltage": 0.0, "pump_running": false},
			Remark: "山区存量 10+4N 离线终端", CreatedAt: now, UpdatedAt: now,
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
		1: {ID: 1, TerminalID: 1, SiteID: 1, Maintainer: "张工", RecordType: "routine", Summary: "季度例行巡检：核对电磁流量计零点与 14+4N 固件 CRC16 校验正常", HandledAt: now.Add(-7 * 24 * time.Hour), CreatedAt: now},
		2: {ID: 2, TerminalID: 6, SiteID: 2, Maintainer: "李工", RecordType: "repair", Summary: "运河支线供电抢修停机挂牌，现场确认终端离线期间严禁远控合闸", HandledAt: now.Add(-3 * time.Hour), CreatedAt: now},
		3: {ID: 3, TerminalID: 8, SiteID: 3, Maintainer: "王工", RecordType: "routine", Summary: "皖南三级泵站高扬程止回阀与压力变送器标定完成", HandledAt: now.Add(-2 * 24 * time.Hour), CreatedAt: now},
	}
	m.nextMaintID = 3

	m.layouts["default_grid_overview"] = UILayout{
		ID:        1,
		LayoutKey: "default_grid_overview",
		Mode:      "grid",
		Title:     "水务泵站群响应式网格监控页（模式A：PC四列/手机自动单列）",
		UpdatedAt: now,
		ConfigJSON: map[string]any{
			"columns": 4,
			"widgets": []map[string]any{
				{"id": "w-kpi-pressure", "type": "stat_card", "title": "太湖1#主泵出水压力", "colSpan": 1, "deviceAddr": "0x0101", "metricKey": "pressure", "unit": "MPa"},
				{"id": "w-kpi-flow", "type": "radial_gauge", "title": "太湖1#主泵瞬时流量", "colSpan": 1, "deviceAddr": "0x0101", "metricKey": "flow_rate", "unit": "m³/h", "min": 0, "max": 600},
				{"id": "w-ctrl-pump1", "type": "remote_control", "title": "太湖1#主泵受控启停", "colSpan": 1, "deviceAddr": "0x0101", "cmdHex": "0x0101"},
				{"id": "w-trend-main", "type": "trend_chart", "title": "主干管压力与流量趋势", "colSpan": 2, "deviceAddr": "0x0101", "metricKey": "pressure", "fields": []string{"pressure", "flow_rate"}},
			},
		},
	}
	m.layouts["default_pump_scada"] = UILayout{
		ID:        2,
		LayoutKey: "default_pump_scada",
		Mode:      "scada",
		Title:     "太湖南岸加压泵房工艺自由画布组态（模式B：显式绑定设备防误控）",
		UpdatedAt: now,
		ConfigJSON: map[string]any{
			"canvasWidth":  1200,
			"canvasHeight": 680,
			"nodes": []map[string]any{
				{"id": "sc-lamp-0101", "type": "tri_state_lamp", "label": "1#变频主泵状态", "x": 20, "y": 42, "deviceAddr": "0x0101"},
				{"id": "sc-ctrl-0101", "type": "scada_control", "label": "1#主泵远控(14+4N)", "x": 20, "y": 64, "deviceAddr": "0x0101", "cmdHex": "0x0101"},
				{"id": "sc-ctrl-0203", "type": "scada_control", "label": "排污泵远控(10+4N仅启停)", "x": 45, "y": 64, "deviceAddr": "0x0203", "cmdHex": "0x0102"},
				{"id": "sc-ctrl-0202", "type": "scada_control", "label": "离线支线阀(离线禁控)", "x": 70, "y": 64, "deviceAddr": "0x0202", "cmdHex": "0x0101"},
			},
		},
	}
	m.nextLayoutID = 2
}

// --- Standalone Memory Query Helpers (Used ONLY When PostgreSQL Is Not Configured) ---

func (m *Manager) executeQueryStandaloneMemory(
	account string,
	allowedGrp string,
	tableName string,
	cols []NoCodeColumn,
	req QueryRequest,
	devFilter string,
	startTS time.Time,
	endTS time.Time,
	kwLower string,
	page int,
	pageSize int,
	offset int,
) QueryResponse {
	allMatching := m.filterStandaloneMemoryRows(tableName, allowedGrp, req.ProjectID, req.SiteID, devFilter, startTS, endTS, kwLower, req.AlarmOnly)
	sortStandaloneRows(allMatching, req.SortBy, req.SortDir)
	agg := computeAggregations(allMatching, cols)

	total := len(allMatching)
	var pageRows []map[string]any
	if offset < total {
		end := offset + pageSize
		if end > total {
			end = total
		}
		pageRows = allMatching[offset:end]
	} else {
		pageRows = []map[string]any{}
	}
	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	return QueryResponse{
		OK:               true,
		Account:          account,
		AllowedSiteGroup: allowedGrp,
		TableName:        tableName,
		Columns:          cols,
		Items:            pageRows,
		Rows:             pageRows,
		Page:             page,
		PageSize:         pageSize,
		TotalPages:       totalPages,
		Total:            total,
		Aggregations:     agg,
		Summary:          agg,
	}
}

func (m *Manager) filterStandaloneMemoryRows(
	tableName string,
	allowedGrp string,
	projectID int64,
	siteID int64,
	devFilter string,
	startTS time.Time,
	endTS time.Time,
	kwLower string,
	alarmOnly bool,
) []map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]map[string]any, 0, len(m.telemetryHistory))
	for i := len(m.telemetryHistory) - 1; i >= 0; i-- {
		r := m.telemetryHistory[i]
		if r.TableName != tableName {
			continue
		}
		grp := r.SiteGroup
		if grp == "" {
			grp = m.sites[r.SiteID].SiteGroup
		}
		if !snapshot.IsSiteGroupAllowed(allowedGrp, grp) {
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
		if alarmOnly && (r.AlarmCode == nil || *r.AlarmCode <= 0) {
			continue
		}
		item := telemetryRowToMap(r)
		if kwLower != "" && !rowMatchesKeyword(item, kwLower) {
			continue
		}
		out = append(out, item)
	}
	return out
}

func sortStandaloneRows(rows []map[string]any, sortBy string, sortDir string) {
	asc := strings.EqualFold(strings.TrimSpace(sortDir), "asc")
	sb := strings.TrimSpace(sortBy)
	sort.Slice(rows, func(i, j int) bool {
		if sb != "" && sb != "recorded_at" && sb != "recordedAt" {
			vi, oki := numFromMap(rows[i], sb)
			vj, okj := numFromMap(rows[j], sb)
			if oki && okj && vi != vj {
				if asc {
					return vi < vj
				}
				return vi > vj
			}
		}
		ti, _ := rows[i]["recordedAt"].(string)
		tj, _ := rows[j]["recordedAt"].(string)
		if ti != tj {
			if asc {
				return ti < tj
			}
			return ti > tj
		}
		idi, _ := rows[i]["id"].(int64)
		idj, _ := rows[j]["id"].(int64)
		if asc {
			return idi < idj
		}
		return idi > idj
	})
}

func decodePGTelemetryMapRows(rows PGRows) []map[string]any {
	out := make([]map[string]any, 0, len(rows.Rows))
	for _, mr := range rows.MapRows() {
		item := make(map[string]any, len(mr)+8)
		if metricsStr := derefStr(mr["metrics"]); metricsStr != "" {
			var mMap map[string]any
			if json.Unmarshal([]byte(metricsStr), &mMap) == nil {
				for k, v := range mMap {
					item[k] = v
					item[snakeToCamel(k)] = v
				}
			}
		}
		for col, valPtr := range mr {
			if valPtr == nil {
				// Preserve explicit SQL NULL for nullable columns (alarm_code, flow_rate, lon, lat, etc.)
				switch col {
				case "temperature", "pressure", "flow_rate", "voltage", "pump_running", "alarm_code", "lon", "lat":
					item[col] = nil
					item[snakeToCamel(col)] = nil
				}
				continue
			}
			val := *valPtr
			switch col {
			case "id":
				item["id"], _ = strconv.ParseInt(val, 10, 64)
			case "record_uid":
				item["recordUid"] = val
			case "recorded_at":
				if ts, err := parseFlexibleTime(val); err == nil {
					item["recordedAt"] = ts.UTC().Format(time.RFC3339)
					item["recorded_at"] = item["recordedAt"]
				} else {
					item["recordedAt"] = val
				}
			case "device_addr":
				norm := protocol.NormalizeDeviceAddr(val)
				item["deviceAddr"] = norm
				item["device_addr"] = norm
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
			case "alarm_code":
				iv, _ := strconv.Atoi(val)
				item["alarm_code"] = iv
				item["alarmCode"] = iv
			case "metrics":
			default:
				if f, fErr := strconv.ParseFloat(val, 64); fErr == nil {
					item[col] = f
					item[snakeToCamel(col)] = f
				} else {
					item[col] = val
				}
			}
		}
		out = append(out, item)
	}
	return out
}

// --- Pure Formatting, CSV Formula-Injection Sanitization & Deref Helpers ---

// SanitizeCSVCell defends exported CSV/Excel cells against spreadsheet formula execution (`=`, `+`, `-` non-numeric, `@`, `\t`, `\r`) (#32).
func SanitizeCSVCell(s string) string {
	if s == "" {
		return ""
	}
	trimmed := strings.TrimLeft(s, " ")
	if trimmed == "" {
		return s
	}
	first := s[0]
	if first == '\t' || first == '\r' || first == '=' || first == '+' || first == '@' {
		return "'" + s
	}
	tFirst := trimmed[0]
	if tFirst == '=' || tFirst == '+' || tFirst == '@' {
		return "'" + s
	}
	if first == '-' || tFirst == '-' {
		if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return s
		}
		return "'" + s
	}
	return s
}

func formatCSVCell(v any) string {
	if v == nil {
		return ""
	}
	var raw string
	switch val := v.(type) {
	case string:
		raw = val
	case bool:
		if val {
			raw = "运行 (true)"
		} else {
			raw = "停止 (false)"
		}
	case float64:
		raw = strconv.FormatFloat(val, 'f', -1, 64)
	case int:
		raw = strconv.Itoa(val)
	case int64:
		raw = strconv.FormatInt(val, 10)
	case uint16:
		raw = strconv.FormatUint(uint64(val), 10)
	default:
		raw = fmt.Sprintf("%v", val)
	}
	return SanitizeCSVCell(raw)
}

func normalizeNoCodeDataType(dt string) string {
	switch strings.ToLower(strings.TrimSpace(dt)) {
	case "number", "float", "float32", "float64", "double", "double precision", "numeric", "decimal", "数值", "小数":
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
	m["recordUid"] = r.RecordUID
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
		"2006-01-02 15:04:05+00",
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

func cloneFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func locationSourceFor(lon *float64, lat *float64, manual bool) string {
	if lon == nil || lat == nil || !protocol.IsValidGPS(*lon, *lat) {
		return "unknown"
	}
	if manual {
		return "manual_locked"
	}
	return "gps_auto"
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

func derefFloatPtr(p *string) *float64 {
	if p == nil {
		return nil
	}
	s := strings.TrimSpace(*p)
	if s == "" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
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
