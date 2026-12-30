package main

import (
	"bytes"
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
	if !strings.Contains(body, "准备好了，要发吗？") {
		t.Fatalf("expected concise short-circuit confirmation prompt, got: %s", body)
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
