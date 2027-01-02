package main

import (
	"bufio"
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
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hashicorp/yamux"
)

const (
	relayALPNMux  = "tailterm-mux/1"
	relayALPNPair = "tailterm-pair/1"

	relayPathConnect  = "/v1/connect"
	relayPathUnbind   = "/v1/unbind"
	relayPathBindings = "/v1/bindings"
	relayZeroNodeID   = "00000000000000000000000000000000"

	relayHeaderTs    = "X-TT-Ts"
	relayHeaderNonce = "X-TT-Nonce"
	relayHeaderNode  = "X-TT-Node"
	relayHeaderSig   = "X-TT-Sig"
	relayHeaderCert  = "X-TT-Cert"

	relayPairCBLabel  = "tailterm-pair-cb-v1"
	relayPairProofPfx = "tailterm-pair-proof-v1\x00"

	relayMaxControlRead = 4096
	relayMaxDataRead    = 64 * 1024
	relayWriteChunkSize = 32 * 1024
	relayMaxPairFrame   = 8 * 1024

	localProxyTokenHeader = "X-TailTerm-Local-Token"
	localProxyCookieName  = "tt_local_token"
	localProxyQueryParam  = "local_token"
)

type relayControlMsg struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id,omitempty"`
	Code      string `json:"code,omitempty"`
	Message   string `json:"message,omitempty"`
}

type relayPairReq struct {
	Version      int    `json:"version"`
	Proof        string `json:"proof"`
	DeviceName   string `json:"device_name"`
	DeviceModel  string `json:"device_model"`
	AppVersion   string `json:"app_version"`
	NeedPassport bool   `json:"need_passport,omitempty"`
}

type relayPairResp struct {
	OK            bool   `json:"ok"`
	DeviceID      string `json:"device_id,omitempty"`
	PCName        string `json:"pc_name,omitempty"`
	DeviceFP      string `json:"device_fp,omitempty"`
	RelayPassport string `json:"relay_passport,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	Message       string `json:"message,omitempty"`
}

type relayIdentity struct {
	PrivateKey ed25519.PrivateKey
	PublicKey  ed25519.PublicKey
	Cert       tls.Certificate
	Leaf       *x509.Certificate
	SPKIFP     string
}

func relayRandomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func relayIsLowerHex(s string, n int) bool {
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

func relayCertSPKIFP(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

var deviceIdentityMu sync.Mutex

func loadOrCreateDeviceIdentity(stateDir string) (*relayIdentity, error) {
	deviceIdentityMu.Lock()
	defer deviceIdentityMu.Unlock()
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	keyPath := filepath.Join(stateDir, "device-identity.key")
	certPath := filepath.Join(stateDir, "device-identity.crt")

	keyPEM, kerr := os.ReadFile(keyPath)
	certPEM, cerr := os.ReadFile(certPath)
	if kerr == nil && cerr == nil {
		if tlsCert, err := tls.X509KeyPair(certPEM, keyPEM); err == nil && len(tlsCert.Certificate) > 0 {
			if leaf, perr := x509.ParseCertificate(tlsCert.Certificate[0]); perr == nil {
				if priv, ok := tlsCert.PrivateKey.(ed25519.PrivateKey); ok {
					tlsCert.Leaf = leaf
					return &relayIdentity{
						PrivateKey: priv,
						PublicKey:  priv.Public().(ed25519.PublicKey),
						Cert:       tlsCert,
						Leaf:       leaf,
						SPKIFP:     relayCertSPKIFP(leaf),
					}, nil
				}
			}
		}
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	var sb [16]byte
	if _, err := rand.Read(sb[:]); err != nil {
		return nil, err
	}
	sb[0] &= 0x7F
	serial := new(big.Int).SetBytes(sb[:])
	if serial.Sign() <= 0 {
		serial = big.NewInt(1)
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "tailterm-mobile"},
		NotBefore:    now.Add(-24 * time.Hour),
		NotAfter:     now.AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	kBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	cBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := atomicWriteFile0600(keyPath, kBytes); err != nil {
		return nil, err
	}
	if err := atomicWriteFile0600(certPath, cBytes); err != nil {
		return nil, err
	}
	return &relayIdentity{
		PrivateKey: priv,
		PublicKey:  pub,
		Cert:       tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv, Leaf: leaf},
		Leaf:       leaf,
		SPKIFP:     relayCertSPKIFP(leaf),
	}, nil
}

func relayComputeEdgeSig(token, method, path, nodeID, sessionID string, ts int64, nonce string) string {
	canon := strings.ToUpper(method) + "\n" + path + "\n" + nodeID + "\n" + sessionID + "\n" + strconv.FormatInt(ts, 10) + "\n" + nonce
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(canon))
	return hex.EncodeToString(mac.Sum(nil))
}

func relaySignEdgeHeaders(hdr http.Header, token, canonicalHost, method, path, nodeID, actionParam string, now time.Time) error {
	nonce, err := relayRandomHex(16)
	if err != nil {
		return err
	}
	ts := now.Unix()
	hdr.Set(relayHeaderNode, nodeID)
	hdr.Set(relayHeaderTs, strconv.FormatInt(ts, 10))
	hdr.Set(relayHeaderNonce, nonce)
	tok := strings.TrimSpace(token)
	if tok == "" {
		return nil
	}
	if relayIsPassportToken(tok) {
		fp, err := relayParseFullPassport(tok)
		if err != nil {
			return err
		}
		hdr.Set(relayHeaderCert, fp.CertHeader)
		hdr.Set(relayHeaderSig, relayComputeEdgeV2Sig(fp.PrivateKey, canonicalHost, method, path, nodeID, actionParam, ts, nonce))
		return nil
	}
	// Legacy Mode 1 HMAC (sessionID passed as actionParam when path=/v1/data, empty otherwise).
	sessionID := ""
	if strings.HasPrefix(actionParam, "session=") {
		sessionID = strings.TrimPrefix(actionParam, "session=")
	}
	hdr.Set(relayHeaderSig, relayComputeEdgeSig(tok, method, path, nodeID, sessionID, ts, nonce))
	return nil
}

func relayComputePairProof(pairCodeHex string, cb []byte, pcFPHex, deviceFPHex string) (string, error) {
	if !relayIsLowerHex(pairCodeHex, 32) || len(cb) != 32 || !relayIsLowerHex(pcFPHex, 64) || !relayIsLowerHex(deviceFPHex, 64) {
		return "", errors.New("invalid pair proof inputs")
	}
	codeB, _ := hex.DecodeString(pairCodeHex)
	pcB, _ := hex.DecodeString(pcFPHex)
	devB, _ := hex.DecodeString(deviceFPHex)
	mac := hmac.New(sha256.New, codeB)
	mac.Write([]byte(relayPairProofPfx))
	mac.Write(cb)
	mac.Write(pcB)
	mac.Write(devB)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func relayVerifyPeerSPKI(cs tls.ConnectionState, expectedALPN, expectedFPHex string) error {
	if cs.Version != tls.VersionTLS13 {
		return fmt.Errorf("unexpected TLS version 0x%x", cs.Version)
	}
	if cs.DidResume {
		return errors.New("TLS session resumption forbidden")
	}
	if cs.NegotiatedProtocol != expectedALPN {
		return fmt.Errorf("unexpected ALPN %q (want %q)", cs.NegotiatedProtocol, expectedALPN)
	}
	if len(cs.PeerCertificates) == 0 {
		return errors.New("missing PC certificate")
	}
	leaf := cs.PeerCertificates[0]
	if _, ok := leaf.PublicKey.(ed25519.PublicKey); !ok {
		return errors.New("PC certificate must use Ed25519")
	}
	gotFP := relayCertSPKIFP(leaf)
	if !relayIsLowerHex(expectedFPHex, 64) {
		return errors.New("invalid expected PC fingerprint")
	}
	gotB, _ := hex.DecodeString(gotFP)
	expB, _ := hex.DecodeString(expectedFPHex)
	if subtle.ConstantTimeCompare(gotB, expB) != 1 {
		return errors.New("PC 证书指纹不匹配（疑似中间人攻击或电脑已更换身份）")
	}
	return nil
}

func relayBuildConnectURL(baseURL, purpose string) (string, string, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("invalid relay URL: %q", baseURL)
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "wss":
		u.Scheme = "wss"
	case "https":
		u.Scheme = "wss"
	case "ws", "http":
		if !relayAllowLoopbackForTest || !relayIsLoopbackHost(u.Hostname()) {
			return "", "", fmt.Errorf("中转地址必须使用 wss://（收到 %q）", u.Scheme)
		}
		u.Scheme = "ws"
	default:
		return "", "", fmt.Errorf("中转地址必须使用 wss://（收到 %q）", u.Scheme)
	}
	p := strings.TrimRight(u.Path, "/")
	p = strings.TrimSuffix(p, "/v1")
	u.Path = p + relayPathConnect
	u.RawQuery = "purpose=" + url.QueryEscape(purpose)
	u.Fragment = ""
	return u.String(), u.Path, nil
}

func relaySanitizeMeta(s string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 64
	}
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if r < 0x20 || r == 0x7F || !utf8.ValidRune(r) {
			continue
		}
		b.WriteRune(r)
		n++
		if n >= maxRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func relayWriteLenJSON(w io.Writer, v any, maxSize int) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(raw) > maxSize {
		return fmt.Errorf("frame too large: %d", len(raw))
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(raw)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err = w.Write(raw)
	return err
}

func relayReadLenJSON(r io.Reader, out any, maxSize int) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := int(binary.BigEndian.Uint32(hdr[:]))
	if n <= 0 || n > maxSize {
		return fmt.Errorf("invalid frame size: %d", n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return err
	}
	return json.Unmarshal(buf, out)
}

type relayChunkedConn struct {
	net.Conn
	maxChunk int
}

func newRelayChunkedConn(c net.Conn, maxChunk int) net.Conn {
	if maxChunk <= 0 {
		maxChunk = relayWriteChunkSize
	}
	return &relayChunkedConn{Conn: c, maxChunk: maxChunk}
}

func (c *relayChunkedConn) Write(p []byte) (int, error) {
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

func relayDefaultYamuxConfig() *yamux.Config {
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

// --- Local Loopback Auth Middleware (protects both TSNET & RELAY loopback proxies against CSRF/CSWSH & local malicious apps) ---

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

func isCacheableXtermAssetRequest(r *http.Request) bool {
	if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.URL.RawPath != "" {
		return false
	}
	switch r.URL.Path {
	case "/assets/xterm/xterm.js", "/assets/xterm/addon-fit.js", "/assets/xterm/xterm.css":
		return true
	default:
		return false
	}
}

type staticAssetCacheGuardWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *staticAssetCacheGuardWriter) WriteHeader(statusCode int) {
	if !w.wroteHeader {
		w.wroteHeader = true
		if statusCode != http.StatusOK && statusCode != http.StatusNotModified {
			w.Header().Set("Cache-Control", "no-store")
		}
	}
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *staticAssetCacheGuardWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (w *staticAssetCacheGuardWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *staticAssetCacheGuardWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// nonStaticCacheGuardWriter enforces a single-value Cache-Control: no-store header at
// WriteHeader time (after ReverseProxy.copyHeader copies upstream headers) so upstream
// Cache-Control headers never produce duplicate values or weaken no-store guarantees,
// while preserving Flusher (SSE) and Hijacker (WebSocket Upgrade) semantics.
type nonStaticCacheGuardWriter struct {
	http.ResponseWriter
	wroteHeader bool
	hijacked    bool
}

func (w *nonStaticCacheGuardWriter) WriteHeader(statusCode int) {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.Header().Set("Cache-Control", "no-store")
	}
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *nonStaticCacheGuardWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (w *nonStaticCacheGuardWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *nonStaticCacheGuardWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		w.hijacked = true
		return h.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

func (w *nonStaticCacheGuardWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func newLocalAuthMiddleware(proxyPort int, localToken string, next http.Handler) http.Handler {
	expectedOriginHost := fmt.Sprintf("127.0.0.1:%d", proxyPort)
	tokBytes := []byte(localToken)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isStaticAsset := isCacheableXtermAssetRequest(r)
		w.Header().Set("Referrer-Policy", "no-referrer")

		// Step 0: Reject DNS Rebinding via unexpected Host header.
		if !strings.EqualFold(strings.TrimSpace(r.Host), expectedOriginHost) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Connection", "close")
			http.Error(w, "Forbidden: invalid Host", http.StatusForbidden)
			return
		}

		// Step 1: Strict Origin check BEFORE anything else (blocks cross-site browser CSWSH/CSRF).
		if orig := strings.TrimSpace(r.Header.Get("Origin")); orig != "" {
			u, err := url.Parse(orig)
			if err != nil || !strings.EqualFold(u.Scheme, "http") || !strings.EqualFold(u.Host, expectedOriginHost) {
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Connection", "close")
				http.Error(w, "Forbidden: invalid Origin", http.StatusForbidden)
				return
			}
		}

		// Step 2: Always intercept GET /?local_token=... FIRST (even if Cookie already exists!)
		// so local_token is never left in WebView location.href / history or forwarded to PC.
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			q := r.URL.Query()
			if qv := strings.TrimSpace(q.Get(localProxyQueryParam)); qv != "" {
				if subtle.ConstantTimeCompare([]byte(qv), tokBytes) != 1 {
					w.Header().Set("Cache-Control", "no-store")
					w.Header().Set("Connection", "close")
					http.Error(w, "Unauthorized: invalid local proxy token", http.StatusUnauthorized)
					return
				}
				http.SetCookie(w, &http.Cookie{
					Name:     localProxyCookieName,
					Value:    localToken,
					Path:     "/",
					HttpOnly: true,
					SameSite: http.SameSiteStrictMode,
				})
				q.Del(localProxyQueryParam)
				redir := "/"
				if enc := q.Encode(); enc != "" {
					redir += "?" + enc
				}
				w.Header().Set("Cache-Control", "no-store")
				http.Redirect(w, r, redir, http.StatusFound)
				return
			}
		}

		// Step 3: Constant-time token validation via Header or HttpOnly Cookie.
		authorized := false
		if hv := strings.TrimSpace(r.Header.Get(localProxyTokenHeader)); hv != "" {
			if subtle.ConstantTimeCompare([]byte(hv), tokBytes) == 1 {
				authorized = true
			}
		}
		if !authorized {
			if c, err := r.Cookie(localProxyCookieName); err == nil && c.Value != "" {
				if subtle.ConstantTimeCompare([]byte(c.Value), tokBytes) == 1 {
					authorized = true
				}
			}
		}

		if !authorized {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Connection", "close")
			http.Error(w, "Unauthorized: missing local proxy token", http.StatusUnauthorized)
			return
		}

		if isStaticAsset {
			next.ServeHTTP(&staticAssetCacheGuardWriter{ResponseWriter: w}, r)
			return
		}
		nw := &nonStaticCacheGuardWriter{ResponseWriter: w}
		next.ServeHTTP(nw, r)
		if !nw.wroteHeader && !nw.hijacked {
			nw.Header().Set("Cache-Control", "no-store")
		}
	})
}

// stripLocalTokenCookie removes only tt_local_token from Cookie headers while preserving upstream cookies (e.g. wt_mirror_token).
func stripLocalTokenCookie(hdr http.Header) {
	rawCookies := hdr.Values("Cookie")
	if len(rawCookies) == 0 {
		return
	}
	var kept []string
	for _, line := range rawCookies {
		for _, part := range strings.Split(line, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			eq := strings.IndexByte(part, '=')
			if eq > 0 && strings.TrimSpace(part[:eq]) == localProxyCookieName {
				continue
			}
			kept = append(kept, part)
		}
	}
	if len(kept) == 0 {
		hdr.Del("Cookie")
	} else {
		hdr.Set("Cookie", strings.Join(kept, "; "))
	}
}
