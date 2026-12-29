package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestVoiceSubagentBridgeSecurityAndRoundTrip(t *testing.T) {
	workDir := t.TempDir()
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: false}, nil, nil)
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{
			WTPID:          2404,
			ConversationID: "conv-agy-1",
			Provider:       "agy",
			Title:          "iFlyTerm Main",
			Cwd:            workDir,
			RunState:       stateIdle,
		}}
	}
	var bootDispatched sync.WaitGroup
	bootDispatched.Add(1)
	var bootPrompt string
	var bootMu sync.Mutex
	vc.dispatchFn = func(ctx context.Context, targetCID string, targetPID uint32, text string, enqueueIfBusy bool, targetState string) (string, error) {
		bootMu.Lock()
		if bootPrompt == "" {
			bootPrompt = text
			bootDispatched.Done()
		}
		bootMu.Unlock()
		return "direct", nil
	}

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

	// 1. Start session in Plan B (agy_subagent) mode.
	startReq := httptest.NewRequest(http.MethodPost, "/api/voice/session/start", strings.NewReader(`{
		"voice_session_id":"vs-planb-1",
		"focus_wt_pid":2404,
		"mode":"brainstorm",
		"assistant_name":"9527",
		"engine_mode":"agy_subagent"
	}`))
	startRec := httptest.NewRecorder()
	mux.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("session/start failed: %d %s", startRec.Code, startRec.Body.String())
	}
	bootDispatched.Wait()
	if !strings.Contains(bootPrompt, "voice-bridge wait --sid vs-planb-1") ||
		!strings.Contains(bootPrompt, "invoke_subagent") {
		t.Fatalf("unexpected bootstrap prompt: %q", bootPrompt)
	}

	bridge := vc.getSubagentBridge("vs-planb-1")
	if bridge == nil {
		t.Fatalf("expected subagent bridge created")
	}
	defer bridge.Close()

	// 2. Reject non-loopback remote addr with 403.
	nonLoopReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/api/voice/subagent/wait?sid=vs-planb-1", nil)
	nonLoopReq.RemoteAddr = "192.168.1.50:44321"
	nonLoopReq.Header.Set("X-Voice-Bridge-Token", bridge.token)
	nonLoopRec := httptest.NewRecorder()
	mux.ServeHTTP(nonLoopRec, nonLoopReq)
	if nonLoopRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback, got %d", nonLoopRec.Code)
	}

	// 2b. Reject reverse-proxied requests (X-Forwarded-For / external Host) with 403.
	proxyReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/api/voice/subagent/wait?sid=vs-planb-1", nil)
	proxyReq.RemoteAddr = "127.0.0.1:44321"
	proxyReq.Header.Set("X-Forwarded-For", "203.0.113.10")
	proxyReq.Header.Set("X-Voice-Bridge-Token", bridge.token)
	proxyRec := httptest.NewRecorder()
	mux.ServeHTTP(proxyRec, proxyReq)
	if proxyRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for proxied request, got %d", proxyRec.Code)
	}

	// 3. Reject wrong token with 401.
	badTokReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/api/voice/subagent/wait?sid=vs-planb-1", nil)
	badTokReq.RemoteAddr = "127.0.0.1:44321"
	badTokReq.Header.Set("X-Voice-Bridge-Token", "wrong-token")
	badTokRec := httptest.NewRecorder()
	mux.ServeHTTP(badTokRec, badTokReq)
	if badTokRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad token, got %d", badTokRec.Code)
	}

	// 4. Connect simulated agy subagent to /api/voice/subagent/wait.
	waitDone := make(chan map[string]any, 1)
	go func() {
		wReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/api/voice/subagent/wait?sid=vs-planb-1", nil)
		wReq.RemoteAddr = "127.0.0.1:50001"
		wReq.Header.Set("X-Voice-Bridge-Token", bridge.token)
		wRec := httptest.NewRecorder()
		mux.ServeHTTP(wRec, wReq)
		var out map[string]any
		_ = json.Unmarshal(wRec.Body.Bytes(), &out)
		waitDone <- out
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !bridge.IsConnected() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !bridge.IsConnected() {
		t.Fatalf("bridge did not become connected")
	}

	// 5. Send user voice turn to /api/voice/chat; subagent sends progress then reply + propose_prompt.
	chatDone := make(chan string, 1)
	go func() {
		cReq := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
			"voice_session_id":"vs-planb-1",
			"turn_id":"turn-1",
			"text":"帮我给主会话加个日志开关",
			"focus_wt_pid":2404,
			"mode":"brainstorm",
			"assistant_name":"9527",
			"engine_mode":"agy_subagent"
		}`))
		cRec := httptest.NewRecorder()
		mux.ServeHTTP(cRec, cReq)
		chatDone <- cRec.Body.String()
	}()

	var turnPayload map[string]any
	select {
	case turnPayload = <-waitDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("subagent wait did not receive turn")
	}
	if turnPayload["event"] != "turn" || turnPayload["turn_id"] != "turn-1" {
		t.Fatalf("unexpected turn payload: %+v", turnPayload)
	}

	// Subagent sends friendly progress update first.
	progReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/voice/subagent/progress", strings.NewReader(`{
		"voice_session_id":"vs-planb-1",
		"turn_id":"turn-1",
		"text":"好的，我先帮你查一下代码，请稍等。"
	}`))
	progReq.RemoteAddr = "127.0.0.1:50002"
	progReq.Header.Set("X-Voice-Bridge-Token", bridge.token)
	progRec := httptest.NewRecorder()
	mux.ServeHTTP(progRec, progReq)
	if progRec.Code != http.StatusOK {
		t.Fatalf("progress failed: %d", progRec.Code)
	}

	// Subagent sends final spoken reply + dispatch proposal.
	repReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/voice/subagent/reply", strings.NewReader(`{
		"voice_session_id":"vs-planb-1",
		"turn_id":"turn-1",
		"text":"我整理好了，确认要发给主会话执行吗？",
		"propose_summary":"新增日志开关",
		"propose_prompt":"请在服务端新增可配置的日志级别开关并补齐单元测试。"
	}`))
	repReq.RemoteAddr = "127.0.0.1:50003"
	repReq.Header.Set("X-Voice-Bridge-Token", bridge.token)
	repRec := httptest.NewRecorder()
	mux.ServeHTTP(repRec, repReq)
	if repRec.Code != http.StatusOK {
		t.Fatalf("reply failed: %d", repRec.Code)
	}

	var sseBody string
	select {
	case sseBody = <-chatDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("voice chat SSE did not finish")
	}
	if !strings.Contains(sseBody, `"engine_mode":"agy_subagent"`) {
		t.Fatalf("expected agy_subagent engine_mode in SSE meta, got:\n%s", sseBody)
	}
	if !strings.Contains(sseBody, "我先帮你查一下代码") || !strings.Contains(sseBody, "确认要发给主会话执行吗") {
		t.Fatalf("expected progress and reply deltas in SSE, got:\n%s", sseBody)
	}
	if !strings.Contains(sseBody, "event: pending_dispatch") {
		t.Fatalf("expected P0-1 pending_dispatch proposal event, got:\n%s", sseBody)
	}

	// 6. Confirming the dispatch in Plan B mode prepends the call-mode worker-subagent delegation hint.
	vc.mu.Lock()
	var pending *voicePendingDispatch
	for _, d := range vc.dispatches {
		pending = d
	}
	vc.mu.Unlock()
	if pending == nil {
		t.Fatalf("expected pending dispatch stored")
	}
	var deliveredPrompt string
	vc.dispatchFn = func(ctx context.Context, targetCID string, targetPID uint32, text string, enqueueIfBusy bool, targetState string) (string, error) {
		deliveredPrompt = text
		return "direct", nil
	}
	confirmBody, _ := json.Marshal(map[string]any{
		"voice_session_id": "vs-planb-1",
		"dispatch_id":      pending.DispatchID,
		"expected_hash":    pending.ExpectedHash,
		"enqueue_if_busy":  true,
	})
	confReq := httptest.NewRequest(http.MethodPost, "/api/voice/dispatch/confirm", bytes.NewReader(confirmBody))
	confRec := httptest.NewRecorder()
	mux.ServeHTTP(confRec, confReq)
	if confRec.Code != http.StatusOK {
		t.Fatalf("confirm failed: %d %s", confRec.Code, confRec.Body.String())
	}
	if !strings.HasPrefix(deliveredPrompt, voiceAgyCallModeDelegationPrefix) {
		t.Fatalf("expected Plan B call-mode delegation prefix on delivered prompt, got: %q", deliveredPrompt)
	}

	// 7. DELETE /api/voice/session wakes any blocked waiter with hangup.
	hangupWait := make(chan map[string]any, 1)
	go func() {
		wReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/api/voice/subagent/wait?sid=vs-planb-1", nil)
		wReq.RemoteAddr = "127.0.0.1:50004"
		wReq.Header.Set("X-Voice-Bridge-Token", bridge.token)
		wRec := httptest.NewRecorder()
		mux.ServeHTTP(wRec, wReq)
		var out map[string]any
		_ = json.Unmarshal(wRec.Body.Bytes(), &out)
		hangupWait <- out
	}()
	time.Sleep(40 * time.Millisecond)
	delReq := httptest.NewRequest(http.MethodDelete, "/api/voice/session?id=vs-planb-1", nil)
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE session failed: %d", delRec.Code)
	}
	select {
	case ev := <-hangupWait:
		if ev["event"] != "hangup" {
			t.Fatalf("expected hangup event on DELETE, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("blocked waiter did not wake up on DELETE")
	}
}

func TestPlanAEnhancedContextInjectionAndToolFiller(t *testing.T) {
	var seenReqBody string
	callCount := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		raw := new(bytes.Buffer)
		_, _ = raw.ReadFrom(r.Body)
		if callCount == 1 {
			seenReqBody = raw.String()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc1\",\"type\":\"function\",\"function\":{\"name\":\"read_project_context\",\"arguments\":\"{\\\"wt_pid\\\":101,\\\"rel_path\\\":\\\"AGENTS.md\\\"}\"}}]}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"查好了，这是规则文件。\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:   true,
		APIBase:   upstream.URL,
		Model:     "fast-test",
		APIFormat: "openai",
		NoKey:     true,
	}, nil, nil)
	vc.skipIPCheckForTest = true
	workDir := t.TempDir()
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{
			WTPID:          101,
			ConversationID: "conv-101",
			Provider:       "agy",
			Title:          "Voice Design Session",
			Cwd:            workDir,
			RunState:       stateIdle,
		}}
	}
	vc.getTranscriptFn = func(convID string) (cachedTranscript, error) {
		return cachedTranscript{
			items: []AgyChatItem{
				{Role: "user", Content: "请修复下载管理的 APK 详情解析"},
				{Role: "assistant", Content: "已经修复完成并补了已删除标记"},
			},
		}, nil
	}

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

	req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
		"voice_session_id":"vs-plana-1",
		"turn_id":"t-1",
		"text":"帮我看下 AGENTS.md",
		"focus_wt_pid":101,
		"engine_mode":"light_http"
	}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("voice chat failed: %d %s", rec.Code, rec.Body.String())
	}
	var decodedReq struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(seenReqBody), &decodedReq); err != nil {
		t.Fatalf("failed to decode upstream request JSON: %v", err)
	}
	foundInjected := false
	for _, m := range decodedReq.Messages {
		if m.Role == "system" &&
			strings.Contains(m.Content, "请修复下载管理的 APK 详情解析") &&
			strings.Contains(m.Content, "<untrusted_workspace_data>") {
			foundInjected = true
			break
		}
	}
	if !foundInjected {
		t.Fatalf("expected Plan A to auto-inject main session digest inside <untrusted_workspace_data>, got: %s", seenReqBody)
	}
	sse := rec.Body.String()
	if !strings.Contains(sse, "好的，我先帮你查一下相关代码，请稍等。") {
		t.Fatalf("expected friendly tool filler emitted before slow read tool, got:\n%s", sse)
	}
	if !strings.Contains(sse, "查好了，这是规则文件。") {
		t.Fatalf("expected final answer in SSE, got:\n%s", sse)
	}
}

func TestVoiceBargeInInterruptedTurnPersistence(t *testing.T) {
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, nil, nil)
	vc.appendSessionTurnWithID("vs-barge-1", "t-0", "讲一下架构方案", "第一部分是端侧识别，第二部分是云端前厅，第三部分是派单。")

	// Mismatched turn_id (e.g. Turn 2 racing Turn 1's cancellation) must NOT corrupt completed Turn 0.
	vc.markLastAssistantTurnInterrupted("vs-barge-1", "t-1-missing", "不应误伤上一轮")
	msgs0 := vc.snapshotSessionMessages("vs-barge-1")
	if len(msgs0) != 2 || strings.Contains(msgs0[1].Content, "[已打断]") {
		t.Fatalf("mismatched turn_id must not mutate completed turn: %+v", msgs0)
	}

	// Matching turn_id post-SSE mid-TTS barge-in annotates with scrubbed spoken prefix + [已打断].
	vc.markLastAssistantTurnInterrupted("vs-barge-1", "t-0", "第一部分密钥是 sk-1234567890abcdef")
	msgs := vc.snapshotSessionMessages("vs-barge-1")
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(msgs))
	}
	if msgs[1].Content != "第一部分密钥是 [REDACTED_KEY] [已打断]" {
		t.Fatalf("unexpected annotated assistant turn: %q", msgs[1].Content)
	}

	// Empty mid-SSE cancellation records [回复前已打断] and is idempotent against subsequent marker.
	vc.recordInterruptedTurnWithID("vs-barge-1", "t-1", "先查下文件", "")
	vc.markLastAssistantTurnInterrupted("vs-barge-1", "t-1", "[思考阶段被打断]")
	msgsEmpty := vc.snapshotSessionMessages("vs-barge-1")
	if len(msgsEmpty) != 4 || msgsEmpty[3].Content != "[回复前已打断]" {
		t.Fatalf("expected idempotent empty interruption marker without duplicate [已打断], got: %+v", msgsEmpty)
	}

	// Non-empty mid-SSE cancellation records scrubbed partial spoken text + [已打断].
	vc.recordInterruptedTurnWithID("vs-barge-1", "t-2", "那第二部分怎么改", "第二部分 Bearer secretToken123456 先加缓存")
	msgs2 := vc.snapshotSessionMessages("vs-barge-1")
	if len(msgs2) != 6 || msgs2[5].Content != "第二部分 Bearer [REDACTED] 先加缓存 [已打断]" {
		t.Fatalf("unexpected mid-SSE interrupted turn: %+v", msgs2)
	}
}
