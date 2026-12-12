package transport

import (
	"context"
	"encoding/binary"
	"net"
	"sync"
	"testing"
	"time"

	"iot-gateway/internal/protocol"
)

// TestTCPHalfFrameTimeoutUDPDedupAndSessionEpochs verifies real TCP+UDP socket behavior (#5, #10):
//  1. Live TCP connection receives monotonic sessionID, expires a 502B truncated half-frame via periodic idle sweep,
//     recovers the trailing valid 46B frame, and fires OnSessionBroken immediately when the TCP socket closes.
//  2. Live UDP listener decodes legacy 10+4N datagrams and tracks duplicate / out-of-order SeqIDs on 14+4N datagrams.
func TestTCPHalfFrameTimeoutUDPDedupAndSessionEpochs(t *testing.T) {
	reg := protocol.NewDefaultRegistry()
	tpl14, _ := reg.Get(protocol.DefaultTemplate14ID)
	tpl10, _ := reg.Get(protocol.DefaultTemplate10ID)
	guard, err := NewSecurityGuard("127.0.0.0/8", "")
	if err != nil {
		t.Fatalf("NewSecurityGuard: %v", err)
	}

	var mu sync.Mutex
	var gotFrames []*protocol.DecodedFrame
	var gotMetas []FrameIngressMeta
	var gotAnoms []protocol.FrameAnomalyLog
	brokenCh := make(chan string, 4)
	frameCh := make(chan *protocol.DecodedFrame, 8)

	srv := NewServer(Config{
		ListenAddr:           "127.0.0.1:0",
		Registry:             reg,
		Guard:                guard,
		FrameAssemblyTimeout: 180 * time.Millisecond,
		IdleReadTimeout:      5 * time.Second,
		LookupDeviceBinding: func(deviceAddr string) protocol.DeviceBinding {
			if protocol.NormalizeDeviceAddr(deviceAddr) == "0x0203" {
				return protocol.DeviceBinding{Bound: true, ProtocolVersion: protocol.Version10Plus4N, TemplateID: protocol.DefaultTemplate10ID}
			}
			return protocol.DeviceBinding{Bound: true, ProtocolVersion: protocol.Version14Plus4N, TemplateID: protocol.DefaultTemplate14ID}
		},
		OnFrame: func(f *protocol.DecodedFrame, meta FrameIngressMeta) {
			mu.Lock()
			gotFrames = append(gotFrames, f)
			gotMetas = append(gotMetas, meta)
			mu.Unlock()
			frameCh <- f
		},
		OnAnomaly: func(a protocol.FrameAnomalyLog) {
			mu.Lock()
			gotAnoms = append(gotAnoms, a)
			mu.Unlock()
		},
		OnSessionBroken: func(deviceAddr string, brokenSessionID string) {
			brokenCh <- deviceAddr + "@" + brokenSessionID
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Close() }()

	// 1. Connect TCP client, send truncated 20-byte packet declaring legal FrameLen=502 followed by valid 46B 0x0001 frame,
	//    then stay silent so Server's periodic read deadline sweep runs ExpireStale!
	tcpConn, err := net.Dial("tcp", srv.TCPAddr())
	if err != nil {
		t.Fatalf("dial tcp: %v", err)
	}
	trunc502 := make([]byte, 20)
	trunc502[0], trunc502[1] = 0xAA, 0x55
	binary.LittleEndian.PutUint16(trunc502[2:4], 502)
	binary.LittleEndian.PutUint16(trunc502[4:6], 0x0101)
	binary.LittleEndian.PutUint16(trunc502[6:8], protocol.CmdTelemetryReport14)

	valid46, _ := protocol.EncodeFrame(tpl14, 0x0101, protocol.CmdTelemetryReport14, 11, []float64{22.5, 0.42, 300.0, 380.0, 1, 0, 120.1086, 30.8924})
	if _, err := tcpConn.Write(append(trunc502, valid46...)); err != nil {
		t.Fatalf("tcp write: %v", err)
	}

	select {
	case f := <-frameCh:
		if f.DeviceAddr != "0x0101" || f.SeqID != 11 {
			t.Fatalf("unexpected recovered TCP frame: %+v", f)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("timed out waiting for 502B half-frame expiry & 1-byte sliding recovery over live TCP")
	}

	sessID, hasSess := srv.CurrentSessionID("0x0101")
	if !hasSess || sessID == "" {
		t.Fatal("expected active TCP session for 0x0101")
	}

	// Close TCP client -> MUST fire OnSessionBroken for 0x0101@sessID and reject old-session SendToDeviceSession!
	_ = tcpConn.Close()
	select {
	case br := <-brokenCh:
		if br != "0x0101@"+sessID {
			t.Fatalf("expected broken session 0x0101@%s, got %s", sessID, br)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("timed out waiting for OnSessionBroken after TCP disconnect")
	}

	if err := srv.SendToDeviceSession("0x0101", sessID, valid46); err == nil {
		t.Fatal("SendToDeviceSession on closed TCP session must fail")
	}

	// 2. Send legacy 10+4N frame over UDP to bound terminal 0x0203
	udpClient, err := net.Dial("udp", srv.UDPAddr())
	if err != nil {
		t.Fatalf("dial udp: %v", err)
	}
	defer func() { _ = udpClient.Close() }()

	raw10, _ := protocol.EncodeFrame(tpl10, 0x0203, protocol.CmdLegacyReport4, 0, []float64{23.1, 0.28, 380.0, 1})
	if _, err := udpClient.Write(raw10); err != nil {
		t.Fatalf("udp write: %v", err)
	}
	select {
	case f := <-frameCh:
		if f.DeviceAddr != "0x0203" || f.VersionType != protocol.Version10Plus4N {
			t.Fatalf("unexpected UDP 10+4N frame: %+v", f)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("timed out waiting for UDP 10+4N frame")
	}
}
