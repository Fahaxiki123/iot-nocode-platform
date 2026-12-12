package snapshot

import (
	"bytes"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"iot-gateway/internal/protocol"
	"iot-gateway/internal/receipt"
)

func scopedHub() *Hub {
	h := NewHub(time.Minute)
	h.ReplaceAccountPermissions(map[string]string{"mixed": "SITE_GROUP_A,SITE_GROUP_B", "hq": "ALL", "admin": "ALL"})
	for i, group := range []string{SiteGroupA, SiteGroupB, "SITE_GROUP_C"} {
		d := scheduledDevice(ModeSleepWake)
		d.ID = int64(i + 1)
		d.SiteID = d.ID
		d.SiteGroup = group
		d.DeviceAddr = protocol.FormatDeviceAddr(uint16(i + 1))
		h.UpsertTerminal(d)
	}
	return h
}

func TestMultipleReadGroupsAndPendingClaims(t *testing.T) {
	h := scopedHub()
	for _, group := range []string{"SITE_GROUP_C", "SITE_GROUP", "A", "*", "", "ALL", "SITE_GROUP_BB", "SITE_GROUP_A,SITE_GROUP_C"} {
		if IsSiteGroupAllowed("SITE_GROUP_A,SITE_GROUP_B", group) {
			t.Errorf("granted %q", group)
		}
	}
	if !IsSiteGroupAllowed("SITE_GROUP_A, site_group_b", SiteGroupB) || IsSiteGroupAllowed("ALL", "") || IsSiteGroupAllowed("*", SiteGroupA) {
		t.Fatal("scope mismatch")
	}
	discovered := h.ApplyTelemetryIngest("65537", protocol.Version14Plus4N, "test", 5, "tcp", "unknown", map[string]float64{"temp": 22}, false, 0, 0, nil, start)
	if discovered.ClaimStatus != ClaimPending || discovered.DownlinkSessionAvailable || discovered.SiteGroup != "" || discovered.DeviceAddr == "0x0001" || discovered.ID != 0 {
		t.Fatalf("unknown device escaped isolation: %+v", discovered)
	}
	// Getting a database ID is not approval to join a site.
	h.BindTerminalDatabaseID("65537", 77, 123, 456, SiteGroupA)
	d, _ := h.GetTerminal("65537")
	if d.ID != 77 || d.SiteID != 0 || d.ProjectID != 0 || d.SiteGroup != "" || d.ClaimStatus != ClaimPending {
		t.Fatalf("id assignment implicitly claimed: %+v", d)
	}
	cases := []struct {
		account, groups string
		admin           bool
		count, total    int
	}{
		{"mixed", "", false, 2, 2}, {"mixed", SiteGroupA, false, 1, 1}, {"mixed", "ALL", true, 0, 0},
		{"missing", "ALL", true, 0, 0}, {"hq", "ALL", false, 3, 3}, {"admin", "ALL", true, 4, 3},
	}
	for _, tc := range cases {
		terms, sum := h.BuildSnapshotFor(tc.account, tc.groups, tc.admin)
		if len(terms) != tc.count || sum.Total != tc.total || sum.Offline+sum.Online != tc.total {
			t.Errorf("%+v got %d %+v", tc, len(terms), sum)
		}
		for _, d := range terms {
			if !tc.admin && d.ClaimStatus == ClaimPending || tc.account == "mixed" && d.SiteGroup == "SITE_GROUP_C" {
				t.Fatal("visible outside scope")
			}
		}
	}
	approved := scheduledDevice(ModeSleepWake)
	approved.DeviceAddr = "65537"
	approved.ID = d.ID
	h.UpsertTerminal(approved)
	d, _ = h.GetTerminal(approved.DeviceAddr)
	if d.ClaimStatus != ClaimClaimed || d.ActiveSessionID != "" || len(d.LatestMetrics) != 0 || d.DownlinkSessionAvailable {
		t.Fatalf("claim reused unverified state: %+v", d)
	}
}

func TestSnapshotTicksAndEventIsolation(t *testing.T) {
	h := scopedHub()
	h.ApplyTelemetryIngest("0123", protocol.Version14Plus4N, "test", 1, "tcp", "unknown", nil, false, 0, 0, nil, start)
	_, mix, stopMix := h.Subscribe("mixed", "")
	defer stopMix()
	_, all, stopAll := h.SubscribeFor("hq", "ALL", "hq-token", false, nil)
	defer stopAll()
	_, admin, stopAdmin := h.SubscribeFor("admin", "ALL", "admin-token", true, nil)
	defer stopAdmin()
	wantTick := func(ch <-chan RealtimeEvent, count int) {
		t.Helper()
		select {
		case evt := <-ch:
			if evt.Type != "snapshot_tick" || len(evt.Terminals) != count {
				t.Fatalf("count %d, got %+v", count, evt)
			}
		default:
			t.Fatal("missing tick")
		}
	}
	for n := 0; n < 2; n++ {
		if n > 0 {
			h.broadcastSnapshotTick(start)
		}
		wantTick(mix, 2)
		wantTick(all, 3)
		wantTick(admin, 4)
	}
	h.BroadcastReceipt("0002", receipt.CommandLog{SiteID: 2})
	h.BroadcastAnomaly(protocol.FrameAnomalyLog{DeviceAddr: "0001", SiteID: 1})
	if len(mix) != 2 || len(all) != 2 || len(admin) != 2 {
		t.Fatal("missing visible events")
	}
	h.BroadcastReceipt("0003", receipt.CommandLog{SiteID: 3})
	h.BroadcastAnomaly(protocol.FrameAnomalyLog{DeviceAddr: "0003", SiteID: 3})
	if len(mix) != 2 || len(all) != 4 || len(admin) != 4 {
		t.Fatal("group C outside permitted audience")
	}
	h.BroadcastAnomaly(protocol.FrameAnomalyLog{SourceAddr: "0001"})
	h.BroadcastReceipt("0004", receipt.CommandLog{})
	h.BroadcastReceipt("0001", receipt.CommandLog{SiteID: 44})
	h.BroadcastAnomaly(protocol.FrameAnomalyLog{DeviceAddr: "0123"})
	if len(mix) != 2 || len(all) != 4 || len(admin) != 8 {
		t.Fatal("unknown, reassigned, or pending events not isolated")
	}
	for len(mix) > 0 {
		<-mix
	}
	h.RemoveTerminal("0001")
	h.RemoveTerminal("0002")
	h.broadcastSnapshotTick(start)
	evt := <-mix
	enc, err := json.Marshal(evt)
	if err != nil || !bytes.Contains(enc, []byte(`"terminals":[]`)) || evt.Summary.Total != 0 {
		t.Fatalf("empty full snapshot must clear clients: %s %v", enc, err)
	}
}

func TestPermissionRefreshDropsBufferedItemsAndRevokesStaleSession(t *testing.T) {
	h := scopedHub()
	closed := 0
	_, ch, unsub := h.SubscribeFor("mixED", "", "t1", false, func() { closed++; h.SubscriberCount() })
	defer unsub()
	h.BroadcastReceipt("0002", receipt.CommandLog{SiteID: 2})
	h.SetAccountPermissions(map[string]string{"mixed": SiteGroupA})
	if _, ok := <-ch; ok || closed != 1 || h.SubscriberCount() != 0 {
		t.Fatal("outdated permission left queued event or session open")
	}
	id, stale, _ := h.Subscribe("mixed", "SITE_GROUP_A,SITE_GROUP_B")
	if _, ok := <-stale; ok || id != 0 {
		t.Fatal("stale session reattached")
	}
	_, current, _ := h.Subscribe("mixed", "")
	if first := <-current; len(first.Terminals) != 1 || first.Terminals[0].SiteGroup != SiteGroupA {
		t.Fatal("incorrect refreshed grant")
	}
	h.ReplaceAccountPermissions(nil)
	if _, ok := <-current; ok || h.AllowedSiteGroup("mixed") != "" || h.AllowedSiteGroup("admin") != "" {
		t.Fatal("empty authoritative directory retained grants")
	}
	if terms, _ := h.BuildScopedSnapshot("mixed", SiteGroupA); len(terms) != 0 {
		t.Fatal("explicit stale grant after revoke")
	}
}

func TestConcurrentSubscribeRevokeAndBroadcast(t *testing.T) {
	h := scopedHub()
	var wg sync.WaitGroup
	tasks := []func(){
		func() { _, _, unsub := h.SubscribeWithSession("mixed", SiteGroupA, "test", nil); unsub() },
		func() { h.broadcastSnapshotTick(start); h.BroadcastReceipt("0001", receipt.CommandLog{SiteID: 1}) },
		func() {
			h.SetAccountPermissions(map[string]string{"mixed": ""})
			h.SetAccountPermissions(map[string]string{"mixed": SiteGroupA})
		},
		func() { h.DisconnectBySession("test"); h.DisconnectByAccount("mixed") },
	}
	for _, run := range tasks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				run()
			}
		}()
	}
	wg.Wait()
	if h.SubscriberCount() != 0 {
		t.Fatal("subscription leak")
	}
}
