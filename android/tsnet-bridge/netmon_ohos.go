//go:build ohos && !android

package main

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ohosDNSMu       sync.RWMutex
	ohosDNSServers  []string
	ohosDNSAttempt  atomic.Uint64
	ohosFallbackDNS = []string{
		"223.5.5.5:53",
		"119.29.29.29:53",
		"8.8.8.8:53",
		"1.1.1.1:53",
	}
)

func init() {
	// HarmonyOS NEXT app sandboxes typically lack /etc/resolv.conf, which causes Go's
	// pure resolver on GOOS=linux to fall back to 127.0.0.1:53 and fail all lookups.
	// Use PreferGo with system DNS servers injected via tsnet_update_interfaces plus
	// resilient public DNS fallbacks.
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialOhosDNS(ctx, network)
		},
	}
}

func normalizeDNSServer(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if host, port, err := net.SplitHostPort(s); err == nil {
		ip := net.ParseIP(strings.Trim(host, "[]"))
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
			return ""
		}
		if port == "" {
			port = "53"
		}
		return net.JoinHostPort(ip.String(), port)
	}
	ip := net.ParseIP(strings.Trim(s, "[]"))
	if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
		return ""
	}
	return net.JoinHostPort(ip.String(), "53")
}

func updateSystemDNS(servers []string) {
	seen := make(map[string]struct{}, len(servers))
	clean := make([]string, 0, len(servers))
	for _, raw := range servers {
		norm := normalizeDNSServer(raw)
		if norm == "" {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		clean = append(clean, norm)
	}
	ohosDNSMu.Lock()
	ohosDNSServers = clean
	ohosDNSMu.Unlock()
	if len(clean) > 0 {
		appendDiagLog("dns", fmt.Sprintf("ohos system DNS updated: %v", clean))
	}
}

func getOhosDNSCandidates() []string {
	ohosDNSMu.RLock()
	sys := make([]string, len(ohosDNSServers))
	copy(sys, ohosDNSServers)
	ohosDNSMu.RUnlock()

	seen := make(map[string]struct{}, len(sys)+len(ohosFallbackDNS))
	out := make([]string, 0, len(sys)+len(ohosFallbackDNS))
	for _, s := range sys {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, s := range ohosFallbackDNS {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

func dialOhosDNS(ctx context.Context, network string) (net.Conn, error) {
	if network == "" {
		network = "udp"
	}
	candidates := getOhosDNSCandidates()
	if len(candidates) == 0 {
		return nil, fmt.Errorf("no DNS servers available")
	}
	// Rotate starting candidate across resolver retries because UDP DialContext
	// succeeds immediately even for an unreachable nameserver.
	start := int((ohosDNSAttempt.Add(1) - 1) % uint64(len(candidates)))
	d := &net.Dialer{Timeout: 3 * time.Second}
	var lastErr error
	for i := 0; i < len(candidates); i++ {
		srv := candidates[(start+i)%len(candidates)]
		conn, err := d.DialContext(ctx, network, srv)
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no DNS servers available")
	}
	return nil, lastErr
}

// netmon.UpdateLastKnownDefaultRouteInterface is only defined on GOOS=android.
// On GOOS=linux (-tags ohos), tsnet reads interfaces from RegisterInterfaceGetter.
func updateDefaultRouteInterface(_ string) {}
