package snapshot

import (
	"sort"
	"strings"
	"time"

	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
)

func accountKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }
func groupKey(groups string) string { return strings.ToUpper(strings.TrimSpace(groups)) }

// SetAccountPermissions applies a partial update. An empty scope revokes access.
func (h *Hub) SetAccountPermissions(perms map[string]string) {
	h.changePermissions(perms, false)
}

// ReplaceAccountPermissions replaces the whole directory, including when it is empty.
func (h *Hub) ReplaceAccountPermissions(perms map[string]string) {
	h.changePermissions(perms, true)
}

func (h *Hub) changePermissions(perms map[string]string, replace bool) {
	h.mu.Lock()
	if replace {
		h.accountGroups = make(map[string]string, len(perms))
		h.directoryLoaded = true
	}
	for account, groups := range perms {
		if key := accountKey(account); key != "" {
			h.accountGroups[key] = groupKey(groups)
		}
	}
	h.subMu.Lock()
	var callbacks []func()
	for id, sub := range h.subscribers {
		if !h.scopeCurrent(sub.account, sub.allowedSiteGroup) {
			h.removeSubscriber(id)
			if sub.closeFn != nil {
				callbacks = append(callbacks, sub.closeFn)
			}
		}
	}
	h.subMu.Unlock()
	h.mu.Unlock()
	for _, fn := range callbacks {
		fn()
	}
}

func (h *Hub) AllowedSiteGroup(account string) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.accountGroups[accountKey(account)]
}

// scopeCurrent is called with h.mu held. An authenticated view may request
// a subset of the directory grants, never a wider view. An empty account
// is reserved for server-internal per-scope tick generation.
func (h *Hub) scopeCurrent(account, groups string) bool {
	if groups == "" {
		return false
	}
	if account == "" {
		return true
	}
	allowed, ok := h.accountGroups[account]
	if !ok {
		return !h.directoryLoaded
	}
	for _, group := range strings.Split(groups, ",") {
		if !IsSiteGroupAllowed(allowed, group) {
			return false
		}
	}
	return true
}

// IsSiteGroupAllowed matches complete site group names, including multi-group grants.
// Ungrouped devices and pending claims always need separate admin authorization.
func IsSiteGroupAllowed(groups, target string) bool {
	groups = groupKey(groups)
	target = groupKey(target)
	if groups == "" || target == "" || target == "*" || strings.Contains(target, ",") {
		return false
	}
	if groups == SiteGroupAll {
		return true
	}
	if target == SiteGroupAll {
		return false
	}
	for _, group := range strings.Split(groups, ",") {
		if strings.TrimSpace(group) == target {
			return true
		}
	}
	return false
}

// BuildScopedSnapshot returns the RBAC-filtered terminal list and summary counters for allowedGroup.
func (h *Hub) BuildScopedSnapshot(account string, allowedGroup string) ([]TerminalSnapshot, SummaryMetrics) {
	return h.BuildSnapshotFor(account, allowedGroup, false)
}

// BuildSnapshotFor keeps the pending claim pool separate from ALL read access.
func (h *Hub) BuildSnapshotFor(account, allowedGroup string, globalAdmin bool) ([]TerminalSnapshot, SummaryMetrics) {
	h.mu.RLock()
	account = accountKey(account)
	allowedGroup = groupKey(allowedGroup)
	if allowedGroup == "" {
		allowedGroup = h.accountGroups[account]
	}
	if !h.scopeCurrent(account, allowedGroup) {
		allowedGroup = ""
	}
	globalAdmin = globalAdmin && allowedGroup == SiteGroupAll
	statusFn := h.statusFn
	list := make([]TerminalSnapshot, 0, len(h.terminals))
	var onlineCnt, offlineCnt, alarmCnt, unknownLocCnt int
	for _, t := range h.terminals {
		if t.ClaimStatus == ClaimPending {
			if globalAdmin {
				list = append(list, cloneSnapshot(*t))
			}
			continue
		}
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
		Total:           onlineCnt + offlineCnt,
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

func (h *Hub) Subscribe(account, allowedSiteGroup string) (uint64, <-chan RealtimeEvent, func()) {
	return h.SubscribeWithSession(account, allowedSiteGroup, "", nil)
}

func (h *Hub) SubscribeWithSession(account, allowedSiteGroup, sessionToken string, closeFn func()) (uint64, <-chan RealtimeEvent, func()) {
	return h.SubscribeFor(account, allowedSiteGroup, sessionToken, false, closeFn)
}

// SubscribeFor registers a WebSocket and queues the first full snapshot.
// Registration and permission refresh acquire the locks in the same order.
func (h *Hub) SubscribeFor(account, allowedSiteGroup, sessionToken string, globalAdmin bool, closeFn func()) (uint64, <-chan RealtimeEvent, func()) {
	account = accountKey(account)
	allowedSiteGroup = groupKey(allowedSiteGroup)
	ch := make(chan RealtimeEvent, 32)
	h.mu.RLock()
	if allowedSiteGroup == "" {
		allowedSiteGroup = h.accountGroups[account]
	}
	if account == "" || !h.scopeCurrent(account, allowedSiteGroup) {
		h.mu.RUnlock()
		close(ch)
		if closeFn != nil {
			closeFn()
		}
		return 0, ch, func() {}
	}
	globalAdmin = globalAdmin && allowedSiteGroup == SiteGroupAll
	h.subMu.Lock()
	h.nextSubID++
	id := h.nextSubID
	h.subscribers[id] = &subscriber{account: account, allowedSiteGroup: allowedSiteGroup, globalAdmin: globalAdmin, sessionToken: strings.TrimSpace(sessionToken), closeFn: closeFn, ch: ch}
	h.subMu.Unlock()
	h.mu.RUnlock()
	terms, sum := h.BuildSnapshotFor(account, allowedSiteGroup, globalAdmin)
	h.subMu.RLock()
	if _, ok := h.subscribers[id]; ok {
		select {
		case ch <- RealtimeEvent{Type: "snapshot_tick", Event: "snapshot_tick", Timestamp: time.Now().UTC(), Account: account, AllowedSiteGroup: allowedSiteGroup, WALPendingCount: sum.WALBuffered, Summary: &sum, Terminals: terms}:
		default:
		}
	}
	h.subMu.RUnlock()
	return id, ch, func() {
		h.subMu.Lock()
		h.removeSubscriber(id)
		h.subMu.Unlock()
	}
}

// removeSubscriber requires the exclusive subscription lock. Purge queued
// items so an old scope cannot be read from the closed channel.
func (h *Hub) removeSubscriber(id uint64) {
	if sub, ok := h.subscribers[id]; ok {
		delete(h.subscribers, id)
		close(sub.ch)
		for range sub.ch {
		}
	}
}

func (h *Hub) disconnect(matches func(*subscriber) bool) int {
	var callbacks []func()
	count := 0
	h.subMu.Lock()
	for id, sub := range h.subscribers {
		if matches(sub) {
			count++
			h.removeSubscriber(id)
			if sub.closeFn != nil {
				callbacks = append(callbacks, sub.closeFn)
			}
		}
	}
	h.subMu.Unlock()
	for _, fn := range callbacks {
		fn()
	}
	return count
}

func (h *Hub) DisconnectBySession(sessionToken string) int {
	tok := strings.TrimSpace(sessionToken)
	return h.disconnect(func(sub *subscriber) bool { return tok != "" && sub.sessionToken == tok })
}

func (h *Hub) DisconnectByAccount(account string) int {
	acct := accountKey(account)
	return h.disconnect(func(sub *subscriber) bool { return acct != "" && sub.account == acct })
}

func (h *Hub) SubscriberCount() int {
	h.subMu.RLock()
	defer h.subMu.RUnlock()
	return len(h.subscribers)
}

func (h *Hub) BroadcastReceipt(deviceAddr string, payload any) {
	var siteID int64
	switch log := payload.(type) {
	case receipt.CommandLog:
		siteID = log.SiteID
	case *receipt.CommandLog:
		if log != nil {
			siteID = log.SiteID
		}
	}
	h.publish(deviceAddr, siteID, RealtimeEvent{Type: "command_receipt", Receipt: payload, Command: payload})
}

func (h *Hub) BroadcastAnomaly(payload protocol.FrameAnomalyLog) {
	h.publish(payload.DeviceAddr, payload.SiteID, RealtimeEvent{Type: "frame_anomaly", Anomaly: payload})
}

// Unassigned addresses and events for a previous site are admin-only.
// SourceAddr is a transport endpoint, not a reliable device identifier.
func (h *Hub) publish(deviceAddr string, siteID int64, evt RealtimeEvent) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	terminal := h.terminals[protocol.NormalizeDeviceAddr(deviceAddr)]
	var group string
	if terminal != nil && terminal.ClaimStatus == ClaimClaimed && (siteID == 0 || siteID == terminal.SiteID) {
		group = terminal.SiteGroup
	}
	evt.Event = evt.Type
	evt.Timestamp = time.Now().UTC()
	h.subMu.RLock()
	defer h.subMu.RUnlock()
	for _, sub := range h.subscribers {
		if !sub.globalAdmin && !IsSiteGroupAllowed(sub.allowedSiteGroup, group) {
			continue
		}
		evt.Account = sub.account
		select {
		case sub.ch <- evt:
		default:
		}
	}
}

func (h *Hub) broadcastSnapshotTick(now time.Time) {
	h.subMu.RLock()
	if len(h.subscribers) == 0 {
		h.subMu.RUnlock()
		return
	}
	type audience struct {
		groups string
		admin  bool
	}
	groupsNeeded := make(map[audience]struct{}, 3)
	for _, sub := range h.subscribers {
		groupsNeeded[audience{sub.allowedSiteGroup, sub.globalAdmin}] = struct{}{}
	}
	h.subMu.RUnlock()

	type cachedPayload struct {
		terms []TerminalSnapshot
		sum   SummaryMetrics
	}
	cache := make(map[audience]cachedPayload, len(groupsNeeded))
	for grp := range groupsNeeded {
		terms, sum := h.BuildSnapshotFor("", grp.groups, grp.admin)
		cache[grp] = cachedPayload{terms: terms, sum: sum}
	}

	h.subMu.RLock()
	defer h.subMu.RUnlock()
	for _, sub := range h.subscribers {
		cp, ok := cache[audience{sub.allowedSiteGroup, sub.globalAdmin}]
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
