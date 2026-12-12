package snapshot

import (
	"math"
	"slices"
	"testing"
	"time"

	"iot-gateway/internal/protocol"
)

var start = time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)

func scheduledDevice(mode string) TerminalSnapshot {
	return TerminalSnapshot{ID: 1, DeviceAddr: "0x0111", TemplateID: "test", ProtocolVersion: protocol.Version14Plus4N,
		SiteID: 1, SiteGroup: SiteGroupA, CommMode: mode, ReportIntervalSec: 900, MaxMissedReports: 2, GraceSec: 180}
}
func testHub(device TerminalSnapshot) *Hub {
	h := NewHub(30 * time.Second)
	h.now = func() time.Time { return start }
	h.UpsertTerminal(device)
	return h
}
func checkin(h *Hub, at time.Time, session string) TerminalSnapshot {
	return h.ApplyTelemetryIngest("0111", protocol.Version14Plus4N, "test", 1, "tcp", session,
		map[string]float64{"level": 3.25}, false, 0, 0, nil, at)
}

func TestScheduledShortDisconnectAndMissedReports(t *testing.T) {
	for _, mode := range []string{ModeLowFreqShortConn, ModeLowFreqUDP, ModeSleepWake} {
		for _, tc := range []struct {
			label           string
			missed, minutes int
		}{{"none", 0, 18}, {"one", 1, 33}, {"two", 2, 48}} {
			t.Run(mode+"/"+tc.label, func(t *testing.T) {
				d := scheduledDevice(mode)
				d.MaxMissedReports = tc.missed
				h := testHub(d)
				s := checkin(h, start, "one")
				due := start.Add(time.Duration(tc.minutes) * time.Minute)
				if !s.DownlinkSessionAvailable || !s.LastRegularAt.Equal(start) || !s.NextExpectedCheckinAt.Equal(start.Add(15*time.Minute)) || !s.OfflineDeadlineAt.Equal(due) {
					t.Fatalf("incorrect schedule or channel: %+v", s)
				}
				t.Logf("last=%v next=%v missed=%d offline after=%v", start, s.NextExpectedCheckinAt, tc.missed, due)
				h.ClearTerminalSession(d.DeviceAddr, "one")
				for _, now := range []time.Time{start, start.Add(32 * time.Second), due} {
					h.sweepOffline(now)
					s, _ = h.GetTerminal(d.DeviceAddr)
					if !s.Online || s.OnlineStatus != "sleeping" || s.DownlinkSessionAvailable || s.ActiveSessionID != "" {
						t.Fatalf("incorrect status at %v: %+v", now, s)
					}
				}
				h.sweepOffline(due.Add(time.Nanosecond))
				s, _ = h.GetTerminal(d.DeviceAddr)
				if s.Online || s.OnlineStatus != "offline" || !s.LastSeenAt.Equal(start) {
					t.Fatalf("did not expire cleanly: %+v", s)
				}
			})
		}
	}
}

func TestRegularRecoveryAtMinute45AndExactlyAtDeadline(t *testing.T) {
	for _, minutes := range []int{45, 48} {
		d := scheduledDevice(ModeLowFreqShortConn)
		h := testHub(d)
		checkin(h, start, "first")
		h.ClearTerminalSession(d.DeviceAddr, "first")
		at := start.Add(time.Duration(minutes) * time.Minute)
		h.sweepOffline(at)
		s := checkin(h, at, "second")
		h.ClearTerminalSession(d.DeviceAddr, "first")
		h.sweepOffline(start.Add(49 * time.Minute))
		after, _ := h.GetTerminal(d.DeviceAddr)
		if !s.Online || !after.DownlinkSessionAvailable || after.ActiveSessionID != "second" || !after.OfflineDeadlineAt.Equal(at.Add(48*time.Minute)) {
			t.Fatalf("late close after minute %d replaced new session: %+v", minutes, after)
		}
	}
}

func TestEventOrReceiptDoesNotPostponeRegularCheckin(t *testing.T) {
	d := scheduledDevice(ModeSleepWake)
	h := testHub(d)
	s := checkin(h, start, "first")
	alarmAt := start.Add(41 * time.Minute)
	event := h.ApplyEventIngest(d.DeviceAddr, d.ProtocolVersion, d.TemplateID, 2, "tcp", "event", map[string]float64{"alarm_code": 2}, false, 0, 0, nil, alarmAt)
	if !event.AlarmActive || !event.LastCollectedAt.Equal(alarmAt) || !event.LastRegularAt.Equal(start) || !event.NextExpectedCheckinAt.Equal(*s.NextExpectedCheckinAt) {
		t.Fatalf("event rewrote scheduled time: %+v", event)
	}
	ackAt := start.Add(47 * time.Minute)
	frame := &protocol.DecodedFrame{DeviceAddr: d.DeviceAddr, TemplateID: d.TemplateID, VersionType: d.ProtocolVersion, Direction: "receipt", ReceivedAt: ackAt}
	// Even a caller accidentally marking an ACK regular cannot refresh sample age.
	ack := h.ApplyFrameIngest(frame, "tcp", "event", map[string]float64{"level": 0}, nil, true)
	if !ack.LastCommAt.Equal(ackAt) || !ack.LastCollectedAt.Equal(alarmAt) || !ack.LastRegularAt.Equal(start) || !ack.OfflineDeadlineAt.Equal(*s.OfflineDeadlineAt) || ack.LatestMetrics["level"] != 3.25 {
		t.Fatalf("receipt refreshed measurements or schedule: %+v", ack)
	}
	h.sweepOffline(start.Add(49 * time.Minute))
	expired, _ := h.GetTerminal(d.DeviceAddr)
	if expired.Online || expired.DownlinkSessionAvailable {
		t.Fatal("alarm or ACK masked a missed check-in")
	}
	frame.Direction = "downlink"
	before := h.framesInWindow.Load()
	h.ApplyFrameIngest(frame, "tcp", "echo", nil, nil, true)
	if h.framesInWindow.Load() != before {
		t.Fatal("downlink echo accepted as communication")
	}
}

func TestAlwaysConnectedSilenceAndBrokenChannel(t *testing.T) {
	d := scheduledDevice(ModeAlwaysOnline)
	d.ReportIntervalSec = 0
	h := testHub(d)
	checkin(h, start, "first")
	h.sweepOffline(start.Add(30 * time.Second))
	s, _ := h.GetTerminal(d.DeviceAddr)
	if !s.DownlinkSessionAvailable || s.NextExpectedCheckinAt != nil {
		t.Fatalf("early expiry %+v", s)
	}
	h.sweepOffline(start.Add(31 * time.Second))
	s, _ = h.GetTerminal(d.DeviceAddr)
	if s.Online || s.ActiveSessionID != "" {
		t.Fatalf("long connection never expired: %+v", s)
	}
	checkin(h, start.Add(time.Minute), "second")
	h.ClearTerminalSession(d.DeviceAddr, "second")
	s, _ = h.GetTerminal(d.DeviceAddr)
	if s.Online || s.DownlinkSessionAvailable {
		t.Fatal("always-online mode entered planned sleep")
	}
}

func TestMetricFreshnessIndependentOfOtherFieldsAndTemplate(t *testing.T) {
	d := scheduledDevice(ModeAlwaysOnline)
	d.ReportIntervalSec = 0
	h := testHub(d)
	f := &protocol.DecodedFrame{DeviceAddr: d.DeviceAddr, VersionType: d.ProtocolVersion, TemplateID: d.TemplateID, TemplateRevision: 1, CmdHex: "0x0001", ReceivedAt: start}
	h.ApplyFrameIngest(f, "tcp", "one", map[string]float64{"level": 3.25, "temp": 41}, nil, true)
	f.ReceivedAt, f.CmdHex = start.Add(20*time.Second), "0x0002"
	h.ApplyFrameIngest(f, "tcp", "one", map[string]float64{"temp": 42}, nil, true)
	at := start.Add(31 * time.Second)
	h.sweepOffline(at)
	s, _ := h.GetTerminal(d.DeviceAddr)
	if !s.Online || !s.MetricFresh("temp", at) || s.MetricFresh("level", at) || s.MetricFresh("unknown", at) || !slices.Equal(s.StaleMetrics, []string{"level"}) || s.LatestMetrics["level"] != 3.25 || s.MetricCommands["level"] != "0x0001" || s.MetricCommands["temp"] != "0x0002" {
		t.Fatalf("metric timestamps lost: %+v", s)
	}
	s.StaleMetrics[0] = "temp"
	s.MetricCollectedAt["level"] = at
	*s.LastCommAt = at
	s.MetricCommands["level"] = "changed"
	s.LatestMetrics["level"] = 99
	again, _ := h.GetTerminal(d.DeviceAddr)
	if again.LatestMetrics["level"] != 3.25 || !again.MetricCollectedAt["level"].Equal(start) || again.MetricCommands["level"] != "0x0001" || again.StaleMetrics[0] != "level" || !again.LastCommAt.Equal(f.ReceivedAt) {
		t.Fatal("mutable snapshot shared with hub")
	}
	// A late frame and a previous template revision cannot replace the current stream.
	old := *f
	old.ReceivedAt = start.Add(time.Second)
	s = h.ApplyFrameIngest(&old, "tcp", "old", map[string]float64{"level": 2}, nil, true)
	if s.LatestMetrics["level"] != 3.25 || s.ActiveSessionID != "one" {
		t.Fatalf("older frame replaced current sample: %+v", s)
	}
	f.ReceivedAt, f.TemplateRevision = at, 2
	s = h.ApplyFrameIngest(f, "tcp", "one", map[string]float64{"temp": 43}, nil, true)
	if _, ok := s.LatestMetrics["level"]; ok {
		t.Fatal("measurement survived a different binding revision")
	}
	old.ReceivedAt = at.Add(time.Second)
	s = h.ApplyFrameIngest(&old, "tcp", "old", map[string]float64{"level": 2}, nil, true)
	if _, ok := s.LatestMetrics["level"]; ok || s.TemplateRevision != 2 {
		t.Fatal("obsolete template reintroduced old measurements")
	}
}

func TestRestoredSnapshotAndMetadataRefresh(t *testing.T) {
	d := scheduledDevice(ModeSleepWake)
	h := testHub(d)
	checkin(h, start, "s")
	h.ClearTerminalSession(d.DeviceAddr, "s")
	d.Name = "renamed"
	h.UpsertTerminal(d)
	live, _ := h.GetTerminal(d.DeviceAddr)
	if live.Name != "renamed" || live.OnlineStatus != "sleeping" || !live.MetricCollectedAt["level"].Equal(start) {
		t.Fatalf("metadata refresh discarded schedule: %+v", live)
	}
	// The DB row has no open transport. An unconfirmed rate request or an
	// alarm must never replace the platform's currently configured interval.
	d.OnlineStatus = "online"
	d.LastRegularAt = live.LastRegularAt
	d.LatestMetrics = live.LatestMetrics
	comm := start.Add(40 * time.Minute)
	d.LastSeenAt = &comm
	h = NewHub(30 * time.Second)
	h.now = func() time.Time { return comm }
	h.UpsertTerminal(d)
	s, _ := h.GetTerminal(d.DeviceAddr)
	if s.DownlinkSessionAvailable || s.OnlineStatus != "sleeping" || !s.OfflineDeadlineAt.Equal(start.Add(48*time.Minute)) || s.MetricFresh("level", comm) || !slices.Contains(s.StaleMetrics, "level") {
		t.Fatalf("restored row has fake route, sample age or schedule: %+v", s)
	}
	d.TemplateID = ""
	h.UpsertTerminal(d)
	s, _ = h.GetTerminal(d.DeviceAddr)
	if s.TemplateID != "" || s.Online || len(s.LatestMetrics) != 0 || s.LastRegularAt != nil {
		t.Fatalf("missing template inherited other binding: %+v", s)
	}
}

func TestMetadataResyncKeepsLiveRouteAndPrunesDeletedAddresses(t *testing.T) {
	d := scheduledDevice(ModeLowFreqUDP)
	h := testHub(d)
	checkin(h, start, "last-session")
	dropped := scheduledDevice(ModeSleepWake)
	dropped.DeviceAddr = "0x0123"
	h.UpsertTerminal(dropped)
	h.PruneTerminals(map[string]bool{d.DeviceAddr: true})
	older := start.Add(-15 * time.Minute)
	d.LastSeenAt, d.LastRegularAt = &older, &older
	d.LatestMetrics = map[string]any{"level": 2.0}
	h.UpsertTerminal(d)
	live, _ := h.GetTerminal(d.DeviceAddr)
	if _, exists := h.GetTerminal(dropped.DeviceAddr); exists || !live.DownlinkSessionAvailable || live.ActiveSessionID != "last-session" || !live.LastRegularAt.Equal(start) || live.LatestMetrics["level"] != 3.25 {
		t.Fatalf("resync lost live state or retained a deleted address: %+v", live)
	}
}

func TestRuntimeRestoreNeverRebindsOrReopensTheChannel(t *testing.T) {
	d := scheduledDevice(ModeSleepWake)
	d.TemplateRevision = 1
	h := testHub(d)
	live := checkin(h, start, "actual")
	replay := live
	replay.LatestMetrics = map[string]any{"level": 1.5}
	replay.ActiveSessionID = "replayed"
	replay.Name = "stale ledger"
	h.RestoreRuntime(replay)
	newer := start.Add(time.Second)
	replay.LastCommAt = &newer
	replay.SiteID++
	h.RestoreRuntime(replay)
	replay.SiteID--
	replay.TemplateRevision++
	h.RestoreRuntime(replay)
	s, _ := h.GetTerminal(d.DeviceAddr)
	if s.LatestMetrics["level"] != 3.25 || s.ActiveSessionID != "actual" || s.Name != d.Name || s.TemplateRevision != 1 || s.SiteID != d.SiteID {
		t.Fatalf("stale or foreign checkpoint applied: %+v", s)
	}
	replay.TemplateRevision--
	h.RestoreRuntime(replay)
	s, _ = h.GetTerminal(d.DeviceAddr)
	if s.LatestMetrics["level"] != 1.5 || s.ActiveSessionID != "" || s.DownlinkSessionAvailable || s.Name != d.Name || s.OnlineStatus != "sleeping" {
		t.Fatalf("restored data changed route or metadata: %+v", s)
	}
}

func TestRejectInvalidOrOverflowingSchedule(t *testing.T) {
	for _, tc := range []struct {
		mode                    string
		interval, missed, grace int
	}{
		{"unknown", 0, 0, 0}, {ModeSleepWake, 0, 2, 180}, {ModeAlwaysOnline, -1, 0, 0}, {ModeLowFreqUDP, 1, -1, 0}, {ModeSleepWake, 1, 0, -1},
		{ModeLowFreqShortConn, math.MaxInt32, math.MaxInt32, 1}, {ModeSleepWake, 1, math.MaxInt, 0},
	} {
		if ValidateSchedule(tc.mode, tc.interval, tc.missed, tc.grace) == nil {
			t.Fatalf("accepted bad schedule %+v", tc)
		}
	}
	if err := ValidateSchedule(ModeLowFreqUDP, 900, 2, 180); err != nil {
		t.Fatal(err)
	}
}
