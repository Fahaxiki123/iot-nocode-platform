package snapshot

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"iot-gateway/internal/protocol"
)

const (
	SiteGroupAll = "ALL"
	SiteGroupA   = "SITE_GROUP_A"
	SiteGroupB   = "SITE_GROUP_B"
	ClaimPending = "pending_claim"
	ClaimClaimed = "claimed"
)

// UDPStats summarizes datagram duplicate & out-of-order tracking on a terminal.
type UDPStats struct {
	TotalPackets uint64 `json:"totalPackets"`
	Duplicates   uint64 `json:"duplicates"`
	OutOfOrder   uint64 `json:"outOfOrder"`
	LastSeqID    uint16 `json:"lastSeqId"`
}

// TerminalSnapshot holds the live in-memory telemetry, nullable GPS, and online state of one terminal.
// Lon and Lat are nullable (*float64 -> JSON null when unknown) so missing GPS is NEVER disguised as fake coordinates (#17).
type TerminalSnapshot struct {
	ID                       int64                `json:"id"`
	DeviceAddr               string               `json:"deviceAddr"`
	Name                     string               `json:"name"`
	ProjectID                int64                `json:"projectId"`
	ProjectName              string               `json:"projectName"`
	SiteID                   int64                `json:"siteId"`
	SiteCode                 string               `json:"siteCode"`
	SiteName                 string               `json:"siteName"`
	SiteGroup                string               `json:"siteGroup"`
	ProtocolVersion          string               `json:"protocolVersion"` // "14+4N" | "10+4N"
	TemplateID               string               `json:"templateId"`
	TemplateRevision         int                  `json:"templateRevision,omitempty"`
	ClaimStatus              string               `json:"claimStatus"`
	CommMode                 string               `json:"commMode"`
	ReportIntervalSec        int                  `json:"reportIntervalSec"`
	MaxMissedReports         int                  `json:"maxMissedReports"`
	GraceSec                 int                  `json:"graceSec"`
	LastCommAt               *time.Time           `json:"lastCommAt"`
	LastCollectedAt          *time.Time           `json:"lastCollectedAt"`
	LastRegularAt            *time.Time           `json:"lastRegularAt"`
	NextExpectedCheckinAt    *time.Time           `json:"nextExpectedCheckinAt"`
	OfflineDeadlineAt        *time.Time           `json:"offlineDeadlineAt"`
	DownlinkSessionAvailable bool                 `json:"downlinkSessionAvailable"`
	MetricCollectedAt        map[string]time.Time `json:"metricCollectedAt"`
	MetricCommands           map[string]string    `json:"metricCommands"`
	StaleMetrics             []string             `json:"staleMetrics"`
	Lon                      *float64             `json:"lon"`
	Lat                      *float64             `json:"lat"`
	HasGPS                   bool                 `json:"hasGps"`
	LocationSource           string               `json:"locationSource"` // "manual_locked" | "gps_auto" | "unknown"
	CoordSystem              string               `json:"coordSystem"`
	ManualCoordOverride      bool                 `json:"manualCoordOverride"`
	LocationUpdatedAt        *time.Time           `json:"locationUpdatedAt,omitempty"`
	OnlineStatus             string               `json:"onlineStatus"` // "online" | "sleeping" | "offline"
	Online                   bool                 `json:"online"`
	ActiveSessionID          string               `json:"activeSessionId,omitempty"`
	AlarmActive              bool                 `json:"alarmActive"`
	AlarmCode                int                  `json:"alarmCode"`
	StatusBadge              string               `json:"statusBadge"` // "online" | "alarm" | "offline"
	LastSeenAt               *time.Time           `json:"lastSeenAt,omitempty"`
	Transport                string               `json:"transport,omitempty"`
	LastSeqID                uint16               `json:"lastSeqId"`
	LatestMetrics            map[string]any       `json:"latestMetrics"`
	FirmwareVer              string               `json:"firmwareVer,omitempty"`
	Remark                   string               `json:"remark,omitempty"`
	UDPStats                 UDPStats             `json:"udpStats"`
}

// SummaryMetrics provides global HUD counters for the Web Portal & Offline GIS Screen.
type SummaryMetrics struct {
	Total           int   `json:"total"`
	Online          int   `json:"online"`
	Offline         int   `json:"offline"`
	Alarm           int   `json:"alarm"`
	UnknownLocation int   `json:"unknownLocation"`
	FramesPerSec    int64 `json:"framesPerSec"`
	WALBuffered     int   `json:"walBuffered"`
	DBConnected     bool  `json:"dbConnected"`
}

// RealtimeEvent represents a WebSocket push payload on /ws/realtime.
type RealtimeEvent struct {
	Type             string             `json:"type"`
	Event            string             `json:"event"`
	Timestamp        time.Time          `json:"timestamp"`
	Account          string             `json:"account,omitempty"`
	AllowedSiteGroup string             `json:"allowedSiteGroup,omitempty"`
	WALPendingCount  int                `json:"walPendingCount"`
	Summary          *SummaryMetrics    `json:"summary,omitempty"`
	Terminals        []TerminalSnapshot `json:"terminals"`
	Receipt          any                `json:"receipt,omitempty"`
	Command          any                `json:"command,omitempty"`
	Anomaly          any                `json:"anomaly,omitempty"`
}

type subscriber struct {
	account          string
	allowedSiteGroup string
	globalAdmin      bool
	sessionToken     string
	closeFn          func()
	ch               chan RealtimeEvent
}

// Hub maintains live states for 200+ terminals and drives the 1-second WebSocket snapshot broadcaster.
type Hub struct {
	mu              sync.RWMutex
	terminals       map[string]*TerminalSnapshot // key: normalized DeviceAddr ("0101")
	accountGroups   map[string]string            // account -> "ALL" or comma-separated site groups
	directoryLoaded bool
	offlineTimeout  time.Duration
	now             func() time.Time

	subMu       sync.RWMutex
	subscribers map[uint64]*subscriber
	nextSubID   uint64

	framesInWindow atomic.Int64
	lastFPS        atomic.Int64
	statusFn       func() (dbConnected bool, walBuffered int)
}

// NewHub constructs the 1-second realtime snapshot hub.
func NewHub(offlineTimeout time.Duration) *Hub {
	if offlineTimeout <= 0 {
		offlineTimeout = 30 * time.Second
	}
	return &Hub{
		terminals:      make(map[string]*TerminalSnapshot, 256),
		offlineTimeout: offlineTimeout,
		now:            time.Now,
		subscribers:    make(map[uint64]*subscriber),
		accountGroups: map[string]string{
			"admin":           SiteGroupAll,
			"operator_site_a": SiteGroupA,
			"operator_site_b": SiteGroupB,
		},
	}
}

// SetStorageStatusProvider wires DB connection & WAL depth counters into 1s snapshot summaries.
func (h *Hub) SetStorageStatusProvider(fn func() (dbConnected bool, walBuffered int)) {
	h.mu.Lock()
	h.statusFn = fn
	h.mu.Unlock()
}

// PurgeAll clears all in-memory terminals (called before syncing authoritative rows from PostgreSQL so boot demo rows never leak!).
func (h *Hub) PurgeAll() {
	h.mu.Lock()
	h.terminals = make(map[string]*TerminalSnapshot, 256)
	h.mu.Unlock()
}

// PruneTerminals applies the authoritative set of canonical device addresses
// without dropping still-live sessions or newer samples during a DB outage.
func (h *Hub) PruneTerminals(keep map[string]bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for addr := range h.terminals {
		if !keep[addr] {
			delete(h.terminals, addr)
		}
	}
}

// UpsertTerminal seeds or updates terminal ledger metadata in the live snapshot hub.
func (h *Hub) UpsertTerminal(t TerminalSnapshot) {
	addr := protocol.NormalizeDeviceAddr(t.DeviceAddr)
	if addr == "" {
		return
	}
	t.DeviceAddr = addr
	if t.CoordSystem == "" {
		t.CoordSystem = "WGS84"
	}
	if t.ProtocolVersion == "" {
		t.ProtocolVersion = protocol.Version14Plus4N
	}
	if t.CommMode == "" {
		t.CommMode = ModeAlwaysOnline
	}
	if t.ClaimStatus == "" && t.SiteGroup != "" {
		t.ClaimStatus = ClaimClaimed
	}
	if t.ClaimStatus != ClaimClaimed || t.SiteGroup == "" {
		t.ClaimStatus = ClaimPending
		t.SiteGroup = ""
	}
	if t.LastCommAt == nil {
		t.LastCommAt = t.LastSeenAt
	}
	t.LastSeenAt = t.LastCommAt
	h.mu.Lock()
	if existing, ok := h.terminals[addr]; ok {
		if t.ID == 0 && existing.ID > 0 {
			t.ID = existing.ID
		}
		if existing.ID != 0 && t.ID != existing.ID || existing.TemplateID != t.TemplateID || existing.ProtocolVersion != t.ProtocolVersion ||
			existing.TemplateRevision != 0 && t.TemplateRevision != 0 && t.TemplateRevision != existing.TemplateRevision ||
			existing.ClaimStatus != t.ClaimStatus || existing.SiteID != t.SiteID || existing.SiteGroup != t.SiteGroup {
			// A new owner or protocol must never inherit a live control route or measurements.
			t.clearRuntime()
		} else {
			if t.TemplateRevision == 0 {
				t.TemplateRevision = existing.TemplateRevision
			}
			if existing.LastCommAt != nil && (t.LastCommAt == nil || !t.LastCommAt.After(*existing.LastCommAt)) {
				t.LastSeenAt, t.LastCommAt = existing.LastSeenAt, existing.LastCommAt
				t.LastRegularAt, t.LastCollectedAt = existing.LastRegularAt, existing.LastCollectedAt
				t.LatestMetrics, t.MetricCollectedAt, t.MetricCommands = existing.LatestMetrics, existing.MetricCollectedAt, existing.MetricCommands
				t.OnlineStatus, t.AlarmCode = existing.OnlineStatus, existing.AlarmCode
				if !t.ManualCoordOverride && !existing.ManualCoordOverride && existing.LocationUpdatedAt != nil && (t.LocationUpdatedAt == nil || existing.LocationUpdatedAt.After(*t.LocationUpdatedAt)) {
					t.Lon, t.Lat, t.LocationUpdatedAt = existing.Lon, existing.Lat, existing.LocationUpdatedAt
				}
			}
			t.ActiveSessionID, t.Transport, t.LastSeqID, t.UDPStats = existing.ActiveSessionID, existing.Transport, existing.LastSeqID, existing.UDPStats
		}
	}
	t.StaleMetrics = nil
	t.restoreStatus(h.now().UTC(), h.offlineTimeout)
	cp := cloneSnapshot(t)
	h.terminals[addr] = &cp
	h.mu.Unlock()
}

// RestoreRuntime accepts only a newer checkpoint for the identical binding.
// A late DB callback must not change ledger metadata or open a live route.
func (h *Hub) RestoreRuntime(s TerminalSnapshot) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.terminals[protocol.NormalizeDeviceAddr(s.DeviceAddr)]
	if t == nil || t.ClaimStatus != ClaimClaimed || t.ID != s.ID || t.SiteID != s.SiteID ||
		t.TemplateID != s.TemplateID || t.TemplateRevision != s.TemplateRevision || s.LastCommAt == nil ||
		(t.LastCommAt != nil && !s.LastCommAt.After(*t.LastCommAt)) {
		return
	}
	s = cloneSnapshot(s)
	t.LastCommAt, t.LastSeenAt = s.LastCommAt, s.LastCommAt
	t.LastRegularAt, t.LastCollectedAt = s.LastRegularAt, s.LastCollectedAt
	t.LatestMetrics, t.MetricCollectedAt, t.MetricCommands = s.LatestMetrics, s.MetricCollectedAt, s.MetricCommands
	if !t.ManualCoordOverride && s.LocationUpdatedAt != nil && (t.LocationUpdatedAt == nil || s.LocationUpdatedAt.After(*t.LocationUpdatedAt)) {
		t.Lon, t.Lat, t.LocationUpdatedAt = s.Lon, s.Lat, s.LocationUpdatedAt
	}
	t.ActiveSessionID, t.OnlineStatus, t.AlarmCode = "", "offline", 0
	t.restoreStatus(h.now().UTC(), h.offlineTimeout)
}

func (t *TerminalSnapshot) restoreStatus(now time.Time, offlineTimeout time.Duration) {
	t.updateSchedule(offlineTimeout)
	if t.OfflineDeadlineAt == nil || now.After(*t.OfflineDeadlineAt) {
		t.OnlineStatus, t.ActiveSessionID = "offline", ""
	} else if t.periodic() && t.ActiveSessionID == "" {
		t.OnlineStatus = "sleeping"
	} else if !t.periodic() && t.OnlineStatus == "sleeping" {
		t.OnlineStatus = "offline"
	}
	t.refreshStaleMetrics(now, offlineTimeout)
	recomputeDerivedStatus(t)
}

// BindTerminalDatabaseID updates the database ID of an auto-discovered terminal after PostgreSQL RETURNING id completes.
func (h *Hub) BindTerminalDatabaseID(deviceAddr string, dbID int64, siteID int64, projectID int64, siteGroup string) {
	addr := protocol.NormalizeDeviceAddr(deviceAddr)
	h.mu.Lock()
	if t, ok := h.terminals[addr]; ok && t.ID == 0 {
		if dbID > 0 {
			t.ID = dbID
		}
		if t.ClaimStatus == ClaimClaimed && siteID > 0 {
			t.SiteID = siteID
		}
		if t.ClaimStatus == ClaimClaimed && projectID > 0 {
			t.ProjectID = projectID
		}
		if t.ClaimStatus == ClaimClaimed && siteGroup != "" {
			t.SiteGroup = siteGroup
		}
	}
	h.mu.Unlock()
}

// ClearTerminalSession revokes a lost downlink immediately. Scheduled sleepers stay in their check-in window.
func (h *Hub) ClearTerminalSession(deviceAddr string, brokenSessionID string) {
	addr := protocol.NormalizeDeviceAddr(deviceAddr)
	h.mu.Lock()
	if t, ok := h.terminals[addr]; ok && (brokenSessionID == "" || t.ActiveSessionID == brokenSessionID) {
		t.ActiveSessionID = ""
		if t.periodic() && t.Online && t.OfflineDeadlineAt != nil {
			t.OnlineStatus = "sleeping"
		} else {
			t.OnlineStatus = "offline"
		}
		recomputeDerivedStatus(t)
	}
	h.mu.Unlock()
}

// RemoveTerminal deletes a terminal from the live snapshot map when removed from ledger.
func (h *Hub) RemoveTerminal(deviceAddr string) {
	addr := protocol.NormalizeDeviceAddr(deviceAddr)
	h.mu.Lock()
	delete(h.terminals, addr)
	h.mu.Unlock()
}

// GetTerminal fetches a single terminal snapshot by deviceAddr.
func (h *Hub) GetTerminal(deviceAddr string) (TerminalSnapshot, bool) {
	addr := protocol.NormalizeDeviceAddr(deviceAddr)
	h.mu.RLock()
	defer h.mu.RUnlock()
	if t, ok := h.terminals[addr]; ok {
		return cloneSnapshot(*t), true
	}
	return TerminalSnapshot{}, false
}

// LookupDeviceBinding returns the registered protocol binding for deviceAddr (#11).
func (h *Hub) LookupDeviceBinding(deviceAddr string) protocol.DeviceBinding {
	addr := protocol.NormalizeDeviceAddr(deviceAddr)
	h.mu.RLock()
	defer h.mu.RUnlock()
	if t, ok := h.terminals[addr]; ok {
		return protocol.DeviceBinding{
			Bound:           true,
			ProtocolVersion: t.ProtocolVersion,
			TemplateID:      t.TemplateID,
		}
	}
	return protocol.DeviceBinding{Bound: false}
}

// Run starts the 1-second snapshot_tick broadcaster and offline watchdog until ctx is cancelled.
func (h *Hub) Run(ctx context.Context) {
	tick1s := time.NewTicker(1 * time.Second)
	defer tick1s.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick1s.C:
			fps := h.framesInWindow.Swap(0)
			h.lastFPS.Store(fps)
			h.sweepOffline(now)
			h.broadcastSnapshotTick(now.UTC())
		}
	}
}

func (h *Hub) sweepOffline(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, t := range h.terminals {
		if t.Online && (t.OfflineDeadlineAt == nil || now.After(*t.OfflineDeadlineAt)) {
			t.OnlineStatus = "offline"
			t.ActiveSessionID = ""
		}
		t.refreshStaleMetrics(now, h.offlineTimeout)
		recomputeDerivedStatus(t)
	}
}

func recomputeDerivedStatus(t *TerminalSnapshot) {
	sleeping := t.OnlineStatus == "sleeping"
	isOnline := sleeping || strings.EqualFold(t.OnlineStatus, "online") || strings.EqualFold(t.OnlineStatus, "alarm")
	wasTaggedAlarm := strings.EqualFold(t.OnlineStatus, "alarm")
	t.Online = isOnline
	t.DownlinkSessionAvailable = isOnline && !sleeping && t.ActiveSessionID != "" && t.ClaimStatus == ClaimClaimed
	if ac, ok := t.LatestMetrics["alarm_code"]; ok {
		switch v := ac.(type) {
		case int:
			t.AlarmCode = v
		case float64:
			t.AlarmCode = int(v)
		}
	}
	t.AlarmActive = isOnline && (t.AlarmCode > 0 && !slices.Contains(t.StaleMetrics, "alarm_code") || wasTaggedAlarm && len(t.LatestMetrics) == 0)
	if !t.Online {
		t.OnlineStatus = "offline"
		t.StatusBadge = "offline"
	} else {
		if !sleeping {
			t.OnlineStatus = "online"
		}
		if t.AlarmActive {
			t.StatusBadge = "alarm"
		} else {
			t.StatusBadge = t.OnlineStatus
		}
	}

	if t.Lon != nil && t.Lat != nil && protocol.IsValidGPS(*t.Lon, *t.Lat) {
		t.HasGPS = true
		if t.ManualCoordOverride {
			t.LocationSource = "manual_locked"
		} else {
			t.LocationSource = "gps_auto"
		}
	} else {
		t.Lon = nil
		t.Lat = nil
		t.HasGPS = false
		t.LocationSource = "unknown"
	}
}

func cloneSnapshot(t TerminalSnapshot) TerminalSnapshot {
	cp := t
	cp.Lon = cloneFloatPtr(t.Lon)
	cp.Lat = cloneFloatPtr(t.Lat)
	cp.LastSeenAt = cloneTime(t.LastSeenAt)
	cp.LastCommAt = cloneTime(t.LastCommAt)
	cp.LastCollectedAt = cloneTime(t.LastCollectedAt)
	cp.LastRegularAt = cloneTime(t.LastRegularAt)
	cp.NextExpectedCheckinAt = cloneTime(t.NextExpectedCheckinAt)
	cp.OfflineDeadlineAt = cloneTime(t.OfflineDeadlineAt)
	cp.LocationUpdatedAt = cloneTime(t.LocationUpdatedAt)
	cp.LatestMetrics = maps.Clone(t.LatestMetrics)
	cp.MetricCollectedAt = maps.Clone(t.MetricCollectedAt)
	cp.MetricCommands = maps.Clone(t.MetricCommands)
	cp.StaleMetrics = slices.Clone(t.StaleMetrics)
	if cp.StaleMetrics == nil {
		cp.StaleMetrics = []string{}
	}
	if cp.LatestMetrics == nil {
		cp.LatestMetrics = make(map[string]any)
	}
	if cp.MetricCollectedAt == nil {
		cp.MetricCollectedAt = make(map[string]time.Time)
	}
	if cp.MetricCommands == nil {
		cp.MetricCommands = make(map[string]string)
	}
	return cp
}

func cloneFloatPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneTime(p *time.Time) *time.Time {
	if p == nil {
		return nil
	}
	t := *p
	return &t
}
