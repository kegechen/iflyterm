package relayproto

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"testing"
	"time"
)

// TestCrossPlatformVectors locks down exact byte-level outputs shared with Android tsnet-bridge.
func TestCrossPlatformVectors(t *testing.T) {
	// 1. CanonicalHost
	cases := map[string]string{
		"Relay.Example.COM:443":  "relay.example.com",
		"relay.example.com":      "relay.example.com",
		"Relay.Example.COM:8443": "relay.example.com:8443",
		"[::1]:443":              "[::1]",
		"[::1]:18445":            "[::1]:18445",
	}
	for in, want := range cases {
		if got := CanonicalHost(in); got != want {
			t.Fatalf("CanonicalHost(%q) = %q, want %q", in, got, want)
		}
	}

	// 2. Edge HMAC fixed vector
	gotSig := ComputeEdgeSig(
		"0123456789abcdef0123456789abcdef",
		"GET",
		"/v1/pc",
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"",
		1735190000,
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	)
	if !IsLowerHex(gotSig, 64) {
		t.Fatalf("invalid sig: %q", gotSig)
	}
	if !VerifyEdgeSig(
		[]string{"wrong-token", "0123456789abcdef0123456789abcdef"},
		gotSig,
		"GET",
		"/v1/pc",
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"",
		1735190000,
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	) {
		t.Fatal("VerifyEdgeSig failed for valid multi-token")
	}
	if VerifyEdgeSig(
		[]string{"wrong-token"},
		gotSig,
		"GET",
		"/v1/pc",
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"",
		1735190000,
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	) {
		t.Fatal("VerifyEdgeSig accepted wrong token")
	}

	// 3. Pair proof fixed vector (raw16 code + 32-byte cb + raw32 pc_fp + raw32 dev_fp)
	codeHex := "00112233445566778899aabbccddeeff"
	cb := bytes.Repeat([]byte{0x42}, 32)
	pcFP := "1111111111111111111111111111111111111111111111111111111111111111"
	devFP := "2222222222222222222222222222222222222222222222222222222222222222"
	proof, err := ComputePairProof(codeHex, cb, pcFP, devFP)
	if err != nil {
		t.Fatalf("ComputePairProof error: %v", err)
	}
	if !VerifyPairProof(proof, codeHex, cb, pcFP, devFP) {
		t.Fatal("VerifyPairProof failed")
	}
	if VerifyPairProof(proof, codeHex, bytes.Repeat([]byte{0x43}, 32), pcFP, devFP) {
		t.Fatal("VerifyPairProof accepted wrong channel binding")
	}

	// Print deterministic vectors for cross-check with Android tsnet-bridge tests.
	t.Logf("VECTOR_EDGE_SIG=%s", gotSig)
	t.Logf("VECTOR_PAIR_PROOF=%s", proof)

	// 4. Registration domain-bound message
	regMsg := BuildRegSignMessage("Relay.Example.COM:443", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", 1735190000)
	wantReg := "tailterm-relay-reg-v1\nrelay.example.com\n/v1/pc\naaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\ncccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc\n1735190000"
	if string(regMsg) != wantReg {
		t.Fatalf("regMsg = %q, want %q", string(regMsg), wantReg)
	}
}

func TestIdentityAndSanitize(t *testing.T) {
	dir := t.TempDir()
	keyPath := dir + "/id.key"
	certPath := dir + "/id.crt"
	id1, err := LoadOrCreateIdentity(keyPath, certPath, "tailterm-pc")
	if err != nil {
		t.Fatalf("LoadOrCreateIdentity create: %v", err)
	}
	if !IsLowerHex(id1.SPKIFP, 64) || !IsLowerHex(id1.NodeID, 32) {
		t.Fatalf("invalid derived ids: fp=%s node=%s", id1.SPKIFP, id1.NodeID)
	}
	if !id1.Leaf.NotBefore.Before(time.Now().Add(-20 * time.Hour)) {
		t.Fatalf("NotBefore should be backdated 24h, got %v", id1.Leaf.NotBefore)
	}
	id2, err := LoadOrCreateIdentity(keyPath, certPath, "tailterm-pc")
	if err != nil {
		t.Fatalf("LoadOrCreateIdentity reload: %v", err)
	}
	if id1.SPKIFP != id2.SPKIFP || id1.NodeID != id2.NodeID {
		t.Fatalf("reloaded identity mismatch")
	}
	// Verify Ed25519 sign/verify
	msg := BuildRegSignMessage("example.com", id1.NodeID, hex.EncodeToString(bytes.Repeat([]byte{0xab}, 32)), 1700000000)
	sig := ed25519.Sign(id1.PrivateKey, msg)
	if !ed25519.Verify(id1.PublicKey, msg, sig) {
		t.Fatal("ed25519 verify failed")
	}

	// SanitizeMetadata strips ANSI escape & control chars
	dirty := "\x1b[31mEvil\x07\r\nDevice\x7fName"
	if got := SanitizeMetadata(dirty, 64); got != "[31mEvilDeviceName" {
		t.Fatalf("SanitizeMetadata(%q) = %q", dirty, got)
	}
}

func TestBuildRelayWSURL(t *testing.T) {
	u, p, err := BuildRelayWSURL("wss://relay.example.com/v1", PathPC, "")
	if err != nil || u != "wss://relay.example.com/v1/pc" || p != "/v1/pc" {
		t.Fatalf("got u=%q p=%q err=%v", u, p, err)
	}
	u2, p2, err := BuildRelayWSURL("https://relay.example.com/prefix/v1/", PathData, "session=1234")
	if err != nil || u2 != "wss://relay.example.com/prefix/v1/data?session=1234" || p2 != "/prefix/v1/data" {
		t.Fatalf("got u2=%q p2=%q err=%v", u2, p2, err)
	}
	if _, _, err := BuildRelayWSURL("ws://relay.example.com/v1", PathPC, ""); err == nil {
		t.Fatal("expected non-loopback ws:// to be rejected")
	}
	if _, _, err := BuildRelayWSURL("ws://127.0.0.1:18445/v1", PathPC, ""); err != nil {
		t.Fatalf("expected loopback ws:// to be allowed for local tests, got: %v", err)
	}
}

func TestWebGatewayCryptoPrimitives(t *testing.T) {
	if ALPNMux != "tailterm-mux/1" || ALPNPair != "tailterm-pair/1" || ALPNWeb != "tailterm-web/1" {
		t.Fatalf("unexpected ALPN constants: mux=%q pair=%q web=%q", ALPNMux, ALPNPair, ALPNWeb)
	}

	// 1. DeriveEd25519SPKIFP must match CertSPKIFP byte-for-byte via x509.MarshalPKIXPublicKey.
	id, err := GenerateIdentity("pc-test")
	if err != nil {
		t.Fatalf("GenerateIdentity: %v", err)
	}
	derivedFP, err := DeriveEd25519SPKIFP(id.PublicKey)
	if err != nil {
		t.Fatalf("DeriveEd25519SPKIFP: %v", err)
	}
	if derivedFP != id.SPKIFP {
		t.Fatalf("DeriveEd25519SPKIFP=%q != CertSPKIFP=%q", derivedFP, id.SPKIFP)
	}
	if _, err := DeriveEd25519SPKIFP(ed25519.PublicKey([]byte("short"))); err == nil {
		t.Fatal("expected error for invalid ed25519 public key length")
	}

	// 2. WebGrant Ed25519 receipt sign/verify & tamper rejection.
	gwID, err := GenerateIdentity("gw-test")
	if err != nil {
		t.Fatalf("GenerateIdentity gw: %v", err)
	}
	loginID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	webSessID := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	exp := time.Now().Unix() + 3600
	msg, err := BuildWebGrantSignMessage("App.Ifly.Qzz.IO:443", id.NodeID, id.SPKIFP, loginID, webSessID, gwID.SPKIFP, exp)
	if err != nil {
		t.Fatalf("BuildWebGrantSignMessage: %v", err)
	}
	wantPrefix := "iflyterm-web-grant-v1\napp.ifly.qzz.io\n"
	if !bytes.HasPrefix(msg, []byte(wantPrefix)) {
		t.Fatalf("unexpected grant message prefix: %q", string(msg))
	}
	sigHex, err := SignWebGrant(id.PrivateKey, "app.ifly.qzz.io", id.NodeID, id.SPKIFP, loginID, webSessID, gwID.SPKIFP, exp)
	if err != nil {
		t.Fatalf("SignWebGrant: %v", err)
	}
	if !VerifyWebGrantSig(id.PublicKey, sigHex, "APP.IFLY.QZZ.IO:443", id.NodeID, id.SPKIFP, loginID, webSessID, gwID.SPKIFP, exp) {
		t.Fatal("VerifyWebGrantSig failed for valid receipt")
	}
	// Tampering any bound field or pubkey must fail.
	if VerifyWebGrantSig(id.PublicKey, sigHex, "evil.ifly.qzz.io", id.NodeID, id.SPKIFP, loginID, webSessID, gwID.SPKIFP, exp) {
		t.Fatal("VerifyWebGrantSig accepted tampered gateway_host")
	}
	if VerifyWebGrantSig(id.PublicKey, sigHex, "app.ifly.qzz.io", id.NodeID, gwID.SPKIFP, loginID, webSessID, gwID.SPKIFP, exp) {
		t.Fatal("VerifyWebGrantSig accepted tampered pc_fp")
	}
	if VerifyWebGrantSig(id.PublicKey, sigHex, "app.ifly.qzz.io", id.NodeID, id.SPKIFP, loginID, webSessID, gwID.SPKIFP, exp+1) {
		t.Fatal("VerifyWebGrantSig accepted tampered expires_at")
	}
	if VerifyWebGrantSig(gwID.PublicKey, sigHex, "app.ifly.qzz.io", id.NodeID, id.SPKIFP, loginID, webSessID, gwID.SPKIFP, exp) {
		t.Fatal("VerifyWebGrantSig accepted wrong pubkey")
	}

	// 3. Mode 1 body-bound HMAC (iflyterm-web-hmac-v1) tamper rejection.
	tok := "0123456789abcdef0123456789abcdef"
	body := []byte(`{"lid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","selected_code":"42"}`)
	ts := int64(1735190000)
	nonce := "cccccccccccccccccccccccccccccccc"
	hmacSig := ComputeWebHMACV1Sig(tok, "app.ifly.qzz.io:443", "POST", "/_web/api/login/approve", body, ts, nonce)
	if !VerifyWebHMACV1Sig([]string{"wrong", tok}, hmacSig, "APP.IFLY.QZZ.IO", "POST", "/_web/api/login/approve", body, ts, nonce) {
		t.Fatal("VerifyWebHMACV1Sig failed for valid body-bound request")
	}
	// Body tampering must fail immediately.
	tamperedBody := []byte(`{"lid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","selected_code":"99"}`)
	if VerifyWebHMACV1Sig([]string{tok}, hmacSig, "app.ifly.qzz.io", "POST", "/_web/api/login/approve", tamperedBody, ts, nonce) {
		t.Fatal("VerifyWebHMACV1Sig accepted tampered body")
	}
	// Host or path tampering must fail.
	if VerifyWebHMACV1Sig([]string{tok}, hmacSig, "other.example.com", "POST", "/_web/api/login/approve", body, ts, nonce) {
		t.Fatal("VerifyWebHMACV1Sig accepted tampered host")
	}
	if VerifyWebHMACV1Sig([]string{tok}, hmacSig, "app.ifly.qzz.io", "POST", "/_web/api/login/reject", body, ts, nonce) {
		t.Fatal("VerifyWebHMACV1Sig accepted tampered path")
	}
}
