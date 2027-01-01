package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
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

func issueTestFullPassport(t *testing.T, issuerPriv ed25519.PrivateKey, sub, tier, scope string, maxHosts int, iat, exp int64) (string, ed25519.PublicKey) {
	t.Helper()
	userSeed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(userSeed); err != nil {
		t.Fatal(err)
	}
	userPriv := ed25519.NewKeyFromSeed(userSeed)
	userPub := userPriv.Public().(ed25519.PublicKey)
	payload := relayPassportPayload{
		V:        1,
		Kid:      "k1",
		JTI:      "0123456789abcdef",
		Sub:      sub,
		Tier:     tier,
		Scope:    scope,
		MaxHosts: maxHosts,
		Pub:      base64.RawURLEncoding.EncodeToString(userPub),
		IAT:      iat,
		EXP:      exp,
	}
	if scope == "pair_only" {
		payload.BindNode = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	}
	payloadRaw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(issuerPriv, append([]byte(relayPassportSignPfx), payloadRaw...))
	certHdr := "ift1." + base64.RawURLEncoding.EncodeToString(payloadRaw) + "." + base64.RawURLEncoding.EncodeToString(sig)
	fullTok := certHdr + "." + base64.RawURLEncoding.EncodeToString(userSeed)
	return fullTok, userPub
}

func generateTestPCIdentity(t *testing.T) (tls.Certificate, string, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1001),
		Subject:      pkix.Name{CommonName: "test-pc"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
		Leaf:        leaf,
	}
	fp := relayCertSPKIFP(leaf)
	nodeSum := sha256.Sum256(pub)
	nodeID := hex.EncodeToString(nodeSum[:16])
	return cert, fp, nodeID
}

// TestWebGatewayMode1AndMode2CryptoParity verifies byte-level parity with server/internal/relayproto
// for both Mode 1 (iflyterm-web-hmac-v1) and Mode 2 (AuthV1 Ed25519 passport).
func TestWebGatewayMode1AndMode2CryptoParity(t *testing.T) {
	// 1. Mode 1 (iflyterm-web-hmac-v1) exact canonical string + HMAC-SHA256 vector
	tok := "0123456789abcdef0123456789abcdef"
	body := []byte(`{"lid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","selected_code":"42"}`)
	ts := int64(1735190000)
	nonce := "cccccccccccccccccccccccccccccccc"

	bodySum := sha256.Sum256(body)
	wantCanon := "iflyterm-web-hmac-v1\napp.ifly.qzz.io\nPOST\n/_web/api/login/approve\n" +
		hex.EncodeToString(bodySum[:]) + "\n1735190000\n" + nonce
	gotCanon := relayWebHMACV1CanonicalString("App.Ifly.Qzz.IO:443", "post", "/_web/api/login/approve", body, ts, nonce)
	if gotCanon != wantCanon {
		t.Fatalf("Mode 1 canonical mismatch:\ngot  %q\nwant %q", gotCanon, wantCanon)
	}

	mac := hmac.New(sha256.New, []byte(tok))
	mac.Write([]byte(wantCanon))
	wantSig := hex.EncodeToString(mac.Sum(nil))
	gotSig := relayComputeWebHMACV1Sig(tok, "APP.IFLY.QZZ.IO:443", "POST", "/_web/api/login/approve", body, ts, nonce)
	if gotSig != wantSig || !relayIsLowerHex(gotSig, 64) {
		t.Fatalf("Mode 1 HMAC mismatch:\ngot  %s\nwant %s", gotSig, wantSig)
	}
	// Non-default port must be preserved in CanonicalHost.
	gotPortCanon := relayWebHMACV1CanonicalString("Relay.Example.COM:8443", "POST", "/_web/api/login/scan", body, ts, nonce)
	if !strings.Contains(gotPortCanon, "\nrelay.example.com:8443\n") {
		t.Fatalf("non-default port lost in canonical string: %q", gotPortCanon)
	}
	// Body tampering must change HMAC.
	tamperedSig := relayComputeWebHMACV1Sig(tok, "app.ifly.qzz.io", "POST", "/_web/api/login/approve", []byte(`{"lid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","selected_code":"99"}`), ts, nonce)
	if tamperedSig == gotSig {
		t.Fatal("Mode 1 HMAC did not change on body tampering")
	}

	// 2. Mode 2 (AuthV1 Ed25519 Passport) using cross-platform vector seed
	userSeed := bytes.Repeat([]byte{0x22}, ed25519.SeedSize)
	userPriv := ed25519.NewKeyFromSeed(userSeed)
	userPub := userPriv.Public().(ed25519.PublicKey)
	fullTok := androidVecPassportCert + "." + base64.RawURLEncoding.EncodeToString(userSeed)

	hdr := make(http.Header)
	fixedNow := time.Unix(1735190500, 0)
	if err := relaySignWebGatewayHeaders(hdr, fullTok, "APP.IFLY.QZZ.IO:443", http.MethodPost, webPathLoginApprove, body, fixedNow); err != nil {
		t.Fatalf("relaySignWebGatewayHeaders Mode 2: %v", err)
	}
	if hdr.Get(relayHeaderCert) != androidVecPassportCert {
		t.Fatalf("unexpected X-TT-Cert: %q", hdr.Get(relayHeaderCert))
	}
	gotTs := hdr.Get(relayHeaderTs)
	gotNonce := hdr.Get(relayHeaderNonce)
	gotSigHex := hdr.Get(relayHeaderSig)
	if gotTs != "1735190500" || !relayIsLowerHex(gotNonce, 32) || !relayIsLowerHex(gotSigHex, 128) {
		t.Fatalf("unexpected Mode 2 headers: ts=%q nonce=%q sigLen=%d", gotTs, gotNonce, len(gotSigHex))
	}
	sigBytes, _ := hex.DecodeString(gotSigHex)
	wantAuthCanon := "iflyterm-auth-v1\napp.ifly.qzz.io\nPOST\n/_web/api/login/approve\n" +
		hex.EncodeToString(bodySum[:]) + "\n" + gotTs + "\n" + gotNonce
	if !ed25519.Verify(userPub, []byte(wantAuthCanon), sigBytes) {
		t.Fatal("Mode 2 AuthV1 Ed25519 signature verification failed")
	}
	// Body tampering must fail AuthV1 verification.
	badBodySum := sha256.Sum256([]byte(`{"tampered":true}`))
	badAuthCanon := "iflyterm-auth-v1\napp.ifly.qzz.io\nPOST\n/_web/api/login/approve\n" +
		hex.EncodeToString(badBodySum[:]) + "\n" + gotTs + "\n" + gotNonce
	if ed25519.Verify(userPub, []byte(badAuthCanon), sigBytes) {
		t.Fatal("Mode 2 AuthV1 signature accepted tampered body")
	}

	// 3. Mode 1 header population must NOT set X-TT-Cert or X-TT-Node.
	hdr1 := make(http.Header)
	if err := relaySignWebGatewayHeaders(hdr1, tok, "self.example.com:8443", http.MethodPost, webPathLoginScan, body, fixedNow); err != nil {
		t.Fatalf("relaySignWebGatewayHeaders Mode 1: %v", err)
	}
	if hdr1.Get(relayHeaderCert) != "" || hdr1.Get(relayHeaderNode) != "" {
		t.Fatalf("Mode 1 must not set X-TT-Cert/X-TT-Node: cert=%q node=%q", hdr1.Get(relayHeaderCert), hdr1.Get(relayHeaderNode))
	}
	if !relayIsLowerHex(hdr1.Get(relayHeaderSig), 64) {
		t.Fatalf("Mode 1 sig must be 64-hex, got %q", hdr1.Get(relayHeaderSig))
	}
}

// TestPerformWebGatewayPostMode1AndMode2AndGuards verifies Mode 1/Mode 2 HTTP verification,
// URL/path guards, official passport domain pinning, redirect blocking, and size caps.
func TestPerformWebGatewayPostMode1AndMode2AndGuards(t *testing.T) {
	// Default (relayAllowLoopbackForTest=false) MUST reject http://127.0.0.1 and non-official Mode 2 hosts.
	if res := performWebGatewayPost(context.Background(), "http://127.0.0.1:18447", webPathLoginScan, `{"lid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, "static-secret", nil); res["ok"] == true || res["code"] != "insecure_url" {
		t.Fatalf("expected insecure_url for http loopback when test flag is false, got %+v", res)
	}

	_, issuerPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	validPassport, userPub := issueTestFullPassport(t, issuerPriv, "gh:12345678", "free", "full", 3, now-60, now+3600)
	expiredPassport, _ := issueTestFullPassport(t, issuerPriv, "gh:12345678", "free", "full", 3, now-7200, now-60)
	pairOnlyPassport, _ := issueTestFullPassport(t, issuerPriv, "gh:12345678", "free", "pair_only", 3, now-60, now+300)

	// Official passport MUST be refused for non-official HTTPS domains (anti-exfiltration).
	if res := performWebGatewayPost(context.Background(), "https://evil.example.com", webPathLoginScan, `{"lid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, validPassport, nil); res["ok"] == true || res["code"] != "non_official_gateway" {
		t.Fatalf("expected non_official_gateway for Mode 2 on evil host, got %+v", res)
	}
	// Non-full and expired passports must fail closed locally.
	if res := performWebGatewayPost(context.Background(), "https://app.ifly.qzz.io", webPathLoginScan, `{"lid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, pairOnlyPassport, nil); res["ok"] == true || res["code"] != "invalid_passport" {
		t.Fatalf("expected invalid_passport for pair_only, got %+v", res)
	}
	if res := performWebGatewayPost(context.Background(), "https://app.ifly.qzz.io", webPathLoginScan, `{"lid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, expiredPassport, nil); res["ok"] == true || res["code"] != "token_expired" {
		t.Fatalf("expected token_expired for expired passport, got %+v", res)
	}

	// Non-whitelisted paths, traversal, userinfo, query, fragment must be rejected.
	for _, badPath := range []string{"/_web/login", "/_web/api/login/init", "/_web/api/login/scan?x=1", "/_web/api/login/../login/scan", "/api/sessions", ""} {
		if res := performWebGatewayPost(context.Background(), "https://app.ifly.qzz.io", badPath, "{}", "tok", nil); res["ok"] == true || res["code"] != "invalid_path" {
			t.Fatalf("expected invalid_path for %q, got %+v", badPath, res)
		}
	}
	for _, badURL := range []string{"http://app.ifly.qzz.io", "https://user:pass@app.ifly.qzz.io", "https://app.ifly.qzz.io?a=1", "https://app.ifly.qzz.io#frag", "https://app.ifly.qzz.io/prefix"} {
		if res := performWebGatewayPost(context.Background(), badURL, webPathLoginScan, "{}", "tok", nil); res["ok"] == true {
			t.Fatalf("expected error for badURL %q, got %+v", badURL, res)
		}
	}

	relayAllowLoopbackForTest = true
	defer func() { relayAllowLoopbackForTest = false }()

	const staticToken = "vip_static_secret_token_for_web_hmac_v1"
	var redirectTargetHits atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectTargetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	// Mock Web gateway verifying exact Mode 1 & Mode 2 body-bound signatures just like server/cmd/tailterm-relay.
	gwSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
			http.Error(w, "browser headers forbidden", http.StatusBadRequest)
			return
		}
		rawBody, _ := io.ReadAll(r.Body)
		canonHost := relayCanonicalHost(r.Host)
		tsStr := r.Header.Get(relayHeaderTs)
		nonce := r.Header.Get(relayHeaderNonce)
		sig := r.Header.Get(relayHeaderSig)
		ts, perr := strconv.ParseInt(tsStr, 10, 64)
		if perr != nil || !relayIsLowerHex(nonce, 32) {
			http.Error(w, "bad ts/nonce", http.StatusUnauthorized)
			return
		}

		certHdr := r.Header.Get(relayHeaderCert)
		if certHdr == "" {
			want := relayComputeWebHMACV1Sig(staticToken, canonHost, r.Method, r.URL.Path, rawBody, ts, nonce)
			if sig != want {
				http.Error(w, "bad mode1 hmac", http.StatusUnauthorized)
				return
			}
		} else {
			if !relayIsLowerHex(sig, 128) {
				http.Error(w, "bad mode2 sig len", http.StatusUnauthorized)
				return
			}
			sigBytes, _ := hex.DecodeString(sig)
			bodySum := sha256.Sum256(rawBody)
			canon := relayAuthV1SignPfx + "\n" + canonHost + "\n" + r.Method + "\n" + r.URL.Path + "\n" +
				hex.EncodeToString(bodySum[:]) + "\n" + tsStr + "\n" + nonce
			if !ed25519.Verify(userPub, []byte(canon), sigBytes) {
				http.Error(w, "bad mode2 sig", http.StatusUnauthorized)
				return
			}
		}

		switch r.URL.Path {
		case webPathLoginScan:
			if bytes.Contains(rawBody, []byte("trigger_redirect")) {
				http.Redirect(w, r, redirectTarget.URL+"/steal", http.StatusFound)
				return
			}
			if bytes.Contains(rawBody, []byte("trigger_oversize")) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(bytes.Repeat([]byte("a"), maxWebGatewayRespBytes+16))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "mode": "scan", "confirm_choices": []string{"12", "42", "87"}})
		case webPathLoginApprove:
			if bytes.Contains(rawBody, []byte("wrong_code")) {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "invalid_confirm_code"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case webPathLoginReject:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case webPathSessionsRevoke:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "revoked": 1})
		default:
			http.NotFound(w, r)
		}
	}))
	defer gwSrv.Close()

	outerTLS := gwSrv.Client().Transport.(*http.Transport).TLSClientConfig

	// Mode 1 across all 4 endpoints
	for _, ep := range []string{webPathLoginScan, webPathLoginApprove, webPathLoginReject, webPathSessionsRevoke} {
		res := performWebGatewayPost(context.Background(), gwSrv.URL, ep, `{"lid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, staticToken, outerTLS)
		if res["ok"] != true || res["status"] != 200 {
			t.Fatalf("Mode 1 %s failed: %+v", ep, res)
		}
	}

	// Mode 2 across all 4 endpoints
	for _, ep := range []string{webPathLoginScan, webPathLoginApprove, webPathLoginReject, webPathSessionsRevoke} {
		res := performWebGatewayPost(context.Background(), gwSrv.URL, ep, `{"lid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, validPassport, outerTLS)
		if res["ok"] != true || res["status"] != 200 {
			t.Fatalf("Mode 2 %s failed: %+v", ep, res)
		}
	}

	// 403 structured error code propagation
	errRes := performWebGatewayPost(context.Background(), gwSrv.URL, webPathLoginApprove, `{"lid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","selected_code":"wrong_code"}`, staticToken, outerTLS)
	if errRes["ok"] != false || errRes["status"] != 403 || errRes["code"] != "invalid_confirm_code" {
		t.Fatalf("expected 403 invalid_confirm_code, got %+v", errRes)
	}

	// Redirect MUST NOT be followed (SSRF / credential leak defense)
	redirRes := performWebGatewayPost(context.Background(), gwSrv.URL, webPathLoginScan, `{"lid":"trigger_redirect"}`, validPassport, outerTLS)
	if redirRes["ok"] != false || redirRes["status"] != http.StatusFound || redirRes["code"] != "redirect_blocked" {
		t.Fatalf("expected redirect_blocked, got %+v", redirRes)
	}
	if redirectTargetHits.Load() != 0 {
		t.Fatalf("redirect target was contacted %d times (must be 0)", redirectTargetHits.Load())
	}

	// Oversized response body MUST be rejected
	bigRes := performWebGatewayPost(context.Background(), gwSrv.URL, webPathLoginScan, `{"lid":"trigger_oversize"}`, staticToken, outerTLS)
	if bigRes["ok"] != false || bigRes["code"] != "response_too_large" {
		t.Fatalf("expected response_too_large, got %+v", bigRes)
	}
}

func TestMatchActiveRelayManager(t *testing.T) {
	const (
		url1  = "wss://relay-term.ifly.qzz.io:18445/v1"
		url2  = "wss://selfhosted.example.com/v1"
		node1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		node2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		fp1   = "1111111111111111111111111111111111111111111111111111111111111111"
		fp2   = "2222222222222222222222222222222222222222222222222222222222222222"
	)

	if !matchActiveRelayManager("relay", url1, node1, fp1, 7, url1, node1, fp1, 0) {
		t.Fatal("expected auto-match (epoch=0) for identical active host")
	}
	if !matchActiveRelayManager("relay", url1, node1, fp1, 7, url1, strings.ToUpper(node1), strings.ToUpper(fp1), 7) {
		t.Fatal("expected exact epoch match (case-insensitive hex)")
	}
	if matchActiveRelayManager("relay", url1, node1, fp1, 7, url1, node1, fp1, 6) {
		t.Fatal("stale epoch must not match active manager")
	}
	if matchActiveRelayManager("relay", url1, node1, fp1, 7, url1, node1, fp1, -1) {
		t.Fatal("negative activeEpoch must force one-shot (no active reuse)")
	}
	if matchActiveRelayManager("tsnet", url1, node1, fp1, 7, url1, node1, fp1, 0) {
		t.Fatal("tsnet mode must not match active relay manager")
	}
	if matchActiveRelayManager("relay", url1, node1, fp1, 7, url1, node2, fp1, 0) {
		t.Fatal("different nodeID must not match")
	}
	if matchActiveRelayManager("relay", url1, node1, fp1, 7, url1, node1, fp2, 0) {
		t.Fatal("different pcFP must not match")
	}
	if matchActiveRelayManager("relay", url1, node1, fp1, 7, url2, node1, fp1, 0) {
		t.Fatal("different relayURL must not match")
	}
}

// TestPerformWebPCRequestReusesActiveRelayTunnel verifies P1-3: when target PC is the active host,
// /_iflyterm/web-session/{grant,list,revoke} reuses the existing yamux session via OpenStream
// without dialing a second Relay tunnel and leaves the tunnel healthy afterwards.
func TestPerformWebPCRequestReusesActiveRelayTunnel(t *testing.T) {
	cliSess, srvSess := newTestYamuxPair(t)

	var seenHost, seenOrigin, seenMethod, seenPath string
	var reqCount atomic.Int32
	// Mirror PC-side validateMobileInternalRequest (server/relay_p2p.go:365):
	// /_iflyterm/web-session/* MUST reject non-p2p.SignalHost (including tailterm.relay.local) with 403!
	requireSignalHost := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Host != p2p.SignalHost {
			http.Error(w, "Forbidden: invalid signal host", http.StatusForbidden)
			return false
		}
		return true
	}
	mux := http.NewServeMux()
	mux.HandleFunc(pcWebSessionPathGrant, func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		seenHost = r.Host
		seenOrigin = r.Header.Get("Origin")
		seenMethod = r.Method
		seenPath = r.URL.Path
		if !requireSignalHost(w, r) {
			return
		}
		body, _ := io.ReadAll(r.Body)
		if !bytes.Contains(body, []byte("web_session_id")) {
			http.Error(w, "missing body", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             true,
			"web_session_id": "dddddddddddddddddddddddddddddddd",
			"pc_grant_sig":   strings.Repeat("a", 128),
		})
	})
	mux.HandleFunc(pcWebSessionPathList, func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		if !requireSignalHost(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET required", http.StatusMethodNotAllowed)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "sessions": []any{}})
	})
	mux.HandleFunc(pcWebSessionPathRevoke, func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		if !requireSignalHost(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "revoked": true})
	})
	// Mirror PC-side business federation endpoints: /api/fed/pair/* MUST receive relayProxyUpstreamHost.
	mux.HandleFunc(pcFedPairMobileInvite, func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		if r.Host != relayProxyUpstreamHost {
			http.Error(w, "Forbidden: expected relayProxyUpstreamHost", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "invite": "inv-1"})
	})
	mux.HandleFunc(pcFedPairMobileAccept, func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		if r.Host != relayProxyUpstreamHost {
			http.Error(w, "Forbidden: expected relayProxyUpstreamHost", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "accepted": true})
	})

	httpSrv := &http.Server{Handler: mux}
	go func() { _ = httpSrv.Serve(srvSess) }()
	defer httpSrv.Close()

	mgr := newRelayTunnelManager(relayClientConfig{}, nil, nil, 1, nil)
	defer mgr.Close()

	var dialCount atomic.Int32
	mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
		dialCount.Add(1)
		return cliSess, nil, nil, nil, "", nil
	}
	mgr.mu.Lock()
	mgr.sess = cliSess
	mgr.relayStreamTracker = newRelayStreamTracker()
	mgr.lastState = "running"
	mgr.mu.Unlock()

	grantRes := performWebPCRequest(context.Background(), mgr, webPCRequest{
		Path:     pcWebSessionPathGrant,
		BodyJSON: `{"web_session_id":"dddddddddddddddddddddddddddddddd","login_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
	}, nil)
	if grantRes["ok"] != true || grantRes["status"] != 200 || grantRes["reused_active"] != true || grantRes["transport"] != "active_relay" {
		t.Fatalf("grant over active relay failed: %+v", grantRes)
	}
	if seenHost != p2p.SignalHost || seenOrigin != "" || seenMethod != http.MethodPost || seenPath != pcWebSessionPathGrant {
		t.Fatalf("unexpected request metadata: host=%q (want %q) origin=%q method=%q path=%q", seenHost, p2p.SignalHost, seenOrigin, seenMethod, seenPath)
	}

	listRes := performWebPCRequest(context.Background(), mgr, webPCRequest{
		Path: pcWebSessionPathList,
	}, nil)
	if listRes["ok"] != true || listRes["status"] != 200 || listRes["reused_active"] != true {
		t.Fatalf("list over active relay failed: %+v", listRes)
	}

	revokeRes := performWebPCRequest(context.Background(), mgr, webPCRequest{
		Path:     pcWebSessionPathRevoke,
		BodyJSON: `{"web_session_id":"dddddddddddddddddddddddddddddddd"}`,
	}, nil)
	if revokeRes["ok"] != true || revokeRes["status"] != 200 || revokeRes["reused_active"] != true {
		t.Fatalf("revoke over active relay failed: %+v", revokeRes)
	}

	// Verify /api/fed/pair/{mobile-invite,mobile-accept} keep relayProxyUpstreamHost (not p2p.SignalHost).
	inviteRes := performWebPCRequest(context.Background(), mgr, webPCRequest{
		Path:     pcFedPairMobileInvite,
		BodyJSON: `{"ttl_sec":300}`,
	}, nil)
	if inviteRes["ok"] != true || inviteRes["status"] != 200 {
		t.Fatalf("fed mobile-invite over active relay failed: %+v", inviteRes)
	}
	acceptRes := performWebPCRequest(context.Background(), mgr, webPCRequest{
		Path:     pcFedPairMobileAccept,
		BodyJSON: `{"invite":"inv-1"}`,
	}, nil)
	if acceptRes["ok"] != true || acceptRes["status"] != 200 {
		t.Fatalf("fed mobile-accept over active relay failed: %+v", acceptRes)
	}

	if dialCount.Load() != 0 {
		t.Fatalf("active reuse must never trigger a second dial, got dialCount=%d", dialCount.Load())
	}
	if reqCount.Load() != 5 {
		t.Fatalf("expected 5 requests on active tunnel, got %d", reqCount.Load())
	}
	// Active tunnel must remain open and usable for subsequent streams.
	if cliSess.IsClosed() {
		t.Fatal("active yamux session was unexpectedly closed")
	}
	if s, err := mgr.OpenStream(context.Background()); err != nil {
		t.Fatalf("active tunnel unusable after web pc requests: %v", err)
	} else {
		_ = s.Close()
	}

	// Non-whitelisted paths and invalid methods must be rejected before touching tunnel.
	if bad := performWebPCRequest(context.Background(), mgr, webPCRequest{Path: "/_iflyterm/p2p/negotiate"}, nil); bad["ok"] == true || bad["code"] != "invalid_path" {
		t.Fatalf("expected invalid_path for non-web-session path, got %+v", bad)
	}
	if bad := performWebPCRequest(context.Background(), mgr, webPCRequest{Method: http.MethodGet, Path: pcWebSessionPathGrant}, nil); bad["ok"] == true || bad["code"] != "invalid_method" {
		t.Fatalf("expected invalid_method for GET grant, got %+v", bad)
	}
}

// TestPerformWebPCRequestReusesActiveP2PQUIC verifies that when the active host has promoted
// to P2P QUIC, grant/list/revoke flows over the active P2P QUIC stream seamlessly.
func TestPerformWebPCRequestReusesActiveP2PQUIC(t *testing.T) {
	pcCert, pcFP, _ := generateTestPCIdentity(t)
	stateDir := t.TempDir()
	devID, err := loadOrCreateDeviceIdentity(stateDir)
	if err != nil {
		t.Fatal(err)
	}

	srvUDP, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srvUDP.Close()
	srvTr := &quic.Transport{Conn: srvUDP}
	defer srvTr.Close()

	srvTLS := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		MaxVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{pcCert},
		ClientAuth:   tls.RequireAnyClientCert,
		NextProtos:   []string{p2p.ALPN},
	}
	ln, err := srvTr.Listen(srvTLS, &quic.Config{MaxIncomingStreams: 64})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Accept one QUIC connection and serve HTTP over its streams.
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		conn, aerr := ln.Accept(ctx)
		if aerr != nil {
			return
		}
		defer conn.CloseWithError(0, "test done")
		streamLn := &quicSingleConnListener{conn: conn}
		hSrv := &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == pcWebSessionPathGrant {
					if r.Host != p2p.SignalHost {
						http.Error(w, "Forbidden: invalid signal host", http.StatusForbidden)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "via": "p2p"})
					return
				}
				http.NotFound(w, r)
			}),
		}
		_ = hSrv.Serve(streamLn)
	}()

	cliUDP, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer cliUDP.Close()
	cliTr := &quic.Transport{Conn: cliUDP}
	defer cliTr.Close()

	cliTLS := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true,
		Certificates:       []tls.Certificate{devID.Cert},
		NextProtos:         []string{p2p.ALPN},
		VerifyConnection: func(cs tls.ConnectionState) error {
			return relayVerifyPeerSPKI(cs, p2p.ALPN, pcFP)
		},
	}
	qConn, err := cliTr.Dial(ctx, srvUDP.LocalAddr(), cliTLS, &quic.Config{})
	if err != nil {
		t.Fatalf("quic dial failed: %v", err)
	}
	defer qConn.CloseWithError(0, "done")

	mgr := newRelayTunnelManager(relayClientConfig{PCFP: pcFP}, devID, nil, 1, nil)
	defer mgr.Close()
	mgr.mu.Lock()
	mgr.p2pConn = qConn
	mgr.p2pPath = p2p.TransportLANP2P
	mgr.lastState = "running"
	mgr.mu.Unlock()

	res := performWebPCRequest(ctx, mgr, webPCRequest{
		Path:     pcWebSessionPathGrant,
		BodyJSON: `{"web_session_id":"dddddddddddddddddddddddddddddddd"}`,
	}, nil)
	if res["ok"] != true || res["status"] != 200 || res["reused_active"] != true || res["transport"] != "active_p2p" {
		t.Fatalf("expected active_p2p grant success, got %+v", res)
	}
	if !strings.Contains(res["body"].(string), `"via":"p2p"`) {
		t.Fatalf("unexpected body: %v", res["body"])
	}
	_ = qConn.CloseWithError(0, "done")
	cancel()
	<-srvDone
}

type quicSingleConnListener struct {
	conn *quic.Conn
}

func (l *quicSingleConnListener) Accept() (net.Conn, error) {
	st, err := l.conn.AcceptStream(l.conn.Context())
	if err != nil {
		return nil, err
	}
	return p2p.NewQUICStreamConn(l.conn, st), nil
}

func (l *quicSingleConnListener) Close() error   { return l.conn.CloseWithError(0, "closed") }
func (l *quicSingleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

// mockRelayAndPC simulates the Relay /v1/connect?purpose=mux endpoint + PC ALPNMux TLS 1.3 mTLS + yamux server.
type mockRelayAndPC struct {
	srv            *httptest.Server
	pcCert         tls.Certificate
	pcFP           string
	nodeID         string
	rejectClient   atomic.Bool
	simulateOff    atomic.Bool
	activeConns    atomic.Int32
	totalConns     atomic.Int32
	lastClientFP   string
	mu             sync.Mutex
	closedSessions chan struct{}
}

func startMockRelayAndPC(t *testing.T, handler http.Handler) *mockRelayAndPC {
	t.Helper()
	pcCert, pcFP, nodeID := generateTestPCIdentity(t)
	m := &mockRelayAndPC{
		pcCert:         pcCert,
		pcFP:           pcFP,
		nodeID:         nodeID,
		closedSessions: make(chan struct{}, 32),
	}

	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/connect" || r.URL.Query().Get("purpose") != "mux" {
			http.NotFound(w, r)
			return
		}
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer ws.CloseNow()

		if m.simulateOff.Load() {
			raw, _ := json.Marshal(relayControlMsg{Type: "error", Code: "pc_offline"})
			_ = ws.Write(r.Context(), websocket.MessageText, raw)
			return
		}

		m.totalConns.Add(1)
		m.activeConns.Add(1)
		defer func() {
			m.activeConns.Add(-1)
			select {
			case m.closedSessions <- struct{}{}:
			default:
			}
		}()

		readyRaw, _ := json.Marshal(relayControlMsg{Type: "ready", SessionID: "1234567890abcdef1234567890abcdef"})
		if err := ws.Write(r.Context(), websocket.MessageText, readyRaw); err != nil {
			return
		}

		rawConn := newRelayChunkedConn(websocket.NetConn(r.Context(), ws, websocket.MessageBinary), relayWriteChunkSize)
		tlsCfg := &tls.Config{
			MinVersion:             tls.VersionTLS13,
			MaxVersion:             tls.VersionTLS13,
			SessionTicketsDisabled: true,
			Certificates:           []tls.Certificate{m.pcCert},
			ClientAuth:             tls.RequireAnyClientCert,
			NextProtos:             []string{relayALPNMux},
			VerifyConnection: func(cs tls.ConnectionState) error {
				if m.rejectClient.Load() {
					return errors.New("revoked client cert")
				}
				if len(cs.PeerCertificates) == 0 {
					return errors.New("missing client cert")
				}
				m.mu.Lock()
				m.lastClientFP = relayCertSPKIFP(cs.PeerCertificates[0])
				m.mu.Unlock()
				return nil
			},
		}
		tlsSrv := tls.Server(rawConn, tlsCfg)
		defer tlsSrv.Close()
		if err := tlsSrv.HandshakeContext(r.Context()); err != nil {
			return
		}
		yCfg := relayDefaultYamuxConfig()
		yCfg.EnableKeepAlive = false
		ySrv, err := yamux.Server(tlsSrv, yCfg)
		if err != nil {
			return
		}
		defer ySrv.Close()

		hSrv := &http.Server{Handler: handler}
		_ = hSrv.Serve(ySrv)
	}))
	t.Cleanup(func() { m.srv.Close() })
	return m
}

// TestPerformWebPCRequestOneShotLifecycleAndNoLeak verifies non-active host one-shot ALPNMux
// mTLS requests: full end-to-end grant/list/revoke, immediate teardown with zero lingering slots
// or goroutine leaks, PC FP pinning mismatch rejection, revoked cert classification, and offline handling.
func TestPerformWebPCRequestOneShotLifecycleAndNoLeak(t *testing.T) {
	relayAllowLoopbackForTest = true
	defer func() { relayAllowLoopbackForTest = false }()

	stateDir := t.TempDir()
	devID, err := loadOrCreateDeviceIdentity(stateDir)
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc(pcWebSessionPathGrant, func(w http.ResponseWriter, r *http.Request) {
		if r.Host != p2p.SignalHost || r.Method != http.MethodPost {
			http.Error(w, "Forbidden: invalid signal host", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             true,
			"web_session_id": "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
			"pc_grant_sig":   strings.Repeat("b", 128),
		})
	})
	mux.HandleFunc(pcWebSessionPathList, func(w http.ResponseWriter, r *http.Request) {
		if r.Host != p2p.SignalHost {
			http.Error(w, "Forbidden: invalid signal host", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "sessions": []string{"s1"}})
	})
	mux.HandleFunc(pcWebSessionPathRevoke, func(w http.ResponseWriter, r *http.Request) {
		if r.Host != p2p.SignalHost {
			http.Error(w, "Forbidden: invalid signal host", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})

	mock := startMockRelayAndPC(t, mux)
	relayURL := "ws" + strings.TrimPrefix(mock.srv.URL, "http") + "/v1"

	// 1. One-shot grant over Mode 1 static token
	res := performWebPCRequest(context.Background(), nil, webPCRequest{
		StateDir:   stateDir,
		RelayURL:   relayURL,
		NodeID:     mock.nodeID,
		PCFP:       mock.pcFP,
		RelayToken: "static-vip-token",
		Path:       pcWebSessionPathGrant,
		BodyJSON:   `{"web_session_id":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"}`,
	}, nil)
	if res["ok"] != true || res["status"] != 200 || res["reused_active"] != false || res["transport"] != "oneshot_relay" {
		t.Fatalf("one-shot grant failed: %+v", res)
	}
	mock.mu.Lock()
	seenClientFP := mock.lastClientFP
	mock.mu.Unlock()
	if seenClientFP != devID.SPKIFP {
		t.Fatalf("PC observed wrong mobile cert FP: got %q want %q", seenClientFP, devID.SPKIFP)
	}

	// Wait for server-side connection teardown confirming zero lingering Relay tunnel slot.
	select {
	case <-mock.closedSessions:
	case <-time.After(3 * time.Second):
		t.Fatalf("one-shot connection did not close cleanly on server (activeConns=%d)", mock.activeConns.Load())
	}
	if mock.activeConns.Load() != 0 {
		t.Fatalf("expected 0 activeConns after one-shot close, got %d", mock.activeConns.Load())
	}

	// 2. Repeated one-shot list/revoke calls to verify no goroutine leak.
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	for i := 0; i < 6; i++ {
		p := pcWebSessionPathList
		body := ""
		if i%2 == 1 {
			p = pcWebSessionPathRevoke
			body = `{"web_session_id":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"}`
		}
		r := performWebPCRequest(context.Background(), nil, webPCRequest{
			StateDir:   stateDir,
			RelayURL:   relayURL,
			NodeID:     mock.nodeID,
			PCFP:       mock.pcFP,
			RelayToken: "static-vip-token",
			Path:       p,
			BodyJSON:   body,
		}, nil)
		if r["ok"] != true || r["status"] != 200 {
			t.Fatalf("one-shot iteration %d (%s) failed: %+v", i, p, r)
		}
		select {
		case <-mock.closedSessions:
		case <-time.After(3 * time.Second):
			t.Fatalf("iteration %d did not close server session", i)
		}
	}

	// Give runtime a brief settle window for deferred HTTP/WS goroutines to exit.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseGoroutines+4 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	afterGoroutines := runtime.NumGoroutine()
	if afterGoroutines > baseGoroutines+6 {
		t.Fatalf("potential goroutine leak after 6 one-shot connections: before=%d after=%d", baseGoroutines, afterGoroutines)
	}

	// 3. Wrong PC FP (MITM defense) must fail TLS pinning.
	wrongFP := strings.Repeat("f", 64)
	if wrongFP == mock.pcFP {
		wrongFP = strings.Repeat("0", 64)
	}
	mitmRes := performWebPCRequest(context.Background(), nil, webPCRequest{
		StateDir:   stateDir,
		RelayURL:   relayURL,
		NodeID:     mock.nodeID,
		PCFP:       wrongFP,
		RelayToken: "static-vip-token",
		Path:       pcWebSessionPathGrant,
		BodyJSON:   `{}`,
	}, nil)
	if mitmRes["ok"] == true || mitmRes["code"] != "tls_error" {
		t.Fatalf("expected tls_error on PC FP mismatch, got %+v", mitmRes)
	}

	// 4. PC rejecting mobile cert (revoked) must classify as code="revoked".
	mock.rejectClient.Store(true)
	revRes := performWebPCRequest(context.Background(), nil, webPCRequest{
		StateDir:   stateDir,
		RelayURL:   relayURL,
		NodeID:     mock.nodeID,
		PCFP:       mock.pcFP,
		RelayToken: "static-vip-token",
		Path:       pcWebSessionPathGrant,
		BodyJSON:   `{}`,
	}, nil)
	mock.rejectClient.Store(false)
	if revRes["ok"] == true || revRes["code"] != "revoked" {
		t.Fatalf("expected revoked when PC rejects client cert, got %+v", revRes)
	}

	// 5. PC offline on Relay must classify as code="pc_offline".
	mock.simulateOff.Store(true)
	offRes := performWebPCRequest(context.Background(), nil, webPCRequest{
		StateDir:   stateDir,
		RelayURL:   relayURL,
		NodeID:     mock.nodeID,
		PCFP:       mock.pcFP,
		RelayToken: "static-vip-token",
		Path:       pcWebSessionPathGrant,
		BodyJSON:   `{}`,
	}, nil)
	mock.simulateOff.Store(false)
	if offRes["ok"] == true || offRes["code"] != "pc_offline" {
		t.Fatalf("expected pc_offline, got %+v", offRes)
	}

	// 6. Mode 2 ift1 full passport one-shot request succeeds and closes cleanly.
	_, issuerPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	validPassport, _ := issueTestFullPassport(t, issuerPriv, "gh:998877", "free", "full", 3, now-60, now+3600)
	mode2Res := performWebPCRequest(context.Background(), nil, webPCRequest{
		StateDir:   stateDir,
		RelayURL:   relayURL,
		NodeID:     mock.nodeID,
		PCFP:       mock.pcFP,
		RelayToken: validPassport,
		Path:       pcWebSessionPathGrant,
		BodyJSON:   `{"web_session_id":"ffffffffffffffffffffffffffffffff"}`,
	}, nil)
	if mode2Res["ok"] != true || mode2Res["status"] != 200 || mode2Res["reused_active"] != false || mode2Res["transport"] != "oneshot_relay" {
		t.Fatalf("Mode 2 one-shot grant failed: %+v", mode2Res)
	}
	select {
	case <-mock.closedSessions:
	case <-time.After(3 * time.Second):
		t.Fatalf("Mode 2 one-shot session did not close cleanly (activeConns=%d)", mock.activeConns.Load())
	}
}

func TestWebPCRequestTimeout(t *testing.T) {
	if got := webPCRequestTimeout(pcFedPairMobileAccept); got != 45*time.Second {
		t.Fatalf("mobile-accept timeout = %v, want 45s", got)
	}
	if got := webPCRequestTimeout(pcFedPairMobileInvite); got != 45*time.Second {
		t.Fatalf("mobile-invite timeout = %v, want 45s", got)
	}
	if got := webPCRequestTimeout(pcWebSessionPathGrant); got != 25*time.Second {
		t.Fatalf("web-session grant timeout = %v, want 25s", got)
	}
	if got := webPCRequestTimeout(pcWebSessionPathList); got != 25*time.Second {
		t.Fatalf("web-session list timeout = %v, want 25s", got)
	}
	if got := webPCRequestTimeout(pcWebSessionPathRevoke); got != 25*time.Second {
		t.Fatalf("web-session revoke timeout = %v, want 25s", got)
	}
}
