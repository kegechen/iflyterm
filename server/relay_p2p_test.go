package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kegechen/iflyterm/p2p"
	"github.com/quic-go/quic-go"
	"wt-mirror/internal/relayproto"
)

func TestP2PModuleCompat(t *testing.T) {
	cfg := p2p.NewQUICConfig()
	if cfg.MaxIncomingStreams != 256 || !cfg.DisablePathMTUDiscovery {
		t.Fatalf("unexpected p2p QUIC config: %+v", cfg)
	}
	if p2p.ALPN != "tailterm-p2p/1" {
		t.Fatalf("unexpected p2p ALPN: %q", p2p.ALPN)
	}
}

func newTestP2PRelayManager(t *testing.T) (*RelayManager, *relayproto.Identity) {
	t.Helper()
	stateDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)
	t.Setenv("WT_MIRROR_STATE_DIR", stateDir)
	t.Setenv("LOCALAPPDATA", stateDir)
	t.Setenv("IFLYTERM_P2P_MODE", "")
	t.Setenv("IFLYTERM_STUN_SERVERS", "")

	pcID, err := relayproto.LoadOrCreateIdentity(
		filepath.Join(stateDir, "pc.key"),
		filepath.Join(stateDir, "pc.crt"),
		"test-pc",
	)
	if err != nil {
		t.Fatalf("create pc identity: %v", err)
	}
	mgr, err := NewRelayManager(pcID, nil)
	if err != nil {
		t.Fatalf("NewRelayManager: %v", err)
	}
	t.Cleanup(func() {
		mgr.Stop()
	})
	return mgr, pcID
}

func addTestAuthorizedDevice(t *testing.T, mgr *RelayManager, name string) (*relayproto.Identity, *AuthorizedDevice) {
	t.Helper()
	dir := t.TempDir()
	devID, err := relayproto.LoadOrCreateIdentity(
		filepath.Join(dir, name+".key"),
		filepath.Join(dir, name+".crt"),
		name,
	)
	if err != nil {
		t.Fatalf("create device identity %s: %v", name, err)
	}
	dev := &AuthorizedDevice{
		DeviceID:   "dev_" + name,
		DeviceFP:   devID.SPKIFP,
		DeviceName: name,
		PairedAt:   time.Now().UTC(),
		LastSeen:   time.Now().UTC(),
		Revoked:    false,
	}
	mgr.authMu.Lock()
	mgr.devices[dev.DeviceFP] = dev
	saveErr := withRelayStoreLock(func() error {
		return saveAuthorizedDevicesMapLocked(mgr.devices)
	})
	mgr.authMu.Unlock()
	if saveErr != nil {
		t.Fatalf("persist test device: %v", saveErr)
	}
	return devID, dev
}

// detectReachableLocalLANIP tries to find a real RFC1918 IPv4 address on this host
// that can send and receive UDP packets locally. If unavailable (e.g. isolated loopback-only
// test container), it returns "" so callers can fall back to loopback test hooks.
func detectReachableLocalLANIP() string {
	probeConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return ""
	}
	defer probeConn.Close()
	port := probeConn.LocalAddr().(*net.UDPAddr).Port

	cands := p2p.CollectLocalLANCandidates(port, 4)
	for _, c := range cands {
		addr, err := c.UDPAddr()
		if err != nil {
			continue
		}
		sender, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
		if err != nil {
			continue
		}
		msg := []byte("iflyterm-p2p-lan-probe")
		_, _ = sender.WriteToUDP(msg, addr)
		_ = probeConn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		buf := make([]byte, 64)
		n, _, rerr := probeConn.ReadFromUDP(buf)
		_ = sender.Close()
		if rerr == nil && string(buf[:n]) == string(msg) {
			return c.IP
		}
	}
	return ""
}

// configureTestP2PNetwork sets up the manager for reliable local E2E testing.
// When a real RFC1918 LAN IPv4 is reachable on the host, it uses the production
// candidate collector & filter with zero hooks; otherwise it binds 127.0.0.1 with test hooks.
func configureTestP2PNetwork(t *testing.T, mgr *RelayManager) (clientBindIP string, clientCandIP string) {
	t.Helper()
	if lanIP := detectReachableLocalLANIP(); lanIP != "" {
		return "0.0.0.0", lanIP
	}
	// Fallback for isolated loopback-only environments.
	mgr.p2pBindIP = "127.0.0.1"
	mgr.p2pLocalCandsFn = func(port int) []p2p.Candidate {
		return []p2p.Candidate{{Type: p2p.CandidateLAN, IP: "127.0.0.1", Port: port, Prio: 100}}
	}
	mgr.p2pFilterTgtFn = func(cands []p2p.Candidate) []p2p.PunchTarget {
		var out []p2p.PunchTarget
		for _, c := range cands {
			if c.Type != p2p.CandidateLAN || c.Port <= 0 || c.Port > 65535 {
				continue
			}
			ip := net.ParseIP(c.IP).To4()
			if ip == nil {
				continue
			}
			out = append(out, p2p.PunchTarget{
				Addr:  &net.UDPAddr{IP: ip, Port: c.Port},
				IsLAN: true,
			})
		}
		return out
	}
	return "127.0.0.1", "127.0.0.1"
}

func makeTestNegotiateReq(t *testing.T, ip string, port int) p2p.NegotiateRequest {
	t.Helper()
	attemptID, err := p2p.GenerateAttemptID()
	if err != nil {
		t.Fatalf("GenerateAttemptID: %v", err)
	}
	secret, err := p2p.GeneratePunchSecret()
	if err != nil {
		t.Fatalf("GeneratePunchSecret: %v", err)
	}
	return p2p.NegotiateRequest{
		ProtoVer:    p2p.ProtoVersion,
		AttemptID:   attemptID,
		PunchSecret: secret,
		ALPN:        p2p.ALPN,
		Mode:        p2p.ModeLANOnly,
		NATType:     p2p.NATUnknown,
		Candidates: []p2p.Candidate{
			{Type: p2p.CandidateLAN, IP: ip, Port: port, Prio: 100},
		},
	}
}

func withRelayCtx(req *http.Request, auth RelayAuthContext) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), relayDeviceCtxKey, auth))
}

func newTestRelayHTTPStack(t *testing.T, mgr *RelayManager) (securedHandler http.Handler, relayHandler http.Handler, relaySrv *http.Server) {
	t.Helper()
	mux := http.NewServeMux()
	checkAuth := newWebCheckAuth("secret-local-token", false, false, nil, mgr)
	mux.HandleFunc("/api/test-biz", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		ra, _ := RelayAuthFromContext(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":        true,
			"device_id": ra.MobileDeviceID,
			"transport": ra.Transport,
		})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if !checkAuth(w, r) {
			return
		}
		_, _ = w.Write([]byte("root"))
	})

	secured := withSecurityHeaders(mux)
	wrapped := wrapRelayInternalHandler(mgr, secured)
	srv := &http.Server{
		Handler:           wrapped,
		ConnContext:       InjectRelayConnContext,
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    64 * 1024,
	}
	go func() {
		_ = srv.Serve(mgr.Listener())
	}()
	t.Cleanup(func() {
		_ = srv.Close()
	})
	return secured, wrapped, srv
}

type p2pClientSession struct {
	qConn      *quic.Conn
	tr         *quic.Transport
	demux      *p2p.DemuxPacketConn
	httpClient *http.Client
}

func (c *p2pClientSession) close() {
	if c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
	if c.qConn != nil {
		_ = c.qConn.CloseWithError(0, "test client close")
	}
	if c.tr != nil {
		_ = c.tr.Close()
	}
	if c.demux != nil {
		_ = c.demux.Close()
	}
}

func establishTestP2PClient(
	t *testing.T,
	mgr *RelayManager,
	relayHandler http.Handler,
	pcID *relayproto.Identity,
	devID *relayproto.Identity,
	dev *AuthorizedDevice,
	clientBindIP string,
	clientCandIP string,
) *p2pClientSession {
	t.Helper()

	bindAddr := &net.UDPAddr{IP: net.ParseIP(clientBindIP), Port: 0}
	cliUDP, err := net.ListenUDP("udp4", bindAddr)
	if err != nil {
		t.Fatalf("client listen udp: %v", err)
	}
	cliDemux := p2p.NewDemuxPacketConn(cliUDP)
	cliPort := cliUDP.LocalAddr().(*net.UDPAddr).Port

	negReq := makeTestNegotiateReq(t, clientCandIP, cliPort)
	reqBody, _ := json.Marshal(negReq)

	httpReq := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(reqBody))
	httpReq.Host = p2p.SignalHost
	httpReq = withRelayCtx(httpReq, RelayAuthContext{
		MobileDeviceID: dev.DeviceID,
		MobileDeviceFP: dev.DeviceFP,
		Transport:      RelayTransportMobileRelay,
	})
	rec := httptest.NewRecorder()
	relayHandler.ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusOK {
		_ = cliDemux.Close()
		t.Fatalf("negotiate failed: status=%d body=%s", rec.Code, rec.Body.String())
	}

	var negResp p2p.NegotiateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &negResp); err != nil {
		_ = cliDemux.Close()
		t.Fatalf("unmarshal negotiate response: %v (body=%s)", err, rec.Body.String())
	}
	if !negResp.OK || len(negResp.Candidates) == 0 {
		_ = cliDemux.Close()
		t.Fatalf("expected OK negotiate response with candidates, got %+v", negResp)
	}
	if negResp.AttemptID != negReq.AttemptID || negResp.ALPN != p2p.ALPN {
		_ = cliDemux.Close()
		t.Fatalf("unexpected negotiate response fields: %+v", negResp)
	}

	var targets []p2p.PunchTarget
	for _, c := range negResp.Candidates {
		ip := net.ParseIP(c.IP).To4()
		if ip == nil || c.Port <= 0 {
			continue
		}
		targets = append(targets, p2p.PunchTarget{
			Addr:  &net.UDPAddr{IP: ip, Port: c.Port},
			IsLAN: c.Type == p2p.CandidateLAN,
		})
	}
	if len(targets) == 0 {
		_ = cliDemux.Close()
		t.Fatalf("no usable server targets from response: %+v", negResp.Candidates)
	}

	secret, err := p2p.DecodePunchSecret(negReq.PunchSecret)
	if err != nil {
		_ = cliDemux.Close()
		t.Fatalf("DecodePunchSecret: %v", err)
	}
	attemptIDRaw, err := p2p.DecodeAttemptID(negReq.AttemptID)
	if err != nil {
		_ = cliDemux.Close()
		t.Fatalf("DecodeAttemptID: %v", err)
	}

	punchSess, err := p2p.NewPunchSession(p2p.PunchConfig{
		Demux:     cliDemux,
		Targets:   targets,
		Secret:    secret,
		AttemptID: attemptIDRaw,
		IsClient:  true,
	})
	if err != nil {
		_ = cliDemux.Close()
		t.Fatalf("NewPunchSession: %v", err)
	}

	punchCtx, punchCancel := context.WithTimeout(context.Background(), 3*time.Second)
	res, err := punchSess.Run(punchCtx)
	punchCancel()
	if err != nil {
		_ = cliDemux.Close()
		t.Fatalf("client punch failed: %v", err)
	}

	cliTLS, err := p2p.BuildClientTLSConfig(devID.Cert, p2p.VerifyPeerSPKI(pcID.SPKIFP))
	if err != nil {
		_ = cliDemux.Close()
		t.Fatalf("BuildClientTLSConfig: %v", err)
	}
	cliTr := &quic.Transport{Conn: cliDemux}
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 3*time.Second)
	qConn, err := cliTr.Dial(dialCtx, res.RemoteAddr, cliTLS, p2p.NewQUICConfig())
	dialCancel()
	if err != nil {
		_ = cliTr.Close()
		_ = cliDemux.Close()
		t.Fatalf("quic dial failed: %v", err)
	}

	httpClient := &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: false,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				st, serr := qConn.OpenStreamSync(ctx)
				if serr != nil {
					return nil, serr
				}
				return p2p.NewQUICStreamConn(qConn, st), nil
			},
		},
		Timeout: 3 * time.Second,
	}

	return &p2pClientSession{
		qConn:      qConn,
		tr:         cliTr,
		demux:      cliDemux,
		httpClient: httpClient,
	}
}

func TestRelayP2PWrapperIsolationAndValidation(t *testing.T) {
	mgr, _ := newTestP2PRelayManager(t)
	_, dev := addTestAuthorizedDevice(t, mgr, "phone1")
	securedHandler, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
	_, clientCandIP := configureTestP2PNetwork(t, mgr)

	validReq := makeTestNegotiateReq(t, clientCandIP, 54321)
	validBody, _ := json.Marshal(validReq)
	relayAuth := RelayAuthContext{MobileDeviceID: dev.DeviceID, MobileDeviceFP: dev.DeviceFP, Transport: RelayTransportMobileRelay}
	p2pAuth := RelayAuthContext{MobileDeviceID: dev.DeviceID, MobileDeviceFP: dev.DeviceFP, Transport: RelayTransportMobileP2P}

	// 1. Shared securedHandler (local/Tailscale/LAN srv) MUST return 404 for /_iflyterm/p2p/*
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, p2p.SignalPath},
		{http.MethodGet, p2p.PingPath},
	} {
		req := httptest.NewRequest(tc.method, "http://"+p2p.SignalHost+tc.path, bytes.NewReader(validBody))
		req.Host = p2p.SignalHost
		rec := httptest.NewRecorder()
		securedHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("shared securedHandler %s %s: expected 404, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// 2. relayHTTP wrapper returns 404 for unknown /_iflyterm/* or traversal paths
	for _, badPath := range []string{
		"/_iflyterm/other",
		"/_iflyterm/p2p/unknown",
		"/_iflyterm/p2p/negotiate/",
		"/foo/../_iflyterm/p2p/negotiate",
		"/_iflyterm",
	} {
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+badPath, bytes.NewReader(validBody))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, relayAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("bad namespace path %q: expected 404, got %d", badPath, rec.Code)
		}
	}

	// 3. Missing RelayAuthContext -> 403
	{
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(validBody))
		req.Host = p2p.SignalHost
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("missing auth: expected 403, got %d", rec.Code)
		}
	}

	// 4. Unauthorized device -> 403
	{
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(validBody))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, RelayAuthContext{MobileDeviceID: "dev_fake", MobileDeviceFP: strings.Repeat("a", 64), Transport: RelayTransportMobileRelay})
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("unauthorized device: expected 403, got %d", rec.Code)
		}
	}

	// 5. Wrong Host header -> 403
	for _, badHost := range []string{"tailterm.relay.local", "127.0.0.1:7681", "p2p-signal.tailterm.internal:80"} {
		req := httptest.NewRequest(http.MethodPost, "http://"+badHost+p2p.SignalPath, bytes.NewReader(validBody))
		req.Host = badHost
		req = withRelayCtx(req, relayAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("wrong host %q: expected 403, got %d", badHost, rec.Code)
		}
	}

	// 6. Non-empty Origin or Sec-Fetch-Site headers -> 403
	for _, hdr := range []struct{ k, v string }{
		{"Origin", "http://127.0.0.1:7681"},
		{"Sec-Fetch-Site", "same-origin"},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(validBody))
		req.Host = p2p.SignalHost
		req.Header.Set(hdr.k, hdr.v)
		req = withRelayCtx(req, relayAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("header %s=%s: expected 403, got %d", hdr.k, hdr.v, rec.Code)
		}
	}

	// 7. Re-entering negotiate over P2P transport -> 409 Conflict
	{
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(validBody))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, p2pAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("negotiate via p2p: expected 409, got %d", rec.Code)
		}
	}

	// 8. Ping over relay transport -> 403; ping over p2p transport -> 200 OK + transport=p2p
	{
		req := httptest.NewRequest(http.MethodGet, "http://"+p2p.SignalHost+p2p.PingPath, nil)
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, relayAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("ping via relay: expected 403, got %d", rec.Code)
		}

		req2 := httptest.NewRequest(http.MethodGet, "http://"+p2p.SignalHost+p2p.PingPath, nil)
		req2.Host = p2p.SignalHost
		req2 = withRelayCtx(req2, p2pAuth)
		rec2 := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("ping via p2p: expected 200, got %d (%s)", rec2.Code, rec2.Body.String())
		}
		var pingResp map[string]any
		if err := json.Unmarshal(rec2.Body.Bytes(), &pingResp); err != nil {
			t.Fatalf("unmarshal ping resp: %v", err)
		}
		if pingResp["ok"] != true || pingResp["transport"] != "p2p" {
			t.Fatalf("unexpected ping body: %+v", pingResp)
		}
	}

	// 9. Wrong HTTP methods -> 405
	{
		req := httptest.NewRequest(http.MethodGet, "http://"+p2p.SignalHost+p2p.SignalPath, nil)
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, relayAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET negotiate: expected 405, got %d", rec.Code)
		}

		req2 := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.PingPath, nil)
		req2.Host = p2p.SignalHost
		req2 = withRelayCtx(req2, p2pAuth)
		rec2 := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST ping: expected 405, got %d", rec2.Code)
		}
	}

	// 10. Body > 4096 bytes -> 413 Request Entity Too Large
	{
		oversized := bytes.Repeat([]byte("a"), p2p.MaxNegotiateBodyBytes+100)
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(oversized))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, relayAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized body: expected 413, got %d", rec.Code)
		}
	}

	// 11. IFLYTERM_P2P_MODE=off -> 200 OK with ok=false, error_code=disabled
	{
		t.Setenv("IFLYTERM_P2P_MODE", "off")
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(validBody))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, relayAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("mode=off: expected 200, got %d", rec.Code)
		}
		var resp p2p.NegotiateResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal mode=off resp: %v", err)
		}
		if resp.OK || resp.ErrorCode != "disabled" {
			t.Fatalf("mode=off: expected ok=false error_code=disabled, got %+v", resp)
		}
		t.Setenv("IFLYTERM_P2P_MODE", "")
	}

	// 12. Phase 1 rejects non-LAN / invalid candidates (only accepts valid RFC1918 LAN IPv4)
	{
		mgr.p2pFilterTgtFn = nil
		badCandsReq := makeTestNegotiateReq(t, "192.168.1.20", 50000)
		badCandsReq.Candidates = []p2p.Candidate{
			{Type: p2p.CandidateLAN, IP: "127.0.0.1", Port: 50000, Prio: 100},
			{Type: p2p.CandidateSrflx, IP: "203.0.113.10", Port: 50000, Prio: 50},
		}
		b, _ := json.Marshal(badCandsReq)
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(b))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, relayAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("bad candidates: expected 200, got %d", rec.Code)
		}
		var resp p2p.NegotiateResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal bad candidates resp: %v", err)
		}
		if resp.OK || resp.ErrorCode != "no_candidates" {
			t.Fatalf("bad candidates: expected ok=false error_code=no_candidates, got %+v", resp)
		}
	}

	// 13. Per-device rate limiting (cooldown) -> 429 Too Many Requests
	{
		_, candIP := configureTestP2PNetwork(t, mgr)
		mgr.p2pPunchTimeout = 400 * time.Millisecond
		mgr.p2pCooldown = 2 * time.Second

		r1 := makeTestNegotiateReq(t, candIP, 54321)
		b1, _ := json.Marshal(r1)
		req1 := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(b1))
		req1.Host = p2p.SignalHost
		req1 = withRelayCtx(req1, relayAuth)
		rec1 := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec1, req1)
		if rec1.Code != http.StatusOK {
			t.Fatalf("first negotiate expected 200, got %d (%s)", rec1.Code, rec1.Body.String())
		}

		r2 := makeTestNegotiateReq(t, candIP, 54322)
		b2, _ := json.Marshal(r2)
		req2 := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(b2))
		req2.Host = p2p.SignalHost
		req2 = withRelayCtx(req2, relayAuth)
		rec2 := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusTooManyRequests {
			t.Fatalf("second immediate negotiate expected 429, got %d (%s)", rec2.Code, rec2.Body.String())
		}
		var resp2 p2p.NegotiateResponse
		_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
		if resp2.ErrorCode != "rate_limited" {
			t.Fatalf("expected error_code=rate_limited, got %+v", resp2)
		}
	}
}

func TestRelayP2PEndToEndNegotiatePunchQUICAndHTTP(t *testing.T) {
	mgr, pcID := newTestP2PRelayManager(t)
	devID, dev := addTestAuthorizedDevice(t, mgr, "e2ephone")
	_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
	clientBindIP, clientCandIP := configureTestP2PNetwork(t, mgr)

	cli := establishTestP2PClient(t, mgr, relayHandler, pcID, devID, dev, clientBindIP, clientCandIP)
	defer cli.close()

	// 1. 1-RTT probe GET /_iflyterm/p2p/ping over QUIC P2P stream -> 200 OK
	pingReq, err := http.NewRequest(http.MethodGet, "http://"+p2p.SignalHost+p2p.PingPath, nil)
	if err != nil {
		t.Fatalf("build ping req: %v", err)
	}
	pingResp, err := cli.httpClient.Do(pingReq)
	if err != nil {
		t.Fatalf("ping over p2p failed: %v", err)
	}
	pingBody, _ := io.ReadAll(pingResp.Body)
	_ = pingResp.Body.Close()
	if pingResp.StatusCode != http.StatusOK {
		t.Fatalf("ping status=%d body=%s", pingResp.StatusCode, string(pingBody))
	}
	var pingJSON map[string]any
	if err := json.Unmarshal(pingBody, &pingJSON); err != nil {
		t.Fatalf("unmarshal ping JSON: %v", err)
	}
	if pingJSON["ok"] != true || pingJSON["transport"] != "p2p" {
		t.Fatalf("unexpected ping payload: %+v", pingJSON)
	}

	// 2. Normal business HTTP request over QUIC P2P stream passes newWebCheckAuth without --allow-lan / --no-auth
	bizReq, err := http.NewRequest(http.MethodGet, "http://tailterm.relay.local/api/test-biz", nil)
	if err != nil {
		t.Fatalf("build biz req: %v", err)
	}
	bizResp, err := cli.httpClient.Do(bizReq)
	if err != nil {
		t.Fatalf("biz request over p2p failed: %v", err)
	}
	bizBody, _ := io.ReadAll(bizResp.Body)
	_ = bizResp.Body.Close()
	if bizResp.StatusCode != http.StatusOK {
		t.Fatalf("biz status=%d body=%s", bizResp.StatusCode, string(bizBody))
	}
	var bizJSON map[string]any
	if err := json.Unmarshal(bizBody, &bizJSON); err != nil {
		t.Fatalf("unmarshal biz JSON: %v", err)
	}
	if bizJSON["ok"] != true || bizJSON["device_id"] != dev.DeviceID || bizJSON["transport"] != string(RelayTransportMobileP2P) {
		t.Fatalf("unexpected biz response: %+v", bizJSON)
	}

	// 3. Attempting to call /_iflyterm/p2p/negotiate over the P2P QUIC stream is rejected with 409 Conflict
	renegBody, _ := json.Marshal(makeTestNegotiateReq(t, clientCandIP, 55555))
	renegReq, _ := http.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(renegBody))
	renegResp, err := cli.httpClient.Do(renegReq)
	if err != nil {
		t.Fatalf("reneg request error: %v", err)
	}
	_ = renegResp.Body.Close()
	if renegResp.StatusCode != http.StatusConflict {
		t.Fatalf("negotiate over p2p expected 409, got %d", renegResp.StatusCode)
	}

	// 4. Verify independent P2P session accounting (decoupled from Relay ActiveSessions)
	active, inFlight := mgr.P2PStats()
	if active != 1 || inFlight != 0 {
		t.Fatalf("expected P2PStats=(1,0), got (%d,%d)", active, inFlight)
	}
	snap := mgr.Status()
	if snap.ActiveP2PSessions != 1 || snap.ActiveSessions != 0 {
		t.Fatalf("expected Status ActiveP2PSessions=1 ActiveSessions=0, got %+v", snap)
	}
}

func TestRelayP2PRejectsUnauthorizedAndWrongCert(t *testing.T) {
	mgr, pcID := newTestP2PRelayManager(t)
	_, devA := addTestAuthorizedDevice(t, mgr, "devA")
	devBID, _ := addTestAuthorizedDevice(t, mgr, "devB")
	_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
	clientBindIP, clientCandIP := configureTestP2PNetwork(t, mgr)
	mgr.p2pPunchTimeout = 1500 * time.Millisecond

	cliUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(clientBindIP), Port: 0})
	if err != nil {
		t.Fatalf("client udp: %v", err)
	}
	cliDemux := p2p.NewDemuxPacketConn(cliUDP)
	defer cliDemux.Close()
	cliPort := cliUDP.LocalAddr().(*net.UDPAddr).Port

	// Negotiate as device A
	negReq := makeTestNegotiateReq(t, clientCandIP, cliPort)
	reqBody, _ := json.Marshal(negReq)
	httpReq := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(reqBody))
	httpReq.Host = p2p.SignalHost
	httpReq = withRelayCtx(httpReq, RelayAuthContext{
		MobileDeviceID: devA.DeviceID,
		MobileDeviceFP: devA.DeviceFP,
		Transport:      RelayTransportMobileRelay,
	})
	rec := httptest.NewRecorder()
	relayHandler.ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("negotiate failed: %d %s", rec.Code, rec.Body.String())
	}
	var negResp p2p.NegotiateResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &negResp)
	if !negResp.OK || len(negResp.Candidates) == 0 {
		t.Fatalf("unexpected negotiate response: %+v", negResp)
	}

	// Complete UDP punch
	secret, _ := p2p.DecodePunchSecret(negReq.PunchSecret)
	attemptIDRaw, _ := p2p.DecodeAttemptID(negReq.AttemptID)
	srvIP := net.ParseIP(negResp.Candidates[0].IP).To4()
	srvTarget := &net.UDPAddr{IP: srvIP, Port: negResp.Candidates[0].Port}

	ps, err := p2p.NewPunchSession(p2p.PunchConfig{
		Demux:     cliDemux,
		Targets:   []p2p.PunchTarget{{Addr: srvTarget, IsLAN: true}},
		Secret:    secret,
		AttemptID: attemptIDRaw,
		IsClient:  true,
	})
	if err != nil {
		t.Fatalf("NewPunchSession: %v", err)
	}
	pCtx, pCancel := context.WithTimeout(context.Background(), 2*time.Second)
	res, err := ps.Run(pCtx)
	pCancel()
	if err != nil {
		t.Fatalf("punch failed: %v", err)
	}

	// Attempt QUIC dial presenting device B's certificate (mismatched SPKI vs device A)
	wrongTLS, err := p2p.BuildClientTLSConfig(devBID.Cert, p2p.VerifyPeerSPKI(pcID.SPKIFP))
	if err != nil {
		t.Fatalf("BuildClientTLSConfig: %v", err)
	}
	cliTr := &quic.Transport{Conn: cliDemux}
	defer cliTr.Close()

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 2*time.Second)
	qConn, dialErr := cliTr.Dial(dialCtx, res.RemoteAddr, wrongTLS, p2p.NewQUICConfig())
	dialCancel()
	if dialErr == nil {
		defer qConn.CloseWithError(0, "wrong cert cleanup")
		// In TLS 1.3 QUIC, client Dial can return before server's CRYPTO_ERROR arrives;
		// opening/reading a stream or waiting on context must fail promptly.
		select {
		case <-qConn.Context().Done():
		case <-time.After(2 * time.Second):
			t.Fatal("expected QUIC connection with mismatched client certificate to be rejected by server")
		}
	}

	active, _ := mgr.P2PStats()
	if active != 0 {
		t.Fatalf("expected 0 active P2P sessions after wrong cert, got %d", active)
	}
}

func TestRelayP2PRevokeAndStopTerminateInFlightAndActive(t *testing.T) {
	t.Run("revoke_aborts_inflight_punch", func(t *testing.T) {
		mgr, _ := newTestP2PRelayManager(t)
		_, dev := addTestAuthorizedDevice(t, mgr, "rev_inflight")
		_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
		_, clientCandIP := configureTestP2PNetwork(t, mgr)
		mgr.p2pPunchTimeout = 4 * time.Second

		// Send negotiate pointing to an unused port so PC stays in-flight punching.
		negReq := makeTestNegotiateReq(t, clientCandIP, 59991)
		body, _ := json.Marshal(negReq)
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, RelayAuthContext{MobileDeviceID: dev.DeviceID, MobileDeviceFP: dev.DeviceFP, Transport: RelayTransportMobileRelay})
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("negotiate failed: %d %s", rec.Code, rec.Body.String())
		}
		if _, inFlight := mgr.P2PStats(); inFlight != 1 {
			t.Fatalf("expected inFlight=1, got %d", inFlight)
		}

		// RevokeDevice must cancel and wait for the in-flight punch immediately.
		start := time.Now()
		if _, err := mgr.RevokeDevice(dev.DeviceFP); err != nil {
			t.Fatalf("RevokeDevice: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
			t.Fatalf("RevokeDevice took too long to cancel in-flight punch: %v", elapsed)
		}
		active, inFlight := mgr.P2PStats()
		if active != 0 || inFlight != 0 {
			t.Fatalf("expected P2PStats=(0,0) after revoke, got (%d,%d)", active, inFlight)
		}
	})

	t.Run("revoke_kills_active_p2p_immediately", func(t *testing.T) {
		mgr, pcID := newTestP2PRelayManager(t)
		devID, dev := addTestAuthorizedDevice(t, mgr, "rev_active")
		_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
		clientBindIP, clientCandIP := configureTestP2PNetwork(t, mgr)

		cli := establishTestP2PClient(t, mgr, relayHandler, pcID, devID, dev, clientBindIP, clientCandIP)
		defer cli.close()

		// Confirm link is healthy first.
		pingReq, _ := http.NewRequest(http.MethodGet, "http://"+p2p.SignalHost+p2p.PingPath, nil)
		resp, err := cli.httpClient.Do(pingReq)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("pre-revoke ping failed: err=%v resp=%v", err, resp)
		}
		_ = resp.Body.Close()

		// Revoke device -> active P2P QUIC connection must close immediately.
		if _, err := mgr.RevokeDevice(dev.DeviceFP); err != nil {
			t.Fatalf("RevokeDevice: %v", err)
		}

		select {
		case <-cli.qConn.Context().Done():
		case <-time.After(2 * time.Second):
			t.Fatal("client QUIC connection was not closed promptly after RevokeDevice")
		}

		// Subsequent request must fail immediately.
		pingReq2, _ := http.NewRequest(http.MethodGet, "http://"+p2p.SignalHost+p2p.PingPath, nil)
		if resp2, err2 := cli.httpClient.Do(pingReq2); err2 == nil {
			_ = resp2.Body.Close()
			t.Fatalf("expected error on revoked P2P link, got status=%d", resp2.StatusCode)
		}

		active, inFlight := mgr.P2PStats()
		if active != 0 || inFlight != 0 {
			t.Fatalf("expected P2PStats=(0,0) after active revoke, got (%d,%d)", active, inFlight)
		}
	})

	t.Run("stop_terminates_active_and_inflight", func(t *testing.T) {
		mgr, pcID := newTestP2PRelayManager(t)
		dev1ID, dev1 := addTestAuthorizedDevice(t, mgr, "stop_dev1")
		_, dev2 := addTestAuthorizedDevice(t, mgr, "stop_dev2")
		_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
		clientBindIP, clientCandIP := configureTestP2PNetwork(t, mgr)
		mgr.p2pPunchTimeout = 4 * time.Second

		cli := establishTestP2PClient(t, mgr, relayHandler, pcID, dev1ID, dev1, clientBindIP, clientCandIP)
		defer cli.close()

		// Also start an in-flight attempt for dev2.
		negReq := makeTestNegotiateReq(t, clientCandIP, 59992)
		body, _ := json.Marshal(negReq)
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, RelayAuthContext{MobileDeviceID: dev2.DeviceID, MobileDeviceFP: dev2.DeviceFP, Transport: RelayTransportMobileRelay})
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("dev2 negotiate failed: %d", rec.Code)
		}

		// Under -race, server-side runP2PAttempt may need a few ms after client QUIC Dial
		// returns to promote dev1 from inFlight -> active.
		deadline := time.Now().Add(2 * time.Second)
		active, inFlight := mgr.P2PStats()
		for (active != 1 || inFlight != 1) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
			active, inFlight = mgr.P2PStats()
		}
		if active != 1 || inFlight != 1 {
			t.Fatalf("expected P2PStats=(1,1) before Stop, got (%d,%d)", active, inFlight)
		}

		start := time.Now()
		mgr.Stop()
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("Stop() took too long with active+inFlight P2P: %v", elapsed)
		}

		select {
		case <-cli.qConn.Context().Done():
		case <-time.After(2 * time.Second):
			t.Fatal("client QUIC connection was not closed after mgr.Stop()")
		}
		active, inFlight = mgr.P2PStats()
		if active != 0 || inFlight != 0 {
			t.Fatalf("expected P2PStats=(0,0) after Stop, got (%d,%d)", active, inFlight)
		}
	})
}

func TestRelayP2PPunchTimeoutQuotaAndReplacement(t *testing.T) {
	t.Run("default_limits_and_timeout_cleanup", func(t *testing.T) {
		mgr, _ := newTestP2PRelayManager(t)
		if mgr.p2pMaxTotal != 8 || mgr.p2pMaxInFlight != 4 || mgr.p2pPunchTimeout != 5*time.Second {
			t.Fatalf("unexpected default P2P limits: maxTotal=%d maxInFlight=%d punchTimeout=%v",
				mgr.p2pMaxTotal, mgr.p2pMaxInFlight, mgr.p2pPunchTimeout)
		}
		_, dev := addTestAuthorizedDevice(t, mgr, "timeout_dev")
		_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
		_, clientCandIP := configureTestP2PNetwork(t, mgr)

		// Shorten timeout for fast deterministic test while verifying cleanup.
		mgr.p2pPunchTimeout = 250 * time.Millisecond
		mgr.p2pCooldown = 0

		negReq := makeTestNegotiateReq(t, clientCandIP, 59993)
		body, _ := json.Marshal(negReq)
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, RelayAuthContext{MobileDeviceID: dev.DeviceID, MobileDeviceFP: dev.DeviceFP, Transport: RelayTransportMobileRelay})
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("negotiate failed: %d", rec.Code)
		}
		var resp p2p.NegotiateResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if !resp.OK || len(resp.Candidates) == 0 {
			t.Fatalf("expected ok response, got %+v", resp)
		}

		// Wait past timeout; inFlight must drop to 0 and resources must be released.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			active, inFlight := mgr.P2PStats()
			if active == 0 && inFlight == 0 {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		active, inFlight := mgr.P2PStats()
		t.Fatalf("timed out waiting for punch timeout cleanup: active=%d inFlight=%d", active, inFlight)
	})

	t.Run("global_inflight_and_active_quota_busy", func(t *testing.T) {
		mgr, pcID := newTestP2PRelayManager(t)
		_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
		clientBindIP, clientCandIP := configureTestP2PNetwork(t, mgr)
		mgr.p2pMaxInFlight = 2
		mgr.p2pMaxTotal = 2
		mgr.p2pPunchTimeout = 3 * time.Second
		mgr.p2pCooldown = 0

		// 1) In-flight cap (2): 3rd concurrent attempt returns busy
		for i := 0; i < 3; i++ {
			_, dev := addTestAuthorizedDevice(t, mgr, fmt.Sprintf("inf_%d", i))
			negReq := makeTestNegotiateReq(t, clientCandIP, 59910+i)
			body, _ := json.Marshal(negReq)
			req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
			req.Host = p2p.SignalHost
			req = withRelayCtx(req, RelayAuthContext{MobileDeviceID: dev.DeviceID, MobileDeviceFP: dev.DeviceFP, Transport: RelayTransportMobileRelay})
			rec := httptest.NewRecorder()
			relayHandler.ServeHTTP(rec, req)
			var resp p2p.NegotiateResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &resp)
			if i < 2 && !resp.OK {
				t.Fatalf("attempt %d expected OK, got %+v", i, resp)
			}
			if i == 2 && (resp.OK || resp.ErrorCode != "busy") {
				t.Fatalf("3rd in-flight attempt expected busy, got %+v", resp)
			}
		}

		// Cancel in-flight attempts by resetting with a fresh manager for active quota test
		mgr2, pcID2 := newTestP2PRelayManager(t)
		_ = pcID
		_, relayHandler2, _ := newTestRelayHTTPStack(t, mgr2)
		clientBindIP2, clientCandIP2 := configureTestP2PNetwork(t, mgr2)
		mgr2.p2pMaxTotal = 2
		mgr2.p2pCooldown = 0

		var clients []*p2pClientSession
		defer func() {
			for _, c := range clients {
				c.close()
			}
		}()

		for i := 0; i < 2; i++ {
			devID, dev := addTestAuthorizedDevice(t, mgr2, fmt.Sprintf("act_%d", i))
			c := establishTestP2PClient(t, mgr2, relayHandler2, pcID2, devID, dev, clientBindIP2, clientCandIP2)
			clients = append(clients, c)
		}

		// 3rd distinct device must receive busy because activeP2PSessions == p2pMaxTotal (2)
		_, dev3 := addTestAuthorizedDevice(t, mgr2, "act_2")
		negReq := makeTestNegotiateReq(t, clientCandIP2, 59930)
		body, _ := json.Marshal(negReq)
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, RelayAuthContext{MobileDeviceID: dev3.DeviceID, MobileDeviceFP: dev3.DeviceFP, Transport: RelayTransportMobileRelay})
		rec := httptest.NewRecorder()
		relayHandler2.ServeHTTP(rec, req)
		var resp p2p.NegotiateResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if resp.OK || resp.ErrorCode != "busy" {
			t.Fatalf("3rd distinct active device expected busy, got %+v", resp)
		}
		_ = clientBindIP
	})

	t.Run("same_device_new_p2p_replaces_old", func(t *testing.T) {
		mgr, pcID := newTestP2PRelayManager(t)
		devID, dev := addTestAuthorizedDevice(t, mgr, "replace_dev")
		_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
		clientBindIP, clientCandIP := configureTestP2PNetwork(t, mgr)
		mgr.p2pCooldown = 0
		mgr.p2pMaxTotal = 1 // Even when global cap is 1, same-device replacement must succeed.

		cli1 := establishTestP2PClient(t, mgr, relayHandler, pcID, devID, dev, clientBindIP, clientCandIP)
		defer cli1.close()

		// Confirm cli1 works
		req1, _ := http.NewRequest(http.MethodGet, "http://"+p2p.SignalHost+p2p.PingPath, nil)
		resp1, err := cli1.httpClient.Do(req1)
		if err != nil || resp1.StatusCode != http.StatusOK {
			t.Fatalf("cli1 ping failed: err=%v resp=%v", err, resp1)
		}
		_ = resp1.Body.Close()

		// Establish second P2P session for the SAME device -> replaces cli1
		cli2 := establishTestP2PClient(t, mgr, relayHandler, pcID, devID, dev, clientBindIP, clientCandIP)
		defer cli2.close()

		// Old session must be closed promptly
		select {
		case <-cli1.qConn.Context().Done():
		case <-time.After(2 * time.Second):
			t.Fatal("old P2P session was not closed after same-device replacement")
		}

		// New session must work cleanly
		req2, _ := http.NewRequest(http.MethodGet, "http://"+p2p.SignalHost+p2p.PingPath, nil)
		resp2, err := cli2.httpClient.Do(req2)
		if err != nil || resp2.StatusCode != http.StatusOK {
			t.Fatalf("cli2 ping failed: err=%v resp=%v", err, resp2)
		}
		_ = resp2.Body.Close()

		// Concurrent requests over cli2 succeed and active count remains strictly 1
		var wg sync.WaitGroup
		errCh := make(chan error, 4)
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, _ := http.NewRequest(http.MethodGet, "http://tailterm.relay.local/api/test-biz", nil)
				rp, err := cli2.httpClient.Do(r)
				if err != nil {
					errCh <- err
					return
				}
				_ = rp.Body.Close()
				if rp.StatusCode != http.StatusOK {
					errCh <- fmt.Errorf("unexpected status %d", rp.StatusCode)
				}
			}()
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("concurrent request on replacement session failed: %v", err)
		}

		active, inFlight := mgr.P2PStats()
		if active != 1 || inFlight != 0 {
			t.Fatalf("expected P2PStats=(1,0) after replacement, got (%d,%d)", active, inFlight)
		}
	})
}

func TestRelayP2PServerKeepRespondingUntilQUICAccept(t *testing.T) {
	mgr, pcID := newTestP2PRelayManager(t)
	devID, dev := addTestAuthorizedDevice(t, mgr, "keep_resp_dev")
	_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
	clientBindIP, clientCandIP := configureTestP2PNetwork(t, mgr)
	mgr.p2pPunchTimeout = 4 * time.Second
	mgr.p2pCooldown = 0

	cliUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(clientBindIP), Port: 0})
	if err != nil {
		t.Fatalf("client listen udp: %v", err)
	}
	cliDemux := p2p.NewDemuxPacketConn(cliUDP)
	defer cliDemux.Close()
	cliPort := cliUDP.LocalAddr().(*net.UDPAddr).Port

	negReq := makeTestNegotiateReq(t, clientCandIP, cliPort)
	reqBody, _ := json.Marshal(negReq)
	httpReq := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(reqBody))
	httpReq.Host = p2p.SignalHost
	httpReq = withRelayCtx(httpReq, RelayAuthContext{
		MobileDeviceID: dev.DeviceID,
		MobileDeviceFP: dev.DeviceFP,
		Transport:      RelayTransportMobileRelay,
	})
	rec := httptest.NewRecorder()
	relayHandler.ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("negotiate failed: %d %s", rec.Code, rec.Body.String())
	}
	var negResp p2p.NegotiateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &negResp); err != nil || !negResp.OK || len(negResp.Candidates) == 0 {
		t.Fatalf("unexpected negotiate response: err=%v resp=%+v", err, negResp)
	}

	srvIP := net.ParseIP(negResp.Candidates[0].IP).To4()
	srvAddr := &net.UDPAddr{IP: srvIP, Port: negResp.Candidates[0].Port}
	secret, err := p2p.DecodePunchSecret(negReq.PunchSecret)
	if err != nil {
		t.Fatalf("DecodePunchSecret: %v", err)
	}
	attemptIDRaw, err := p2p.DecodeAttemptID(negReq.AttemptID)
	if err != nil {
		t.Fatalf("DecodeAttemptID: %v", err)
	}

	// 1. Send a client ACK first (simulating the case where the server already sees client ACK,
	//    while the server's initial ACK burst back to the client was lost in transit).
	ackPkt, err := p2p.EncodePunch(secret, p2p.DirClientToServer, attemptIDRaw, p2p.FlagPunchAck, nil)
	if err != nil {
		t.Fatalf("EncodePunch ack: %v", err)
	}
	if _, err := cliDemux.WriteTo(ackPkt, srvAddr); err != nil {
		t.Fatalf("send initial ack: %v", err)
	}

	// Drain any initial burst packets and wait past the initial ACK burst window (~50ms) + rate-limit window.
	drainUntil := time.Now().Add(150 * time.Millisecond)
	for time.Now().Before(drainUntil) {
		select {
		case <-cliDemux.PunchChan():
		case <-time.After(15 * time.Millisecond):
		}
	}

	// 2. Retransmit a client REQ: because PC sets KeepRespondingUntilCancel=true,
	//    the server punch loop MUST still be alive and reply with a verified server ACK.
	reqPkt, err := p2p.EncodePunch(secret, p2p.DirClientToServer, attemptIDRaw, p2p.FlagPunchReq, nil)
	if err != nil {
		t.Fatalf("EncodePunch req: %v", err)
	}
	gotLateAck := false
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) && !gotLateAck {
		if _, err := cliDemux.WriteTo(reqPkt, srvAddr); err != nil {
			t.Fatalf("send retransmitted req: %v", err)
		}
		wait := time.NewTimer(80 * time.Millisecond)
		select {
		case rawPkt := <-cliDemux.PunchChan():
			wait.Stop()
			dec, derr := p2p.DecodeAndVerifyPunch(rawPkt.Data, secret, p2p.DirServerToClient, attemptIDRaw)
			if derr == nil && dec.IsAck() {
				gotLateAck = true
				cliDemux.AllowPeer(rawPkt.Addr)
			}
		case <-wait.C:
		}
	}
	if !gotLateAck {
		t.Fatal("server did not keep responding with ACK to retransmitted client REQ after initial ACK")
	}

	// 3. Dial QUIC now and verify end-to-end /_iflyterm/p2p/ping succeeds and stops the punch loop cleanly.
	cliDemux.AllowPeer(srvAddr)
	cliTLS, err := p2p.BuildClientTLSConfig(devID.Cert, p2p.VerifyPeerSPKI(pcID.SPKIFP))
	if err != nil {
		t.Fatalf("BuildClientTLSConfig: %v", err)
	}
	cliTr := &quic.Transport{Conn: cliDemux}
	defer cliTr.Close()
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 3*time.Second)
	qConn, err := cliTr.Dial(dialCtx, srvAddr, cliTLS, p2p.NewQUICConfig())
	dialCancel()
	if err != nil {
		t.Fatalf("quic dial after late ACK failed: %v", err)
	}
	defer qConn.CloseWithError(0, "done")

	httpCli := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				st, serr := qConn.OpenStreamSync(ctx)
				if serr != nil {
					return nil, serr
				}
				return p2p.NewQUICStreamConn(qConn, st), nil
			},
		},
		Timeout: 3 * time.Second,
	}
	defer httpCli.CloseIdleConnections()

	pingReq, _ := http.NewRequest(http.MethodGet, "http://"+p2p.SignalHost+p2p.PingPath, nil)
	pingResp, err := httpCli.Do(pingReq)
	if err != nil {
		t.Fatalf("ping after late ACK failed: %v", err)
	}
	_ = pingResp.Body.Close()
	if pingResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK ping, got %d", pingResp.StatusCode)
	}
}

func TestRelayP2PNilIdentityFailsCleanly(t *testing.T) {
	mgr, _ := newTestP2PRelayManager(t)
	_, dev := addTestAuthorizedDevice(t, mgr, "nil_id_dev")
	_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
	_, clientCandIP := configureTestP2PNetwork(t, mgr)
	mgr.id = nil

	body, _ := json.Marshal(makeTestNegotiateReq(t, clientCandIP, 54321))
	req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
	req.Host = p2p.SignalHost
	req = withRelayCtx(req, RelayAuthContext{
		MobileDeviceID: dev.DeviceID,
		MobileDeviceFP: dev.DeviceFP,
		Transport:      RelayTransportMobileRelay,
	})
	rec := httptest.NewRecorder()
	relayHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on nil pc identity, got %d (%s)", rec.Code, rec.Body.String())
	}
	active, inFlight := mgr.P2PStats()
	if active != 0 || inFlight != 0 {
		t.Fatalf("expected zero leaked attempts/sessions on nil identity, got (%d,%d)", active, inFlight)
	}
}

type mockSTUNServer struct {
	addr     string
	conn     *net.UDPConn
	requests atomic.Uint64
}

func startMockSTUNServer(t *testing.T, mapFn func(from *net.UDPAddr) *net.UDPAddr) *mockSTUNServer {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen mock STUN: %v", err)
	}
	srv := &mockSTUNServer{
		addr: conn.LocalAddr().String(),
		conn: conn,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 2048)
		for {
			n, from, rerr := conn.ReadFromUDP(buf)
			if rerr != nil {
				return
			}
			if n < 20 || !p2p.IsSTUNPacket(buf[:n]) {
				continue
			}
			srv.requests.Add(1)
			if mapFn == nil {
				continue
			}
			mapped := mapFn(from)
			if mapped == nil {
				continue
			}
			var tid [12]byte
			copy(tid[:], buf[8:20])
			resp, err := p2p.EncodeSTUNBindingResponse(tid, mapped, true)
			if err != nil {
				continue
			}
			_, _ = conn.WriteToUDP(resp, from)
		}
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		<-done
	})
	return srv
}

func TestRelayP2PPhase2AutoModeSTUNSrflxPunchAndQUIC(t *testing.T) {
	mgr, pcID := newTestP2PRelayManager(t)
	devID, dev := addTestAuthorizedDevice(t, mgr, "phase2_wan_dev")
	_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
	mgr.p2pCooldown = 0
	mgr.p2pPunchTimeout = 4 * time.Second

	// Bind PC temporary UDP4 on loopback so both local mock STUN and peer-reflexive UDP punch
	// are deterministically routable in any CI environment without touching the public internet.
	mgr.p2pBindIP = "127.0.0.1"
	// Simulate pure WAN negotiation (no local LAN candidates on server).
	mgr.p2pLocalCandsFn = func(port int) []p2p.Candidate { return nil }

	const serverPublicIP = "203.0.113.10"
	stun1 := startMockSTUNServer(t, func(from *net.UDPAddr) *net.UDPAddr {
		return &net.UDPAddr{IP: net.ParseIP(serverPublicIP).To4(), Port: from.Port}
	})
	stun2 := startMockSTUNServer(t, func(from *net.UDPAddr) *net.UDPAddr {
		return &net.UDPAddr{IP: net.ParseIP(serverPublicIP).To4(), Port: from.Port}
	})
	mgr.p2pSTUNServersOverride = []string{stun1.addr, stun2.addr}
	mgr.p2pSTUNOpts = &p2p.STUNRaceOptions{
		Deadline:          1500 * time.Millisecond,
		Grace:             150 * time.Millisecond,
		ResolveTimeout:    500 * time.Millisecond,
		AllowLocalForTest: true,
	}

	cliUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("client udp: %v", err)
	}
	cliDemux := p2p.NewDemuxPacketConn(cliUDP)
	defer cliDemux.Close()
	cliPort := cliUDP.LocalAddr().(*net.UDPAddr).Port

	attemptID, _ := p2p.GenerateAttemptID()
	secretHex, _ := p2p.GeneratePunchSecret()
	negReq := p2p.NegotiateRequest{
		ProtoVer:    p2p.ProtoVersion,
		AttemptID:   attemptID,
		PunchSecret: secretHex,
		ALPN:        p2p.ALPN,
		Mode:        p2p.ModeAuto,
		NATType:     p2p.NATCone,
		Candidates: []p2p.Candidate{
			// Legitimate public srflx candidate
			{Type: p2p.CandidateSrflx, IP: "198.51.100.20", Port: cliPort, Prio: 50},
			// Spoofed private IP disguised as srflx (must be rejected by ValidateCandidates)
			{Type: p2p.CandidateSrflx, IP: "192.168.1.99", Port: 55555, Prio: 90},
		},
	}
	body, _ := json.Marshal(negReq)
	httpReq := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
	httpReq.Host = p2p.SignalHost
	httpReq = withRelayCtx(httpReq, RelayAuthContext{
		MobileDeviceID: dev.DeviceID,
		MobileDeviceFP: dev.DeviceFP,
		Transport:      RelayTransportMobileRelay,
	})
	rec := httptest.NewRecorder()
	relayHandler.ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("negotiate failed: status=%d body=%s", rec.Code, rec.Body.String())
	}

	var negResp p2p.NegotiateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &negResp); err != nil {
		t.Fatalf("unmarshal negotiate resp: %v", err)
	}
	if !negResp.OK || negResp.Mode != p2p.ModeAuto || negResp.NATType != p2p.NATCone || negResp.SameEgress {
		t.Fatalf("unexpected auto STUN negotiate response: %+v", negResp)
	}
	if stun1.requests.Load()+stun2.requests.Load() < 2 {
		t.Fatalf("expected concurrent STUN probes on both mock servers, got s1=%d s2=%d",
			stun1.requests.Load(), stun2.requests.Load())
	}

	var gotSrflx *p2p.Candidate
	for i := range negResp.Candidates {
		if negResp.Candidates[i].Type == p2p.CandidateSrflx {
			gotSrflx = &negResp.Candidates[i]
			break
		}
	}
	if gotSrflx == nil || gotSrflx.IP != serverPublicIP || gotSrflx.Port <= 0 {
		t.Fatalf("expected server srflx candidate (%s:port), got %+v", serverPublicIP, negResp.Candidates)
	}

	snap := mgr.Status()
	if snap.P2PMode != string(p2p.ModeAuto) || snap.P2PNATType != p2p.NATCone {
		t.Fatalf("unexpected Status P2P fields: %+v", snap)
	}

	// Simulate NAT traversal delivering client's authenticated punch packets to PC's exact
	// same UDP socket port discovered by STUN, triggering peer-reflexive ACK + QUIC mTLS + ping.
	pcRealAddr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: gotSrflx.Port}
	secret, _ := p2p.DecodePunchSecret(secretHex)
	attemptRaw, _ := p2p.DecodeAttemptID(attemptID)

	ps, err := p2p.NewPunchSession(p2p.PunchConfig{
		Demux:           cliDemux,
		Targets:         []p2p.PunchTarget{{Addr: pcRealAddr, IsLAN: false}},
		Secret:          secret,
		AttemptID:       attemptRaw,
		IsClient:        true,
		LANPreferWindow: 0,
	})
	if err != nil {
		t.Fatalf("NewPunchSession: %v", err)
	}
	pCtx, pCancel := context.WithTimeout(context.Background(), 3*time.Second)
	res, err := ps.Run(pCtx)
	pCancel()
	if err != nil {
		t.Fatalf("srflx punch failed: %v", err)
	}

	cliTLS, err := p2p.BuildClientTLSConfig(devID.Cert, p2p.VerifyPeerSPKI(pcID.SPKIFP))
	if err != nil {
		t.Fatalf("BuildClientTLSConfig: %v", err)
	}
	cliTr := &quic.Transport{Conn: cliDemux}
	defer cliTr.Close()
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 3*time.Second)
	qConn, err := cliTr.Dial(dialCtx, res.RemoteAddr, cliTLS, p2p.NewQUICConfig())
	dialCancel()
	if err != nil {
		t.Fatalf("quic dial over srflx socket failed: %v", err)
	}
	defer qConn.CloseWithError(0, "done")

	httpCli := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				st, serr := qConn.OpenStreamSync(ctx)
				if serr != nil {
					return nil, serr
				}
				return p2p.NewQUICStreamConn(qConn, st), nil
			},
		},
		Timeout: 3 * time.Second,
	}
	defer httpCli.CloseIdleConnections()

	pingReq, _ := http.NewRequest(http.MethodGet, "http://"+p2p.SignalHost+p2p.PingPath, nil)
	pingResp, err := httpCli.Do(pingReq)
	if err != nil {
		t.Fatalf("ping over srflx QUIC failed: %v", err)
	}
	pingBody, _ := io.ReadAll(pingResp.Body)
	_ = pingResp.Body.Close()
	if pingResp.StatusCode != http.StatusOK || !strings.Contains(string(pingBody), `"transport":"p2p"`) {
		t.Fatalf("unexpected ping response: status=%d body=%s", pingResp.StatusCode, string(pingBody))
	}
}

func TestRelayP2PPhase2LANOnlyEmitsZeroSTUNAndStripsSrflx(t *testing.T) {
	runCase := func(t *testing.T, serverEnvMode string, clientMode p2p.Mode, clientCands []p2p.Candidate, wantOK bool, wantErrCode string) {
		t.Helper()
		mgr, _ := newTestP2PRelayManager(t)
		_, dev := addTestAuthorizedDevice(t, mgr, "lanonly_dev")
		_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
		mgr.p2pCooldown = 0
		mgr.p2pPunchTimeout = 400 * time.Millisecond
		mgr.p2pBindIP = "127.0.0.1"
		mgr.p2pLocalCandsFn = func(port int) []p2p.Candidate {
			return []p2p.Candidate{{Type: p2p.CandidateLAN, IP: "192.168.10.20", Port: port, Prio: 190}}
		}
		if serverEnvMode != "" {
			t.Setenv("IFLYTERM_P2P_MODE", serverEnvMode)
		}

		mockSTUN := startMockSTUNServer(t, func(from *net.UDPAddr) *net.UDPAddr {
			return &net.UDPAddr{IP: net.ParseIP("203.0.113.10").To4(), Port: from.Port}
		})
		mgr.p2pSTUNServersOverride = []string{mockSTUN.addr}
		mgr.p2pSTUNOpts = &p2p.STUNRaceOptions{
			Deadline:          500 * time.Millisecond,
			Grace:             100 * time.Millisecond,
			AllowLocalForTest: true,
		}

		attemptID, _ := p2p.GenerateAttemptID()
		secretHex, _ := p2p.GeneratePunchSecret()
		negReq := p2p.NegotiateRequest{
			ProtoVer:    p2p.ProtoVersion,
			AttemptID:   attemptID,
			PunchSecret: secretHex,
			ALPN:        p2p.ALPN,
			Mode:        clientMode,
			Candidates:  clientCands,
		}
		body, _ := json.Marshal(negReq)
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, RelayAuthContext{
			MobileDeviceID: dev.DeviceID,
			MobileDeviceFP: dev.DeviceFP,
			Transport:      RelayTransportMobileRelay,
		})
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d (%s)", rec.Code, rec.Body.String())
		}
		var resp p2p.NegotiateResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal resp: %v", err)
		}
		if resp.OK != wantOK || resp.Mode != p2p.ModeLANOnly || resp.ErrorCode != wantErrCode {
			t.Fatalf("unexpected resp: got %+v want OK=%v Mode=lan_only ErrorCode=%q", resp, wantOK, wantErrCode)
		}
		if got := mockSTUN.requests.Load(); got != 0 {
			t.Fatalf("lan_only must emit 0 STUN packets, got %d", got)
		}
		for _, c := range resp.Candidates {
			if c.Type != p2p.CandidateLAN {
				t.Fatalf("lan_only response leaked non-LAN candidate: %+v", c)
			}
		}
	}

	t.Run("server_lan_only_strips_client_srflx_only", func(t *testing.T) {
		runCase(t, "lan_only", p2p.ModeAuto, []p2p.Candidate{
			{Type: p2p.CandidateSrflx, IP: "198.51.100.30", Port: 50000, Prio: 50},
		}, false, "no_candidates")
	})

	t.Run("server_lan_only_keeps_lan_and_zero_stun", func(t *testing.T) {
		runCase(t, "lan_only", p2p.ModeAuto, []p2p.Candidate{
			{Type: p2p.CandidateLAN, IP: "192.168.10.50", Port: 50000, Prio: 100},
			{Type: p2p.CandidateSrflx, IP: "198.51.100.30", Port: 50000, Prio: 50},
		}, true, "")
	})

	t.Run("client_lan_only_suppresses_server_stun", func(t *testing.T) {
		runCase(t, "auto", p2p.ModeLANOnly, []p2p.Candidate{
			{Type: p2p.CandidateLAN, IP: "192.168.10.50", Port: 50000, Prio: 100},
			{Type: p2p.CandidateSrflx, IP: "198.51.100.30", Port: 50000, Prio: 50},
		}, true, "")
	})
}

func TestRelayP2PPhase2STUNTimeoutFailOpenToLAN(t *testing.T) {
	mgr, pcID := newTestP2PRelayManager(t)
	devID, dev := addTestAuthorizedDevice(t, mgr, "failopen_dev")
	_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
	clientBindIP, clientCandIP := configureTestP2PNetwork(t, mgr)
	mgr.p2pCooldown = 0

	// Blackhole STUN server: receives UDP packets but never replies.
	blackholeSTUN := startMockSTUNServer(t, nil)
	mgr.p2pSTUNServersOverride = []string{blackholeSTUN.addr}
	mgr.p2pSTUNOpts = &p2p.STUNRaceOptions{
		Deadline:          200 * time.Millisecond,
		Grace:             50 * time.Millisecond,
		ResolveTimeout:    100 * time.Millisecond,
		Retransmit:        []time.Duration{80 * time.Millisecond},
		AllowLocalForTest: true,
	}

	cliUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(clientBindIP), Port: 0})
	if err != nil {
		t.Fatalf("client udp: %v", err)
	}
	cliDemux := p2p.NewDemuxPacketConn(cliUDP)
	defer cliDemux.Close()
	cliPort := cliUDP.LocalAddr().(*net.UDPAddr).Port

	negReq := makeTestNegotiateReq(t, clientCandIP, cliPort)
	negReq.Mode = p2p.ModeAuto
	body, _ := json.Marshal(negReq)

	req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
	req.Host = p2p.SignalHost
	req = withRelayCtx(req, RelayAuthContext{
		MobileDeviceID: dev.DeviceID,
		MobileDeviceFP: dev.DeviceFP,
		Transport:      RelayTransportMobileRelay,
	})
	rec := httptest.NewRecorder()
	relayHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("negotiate failed: %d %s", rec.Code, rec.Body.String())
	}

	var resp p2p.NegotiateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal resp: %v", err)
	}
	if !resp.OK || resp.Mode != p2p.ModeAuto || resp.NATType != p2p.NATUnknown || len(resp.Candidates) == 0 {
		t.Fatalf("expected fail-open LAN response after STUN timeout, got %+v", resp)
	}

	// Complete LAN punch + QUIC mTLS + ping despite STUN blackhole.
	var targets []p2p.PunchTarget
	for _, c := range resp.Candidates {
		if ip := net.ParseIP(c.IP).To4(); ip != nil && c.Port > 0 {
			targets = append(targets, p2p.PunchTarget{
				Addr:  &net.UDPAddr{IP: ip, Port: c.Port},
				IsLAN: c.Type == p2p.CandidateLAN,
			})
		}
	}
	secret, _ := p2p.DecodePunchSecret(negReq.PunchSecret)
	attemptRaw, _ := p2p.DecodeAttemptID(negReq.AttemptID)
	ps, err := p2p.NewPunchSession(p2p.PunchConfig{
		Demux:     cliDemux,
		Targets:   targets,
		Secret:    secret,
		AttemptID: attemptRaw,
		IsClient:  true,
	})
	if err != nil {
		t.Fatalf("NewPunchSession: %v", err)
	}
	pCtx, pCancel := context.WithTimeout(context.Background(), 3*time.Second)
	res, err := ps.Run(pCtx)
	pCancel()
	if err != nil {
		t.Fatalf("LAN punch after STUN fail-open failed: %v", err)
	}

	cliTLS, _ := p2p.BuildClientTLSConfig(devID.Cert, p2p.VerifyPeerSPKI(pcID.SPKIFP))
	cliTr := &quic.Transport{Conn: cliDemux}
	defer cliTr.Close()
	dCtx, dCancel := context.WithTimeout(context.Background(), 3*time.Second)
	qConn, err := cliTr.Dial(dCtx, res.RemoteAddr, cliTLS, p2p.NewQUICConfig())
	dCancel()
	if err != nil {
		t.Fatalf("QUIC dial after STUN fail-open failed: %v", err)
	}
	defer qConn.CloseWithError(0, "done")

	httpCli := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				st, serr := qConn.OpenStreamSync(ctx)
				if serr != nil {
					return nil, serr
				}
				return p2p.NewQUICStreamConn(qConn, st), nil
			},
		},
		Timeout: 3 * time.Second,
	}
	defer httpCli.CloseIdleConnections()

	pingReq, _ := http.NewRequest(http.MethodGet, "http://"+p2p.SignalHost+p2p.PingPath, nil)
	pingResp, err := httpCli.Do(pingReq)
	if err != nil {
		t.Fatalf("ping after STUN fail-open failed: %v", err)
	}
	_ = pingResp.Body.Close()
	if pingResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK ping, got %d", pingResp.StatusCode)
	}
}

func TestRelayP2PPhase2SymmetricNATFastFailAndSameEgressBypass(t *testing.T) {
	newSymMgr := func(t *testing.T, withLocalLAN bool) (*RelayManager, http.Handler, *AuthorizedDevice) {
		t.Helper()
		mgr, _ := newTestP2PRelayManager(t)
		_, dev := addTestAuthorizedDevice(t, mgr, "sym_dev")
		_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
		mgr.p2pCooldown = 0
		mgr.p2pPunchTimeout = 400 * time.Millisecond
		mgr.p2pBindIP = "127.0.0.1"
		if withLocalLAN {
			mgr.p2pLocalCandsFn = func(port int) []p2p.Candidate {
				return []p2p.Candidate{{Type: p2p.CandidateLAN, IP: "192.168.50.10", Port: port, Prio: 190}}
			}
		} else {
			mgr.p2pLocalCandsFn = func(port int) []p2p.Candidate { return nil }
		}

		// Two STUN servers returning same IP but different mapped ports -> NATSymmetric.
		stun1 := startMockSTUNServer(t, func(from *net.UDPAddr) *net.UDPAddr {
			return &net.UDPAddr{IP: net.ParseIP("203.0.113.10").To4(), Port: from.Port}
		})
		stun2 := startMockSTUNServer(t, func(from *net.UDPAddr) *net.UDPAddr {
			altPort := from.Port + 100
			if altPort > 65535 {
				altPort = from.Port - 100
			}
			return &net.UDPAddr{IP: net.ParseIP("203.0.113.10").To4(), Port: altPort}
		})
		mgr.p2pSTUNServersOverride = []string{stun1.addr, stun2.addr}
		mgr.p2pSTUNOpts = &p2p.STUNRaceOptions{
			Deadline:          1500 * time.Millisecond,
			Grace:             150 * time.Millisecond,
			AllowLocalForTest: true,
		}
		return mgr, relayHandler, dev
	}

	t.Run("symmetric_vs_symmetric_no_lan_fast_fails_without_leak", func(t *testing.T) {
		mgr, relayHandler, dev := newSymMgr(t, false)
		attemptID, _ := p2p.GenerateAttemptID()
		secretHex, _ := p2p.GeneratePunchSecret()
		negReq := p2p.NegotiateRequest{
			ProtoVer:    p2p.ProtoVersion,
			AttemptID:   attemptID,
			PunchSecret: secretHex,
			ALPN:        p2p.ALPN,
			Mode:        p2p.ModeAuto,
			NATType:     p2p.NATSymmetric,
			Candidates: []p2p.Candidate{
				{Type: p2p.CandidateSrflx, IP: "198.51.100.55", Port: 44444, Prio: 50},
			},
		}
		body, _ := json.Marshal(negReq)
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, RelayAuthContext{MobileDeviceID: dev.DeviceID, MobileDeviceFP: dev.DeviceFP, Transport: RelayTransportMobileRelay})
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d (%s)", rec.Code, rec.Body.String())
		}
		var resp p2p.NegotiateResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if resp.OK || resp.ErrorCode != "symmetric_nat" || resp.NATType != p2p.NATSymmetric || resp.SameEgress {
			t.Fatalf("expected fast-fail symmetric_nat, got %+v", resp)
		}
		if active, inFlight := mgr.P2PStats(); active != 0 || inFlight != 0 {
			t.Fatalf("expected zero leaked inFlight/active sessions after symmetric_nat fast-fail, got (%d,%d)", active, inFlight)
		}
	})

	t.Run("symmetric_vs_symmetric_same_egress_proceeds", func(t *testing.T) {
		mgr, relayHandler, dev := newSymMgr(t, false)
		attemptID, _ := p2p.GenerateAttemptID()
		secretHex, _ := p2p.GeneratePunchSecret()
		negReq := p2p.NegotiateRequest{
			ProtoVer:    p2p.ProtoVersion,
			AttemptID:   attemptID,
			PunchSecret: secretHex,
			ALPN:        p2p.ALPN,
			Mode:        p2p.ModeAuto,
			NATType:     p2p.NATSymmetric,
			Candidates: []p2p.Candidate{
				// Same egress public IP as server's STUN reflection (203.0.113.10)
				{Type: p2p.CandidateSrflx, IP: "203.0.113.10", Port: 44444, Prio: 50},
			},
		}
		body, _ := json.Marshal(negReq)
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, RelayAuthContext{MobileDeviceID: dev.DeviceID, MobileDeviceFP: dev.DeviceFP, Transport: RelayTransportMobileRelay})
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		var resp p2p.NegotiateResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if !resp.OK || !resp.SameEgress || resp.NATType != p2p.NATSymmetric {
			t.Fatalf("expected same_egress symmetric pair to proceed, got %+v", resp)
		}
		if _, inFlight := mgr.P2PStats(); inFlight != 1 {
			t.Fatalf("expected inFlight=1, got %d", inFlight)
		}
	})

	t.Run("symmetric_vs_symmetric_with_usable_lan_proceeds", func(t *testing.T) {
		mgr, relayHandler, dev := newSymMgr(t, true)
		attemptID, _ := p2p.GenerateAttemptID()
		secretHex, _ := p2p.GeneratePunchSecret()
		negReq := p2p.NegotiateRequest{
			ProtoVer:    p2p.ProtoVersion,
			AttemptID:   attemptID,
			PunchSecret: secretHex,
			ALPN:        p2p.ALPN,
			Mode:        p2p.ModeAuto,
			NATType:     p2p.NATSymmetric,
			Candidates: []p2p.Candidate{
				{Type: p2p.CandidateLAN, IP: "192.168.50.25", Port: 51234, Prio: 100},
				{Type: p2p.CandidateSrflx, IP: "198.51.100.55", Port: 44444, Prio: 50},
			},
		}
		body, _ := json.Marshal(negReq)
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, RelayAuthContext{MobileDeviceID: dev.DeviceID, MobileDeviceFP: dev.DeviceFP, Transport: RelayTransportMobileRelay})
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		var resp p2p.NegotiateResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if !resp.OK || resp.SameEgress || resp.NATType != p2p.NATSymmetric {
			t.Fatalf("expected symmetric pair with LAN candidates to proceed, got %+v", resp)
		}
		if _, inFlight := mgr.P2PStats(); inFlight != 1 {
			t.Fatalf("expected inFlight=1, got %d", inFlight)
		}
	})
}

func TestRelayP2PPhase2BoundPhysicalIPCandidatePriority(t *testing.T) {
	mgr, _ := newTestP2PRelayManager(t)
	_, dev := addTestAuthorizedDevice(t, mgr, "bypass_prio_dev")
	_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
	mgr.p2pCooldown = 0
	mgr.p2pPunchTimeout = 400 * time.Millisecond

	boundIP := netip.MustParseAddr("192.168.88.10")
	mgr.p2pListenUDPFn = func() (*net.UDPConn, netip.Addr, error) {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		return conn, boundIP, err
	}
	mgr.p2pLocalCandsFn = func(port int) []p2p.Candidate {
		return []p2p.Candidate{
			{Type: p2p.CandidateLAN, IP: "10.0.0.5", Port: port, Prio: 180},
			{Type: p2p.CandidateLAN, IP: "192.168.88.10", Port: port, Prio: 190},
		}
	}

	negReq := makeTestNegotiateReq(t, "192.168.88.20", 52000)
	body, _ := json.Marshal(negReq)
	req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
	req.Host = p2p.SignalHost
	req = withRelayCtx(req, RelayAuthContext{MobileDeviceID: dev.DeviceID, MobileDeviceFP: dev.DeviceFP, Transport: RelayTransportMobileRelay})
	rec := httptest.NewRecorder()
	relayHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("negotiate failed: %d %s", rec.Code, rec.Body.String())
	}
	var resp p2p.NegotiateResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.OK || len(resp.Candidates) != 2 {
		t.Fatalf("expected 2 deduplicated LAN candidates, got %+v", resp)
	}
	if resp.Candidates[0].IP != "192.168.88.10" || resp.Candidates[0].Prio != boundPhysicalLANPrio {
		t.Fatalf("expected bound physical IP first with prio=%d, got %+v", boundPhysicalLANPrio, resp.Candidates[0])
	}
}

func TestRelayP2PPhase2EnvSTUNServerParsing(t *testing.T) {
	mgr, _ := newTestP2PRelayManager(t)

	// Default falls back to p2p.DefaultSTUNServers
	t.Setenv("IFLYTERM_STUN_SERVERS", "")
	got := mgr.effectiveSTUNServers()
	if len(got) != len(p2p.DefaultSTUNServers) || got[0] != p2p.DefaultSTUNServers[0] {
		t.Fatalf("unexpected default STUN servers: %+v", got)
	}

	// Custom list filters forbidden loopback/localhost and preserves valid public STUN
	t.Setenv("IFLYTERM_STUN_SERVERS", "127.0.0.1:3478, localhost:3478, stun.cloudflare.com:3478")
	got = mgr.effectiveSTUNServers()
	if len(got) != 1 || got[0] != "stun.cloudflare.com:3478" {
		t.Fatalf("unexpected filtered STUN servers: %+v", got)
	}

	// All-invalid custom list safely falls back to defaults
	t.Setenv("IFLYTERM_STUN_SERVERS", "127.0.0.1:3478, 192.168.1.1:3478, 2130706433:3478")
	got = mgr.effectiveSTUNServers()
	if len(got) != len(p2p.DefaultSTUNServers) {
		t.Fatalf("expected fallback to default STUN servers, got %+v", got)
	}
}

func TestRelayP2PPhase2ConcurrentSlowSTUNProbingQuotaAndDedup(t *testing.T) {
	t.Run("global_probing_cap_returns_busy_and_cleans_up", func(t *testing.T) {
		mgr, _ := newTestP2PRelayManager(t)
		_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
		mgr.p2pMaxInFlight = 2
		mgr.p2pCooldown = 0
		mgr.p2pPunchTimeout = 300 * time.Millisecond
		mgr.p2pBindIP = "127.0.0.1"
		mgr.p2pLocalCandsFn = func(port int) []p2p.Candidate {
			return []p2p.Candidate{{Type: p2p.CandidateLAN, IP: "192.168.60.10", Port: port, Prio: 190}}
		}

		// Slow/unresponsive mock STUN holds RaceSTUN for 250ms.
		slowSTUN := startMockSTUNServer(t, nil)
		mgr.p2pSTUNServersOverride = []string{slowSTUN.addr}
		mgr.p2pSTUNOpts = &p2p.STUNRaceOptions{
			Deadline:          250 * time.Millisecond,
			Grace:             50 * time.Millisecond,
			ResolveTimeout:    100 * time.Millisecond,
			Retransmit:        []time.Duration{200 * time.Millisecond},
			AllowLocalForTest: true,
		}

		const totalReqs = 5
		devs := make([]*AuthorizedDevice, totalReqs)
		for i := 0; i < totalReqs; i++ {
			_, devs[i] = addTestAuthorizedDevice(t, mgr, fmt.Sprintf("slow_probe_%d", i))
		}

		var (
			wg       sync.WaitGroup
			mu       sync.Mutex
			okCount  int
			busyCnt  int
			otherCnt int
		)
		startCh := make(chan struct{})
		for i := 0; i < totalReqs; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-startCh
				negReq := makeTestNegotiateReq(t, "192.168.60.50", 53000+idx)
				negReq.Mode = p2p.ModeAuto
				body, _ := json.Marshal(negReq)
				req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
				req.Host = p2p.SignalHost
				req = withRelayCtx(req, RelayAuthContext{
					MobileDeviceID: devs[idx].DeviceID,
					MobileDeviceFP: devs[idx].DeviceFP,
					Transport:      RelayTransportMobileRelay,
				})
				rec := httptest.NewRecorder()
				relayHandler.ServeHTTP(rec, req)
				var resp p2p.NegotiateResponse
				_ = json.Unmarshal(rec.Body.Bytes(), &resp)
				mu.Lock()
				switch {
				case rec.Code == http.StatusOK && resp.OK:
					okCount++
				case rec.Code == http.StatusOK && !resp.OK && resp.ErrorCode == "busy":
					busyCnt++
				default:
					otherCnt++
				}
				mu.Unlock()
			}(i)
		}
		close(startCh)
		wg.Wait()

		if okCount != 2 || busyCnt != totalReqs-2 || otherCnt != 0 {
			t.Fatalf("expected exactly 2 OK and %d busy during slow STUN cap=2, got ok=%d busy=%d other=%d",
				totalReqs-2, okCount, busyCnt, otherCnt)
		}
		if probing := mgr.P2PProbingCount(); probing != 0 {
			t.Fatalf("expected probing count 0 after requests finish, got %d", probing)
		}
		// Wait for the 2 accepted attempts' short punch window to expire cleanly.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			a, inf := mgr.P2PStats()
			if a == 0 && inf == 0 && mgr.P2PProbingCount() == 0 {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		a, inf := mgr.P2PStats()
		t.Fatalf("leaked P2P state after concurrent slow STUN test: active=%d inFlight=%d probing=%d", a, inf, mgr.P2PProbingCount())
	})

	t.Run("same_device_concurrent_probe_dedup_and_revoke_cancels_slow_stun", func(t *testing.T) {
		mgr, _ := newTestP2PRelayManager(t)
		_, dev := addTestAuthorizedDevice(t, mgr, "same_dev_probe")
		_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
		mgr.p2pMaxInFlight = 4
		mgr.p2pCooldown = 0 // Test explicit same-device probing dedup even when cooldown is 0
		mgr.p2pPunchTimeout = 400 * time.Millisecond
		mgr.p2pBindIP = "127.0.0.1"
		mgr.p2pLocalCandsFn = func(port int) []p2p.Candidate {
			return []p2p.Candidate{{Type: p2p.CandidateLAN, IP: "192.168.61.10", Port: port, Prio: 190}}
		}

		// Long blackhole STUN so we can verify both concurrent dedup and immediate RevokeDevice cancellation.
		slowSTUN := startMockSTUNServer(t, nil)
		mgr.p2pSTUNServersOverride = []string{slowSTUN.addr}
		mgr.p2pSTUNOpts = &p2p.STUNRaceOptions{
			Deadline:          3 * time.Second,
			Grace:             100 * time.Millisecond,
			ResolveTimeout:    200 * time.Millisecond,
			Retransmit:        []time.Duration{1 * time.Second},
			AllowLocalForTest: true,
		}

		firstDone := make(chan struct{})
		go func() {
			defer close(firstDone)
			negReq := makeTestNegotiateReq(t, "192.168.61.50", 53100)
			negReq.Mode = p2p.ModeAuto
			body, _ := json.Marshal(negReq)
			req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
			req.Host = p2p.SignalHost
			req = withRelayCtx(req, RelayAuthContext{MobileDeviceID: dev.DeviceID, MobileDeviceFP: dev.DeviceFP, Transport: RelayTransportMobileRelay})
			rec := httptest.NewRecorder()
			relayHandler.ServeHTTP(rec, req)
		}()

		// Wait until first request has entered probing state.
		waitDeadline := time.Now().Add(time.Second)
		for mgr.P2PProbingCount() == 0 && time.Now().Before(waitDeadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if mgr.P2PProbingCount() != 1 {
			t.Fatalf("expected 1 active probe for device, got %d", mgr.P2PProbingCount())
		}

		// Second concurrent request from the SAME device must be rejected immediately with busy.
		negReq2 := makeTestNegotiateReq(t, "192.168.61.50", 53101)
		negReq2.Mode = p2p.ModeAuto
		body2, _ := json.Marshal(negReq2)
		req2 := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body2))
		req2.Host = p2p.SignalHost
		req2 = withRelayCtx(req2, RelayAuthContext{MobileDeviceID: dev.DeviceID, MobileDeviceFP: dev.DeviceFP, Transport: RelayTransportMobileRelay})
		rec2 := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec2, req2)
		var resp2 p2p.NegotiateResponse
		_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
		if rec2.Code != http.StatusOK || resp2.OK || resp2.ErrorCode != "busy" {
			t.Fatalf("expected same-device concurrent probe to return busy, got status=%d resp=%+v", rec2.Code, resp2)
		}

		// RevokeDevice must cancel the in-flight slow STUN probe promptly (well before 3s deadline).
		revStart := time.Now()
		if _, err := mgr.RevokeDevice(dev.DeviceFP); err != nil {
			t.Fatalf("RevokeDevice: %v", err)
		}
		<-firstDone
		if elapsed := time.Since(revStart); elapsed > 1200*time.Millisecond {
			t.Fatalf("RevokeDevice did not cancel slow STUN probe promptly: %v", elapsed)
		}
		if a, inf := mgr.P2PStats(); a != 0 || inf != 0 || mgr.P2PProbingCount() != 0 {
			t.Fatalf("expected zero P2P state after revoke, got active=%d inFlight=%d probing=%d", a, inf, mgr.P2PProbingCount())
		}
	})
}
