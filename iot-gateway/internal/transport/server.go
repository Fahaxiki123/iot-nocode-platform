package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"iot-gateway/internal/protocol"
)

// UDPDeviceStats tracks datagram sequence integrity per device on UDP :9100.
type UDPDeviceStats struct {
	TotalPackets uint64 `json:"totalPackets"`
	Duplicates   uint64 `json:"duplicates"`
	OutOfOrder   uint64 `json:"outOfOrder"`
	LastSeqID    uint16 `json:"lastSeqId"`
}

// FrameIngressMeta attaches transport-level diagnostics to a decoded frame.
type FrameIngressMeta struct {
	Transport        string         `json:"transport"` // "tcp" | "udp"
	RemoteAddr       string         `json:"remoteAddr"`
	UDPSeqDuplicate  bool           `json:"udpSeqDuplicate"`
	UDPSeqOutOfOrder bool           `json:"udpSeqOutOfOrder"`
	UDPStats         UDPDeviceStats `json:"udpStats"`
}

type peerSession struct {
	mu         sync.Mutex
	deviceAddr string
	transport  string // "tcp" | "udp"
	tcpConn    net.Conn
	udpAddr    *net.UDPAddr
	remoteStr  string
	updatedAt  time.Time
}

type udpSeqWindow struct {
	initialized bool
	lastMaxSeq  uint16
	recentRing  [64]uint16
	recentUsed  int
	recentIdx   int
	stats       UDPDeviceStats
}

func (w *udpSeqWindow) observe(seq uint16) (dup bool, outOfOrder bool, stats UDPDeviceStats) {
	w.stats.TotalPackets++
	if seq == 0 {
		return false, false, w.stats
	}
	for i := 0; i < w.recentUsed; i++ {
		if w.recentRing[i] == seq {
			w.stats.Duplicates++
			return true, false, w.stats
		}
	}
	w.recentRing[w.recentIdx] = seq
	w.recentIdx = (w.recentIdx + 1) % len(w.recentRing)
	if w.recentUsed < len(w.recentRing) {
		w.recentUsed++
	}

	if !w.initialized {
		w.initialized = true
		w.lastMaxSeq = seq
		w.stats.LastSeqID = seq
		return false, false, w.stats
	}
	delta := int16(seq - w.lastMaxSeq)
	if delta < 0 {
		w.stats.OutOfOrder++
		return false, true, w.stats
	}
	w.lastMaxSeq = seq
	w.stats.LastSeqID = seq
	return false, false, w.stats
}

// Config configures the dual TCP+UDP binary ingress server.
type Config struct {
	ListenAddr string
	Registry   *protocol.Registry
	Guard      *SecurityGuard
	IsKnown10N protocol.Known10NLookup
	OnFrame    func(frame *protocol.DecodedFrame, meta FrameIngressMeta)
	OnAnomaly  func(anomaly protocol.FrameAnomalyLog)
}

// Server manages simultaneous TCP stream and UDP datagram listeners on :9100.
type Server struct {
	cfg         Config
	tcpListener net.Listener
	udpConn     *net.UDPConn

	mu          sync.RWMutex
	sessions    map[string]*peerSession
	tcpConns    map[net.Conn]struct{}
	udpTrackers map[string]*udpSeqWindow
	closed      bool
	wg          sync.WaitGroup
}

// NewServer constructs a dual TCP+UDP ingress server.
func NewServer(cfg Config) *Server {
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = ":9100"
	}
	if cfg.Registry == nil {
		cfg.Registry = protocol.NewDefaultRegistry()
	}
	if cfg.Guard == nil {
		cfg.Guard, _ = NewSecurityGuard(DefaultAllowedCIDRs, "")
	}
	return &Server{
		cfg:         cfg,
		sessions:    make(map[string]*peerSession),
		tcpConns:    make(map[net.Conn]struct{}),
		udpTrackers: make(map[string]*udpSeqWindow),
	}
}

// Start binds both TCP and UDP sockets and starts non-blocking accept/read loops.
func (s *Server) Start(ctx context.Context) error {
	tcpLn, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen tcp %s: %w", s.cfg.ListenAddr, err)
	}
	udpAddr, err := net.ResolveUDPAddr("udp", s.cfg.ListenAddr)
	if err != nil {
		_ = tcpLn.Close()
		return fmt.Errorf("resolve udp %s: %w", s.cfg.ListenAddr, err)
	}
	udpConn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		_ = tcpLn.Close()
		return fmt.Errorf("listen udp %s: %w", s.cfg.ListenAddr, err)
	}

	s.tcpListener = tcpLn
	s.udpConn = udpConn

	s.wg.Add(2)
	go s.acceptTCPLoop(ctx)
	go s.readUDPLoop(ctx)
	go func() {
		<-ctx.Done()
		_ = s.Close()
	}()
	return nil
}

// TCPAddr returns the bound TCP address (useful when ListenAddr uses port :0 in tests).
func (s *Server) TCPAddr() string {
	if s.tcpListener == nil {
		return s.cfg.ListenAddr
	}
	return s.tcpListener.Addr().String()
}

// UDPAddr returns the bound UDP address.
func (s *Server) UDPAddr() string {
	if s.udpConn == nil {
		return s.cfg.ListenAddr
	}
	return s.udpConn.LocalAddr().String()
}

// Close shuts down TCP & UDP listeners and all active client connections cleanly.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	if s.tcpListener != nil {
		_ = s.tcpListener.Close()
	}
	if s.udpConn != nil {
		_ = s.udpConn.Close()
	}
	for c := range s.tcpConns {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
	return nil
}

// SendToDevice writes a binary downlink command frame to the active TCP or UDP session of deviceAddr.
func (s *Server) SendToDevice(deviceAddr string, frame []byte) error {
	s.mu.RLock()
	sess, ok := s.sessions[deviceAddr]
	udpConn := s.udpConn
	s.mu.RUnlock()

	if !ok || sess == nil {
		return fmt.Errorf("no active TCP/UDP transport session for terminal %s", deviceAddr)
	}

	sess.mu.Lock()
	defer sess.mu.Unlock()

	if sess.transport == "tcp" && sess.tcpConn != nil {
		_ = sess.tcpConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, err := sess.tcpConn.Write(frame)
		return err
	}
	if sess.transport == "udp" && sess.udpAddr != nil && udpConn != nil {
		_ = udpConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, err := udpConn.WriteToUDP(frame, sess.udpAddr)
		return err
	}
	return fmt.Errorf("transport session disconnected for terminal %s", deviceAddr)
}

// HasActiveSession checks if deviceAddr currently holds a live TCP or recent UDP binding.
func (s *Server) HasActiveSession(deviceAddr string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[deviceAddr]
	return ok && sess != nil
}

// GetUDPStats returns UDP duplicate/out-of-order statistics for deviceAddr.
func (s *Server) GetUDPStats(deviceAddr string) UDPDeviceStats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if tr, ok := s.udpTrackers[deviceAddr]; ok {
		return tr.stats
	}
	return UDPDeviceStats{}
}

func (s *Server) acceptTCPLoop(ctx context.Context) {
	defer s.wg.Done()
	for {
		conn, err := s.tcpListener.Accept()
		if err != nil {
			if ctx.Err() != nil || s.isClosed() {
				return
			}
			continue
		}
		remoteStr := conn.RemoteAddr().String()
		if !s.cfg.Guard.IsAddrAllowed(remoteStr) {
			s.emitAnomaly(protocol.FrameAnomalyLog{
				OccurredAt: time.Now().UTC(),
				SourceAddr: remoteStr,
				Transport:  "tcp",
				Reason:     protocol.AnomalyCIDRRejected,
				RawHex:     "",
				Detail:     "remote IP outside ALLOWED_CIDRS security boundary; TCP connection refused",
			})
			_ = conn.Close()
			continue
		}

		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.tcpConns[conn] = struct{}{}
		s.mu.Unlock()

		s.wg.Add(1)
		go s.handleTCPConn(ctx, conn, remoteStr)
	}
}

func (s *Server) handleTCPConn(ctx context.Context, conn net.Conn, remoteStr string) {
	defer s.wg.Done()
	var boundDevices []string
	defer func() {
		_ = conn.Close()
		s.cfg.Guard.ClearPeer("tcp:" + remoteStr)
		s.mu.Lock()
		delete(s.tcpConns, conn)
		for _, dev := range boundDevices {
			if sess, ok := s.sessions[dev]; ok && sess.tcpConn == conn {
				delete(s.sessions, dev)
			}
		}
		s.mu.Unlock()
	}()

	decoder := protocol.NewStreamDecoder(s.cfg.Registry, remoteStr, "tcp", s.cfg.IsKnown10N)
	readBuf := make([]byte, 4096)

	for {
		if ctx.Err() != nil || s.isClosed() {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(120 * time.Second))
		n, err := conn.Read(readBuf)
		if n > 0 {
			chunk := readBuf[:n]
			rem, authed := s.cfg.Guard.ConsumeAuthPreface("tcp:"+remoteStr, chunk)
			if !authed {
				s.emitAnomaly(protocol.FrameAnomalyLog{
					OccurredAt: time.Now().UTC(),
					SourceAddr: remoteStr,
					Transport:  "tcp",
					Reason:     protocol.AnomalyAuthRejected,
					RawHex:     protocol.FormatHexSpaced(chunk),
					Detail:     "missing or invalid registration token on TCP connection",
				})
				return
			}
			if len(rem) > 0 {
				frames, anomalies := decoder.Push(rem)
				for _, a := range anomalies {
					s.emitAnomaly(a)
				}
				for _, f := range frames {
					s.bindTCPSession(f.DeviceAddr, conn, remoteStr)
					boundDevices = appendUnique(boundDevices, f.DeviceAddr)
					if s.cfg.OnFrame != nil {
						s.cfg.OnFrame(f, FrameIngressMeta{
							Transport:  "tcp",
							RemoteAddr: remoteStr,
						})
					}
				}
			}
		}
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			if !errors.Is(err, io.EOF) && !s.isClosed() {
				// Normal socket disconnect
			}
			return
		}
	}
}

func (s *Server) readUDPLoop(ctx context.Context) {
	defer s.wg.Done()
	buf := make([]byte, 8192)
	for {
		if ctx.Err() != nil || s.isClosed() {
			return
		}
		_ = s.udpConn.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, remoteAddr, err := s.udpConn.ReadFromUDP(buf)
		if n > 0 && remoteAddr != nil {
			remoteStr := remoteAddr.String()
			if !s.cfg.Guard.IsAddrAllowed(remoteStr) {
				s.emitAnomaly(protocol.FrameAnomalyLog{
					OccurredAt: time.Now().UTC(),
					SourceAddr: remoteStr,
					Transport:  "udp",
					Reason:     protocol.AnomalyCIDRRejected,
					RawHex:     "",
					Detail:     "remote IP outside ALLOWED_CIDRS security boundary; UDP datagram dropped",
				})
				continue
			}
			pkt := make([]byte, n)
			copy(pkt, buf[:n])

			rem, authed := s.cfg.Guard.ConsumeAuthPreface("udp:"+remoteStr, pkt)
			if !authed {
				s.emitAnomaly(protocol.FrameAnomalyLog{
					OccurredAt: time.Now().UTC(),
					SourceAddr: remoteStr,
					Transport:  "udp",
					Reason:     protocol.AnomalyAuthRejected,
					RawHex:     protocol.FormatHexSpaced(pkt),
					Detail:     "missing or invalid registration token on UDP datagram",
				})
				continue
			}
			if len(rem) == 0 {
				continue
			}

			frames, anomalies := protocol.DecodeDatagram(s.cfg.Registry, remoteStr, rem)
			for _, a := range anomalies {
				s.emitAnomaly(a)
			}
			for _, f := range frames {
				addrCopy := *remoteAddr
				s.bindUDPSession(f.DeviceAddr, &addrCopy, remoteStr)
				dup, ooo, stats := s.observeUDPSeq(f.DeviceAddr, f.SeqID)
				if s.cfg.OnFrame != nil {
					s.cfg.OnFrame(f, FrameIngressMeta{
						Transport:        "udp",
						RemoteAddr:       remoteStr,
						UDPSeqDuplicate:  dup,
						UDPSeqOutOfOrder: ooo,
						UDPStats:         stats,
					})
				}
			}
		}
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			if ctx.Err() != nil || s.isClosed() {
				return
			}
		}
	}
}

func (s *Server) bindTCPSession(deviceAddr string, conn net.Conn, remoteStr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[deviceAddr] = &peerSession{
		deviceAddr: deviceAddr,
		transport:  "tcp",
		tcpConn:    conn,
		remoteStr:  remoteStr,
		updatedAt:  time.Now().UTC(),
	}
}

func (s *Server) bindUDPSession(deviceAddr string, addr *net.UDPAddr, remoteStr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[deviceAddr] = &peerSession{
		deviceAddr: deviceAddr,
		transport:  "udp",
		udpAddr:    addr,
		remoteStr:  remoteStr,
		updatedAt:  time.Now().UTC(),
	}
}

func (s *Server) observeUDPSeq(deviceAddr string, seq uint16) (bool, bool, UDPDeviceStats) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tr, ok := s.udpTrackers[deviceAddr]
	if !ok {
		tr = &udpSeqWindow{}
		s.udpTrackers[deviceAddr] = tr
	}
	return tr.observe(seq)
}

func (s *Server) emitAnomaly(a protocol.FrameAnomalyLog) {
	if s.cfg.OnAnomaly != nil {
		s.cfg.OnAnomaly(a)
	}
}

func (s *Server) isClosed() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.closed
}

func appendUnique(list []string, val string) []string {
	for _, x := range list {
		if x == val {
			return list
		}
	}
	return append(list, val)
}
