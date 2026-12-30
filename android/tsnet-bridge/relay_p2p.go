package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/kegechen/iflyterm/p2p"
	"github.com/quic-go/quic-go"
)

const (
	relayProxyUpstreamHost = "tailterm.relay.local"
	p2pMaxLANCandidates    = 4
	p2pPingMaxBodyBytes    = 1024
	p2pHeavyTransferBytes  = 64 * 1024
)

var (
	errP2PStreamUnavailable = errors.New("p2p stream unavailable")
	errRelaySwitchedToP2P   = errors.New("relay switched to active p2p")
)

type idleConnCloser interface {
	CloseIdleConnections()
}

// relayP2PRoundTripper isolates Relay and P2P HTTP/1.1 Keep-Alive connection pools.
// Once P2P is promoted, all new HTTP requests route strictly to p2pTr so idle Keep-Alive
// connections on the draining Relay session can never hijack new requests.
type relayP2PRoundTripper struct {
	mgr     *relayTunnelManager
	relayTr *http.Transport
	p2pTr   *http.Transport
}

func newRelayP2PTransport(mgr *relayTunnelManager) *relayP2PRoundTripper {
	relayTr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return mgr.OpenRelayStream(ctx)
		},
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	p2pTr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return mgr.OpenP2PStream(ctx)
		},
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	mgr.attachHTTPTransports(relayTr, p2pTr)
	return &relayP2PRoundTripper{
		mgr:     mgr,
		relayTr: relayTr,
		p2pTr:   p2pTr,
	}
}

// deferCloseBody temporarily suppresses Close() during the first transport's RoundTrip
// so an unconsumed one-shot request body (GetBody == nil, e.g. ReverseProxy POST) can
// still be sent intact over the fallback transport when DialContext returns a failover sentinel.
type deferCloseBody struct {
	orig           io.ReadCloser
	mu             sync.Mutex
	readCalled     bool
	suppressClose  bool
	closeRequested bool
	closeOnce      sync.Once
	closeErr       error
}

func newDeferCloseBody(orig io.ReadCloser) *deferCloseBody {
	return &deferCloseBody{
		orig:          orig,
		suppressClose: true,
	}
}

func (b *deferCloseBody) closeOrig() error {
	b.closeOnce.Do(func() {
		b.closeErr = b.orig.Close()
	})
	return b.closeErr
}

func (b *deferCloseBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	b.readCalled = true
	b.mu.Unlock()
	return b.orig.Read(p)
}

func (b *deferCloseBody) Close() error {
	b.mu.Lock()
	if b.suppressClose {
		b.closeRequested = true
		b.mu.Unlock()
		return nil
	}
	b.mu.Unlock()
	return b.closeOrig()
}

func (b *deferCloseBody) wasRead() bool {
	b.mu.Lock()
	r := b.readCalled
	b.mu.Unlock()
	return r
}

func (b *deferCloseBody) release() {
	b.mu.Lock()
	b.suppressClose = false
	shouldClose := b.closeRequested
	b.mu.Unlock()
	if shouldClose {
		_ = b.closeOrig()
	}
}

func roundTripWithFailover(firstTr, secondTr http.RoundTripper, retryErr error, req *http.Request) (*http.Response, error) {
	firstReq := req
	var guarded *deferCloseBody
	if req.Body != nil && req.Body != http.NoBody {
		guarded = newDeferCloseBody(req.Body)
		clone := req.Clone(req.Context())
		clone.Body = guarded
		firstReq = clone
	}

	resp, err := firstTr.RoundTrip(firstReq)
	if err != nil && errors.Is(err, retryErr) && req.Context().Err() == nil && (guarded == nil || !guarded.wasRead()) {
		secondReq := req
		if guarded != nil {
			clone := req.Clone(req.Context())
			clone.Body = guarded.orig
			secondReq = clone
		}
		return secondTr.RoundTrip(secondReq)
	}

	if guarded != nil {
		guarded.release()
	}
	return resp, err
}

func (rt *relayP2PRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if rt.mgr.hasActiveP2P() {
		return roundTripWithFailover(rt.p2pTr, rt.relayTr, errP2PStreamUnavailable, req)
	}
	return roundTripWithFailover(rt.relayTr, rt.p2pTr, errRelaySwitchedToP2P, req)
}

func (rt *relayP2PRoundTripper) CloseIdleConnections() {
	rt.relayTr.CloseIdleConnections()
	rt.p2pTr.CloseIdleConnections()
}

func (m *relayTunnelManager) attachHTTPTransports(relayTr, p2pTr *http.Transport) {
	m.mu.Lock()
	m.relayHTTPTr = relayTr
	m.p2pHTTPTr = p2pTr
	m.mu.Unlock()
}

func (m *relayTunnelManager) closeRelayIdleConnections() {
	m.mu.Lock()
	rtr := m.relayHTTPTr
	legacy := m.transport
	m.mu.Unlock()
	if rtr != nil {
		rtr.CloseIdleConnections()
	} else if legacy != nil {
		legacy.CloseIdleConnections()
	}
}

func (m *relayTunnelManager) closeP2PIdleConnections() {
	m.mu.Lock()
	ptr := m.p2pHTTPTr
	legacy := m.transport
	m.mu.Unlock()
	if ptr != nil {
		ptr.CloseIdleConnections()
	} else if legacy != nil {
		legacy.CloseIdleConnections()
	}
}

func (m *relayTunnelManager) closeAllIdleConnections() {
	m.mu.Lock()
	rtr := m.relayHTTPTr
	ptr := m.p2pHTTPTr
	legacy := m.transport
	m.mu.Unlock()
	if rtr != nil {
		rtr.CloseIdleConnections()
	}
	if ptr != nil {
		ptr.CloseIdleConnections()
	}
	if legacy != nil && legacy != rtr && legacy != ptr {
		legacy.CloseIdleConnections()
	}
}

// OpenP2PStream opens a stream strictly over the active QUIC P2P session for the
// isolated P2P HTTP transport pool. Never returns a Relay stream.
func (m *relayTunnelManager) OpenP2PStream(ctx context.Context) (net.Conn, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errors.New("relay tunnel stopped")
	}
	qConn := m.p2pConn
	m.mu.Unlock()
	if qConn == nil || qConn.Context().Err() != nil {
		return nil, errP2PStreamUnavailable
	}

	waitDeadline := time.Now().Add(6 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(waitDeadline) {
		waitDeadline = dl
	}
	openCtx, openCancel := context.WithDeadline(ctx, waitDeadline)
	stream, err := qConn.OpenStreamSync(openCtx)
	openCancel()
	if err == nil {
		return p2p.NewQUICStreamConn(qConn, stream), nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	m.handleP2PDisconnected(qConn, "open_stream_error", true)
	return nil, errP2PStreamUnavailable
}

// OpenRelayStream opens a stream strictly over the Relay yamux session for the
// isolated Relay HTTP transport pool. Never returns a QUIC stream.
func (m *relayTunnelManager) OpenRelayStream(ctx context.Context) (net.Conn, error) {
	waitDeadline := time.Now().Add(6 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(waitDeadline) {
		waitDeadline = dl
	}

	pokedOnce := false
	var waitFromAttempt uint64

	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, errors.New("relay tunnel stopped")
		}
		if m.hasActiveP2PLocked() {
			m.mu.Unlock()
			return nil, errRelaySwitchedToP2P
		}
		if m.sess != nil && !m.sess.IsClosed() {
			s := m.sess
			tracker := m.relayStreamTracker
			m.mu.Unlock()
			stream, err := s.OpenStream()
			if err == nil {
				return tracker.Wrap(stream), nil
			}
			m.dropSession(s)
			if pokedOnce || time.Now().After(waitDeadline) || ctx.Err() != nil {
				return nil, err
			}
			m.mu.Lock()
			waitFromAttempt = m.attemptSeq
			m.signalPokeLocked(false)
			m.mu.Unlock()
			pokedOnce = true
			continue
		}
		if m.lastState == "revoked" || m.lastState == "token_expired" || m.lastState == "not_bound" || m.lastState == "unbound" {
			errMsg := m.terminalErr
			if errMsg == "" {
				switch m.lastState {
				case "token_expired":
					errMsg = "官方中转通行证已过期，请刷新或重新登录"
				case "not_bound", "unbound":
					errMsg = "该主机当前未绑定到您的中转账号，请在电脑端重新配对"
				default:
					errMsg = "此设备已被电脑吊销，请重新配对"
				}
			}
			m.mu.Unlock()
			return nil, errors.New(errMsg)
		}
		if !m.connecting && (m.lastState == "pc_offline" || m.lastState == "error") {
			recentlyFailed := m.attemptSeq > 0 && !m.lastAttemptAt.IsZero() && time.Since(m.lastAttemptAt) < 3*time.Second
			if (pokedOnce && m.attemptSeq > waitFromAttempt) || (!pokedOnce && recentlyFailed) {
				errMsg := m.lastErr
				if errMsg == "" {
					if m.lastState == "pc_offline" {
						errMsg = "中转已连接，但目标电脑当前离线"
					} else {
						errMsg = "中转连接异常"
					}
				}
				m.mu.Unlock()
				return nil, errors.New(errMsg)
			}
		}
		if !pokedOnce {
			waitFromAttempt = m.attemptSeq
			pokedOnce = true
			if !m.connecting {
				m.signalPokeLocked(false)
			}
		}
		ch := m.stateChanged
		m.mu.Unlock()

		rem := time.Until(waitDeadline)
		if rem <= 0 {
			return nil, errors.New("等待中转加密隧道就绪超时")
		}
		timer := time.NewTimer(rem)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
			return nil, errors.New("等待中转加密隧道就绪超时")
		case <-ch:
			timer.Stop()
		}
	}
}

// --- Internal Path & Host Isolation for Local Loopback ReverseProxy ---

// isBlockedInternalProxyPath reports whether rawPath resolves (after slash normalization
// and path.Clean) to the reserved /_iflyterm internal signaling namespace.
func isBlockedInternalProxyPath(rawPath string) bool {
	if rawPath == "" {
		return false
	}
	normalized := strings.ReplaceAll(rawPath, "\\", "/")
	if !strings.HasPrefix(normalized, "/") {
		normalized = "/" + normalized
	}
	cleaned := strings.ToLower(path.Clean(normalized))
	return cleaned == "/_iflyterm" || strings.HasPrefix(cleaned, "/_iflyterm/")
}

// newInternalPathGuardMiddleware blocks any local loopback HTTP request targeting
// /_iflyterm or /_iflyterm/* (including path traversal and encoded variants) with 404.
func newInternalPathGuardMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isBlockedInternalProxyPath(r.URL.Path) {
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		if r.URL.RawPath != "" {
			if isBlockedInternalProxyPath(r.URL.RawPath) {
				w.Header().Set("Cache-Control", "no-store")
				http.NotFound(w, r)
				return
			}
			if unescaped, err := url.PathUnescape(r.URL.RawPath); err == nil && isBlockedInternalProxyPath(unescaped) {
				w.Header().Set("Cache-Control", "no-store")
				http.NotFound(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// newRelayReverseProxy builds the loopback ReverseProxy handler used in RELAY mode.
// It enforces internal path blocking via path.Clean and unconditionally rewrites Host
// so WebView or local processes can never forge Host: p2p-signal.tailterm.internal.
func newRelayReverseProxy(targetHost string, transport http.RoundTripper, errHandler func(http.ResponseWriter, *http.Request, error)) http.Handler {
	if strings.TrimSpace(targetHost) == "" {
		targetHost = relayProxyUpstreamHost
	}
	targetURL := &url.URL{
		Scheme: "http",
		Host:   targetHost,
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(targetURL)
			r.Out.Host = targetHost
			// Only stripped AFTER localAuthMiddleware verified Origin & local_proxy_token.
			r.Out.Header.Del("Origin")
			r.Out.Header.Del("X-Forwarded-Host")
			r.Out.Header.Del(localProxyTokenHeader)
			stripLocalTokenCookie(r.Out.Header)
		},
		Transport:     transport,
		FlushInterval: -1,
		ErrorHandler:  errHandler,
	}
	return newInternalPathGuardMiddleware(rp)
}

// --- Android-safe Interface Snapshot Cache (avoids net.Interfaces() SELinux restriction on Android 11+) ---

type androidIfaceDTO struct {
	Name   string   `json:"name"`
	Index  int      `json:"index"`
	MTU    int      `json:"mtu"`
	Up     bool     `json:"up"`
	Loop   bool     `json:"loop"`
	Active bool     `json:"active"`
	Addrs  []string `json:"addrs"`
	DNS    []string `json:"dns,omitempty"`
}

func isCellularWWANInterface(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	for _, pfx := range []string{"rmnet", "ccmni", "pdp", "wwan", "ril", "seth_lte", "clat", "v4-rmnet"} {
		if strings.HasPrefix(low, pfx) {
			return true
		}
	}
	return false
}

func isFingerprintExcludedVirtualIface(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	for _, pfx := range []string{"tun", "tailscale", "utun", "wg", "ppp", "dummy", "ipsec"} {
		if strings.HasPrefix(low, pfx) {
			return true
		}
	}
	return false
}

func isCarrierCGNATIPv4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	return v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
}

func parseDTOAddrIP(raw string) net.IP {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if ip, _, err := net.ParseCIDR(s); err == nil {
		return ip
	}
	return net.ParseIP(s)
}

// extractAndroidNetworkState separates physical LAN IPv4 addresses (strictly excluding
// virtual tunnels and cellular WWAN adapters such as rmnet/ccmni/pdp/wwan/ril/seth_lte/clat/v4-rmnet)
// from the broader network topology fingerprint (which includes defaultIf, physical/cellular IPv4
// including carrier CGNAT 100.64/10, and global unicast IPv6 so 4G A <-> 4G B switches are detected).
func extractAndroidNetworkState(dtos []androidIfaceDTO, defaultIf string) ([]p2p.InterfaceAddr, string) {
	lanAddrs := make([]p2p.InterfaceAddr, 0, len(dtos))
	fpEntries := make([]string, 0, len(dtos)*2)
	fpSeen := make(map[string]struct{}, len(dtos)*2)

	resolvedDefault := strings.TrimSpace(defaultIf)
	fallbackDefault := ""
	for _, d := range dtos {
		if !d.Up || d.Loop || isFingerprintExcludedVirtualIface(d.Name) {
			continue
		}
		isWWAN := isCellularWWANInterface(d.Name)
		lowName := strings.ToLower(strings.TrimSpace(d.Name))
		hasValidIP := false
		for _, a := range d.Addrs {
			ip := parseDTOAddrIP(a)
			if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
				continue
			}
			if v4 := ip.To4(); v4 != nil {
				ipStr := v4.String()
				hasValidIP = true
				entry := lowName + "=" + ipStr
				if _, dup := fpSeen[entry]; !dup {
					fpSeen[entry] = struct{}{}
					fpEntries = append(fpEntries, entry)
				}
				// LAN candidates strictly exclude carrier CGNAT and cellular WWAN adapters
				// (even if the carrier assigns RFC1918 10.x.x.x on rmnet0).
				if !isWWAN && !isCarrierCGNATIPv4(v4) && !p2p.IsVirtualOrNonLANInterfaceName(d.Name) {
					lanAddrs = append(lanAddrs, p2p.InterfaceAddr{Name: d.Name, IP: ipStr})
				}
			} else if ip.IsGlobalUnicast() {
				hasValidIP = true
				entry := lowName + "=" + ip.String()
				if _, dup := fpSeen[entry]; !dup {
					fpSeen[entry] = struct{}{}
					fpEntries = append(fpEntries, entry)
				}
			}
		}
		if hasValidIP {
			if d.Active && resolvedDefault == "" {
				resolvedDefault = d.Name
			}
			if fallbackDefault == "" {
				fallbackDefault = d.Name
			}
		}
	}
	if resolvedDefault == "" {
		resolvedDefault = fallbackDefault
	}
	if len(fpEntries) == 0 && resolvedDefault == "" {
		return lanAddrs, ""
	}
	sort.Strings(fpEntries)
	return lanAddrs, "def=" + strings.ToLower(resolvedDefault) + "|" + strings.Join(fpEntries, ",")
}

var (
	lanIfaceMu          sync.RWMutex
	lanIfaceInitialized bool
	lanIfaceSnapshot    []p2p.InterfaceAddr
	lanIfaceFingerprint string
)

func computeInterfaceFingerprint(addrs []p2p.InterfaceAddr) string {
	if len(addrs) == 0 {
		return ""
	}
	parts := make([]string, 0, len(addrs))
	for _, a := range addrs {
		ip := strings.TrimSpace(a.IP)
		if ip == "" {
			continue
		}
		parts = append(parts, strings.ToLower(strings.TrimSpace(a.Name))+"="+ip)
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

func filterNonCellularLANAddrs(addrs []p2p.InterfaceAddr) []p2p.InterfaceAddr {
	if len(addrs) == 0 {
		return nil
	}
	out := make([]p2p.InterfaceAddr, 0, len(addrs))
	for _, a := range addrs {
		if isCellularWWANInterface(a.Name) || isFingerprintExcludedVirtualIface(a.Name) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// setCachedNetworkState updates both the physical LAN IPv4 candidate snapshot and the
// decoupled network topology fingerprint (supporting 4G A <-> 4G B change detection).
// Returns true if the network fingerprint changed compared to the previous snapshot.
func setCachedNetworkState(lanAddrs []p2p.InterfaceAddr, netFP string) bool {
	filteredLAN := filterNonCellularLANAddrs(lanAddrs)
	fp := strings.TrimSpace(netFP)

	lanIfaceMu.Lock()
	changed := !lanIfaceInitialized || lanIfaceFingerprint != fp
	lanIfaceInitialized = true
	lanIfaceSnapshot = filteredLAN
	lanIfaceFingerprint = fp
	lanIfaceMu.Unlock()
	return changed
}

// setCachedLANInterfaces updates the Android-injected physical interface IPv4 snapshot
// and derives the fingerprint from the supplied addresses (kept for backward compatibility).
func setCachedLANInterfaces(addrs []p2p.InterfaceAddr) bool {
	return setCachedNetworkState(addrs, computeInterfaceFingerprint(addrs))
}

// resetCachedLANInterfaces resets the Android interface cache to uninitialized state (tests only).
func resetCachedLANInterfaces() {
	lanIfaceMu.Lock()
	lanIfaceInitialized = false
	lanIfaceSnapshot = nil
	lanIfaceFingerprint = ""
	lanIfaceMu.Unlock()
}

func currentLANInterfaceFingerprint() string {
	lanIfaceMu.RLock()
	init := lanIfaceInitialized
	fp := lanIfaceFingerprint
	lanIfaceMu.RUnlock()
	if init {
		return fp
	}
	cands := p2p.CollectLocalLANCandidates(1, p2pMaxLANCandidates)
	if len(cands) == 0 {
		return ""
	}
	ips := make([]string, 0, len(cands))
	for _, c := range cands {
		ips = append(ips, c.IP)
	}
	sort.Strings(ips)
	return "sys:" + strings.Join(ips, ",")
}

func collectAndroidAwareLANCandidates(port int, maxCount int) ([]p2p.Candidate, string) {
	if maxCount <= 0 {
		maxCount = p2pMaxLANCandidates
	}
	lanIfaceMu.RLock()
	init := lanIfaceInitialized
	snap := make([]p2p.InterfaceAddr, len(lanIfaceSnapshot))
	copy(snap, lanIfaceSnapshot)
	fp := lanIfaceFingerprint
	lanIfaceMu.RUnlock()

	if init {
		return p2p.BuildLANCandidates(snap, port, maxCount), fp
	}
	// Desktop / unit-test fallback when Android ConnectivityManager has not pushed ifaceCache.
	cands := p2p.CollectLocalLANCandidates(port, maxCount)
	ips := make([]string, 0, len(cands))
	for _, c := range cands {
		ips = append(ips, c.IP)
	}
	sort.Strings(ips)
	return cands, "sys:" + strings.Join(ips, ",")
}

// --- P2P Timings & Mode Helpers ---

type p2pTimings struct {
	UpgradeDelay           time.Duration
	NegotiateTimeout       time.Duration
	PunchTimeout           time.Duration
	QUICDialTimeout        time.Duration
	PingTimeout            time.Duration
	QuickProbeTimeout      time.Duration
	DrainCheckInterval     time.Duration
	DrainZeroGrace         time.Duration
	DrainStableBeforeCut   time.Duration
	DrainIdleCutThreshold  time.Duration
	DrainLongStreamCap     time.Duration
	DrainActiveTransferCap time.Duration
	DrainBulkIdleWindow    time.Duration
	ShortLivedThreshold    time.Duration
	ShortLivedBackoffs     []time.Duration
	RetryBaseBackoff       time.Duration
	RetryMaxBackoff        time.Duration
	BackgroundGracePeriod  time.Duration
}

func defaultP2PTimings() p2pTimings {
	return p2pTimings{
		UpgradeDelay:           50 * time.Millisecond,
		NegotiateTimeout:       8 * time.Second,
		PunchTimeout:           5 * time.Second,
		QUICDialTimeout:        5 * time.Second,
		PingTimeout:            3 * time.Second,
		QuickProbeTimeout:      1500 * time.Millisecond,
		DrainCheckInterval:     250 * time.Millisecond,
		DrainZeroGrace:         3 * time.Second,
		DrainStableBeforeCut:   10 * time.Second,
		DrainIdleCutThreshold:  5 * time.Second,
		DrainLongStreamCap:     30 * time.Second,
		DrainActiveTransferCap: 60 * time.Second,
		DrainBulkIdleWindow:    2 * time.Second,
		ShortLivedThreshold:    15 * time.Second,
		ShortLivedBackoffs: []time.Duration{
			30 * time.Second,
			60 * time.Second,
			120 * time.Second,
		},
		RetryBaseBackoff:      30 * time.Second,
		RetryMaxBackoff:       120 * time.Second,
		BackgroundGracePeriod: 60 * time.Second,
	}
}

var (
	p2pPolicyMu          sync.RWMutex
	defaultP2PPolicyMode p2p.Mode
	defaultP2PSTUNList   []string
	defaultAppForeground = true
	defaultAppBGSince    time.Time
)

// setDefaultP2PPolicy updates the process-wide default P2P mode and optional STUN server
// override used by newly started relay managers.
func setDefaultP2PPolicy(mode p2p.Mode, stunServers []string) {
	p2pPolicyMu.Lock()
	if mode.Valid() {
		defaultP2PPolicyMode = mode
	}
	if len(stunServers) > 0 {
		defaultP2PSTUNList = p2p.MergeSTUNServers(stunServers)
	} else if stunServers != nil {
		defaultP2PSTUNList = nil
	}
	p2pPolicyMu.Unlock()
}

// applyP2PModeString validates a case-insensitive P2P mode string ("auto"/"lan_only"/"off")
// and persists it as the process-wide default policy.
func applyP2PModeString(raw string) (p2p.Mode, bool) {
	parsed, ok := p2p.ParseMode(raw)
	if !ok {
		return "", false
	}
	setDefaultP2PPolicy(parsed, nil)
	return parsed, true
}

func setDefaultForeground(fg bool) {
	p2pPolicyMu.Lock()
	if fg {
		defaultAppForeground = true
		defaultAppBGSince = time.Time{}
	} else if defaultAppForeground {
		defaultAppForeground = false
		defaultAppBGSince = time.Now()
	}
	p2pPolicyMu.Unlock()
}

func getDefaultForeground() (bool, time.Time) {
	p2pPolicyMu.RLock()
	fg := defaultAppForeground
	bgSince := defaultAppBGSince
	p2pPolicyMu.RUnlock()
	return fg, bgSince
}

func resetDefaultP2PPolicyForTest() {
	p2pPolicyMu.Lock()
	defaultP2PPolicyMode = ""
	defaultP2PSTUNList = nil
	defaultAppForeground = true
	defaultAppBGSince = time.Time{}
	p2pPolicyMu.Unlock()
}

func resolveP2PMode(cfgMode p2p.Mode) p2p.Mode {
	if cfgMode.Valid() {
		return cfgMode
	}
	p2pPolicyMu.RLock()
	policyMode := defaultP2PPolicyMode
	p2pPolicyMu.RUnlock()
	if policyMode.Valid() {
		return policyMode
	}
	if envMode := strings.TrimSpace(os.Getenv("IFLYTERM_P2P_MODE")); envMode != "" {
		if parsed, ok := p2p.ParseMode(envMode); ok {
			return parsed
		}
	}
	// Phase 2 default: auto (LAN priority + public STUN WAN P2P).
	return p2p.ModeAuto
}

func resolveSTUNServers(cfgServers []string) []string {
	if len(cfgServers) > 0 {
		if filtered := p2p.MergeSTUNServers(cfgServers); len(filtered) > 0 {
			return filtered
		}
	}
	p2pPolicyMu.RLock()
	policyServers := append([]string(nil), defaultP2PSTUNList...)
	p2pPolicyMu.RUnlock()
	if len(policyServers) > 0 {
		return policyServers
	}
	if envRaw := strings.TrimSpace(os.Getenv("IFLYTERM_P2P_STUN_SERVERS")); envRaw != "" {
		if parsed := p2p.ParseSTUNServers(envRaw); len(parsed) > 0 {
			return parsed
		}
	}
	return append([]string(nil), p2p.DefaultSTUNServers...)
}

// P2PMode returns the currently configured P2P mode of the manager.
func (m *relayTunnelManager) P2PMode() p2p.Mode {
	m.mu.Lock()
	mode := m.p2pMode
	m.mu.Unlock()
	return mode
}

// SetP2PMode updates the P2P policy on a running relayTunnelManager, updates
// statusSnapshot.p2p_mode, and immediately drops incompatible P2P links.
func (m *relayTunnelManager) SetP2PMode(mode p2p.Mode) {
	if !mode.Valid() {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	prev := m.p2pMode
	m.p2pMode = mode
	if mode == p2p.ModeOff {
		m.cancelP2PUpgradeLocked()
		qConn := m.p2pConn
		m.mu.Unlock()
		m.notifyStatus(func(s *statusSnapshot) {
			s.P2PMode = string(mode)
		})
		if qConn != nil {
			m.handleP2PDisconnected(qConn, "p2p_disabled", false)
		}
		return
	}
	if prev != mode {
		m.resetP2PBackoffOnNetworkChangeLocked()
	}
	var dropWANConn *quic.Conn
	if mode == p2p.ModeLANOnly && m.hasActiveP2PLocked() && m.p2pPath != p2p.TransportLANP2P {
		dropWANConn = m.p2pConn
	}
	sess := m.sess
	tracker := m.relayStreamTracker
	epoch := m.sessionEpoch
	hasSess := sess != nil && !sess.IsClosed()
	hasP2P := m.hasActiveP2PLocked() && dropWANConn == nil
	m.mu.Unlock()

	m.notifyStatus(func(s *statusSnapshot) {
		s.P2PMode = string(mode)
	})
	if dropWANConn != nil {
		m.handleP2PDisconnected(dropWANConn, "p2p_mode_lan_only", false)
	}
	if hasSess && !hasP2P {
		m.scheduleP2PUpgrade(sess, tracker, epoch)
	}
}

// SetForeground notifies the manager of Android foreground/background transitions.
// Entering background arms a BackgroundGracePeriod timer (default 60s); once expired
// (deep background), active P2P probing and backoff wakeups pause to save battery
// while already-established P2P connections remain untouched until natural idle timeout.
// Returning to foreground immediately cancels the timer and resumes P2P upgrade if eligible.
func (m *relayTunnelManager) SetForeground(fg bool) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	if fg {
		wasDeepBG := m.p2pInDeepBackground
		m.p2pForeground = true
		m.p2pBGSince = time.Time{}
		m.p2pInDeepBackground = false
		m.p2pBGTimerGen++
		if m.p2pBGTimer != nil {
			m.p2pBGTimer.Stop()
			m.p2pBGTimer = nil
		}
		sess := m.sess
		tracker := m.relayStreamTracker
		epoch := m.sessionEpoch
		canResume := sess != nil && !sess.IsClosed() &&
			!m.hasActiveP2PLocked() &&
			m.p2pMode != p2p.ModeOff &&
			!m.p2pPCUnsupported
		m.mu.Unlock()

		if canResume {
			if wasDeepBG {
				appendDiagLog("p2p", "resumed foreground from deep background; triggering P2P upgrade")
			}
			m.scheduleP2PUpgrade(sess, tracker, epoch)
		}
		return
	}

	// Entering background: idempotent if already in background so grace timer is not reset.
	if !m.p2pForeground {
		m.mu.Unlock()
		return
	}
	m.p2pForeground = false
	m.p2pBGSince = time.Now()
	grace := m.p2pTiming.BackgroundGracePeriod
	if grace <= 0 {
		m.enterDeepBackgroundLocked()
		m.mu.Unlock()
		appendDiagLog("p2p", "entered deep background immediately; paused active P2P probing")
		return
	}
	m.p2pBGTimerGen++
	gen := m.p2pBGTimerGen
	if m.p2pBGTimer != nil {
		m.p2pBGTimer.Stop()
	}
	m.p2pBGTimer = time.AfterFunc(grace, func() {
		m.onBackgroundGraceExpired(gen)
	})
	m.mu.Unlock()
}

func (m *relayTunnelManager) onBackgroundGraceExpired(gen uint64) {
	m.mu.Lock()
	if m.closed || m.p2pForeground || m.p2pBGTimerGen != gen {
		m.mu.Unlock()
		return
	}
	m.p2pBGTimer = nil
	m.enterDeepBackgroundLocked()
	m.mu.Unlock()
	appendDiagLog("p2p", "background grace expired (deep background); paused active P2P probing")
}

func (m *relayTunnelManager) enterDeepBackgroundLocked() {
	m.p2pInDeepBackground = true
	// Cancel any sleeping backoff timer or in-flight STUN/punch probe;
	// keep already-established active p2pConn untouched for natural idle timeout.
	m.cancelP2PUpgradeLocked()
}

// SyncGlobalPolicy re-reads process-wide default P2P mode and foreground state after
// publishing bridgeRelay and before Start(), closing any race window where tsnet_set_p2p_mode
// or tsnet_set_foreground ran while relay_start was constructing the manager.
func (m *relayTunnelManager) SyncGlobalPolicy() {
	latestMode := resolveP2PMode("")
	latestFG, _ := getDefaultForeground()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	curMode := m.p2pMode
	curFG := m.p2pForeground
	m.mu.Unlock()

	if latestMode.Valid() && latestMode != curMode {
		m.SetP2PMode(latestMode)
	}
	if latestFG != curFG {
		m.SetForeground(latestFG)
	}
}

// SetSTUNServers replaces the manager's STUN server list after validation via MergeSTUNServers.
// Passing an empty slice restores DefaultSTUNServers.
func (m *relayTunnelManager) SetSTUNServers(servers []string) {
	filtered := p2p.MergeSTUNServers(servers)
	if len(filtered) == 0 {
		filtered = append([]string(nil), p2p.DefaultSTUNServers...)
	}
	m.mu.Lock()
	if !m.closed {
		m.p2pSTUNServers = filtered
	}
	m.mu.Unlock()
}

// --- Relay Active Stream Tracker (for Dual-Active Drain & Long-Stream Protection) ---

type relayStreamTracker struct {
	activeCount      atomic.Int64
	lastActiveNano   atomic.Int64
	bytesTransferred atomic.Int64
}

func newRelayStreamTracker() *relayStreamTracker {
	t := &relayStreamTracker{}
	t.lastActiveNano.Store(time.Now().UnixNano())
	return t
}

func (t *relayStreamTracker) Wrap(conn net.Conn) net.Conn {
	if conn == nil || t == nil {
		return conn
	}
	now := time.Now().UnixNano()
	t.activeCount.Add(1)
	t.lastActiveNano.Store(now)
	return &trackedRelayStream{
		Conn:    conn,
		tracker: t,
	}
}

func (t *relayStreamTracker) ActiveCount() int64 {
	if t == nil {
		return 0
	}
	return t.activeCount.Load()
}

func (t *relayStreamTracker) LastActiveAt() time.Time {
	if t == nil {
		return time.Time{}
	}
	ns := t.lastActiveNano.Load()
	if ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

func (t *relayStreamTracker) BytesTransferred() int64 {
	if t == nil {
		return 0
	}
	return t.bytesTransferred.Load()
}

type trackedRelayStream struct {
	net.Conn
	tracker   *relayStreamTracker
	closeOnce sync.Once
}

func (s *trackedRelayStream) Read(p []byte) (int, error) {
	n, err := s.Conn.Read(p)
	if n > 0 {
		s.tracker.lastActiveNano.Store(time.Now().UnixNano())
		s.tracker.bytesTransferred.Add(int64(n))
	}
	return n, err
}

func (s *trackedRelayStream) Write(p []byte) (int, error) {
	n, err := s.Conn.Write(p)
	if n > 0 {
		s.tracker.lastActiveNano.Store(time.Now().UnixNano())
		s.tracker.bytesTransferred.Add(int64(n))
	}
	return n, err
}

func (s *trackedRelayStream) Close() error {
	var err error
	s.closeOnce.Do(func() {
		err = s.Conn.Close()
		s.tracker.activeCount.Add(-1)
	})
	return err
}

// --- One-Shot Stream HTTP Helpers (Negotiate over Relay, Ping over QUIC) ---

type singleConnTransport struct {
	mu   sync.Mutex
	conn net.Conn
	used bool
}

func (s *singleConnTransport) dial(_ context.Context, _, _ string) (net.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.used || s.conn == nil {
		return nil, errors.New("p2p single-stream transport already consumed")
	}
	s.used = true
	return s.conn, nil
}

func doSingleStreamHTTP(ctx context.Context, conn net.Conn, req *http.Request) (*http.Response, error) {
	sct := &singleConnTransport{conn: conn}
	tr := &http.Transport{
		DialContext:       sct.dial,
		DisableKeepAlives: true,
		ForceAttemptHTTP2: false,
	}
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req = req.WithContext(ctx)
	req.Close = true
	req.Header.Del("Origin")
	req.Header.Del("Sec-Fetch-Site")
	resp, err := client.Do(req)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return resp, nil
}

func sendP2PNegotiateOverRelay(ctx context.Context, sess *yamux.Session, payload *p2p.NegotiateRequest, timeout time.Duration) (int, *p2p.NegotiateResponse, error) {
	if sess == nil || sess.IsClosed() {
		return 0, nil, errors.New("relay session closed")
	}
	negCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}

	stream, err := sess.OpenStream()
	if err != nil {
		return 0, nil, err
	}
	if dl, ok := negCtx.Deadline(); ok {
		_ = stream.SetDeadline(dl)
	}

	reqURL := "http://" + p2p.SignalHost + p2p.SignalPath
	req, err := http.NewRequestWithContext(negCtx, http.MethodPost, reqURL, bytes.NewReader(bodyBytes))
	if err != nil {
		_ = stream.Close()
		return 0, nil, err
	}
	req.Host = p2p.SignalHost
	req.Header.Set("Content-Type", "application/json")
	req.Header.Del("Origin")
	req.Header.Del("Sec-Fetch-Site")

	resp, err := doSingleStreamHTTP(negCtx, stream, req)
	if err != nil {
		return 0, nil, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
		_ = resp.Body.Close()
		_ = stream.Close()
	}()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, p2p.MaxNegotiateBodyBytes*2))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return resp.StatusCode, nil, nil
	}
	var parsed p2p.NegotiateResponse
	if len(bytes.TrimSpace(rawBody)) > 0 {
		if jerr := json.Unmarshal(rawBody, &parsed); jerr != nil {
			if resp.StatusCode != http.StatusOK {
				return resp.StatusCode, nil, fmt.Errorf("p2p negotiate status %d", resp.StatusCode)
			}
			return resp.StatusCode, nil, fmt.Errorf("p2p negotiate invalid json: %w", jerr)
		}
	}
	return resp.StatusCode, &parsed, nil
}

// probeQUICPing executes the standardized 1-RTT HTTP/1.1 GET /_iflyterm/p2p/ping
// over a freshly dialed or active QUIC connection and returns the measured RTT in ms (>= 1ms).
func probeQUICPing(ctx context.Context, qConn *quic.Conn, timeout time.Duration) (int64, error) {
	if qConn == nil {
		return 0, errors.New("nil quic connection")
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	stream, err := qConn.OpenStreamSync(probeCtx)
	if err != nil {
		return 0, fmt.Errorf("open quic ping stream: %w", err)
	}
	sc := p2p.NewQUICStreamConn(qConn, stream)
	if dl, ok := probeCtx.Deadline(); ok {
		_ = sc.SetDeadline(dl)
	}

	reqURL := "http://" + p2p.SignalHost + p2p.PingPath
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, reqURL, nil)
	if err != nil {
		_ = sc.Close()
		return 0, err
	}
	req.Host = p2p.SignalHost
	req.Header.Del("Origin")
	req.Header.Del("Sec-Fetch-Site")

	resp, err := doSingleStreamHTTP(probeCtx, sc, req)
	if err != nil {
		return 0, fmt.Errorf("quic ping request: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, p2pPingMaxBodyBytes))
		_ = resp.Body.Close()
		_ = sc.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("quic ping rejected with HTTP %d", resp.StatusCode)
	}
	rttMs := time.Since(start).Milliseconds()
	if rttMs < 1 {
		rttMs = 1
	}
	return rttMs, nil
}

// --- relayTunnelManager P2P Upgrade, Drain, Monitor & Fallback Methods ---

func (m *relayTunnelManager) listenUDP4() (net.PacketConn, error) {
	if m.p2pListenUDPFn != nil {
		return m.p2pListenUDPFn()
	}
	return net.ListenPacket("udp4", "0.0.0.0:0")
}

func (m *relayTunnelManager) collectLANCandidates(port int) ([]p2p.Candidate, string) {
	if m.p2pCollectCandidatesFn != nil {
		cands := p2p.FilterCandidates(m.p2pCollectCandidatesFn(port), p2pMaxLANCandidates)
		return cands, currentLANInterfaceFingerprint()
	}
	return collectAndroidAwareLANCandidates(port, p2pMaxLANCandidates)
}

func (m *relayTunnelManager) hasActiveP2PLocked() bool {
	return m.p2pConn != nil && m.p2pConn.Context().Err() == nil
}

func (m *relayTunnelManager) hasActiveP2P() bool {
	m.mu.Lock()
	ok := m.hasActiveP2PLocked()
	m.mu.Unlock()
	return ok
}

func (m *relayTunnelManager) signalP2PDroppedLocked() {
	select {
	case m.p2pDroppedCh <- struct{}{}:
	default:
	}
}

func (m *relayTunnelManager) drainP2PDroppedLocked() {
	for {
		select {
		case <-m.p2pDroppedCh:
		default:
			return
		}
	}
}

// scheduleP2PUpgrade asynchronously kicks off a background LAN/WAN P2P upgrade for the active Relay session.
func (m *relayTunnelManager) scheduleP2PUpgrade(sess *yamux.Session, tracker *relayStreamTracker, epoch uint64) {
	m.mu.Lock()
	if m.closed || m.p2pMode == p2p.ModeOff || m.p2pInDeepBackground {
		m.mu.Unlock()
		return
	}
	if m.id == nil || !p2p.IsLowerHex(m.cfg.PCFP, 64) {
		m.mu.Unlock()
		return
	}
	if m.p2pPCUnsupported || m.p2pUpgradeActive || m.hasActiveP2PLocked() {
		m.mu.Unlock()
		return
	}
	if m.sess != sess || m.sessionEpoch != epoch || sess == nil || sess.IsClosed() {
		m.mu.Unlock()
		return
	}
	wait := m.p2pTiming.UpgradeDelay
	if !m.p2pBackoffUntil.IsZero() {
		if rem := time.Until(m.p2pBackoffUntil); rem > wait {
			wait = rem
		}
	}
	upCtx, upCancel := context.WithCancel(m.ctx)
	m.p2pUpgradeSeq++
	mySeq := m.p2pUpgradeSeq
	m.p2pUpgradeActive = true
	m.p2pUpgradeCancel = upCancel
	m.mu.Unlock()

	go func() {
		defer func() {
			upCancel()
			m.mu.Lock()
			if m.p2pUpgradeSeq == mySeq {
				m.p2pUpgradeActive = false
				m.p2pUpgradeCancel = nil
			}
			m.mu.Unlock()
		}()

		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-upCtx.Done():
				timer.Stop()
				return
			case <-sess.CloseChan():
				timer.Stop()
				return
			case <-timer.C:
			}
		}

		m.runP2PUpgradeAttempt(upCtx, sess, tracker, epoch)
	}()
}

func (m *relayTunnelManager) recordP2PUpgradeFailureLocked(netFP string) {
	m.p2pFailureCount++
	delay := m.p2pTiming.RetryBaseBackoff
	for i := 1; i < m.p2pFailureCount; i++ {
		delay *= 2
		if delay >= m.p2pTiming.RetryMaxBackoff {
			delay = m.p2pTiming.RetryMaxBackoff
			break
		}
	}
	if delay > m.p2pTiming.RetryMaxBackoff {
		delay = m.p2pTiming.RetryMaxBackoff
	}
	m.p2pBackoffUntil = time.Now().Add(delay)
	m.p2pNetFingerprint = netFP
}

func (m *relayTunnelManager) runP2PUpgradeAttempt(ctx context.Context, sess *yamux.Session, tracker *relayStreamTracker, epoch uint64) {
	m.mu.Lock()
	if m.closed || m.p2pMode == p2p.ModeOff || m.p2pInDeepBackground || m.sess != sess || m.sessionEpoch != epoch || m.p2pPCUnsupported || m.hasActiveP2PLocked() {
		m.mu.Unlock()
		return
	}
	pcFP := m.cfg.PCFP
	id := m.id
	mode := m.p2pMode
	timing := m.p2pTiming
	stunServers := append([]string(nil), m.p2pSTUNServers...)
	stunOpts := m.p2pSTUNOpts
	m.mu.Unlock()

	if id == nil || !p2p.IsLowerHex(pcFP, 64) {
		return
	}

	// In lan_only mode, pre-check local IPv4 LAN candidates before opening a UDP socket
	// so cellular-only sessions incur zero socket allocation and zero STUN packets.
	// In auto mode, cellular-only sessions still open UDP4 to discover reflexive STUN candidates.
	if mode == p2p.ModeLANOnly {
		peekCands, _ := m.collectLANCandidates(1)
		if len(peekCands) == 0 {
			appendDiagLog("p2p", "lan_only mode has no local IPv4 LAN candidates; staying on relay")
			return
		}
	}

	rawPC, err := m.listenUDP4()
	if err != nil {
		appendDiagLog("p2p", fmt.Sprintf("udp4 listen failed: %v", err))
		return
	}
	demux := p2p.NewDemuxPacketConn(rawPC)
	cleanupDemux := true
	defer func() {
		if cleanupDemux {
			_ = demux.Close()
		}
	}()

	localUDP, ok := demux.LocalAddr().(*net.UDPAddr)
	if !ok || localUDP == nil || localUDP.Port <= 0 {
		appendDiagLog("p2p", "udp4 local address unavailable")
		return
	}

	localLANCands, netFP := m.collectLANCandidates(localUDP.Port)
	allLocalCands := make([]p2p.Candidate, 0, len(localLANCands)+1)
	allLocalCands = append(allLocalCands, localLANCands...)

	natType := p2p.NATUnknown
	stunServer := ""
	var localSrflx []p2p.Candidate

	if mode == p2p.ModeAuto {
		if stunOpts.Deadline <= 0 {
			stunOpts.Deadline = p2p.DefaultSTUNDeadline
		}
		if stunOpts.Grace <= 0 {
			stunOpts.Grace = p2p.DefaultSTUNGrace
		}
		if len(stunServers) == 0 {
			stunServers = append([]string(nil), p2p.DefaultSTUNServers...)
		}
		stunRes, stunErr := p2p.RaceSTUN(ctx, demux, stunServers, stunOpts)
		if ctx.Err() != nil {
			return
		}
		if stunErr == nil && stunRes != nil {
			if stunRes.NATType != "" {
				natType = stunRes.NATType
			}
			stunServer = stunRes.Server
			if srflxCand, ok := stunRes.Candidate(50); ok {
				allLocalCands = append(allLocalCands, srflxCand)
				localSrflx = append(localSrflx, srflxCand)
			}
			appendDiagLog("p2p", fmt.Sprintf("STUN race ok nat=%s server=%s elapsed=%dms", natType, stunServer, stunRes.Elapsed.Milliseconds()))
		} else {
			// Fail-open: if STUN fails/times out (e.g. corporate firewall blocks UDP 3478),
			// still proceed with LAN candidates if available.
			appendDiagLog("p2p", fmt.Sprintf("STUN race unavailable (%v); fail-open with %d LAN candidates", stunErr, len(localLANCands)))
		}
	}

	allLocalCands = p2p.FilterCandidates(allLocalCands, p2p.MaxCandidates)
	if len(allLocalCands) == 0 {
		if ctx.Err() == nil {
			appendDiagLog("p2p", "no local LAN or STUN candidates; staying on relay")
			m.mu.Lock()
			if m.sessionEpoch == epoch {
				m.recordP2PUpgradeFailureLocked(netFP)
			}
			m.mu.Unlock()
		}
		return
	}

	attemptIDStr, err := p2p.GenerateAttemptID()
	if err != nil {
		return
	}
	secretStr, err := p2p.GeneratePunchSecret()
	if err != nil {
		return
	}
	attemptID, err := p2p.DecodeAttemptID(attemptIDStr)
	if err != nil {
		return
	}
	secret, err := p2p.DecodePunchSecret(secretStr)
	if err != nil {
		return
	}

	reqMode := mode
	if !reqMode.Valid() || reqMode == p2p.ModeOff {
		reqMode = p2p.ModeAuto
	}
	negReq := &p2p.NegotiateRequest{
		ProtoVer:    p2p.ProtoVersion,
		AttemptID:   attemptIDStr,
		PunchSecret: secretStr,
		ALPN:        p2p.ALPN,
		Mode:        reqMode,
		NATType:     natType,
		Candidates:  allLocalCands,
	}

	statusCode, negResp, err := sendP2PNegotiateOverRelay(ctx, sess, negReq, timing.NegotiateTimeout)
	if err != nil {
		if ctx.Err() == nil {
			appendDiagLog("p2p", fmt.Sprintf("negotiate failed: %v", err))
			m.mu.Lock()
			if m.sessionEpoch == epoch {
				m.recordP2PUpgradeFailureLocked(netFP)
			}
			m.mu.Unlock()
		}
		return
	}
	if statusCode == http.StatusNotFound {
		m.mu.Lock()
		if m.sessionEpoch == epoch {
			m.p2pPCUnsupported = true
			m.p2pNetFingerprint = netFP
		}
		m.mu.Unlock()
		appendDiagLog("p2p", "peer returned 404 on negotiate (legacy PC); staying on relay")
		return
	}
	if statusCode != http.StatusOK || negResp == nil || !negResp.OK {
		errCode := ""
		if negResp != nil {
			errCode = strings.ToLower(strings.TrimSpace(negResp.ErrorCode))
		}
		m.mu.Lock()
		if m.sessionEpoch == epoch {
			if errCode == "busy" || errCode == "rate_limited" {
				m.recordP2PUpgradeFailureLocked(netFP)
			} else {
				// Peer declined P2P (e.g. disabled / symmetric_nat): suppress retries
				// under the current network fingerprint until reconnect or network change.
				m.p2pPCUnsupported = true
				m.p2pNetFingerprint = netFP
			}
		}
		m.mu.Unlock()
		appendDiagLog("p2p", fmt.Sprintf("peer declined negotiate (status=%d code=%s); staying on relay", statusCode, errCode))
		return
	}
	if negResp.ProtoVer != p2p.ProtoVersion || negResp.AttemptID != attemptIDStr || negResp.ALPN != p2p.ALPN {
		appendDiagLog("p2p", "negotiate response metadata mismatch; staying on relay")
		m.mu.Lock()
		if m.sessionEpoch == epoch {
			m.recordP2PUpgradeFailureLocked(netFP)
		}
		m.mu.Unlock()
		return
	}

	peerCands := negResp.Candidates
	if reqMode == p2p.ModeLANOnly {
		lanOnly := make([]p2p.Candidate, 0, len(peerCands))
		for _, c := range peerCands {
			if strings.EqualFold(strings.TrimSpace(c.Type), p2p.CandidateLAN) {
				lanOnly = append(lanOnly, c)
			}
		}
		peerCands = lanOnly
	}
	targets := p2p.TargetsFromCandidates(peerCands)
	if len(targets) == 0 {
		appendDiagLog("p2p", "peer returned no valid candidates; staying on relay")
		m.mu.Lock()
		if m.sessionEpoch == epoch {
			m.recordP2PUpgradeFailureLocked(netFP)
		}
		m.mu.Unlock()
		return
	}

	hasLANTarget := false
	for _, t := range targets {
		if t.IsLAN {
			hasLANTarget = true
			break
		}
	}
	// Short-circuit symmetric <-> symmetric NAT when no LAN candidates exist to avoid
	// wasting battery and 5s punching on an unpunchable cross-NAT path.
	if natType == p2p.NATSymmetric && strings.EqualFold(strings.TrimSpace(negResp.NATType), p2p.NATSymmetric) && !hasLANTarget {
		m.mu.Lock()
		if m.sessionEpoch == epoch {
			m.p2pPCUnsupported = true
			m.p2pNetFingerprint = netFP
		}
		m.mu.Unlock()
		appendDiagLog("p2p", "both peers behind symmetric NAT without LAN targets; short-circuiting to relay until network change")
		return
	}

	sameEgress := negResp.SameEgress || p2p.DetectSameEgress(localSrflx, peerCands)
	if sameEgress {
		appendDiagLog("p2p", fmt.Sprintf("same_egress detected (%d peer targets, preferring LAN via 120ms window)", len(targets)))
	}

	punchWindow := timing.PunchTimeout
	if negResp.PunchWindowMS > 0 {
		peerWin := time.Duration(negResp.PunchWindowMS) * time.Millisecond
		maxWin := time.Duration(p2p.MaxPunchWindowMS) * time.Millisecond
		if peerWin > maxWin {
			peerWin = maxWin
		}
		if peerWin < punchWindow {
			punchWindow = peerWin
		}
	}

	punchSess, err := p2p.NewPunchSession(p2p.PunchConfig{
		Demux:           demux,
		Targets:         targets,
		Secret:          secret,
		AttemptID:       attemptID,
		IsClient:        true,
		LANPreferWindow: p2p.DefaultLANPreferWindow,
	})
	if err != nil {
		appendDiagLog("p2p", fmt.Sprintf("init punch session failed: %v", err))
		return
	}

	punchCtx, punchCancel := context.WithTimeout(ctx, punchWindow)
	punchRes, err := punchSess.Run(punchCtx)
	punchCancel()
	if err != nil || punchRes == nil || punchRes.RemoteAddr == nil {
		if ctx.Err() == nil {
			appendDiagLog("p2p", fmt.Sprintf("punch timeout/failed (%d targets, mode=%s): %v", len(targets), reqMode, err))
			m.mu.Lock()
			if m.sessionEpoch == epoch {
				m.recordP2PUpgradeFailureLocked(netFP)
			}
			m.mu.Unlock()
		}
		return
	}

	tlsCfg, err := p2p.BuildClientTLSConfig(id.Cert, p2p.VerifyPeerSPKI(pcFP))
	if err != nil {
		appendDiagLog("p2p", fmt.Sprintf("build QUIC client TLS config failed: %v", err))
		return
	}

	qTr := &quic.Transport{Conn: demux}
	cleanupTransport := true
	defer func() {
		if cleanupTransport {
			_ = qTr.Close()
		}
	}()

	dialCtx, dialCancel := context.WithTimeout(ctx, timing.QUICDialTimeout)
	qConn, err := qTr.Dial(dialCtx, punchRes.RemoteAddr, tlsCfg, p2p.NewQUICConfig())
	dialCancel()
	if err != nil {
		if ctx.Err() == nil {
			appendDiagLog("p2p", fmt.Sprintf("QUIC mTLS dial failed: %v", err))
			m.mu.Lock()
			if m.sessionEpoch == epoch {
				m.recordP2PUpgradeFailureLocked(netFP)
			}
			m.mu.Unlock()
		}
		return
	}

	cleanupConn := true
	defer func() {
		if cleanupConn {
			_ = qConn.CloseWithError(0, "upgrade aborted")
		}
	}()

	rttMs, err := probeQUICPing(ctx, qConn, timing.PingTimeout)
	if err != nil {
		if ctx.Err() == nil {
			appendDiagLog("p2p", fmt.Sprintf("QUIC 1-RTT ping failed: %v", err))
			m.mu.Lock()
			if m.sessionEpoch == epoch {
				m.recordP2PUpgradeFailureLocked(netFP)
			}
			m.mu.Unlock()
		}
		return
	}

	activePath := p2p.TransportLANP2P
	if !punchRes.IsLAN {
		activePath = p2p.TransportWANP2P
	}

	// Atomically promote P2P as the active transport path.
	drainCtx, drainCancel := context.WithCancel(m.ctx)
	m.mu.Lock()
	if m.closed ||
		m.p2pMode == p2p.ModeOff ||
		(m.p2pMode == p2p.ModeLANOnly && activePath != p2p.TransportLANP2P) ||
		m.sessionEpoch != epoch ||
		m.hasActiveP2PLocked() {
		m.mu.Unlock()
		drainCancel()
		return
	}
	m.p2pConn = qConn
	m.p2pTransport = qTr
	m.p2pDemux = demux
	m.p2pPath = activePath
	m.p2pRTTMs = rttMs
	m.p2pNATType = natType
	m.p2pSTUNServer = stunServer
	m.p2pConnectedAt = time.Now()
	m.p2pNetFingerprint = netFP
	m.p2pFailureCount = 0
	m.p2pDrainCancel = drainCancel
	m.drainP2PDroppedLocked()
	m.broadcastStateLocked()
	m.mu.Unlock()

	// Transfer ownership to relayTunnelManager.
	cleanupConn = false
	cleanupTransport = false
	cleanupDemux = false

	// Close idle Keep-Alive connections ONLY on the old Relay transport pool so new HTTP
	// requests immediately use the isolated P2P transport pool and never reuse Relay streams.
	m.closeRelayIdleConnections()
	m.notifyStatus(func(s *statusSnapshot) {
		s.TransportPath = string(activePath)
		s.P2PRTTMs = rttMs
		s.RTTMs = int(rttMs)
		s.P2PNATType = natType
		s.P2PSTUNServer = stunServer
		if activePath == p2p.TransportLANP2P {
			s.LastLog = fmt.Sprintf("局域网加速直连已启用 (RTT %dms)", rttMs)
		} else {
			s.LastLog = fmt.Sprintf("P2P 加速直连已启用 (RTT %dms)", rttMs)
		}
	})
	appendDiagLog("p2p", fmt.Sprintf("upgraded to %s (rtt=%dms nat=%s stun=%s)", activePath, rttMs, natType, stunServer))

	go m.monitorP2PConn(qConn)
	if sess != nil && !sess.IsClosed() {
		go m.drainRelaySession(drainCtx, sess, tracker, qConn)
	} else {
		drainCancel()
	}
}

func (m *relayTunnelManager) monitorP2PConn(qConn *quic.Conn) {
	select {
	case <-m.ctx.Done():
		return
	case <-qConn.Context().Done():
		m.handleP2PDisconnected(qConn, "quic_closed", true)
	}
}

// drainRelaySession gracefully drains in-flight streams on the old Relay session after
// promoting QUIC P2P, then closes the old Relay bridge to free server relay slots (P2P_ONLY).
//
// Drain policy:
//   - On every tick, close idle Keep-Alive connections on the isolated Relay HTTP transport pool
//     so completed HTTP streams immediately release without touching the P2P transport pool.
//   - No active streams: wait DrainZeroGrace (3s) to confirm QUIC stability, then close Relay.
//   - In-flight long streams (WebSocket / terminal): wait DrainStableBeforeCut (10s), then
//     close Relay once streams have been idle for >= DrainIdleCutThreshold (5s), capped at
//     DrainLongStreamCap (30s).
//   - Sustained bulk transfer (e.g. POST upload without resume): protect up to
//     DrainActiveTransferCap (60s) when bytes transferred after promotion reach >= 64 KiB
//     and the stream has been active within DrainBulkIdleWindow (2s).
func (m *relayTunnelManager) drainRelaySession(drainCtx context.Context, oldSess *yamux.Session, tracker *relayStreamTracker, qConn *quic.Conn) {
	if oldSess == nil {
		return
	}
	m.mu.Lock()
	timing := m.p2pTiming
	m.mu.Unlock()

	checkInterval := timing.DrainCheckInterval
	if checkInterval <= 0 {
		checkInterval = 250 * time.Millisecond
	}
	bulkIdleWindow := timing.DrainBulkIdleWindow
	if bulkIdleWindow <= 0 {
		bulkIdleWindow = 2 * time.Second
	}
	switchedAt := time.Now()
	switchedBytes := tracker.BytesTransferred()
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()

	for {
		select {
		case <-m.ctx.Done():
			return
		case <-drainCtx.Done():
			return
		case <-oldSess.CloseChan():
			return
		case <-qConn.Context().Done():
			// P2P dropped during drain window: keep old Relay alive!
			return
		case <-ticker.C:
			m.mu.Lock()
			stillActive := !m.closed && m.p2pConn == qConn && qConn.Context().Err() == nil && m.sess == oldSess
			m.mu.Unlock()
			if !stillActive {
				return
			}

			// Reclaim any HTTP/1.1 Keep-Alive connections that just finished on the old Relay pool
			// without touching the active P2P transport pool.
			m.closeRelayIdleConnections()

			now := time.Now()
			p2pAge := now.Sub(switchedAt)
			activeStreams := tracker.ActiveCount()
			curBytes := tracker.BytesTransferred()

			if activeStreams <= 0 {
				if p2pAge >= timing.DrainZeroGrace {
					m.releaseDrainedRelaySession(oldSess, qConn, "zero_streams")
					return
				}
				continue
			}

			if p2pAge < timing.DrainStableBeforeCut {
				continue
			}

			lastAct := tracker.LastActiveAt()
			if lastAct.Before(switchedAt) {
				lastAct = switchedAt
			}
			idleFor := now.Sub(lastAct)

			// Idle-cut policy: idle >= 5s after 10s stability -> gentle GoAway & close.
			if idleFor >= timing.DrainIdleCutThreshold {
				m.releaseDrainedRelaySession(oldSess, qConn, "long_stream_idle")
				return
			}

			// Protect sustained bulk transfers (e.g. large POST uploads) based on post-promotion
			// cumulative bytes and recent activity window so brief flow-control pauses do not
			// prematurely trigger the 30s cap.
			sustainedBulk := (curBytes-switchedBytes) >= p2pHeavyTransferBytes && idleFor < bulkIdleWindow
			if sustainedBulk {
				if p2pAge >= timing.DrainActiveTransferCap {
					m.releaseDrainedRelaySession(oldSess, qConn, "transfer_cap")
					return
				}
				continue
			}

			if p2pAge >= timing.DrainLongStreamCap {
				m.releaseDrainedRelaySession(oldSess, qConn, "long_stream_cap")
				return
			}
		}
	}
}

func (m *relayTunnelManager) releaseDrainedRelaySession(oldSess *yamux.Session, qConn *quic.Conn, reason string) {
	m.mu.Lock()
	if m.closed || m.p2pConn != qConn || qConn.Context().Err() != nil || m.sess != oldSess {
		m.mu.Unlock()
		return
	}
	tlsConn := m.tlsConn
	outerWS := m.outerWS
	cCancel := m.connCancel
	m.sess = nil
	m.tlsConn = nil
	m.outerWS = nil
	m.connCancel = nil
	m.relayStreamTracker = nil
	m.mu.Unlock()

	// Send yamux GoAway first for a polite peer teardown before closing the transport.
	_ = oldSess.GoAway()
	if cCancel != nil {
		cCancel()
	}
	_ = oldSess.Close()
	if tlsConn != nil {
		_ = tlsConn.Close()
	}
	if outerWS != nil {
		_ = outerWS.CloseNow()
	}
	appendDiagLog("p2p", fmt.Sprintf("relay drained and released into P2P_ONLY (reason=%s)", reason))
}

// handleP2PDisconnected tears down target QUIC P2P session, reverts transport_path to "relay",
// applies short-lived exponential backoff when appropriate, and immediately wakes maintainLoop
// for millisecond Relay recovery if Relay was already drained (P2P_ONLY).
func (m *relayTunnelManager) handleP2PDisconnected(target *quic.Conn, reason string, recordShortLived bool) {
	if target == nil {
		return
	}

	m.mu.Lock()
	if m.p2pConn != target {
		m.mu.Unlock()
		return
	}
	qTr := m.p2pTransport
	demux := m.p2pDemux
	drainCancel := m.p2pDrainCancel
	connectedAt := m.p2pConnectedAt
	m.p2pConn = nil
	m.p2pTransport = nil
	m.p2pDemux = nil
	m.p2pDrainCancel = nil
	m.p2pPath = p2p.TransportRelay
	m.p2pRTTMs = 0
	m.p2pNATType = ""
	m.p2pSTUNServer = ""
	m.p2pConnectedAt = time.Time{}

	hasLiveRelay := m.sess != nil && !m.sess.IsClosed()
	if recordShortLived && !m.closed && !connectedAt.IsZero() {
		alive := time.Since(connectedAt)
		if alive < m.p2pTiming.ShortLivedThreshold {
			backoffs := m.p2pTiming.ShortLivedBackoffs
			if len(backoffs) > 0 {
				idx := m.p2pShortLivedCount
				if idx >= len(backoffs) {
					idx = len(backoffs) - 1
				}
				dur := backoffs[idx]
				m.p2pShortLivedCount++
				m.p2pBackoffUntil = time.Now().Add(dur)
				appendDiagLog("p2p", fmt.Sprintf("short-lived P2P (%v < %v), backoff %v", alive.Round(time.Millisecond), m.p2pTiming.ShortLivedThreshold, dur))
			}
		} else {
			m.p2pShortLivedCount = 0
		}
	}

	if !hasLiveRelay && !m.closed {
		m.lastState = "starting"
		m.resetBackoffPending = true
	}
	closed := m.closed
	m.mu.Unlock()

	if drainCancel != nil {
		drainCancel()
	}

	// Publish status transition BEFORE waking maintainLoop so a fast Relay reconnect
	// can never race ahead and have its "running" state overwritten by a late "starting".
	if !closed {
		m.notifyStatus(func(s *statusSnapshot) {
			s.TransportPath = string(p2p.TransportRelay)
			s.P2PRTTMs = 0
			s.P2PNATType = ""
			s.P2PSTUNServer = ""
			if !hasLiveRelay && s.State == "running" {
				s.State = "starting"
				s.LastLog = "直连断开，正在快速回退公网中转..."
			} else if hasLiveRelay {
				s.LastLog = "直连已回退至公网加密中转"
			}
		})
	}

	m.mu.Lock()
	if !m.closed && !m.hasActiveP2PLocked() && (m.sess == nil || m.sess.IsClosed()) {
		m.signalP2PDroppedLocked()
	}
	m.broadcastStateLocked()
	m.mu.Unlock()

	_ = target.CloseWithError(0, reason)
	if qTr != nil {
		_ = qTr.Close()
	}
	if demux != nil {
		_ = demux.Close()
	}
	m.closeP2PIdleConnections()
	if closed {
		return
	}
	appendDiagLog("p2p", fmt.Sprintf("fallback to relay (reason=%s hasLiveRelay=%v)", reason, hasLiveRelay))
}

// waitP2POnly blocks maintainLoop while in P2P_ONLY mode so closing the drained Relay
// session never triggers spurious Relay reconnects. Returns as soon as P2P drops or stops.
func (m *relayTunnelManager) waitP2POnly() {
	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return
		}
		qConn := m.p2pConn
		if qConn == nil || qConn.Context().Err() != nil {
			m.drainP2PDroppedLocked()
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()

		select {
		case <-m.ctx.Done():
			return
		case <-qConn.Context().Done():
			m.handleP2PDisconnected(qConn, "quic_closed", true)
			return
		case <-m.p2pDroppedCh:
			continue
		case <-m.pokeCh:
			// Explicit network pokes are handled asynchronously by PokeNetwork;
			// stay parked in P2P_ONLY unless P2P is actually dropped.
			continue
		}
	}
}

// cancelP2PUpgradeLocked aborts any sleeping/in-flight P2P upgrade goroutine so a fresh
// attempt can start immediately after a network change.
func (m *relayTunnelManager) cancelP2PUpgradeLocked() {
	if m.p2pUpgradeCancel != nil {
		m.p2pUpgradeCancel()
		m.p2pUpgradeCancel = nil
	}
	m.p2pUpgradeSeq++
	m.p2pUpgradeActive = false
}

// resetP2PBackoffOnNetworkChangeLocked clears short-lived/failure backoff and legacy-PC suppression
// when the device switches networks (e.g. cellular -> Wi-Fi) or on manual force reconnect.
func (m *relayTunnelManager) resetP2PBackoffOnNetworkChangeLocked() {
	m.p2pShortLivedCount = 0
	m.p2pFailureCount = 0
	m.p2pBackoffUntil = time.Time{}
	m.p2pPCUnsupported = false
	m.cancelP2PUpgradeLocked()
}

// probeOrFallbackP2P handles PokeNetwork when a P2P QUIC session is currently active.
// Called without holding m.mu.
func (m *relayTunnelManager) probeOrFallbackP2P(qConn *quic.Conn, reason string, isExplicit bool, fpChanged bool) {
	m.mu.Lock()
	if m.closed || m.p2pConn != qConn {
		m.mu.Unlock()
		return
	}
	timeout := m.p2pTiming.QuickProbeTimeout
	m.mu.Unlock()

	// If local IP/interface changed or user forced reconnect, drop QUIC immediately without waiting for timeout.
	if reason == "force" || (isExplicit && fpChanged) {
		m.handleP2PDisconnected(qConn, "network_changed_"+reason, false)
		return
	}

	// Same interface: run fast 1.5s HTTP/1.1 /_iflyterm/p2p/ping probe.
	m.mu.Lock()
	if m.closed || m.p2pConn != qConn || m.probing {
		m.mu.Unlock()
		return
	}
	m.probing = true
	m.mu.Unlock()

	go func() {
		defer func() {
			m.mu.Lock()
			m.probing = false
			m.mu.Unlock()
		}()
		rttMs, err := probeQUICPing(m.ctx, qConn, timeout)
		if m.ctx.Err() != nil {
			return
		}
		if err == nil {
			m.mu.Lock()
			if m.p2pConn == qConn {
				m.p2pRTTMs = rttMs
			}
			m.mu.Unlock()
			m.notifyStatus(func(s *statusSnapshot) {
				if s.TransportPath == string(p2p.TransportLANP2P) || s.TransportPath == string(p2p.TransportWANP2P) {
					s.P2PRTTMs = rttMs
					s.RTTMs = int(rttMs)
				}
			})
			appendDiagLog("p2p", fmt.Sprintf("pokeNetwork(%s): QUIC healthy rtt=%dms", reason, rttMs))
			return
		}
		appendDiagLog("p2p", fmt.Sprintf("pokeNetwork(%s): QUIC probe failed (%v), falling back to relay", reason, err))
		m.handleP2PDisconnected(qConn, "probe_failed_"+reason, !isExplicit)
	}()
}
