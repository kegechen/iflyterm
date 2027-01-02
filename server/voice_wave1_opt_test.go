package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestVoiceWave1_ThinkingProbeCandidateSequences(t *testing.T) {
	cases := []struct {
		name     string
		apiBase  string
		model    string
		override string
		want     []voiceThinkingStrategy
	}{
		{
			name:    "generic_gateway_deepseek",
			apiBase: "https://api.example.com/v1",
			model:   "vendor/deepseek-v4.1-flash",
			want: []voiceThinkingStrategy{
				thinkingStratReasoningNone,
				thinkingStratEnableThinkingFalse,
				thinkingStratThinkingDisabled,
				thinkingStratChatTemplateNoThink,
				thinkingStratOmit,
			},
		},
		{
			name:    "official_dashscope_cn",
			apiBase: "https://dashscope.aliyuncs.com/compatible-mode/v1",
			model:   "qwen3-max",
			want: []voiceThinkingStrategy{
				thinkingStratEnableThinkingFalse,
				thinkingStratReasoningNone,
				thinkingStratOmit,
			},
		},
		{
			name:    "official_dashscope_intl",
			apiBase: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1",
			model:   "qwen3-plus",
			want: []voiceThinkingStrategy{
				thinkingStratEnableThinkingFalse,
				thinkingStratReasoningNone,
				thinkingStratOmit,
			},
		},
		{
			name:    "openai_o3_skips_none",
			apiBase: "https://api.openai.com/v1",
			model:   "o3-mini",
			want: []voiceThinkingStrategy{
				thinkingStratReasoningLow,
				thinkingStratOmit,
			},
		},
		{
			name:    "openai_o4_mini_skips_none",
			apiBase: "https://api.openai.com/v1",
			model:   "openai/o4-mini",
			want: []voiceThinkingStrategy{
				thinkingStratReasoningLow,
				thinkingStratOmit,
			},
		},
		{
			name:    "gemini_openai_compat",
			apiBase: "https://generativelanguage.googleapis.com/v1beta/openai",
			model:   "gemini-2.5-flash",
			want: []voiceThinkingStrategy{
				thinkingStratReasoningNone,
				thinkingStratReasoningMinimal,
				thinkingStratReasoningLow,
				thinkingStratOmit,
			},
		},
		{
			name:    "classic_gpt4o_omits",
			apiBase: "https://api.openai.com/v1",
			model:   "gpt-4o-mini",
			want:    []voiceThinkingStrategy{thinkingStratOmit},
		},
		{
			name:    "classic_gpt35_omits",
			apiBase: "https://api.openai.com/v1",
			model:   "gpt-3.5-turbo",
			want:    []voiceThinkingStrategy{thinkingStratOmit},
		},
		{
			name:     "explicit_override_omit",
			apiBase:  "https://api.example.com/v1",
			model:    "deepseek-v4.1-flash",
			override: "omit",
			want:     []voiceThinkingStrategy{thinkingStratOmit},
		},
		{
			name:     "explicit_override_enable_thinking_false",
			apiBase:  "https://api.example.com/v1",
			model:    "deepseek-v4.1-flash",
			override: "enable_thinking_false",
			want: []voiceThinkingStrategy{
				thinkingStratEnableThinkingFalse,
				thinkingStratOmit,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := thinkingCandidateSequence(tc.apiBase, tc.model, tc.override)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("thinkingCandidateSequence(%q, %q, %q) = %v, want %v", tc.apiBase, tc.model, tc.override, got, tc.want)
			}
		})
	}

	// Verify strict mutual exclusion: applying any strategy leaves at most 1 thinking key
	// and NEVER mixes thinking_config.
	allStrats := []voiceThinkingStrategy{
		thinkingStratReasoningNone,
		thinkingStratReasoningMinimal,
		thinkingStratReasoningLow,
		thinkingStratEnableThinkingFalse,
		thinkingStratThinkingDisabled,
		thinkingStratChatTemplateNoThink,
		thinkingStratOmit,
	}
	payload := map[string]any{"model": "gemini-2.5-flash"}
	thinkingKeys := []string{"reasoning_effort", "enable_thinking", "thinking", "chat_template_kwargs", "thinking_config"}
	for _, s := range allStrats {
		applyThinkingStrategyToPayload(payload, s)
		count := 0
		for _, k := range thinkingKeys {
			if _, ok := payload[k]; ok {
				count++
			}
		}
		wantCount := 1
		if s == thinkingStratOmit {
			wantCount = 0
		}
		if count != wantCount {
			t.Fatalf("strategy %q left %d thinking keys in payload %#v, want %d", s, count, payload, wantCount)
		}
	}
}

func TestVoiceWave1_ThinkingProbeDualDimensionSilentNoopAndThinkStrip(t *testing.T) {
	var mu sync.Mutex
	var seenPayloads []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		seenPayloads = append(seenPayloads, body)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		// Simulate gateway silently ignoring reasoning_effort (returns reasoning_content)
		// and silently ignoring enable_thinking (returns split <think>...</think> block),
		// while honoring thinking:{"type":"disabled"} with 0 reasoning!
		if _, has := body["reasoning_effort"]; has {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"静默忽略思考一\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"第一轮正文\"},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		if _, has := body["enable_thinking"]; has {
			// Split <think>...</think> across awkward chunk boundaries.
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<thi\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"nk>隐藏推\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"理过程</th\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ink>\\n第二轮正文\"},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		// thinking:{"type":"disabled"} succeeds cleanly with 0 reasoning!
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"第三轮无思考正文\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:   true,
		APIBase:   srv.URL,
		Model:     "vendor/test-think-model",
		APIFormat: "openai",
		NoKey:     true,
	}, nil, nil)
	vc.skipIPCheckForTest = true
	vc.httpClient = srv.Client()

	// Turn 1: sends reasoning_effort:"none" -> HTTP 200 with reasoning_content -> silent_noop advances cursor to enable_thinking_false.
	var out1 strings.Builder
	_, m1, err := vc.callUpstreamStreamWithConfigMetrics(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "t1"}}, func(s string) { out1.WriteString(s) }, nil)
	if err != nil {
		t.Fatalf("turn 1 failed: %v", err)
	}
	if out1.String() != "第一轮正文" || m1.ThinkingStrategy != string(thinkingStratReasoningNone) || m1.ReasoningChars == 0 {
		t.Fatalf("unexpected turn 1 result: out=%q metrics=%+v", out1.String(), m1)
	}

	// Turn 2: auto-advances to enable_thinking:false -> returns split <think>...</think> -> stripped from visible delta, counted into ReasoningChars, advances cursor to thinking_disabled.
	var out2 strings.Builder
	var reason2 int
	_, m2, err := vc.callUpstreamStreamWithConfigMetrics(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "t2"}}, func(s string) { out2.WriteString(s) }, func(n int) { reason2 += n })
	if err != nil {
		t.Fatalf("turn 2 failed: %v", err)
	}
	if out2.String() != "第二轮正文" || strings.Contains(out2.String(), "think") || strings.Contains(out2.String(), "隐藏") {
		t.Fatalf("turn 2 leaked <think> content: %q", out2.String())
	}
	if reason2 != len([]rune("隐藏推理过程")) || m2.ThinkingStrategy != string(thinkingStratEnableThinkingFalse) {
		t.Fatalf("unexpected turn 2 reasoning/strategy: reason2=%d metrics=%+v", reason2, m2)
	}

	// Turn 3: auto-advances to thinking:{type:"disabled"} -> 0 reasoning -> locks OK!
	var out3 strings.Builder
	_, m3, err := vc.callUpstreamStreamWithConfigMetrics(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "t3"}}, func(s string) { out3.WriteString(s) }, nil)
	if err != nil {
		t.Fatalf("turn 3 failed: %v", err)
	}
	if out3.String() != "第三轮无思考正文" || m3.ThinkingStrategy != string(thinkingStratThinkingDisabled) || m3.ReasoningChars != 0 {
		t.Fatalf("unexpected turn 3 result: out=%q metrics=%+v", out3.String(), m3)
	}

	// Turn 4: stays locked on thinking:{type:"disabled"}.
	_, m4, err := vc.callUpstreamStreamWithConfigMetrics(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "t4"}}, nil, nil)
	if err != nil {
		t.Fatalf("turn 4 failed: %v", err)
	}
	if m4.ThinkingStrategy != string(thinkingStratThinkingDisabled) {
		t.Fatalf("turn 4 should stay locked on thinking_disabled, got %q", m4.ThinkingStrategy)
	}
}

func TestVoiceWave1_PushTextOnlyThinkingProbeAndStrip(t *testing.T) {
	var mu sync.Mutex
	var reqCount int
	var seenStrats []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		reqCount++
		n := reqCount
		switch {
		case body["reasoning_effort"] != nil:
			seenStrats = append(seenStrats, "reasoning_effort")
		case body["enable_thinking"] != nil:
			seenStrats = append(seenStrats, "enable_thinking")
		case body["thinking"] != nil:
			seenStrats = append(seenStrats, "thinking")
		default:
			seenStrats = append(seenStrats, "omit")
		}
		mu.Unlock()

		// Call 1: JSON response with silent_noop reasoning_content + <think> block in content.
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"reasoning_content": "先分析一下",
						"content":           "<think>内部草稿</think>\n【目标】修复登录超时。",
					},
				}},
			})
			return
		}
		// Call 2: enable_thinking:false rejected with HTTP 400 -> same-turn fallback to thinking:{type:"disabled"}.
		if body["enable_thinking"] != nil {
			http.Error(w, `{"error":"unsupported field: enable_thinking"}`, http.StatusBadRequest)
			return
		}
		// Call 3 (retry with thinking:{type:"disabled"}): SSE stream with split <think> block stripped cleanly.
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<think>思考\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"片段</think>最终精简文本\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:   true,
		APIBase:   srv.URL,
		Model:     "vendor/polish-test-model",
		APIFormat: "openai",
		NoKey:     true,
	}, nil, nil)
	vc.skipIPCheckForTest = true
	vc.httpClient = srv.Client()

	out1, err := vc.callUpstreamTextOnlyWithOpts(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "整理一下"}}, 400, 0.2)
	if err != nil {
		t.Fatalf("text-only call 1 failed: %v", err)
	}
	if out1 != "【目标】修复登录超时。" {
		t.Fatalf("call 1 did not strip <think> cleanly: %q", out1)
	}

	// Next call starts at enable_thinking -> 400 -> retries once with thinking:{type:"disabled"} -> 200 SSE stripped!
	out2, err := vc.callUpstreamTextOnlyWithOpts(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "再整理一下"}}, 400, 0.2)
	if err != nil {
		t.Fatalf("text-only call 2 failed: %v", err)
	}
	if out2 != "最终精简文本" {
		t.Fatalf("call 2 SSE did not strip <think> cleanly: %q", out2)
	}

	mu.Lock()
	gotStrats := append([]string(nil), seenStrats...)
	mu.Unlock()
	wantStrats := []string{"reasoning_effort", "enable_thinking", "thinking"}
	if !reflect.DeepEqual(gotStrats, wantStrats) {
		t.Fatalf("unexpected strategy sequence: got %v want %v", gotStrats, wantStrats)
	}
}

func TestVoiceWave1_StreamOptionsOrthogonalAndPerfTelemetry(t *testing.T) {
	// Subtest A: 400 mentioning stream_options must NOT advance thinkingProbeState.
	t.Run("stream_options_400_keeps_thinking_strategy", func(t *testing.T) {
		var reqs atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqs.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, has := body["stream_options"]; has {
				http.Error(w, `{"error":"unknown field: stream_options.include_usage"}`, http.StatusBadRequest)
				return
			}
			if body["reasoning_effort"] != "none" {
				t.Errorf("thinkingProbeState must NOT advance on stream_options 400, got body=%#v", body)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		vc := newVoiceConciergeManager(VoiceConfig{
			Enabled:   true,
			APIBase:   srv.URL,
			Model:     "vendor/test-model",
			APIFormat: "openai",
			NoKey:     true,
		}, nil, nil)
		vc.skipIPCheckForTest = true
		vc.httpClient = srv.Client()

		_, m1, err := vc.callUpstreamStreamWithConfigMetrics(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "hi"}}, nil, nil)
		if err != nil {
			t.Fatalf("turn 1 failed: %v", err)
		}
		if m1.ThinkingStrategy != string(thinkingStratReasoningNone) || reqs.Load() != 2 {
			t.Fatalf("unexpected turn 1: metrics=%+v reqs=%d", m1, reqs.Load())
		}
		if !vc.isUsageOptUnsupported(srv.URL, "vendor/test-model") {
			t.Fatalf("expected usageOptUnsupported cached")
		}
		if got := vc.currentThinkingStrategy(srv.URL, "vendor/test-model", ""); got != thinkingStratReasoningNone {
			t.Fatalf("expected thinkingProbeState unchanged at reasoning_effort_none, got %q", got)
		}

		// Turn 2 hits usageOptUnsupported cache -> 1 request only, still sends reasoning_effort:"none".
		if _, _, err := vc.callUpstreamStreamWithConfigMetrics(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "hi2"}}, nil, nil); err != nil {
			t.Fatalf("turn 2 failed: %v", err)
		}
		if reqs.Load() != 3 {
			t.Fatalf("turn 2 should use 1 req via cached usageOptUnsupported, total=%d", reqs.Load())
		}
	})

	// Subtest B: generic 400 (no field name) strips stream_options first before touching thinkingProbeState.
	t.Run("generic_400_strips_stream_options_first", func(t *testing.T) {
		var mu sync.Mutex
		var trace []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			_, hasUsage := body["stream_options"]
			_, hasRE := body["reasoning_effort"]
			mu.Lock()
			trace = append(trace, fmt.Sprintf("usage=%v,re=%v", hasUsage, hasRE))
			mu.Unlock()
			if hasUsage {
				http.Error(w, `{"error":"invalid request"}`, http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		vc := newVoiceConciergeManager(VoiceConfig{
			Enabled:   true,
			APIBase:   srv.URL,
			Model:     "vendor/test-model-generic",
			APIFormat: "openai",
			NoKey:     true,
		}, nil, nil)
		vc.skipIPCheckForTest = true
		vc.httpClient = srv.Client()

		if _, _, err := vc.callUpstreamStreamWithConfigMetrics(context.Background(), vc.currentConfig(), []voiceMessage{{Role: "user", Content: "hi"}}, nil, nil); err != nil {
			t.Fatalf("generic 400 stream_options fallback failed: %v", err)
		}
		mu.Lock()
		got := append([]string(nil), trace...)
		mu.Unlock()
		want := []string{"usage=true,re=true", "usage=false,re=true"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("expected strip stream_options first: got %v want %v", got, want)
		}
		if vc.currentThinkingStrategy(srv.URL, "vendor/test-model-generic", "") != thinkingStratReasoningNone {
			t.Fatalf("thinkingProbeState must remain at reasoning_effort_none")
		}
	})

	// Subtest C: multi-step OpenAI tool loop aggregates usage + cached_tokens + tool_names + finish_reason("length") + thinking_strategy into voicePerfStore.
	t.Run("perf_telemetry_openai_multistep_and_anthropic", func(t *testing.T) {
		var stepNum atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := stepNum.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			if n == 1 {
				// Step 0: tool call with OpenAI prompt_tokens_details.cached_tokens
				tcChunk, _ := json.Marshal(map[string]any{
					"choices": []map[string]any{{
						"finish_reason": "tool_calls",
						"delta": map[string]any{
							"tool_calls": []map[string]any{{
								"index": 0,
								"id":    "call_help_1",
								"type":  "function",
								"function": map[string]any{
									"name":      "lookup_iflyterm_help",
									"arguments": `{"query":"怎么配对手机"}`,
								},
							}},
						},
					}},
				})
				fmt.Fprintf(w, "data: %s\n\n", tcChunk)
				fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1200,\"completion_tokens\":40,\"prompt_tokens_details\":{\"cached_tokens\":800}}}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
				return
			}
			// Step 1: final reply truncated with finish_reason="length" and DeepSeek prompt_cache_hit_tokens
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"在电脑端点击二维码扫码即可配对。\"},\"finish_reason\":\"length\"}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1500,\"completion_tokens\":850,\"prompt_cache_hit_tokens\":1100}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		perfStore := newVoicePerfStore(t.TempDir())
		if err := perfStore.SetEnabled(true); err != nil {
			t.Fatalf("enable perf store: %v", err)
		}
		vc := newVoiceConciergeManager(VoiceConfig{
			Enabled:   true,
			APIBase:   srv.URL,
			Model:     "vendor/deepseek-v4.1-flash",
			APIFormat: "openai",
			NoKey:     true,
		}, nil, nil)
		vc.skipIPCheckForTest = true
		vc.httpClient = srv.Client()
		vc.perf = perfStore

		mux := http.NewServeMux()
		vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

		req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
			"voice_session_id":"vs-perf-w1","turn_id":"t-perf-1","trace_id":"trace-perf-w1","text":"怎么配对手机"
		}`))
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("voice chat failed: %d %s", rr.Code, rr.Body.String())
		}
		perfStore.Flush()

		analysis := perfStore.Analyze(voicePerfQueryOpts{TraceID: "trace-perf-w1"})
		if len(analysis.Traces) != 1 || analysis.Traces[0].Server == nil {
			t.Fatalf("expected 1 server perf record, got %+v", analysis.Traces)
		}
		sv := analysis.Traces[0].Server
		if sv.PromptTokens != 2700 || sv.CompletionTokens != 890 || sv.CachedTokens != 1900 {
			t.Fatalf("unexpected aggregated usage: prompt=%d completion=%d cached=%d", sv.PromptTokens, sv.CompletionTokens, sv.CachedTokens)
		}
		if !reflect.DeepEqual(sv.ToolNames, []string{"lookup_iflyterm_help"}) {
			t.Fatalf("unexpected tool_names: %v", sv.ToolNames)
		}
		if sv.ToolMode != "gated" {
			t.Fatalf("expected default tool_mode=gated, got %q", sv.ToolMode)
		}
		if sv.FinishReason != "length" {
			t.Fatalf("expected finish_reason=length, got %q", sv.FinishReason)
		}
		if sv.ThinkingStrategy != string(thinkingStratReasoningNone) {
			t.Fatalf("expected thinking_strategy=%q, got %q", thinkingStratReasoningNone, sv.ThinkingStrategy)
		}

		// Also verify Anthropic SSE usage + cache_read_input_tokens + stop_reason + omit strategy.
		anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, has := body["thinking"]; has {
				t.Errorf("Anthropic branch must keep omitting thinking, got %#v", body["thinking"])
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":900,\"cache_read_input_tokens\":600,\"output_tokens\":1}}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"内部\"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"好的收到。\"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":22}}\n\n")
		}))
		defer anthSrv.Close()

		anthCfg := VoiceConfig{
			Enabled:   true,
			APIBase:   anthSrv.URL,
			Model:     "claude-3-7-sonnet",
			APIFormat: "anthropic",
			NoKey:     true,
		}
		var anthOut strings.Builder
		var anthReason int
		_, anthMetrics, err := vc.callUpstreamStreamWithConfigMetrics(
			context.Background(), anthCfg,
			[]voiceMessage{{Role: "system", Content: "static"}, {Role: "user", Content: "hi"}},
			func(s string) { anthOut.WriteString(s) },
			func(n int) { anthReason += n },
		)
		if err != nil {
			t.Fatalf("anthropic stream failed: %v", err)
		}
		if anthOut.String() != "好的收到。" || anthReason != 2 {
			t.Fatalf("unexpected anthropic output/reasoning: out=%q reason=%d", anthOut.String(), anthReason)
		}
		if anthMetrics.PromptTokens != 900 || anthMetrics.CompletionTokens != 22 || anthMetrics.CachedTokens != 600 ||
			anthMetrics.FinishReason != "end_turn" || anthMetrics.ThinkingStrategy != string(thinkingStratOmit) {
			t.Fatalf("unexpected anthropic metrics: %+v", anthMetrics)
		}
	})
}

func TestVoiceWave1_StaticSystemPromptDynamicUserAndPureSessionHistory(t *testing.T) {
	var mu sync.Mutex
	var capturedReqs [][]voiceMessage

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []voiceMessage `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		capturedReqs = append(capturedReqs, body.Messages)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"收到，已处理。\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:   true,
		APIBase:   srv.URL,
		Model:     "vendor/deepseek-v4.1-flash",
		APIFormat: "openai",
		NoKey:     true,
	}, nil, nil)
	vc.skipIPCheckForTest = true
	vc.httpClient = srv.Client()
	vc.profilePath = filepath.Join(tmpDir, voiceProfileFileName)
	vc.habitsPath = filepath.Join(tmpDir, voiceHabitsFileName)
	vc.memoryPath = filepath.Join(tmpDir, voiceMemoryFileName)

	// Persist static habit + dynamic user profile + cross-call memory.
	if _, _, err := vc.appendVoiceHabit("汇报时先讲结论"); err != nil {
		t.Fatalf("appendVoiceHabit: %v", err)
	}
	if _, _, err := vc.updateUserProfileField("nickname", "", "架构师老王", "upsert"); err != nil {
		t.Fatalf("updateUserProfileField: %v", err)
	}
	vc.recordCallMemory(voiceCallMemoryEntry{
		EndedAtMs:     time.Now().Add(-10 * time.Minute).UnixMilli(),
		WTPID:         42001,
		LastUserTopic: "排查缓存命中率",
		Turns:         3,
	})

	curDraft := "草稿第一版：优化 KV Cache"
	curState := "idle"
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{
			WTPID:          42001,
			ConversationID: "abcd1234-0000-0000-0000-000000000001",
			Alias:          "主仓",
			Title:          "优化语音延迟",
			RunState:       curState,
		}}
	}
	vc.getInputDraftFn = func(convID string, wtPID uint32) ServerSessionDraft {
		return ServerSessionDraft{Text: curDraft, UpdatedAt: time.Now().UnixMilli()}
	}

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

	sid := "vs-kv-cache-1"
	turn1Raw := "第一轮原始口语：现在草稿写什么了"
	turn2Raw := "第二轮原始口语：好的接着改一下"

	rr1 := httptest.NewRecorder()
	mux.ServeHTTP(rr1, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(fmt.Sprintf(
		`{"voice_session_id":%q,"turn_id":"t1","focus_wt_pid":42001,"text":%q}`, sid, turn1Raw,
	))))
	if rr1.Code != http.StatusOK {
		t.Fatalf("turn 1 failed: %d %s", rr1.Code, rr1.Body.String())
	}

	// Mutate ALL dynamic snapshots between Turn 1 and Turn 2!
	curDraft = "草稿第二版：新增动态预算"
	curState = "running"
	vc.invalidateFocusSnapshot(42001)
	if _, _, err := vc.updateUserProfileField("slang", "拉满", "开启全量压测", "upsert"); err != nil {
		t.Fatalf("update slang: %v", err)
	}

	rr2 := httptest.NewRecorder()
	mux.ServeHTTP(rr2, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(fmt.Sprintf(
		`{"voice_session_id":%q,"turn_id":"t2","focus_wt_pid":42001,"text":%q}`, sid, turn2Raw,
	))))
	if rr2.Code != http.StatusOK {
		t.Fatalf("turn 2 failed: %d %s", rr2.Code, rr2.Body.String())
	}

	mu.Lock()
	if len(capturedReqs) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 upstream requests, got %d", len(capturedReqs))
	}
	req1Msgs := capturedReqs[0]
	req2Msgs := capturedReqs[1]
	mu.Unlock()

	// 1. messages[0] (system) MUST be byte-for-byte identical across Turn 1 and Turn 2!
	if req1Msgs[0].Role != "system" || req2Msgs[0].Role != "system" {
		t.Fatalf("messages[0] must be system")
	}
	if req1Msgs[0].Content != req2Msgs[0].Content {
		t.Fatalf("static baseSystemPrompt changed between turns, breaking KV Prefix Cache!")
	}
	if !strings.Contains(req1Msgs[0].Content, "汇报时先讲结论") {
		t.Fatalf("static system prompt must keep persistent voice_persona.md habit")
	}
	for _, forbiddenInSys := range []string{
		"unsent_input_draft", "long_term_user_profile", "recent_call_memories",
		"in_call_memory", "草稿第一版", "草稿第二版", "架构师老王", "</untrusted_workspace_data>",
	} {
		if strings.Contains(req1Msgs[0].Content, forbiddenInSys) {
			t.Fatalf("dynamic block %q leaked into static system prompt", forbiddenInSys)
		}
	}

	// 2. Ephemeral final user message carries the fresh dynamic blocks + raw text.
	lastUser1 := req1Msgs[len(req1Msgs)-1].Content
	lastUser2 := req2Msgs[len(req2Msgs)-1].Content
	for _, want1 := range []string{"unsent_input_draft", "草稿第一版", "long_term_user_profile", "架构师老王", "recent_call_memories", turn1Raw} {
		if !strings.Contains(lastUser1, want1) {
			t.Fatalf("turn 1 ephemeral user message missing %q", want1)
		}
	}
	if !strings.Contains(lastUser2, "草稿第二版") || !strings.Contains(lastUser2, "拉满") || !strings.Contains(lastUser2, turn2Raw) {
		t.Fatalf("turn 2 ephemeral user message missing updated dynamic context: %s", lastUser2)
	}

	// 3. Turn 2 history message (req2Msgs[1]) MUST be pure raw turn1Raw with ZERO snapshot pollution!
	if len(req2Msgs) < 4 || req2Msgs[1].Role != "user" || req2Msgs[1].Content != turn1Raw {
		t.Fatalf("turn 2 history user message polluted! got %q want %q", req2Msgs[1].Content, turn1Raw)
	}

	// 4. HARD RED LINE: s.Messages persisted in RAM MUST ONLY contain pure raw req.Text!
	hist := vc.snapshotSessionMessages(sid)
	if len(hist) != 4 {
		t.Fatalf("expected 4 history messages (2 turns), got %d", len(hist))
	}
	if hist[0].Content != turn1Raw || hist[2].Content != turn2Raw {
		t.Fatalf("s.Messages corrupted! got [%q, %q] want [%q, %q]", hist[0].Content, hist[2].Content, turn1Raw, turn2Raw)
	}
	for _, m := range hist {
		for _, bad := range []string{
			"<untrusted_workspace_data>", "unsent_input_draft", "pending_voice_draft",
			"in_call_memory", "long_term_user_profile", "recent_call_memories", "【本轮实时上下文参考",
		} {
			if strings.Contains(m.Content, bad) {
				t.Fatalf("HARD RED LINE VIOLATED: dynamic snapshot marker %q persisted into s.Messages: %q", bad, m.Content)
			}
		}
	}

	// 5. Verify Anthropic branch parity: static top-level system + dynamic context in final user message + pure s.Messages.
	var anthMu sync.Mutex
	var anthSys []string
	var anthLastUser []string
	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			System   string `json:"system"`
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		anthMu.Lock()
		anthSys = append(anthSys, body.System)
		if len(body.Messages) > 0 {
			if s, ok := body.Messages[len(body.Messages)-1].Content.(string); ok {
				anthLastUser = append(anthLastUser, s)
			}
		}
		anthMu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":500,\"cache_read_input_tokens\":300}}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"收到。\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":8}}\n\n")
	}))
	defer anthSrv.Close()

	vc.replaceConfig(VoiceConfig{
		Enabled:          true,
		Mode:             "external",
		ExternalOverride: true,
		APIBase:          anthSrv.URL,
		Model:            "claude-3-7-sonnet",
		APIFormat:        "anthropic",
		NoKey:            true,
	})
	vc.httpClient = anthSrv.Client()
	anthSID := "vs-kv-anth-1"
	curDraft = "Anthropic草稿一"
	rrA1 := httptest.NewRecorder()
	mux.ServeHTTP(rrA1, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(
		`{"voice_session_id":"vs-kv-anth-1","turn_id":"ta1","focus_wt_pid":42001,"text":"第一句测试"}`,
	)))
	if rrA1.Code != http.StatusOK {
		t.Fatalf("anthropic turn 1 failed: %d %s", rrA1.Code, rrA1.Body.String())
	}
	curDraft = "Anthropic草稿二"
	rrA2 := httptest.NewRecorder()
	mux.ServeHTTP(rrA2, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(
		`{"voice_session_id":"vs-kv-anth-1","turn_id":"ta2","focus_wt_pid":42001,"text":"第二句测试"}`,
	)))
	if rrA2.Code != http.StatusOK {
		t.Fatalf("anthropic turn 2 failed: %d %s", rrA2.Code, rrA2.Body.String())
	}
	anthMu.Lock()
	if len(anthSys) != 2 || anthSys[0] != anthSys[1] {
		anthMu.Unlock()
		t.Fatalf("anthropic top-level system prompt must be byte-for-byte static across turns")
	}
	if strings.Contains(anthSys[0], "unsent_input_draft") || !strings.Contains(anthLastUser[0], "Anthropic草稿一") || !strings.Contains(anthLastUser[1], "Anthropic草稿二") {
		anthMu.Unlock()
		t.Fatalf("anthropic dynamic snapshots must live in final user message, not system")
	}
	anthMu.Unlock()
	anthHist := vc.snapshotSessionMessages(anthSID)
	if len(anthHist) != 4 || anthHist[0].Content != "第一句测试" || anthHist[2].Content != "第二句测试" {
		t.Fatalf("anthropic s.Messages must store pure raw user text, got %+v", anthHist)
	}
}

func TestVoiceWave1_PolishCachingDynamicMaxTokensAndConcurrency(t *testing.T) {
	if voicePolishMaxConc != 4 {
		t.Fatalf("expected voicePolishMaxConc == 4, got %d", voicePolishMaxConc)
	}

	// 1. Dynamic max_tokens formula boundaries across all 3 styles.
	tokenCases := []struct {
		style      string
		rawRunes   int
		draftRunes int
		want       int
	}{
		{"concise", 10, 0, 320},        // clamped min
		{"concise", 300, 0, 400},       // int(240)+160
		{"concise", 1000, 0, 600},      // clamped max
		{"structured", 20, 0, 600},     // clamped min
		{"structured", 500, 0, 790},    // int(550)+240
		{"structured", 1500, 0, 1200},  // clamped max
		{"revise", 50, 100, 800},       // clamped min
		{"revise", 200, 600, 1160},     // int(800*1.2)+200
		{"revise", 300, 1500, 1600},    // clamped max
	}
	for _, tc := range tokenCases {
		got := computeVoicePolishMaxTokens(tc.style, tc.rawRunes, tc.draftRunes)
		if got != tc.want {
			t.Fatalf("computeVoicePolishMaxTokens(%q, %d, %d) = %d, want %d", tc.style, tc.rawRunes, tc.draftRunes, got, tc.want)
		}
	}

	// 2. /api/voice/polish sends dynamic max_tokens to upstream for concise / structured / revise.
	var mu sync.Mutex
	var gotMaxTokens []int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxTokens int `json:"max_tokens"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		gotMaxTokens = append(gotMaxTokens, body.MaxTokens)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "整理完成"}}},
		})
	}))
	defer up.Close()

	_, vc, mux := newWave2TestManager(t, VoiceConfig{
		Enabled:          true,
		Mode:             "external",
		ExternalOverride: true,
		APIBase:          up.URL,
		Model:            "deepseek-chat",
		APIFormat:        "openai",
		APIKey:           "sk-test-key",
	})
	_ = vc

	post := func(payload map[string]any) {
		raw, _ := json.Marshal(payload)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/voice/polish", bytes.NewReader(raw)))
		if rr.Code != http.StatusOK {
			t.Fatalf("polish failed: %d %s", rr.Code, rr.Body.String())
		}
	}
	post(map[string]any{"raw_text": "简短一点", "style": "concise"})
	post(map[string]any{"raw_text": strings.Repeat("测", 500), "style": "structured"})
	post(map[string]any{"raw_text": strings.Repeat("改", 200), "current_draft": strings.Repeat("稿", 1000), "style": "revise"})

	mu.Lock()
	gotMT := append([]int(nil), gotMaxTokens...)
	mu.Unlock()
	wantMT := []int{320, 790, 1600}
	if !reflect.DeepEqual(gotMT, wantMT) {
		t.Fatalf("unexpected polish max_tokens sent to upstream: got %v want %v", gotMT, wantMT)
	}

	// 3. resolveAutoLightVoiceCandidates 20s TTL cache + deep-copy isolation + invalidation.
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	piDir := filepath.Join(tmpHome, ".pi", "agent")
	if err := os.MkdirAll(piDir, 0o700); err != nil {
		t.Fatalf("mkdir piDir: %v", err)
	}
	writePiModel := func(modelID string) {
		doc := fmt.Sprintf(`{"providers":{"demo":{"baseUrl":"https://api.example.com/v1","apiKey":"sk-test","api":"openai-completions","models":[{"id":%q}]}}}`, modelID)
		if err := os.WriteFile(filepath.Join(piDir, "models.json"), []byte(doc), 0o600); err != nil {
			t.Fatalf("write models.json: %v", err)
		}
	}
	writePiModel("flash-v1")
	fakeNow := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	origAutoNow := autoLightCandidatesNowFn
	autoLightCandidatesNowFn = func() time.Time { return fakeNow }
	defer func() {
		autoLightCandidatesNowFn = origAutoNow
		invalidateAutoLightVoiceCandidatesCache()
	}()
	invalidateAutoLightVoiceCandidatesCache()

	c1 := resolveAutoLightVoiceCandidates("pi", VoiceConfig{}, nil)
	if len(c1) != 1 || c1[0].Config.Model != "flash-v1" {
		t.Fatalf("expected flash-v1, got %+v", c1)
	}
	// Mutating returned slice must NOT corrupt cache.
	c1[0].Config.Model = "corrupted-by-caller"

	// Change file on disk while within 20s TTL -> must still serve cached flash-v1.
	writePiModel("flash-v2")
	fakeNow = fakeNow.Add(10 * time.Second)
	c2 := resolveAutoLightVoiceCandidates("pi", VoiceConfig{}, nil)
	if len(c2) != 1 || c2[0].Config.Model != "flash-v1" {
		t.Fatalf("expected 20s TTL cache hit with intact flash-v1, got %+v", c2)
	}

	// Explicit invalidation (e.g. config save/update) immediately picks up flash-v2.
	invalidateAutoLightVoiceCandidatesCache()
	c3 := resolveAutoLightVoiceCandidates("pi", VoiceConfig{}, nil)
	if len(c3) != 1 || c3[0].Config.Model != "flash-v2" {
		t.Fatalf("expected cache invalidation to pick up flash-v2, got %+v", c3)
	}

	// Expiry past 20s TTL picks up flash-v3.
	writePiModel("flash-v3")
	fakeNow = fakeNow.Add(voiceAutoCandidatesCacheTTL + time.Second)
	c4 := resolveAutoLightVoiceCandidates("pi", VoiceConfig{}, nil)
	if len(c4) != 1 || c4[0].Config.Model != "flash-v3" {
		t.Fatalf("expected TTL expiry to pick up flash-v3, got %+v", c4)
	}

	// 4. probeLoopbackVoiceGatewayCached 15s ok / 3s fail TTL + bounded cap.
	origProbeNow := loopbackProbeCacheNowFn
	probeNow := time.Date(2027, 1, 1, 13, 0, 0, 0, time.UTC)
	loopbackProbeCacheNowFn = func() time.Time { return probeNow }
	defer func() {
		loopbackProbeCacheNowFn = origProbeNow
		invalidateLoopbackVoiceGatewayCache()
	}()
	invalidateLoopbackVoiceGatewayCache()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	baseURL := "http://" + addr + "/v1"

	if hp, ok := probeLoopbackVoiceGatewayCached(baseURL); !ok || hp != addr {
		_ = ln.Close()
		t.Fatalf("expected initial live cached probe ok, got hp=%q ok=%v", hp, ok)
	}
	// Close listener: within 15s TTL, cached result stays true.
	_ = ln.Close()
	probeNow = probeNow.Add(10 * time.Second)
	if _, ok := probeLoopbackVoiceGatewayCached(baseURL); !ok {
		t.Fatalf("expected 15s ok TTL cache hit")
	}
	// Advance past 15s -> re-probes live -> returns false (cached for 3s).
	probeNow = probeNow.Add(6 * time.Second)
	if _, ok := probeLoopbackVoiceGatewayCached(baseURL); ok {
		t.Fatalf("expected probe after 15s expiry to detect closed listener")
	}
	// Re-open on a fresh check after 3s fail TTL: verify cache cap <= 64.
	for i := 0; i < voiceLoopbackProbeMaxSize+10; i++ {
		probeNow = probeNow.Add(time.Millisecond)
		storeLoopbackProbeCache(fmt.Sprintf("127.0.0.1:%d", 30000+i), true, probeNow)
	}
	loopbackProbeCacheMu.Lock()
	probeLen := len(loopbackProbeCache)
	loopbackProbeCacheMu.Unlock()
	if probeLen > voiceLoopbackProbeMaxSize {
		t.Fatalf("loopback probe cache exceeded cap %d: got %d", voiceLoopbackProbeMaxSize, probeLen)
	}
}

func TestVoiceWave1_ThinkingProbeMonotonicConcurrencyGuard(t *testing.T) {
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, nil, nil)
	apiBase := "https://api.example.com/v1"
	model := "vendor/concurrent-model"

	// Advance cursor from reasoning_effort_none (0) -> enable_thinking_false (1) -> thinking_disabled (2), then lock OK.
	vc.recordThinkingOutcome(apiBase, model, "", thinkingStratReasoningNone, 12, false)
	if got := vc.currentThinkingStrategy(apiBase, model, ""); got != thinkingStratEnableThinkingFalse {
		t.Fatalf("expected cursor at enable_thinking_false, got %q", got)
	}
	vc.recordThinkingOutcome(apiBase, model, "", thinkingStratEnableThinkingFalse, 8, false)
	if got := vc.currentThinkingStrategy(apiBase, model, ""); got != thinkingStratThinkingDisabled {
		t.Fatalf("expected cursor at thinking_disabled, got %q", got)
	}
	vc.recordThinkingOutcome(apiBase, model, "", thinkingStratThinkingDisabled, 0, false)

	// Stale/out-of-order callback from earlier candidate (cursor 0 -> 0 lockedOK, or cursor 0 -> 1 reject) MUST NOT regress cursor 2!
	vc.recordThinkingOutcome(apiBase, model, "", thinkingStratReasoningNone, 0, false)
	if got := vc.currentThinkingStrategy(apiBase, model, ""); got != thinkingStratThinkingDisabled {
		t.Fatalf("late callback from cursor 0 regressed probe cursor to %q", got)
	}
	vc.recordThinkingExplicitReject(apiBase, model, "", thinkingStratReasoningNone)
	if got := vc.currentThinkingStrategy(apiBase, model, ""); got != thinkingStratThinkingDisabled {
		t.Fatalf("late reject from cursor 0 regressed probe cursor to %q", got)
	}
	// Stale non-locked write at same cursor 2 (e.g., late reject from cursor 1 targeting cursor 2) must not downgrade LockedOK.
	vc.recordThinkingExplicitReject(apiBase, model, "", thinkingStratEnableThinkingFalse)
	vc.thinkingProbeMu.Lock()
	entry := vc.thinkingProbeCache[thinkingProbeKey(apiBase, model)]
	lockedAfterStale := entry != nil && entry.LockedOK && entry.Cursor == 2
	vc.thinkingProbeMu.Unlock()
	if !lockedAfterStale {
		t.Fatalf("stale reject from cursor 1 downgraded LockedOK at cursor 2: %+v", entry)
	}

	// Concurrent stress under -race: cursor must only move monotonically forward (never backward).
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				switch (id + i) % 3 {
				case 0:
					vc.recordThinkingOutcome(apiBase, model, "", thinkingStratReasoningNone, 0, false)
				case 1:
					vc.recordThinkingOutcome(apiBase, model, "", thinkingStratThinkingDisabled, 0, false)
				default:
					_ = vc.currentThinkingStrategy(apiBase, model, "")
				}
			}
		}(g)
	}
	wg.Wait()
	if got := vc.currentThinkingStrategy(apiBase, model, ""); got != thinkingStratThinkingDisabled {
		t.Fatalf("concurrent callbacks regressed cursor from thinking_disabled to %q", got)
	}

	// Also verify P2-1: Anthropic "max_tokens" truncation signal is preserved over subsequent "end_turn"/"stop".
	perfStore := newVoicePerfStore(t.TempDir())
	_ = perfStore.SetEnabled(true)
	sp := perfStore.StartServerSpan("trace-trunc-anth", "t1", "vs1", time.Now())
	sp.SetFinishReason("max_tokens")
	sp.SetFinishReason("end_turn")
	sp.Finish()
	perfStore.Flush()
	an := perfStore.Analyze(voicePerfQueryOpts{TraceID: "trace-trunc-anth"})
	if len(an.Traces) != 1 || an.Traces[0].Server == nil || an.Traces[0].Server.FinishReason != "max_tokens" {
		t.Fatalf("expected max_tokens truncation signal preserved, got %+v", an.Traces)
	}
}

func TestVoiceWave1_SaveVoiceConfigFileGenericMapPreserveMerge(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "voice.json")
	initialJSON := `{
  "mode": "external",
  "api_base": "https://api.example.com/v1",
  "model": "old-model",
  "api_key": "sk-old-secret",
  "api_format": "openai",
  "provider": "custom",
  "stt_mode": "openai_compatible",
  "stt_api_base": "https://stt.example.com/v1",
  "stt_model": "whisper-1",
  "stt_api_key": "sk-stt-secret",
  "tool_mode": "gated",
  "thinking_off_mode": "enable_thinking_false",
  "custom_ext_flag": true,
  "future_nested": {
    "k": "v1"
  }
}`
	if err := os.WriteFile(cfgPath, []byte(initialJSON), 0o600); err != nil {
		t.Fatalf("write initial voice.json: %v", err)
	}

	// 1. Setup / import rewrite using mergePreservedVoiceOptionalConfig preserves stt_*, tool_mode,
	// thinking_off_mode, AND unknown custom extension keys while switching mode external -> auto!
	prev, ok := readVoiceFileConfigBestEffort(cfgPath)
	if !ok {
		t.Fatalf("readVoiceFileConfigBestEffort failed")
	}
	imported := voiceFileConfig{
		Mode:      "auto",
		APIBase:   "https://api.example.com/v1",
		Model:     "new-fast-model",
		APIKey:    "sk-imported-secret",
		APIFormat: "openai",
		Provider:  "pi:demo",
	}
	mergePreservedVoiceOptionalConfig(&imported, prev)
	if err := saveVoiceConfigFile(cfgPath, imported); err != nil {
		t.Fatalf("saveVoiceConfigFile failed: %v", err)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read merged voice.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal merged voice.json: %v", err)
	}
	if doc["mode"] != "auto" || doc["provider"] != "pi:demo" || doc["model"] != "new-fast-model" || doc["api_key"] != "sk-imported-secret" {
		t.Fatalf("import overwrite did not cleanly replace LLM core fields: %#v", doc)
	}
	if doc["stt_mode"] != "openai_compatible" || doc["stt_api_key"] != "sk-stt-secret" {
		t.Fatalf("existing stt_* fields lost: %#v", doc)
	}
	if doc["tool_mode"] != "gated" || doc["thinking_off_mode"] != "enable_thinking_false" {
		t.Fatalf("tool_mode or thinking_off_mode lost: %#v", doc)
	}
	if doc["custom_ext_flag"] != true {
		t.Fatalf("unknown extension bool key lost: %#v", doc)
	}
	nested, _ := doc["future_nested"].(map[string]any)
	if nested["k"] != "v1" {
		t.Fatalf("unknown nested extension object lost: %#v", doc)
	}

	// 2. Explicit clearing of managed fields (mode="" / provider="" / api_key="" / tool_mode="" / thinking_off_mode="")
	// MUST delete them from disk (never resurrect stale values) while STILL preserving unknown extension keys!
	if err := saveVoiceConfigFile(cfgPath, voiceFileConfig{
		APIBase:   "http://127.0.0.1:11434/v1",
		Model:     "qwen2.5:7b",
		NoKey:     true,
		APIFormat: "openai",
	}); err != nil {
		t.Fatalf("saveVoiceConfigFile explicit clear failed: %v", err)
	}
	raw2, _ := os.ReadFile(cfgPath)
	var doc2 map[string]any
	_ = json.Unmarshal(raw2, &doc2)
	for _, cleared := range []string{"mode", "provider", "api_key", "stt_mode", "stt_api_key", "tool_mode", "thinking_off_mode"} {
		if _, resurrected := doc2[cleared]; resurrected {
			t.Fatalf("cleared managed key %q resurrected on disk: %#v", cleared, doc2)
		}
	}
	if doc2["no_key"] != true || doc2["custom_ext_flag"] != true {
		t.Fatalf("explicit clear corrupted no_key or unknown extension keys: %#v", doc2)
	}
	nested2, _ := doc2["future_nested"].(map[string]any)
	if nested2["k"] != "v1" {
		t.Fatalf("unknown nested extension object lost after explicit clear: %#v", doc2)
	}

	// 3. HTTP POST /api/voice/config/external preserves existing tool_mode & thinking_off_mode & unknown keys,
	// and POST /api/voice/config/reset-auto restores env IFLYTERM_VOICE_TOOL_MODE / IFLYTERM_VOICE_THINKING_OFF_MODE.
	if err := saveVoiceConfigFile(cfgPath, voiceFileConfig{
		Mode:            "external",
		APIBase:         "https://api.example.com/v1",
		Model:           "model-v1",
		APIKey:          "sk-ext-key",
		APIFormat:       "openai",
		ToolMode:        "gated",
		ThinkingOffMode: "enable_thinking_false",
	}); err != nil {
		t.Fatalf("re-seed voice.json: %v", err)
	}
	_, vc, mux := newWave2TestManager(t, VoiceConfig{
		Enabled:          true,
		Mode:             "external",
		ExternalOverride: true,
		APIBase:          "https://api.example.com/v1",
		Model:            "model-v1",
		APIKey:           "sk-ext-key",
		APIFormat:        "openai",
		ToolMode:         "gated",
		ThinkingOffMode:  "enable_thinking_false",
	})
	vc.SetConfigPath(cfgPath)

	rrExt := httptest.NewRecorder()
	mux.ServeHTTP(rrExt, httptest.NewRequest(http.MethodPost, "/api/voice/config/external", strings.NewReader(
		`{"api_base":"https://api.example.com/v1","model":"model-v2","api_format":"openai"}`,
	)))
	if rrExt.Code != http.StatusOK {
		t.Fatalf("POST /api/voice/config/external failed: %d %s", rrExt.Code, rrExt.Body.String())
	}
	loaded, err := loadVoiceConfig(VoiceCLIFlags{ConfigPath: cfgPath}, func(string) string { return "" })
	if err != nil {
		t.Fatalf("loadVoiceConfig after external update failed: %v", err)
	}
	if loaded.Model != "model-v2" || loaded.ToolMode != "gated" || loaded.ThinkingOffMode != "enable_thinking_false" {
		t.Fatalf("external update lost optional config: %+v", loaded)
	}
	rawExt, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(rawExt), `"custom_ext_flag": true`) {
		t.Fatalf("external update lost unknown custom_ext_flag: %s", rawExt)
	}

	// Verify /api/voice/config/reset-auto restores env overrides for tool_mode & thinking_off_mode.
	t.Setenv("IFLYTERM_VOICE_TOOL_MODE", "off")
	t.Setenv("IFLYTERM_VOICE_THINKING_OFF_MODE", "omit")
	rrReset := httptest.NewRecorder()
	mux.ServeHTTP(rrReset, httptest.NewRequest(http.MethodPost, "/api/voice/config/reset-auto", nil))
	if rrReset.Code != http.StatusOK {
		t.Fatalf("POST /api/voice/config/reset-auto failed: %d %s", rrReset.Code, rrReset.Body.String())
	}
	afterReset := vc.currentConfig()
	if afterReset.ToolMode != "off" || afterReset.ThinkingOffMode != "omit" {
		t.Fatalf("reset-auto did not restore env optional config: tool_mode=%q thinking_off_mode=%q", afterReset.ToolMode, afterReset.ThinkingOffMode)
	}

	// Verify loadVoiceConfig env overrides directly as well.
	if err := saveVoiceConfigFile(cfgPath, voiceFileConfig{
		Mode:            "external",
		APIBase:         "http://127.0.0.1:11434/v1",
		Model:           "qwen2.5:7b",
		NoKey:           true,
		APIFormat:       "openai",
		ToolMode:        "gated",
		ThinkingOffMode: "enable_thinking_false",
	}); err != nil {
		t.Fatalf("re-seed for env test: %v", err)
	}
	loadedEnv, err := loadVoiceConfig(VoiceCLIFlags{ConfigPath: cfgPath}, func(k string) string {
		switch k {
		case "IFLYTERM_VOICE_TOOL_MODE":
			return "auto"
		case "IFLYTERM_VOICE_THINKING_OFF_MODE":
			return "omit"
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatalf("loadVoiceConfig with env failed: %v", err)
	}
	if loadedEnv.ToolMode != "auto" || loadedEnv.ThinkingOffMode != "omit" {
		t.Fatalf("env overrides failed: tool_mode=%q thinking_off_mode=%q", loadedEnv.ToolMode, loadedEnv.ThinkingOffMode)
	}
}
