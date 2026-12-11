package snapshot

import (
	"context"
	"sort"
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
	ID                  int64          `json:"id"`
	DeviceAddr          string         `json:"deviceAddr"`
	Name                string         `json:"name"`
	ProjectID           int64          `json:"projectId"`
	ProjectName         string         `json:"projectName"`
	SiteID              int64          `json:"siteId"`
	SiteCode            string         `json:"siteCode"`
	SiteName            string         `json:"siteName"`
	SiteGroup           string         `json:"siteGroup"`
	ProtocolVersion     string         `json:"protocolVersion"` // "14+4N" | "10+4N"
	TemplateID          string         `json:"templateId"`
	Lon                 *float64       `json:"lon"`
	Lat                 *float64       `json:"lat"`
	HasGPS              bool           `json:"hasGps"`
	LocationSource      string         `json:"locationSource"` // "manual_locked" | "gps_auto" | "unknown"
	CoordSystem         string         `json:"coordSystem"`
	ManualCoordOverride bool           `json:"manualCoordOverride"`
	LocationUpdatedAt   *time.Time     `json:"locationUpdatedAt,omitempty"`
	OnlineStatus        string         `json:"onlineStatus"` // "online" | "offline"
	Online              bool           `json:"online"`
	ActiveSessionID     string         `json:"activeSessionId,omitempty"`
	AlarmActive         bool           `json:"alarmActive"`
	AlarmCode           int            `json:"alarmCode"`
	StatusBadge         string         `json:"statusBadge"` // "online" | "alarm" | "offline"
	LastSeenAt          *time.Time     `json:"lastSeenAt,omitempty"`
	Transport           string         `json:"transport,omitempty"`
	LastSeqID           uint16         `json:"lastSeqId"`
	LatestMetrics       map[string]any `json:"latestMetrics"`
	FirmwareVer         string         `json:"firmwareVer,omitempty"`
	Remark              string         `json:"remark,omitempty"`
	UDPStats            UDPStats       `json:"udpStats"`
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
	Terminals        []TerminalSnapshot `json:"terminals,omitempty"`
	Receipt          any                `json:"receipt,omitempty"`
	Command          any                `json:"command,omitempty"`
	Anomaly          any                `json:"anomaly,omitempty"`
}

type subscriber struct {
	id               uint64
	account          string
	allowedSiteGroup string
	sessionToken     string
	closeFn          func()
	ch               chan RealtimeEvent
}

// Hub maintains live states for 200+ terminals and drives the 1-second WebSocket snapshot broadcaster.
type Hub struct {
	mu             sync.RWMutex
	terminals      map[string]*TerminalSnapshot // key: normalized DeviceAddr ("0101")
	accountGroups  map[string]string            // account -> "ALL" | "SITE_GROUP_A" | "SITE_GROUP_B"
	offlineTimeout time.Duration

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

// SetAccountPermissions merges account -> allowed_site_group bindings from PostgreSQL.
func (h *Hub) SetAccountPermissions(perms map[string]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for acct, grp := range perms {
		if acct != "" && grp != "" {
			h.accountGroups[strings.ToLower(strings.TrimSpace(acct))] = strings.ToUpper(strings.TrimSpace(grp))
		}
	}
}

// AllowedSiteGroup resolves the RBAC site-group boundary for an authenticated account.
func (h *Hub) AllowedSiteGroup(account string) string {
	norm := strings.ToLower(strings.TrimSpace(account))
	if norm == "" {
		return ""
	}
	h.mu.RLock()
	grp, ok := h.accountGroups[norm]
	h.mu.RUnlock()
	if ok {
		return grp
	}
	return ""
}

// IsSiteGroupAllowed checks if targetSiteGroup is accessible under allowedGroup.
func IsSiteGroupAllowed(allowedGroup string, targetSiteGroup string) bool {
	if strings.EqualFold(allowedGroup, SiteGroupAll) || allowedGroup == "*" {
		return true
	}
	if allowedGroup == "" {
		return false
	}
	return strings.EqualFold(allowedGroup, strings.TrimSpace(targetSiteGroup))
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
	if t.TemplateID == "" {
		if t.ProtocolVersion == protocol.Version10Plus4N {
			t.TemplateID = protocol.DefaultTemplate10ID
		} else {
			t.TemplateID = protocol.DefaultTemplate14ID
		}
	}
	if t.LatestMetrics == nil {
		t.LatestMetrics = make(map[string]any)
	}
	recomputeDerivedStatus(&t)

	h.mu.Lock()
	if existing, ok := h.terminals[addr]; ok {
		if t.ID == 0 && existing.ID > 0 {
			t.ID = existing.ID
		}
		if t.LastSeenAt == nil && existing.LastSeenAt != nil {
			t.LastSeenAt = existing.LastSeenAt
			t.OnlineStatus = existing.OnlineStatus
		}
		if len(t.LatestMetrics) == 0 && len(existing.LatestMetrics) > 0 {
			t.LatestMetrics = cloneMetrics(existing.LatestMetrics)
		}
		if !t.ManualCoordOverride && (t.Lon == nil || t.Lat == nil) && existing.Lon != nil && existing.Lat != nil {
			t.Lon = cloneFloatPtr(existing.Lon)
			t.Lat = cloneFloatPtr(existing.Lat)
			t.LocationUpdatedAt = existing.LocationUpdatedAt
		}
		if t.ActiveSessionID == "" {
			t.ActiveSessionID = existing.ActiveSessionID
		}
		if t.Transport == "" {
			t.Transport = existing.Transport
		}
		if t.LastSeqID == 0 {
			t.LastSeqID = existing.LastSeqID
		}
		t.UDPStats = existing.UDPStats
		recomputeDerivedStatus(&t)
	}
	cp := cloneSnapshot(t)
	h.terminals[addr] = &cp
	h.mu.Unlock()
}

// BindTerminalDatabaseID updates the database ID of an auto-discovered terminal after PostgreSQL RETURNING id completes.
func (h *Hub) BindTerminalDatabaseID(deviceAddr string, dbID int64, siteID int64, projectID int64, siteGroup string) {
	addr := protocol.NormalizeDeviceAddr(deviceAddr)
	h.mu.Lock()
	if t, ok := h.terminals[addr]; ok {
		if dbID > 0 {
			t.ID = dbID
		}
		if siteID > 0 {
			t.SiteID = siteID
		}
		if projectID > 0 {
			t.ProjectID = projectID
		}
		if siteGroup != "" {
			t.SiteGroup = siteGroup
		}
	}
	h.mu.Unlock()
}

// ClearTerminalSession clears ActiveSessionID when a TCP connection drops (marking offline if disconnected).
func (h *Hub) ClearTerminalSession(deviceAddr string, brokenSessionID string) {
	addr := protocol.NormalizeDeviceAddr(deviceAddr)
	h.mu.Lock()
	if t, ok := h.terminals[addr]; ok && (brokenSessionID == "" || t.ActiveSessionID == brokenSessionID) {
		t.ActiveSessionID = ""
		t.Online = false
		t.OnlineStatus = "offline"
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

// ApplyTelemetryIngest updates a terminal's live snapshot upon receiving a valid uplink frame.
// Never assigns a fake positive database ID (uses ID=0 until PG upsert returns real ID) and never assigns fake default coordinates!
func (h *Hub) ApplyTelemetryIngest(
	deviceAddr string,
	protoVersion string,
	templateID string,
	seqID uint16,
	transportName string,
	sessionID string,
	values map[string]float64,
	hasGPS bool,
	wgsLon float64,
	wgsLat float64,
	udpStats *UDPStats,
	receivedAt time.Time,
) TerminalSnapshot {
	h.framesInWindow.Add(1)
	addr := protocol.NormalizeDeviceAddr(deviceAddr)
	if receivedAt.IsZero() {
		receivedAt = time.Now().UTC()
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	t, exists := h.terminals[addr]
	if !exists {
		// ID is 0 (unknown to DB yet -> SQL NULL for terminal_id FK until PG upsert completes!).
		// Lon and Lat remain nil (unknown location) unless frame genuinely carries GPS!
		t = &TerminalSnapshot{
			ID:              0,
			DeviceAddr:      addr,
			Name:            "自动发现终端-" + addr,
			SiteGroup:       SiteGroupA,
			ProtocolVersion: protoVersion,
			TemplateID:      templateID,
			CoordSystem:     "WGS84",
			LatestMetrics:   make(map[string]any),
		}
		h.terminals[addr] = t
	}

	if t.LastSeenAt == nil || !receivedAt.Before(*t.LastSeenAt) {
		ts := receivedAt
		t.LastSeenAt = &ts
	}
	t.OnlineStatus = "online"
	t.Online = true
	if sessionID != "" {
		t.ActiveSessionID = sessionID
	}
	if protoVersion != "" && t.ProtocolVersion == "" {
		t.ProtocolVersion = protoVersion
	}
	if templateID != "" && t.TemplateID == "" {
		t.TemplateID = templateID
	}
	if transportName != "" {
		t.Transport = transportName
	}
	if seqID > 0 {
		t.LastSeqID = seqID
	}
	if udpStats != nil {
		t.UDPStats = *udpStats
	}
	if t.LatestMetrics == nil {
		t.LatestMetrics = make(map[string]any, len(values))
	}
	for k, v := range values {
		if k == "lon" || k == "lat" {
			continue
		}
		if k == "pump_running" {
			t.LatestMetrics[k] = v >= 0.5
		} else if k == "alarm_code" {
			t.LatestMetrics[k] = int(v)
			t.AlarmCode = int(v)
		} else {
			t.LatestMetrics[k] = v
		}
	}
	if hasGPS && !t.ManualCoordOverride && protocol.IsValidGPS(wgsLon, wgsLat) {
		lonCopy := wgsLon
		latCopy := wgsLat
		t.Lon = &lonCopy
		t.Lat = &latCopy
		t.CoordSystem = "WGS84"
		locTs := receivedAt
		t.LocationUpdatedAt = &locTs
	}
	recomputeDerivedStatus(t)
	return cloneSnapshot(*t)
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

// BuildScopedSnapshot returns the RBAC-filtered terminal list and summary counters for allowedGroup.
func (h *Hub) BuildScopedSnapshot(account string, allowedGroup string) ([]TerminalSnapshot, SummaryMetrics) {
	if allowedGroup == "" {
		allowedGroup = h.AllowedSiteGroup(account)
	}

	h.mu.RLock()
	statusFn := h.statusFn
	list := make([]TerminalSnapshot, 0, len(h.terminals))
	var onlineCnt, offlineCnt, alarmCnt, unknownLocCnt int
	for _, t := range h.terminals {
		if !IsSiteGroupAllowed(allowedGroup, t.SiteGroup) {
			continue
		}
		cp := cloneSnapshot(*t)
		list = append(list, cp)
		if !cp.HasGPS {
			unknownLocCnt++
		}
		if cp.Online {
			onlineCnt++
			if cp.AlarmActive {
				alarmCnt++
			}
		} else {
			offlineCnt++
		}
	}
	h.mu.RUnlock()

	sort.Slice(list, func(i, j int) bool {
		return list[i].DeviceAddr < list[j].DeviceAddr
	})

	dbConn := false
	walBuf := 0
	if statusFn != nil {
		dbConn, walBuf = statusFn()
	}

	summary := SummaryMetrics{
		Total:           len(list),
		Online:          onlineCnt,
		Offline:         offlineCnt,
		Alarm:           alarmCnt,
		UnknownLocation: unknownLocCnt,
		FramesPerSec:    h.lastFPS.Load(),
		WALBuffered:     walBuf,
		DBConnected:     dbConn,
	}
	return list, summary
}

// Subscribe registers an authenticated WebSocket listener scoped strictly to (account, allowedSiteGroup).
func (h *Hub) Subscribe(account string, allowedSiteGroup string) (uint64, <-chan RealtimeEvent, func()) {
	return h.SubscribeWithSession(account, allowedSiteGroup, "", nil)
}

// SubscribeWithSession binds a WebSocket listener to its server sessionToken and close callback
// so logout, user deactivation, or site-group scope changes terminate the socket immediately (<50ms).
func (h *Hub) SubscribeWithSession(account string, allowedSiteGroup string, sessionToken string, closeFn func()) (uint64, <-chan RealtimeEvent, func()) {
	ch := make(chan RealtimeEvent, 32)
	h.subMu.Lock()
	h.nextSubID++
	id := h.nextSubID
	h.subscribers[id] = &subscriber{
		id:               id,
		account:          strings.ToLower(strings.TrimSpace(account)),
		allowedSiteGroup: allowedSiteGroup,
		sessionToken:     strings.TrimSpace(sessionToken),
		closeFn:          closeFn,
		ch:               ch,
	}
	h.subMu.Unlock()

	// Non-blocking immediate initial push (#32)
	terms, sum := h.BuildScopedSnapshot(account, allowedSiteGroup)
	initEvt := RealtimeEvent{
		Type:             "snapshot_tick",
		Event:            "snapshot_tick",
		Timestamp:        time.Now().UTC(),
		Account:          account,
		AllowedSiteGroup: allowedSiteGroup,
		WALPendingCount:  sum.WALBuffered,
		Summary:          &sum,
		Terminals:        terms,
	}
	select {
	case ch <- initEvt:
	default:
	}

	unsub := func() {
		h.subMu.Lock()
		if sub, ok := h.subscribers[id]; ok {
			delete(h.subscribers, id)
			close(sub.ch)
		}
		h.subMu.Unlock()
	}
	return id, ch, unsub
}

// DisconnectBySession immediately terminates all active WebSocket listeners bound to sessionToken.
func (h *Hub) DisconnectBySession(sessionToken string) int {
	tok := strings.TrimSpace(sessionToken)
	if tok == "" {
		return 0
	}
	var toClose []func()
	h.subMu.Lock()
	for id, sub := range h.subscribers {
		if sub.sessionToken == tok {
			delete(h.subscribers, id)
			close(sub.ch)
			if sub.closeFn != nil {
				toClose = append(toClose, sub.closeFn)
			}
		}
	}
	h.subMu.Unlock()
	for _, fn := range toClose {
		fn()
	}
	return len(toClose)
}

// DisconnectByAccount immediately terminates all active WebSocket listeners belonging to account.
func (h *Hub) DisconnectByAccount(account string) int {
	acct := strings.ToLower(strings.TrimSpace(account))
	if acct == "" {
		return 0
	}
	var toClose []func()
	h.subMu.Lock()
	for id, sub := range h.subscribers {
		if sub.account == acct {
			delete(h.subscribers, id)
			close(sub.ch)
			if sub.closeFn != nil {
				toClose = append(toClose, sub.closeFn)
			}
		}
	}
	h.subMu.Unlock()
	for _, fn := range toClose {
		fn()
	}
	return len(toClose)
}

// SubscriberCount returns the number of currently connected WebSocket clients.
func (h *Hub) SubscriberCount() int {
	h.subMu.RLock()
	defer h.subMu.RUnlock()
	return len(h.subscribers)
}

// BroadcastReceipt pushes a command_receipt event immediately ONLY to subscribers authorized for deviceAddr's siteGroup.
func (h *Hub) BroadcastReceipt(deviceAddr string, receiptPayload any) {
	siteGrp := h.terminalSiteGroup(deviceAddr)
	now := time.Now().UTC()

	h.subMu.RLock()
	defer h.subMu.RUnlock()
	for _, sub := range h.subscribers {
		if siteGrp != "" && !IsSiteGroupAllowed(sub.allowedSiteGroup, siteGrp) {
			continue
		}
		evt := RealtimeEvent{
			Type:      "command_receipt",
			Event:     "command_receipt",
			Timestamp: now,
			Account:   sub.account,
			Receipt:   receiptPayload,
			Command:   receiptPayload,
		}
		select {
		case sub.ch <- evt:
		default:
		}
	}
}

// BroadcastAnomaly pushes a frame_anomaly event ONLY to global admin subscribers (or site-scoped if sourceAddr matches a terminal).
func (h *Hub) BroadcastAnomaly(anomalyPayload protocol.FrameAnomalyLog) {
	siteGrp := h.terminalSiteGroup(anomalyPayload.SourceAddr)
	now := time.Now().UTC()

	h.subMu.RLock()
	defer h.subMu.RUnlock()
	for _, sub := range h.subscribers {
		if siteGrp != "" {
			if !IsSiteGroupAllowed(sub.allowedSiteGroup, siteGrp) {
				continue
			}
		} else if !strings.EqualFold(sub.allowedSiteGroup, SiteGroupAll) {
			continue
		}
		evt := RealtimeEvent{
			Type:      "frame_anomaly",
			Event:     "frame_anomaly",
			Timestamp: now,
			Account:   sub.account,
			Anomaly:   anomalyPayload,
		}
		select {
		case sub.ch <- evt:
		default:
		}
	}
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
		if t.Online && (t.LastSeenAt == nil || now.Sub(*t.LastSeenAt) > h.offlineTimeout) {
			// Transition to offline while strictly preserving exact LastSeenAt acquisition timestamp!
			t.Online = false
			t.OnlineStatus = "offline"
			t.ActiveSessionID = ""
			recomputeDerivedStatus(t)
		}
	}
}

func (h *Hub) broadcastSnapshotTick(now time.Time) {
	h.subMu.RLock()
	if len(h.subscribers) == 0 {
		h.subMu.RUnlock()
		return
	}
	groupsNeeded := make(map[string]struct{}, 3)
	for _, sub := range h.subscribers {
		groupsNeeded[sub.allowedSiteGroup] = struct{}{}
	}
	h.subMu.RUnlock()

	type cachedPayload struct {
		terms []TerminalSnapshot
		sum   SummaryMetrics
	}
	cache := make(map[string]cachedPayload, len(groupsNeeded))
	for grp := range groupsNeeded {
		terms, sum := h.BuildScopedSnapshot("", grp)
		cache[grp] = cachedPayload{terms: terms, sum: sum}
	}

	h.subMu.RLock()
	defer h.subMu.RUnlock()
	for _, sub := range h.subscribers {
		cp, ok := cache[sub.allowedSiteGroup]
		if !ok {
			continue
		}
		sumCopy := cp.sum
		evt := RealtimeEvent{
			Type:             "snapshot_tick",
			Event:            "snapshot_tick",
			Timestamp:        now,
			Account:          sub.account,
			AllowedSiteGroup: sub.allowedSiteGroup,
			WALPendingCount:  sumCopy.WALBuffered,
			Summary:          &sumCopy,
			Terminals:        cp.terms,
		}
		select {
		case sub.ch <- evt:
		default:
		}
	}
}

func (h *Hub) terminalSiteGroup(deviceAddr string) string {
	addr := protocol.NormalizeDeviceAddr(deviceAddr)
	h.mu.RLock()
	defer h.mu.RUnlock()
	if t, ok := h.terminals[addr]; ok {
		return t.SiteGroup
	}
	return ""
}

func recomputeDerivedStatus(t *TerminalSnapshot) {
	isOnline := strings.EqualFold(t.OnlineStatus, "online") || strings.EqualFold(t.OnlineStatus, "alarm")
	wasTaggedAlarm := strings.EqualFold(t.OnlineStatus, "alarm")
	t.Online = isOnline
	if ac, ok := t.LatestMetrics["alarm_code"]; ok {
		switch v := ac.(type) {
		case int:
			t.AlarmCode = v
		case float64:
			t.AlarmCode = int(v)
		}
	}
	t.AlarmActive = t.AlarmCode > 0 || (isOnline && wasTaggedAlarm && len(t.LatestMetrics) == 0)
	if !t.Online {
		t.OnlineStatus = "offline"
		t.StatusBadge = "offline"
	} else {
		t.OnlineStatus = "online"
		if t.AlarmActive {
			t.StatusBadge = "alarm"
		} else {
			t.StatusBadge = "online"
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
	if t.LastSeenAt != nil {
		ts := *t.LastSeenAt
		cp.LastSeenAt = &ts
	}
	if t.LocationUpdatedAt != nil {
		ts := *t.LocationUpdatedAt
		cp.LocationUpdatedAt = &ts
	}
	cp.LatestMetrics = cloneMetrics(t.LatestMetrics)
	return cp
}

func cloneFloatPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneMetrics(m map[string]any) map[string]any {
	if m == nil {
		return make(map[string]any)
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
