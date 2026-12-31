package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"wt-mirror/internal/relayproto"
)

// TestFreeUserWebSessionCapFIFOEvictionDoesNotBlockOthers verifies that a single Free user
// can hold at most MaxWebSessionsPerFreeUser (default 2) concurrent Web sessions, automatically
// FIFO-evicting their oldest session instead of exhausting global PublicMaxWebSessions and causing
// a 503 DoS for other users. Also verifies VIP accounts get their higher per-user cap (default 10).
func TestFreeUserWebSessionCapFIFOEvictionDoesNotBlockOthers(t *testing.T) {
	issPub, issPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const (
		relayHost = "relay.test.local"
		webHost   = "app.test.local"
	)
	now := time.Now().Truncate(time.Second)
	var clockMu sync.Mutex
	curNow := now
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	issueUser := func(sub, tier string) string {
		jti, _ := relayproto.RandomHex(8)
		maxHosts := 0
		if tier == relayproto.TierFree {
			maxHosts = 3
		}
		tok, _, err := relayproto.IssuePassport(issPriv, relayproto.PassportPayload{
			V:        1,
			Kid:      "k1",
			JTI:      jti,
			Sub:      sub,
			Tier:     tier,
			Scope:    relayproto.ScopeFull,
			MaxHosts: maxHosts,
			IAT:      now.Unix() - 10,
			EXP:      now.Unix() + 7200,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}

	tokFreeA := issueUser("gh:10010", relayproto.TierFree)
	tokFreeB := issueUser("gh:20020", relayproto.TierFree)
	tokVIP := issueUser("gh:30030", relayproto.TierVIP)

	srv := NewRelayServer(ServerConfig{
		PublicHost:               relayHost,
		WebPublicHost:            webHost,
		IssuerPubKeys:            map[string]ed25519.PublicKey{"k1": issPub},
		MaxWebSessions:           16,
		PublicMaxWebSessions:     4,
		MaxWebSessionsPerFreeUser: 2,
		MaxWebSessionsPerVIPUser: 10,
		NowFn:                    nowFn,
	})
	defer srv.FlushState()

	relayTS := httptest.NewServer(srv)
	defer relayTS.Close()
	gwTS := httptest.NewServer(srv.WebGateway())
	defer gwTS.Close()

	pcFreeA, _ := relayproto.GenerateIdentity("pc-free-a")
	pcFreeB, _ := relayproto.GenerateIdentity("pc-free-b")
	pcVIP, _ := relayproto.GenerateIdentity("pc-vip")
	noopHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	fA := startFakeWebPCWithClock(t, relayTS.URL, relayHost, tokFreeA, pcFreeA, noopHandler, nowFn)
	defer fA.close()
	fB := startFakeWebPCWithClock(t, relayTS.URL, relayHost, tokFreeB, pcFreeB, noopHandler, nowFn)
	defer fB.close()
	fV := startFakeWebPCWithClock(t, relayTS.URL, relayHost, tokVIP, pcVIP, noopHandler, nowFn)
	defer fV.close()

	// Free User A logs in 3 times -> oldest (#1) must be FIFO-evicted so A holds only 2 sessions (#2, #3).
	a1 := performFullWebLogin(t, gwTS.URL, webHost, tokFreeA, pcFreeA, "PC-A", true, 1800, nowFn())
	advanceClock(time.Second)
	a2 := performFullWebLogin(t, gwTS.URL, webHost, tokFreeA, pcFreeA, "PC-A", true, 1800, nowFn())
	advanceClock(time.Second)
	a3 := performFullWebLogin(t, gwTS.URL, webHost, tokFreeA, pcFreeA, "PC-A", true, 1800, nowFn())

	srv.stateMu.Lock()
	_, hasA1 := srv.webSessions[a1.webSID]
	_, hasA2 := srv.webSessions[a2.webSID]
	_, hasA3 := srv.webSessions[a3.webSID]
	totalAfterA := len(srv.webSessions)
	srv.stateMu.Unlock()

	if hasA1 {
		t.Fatal("expected Free User A's oldest session a1 to be FIFO-evicted on 3rd login")
	}
	if !hasA2 || !hasA3 || totalAfterA != 2 {
		t.Fatalf("expected a2 and a3 alive with total=2, got hasA2=%v hasA3=%v total=%d", hasA2, hasA3, totalAfterA)
	}

	// Free User A logs in 2 more times (total 5 logins) -> still never exhausts PublicMaxWebSessions=4!
	advanceClock(time.Second)
	a4 := performFullWebLogin(t, gwTS.URL, webHost, tokFreeA, pcFreeA, "PC-A", true, 1800, nowFn())
	// Advance past 1-minute login/init per-IP window (sessions remain alive with 1800s idle / 7200s exp).
	advanceClock(65 * time.Second)
	// Free User B can still log in cleanly without 503!
	b1 := performFullWebLogin(t, gwTS.URL, webHost, tokFreeB, pcFreeB, "PC-B", true, 1800, nowFn())

	srv.stateMu.Lock()
	_, hasA2Now := srv.webSessions[a2.webSID]
	_, hasA3Now := srv.webSessions[a3.webSID]
	_, hasA4Now := srv.webSessions[a4.webSID]
	_, hasB1Now := srv.webSessions[b1.webSID]
	srv.stateMu.Unlock()
	if hasA2Now || !hasA3Now || !hasA4Now || !hasB1Now {
		t.Fatalf("expected FIFO eviction of a2 and unaffected User B login: a2=%v a3=%v a4=%v b1=%v", hasA2Now, hasA3Now, hasA4Now, hasB1Now)
	}

	// VIP user can exceed Free cap (e.g., 4 sessions < VIP cap 10) without evicting its own sessions.
	var vipSids []string
	for i := 0; i < 4; i++ {
		advanceClock(20 * time.Second)
		v := performFullWebLogin(t, gwTS.URL, webHost, tokVIP, pcVIP, "PC-VIP", true, 1800, nowFn())
		vipSids = append(vipSids, v.webSID)
	}
	srv.stateMu.Lock()
	for i, sid := range vipSids {
		if _, ok := srv.webSessions[sid]; !ok {
			srv.stateMu.Unlock()
			t.Fatalf("expected VIP session #%d to remain alive under VIP cap 10", i+1)
		}
	}
	srv.stateMu.Unlock()
}

// TestLoginInitIPWindowsBoundedLRUAndPerIPPendingCap verifies:
// 1. Saturated initIPWindows (4096 entries) evicts least-recently-active IP instead of locking out new users.
// 2. Per-IP MaxPendingLoginsPerIP (default 4) blocks a single IP from filling global MaxPendingLogins (128).
// 3. Expired pending logins are pruned first when MaxPendingLogins is full.
func TestLoginInitIPWindowsBoundedLRUAndPerIPPendingCap(t *testing.T) {
	const webHost = "app.test.local"
	origin := "https://" + webHost
	now := time.Now().Truncate(time.Second)
	curNow := now
	srv := NewRelayServer(ServerConfig{
		PublicHost:            "relay.test.local",
		WebPublicHost:         webHost,
		AllowAnonymous:        true,
		MaxPendingLogins:      128,
		MaxPendingLoginsPerIP: 4,
		WebLoginTTL:           60 * time.Second,
		RatePerSec:            1000,
		RateBurst:             1000,
		NowFn:                 func() time.Time { return curNow },
	})
	defer srv.FlushState()
	gw := srv.WebGateway()

	// 1. Saturate initIPWindows to 4096 active entries and confirm bounded LRU eviction (never global lockout).
	gw.loginMu.Lock()
	for i := 0; i < maxWebInitIPEntries; i++ {
		ip := fmt.Sprintf("198.18.%d.%d", i/256, i%256)
		gw.initIPWindows[ip] = []time.Time{curNow.Add(-time.Duration(maxWebInitIPEntries-i) * time.Millisecond)}
	}
	gw.loginMu.Unlock()

	if !gw.allowLoginInitIP("203.0.113.77", curNow) {
		t.Fatal("new legitimate IP must NOT be locked out when initIPWindows hits 4096")
	}
	gw.loginMu.Lock()
	mapSize := len(gw.initIPWindows)
	_, oldestEvicted := gw.initIPWindows["198.18.0.0"]
	_, newestKept := gw.initIPWindows["203.0.113.77"]
	gw.loginMu.Unlock()
	if mapSize > maxWebInitIPEntries {
		t.Fatalf("initIPWindows exceeded memory bound: %d > %d", mapSize, maxWebInitIPEntries)
	}
	if oldestEvicted {
		t.Fatal("expected least-recently-active IP 198.18.0.0 to be evicted")
	}
	if !newestKept {
		t.Fatal("expected newly admitted IP 203.0.113.77 to be tracked")
	}

	// 2. Per-IP pending login cap = 4: 5th attempt from same IP gets 429 too_many_pending_logins,
	// while a different IP succeeds cleanly!
	doInit := func(remoteAddr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "https://"+webHost+"/_web/api/login/init", nil)
		req.Host = webHost
		req.Header.Set("Origin", origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.RemoteAddr = remoteAddr
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		return rec
	}

	for i := 0; i < 4; i++ {
		rec := doInit("198.51.100.10:5000")
		if rec.Code != http.StatusOK {
			t.Fatalf("expected IP #1 login init #%d to succeed, got %d body=%s", i+1, rec.Code, rec.Body.String())
		}
	}
	rec5 := doInit("198.51.100.10:5000")
	if rec5.Code != http.StatusTooManyRequests || !strings.Contains(rec5.Body.String(), "too_many_pending_logins") || rec5.Header().Get("Retry-After") != "15" {
		t.Fatalf("expected 5th concurrent pending login from same IP to return 429 too_many_pending_logins with Retry-After: 15, got %d retry=%q body=%s", rec5.Code, rec5.Header().Get("Retry-After"), rec5.Body.String())
	}

	// Another IP must NOT be affected by IP #1's pending flood.
	recOther := doInit("198.51.100.20:5000")
	if recOther.Code != http.StatusOK {
		t.Fatalf("expected independent IP login init to succeed, got %d body=%s", recOther.Code, recOther.Body.String())
	}

	// 3. When MaxPendingLogins is full of expired entries, pruning reclaims slots so fresh logins succeed.
	curNow = curNow.Add(65 * time.Second)
	recAfterExpire := doInit("198.51.100.10:5000")
	if recAfterExpire.Code != http.StatusOK {
		t.Fatalf("expected expired pending logins to be pruned on next init, got %d body=%s", recAfterExpire.Code, recAfterExpire.Body.String())
	}
}

// TestWebProxyBodyLimitAndQPSRateLimiting verifies:
// 1. Default 4 MiB body limit on non-upload routes (both known Content-Length and chunked/streaming).
// 2. /api/agy/upload retains its independent 16 MiB cap (accepts > 4 MiB).
// 3. Per-session / per-IP QPS token bucket permits normal burst and returns 429 on flood.
// 4. WebSocket handshake has its own isolated rate limit bucket so WS floods do not starve HTTP.
func TestWebProxyBodyLimitAndQPSRateLimiting(t *testing.T) {
	const (
		relayHost = "relay.test.local"
		webHost   = "app.test.local"
		token     = "0123456789abcdef0123456789abcdef"
	)
	origin := "https://" + webHost
	now := time.Now().Truncate(time.Second)

	srv := NewRelayServer(ServerConfig{
		PublicHost:           relayHost,
		WebPublicHost:        webHost,
		Tokens:               []string{token},
		WebProxyRatePerSec:   10,
		WebProxyRateBurst:    12,
		WebProxyWSRatePerSec: 1,
		WebProxyWSRateBurst:  2,
		NowFn:                func() time.Time { return now },
	})
	defer srv.FlushState()

	relayTS := httptest.NewServer(srv)
	defer relayTS.Close()
	gwTS := httptest.NewServer(srv.WebGateway())
	defer gwTS.Close()

	pcID, _ := relayproto.GenerateIdentity("pc-proxy-cap")
	pcHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"ok":true,"bytes":%d}`, n)
	})
	fakePC := startFakeWebPCWithClock(t, relayTS.URL, relayHost, token, pcID, pcHandler, func() time.Time { return now })
	defer fakePC.close()

	sess := performFullWebLogin(t, gwTS.URL, webHost, token, pcID, "PC-Proxy", true, 1800, now)

	// 1. Non-upload POST > 4 MiB (known Content-Length) -> 413 body_too_large.
	oversized := bytes.Repeat([]byte("A"), defaultMaxWebProxyBodyBytes+1024)
	reqBig, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/api/agy/send", bytes.NewReader(oversized))
	reqBig.Host = webHost
	reqBig.Header.Set("Origin", origin)
	reqBig.Header.Set("Sec-Fetch-Site", "same-origin")
	reqBig.Header.Set(headerWebCSRF, sess.csrfToken)
	reqBig.AddCookie(sess.sessionCok)
	respBig, err := http.DefaultClient.Do(reqBig)
	if err != nil {
		t.Fatalf("POST oversized /api/agy/send: %v", err)
	}
	bodyBig, _ := io.ReadAll(respBig.Body)
	_ = respBig.Body.Close()
	if respBig.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(bodyBig), "body_too_large") {
		t.Fatalf("expected 413 body_too_large for >4MiB non-upload route, got %d body=%s", respBig.StatusCode, string(bodyBig))
	}

	// 2. Non-upload POST > 4 MiB with unknown Content-Length (chunked reader via MaxBytesReader) -> 413 body_too_large.
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write(oversized)
		_ = pw.Close()
	}()
	reqChunk, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/api/agy/send", pr)
	reqChunk.ContentLength = -1
	reqChunk.Host = webHost
	reqChunk.Header.Set("Origin", origin)
	reqChunk.Header.Set("Sec-Fetch-Site", "same-origin")
	reqChunk.Header.Set(headerWebCSRF, sess.csrfToken)
	reqChunk.AddCookie(sess.sessionCok)
	respChunk, err := http.DefaultClient.Do(reqChunk)
	if err != nil {
		t.Fatalf("POST chunked oversized /api/agy/send: %v", err)
	}
	bodyChunk, _ := io.ReadAll(respChunk.Body)
	_ = respChunk.Body.Close()
	if respChunk.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(bodyChunk), "body_too_large") {
		t.Fatalf("expected 413 body_too_large for chunked >4MiB route, got %d body=%s", respChunk.StatusCode, string(bodyChunk))
	}

	// 3. /api/agy/upload with 5 MiB (> 4 MiB, < 16 MiB) MUST still be allowed!
	fiveMiB := bytes.Repeat([]byte("U"), 5<<20)
	reqUp, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/api/agy/upload", bytes.NewReader(fiveMiB))
	reqUp.Host = webHost
	reqUp.Header.Set("Origin", origin)
	reqUp.Header.Set("Sec-Fetch-Site", "same-origin")
	reqUp.Header.Set(headerWebCSRF, sess.csrfToken)
	reqUp.AddCookie(sess.sessionCok)
	respUp, err := http.DefaultClient.Do(reqUp)
	if err != nil {
		t.Fatalf("POST 5MiB /api/agy/upload: %v", err)
	}
	bodyUp, _ := io.ReadAll(respUp.Body)
	_ = respUp.Body.Close()
	if respUp.StatusCode != http.StatusOK || !strings.Contains(string(bodyUp), `"bytes":5242880`) {
		t.Fatalf("expected 5MiB upload to succeed under 16MiB upload cap, got %d body=%s", respUp.StatusCode, string(bodyUp))
	}

	// 3b. P1-3: /api/voice/stt allows 5 MiB audio upload (<= 6 MiB cap) and rejects > 6 MiB with 413!
	reqSTT5, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/api/voice/stt", bytes.NewReader(fiveMiB))
	reqSTT5.Host = webHost
	reqSTT5.Header.Set("Origin", origin)
	reqSTT5.Header.Set("Sec-Fetch-Site", "same-origin")
	reqSTT5.Header.Set(headerWebCSRF, sess.csrfToken)
	reqSTT5.AddCookie(sess.sessionCok)
	respSTT5, err := http.DefaultClient.Do(reqSTT5)
	if err != nil {
		t.Fatalf("POST 5MiB /api/voice/stt: %v", err)
	}
	bodySTT5, _ := io.ReadAll(respSTT5.Body)
	_ = respSTT5.Body.Close()
	if respSTT5.StatusCode != http.StatusOK || !strings.Contains(string(bodySTT5), `"bytes":5242880`) {
		t.Fatalf("expected 5MiB /api/voice/stt to succeed under 6MiB cap, got %d body=%s", respSTT5.StatusCode, string(bodySTT5))
	}

	overSTT := bytes.Repeat([]byte("V"), maxWebVoiceSTTBodyBytes+1024)
	reqSTTBig, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/api/voice/stt", bytes.NewReader(overSTT))
	reqSTTBig.Host = webHost
	reqSTTBig.Header.Set("Origin", origin)
	reqSTTBig.Header.Set("Sec-Fetch-Site", "same-origin")
	reqSTTBig.Header.Set(headerWebCSRF, sess.csrfToken)
	reqSTTBig.AddCookie(sess.sessionCok)
	respSTTBig, err := http.DefaultClient.Do(reqSTTBig)
	if err != nil {
		t.Fatalf("POST >6MiB /api/voice/stt: %v", err)
	}
	bodySTTBig, _ := io.ReadAll(respSTTBig.Body)
	_ = respSTTBig.Body.Close()
	if respSTTBig.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(bodySTTBig), "body_too_large") {
		t.Fatalf("expected 413 body_too_large for >6MiB /api/voice/stt, got %d body=%s", respSTTBig.StatusCode, string(bodySTTBig))
	}

	// 4. Separate WebSocket handshake bucket (burst=2): 3rd WS handshake gets 429 WITHOUT starving HTTP!
	for i := 0; i < 3; i++ {
		wsReq := httptest.NewRequest(http.MethodGet, "https://"+webHost+"/ws", nil)
		wsReq.Host = webHost
		wsReq.Header.Set("Upgrade", "websocket")
		wsReq.Header.Set("Connection", "Upgrade")
		wsReq.Header.Set("Origin", "https://evil.example.com") // rejected after WS rate check on attempts 1..2
		wsReq.Header.Set("Sec-Fetch-Site", "cross-site")
		wsReq.AddCookie(sess.sessionCok)
		wsRec := httptest.NewRecorder()
		srv.WebGateway().ServeHTTP(wsRec, wsReq)
		if i < 2 && wsRec.Code != http.StatusForbidden {
			t.Fatalf("WS attempt #%d should pass WS rate limit and hit CSWSH 403, got %d", i+1, wsRec.Code)
		}
		if i == 2 && wsRec.Code != http.StatusTooManyRequests {
			t.Fatalf("WS attempt #3 should hit WS rate limit 429, got %d body=%s", wsRec.Code, wsRec.Body.String())
		}
	}

	// 5. HTTP proxy QPS burst (burst=12, 3 HTTP requests already used above -> 9 more succeed, then 429!).
	got200 := 0
	got429 := 0
	for i := 0; i < 15; i++ {
		req, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/api/sessions", nil)
		req.Host = webHost
		req.AddCookie(sess.sessionCok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /api/sessions #%d: %v", i, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusOK:
			got200++
		case http.StatusTooManyRequests:
			got429++
			if resp.Header.Get("Retry-After") != "1" {
				t.Fatalf("expected Retry-After: 1 on 429, got %q", resp.Header.Get("Retry-After"))
			}
		default:
			t.Fatalf("unexpected HTTP status %d on request #%d", resp.StatusCode, i)
		}
	}
	if got200 == 0 || got429 == 0 {
		t.Fatalf("expected HTTP QPS limiter to allow initial burst and throttle flood, got200=%d got429=%d", got200, got429)
	}
}

// TestBridgePairPerOwnerSubBandwidthRateLimit verifies that bridgePair throttles sustained
// traffic per OwnerSub according to the configured token bucket without corrupting data.
func TestBridgePairPerOwnerSubBandwidthRateLimit(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef"
	srv := NewRelayServer(ServerConfig{
		Tokens:                  []string{token},
		IdleTimeout:             5 * time.Second,
		PendingTimeout:          2 * time.Second,
		VIPBandwidthBytesPerSec: 64 * 1024, // 64 KiB/s for deterministic fast test
		VIPBandwidthBurstBytes:  32 * 1024, // 32 KiB initial burst
	})
	defer srv.FlushState()
	ts := httptest.NewServer(srv)
	defer ts.Close()

	id, _ := relayproto.GenerateIdentity("pc-bw")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pcCtrl := registerPCNode(t, ctx, ts.URL, token, id, "")
	defer pcCtrl.CloseNow()

	pcDataCh := make(chan *websocket.Conn, 1)
	go func() {
		for {
			_, raw, err := pcCtrl.Read(ctx)
			if err != nil {
				return
			}
			var msg relayproto.ControlMsg
			if json.Unmarshal(raw, &msg) == nil && msg.Type == "incoming" {
				dws, _, derr := dialSignedWS(ctx, ts.URL, relayproto.PathData, "session="+msg.SessionID, token, id.NodeID, msg.SessionID, "")
				if derr == nil {
					pcDataCh <- dws
				}
			}
		}
	}()

	mobWS, _, err := dialSignedWS(ctx, ts.URL, relayproto.PathConnect, "purpose=mux", token, id.NodeID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer mobWS.CloseNow()
	pcWS := <-pcDataCh
	defer pcWS.CloseNow()

	if _, _, err := mobWS.Read(ctx); err != nil {
		t.Fatalf("mobile ready: %v", err)
	}
	if _, _, err := pcWS.Read(ctx); err != nil {
		t.Fatalf("pc ready: %v", err)
	}

	mobWS.SetReadLimit(relayproto.MaxDataReadLimit)
	pcWS.SetReadLimit(relayproto.MaxDataReadLimit)
	mConn := relayproto.NewChunkedConn(websocket.NetConn(ctx, mobWS, websocket.MessageBinary), relayproto.DataWriteChunkSize)
	pConn := relayproto.NewChunkedConn(websocket.NetConn(ctx, pcWS, websocket.MessageBinary), relayproto.DataWriteChunkSize)

	// Transfer 96 KiB: first 32 KiB consumes burst, remaining 64 KiB at 64 KiB/s should take ~1s (>= 550ms).
	payload := make([]byte, 96*1024)
	_, _ = rand.Read(payload)
	got := make([]byte, len(payload))

	start := time.Now()
	errCh := make(chan error, 1)
	go func() {
		_, werr := mConn.Write(payload)
		errCh <- werr
	}()
	if _, err := io.ReadFull(pConn, got); err != nil {
		t.Fatalf("ReadFull: %v", err)
	}
	if werr := <-errCh; werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	elapsed := time.Since(start)
	if !bytes.Equal(got, payload) {
		t.Fatal("bandwidth-throttled payload mismatch")
	}
	if elapsed < 550*time.Millisecond {
		t.Fatalf("expected 96KiB over 64KiB/s (32KiB burst) to be throttled (>=550ms), took only %v", elapsed)
	}
}

// TestAdminNonLoopbackFailClosedAndBearerAuth verifies that non-loopback --admin-listen without
// --admin-token-file is rejected at startup validation, while configured Bearer tokens are enforced.
func TestAdminNonLoopbackFailClosedAndBearerAuth(t *testing.T) {
	if _, err := validateAdminListenConfig("192.168.1.10:18446", ""); err == nil {
		t.Fatal("expected non-loopback LAN admin listen without token file to fail closed")
	}
	if _, err := validateAdminListenConfig("100.64.0.9:18446", ""); err == nil {
		t.Fatal("expected non-loopback Tailscale admin listen without token file to fail closed")
	}
	if toks, err := validateAdminListenConfig("127.0.0.1:18446", ""); err != nil || len(toks) != 0 {
		t.Fatalf("expected loopback admin listen without token file to stay backward compatible, toks=%v err=%v", toks, err)
	}

	tokPath := filepath.Join(t.TempDir(), "admin-tok.txt")
	const secret = "super-secret-admin-bearer-token-9999"
	if err := os.WriteFile(tokPath, []byte("# comment\n"+secret+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	toks, err := validateAdminListenConfig("192.168.1.10:18446", tokPath)
	if err != nil || len(toks) != 1 || toks[0] != secret {
		t.Fatalf("expected valid token file to allow non-loopback admin listen, toks=%v err=%v", toks, err)
	}

	srv := NewRelayServer(ServerConfig{PublicHost: "relay.example.com", AllowAnonymous: true})
	defer srv.FlushState()
	handler := newAdminHandlerWithTokens(srv, nil, toks)

	// Missing Bearer header -> 401
	recNoAuth := httptest.NewRecorder()
	handler.ServeHTTP(recNoAuth, httptest.NewRequest(http.MethodGet, "/api/stats", nil))
	if recNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without Authorization header, got %d", recNoAuth.Code)
	}

	// Wrong Bearer token -> 401
	reqBad := httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	reqBad.Header.Set("Authorization", "Bearer wrong-token-0000000000000000")
	recBad := httptest.NewRecorder()
	handler.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong Bearer token, got %d", recBad.Code)
	}

	// Valid Bearer token -> 200
	reqOK := httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	reqOK.Header.Set("Authorization", "Bearer "+secret)
	recOK := httptest.NewRecorder()
	handler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid Bearer token, got %d", recOK.Code)
	}
}

// TestWebGatewayTunnelBandwidthRateLimit verifies P0-3: WebGateway tunnels established via
// dialTunnelOnce are also governed by per-OwnerSub split up/down bandwidth token buckets.
func TestWebGatewayTunnelBandwidthRateLimit(t *testing.T) {
	const (
		relayHost = "relay.test.local"
		webHost   = "app.test.local"
		token     = "0123456789abcdef0123456789abcdef"
	)
	now := time.Now().Truncate(time.Second)

	srv := NewRelayServer(ServerConfig{
		PublicHost:              relayHost,
		WebPublicHost:           webHost,
		Tokens:                  []string{token},
		VIPBandwidthBytesPerSec: 64 * 1024, // 64 KiB/s
		VIPBandwidthBurstBytes:  32 * 1024, // 32 KiB burst
	})
	defer srv.FlushState()

	relayTS := httptest.NewServer(srv)
	defer relayTS.Close()
	gwTS := httptest.NewServer(srv.WebGateway())
	defer gwTS.Close()

	payload := bytes.Repeat([]byte("D"), 96*1024)
	pcID, _ := relayproto.GenerateIdentity("pc-web-bw")
	pcHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	})
	fakePC := startFakeWebPCWithClock(t, relayTS.URL, relayHost, token, pcID, pcHandler, func() time.Time { return now })
	defer fakePC.close()

	sess := performFullWebLogin(t, gwTS.URL, webHost, token, pcID, "PC-Web-BW", true, 1800, now)

	start := time.Now()
	req, _ := http.NewRequest(http.MethodGet, gwTS.URL+"/api/download-test", nil)
	req.Host = webHost
	req.AddCookie(sess.sessionCok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/download-test: %v", err)
	}
	got, rerr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	elapsed := time.Since(start)
	if rerr != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected download response: status=%d err=%v", resp.StatusCode, rerr)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("downloaded payload mismatch: got %d bytes, want %d", len(got), len(payload))
	}
	if elapsed < 550*time.Millisecond {
		t.Fatalf("expected WebGateway 96KiB download over 64KiB/s (32KiB burst) to be throttled (>=550ms), took only %v", elapsed)
	}
}

// TestBandwidthBucketSplitDirectionsAndCancelRefund verifies P1-4:
// 1. Up and down directions use independent buckets so heavy download never starves uplink control.
// 2. Context cancellation during wait refunds unconsumed debt so sibling connections are not penalized.
func TestBandwidthBucketSplitDirectionsAndCancelRefund(t *testing.T) {
	srv := NewRelayServer(ServerConfig{
		PublicHost:               "relay.test.local",
		AllowAnonymous:           true,
		FreeBandwidthBytesPerSec: 32 * 1024, // 32 KiB/s
		FreeBandwidthBurstBytes:  16 * 1024, // 16 KiB burst
	})
	defer srv.FlushState()

	// 1. Consume full downlink burst + put downlink in brief debt (4 KiB over -> ~125ms).
	// Simultaneously, an uplink control frame (1 KiB) MUST pass immediately (< 50ms) because buckets are split!
	if err := srv.waitBandwidth(context.Background(), "gh:50001", relayproto.TierFree, bwDirDown, 16*1024); err != nil {
		t.Fatalf("initial down burst failed: %v", err)
	}
	upStart := time.Now()
	if err := srv.waitBandwidth(context.Background(), "gh:50001", relayproto.TierFree, bwDirUp, 1024); err != nil {
		t.Fatalf("uplink wait failed: %v", err)
	}
	if upElapsed := time.Since(upStart); upElapsed > 100*time.Millisecond {
		t.Fatalf("heavy downlink must NOT starve independent uplink bucket, took %v", upElapsed)
	}

	// 2. Canceled huge request (1 MiB -> ~32s debt!) MUST refund debt immediately on ctx cancellation
	// so the next 4 KiB request on the SAME OwnerSub + direction completes immediately!
	cancelCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := srv.waitBandwidth(cancelCtx, "gh:50002", relayproto.TierFree, bwDirDown, 1<<20)
	if err == nil {
		t.Fatal("expected huge 1MiB wait under 20ms deadline to be canceled")
	}

	nextStart := time.Now()
	if err := srv.waitBandwidth(context.Background(), "gh:50002", relayproto.TierFree, bwDirDown, 4*1024); err != nil {
		t.Fatalf("subsequent wait after canceled transfer failed: %v", err)
	}
	if nextElapsed := time.Since(nextStart); nextElapsed > 150*time.Millisecond {
		t.Fatalf("canceled transfer debt was NOT refunded; subsequent 4KiB transfer waited %v", nextElapsed)
	}
}
