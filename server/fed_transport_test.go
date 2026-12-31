package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/kegechen/iflyterm/p2p"
	"wt-mirror/internal/relayproto"
)

// inMemFedRelay is a lightweight in-process Relay bridge implementing /v1/connect?purpose=...
// and forwarding accepted raw connections directly to the target host's TLS acceptor (same wire semantics as tailterm-relay).
type inMemFedRelay struct {
	srv         *httptest.Server
	mu          sync.Mutex
	acceptors   map[string]func(ws *websocket.Conn, conn net.Conn, cancel context.CancelFunc)
	connectCnt  atomic.Int32
}

func newInMemFedRelay(t *testing.T) *inMemFedRelay {
	t.Helper()
	r := &inMemFedRelay{
		acceptors: make(map[string]func(ws *websocket.Conn, conn net.Conn, cancel context.CancelFunc)),
	}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != relayproto.PathConnect {
			http.NotFound(w, req)
			return
		}
		nodeID := req.Header.Get(relayproto.HeaderNode)
		r.mu.Lock()
		acc := r.acceptors[nodeID]
		r.mu.Unlock()
		if acc == nil {
			ws, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err == nil {
				_ = ws.Close(relayproto.ClosePCOffline, "offline")
			}
			return
		}
		ws, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		r.connectCnt.Add(1)
		readyBytes, _ := json.Marshal(relayproto.ControlMsg{Type: "ready"})
		if err := ws.Write(req.Context(), websocket.MessageText, readyBytes); err != nil {
			_ = ws.CloseNow()
			return
		}
		ws.SetReadLimit(relayproto.MaxDataReadLimit)
		c1, c2 := net.Pipe()
		wsCtx, wsCancel := context.WithCancel(context.Background())
		wsConn := relayproto.NewChunkedConn(websocket.NetConn(wsCtx, ws, websocket.MessageBinary), relayproto.DataWriteChunkSize)
		hostCancel := func() { _ = c2.Close() }
		acc(ws, c2, hostCancel)

		defer wsCancel()
		defer c1.Close()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = io.Copy(c1, wsConn)
			_ = c1.Close()
		}()
		go func() {
			defer wg.Done()
			_, _ = io.Copy(wsConn, c1)
			// Graceful close lets the peer drain the final WebSocket frame (e.g. FedPairResp) before EOF.
			_ = ws.Close(websocket.StatusNormalClosure, "eof")
		}()
		wg.Wait()
	}))
	t.Cleanup(func() {
		r.srv.CloseClientConnections()
		r.srv.Close()
	})
	return r
}

func (r *inMemFedRelay) wsURL() string {
	return "wss://" + strings.TrimPrefix(r.srv.URL, "https://") + "/v1"
}

func (r *inMemFedRelay) tlsConfig() *tls.Config {
	return &tls.Config{
		RootCAs:    r.srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
		MinVersion: tls.VersionTLS12,
	}
}

func (r *inMemFedRelay) registerHost(id *relayproto.Identity, fedMgr *FedManager) {
	r.mu.Lock()
	r.acceptors[id.NodeID] = func(ws *websocket.Conn, rawConn net.Conn, cancel context.CancelFunc) {
		var peerFP string
		tlsCfg := &tls.Config{
			MinVersion:             tls.VersionTLS13,
			MaxVersion:             tls.VersionTLS13,
			SessionTicketsDisabled: true,
			Certificates:           []tls.Certificate{id.Cert},
			ClientAuth:             tls.RequireAnyClientCert,
			NextProtos:             []string{ALPNFedMux, ALPNFedPair},
			VerifyConnection: func(cs tls.ConnectionState) error {
				fp, err := relayproto.VerifyPeerSPKI(cs, "", "")
				if err != nil {
					return err
				}
				switch cs.NegotiatedProtocol {
				case ALPNFedMux:
					if _, err := fedMgr.VerifyInboundFedHost(fp); err != nil {
						return err
					}
					peerFP = fp
					return nil
				case ALPNFedPair:
					if !fedMgr.HasActiveHostPairing() {
						return errors.New("no active host pairing")
					}
					peerFP = fp
					return nil
				default:
					return errors.New("unsupported alpn")
				}
			},
		}
		tlsConn := tls.Server(rawConn, tlsCfg)
		go func() {
			if err := tlsConn.Handshake(); err != nil {
				cancel()
				_ = tlsConn.Close()
				return
			}
			switch tlsConn.ConnectionState().NegotiatedProtocol {
			case ALPNFedPair:
				fedMgr.HandleIncomingFedPairConn(context.Background(), tlsConn, nil, cancel, peerFP)
			case ALPNFedMux:
				fedMgr.HandleIncomingFedMuxConn(tlsConn, nil, cancel, peerFP)
			default:
				cancel()
				_ = tlsConn.Close()
			}
		}()
	}
	r.mu.Unlock()
}

type mockFedExecutor struct {
	mu               sync.Mutex
	busy             bool
	delivered        []FedEnvelope
	cancelledReqs    []string
	cancelledPrincID []string
	cancelAllCalls   int
	sessions         []FedExposedSessionSummary
}

func (e *mockFedExecutor) Deliver(_ context.Context, _ FedPrincipal, grant *FedExposureGrant, env FedEnvelope, _ SanitizedPayload, queueIfBusy bool) (FedDeliverResult, error) {
	if grant == nil {
		return FedDeliverResult{}, errors.New("bug: Deliver called with nil grant")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.busy && !queueIfBusy {
		return FedDeliverResult{Busy: true, RunState: "running"}, nil
	}
	e.delivered = append(e.delivered, env)
	return FedDeliverResult{Accepted: true, Queued: e.busy && queueIfBusy}, nil
}

func (e *mockFedExecutor) Cancel(_ context.Context, reqID string) error {
	e.mu.Lock()
	e.cancelledReqs = append(e.cancelledReqs, reqID)
	e.mu.Unlock()
	return nil
}

func (e *mockFedExecutor) CancelByPrincipal(_ context.Context, principalID string) int {
	e.mu.Lock()
	e.cancelledPrincID = append(e.cancelledPrincID, principalID)
	e.mu.Unlock()
	return 1
}

func (e *mockFedExecutor) CancelAll(_ context.Context) int {
	e.mu.Lock()
	e.cancelAllCalls++
	e.mu.Unlock()
	return 1
}

func (e *mockFedExecutor) ListExposedSessions(_ context.Context, _ FedPrincipal, _ *EgressPrivacyGateway) ([]FedExposedSessionSummary, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]FedExposedSessionSummary(nil), e.sessions...), nil
}

func newTestFedNode(t *testing.T, relay *inMemFedRelay, label string, exec FedSessionExecutor) (*FedManager, *relayproto.Identity, *http.Server) {
	t.Helper()
	nodeDir := t.TempDir()
	id, err := relayproto.GenerateIdentity(label)
	if err != nil {
		t.Fatalf("GenerateIdentity: %v", err)
	}
	store, err := NewFedStoreInDir(nodeDir)
	if err != nil {
		t.Fatalf("NewFedStoreInDir: %v", err)
	}
	reqs := NewFedReqStore(filepath.Join(nodeDir, "fed-reqs.json"))
	gw := &EgressPrivacyGateway{
		HomeDir:  `C:\Users\tester`,
		Username: "tester",
		Hostname: label,
	}
	audit := NewFedAuditLogger(filepath.Join(nodeDir, "fed-audit.jsonl"))
	cfg := RelayConfig{Enabled: true, RelayURL: relay.wsURL(), RelayToken: "test-secret-token"}

	mgr, err := NewFedManager(FedManagerOptions{
		Identity:    id,
		Store:       store,
		ReqStore:    reqs,
		Privacy:     gw,
		Audit:       audit,
		Executor:    exec,
		OuterTLS:    relay.tlsConfig(),
		CfgProvider: func() (RelayConfig, bool) { return cfg, true },
		HostLabel:   label,
	})
	if err != nil {
		t.Fatalf("NewFedManager: %v", err)
	}
	mgr.minOutboundDialInterval = 0
	httpSrv := mgr.NewFedHTTPServer()
	go func() { _ = httpSrv.Serve(mgr.FedListener()) }()
	t.Cleanup(func() {
		_ = httpSrv.Close()
		mgr.Stop()
	})
	relay.registerHost(id, mgr)
	return mgr, id, httpSrv
}

func TestFedTransport_PairIsolateMessagesBusyP2PUpgradeIdleReapAndRevoke(t *testing.T) {
	relay := newInMemFedRelay(t)
	execB := &mockFedExecutor{
		sessions: []FedExposedSessionSummary{
			{
				SessionKey:    "conv:sess01",
				Alias:         "构建机",
				Title:         `Fix C:\Users\tester\.ssh\id_rsa on 192.168.50.9`,
				WorkspaceName: "iflyterm",
				Tier:          FedTierReadOnly,
				ExpiresAtMs:   time.Now().Add(2 * time.Hour).UnixMilli(),
			},
		},
	}

	mgrA, idA, _ := newTestFedNode(t, relay, "win-dev", nil)
	mgrB, idB, _ := newTestFedNode(t, relay, "kylin-arm64", execB)

	// 1. Pre-flight check: mismatched relay_url MUST fail locally without hitting network!
	beforeCnt := relay.connectCnt.Load()
	badURI, _ := BuildFedPairURI("wss://other-relay.example.com/v1", idB.NodeID, idB.SPKIFP, strings.Repeat("a", 32), "kylin")
	if _, err := mgrA.AcceptHostPairing(context.Background(), badURI, ""); err == nil || err.(*FedProtoError).Code != FedErrRelayURLMismatch {
		t.Fatalf("expected %s pre-flight error, got %v", FedErrRelayURLMismatch, err)
	}
	if relay.connectCnt.Load() != beforeCnt {
		t.Fatal("relay_url_mismatch must fail BEFORE dialing Relay")
	}

	// 2. Host-to-host bidirectional pairing over ALPN iflyterm-fed-pair/1.
	pairStart, err := mgrB.StartHostPairing(5 * time.Minute)
	if err != nil {
		t.Fatalf("StartHostPairing: %v", err)
	}
	if !strings.HasPrefix(pairStart.PairURI, "iflyterm://fed-pair?") {
		t.Fatalf("unexpected PairURI: %s", pairStart.PairURI)
	}
	if !strings.Contains(RedactFedPairURI(pairStart.PairURI), "code=<REDACTED>") {
		t.Fatalf("RedactFedPairURI did not redact code")
	}

	pairedB, err := mgrA.AcceptHostPairing(context.Background(), pairStart.PairURI, "kylin")
	if err != nil {
		t.Fatalf("AcceptHostPairing: %v", err)
	}
	if pairedB.Handle != "kylin" || pairedB.HostFP != idB.SPKIFP {
		t.Fatalf("unexpected paired host on A: %+v", pairedB)
	}
	if st := mgrB.HostPairStatus(); !st.Consumed || st.Active || st.PairedHost == nil || st.PairedHost.HostFP != idA.SPKIFP {
		t.Fatalf("Host B pairing status not consumed cleanly: %+v", st)
	}

	// 3. Route physical isolation on fedHTTP: /ws, /api/agy/file, /admin/* MUST return 404!
	for _, forbiddenPath := range []string{"/ws", "/api/agy/file", "/api/agy/new", "/admin/relay/status", "/_iflyterm/p2p/negotiate"} {
		req, _ := http.NewRequest(http.MethodGet, "http://fed.iflyterm.internal"+forbiddenPath, nil)
		resp, _, err := mgrA.DoFedRequest(context.Background(), idB.SPKIFP, req)
		if err != nil {
			t.Fatalf("DoFedRequest %s: %v", forbiddenPath, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("fedHTTP %s MUST return 404, got %d", forbiddenPath, resp.StatusCode)
		}
	}

	// 4. GET /fed/v1/hello & GET /fed/v1/sessions (verify metadata goes through EgressPrivacyGateway!).
	helloReq, _ := http.NewRequest(http.MethodGet, "http://fed.iflyterm.internal/fed/v1/hello", nil)
	helloResp, trKind, err := mgrA.DoFedRequest(context.Background(), idB.SPKIFP, helloReq)
	if err != nil || helloResp.StatusCode != http.StatusOK || trKind != FedTransportRelay {
		t.Fatalf("GET /fed/v1/hello failed: status=%v tr=%s err=%v", helloResp, trKind, err)
	}
	var hello FedHelloResponse
	_ = json.NewDecoder(helloResp.Body).Decode(&hello)
	helloResp.Body.Close()
	if !hello.OK || hello.NodeID != idB.NodeID || hello.PrivacyPolicy != FedPrivacyPolicyStrict {
		t.Fatalf("unexpected hello response: %+v", hello)
	}

	sessReq, _ := http.NewRequest(http.MethodGet, "http://fed.iflyterm.internal/fed/v1/sessions", nil)
	sessResp, _, err := mgrA.DoFedRequest(context.Background(), idB.SPKIFP, sessReq)
	if err != nil || sessResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /fed/v1/sessions failed: err=%v", err)
	}
	var sessBody struct {
		OK       bool                       `json:"ok"`
		Sessions []FedExposedSessionSummary `json:"sessions"`
	}
	_ = json.NewDecoder(sessResp.Body).Decode(&sessBody)
	sessResp.Body.Close()
	if len(sessBody.Sessions) != 1 {
		t.Fatalf("expected 1 session, got %+v", sessBody.Sessions)
	}
	if strings.Contains(sessBody.Sessions[0].Title, "id_rsa") || strings.Contains(sessBody.Sessions[0].Title, "192.168.50.9") {
		t.Fatalf("/fed/v1/sessions metadata leaked sensitive path/ip: %q", sessBody.Sessions[0].Title)
	}

	// 5. Default zero exposure -> 403 exposure_closed; after opening grant -> 202 Accepted; busy -> 409 session_busy!
	gwA := mgrA.Privacy()
	sanRes := gwA.InspectAndSanitize("Please run unit tests", nil)
	env := FedEnvelope{
		ProtoVer:      1,
		MsgID:         NewFedMsgID(),
		ReqID:         "REQ-M1-01",
		TraceID:       NewFedTraceID(),
		Kind:          "req",
		FromHostID:    idA.NodeID,
		FromSession:   "conv:origin",
		ToHostID:      idB.NodeID,
		ToSession:     "conv:sess01",
		PrincipalKind: FedPrincipalOwnedHost,
		RequestedTier: FedTierReadOnly,
		MaxHops:       3,
	}
	if _, _, err := mgrA.SendSanitizedMessage(context.Background(), idB.SPKIFP, env, sanRes.Payload, false); err == nil || err.(*FedProtoError).Code != FedErrExposureClosed {
		t.Fatalf("unexposed session must reject with %s, got %v", FedErrExposureClosed, err)
	}

	// Open exposure grant on B.
	if _, err := mgrB.Store().SetExposure(&FedExposureGrant{
		SessionKey:  "conv:sess01",
		Tier:        FedTierReadOnly,
		CLIProvider: "agy",
	}); err != nil {
		t.Fatalf("SetExposure: %v", err)
	}
	env.MsgID = NewFedMsgID()
	msgResp, _, err := mgrA.SendSanitizedMessage(context.Background(), idB.SPKIFP, env, sanRes.Payload, false)
	if err != nil || !msgResp.OK || msgResp.State != FedReqStateOpen {
		t.Fatalf("SendSanitizedMessage failed: resp=%+v err=%v", msgResp, err)
	}

	// Busy target without queue_if_busy -> 409 session_busy (P0-5).
	execB.mu.Lock()
	execB.busy = true
	execB.mu.Unlock()
	envBusy := env
	envBusy.MsgID = NewFedMsgID()
	envBusy.ReqID = "REQ-M1-02"
	if _, _, err := mgrA.SendSanitizedMessage(context.Background(), idB.SPKIFP, envBusy, sanRes.Payload, false); err == nil || err.(*FedProtoError).HTTPStatus != http.StatusConflict || err.(*FedProtoError).Code != FedErrSessionBusy {
		t.Fatalf("busy session must return 409 %s, got %v", FedErrSessionBusy, err)
	}

	// 6. P2P QUIC mTLS upgrade over p2p.FedALPN (iflyterm-fed-p2p/1) + Relay cutover reap!
	loopbackUDP := func() (*net.UDPConn, netip.Addr, error) {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		return c, netip.MustParseAddr("127.0.0.1"), err
	}
	loopbackCands := func(port int) []p2p.Candidate {
		return []p2p.Candidate{{Type: p2p.CandidateLAN, IP: "127.0.0.1", Port: port, Prio: 200}}
	}
	loopbackFilter := func(cands []p2p.Candidate) []p2p.PunchTarget {
		var out []p2p.PunchTarget
		for _, c := range cands {
			out = append(out, p2p.PunchTarget{Addr: &net.UDPAddr{IP: net.ParseIP(c.IP).To4(), Port: c.Port}, IsLAN: true})
		}
		return out
	}
	for _, m := range []*FedManager{mgrA, mgrB} {
		m.p2pModeOverride = p2p.ModeLANOnly
		m.p2pListenUDPFn = loopbackUDP
		m.p2pLocalCandsFn = loopbackCands
		m.p2pFilterTgtFn = loopbackFilter
	}

	// Configure fast cutover grace for test verification.
	mgrA.p2pCutoverRelayGrace = 60 * time.Millisecond
	trUp, err := mgrA.UpgradePeerP2P(context.Background(), idB.SPKIFP)
	if err != nil || trUp != FedTransportP2PLAN {
		t.Fatalf("UpgradePeerP2P failed: tr=%q err=%v", trUp, err)
	}

	// Verify next request travels over P2P (p2p_lan)!
	hReq2, _ := http.NewRequest(http.MethodGet, "http://fed.iflyterm.internal/fed/v1/hello", nil)
	hResp2, tr2, err := mgrA.DoFedRequest(context.Background(), idB.SPKIFP, hReq2)
	if err != nil || hResp2.StatusCode != http.StatusOK || tr2 != FedTransportP2PLAN {
		t.Fatalf("post-upgrade request must use %s, got tr=%q err=%v", FedTransportP2PLAN, tr2, err)
	}
	hResp2.Body.Close()

	// Verify R1 HostStatusViews shows reachable="online", transport="p2p_lan".
	views := mgrA.HostStatusViews(map[string]bool{idB.NodeID: true})
	if len(views) != 1 || views[0].Reachable != FedReachableOnline || views[0].Transport != FedTransportP2PLAN {
		t.Fatalf("unexpected R1 HostStatusViews after P2P: %+v", views)
	}

	// Trigger reaper after cutover grace -> outbound Relay tunnel MUST drop to 0 while P2P stays alive!
	time.Sleep(80 * time.Millisecond)
	mgrA.reapIdleOutbound()
	if cnt := mgrA.ActiveRelayOutboundCount(); cnt != 0 {
		t.Fatalf("expected outbound Relay tunnel to be reaped after P2P cutover, got %d", cnt)
	}

	// 7. RevokeHost immediately disconnects P2P + Relay and triggers CancelByPrincipal!
	if _, err := mgrB.RevokeHost(idA.SPKIFP); err != nil {
		t.Fatalf("RevokeHost: %v", err)
	}
	execB.mu.Lock()
	cancelledCount := len(execB.cancelledPrincID)
	execB.mu.Unlock()
	if cancelledCount != 1 {
		t.Fatalf("RevokeHost must invoke CancelByPrincipal, got %d", cancelledCount)
	}
	inR, _, inP, _ := mgrB.ActiveFedStats()
	if inR != 0 || inP != 0 {
		t.Fatalf("RevokeHost did not disconnect sessions: inRelay=%d inP2P=%d", inR, inP)
	}
}

func TestFedTransport_ActiveIdleReapAndMobileQuotaCap(t *testing.T) {
	relay := newInMemFedRelay(t)
	mgrA, idA, _ := newTestFedNode(t, relay, "host-a", nil)
	mgrB, idB, _ := newTestFedNode(t, relay, "host-b", nil)
	mgrC, idC, _ := newTestFedNode(t, relay, "host-c", nil)
	mgrD, idD, _ := newTestFedNode(t, relay, "host-d", nil)

	// Pair A with B, C, D.
	for _, pair := range []struct {
		mgr    *FedManager
		id     *relayproto.Identity
		handle string
	}{
		{mgrB, idB, "host-b"},
		{mgrC, idC, "host-c"},
		{mgrD, idD, "host-d"},
	} {
		ps, err := pair.mgr.StartHostPairing(5 * time.Minute)
		if err != nil {
			t.Fatalf("StartHostPairing %s: %v", pair.handle, err)
		}
		if _, err := mgrA.AcceptHostPairing(context.Background(), ps.PairURI, pair.handle); err != nil {
			t.Fatalf("AcceptHostPairing %s: %v", pair.handle, err)
		}
	}
	_ = idA

	// Configure short idle timeout for fast test verification (default production is 25s).
	mgrA.relayIdleTimeout = 80 * time.Millisecond

	// Dial B, C, D sequentially: outbound Relay cap (default 2) MUST prevent >2 concurrent Relay tunnels!
	for _, targetFP := range []string{idB.SPKIFP, idC.SPKIFP, idD.SPKIFP} {
		req, _ := http.NewRequest(http.MethodGet, "http://fed.iflyterm.internal/fed/v1/hello", nil)
		resp, _, err := mgrA.DoFedRequest(context.Background(), targetFP, req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("hello to %s failed: err=%v", targetFP[:8], err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if cnt := mgrA.ActiveRelayOutboundCount(); cnt > mgrA.fedMaxRelayOutbound {
			t.Fatalf("outbound Relay count %d exceeded mobile-protecting cap %d", cnt, mgrA.fedMaxRelayOutbound)
		}
	}

	// Wait past idle timeout and invoke reaper -> ALL federation Relay tunnels MUST drop to 0!
	time.Sleep(100 * time.Millisecond)
	mgrA.reapIdleOutbound()
	if cnt := mgrA.ActiveRelayOutboundCount(); cnt != 0 {
		t.Fatalf("expected 0 outbound Relay tunnels after idle reap, got %d", cnt)
	}

	// Verify UI contract R1: after idle reap, online host renders reachable="online" + transport="idle"!
	views := mgrA.HostStatusViews(map[string]bool{idB.NodeID: true})
	var bView *FedHostStatusView
	for i := range views {
		if views[i].Handle == "host-b" {
			bView = &views[i]
		}
	}
	if bView == nil || bView.Reachable != FedReachableOnline || bView.Transport != FedTransportIdle {
		t.Fatalf("expected online+idle for R1 contract, got %+v", bView)
	}
}

func TestFedTransport_RedTeamSecurityFixes_P0AndP1(t *testing.T) {
	relay := newInMemFedRelay(t)
	execB := &mockFedExecutor{}
	mgrA, idA, _ := newTestFedNode(t, relay, "host-a", nil)
	mgrB, idB, _ := newTestFedNode(t, relay, "host-b", execB)

	ps, err := mgrB.StartHostPairing(5 * time.Minute)
	if err != nil {
		t.Fatalf("StartHostPairing: %v", err)
	}
	if _, err := mgrA.AcceptHostPairing(context.Background(), ps.PairURI, "host-b"); err != nil {
		t.Fatalf("AcceptHostPairing: %v", err)
	}

	san := mgrA.Privacy().InspectAndSanitize("hello secure payload", nil).Payload

	// 1. P0-1: note and ping to unexposed session MUST return 403 exposure_closed!
	for _, kind := range []string{"note", "ping"} {
		env := FedEnvelope{
			ProtoVer:      1,
			MsgID:         NewFedMsgID(),
			ReqID:         "REQ-UNEXP-01",
			TraceID:       NewFedTraceID(),
			Kind:          kind,
			FromHostID:    idA.NodeID,
			ToHostID:      idB.NodeID,
			ToSession:     "conv:unexposed",
			PrincipalKind: FedPrincipalOwnedHost,
			MaxHops:       3,
		}
		if _, _, err := mgrA.SendSanitizedMessage(context.Background(), idB.SPKIFP, env, san, false); err == nil || err.(*FedProtoError).HTTPStatus != 403 || err.(*FedProtoError).Code != FedErrExposureClosed {
			t.Fatalf("kind=%s to unexposed session must fail 403 %s, got %v", kind, FedErrExposureClosed, err)
		}
	}

	// Open exposure grant on B.
	if _, err := mgrB.Store().SetExposure(&FedExposureGrant{
		SessionKey:  "conv:s1",
		Tier:        FedTierReadOnly,
		CLIProvider: "agy",
	}); err != nil {
		t.Fatalf("SetExposure: %v", err)
	}

	// 2. P0-1: Spoofed FromHostID MUST be rejected 403; wrong ToHostID MUST be rejected 400!
	spoofEnv := FedEnvelope{
		ProtoVer:      1,
		MsgID:         NewFedMsgID(),
		ReqID:         "REQ-SPOOF-01",
		TraceID:       NewFedTraceID(),
		Kind:          "req",
		FromHostID:    strings.Repeat("f", 32), // forged sender!
		ToHostID:      idB.NodeID,
		ToSession:     "conv:s1",
		PrincipalKind: FedPrincipalOwnedHost,
		RequestedTier: FedTierReadOnly,
		MaxHops:       3,
	}
	if _, _, err := mgrA.SendSanitizedMessage(context.Background(), idB.SPKIFP, spoofEnv, san, false); err == nil || err.(*FedProtoError).HTTPStatus != 403 {
		t.Fatalf("spoofed FromHostID must fail 403, got %v", err)
	}
	wrongToEnv := spoofEnv
	wrongToEnv.MsgID = NewFedMsgID()
	wrongToEnv.FromHostID = idA.NodeID
	wrongToEnv.ToHostID = strings.Repeat("e", 32)
	if _, _, err := mgrA.SendSanitizedMessage(context.Background(), idB.SPKIFP, wrongToEnv, san, false); err == nil || err.(*FedProtoError).HTTPStatus != 400 {
		t.Fatalf("wrong ToHostID must fail 400, got %v", err)
	}

	// P1-4: Verify pre-sanitization REJECT audit entries NEVER log raw unsanitized req.Body!
	auditEntries, _ := mgrB.Audit().Query(FedAuditQuery{Decision: "REJECT", Tail: 20})
	for _, ae := range auditEntries {
		if ae.SanitizedPreview != "" {
			t.Fatalf("pre-sanitization REJECT audit leaked preview: %+v", ae)
		}
	}

	// 3. P1-2: Push done atomically persists result_body readable via GET /fed/v1/reqs/{id}, and cancel triggers exec.Cancel!
	reqEnv := FedEnvelope{
		ProtoVer:      1,
		MsgID:         NewFedMsgID(),
		ReqID:         "REQ-PUSH-01",
		TraceID:       NewFedTraceID(),
		Kind:          "req",
		FromHostID:    idA.NodeID,
		ToHostID:      idB.NodeID,
		ToSession:     "conv:s1",
		PrincipalKind: FedPrincipalOwnedHost,
		RequestedTier: FedTierReadOnly,
		MaxHops:       3,
	}
	if _, _, err := mgrA.SendSanitizedMessage(context.Background(), idB.SPKIFP, reqEnv, san, false); err != nil {
		t.Fatalf("initial req failed: %v", err)
	}
	doneBody := mgrA.Privacy().InspectAndSanitize("final verified conclusion", nil).Payload
	doneEnv := reqEnv
	doneEnv.MsgID = NewFedMsgID()
	doneEnv.Kind = "done"
	if _, _, err := mgrA.SendSanitizedMessage(context.Background(), idB.SPKIFP, doneEnv, doneBody, false); err != nil {
		t.Fatalf("push done failed: %v", err)
	}
	pollReq, _ := http.NewRequest(http.MethodGet, "http://fed.iflyterm.internal/fed/v1/reqs/REQ-PUSH-01", nil)
	pollResp, _, err := mgrA.DoFedRequest(context.Background(), idB.SPKIFP, pollReq)
	if err != nil || pollResp.StatusCode != 200 {
		t.Fatalf("GET /fed/v1/reqs/REQ-PUSH-01 failed: status=%v err=%v", pollResp, err)
	}
	var pollOut struct {
		OK  bool         `json:"ok"`
		Req FedReqRecord `json:"req"`
	}
	_ = json.NewDecoder(pollResp.Body).Decode(&pollOut)
	pollResp.Body.Close()
	if pollOut.Req.State != FedReqStateDone || pollOut.Req.ResultBody != "final verified conclusion" {
		t.Fatalf("push done lost result_body: %+v", pollOut.Req)
	}

	// Push cancel triggers exec.Cancel synchronously.
	reqEnv2 := reqEnv
	reqEnv2.MsgID = NewFedMsgID()
	reqEnv2.ReqID = "REQ-CANCEL-01"
	if _, _, err := mgrA.SendSanitizedMessage(context.Background(), idB.SPKIFP, reqEnv2, san, false); err != nil {
		t.Fatalf("req2 failed: %v", err)
	}
	cancelEnv := reqEnv2
	cancelEnv.MsgID = NewFedMsgID()
	cancelEnv.Kind = "cancel"
	if _, _, err := mgrA.SendSanitizedMessage(context.Background(), idB.SPKIFP, cancelEnv, san, false); err != nil {
		t.Fatalf("push cancel failed: %v", err)
	}
	execB.mu.Lock()
	gotCancelled := append([]string(nil), execB.cancelledReqs...)
	execB.mu.Unlock()
	if len(gotCancelled) == 0 || gotCancelled[len(gotCancelled)-1] != "REQ-CANCEL-01" {
		t.Fatalf("push cancel did not invoke exec.Cancel: %+v", gotCancelled)
	}

	// 4. P1-1: requireFedAuth rejects non-owned_host (e.g. guest_token) Fail-Closed with 403!
	handler := mgrB.BuildFedHTTPHandler()
	guestReq := httptest.NewRequest(http.MethodGet, "http://fed.iflyterm.internal/fed/v1/hello", nil)
	guestCtx := context.WithValue(guestReq.Context(), fedAuthCtxKey, FedAuthContext{
		Principal: FedPrincipal{Kind: FedPrincipalGuestToken, PrincipalID: "guest:g1", PeerFP: strings.Repeat("c", 64)},
		Transport: FedTransportRelay,
	})
	recW := httptest.NewRecorder()
	handler.ServeHTTP(recW, guestReq.WithContext(guestCtx))
	if recW.Code != http.StatusForbidden {
		t.Fatalf("Phase 1 requireFedAuth must reject guest_token with 403, got %d", recW.Code)
	}

	// 5. P1-6: SetLockdown(true) destroys active pairSession, calls CancelAll, and blocks Start/Accept/HasActive!
	if _, err := mgrB.StartHostPairing(5 * time.Minute); err != nil {
		t.Fatalf("pre-lockdown StartHostPairing: %v", err)
	}
	if !mgrB.HasActiveHostPairing() {
		t.Fatal("expected active pairing before lockdown")
	}
	if _, err := mgrB.SetLockdown(true, "emergency"); err != nil {
		t.Fatalf("SetLockdown(true): %v", err)
	}
	if mgrB.HasActiveHostPairing() {
		t.Fatal("HasActiveHostPairing MUST be false under lockdown")
	}
	if _, err := mgrB.StartHostPairing(5 * time.Minute); err == nil || err.(*FedProtoError).Code != FedErrLockdownActive {
		t.Fatalf("StartHostPairing MUST fail with %s under lockdown, got %v", FedErrLockdownActive, err)
	}
	if _, err := mgrB.AcceptHostPairing(context.Background(), ps.PairURI, ""); err == nil || err.(*FedProtoError).Code != FedErrLockdownActive {
		t.Fatalf("AcceptHostPairing MUST fail with %s under lockdown, got %v", FedErrLockdownActive, err)
	}
	execB.mu.Lock()
	cancelAll := execB.cancelAllCalls
	execB.mu.Unlock()
	if cancelAll < 1 {
		t.Fatalf("SetLockdown(true) MUST invoke CancelAll, got %d", cancelAll)
	}
}

func TestFedTransport_Concurrent4TargetCapAndRevokeNoLeak(t *testing.T) {
	relay := newInMemFedRelay(t)
	mgrA, _, _ := newTestFedNode(t, relay, "host-a", nil)

	var targetFPs []string
	for _, name := range []string{"t1", "t2", "t3", "t4"} {
		m, id, _ := newTestFedNode(t, relay, name, nil)
		ps, err := m.StartHostPairing(5 * time.Minute)
		if err != nil {
			t.Fatalf("StartHostPairing %s: %v", name, err)
		}
		if _, err := mgrA.AcceptHostPairing(context.Background(), ps.PairURI, name); err != nil {
			t.Fatalf("AcceptHostPairing %s: %v", name, err)
		}
		targetFPs = append(targetFPs, id.SPKIFP)
	}

	// P1-5: Dial 4 targets concurrently — active + in-flight Relay count MUST stay <= 2!
	var maxObserved atomic.Int32
	var wg sync.WaitGroup
	for _, fp := range targetFPs {
		wg.Add(1)
		go func(targetFP string) {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, "http://fed.iflyterm.internal/fed/v1/hello", nil)
			resp, _, err := mgrA.DoFedRequest(context.Background(), targetFP, req)
			cur := int32(mgrA.ActiveRelayOutboundCount())
			for {
				prev := maxObserved.Load()
				if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
					break
				}
			}
			if err == nil && resp != nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}(fp)
	}
	wg.Wait()
	if got := int(maxObserved.Load()); got > mgrA.fedMaxRelayOutbound {
		t.Fatalf("concurrent 4-target dial exceeded outbound Relay cap %d: observed %d", mgrA.fedMaxRelayOutbound, got)
	}

	// Revoke all hosts and verify active outbound tunnels drop to 0 and goroutines stay bounded.
	beforeG := runtime.NumGoroutine()
	for _, name := range []string{"t1", "t2", "t3", "t4"} {
		if _, err := mgrA.RevokeHost(name); err != nil {
			t.Fatalf("RevokeHost %s: %v", name, err)
		}
	}
	if cnt := mgrA.ActiveRelayOutboundCount(); cnt != 0 {
		t.Fatalf("expected 0 outbound Relay tunnels after revoking all hosts, got %d", cnt)
	}
	time.Sleep(50 * time.Millisecond)
	if afterG := runtime.NumGoroutine(); afterG > beforeG+10 {
		t.Fatalf("unexpected goroutine growth after RevokeHost: before=%d after=%d", beforeG, afterG)
	}
}
