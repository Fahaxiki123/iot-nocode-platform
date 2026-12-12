package snapshot

import (
	"errors"
	"math"
	"slices"
	"time"
)

const (
	ModeAlwaysOnline     = "always_online"
	ModeLowFreqShortConn = "low_freq_short_conn"
	ModeLowFreqUDP       = "low_freq_udp"
	ModeSleepWake        = "sleep_wake"
)

// ValidateSchedule checks the full deadline before multiplying user-configured
// seconds. A zero interval selects the normal always-connected watchdog.
func ValidateSchedule(mode string, intervalSec, maxMissedReports, graceSec int) error {
	switch mode {
	case "", ModeAlwaysOnline:
	case ModeLowFreqShortConn, ModeLowFreqUDP, ModeSleepWake:
		if intervalSec == 0 {
			return errors.New("定时上报周期必须大于零")
		}
	default:
		return errors.New("未知的通信模式")
	}
	if intervalSec < 0 || maxMissedReports < 0 || graceSec < 0 {
		return errors.New("周期、允许漏报次数及宽限时间必须为非负整数")
	}
	const maxSeconds = math.MaxInt64 / int64(time.Second)
	if int64(graceSec) > maxSeconds || (intervalSec > 0 && int64(maxMissedReports) >= (maxSeconds-int64(graceSec))/int64(intervalSec)) {
		return errors.New("失联判定时间超出支持范围")
	}
	return nil
}

func (t *TerminalSnapshot) periodic() bool {
	switch t.CommMode {
	case ModeLowFreqShortConn, ModeLowFreqUDP, ModeSleepWake:
		return true
	}
	return false
}

func (t *TerminalSnapshot) window(fallback time.Duration) time.Duration {
	if t.ReportIntervalSec == 0 {
		return fallback
	}
	seconds := int64(t.ReportIntervalSec)*(1+int64(t.MaxMissedReports)) + int64(t.GraceSec)
	return time.Duration(seconds) * time.Second
}

// The origin is a scheduled check-in, never an alarm or receipt. Tolerating
// two missed 15-minute reports with three minutes of grace means 48 minutes
// since the last good check-in, or 33 since the first missed appointment.
func (t *TerminalSnapshot) updateSchedule(fallback time.Duration) {
	t.NextExpectedCheckinAt, t.OfflineDeadlineAt = nil, nil
	if ValidateSchedule(t.CommMode, t.ReportIntervalSec, t.MaxMissedReports, t.GraceSec) != nil {
		t.OnlineStatus = "offline"
		t.ActiveSessionID = ""
		return
	}
	origin := t.LastCommAt
	if t.ReportIntervalSec > 0 {
		origin = t.LastRegularAt
		if origin != nil {
			next := origin.Add(time.Duration(t.ReportIntervalSec) * time.Second)
			t.NextExpectedCheckinAt = &next
		}
	}
	if origin != nil {
		due := origin.Add(t.window(fallback))
		t.OfflineDeadlineAt = &due
	}
}

// A sample with an unknown timestamp is historical only. Do not infer the
// age of every field in a restored DB snapshot from its last communication.
func (t *TerminalSnapshot) refreshStaleMetrics(now time.Time, fallback time.Duration) {
	t.StaleMetrics = t.StaleMetrics[:0]
	valid := ValidateSchedule(t.CommMode, t.ReportIntervalSec, t.MaxMissedReports, t.GraceSec) == nil
	for key := range t.LatestMetrics {
		at, ok := t.MetricCollectedAt[key]
		if !valid || !ok || at.IsZero() || now.After(at.Add(t.window(fallback))) {
			t.StaleMetrics = append(t.StaleMetrics, key)
		}
	}
	slices.Sort(t.StaleMetrics)
}

// MetricFresh checks the sample itself, including between the 1-second ticks.
// A dependent action must also check downlink availability and permissions.
func (t TerminalSnapshot) MetricFresh(key string, now time.Time) bool {
	at, ok := t.MetricCollectedAt[key]
	if !ok || at.IsZero() || t.OfflineDeadlineAt == nil || !t.Online || now.Before(at) || now.After(*t.OfflineDeadlineAt) {
		return false
	}
	origin := t.LastCommAt
	if t.ReportIntervalSec > 0 {
		origin = t.LastRegularAt
	}
	return origin != nil && !now.After(at.Add(t.OfflineDeadlineAt.Sub(*origin)))
}
