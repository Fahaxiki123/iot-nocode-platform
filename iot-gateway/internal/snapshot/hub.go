package snapshot

import (
	"context"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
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

// TerminalSnapshot holds the live in-memory telemetry, GPS, and online state of one terminal.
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
	Lon                 float64        `json:"lon"`
	Lat                 float64        `json:"lat"`
	CoordSystem         string         `json:"coordSystem"`
	ManualCoordOverride bool           `json:"manualCoordOverride"`
	LocationUpdatedAt   *time.Time     `json:"locationUpdatedAt,omitempty"`
	OnlineStatus        string         `json:"onlineStatus"` // "online" | "offline"
	Online              bool           `json:"online"`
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

// SummaryMetrics provides global HUD counters for the Web Portal & Offline GIS Big Screen.
type SummaryMetrics struct {
	Total        int   `json:"total"`
	Online       int   `json:"online"`
	Offline      int   `json:"offline"`
	Alarm        int   `json:"alarm"`
	FramesPerSec int64 `json:"framesPerSec"`
	WALBuffered  int   `json:"walBuffered"`
	DBConnected  bool  `json:"dbConnected"`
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
	id      uint64
	account string
	ch      chan RealtimeEvent
}

// Hub maintains live states for 200+ terminals and drives the 1-second WebSocket snapshot broadcaster.
type Hub struct {
	mu             sync.RWMutex
	terminals      map[string]*TerminalSnapshot // key: normalized DeviceAddr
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

// SetAccountPermissions merges custom account -> allowed_site_group bindings from PostgreSQL.
func (h *Hub) SetAccountPermissions(perms map[string]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for acct, grp := range perms {
		if acct != "" && grp != "" {
			h.accountGroups[strings.ToLower(strings.TrimSpace(acct))] = strings.ToUpper(strings.TrimSpace(grp))
		}
	}
}

// AllowedSiteGroup resolves the RBAC site-group boundary for an X-User-Account / ?account= identifier.
func (h *Hub) AllowedSiteGroup(account string) string {
	norm := strings.ToLower(strings.TrimSpace(account))
	if norm == "" || norm == "admin" {
		return SiteGroupAll
	}
	h.mu.RLock()
	grp, ok := h.accountGroups[norm]
	h.mu.RUnlock()
	if ok {
		return grp
	}
	if strings.Contains(norm, "site_a") {
		return SiteGroupA
	}
	if strings.Contains(norm, "site_b") {
		return SiteGroupB
	}
	return SiteGroupAll
}

// IsSiteGroupAllowed checks if targetSiteGroup is visible/editable under account.
func (h *Hub) IsSiteGroupAllowed(account string, targetSiteGroup string) bool {
	allowed := h.AllowedSiteGroup(account)
	if allowed == SiteGroupAll {
		return true
	}
	return strings.EqualFold(allowed, strings.TrimSpace(targetSiteGroup))
}

// UpsertTerminal seeds or updates terminal ledger metadata in the live snapshot hub.
func (h *Hub) UpsertTerminal(t TerminalSnapshot) {
	addr := strings.ToUpper(strings.TrimSpace(t.DeviceAddr))
	if addr == "" {
		return
	}
	t.DeviceAddr = addr
	if t.CoordSystem == "" {
		t.CoordSystem = "WGS84"
	}
	if t.ProtocolVersion == "" {
		t.ProtocolVersion = "14+4N"
	}
	if t.LatestMetrics == nil {
		t.LatestMetrics = make(map[string]any)
	}
	recomputeDerivedStatus(&t)

	h.mu.Lock()
	if existing, ok := h.terminals[addr]; ok {
		// Preserve live runtime telemetry/timestamps when ledger metadata is edited unless explicitly provided.
		if t.LastSeenAt == nil && existing.LastSeenAt != nil {
			t.LastSeenAt = existing.LastSeenAt
			t.OnlineStatus = existing.OnlineStatus
		}
		if len(t.LatestMetrics) == 0 && len(existing.LatestMetrics) > 0 {
			t.LatestMetrics = cloneMetrics(existing.LatestMetrics)
		}
		if !t.ManualCoordOverride && t.Lon == 0 && t.Lat == 0 {
			t.Lon = existing.Lon
			t.Lat = existing.Lat
			t.LocationUpdatedAt = existing.LocationUpdatedAt
		}
		t.Transport = existing.Transport
		t.LastSeqID = existing.LastSeqID
		t.UDPStats = existing.UDPStats
		recomputeDerivedStatus(&t)
	}
	cp := cloneSnapshot(t)
	h.terminals[addr] = &cp
	h.mu.Unlock()
}

// RemoveTerminal deletes a terminal from the live snapshot map when removed from ledger.
func (h *Hub) RemoveTerminal(deviceAddr string) {
	addr := strings.ToUpper(strings.TrimSpace(deviceAddr))
	h.mu.Lock()
	delete(h.terminals, addr)
	h.mu.Unlock()
}

// ApplyTelemetryIngest updates a terminal's live snapshot upon receiving a valid uplink frame.
// Auto-registers unknown terminals into SITE_GROUP_A default discovery pool so live bench/sim nodes appear immediately.
func (h *Hub) ApplyTelemetryIngest(
	deviceAddr string,
	protoVersion string,
	templateID string,
	seqID uint16,
	transportName string,
	values map[string]float64,
	hasGPS bool,
	wgsLon float64,
	wgsLat float64,
	udpStats *UDPStats,
	receivedAt time.Time,
) TerminalSnapshot {
	h.framesInWindow.Add(1)
	addr := strings.ToUpper(strings.TrimSpace(deviceAddr))
	if receivedAt.IsZero() {
		receivedAt = time.Now().UTC()
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	t, exists := h.terminals[addr]
	if !exists {
		t = &TerminalSnapshot{
			ID:              int64(len(h.terminals) + 1000),
			DeviceAddr:      addr,
			Name:            "自动发现终端-" + addr,
			ProjectID:       1,
			ProjectName:     "浙北智慧水务一期",
			SiteID:          1,
			SiteCode:        "SITE-A01",
			SiteName:        "太湖南岸1号加压泵站",
			SiteGroup:       SiteGroupA,
			ProtocolVersion: protoVersion,
			TemplateID:      templateID,
			CoordSystem:     "WGS84",
			LatestMetrics:   make(map[string]any),
		}
		h.terminals[addr] = t
	}

	// Do not overwrite newer telemetry with out-of-order older packet timestamp
	if t.LastSeenAt == nil || !receivedAt.Before(*t.LastSeenAt) {
		ts := receivedAt
		t.LastSeenAt = &ts
	}
	t.OnlineStatus = "online"
	t.Online = true
	if protoVersion != "" {
		t.ProtocolVersion = protoVersion
	}
	if templateID != "" {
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
		if k == "pump_running" {
			t.LatestMetrics[k] = v >= 0.5
		} else if k == "alarm_code" {
			t.LatestMetrics[k] = int(v)
			t.AlarmCode = int(v)
		} else {
			t.LatestMetrics[k] = v
		}
	}
	if hasGPS && !t.ManualCoordOverride {
		t.Lon = wgsLon
		t.Lat = wgsLat
		t.CoordSystem = "WGS84"
		locTs := receivedAt
		t.LocationUpdatedAt = &locTs
	}
	recomputeDerivedStatus(t)
	return cloneSnapshot(*t)
}

// GetTerminal fetches a single terminal snapshot by deviceAddr.
func (h *Hub) GetTerminal(deviceAddr string) (TerminalSnapshot, bool) {
	addr := strings.ToUpper(strings.TrimSpace(deviceAddr))
	h.mu.RLock()
	defer h.mu.RUnlock()
	if t, ok := h.terminals[addr]; ok {
		return cloneSnapshot(*t), true
	}
	return TerminalSnapshot{}, false
}

// IsKnown10NTerminal checks whether deviceAddr is configured specifically for legacy 10+4N framing.
func (h *Hub) IsKnown10NTerminal(deviceAddr string) bool {
	addr := strings.ToUpper(strings.TrimSpace(deviceAddr))
	h.mu.RLock()
	defer h.mu.RUnlock()
	if t, ok := h.terminals[addr]; ok {
		return t.ProtocolVersion == "10+4N"
	}
	return false
}

// BuildAccountSnapshot returns the RBAC-filtered terminal list and summary counters for an account.
func (h *Hub) BuildAccountSnapshot(account string) ([]TerminalSnapshot, SummaryMetrics, string) {
	allowedGroup := h.AllowedSiteGroup(account)

	h.mu.RLock()
	statusFn := h.statusFn
	list := make([]TerminalSnapshot, 0, len(h.terminals))
	var onlineCnt, offlineCnt, alarmCnt int
	for _, t := range h.terminals {
		if allowedGroup != SiteGroupAll && !strings.EqualFold(t.SiteGroup, allowedGroup) {
			continue
		}
		cp := cloneSnapshot(*t)
		list = append(list, cp)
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
		Total:        len(list),
		Online:       onlineCnt,
		Offline:      offlineCnt,
		Alarm:        alarmCnt,
		FramesPerSec: h.lastFPS.Load(),
		WALBuffered:  walBuf,
		DBConnected:  dbConn,
	}
	return list, summary, allowedGroup
}

// Subscribe registers a WebSocket listener scoped to account.
func (h *Hub) Subscribe(account string) (uint64, <-chan RealtimeEvent, func()) {
	if strings.TrimSpace(account) == "" {
		account = "admin"
	}
	ch := make(chan RealtimeEvent, 32)
	h.subMu.Lock()
	h.nextSubID++
	id := h.nextSubID
	h.subscribers[id] = &subscriber{
		id:      id,
		account: strings.ToLower(strings.TrimSpace(account)),
		ch:      ch,
	}
	h.subMu.Unlock()

	// Push immediate initial snapshot so UI paints in 0ms without waiting for next 1s tick
	terms, sum, grp := h.BuildAccountSnapshot(account)
	ch <- RealtimeEvent{
		Type:             "snapshot_tick",
		Event:            "snapshot_tick",
		Timestamp:        time.Now().UTC(),
		Account:          account,
		AllowedSiteGroup: grp,
		WALPendingCount:  sum.WALBuffered,
		Summary:          &sum,
		Terminals:        terms,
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

// UpdateSubscriberAccount dynamically changes the account filter for an open WebSocket subscriber.
func (h *Hub) UpdateSubscriberAccount(subID uint64, newAccount string) {
	if strings.TrimSpace(newAccount) == "" {
		return
	}
	h.subMu.Lock()
	sub, ok := h.subscribers[subID]
	if ok {
		sub.account = strings.ToLower(strings.TrimSpace(newAccount))
	}
	h.subMu.Unlock()
}

// SubscriberCount returns the number of currently connected WebSocket clients.
func (h *Hub) SubscriberCount() int {
	h.subMu.RLock()
	defer h.subMu.RUnlock()
	return len(h.subscribers)
}

// BroadcastReceipt pushes a command_receipt event immediately to subscribers permitted to view deviceAddr.
func (h *Hub) BroadcastReceipt(deviceAddr string, receiptPayload any) {
	siteGrp := h.terminalSiteGroup(deviceAddr)
	now := time.Now().UTC()

	h.subMu.RLock()
	defer h.subMu.RUnlock()
	for _, sub := range h.subscribers {
		if siteGrp != "" && !h.IsSiteGroupAllowed(sub.account, siteGrp) {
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

// BroadcastAnomaly pushes a frame_anomaly event immediately to connected WebSocket clients.
func (h *Hub) BroadcastAnomaly(anomalyPayload any) {
	now := time.Now().UTC()
	h.subMu.RLock()
	defer h.subMu.RUnlock()
	for _, sub := range h.subscribers {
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
		if t.Online && t.LastSeenAt != nil && now.Sub(*t.LastSeenAt) > h.offlineTimeout {
			// Transition to offline while preserving exact LastSeenAt acquisition timestamp!
			t.Online = false
			t.OnlineStatus = "offline"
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
	accountsNeeded := make(map[string]struct{}, 3)
	for _, sub := range h.subscribers {
		accountsNeeded[sub.account] = struct{}{}
	}
	h.subMu.RUnlock()

	type cachedPayload struct {
		terms []TerminalSnapshot
		sum   SummaryMetrics
		grp   string
	}
	cache := make(map[string]cachedPayload, len(accountsNeeded))
	for acct := range accountsNeeded {
		terms, sum, grp := h.BuildAccountSnapshot(acct)
		cache[acct] = cachedPayload{terms: terms, sum: sum, grp: grp}
	}

	h.subMu.RLock()
	defer h.subMu.RUnlock()
	for _, sub := range h.subscribers {
		cp, ok := cache[sub.account]
		if !ok {
			continue
		}
		sumCopy := cp.sum
		evt := RealtimeEvent{
			Type:             "snapshot_tick",
			Event:            "snapshot_tick",
			Timestamp:        now,
			Account:          sub.account,
			AllowedSiteGroup: cp.grp,
			WALPendingCount:  sumCopy.WALBuffered,
			Summary:          &sumCopy,
			Terminals:        cp.terms,
		}
		select {
		case sub.ch <- evt:
		default:
			// Drop slow client tick rather than blocking real-time 1s broadcast loop
		}
	}
}

func (h *Hub) terminalSiteGroup(deviceAddr string) string {
	addr := strings.ToUpper(strings.TrimSpace(deviceAddr))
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
}

func cloneSnapshot(t TerminalSnapshot) TerminalSnapshot {
	cp := t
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
