//go:build android

package main

/*
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/kegechen/iflyterm/p2p"
	_ "golang.org/x/crypto/x509roots/fallback"
	"tailscale.com/ipn"
	"tailscale.com/net/netmon"
	"tailscale.com/tsnet"
)

const maxDiagLogs = 250

var (
	envInitOnce sync.Once

	ifaceMu    sync.RWMutex
	ifaceCache []netmon.Interface

	logMu    sync.Mutex
	logLines []string

	// bridgeMu ONLY protects in-memory state snapshots & pointer swaps (NEVER held during network I/O or Close!).
	bridgeMu         sync.Mutex
	bridgeGen        uint64
	bridgeServer     *tsnet.Server
	bridgeTsStateDir string
	bridgeTsHostname string
	bridgeTsCancel   context.CancelFunc // cancels tsnet WatchIPNBus goroutine only when srv is closed
	bridgeRelay      *relayTunnelManager
	bridgeProxy      *http.Server
	bridgeTransport  idleConnCloser
	bridgeCancel     context.CancelFunc // cancels per-proxy dial contexts
	bridgeLocalToken string
	bridgeLastPoke   time.Time
	bridgeStatus     = statusSnapshot{State: "stopped"}

	pairMu     sync.Mutex
	pairGen    uint64
	pairCancel context.CancelFunc

	closingTsnetMu    sync.Mutex
	closingTsnetByDir = make(map[string]map[chan struct{}]struct{})
)

func truncateUTF8Runes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "..."
}

func appendDiagLog(cat, msg string) {
	clean := redactTsnetText(strings.TrimSpace(strings.ReplaceAll(msg, "\r", "")))
	if clean == "" {
		return
	}
	clean = truncateUTF8Runes(clean, 360)
	line := fmt.Sprintf("[%s] [%s] %s", time.Now().Format("15:04:05.000"), cat, clean)
	logMu.Lock()
	logLines = append(logLines, line)
	if len(logLines) > maxDiagLogs {
		logLines = logLines[len(logLines)-maxDiagLogs:]
	}
	logMu.Unlock()
}

//export tsnet_logs_text
func tsnet_logs_text() *C.char {
	logMu.Lock()
	joined := strings.Join(logLines, "\n")
	logMu.Unlock()
	return C.CString(joined)
}

//export tsnet_clear_logs
func tsnet_clear_logs() {
	logMu.Lock()
	logLines = nil
	logMu.Unlock()
}

func init() {
	// Register an Android-safe interface getter BEFORE tsnet/netmon initializes,
	// avoiding SELinux "netlinkrib: permission denied" on Android 11+ (API 30+).
	netmon.RegisterInterfaceGetter(func() ([]netmon.Interface, error) {
		ifaceMu.RLock()
		defer ifaceMu.RUnlock()
		if len(ifaceCache) > 0 {
			cp := make([]netmon.Interface, len(ifaceCache))
			copy(cp, ifaceCache)
			return cp, nil
		}
		_, loNet, _ := net.ParseCIDR("127.0.0.1/8")
		return []netmon.Interface{
			{
				Interface: &net.Interface{
					Index: 1,
					MTU:   65536,
					Name:  "lo",
					Flags: net.FlagUp | net.FlagLoopback | net.FlagRunning,
				},
				AltAddrs: []net.Addr{loNet},
			},
		}, nil
	})
}

func updateStatusForGen(gen uint64, fn func(*statusSnapshot)) {
	bridgeMu.Lock()
	if bridgeGen == gen {
		fn(&bridgeStatus)
	}
	bridgeMu.Unlock()
}

// updateStatusForTsnetServer updates only Tailnet-level fields (State/TailscaleIP/AuthURL/LastLog)
// while srv remains the active tsnet.Server, preserving host-specific proxyPort/epoch/targetAddr
// across TSNET A -> TSNET B hot-swaps.
func updateStatusForTsnetServer(srv *tsnet.Server, fn func(*statusSnapshot)) {
	bridgeMu.Lock()
	if bridgeServer == srv && bridgeStatus.Mode == "tsnet" {
		fn(&bridgeStatus)
	}
	bridgeMu.Unlock()
}

func isCurrentGen(gen uint64) bool {
	bridgeMu.Lock()
	ok := bridgeGen == gen
	bridgeMu.Unlock()
	return ok
}

func isVirtualTunnelIface(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	for _, pfx := range []string{"tun", "tailscale", "utun", "wg", "ppp", "dummy", "ipsec", "v4-"} {
		if strings.HasPrefix(n, pfx) {
			return true
		}
	}
	return false
}

func isTailscaleCGNAT(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	return v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
}

//export tsnet_update_interfaces
func tsnet_update_interfaces(cJson *C.char) {
	raw := C.GoString(cJson)
	if strings.TrimSpace(raw) == "" {
		return
	}
	var dtos []androidIfaceDTO
	if err := json.Unmarshal([]byte(raw), &dtos); err != nil {
		return
	}
	out := make([]netmon.Interface, 0, len(dtos))
	var keptNames, skippedNames []string
	defaultIf := ""
	fallbackIf := ""
	for i, d := range dtos {
		if isVirtualTunnelIface(d.Name) {
			skippedNames = append(skippedNames, d.Name)
			continue
		}
		flags := net.FlagMulticast | net.FlagBroadcast
		if d.Up {
			flags |= net.FlagUp | net.FlagRunning
		}
		if d.Loop {
			flags |= net.FlagLoopback
		}
		idx := d.Index
		if idx <= 0 {
			idx = i + 1
		}
		mtu := d.MTU
		if mtu <= 0 {
			mtu = 1500
		}
		addrs := make([]net.Addr, 0, len(d.Addrs))
		hasRoutable := false
		for _, a := range d.Addrs {
			if ip, ipNet, err := net.ParseCIDR(a); err == nil {
				if isTailscaleCGNAT(ip) {
					continue
				}
				ipNet.IP = ip
				addrs = append(addrs, ipNet)
				if !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
					hasRoutable = true
				}
			} else if ip := net.ParseIP(a); ip != nil {
				if isTailscaleCGNAT(ip) {
					continue
				}
				mask := net.CIDRMask(32, 32)
				if ip.To4() == nil {
					mask = net.CIDRMask(128, 128)
				}
				addrs = append(addrs, &net.IPNet{IP: ip, Mask: mask})
				if !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
					hasRoutable = true
				}
			}
		}
		if d.Up && !d.Loop && hasRoutable {
			keptNames = append(keptNames, fmt.Sprintf("%s(%d)", d.Name, len(addrs)))
			ln := strings.ToLower(d.Name)
			if d.Active {
				defaultIf = d.Name
			} else if defaultIf == "" && (strings.HasPrefix(ln, "wlan") || strings.HasPrefix(ln, "eth") || strings.HasPrefix(ln, "rmnet")) {
				defaultIf = d.Name
			}
			if fallbackIf == "" {
				fallbackIf = d.Name
			}
		}
		out = append(out, netmon.Interface{
			Interface: &net.Interface{
				Index: idx,
				MTU:   mtu,
				Name:  d.Name,
				Flags: flags,
			},
			AltAddrs: addrs,
		})
	}
	if defaultIf == "" {
		defaultIf = fallbackIf
	}
	if defaultIf != "" {
		netmon.UpdateLastKnownDefaultRouteInterface(defaultIf)
	}
	appendDiagLog("netmon", fmt.Sprintf("ifaces kept=%v skipped=%v defaultIf=%s", keptNames, skippedNames, defaultIf))
	ifaceMu.Lock()
	ifaceCache = out
	ifaceMu.Unlock()
	lanAddrs, netFP := extractAndroidNetworkState(dtos, defaultIf)
	_ = setCachedNetworkState(lanAddrs, netFP)
}

type engineHandles struct {
	cancel    context.CancelFunc
	tsCancel  context.CancelFunc
	transport idleConnCloser
	proxy     *http.Server
	server    *tsnet.Server
	relay     *relayTunnelManager
}

func (h engineHandles) isEmpty() bool {
	return h.cancel == nil &&
		h.tsCancel == nil &&
		h.proxy == nil &&
		h.relay == nil &&
		h.transport == nil &&
		h.server == nil
}

func (h engineHandles) closeAll() {
	if h.cancel != nil {
		h.cancel()
	}
	if h.tsCancel != nil {
		h.tsCancel()
	}
	if h.proxy != nil {
		// Force-close active client connections immediately so no in-flight dial lingers past tsnet.Close().
		_ = h.proxy.Close()
	}
	if h.relay != nil {
		h.relay.Close()
	}
	if h.transport != nil {
		h.transport.CloseIdleConnections()
	}
	if h.server != nil {
		// Give canceled in-flight dials a brief moment to unwind before closing tsnet.Server.
		time.Sleep(80 * time.Millisecond)
		func() {
			defer func() { _ = recover() }()
			_ = h.server.Close()
		}()
	}
}

func normalizeTsnetDirKey(dir string) string {
	d := strings.TrimSpace(dir)
	if d == "" {
		return ""
	}
	return filepath.Clean(d)
}

func waitClosingTsnetDir(stateDir string, maxWait time.Duration) {
	key := normalizeTsnetDirKey(stateDir)
	if key == "" {
		return
	}
	deadline := time.NewTimer(maxWait)
	defer deadline.Stop()
	for {
		closingTsnetMu.Lock()
		var ch chan struct{}
		for c := range closingTsnetByDir[key] {
			ch = c
			break
		}
		closingTsnetMu.Unlock()
		if ch == nil {
			return
		}
		select {
		case <-ch:
		case <-deadline.C:
			appendDiagLog("bridge", fmt.Sprintf("waitClosingTsnetDir(%s) timed out after %v; proceeding", key, maxWait))
			return
		}
	}
}

// closeHandlesAsync tears down detached engine handles on a background goroutine with a
// bounded watchdog log so host/network switches never stall the serialized tunnelExecutor.
// Caller must have already bumped bridgeGen via detachEngineLocked (or partial hot-swap).
func closeHandlesAsync(h engineHandles, reason string) {
	if h.isEmpty() {
		return
	}
	// Cancel contexts immediately on the caller thread so stale dials abort right away.
	if h.cancel != nil {
		h.cancel()
		h.cancel = nil
	}
	if h.tsCancel != nil {
		h.tsCancel()
		h.tsCancel = nil
	}
	var dirKey string
	var dirDone chan struct{}
	if h.server != nil {
		dirKey = normalizeTsnetDirKey(h.server.Dir)
		if dirKey != "" {
			dirDone = make(chan struct{})
			closingTsnetMu.Lock()
			if closingTsnetByDir[dirKey] == nil {
				closingTsnetByDir[dirKey] = make(map[chan struct{}]struct{})
			}
			closingTsnetByDir[dirKey][dirDone] = struct{}{}
			closingTsnetMu.Unlock()
		}
	}
	go func() {
		done := make(chan struct{})
		go func() {
			defer func() {
				if dirDone != nil {
					closingTsnetMu.Lock()
					if set := closingTsnetByDir[dirKey]; set != nil {
						delete(set, dirDone)
						if len(set) == 0 {
							delete(closingTsnetByDir, dirKey)
						}
					}
					closingTsnetMu.Unlock()
					close(dirDone)
				}
				close(done)
			}()
			defer func() { _ = recover() }()
			h.closeAll()
		}()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			appendDiagLog("bridge", fmt.Sprintf("async closeAll(%s) exceeded 3s watchdog; continuing in background", reason))
		}
	}()
}

// detachEngineLocked swaps out active engine pointers under bridgeMu so I/O Close happens unlocked.
func detachEngineLocked() engineHandles {
	bridgeGen++
	h := engineHandles{
		cancel:    bridgeCancel,
		tsCancel:  bridgeTsCancel,
		transport: bridgeTransport,
		proxy:     bridgeProxy,
		server:    bridgeServer,
		relay:     bridgeRelay,
	}
	bridgeCancel = nil
	bridgeTsCancel = nil
	bridgeTransport = nil
	bridgeProxy = nil
	bridgeServer = nil
	bridgeTsStateDir = ""
	bridgeTsHostname = ""
	bridgeRelay = nil
	bridgeLocalToken = ""
	bridgeStatus.State = "stopped"
	bridgeStatus.ProxyPort = 0
	bridgeStatus.TransportPath = ""
	bridgeStatus.P2PRTTMs = 0
	bridgeStatus.P2PNATType = ""
	bridgeStatus.P2PSTUNServer = ""
	bridgeStatus.P2PMode = ""
	return h
}

func cancelActivePair() {
	pairMu.Lock()
	c := pairCancel
	pairCancel = nil
	pairMu.Unlock()
	if c != nil {
		c()
	}
}

func pokeNetworkInternal(minInterval time.Duration, reason string) {
	// Do not consume debounce window on "lost" events (Android fires onLost right before onAvailable).
	if reason == "lost" {
		appendDiagLog("netmon", "network lost observed (waiting for onAvailable)")
		return
	}

	bridgeMu.Lock()
	srv := bridgeServer
	rel := bridgeRelay
	tr := bridgeTransport
	now := time.Now()
	if rel != nil {
		bridgeMu.Unlock()
		rel.PokeNetwork(reason)
		return
	}
	if minInterval > 0 && now.Sub(bridgeLastPoke) < minInterval {
		bridgeMu.Unlock()
		return
	}
	bridgeLastPoke = now
	bridgeMu.Unlock()

	if tr != nil {
		tr.CloseIdleConnections()
	}
	if srv != nil {
		if sys := srv.Sys(); sys != nil {
			if nm, ok := sys.NetMon.GetOK(); ok && nm != nil {
				nm.InjectEvent()
			}
		}
	}
	appendDiagLog("netmon", fmt.Sprintf("pokeNetwork(%s) triggered (closed idle conns + injected netmon event)", reason))
}

//export tsnet_notify_network_change
func tsnet_notify_network_change() {
	pokeNetworkInternal(1500*time.Millisecond, "available")
}

//export tsnet_notify_network_change_ex
func tsnet_notify_network_change_ex(cReason *C.char) {
	reason := strings.TrimSpace(C.GoString(cReason))
	if reason == "" {
		reason = "available"
	}
	pokeNetworkInternal(1500*time.Millisecond, reason)
}

//export tsnet_set_p2p_mode
func tsnet_set_p2p_mode(mode *C.char) C.int {
	if mode == nil {
		return -1
	}
	parsed, ok := applyP2PModeString(C.GoString(mode))
	if !ok {
		return -1
	}
	bridgeMu.Lock()
	rel := bridgeRelay
	if bridgeStatus.Mode == "relay" {
		bridgeStatus.P2PMode = string(parsed)
	}
	bridgeMu.Unlock()
	if rel != nil {
		rel.SetP2PMode(parsed)
	}
	appendDiagLog("p2p", fmt.Sprintf("tsnet_set_p2p_mode(%s)", parsed))
	return 0
}

//export tsnet_set_foreground
func tsnet_set_foreground(fg C.int) {
	isFG := fg != 0
	setDefaultForeground(isFG)
	bridgeMu.Lock()
	rel := bridgeRelay
	bridgeMu.Unlock()
	if rel != nil {
		rel.SetForeground(isFG)
	}
	appendDiagLog("p2p", fmt.Sprintf("tsnet_set_foreground(%v)", isFG))
}

//export relay_cancel_pair
func relay_cancel_pair() {
	cancelActivePair()
}

//export tsnet_stop
func tsnet_stop() {
	// Intentionally do NOT call cancelActivePair() here so switching hosts never
	// aborts an independent background pairing flow.
	bridgeMu.Lock()
	h := detachEngineLocked()
	bridgeMu.Unlock()
	h.closeAll()
}

//export tsnet_logout
func tsnet_logout() {
	cancelActivePair()
	bridgeMu.Lock()
	gen := bridgeGen
	srv := bridgeServer
	stateDir := ""
	if srv != nil {
		stateDir = srv.Dir
	}
	bridgeMu.Unlock()

	if srv != nil {
		if lc, err := srv.LocalClient(); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = lc.Logout(ctx)
			cancel()
		}
	}

	bridgeMu.Lock()
	if bridgeGen != gen {
		bridgeMu.Unlock()
		return
	}
	h := detachEngineLocked()
	bridgeStatus.AuthURL = ""
	bridgeStatus.TailscaleIP = ""
	bridgeStatus.LastError = ""
	bridgeMu.Unlock()

	h.closeAll()
	if stateDir != "" {
		waitClosingTsnetDir(stateDir, 3*time.Second)
		_ = os.RemoveAll(stateDir)
		_ = os.MkdirAll(stateDir, 0700)
	}
}

//export tsnet_status_json
func tsnet_status_json() *C.char {
	bridgeMu.Lock()
	snap := bridgeStatus
	bridgeMu.Unlock()
	b, _ := json.Marshal(snap)
	return C.CString(string(b))
}

//export tsnet_local_proxy_token
func tsnet_local_proxy_token() *C.char {
	bridgeMu.Lock()
	tok := bridgeLocalToken
	bridgeMu.Unlock()
	return C.CString(tok)
}

//export relay_reset_identity
func relay_reset_identity(cStateDir *C.char) {
	stateDir := strings.TrimSpace(C.GoString(cStateDir))
	cancelActivePair()
	bridgeMu.Lock()
	h := detachEngineLocked()
	bridgeMu.Unlock()
	h.closeAll()
	if stateDir != "" {
		_ = os.Remove(filepath.Join(stateDir, "device-identity.key"))
		_ = os.Remove(filepath.Join(stateDir, "device-identity.crt"))
	}
}

//export relay_pair
func relay_pair(cStateDir, cRelayURL, cNodeID, cPCFP, cRelayToken, cPairCode, cDevName, cDevModel, cAppVer *C.char, cNeedPassport C.int) *C.char {
	stateDir := strings.TrimSpace(C.GoString(cStateDir))
	relayURL := strings.TrimSpace(C.GoString(cRelayURL))
	nodeID := strings.ToLower(strings.TrimSpace(C.GoString(cNodeID)))
	pcFP := strings.ToLower(strings.TrimSpace(C.GoString(cPCFP)))
	relayToken := strings.TrimSpace(C.GoString(cRelayToken))
	pairCode := strings.ToLower(strings.TrimSpace(C.GoString(cPairCode)))
	devName := strings.TrimSpace(C.GoString(cDevName))
	devModel := strings.TrimSpace(C.GoString(cDevModel))
	appVer := strings.TrimSpace(C.GoString(cAppVer))
	needPassport := cNeedPassport != 0

	// Cancel any prior in-flight pairing without holding bridgeMu.
	cancelActivePair()
	ctx, cancel := context.WithTimeout(context.Background(), 28*time.Second)
	pairMu.Lock()
	pairGen++
	myPairGen := pairGen
	pairCancel = cancel
	pairMu.Unlock()
	defer func() {
		cancel()
		pairMu.Lock()
		if pairGen == myPairGen {
			pairCancel = nil
		}
		pairMu.Unlock()
	}()

	appendDiagLog("relay", fmt.Sprintf("pair start node=%s pcFP=%s... needPassport=%v", nodeID, pcFP[:minInt(12, len(pcFP))], needPassport))
	resp, err := performRelayPair(ctx, stateDir, relayURL, relayToken, nodeID, pcFP, pairCode, devName, devModel, appVer, needPassport, nil)
	out := map[string]any{
		"ok":             err == nil && resp.OK,
		"device_id":      resp.DeviceID,
		"pc_name":        resp.PCName,
		"device_fp":      resp.DeviceFP,
		"relay_passport": resp.RelayPassport,
		"error_code":     resp.ErrorCode,
	}
	if err != nil {
		safeErr := redactTsnetText(err.Error())
		out["error"] = safeErr
		appendDiagLog("relay", "pair failed: "+safeErr)
	} else {
		appendDiagLog("relay", fmt.Sprintf("pair OK device_id=%s pc=%s gotPassport=%v", resp.DeviceID, resp.PCName, resp.RelayPassport != ""))
	}
	b, _ := json.Marshal(out)
	return C.CString(string(b))
}

//export relay_update_token
func relay_update_token(cRelayToken, cNodeID, cStateDir *C.char, cEpoch C.longlong) C.int {
	tok := strings.TrimSpace(C.GoString(cRelayToken))
	nodeID := strings.ToLower(strings.TrimSpace(C.GoString(cNodeID)))
	stateDir := strings.TrimSpace(C.GoString(cStateDir))
	epoch := int64(cEpoch)
	if tok == "" {
		return 0
	}
	bridgeMu.Lock()
	r := bridgeRelay
	ok := r != nil && shouldAcceptRelayTokenUpdate(
		bridgeStatus.Epoch, epoch,
		bridgeStatus.Mode,
		bridgeStatus.NodeID, nodeID,
		bridgeStatus.RelayURL,
		tok, stateDir,
	)
	bridgeMu.Unlock()
	if !ok {
		appendDiagLog("relay", fmt.Sprintf("relay_update_token rejected (epoch=%d node=%s)", epoch, nodeID[:minInt(12, len(nodeID))]))
		return 0
	}
	r.UpdateRelayToken(tok)
	return 1
}

//export relay_sync_directory
func relay_sync_directory(cStateDir, cDirURL *C.char) *C.char {
	ctx, cancel := context.WithTimeout(context.Background(), 11*time.Second)
	defer cancel()
	out := performRelaySyncDirectory(ctx, C.GoString(cStateDir), C.GoString(cDirURL), relayBuiltinRootKeys, nil)
	b, _ := json.Marshal(out)
	return C.CString(string(b))
}

//export relay_unbind
func relay_unbind(cRelayURL, cRelayToken, cNodeID *C.char) *C.char {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	out := performRelayUnbind(ctx, C.GoString(cRelayURL), C.GoString(cRelayToken), C.GoString(cNodeID), nil)
	b, _ := json.Marshal(out)
	return C.CString(string(b))
}

//export relay_list_bindings
func relay_list_bindings(cRelayURL, cRelayToken *C.char) *C.char {
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
	defer cancel()
	out := performRelayListBindings(ctx, C.GoString(cRelayURL), C.GoString(cRelayToken), nil)
	b, _ := json.Marshal(out)
	return C.CString(string(b))
}

//export relay_signed_auth_post
func relay_signed_auth_post(cAuthBaseURL, cPath, cBodyJSON, cPassport *C.char) *C.char {
	ctx, cancel := context.WithTimeout(context.Background(), 11*time.Second)
	defer cancel()
	out := performSignedAuthPost(ctx, C.GoString(cAuthBaseURL), C.GoString(cPath), C.GoString(cBodyJSON), C.GoString(cPassport), nil)
	b, _ := json.Marshal(out)
	return C.CString(string(b))
}

//export tsnet_free_string
func tsnet_free_string(s *C.char) {
	if s != nil {
		C.free(unsafe.Pointer(s))
	}
}

//export tsnet_web_gateway_post
func tsnet_web_gateway_post(cGatewayBaseURL, cPath, cBodyJSON, cRelayToken *C.char) *C.char {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	out := performWebGatewayPost(
		ctx,
		C.GoString(cGatewayBaseURL),
		C.GoString(cPath),
		C.GoString(cBodyJSON),
		C.GoString(cRelayToken),
		nil,
	)
	b, _ := json.Marshal(out)
	return C.CString(string(b))
}

func callBridgeWebPCRequest(req webPCRequest) *C.char {
	var activeMgr *relayTunnelManager
	bridgeMu.Lock()
	if bridgeRelay != nil && matchActiveRelayManager(
		bridgeStatus.Mode,
		bridgeStatus.RelayURL,
		bridgeStatus.NodeID,
		bridgeStatus.PCFP,
		bridgeStatus.Epoch,
		req.RelayURL,
		req.NodeID,
		req.PCFP,
		req.ActiveEpoch,
	) {
		activeMgr = bridgeRelay
	}
	bridgeMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), webPCRequestTimeout(req.Path))
	defer cancel()
	out := performWebPCRequest(ctx, activeMgr, req, nil)
	b, _ := json.Marshal(out)
	return C.CString(string(b))
}

//export tsnet_web_pc_request
func tsnet_web_pc_request(cStateDir, cRelayURL, cNodeID, cPCFP, cRelayToken, cMethod, cPath, cBodyJSON *C.char, cActiveEpoch C.longlong) *C.char {
	return callBridgeWebPCRequest(webPCRequest{
		StateDir:    strings.TrimSpace(C.GoString(cStateDir)),
		RelayURL:    strings.TrimSpace(C.GoString(cRelayURL)),
		NodeID:      strings.ToLower(strings.TrimSpace(C.GoString(cNodeID))),
		PCFP:        strings.ToLower(strings.TrimSpace(C.GoString(cPCFP))),
		RelayToken:  strings.TrimSpace(C.GoString(cRelayToken)),
		Method:      strings.TrimSpace(C.GoString(cMethod)),
		Path:        strings.TrimSpace(C.GoString(cPath)),
		BodyJSON:    C.GoString(cBodyJSON),
		ActiveEpoch: int64(cActiveEpoch),
	})
}

//export tsnet_web_grant_pc
func tsnet_web_grant_pc(cStateDir, cRelayURL, cNodeID, cPCFP, cRelayToken, cBodyJSON *C.char, cActiveEpoch C.longlong) *C.char {
	return callBridgeWebPCRequest(webPCRequest{
		StateDir:    strings.TrimSpace(C.GoString(cStateDir)),
		RelayURL:    strings.TrimSpace(C.GoString(cRelayURL)),
		NodeID:      strings.ToLower(strings.TrimSpace(C.GoString(cNodeID))),
		PCFP:        strings.ToLower(strings.TrimSpace(C.GoString(cPCFP))),
		RelayToken:  strings.TrimSpace(C.GoString(cRelayToken)),
		Method:      http.MethodPost,
		Path:        pcWebSessionPathGrant,
		BodyJSON:    C.GoString(cBodyJSON),
		ActiveEpoch: int64(cActiveEpoch),
	})
}

//export relay_parse_passport
func relay_parse_passport(cToken, cStateDir, cRelayURL, cNodeID *C.char) *C.char {
	out := inspectPassportForAndroid(C.GoString(cToken), C.GoString(cStateDir), C.GoString(cRelayURL), C.GoString(cNodeID))
	b, _ := json.Marshal(out)
	return C.CString(string(b))
}

//export relay_start
func relay_start(cStateDir, cRelayURL, cNodeID, cPCFP, cRelayToken, cDeviceID *C.char, cEpoch C.longlong) C.int {
	stateDir := strings.TrimSpace(C.GoString(cStateDir))
	relayURL := strings.TrimSpace(C.GoString(cRelayURL))
	nodeID := strings.ToLower(strings.TrimSpace(C.GoString(cNodeID)))
	pcFP := strings.ToLower(strings.TrimSpace(C.GoString(cPCFP)))
	relayToken := strings.TrimSpace(C.GoString(cRelayToken))
	deviceID := strings.TrimSpace(C.GoString(cDeviceID))
	epoch := int64(cEpoch)

	if stateDir == "" || relayURL == "" || !relayIsLowerHex(nodeID, 32) || !relayIsLowerHex(pcFP, 64) {
		bridgeMu.Lock()
		old := detachEngineLocked()
		bridgeStatus = statusSnapshot{
			Epoch:     epoch,
			Mode:      "relay",
			State:     "error",
			LastError: "公网中转参数不完整，请在连接设置中粘贴有效的配对链接",
		}
		bridgeMu.Unlock()
		closeHandlesAsync(old, "relay_start_invalid")
		return -1
	}

	_ = os.MkdirAll(stateDir, 0700)
	id, err := loadOrCreateDeviceIdentity(stateDir)
	if err != nil {
		bridgeMu.Lock()
		old := detachEngineLocked()
		bridgeStatus = statusSnapshot{
			Epoch:     epoch,
			Mode:      "relay",
			State:     "error",
			LastError: "加载手机加密身份失败: " + redactTsnetText(err.Error()),
		}
		bridgeMu.Unlock()
		closeHandlesAsync(old, "relay_start_identity_err")
		return -1
	}

	localTok, err := relayRandomHex(16)
	if err != nil {
		return -1
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		bridgeMu.Lock()
		old := detachEngineLocked()
		bridgeStatus = statusSnapshot{
			Epoch:     epoch,
			Mode:      "relay",
			State:     "error",
			LastError: "listen loopback failed: " + redactTsnetText(err.Error()),
		}
		bridgeMu.Unlock()
		closeHandlesAsync(old, "relay_start_listen_err")
		return -1
	}
	proxyPort := ln.Addr().(*net.TCPAddr).Port

	bridgeMu.Lock()
	old := detachEngineLocked()
	gen := bridgeGen
	bridgeMu.Unlock()
	closeHandlesAsync(old, "relay_start")

	mgr := newRelayTunnelManager(relayClientConfig{
		StateDir:   stateDir,
		RelayURL:   relayURL,
		NodeID:     nodeID,
		PCFP:       pcFP,
		RelayToken: relayToken,
		DeviceID:   deviceID,
	}, id, nil, gen, updateStatusForGen)
	transport := newRelayP2PTransport(mgr)

	rp := newRelayReverseProxy(relayProxyUpstreamHost, transport, func(w http.ResponseWriter, r *http.Request, e error) {
		if errors.Is(e, context.Canceled) {
			return
		}
		safeErr := redactTsnetText(e.Error())
		appendDiagLog("proxy", fmt.Sprintf("RELAY ERROR %s %s: %s", r.Method, r.URL.Path, safeErr))
		if isCurrentGen(gen) {
			updateStatusForGen(gen, func(s *statusSnapshot) {
				switch s.State {
				case "revoked", "pc_offline", "token_expired", "not_bound", "unbound":
				default:
					s.LastError = safeErr
				}
			})
			go mgr.PokeNetwork("proxy_error")
		}
		http.Error(w, "relay proxy error: "+safeErr, http.StatusBadGateway)
	})

	httpSrv := &http.Server{
		Handler:           newLocalAuthMiddleware(proxyPort, localTok, rp),
		ReadHeaderTimeout: 10 * time.Second,
	}

	bridgeMu.Lock()
	if bridgeGen != gen {
		// Another start/stop raced us while initializing.
		bridgeMu.Unlock()
		_ = ln.Close()
		mgr.Close()
		return -1
	}
	bridgeRelay = mgr
	bridgeProxy = httpSrv
	bridgeTransport = transport
	bridgeLocalToken = localTok
	bridgeStatus = statusSnapshot{
		Epoch:         epoch,
		Mode:          "relay",
		State:         "starting",
		ProxyPort:     proxyPort,
		RelayURL:      relayURL,
		NodeID:        nodeID,
		DeviceID:      deviceID,
		DeviceFP:      id.SPKIFP,
		PCFP:          pcFP,
		Scheme:        "relay-e2ee",
		DialAddr:      nodeID,
		TransportPath: string(p2p.TransportRelay),
		P2PMode:       string(mgr.P2PMode()),
	}
	bridgeMu.Unlock()

	appendDiagLog("bridge", fmt.Sprintf("relay_start epoch=%d node=%s proxyPort=%d devFP=%s...", epoch, nodeID, proxyPort, id.SPKIFP[:12]))
	go func() {
		_ = httpSrv.Serve(ln)
	}()
	// Re-sync process-wide P2P mode & foreground state in case tsnet_set_p2p_mode or
	// tsnet_set_foreground fired between manager construction and bridgeRelay publication.
	mgr.SyncGlobalPolicy()
	mgr.Start()
	return C.int(proxyPort)
}

//export tsnet_start
func tsnet_start(cStateDir, cHostname, cTargetAddr, cTargetHost, cAuthKey *C.char, cEpoch C.longlong) C.int {
	stateDir := strings.TrimSpace(C.GoString(cStateDir))
	hostname := strings.TrimSpace(C.GoString(cHostname))
	targetAddr := strings.TrimSpace(C.GoString(cTargetAddr))
	targetHost := strings.TrimSpace(C.GoString(cTargetHost))
	authKey := strings.TrimSpace(C.GoString(cAuthKey))
	epoch := int64(cEpoch)

	if hostname == "" {
		hostname = "iflyterm-android"
	}
	if targetAddr == "" {
		bridgeMu.Lock()
		old := detachEngineLocked()
		bridgeStatus = statusSnapshot{
			Epoch:     epoch,
			Mode:      "tsnet",
			State:     "error",
			LastError: "未配置目标电脑地址，请在连接设置中填写或粘贴配对链接",
		}
		bridgeMu.Unlock()
		closeHandlesAsync(old, "tsnet_start_empty_target")
		return -1
	}

	rawTarget := targetAddr
	scheme := ""
	if strings.HasPrefix(strings.ToLower(rawTarget), "http://") {
		scheme = "http"
		rawTarget = rawTarget[len("http://"):]
	} else if strings.HasPrefix(strings.ToLower(rawTarget), "https://") {
		scheme = "https"
		rawTarget = rawTarget[len("https://"):]
	}
	rawTarget = strings.TrimSuffix(strings.TrimSpace(rawTarget), "/")
	if !strings.Contains(rawTarget, ":") {
		if scheme == "https" {
			rawTarget += ":443"
		} else {
			rawTarget += ":7681"
		}
	}
	dialAddr := rawTarget

	if targetHost == "" {
		if h, _, splitErr := net.SplitHostPort(dialAddr); splitErr == nil && h != "" {
			targetHost = h
		} else {
			targetHost = dialAddr
		}
	}
	tlsServerName := targetHost
	if h, _, splitErr := net.SplitHostPort(targetHost); splitErr == nil && h != "" {
		tlsServerName = h
	}
	if scheme == "" {
		if strings.HasSuffix(dialAddr, ":80") || net.ParseIP(tlsServerName) != nil {
			scheme = "http"
		} else {
			scheme = "https"
		}
	}
	useTLS := scheme == "https"

	if stateDir != "" {
		_ = os.MkdirAll(stateDir, 0700)
		_ = os.MkdirAll(filepath.Join(stateDir, "tmp"), 0700)
		envInitOnce.Do(func() {
			_ = os.Setenv("HOME", stateDir)
			_ = os.Setenv("TMPDIR", filepath.Join(stateDir, "tmp"))
		})
	}

	localTok, err := relayRandomHex(16)
	if err != nil {
		return -1
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		bridgeMu.Lock()
		old := detachEngineLocked()
		bridgeStatus = statusSnapshot{
			Epoch:     epoch,
			Mode:      "tsnet",
			State:     "error",
			LastError: "listen loopback failed: " + redactTsnetText(err.Error()),
		}
		bridgeMu.Unlock()
		closeHandlesAsync(old, "tsnet_start_listen_err")
		return -1
	}
	proxyPort := ln.Addr().(*net.TCPAddr).Port

	// Hot-swap path for TSNET A -> TSNET B: keep the live healthy tsnet.Server when
	// stateDir/hostname match and no new authKey was supplied, replacing only proxy/transport/port/token.
	var (
		reusedSrv *tsnet.Server
		old       engineHandles
		gen       uint64
	)
	bridgeMu.Lock()
	healthyTsnet := bridgeStatus.State == "running" ||
		bridgeStatus.State == "starting" ||
		bridgeStatus.State == "needs_login"
	if bridgeServer != nil &&
		bridgeRelay == nil &&
		bridgeStatus.Mode == "tsnet" &&
		healthyTsnet &&
		bridgeTsStateDir == stateDir &&
		bridgeTsHostname == hostname &&
		authKey == "" {
		reusedSrv = bridgeServer
		bridgeGen++
		gen = bridgeGen
		old = engineHandles{
			cancel:    bridgeCancel,
			transport: bridgeTransport,
			proxy:     bridgeProxy,
		}
		bridgeCancel = nil
		bridgeTransport = nil
		bridgeProxy = nil
		bridgeLocalToken = ""
	} else {
		old = detachEngineLocked()
		gen = bridgeGen
	}
	bridgeMu.Unlock()
	// Avoid same-directory tsnet state lock contention when cold-restarting a tsnet.Server in the
	// exact same stateDir; all other transitions (Relay<->TSNET, hot-swap) tear down asynchronously.
	if reusedSrv == nil && old.server != nil && stateDir != "" && old.server.Dir == stateDir {
		old.closeAll()
	} else {
		closeHandlesAsync(old, "tsnet_start")
	}

	var srv *tsnet.Server
	var tsCtx context.Context
	var tsCancel context.CancelFunc
	if reusedSrv != nil {
		srv = reusedSrv
	} else {
		waitClosingTsnetDir(stateDir, 3*time.Second)
		tsCtx, tsCancel = context.WithCancel(context.Background())
		srv = &tsnet.Server{
			Hostname: hostname,
			Dir:      stateDir,
			AuthKey:  authKey,
			Logf: func(format string, args ...any) {
				msg := fmt.Sprintf(format, args...)
				appendDiagLog("tsnet", msg)
				safe := truncateUTF8Runes(redactTsnetText(strings.TrimSpace(msg)), 220)
				updateStatusForTsnetServer(srv, func(s *statusSnapshot) {
					s.LastLog = safe
				})
			},
		}
	}

	targetURLHost := dialAddr
	if useTLS {
		targetURLHost = targetHost
	}
	targetURL := &url.URL{
		Scheme: scheme,
		Host:   targetURLHost,
	}

	ctx, cancel := context.WithCancel(context.Background())

	transport := &http.Transport{
		DialContext: func(reqCtx context.Context, network, _ string) (net.Conn, error) {
			if ctx.Err() != nil {
				return nil, context.Canceled
			}
			dctx, dcancel := context.WithCancel(reqCtx)
			stopAfter := context.AfterFunc(ctx, dcancel)
			defer func() {
				stopAfter()
				dcancel()
			}()
			return srv.Dial(dctx, network, dialAddr)
		},
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	if useTLS {
		transport.TLSClientConfig = &tls.Config{
			ServerName: tlsServerName,
			MinVersion: tls.VersionTLS12,
		}
	}

	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(targetURL)
			r.Out.Host = targetURLHost
			r.Out.Header.Del("Origin")
			r.Out.Header.Del("X-Forwarded-Host")
			r.Out.Header.Del(localProxyTokenHeader)
			stripLocalTokenCookie(r.Out.Header)
		},
		Transport:     transport,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, e error) {
			if errors.Is(e, context.Canceled) {
				return
			}
			safeErr := redactTsnetText(e.Error())
			appendDiagLog("proxy", fmt.Sprintf("ERROR %s %s -> %s (%s): %s", r.Method, r.URL.Path, dialAddr, scheme, safeErr))
			if isCurrentGen(gen) {
				updateStatusForGen(gen, func(s *statusSnapshot) {
					s.LastError = safeErr
				})
				go pokeNetworkInternal(4*time.Second, "proxy_error")
			}
			http.Error(w, "tsnet proxy error: "+safeErr, http.StatusBadGateway)
		},
	}

	httpSrv := &http.Server{
		Handler:           newLocalAuthMiddleware(proxyPort, localTok, newInternalPathGuardMiddleware(rp)),
		ReadHeaderTimeout: 10 * time.Second,
	}

	bridgeMu.Lock()
	if bridgeGen != gen {
		bridgeMu.Unlock()
		cancel()
		_ = ln.Close()
		if reusedSrv == nil {
			if tsCancel != nil {
				tsCancel()
			}
			_ = srv.Close()
		}
		return -1
	}
	bridgeServer = srv
	bridgeTsStateDir = stateDir
	bridgeTsHostname = hostname
	if reusedSrv == nil {
		bridgeTsCancel = tsCancel
	}
	bridgeProxy = httpSrv
	bridgeTransport = transport
	bridgeCancel = cancel
	bridgeLocalToken = localTok
	initState := "starting"
	initIP := ""
	initAuthURL := ""
	initLastLog := ""
	initLastErr := ""
	if reusedSrv != nil {
		// Read latest WatchIPNBus fields under bridgeMu so any update during unlock window is preserved.
		initState = bridgeStatus.State
		if initState == "" {
			initState = "starting"
		}
		initIP = bridgeStatus.TailscaleIP
		initAuthURL = bridgeStatus.AuthURL
		initLastLog = bridgeStatus.LastLog
		if initState == "error" {
			initLastErr = bridgeStatus.LastError
		}
	}
	bridgeStatus = statusSnapshot{
		Epoch:       epoch,
		Mode:        "tsnet",
		State:       initState,
		AuthURL:     initAuthURL,
		TailscaleIP: initIP,
		Hostname:    hostname,
		ProxyPort:   proxyPort,
		TargetAddr:  targetAddr,
		TargetHost:  targetHost,
		Scheme:      scheme,
		DialAddr:    dialAddr,
		LastError:   initLastErr,
		LastLog:     initLastLog,
	}
	bridgeMu.Unlock()
	appendDiagLog("bridge", fmt.Sprintf("tsnet_start epoch=%d reused=%v hostname=%s scheme=%s dial=%s host=%s proxyPort=%d", epoch, reusedSrv != nil, hostname, scheme, dialAddr, targetHost, proxyPort))

	go func() {
		_ = httpSrv.Serve(ln)
	}()

	if reusedSrv != nil {
		return C.int(proxyPort)
	}

	go func() {
		if err := srv.Start(); err != nil {
			updateStatusForTsnetServer(srv, func(s *statusSnapshot) {
				s.State = "error"
				s.LastError = "tsnet.Start: " + redactTsnetText(err.Error())
			})
			return
		}
		lc, err := srv.LocalClient()
		if err != nil {
			updateStatusForTsnetServer(srv, func(s *statusSnapshot) {
				s.State = "error"
				s.LastError = "LocalClient: " + redactTsnetText(err.Error())
			})
			return
		}
		watcher, err := lc.WatchIPNBus(tsCtx, ipn.NotifyInitialState)
		if err != nil {
			updateStatusForTsnetServer(srv, func(s *statusSnapshot) {
				s.State = "error"
				s.LastError = "WatchIPNBus: " + redactTsnetText(err.Error())
			})
			return
		}
		defer watcher.Close()

		consecutiveErrs := 0
		for {
			n, err := watcher.Next()
			if err != nil {
				if tsCtx.Err() != nil {
					return
				}
				consecutiveErrs++
				safeErr := redactTsnetText(err.Error())
				updateStatusForTsnetServer(srv, func(s *statusSnapshot) {
					s.LastError = "WatchIPNBus next: " + safeErr
					if consecutiveErrs >= 10 {
						s.State = "error"
					}
				})
				if consecutiveErrs >= 10 {
					return
				}
				time.Sleep(time.Second)
				continue
			}
			consecutiveErrs = 0
			updateStatusForTsnetServer(srv, func(s *statusSnapshot) {
				if n.BrowseToURL != nil && *n.BrowseToURL != "" {
					s.AuthURL = *n.BrowseToURL
					s.State = "needs_login"
				}
				if n.State != nil {
					switch *n.State {
					case ipn.NeedsLogin:
						s.State = "needs_login"
					case ipn.Running:
						s.State = "running"
						s.AuthURL = ""
						s.LastError = ""
					case ipn.Starting:
						if s.State != "needs_login" {
							s.State = "starting"
						}
					case ipn.Stopped:
						s.State = "stopped"
					}
				}
				if n.NetMap != nil && n.NetMap.SelfNode.Valid() {
					addrs := n.NetMap.SelfNode.Addresses()
					for i := 0; i < addrs.Len(); i++ {
						ip := addrs.At(i).Addr()
						if ip.Is4() {
							s.TailscaleIP = ip.String()
							break
						}
					}
				}
			})
		}
	}()

	return C.int(proxyPort)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func main() {}
