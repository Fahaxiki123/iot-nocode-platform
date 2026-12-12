package snapshot

import (
	"time"

	"iot-gateway/internal/protocol"
)

// ApplyTelemetryIngest accepts a regular report from the legacy callers.
func (h *Hub) ApplyTelemetryIngest(deviceAddr, protoVersion, templateID string, seqID uint16, transportName, sessionID string, values map[string]float64, hasGPS bool, wgsLon, wgsLat float64, udpStats *UDPStats, receivedAt time.Time) TerminalSnapshot {
	return h.applyLegacy(deviceAddr, protoVersion, templateID, seqID, transportName, sessionID, values, hasGPS, wgsLon, wgsLat, udpStats, receivedAt, true)
}

// ApplyEventIngest records a nonperiodic communication without rescheduling check-ins.
func (h *Hub) ApplyEventIngest(deviceAddr, protoVersion, templateID string, seqID uint16, transportName, sessionID string, values map[string]float64, hasGPS bool, wgsLon, wgsLat float64, udpStats *UDPStats, receivedAt time.Time) TerminalSnapshot {
	return h.applyLegacy(deviceAddr, protoVersion, templateID, seqID, transportName, sessionID, values, hasGPS, wgsLon, wgsLat, udpStats, receivedAt, false)
}

func (h *Hub) applyLegacy(deviceAddr, protoVersion, templateID string, seqID uint16, transportName, sessionID string, values map[string]float64, hasGPS bool, wgsLon, wgsLat float64, udpStats *UDPStats, receivedAt time.Time, regular bool) TerminalSnapshot {
	frame := protocol.DecodedFrame{
		DeviceAddr: deviceAddr, VersionType: protoVersion, TemplateID: templateID, SeqID: seqID, ReceivedAt: receivedAt,
		GPS: protocol.GPSPoint{HasGPS: hasGPS, WGS84Lon: wgsLon, WGS84Lat: wgsLat},
	}
	return h.ApplyFrameIngest(&frame, transportName, sessionID, values, udpStats, regular)
}

// ApplyFrameIngest keeps reception, measurement and regular check-in clocks
// separate. Existing protocols do not carry a device timestamp, so samples
// use the gateway reception time. A receipt carries no telemetry.
func (h *Hub) ApplyFrameIngest(frame *protocol.DecodedFrame, transportName, sessionID string, projected map[string]float64, udpStats *UDPStats, regular bool) TerminalSnapshot {
	if frame == nil || frame.Direction == "downlink" {
		return TerminalSnapshot{}
	}
	addr := protocol.NormalizeDeviceAddr(frame.DeviceAddr)
	if addr == "" {
		return TerminalSnapshot{}
	}
	at := frame.ReceivedAt.UTC()
	if at.IsZero() {
		at = h.now().UTC()
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	t, exists := h.terminals[addr]
	if !exists {
		t = &TerminalSnapshot{
			DeviceAddr: addr, Name: "待认领终端-" + addr, ClaimStatus: ClaimPending,
			CommMode: ModeAlwaysOnline, ProtocolVersion: frame.VersionType, TemplateID: frame.TemplateID,
			CoordSystem: "WGS84", LatestMetrics: make(map[string]any),
			MetricCollectedAt: make(map[string]time.Time), MetricCommands: make(map[string]string),
		}
		h.terminals[addr] = t
	}
	// Ignore a decode completed against an obsolete binding, or a delayed
	// callback from an older session. It must not replace the live route.
	if frame.TemplateID != t.TemplateID || frame.VersionType != t.ProtocolVersion ||
		frame.TemplateRevision > 0 && frame.TemplateRevision < t.TemplateRevision ||
		t.LastCommAt != nil && at.Before(*t.LastCommAt) {
		return cloneSnapshot(*t)
	}
	if frame.TemplateRevision > 0 {
		if t.TemplateRevision > 0 && frame.TemplateRevision != t.TemplateRevision {
			t.clearRuntime()
		}
		t.TemplateRevision = frame.TemplateRevision
	}
	h.framesInWindow.Add(1)
	t.LastCommAt, t.LastSeenAt = &at, &at
	t.ActiveSessionID = sessionID
	t.Transport = transportName
	t.LastSeqID = frame.SeqID
	if udpStats != nil {
		t.UDPStats = *udpStats
	}
	t.OnlineStatus = "online"
	if frame.IsReceipt || frame.Direction == "receipt" {
		regular = false
	} else {
		if len(projected) > 0 || frame.GPS.HasGPS {
			t.LastCollectedAt = &at
		}
		for k, v := range projected {
			switch k {
			case "lon", "lat":
				continue
			case "pump_running":
				t.LatestMetrics[k] = v >= 0.5
			case "alarm_code":
				t.LatestMetrics[k] = int(v)
			default:
				t.LatestMetrics[k] = v
			}
			t.MetricCollectedAt[k] = at
			t.MetricCommands[k] = frame.CmdHex
		}
		gps := frame.GPS
		if gps.HasGPS && !t.ManualCoordOverride && protocol.IsValidGPS(gps.WGS84Lon, gps.WGS84Lat) {
			t.Lon, t.Lat = &gps.WGS84Lon, &gps.WGS84Lat
			t.CoordSystem = "WGS84"
			t.LocationUpdatedAt = &at
		}
	}
	if regular {
		t.LastRegularAt = &at
	}
	t.updateSchedule(h.offlineTimeout)
	if t.OfflineDeadlineAt == nil || at.After(*t.OfflineDeadlineAt) {
		t.OnlineStatus = "offline"
	} else if t.periodic() && t.ActiveSessionID == "" {
		t.OnlineStatus = "sleeping"
	}
	t.refreshStaleMetrics(at, h.offlineTimeout)
	recomputeDerivedStatus(t)
	return cloneSnapshot(*t)
}

func (t *TerminalSnapshot) clearRuntime() {
	t.ActiveSessionID, t.Transport, t.OnlineStatus = "", "", "offline"
	t.LastSeenAt, t.LastCommAt, t.LastCollectedAt, t.LastRegularAt = nil, nil, nil, nil
	t.AlarmCode, t.LastSeqID = 0, 0
	t.UDPStats = UDPStats{}
	t.LatestMetrics = make(map[string]any)
	t.MetricCollectedAt = make(map[string]time.Time)
	t.MetricCommands = make(map[string]string)
	if !t.ManualCoordOverride {
		t.Lon, t.Lat, t.LocationUpdatedAt = nil, nil, nil
	}
}
