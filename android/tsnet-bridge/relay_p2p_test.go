package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/kegechen/iflyterm/p2p"
	"github.com/quic-go/quic-go"
)

// --- Deterministic In-Memory RFC1918 PacketConn Hub for Hermetic P2P Tests ---

type memUDPHub struct {
	mu    sync.RWMutex
	conns map[netip.AddrPort]*memUDPConn
}

func newMemUDPHub() *memUDPHub {
	return &memUDPHub{
		conns: make(map[netip.AddrPort]*memUDPConn),
	}
}

func (h *memUDPHub) listen(ipStr string, port int) *memUDPConn {
	ip := net.ParseIP(ipStr).To4()
	addr := &net.UDPAddr{IP: ip, Port: port}
	ap := netip.AddrPortFrom(netip.AddrFrom4([4]byte{ip[0], ip[1], ip[2], ip[3]}), uint16(port))
	c := &memUDPConn{
		hub:         h,
		localAddr:   addr,
		localAP:     ap,
		recvCh:      make(chan p2p.Packet, 1024),
		closed:      make(chan struct{}),
		dlChangedCh: make(chan struct{}),
	}
	h.mu.Lock()
	h.conns[ap] = c
	h.mu.Unlock()
	return c
}

func (h *memUDPHub) deliver(from *net.UDPAddr, to net.Addr, data []byte) (int, error) {
	u, ok := to.(*net.UDPAddr)
	if !ok || u == nil {
		return 0, errors.New("memUDPHub: non-UDP destination")
	}
	v4 := u.IP.To4()
	if v4 == nil {
		return 0, errors.New("memUDPHub: non-IPv4 destination")
	}
	ap := netip.AddrPortFrom(netip.AddrFrom4([4]byte{v4[0], v4[1], v4[2], v4[3]}), uint16(u.Port))

	h.mu.RLock()
	dst := h.conns[ap]
	h.mu.RUnlock()
	if dst == nil {
		// Unreachable UDP peer silently drops datagram like real UDP.
		return len(data), nil
	}

	cp := make([]byte, len(data))
	copy(cp, data)
	fromCopy := &net.UDPAddr{
		IP:   append(net.IP(nil), from.IP...),
		Port: from.Port,
	}
	select {
	case <-dst.closed:
	case dst.recvCh <- p2p.Packet{Data: cp, Addr: fromCopy}:
	default:
	}
	return len(data), nil
}

type memUDPConn struct {
	hub       *memUDPHub
	localAddr *net.UDPAddr
	localAP   netip.AddrPort
	recvCh    chan p2p.Packet

	dlMu        sync.Mutex
	readDL      time.Time
	dlChangedCh chan struct{}

	closed    chan struct{}
	closeOnce sync.Once
}

var _ net.PacketConn = (*memUDPConn)(nil)

func (c *memUDPConn) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		c.dlMu.Lock()
		dl := c.readDL
		dlCh := c.dlChangedCh
		c.dlMu.Unlock()

		select {
		case <-c.closed:
			return 0, nil, net.ErrClosed
		default:
		}

		if !dl.IsZero() {
			wait := time.Until(dl)
			if wait <= 0 {
				return 0, nil, os.ErrDeadlineExceeded
			}
			t := time.NewTimer(wait)
			select {
			case pkt := <-c.recvCh:
				t.Stop()
				n := copy(p, pkt.Data)
				return n, pkt.Addr, nil
			case <-c.closed:
				t.Stop()
				return 0, nil, net.ErrClosed
			case <-dlCh:
				t.Stop()
				continue
			case <-t.C:
				return 0, nil, os.ErrDeadlineExceeded
			}
		}

		select {
		case pkt := <-c.recvCh:
			n := copy(p, pkt.Data)
			return n, pkt.Addr, nil
		case <-c.closed:
			return 0, nil, net.ErrClosed
		case <-dlCh:
			continue
		}
	}
}

func (c *memUDPConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
	}
	return c.hub.deliver(c.localAddr, addr, p)
}

func (c *memUDPConn) Close() error {
	c.closeOnce.Do(func() {
		close(c.closed)
		c.hub.mu.Lock()
		if c.hub.conns[c.localAP] == c {
			delete(c.hub.conns, c.localAP)
		}
		c.hub.mu.Unlock()
	})
	return nil
}

func (c *memUDPConn) LocalAddr() net.Addr { return c.localAddr }

func (c *memUDPConn) SetDeadline(t time.Time) error {
	return c.SetReadDeadline(t)
}

func (c *memUDPConn) SetReadDeadline(t time.Time) error {
	c.dlMu.Lock()
	c.readDL = t
	close(c.dlChangedCh)
	c.dlChangedCh = make(chan struct{})
	c.dlMu.Unlock()
	return nil
}

func (c *memUDPConn) SetWriteDeadline(time.Time) error { return nil }

// --- Test Helpers ---

func newTestEd25519Identity(t *testing.T, cn string) *relayIdentity {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &relayIdentity{
		PrivateKey: priv,
		PublicKey:  pub,
		Cert:       tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv, Leaf: leaf},
		Leaf:       leaf,
		SPKIFP:     p2p.CertSPKIFP(leaf),
	}
}

func newP2PTestYamuxPair(t *testing.T) (*yamux.Session, *yamux.Session) {
	t.Helper()
	c1, c2 := net.Pipe()
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = false
	cfg.LogOutput = io.Discard
	cli, err := yamux.Client(c1, cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := yamux.Server(c2, cfg)
	if err != nil {
		_ = cli.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cli.Close()
		_ = srv.Close()
	})
	return cli, srv
}

type chanListener struct {
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newChanListener() *chanListener {
	return &chanListener{
		ch:     make(chan net.Conn, 64),
		closed: make(chan struct{}),
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Enqueue(c net.Conn) {
	select {
	case l.ch <- c:
	case <-l.closed:
		_ = c.Close()
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *chanListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}
}

// mockP2PServer simulates a Phase 1 PC RelayManager accepting Relay yamux streams,
// handling POST /_iflyterm/p2p/negotiate, punching over UDP, serving QUIC TLS 1.3 mTLS,
// and responding to GET /_iflyterm/p2p/ping plus regular business routes.
type mockP2PServer struct {
	t        *testing.T
	hub      *memUDPHub
	pcID     *relayIdentity
	mobileFP string
	pcIP     string
	nextPort atomic.Int32

	relayLn *chanListener
	p2pLn   *chanListener
	relayHS *http.Server
	p2pHS   *http.Server

	negotiateCount atomic.Int32
	pingCount      atomic.Int32
	legacy404      atomic.Bool
	declineCode    atomic.Value // string

	mu          sync.Mutex
	activeQ     *quic.Conn
	cleanups    []func()
	negHeaders  http.Header
	negHost     string
	slowStarted chan struct{}
	slowRelease chan struct{}
}

func newMockP2PServer(t *testing.T, hub *memUDPHub, pcID *relayIdentity, mobileFP, pcIP string) *mockP2PServer {
	t.Helper()
	s := &mockP2PServer{
		t:        t,
		hub:      hub,
		pcID:     pcID,
		mobileFP: mobileFP,
		pcIP:     pcIP,
		relayLn:  newChanListener(),
		p2pLn:    newChanListener(),
	}
	s.nextPort.Store(42000)

	s.relayHS = &http.Server{Handler: http.HandlerFunc(s.handleRelayHTTP)}
	s.p2pHS = &http.Server{Handler: http.HandlerFunc(s.handleP2PHTTP)}
	go func() { _ = s.relayHS.Serve(s.relayLn) }()
	go func() { _ = s.p2pHS.Serve(s.p2pLn) }()

	t.Cleanup(func() {
		_ = s.relayHS.Close()
		_ = s.p2pHS.Close()
		_ = s.relayLn.Close()
		_ = s.p2pLn.Close()
		s.mu.Lock()
		fns := append([]func(){}, s.cleanups...)
		s.cleanups = nil
		s.mu.Unlock()
		for _, fn := range fns {
			fn()
		}
	})
	return s
}

func (s *mockP2PServer) attachYamux(srvSess *yamux.Session) {
	go func() {
		for {
			st, err := srvSess.AcceptStream()
			if err != nil {
				return
			}
			s.relayLn.Enqueue(st)
		}
	}()
}

func (s *mockP2PServer) dropActiveQUIC() {
	s.mu.Lock()
	qc := s.activeQ
	s.activeQ = nil
	s.mu.Unlock()
	if qc != nil {
		_ = qc.CloseWithError(0, "simulated peer disconnect")
	}
}

func (s *mockP2PServer) handleRelayHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == p2p.SignalPath {
		s.negotiateCount.Add(1)
		s.mu.Lock()
		s.negHost = r.Host
		s.negHeaders = r.Header.Clone()
		s.mu.Unlock()

		if s.legacy404.Load() {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost || r.Host != p2p.SignalHost ||
			r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
			http.Error(w, "forbidden signaling request", http.StatusForbidden)
			return
		}
		if v := s.declineCode.Load(); v != nil && v.(string) != "" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(p2p.NegotiateResponse{
				OK:        false,
				ProtoVer:  p2p.ProtoVersion,
				ErrorCode: v.(string),
			})
			return
		}

		var req p2p.NegotiateRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, p2p.MaxNegotiateBodyBytes)).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if err := p2p.ValidateNegotiateRequest(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		attemptID, err := p2p.DecodeAttemptID(req.AttemptID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		secret, err := p2p.DecodePunchSecret(req.PunchSecret)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		targets := p2p.TargetsFromCandidates(req.Candidates)
		if len(targets) == 0 {
			http.Error(w, "no targets", http.StatusBadRequest)
			return
		}

		pcPort := int(s.nextPort.Add(1))
		rawPC := s.hub.listen(s.pcIP, pcPort)
		demux := p2p.NewDemuxPacketConn(rawPC)
		tlsCfg, err := p2p.BuildServerTLSConfig(s.pcID.Cert, p2p.VerifyPeerSPKI(s.mobileFP))
		if err != nil {
			_ = demux.Close()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		qTr := &quic.Transport{Conn: demux}
		qLn, err := qTr.Listen(tlsCfg, p2p.NewQUICConfig())
		if err != nil {
			_ = qTr.Close()
			_ = demux.Close()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		cleanup := func() {
			_ = qLn.Close()
			_ = qTr.Close()
			_ = demux.Close()
		}
		s.mu.Lock()
		s.cleanups = append(s.cleanups, cleanup)
		s.mu.Unlock()

		// Start server-side punching and QUIC accept concurrently.
		go func() {
			punchSess, err := p2p.NewPunchSession(p2p.PunchConfig{
				Demux:     demux,
				Targets:   targets,
				Secret:    secret,
				AttemptID: attemptID,
				IsClient:  false,
			})
			if err != nil {
				return
			}
			pCtx, pCancel := context.WithTimeout(context.Background(), 4*time.Second)
			_, _ = punchSess.Run(pCtx)
			pCancel()
		}()

		go func() {
			aCtx, aCancel := context.WithTimeout(context.Background(), 5*time.Second)
			qConn, err := qLn.Accept(aCtx)
			aCancel()
			if err != nil {
				cleanup()
				return
			}
			s.mu.Lock()
			s.activeQ = qConn
			s.mu.Unlock()

			for {
				st, err := qConn.AcceptStream(context.Background())
				if err != nil {
					return
				}
				s.p2pLn.Enqueue(p2p.NewQUICStreamConn(qConn, st))
			}
		}()

		resp := p2p.NegotiateResponse{
			OK:            true,
			ProtoVer:      p2p.ProtoVersion,
			AttemptID:     req.AttemptID,
			ALPN:          p2p.ALPN,
			NATType:       p2p.NATCone,
			PunchWindowMS: 4000,
			Candidates: []p2p.Candidate{
				{Type: p2p.CandidateLAN, IP: s.pcIP, Port: pcPort, Prio: 190},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	if r.URL.Path == "/api/whoami" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"via":"relay"}`))
		return
	}
	if r.URL.Path == "/api/slow" {
		s.mu.Lock()
		started := s.slowStarted
		release := s.slowRelease
		s.mu.Unlock()
		if started != nil {
			select {
			case started <- struct{}{}:
			default:
			}
		}
		if release != nil {
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"via":"relay-slow"}`))
		return
	}
	if r.URL.Path == "/api/echo" {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"via":  "relay",
			"body": string(body),
		})
		return
	}
	http.NotFound(w, r)
}

func (s *mockP2PServer) handleP2PHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == p2p.PingPath {
		if r.Method != http.MethodGet || r.Host != p2p.SignalHost ||
			r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
			http.Error(w, "forbidden ping", http.StatusForbidden)
			return
		}
		s.pingCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	}
	if r.URL.Path == "/api/whoami" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"via":"p2p"}`))
		return
	}
	if r.URL.Path == "/api/echo" {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"via":  "p2p",
			"body": string(body),
		})
		return
	}
	http.NotFound(w, r)
}

func doStreamGET(t *testing.T, mgr *relayTunnelManager, reqPath string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := mgr.OpenStream(ctx)
	if err != nil {
		t.Fatalf("OpenStream(%s): %v", reqPath, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, err = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: tailterm.relay.local\r\nConnection: close\r\n\r\n", reqPath)
	if err != nil {
		t.Fatalf("write GET %s: %v", reqPath, err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read response %s: %v", reqPath, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b))
}

func fastTestTimings() p2pTimings {
	t := defaultP2PTimings()
	t.UpgradeDelay = 15 * time.Millisecond
	t.NegotiateTimeout = 2 * time.Second
	t.PunchTimeout = 3 * time.Second
	t.QUICDialTimeout = 3 * time.Second
	t.PingTimeout = 2 * time.Second
	t.QuickProbeTimeout = 1 * time.Second
	t.DrainCheckInterval = 20 * time.Millisecond
	t.DrainZeroGrace = 60 * time.Millisecond
	t.DrainStableBeforeCut = 120 * time.Millisecond
	t.DrainIdleCutThreshold = 80 * time.Millisecond
	t.DrainLongStreamCap = 400 * time.Millisecond
	t.DrainActiveTransferCap = 700 * time.Millisecond
	t.ShortLivedThreshold = 2 * time.Second
	t.ShortLivedBackoffs = []time.Duration{
		250 * time.Millisecond,
		500 * time.Millisecond,
		1 * time.Second,
	}
	t.RetryBaseBackoff = 200 * time.Millisecond
	t.RetryMaxBackoff = 800 * time.Millisecond
	return t
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

// --- Tests ---

func TestP2PModuleCompat(t *testing.T) {
	cfg := p2p.NewQUICConfig()
	if cfg.MaxIncomingStreams != 256 || !cfg.DisablePathMTUDiscovery {
		t.Fatalf("unexpected p2p QUIC config: %+v", cfg)
	}
	if p2p.ALPN != "tailterm-p2p/1" {
		t.Fatalf("unexpected p2p ALPN: %q", p2p.ALPN)
	}
}

func TestReverseProxyInternalPathGuardAndHostRewrite(t *testing.T) {
	var upstreamHits atomic.Int32
	var seenHost atomic.Value
	var seenXFH atomic.Value

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		seenHost.Store(r.Host)
		seenXFH.Store(r.Header.Get("X-Forwarded-Host"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	// Route ReverseProxy directly to the local httptest upstream while keeping Host rewrite logic intact.
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", upstream.Listener.Addr().String())
		},
	}
	defer tr.CloseIdleConnections()

	rp := newRelayReverseProxy(relayProxyUpstreamHost, tr, nil)

	// 1. All /_iflyterm variants (direct, traversal via path.Clean, double-slash, encoded, mixed case) MUST return 404.
	blockedPaths := []string{
		"/_iflyterm",
		"/_iflyterm/",
		"/_iflyterm/p2p/negotiate",
		"/_iflyterm/p2p/ping",
		"/foo/../_iflyterm/p2p/negotiate",
		"/a/b/../../_iflyterm/p2p/ping",
		"//_iflyterm/p2p/negotiate",
		"/./_iflyterm/p2p/negotiate",
		"/%5fiflyterm/p2p/negotiate",
		"/_IFLYTERM/p2p/negotiate",
	}
	for _, p := range blockedPaths {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18999"+p, nil)
		req.Host = p2p.SignalHost
		rec := httptest.NewRecorder()
		rp.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("path %q must be blocked with 404, got %d", p, rec.Code)
		}
	}
	if hits := upstreamHits.Load(); hits != 0 {
		t.Fatalf("blocked internal paths must never reach upstream, got hits=%d", hits)
	}

	// 2. Normal path with forged Host: p2p-signal.tailterm.internal MUST have Host rewritten to tailterm.relay.local.
	reqNormal := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18999/api/sessions", nil)
	reqNormal.Host = p2p.SignalHost
	reqNormal.Header.Set("X-Forwarded-Host", p2p.SignalHost)
	recNormal := httptest.NewRecorder()
	rp.ServeHTTP(recNormal, reqNormal)
	if recNormal.Code != http.StatusOK {
		t.Fatalf("normal request failed: status=%d", recNormal.Code)
	}
	if got := seenHost.Load().(string); got != relayProxyUpstreamHost {
		t.Fatalf("forged Host was not rewritten: got %q want %q", got, relayProxyUpstreamHost)
	}
	if xfh := seenXFH.Load().(string); xfh != "" {
		t.Fatalf("forged X-Forwarded-Host was not stripped: got %q", xfh)
	}

	// 3. Full stack with localAuthMiddleware: authorized traversal request still gets 404.
	tok := "0123456789abcdef0123456789abcdef"
	fullHandler := newLocalAuthMiddleware(18999, tok, rp)
	reqAuthTrav := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18999/foo/../_iflyterm/p2p/negotiate", nil)
	reqAuthTrav.Header.Set(localProxyTokenHeader, tok)
	recAuthTrav := httptest.NewRecorder()
	fullHandler.ServeHTTP(recAuthTrav, reqAuthTrav)
	if recAuthTrav.Code != http.StatusNotFound {
		t.Fatalf("authorized traversal to internal path must return 404, got %d", recAuthTrav.Code)
	}
}

func TestAndroidIfaceCacheUsedWithoutNetInterfaces(t *testing.T) {
	t.Cleanup(resetCachedLANInterfaces)

	changed := setCachedLANInterfaces([]p2p.InterfaceAddr{
		{Name: "tun0", IP: "10.0.0.2"},
		{Name: "tailscale0", IP: "100.64.1.2"},
		{Name: "wlan0", IP: "192.168.50.10"},
		{Name: "eth0", IP: "10.10.0.5"},
	})
	if !changed {
		t.Fatal("first setCachedLANInterfaces should report changed=true")
	}

	cands, fp := collectAndroidAwareLANCandidates(54321, 4)
	if len(cands) != 2 {
		t.Fatalf("expected 2 physical LAN candidates (wlan0, eth0), got %+v", cands)
	}
	if cands[0].IP != "192.168.50.10" || cands[0].Port != 54321 || cands[0].Type != p2p.CandidateLAN {
		t.Fatalf("unexpected primary candidate: %+v", cands[0])
	}
	if fp == "" {
		t.Fatal("expected non-empty interface fingerprint")
	}

	// Empty Android cache (e.g. cellular only) must stay empty and never fall back to net.Interfaces().
	changed = setCachedLANInterfaces(nil)
	if !changed {
		t.Fatal("switching to empty interface cache should report changed=true")
	}
	candsEmpty, _ := collectAndroidAwareLANCandidates(54321, 4)
	if len(candsEmpty) != 0 {
		t.Fatalf("expected empty candidates when Android injected no LAN ifaces, got %+v", candsEmpty)
	}
}

func TestP2PLanUpgradeDrainP2POnlyAndMaintainLoopGuard(t *testing.T) {
	t.Cleanup(resetCachedLANInterfaces)

	hub := newMemUDPHub()
	mobileID := newTestEd25519Identity(t, "test-mobile")
	pcID := newTestEd25519Identity(t, "test-pc")
	srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.20")

	setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.10"}})

	var statusMu sync.Mutex
	var snap statusSnapshot

	tr := &http.Transport{}
	mgr := newRelayTunnelManager(relayClientConfig{
		PCFP:    pcID.SPKIFP,
		P2PMode: p2p.ModeLANOnly,
	}, mobileID, tr, 1, func(_ uint64, fn func(*statusSnapshot)) {
		statusMu.Lock()
		fn(&snap)
		statusMu.Unlock()
	})
	mgr.p2pTiming = fastTestTimings()
	defer mgr.Close()

	var clientPort atomic.Int32
	clientPort.Store(41000)
	mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
		return hub.listen("192.168.50.10", int(clientPort.Add(1))), nil
	}

	var dialCount atomic.Int32
	var firstRelaySess atomic.Pointer[yamux.Session]
	mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
		n := dialCount.Add(1)
		cliSess, srvSess := newP2PTestYamuxPair(t)
		srv.attachYamux(srvSess)
		if n == 1 {
			firstRelaySess.Store(cliSess)
		}
		return cliSess, nil, nil, nil, "", nil
	}

	mgr.Start()

	// 1. Wait for automatic background upgrade to lan_p2p with measured RTT > 0.
	waitUntil(t, 5*time.Second, "upgrade to lan_p2p", func() bool {
		statusMu.Lock()
		defer statusMu.Unlock()
		return snap.State == "running" && snap.TransportPath == string(p2p.TransportLANP2P) && snap.P2PRTTMs > 0
	})

	if srv.pingCount.Load() < 1 {
		t.Fatalf("expected at least 1 QUIC /_iflyterm/p2p/ping probe, got %d", srv.pingCount.Load())
	}

	// Verify signaling request cleared Origin/Sec-Fetch-Site and used internal SignalHost.
	srv.mu.Lock()
	negHost := srv.negHost
	negOrigin := srv.negHeaders.Get("Origin")
	negSecFetch := srv.negHeaders.Get("Sec-Fetch-Site")
	srv.mu.Unlock()
	if negHost != p2p.SignalHost || negOrigin != "" || negSecFetch != "" {
		t.Fatalf("unexpected negotiate headers: host=%q origin=%q secFetch=%q", negHost, negOrigin, negSecFetch)
	}

	// 2. Verify traffic now flows over QUIC P2P.
	code, body := doStreamGET(t, mgr, "/api/whoami")
	if code != http.StatusOK || body != `{"via":"p2p"}` {
		t.Fatalf("expected business request via P2P, got code=%d body=%q", code, body)
	}

	// 3. Wait for old Relay session to drain and close into P2P_ONLY.
	waitUntil(t, 3*time.Second, "old relay session drained & closed", func() bool {
		rs := firstRelaySess.Load()
		return rs != nil && rs.IsClosed()
	})

	// 4. Critical P1 check: maintainLoop MUST stay parked in P2P_ONLY and NEVER reconnect Relay!
	time.Sleep(350 * time.Millisecond)
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("maintainLoop spuriously reconnected Relay in P2P_ONLY: dialCount=%d (want 1)", got)
	}
	statusMu.Lock()
	stCopy := snap
	statusMu.Unlock()
	if stCopy.State != "running" || stCopy.TransportPath != string(p2p.TransportLANP2P) || stCopy.P2PRTTMs <= 0 {
		t.Fatalf("unexpected status in P2P_ONLY: %+v", stCopy)
	}

	// Requests still succeed seamlessly over QUIC while Relay is closed.
	code2, body2 := doStreamGET(t, mgr, "/api/whoami")
	if code2 != http.StatusOK || body2 != `{"via":"p2p"}` {
		t.Fatalf("expected business request in P2P_ONLY via P2P, got code=%d body=%q", code2, body2)
	}
}

func TestP2PDrainLongStreamIdleCut(t *testing.T) {
	t.Cleanup(resetCachedLANInterfaces)

	hub := newMemUDPHub()
	mobileID := newTestEd25519Identity(t, "test-mobile-drain")
	pcID := newTestEd25519Identity(t, "test-pc-drain")
	srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.21")

	setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.11"}})

	mgr := newRelayTunnelManager(relayClientConfig{
		PCFP:    pcID.SPKIFP,
		P2PMode: p2p.ModeLANOnly,
	}, mobileID, nil, 1, nil)
	tm := fastTestTimings()
	tm.UpgradeDelay = 120 * time.Millisecond // Give test time to open an in-flight Relay long stream first.
	tm.DrainZeroGrace = 40 * time.Millisecond
	tm.DrainStableBeforeCut = 150 * time.Millisecond
	tm.DrainIdleCutThreshold = 100 * time.Millisecond
	tm.DrainLongStreamCap = 2 * time.Second
	mgr.p2pTiming = tm
	defer mgr.Close()

	var clientPort atomic.Int32
	clientPort.Store(41100)
	mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
		return hub.listen("192.168.50.11", int(clientPort.Add(1))), nil
	}

	var dialCount atomic.Int32
	var relaySessPtr atomic.Pointer[yamux.Session]
	mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
		dialCount.Add(1)
		cliSess, srvSess := newP2PTestYamuxPair(t)
		srv.attachYamux(srvSess)
		relaySessPtr.Store(cliSess)
		return cliSess, nil, nil, nil, "", nil
	}

	mgr.Start()

	waitUntil(t, 3*time.Second, "initial relay session ready", func() bool {
		return relaySessPtr.Load() != nil
	})

	// Hold an active in-flight Relay stream before P2P promotes.
	longStream, err := mgr.OpenStream(context.Background())
	if err != nil {
		t.Fatalf("open initial relay long stream: %v", err)
	}
	defer longStream.Close()

	// Wait for P2P promotion.
	waitUntil(t, 5*time.Second, "P2P promoted while long stream open", func() bool {
		return mgr.hasActiveP2P()
	})

	// Immediately after DrainZeroGrace (40ms), Relay MUST STILL BE ALIVE because longStream is active!
	time.Sleep(80 * time.Millisecond)
	if relaySessPtr.Load().IsClosed() {
		t.Fatal("old Relay session closed prematurely while in-flight long stream was active")
	}

	// After DrainStableBeforeCut (150ms) + DrainIdleCutThreshold (100ms) of silence, Relay MUST gently close.
	waitUntil(t, 2*time.Second, "old Relay session closed after long stream idle threshold", func() bool {
		return relaySessPtr.Load().IsClosed()
	})
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("maintainLoop must not reconnect Relay after idle-cut P2P_ONLY, got dialCount=%d", got)
	}
}

func TestP2PFallbackToRelayAndShortLivedBackoff(t *testing.T) {
	t.Cleanup(resetCachedLANInterfaces)

	hub := newMemUDPHub()
	mobileID := newTestEd25519Identity(t, "test-mobile-fb")
	pcID := newTestEd25519Identity(t, "test-pc-fb")
	srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.22")

	setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.12"}})

	var statusMu sync.Mutex
	var snap statusSnapshot
	mgr := newRelayTunnelManager(relayClientConfig{
		PCFP:    pcID.SPKIFP,
		P2PMode: p2p.ModeLANOnly,
	}, mobileID, nil, 1, func(_ uint64, fn func(*statusSnapshot)) {
		statusMu.Lock()
		fn(&snap)
		statusMu.Unlock()
	})
	tm := fastTestTimings()
	tm.ShortLivedThreshold = 5 * time.Second
	tm.ShortLivedBackoffs = []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second}
	mgr.p2pTiming = tm
	defer mgr.Close()

	var clientPort atomic.Int32
	clientPort.Store(41200)
	var clientIP atomic.Value
	clientIP.Store("192.168.50.12")
	mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
		return hub.listen(clientIP.Load().(string), int(clientPort.Add(1))), nil
	}

	var dialCount atomic.Int32
	var firstRelay atomic.Pointer[yamux.Session]
	mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
		n := dialCount.Add(1)
		cliSess, srvSess := newP2PTestYamuxPair(t)
		srv.attachYamux(srvSess)
		if n == 1 {
			firstRelay.Store(cliSess)
		}
		return cliSess, nil, nil, nil, "", nil
	}

	mgr.Start()

	// Reach P2P_ONLY first.
	waitUntil(t, 5*time.Second, "reach P2P_ONLY", func() bool {
		rs := firstRelay.Load()
		return mgr.hasActiveP2P() && rs != nil && rs.IsClosed()
	})

	// Simulate sudden QUIC drop (< ShortLivedThreshold) -> must trigger millisecond Relay fallback + short-lived backoff.
	dropStart := time.Now()
	srv.dropActiveQUIC()

	waitUntil(t, 2*time.Second, "fallback reconnect to relay", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return dialCount.Load() >= 2 &&
			st.State == "running" &&
			st.TransportPath == string(p2p.TransportRelay) &&
			st.P2PRTTMs == 0
	})
	if elapsed := time.Since(dropStart); elapsed > 1500*time.Millisecond {
		t.Fatalf("fallback to relay took too long: %v", elapsed)
	}

	// Verify short-lived exponential backoff is armed and suppresses immediate P2P re-negotiation.
	mgr.mu.Lock()
	slCount := mgr.p2pShortLivedCount
	backoffUntil := mgr.p2pBackoffUntil
	mgr.mu.Unlock()
	if slCount != 1 || !backoffUntil.After(time.Now().Add(5*time.Second)) {
		t.Fatalf("expected short-lived backoff armed (count=1, until>5s), got count=%d until=%v", slCount, time.Until(backoffUntil))
	}

	negBefore := srv.negotiateCount.Load()
	time.Sleep(120 * time.Millisecond)
	if srv.negotiateCount.Load() != negBefore {
		t.Fatalf("P2P negotiated during short-lived backoff window (before=%d after=%d)", negBefore, srv.negotiateCount.Load())
	}

	// Traffic works over Relay during backoff.
	code, body := doStreamGET(t, mgr, "/api/whoami")
	if code != http.StatusOK || body != `{"via":"relay"}` {
		t.Fatalf("expected traffic over Relay after fallback, got code=%d body=%q", code, body)
	}

	// Simulate network change (new Wi-Fi IP) -> resets short-lived backoff and immediately re-upgrades to lan_p2p!
	clientIP.Store("192.168.50.13")
	setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.13"}})
	mgr.PokeNetwork("available")

	waitUntil(t, 5*time.Second, "re-upgrade to lan_p2p after network change resets backoff", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return st.TransportPath == string(p2p.TransportLANP2P) && st.P2PRTTMs > 0
	})
}

func TestP2PLegacyPC404AndDeclinedGracefulFallback(t *testing.T) {
	cases := []struct {
		name        string
		legacy404   bool
		declineCode string
	}{
		{name: "legacy_pc_404", legacy404: true},
		{name: "peer_declined_ok_false", declineCode: "p2p_disabled"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(resetCachedLANInterfaces)

			hub := newMemUDPHub()
			mobileID := newTestEd25519Identity(t, "test-mobile-legacy")
			pcID := newTestEd25519Identity(t, "test-pc-legacy")
			srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.25")
			srv.legacy404.Store(tc.legacy404)
			if tc.declineCode != "" {
				srv.declineCode.Store(tc.declineCode)
			}

			setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.15"}})

			var statusMu sync.Mutex
			var snap statusSnapshot
			mgr := newRelayTunnelManager(relayClientConfig{
				PCFP:    pcID.SPKIFP,
				P2PMode: p2p.ModeLANOnly,
			}, mobileID, nil, 1, func(_ uint64, fn func(*statusSnapshot)) {
				statusMu.Lock()
				fn(&snap)
				statusMu.Unlock()
			})
			mgr.p2pTiming = fastTestTimings()
			defer mgr.Close()

			var clientPort atomic.Int32
			clientPort.Store(41500)
			mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
				return hub.listen("192.168.50.15", int(clientPort.Add(1))), nil
			}
			mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
				cliSess, srvSess := newP2PTestYamuxPair(t)
				srv.attachYamux(srvSess)
				return cliSess, nil, nil, nil, "", nil
			}

			mgr.Start()

			waitUntil(t, 3*time.Second, "single negotiate attempt completed", func() bool {
				mgr.mu.Lock()
				unsupported := mgr.p2pPCUnsupported
				mgr.mu.Unlock()
				return srv.negotiateCount.Load() == 1 && unsupported
			})

			// Wait briefly and verify no retry storm and Relay stays healthy with zero LastError.
			time.Sleep(200 * time.Millisecond)
			if got := srv.negotiateCount.Load(); got != 1 {
				t.Fatalf("expected exactly 1 negotiate attempt without retries, got %d", got)
			}

			statusMu.Lock()
			st := snap
			statusMu.Unlock()
			if st.State != "running" || st.TransportPath != string(p2p.TransportRelay) || st.P2PRTTMs != 0 || st.LastError != "" {
				t.Fatalf("unexpected status on legacy fallback: %+v", st)
			}

			code, body := doStreamGET(t, mgr, "/api/whoami")
			if code != http.StatusOK || body != `{"via":"relay"}` {
				t.Fatalf("Relay traffic must keep working on legacy PC, got code=%d body=%q", code, body)
			}
		})
	}
}

func TestPokeNetworkDebounceBypassedOnFingerprintChange(t *testing.T) {
	t.Cleanup(resetCachedLANInterfaces)

	hub := newMemUDPHub()
	mobileID := newTestEd25519Identity(t, "test-mobile-fp")
	pcID := newTestEd25519Identity(t, "test-pc-fp")
	srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.30")

	// Start with cellular-only (empty LAN interface cache) so initial upgrade does not run.
	setCachedLANInterfaces(nil)

	var statusMu sync.Mutex
	var snap statusSnapshot
	mgr := newRelayTunnelManager(relayClientConfig{
		PCFP:    pcID.SPKIFP,
		P2PMode: p2p.ModeLANOnly,
	}, mobileID, nil, 1, func(_ uint64, fn func(*statusSnapshot)) {
		statusMu.Lock()
		fn(&snap)
		statusMu.Unlock()
	})
	mgr.p2pTiming = fastTestTimings()
	defer mgr.Close()

	var clientPort atomic.Int32
	clientPort.Store(41600)
	var listenCalls atomic.Int32
	mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
		listenCalls.Add(1)
		return hub.listen("192.168.50.31", int(clientPort.Add(1))), nil
	}

	var dialCount atomic.Int32
	var firstRelay atomic.Pointer[yamux.Session]
	mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
		n := dialCount.Add(1)
		cliSess, srvSess := newP2PTestYamuxPair(t)
		srv.attachYamux(srvSess)
		if n == 1 {
			firstRelay.Store(cliSess)
		}
		return cliSess, nil, nil, nil, "", nil
	}

	mgr.Start()

	waitUntil(t, 3*time.Second, "initial relay running on cellular", func() bool {
		statusMu.Lock()
		defer statusMu.Unlock()
		return snap.State == "running" && snap.TransportPath == string(p2p.TransportRelay)
	})
	time.Sleep(80 * time.Millisecond)

	// Cellular-only must NOT allocate any UDP socket (P3 pre-check).
	if got := listenCalls.Load(); got != 0 {
		t.Fatalf("expected 0 UDP socket allocations when no LAN candidates exist, got %d", got)
	}

	// 1. First explicit poke (onAvailable before DHCP IP arrives) consumes lastPokeAt.
	mgr.PokeNetwork("available")
	mgr.mu.Lock()
	firstPokeAt := mgr.lastPokeAt
	mgr.mu.Unlock()
	if firstPokeAt.IsZero() {
		t.Fatal("expected first explicit available poke to record lastPokeAt")
	}

	// 2. Duplicate poke within 1.5s with UNCHANGED fingerprint MUST remain throttled.
	time.Sleep(30 * time.Millisecond)
	mgr.PokeNetwork("available")
	mgr.mu.Lock()
	secondPokeAt := mgr.lastPokeAt
	mgr.mu.Unlock()
	if !secondPokeAt.Equal(firstPokeAt) {
		t.Fatal("duplicate explicit poke with unchanged fingerprint within 1.5s must be throttled")
	}

	// 3. Within the same 1.5s window, DHCP IP arrives (onLinkPropertiesChanged):
	//    fingerprint changes -> MUST bypass 1.5s debounce and immediately upgrade to lan_p2p!
	setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.31"}})
	mgr.PokeNetwork("link_props")

	waitUntil(t, 5*time.Second, "immediate upgrade to lan_p2p after DHCP IP arrival inside 1.5s window", func() bool {
		rs := firstRelay.Load()
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return st.TransportPath == string(p2p.TransportLANP2P) && st.P2PRTTMs > 0 && rs != nil && rs.IsClosed()
	})

	// 4. Inside P2P_ONLY, send an explicit poke with unchanged fingerprint (arms 1.5s window),
	//    then drop Wi-Fi -> cellular within 1.5s: fingerprint change MUST bypass debounce for zero-timeout fallback!
	mgr.mu.Lock()
	mgr.lastPokeAt = time.Now()
	mgr.mu.Unlock()
	setCachedLANInterfaces(nil)
	fallbackStart := time.Now()
	mgr.PokeNetwork("link_props")

	waitUntil(t, 2*time.Second, "zero-timeout fallback to relay on Wi-Fi loss inside 1.5s window", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return dialCount.Load() >= 2 &&
			st.State == "running" &&
			st.TransportPath == string(p2p.TransportRelay) &&
			st.P2PRTTMs == 0
	})
	if elapsed := time.Since(fallbackStart); elapsed > 1200*time.Millisecond {
		t.Fatalf("fingerprint-change fallback took too long: %v", elapsed)
	}
}

func TestIsolatedHTTPTransportPoolPreventsKeepAliveHijack(t *testing.T) {
	t.Cleanup(resetCachedLANInterfaces)

	hub := newMemUDPHub()
	mobileID := newTestEd25519Identity(t, "test-mobile-pool")
	pcID := newTestEd25519Identity(t, "test-pc-pool")
	srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.40")
	srv.mu.Lock()
	srv.slowStarted = make(chan struct{}, 1)
	srv.slowRelease = make(chan struct{})
	srv.mu.Unlock()

	setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.41"}})

	mgr := newRelayTunnelManager(relayClientConfig{
		PCFP:    pcID.SPKIFP,
		P2PMode: p2p.ModeLANOnly,
	}, mobileID, nil, 1, nil)
	tm := fastTestTimings()
	tm.UpgradeDelay = 120 * time.Millisecond
	tm.DrainZeroGrace = 50 * time.Millisecond
	tm.DrainStableBeforeCut = 10 * time.Second // Intentionally huge to prove clean zero-stream drain (no cap forced cut)!
	tm.DrainLongStreamCap = 30 * time.Second
	mgr.p2pTiming = tm
	defer mgr.Close()

	rt := newRelayP2PTransport(mgr)
	defer rt.CloseIdleConnections()
	client := &http.Client{Transport: rt, Timeout: 5 * time.Second}

	var clientPort atomic.Int32
	clientPort.Store(41700)
	mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
		return hub.listen("192.168.50.41", int(clientPort.Add(1))), nil
	}

	var dialCount atomic.Int32
	var firstRelay atomic.Pointer[yamux.Session]
	mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
		n := dialCount.Add(1)
		cliSess, srvSess := newP2PTestYamuxPair(t)
		srv.attachYamux(srvSess)
		if n == 1 {
			firstRelay.Store(cliSess)
		}
		return cliSess, nil, nil, nil, "", nil
	}

	mgr.Start()

	waitUntil(t, 3*time.Second, "initial relay ready", func() bool {
		return firstRelay.Load() != nil
	})

	// 1. Start an in-flight HTTP/1.1 Keep-Alive request over Relay before P2P promotes.
	slowDone := make(chan error, 1)
	go func() {
		resp, err := client.Get("http://tailterm.relay.local/api/slow")
		if err != nil {
			slowDone <- err
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"via":"relay-slow"}` {
			slowDone <- fmt.Errorf("unexpected slow resp: code=%d body=%q", resp.StatusCode, string(body))
			return
		}
		slowDone <- nil
	}()

	select {
	case <-srv.slowStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight Relay HTTP request to reach server")
	}

	// 2. While /api/slow is still in flight on Relay, wait for P2P promotion.
	waitUntil(t, 5*time.Second, "P2P promoted while Relay Keep-Alive request in flight", func() bool {
		return mgr.hasActiveP2P()
	})

	// 3. Complete /api/slow -> its Keep-Alive conn returns to relayTr's idle pool.
	close(srv.slowRelease)
	if err := <-slowDone; err != nil {
		t.Fatalf("in-flight Relay Keep-Alive request failed: %v", err)
	}

	// 4. Immediately issue new HTTP/1.1 requests on the SAME http.Client:
	//    MUST route to p2pTr and NEVER get hijacked by the idle Relay Keep-Alive conn!
	for i := 0; i < 3; i++ {
		resp, err := client.Get("http://tailterm.relay.local/api/whoami")
		if err != nil {
			t.Fatalf("post-promotion request %d failed: %v", i, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"via":"p2p"}` {
			t.Fatalf("request %d was hijacked by old Relay Keep-Alive conn: code=%d body=%q", i, resp.StatusCode, string(body))
		}
	}

	// 5. Because drainRelaySession closes idle Relay conns every tick, the finished Keep-Alive conn
	//    MUST release immediately and close the old Relay session into P2P_ONLY well before DrainStableBeforeCut (10s).
	waitUntil(t, 2*time.Second, "old Relay Keep-Alive conn reclaimed and Relay drained to P2P_ONLY", func() bool {
		rs := firstRelay.Load()
		return rs != nil && rs.IsClosed()
	})
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("maintainLoop spuriously reconnected Relay in P2P_ONLY: dialCount=%d", got)
	}
}

type strictOnceReadCloser struct {
	mu         sync.Mutex
	r          io.Reader
	closed     bool
	closeCount int
}

func newStrictOnceReadCloser(payload string) *strictOnceReadCloser {
	return &strictOnceReadCloser{r: strings.NewReader(payload)}
}

func (s *strictOnceReadCloser) Read(p []byte) (int, error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return 0, errors.New("http: invalid Read on closed Body")
	}
	return s.r.Read(p)
}

func (s *strictOnceReadCloser) Close() error {
	s.mu.Lock()
	s.closed = true
	s.closeCount++
	s.mu.Unlock()
	return nil
}

func (s *strictOnceReadCloser) closes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeCount
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestRelayP2PRoundTripperPreservesPostBodyOnFailover(t *testing.T) {
	t.Run("p2p_drop_fallback_to_relay", func(t *testing.T) {
		t.Cleanup(resetCachedLANInterfaces)

		hub := newMemUDPHub()
		mobileID := newTestEd25519Identity(t, "test-mobile-body-fb")
		pcID := newTestEd25519Identity(t, "test-pc-body-fb")
		srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.50")

		setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.51"}})

		mgr := newRelayTunnelManager(relayClientConfig{
			PCFP:    pcID.SPKIFP,
			P2PMode: p2p.ModeLANOnly,
		}, mobileID, nil, 1, nil)
		tm := fastTestTimings()
		// Keep old Relay alive during the test window so fallback immediately routes over Relay.
		tm.DrainZeroGrace = 5 * time.Second
		mgr.p2pTiming = tm
		defer mgr.Close()

		rt := newRelayP2PTransport(mgr)
		defer rt.CloseIdleConnections()

		var clientPort atomic.Int32
		clientPort.Store(41800)
		mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
			return hub.listen("192.168.50.51", int(clientPort.Add(1))), nil
		}
		mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
			cliSess, srvSess := newP2PTestYamuxPair(t)
			srv.attachYamux(srvSess)
			return cliSess, nil, nil, nil, "", nil
		}

		mgr.Start()
		waitUntil(t, 5*time.Second, "P2P promoted while Relay still open", func() bool {
			return mgr.hasActiveP2P()
		})

		// Simulate race: RoundTrip picks p2pTr first, but OpenP2PStream fails with errP2PStreamUnavailable
		// (e.g. QUIC drops right as DialContext runs) and must failover to relayTr with intact POST body.
		payload := "one-shot-post-payload-p2p-to-relay-0123456789"
		body := newStrictOnceReadCloser(payload)
		req, err := http.NewRequest(http.MethodPost, "http://tailterm.relay.local/api/echo", body)
		if err != nil {
			t.Fatal(err)
		}
		req.GetBody = nil // Mirror ReverseProxy one-shot request body.
		req.ContentLength = int64(len(payload))

		mgr.mu.Lock()
		qc := mgr.p2pConn
		mgr.mu.Unlock()
		_ = qc.CloseWithError(0, "race drop before dial")

		resp, err := roundTripWithFailover(rt.p2pTr, rt.relayTr, errP2PStreamUnavailable, req)
		if err != nil {
			t.Fatalf("failover POST over relay failed: %v", err)
		}
		defer resp.Body.Close()

		var echo map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&echo); err != nil {
			t.Fatalf("decode echo response: %v", err)
		}
		if resp.StatusCode != http.StatusOK || echo["via"] != "relay" || echo["body"] != payload {
			t.Fatalf("unexpected failover echo response: code=%d echo=%+v", resp.StatusCode, echo)
		}
		if c := body.closes(); c != 1 {
			t.Fatalf("expected original body closed exactly once, got %d", c)
		}
	})

	t.Run("relay_switch_to_p2p", func(t *testing.T) {
		t.Cleanup(resetCachedLANInterfaces)

		hub := newMemUDPHub()
		mobileID := newTestEd25519Identity(t, "test-mobile-body-up")
		pcID := newTestEd25519Identity(t, "test-pc-body-up")
		srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.52")

		setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.53"}})

		mgr := newRelayTunnelManager(relayClientConfig{
			PCFP:    pcID.SPKIFP,
			P2PMode: p2p.ModeLANOnly,
		}, mobileID, nil, 1, nil)
		mgr.p2pTiming = fastTestTimings()
		defer mgr.Close()

		rt := newRelayP2PTransport(mgr)
		defer rt.CloseIdleConnections()

		var clientPort atomic.Int32
		clientPort.Store(41850)
		mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
			return hub.listen("192.168.50.53", int(clientPort.Add(1))), nil
		}
		mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
			cliSess, srvSess := newP2PTestYamuxPair(t)
			srv.attachYamux(srvSess)
			return cliSess, nil, nil, nil, "", nil
		}

		mgr.Start()
		waitUntil(t, 5*time.Second, "P2P promoted", func() bool {
			return mgr.hasActiveP2P()
		})

		// Simulate race: RoundTrip initially entered relayTr just as P2P became active,
		// so OpenRelayStream returns errRelaySwitchedToP2P and must failover to p2pTr with intact POST body.
		payload := "one-shot-post-payload-relay-to-p2p-9876543210"
		body := newStrictOnceReadCloser(payload)
		req, err := http.NewRequest(http.MethodPost, "http://tailterm.relay.local/api/echo", body)
		if err != nil {
			t.Fatal(err)
		}
		req.GetBody = nil
		req.ContentLength = int64(len(payload))

		resp, err := roundTripWithFailover(rt.relayTr, rt.p2pTr, errRelaySwitchedToP2P, req)
		if err != nil {
			t.Fatalf("failover POST over p2p failed: %v", err)
		}
		defer resp.Body.Close()

		var echo map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&echo); err != nil {
			t.Fatalf("decode echo response: %v", err)
		}
		if resp.StatusCode != http.StatusOK || echo["via"] != "p2p" || echo["body"] != payload {
			t.Fatalf("unexpected failover echo response: code=%d echo=%+v", resp.StatusCode, echo)
		}
		if c := body.closes(); c != 1 {
			t.Fatalf("expected original body closed exactly once, got %d", c)
		}
	})

	t.Run("no_replay_after_body_read", func(t *testing.T) {
		body := newStrictOnceReadCloser("non-idempotent-post-body")
		req, err := http.NewRequest(http.MethodPost, "http://tailterm.relay.local/api/echo", body)
		if err != nil {
			t.Fatal(err)
		}
		req.GetBody = nil

		var secondCalls atomic.Int32
		firstTr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			buf := make([]byte, 4)
			_, _ = r.Body.Read(buf)
			_ = r.Body.Close()
			return nil, errP2PStreamUnavailable
		})
		secondTr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			secondCalls.Add(1)
			return nil, errors.New("must not replay after read")
		})

		_, err = roundTripWithFailover(firstTr, secondTr, errP2PStreamUnavailable, req)
		if !errors.Is(err, errP2PStreamUnavailable) {
			t.Fatalf("expected errP2PStreamUnavailable, got %v", err)
		}
		if got := secondCalls.Load(); got != 0 {
			t.Fatalf("secondTr must NOT be invoked after body was read, got calls=%d", got)
		}
		if c := body.closes(); c != 1 {
			t.Fatalf("expected original body closed exactly once after release, got %d", c)
		}
	})
}

