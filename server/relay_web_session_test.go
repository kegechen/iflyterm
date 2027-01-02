package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/kegechen/iflyterm/p2p"
	"wt-mirror/internal/relayproto"
)

func addTestWebAuthorizedDevice(t *testing.T, mgr *RelayManager, name string) (*relayproto.Identity, *AuthorizedDevice) {
	t.Helper()
	devID, err := relayproto.GenerateIdentity("test-mobile-" + name)
	if err != nil {
		t.Fatalf("GenerateIdentity mobile: %v", err)
	}
	dev := &AuthorizedDevice{
		DeviceID:   "dev_" + name,
		DeviceFP:   devID.SPKIFP,
		DeviceName: "Phone-" + name,
		PairedAt:   time.Now().UTC(),
		LastSeen:   time.Now().UTC(),
	}
	mgr.authMu.Lock()
	mgr.devices[dev.DeviceFP] = dev
	saveErr := withRelayStoreLock(func() error {
		return saveAuthorizedDevicesMapLocked(mgr.devices)
	})
	mgr.authMu.Unlock()
	if saveErr != nil {
		t.Fatalf("saveAuthorizedDevicesMapLocked: %v", saveErr)
	}
	return devID, dev
}

func grantTestWebSessionViaHTTP(t *testing.T, handler http.Handler, mobileAuth RelayAuthContext, gwID *relayproto.Identity, loginID, gatewayHost string, ttlSec int64) *WebSessionGrantResponse {
	t.Helper()
	body, _ := json.Marshal(WebSessionGrantRequest{
		LoginID:        loginID,
		GatewayHost:    gatewayHost,
		GWFP:           gwID.SPKIFP,
		Mode:           "temp",
		TTLSec:         ttlSec,
		IdleTimeoutSec: 1800,
		BrowserSummary: "Chrome 132 / Windows",
		ClientIPMasked: "203.0.*.*",
	})
	req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+webSessionPathGrant, bytes.NewReader(body))
	req.Host = p2p.SignalHost
	req = withRelayCtx(req, mobileAuth)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("grant expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp WebSessionGrantResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal grant resp: %v", err)
	}
	return &resp
}

// startInMemWebRelayForPC spins up a minimal loopback /v1/pc + /v1/data WS relay so tests can
// drive RelayManager.handleIncomingSession end-to-end with real ALPNWeb TLS 1.3 mTLS + yamux.
type inMemWebRelay struct {
	srv     *httptest.Server
	mu      sync.Mutex
	pcWS    *websocket.Conn
	pcReady chan struct{}
	pending map[string]chan *websocket.Conn
}

func newInMemWebRelay(t *testing.T) *inMemWebRelay {
	t.Helper()
	r := &inMemWebRelay{
		pcReady: make(chan struct{}),
		pending: make(map[string]chan *websocket.Conn),
	}
	mux := http.NewServeMux()
	mux.HandleFunc(relayproto.PathPC, func(w http.ResponseWriter, req *http.Request) {
		ws, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		ctx := req.Context()
		nonce, _ := relayproto.RandomHex(32)
		chal, _ := json.Marshal(relayproto.ControlMsg{
			Type:     "challenge",
			Nonce:    nonce,
			ServerTS: time.Now().Unix(),
		})
		if err := ws.Write(ctx, websocket.MessageText, chal); err != nil {
			return
		}
		_, raw, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var reg relayproto.ControlMsg
		if err := json.Unmarshal(raw, &reg); err != nil || reg.Type != "register" {
			return
		}
		if _, err := base64.StdEncoding.DecodeString(reg.PubKey); err != nil {
			return
		}
		okBytes, _ := json.Marshal(relayproto.ControlMsg{Type: "registered", HeartbeatSec: 25})
		if err := ws.Write(ctx, websocket.MessageText, okBytes); err != nil {
			return
		}
		r.mu.Lock()
		r.pcWS = ws
		select {
		case <-r.pcReady:
		default:
			close(r.pcReady)
		}
		r.mu.Unlock()
		for {
			_, _, rerr := ws.Read(ctx)
			if rerr != nil {
				return
			}
		}
	})
	mux.HandleFunc(relayproto.PathData, func(w http.ResponseWriter, req *http.Request) {
		sid := req.URL.Query().Get("session")
		ws, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		r.mu.Lock()
		ch := r.pending[sid]
		delete(r.pending, sid)
		r.mu.Unlock()
		if ch == nil {
			_ = ws.CloseNow()
			return
		}
		ch <- ws
		<-req.Context().Done()
	})
	r.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		r.srv.Close()
	})
	return r
}

func (r *inMemWebRelay) wsBaseURL() string {
	return "ws" + strings.TrimPrefix(r.srv.URL, "http")
}

// dialALPNWeb establishes a real ALPNWeb TLS 1.3 mTLS + yamux.Client session to the PC through the in-memory relay.
func (r *inMemWebRelay) dialALPNWeb(ctx context.Context, gwID *relayproto.Identity, expectedPCFP string) (*yamux.Session, *tls.Conn, *websocket.Conn, error) {
	select {
	case <-r.pcReady:
	case <-ctx.Done():
		return nil, nil, nil, ctx.Err()
	}
	sid, err := relayproto.RandomHex(16)
	if err != nil {
		return nil, nil, nil, err
	}
	ch := make(chan *websocket.Conn, 1)
	r.mu.Lock()
	r.pending[sid] = ch
	pcWS := r.pcWS
	r.mu.Unlock()

	inc, _ := json.Marshal(relayproto.ControlMsg{
		Type:      "incoming",
		SessionID: sid,
		Purpose:   "web",
	})
	if err := pcWS.Write(ctx, websocket.MessageText, inc); err != nil {
		return nil, nil, nil, err
	}
	var dataWS *websocket.Conn
	select {
	case dataWS = <-ch:
	case <-ctx.Done():
		return nil, nil, nil, ctx.Err()
	}

	readyBytes, _ := json.Marshal(relayproto.ControlMsg{Type: "ready", SessionID: sid})
	if err := dataWS.Write(ctx, websocket.MessageText, readyBytes); err != nil {
		_ = dataWS.CloseNow()
		return nil, nil, nil, err
	}
	dataWS.SetReadLimit(relayproto.MaxDataReadLimit)
	rawConn := relayproto.NewChunkedConn(websocket.NetConn(ctx, dataWS, websocket.MessageBinary), relayproto.DataWriteChunkSize)
	tlsCfg := &tls.Config{
		MinVersion:             tls.VersionTLS13,
		MaxVersion:             tls.VersionTLS13,
		SessionTicketsDisabled: true,
		Certificates:           []tls.Certificate{gwID.Cert},
		NextProtos:             []string{relayproto.ALPNWeb},
		InsecureSkipVerify:     true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			_, verr := relayproto.VerifyPeerSPKI(cs, relayproto.ALPNWeb, expectedPCFP)
			return verr
		},
	}
	tlsConn := tls.Client(rawConn, tlsCfg)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = tlsConn.Close()
		_ = dataWS.CloseNow()
		return nil, nil, nil, err
	}
	ySess, err := yamux.Client(tlsConn, relayproto.DefaultYamuxConfig())
	if err != nil {
		_ = tlsConn.Close()
		_ = dataWS.CloseNow()
		return nil, nil, nil, err
	}
	// 1-RTT yamux Ping catches TLS 1.3 post-handshake bad_certificate alert from server.
	if _, err := ySess.Ping(); err != nil {
		_ = ySess.Close()
		_ = tlsConn.Close()
		_ = dataWS.CloseNow()
		return nil, nil, nil, err
	}
	return ySess, tlsConn, dataWS, nil
}

func TestWebSessionGrantVerifyAndPersistence(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)

	pcID, err := loadOrCreatePCIdentity()
	if err != nil {
		t.Fatalf("loadOrCreatePCIdentity: %v", err)
	}
	mgr, err := NewRelayManager(pcID, nil)
	if err != nil {
		t.Fatalf("NewRelayManager: %v", err)
	}
	defer mgr.Stop()

	_, dev := addTestWebAuthorizedDevice(t, mgr, "alice")
	_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)

	gwID1, err := relayproto.GenerateIdentity("gw-1")
	if err != nil {
		t.Fatalf("GenerateIdentity gw1: %v", err)
	}
	loginID1, _ := relayproto.RandomHex(16)
	mobileRelayAuth := RelayAuthContext{
		Transport:      RelayTransportMobileRelay,
		MobileDeviceID: dev.DeviceID,
		MobileDeviceFP: dev.DeviceFP,
	}

	// 1. Grant over MobileRelay -> 200 OK & cryptographic VerifyWebGrantSig passes byte-for-byte.
	grant1 := grantTestWebSessionViaHTTP(t, relayHandler, mobileRelayAuth, gwID1, loginID1, "App.IFly.Qzz.IO:443", 3600)
	if !grant1.OK || !relayproto.IsLowerHex(grant1.WebSessionID, 32) {
		t.Fatalf("unexpected grant1: %+v", grant1)
	}
	expectedPCFP, err := relayproto.DeriveEd25519SPKIFP(pcID.PublicKey)
	if err != nil || expectedPCFP != grant1.PCFP || expectedPCFP != pcID.SPKIFP {
		t.Fatalf("SPKI FP mismatch: derived=%s grant=%s id=%s err=%v", expectedPCFP, grant1.PCFP, pcID.SPKIFP, err)
	}
	if !relayproto.VerifyWebGrantSig(
		pcID.PublicKey,
		grant1.PCGrantSig,
		"app.ifly.qzz.io",
		pcID.NodeID,
		expectedPCFP,
		loginID1,
		grant1.WebSessionID,
		gwID1.SPKIFP,
		grant1.ExpiresAt,
	) {
		t.Fatalf("VerifyWebGrantSig failed for grant1: %+v", grant1)
	}

	// 2. Grant over MobileP2P must also be allowed (P1-3).
	gwID2, _ := relayproto.GenerateIdentity("gw-2")
	loginID2, _ := relayproto.RandomHex(16)
	mobileP2PAuth := RelayAuthContext{
		Transport:      RelayTransportMobileP2P,
		MobileDeviceID: dev.DeviceID,
		MobileDeviceFP: dev.DeviceFP,
	}
	grant2 := grantTestWebSessionViaHTTP(t, relayHandler, mobileP2PAuth, gwID2, loginID2, "app.ifly.qzz.io", 7200)
	if !relayproto.VerifyWebGrantSig(
		pcID.PublicKey,
		grant2.PCGrantSig,
		"app.ifly.qzz.io",
		pcID.NodeID,
		expectedPCFP,
		loginID2,
		grant2.WebSessionID,
		gwID2.SPKIFP,
		grant2.ExpiresAt,
	) {
		t.Fatalf("VerifyWebGrantSig failed for P2P grant2")
	}

	// 3. Reject TTL > 7d, invalid host, browser Origin header, and RelayTransportWeb caller.
	{
		badTTL, _ := json.Marshal(WebSessionGrantRequest{
			LoginID:     loginID1,
			GatewayHost: "app.ifly.qzz.io",
			GWFP:        strings.Repeat("c", 64),
			TTLSec:      maxWebSessionTTLSec + 1,
		})
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+webSessionPathGrant, bytes.NewReader(badTTL))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, mobileRelayAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for TTL > 7d, got %d: %s", rec.Code, rec.Body.String())
		}
	}
	{
		badHost, _ := json.Marshal(WebSessionGrantRequest{
			LoginID:     loginID1,
			GatewayHost: "https://app.ifly.qzz.io/evil",
			GWFP:        strings.Repeat("d", 64),
			TTLSec:      3600,
		})
		req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+webSessionPathGrant, bytes.NewReader(badHost))
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, mobileRelayAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for URL-form gateway_host, got %d", rec.Code)
		}
	}
	{
		req := httptest.NewRequest(http.MethodGet, "http://"+p2p.SignalHost+webSessionPathList, nil)
		req.Host = p2p.SignalHost
		req.Header.Set("Origin", "https://app.ifly.qzz.io")
		req = withRelayCtx(req, mobileRelayAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for Origin header on internal signaling, got %d", rec.Code)
		}
	}

	// 4. GET /_iflyterm/web-session/list returns newest-first sanitized list.
	{
		req := httptest.NewRequest(http.MethodGet, "http://"+p2p.SignalHost+webSessionPathList, nil)
		req.Host = p2p.SignalHost
		req = withRelayCtx(req, mobileRelayAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("list expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var listResp struct {
			OK       bool             `json:"ok"`
			Sessions []WebSessionView `json:"sessions"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
			t.Fatalf("unmarshal list: %v", err)
		}
		if !listResp.OK || len(listResp.Sessions) != 2 {
			t.Fatalf("expected 2 active web sessions, got %+v", listResp)
		}
		if listResp.Sessions[0].WebSessionID != grant2.WebSessionID {
			t.Fatalf("expected newest session first (%s), got %s", grant2.WebSessionID, listResp.Sessions[0].WebSessionID)
		}
	}

	// 5. Persistence across RelayManager restart (web_sessions.json 0600).
	if _, err := os.Stat(webSessionsPath()); err != nil {
		t.Fatalf("web_sessions.json missing: %v", err)
	}
	mgr2, err := NewRelayManager(pcID, nil)
	if err != nil {
		t.Fatalf("NewRelayManager reload: %v", err)
	}
	defer mgr2.Stop()
	if !mgr2.IsWebSessionAuthorized(grant1.WebSessionID, gwID1.SPKIFP) {
		t.Fatal("reloaded RelayManager must authorize persisted web session")
	}
	if mgr2.IsWebSessionAuthorized(grant1.WebSessionID, gwID2.SPKIFP) {
		t.Fatal("mismatched gw_fp must NOT be authorized")
	}

	// 6. Admin API /admin/web-sessions/list and /admin/web-sessions/revoke.
	adminSrv, err := startRelayAdminServer(mgr2, nil)
	if err != nil {
		t.Fatalf("startRelayAdminServer: %v", err)
	}
	defer adminSrv.Close()
	var admList struct {
		OK       bool             `json:"ok"`
		Sessions []WebSessionView `json:"sessions"`
	}
	if _, err := callRelayAdmin(http.MethodGet, "/admin/web-sessions/list", nil, &admList, 5*time.Second); err != nil {
		t.Fatalf("admin list: %v", err)
	}
	if !admList.OK || len(admList.Sessions) != 2 {
		t.Fatalf("admin list expected 2, got %+v", admList)
	}
	var admRev struct {
		OK           bool `json:"ok"`
		RevokedCount int  `json:"revoked_count"`
	}
	if _, err := callRelayAdmin(http.MethodPost, "/admin/web-sessions/revoke", map[string]any{"web_session_id": grant1.WebSessionID}, &admRev, 5*time.Second); err != nil {
		t.Fatalf("admin revoke: %v", err)
	}
	if !admRev.OK || admRev.RevokedCount != 1 {
		t.Fatalf("admin revoke expected 1, got %+v", admRev)
	}
	if mgr2.IsWebSessionAuthorized(grant1.WebSessionID, gwID1.SPKIFP) {
		t.Fatal("revoked session must no longer be authorized")
	}
}

func TestWebSessionALPNWebTunnelAndQuotaIsolation(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)

	relay := newInMemWebRelay(t)
	pcID, err := loadOrCreatePCIdentity()
	if err != nil {
		t.Fatalf("loadOrCreatePCIdentity: %v", err)
	}
	mgr, err := NewRelayManager(pcID, nil)
	if err != nil {
		t.Fatalf("NewRelayManager: %v", err)
	}
	defer mgr.Stop()
	mgr.StartOrReload(RelayConfig{
		Enabled:  true,
		RelayURL: relay.wsBaseURL(),
	})
	if err := mgr.WaitRegistered(5 * time.Second); err != nil {
		t.Fatalf("WaitRegistered: %v", err)
	}

	_, dev := addTestWebAuthorizedDevice(t, mgr, "bob")

	uiNonces := newFedUINonceManager()
	mux := http.NewServeMux()
	checkAuth := newWebCheckAuth("secret-token-for-web-test", false, false, nil, mgr)
	registerWebPageRoutesWithNonce(mux, checkAuth, uiNonces)
	mux.HandleFunc("/api/sessions", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		ra, ok := RelayAuthFromContext(r.Context())
		if !ok || !ra.IsWebGateway() || ra.IsMobileMTLS() || ra.MobileDeviceID != "" || ra.MobileDeviceFP != "" {
			http.Error(w, "bad relay auth context", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             true,
			"transport":      ra.Transport,
			"web_session_id": ra.WebSessionID,
			"gateway_fp":     ra.GatewayFP,
		})
	})

	relayHandler := wrapRelayInternalHandler(mgr, withSecurityHeaders(mux))
	relaySrv := &http.Server{
		Handler:     relayHandler,
		ConnContext: InjectRelayConnContext,
	}
	go func() {
		_ = relaySrv.Serve(mgr.Listener())
	}()
	defer relaySrv.Close()

	// 1. Unauthorized gateway cert on ALPNWeb MUST be rejected at TLS 1.3 handshake!
	unauthGW, _ := relayproto.GenerateIdentity("unauth-gw")
	ctxBad, cancelBad := context.WithTimeout(context.Background(), 4*time.Second)
	if ys, tc, ws, err := relay.dialALPNWeb(ctxBad, unauthGW, pcID.SPKIFP); err == nil {
		_ = ys.Close()
		_ = tc.Close()
		_ = ws.CloseNow()
		cancelBad()
		t.Fatal("expected ALPNWeb handshake rejection for unauthorized gw_fp")
	}
	cancelBad()

	// 2. Grant valid web session, then establish real ALPNWeb TLS 1.3 + yamux tunnel.
	gwID, _ := relayproto.GenerateIdentity("auth-gw")
	loginID, _ := relayproto.RandomHex(16)
	mobileAuth := RelayAuthContext{
		Transport:      RelayTransportMobileRelay,
		MobileDeviceID: dev.DeviceID,
		MobileDeviceFP: dev.DeviceFP,
	}
	grant := grantTestWebSessionViaHTTP(t, relayHandler, mobileAuth, gwID, loginID, "app.ifly.qzz.io", 3600)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	ySess, tlsConn, dataWS, err := relay.dialALPNWeb(ctx, gwID, pcID.SPKIFP)
	if err != nil {
		t.Fatalf("dialALPNWeb failed: %v", err)
	}
	defer func() {
		_ = ySess.Close()
		_ = tlsConn.Close()
		_ = dataWS.CloseNow()
	}()

	httpCli := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return ySess.OpenStream()
			},
		},
		Timeout: 5 * time.Second,
	}

	// 3. Business route GET /api/sessions succeeds with strong RelayTransportWeb context.
	resp, err := httpCli.Get("http://app.ifly.qzz.io/api/sessions")
	if err != nil {
		t.Fatalf("GET /api/sessions over ALPNWeb: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/sessions expected 200, got %d: %s", resp.StatusCode, string(body))
	}
	var sessResp map[string]any
	if err := json.Unmarshal(body, &sessResp); err != nil {
		t.Fatalf("unmarshal /api/sessions: %v", err)
	}
	if sessResp["transport"] != string(RelayTransportWeb) ||
		sessResp["web_session_id"] != grant.WebSessionID ||
		sessResp["gateway_fp"] != gwID.SPKIFP {
		t.Fatalf("unexpected RelayAuthContext injected: %+v", sessResp)
	}

	// 4. GET /chat over ALPNWeb MUST NOT mint iflyterm_ui_sid or inject iflyterm-ui-nonce!
	chatReq, _ := http.NewRequest(http.MethodGet, "http://app.ifly.qzz.io/chat", nil)
	chatReq.Header.Set("Sec-Fetch-Mode", "navigate")
	chatResp, err := httpCli.Do(chatReq)
	if err != nil {
		t.Fatalf("GET /chat over ALPNWeb: %v", err)
	}
	chatBody, _ := io.ReadAll(chatResp.Body)
	_ = chatResp.Body.Close()
	if chatResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /chat expected 200, got %d", chatResp.StatusCode)
	}
	if strings.Contains(string(chatBody), "iflyterm-ui-nonce") {
		t.Fatal("P0-1 VIOLATION: ALPNWeb GET /chat leaked iflyterm-ui-nonce")
	}
	for _, c := range chatResp.Cookies() {
		if c.Name == fedUISessionCookieName {
			t.Fatal("P0-1 VIOLATION: ALPNWeb GET /chat issued iflyterm_ui_sid cookie")
		}
	}

	// 5. Quota & pendingControlRefresh isolation: activeWebTotal == 1 while mobile activeTotal == 0!
	mgr.authMu.Lock()
	gotMobileActive := mgr.activeTotal
	gotWebActive := mgr.activeWebTotal
	mgr.authMu.Unlock()
	if gotWebActive != 1 {
		t.Fatalf("expected activeWebTotal=1, got %d", gotWebActive)
	}
	if gotMobileActive != 0 {
		t.Fatalf("web tunnel MUST NOT increment mobile activeTotal (want 0, got %d)", gotMobileActive)
	}
	snap := mgr.Status()
	if snap.ActiveSessions != 0 || snap.ActiveWebSessions != 1 {
		t.Fatalf("unexpected status snapshot: %+v", snap)
	}

	// 6. High-risk route over live ALPNWeb tunnel returns 403.
	hiReq, _ := http.NewRequest(http.MethodPost, "http://app.ifly.qzz.io/api/server/upgrade", strings.NewReader(`{"manual":true}`))
	hiResp, err := httpCli.Do(hiReq)
	if err != nil {
		t.Fatalf("POST /api/server/upgrade over ALPNWeb: %v", err)
	}
	_ = hiResp.Body.Close()
	if hiResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for high-risk route over ALPNWeb, got %d", hiResp.StatusCode)
	}
}

func TestWebSessionP01RedTeamFailClosed403(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)

	pcID, err := loadOrCreatePCIdentity()
	if err != nil {
		t.Fatalf("loadOrCreatePCIdentity: %v", err)
	}
	mgr, err := NewRelayManager(pcID, nil)
	if err != nil {
		t.Fatalf("NewRelayManager: %v", err)
	}
	defer mgr.Stop()

	_, dev := addTestWebAuthorizedDevice(t, mgr, "redteam")
	gwID, _ := relayproto.GenerateIdentity("gw-redteam")
	loginID, _ := relayproto.RandomHex(16)

	relay := newInMemFedRelay(t)
	fedMgr, _, _ := newTestFedNode(t, relay, "host-redteam", nil)
	uiNonces := newFedUINonceManager()
	webToken := "secret-web-token-redteam-1234567890"
	uiSid := uiNonces.IssueBrowserSession()
	uiNonce := uiNonces.Nonce()

	checkAuth := newWebCheckAuth(webToken, false, false, nil, mgr)
	mux := http.NewServeMux()
	registerFedControlRoutes(mux, fedMgr, nil, mgr, checkAuth, uiNonces, webToken, false)
	registerLocalPathRoutes(mux, checkAuth)

	// Register stubs for high-risk routes so any bypass would return 200 instead of 404/403.
	highRiskStubs := []string{
		"/api/voice/config/external",
		"/api/voice/config/reset-auto",
		"/api/voice/import-agent",
		"/api/voice/import-pi",
		"/api/voice/memory/export",
		"/api/voice/memory/import",
		"/api/voice/rules",
		"/api/voice/rules/behavior",
		"/api/voice/rules/confirm",
		"/api/voice/rules/pr_12345678",
		"/api/diag/log",
		"/api/diag/status",
		"/api/diag/live",
		"/api/diag/voice-perf/config",
		"/api/astudio/launch",
		"/api/server/upgrade",
		"/api/sessions/open-terminal",
		"/api/agy/hook",
		"/api/agy/internal/auth-event",
		"/api/agy/internal/askpass",
	}
	for _, p := range highRiskStubs {
		route := p
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			if !checkAuth(w, r) {
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("SHOULD_NOT_REACH"))
		})
	}
	mux.HandleFunc("/api/sessions", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	relayHandler := wrapRelayInternalHandler(mgr, withSecurityHeaders(mux))

	// Issue a REAL valid WebSession so auth passes session validity and ONLY route/transport gates decide.
	grant := grantTestWebSessionViaHTTP(t, relayHandler, RelayAuthContext{
		Transport:      RelayTransportMobileRelay,
		MobileDeviceID: dev.DeviceID,
		MobileDeviceFP: dev.DeviceFP,
	}, gwID, loginID, "app.ifly.qzz.io", 3600)

	webAuth := RelayAuthContext{
		Transport:    RelayTransportWeb,
		WebSessionID: grant.WebSessionID,
		GatewayFP:    gwID.SPKIFP,
	}

	// Sanity check: normal route /api/sessions passes for valid WebSession.
	{
		req := httptest.NewRequest(http.MethodGet, "https://app.ifly.qzz.io/api/sessions", nil)
		req = withRelayCtx(req, webAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("sanity check /api/sessions expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// Comprehensive P0-1 + §4.4 denylist cases (including case variations & path traversal obfuscation).
	cases := []struct {
		method string
		target string
		host   string
	}{
		// Federation privileged routes (requireFedPrivilegedAuth + send + cancel + write methods)
		{http.MethodPost, "/api/fed/hosts/alias", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/fed/hosts/revoke", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/fed/lockdown", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/fed/exposures", "app.ifly.qzz.io"},
		{http.MethodDelete, "/api/fed/exposures/exp-1", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/fed/turns/turn-1/takeover", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/fed/send", "app.ifly.qzz.io"},
		{http.MethodGet, "/api/fed/send", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/fed/reqs/req-1/cancel", "app.ifly.qzz.io"},
		{http.MethodGet, "/api/fed/reqs/req-1/cancel", "app.ifly.qzz.io"},
		{http.MethodPut, "/api/fed/hosts", "app.ifly.qzz.io"},
		// Voice config / import / memory export & import
		{http.MethodPost, "/api/voice/config/external", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/voice/config/reset-auto", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/voice/import-agent", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/voice/import-pi", "app.ifly.qzz.io"},
		{http.MethodGet, "/api/voice/memory/export", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/voice/memory/import", "app.ifly.qzz.io"},
		{http.MethodGet, "/api/voice/rules", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/voice/rules", "app.ifly.qzz.io"},
		{http.MethodPatch, "/api/voice/rules/behavior", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/voice/rules/confirm", "app.ifly.qzz.io"},
		{http.MethodDelete, "/api/voice/rules/pr_12345678", "app.ifly.qzz.io"},
		// Diagnostics, desktop launch, upgrade, open-terminal
		{http.MethodGet, "/api/diag/status", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/diag/log", "app.ifly.qzz.io"},
		{http.MethodGet, "/api/diag/live", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/diag/voice-perf/config", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/astudio/launch", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/server/upgrade", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/sessions/open-terminal", "app.ifly.qzz.io"},
		// Internal loopback hooks & local paths
		{http.MethodPost, "/api/agy/hook", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/agy/internal/auth-event", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/agy/internal/askpass", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/local/stat-paths", "app.ifly.qzz.io"},
		// Mobile internal signaling endpoints (even with tailterm.relay.local host)
		{http.MethodPost, p2p.SignalPath, p2p.SignalHost},
		{http.MethodGet, p2p.PingPath, p2p.SignalHost},
		{http.MethodPost, webSessionPathGrant, p2p.SignalHost},
		{http.MethodGet, webSessionPathList, p2p.SignalHost},
		{http.MethodPost, webSessionPathRevoke, p2p.SignalHost},
		// Case-variation & path-traversal evasion attempts
		{http.MethodPost, "/API/FED/LOCKDOWN", "app.ifly.qzz.io"},
		{http.MethodPost, "/Api/Fed/Send", "app.ifly.qzz.io"},
		{http.MethodGet, "/API/Voice/Memory/Export", "app.ifly.qzz.io"},
		{http.MethodGet, "/api/sessions/../diag/status", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/sessions/..%2fserver/upgrade", "app.ifly.qzz.io"},
		{http.MethodPost, "/api/server//upgrade", "app.ifly.qzz.io"},
		{http.MethodPost, "/_IFLYTERM/web-session/grant", p2p.SignalHost},
		{http.MethodPost, "/api/agy/..%5clocal/stat-paths", "app.ifly.qzz.io"},
	}

	for _, tc := range cases {
		// Layer 1: Full relayHTTP stack (wrapRelayInternalHandler + newWebCheckAuth + mux)
		req := httptest.NewRequest(tc.method, "https://"+tc.host+tc.target, strings.NewReader(`{}`))
		req.Host = tc.host
		// Even if attacker somehow possessed valid local cookies & UI nonce, WebGateway MUST STILL get 403!
		req.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: webToken})
		req.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: uiSid})
		req.Header.Set("Origin", "https://"+tc.host)
		req.Header.Set(fedUINonceHeader, uiNonce)
		req = withRelayCtx(req, webAuth)
		rec := httptest.NewRecorder()
		relayHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("[full-stack] %s %s expected 403 for WebGateway, got %d (%s)", tc.method, tc.target, rec.Code, rec.Body.String())
		}

		// Layer 2: Direct newWebCheckAuth check (verifying defense-in-depth inside web.go itself)
		req2 := httptest.NewRequest(tc.method, "https://"+tc.host+tc.target, strings.NewReader(`{}`))
		req2.Host = tc.host
		req2 = withRelayCtx(req2, webAuth)
		rec2 := httptest.NewRecorder()
		if checkAuth(rec2, req2) || rec2.Code != http.StatusForbidden {
			t.Errorf("[newWebCheckAuth] %s %s expected 403 for WebGateway, got code=%d", tc.method, tc.target, rec2.Code)
		}
	}

	// Layer 3: Direct requireFedPrivilegedAuth (bypassing newWebCheckAuth with permissive stub) MUST STILL 403!
	permissiveCheck := func(w http.ResponseWriter, r *http.Request) bool { return true }
	reqFed := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/lockdown", strings.NewReader(`{"lockdown":true}`))
	reqFed.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: webToken})
	reqFed.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: uiSid})
	reqFed.Header.Set("Origin", "http://127.0.0.1:7681")
	reqFed.Header.Set(fedUINonceHeader, uiNonce)
	reqFed = withRelayCtx(reqFed, webAuth)
	recFed := httptest.NewRecorder()
	if requireFedPrivilegedAuth(recFed, reqFed, permissiveCheck, mgr, uiNonces, webToken, false) || recFed.Code != http.StatusForbidden {
		t.Fatalf("requireFedPrivilegedAuth MUST return 403 for WebGateway, got code=%d body=%s", recFed.Code, recFed.Body.String())
	}

	// Unknown Transport kind -> Fail-Closed 403 in newWebCheckAuth.
	reqUnk := httptest.NewRequest(http.MethodGet, "https://app.ifly.qzz.io/api/sessions", nil)
	reqUnk = withRelayCtx(reqUnk, RelayAuthContext{
		Transport:      RelayTransportKind("bogus_transport"),
		MobileDeviceFP: dev.DeviceFP,
		WebSessionID:   grant.WebSessionID,
		GatewayFP:      gwID.SPKIFP,
	})
	recUnk := httptest.NewRecorder()
	if checkAuth(recUnk, reqUnk) || recUnk.Code != http.StatusForbidden {
		t.Fatalf("unknown transport expected 403, got code=%d", recUnk.Code)
	}
}

func TestWebSessionTouchMobileActivityExcluded(t *testing.T) {
	// 1. Direct unit tests on isRemoteOrMobileClient.
	webReq := httptest.NewRequest(http.MethodGet, "https://app.ifly.qzz.io/api/agy/auth/pending?pid=123&embed=1", nil)
	webReq.RemoteAddr = "web://0123456789abcdef0123456789abcdef"
	webReq = withRelayCtx(webReq, RelayAuthContext{
		Transport:    RelayTransportWeb,
		WebSessionID: "0123456789abcdef0123456789abcdef",
		GatewayFP:    strings.Repeat("a", 64),
	})
	if isRemoteOrMobileClient(webReq) {
		t.Fatal("P1-1 VIOLATION: isRemoteOrMobileClient MUST return false for RelayTransportWeb (even with embed=1)")
	}

	mobRelayReq := httptest.NewRequest(http.MethodGet, "http://tailterm.relay.local/api/agy/auth/pending?pid=123", nil)
	mobRelayReq = withRelayCtx(mobRelayReq, RelayAuthContext{
		Transport:      RelayTransportMobileRelay,
		MobileDeviceID: "dev_1",
		MobileDeviceFP: strings.Repeat("b", 64),
	})
	if !isRemoteOrMobileClient(mobRelayReq) {
		t.Fatal("isRemoteOrMobileClient expected true for RelayTransportMobileRelay")
	}

	mobP2PReq := httptest.NewRequest(http.MethodGet, "http://tailterm.relay.local/api/agy/auth/pending?pid=123", nil)
	mobP2PReq = withRelayCtx(mobP2PReq, RelayAuthContext{
		Transport:      RelayTransportMobileP2P,
		MobileDeviceID: "dev_1",
		MobileDeviceFP: strings.Repeat("b", 64),
	})
	if !isRemoteOrMobileClient(mobP2PReq) {
		t.Fatal("isRemoteOrMobileClient expected true for RelayTransportMobileP2P")
	}

	// 2. End-to-end via /api/agy/auth/pending: WebGateway MUST NOT trigger TouchMobileActivity().
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(context.Background(), mux, func(w http.ResponseWriter, r *http.Request) bool { return true }, func(uint32) string { return "" })
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, webReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/agy/auth/pending expected 200, got %d", rec.Code)
	}
	if mgr.authPrompts.HasActiveMobile() {
		t.Fatal("P1-1 VIOLATION: RelayTransportWeb request triggered TouchMobileActivity()!")
	}
	// Mobile mTLS request DOES trigger TouchMobileActivity().
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, mobRelayReq)
	if rec2.Code != http.StatusOK {
		t.Fatalf("mobile GET /api/agy/auth/pending expected 200, got %d", rec2.Code)
	}
	if !mgr.authPrompts.HasActiveMobile() {
		t.Fatal("expected RelayTransportMobileRelay request to trigger TouchMobileActivity()")
	}
}

func TestWebSessionRevokeAndCascadeDisconnect(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)

	relay := newInMemWebRelay(t)
	pcID, err := loadOrCreatePCIdentity()
	if err != nil {
		t.Fatalf("loadOrCreatePCIdentity: %v", err)
	}
	mgr, err := NewRelayManager(pcID, nil)
	if err != nil {
		t.Fatalf("NewRelayManager: %v", err)
	}
	defer mgr.Stop()
	mgr.StartOrReload(RelayConfig{
		Enabled:  true,
		RelayURL: relay.wsBaseURL(),
	})
	if err := mgr.WaitRegistered(5 * time.Second); err != nil {
		t.Fatalf("WaitRegistered: %v", err)
	}

	_, devA := addTestWebAuthorizedDevice(t, mgr, "phoneA")
	_, devB := addTestWebAuthorizedDevice(t, mgr, "phoneB")
	_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)

	authA := RelayAuthContext{Transport: RelayTransportMobileRelay, MobileDeviceID: devA.DeviceID, MobileDeviceFP: devA.DeviceFP}
	authB := RelayAuthContext{Transport: RelayTransportMobileRelay, MobileDeviceID: devB.DeviceID, MobileDeviceFP: devB.DeviceFP}

	// Grant 3 web sessions: s1 & s2 issued by devA, s3 issued by devB.
	gw1, _ := relayproto.GenerateIdentity("gw-1")
	gw2, _ := relayproto.GenerateIdentity("gw-2")
	gw3, _ := relayproto.GenerateIdentity("gw-3")
	lid1, _ := relayproto.RandomHex(16)
	lid2, _ := relayproto.RandomHex(16)
	lid3, _ := relayproto.RandomHex(16)

	g1 := grantTestWebSessionViaHTTP(t, relayHandler, authA, gw1, lid1, "app.ifly.qzz.io", 3600)
	g2 := grantTestWebSessionViaHTTP(t, relayHandler, authA, gw2, lid2, "app.ifly.qzz.io", 3600)
	g3 := grantTestWebSessionViaHTTP(t, relayHandler, authB, gw3, lid3, "app.ifly.qzz.io", 3600)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ys1, tc1, ws1, err := relay.dialALPNWeb(ctx, gw1, pcID.SPKIFP)
	if err != nil {
		t.Fatalf("dial gw1: %v", err)
	}
	defer func() { _ = ys1.Close(); _ = tc1.Close(); _ = ws1.CloseNow() }()

	ys2, tc2, ws2, err := relay.dialALPNWeb(ctx, gw2, pcID.SPKIFP)
	if err != nil {
		t.Fatalf("dial gw2: %v", err)
	}
	defer func() { _ = ys2.Close(); _ = tc2.Close(); _ = ws2.CloseNow() }()

	ys3, tc3, ws3, err := relay.dialALPNWeb(ctx, gw3, pcID.SPKIFP)
	if err != nil {
		t.Fatalf("dial gw3: %v", err)
	}
	defer func() { _ = ys3.Close(); _ = tc3.Close(); _ = ws3.CloseNow() }()

	waitClosed := func(name string, ys *yamux.Session) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if ys.IsClosed() {
				return
			}
			if _, perr := ys.Ping(); perr != nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("expected web tunnel %s to close promptly after revoke", name)
	}

	// Scenario A: POST /_iflyterm/web-session/revoke single session (g1) kicks ys1 immediately, leaves ys2 & ys3 alive.
	revBody, _ := json.Marshal(map[string]any{"web_session_id": g1.WebSessionID})
	revReq := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+webSessionPathRevoke, bytes.NewReader(revBody))
	revReq.Host = p2p.SignalHost
	revReq = withRelayCtx(revReq, authA)
	revRec := httptest.NewRecorder()
	relayHandler.ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusOK {
		t.Fatalf("single revoke expected 200, got %d: %s", revRec.Code, revRec.Body.String())
	}
	waitClosed("ys1", ys1)
	if _, err := ys2.Ping(); err != nil {
		t.Fatalf("ys2 should remain healthy after revoking g1: %v", err)
	}
	if _, err := ys3.Ping(); err != nil {
		t.Fatalf("ys3 should remain healthy after revoking g1: %v", err)
	}
	// Re-dialing with revoked gw1 MUST fail TLS handshake!
	reCtx, reCancel := context.WithTimeout(context.Background(), 3*time.Second)
	if ysBad, tcBad, wsBad, err := relay.dialALPNWeb(reCtx, gw1, pcID.SPKIFP); err == nil {
		_ = ysBad.Close()
		_ = tcBad.Close()
		_ = wsBad.CloseNow()
		reCancel()
		t.Fatal("revoked gw1 MUST be rejected on ALPNWeb re-dial")
	}
	reCancel()

	// Scenario B: RevokeDevice(devA) cascade-revokes g2 and kicks ys2 immediately, while devB's g3/ys3 stays alive!
	if _, err := mgr.RevokeDevice(devA.DeviceFP); err != nil {
		t.Fatalf("RevokeDevice(devA): %v", err)
	}
	waitClosed("ys2", ys2)
	if mgr.IsWebSessionAuthorized(g2.WebSessionID, gw2.SPKIFP) {
		t.Fatal("g2 MUST be unauthorized after issuing mobile devA is revoked")
	}
	if !mgr.IsWebSessionAuthorized(g3.WebSessionID, gw3.SPKIFP) {
		t.Fatal("g3 issued by non-revoked devB MUST remain authorized")
	}
	if _, err := ys3.Ping(); err != nil {
		t.Fatalf("ys3 issued by devB should remain healthy: %v", err)
	}

	// Scenario C: POST /_iflyterm/web-session/revoke {all:true} from devB kicks remaining ys3 immediately.
	revAllBody, _ := json.Marshal(map[string]any{"all": true})
	revAllReq := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+webSessionPathRevoke, bytes.NewReader(revAllBody))
	revAllReq.Host = p2p.SignalHost
	revAllReq = withRelayCtx(revAllReq, authB)
	revAllRec := httptest.NewRecorder()
	relayHandler.ServeHTTP(revAllRec, revAllReq)
	if revAllRec.Code != http.StatusOK {
		t.Fatalf("revoke all expected 200, got %d: %s", revAllRec.Code, revAllRec.Body.String())
	}
	waitClosed("ys3", ys3)
	if mgr.IsWebSessionAuthorized(g3.WebSessionID, gw3.SPKIFP) {
		t.Fatal("g3 MUST be unauthorized after revoke all")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mgr.authMu.Lock()
		n := mgr.activeWebTotal
		mgr.authMu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mgr.authMu.Lock()
	if mgr.activeWebTotal != 0 {
		t.Fatalf("expected activeWebTotal=0 after all revoked, got %d", mgr.activeWebTotal)
	}
	mgr.authMu.Unlock()
}

func TestBlockedDownloadFileWebAndFedSensitiveNames(t *testing.T) {
	// Place files inside an ordinary temp directory (OUTSIDE stateRootDir) to prove
	// filename-level defense-in-depth blocks them regardless of directory!
	dir := t.TempDir()
	blockedNames := []string{
		"web_sessions.json",
		"WEB_SESSIONS.JSON",
		"voice.json",
		"fed_hosts.json",
		"fed_exposures.json",
		"paired_hosts.json",
		"fed-exposures.json",
		"fed-config.json",
		"fed-audit.jsonl",
		"fed-reqs-state.json",
	}
	for _, name := range blockedNames {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("{}\n"), 0600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		if !isBlockedDownloadFile(p) {
			t.Errorf("isBlockedDownloadFile(%q) expected true, got false", name)
		}
	}

	okFile := filepath.Join(dir, "meeting-notes.txt")
	if err := os.WriteFile(okFile, []byte("hello\n"), 0600); err != nil {
		t.Fatalf("write okFile: %v", err)
	}
	if isBlockedDownloadFile(okFile) {
		t.Errorf("isBlockedDownloadFile(%q) expected false for normal text file", okFile)
	}
}
