package relayproto

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

const (
	ALPNMux  = "tailterm-mux/1"
	ALPNPair = "tailterm-pair/1"
	ALPNWeb  = "tailterm-web/1"

	PathPC       = "/v1/pc"
	PathConnect  = "/v1/connect"
	PathData     = "/v1/data"
	PathUnbind   = "/v1/unbind"
	PathBindings = "/v1/bindings"

	ZeroNodeID = "00000000000000000000000000000000"

	HeaderTs    = "X-TT-Ts"
	HeaderNonce = "X-TT-Nonce"
	HeaderNode  = "X-TT-Node"
	HeaderSig   = "X-TT-Sig"
	HeaderCert  = "X-TT-Cert"

	PairCBLabel           = "tailterm-pair-cb-v1"
	PairProofPfx          = "tailterm-pair-proof-v1\x00"
	RelayRegPrefix        = "tailterm-relay-reg-v1"
	RelayRegPrefixV2      = "tailterm-relay-reg-v2"
	PassportSignPrefix    = "iflyterm-passport-v1\x00"
	EdgeV2SignPrefix      = "iflyterm-edge-v2"
	AuthV1SignPrefix      = "iflyterm-auth-v1"
	WebGrantSignPrefix    = "iflyterm-web-grant-v1"
	WebHMACV1SignPrefix   = "iflyterm-web-hmac-v1"
	RevocationsSignPrefix = "iflyterm-revocations-v1\x00"
	DirectorySignPrefix   = "iflyterm-directory-v1\x00"

	MaxControlReadLimit   = 4096
	MaxDataReadLimit      = 64 * 1024
	DataWriteChunkSize    = 32 * 1024
	MaxPairFrameSize      = 8 * 1024
	MaxCertHeaderLen      = 1536
	MaxPassportPayloadLen = 1024

	CloseReplaced     websocket.StatusCode = 4001
	ClosePCOffline    websocket.StatusCode = 4004
	CloseBusy         websocket.StatusCode = 4008
	CloseHostLimit    websocket.StatusCode = 4009
	CloseUnbound      websocket.StatusCode = 4010
	CloseTokenExpired websocket.StatusCode = 4011
	CloseNotBound     websocket.StatusCode = 4012
)

// ControlMsg is the JSON frame used on /v1/pc and pre-ready /v1/connect & /v1/data.
type ControlMsg struct {
	Type         string `json:"type"`
	Nonce        string `json:"nonce,omitempty"`
	ServerTS     int64  `json:"server_ts,omitempty"`
	NodeID       string `json:"node_id,omitempty"`
	PubKey       string `json:"pub_key,omitempty"`
	Sig          string `json:"sig,omitempty"`
	RegVer       int    `json:"reg_ver,omitempty"`
	Rebind       bool   `json:"rebind,omitempty"`
	HostLabel    string `json:"host_label,omitempty"`
	HeartbeatSec int    `json:"heartbeat_sec,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	Purpose      string `json:"purpose,omitempty"`
	TS           int64  `json:"ts,omitempty"`
	Code         string `json:"code,omitempty"`
	Message      string `json:"message,omitempty"`
	MaxHosts     int    `json:"max_hosts,omitempty"`
	BoundCount   int    `json:"bound_count,omitempty"`
}

// PairReq is sent from mobile to PC inside ALPN tailterm-pair/1 TLS 1.3.
type PairReq struct {
	Version      int    `json:"version"`
	Proof        string `json:"proof"`
	DeviceName   string `json:"device_name"`
	DeviceModel  string `json:"device_model"`
	AppVersion   string `json:"app_version"`
	NeedPassport bool   `json:"need_passport,omitempty"`
}

// PairResp is sent from PC to mobile inside ALPN tailterm-pair/1 TLS 1.3.
type PairResp struct {
	OK            bool   `json:"ok"`
	DeviceID      string `json:"device_id,omitempty"`
	PCName        string `json:"pc_name,omitempty"`
	DeviceFP      string `json:"device_fp,omitempty"`
	RelayPassport string `json:"relay_passport,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	Message       string `json:"message,omitempty"`
}

// Identity holds a long-lived Ed25519 key pair, self-signed X.509 cert and derived IDs.
type Identity struct {
	PrivateKey ed25519.PrivateKey
	PublicKey  ed25519.PublicKey
	Cert       tls.Certificate
	Leaf       *x509.Certificate
	SPKIFP     string // 64-char lowercase hex SHA-256(RawSubjectPublicKeyInfo)
	NodeID     string // 32-char lowercase hex SHA-256(Ed25519PubKey32)[:16]
}

// RandomHex generates n random bytes encoded as 2*n lowercase hex chars.
func RandomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// IsLowerHex returns true iff s has exact length n and contains only [0-9a-f].
func IsLowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// DeriveNodeID computes node_id = hex(SHA-256(pub)[:16]) from a 32-byte Ed25519 public key.
func DeriveNodeID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:16])
}

// CertSPKIFP computes 64-char lowercase hex SHA-256(cert.RawSubjectPublicKeyInfo).
func CertSPKIFP(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// DeriveEd25519SPKIFP derives the 64-char lowercase hex SHA-256(SPKI DER) directly from a
// 32-byte Ed25519 public key using standard library x509.MarshalPKIXPublicKey.
func DeriveEd25519SPKIFP(pub ed25519.PublicKey) (string, error) {
	if len(pub) != ed25519.PublicKeySize {
		return "", errors.New("invalid ed25519 public key length")
	}
	spkiDER, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(spkiDER)
	return hex.EncodeToString(sum[:]), nil
}

// GenerateIdentity creates a new Ed25519 identity with NotBefore backdated 24h and 128-bit SerialNumber.
func GenerateIdentity(commonName string) (*Identity, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return buildIdentity(pub, priv, commonName)
}

func buildIdentity(pub ed25519.PublicKey, priv ed25519.PrivateKey, commonName string) (*Identity, error) {
	var serialBytes [16]byte
	if _, err := rand.Read(serialBytes[:]); err != nil {
		return nil, err
	}
	serialBytes[0] &= 0x7F // ensure positive big.Int
	serial := new(big.Int).SetBytes(serialBytes[:])
	if serial.Sign() <= 0 {
		serial = big.NewInt(1)
	}

	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    now.Add(-24 * time.Hour),
		NotAfter:     now.AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	tlsCert := tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
		Leaf:        leaf,
	}
	return &Identity{
		PrivateKey: priv,
		PublicKey:  pub,
		Cert:       tlsCert,
		Leaf:       leaf,
		SPKIFP:     CertSPKIFP(leaf),
		NodeID:     DeriveNodeID(pub),
	}, nil
}

func atomicWriteFile0600(path string, data []byte) error {
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// LoadOrCreateIdentity loads an Ed25519 key+cert pair from disk or creates and saves a new one.
// It refuses to overwrite existing files on transient read/permission errors to protect node_id stability.
func LoadOrCreateIdentity(keyPath, certPath, commonName string) (*Identity, error) {
	keyPEM, kerr := os.ReadFile(keyPath)
	certPEM, cerr := os.ReadFile(certPath)
	if kerr == nil && cerr == nil {
		tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil || len(tlsCert.Certificate) == 0 {
			return nil, fmt.Errorf("corrupt identity keypair at %s: %w", keyPath, err)
		}
		leaf, perr := x509.ParseCertificate(tlsCert.Certificate[0])
		priv, okPriv := tlsCert.PrivateKey.(ed25519.PrivateKey)
		if perr != nil || !okPriv {
			return nil, fmt.Errorf("invalid ed25519 identity at %s", keyPath)
		}
		pub := priv.Public().(ed25519.PublicKey)
		tlsCert.Leaf = leaf
		return &Identity{
			PrivateKey: priv,
			PublicKey:  pub,
			Cert:       tlsCert,
			Leaf:       leaf,
			SPKIFP:     CertSPKIFP(leaf),
			NodeID:     DeriveNodeID(pub),
		}, nil
	}
	// Only generate a brand-new identity if BOTH files genuinely do not exist.
	if !os.IsNotExist(kerr) || !os.IsNotExist(cerr) {
		if kerr != nil && !os.IsNotExist(kerr) {
			return nil, fmt.Errorf("read identity key %s: %w", keyPath, kerr)
		}
		if cerr != nil && !os.IsNotExist(cerr) {
			return nil, fmt.Errorf("read identity cert %s: %w", certPath, cerr)
		}
		return nil, fmt.Errorf("partial identity state: keyErr=%v certErr=%v (refusing to overwrite)", kerr, cerr)
	}

	id, err := GenerateIdentity(commonName)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(certPath), 0700); err != nil {
		return nil, err
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(id.PrivateKey)
	if err != nil {
		return nil, err
	}
	kBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	cBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: id.Leaf.Raw})
	if err := atomicWriteFile0600(keyPath, kBytes); err != nil {
		return nil, err
	}
	if err := atomicWriteFile0600(certPath, cBytes); err != nil {
		return nil, err
	}
	return id, nil
}

// CanonicalHost normalizes a host[:port] string (lowercase, strips default :443).
func CanonicalHost(hostport string) string {
	h := strings.ToLower(strings.TrimSpace(hostport))
	if h == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(h)
	if err == nil {
		if port == "443" || port == "" {
			if strings.Contains(host, ":") {
				return "[" + host + "]"
			}
			return host
		}
		return net.JoinHostPort(host, port)
	}
	return h
}

// CanonicalHostFromURL extracts CanonicalHost from a ws/wss/http/https URL.
func CanonicalHostFromURL(rawURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid relay url: %q", rawURL)
	}
	return CanonicalHost(u.Host), nil
}

// EdgeCanonicalString constructs the canonical string for Relay edge HMAC authentication.
func EdgeCanonicalString(method, path, nodeID, sessionID string, ts int64, nonce string) string {
	return strings.ToUpper(method) + "\n" + path + "\n" + nodeID + "\n" + sessionID + "\n" + strconv.FormatInt(ts, 10) + "\n" + nonce
}

// ComputeEdgeSig returns 64-char lowercase hex HMAC-SHA256 for Relay edge auth.
func ComputeEdgeSig(token, method, path, nodeID, sessionID string, ts int64, nonce string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(EdgeCanonicalString(method, path, nodeID, sessionID, ts, nonce)))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyEdgeSig checks gotSig against any active token in constant time.
func VerifyEdgeSig(tokens []string, gotSig, method, path, nodeID, sessionID string, ts int64, nonce string) bool {
	if !IsLowerHex(gotSig, 64) {
		return false
	}
	gotBytes, err := hex.DecodeString(gotSig)
	if err != nil {
		return false
	}
	canon := []byte(EdgeCanonicalString(method, path, nodeID, sessionID, ts, nonce))
	matched := false
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		mac := hmac.New(sha256.New, []byte(tok))
		mac.Write(canon)
		if hmac.Equal(gotBytes, mac.Sum(nil)) {
			matched = true
		}
	}
	return matched
}

// SignEdgeHeaders populates X-TT-* headers on an HTTP request header map.
// It supports both Mode 1 legacy static HMAC tokens and Mode 2 ift1 Ed25519 passports.
// canonicalHost is required for Mode 2 (v2 Ed25519 edge signatures); actionParam is
// the canonical action query parameter (e.g. "", "purpose=mux", "purpose=pair", "session=<32hex>").
func SignEdgeHeaders(hdr http.Header, token, canonicalHost, method, path, nodeID, actionParam string, now time.Time) error {
	nonce, err := RandomHex(16)
	if err != nil {
		return err
	}
	ts := now.Unix()
	hdr.Set(HeaderNode, nodeID)
	hdr.Set(HeaderTs, strconv.FormatInt(ts, 10))
	hdr.Set(HeaderNonce, nonce)
	tok := strings.TrimSpace(token)
	if tok == "" {
		return nil
	}
	if IsPassportToken(tok) {
		p, err := ParseFullPassport(tok)
		if err != nil {
			return err
		}
		if !isValidCanonicalHost(canonicalHost) {
			return errors.New("valid canonicalHost is required for ift1 passport edge signing")
		}
		if strings.ContainsAny(method+path+nodeID+actionParam, "\r\n\x00") {
			return errors.New("invalid characters in edge signing parameters")
		}
		hdr.Set(HeaderCert, p.CertHeader)
		hdr.Set(HeaderSig, ComputeEdgeV2Sig(p.PrivateKey, canonicalHost, method, path, nodeID, actionParam, ts, nonce))
		return nil
	}
	sessionID := ""
	if strings.HasPrefix(actionParam, "session=") {
		sessionID = strings.TrimPrefix(actionParam, "session=")
	}
	hdr.Set(HeaderSig, ComputeEdgeSig(tok, method, path, nodeID, sessionID, ts, nonce))
	return nil
}

// BuildRegSignMessage builds the domain-bound Ed25519 registration message (v1).
func BuildRegSignMessage(canonicalHost, nodeID, nonce string, serverTS int64) []byte {
	return []byte(RelayRegPrefix + "\n" + CanonicalHost(canonicalHost) + "\n" + PathPC + "\n" + nodeID + "\n" + nonce + "\n" + strconv.FormatInt(serverTS, 10))
}

// BuildRegSignMessageV2 builds the domain-bound Ed25519 registration message (v2) covering explicit rebind flag.
func BuildRegSignMessageV2(canonicalHost, nodeID, nonce string, serverTS int64, rebind bool) []byte {
	rf := "0"
	if rebind {
		rf = "1"
	}
	return []byte(RelayRegPrefixV2 + "\n" + CanonicalHost(canonicalHost) + "\n" + PathPC + "\n" + nodeID + "\n" + nonce + "\n" + strconv.FormatInt(serverTS, 10) + "\n" + rf)
}

// BuildWebGrantSignMessage builds the domain-bound message signed by the PC's Ed25519 identity key
// when authorizing a temporary web gateway session.
func BuildWebGrantSignMessage(gatewayHost, nodeID, pcFP, loginID, webSessionID, gwFP string, expiresAt int64) ([]byte, error) {
	if !isValidCanonicalHost(gatewayHost) {
		return nil, errors.New("invalid gatewayHost")
	}
	if !IsLowerHex(nodeID, 32) {
		return nil, errors.New("invalid nodeID")
	}
	if !IsLowerHex(pcFP, 64) {
		return nil, errors.New("invalid pcFP")
	}
	if !IsLowerHex(loginID, 32) {
		return nil, errors.New("invalid loginID")
	}
	if !IsLowerHex(webSessionID, 32) {
		return nil, errors.New("invalid webSessionID")
	}
	if !IsLowerHex(gwFP, 64) {
		return nil, errors.New("invalid gwFP")
	}
	if expiresAt <= 0 {
		return nil, errors.New("invalid expiresAt")
	}
	msg := WebGrantSignPrefix + "\n" +
		CanonicalHost(gatewayHost) + "\n" +
		nodeID + "\n" +
		pcFP + "\n" +
		loginID + "\n" +
		webSessionID + "\n" +
		gwFP + "\n" +
		strconv.FormatInt(expiresAt, 10)
	return []byte(msg), nil
}

// SignWebGrant signs a PC web-session grant receipt and returns its 128-char lowercase hex signature.
func SignWebGrant(priv ed25519.PrivateKey, gatewayHost, nodeID, pcFP, loginID, webSessionID, gwFP string, expiresAt int64) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", errors.New("invalid ed25519 private key")
	}
	msg, err := BuildWebGrantSignMessage(gatewayHost, nodeID, pcFP, loginID, webSessionID, gwFP, expiresAt)
	if err != nil {
		return "", err
	}
	sig := ed25519.Sign(priv, msg)
	return hex.EncodeToString(sig), nil
}

// VerifyWebGrantSig verifies a 128-char lowercase hex Ed25519 PC web-session grant receipt.
func VerifyWebGrantSig(pub ed25519.PublicKey, gotSigHex, gatewayHost, nodeID, pcFP, loginID, webSessionID, gwFP string, expiresAt int64) bool {
	if len(pub) != ed25519.PublicKeySize || !IsLowerHex(gotSigHex, 128) {
		return false
	}
	msg, err := BuildWebGrantSignMessage(gatewayHost, nodeID, pcFP, loginID, webSessionID, gwFP, expiresAt)
	if err != nil {
		return false
	}
	sigBytes, err := hex.DecodeString(gotSigHex)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(pub, msg, sigBytes)
}

// WebHMACV1CanonicalString constructs the body-bound canonical string for Mode 1 static VIP HMAC
// requests from mobile to the Web gateway.
func WebHMACV1CanonicalString(canonicalHost, method, path string, rawBody []byte, ts int64, nonce string) string {
	sum := sha256.Sum256(rawBody)
	return WebHMACV1SignPrefix + "\n" +
		CanonicalHost(canonicalHost) + "\n" +
		strings.ToUpper(method) + "\n" +
		path + "\n" +
		hex.EncodeToString(sum[:]) + "\n" +
		strconv.FormatInt(ts, 10) + "\n" +
		nonce
}

// ComputeWebHMACV1Sig computes the 64-char lowercase hex body-bound HMAC-SHA256 for Mode 1 Web gateway calls.
func ComputeWebHMACV1Sig(token, canonicalHost, method, path string, rawBody []byte, ts int64, nonce string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(WebHMACV1CanonicalString(canonicalHost, method, path, rawBody, ts, nonce)))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyWebHMACV1Sig verifies a 64-char lowercase hex body-bound HMAC-SHA256 against any active token in constant time.
func VerifyWebHMACV1Sig(tokens []string, gotSigHex, canonicalHost, method, path string, rawBody []byte, ts int64, nonce string) bool {
	if !IsLowerHex(gotSigHex, 64) || !isValidCanonicalHost(canonicalHost) {
		return false
	}
	if strings.ContainsAny(method+path+nonce, "\r\n\x00") {
		return false
	}
	gotBytes, err := hex.DecodeString(gotSigHex)
	if err != nil {
		return false
	}
	canon := []byte(WebHMACV1CanonicalString(canonicalHost, method, path, rawBody, ts, nonce))
	matched := false
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		mac := hmac.New(sha256.New, []byte(tok))
		mac.Write(canon)
		if hmac.Equal(gotBytes, mac.Sum(nil)) {
			matched = true
		}
	}
	return matched
}

// SignWebGatewayHeaders populates body-bound X-TT-* headers for mobile -> Web gateway API calls.
// Mode 2 (ift1 passport) uses AuthV1; Mode 1 (static VIP token) uses iflyterm-web-hmac-v1.
func SignWebGatewayHeaders(hdr http.Header, token, canonicalHost, method, path string, rawBody []byte, now time.Time) error {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return errors.New("empty relay token")
	}
	if IsPassportToken(tok) {
		return SignAuthHeaders(hdr, tok, canonicalHost, method, path, rawBody, now)
	}
	if !isValidCanonicalHost(canonicalHost) {
		return errors.New("invalid canonicalHost")
	}
	if strings.ContainsAny(method+path, "\r\n\x00") {
		return errors.New("invalid method or path")
	}
	nonce, err := RandomHex(16)
	if err != nil {
		return err
	}
	ts := now.Unix()
	hdr.Set(HeaderTs, strconv.FormatInt(ts, 10))
	hdr.Set(HeaderNonce, nonce)
	hdr.Set(HeaderSig, ComputeWebHMACV1Sig(tok, canonicalHost, method, path, rawBody, ts, nonce))
	return nil
}

// ComputePairProof computes hex(HMAC-SHA256(raw16(code), "tailterm-pair-proof-v1\0"||cb||raw32(pcFP)||raw32(deviceFP))).
func ComputePairProof(pairCodeHex string, cb []byte, pcFPHex, deviceFPHex string) (string, error) {
	if !IsLowerHex(pairCodeHex, 32) {
		return "", errors.New("invalid pair code format")
	}
	if len(cb) != 32 {
		return "", errors.New("invalid channel binding length")
	}
	if !IsLowerHex(pcFPHex, 64) || !IsLowerHex(deviceFPHex, 64) {
		return "", errors.New("invalid fingerprint format")
	}
	codeBytes, _ := hex.DecodeString(pairCodeHex)
	pcFPBytes, _ := hex.DecodeString(pcFPHex)
	devFPBytes, _ := hex.DecodeString(deviceFPHex)

	mac := hmac.New(sha256.New, codeBytes)
	mac.Write([]byte(PairProofPfx))
	mac.Write(cb)
	mac.Write(pcFPBytes)
	mac.Write(devFPBytes)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// VerifyPairProof verifies the channel-bound HMAC proof in constant time.
func VerifyPairProof(gotProofHex, pairCodeHex string, cb []byte, pcFPHex, deviceFPHex string) bool {
	if !IsLowerHex(gotProofHex, 64) {
		return false
	}
	expected, err := ComputePairProof(pairCodeHex, cb, pcFPHex, deviceFPHex)
	if err != nil {
		return false
	}
	gotBytes, err1 := hex.DecodeString(gotProofHex)
	expBytes, err2 := hex.DecodeString(expected)
	if err1 != nil || err2 != nil {
		return false
	}
	return hmac.Equal(gotBytes, expBytes)
}

// VerifyPeerSPKI checks TLS 1.3, !DidResume, Ed25519 leaf cert, expected ALPN, and optional expected SPKI FP.
// Returns the verified peer SPKI fingerprint (64-char lowercase hex).
func VerifyPeerSPKI(cs tls.ConnectionState, expectedALPN, expectedFPHex string) (string, error) {
	if cs.Version != tls.VersionTLS13 {
		return "", fmt.Errorf("unexpected tls version: 0x%x", cs.Version)
	}
	if cs.DidResume {
		return "", errors.New("tls session resumption forbidden")
	}
	if expectedALPN != "" && cs.NegotiatedProtocol != expectedALPN {
		return "", fmt.Errorf("unexpected ALPN %q (want %q)", cs.NegotiatedProtocol, expectedALPN)
	}
	if len(cs.PeerCertificates) == 0 {
		return "", errors.New("missing peer certificate")
	}
	leaf := cs.PeerCertificates[0]
	if _, ok := leaf.PublicKey.(ed25519.PublicKey); !ok {
		return "", errors.New("peer certificate must use Ed25519 public key")
	}
	gotFP := CertSPKIFP(leaf)
	if expectedFPHex != "" {
		if !IsLowerHex(expectedFPHex, 64) {
			return "", errors.New("invalid expected fingerprint")
		}
		gotB, _ := hex.DecodeString(gotFP)
		expB, _ := hex.DecodeString(expectedFPHex)
		if subtle.ConstantTimeCompare(gotB, expB) != 1 {
			return "", errors.New("peer certificate fingerprint mismatch")
		}
	}
	return gotFP, nil
}

// SanitizeMetadata strips ASCII control characters (<0x20, 0x7F) and truncates to maxRunes.
func SanitizeMetadata(s string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 64
	}
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(s) {
		if r < 0x20 || r == 0x7F || !utf8.ValidRune(r) {
			continue
		}
		b.WriteRune(r)
		count++
		if count >= maxRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// WriteLenJSON writes a 4-byte big-endian length prefix followed by JSON payload.
func WriteLenJSON(w io.Writer, v any, maxSize int) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(raw) > maxSize {
		return fmt.Errorf("frame too large: %d > %d", len(raw), maxSize)
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(raw)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err = w.Write(raw)
	return err
}

// ReadLenJSON reads a 4-byte big-endian length-prefixed JSON payload up to maxSize.
func ReadLenJSON(r io.Reader, out any, maxSize int) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := int(binary.BigEndian.Uint32(hdr[:]))
	if n <= 0 || n > maxSize {
		return fmt.Errorf("invalid frame length: %d", n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return err
	}
	return json.Unmarshal(buf, out)
}

// ChunkedConn wraps a net.Conn (e.g. websocket.NetConn) to split writes > maxChunk into <= maxChunk writes.
type ChunkedConn struct {
	net.Conn
	maxChunk int
}

// NewChunkedConn wraps conn so every Write splits into chunks <= maxChunk bytes.
func NewChunkedConn(conn net.Conn, maxChunk int) net.Conn {
	if maxChunk <= 0 {
		maxChunk = DataWriteChunkSize
	}
	return &ChunkedConn{Conn: conn, maxChunk: maxChunk}
}

func (c *ChunkedConn) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > c.maxChunk {
			chunk = p[:c.maxChunk]
		}
		n, err := c.Conn.Write(chunk)
		total += n
		if err != nil {
			return total, err
		}
		p = p[n:]
	}
	return total, nil
}

// DefaultYamuxConfig returns the unified yamux config per v1.2 design.
func DefaultYamuxConfig() *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.AcceptBacklog = 64
	cfg.EnableKeepAlive = true
	cfg.KeepAliveInterval = 20 * time.Second
	cfg.ConnectionWriteTimeout = 15 * time.Second
	cfg.MaxStreamWindowSize = 512 * 1024
	cfg.StreamOpenTimeout = 15 * time.Second
	cfg.StreamCloseTimeout = 30 * time.Second
	cfg.LogOutput = io.Discard
	return cfg
}

func isLoopbackRelayHost(hostport string) bool {
	h := hostport
	if parsed, _, err := net.SplitHostPort(hostport); err == nil {
		h = parsed
	}
	h = strings.Trim(strings.ToLower(strings.TrimSpace(h)), "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// ParseRelayEndpointBase normalizes a base relay URL (e.g. wss://host/v1 or wss://host)
// and appends subPath (e.g. "/v1/pc") while preserving query parameters.
// Non-loopback relays strictly require wss:// (or https://).
func BuildRelayWSURL(baseURL, endpointPath, rawQuery string) (string, string, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("invalid relay URL: %q", baseURL)
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "https":
		u.Scheme = "wss"
	case "wss":
		u.Scheme = "wss"
	case "http", "ws":
		if !isLoopbackRelayHost(u.Host) {
			return "", "", fmt.Errorf("insecure relay scheme %q not allowed for non-loopback host (use wss://)", u.Scheme)
		}
		u.Scheme = "ws"
	default:
		return "", "", fmt.Errorf("unsupported relay scheme: %q", u.Scheme)
	}
	// Strip trailing /v1 or / so joining endpointPath (/v1/...) is always canonical.
	p := strings.TrimRight(u.Path, "/")
	p = strings.TrimSuffix(p, "/v1")
	u.Path = p + endpointPath
	u.RawQuery = rawQuery
	u.Fragment = ""
	return u.String(), u.Path, nil
}
