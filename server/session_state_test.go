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
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func setupIsolatedBrainEnv(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	appDir := filepath.Join(tmp, "app-data")
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", appDir)
	t.Setenv("WT_MIRROR_STATE_DIR", filepath.Join(tmp, "state"))
	invalidateDiscoverCache()
	t.Cleanup(invalidateDiscoverCache)
	return appDir
}

func writeTestAgyTranscript(t *testing.T, convID string, lines []string, modTime time.Time) string {
	t.Helper()
	tp := agyTranscriptPath(convID)
	if err := os.MkdirAll(filepath.Dir(tp), 0o700); err != nil {
		t.Fatalf("mkdir transcript dir: %v", err)
	}
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(content), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
	if !modTime.IsZero() {
		if err := os.Chtimes(tp, modTime, modTime); err != nil {
			t.Fatalf("chtimes transcript: %v", err)
		}
	}
	return tp
}

func TestNaturalLanguageNeedsReviewPrecision(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		// Positive cases (explicit option enumeration + consultation cue)
		{
			name: "cn_plan_ab_confirm",
			text: "目前有两种实现思路：\n方案 A：在服务端统一做 5 态融合\n方案 B：仅在前端补丁处理\n\n请确认你倾向选哪个方案？",
			want: true,
		},
		{
			name: "cn_option_12_decide",
			text: "关于缓存策略：\n选项 1：仅放内存 LRU\n选项 2：落盘 JSON 持久化\n请拍板怎么选。",
			want: true,
		},
		{
			name: "cn_numbered_list_ask",
			text: "迁移前有两条路径可选：\n1) 保留旧接口做双写兼容\n2) 直接切换到新版协议\n你倾向采用哪种方式？",
			want: true,
		},
		{
			name: "en_option_ab_confirm",
			text: "We have two options:\nOption A: Keep backward-compatible field names\nOption B: Introduce a new v2 schema\nPlease confirm which option you prefer.",
			want: true,
		},
		{
			name: "en_numbered_proceed",
			text: "Next steps:\n1) Run migration on staging first\n2) Apply directly to default workspace\nShould I proceed with option 1 or 2?",
			want: true,
		},
		// Positive cases (trailing question mark + strong blocking confirmation cue)
		{
			name: "cn_blocking_after_confirm",
			text: "本次改动会清理旧配置字段，确认后我再开始修改，可以吗？",
			want: true,
		},
		{
			name: "cn_blocking_need_provide",
			text: "部署脚本缺少目标环境变量，需要你提供对应的测试地址，方便发一下吗？",
			want: true,
		},
		{
			name: "cn_blocking_waiting_decision",
			text: "这个接口是否允许匿名访问需要你决定，是否按白名单策略落地？",
			want: true,
		},
		{
			name: "en_blocking_before_proceed",
			text: "This will rewrite the build manifest; please confirm before I proceed?",
			want: true,
		},
		{
			name: "en_blocking_need_provide",
			text: "I need you to provide the target staging endpoint before I proceed — could you share it?",
			want: true,
		},
		// Negative cases (polite closing red-line filter & non-decision text)
		{
			name: "neg_cn_polite_anything_else",
			text: "已修复该缺陷并通过全部单元测试。还需要我做别的吗？",
			want: false,
		},
		{
			name: "neg_cn_polite_any_question",
			text: "所有文件已更新完毕，如有其他问题请随时告诉我。",
			want: false,
		},
		{
			name: "neg_cn_polite_help_you",
			text: "构建产物已经生成。还有什么我可以帮你的吗？",
			want: false,
		},
		{
			name: "neg_en_polite_anything_else",
			text: "All checks passed cleanly. Anything else I can help you with?",
			want: false,
		},
		{
			name: "neg_en_polite_let_me_know",
			text: "The refactor is complete. Let me know if you need anything else!",
			want: false,
		},
		{
			name: "neg_en_polite_feel_free",
			text: "Done! Feel free to ask if you have any questions.",
			want: false,
		},
		{
			name: "neg_completed_numbered_summary",
			text: "本次已完成以下三项修改：\n1) 修复了缓存一致性问题\n2) 补充了异常解析\n3) 增加了单元测试\n全部测试已通过。",
			want: false,
		},
		{
			name: "neg_fenced_code_block_options",
			text: "已更新注释示例：\n```text\n方案 A：内存\n方案 B：落盘\n请确认怎么选？\n```\n以上示例已写入文档。",
			want: false,
		},
		{
			name: "neg_quoted_block_ignored",
			text: "> 方案 A 还是方案 B，请确认你倾向哪个？\n\n已按之前的约定完成方案 A 的代码提交。",
			want: false,
		},
		{
			name: "neg_mid_sentence_rhetorical_question",
			text: "为什么之前会出现状态不一致？因为缓存层写入了旧值。现在已经统一改为写入 richRunState 并验证通过。",
			want: false,
		},
		// Regression cases for tightened NL rules (Go P1-5 & P2-4)
		{
			name: "neg_cn_version_numbers_not_options",
			text: "已确认兼容版本 10 与版本 20，请确认上线记录无误。",
			want: false,
		},
		{
			name: "neg_en_prose_plan_a_fix_approach_between",
			text: "We can plan a fix and coordinate the approach between services; please confirm when you have reviewed the commit.",
			want: false,
		},
		{
			name: "neg_cn_declarative_lean_toward_completed",
			text: "已完成以下改动：\n1. 修复了缓存字段\n2. 补充了回归测试\n本次实现倾向于最小改动，已全部通过校验。",
			want: false,
		},
		{
			name: "pos_decision_with_polite_signoff_line",
			text: "目前有两个实现思路：\n方案 A：内存 LRU 缓存\n方案 B：持久化存储\n请确认你倾向选哪个方案？\n如有其他问题请随时告诉我。",
			want: true,
		},
		{
			name: "pos_very_long_reply_tail_window_bounded",
			text: strings.Repeat("这是一段很长的背景分析日志内容。\n", 1200) + "\n方案 A：保守兼容\n方案 B：重构接口\n请确认你更倾向哪个？",
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := detectNaturalLanguageNeedsReview(tc.text)
			if got != tc.want {
				t.Fatalf("detectNaturalLanguageNeedsReview(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

func TestGetParsedTranscriptUsesRichRunStateAnd24hCutoff(t *testing.T) {
	setupIsolatedBrainEnv(t)
	mgr := newAgyManager()

	convID := "11111111-2222-3333-4444-555555555555"
	twoHoursAgo := time.Now().Add(-2 * time.Hour)
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"帮我评估缓存方案"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","content":"有两个可选方案：\n方案 A：纯内存 LRU\n方案 B：落盘缓存\n\n请确认你倾向哪个方案？"}`,
	}, twoHoursAgo)

	// First parse (cache miss) must return needs_review + 方案拍板 even after 2h (within 24h cutoff).
	parsed1, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("getParsedTranscript #1 failed: %v", err)
	}
	if parsed1.runState != stateNeedsReview || parsed1.stateReason != reasonDecisionPending || parsed1.stateSeq != 2 {
		t.Fatalf("parse #1 got (%q, %q, seq=%d), want (needs_review, 方案拍板, seq=2)", parsed1.runState, parsed1.stateReason, parsed1.stateSeq)
	}

	// Second call (cache hit) must stay 100% consistent with cache miss.
	parsed2, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("getParsedTranscript #2 failed: %v", err)
	}
	if parsed2.runState != stateNeedsReview || parsed2.stateReason != reasonDecisionPending || parsed2.stateSeq != 2 {
		t.Fatalf("cache hit got (%q, %q, seq=%d), want (needs_review, 方案拍板, seq=2)", parsed2.runState, parsed2.stateReason, parsed2.stateSeq)
	}

	// Older than 24h must fall back to idle.
	expiredTime := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(agyTranscriptPath(convID), expiredTime, expiredTime); err != nil {
		t.Fatalf("chtimes expired: %v", err)
	}
	parsed3, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("getParsedTranscript #3 failed: %v", err)
	}
	if parsed3.runState != stateIdle || parsed3.stateReason != "" {
		t.Fatalf("after 25h expected (idle, \"\"), got (%q, %q)", parsed3.runState, parsed3.stateReason)
	}
}

func TestAuthPromptHardBlockPromotionAndOverride(t *testing.T) {
	setupIsolatedBrainEnv(t)
	mgr := newAgyManager()

	cases := []struct {
		kind       string
		wantReason string
	}{
		{"tui_confirm", reasonDirTrust},
		{"askpass", reasonCredentialAuth},
		{"pty_secret", reasonCredentialAuth},
		{"oauth_handoff", reasonOAuthAuth},
	}

	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			sv := resolveSessionState(sessionStateInputs{
				ConvID:          "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
				WTPID:           9001,
				TranscriptState: stateIdle,
				AuthPrompt:      &PendingAuthPrompt{Kind: tc.kind},
				Dismissed:       true, // Hard block MUST ignore dismiss.
			})
			if sv.State != stateNeedsReview || sv.Reason != tc.wantReason {
				t.Fatalf("auth prompt %q got (%q, %q), want (needs_review, %q)", tc.kind, sv.State, sv.Reason, tc.wantReason)
			}
		})
	}

	// Verify live authPrompts.OpenBrokerEvent integrates with mgr.resolveUnifiedSessionState.
	mgr.authPrompts.OpenBrokerEvent(4242, PendingAuthPrompt{
		Kind:       "pty_secret",
		Title:      "请输入密码",
		SourceHint: "Password:",
		EchoState:  "disabled",
	})
	mgr.dismissSessionState("", 4242, 0)
	sv := mgr.resolveUnifiedSessionState("", 4242, stateIdle, "", 0, "", "", "", 0, 0, 0)
	if sv.State != stateNeedsReview || sv.Reason != reasonCredentialAuth {
		t.Fatalf("active broker authPrompt should promote to needs_review/凭据验证, got (%q, %q)", sv.State, sv.Reason)
	}
}

func TestClaudePermissionAndNotificationHooks(t *testing.T) {
	setupIsolatedBrainEnv(t)

	// 1. mergeHooksJSON installs PermissionRequest & Notification while preserving user hooks, and uninstalls cleanly.
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	initial := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo custom"}]}]}}`
	if err := os.WriteFile(settingsPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := mergeHooksJSON(settingsPath, `"iflyterm" hook notify --cli claude --port 7681 --event `, true); err != nil {
		t.Fatalf("mergeHooksJSON install failed: %v", err)
	}
	rawInstalled, _ := os.ReadFile(settingsPath)
	var doc map[string]any
	if err := json.Unmarshal(rawInstalled, &doc); err != nil {
		t.Fatalf("unmarshal settings.json: %v", err)
	}
	hooksMap, _ := doc["hooks"].(map[string]any)
	for _, ev := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PostToolUseFailure", "PermissionRequest", "Notification", "Stop"} {
		if _, ok := hooksMap[ev]; !ok {
			t.Fatalf("expected hook event %q in Claude settings.json", ev)
		}
	}
	if !strings.Contains(string(rawInstalled), "echo custom") {
		t.Fatalf("existing user hook command should be preserved")
	}
	if err := mergeHooksJSON(settingsPath, "", false); err != nil {
		t.Fatalf("mergeHooksJSON uninstall failed: %v", err)
	}
	rawUninstalled, _ := os.ReadFile(settingsPath)
	if strings.Contains(string(rawUninstalled), "hook notify") {
		t.Fatalf("expected all iflyterm hooks to be removed on uninstall")
	}
	if !strings.Contains(string(rawUninstalled), "echo custom") {
		t.Fatalf("existing user hook command should remain after uninstall")
	}

	// 2. parseHookStdinBytes parses notification_type from Claude Notification stdin.
	info := parseHookStdinBytes([]byte(`{"session_id":"abc12345","notification_type":"permission_prompt","cwd":"/workspace/demo"}`))
	if info.ConvID != "claude:abc12345" || info.NotificationType != "permission_prompt" {
		t.Fatalf("parseHookStdinBytes got %+v", info)
	}

	// 3. updateHookStateWithMeta maps PermissionRequest / permission_prompt / elicitation_dialog -> needs_review + 权限审批.
	mgr := newAgyManager()
	cid := "claude:12345678-1234-1234-1234-123456789abc"
	for _, tc := range []struct {
		ev, nt, wantSt, wantReason string
	}{
		{"PermissionRequest", "", stateNeedsReview, reasonPermissionReview},
		{"PostToolUse", "", stateRunning, ""},
		{"Notification", "permission_prompt", stateNeedsReview, reasonPermissionReview},
		{"PostToolUseFailure", "", stateRunning, ""},
		{"Notification", "elicitation_dialog", stateNeedsReview, reasonPermissionReview},
		{"permission_prompt", "", stateNeedsReview, reasonPermissionReview},
		{"elicitation_dialog", "", stateNeedsReview, reasonPermissionReview},
		{"Stop", "", stateIdle, ""},
	} {
		mgr.updateHookStateWithMeta(7777, 0, cid, tc.ev, tc.nt)
		st, reason := mgr.hookStateReasonForBinding(7777, cid)
		if st != tc.wantSt || reason != tc.wantReason {
			t.Fatalf("hook (%q, %q) -> (%q, %q), want (%q, %q)", tc.ev, tc.nt, st, reason, tc.wantSt, tc.wantReason)
		}
	}

	// Benign notification_type like idle_prompt must NOT flip idle to needs_review.
	mgr.updateHookStateWithMeta(7777, 0, cid, "Notification", "idle_prompt")
	st, reason := mgr.hookStateReasonForBinding(7777, cid)
	if st != stateIdle || reason != "" {
		t.Fatalf("benign Notification idle_prompt should stay idle, got (%q, %q)", st, reason)
	}
}

func TestFourCLIErrorParsingAndAutoRetryExhausted(t *testing.T) {
	setupIsolatedBrainEnv(t)
	tmp := t.TempDir()

	// 1. Agy: ERROR_MESSAGE & status=ERROR & object error field
	agyConv1 := "22222222-2222-3333-4444-555555555551"
	writeTestAgyTranscript(t, agyConv1, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"run build"}`,
		`{"step_index":2,"type":"ERROR_MESSAGE","status":"ERROR","error":{"message":"request failed: 503 upstream timeout"}}`,
	}, time.Now())
	items, baseSt, _, err := parseAgyTranscript(agyConv1, 0)
	if err != nil {
		t.Fatalf("parseAgyTranscript failed: %v", err)
	}
	st, reason := deriveRichRunStateWithReason(items, baseSt, time.Now())
	if st != stateError || reason != reasonRequestFailed {
		t.Fatalf("agy error got (%q, %q), want (error, 请求失败)", st, reason)
	}

	agyConv2 := "22222222-2222-3333-4444-555555555552"
	writeTestAgyTranscript(t, agyConv2, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"test"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"ERROR","error":"command crashed"}`,
	}, time.Now())
	items2, baseSt2, _, err := parseAgyTranscript(agyConv2, 0)
	if err != nil {
		t.Fatalf("parseAgyTranscript #2 failed: %v", err)
	}
	st2, reason2 := deriveRichRunStateWithReason(items2, baseSt2, time.Now())
	if st2 != stateError || reason2 != reasonExecError {
		t.Fatalf("agy status=ERROR got (%q, %q), want (error, 执行出错)", st2, reason2)
	}

	// 2. Pi: stopReason=="error" and non-empty errorMessage (even with empty content array)
	piPath := filepath.Join(tmp, "pi-error.jsonl")
	piRaw := strings.Join([]string{
		`{"type":"message","timestamp":"2026-12-29T08:00:00Z","message":{"role":"user","content":"check status"}}`,
		`{"type":"message","timestamp":"2026-12-29T08:00:02Z","message":{"role":"assistant","stopReason":"error","errorMessage":"429 rate limit exceeded","content":[]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(piPath, []byte(piRaw), 0o600); err != nil {
		t.Fatal(err)
	}
	piItems, piBase, _, _, err := parsePiJSONL(piPath, 0)
	if err != nil {
		t.Fatalf("parsePiJSONL failed: %v", err)
	}
	piSt, piReason := deriveRichRunStateWithReason(piItems, piBase, time.Now())
	if piSt != stateError || piReason != reasonRequestFailed {
		t.Fatalf("pi error got (%q, %q), want (error, 请求失败)", piSt, piReason)
	}
	piTail := quickExtractTailMeta(providerPi, []byte(piRaw))
	if piTail.state != stateError || piTail.reason != reasonRequestFailed {
		t.Fatalf("pi quickExtractTailMeta got (%q, %q), want (error, 请求失败)", piTail.state, piTail.reason)
	}

	// 3. Codex: event_msg error & task_failed
	codexPath := filepath.Join(tmp, "codex-failed.jsonl")
	codexRaw := strings.Join([]string{
		`{"timestamp":"2026-12-29T08:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"run tests"}}`,
		`{"timestamp":"2026-12-29T08:00:05Z","type":"event_msg","payload":{"type":"task_failed","message":"sandbox execution failed"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(codexPath, []byte(codexRaw), 0o600); err != nil {
		t.Fatal(err)
	}
	cxItems, cxBase, _, _, err := parseCodexJSONL(codexPath, 0)
	if err != nil {
		t.Fatalf("parseCodexJSONL failed: %v", err)
	}
	cxSt, cxReason := deriveRichRunStateWithReason(cxItems, cxBase, time.Now())
	if cxSt != stateError || cxReason != reasonExecError {
		t.Fatalf("codex task_failed got (%q, %q), want (error, 执行出错)", cxSt, cxReason)
	}

	// 4. Auto-Retry exhausted -> error + 重试耗尽 (unless actively running)
	mgr := newAgyManager()
	mgr.setRetryExhausted(8888, true)
	svExhausted := mgr.resolveUnifiedSessionState("", 8888, stateIdle, "", 1, "", "", "", 0, 0, 0)
	if svExhausted.State != stateError || svExhausted.Reason != reasonRetryExhausted {
		t.Fatalf("auto-retry exhausted got (%q, %q), want (error, 重试耗尽)", svExhausted.State, svExhausted.Reason)
	}
	svRunning := mgr.resolveUnifiedSessionState("", 8888, stateRunning, "", 1, "", "", "", 0, 0, 0)
	if svRunning.State != stateRunning {
		t.Fatalf("running session should not be overridden by stale retry exhausted, got %q", svRunning.State)
	}
}

func TestScheduleTimerWaitingAndSilentNotifications(t *testing.T) {
	setupIsolatedBrainEnv(t)
	ts := newTelemetryStore()
	mgr := newAgyManager()
	mgr.telemetry = ts

	convID := "33333333-2222-3333-4444-555555555555"
	nowISO := time.Now().UTC().Format(time.RFC3339)
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"5分钟后帮我巡检一次"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"schedule","args":{"DurationSeconds":300,"Prompt":"巡检后台构建"}}]}`,
		`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-1\nTask Description: 巡检后台构建"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"已设置 5 分钟后的巡检定时器。"}`,
	}, time.Now())

	rt, rs, wt := ts.getActivityCountsWithTimers(convID)
	if rt != 0 || rs != 0 || wt != 1 {
		t.Fatalf("expected runningTasks=0, runningSubagents=0, waitingTimers=1; got (%d, %d, %d)", rt, rs, wt)
	}

	parsed, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("getParsedTranscript failed: %v", err)
	}
	sv := mgr.resolveUnifiedSessionState(convID, 0, parsed.runState, parsed.stateReason, parsed.stateSeq, "", "", "", rt, rs, wt)
	if sv.State != stateWaiting || sv.Reason != reasonTimerWaiting {
		t.Fatalf("schedule-only session should be waiting/定时等待, got (%q, %q)", sv.State, sv.Reason)
	}

	// Verify diag_hub never pushes disruptive notifications for waiting state.
	if ev := classifySessionNotificationEvent(stateRunning, stateWaiting); ev != "" {
		t.Fatalf("running -> waiting must be silent, got event %q", ev)
	}
	if ev := classifySessionNotificationEvent(stateIdle, stateWaiting); ev != "" {
		t.Fatalf("idle -> waiting must be silent, got event %q", ev)
	}
	if ev := classifySessionNotificationEvent(stateWaiting, stateIdle); ev != "" {
		t.Fatalf("waiting -> idle must be silent, got event %q", ev)
	}
	if ev := classifySessionNotificationEvent(stateRunning, stateNeedsReview); ev != "needs_review" {
		t.Fatalf("running -> needs_review want needs_review, got %q", ev)
	}
	if ev := classifySessionNotificationEvent(stateRunning, stateError); ev != "error" {
		t.Fatalf("running -> error want error, got %q", ev)
	}
	if ev := classifySessionNotificationEvent(stateRunning, stateIdle); ev != "completed" {
		t.Fatalf("running -> idle want completed, got %q", ev)
	}
}

func TestDismissEndpointAndNewSeqReappearance(t *testing.T) {
	setupIsolatedBrainEnv(t)

	convID := "44444444-2222-3333-4444-555555555555"
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"选方案"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","content":"提供两种方案：\n方案 A：轻量改动\n方案 B：全面重构\n\n请确认你倾向选哪个？"}`,
	}, time.Now())

	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(t.Context(), mux, func(w http.ResponseWriter, r *http.Request) bool {
		return true
	}, func(uint32) string { return "" })
	_ = mgr

	// 1. Before dismiss, /api/agy/chat reports needs_review + 方案拍板.
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+convID, nil)
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("/api/agy/chat before dismiss status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	var chat1 struct {
		RunState    string `json:"run_state"`
		StateReason string `json:"state_reason"`
		StateSeq    int    `json:"state_seq"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &chat1); err != nil {
		t.Fatalf("unmarshal chat1: %v", err)
	}
	if chat1.RunState != stateNeedsReview || chat1.StateReason != reasonDecisionPending || chat1.StateSeq != 2 {
		t.Fatalf("before dismiss got %+v, want needs_review/方案拍板/seq=2", chat1)
	}

	// 2. Call POST /api/agy/state/dismiss.
	bodyBytes, _ := json.Marshal(map[string]any{
		"conversation_id": convID,
		"seq":             chat1.StateSeq,
	})
	recDismiss := httptest.NewRecorder()
	reqDismiss := httptest.NewRequest(http.MethodPost, "/api/agy/state/dismiss", bytes.NewReader(bodyBytes))
	mux.ServeHTTP(recDismiss, reqDismiss)
	if recDismiss.Code != http.StatusOK {
		t.Fatalf("/api/agy/state/dismiss status=%d body=%s", recDismiss.Code, recDismiss.Body.String())
	}
	if cc := recDismiss.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("dismiss endpoint must set Cache-Control: no-store, got %q", cc)
	}
	var dismissResp struct {
		OK       bool   `json:"ok"`
		RunState string `json:"run_state"`
	}
	if err := json.Unmarshal(recDismiss.Body.Bytes(), &dismissResp); err != nil {
		t.Fatalf("unmarshal dismissResp: %v", err)
	}
	if !dismissResp.OK || dismissResp.RunState != stateIdle {
		t.Fatalf("dismiss response = %+v, want ok=true, run_state=idle", dismissResp)
	}

	// 3. Re-querying /api/agy/chat must stay idle and NOT bounce back to needs_review.
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+convID, nil))
	var chat2 struct {
		RunState    string `json:"run_state"`
		StateReason string `json:"state_reason"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &chat2); err != nil {
		t.Fatalf("unmarshal chat2: %v", err)
	}
	if chat2.RunState != stateIdle || chat2.StateReason != "" {
		t.Fatalf("after dismiss expected idle, got %+v", chat2)
	}

	// 4. Appending a newer reply (seq=4 > dismissed seq=2) automatically invalidates dismiss and surfaces needs_review again.
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"选方案"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","content":"提供两种方案：\n方案 A：轻量改动\n方案 B：全面重构\n\n请确认你倾向选哪个？"}`,
		`{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"继续下一步"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","content":"发布前还有两个选项：\n选项 1：仅灰发测试环境\n选项 2：全量发布\n请确认怎么选？"}`,
	}, time.Now().Add(2*time.Second))

	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+convID, nil))
	var chat3 struct {
		RunState    string `json:"run_state"`
		StateReason string `json:"state_reason"`
		StateSeq    int    `json:"state_seq"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &chat3); err != nil {
		t.Fatalf("unmarshal chat3: %v", err)
	}
	if chat3.RunState != stateNeedsReview || chat3.StateReason != reasonDecisionPending || chat3.StateSeq != 4 {
		t.Fatalf("after newer seq expected needs_review/方案拍板/seq=4, got %+v", chat3)
	}
}

func TestQueueDrainBlockedInReviewErrorAndWaitingStates(t *testing.T) {
	setupIsolatedBrainEnv(t)

	origSend := queueSendPromptFn
	var sent []string
	queueSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		sent = append(sent, text)
		return nil
	}
	t.Cleanup(func() { queueSendPromptFn = origSend })

	selfPID := uint32(os.Getpid())
	now := time.Now()
	if _, err := writeSessionFile(SessionFile{
		PID:       selfPID,
		Addr:      "127.0.0.1:0",
		Title:     "test-tab",
		Shell:     "pwsh",
		Cwd:       t.TempDir(),
		StartedAt: now,
	}); err != nil {
		t.Fatalf("writeSessionFile: %v", err)
	}

	// Case A: needs_review (方案拍板) -> queue MUST NOT drain until dismissed.
	convReview := "55555555-2222-3333-4444-555555555551"
	writeTestAgyTranscript(t, convReview, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"评估"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","content":"选项 1：方案甲\n选项 2：方案乙\n请确认怎么选？"}`,
	}, now)

	mgr := newAgyManager()
	mgr.telemetry = newTelemetryStore()
	mgr.setBinding(agyBinding{
		WTPID:            selfPID,
		SessionStartedAt: now,
		Provider:         providerAgy,
		ConversationID:   convReview,
		Source:           "hook",
		RunState:         stateIdle,
		UpdatedAt:        now,
	})

	qs := newAgyQueueStore(filepath.Join(t.TempDir(), "queues.json"))
	if _, _, err := qs.Enqueue(convReview, selfPID, "排队消息A", "q-1"); err != nil {
		t.Fatalf("Enqueue failed: %v", err)
	}
	if n := qs.DrainOnce(mgr, nil); n != 0 || len(sent) != 0 {
		t.Fatalf("queue must NOT drain during needs_review, dispatched=%d sent=%v", n, sent)
	}

	// Case B: error (auto-retry exhausted) -> queue MUST NOT drain.
	mgr.dismissSessionState(convReview, selfPID, 2)
	mgr.setRetryExhausted(selfPID, true)
	if n := qs.DrainOnce(mgr, nil); n != 0 || len(sent) != 0 {
		t.Fatalf("queue must NOT drain during error (retry exhausted), dispatched=%d sent=%v", n, sent)
	}
	mgr.setRetryExhausted(selfPID, false)

	// Case C: waiting (schedule timer active) -> v1.2.0 decouples MainState=idle from background
	// schedule timers so normal queued messages MUST drain instead of deadlocking up to 24h.
	convWait := "55555555-2222-3333-4444-555555555552"
	nowISO := now.UTC().Format(time.RFC3339)
	writeTestAgyTranscript(t, convWait, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"设个定时器"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"schedule","args":{"DurationSeconds":300,"Prompt":"巡检"}}]}`,
		`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convWait + `/task-1\nTask Description: 巡检"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"已挂起定时器。"}`,
	}, now)
	mgr.setBinding(agyBinding{
		WTPID:            selfPID,
		SessionStartedAt: now,
		Provider:         providerAgy,
		ConversationID:   convWait,
		Source:           "hook",
		RunState:         stateIdle,
		UpdatedAt:        now,
	})
	if _, _, err := qs.Enqueue(convWait, selfPID, "排队消息W", "q-w"); err != nil {
		t.Fatalf("Enqueue wait failed: %v", err)
	}
	if n := qs.DrainOnce(mgr, nil); n != 1 || len(sent) != 1 || sent[0] != "排队消息W" {
		t.Fatalf("queue should drain during waiting (schedule timer, MainState=idle), dispatched=%d sent=%v", n, sent)
	}

	// Case D: Switch back to dismissed convReview (now genuinely idle) -> queue MUST drain!
	mgr.setBinding(agyBinding{
		WTPID:            selfPID,
		SessionStartedAt: now,
		Provider:         providerAgy,
		ConversationID:   convReview,
		Source:           "hook",
		RunState:         stateIdle,
		UpdatedAt:        now,
	})
	if n := qs.DrainOnce(mgr, nil); n != 1 || len(sent) != 2 || sent[1] != "排队消息A" {
		t.Fatalf("queue should drain once dismissed & idle, dispatched=%d sent=%v", n, sent)
	}
}

func TestDismissedStateStoreBoundedLRU(t *testing.T) {
	st := newDismissedStateStore(3)
	st.Dismiss("conv-1", 0, 1)
	st.Dismiss("conv-2", 0, 1)
	st.Dismiss("conv-3", 0, 1)
	// Touch conv-1 so conv-2 becomes oldest.
	if !st.IsDismissed("conv-1", 0, 1) {
		t.Fatalf("conv-1 should be dismissed")
	}
	st.Dismiss("conv-4", 0, 1)
	if st.IsDismissed("conv-2", 0, 1) {
		t.Fatalf("oldest entry conv-2 should have been evicted by LRU")
	}
	if !st.IsDismissed("conv-1", 0, 1) || !st.IsDismissed("conv-3", 0, 1) || !st.IsDismissed("conv-4", 0, 1) {
		t.Fatalf("recent entries should remain in LRU store")
	}
	// Newer seq auto-invalidates entry.
	if st.IsDismissed("conv-4", 0, 2) {
		t.Fatalf("newer seq must invalidate prior dismiss")
	}
	// Large-file fast-scan fallback: curSeq == 0 with grown fileSize invalidates dismiss.
	st.DismissWithSize("claude:big-conv-1234", 0, 0, 600_000)
	if !st.IsDismissedWithSize("claude:big-conv-1234", 0, 0, 600_000) {
		t.Fatalf("unchanged large file size should stay dismissed")
	}
	if st.IsDismissedWithSize("claude:big-conv-1234", 0, 0, 600_512) {
		t.Fatalf("grown large file size must auto-invalidate dismiss even when tail seq is 0")
	}
}

func TestDismissRejectsMaliciousHugeClientSeq(t *testing.T) {
	setupIsolatedBrainEnv(t)

	convID := "66666666-2222-3333-4444-555555555555"
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"选方案"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","content":"方案 A：快\n方案 B：稳\n请确认你倾向哪个？"}`,
	}, time.Now())

	mux := http.NewServeMux()
	registerAgyChatRoutes(t.Context(), mux, func(w http.ResponseWriter, r *http.Request) bool { return true }, func(uint32) string { return "" })

	// Send malicious MaxInt32 seq in dismiss request.
	bodyBytes, _ := json.Marshal(map[string]any{
		"conversation_id": convID,
		"seq":             2147483647,
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/agy/state/dismiss", bytes.NewReader(bodyBytes)))
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		DismissedSeq int    `json:"dismissed_seq"`
		RunState     string `json:"run_state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.DismissedSeq != 2 || resp.RunState != stateIdle {
		t.Fatalf("server must use authoritative seq=2 (not 2147483647), got %+v", resp)
	}

	// Next reply (seq=4) MUST resurface needs_review.
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"选方案"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","content":"方案 A：快\n方案 B：稳\n请确认你倾向哪个？"}`,
		`{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"继续"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","content":"选项 1：发布\n选项 2：回滚\n请确认怎么选？"}`,
	}, time.Now().Add(2*time.Second))

	recChat := httptest.NewRecorder()
	mux.ServeHTTP(recChat, httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+convID, nil))
	var chat struct {
		RunState string `json:"run_state"`
		StateSeq int    `json:"state_seq"`
	}
	if err := json.Unmarshal(recChat.Body.Bytes(), &chat); err != nil {
		t.Fatal(err)
	}
	if chat.RunState != stateNeedsReview || chat.StateSeq != 4 {
		t.Fatalf("new seq=4 must resurface needs_review after huge client seq dismiss, got %+v", chat)
	}
}

func TestLargeClaudeTranscriptDismissReappearsOnGrowth(t *testing.T) {
	setupIsolatedBrainEnv(t)
	claudeRoot := filepath.Join(t.TempDir(), "claude-proj")
	t.Setenv("CLAUDE_PROJECTS_DIR", claudeRoot)
	invalidateDiscoverCache()

	rawID := "77777777-2222-3333-4444-555555555555"
	convID := providerClaude + ":" + rawID
	projDir := filepath.Join(claudeRoot, "demo-project")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	jsonlPath := filepath.Join(projDir, rawID+".jsonl")
	// Pad beyond 512 KiB so summarizeConversationMetaFastWithToolState uses tail fast-scan (StateSeq=0).
	padLine := `{"type":"assistant","timestamp":"2026-12-29T08:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":"` + strings.Repeat("padding-log-entry-", 32) + `"}]}}`
	var sb strings.Builder
	sb.WriteString(`{"type":"user","timestamp":"2026-12-29T08:00:00Z","message":{"role":"user","content":"开始分析"}}` + "\n")
	for sb.Len() < 540*1024 {
		sb.WriteString(padLine + "\n")
	}
	sb.WriteString(`{"type":"assistant","timestamp":"2026-12-29T08:05:00Z","message":{"role":"assistant","content":[{"type":"text","text":"方案 A：保守\n方案 B：激进\n请确认你倾向选哪个？"}]}}` + "\n")
	if err := os.WriteFile(jsonlPath, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(t.Context(), mux, func(w http.ResponseWriter, r *http.Request) bool { return true }, func(uint32) string { return "" })

	// Dismiss via HTTP endpoint (records authoritative seq & fileSize).
	body, _ := json.Marshal(map[string]any{"conversation_id": convID})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/agy/state/dismiss", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss large claude conv failed: %d %s", rec.Code, rec.Body.String())
	}

	// Simulate cache eviction and verify fast-scan stays idle while file size is unchanged.
	mgr.mu.Lock()
	delete(mgr.metaCache, convID)
	mgr.mu.Unlock()
	invalidateDiscoverCache()
	_, convs1 := mgr.listConversationsAndTabs(nil)
	found1 := false
	for _, c := range convs1 {
		if c.ConversationID == convID {
			found1 = true
			if c.RunState != stateIdle {
				t.Fatalf("unchanged >512KB claude conv after dismiss should be idle, got %q", c.RunState)
			}
		}
	}
	if !found1 {
		t.Fatalf("large claude conv not discovered")
	}

	// Append a brand new needs_review message to the >512KB file; file size grows -> must resurface needs_review in list!
	f, err := os.OpenFile(jsonlPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"user","timestamp":"2026-12-29T08:06:00Z","message":{"role":"user","content":"继续下一阶段"}}` + "\n")
	_, _ = f.WriteString(`{"type":"assistant","timestamp":"2026-12-29T08:06:05Z","message":{"role":"assistant","content":[{"type":"text","text":"选项 1：发布测试\n选项 2：发布生产\n请确认怎么选？"}]}}` + "\n")
	_ = f.Close()

	invalidateDiscoverCache()
	_, convs2 := mgr.listConversationsAndTabs(nil)
	for _, c := range convs2 {
		if c.ConversationID == convID {
			if c.RunState != stateNeedsReview || c.StateReason != reasonDecisionPending {
				t.Fatalf("grown >512KB claude conv must resurface needs_review/方案拍板, got (%q, %q)", c.RunState, c.StateReason)
			}
		}
	}
}

func TestOnDemandRetryExhaustedSyncForQueueAndChat(t *testing.T) {
	setupIsolatedBrainEnv(t)

	origProbe := querySessionInfoForRetryFn
	origSend := queueSendPromptFn
	var probeCalls int
	exhaustedFlag := true
	querySessionInfoForRetryFn = func(sf SessionFile) (SessionInfo, error) {
		probeCalls++
		var ar *AutoRetryState
		if exhaustedFlag {
			ar = &AutoRetryState{Status: "exhausted", Attempt: 3, MaxAttempts: 3}
		}
		return SessionInfo{
			PID:              sf.PID,
			AutoRetryCapable: true,
			AutoRetry:        ar,
		}, nil
	}
	var sent []string
	queueSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		sent = append(sent, text)
		return nil
	}
	t.Cleanup(func() {
		querySessionInfoForRetryFn = origProbe
		queueSendPromptFn = origSend
	})

	selfPID := uint32(os.Getpid())
	now := time.Now()
	if _, err := writeSessionFile(SessionFile{
		PID:       selfPID,
		Addr:      "127.0.0.1:19999",
		Token:     "test-tok",
		Title:     "retry-tab",
		Shell:     "pwsh",
		Cwd:       t.TempDir(),
		StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	convID := "88888888-2222-3333-4444-555555555555"
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"hello"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","content":"已完成。"}`,
	}, now)

	// Fresh manager without ever calling listConversationsAndTabs():
	// DrainOnce and resolveUnifiedSessionState must still detect exhausted via on-demand probe!
	mgr := newAgyManager()
	mgr.setBinding(agyBinding{
		WTPID:            selfPID,
		SessionStartedAt: now,
		Provider:         providerAgy,
		ConversationID:   convID,
		Source:           "hook",
		RunState:         stateIdle,
		UpdatedAt:        now,
	})
	qs := newAgyQueueStore(filepath.Join(t.TempDir(), "q.json"))
	_, _, _ = qs.Enqueue(convID, selfPID, "离线排队指令", "q-retry")

	if n := qs.DrainOnce(mgr, nil); n != 0 || len(sent) != 0 {
		t.Fatalf("DrainOnce must block on on-demand probed retry exhausted, dispatched=%d sent=%v", n, sent)
	}
	if probeCalls == 0 {
		t.Fatalf("expected on-demand broker probe to be called")
	}

	// Clearing tab via markTabCleared must clean cached retryExhausted and dismissed state.
	mgr.dismissSessionState(convID, selfPID, 2)
	exhaustedFlag = false
	mgr.markTabCleared(selfPID)
	mgr.mu.RLock()
	stillEx := mgr.retryExhaustedByWT[selfPID]
	mgr.mu.RUnlock()
	if stillEx {
		t.Fatalf("markTabCleared must clear retryExhaustedByWT")
	}
	if mgr.dismissed.IsDismissed(convID, selfPID, 2) {
		t.Fatalf("markTabCleared must clear dismissed state for prevConv and wtPID")
	}
}

func TestMonitorOutOfOrderRunCommandAndSchedulePreservesTimer(t *testing.T) {
	setupIsolatedBrainEnv(t)
	ts := newTelemetryStore()
	convID := "99999999-2222-3333-4444-555555555555"
	nowISO := time.Now().UTC().Format(time.RFC3339)
	// Same PLANNER_RESPONSE launches a synchronous run_command AND a schedule timer,
	// and the schedule GENERIC output appears FIRST (out-of-order relative to FIFO).
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"并行执行并设定时"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"run_command","args":{"toolSummary":"Build project"}},{"name":"schedule","args":{"DurationSeconds":300,"Prompt":"巡检部署结果"}}]}`,
		`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-1\nTask Description: 巡检部署结果"}`,
		`{"step_index":4,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"` + nowISO + `","content":"Command exited with code 0."}`,
		`{"step_index":5,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"已提交构建并挂起巡检定时器。"}`,
	}, time.Now())

	rt, rs, wt := ts.getActivityCountsWithTimers(convID)
	if rt != 0 || rs != 0 || wt != 1 {
		t.Fatalf("out-of-order schedule must still be recognized as timer (rt=0, rs=0, wt=1), got (%d, %d, %d)", rt, rs, wt)
	}
}

func TestQuickExtractTailAgyGenericErrorDoesNotFlipWholeSessionError(t *testing.T) {
	chunk := strings.Join([]string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"check"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"run_command","args":{"CommandLine":"false"}}]}`,
		`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"ERROR","content":"exit status 1"}`,
	}, "\n") + "\n"
	meta := quickExtractTailMeta(providerAgy, []byte(chunk))
	if meta.state == stateError {
		t.Fatalf("GENERIC tool step with status=ERROR should keep session running (model will inspect output), not flip to error")
	}
}

func TestGhostTimerAutoCancelledByConditionAndOneShotExpiry(t *testing.T) {
	setupIsolatedBrainEnv(t)
	ts := newTelemetryStore()
	mgr := newAgyManager()
	mgr.telemetry = ts

	t.Run("timer_condition_any_cancelled_by_message", func(t *testing.T) {
		convID := "aaaaaaaa-1111-2222-3333-444444444444"
		subID := "bbbbbbbb-1111-2222-3333-444444444444"
		nowISO := time.Now().UTC().Format(time.RFC3339)
		writeTestAgyTranscript(t, convID, []string{
			`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"等待回复"}`,
			`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"schedule","args":{"DurationSeconds":600,"Prompt":"[HEARTBEAT] 检查进展","TimerCondition":"any"}}]}`,
			`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-10\nTask Description: Timer: 10m, Prompt: [HEARTBEAT] 检查进展"}`,
			`{"step_index":4,"type":"SYSTEM_MESSAGE","source":"USER","created_at":"` + nowISO + `","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=` + nowISO + ` sender=` + subID + ` priority=HIGH content=子代理已完成\n</SYSTEM_MESSAGE>"}`,
			`{"step_index":5,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"全部完成。"}`,
		}, time.Now())

		rt, rs, wt, timers := ts.getActivityCountsAndActiveTimers(convID)
		if rt != 0 || rs != 0 || wt != 0 || len(timers) != 0 {
			t.Fatalf("TimerCondition=any must be cancelled when subagent message arrives, got rt=%d rs=%d wt=%d timers=%+v", rt, rs, wt, timers)
		}
		parsed, err := mgr.getParsedTranscript(convID)
		if err != nil {
			t.Fatalf("getParsedTranscript: %v", err)
		}
		sv := mgr.resolveUnifiedSessionState(convID, 0, parsed.runState, parsed.stateReason, parsed.stateSeq, "", "", "", rt, rs, wt)
		if sv.State != stateIdle {
			t.Fatalf("expected idle after early-cancelled timer, got (%q, %q)", sv.State, sv.Reason)
		}
	})

	t.Run("timer_condition_specific_sender_only_cancels_matching", func(t *testing.T) {
		convID := "aaaaaaaa-1111-2222-3333-555555555555"
		otherSub := "cccccccc-1111-2222-3333-555555555555"
		targetSub := "dddddddd-1111-2222-3333-555555555555"
		nowISO := time.Now().UTC().Format(time.RFC3339)
		writeTestAgyTranscript(t, convID, []string{
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"schedule","args":{"DurationSeconds":300,"Prompt":"等目标子代理","TimerCondition":"` + targetSub + `"}}]}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-11\nTask Description: Timer: 5m, Prompt: 等目标子代理"}`,
			`{"step_index":3,"type":"SYSTEM_MESSAGE","source":"USER","created_at":"` + nowISO + `","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=` + nowISO + ` sender=` + otherSub + ` content=无关消息\n</SYSTEM_MESSAGE>"}`,
		}, time.Now())

		_, _, wt1, timers1 := ts.getActivityCountsAndActiveTimers(convID)
		if wt1 != 1 || len(timers1) != 1 || timers1[0].DurationSeconds != 300 || timers1[0].FireAt == "" {
			t.Fatalf("unrelated sender must not cancel specific-sender timer, got wt=%d timers=%+v", wt1, timers1)
		}

		writeTestAgyTranscript(t, convID, []string{
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"schedule","args":{"DurationSeconds":300,"Prompt":"等目标子代理","TimerCondition":"` + targetSub + `"}}]}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-11\nTask Description: Timer: 5m, Prompt: 等目标子代理"}`,
			`{"step_index":3,"type":"SYSTEM_MESSAGE","source":"USER","created_at":"` + nowISO + `","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=` + nowISO + ` sender=` + otherSub + ` content=无关消息\n</SYSTEM_MESSAGE>"}`,
			`{"step_index":4,"type":"SYSTEM_MESSAGE","source":"USER","created_at":"` + nowISO + `","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=` + nowISO + ` sender=` + targetSub + ` content=目标完成\n</SYSTEM_MESSAGE>"}`,
		}, time.Now().Add(time.Second))

		_, _, wt2, timers2 := ts.getActivityCountsAndActiveTimers(convID)
		if wt2 != 0 || len(timers2) != 0 {
			t.Fatalf("matching sender must cancel specific-sender timer, got wt=%d timers=%+v", wt2, timers2)
		}
	})

	t.Run("expired_one_shot_timer_marked_done_even_without_finish_event", func(t *testing.T) {
		convID := "aaaaaaaa-1111-2222-3333-666666666666"
		oldStart := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
		writeTestAgyTranscript(t, convID, []string{
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + oldStart + `","tool_calls":[{"name":"schedule","args":{"DurationSeconds":180,"Prompt":"3分钟巡检"}}]}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + oldStart + `","content":"Tool is running as a background task with task id: ` + convID + `/task-12\nTask Description: Timer: 3m, Prompt: 3分钟巡检"}`,
			`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + oldStart + `","content":"已挂起定时器。"}`,
		}, time.Now().Add(-10*time.Minute))

		_, _, wt, timers := ts.getActivityCountsAndActiveTimers(convID)
		if wt != 0 || len(timers) != 0 {
			t.Fatalf("3m one-shot timer started 10m ago must be expired/done, got wt=%d timers=%+v", wt, timers)
		}
	})

	t.Run("recurring_cron_timer_stays_active_with_cron_metadata", func(t *testing.T) {
		convID := "aaaaaaaa-1111-2222-3333-777777777777"
		oldStart := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
		writeTestAgyTranscript(t, convID, []string{
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + oldStart + `","tool_calls":[{"name":"schedule","args":{"CronExpression":"*/5 * * * *","Prompt":"每5分钟巡检服务状态"}}]}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + oldStart + `","content":"Tool is running as a background task with task id: ` + convID + `/task-13\nTask Description: Cron: */5 * * * *, Prompt: 每5分钟巡检服务状态"}`,
		}, time.Now().Add(-10*time.Minute))

		_, _, wt, timers := ts.getActivityCountsAndActiveTimers(convID)
		if wt != 1 || len(timers) != 1 || timers[0].CronExpression != "*/5 * * * *" || timers[0].FireAt != "" {
			t.Fatalf("recurring cron timer must remain active with cron_expression, got wt=%d timers=%+v", wt, timers)
		}
	})

	t.Run("recurring_cron_stays_running_after_first_firing", func(t *testing.T) {
		convID := "aaaaaaaa-1111-2222-3333-888888888888"
		nowISO := time.Now().UTC().Format(time.RFC3339)
		writeTestAgyTranscript(t, convID, []string{
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"schedule","args":{"CronExpression":"*/5 * * * *","Prompt":"每5分钟巡检一次"}}]}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-14\nTask Description: Cron: */5 * * * *, Prompt: 每5分钟巡检一次"}`,
			`{"step_index":3,"type":"SYSTEM_MESSAGE","source":"USER","created_at":"` + nowISO + `","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=` + nowISO + ` sender=` + convID + `/task-14 priority=HIGH content=每5分钟巡检一次\n</SYSTEM_MESSAGE>"}`,
			`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"首次巡检完成。"}`,
		}, time.Now())

		_, _, wt, timers := ts.getActivityCountsAndActiveTimers(convID)
		if wt != 1 || len(timers) != 1 || timers[0].TaskID != "task-14" || timers[0].CronExpression != "*/5 * * * *" {
			t.Fatalf("recurring cron must remain running after first firing notification, got wt=%d timers=%+v", wt, timers)
		}
	})

	t.Run("bg_task_done_without_sender_cancels_timer_condition_any", func(t *testing.T) {
		convID := "aaaaaaaa-1111-2222-3333-999999999999"
		nowISO := time.Now().UTC().Format(time.RFC3339)
		writeTestAgyTranscript(t, convID, []string{
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"run_command","args":{"toolSummary":"Run build"}},{"name":"schedule","args":{"DurationSeconds":300,"Prompt":"构建超时巡检","TimerCondition":"any"}}]}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-3\nTask Description: Run build"}`,
			`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-4\nTask Description: Timer: 5m, Prompt: 构建超时巡检"}`,
			`{"step_index":4,"type":"SYSTEM_MESSAGE","source":"USER","created_at":"` + nowISO + `","content":"Task id \"` + convID + `/task-3\" finished with result:\nCommand exited with code 0."}`,
		}, time.Now())

		rt, rs, wt, timers := ts.getActivityCountsAndActiveTimers(convID)
		if rt != 0 || rs != 0 || wt != 0 || len(timers) != 0 {
			t.Fatalf("bgTaskDone without sender= must still cancel TimerCondition=any timer, got rt=%d rs=%d wt=%d timers=%+v", rt, rs, wt, timers)
		}
	})
}

func TestActiveBuildTasksRecognitionAndStageExtraction(t *testing.T) {
	setupIsolatedBrainEnv(t)
	ts := newTelemetryStore()

	t.Run("winbuild_kind_and_live_stage_transitions_without_ip_leak", func(t *testing.T) {
		convID := "bbbbbbbb-1111-2222-3333-111111111111"
		nowISO := time.Now().UTC().Format(time.RFC3339)
		taskLogDir := filepath.Join(agyBrainDir(), convID, ".system_generated", "tasks")
		if err := os.MkdirAll(taskLogDir, 0o755); err != nil {
			t.Fatalf("mkdir tasks dir: %v", err)
		}
		logFile := filepath.Join(taskLogDir, "task-20.log")
		if err := os.WriteFile(logFile, []byte("[winbuild] 已连接远端构建机 (http://10.20.30.40:7890)\nWINBUILD_EVENT:QUEUED id=job_1 slot=main pos=2\n"), 0o644); err != nil {
			t.Fatalf("write log: %v", err)
		}
		writeTestAgyTranscript(t, convID, []string{
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"run_command","args":{"CommandLine":"winbuild go --src /repo -- test ./...","toolSummary":"Run server tests"}}]}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-20\nTask Description: Run server tests"}`,
		}, time.Now())

		rt, _, wt, _, tasks := ts.getActivityCountsAndActiveItems(convID)
		if rt != 1 || wt != 0 || len(tasks) != 1 {
			t.Fatalf("expected 1 active winbuild task, got rt=%d wt=%d tasks=%+v", rt, wt, tasks)
		}
		if tasks[0].Kind != "winbuild" || tasks[0].Label != "winbuild" || tasks[0].Stage != "排队中 #2" {
			t.Fatalf("unexpected winbuild metadata: %+v", tasks[0])
		}
		if strings.Contains(tasks[0].Stage, "10.20.30.40") {
			t.Fatalf("stage must never leak IP address: %q", tasks[0].Stage)
		}

		// Transition log to STARTED -> 远端编译中
		if err := os.WriteFile(logFile, []byte("WINBUILD_EVENT:QUEUED id=job_1 pos=2\nWINBUILD_EVENT:STARTED id=job_1\n[winbuild-agent] running in E:\\work: go test ./...\n"), 0o644); err != nil {
			t.Fatalf("update log: %v", err)
		}
		_, _, _, _, tasks2 := ts.getActivityCountsAndActiveItems(convID)
		if len(tasks2) != 1 || tasks2[0].Stage != "远端编译中" {
			t.Fatalf("expected stage 远端编译中 after STARTED, got %+v", tasks2)
		}
	})

	t.Run("rbuild_build_tea_workflow_classification_and_daemon_exclusion", func(t *testing.T) {
		convID := "bbbbbbbb-1111-2222-3333-222222222222"
		nowISO := time.Now().UTC().Format(time.RFC3339)
		writeTestAgyTranscript(t, convID, []string{
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[` +
				`{"name":"run_command","args":{"CommandLine":"rbuild apk --host kylin","toolSummary":"Build Android APK"}},` +
				`{"name":"run_command","args":{"CommandLine":"python tea_build.py --only release","toolSummary":"Cloud build tea"}},` +
				`{"name":"run_workflow","args":{"Description":"Fan out module review"}},` +
				`{"name":"run_command","args":{"CommandLine":"npm run dev","toolSummary":"Dev server","IsDaemon":true}}` +
				`]}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-21\nTask Description: Build Android APK"}`,
			`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-22\nTask Description: Cloud build tea"}`,
			`{"step_index":4,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-23\nTask Description: Fan out module review"}`,
			`{"step_index":5,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-24\nTask Description: Dev server"}`,
		}, time.Now())

		rt, _, _, _, tasks := ts.getActivityCountsAndActiveItems(convID)
		if rt != 3 || len(tasks) != 3 {
			t.Fatalf("expected 3 non-daemon active tasks, got rt=%d tasks=%+v", rt, tasks)
		}
		byID := map[string]AgyTaskSummary{}
		for _, tk := range tasks {
			byID[tk.TaskID] = tk
		}
		if byID["task-21"].Kind != "rbuild" || byID["task-21"].Label != "rbuild" {
			t.Fatalf("expected task-21 rbuild, got %+v", byID["task-21"])
		}
		if byID["task-22"].Kind != "build_tea" || byID["task-22"].Label != "build_tea" {
			t.Fatalf("expected task-22 build_tea, got %+v", byID["task-22"])
		}
		if byID["task-23"].Kind != "workflow" || byID["task-23"].Label != "workflow" {
			t.Fatalf("expected task-23 workflow, got %+v", byID["task-23"])
		}
		if _, hasDaemon := byID["task-24"]; hasDaemon {
			t.Fatalf("daemon task-24 must be excluded from active_tasks")
		}
	})

	t.Run("shell_stage_redacts_secrets_paths_and_ips", func(t *testing.T) {
		got := sanitizeTaskStageLine("\x1b]0;title\x07curl -H \"Authorization: Bearer sk-abc1234567890123\" https://alice:topsecret@example.com/repo?clientKey=abc123 http://10.0.0.5:8080 C:/Users/demo/secret.txt \\\\filesrv\\share\\secret.txt")
		for _, bad := range []string{"sk-abc1234567890123", "topsecret", "abc123", "10.0.0.5", "C:/Users/demo", "filesrv"} {
			if strings.Contains(got, bad) {
				t.Fatalf("sanitizeTaskStageLine leaked %q in %q", bad, got)
			}
		}
	})

	t.Run("negative_cases_and_large_cr_progress_log", func(t *testing.T) {
		// Directory/argument names mentioning build tools must not misclassify ordinary shell commands.
		if k, _ := classifyBgTaskKind("run_command", `git -C D:\src\winbuild status`, "Check repo"); k != "shell" {
			t.Fatalf("expected shell for git -C winbuild path, got %q", k)
		}
		if k, _ := classifyBgTaskKind("run_command", `cd /opt/rbuild && ls`, "List dir"); k != "shell" {
			t.Fatalf("expected shell for cd /opt/rbuild, got %q", k)
		}
		// Generic shell log containing "multibuild" must not flip to ibuild.
		if k, _ := inferBgTaskKindAndStage("shell", "running multibuild check\nok"); k != "shell" {
			t.Fatalf("expected shell for multibuild log, got %q", k)
		}
		// Winbuild test stdout containing "TestFallback" must not override WINBUILD_EVENT:STARTED.
		if _, st := inferBgTaskKindAndStage("winbuild", "WINBUILD_EVENT:STARTED id=job_1\n=== RUN TestFallback\n--- PASS: TestFallback"); st != "远端编译中" {
			t.Fatalf("expected 远端编译中 despite TestFallback stdout, got %q", st)
		}
		// Bare \r progress bar picks the latest segment; activeTasksSig ignores noisy shell stage.
		if _, st := inferBgTaskKindAndStage("shell", "0% downloading...\r50% downloading...\r100% done"); st != "100% done" {
			t.Fatalf("expected latest CR progress segment '100%% done', got %q", st)
		}
		s1 := activeTasksSig([]AgyTaskSummary{{TaskID: "task-1", Kind: "shell", Stage: "line 1"}})
		s2 := activeTasksSig([]AgyTaskSummary{{TaskID: "task-1", Kind: "shell", Stage: "line 2"}})
		if s1 != s2 {
			t.Fatalf("activeTasksSig must not churn on generic shell stage changes: %q vs %q", s1, s2)
		}
		// >4KB log tail drops leading partial line cleanly and stays valid UTF-8.
		tmpLog := filepath.Join(t.TempDir(), "big.log")
		var sb strings.Builder
		for i := 0; i < 300; i++ {
			sb.WriteString("中文历史日志行内容填充用于超过4KB边界\n")
		}
		sb.WriteString("RBUILD_EVENT:STARTED pid=99 slot=demo\n")
		if err := os.WriteFile(tmpLog, []byte(sb.String()), 0o644); err != nil {
			t.Fatalf("write big log: %v", err)
		}
		tail := readTaskLogTail(tmpLog, 4096)
		if tail != "" {
			t.Fatalf("readTaskLogTail must reject log paths outside agyBrainDir, got %q", tail)
		}
		brainLogDir := filepath.Join(agyBrainDir(), "bbbbbbbb-1111-2222-3333-333333333333", ".system_generated", "tasks")
		if err := os.MkdirAll(brainLogDir, 0o755); err != nil {
			t.Fatalf("mkdir brain log dir: %v", err)
		}
		inBrainLog := filepath.Join(brainLogDir, "big.log")
		if err := os.WriteFile(inBrainLog, []byte(sb.String()), 0o644); err != nil {
			t.Fatalf("write in-brain big log: %v", err)
		}
		tail2 := readTaskLogTail(inBrainLog, 4096)
		if k, st := inferBgTaskKindAndStage("shell", tail2); k != "rbuild" || st != "远端编译中" {
			t.Fatalf("expected rbuild/远端编译中 from >4KB tail inside brain dir, got (%q, %q)", k, st)
		}
	})

	t.Run("task_description_redacts_secrets_and_rejects_unc_log_paths", func(t *testing.T) {
		convID := "bbbbbbbb-1111-2222-3333-444444444444"
		nowISO := time.Now().UTC().Format(time.RFC3339)
		writeTestAgyTranscript(t, convID, []string{
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"run_command","args":{"CommandLine":"curl https://user:mysecretpass@example.com/api?clientKey=secret999"}}]}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-30\nTask Description: curl https://user:mysecretpass@example.com/api?clientKey=secret999 C:\\Users\\demo\\a.txt\nLog: file://///evilhost/share/evil.log"}`,
		}, time.Now())

		_, bgTasks, _, _, _ := ts.getActivitySummaryWithTimers(convID)
		active := extractActiveTasks(bgTasks)
		if len(active) != 1 {
			t.Fatalf("expected 1 active task, got %+v", active)
		}
		for _, bad := range []string{"mysecretpass", "secret999", `C:\Users\demo`} {
			if strings.Contains(active[0].Description, bad) {
				t.Fatalf("AgyTaskSummary.Description leaked %q: %q", bad, active[0].Description)
			}
		}
		if len(bgTasks) != 1 || !isPathInsideDir(bgTasks[0].LogPath, agyBrainDir()) {
			t.Fatalf("UNC log path must be rejected and fall back inside agyBrainDir, got %+v", bgTasks)
		}
	})

	t.Run("dismissed_with_filesize_survives_full_parse_seq_upgrade", func(t *testing.T) {
		ds := newDismissedStateStore(16)
		convID := "bbbbbbbb-1111-2222-3333-555555555555"
		ds.DismissWithSize(convID, 0, 0, 600000)
		if !ds.IsDismissedWithSize(convID, 0, 42, 600000) {
			t.Fatalf("dismissed entry with seq=0,fileSize=600000 must stay dismissed when full parse yields seq=42 with unchanged fileSize")
		}
		if ds.IsDismissedWithSize(convID, 0, 43, 600500) {
			t.Fatalf("dismissed entry must invalidate when fileSize grows")
		}
		// Reverse case: dismissed from full parse (seq=42, fileSize=600000) must also invalidate
		// on quick-scan list refresh (curSeq=0) when fileSize grows.
		ds.DismissWithSize(convID, 0, 42, 600000)
		if !ds.IsDismissedWithSize(convID, 0, 0, 600000) {
			t.Fatalf("dismissed entry with seq=42,fileSize=600000 must stay dismissed on quick-scan with same fileSize")
		}
		if ds.IsDismissedWithSize(convID, 0, 0, 600500) {
			t.Fatalf("dismissed entry with seq=42,fileSize=600000 must invalidate on quick-scan when fileSize grows")
		}
	})
}

func TestListLiveTabsOnlyPreservesRunningSubagentAndTranscriptState(t *testing.T) {
	setupIsolatedBrainEnv(t)

	pid := uint32(os.Getpid())
	startedAt := time.Now().Truncate(time.Second)
	info := SessionInfo{
		PID:       pid,
		Title:     "UI/UX 设计",
		Cwd:       `D:\src\iflyterm`,
		StartedAt: startedAt,
	}
	infoBytes, err := json.Marshal(info)
	if err != nil {
		t.Fatalf("marshal SessionInfo: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				if typ, _, rerr := readFrame(c); rerr == nil && typ == msgInfoReq {
					_ = writeFrame(c, msgInfoResp, infoBytes)
				}
			}(conn)
		}
	}()

	sp, err := writeSessionFile(SessionFile{
		PID:       pid,
		Addr:      ln.Addr().String(),
		Token:     "tok",
		Title:     info.Title,
		Cwd:       info.Cwd,
		StartedAt: startedAt,
	})
	if err != nil {
		t.Fatalf("writeSessionFile: %v", err)
	}
	defer os.Remove(sp)

	rootConvID := "18275002-20e5-4d81-b5cd-64dc055f9f27"
	subConvID := "d2678adf-1e96-4a94-ab39-6195428f90b9"
	nowISO := time.Now().UTC().Format(time.RFC3339)

	// Main transcript finished its turn (idle) and hook reported idle, while child subagent is actively running.
	// Note: main agy transcripts start at step_index=0 (step_index>0 on line 1 marks a side-thread/subagent).
	writeTestAgyTranscript(t, rootConvID, []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + nowISO + `","content":"评审 UI"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"已派出子代理","tool_calls":[{"name":"invoke_subagent","args":{"Role":"UI Reviewer","TypeName":"research"}}]}`,
		`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"` + nowISO + `","content":"Created the following subagent:\n{\"conversationId\":\"` + subConvID + `\"}"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"等待子代理结果"}`,
	}, time.Now())
	writeTestAgyTranscript(t, subConvID, []string{
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"` + nowISO + `","content":"[Message] sender=` + rootConvID + ` content=review"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"` + nowISO + `","content":"checking files"}`,
	}, time.Now())

	mgr := newAgyManager()
	mgr.telemetry = newTelemetryStore()
	mgr.setBinding(agyBinding{
		WTPID:            pid,
		AgentPID:         pid,
		SessionStartedAt: startedAt,
		ConversationID:   rootConvID,
		Provider:         providerAgy,
		Source:           "hook",
		RunState:         stateIdle,
		UpdatedAt:        time.Now(),
	})

	tabs := mgr.listLiveTabsOnly(nil)
	var got *AgyTabSummary
	for i := range tabs {
		if tabs[i].WTPID == pid {
			got = &tabs[i]
			break
		}
	}
	if got == nil {
		t.Fatalf("expected live tab for pid=%d", pid)
	}
	if got.RunState != stateRunning || got.StateSeq <= 0 {
		t.Fatalf("listLiveTabsOnly must stay running with StateSeq>0 while subagent runs (no running<->idle oscillation), got RunState=%q StateSeq=%d", got.RunState, got.StateSeq)
	}

	// Once subagent finishes, listLiveTabsOnly must promptly settle back to idle with StateSeq>0.
	writeTestAgyTranscript(t, subConvID, []string{
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"` + nowISO + `","content":"[Message] sender=` + rootConvID + ` content=review"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"all done"}`,
	}, time.Now().Add(time.Second))

	tabsAfter := mgr.listLiveTabsOnly(nil)
	var gotAfter *AgyTabSummary
	for i := range tabsAfter {
		if tabsAfter[i].WTPID == pid {
			gotAfter = &tabsAfter[i]
			break
		}
	}
	if gotAfter == nil {
		t.Fatalf("expected live tab after subagent done")
	}
	if gotAfter.RunState != stateIdle || gotAfter.StateSeq <= 0 {
		t.Fatalf("listLiveTabsOnly must settle to idle with StateSeq>0 once subagent finishes, got RunState=%q StateSeq=%d", gotAfter.RunState, gotAfter.StateSeq)
	}

	// Lightweight path (used by send-time alias resolution) must skip transcript/telemetry hydration.
	lightTabs := mgr.listLiveTabsLightweight(nil)
	for _, lt := range lightTabs {
		if lt.WTPID == pid {
			if lt.StateSeq != 0 || len(lt.ActiveTasks) != 0 || len(lt.ActiveTimers) != 0 {
				t.Fatalf("listLiveTabsLightweight must stay unhydrated, got StateSeq=%d tasks=%d timers=%d", lt.StateSeq, len(lt.ActiveTasks), len(lt.ActiveTimers))
			}
		}
	}

	// Active timer in root transcript must appear in listLiveTabsOnly and promote state to waiting.
	tp := writeTestAgyTranscript(t, rootConvID, []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + nowISO + `","content":"5分钟后检查"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"schedule","args":{"DurationSeconds":300,"Prompt":"检查构建"}}]}`,
		`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + rootConvID + `/task-9\nTask Description: 检查构建"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"已设好定时检查。"}`,
	}, time.Now().Add(2*time.Second))
	timerTabs := mgr.listLiveTabsOnly(nil)
	var gotTimer *AgyTabSummary
	for i := range timerTabs {
		if timerTabs[i].WTPID == pid {
			gotTimer = &timerTabs[i]
			break
		}
	}
	if gotTimer == nil || gotTimer.RunState != stateWaiting || len(gotTimer.ActiveTimers) != 1 {
		t.Fatalf("listLiveTabsOnly must surface waiting timer state, got %+v", gotTimer)
	}

	// Dismissed needs_review with fileSize stays idle until transcript grows.
	tp = writeTestAgyTranscript(t, rootConvID, []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + nowISO + `","content":"怎么选"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"目前有两种方案：\n方案 A：保留原接口\n方案 B：升级新接口\n请确认你倾向选哪个方案？"}`,
	}, time.Now().Add(3*time.Second))
	fi, serr := os.Stat(tp)
	if serr != nil {
		t.Fatalf("stat transcript: %v", serr)
	}
	mgr.dismissSessionStateWithSize(rootConvID, pid, 1, fi.Size())
	dismissedTabs := mgr.listLiveTabsOnly(nil)
	for _, dt := range dismissedTabs {
		if dt.WTPID == pid && (dt.RunState != stateIdle || dt.ReviewKind != "" || dt.ReviewTargetSeq != 0) {
			t.Fatalf("dismissed needs_review must stay idle with cleared review fields in listLiveTabsOnly, got %+v", dt)
		}
	}
}

func TestNaturalLanguageNeedsReviewTightenedPrecision(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{
			name: "neg_step958_bare_paiban_in_numbered_report",
			text: "本轮架构定稿进展如下：\n1. 完成服务端状态融合与优先级重构\n2. 同步 Web 端引导条与一键定位契约\n3. 补齐 Android 端弹窗防冲突逻辑\n4. 支持用户随时插话、拍板或 @指定席位 追问续开下一轮",
			want: false,
		},
		{
			name: "neg_five_plus_numbered_list_item_containing_strong_cue",
			text: "本次迭代完成以下 5 项能力：\n1. 更新配置加载\n2. 优化错误日志\n3. 修复并发竞态\n4. 增加指标监控\n5. 新增「请拍板」按钮与状态展示",
			want: false,
		},
		{
			name: "neg_indented_continuation_spaces_and_tabs_in_list_item",
			text: "已梳理以下改动项：\n1. 优化会话列表\n   这里支持请拍板怎么选的快捷入口。\n2. 清理历史缓存\n\t等你确认后自动归档旧文件。",
			want: false,
		},
		{
			name: "neg_named_options_with_generic_receipt_no_question_mark",
			text: "方案 A：纯内存缓存\n方案 B：持久化落盘\n以上对比已同步文档，请确认收悉。",
			want: false,
		},
		{
			name: "neg_numbered_list_with_generic_receipt_no_question_mark",
			text: "1. 修改了服务端接口\n2. 补充了单元测试\n以上改动已合入，请确认收悉。",
			want: false,
		},
		{
			name: "neg_en_named_options_generic_confirm_no_question_mark",
			text: "Option A: Memory cache\nOption B: Disk cache\nSummary uploaded to wiki, please confirm receipt.",
			want: false,
		},
		{
			name: "neg_chinese_and_circle_list_items_with_cue_inside_item",
			text: "功能清单：\n一、支持自动重连\n二、新增「请拍板」快捷按钮\n① 兼容旧版本\n⑤ 新增请拍板弹窗",
			want: false,
		},
		{
			name: "neg_declarative_no_list_no_question_mark",
			text: "本次已完成代码评审，需要你拍板的内容已写入会议纪要。",
			want: false,
		},
		{
			name: "pos_bold_closing_line_not_treated_as_unordered_bullet",
			text: "方案 A：原地增量更新\n方案 B：重建索引表\n**请拍板**：采用哪种方式。",
			want: true,
		},
		{
			name: "pos_closing_line_mentioning_option_names_not_swallowed",
			text: "方案 A：保留旧接口\n方案 B：切换新协议\n请确认选择方案 A 还是方案 B。",
			want: true,
		},
		{
			name: "pos_blank_line_breaks_indented_continuation_into_real_closing",
			text: "1. 方案一：立即上线\n   附带灰度回滚开关\n2. 方案二：延期一周\n\n  你倾向采用哪种方式？",
			want: true,
		},
		{
			name: "pos_unordered_markdown_options_with_strong_direct_ask",
			text: "- **Option A**: Keep legacy payload\n- **Option B**: Switch to v2 payload\nPlease confirm which option you prefer.",
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := detectNaturalLanguageNeedsReview(tc.text); got != tc.want {
				t.Fatalf("detectNaturalLanguageNeedsReview(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

func TestVoicePushDetectMainReplyDecisionAligned(t *testing.T) {
	// 1. Bare "拍板" / "决定" / "是否需要" / "请确认收悉" in ordinary reports MUST NOT trigger hasDecision.
	negTexts := []string{
		"进展汇报：\n1. 完成服务端改动\n2. 支持用户随时插话、拍板或 @指定席位 追问续开下一轮",
		"已完成部署，团队已决定沿用当前方案，请确认收悉。",
		"修复了缓存问题，是否需要后续优化已记入 backlog。",
		"已更新示例：\n```text\n方案 A：内存\n方案 B：落盘\n请确认选哪个？\n```\n文档已提交。",
	}
	for _, txt := range negTexts {
		if detectMainReplyDecision(txt, stateIdle, "", nil) {
			t.Fatalf("detectMainReplyDecision falsely flagged non-decision text: %q", txt)
		}
	}

	// 2. Real decision prompt (raw text with newlines), needs_review state, or structured questions MUST return true.
	if !detectMainReplyDecision("方案 A：快\n方案 B：稳\n请确认选择方案 A 还是方案 B。", stateIdle, "", nil) {
		t.Fatalf("expected true for real multi-option decision text")
	}
	if !detectMainReplyDecision("普通文本", stateNeedsReview, reasonPermissionReview, nil) {
		t.Fatalf("expected true when runState == needs_review")
	}
	if !detectMainReplyDecision("普通文本", stateIdle, "", []AgyQuestion{{Question: "选哪一个？"}}) {
		t.Fatalf("expected true when structured questions are present")
	}
}

func TestResolveSessionStateReviewKindPriorityAndTargetSeq(t *testing.T) {
	// 1. auth_prompt beats everything and never sets ReviewTargetSeq.
	svAuth := resolveSessionState(sessionStateInputs{
		TranscriptState:  stateNeedsReview,
		TranscriptReason: reasonQuestionSelect,
		StateSeq:         12,
		ReviewTargetSeq:  10,
		HookState:        stateNeedsReview,
		HookReason:       reasonPermissionReview,
		AuthPrompt:       &PendingAuthPrompt{Kind: "tui_confirm"},
		Dismissed:        true,
	})
	if svAuth.State != stateNeedsReview || svAuth.ReviewKind != reviewKindAuthPrompt || svAuth.ReviewTargetSeq != 0 || svAuth.Reason != reasonDirTrust {
		t.Fatalf("auth_prompt precedence failed: %+v", svAuth)
	}

	// 2. Structured question card beats concurrent permission_hook (e.g. Claude AskUserQuestion + elicitation_dialog).
	svQ := resolveSessionState(sessionStateInputs{
		TranscriptState:  stateNeedsReview,
		TranscriptReason: reasonQuestionSelect,
		StateSeq:         15,
		ReviewTargetSeq:  11,
		HookState:        stateNeedsReview,
		HookReason:       reasonPermissionReview,
	})
	if svQ.State != stateNeedsReview || svQ.ReviewKind != reviewKindQuestion || svQ.Reason != reasonQuestionSelect || svQ.ReviewTargetSeq != 11 {
		t.Fatalf("question should beat permission_hook with exact seq=11, got %+v", svQ)
	}

	// 3. Structured plan_review beats concurrent permission_hook and falls back to StateSeq if ReviewTargetSeq==0.
	svPlan := resolveSessionState(sessionStateInputs{
		TranscriptState:  stateNeedsReview,
		TranscriptReason: reasonPlanReview,
		StateSeq:         9,
		ReviewTargetSeq:  0,
		HookState:        stateNeedsReview,
		HookReason:       reasonPermissionReview,
	})
	if svPlan.State != stateNeedsReview || svPlan.ReviewKind != reviewKindPlanReview || svPlan.Reason != reasonPlanReview || svPlan.ReviewTargetSeq != 9 {
		t.Fatalf("plan_review should beat permission_hook with fallback seq=9, got %+v", svPlan)
	}

	// 4. Pure permission_hook (no structured transcript card) yields permission_hook + ReviewTargetSeq=0.
	svHook := resolveSessionState(sessionStateInputs{
		TranscriptState:  stateNeedsReview,
		TranscriptReason: reasonDecisionPending,
		StateSeq:         6,
		ReviewTargetSeq:  6,
		HookState:        stateNeedsReview,
		HookReason:       reasonPermissionReview,
	})
	if svHook.State != stateNeedsReview || svHook.ReviewKind != reviewKindPermissionHook || svHook.ReviewTargetSeq != 0 {
		t.Fatalf("permission_hook should beat NL decision_text with ReviewTargetSeq=0, got %+v", svHook)
	}

	// 5. NL decision_text only fires when idle, yielding decision_text + exact ReviewTargetSeq.
	svNL := resolveSessionState(sessionStateInputs{
		TranscriptState:  stateNeedsReview,
		TranscriptReason: reasonDecisionPending,
		StateSeq:         8,
		ReviewTargetSeq:  7,
	})
	if svNL.State != stateNeedsReview || svNL.ReviewKind != reviewKindDecisionText || svNL.ReviewTargetSeq != 7 {
		t.Fatalf("decision_text failed: %+v", svNL)
	}

	// 6. AStudio approval/question MUST NEVER fall back to StateSeq (sc.Revision).
	svAStudio := resolveSessionState(sessionStateInputs{
		TranscriptState:  stateNeedsReview,
		TranscriptReason: "approval",
		StateSeq:         98765,
		ReviewTargetSeq:  0,
	})
	if svAStudio.State != stateNeedsReview || svAStudio.ReviewKind != reviewKindQuestion || svAStudio.ReviewTargetSeq != 0 {
		t.Fatalf("AStudio approval must map to reviewKindQuestion and NEVER fall back to StateSeq=98765, got %+v", svAStudio)
	}
	svAStudioLoaded := resolveSessionState(sessionStateInputs{
		TranscriptState:  stateNeedsReview,
		TranscriptReason: "question",
		StateSeq:         98765,
		ReviewTargetSeq:  4,
	})
	if svAStudioLoaded.ReviewKind != reviewKindQuestion || svAStudioLoaded.ReviewTargetSeq != 4 {
		t.Fatalf("AStudio question should preserve exact ReviewTargetSeq=4, got %+v", svAStudioLoaded)
	}

	// 7. Non-needs_review (dismissed / running / error / waiting / idle) MUST have empty ReviewKind and ReviewTargetSeq=0.
	svDismissed := resolveSessionState(sessionStateInputs{
		TranscriptState:  stateNeedsReview,
		TranscriptReason: reasonDecisionPending,
		StateSeq:         8,
		ReviewTargetSeq:  8,
		Dismissed:        true,
	})
	if svDismissed.State != stateIdle || svDismissed.ReviewKind != "" || svDismissed.ReviewTargetSeq != 0 {
		t.Fatalf("dismissed session must clear review fields, got %+v", svDismissed)
	}
	svRunning := resolveSessionState(sessionStateInputs{
		TranscriptState:  stateNeedsReview,
		TranscriptReason: reasonDecisionPending,
		StateSeq:         8,
		ReviewTargetSeq:  8,
		HookState:        stateRunning,
	})
	if svRunning.State != stateRunning || svRunning.ReviewKind != "" || svRunning.ReviewTargetSeq != 0 {
		t.Fatalf("running session must clear review fields, got %+v", svRunning)
	}
}

func TestDeriveRichRunStateDetailAnd24hTTLZeroesReviewFields(t *testing.T) {
	now := time.Now()

	// ask_question running tool at seq=5 -> exact reviewTargetSeq=5
	itemsQ := []AgyChatItem{
		{Seq: 1, Role: "user", Content: "hi", Status: "done"},
		{Seq: 5, Role: "tool", Status: "running", Tools: []AgyChatTool{{Name: "ask_question", Status: "running"}}, Questions: []AgyQuestion{{Question: "A or B?"}}},
	}
	st, r, seq := deriveRichRunStateDetail(itemsQ, stateRunning, now)
	if st != stateNeedsReview || r != reasonQuestionSelect || seq != 5 {
		t.Fatalf("ask_question detail got (%q, %q, %d), want (needs_review, 问题选择, 5)", st, r, seq)
	}

	// ExitPlanMode running tool at seq=6 -> exact reviewTargetSeq=6
	itemsPlan := []AgyChatItem{
		{Seq: 1, Role: "user", Content: "plan", Status: "done"},
		{Seq: 6, Role: "tool", Status: "running", Tools: []AgyChatTool{{Name: "ExitPlanMode", Status: "running"}}},
	}
	st, r, seq = deriveRichRunStateDetail(itemsPlan, stateRunning, now)
	if st != stateNeedsReview || r != reasonPlanReview || seq != 6 {
		t.Fatalf("ExitPlanMode detail got (%q, %q, %d), want (needs_review, 计划审批, 6)", st, r, seq)
	}

	// Cache hit + 24h TTL expiry zeroes reviewTargetSeq and ReviewKind cleanly.
	setupIsolatedBrainEnv(t)
	mgr := newAgyManager()
	convID := "12345678-2222-3333-4444-555555555555"
	tp := writeTestAgyTranscript(t, convID, []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","content":"选方案"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","content":"方案 A：快\n方案 B：稳\n请确认选择方案 A 还是方案 B。"}`,
	}, now.Add(-1*time.Hour))

	parsed1, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("getParsedTranscript #1: %v", err)
	}
	if parsed1.runState != stateNeedsReview || parsed1.reviewTargetSeq != 1 {
		t.Fatalf("expected needs_review with reviewTargetSeq=1, got (%q, %d)", parsed1.runState, parsed1.reviewTargetSeq)
	}

	// Expire transcript beyond 24h; simulate stale cache entry with old modNano so cache-hit cutoff path executes!
	expired := now.Add(-26 * time.Hour)
	if err := os.Chtimes(tp, expired, expired); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(tp)
	if err != nil {
		t.Fatal(err)
	}
	mgr.mu.Lock()
	c := mgr.transcriptCache[convID]
	c.modNano = fi.ModTime().UnixNano()
	mgr.transcriptCache[convID] = c
	mc := mgr.metaCache[convID]
	mc.modNano = fi.ModTime().UnixNano()
	mgr.metaCache[convID] = mc
	mgr.mu.Unlock()

	parsedExpired, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("getParsedTranscript expired: %v", err)
	}
	if parsedExpired.runState != stateIdle || parsedExpired.stateReason != "" || parsedExpired.reviewTargetSeq != 0 {
		t.Fatalf("expired transcript cache hit must zero reviewTargetSeq, got state=%q reason=%q targetSeq=%d", parsedExpired.runState, parsedExpired.stateReason, parsedExpired.reviewTargetSeq)
	}

	metaExpired := mgr.summarizeConversationMetaCached(convID, fi)
	if metaExpired.RunState != stateIdle || metaExpired.StateReason != "" || metaExpired.ReviewKind != "" || metaExpired.ReviewTargetSeq != 0 {
		t.Fatalf("expired meta cache hit must zero ReviewKind & ReviewTargetSeq, got %+v", metaExpired)
	}
}

func TestAStudioReviewKindAndTargetSeqNeverUsesRevision(t *testing.T) {
	setupIsolatedBrainEnv(t)

	am := newAStudioManager(nil, nil)
	am.mu.Lock()
	am.desktopOnline = true
	am.pidBySession["sess-loaded"] = astudioVirtualPIDMin + 1
	am.pidBySession["sess-unloaded"] = astudioVirtualPIDMin + 2
	am.pidBySession["sess-idle"] = astudioVirtualPIDMin + 3
	am.sessions["sess-loaded"] = &astudioSessionCache{
		Summary: astudioSessionSummaryWire{
			ID:                  "sess-loaded",
			Title:               "Loaded Approval",
			HasPendingApprovals: true,
			UpdatedAt:           time.Now().UTC().Format(time.RFC3339),
		},
		Turns: []astudioTurnWire{{
			TurnID: "turn-1",
			State:  "waiting",
			Messages: []astudioMessageWire{
				{ID: "m1", Role: "user", Text: "run tool"},
				{ID: "m2", Role: "assistant", Text: "requesting approval"},
			},
		}},
		WaitingItems: []astudioWaitingItemWire{{
			WaitingItemID: "w-1",
			Kind:          "approval",
			Title:         "Run command",
		}},
		Revision: 98765,
	}
	am.sessions["sess-unloaded"] = &astudioSessionCache{
		Summary: astudioSessionSummaryWire{
			ID:                  "sess-unloaded",
			Title:               "Unloaded Approval",
			HasPendingApprovals: true,
			UpdatedAt:           time.Now().UTC().Format(time.RFC3339),
		},
		Revision: 54321,
	}
	am.sessions["sess-idle"] = &astudioSessionCache{
		Summary: astudioSessionSummaryWire{
			ID:        "sess-idle",
			Title:     "Idle Session",
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		},
		Revision: 11111,
	}
	am.mu.Unlock()

	tabs, convs := am.ListTabsAndConversations()
	tabByConv := map[string]AgyTabSummary{}
	for _, tb := range tabs {
		tabByConv[tb.ConversationID] = tb
	}
	convByID := map[string]AgyConversationSummary{}
	for _, cv := range convs {
		convByID[cv.ConversationID] = cv
	}

	// Loaded approval: review_kind=question, review_target_seq=2 (NOT 98765!).
	tbLoaded := tabByConv["astudio:sess-loaded"]
	if tbLoaded.RunState != stateNeedsReview || tbLoaded.ReviewKind != reviewKindQuestion || tbLoaded.ReviewTargetSeq != 2 {
		t.Fatalf("loaded AStudio tab expected question/targetSeq=2 (never revision 98765), got %+v", tbLoaded)
	}
	cvLoaded := convByID["astudio:sess-loaded"]
	if cvLoaded.ReviewKind != reviewKindQuestion || cvLoaded.ReviewTargetSeq != 2 {
		t.Fatalf("loaded AStudio conv expected question/targetSeq=2, got %+v", cvLoaded)
	}

	// Unloaded approval: review_kind=question, review_target_seq=0 (NEVER 54321!).
	tbUnloaded := tabByConv["astudio:sess-unloaded"]
	if tbUnloaded.ReviewKind != reviewKindQuestion || tbUnloaded.ReviewTargetSeq != 0 {
		t.Fatalf("unloaded AStudio tab expected question/targetSeq=0 (never revision 54321), got %+v", tbUnloaded)
	}

	// Idle AStudio: empty review_kind & 0 review_target_seq.
	tbIdle := tabByConv["astudio:sess-idle"]
	if tbIdle.ReviewKind != "" || tbIdle.ReviewTargetSeq != 0 {
		t.Fatalf("idle AStudio tab must omit review fields, got %+v", tbIdle)
	}

	// GetTranscript verifies ct.reviewTargetSeq == 2 and ct.stateSeq == 98765.
	ct, pq, _, err := am.GetTranscript("sess-loaded")
	if err != nil {
		t.Fatalf("GetTranscript: %v", err)
	}
	if ct.reviewTargetSeq != 2 || pq == nil || pq.Seq != 2 || ct.stateSeq != 98765 {
		t.Fatalf("GetTranscript mismatch: reviewTargetSeq=%d pq=%+v stateSeq=%d", ct.reviewTargetSeq, pq, ct.stateSeq)
	}

	// HTTP /api/agy/chat & WS /ws/agy/chat for AStudio emit review_kind="question" and review_target_seq=2.
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(t.Context(), mux, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "" })
	mgr.astudio = am

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id=astudio:sess-loaded", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/agy/chat astudio status=%d body=%s", rec.Code, rec.Body.String())
	}
	var httpDoc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &httpDoc); err != nil {
		t.Fatal(err)
	}
	if httpDoc["review_kind"] != reviewKindQuestion || int(httpDoc["review_target_seq"].(float64)) != 2 {
		t.Fatalf("HTTP AStudio chat expected review_kind=question review_target_seq=2, got %+v", httpDoc)
	}

	srv := httptest.NewServer(mux)
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agy/chat?conversation_id=astudio:sess-loaded"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial astudio failed: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")
	_, rawWS, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("ws read astudio snapshot failed: %v", err)
	}
	var wsDoc map[string]any
	if err := json.Unmarshal(rawWS, &wsDoc); err != nil {
		t.Fatal(err)
	}
	if wsDoc["review_kind"] != reviewKindQuestion || int(wsDoc["review_target_seq"].(float64)) != 2 {
		t.Fatalf("WS AStudio snapshot expected review_kind=question review_target_seq=2, got %+v", wsDoc)
	}
}

func TestHTTPThreeBranchesDismissAndWSFourBranchesCurHash(t *testing.T) {
	setupIsolatedBrainEnv(t)

	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(t.Context(), mux, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "" })

	selfPID := uint32(os.Getpid())
	now := time.Now().Truncate(time.Second)
	info := SessionInfo{
		PID:       selfPID,
		Title:     "review-tab",
		Cwd:       t.TempDir(),
		StartedAt: now,
	}
	infoBytes, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				if typ, _, rerr := readFrame(c); rerr == nil && typ == msgInfoReq {
					_ = writeFrame(c, msgInfoResp, infoBytes)
				}
			}(conn)
		}
	}()
	sp, err := writeSessionFile(SessionFile{
		PID:       selfPID,
		Addr:      ln.Addr().String(),
		Token:     "tok",
		Title:     info.Title,
		Shell:     "pwsh",
		Cwd:       info.Cwd,
		StartedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(sp)

	// HTTP Branch 1: unbound/fresh tab (Cleared=true, Source="new") with active auth prompt -> review_kind=auth_prompt, review_target_seq omitted.
	setClearedNewTab := func() {
		mgr.mu.Lock()
		mgr.bindingsByWT[selfPID] = agyBinding{
			WTPID:            selfPID,
			AgentPID:         selfPID,
			SessionStartedAt: now,
			Provider:         providerAgy,
			Source:           "new",
			Cleared:          true,
			ClearedAt:        now,
			UpdatedAt:        now,
		}
		mgr.mu.Unlock()
	}
	setClearedNewTab()
	if opened := mgr.authPrompts.OpenBrokerEvent(selfPID, PendingAuthPrompt{
		Kind:       "pty_secret",
		Title:      "请输入密码",
		SourceHint: "Password:",
		EchoState:  "disabled",
	}); opened == nil {
		t.Fatalf("OpenBrokerEvent pty_secret returned nil")
	}
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/agy/chat?pid=%d", selfPID), nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("branch1 status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	var doc1 map[string]any
	if err := json.Unmarshal(rec1.Body.Bytes(), &doc1); err != nil {
		t.Fatal(err)
	}
	if doc1["review_kind"] != reviewKindAuthPrompt {
		t.Fatalf("branch1 expected review_kind=auth_prompt, got %+v", doc1)
	}
	if _, hasTarget := doc1["review_target_seq"]; hasTarget {
		t.Fatalf("branch1 auth_prompt must omit review_target_seq, got %v", doc1["review_target_seq"])
	}

	// Dismiss endpoint when auth_prompt is active must still return review_kind=auth_prompt.
	dismissAuthBody, _ := json.Marshal(map[string]any{"wt_pid": selfPID})
	recDismissAuth := httptest.NewRecorder()
	mux.ServeHTTP(recDismissAuth, httptest.NewRequest(http.MethodPost, "/api/agy/state/dismiss", bytes.NewReader(dismissAuthBody)))
	var dAuthDoc map[string]any
	_ = json.Unmarshal(recDismissAuth.Body.Bytes(), &dAuthDoc)
	if dAuthDoc["run_state"] != stateNeedsReview || dAuthDoc["review_kind"] != reviewKindAuthPrompt {
		t.Fatalf("dismiss with active auth_prompt must retain review_kind=auth_prompt, got %+v", dAuthDoc)
	}
	mgr.authPrompts.ClearBrokerEvent(selfPID)
	mgr.dismissed.Clear("", selfPID)

	// HTTP Branch 2: fresh bound conversation with no transcript on disk + permission_hook -> review_kind=permission_hook.
	freshConvID := "aaaaaaaa-0000-4000-8000-000000000099"
	mgr.setBinding(agyBinding{
		WTPID:            selfPID,
		SessionStartedAt: now,
		Provider:         providerAgy,
		ConversationID:   freshConvID,
		Source:           "hook",
		RunState:         stateNeedsReview,
		StateReason:      reasonPermissionReview,
		UpdatedAt:        now,
	})
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+freshConvID, nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("branch2 status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var doc2 map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &doc2); err != nil {
		t.Fatal(err)
	}
	if doc2["review_kind"] != reviewKindPermissionHook {
		t.Fatalf("branch2 expected review_kind=permission_hook, got %+v", doc2)
	}
	if _, hasTarget := doc2["review_target_seq"]; hasTarget {
		t.Fatalf("branch2 permission_hook must omit review_target_seq, got %v", doc2["review_target_seq"])
	}

	// HTTP Branch 3: normal transcript with decision_text at seq=2.
	convID := "bbbbbbbb-0000-4000-8000-000000000088"
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","content":"评估两个方案"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","content":"方案 A：快\n方案 B：稳\n请确认选择方案 A 还是方案 B。"}`,
	}, now)
	mgr.setBinding(agyBinding{
		WTPID:            selfPID,
		SessionStartedAt: now,
		Provider:         providerAgy,
		ConversationID:   convID,
		Source:           "hook",
		RunState:         stateIdle,
		UpdatedAt:        now,
	})

	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+convID, nil))
	var doc3 map[string]any
	_ = json.Unmarshal(rec3.Body.Bytes(), &doc3)
	if doc3["review_kind"] != reviewKindDecisionText || int(doc3["review_target_seq"].(float64)) != 2 {
		t.Fatalf("branch3 expected decision_text/targetSeq=2, got %+v", doc3)
	}

	// /api/agy/conversations returns review_kind & review_target_seq on both tabs and conversations.
	recList := httptest.NewRecorder()
	mux.ServeHTTP(recList, httptest.NewRequest(http.MethodGet, "/api/agy/conversations", nil))
	var listResp struct {
		Tabs          []AgyTabSummary          `json:"tabs"`
		Conversations []AgyConversationSummary `json:"conversations"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	foundConv := false
	for _, c := range listResp.Conversations {
		if c.ConversationID == convID {
			foundConv = true
			if c.ReviewKind != reviewKindDecisionText || c.ReviewTargetSeq != 2 {
				t.Fatalf("conversations[%s] expected decision_text/2, got %+v", convID, c)
			}
		}
	}
	if !foundConv {
		t.Fatalf("conv %s missing from /api/agy/conversations", convID)
	}

	// WS test: verify initial snapshot (decision_text, seq=2), then live transition to permission_hook (same seq=2!)
	// pushes a new frame via curHash + review_kind tracking, then dismiss clears review_kind & review_target_seq!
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

	_, rawInit, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("ws read init failed: %v", err)
	}
	var initFrame map[string]any
	_ = json.Unmarshal(rawInit, &initFrame)
	if initFrame["review_kind"] != reviewKindDecisionText || int(initFrame["review_target_seq"].(float64)) != 2 {
		t.Fatalf("WS init expected decision_text/2, got %+v", initFrame)
	}

	// Trigger PermissionRequest hook while transcript & seq=2 stay identical -> review_kind changes decision_text -> permission_hook!
	mgr.updateHookStateWithMeta(selfPID, 0, convID, "PermissionRequest", "")
	hookFrame := waitWSFrameMatching(t, ctx, conn, func(f map[string]any) bool {
		return f["review_kind"] == reviewKindPermissionHook
	})
	if _, hasTarget := hookFrame["review_target_seq"]; hasTarget {
		t.Fatalf("WS permission_hook frame must omit review_target_seq, got %v", hookFrame["review_target_seq"])
	}

	// Dismiss via HTTP -> WS must push idle frame omitting review_kind & review_target_seq.
	dismissBody, _ := json.Marshal(map[string]any{"conversation_id": convID, "wt_pid": selfPID})
	recD := httptest.NewRecorder()
	mux.ServeHTTP(recD, httptest.NewRequest(http.MethodPost, "/api/agy/state/dismiss", bytes.NewReader(dismissBody)))
	var dDoc map[string]any
	_ = json.Unmarshal(recD.Body.Bytes(), &dDoc)
	if dDoc["run_state"] != stateIdle {
		t.Fatalf("dismiss expected idle, got %+v", dDoc)
	}
	if _, ok := dDoc["review_kind"]; ok {
		t.Fatalf("dismiss idle must omit review_kind, got %+v", dDoc)
	}
	if _, ok := dDoc["review_target_seq"]; ok {
		t.Fatalf("dismiss idle must omit review_target_seq, got %+v", dDoc)
	}
	mgr.notify()
	idleFrame := waitWSFrameMatching(t, ctx, conn, func(f map[string]any) bool {
		return f["run_state"] == stateIdle
	})
	if _, ok := idleFrame["review_kind"]; ok {
		t.Fatalf("WS idle frame must omit review_kind, got %+v", idleFrame)
	}
	if _, ok := idleFrame["review_target_seq"]; ok {
		t.Fatalf("WS idle frame must omit review_target_seq, got %+v", idleFrame)
	}

	// Verify /api/agy/conversations after dismiss also clears historical conv review fields.
	mgr.mu.Lock()
	delete(mgr.bindingsByWT, selfPID)
	mgr.mu.Unlock()
	recListAfter := httptest.NewRecorder()
	mux.ServeHTTP(recListAfter, httptest.NewRequest(http.MethodGet, "/api/agy/conversations", nil))
	var listAfter struct {
		Conversations []AgyConversationSummary `json:"conversations"`
	}
	_ = json.Unmarshal(recListAfter.Body.Bytes(), &listAfter)
	for _, c := range listAfter.Conversations {
		if c.ConversationID == convID && (c.RunState != stateIdle || c.ReviewKind != "" || c.ReviewTargetSeq != 0) {
			t.Fatalf("historical dismissed conv must clear review fields, got %+v", c)
		}
	}

	// WS empty-snapshot branch: unbound/fresh tab transitions idle -> auth_prompt via sendEmptySnapshot.
	setClearedNewTab()
	emptyWSURL := fmt.Sprintf("ws%s/ws/agy/chat?pid=%d", strings.TrimPrefix(srv.URL, "http"), selfPID)
	emptyConn, _, err := websocket.Dial(ctx, emptyWSURL, nil)
	if err != nil {
		t.Fatalf("ws dial empty tab failed: %v", err)
	}
	defer emptyConn.Close(websocket.StatusNormalClosure, "done")

	_, rawEmpty1, err := emptyConn.Read(ctx)
	if err != nil {
		t.Fatalf("ws read empty init failed: %v", err)
	}
	var emptyDoc1 map[string]any
	_ = json.Unmarshal(rawEmpty1, &emptyDoc1)
	if emptyDoc1["run_state"] != stateIdle {
		t.Fatalf("empty WS init expected idle, got %+v", emptyDoc1)
	}
	if _, hasRK := emptyDoc1["review_kind"]; hasRK {
		t.Fatalf("empty WS idle frame must omit review_kind, got %+v", emptyDoc1)
	}

	if opened := mgr.authPrompts.OpenBrokerEvent(selfPID, PendingAuthPrompt{
		Kind:       "pty_secret",
		Title:      "请输入 SSH 密码",
		SourceHint: "Password:",
		EchoState:  "disabled",
	}); opened == nil {
		t.Fatalf("OpenBrokerEvent pty_secret for empty WS returned nil")
	}
	mgr.notify()
	emptyAuthFrame := waitWSFrameMatching(t, ctx, emptyConn, func(f map[string]any) bool {
		return f["review_kind"] == reviewKindAuthPrompt
	})
	if _, hasTarget := emptyAuthFrame["review_target_seq"]; hasTarget {
		t.Fatalf("empty WS auth_prompt must omit review_target_seq, got %+v", emptyAuthFrame)
	}
	mgr.authPrompts.ClearBrokerEvent(selfPID)
}

func TestResolveSessionStateStaleStopHookDoesNotOverrideNewRunningTranscript(t *testing.T) {
	now := time.Now().Truncate(time.Second)

	// 1. Stale Stop hook (HookUpdatedAt < TranscriptModTime) MUST NOT override running transcript
	// even when liveTitle still displays the previous "✦" idle prefix.
	svStale := resolveSessionState(sessionStateInputs{
		TranscriptState:   stateRunning,
		TranscriptModTime: now,
		HookState:         stateIdle,
		HookUpdatedAt:     now.Add(-10 * time.Second),
		LiveTitle:         "✦ Previous turn finished",
	})
	if svStale.State != stateRunning || svStale.MainState != stateRunning {
		t.Fatalf("stale Stop hook (10s older than transcript) must not override running transcript, got %+v", svStale)
	}

	// 2. Fresh Stop hook (HookUpdatedAt >= TranscriptModTime) DOES override running transcript to idle.
	svFresh := resolveSessionState(sessionStateInputs{
		TranscriptState:   stateRunning,
		TranscriptModTime: now.Add(-2 * time.Second),
		HookState:         stateIdle,
		HookUpdatedAt:     now,
		LiveTitle:         "✦ Current turn finished",
	})
	if svFresh.State != stateIdle || svFresh.MainState != stateIdle {
		t.Fatalf("fresh Stop hook (newer than transcript) must resolve idle, got %+v", svFresh)
	}

	// 3. Sub-second flush jitter (<= 1s tolerance, e.g. 300ms) still resolves idle,
	// while cross-turn gap (> 1s, e.g. 5s) blocks the stale Stop hook.
	svJitter := resolveSessionState(sessionStateInputs{
		TranscriptState:   stateRunning,
		TranscriptModTime: now,
		HookState:         stateIdle,
		HookUpdatedAt:     now.Add(-300 * time.Millisecond),
		LiveTitle:         "✦ Flush jitter",
	})
	if svJitter.State != stateIdle || svJitter.MainState != stateIdle {
		t.Fatalf("sub-second Stop hook jitter (300ms <= 1s tolerance) must resolve idle, got %+v", svJitter)
	}
	svCrossTurn := resolveSessionState(sessionStateInputs{
		TranscriptState:   stateRunning,
		TranscriptModTime: now,
		HookState:         stateIdle,
		HookUpdatedAt:     now.Add(-5 * time.Second),
		LiveTitle:         "✦ Previous turn",
	})
	if svCrossTurn.State != stateRunning || svCrossTurn.MainState != stateRunning {
		t.Fatalf("cross-turn Stop hook (5s > 1s tolerance) must stay running, got %+v", svCrossTurn)
	}

	// 3b. Equal timestamps (same second) also allow fresh Stop hook to resolve idle.
	svEqual := resolveSessionState(sessionStateInputs{
		TranscriptState:   stateRunning,
		TranscriptModTime: now,
		HookState:         stateIdle,
		HookUpdatedAt:     now,
		LiveTitle:         "✦ Finished",
	})
	if svEqual.State != stateIdle || svEqual.MainState != stateIdle {
		t.Fatalf("equal timestamp Stop hook must resolve idle, got %+v", svEqual)
	}

	// 4. Zero timestamps preserve backward-compatible legacy behavior (idle).
	svLegacy := resolveSessionState(sessionStateInputs{
		TranscriptState: stateRunning,
		HookState:       stateIdle,
		LiveTitle:       "✦ Finished",
	})
	if svLegacy.State != stateIdle || svLegacy.MainState != stateIdle {
		t.Fatalf("zero timestamps must preserve legacy idle override, got %+v", svLegacy)
	}

	// 5. RetryExhausted check also respects stale Stop hook (active running turn wins over retry_exhausted).
	svRetry := resolveSessionState(sessionStateInputs{
		TranscriptState:   stateRunning,
		TranscriptModTime: now,
		HookState:         stateIdle,
		HookUpdatedAt:     now.Add(-8 * time.Second),
		LiveTitle:         "✦ Stale title",
		RetryExhausted:    true,
	})
	if svRetry.State != stateRunning || svRetry.MainState != stateRunning {
		t.Fatalf("running transcript with stale Stop hook must beat RetryExhausted, got %+v", svRetry)
	}

	// 6. End-to-end agyManager + inspectLocalPeerMainBusy:
	// Previous turn Stop hook at T-10s -> new USER_INPUT written to transcript.jsonl at T ->
	// PreInvocation delayed -> liveTitle still "✦ ..." -> must report running & busy!
	setupIsolatedBrainEnv(t)
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	convID := "88888888-2222-3333-4444-999999999999"
	livePID := uint32(os.Getpid())
	startedAt := now.UTC().Add(-5 * time.Minute)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, _ := json.Marshal(SessionFile{PID: livePID, StartedAt: startedAt})
	if err := os.WriteFile(filepath.Join(sessionsDir(), "stale-stop-live.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := newAgyManager()
	mgr.setBinding(agyBinding{
		WTPID:             livePID,
		ConversationID:    convID,
		SessionStartedAt:  startedAt,
		Source:            "hook",
		RunState:          stateIdle,
		RunStateUpdatedAt: now.Add(-10 * time.Second),
		UpdatedAt:         now.Add(-10 * time.Second),
	})

	newUserISO := now.UTC().Format(time.RFC3339)
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + now.Add(-30*time.Second).UTC().Format(time.RFC3339) + `","content":"上一轮"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + now.Add(-10*time.Second).UTC().Format(time.RFC3339) + `","content":"上一轮结束"}`,
		`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + newUserISO + `","content":"新一轮人类消息，PreInvocation 尚未到达"}`,
	}, now)

	getTitle := func(uint32) string { return "✦ 上一轮标题" }
	if busy, st := mgr.inspectLocalPeerMainBusy(convID, livePID, getTitle); !busy || st != stateRunning {
		t.Fatalf("new USER_INPUT with stale Stop hook must keep session running/busy, got busy=%v state=%q", busy, st)
	}

	// Regression (#1): re-binding the same conv via setBinding without explicit RunState
	// MUST preserve the original stale RunStateUpdatedAt (never launder it to time.Now()).
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        now.Add(5 * time.Second),
	})
	if gotTS := mgr.hookUpdatedAtForBinding(livePID, convID); !gotTS.Equal(now.Add(-10 * time.Second)) {
		t.Fatalf("setBinding rebind must preserve stale RunStateUpdatedAt=%v, got %v", now.Add(-10*time.Second), gotTS)
	}
	if busy, st := mgr.inspectLocalPeerMainBusy(convID, livePID, getTitle); !busy || st != stateRunning {
		t.Fatalf("setBinding rebind must NOT launder stale Stop hook into idle, got busy=%v state=%q", busy, st)
	}

	// Regression (#1b): when prev was loaded from disk with RunStateUpdatedAt==zero, setBinding
	// rebind must fall back to prev.UpdatedAt (still stale), and explicit RunState with zero
	// RunStateUpdatedAt must initialize RunStateUpdatedAt from b.UpdatedAt.
	mgr.mu.Lock()
	bLegacy := mgr.bindingsByWT[livePID]
	bLegacy.RunStateUpdatedAt = time.Time{}
	bLegacy.UpdatedAt = now.Add(-9 * time.Second)
	mgr.bindingsByWT[livePID] = bLegacy
	mgr.mu.Unlock()
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        now.Add(6 * time.Second),
	})
	if gotTS := mgr.hookUpdatedAtForBinding(livePID, convID); !gotTS.Equal(now.Add(-9 * time.Second)) {
		t.Fatalf("setBinding rebind from disk-loaded prev must inherit prev.UpdatedAt=%v, got %v", now.Add(-9*time.Second), gotTS)
	}

	// Once a new Stop hook arrives AFTER the transcript modTime (with zero RunStateUpdatedAt),
	// setBinding initializes RunStateUpdatedAt from b.UpdatedAt and transitions back to idle.
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "hook",
		RunState:         stateIdle,
		UpdatedAt:        now.Add(2 * time.Second),
	})
	if gotTS := mgr.hookUpdatedAtForBinding(livePID, convID); !gotTS.Equal(now.Add(2 * time.Second)) {
		t.Fatalf("setBinding with explicit RunState must set RunStateUpdatedAt=b.UpdatedAt=%v, got %v", now.Add(2*time.Second), gotTS)
	}
	if busy, st := mgr.inspectLocalPeerMainBusy(convID, livePID, getTitle); busy || st != stateIdle {
		t.Fatalf("fresh Stop hook after transcript modTime must resolve idle, got busy=%v state=%q", busy, st)
	}
}
