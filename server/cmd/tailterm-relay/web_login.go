package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"wt-mirror/internal/relayproto"
)

type loginState string

const (
	loginStatePending  loginState = "pending"
	loginStateScanned  loginState = "scanned"
	loginStateApproved loginState = "approved"
	loginStateRejected loginState = "rejected"
)

type loginSSEEvent struct {
	Event string `json:"event"`
	Code  string `json:"code,omitempty"`
}

type approvedLoginData struct {
	NodeID            string
	PCFP              string
	PCName            string
	WebSessionID      string
	ExpiresAt         time.Time
	IdleTimeoutSec    int64
	SessionCookieOnly bool
	OwnerSub          string
	OwnerTier         string
	PCKid             string
	PCJTI             string
	PCIAT             int64
	PCExp             int64
	MobileKid         string
	MobileJTI         string
	MobileIAT         int64
	MobileExp         int64
}

type pendingLogin struct {
	loginID        string
	loginBind      string
	gwIdentity     *relayproto.Identity
	trueCode       string
	confirmChoices []string
	state          loginState
	browserUA      string
	clientIP       string
	ipMasked       string
	region         string
	createdAt      time.Time
	expiresAt      time.Time
	scannedBySub   string
	approved       *approvedLoginData
	sseSubs        map[chan loginSSEEvent]struct{}
}

func (pl *pendingLogin) broadcastLocked(ev loginSSEEvent) {
	for ch := range pl.sseSubs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (gw *WebGateway) pruneExpiredLoginsLocked(now time.Time) {
	for lid, pl := range gw.pendingLogins {
		if !now.Before(pl.expiresAt) {
			pl.broadcastLocked(loginSSEEvent{Event: "expired", Code: "expired"})
			delete(gw.pendingLogins, lid)
		}
	}
}

func generateConfirmCodeChoices() (trueCode string, choices []string, err error) {
	picked := make([]string, 0, 3)
	seen := make(map[int64]bool, 3)
	for len(picked) < 3 {
		n, rerr := rand.Int(rand.Reader, big.NewInt(90)) // [0, 89] -> [10, 99]
		if rerr != nil {
			return "", nil, rerr
		}
		v := n.Int64() + 10
		if seen[v] {
			continue
		}
		seen[v] = true
		picked = append(picked, fmt.Sprintf("%02d", v))
	}
	trueCode = picked[0]
	choices = append([]string(nil), picked...)
	// Fisher-Yates shuffle with crypto/rand
	for i := len(choices) - 1; i > 0; i-- {
		jBig, rerr := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if rerr != nil {
			return "", nil, rerr
		}
		j := int(jBig.Int64())
		choices[i], choices[j] = choices[j], choices[i]
	}
	return trueCode, choices, nil
}

func decodeStrictBodyJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("unexpected trailing json")
	}
	return nil
}

func summarizeBrowserUA(ua string) string {
	s := relayproto.SanitizeMetadata(ua, 160)
	if s == "" {
		return "Desktop Browser"
	}
	return s
}

const maxWebInitIPEntries = 4096

func (gw *WebGateway) countPendingLoginsForIPLocked(ip string) int {
	if ip == "" {
		return 0
	}
	n := 0
	for _, pl := range gw.pendingLogins {
		if pl.clientIP == ip {
			n++
		}
	}
	return n
}

func (gw *WebGateway) allowLoginInitIP(ip string, now time.Time) bool {
	gw.loginMu.Lock()
	defer gw.loginMu.Unlock()
	prev, exists := gw.initIPWindows[ip]
	if !exists && len(gw.initIPWindows) >= maxWebInitIPEntries {
		for k, times := range gw.initIPWindows {
			kept := times[:0]
			for _, t := range times {
				if now.Sub(t) < time.Minute {
					kept = append(kept, t)
				}
			}
			if len(kept) == 0 {
				delete(gw.initIPWindows, k)
				continue
			}
			gw.initIPWindows[k] = kept
		}
		for len(gw.initIPWindows) >= maxWebInitIPEntries {
			// Bounded LRU eviction: evict least-recently-active IP instead of fail-closed global lockout.
			var lruIP string
			var lruLast time.Time
			for k, times := range gw.initIPWindows {
				if len(times) == 0 {
					delete(gw.initIPWindows, k)
					continue
				}
				lastActive := times[len(times)-1]
				if lruIP == "" || lastActive.Before(lruLast) {
					lruIP = k
					lruLast = lastActive
				}
			}
			if lruIP == "" {
				break
			}
			delete(gw.initIPWindows, lruIP)
		}
	}
	kept := prev[:0]
	for _, t := range prev {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	if len(kept) >= maxWebLoginInitPerMin {
		gw.initIPWindows[ip] = kept
		return false
	}
	kept = append(kept, now)
	gw.initIPWindows[ip] = kept
	return true
}

func (gw *WebGateway) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write([]byte(webLoginPageHTML))
}

func (gw *WebGateway) handleLoginInit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWebJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "method_not_allowed"})
		return
	}
	if r.ContentLength > 4096 {
		writeWebJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": "body_too_large"})
		return
	}
	if !gw.verifyBrowserSameOrigin(r, false, "") {
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "invalid_origin"})
		return
	}

	now := gw.srv.nowFn()
	clientIP := gw.srv.extractClientIP(r)
	if !gw.srv.checkIPRate(clientIP, now) {
		gw.srv.totalRateLimited.Add(1)
		writeWebJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "code": "rate_limited"})
		return
	}
	if !gw.allowLoginInitIP(clientIP, now) {
		gw.srv.totalRateLimited.Add(1)
		writeWebJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "code": "rate_limited"})
		return
	}

	// Pre-check per-IP and global pendingLogins capacity BEFORE spending Ed25519/X.509 CPU!
	gw.loginMu.Lock()
	gw.pruneExpiredLoginsLocked(now)
	if gw.srv.cfg.MaxPendingLoginsPerIP > 0 && gw.countPendingLoginsForIPLocked(clientIP) >= gw.srv.cfg.MaxPendingLoginsPerIP {
		gw.loginMu.Unlock()
		gw.srv.totalRateLimited.Add(1)
		w.Header().Set("Retry-After", "15")
		writeWebJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "code": "too_many_pending_logins"})
		return
	}
	if len(gw.pendingLogins) >= gw.srv.cfg.MaxPendingLogins {
		gw.loginMu.Unlock()
		gw.srv.totalRateLimited.Add(1)
		writeWebJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "code": "busy"})
		return
	}
	gw.loginMu.Unlock()

	loginID, err := relayproto.RandomHex(16)
	if err != nil {
		writeWebJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "internal_error"})
		return
	}
	loginBind, err := relayproto.RandomHex(32)
	if err != nil {
		writeWebJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "internal_error"})
		return
	}
	gwID, err := relayproto.GenerateIdentity("iflyterm-web-gw")
	if err != nil {
		writeWebJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "internal_error"})
		return
	}
	trueCode, choices, err := generateConfirmCodeChoices()
	if err != nil {
		writeWebJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "internal_error"})
		return
	}

	ttl := gw.srv.cfg.WebLoginTTL
	ttlSec := int(ttl.Seconds())
	if ttlSec <= 0 {
		ttlSec = 120
	}

	region := ""
	if gw.srv.isTrustedProxyIP(parseRemoteIP(r.RemoteAddr)) {
		region = relayproto.SanitizeMetadata(r.Header.Get("CF-IPCountry"), 16)
	}

	pl := &pendingLogin{
		loginID:        loginID,
		loginBind:      loginBind,
		gwIdentity:     gwID,
		trueCode:       trueCode,
		confirmChoices: choices,
		state:          loginStatePending,
		browserUA:      summarizeBrowserUA(r.Header.Get("User-Agent")),
		clientIP:       clientIP,
		ipMasked:       maskClientIP(clientIP),
		region:         region,
		createdAt:      now,
		expiresAt:      now.Add(ttl),
		sseSubs:        make(map[chan loginSSEEvent]struct{}),
	}

	gw.loginMu.Lock()
	gw.pruneExpiredLoginsLocked(now)
	if gw.srv.cfg.MaxPendingLoginsPerIP > 0 && gw.countPendingLoginsForIPLocked(clientIP) >= gw.srv.cfg.MaxPendingLoginsPerIP {
		gw.loginMu.Unlock()
		gw.srv.totalRateLimited.Add(1)
		w.Header().Set("Retry-After", "15")
		writeWebJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "code": "too_many_pending_logins"})
		return
	}
	if len(gw.pendingLogins) >= gw.srv.cfg.MaxPendingLogins {
		gw.loginMu.Unlock()
		gw.srv.totalRateLimited.Add(1)
		writeWebJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "code": "busy"})
		return
	}
	gw.pendingLogins[loginID] = pl
	gw.loginMu.Unlock()

	q := url.Values{}
	q.Set("v", "1")
	q.Set("gw", "https://"+gw.webCanonicalHost(r))
	q.Set("lid", loginID)
	q.Set("gfp", gwID.SPKIFP)
	qrURI := "iflyterm://web-login?" + q.Encode()

	http.SetCookie(w, &http.Cookie{
		Name:     cookieWebLoginBind,
		Value:    loginBind,
		Path:     "/",
		MaxAge:   ttlSec,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})

	writeWebJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"login_id":     loginID,
		"qr_uri":       qrURI,
		"confirm_code": trueCode,
		"expires_in":   ttlSec,
	})
}

func (gw *WebGateway) handleLoginEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeWebJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "method_not_allowed"})
		return
	}
	lid := strings.TrimSpace(r.URL.Query().Get("lid"))
	if !relayproto.IsLowerHex(lid, 32) {
		writeWebJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_lid"})
		return
	}
	bindCookie, err := r.Cookie(cookieWebLoginBind)
	if err != nil || !relayproto.IsLowerHex(strings.TrimSpace(bindCookie.Value), 64) {
		writeWebJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "missing_login_bind"})
		return
	}
	bindVal := strings.TrimSpace(bindCookie.Value)
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeWebJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "stream_unsupported"})
		return
	}

	now := gw.srv.nowFn()
	clientIP := gw.srv.extractClientIP(r)
	ch := make(chan loginSSEEvent, 8)

	gw.loginMu.Lock()
	gw.pruneExpiredLoginsLocked(now)
	if gw.sseIPConns[clientIP] >= maxWebLoginSSEPerIP {
		gw.loginMu.Unlock()
		gw.srv.totalRateLimited.Add(1)
		writeWebJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "code": "too_many_sse"})
		return
	}
	pl := gw.pendingLogins[lid]
	if pl == nil || !constantTimeEqualString(pl.loginBind, bindVal) {
		gw.loginMu.Unlock()
		writeWebJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "login_not_found"})
		return
	}
	initialState := pl.state
	expiresAt := pl.expiresAt
	gw.sseIPConns[clientIP]++
	pl.sseSubs[ch] = struct{}{}
	gw.loginMu.Unlock()

	defer func() {
		gw.loginMu.Lock()
		if cur := gw.pendingLogins[lid]; cur == pl {
			delete(cur.sseSubs, ch)
		}
		if n := gw.sseIPConns[clientIP]; n <= 1 {
			delete(gw.sseIPConns, clientIP)
		} else {
			gw.sseIPConns[clientIP] = n - 1
		}
		gw.loginMu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)

	sendEvent := func(ev loginSSEEvent) {
		payload, _ := json.Marshal(ev)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Event, payload)
		flusher.Flush()
	}

	sendEvent(loginSSEEvent{Event: string(initialState)})
	if initialState == loginStateApproved || initialState == loginStateRejected {
		return
	}

	remain := expiresAt.Sub(gw.srv.nowFn())
	if remain <= 0 {
		sendEvent(loginSSEEvent{Event: "expired", Code: "expired"})
		return
	}
	expTimer := time.NewTimer(remain)
	defer expTimer.Stop()
	hbTicker := time.NewTicker(20 * time.Second)
	defer hbTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-expTimer.C:
			sendEvent(loginSSEEvent{Event: "expired", Code: "expired"})
			return
		case <-hbTicker.C:
			_, _ = io.WriteString(w, ": ping\n\n")
			flusher.Flush()
		case ev := <-ch:
			sendEvent(ev)
			if ev.Event == "approved" || ev.Event == "rejected" || ev.Event == "expired" {
				return
			}
		}
	}
}

type webLoginScanReq struct {
	LID string `json:"lid"`
}

func (gw *WebGateway) handleLoginScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWebJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "method_not_allowed"})
		return
	}
	rawBody, err := readBoundedBody(w, r, maxWebMobileAPIBodyBytes)
	if err != nil {
		writeWebJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": "body_too_large"})
		return
	}
	now := gw.srv.nowFn()
	caller, ok := gw.authenticateMobileWebAPI(r, rawBody, now)
	if !ok {
		writeWebJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "unauthorized"})
		return
	}
	var req webLoginScanReq
	if err := decodeStrictBodyJSON(rawBody, &req); err != nil || !relayproto.IsLowerHex(req.LID, 32) {
		writeWebJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_request"})
		return
	}

	gw.loginMu.Lock()
	gw.pruneExpiredLoginsLocked(now)
	pl := gw.pendingLogins[req.LID]
	if pl == nil {
		gw.loginMu.Unlock()
		writeWebJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "login_not_found"})
		return
	}
	if pl.state != loginStatePending {
		gw.loginMu.Unlock()
		writeWebJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "invalid_state"})
		return
	}
	pl.state = loginStateScanned
	pl.scannedBySub = caller.Sub
	pl.broadcastLocked(loginSSEEvent{Event: "scanned"})
	resp := map[string]any{
		"ok":              true,
		"ua":              pl.browserUA,
		"ip_masked":       pl.ipMasked,
		"region":          pl.region,
		"gw_fp":           pl.gwIdentity.SPKIFP,
		"confirm_choices": append([]string(nil), pl.confirmChoices...),
		"expires_at":      pl.expiresAt.Unix(),
	}
	gw.loginMu.Unlock()

	writeWebJSON(w, http.StatusOK, resp)
}

type webLoginApproveReq struct {
	LID               string `json:"lid"`
	SelectedCode      string `json:"selected_code"`
	NodeID            string `json:"node_id"`
	PCFP              string `json:"pc_fp"`
	PCName            string `json:"pc_name"`
	WebSessionID      string `json:"web_session_id"`
	ExpiresAt         int64  `json:"expires_at"`
	IdleTimeoutSec    int64  `json:"idle_timeout_sec"`
	SessionCookieOnly bool   `json:"session_cookie_only"`
	PCGrantSig        string `json:"pc_grant_sig"`
}

func (gw *WebGateway) handleLoginApprove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWebJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "method_not_allowed"})
		return
	}
	rawBody, err := readBoundedBody(w, r, maxWebMobileAPIBodyBytes)
	if err != nil {
		writeWebJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": "body_too_large"})
		return
	}
	now := gw.srv.nowFn()
	caller, ok := gw.authenticateMobileWebAPI(r, rawBody, now)
	if !ok {
		writeWebJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "unauthorized"})
		return
	}
	var req webLoginApproveReq
	if err := decodeStrictBodyJSON(rawBody, &req); err != nil {
		writeWebJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_request"})
		return
	}
	if !relayproto.IsLowerHex(req.LID, 32) ||
		!relayproto.IsLowerHex(req.NodeID, 32) ||
		!relayproto.IsLowerHex(req.PCFP, 64) ||
		!relayproto.IsLowerHex(req.WebSessionID, 32) ||
		!relayproto.IsLowerHex(req.PCGrantSig, 128) {
		writeWebJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_fields"})
		return
	}

	// Step 1: Enforce strict pending -> scanned -> approved (no step skip), scanned_by_sub match,
	// and single-shot confirm code check (1 wrong code immediately invalidates & deletes login_id).
	gw.loginMu.Lock()
	gw.pruneExpiredLoginsLocked(now)
	pl := gw.pendingLogins[req.LID]
	if pl == nil {
		gw.loginMu.Unlock()
		writeWebJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "login_not_found"})
		return
	}
	if pl.state != loginStateScanned {
		gw.loginMu.Unlock()
		writeWebJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "must_scan_first"})
		return
	}
	if !constantTimeEqualString(pl.scannedBySub, caller.Sub) {
		gw.loginMu.Unlock()
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "scanner_mismatch"})
		return
	}
	if !constantTimeEqualString(strings.TrimSpace(req.SelectedCode), pl.trueCode) {
		// One wrong code IMMEDIATELY invalidates and deletes login_id.
		pl.state = loginStateRejected
		pl.broadcastLocked(loginSSEEvent{Event: "rejected", Code: "invalid_confirm_code"})
		delete(gw.pendingLogins, req.LID)
		gw.loginMu.Unlock()
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "invalid_confirm_code"})
		return
	}
	gwFP := pl.gwIdentity.SPKIFP
	gw.loginMu.Unlock()

	// Step 2: Validate expires_at within [now, now + 7d + PassportClockSkewSec] and clamp idle timeout.
	nowUnix := now.Unix()
	if req.ExpiresAt <= nowUnix || req.ExpiresAt > nowUnix+maxWebSessionTTLSec+relayproto.PassportClockSkewSec {
		writeWebJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_expires_at"})
		return
	}
	idleSec := req.IdleTimeoutSec
	if req.SessionCookieOnly {
		if idleSec <= 0 || idleSec > tempWebIdleTimeoutSec {
			idleSec = tempWebIdleTimeoutSec
		}
	} else {
		if idleSec <= 0 || idleSec > trustWebMaxIdleSec {
			idleSec = trustWebMaxIdleSec
		}
	}

	// Step 3: Lookup online PC node, verify sameOwner + free binding, copy node.pubKey.
	s := gw.srv
	s.stateMu.Lock()
	if s.isCallerRevokedLocked(&caller) {
		s.stateMu.Unlock()
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "revoked"})
		return
	}
	if caller.Tier == relayproto.TierFree && !s.bindings.HasNode(caller.Sub, req.NodeID, now) {
		s.stateMu.Unlock()
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "not_bound"})
		return
	}
	node := s.nodes[req.NodeID]
	if node == nil || len(node.pubKey) != ed25519.PublicKeySize {
		s.stateMu.Unlock()
		writeWebJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "pc_offline"})
		return
	}
	if !s.cfg.AllowAnonymous && !s.sameOwner(node.ownerSub, caller.Sub) {
		s.stateMu.Unlock()
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "owner_mismatch"})
		return
	}
	nodePub := append(ed25519.PublicKey(nil), node.pubKey...)
	pcKid := node.certKid
	pcJTI := node.jti
	pcIAT := node.certIAT
	pcExp := node.certExp
	pcHostLabel := node.hostLabel
	s.stateMu.Unlock()

	// Step 4: Independently derive expectedPCFP from node.pubKey via x509.MarshalPKIXPublicKey and compare.
	expectedPCFP, err := relayproto.DeriveEd25519SPKIFP(nodePub)
	if err != nil {
		writeWebJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "internal_error"})
		return
	}
	if !constantTimeEqualString(expectedPCFP, req.PCFP) {
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "pc_fp_mismatch"})
		return
	}

	// Step 5: Verify PC's Ed25519 grant signature using the server's own WebPublicHost (never client input).
	gatewayHost := gw.webCanonicalHost(r)
	if !relayproto.VerifyWebGrantSig(nodePub, req.PCGrantSig, gatewayHost, req.NodeID, expectedPCFP, req.LID, req.WebSessionID, gwFP, req.ExpiresAt) {
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "invalid_pc_grant_sig"})
		return
	}

	pcName := relayproto.SanitizeMetadata(req.PCName, 64)
	if pcName == "" {
		pcName = pcHostLabel
	}
	if pcName == "" {
		pcName = req.NodeID
	}

	// Step 6: Atomically commit scanned -> approved and notify SSE.
	gw.loginMu.Lock()
	gw.pruneExpiredLoginsLocked(now)
	cur := gw.pendingLogins[req.LID]
	if cur != pl || cur.state != loginStateScanned {
		gw.loginMu.Unlock()
		writeWebJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "login_state_changed"})
		return
	}
	cur.state = loginStateApproved
	cur.approved = &approvedLoginData{
		NodeID:            req.NodeID,
		PCFP:              expectedPCFP,
		PCName:            pcName,
		WebSessionID:      req.WebSessionID,
		ExpiresAt:         time.Unix(req.ExpiresAt, 0),
		IdleTimeoutSec:    idleSec,
		SessionCookieOnly: req.SessionCookieOnly,
		OwnerSub:          caller.Sub,
		OwnerTier:         caller.Tier,
		PCKid:             pcKid,
		PCJTI:             pcJTI,
		PCIAT:             pcIAT,
		PCExp:             pcExp,
		MobileKid:         caller.Kid,
		MobileJTI:         caller.JTI,
		MobileIAT:         caller.CertIAT,
		MobileExp:         caller.CertEXP,
	}
	cur.broadcastLocked(loginSSEEvent{Event: "approved"})
	gw.loginMu.Unlock()

	writeWebJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type webLoginRejectReq struct {
	LID string `json:"lid"`
}

func (gw *WebGateway) handleLoginReject(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWebJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "method_not_allowed"})
		return
	}
	rawBody, err := readBoundedBody(w, r, maxWebMobileAPIBodyBytes)
	if err != nil {
		writeWebJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": "body_too_large"})
		return
	}
	now := gw.srv.nowFn()
	caller, ok := gw.authenticateMobileWebAPI(r, rawBody, now)
	if !ok {
		writeWebJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "unauthorized"})
		return
	}
	var req webLoginRejectReq
	if err := decodeStrictBodyJSON(rawBody, &req); err != nil || !relayproto.IsLowerHex(req.LID, 32) {
		writeWebJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_request"})
		return
	}

	gw.loginMu.Lock()
	gw.pruneExpiredLoginsLocked(now)
	pl := gw.pendingLogins[req.LID]
	if pl == nil {
		gw.loginMu.Unlock()
		writeWebJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "login_not_found"})
		return
	}
	if pl.state != loginStateScanned || !constantTimeEqualString(pl.scannedBySub, caller.Sub) {
		gw.loginMu.Unlock()
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "forbidden"})
		return
	}
	pl.state = loginStateRejected
	pl.broadcastLocked(loginSSEEvent{Event: "rejected", Code: "user_rejected"})
	delete(gw.pendingLogins, req.LID)
	gw.loginMu.Unlock()

	writeWebJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type webLoginExchangeReq struct {
	LID string `json:"lid"`
}

func (gw *WebGateway) handleLoginExchange(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWebJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "method_not_allowed"})
		return
	}
	if !gw.verifyBrowserSameOrigin(r, false, "") {
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "invalid_origin"})
		return
	}
	bindCookie, err := r.Cookie(cookieWebLoginBind)
	if err != nil || !relayproto.IsLowerHex(strings.TrimSpace(bindCookie.Value), 64) {
		writeWebJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "missing_login_bind"})
		return
	}
	bindVal := strings.TrimSpace(bindCookie.Value)
	rawBody, err := readBoundedBody(w, r, maxWebMobileAPIBodyBytes)
	if err != nil {
		writeWebJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": "body_too_large"})
		return
	}
	var req webLoginExchangeReq
	if err := decodeStrictBodyJSON(rawBody, &req); err != nil || !relayproto.IsLowerHex(req.LID, 32) {
		writeWebJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_request"})
		return
	}

	now := gw.srv.nowFn()
	// Atomically verify & consume login_id (one-time use, prevents replay).
	gw.loginMu.Lock()
	gw.pruneExpiredLoginsLocked(now)
	pl := gw.pendingLogins[req.LID]
	if pl == nil {
		gw.loginMu.Unlock()
		writeWebJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "login_not_found"})
		return
	}
	if !constantTimeEqualString(pl.loginBind, bindVal) {
		gw.loginMu.Unlock()
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "login_bind_mismatch"})
		return
	}
	if pl.state != loginStateApproved || pl.approved == nil {
		gw.loginMu.Unlock()
		writeWebJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "not_approved"})
		return
	}
	delete(gw.pendingLogins, req.LID)
	gw.loginMu.Unlock()

	app := pl.approved
	if !now.Before(app.ExpiresAt) {
		writeWebJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "expired"})
		return
	}

	webSID, err := relayproto.RandomHex(32) // 256-bit CSPRNG
	if err != nil {
		writeWebJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "internal_error"})
		return
	}
	csrfTok := gw.computeCSRFToken(webSID)

	ws := &WebGatewaySession{
		WebSID:            webSID,
		WebSessionID:      app.WebSessionID,
		NodeID:            app.NodeID,
		PCFP:              app.PCFP,
		PCName:            app.PCName,
		OwnerSub:          app.OwnerSub,
		OwnerTier:         app.OwnerTier,
		PCKid:             app.PCKid,
		PCJTI:             app.PCJTI,
		PCIAT:             app.PCIAT,
		PCExp:             app.PCExp,
		MobileKid:         app.MobileKid,
		MobileJTI:         app.MobileJTI,
		MobileIAT:         app.MobileIAT,
		MobileExp:         app.MobileExp,
		GWIdentity:        pl.gwIdentity,
		CreatedAt:         now,
		ExpiresAt:         app.ExpiresAt,
		IdleTimeoutSec:    app.IdleTimeoutSec,
		SessionCookieOnly: app.SessionCookieOnly,
		srv:               gw.srv,
	}
	ws.touchUserActivity(now)

	s := gw.srv
	var replaced *WebGatewaySession
	var expiredSessions []*WebGatewaySession
	var evictedSessions []*WebGatewaySession
	s.stateMu.Lock()
	if gw.isSessionRevokedLocked(ws, now) {
		s.stateMu.Unlock()
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "revoked"})
		return
	}
	// Prune expired sessions, count live sessions, and collect same-owner sessions for per-user FIFO cap.
	publicCount := 0
	var sameIDSession *WebGatewaySession
	var ownerSessions []*WebGatewaySession
	for sid, existing := range s.webSessions {
		if existing.isExpired(now) {
			delete(s.webSessions, sid)
			if s.webSessionsByID[existing.WebSessionID] == existing {
				delete(s.webSessionsByID, existing.WebSessionID)
			}
			expiredSessions = append(expiredSessions, existing)
			continue
		}
		if existing.OwnerTier == relayproto.TierFree {
			publicCount++
		}
		if existing.WebSessionID == ws.WebSessionID {
			sameIDSession = existing
			continue
		}
		if ws.OwnerSub != "" && s.sameOwner(existing.OwnerSub, ws.OwnerSub) {
			ownerSessions = append(ownerSessions, existing)
		}
	}

	perUserCap := s.cfg.MaxWebSessionsPerVIPUser
	if ws.OwnerTier == relayproto.TierFree {
		perUserCap = s.cfg.MaxWebSessionsPerFreeUser
	}
	var plannedEvictions []*WebGatewaySession
	evictedPublic := 0
	if perUserCap > 0 && len(ownerSessions) >= perUserCap {
		sort.Slice(ownerSessions, func(i, j int) bool {
			if !ownerSessions[i].CreatedAt.Equal(ownerSessions[j].CreatedAt) {
				return ownerSessions[i].CreatedAt.Before(ownerSessions[j].CreatedAt)
			}
			return ownerSessions[i].WebSID < ownerSessions[j].WebSID
		})
		needEvict := len(ownerSessions) - perUserCap + 1
		plannedEvictions = ownerSessions[:needEvict]
		for _, ev := range plannedEvictions {
			if ev.OwnerTier == relayproto.TierFree {
				evictedPublic++
			}
		}
	}

	sameIDTotal := 0
	sameIDPublic := 0
	if sameIDSession != nil {
		sameIDTotal = 1
		if sameIDSession.OwnerTier == relayproto.TierFree {
			sameIDPublic = 1
		}
	}
	addPublic := 0
	if ws.OwnerTier == relayproto.TierFree {
		addPublic = 1
	}
	projectedTotal := len(s.webSessions) - sameIDTotal - len(plannedEvictions) + 1
	projectedPublic := publicCount - sameIDPublic - evictedPublic + addPublic
	if projectedTotal > s.cfg.MaxWebSessions ||
		(ws.OwnerTier == relayproto.TierFree && projectedPublic > s.cfg.PublicMaxWebSessions) {
		s.stateMu.Unlock()
		for _, e := range expiredSessions {
			e.closeAll()
		}
		writeWebJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "max_web_sessions"})
		return
	}

	// Commit per-user FIFO evictions and same-ID replacement atomically before inserting new session.
	for _, ev := range plannedEvictions {
		delete(s.webSessions, ev.WebSID)
		if s.webSessionsByID[ev.WebSessionID] == ev {
			delete(s.webSessionsByID, ev.WebSessionID)
		}
		evictedSessions = append(evictedSessions, ev)
	}
	if old := s.webSessionsByID[ws.WebSessionID]; old != nil {
		delete(s.webSessions, old.WebSID)
		replaced = old
	}
	s.webSessions[webSID] = ws
	s.webSessionsByID[ws.WebSessionID] = ws
	s.stateMu.Unlock()

	for _, e := range expiredSessions {
		e.closeAll()
	}
	for _, e := range evictedSessions {
		e.closeAll()
	}
	if replaced != nil {
		replaced.closeAll()
	}

	// Clear one-time __Host-ift_login_bind cookie.
	http.SetCookie(w, &http.Cookie{
		Name:     cookieWebLoginBind,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})

	maxAge := 0
	if !ws.SessionCookieOnly {
		rem := int(ws.ExpiresAt.Sub(now).Seconds())
		if rem > 0 {
			maxAge = rem
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     cookieWebSID,
		Value:    webSID,
		Path:     "/",
		MaxAge:   maxAge,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     cookieWebCSRF,
		Value:    csrfTok,
		Path:     "/",
		MaxAge:   maxAge,
		Secure:   true,
		HttpOnly: false,
		SameSite: http.SameSiteLaxMode,
	})

	writeWebJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"web_session_id":      ws.WebSessionID,
		"node_id":             ws.NodeID,
		"pc_name":             ws.PCName,
		"expires_at":          ws.ExpiresAt.Unix(),
		"idle_timeout_sec":    ws.IdleTimeoutSec,
		"session_cookie_only": ws.SessionCookieOnly,
	})
}

func (gw *WebGateway) handleSessionInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeWebJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "method_not_allowed"})
		return
	}
	now := gw.srv.nowFn()
	// NOTE: GET /_web/api/session is a passive health check and MUST NOT refresh lastUserActivityAt.
	ws, hasCookie, invalidated := gw.lookupActiveSession(r, now)
	if ws == nil {
		if hasCookie && invalidated {
			clearWebAuthCookies(w)
		}
		writeWebJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "unauthorized"})
		return
	}
	mode := "trusted"
	if ws.SessionCookieOnly {
		mode = "temp"
	}
	writeWebJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"web_session_id":      ws.WebSessionID,
		"node_id":             ws.NodeID,
		"pc_name":             ws.PCName,
		"mode":                mode,
		"expires_at":          ws.ExpiresAt.Unix(),
		"idle_timeout_sec":    ws.IdleTimeoutSec,
		"session_cookie_only": ws.SessionCookieOnly,
		"gateway_host":        gw.webCanonicalHost(r),
		"tunnel_connected":    ws.hasLiveTunnel(),
	})
}

func (gw *WebGateway) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWebJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "method_not_allowed"})
		return
	}
	c, _ := r.Cookie(cookieWebSID)
	sid := ""
	if c != nil {
		sid = strings.TrimSpace(c.Value)
	}
	if !gw.verifyBrowserSameOrigin(r, true, sid) {
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "csrf_failed"})
		return
	}
	gw.destroySession(sid)
	clearWebAuthCookies(w)
	writeWebJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type webSessionsRevokeReq struct {
	WebSessionID string `json:"web_session_id,omitempty"`
	NodeID       string `json:"node_id,omitempty"`
}

func (gw *WebGateway) handleSessionsRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWebJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "code": "method_not_allowed"})
		return
	}
	rawBody, err := readBoundedBody(w, r, maxWebMobileAPIBodyBytes)
	if err != nil {
		writeWebJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": "body_too_large"})
		return
	}
	now := gw.srv.nowFn()
	caller, ok := gw.authenticateMobileWebAPI(r, rawBody, now)
	if !ok {
		writeWebJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "unauthorized"})
		return
	}
	var req webSessionsRevokeReq
	if err := decodeStrictBodyJSON(rawBody, &req); err != nil {
		writeWebJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_request"})
		return
	}
	if req.WebSessionID == "" && req.NodeID == "" {
		writeWebJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "missing_target"})
		return
	}
	if req.WebSessionID != "" && !relayproto.IsLowerHex(req.WebSessionID, 32) {
		writeWebJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_web_session_id"})
		return
	}
	if req.NodeID != "" && !relayproto.IsLowerHex(req.NodeID, 32) {
		writeWebJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_node_id"})
		return
	}

	var toClose []*WebGatewaySession
	s := gw.srv
	s.stateMu.Lock()
	for sid, ws := range s.webSessions {
		if !s.cfg.AllowAnonymous && !s.sameOwner(ws.OwnerSub, caller.Sub) {
			continue
		}
		match := true
		if req.WebSessionID != "" && ws.WebSessionID != req.WebSessionID {
			match = false
		}
		if req.NodeID != "" && ws.NodeID != req.NodeID {
			match = false
		}
		if match {
			delete(s.webSessions, sid)
			if s.webSessionsByID[ws.WebSessionID] == ws {
				delete(s.webSessionsByID, ws.WebSessionID)
			}
			toClose = append(toClose, ws)
		}
	}
	s.stateMu.Unlock()

	for _, ws := range toClose {
		ws.closeAll()
	}

	writeWebJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"revoked": len(toClose),
	})
}

