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
	pcSrflx  string // optional public IPv4 srflx IP for WAN / dual-candidate tests
	nextPort atomic.Int32

	relayLn *chanListener
	p2pLn   *chanListener
	relayHS *http.Server
	p2pHS   *http.Server

	negotiateCount atomic.Int32
	pingCount      atomic.Int32
	legacy404      atomic.Bool
	declineCode    atomic.Value // string
	respNATType    atomic.Value // string; defaults to p2p.NATCone
	onPingHook     func()       // optional hook executed inside /_iflyterm/p2p/ping before 200 OK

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
		s.mu.Lock()
		pcIP := s.pcIP
		pcSrflx := s.pcSrflx
		s.mu.Unlock()
		listenIP := pcIP
		if listenIP == "" {
			listenIP = pcSrflx
		}
		rawPC := s.hub.listen(listenIP, pcPort)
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

		var respCands []p2p.Candidate
		if pcIP != "" {
			respCands = append(respCands, p2p.Candidate{
				Type: p2p.CandidateLAN,
				IP:   pcIP,
				Port: pcPort,
				Prio: 190,
			})
		}
		if pcSrflx != "" {
			respCands = append(respCands, p2p.Candidate{
				Type: p2p.CandidateSrflx,
				IP:   pcSrflx,
				Port: pcPort,
				Prio: 50,
			})
		}
		pcNAT := p2p.NATCone
		if v := s.respNATType.Load(); v != nil && v.(string) != "" {
			pcNAT = v.(string)
		}
		resp := p2p.NegotiateResponse{
			OK:            true,
			ProtoVer:      p2p.ProtoVersion,
			AttemptID:     req.AttemptID,
			ALPN:          p2p.ALPN,
			NATType:       pcNAT,
			SameEgress:    p2p.DetectSameEgress(req.Candidates, respCands),
			PunchWindowMS: 4000,
			Candidates:    respCands,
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
		if s.onPingHook != nil {
			s.onPingHook()
		}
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

// --- Phase 2: Hermetic Mock STUN Server & Cross-Network WAN P2P Tests ---

type mockSTUNServer struct {
	conn *memUDPConn
	hits atomic.Int32
}

func startMockSTUNServer(t *testing.T, hub *memUDPHub, ip string, port int, mappedOverride *net.UDPAddr) *mockSTUNServer {
	t.Helper()
	conn := hub.listen(ip, port)
	ms := &mockSTUNServer{conn: conn}
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			if !p2p.IsSTUNPacket(buf[:n]) {
				continue
			}
			ms.hits.Add(1)
			var tid [12]byte
			copy(tid[:], buf[8:20])
			mapped, ok := addr.(*net.UDPAddr)
			if !ok {
				continue
			}
			if mappedOverride != nil {
				mapped = mappedOverride
			}
			resp, err := p2p.EncodeSTUNBindingResponse(tid, mapped, true)
			if err != nil {
				continue
			}
			_, _ = conn.WriteTo(resp, addr)
		}
	}()
	t.Cleanup(func() { _ = conn.Close() })
	return ms
}

func fastTestSTUNOpts() p2p.STUNRaceOptions {
	return p2p.STUNRaceOptions{
		Deadline:          600 * time.Millisecond,
		Grace:             80 * time.Millisecond,
		ResolveTimeout:    200 * time.Millisecond,
		Retransmit:        []time.Duration{150 * time.Millisecond},
		AllowLocalForTest: true,
	}
}

func TestP2PWANUpgradeViaSTUNOnCellular(t *testing.T) {
	t.Cleanup(resetCachedLANInterfaces)

	hub := newMemUDPHub()
	stun1 := startMockSTUNServer(t, hub, "198.51.100.10", 3478, nil)
	stun2 := startMockSTUNServer(t, hub, "198.51.100.11", 3478, nil)

	mobileID := newTestEd25519Identity(t, "test-mobile-wan")
	pcID := newTestEd25519Identity(t, "test-pc-wan")
	// PC only advertises public srflx (cross-network scenario, no reachable LAN).
	srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "")
	srv.pcSrflx = "203.0.113.80"

	// Simulate cellular 4G/5G: 0 local LAN candidates!
	setCachedLANInterfaces(nil)

	var statusMu sync.Mutex
	var snap statusSnapshot
	mgr := newRelayTunnelManager(relayClientConfig{
		PCFP:        pcID.SPKIFP,
		P2PMode:     p2p.ModeAuto,
		STUNServers: []string{"127.0.0.1:3478", "198.51.100.10:3478", "198.51.100.11:3478"},
	}, mobileID, nil, 1, func(_ uint64, fn func(*statusSnapshot)) {
		statusMu.Lock()
		fn(&snap)
		statusMu.Unlock()
	})
	mgr.p2pTiming = fastTestTimings()
	mgr.p2pSTUNOpts = fastTestSTUNOpts()
	defer mgr.Close()

	// Verify invalid loopback STUN server was sanitized out of config.
	for _, s := range mgr.p2pSTUNServers {
		if strings.HasPrefix(s, "127.0.0.1") {
			t.Fatalf("loopback STUN server must be filtered out, got %v", mgr.p2pSTUNServers)
		}
	}

	var clientPort atomic.Int32
	clientPort.Store(43000)
	mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
		return hub.listen("203.0.113.50", int(clientPort.Add(1))), nil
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

	// 1. Expect automatic upgrade to wan_p2p with Cone NAT classification, STUN server, and RTT > 0.
	waitUntil(t, 5*time.Second, "cellular STUN upgrade to wan_p2p", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return st.State == "running" &&
			st.TransportPath == string(p2p.TransportWANP2P) &&
			st.P2PNATType == p2p.NATCone &&
			st.P2PSTUNServer != "" &&
			st.P2PRTTMs > 0
	})

	if stun1.hits.Load() == 0 && stun2.hits.Load() == 0 {
		t.Fatal("expected mock STUN servers to receive probes")
	}

	// 2. Verify data plane uses QUIC P2P and old Relay drains cleanly into P2P_ONLY.
	code, body := doStreamGET(t, mgr, "/api/whoami")
	if code != http.StatusOK || body != `{"via":"p2p"}` {
		t.Fatalf("expected wan_p2p business traffic over QUIC, got code=%d body=%q", code, body)
	}
	waitUntil(t, 3*time.Second, "old Relay drained into P2P_ONLY under wan_p2p", func() bool {
		rs := firstRelay.Load()
		return rs != nil && rs.IsClosed()
	})
	time.Sleep(250 * time.Millisecond)
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("maintainLoop spuriously reconnected Relay in wan_p2p P2P_ONLY: dialCount=%d", got)
	}

	// 3. Dropping QUIC must clear P2PNATType & P2PSTUNServer back to empty on relay fallback.
	srv.dropActiveQUIC()
	waitUntil(t, 3*time.Second, "fallback to relay clears P2P telemetry", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return dialCount.Load() >= 2 &&
			st.State == "running" &&
			st.TransportPath == string(p2p.TransportRelay) &&
			st.P2PRTTMs == 0 &&
			st.P2PNATType == "" &&
			st.P2PSTUNServer == ""
	})
}

func TestP2PModesLANOnlyAndOff(t *testing.T) {
	t.Run("lan_only_zero_stun_and_zero_udp_on_cellular", func(t *testing.T) {
		t.Cleanup(resetCachedLANInterfaces)

		hub := newMemUDPHub()
		stun := startMockSTUNServer(t, hub, "198.51.100.12", 3478, nil)
		mobileID := newTestEd25519Identity(t, "test-mobile-lanonly")
		pcID := newTestEd25519Identity(t, "test-pc-lanonly")
		srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.60")
		srv.pcSrflx = "203.0.113.81"

		// Cellular (0 LAN): lan_only must not open UDP socket or send STUN.
		setCachedLANInterfaces(nil)
		var listenCalls atomic.Int32
		mgr := newRelayTunnelManager(relayClientConfig{
			PCFP:        pcID.SPKIFP,
			P2PMode:     p2p.ModeLANOnly,
			STUNServers: []string{"198.51.100.12:3478"},
		}, mobileID, nil, 1, nil)
		mgr.p2pTiming = fastTestTimings()
		mgr.p2pSTUNOpts = fastTestSTUNOpts()
		defer mgr.Close()

		var clientPort atomic.Int32
		clientPort.Store(43100)
		mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
			listenCalls.Add(1)
			return hub.listen("192.168.50.61", int(clientPort.Add(1))), nil
		}
		mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
			cliSess, srvSess := newP2PTestYamuxPair(t)
			srv.attachYamux(srvSess)
			return cliSess, nil, nil, nil, "", nil
		}

		mgr.Start()
		time.Sleep(150 * time.Millisecond)
		if listenCalls.Load() != 0 || stun.hits.Load() != 0 || srv.negotiateCount.Load() != 0 {
			t.Fatalf("lan_only on cellular must have 0 UDP/STUN/negotiate, got listen=%d stun=%d neg=%d",
				listenCalls.Load(), stun.hits.Load(), srv.negotiateCount.Load())
		}

		// Now join LAN Wi-Fi: lan_only upgrades to lan_p2p while STILL sending 0 STUN packets!
		setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.61"}})
		mgr.PokeNetwork("available")
		waitUntil(t, 5*time.Second, "lan_only upgrade to lan_p2p", func() bool {
			return mgr.hasActiveP2P()
		})
		if stun.hits.Load() != 0 {
			t.Fatalf("lan_only must send 0 STUN packets even on Wi-Fi, got %d", stun.hits.Load())
		}
	})

	t.Run("off_mode_zero_negotiate_udp_stun", func(t *testing.T) {
		t.Cleanup(resetCachedLANInterfaces)

		hub := newMemUDPHub()
		stun := startMockSTUNServer(t, hub, "198.51.100.13", 3478, nil)
		mobileID := newTestEd25519Identity(t, "test-mobile-off")
		pcID := newTestEd25519Identity(t, "test-pc-off")
		srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.62")

		setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.63"}})
		var listenCalls atomic.Int32
		mgr := newRelayTunnelManager(relayClientConfig{
			PCFP:        pcID.SPKIFP,
			P2PMode:     p2p.ModeOff,
			STUNServers: []string{"198.51.100.13:3478"},
		}, mobileID, nil, 1, nil)
		mgr.p2pTiming = fastTestTimings()
		mgr.p2pSTUNOpts = fastTestSTUNOpts()
		defer mgr.Close()

		mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
			listenCalls.Add(1)
			return hub.listen("192.168.50.63", 43200), nil
		}
		mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
			cliSess, srvSess := newP2PTestYamuxPair(t)
			srv.attachYamux(srvSess)
			return cliSess, nil, nil, nil, "", nil
		}

		mgr.Start()
		time.Sleep(180 * time.Millisecond)

		if srv.negotiateCount.Load() != 0 || listenCalls.Load() != 0 || stun.hits.Load() != 0 {
			t.Fatalf("off mode must have 0 negotiate/UDP/STUN, got neg=%d listen=%d stun=%d",
				srv.negotiateCount.Load(), listenCalls.Load(), stun.hits.Load())
		}
		code, body := doStreamGET(t, mgr, "/api/whoami")
		if code != http.StatusOK || body != `{"via":"relay"}` {
			t.Fatalf("off mode must keep Relay working, got code=%d body=%q", code, body)
		}
	})
}

func TestP2PSTUNTimeoutFailOpenToLAN(t *testing.T) {
	t.Cleanup(resetCachedLANInterfaces)

	hub := newMemUDPHub()
	mobileID := newTestEd25519Identity(t, "test-mobile-failopen")
	pcID := newTestEd25519Identity(t, "test-pc-failopen")
	srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.70")

	setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.71"}})

	var statusMu sync.Mutex
	var snap statusSnapshot
	// Unreachable STUN server (no listener in memUDPHub -> guaranteed timeout).
	mgr := newRelayTunnelManager(relayClientConfig{
		PCFP:        pcID.SPKIFP,
		P2PMode:     p2p.ModeAuto,
		STUNServers: []string{"198.51.100.99:3478"},
	}, mobileID, nil, 1, func(_ uint64, fn func(*statusSnapshot)) {
		statusMu.Lock()
		fn(&snap)
		statusMu.Unlock()
	})
	mgr.p2pTiming = fastTestTimings()
	stunOpts := fastTestSTUNOpts()
	stunOpts.Deadline = 120 * time.Millisecond
	stunOpts.Retransmit = []time.Duration{50 * time.Millisecond}
	mgr.p2pSTUNOpts = stunOpts
	defer mgr.Close()

	var clientPort atomic.Int32
	clientPort.Store(43300)
	mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
		return hub.listen("192.168.50.71", int(clientPort.Add(1))), nil
	}
	mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
		cliSess, srvSess := newP2PTestYamuxPair(t)
		srv.attachYamux(srvSess)
		return cliSess, nil, nil, nil, "", nil
	}

	mgr.Start()

	// Even though STUN timed out, auto mode MUST fail-open and upgrade to lan_p2p via LAN candidates!
	waitUntil(t, 5*time.Second, "STUN timeout fail-open to lan_p2p", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return st.State == "running" && st.TransportPath == string(p2p.TransportLANP2P) && st.P2PRTTMs > 0
	})
}

func TestP2PSymmetricNATSuppressesUntilNetworkChange(t *testing.T) {
	t.Cleanup(resetCachedLANInterfaces)

	hub := newMemUDPHub()
	startMockSTUNServer(t, hub, "198.51.100.20", 3478, nil)
	mobileID := newTestEd25519Identity(t, "test-mobile-sym")
	pcID := newTestEd25519Identity(t, "test-pc-sym")
	srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.80")
	srv.declineCode.Store("symmetric_nat")

	// Start on cellular (0 LAN candidates) where PC declines with symmetric_nat.
	setCachedLANInterfaces(nil)

	var statusMu sync.Mutex
	var snap statusSnapshot
	mgr := newRelayTunnelManager(relayClientConfig{
		PCFP:        pcID.SPKIFP,
		P2PMode:     p2p.ModeAuto,
		STUNServers: []string{"198.51.100.20:3478"},
	}, mobileID, nil, 1, func(_ uint64, fn func(*statusSnapshot)) {
		statusMu.Lock()
		fn(&snap)
		statusMu.Unlock()
	})
	mgr.p2pTiming = fastTestTimings()
	mgr.p2pSTUNOpts = fastTestSTUNOpts()
	defer mgr.Close()

	var clientPort atomic.Int32
	clientPort.Store(43400)
	var clientIP atomic.Value
	clientIP.Store("203.0.113.55")
	mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
		return hub.listen(clientIP.Load().(string), int(clientPort.Add(1))), nil
	}
	mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
		cliSess, srvSess := newP2PTestYamuxPair(t)
		srv.attachYamux(srvSess)
		return cliSess, nil, nil, nil, "", nil
	}

	mgr.Start()

	waitUntil(t, 4*time.Second, "symmetric_nat suppression recorded", func() bool {
		mgr.mu.Lock()
		suppressed := mgr.p2pPCUnsupported
		mgr.mu.Unlock()
		return srv.negotiateCount.Load() == 1 && suppressed
	})

	// Same network fingerprint poke must NOT retry negotiate while suppressed.
	mgr.PokeNetwork("available")
	time.Sleep(180 * time.Millisecond)
	if got := srv.negotiateCount.Load(); got != 1 {
		t.Fatalf("expected no retry under same fingerprint after symmetric_nat, got negotiateCount=%d", got)
	}

	// Switch network (join Wi-Fi with LAN IP -> fingerprint changes) and clear PC decline:
	// suppression MUST reset and upgrade to lan_p2p!
	srv.declineCode.Store("")
	clientIP.Store("192.168.50.81")
	setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.81"}})
	mgr.PokeNetwork("available")

	waitUntil(t, 5*time.Second, "upgrade to lan_p2p after network change clears symmetric_nat suppression", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return st.TransportPath == string(p2p.TransportLANP2P) && st.P2PRTTMs > 0
	})
}

func TestP2PLanPreferredOverWANWhenBothAvailable(t *testing.T) {
	t.Cleanup(resetCachedLANInterfaces)

	hub := newMemUDPHub()
	// Both peers share the same public egress (same_egress) and can also reach each other via LAN.
	startMockSTUNServer(t, hub, "198.51.100.30", 3478, &net.UDPAddr{IP: net.ParseIP("203.0.113.90").To4(), Port: 54001})
	startMockSTUNServer(t, hub, "198.51.100.31", 3478, &net.UDPAddr{IP: net.ParseIP("203.0.113.90").To4(), Port: 54001})

	mobileID := newTestEd25519Identity(t, "test-mobile-both")
	pcID := newTestEd25519Identity(t, "test-pc-both")
	srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.90")
	srv.pcSrflx = "203.0.113.90"

	setCachedLANInterfaces([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.91"}})

	var statusMu sync.Mutex
	var snap statusSnapshot
	mgr := newRelayTunnelManager(relayClientConfig{
		PCFP:        pcID.SPKIFP,
		P2PMode:     p2p.ModeAuto,
		STUNServers: []string{"198.51.100.30:3478", "198.51.100.31:3478"},
	}, mobileID, nil, 1, func(_ uint64, fn func(*statusSnapshot)) {
		statusMu.Lock()
		fn(&snap)
		statusMu.Unlock()
	})
	mgr.p2pTiming = fastTestTimings()
	mgr.p2pSTUNOpts = fastTestSTUNOpts()
	defer mgr.Close()

	var clientPort atomic.Int32
	clientPort.Store(43500)
	mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
		return hub.listen("192.168.50.91", int(clientPort.Add(1))), nil
	}
	mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
		cliSess, srvSess := newP2PTestYamuxPair(t)
		srv.attachYamux(srvSess)
		return cliSess, nil, nil, nil, "", nil
	}

	mgr.Start()

	waitUntil(t, 5*time.Second, "LAN preferred over WAN when both LAN and srflx exist", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return st.State == "running" &&
			st.TransportPath == string(p2p.TransportLANP2P) &&
			st.P2PNATType == p2p.NATCone &&
			st.P2PRTTMs > 0
	})
}

func TestCellular4GTo4GFingerprintChangeAndWWANFiltering(t *testing.T) {
	t.Cleanup(resetCachedLANInterfaces)

	// 1. Unit-verify extractAndroidNetworkState:
	//    - Excludes cellular WWAN prefixes (rmnet/ccmni/pdp/wwan/ril/seth_lte/clat/v4-rmnet) from lanAddrs
	//      even when carrier assigns RFC1918 10.x.x.x.
	//    - Includes defaultIf + carrier CGNAT 100.64/10 + global IPv6 in netFingerprint while excluding tun/tailscale.
	dtos4GA := []androidIfaceDTO{
		{Name: "tun0", Up: true, Addrs: []string{"10.0.0.1/24"}},
		{Name: "tailscale0", Up: true, Addrs: []string{"100.64.0.99/32"}},
		{Name: "rmnet0", Up: true, Active: true, Addrs: []string{"100.64.10.1/32", "10.88.1.2/24", "2001:db8:1::10/64", "fe80::1/64"}},
		{Name: "v4-rmnet0", Up: true, Addrs: []string{"192.0.0.4/32"}},
	}
	lanA, fpA := extractAndroidNetworkState(dtos4GA, "rmnet0")
	if len(lanA) != 0 {
		t.Fatalf("cellular WWAN 10.x must NEVER enter lanAddrs, got %+v", lanA)
	}
	if fpA == "" || !strings.Contains(fpA, "rmnet0=100.64.10.1") || strings.Contains(fpA, "tun0") || strings.Contains(fpA, "tailscale0") {
		t.Fatalf("unexpected 4G-A fingerprint: %q", fpA)
	}

	dtos4GB := []androidIfaceDTO{
		{Name: "ccmni0", Up: true, Active: true, Addrs: []string{"100.64.20.2/32", "10.99.2.3/24"}},
	}
	lanB, fpB := extractAndroidNetworkState(dtos4GB, "ccmni0")
	if len(lanB) != 0 {
		t.Fatalf("cellular ccmni0 10.x must NEVER enter lanAddrs, got %+v", lanB)
	}
	if fpB == "" || fpA == fpB {
		t.Fatalf("4G-A and 4G-B must produce distinct non-empty fingerprints: A=%q B=%q", fpA, fpB)
	}

	// Verify lan_only on 4G-A (despite rmnet0 having 10.88.1.2) allocates 0 UDP sockets.
	setCachedNetworkState(lanA, fpA)
	if cands, fp := collectAndroidAwareLANCandidates(54321, 4); len(cands) != 0 || fp != fpA {
		t.Fatalf("expected 0 LAN candidates and preserved fpA, got cands=%+v fp=%q", cands, fp)
	}

	// 2. End-to-end 4G-A -> 4G-B test:
	//    (a) In wan_p2p P2P_ONLY on 4G-A, switching to 4G-B inside the 1.5s debounce window
	//        bypasses debounce and triggers zero-timeout fallback to Relay.
	//    (b) symmetric_nat suppression on 4G-B clears immediately upon switching back to 4G-A.
	hub := newMemUDPHub()
	startMockSTUNServer(t, hub, "198.51.100.40", 3478, nil)
	startMockSTUNServer(t, hub, "198.51.100.41", 3478, nil)

	mobileID := newTestEd25519Identity(t, "test-mobile-4g4g")
	pcID := newTestEd25519Identity(t, "test-pc-4g4g")
	srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "")
	srv.pcSrflx = "203.0.113.85"

	var statusMu sync.Mutex
	var snap statusSnapshot
	mgr := newRelayTunnelManager(relayClientConfig{
		PCFP:        pcID.SPKIFP,
		P2PMode:     p2p.ModeAuto,
		STUNServers: []string{"198.51.100.40:3478", "198.51.100.41:3478"},
	}, mobileID, nil, 1, func(_ uint64, fn func(*statusSnapshot)) {
		statusMu.Lock()
		fn(&snap)
		statusMu.Unlock()
	})
	mgr.p2pTiming = fastTestTimings()
	mgr.p2pSTUNOpts = fastTestSTUNOpts()
	defer mgr.Close()

	var clientPort atomic.Int32
	clientPort.Store(43600)
	mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
		return hub.listen("203.0.113.56", int(clientPort.Add(1))), nil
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

	// Reach wan_p2p P2P_ONLY on 4G-A.
	waitUntil(t, 5*time.Second, "wan_p2p P2P_ONLY on 4G-A", func() bool {
		rs := firstRelay.Load()
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return st.TransportPath == string(p2p.TransportWANP2P) && rs != nil && rs.IsClosed()
	})

	// Arm 1.5s debounce window, configure PC to decline next attempt with symmetric_nat on 4G-B,
	// then switch 4G-A -> 4G-B within 1.5s.
	srv.declineCode.Store("symmetric_nat")
	mgr.mu.Lock()
	mgr.lastPokeAt = time.Now()
	mgr.mu.Unlock()

	setCachedNetworkState(lanB, fpB)
	fbStart := time.Now()
	mgr.PokeNetwork("link_props")

	waitUntil(t, 2*time.Second, "zero-timeout fallback on 4G-A -> 4G-B switch inside 1.5s debounce", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return dialCount.Load() >= 2 &&
			st.State == "running" &&
			st.TransportPath == string(p2p.TransportRelay)
	})
	if elapsed := time.Since(fbStart); elapsed > 1200*time.Millisecond {
		t.Fatalf("4G-A -> 4G-B fallback took too long: %v", elapsed)
	}

	// Wait for 4G-B negotiate attempt to hit symmetric_nat suppression.
	waitUntil(t, 3*time.Second, "symmetric_nat suppression on 4G-B", func() bool {
		mgr.mu.Lock()
		suppressed := mgr.p2pPCUnsupported
		fp := mgr.p2pNetFingerprint
		mgr.mu.Unlock()
		return suppressed && fp == fpB
	})

	// Switching 4G-B -> 4G-A (another cellular network fingerprint) clears symmetric_nat suppression and re-upgrades!
	srv.declineCode.Store("")
	setCachedNetworkState(lanA, fpA)
	mgr.PokeNetwork("link_props")

	waitUntil(t, 5*time.Second, "wan_p2p re-upgrade after 4G-B -> 4G-A clears symmetric_nat", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return st.TransportPath == string(p2p.TransportWANP2P) && st.P2PRTTMs > 0
	})
}

func TestSetP2PModeLANOnlyDropsActiveWANAndRejectsWANPromotion(t *testing.T) {
	t.Run("drops_active_wan_p2p_immediately", func(t *testing.T) {
		t.Cleanup(resetCachedLANInterfaces)

		hub := newMemUDPHub()
		startMockSTUNServer(t, hub, "198.51.100.50", 3478, nil)
		startMockSTUNServer(t, hub, "198.51.100.51", 3478, nil)
		mobileID := newTestEd25519Identity(t, "test-mobile-dropwan")
		pcID := newTestEd25519Identity(t, "test-pc-dropwan")
		srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "")
		srv.pcSrflx = "203.0.113.86"

		setCachedNetworkState(nil, "def=rmnet0|rmnet0=100.64.50.1")

		var statusMu sync.Mutex
		var snap statusSnapshot
		mgr := newRelayTunnelManager(relayClientConfig{
			PCFP:        pcID.SPKIFP,
			P2PMode:     p2p.ModeAuto,
			STUNServers: []string{"198.51.100.50:3478", "198.51.100.51:3478"},
		}, mobileID, nil, 1, func(_ uint64, fn func(*statusSnapshot)) {
			statusMu.Lock()
			fn(&snap)
			statusMu.Unlock()
		})
		mgr.p2pTiming = fastTestTimings()
		mgr.p2pSTUNOpts = fastTestSTUNOpts()
		defer mgr.Close()

		var clientPort atomic.Int32
		clientPort.Store(43700)
		mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
			return hub.listen("203.0.113.57", int(clientPort.Add(1))), nil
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
		waitUntil(t, 5*time.Second, "wan_p2p P2P_ONLY active", func() bool {
			rs := firstRelay.Load()
			return mgr.hasActiveP2P() && rs != nil && rs.IsClosed()
		})

		// Switch runtime mode to lan_only -> MUST drop active wan_p2p and fall back to Relay!
		mgr.SetP2PMode(p2p.ModeLANOnly)

		waitUntil(t, 3*time.Second, "active wan_p2p dropped and Relay reconnected on SetP2PMode(lan_only)", func() bool {
			statusMu.Lock()
			st := snap
			statusMu.Unlock()
			return !mgr.hasActiveP2P() &&
				dialCount.Load() >= 2 &&
				st.State == "running" &&
				st.TransportPath == string(p2p.TransportRelay) &&
				st.P2PRTTMs == 0 &&
				st.P2PNATType == "" &&
				st.P2PSTUNServer == ""
		})
	})

	t.Run("rejects_wan_promotion_when_switched_to_lan_only_mid_upgrade", func(t *testing.T) {
		t.Cleanup(resetCachedLANInterfaces)

		hub := newMemUDPHub()
		startMockSTUNServer(t, hub, "198.51.100.52", 3478, nil)
		mobileID := newTestEd25519Identity(t, "test-mobile-midswitch")
		pcID := newTestEd25519Identity(t, "test-pc-midswitch")
		srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "")
		srv.pcSrflx = "203.0.113.87"

		setCachedNetworkState(nil, "def=rmnet0|rmnet0=100.64.52.1")

		var statusMu sync.Mutex
		var snap statusSnapshot
		mgr := newRelayTunnelManager(relayClientConfig{
			PCFP:        pcID.SPKIFP,
			P2PMode:     p2p.ModeAuto,
			STUNServers: []string{"198.51.100.52:3478"},
		}, mobileID, nil, 1, func(_ uint64, fn func(*statusSnapshot)) {
			statusMu.Lock()
			fn(&snap)
			statusMu.Unlock()
		})
		mgr.p2pTiming = fastTestTimings()
		mgr.p2pSTUNOpts = fastTestSTUNOpts()
		defer mgr.Close()

		// Flip mode to lan_only right inside /_iflyterm/p2p/ping just before promotion critical section!
		var flipped atomic.Bool
		srv.onPingHook = func() {
			if flipped.CompareAndSwap(false, true) {
				mgr.mu.Lock()
				mgr.p2pMode = p2p.ModeLANOnly
				mgr.mu.Unlock()
			}
		}

		var clientPort atomic.Int32
		clientPort.Store(43750)
		mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
			return hub.listen("203.0.113.58", int(clientPort.Add(1))), nil
		}
		mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
			cliSess, srvSess := newP2PTestYamuxPair(t)
			srv.attachYamux(srvSess)
			return cliSess, nil, nil, nil, "", nil
		}

		mgr.Start()
		waitUntil(t, 5*time.Second, "ping hook fired mid-upgrade", func() bool {
			return flipped.Load()
		})
		time.Sleep(150 * time.Millisecond)

		if mgr.hasActiveP2P() {
			t.Fatal("wan_p2p promotion MUST be rejected in critical section when p2pMode switched to lan_only")
		}
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		if st.TransportPath != string(p2p.TransportRelay) {
			t.Fatalf("expected transport_path to remain relay, got %q", st.TransportPath)
		}
	})
}

func TestBothSymmetricNATShortCircuitsWithoutPunching(t *testing.T) {
	t.Cleanup(resetCachedLANInterfaces)

	hub := newMemUDPHub()
	// Two STUN servers report the same public IPv4 with DIFFERENT ports -> NATSymmetric.
	startMockSTUNServer(t, hub, "198.51.100.60", 3478, &net.UDPAddr{IP: net.ParseIP("203.0.113.60").To4(), Port: 51001})
	startMockSTUNServer(t, hub, "198.51.100.61", 3478, &net.UDPAddr{IP: net.ParseIP("203.0.113.60").To4(), Port: 51002})

	mobileID := newTestEd25519Identity(t, "test-mobile-bothsym")
	pcID := newTestEd25519Identity(t, "test-pc-bothsym")
	// PC reports NATSymmetric and only public srflx (no LAN candidate).
	srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "")
	srv.pcSrflx = "203.0.113.88"
	srv.respNATType.Store(p2p.NATSymmetric)

	setCachedNetworkState(nil, "def=rmnet0|rmnet0=100.64.60.1")

	mgr := newRelayTunnelManager(relayClientConfig{
		PCFP:        pcID.SPKIFP,
		P2PMode:     p2p.ModeAuto,
		STUNServers: []string{"198.51.100.60:3478", "198.51.100.61:3478"},
	}, mobileID, nil, 1, nil)
	tm := fastTestTimings()
	// Keep PunchTimeout intentionally long (4s) to prove client short-circuits immediately without punching!
	tm.PunchTimeout = 4 * time.Second
	mgr.p2pTiming = tm
	mgr.p2pSTUNOpts = fastTestSTUNOpts()
	defer mgr.Close()

	var clientPort atomic.Int32
	clientPort.Store(43800)
	mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
		return hub.listen("203.0.113.60", int(clientPort.Add(1))), nil
	}
	mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
		cliSess, srvSess := newP2PTestYamuxPair(t)
		srv.attachYamux(srvSess)
		return cliSess, nil, nil, nil, "", nil
	}

	start := time.Now()
	mgr.Start()

	waitUntil(t, 1500*time.Millisecond, "both-symmetric NAT short-circuit suppression", func() bool {
		mgr.mu.Lock()
		suppressed := mgr.p2pPCUnsupported
		active := mgr.p2pUpgradeActive
		fp := mgr.p2pNetFingerprint
		mgr.mu.Unlock()
		return suppressed && !active && fp == "def=rmnet0|rmnet0=100.64.60.1"
	})
	if elapsed := time.Since(start); elapsed > 1200*time.Millisecond {
		t.Fatalf("both-symmetric NAT should short-circuit without 4s punch window, took %v", elapsed)
	}
	if mgr.hasActiveP2P() {
		t.Fatal("must stay on relay when both sides are symmetric NAT with no LAN targets")
	}
}

func TestUpgradeFailureAnchorsFingerprintPreservingBackoff(t *testing.T) {
	t.Cleanup(resetCachedLANInterfaces)

	hub := newMemUDPHub()
	mobileID := newTestEd25519Identity(t, "test-mobile-anchor")
	pcID := newTestEd25519Identity(t, "test-pc-anchor")
	srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.95")
	srv.declineCode.Store("busy") // Triggers recordP2PUpgradeFailureLocked(netFP).

	lanAddrs := []p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.96"}}
	wantFP := "def=wlan0|wlan0=192.168.50.96"
	setCachedNetworkState(lanAddrs, wantFP)

	mgr := newRelayTunnelManager(relayClientConfig{
		PCFP:    pcID.SPKIFP,
		P2PMode: p2p.ModeLANOnly,
	}, mobileID, nil, 1, nil)
	tm := fastTestTimings()
	tm.RetryBaseBackoff = 10 * time.Second
	tm.RetryMaxBackoff = 20 * time.Second
	mgr.p2pTiming = tm
	defer mgr.Close()

	var clientPort atomic.Int32
	clientPort.Store(43900)
	mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
		return hub.listen("192.168.50.96", int(clientPort.Add(1))), nil
	}
	mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
		cliSess, srvSess := newP2PTestYamuxPair(t)
		srv.attachYamux(srvSess)
		return cliSess, nil, nil, nil, "", nil
	}

	mgr.Start()

	waitUntil(t, 3*time.Second, "first upgrade failure anchored fingerprint and armed backoff", func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.p2pFailureCount == 1 &&
			mgr.p2pNetFingerprint == wantFP &&
			mgr.p2pBackoffUntil.After(time.Now().Add(5*time.Second))
	})

	// Routine explicit PokeNetwork on the SAME Wi-Fi fingerprint must NOT falsely reset backoff!
	mgr.PokeNetwork("available")
	time.Sleep(150 * time.Millisecond)

	mgr.mu.Lock()
	failCount := mgr.p2pFailureCount
	backoffUntil := mgr.p2pBackoffUntil
	mgr.mu.Unlock()
	if failCount != 1 || !backoffUntil.After(time.Now().Add(5*time.Second)) {
		t.Fatalf("routine same-network PokeNetwork cleared failure backoff: failCount=%d remaining=%v", failCount, time.Until(backoffUntil))
	}
	if got := srv.negotiateCount.Load(); got != 1 {
		t.Fatalf("expected no premature negotiate retry during backoff, got %d", got)
	}
}

func TestP2PBackgroundPowerSavingGraceAndForegroundResume(t *testing.T) {
	t.Run("within_grace_period_upgrade_still_allowed", func(t *testing.T) {
		t.Cleanup(func() {
			resetCachedLANInterfaces()
			resetDefaultP2PPolicyForTest()
		})

		hub := newMemUDPHub()
		mobileID := newTestEd25519Identity(t, "test-mobile-bggrace")
		pcID := newTestEd25519Identity(t, "test-pc-bggrace")
		srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "192.168.50.100")

		setCachedNetworkState([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.101"}}, "def=wlan0|wlan0=192.168.50.101")

		mgr := newRelayTunnelManager(relayClientConfig{
			PCFP:    pcID.SPKIFP,
			P2PMode: p2p.ModeLANOnly,
		}, mobileID, nil, 1, nil)
		tm := fastTestTimings()
		tm.UpgradeDelay = 40 * time.Millisecond
		tm.BackgroundGracePeriod = 500 * time.Millisecond
		mgr.p2pTiming = tm
		defer mgr.Close()

		var clientPort atomic.Int32
		clientPort.Store(44000)
		mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
			return hub.listen("192.168.50.101", int(clientPort.Add(1))), nil
		}
		mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
			cliSess, srvSess := newP2PTestYamuxPair(t)
			srv.attachYamux(srvSess)
			return cliSess, nil, nil, nil, "", nil
		}

		// Brief switch to background (< BackgroundGracePeriod) must NOT block P2P upgrade.
		mgr.SetForeground(false)
		mgr.Start()

		waitUntil(t, 3*time.Second, "upgrade succeeds within background grace period", func() bool {
			return mgr.hasActiveP2P()
		})
	})

	t.Run("deep_background_pauses_probing_and_foreground_resumes", func(t *testing.T) {
		t.Cleanup(func() {
			resetCachedLANInterfaces()
			resetDefaultP2PPolicyForTest()
		})

		hub := newMemUDPHub()
		stun := startMockSTUNServer(t, hub, "198.51.100.70", 3478, nil)
		startMockSTUNServer(t, hub, "198.51.100.71", 3478, nil)
		mobileID := newTestEd25519Identity(t, "test-mobile-deepbg")
		pcID := newTestEd25519Identity(t, "test-pc-deepbg")
		srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "")
		srv.pcSrflx = "203.0.113.91"
		// Initially decline with busy so manager sleeps in retry backoff when entering deep background.
		srv.declineCode.Store("busy")

		setCachedNetworkState(nil, "def=rmnet0|rmnet0=100.64.70.1")

		var statusMu sync.Mutex
		var snap statusSnapshot
		mgr := newRelayTunnelManager(relayClientConfig{
			PCFP:        pcID.SPKIFP,
			P2PMode:     p2p.ModeAuto,
			STUNServers: []string{"198.51.100.70:3478", "198.51.100.71:3478"},
		}, mobileID, nil, 1, func(_ uint64, fn func(*statusSnapshot)) {
			statusMu.Lock()
			fn(&snap)
			statusMu.Unlock()
		})
		tm := fastTestTimings()
		tm.BackgroundGracePeriod = 70 * time.Millisecond
		tm.RetryBaseBackoff = 5 * time.Second
		tm.RetryMaxBackoff = 10 * time.Second
		mgr.p2pTiming = tm
		mgr.p2pSTUNOpts = fastTestSTUNOpts()
		defer mgr.Close()

		var clientPort atomic.Int32
		clientPort.Store(44100)
		mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
			return hub.listen("203.0.113.61", int(clientPort.Add(1))), nil
		}
		mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
			cliSess, srvSess := newP2PTestYamuxPair(t)
			srv.attachYamux(srvSess)
			return cliSess, nil, nil, nil, "", nil
		}

		mgr.Start()

		// Wait for initial negotiate failure to arm backoff.
		waitUntil(t, 3*time.Second, "initial negotiate failure before entering background", func() bool {
			return srv.negotiateCount.Load() >= 1
		})

		// Enter background and wait past BackgroundGracePeriod (70ms) -> enters deep background.
		mgr.SetForeground(false)
		waitUntil(t, 2*time.Second, "enter deep background after grace period", func() bool {
			mgr.mu.Lock()
			defer mgr.mu.Unlock()
			return mgr.p2pInDeepBackground && !mgr.p2pUpgradeActive
		})

		// Allow PC to accept P2P and change network fingerprint while in deep background:
		// deep background MUST suppress all new STUN/negotiate wakeups!
		srv.declineCode.Store("")
		negBefore := srv.negotiateCount.Load()
		stunBefore := stun.hits.Load()

		setCachedNetworkState(nil, "def=rmnet0|rmnet0=100.64.70.2")
		mgr.PokeNetwork("link_props")
		time.Sleep(180 * time.Millisecond)

		if srv.negotiateCount.Load() != negBefore || stun.hits.Load() != stunBefore {
			t.Fatalf("deep background must suppress STUN & negotiate probes: neg %d->%d stun %d->%d",
				negBefore, srv.negotiateCount.Load(), stunBefore, stun.hits.Load())
		}

		// Return to foreground -> MUST immediately resume P2P upgrade to wan_p2p!
		mgr.SetForeground(true)
		waitUntil(t, 5*time.Second, "foreground resume triggers immediate wan_p2p upgrade", func() bool {
			statusMu.Lock()
			st := snap
			statusMu.Unlock()
			return st.TransportPath == string(p2p.TransportWANP2P) && st.P2PRTTMs > 0
		})

		// Entering deep background while P2P is already active MUST NOT force-kill the active QUIC link.
		mgr.SetForeground(false)
		waitUntil(t, 2*time.Second, "enter deep background with active wan_p2p", func() bool {
			mgr.mu.Lock()
			defer mgr.mu.Unlock()
			return mgr.p2pInDeepBackground
		})
		if !mgr.hasActiveP2P() {
			t.Fatal("entering deep background must not force-kill an already established active P2P connection")
		}

		// If the active P2P link drops while in deep background, fallback to Relay must NOT re-probe P2P
		// until returning to foreground!
		negWhileBG := srv.negotiateCount.Load()
		srv.dropActiveQUIC()
		waitUntil(t, 3*time.Second, "deep background fallback stays on relay", func() bool {
			statusMu.Lock()
			st := snap
			statusMu.Unlock()
			return !mgr.hasActiveP2P() && st.State == "running" && st.TransportPath == string(p2p.TransportRelay)
		})
		time.Sleep(160 * time.Millisecond)
		if got := srv.negotiateCount.Load(); got != negWhileBG {
			t.Fatalf("deep background must not re-probe P2P after fallback: neg %d->%d", negWhileBG, got)
		}

		// Returning to foreground again (clear short-lived backoff via network switch or force) resumes upgrade.
		mgr.mu.Lock()
		mgr.p2pBackoffUntil = time.Time{}
		mgr.mu.Unlock()
		mgr.SetForeground(true)
		waitUntil(t, 5*time.Second, "second foreground resume re-upgrades to wan_p2p", func() bool {
			return mgr.hasActiveP2P()
		})
	})

	t.Run("stale_bg_timer_generation_ignored_on_quick_toggle", func(t *testing.T) {
		t.Cleanup(func() {
			resetCachedLANInterfaces()
			resetDefaultP2PPolicyForTest()
		})

		mgr := newRelayTunnelManager(relayClientConfig{P2PMode: p2p.ModeAuto}, nil, nil, 1, nil)
		tm := fastTestTimings()
		tm.BackgroundGracePeriod = 140 * time.Millisecond
		mgr.p2pTiming = tm
		defer mgr.Close()

		// Arm gen-1 background timer (would fire around T+140ms).
		mgr.SetForeground(false)
		time.Sleep(60 * time.Millisecond)

		// Quickly return to foreground (invalidating gen-1), then go back to background
		// (arming gen-3, which must not fire until ~T+210ms).
		mgr.SetForeground(true)
		time.Sleep(15 * time.Millisecond)
		mgr.SetForeground(false)

		// At ~T+160ms (past gen-1's deadline, well before gen-3's deadline), deep background MUST still be false.
		time.Sleep(85 * time.Millisecond)
		mgr.mu.Lock()
		deepBeforeNewGrace := mgr.p2pInDeepBackground
		mgr.mu.Unlock()
		if deepBeforeNewGrace {
			t.Fatal("stale background timer generation prematurely triggered deep background")
		}

		// Once gen-3 expires, deep background MUST become true.
		waitUntil(t, 500*time.Millisecond, "new background timer generation enters deep background", func() bool {
			mgr.mu.Lock()
			defer mgr.mu.Unlock()
			return mgr.p2pInDeepBackground
		})
	})

	t.Run("sync_global_policy_closes_startup_race_window", func(t *testing.T) {
		t.Cleanup(func() {
			resetCachedLANInterfaces()
			resetDefaultP2PPolicyForTest()
		})

		var statusMu sync.Mutex
		var snap statusSnapshot
		mgr := newRelayTunnelManager(relayClientConfig{}, nil, nil, 1, func(_ uint64, fn func(*statusSnapshot)) {
			statusMu.Lock()
			fn(&snap)
			statusMu.Unlock()
		})
		tm := fastTestTimings()
		tm.BackgroundGracePeriod = 60 * time.Millisecond
		mgr.p2pTiming = tm
		defer mgr.Close()

		// Simulate tsnet_set_p2p_mode + tsnet_set_foreground firing between manager creation and publication.
		setDefaultP2PPolicy(p2p.ModeLANOnly, nil)
		setDefaultForeground(false)
		mgr.SyncGlobalPolicy()

		if got := mgr.P2PMode(); got != p2p.ModeLANOnly {
			t.Fatalf("SyncGlobalPolicy failed to sync p2pMode: got %q want lan_only", got)
		}
		statusMu.Lock()
		gotSnapMode := snap.P2PMode
		statusMu.Unlock()
		if gotSnapMode != string(p2p.ModeLANOnly) {
			t.Fatalf("SyncGlobalPolicy failed to publish statusSnapshot.P2PMode: got %q", gotSnapMode)
		}
		waitUntil(t, 500*time.Millisecond, "SyncGlobalPolicy armed background grace timer", func() bool {
			mgr.mu.Lock()
			defer mgr.mu.Unlock()
			return mgr.p2pInDeepBackground
		})
	})
}

func TestP2PModeLiveSwitchAndStatusSnapshot(t *testing.T) {
	t.Cleanup(func() {
		resetCachedLANInterfaces()
		resetDefaultP2PPolicyForTest()
	})

	// 1. Validate applyP2PModeString rejects empty/invalid strings and accepts case-insensitive modes.
	if _, ok := applyP2PModeString(""); ok {
		t.Fatal("empty p2p mode must be rejected")
	}
	if _, ok := applyP2PModeString("invalid_mode"); ok {
		t.Fatal("invalid p2p mode must be rejected")
	}
	if parsed, ok := applyP2PModeString("  LAN_ONLY "); !ok || parsed != p2p.ModeLANOnly {
		t.Fatalf("expected ModeLANOnly, got %q ok=%v", parsed, ok)
	}
	resetDefaultP2PPolicyForTest()

	hub := newMemUDPHub()
	stun := startMockSTUNServer(t, hub, "198.51.100.80", 3478, nil)
	startMockSTUNServer(t, hub, "198.51.100.81", 3478, nil)

	mobileID := newTestEd25519Identity(t, "test-mobile-live")
	pcID := newTestEd25519Identity(t, "test-pc-live")
	srv := newMockP2PServer(t, hub, pcID, mobileID.SPKIFP, "")
	srv.pcSrflx = "203.0.113.92"

	// Start on cellular (0 LAN) in auto mode -> upgrades to wan_p2p with p2p_mode == "auto".
	setCachedNetworkState(nil, "def=rmnet0|rmnet0=100.64.80.1")

	var statusMu sync.Mutex
	var snap statusSnapshot
	mgr := newRelayTunnelManager(relayClientConfig{
		PCFP:        pcID.SPKIFP,
		P2PMode:     p2p.ModeAuto,
		STUNServers: []string{"198.51.100.80:3478", "198.51.100.81:3478"},
	}, mobileID, nil, 1, func(_ uint64, fn func(*statusSnapshot)) {
		statusMu.Lock()
		fn(&snap)
		statusMu.Unlock()
	})
	mgr.p2pTiming = fastTestTimings()
	mgr.p2pSTUNOpts = fastTestSTUNOpts()
	defer mgr.Close()

	var clientPort atomic.Int32
	clientPort.Store(44200)
	var clientIP atomic.Value
	clientIP.Store("203.0.113.62")
	mgr.p2pListenUDPFn = func() (net.PacketConn, error) {
		return hub.listen(clientIP.Load().(string), int(clientPort.Add(1))), nil
	}
	mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
		cliSess, srvSess := newP2PTestYamuxPair(t)
		srv.attachYamux(srvSess)
		return cliSess, nil, nil, nil, "", nil
	}

	mgr.Start()

	waitUntil(t, 5*time.Second, "auto mode upgrades to wan_p2p with p2p_mode=auto", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return st.TransportPath == string(p2p.TransportWANP2P) &&
			st.P2PMode == string(p2p.ModeAuto) &&
			st.P2PRTTMs > 0
	})

	// 2. Live switch auto -> off: immediately drops active P2P back to relay and publishes p2p_mode == "off".
	mgr.SetP2PMode(p2p.ModeOff)
	waitUntil(t, 3*time.Second, "switch to off drops P2P and updates p2p_mode=off", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return !mgr.hasActiveP2P() &&
			st.State == "running" &&
			st.TransportPath == string(p2p.TransportRelay) &&
			st.P2PMode == string(p2p.ModeOff) &&
			st.P2PRTTMs == 0
	})

	// Invalid mode passed to SetP2PMode must be ignored.
	mgr.SetP2PMode(p2p.Mode("bogus"))
	if got := mgr.P2PMode(); got != p2p.ModeOff {
		t.Fatalf("invalid SetP2PMode must be ignored, got %q", got)
	}

	// 3. Join Wi-Fi LAN and live switch off -> lan_only: upgrades to lan_p2p with 0 new STUN packets & p2p_mode == "lan_only".
	srv.mu.Lock()
	srv.pcIP = "192.168.50.110"
	srv.mu.Unlock()
	clientIP.Store("192.168.50.111")
	setCachedNetworkState([]p2p.InterfaceAddr{{Name: "wlan0", IP: "192.168.50.111"}}, "def=wlan0|wlan0=192.168.50.111")
	stunBefore := stun.hits.Load()

	mgr.SetP2PMode(p2p.ModeLANOnly)
	waitUntil(t, 5*time.Second, "switch to lan_only upgrades to lan_p2p with p2p_mode=lan_only", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return st.TransportPath == string(p2p.TransportLANP2P) &&
			st.P2PMode == string(p2p.ModeLANOnly) &&
			st.P2PRTTMs > 0
	})
	if got := stun.hits.Load(); got != stunBefore {
		t.Fatalf("lan_only switch must send 0 new STUN packets, got %d -> %d", stunBefore, got)
	}

	// 4. Live switch lan_only -> auto: preserves active lan_p2p and updates p2p_mode == "auto".
	mgr.SetP2PMode(p2p.ModeAuto)
	waitUntil(t, 2*time.Second, "switch to auto publishes p2p_mode=auto", func() bool {
		statusMu.Lock()
		st := snap
		statusMu.Unlock()
		return st.P2PMode == string(p2p.ModeAuto) && st.TransportPath == string(p2p.TransportLANP2P)
	})

	// Verify JSON serialization exposes exact "p2p_mode" key.
	statusMu.Lock()
	rawJSON, err := json.Marshal(snap)
	statusMu.Unlock()
	if err != nil {
		t.Fatalf("marshal statusSnapshot: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshal statusSnapshot: %v", err)
	}
	if decoded["p2p_mode"] != "auto" || decoded["transport_path"] != "lan_p2p" {
		t.Fatalf("unexpected serialized status JSON: %s", string(rawJSON))
	}
}

