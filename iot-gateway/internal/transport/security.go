package transport

import (
	"bytes"
	"container/list"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

const DefaultAllowedCIDRs = "127.0.0.0/8,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,::1/128,fc00::/7"

// SecurityGuard enforces controlled network CIDR allowlisting and optional registration token authentication
// on the binary TCP/UDP :9100 ingress port (V1.2 Section 2.1 & Section 6.2).
type SecurityGuard struct {
	mu          sync.RWMutex
	allowAll    bool
	networks    []*net.IPNet
	cidrStrings []string
	regToken    string
	udpTTL      time.Duration
	udpPeers    map[string]*list.Element
	udpAge      list.List
}

// NewSecurityGuard parses a comma-separated list of CIDRs (or single IPs) plus an optional registration token.
func NewSecurityGuard(cidrsCSV string, regToken string) (*SecurityGuard, error) {
	if strings.TrimSpace(cidrsCSV) == "" {
		cidrsCSV = DefaultAllowedCIDRs
	}
	g := &SecurityGuard{
		regToken: strings.TrimSpace(regToken),
		udpTTL:   45 * time.Second, udpPeers: make(map[string]*list.Element),
	}
	for _, part := range strings.Split(cidrsCSV, ",") {
		item := strings.TrimSpace(part)
		if item == "" {
			continue
		}
		if item == "*" || item == "0.0.0.0/0" || item == "::/0" {
			g.allowAll = true
			g.cidrStrings = append(g.cidrStrings, item)
			continue
		}
		if !strings.Contains(item, "/") {
			ip := net.ParseIP(item)
			if ip == nil {
				return nil, fmt.Errorf("invalid IP in ALLOWED_CIDRS: %q", item)
			}
			if ip.To4() != nil {
				item += "/32"
			} else {
				item += "/128"
			}
		}
		_, ipNet, err := net.ParseCIDR(item)
		if err != nil {
			return nil, fmt.Errorf("invalid CIDR %q: %w", item, err)
		}
		g.networks = append(g.networks, ipNet)
		g.cidrStrings = append(g.cidrStrings, ipNet.String())
	}
	return g, nil
}

// AllowedCIDRs returns the normalized allowlist strings for health/diagnostics.
func (g *SecurityGuard) AllowedCIDRs() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]string, len(g.cidrStrings))
	copy(out, g.cidrStrings)
	return out
}

// RequiresToken returns true when optional registration token enforcement is enabled.
func (g *SecurityGuard) RequiresToken() bool {
	return g != nil && g.regToken != ""
}

// IsAddrAllowed checks whether remoteAddr (host:port or raw IP) belongs to ALLOWED_CIDRS.
func (g *SecurityGuard) IsAddrAllowed(remoteAddr string) bool {
	if g == nil {
		return true
	}
	g.mu.RLock()
	allowAll := g.allowAll
	nets := g.networks
	g.mu.RUnlock()

	if allowAll {
		return true
	}
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if idx := strings.IndexByte(host, '%'); idx >= 0 {
		host = host[:idx]
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		for _, n := range nets {
			if n.Contains(net.ParseIP("127.0.0.1")) || n.Contains(net.ParseIP("::1")) {
				return true
			}
		}
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// TCP authentication is scoped to one connection. Only UDP requires a
// time-bounded LRU, since a datagram endpoint has no close notification.
type udpAuthPeer struct {
	key  string
	seen time.Time
}

const maxUDPPeers = 4096
const authLineLimit = 256

func (g *SecurityGuard) expireLocked(now time.Time) {
	for e := g.udpAge.Front(); e != nil; e = g.udpAge.Front() {
		p := e.Value.(udpAuthPeer)
		if now.Sub(p.seen) <= g.udpTTL && len(g.udpPeers) <= maxUDPPeers {
			return
		}
		delete(g.udpPeers, p.key)
		g.udpAge.Remove(e)
	}
}

func (g *SecurityGuard) ConsumeAuthPreface(peerKey string, chunk []byte) ([]byte, bool) {
	if !g.RequiresToken() {
		return chunk, true
	}
	udp := strings.HasPrefix(peerKey, "udp:")
	if udp {
		g.mu.Lock()
		defer g.mu.Unlock()
		now := time.Now()
		g.expireLocked(now)
		if e := g.udpPeers[peerKey]; e != nil && !bytes.HasPrefix(chunk, []byte("AUTH ")) {
			e.Value = udpAuthPeer{peerKey, now}
			g.udpAge.MoveToBack(e)
			return chunk, true
		}
	}
	end := bytes.IndexByte(chunk, '\n')
	if end < 0 && udp {
		end = len(chunk)
	}
	if end < 5 || end >= authLineLimit || !strings.EqualFold(string(chunk[:5]), "AUTH ") || strings.TrimSpace(string(chunk[5:end])) != g.regToken {
		return nil, false
	}
	if udp {
		if old := g.udpPeers[peerKey]; old != nil {
			g.udpAge.Remove(old)
		}
		now := time.Now()
		g.udpPeers[peerKey] = g.udpAge.PushBack(udpAuthPeer{peerKey, now})
		g.expireLocked(now)
	}
	return chunk[min(len(chunk), end+1):], true
}

func (g *SecurityGuard) ClearPeer(peerKey string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if e := g.udpPeers[peerKey]; e != nil {
		g.udpAge.Remove(e)
		delete(g.udpPeers, peerKey)
	}
}
