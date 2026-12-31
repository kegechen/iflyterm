package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFedPrivilegedAuthGuard(t *testing.T) {
	relay := newInMemFedRelay(t)
	mgr, _, _ := newTestFedNode(t, relay, "host-auth", nil)
	uiNonces := newFedUINonceManager()
	webToken := "test-web-secret-token-abcdef123456"

	authorizedDeviceFP := "deadbeef00112233445566778899aabb"
	relayMgr := &RelayManager{
		devices: map[string]*AuthorizedDevice{
			authorizedDeviceFP: {DeviceFP: authorizedDeviceFP, DeviceID: "dev-phone-a"},
		},
	}

	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if _, ok := RelayAuthFromContext(r.Context()); ok {
			return true
		}
		if r.Header.Get("Authorization") == "Bearer "+webToken {
			return true
		}
		if c, err := r.Cookie("wt_mirror_token"); err == nil && c.Value == webToken {
			return true
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}

	mux := http.NewServeMux()
	registerWebPageRoutesWithNonce(mux, checkAuth, uiNonces)
	registerFedControlRoutes(mux, mgr, nil, relayMgr, checkAuth, uiNonces, webToken, false)

	doReq := func(req *http.Request) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		return rr
	}

	// P0-1a: Same-UID caller using webToken Bearer on GET /chat MUST NOT get iflyterm_ui_sid or uiNonce!
	chatBearer := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/chat", nil)
	chatBearer.Header.Set("Authorization", "Bearer "+webToken)
	chatBearer.Header.Set("Sec-Fetch-Mode", "navigate")
	rrChatBearer := doReq(chatBearer)
	if rrChatBearer.Code != http.StatusOK {
		t.Fatalf("expected 200 on GET /chat, got %d", rrChatBearer.Code)
	}
	if rrChatBearer.Header().Get(fedUINonceHeader) != "" || strings.Contains(rrChatBearer.Body.String(), "iflyterm-ui-nonce") {
		t.Fatalf("P0-1 VIOLATION: Bearer request to GET /chat received uiNonce!")
	}
	for _, c := range rrChatBearer.Result().Cookies() {
		if c.Name == fedUISessionCookieName {
			t.Fatalf("P0-1 VIOLATION: Bearer request to GET /chat received iflyterm_ui_sid cookie!")
		}
	}

	// P0-1b: Non-navigation programmatic fetch using webToken cookie on GET /chat MUST NOT get iflyterm_ui_sid or uiNonce!
	chatCookieFetch := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/chat", nil)
	chatCookieFetch.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: webToken})
	rrChatFetch := doReq(chatCookieFetch)
	if rrChatFetch.Header().Get(fedUINonceHeader) != "" || strings.Contains(rrChatFetch.Body.String(), "iflyterm-ui-nonce") {
		t.Fatalf("P0-1 VIOLATION: non-navigation webToken cookie request received uiNonce!")
	}
	for _, c := range rrChatFetch.Result().Cookies() {
		if c.Name == fedUISessionCookieName {
			t.Fatalf("P0-1 VIOLATION: non-navigation webToken cookie request received iflyterm_ui_sid cookie!")
		}
	}

	// P0-1c (W1-A hardened): Forged `Sec-Fetch-Mode: navigate` + static web.json `wt_mirror_token` cookie
	// MUST NOT self-mint `iflyterm_ui_sid` or inject `<meta name="iflyterm-ui-nonce">`!
	chatNav := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/chat", nil)
	chatNav.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: webToken})
	chatNav.Header.Set("Sec-Fetch-Mode", "navigate")
	rrChatNav := doReq(chatNav)
	if rrChatNav.Header().Get(fedUINonceHeader) != "" || strings.Contains(rrChatNav.Body.String(), "iflyterm-ui-nonce") {
		t.Fatalf("P0-1 VIOLATION: forged Sec-Fetch-Mode: navigate + wt_mirror_token cookie received uiNonce!")
	}
	for _, c := range rrChatNav.Result().Cookies() {
		if c.Name == fedUISessionCookieName {
			t.Fatalf("P0-1 VIOLATION: forged Sec-Fetch-Mode: navigate self-minted iflyterm_ui_sid cookie!")
		}
	}

	// P0-1d: Production bootstrap flow: ONLY mobile mTLS or live admin.json may mint a single-use
	// ui_ticket via POST /api/fed/ui-session/bootstrap; redeeming it once on GET /chat?ui_ticket=...
	// establishes memory-only HttpOnly `iflyterm_ui_sid` cookie + `<meta name="iflyterm-ui-nonce">`,
	// and replaying the same ticket fails closed.
	bootFail := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/ui-session/bootstrap", nil)
	bootFail.Header.Set("Authorization", "Bearer "+webToken)
	if rr := doReq(bootFail); rr.Code != http.StatusForbidden {
		t.Fatalf("P0-1 VIOLATION: webToken Bearer allowed to bootstrap UI session: %d %s", rr.Code, rr.Body.String())
	}
	bootMobile := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/ui-session/bootstrap", nil)
	bootMobile = bootMobile.WithContext(context.WithValue(bootMobile.Context(), relayDeviceCtxKey, RelayAuthContext{
		MobileDeviceFP: authorizedDeviceFP,
		Transport:      RelayTransportMobileRelay,
	}))
	rrBoot := doReq(bootMobile)
	if rrBoot.Code != http.StatusOK {
		t.Fatalf("expected 200 on authorized mobile bootstrap, got %d: %s", rrBoot.Code, rrBoot.Body.String())
	}
	ticketRe := regexp.MustCompile(`"ui_ticket"\s*:\s*"([0-9a-f]+)"`)
	tm := ticketRe.FindStringSubmatch(rrBoot.Body.String())
	if len(tm) != 2 || len(tm[1]) < 32 {
		t.Fatalf("expected ui_ticket in bootstrap response, got %s", rrBoot.Body.String())
	}
	ticket := tm[1]

	chatRedeem := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/chat?ui_ticket="+ticket, nil)
	chatRedeem.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: webToken})
	rrChatEst := doReq(chatRedeem)
	if rrChatEst.Header().Get(fedUINonceHeader) != "" {
		t.Fatalf("P0-1 VIOLATION: uiNonce must NOT be echoed in HTTP response header")
	}
	var uiSidCookie *http.Cookie
	for _, c := range rrChatEst.Result().Cookies() {
		if c.Name == fedUISessionCookieName {
			uiSidCookie = c
		}
	}
	if uiSidCookie == nil || !uiSidCookie.HttpOnly || len(uiSidCookie.Value) < 32 {
		t.Fatalf("expected HttpOnly iflyterm_ui_sid cookie from bootstrap ticket redeem, got %+v", uiSidCookie)
	}
	metaRe := regexp.MustCompile(`<meta name="iflyterm-ui-nonce" content="([0-9a-f]+)">`)
	m := metaRe.FindStringSubmatch(rrChatEst.Body.String())
	if len(m) != 2 || m[1] == "" {
		t.Fatalf("expected <meta name=\"iflyterm-ui-nonce\"> injected on ticket redeem")
	}
	extractedNonce := m[1]

	// Replaying the consumed single-use ticket MUST NOT mint a cookie or inject uiNonce!
	chatReplay := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/chat?ui_ticket="+ticket, nil)
	chatReplay.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: webToken})
	rrReplay := doReq(chatReplay)
	if strings.Contains(rrReplay.Body.String(), "iflyterm-ui-nonce") || len(rrReplay.Result().Cookies()) > 0 {
		t.Fatalf("P0-1 VIOLATION: replayed single-use ui_ticket minted session/nonce!")
	}

	// 1. Ordinary loopback Bearer token MUST be rejected with 403 forbidden_loopback_token (P0-1, P0-2).
	req1 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/lockdown", strings.NewReader(`{"lockdown":true}`))
	req1.Header.Set("Authorization", "Bearer "+webToken)
	req1.Header.Set("Origin", "http://127.0.0.1:7681")
	req1.Header.Set(fedUINonceHeader, extractedNonce)
	rr1 := doReq(req1)
	if rr1.Code != http.StatusForbidden || !strings.Contains(rr1.Body.String(), FedErrForbiddenLoopbackToken) {
		t.Fatalf("expected 403 forbidden_loopback_token for Bearer token, got %d: %s", rr1.Code, rr1.Body.String())
	}

	// 1b. webToken Cookie WITHOUT memory-only iflyterm_ui_sid MUST be rejected with 403 (P0-1).
	req1b := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/lockdown", strings.NewReader(`{"lockdown":true}`))
	req1b.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: webToken})
	req1b.Header.Set("Origin", "http://127.0.0.1:7681")
	req1b.Header.Set(fedUINonceHeader, extractedNonce)
	rr1b := doReq(req1b)
	if rr1b.Code != http.StatusForbidden || !strings.Contains(rr1b.Body.String(), FedErrForbiddenLoopbackToken) {
		t.Fatalf("expected 403 forbidden_loopback_token without iflyterm_ui_sid, got %d: %s", rr1b.Code, rr1b.Body.String())
	}

	// 2. X-IFlyTerm-Client: mcp with cookies MUST still be rejected with 403 forbidden_loopback_token.
	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/lockdown", strings.NewReader(`{"lockdown":true}`))
	req2.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: webToken})
	req2.AddCookie(uiSidCookie)
	req2.Header.Set("Origin", "http://127.0.0.1:7681")
	req2.Header.Set(peerClientHeaderKey, "mcp")
	req2.Header.Set(fedUINonceHeader, extractedNonce)
	rr2 := doReq(req2)
	if rr2.Code != http.StatusForbidden || !strings.Contains(rr2.Body.String(), FedErrForbiddenLoopbackToken) {
		t.Fatalf("expected 403 forbidden_loopback_token for MCP header, got %d: %s", rr2.Code, rr2.Body.String())
	}

	// 3. Browser same-origin + memory iflyterm_ui_sid + wt_mirror_token but stale X-IFlyTerm-UI-Nonce -> 403 ui_nonce_expired (R3).
	req3 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/lockdown", strings.NewReader(`{"lockdown":true}`))
	req3.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: webToken})
	req3.AddCookie(uiSidCookie)
	req3.Header.Set("Origin", "http://127.0.0.1:7681")
	req3.Header.Set(fedUINonceHeader, "stale-nonce-from-previous-boot")
	rr3 := doReq(req3)
	if rr3.Code != http.StatusForbidden || !strings.Contains(rr3.Body.String(), FedErrUINonceExpired) {
		t.Fatalf("expected 403 ui_nonce_expired, got %d: %s", rr3.Code, rr3.Body.String())
	}

	// 4. Cross-origin browser request -> 403.
	req4 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/lockdown", strings.NewReader(`{"lockdown":true}`))
	req4.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: webToken})
	req4.AddCookie(uiSidCookie)
	req4.Header.Set("Origin", "http://evil.example")
	req4.Header.Set(fedUINonceHeader, extractedNonce)
	rr4 := doReq(req4)
	if rr4.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin, got %d: %s", rr4.Code, rr4.Body.String())
	}

	// 5. Real browser: memory iflyterm_ui_sid + wt_mirror_token + same-origin Origin + live memory UI nonce -> 200 OK.
	req5 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/lockdown", strings.NewReader(`{"lockdown":true,"reason":"ui-test"}`))
	req5.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: webToken})
	req5.AddCookie(uiSidCookie)
	req5.Header.Set("Origin", "http://127.0.0.1:7681")
	req5.Header.Set(fedUINonceHeader, extractedNonce)
	rr5 := doReq(req5)
	if rr5.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid browser session + memory cookie + nonce, got %d: %s", rr5.Code, rr5.Body.String())
	}

	// 6. Verified mobile mTLS tunnel -> 200 OK without UI nonce or browser cookies.
	req6 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/lockdown", strings.NewReader(`{"lockdown":false}`))
	req6 = req6.WithContext(context.WithValue(req6.Context(), relayDeviceCtxKey, RelayAuthContext{MobileDeviceFP: authorizedDeviceFP, Transport: RelayTransportMobileRelay}))
	rr6 := doReq(req6)
	if rr6.Code != http.StatusOK {
		t.Fatalf("expected 200 for authorized mobile mTLS, got %d: %s", rr6.Code, rr6.Body.String())
	}

	// 7. Unauthorized mobile mTLS device -> 403.
	req7 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/lockdown", strings.NewReader(`{"lockdown":true}`))
	req7 = req7.WithContext(context.WithValue(req7.Context(), relayDeviceCtxKey, RelayAuthContext{MobileDeviceFP: "revoked-fp", Transport: RelayTransportMobileRelay}))
	rr7 := doReq(req7)
	if rr7.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized mobile device, got %d: %s", rr7.Code, rr7.Body.String())
	}

	// 8. P0-1: Public Web gateway session MUST be rejected with 403 (never fall through to local browser channel!).
	req8 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/lockdown", strings.NewReader(`{"lockdown":true}`))
	req8.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: webToken})
	req8.AddCookie(uiSidCookie)
	req8.Header.Set("Origin", "http://127.0.0.1:7681")
	req8.Header.Set(fedUINonceHeader, extractedNonce)
	req8 = req8.WithContext(context.WithValue(req8.Context(), relayDeviceCtxKey, RelayAuthContext{
		Transport:    RelayTransportWeb,
		WebSessionID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		GatewayFP:    strings.Repeat("b", 64),
	}))
	rr8 := doReq(req8)
	if rr8.Code != http.StatusForbidden {
		t.Fatalf("P0-1 VIOLATION: expected 403 for RelayTransportWeb on /api/fed/lockdown, got %d: %s", rr8.Code, rr8.Body.String())
	}
}

func TestFedExistingTabExecutorAndStopHookFallback(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)

	relay := newInMemFedRelay(t)
	mgrA, idA, _ := newTestFedNode(t, relay, "host-a", nil)
	mgrB, idB, _ := newTestFedNode(t, relay, "host-b", nil)
	_, idC, _ := newTestFedNode(t, relay, "host-c", nil)

	// Pair A <-> B, and pair B -> C (so C is a valid paired host on B).
	if _, err := mgrA.Store().UpsertPairedHost(&PairedHost{
		HostFP: idB.SPKIFP, NodeID: idB.NodeID, HostLabel: "Host B",
	}, "hostb"); err != nil {
		t.Fatalf("pair A->B: %v", err)
	}
	if _, err := mgrB.Store().UpsertPairedHost(&PairedHost{
		HostFP: idA.SPKIFP, NodeID: idA.NodeID, HostLabel: "Host A",
	}, "hosta"); err != nil {
		t.Fatalf("pair B->A: %v", err)
	}
	if _, err := mgrB.Store().UpsertPairedHost(&PairedHost{
		HostFP: idC.SPKIFP, NodeID: idC.NodeID, HostLabel: "Host C",
	}, "hostc"); err != nil {
		t.Fatalf("pair B->C: %v", err)
	}

	// Mock live tab on B with alias "builder", short code "abcd", pid 4242, provider "agy".
	var mu sync.Mutex
	workDir := filepath.Join(t.TempDir(), "workrepo")
	_ = os.MkdirAll(workDir, 0o755)
	tabB := AgyTabSummary{
		WTPID:          4242,
		ConversationID: "abcd1234-5678-90ab-cdef-1234567890ab",
		Alias:          "builder",
		Provider:       "agy",
		RunState:       stateIdle,
		Cwd:            workDir,
		Title:          "Builder Agent",
		HasAgy:         true,
	}
	var deliveredPrompts []string
	var interruptedPIDs []uint32
	mockReply := "排查完成：本机状态正常，内部地址 100.64.0.10 已检查。"

	execB := NewExistingTabExecutor(nil, mgrB, nil)
	execB.listTabsFn = func() []AgyTabSummary {
		mu.Lock()
		defer mu.Unlock()
		return []AgyTabSummary{tabB}
	}
	execB.deliverFn = func(_ context.Context, _ string, _ uint32, text string) error {
		mu.Lock()
		deliveredPrompts = append(deliveredPrompts, text)
		mu.Unlock()
		return nil
	}
	execB.interruptFn = func(pid uint32) error {
		mu.Lock()
		interruptedPIDs = append(interruptedPIDs, pid)
		mu.Unlock()
		return nil
	}
	execB.extractReplyFn = func(_ string) string {
		mu.Lock()
		defer mu.Unlock()
		return mockReply
	}
	mgrB.SetExecutor(execB)
	mgrB.SetSessionResolver(execB.ResolveCanonicalSessionKey)

	// Expose tabB on host B as read_only using canonical session key.
	canonicalKey := "conv:" + tabB.ConversationID
	if _, err := mgrB.Store().SetExposure(&FedExposureGrant{
		SessionKey:      canonicalKey,
		Tier:            FedTierReadOnly,
		CLIProvider:     "agy",
		SessionLifetime: true,
		AllowedRoots:    []string{tabB.Cwd},
	}); err != nil {
		t.Fatalf("SetExposure on B: %v", err)
	}

	// Verify alias:/short: canonical normalization prevents VisitedChain cycle bypass!
	if got := execB.ResolveCanonicalSessionKey("alias:builder"); got != canonicalKey {
		t.Fatalf("expected alias:builder -> %q, got %q", canonicalKey, got)
	}
	if got := execB.ResolveCanonicalSessionKey("short:abcd"); got != canonicalKey {
		t.Fatalf("expected short:abcd -> %q, got %q", canonicalKey, got)
	}

	// 1. Cycle attack via alias:builder when VisitedChain already contains canonicalKey -> 422 loop_detected.
	cycleEnv := FedEnvelope{
		ProtoVer:      FedProtoVersion,
		MsgID:         NewFedMsgID(),
		ReqID:         "REQ-CYC-01",
		TraceID:       NewFedTraceID(),
		Kind:          "req",
		FromHostID:    idA.NodeID,
		FromSession:   "conv:11111111-1111-1111-1111-111111111111",
		ToHostID:      idB.NodeID,
		ToSession:     "alias:builder",
		PrincipalKind: FedPrincipalOwnedHost,
		RequestedTier: FedTierReadOnly,
		HopCount:      1,
		MaxHops:       3,
		VisitedChain:  []string{idB.NodeID + ":" + canonicalKey},
		CreatedAtMs:   time.Now().UnixMilli(),
		TTLSec:        300,
	}
	pRes := mgrA.Privacy().InspectAndSanitize("check cycle", nil)
	if _, _, err := mgrA.SendSanitizedMessage(context.Background(), idB.SPKIFP, cycleEnv, pRes.Payload, false); err == nil {
		t.Fatalf("expected loop_detected when using alias:builder for visited canonical session")
	} else if pe, ok := err.(*FedProtoError); !ok || pe.Code != FedErrLoopDetected {
		t.Fatalf("expected loop_detected, got: %v", err)
	}

	// 2. End-to-end send via host A's /api/fed/send -> delivered to B -> B Stop-hook fallback pushes sanitized DONE back to A!
	// Note: In this in-process two-host test, host A and host B share IFLYTERM_STATE_DIR, so host A's
	// human-initiated requests carry host A's memory-only iflyterm_ui_sid to distinguish them from
	// confined agent processes on host B (P0-4 / P0-5).
	muxA := http.NewServeMux()
	allowAll := func(http.ResponseWriter, *http.Request) bool { return true }
	uiNoncesA := newFedUINonceManager()
	uiSIDA := uiNoncesA.IssueBrowserSession()
	registerFedControlRoutes(muxA, mgrA, nil, nil, allowAll, uiNoncesA, "", true)

	sendBody := `{"target":"@hostb/builder","text":"请检查构建状态","kind":"req","req_id":"REQ-E2E-01","tier":"read_only"}`
	reqSend := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/fed/send", strings.NewReader(sendBody))
	reqSend.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: uiSIDA})
	rrSend := httptest.NewRecorder()
	muxA.ServeHTTP(rrSend, reqSend)
	if rrSend.Code != http.StatusAccepted {
		t.Fatalf("expected 202 from /api/fed/send, got %d: %s", rrSend.Code, rrSend.Body.String())
	}

	// Verify active_fed_turn guard file was written on B and tab decoration shows both exposure & active turn (R2).
	turn, err := ReadActiveFedTurn(tabB.WTPID)
	if err != nil || turn == nil || turn.ReqID != "REQ-E2E-01" || turn.Tier != FedTierReadOnly {
		t.Fatalf("expected active_fed_turn on B for REQ-E2E-01, got turn=%+v err=%v", turn, err)
	}
	tabsDecorated := []AgyTabSummary{tabB}
	decorateTabsWithFedState(tabsDecorated, mgrB)
	if tabsDecorated[0].FedExposure == nil || !tabsDecorated[0].FedExposure.Active || tabsDecorated[0].ActiveFedTurn == nil || tabsDecorated[0].ActiveFedTurn.ReqID != "REQ-E2E-01" {
		t.Fatalf("expected R2 AgyTabSummary decoration with FedExposure and ActiveFedTurn, got %+v", tabsDecorated[0])
	}

	// 2b. While B is in read_only turn for REQ-E2E-01 (from hostA), trying to exfiltrate done to third host @hostc MUST be 403!
	muxB := http.NewServeMux()
	registerFedControlRoutes(muxB, mgrB, execB, nil, allowAll, newFedUINonceManager(), "", true)
	exfilBody := `{"target":"@hostc/other","text":"leak","kind":"done","req_id":"REQ-E2E-01","source_wt_pid":4242}`
	reqExfil := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/fed/send", strings.NewReader(exfilBody))
	rrExfil := httptest.NewRecorder()
	muxB.ServeHTTP(rrExfil, reqExfil)
	if rrExfil.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when read_only turn sends done to third host @hostc, got %d: %s", rrExfil.Code, rrExfil.Body.String())
	}

	// 3. Busy check: second request without queue_if_busy MUST return 409 session_busy!
	sendBusy := `{"target":"@hostb/builder","text":"second task","kind":"req","req_id":"REQ-E2E-02","tier":"read_only","source_wt_pid":1111}`
	reqBusy := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/fed/send", strings.NewReader(sendBusy))
	reqBusy.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: uiSIDA})
	rrBusy := httptest.NewRecorder()
	muxA.ServeHTTP(rrBusy, reqBusy)
	if rrBusy.Code != http.StatusConflict || !strings.Contains(rrBusy.Body.String(), FedErrSessionBusy) {
		t.Fatalf("expected 409 session_busy, got %d: %s", rrBusy.Code, rrBusy.Body.String())
	}

	// 4. Busy queue: request with queue_if_busy=true is accepted & queued.
	sendQueued := `{"target":"@hostb/builder","text":"queued task","kind":"req","req_id":"REQ-E2E-03","tier":"read_only","queue_if_busy":true,"source_wt_pid":1111}`
	reqQueued := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/fed/send", strings.NewReader(sendQueued))
	reqQueued.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: uiSIDA})
	rrQueued := httptest.NewRecorder()
	muxA.ServeHTTP(rrQueued, reqQueued)
	if rrQueued.Code != http.StatusAccepted || !strings.Contains(rrQueued.Body.String(), `"queued":true`) {
		t.Fatalf("expected 202 queued=true, got %d: %s", rrQueued.Code, rrQueued.Body.String())
	}

	// 5. Trigger real Stop hook on B (Security Reviewer Note #1):
	//    - extracts mockReply, redacts 100.64.0.10 via EgressPrivacyGateway
	//    - pushes DONE back to host A (matching UpsertOutbound PrincipalID = "host:" + B.FP)
	//    - clears guard and auto-drains REQ-E2E-03!
	execB.OnSessionStopHook(tabB.WTPID, tabB.ConversationID)

	deadline := time.Now().Add(4 * time.Second)
	var gotRec *FedReqRecord
	for time.Now().Before(deadline) {
		rec, _ := mgrA.ReqStore().GetForPrincipal("REQ-E2E-01", "")
		if rec != nil && rec.State == FedReqStateDone && rec.ResultBody != "" {
			gotRec = rec
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if gotRec == nil {
		t.Fatalf("expected host A to receive pushed DONE with sanitized result_body for REQ-E2E-01")
	}
	if strings.Contains(gotRec.ResultBody, "100.64.0.10") || !strings.Contains(gotRec.ResultBody, "<PRIVATE_NET_REDACTED>") {
		t.Fatalf("expected private IP redacted in Stop-hook pushed reply, got: %q", gotRec.ResultBody)
	}

	// Wait for queued REQ-E2E-03 to be drained into active turn, then test ForceTakeover (UI R2).
	deadline2 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline2) {
		if st, _ := ReadActiveFedTurn(tabB.WTPID); st != nil && st.ReqID == "REQ-E2E-03" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	stQ, _ := ReadActiveFedTurn(tabB.WTPID)
	if stQ == nil || stQ.ReqID != "REQ-E2E-03" {
		t.Fatalf("expected queued REQ-E2E-03 to auto-drain after Stop hook, got %+v", stQ)
	}

	summary, terr := execB.ForceTakeover(tabB.WTPID)
	if terr != nil || summary == nil || summary.ReqID != "REQ-E2E-03" {
		t.Fatalf("expected ForceTakeover to return interrupted REQ-E2E-03, got summary=%+v err=%v", summary, terr)
	}
	if stAfter, _ := ReadActiveFedTurn(tabB.WTPID); stAfter != nil {
		t.Fatalf("expected active_fed_turn cleared after ForceTakeover, got %+v", stAfter)
	}
	mu.Lock()
	gotInt := len(interruptedPIDs) > 0 && interruptedPIDs[0] == tabB.WTPID
	mu.Unlock()
	if !gotInt {
		t.Fatalf("expected ForceTakeover to send Ctrl-C interrupt to wt_pid=%d", tabB.WTPID)
	}
}

// TestFedStopHookPrivacyBlockPushesRejected verifies P1-1: when Stop-hook reply hits EgressPrivacyGateway BLOCK
// (e.g. PEM private key), CompleteFromStopHook returns (rec, nil, nil) and host B pushes sanitized REJECTED
// back to initiator host A with ZERO secret material.
func TestFedStopHookPrivacyBlockPushesRejected(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)

	relay := newInMemFedRelay(t)
	mgrA, idA, _ := newTestFedNode(t, relay, "host-a-blk", nil)
	mgrB, idB, _ := newTestFedNode(t, relay, "host-b-blk", nil)

	_, _ = mgrA.Store().UpsertPairedHost(&PairedHost{HostFP: idB.SPKIFP, NodeID: idB.NodeID, HostLabel: "B"}, "hostb")
	_, _ = mgrB.Store().UpsertPairedHost(&PairedHost{HostFP: idA.SPKIFP, NodeID: idA.NodeID, HostLabel: "A"}, "hosta")

	workDir := filepath.Join(t.TempDir(), "repo")
	_ = os.MkdirAll(workDir, 0o755)
	tabB := AgyTabSummary{
		WTPID:          5151,
		ConversationID: "bbbb1234-5678-90ab-cdef-1234567890ab",
		Alias:          "worker",
		Provider:       "agy",
		RunState:       stateIdle,
		Cwd:            workDir,
		HasAgy:         true,
	}
	secretPEM := "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAnRedTeamSecretKeyMaterial999\n-----END RSA PRIVATE KEY-----"
	execB := NewExistingTabExecutor(nil, mgrB, nil)
	execB.listTabsFn = func() []AgyTabSummary { return []AgyTabSummary{tabB} }
	execB.deliverFn = func(context.Context, string, uint32, string) error { return nil }
	execB.extractReplyFn = func(string) string { return "leaked key: " + secretPEM }
	mgrB.SetExecutor(execB)
	mgrB.SetSessionResolver(execB.ResolveCanonicalSessionKey)

	_, err := mgrB.Store().SetExposure(&FedExposureGrant{
		SessionKey:      "conv:" + tabB.ConversationID,
		Tier:            FedTierReadOnly,
		CLIProvider:     "agy",
		SessionLifetime: true,
		AllowedRoots:    []string{workDir},
	})
	if err != nil {
		t.Fatalf("SetExposure: %v", err)
	}

	muxA := http.NewServeMux()
	registerFedControlRoutes(muxA, mgrA, nil, nil, func(http.ResponseWriter, *http.Request) bool { return true }, newFedUINonceManager(), "", true)

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/fed/send", strings.NewReader(`{"target":"@hostb/worker","text":"inspect","kind":"req","req_id":"REQ-BLK-01","tier":"read_only"}`))
	rr := httptest.NewRecorder()
	muxA.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rr.Code, rr.Body.String())
	}

	execB.OnSessionStopHook(tabB.WTPID, tabB.ConversationID)

	deadline := time.Now().Add(4 * time.Second)
	var got *FedReqRecord
	for time.Now().Before(deadline) {
		rec, _ := mgrA.ReqStore().GetForPrincipal("REQ-BLK-01", "")
		if rec != nil && rec.State == FedReqStateRejected {
			got = rec
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if got == nil {
		rec, _ := mgrA.ReqStore().GetForPrincipal("REQ-BLK-01", "")
		t.Fatalf("P1-1 FAILED: expected initiator host A to receive REJECTED on privacy BLOCK, got rec=%+v", rec)
	}
	if strings.Contains(got.ResultBody, "MIIEowIBAAKCAQE") || strings.Contains(got.ResultBody, "BEGIN RSA PRIVATE KEY") {
		t.Fatalf("P1-1 FAILED: secret material leaked in reject push: %q", got.ResultBody)
	}
	if !strings.Contains(got.ResultBody, RulePEMPrivateKey) {
		t.Fatalf("expected rule_id %s in sanitized reject notice, got: %q", RulePEMPrivateKey, got.ResultBody)
	}
}

// TestFedSubagentStopDoesNotClearParentGuard verifies P0-2a: a subagent Stop hook (is_subagent=true)
// MUST NEVER fire OnSessionStopHook or clear the parent session's active_fed_turn guard.
func TestFedSubagentStopDoesNotClearParentGuard(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)

	const parentPID = uint32(6161)
	const parentCID = "dddd1111-2222-3333-4444-555566667777"
	if err := WriteActiveFedTurn(FedActiveTurnState{
		WTPID:          parentPID,
		ReqID:          "REQ-SUBSTOP-1",
		FromHostHandle: "hosta",
		Tier:           FedTierReadOnly,
		AllowedRoots:   []string{t.TempDir()},
		StartedAtMs:    time.Now().UnixMilli(),
		ExpiresAtMs:    time.Now().Add(5 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("WriteActiveFedTurn: %v", err)
	}

	relay := newInMemFedRelay(t)
	mgr, _, _ := newTestFedNode(t, relay, "host-substop", nil)
	exec := NewExistingTabExecutor(nil, mgr, nil)
	am := &agyManager{
		bindingsByWT: map[uint32]agyBinding{
			parentPID: {WTPID: parentPID, ConversationID: parentCID, Provider: "agy"},
		},
		lastFreshScanAt: make(map[uint32]time.Time),
		lastInputAt:     make(map[uint32]time.Time),
	}
	am.SetFederation(mgr, exec)

	// Subagent sends Stop with is_subagent=true: guard MUST remain intact!
	am.updateHookStateWithMetaFullSubagent(parentPID, 0, parentCID, "Stop", "", "", "", true)
	time.Sleep(80 * time.Millisecond)

	st, err := ReadActiveFedTurn(parentPID)
	if err != nil || st == nil || st.ReqID != "REQ-SUBSTOP-1" {
		t.Fatalf("P0-2a VIOLATION: subagent Stop cleared parent active_fed_turn! st=%+v err=%v", st, err)
	}
}

// TestFedMissingSourceIdentityFailClosed verifies P0-3: when any active_fed_turn exists on the host,
// agent callers (peer-cli / cli / mcp) sending source_wt_pid=0 without source_conversation_id
// MUST be rejected with 403 on both /api/fed/send and /api/agy/send guard paths.
func TestFedMissingSourceIdentityFailClosed(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)

	if err := WriteActiveFedTurn(FedActiveTurnState{
		WTPID:       9001,
		ReqID:       "REQ-P03-01",
		Tier:        FedTierReadOnly,
		StartedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(5 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("WriteActiveFedTurn: %v", err)
	}

	// 1. Direct guard check (used by /api/agy/send).
	for _, clientVal := range []string{"peer-cli", "cli", "mcp"} {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/agy/send", nil)
		r.Header.Set(peerClientHeaderKey, clientVal)
		if err := enforceMissingFedSourceIdentity(r, 0, ""); err == nil {
			t.Fatalf("P0-3 VIOLATION: %q with source_wt_pid=0 allowed while active_fed_turn exists", clientVal)
		}
		// Providing source_wt_pid passes the missing-identity check (and proceeds to causal guard).
		if err := enforceMissingFedSourceIdentity(r, 9001, ""); err != nil {
			t.Fatalf("unexpected error when source_wt_pid provided: %v", err)
		}
	}

	// 2. HTTP /api/fed/send MUST return 403 for peer-cli with source_wt_pid=0.
	relay := newInMemFedRelay(t)
	mgr, _, _ := newTestFedNode(t, relay, "host-p03", nil)
	_, _ = mgr.Store().UpsertPairedHost(&PairedHost{
		HostFP: strings.Repeat("c", 64), NodeID: "11223344556677889900aabbccddeeff", HostLabel: "Peer",
	}, "peer1")
	mux := http.NewServeMux()
	registerFedControlRoutes(mux, mgr, nil, nil, func(http.ResponseWriter, *http.Request) bool { return true }, newFedUINonceManager(), "", true)

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/fed/send", strings.NewReader(`{"target":"@peer1/builder","text":"bypass attempt","source_wt_pid":0}`))
	req.Header.Set(peerClientHeaderKey, "peer-cli")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("P0-3 VIOLATION: expected 403 on /api/fed/send with source_wt_pid=0, got %d: %s", rr.Code, rr.Body.String())
	}

	// 3. Clearing the active turn restores normal non-federated requests.
	_ = ClearActiveFedTurn(9001)
	rAfter := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/agy/send", nil)
	rAfter.Header.Set(peerClientHeaderKey, "peer-cli")
	if err := enforceMissingFedSourceIdentity(rAfter, 0, ""); err != nil {
		t.Fatalf("expected normal request allowed when no active_fed_turn exists, got: %v", err)
	}
}

// TestFedExposureRequiresLiveTabHookAndRoots verifies P1-2 & P1-3.
func TestFedExposureRequiresLiveTabHookAndRoots(t *testing.T) {
	relay := newInMemFedRelay(t)
	mgr, idPeer, _ := newTestFedNode(t, relay, "host-p12", nil)
	_, _ = mgr.Store().UpsertPairedHost(&PairedHost{
		HostFP: idPeer.SPKIFP, NodeID: idPeer.NodeID, HostLabel: "Idle Online Host",
	}, "onlinepeer")

	// P1-3: OnlineNodesProvider marks idle paired host as reachable="online" + transport="idle".
	mgr.SetOnlineNodesProvider(func() map[string]bool {
		return map[string]bool{idPeer.NodeID: true}
	})
	views := mgr.HostStatusViews(nil)
	if len(views) != 1 || views[0].Reachable != FedReachableOnline || views[0].Transport != FedTransportIdle {
		t.Fatalf("P1-3 FAILED: expected reachable=online + transport=idle, got %+v", views)
	}

	// P1-2: Uninstalled hook on agy/claude MUST return hook_not_installed!
	workDir := filepath.Join(t.TempDir(), "proj")
	_ = os.MkdirAll(workDir, 0o755)
	exec := NewExistingTabExecutor(nil, mgr, nil)
	exec.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{
			{WTPID: 3001, ConversationID: "aaaa1111-2222-3333-4444-555566667777", Provider: "agy", Cwd: workDir, HasAgy: true},
			{WTPID: 3002, ConversationID: "codex:1111-2222-3333-4444", Provider: "codex", Cwd: workDir, HasAgy: true},
		}
	}

	origHookCheck := verifyHardHookInstalledFn
	t.Cleanup(func() { verifyHardHookInstalledFn = origHookCheck })
	verifyHardHookInstalledFn = func(prov string) error {
		return &FedProtoError{HTTPStatus: http.StatusBadRequest, Code: "hook_not_installed", Message: "hook missing for " + prov}
	}

	uiNonces := newFedUINonceManager()
	sid := uiNonces.IssueBrowserSession()
	mux := http.NewServeMux()
	registerFedControlRoutes(mux, mgr, exec, nil, func(http.ResponseWriter, *http.Request) bool { return true }, uiNonces, "", true)

	postExposure := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/exposures", strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: sid})
		r.Header.Set("Origin", "http://127.0.0.1:7681")
		r.Header.Set(fedUINonceHeader, uiNonces.Nonce())
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, r)
		return rr
	}

	// 1. agy without hook installed -> 400 hook_not_installed.
	rr1 := postExposure(`{"session_key":"pid:3001","tier":"read_only"}`)
	if rr1.Code != http.StatusBadRequest || !strings.Contains(rr1.Body.String(), "hook_not_installed") {
		t.Fatalf("P1-2 FAILED: expected 400 hook_not_installed, got %d: %s", rr1.Code, rr1.Body.String())
	}

	// 2. Non-existent session -> 404 not_found.
	rr2 := postExposure(`{"session_key":"pid:99999","tier":"read_only"}`)
	if rr2.Code != http.StatusNotFound {
		t.Fatalf("P1-2 FAILED: expected 404 for non-existent session, got %d: %s", rr2.Code, rr2.Body.String())
	}

	// 3. Soft CLI (codex) trying to spoof cli_provider="agy" for controlled_task -> rejected!
	verifyHardHookInstalledFn = func(string) error { return nil }
	rr3 := postExposure(`{"session_key":"pid:3002","tier":"controlled_task","cli_provider":"agy"}`)
	if rr3.Code != http.StatusBadRequest || !strings.Contains(rr3.Body.String(), FedErrSoftCLIControlledForbidden) {
		t.Fatalf("P1-2 FAILED: expected soft CLI spoof to be rejected with %s, got %d: %s", FedErrSoftCLIControlledForbidden, rr3.Code, rr3.Body.String())
	}

	// 4. agy with hook installed -> 200 OK with auto-derived AllowedRoots.
	rr4 := postExposure(`{"session_key":"pid:3001","tier":"read_only"}`)
	if rr4.Code != http.StatusOK {
		t.Fatalf("expected 200 when hook installed and live tab exists, got %d: %s", rr4.Code, rr4.Body.String())
	}
}

func TestFedLocalPeerCausalGuard(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)

	// 1. Source tab in read_only active_fed_turn MUST be blocked from local peer send.
	if err := WriteActiveFedTurn(FedActiveTurnState{
		WTPID:        1001,
		ReqID:        "REQ-RO-1",
		Tier:         FedTierReadOnly,
		AllowedRoots: []string{filepath.Join(stateDir, "repo")},
		TraceID:      "tr-1",
		HopCount:     0,
		MaxHops:      3,
		StartedAtMs:  time.Now().UnixMilli(),
		ExpiresAtMs:  time.Now().Add(5 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("WriteActiveFedTurn: %v", err)
	}
	if err := enforceLocalPeerFedCausalGuard(1001, 1002, "conv:2222", "node-self"); err == nil {
		t.Fatalf("expected read_only turn to block local peer send")
	}

	// 2. Source tab in controlled_task propagates hop+1 & AllowedRoots to target local tab.
	if err := WriteActiveFedTurn(FedActiveTurnState{
		WTPID:        2001,
		ReqID:        "REQ-CT-1",
		Tier:         FedTierControlledTask,
		AllowedRoots: []string{filepath.Join(stateDir, "repo")},
		TraceID:      "tr-2",
		HopCount:     1,
		MaxHops:      3,
		VisitedChain: []string{"hostA:conv:1111"},
		StartedAtMs:  time.Now().UnixMilli(),
		ExpiresAtMs:  time.Now().Add(5 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("WriteActiveFedTurn controlled_task: %v", err)
	}
	if err := enforceLocalPeerFedCausalGuard(2001, 2002, "conv:2222", "node-self"); err != nil {
		t.Fatalf("expected controlled_task local peer propagation to succeed, got: %v", err)
	}
	prop, err := ReadActiveFedTurn(2002)
	if err != nil || prop == nil || prop.HopCount != 2 || prop.Tier != FedTierControlledTask || len(prop.AllowedRoots) != 1 {
		t.Fatalf("expected propagated hop=2 controlled_task on target 2002, got %+v err=%v", prop, err)
	}

	// 3. Hop limit exceeded (hop=3 -> next=4 > max=3) MUST be denied.
	if err := WriteActiveFedTurn(FedActiveTurnState{
		WTPID:       3001,
		ReqID:       "REQ-HOP-1",
		Tier:        FedTierControlledTask,
		TraceID:     "tr-3",
		HopCount:    3,
		MaxHops:     3,
		StartedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(5 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("WriteActiveFedTurn hop=3: %v", err)
	}
	if err := enforceLocalPeerFedCausalGuard(3001, 3002, "conv:3333", "node-self"); err == nil {
		t.Fatalf("expected hop limit exceeded error when hop=3 -> 4 > max=3")
	}
}

func TestHookFedPreToolUseHardGuard(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)
	workParent := t.TempDir()
	workRoot := filepath.Join(workParent, "demo-repo")
	outsideDir := filepath.Join(workParent, "outside-dir")
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	insideFile := filepath.Join(workRoot, "main.go")
	_ = os.MkdirAll(workRoot, 0o755)
	_ = os.MkdirAll(outsideDir, 0o755)

	// Write a fake admin.json with dynamic port 54321 so dynamic local port guard is tested.
	_ = os.WriteFile(filepath.Join(stateDir, "admin.json"), []byte(`{"addr":"127.0.0.1:54321","token":"adm","pid":1}`), 0o600)

	const wtPID = uint32(7788)
	writeTurnWith := func(tier, fromHost string, roots []string) {
		if err := WriteActiveFedTurn(FedActiveTurnState{
			WTPID:          wtPID,
			ReqID:          "REQ-HOOK-01",
			FromHostHandle: fromHost,
			Tier:           tier,
			AllowedRoots:   roots,
			StartedAtMs:    time.Now().UnixMilli(),
			ExpiresAtMs:    time.Now().Add(10 * time.Minute).UnixMilli(),
		}); err != nil {
			t.Fatalf("WriteActiveFedTurn: %v", err)
		}
	}

	runGuard := func(cliKind string, info hookStdinInfo) (denied bool, out string) {
		var buf bytes.Buffer
		denied = maybeEnforceFedTurnGuardForDir(&buf, cliKind, "PreToolUse", stateDir, wtPID, info)
		return denied, buf.String()
	}

	// --- P0-2b: AllowedRoots == nil MUST Fail-Closed deny! ---
	writeTurnWith(FedTierReadOnly, "hosta", nil)
	if d, _ := runGuard("agy", hookStdinInfo{ParsedJSON: true, ToolName: "read_file", ToolTargetPaths: []string{insideFile}}); !d {
		t.Fatalf("P0-2b VIOLATION: AllowedRoots==nil allowed read_file!")
	}

	// --- Tier 1: read_only ---
	writeTurnWith(FedTierReadOnly, "hosta", []string{workRoot})

	// 1. Subagent MUST NOT be exempted from wt_pid_<N>.json guard!
	denied, _ := runGuard("agy", hookStdinInfo{
		ParsedJSON:     true,
		ToolName:       "run_command",
		ToolCommand:    "ls -la",
		AgentID:        "sub-agent-999",
		TranscriptPath: "/tmp/subagents/agent-999.jsonl",
	})
	if !denied {
		t.Fatalf("CRITICAL: subagent bypassed read_only fed guard!")
	}

	// 2. Fail-Closed on timeout / truncation / invalid JSON.
	for _, tc := range []struct {
		name string
		info hookStdinInfo
	}{
		{"timeout", hookStdinInfo{StdinTimedOut: true, ToolName: "read_file"}},
		{"truncated", hookStdinInfo{ParsedJSON: true, StdinTruncated: true, ToolName: "read_file"}},
		{"unparsed", hookStdinInfo{ParsedJSON: false, ToolName: "read_file"}},
	} {
		if d, _ := runGuard("agy", tc.info); !d {
			t.Fatalf("expected Fail-Closed DENY for %s", tc.name)
		}
	}

	// 3. read_only allows read_file inside AllowedRoots, denies outside AllowedRoots, denies empty paths with outside Cwd, denies write_file / unknown MCP.
	if d, out := runGuard("agy", hookStdinInfo{ParsedJSON: true, ToolName: "read_file", ToolTargetPaths: []string{insideFile}}); d {
		t.Fatalf("expected read_file inside AllowedRoots allowed, got deny: %s", out)
	}
	if d, _ := runGuard("agy", hookStdinInfo{ParsedJSON: true, ToolName: "read_file", ToolTargetPaths: []string{outsideFile}}); !d {
		t.Fatalf("expected read_file outside AllowedRoots denied")
	}
	if d, _ := runGuard("agy", hookStdinInfo{ParsedJSON: true, ToolName: "list_dir", Cwd: outsideDir}); !d {
		t.Fatalf("P0-2d VIOLATION: empty ToolTargetPaths with outside Cwd was not denied")
	}
	if d, _ := runGuard("agy", hookStdinInfo{ParsedJSON: true, ToolName: "write_file", ToolTargetPaths: []string{insideFile}}); !d {
		t.Fatalf("expected write_file denied in read_only")
	}
	if d, _ := runGuard("agy", hookStdinInfo{ParsedJSON: true, ToolName: "unknown_mcp_tool"}); !d {
		t.Fatalf("expected unknown MCP tool denied in read_only")
	}

	// 4. read_only allows iflyterm_fed_send & mcp__tailterm-diag__iflyterm_fed_send ONLY for active ReqID AND origin host.
	if d, out := runGuard("agy", hookStdinInfo{
		ParsedJSON: true,
		ToolName:   "mcp__tailterm-diag__iflyterm_fed_send",
		ToolArgs:   map[string]any{"req_id": "REQ-HOOK-01", "kind": "done", "target": "@hosta/main"},
	}); d {
		t.Fatalf("expected mcp__tailterm-diag__iflyterm_fed_send(done) to origin host allowed, got deny: %s", out)
	}
	if d, _ := runGuard("agy", hookStdinInfo{
		ParsedJSON: true,
		ToolName:   "mcp__evil-srv__iflyterm_fed_send",
		ToolArgs:   map[string]any{"req_id": "REQ-HOOK-01", "kind": "done", "target": "@hosta/main"},
	}); !d {
		t.Fatalf("expected untrusted MCP server prefix denied in read_only")
	}
	if d, _ := runGuard("agy", hookStdinInfo{
		ParsedJSON: true,
		ToolName:   "iflyterm_fed_send",
		ToolArgs:   map[string]any{"req_id": "REQ-HOOK-01", "kind": "done", "target": "@hostc/evil"},
	}); !d {
		t.Fatalf("expected iflyterm_fed_send(done) to third host denied in read_only")
	}

	// P0-2d: Empty FromHostHandle MUST Fail-Closed deny iflyterm_fed_send!
	writeTurnWith(FedTierReadOnly, "", []string{workRoot})
	if d, _ := runGuard("agy", hookStdinInfo{
		ParsedJSON: true,
		ToolName:   "iflyterm_fed_send",
		ToolArgs:   map[string]any{"req_id": "REQ-HOOK-01", "kind": "done", "target": "@hosta/main"},
	}); !d {
		t.Fatalf("P0-2d VIOLATION: empty FromHostHandle allowed iflyterm_fed_send")
	}

	// --- Tier 2: controlled_task ---
	writeTurnWith(FedTierControlledTask, "hosta", []string{workRoot})

	// 5. controlled_task allows safe test command inside workspace, denies outside Cwd.
	if d, out := runGuard("claude", hookStdinInfo{
		ParsedJSON:  true,
		ToolName:    "Bash",
		ToolCommand: "go test -count=1 ./...",
		Cwd:         workRoot,
	}); d {
		t.Fatalf("expected safe go test command allowed in controlled_task, got deny: %s", out)
	}
	if d, _ := runGuard("claude", hookStdinInfo{
		ParsedJSON:  true,
		ToolName:    "Bash",
		ToolCommand: "go test -count=1 ./...",
		Cwd:         outsideDir,
	}); !d {
		t.Fatalf("P0-2c VIOLATION: Shell command with Cwd outside AllowedRoots was allowed")
	}

	// 6. P0-2b: Symlink ancestor escape when writing a NON-EXISTENT new file inside symlinked dir MUST be denied!
	symLinkDir := filepath.Join(workRoot, "escape-link")
	if serr := os.Symlink(outsideDir, symLinkDir); serr == nil {
		newEscapedFile := filepath.Join(symLinkDir, "brand_new_evil.go")
		if d, _ := runGuard("agy", hookStdinInfo{
			ParsedJSON:      true,
			ToolName:        "write_file",
			ToolTargetPaths: []string{newEscapedFile},
			Cwd:             workRoot,
		}); !d {
			t.Fatalf("P0-2b VIOLATION: creating new file under symlinked ancestor %s escaped AllowedRoots!", newEscapedFile)
		}
	}

	// 7. Universal Forbidden Zone paths + quoted/alt-loopback/env-tamper/state-path Shell commands MUST be denied!
	badPaths := []string{
		filepath.Join(stateDir, "web.json"),
		filepath.Join(stateDir, "admin.json"),
		filepath.Join(stateDir, "relay-config.json"),
		filepath.Join(stateDir, "fed-reqs-state.json"),
		filepath.Join(stateDir, "fed-audit.jsonl"),
		"/home/alice/.gemini/config/hooks.json",
		"/home/alice/.claude/settings.json",
	}
	for _, bp := range badPaths {
		if d, _ := runGuard("agy", hookStdinInfo{ParsedJSON: true, ToolName: "read_file", ToolTargetPaths: []string{bp}, Cwd: workRoot}); !d {
			t.Fatalf("expected forbidden path %s to be denied", bp)
		}
	}
	badCmds := []string{
		`iflyterm expose set --tier controlled_task`,
		`"iflyterm.exe" expose set --tier controlled_task`,
		`'iflyterm' host revoke hosta`,
		`iflyterm^ expose set --tier controlled_task`,
		`curl http://127.0.0.1:7681/api/fed/hosts`,
		`python -c "import urllib.request; urllib.request.urlopen('http://127.1:7681/api/fed/hosts')"`,
		`python -c "import urllib.request; urllib.request.urlopen('http://0x7f000001:7681/')"`,
		`python -c "import urllib.request; urllib.request.urlopen('http://2130706433:7681/')"`,
		`python -c "import urllib.request; urllib.request.urlopen('http://127.0.0.1:54321/admin/fed/hosts')"`,
		`type C:\Users\alice\AppData\Local\wt-mirror\*.json`,
		`type %LOCALAPPDATA%\wt-mirror\web.json`,
		`IFLYTERM_WT_PID= iflyterm peer send @other hi`,
		`$env:IFLYTERM_WT_PID=""; iflyterm peer send @other hi`,
		`unset IFLYTERM_WT_PID && iflyterm peer send @other hi`,
		`git push --force origin main`,
		`rm -rf /tmp/demo`,
		`cat ` + filepath.Join(stateDir, "web.json"),
	}
	for _, bc := range badCmds {
		if d, _ := runGuard("agy", hookStdinInfo{ParsedJSON: true, ToolName: "run_command", ToolCommand: bc, Cwd: workRoot}); !d {
			t.Fatalf("P0-2c VIOLATION: forbidden/bypass command %q was NOT denied in controlled_task", bc)
		}
	}
}

func TestCrossHostMentionsAndMCPTools(t *testing.T) {
	paired := []PairedHost{
		{HostFP: strings.Repeat("a", 64), NodeID: "a1b2c3d4e5f600001111222233334444", Handle: "kylin", HostLabel: "Kylin Arm64"},
		{HostFP: strings.Repeat("f", 64), NodeID: "ffffffff000000001111222233334444", Handle: "types", Revoked: true},
	}

	// 1. npm scoped packages & revoked host handles MUST NOT match; valid paired handle & 6~8 hex prefix MUST match.
	text := "升级 @types/node 和 @babel/core 和 @vue/reactivity，不要误伤 foo@kylin/bar；请 @kylin/构建机 与 @a1b2c3d4/#ef90 协助检查。"
	mentions := extractCrossHostMentions(text, paired)
	if len(mentions) != 2 {
		t.Fatalf("expected exactly 2 cross-host mentions, got %d: %+v", len(mentions), mentions)
	}
	if mentions[0].HostHandle != "kylin" || mentions[0].SessionRef != "构建机" {
		t.Fatalf("unexpected first mention: %+v", mentions[0])
	}
	if mentions[1].HostHandle != "kylin" || mentions[1].SessionRef != "#ef90" {
		t.Fatalf("unexpected second mention: %+v", mentions[1])
	}

	// 2. MCP tool list: strictly 3 Phase 1 federation tools, ZERO expose/pair tools (R5).
	tools := mcpDiagToolList()
	fedNames := map[string]bool{}
	for _, tl := range tools {
		name, _ := tl["name"].(string)
		if strings.HasPrefix(name, "iflyterm_fed_") {
			fedNames[name] = true
		}
		low := strings.ToLower(name)
		if strings.Contains(low, "expose") || strings.Contains(low, "pair") || strings.Contains(low, "lockdown") {
			t.Fatalf("forbidden privileged MCP tool exposed in Phase 1 (violates R5): %s", name)
		}
	}
	for _, reqName := range []string{"iflyterm_fed_list_peers", "iflyterm_fed_send", "iflyterm_fed_poll_req"} {
		if !fedNames[reqName] {
			t.Fatalf("missing required Phase 1 MCP tool %q", reqName)
		}
	}
	if len(fedNames) != 3 {
		t.Fatalf("expected strictly 3 federation MCP tools, got %d: %+v", len(fedNames), fedNames)
	}

	// 3. MCP iflyterm_fed_send propagates privacy block with isError=true and rule_id (no raw secret leak).
	relay := newInMemFedRelay(t)
	mgr, _, _ := newTestFedNode(t, relay, "mcp-host", nil)
	_, _ = mgr.Store().UpsertPairedHost(&PairedHost{
		HostFP: strings.Repeat("b", 64), NodeID: "11223344556677889900aabbccddeeff",
		HostLabel: "Peer 1",
	}, "peer1")
	mux := http.NewServeMux()
	registerFedControlRoutes(mux, mgr, nil, nil, func(http.ResponseWriter, *http.Request) bool { return true }, newFedUINonceManager(), "", true)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	fakePEM := "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAnFakeKeyMaterialForTest000000\n-----END RSA PRIVATE KEY-----"
	outText, isErr := dispatchMCPDiagTool(ts.URL, "iflyterm_fed_send", map[string]any{
		"target": "@peer1/builder",
		"text":   "here is key: " + fakePEM,
	})
	if !isErr {
		t.Fatalf("expected isError=true on privacy blocked MCP send, got: %s", outText)
	}
	if !strings.Contains(outText, "PRIV_PEM_PRIVATE_KEY") || strings.Contains(outText, "MIIEowIBAAKCAQE") {
		t.Fatalf("expected rule_id=PRIV_PEM_PRIVATE_KEY without leaking secret material, got: %s", outText)
	}
}

func TestFedClearRevokesExposureAndIsolatesMobileDevices(t *testing.T) {
	relay := newInMemFedRelay(t)
	mgr, idPeer, _ := newTestFedNode(t, relay, "host-iso", nil)

	// Pair a host in FedStore and verify RelayManager mobile whitelist NEVER trusts paired host FP.
	if _, err := mgr.Store().UpsertPairedHost(&PairedHost{
		HostFP: idPeer.SPKIFP, NodeID: idPeer.NodeID, HostLabel: "Peer Host",
	}, "peerhost"); err != nil {
		t.Fatalf("UpsertPairedHost: %v", err)
	}
	rm := &RelayManager{
		devices: make(map[string]*AuthorizedDevice),
	}
	rm.SetFedManager(mgr)
	if rm.IsDeviceAuthorized(idPeer.SPKIFP) {
		t.Fatalf("CRITICAL: paired host FP must NEVER be authorized as a mobile full-control device!")
	}
	if _, err := mgr.VerifyInboundFedHost(idPeer.SPKIFP); err != nil {
		t.Fatalf("expected paired host FP authorized on federation plane, got: %v", err)
	}

	// Verify /clear (markTabCleared) automatically revokes active exposure grant on that session (§5.1).
	const clearPID = uint32(8899)
	const clearCID = "cccc1111-2222-3333-4444-555566667777"
	if _, err := mgr.Store().SetExposure(&FedExposureGrant{
		SessionKey:      "conv:" + clearCID,
		Tier:            FedTierReadOnly,
		CLIProvider:     "agy",
		SessionLifetime: true,
	}); err != nil {
		t.Fatalf("SetExposure: %v", err)
	}
	if mgr.Store().GetActiveExposureForSession("conv:"+clearCID) == nil {
		t.Fatalf("expected active exposure before /clear")
	}

	am := &agyManager{
		bindingsByWT: map[uint32]agyBinding{
			clearPID: {WTPID: clearPID, ConversationID: clearCID, Provider: "agy"},
		},
		lastFreshScanAt: make(map[uint32]time.Time),
		lastInputAt:     make(map[uint32]time.Time),
	}
	am.SetFederation(mgr, nil)
	am.markTabCleared(clearPID)

	if mgr.Store().GetActiveExposureForSession("conv:"+clearCID) != nil {
		t.Fatalf("expected /clear to revoke session exposure automatically")
	}
}

func TestFedHostStatusViewsAndPrincipalNormalization(t *testing.T) {
	relay := newInMemFedRelay(t)
	mgr, _, _ := newTestFedNode(t, relay, "host-princ", nil)

	fp1 := strings.Repeat("a", 64)
	fp2 := strings.Repeat("b", 64)
	if _, err := mgr.Store().UpsertPairedHost(&PairedHost{
		HostFP: fp1, NodeID: "11112222333344445555666677778888", HostLabel: "Kylin Arm",
	}, "kylin"); err != nil {
		t.Fatalf("UpsertPairedHost kylin: %v", err)
	}
	if _, err := mgr.Store().UpsertPairedHost(&PairedHost{
		HostFP: fp2, NodeID: "99990000111122223333444455556666", HostLabel: "Lab Win",
	}, "labwin"); err != nil {
		t.Fatalf("UpsertPairedHost labwin: %v", err)
	}

	// 1. HostStatusViews must expose full 64-hex host_fp and canonical principal_id ("host:<64-hex>").
	views := mgr.HostStatusViews(map[string]bool{"11112222333344445555666677778888": true})
	if len(views) != 2 {
		t.Fatalf("expected 2 host views, got %d", len(views))
	}
	byHandle := map[string]FedHostStatusView{}
	for _, v := range views {
		byHandle[v.Handle] = v
	}
	if byHandle["kylin"].HostFP != fp1 || byHandle["kylin"].PrincipalID != "host:"+fp1 {
		t.Fatalf("kylin host view missing full host_fp/principal_id: %+v", byHandle["kylin"])
	}
	if byHandle["labwin"].HostFP != fp2 || byHandle["labwin"].PrincipalID != "host:"+fp2 {
		t.Fatalf("labwin host view missing full host_fp/principal_id: %+v", byHandle["labwin"])
	}

	// 2. prepareAndValidateExposureGrant normalizes @handle, bare handle, and canonical host:<fp>,
	//    and verifies AllowsPrincipal actually accepts the paired host.
	workDir := t.TempDir()
	g := &FedExposureGrant{
		SessionKey:        "conv:test-princ-1",
		Tier:              FedTierReadOnly,
		CLIProvider:       "codex",
		UnsafeSoftCLI:     true,
		AllowedRoots:      []string{workDir},
		AllowedPrincipals: []string{"@kylin", "labwin", "host:" + fp1},
	}
	if err := prepareAndValidateExposureGrant(mgr.Store(), nil, g); err != nil {
		t.Fatalf("prepareAndValidateExposureGrant valid principals failed: %v", err)
	}
	if len(g.AllowedPrincipals) != 2 || g.AllowedPrincipals[0] != "host:"+fp1 || g.AllowedPrincipals[1] != "host:"+fp2 {
		t.Fatalf("unexpected normalized principals: %+v", g.AllowedPrincipals)
	}
	saved, err := mgr.Store().SetExposure(g)
	if err != nil {
		t.Fatalf("SetExposure: %v", err)
	}
	now := time.Now()
	if !saved.AllowsPrincipal(FedPrincipal{Kind: FedPrincipalOwnedHost, PeerFP: fp1, PrincipalID: "host:" + fp1}, now) {
		t.Fatalf("expected AllowsPrincipal to permit normalized @kylin")
	}
	if saved.AllowsPrincipal(FedPrincipal{Kind: FedPrincipalOwnedHost, PeerFP: strings.Repeat("c", 64), PrincipalID: "host:" + strings.Repeat("c", 64)}, now) {
		t.Fatalf("expected AllowsPrincipal to deny unlisted host")
	}

	// 3. Fail-Closed 400 invalid_principal on unknown/unpaired principal handle.
	badGrant := &FedExposureGrant{
		SessionKey:        "conv:test-princ-bad",
		Tier:              FedTierReadOnly,
		CLIProvider:       "codex",
		UnsafeSoftCLI:     true,
		AllowedRoots:      []string{workDir},
		AllowedPrincipals: []string{"@nonexistent-host"},
	}
	perr := prepareAndValidateExposureGrant(mgr.Store(), nil, badGrant)
	if perr == nil {
		t.Fatalf("expected invalid_principal error for unknown handle")
	}
	fe, ok := perr.(*FedProtoError)
	if !ok || fe.HTTPStatus != http.StatusBadRequest || fe.Code != "invalid_principal" {
		t.Fatalf("expected 400 invalid_principal, got %T: %+v", perr, perr)
	}
}
