package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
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

func newWave2TestManager(t *testing.T, cfg VoiceConfig) (*agyManager, *voiceConciergeManager, *http.ServeMux) {
	t.Helper()
	mgr := newAgyManager()
	mgr.drafts = newAgyDraftStore(filepath.Join(t.TempDir(), "drafts.json"))
	vc := newVoiceConciergeManager(cfg, mgr, nil)
	vc.skipIPCheckForTest = true
	mux := http.NewServeMux()
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool { return true }
	registerAgyDraftRoutes(mux, mgr, mgr.drafts, checkAuth, nil)
	vc.registerRoutes(mux, checkAuth)
	return mgr, vc, mux
}

func makeWave2MultipartAudio(t *testing.T, audioBytes []byte, lang string, focusPID string) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("audio", "clip.bin")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := fw.Write(audioBytes); err != nil {
		t.Fatalf("Write audio: %v", err)
	}
	if lang != "" {
		_ = mw.WriteField("language", lang)
	}
	if focusPID != "" {
		_ = mw.WriteField("focus_wt_pid", focusPID)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("Close multipart: %v", err)
	}
	return &buf, mw.FormDataContentType()
}

// 1. /api/voice/polish: normal structured polish, focus snapshot scrubbing, style=revise,
// /clear rejection, independent rate limit (15/min), timeout (504), unconfigured (503).
func TestVoiceWave2_01_Polish(t *testing.T) {
	var (
		mu              sync.Mutex
		nextReply       = "【目标】排查终端卡死问题并验证单测。\n【约束】不修改无关文件。\n【验收】通过 winbuild 跑通单测。"
		nextDelay       time.Duration
		seenTools       bool
		lastUserContent string
	)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Tools    any            `json:"tools"`
			Messages []voiceMessage `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		if body.Tools != nil {
			seenTools = true
		}
		if len(body.Messages) > 0 {
			lastUserContent = body.Messages[len(body.Messages)-1].Content
		}
		reply := nextReply
		delay := nextDelay
		mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": reply}},
			},
		})
	}))
	defer up.Close()

	_, vc, mux := newWave2TestManager(t, VoiceConfig{
		Enabled:          true,
		Mode:             "external",
		ExternalOverride: true,
		APIBase:          up.URL,
		APIBaseHost:      "local-gateway",
		Model:            "deepseek-chat",
		APIFormat:        "openai",
		APIKey:           "sk-test-polish-key",
	})
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{
			WTPID:          36860,
			ConversationID: "3e11242d-77f2-4f42-8af6-cd1377bcfdd3",
			Alias:          "老A",
			Title:          "排查终端卡死 sk-secret1234567890abcdef123456",
			Cwd:            t.TempDir(),
			RunState:       "idle",
		}}
	}

	postPolish := func(payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/voice/polish", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		return rr
	}

	// 1a. Normal structured polish + focus snapshot injection (scrubbed) + zero tools.
	rr := postPolish(map[string]any{
		"raw_text": "那个啥，帮我看下刚才那个终端卡死的问题，别改别的文件，先跑一下温必尔德看看单测过不过",
		"wt_pid":   36860,
		"style":    "structured",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		OK             bool     `json:"ok"`
		PolishedText   string   `json:"polished_text"`
		Style          string   `json:"style"`
		CorrectedTerms []string `json:"corrected_terms"`
		Model          string   `json:"model"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || !resp.OK {
		t.Fatalf("unexpected polish response: %s", rr.Body.String())
	}
	if resp.Style != "structured" || resp.Model != "deepseek-chat" || !strings.Contains(resp.PolishedText, "winbuild") {
		t.Fatalf("unexpected polish payload: %+v", resp)
	}
	mu.Lock()
	gotSeenTools := seenTools
	gotUser := lastUserContent
	mu.Unlock()
	if gotSeenTools {
		t.Fatalf("polish MUST be zero-tool pure inference")
	}
	if !strings.Contains(gotUser, "<untrusted_workspace_data>") || strings.Contains(gotUser, "sk-secret1234567890abcdef123456") {
		t.Fatalf("expected scrubbed focus snapshot inside <untrusted_workspace_data>, got: %s", gotUser)
	}
	if strings.Contains(gotUser, "other_sessions") || strings.Contains(gotUser, "recent_turns") {
		t.Fatalf("polish prompt must use lean focus metadata (no bloated other_sessions/recent_turns), got: %s", gotUser)
	}

	// 1b. style=revise passes current_draft inside <untrusted_workspace_data>.
	rrRev := postPolish(map[string]any{
		"raw_text":      "把验收改成跑 race 单测",
		"style":         "revise",
		"current_draft": "【目标】修 bug\n【验收】跑单测",
	})
	if rrRev.Code != http.StatusOK {
		t.Fatalf("expected 200 for revise, got %d: %s", rrRev.Code, rrRev.Body.String())
	}
	mu.Lock()
	revUser := lastUserContent
	mu.Unlock()
	if !strings.Contains(revUser, "现有草稿内容") || !strings.Contains(revUser, "【目标】修 bug") {
		t.Fatalf("expected current_draft in revise prompt, got: %s", revUser)
	}

	// 1c. Rejects /clear output with 422 forbidden_command.
	mu.Lock()
	nextReply = "/clear 然后重新开始"
	mu.Unlock()
	rrCmd := postPolish(map[string]any{"raw_text": "帮我清一下", "style": "concise"})
	if rrCmd.Code != http.StatusUnprocessableEntity || !strings.Contains(rrCmd.Body.String(), `"forbidden_command"`) {
		t.Fatalf("expected 422 forbidden_command, got %d: %s", rrCmd.Code, rrCmd.Body.String())
	}

	// 1d. Validation errors (empty / invalid style).
	if rrEmpty := postPolish(map[string]any{"raw_text": "   "}); rrEmpty.Code != http.StatusBadRequest || !strings.Contains(rrEmpty.Body.String(), `"empty_input"`) {
		t.Fatalf("expected 400 empty_input, got %d: %s", rrEmpty.Code, rrEmpty.Body.String())
	}
	if rrStyle := postPolish(map[string]any{"raw_text": "测试", "style": "bogus"}); rrStyle.Code != http.StatusBadRequest || !strings.Contains(rrStyle.Body.String(), `"invalid_style"`) {
		t.Fatalf("expected 400 invalid_style, got %d: %s", rrStyle.Code, rrStyle.Body.String())
	}

	// 1e. Timeout returns 504 upstream_timeout.
	mu.Lock()
	nextReply = "ok"
	nextDelay = 250 * time.Millisecond
	mu.Unlock()
	vc.polishTimeout = 60 * time.Millisecond
	rrTO := postPolish(map[string]any{"raw_text": "测试超时"})
	if rrTO.Code != http.StatusGatewayTimeout || !strings.Contains(rrTO.Body.String(), `"upstream_timeout"`) {
		t.Fatalf("expected 504 upstream_timeout, got %d: %s", rrTO.Code, rrTO.Body.String())
	}
	mu.Lock()
	nextDelay = 0
	mu.Unlock()
	vc.polishTimeout = voicePolishTimeout

	// 1f. Independent rate limit (15 req/min). We already consumed 4 allowed calls above; next 11 pass, 16th -> 429.
	for i := 0; i < 11; i++ {
		r2 := postPolish(map[string]any{"raw_text": fmt.Sprintf("第 %d 次测试", i)})
		if r2.Code != http.StatusOK {
			t.Fatalf("expected 200 on request %d/15, got %d: %s", i+5, r2.Code, r2.Body.String())
		}
	}
	rr429 := postPolish(map[string]any{"raw_text": "第 16 次应触发限流"})
	if rr429.Code != http.StatusTooManyRequests || !strings.Contains(rr429.Body.String(), `"rate_limited"`) || !strings.Contains(rr429.Body.String(), `"retry_after_sec"`) {
		t.Fatalf("expected 429 rate_limited + retry_after_sec, got %d: %s", rr429.Code, rr429.Body.String())
	}

	// 1g. Unconfigured voice LLM returns 503 voice_llm_unavailable.
	_, _, muxDisabled := newWave2TestManager(t, VoiceConfig{Enabled: false})
	rawDis, _ := json.Marshal(map[string]any{"raw_text": "测试未配置"})
	rrDis := httptest.NewRecorder()
	muxDisabled.ServeHTTP(rrDis, httptest.NewRequest(http.MethodPost, "/api/voice/polish", bytes.NewReader(rawDis)))
	if rrDis.Code != http.StatusServiceUnavailable || !strings.Contains(rrDis.Body.String(), `"voice_llm_unavailable"`) {
		t.Fatalf("expected 503 voice_llm_unavailable, got %d: %s", rrDis.Code, rrDis.Body.String())
	}
}

// 2. /api/voice/stt: valid audio proxy, forged magic / >5MiB rejection, disabled status,
// stt_api_base SSRF rejection, cross-origin api_key isolation vs same-origin reuse.
func TestVoiceWave2_02_STT(t *testing.T) {
	var (
		mu         sync.Mutex
		gotAuth    string
		gotModel   string
		gotLang    string
		gotPrompt  string
		gotFileLen int
	)
	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/audio/transcriptions" {
			http.NotFound(w, r)
			return
		}
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		var m, l, p string
		var flen int
		for {
			part, perr := mr.NextPart()
			if perr == io.EOF {
				break
			}
			if perr != nil {
				http.Error(w, perr.Error(), http.StatusBadRequest)
				return
			}
			raw, _ := io.ReadAll(part)
			switch part.FormName() {
			case "model":
				m = string(raw)
			case "language":
				l = string(raw)
			case "prompt":
				p = string(raw)
			case "file":
				flen = len(raw)
			}
		}
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotModel = m
		gotLang = l
		gotPrompt = p
		gotFileLen = flen
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text": "帮我看下 winbuild\x00 的单测结果 sk-leak1234567890abcdef123456",
		})
	}))
	defer sttSrv.Close()

	// 2a. Valid WAV proxy + same-origin api_key reuse + focus_wt_pid hotwords prompt + output scrub.
	_, vc, mux := newWave2TestManager(t, VoiceConfig{
		Enabled:          true,
		Mode:             "external",
		ExternalOverride: true,
		APIBase:          sttSrv.URL,
		APIBaseHost:      "local-gateway",
		Model:            "deepseek-chat",
		APIKey:           "sk-same-origin-secret",
		STTMode:          "openai_compatible",
		STTAPIBase:       sttSrv.URL,
		STTModel:         "whisper-1",
	})
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 36860, Alias: "老A", Cwd: filepath.Join(t.TempDir(), "iflyterm")}}
	}

	// Verify /api/voice/status surfaces stt_enabled, stt_provider, polish_enabled.
	rrStat := httptest.NewRecorder()
	mux.ServeHTTP(rrStat, httptest.NewRequest(http.MethodGet, "/api/voice/status", nil))
	if rrStat.Code != http.StatusOK {
		t.Fatalf("status HTTP %d: %s", rrStat.Code, rrStat.Body.String())
	}
	var statDoc map[string]any
	_ = json.Unmarshal(rrStat.Body.Bytes(), &statDoc)
	if statDoc["stt_enabled"] != true || statDoc["stt_provider"] != "openai_compatible" || statDoc["polish_enabled"] != true {
		t.Fatalf("unexpected /api/voice/status wave2 fields: %+v", statDoc)
	}

	wavBytes := append([]byte("RIFF\x24\x00\x00\x00WAVEfmt "), make([]byte, 32)...)
	bodyBuf, ct := makeWave2MultipartAudio(t, wavBytes, "zh", "36860")
	req := httptest.NewRequest(http.MethodPost, "/api/voice/stt", bodyBuf)
	req.Header.Set("Content-Type", ct)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 STT, got %d: %s", rr.Code, rr.Body.String())
	}
	var sttResp struct {
		OK       bool   `json:"ok"`
		Text     string `json:"text"`
		Language string `json:"language"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &sttResp)
	if !sttResp.OK || sttResp.Language != "zh" || strings.Contains(sttResp.Text, "sk-leak") || strings.Contains(sttResp.Text, "\x00") {
		t.Fatalf("unexpected STT response: %+v", sttResp)
	}
	mu.Lock()
	if gotAuth != "Bearer sk-same-origin-secret" || gotModel != "whisper-1" || gotLang != "zh" || gotFileLen != len(wavBytes) || !strings.Contains(gotPrompt, "老A") {
		mu.Unlock()
		t.Fatalf("unexpected proxied STT fields: auth=%q model=%q lang=%q len=%d prompt=%q", gotAuth, gotModel, gotLang, gotFileLen, gotPrompt)
	}
	mu.Unlock()

	// 2b. Forged magic bytes rejected with 400 invalid_audio_format.
	badBuf, badCT := makeWave2MultipartAudio(t, []byte("<!DOCTYPE html>not audio"), "zh", "")
	reqBad := httptest.NewRequest(http.MethodPost, "/api/voice/stt", badBuf)
	reqBad.Header.Set("Content-Type", badCT)
	rrBad := httptest.NewRecorder()
	mux.ServeHTTP(rrBad, reqBad)
	if rrBad.Code != http.StatusBadRequest || !strings.Contains(rrBad.Body.String(), `"invalid_audio_format"`) {
		t.Fatalf("expected 400 invalid_audio_format, got %d: %s", rrBad.Code, rrBad.Body.String())
	}

	// 2c. Oversized > 5MiB rejected with 413 audio_too_large.
	bigAudio := append([]byte("OggS"), make([]byte, (5<<20)+1024)...)
	bigBuf, bigCT := makeWave2MultipartAudio(t, bigAudio, "zh", "")
	reqBig := httptest.NewRequest(http.MethodPost, "/api/voice/stt", bigBuf)
	reqBig.Header.Set("Content-Type", bigCT)
	rrBig := httptest.NewRecorder()
	mux.ServeHTTP(rrBig, reqBig)
	if rrBig.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rrBig.Body.String(), `"audio_too_large"`) {
		t.Fatalf("expected 413 audio_too_large, got %d: %s", rrBig.Code, rrBig.Body.String())
	}

	// 2d. Disabled STT returns 503 stt_disabled.
	_, _, muxDis := newWave2TestManager(t, VoiceConfig{Enabled: true, STTMode: "disabled"})
	okBuf, okCT := makeWave2MultipartAudio(t, wavBytes, "zh", "")
	reqDis := httptest.NewRequest(http.MethodPost, "/api/voice/stt", okBuf)
	reqDis.Header.Set("Content-Type", okCT)
	rrDis := httptest.NewRecorder()
	muxDis.ServeHTTP(rrDis, reqDis)
	if rrDis.Code != http.StatusServiceUnavailable || !strings.Contains(rrDis.Body.String(), `"stt_disabled"`) {
		t.Fatalf("expected 503 stt_disabled, got %d: %s", rrDis.Code, rrDis.Body.String())
	}

	// 2e. SSRF stt_api_base (metadata IP / private IP / non-loopback HTTP) MUST be blocked.
	for _, badURL := range []string{
		"https://169.254.169.254/v1",
		"https://10.0.0.8/v1",
		"http://evil.example.com:8080/v1",
		"https://127.0.0.1:8443/v1",
	} {
		mgrSSRF := newAgyManager()
		vcSSRF := newVoiceConciergeManager(VoiceConfig{
			Enabled:    true,
			STTMode:    "openai_compatible",
			STTAPIBase: badURL,
		}, mgrSSRF, nil)
		// Keep skipIPCheckForTest = false so SSRF IP check runs!
		if _, err := vcSSRF.resolveSTTConfig(VoiceConfig{}); err == nil {
			t.Fatalf("expected SSRF rejection for stt_api_base=%q", badURL)
		}
	}

	// 2f. Cross-origin stt_api_base MUST NOT leak api_key.
	mu.Lock()
	gotAuth = "SENTINEL"
	mu.Unlock()
	_, _, muxCross := newWave2TestManager(t, VoiceConfig{
		Enabled:          true,
		Mode:             "external",
		ExternalOverride: true,
		APIBase:          "https://api.deepseek.com/v1",
		APIKey:           "sk-must-not-leak-cross-origin",
		STTMode:          "openai_compatible",
		STTAPIBase:       sttSrv.URL, // different origin!
		STTModel:         "whisper-1",
	})
	crossBuf, crossCT := makeWave2MultipartAudio(t, wavBytes, "zh", "")
	reqCross := httptest.NewRequest(http.MethodPost, "/api/voice/stt", crossBuf)
	reqCross.Header.Set("Content-Type", crossCT)
	rrCross := httptest.NewRecorder()
	muxCross.ServeHTTP(rrCross, reqCross)
	if rrCross.Code != http.StatusOK {
		t.Fatalf("expected 200 cross-origin STT, got %d: %s", rrCross.Code, rrCross.Body.String())
	}
	mu.Lock()
	leakedAuth := gotAuth
	mu.Unlock()
	if leakedAuth != "" {
		t.Fatalf("CROSS-ORIGIN KEY LEAK: expected empty Authorization header, got %q", leakedAuth)
	}
}

// 3. /api/voice/hotwords: aggregates @alias + repo dir + dev hotwords, filters .env/secrets, stable version_hash.
func TestVoiceWave2_03_Hotwords(t *testing.T) {
	projDir := filepath.Join(t.TempDir(), "iflyterm")
	if err := os.MkdirAll(filepath.Join(projDir, "server"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	_ = os.WriteFile(filepath.Join(projDir, ".env"), []byte("SECRET=1"), 0600)
	_ = os.WriteFile(filepath.Join(projDir, "api_key_secret.txt"), []byte("x"), 0600)
	_ = os.WriteFile(filepath.Join(projDir, "broker.go"), []byte("package main"), 0644)

	_, vc, mux := newWave2TestManager(t, VoiceConfig{Enabled: true})
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{
			{
				WTPID: 36860,
				Alias: "@老A",
				Role:  &SessionRoleSummary{Name: "架构师"},
				Cwd:   projDir,
			},
			{
				WTPID: 31552,
				Alias: "sk-1234567890abcdef1234567890", // must be filtered out!
				Role:  &SessionRoleSummary{Name: "9f8e7d6c5b4a3210fedcba9876543210"}, // high-entropy hex must be filtered!
				Cwd:   filepath.Join(t.TempDir(), "secret_tokens"),
			},
		}
	}

	rr1 := httptest.NewRecorder()
	mux.ServeHTTP(rr1, httptest.NewRequest(http.MethodGet, "/api/voice/hotwords?focus_wt_pid=36860&limit=50", nil))
	if rr1.Code != http.StatusOK {
		t.Fatalf("expected 200 hotwords, got %d: %s", rr1.Code, rr1.Body.String())
	}
	var doc1 struct {
		OK          bool               `json:"ok"`
		VersionHash string             `json:"version_hash"`
		TTLSec      int                `json:"ttl_sec"`
		Hotwords    []voiceHotwordItem `json:"hotwords"`
	}
	if err := json.Unmarshal(rr1.Body.Bytes(), &doc1); err != nil || !doc1.OK {
		t.Fatalf("invalid hotwords response: %s", rr1.Body.String())
	}
	if doc1.VersionHash == "" || doc1.TTLSec != 60 {
		t.Fatalf("unexpected version_hash/ttl: %+v", doc1)
	}
	found := make(map[string]float64)
	for _, hw := range doc1.Hotwords {
		found[hw.Text] = hw.Score
		low := strings.ToLower(hw.Text)
		if strings.Contains(low, ".env") || strings.Contains(low, "secret") || strings.HasPrefix(low, "sk-") || strings.Contains(low, "9f8e7d6c") {
			t.Fatalf("sensitive hotword leaked: %+v", hw)
		}
	}
	if found["老A"] != 2.0 || found["架构师"] != 2.0 || found["iflyterm"] != 1.8 || found["winbuild"] != 1.5 {
		t.Fatalf("expected prioritized hotwords (老A=2.0, 架构师=2.0, iflyterm=1.8, winbuild=1.5), got: %+v", found)
	}

	// Second call must yield identical stable version_hash.
	rr2 := httptest.NewRecorder()
	mux.ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/api/voice/hotwords?focus_wt_pid=36860&limit=50", nil))
	var doc2 struct {
		VersionHash string `json:"version_hash"`
	}
	_ = json.Unmarshal(rr2.Body.Bytes(), &doc2)
	if doc2.VersionHash != doc1.VersionHash {
		t.Fatalf("version_hash unstable: %q vs %q", doc1.VersionHash, doc2.VersionHash)
	}
}

// 4. answer_session_question: normal answering, expired/drifted question_hash rejection,
// invalid option rejection, high-risk question -> need_voice_confirm -> stage 2 execution.
func TestVoiceWave2_04_AnswerSessionQuestion(t *testing.T) {
	_, vc, _ := newWave2TestManager(t, VoiceConfig{Enabled: true})
	convID := "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 36860, ConversationID: convID, Alias: "老A", RunState: "needs_review"}}
	}

	curQuestions := []AgyQuestion{{
		Question:      "测试运行方式选哪个？",
		IsMultiSelect: false,
		Options:       []string{"使用 winbuild 远端执行", "仅编译不跑测"},
	}}
	curSeq := 42
	vc.getTranscriptFn = func(cid string) (cachedTranscript, error) {
		return cachedTranscript{
			items: []AgyChatItem{{
				Seq:       curSeq,
				Role:      "tool",
				Status:    "running",
				Questions: curQuestions,
			}},
		}, nil
	}

	var answeredCalls int32
	var lastAnswers []agyAnswerItem
	vc.answerQuestionFn = func(ctx context.Context, cid string, wtPID uint32, qs []AgyQuestion, answers []agyAnswerItem) error {
		atomic.AddInt32(&answeredCalls, 1)
		lastAnswers = answers
		return nil
	}

	pq := &AgyPendingQuestion{Seq: curSeq, Questions: curQuestions}
	validHash := computeQuestionHash(convID, pq)
	ctx := withVoiceTurnMeta(context.Background(), 36860, "选第一项")

	// 4a. Stale / mismatched question_hash MUST be rejected.
	outExp, counted := vc.executeAnswerSessionQuestion(ctx, "vs_q1", voiceAnswerSessionQuestionArgs{
		WTPID:        36860,
		QuestionHash: "0000000000000000",
		Answers:      []voiceAnswerQuestionItemArg{{QuestionIndex: 0, SelectedOptions: []string{"1"}}},
	})
	if counted || !strings.Contains(outExp, `"question_expired"`) || atomic.LoadInt32(&answeredCalls) != 0 {
		t.Fatalf("expected question_expired, got counted=%v out=%s", counted, outExp)
	}

	// 4b. Invalid option & multi-select on single-select MUST be rejected.
	outBadOpt, _ := vc.executeAnswerSessionQuestion(ctx, "vs_q1", voiceAnswerSessionQuestionArgs{
		WTPID:        36860,
		QuestionHash: validHash,
		Answers:      []voiceAnswerQuestionItemArg{{QuestionIndex: 0, SelectedOptions: []string{"不存在的选项"}}},
	})
	if !strings.Contains(outBadOpt, `"invalid_option"`) {
		t.Fatalf("expected invalid_option, got %s", outBadOpt)
	}
	outMulti, _ := vc.executeAnswerSessionQuestion(ctx, "vs_q1", voiceAnswerSessionQuestionArgs{
		WTPID:        36860,
		QuestionHash: validHash,
		Answers:      []voiceAnswerQuestionItemArg{{QuestionIndex: 0, SelectedOptions: []string{"1", "2"}}},
	})
	if !strings.Contains(outMulti, `"invalid_option"`) {
		t.Fatalf("expected single-select multi-option rejection, got %s", outMulti)
	}

	// 4c. Normal valid answer by 1-based ordinal succeeds.
	outOK, counted := vc.executeAnswerSessionQuestion(ctx, "vs_q1", voiceAnswerSessionQuestionArgs{
		WTPID:        36860,
		QuestionHash: validHash,
		Answers:      []voiceAnswerQuestionItemArg{{QuestionIndex: 0, SelectedOptions: []string{"第一项"}}},
	})
	if !counted || !strings.Contains(outOK, `"status":"answered"`) || atomic.LoadInt32(&answeredCalls) != 1 || len(lastAnswers) != 1 || len(lastAnswers[0].SelectedIndices) != 1 || lastAnswers[0].SelectedIndices[0] != 0 {
		t.Fatalf("expected answered index 0, got counted=%v out=%s answers=%+v", counted, outOK, lastAnswers)
	}

	// 4d. High-risk question triggers Stage 1 need_voice_confirm, then Stage 2 confirmation executes.
	curSeq = 43
	curQuestions = []AgyQuestion{{
		Question: "是否删除旧数据并强推分支？",
		Options:  []string{"确认删除并强推", "取消"},
	}}
	riskHash := computeQuestionHash(convID, &AgyPendingQuestion{Seq: curSeq, Questions: curQuestions})
	outStage1, counted1 := vc.executeAnswerSessionQuestion(ctx, "vs_q1", voiceAnswerSessionQuestionArgs{
		WTPID:        36860,
		QuestionHash: riskHash,
		Answers:      []voiceAnswerQuestionItemArg{{QuestionIndex: 0, SelectedOptions: []string{"确认删除并强推"}}},
	})
	if !counted1 || !strings.Contains(outStage1, `"need_voice_confirm"`) || atomic.LoadInt32(&answeredCalls) != 1 {
		t.Fatalf("expected need_voice_confirm on high-risk question, got %s", outStage1)
	}
	ctxConfirm := withVoiceTurnMeta(context.Background(), 36860, "确认")
	outStage2, counted2 := vc.executeAnswerSessionQuestion(ctxConfirm, "vs_q1", voiceAnswerSessionQuestionArgs{
		WTPID:        36860,
		QuestionHash: riskHash,
		Answers:      []voiceAnswerQuestionItemArg{{QuestionIndex: 0, SelectedOptions: []string{"确认删除并强推"}}},
	})
	if !counted2 || !strings.Contains(outStage2, `"status":"answered"`) || atomic.LoadInt32(&answeredCalls) != 2 {
		t.Fatalf("expected stage 2 high-risk confirmation to succeed, got %s", outStage2)
	}
}

// 5. approve_session_auth: askpass / pty_secret / oauth_handoff 100% blocked_high_risk.
func TestVoiceWave2_05_ApproveSessionAuth_BlocksSecrets(t *testing.T) {
	_, vc, _ := newWave2TestManager(t, VoiceConfig{Enabled: true})
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 36860, ConversationID: "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"}}
	}
	var submitCalled int32
	vc.authSubmitFn = func(promptID string, wtPID uint32, optionKey string) (int, error) {
		atomic.AddInt32(&submitCalled, 1)
		return 200, nil
	}

	for _, kind := range []string{"askpass", "pty_secret", "oauth_handoff"} {
		k := kind
		vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt {
			return &PendingAuthPrompt{
				PromptID: "ap_" + k,
				WTPID:    wtPID,
				Kind:     k,
				Title:    "输入密码",
				Options:  []PendingAuthOption{{Key: "trust", Label: "确认"}},
			}
		}
		ctx := withVoiceTurnMeta(context.Background(), 36860, "帮我确认")
		out, counted := vc.executeApproveSessionAuth(ctx, "vs_sec", voiceApproveSessionAuthArgs{
			WTPID:     36860,
			PromptID:  "ap_" + k,
			OptionKey: "trust",
		})
		if counted || !strings.Contains(out, `"blocked_high_risk"`) {
			t.Fatalf("kind=%s MUST return blocked_high_risk, got counted=%v out=%s", k, counted, out)
		}
	}
	if atomic.LoadInt32(&submitCalled) != 0 {
		t.Fatalf("authSubmitFn MUST NOT be called for secret prompts")
	}
}

// 6. approve_session_auth: high-risk tui_confirm (rm -rf / git push --force) blocks approve but allows exit.
func TestVoiceWave2_06_ApproveSessionAuth_HighRiskTUIConfirm(t *testing.T) {
	_, vc, _ := newWave2TestManager(t, VoiceConfig{Enabled: true})
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 36860, ConversationID: "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"}}
	}
	var lastOpt string
	var submitCount int32
	vc.authSubmitFn = func(promptID string, wtPID uint32, optionKey string) (int, error) {
		atomic.AddInt32(&submitCount, 1)
		lastOpt = optionKey
		return 200, nil
	}

	for _, title := range []string{"允许执行 rm -rf ./build？", "确认运行 git push --force origin main？"} {
		ttl := title
		vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt {
			return &PendingAuthPrompt{
				PromptID:   "ap_danger",
				WTPID:      wtPID,
				Kind:       "tui_confirm",
				Title:      ttl,
				SourceHint: "bash",
				Options: []PendingAuthOption{
					{Key: "trust", Label: "允许"},
					{Key: "exit", Label: "拒绝退出"},
				},
			}
		}
		ctx := withVoiceTurnMeta(context.Background(), 36860, "允许")
		outApprove, _ := vc.executeApproveSessionAuth(ctx, "vs_hr", voiceApproveSessionAuthArgs{
			WTPID:     36860,
			PromptID:  "ap_danger",
			OptionKey: "trust",
		})
		if !strings.Contains(outApprove, `"blocked_high_risk"`) {
			t.Fatalf("expected blocked_high_risk for %q, got %s", ttl, outApprove)
		}
	}
	if atomic.LoadInt32(&submitCount) != 0 {
		t.Fatalf("high-risk approve MUST NOT call submit")
	}

	// Rejecting via exit MUST succeed single-stage.
	ctxReject := withVoiceTurnMeta(context.Background(), 36860, "拒绝")
	outReject, counted := vc.executeApproveSessionAuth(ctxReject, "vs_hr", voiceApproveSessionAuthArgs{
		WTPID:     36860,
		PromptID:  "ap_danger",
		OptionKey: "exit",
	})
	if !counted || !strings.Contains(outReject, `"status":"rejected"`) || atomic.LoadInt32(&submitCount) != 1 || lastOpt != "exit" {
		t.Fatalf("expected single-stage reject exit to succeed, got counted=%v out=%s count=%d opt=%q", counted, outReject, submitCount, lastOpt)
	}
}

// 7. approve_session_auth: regular low/med tui_confirm mandatory two-stage action_hash loop.
func TestVoiceWave2_07_ApproveSessionAuth_TwoStageLoop(t *testing.T) {
	_, vc, _ := newWave2TestManager(t, VoiceConfig{Enabled: true})
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 36860, ConversationID: "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"}}
	}
	vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt {
		return &PendingAuthPrompt{
			PromptID:   "ap_trust_1",
			WTPID:      wtPID,
			Kind:       "tui_confirm",
			Title:      "允许访问目录 iflyterm？",
			SourceHint: "claude",
			Options: []PendingAuthOption{
				{Key: "trust", Label: "信任此目录", Style: "primary"},
				{Key: "exit", Label: "退出", Style: "secondary"},
			},
		}
	}
	var submitCount int32
	vc.authSubmitFn = func(promptID string, wtPID uint32, optionKey string) (int, error) {
		atomic.AddInt32(&submitCount, 1)
		return 200, nil
	}

	// Stage 1: EVEN if user says "确认允许" on the very first turn, server MUST hold for Stage 2!
	ctx1 := withVoiceTurnMeta(context.Background(), 36860, "确认允许")
	out1, counted1 := vc.executeApproveSessionAuth(ctx1, "vs_2s", voiceApproveSessionAuthArgs{
		WTPID:     36860,
		PromptID:  "ap_trust_1",
		OptionKey: "trust",
	})
	if !counted1 || !strings.Contains(out1, `"need_voice_confirm"`) || !strings.Contains(out1, `"action_hash"`) || atomic.LoadInt32(&submitCount) != 0 {
		t.Fatalf("Stage 1 MUST return need_voice_confirm without submitting, got counted=%v out=%s", counted1, out1)
	}

	// Negative reply on Stage 2 MUST NOT approve.
	ctxNeg := withVoiceTurnMeta(context.Background(), 36860, "算了先不要")
	outNeg, _ := vc.executeApproveSessionAuth(ctxNeg, "vs_2s", voiceApproveSessionAuthArgs{
		WTPID:     36860,
		PromptID:  "ap_trust_1",
		OptionKey: "trust",
	})
	if !strings.Contains(outNeg, `"need_voice_confirm"`) || atomic.LoadInt32(&submitCount) != 0 {
		t.Fatalf("negative utterance MUST NOT approve, got %s", outNeg)
	}

	// Stage 2: explicit affirmative confirmation approves and submits once.
	ctx2 := withVoiceTurnMeta(context.Background(), 36860, "确认信任")
	out2, counted2 := vc.executeApproveSessionAuth(ctx2, "vs_2s", voiceApproveSessionAuthArgs{
		WTPID:     36860,
		PromptID:  "ap_trust_1",
		OptionKey: "trust",
	})
	if !counted2 || !strings.Contains(out2, `"status":"approved"`) || atomic.LoadInt32(&submitCount) != 1 {
		t.Fatalf("Stage 2 MUST approve and submit, got counted=%v out=%s submits=%d", counted2, out2, submitCount)
	}
}

// 8. approve_session_auth: TOCTOU red-team test (prompt changes between Stage 1 and Stage 2 -> rejected).
func TestVoiceWave2_08_ApproveSessionAuth_TOCTOU(t *testing.T) {
	_, vc, _ := newWave2TestManager(t, VoiceConfig{Enabled: true})
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 36860, ConversationID: "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"}}
	}
	livePrompt := &PendingAuthPrompt{
		PromptID:   "ap_orig",
		WTPID:      36860,
		Kind:       "tui_confirm",
		Title:      "信任工作区 iflyterm？",
		SourceHint: "claude",
		Options:    []PendingAuthOption{{Key: "trust", Label: "信任此目录"}},
	}
	vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt { return livePrompt }
	var submitCount int32
	vc.authSubmitFn = func(promptID string, wtPID uint32, optionKey string) (int, error) {
		atomic.AddInt32(&submitCount, 1)
		return 200, nil
	}

	// Stage 1 hangs pending auth for ap_orig.
	ctx1 := withVoiceTurnMeta(context.Background(), 36860, "允许访问目录")
	out1, _ := vc.executeApproveSessionAuth(ctx1, "vs_toctou", voiceApproveSessionAuthArgs{
		WTPID:     36860,
		PromptID:  "ap_orig",
		OptionKey: "trust",
	})
	if !strings.Contains(out1, `"need_voice_confirm"`) {
		t.Fatalf("expected Stage 1 need_voice_confirm, got %s", out1)
	}

	// Swap prompt before Stage 2 (same option key, new prompt ID & title).
	livePrompt = &PendingAuthPrompt{
		PromptID:   "ap_swapped",
		WTPID:      36860,
		Kind:       "tui_confirm",
		Title:      "信任另一个未知目录 other-repo？",
		SourceHint: "claude",
		Options:    []PendingAuthOption{{Key: "trust", Label: "信任此目录"}},
	}

	ctx2 := withVoiceTurnMeta(context.Background(), 36860, "确认")
	out2, counted2 := vc.executeApproveSessionAuth(ctx2, "vs_toctou", voiceApproveSessionAuthArgs{
		WTPID:     36860,
		PromptID:  "ap_swapped",
		OptionKey: "trust",
	})
	if counted2 || !strings.Contains(out2, `"auth_prompt_changed"`) || atomic.LoadInt32(&submitCount) != 0 {
		t.Fatalf("TOCTOU swap MUST be rejected with auth_prompt_changed, got counted=%v out=%s submits=%d", counted2, out2, submitCount)
	}
}

// 9. approve_session_auth: 100% blocked under active_fed_turn OR temporary public web gateway session.
func TestVoiceWave2_09_ApproveSessionAuth_BlockedContext(t *testing.T) {
	_, vc, _ := newWave2TestManager(t, VoiceConfig{Enabled: true})
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 36860, ConversationID: "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"}}
	}
	vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt {
		return &PendingAuthPrompt{
			PromptID: "ap_ctx",
			WTPID:    wtPID,
			Kind:     "tui_confirm",
			Title:    "信任目录",
			Options:  []PendingAuthOption{{Key: "trust", Label: "信任"}, {Key: "exit", Label: "退出"}},
		}
	}
	var submitCount int32
	vc.authSubmitFn = func(promptID string, wtPID uint32, optionKey string) (int, error) {
		atomic.AddInt32(&submitCount, 1)
		return 200, nil
	}

	// 9a. Active federated turn blocks even exit/trust.
	vc.isActiveFedTurnFn = func(wtPID uint32) bool { return true }
	ctxFed := withVoiceTurnMeta(context.Background(), 36860, "同意")
	outFed, countedFed := vc.executeApproveSessionAuth(ctxFed, "vs_ctx", voiceApproveSessionAuthArgs{
		WTPID:     36860,
		PromptID:  "ap_ctx",
		OptionKey: "trust",
	})
	if countedFed || !strings.Contains(outFed, `"blocked_context"`) {
		t.Fatalf("active fed turn MUST return blocked_context, got %s", outFed)
	}

	// 9b. Public web gateway session blocks.
	vc.isActiveFedTurnFn = func(wtPID uint32) bool { return false }
	ctxWeb := withVoicePublicWebGateway(withVoiceTurnMeta(context.Background(), 36860, "同意"), true)
	outWeb, countedWeb := vc.executeApproveSessionAuth(ctxWeb, "vs_ctx", voiceApproveSessionAuthArgs{
		WTPID:     36860,
		PromptID:  "ap_ctx",
		OptionKey: "trust",
	})
	if countedWeb || !strings.Contains(outWeb, `"blocked_context"`) || atomic.LoadInt32(&submitCount) != 0 {
		t.Fatalf("public web gateway MUST return blocked_context, got %s", outWeb)
	}
}

// 10. POST /api/agy/draft/undo: restores snapshot, second undo -> 404 no_undo_snapshot, >10m TTL expired -> 404.
func TestVoiceWave2_10_DraftUndoHTTP(t *testing.T) {
	mgr, vc, mux := newWave2TestManager(t, VoiceConfig{Enabled: true})
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	vc.nowFn = func() time.Time { return now }

	convID := "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"
	prevDraft, _, _ := mgr.drafts.Set(convID, 36860, "原始第一版草稿内容")
	vc.recordDraftUndoSnapshot(convID, 36860, prevDraft)
	_, _, _ = mgr.drafts.Set(convID, 36860, "被覆盖后的第二版草稿")

	postUndo := func() *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{"pid": 36860, "conversation_id": convID})
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/agy/draft/undo", bytes.NewReader(raw)))
		return rr
	}

	// First undo restores original draft.
	rr1 := postUndo()
	if rr1.Code != http.StatusOK {
		t.Fatalf("expected 200 undo, got %d: %s", rr1.Code, rr1.Body.String())
	}
	var undoResp struct {
		OK        bool   `json:"ok"`
		DraftText string `json:"draft_text"`
	}
	_ = json.Unmarshal(rr1.Body.Bytes(), &undoResp)
	if !undoResp.OK || undoResp.DraftText != "原始第一版草稿内容" {
		t.Fatalf("unexpected undo response: %+v", undoResp)
	}
	if cur := mgr.drafts.GetReadOnly(convID, 36860); cur.Text != "原始第一版草稿内容" {
		t.Fatalf("draft store not restored: %q", cur.Text)
	}

	// Second undo returns 404 no_undo_snapshot.
	rr2 := postUndo()
	if rr2.Code != http.StatusNotFound || !strings.Contains(rr2.Body.String(), `"no_undo_snapshot"`) {
		t.Fatalf("expected 404 no_undo_snapshot on 2nd undo, got %d: %s", rr2.Code, rr2.Body.String())
	}

	// Expired (>10m TTL) returns 404 no_undo_snapshot.
	vc.recordDraftUndoSnapshot(convID, 36860, prevDraft)
	now = now.Add(10*time.Minute + 5*time.Second)
	rrExp := postUndo()
	if rrExp.Code != http.StatusNotFound || !strings.Contains(rrExp.Body.String(), `"no_undo_snapshot"`) {
		t.Fatalf("expected 404 no_undo_snapshot after 10m TTL, got %d: %s", rrExp.Code, rrExp.Body.String())
	}
}

// 11. save_to_input_draft(mode="undo"): voice undo loop + broadcasts draft_updated(mode="undo").
func TestVoiceWave2_11_SaveToInputDraftUndo(t *testing.T) {
	mgr, vc, _ := newWave2TestManager(t, VoiceConfig{Enabled: true})
	convID := "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 36860, ConversationID: convID, Alias: "老A"}}
	}

	draftCh := make(chan voiceDraftUpdatedEvent, 4)
	vc.mu.Lock()
	vc.sessions["vs_undo"] = &voiceSession{ID: "vs_undo", TargetWTPID: 36860, draftEventsCh: draftCh, UpdatedAt: vc.now()}
	vc.mu.Unlock()

	orig, _, _ := mgr.drafts.Set(convID, 36860, "撤销前的老草稿")
	vc.recordDraftUndoSnapshot(convID, 36860, orig)
	_, _, _ = mgr.drafts.Set(convID, 36860, "刚刚替换的新草稿")

	ctx := withVoiceTurnMeta(context.Background(), 36860, "撤回刚才的草稿修改")
	res := vc.executeSaveToInputDraft(ctx, "vs_undo", voiceSaveToInputDraftArgs{
		WTPID: 36860,
		Mode:  "undo",
		Text:  "",
	})
	if res.Status != "draft_undone" || !res.CountedAction || !strings.Contains(res.OutJSON, `"draft_undone"`) {
		t.Fatalf("expected draft_undone, got %+v", res)
	}
	if got := mgr.drafts.GetReadOnly(convID, 36860).Text; got != "撤销前的老草稿" {
		t.Fatalf("expected restored text, got %q", got)
	}
	select {
	case ev := <-draftCh:
		if ev.Mode != "undo" || ev.UndoAvailable {
			t.Fatalf("unexpected draft_updated event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatalf("expected draft_updated(mode=undo) broadcast")
	}
}

// 12. save_to_input_draft(mode="revise"): local revision saves undo snapshot; >80% shrink forces need_replace_confirm.
func TestVoiceWave2_12_SaveToInputDraftRevise(t *testing.T) {
	mgr, vc, _ := newWave2TestManager(t, VoiceConfig{Enabled: true})
	convID := "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 36860, ConversationID: convID, Alias: "老A"}}
	}
	draftCh := make(chan voiceDraftUpdatedEvent, 4)
	vc.mu.Lock()
	vc.sessions["vs_rev"] = &voiceSession{ID: "vs_rev", TargetWTPID: 36860, draftEventsCh: draftCh, UpdatedAt: vc.now()}
	vc.mu.Unlock()

	longOrig := "【目标】排查终端卡死与多会话状态同步问题，确保所有桌面与移动端子通道零丢帧。\n【约束】严格遵守零冲突文件边界，仅修改指定后端文件，不顺手重构无关代码。\n【验收】通过 winbuild 跑全量 -race 单测并附带三平台交叉编译日志。"
	_, _, _ = mgr.drafts.Set(convID, 36860, longOrig)

	// 12a. >80% shrink without explicit heavy-shrink intent MUST downgrade to need_replace_confirm.
	ctxShrink := withVoiceTurnMeta(context.Background(), 36860, "把验收改一下")
	resShrink := vc.executeSaveToInputDraft(ctxShrink, "vs_rev", voiceSaveToInputDraftArgs{
		WTPID: 36860,
		Mode:  "revise",
		Text:  "只跑单测",
	})
	if resShrink.Status != "need_replace_confirm" || !strings.Contains(resShrink.OutJSON, `"shrink_guard_triggered":true`) {
		t.Fatalf("expected shrink guard need_replace_confirm, got %+v", resShrink)
	}
	if cur := mgr.drafts.GetReadOnly(convID, 36860).Text; cur != longOrig {
		t.Fatalf("draft should remain untouched after shrink guard, got %q", cur)
	}

	// Clear pending replace so we test normal local revise cleanly.
	vc.mu.Lock()
	vc.sessions["vs_rev"].PendingDraftReplace = nil
	vc.mu.Unlock()

	// 12b. Normal local revise succeeds, stores undo snapshot, broadcasts undo_available=true.
	revisedText := "【目标】排查终端卡死与多会话状态同步问题，确保桌面与移动端子通道零丢帧。\n【约束】严格遵守零冲突文件边界，仅修改指定后端文件。\n【验收】通过 winbuild 跑全量 -race 单测并完成独立评审。"
	ctxRev := withVoiceTurnMeta(context.Background(), 36860, "把验收加上独立评审")
	resRev := vc.executeSaveToInputDraft(ctxRev, "vs_rev", voiceSaveToInputDraftArgs{
		WTPID: 36860,
		Mode:  "revise",
		Text:  revisedText,
	})
	if resRev.Status != "draft_saved" || !strings.Contains(resRev.OutJSON, `"undo_available":true`) {
		t.Fatalf("expected draft_saved with undo_available=true, got %+v", resRev)
	}
	if snap, ok := vc.getLastDraftUndoSnapshot(convID, 36860); !ok || snap.PreviousText != longOrig {
		t.Fatalf("expected undo snapshot recording original draft, got ok=%v snap=%+v", ok, snap)
	}
	select {
	case ev := <-draftCh:
		if ev.Mode != "revise" || !ev.UndoAvailable {
			t.Fatalf("expected draft_updated(mode=revise, undo_available=true), got %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatalf("expected draft_updated event for revise")
	}
}

// 13. /api/voice/events: unknown session_id returns 404 + JSON code:"voice_session_not_found".
func TestVoiceWave2_13_VoiceEvents404JSON(t *testing.T) {
	_, _, mux := newWave2TestManager(t, VoiceConfig{Enabled: true})
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/voice/events?session_id=missing_session_99&focus_wt_pid=36860", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Header().Get("Content-Type"), "application/json") || rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected headers: ct=%q cc=%q", rr.Header().Get("Content-Type"), rr.Header().Get("Cache-Control"))
	}
	var doc struct {
		OK    bool   `json:"ok"`
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &doc); err != nil {
		t.Fatalf("expected structured JSON body, got %q: %v", rr.Body.String(), err)
	}
	if doc.OK || doc.Code != "voice_session_not_found" || doc.Error != "voice session not found" {
		t.Fatalf("unexpected 404 JSON body: %+v", doc)
	}
}

// 14. focus_state attaches scrubbed pending_auth_summary (with voice_approvable) and pending_question_summary (with question_hash),
// plus verifies 12 orthogonal tools and single-turn mutual exclusion across all 4 write/confirm tools.
func TestVoiceWave2_14_FocusStateSummariesAndMutualExclusion(t *testing.T) {
	_, vc, _ := newWave2TestManager(t, VoiceConfig{Enabled: true})
	convID := "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 36860, ConversationID: convID, RunState: "needs_review"}}
	}
	vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt {
		return &PendingAuthPrompt{
			PromptID: "ap_focus_1",
			WTPID:    wtPID,
			Kind:     "tui_confirm",
			Title:    "允许访问目录 iflyterm sk-proj1234567890abcdef123456？",
			Options: []PendingAuthOption{
				{Key: "trust", Label: "信任此目录", Style: "primary"},
				{Key: "exit", Label: "退出", Style: "secondary"},
			},
		}
	}
	qs := []AgyQuestion{{
		Question:      "测试运行方式选哪个 sk-proj1234567890abcdef123456？",
		IsMultiSelect: false,
		Options:       []string{"使用 winbuild 远端执行", "仅编译不跑测"},
	}}
	vc.getTranscriptFn = func(cid string) (cachedTranscript, error) {
		return cachedTranscript{items: []AgyChatItem{{Seq: 7, Role: "tool", Status: "running", Questions: qs}}}, nil
	}

	ev, sig1 := vc.buildFocusStateEvent(36860)
	if ev == nil || ev.PendingAuthSummary == nil || ev.PendingQuestionSummary == nil {
		t.Fatalf("expected both pending_auth_summary and pending_question_summary, got %+v", ev)
	}
	if !ev.PendingAuthSummary.VoiceApprovable || ev.PendingAuthSummary.PromptID != "ap_focus_1" || len(ev.PendingAuthSummary.Options) != 2 {
		t.Fatalf("unexpected pending_auth_summary: %+v", ev.PendingAuthSummary)
	}
	if strings.Contains(ev.PendingAuthSummary.Title, "sk-proj") || strings.Contains(ev.PendingQuestionSummary.FirstQuestion, "sk-proj") {
		t.Fatalf("focus_state summaries leaked secret: auth=%+v q=%+v", ev.PendingAuthSummary, ev.PendingQuestionSummary)
	}
	wantQHash := computeQuestionHash(convID, &AgyPendingQuestion{Seq: 7, Questions: qs})
	if ev.PendingQuestionSummary.QuestionHash != wantQHash || ev.PendingQuestionSummary.Count != 1 {
		t.Fatalf("unexpected pending_question_summary: %+v wantHash=%s", ev.PendingQuestionSummary, wantQHash)
	}

	// Switch to askpass -> voice_approvable MUST flip to false and sig MUST change.
	vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt {
		return &PendingAuthPrompt{PromptID: "ap_focus_2", WTPID: wtPID, Kind: "askpass", Title: "Password"}
	}
	ev2, sig2 := vc.buildFocusStateEvent(36860)
	if ev2 == nil || ev2.PendingAuthSummary == nil || ev2.PendingAuthSummary.VoiceApprovable || sig2 == sig1 {
		t.Fatalf("expected voice_approvable=false and updated sig for askpass, got ev=%+v sig1=%q sig2=%q", ev2, sig1, sig2)
	}

	// Verify tool count = 13 and single-turn mutual exclusion between approve_session_auth and save_to_input_draft.
	defs := voiceConciergeToolDefs()
	if len(defs) != 13 {
		t.Fatalf("expected 13 orthogonal tools, got %d", len(defs))
	}
	st := &voiceTurnActionState{authsUsed: 1}
	outMutex, _, _, _, _, _ := vc.executeToolWithTurnState(context.Background(), "vs_m", "save_to_input_draft", `{"wt_pid":36860,"text":"hi"}`, st)
	if !strings.Contains(outMutex, "单轮至多允许 1 个写/确认动作") {
		t.Fatalf("expected single-turn mutual exclusion error, got %s", outMutex)
	}
}

// 15. Regression tests for review P1-3/P1-4/P1-5 + P2-2/P2-3/P2-5 boundary hardening.
func TestVoiceWave2_15_ReviewFixesAndEdgeCases(t *testing.T) {
	// P1-5: standalone "把" and negated revise phrases must NOT authorize revise overwrite.
	if hasExplicitVoiceDraftReviseIntent("把刚才的排查结果记进草稿") {
		t.Fatalf("standalone '把' must NOT trigger revise intent")
	}
	if hasExplicitVoiceDraftReviseIntent("不要改原草稿，直接记在后面") || hasExplicitVoiceDraftReviseIntent("别删原来的内容") {
		t.Fatalf("negated revise phrase must NOT trigger revise intent")
	}
	if !hasExplicitVoiceDraftReviseIntent("把验收改成跑 race 单测") {
		t.Fatalf("explicit revise intent should pass")
	}

	// P2-2: multi-space & Chinese high-risk auth text detection.
	if !isHighRiskAuthText("允许执行 rm   -rf ./dist") || !isHighRiskAuthText("确认格式化磁盘？") {
		t.Fatalf("expected normalized multi-space rm -rf and Chinese high-risk keyword detection")
	}

	// P2-3: polite lead-in confirm allowed; negated confirm still rejected.
	if !isVoiceAuthApproveConfirm("好的，确认批准") || !isVoiceAuthApproveConfirm("嗯，可以") {
		t.Fatalf("expected polite lead-in affirmative confirmation to pass")
	}
	if isVoiceAuthApproveConfirm("好的，不要批准") || isVoiceAuthApproveConfirm("嗯，取消吧") {
		t.Fatalf("negated confirmation with polite lead-in MUST be rejected")
	}

	// P1-3 & P1-4: empty prompt_id Fail-Closed + public web gateway flips voice_approvable=false in focus_state & inspect.
	_, vc, mux := newWave2TestManager(t, VoiceConfig{Enabled: true})
	convID := "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 36860, ConversationID: convID, RunState: "needs_review"}}
	}
	vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt {
		return &PendingAuthPrompt{
			PromptID: "ap_p13",
			WTPID:    wtPID,
			Kind:     "tui_confirm",
			Title:    "信任目录 iflyterm？",
			Options:  []PendingAuthOption{{Key: "trust", Label: "信任"}, {Key: "exit", Label: "退出"}},
		}
	}
	ctxLocal := withVoiceTurnMeta(context.Background(), 36860, "退出")
	outEmptyID, countedEmpty := vc.executeApproveSessionAuth(ctxLocal, "vs_p13", voiceApproveSessionAuthArgs{
		WTPID:     36860,
		PromptID:  "",
		OptionKey: "exit",
	})
	if countedEmpty || !strings.Contains(outEmptyID, `"invalid_prompt_id"`) {
		t.Fatalf("empty prompt_id MUST fail closed with invalid_prompt_id, got counted=%v out=%s", countedEmpty, outEmptyID)
	}
	evWeb, _ := vc.buildFocusStateEventForContext(36860, true)
	if evWeb == nil || evWeb.PendingAuthSummary == nil || evWeb.PendingAuthSummary.VoiceApprovable {
		t.Fatalf("public web focus_state MUST set voice_approvable=false, got %+v", evWeb)
	}
	ctxWeb := withVoicePublicWebGateway(ctxLocal, true)
	inspOut := vc.toolInspectSessionState(ctxWeb, "vs_p13", voiceInspectSessionStateArgs{WTPID: 36860, Sections: []string{"activity"}})
	if !strings.Contains(inspOut, `"voice_approvable":false`) {
		t.Fatalf("public web inspect_session_state MUST set voice_approvable=false, got %s", inspOut)
	}

	// P2-5a: answer_session_question custom_text triggers need_voice_confirm and rejects /clear.
	qs := []AgyQuestion{{Question: "补充说明？", Options: []string{"选项A", "选项B"}}}
	vc.getTranscriptFn = func(cid string) (cachedTranscript, error) {
		return cachedTranscript{items: []AgyChatItem{{Seq: 9, Role: "tool", Status: "running", Questions: qs}}}, nil
	}
	qHash := computeQuestionHash(convID, &AgyPendingQuestion{Seq: 9, Questions: qs})
	outReset, _ := vc.executeAnswerSessionQuestion(ctxLocal, "vs_p13", voiceAnswerSessionQuestionArgs{
		WTPID:        36860,
		QuestionHash: qHash,
		Answers:      []voiceAnswerQuestionItemArg{{QuestionIndex: 0, CustomText: "/clear"}},
	})
	if !strings.Contains(outReset, `"forbidden_command"`) {
		t.Fatalf("expected forbidden_command for /clear custom_text, got %s", outReset)
	}
	outCustom, countedCustom := vc.executeAnswerSessionQuestion(ctxLocal, "vs_p13", voiceAnswerSessionQuestionArgs{
		WTPID:        36860,
		QuestionHash: qHash,
		Answers:      []voiceAnswerQuestionItemArg{{QuestionIndex: 0, CustomText: "优先保证兼容性"}},
	})
	if !countedCustom || !strings.Contains(outCustom, `"need_voice_confirm"`) {
		t.Fatalf("expected need_voice_confirm for custom_text, got counted=%v out=%s", countedCustom, outCustom)
	}

	// P2-5b: /api/voice/polish input_too_long (raw_text > 2000 runes & current_draft > 8KB).
	longRaw := strings.Repeat("测", 2001)
	rawBody, _ := json.Marshal(map[string]any{"raw_text": longRaw})
	rrLong := httptest.NewRecorder()
	mux.ServeHTTP(rrLong, httptest.NewRequest(http.MethodPost, "/api/voice/polish", bytes.NewReader(rawBody)))
	if rrLong.Code != http.StatusBadRequest || !strings.Contains(rrLong.Body.String(), `"input_too_long"`) {
		t.Fatalf("expected 400 input_too_long for >2000 runes, got %d: %s", rrLong.Code, rrLong.Body.String())
	}
	longDraftBody, _ := json.Marshal(map[string]any{"raw_text": "修改", "style": "revise", "current_draft": strings.Repeat("a", 8193)})
	rrDraftLong := httptest.NewRecorder()
	mux.ServeHTTP(rrDraftLong, httptest.NewRequest(http.MethodPost, "/api/voice/polish", bytes.NewReader(longDraftBody)))
	if rrDraftLong.Code != http.StatusBadRequest || !strings.Contains(rrDraftLong.Body.String(), `"input_too_long"`) {
		t.Fatalf("expected 400 input_too_long for >8KB draft, got %d: %s", rrDraftLong.Code, rrDraftLong.Body.String())
	}

	// P2-5c: /api/voice/stt magic bytes for OGG/WebM/M4A/MP3 + timeout 504 + rate limit 20/min.
	for name, sample := range map[string][]byte{
		"ogg":  []byte("OggS\x00\x02\x00\x00"),
		"webm": {0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42},
		"m4a":  []byte("\x00\x00\x00\x18ftypM4A "),
		"mp3":  []byte("ID3\x03\x00\x00\x00"),
	} {
		if _, ok := detectVoiceSTTAudioFormat(sample); !ok {
			t.Fatalf("expected valid magic detection for %s", name)
		}
	}
	var sttDelay atomic.Int64
	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d := time.Duration(sttDelay.Load()); d > 0 {
			select {
			case <-time.After(d):
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"text": "ok"})
	}))
	defer sttSrv.Close()
	_, vcSTT, muxSTT := newWave2TestManager(t, VoiceConfig{
		Enabled:    true,
		STTMode:    "openai_compatible",
		STTAPIBase: sttSrv.URL,
	})
	sttDelay.Store(int64(200 * time.Millisecond))
	vcSTT.sttTimeout = 50 * time.Millisecond
	wav := append([]byte("RIFF\x24\x00\x00\x00WAVEfmt "), make([]byte, 16)...)
	bTO, ctTO := makeWave2MultipartAudio(t, wav, "zh", "")
	reqTO := httptest.NewRequest(http.MethodPost, "/api/voice/stt", bTO)
	reqTO.Header.Set("Content-Type", ctTO)
	rrTO := httptest.NewRecorder()
	muxSTT.ServeHTTP(rrTO, reqTO)
	if rrTO.Code != http.StatusGatewayTimeout || !strings.Contains(rrTO.Body.String(), `"upstream_timeout"`) {
		t.Fatalf("expected 504 upstream_timeout on STT, got %d: %s", rrTO.Code, rrTO.Body.String())
	}
	sttDelay.Store(0)
	vcSTT.sttTimeout = voiceSTTTimeout
	// 1 call already consumed in rate limiter above; next 19 succeed, 21st hits 429 rate_limited.
	for i := 0; i < 19; i++ {
		b, ct := makeWave2MultipartAudio(t, wav, "zh", "")
		rq := httptest.NewRequest(http.MethodPost, "/api/voice/stt", b)
		rq.Header.Set("Content-Type", ct)
		rr := httptest.NewRecorder()
		muxSTT.ServeHTTP(rr, rq)
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200 on STT req %d/20, got %d: %s", i+2, rr.Code, rr.Body.String())
		}
	}
	b429, ct429 := makeWave2MultipartAudio(t, wav, "zh", "")
	rq429 := httptest.NewRequest(http.MethodPost, "/api/voice/stt", b429)
	rq429.Header.Set("Content-Type", ct429)
	rr429 := httptest.NewRecorder()
	muxSTT.ServeHTTP(rr429, rq429)
	if rr429.Code != http.StatusTooManyRequests || !strings.Contains(rr429.Body.String(), `"rate_limited"`) {
		t.Fatalf("expected 429 rate_limited on 21st STT req, got %d: %s", rr429.Code, rr429.Body.String())
	}

	// REQ-3e11-413-FIX P1-2: updateConfig without STT fields must preserve existing STT settings.
	vcSTT.updateConfig(VoiceConfig{
		Enabled: true,
		Mode:    "auto",
		APIBase: "https://api.deepseek.com/v1",
		Model:   "deepseek-chat",
		APIKey:  "sk-new-llm-key",
	})
	afterCfg := vcSTT.currentConfig()
	if afterCfg.STTMode != "openai_compatible" || afterCfg.STTAPIBase != sttSrv.URL {
		t.Fatalf("updateConfig MUST preserve existing STT fields when omitted, got %+v", afterCfg)
	}

	// REQ-3e11-413-FIX P2-1: isHighRiskQuestionText normalizes multiple whitespace.
	if !isHighRiskQuestionText("确认执行 rm   -rf ./dist 吗？") {
		t.Fatalf("expected isHighRiskQuestionText to catch multi-space rm -rf")
	}

	// REQ-3e11-413-FIX P1-1: Stage 2 atomic consumption prevents concurrent double-tap re-entry into PTY.
	var doubleTapCalls int32
	enterSubmit := make(chan struct{})
	releaseSubmit := make(chan struct{})
	vc.authSubmitFn = func(promptID string, wtPID uint32, optionKey string) (int, error) {
		if atomic.AddInt32(&doubleTapCalls, 1) == 1 {
			close(enterSubmit)
			<-releaseSubmit
		}
		return 200, nil
	}
	ctxAuth1 := withVoiceTurnMeta(context.Background(), 36860, "允许")
	outS1, _ := vc.executeApproveSessionAuth(ctxAuth1, "vs_atomic", voiceApproveSessionAuthArgs{
		WTPID: 36860, PromptID: "ap_p13", OptionKey: "trust",
	})
	if !strings.Contains(outS1, `"need_voice_confirm"`) {
		t.Fatalf("expected Stage 1 need_voice_confirm, got %s", outS1)
	}
	ctxAuth2 := withVoiceTurnMeta(context.Background(), 36860, "确认")
	var wg sync.WaitGroup
	wg.Add(1)
	var outFirst string
	go func() {
		defer wg.Done()
		outFirst, _ = vc.executeApproveSessionAuth(ctxAuth2, "vs_atomic", voiceApproveSessionAuthArgs{
			WTPID: 36860, PromptID: "ap_p13", OptionKey: "trust",
		})
	}()
	<-enterSubmit
	// Second concurrent Stage 2 tap while first is in-flight MUST NOT double-submit!
	outSecond, _ := vc.executeApproveSessionAuth(ctxAuth2, "vs_atomic", voiceApproveSessionAuthArgs{
		WTPID: 36860, PromptID: "ap_p13", OptionKey: "trust",
	})
	close(releaseSubmit)
	wg.Wait()
	if !strings.Contains(outFirst, `"status":"approved"`) || !strings.Contains(outSecond, `"need_voice_confirm"`) || atomic.LoadInt32(&doubleTapCalls) != 1 {
		t.Fatalf("atomic Stage 2 consumption failed: first=%s second=%s calls=%d", outFirst, outSecond, atomic.LoadInt32(&doubleTapCalls))
	}
}

// 16. W2-P1-1 regression: approve_session_auth & answer_session_question deterministic receipt fast-path
// MUST emit "等一下，" correction even when the upstream LLM streamed premature confirmation text
// (emittedAnyDelta == true) before invoking the tool.
func TestVoiceWave2_16_DeterministicReceiptsOnPrematureDelta(t *testing.T) {
	type tcSpec struct {
		name           string
		toolName       string
		toolArgs       string
		setup          func(vc *voiceConciergeManager)
		isPublicWeb    bool
		wantSubstring  string
		prematureDelta string
	}

	convID := "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"
	qs := []AgyQuestion{{
		Question: "是否删除旧数据并强推？",
		Options:  []string{"确认删除并强推", "取消"},
	}}
	qHash := computeQuestionHash(convID, &AgyPendingQuestion{Seq: 50, Questions: qs})

	cases := []tcSpec{
		{
			name:           "auth_need_voice_confirm",
			toolName:       "approve_session_auth",
			toolArgs:       `{"wt_pid":36860,"prompt_id":"ap_1","option_key":"trust"}`,
			prematureDelta: "好的，已经帮你批准了。",
			wantSubstring:  "等一下，",
			setup: func(vc *voiceConciergeManager) {
				vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt {
					return &PendingAuthPrompt{
						PromptID: "ap_1", WTPID: wtPID, Kind: "tui_confirm", Title: "信任目录 iflyterm？",
						Options: []PendingAuthOption{{Key: "trust", Label: "信任此目录"}},
					}
				}
			},
		},
		{
			name:           "auth_blocked_high_risk",
			toolName:       "approve_session_auth",
			toolArgs:       `{"wt_pid":36860,"prompt_id":"ap_hr","option_key":"trust"}`,
			prematureDelta: "好的，马上批准。",
			wantSubstring:  "等一下，该弹窗涉及高危操作",
			setup: func(vc *voiceConciergeManager) {
				vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt {
					return &PendingAuthPrompt{
						PromptID: "ap_hr", WTPID: wtPID, Kind: "tui_confirm", Title: "执行 rm -rf ./dist？",
						Options: []PendingAuthOption{{Key: "trust", Label: "允许"}},
					}
				}
			},
		},
		{
			name:           "auth_blocked_context",
			toolName:       "approve_session_auth",
			toolArgs:       `{"wt_pid":36860,"prompt_id":"ap_ctx","option_key":"trust"}`,
			prematureDelta: "没问题，帮你点允许。",
			isPublicWeb:    true,
			wantSubstring:  "等一下，安全策略禁止在临时公网 Web 会话中通过语音审批权限",
			setup: func(vc *voiceConciergeManager) {
				vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt {
					return &PendingAuthPrompt{
						PromptID: "ap_ctx", WTPID: wtPID, Kind: "tui_confirm", Title: "信任目录？",
						Options: []PendingAuthOption{{Key: "trust", Label: "信任"}},
					}
				}
			},
		},
		{
			name:           "auth_prompt_changed",
			toolName:       "approve_session_auth",
			toolArgs:       `{"wt_pid":36860,"prompt_id":"ap_old","option_key":"trust"}`,
			prematureDelta: "好的，已批准。",
			wantSubstring:  "等一下，权限确认弹窗刚才已经发生变化",
			setup: func(vc *voiceConciergeManager) {
				vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt {
					return &PendingAuthPrompt{
						PromptID: "ap_new", WTPID: wtPID, Kind: "tui_confirm", Title: "新弹窗",
						Options: []PendingAuthOption{{Key: "trust", Label: "信任"}},
					}
				}
			},
		},
		{
			name:           "question_need_voice_confirm",
			toolName:       "answer_session_question",
			toolArgs:       fmt.Sprintf(`{"wt_pid":36860,"question_hash":%q,"answers":[{"question_index":0,"selected_options":["1"]}]}`, qHash),
			prematureDelta: "好的，已经帮你选好了。",
			wantSubstring:  "等一下，这个回答涉及高危内容或自定义文本",
			setup: func(vc *voiceConciergeManager) {
				vc.getTranscriptFn = func(cid string) (cachedTranscript, error) {
					return cachedTranscript{items: []AgyChatItem{{Seq: 50, Role: "tool", Status: "running", Questions: qs}}}, nil
				}
			},
		},
		{
			name:           "question_expired",
			toolName:       "answer_session_question",
			toolArgs:       `{"wt_pid":36860,"question_hash":"deadbeef00000000","answers":[{"question_index":0,"selected_options":["1"]}]}`,
			prematureDelta: "好的，已提交回答。",
			wantSubstring:  "等一下，刚才那个待回答的问题已经变化或过期了",
			setup: func(vc *voiceConciergeManager) {
				vc.getTranscriptFn = func(cid string) (cachedTranscript, error) {
					return cachedTranscript{items: []AgyChatItem{{Seq: 50, Role: "tool", Status: "running", Questions: qs}}}, nil
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var upstreamCalls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upstreamCalls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				flusher, _ := w.(http.Flusher)
				chunk1, _ := json.Marshal(map[string]any{
					"choices": []map[string]any{{
						"delta": map[string]any{"content": tc.prematureDelta},
					}},
				})
				chunk2, _ := json.Marshal(map[string]any{
					"choices": []map[string]any{{
						"delta": map[string]any{
							"tool_calls": []map[string]any{{
								"index": 0,
								"id":    "call_1",
								"type":  "function",
								"function": map[string]any{
									"name":      tc.toolName,
									"arguments": tc.toolArgs,
								},
							}},
						},
					}},
				})
				fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", chunk1, chunk2)
				if flusher != nil {
					flusher.Flush()
				}
			}))
			defer up.Close()

			_, vc, mux := newWave2TestManager(t, VoiceConfig{
				Enabled:          true,
				Mode:             "external",
				ExternalOverride: true,
				APIBase:          up.URL,
				APIBaseHost:      "local-gateway",
				Model:            "deepseek-chat",
				APIFormat:        "openai",
				APIKey:           "sk-test-receipt-key",
			})
			vc.listTabsFn = func() []AgyTabSummary {
				return []AgyTabSummary{{WTPID: 36860, ConversationID: convID, Alias: "老A", RunState: "needs_review"}}
			}
			if tc.setup != nil {
				tc.setup(vc)
			}

			bodyBytes, _ := json.Marshal(map[string]any{
				"voice_session_id": "vs_" + tc.name,
				"focus_wt_pid":     36860,
				"text":             "帮我处理一下",
			})
			req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", bytes.NewReader(bodyBytes))
			req.Header.Set("Content-Type", "application/json")
			if tc.isPublicWeb {
				req = req.WithContext(context.WithValue(req.Context(), relayDeviceCtxKey, RelayAuthContext{
					Transport:    RelayTransportWeb,
					WebSessionID: "web-sess-1",
					GatewayFP:    "gw-fp-1",
				}))
			}
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("expected 200 SSE, got %d: %s", rr.Code, rr.Body.String())
			}
			rawSSE := rr.Body.String()
			if !strings.Contains(rawSSE, tc.wantSubstring) {
				t.Fatalf("expected deterministic correction %q in SSE output, got:\n%s", tc.wantSubstring, rawSSE)
			}
			if gotCalls := upstreamCalls.Load(); gotCalls != 1 {
				t.Fatalf("fast-path MUST NOT burn a second LLM round-trip, got %d upstream calls", gotCalls)
			}
		})
	}
}

// 17. W2-P1-2 regression: external config API & CLI voice setup preserve existing STT* in voice.json;
// reset-auto deletes voice.json AND clears stale in-memory STT* (while preserving env-injected STT*).
func TestVoiceWave2_17_ExternalPreservesSTTAndResetAutoClearsRAM(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "voice.json")
	seed := voiceFileConfig{
		Mode:       "external",
		APIBase:    "https://api.deepseek.com/v1",
		Model:      "deepseek-chat",
		APIKey:     "sk-old-llm-key",
		APIFormat:  "openai",
		STTMode:    "openai_compatible",
		STTAPIBase: "https://stt.example.com/v1",
		STTModel:   "whisper-1",
		STTAPIKey:  "sk-stt-secret-key",
	}
	if err := saveVoiceConfigFile(cfgPath, seed); err != nil {
		t.Fatalf("seed voice.json: %v", err)
	}

	_, vc, mux := newWave2TestManager(t, VoiceConfig{
		Enabled:          true,
		Mode:             "external",
		ExternalOverride: true,
		APIBase:          seed.APIBase,
		Model:            seed.Model,
		APIKey:           seed.APIKey,
		APIFormat:        "openai",
		STTMode:          seed.STTMode,
		STTAPIBase:       seed.STTAPIBase,
		STTModel:         seed.STTModel,
		STTAPIKey:        seed.STTAPIKey,
	})
	vc.SetConfigPath(cfgPath)

	// 17a. POST /api/voice/config/external updates LLM while preserving all STT* on disk AND in RAM.
	extBody := `{"api_base":"https://api.deepseek.com/v1","model":"deepseek-reasoner","api_format":"openai"}`
	rrExt := httptest.NewRecorder()
	mux.ServeHTTP(rrExt, httptest.NewRequest(http.MethodPost, "/api/voice/config/external", strings.NewReader(extBody)))
	if rrExt.Code != http.StatusOK {
		t.Fatalf("POST /api/voice/config/external failed: %d %s", rrExt.Code, rrExt.Body.String())
	}
	diskAfterExt, ok := readVoiceFileConfigBestEffort(cfgPath)
	if !ok || diskAfterExt.Model != "deepseek-reasoner" ||
		diskAfterExt.STTMode != "openai_compatible" ||
		diskAfterExt.STTAPIBase != "https://stt.example.com/v1" ||
		diskAfterExt.STTModel != "whisper-1" ||
		diskAfterExt.STTAPIKey != "sk-stt-secret-key" {
		t.Fatalf("POST /api/voice/config/external wiped STT* on disk: %+v", diskAfterExt)
	}
	ramAfterExt := vc.currentConfig()
	if ramAfterExt.STTMode != "openai_compatible" || ramAfterExt.STTAPIKey != "sk-stt-secret-key" {
		t.Fatalf("POST /api/voice/config/external wiped STT* in RAM: %+v", ramAfterExt)
	}

	// 17b. CLI `voice setup` also preserves existing STT* in voice.json.
	var cliOut, cliErr bytes.Buffer
	code := runVoiceSetupCLIWithIO(
		[]string{"--config", cfgPath, "--api-base", "https://api.deepseek.com/v1", "--model", "deepseek-v3"},
		strings.NewReader(""), &cliOut, &cliErr, false,
	)
	if code != 0 {
		t.Fatalf("voice setup CLI failed code=%d err=%s", code, cliErr.String())
	}
	diskAfterCLI, ok := readVoiceFileConfigBestEffort(cfgPath)
	if !ok || diskAfterCLI.Model != "deepseek-v3" ||
		diskAfterCLI.STTMode != "openai_compatible" ||
		diskAfterCLI.STTAPIKey != "sk-stt-secret-key" {
		t.Fatalf("CLI voice setup wiped STT* on disk: %+v", diskAfterCLI)
	}

	// 17c. POST /api/voice/config/reset-auto removes voice.json AND clears stale in-memory STT* (no split-brain).
	t.Setenv("IFLYTERM_VOICE_STT_MODE", "")
	t.Setenv("IFLYTERM_VOICE_STT_API_BASE", "")
	t.Setenv("IFLYTERM_VOICE_STT_MODEL", "")
	t.Setenv("IFLYTERM_VOICE_STT_API_KEY", "")
	rrReset := httptest.NewRecorder()
	mux.ServeHTTP(rrReset, httptest.NewRequest(http.MethodPost, "/api/voice/config/reset-auto", nil))
	if rrReset.Code != http.StatusOK {
		t.Fatalf("POST /api/voice/config/reset-auto failed: %d %s", rrReset.Code, rrReset.Body.String())
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("expected voice.json to be deleted after reset-auto")
	}
	ramAfterReset := vc.currentConfig()
	if ramAfterReset.STTMode != "" || ramAfterReset.STTAPIBase != "" || ramAfterReset.STTModel != "" || ramAfterReset.STTAPIKey != "" {
		t.Fatalf("SPLIT-BRAIN: reset-auto left stale STT* in memory after deleting voice.json: %+v", ramAfterReset)
	}

	// 17d. When STT* is injected via env vars, reset-auto reloads and retains env-injected STT*.
	t.Setenv("IFLYTERM_VOICE_STT_MODE", "openai_compatible")
	t.Setenv("IFLYTERM_VOICE_STT_API_BASE", "https://env-stt.example.com/v1")
	t.Setenv("IFLYTERM_VOICE_STT_MODEL", "whisper-large")
	rrResetEnv := httptest.NewRecorder()
	mux.ServeHTTP(rrResetEnv, httptest.NewRequest(http.MethodPost, "/api/voice/config/reset-auto", nil))
	if rrResetEnv.Code != http.StatusOK {
		t.Fatalf("POST /api/voice/config/reset-auto (env) failed: %d %s", rrResetEnv.Code, rrResetEnv.Body.String())
	}
	ramEnv := vc.currentConfig()
	if ramEnv.STTMode != "openai_compatible" || ramEnv.STTAPIBase != "https://env-stt.example.com/v1" || ramEnv.STTModel != "whisper-large" {
		t.Fatalf("expected env-injected STT* to survive reset-auto, got %+v", ramEnv)
	}
}

// 18. W2-P2 regression: exact 5MiB audio + multipart boundary headroom passes /api/voice/stt,
// answer_session_question calls recordTabInput, and isVoiceAuthApproveConfirm accepts short object phrases.
func TestVoiceWave2_18_P2MultipartHeadroomTabInputAndConfirmPhrases(t *testing.T) {
	// 18a. Exact 5MiB WAV audio + multipart headers MUST succeed (not rejected by raw 5MiB body cap).
	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"text": "正好五兆音频通过"})
	}))
	defer sttSrv.Close()

	mgr, vc, mux := newWave2TestManager(t, VoiceConfig{
		Enabled:    true,
		STTMode:    "openai_compatible",
		STTAPIBase: sttSrv.URL,
	})
	exact5MiB := make([]byte, voiceSTTMaxBodyBytes)
	copy(exact5MiB, []byte("RIFF\x24\x00\x00\x00WAVEfmt "))
	buf5M, ct5M := makeWave2MultipartAudio(t, exact5MiB, "zh", "36860")
	if buf5M.Len() <= voiceSTTMaxBodyBytes {
		t.Fatalf("expected multipart body (%d) > 5MiB", buf5M.Len())
	}
	req5M := httptest.NewRequest(http.MethodPost, "/api/voice/stt", buf5M)
	req5M.Header.Set("Content-Type", ct5M)
	rr5M := httptest.NewRecorder()
	mux.ServeHTTP(rr5M, req5M)
	if rr5M.Code != http.StatusOK {
		t.Fatalf("expected 200 for exact 5MiB audio + multipart headers, got %d: %s", rr5M.Code, rr5M.Body.String())
	}

	// 18b. answer_session_question calls mgr.recordTabInput(wtPID).
	convID := "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"
	qs := []AgyQuestion{{Question: "选哪个？", Options: []string{"A", "B"}}}
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 36860, ConversationID: convID, Alias: "老A"}}
	}
	vc.getTranscriptFn = func(cid string) (cachedTranscript, error) {
		return cachedTranscript{items: []AgyChatItem{{Seq: 61, Role: "tool", Status: "running", Questions: qs}}}, nil
	}
	vc.answerQuestionFn = func(ctx context.Context, cid string, wtPID uint32, q []AgyQuestion, a []agyAnswerItem) error {
		return nil
	}
	qHash := computeQuestionHash(convID, &AgyPendingQuestion{Seq: 61, Questions: qs})
	outAns, counted := vc.executeAnswerSessionQuestion(withVoiceTurnMeta(context.Background(), 36860, "选第一项"), "vs_p2", voiceAnswerSessionQuestionArgs{
		WTPID: 36860, QuestionHash: qHash, Answers: []voiceAnswerQuestionItemArg{{QuestionIndex: 0, SelectedOptions: []string{"1"}}},
	})
	if !counted || !strings.Contains(outAns, `"status":"answered"`) {
		t.Fatalf("expected answered, got counted=%v out=%s", counted, outAns)
	}
	mgr.mu.Lock()
	recorded := !mgr.lastInputAt[36860].IsZero()
	mgr.mu.Unlock()
	if !recorded {
		t.Fatalf("expected executeAnswerSessionQuestion to call mgr.recordTabInput(36860)")
	}

	// 18c. isVoiceAuthApproveConfirm mildly accepts short affirmative phrases with concise objects while rejecting negations/questions.
	for _, yes := range []string{"确认允许", "好，批准吧", "确认允许这个", "好的，批准这个操作吧", "确认信任此目录", "同意这个方案"} {
		if !isVoiceAuthApproveConfirm(yes) {
			t.Fatalf("expected %q to pass isVoiceAuthApproveConfirm", yes)
		}
	}
	for _, no := range []string{"好的，不要批准这个", "批准这个操作吗？", "允许一下但是先等等", "嗯，我看看再说", "嗯，今天天气不错"} {
		if isVoiceAuthApproveConfirm(no) {
			t.Fatalf("SECURITY VIOLATION: %q MUST NOT pass isVoiceAuthApproveConfirm", no)
		}
	}
}

// 19. W2-P1-HANGUP regression: when approve_session_auth / answer_session_question returns a
// critical receipt in the SAME tool step as end_voice_call, the hangup branch MUST emit the
// deterministic correction receipt AND cancel hangup whenever status == need_voice_confirm.
func TestVoiceWave2_19_HangupWithCriticalReceiptCancelsOrEmits(t *testing.T) {
	convID := "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"
	qs := []AgyQuestion{{
		Question: "是否删除旧数据并强推？",
		Options:  []string{"确认删除并强推", "取消"},
	}}
	qHash := computeQuestionHash(convID, &AgyPendingQuestion{Seq: 70, Questions: qs})

	cases := []struct {
		name           string
		toolName       string
		toolArgs       string
		prematureDelta string
		setup          func(vc *voiceConciergeManager)
		wantSubstr     string
		wantHangup     bool
	}{
		{
			name:           "auth_need_voice_confirm_cancels_hangup",
			toolName:       "approve_session_auth",
			toolArgs:       `{"wt_pid":36860,"prompt_id":"ap_h1","option_key":"trust"}`,
			prematureDelta: "好的，已经帮你批准了，先挂了。",
			wantSubstr:     "等一下，该权限操作需要你二次口头确认",
			wantHangup:     false,
			setup: func(vc *voiceConciergeManager) {
				vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt {
					return &PendingAuthPrompt{
						PromptID: "ap_h1", WTPID: wtPID, Kind: "tui_confirm", Title: "信任目录 iflyterm？",
						Options: []PendingAuthOption{{Key: "trust", Label: "信任此目录"}},
					}
				}
			},
		},
		{
			name:           "auth_blocked_high_risk_emits_before_hangup",
			toolName:       "approve_session_auth",
			toolArgs:       `{"wt_pid":36860,"prompt_id":"ap_h2","option_key":"trust"}`,
			prematureDelta: "好的，批准了，拜拜。",
			wantSubstr:     "等一下，该弹窗涉及高危操作",
			wantHangup:     true,
			setup: func(vc *voiceConciergeManager) {
				vc.authPromptGetFn = func(wtPID uint32) *PendingAuthPrompt {
					return &PendingAuthPrompt{
						PromptID: "ap_h2", WTPID: wtPID, Kind: "tui_confirm", Title: "执行 rm -rf ./build？",
						Options: []PendingAuthOption{{Key: "trust", Label: "允许"}},
					}
				}
			},
		},
		{
			name:           "question_need_voice_confirm_cancels_hangup",
			toolName:       "answer_session_question",
			toolArgs:       fmt.Sprintf(`{"wt_pid":36860,"question_hash":%q,"answers":[{"question_index":0,"selected_options":["1"]}]}`, qHash),
			prematureDelta: "好的，已经选好了，再见。",
			wantSubstr:     "等一下，这个回答涉及高危内容或自定义文本",
			wantHangup:     false,
			setup: func(vc *voiceConciergeManager) {
				vc.getTranscriptFn = func(cid string) (cachedTranscript, error) {
					return cachedTranscript{items: []AgyChatItem{{Seq: 70, Role: "tool", Status: "running", Questions: qs}}}, nil
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				flusher, _ := w.(http.Flusher)
				c1, _ := json.Marshal(map[string]any{
					"choices": []map[string]any{{"delta": map[string]any{"content": tc.prematureDelta}}},
				})
				c2, _ := json.Marshal(map[string]any{
					"choices": []map[string]any{{
						"delta": map[string]any{
							"tool_calls": []map[string]any{
								{
									"index": 0, "id": "call_act", "type": "function",
									"function": map[string]any{"name": tc.toolName, "arguments": tc.toolArgs},
								},
								{
									"index": 1, "id": "call_bye", "type": "function",
									"function": map[string]any{"name": "end_voice_call", "arguments": `{"farewell":"好的，有需要随时叫我。"}`},
								},
							},
						},
					}},
				})
				fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", c1, c2)
				if flusher != nil {
					flusher.Flush()
				}
			}))
			defer up.Close()

			_, vc, mux := newWave2TestManager(t, VoiceConfig{
				Enabled:          true,
				Mode:             "external",
				ExternalOverride: true,
				APIBase:          up.URL,
				APIBaseHost:      "local-gateway",
				Model:            "deepseek-chat",
				APIFormat:        "openai",
				APIKey:           "sk-test-hangup-key",
			})
			vc.listTabsFn = func() []AgyTabSummary {
				return []AgyTabSummary{{WTPID: 36860, ConversationID: convID, Alias: "老A", RunState: "needs_review"}}
			}
			if tc.setup != nil {
				tc.setup(vc)
			}

			bodyBytes, _ := json.Marshal(map[string]any{
				"voice_session_id": "vs_" + tc.name,
				"focus_wt_pid":     36860,
				"text":             "帮我处理完就挂断吧",
			})
			req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", bytes.NewReader(bodyBytes))
			req.Header.Set("Content-Type", "application/json")
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("expected 200 SSE, got %d: %s", rr.Code, rr.Body.String())
			}
			rawSSE := rr.Body.String()
			if !strings.Contains(rawSSE, tc.wantSubstr) {
				t.Fatalf("expected critical receipt %q in SSE stream, got:\n%s", tc.wantSubstr, rawSSE)
			}
			hasHangup := strings.Contains(rawSSE, "event: hangup")
			if hasHangup != tc.wantHangup {
				t.Fatalf("hangup mismatch: got hasHangup=%v, want %v; SSE:\n%s", hasHangup, tc.wantHangup, rawSSE)
			}
		})
	}
}

// 15. Polish RAM-only cache helpers must return immediately without blocking on disk/tab scans
// and produce compact scrubbed metadata without bloated other_sessions.
func TestVoiceWave2_15_PolishLeanCacheNoBlockingScan(t *testing.T) {
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, nil, nil)
	// Cold miss returns immediately without panic or blocking.
	if _, ok := vc.findTabByPIDCachedOnly(31552); ok {
		t.Fatalf("expected cold miss for findTabByPIDCachedOnly")
	}
	coldHW := vc.getHotwordsCachedOnly(31552, 20)
	if len(coldHW) == 0 {
		t.Fatalf("expected cold getHotwordsCachedOnly to fall back to default dev hotwords")
	}

	// Populate warm (even stale) tabsCache directly and verify 0ms lean context extraction + scrubbing.
	vc.tabsCacheMu.Lock()
	vc.tabsCache = []AgyTabSummary{{
		WTPID:          31552,
		ConversationID: "11111111-1111-1111-1111-111111111111",
		Alias:          "小助手",
		Provider:       "agy",
		Title:          "修复 polish 超时 sk-secret1234567890abcdef123456",
		Cwd:            filepath.Join(t.TempDir(), "iflyterm"),
		Role:           &SessionRoleSummary{Name: "全栈研发"},
	}}
	vc.tabsCacheAt = time.Now().Add(-2 * time.Minute) // stale on purpose
	vc.tabsCacheMu.Unlock()

	snap, prov := vc.buildLeanPolishContextJSON(31552)
	if prov != "agy" {
		t.Fatalf("expected provider=agy, got %q", prov)
	}
	if len(snap) == 0 || len(snap) > 512 {
		t.Fatalf("expected compact lean context (<=512B), got %dB: %s", len(snap), snap)
	}
	if !strings.Contains(snap, "小助手") || !strings.Contains(snap, "iflyterm") || !strings.Contains(snap, "全栈研发") {
		t.Fatalf("expected alias/project_dir/role in lean context, got: %s", snap)
	}
	if strings.Contains(snap, "sk-secret1234567890abcdef123456") || strings.Contains(snap, "other_sessions") {
		t.Fatalf("lean context leaked secret or bloated other_sessions: %s", snap)
	}

	// Verify timeout hierarchy invariant: transport ResponseHeaderTimeout must cover voicePolishTimeout.
	if voiceResponseHeaderTimeout < voicePolishTimeout {
		t.Fatalf("voiceResponseHeaderTimeout (%v) must be >= voicePolishTimeout (%v)", voiceResponseHeaderTimeout, voicePolishTimeout)
	}
	// Verify scoreFastLightModel down-ranks thinking/pro/gpt-5 models below fast flash models.
	if scoreFastLightModel("gemini-2.5-flash") <= scoreFastLightModel("gemini-2.5-flash-thinking") {
		t.Fatalf("expected non-thinking flash to outrank thinking model")
	}
	if scoreFastLightModel("deepseek-chat") <= scoreFastLightModel("gpt-5-pro") {
		t.Fatalf("expected fast light model to outrank gpt-5-pro")
	}
}
