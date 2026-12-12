package storage

import (
	"encoding/json"
	"errors"
	"iot-gateway/internal/auth"
	"iot-gateway/internal/protocol"
	"iot-gateway/internal/snapshot"
	"strings"
)

func (m *Manager) isAdministrator(account string) bool {
	m.mu.RLock()
	am := m.auth
	m.mu.RUnlock()
	if am == nil {
		return false
	}
	u, ok := am.GetUserWithHash(account)
	return ok && auth.IsAdmin(u)
}

// Check both the source and destination in memory, including standalone mode.
// Database operations additionally enforce their policies within the transaction.
func (m *Manager) mayWriteLedger(account, entity string, id int64, body []byte) bool {
	m.mu.RLock()
	am := m.auth
	m.mu.RUnlock()
	if am == nil {
		return false
	}
	u, ok := am.GetUserWithHash(account)
	if !ok || !u.IsActive {
		return false
	}
	admin := auth.IsAdmin(u)
	manage := func(group string) bool {
		return auth.ValidSiteGroup(group) && group != "ALL" && (admin || u.Grant(group).CanManageAssets)
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	switch entity {
	case "projects":
		return admin
	case "sites":
		site := m.sites[id]
		if id != 0 && !manage(site.SiteGroup) {
			return false
		}
		if body != nil && json.Unmarshal(body, &site) != nil {
			return false
		}
		return manage(strings.ToUpper(strings.TrimSpace(site.SiteGroup)))
	case "terminals":
		t := m.terminals[id]
		if id != 0 && !admin && !manage(m.sites[t.SiteID].SiteGroup) {
			return false
		}
		if body == nil {
			return true
		}
		var target struct {
			SiteID int64 `json:"siteId"`
		}
		target.SiteID = t.SiteID
		return json.Unmarshal(body, &target) == nil && manage(m.sites[target.SiteID].SiteGroup)
	case "maintenance_records":
		r := m.maintenanceRecords[id]
		if id != 0 && !manage(m.sites[r.SiteID].SiteGroup) {
			return false
		}
		if body == nil {
			return true
		}
		if json.Unmarshal(body, &r) != nil {
			return false
		}
		if r.TerminalID == 0 {
			r.TerminalID = m.terminalIDByAddr[protocol.NormalizeDeviceAddr(r.DeviceAddr)]
		}
		t := m.terminals[r.TerminalID]
		return (r.SiteID == 0 || r.SiteID == t.SiteID) && manage(m.sites[t.SiteID].SiteGroup)
	}
	return false
}

func (m *Manager) checkBinding(t *TerminalLedger) error {
	if _, err := protocol.ParseUint16Hex(t.DeviceAddr); err != nil {
		return errors.New("现有协议需要 16 位设备地址")
	}
	tpl, ok := m.registry.GetStrict(t.TemplateID)
	if !ok || !tpl.IsActive || tpl.VersionType != t.ProtocolVersion || !m.TemplatesReady() {
		return ErrTemplateStale
	}
	if t.CommMode == "" {
		t.CommMode = "always_online"
	}
	return snapshot.ValidateSchedule(t.CommMode, t.ReportIntervalSec, t.MaxMissedReports, t.GraceSec)
}
