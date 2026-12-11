package transport

import (
	"bytes"
	"fmt"
	"net"
	"strings"
	"sync"
)

const DefaultAllowedCIDRs = "127.0.0.0/8,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,::1/128,fc00::/7"

// SecurityGuard enforces controlled network CIDR allowlisting and optional registration token authentication
// on the binary TCP/UDP :9100 ingress port (V1.2 Section 2.1 & Section 6.2).
type SecurityGuard struct {
	mu           sync.RWMutex
	allowAll     bool
	networks     []*net.IPNet
	cidrStrings  []string
	regToken     string
	authedPeers  map[string]bool
}

// NewSecurityGuard parses a comma-separated list of CIDRs (or single IPs) plus an optional registration token.
func NewSecurityGuard(cidrsCSV string, regToken string) (*SecurityGuard, error) {
	if strings.TrimSpace(cidrsCSV) == "" {
		cidrsCSV = DefaultAllowedCIDRs
	}
	g := &SecurityGuard{
		regToken:    strings.TrimSpace(regToken),
		authedPeers: make(map[string]bool),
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
	return g.regToken != ""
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

// ConsumeAuthPreface checks and strips an optional "AUTH <token>\n" handshake prefix from chunk.
// Returns (remainingBytes, authorized).
func (g *SecurityGuard) ConsumeAuthPreface(peerKey string, chunk []byte) ([]byte, bool) {
	if g == nil || g.regToken == "" {
		return chunk, true
	}
	g.mu.RLock()
	already := g.authedPeers[peerKey]
	g.mu.RUnlock()
	if already {
		return chunk, true
	}

	const prefix = "AUTH "
	if len(chunk) >= len(prefix) && strings.EqualFold(string(chunk[:len(prefix)]), prefix) {
		nl := bytes.IndexByte(chunk, '\n')
		end := len(chunk)
		rem := []byte(nil)
		if nl >= 0 {
			end = nl
			rem = chunk[nl+1:]
		}
		candidate := strings.TrimSpace(string(chunk[len(prefix):end]))
		if candidate == g.regToken {
			g.mu.Lock()
			g.authedPeers[peerKey] = true
			g.mu.Unlock()
			return rem, true
		}
		return nil, false
	}
	return nil, false
}

// ClearPeer forgets auth state when a TCP connection closes.
func (g *SecurityGuard) ClearPeer(peerKey string) {
	if g == nil || g.regToken == "" {
		return
	}
	g.mu.Lock()
	delete(g.authedPeers, peerKey)
	g.mu.Unlock()
}
