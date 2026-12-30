package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestVoicePerfStoreDisabledZeroOverheadAndToggle(t *testing.T) {
	dir := t.TempDir()
	// Pre-populate a trace log file while config is disabled: startup MUST NOT read it (lazy load).
	stSeed := newVoicePerfStore(dir)
	if err := os.WriteFile(stSeed.traceLogPath(), []byte(`{"trace_id":"vt_lazy_1","created_at_ms":1700000000000}`+"\n"), 0o600); err != nil {
		t.Fatalf("seed trace log failed: %v", err)
	}

	st := newVoicePerfStore(dir)
	if st.IsEnabled() {
		t.Fatalf("expected perf store disabled by default")
	}
	st.mu.Lock()
	wasLoaded := st.loaded
	st.mu.Unlock()
	if wasLoaded {
		t.Fatalf("expected lazy load (no JSONL read at startup while disabled)")
	}
	if sp := st.StartServerSpan("vt_disabled_1", "t_1", "vs_1", time.Now()); sp != nil {
		t.Fatalf("expected nil span when perf store is disabled")
	}
	// Client report while disabled must be a silent no-op (zero records written).
	if err := st.RecordClientReport(voicePerfRecord{TraceID: "vt_disabled_2"}, "dev", "1.0"); err != nil {
		t.Fatalf("expected disabled client report to return nil, got %v", err)
	}
	// All nil-span calls must be safe no-ops.
	var nilSpan *voiceServerSpan
	nilSpan.MarkAuthDone()
	nilSpan.SetAuthEndAt(time.Now())
	nilSpan.MarkRouteDone("light_http", "demo", "pi")
	nilSpan.MarkUpstreamStart()
	nilSpan.MarkFirstToken()
	nilSpan.MarkUpstreamEnd()
	nilSpan.IncToolCall()
	nilSpan.IncFallback()
	nilSpan.MarkStreamDone(42)
	nilSpan.MarkError("upstream", "timeout")
	nilSpan.MarkCacheReplay()
	nilSpan.Finish()

	// Enable, verify persistence across store reload.
	if err := st.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true) failed: %v", err)
	}
	st2 := newVoicePerfStore(dir)
	if !st2.IsEnabled() {
		t.Fatalf("expected enabled state persisted across reload")
	}
}

func TestVoicePerfEndToEndMergeAnalysisAndPrivacy(t *testing.T) {
	dir := t.TempDir()
	st := newVoicePerfStore(dir)
	if err := st.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true) failed: %v", err)
	}

	// Simulate 3 merged turns (client + server + push + TTS).
	traces := []struct {
		tid       string
		eouMs     int64
		asrMs     int64
		netTtfbMs int64
		upMs      int64
		ttsMs     int64
		ttfaMs    int64
		errStage  string
		errKind   string
	}{
		{"vt_1001_a1", 900, 120, 80, 1400, 420, 2920, "", ""},
		{"vt_1002_b2", 850, 110, 95, 2600, 510, 4165, "", ""},
		{"vt_1003_c3", 920, 140, 120, 4800, 620, 6600, "upstream", "upstream_timeout"},
	}

	for _, tc := range traces {
		st.RecordServerChat(voicePerfRecord{
			TraceID:        tc.tid,
			TurnID:         "turn_" + tc.tid,
			VoiceSessionID: "vs-perf-1",
			EngineMode:     voiceEngineDirectMain,
			Model:          "主会话直通",
			RouteSource:    "direct_main",
			ErrorStage:     tc.errStage,
			ErrorKind:      tc.errKind,
			Server: &voiceServerPerf{
				ReqReceivedMs: time.Now().UnixMilli() - 500,
				AuthMs:        0, // legitimate 0ms fast auth
				RouteMs:       5,
				UpstreamMs:    tc.upMs,
				FirstTokenMs:  tc.upMs / 2,
				StreamDoneMs:  tc.upMs + 10,
				ServerTotalMs: tc.upMs + 18,
				ReplyChars:    48,
				ErrorStage:    tc.errStage,
				ErrorKind:     tc.errKind,
			},
		})
		st.RecordServerPush(tc.tid, "vs-perf-1", tc.upMs, 0, 48)
		st.RecordServerTTS(tc.tid, tc.ttsMs, 18432, "")
		if err := st.RecordClientReport(voicePerfRecord{
			TraceID:        tc.tid,
			TurnID:         "turn_" + tc.tid,
			VoiceSessionID: "vs-perf-1",
			EngineMode:     voiceEngineDirectMain,
			Device:         "Pixel-Test",
			AppVersion:     "1.0.1-voice",
			Client: &voiceClientPerf{
				AudioRoute:          "bluetooth",
				CaptureDurationMs:   2400,
				EouWaitMs:           tc.eouMs,
				AsrDurationMs:       tc.asrMs,
				AsrChars:            12,
				NetTtfbMs:           tc.netTtfbMs,
				NetTotalMs:          tc.netTtfbMs + 40,
				DeferredToPush:      true,
				MainReplyWaitMs:     tc.upMs,
				TtsFirstSynthMs:     tc.ttsMs + 30,
				TtsTotalSynthMs:     tc.ttsMs + 30,
				TtsProvider:         "edge",
				TtsSentenceCount:    2,
				TtsAudioBytes:       18432,
				PlayDurationMs:      3100,
				TtfaFromCommitMs:    tc.ttfaMs - tc.eouMs,
				TtfaFromSpeechEndMs: tc.ttfaMs,
				ClientTotalMs:       2400 + tc.ttfaMs + 3100,
				ResponseTotalMs:     tc.ttfaMs + 3100,
				ReplyChars:          48,
				StageRatios: map[string]float64{
					"eou_wait": 15.2,
					"upstream": 55.8,
					"tts":      12.4,
				},
			},
		}, "Pixel-Test", "1.0.1-voice"); err != nil {
			t.Fatalf("RecordClientReport(%s) failed: %v", tc.tid, err)
		}
	}
	st.Flush()

	// Append a corrupted JSONL line to verify loader resilience.
	f, err := os.OpenFile(st.traceLogPath(), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open trace log failed: %v", err)
	}
	_, _ = f.WriteString("{corrupted-json-line\n")
	_ = f.Close()

	// Reload from persisted JSONL to prove offline analysis works.
	reloaded := newVoicePerfStore(dir)
	all := reloaded.Analyze(voicePerfQueryOpts{Since: time.Now().Add(-1 * time.Hour), Limit: 50})
	if all.TotalMatched != 3 || all.ErrorCount != 1 {
		t.Fatalf("unexpected aggregate counts: total=%d err=%d", all.TotalMatched, all.ErrorCount)
	}
	// SummaryLlmMs == 0 must NOT pollute server_summary_llm_ms averages.
	for _, s := range all.Stages {
		if s.Key == "server_summary_llm_ms" {
			t.Fatalf("expected 0ms skipped summary_llm_ms to be excluded from stages")
		}
	}
	if len(all.Bottlenecks) == 0 {
		t.Fatalf("expected non-empty bottlenecks")
	}
	if all.Bottlenecks[0].Key != "server_upstream_ms" && all.Bottlenecks[0].Key != "server_main_wait_ms" {
		t.Fatalf("expected slowest wait stage to be upstream/main_wait, got: %+v", all.Bottlenecks)
	}
	if !strings.Contains(all.SummaryText, "共分析 3 轮语音交互") || !strings.Contains(all.SummaryText, "P90") {
		t.Fatalf("unexpected summary text: %s", all.SummaryText)
	}

	// Single trace_id query returns merged client + server + TTS breakdown.
	single := reloaded.Analyze(voicePerfQueryOpts{TraceID: "vt_1002_b2"})
	if single.TotalMatched != 1 || single.Traces[0].Client == nil || single.Traces[0].Server == nil {
		t.Fatalf("expected merged client+server record for vt_1002_b2, got: %+v", single)
	}
	if single.Traces[0].Server.TtsCalls != 1 || single.Traces[0].Server.TtsFirstMs != 510 {
		t.Fatalf("expected merged server TTS metrics, got: %+v", single.Traces[0].Server)
	}
	reportTxt := formatVoicePerfTextReport(single)
	if !strings.Contains(reportTxt, "vt_1002_b2") || !strings.Contains(reportTxt, "[端侧]") || !strings.Contains(reportTxt, "[服务端]") {
		t.Fatalf("text report missing expected sections:\n%s", reportTxt)
	}

	// Unmatched trace_id with newlines/tokens must be sanitized in SummaryText.
	miss := reloaded.Analyze(voicePerfQueryOpts{TraceID: "bad\nBearer secret_tok_1234567890"})
	if miss.TotalMatched != 0 || strings.Contains(miss.SummaryText, "\n") || strings.Contains(miss.SummaryText, "secret_tok_1234567890") {
		t.Fatalf("expected sanitized miss summary, got: %q", miss.SummaryText)
	}
}

func TestVoicePerfClampingOverflowRateLimitAndAuth(t *testing.T) {
	dir := t.TempDir()
	st := newVoicePerfStore(dir)
	if err := st.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled failed: %v", err)
	}

	// Extreme int64 durations, negative counts, and skewed timestamps must be clamped without overflow.
	farPast := time.Now().Add(-48 * time.Hour).UnixMilli()
	for i := 0; i < 4; i++ {
		if err := st.RecordClientReport(voicePerfRecord{
			TraceID:     fmt.Sprintf("vt_ovf_%d", i),
			CreatedAtMs: farPast,
			Client: &voiceClientPerf{
				CaptureDurationMs:   math.MaxInt64,
				EouWaitMs:           math.MaxInt64,
				AsrDurationMs:       -50,
				AsrChars:            -9,
				TtsSentenceCount:    999_999_999,
				TtsAudioBytes:       math.MaxInt32,
				TtfaFromSpeechEndMs: math.MaxInt64,
				ClientTotalMs:       math.MaxInt64,
			},
		}, "dev", "1.0"); err != nil {
			t.Fatalf("RecordClientReport %d failed: %v", i, err)
		}
	}
	a := st.Analyze(voicePerfQueryOpts{Limit: 10})
	if a.TotalMatched != 4 {
		t.Fatalf("expected 4 traces, got %d", a.TotalMatched)
	}
	for _, r := range a.Traces {
		if math.Abs(float64(r.CreatedAtMs-time.Now().UnixMilli())) > float64(voicePerfMaxClockSkewMs+5000) {
			t.Fatalf("expected skewed created_at_ms clamped near now, got %d", r.CreatedAtMs)
		}
		if r.Client.CaptureDurationMs != voicePerfMaxDurationMs || r.Client.AsrDurationMs != 0 || r.Client.AsrChars != 0 {
			t.Fatalf("unexpected clamped client values: %+v", r.Client)
		}
		if r.Client.TtsSentenceCount != voicePerfMaxCount || r.Client.TtsAudioBytes != voicePerfMaxBytes {
			t.Fatalf("unexpected clamped counts: %+v", r.Client)
		}
	}
	for _, stage := range a.Stages {
		if stage.AvgMs < 0 || stage.AvgMs > float64(voicePerfMaxDurationMs) {
			t.Fatalf("stage %s avg out of bounds (overflow?): %f", stage.Key, stage.AvgMs)
		}
	}

	// HTTP routes: unauth blocked, >32KiB rejected, rate limit returns 429 after 60/min.
	hub := &diagHub{
		clients:   make(map[string]*diagClient),
		pending:   make(map[string]chan diagReply),
		voicePerf: newVoicePerfStore(t.TempDir()),
	}
	_ = hub.voicePerf.SetEnabled(true)
	mux := http.NewServeMux()
	hub.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer good" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return false
		}
		return true
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Unauth request rejected without persisting.
	respUnauth, err := http.Post(srv.URL+"/api/diag/voice-perf/report", "application/json", bytes.NewBufferString(`{"trace_id":"vt_unauth"}`))
	if err != nil || respUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauth report, got err=%v resp=%v", err, respUnauth)
	}
	_ = respUnauth.Body.Close()

	// >32KiB body rejected.
	bigPad := strings.Repeat("a", voicePerfMaxReportBody+512)
	reqBig, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/diag/voice-perf/report", strings.NewReader(`{"trace_id":"vt_big","device":"`+bigPad+`"}`))
	reqBig.Header.Set("Authorization", "Bearer good")
	respBig, err := http.DefaultClient.Do(reqBig)
	if err != nil || respBig.StatusCode == http.StatusOK {
		t.Fatalf("expected >32KiB body rejected, got err=%v code=%v", err, respBig)
	}
	_ = respBig.Body.Close()

	// Rate limit: 60 succeed, 61st returns 429.
	for i := 0; i < voicePerfReportRateLimit; i++ {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/diag/voice-perf/report",
			strings.NewReader(fmt.Sprintf(`{"trace_id":"vt_rl_%d","client":{"capture_duration_ms":100}}`, i)))
		req.Header.Set("Authorization", "Bearer good")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("report #%d expected 200, got err=%v resp=%v", i, err, resp)
		}
		_ = resp.Body.Close()
	}
	req61, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/diag/voice-perf/report",
		strings.NewReader(`{"trace_id":"vt_rl_61","client":{"capture_duration_ms":100}}`))
	req61.Header.Set("Authorization", "Bearer good")
	resp61, err := http.DefaultClient.Do(req61)
	if err != nil || resp61.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("61st report expected 429, got err=%v resp=%v", err, resp61)
	}
	_ = resp61.Body.Close()
}

func TestVoicePerfConcurrentRaceSafety(t *testing.T) {
	dir := t.TempDir()
	st := newVoicePerfStore(dir)
	if err := st.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled failed: %v", err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				tid := fmt.Sprintf("vt_race_%d_%d", id, i)
				sp := st.StartServerSpan(tid, "t1", "vs1", time.Now())
				sp.MarkAuthDone()
				sp.MarkRouteDone(voiceEngineLightHTTP, "demo", "pi")
				sp.MarkUpstreamStart()
				sp.MarkFirstToken()
				sp.IncToolCall()
				sp.MarkUpstreamEnd()
				sp.MarkStreamDone(32)
				sp.Finish()
				st.RecordServerTTS(tid, 45, 4096, "")
				st.RecordServerPush(tid, "vs1", 120, 30, 32)
				_ = st.Analyze(voicePerfQueryOpts{Limit: 20})
				if i == 7 && id == 0 {
					_ = st.Clear()
				}
			}
		}(g)
	}
	wg.Wait()
	st.Flush()
}

func TestVoicePerfDiagHTTPRoutes(t *testing.T) {
	hub := &diagHub{
		clients:   make(map[string]*diagClient),
		pending:   make(map[string]chan diagReply),
		voicePerf: newVoicePerfStore(t.TempDir()),
	}
	mux := http.NewServeMux()
	hub.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. Toggle ON via /api/diag/voice-perf/config
	resp, err := http.Post(srv.URL+"/api/diag/voice-perf/config", "application/json", bytes.NewBufferString(`{"enabled":true}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("config toggle failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()

	// 2. Report client perf via /api/diag/voice-perf/report
	reportBody := `{"trace_id":"vt_http_1","turn_id":"t_1","engine_mode":"light_http","client":{"capture_duration_ms":1200,"eou_wait_ms":750,"asr_duration_ms":90,"asr_chars":8,"net_ttfb_ms":110,"tts_first_synth_ms":320,"play_duration_ms":1500,"ttfa_from_speech_end_ms":1270,"client_total_ms":3970}}`
	resp2, err := http.Post(srv.URL+"/api/diag/voice-perf/report", "application/json", bytes.NewBufferString(reportBody))
	if err != nil || resp2.StatusCode != http.StatusOK {
		t.Fatalf("report post failed: err=%v resp=%v", err, resp2)
	}
	_ = resp2.Body.Close()

	// 3. Query trace via /api/diag/voice-perf/traces?trace_id=vt_http_1
	resp3, err := http.Get(srv.URL + "/api/diag/voice-perf/traces?trace_id=vt_http_1")
	if err != nil || resp3.StatusCode != http.StatusOK {
		t.Fatalf("traces get failed: err=%v resp=%v", err, resp3)
	}
	var doc struct {
		OK       bool              `json:"ok"`
		Analysis voicePerfAnalysis `json:"analysis"`
	}
	if err := json.NewDecoder(resp3.Body).Decode(&doc); err != nil {
		t.Fatalf("decode analysis failed: %v", err)
	}
	_ = resp3.Body.Close()
	if !doc.OK || doc.Analysis.TotalMatched != 1 || doc.Analysis.Traces[0].TraceID != "vt_http_1" {
		t.Fatalf("unexpected analysis response: %+v", doc)
	}
}

func TestVoiceExplicitSendConfirmationHelper(t *testing.T) {
	shouldConfirm := []string{
		"确认发送",
		"确认发送吧",
		"确认派发",
		"没问题，确认发送",
		"确认发送，不用再问我了",
		"别再问了，确认发送",
		"好的直接发吧",
		"直接发过去吧",
		"就这样发",
		"就这么发吧",
		"发送出去吧",
		"发送，确认发送",
		"确认发送，确认发送",
		"发吧",
	}
	for _, s := range shouldConfirm {
		if !isExplicitVoiceSendConfirmation(s) {
			t.Fatalf("expected explicit send confirmation to match %q", s)
		}
	}
	shouldNotConfirm := []string{
		// Normal / long / destructive utterances
		"帮我改一下登录页",
		"帮我发个指令把表删了",
		"把 git reset --hard 发给电脑执行吧",
		"这个架构我们可以按方案一继续执行吧",
		// Questions without '?' (ASR frequently omits '?')
		"能不能直接发",
		"可不可以发过去",
		"是否确认发送",
		"确认发送了没有",
		"这个要发吗？",
		"确认发送吗",
		// Negations & denials
		"不是确认发送",
		"不用直接发",
		"我没说直接发",
		"没确认发送",
		"不要发，先改一下",
		"别直接发",
		"不要直接发",
		"别现在发",
		"不要帮我发",
		"还没确认发送",
		"别发出去，取消",
		"先不发，我再想想",
		"算了不用发了",
		// Conditions, deferrals, modifications, resets, English guards
		"如果没问题就确认发送",
		"等等再确认发送",
		"等一下再确认发送",
		"等一下再直接发",
		"先修改完再发过去",
		"先补充一条再确认发送",
		"修改一下再直接发吧",
		"清空再发吧",
		"reset后再确认发送",
		"don't send 确认发送",
		"cancel 确认发送",
		"wait 确认发送",
	}
	for _, s := range shouldNotConfirm {
		if isExplicitVoiceSendConfirmation(s) {
			t.Fatalf("expected %q NOT to trigger explicit send confirmation", s)
		}
	}
}

func TestVoicePriorProposalGateAndClearDispatches(t *testing.T) {
	vc := &voiceConciergeManager{
		sessions:   make(map[string]*voiceSession),
		dispatches: make(map[string]*voicePendingDispatch),
	}
	// Brand-new session has NO prior proposal/draft -> must NOT bypass confirmation.
	if vc.hasPriorVoiceProposalOrDraft("vs_new") {
		t.Fatalf("brand-new session must not pass prior proposal gate")
	}
	// Session with an unconsumed non-expired pending draft passes.
	vc.dispatches["d1"] = &voicePendingDispatch{
		DispatchID:     "d1",
		VoiceSessionID: "vs_new",
		Consumed:       false,
		ExpiresAt:      time.Now().Add(2 * time.Minute),
	}
	if !vc.hasPriorVoiceProposalOrDraft("vs_new") {
		t.Fatalf("session with active pending draft should pass prior proposal gate")
	}
	// Clearing unconsumed dispatches removes stale drafts.
	vc.clearUnconsumedDispatchesForSession("vs_new")
	if vc.hasPriorVoiceProposalOrDraft("vs_new") {
		t.Fatalf("cleared session without assistant history should not pass prior proposal gate")
	}
	// Session with prior assistant reply passes.
	vc.sessions["vs_new"] = &voiceSession{
		ID: "vs_new",
		Messages: []voiceMessage{
			{Role: "user", Content: "帮我改下按钮"},
			{Role: "assistant", Content: "好的，方案已整理好，要发吗？"},
		},
	}
	if !vc.hasPriorVoiceProposalOrDraft("vs_new") {
		t.Fatalf("session with prior assistant reply should pass prior proposal gate")
	}
}

func TestVoicePendingDraftFastConfirmAndAtomicConsume(t *testing.T) {
	shouldConfirm := []string{
		"发",
		"好的发",
		"发吧",
		"发了吧",
		"确认发",
		"确认发吧",
		"可以发",
		"可以发了",
		"帮我发",
		"帮我发吧",
		"发给电脑",
		"发给电脑吧",
		"确认发送",
		"直接发",
		"发过去",
		"确认执行",
		"执行吧",
		"没问题，直接发吧",
		"发送，确认发送",
	}
	for _, s := range shouldConfirm {
		if !isPendingDraftVoiceConfirm(s) {
			t.Fatalf("expected pending-draft confirm to accept %q", s)
		}
	}
	shouldReject := []string{
		"能不能发",
		"可不可以发",
		"要发吗",
		"不是确认发送",
		"先修改一下再发",
		"等一下再发",
		"等等再发",
		"帮我发个指令把表删了",
		"把 git reset --hard 发给电脑执行吧",
		"取消",
		"算了不发了",
	}
	for _, s := range shouldReject {
		if isPendingDraftVoiceConfirm(s) {
			t.Fatalf("expected pending-draft confirm to reject %q", s)
		}
	}

	vc := &voiceConciergeManager{
		sessions:   make(map[string]*voiceSession),
		dispatches: make(map[string]*voicePendingDispatch),
	}
	now := time.Now()
	vc.dispatches["old"] = &voicePendingDispatch{
		DispatchID:     "old",
		VoiceSessionID: "vs_fast",
		TargetWTPID:    22388,
		Prompt:         "older prompt",
		ExpiresAt:      now.Add(2 * time.Minute),
	}
	vc.dispatches["new"] = &voicePendingDispatch{
		DispatchID:     "new",
		VoiceSessionID: "vs_fast",
		TargetWTPID:    22388,
		Prompt:         "newest prompt",
		ExpiresAt:      now.Add(4 * time.Minute),
	}
	// Mismatched focusWTPID must not consume another tab's draft.
	if _, wrongTab := vc.consumeLatestActiveDispatchForSession("vs_fast", 99999); wrongTab {
		t.Fatalf("expected mismatched focusWTPID not to consume draft")
	}
	got, ok := vc.consumeLatestActiveDispatchForSession("vs_fast", 22388)
	if !ok || got.DispatchID != "new" {
		t.Fatalf("expected newest draft 'new', got ok=%v id=%s", ok, got.DispatchID)
	}
	// Second consumption must fail atomically (older draft also purged).
	if _, ok2 := vc.consumeLatestActiveDispatchForSession("vs_fast", 22388); ok2 {
		t.Fatalf("expected single-shot consumption to purge remaining session drafts")
	}
}

func TestVoiceSafeReadOnlyDispatchWithSafetyDisclaimers(t *testing.T) {
	shouldAllow := []string{
		"只读查询最近几轮语音链路分段耗时埋点数据，不修改任何文件、不提交代码，汇总分段耗时表和 P90/P95 瓶颈",
		"查看当前运行状态与主动推送耗时，不改代码",
		"帮我排查一下首响延迟原因，只读分析不修改任何文件",
		"查一下最近提交记录和当前分支状态",
	}
	for _, p := range shouldAllow {
		if ok, reason := isSafeReadOnlyVoiceDispatch(p, "只读查询埋点与状态"); !ok {
			t.Fatalf("expected safe read-only prompt to pass: %q (reason=%s)", p, reason)
		}
	}
	shouldBlock := []string{
		"只读查询，不修改任何文件但顺便删掉临时文件",
		"查看日志，不提交代码但修改 auth.go",
		"查看代码，改动一下 auth.go 配置",
		"分析并改动 main.go 配置",
		"查看日志，要不修改一下配置",
		"查下服务状态，要不重启服务",
		"看下目录，要不删除旧文件",
		"查下报错，不得不修改 auth.go",
		"查看状态，不能不重启服务",
		"查看代码，何不修改 auth.go",
		"查看日志，为什么不删除旧文件",
		"查看代码，不要不修改 auth.go",
		"查看代码，怎能不修改配置",
		"查看状态，难道不重启服务",
		"帮我主动推送到远端",
		"立即停止播报服务",
		"把 auth.go 的改动应用到主分支",
		"查看 web.json 配置内容",
		"查看 git status && rm -rf /tmp/x",
		"排查报错原因并修复这个 bug",
	}
	for _, p := range shouldBlock {
		if ok, _ := isSafeReadOnlyVoiceDispatch(p, "查询"); ok {
			t.Fatalf("expected unsafe prompt to be blocked: %q", p)
		}
	}
}

