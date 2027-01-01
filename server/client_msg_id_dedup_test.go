package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func setupClientMsgIDTestServer(t *testing.T, convIDs ...string) (*agyManager, *http.ServeMux, uint32, time.Time) {
	t.Helper()
	setupIsolatedBrainEnv(t)
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	livePID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, _ := json.Marshal(SessionFile{PID: livePID, StartedAt: startedAt})
	if err := os.WriteFile(filepath.Join(sessionsDir(), "client-msg-dedup.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	nowISO := time.Now().UTC().Format(time.RFC3339)
	for _, cid := range convIDs {
		writeTestAgyTranscript(t, cid, []string{
			`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"hello"}`,
			`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"ready"}`,
		}, time.Now())
	}

	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(t.Context(), mux, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "" })
	if len(convIDs) > 0 {
		mgr.setBinding(agyBinding{
			WTPID:            livePID,
			ConversationID:   convIDs[0],
			SessionStartedAt: startedAt,
			Source:           "manual",
			UpdatedAt:        time.Now(),
		})
	}
	return mgr, mux, livePID, startedAt
}

func waitWSFrameMatching(t *testing.T, ctx context.Context, conn *websocket.Conn, match func(map[string]any) bool) map[string]any {
	t.Helper()
	for i := 0; i < 32; i++ {
		_, raw, rerr := conn.Read(ctx)
		if rerr != nil {
			t.Fatalf("ws read failed while waiting for expected frame: %v", rerr)
		}
		var frame map[string]any
		if json.Unmarshal(raw, &frame) == nil && match(frame) {
			return frame
		}
	}
	t.Fatal("exceeded 32 WS frames without matching expected control frame")
	return nil
}

func TestClientMsgID_ConcurrentWSSlowWriteAndHTTPFallbackDedup(t *testing.T) {
	convID := "aaaaaaaa-1111-2222-3333-444444444444"
	_, mux, livePID, _ := setupClientMsgIDTestServer(t, convID)

	var ptyCalls atomic.Int32
	enteredPTY := make(chan struct{}, 4)
	releasePTY := make(chan struct{})

	origDirect := directSendPromptFn
	t.Cleanup(func() { directSendPromptFn = origDirect })
	directSendPromptFn = func(pid uint32, text string, steer bool) error {
		ptyCalls.Add(1)
		select {
		case enteredPTY <- struct{}{}:
		default:
		}
		<-releasePTY
		return nil
	}

	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agy/chat?conversation_id=" + convID
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial failed: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")
	if _, _, rerr := conn.Read(ctx); rerr != nil {
		t.Fatalf("ws initial read failed: %v", rerr)
	}

	const msgID = "cm-ws-slow-http-fallback-01"
	wsFrame, _ := json.Marshal(map[string]any{
		"type":          "send",
		"text":          "排查 16:03 重复消息",
		"mode":          "steer",
		"client_msg_id": msgID,
	})
	if werr := conn.Write(ctx, websocket.MessageText, wsFrame); werr != nil {
		t.Fatalf("ws write failed: %v", werr)
	}

	select {
	case <-enteredPTY:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WS send to enter directSendPromptFn")
	}

	// Launch concurrent HTTP fallback with the exact same client_msg_id while WS is blocked in PTY write.
	var httpStatus int
	var httpResp map[string]any
	httpDone := make(chan struct{})
	go func() {
		defer close(httpDone)
		body, _ := json.Marshal(map[string]any{
			"pid":             livePID,
			"conversation_id": convID,
			"text":            "排查 16:03 重复消息",
			"mode":            "steer",
			"client_msg_id":   msgID,
		})
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/agy/send", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, derr := srv.Client().Do(req)
		if derr != nil {
			t.Errorf("http fallback request failed: %v", derr)
			return
		}
		defer resp.Body.Close()
		httpStatus = resp.StatusCode
		_ = json.NewDecoder(resp.Body).Decode(&httpResp)
	}()

	// Give the HTTP fallback time to hit Acquire and park on in_flight, confirming it stays blocked until releasePTY.
	select {
	case <-httpDone:
		t.Fatal("HTTP fallback returned prematurely before WS leader finished PTY write")
	case <-time.After(80 * time.Millisecond):
	}
	close(releasePTY)

	ack := waitWSFrameMatching(t, ctx, conn, func(f map[string]any) bool {
		return f["type"] == "send_ack" && f["client_msg_id"] == msgID
	})
	if ack["deduplicated"] == true {
		t.Fatalf("leader WS send_ack should not be marked deduplicated: %+v", ack)
	}

	select {
	case <-httpDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for HTTP fallback to complete")
	}
	if httpStatus != http.StatusOK {
		t.Fatalf("expected HTTP fallback 200 OK, got %d body=%+v", httpStatus, httpResp)
	}
	if httpResp["ok"] != true || httpResp["delivered"] != true || httpResp["deduplicated"] != true {
		t.Fatalf("expected HTTP fallback ok=true delivered=true deduplicated=true, got %+v", httpResp)
	}
	if got := ptyCalls.Load(); got != 1 {
		t.Fatalf("expected underlying PTY write to be called strictly 1 time, got %d", got)
	}

	// Post-completion replay within TTL must also be deduplicated without touching PTY.
	replayBody, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convID,
		"text":            "排查 16:03 重复消息",
		"client_msg_id":   msgID,
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(replayBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected TTL replay 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	var replayResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &replayResp); err != nil {
		t.Fatal(err)
	}
	if replayResp["ok"] != true || replayResp["deduplicated"] != true {
		t.Fatalf("expected TTL replay deduplicated=true, got %+v", replayResp)
	}
	if got := ptyCalls.Load(); got != 1 {
		t.Fatalf("expected PTY calls to remain 1 after TTL replay, got %d", got)
	}
}

func TestClientMsgID_ConcurrentHTTPAndWSReconnectDedup(t *testing.T) {
	convID := "bbbbbbbb-1111-2222-3333-444444444444"
	_, mux, livePID, _ := setupClientMsgIDTestServer(t, convID)

	var ptyCalls atomic.Int32
	enteredPTY := make(chan struct{}, 4)
	releasePTY := make(chan struct{})

	origDirect := directSendPromptFn
	t.Cleanup(func() { directSendPromptFn = origDirect })
	directSendPromptFn = func(pid uint32, text string, steer bool) error {
		ptyCalls.Add(1)
		select {
		case enteredPTY <- struct{}{}:
		default:
		}
		<-releasePTY
		return nil
	}

	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agy/chat?conversation_id=" + convID
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial failed: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")
	if _, _, rerr := conn.Read(ctx); rerr != nil {
		t.Fatalf("ws initial read failed: %v", rerr)
	}

	const msgID = "cm-http-leader-ws-waiter-01"
	httpDone := make(chan struct{})
	go func() {
		defer close(httpDone)
		body, _ := json.Marshal(map[string]any{
			"pid":             livePID,
			"conversation_id": convID,
			"text":            "HTTP 先到达",
			"client_msg_id":   msgID,
		})
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/agy/send", bytes.NewReader(body))
		resp, derr := srv.Client().Do(req)
		if derr != nil {
			t.Errorf("http leader failed: %v", derr)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("http leader expected 200, got %d", resp.StatusCode)
		}
	}()

	select {
	case <-enteredPTY:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for HTTP leader to enter PTY")
	}

	wsFrame, _ := json.Marshal(map[string]any{
		"type":          "send",
		"text":          "HTTP 先到达",
		"client_msg_id": msgID,
	})
	if werr := conn.Write(ctx, websocket.MessageText, wsFrame); werr != nil {
		t.Fatalf("ws write failed: %v", werr)
	}
	time.Sleep(60 * time.Millisecond)
	close(releasePTY)

	ack := waitWSFrameMatching(t, ctx, conn, func(f map[string]any) bool {
		return f["type"] == "send_ack" && f["client_msg_id"] == msgID
	})
	if ack["deduplicated"] != true {
		t.Fatalf("expected waiter WS send_ack to have deduplicated=true, got %+v", ack)
	}

	select {
	case <-httpDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for HTTP leader")
	}
	if got := ptyCalls.Load(); got != 1 {
		t.Fatalf("expected PTY write strictly once, got %d", got)
	}
}

func TestClientMsgID_HTTPLeaderCancelDoesNotKillWSWorker(t *testing.T) {
	convID := "22222222-1111-2222-3333-444444444444"
	mgr, mux, livePID, _ := setupClientMsgIDTestServer(t, convID)

	var ptyCalls atomic.Int32
	origDirect := directSendPromptFn
	t.Cleanup(func() { directSendPromptFn = origDirect })
	directSendPromptFn = func(pid uint32, text string, steer bool) error {
		ptyCalls.Add(1)
		return nil
	}

	// Block leader inside waitPendingLaunch so HTTP client can cancel its request context pre-write.
	launchDone := make(chan struct{})
	mgr.mu.Lock()
	mgr.pendingLaunch[livePID] = launchDone
	mgr.mu.Unlock()
	t.Cleanup(func() {
		mgr.mu.Lock()
		if ch, ok := mgr.pendingLaunch[livePID]; ok && ch == launchDone {
			delete(mgr.pendingLaunch, livePID)
			close(launchDone)
		}
		mgr.mu.Unlock()
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agy/chat?conversation_id=" + convID
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial failed: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")
	if _, _, rerr := conn.Read(ctx); rerr != nil {
		t.Fatalf("ws initial read failed: %v", rerr)
	}

	const msgID = "cm-http-cancel-ws-survives"
	httpCtx, cancelHTTP := context.WithCancel(ctx)
	httpDone := make(chan struct{})
	go func() {
		defer close(httpDone)
		body, _ := json.Marshal(map[string]any{
			"pid":             livePID,
			"conversation_id": convID,
			"text":            "launch canceled test",
			"client_msg_id":   msgID,
		})
		req, _ := http.NewRequestWithContext(httpCtx, http.MethodPost, srv.URL+"/api/agy/send", bytes.NewReader(body))
		resp, derr := srv.Client().Do(req)
		if derr == nil && resp != nil {
			resp.Body.Close()
		}
	}()

	// Wait until HTTP leader owns the dedup slot.
	deadline := time.Now().Add(2 * time.Second)
	for mgr.getClientMsgDedup().Len() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for HTTP leader to claim dedup slot")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Send same client_msg_id over WS so WS send worker parks as waiter on HTTP leader.
	wsFrame1, _ := json.Marshal(map[string]any{
		"type":          "send",
		"text":          "launch canceled test",
		"client_msg_id": msgID,
	})
	if werr := conn.Write(ctx, websocket.MessageText, wsFrame1); werr != nil {
		t.Fatalf("ws write 1 failed: %v", werr)
	}
	time.Sleep(40 * time.Millisecond)

	// Cancel HTTP leader (pre-write context.Canceled); WS worker MUST emit send_error and STAY ALIVE!
	cancelHTTP()
	select {
	case <-httpDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for canceled HTTP request")
	}

	errFrame := waitWSFrameMatching(t, ctx, conn, func(f map[string]any) bool {
		return f["type"] == "send_error" && f["client_msg_id"] == msgID
	})
	if errFrame["code"] != "send_failed" {
		t.Fatalf("expected send_failed on WS waiter after HTTP leader cancel, got %+v", errFrame)
	}

	// Release pendingLaunch and verify the SAME WS connection's send worker is still healthy!
	mgr.mu.Lock()
	delete(mgr.pendingLaunch, livePID)
	close(launchDone)
	mgr.mu.Unlock()

	wsFrame2, _ := json.Marshal(map[string]any{
		"type":          "send",
		"text":          "after cancel still alive",
		"client_msg_id": "cm-ws-follow-up-ok",
	})
	if werr := conn.Write(ctx, websocket.MessageText, wsFrame2); werr != nil {
		t.Fatalf("ws write 2 failed: %v", werr)
	}
	ack := waitWSFrameMatching(t, ctx, conn, func(f map[string]any) bool {
		return f["type"] == "send_ack" && f["client_msg_id"] == "cm-ws-follow-up-ok"
	})
	if ack["deduplicated"] == true {
		t.Fatalf("fresh follow-up WS send must not be marked deduplicated: %+v", ack)
	}
	if got := ptyCalls.Load(); got != 1 {
		t.Fatalf("expected strictly 1 PTY write (only follow-up), got %d", got)
	}
}

func TestClientMsgID_PreWriteFailureReleasesKeyForRetry(t *testing.T) {
	convID := "cccccccc-1111-2222-3333-444444444444"
	mgr, mux, livePID, _ := setupClientMsgIDTestServer(t, convID)

	var ptyCalls atomic.Int32
	var failPreWrite atomic.Bool

	origDirect := directSendPromptFn
	t.Cleanup(func() { directSendPromptFn = origDirect })
	directSendPromptFn = func(pid uint32, text string, steer bool) error {
		ptyCalls.Add(1)
		if failPreWrite.Load() {
			return errors.New("连接终端 broker 失败: connection refused")
		}
		return nil
	}

	// 1. pending_auth_prompt (409) is a definite pre-write failure -> must release key for retry.
	mgr.authPrompts.OpenBrokerEvent(livePID, PendingAuthPrompt{
		Kind:      "pty_secret",
		Title:     "Password",
		EchoState: "disabled",
	})
	const authMsgID = "cm-retry-after-auth"
	body1, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convID,
		"text":            "认证后重试",
		"client_msg_id":   authMsgID,
	})
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(body1)))
	if rec1.Code != http.StatusConflict {
		t.Fatalf("expected 409 pending_auth_prompt, got %d: %s", rec1.Code, rec1.Body.String())
	}
	if ptyCalls.Load() != 0 {
		t.Fatalf("expected 0 PTY calls during pending_auth_prompt, got %d", ptyCalls.Load())
	}

	// Dismiss auth prompt and retry with the EXACT SAME client_msg_id -> must succeed!
	mgr.authPrompts.ClearBrokerEvent(livePID)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(body1)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected retry after auth clear to succeed 200, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var resp2 map[string]any
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if resp2["deduplicated"] == true {
		t.Fatalf("retry after pre-write failure should execute fresh, not deduplicated: %+v", resp2)
	}
	if ptyCalls.Load() != 1 {
		t.Fatalf("expected 1 PTY call after retry, got %d", ptyCalls.Load())
	}

	// 2. Definite pre-write broker dial failure (not ErrBrokerAckTimeout) -> releases key for retry.
	failPreWrite.Store(true)
	const dialMsgID = "cm-retry-after-dial-err"
	bodyDial, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convID,
		"text":            "重连后重试",
		"client_msg_id":   dialMsgID,
	})
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(bodyDial)))
	if rec3.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on pre-write broker error, got %d", rec3.Code)
	}
	failPreWrite.Store(false)
	rec4 := httptest.NewRecorder()
	mux.ServeHTTP(rec4, httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(bodyDial)))
	if rec4.Code != http.StatusOK {
		t.Fatalf("expected retry after pre-write dial error to succeed 200, got %d: %s", rec4.Code, rec4.Body.String())
	}
	if ptyCalls.Load() != 3 {
		t.Fatalf("expected 3 total PTY attempts (1 auth-retry + 1 dial-fail + 1 dial-retry), got %d", ptyCalls.Load())
	}
}

func TestClientMsgID_UncertainAckTimeoutBlocksSecondWriteAcrossWSAndHTTP(t *testing.T) {
	convID := "dddddddd-1111-2222-3333-444444444444"
	_, mux, livePID, _ := setupClientMsgIDTestServer(t, convID)

	var ptyCalls atomic.Int32
	entered := make(chan struct{}, 2)
	release := make(chan struct{})

	origDirect := directSendPromptFn
	t.Cleanup(func() { directSendPromptFn = origDirect })
	directSendPromptFn = func(pid uint32, text string, steer bool) error {
		ptyCalls.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return fmt.Errorf("%w: simulated ack barrier timeout", ErrBrokerAckTimeout)
	}

	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agy/chat?conversation_id=" + convID
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial failed: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")
	if _, _, rerr := conn.Read(ctx); rerr != nil {
		t.Fatalf("ws initial read failed: %v", rerr)
	}

	const msgID = "cm-uncertain-ack-timeout-ws-http"
	wsFrame, _ := json.Marshal(map[string]any{
		"type":          "send",
		"text":          "不可重复执行",
		"client_msg_id": msgID,
	})
	if werr := conn.Write(ctx, websocket.MessageText, wsFrame); werr != nil {
		t.Fatalf("ws write failed: %v", werr)
	}

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WS leader to enter PTY")
	}

	body, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convID,
		"text":            "不可重复执行",
		"client_msg_id":   msgID,
	})
	var httpStatus int
	httpDone := make(chan struct{})
	go func() {
		defer close(httpDone)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/agy/send", bytes.NewReader(body))
		resp, derr := srv.Client().Do(req)
		if derr != nil {
			t.Errorf("http fallback failed: %v", derr)
			return
		}
		defer resp.Body.Close()
		httpStatus = resp.StatusCode
	}()

	time.Sleep(60 * time.Millisecond)
	close(release)

	errFrame := waitWSFrameMatching(t, ctx, conn, func(f map[string]any) bool {
		return f["type"] == "send_error" && f["client_msg_id"] == msgID
	})
	if errFrame["code"] != "send_failed" {
		t.Fatalf("expected send_failed on WS leader ack timeout, got %+v", errFrame)
	}
	select {
	case <-httpDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for HTTP fallback after ack timeout")
	}

	// Subsequent retry within TTL must ALSO refuse to invoke PTY a second time.
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(body)))

	if got := ptyCalls.Load(); got != 1 {
		t.Fatalf("ErrBrokerAckTimeout MUST seal client_msg_id and prevent any second PTY write, got %d calls", got)
	}
	if httpStatus != http.StatusBadGateway || rec3.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 uncertain ack timeout error on fallback & replay, got %d/%d", httpStatus, rec3.Code)
	}
}

func TestClientMsgID_CrossSessionIsolationLegacyAndLengthLimit(t *testing.T) {
	convA := "eeeeeeee-1111-2222-3333-444444444444"
	convB := "ffffffff-1111-2222-3333-444444444444"
	mgr, mux, livePID, startedAt := setupClientMsgIDTestServer(t, convA, convB)

	var ptyCalls atomic.Int32
	origDirect := directSendPromptFn
	t.Cleanup(func() { directSendPromptFn = origDirect })
	directSendPromptFn = func(pid uint32, text string, steer bool) error {
		ptyCalls.Add(1)
		return nil
	}

	// 1. Send with sharedID on convA.
	const sharedID = "cm-same-id-across-sessions"
	bodyA, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convA,
		"text":            "msg A",
		"client_msg_id":   sharedID,
	})
	recA := httptest.NewRecorder()
	mux.ServeHTTP(recA, httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(bodyA)))
	if recA.Code != http.StatusOK {
		t.Fatalf("convA send failed: %d %s", recA.Code, recA.Body.String())
	}

	// Rebind tab to convB and send with the EXACT SAME sharedID -> must NOT collide!
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convB,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})
	bodyB, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convB,
		"text":            "msg B",
		"client_msg_id":   sharedID,
	})
	recB := httptest.NewRecorder()
	mux.ServeHTTP(recB, httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(bodyB)))
	if recB.Code != http.StatusOK {
		t.Fatalf("convB send failed: %d %s", recB.Code, recB.Body.String())
	}
	var respB map[string]any
	_ = json.Unmarshal(recB.Body.Bytes(), &respB)
	if respB["deduplicated"] == true {
		t.Fatalf("same client_msg_id on a different session MUST NOT be deduplicated: %+v", respB)
	}
	if ptyCalls.Load() != 2 {
		t.Fatalf("expected 2 independent PTY writes across convA and convB, got %d", ptyCalls.Load())
	}

	// 2. Legacy caller omitting client_msg_id must never be deduplicated.
	legacyBody, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convB,
		"text":            "legacy repeat",
	})
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(legacyBody)))
		if rec.Code != http.StatusOK {
			t.Fatalf("legacy send #%d failed: %d", i+1, rec.Code)
		}
	}
	if ptyCalls.Load() != 4 {
		t.Fatalf("expected 4 total PTY calls after 2 legacy sends, got %d", ptyCalls.Load())
	}

	// 3. client_msg_id > 128 chars must be rejected with 400 without touching PTY.
	tooLongBody, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convB,
		"text":            "too long id",
		"client_msg_id":   strings.Repeat("x", clientMsgIDMaxLen+1),
	})
	recLong := httptest.NewRecorder()
	mux.ServeHTTP(recLong, httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(tooLongBody)))
	if recLong.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >128 char client_msg_id, got %d", recLong.Code)
	}
	if ptyCalls.Load() != 4 {
		t.Fatalf("over-length client_msg_id must not reach PTY, got %d", ptyCalls.Load())
	}
}

func TestClientMsgID_StoreTTLExpiryLRUEvictionAndOverflowProtection(t *testing.T) {
	now := time.Date(2027, 1, 1, 16, 0, 0, 0, time.UTC)
	store := newClientMsgDedupStore(3, 5*time.Minute)
	store.nowFn = func() time.Time { return now }

	// Fill 3 completed entries (exact capacity = 3; Complete must NOT evict at len == maxEntries!).
	for i, id := range []string{"id-1", "id-2", "id-3"} {
		claim, _, err, hit := store.Acquire(t.Context(), "conv-1", 100, id)
		if err != nil || hit || !claim.IsLeader {
			t.Fatalf("acquire %s failed: hit=%v err=%v", id, hit, err)
		}
		claim.Complete(nil, false, clientMsgDedupResult{PID: 100, ConversationID: "conv-1", Delivered: true})
		// Duplicate Complete call must be a safe no-op (no double-close panic).
		claim.Complete(nil, false, clientMsgDedupResult{PID: 100, ConversationID: "conv-1", Delivered: true})
		now = now.Add(time.Duration(i+1) * time.Second)
	}
	if store.Len() != 3 {
		t.Fatalf("expected exact len=3 without premature off-by-one eviction, got %d", store.Len())
	}

	// Touch id-1 so id-2 becomes the LRU victim.
	_, _, err, hit := store.Acquire(t.Context(), "conv-1", 100, "id-1")
	if err != nil || !hit {
		t.Fatalf("expected id-1 cache hit, got hit=%v err=%v", hit, err)
	}

	// Insert id-4 while keeping it in_flight -> must evict id-2 (not id-1 or in_flight id-4).
	claim4, _, err, hit := store.Acquire(t.Context(), "conv-1", 100, "id-4")
	if err != nil || hit || !claim4.IsLeader {
		t.Fatalf("acquire id-4 failed: hit=%v err=%v", hit, err)
	}
	if store.Len() != 3 {
		t.Fatalf("expected bounded len=3 after LRU eviction, got %d", store.Len())
	}

	// Waiter with canceled context on in_flight id-4 must return DeadlineExceeded without releasing id-4.
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancelWait()
	_, _, werr, whit := store.Acquire(waitCtx, "conv-1", 100, "id-4")
	if !whit || !errors.Is(werr, context.DeadlineExceeded) {
		t.Fatalf("expected waiter timeout hit=true err=DeadlineExceeded, got hit=%v err=%v", whit, werr)
	}

	// Complete id-4; id-2 was evicted so acquiring id-2 again wins leadership.
	claim4.Complete(nil, false, clientMsgDedupResult{PID: 100, ConversationID: "conv-1", Delivered: true})
	claim2Again, _, err, hit := store.Acquire(t.Context(), "conv-1", 100, "id-2")
	if err != nil || hit || !claim2Again.IsLeader {
		t.Fatalf("expected evicted id-2 to acquire fresh leadership, got hit=%v err=%v", hit, err)
	}
	claim2Again.Complete(nil, false, clientMsgDedupResult{PID: 100, ConversationID: "conv-1", Delivered: true})

	// Advance past TTL -> id-4 expires and can be re-acquired cleanly.
	now = now.Add(6 * time.Minute)
	claim4Expired, _, err, hit := store.Acquire(t.Context(), "conv-1", 100, "id-4")
	if err != nil || hit || !claim4Expired.IsLeader {
		t.Fatalf("expected expired id-4 to acquire fresh leadership after TTL, got hit=%v err=%v", hit, err)
	}
	claim4Expired.Complete(nil, false, clientMsgDedupResult{PID: 100, ConversationID: "conv-1", Delivered: true})

	// P0-1 regression: when all slots are in_flight (len > maxEntries), completing an entry
	// (including uncertain ErrBrokerAckTimeout) MUST NOT evict the freshly completed entry itself!
	tiny := newClientMsgDedupStore(1, 5*time.Minute)
	tiny.nowFn = func() time.Time { return now }
	cA, _, errA, hitA := tiny.Acquire(t.Context(), "conv-1", 100, "in-flight-a")
	cB, _, errB, hitB := tiny.Acquire(t.Context(), "conv-1", 100, "in-flight-b")
	if errA != nil || hitA || !cA.IsLeader || errB != nil || hitB || !cB.IsLeader {
		t.Fatalf("expected both concurrent in_flight claims to acquire, got a=(%v,%v) b=(%v,%v)", hitA, errA, hitB, errB)
	}
	cA.Complete(ErrBrokerAckTimeout, true, clientMsgDedupResult{PID: 100, ConversationID: "conv-1"})
	// Immediately retrying in-flight-a MUST hit the sealed uncertain entry, never start a second write!
	_, _, hitErrA, hitAgainA := tiny.Acquire(t.Context(), "conv-1", 100, "in-flight-a")
	if !hitAgainA || !errors.Is(hitErrA, ErrBrokerAckTimeout) {
		t.Fatalf("freshly sealed uncertain entry was evicted by overflow! hit=%v err=%v", hitAgainA, hitErrA)
	}
	cB.Complete(nil, false, clientMsgDedupResult{PID: 100, ConversationID: "conv-1", Delivered: true})

	// AbortIfPending panic path: waiter wakes up with error and key is released for subsequent retry.
	pStore := newClientMsgDedupStore(8, 5*time.Minute)
	pClaim, _, _, _ := pStore.Acquire(t.Context(), "conv-1", 100, "panic-id")
	waiterErrCh := make(chan error, 1)
	go func() {
		_, _, werr, _ := pStore.Acquire(t.Context(), "conv-1", 100, "panic-id")
		waiterErrCh <- werr
	}()
	time.Sleep(30 * time.Millisecond)
	func() {
		defer func() { _ = recover() }()
		defer pClaim.AbortIfPending(errors.New("leader panicked"))
		panic("boom")
	}()
	select {
	case werr := <-waiterErrCh:
		if werr == nil {
			t.Fatal("expected waiter to receive error after leader panic abort")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter hung after leader panic")
	}
	retryClaim, _, rerr, rhit := pStore.Acquire(t.Context(), "conv-1", 100, "panic-id")
	if rerr != nil || rhit || !retryClaim.IsLeader {
		t.Fatalf("expected panic-aborted key to be released for retry, got hit=%v err=%v", rhit, rerr)
	}
	retryClaim.Complete(nil, false, clientMsgDedupResult{PID: 100, ConversationID: "conv-1", Delivered: true})
}

func TestClientMsgID_HighConcurrencyRaceStress(t *testing.T) {
	store := newClientMsgDedupStore(64, 5*time.Minute)
	var leaderWins atomic.Int32
	const goroutines = 24
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			claim, res, err, hit := store.Acquire(t.Context(), "conv-stress", 999, "cm-same-burst")
			if err != nil {
				t.Errorf("unexpected acquire error: %v", err)
				return
			}
			if !hit && claim.IsLeader {
				leaderWins.Add(1)
				time.Sleep(25 * time.Millisecond)
				claim.Complete(nil, false, clientMsgDedupResult{PID: 999, ConversationID: "conv-stress", Delivered: true})
				return
			}
			if !hit || !res.Delivered {
				t.Errorf("expected waiter/replay hit with Delivered=true, got hit=%v res=%+v", hit, res)
			}
		}()
	}
	wg.Wait()
	if got := leaderWins.Load(); got != 1 {
		t.Fatalf("expected strictly 1 leader across %d concurrent goroutines, got %d", goroutines, got)
	}
}

func TestClientMsgID_SendPathReadsCachedTranscriptCountWithoutDiskParse(t *testing.T) {
	convID := "12345678-1111-2222-3333-444444444444"
	mgr, mux, livePID, _ := setupClientMsgIDTestServer(t, convID)

	// Warm RAM transcriptCache, then remove the file on disk so any synchronous disk re-parse fails.
	if _, err := mgr.getParsedTranscript(convID); err != nil {
		t.Fatalf("warm transcript parse failed: %v", err)
	}
	if got := mgr.cachedTranscriptItemCount(convID); got != 2 {
		t.Fatalf("expected cached item count 2, got %d", got)
	}

	origDirect := directSendPromptFn
	t.Cleanup(func() { directSendPromptFn = origDirect })
	var gotText string
	directSendPromptFn = func(pid uint32, text string, steer bool) error {
		gotText = text
		return nil
	}

	// Ensure resolveActiveAliasTargetsFn is NOT invoked for normal messages without '@'.
	origAlias := resolveActiveAliasTargetsFn
	t.Cleanup(func() { resolveActiveAliasTargetsFn = origAlias })
	var aliasCalls atomic.Int32
	resolveActiveAliasTargetsFn = func(m *agyManager, getCachedTitle func(uint32) string) []sessionAliasTarget {
		aliasCalls.Add(1)
		return nil
	}

	_, tp := resolveSessionPath(convID)
	if err := os.Remove(tp); err != nil {
		t.Fatalf("remove transcript failed: %v", err)
	}

	body, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convID,
		"text":            "普通无艾特消息",
		"client_msg_id":   "cm-fast-path-1",
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on fast send path, got %d: %s", rec.Code, rec.Body.String())
	}
	if gotText != "普通无艾特消息" {
		t.Fatalf("unexpected delivered text: %q", gotText)
	}
	if aliasCalls.Load() != 0 {
		t.Fatalf("expected 0 alias scans for message without '@', got %d", aliasCalls.Load())
	}
	if got := mgr.cachedTranscriptItemCount(convID); got != 2 {
		t.Fatalf("expected RAM cache count to remain 2, got %d", got)
	}

	// Verify metaCache fallback works when transcriptCache is cold.
	mgr.mu.Lock()
	delete(mgr.transcriptCache, convID)
	mgr.metaCache[convID] = cachedMeta{summary: AgyConversationSummary{MessageCount: 17}}
	mgr.mu.Unlock()
	if got := mgr.cachedTranscriptItemCount(convID); got != 17 {
		t.Fatalf("expected metaCache RAM fallback item count 17, got %d", got)
	}

	// Verify completely cold RAM caches return -1 (unknown baseline) instead of faking 0.
	mgr.mu.Lock()
	delete(mgr.metaCache, convID)
	mgr.mu.Unlock()
	if got := mgr.cachedTranscriptItemCount(convID); got != -1 {
		t.Fatalf("expected cold RAM cache to return -1 (unknown baseline), got %d", got)
	}
}

func TestClientMsgID_BlankTabPromotionMigratesKeyWithoutDoubleWrite(t *testing.T) {
	now := time.Date(2027, 1, 1, 17, 0, 0, 0, time.UTC)
	store := newClientMsgDedupStore(64, 5*time.Minute)
	store.nowFn = func() time.Time { return now }

	// Scenario A: blank tab ({convID:"", wtPID:100}) acquires in_flight, then tab binds
	// to conv-bound-1 before HTTP fallback arrives -> must wait on leader & migrate key!
	leaderClaim, _, err, hit := store.Acquire(t.Context(), "", 100, "cm-blank-promote-1")
	if err != nil || hit || !leaderClaim.IsLeader {
		t.Fatalf("blank leader acquire failed: hit=%v err=%v", hit, err)
	}
	waiterDone := make(chan struct{})
	var waiterRes clientMsgDedupResult
	var waiterErr error
	var waiterHit bool
	go func() {
		defer close(waiterDone)
		_, waiterRes, waiterErr, waiterHit = store.Acquire(t.Context(), "conv-bound-1", 100, "cm-blank-promote-1")
	}()
	// Confirm waiter is blocked while blank leader is still in_flight.
	select {
	case <-waiterDone:
		t.Fatal("bound waiter returned before blank leader completed")
	case <-time.After(40 * time.Millisecond):
	}
	leaderClaim.Complete(nil, false, clientMsgDedupResult{PID: 100, ConversationID: "", Delivered: true})
	select {
	case <-waiterDone:
	case <-time.After(2 * time.Second):
		t.Fatal("bound waiter hung after blank leader completed")
	}
	if !waiterHit || waiterErr != nil || !waiterRes.Delivered {
		t.Fatalf("expected migrated waiter hit Delivered=true, got hit=%v err=%v res=%+v", waiterHit, waiterErr, waiterRes)
	}
	// Subsequent replay on conv-bound-1 must hit the migrated key directly.
	_, replayRes, replayErr, replayHit := store.Acquire(t.Context(), "conv-bound-1", 100, "cm-blank-promote-1")
	if !replayHit || replayErr != nil || !replayRes.Delivered {
		t.Fatalf("expected replay on migrated bound key to hit, got hit=%v err=%v res=%+v", replayHit, replayErr, replayRes)
	}

	// Scenario B: blank tab already completed within TTL, then conv-bound-2 arrives -> migrates & deduplicates.
	c2, _, err2, hit2 := store.Acquire(t.Context(), "", 200, "cm-blank-promote-2")
	if err2 != nil || hit2 || !c2.IsLeader {
		t.Fatalf("scenario B leader acquire failed: hit=%v err=%v", hit2, err2)
	}
	c2.Complete(nil, false, clientMsgDedupResult{PID: 200, ConversationID: "", Delivered: true})
	_, res2, err2b, hit2b := store.Acquire(t.Context(), "conv-bound-2", 200, "cm-blank-promote-2")
	if !hit2b || err2b != nil || !res2.Delivered {
		t.Fatalf("expected post-complete blank->bound migration hit, got hit=%v err=%v res=%+v", hit2b, err2b, res2)
	}

	// Scenario C: blank tab migrated mid-flight whose leader then fails pre-write
	// MUST delete the migrated key (zero map/LRU residue) and allow subsequent retry!
	c3, _, err3, hit3 := store.Acquire(t.Context(), "", 250, "cm-blank-fail-clean")
	if err3 != nil || hit3 || !c3.IsLeader {
		t.Fatalf("scenario C leader acquire failed: hit=%v err=%v", hit3, err3)
	}
	w3Done := make(chan error, 1)
	go func() {
		_, _, werr, _ := store.Acquire(t.Context(), "conv-fail-250", 250, "cm-blank-fail-clean")
		w3Done <- werr
	}()
	time.Sleep(30 * time.Millisecond)
	c3.Complete(errors.New("pre-write fail"), false, clientMsgDedupResult{})
	select {
	case werr := <-w3Done:
		if werr == nil {
			t.Fatal("expected migrated waiter to receive pre-write error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("migrated waiter hung after pre-write failure")
	}
	// Migrated entry must have been completely removed so retry wins fresh leadership!
	c3Retry, _, err3r, hit3r := store.Acquire(t.Context(), "conv-fail-250", 250, "cm-blank-fail-clean")
	if err3r != nil || hit3r || !c3Retry.IsLeader {
		t.Fatalf("expected migrated pre-write failure to release key cleanly, got hit=%v err=%v", hit3r, err3r)
	}
	c3Retry.Complete(nil, false, clientMsgDedupResult{PID: 250, ConversationID: "conv-fail-250", Delivered: true})

	// Scenario D: bound conv-A on same PID must NEVER falsely match bound conv-B.
	cA, _, errA, hitA := store.Acquire(t.Context(), "conv-A", 300, "cm-bound-isolated")
	if errA != nil || hitA || !cA.IsLeader {
		t.Fatalf("conv-A acquire failed: hit=%v err=%v", hitA, errA)
	}
	cA.Complete(nil, false, clientMsgDedupResult{PID: 300, ConversationID: "conv-A", Delivered: true})
	cB, _, errB, hitB := store.Acquire(t.Context(), "conv-B", 300, "cm-bound-isolated")
	if errB != nil || hitB || !cB.IsLeader {
		t.Fatalf("conv-B must not collide with conv-A on same wtPID, got hit=%v err=%v", hitB, errB)
	}
	cB.Complete(nil, false, clientMsgDedupResult{PID: 300, ConversationID: "conv-B", Delivered: true})
}

func TestClientMsgID_RejectsASCIIControlChars(t *testing.T) {
	convID := "33333333-1111-2222-3333-444444444444"
	_, mux, livePID, _ := setupClientMsgIDTestServer(t, convID)

	var ptyCalls atomic.Int32
	origDirect := directSendPromptFn
	t.Cleanup(func() { directSendPromptFn = origDirect })
	directSendPromptFn = func(pid uint32, text string, steer bool) error {
		ptyCalls.Add(1)
		return nil
	}

	badIDs := []string{
		"cm-\x00null",
		"cm-line\nbreak",
		"cm-cr\rbreak",
		"cm-esc\x1bseq",
		"cm-del\x7fchar",
	}
	for _, bad := range badIDs {
		if _, err := normalizeClientMsgID(bad); !errors.Is(err, errClientMsgIDInvalidChars) {
			t.Fatalf("expected errClientMsgIDInvalidChars for %q, got %v", bad, err)
		}
		body, _ := json.Marshal(map[string]any{
			"pid":             livePID,
			"conversation_id": convID,
			"text":            "bad id test",
			"client_msg_id":   bad,
		})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for control-char client_msg_id %q, got %d", bad, rec.Code)
		}
	}
	if ptyCalls.Load() != 0 {
		t.Fatalf("control-char client_msg_id must never reach PTY, got %d", ptyCalls.Load())
	}
}

func TestClientMsgID_ColdCacheGraceGuardPreventsPrematureQueueDrain(t *testing.T) {
	setupIsolatedBrainEnv(t)
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	convID := "44444444-1111-2222-3333-444444444444"
	livePID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, _ := json.Marshal(SessionFile{PID: livePID, StartedAt: startedAt})
	if err := os.WriteFile(filepath.Join(sessionsDir(), "cold-grace.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	nowISO := time.Now().UTC().Format(time.RFC3339)
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"完成"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"已完成"}`,
	}, time.Now())

	var drained atomic.Int32
	origQueueSend := queueSendPromptFn
	t.Cleanup(func() { queueSendPromptFn = origQueueSend })
	queueSendPromptFn = func(pid uint32, text string, steer bool) error {
		drained.Add(1)
		return nil
	}

	bgCtx, stopBG := context.WithCancel(t.Context())
	stopBG()
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(bgCtx, mux, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "" })
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})

	// Ensure RAM caches are completely cold -> cachedTranscriptItemCount returns -1.
	mgr.mu.Lock()
	delete(mgr.transcriptCache, convID)
	delete(mgr.metaCache, convID)
	mgr.mu.Unlock()
	if got := mgr.cachedTranscriptItemCount(convID); got != -1 {
		t.Fatalf("expected cold cachedTranscriptItemCount=-1, got %d", got)
	}

	// Simulate direct send completion with cold baseline (-1) + a queued follow-up prompt.
	h := mgr.queues.BeginDirectSend(convID, livePID)
	mgr.queues.EndDirectSend(h, -1, true)
	if _, _, err := mgr.queues.Enqueue(convID, livePID, "queued follow-up", ""); err != nil {
		t.Fatal(err)
	}

	// Rewind dispatch timestamp to 4s ago (> 3s cooldown, < 15s grace).
	// On-disk transcript already has 2 items: old bug with totalItems=0 would satisfy
	// curTotalItems(2) > 0 and prematurely fire! With totalItems=-1 it MUST hold off.
	key := "conv:" + convID
	mgr.queues.mu.Lock()
	tr := mgr.queues.dispatch[key]
	tr.at = time.Now().Add(-4 * time.Second)
	mgr.queues.dispatch[key] = tr
	mgr.queues.mu.Unlock()

	if n := mgr.queues.DrainOnce(mgr, func(uint32) string { return "" }); n != 0 || drained.Load() != 0 {
		t.Fatalf("cold baseline (-1) MUST block DrainOnce during queueDispatchGrace, got n=%d drained=%d", n, drained.Load())
	}

	// Once past queueDispatchGrace (16s), DrainOnce must dispatch cleanly.
	mgr.queues.mu.Lock()
	tr = mgr.queues.dispatch[key]
	tr.at = time.Now().Add(-(queueDispatchGrace + time.Second))
	mgr.queues.dispatch[key] = tr
	mgr.queues.mu.Unlock()

	if n := mgr.queues.DrainOnce(mgr, func(uint32) string { return "" }); n != 1 || drained.Load() != 1 {
		cid, bpid, hookRun := mgr.resolveBindingFast(convID, 0, func(uint32) string { return "" })
		parsed, perr := mgr.getParsedTranscript(convID)
		t.Fatalf("expected DrainOnce to dispatch once queueDispatchGrace expires, got n=%d drained=%d (cid=%s bpid=%d hook=%q parsedState=%q parsedReason=%q items=%d perr=%v qlen=%d)",
			n, drained.Load(), cid, bpid, hookRun, parsed.runState, parsed.stateReason, len(parsed.items), perr, mgr.queues.CountReadOnly(convID, livePID))
	}
}

func TestResolveCanonicalWithAncestors_UNCPathEarlyStopFailClosed(t *testing.T) {
	uncPath := `\\untrusted-server\share\nonexistent\secret.txt`
	if got := resolveCanonicalWithAncestors(uncPath); got != "" {
		t.Fatalf("expected UNC path early stop to return empty string, got %q", got)
	}
	if !isBlockedDownloadFile(uncPath) {
		t.Fatalf("expected UNC path to be fail-closed blocked")
	}
}
