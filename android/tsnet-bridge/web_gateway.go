package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/kegechen/iflyterm/p2p"
)

const (
	relayDefaultWebGatewayHost = "app.ifly.qzz.io"
	relayWebHMACV1SignPfx      = "iflyterm-web-hmac-v1"

	webPathLoginScan      = "/_web/api/login/scan"
	webPathLoginApprove   = "/_web/api/login/approve"
	webPathLoginReject    = "/_web/api/login/reject"
	webPathSessionsRevoke = "/_web/api/sessions/revoke"

	pcWebSessionPathGrant  = "/_iflyterm/web-session/grant"
	pcWebSessionPathList   = "/_iflyterm/web-session/list"
	pcWebSessionPathRevoke = "/_iflyterm/web-session/revoke"
	pcFedPairMobileInvite  = "/api/fed/pair/mobile-invite"
	pcFedPairMobileAccept  = "/api/fed/pair/mobile-accept"

	maxWebGatewayReqBytes  = 64 * 1024
	maxWebGatewayRespBytes = 256 * 1024
	maxWebPCReqBytes       = 64 * 1024
	maxWebPCRespBytes      = 256 * 1024
)

func isValidWebCanonicalHost(canonicalHost string) bool {
	h := relayCanonicalHost(canonicalHost)
	return h != "" && !strings.ContainsAny(h, "\r\n\x00 ")
}

func isAllowedWebGatewayPath(p string) bool {
	switch p {
	case webPathLoginScan, webPathLoginApprove, webPathLoginReject, webPathSessionsRevoke:
		return true
	default:
		return false
	}
}

func isAllowedPCWebSessionPath(p string) bool {
	switch p {
	case pcWebSessionPathGrant, pcWebSessionPathList, pcWebSessionPathRevoke,
		pcFedPairMobileInvite, pcFedPairMobileAccept:
		return true
	default:
		return false
	}
}

// relayWebHMACV1CanonicalString constructs the exact Mode 1 body-bound canonical string
// matching server/internal/relayproto.WebHMACV1CanonicalString byte-for-byte.
func relayWebHMACV1CanonicalString(canonicalHost, method, path string, rawBody []byte, ts int64, nonce string) string {
	sum := sha256.Sum256(rawBody)
	return relayWebHMACV1SignPfx + "\n" +
		relayCanonicalHost(canonicalHost) + "\n" +
		strings.ToUpper(method) + "\n" +
		path + "\n" +
		hex.EncodeToString(sum[:]) + "\n" +
		strconv.FormatInt(ts, 10) + "\n" +
		nonce
}

// relayComputeWebHMACV1Sig computes the 64-char lowercase hex Mode 1 body-bound HMAC-SHA256
// matching server/internal/relayproto.ComputeWebHMACV1Sig byte-for-byte.
func relayComputeWebHMACV1Sig(token, canonicalHost, method, path string, rawBody []byte, ts int64, nonce string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(relayWebHMACV1CanonicalString(canonicalHost, method, path, rawBody, ts, nonce)))
	return hex.EncodeToString(mac.Sum(nil))
}

// relaySignWebGatewayHeaders populates body-bound X-TT-* headers for mobile -> Web gateway calls.
// Mode 2 (ift1 passport) uses AuthV1; Mode 1 (static VIP HMAC token) uses iflyterm-web-hmac-v1.
func relaySignWebGatewayHeaders(hdr http.Header, token, canonicalHost, method, path string, rawBody []byte, now time.Time) error {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return errors.New("empty relay token")
	}
	if !isValidWebCanonicalHost(canonicalHost) {
		return errors.New("invalid canonicalHost")
	}
	if strings.ContainsAny(method+path, "\r\n\x00") {
		return errors.New("invalid method or path")
	}
	if relayIsPassportToken(tok) {
		return relaySignAuthHeaders(hdr, tok, canonicalHost, method, path, rawBody, now)
	}
	nonce, err := relayRandomHex(16)
	if err != nil {
		return err
	}
	ts := now.Unix()
	hdr.Set(relayHeaderTs, strconv.FormatInt(ts, 10))
	hdr.Set(relayHeaderNonce, nonce)
	hdr.Set(relayHeaderSig, relayComputeWebHMACV1Sig(tok, canonicalHost, method, path, rawBody, ts, nonce))
	return nil
}

func isOfficialWebGatewayHost(canonHost string) bool {
	return canonHost == relayDefaultWebGatewayHost
}

func parseGatewayResponseError(respRaw []byte) (parsedOK *bool, code string, errMsg string) {
	var parsed map[string]any
	if json.Unmarshal(respRaw, &parsed) != nil || parsed == nil {
		return nil, "", ""
	}
	if v, ok := parsed["ok"].(bool); ok {
		parsedOK = &v
	}
	if c, ok := parsed["code"].(string); ok && strings.TrimSpace(c) != "" {
		code = strings.TrimSpace(c)
	} else if c, ok := parsed["error_code"].(string); ok && strings.TrimSpace(c) != "" {
		code = strings.TrimSpace(c)
	}
	if e, ok := parsed["error"].(string); ok && strings.TrimSpace(e) != "" {
		errMsg = redactTsnetText(strings.TrimSpace(e))
	} else if m, ok := parsed["message"].(string); ok && strings.TrimSpace(m) != "" {
		errMsg = redactTsnetText(strings.TrimSpace(m))
	}
	return parsedOK, code, errMsg
}

// performWebGatewayPost executes a body-bound signed POST from Android to the public Web gateway
// (/_web/api/login/{scan,approve,reject} or /_web/api/sessions/revoke).
func performWebGatewayPost(ctx context.Context, gatewayBaseURL, endpointPath, bodyJSON, relayToken string, outerTLS *tls.Config) map[string]any {
	endpointPath = strings.TrimSpace(endpointPath)
	if !isAllowedWebGatewayPath(endpointPath) {
		return map[string]any{
			"ok":     false,
			"status": 0,
			"body":   "",
			"code":   "invalid_path",
			"error":  "unsupported web gateway endpoint path",
		}
	}

	base := strings.TrimRight(strings.TrimSpace(gatewayBaseURL), "/")
	if base == "" {
		return map[string]any{
			"ok":     false,
			"status": 0,
			"body":   "",
			"code":   "invalid_url",
			"error":  "empty web gateway url",
		}
	}
	baseU, err := url.Parse(base)
	if err != nil || baseU.Host == "" {
		return map[string]any{
			"ok":     false,
			"status": 0,
			"body":   "",
			"code":   "invalid_url",
			"error":  "invalid web gateway url",
		}
	}
	if baseU.User != nil || baseU.RawQuery != "" || baseU.ForceQuery || baseU.Fragment != "" || baseU.RawPath != "" {
		return map[string]any{
			"ok":     false,
			"status": 0,
			"body":   "",
			"code":   "invalid_url",
			"error":  "web gateway url must not contain userinfo, query, or fragment",
		}
	}
	if baseU.Path != "" && baseU.Path != "/" {
		return map[string]any{
			"ok":     false,
			"status": 0,
			"body":   "",
			"code":   "invalid_url",
			"error":  "web gateway url must not contain custom path",
		}
	}
	if p := baseU.Port(); p != "" {
		pn, perr := strconv.Atoi(p)
		if perr != nil || pn < 1 || pn > 65535 {
			return map[string]any{
				"ok":     false,
				"status": 0,
				"body":   "",
				"code":   "invalid_url",
				"error":  "invalid web gateway port",
			}
		}
	}

	scheme := strings.ToLower(baseU.Scheme)
	isAllowedLoopback := relayAllowLoopbackForTest && relayIsLoopbackHost(baseU.Hostname())
	if scheme != "https" && !(scheme == "http" && isAllowedLoopback) {
		return map[string]any{
			"ok":     false,
			"status": 0,
			"body":   "",
			"code":   "insecure_url",
			"error":  "web gateway url must use https://",
		}
	}

	canonHost := relayCanonicalHost(baseU.Host)
	if !isValidWebCanonicalHost(canonHost) {
		return map[string]any{
			"ok":     false,
			"status": 0,
			"body":   "",
			"code":   "invalid_url",
			"error":  "invalid web gateway host",
		}
	}

	tok := strings.TrimSpace(relayToken)
	if tok == "" {
		return map[string]any{
			"ok":     false,
			"status": 0,
			"body":   "",
			"code":   "missing_token",
			"error":  "empty relay token",
		}
	}
	if relayIsPassportToken(tok) {
		// Fail-closed: official ift1 passports may ONLY be sent to the built-in official Web gateway host.
		if !isOfficialWebGatewayHost(canonHost) && !isAllowedLoopback {
			return map[string]any{
				"ok":     false,
				"status": 0,
				"body":   "",
				"code":   "non_official_gateway",
				"error":  "refused: official passport cannot be sent to non-official web gateway",
			}
		}
		fp, perr := relayParseFullPassport(tok)
		if perr != nil || fp.Payload.Scope != "full" {
			return map[string]any{
				"ok":     false,
				"status": 0,
				"body":   "",
				"code":   "invalid_passport",
				"error":  "invalid or non-full passport",
			}
		}
		nowSec := time.Now().Unix()
		if fp.Payload.IAT <= 0 || fp.Payload.IAT > nowSec+relayClockSkewSec {
			return map[string]any{
				"ok":     false,
				"status": 0,
				"body":   "",
				"code":   "token_expired",
				"error":  "passport issued_at invalid or in future",
			}
		}
		if nowSec >= fp.Payload.EXP {
			return map[string]any{
				"ok":     false,
				"status": 0,
				"body":   "",
				"code":   "token_expired",
				"error":  "passport expired",
			}
		}
	}

	rawBody := []byte(bodyJSON)
	if len(rawBody) == 0 {
		rawBody = []byte("{}")
	}
	if len(rawBody) > maxWebGatewayReqBytes {
		return map[string]any{
			"ok":     false,
			"status": 0,
			"body":   "",
			"code":   "body_too_large",
			"error":  "request body too large",
		}
	}

	targetURL := scheme + "://" + baseU.Host + endpointPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(rawBody))
	if err != nil {
		return map[string]any{
			"ok":     false,
			"status": 0,
			"body":   "",
			"code":   "request_error",
			"error":  redactTsnetText(err.Error()),
		}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Del("Origin")
	req.Header.Del("Sec-Fetch-Site")

	if err := relaySignWebGatewayHeaders(req.Header, tok, canonHost, http.MethodPost, endpointPath, rawBody, time.Now()); err != nil {
		return map[string]any{
			"ok":     false,
			"status": 0,
			"body":   "",
			"code":   "sign_error",
			"error":  redactTsnetText(err.Error()),
		}
	}

	cli := newRelayHTTPClient(10*time.Second, outerTLS)
	defer cli.CloseIdleConnections()

	resp, err := cli.Do(req)
	if err != nil {
		return map[string]any{
			"ok":     false,
			"status": 0,
			"body":   "",
			"code":   "network_error",
			"error":  redactTsnetText(err.Error()),
		}
	}
	defer resp.Body.Close()

	// Reject any 3xx redirect without following (SSRF & credential exfiltration protection).
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return map[string]any{
			"ok":     false,
			"status": resp.StatusCode,
			"body":   "",
			"code":   "redirect_blocked",
			"error":  fmt.Sprintf("redirect rejected (HTTP %d)", resp.StatusCode),
		}
	}

	respRaw, err := io.ReadAll(io.LimitReader(resp.Body, maxWebGatewayRespBytes+1))
	if err != nil {
		return map[string]any{
			"ok":     false,
			"status": resp.StatusCode,
			"body":   "",
			"code":   "read_error",
			"error":  redactTsnetText(err.Error()),
		}
	}
	if len(respRaw) > maxWebGatewayRespBytes {
		return map[string]any{
			"ok":     false,
			"status": resp.StatusCode,
			"body":   "",
			"code":   "response_too_large",
			"error":  "response body too large",
		}
	}

	parsedOK, code, errMsg := parseGatewayResponseError(respRaw)
	isOK := resp.StatusCode >= 200 && resp.StatusCode < 300
	if isOK && parsedOK != nil && !*parsedOK {
		isOK = false
	}
	if !isOK && errMsg == "" {
		errMsg = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	if isOK {
		errMsg = ""
	}
	return map[string]any{
		"ok":     isOK,
		"status": resp.StatusCode,
		"body":   string(respRaw),
		"code":   code,
		"error":  errMsg,
	}
}

// ============================================================================
// Mobile -> Target PC /_iflyterm/web-session/{grant,list,revoke} over mTLS
// ============================================================================

type webPCRequest struct {
	StateDir    string
	RelayURL    string
	NodeID      string
	PCFP        string
	RelayToken  string
	Method      string
	Path        string
	BodyJSON    string
	ActiveEpoch int64 // >0: reuse active tunnel if epoch+target match; 0: auto-reuse if target matches; <0: force one-shot
}

// matchActiveRelayManager checks whether the currently active bridgeRelay matches the target PC
// so we reuse its existing P2P/Relay tunnel instead of opening a second Relay tunnel.
func matchActiveRelayManager(curMode, curRelayURL, curNodeID, curPCFP string, curEpoch int64, reqRelayURL, reqNodeID, reqPCFP string, reqActiveEpoch int64) bool {
	if reqActiveEpoch < 0 {
		return false
	}
	if curMode != "relay" {
		return false
	}
	if reqActiveEpoch > 0 && curEpoch != reqActiveEpoch {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(curNodeID), strings.TrimSpace(reqNodeID)) {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(curPCFP), strings.TrimSpace(reqPCFP)) {
		return false
	}
	if strings.TrimSpace(reqRelayURL) != "" && strings.TrimSpace(curRelayURL) != "" {
		normCur := relayNormalizeBaseURL(curRelayURL)
		normReq := relayNormalizeBaseURL(reqRelayURL)
		if normCur != "" && normReq != "" {
			if normCur != normReq {
				return false
			}
		} else if !strings.EqualFold(strings.TrimRight(strings.TrimSpace(curRelayURL), "/"), strings.TrimRight(strings.TrimSpace(reqRelayURL), "/")) {
			return false
		}
	}
	return true
}

// resolveWebPCRequestHost selects the exact Host header expected by the PC mTLS handler:
// - /_iflyterm/* internal mobile control endpoints (e.g. /_iflyterm/web-session/{grant,list,revoke})
//   require p2p.SignalHost ("p2p-signal.tailterm.internal") per server/relay_p2p.go validateMobileInternalRequest.
// - Business API endpoints (e.g. /api/fed/pair/*) use relayProxyUpstreamHost ("tailterm.relay.local").
const (
	webPCRequestDefaultTimeout = 25 * time.Second
	webPCRequestFedPairTimeout = 45 * time.Second
)

// webPCRequestTimeout returns the per-route timeout for mobile-to-PC mTLS requests.
// Cross-host federation pairing endpoints perform a dual-hop handshake (up to ~35s worst case),
// so they need a 45s budget while regular web-session endpoints use 25s.
func webPCRequestTimeout(endpointPath string) time.Duration {
	if strings.HasPrefix(strings.TrimSpace(endpointPath), "/api/fed/pair/") {
		return webPCRequestFedPairTimeout
	}
	return webPCRequestDefaultTimeout
}

func resolveWebPCRequestHost(endpointPath string) string {
	if strings.HasPrefix(strings.TrimSpace(endpointPath), "/_iflyterm/") {
		return p2p.SignalHost
	}
	return relayProxyUpstreamHost
}

func executeWebPCRequestOnStream(ctx context.Context, stream net.Conn, method, endpointPath string, rawBody []byte) (int, []byte, error) {
	if dl, ok := ctx.Deadline(); ok {
		_ = stream.SetDeadline(dl)
	}
	targetHost := resolveWebPCRequestHost(endpointPath)
	reqURL := "http://" + targetHost + endpointPath
	var bodyReader io.Reader
	if method == http.MethodPost {
		bodyReader = bytes.NewReader(rawBody)
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, reqURL, bodyReader)
	if err != nil {
		_ = stream.Close()
		return 0, nil, err
	}
	httpReq.Host = targetHost
	httpReq.Header.Set("Accept", "application/json")
	if method == http.MethodPost {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	httpReq.Header.Del("Origin")
	httpReq.Header.Del("Sec-Fetch-Site")
	httpReq.Header.Del(localProxyTokenHeader)

	resp, err := doSingleStreamHTTP(ctx, stream, httpReq)
	if err != nil {
		return 0, nil, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		_ = stream.Close()
	}()

	var (
		errWebRedirectBlocked  = errors.New("redirect rejected")
		errWebResponseTooLarge = errors.New("response body too large")
	)

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return resp.StatusCode, nil, fmt.Errorf("%w (HTTP %d)", errWebRedirectBlocked, resp.StatusCode)
	}
	respRaw, err := io.ReadAll(io.LimitReader(resp.Body, maxWebPCRespBytes+1))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if len(respRaw) > maxWebPCRespBytes {
		return resp.StatusCode, nil, errWebResponseTooLarge
	}
	return resp.StatusCode, respRaw, nil
}

func buildWebPCResponseMap(status int, respRaw []byte, reusedActive bool, transport string) map[string]any {
	parsedOK, code, errMsg := parseGatewayResponseError(respRaw)
	isOK := status >= 200 && status < 300
	if isOK && parsedOK != nil && !*parsedOK {
		isOK = false
	}
	if !isOK && errMsg == "" {
		errMsg = fmt.Sprintf("HTTP %d", status)
	}
	if isOK {
		errMsg = ""
	}
	return map[string]any{
		"ok":            isOK,
		"status":        status,
		"body":          string(respRaw),
		"code":          code,
		"error":         errMsg,
		"reused_active": reusedActive,
		"transport":     transport,
	}
}

// performWebPCRequest sends a /_iflyterm/web-session/{grant,list,revoke} request to target PC over mTLS.
// When activeMgr is non-nil (target PC is the currently active host), it reuses activeMgr.OpenStream
// (preferring active P2P QUIC or active Relay yamux) and NEVER opens a second Relay tunnel.
// When activeMgr is nil (inactive host), it establishes a one-shot ALPNMux mTLS+yamux connection,
// completes the single HTTP request, and immediately closes every underlying resource.
func performWebPCRequest(ctx context.Context, activeMgr *relayTunnelManager, req webPCRequest, outerTLS *tls.Config) map[string]any {
	endpointPath := strings.TrimSpace(req.Path)
	if !isAllowedPCWebSessionPath(endpointPath) {
		return map[string]any{
			"ok":            false,
			"status":        0,
			"body":          "",
			"code":          "invalid_path",
			"error":         "unsupported pc web-session endpoint path",
			"reused_active": false,
			"transport":     "",
		}
	}

	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		if endpointPath == pcWebSessionPathList {
			method = http.MethodGet
		} else {
			method = http.MethodPost
		}
	}
	if method != http.MethodGet && method != http.MethodPost {
		return map[string]any{
			"ok":            false,
			"status":        0,
			"body":          "",
			"code":          "invalid_method",
			"error":         "unsupported http method",
			"reused_active": false,
			"transport":     "",
		}
	}
	if endpointPath != pcWebSessionPathList && method != http.MethodPost {
		return map[string]any{
			"ok":            false,
			"status":        0,
			"body":          "",
			"code":          "invalid_method",
			"error":         "grant and revoke require POST",
			"reused_active": false,
			"transport":     "",
		}
	}

	var rawBody []byte
	if method == http.MethodPost {
		rawBody = []byte(req.BodyJSON)
		if len(rawBody) == 0 {
			rawBody = []byte("{}")
		}
		if len(rawBody) > maxWebPCReqBytes {
			return map[string]any{
				"ok":            false,
				"status":        0,
				"body":          "",
				"code":          "body_too_large",
				"error":         "request body too large",
				"reused_active": false,
				"transport":     "",
			}
		}
	}

	// Path 1: Reuse the currently active host's existing P2P/Relay tunnel (P1-3).
	if activeMgr != nil {
		stream, err := activeMgr.OpenStream(ctx)
		transport := "active_relay"
		if activeMgr.hasActiveP2P() {
			transport = "active_p2p"
		}
		if err != nil {
			errCode := "tunnel_error"
			activeMgr.mu.Lock()
			st := activeMgr.lastState
			activeMgr.mu.Unlock()
			switch st {
			case "revoked", "pc_offline", "token_expired", "not_bound", "unbound":
				errCode = st
			}
			return map[string]any{
				"ok":            false,
				"status":        0,
				"body":          "",
				"code":          errCode,
				"error":         redactTsnetText(err.Error()),
				"reused_active": true,
				"transport":     transport,
			}
		}
		status, respRaw, err := executeWebPCRequestOnStream(ctx, stream, method, endpointPath, rawBody)
		if err != nil {
			code := "stream_error"
			if strings.Contains(err.Error(), "redirect rejected") {
				code = "redirect_blocked"
			} else if strings.Contains(err.Error(), "response body too large") {
				code = "response_too_large"
			}
			return map[string]any{
				"ok":            false,
				"status":        status,
				"body":          "",
				"code":          code,
				"error":         redactTsnetText(err.Error()),
				"reused_active": true,
				"transport":     transport,
			}
		}
		return buildWebPCResponseMap(status, respRaw, true, transport)
	}

	// Path 2: Non-active host one-shot ALPNMux mTLS+yamux connection (immediately torn down on return).
	return performOneShotWebPCRequest(ctx, req, method, endpointPath, rawBody, outerTLS)
}

func performOneShotWebPCRequest(ctx context.Context, req webPCRequest, method, endpointPath string, rawBody []byte, outerTLS *tls.Config) map[string]any {
	stateDir := strings.TrimSpace(req.StateDir)
	relayURL := strings.TrimSpace(req.RelayURL)
	nodeID := strings.ToLower(strings.TrimSpace(req.NodeID))
	pcFP := strings.ToLower(strings.TrimSpace(req.PCFP))
	relayToken := strings.TrimSpace(req.RelayToken)

	if stateDir == "" || relayURL == "" || !relayIsLowerHex(nodeID, 32) || !relayIsLowerHex(pcFP, 64) {
		return map[string]any{
			"ok":            false,
			"status":        0,
			"body":          "",
			"code":          "invalid_params",
			"error":         "invalid state_dir, relay_url, node_id, or pc_fp",
			"reused_active": false,
			"transport":     "oneshot_relay",
		}
	}

	id, err := loadOrCreateDeviceIdentity(stateDir)
	if err != nil {
		return map[string]any{
			"ok":            false,
			"status":        0,
			"body":          "",
			"code":          "identity_error",
			"error":         "加载设备身份失败: " + redactTsnetText(err.Error()),
			"reused_active": false,
			"transport":     "oneshot_relay",
		}
	}

	ws, rawConn, connCancel, errCode, err := dialRelayDataSocket(ctx, stateDir, relayURL, relayToken, nodeID, "mux", outerTLS)
	if err != nil {
		if errCode == "" {
			errCode = "dial_error"
		}
		return map[string]any{
			"ok":            false,
			"status":        0,
			"body":          "",
			"code":          errCode,
			"error":         redactTsnetText(err.Error()),
			"reused_active": false,
			"transport":     "oneshot_relay",
		}
	}

	tlsConn := tls.Client(rawConn, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true,
		ClientSessionCache: nil,
		Certificates:       []tls.Certificate{id.Cert},
		NextProtos:         []string{relayALPNMux},
		VerifyConnection: func(cs tls.ConnectionState) error {
			return relayVerifyPeerSPKI(cs, relayALPNMux, pcFP)
		},
	})

	var yamuxSess *yamux.Session
	defer func() {
		if yamuxSess != nil {
			_ = yamuxSess.Close()
		}
		_ = tlsConn.Close()
		connCancel()
		_ = ws.CloseNow()
	}()

	hsCtx, hsCancel := context.WithTimeout(ctx, 10*time.Second)
	err = tlsConn.HandshakeContext(hsCtx)
	hsCancel()
	if err != nil {
		if isTLSRevokeError(err) {
			return map[string]any{
				"ok":            false,
				"status":        0,
				"body":          "",
				"code":          "revoked",
				"error":         "此设备未授权或已被电脑吊销，请重新配对",
				"reused_active": false,
				"transport":     "oneshot_relay",
			}
		}
		return map[string]any{
			"ok":            false,
			"status":        0,
			"body":          "",
			"code":          "tls_error",
			"error":         redactTsnetText(err.Error()),
			"reused_active": false,
			"transport":     "oneshot_relay",
		}
	}

	trackedConn := &errTrackConn{Conn: tlsConn}
	yCfg := relayDefaultYamuxConfig()
	yCfg.EnableKeepAlive = false // one-shot connection: no background keepalive goroutine needed
	yamuxSess, err = yamux.Client(trackedConn, yCfg)
	if err != nil {
		return map[string]any{
			"ok":            false,
			"status":        0,
			"body":          "",
			"code":          "yamux_error",
			"error":         redactTsnetText(err.Error()),
			"reused_active": false,
			"transport":     "oneshot_relay",
		}
	}

	stream, err := yamuxSess.OpenStream()
	if err != nil {
		underlying := trackedConn.firstReadErr()
		if isTLSRevokeError(underlying) || isTLSRevokeError(err) {
			return map[string]any{
				"ok":            false,
				"status":        0,
				"body":          "",
				"code":          "revoked",
				"error":         "此设备未授权或已被电脑吊销，请重新配对",
				"reused_active": false,
				"transport":     "oneshot_relay",
			}
		}
		return map[string]any{
			"ok":            false,
			"status":        0,
			"body":          "",
			"code":          "stream_error",
			"error":         redactTsnetText(err.Error()),
			"reused_active": false,
			"transport":     "oneshot_relay",
		}
	}

	status, respRaw, err := executeWebPCRequestOnStream(ctx, stream, method, endpointPath, rawBody)
	if err != nil {
		underlying := trackedConn.firstReadErr()
		if isTLSRevokeError(underlying) || isTLSRevokeError(err) {
			return map[string]any{
				"ok":            false,
				"status":        0,
				"body":          "",
				"code":          "revoked",
				"error":         "此设备未授权或已被电脑吊销，请重新配对",
				"reused_active": false,
				"transport":     "oneshot_relay",
			}
		}
		code := "stream_error"
		if strings.Contains(err.Error(), "redirect rejected") {
			code = "redirect_blocked"
		} else if strings.Contains(err.Error(), "response body too large") {
			code = "response_too_large"
		}
		return map[string]any{
			"ok":            false,
			"status":        status,
			"body":          "",
			"code":          code,
			"error":         redactTsnetText(err.Error()),
			"reused_active": false,
			"transport":     "oneshot_relay",
		}
	}

	return buildWebPCResponseMap(status, respRaw, false, "oneshot_relay")
}
