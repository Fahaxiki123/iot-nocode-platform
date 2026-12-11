package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"iot-gateway/internal/protocol"
)

// ErrSessionMismatch indicates a downlink send/retry targeted a closed or superseded transport session.
var ErrSessionMismatch = errors.New("transport session disconnected or superseded by reconnect")

// UDPDeviceStats tracks datagram sequence integrity per device on UDP :9100.
type UDPDeviceStats struct {
	TotalPackets uint64 `json:"totalPackets"`
	Duplicates   uint64 `json:"duplicates"`
	OutOfOrder   uint64 `json:"outOfOrder"`
	LastSeqID    uint16 `json:"lastSeqId"`
}

// FrameIngressMeta attaches transport-level and session-epoch diagnostics to a decoded frame.
type FrameIngressMeta struct {
	Transport        string         `json:"transport"` // "tcp" | "udp"
	RemoteAddr       string         `json:"remoteAddr"`
	SessionID        string         `json:"sessionId"`
	UDPSeqDuplicate  bool           `json:"udpSeqDuplicate"`
	UDPSeqOutOfOrder bool           `json:"udpSeqOutOfOrder"`
	UDPStats         UDPDeviceStats `json:"udpStats"`
}

type peerSession struct {
	mu         sync.Mutex
	sessionID  string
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
	ListenAddr           string
	Registry             *protocol.Registry
	Guard                *SecurityGuard
	LookupDeviceBinding  protocol.DeviceBindingLookup
	FrameAssemblyTimeout time.Duration
	IdleReadTimeout      time.Duration
	UDPSessionTTL        time.Duration
	OnFrame              func(frame *protocol.DecodedFrame, meta FrameIngressMeta)
	OnAnomaly            func(anomaly protocol.FrameAnomalyLog)
	OnSessionBroken      func(deviceAddr string, brokenSessionID string)
}

// Server manages simultaneous TCP stream and UDP datagram listeners on :9100 with strict session epochs.
type Server struct {
	cfg         Config
	tcpListener net.Listener
	udpConn     *net.UDPConn

	sessionSeq  atomic.Uint64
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
	if cfg.FrameAssemblyTimeout <= 0 {
		cfg.FrameAssemblyTimeout = protocol.DefaultFrameAssemblyTimeout
	}
	if cfg.IdleReadTimeout <= 0 {
		cfg.IdleReadTimeout = 120 * time.Second
	}
	if cfg.UDPSessionTTL <= 0 {
		cfg.UDPSessionTTL = 45 * time.Second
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

// TCPAddr returns the bound TCP address.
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

// CurrentSessionID returns the live sessionID for deviceAddr if an active TCP socket or fresh UDP peer exists.
func (s *Server) CurrentSessionID(deviceAddr string) (string, bool) {
	deviceAddr = protocol.NormalizeDeviceAddr(deviceAddr)
	now := time.Now().UTC()
	s.mu.RLock()
	sess, ok := s.sessions[deviceAddr]
	s.mu.RUnlock()
	if !ok || sess == nil {
		return "", false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.transport == "tcp" && sess.tcpConn != nil {
		return sess.sessionID, true
	}
	if sess.transport == "udp" && sess.udpAddr != nil && now.Sub(sess.updatedAt) <= s.cfg.UDPSessionTTL {
		return sess.sessionID, true
	}
	return "", false
}

// HasActiveSession checks if deviceAddr currently holds a live TCP or non-expired UDP binding.
func (s *Server) HasActiveSession(deviceAddr string) bool {
	_, ok := s.CurrentSessionID(deviceAddr)
	return ok
}

// SendToDeviceSession writes a binary downlink command frame ONLY if deviceAddr is still on requiredSessionID.
func (s *Server) SendToDeviceSession(deviceAddr string, requiredSessionID string, frame []byte) error {
	deviceAddr = protocol.NormalizeDeviceAddr(deviceAddr)
	now := time.Now().UTC()
	s.mu.RLock()
	sess, ok := s.sessions[deviceAddr]
	udpConn := s.udpConn
	s.mu.RUnlock()

	if !ok || sess == nil {
		return fmt.Errorf("%w: no active transport session for terminal %s", ErrSessionMismatch, deviceAddr)
	}

	sess.mu.Lock()
	defer sess.mu.Unlock()

	if requiredSessionID != "" && sess.sessionID != requiredSessionID {
		return fmt.Errorf("%w: terminal %s reconnected (expected session %s, current %s)", ErrSessionMismatch, deviceAddr, requiredSessionID, sess.sessionID)
	}

	if sess.transport == "tcp" && sess.tcpConn != nil {
		_ = sess.tcpConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, err := sess.tcpConn.Write(frame)
		return err
	}
	if sess.transport == "udp" && sess.udpAddr != nil && udpConn != nil {
		if now.Sub(sess.updatedAt) > s.cfg.UDPSessionTTL {
			return fmt.Errorf("%w: UDP session expired for terminal %s", ErrSessionMismatch, deviceAddr)
		}
		_ = udpConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, err := udpConn.WriteToUDP(frame, sess.udpAddr)
		return err
	}
	return fmt.Errorf("%w: transport disconnected for terminal %s", ErrSessionMismatch, deviceAddr)
}

// SendToDevice writes to the currently active session of deviceAddr.
func (s *Server) SendToDevice(deviceAddr string, frame []byte) error {
	return s.SendToDeviceSession(deviceAddr, "", frame)
}

// GetUDPStats returns UDP duplicate/out-of-order statistics for deviceAddr.
func (s *Server) GetUDPStats(deviceAddr string) UDPDeviceStats {
	deviceAddr = protocol.NormalizeDeviceAddr(deviceAddr)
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

		connSessionID := fmt.Sprintf("tcp-%d-%s", s.sessionSeq.Add(1), remoteStr)
		s.wg.Add(1)
		go s.handleTCPConn(ctx, conn, remoteStr, connSessionID)
	}
}

func (s *Server) handleTCPConn(ctx context.Context, conn net.Conn, remoteStr string, connSessionID string) {
	defer s.wg.Done()
	var boundDevices []string
	defer func() {
		_ = conn.Close()
		s.cfg.Guard.ClearPeer("tcp:" + remoteStr)
		var brokenDevices []string
		s.mu.Lock()
		delete(s.tcpConns, conn)
		for _, dev := range boundDevices {
			if sess, ok := s.sessions[dev]; ok && sess.sessionID == connSessionID {
				delete(s.sessions, dev)
				brokenDevices = append(brokenDevices, dev)
			}
		}
		s.mu.Unlock()

		for _, dev := range brokenDevices {
			s.notifySessionBroken(dev, connSessionID)
		}
	}()

	decoder := protocol.NewStreamDecoderWithTimeout(
		s.cfg.Registry,
		remoteStr,
		"tcp",
		s.cfg.LookupDeviceBinding,
		s.cfg.FrameAssemblyTimeout,
	)
	readBuf := make([]byte, 4096)
	lastReadAt := time.Now().UTC()

	pollStep := s.cfg.FrameAssemblyTimeout / 3
	if pollStep < 50*time.Millisecond {
		pollStep = 50 * time.Millisecond
	}
	if pollStep > 200*time.Millisecond {
		pollStep = 200 * time.Millisecond
	}

	dispatchDecoded := func(frames []*protocol.DecodedFrame, anomalies []protocol.FrameAnomalyLog) {
		for _, a := range anomalies {
			s.emitAnomaly(a)
		}
		for _, f := range frames {
			oldSessionID := s.bindTCPSession(f.DeviceAddr, conn, remoteStr, connSessionID)
			if oldSessionID != "" && oldSessionID != connSessionID {
				s.notifySessionBroken(f.DeviceAddr, oldSessionID)
			}
			boundDevices = appendUnique(boundDevices, f.DeviceAddr)
			if s.cfg.OnFrame != nil {
				s.cfg.OnFrame(f, FrameIngressMeta{
					Transport:  "tcp",
					RemoteAddr: remoteStr,
					SessionID:  connSessionID,
				})
			}
		}
	}

	for {
		if ctx.Err() != nil || s.isClosed() {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(pollStep))
		n, err := conn.Read(readBuf)
		now := time.Now().UTC()
		if n > 0 {
			lastReadAt = now
			chunk := readBuf[:n]
			rem, authed := s.cfg.Guard.ConsumeAuthPreface("tcp:"+remoteStr, chunk)
			if !authed {
				s.emitAnomaly(protocol.FrameAnomalyLog{
					OccurredAt: now,
					SourceAddr: remoteStr,
					Transport:  "tcp",
					Reason:     protocol.AnomalyAuthRejected,
					RawHex:     protocol.FormatHexSpaced(chunk),
					Detail:     "missing or invalid registration token on TCP connection",
				})
				return
			}
			if len(rem) > 0 {
				frames, anomalies := decoder.PushAt(rem, now)
				dispatchDecoded(frames, anomalies)
			}
		}
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				// 1) Sweep any partial frame exceeding FrameAssemblyTimeout and recover trailing good frames
				if decoder.BufferedLen() > 0 {
					frames, anomalies := decoder.ExpireStale(now)
					dispatchDecoded(frames, anomalies)
				}
				// 2) Close dead idle TCP connections exceeding IdleReadTimeout
				if now.Sub(lastReadAt) >= s.cfg.IdleReadTimeout {
					return
				}
				continue
			}
			if !errors.Is(err, io.EOF) && !s.isClosed() {
				// Normal disconnect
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
		_ = s.udpConn.SetReadDeadline(time.Now().Add(2 * time.Second))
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

			frames, anomalies := protocol.DecodeDatagram(s.cfg.Registry, remoteStr, rem, s.cfg.LookupDeviceBinding)
			for _, a := range anomalies {
				s.emitAnomaly(a)
			}
			for _, f := range frames {
				addrCopy := *remoteAddr
				sessionID, oldSessionID := s.bindUDPSession(f.DeviceAddr, &addrCopy, remoteStr)
				if oldSessionID != "" && oldSessionID != sessionID {
					s.notifySessionBroken(f.DeviceAddr, oldSessionID)
				}
				dup, ooo, stats := s.observeUDPSeq(f.DeviceAddr, f.SeqID)
				if s.cfg.OnFrame != nil {
					s.cfg.OnFrame(f, FrameIngressMeta{
						Transport:        "udp",
						RemoteAddr:       remoteStr,
						SessionID:        sessionID,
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

func (s *Server) bindTCPSession(deviceAddr string, conn net.Conn, remoteStr string, connSessionID string) (oldSessionID string) {
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.sessions[deviceAddr]; ok && prev != nil {
		if prev.sessionID == connSessionID {
			prev.mu.Lock()
			prev.updatedAt = now
			prev.mu.Unlock()
			return ""
		}
		oldSessionID = prev.sessionID
	}
	s.sessions[deviceAddr] = &peerSession{
		sessionID:  connSessionID,
		deviceAddr: deviceAddr,
		transport:  "tcp",
		tcpConn:    conn,
		remoteStr:  remoteStr,
		updatedAt:  now,
	}
	return oldSessionID
}

func (s *Server) bindUDPSession(deviceAddr string, addr *net.UDPAddr, remoteStr string) (sessionID string, oldSessionID string) {
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.sessions[deviceAddr]; ok && prev != nil {
		prev.mu.Lock()
		samePeer := prev.transport == "udp" && prev.remoteStr == remoteStr && now.Sub(prev.updatedAt) <= s.cfg.UDPSessionTTL
		if samePeer {
			prev.updatedAt = now
			sid := prev.sessionID
			prev.mu.Unlock()
			return sid, ""
		}
		oldSessionID = prev.sessionID
		prev.mu.Unlock()
	}
	sessionID = fmt.Sprintf("udp-%d-%s", s.sessionSeq.Add(1), remoteStr)
	s.sessions[deviceAddr] = &peerSession{
		sessionID:  sessionID,
		deviceAddr: deviceAddr,
		transport:  "udp",
		udpAddr:    addr,
		remoteStr:  remoteStr,
		updatedAt:  now,
	}
	return sessionID, oldSessionID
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

func (s *Server) notifySessionBroken(deviceAddr string, brokenSessionID string) {
	if s.cfg.OnSessionBroken != nil && brokenSessionID != "" {
		s.cfg.OnSessionBroken(deviceAddr, brokenSessionID)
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
