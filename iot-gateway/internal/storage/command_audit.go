package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"iot-gateway/internal/auth"
	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
	"iot-gateway/internal/snapshot"
)

const commandSelect = `SELECT id, command_uid, device_addr, protocol_version, cmd_hex, seq_id, action_label,
 payload_json, raw_hex, receipt_status, receipt_label, retry_count, issued_by, issued_at,
 confirmed_at, site_id, session_id, state_version, detail, duplicate_receipts
 FROM public.command_logs `

const commandInsert = `INSERT INTO public.command_logs (
 command_uid, device_addr, protocol_version, cmd_hex, seq_id, action_label, payload_json,
 raw_hex, receipt_status, receipt_label, retry_count, issued_by, issued_at, confirmed_at,
 site_id, session_id, state_version, detail, duplicate_receipts
) VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)
 ON CONFLICT (command_uid) `

func commandArgs(c receipt.CommandLog) []any {
	// Metadata belongs to the original request. Never regenerate it from the
	// current template or account when replaying an update from the WAL.
	payload := make(map[string]any, len(c.PayloadJSON)+3)
	for key, val := range c.PayloadJSON {
		payload[key] = val
	}
	if c.RequestFingerprint != "" {
		payload["_requestFingerprint"] = c.RequestFingerprint
	}
	if c.TemplateID != "" {
		payload["_templateId"] = c.TemplateID
	}
	if c.TemplateRevision > 0 {
		payload["_templateRevision"] = c.TemplateRevision
	}
	return []any{c.CommandUID, protocol.NormalizeDeviceAddr(c.DeviceAddr), c.ProtocolVersion, c.CmdHex,
		int(c.SeqID), c.ActionLabel, payload, c.RawHex, c.ReceiptStatus, c.ReceiptLabel, c.RetryCount, c.IssuedBy,
		c.IssuedAt, c.ConfirmedAt, nullZeroID(c.SiteID), c.SessionID, int64(c.StateVersion), c.Detail, c.DuplicateReceipts}
}

// ReserveCommand is the only path that grants permission to send a new UID.
// A failed or ambiguous commit never grants permission. On a conflict, read
// in a separate READ COMMITTED statement so the winning row is visible even
// if the insert had to wait for another process to finish committing.
func (m *Manager) ReserveCommand(c receipt.CommandLog) (*receipt.CommandLog, error) {
	if !m.ingestPG.Enabled() || m.closing.Load() {
		return nil, ErrDatabaseUnavailable
	}
	if c.CommandUID == "" || c.IssuedBy == "" || c.RequestFingerprint == "" || c.IssuedAt.IsZero() ||
		(c.ReceiptStatus != receipt.StatusPending && c.ReceiptStatus != receipt.StatusRejectedOffline) {
		return nil, errors.New("incomplete command reservation")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	p := m.ingestPG
	conn, err := p.acquire(ctx)
	if err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if committed {
			p.release(conn)
		} else {
			p.discard(conn)
		}
	}()
	if _, err = conn.execQuery(ctx, "BEGIN ISOLATION LEVEL READ COMMITTED; SET LOCAL synchronous_commit = on"); err != nil {
		return nil, err
	}
	rows, err := conn.execQuery(ctx, commandInsert+"DO NOTHING RETURNING id", commandArgs(c)...)
	if err != nil {
		return nil, err
	}
	var existing *receipt.CommandLog
	if len(rows.Rows) == 0 {
		existing, err = lookupCommand(ctx, conn, c.CommandUID)
		if err != nil {
			return nil, err
		}
		if existing == nil {
			return nil, ErrDatabaseUnavailable
		}
	} else if c.ReceiptStatus == receipt.StatusPending {
		// A stale gateway cache cannot grant a write to a removed binding,
		// changed revision, unclaimed device or another permission scope.
		allowed, err := conn.execQuery(ctx, `SELECT 1 FROM public.terminals t
      JOIN public.sites s ON s.id=t.site_id JOIN public.protocol_templates p ON p.id=t.template_id
      WHERE t.device_addr=$1 AND t.site_id=$2 AND t.claim_status='claimed'
        AND t.protocol_version=$3 AND p.version_type=t.protocol_version
        AND p.id=$4 AND p.revision=$5 AND p.is_active
        AND public.app_can_control($6,s.site_group)`,
			protocol.NormalizeDeviceAddr(c.DeviceAddr), c.SiteID, c.ProtocolVersion, c.TemplateID, c.TemplateRevision, c.IssuedBy)
		if err != nil {
			return nil, err
		}
		if len(allowed.Rows) != 1 {
			return nil, ErrForbiddenSiteGroup
		}
	}
	result, err := conn.execQuery(ctx, "COMMIT")
	if err != nil {
		return nil, err
	}
	if result.CommandTag != "COMMIT" {
		return nil, ErrDatabaseUnavailable
	}
	committed = true
	return existing, nil
}

// LookupCommand is an internal idempotency lookup, never an HTTP read path.
func (m *Manager) LookupCommand(uid string) (*receipt.CommandLog, error) {
	if !m.ingestPG.Enabled() || m.closing.Load() {
		return nil, ErrDatabaseUnavailable
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	conn, err := m.ingestPG.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer m.ingestPG.release(conn)
	return lookupCommand(ctx, conn, uid)
}

func lookupCommand(ctx context.Context, conn *pgConn, uid string) (*receipt.CommandLog, error) {
	rows, err := conn.execQuery(ctx, commandSelect+"WHERE command_uid=$1", uid)
	if err != nil || len(rows.Rows) == 0 {
		return nil, err
	}
	logs, err := decodeCommandRows(rows)
	if err != nil {
		return nil, err
	}
	return &logs[0], nil
}

// Never apply a delayed notification to another reservation, regress a
// terminal status, or replace the original target, operator or fingerprint.
// Version zero is reserved for WAL records produced by v2.0.1.
func (m *Manager) persistCommand(ctx context.Context, c receipt.CommandLog) error {
	_, err := m.ingestPG.Exec(ctx, commandInsert+`DO UPDATE SET
   receipt_status=excluded.receipt_status, receipt_label=excluded.receipt_label,
   retry_count=GREATEST(command_logs.retry_count,excluded.retry_count),
   confirmed_at=COALESCE(excluded.confirmed_at, command_logs.confirmed_at),
   state_version=excluded.state_version, detail=excluded.detail,
   duplicate_receipts=GREATEST(command_logs.duplicate_receipts,excluded.duplicate_receipts)
 WHERE command_logs.device_addr=excluded.device_addr AND command_logs.issued_by=excluded.issued_by
   AND command_logs.session_id=excluded.session_id AND command_logs.issued_at=excluded.issued_at
   AND command_logs.payload_json->>'_requestFingerprint' IS NOT DISTINCT FROM excluded.payload_json->>'_requestFingerprint'
   AND (command_logs.receipt_status='pending' OR command_logs.receipt_status=excluded.receipt_status)
   AND (excluded.state_version>command_logs.state_version OR
        (command_logs.state_version=0 AND excluded.state_version=0 AND
         (excluded.receipt_status<>'pending' OR excluded.retry_count>command_logs.retry_count)))`, commandArgs(c)...)
	return err
}

func decodeCommandRows(rows PGRows) ([]receipt.CommandLog, error) {
	out := make([]receipt.CommandLog, 0, len(rows.Rows))
	for _, r := range rows.MapRows() {
		issued, err := parseFlexibleTime(derefStr(r["issued_at"]))
		if err != nil {
			return nil, err
		}
		var confirmed *time.Time
		if r["confirmed_at"] != nil {
			t, err := parseFlexibleTime(*r["confirmed_at"])
			if err != nil {
				return nil, err
			}
			confirmed = &t
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(derefStr(r["payload_json"])), &payload); err != nil {
			return nil, err
		}
		fp, _ := payload["_requestFingerprint"].(string)
		tpl, _ := payload["_templateId"].(string)
		rev, _ := payload["_templateRevision"].(float64)
		out = append(out, receipt.CommandLog{
			ID: derefInt64(r["id"]), CommandUID: derefStr(r["command_uid"]), DeviceAddr: protocol.NormalizeDeviceAddr(derefStr(r["device_addr"])),
			SiteID: derefInt64(r["site_id"]), SessionID: derefStr(r["session_id"]), ProtocolVersion: derefStr(r["protocol_version"]),
			CmdHex: derefStr(r["cmd_hex"]), SeqID: uint16(derefInt64(r["seq_id"])), ActionLabel: derefStr(r["action_label"]),
			PayloadJSON: payload, RawHex: derefStr(r["raw_hex"]), ReceiptStatus: derefStr(r["receipt_status"]), ReceiptLabel: derefStr(r["receipt_label"]),
			RetryCount: int(derefInt64(r["retry_count"])), IssuedBy: derefStr(r["issued_by"]), IssuedAt: issued, ConfirmedAt: confirmed,
			StateVersion: uint64(derefInt64(r["state_version"])), Detail: derefStr(r["detail"]), DuplicateReceipts: int(derefInt64(r["duplicate_receipts"])),
			RequestFingerprint: fp, TemplateID: tpl, TemplateRevision: int(rev),
		})
	}
	return out, nil
}

// A recovered WAL acknowledgement must be applied before SeedLogs marks any
// remaining orphaned reservations as unknown in the new receipt engine.
func (m *Manager) replayAndRestoreCommands(ctx context.Context) {
	m.replayWAL(ctx)
	m.mu.RLock()
	eng := m.receipts
	m.mu.RUnlock()
	if eng == nil || !m.IsDBConnected() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// This cache only initializes recent history and sequence counters.
	// The durable UID lookup is independent of the cache size.
	rows, err := m.ingestPG.Query(ctx, commandSelect+"ORDER BY id DESC LIMIT 500")
	if err == nil {
		var logs []receipt.CommandLog
		logs, err = decodeCommandRows(rows)
		if err == nil {
			eng.SeedLogs(logs)
			return
		}
	}
	log.Printf("[iot-gateway] cannot restore recent command logs: %v", err)
}

func auditPage(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = 100
	}
	return min(limit, 1000), max(offset, 0)
}

// ListCommandLogsFor applies database RLS and the optional device filter
// before pagination. A failed database read never falls back to the service cache.
func (m *Manager) ListCommandLogsFor(ctx context.Context, account string, limit, offset int, deviceAddr ...string) ([]receipt.CommandLog, error) {
	limit, offset = auditPage(limit, offset)
	dev := ""
	if len(deviceAddr) > 0 {
		dev = protocol.NormalizeDeviceAddr(deviceAddr[0])
	}
	m.mu.RLock()
	eng := m.receipts
	m.mu.RUnlock()
	if !m.PGEnabled() {
		u, err := m.auditUser(account)
		if err != nil {
			return nil, err
		}
		logs := make([]receipt.CommandLog, 0, limit)
		if eng == nil {
			return logs, nil
		}
		for _, l := range eng.ListLogs(dev, 1000) {
			if !m.canReadAudit(u, l.SiteID) {
				continue
			}
			if offset > 0 {
				offset--
				continue
			}
			logs = append(logs, l)
			if len(logs) >= limit {
				break
			}
		}
		return logs, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := m.appPG.QueryAsAccount(ctx, account, commandSelect+`WHERE ($1::text='' OR device_addr=$1)
   ORDER BY issued_at DESC,id DESC LIMIT $2 OFFSET $3`, dev, limit, offset)
	if err != nil {
		return nil, err
	}
	logs, err := decodeCommandRows(rows)
	if err != nil {
		return nil, err
	}
	for i, l := range logs {
		if l.ReceiptStatus != receipt.StatusPending {
			continue
		}
		// A persisted reservation can outlive its process. Never show it as
		// retryable unless the engine still knows the original session.
		if eng != nil {
			cur := eng.GetCommand(l.CommandUID)
			if cur.CommandUID == l.CommandUID && cur.SessionID == l.SessionID && cur.SiteID == l.SiteID && cur.RequestFingerprint == l.RequestFingerprint {
				cur.ID = l.ID
				logs[i] = cur
				continue
			}
		}
		logs[i].ReceiptStatus = receipt.StatusSessionDisconnected
		logs[i].ReceiptLabel = receipt.LabelSessionDisconnected
		logs[i].Detail = "原会话已失效，本次执行结果未知，禁止重发"
	}
	return logs, nil
}

func (m *Manager) auditUser(account string) (auth.User, error) {
	m.mu.RLock()
	am := m.auth
	m.mu.RUnlock()
	if am != nil {
		if u, ok := am.GetUserWithHash(account); ok && u.IsActive {
			return u, nil
		}
	}
	return auth.User{}, ErrForbiddenSiteGroup
}

func (m *Manager) canReadAudit(u auth.User, siteID int64) bool {
	m.mu.RLock()
	site, ok := m.sites[siteID]
	m.mu.RUnlock()
	if !ok || siteID <= 0 || strings.TrimSpace(site.SiteGroup) == "" {
		return auth.IsAdmin(u)
	}
	return snapshot.IsSiteGroupAllowed(u.AllowedSiteGroup, site.SiteGroup)
}

// ListAnomaliesFor returns unassigned anomalies only to global administrators.
func (m *Manager) ListAnomaliesFor(ctx context.Context, account string, limit, offset int) ([]protocol.FrameAnomalyLog, error) {
	limit, offset = auditPage(limit, offset)
	out := make([]protocol.FrameAnomalyLog, 0, limit)
	if !m.PGEnabled() {
		u, err := m.auditUser(account)
		if err != nil {
			return nil, err
		}
		m.mu.RLock()
		entries := append([]protocol.FrameAnomalyLog(nil), m.anomalies...)
		m.mu.RUnlock()
		for i := len(entries) - 1; i >= 0; i-- {
			a := entries[i]
			if !m.canReadAudit(u, a.SiteID) {
				continue
			}
			if offset > 0 {
				offset--
				continue
			}
			out = append(out, a)
			if len(out) >= limit {
				break
			}
		}
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := m.appPG.QueryAsAccount(ctx, account, `SELECT id,record_uid,occurred_at,source_addr,transport,reason,raw_hex,device_addr,site_id,detail
 FROM public.frame_anomaly_logs ORDER BY occurred_at DESC,id DESC LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, err
	}
	for _, r := range rows.MapRows() {
		ts, err := parseFlexibleTime(derefStr(r["occurred_at"]))
		if err != nil {
			return nil, fmt.Errorf("read anomaly timestamp: %w", err)
		}
		out = append(out, protocol.FrameAnomalyLog{
			ID: derefInt64(r["id"]), RecordUID: derefStr(r["record_uid"]), OccurredAt: ts, SourceAddr: derefStr(r["source_addr"]),
			Transport: derefStr(r["transport"]), Reason: derefStr(r["reason"]), RawHex: derefStr(r["raw_hex"]),
			DeviceAddr: derefStr(r["device_addr"]), SiteID: derefInt64(r["site_id"]), Detail: derefStr(r["detail"]),
		})
	}
	return out, nil
}
