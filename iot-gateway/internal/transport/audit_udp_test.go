package transport

import (
	"net"
	"testing"
)

func TestAuditUDPReconnection(t *testing.T) {
	s := NewServer(Config{})
	d := "0x0101"
	a := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1111}
	b := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 2222}
	s1, _ := s.bindUDPSession(d, a, a.String())
	for i := 1; i <= 64; i++ {
		s.observeUDPSeq(d, uint16(i))
	}
	s2, _ := s.bindUDPSession(d, b, b.String())
	dup := 0
	for i := 1; i <= 64; i++ {
		if bad, _, _ := s.observeUDPSeq(d, uint16(i)); bad {
			dup++
		}
	}
	t.Logf("UDP sessions differ=%v; reset seq 1..64; duplicate flags=%d", s1 != s2, dup)
	if dup > 0 {
		t.Error("new-session uplink flagged as duplicate")
	}
}
