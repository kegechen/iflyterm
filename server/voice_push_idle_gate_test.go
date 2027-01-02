package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeVoiceClock struct {
	mu  sync.Mutex
	cur time.Time
}

func newFakeVoiceClock(start time.Time) *fakeVoiceClock {
	return &fakeVoiceClock{cur: start}
}

func (c *fakeVoiceClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cur
}

func (c *fakeVoiceClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cur = c.cur.Add(d)
	return c.cur
}

func writeOpenAISSEText(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	b, _ := json.Marshal(map[string]any{
		"choices": []map[string]any{
			{"delta": map[string]any{"content": text}},
		},
	})
	_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
	_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	if flusher != nil {
		flusher.Flush()
	}
}

func writeOpenAISSEToolCall(w http.ResponseWriter, callID, toolName, argsJSON string) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	b, _ := json.Marshal(map[string]any{
		"choices": []map[string]any{
			{
				"delta": map[string]any{
					"tool_calls": []map[string]any{
						{
							"index": 0,
							"id":    callID,
							"type":  "function",
							"function": map[string]any{
								"name":      toolName,
								"arguments": argsJSON,
							},
						},
					},
				},
			},
		},
	})
	_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
	_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n"))
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	if flusher != nil {
		flusher.Flush()
	}
}

func writeOpenAISSEToolCalls(w http.ResponseWriter, calls []struct {
	ID   string
	Name string
	Args string
}) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	tcPayload := make([]map[string]any, 0, len(calls))
	for i, c := range calls {
		tcPayload = append(tcPayload, map[string]any{
			"index": i,
			"id":    c.ID,
			"type":  "function",
			"function": map[string]any{
				"name":      c.Name,
				"arguments": c.Args,
			},
		})
	}
	b, _ := json.Marshal(map[string]any{
		"choices": []map[string]any{
			{"delta": map[string]any{"tool_calls": tcPayload}},
		},
	})
	_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
	_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n"))
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	if flusher != nil {
		flusher.Flush()
	}
}

type hookResponseWriter struct {
	*httptest.ResponseRecorder
	onWrite func(p []byte) error
}

func (h *hookResponseWriter) Write(p []byte) (int, error) {
	if h.onWrite != nil {
		if err := h.onWrite(p); err != nil {
			return 0, err
		}
	}
	return h.ResponseRecorder.Write(p)
}

func (h *hookResponseWriter) Flush() {
	h.ResponseRecorder.Flush()
}

func isSummaryLLMRequest(body string) bool {
	return strings.Contains(body, "语音播报摘要")
}

func TestVoicePushIdleGate_ActiveDialogDeferAndCoalesce(t *testing.T) {
	clock := newFakeVoiceClock(time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC))

	chatStarted := make(chan struct{})
	releaseChat := make(chan struct{})
	var summaryCalls atomic.Int32
	var lastSummaryReqMu sync.Mutex
	var lastSummaryReq string

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		if isSummaryLLMRequest(body) {
			summaryCalls.Add(1)
			lastSummaryReqMu.Lock()
			lastSummaryReq = body
			lastSummaryReqMu.Unlock()
			writeOpenAISSEText(w, "主会话最新已经完成第三轮修复并跑过全量校验。")
			return
		}
		select {
		case <-chatStarted:
		default:
			close(chatStarted)
		}
		<-releaseChat
		writeOpenAISSEText(w, "好的，咱们继续聊。")
	}))
	defer upstream.Close()

	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:          true,
		Mode:             "external",
		ExternalOverride: true,
		APIBase:          upstream.URL,
		Model:            "test-light-model",
		APIFormat:        "openai",
		NoKey:            true,
	}, nil, nil)
	vc.skipIPCheckForTest = true
	vc.nowFn = clock.Now

	const sid = "vs-idle-gate-1"
	const pid uint32 = 8101
	const cid = "11111111-0000-0000-0000-000000000101"

	var itemsMu sync.Mutex
	items := []AgyChatItem{
		{Seq: 1, Role: "user", Content: "先跑一下基线"},
		{Seq: 2, Role: "assistant", Status: "done", Content: "基线检查完成。"},
	}

	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{
			WTPID:          pid,
			ConversationID: cid,
			Provider:       providerAgy,
			Title:          "主会话",
			Cwd:            t.TempDir(),
			RunState:       stateIdle,
			MainRunState:   stateIdle,
		}}
	}
	vc.getTranscriptFn = func(convID string) (cachedTranscript, error) {
		itemsMu.Lock()
		cp := append([]AgyChatItem(nil), items...)
		itemsMu.Unlock()
		return cachedTranscript{items: cp, runState: stateIdle}, nil
	}

	// Seed baseline watermark at seq=2.
	seededKey := buildMainReplyMessageKey(cid, items[1])
	vc.mu.Lock()
	vc.sessions[sid] = &voiceSession{
		ID:                   sid,
		TargetWTPID:          pid,
		EngineMode:           voiceEngineLightHTTP,
		WatermarkSeeded:      true,
		WatermarkWTPID:       pid,
		LastNotifiedReplyKey: seededKey,
		AnnouncedReplyKeys:   map[string]struct{}{seededKey: {}},
		UpdatedAt:            clock.Now(),
	}
	vc.mu.Unlock()

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })

	// 1. Start an active voice dialog turn and hold it mid-flight.
	chatDone := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
			"voice_session_id":"vs-idle-gate-1",
			"turn_id":"t-active-1",
			"focus_wt_pid":8101,
			"text":"先别打断我，咱们聊聊设计"
		}`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		chatDone <- rec.Code
	}()

	select {
	case <-chatStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("chat turn did not reach upstream")
	}

	vc.mu.Lock()
	activeCount := vc.sessions[sid].ActiveDialogTurns
	vc.mu.Unlock()
	if activeCount != 1 {
		t.Fatalf("expected ActiveDialogTurns=1 during active chat, got %d", activeCount)
	}

	// Main session produces reply R1 and R2 while dialog is active.
	itemsMu.Lock()
	items = append(items,
		AgyChatItem{Seq: 3, Role: "assistant", Status: "done", Content: "第一轮分析完成，发现缓存未命中。"},
		AgyChatItem{Seq: 4, Role: "assistant", Status: "done", Content: "第二轮修改完成，已补充边界判断。"},
	)
	itemsMu.Unlock()

	if ev, _, _ := vc.prepareNewMainSessionReply(context.Background(), sid, pid); ev != nil {
		t.Fatalf("expected nil during active dialog turn, got %+v", ev)
	}
	if summaryCalls.Load() != 0 {
		t.Fatalf("expected 0 summary LLM calls during active dialog, got %d", summaryCalls.Load())
	}
	vc.mu.Lock()
	if vc.sessions[sid].LastNotifiedReplyKey != seededKey {
		vc.mu.Unlock()
		t.Fatalf("watermark must not be claimed during active dialog")
	}
	vc.mu.Unlock()

	// 2. Finish dialog turn at t0; verify LastDialogEndAt == t0 and ActiveDialogTurns == 0.
	close(releaseChat)
	select {
	case code := <-chatDone:
		if code != http.StatusOK {
			t.Fatalf("chat failed with status %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("chat did not finish")
	}

	vc.mu.Lock()
	gotActive := vc.sessions[sid].ActiveDialogTurns
	gotEndAt := vc.sessions[sid].LastDialogEndAt
	vc.mu.Unlock()
	if gotActive != 0 {
		t.Fatalf("expected ActiveDialogTurns=0 after chat, got %d", gotActive)
	}
	if !gotEndAt.Equal(clock.Now()) {
		t.Fatalf("expected LastDialogEndAt=%v, got %v", clock.Now(), gotEndAt)
	}

	// Advance clock by 19s (still < 20s defer window); main session produces R3.
	clock.Advance(19 * time.Second)
	r3 := AgyChatItem{Seq: 5, Role: "assistant", Status: "done", Content: "第三轮最终修复完成，所有单测全部通过。"}
	itemsMu.Lock()
	items = append(items, r3)
	itemsMu.Unlock()

	if ev, _, _ := vc.prepareNewMainSessionReply(context.Background(), sid, pid); ev != nil {
		t.Fatalf("expected nil at 19s after dialog end (<20s window), got %+v", ev)
	}
	if summaryCalls.Load() != 0 {
		t.Fatalf("expected 0 summary LLM calls at 19s, got %d", summaryCalls.Load())
	}
	vc.mu.Lock()
	if vc.sessions[sid].LastNotifiedReplyKey != seededKey {
		vc.mu.Unlock()
		t.Fatalf("watermark must not be claimed at 19s defer window")
	}
	vc.mu.Unlock()

	// 3. Advance 1 more second to reach exactly 20s -> coalesce R1/R2/R3 and summarize ONLY latest R3 once.
	clock.Advance(1 * time.Second)
	ev, commit, _ := vc.prepareNewMainSessionReply(context.Background(), sid, pid)
	if ev == nil {
		t.Fatalf("expected coalesced main reply at >=20s idle, got nil")
	}
	if summaryCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 summary LLM call after 20s, got %d", summaryCalls.Load())
	}
	if ev.Source != voicePushSourceMainSession {
		t.Fatalf("expected source=%q, got %q", voicePushSourceMainSession, ev.Source)
	}
	wantKey := buildMainReplyMessageKey(cid, r3)
	if ev.MessageKey != wantKey {
		t.Fatalf("expected latest message_key=%q, got %q", wantKey, ev.MessageKey)
	}
	lastSummaryReqMu.Lock()
	reqBody := lastSummaryReq
	lastSummaryReqMu.Unlock()
	if !strings.Contains(reqBody, "第三轮最终修复完成") || strings.Contains(reqBody, "第一轮分析完成") {
		t.Fatalf("expected summarizer to only receive latest R3, got body: %s", reqBody)
	}
	commit()

	// Next poll must return nil (watermark advanced to R3).
	if evDup, _, _ := vc.prepareNewMainSessionReply(context.Background(), sid, pid); evDup != nil {
		t.Fatalf("expected no duplicate push after commit, got %+v", evDup)
	}
	if summaryCalls.Load() != 1 {
		t.Fatalf("expected summary call count to stay 1, got %d", summaryCalls.Load())
	}
}

func TestVoicePushIdleGate_DirectMainExemptAndReadOnlyAnalysisUnblocked(t *testing.T) {
	clock := newFakeVoiceClock(time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC))

	vc := newVoiceConciergeManager(VoiceConfig{Enabled: false}, nil, nil)
	vc.nowFn = clock.Now
	vc.pushPollInterval = 5 * time.Second

	const pid uint32 = 8201
	const cid = "22222222-0000-0000-0000-000000000201"
	workDir := t.TempDir()

	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{
			WTPID:          pid,
			ConversationID: cid,
			Provider:       providerAgy,
			Title:          "直通会话",
			Cwd:            workDir,
			RunState:       stateIdle,
			MainRunState:   stateIdle,
		}}
	}
	var trMu sync.Mutex
	trItems := []AgyChatItem{
		{Seq: 1, Role: "user", Content: "查一下状态"},
		{Seq: 2, Role: "assistant", Status: "done", Content: "历史状态正常。"},
	}
	vc.getTranscriptFn = func(convID string) (cachedTranscript, error) {
		trMu.Lock()
		cp := append([]AgyChatItem(nil), trItems...)
		trMu.Unlock()
		return cachedTranscript{
			items:    cp,
			runState: stateIdle,
		}, nil
	}
	vc.dispatchFn = func(ctx context.Context, targetCID string, targetPID uint32, text string, enqueueIfBusy bool, targetState string) (string, error) {
		return "direct", nil
	}

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })

	// 4. direct_main mode: zero-delay exemption even with recent LastDialogEndAt or active dialog.
	const directSID = "vs-direct-exempt"
	chatReq := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
		"voice_session_id":"vs-direct-exempt",
		"turn_id":"t-dm-1",
		"focus_wt_pid":8201,
		"engine_mode":"direct_main",
		"text":"帮我看下状态"
	}`))
	chatRec := httptest.NewRecorder()
	mux.ServeHTTP(chatRec, chatReq)
	if chatRec.Code != http.StatusOK {
		t.Fatalf("direct_main chat failed: %d %s", chatRec.Code, chatRec.Body.String())
	}

	vc.mu.Lock()
	ds := vc.sessions[directSID]
	if ds == nil {
		vc.mu.Unlock()
		t.Fatalf("expected direct_main session created")
	}
	if ds.ActiveDialogTurns != 0 || !ds.LastDialogEndAt.IsZero() {
		vc.mu.Unlock()
		t.Fatalf("direct_main must not pollute ActiveDialogTurns/LastDialogEndAt: active=%d end=%v", ds.ActiveDialogTurns, ds.LastDialogEndAt)
	}
	// Even if a prior light_http turn left a fresh LastDialogEndAt (1s ago), direct_main is exempt.
	ds.LastDialogEndAt = clock.Now()
	vc.mu.Unlock()

	trMu.Lock()
	trItems = append(trItems, AgyChatItem{Seq: 3, Role: "assistant", Status: "done", Content: "最新检查结果：服务运行正常，没有报错。"})
	trMu.Unlock()

	clock.Advance(1 * time.Second)
	evDirect, commitDirect, _ := vc.prepareNewMainSessionReply(context.Background(), directSID, pid)
	if evDirect == nil {
		t.Fatalf("expected immediate direct_main reply with 0 delay, got nil")
	}
	if evDirect.Source != voicePushSourceDirectMainReply {
		t.Fatalf("expected source=%q for direct_main, got %q", voicePushSourceDirectMainReply, evDirect.Source)
	}
	commitDirect()

	// 5. flushAsyncPushQueue (readonly_analysis) MUST NOT be blocked by 20s defer window or active dialog.
	const l2SID = "vs-ro-unblocked"
	seededKey := buildMainReplyMessageKey(cid, AgyChatItem{Seq: 3, Role: "assistant", Status: "done", Content: "最新检查结果：服务运行正常，没有报错。"})
	vc.mu.Lock()
	vc.sessions[l2SID] = &voiceSession{
		ID:                   l2SID,
		TargetWTPID:          pid,
		EngineMode:           voiceEngineLightHTTP,
		ActiveDialogTurns:    1, // active dialog turn right now
		LastDialogEndAt:      clock.Now(),
		WatermarkSeeded:      true,
		WatermarkWTPID:       pid,
		LastNotifiedReplyKey: seededKey,
		AnnouncedReplyKeys:   map[string]struct{}{seededKey: {}},
		UpdatedAt:            clock.Now(),
	}
	vc.mu.Unlock()

	vc.analysisLLMCallFn = func(ctx context.Context, messages []voiceMessage) (string, error) {
		return "核心结论：只读深析完成，未发现鉴权绕过问题。", nil
	}

	srv := httptest.NewServer(mux)
	defer srv.Close()

	evCtx, evCancel := context.WithCancel(context.Background())
	defer evCancel()
	evReq, _ := http.NewRequestWithContext(evCtx, http.MethodGet, srv.URL+"/api/voice/events?session_id="+l2SID+"&focus_wt_pid=8201", nil)
	evResp, err := http.DefaultClient.Do(evReq)
	if err != nil {
		t.Fatalf("connect /api/voice/events: %v", err)
	}
	defer evResp.Body.Close()

	readyCh := make(chan struct{})
	mainReplyCh := make(chan voiceMainReplyEvent, 2)
	go func() {
		sc := bufio.NewScanner(evResp.Body)
		curEv := ""
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "event:") {
				curEv = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") {
				data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if curEv == "ready" {
					select {
					case <-readyCh:
					default:
						close(readyCh)
					}
				} else if curEv == "main_reply" {
					var ev voiceMainReplyEvent
					if json.Unmarshal([]byte(data), &ev) == nil {
						mainReplyCh <- ev
					}
				}
			}
		}
	}()

	select {
	case <-readyCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("events SSE did not emit ready")
	}

	res := vc.startReadOnlyAnalysis(withVoiceTurnMeta(context.Background(), pid, "分析一下鉴权"), l2SID, voiceReadOnlyAnalysisArgs{
		WTPID:    pid,
		Question: "分析当前服务鉴权逻辑是否安全",
	})
	if res.Status != "started_async" {
		t.Fatalf("expected started_async, got %+v", res)
	}

	select {
	case gotEv := <-mainReplyCh:
		if gotEv.Source != voicePushSourceReadOnlyAnalysis {
			t.Fatalf("expected source=%q for L2 analysis, got %q", voicePushSourceReadOnlyAnalysis, gotEv.Source)
		}
		if !strings.HasPrefix(gotEv.MessageKey, "ro_analysis:") {
			t.Fatalf("unexpected message_key: %q", gotEv.MessageKey)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("L2 readonly_analysis push was blocked during active dialog / 20s defer window")
	}

	vc.mu.Lock()
	if vc.sessions[l2SID].LastNotifiedReplyKey != seededKey {
		vc.mu.Unlock()
		t.Fatalf("L2 readonly_analysis push must not mutate main session LastNotifiedReplyKey")
	}
	vc.mu.Unlock()
}

func TestVoicePushIdleGate_ExplicitProgressReadWatermarkAndGuards(t *testing.T) {
	runChatTurn := func(
		t *testing.T,
		toolName string,
		toolArgs string,
		failSecondStep bool,
		targetRunState string,
		targetWTPID uint32,
		focusWTPID uint32,
	) (*voiceConciergeManager, *fakeVoiceClock, string, string, *atomic.Int32) {
		t.Helper()
		clock := newFakeVoiceClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
		var chatStep atomic.Int32
		var summaryCalls atomic.Int32

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isSummaryLLMRequest(string(raw)) {
				summaryCalls.Add(1)
				writeOpenAISSEText(w, "主会话已完成最新处理。")
				return
			}
			step := chatStep.Add(1)
			if step == 1 {
				writeOpenAISSEToolCall(w, "tc_prog_1", toolName, toolArgs)
				return
			}
			if failSecondStep {
				http.Error(w, "upstream failure", http.StatusInternalServerError)
				return
			}
			writeOpenAISSEText(w, "我刚查了主会话最新进展，已经处理完成了。")
		}))
		t.Cleanup(upstream.Close)

		vc := newVoiceConciergeManager(VoiceConfig{
			Enabled:          true,
			Mode:             "external",
			ExternalOverride: true,
			APIBase:          upstream.URL,
			Model:            "test-light-model",
			APIFormat:        "openai",
			NoKey:            true,
			ToolMode:         voiceToolModeAuto,
		}, nil, nil)
		vc.skipIPCheckForTest = true
		vc.nowFn = clock.Now

		const sid = "vs-explicit-read"
		const focusCID = "33333333-0000-0000-0000-000000000301"
		const otherCID = "33333333-0000-0000-0000-000000000302"

		focusItems := []AgyChatItem{
			{Seq: 1, Role: "user", Content: "先跑测试"},
			{Seq: 2, Role: "assistant", Status: "done", Content: "老回复：环境已就绪。"},
			{Seq: 3, Role: "user", Content: "继续修 bug"},
			{Seq: 4, Role: "assistant", Status: "done", Content: "最新回复：已修复空指针并验证通过。"},
		}
		otherItems := []AgyChatItem{
			{Seq: 1, Role: "assistant", Status: "done", Content: "另一个会话的回复。"},
		}

		vc.listTabsFn = func() []AgyTabSummary {
			return []AgyTabSummary{
				{
					WTPID:          focusWTPID,
					ConversationID: focusCID,
					Provider:       providerAgy,
					Title:          "焦点主会话",
					Cwd:            t.TempDir(),
					RunState:       targetRunState,
					MainRunState:   targetRunState,
				},
				{
					WTPID:          targetWTPID + 1000,
					ConversationID: otherCID,
					Provider:       providerAgy,
					Title:          "其他会话",
					Cwd:            t.TempDir(),
					RunState:       stateIdle,
					MainRunState:   stateIdle,
				},
			}
		}
		vc.getTranscriptFn = func(convID string) (cachedTranscript, error) {
			if convID == otherCID {
				return cachedTranscript{items: otherItems, runState: stateIdle}, nil
			}
			return cachedTranscript{items: focusItems, runState: targetRunState}, nil
		}

		oldKey := buildMainReplyMessageKey(focusCID, focusItems[1])
		newKey := buildMainReplyMessageKey(focusCID, focusItems[3])
		vc.mu.Lock()
		vc.sessions[sid] = &voiceSession{
			ID:                     sid,
			TargetWTPID:            focusWTPID,
			EngineMode:             voiceEngineLightHTTP,
			WatermarkSeeded:        true,
			WatermarkWTPID:         focusWTPID,
			LastNotifiedReplyKey:   oldKey,
			AnnouncedReplyKeys:     map[string]struct{}{oldKey: {}},
			PendingDispatchedWatch: true,
			PendingTraceID:         "tr-watch-1",
			UpdatedAt:              clock.Now(),
		}
		vc.mu.Unlock()

		mux := http.NewServeMux()
		vc.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })

		body, _ := json.Marshal(map[string]any{
			"voice_session_id": sid,
			"turn_id":          "turn-read-1",
			"focus_wt_pid":     focusWTPID,
			"text":             "主会话现在进展怎么样了？",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("unexpected status %d: %s", rec.Code, rec.Body.String())
		}
		return vc, clock, sid, newKey, &summaryCalls
	}

	t.Run("get_session_digest_advances_watermark_on_normal_return", func(t *testing.T) {
		vc, clock, sid, newKey, summaryCalls := runChatTurn(t, "get_session_digest", `{"wt_pid":8301}`, false, stateIdle, 8301, 8301)

		vc.mu.Lock()
		s := vc.sessions[sid]
		gotKey := s.LastNotifiedReplyKey
		_, announced := s.AnnouncedReplyKeys[newKey]
		stillPending := s.PendingDispatchedWatch
		vc.mu.Unlock()

		if gotKey != newKey || !announced {
			t.Fatalf("expected watermark advanced to %q (announced=%v), got %q", newKey, announced, gotKey)
		}
		if stillPending {
			t.Fatalf("expected PendingDispatchedWatch cleared after explicit digest read")
		}

		clock.Advance(25 * time.Second)
		if ev, _, _ := vc.prepareNewMainSessionReply(context.Background(), sid, 8301); ev != nil {
			t.Fatalf("expected no duplicate proactive push after explicit digest read, got %+v", ev)
		}
		if summaryCalls.Load() != 0 {
			t.Fatalf("expected 0 summary LLM calls, got %d", summaryCalls.Load())
		}
	})

	t.Run("read_session_conversation_recent_advances_watermark_on_normal_return", func(t *testing.T) {
		vc, clock, sid, newKey, summaryCalls := runChatTurn(t, "read_session_conversation", `{"wt_pid":8302,"mode":"recent","turns":6}`, false, stateIdle, 8302, 8302)

		vc.mu.Lock()
		s := vc.sessions[sid]
		gotKey := s.LastNotifiedReplyKey
		_, announced := s.AnnouncedReplyKeys[newKey]
		stillPending := s.PendingDispatchedWatch
		vc.mu.Unlock()

		if gotKey != newKey || !announced {
			t.Fatalf("expected watermark advanced to %q (announced=%v), got %q", newKey, announced, gotKey)
		}
		if stillPending {
			t.Fatalf("expected PendingDispatchedWatch cleared after explicit conversation recent read")
		}

		clock.Advance(25 * time.Second)
		if ev, _, _ := vc.prepareNewMainSessionReply(context.Background(), sid, 8302); ev != nil {
			t.Fatalf("expected no duplicate proactive push after recent conversation read, got %+v", ev)
		}
		if summaryCalls.Load() != 0 {
			t.Fatalf("expected 0 summary LLM calls, got %d", summaryCalls.Load())
		}
	})

	t.Run("failed_dialog_turn_does_not_commit_watermark", func(t *testing.T) {
		vc, clock, sid, newKey, _ := runChatTurn(t, "get_session_digest", `{"wt_pid":8303}`, true, stateIdle, 8303, 8303)

		vc.mu.Lock()
		s := vc.sessions[sid]
		gotKey := s.LastNotifiedReplyKey
		stillPending := s.PendingDispatchedWatch
		vc.mu.Unlock()

		if gotKey == newKey {
			t.Fatalf("failed chat turn MUST NOT commit watermark")
		}
		if !stillPending {
			t.Fatalf("failed chat turn MUST NOT clear PendingDispatchedWatch")
		}

		clock.Advance(25 * time.Second)
		ev, _, _ := vc.prepareNewMainSessionReply(context.Background(), sid, 8303)
		if ev == nil || ev.MessageKey != newKey {
			t.Fatalf("expected reply still broadcast after 20s when prior turn failed, got %+v", ev)
		}
	})

	t.Run("non_focus_session_read_does_not_advance_focus_watermark", func(t *testing.T) {
		vc, clock, sid, newKey, _ := runChatTurn(t, "read_session_conversation", `{"wt_pid":9304,"mode":"recent"}`, false, stateIdle, 8304, 8304)

		vc.mu.Lock()
		gotKey := vc.sessions[sid].LastNotifiedReplyKey
		stillPending := vc.sessions[sid].PendingDispatchedWatch
		vc.mu.Unlock()

		if gotKey == newKey || !stillPending {
			t.Fatalf("reading non-focus session must not advance focus watermark (gotKey=%q pending=%v)", gotKey, stillPending)
		}

		clock.Advance(25 * time.Second)
		ev, _, _ := vc.prepareNewMainSessionReply(context.Background(), sid, 8304)
		if ev == nil || ev.MessageKey != newKey {
			t.Fatalf("expected focus reply still broadcast after reading non-focus session, got %+v", ev)
		}
	})

	t.Run("running_main_session_does_not_advance_watermark", func(t *testing.T) {
		vc, _, sid, newKey, _ := runChatTurn(t, "get_session_digest", `{"wt_pid":8305}`, false, stateRunning, 8305, 8305)

		vc.mu.Lock()
		gotKey := vc.sessions[sid].LastNotifiedReplyKey
		stillPending := vc.sessions[sid].PendingDispatchedWatch
		vc.mu.Unlock()

		if gotKey == newKey || !stillPending {
			t.Fatalf("reading while main session is running must not advance watermark (gotKey=%q pending=%v)", gotKey, stillPending)
		}
	})

	t.Run("before_seq_pagination_and_background_snapshot_do_not_advance_watermark", func(t *testing.T) {
		vc, clock, sid, newKey, _ := runChatTurn(t, "read_session_conversation", `{"wt_pid":8306,"mode":"recent","before_seq":4}`, false, stateIdle, 8306, 8306)

		// Also invoke background snapshot directly; must NEVER touch watermark.
		if snap := vc.buildFocusContextSnapshotJSON(8306); snap == "" {
			t.Fatalf("expected non-empty focus snapshot")
		}

		vc.mu.Lock()
		gotKey := vc.sessions[sid].LastNotifiedReplyKey
		stillPending := vc.sessions[sid].PendingDispatchedWatch
		vc.mu.Unlock()

		if gotKey == newKey || !stillPending {
			t.Fatalf("before_seq pagination or background snapshot must not advance watermark (gotKey=%q pending=%v)", gotKey, stillPending)
		}

		clock.Advance(25 * time.Second)
		ev, _, _ := vc.prepareNewMainSessionReply(context.Background(), sid, 8306)
		if ev == nil || ev.MessageKey != newKey {
			t.Fatalf("expected focus reply still broadcast after 20s, got %+v", ev)
		}
	})

	t.Run("already_notified_reply_does_not_clear_pending_dispatch_or_regress_watermark", func(t *testing.T) {
		clock := newFakeVoiceClock(time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC))
		var chatStep atomic.Int32

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if chatStep.Add(1) == 1 {
				writeOpenAISSEToolCall(w, "tc_old_1", "get_session_digest", `{"wt_pid":8307}`)
				return
			}
			writeOpenAISSEText(w, "主会话暂时还没有新回复，还是之前那条结果。")
		}))
		defer upstream.Close()

		vc := newVoiceConciergeManager(VoiceConfig{
			Enabled:          true,
			Mode:             "external",
			ExternalOverride: true,
			APIBase:          upstream.URL,
			Model:            "test-light-model",
			APIFormat:        "openai",
			NoKey:            true,
			ToolMode:         voiceToolModeAuto,
		}, nil, nil)
		vc.skipIPCheckForTest = true
		vc.nowFn = clock.Now

		const sid = "vs-p1-regression"
		const cid = "33333333-0000-0000-0000-000000000307"
		r2 := AgyChatItem{Seq: 2, Role: "assistant", Status: "done", Content: "历史已播报回复 R2。"}
		k2 := buildMainReplyMessageKey(cid, r2)

		vc.listTabsFn = func() []AgyTabSummary {
			return []AgyTabSummary{{
				WTPID:          8307,
				ConversationID: cid,
				Provider:       providerAgy,
				Title:          "焦点主会话",
				Cwd:            t.TempDir(),
				RunState:       stateIdle,
				MainRunState:   stateIdle,
			}}
		}
		vc.getTranscriptFn = func(convID string) (cachedTranscript, error) {
			return cachedTranscript{items: []AgyChatItem{r2}, runState: stateIdle}, nil
		}

		vc.mu.Lock()
		vc.sessions[sid] = &voiceSession{
			ID:                       sid,
			TargetWTPID:              8307,
			EngineMode:               voiceEngineLightHTTP,
			WatermarkSeeded:          true,
			WatermarkWTPID:           8307,
			LastNotifiedReplyKey:     k2,
			AnnouncedReplyKeys:       map[string]struct{}{k2: {}},
			PendingDispatchedWatch:   true,
			PendingTraceID:           "tr-fresh-dispatch",
			PendingTraceDispatchedAt: clock.Now(),
			UpdatedAt:                clock.Now(),
		}
		vc.mu.Unlock()

		mux := http.NewServeMux()
		vc.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })

		req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
			"voice_session_id":"vs-p1-regression",
			"turn_id":"turn-p1-1",
			"focus_wt_pid":8307,
			"text":"刚派的任务有新进展吗？"
		}`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("unexpected status %d: %s", rec.Code, rec.Body.String())
		}

		vc.mu.Lock()
		s := vc.sessions[sid]
		if !s.PendingDispatchedWatch || s.PendingTraceID != "tr-fresh-dispatch" {
			vc.mu.Unlock()
			t.Fatalf("reading already-notified reply must NOT clear PendingDispatchedWatch/PendingTraceID: watch=%v trace=%q",
				s.PendingDispatchedWatch, s.PendingTraceID)
		}
		// Simulate a newer key K3 already committed; committing older announced K2 must not regress K3.
		s.LastNotifiedReplyKey = cid + ":3:newer00000000"
		s.AnnouncedReplyKeys[s.LastNotifiedReplyKey] = struct{}{}
		vc.mu.Unlock()

		vc.commitPendingReplyWatermark(sid, &voicePendingWatermarkAdvance{WTPID: 8307, MessageKey: k2}, false)
		vc.mu.Lock()
		if vc.sessions[sid].LastNotifiedReplyKey != cid+":3:newer00000000" {
			vc.mu.Unlock()
			t.Fatalf("committing older announced key regressed LastNotifiedReplyKey to %q", vc.sessions[sid].LastNotifiedReplyKey)
		}
		vc.mu.Unlock()
	})

	t.Run("same_turn_focus_auto_dispatch_preserves_watch_while_cross_session_clears_it", func(t *testing.T) {
		clock := newFakeVoiceClock(time.Date(2026, 6, 1, 12, 40, 0, 0, time.UTC))
		vc := newVoiceConciergeManager(VoiceConfig{Enabled: false}, nil, nil)
		vc.nowFn = clock.Now

		const sidFocus = "vs-same-turn-focus"
		const sidCross = "vs-same-turn-cross"
		vc.mu.Lock()
		vc.sessions[sidFocus] = &voiceSession{
			ID:                     sidFocus,
			TargetWTPID:            8308,
			WatermarkSeeded:        true,
			WatermarkWTPID:         8308,
			LastNotifiedReplyKey:   "cid:1:old",
			AnnouncedReplyKeys:     map[string]struct{}{"cid:1:old": {}},
			PendingDispatchedWatch: true,
			PendingTraceID:         "tr-new-focus",
		}
		vc.sessions[sidCross] = &voiceSession{
			ID:                     sidCross,
			TargetWTPID:            8308,
			WatermarkSeeded:        true,
			WatermarkWTPID:         8308,
			LastNotifiedReplyKey:   "cid:1:old",
			AnnouncedReplyKeys:     map[string]struct{}{"cid:1:old": {}},
			PendingDispatchedWatch: true,
			PendingTraceID:         "tr-old-focus",
		}
		vc.mu.Unlock()

		// Focus auto-dispatch in same turn (preservePendingDispatch=true): watermark advances, watch kept.
		vc.commitPendingReplyWatermark(sidFocus, &voicePendingWatermarkAdvance{WTPID: 8308, MessageKey: "cid:2:new"}, true)
		// Cross-session auto-dispatch (preservePendingDispatch=false): watermark advances, old focus watch cleared.
		vc.commitPendingReplyWatermark(sidCross, &voicePendingWatermarkAdvance{WTPID: 8308, MessageKey: "cid:2:new"}, false)

		vc.mu.Lock()
		defer vc.mu.Unlock()
		if vc.sessions[sidFocus].LastNotifiedReplyKey != "cid:2:new" || !vc.sessions[sidFocus].PendingDispatchedWatch || vc.sessions[sidFocus].PendingTraceID != "tr-new-focus" {
			t.Fatalf("focus same-turn dispatch did not preserve watch cleanly: %+v", vc.sessions[sidFocus])
		}
		if vc.sessions[sidCross].LastNotifiedReplyKey != "cid:2:new" || vc.sessions[sidCross].PendingDispatchedWatch || vc.sessions[sidCross].PendingTraceID != "" {
			t.Fatalf("cross-session dispatch should clear old focus watch: %+v", vc.sessions[sidCross])
		}
	})

	t.Run("done_write_failure_or_bargein_cancel_does_not_commit_watermark", func(t *testing.T) {
		for _, mode := range []string{"done_write_error", "cancel_before_done"} {
			t.Run(mode, func(t *testing.T) {
				clock := newFakeVoiceClock(time.Date(2026, 6, 1, 12, 50, 0, 0, time.UTC))
				var chatStep atomic.Int32
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					if isSummaryLLMRequest(string(raw)) {
						writeOpenAISSEText(w, "主会话已完成最新处理。")
						return
					}
					if chatStep.Add(1) == 1 {
						writeOpenAISSEToolCall(w, "tc_done_1", "get_session_digest", `{"wt_pid":8310}`)
						return
					}
					writeOpenAISSEText(w, "主会话已经修复好了。")
				}))
				defer upstream.Close()

				vc := newVoiceConciergeManager(VoiceConfig{
					Enabled:          true,
					Mode:             "external",
					ExternalOverride: true,
					APIBase:          upstream.URL,
					Model:            "test-light-model",
					APIFormat:        "openai",
					NoKey:            true,
					ToolMode:         voiceToolModeAuto,
				}, nil, nil)
				vc.skipIPCheckForTest = true
				vc.nowFn = clock.Now

				const sid = "vs-done-guard"
				const cid = "33333333-0000-0000-0000-000000000310"
				oldItem := AgyChatItem{Seq: 1, Role: "assistant", Status: "done", Content: "旧进展。"}
				newItem := AgyChatItem{Seq: 2, Role: "assistant", Status: "done", Content: "新进展：接口已修复。"}
				oldKey := buildMainReplyMessageKey(cid, oldItem)
				newKey := buildMainReplyMessageKey(cid, newItem)

				vc.listTabsFn = func() []AgyTabSummary {
					return []AgyTabSummary{{
						WTPID:          8310,
						ConversationID: cid,
						Provider:       providerAgy,
						Title:          "断连测试会话",
						Cwd:            t.TempDir(),
						RunState:       stateIdle,
						MainRunState:   stateIdle,
					}}
				}
				vc.getTranscriptFn = func(convID string) (cachedTranscript, error) {
					return cachedTranscript{items: []AgyChatItem{oldItem, newItem}, runState: stateIdle}, nil
				}

				vc.mu.Lock()
				vc.sessions[sid] = &voiceSession{
					ID:                     sid,
					TargetWTPID:            8310,
					EngineMode:             voiceEngineLightHTTP,
					WatermarkSeeded:        true,
					WatermarkWTPID:         8310,
					LastNotifiedReplyKey:   oldKey,
					AnnouncedReplyKeys:     map[string]struct{}{oldKey: {}},
					PendingDispatchedWatch: true,
					PendingTraceID:         "tr-done-guard",
					UpdatedAt:              clock.Now(),
				}
				vc.mu.Unlock()

				mux := http.NewServeMux()
				vc.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })

				reqCtx, cancelReq := context.WithCancel(context.Background())
				defer cancelReq()
				req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
					"voice_session_id":"vs-done-guard",
					"turn_id":"t-done-guard",
					"focus_wt_pid":8310,
					"text":"进展怎么样了？"
				}`)).WithContext(reqCtx)

				hw := &hookResponseWriter{
					ResponseRecorder: httptest.NewRecorder(),
					onWrite: func(p []byte) error {
						if mode == "done_write_error" && bytes.Contains(p, []byte("event: done")) {
							return io.ErrClosedPipe
						}
						if mode == "cancel_before_done" && bytes.Contains(p, []byte("主会话已经修复好了")) {
							cancelReq()
						}
						return nil
					},
				}
				mux.ServeHTTP(hw, req)

				vc.mu.Lock()
				gotKey := vc.sessions[sid].LastNotifiedReplyKey
				stillPending := vc.sessions[sid].PendingDispatchedWatch
				vc.mu.Unlock()

				if gotKey != oldKey || !stillPending {
					t.Fatalf("%s must NOT commit watermark or clear watch: gotKey=%q want=%q pending=%v",
						mode, gotKey, oldKey, stillPending)
				}

				clock.Advance(25 * time.Second)
				ev, _, _ := vc.prepareNewMainSessionReply(context.Background(), sid, 8310)
				if ev == nil || ev.MessageKey != newKey {
					t.Fatalf("%s should allow reply broadcast after 20s, got %+v", mode, ev)
				}
			})
		}
	})

	t.Run("parallel_tool_fast_path_short_circuit_does_not_commit_watermark", func(t *testing.T) {
		cases := []struct {
			name       string
			secondTool string
			secondArgs string
		}{
			{
				name:       "digest_plus_end_voice_call_hangup_short_circuit",
				secondTool: "end_voice_call",
				secondArgs: `{"reason":"user_requested","farewell_text":"好的，下次见。"}`,
			},
			{
				name:       "digest_plus_navigate_app_ui_error_fast_path",
				secondTool: voiceToolNameNavigateAppUI,
				secondArgs: `{"action":"open_invalid_page_xyz"}`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				clock := newFakeVoiceClock(time.Date(2026, 6, 1, 12, 55, 0, 0, time.UTC))
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					if isSummaryLLMRequest(string(raw)) {
						writeOpenAISSEText(w, "主会话已完成最新处理。")
						return
					}
					writeOpenAISSEToolCalls(w, []struct {
						ID   string
						Name string
						Args string
					}{
						{ID: "tc_par_1", Name: "get_session_digest", Args: `{"wt_pid":8311}`},
						{ID: "tc_par_2", Name: tc.secondTool, Args: tc.secondArgs},
					})
				}))
				defer upstream.Close()

				vc := newVoiceConciergeManager(VoiceConfig{
					Enabled:          true,
					Mode:             "external",
					ExternalOverride: true,
					APIBase:          upstream.URL,
					Model:            "test-light-model",
					APIFormat:        "openai",
					NoKey:            true,
					ToolMode:         voiceToolModeAuto,
				}, nil, nil)
				vc.skipIPCheckForTest = true
				vc.nowFn = clock.Now

				const sid = "vs-parallel-shortcircuit"
				const cid = "33333333-0000-0000-0000-000000000311"
				oldItem := AgyChatItem{Seq: 1, Role: "assistant", Status: "done", Content: "旧状态。"}
				newItem := AgyChatItem{Seq: 2, Role: "assistant", Status: "done", Content: "新状态：构建通过。"}
				oldKey := buildMainReplyMessageKey(cid, oldItem)
				newKey := buildMainReplyMessageKey(cid, newItem)

				vc.listTabsFn = func() []AgyTabSummary {
					return []AgyTabSummary{{
						WTPID:          8311,
						ConversationID: cid,
						Provider:       providerAgy,
						Title:          "短路测试会话",
						Cwd:            t.TempDir(),
						RunState:       stateIdle,
						MainRunState:   stateIdle,
					}}
				}
				vc.getTranscriptFn = func(convID string) (cachedTranscript, error) {
					return cachedTranscript{items: []AgyChatItem{oldItem, newItem}, runState: stateIdle}, nil
				}

				vc.mu.Lock()
				vc.sessions[sid] = &voiceSession{
					ID:                     sid,
					TargetWTPID:            8311,
					EngineMode:             voiceEngineLightHTTP,
					WatermarkSeeded:        true,
					WatermarkWTPID:         8311,
					LastNotifiedReplyKey:   oldKey,
					AnnouncedReplyKeys:     map[string]struct{}{oldKey: {}},
					PendingDispatchedWatch: true,
					PendingTraceID:         "tr-shortcircuit",
					UpdatedAt:              clock.Now(),
				}
				vc.mu.Unlock()

				mux := http.NewServeMux()
				vc.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })

				req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
					"voice_session_id":"vs-parallel-shortcircuit",
					"turn_id":"t-shortcircuit",
					"focus_wt_pid":8311,
					"text":"顺便查下进展并执行操作"
				}`))
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("unexpected status %d: %s", rec.Code, rec.Body.String())
				}

				vc.mu.Lock()
				gotKey := vc.sessions[sid].LastNotifiedReplyKey
				stillPending := vc.sessions[sid].PendingDispatchedWatch
				vc.mu.Unlock()

				if gotKey != oldKey || !stillPending {
					t.Fatalf("%s short-circuit MUST NOT advance watermark or clear watch: gotKey=%q want=%q pending=%v",
						tc.name, gotKey, oldKey, stillPending)
				}

				clock.Advance(25 * time.Second)
				ev, _, _ := vc.prepareNewMainSessionReply(context.Background(), sid, 8311)
				if ev == nil || ev.MessageKey != newKey {
					t.Fatalf("%s should still broadcast unread reply after 20s, got %+v", tc.name, ev)
				}
			})
		}
	})

	t.Run("parsed_transcript_running_guard_overrides_stale_idle_tab", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			toolName string
			toolArgs string
		}{
			{name: "get_session_digest", toolName: "get_session_digest", toolArgs: `{"wt_pid":8312}`},
			{name: "read_session_conversation_recent", toolName: "read_session_conversation", toolArgs: `{"wt_pid":8312,"mode":"recent","turns":6}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				clock := newFakeVoiceClock(time.Date(2026, 6, 1, 12, 58, 0, 0, time.UTC))
				var chatStep atomic.Int32
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if chatStep.Add(1) == 1 {
						writeOpenAISSEToolCall(w, "tc_run_guard", tc.toolName, tc.toolArgs)
						return
					}
					writeOpenAISSEText(w, "我看了下主会话记录，它还在继续跑。")
				}))
				defer upstream.Close()

				vc := newVoiceConciergeManager(VoiceConfig{
					Enabled:          true,
					Mode:             "external",
					ExternalOverride: true,
					APIBase:          upstream.URL,
					Model:            "test-light-model",
					APIFormat:        "openai",
					NoKey:            true,
					ToolMode:         voiceToolModeAuto,
				}, nil, nil)
				vc.skipIPCheckForTest = true
				vc.nowFn = clock.Now

				const sid = "vs-parsed-running"
				const cid = "33333333-0000-0000-0000-000000000312"
				oldItem := AgyChatItem{Seq: 1, Role: "assistant", Status: "done", Content: "旧进展。"}
				midItem := AgyChatItem{Seq: 2, Role: "assistant", Status: "done", Content: "中间结论：还在继续执行。"}
				oldKey := buildMainReplyMessageKey(cid, oldItem)

				// Stale 3s tab cache reports idle, while parsed transcript reports running!
				vc.listTabsFn = func() []AgyTabSummary {
					return []AgyTabSummary{{
						WTPID:          8312,
						ConversationID: cid,
						Provider:       providerAgy,
						Title:          "运行态滞后测试",
						Cwd:            t.TempDir(),
						RunState:       stateIdle,
						MainRunState:   stateIdle,
					}}
				}
				vc.getTranscriptFn = func(convID string) (cachedTranscript, error) {
					return cachedTranscript{items: []AgyChatItem{oldItem, midItem}, runState: stateRunning}, nil
				}

				vc.mu.Lock()
				vc.sessions[sid] = &voiceSession{
					ID:                     sid,
					TargetWTPID:            8312,
					EngineMode:             voiceEngineLightHTTP,
					WatermarkSeeded:        true,
					WatermarkWTPID:         8312,
					LastNotifiedReplyKey:   oldKey,
					AnnouncedReplyKeys:     map[string]struct{}{oldKey: {}},
					PendingDispatchedWatch: true,
					PendingTraceID:         "tr-parsed-running",
					UpdatedAt:              clock.Now(),
				}
				vc.mu.Unlock()

				mux := http.NewServeMux()
				vc.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })

				req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
					"voice_session_id":"vs-parsed-running",
					"turn_id":"t-parsed-running",
					"focus_wt_pid":8312,
					"text":"现在进展到哪了？"
				}`))
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("unexpected status %d: %s", rec.Code, rec.Body.String())
				}

				vc.mu.Lock()
				gotKey := vc.sessions[sid].LastNotifiedReplyKey
				stillPending := vc.sessions[sid].PendingDispatchedWatch
				vc.mu.Unlock()

				if gotKey != oldKey || !stillPending {
					t.Fatalf("%s MUST NOT record watermark when parsed.runState=running (stale tab idle): gotKey=%q want=%q pending=%v",
						tc.name, gotKey, oldKey, stillPending)
				}
			})
		}
	})
}

func TestVoicePushIdleGate_SSEKeepaliveTouchDoesNotPolluteLastDialogEndAt(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC)
	clock := newFakeVoiceClock(t0)

	vc := newVoiceConciergeManager(VoiceConfig{Enabled: false}, nil, nil)
	vc.nowFn = clock.Now
	vc.pingInterval = 5 * time.Millisecond
	vc.pushPollInterval = 5 * time.Second

	const sid = "vs-keepalive-clean"
	const pid uint32 = 8401
	const cid = "44444444-0000-0000-0000-000000000401"

	oldItem := AgyChatItem{Seq: 1, Role: "assistant", Status: "done", Content: "旧消息。"}
	newItem := AgyChatItem{Seq: 2, Role: "assistant", Status: "done", Content: "六十五秒后的新消息。"}
	oldKey := buildMainReplyMessageKey(cid, oldItem)

	var itemsMu sync.Mutex
	curItems := []AgyChatItem{oldItem}

	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{
			WTPID:          pid,
			ConversationID: cid,
			Provider:       providerAgy,
			Title:          "续命会话",
			Cwd:            t.TempDir(),
			RunState:       stateIdle,
			MainRunState:   stateIdle,
		}}
	}
	vc.getTranscriptFn = func(convID string) (cachedTranscript, error) {
		itemsMu.Lock()
		cp := append([]AgyChatItem(nil), curItems...)
		itemsMu.Unlock()
		return cachedTranscript{items: cp, runState: stateIdle}, nil
	}

	vc.mu.Lock()
	vc.sessions[sid] = &voiceSession{
		ID:                   sid,
		TargetWTPID:          pid,
		EngineMode:           voiceEngineLightHTTP,
		LastDialogEndAt:      t0,
		WatermarkSeeded:      true,
		WatermarkWTPID:       pid,
		LastNotifiedReplyKey: oldKey,
		AnnouncedReplyKeys:   map[string]struct{}{oldKey: {}},
		UpdatedAt:            t0,
	}
	vc.mu.Unlock()

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	evCtx, evCancel := context.WithCancel(context.Background())
	defer evCancel()
	evReq, _ := http.NewRequestWithContext(evCtx, http.MethodGet, srv.URL+"/api/voice/events?session_id="+sid+"&focus_wt_pid=8401", nil)
	evResp, err := http.DefaultClient.Do(evReq)
	if err != nil {
		t.Fatalf("connect /api/voice/events: %v", err)
	}
	defer evResp.Body.Close()

	readyCh := make(chan struct{})
	touchedCh := make(chan struct{})
	var clockAdvanced atomic.Bool

	go func() {
		sc := bufio.NewScanner(evResp.Body)
		curEv := ""
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "event:") {
				curEv = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") && curEv == "ready" {
				select {
				case <-readyCh:
				default:
					close(readyCh)
				}
			} else if strings.HasPrefix(line, ": ping") {
				if clockAdvanced.CompareAndSwap(false, true) {
					clock.Advance(65 * time.Second)
				}
				vc.mu.Lock()
				upd := vc.sessions[sid].UpdatedAt
				vc.mu.Unlock()
				if upd.After(t0) {
					select {
					case <-touchedCh:
					default:
						close(touchedCh)
					}
					return
				}
			}
		}
	}()

	select {
	case <-readyCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("events SSE did not become ready")
	}
	select {
	case <-touchedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("60s keepalive ping did not refresh UpdatedAt")
	}
	evCancel()

	vc.mu.Lock()
	gotUpdated := vc.sessions[sid].UpdatedAt
	gotDialogEnd := vc.sessions[sid].LastDialogEndAt
	vc.mu.Unlock()

	if !gotUpdated.Equal(t0.Add(65 * time.Second)) {
		t.Fatalf("expected UpdatedAt refreshed to t0+65s, got %v", gotUpdated)
	}
	if !gotDialogEnd.Equal(t0) {
		t.Fatalf("60s UpdatedAt keepalive MUST NOT pollute LastDialogEndAt: got %v want %v", gotDialogEnd, t0)
	}

	// Because LastDialogEndAt is still t0 (65s ago >= 20s), a new main reply is allowed immediately.
	itemsMu.Lock()
	curItems = append(curItems, newItem)
	itemsMu.Unlock()

	ev, _, _ := vc.prepareNewMainSessionReply(context.Background(), sid, pid)
	if ev == nil || ev.MessageKey != buildMainReplyMessageKey(cid, newItem) {
		t.Fatalf("expected push allowed after 65s keepalive without LastDialogEndAt pollution, got %+v", ev)
	}
}

func TestVoicePushIdleGate_429RejectionsAndConcurrentDeleteDoNotPolluteState(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC)
	clock := newFakeVoiceClock(t0)

	chatEntered := make(chan struct{})
	releaseChat := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-chatEntered:
		default:
			close(chatEntered)
		}
		<-releaseChat
		writeOpenAISSEText(w, "收到。")
	}))
	defer upstream.Close()

	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:          true,
		Mode:             "external",
		ExternalOverride: true,
		APIBase:          upstream.URL,
		Model:            "test-light-model",
		APIFormat:        "openai",
		NoKey:            true,
	}, nil, nil)
	vc.skipIPCheckForTest = true
	vc.nowFn = clock.Now

	const pid uint32 = 8501
	const cid = "55555555-0000-0000-0000-000000000501"
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{
			WTPID:          pid,
			ConversationID: cid,
			Provider:       providerAgy,
			Title:          "并发测试会话",
			Cwd:            t.TempDir(),
			RunState:       stateIdle,
			MainRunState:   stateIdle,
		}}
	}

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })

	// 8a. Concurrency gate 429 (vc.sem full) must NOT touch ActiveDialogTurns or LastDialogEndAt.
	const busySID = "vs-429-sem"
	priorEnd := t0.Add(-30 * time.Second)
	vc.mu.Lock()
	vc.sessions[busySID] = &voiceSession{
		ID:              busySID,
		TargetWTPID:     pid,
		EngineMode:      voiceEngineLightHTTP,
		LastDialogEndAt: priorEnd,
		UpdatedAt:       t0,
	}
	vc.mu.Unlock()

	for i := 0; i < cap(vc.sem); i++ {
		vc.sem <- struct{}{}
	}
	reqSem429 := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
		"voice_session_id":"vs-429-sem",
		"turn_id":"t-429-sem",
		"focus_wt_pid":8501,
		"text":"并发满了测试"
	}`))
	recSem429 := httptest.NewRecorder()
	mux.ServeHTTP(recSem429, reqSem429)
	for i := 0; i < cap(vc.sem); i++ {
		<-vc.sem
	}
	if recSem429.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when sem full, got %d", recSem429.Code)
	}
	vc.mu.Lock()
	if vc.sessions[busySID].ActiveDialogTurns != 0 || !vc.sessions[busySID].LastDialogEndAt.Equal(priorEnd) {
		vc.mu.Unlock()
		t.Fatalf("sem 429 polluted dialog state: active=%d end=%v want=%v",
			vc.sessions[busySID].ActiveDialogTurns, vc.sessions[busySID].LastDialogEndAt, priorEnd)
	}
	vc.mu.Unlock()

	// 8b. Rate-limit 429 must NOT touch ActiveDialogTurns or LastDialogEndAt.
	vc.mu.Lock()
	vc.rateTimestamps = make([]time.Time, voiceRateLimitCount)
	for i := range vc.rateTimestamps {
		vc.rateTimestamps[i] = t0
	}
	vc.mu.Unlock()

	reqRate429 := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
		"voice_session_id":"vs-429-sem",
		"turn_id":"t-429-rate",
		"focus_wt_pid":8501,
		"text":"限流测试"
	}`))
	recRate429 := httptest.NewRecorder()
	mux.ServeHTTP(recRate429, reqRate429)
	if recRate429.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on rate limit, got %d", recRate429.Code)
	}
	vc.mu.Lock()
	if vc.sessions[busySID].ActiveDialogTurns != 0 || !vc.sessions[busySID].LastDialogEndAt.Equal(priorEnd) {
		vc.mu.Unlock()
		t.Fatalf("rate-limit 429 polluted dialog state: active=%d end=%v want=%v",
			vc.sessions[busySID].ActiveDialogTurns, vc.sessions[busySID].LastDialogEndAt, priorEnd)
	}
	vc.rateTimestamps = nil
	vc.mu.Unlock()

	// 8b2. turnCache replay must NOT touch ActiveDialogTurns or LastDialogEndAt.
	vc.putTurnCacheWithUIAction(busySID, "t-replay-1", "缓存回复", nil, nil, nil, nil)
	clock.Advance(5 * time.Second)
	reqReplay := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
		"voice_session_id":"vs-429-sem",
		"turn_id":"t-replay-1",
		"focus_wt_pid":8501,
		"text":"重放测试"
	}`))
	recReplay := httptest.NewRecorder()
	mux.ServeHTTP(recReplay, reqReplay)
	if recReplay.Code != http.StatusOK || !strings.Contains(recReplay.Body.String(), `"replayed":true`) {
		t.Fatalf("expected cached replay 200, got %d %s", recReplay.Code, recReplay.Body.String())
	}
	vc.mu.Lock()
	if vc.sessions[busySID].ActiveDialogTurns != 0 || !vc.sessions[busySID].LastDialogEndAt.Equal(priorEnd) {
		vc.mu.Unlock()
		t.Fatalf("turnCache replay polluted dialog state: active=%d end=%v want=%v",
			vc.sessions[busySID].ActiveDialogTurns, vc.sessions[busySID].LastDialogEndAt, priorEnd)
	}
	vc.mu.Unlock()

	// 8c. Deleting and recreating the same session ID concurrently during an active dialog turn
	// must not panic, underflow, or decrement/overwrite the recreated session's dialog state.
	const delSID = "vs-concurrent-delete"
	delDone := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
			"voice_session_id":"vs-concurrent-delete",
			"turn_id":"t-del-1",
			"focus_wt_pid":8501,
			"text":"中途删会话测试"
		}`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		delDone <- rec.Code
	}()

	select {
	case <-chatEntered:
	case <-time.After(3 * time.Second):
		t.Fatalf("chat turn did not enter upstream")
	}

	recreatedEnd := clock.Now().Add(-40 * time.Second)
	recreated := &voiceSession{
		ID:                delSID,
		TargetWTPID:       pid,
		EngineMode:        voiceEngineLightHTTP,
		ActiveDialogTurns: 1,
		LastDialogEndAt:   recreatedEnd,
		UpdatedAt:         clock.Now(),
	}
	vc.mu.Lock()
	delete(vc.sessions, delSID)
	vc.sessions[delSID] = recreated
	vc.mu.Unlock()

	close(releaseChat)
	select {
	case code := <-delDone:
		if code != http.StatusOK {
			t.Fatalf("expected clean exit after concurrent delete, got %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("chat turn did not finish after concurrent delete")
	}

	vc.mu.Lock()
	if vc.sessions[delSID] != recreated || recreated.ActiveDialogTurns != 1 || !recreated.LastDialogEndAt.Equal(recreatedEnd) {
		vc.mu.Unlock()
		t.Fatalf("old turn defer polluted recreated session: active=%d end=%v want=%v",
			recreated.ActiveDialogTurns, recreated.LastDialogEndAt, recreatedEnd)
	}
	vc.mu.Unlock()
}
