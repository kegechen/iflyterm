package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"wt-mirror/internal/relayproto"
)

// startTestRelayProc compiles/runs tailterm-relay? No, even faster and cleaner:
// spin up an in-process TLS Relay using the exact binary or build a minimal test harness?
// Actually, let's build and run the real cmd/tailterm-relay binary OR start a real subprocess so we test the real binary!
func startRealRelayBinary(t *testing.T, token string) (baseURL string, tlsCfg *tls.Config, stopFn func()) {
	t.Helper()
	tmpDir := t.TempDir()

	// Build real tailterm-relay binary into tmpDir
	binName := "tailterm-relay"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(tmpDir, binName)
	buildCmd := exec.Command("go", "build", "-o", binPath, "./cmd/tailterm-relay")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build tailterm-relay failed: %v\n%s", err, string(out))
	}

	// Find a free loopback port
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	// Write token file
	tokPath := filepath.Join(tmpDir, "relay.token")
	if err := os.WriteFile(tokPath, []byte(token+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// Start real tailterm-relay on loopback (with TLS self-signed cert via httptest? Let's generate a real TLS cert!)
	// Use httptest.NewTLSServer just to borrow a valid 127.0.0.1 cert? No, write PEM from Go stdlib!
	// Even simpler: generate a localhost TLS cert with IP SAN 127.0.0.1 using x509 or start plain ws on loopback?
	// We want real TLS on outer WSS too! Let's start with TLS using httptest cert PEM?
	// Let's create a cert with IP 127.0.0.1 in helper.
	certPath, keyPath, clientTLS := generateLocalhostTLSCert(t, tmpDir)

	cmd := exec.Command(binPath,
		"--listen", addr,
		"--public-host", addr,
		"--tls-cert", certPath,
		"--tls-key", keyPath,
		"--token-file", tokPath,
		"--idle-timeout", "30s",
		"--pending-timeout", "5s",
	)
	var logBuf bytes.Buffer
	cmd.Stdout = &logBuf
	cmd.Stderr = &logBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start tailterm-relay: %v", err)
	}

	// Wait until TCP port accepts connections
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c, derr := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if derr == nil {
			_ = c.Close()
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	stop := func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	return "wss://" + addr + "/v1", clientTLS, stop
}

func generateLocalhostTLSCert(t *testing.T, dir string) (certPath, keyPath string, clientTLS *tls.Config) {
	t.Helper()
	// Borrow Go's httptest TLS server cert (already has 127.0.0.1 SAN & CA!).
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	cert := ts.Certificate()
	tlsCert := ts.TLS.Certificates[0]
	ts.Close()

	// Encode cert + key to PEM? httptest keeps rsa/ecdsa PrivateKey inside tlsCert.PrivateKey.
	// Use x509.MarshalPKCS8PrivateKey + pem.Encode.
	certPEM, keyPEM := encodeTLSCertToPEM(t, tlsCert)
	certPath = filepath.Join(dir, "server.crt")
	keyPath = filepath.Join(dir, "server.key")
	if err := os.WriteFile(certPath, certPEM, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0600); err != nil {
		t.Fatal(err)
	}
	pool := ts.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	_ = cert
	return certPath, keyPath, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
}

func encodeTLSCertToPEM(t *testing.T, c tls.Certificate) (certPEM, keyPEM []byte) {
	t.Helper()
	var cb bytes.Buffer
	for _, der := range c.Certificate {
		_ = pem.Encode(&cb, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(c.PrivateKey)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
	}
	kb := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	return cb.Bytes(), kb
}

// Helper dialer simulating Android tsnet-bridge connecting through Relay to PC.
func dialPhoneThroughRelay(ctx context.Context, relayURL, relayToken, nodeID, purpose string, outerTLS *tls.Config) (*websocket.Conn, net.Conn, context.CancelFunc, error) {
	wsURL, urlPath, err := relayproto.BuildRelayWSURL(relayURL, relayproto.PathConnect, "purpose="+purpose)
	if err != nil {
		return nil, nil, nil, err
	}
	canonHost, err := relayproto.CanonicalHostFromURL(wsURL)
	if err != nil {
		return nil, nil, nil, err
	}
	hdr := make(http.Header)
	if err := relayproto.SignEdgeHeaders(hdr, relayToken, canonHost, http.MethodGet, urlPath, nodeID, "purpose="+purpose, time.Now()); err != nil {
		return nil, nil, nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = outerTLS.Clone()
	dialCtx, dialCancel := context.WithTimeout(ctx, 8*time.Second)
	ws, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader:      hdr,
		HTTPClient:      &http.Client{Transport: tr},
		CompressionMode: websocket.CompressionDisabled,
	})
	dialCancel()
	if err != nil {
		return nil, nil, nil, err
	}
	ws.SetReadLimit(relayproto.MaxControlReadLimit)
	rctx, rcancel := context.WithTimeout(ctx, 8*time.Second)
	_, raw, err := ws.Read(rctx)
	rcancel()
	if err != nil {
		_ = ws.CloseNow()
		return nil, nil, nil, err
	}
	var msg relayproto.ControlMsg
	if err := json.Unmarshal(raw, &msg); err != nil || msg.Type != "ready" {
		_ = ws.CloseNow()
		return nil, nil, nil, fmt.Errorf("expected ready, got %s", string(raw))
	}
	ws.SetReadLimit(relayproto.MaxDataReadLimit)
	connCtx, connCancel := context.WithCancel(context.Background())
	rawConn := relayproto.NewChunkedConn(websocket.NetConn(connCtx, ws, websocket.MessageBinary), relayproto.DataWriteChunkSize)
	return ws, rawConn, connCancel, nil
}

func doPhonePair(t *testing.T, relayURL, relayToken, nodeID, expectedPCFP, code string, phoneID *relayproto.Identity, outerTLS *tls.Config) (relayproto.PairResp, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, rawConn, connCancel, err := dialPhoneThroughRelay(ctx, relayURL, relayToken, nodeID, "pair", outerTLS)
	if err != nil {
		return relayproto.PairResp{}, err
	}
	defer func() {
		connCancel()
		_ = ws.CloseNow()
	}()

	tlsConn := tls.Client(rawConn, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true,
		ClientSessionCache: nil,
		Certificates:       []tls.Certificate{phoneID.Cert},
		NextProtos:         []string{relayproto.ALPNPair},
		VerifyConnection: func(cs tls.ConnectionState) error {
			_, err := relayproto.VerifyPeerSPKI(cs, relayproto.ALPNPair, expectedPCFP)
			return err
		},
	})
	defer tlsConn.Close()
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return relayproto.PairResp{}, err
	}
	cs := tlsConn.ConnectionState()
	cb, err := cs.ExportKeyingMaterial(relayproto.PairCBLabel, nil, 32)
	if err != nil {
		return relayproto.PairResp{}, err
	}
	proof, err := relayproto.ComputePairProof(code, cb, expectedPCFP, phoneID.SPKIFP)
	if err != nil {
		return relayproto.PairResp{}, err
	}
	if err := relayproto.WriteLenJSON(tlsConn, relayproto.PairReq{
		Version:     1,
		Proof:       proof,
		DeviceName:  "TestPhone\x1b[31m",
		DeviceModel: "Pixel-Test",
		AppVersion:  "0.2.11",
	}, relayproto.MaxPairFrameSize); err != nil {
		return relayproto.PairResp{}, err
	}
	var resp relayproto.PairResp
	if err := relayproto.ReadLenJSON(tlsConn, &resp, relayproto.MaxPairFrameSize); err != nil {
		return relayproto.PairResp{}, err
	}
	return resp, nil
}

func openPhoneMuxSession(ctx context.Context, relayURL, relayToken, nodeID, expectedPCFP string, phoneID *relayproto.Identity, outerTLS *tls.Config) (*yamux.Session, func(), error) {
	ws, rawConn, connCancel, err := dialPhoneThroughRelay(ctx, relayURL, relayToken, nodeID, "mux", outerTLS)
	if err != nil {
		return nil, nil, err
	}
	tlsConn := tls.Client(rawConn, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true,
		ClientSessionCache: nil,
		Certificates:       []tls.Certificate{phoneID.Cert},
		NextProtos:         []string{relayproto.ALPNMux},
		VerifyConnection: func(cs tls.ConnectionState) error {
			_, err := relayproto.VerifyPeerSPKI(cs, relayproto.ALPNMux, expectedPCFP)
			return err
		},
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		connCancel()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
		return nil, nil, err
	}
	sess, err := yamux.Client(tlsConn, relayproto.DefaultYamuxConfig())
	if err != nil {
		connCancel()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
		return nil, nil, err
	}
	// TLS 1.3 client Handshake returns before reading server's post-client-cert Alert;
	// verify server accepted client certificate with an immediate yamux Ping!
	if _, err := sess.Ping(); err != nil {
		connCancel()
		_ = sess.Close()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
		return nil, nil, fmt.Errorf("server rejected client cert / session: %w", err)
	}
	cleanup := func() {
		connCancel()
		_ = sess.Close()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
	}
	return sess, cleanup, nil
}

func TestRelayEndToEndSecurityAndDataPlane(t *testing.T) {
	// Isolate PC stateRootDir to temp directory so test never touches user's live state dir!
	tmpState := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", tmpState)
	t.Setenv("LOCALAPPDATA", tmpState)

	relayToken := "0123456789abcdef0123456789abcdef0123456789abcdef"
	relayURL, outerTLS, stopRelay := startRealRelayBinary(t, relayToken)
	defer stopRelay()

	// Create PC RelayManager + real business mux (HTTP API, WebSocket echo, HTTP 206 Range file) + isolated adminServer.
	mgr, err := NewRelayManager(nil, outerTLS)
	if err != nil {
		t.Fatalf("NewRelayManager: %v", err)
	}
	defer mgr.Stop()

	// Prepare a 256 KiB random file for HTTP 206 Range verification
	bigData := make([]byte, 256*1024)
	_, _ = rand.Read(bigData)
	bigSHA := sha256.Sum256(bigData)

	mux := http.NewServeMux()
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if ra, ok := RelayAuthFromContext(r.Context()); ok {
			if !ra.IsMobileMTLS() || !mgr.IsDeviceAuthorized(ra.MobileDeviceFP) {
				http.Error(w, "revoked", http.StatusForbidden)
				return false
			}
			return isSameOrigin(r)
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	mux.HandleFunc("/api/ping", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		ra, _ := RelayAuthFromContext(r.Context())
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "device_id": ra.MobileDeviceID})
	})
	mux.HandleFunc("/api/file", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		http.ServeContent(w, r, "blob.bin", time.Now(), bytes.NewReader(bigData))
	})
	mux.HandleFunc("/ws/echo", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		ws, err := upgradeWebSocket(w, r)
		if err != nil {
			return
		}
		defer ws.Close()
		for {
			op, data, err := ws.ReadFrame()
			if err != nil {
				return
			}
			if op == wsOpText || op == wsOpBinary {
				if err := ws.WriteFrame(op, data); err != nil {
					return
				}
			}
		}
	})

	relayHTTP := &http.Server{
		Handler:           mux,
		ConnContext:       InjectRelayConnContext,
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    64 * 1024,
	}
	go func() { _ = relayHTTP.Serve(mgr.Listener()) }()
	defer relayHTTP.Close()

	adminSrv, err := startRelayAdminServer(mgr, nil)
	if err != nil {
		t.Fatalf("startRelayAdminServer: %v", err)
	}
	defer adminSrv.Close()

	// 1. Cold-start dynamic Relay launch via admin /admin/relay/pair/start!
	var pairRes PairStartResult
	if _, err := callRelayAdmin(http.MethodPost, "/admin/relay/pair/start", map[string]any{
		"relay_url":   relayURL,
		"relay_token": relayToken,
		"ttl_sec":     180,
	}, &pairRes, 15*time.Second); err != nil {
		t.Fatalf("cold-start pair/start failed: %v", err)
	}
	if !strings.HasPrefix(pairRes.PairURI, "iflyterm://pair?") || !strings.Contains(pairRes.PairURI, "mode=relay") {
		t.Fatalf("unexpected PairURI: %s", pairRes.PairURI)
	}
	uPair, _ := url.Parse(pairRes.PairURI)
	q := uPair.Query()
	nodeID := q.Get("node")
	pcFP := q.Get("fp")
	code := q.Get("code")

	phoneID, _ := relayproto.GenerateIdentity("tailterm-mobile")
	roguePhoneID, _ := relayproto.GenerateIdentity("rogue-mobile")

	// 2. Security test: Unauthorized phone rejected at TLS handshake layer on tailterm-mux/1
	if _, _, err := openPhoneMuxSession(context.Background(), relayURL, relayToken, nodeID, pcFP, roguePhoneID, outerTLS); err == nil {
		t.Fatal("unauthorized phone MUST be rejected at TLS handshake layer")
	}

	// 3. Security test: MITM simulation (phone expects wrong pc_fp) -> MUST fail TLS handshake before sending PairReq!
	wrongFP := strings.Repeat("f", 64)
	if _, err := doPhonePair(t, relayURL, relayToken, nodeID, wrongFP, code, phoneID, outerTLS); err == nil {
		t.Fatal("MITM wrong pc_fp MUST fail TLS handshake")
	}

	// 4. Legitimate first-time pairing (ALPN tailterm-pair/1 + Channel Binding proof)
	resp, err := doPhonePair(t, relayURL, relayToken, nodeID, pcFP, code, phoneID, outerTLS)
	if err != nil || !resp.OK || resp.DeviceID == "" {
		t.Fatalf("legitimate pairing failed: resp=%+v err=%v", resp, err)
	}
	deviceID := resp.DeviceID

	// 5. Security test: Replaying consumed pair_code MUST be rejected
	if resp2, err2 := doPhonePair(t, relayURL, relayToken, nodeID, pcFP, code, roguePhoneID, outerTLS); err2 == nil && resp2.OK {
		t.Fatalf("replayed pair_code MUST be rejected, got %+v", resp2)
	}

	// 6. Open authenticated mTLS + yamux business tunnel
	sess, closeSess, err := openPhoneMuxSession(context.Background(), relayURL, relayToken, nodeID, pcFP, phoneID, outerTLS)
	if err != nil {
		t.Fatalf("openPhoneMuxSession failed: %v", err)
	}
	defer closeSess()

	httpCli := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return sess.OpenStream()
			},
			ForceAttemptHTTP2: false,
		},
		Timeout: 10 * time.Second,
	}

	// 6a. HTTP API check
	rPing, err := httpCli.Get("http://tailterm.relay.local/api/ping")
	if err != nil {
		t.Fatalf("HTTP /api/ping failed: %v", err)
	}
	var pingOut map[string]any
	_ = json.NewDecoder(rPing.Body).Decode(&pingOut)
	rPing.Body.Close()
	if rPing.StatusCode != 200 || pingOut["device_id"] != deviceID {
		t.Fatalf("unexpected /api/ping: status=%d body=%+v", rPing.StatusCode, pingOut)
	}

	// 6b. Security test: Business tunnel CANNOT access admin routes (404) & unauthenticated adminServer returns 401
	rAdmTunnel, err := httpCli.Get("http://tailterm.relay.local/admin/relay/devices")
	if err != nil {
		t.Fatal(err)
	}
	rAdmTunnel.Body.Close()
	if rAdmTunnel.StatusCode != http.StatusNotFound {
		t.Fatalf("admin route leaked on business mux! status=%d", rAdmTunnel.StatusCode)
	}
	rAdmNoAuth, err := http.Get("http://" + adminSrv.addr + "/admin/relay/status")
	if err != nil {
		t.Fatal(err)
	}
	rAdmNoAuth.Body.Close()
	if rAdmNoAuth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("adminServer without bearer token must return 401, got %d", rAdmNoAuth.StatusCode)
	}

	// 6c. HTTP 206 Range resume download in 2 parts + SHA-256 verification
	reqP1, _ := http.NewRequest(http.MethodGet, "http://tailterm.relay.local/api/file", nil)
	reqP1.Header.Set("Range", "bytes=0-131071")
	respP1, err := httpCli.Do(reqP1)
	if err != nil || respP1.StatusCode != http.StatusPartialContent {
		t.Fatalf("Range part1 failed: resp=%v err=%v", respP1, err)
	}
	p1, _ := io.ReadAll(respP1.Body)
	respP1.Body.Close()

	reqP2, _ := http.NewRequest(http.MethodGet, "http://tailterm.relay.local/api/file", nil)
	reqP2.Header.Set("Range", "bytes=131072-")
	respP2, err := httpCli.Do(reqP2)
	if err != nil || respP2.StatusCode != http.StatusPartialContent {
		t.Fatalf("Range part2 failed: resp=%v err=%v", respP2, err)
	}
	p2, _ := io.ReadAll(respP2.Body)
	respP2.Body.Close()

	combined := append(p1, p2...)
	if sha256.Sum256(combined) != bigSHA {
		t.Fatalf("HTTP 206 combined SHA-256 mismatch! len=%d", len(combined))
	}

	// 6d. WebSocket bidirectional communication over yamux + LIVE REVOKE KICK TEST!
	wsStream, err := sess.OpenStream()
	if err != nil {
		t.Fatalf("OpenStream for WS: %v", err)
	}
	defer wsStream.Close()
	wsReq := "GET /ws/echo HTTP/1.1\r\nHost: tailterm.relay.local\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := wsStream.Write([]byte(wsReq)); err != nil {
		t.Fatal(err)
	}
	hdrBuf := make([]byte, 256)
	n, err := wsStream.Read(hdrBuf)
	if err != nil || !strings.Contains(string(hdrBuf[:n]), "101 Switching Protocols") {
		t.Fatalf("WS upgrade failed: %q err=%v", string(hdrBuf[:n]), err)
	}

	// 7. Revoke device via admin API -> live WS stream & yamux session MUST terminate IMMEDIATELY!
	if _, err := callRelayAdmin(http.MethodPost, "/admin/relay/devices/revoke", map[string]string{"id": deviceID}, nil, 5*time.Second); err != nil {
		t.Fatalf("revoke failed: %v", err)
	}
	_ = wsStream.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 16)
	if _, err := wsStream.Read(buf); err == nil {
		t.Fatal("live WS stream MUST be terminated immediately on device revoke")
	}

	// 8. Reconnect with revoked device MUST be rejected at TLS handshake layer!
	if _, _, err := openPhoneMuxSession(context.Background(), relayURL, relayToken, nodeID, pcFP, phoneID, outerTLS); err == nil {
		t.Fatal("revoked device MUST be rejected on reconnect")
	}

	// 9. Re-pairing same device_fp performs clean Upsert (re-authorizes cleanly without duplicate FP entries)
	var pairRes2 PairStartResult
	if _, err := callRelayAdmin(http.MethodPost, "/admin/relay/pair/start", map[string]any{"ttl_sec": 120}, &pairRes2, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	respUpsert, err := doPhonePair(t, relayURL, relayToken, nodeID, pcFP, pairRes2.Code, phoneID, outerTLS)
	if err != nil || !respUpsert.OK {
		t.Fatalf("re-pair upsert failed: %+v err=%v", respUpsert, err)
	}
	devs := mgr.ListDevices()
	if len(devs) != 1 || devs[0].Revoked {
		t.Fatalf("expected 1 active upserted device, got %+v", devs)
	}

	// 10. Pairing lockout after 5 bad attempts (using short test override? Wait: 1s rate limit x 5 = ~5s, totally fine!)
	var pairRes3 PairStartResult
	if _, err := callRelayAdmin(http.MethodPost, "/admin/relay/pair/start", map[string]any{"ttl_sec": 120}, &pairRes3, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	badCode := hex.EncodeToString(bytes.Repeat([]byte{0x99}, 16))
	for attempt := 1; attempt <= 5; attempt++ {
		if attempt > 1 {
			time.Sleep(1050 * time.Millisecond)
		}
		rBad, err := doPhonePair(t, relayURL, relayToken, nodeID, pcFP, badCode, roguePhoneID, outerTLS)
		if err != nil || rBad.OK {
			t.Fatalf("bad attempt %d unexpected: resp=%+v err=%v", attempt, rBad, err)
		}
		if attempt == 5 && rBad.ErrorCode != "locked" {
			t.Fatalf("5th bad attempt should lock pairing, got %+v", rBad)
		}
	}
	st := mgr.PairStatus()
	if !st.Locked || st.Active {
		t.Fatalf("expected pairing locked & inactive, got %+v", st)
	}
}
