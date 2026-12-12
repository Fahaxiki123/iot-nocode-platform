package storage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"iot-gateway/internal/snapshot"
)

// Only primary telemetry WAL entries carry a latest-value checkpoint.
// Do not persist a live route, authority, command state or online status.
// Old WAL entries without this field continue to restore history only.
type walRuntime struct {
	TemplateID      string          `json:"templateId"`
	Revision        int             `json:"revision"`
	LastRegularAt   *time.Time      `json:"lastRegularAt,omitempty"`
	LastCollectedAt *time.Time      `json:"lastCollectedAt,omitempty"`
	Metrics         json.RawMessage `json:"metrics"`
	Times           json.RawMessage `json:"times"`
	Commands        json.RawMessage `json:"commands"`
	Lon             *float64        `json:"lon,omitempty"`
	Lat             *float64        `json:"lat,omitempty"`
	GPSAt           *time.Time      `json:"gpsAt,omitempty"`
}

func captureWALRuntime(s snapshot.TerminalSnapshot, u terminalRuntimeUpdate) *walRuntime {
	if s.ClaimStatus != snapshot.ClaimClaimed || s.SiteID <= 0 || s.ID <= 0 || s.TemplateID == "" || s.TemplateRevision <= 0 || s.LastCommAt == nil || !s.LastCommAt.Equal(u.seenAt) {
		return nil
	}
	r := &walRuntime{
		TemplateID: s.TemplateID, Revision: s.TemplateRevision, LastRegularAt: u.regularAt, LastCollectedAt: u.collectedAt,
		Metrics: u.latestMetricsJSON, Times: u.metricTimes, Commands: u.metricCommands,
	}
	if s.HasGPS && !s.ManualCoordOverride && s.LocationUpdatedAt != nil {
		r.Lon, r.Lat, r.GPSAt = s.Lon, s.Lat, s.LocationUpdatedAt
	}
	return r
}

// A replay may be much older than the current row, or the physical address
// may now belong to a different installation. Never overwrite a newer
// observation, a manual position, a new owner or a changed protocol.
func (m *Manager) restoreWALRuntime(ctx context.Context, row *TelemetryRow, r *walRuntime) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	result, err := m.ingestPG.Query(ctx, `
 UPDATE public.terminals AS t SET
    last_seen_at=$1,last_regular_at=$2,last_collected_at=$3,
    latest_metrics=$4::jsonb,metric_collected_at=$5::jsonb,metric_commands=$6::jsonb,
    lon=CASE WHEN manual_coord_override OR $7::timestamptz IS NULL OR location_updated_at >= $7 THEN lon ELSE $8 END,
    lat=CASE WHEN manual_coord_override OR $7 IS NULL OR location_updated_at >= $7 THEN lat ELSE $9 END,
    location_updated_at=CASE WHEN manual_coord_override THEN location_updated_at ELSE GREATEST(location_updated_at,$7) END,
    online_status='offline'
 WHERE t.id=$10 AND t.device_addr=$11 AND t.site_id=$12 AND t.claim_status='claimed'
    AND t.template_id=$13 AND (t.last_seen_at IS NULL OR t.last_seen_at < $1)
    AND EXISTS (SELECT 1 FROM public.protocol_templates p WHERE p.id=t.template_id
          AND p.revision=$14 AND p.is_active AND p.version_type=t.protocol_version)
 RETURNING t.*`, row.RecordedAt, r.LastRegularAt, r.LastCollectedAt, string(r.Metrics), string(r.Times), string(r.Commands),
		r.GPSAt, r.Lon, r.Lat, row.TerminalID, row.DeviceAddr, row.SiteID, r.TemplateID, r.Revision)
	if err != nil || len(result.Rows) == 0 {
		return err
	}
	// Also restore the in-memory view on cold start, before the first new
	// uplink. While the process is still live, newer observations win.
	saved := parseTerminalLedgerMapRow(result.MapRows()[0])
	if saved.LastSeenAt == nil {
		return errors.New("missing timestamp in restored terminal row")
	}
	m.mu.Lock()
	current, ok := m.terminals[saved.ID]
	if !ok || current.ClaimStatus != snapshot.ClaimClaimed || current.SiteID != saved.SiteID || current.DeviceAddr != saved.DeviceAddr || current.TemplateID != saved.TemplateID ||
		current.LastSeenAt != nil && !current.LastSeenAt.Before(*saved.LastSeenAt) {
		m.mu.Unlock()
		return nil
	}
	current.LastSeenAt, current.LastRegularAt, current.LastCollectedAt = saved.LastSeenAt, saved.LastRegularAt, saved.LastCollectedAt
	current.LatestMetrics, current.MetricCollectedAt, current.MetricCommands = saved.LatestMetrics, saved.MetricCollectedAt, saved.MetricCommands
	current.OnlineStatus = saved.OnlineStatus
	if !current.ManualCoordOverride {
		current.Lon, current.Lat, current.LocationUpdatedAt = saved.Lon, saved.Lat, saved.LocationUpdatedAt
	}
	m.terminals[current.ID] = current
	m.mu.Unlock()
	m.hub.RestoreRuntime(snapshot.TerminalSnapshot{
		ID: saved.ID, SiteID: saved.SiteID, DeviceAddr: saved.DeviceAddr, TemplateID: saved.TemplateID, TemplateRevision: r.Revision,
		LastCommAt: saved.LastSeenAt, LastRegularAt: saved.LastRegularAt, LastCollectedAt: saved.LastCollectedAt,
		LatestMetrics: saved.LatestMetrics, MetricCollectedAt: saved.MetricCollectedAt, MetricCommands: saved.MetricCommands,
		Lon: saved.Lon, Lat: saved.Lat, LocationUpdatedAt: saved.LocationUpdatedAt,
	})
	return nil
}
