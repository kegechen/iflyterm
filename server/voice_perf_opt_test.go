package main

import (
	"bytes"
	"context"
	"encoding/json"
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
)

func TestEdgeTTSShortPhraseCacheLRUExpiryAndByteCap(t *testing.T) {
	svc := newEdgeTTSService()
	svc.disablePrewarm = true
	voice := edgeTTSDefaultVoice
	rate := "+5%"
	pitch := "+0Hz"

	// Put & hit short phrase; verify defensive copy isolation.
	orig := []byte("ID3-mock-mp3-audio-payload")
	svc.putCachedAudio("准备好了，要发吗？", voice, rate, pitch, orig)
	orig[0] = 'X' // mutate caller slice

	got, ok := svc.getCachedAudio("准备好了，要发吗？", voice, rate, pitch)
	if !ok {
		t.Fatalf("expected cache hit for short phrase")
	}
	if string(got) != "ID3-mock-mp3-audio-payload" {
		t.Fatalf("cache mutated by caller slice: got=%q", string(got))
	}
	got[0] = 'Y' // mutate returned slice
	got2, ok := svc.getCachedAudio("准备好了，要发吗？", voice, rate, pitch)
	if !ok || string(got2) != "ID3-mock-mp3-audio-payload" {
		t.Fatalf("cache mutated by reader slice: got=%q", string(got2))
	}

	// Expiry + re-insert must NOT leave orphan list nodes that later evict the fresh entry.
	hotKey := svc.cacheKey("热句测试", voice, rate, pitch)
	svc.putCachedAudio("热句测试", voice, rate, pitch, []byte("v1"))
	svc.cacheMu.Lock()
	svc.cacheMap[hotKey].Value.(*edgeTTSCacheEntry).expiresAt = time.Now().Add(-time.Second)
	svc.cacheMu.Unlock()
	if _, ok := svc.getCachedAudio("热句测试", voice, rate, pitch); ok {
		t.Fatalf("expired entry should miss")
	}
	svc.putCachedAudio("热句测试", voice, rate, pitch, []byte("v2"))
	// Insert 63 distinct entries and touch hot entry; hot entry must remain at front (true LRU).
	for i := 0; i < edgeTTSCacheMaxItems-1; i++ {
		svc.putCachedAudio(fmt.Sprintf("填充%d", i), voice, rate, pitch, []byte("pad"))
		if i == 30 {
			if _, ok := svc.getCachedAudio("热句测试", voice, rate, pitch); !ok {
				t.Fatalf("hot entry unexpectedly evicted before cap")
			}
		}
	}
	// Adding one more should evict oldest untouched entry, NOT the recently accessed hot entry.
	svc.putCachedAudio("触发淘汰", voice, rate, pitch, []byte("extra"))
	if v, ok := svc.getCachedAudio("热句测试", voice, rate, pitch); !ok || string(v) != "v2" {
		t.Fatalf("true LRU failed: hot entry should survive eviction, got ok=%v v=%q", ok, string(v))
	}

	// Explicit total byte budget cap (8 MiB): 40 * 240 KiB = 9.6 MiB must evict down to <= 8 MiB.
	svcBytes := newEdgeTTSService()
	svcBytes.disablePrewarm = true
	chunk240K := bytes.Repeat([]byte("A"), 240*1024)
	for i := 0; i < 40; i++ {
		svcBytes.putCachedAudio(fmt.Sprintf("大音频%d", i), voice, rate, pitch, chunk240K)
	}
	svcBytes.cacheMu.Lock()
	totBytes := svcBytes.cacheBytes
	totItems := svcBytes.cacheList.Len()
	svcBytes.cacheMu.Unlock()
	if totBytes > edgeTTSCacheMaxBytes {
		t.Fatalf("cache bytes exceeded cap %d: got %d (%d items)", edgeTTSCacheMaxBytes, totBytes, totItems)
	}

	// Overlong phrase (>80 runes) must not be cached.
	longText := strings.Repeat("测试", 45)
	svc.putCachedAudio(longText, voice, rate, pitch, []byte("long-audio"))
	if _, ok := svc.getCachedAudio(longText, voice, rate, pitch); ok {
		t.Fatalf("overlong phrase should not be cached")
	}

	// Concurrent race check.
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				txt := fmt.Sprintf("回执%d-%d", gid, i)
				svc.putCachedAudio(txt, voice, rate, pitch, []byte("mp3"))
				_, _ = svc.getCachedAudio(txt, voice, rate, pitch)
			}
		}(g)
	}
	wg.Wait()

	svc.cacheMu.Lock()
	n := len(svc.cacheMap)
	ln := svc.cacheList.Len()
	svc.cacheMu.Unlock()
	if n != ln || n > edgeTTSCacheMaxItems {
		t.Fatalf("cache map/list mismatch or cap exceeded %d: map=%d list=%d", edgeTTSCacheMaxItems, n, ln)
	}
}

func TestEdgeTTSWarmConnCooldownReaperAndClose(t *testing.T) {
	svc := newEdgeTTSService()
	// Verify failure cooldown prevents immediate redial.
	svc.warmMu.Lock()
	svc.warmFailUntil = time.Now().Add(edgeTTSWarmFailCooldown)
	svc.warmMu.Unlock()
	svc.PrewarmAsync()
	svc.warmMu.Lock()
	dialing := svc.warmDialing
	svc.warmMu.Unlock()
	if dialing {
		t.Fatalf("PrewarmAsync should respect failure cooldown and skip dialing")
	}

	// Verify takeWarmConn stops reaper timer and drops expired warm entries.
	var reaperFired atomic.Bool
	reaper := time.AfterFunc(10*time.Second, func() { reaperFired.Store(true) })
	svc.warmMu.Lock()
	svc.warmConn = &edgeTTSWarmConn{
		conn:      nil,
		createdAt: time.Now().Add(-20 * time.Second),
		reaper:    reaper,
	}
	svc.warmMu.Unlock()
	if got := svc.takeWarmConn(); got != nil {
		t.Fatalf("expected nil from expired/empty warmConn")
	}
	if reaper.Stop() {
		t.Fatalf("expected takeWarmConn to have already stopped reaper timer")
	}

	// Verify Close stops reaper and blocks future PrewarmAsync.
	reaper2 := time.AfterFunc(10*time.Second, func() { reaperFired.Store(true) })
	svc.warmMu.Lock()
	svc.warmConn = &edgeTTSWarmConn{
		conn:      nil,
		createdAt: time.Now(),
		reaper:    reaper2,
	}
	svc.warmFailUntil = time.Time{}
	svc.warmMu.Unlock()
	svc.Close()
	if reaper2.Stop() {
		t.Fatalf("expected Close to have already stopped reaper timer")
	}
	svc.PrewarmAsync()
	svc.warmMu.Lock()
	closedDialing := svc.warmDialing
	svc.warmMu.Unlock()
	if closedDialing || reaperFired.Load() {
		t.Fatalf("closed service must not dial or fire reaper")
	}
}

func TestVoiceFilePriorityDeduplicationUpgrade(t *testing.T) {
	// Write a temporary ~/.pi/agent/models.json containing the SAME model as voice_file
	// plus another auto-discovered model, proving voice_file (+30) wins dedup AND keeps fallback.
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	piDir := filepath.Join(tmpHome, ".pi", "agent")
	if err := os.MkdirAll(piDir, 0o700); err != nil {
		t.Fatalf("mkdir pi dir: %v", err)
	}
	piModelsJSON := `{
		"providers": {
			"demo": {
				"baseUrl": "https://api.example.com/v1",
				"apiKey": "sk-test",
				"api": "openai-completions",
				"models": [
					{"id": "fast-flash-explicit"},
					{"id": "other-flash-model"}
				]
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(piDir, "models.json"), []byte(piModelsJSON), 0o600); err != nil {
		t.Fatalf("write models.json: %v", err)
	}

	fallback := VoiceConfig{
		Enabled:   true,
		APIBase:   "https://api.example.com/v1",
		Model:     "fast-flash-explicit",
		APIFormat: "openai",
		APIKey:    "sk-test",
	}
	cands := resolveAutoLightVoiceCandidates("pi", fallback, nil)
	if len(cands) == 0 {
		t.Fatalf("expected at least voice_file candidate")
	}
	if cands[0].Source != "voice_file" || cands[0].Config.Model != "fast-flash-explicit" {
		t.Fatalf("expected explicit voice_file to win dedup & rank #1 even for targetProvider=pi (+25), got source=%q model=%q score=%d",
			cands[0].Source, cands[0].Config.Model, cands[0].Score)
	}
	if cands[0].Score != scoreFastLightModel("fast-flash-explicit")+30 {
		t.Fatalf("expected voice_file +30 bonus, got score=%d", cands[0].Score)
	}
}

func TestVoicePendingDraftSingleToolShortCircuit(t *testing.T) {
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		if n == 1 {
			args := `{"wt_pid":22388,"structured_prompt":"在登录页表单添加回车键提交并防重复提交","summary":"登录页加回车提交","read_only_query":false}`
			chunk := map[string]any{
				"choices": []any{
					map[string]any{
						"delta": map[string]any{
							"tool_calls": []any{
								map[string]any{
									"index": 0,
									"id":    "call_draft_1",
									"type":  "function",
									"function": map[string]any{
										"name":      "propose_dispatch_to_agent",
										"arguments": args,
									},
								},
							},
						},
					},
				},
			}
			b, _ := json.Marshal(chunk)
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
		t.Errorf("unexpected 2nd upstream LLM call #%d after single-tool pending draft short-circuit", n)
		fmt.Fprintf(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:   true,
		APIBase:   upstream.URL,
		Model:     "test-fast-flash",
		APIFormat: "openai",
		NoKey:     true,
	}, nil, nil)
	vc.skipIPCheckForTest = true
	vc.tts.disablePrewarm = true
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{
			WTPID:          22388,
			ConversationID: "conv-test-22388",
			Title:          "Test Session",
			RunState:       stateIdle,
			Provider:       "agy",
		}}
	}

	reqBody := map[string]any{
		"voice_session_id": "vs_short_circuit",
		"turn_id":          "turn_sc_1",
		"text":             "帮我给登录页加个回车提交功能，整理好方案给我确认",
		"focus_wt_pid":     22388,
		"mode":             "brainstorm",
	}
	raw, _ := json.Marshal(reqBody)
	req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	vc.handleVoiceChat(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "event: pending_dispatch") {
		t.Fatalf("expected pending_dispatch SSE event, got: %s", body)
	}
	if !strings.Contains(body, "收到，我整理成：登录页加回车提交，你看可以发吗？") {
		t.Fatalf("expected natural short-circuit summary confirmation prompt, got: %s", body)
	}
	if got := upstreamCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 upstream LLM call (short-circuited), got %d", got)
	}
}

func TestVoiceSafeReadOnlyRightHandDoubleNegationAndTroubleshootingAllowed(t *testing.T) {
	blocked := []string{
		"查看状态，不重启服务不行",
		"查看代码，不修改 auth.go 不可",
	}
	for _, p := range blocked {
		if ok, _ := isSafeReadOnlyVoiceDispatch(p, "检查"); ok {
			t.Fatalf("expected right-hand double negation to be rejected: %q", p)
		}
	}
	allowed := []string{
		"查看服务状态分析为什么不可用",
		"查看日志确认接口是否不可达",
		"查看日志确认节点为什么不可访问",
	}
	for _, p := range allowed {
		if ok, reason := isSafeReadOnlyVoiceDispatch(p, "排障只读查询"); !ok {
			t.Fatalf("expected troubleshooting read-only query to pass: %q (reason=%s)", p, reason)
		}
	}
}

func TestVoiceFocusSnapshotSWRCacheInvalidationAndConcurrency(t *testing.T) {
	vc := newVoiceConciergeManager(VoiceConfig{}, nil, nil)
	vc.focusSnapCache = map[uint32]*voiceFocusSnapEntry{
		22388: {
			json:      `{"session":{"wt_pid":22388}}`,
			convID:    "conv-1",
			cwd:       "/workspace/demo",
			updatedAt: time.Now(),
		},
	}
	got := vc.buildFocusContextSnapshotJSON(22388)
	if !strings.Contains(got, `"wt_pid":22388`) {
		t.Fatalf("expected warm SWR snapshot hit, got %q", got)
	}

	// Stale snapshot should return stale value immediately while refreshing in background
	// and must not overwrite valid cache when refresh produces empty snap (mgr == nil).
	vc.focusSnapMu.Lock()
	vc.focusSnapCache[22388].updatedAt = time.Now().Add(-(voiceFocusSnapFreshTTL + 2*time.Second))
	vc.focusSnapMu.Unlock()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = vc.buildFocusContextSnapshotJSON(22388)
		}()
	}
	wg.Wait()
	// Wait briefly for background async refresh goroutine to finish cleanly.
	time.Sleep(30 * time.Millisecond)
	vc.focusSnapMu.Lock()
	preserved := vc.focusSnapCache[22388].json
	stillRefreshing := vc.focusSnapCache[22388].refreshing
	vc.focusSnapMu.Unlock()
	if preserved == "" || stillRefreshing {
		t.Fatalf("expected preserved snapshot and refreshing=false, got preserved=%q refreshing=%v", preserved, stillRefreshing)
	}

	// Explicit invalidation must remove the entry immediately.
	vc.invalidateFocusSnapshot(22388)
	vc.focusSnapMu.Lock()
	_, exists := vc.focusSnapCache[22388]
	vc.focusSnapMu.Unlock()
	if exists {
		t.Fatalf("expected invalidateFocusSnapshot to delete cached entry")
	}
}

func TestVoiceExplicitSendConfirmationExpandedPhrasesAndGuards(t *testing.T) {
	allowed := []string{
		"可以发", "可以发。", "好的发", "那就发", "对，发", "好，发", "嗯，发",
		"对，发吧", "是的，发送", "没错，直接发", "好嘞，发过去",
		"发给他", "发给它", "给他发吧", "发一下", "发送一下",
		"就按这个发吧", "按这个直接发",
	}
	for _, s := range allowed {
		if !isExplicitVoiceSendConfirmation(s) {
			t.Fatalf("expected explicit send confirmation to pass: %q", s)
		}
	}
	// Bare single-char "发" must STILL be rejected by isExplicitVoiceSendConfirmation (noise guard),
	// and only allowed by isPendingDraftVoiceConfirm when a draft or assistant ask-to-send exists.
	if isExplicitVoiceSendConfirmation("发") {
		t.Fatalf("bare single-char '发' must not match isExplicitVoiceSendConfirmation without context")
	}
	if !isPendingDraftVoiceConfirm("发") || !isPendingDraftVoiceConfirm("确认") {
		t.Fatalf("isPendingDraftVoiceConfirm should accept '发' and '确认'")
	}

	blocked := []string{
		"可以发吗", "好的发了吗", "对，不能发", "是的，先修改完再发",
		"发给他之前先看看", "帮我发个指令把表删了", "如果没问题就发给他",
	}
	for _, s := range blocked {
		if isExplicitVoiceSendConfirmation(s) || isPendingDraftVoiceConfirm(s) {
			t.Fatalf("expected guarded phrase to be rejected: %q", s)
		}
	}

	if !looksLikeAssistantAskedToSend("方案整理好了，要发吗？") {
		t.Fatalf("expected assistant ask-to-send to match")
	}
	if looksLikeAssistantAskedToSend("环境准备好了，测试通过。") {
		t.Fatalf("bare '准备好了' status statement must NOT match looksLikeAssistantAskedToSend")
	}
	for _, receipt := range []string{
		"好的，已经发过去了。",
		"好的，主会话正在忙，已排入待发队列。",
		"好的，已直接发给电脑查日志。",
		"已发给电脑执行。",
		"已取消派发。",
	} {
		if looksLikeAssistantAskedToSend(receipt) {
			t.Fatalf("already-sent/cancelled receipt must not match looksLikeAssistantAskedToSend: %q", receipt)
		}
	}
}

func TestVoiceLastAssistantAskedToSendInvalidatedByConfirmAndTTL(t *testing.T) {
	now := time.Now()
	vc := newVoiceConciergeManager(VoiceConfig{}, nil, nil)
	vc.nowFn = func() time.Time { return now }

	vc.appendSessionTurnWithID("vs_ttl", "t1", "整理方案", "方案准备好了，要发吗？")
	if !vc.lastAssistantAskedToSend("vs_ttl") {
		t.Fatalf("expected lastAssistantAskedToSend=true immediately after ask")
	}

	// Button confirm resolution must immediately invalidate lastAssistantAskedToSend even if
	// s.Messages was not appended with a new assistant turn (P0-1).
	now = now.Add(2 * time.Second)
	vc.markSessionDispatchResolved("vs_ttl")
	if vc.lastAssistantAskedToSend("vs_ttl") {
		t.Fatalf("expected lastAssistantAskedToSend=false immediately after markSessionDispatchResolved")
	}

	// New ask re-arms it, and >5m TTL expires it.
	now = now.Add(2 * time.Second)
	vc.appendSessionTurnWithID("vs_ttl", "t2", "再整理个新方案", "新方案好了，要发吗？")
	if !vc.lastAssistantAskedToSend("vs_ttl") {
		t.Fatalf("expected new ask after resolution to re-arm lastAssistantAskedToSend")
	}
	now = now.Add(voiceDispatchTTL + time.Second)
	if vc.lastAssistantAskedToSend("vs_ttl") {
		t.Fatalf("expected lastAssistantAskedToSend=false after 5m TTL")
	}
}

func TestVoiceConfirmedSendShortLegitimateRefusalNotForcedToRetry(t *testing.T) {
	// P1-3: if user says "发" after an ask but model reasonably answers with a short refusal
	// ("目前没有待发送的需求。"), server must NOT force a retry or coerce hallucinated dispatch.
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		chunk := map[string]any{
			"choices": []any{
				map[string]any{
					"delta": map[string]any{"content": "目前没有待发送的需求。"},
				},
			},
		}
		b, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
	}))
	defer upstream.Close()

	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:   true,
		APIBase:   upstream.URL,
		Model:     "test-fast-flash",
		APIFormat: "openai",
		NoKey:     true,
	}, nil, nil)
	vc.skipIPCheckForTest = true
	vc.tts.disablePrewarm = true
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 22388, ConversationID: "conv-1", RunState: stateIdle, Provider: "agy"}}
	}
	vc.appendSessionTurnWithID("vs_refuse", "t_prev", "聊聊", "这个方案要发吗？")

	raw, _ := json.Marshal(map[string]any{
		"voice_session_id": "vs_refuse",
		"turn_id":          "t_refuse_1",
		"text":             "发",
		"focus_wt_pid":     22388,
		"mode":             "brainstorm",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	vc.handleVoiceChat(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "目前没有待发送的需求") {
		t.Fatalf("expected legitimate short refusal to pass through, got: %s", rec.Body.String())
	}
	if got := upstreamCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 upstream call without forced retry, got %d", got)
	}
}

func TestVoiceConfirmedSendWithoutPendingDraftForcesDispatchAndSuppressesRepeatAsk(t *testing.T) {
	// Reproduces the real live bug:
	// Turn 1: LLM verbally asked "方案整理好了，要发吗？" WITHOUT calling propose_dispatch_to_agent (pending == null).
	// Turn 2: User says "可以发。" (or "发"). Even if LLM on step 0 still tries to ask "确认要发吗？"
	// without calling propose_dispatch_to_agent, server buffers & discards the repeat question and
	// runs one deterministic correction pass that invokes propose_dispatch_to_agent -> auto_dispatched!
	var upstreamCalls atomic.Int32
	var dispatchedPrompt string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		if n == 1 {
			// Step 0: stubborn model forgets tool call and repeats "确认要发吗？"
			chunk := map[string]any{
				"choices": []any{
					map[string]any{
						"delta": map[string]any{"content": "确认要发吗？"},
					},
				},
			}
			b, _ := json.Marshal(chunk)
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
		// Step 1 (after server correction prompt): invokes propose_dispatch_to_agent
		args := `{"wt_pid":22388,"structured_prompt":"按方案A执行双APK体积隔离改造","summary":"按方案A执行双APK改造","read_only_query":false}`
		chunk := map[string]any{
			"choices": []any{
				map[string]any{
					"delta": map[string]any{
						"tool_calls": []any{
							map[string]any{
								"index": 0,
								"id":    "call_confirm_dispatch_1",
								"type":  "function",
								"function": map[string]any{
									"name":      "propose_dispatch_to_agent",
									"arguments": args,
								},
							},
						},
					},
				},
			},
		}
		b, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()

	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:   true,
		APIBase:   upstream.URL,
		Model:     "test-fast-flash",
		APIFormat: "openai",
		NoKey:     true,
	}, nil, nil)
	vc.skipIPCheckForTest = true
	vc.tts.disablePrewarm = true
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{
			WTPID:          22388,
			ConversationID: "conv-test-22388",
			Title:          "Test Session",
			RunState:       stateIdle,
			Provider:       "agy",
		}}
	}
	vc.dispatchFn = func(ctx context.Context, targetCID string, targetPID uint32, text string, enqueueIfBusy bool, targetState string) (string, error) {
		dispatchedPrompt = text
		return "direct", nil
	}

	// Seed prior turn where assistant asked "要发吗？" WITHOUT creating a pending draft.
	vc.appendSessionTurnWithID("vs_repeat_bug", "t_prev", "就按方案A改一下", "方案整理好了，要发吗？")

	reqBody := map[string]any{
		"voice_session_id": "vs_repeat_bug",
		"turn_id":          "t_confirm_1",
		"text":             "发",
		"focus_wt_pid":     22388,
		"mode":             "brainstorm",
	}
	raw, _ := json.Marshal(reqBody)
	req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	vc.handleVoiceChat(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "确认要发吗") {
		t.Fatalf("repeat confirmation prompt leaked to SSE client: %s", body)
	}
	if !strings.Contains(body, "event: auto_dispatched") {
		t.Fatalf("expected auto_dispatched SSE event after forced correction, got: %s", body)
	}
	if !strings.Contains(dispatchedPrompt, "方案A") {
		t.Fatalf("expected confirmed prompt to be dispatched, got %q", dispatchedPrompt)
	}
	if got := upstreamCalls.Load(); got != 2 {
		t.Fatalf("expected exactly 2 upstream calls (1 rejected repeat-ask + 1 forced dispatch), got %d", got)
	}
}

func TestVoiceA1ReasoningEffortSkipInjectAndZeroLeak(t *testing.T) {
	// 1. Model allow/skip rules
	wantSend := []string{
		"deepseek-v4.1-flash",
		"gateway/deepseek-v4.1-flash",
		"gemini-2.5-flash",
		"qwen3-max",
		"gpt-5-mini",
	}
	for _, m := range wantSend {
		if !shouldSendReasoningEffortNone(m) {
			t.Fatalf("expected shouldSendReasoningEffortNone(%q) == true", m)
		}
	}
	wantSkip := []string{
		"", "o1", "o1-mini", "o1-preview", "openai/o3", "o3-mini", "o4-mini",
		"gpt-3.5-turbo", "gpt-4o", "gpt-4o-mini", "openai/gpt-4o-2024-08-06",
	}
	for _, m := range wantSkip {
		if shouldSendReasoningEffortNone(m) {
			t.Fatalf("expected shouldSendReasoningEffortNone(%q) == false", m)
		}
	}

	// 2. OpenAI stream injects reasoning_effort:"none", preserves full tools, and counts reasoning_content WITHOUT leaking to onDelta.
	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		gotPayload = body
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"内部思考步骤一\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning\":\"补充推理\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"你好，已经收到。\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:   true,
		APIBase:   srv.URL,
		Model:     "vendor/deepseek-v4.1-flash",
		APIFormat: "openai",
		NoKey:     true,
	}, nil, nil)
	vc.skipIPCheckForTest = true
	vc.httpClient = srv.Client()

	// 2a. Default gated mode: injects reasoning_effort:"none", attaches stable compact Core tool set,
	// and counts reasoning_content WITHOUT leaking to onDelta.
	var spoken strings.Builder
	var reasoningCount int
	_, err := vc.callUpstreamStreamWithConfigTracked(
		context.Background(),
		vc.currentConfig(),
		[]voiceMessage{{Role: "user", Content: "你好"}},
		func(d string) { spoken.WriteString(d) },
		func(n int) { reasoningCount += n },
	)
	if err != nil {
		t.Fatalf("callUpstreamStreamWithConfigTracked failed: %v", err)
	}
	if gotPayload["reasoning_effort"] != "none" {
		t.Fatalf("expected reasoning_effort=none in payload, got %#v", gotPayload["reasoning_effort"])
	}
	gatedTools1, _ := gotPayload["tools"].([]any)
	wantCoreNames := []string{
		"end_voice_call",
		"propose_dispatch_to_agent",
		"save_to_input_draft",
		"remember_user_preference",
		"propose_voice_rule_change",
		voiceToolNameNavigateAppUI,
	}
	if len(gatedTools1) != len(wantCoreNames) {
		t.Fatalf("default gated mode should attach compact Core set (%d), got %d", len(wantCoreNames), len(gatedTools1))
	}
	for i, wantName := range wantCoreNames {
		td, _ := gatedTools1[i].(map[string]any)
		fn, _ := td["function"].(map[string]any)
		if gotName, _ := fn["name"].(string); gotName != wantName {
			t.Fatalf("gated Core tool order[%d] = %q, want %q", i, gotName, wantName)
		}
	}
	gatedJSON1, _ := json.Marshal(gatedTools1)

	// Repeat gated call to verify byte-identical tool prefix for KV Prefix Cache stability.
	gotPayload = nil
	if _, err := vc.callUpstreamStreamWithConfigTracked(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "再聊一句"}}, nil, nil); err != nil {
		t.Fatalf("second gated call failed: %v", err)
	}
	gatedJSON2, _ := json.Marshal(gotPayload["tools"])
	if string(gatedJSON1) != string(gatedJSON2) {
		t.Fatalf("gated Core tool JSON must be byte-identical across turns for KV Prefix Cache")
	}
	if spoken.String() != "你好，已经收到。" {
		t.Fatalf("reasoning content leaked or corrupted spoken delta: got %q", spoken.String())
	}
	if reasoningCount != len([]rune("内部思考步骤一"))+len([]rune("补充推理")) {
		t.Fatalf("unexpected reasoning_chars count: got %d want %d", reasoningCount, len([]rune("内部思考步骤一"))+len([]rune("补充推理")))
	}

	// 2b. Explicit tool_mode="auto": preserves full 14 tools from voiceConciergeToolDefs().
	gotPayload = nil
	autoCfg := vc.currentConfig()
	autoCfg.ToolMode = "auto"
	if _, err := vc.callUpstreamStreamWithConfigTracked(context.Background(), autoCfg, []voiceMessage{{Role: "user", Content: "你好"}}, nil, nil); err != nil {
		t.Fatalf("auto mode call failed: %v", err)
	}
	autoTools, _ := gotPayload["tools"].([]any)
	if len(autoTools) != len(voiceConciergeToolDefs()) {
		t.Fatalf("tool_mode=auto must preserve full 14 tools: got %d want %d", len(autoTools), len(voiceConciergeToolDefs()))
	}

	// 3. Skip model (gpt-4o) must NOT send reasoning_effort.
	gotPayload = nil
	skipCfg := vc.currentConfig()
	skipCfg.Model = "gpt-4o-mini"
	if _, err := vc.callUpstreamStreamWithConfigTracked(context.Background(), skipCfg, []voiceMessage{{Role: "user", Content: "hi"}}, nil, nil); err != nil {
		t.Fatalf("skip model call failed: %v", err)
	}
	if _, has := gotPayload["reasoning_effort"]; has {
		t.Fatalf("gpt-4o-mini must not send reasoning_effort, got %#v", gotPayload["reasoning_effort"])
	}
}

func TestVoiceA1ReasoningEffort400FallbackNegCacheAndConfigClear(t *testing.T) {
	var totalReqs atomic.Int32
	var seenReasoningEffort atomic.Int32
	var seenEnableThinking atomic.Int32
	var seenThinkingObj atomic.Int32
	var seenChatTemplate atomic.Int32
	var rejectAll atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		totalReqs.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if rejectAll.Load() {
			http.Error(w, `{"error":"invalid request"}`, http.StatusBadRequest)
			return
		}
		if _, has := body["reasoning_effort"]; has {
			seenReasoningEffort.Add(1)
			http.Error(w, `{"error":"unknown parameter: reasoning_effort"}`, http.StatusBadRequest)
			return
		}
		if _, has := body["enable_thinking"]; has {
			seenEnableThinking.Add(1)
			http.Error(w, `{"error":"unknown parameter: enable_thinking"}`, http.StatusBadRequest)
			return
		}
		if _, has := body["thinking"]; has {
			seenThinkingObj.Add(1)
			http.Error(w, `{"error":"unknown parameter: thinking"}`, http.StatusBadRequest)
			return
		}
		if _, has := body["chat_template_kwargs"]; has {
			seenChatTemplate.Add(1)
			http.Error(w, `{"error":"unknown parameter: chat_template_kwargs"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:   true,
		APIBase:   srv.URL,
		Model:     "custom-fast-model",
		APIFormat: "openai",
		NoKey:     true,
	}, nil, nil)
	vc.skipIPCheckForTest = true
	vc.httpClient = srv.Client()
	vc.nowFn = func() time.Time { return now }

	// Turn 1: reasoning_effort:none -> 400 -> same-turn single retry enable_thinking:false -> 400 -> cursor advances to thinking_disabled.
	if _, err := vc.callUpstreamStreamWithConfigTracked(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "1"}}, nil, nil); err == nil {
		t.Fatalf("expected turn 1 error when both reasoning_effort and enable_thinking are rejected")
	}
	if seenReasoningEffort.Load() != 1 || seenEnableThinking.Load() != 1 {
		t.Fatalf("expected turn 1 to try reasoning_effort then enable_thinking, got re=%d et=%d", seenReasoningEffort.Load(), seenEnableThinking.Load())
	}

	// Turn 2: thinking:{type:disabled} -> 400 -> same-turn retry chat_template_kwargs -> 400 -> cursor advances to omit.
	if _, err := vc.callUpstreamStreamWithConfigTracked(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "2"}}, nil, nil); err == nil {
		t.Fatalf("expected turn 2 error when both thinking and chat_template_kwargs are rejected")
	}
	if seenThinkingObj.Load() != 1 || seenChatTemplate.Load() != 1 {
		t.Fatalf("expected turn 2 to try thinking then chat_template_kwargs, got th=%d ct=%d", seenThinkingObj.Load(), seenChatTemplate.Load())
	}

	// Turn 3: cursor is now omit -> succeeds in 1 request with NO thinking parameters.
	var out strings.Builder
	reqsBefore := totalReqs.Load()
	if _, err := vc.callUpstreamStreamWithConfigTracked(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "3"}}, func(s string) { out.WriteString(s) }, nil); err != nil {
		t.Fatalf("turn 3 at omit should succeed: %v", err)
	}
	if out.String() != "ok" || totalReqs.Load()-reqsBefore != 1 {
		t.Fatalf("turn 3 must hit cached omit in 1 req: out=%q deltaReqs=%d", out.String(), totalReqs.Load()-reqsBefore)
	}

	// TTL expiry (6h + 1m): re-probes from reasoning_effort_none.
	now = now.Add(voiceReasoningNegCacheTTL + time.Minute)
	if got := vc.currentThinkingStrategy(srv.URL, "custom-fast-model", ""); got != thinkingStratReasoningNone {
		t.Fatalf("expected TTL expiry to reset strategy to reasoning_effort_none, got %q", got)
	}

	// updateConfig and replaceConfig must clear thinking probe cache immediately.
	vc.recordThinkingExplicitReject(srv.URL, "custom-fast-model", "", thinkingStratReasoningNone)
	vc.updateConfig(vc.currentConfig())
	if got := vc.currentThinkingStrategy(srv.URL, "custom-fast-model", ""); got != thinkingStratReasoningNone {
		t.Fatalf("updateConfig must clear thinking probe cache, got %q", got)
	}
	vc.recordThinkingExplicitReject(srv.URL, "custom-fast-model", "", thinkingStratReasoningNone)
	vc.replaceConfig(vc.currentConfig())
	if got := vc.currentThinkingStrategy(srv.URL, "custom-fast-model", ""); got != thinkingStratReasoningNone {
		t.Fatalf("replaceConfig must clear thinking probe cache, got %q", got)
	}

	// HTTP 422 must also trigger fallback retry; unrelated model_not_found must not.
	if !isReasoningEffortRejectStatus(http.StatusUnprocessableEntity, `{"detail":"extra_forbidden"}`) {
		t.Fatalf("expected HTTP 422 extra_forbidden to trigger fallback retry")
	}
	if isReasoningEffortRejectStatus(http.StatusBadRequest, `{"error":"model_not_found"}`) {
		t.Fatalf("model_not_found 400 should not waste a fallback retry")
	}

	// Persistent generic 400 on all attempts must NOT poison thinking probe cache or stream_options cache.
	rejectAll.Store(true)
	if _, err := vc.callUpstreamStreamWithConfigTracked(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "4"}}, nil, nil); err == nil {
		t.Fatalf("expected error when server rejects all requests")
	}
	if got := vc.currentThinkingStrategy(srv.URL, "custom-fast-model", ""); got != thinkingStratReasoningNone {
		t.Fatalf("generic double-400 unrelated error must not poison thinking probe cache, got %q", got)
	}
	if vc.isUsageOptUnsupported(srv.URL, "custom-fast-model") {
		t.Fatalf("generic double-400 unrelated error must not poison usage opt negative cache")
	}

	// Cap check: inserting >64 entries stays bounded at 64.
	for i := 0; i < voiceReasoningNegCacheMax+10; i++ {
		now = now.Add(time.Second)
		vc.recordThinkingExplicitReject(srv.URL, fmt.Sprintf("m-%d", i), "", thinkingStratReasoningNone)
	}
	vc.thinkingProbeMu.Lock()
	cacheLen := len(vc.thinkingProbeCache)
	vc.thinkingProbeMu.Unlock()
	if cacheLen > voiceReasoningNegCacheMax {
		t.Fatalf("thinking probe cache exceeded cap %d: got %d", voiceReasoningNegCacheMax, cacheLen)
	}
}

func TestVoiceA2EdgeTTSFirstSentenceBudgetHeaderAndNoSecondColdRetry(t *testing.T) {
	if edgeTTSWarmConnMaxAge != 6*time.Second {
		t.Fatalf("expected edgeTTSWarmConnMaxAge=6s, got %v", edgeTTSWarmConnMaxAge)
	}
	if edgeTTSWarmAttemptBudget != 1200*time.Millisecond {
		t.Fatalf("expected edgeTTSWarmAttemptBudget=1200ms, got %v", edgeTTSWarmAttemptBudget)
	}
	if edgeTTSFirstColdAttemptBudget != 2600*time.Millisecond {
		t.Fatalf("expected edgeTTSFirstColdAttemptBudget=2600ms, got %v", edgeTTSFirstColdAttemptBudget)
	}
	if edgeTTSColdAttemptBudget != 5*time.Second {
		t.Fatalf("expected edgeTTSColdAttemptBudget=5s, got %v", edgeTTSColdAttemptBudget)
	}

	// Case 1: first_sentence=true via JSON body, warm fails -> 0ms immediate cold retry with 2.6s budget succeeds.
	svc1 := newEdgeTTSService()
	svc1.disablePrewarm = true
	var calls1 []time.Duration
	svc1.synthesizeOnceFn = func(ctx context.Context, text, voice, rate, pitch string, coldBudget time.Duration) ([]byte, *http.Response, bool, error) {
		calls1 = append(calls1, coldBudget)
		if len(calls1) == 1 {
			return nil, nil, true, fmt.Errorf("stale warm socket")
		}
		return []byte("MP3-FIRST-OK"), nil, false, nil
	}
	req1 := httptest.NewRequest(http.MethodPost, "/api/voice/tts", strings.NewReader(`{"text":"你好世界","first_sentence":true}`))
	rec1 := httptest.NewRecorder()
	svc1.handleHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || rec1.Body.String() != "MP3-FIRST-OK" {
		t.Fatalf("case 1 failed: code=%d body=%q", rec1.Code, rec1.Body.String())
	}
	if len(calls1) != 2 || calls1[0] != edgeTTSFirstColdAttemptBudget || calls1[1] != edgeTTSFirstColdAttemptBudget {
		t.Fatalf("case 1 expected 1 warm + 1 cold with 2.6s budget, got %v", calls1)
	}

	// Case 2: first_sentence=true via Header X-Voice-TTS-First: 1, NO warm socket -> single cold dial, NO 2nd cold retry.
	svc2 := newEdgeTTSService()
	svc2.disablePrewarm = true
	var calls2 int
	var gotBudget2 time.Duration
	svc2.synthesizeOnceFn = func(ctx context.Context, text, voice, rate, pitch string, coldBudget time.Duration) ([]byte, *http.Response, bool, error) {
		calls2++
		gotBudget2 = coldBudget
		return nil, nil, false, context.DeadlineExceeded
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/voice/tts", strings.NewReader(`{"text":"第一句冷连超时"}`))
	req2.Header.Set(edgeTTSHeaderFirstSentence, "1")
	rec2 := httptest.NewRecorder()
	t0 := time.Now()
	svc2.handleHTTP(rec2, req2)
	elapsed := time.Since(t0)
	if rec2.Code != http.StatusBadGateway {
		t.Fatalf("case 2 expected 502, got %d", rec2.Code)
	}
	if calls2 != 1 || gotBudget2 != edgeTTSFirstColdAttemptBudget {
		t.Fatalf("case 2 first_sentence without warm must attempt exactly 1 cold dial (2.6s), got calls=%d budget=%v", calls2, gotBudget2)
	}
	if elapsed >= 200*time.Millisecond {
		t.Fatalf("case 2 must not sleep 250ms backoff on first_sentence cold failure, elapsed=%v", elapsed)
	}

	// Case 3: legacy non-first request uses 5s budget and up to 3 attempts.
	svc3 := newEdgeTTSService()
	svc3.disablePrewarm = true
	var calls3 int
	var gotBudget3 time.Duration
	svc3.synthesizeOnceFn = func(ctx context.Context, text, voice, rate, pitch string, coldBudget time.Duration) ([]byte, *http.Response, bool, error) {
		calls3++
		gotBudget3 = coldBudget
		if calls3 < 3 {
			return nil, nil, false, fmt.Errorf("transient")
		}
		return []byte("MP3-NONFIRST-OK"), nil, false, nil
	}
	req3 := httptest.NewRequest(http.MethodPost, "/api/voice/tts", strings.NewReader(`{"text":"第二句普通合成"}`))
	rec3 := httptest.NewRecorder()
	svc3.handleHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || calls3 != 3 || gotBudget3 != edgeTTSColdAttemptBudget {
		t.Fatalf("case 3 expected 200 after 3 attempts with 5s budget, got code=%d calls=%d budget=%v", rec3.Code, calls3, gotBudget3)
	}
}

func TestVoicePerfNewSchemaFieldsAndBackwardCompat(t *testing.T) {
	dir := t.TempDir()
	// Seed a legacy JSONL record lacking reasoning_chars / play_prep_ms / tts_first_fallback.
	legacyLine := `{"trace_id":"vt_legacy_1","created_at_ms":` + fmt.Sprintf("%d", time.Now().Add(-5*time.Minute).UnixMilli()) +
		`,"updated_at_ms":` + fmt.Sprintf("%d", time.Now().Add(-5*time.Minute).UnixMilli()) +
		`,"engine_mode":"light_http","model":"legacy-m","status":"ok","client":{"eou_wait_ms":1200,"ttfa_from_speech_end_ms":4200},"server":{"first_token_ms":1500,"server_total_ms":2000}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "voice-perf-traces.jsonl"), []byte(legacyLine), 0o600); err != nil {
		t.Fatalf("seed legacy jsonl: %v", err)
	}

	store := newVoicePerfStore(dir)
	defer store.Flush()
	if err := store.SetEnabled(true); err != nil {
		t.Fatalf("enable voice perf: %v", err)
	}

	span := store.StartServerSpan("vt_new_1", "turn_1", "vs_1", time.Now().Add(-2*time.Second))
	span.MarkRouteDone("light_http", "deepseek-v4.1-flash", "voice_file")
	span.MarkUpstreamStart()
	span.AddReasoningChars(88)
	span.MarkFirstToken()
	span.MarkUpstreamEnd()
	span.MarkStreamDone(42)
	span.Finish()

	err := store.RecordClientReport(voicePerfRecord{
		TraceID: "vt_new_1",
		Status:  "ok",
		Client: &voiceClientPerf{
			EouWaitMs:           1150,
			TtsFirstSynthMs:     2800,
			TtsFirstFallback:    true,
			TtsProvider:         "mixed",
			TtsSentenceCount:    2,
			PlayPrepMs:          45,
			TtfaFromSpeechEndMs: 4100,
			ClientTotalMs:       9000,
		},
	}, "Pixel", "v1.2.1-beta")
	if err != nil {
		t.Fatalf("RecordClientReport failed: %v", err)
	}

	all := store.Analyze(voicePerfQueryOpts{Limit: 10})
	if all.TotalMatched != 2 {
		t.Fatalf("expected 2 matched records (1 legacy + 1 new), got %d", all.TotalMatched)
	}
	foundPlayPrep := false
	for _, st := range all.Stages {
		if st.Key == "play_prep_ms" && st.Count == 1 && st.P50Ms == 45 {
			foundPlayPrep = true
		}
	}
	if !foundPlayPrep {
		t.Fatalf("expected play_prep_ms stage stat with count=1 p50=45, got %+v", all.Stages)
	}
	reportAll := formatVoicePerfTextReport(all)
	if !strings.Contains(reportAll, "上游隐藏思考: 1/2 轮（累计 88 字）") || !strings.Contains(reportAll, "首句TTS降级系统音色: 1/2 轮") {
		t.Fatalf("expected summary report to surface reasoning & first-fallback signals, got:\n%s", reportAll)
	}

	single := store.Analyze(voicePerfQueryOpts{TraceID: "vt_new_1"})
	reportSingle := formatVoicePerfTextReport(single)
	if !strings.Contains(reportSingle, "起播准备=45ms") || !strings.Contains(reportSingle, "[首句降级系统TTS]") || !strings.Contains(reportSingle, "隐藏思考=88字") {
		t.Fatalf("expected single-trace report to show new fields, got:\n%s", reportSingle)
	}
}
