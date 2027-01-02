package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"wt-mirror/internal/relaydir"
	"wt-mirror/internal/relayproto"
)

// fakeWebPC simulates an online PC wt-mirror node connected to RelayServer over /v1/pc
// and accepting incoming(purpose:"web") tunnels over /v1/data with TLS 1.3 mTLS + yamux.Server.
type fakeWebPC struct {
	t             *testing.T
	id            *relayproto.Identity
	relayURL      string
	relayHost     string
	token         string
	nowFn         func() time.Time
	ctrlWS        *websocket.Conn
	cancel        context.CancelFunc
	done          chan struct{}
	incomingCount atomic.Int32
	rejectGWCert  atomic.Bool
	allowedGWFP   atomic.Value // string
	handler       http.Handler
}

func startFakeWebPC(t *testing.T, relayURL, relayHost, token string, id *relayproto.Identity, handler http.Handler) *fakeWebPC {
	return startFakeWebPCWithClock(t, relayURL, relayHost, token, id, handler, time.Now)
}

func startFakeWebPCWithClock(t *testing.T, relayURL, relayHost, token string, id *relayproto.Identity, handler http.Handler, nowFn func() time.Time) *fakeWebPC {
	t.Helper()
	if nowFn == nil {
		nowFn = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	ws := registerPCNode(t, ctx, relayURL, token, id, relayHost)
	pc := &fakeWebPC{
		t:         t,
		id:        id,
		relayURL:  relayURL,
		relayHost: relayHost,
		token:     token,
		nowFn:     nowFn,
		ctrlWS:    ws,
		cancel:    cancel,
		done:      make(chan struct{}),
		handler:   handler,
	}
	go pc.loop(ctx)
	return pc
}

func (p *fakeWebPC) close() {
	p.cancel()
	if p.ctrlWS != nil {
		_ = p.ctrlWS.CloseNow()
	}
	<-p.done
}

func (p *fakeWebPC) loop(ctx context.Context) {
	defer close(p.done)
	for {
		_, raw, err := p.ctrlWS.Read(ctx)
		if err != nil {
			return
		}
		var msg relayproto.ControlMsg
		if json.Unmarshal(raw, &msg) != nil {
			continue
		}
		if msg.Type == "incoming" && msg.Purpose == "web" {
			p.incomingCount.Add(1)
			go p.handleIncomingWeb(ctx, msg.SessionID)
		}
	}
}

func (p *fakeWebPC) handleIncomingWeb(ctx context.Context, sessionID string) {
	u, err := url.Parse(p.relayURL)
	if err != nil {
		return
	}
	u.Scheme = "ws"
	u.Path = relayproto.PathData
	u.RawQuery = "session=" + sessionID
	hdr := make(http.Header)
	if err := relayproto.SignEdgeHeaders(hdr, p.token, p.relayHost, http.MethodGet, relayproto.PathData, p.id.NodeID, "session="+sessionID, p.nowFn()); err != nil {
		return
	}
	dataWS, _, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{
		HTTPHeader:      hdr,
		Host:            p.relayHost,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return
	}
	defer dataWS.CloseNow()

	readCtx, readCancel := context.WithTimeout(ctx, 5*time.Second)
	_, raw, err := dataWS.Read(readCtx)
	readCancel()
	if err != nil {
		return
	}
	var ready relayproto.ControlMsg
	if json.Unmarshal(raw, &ready) != nil || ready.Type != "ready" {
		return
	}

	dataWS.SetReadLimit(relayproto.MaxDataReadLimit)
	rawConn := relayproto.NewChunkedConn(websocket.NetConn(ctx, dataWS, websocket.MessageBinary), relayproto.DataWriteChunkSize)

	tlsCfg := &tls.Config{
		MinVersion:             tls.VersionTLS13,
		MaxVersion:             tls.VersionTLS13,
		SessionTicketsDisabled: true,
		Certificates:           []tls.Certificate{p.id.Cert},
		ClientAuth:             tls.RequireAnyClientCert,
		NextProtos:             []string{relayproto.ALPNWeb},
		VerifyConnection: func(cs tls.ConnectionState) error {
			fp, verr := relayproto.VerifyPeerSPKI(cs, relayproto.ALPNWeb, "")
			if verr != nil {
				return verr
			}
			if p.rejectGWCert.Load() {
				return errors.New("web session revoked on PC")
			}
			if want, ok := p.allowedGWFP.Load().(string); ok && want != "" && want != fp {
				return errors.New("unexpected gateway fp")
			}
			return nil
		},
	}
	tlsConn := tls.Server(rawConn, tlsCfg)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = tlsConn.Close()
		return
	}
	defer tlsConn.Close()

	ymSess, err := yamux.Server(tlsConn, relayproto.DefaultYamuxConfig())
	if err != nil {
		return
	}
	defer ymSess.Close()

	srv := &http.Server{Handler: p.handler}
	_ = srv.Serve(ymSess)
}

func mobileSignedPost(t *testing.T, gwURL, webHost, path, token string, body []byte, now time.Time) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, gwURL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = webHost
	req.Header.Set("Content-Type", "application/json")
	if err := relayproto.SignWebGatewayHeaders(req.Header, token, webHost, http.MethodPost, path, body, now); err != nil {
		t.Fatalf("SignWebGatewayHeaders: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return resp
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

type webLoginFixture struct {
	webSID     string
	csrfToken  string
	webSessID  string
	gwFP       string
	loginID    string
	sessionCok *http.Cookie
	csrfCok    *http.Cookie
}

func performFullWebLogin(t *testing.T, gwURL, webHost, mobileToken string, pcID *relayproto.Identity, pcName string, tempMode bool, idleSec int64, now time.Time) webLoginFixture {
	t.Helper()
	origin := "https://" + webHost

	// 1. Browser POST /_web/api/login/init
	initReq, _ := http.NewRequest(http.MethodPost, gwURL+"/_web/api/login/init", nil)
	initReq.Host = webHost
	initReq.Header.Set("Origin", origin)
	initReq.Header.Set("Sec-Fetch-Site", "same-origin")
	initResp, err := http.DefaultClient.Do(initReq)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	defer initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(initResp.Body)
		t.Fatalf("init status=%d body=%s", initResp.StatusCode, string(b))
	}
	bindCok := findCookie(initResp.Cookies(), cookieWebLoginBind)
	if bindCok == nil || !bindCok.HttpOnly || !bindCok.Secure {
		t.Fatalf("missing or insecure login bind cookie: %+v", bindCok)
	}
	var initData struct {
		OK          bool   `json:"ok"`
		LoginID     string `json:"login_id"`
		QRURI       string `json:"qr_uri"`
		ConfirmCode string `json:"confirm_code"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(initResp.Body).Decode(&initData); err != nil {
		t.Fatalf("decode init: %v", err)
	}
	if !initData.OK || !relayproto.IsLowerHex(initData.LoginID, 32) || len(initData.ConfirmCode) != 2 || initData.ExpiresIn <= 0 {
		t.Fatalf("unexpected init payload: %+v", initData)
	}
	// Verify QR URI never leaks confirm_code or login_bind.
	if strings.Contains(initData.QRURI, initData.ConfirmCode) && strings.Contains(initData.QRURI, "confirm") {
		t.Fatalf("qr_uri must not contain confirm_code: %s", initData.QRURI)
	}
	if strings.Contains(initData.QRURI, bindCok.Value) {
		t.Fatalf("qr_uri must not contain login_bind")
	}
	qrParsed, err := url.Parse(initData.QRURI)
	if err != nil {
		t.Fatalf("parse qr_uri: %v", err)
	}
	qrGFP := qrParsed.Query().Get("gfp")

	// 2. Mobile POST /_web/api/login/scan
	scanBody, _ := json.Marshal(map[string]any{"lid": initData.LoginID})
	scanResp := mobileSignedPost(t, gwURL, webHost, "/_web/api/login/scan", mobileToken, scanBody, now)
	defer scanResp.Body.Close()
	if scanResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(scanResp.Body)
		t.Fatalf("scan status=%d body=%s", scanResp.StatusCode, string(b))
	}
	var scanData struct {
		OK             bool     `json:"ok"`
		GWFP           string   `json:"gw_fp"`
		ConfirmChoices []string `json:"confirm_choices"`
		ExpiresAt      int64    `json:"expires_at"`
	}
	if err := json.NewDecoder(scanResp.Body).Decode(&scanData); err != nil {
		t.Fatalf("decode scan: %v", err)
	}
	if !scanData.OK || scanData.GWFP != qrGFP || len(scanData.ConfirmChoices) != 3 || scanData.ExpiresAt <= now.Unix() {
		t.Fatalf("unexpected scan payload: %+v", scanData)
	}
	foundCode := false
	for _, c := range scanData.ConfirmChoices {
		if c == initData.ConfirmCode {
			foundCode = true
		}
	}
	if !foundCode {
		t.Fatalf("confirm_choices %v does not contain true confirm_code %q", scanData.ConfirmChoices, initData.ConfirmCode)
	}

	// 3. PC signs grant receipt + Mobile POST /_web/api/login/approve
	webSessID, _ := relayproto.RandomHex(16)
	expAt := now.Unix() + 7200
	grantSig, err := relayproto.SignWebGrant(pcID.PrivateKey, webHost, pcID.NodeID, pcID.SPKIFP, initData.LoginID, webSessID, scanData.GWFP, expAt)
	if err != nil {
		t.Fatalf("SignWebGrant: %v", err)
	}
	approveBody, _ := json.Marshal(map[string]any{
		"lid":                 initData.LoginID,
		"selected_code":       initData.ConfirmCode,
		"node_id":             pcID.NodeID,
		"pc_fp":               pcID.SPKIFP,
		"pc_name":             pcName,
		"web_session_id":      webSessID,
		"expires_at":          expAt,
		"idle_timeout_sec":    idleSec,
		"session_cookie_only": tempMode,
		"pc_grant_sig":        grantSig,
	})
	appResp := mobileSignedPost(t, gwURL, webHost, "/_web/api/login/approve", mobileToken, approveBody, now)
	defer appResp.Body.Close()
	if appResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(appResp.Body)
		t.Fatalf("approve status=%d body=%s", appResp.StatusCode, string(b))
	}

	// 4. Browser POST /_web/api/login/exchange
	exBody, _ := json.Marshal(map[string]any{"lid": initData.LoginID})
	exReq, _ := http.NewRequest(http.MethodPost, gwURL+"/_web/api/login/exchange", bytes.NewReader(exBody))
	exReq.Host = webHost
	exReq.Header.Set("Origin", origin)
	exReq.Header.Set("Sec-Fetch-Site", "same-origin")
	exReq.Header.Set("Content-Type", "application/json")
	exReq.AddCookie(bindCok)
	exResp, err := http.DefaultClient.Do(exReq)
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	defer exResp.Body.Close()
	if exResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(exResp.Body)
		t.Fatalf("exchange status=%d body=%s", exResp.StatusCode, string(b))
	}
	sidCok := findCookie(exResp.Cookies(), cookieWebSID)
	csrfCok := findCookie(exResp.Cookies(), cookieWebCSRF)
	clearedBind := findCookie(exResp.Cookies(), cookieWebLoginBind)
	if sidCok == nil || csrfCok == nil || clearedBind == nil || clearedBind.MaxAge >= 0 {
		t.Fatalf("unexpected exchange cookies: sid=%v csrf=%v clearedBind=%v", sidCok, csrfCok, clearedBind)
	}
	if tempMode && sidCok.MaxAge != 0 {
		t.Fatalf("temp mode must issue session cookie (MaxAge=0), got %d", sidCok.MaxAge)
	}
	return webLoginFixture{
		webSID:     sidCok.Value,
		csrfToken:  csrfCok.Value,
		webSessID:  webSessID,
		gwFP:       scanData.GWFP,
		loginID:    initData.LoginID,
		sessionCok: sidCok,
		csrfCok:    csrfCok,
	}
}

func TestWebLoginStateMachineAndRedTeamDefenses(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef"
	relayHost := "relay.example.com"
	webHost := "app.ifly.qzz.io"

	// Prepare Mode 2 issuer keys for two distinct accounts (User A & User B).
	issPub, issPriv, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now().UTC()
	issueUser := func(sub, tier string) string {
		jti, _ := relayproto.RandomHex(8)
		maxHosts := 0
		if tier == relayproto.TierFree {
			maxHosts = 3
		}
		tok, _, err := relayproto.IssuePassport(issPriv, relayproto.PassportPayload{
			V: 1, Kid: "k1", JTI: jti, Sub: sub, Tier: tier, Scope: relayproto.ScopeFull,
			MaxHosts: maxHosts, IAT: now.Unix() - 10, EXP: now.Unix() + 3600,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	tokUserA := issueUser("gh:1001", relayproto.TierFree)
	tokUserB := issueUser("gh:2002", relayproto.TierFree)

	srv := NewRelayServer(ServerConfig{
		PublicHost:    relayHost,
		WebPublicHost: webHost,
		Tokens:        []string{token},
		IssuerPubKeys: map[string]ed25519.PublicKey{"k1": issPub},
		NowFn:         func() time.Time { return now },
	})
	defer srv.FlushState()
	relayTS := httptest.NewServer(srv)
	defer relayTS.Close()
	gwTS := httptest.NewServer(srv.WebGateway())
	defer gwTS.Close()

	pcID, _ := relayproto.GenerateIdentity("office-pc")
	pc := startFakeWebPC(t, relayTS.URL, relayHost, tokUserA, pcID, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer pc.close()

	// 1. Login HTML page renders zero-CDN self-contained UI with anti-flicker script & CSP.
	pageReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/_web/login", nil)
	pageReq.Host = webHost
	pageResp, err := http.DefaultClient.Do(pageReq)
	if err != nil {
		t.Fatal(err)
	}
	pageBytes, _ := io.ReadAll(pageResp.Body)
	pageResp.Body.Close()
	if pageResp.StatusCode != http.StatusOK || !strings.Contains(string(pageBytes), "localStorage.getItem('ifly_theme')") {
		t.Fatalf("unexpected /_web/login response status=%d", pageResp.StatusCode)
	}
	if csp := pageResp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
		t.Fatalf("expected strict CSP on /_web/login, got %q", csp)
	}

	// Helper to init a login session from distinct IPs to avoid hitting 5/min during sub-tests.
	initFromIP := func(ip string) (lid, trueCode, bindVal, gfp string) {
		req, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/_web/api/login/init", nil)
		req.Host = webHost
		req.Header.Set("Origin", "https://"+webHost)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.RemoteAddr = ip + ":12345"
		rec := httptest.NewRecorder()
		srv.WebGateway().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("initFromIP(%s) status=%d body=%s", ip, rec.Code, rec.Body.String())
		}
		var d struct {
			LoginID     string `json:"login_id"`
			QRURI       string `json:"qr_uri"`
			ConfirmCode string `json:"confirm_code"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &d)
		u, _ := url.Parse(d.QRURI)
		c := findCookie(rec.Result().Cookies(), cookieWebLoginBind)
		return d.LoginID, d.ConfirmCode, c.Value, u.Query().Get("gfp")
	}

	// 2. Red-team: Step-skip (pending -> /approve without /scan) MUST be rejected with 409.
	lid1, code1, _, gfp1 := initFromIP("198.51.100.1")
	wsid1, _ := relayproto.RandomHex(16)
	exp1 := now.Unix() + 3600
	sig1, _ := relayproto.SignWebGrant(pcID.PrivateKey, webHost, pcID.NodeID, pcID.SPKIFP, lid1, wsid1, gfp1, exp1)
	skipBody, _ := json.Marshal(map[string]any{
		"lid": lid1, "selected_code": code1, "node_id": pcID.NodeID, "pc_fp": pcID.SPKIFP,
		"pc_name": "PC", "web_session_id": wsid1, "expires_at": exp1, "pc_grant_sig": sig1,
	})
	respSkip := mobileSignedPost(t, gwTS.URL, webHost, "/_web/api/login/approve", tokUserA, skipBody, now)
	respSkip.Body.Close()
	if respSkip.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on step-skip approve, got %d", respSkip.StatusCode)
	}

	// 3. Red-team: Body tampering on Mode 1 (iflyterm-web-hmac-v1) & Mode 2 (AuthV1) MUST be rejected 401.
	for _, tok := range []string{token, tokUserA} {
		origBody := []byte(`{"lid":"` + lid1 + `"}`)
		tamperedBody := []byte(`{"lid":"00000000000000000000000000000000"}`)
		req, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/_web/api/login/scan", bytes.NewReader(tamperedBody))
		req.Host = webHost
		_ = relayproto.SignWebGatewayHeaders(req.Header, tok, webHost, http.MethodPost, "/_web/api/login/scan", origBody, now)
		rTamp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		rTamp.Body.Close()
		if rTamp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 on tampered body, got %d", rTamp.StatusCode)
		}
	}

	// 4. Red-team: Cross-account interference — User A scans, User B tries to approve/reject -> 403.
	scanBody1, _ := json.Marshal(map[string]any{"lid": lid1})
	rScan1 := mobileSignedPost(t, gwTS.URL, webHost, "/_web/api/login/scan", tokUserA, scanBody1, now)
	rScan1.Body.Close()
	if rScan1.StatusCode != http.StatusOK {
		t.Fatalf("scan1 status=%d", rScan1.StatusCode)
	}
	rCrossApp := mobileSignedPost(t, gwTS.URL, webHost, "/_web/api/login/approve", tokUserB, skipBody, now)
	rCrossApp.Body.Close()
	if rCrossApp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when different user approves scanned lid, got %d", rCrossApp.StatusCode)
	}
	rCrossRej := mobileSignedPost(t, gwTS.URL, webHost, "/_web/api/login/reject", tokUserB, scanBody1, now)
	rCrossRej.Body.Close()
	if rCrossRej.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when different user rejects scanned lid, got %d", rCrossRej.StatusCode)
	}

	// 5. Red-team: Wrong confirm code ONCE immediately deletes login_id (subsequent valid code gets 404).
	wrongCode := "99"
	if wrongCode == code1 {
		wrongCode = "88"
	}
	wrongBody, _ := json.Marshal(map[string]any{
		"lid": lid1, "selected_code": wrongCode, "node_id": pcID.NodeID, "pc_fp": pcID.SPKIFP,
		"pc_name": "PC", "web_session_id": wsid1, "expires_at": exp1, "pc_grant_sig": sig1,
	})
	rWrong := mobileSignedPost(t, gwTS.URL, webHost, "/_web/api/login/approve", tokUserA, wrongBody, now)
	rWrong.Body.Close()
	if rWrong.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on wrong confirm code, got %d", rWrong.StatusCode)
	}
	// Now retry with the TRUE code -> login_id must already be deleted (404)!
	rRetry := mobileSignedPost(t, gwTS.URL, webHost, "/_web/api/login/approve", tokUserA, skipBody, now)
	rRetry.Body.Close()
	if rRetry.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after single wrong confirm code invalidated lid, got %d", rRetry.StatusCode)
	}

	// 6. Red-team: expectedPCFP mismatch & wrong gateway_host in pc_grant_sig MUST be rejected 403.
	lid2, code2, _, gfp2 := initFromIP("198.51.100.2")
	sb2, _ := json.Marshal(map[string]any{"lid": lid2})
	rS2 := mobileSignedPost(t, gwTS.URL, webHost, "/_web/api/login/scan", tokUserA, sb2, now)
	rS2.Body.Close()
	fakeFP := strings.Repeat("a", 64)
	wsid2, _ := relayproto.RandomHex(16)
	badFPSig, _ := relayproto.SignWebGrant(pcID.PrivateKey, webHost, pcID.NodeID, fakeFP, lid2, wsid2, gfp2, exp1)
	badFPBody, _ := json.Marshal(map[string]any{
		"lid": lid2, "selected_code": code2, "node_id": pcID.NodeID, "pc_fp": fakeFP,
		"pc_name": "PC", "web_session_id": wsid2, "expires_at": exp1, "pc_grant_sig": badFPSig,
	})
	rBadFP := mobileSignedPost(t, gwTS.URL, webHost, "/_web/api/login/approve", tokUserA, badFPBody, now)
	rBadFP.Body.Close()
	if rBadFP.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on expectedPCFP mismatch, got %d", rBadFP.StatusCode)
	}
	// Wrong gateway_host in PC grant signature (server always binds to s.cfg.WebPublicHost)
	badHostSig, _ := relayproto.SignWebGrant(pcID.PrivateKey, "evil.example.com", pcID.NodeID, pcID.SPKIFP, lid2, wsid2, gfp2, exp1)
	badHostBody, _ := json.Marshal(map[string]any{
		"lid": lid2, "selected_code": code2, "node_id": pcID.NodeID, "pc_fp": pcID.SPKIFP,
		"pc_name": "PC", "web_session_id": wsid2, "expires_at": exp1, "pc_grant_sig": badHostSig,
	})
	rBadHost := mobileSignedPost(t, gwTS.URL, webHost, "/_web/api/login/approve", tokUserA, badHostBody, now)
	rBadHost.Body.Close()
	if rBadHost.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on gateway_host mismatch in pc_grant_sig, got %d", rBadHost.StatusCode)
	}
	// expires_at > now + 7d + 300s rejected 400
	tooLongExp := now.Unix() + 8*86400
	tooLongSig, _ := relayproto.SignWebGrant(pcID.PrivateKey, webHost, pcID.NodeID, pcID.SPKIFP, lid2, wsid2, gfp2, tooLongExp)
	tooLongBody, _ := json.Marshal(map[string]any{
		"lid": lid2, "selected_code": code2, "node_id": pcID.NodeID, "pc_fp": pcID.SPKIFP,
		"pc_name": "PC", "web_session_id": wsid2, "expires_at": tooLongExp, "pc_grant_sig": tooLongSig,
	})
	rTooLong := mobileSignedPost(t, gwTS.URL, webHost, "/_web/api/login/approve", tokUserA, tooLongBody, now)
	rTooLong.Body.Close()
	if rTooLong.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on expires_at > 7d, got %d", rTooLong.StatusCode)
	}

	// 7. Red-team: /init per-IP concurrent pending cap (4) AND per-IP rate limit (5/min -> 6th gets 429).
	var rateTestLIDs []string
	for i := 0; i < 4; i++ {
		lid, _, _, _ := initFromIP("198.51.100.99")
		rateTestLIDs = append(rateTestLIDs, lid)
	}
	// 5th concurrent unfinished pending login from same IP hits MaxPendingLoginsPerIP (4).
	reqPending5, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/_web/api/login/init", nil)
	reqPending5.Host = webHost
	reqPending5.Header.Set("Origin", "https://"+webHost)
	reqPending5.Header.Set("Sec-Fetch-Site", "same-origin")
	reqPending5.RemoteAddr = "198.51.100.99:22221"
	recPending5 := httptest.NewRecorder()
	srv.WebGateway().ServeHTTP(recPending5, reqPending5)
	if recPending5.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 5th concurrent pending /init for same IP, got %d", recPending5.Code)
	}
	// Free 1 pending slot (simulating completion/expiry), then 5th init within 1 min succeeds, 6th hits 5/min rate limit.
	srv.WebGateway().loginMu.Lock()
	delete(srv.WebGateway().pendingLogins, rateTestLIDs[0])
	srv.WebGateway().loginMu.Unlock()
	// Note: recPending5 consumed the 5th per-minute rate slot before hitting pending cap, so the next call hits 5/min rate limit.
	req6, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/_web/api/login/init", nil)
	req6.Host = webHost
	req6.Header.Set("Origin", "https://"+webHost)
	req6.Header.Set("Sec-Fetch-Site", "same-origin")
	req6.RemoteAddr = "198.51.100.99:22222"
	rec6 := httptest.NewRecorder()
	srv.WebGateway().ServeHTTP(rec6, req6)
	if rec6.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 6th /init within 1 min, got %d", rec6.Code)
	}

	// 8. Full happy path + C2 /_web/api/session contract + exchange one-time replay prevention.
	fix := performFullWebLogin(t, gwTS.URL, webHost, tokUserA, pcID, "办公室-Win", true, 1800, now)
	sessReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/_web/api/session", nil)
	sessReq.Host = webHost
	sessReq.AddCookie(fix.sessionCok)
	sessResp, err := http.DefaultClient.Do(sessReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sessResp.Body.Close()
	var sessInfo map[string]any
	_ = json.NewDecoder(sessResp.Body).Decode(&sessInfo)
	if sessResp.StatusCode != http.StatusOK ||
		sessInfo["ok"] != true ||
		sessInfo["pc_name"] != "办公室-Win" ||
		sessInfo["mode"] != "temp" ||
		sessInfo["gateway_host"] != webHost ||
		sessInfo["web_session_id"] != fix.webSessID {
		t.Fatalf("unexpected /_web/api/session C2 payload: status=%d data=%+v", sessResp.StatusCode, sessInfo)
	}

	// Replay /exchange with same lid must fail (already atomically deleted).
	exReplayBody, _ := json.Marshal(map[string]any{"lid": fix.loginID})
	exReplayReq, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/_web/api/login/exchange", bytes.NewReader(exReplayBody))
	exReplayReq.Host = webHost
	exReplayReq.Header.Set("Origin", "https://"+webHost)
	exReplayReq.Header.Set("Sec-Fetch-Site", "same-origin")
	exReplayReq.AddCookie(&http.Cookie{Name: cookieWebLoginBind, Value: strings.Repeat("1", 64)})
	exReplayResp, _ := http.DefaultClient.Do(exReplayReq)
	exReplayResp.Body.Close()
	if exReplayResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on replayed /exchange, got %d", exReplayResp.StatusCode)
	}
}

func TestWebProxyDenylistCSRFHeadersSSEUploadAndWS(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef"
	relayHost := "relay.example.com"
	webHost := "app.ifly.qzz.io"
	origin := "https://" + webHost
	now := time.Now().UTC()

	srv := NewRelayServer(ServerConfig{
		PublicHost:    relayHost,
		WebPublicHost: webHost,
		Tokens:        []string{token},
		NowFn:         func() time.Time { return now },
	})
	defer srv.FlushState()
	relayTS := httptest.NewServer(srv)
	defer relayTS.Close()
	gwTS := httptest.NewServer(srv.WebGateway())
	defer gwTS.Close()

	var capturedWSExt atomic.Value
	var capturedCookie atomic.Value
	var capturedCSRF atomic.Value
	var capturedHost atomic.Value

	pcMux := http.NewServeMux()
	pcMux.HandleFunc("/api/echo", func(w http.ResponseWriter, r *http.Request) {
		capturedCookie.Store(r.Header.Get("Cookie"))
		capturedCSRF.Store(r.Header.Get(headerWebCSRF))
		capturedHost.Store(r.Host)
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Set-Cookie", "upstream_secret=should_be_stripped")
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(body)
	})
	pcMux.HandleFunc("/api/agy/file", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write([]byte("secret-file"))
	})
	pcMux.HandleFunc("/api/sessions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	})
	pcMux.HandleFunc("/assets/web/app.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(`console.log("ok");`))
	})
	pcMux.HandleFunc("/api/agy/btw", func(w http.ResponseWriter, r *http.Request) {
		fl, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 1; i <= 2; i++ {
			_, _ = fmt.Fprintf(w, "data: chunk-%d\n\n", i)
			if fl != nil {
				fl.Flush()
			}
		}
	})
	pcMux.HandleFunc("/api/agy/upload", func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		_, _ = fmt.Fprintf(w, "uploaded=%d", n)
	})
	pcMux.HandleFunc("/ws/agy/chat", func(w http.ResponseWriter, r *http.Request) {
		capturedWSExt.Store(r.Header.Get("Sec-WebSocket-Extensions"))
		capturedHost.Store(r.Host)
		if r.Header.Get("Cookie") != "" {
			http.Error(w, "cookie leaked", http.StatusBadRequest)
			return
		}
		// Minimal RFC 6455 handshake + single echo frame (mimics PC hand-written ws.go).
		key := r.Header.Get("Sec-WebSocket-Key")
		h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		accept := base64.StdEncoding.EncodeToString(h[:])
		rc := http.NewResponseController(w)
		conn, rw, err := rc.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\nSet-Cookie: bad=1\r\n\r\n")
		_ = rw.Flush()
		// Echo one masked text frame back as unmasked text frame.
		hdr := make([]byte, 2)
		if _, err := io.ReadFull(rw, hdr); err != nil {
			return
		}
		ln := int(hdr[1] & 0x7F)
		mask := make([]byte, 4)
		_, _ = io.ReadFull(rw, mask)
		payload := make([]byte, ln)
		_, _ = io.ReadFull(rw, payload)
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
		respFrame := append([]byte{0x81, byte(len(payload))}, payload...)
		_, _ = conn.Write(respFrame)
	})

	pcID, _ := relayproto.GenerateIdentity("pc-proxy")
	pc := startFakeWebPC(t, relayTS.URL, relayHost, token, pcID, pcMux)
	defer pc.close()

	fix := performFullWebLogin(t, gwTS.URL, webHost, token, pcID, "Dev-PC", true, 1800, now)

	// 1. Complete §4.4 edge 404 denylist verification (even with valid cookie + CSRF).
	blockedRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/_iflyterm/web-session/grant"},
		{http.MethodGet, "/_iflyterm/p2p/signal"},
		{http.MethodPost, "/api/agy/hook"},
		{http.MethodGet, "/api/agy/internal/state"},
		{http.MethodGet, "/api/agy/auto-retry/config"},
		{http.MethodPost, "/api/agy/auto-retry/config"},
		{http.MethodGet, "/api/fs/complete"},
		{http.MethodGet, "/api/local/read"},
		{http.MethodPost, "/api/fed/hosts/alias"},
		{http.MethodPost, "/api/fed/hosts/revoke"},
		{http.MethodPost, "/api/fed/lockdown"},
		{http.MethodPost, "/api/fed/send"},
		{http.MethodPost, "/api/fed/turns/t123/takeover"},
		{http.MethodPost, "/api/fed/reqs/r123/cancel"},
		{http.MethodPost, "/api/fed/exposures"},
		{http.MethodDelete, "/api/fed/exposures/e1"},
		{http.MethodGet, "/api/voice/config/all"},
		{http.MethodGet, "/api/voice/habits"},
		{http.MethodGet, "/api/voice/profile"},
		{http.MethodGet, "/api/voice/rules"},
		{http.MethodPost, "/api/voice/rules"},
		{http.MethodPatch, "/api/voice/rules/behavior"},
		{http.MethodPost, "/api/voice/rules/confirm"},
		{http.MethodDelete, "/api/voice/rules/pr_12345678"},
		{http.MethodGet, "/api/voice/agent-profiles"},
		{http.MethodPost, "/api/voice/import-agent"},
		{http.MethodPost, "/api/voice/import-pi"},
		{http.MethodGet, "/api/voice/memory/export"},
		{http.MethodPost, "/api/voice/memory/import"},
		{http.MethodGet, "/api/diag/voice-perf/latest"},
		{http.MethodPost, "/api/astudio/launch"},
		{http.MethodPost, "/api/astudio/auth/bearer"},
		{http.MethodPost, "/api/astudio/select-device"},
		{http.MethodPost, "/api/astudio/logout"},
		{http.MethodPost, "/api/server/upgrade"},
		{http.MethodPost, "/api/server/update-channel"},
		{http.MethodPost, "/api/sessions/open-terminal"},
		{http.MethodGet, "/api/agy/../local/secret"},
	}
	for _, tc := range blockedRoutes {
		req, _ := http.NewRequest(tc.method, gwTS.URL+tc.path, nil)
		req.Host = webHost
		req.Header.Set("Origin", origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set(headerWebCSRF, fix.csrfToken)
		req.AddCookie(fix.sessionCok)
		rec := httptest.NewRecorder()
		srv.WebGateway().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("blocked route %s %s returned %d, want 404", tc.method, tc.path, rec.Code)
		}
	}

	// 2. CSRF & Origin enforcement on write requests.
	badCSRFReq, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/api/echo", strings.NewReader("hi"))
	badCSRFReq.Host = webHost
	badCSRFReq.Header.Set("Origin", origin)
	badCSRFReq.Header.Set("Sec-Fetch-Site", "same-origin")
	badCSRFReq.Header.Set(headerWebCSRF, strings.Repeat("0", 64))
	badCSRFReq.AddCookie(fix.sessionCok)
	rBadCSRF, _ := http.DefaultClient.Do(badCSRFReq)
	rBadCSRF.Body.Close()
	if rBadCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on wrong CSRF, got %d", rBadCSRF.StatusCode)
	}

	// 3. Valid POST strips Cookie & CSRF upstream, keeps Host == WebPublicHost, strips upstream Set-Cookie.
	okPost, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/api/echo", strings.NewReader("hello-pc"))
	okPost.Host = webHost
	okPost.Header.Set("Origin", origin)
	okPost.Header.Set("Sec-Fetch-Site", "same-origin")
	okPost.Header.Set(headerWebCSRF, fix.csrfToken)
	okPost.AddCookie(fix.sessionCok)
	rOK, err := http.DefaultClient.Do(okPost)
	if err != nil {
		t.Fatal(err)
	}
	echoBody, _ := io.ReadAll(rOK.Body)
	rOK.Body.Close()
	if rOK.StatusCode != http.StatusOK || string(echoBody) != "hello-pc" {
		t.Fatalf("unexpected echo response: status=%d body=%q", rOK.StatusCode, string(echoBody))
	}
	if capturedCookie.Load() != "" || capturedCSRF.Load() != "" {
		t.Fatalf("gateway leaked Cookie=%q or CSRF=%q to PC", capturedCookie.Load(), capturedCSRF.Load())
	}
	if capturedHost.Load() != webHost {
		t.Fatalf("expected upstream Host=%q, got %q", webHost, capturedHost.Load())
	}
	if len(rOK.Header.Values("Set-Cookie")) != 0 {
		t.Fatalf("gateway must strip upstream Set-Cookie, got %v", rOK.Header.Values("Set-Cookie"))
	}

	// 4. /api/agy/file AND all other /api/* routes overwrite Cache-Control: private, no-store,
	//    while static /assets/web/* preserves upstream Cache-Control untouched.
	for _, apiPath := range []string{"/api/agy/file", "/api/sessions"} {
		apiReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+apiPath, nil)
		apiReq.Host = webHost
		apiReq.AddCookie(fix.sessionCok)
		rAPI, err := http.DefaultClient.Do(apiReq)
		if err != nil {
			t.Fatalf("GET %s failed: %v", apiPath, err)
		}
		rAPI.Body.Close()
		vals := rAPI.Header.Values("Cache-Control")
		if len(vals) != 1 || vals[0] != "private, no-store" {
			t.Fatalf("%s expected single Cache-Control 'private, no-store', got %v", apiPath, vals)
		}
	}
	staticReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/assets/web/app.js", nil)
	staticReq.Host = webHost
	staticReq.AddCookie(fix.sessionCok)
	rStatic, err := http.DefaultClient.Do(staticReq)
	if err != nil {
		t.Fatalf("GET /assets/web/app.js failed: %v", err)
	}
	rStatic.Body.Close()
	if got := rStatic.Header.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("static asset must preserve upstream Cache-Control 'no-cache', got %q", got)
	}

	// 5. /api/agy/btw streaming SSE.
	sseReq, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/api/agy/btw", strings.NewReader("{}"))
	sseReq.Host = webHost
	sseReq.Header.Set("Origin", origin)
	sseReq.Header.Set("Sec-Fetch-Site", "same-origin")
	sseReq.Header.Set(headerWebCSRF, fix.csrfToken)
	sseReq.AddCookie(fix.sessionCok)
	rSSE, _ := http.DefaultClient.Do(sseReq)
	sseData, _ := io.ReadAll(rSSE.Body)
	rSSE.Body.Close()
	if rSSE.StatusCode != http.StatusOK || !strings.Contains(string(sseData), "chunk-2") {
		t.Fatalf("unexpected SSE response: %d %q", rSSE.StatusCode, string(sseData))
	}

	// 6. /api/agy/upload > 16 MiB rejected with 413.
	bigPayload := bytes.NewReader(make([]byte, maxWebUploadBodyBytes+1024))
	upReq, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/api/agy/upload", bigPayload)
	upReq.Host = webHost
	upReq.Header.Set("Origin", origin)
	upReq.Header.Set("Sec-Fetch-Site", "same-origin")
	upReq.Header.Set(headerWebCSRF, fix.csrfToken)
	upReq.AddCookie(fix.sessionCok)
	rUp, _ := http.DefaultClient.Do(upReq)
	rUp.Body.Close()
	if rUp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >16MiB upload, got %d", rUp.StatusCode)
	}

	// 7. WebSocket /ws/agy/chat strips Sec-WebSocket-Extensions & proxies frames bidirectionally.
	gwAddr := strings.TrimPrefix(gwTS.URL, "http://")
	rawTCP, err := net.DialTimeout("tcp", gwAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial gw tcp: %v", err)
	}
	defer rawTCP.Close()
	wsUpgrade := "GET /ws/agy/chat HTTP/1.1\r\n" +
		"Host: " + webHost + "\r\n" +
		"Origin: " + origin + "\r\n" +
		"Sec-Fetch-Site: same-origin\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Extensions: permessage-deflate; client_max_window_bits\r\n" +
		"Cookie: " + cookieWebSID + "=" + fix.webSID + "\r\n\r\n"
	if _, err := rawTCP.Write([]byte(wsUpgrade)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(rawTCP)
	wsResp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("read ws 101: %v", err)
	}
	if wsResp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101 Switching Protocols, got %d", wsResp.StatusCode)
	}
	if wsResp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("WS response must not forward Set-Cookie")
	}
	if ext, _ := capturedWSExt.Load().(string); ext != "" {
		t.Fatalf("gateway MUST strip Sec-WebSocket-Extensions before PC, got %q", ext)
	}
	// Send a masked client text frame "ping-ws" and verify echo.
	msg := []byte("ping-ws")
	mask := []byte{0x12, 0x34, 0x56, 0x78}
	frame := []byte{0x81, byte(0x80 | len(msg))}
	frame = append(frame, mask...)
	for i, b := range msg {
		frame = append(frame, b^mask[i%4])
	}
	_, _ = rawTCP.Write(frame)
	_ = rawTCP.SetReadDeadline(time.Now().Add(3 * time.Second))
	respHdr := make([]byte, 2)
	if _, err := io.ReadFull(br, respHdr); err != nil {
		t.Fatalf("read echoed ws frame hdr: %v", err)
	}
	echoWS := make([]byte, int(respHdr[1]&0x7F))
	if _, err := io.ReadFull(br, echoWS); err != nil {
		t.Fatalf("read echoed ws frame payload: %v", err)
	}
	if string(echoWS) != "ping-ws" {
		t.Fatalf("expected echoed WS text 'ping-ws', got %q", string(echoWS))
	}
}

func TestSingleflightReconnectIdleReclaimAnd503vs401(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef"
	relayHost := "relay.example.com"
	webHost := "app.ifly.qzz.io"
	origin := "https://" + webHost

	srv := NewRelayServer(ServerConfig{
		PublicHost:           relayHost,
		WebPublicHost:        webHost,
		Tokens:               []string{token},
		MaxPendingPerNode:    4,
		WebTunnelIdleTimeout: 150 * time.Millisecond,
	})
	defer srv.FlushState()
	relayTS := httptest.NewServer(srv)
	defer relayTS.Close()
	gwTS := httptest.NewServer(srv.WebGateway())
	defer gwTS.Close()

	echoHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, _ = w.Write(b)
	})
	pcID, _ := relayproto.GenerateIdentity("pc-sf")
	pc := startFakeWebPC(t, relayTS.URL, relayHost, token, pcID, echoHandler)
	defer func() {
		if pc != nil {
			pc.close()
		}
	}()

	fix := performFullWebLogin(t, gwTS.URL, webHost, token, pcID, "SF-PC", true, 1800, time.Now())

	// 1. Concurrent burst of 10 POST requests -> singleflight MUST trigger ONLY 1 incoming tunnel
	// and preserve every POST body intact.
	runBurst := func(n int) {
		var wg sync.WaitGroup
		errs := make(chan error, n)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				payload := fmt.Sprintf("post-body-%02d", idx)
				req, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/api/echo", strings.NewReader(payload))
				req.Host = webHost
				req.Header.Set("Origin", origin)
				req.Header.Set("Sec-Fetch-Site", "same-origin")
				req.Header.Set(headerWebCSRF, fix.csrfToken)
				req.AddCookie(fix.sessionCok)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					errs <- err
					return
				}
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK || string(b) != payload {
					errs <- fmt.Errorf("req %d: status=%d body=%q want=%q", idx, resp.StatusCode, string(b), payload)
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
	}

	runBurst(10)
	if got := pc.incomingCount.Load(); got != 1 {
		t.Fatalf("singleflight failed: expected exactly 1 incoming dial for 10 concurrent POSTs, got %d", got)
	}

	// 2. Wait past WebTunnelIdleTimeout (150ms) -> tunnel closes to free Relay slot while session survives.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, _, active := srv.Stats()
		if active == 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if _, _, active := srv.Stats(); active != 0 {
		t.Fatalf("expected idle tunnel to close and free Relay slot, got active=%d", active)
	}

	// Lazy reconnect under another concurrent POST burst -> exactly 1 additional incoming dial, zero lost bodies!
	runBurst(8)
	if got := pc.incomingCount.Load(); got != 2 {
		t.Fatalf("lazy reconnect singleflight failed: expected 2 total incoming dials, got %d", got)
	}

	// 3. PC goes offline -> 503 MUST preserve Cookie & WebGatewaySession.
	pc.close()
	pc = nil
	time.Sleep(100 * time.Millisecond)
	offReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/api/echo", nil)
	offReq.Host = webHost
	offReq.AddCookie(fix.sessionCok)
	offResp, err := http.DefaultClient.Do(offReq)
	if err != nil {
		t.Fatal(err)
	}
	offResp.Body.Close()
	if offResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when PC offline, got %d", offResp.StatusCode)
	}
	if offResp.Header.Get("Clear-Site-Data") != "" || len(offResp.Cookies()) != 0 {
		t.Fatalf("503 offline MUST preserve browser cookies and NOT send Clear-Site-Data")
	}

	// 4. PC reconnects but rejects the gateway client cert in TLS VerifyConnection ->
	// MUST destroy session, return 401, clear cookies, and send Clear-Site-Data!
	pc = startFakeWebPC(t, relayTS.URL, relayHost, token, pcID, echoHandler)
	pc.rejectGWCert.Store(true)
	rejReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/api/echo", nil)
	rejReq.Host = webHost
	rejReq.AddCookie(fix.sessionCok)
	rejResp, err := http.DefaultClient.Do(rejReq)
	if err != nil {
		t.Fatal(err)
	}
	rejResp.Body.Close()
	if rejResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on PC TLS cert rejection, got %d", rejResp.StatusCode)
	}
	if got := rejResp.Header.Get("Clear-Site-Data"); got != clearSiteDataHeaderValue {
		t.Fatalf("expected Clear-Site-Data %q on 401, got %q", clearSiteDataHeaderValue, got)
	}
	clearedSID := findCookie(rejResp.Cookies(), cookieWebSID)
	clearedCSRF := findCookie(rejResp.Cookies(), cookieWebCSRF)
	if clearedSID == nil || clearedSID.MaxAge >= 0 || clearedCSRF == nil || clearedCSRF.MaxAge >= 0 {
		t.Fatalf("expected 401 to clear both web cookies, got sid=%v csrf=%v", clearedSID, clearedCSRF)
	}
	// Session must be permanently removed from gateway RAM.
	srv.stateMu.Lock()
	remSessions := len(srv.webSessions)
	srv.stateMu.Unlock()
	if remSessions != 0 {
		t.Fatalf("expected session destroyed after TLS rejection, got %d", remSessions)
	}
}

func TestRevocationCascadeAndBackgroundPollDoesNotExtendIdle(t *testing.T) {
	relayHost := "relay.example.com"
	webHost := "app.ifly.qzz.io"

	issPub, issPriv, _ := ed25519.GenerateKey(rand.Reader)
	revPub, revPriv, _ := ed25519.GenerateKey(rand.Reader)

	var clockMu sync.Mutex
	curTime := time.Now().UTC().Truncate(time.Second)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	jtiPC, _ := relayproto.RandomHex(8)
	jtiMob, _ := relayproto.RandomHex(8)
	tokPC, _, _ := relayproto.IssuePassport(issPriv, relayproto.PassportPayload{
		V: 1, Kid: "k1", JTI: jtiPC, Sub: "gh:9001", Tier: relayproto.TierFree, Scope: relayproto.ScopeFull,
		MaxHosts: 3, IAT: nowFn().Unix() - 10, EXP: nowFn().Unix() + 7200,
	}, nil)
	tokMob, _, _ := relayproto.IssuePassport(issPriv, relayproto.PassportPayload{
		V: 1, Kid: "k1", JTI: jtiMob, Sub: "gh:9001", Tier: relayproto.TierFree, Scope: relayproto.ScopeFull,
		MaxHosts: 3, IAT: nowFn().Unix() - 10, EXP: nowFn().Unix() + 7200,
	}, nil)

	srv := NewRelayServer(ServerConfig{
		PublicHost:        relayHost,
		WebPublicHost:     webHost,
		IssuerPubKeys:     map[string]ed25519.PublicKey{"k1": issPub},
		RevocationPubKeys: map[string]ed25519.PublicKey{"r1": revPub},
		NowFn:             nowFn,
	})
	defer srv.FlushState()
	relayTS := httptest.NewServer(srv)
	defer relayTS.Close()
	gwTS := httptest.NewServer(srv.WebGateway())
	defer gwTS.Close()

	pcID, _ := relayproto.GenerateIdentity("pc-rev")
	pc := startFakeWebPCWithClock(t, relayTS.URL, relayHost, tokPC, pcID, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}), nowFn)
	defer pc.close()

	// Part A: Background polling & WS Ping/Pong MUST NOT extend lastUserActivityAt.
	fix1 := performFullWebLogin(t, gwTS.URL, webHost, tokMob, pcID, "Idle-PC", true, 60, nowFn())
	srv.stateMu.Lock()
	ws1 := srv.webSessions[fix1.webSID]
	srv.stateMu.Unlock()
	initialActivity := ws1.lastUserActivity()

	advance(40 * time.Second)
	pollPaths := []string{
		"/api/sessions",
		"/api/agy/conversations?tabs_only=1",
		"/api/agy/auth/pending",
		"/_web/api/session",
	}
	for _, pp := range pollPaths {
		req, _ := http.NewRequest(http.MethodGet, gwTS.URL+pp, nil)
		req.Host = webHost
		req.AddCookie(fix1.sessionCok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("poll %s status=%d", pp, resp.StatusCode)
		}
	}
	// Verify WS Ping (0x9) & Pong (0xA) do not touch activity, while Text (0x1) does.
	snifferTouched := 0
	sniffer := wsFrameActivitySniffer{onUserData: func() { snifferTouched++ }}
	// Masked Ping frame (opcode 0x9, len 2)
	sniffer.feed([]byte{0x89, 0x82, 1, 2, 3, 4, 0xAA, 0xBB})
	// Masked Pong frame (opcode 0xA, len 0)
	sniffer.feed([]byte{0x8A, 0x80, 1, 2, 3, 4})
	if snifferTouched != 0 {
		t.Fatalf("WS Ping/Pong MUST NOT trigger user activity, got %d", snifferTouched)
	}
	// Masked Text frame (opcode 0x1, len 3)
	sniffer.feed([]byte{0x81, 0x83, 1, 2, 3, 4, 'a', 'b', 'c'})
	if snifferTouched != 1 {
		t.Fatalf("WS Text frame MUST trigger user activity, got %d", snifferTouched)
	}

	if !ws1.lastUserActivity().Equal(initialActivity) {
		t.Fatalf("background polling extended lastUserActivityAt! before=%v after=%v", initialActivity, ws1.lastUserActivity())
	}

	// Advance another 25s (total 65s > 60s idle_timeout_sec) -> session MUST expire with 401 + Clear-Site-Data.
	advance(25 * time.Second)
	expReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/api/agy/conversations", nil)
	expReq.Host = webHost
	expReq.AddCookie(fix1.sessionCok)
	expResp, _ := http.DefaultClient.Do(expReq)
	expResp.Body.Close()
	if expResp.StatusCode != http.StatusUnauthorized || expResp.Header.Get("Clear-Site-Data") != clearSiteDataHeaderValue {
		t.Fatalf("expected 401 + Clear-Site-Data after idle timeout, got %d csd=%q", expResp.StatusCode, expResp.Header.Get("Clear-Site-Data"))
	}

	// Part B: Real user request refreshes lastUserActivityAt & keeps session alive,
	// then revoking mobile JTI via TrustManager cascades and kicks active webTunnel + WebGatewaySession!
	fix2 := performFullWebLogin(t, gwTS.URL, webHost, tokMob, pcID, "Rev-PC", true, 60, nowFn())
	advance(40 * time.Second)
	realReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/api/agy/conversations", nil)
	realReq.Host = webHost
	realReq.AddCookie(fix2.sessionCok)
	realResp, _ := http.DefaultClient.Do(realReq)
	realResp.Body.Close()
	if realResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on real user request, got %d", realResp.StatusCode)
	}
	advance(30 * time.Second) // 70s since login, only 30s since real request -> still alive!
	stillReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/_web/api/session", nil)
	stillReq.Host = webHost
	stillReq.AddCookie(fix2.sessionCok)
	stillResp, _ := http.DefaultClient.Do(stillReq)
	stillResp.Body.Close()
	if stillResp.StatusCode != http.StatusOK {
		t.Fatalf("expected session alive 30s after real user activity, got %d", stillResp.StatusCode)
	}

	// Publish signed revocation for mobile JTI -> MUST cascade-kill active webTunnel & WebGatewaySession.
	revEnv, err := signTestRevocations(revPriv, "r1", 1, nowFn().Unix(), nowFn().Unix()+3600, []string{jtiMob}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Trust().ApplyRevocationsBytes(revEnv); err != nil {
		t.Fatalf("ApplyRevocationsBytes: %v", err)
	}

	_, _, activeAfterRev := srv.Stats()
	srv.stateMu.Lock()
	sessAfterRev := len(srv.webSessions)
	srv.stateMu.Unlock()
	if activeAfterRev != 0 || sessAfterRev != 0 {
		t.Fatalf("revocation cascade failed: active=%d webSessions=%d", activeAfterRev, sessAfterRev)
	}
	revCheckReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/_web/api/session", nil)
	revCheckReq.Host = webHost
	revCheckReq.AddCookie(fix2.sessionCok)
	revCheckResp, _ := http.DefaultClient.Do(revCheckReq)
	revCheckResp.Body.Close()
	if revCheckResp.StatusCode != http.StatusUnauthorized || revCheckResp.Header.Get("Clear-Site-Data") != clearSiteDataHeaderValue {
		t.Fatalf("expected 401 + Clear-Site-Data after revocation, got %d", revCheckResp.StatusCode)
	}
}

func signTestRevocations(priv ed25519.PrivateKey, kid string, serial uint64, iat, exp int64, jtis, subs []string, subBefore map[string]int64) ([]byte, error) {
	payload := relaydir.RevocationsPayload{
		Version:          1,
		Serial:           serial,
		IssuedAt:         iat,
		ExpiresAt:        exp,
		RevokedJTIs:      jtis,
		RevokedSubs:      subs,
		SubRevokedBefore: subBefore,
	}
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	msg := make([]byte, len(relayproto.RevocationsSignPrefix)+len(rawPayload))
	copy(msg, relayproto.RevocationsSignPrefix)
	copy(msg[len(relayproto.RevocationsSignPrefix):], rawPayload)
	sig := ed25519.Sign(priv, msg)
	env := relaydir.RevocationsEnvelope{
		Kind:    relaydir.KindRevocations,
		Kid:     kid,
		Payload: base64.RawURLEncoding.EncodeToString(rawPayload),
		Sig:     base64.RawURLEncoding.EncodeToString(sig),
	}
	return json.Marshal(env)
}

func TestWSFrameActivitySnifferEdgeCases(t *testing.T) {
	var hits int
	s := wsFrameActivitySniffer{onUserData: func() { hits++ }}
	// 16-bit extended length (126) Binary frame (0x2), split byte-by-byte across reads
	var buf bytes.Buffer
	buf.Write([]byte{0x82, 0x80 | 126})
	_ = binary.Write(&buf, binary.BigEndian, uint16(130))
	buf.Write([]byte{1, 2, 3, 4})
	buf.Write(make([]byte, 130))
	// Followed by a Ping frame (0x9)
	buf.Write([]byte{0x89, 0x81, 5, 6, 7, 8, 0xFF})
	for _, b := range buf.Bytes() {
		s.feed([]byte{b})
	}
	if hits != 1 {
		t.Fatalf("expected exactly 1 user data hit across split reads + Ping, got %d", hits)
	}
}

func TestWebLogoutMobileRevokeUnbindCascadeAndSSELimits(t *testing.T) {
	relayHost := "relay.example.com"
	webHost := "app.ifly.qzz.io"
	origin := "https://" + webHost
	issPub, issPriv, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now().UTC()

	issueUser := func(sub string) string {
		jti, _ := relayproto.RandomHex(8)
		tok, _, err := relayproto.IssuePassport(issPriv, relayproto.PassportPayload{
			V: 1, Kid: "k1", JTI: jti, Sub: sub, Tier: relayproto.TierFree, Scope: relayproto.ScopeFull,
			MaxHosts: 3, IAT: now.Unix() - 10, EXP: now.Unix() + 3600,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	tokA := issueUser("gh:7001")
	tokB := issueUser("gh:7002")

	srv := NewRelayServer(ServerConfig{
		PublicHost:    relayHost,
		WebPublicHost: webHost,
		IssuerPubKeys: map[string]ed25519.PublicKey{"k1": issPub},
		NowFn:         func() time.Time { return now },
	})
	defer srv.FlushState()
	relayTS := httptest.NewServer(srv)
	defer relayTS.Close()
	gwTS := httptest.NewServer(srv.WebGateway())
	defer gwTS.Close()

	pcID, _ := relayproto.GenerateIdentity("pc-cascade")
	pc := startFakeWebPC(t, relayTS.URL, relayHost, tokA, pcID, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer pc.close()

	// 1. SSE /_web/api/login/events real-time delivery + per-IP limit (max 3 concurrent -> 4th gets 429).
	initReq, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/_web/api/login/init", nil)
	initReq.Host = webHost
	initReq.Header.Set("Origin", origin)
	initReq.Header.Set("Sec-Fetch-Site", "same-origin")
	initResp, err := http.DefaultClient.Do(initReq)
	if err != nil {
		t.Fatal(err)
	}
	bindCok := findCookie(initResp.Cookies(), cookieWebLoginBind)
	var initPayload struct {
		LoginID     string `json:"login_id"`
		ConfirmCode string `json:"confirm_code"`
	}
	_ = json.NewDecoder(initResp.Body).Decode(&initPayload)
	initResp.Body.Close()

	openSSE := func(ctx context.Context) *http.Response {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, gwTS.URL+"/_web/api/login/events?lid="+initPayload.LoginID, nil)
		req.Host = webHost
		req.AddCookie(bindCok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	sseCtx, sseCancel := context.WithCancel(context.Background())
	defer sseCancel()
	sse1 := openSSE(sseCtx)
	defer sse1.Body.Close()
	sse2 := openSSE(sseCtx)
	defer sse2.Body.Close()
	sse3 := openSSE(sseCtx)
	defer sse3.Body.Close()
	if sse1.StatusCode != http.StatusOK || sse2.StatusCode != http.StatusOK || sse3.StatusCode != http.StatusOK {
		t.Fatalf("expected 3 concurrent SSE connections to succeed, got %d %d %d", sse1.StatusCode, sse2.StatusCode, sse3.StatusCode)
	}
	// 4th SSE from same IP MUST return 429.
	sse4 := openSSE(sseCtx)
	sse4.Body.Close()
	if sse4.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 4th SSE from same IP, got %d", sse4.StatusCode)
	}
	// Trigger /scan and verify SSE #1 receives "event: scanned".
	br := bufio.NewReader(sse1.Body)
	scanB, _ := json.Marshal(map[string]any{"lid": initPayload.LoginID})
	scanR := mobileSignedPost(t, gwTS.URL, webHost, "/_web/api/login/scan", tokA, scanB, now)
	scanR.Body.Close()
	gotScanned := false
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for i := 0; i < 12; i++ {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			if strings.Contains(line, "event: scanned") {
				gotScanned = true
				return
			}
		}
	}()
	select {
	case <-readDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE scanned event")
	}
	if !gotScanned {
		t.Fatal("SSE stream did not receive event: scanned")
	}
	sseCancel()

	// 2. Browser POST /_web/api/logout requires CSRF and clears cookies + Clear-Site-Data.
	fixLogout := performFullWebLogin(t, gwTS.URL, webHost, tokA, pcID, "Logout-PC", true, 1800, now)
	badLo, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/_web/api/logout", nil)
	badLo.Host = webHost
	badLo.Header.Set("Origin", origin)
	badLo.Header.Set("Sec-Fetch-Site", "same-origin")
	badLo.AddCookie(fixLogout.sessionCok)
	rBadLo, _ := http.DefaultClient.Do(badLo)
	rBadLo.Body.Close()
	if rBadLo.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on logout without CSRF, got %d", rBadLo.StatusCode)
	}
	okLo, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/_web/api/logout", nil)
	okLo.Host = webHost
	okLo.Header.Set("Origin", origin)
	okLo.Header.Set("Sec-Fetch-Site", "same-origin")
	okLo.Header.Set(headerWebCSRF, fixLogout.csrfToken)
	okLo.AddCookie(fixLogout.sessionCok)
	rOkLo, _ := http.DefaultClient.Do(okLo)
	rOkLo.Body.Close()
	if rOkLo.StatusCode != http.StatusOK || rOkLo.Header.Get("Clear-Site-Data") != clearSiteDataHeaderValue {
		t.Fatalf("expected 200 + Clear-Site-Data on logout, got %d csd=%q", rOkLo.StatusCode, rOkLo.Header.Get("Clear-Site-Data"))
	}

	// 3. Mobile POST /_web/api/sessions/revoke enforces owner isolation & tears down session.
	fixRev := performFullWebLogin(t, gwTS.URL, webHost, tokA, pcID, "Revoke-PC", true, 1800, now)
	revBody, _ := json.Marshal(map[string]any{"web_session_id": fixRev.webSessID})
	// Different user B cannot revoke user A's session (revoked == 0).
	rRevB := mobileSignedPost(t, gwTS.URL, webHost, "/_web/api/sessions/revoke", tokB, revBody, now)
	var revBData map[string]any
	_ = json.NewDecoder(rRevB.Body).Decode(&revBData)
	rRevB.Body.Close()
	if rRevB.StatusCode != http.StatusOK || revBData["revoked"] != float64(0) {
		t.Fatalf("cross-user revoke must not affect user A session: %+v", revBData)
	}
	// Owner user A revokes successfully.
	rRevA := mobileSignedPost(t, gwTS.URL, webHost, "/_web/api/sessions/revoke", tokA, revBody, now)
	var revAData map[string]any
	_ = json.NewDecoder(rRevA.Body).Decode(&revAData)
	rRevA.Body.Close()
	if rRevA.StatusCode != http.StatusOK || revAData["revoked"] != float64(1) {
		t.Fatalf("expected owner revoke=1, got %+v", revAData)
	}

	// 4. Relay /v1/unbind cascades to active webTunnel and WebGatewaySession!
	fixUnbind := performFullWebLogin(t, gwTS.URL, webHost, tokA, pcID, "Unbind-PC", true, 1800, now)
	// Warm up active webTunnel
	warmReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/api/ping", nil)
	warmReq.Host = webHost
	warmReq.AddCookie(fixUnbind.sessionCok)
	warmResp, _ := http.DefaultClient.Do(warmReq)
	warmResp.Body.Close()
	if warmResp.StatusCode != http.StatusOK {
		t.Fatalf("warm request failed: %d", warmResp.StatusCode)
	}

	unbindReq, _ := http.NewRequest(http.MethodPost, relayTS.URL+relayproto.PathUnbind, nil)
	unbindReq.Host = relayHost
	if err := relayproto.SignEdgeHeaders(unbindReq.Header, tokA, relayHost, http.MethodPost, relayproto.PathUnbind, pcID.NodeID, "", now); err != nil {
		t.Fatal(err)
	}
	unbindResp, err := http.DefaultClient.Do(unbindReq)
	if err != nil {
		t.Fatal(err)
	}
	unbindResp.Body.Close()
	if unbindResp.StatusCode != http.StatusOK {
		t.Fatalf("unbind status=%d", unbindResp.StatusCode)
	}
	_, _, activeAfterUnbind := srv.Stats()
	srv.stateMu.Lock()
	webSessAfterUnbind := len(srv.webSessions)
	srv.stateMu.Unlock()
	if activeAfterUnbind != 0 || webSessAfterUnbind != 0 {
		t.Fatalf("unbind cascade failed: active=%d webSessions=%d", activeAfterUnbind, webSessAfterUnbind)
	}
}

func TestProxyConcurrentCancellationNoRaceOrStreamLeak(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef"
	relayHost := "relay.example.com"
	webHost := "app.ifly.qzz.io"

	srv := NewRelayServer(ServerConfig{
		PublicHost:    relayHost,
		WebPublicHost: webHost,
		Tokens:        []string{token},
	})
	defer srv.FlushState()
	relayTS := httptest.NewServer(srv)
	defer relayTS.Close()
	gwTS := httptest.NewServer(srv.WebGateway())
	defer gwTS.Close()

	pcID, _ := relayproto.GenerateIdentity("pc-cancel")
	pc := startFakeWebPC(t, relayTS.URL, relayHost, token, pcID, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(40 * time.Millisecond):
			_, _ = w.Write([]byte("slow-ok"))
		case <-r.Context().Done():
		}
	}))
	defer pc.close()

	fix := performFullWebLogin(t, gwTS.URL, webHost, token, pcID, "Cancel-PC", true, 1800, time.Now())

	// Warm tunnel first so we can inspect wt.inFlightStreams directly.
	warmReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/api/ping", nil)
	warmReq.Host = webHost
	warmReq.AddCookie(fix.sessionCok)
	warmResp, err := http.DefaultClient.Do(warmReq)
	if err != nil {
		t.Fatal(err)
	}
	warmResp.Body.Close()

	srv.stateMu.Lock()
	ws := srv.webSessions[fix.webSID]
	srv.stateMu.Unlock()
	ws.dialMu.Lock()
	wt := ws.tunnel
	ws.dialMu.Unlock()
	if wt == nil {
		t.Fatal("expected active tunnel after warm request")
	}

	// Launch 24 concurrent requests that cancel at staggered intervals (0..24ms) to stress
	// http.Transport dialConnFor vs ErrorHandler vs defer cleanup under -race.
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(idx%12+1)*3*time.Millisecond)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, gwTS.URL+"/api/slow", nil)
			req.Host = webHost
			req.AddCookie(fix.sessionCok)
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}(i)
	}
	wg.Wait()

	// Wait briefly for server goroutines to finish unwinding canceled streams.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if wt.inFlightStreams.Load() == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := wt.inFlightStreams.Load(); got != 0 {
		t.Fatalf("inFlightStreams leaked after concurrent cancellations: got %d, want 0", got)
	}
}

func TestReviewFixHardeningGuards(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef"
	relayHost := "relay.example.com"
	webHost := "app.ifly.qzz.io"
	origin := "https://" + webHost

	var clockMu sync.Mutex
	curTime := time.Now().UTC().Truncate(time.Second)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}

	srv := NewRelayServer(ServerConfig{
		PublicHost:       relayHost,
		WebPublicHost:    webHost,
		Tokens:           []string{token},
		MaxPendingLogins: 2,
		NowFn:            nowFn,
	})
	defer srv.FlushState()
	relayTS := httptest.NewServer(srv)
	defer relayTS.Close()
	gwTS := httptest.NewServer(srv.WebGateway())
	defer gwTS.Close()

	pcID, _ := relayproto.GenerateIdentity("pc-guard")
	pc := startFakeWebPCWithClock(t, relayTS.URL, relayHost, token, pcID, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}), nowFn)
	defer pc.close()

	// P2-2: /_web/login CSP includes frame-ancestors/base-uri/form-action 'none'.
	pageReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/_web/login", nil)
	pageReq.Host = webHost
	pageResp, err := http.DefaultClient.Do(pageReq)
	if err != nil {
		t.Fatal(err)
	}
	pageResp.Body.Close()
	csp := pageResp.Header.Get("Content-Security-Policy")
	for _, directive := range []string{"frame-ancestors 'none'", "base-uri 'none'", "form-action 'none'"} {
		if !strings.Contains(csp, directive) {
			t.Fatalf("CSP missing %q: %q", directive, csp)
		}
	}

	// P2-3: POST /_web/api/login/init rejects ContentLength > 4096 with 413.
	bigInitReq, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/_web/api/login/init", bytes.NewReader(make([]byte, 5000)))
	bigInitReq.Host = webHost
	bigInitReq.Header.Set("Origin", origin)
	bigInitReq.Header.Set("Sec-Fetch-Site", "same-origin")
	bigInitResp, err := http.DefaultClient.Do(bigInitReq)
	if err != nil {
		t.Fatal(err)
	}
	bigInitResp.Body.Close()
	if bigInitResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 on oversized /init body, got %d", bigInitResp.StatusCode)
	}

	// P1-1: handleLoginExchange closes expired sessions' underlying tunnels to prevent slot leaks.
	fix1 := performFullWebLogin(t, gwTS.URL, webHost, token, pcID, "PC-1", true, 30, nowFn())
	warmReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/api/ping", nil)
	warmReq.Host = webHost
	warmReq.AddCookie(fix1.sessionCok)
	warmResp, err := http.DefaultClient.Do(warmReq)
	if err != nil {
		t.Fatal(err)
	}
	warmResp.Body.Close()
	if _, _, act := srv.Stats(); act != 1 {
		t.Fatalf("expected 1 active tunnel for fix1, got %d", act)
	}
	// Advance clock past fix1's 30s idle timeout, then perform a fresh login exchange ->
	// exchange must prune fix1 AND close its tunnel so active drops to 0.
	clockMu.Lock()
	curTime = curTime.Add(35 * time.Second)
	clockMu.Unlock()
	fix2 := performFullWebLogin(t, gwTS.URL, webHost, token, pcID, "PC-2", true, 1800, nowFn())
	if _, _, act := srv.Stats(); act != 0 {
		t.Fatalf("expected expired session's tunnel closed during exchange, got active=%d", act)
	}

	// P1-3: Case-insensitive edge denylist blocks uppercase/mixed-case sensitive routes.
	caseBlocked := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/API/LOCAL/secret"},
		{http.MethodPost, "/Api/Fed/Send"},
		{http.MethodPost, "/_IFLYTERM/web-session/grant"},
		{http.MethodGet, "/API/VOICE/CONFIG/get"},
		{http.MethodPost, "/API/ASTUDIO/LAUNCH"},
		{http.MethodPost, "/Api/Fed/Exposures"},
	}
	for _, tc := range caseBlocked {
		req, _ := http.NewRequest(tc.method, gwTS.URL+tc.path, nil)
		req.Host = webHost
		req.Header.Set("Origin", origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set(headerWebCSRF, fix2.csrfToken)
		req.AddCookie(fix2.sessionCok)
		rec := httptest.NewRecorder()
		srv.WebGateway().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("mixed-case blocked route %s %s returned %d, want 404", tc.method, tc.path, rec.Code)
		}
	}

	// P1-2: Global MaxPendingLogins=2 pre-check returns 429 on 3rd pending login;
	// initIPWindows cap returns fail-closed false when saturated.
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/_web/api/login/init", nil)
		req.Host = webHost
		req.Header.Set("Origin", origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.RemoteAddr = fmt.Sprintf("198.51.100.%d:1234", i+10)
		rec := httptest.NewRecorder()
		srv.WebGateway().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("init #%d status=%d, want 200", i+1, rec.Code)
		}
	}
	req3, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/_web/api/login/init", nil)
	req3.Host = webHost
	req3.Header.Set("Origin", origin)
	req3.Header.Set("Sec-Fetch-Site", "same-origin")
	req3.RemoteAddr = "198.51.100.99:1234"
	rec3 := httptest.NewRecorder()
	srv.WebGateway().ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when pendingLogins >= MaxPendingLogins, got %d", rec3.Code)
	}

	gw := srv.WebGateway()
	now := nowFn()
	gw.loginMu.Lock()
	for i := 0; i < maxWebInitIPEntries; i++ {
		gw.initIPWindows[fmt.Sprintf("203.0.%d.%d", i/256, i%256)] = []time.Time{now.Add(-time.Duration(maxWebInitIPEntries-i) * time.Millisecond)}
	}
	gw.loginMu.Unlock()
	if !gw.allowLoginInitIP("198.51.100.250", now) {
		t.Fatal("expected allowLoginInitIP to evict least-recently-active IP instead of global fail-closed lockout")
	}
	gw.loginMu.Lock()
	sizeAfter := len(gw.initIPWindows)
	_, oldestStillPresent := gw.initIPWindows["203.0.0.0"]
	gw.loginMu.Unlock()
	if sizeAfter > maxWebInitIPEntries || oldestStillPresent {
		t.Fatalf("expected bounded LRU eviction (size=%d<=%d, oldestPresent=%v)", sizeAfter, maxWebInitIPEntries, oldestStillPresent)
	}
}

func TestEmbeddedQRCodeV8AndV10AlignmentAndDecode(t *testing.T) {
	// Extract the exact inline QR encoder JS from webLoginPageHTML so this test verifies
	// the real shipped implementation, never a copy.
	startMarker := "// 4. Zero-dependency QR Code generator"
	endMarker := "function renderQR("
	startIdx := strings.Index(webLoginPageHTML, startMarker)
	endIdx := strings.Index(webLoginPageHTML, endMarker)
	if startIdx < 0 || endIdx <= startIdx {
		t.Fatal("failed to locate embedded encodeQR script in webLoginPageHTML")
	}
	qrJS := webLoginPageHTML[startIdx:endIdx]

	// Structural check: Alignment pattern loop must precede Timing pattern loop.
	alignPos := strings.Index(qrJS, "for (const r of aligns)")
	timingPos := strings.Index(qrJS, "if (!func[6][i])")
	if alignPos < 0 || timingPos < 0 || alignPos >= timingPos {
		t.Fatalf("alignment pattern must be drawn before timing pattern (align=%d timing=%d)", alignPos, timingPos)
	}

	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed in test environment; skipping live JS QR matrix decode check")
	}

	// Run Node to execute the exact embedded encodeQR() on real V8 (163B) & V10 (>220B) URIs,
	// verify every alignment pattern (incl. (6,24)/(24,6) & (6,28)/(28,6)), verify RS syndromes == 0,
	// and decode the matrix bit-by-bit back to the exact original URI!
	verifyScript := qrJS + `
const assert = require('assert');

function verifyAndDecode(uri, expectedVer) {
  const mat = encodeQR(uri);
  const spec = SPECS.find(s => s[0] === expectedVer);
  assert(spec, 'missing spec for ver ' + expectedVer);
  const [ver, totalData, ecLen, b1, c1, b2, c2, aligns] = spec;
  const size = ver * 4 + 17;
  assert.strictEqual(mat.length, size, 'matrix size mismatch');

  // 1. Verify every non-finder Alignment Pattern 5x5 block (critically including (6,24)/(24,6) & (6,28)/(28,6)).
  const inFinder = (r, c) =>
    (r <= 7 && c <= 7) || (r <= 7 && c >= size - 8) || (r >= size - 8 && c <= 7);
  for (const r of aligns) {
    for (const c of aligns) {
      if (inFinder(r, c)) continue;
      for (let dr = -2; dr <= 2; dr++) {
        for (let dc = -2; dc <= 2; dc++) {
          const want = Math.max(Math.abs(dr), Math.abs(dc)) !== 1 ? 1 : 0;
          assert.strictEqual(mat[r + dr][c + dc], want,
            'V' + ver + ' alignment (' + r + ',' + c + ') offset (' + dr + ',' + dc + ') mismatch');
        }
      }
    }
  }

  // 2. Verify Timing Patterns along row 6 and col 6.
  for (let i = 8; i < size - 8; i++) {
    const want = (i & 1) === 0 ? 1 : 0;
    assert.strictEqual(mat[6][i], want, 'V' + ver + ' row 6 timing mismatch at ' + i);
    assert.strictEqual(mat[i][6], want, 'V' + ver + ' col 6 timing mismatch at ' + i);
  }

  // 3. Reconstruct independent function-module mask per ISO 18004 and decode raw stream!
  const isFunc = Array.from({length: size}, () => new Uint8Array(size));
  const markRect = (r0, c0, h, w) => {
    for (let r = r0; r < r0 + h; r++)
      for (let c = c0; c < c0 + w; c++)
        if (r >= 0 && c >= 0 && r < size && c < size) isFunc[r][c] = 1;
  };
  markRect(0, 0, 9, 9);
  markRect(0, size - 8, 9, 8);
  markRect(size - 8, 0, 8, 9);
  for (let i = 0; i < size; i++) { isFunc[6][i] = 1; isFunc[i][6] = 1; }
  for (const r of aligns) for (const c of aligns) if (!inFinder(r, c)) markRect(r - 2, c - 2, 5, 5);
  if (ver >= 7) { markRect(0, size - 11, 6, 3); markRect(size - 11, 0, 3, 6); }

  const bits = [];
  let dir = -1;
  for (let col = size - 1; col > 0; col -= 2) {
    if (col === 6) col--;
    for (let step = 0; step < size; step++) {
      const r = dir === -1 ? (size - 1 - step) : step;
      for (let dx = 0; dx < 2; dx++) {
        const c = col - dx;
        if (isFunc[r][c]) continue;
        let bit = mat[r][c];
        if (((r + c) & 1) === 0) bit ^= 1; // Unmask Mask 0
        bits.push(bit);
      }
    }
    dir = -dir;
  }

  const totalCW = totalData + (b1 + b2) * ecLen;
  assert(bits.length >= totalCW * 8, 'not enough data bits in matrix');
  const cw = [];
  for (let i = 0; i < totalCW; i++) {
    let v = 0;
    for (let j = 0; j < 8; j++) v = (v << 1) | bits[i * 8 + j];
    cw.push(v);
  }

  // De-interleave data & EC blocks and verify Reed-Solomon syndromes == 0.
  const blocks = [];
  for (let i = 0; i < b1; i++) blocks.push({data: new Array(c1), ec: new Array(ecLen)});
  for (let i = 0; i < b2; i++) blocks.push({data: new Array(c2), ec: new Array(ecLen)});
  let idx = 0;
  const maxC = Math.max(c1, c2);
  for (let i = 0; i < maxC; i++) for (const b of blocks) if (i < b.data.length) b.data[i] = cw[idx++];
  for (let i = 0; i < ecLen; i++) for (const b of blocks) b.ec[i] = cw[idx++];

  for (let bi = 0; bi < blocks.length; bi++) {
    const poly = blocks[bi].data.concat(blocks[bi].ec);
    for (let s = 0; s < ecLen; s++) {
      let evalVal = 0;
      const root = GF_EXP[s];
      for (const coeff of poly) evalVal = gfMul(evalVal, root) ^ coeff;
      assert.strictEqual(evalVal, 0, 'V' + ver + ' block ' + bi + ' RS syndrome ' + s + ' non-zero');
    }
  }

  // Decode Byte Mode payload from concatenated data blocks.
  const dataBits = [];
  for (const b of blocks) for (const byte of b.data) for (let i = 7; i >= 0; i--) dataBits.push((byte >> i) & 1);
  let bp = 0;
  const readBits = n => { let v = 0; for (let i = 0; i < n; i++) v = (v << 1) | dataBits[bp++]; return v; };
  assert.strictEqual(readBits(4), 0x4, 'expected Byte Mode (0100)');
  const byteLen = readBits(ver >= 10 ? 16 : 8);
  const outBytes = new Uint8Array(byteLen);
  for (let i = 0; i < byteLen; i++) outBytes[i] = readBits(8);
  const decoded = new TextDecoder().decode(outBytes);
  assert.strictEqual(decoded, uri, 'decoded URI mismatch for V' + ver);
}

const gfp = 'a'.repeat(64);
const lid = 'b'.repeat(32);
// Exact production V8 URI (~163 bytes)
const uriV8 = 'iflyterm://web-login?gfp=' + gfp + '&gw=' + encodeURIComponent('https://app.ifly.qzz.io') + '&lid=' + lid + '&v=1';
assert(uriV8.length >= 160 && uriV8.length <= 190, 'expected V8 length, got ' + uriV8.length);
verifyAndDecode(uriV8, 8);

// Long self-hosted gateway V10 URI (>230 bytes, triggers 16-bit byte length + 2+2 RS block interleaving)
const uriV10 = 'iflyterm://web-login?gfp=' + gfp + '&gw=' + encodeURIComponent('https://relay-very-long-custom-enterprise-gateway-region-cn-east-01.corp.internal.example.com:18447') + '&lid=' + lid + '&v=1';
assert(uriV10.length > 230 && uriV10.length <= 270, 'expected V10 length, got ' + uriV10.length);
verifyAndDecode(uriV10, 10);

console.log('QR_VERIFY_V8_V10_OK');
`
	cmd := exec.Command(nodePath, "-e", verifyScript)
	out, runErr := cmd.CombinedOutput()
	if runErr != nil || !strings.Contains(string(out), "QR_VERIFY_V8_V10_OK") {
		t.Fatalf("embedded QR V8/V10 verify failed: err=%v output=%s", runErr, string(out))
	}
}

func TestWebProxyResponseHeaderTimeoutReleasesStream(t *testing.T) {
	origTimeout := webProxyResponseHeaderTimeout
	webProxyResponseHeaderTimeout = 150 * time.Millisecond
	defer func() { webProxyResponseHeaderTimeout = origTimeout }()

	token := "0123456789abcdef0123456789abcdef"
	relayHost := "relay.example.com"
	webHost := "app.ifly.qzz.io"
	now := time.Now().UTC()

	srv := NewRelayServer(ServerConfig{
		PublicHost:    relayHost,
		WebPublicHost: webHost,
		Tokens:        []string{token},
		NowFn:         func() time.Time { return now },
	})
	defer srv.FlushState()
	relayTS := httptest.NewServer(srv)
	defer relayTS.Close()
	gwTS := httptest.NewServer(srv.WebGateway())
	defer gwTS.Close()

	unblock := make(chan struct{})
	defer close(unblock)

	pcMux := http.NewServeMux()
	pcMux.HandleFunc("/api/slow-header", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-unblock:
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
		w.WriteHeader(http.StatusOK)
	})
	pcMux.HandleFunc("/api/sse-slow-body", func(w http.ResponseWriter, r *http.Request) {
		fl, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: first\n\n"))
		if fl != nil {
			fl.Flush()
		}
		// Exceed ResponseHeaderTimeout AFTER headers have been sent; SSE body must still stream cleanly.
		time.Sleep(250 * time.Millisecond)
		_, _ = w.Write([]byte("data: second\n\n"))
		if fl != nil {
			fl.Flush()
		}
	})

	pcID, _ := relayproto.GenerateIdentity("pc-rht")
	pc := startFakeWebPC(t, relayTS.URL, relayHost, token, pcID, pcMux)
	defer pc.close()

	fix := performFullWebLogin(t, gwTS.URL, webHost, token, pcID, "RHT-PC", true, 1800, now)

	// 1. Slow upstream that never sends response headers MUST abort around 150ms (not hang) and release stream slot.
	start := time.Now()
	req, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/api/slow-header", nil)
	req.Host = webHost
	req.AddCookie(fix.sessionCok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("slow-header request error: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	elapsed := time.Since(start)
	if resp.StatusCode != http.StatusBadGateway && resp.StatusCode != http.StatusGatewayTimeout && resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 502/503/504 on response header timeout, got %d", resp.StatusCode)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("slow-header took %v, expected prompt ResponseHeaderTimeout abort", elapsed)
	}

	srv.stateMu.Lock()
	ws := srv.webSessions[fix.webSID]
	srv.stateMu.Unlock()
	if ws == nil {
		t.Fatal("expected active web session")
	}
	ws.dialMu.Lock()
	wt := ws.tunnel
	ws.dialMu.Unlock()
	if wt == nil {
		t.Fatal("expected active web tunnel")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if wt.inFlightStreams.Load() == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := wt.inFlightStreams.Load(); got != 0 {
		t.Fatalf("inFlightStreams leaked after ResponseHeaderTimeout: got %d, want 0", got)
	}

	// 2. SSE stream that sends headers immediately and streams body > ResponseHeaderTimeout MUST succeed.
	sseReq, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/api/sse-slow-body", nil)
	sseReq.Host = webHost
	sseReq.AddCookie(fix.sessionCok)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("sse-slow-body request error: %v", err)
	}
	sseBody, _ := io.ReadAll(sseResp.Body)
	sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(string(sseBody), "data: second") {
		t.Fatalf("SSE stream unexpectedly broken by ResponseHeaderTimeout: status=%d body=%q", sseResp.StatusCode, string(sseBody))
	}
}

func TestWebProxyBlockedRouteUpdateChannel(t *testing.T) {
	cases := []struct {
		method  string
		path    string
		blocked bool
	}{
		{http.MethodGet, "/api/server/update-channel", false},
		{http.MethodHead, "/api/server/update-channel", false},
		{http.MethodGet, "/api/server/update-channel/extra", false},
		{http.MethodPost, "/api/server/update-channel", true},
		{http.MethodPut, "/api/server/update-channel", true},
		{http.MethodDelete, "/api/server/update-channel", true},
		{http.MethodPatch, "/api/server/update-channel", true},
		{http.MethodPost, "/api/server/update-channel/extra", true},
		{http.MethodPut, "/api/server/update-channel/extra", true},
		{http.MethodDelete, "/api/server/update-channel/extra", true},
		{http.MethodPatch, "/api/server/update-channel/extra", true},
		{http.MethodPost, "/API/Server/Update-Channel", true},
		{http.MethodPost, "/api/server/update-channel2", false},
		{http.MethodGet, "/api/server/update-channel2", false},
		{http.MethodGet, "/api/server/update-channel/../upgrade", true},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, "https://app.ifly.qzz.io"+tc.path, nil)
		if got := isWebProxyBlockedRoute(req); got != tc.blocked {
			t.Fatalf("isWebProxyBlockedRoute(%s %s) = %v, want %v", tc.method, tc.path, got, tc.blocked)
		}
	}
}


