package transport

import (
	"context"
	"net"
	"testing"
	"time"

	"iot-gateway/internal/protocol"
)

func TestTransportPrefaceEchoAndCompetingSession(t *testing.T) {
	guard, err := NewSecurityGuard("127.0.0.1", "test-registration")
	if err != nil {
		t.Fatal(err)
	}
	reg := protocol.NewDefaultRegistry()
	frames := make(chan *protocol.DecodedFrame, 8)
	anomalies := make(chan protocol.FrameAnomalyLog, 8)
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Registry: reg, Guard: guard,
		OnFrame:   func(f *protocol.DecodedFrame, _ FrameIngressMeta) { frames <- f },
		OnAnomaly: func(a protocol.FrameAnomalyLog) { anomalies <- a },
	})
	ctx, cancel := context.WithCancel(context.Background())
	if err := srv.Start(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	defer func() { cancel(); _ = srv.Close() }()
	first, err := net.Dial("tcp", srv.TCPAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	tpl, _ := reg.GetStrict(protocol.DefaultTemplate10ID)
	echo, _ := protocol.EncodeFrame(tpl, 0x203, protocol.CmdLegacyControl1, 0, []float64{1})
	status, _ := protocol.EncodeFrame(tpl, 0x203, protocol.CmdLegacyStatusOnly, 0, []float64{0})
	if _, err = first.Write([]byte("AU")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond * 20)
	if _, err = first.Write(append(append([]byte("TH test-registration\r\n"), echo...), status...)); err != nil {
		t.Fatal(err)
	}
	select {
	case f := <-frames:
		if f.Direction != "uplink" || f.CmdCode != protocol.CmdLegacyStatusOnly {
			t.Fatalf("echo escaped the ingress filter: %+v", f)
		}
	case <-time.After(time.Second):
		t.Fatal("fragmented registration did not admit the first frame")
	}
	sid, ok := srv.CurrentSessionID("0203")
	if !ok {
		t.Fatal("no session")
	}
	second, err := net.Dial("tcp", srv.TCPAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err = second.Write(append([]byte("AUTH test-registration\n"), status...)); err != nil {
		t.Fatal(err)
	}
	select {
	case a := <-anomalies:
		if a.Reason != protocol.AnomalyBindingMismatch {
			t.Errorf("wrong anomaly: %+v", a)
		}
	case f := <-frames:
		t.Fatalf("competing session took over: %+v", f)
	case <-time.After(time.Second):
		t.Fatal("missing collision diagnostic")
	}
	if current, ok := srv.CurrentSessionID("0203"); !ok || current != sid {
		t.Fatal("existing device displaced")
	}
}

func TestUDPSessionExpiresAndClearsSequenceAndIdentity(t *testing.T) {
	guard, _ := NewSecurityGuard("127.0.0.1", "test-registration")
	expired := make(chan string, 1)
	srv := NewServer(Config{Guard: guard, UDPSessionTTL: 30 * time.Millisecond, OnSessionBroken: func(addr, sid string) { expired <- sid }})
	addr := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 9123}
	dev := "0x0101"
	key := "udp:" + addr.String()
	sid, _ := srv.bindUDPSession(dev, addr, addr.String())
	if _, ok := guard.ConsumeAuthPreface(key, []byte("AUTH test-registration\n")); !ok {
		t.Fatal("registration rejected")
	}
	for i := 0; i < 2; i++ {
		dup, _, _ := srv.observeUDPSeq(dev, 1)
		if dup != (i == 1) {
			t.Errorf("wrong duplicate detection in session %s", sid)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.wg.Add(1)
	go srv.expireUDPLoop(ctx)
	select {
	case id := <-expired:
		if id != sid {
			t.Fatal("wrong expired session")
		}
	case <-time.After(time.Second):
		t.Fatal("session did not expire")
	}
	if _, ok := srv.CurrentSessionID(dev); ok {
		t.Fatal("expired session remained sendable")
	}
	if _, ok := guard.ConsumeAuthPreface(key, []byte("data")); ok {
		t.Fatal("expired registration remained active")
	}
	next, _ := srv.bindUDPSession(dev, addr, addr.String())
	if next == sid {
		t.Fatal("stale session retained")
	}
	if dup, _, _ := srv.observeUDPSeq(dev, 1); dup {
		t.Fatal("sequence state carried to a new session")
	}
	cancel()
	srv.wg.Wait()
}

func TestRegistrationBoundedLRU(t *testing.T) {
	guard, _ := NewSecurityGuard("127.0.0.1", "test")
	for i := 0; i < maxUDPPeers+2; i++ {
		_, ok := guard.ConsumeAuthPreface("udp:"+string(rune(i)), []byte("AUTH test\n"))
		if !ok {
			t.Fatal("rejected valid registration")
		}
	}
	if len(guard.udpPeers) != maxUDPPeers || guard.udpAge.Len() != maxUDPPeers {
		t.Fatal("unbounded UDP peer registry")
	}
	if _, ok := guard.udpPeers["udp:\x00"]; ok {
		t.Fatal("oldest registration was not evicted")
	}
}
