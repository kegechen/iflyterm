package p2p

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
)

func mustGenerateEd25519Cert(t *testing.T, cn string) (tls.Certificate, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	var serial [16]byte
	if _, err := rand.Read(serial[:]); err != nil {
		t.Fatalf("random serial: %v", err)
	}
	serial[0] &= 0x7F
	tmpl := &x509.Certificate{
		SerialNumber:          new(big.Int).SetBytes(serial[:]),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	cert := tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
		Leaf:        leaf,
	}
	return cert, CertSPKIFP(leaf)
}

func TestPunchEncodeDecodeAndAntiReflection(t *testing.T) {
	secretHex, err := GeneratePunchSecret()
	if err != nil {
		t.Fatalf("GeneratePunchSecret: %v", err)
	}
	secret, err := DecodePunchSecret(secretHex)
	if err != nil {
		t.Fatalf("DecodePunchSecret: %v", err)
	}
	attemptHex, err := GenerateAttemptID()
	if err != nil {
		t.Fatalf("GenerateAttemptID: %v", err)
	}
	attemptID, err := DecodeAttemptID(attemptHex)
	if err != nil {
		t.Fatalf("DecodeAttemptID: %v", err)
	}

	raw, err := EncodePunch(secret, DirClientToServer, attemptID, FlagPunchReq, nil)
	if err != nil {
		t.Fatalf("EncodePunch: %v", err)
	}
	if len(raw) != PunchPacketLen {
		t.Fatalf("unexpected punch len: got %d want %d", len(raw), PunchPacketLen)
	}

	// Verify RFC 7983 first-byte isolation: strictly outside STUN [0..3] and QUIC [64..255].
	if raw[0] < 16 || raw[0] > 63 {
		t.Fatalf("punch first byte 0x%02x must be in [16..63]", raw[0])
	}
	if IsSTUNPacket(raw) {
		t.Fatal("punch packet must never match IsSTUNPacket")
	}
	if IsQUICPacket(raw) {
		t.Fatal("punch packet must never match IsQUICPacket")
	}
	if !IsPunchPacket(raw) {
		t.Fatal("punch packet must match IsPunchPacket")
	}

	// Normal verification succeeds.
	decoded, err := DecodeAndVerifyPunch(raw, secret, DirClientToServer, attemptID)
	if err != nil {
		t.Fatalf("DecodeAndVerifyPunch: %v", err)
	}
	if decoded.Dir != DirClientToServer || decoded.AttemptID != attemptID || decoded.IsAck() {
		t.Fatalf("unexpected decoded packet: %+v", decoded)
	}

	// Reflection attack (wrong direction) must fail.
	if _, err := DecodeAndVerifyPunch(raw, secret, DirServerToClient, attemptID); !errors.Is(err, ErrPunchDirMismatch) {
		t.Fatalf("expected ErrPunchDirMismatch on reflected packet, got %v", err)
	}

	// Attempt ID mismatch must fail.
	wrongAttempt := attemptID
	wrongAttempt[0] ^= 0xFF
	if _, err := DecodeAndVerifyPunch(raw, secret, DirClientToServer, wrongAttempt); !errors.Is(err, ErrPunchAttemptMismatch) {
		t.Fatalf("expected ErrPunchAttemptMismatch, got %v", err)
	}

	// Tampering with any byte in payload or MAC must fail authentication.
	for _, idx := range []int{4, 10, 21, 25, 34, 49} {
		tampered := append([]byte(nil), raw...)
		tampered[idx] ^= 0x01
		if _, err := DecodeAndVerifyPunch(tampered, secret, DirClientToServer, attemptID); !errors.Is(err, ErrPunchAuthFailed) {
			t.Fatalf("tampered byte %d: expected ErrPunchAuthFailed, got %v", idx, err)
		}
	}

	// Wrong secret must fail.
	otherSecret := append([]byte(nil), secret...)
	otherSecret[0] ^= 0x55
	if _, err := DecodeAndVerifyPunch(raw, otherSecret, DirClientToServer, attemptID); !errors.Is(err, ErrPunchAuthFailed) {
		t.Fatalf("wrong secret: expected ErrPunchAuthFailed, got %v", err)
	}

	// ACK flag round-trip.
	ackRaw, err := EncodePunch(secret, DirServerToClient, attemptID, FlagPunchAck, nil)
	if err != nil {
		t.Fatalf("EncodePunch ACK: %v", err)
	}
	ackDec, err := DecodeAndVerifyPunch(ackRaw, secret, DirServerToClient, attemptID)
	if err != nil || !ackDec.IsAck() {
		t.Fatalf("expected verified ACK, got %+v err=%v", ackDec, err)
	}
}

func TestCandidateFilteringAndSecurityBounds(t *testing.T) {
	raw := []Candidate{
		{Type: CandidateLAN, IP: "127.0.0.1", Port: 5000, Prio: 100},       // loopback
		{Type: CandidateSrflx, IP: "0.0.0.0", Port: 5000, Prio: 100},       // unspecified
		{Type: CandidateSrflx, IP: "0.1.2.3", Port: 5000, Prio: 100},       // 0/8
		{Type: CandidateLAN, IP: "169.254.1.10", Port: 5000, Prio: 100},    // link-local
		{Type: CandidateSrflx, IP: "224.0.0.1", Port: 5000, Prio: 100},     // multicast
		{Type: CandidateSrflx, IP: "240.0.0.1", Port: 5000, Prio: 100},     // reserved
		{Type: CandidateSrflx, IP: "255.255.255.255", Port: 5000, Prio: 1}, // broadcast
		{Type: CandidateSrflx, IP: "100.64.10.20", Port: 5000, Prio: 100},  // CGNAT
		{Type: CandidateSrflx, IP: "198.18.0.1", Port: 5000, Prio: 100},    // Fake-IP
		{Type: CandidateLAN, IP: "203.0.113.10", Port: 5000, Prio: 100},    // public IP disguised as LAN
		{Type: CandidateLAN, IP: "192.168.1.10", Port: 0, Prio: 100},       // port 0
		{Type: CandidateLAN, IP: "192.168.1.10", Port: 70000, Prio: 100},   // port > 65535
		{Type: "relay", IP: "192.168.1.10", Port: 5000, Prio: 100},         // invalid type
		{Type: CandidateSrflx, IP: "::1", Port: 5000, Prio: 100},           // IPv6
		{Type: CandidateSrflx, IP: "192.168.1.10", Port: 54321, Prio: 50},  // dup lower type
		{Type: CandidateLAN, IP: "192.168.1.10", Port: 54321, Prio: 100},   // valid LAN
		{Type: CandidateSrflx, IP: "203.0.113.10", Port: 61234, Prio: 60},  // valid srflx
	}

	got := FilterCandidates(raw, 0)
	if len(got) != 2 {
		t.Fatalf("expected 2 valid candidates, got %d: %+v", len(got), got)
	}
	if got[0].Type != CandidateLAN || got[0].IP != "192.168.1.10" || got[0].Port != 54321 {
		t.Fatalf("unexpected first candidate: %+v", got[0])
	}
	if got[1].Type != CandidateSrflx || got[1].IP != "203.0.113.10" || got[1].Port != 61234 {
		t.Fatalf("unexpected second candidate: %+v", got[1])
	}

	// Verify max candidate cap.
	var many []Candidate
	for i := 1; i <= 20; i++ {
		many = append(many, Candidate{
			Type: CandidateLAN,
			IP:   fmt.Sprintf("192.168.1.%d", i),
			Port: 40000 + i,
			Prio: 100 - i,
		})
	}
	capped := FilterCandidates(many, 0)
	if len(capped) != MaxCandidates {
		t.Fatalf("expected cap at %d, got %d", MaxCandidates, len(capped))
	}

	// Verify virtual adapter filtering in BuildLANCandidates.
	lanCands := BuildLANCandidates([]InterfaceAddr{
		{Name: "Tailscale", IP: "100.64.1.2"},
		{Name: "vEthernet (WSL)", IP: "172.25.0.1"},
		{Name: "Clash", IP: "198.18.0.1"},
		{Name: "Wi-Fi", IP: "192.168.10.20"},
		{Name: "eth0", IP: "10.0.0.5"},
	}, 51000, 4)
	if len(lanCands) != 2 || lanCands[0].IP != "192.168.10.20" || lanCands[1].IP != "10.0.0.5" {
		t.Fatalf("unexpected BuildLANCandidates result: %+v", lanCands)
	}
}

func TestDemuxPacketConnRoutingAndUnauthorizedDrop(t *testing.T) {
	beforeGoroutines := runtime.NumGoroutine()

	srvUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	demux := NewDemuxPacketConn(srvUDP)
	srvAddr := demux.LocalAddr().(*net.UDPAddr)

	sender, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen sender: %v", err)
	}
	defer sender.Close()
	senderAddr := sender.LocalAddr().(*net.UDPAddr)

	// 1) Unauthorized QUIC-like packet (first byte >= 64) must be dropped silently with zero reply.
	fakeQUIC := make([]byte, 64)
	fakeQUIC[0] = 0xC0 // QUIC Long Header
	if _, err := sender.WriteToUDP(fakeQUIC, srvAddr); err != nil {
		t.Fatalf("send unauthorized quic: %v", err)
	}

	// Verify ReadFrom sees timeout (no unauthorized packet delivered).
	_ = demux.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	readBuf := make([]byte, 2048)
	if _, _, err := demux.ReadFrom(readBuf); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expected deadline exceeded for unauthorized QUIC, got %v", err)
	}
	_ = demux.SetReadDeadline(time.Time{})

	// Verify sender received zero reply packets.
	_ = sender.SetReadDeadline(time.Now().Add(60 * time.Millisecond))
	replyBuf := make([]byte, 256)
	if n, _, err := sender.ReadFromUDP(replyBuf); err == nil {
		t.Fatalf("expected zero reply to unauthorized packet, got %d bytes", n)
	}
	if got := demux.Stats().DroppedUnauthorized; got != 1 {
		t.Fatalf("expected DroppedUnauthorized=1, got %d", got)
	}

	// 2) STUN packet routes to STUNChan.
	stunPkt := make([]byte, 20)
	stunPkt[0] = 0x01 // Binding Response class
	stunPkt[1] = 0x01
	copy(stunPkt[4:8], []byte{0x21, 0x12, 0xA4, 0x42})
	if _, err := sender.WriteToUDP(stunPkt, srvAddr); err != nil {
		t.Fatalf("send stun: %v", err)
	}
	select {
	case got := <-demux.STUNChan():
		if !bytes.Equal(got.Data, stunPkt) {
			t.Fatal("STUN packet payload mismatch")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for STUN packet")
	}

	// 3) Punch packet routes to PunchChan.
	secret := make([]byte, 32)
	var attemptID [16]byte
	punchPkt, err := EncodePunch(secret, DirClientToServer, attemptID, FlagPunchReq, nil)
	if err != nil {
		t.Fatalf("EncodePunch: %v", err)
	}
	if _, err := sender.WriteToUDP(punchPkt, srvAddr); err != nil {
		t.Fatalf("send punch: %v", err)
	}
	select {
	case got := <-demux.PunchChan():
		if !bytes.Equal(got.Data, punchPkt) {
			t.Fatal("Punch packet payload mismatch")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for Punch packet")
	}

	// 4) After AllowPeer, QUIC packet is delivered to ReadFrom.
	demux.AllowPeer(senderAddr)
	if !demux.IsPeerAllowed(senderAddr) {
		t.Fatal("expected sender to be allowed")
	}
	if _, err := sender.WriteToUDP(fakeQUIC, srvAddr); err != nil {
		t.Fatalf("send authorized quic: %v", err)
	}
	_ = demux.SetReadDeadline(time.Now().Add(time.Second))
	n, from, err := demux.ReadFrom(readBuf)
	if err != nil {
		t.Fatalf("ReadFrom authorized QUIC: %v", err)
	}
	if !bytes.Equal(readBuf[:n], fakeQUIC) {
		t.Fatal("QUIC payload mismatch")
	}
	if from.(*net.UDPAddr).Port != senderAddr.Port {
		t.Fatalf("unexpected sender port: got %d want %d", from.(*net.UDPAddr).Port, senderAddr.Port)
	}

	// 5) Close is idempotent and exits cleanly without leaking goroutines.
	if err := demux.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := demux.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, _, err := demux.ReadFrom(readBuf); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("ReadFrom after Close: expected net.ErrClosed, got %v", err)
	}

	deadline := time.Now().Add(time.Second)
	for runtime.NumGoroutine() > beforeGoroutines+1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > beforeGoroutines+1 {
		t.Fatalf("possible goroutine leak: before=%d after=%d", beforeGoroutines, after)
	}
}

type chanListener struct {
	ch     chan net.Conn
	addr   net.Addr
	closed chan struct{}
	once   sync.Once
}

func newChanListener(addr net.Addr) *chanListener {
	return &chanListener{
		ch:     make(chan net.Conn, 64),
		addr:   addr,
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

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *chanListener) Addr() net.Addr {
	return l.addr
}

func TestEndToEndPunchQUICmTLSAndHTTPKeepAlive(t *testing.T) {
	srvCert, srvFP := mustGenerateEd25519Cert(t, "test-pc")
	cliCert, cliFP := mustGenerateEd25519Cert(t, "test-mobile")

	srvTLS, err := BuildServerTLSConfig(srvCert, VerifyPeerSPKI(cliFP))
	if err != nil {
		t.Fatalf("BuildServerTLSConfig: %v", err)
	}
	cliTLS, err := BuildClientTLSConfig(cliCert, VerifyPeerSPKI(srvFP))
	if err != nil {
		t.Fatalf("BuildClientTLSConfig: %v", err)
	}

	srvUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen server udp: %v", err)
	}
	cliUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen client udp: %v", err)
	}

	srvDemux := NewDemuxPacketConn(srvUDP)
	defer srvDemux.Close()
	cliDemux := NewDemuxPacketConn(cliUDP)
	defer cliDemux.Close()

	srvAddr := srvDemux.LocalAddr().(*net.UDPAddr)
	cliAddr := cliDemux.LocalAddr().(*net.UDPAddr)

	secretHex, err := GeneratePunchSecret()
	if err != nil {
		t.Fatalf("GeneratePunchSecret: %v", err)
	}
	secret, _ := DecodePunchSecret(secretHex)
	attemptHex, err := GenerateAttemptID()
	if err != nil {
		t.Fatalf("GenerateAttemptID: %v", err)
	}
	attemptID, _ := DecodeAttemptID(attemptHex)

	// Start QUIC server listener on srvDemux before punching, matching production lifecycle.
	srvTr := &quic.Transport{Conn: srvDemux}
	defer srvTr.Close()
	qListener, err := srvTr.Listen(srvTLS, NewQUICConfig())
	if err != nil {
		t.Fatalf("quic listen: %v", err)
	}
	defer qListener.Close()

	cliTr := &quic.Transport{Conn: cliDemux}
	defer cliTr.Close()

	// Run bidirectional PunchSession concurrently on both sides.
	punchCtx, punchCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer punchCancel()

	srvPunch, err := NewPunchSession(PunchConfig{
		Demux:     srvDemux,
		Targets:   []PunchTarget{{Addr: cliAddr, IsLAN: true}},
		Secret:    secret,
		AttemptID: attemptID,
		IsClient:  false,
	})
	if err != nil {
		t.Fatalf("NewPunchSession server: %v", err)
	}
	cliPunch, err := NewPunchSession(PunchConfig{
		Demux:     cliDemux,
		Targets:   []PunchTarget{{Addr: srvAddr, IsLAN: true}},
		Secret:    secret,
		AttemptID: attemptID,
		IsClient:  true,
	})
	if err != nil {
		t.Fatalf("NewPunchSession client: %v", err)
	}

	var (
		srvRes *PunchResult
		cliRes *PunchResult
		srvErr error
		cliErr error
		wg     sync.WaitGroup
	)
	punchStart := time.Now()
	wg.Add(2)
	go func() {
		defer wg.Done()
		srvRes, srvErr = srvPunch.Run(punchCtx)
	}()
	go func() {
		defer wg.Done()
		cliRes, cliErr = cliPunch.Run(punchCtx)
	}()
	wg.Wait()
	if elapsed := time.Since(punchStart); elapsed > time.Second {
		t.Fatalf("local UDP punch took too long (%v); check cancel/wg shutdown order", elapsed)
	}

	if srvErr != nil || cliErr != nil {
		t.Fatalf("punch failed: srvErr=%v cliErr=%v", srvErr, cliErr)
	}
	if srvRes.RemoteAddr.Port != cliAddr.Port || cliRes.RemoteAddr.Port != srvAddr.Port {
		t.Fatalf("unexpected punch winners: srv=%v cli=%v", srvRes.RemoteAddr, cliRes.RemoteAddr)
	}

	// Accept QUIC connection and feed accepted streams into an HTTP/1.1 server via chanListener.
	ln := newChanListener(srvAddr)
	defer ln.Close()

	mux := http.NewServeMux()
	mux.HandleFunc(PingPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Host != SignalHost {
			http.Error(w, "bad host", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write(body)
	})
	httpSrv := &http.Server{Handler: mux}
	go func() { _ = httpSrv.Serve(ln) }()
	defer httpSrv.Close()

	acceptErrCh := make(chan error, 1)
	go func() {
		qConn, err := qListener.Accept(context.Background())
		if err != nil {
			acceptErrCh <- err
			return
		}
		acceptErrCh <- nil
		for {
			st, err := qConn.AcceptStream(context.Background())
			if err != nil {
				return
			}
			select {
			case ln.ch <- NewQUICStreamConn(qConn, st):
			case <-ln.closed:
				_ = NewQUICStreamConn(qConn, st).Close()
				return
			}
		}
	}()

	// Dial QUIC on the SAME cliDemux socket using the winning punched address.
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer dialCancel()
	cliQConn, err := cliTr.Dial(dialCtx, cliRes.RemoteAddr, cliTLS, NewQUICConfig())
	if err != nil {
		t.Fatalf("quic dial: %v", err)
	}
	defer cliQConn.CloseWithError(0, "test done")

	if err := <-acceptErrCh; err != nil {
		t.Fatalf("quic accept: %v", err)
	}

	// Build standard net/http client backed by QUICStreamConn (HTTP/1.1 Keep-Alive + concurrent streams).
	var openedConns sync.Map
	httpClient := &http.Client{
		Transport: &http.Transport{
			MaxIdleConns:        16,
			MaxIdleConnsPerHost: 16,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				st, err := cliQConn.OpenStreamSync(ctx)
				if err != nil {
					return nil, err
				}
				sc := NewQUICStreamConn(cliQConn, st)
				openedConns.Store(st.StreamID(), sc)
				return sc, nil
			},
		},
		Timeout: 5 * time.Second,
	}
	defer httpClient.CloseIdleConnections()

	// 1) Run 1-RTT HTTP/1.1 ping probe.
	pingReq, _ := http.NewRequest(http.MethodGet, "http://"+SignalHost+PingPath, nil)
	pingResp, err := httpClient.Do(pingReq)
	if err != nil {
		t.Fatalf("ping request: %v", err)
	}
	pingBody, _ := io.ReadAll(pingResp.Body)
	pingResp.Body.Close()
	if pingResp.StatusCode != http.StatusOK || string(pingBody) != `{"ok":true}` {
		t.Fatalf("unexpected ping response: status=%d body=%q", pingResp.StatusCode, string(pingBody))
	}

	// 2) Run concurrent HTTP/1.1 Keep-Alive requests across multiple QUIC streams.
	const workers = 8
	const iters = 4
	errCh := make(chan error, workers*iters)
	var reqWG sync.WaitGroup
	for w := 0; w < workers; w++ {
		reqWG.Add(1)
		go func(id int) {
			defer reqWG.Done()
			for i := 0; i < iters; i++ {
				payload := fmt.Sprintf("worker-%d-iter-%d-%s", id, i, hex.EncodeToString([]byte{byte(id), byte(i)}))
				resp, err := httpClient.Post("http://"+SignalHost+"/echo", "text/plain", bytes.NewBufferString(payload))
				if err != nil {
					errCh <- err
					return
				}
				got, rerr := io.ReadAll(resp.Body)
				resp.Body.Close()
				if rerr != nil {
					errCh <- rerr
					return
				}
				if resp.StatusCode != http.StatusOK || string(got) != payload {
					errCh <- fmt.Errorf("echo mismatch: status=%d got=%q want=%q", resp.StatusCode, string(got), payload)
					return
				}
			}
		}(w)
	}
	reqWG.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent HTTP over QUIC failed: %v", err)
	}

	// 3) Verify QUICStreamConn.LocalAddr/RemoteAddr and Close() triggering CancelRead(0) on peer.
	stCli, err := cliQConn.OpenStreamSync(context.Background())
	if err != nil {
		t.Fatalf("open stream for cancel test: %v", err)
	}
	sc := NewQUICStreamConn(cliQConn, stCli)
	if sc.LocalAddr().String() != cliQConn.LocalAddr().String() {
		t.Fatalf("LocalAddr mismatch: got %v want %v", sc.LocalAddr(), cliQConn.LocalAddr())
	}
	if sc.RemoteAddr().String() != cliQConn.RemoteAddr().String() {
		t.Fatalf("RemoteAddr mismatch: got %v want %v", sc.RemoteAddr(), cliQConn.RemoteAddr())
	}
	// Write a partial HTTP request line so the stream is opened on the peer, then immediately Close()
	// which must call CancelRead(0) + Close() cleanly without hanging.
	if _, err := sc.Write([]byte("GET /echo HTTP/1.1\r\nHost: " + SignalHost + "\r\n\r\n")); err != nil {
		t.Fatalf("write stream: %v", err)
	}
	if err := sc.Close(); err != nil {
		t.Fatalf("QUICStreamConn.Close: %v", err)
	}
	// Subsequent Read after CancelRead(0) must return an error immediately (not block).
	if _, err := sc.Read(make([]byte, 16)); err == nil {
		t.Fatal("expected error reading from QUICStreamConn after Close/CancelRead(0)")
	}
}

func TestCancelReadNotifiesPeerWriteStopSending(t *testing.T) {
	srvCert, srvFP := mustGenerateEd25519Cert(t, "test-pc")
	cliCert, cliFP := mustGenerateEd25519Cert(t, "test-mobile")

	srvTLS, err := BuildServerTLSConfig(srvCert, VerifyPeerSPKI(cliFP))
	if err != nil {
		t.Fatalf("BuildServerTLSConfig: %v", err)
	}
	cliTLS, err := BuildClientTLSConfig(cliCert, VerifyPeerSPKI(srvFP))
	if err != nil {
		t.Fatalf("BuildClientTLSConfig: %v", err)
	}

	srvUDP, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	cliUDP, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	srvDemux := NewDemuxPacketConn(srvUDP)
	defer srvDemux.Close()
	cliDemux := NewDemuxPacketConn(cliUDP)
	defer cliDemux.Close()

	srvAddr := srvDemux.LocalAddr().(*net.UDPAddr)
	cliAddr := cliDemux.LocalAddr().(*net.UDPAddr)
	srvDemux.AllowPeer(cliAddr)
	cliDemux.AllowPeer(srvAddr)

	srvTr := &quic.Transport{Conn: srvDemux}
	defer srvTr.Close()
	qListener, err := srvTr.Listen(srvTLS, NewQUICConfig())
	if err != nil {
		t.Fatalf("quic listen: %v", err)
	}
	defer qListener.Close()

	peerWriteErrCh := make(chan error, 1)
	go func() {
		qConn, err := qListener.Accept(context.Background())
		if err != nil {
			peerWriteErrCh <- err
			return
		}
		st, err := qConn.AcceptStream(context.Background())
		if err != nil {
			peerWriteErrCh <- err
			return
		}
		buf := make([]byte, 4)
		_, _ = io.ReadFull(st, buf)
		// Keep writing until peer's CancelRead(0) triggers STOP_SENDING error.
		payload := bytes.Repeat([]byte("A"), 16*1024)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, werr := st.Write(payload); werr != nil {
				peerWriteErrCh <- werr
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		peerWriteErrCh <- errors.New("server write was not interrupted by STOP_SENDING")
	}()

	cliTr := &quic.Transport{Conn: cliDemux}
	defer cliTr.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cliQConn, err := cliTr.Dial(ctx, srvAddr, cliTLS, NewQUICConfig())
	if err != nil {
		t.Fatalf("quic dial: %v", err)
	}
	defer cliQConn.CloseWithError(0, "done")

	st, err := cliQConn.OpenStreamSync(ctx)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	sc := NewQUICStreamConn(cliQConn, st)
	if _, err := sc.Write([]byte("ping")); err != nil {
		t.Fatalf("write: %v", err)
	}
	// Close sends CancelRead(0) (STOP_SENDING) + FIN.
	if err := sc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	var se *quic.StreamError
	select {
	case werr := <-peerWriteErrCh:
		if !errors.As(werr, &se) {
			t.Fatalf("expected peer write to receive quic.StreamError (STOP_SENDING), got %T: %v", werr, werr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for peer write to observe STOP_SENDING")
	}
}

func TestNegotiateRequestValidationAndMode(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Mode
		ok   bool
	}{
		{"auto", ModeAuto, true},
		{" LAN_ONLY ", ModeLANOnly, true},
		{"OFF", ModeOff, true},
		{"invalid", Mode("invalid"), false},
	} {
		got, ok := ParseMode(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("ParseMode(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}

	attemptID, _ := GenerateAttemptID()
	secret, _ := GeneratePunchSecret()
	req := &NegotiateRequest{
		ProtoVer:    ProtoVersion,
		AttemptID:   attemptID,
		PunchSecret: secret,
		ALPN:        ALPN,
		Mode:        ModeAuto,
	}
	if err := ValidateNegotiateRequest(req); err != nil {
		t.Fatalf("valid NegotiateRequest rejected: %v", err)
	}
	reqEmptyMode := *req
	reqEmptyMode.Mode = ""
	if err := ValidateNegotiateRequest(&reqEmptyMode); err != nil {
		t.Fatalf("empty Mode should normalize to ModeAuto, got err=%v", err)
	}
	if reqEmptyMode.Mode != ModeAuto {
		t.Fatalf("expected empty Mode to normalize to %q, got %q", ModeAuto, reqEmptyMode.Mode)
	}
	reqBad := *req
	reqBad.Mode = ModeOff
	if err := ValidateNegotiateRequest(&reqBad); err == nil {
		t.Fatal("expected ModeOff NegotiateRequest to be rejected")
	}
}

func TestQUICmTLSRejectsWrongCertificate(t *testing.T) {
	srvCert, srvFP := mustGenerateEd25519Cert(t, "test-pc")
	_, expectedCliFP := mustGenerateEd25519Cert(t, "authorized-mobile")
	wrongCliCert, _ := mustGenerateEd25519Cert(t, "untrusted-mobile")

	srvTLS, err := BuildServerTLSConfig(srvCert, VerifyPeerSPKI(expectedCliFP))
	if err != nil {
		t.Fatalf("BuildServerTLSConfig: %v", err)
	}
	wrongCliTLS, err := BuildClientTLSConfig(wrongCliCert, VerifyPeerSPKI(srvFP))
	if err != nil {
		t.Fatalf("BuildClientTLSConfig: %v", err)
	}

	srvUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen server udp: %v", err)
	}
	cliUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen client udp: %v", err)
	}
	srvDemux := NewDemuxPacketConn(srvUDP)
	defer srvDemux.Close()
	cliDemux := NewDemuxPacketConn(cliUDP)
	defer cliDemux.Close()

	srvAddr := srvDemux.LocalAddr().(*net.UDPAddr)
	cliAddr := cliDemux.LocalAddr().(*net.UDPAddr)
	srvDemux.AllowPeer(cliAddr)
	cliDemux.AllowPeer(srvAddr)

	srvTr := &quic.Transport{Conn: srvDemux}
	defer srvTr.Close()
	qListener, err := srvTr.Listen(srvTLS, NewQUICConfig())
	if err != nil {
		t.Fatalf("quic listen: %v", err)
	}
	defer qListener.Close()

	srvAcceptCh := make(chan *quic.Conn, 1)
	go func() {
		if c, err := qListener.Accept(context.Background()); err == nil {
			srvAcceptCh <- c
		}
	}()

	cliTr := &quic.Transport{Conn: cliDemux}
	defer cliTr.Close()

	// Case 1: Untrusted client certificate.
	// In TLS 1.3 QUIC, client Dial may return after sending the client Certificate flight
	// before the server's CRYPTO_ERROR (bad_certificate) CONNECTION_CLOSE arrives; the
	// server must never accept the connection and the client connection must terminate promptly.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if conn, err := cliTr.Dial(ctx, srvAddr, wrongCliTLS, NewQUICConfig()); err == nil {
		defer conn.CloseWithError(0, "cleanup")
		select {
		case <-conn.Context().Done():
			// Expected: server rejected untrusted client cert with TLS alert.
		case <-time.After(time.Second):
			t.Fatal("expected server to reject untrusted client cert and close QUIC connection")
		}
	}
	select {
	case accepted := <-srvAcceptCh:
		_ = accepted.CloseWithError(0, "unexpected")
		t.Fatal("server must never accept untrusted client certificate")
	case <-time.After(80 * time.Millisecond):
	}

	// Case 2: Untrusted server certificate (client pins wrong server SPKI) -> Dial must fail directly.
	_, wrongSrvFP := mustGenerateEd25519Cert(t, "other-pc")
	validCliCert, _ := mustGenerateEd25519Cert(t, "valid-mobile")
	badPinCliTLS, err := BuildClientTLSConfig(validCliCert, VerifyPeerSPKI(wrongSrvFP))
	if err != nil {
		t.Fatalf("BuildClientTLSConfig: %v", err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	if conn, err := cliTr.Dial(ctx2, srvAddr, badPinCliTLS, NewQUICConfig()); err == nil {
		_ = conn.CloseWithError(0, "unexpected")
		t.Fatal("expected client Dial to immediately reject mismatched server SPKI")
	}
}

func TestPunchLANPreferWindow(t *testing.T) {
	cliUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen client udp: %v", err)
	}
	cliDemux := NewDemuxPacketConn(cliUDP)
	defer cliDemux.Close()
	cliAddr := cliDemux.LocalAddr().(*net.UDPAddr)

	wanPeer, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen wan peer: %v", err)
	}
	defer wanPeer.Close()

	lanPeer, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen lan peer: %v", err)
	}
	defer lanPeer.Close()

	secretHex, _ := GeneratePunchSecret()
	secret, _ := DecodePunchSecret(secretHex)
	attemptHex, _ := GenerateAttemptID()
	attemptID, _ := DecodeAttemptID(attemptHex)

	wanAddr := wanPeer.LocalAddr().(*net.UDPAddr)
	lanAddr := lanPeer.LocalAddr().(*net.UDPAddr)

	// Subtest 1: WAN ACK arrives first, LAN ACK arrives within LANPreferWindow -> LAN wins.
	sess1, err := NewPunchSession(PunchConfig{
		Demux: cliDemux,
		Targets: []PunchTarget{
			{Addr: wanAddr, IsLAN: false},
			{Addr: lanAddr, IsLAN: true},
		},
		Secret:          secret,
		AttemptID:       attemptID,
		IsClient:        true,
		LANPreferWindow: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewPunchSession: %v", err)
	}

	ackFromWAN, err := EncodePunch(secret, DirServerToClient, attemptID, FlagPunchAck, nil)
	if err != nil {
		t.Fatalf("EncodePunch WAN: %v", err)
	}
	ackFromLAN, err := EncodePunch(secret, DirServerToClient, attemptID, FlagPunchAck, nil)
	if err != nil {
		t.Fatalf("EncodePunch LAN: %v", err)
	}
	go func() {
		time.Sleep(15 * time.Millisecond)
		_, _ = wanPeer.WriteToUDP(ackFromWAN, cliAddr)
		time.Sleep(40 * time.Millisecond)
		_, _ = lanPeer.WriteToUDP(ackFromLAN, cliAddr)
	}()

	ctx1, cancel1 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel1()
	res1, err := sess1.Run(ctx1)
	if err != nil {
		t.Fatalf("PunchSession.Run (LAN overtakes WAN): %v", err)
	}
	if res1.RemoteAddr.Port != lanAddr.Port || !res1.IsLAN {
		t.Fatalf("expected LAN to win inside LANPreferWindow, got %+v", res1)
	}

	// Subtest 2: Only WAN ACK arrives -> PunchSession waits LANPreferWindow then falls back to WAN.
	cliUDP2, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen client2 udp: %v", err)
	}
	cliDemux2 := NewDemuxPacketConn(cliUDP2)
	defer cliDemux2.Close()
	cliAddr2 := cliDemux2.LocalAddr().(*net.UDPAddr)

	sess2, err := NewPunchSession(PunchConfig{
		Demux: cliDemux2,
		Targets: []PunchTarget{
			{Addr: wanAddr, IsLAN: false},
			{Addr: lanAddr, IsLAN: true},
		},
		Secret:          secret,
		AttemptID:       attemptID,
		IsClient:        true,
		LANPreferWindow: 120 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewPunchSession 2: %v", err)
	}
	go func() {
		time.Sleep(15 * time.Millisecond)
		_, _ = wanPeer.WriteToUDP(ackFromWAN, cliAddr2)
	}()

	start := time.Now()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	res2, err := sess2.Run(ctx2)
	if err != nil {
		t.Fatalf("PunchSession.Run (WAN fallback): %v", err)
	}
	elapsed := time.Since(start)
	if res2.RemoteAddr.Port != wanAddr.Port || res2.IsLAN {
		t.Fatalf("expected WAN fallback after LAN grace window, got %+v", res2)
	}
	if elapsed < 110*time.Millisecond {
		t.Fatalf("expected PunchSession to wait ~120ms LANPreferWindow before WAN fallback, elapsed=%v", elapsed)
	}
}

func TestPunchServerKeepRespondingUntilCancel(t *testing.T) {
	beforeGoroutines := runtime.NumGoroutine()

	srvUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen server udp: %v", err)
	}
	srvDemux := NewDemuxPacketConn(srvUDP)
	srvAddr := srvDemux.LocalAddr().(*net.UDPAddr)

	cliUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		srvDemux.Close()
		t.Fatalf("listen client udp: %v", err)
	}
	defer cliUDP.Close()
	cliAddr := cliUDP.LocalAddr().(*net.UDPAddr)

	secretHex, _ := GeneratePunchSecret()
	secret, _ := DecodePunchSecret(secretHex)
	attemptHex, _ := GenerateAttemptID()
	attemptID, _ := DecodeAttemptID(attemptHex)

	srvPunch, err := NewPunchSession(PunchConfig{
		Demux:                     srvDemux,
		Targets:                   []PunchTarget{{Addr: cliAddr, IsLAN: true}},
		Secret:                    secret,
		AttemptID:                 attemptID,
		IsClient:                  false,
		KeepRespondingUntilCancel: true,
	})
	if err != nil {
		srvDemux.Close()
		t.Fatalf("NewPunchSession: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	type runOut struct {
		res *PunchResult
		err error
	}
	doneCh := make(chan runOut, 1)
	go func() {
		res, err := srvPunch.Run(ctx)
		doneCh <- runOut{res: res, err: err}
	}()

	// Step 1: Client sends ACK (simulating server received client's ACK, but server's initial ACK was dropped).
	cliAck, err := EncodePunch(secret, DirClientToServer, attemptID, FlagPunchAck, nil)
	if err != nil {
		cancel()
		srvDemux.Close()
		t.Fatalf("EncodePunch client ACK: %v", err)
	}
	if _, err := cliUDP.WriteToUDP(cliAck, srvAddr); err != nil {
		cancel()
		srvDemux.Close()
		t.Fatalf("send client ACK: %v", err)
	}

	// Drain initial burst/outbound packets and verify server stays alive after first confirmation.
	time.Sleep(100 * time.Millisecond)
	select {
	case out := <-doneCh:
		srvDemux.Close()
		t.Fatalf("server with KeepRespondingUntilCancel exited prematurely: res=%+v err=%v", out.res, out.err)
	default:
	}

	// Drain any queued packets on cliUDP before testing retransmitted REQs.
	drainBuf := make([]byte, 256)
	for {
		_ = cliUDP.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		if _, _, err := cliUDP.ReadFromUDP(drainBuf); err != nil {
			break
		}
	}

	// Step 2: Client sends multiple retransmitted REQs spaced > minAckReplyInterval and must receive an ACK for each.
	cliReq, err := EncodePunch(secret, DirClientToServer, attemptID, FlagPunchReq, nil)
	if err != nil {
		cancel()
		srvDemux.Close()
		t.Fatalf("EncodePunch client REQ: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := cliUDP.WriteToUDP(cliReq, srvAddr); err != nil {
			cancel()
			srvDemux.Close()
			t.Fatalf("send retry REQ %d: %v", i, err)
		}
		_ = cliUDP.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, _, err := cliUDP.ReadFromUDP(drainBuf)
		if err != nil {
			cancel()
			srvDemux.Close()
			t.Fatalf("expected ACK for retransmitted REQ %d, got err=%v", i, err)
		}
		pkt, err := DecodeAndVerifyPunch(drainBuf[:n], secret, DirServerToClient, attemptID)
		if err != nil || !pkt.IsAck() {
			cancel()
			srvDemux.Close()
			t.Fatalf("retry REQ %d: expected verified server ACK, got pkt=%+v err=%v", i, pkt, err)
		}
		time.Sleep(35 * time.Millisecond)
	}

	// Step 3: Cancel ctx (simulating qListener.Accept success) -> exits cleanly with confirmed result & zero leak.
	cancel()
	select {
	case out := <-doneCh:
		if out.err != nil {
			srvDemux.Close()
			t.Fatalf("expected nil err after confirmed cancel, got %v", out.err)
		}
		if out.res == nil || out.res.RemoteAddr.Port != cliAddr.Port {
			srvDemux.Close()
			t.Fatalf("unexpected PunchResult: %+v", out.res)
		}
	case <-time.After(time.Second):
		srvDemux.Close()
		t.Fatal("server PunchSession did not exit promptly after cancel()")
	}

	if err := srvDemux.Close(); err != nil {
		t.Fatalf("srvDemux.Close: %v", err)
	}

	deadline := time.Now().Add(time.Second)
	for runtime.NumGoroutine() > beforeGoroutines+1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > beforeGoroutines+1 {
		t.Fatalf("possible goroutine leak after cancel: before=%d after=%d", beforeGoroutines, after)
	}
}

func TestDemuxEnqueueFullDropsWithoutBlocking(t *testing.T) {
	srvUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	demux := NewDemuxPacketConn(srvUDP)
	defer demux.Close()
	srvAddr := demux.LocalAddr().(*net.UDPAddr)

	sender, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen sender: %v", err)
	}
	defer sender.Close()

	secret := make([]byte, 32)
	var attemptID [16]byte
	punchPkt, err := EncodePunch(secret, DirClientToServer, attemptID, FlagPunchReq, nil)
	if err != nil {
		t.Fatalf("EncodePunch: %v", err)
	}

	// Send well over demuxPunchQueueSize (64) without draining PunchChan.
	for i := 0; i < demuxPunchQueueSize+32; i++ {
		if _, err := sender.WriteToUDP(punchPkt, srvAddr); err != nil {
			t.Fatalf("send punch %d: %v", i, err)
		}
	}

	deadline := time.Now().Add(time.Second)
	for demux.Stats().DroppedFull == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if demux.Stats().DroppedFull == 0 {
		t.Fatalf("expected DroppedFull > 0 when PunchChan is full, stats=%+v", demux.Stats())
	}
}

func TestParameterizedALPNValidationAndCrossALPNRejection(t *testing.T) {
	attemptID, err := GenerateAttemptID()
	if err != nil {
		t.Fatalf("GenerateAttemptID: %v", err)
	}
	secret, err := GeneratePunchSecret()
	if err != nil {
		t.Fatalf("GeneratePunchSecret: %v", err)
	}

	// 1. ValidateNegotiateRequestWithALPN strictly pins expectedALPN.
	fedReq := &NegotiateRequest{
		ProtoVer:    ProtoVersion,
		AttemptID:   attemptID,
		PunchSecret: secret,
		ALPN:        FedALPN,
		Mode:        ModeAuto,
	}
	if err := ValidateNegotiateRequestWithALPN(fedReq, FedALPN); err != nil {
		t.Fatalf("FedALPN negotiate request should pass: %v", err)
	}
	if err := ValidateNegotiateRequest(fedReq); err == nil {
		t.Fatal("mobile ValidateNegotiateRequest must reject FedALPN")
	}
	if err := ValidateNegotiateRequestWithALPN(fedReq, ""); err == nil {
		t.Fatal("empty expectedALPN must fail closed")
	}
	mobileReq := *fedReq
	mobileReq.ALPN = ALPN
	if err := ValidateNegotiateRequestWithALPN(&mobileReq, FedALPN); err == nil {
		t.Fatal("ValidateNegotiateRequestWithALPN(FedALPN) must reject mobile ALPN")
	}

	// 2. QUIC TLS handshake: FedALPN client <-> FedALPN server succeeds,
	//    while FedALPN client <-> mobile ALPN server (and vice versa) MUST fail!
	srvCert, srvFP := mustGenerateEd25519Cert(t, "fed-server")
	cliCert, cliFP := mustGenerateEd25519Cert(t, "fed-client")

	if _, err := BuildServerTLSConfigWithALPN(srvCert, "", VerifyPeerSPKI(cliFP)); err == nil {
		t.Fatal("BuildServerTLSConfigWithALPN must reject empty ALPN")
	}
	if _, err := BuildClientTLSConfigWithALPN(cliCert, "", VerifyPeerSPKI(srvFP)); err == nil {
		t.Fatal("BuildClientTLSConfigWithALPN must reject empty ALPN")
	}

	fedSrvTLS, err := BuildServerTLSConfigWithALPN(srvCert, FedALPN, VerifyPeerSPKI(cliFP))
	if err != nil {
		t.Fatalf("BuildServerTLSConfigWithALPN: %v", err)
	}
	fedCliTLS, err := BuildClientTLSConfigWithALPN(cliCert, FedALPN, VerifyPeerSPKI(srvFP))
	if err != nil {
		t.Fatalf("BuildClientTLSConfigWithALPN: %v", err)
	}
	mobileSrvTLS, err := BuildServerTLSConfig(srvCert, VerifyPeerSPKI(cliFP))
	if err != nil {
		t.Fatalf("BuildServerTLSConfig: %v", err)
	}

	// 2a. Matching FedALPN succeeds.
	srvUDP1, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	cliUDP1, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	srvDemux1 := NewDemuxPacketConn(srvUDP1)
	defer srvDemux1.Close()
	cliDemux1 := NewDemuxPacketConn(cliUDP1)
	defer cliDemux1.Close()
	srvDemux1.AllowPeer(cliDemux1.LocalAddr().(*net.UDPAddr))
	cliDemux1.AllowPeer(srvDemux1.LocalAddr().(*net.UDPAddr))

	srvTr1 := &quic.Transport{Conn: srvDemux1}
	defer srvTr1.Close()
	qLn1, err := srvTr1.Listen(fedSrvTLS, NewQUICConfig())
	if err != nil {
		t.Fatalf("fed quic listen: %v", err)
	}
	defer qLn1.Close()

	accCh := make(chan *quic.Conn, 1)
	go func() {
		if c, err := qLn1.Accept(context.Background()); err == nil {
			accCh <- c
		}
	}()

	cliTr1 := &quic.Transport{Conn: cliDemux1}
	defer cliTr1.Close()
	ctx1, cancel1 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel1()
	cliQ1, err := cliTr1.Dial(ctx1, srvDemux1.LocalAddr().(*net.UDPAddr), fedCliTLS, NewQUICConfig())
	if err != nil {
		t.Fatalf("FedALPN QUIC dial failed: %v", err)
	}
	if got := cliQ1.ConnectionState().TLS.NegotiatedProtocol; got != FedALPN {
		cliQ1.CloseWithError(0, "bad alpn")
		t.Fatalf("unexpected negotiated ALPN: got %q want %q", got, FedALPN)
	}
	select {
	case sc := <-accCh:
		sc.CloseWithError(0, "done")
	case <-time.After(2 * time.Second):
		cliQ1.CloseWithError(0, "timeout")
		t.Fatal("server did not accept FedALPN QUIC connection")
	}
	cliQ1.CloseWithError(0, "done")

	// 2b. Cross-ALPN attack: FedALPN client dialing mobile ALPN server MUST fail.
	srvUDP2, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	cliUDP2, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	srvDemux2 := NewDemuxPacketConn(srvUDP2)
	defer srvDemux2.Close()
	cliDemux2 := NewDemuxPacketConn(cliUDP2)
	defer cliDemux2.Close()
	srvDemux2.AllowPeer(cliDemux2.LocalAddr().(*net.UDPAddr))
	cliDemux2.AllowPeer(srvDemux2.LocalAddr().(*net.UDPAddr))

	srvTr2 := &quic.Transport{Conn: srvDemux2}
	defer srvTr2.Close()
	qLn2, err := srvTr2.Listen(mobileSrvTLS, NewQUICConfig())
	if err != nil {
		t.Fatalf("mobile quic listen: %v", err)
	}
	defer qLn2.Close()
	go func() {
		_, _ = qLn2.Accept(context.Background())
	}()

	cliTr2 := &quic.Transport{Conn: cliDemux2}
	defer cliTr2.Close()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	if c, err := cliTr2.Dial(ctx2, srvDemux2.LocalAddr().(*net.UDPAddr), fedCliTLS, NewQUICConfig()); err == nil {
		c.CloseWithError(0, "unexpected")
		t.Fatal("cross-ALPN handshake (FedALPN -> mobile ALPN) MUST fail")
	}
}
