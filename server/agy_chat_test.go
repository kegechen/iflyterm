package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestCleanUserInputContent(t *testing.T) {
	raw := "<USER_REQUEST>\n帮我检查一下\n多行输入\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: 2026\n</ADDITIONAL_METADATA>"
	got, isSummary := cleanUserInputContent(raw)
	if isSummary {
		t.Fatalf("expected normal user request, got summary")
	}
	want := "帮我检查一下\n多行输入"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	rawSum := "<CONTEXT_SUMMARY>\nlong summary\n</CONTEXT_SUMMARY>"
	gotSum, isSum := cleanUserInputContent(rawSum)
	if !isSum || gotSum == "" {
		t.Fatalf("expected summary marker, got (%q, %v)", gotSum, isSum)
	}
}

func TestExtractConvIDFromCmdLine(t *testing.T) {
	cases := []struct {
		cmd  string
		want string
	}{
		{`agy.exe --conversation=00000000-0000-4000-8000-000000000001`, "00000000-0000-4000-8000-000000000001"},
		{`agy.exe --resume 00000000-0000-4000-8000-000000000002`, "00000000-0000-4000-8000-000000000002"},
		{`agy.exe`, ""},
	}
	for _, tc := range cases {
		if got := extractConvIDFromCmdLine(tc.cmd); got != tc.want {
			t.Fatalf("extractConvIDFromCmdLine(%q) = %q, want %q", tc.cmd, got, tc.want)
		}
	}
}

func TestParseAgyTranscript(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)
	convID := "00000000-0000-4000-8000-000000000002"
	logDir := filepath.Join(tmp, "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		t.Fatal(err)
	}
	lines := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-25T10:00:00Z","content":"<USER_REQUEST>\n你好 agy\n</USER_REQUEST>"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-25T10:00:01Z","thinking":"先查文件","tool_calls":[{"name":"read_file","args":{"Path":"\"C:\\\\workspace\\\\main.go\""}}]}
{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","exit_code":0,"created_at":"2026-12-25T10:00:02Z","content":"Created At: 2026\nCompleted At: 2026\npackage main"}
{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-25T10:00:03Z","content":"我已经看完了 ` + "`main.go`" + `。"}
`
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(lines), 0644); err != nil {
		t.Fatal(err)
	}

	items, runState, lastSeq, err := parseAgyTranscript(convID, 50)
	if err != nil {
		t.Fatalf("parseAgyTranscript failed: %v", err)
	}
	if runState != "idle" || lastSeq != 3 {
		t.Fatalf("unexpected state=%s lastSeq=%d", runState, lastSeq)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 items (user, tool, assistant), got %d: %+v", len(items), items)
	}
	if items[0].Role != "user" || items[0].Content != "你好 agy" {
		t.Fatalf("bad user item: %+v", items[0])
	}
	if items[1].Role != "tool" || len(items[1].Tools) != 1 || items[1].Tools[0].Summary != "main.go" || items[1].Tools[0].OutputPreview != "package main" {
		t.Fatalf("bad tool item: %+v", items[1])
	}
	if items[2].Role != "assistant" || items[2].Content != "我已经看完了 `main.go`。" {
		t.Fatalf("bad assistant item: %+v", items[2])
	}
}

func TestNormalizeDownloadPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		cases := []struct {
			in   string
			want string
		}{
			{"file:///C:/workspace/app/demo-v0.1.1.apk", `C:\workspace\app\demo-v0.1.1.apk`},
			{"file:///C:/workspace/wt-mirror/web.go#L10-L20", `C:\workspace\wt-mirror\web.go`},
			{`C:\workspace\wt-mirror\README.md`, `C:\workspace\wt-mirror\README.md`},
		}
		for _, tc := range cases {
			got, err := normalizeDownloadPath(tc.in)
			if err != nil || got != tc.want {
				t.Fatalf("normalizeDownloadPath(%q) = (%q, %v), want %q", tc.in, got, err, tc.want)
			}
		}
	} else {
		cases := []struct {
			in   string
			want string
		}{
			{"file:///home/dev/demo%20app/a.apk", "/home/dev/demo app/a.apk"},
			{"file:///Users/dev/project/web.go#L10-L20", "/Users/dev/project/web.go"},
			{"/tmp/2026-04-12T10:00:00.log", "/tmp/2026-04-12T10:00:00.log"},
		}
		for _, tc := range cases {
			got, err := normalizeDownloadPath(tc.in)
			if err != nil || got != tc.want {
				t.Fatalf("normalizeDownloadPath(%q) = (%q, %v), want %q", tc.in, got, err, tc.want)
			}
		}
	}
	if _, err := normalizeDownloadPath("relative/path.txt"); err == nil {
		t.Fatalf("expected error for relative path")
	}
}

func TestSliceChatItemsPagination(t *testing.T) {
	all := make([]AgyChatItem, 0, 10)
	for i := 1; i <= 10; i++ {
		all = append(all, AgyChatItem{Seq: i * 10, ID: "step"})
	}
	page1, more1 := sliceChatItems(all, 0, 4)
	if !more1 || len(page1) != 4 || page1[0].Seq != 70 || page1[3].Seq != 100 {
		t.Fatalf("bad page1: more=%v items=%+v", more1, page1)
	}
	page2, more2 := sliceChatItems(all, page1[0].Seq, 4)
	if !more2 || len(page2) != 4 || page2[0].Seq != 30 || page2[3].Seq != 60 {
		t.Fatalf("bad page2: more=%v items=%+v", more2, page2)
	}
	page3, more3 := sliceChatItems(all, page2[0].Seq, 4)
	if more3 || len(page3) != 2 || page3[0].Seq != 10 || page3[1].Seq != 20 {
		t.Fatalf("bad page3: more=%v items=%+v", more3, page3)
	}
}

func TestParseAskQuestionPending(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)
	convID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	logDir := filepath.Join(tmp, "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		t.Fatal(err)
	}
	line := `{"step_index":10,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-26T00:00:00Z","tool_calls":[{"name":"ask_question","args":{"questions":"[{\"question\":\"选哪个方案？\",\"is_multi_select\":true,\"options\":[\"(Recommended) 方案A\",\"方案B\"]}]"}}]}` + "\n"
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(line), 0644); err != nil {
		t.Fatal(err)
	}
	items, _, _, err := parseAgyTranscript(convID, 0)
	if err != nil {
		t.Fatal(err)
	}
	pq := findPendingQuestion(items)
	if pq == nil || len(pq.Questions) != 1 || !pq.Questions[0].IsMultiSelect || len(pq.Questions[0].Options) != 2 {
		t.Fatalf("unexpected pending question: %+v", pq)
	}
}

func TestParseTelemetryFromTranscript(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)
	convID := "00000000-0000-4000-8000-000000000003"
	logDir := filepath.Join(tmp, "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		t.Fatal(err)
	}
	tp := filepath.Join(logDir, "transcript.jsonl")
	lines := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-26T00:00:00Z","content":"<USER_REQUEST>\n构建 APK\n</USER_REQUEST>"}
{"step_index":1,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","created_at":"2026-12-26T00:01:00Z","content":"# Resuming"}
{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-26T00:01:05Z","model":"gemini-2.5-pro","input_tokens":20000,"cache_read_tokens":80000,"output_tokens":500,"tool_calls":[{"name":"run_command","args":{"toolSummary":"\"Build APK v0.2.2\""}}]}
{"step_index":3,"source":"MODEL","type":"GENERIC","status":"RUNNING","created_at":"2026-12-26T00:01:06Z","content":"Created At: 2026\nTool is running as a background task with task id: 00000000-0000-4000-8000-000000000003/task-101\nTask Description: $ErrorActionPreference = 'Stop'\ngradle assembleDebug"}
{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-26T00:02:10Z","content":"Task id \"00000000-0000-4000-8000-000000000003/task-101\" finished with result:\nDuration: 1m04s\nCommand exited with code 0."}
{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-26T00:02:12Z","model":"gemini-2.5-pro","input_tokens":10000,"cache_read_tokens":90000,"output_tokens":300,"tool_calls":[{"name":"run_command","args":{"toolSummary":"\"Run tests\""}}]}
{"step_index":6,"source":"MODEL","type":"GENERIC","status":"RUNNING","created_at":"2026-12-26T00:02:13Z","content":"Tool is running as a background task with task id: 00000000-0000-4000-8000-000000000003/task-102\nTask Description: go test ./..."}
`
	if err := os.WriteFile(tp, []byte(lines), 0644); err != nil {
		t.Fatal(err)
	}

	stats, tasks := parseTelemetryFromTranscript(convID, tp)
	if stats.Model != "gemini-2.5-pro" || stats.ContextUsed != 100000 || stats.ContextLimit != 1000000 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if stats.CompactCount != 1 || stats.UserTurns != 1 {
		t.Fatalf("unexpected turn/compact counts: %+v", stats)
	}
	if stats.CacheHitPercent < 89.9 || stats.CacheHitPercent > 90.1 {
		t.Fatalf("unexpected cache hit: %.2f", stats.CacheHitPercent)
	}
	if len(tasks) != 2 {
		t.Fatalf("expected 2 tasks, got %d: %+v", len(tasks), tasks)
	}
	// Running task must appear first
	if tasks[0].TaskID != "task-102" || tasks[0].Status != "running" || tasks[0].Description != "Run tests" {
		t.Fatalf("bad running task: %+v", tasks[0])
	}
	if tasks[1].TaskID != "task-101" || tasks[1].Status != "done" || tasks[1].Duration != "1m04s" || tasks[1].Description != "Build APK v0.2.2" {
		t.Fatalf("bad finished task: %+v", tasks[1])
	}
}

func TestBuildAgyLaunchCommand(t *testing.T) {
	t.Setenv("IFLYTERM_DEFAULT_CMD", "")
	cid := "00000000-0000-4000-8000-000000000003"
	cases := []struct {
		name   string
		cmd    string
		args   string
		convID string
		want   string
	}{
		{"new default", "", "", "", "agy"},
		{"new custom wrapper", "my-agy", "", "", "my-agy"},
		{"new custom wrapper with args", "my-agy", "--model demo-model-pro", "", "my-agy --model demo-model-pro"},
		{"resume agy custom wrapper", "my-agy", "", cid, "my-agy --conversation " + cid},
		{"resume agy custom wrapper with args", "my-agy", "--foo bar", cid, "my-agy --foo bar --conversation " + cid},
		{"sanitize newlines", "my-agy\r\necho pwn", "--a\nb", "", "my-agy  echo pwn --a b"},
		{"resume agy already has resume flag", "my-agy --resume " + cid, "", cid, "my-agy --resume " + cid},

		// Cross-CLI mismatch -> target providerAgy: must override foreign CLI and drop foreign args.
		{"agy receives pi", "pi", "", cid, "agy --conversation " + cid},
		{"agy receives pi with extraArgs", "pi", "--model demo-pi --thinking high", cid, "agy --conversation " + cid},
		{"agy receives pi inline args", "pi --model demo-pi", "--verbose", cid, "agy --conversation " + cid},
		{"agy receives pi exe path", `C:\Tools\pi.exe`, "--foo bar", cid, "agy --conversation " + cid},
		{"agy receives quoted pi path with spaces", `"C:\Program Files\Demo Tools\pi.exe" --model demo`, "--foo bar", cid, "agy --conversation " + cid},
		{"agy receives claude", "claude", "--model sonnet", cid, "agy --conversation " + cid},
		{"agy receives claude unix path", "/usr/local/bin/claude --resume 11111111-1111-4111-8111-111111111111", "--print", cid, "agy --conversation " + cid},
		{"agy receives codex", "codex", "--model o3", cid, "agy --conversation " + cid},
		{"agy receives codex cmd path", `C:\bin\codex.cmd`, "--full-auto", cid, "agy --conversation " + cid},

		// Cross-CLI mismatch -> target providerClaude: must override foreign CLI and drop foreign args.
		{"claude receives agy", "agy", "--dangerously-skip-permissions", "claude:" + cid, "claude --resume " + cid},
		{"claude receives agx", "agx --model demo", "--foo bar", "claude:" + cid, "claude --resume " + cid},
		{"claude receives pi", "pi", "--model demo-pi", "claude:" + cid, "claude --resume " + cid},
		{"claude receives codex", `C:\Tools\codex.exe`, "--model o3", "claude:" + cid, "claude --resume " + cid},

		// Cross-CLI mismatch -> target providerCodex: must override foreign CLI and drop foreign args.
		{"codex receives agy", "agy", "--foo bar", "codex:" + cid, "codex resume " + cid},
		{"codex receives pi", "pi --model demo", "--thinking low", "codex:" + cid, "codex resume " + cid},
		{"codex receives claude", "/opt/bin/claude.exe", "--model sonnet", "codex:" + cid, "codex resume " + cid},

		// Cross-CLI mismatch -> target providerPi: must override foreign CLI and drop foreign args.
		{"pi receives agy", "agy", "--foo bar", "pi:" + cid, "pi --session " + cid},
		{"pi receives claude", "claude --model sonnet", "--dangerously-skip-permissions", "pi:" + cid, "pi --session " + cid},
		{"pi receives codex", "codex", "--full-auto", "pi:" + cid, "pi --session " + cid},

		// Matching provider & custom wrappers must preserve user command, path, and args.
		{"agy matching with args", "agy --model demo-pro", "--dangerously-skip-permissions", cid, "agy --model demo-pro --dangerously-skip-permissions --conversation " + cid},
		{"agx matching with args", "agx", "--model demo-fast", cid, "agx --model demo-fast --conversation " + cid},
		{"agy path matching", `"C:\Program Files\Demo\agy.exe"`, "--model demo", cid, `"C:\Program Files\Demo\agy.exe" --model demo --conversation ` + cid},
		{"claude matching with args", "claude", "--model sonnet", "claude:" + cid, "claude --model sonnet --resume " + cid},
		{"claude custom wrapper preserved", "my-claude-wrapper", "--profile team", "claude:" + cid, "my-claude-wrapper --profile team --resume " + cid},
		{"codex matching with args", "codex", "--model o3", "codex:" + cid, "codex --model o3 resume " + cid},
		{"codex custom wrapper preserved", "/opt/wrappers/my-codex", "--profile dev", "codex:" + cid, "/opt/wrappers/my-codex --profile dev resume " + cid},
		{"pi matching with args", "pi", "--model demo-pi", "pi:" + cid, "pi --model demo-pi --session " + cid},
		{"pi custom wrapper preserved", "my-pi-wrapper", "--profile demo", "pi:" + cid, "my-pi-wrapper --profile demo --session " + cid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := buildAgyLaunchCommand(tc.cmd, tc.args, tc.convID)
			if err != nil || got != tc.want {
				t.Fatalf("buildAgyLaunchCommand(%q, %q, %q) = (%q, %v), want %q", tc.cmd, tc.args, tc.convID, got, err, tc.want)
			}
		})
	}

	t.Run("env default cmd foreign cli does not hijack agy resume", func(t *testing.T) {
		t.Setenv("IFLYTERM_DEFAULT_CMD", "pi")
		got, err := buildAgyLaunchCommand("pi", "--model demo", cid)
		want := "agy --conversation " + cid
		if err != nil || got != want {
			t.Fatalf("got (%q, %v), want %q", got, err, want)
		}
	})

	t.Run("env default cmd custom wrapper used on agy fallback", func(t *testing.T) {
		t.Setenv("IFLYTERM_DEFAULT_CMD", "my-agy")
		got, err := buildAgyLaunchCommand("pi", "--model demo", cid)
		want := "my-agy --conversation " + cid
		if err != nil || got != want {
			t.Fatalf("got (%q, %v), want %q", got, err, want)
		}
	})
}

func TestParseClaudePiCodexJSONL(t *testing.T) {
	tmp := t.TempDir()

	// 1. Claude Code JSONL
	clPath := filepath.Join(tmp, "claude.jsonl")
	clData := `{"type":"user","timestamp":"2026-12-26T00:00:00Z","message":{"role":"user","content":"检查代码"}}
{"type":"assistant","timestamp":"2026-12-26T00:00:01Z","message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"thinking","thinking":"先看看目录"},{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"ls"}}],"usage":{"input_tokens":1000,"cache_read_input_tokens":9000,"output_tokens":50}}}
{"type":"user","timestamp":"2026-12-26T00:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"main.go"}]}}
{"type":"assistant","timestamp":"2026-12-26T00:00:03Z","message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"目录里有 main.go"}],"usage":{"input_tokens":1200,"cache_read_input_tokens":9000,"output_tokens":80}}}
`
	if err := os.WriteFile(clPath, []byte(clData), 0644); err != nil {
		t.Fatal(err)
	}
	clItems, clState, _, clStats, err := parseClaudeJSONL(clPath, 0)
	if err != nil || clState != "idle" || len(clItems) != 3 {
		t.Fatalf("claude parse failed: err=%v state=%s len=%d", err, clState, len(clItems))
	}
	if clItems[1].Role != "tool" || clItems[1].Tools[0].OutputPreview != "main.go" || clStats.ContextUsed != 10200 {
		t.Fatalf("claude bad tool/stats: tool=%+v stats=%+v", clItems[1], clStats)
	}

	// 2. pi Agent JSONL
	piPath := filepath.Join(tmp, "pi.jsonl")
	piData := `{"type":"model_change","modelId":"provider/model-a","timestamp":"2026-12-26T04:00:00Z"}
{"type":"message","timestamp":"2026-12-26T04:00:01Z","message":{"role":"user","content":[{"type":"text","text":"当前是什么模型？"}]}}
{"type":"message","timestamp":"2026-12-26T04:00:02Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"查一下环境"},{"type":"toolCall","id":"c1","name":"bash","arguments":{"command":"env"}}],"usage":{"input":500,"cacheRead":9500,"output":40}}}
{"type":"message","timestamp":"2026-12-26T04:00:03Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"bash","content":[{"type":"text","text":"PI_MODEL=provider/model-a"}]}}
{"type":"message","timestamp":"2026-12-26T04:00:04Z","message":{"role":"assistant","model":"provider/model-a","content":[{"type":"text","text":"当前模型是 provider/model-a"}],"usage":{"input":300,"cacheRead":12000,"output":60}}}
`
	if err := os.WriteFile(piPath, []byte(piData), 0644); err != nil {
		t.Fatal(err)
	}
	piItems, piState, _, piStats, err := parsePiJSONL(piPath, 0)
	if err != nil || piState != "idle" || len(piItems) != 3 {
		t.Fatalf("pi parse failed: err=%v state=%s len=%d", err, piState, len(piItems))
	}
	if piItems[1].Role != "tool" || piItems[1].Tools[0].OutputPreview != "PI_MODEL=provider/model-a" || piStats.ContextUsed != 12300 {
		t.Fatalf("pi bad tool/stats: tool=%+v stats=%+v", piItems[1], piStats)
	}

	// 3. Codex JSONL
	cxPath := filepath.Join(tmp, "codex.jsonl")
	cxData := `{"timestamp":"2026-12-26T01:00:00Z","type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":{"model":"gpt-5-codex"}}}
{"timestamp":"2026-12-26T01:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"帮我评审 diff"}]}}}
{"timestamp":"2026-12-26T01:00:02Z","type":"response_item","payload":{"type":"function_call","name":"shell","call_id":"fc1","arguments":"{\"command\":\"git diff\"}"}}
{"timestamp":"2026-12-26T01:00:03Z","type":"response_item","payload":{"type":"function_call_output","call_id":"fc1","output":"diff --git a/a.go"}}
{"timestamp":"2026-12-26T01:00:04Z","type":"event_msg","payload":{"type":"agent_message","message":"评审完成，未发现阻塞问题。"}}
`
	if err := os.WriteFile(cxPath, []byte(cxData), 0644); err != nil {
		t.Fatal(err)
	}
	cxItems, cxState, _, cxStats, err := parseCodexJSONL(cxPath, 0)
	if err != nil || cxState != "idle" || len(cxItems) != 3 {
		t.Fatalf("codex parse failed: err=%v state=%s len=%d", err, cxState, len(cxItems))
	}
	if cxItems[1].Role != "tool" || cxItems[1].Tools[0].OutputPreview != "diff --git a/a.go" || cxStats.Model != "gpt-5-codex" {
		t.Fatalf("codex bad tool/stats: tool=%+v stats=%+v", cxItems[1], cxStats)
	}
	if clStats.ContextLimit != 200_000 {
		t.Fatalf("expected standard claude-sonnet-4 limit=200000, got %d", clStats.ContextLimit)
	}
	if cxStats.ContextLimit != 200_000 {
		t.Fatalf("expected gpt-5-codex fallback limit=200000, got %d", cxStats.ContextLimit)
	}
}

func TestClaudeAndModelContextWindowDetection(t *testing.T) {
	cases := []struct {
		model string
		want  int
	}{
		{"deepseek-v4.1-flash[1m]", 1_000_000},
		{"deepseek-v4.1-flash", 1_000_000},
		{"claude-opus-4-6[1m]", 1_000_000},
		{"claude-sonnet-4", 200_000},
		{"group/smart-split[1m]", 1_000_000},
		{"custom-model[200k]", 200_000},
		{"custom-model(2m)", 2_000_000},
		{"gpt-5-codex", 200_000},
		{"gpt-4.1", 1_000_000},
		{"gemini-2.5-pro", 1_000_000},
	}
	for _, tc := range cases {
		if got := estimateModelContextLimit(tc.model); got != tc.want {
			t.Fatalf("estimateModelContextLimit(%q) = %d, want %d", tc.model, got, tc.want)
		}
	}

	tmp := t.TempDir()
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("HOME", tmp)

	// 1) Claude Code with context-1m beta + cost-state modelUsage (mirrors real Claude JSONL where message.model strips [1m]).
	cl1mPath := filepath.Join(tmp, "claude-1m.jsonl")
	cl1mData := `{"type":"api-request","params":{"model":"claude-sonnet-4","betas":["claude-code-20250219","context-1m-2025-08-07"]}}
{"type":"assistant","timestamp":"2026-12-29T00:00:01Z","message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":839800,"cache_read_input_tokens":0,"output_tokens":50}}}
{"type":"cost-state","modelUsage":{"claude-sonnet-4[1m]":{"inputTokens":839800}}}
`
	if err := os.WriteFile(cl1mPath, []byte(cl1mData), 0644); err != nil {
		t.Fatal(err)
	}
	_, _, _, st1m, err := parseClaudeJSONL(cl1mPath, 0)
	if err != nil {
		t.Fatalf("parseClaudeJSONL(1m) failed: %v", err)
	}
	if st1m.ContextLimit != 1_000_000 || st1m.Model != "claude-sonnet-4[1m]" {
		t.Fatalf("expected 1M context limit and [1m] model, got limit=%d model=%q pct=%.2f", st1m.ContextLimit, st1m.Model, st1m.ContextPercent)
	}
	if st1m.ContextPercent < 83.9 || st1m.ContextPercent > 84.1 {
		t.Fatalf("expected ~83.98%% context percent, got %.2f", st1m.ContextPercent)
	}

	// 2) Claude Code with deepseek-v4.1-flash (without betas/cost-state) must still resolve 1M, not hardcoded 200K.
	clDSPath := filepath.Join(tmp, "claude-ds.jsonl")
	clDSData := `{"type":"assistant","timestamp":"2026-12-29T00:00:01Z","message":{"role":"assistant","model":"deepseek-v4.1-flash","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":400000,"cache_read_input_tokens":439800,"output_tokens":50}}}
`
	if err := os.WriteFile(clDSPath, []byte(clDSData), 0644); err != nil {
		t.Fatal(err)
	}
	_, _, _, stDS, err := parseClaudeJSONL(clDSPath, 0)
	if err != nil {
		t.Fatalf("parseClaudeJSONL(deepseek) failed: %v", err)
	}
	if stDS.ContextLimit != 1_000_000 {
		t.Fatalf("expected deepseek-v4.1-flash limit=1000000, got %d", stDS.ContextLimit)
	}

	// 3) Physical reality guard: unannotated 200K-named model with 839.8K actual input promotes to 1M.
	clOverflowPath := filepath.Join(tmp, "claude-overflow.jsonl")
	clOverflowData := `{"type":"assistant","timestamp":"2026-12-29T00:00:01Z","message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":839800,"cache_read_input_tokens":0,"output_tokens":50}}}
`
	if err := os.WriteFile(clOverflowPath, []byte(clOverflowData), 0644); err != nil {
		t.Fatal(err)
	}
	_, _, _, stOverflow, err := parseClaudeJSONL(clOverflowPath, 0)
	if err != nil {
		t.Fatalf("parseClaudeJSONL(overflow) failed: %v", err)
	}
	if stOverflow.ContextLimit != 1_000_000 {
		t.Fatalf("expected physical reality guard to promote 839.8K usage to 1M, got %d", stOverflow.ContextLimit)
	}

	// 4) True 200K model with slight tokenizer overage (205K) must NOT falsely jump to 1M.
	clNearCapPath := filepath.Join(tmp, "claude-near-cap.jsonl")
	clNearCapData := `{"type":"assistant","timestamp":"2026-12-29T00:00:01Z","message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":205000,"cache_read_input_tokens":0,"output_tokens":50}}}
`
	if err := os.WriteFile(clNearCapPath, []byte(clNearCapData), 0644); err != nil {
		t.Fatal(err)
	}
	_, _, _, stNearCap, err := parseClaudeJSONL(clNearCapPath, 0)
	if err != nil {
		t.Fatalf("parseClaudeJSONL(near-cap) failed: %v", err)
	}
	if stNearCap.ContextLimit != 200_000 {
		t.Fatalf("expected 205K overage on claude-sonnet-4 to stay at 200000, got %d", stNearCap.ContextLimit)
	}

	// 5) Claude settings.json fallback when JSONL lacks api-request/cost-state but settings explicitly configure [1m] for this model.
	claudeDir := filepath.Join(tmp, ".claude")
	if err := os.MkdirAll(claudeDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(`{"model":"claude-sonnet-4[1m]"}`), 0644); err != nil {
		t.Fatal(err)
	}
	_, _, _, stSettings, err := parseClaudeJSONL(clNearCapPath, 0)
	if err != nil {
		t.Fatalf("parseClaudeJSONL(settings fallback) failed: %v", err)
	}
	if stSettings.ContextLimit != 1_000_000 || stSettings.Model != "claude-sonnet-4[1m]" {
		t.Fatalf("expected settings.json [1m] annotation to yield 1M limit, got limit=%d model=%q", stSettings.ContextLimit, stSettings.Model)
	}

	// 6) pi Agent reads contextWindow from ~/.pi/agent/models.json instead of hardcoded 200K.
	piDir := filepath.Join(tmp, ".pi", "agent")
	if err := os.MkdirAll(piDir, 0755); err != nil {
		t.Fatal(err)
	}
	piModels := `{"providers":{"custom":{"models":[{"id":"deepseek-v4.1-flash","contextWindow":1048576}]}}}`
	if err := os.WriteFile(filepath.Join(piDir, "models.json"), []byte(piModels), 0644); err != nil {
		t.Fatal(err)
	}
	pi1mPath := filepath.Join(tmp, "pi-1m.jsonl")
	pi1mData := `{"type":"model_change","provider":"custom","modelId":"deepseek-v4.1-flash","timestamp":"2026-12-29T00:00:00Z"}
{"type":"message","timestamp":"2026-12-29T00:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input":500000,"cacheRead":0,"output":20}}}
`
	if err := os.WriteFile(pi1mPath, []byte(pi1mData), 0644); err != nil {
		t.Fatal(err)
	}
	_, _, _, stPi1m, err := parsePiJSONL(pi1mPath, 0)
	if err != nil {
		t.Fatalf("parsePiJSONL(1m) failed: %v", err)
	}
	if stPi1m.ContextLimit != 1_048_576 {
		t.Fatalf("expected pi models.json contextWindow=1048576, got %d", stPi1m.ContextLimit)
	}

	// 7) Model switch cross-talk protection (1M -> 200K across different models without new api-request).
	clSwitchCrossPath := filepath.Join(tmp, "claude-switch-cross.jsonl")
	clSwitchCrossData := `{"type":"api-request","params":{"model":"claude-sonnet-4","betas":["claude-code-20250219","context-1m-2025-08-07"]}}
{"type":"assistant","timestamp":"2026-12-29T00:00:01Z","message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"t1"}],"usage":{"input_tokens":50000,"cache_read_input_tokens":0,"output_tokens":20}}}
{"type":"assistant","timestamp":"2026-12-29T00:00:02Z","message":{"role":"assistant","model":"claude-haiku-4-5","content":[{"type":"text","text":"t2"}],"usage":{"input_tokens":30000,"cache_read_input_tokens":0,"output_tokens":20}}}
{"type":"cost-state","modelUsage":{"claude-sonnet-4[1m]":{"inputTokens":50000},"claude-haiku-4-5":{"inputTokens":30000}}}
`
	if err := os.WriteFile(clSwitchCrossPath, []byte(clSwitchCrossData), 0644); err != nil {
		t.Fatal(err)
	}
	_, _, _, stCross, err := parseClaudeJSONL(clSwitchCrossPath, 0)
	if err != nil {
		t.Fatalf("parseClaudeJSONL(switch cross) failed: %v", err)
	}
	if stCross.ContextLimit != 200_000 || stCross.Model != "claude-haiku-4-5" {
		t.Fatalf("expected switched claude-haiku-4-5 to use 200K limit, got limit=%d model=%q", stCross.ContextLimit, stCross.Model)
	}

	// 8) Same-model downgrade (1M -> 200K) must NOT be re-upgraded by cumulative cost-state or global settings.json [1m].
	clDowngradePath := filepath.Join(tmp, "claude-downgrade.jsonl")
	clDowngradeData := `{"type":"api-request","params":{"model":"claude-sonnet-4","betas":["claude-code-20250219","context-1m-2025-08-07"]}}
{"type":"assistant","timestamp":"2026-12-29T00:00:01Z","message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"t1"}],"usage":{"input_tokens":50000,"cache_read_input_tokens":0,"output_tokens":20}}}
{"type":"api-request","params":{"model":"claude-sonnet-4","betas":["claude-code-20250219"]}}
{"type":"assistant","timestamp":"2026-12-29T00:00:02Z","message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"t2"}],"usage":{"input_tokens":40000,"cache_read_input_tokens":0,"output_tokens":20}}}
{"type":"cost-state","modelUsage":{"claude-sonnet-4[1m]":{"inputTokens":50000},"claude-sonnet-4":{"inputTokens":40000}}}
`
	if err := os.WriteFile(clDowngradePath, []byte(clDowngradeData), 0644); err != nil {
		t.Fatal(err)
	}
	_, _, _, stDown, err := parseClaudeJSONL(clDowngradePath, 0)
	if err != nil {
		t.Fatalf("parseClaudeJSONL(downgrade) failed: %v", err)
	}
	if stDown.ContextLimit != 200_000 || stDown.Model != "claude-sonnet-4" {
		t.Fatalf("expected downgraded claude-sonnet-4 to stay at 200K (not upgraded by cost-state or settings.json), got limit=%d model=%q", stDown.ContextLimit, stDown.Model)
	}
}

func TestTermResetSniffer(t *testing.T) {
	s := newTermResetSniffer()
	if s.Feed([]byte("hello world\r")) {
		t.Fatalf("normal prompt should not trigger reset")
	}
	if !s.Feed([]byte("/clear\r")) {
		t.Fatalf("/clear should trigger reset")
	}
	// Bracketed paste + arrow navigation + backspace typo correction.
	if !s.Feed([]byte("\x1b[200~/cleax\x7fr\x1b[201~\x1b[B\r")) {
		t.Fatalf("bracketed paste with backspace and arrow should trigger reset")
	}
	if !s.Feed([]byte("  /NEW \n")) {
		t.Fatalf("/NEW with whitespace should trigger reset")
	}
	if s.Feed([]byte("/clear\x03\r")) {
		t.Fatalf("Ctrl+C before Enter must cancel reset line")
	}
	if s.Feed([]byte("/clear something\r")) {
		t.Fatalf("/clear with trailing args should not trigger reset")
	}
	// Standalone ESC keypress frame followed by /clear must not swallow '/'.
	if s.Feed([]byte{0x1b}) {
		t.Fatalf("standalone ESC should not trigger reset")
	}
	if !s.Feed([]byte("/clear\r")) {
		t.Fatalf("/clear after standalone ESC keypress should trigger reset")
	}
	// Multi-byte UTF-8 backspace must remove full rune instead of single byte.
	if !s.Feed([]byte("中\x7f/clear\r")) {
		t.Fatalf("UTF-8 backspace before /clear should trigger reset")
	}
	// Multi-line bracketed paste containing a /clear line must NOT trigger reset.
	if s.Feed([]byte("\x1b[200~hello\n/clear\nworld\x1b[201~\r")) {
		t.Fatalf("multi-line bracketed paste must not falsely trigger reset")
	}
	// OSC sequence before /clear must be ignored cleanly.
	if !s.Feed([]byte("\x1b]0;title\x07/clear\r")) {
		t.Fatalf("OSC sequence before /clear should not pollute line buffer")
	}
}

func TestBindIfStillClearedAtomicity(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)

	tabA := uint32(1001)
	tabB := uint32(1002)
	convOld := "11111111-1111-4111-8111-111111111111"
	convB := "22222222-2222-4222-8222-222222222222"
	convHook := "33333333-3333-4333-8333-333333333333"
	convAuto := "44444444-4444-4444-8444-444444444444"

	mgr := newAgyManager()
	mgr.setBinding(agyBinding{WTPID: tabA, ConversationID: convOld, Source: "hook", UpdatedAt: time.Now()})
	mgr.setBinding(agyBinding{WTPID: tabB, ConversationID: convB, Source: "hook", UpdatedAt: time.Now()})
	mgr.markTabCleared(tabA)

	mgr.mu.RLock()
	clearedAt := mgr.bindingsByWT[tabA].ClearedAt
	mgr.mu.RUnlock()

	// Must refuse to hijack a conversation already bound to another active tab.
	if mgr.bindIfStillCleared(tabA, clearedAt, agyBinding{ConversationID: convB, Source: "auto", UpdatedAt: time.Now()}) {
		t.Fatalf("bindIfStillCleared must not steal convB from tabB")
	}
	// If a live hook already bound tabA, stale auto-bind with old clearedAt must be rejected.
	mgr.updateHookState(tabA, 0, convHook, "PreToolUse")
	if mgr.bindIfStillCleared(tabA, clearedAt, agyBinding{ConversationID: convAuto, Source: "auto", UpdatedAt: time.Now()}) {
		t.Fatalf("bindIfStillCleared must not overwrite a newer hook binding")
	}
	mgr.mu.RLock()
	got := mgr.bindingsByWT[tabA]
	mgr.mu.RUnlock()
	if got.ConversationID != convHook || got.Source != "hook" {
		t.Fatalf("expected hook binding preserved, got %+v", got)
	}
}

func TestFreshNewTabDoesNotGraftOldConversation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)
	t.Setenv("CLAUDE_PROJECTS_DIR", filepath.Join(tmp, "claude"))
	t.Setenv("CODEX_SESSIONS_DIR", filepath.Join(tmp, "codex"))
	t.Setenv("PI_SESSIONS_DIR", filepath.Join(tmp, "pi"))
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Cleanup(invalidateDiscoverCache)

	// Create an old historical conversation transcript modified 2 hours ago.
	oldConv := "55555555-5555-4555-8555-555555555555"
	oldDir := filepath.Join(tmp, "brain", oldConv, ".system_generated", "logs")
	if err := os.MkdirAll(oldDir, 0755); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(oldDir, "transcript.jsonl")
	oldLine := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-26T00:00:00Z","content":"<USER_REQUEST>\nold chat\n</USER_REQUEST>"}` + "\n"
	if err := os.WriteFile(oldPath, []byte(oldLine), 0644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	mgr := newAgyManager()
	tabStart := time.Now()
	mgr.markTabFresh(49052, tabStart, providerAgy)

	// Backdate ClearedAt slightly past the 600ms debounce so tryBindFreshAfterClear actually scans disk.
	mgr.mu.Lock()
	b := mgr.bindingsByWT[49052]
	b.ClearedAt = tabStart.Add(-2 * time.Second)
	mgr.bindingsByWT[49052] = b
	mgr.mu.Unlock()

	if cid, ok := mgr.tryBindFreshAfterClear(49052, b); ok || cid != "" {
		t.Fatalf("fresh new tab must NOT bind 2-hour-old historical chat, got (%q, %v)", cid, ok)
	}

	// Now simulate the user sending their first message: a brand-new transcript appears with ModTime > ClearedAt
	// AND its step-0 created_at is after ClearedAt.
	newConv := "66666666-6666-4666-8666-666666666666"
	newDir := filepath.Join(tmp, "brain", newConv, ".system_generated", "logs")
	if err := os.MkdirAll(newDir, 0755); err != nil {
		t.Fatal(err)
	}
	newPath := filepath.Join(newDir, "transcript.jsonl")
	newLine := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + time.Now().UTC().Format(time.RFC3339) + `","content":"<USER_REQUEST>\nbrand new chat\n</USER_REQUEST>"}` + "\n"
	if err := os.WriteFile(newPath, []byte(newLine), 0644); err != nil {
		t.Fatal(err)
	}
	// Reset scan throttle for deterministic test.
	mgr.mu.Lock()
	delete(mgr.lastFreshScanAt, 49052)
	mgr.mu.Unlock()

	cid, ok := mgr.tryBindFreshAfterClear(49052, b)
	if !ok || cid != newConv {
		t.Fatalf("fresh new tab should bind newly created transcript %q, got (%q, %v)", newConv, cid, ok)
	}
}

func TestFreshNewTabRejectsOldConversationWithFreshModTime(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)
	t.Setenv("CLAUDE_PROJECTS_DIR", filepath.Join(tmp, "claude"))
	t.Setenv("CODEX_SESSIONS_DIR", filepath.Join(tmp, "codex"))
	t.Setenv("PI_SESSIONS_DIR", filepath.Join(tmp, "pi"))
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Cleanup(invalidateDiscoverCache)

	// Simulate an hours-old historical conversation that just got appended by a background task
	// so its ModTime is NOW (> ClearedAt), while its initial step-0 created_at is 4 hours ago.
	oldActiveConv := "99999999-9999-4999-8999-999999999991"
	oldDir := filepath.Join(tmp, "brain", oldActiveConv, ".system_generated", "logs")
	if err := os.MkdirAll(oldDir, 0755); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(oldDir, "transcript.jsonl")
	createdFourHoursAgo := time.Now().Add(-4 * time.Hour).UTC().Format(time.RFC3339)
	nowRFC := time.Now().UTC().Format(time.RFC3339)
	body := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + createdFourHoursAgo + `","content":"<USER_REQUEST>\nold session\n</USER_REQUEST>"}` + "\n" +
		`{"step_index":718,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"` + nowRFC + `","content":"bg task woke up"}` + "\n"
	if err := os.WriteFile(oldPath, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}

	mgr := newAgyManager()
	tabStart := time.Now()
	mgr.markTabFresh(7760, tabStart, providerAgy)
	mgr.mu.Lock()
	b := mgr.bindingsByWT[7760]
	b.ClearedAt = tabStart.Add(-2 * time.Second)
	mgr.bindingsByWT[7760] = b
	mgr.mu.Unlock()

	if cid, ok := mgr.tryBindFreshAfterClear(7760, b); ok || cid != "" {
		t.Fatalf("fresh new tab must NOT hijack hours-old conversation whose ModTime just refreshed, got (%q, %v)", cid, ok)
	}
}

func TestNonInteractiveAgentCmdAndPrimarySelection(t *testing.T) {
	nonInteractive := []struct {
		prov string
		cmd  string
	}{
		{providerAgy, `"C:\Users\dev\AppData\Local\agy\bin\agy.exe" usage --json`},
		{providerAgy, `agy.exe -p "/usage" --output-format json`},
		{providerAgy, `agy.exe --version`},
		{providerAgy, `agy --help`},
		{providerAgy, `agy login`},
		{providerClaude, `claude -p "summarize"`},
		{providerClaude, `claude -c -p "summarize"`},
		{providerClaude, `node /usr/local/lib/node_modules/@anthropic-ai/claude-code/cli.js --print "hi"`},
		{providerCodex, `codex exec "review diff"`},
		{providerPi, `pi --version`},
		{providerPi, `pi -c -p "hi"`},
	}
	for _, tc := range nonInteractive {
		if !isNonInteractiveAgentCmd(tc.prov, tc.cmd) {
			t.Fatalf("expected non-interactive for (%s, %q)", tc.prov, tc.cmd)
		}
	}

	interactive := []struct {
		prov string
		cmd  string
	}{
		{providerAgy, `"C:\Users\dev\AppData\Local\agy\bin\agy.exe" --dangerously-skip-permissions`},
		{providerAgy, `agy.exe --conversation 12345678-1234-4123-8123-1234567890ab`},
		{providerAgy, `agy.exe "help me fix build"`},
		{providerClaude, `claude --resume 12345678-1234-4123-8123-123456789abc`},
		{providerClaude, `claude --agent doctor`},
		{providerCodex, `codex resume 12345678-1234-4123-8123-123456789abc`},
		{providerCodex, `codex -p cloud`},
		{providerPi, `node /home/dev/.pi/agent/pi.js --session 12345678`},
	}
	for _, tc := range interactive {
		if isNonInteractiveAgentCmd(tc.prov, tc.cmd) {
			t.Fatalf("expected interactive for (%s, %q)", tc.prov, tc.cmd)
		}
	}

	// Lossy argv platforms (macOS `ps -o args=`) must not misclassify multi-word prompts as helper subcommands.
	if isNonInteractiveAgentCmdArgs(providerAgy, []string{"/Applications/My Tools/agy", "help", "me", "fix", "build"}, false) {
		t.Fatalf("lossy argv multi-word prompt must stay interactive")
	}
	if isNonInteractiveAgentCmdArgs(providerClaude, []string{"claude", "fix", "--help"}, false) {
		t.Fatalf("lossy argv trailing --help inside prompt must stay interactive")
	}
	if !isNonInteractiveAgentCmdArgs(providerCodex, []string{"codex", "exec", "review", "diff"}, false) {
		t.Fatalf("lossy argv codex exec should still be detected as non-interactive")
	}

	// Statusline/title helper scripts under .gemini/antigravity-cli/ must never classify as agy agent.
	if got := classifyAgentFromCmd("node.exe", `node --no-warnings C:/Users/dev/.gemini/antigravity-cli/statusline.mjs`); got != "" {
		t.Fatalf("statusline.mjs should not classify as agent, got %q", got)
	}
	if got := classifyAgentFromCmd("node.exe", `node --no-warnings C:/Users/dev/.gemini/antigravity-cli/title.mjs`); got != "" {
		t.Fatalf("title.mjs should not classify as agent, got %q", got)
	}

	// Primary selection: preferred bound PID wins, and otherwise older/shallower main process beats later sibling.
	tOld := time.Now().Add(-3 * time.Hour)
	tNew := time.Now().Add(-2 * time.Second)
	cands := []agentProcCandidate{
		{PID: 46300, Provider: providerAgy, Direct: true, Depth: 3, StartedAt: tNew},
		{PID: 19476, Provider: providerAgy, Direct: true, Depth: 3, StartedAt: tOld},
	}
	got, ok := selectPrimaryAgentCandidate(cands, 19476)
	if !ok || got.PID != 19476 {
		t.Fatalf("expected preferred PID 19476 to win, got %+v (ok=%v)", got, ok)
	}
	gotNoPref, ok := selectPrimaryAgentCandidate(cands, 0)
	if !ok || gotNoPref.PID != 19476 {
		t.Fatalf("expected earlier-started PID 19476 to win without pref, got %+v (ok=%v)", gotNoPref, ok)
	}
	// Reversed slice order must produce identical deterministic winner.
	candsRev := []agentProcCandidate{cands[1], cands[0]}
	gotRev, ok := selectPrimaryAgentCandidate(candsRev, 0)
	if !ok || gotRev.PID != 19476 {
		t.Fatalf("expected deterministic winner 19476 regardless of order, got %+v (ok=%v)", gotRev, ok)
	}
	// Strict weak ordering when one candidate has zero StartedAt (e.g. just-exited helper with smaller PID).
	a := agentProcCandidate{PID: 100, Provider: providerAgy, Direct: true, Depth: 3, StartedAt: tNew}
	bZero := agentProcCandidate{PID: 200, Provider: providerAgy, Direct: true, Depth: 3}
	cOld := agentProcCandidate{PID: 300, Provider: providerAgy, Direct: true, Depth: 3, StartedAt: tOld}
	for _, perm := range [][]agentProcCandidate{
		{a, bZero, cOld},
		{cOld, a, bZero},
		{bZero, a, cOld},
		{bZero, cOld, a},
	} {
		w, ok := selectPrimaryAgentCandidate(perm, 0)
		if !ok || w.PID != 300 {
			t.Fatalf("expected non-zero earliest candidate 300 across all permutations, got %+v", w)
		}
	}
}

func TestUpdateHookStateRevertsStolenAutoTabToCleared(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)

	convMain := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	mainDir := filepath.Join(tmp, "brain", convMain, ".system_generated", "logs")
	if err := os.MkdirAll(mainDir, 0755); err != nil {
		t.Fatal(err)
	}
	line := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + time.Now().UTC().Format(time.RFC3339) + `","content":"<USER_REQUEST>\nhi\n</USER_REQUEST>"}` + "\n"
	if err := os.WriteFile(filepath.Join(mainDir, "transcript.jsonl"), []byte(line), 0644); err != nil {
		t.Fatal(err)
	}

	mgr := newAgyManager()
	// Simulate tab 7760 having auto-bound convMain before tab 31412's real hook arrives.
	mgr.setBinding(agyBinding{
		WTPID:          7760,
		AgentPID:       51376,
		Provider:       providerAgy,
		ConversationID: convMain,
		Source:         "auto",
		UpdatedAt:      time.Now(),
	})

	mgr.updateHookState(31412, 0, convMain, "PreToolUse")

	mgr.mu.RLock()
	bReal := mgr.bindingsByWT[31412]
	bOther, hasOther := mgr.bindingsByWT[7760]
	mgr.mu.RUnlock()

	if bReal.ConversationID != convMain || bReal.Source != "hook" {
		t.Fatalf("expected tab 31412 to own convMain via hook, got %+v", bReal)
	}
	if !hasOther || !bOther.Cleared || bOther.ConversationID != "" || bOther.PrevConvID != convMain || bOther.AgentPID != 51376 {
		t.Fatalf("expected auto-bound tab 7760 reverted cleanly to Cleared state, got has=%v binding=%+v", hasOther, bOther)
	}

	// setBinding and bindCmdlineIfAllowed must apply the same Cleared revert policy to conflicting auto tabs.
	convOther := "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff"
	mgr.setBinding(agyBinding{WTPID: 8801, AgentPID: 60001, Provider: providerAgy, ConversationID: convOther, Source: "auto", UpdatedAt: time.Now()})
	mgr.setBinding(agyBinding{WTPID: 8802, AgentPID: 60002, Provider: providerAgy, ConversationID: convOther, Source: "manual", UpdatedAt: time.Now()})
	mgr.mu.RLock()
	b8801, has8801 := mgr.bindingsByWT[8801]
	mgr.mu.RUnlock()
	if !has8801 || !b8801.Cleared || b8801.ConversationID != "" || b8801.PrevConvID != convOther {
		t.Fatalf("setBinding should revert conflicting auto tab cleanly to Cleared, got has=%v binding=%+v", has8801, b8801)
	}

	// backfillClearedAgent must refresh UpdatedAt and record AgentStartedAt so delayed CLI launch (>5s) is never misflagged as PID reuse.
	oldMark := time.Now().Add(-10 * time.Second)
	mgr.markTabFresh(9901, oldMark, providerAgy)
	mgr.mu.Lock()
	b9901 := mgr.bindingsByWT[9901]
	b9901.UpdatedAt = oldMark
	b9901.ClearedAt = oldMark
	mgr.bindingsByWT[9901] = b9901
	mgr.mu.Unlock()
	selfPID := uint32(os.Getpid())
	mgr.backfillClearedAgent(9901, oldMark, selfPID, providerAgy)
	mgr.mu.RLock()
	after9901 := mgr.bindingsByWT[9901]
	mgr.mu.RUnlock()
	if after9901.AgentPID != selfPID || after9901.AgentStartedAt.IsZero() || !after9901.UpdatedAt.After(oldMark) {
		t.Fatalf("backfillClearedAgent did not populate AgentStartedAt/UpdatedAt: %+v", after9901)
	}
}

func TestParseFirstTranscriptTimestampMultiProvider(t *testing.T) {
	tmp := t.TempDir()
	// Claude format: leading metadata lines without timestamp, then user line with timestamp.
	claudePath := filepath.Join(tmp, "claude.jsonl")
	claudeBody := "{\"type\":\"last-prompt\",\"leafUuid\":\"x\"}\n" +
		"{\"type\":\"mode\",\"mode\":\"normal\"}\n" +
		"{\"type\":\"user\",\"timestamp\":\"2026-12-27T11:16:42.500Z\",\"message\":{\"role\":\"user\",\"content\":\"hi\"}}\n"
	if err := os.WriteFile(claudePath, []byte(claudeBody), 0644); err != nil {
		t.Fatal(err)
	}
	ts := parseFirstTranscriptTimestamp(claudePath)
	want := time.Date(2026, 12, 27, 11, 16, 42, 500000000, time.UTC)
	if !ts.Equal(want) {
		t.Fatalf("claude first timestamp = %v, want %v", ts, want)
	}

	// Claude file-history-snapshot format with nested snapshot.timestamp.
	snapPath := filepath.Join(tmp, "claude-snap.jsonl")
	snapBody := "{\"type\":\"file-history-snapshot\",\"snapshot\":{\"timestamp\":\"2026-12-27T09:30:00Z\"}}\n"
	if err := os.WriteFile(snapPath, []byte(snapBody), 0644); err != nil {
		t.Fatal(err)
	}
	tsSnap := parseFirstTranscriptTimestamp(snapPath)
	wantSnap := time.Date(2026, 12, 27, 9, 30, 0, 0, time.UTC)
	if !tsSnap.Equal(wantSnap) {
		t.Fatalf("claude snapshot timestamp = %v, want %v", tsSnap, wantSnap)
	}

	// Codex format: nested payload.timestamp or top-level timestamp.
	codexPath := filepath.Join(tmp, "codex.jsonl")
	codexBody := "{\"type\":\"session_meta\",\"payload\":{\"timestamp\":\"2026-12-22T13:57:49Z\"}}\n"
	if err := os.WriteFile(codexPath, []byte(codexBody), 0644); err != nil {
		t.Fatal(err)
	}
	tsCodex := parseFirstTranscriptTimestamp(codexPath)
	wantCodex := time.Date(2026, 12, 22, 13, 57, 49, 0, time.UTC)
	if !tsCodex.Equal(wantCodex) {
		t.Fatalf("codex first timestamp = %v, want %v", tsCodex, wantCodex)
	}
}

func TestSessionStartAndAgentRestartInvalidation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)

	t1 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 27, 7, 0, 0, 0, time.UTC)
	if !sameSessionStart(t1, t1.Add(500*time.Millisecond)) {
		t.Fatalf("timestamps within 2s should match")
	}
	if sameSessionStart(t1, t2) {
		t.Fatalf("reused PID with different start time must not match")
	}
	if got := inferLaunchProvider("agxy --dangerously-skip-permissions"); got != providerAgy {
		t.Fatalf("inferLaunchProvider(agxy) = %q, want %q", got, providerAgy)
	}
	if got := inferLaunchProvider("claude --model sonnet"); got != providerClaude {
		t.Fatalf("inferLaunchProvider(claude) = %q, want %q", got, providerClaude)
	}
	if got := inferLaunchProvider("pwsh.exe"); got != "" {
		t.Fatalf("inferLaunchProvider(pwsh) = %q, want empty", got)
	}

	mgr := newAgyManager()
	oldConv := "77777777-7777-4777-8777-777777777777"
	mgr.setBinding(agyBinding{
		WTPID:            49052,
		AgentPID:         10001,
		SessionStartedAt: t2,
		ConversationID:   oldConv,
		Source:           "hook",
		UpdatedAt:        time.Now(),
	})

	// Restarting agent CLI inside the same tab must clear old conversation and record PrevConvID.
	agentStart := time.Now().Add(-2 * time.Second)
	rb1 := mgr.resetTabForNewAgent(49052, t2, 10001, 10002, agentStart, providerAgy, oldConv)
	if !rb1.Cleared || rb1.ConversationID != "" || rb1.PrevConvID != oldConv || rb1.AgentPID != 10002 {
		t.Fatalf("unexpected restart binding: %+v", rb1)
	}
	if !rb1.ClearedAt.Equal(agentStart) {
		t.Fatalf("expected ClearedAt to use newAgentStartedAt %v, got %v", agentStart, rb1.ClearedAt)
	}
	// Calling resetTabForNewAgent again for the same new AgentPID must be idempotent (preserve ClearedAt).
	time.Sleep(10 * time.Millisecond)
	rb2 := mgr.resetTabForNewAgent(49052, t2, 10001, 10002, time.Now(), providerAgy, oldConv)
	if !rb2.ClearedAt.Equal(rb1.ClearedAt) {
		t.Fatalf("expected idempotent ClearedAt, got %v vs %v", rb2.ClearedAt, rb1.ClearedAt)
	}
	// If expectedOldAgentPID does not match current binding (e.g. concurrent manual bind/hook), refuse to clobber.
	manualConv := "88888888-8888-4888-8888-888888888888"
	mgr.setBinding(agyBinding{
		WTPID:            49052,
		AgentPID:         0,
		SessionStartedAt: t2,
		ConversationID:   manualConv,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})
	rb3 := mgr.resetTabForNewAgent(49052, t2, 10001, 10003, time.Now(), providerAgy, oldConv)
	if rb3.Cleared || rb3.ConversationID != manualConv {
		t.Fatalf("resetTabForNewAgent clobbered concurrent manual binding: %+v", rb3)
	}
}

func TestCASBindingGuardsAndPersistence(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)

	convA := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	convB := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	convC := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	tStart := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)

	// 1. Legacy agy-bindings.json (without session_started_at/provider) loads cleanly,
	//    and saving omits runtime-only cleared_at field.
	mgr0 := newAgyManager()
	legacyJSON := `[{"wt_pid":2001,"agent_pid":3001,"conversation_id":"` + convA + `","source":"hook","updated_at":"2026-12-27T08:00:00Z"}]`
	if err := os.WriteFile(mgr0.bindingsFile(), []byte(legacyJSON), 0600); err != nil {
		t.Fatal(err)
	}
	mgr := newAgyManager()
	mgr.mu.RLock()
	loaded, ok := mgr.bindingsByWT[2001]
	mgr.mu.RUnlock()
	if !ok || loaded.ConversationID != convA || loaded.AgentPID != 3001 {
		t.Fatalf("failed to load legacy binding: ok=%v got=%+v", ok, loaded)
	}

	// 2. backfillBindingMeta updates missing metadata only when UpdatedAt matches, and never clobbers /clear.
	if !mgr.backfillBindingMeta(2001, convA, loaded.UpdatedAt, 3001, tStart, providerAgy) {
		t.Fatalf("expected backfillBindingMeta to succeed on unchanged binding")
	}
	rawSaved, err := os.ReadFile(mgr.bindingsFile())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawSaved), "cleared_at") {
		t.Fatalf("persisted agy-bindings.json should omit cleared_at, got: %s", string(rawSaved))
	}
	mgr.markTabCleared(2001)
	if mgr.backfillBindingMeta(2001, convA, loaded.UpdatedAt, 3001, tStart, providerAgy) {
		t.Fatalf("backfillBindingMeta must not overwrite cleared tab")
	}

	// 3. deleteBindingIfStale rejects mismatched ClearedAt / UpdatedAt stamps.
	mgr.mu.RLock()
	clearedB := mgr.bindingsByWT[2001]
	mgr.mu.RUnlock()
	if mgr.deleteBindingIfStale(2001, true, "", clearedB.AgentPID, clearedB.ClearedAt.Add(-time.Second)) {
		t.Fatalf("deleteBindingIfStale must reject stale ClearedAt")
	}
	if !mgr.deleteBindingIfStale(2001, true, "", clearedB.AgentPID, clearedB.ClearedAt) {
		t.Fatalf("deleteBindingIfStale should delete matching cleared binding")
	}

	// 4. bindIfUnbound binds an unbound tab once and rejects duplicate conversation or already-bound tab.
	if !mgr.bindIfUnbound(2002, agyBinding{AgentPID: 3002, SessionStartedAt: tStart, ConversationID: convB, Source: "auto"}) {
		t.Fatalf("bindIfUnbound should succeed on empty tab")
	}
	if mgr.bindIfUnbound(2002, agyBinding{AgentPID: 3002, SessionStartedAt: tStart, ConversationID: convC, Source: "auto"}) {
		t.Fatalf("bindIfUnbound must not overwrite already-bound tab")
	}
	if mgr.bindIfUnbound(2003, agyBinding{AgentPID: 3003, SessionStartedAt: tStart, ConversationID: convB, Source: "auto"}) {
		t.Fatalf("bindIfUnbound must not steal convB from tab 2002")
	}

	// 5. bindCmdlineIfAllowed must NOT overwrite a same-AgentPID live auto/hook switch or /clear.
	mgr.mu.RLock()
	b2002 := mgr.bindingsByWT[2002]
	mgr.mu.RUnlock()
	if mgr.bindCmdlineIfAllowed(2002, true, b2002.UpdatedAt, time.Time{}, agyBinding{
		AgentPID:         3002,
		SessionStartedAt: tStart,
		ConversationID:   convA,
		Source:           "cmdline",
	}) {
		t.Fatalf("bindCmdlineIfAllowed must not clobber same-AgentPID auto binding with immutable startup cmdCID")
	}
	mgr.markTabCleared(2002)
	if mgr.bindCmdlineIfAllowed(2002, true, b2002.UpdatedAt, time.Time{}, agyBinding{
		AgentPID:         3002,
		SessionStartedAt: tStart,
		ConversationID:   convA,
		Source:           "cmdline",
	}) {
		t.Fatalf("bindCmdlineIfAllowed must not clobber concurrent /clear")
	}

	// 6. backfillClearedAgent updates Provider to observed running child process provider.
	mgr.markTabFresh(2004, tStart, providerAgy)
	mgr.mu.RLock()
	fresh2004 := mgr.bindingsByWT[2004]
	mgr.mu.RUnlock()
	mgr.backfillClearedAgent(2004, fresh2004.ClearedAt, 3004, providerClaude)
	mgr.mu.RLock()
	after2004 := mgr.bindingsByWT[2004]
	mgr.mu.RUnlock()
	if after2004.AgentPID != 3004 || after2004.Provider != providerClaude {
		t.Fatalf("backfillClearedAgent did not update AgentPID/Provider: %+v", after2004)
	}

	// 7. queryProcessStartTime returns a valid non-zero timestamp for the current process.
	if st := queryProcessStartTime(uint32(os.Getpid())); st.IsZero() || st.After(time.Now().Add(5*time.Second)) {
		t.Fatalf("queryProcessStartTime(self) returned invalid time: %v", st)
	}
}

func TestMarkTabClearedAndFreshBinding(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)

	oldConv := "11111111-1111-4111-8111-111111111111"
	newConv := "22222222-2222-4222-8222-222222222222"
	mgr := newAgyManager()
	mgr.setBinding(agyBinding{
		WTPID:          12345,
		AgentPID:       54321,
		ConversationID: oldConv,
		Source:         "hook",
		RunState:       "idle",
		UpdatedAt:      time.Now(),
	})

	mgr.markTabCleared(12345)
	mgr.mu.RLock()
	b := mgr.bindingsByWT[12345]
	mgr.mu.RUnlock()
	if !b.Cleared || b.ConversationID != "" || b.PrevConvID != oldConv || b.Source != "clear" {
		t.Fatalf("unexpected cleared binding: %+v", b)
	}

	// Delayed Stop hook from the previous conversation right after /clear must be ignored.
	mgr.updateHookState(12345, 0, oldConv, "Stop")
	mgr.mu.RLock()
	b = mgr.bindingsByWT[12345]
	mgr.mu.RUnlock()
	if !b.Cleared || b.ConversationID != "" {
		t.Fatalf("delayed old Stop hook overwrote cleared state: %+v", b)
	}

	// A genuine new conversation hook must replace the cleared state immediately.
	mgr.updateHookState(12345, 0, newConv, "SessionStart")
	mgr.mu.RLock()
	b = mgr.bindingsByWT[12345]
	mgr.mu.RUnlock()
	if b.Cleared || b.ConversationID != newConv || b.Source != "hook" {
		t.Fatalf("new SessionStart hook did not bind new conversation: %+v", b)
	}
}

func TestCustomTitlesAndLatestTopicSummary(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	convID := "12345678-1234-4123-8123-123456789abc"
	mgr := newAgyManager()
	if got := mgr.setCustomTitle(convID, "  重构输入框\n与斜杠指令  "); got != "重构输入框 与斜杠指令" {
		t.Fatalf("unexpected sanitized custom title: %q", got)
	}
	// Reload from agy-titles.json and verify persistence.
	mgr2 := newAgyManager()
	if got := mgr2.getCustomTitle(convID); got != "重构输入框 与斜杠指令" {
		t.Fatalf("reloaded custom title mismatch: %q", got)
	}
	// Clearing custom title removes it cleanly.
	mgr2.setCustomTitle(convID, "")
	if got := mgr2.getCustomTitle(convID); got != "" {
		t.Fatalf("expected cleared custom title, got %q", got)
	}

	// summarizeLatestTopicTitle skips attachment lines, slash commands, and tiny acks.
	items := []AgyChatItem{
		{Role: "user", Content: "初始化项目结构"},
		{Role: "user", Content: "[附图路径: C:\\tmp\\a.png]\n优化手机端表格与输入工具栏"},
		{Role: "user", Content: "/compact"},
		{Role: "user", Content: "继续"},
	}
	if got := summarizeLatestTopicTitle(items); got != "优化手机端表格与输入工具栏" {
		t.Fatalf("summarizeLatestTopicTitle = %q, want latest meaningful topic", got)
	}
}

func TestUnifiedRunStateThinkingAndCacheConsistency(t *testing.T) {
	// 1. Unified effective run state: thinking/tool transcript stays running unless explicit idle hook + ✦ title.
	if got := resolveEffectiveRunState("running", "", "pwsh.exe"); got != "running" {
		t.Fatalf("running transcript with plain shell title should be running, got %q", got)
	}
	if got := resolveEffectiveRunState("running", "", "✦ old title"); got != "running" {
		t.Fatalf("running transcript without idle hook should not be overridden by stale ✦ title, got %q", got)
	}
	if got := resolveEffectiveRunState("running", "idle", "✦ finished"); got != "idle" {
		t.Fatalf("explicit idle hook + ✦ title should resolve idle, got %q", got)
	}
	if got := resolveEffectiveRunState("idle", "running", "⠐ Thinking"); got != "running" {
		t.Fatalf("spinner prefix ⠐ should resolve running, got %q", got)
	}
	if got := resolveEffectiveRunState("idle", "", "✳ Claude Code"); got != "idle" {
		t.Fatalf("Claude Code static idle prefix ✳ must stay idle, got %q", got)
	}
	if got := resolveEffectiveRunState("idle", "", "空闲状态还是有点奇怪，思考/处理中...也算空闲状态吗"); got != "idle" {
		t.Fatalf("user prompt text mentioning thinking must NOT falsely trigger isRunningTitle, got %q", got)
	}

	// 2. Unified cutoff: 3m old thinking/running-tool session MUST remain running (not flipped to idle at 2m).
	threeMinAgo := time.Now().Add(-3 * time.Minute)
	if got := applyTranscriptIdleCutoff("running", threeMinAgo, false); got != "running" {
		t.Fatalf("3m thinking session should stay running under 5m cutoff, got %q", got)
	}
	sevenMinAgo := time.Now().Add(-7 * time.Minute)
	if got := applyTranscriptIdleCutoff("running", sevenMinAgo, true); got != "running" {
		t.Fatalf("7m active tool session should stay running under 10m cutoff, got %q", got)
	}
	if got := applyTranscriptIdleCutoff("running", sevenMinAgo, false); got != "idle" {
		t.Fatalf("7m silent thinking session should expire to idle after 5m, got %q", got)
	}

	// 3. Claude thinking-only and stop_reason="tool_use" mid-turn messages must stay running.
	tmp := t.TempDir()
	claudeThinking := filepath.Join(tmp, "claude-thinking.jsonl")
	rawClaude := strings.Join([]string{
		`{"type":"user","timestamp":"2026-12-27T04:00:00Z","message":{"role":"user","content":"analyze this"}}`,
		`{"type":"assistant","timestamp":"2026-12-27T04:00:01Z","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"deep reasoning..."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(claudeThinking, []byte(rawClaude), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stClaude, _, _, err := parseClaudeJSONL(claudeThinking, 0)
	if err != nil || stClaude != "running" {
		t.Fatalf("claude thinking-only turn should be running, got state=%q err=%v", stClaude, err)
	}
	if _, qState, _ := quickExtractTailPreviewWithTool(providerClaude, []byte(rawClaude)); qState != "running" {
		t.Fatalf("quickExtractTailPreviewWithTool claude thinking-only = %q, want running", qState)
	}

	claudeMidText := filepath.Join(tmp, "claude-mid.jsonl")
	rawMid := strings.Join([]string{
		`{"type":"user","timestamp":"2026-12-27T04:00:00Z","message":{"role":"user","content":"check logs"}}`,
		`{"type":"assistant","timestamp":"2026-12-27T04:00:01Z","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"text","text":"Let me inspect the logs first."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(claudeMidText, []byte(rawMid), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stMid, _, _, err := parseClaudeJSONL(claudeMidText, 0)
	if err != nil || stMid != "running" {
		t.Fatalf("claude stop_reason=tool_use text should stay running, got state=%q err=%v", stMid, err)
	}

	// 4. getParsedTranscript cache hit MUST re-evaluate idle cutoff when modTime ages out.
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)
	convID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	tp := agyTranscriptPath(convID)
	if err := os.MkdirAll(filepath.Dir(tp), 0o755); err != nil {
		t.Fatal(err)
	}
	rawAgy := `{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"hello"}` + "\n"
	if err := os.WriteFile(tp, []byte(rawAgy), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := newAgyManager()
	c1, err := mgr.getParsedTranscript(convID)
	if err != nil || c1.runState != "running" {
		t.Fatalf("fresh USER_INPUT transcript should be running, got state=%q err=%v", c1.runState, err)
	}
	// Backdate mtime beyond 5m while keeping same size; verify cachedTranscript & metaCache both expire to idle.
	oldTime := time.Now().Add(-6 * time.Minute)
	if err := os.Chtimes(tp, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	// Simulate cache hit directly by preserving exact modNano while aging out.
	fi, err := os.Stat(tp)
	if err != nil {
		t.Fatal(err)
	}
	mgr.mu.Lock()
	mgr.transcriptCache[convID] = cachedTranscript{
		size:           fi.Size(),
		modNano:        fi.ModTime().UnixNano(),
		hasRunningTool: false,
		items:          c1.items,
		runState:       "running",
		lastSeq:        1,
	}
	mgr.mu.Unlock()
	c2, err := mgr.getParsedTranscript(convID)
	if err != nil || c2.runState != "idle" {
		t.Fatalf("aged cached transcript should re-evaluate to idle, got state=%q err=%v", c2.runState, err)
	}
	meta := mgr.summarizeConversationMetaCached(convID, fi)
	if meta.RunState != "idle" {
		t.Fatalf("aged cached meta should match idle, got %q", meta.RunState)
	}
}

func TestParseAgyTranscriptHydratesTruncatedFullContent(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)

	convID := "22222222-3333-4444-5555-666666666666"
	compactPath := agyTranscriptPath(convID)
	fullPath := agyFullTranscriptPath(convID)
	if err := os.MkdirAll(filepath.Dir(compactPath), 0o755); err != nil {
		t.Fatal(err)
	}

	fullUserReq := "请帮我完整分析以下长需求\n第二行关键细节"
	truncUserRaw := "<USER_REQUEST>\n请帮我<truncated 200 bytes>"
	fullUserRaw := "<USER_REQUEST>\n" + fullUserReq + "\n</USER_REQUEST>"

	fullTable := "| 层次 | 能做到什么 | 技术路线 |\n|---|---|---|\n| L1 | 实时只读同步 | 复用 Codex JSONL |\n| L2 | 终端接管续聊 | acode resume |\n| L3 | 直接操控 GUI | app-server |"
	truncatedTable := "| 层次 | 能做到什么 | 技术路线 |\n|---|---|---|\n| L1 | 实<truncated 571 bytes> | app-server |"

	compactLines := []string{
		`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","truncated_fields":["content"],"content":` + mustJSONQuote(t, truncUserRaw) + `}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","content":"huge tool output..."}`,
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","truncated_fields":["content"],"content":` + mustJSONQuote(t, truncatedTable) + `}`,
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","truncated_fields":["content"],"content":"oversized <truncated 9999999 bytes>"}`,
	}
	// Include a >1MB unrelated GENERIC line, an oversized >2MiB truncated step (safely skipped),
	// and omit trailing newline on the final line to cover EOF-without-LF handling.
	giantToolContent := strings.Repeat("X", 1200*1024)
	oversizedReply := strings.Repeat("Y", 2200*1024)
	fullLines := []string{
		`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":` + mustJSONQuote(t, fullUserRaw) + `}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","content":"` + giantToolContent + `"}`,
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":` + mustJSONQuote(t, fullTable) + `}`,
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"` + oversizedReply + `"}`,
	}
	if err := os.WriteFile(compactPath, []byte(strings.Join(compactLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, []byte(strings.Join(fullLines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}

	items, runState, lastSeq, err := parseAgyTranscript(convID, 0)
	if err != nil {
		t.Fatalf("parseAgyTranscript failed: %v", err)
	}
	if runState != "idle" || lastSeq != 4 || len(items) != 3 {
		t.Fatalf("unexpected parse result: runState=%q lastSeq=%d items=%d", runState, lastSeq, len(items))
	}
	if items[0].Role != "user" || items[0].Content != fullUserReq {
		t.Fatalf("truncated USER_INPUT not hydrated: role=%q content=%q", items[0].Role, items[0].Content)
	}
	got := items[1].Content
	if strings.Contains(got, "<truncated") {
		t.Fatalf("expected hydrated full table without <truncated>, got: %q", got)
	}
	if got != fullTable {
		t.Fatalf("hydrated content mismatch:\ngot:  %q\nwant: %q", got, fullTable)
	}
	// Step 4 exceeds 2 MiB safety cap so it must degrade gracefully to compact text without panicking/OOM.
	if !strings.Contains(items[2].Content, "oversized") {
		t.Fatalf("expected oversized step to preserve compact fallback, got %q", items[2].Content)
	}
}

func mustJSONQuote(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestResolveWriteTargetStrictBinding(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)

	convA := "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa"
	convB := "bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb"
	mgr := newAgyManager()

	// Unbound conversation with stale reqPID must fail with errWriteTargetConflict (never fall back to reqPID).
	if _, _, err := mgr.resolveWriteTarget(convA, 999999, nil); !errors.Is(err, errWriteTargetConflict) {
		t.Fatalf("expected errWriteTargetConflict for unbound conv with stale reqPID, got %v", err)
	}
	// Blank request with dead/non-agent reqPID must also fail with errWriteTargetConflict.
	if _, _, err := mgr.resolveWriteTarget("", 999999, nil); !errors.Is(err, errWriteTargetConflict) {
		t.Fatalf("expected errWriteTargetConflict for dead blank tab reqPID, got %v", err)
	}

	// Register a live session file on disk for self PID so resolveBindingFast treats it as live.
	selfPID := uint32(os.Getpid())
	sf := SessionFile{
		PID:       selfPID,
		Addr:      "127.0.0.1:1",
		Token:     "tok",
		Title:     "test",
		StartedAt: time.Now(),
	}
	sp, err := writeSessionFile(sf)
	if err != nil {
		t.Fatalf("writeSessionFile failed: %v", err)
	}
	defer os.Remove(sp)

	// Tab is currently bound to convB; writing to convA with that tab's PID must fail with conflict.
	mgr.setBinding(agyBinding{
		WTPID:            selfPID,
		AgentPID:         selfPID,
		SessionStartedAt: sf.StartedAt,
		ConversationID:   convB,
		Source:           "hook",
		UpdatedAt:        time.Now(),
	})
	if _, _, err := mgr.resolveWriteTarget(convA, selfPID, nil); !errors.Is(err, errWriteTargetConflict) {
		t.Fatalf("expected conflict when tab switched from convA to convB, got %v", err)
	}
	// Writing to convB with matching tab PID must succeed.
	gotCID, gotPID, err := mgr.resolveWriteTarget(convB, selfPID, nil)
	if err != nil || gotCID != convB || gotPID != selfPID {
		t.Fatalf("expected match for convB, got cid=%q pid=%d err=%v", gotCID, gotPID, err)
	}

	// After /clear, writing with old convB + selfPID must be rejected with conflict.
	mgr.markTabCleared(selfPID)
	if _, _, err := mgr.resolveWriteTarget(convB, selfPID, nil); !errors.Is(err, errWriteTargetConflict) {
		t.Fatalf("expected conflict after /clear for stale convB, got %v", err)
	}
	// Blank write to the cleared live AI tab must succeed.
	gotCID, gotPID, err = mgr.resolveWriteTarget("", selfPID, nil)
	if err != nil || gotCID != "" || gotPID != selfPID {
		t.Fatalf("expected blank write to cleared live tab to succeed, got cid=%q pid=%d err=%v", gotCID, gotPID, err)
	}
}

func TestSendAgyQuestionAnswersBounds(t *testing.T) {
	qs := []AgyQuestion{{Question: "Pick", Options: []string{"A", "B"}}}
	// Massive selected index must fail immediately without allocating giant chunk slice.
	if err := sendAgyQuestionAnswers(12345, qs, []agyAnswerItem{{SelectedIndices: []int{10_000_000}}}); err == nil {
		t.Fatalf("expected out-of-bounds error for huge SelectedIndices")
	}
	// Too many answers must fail immediately.
	tooMany := make([]agyAnswerItem, maxAnswerQuestions+1)
	if err := sendAgyQuestionAnswers(12345, qs, tooMany); err == nil {
		t.Fatalf("expected error for >maxAnswerQuestions answers")
	}
}

func TestQueueAckTimeoutAndDirectSendExclusion(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)

	convID := "cccccccc-3333-4333-8333-cccccccccccc"
	selfPID := uint32(os.Getpid())
	sf := SessionFile{
		PID:       selfPID,
		Addr:      "127.0.0.1:1",
		Token:     "tok",
		Title:     "test",
		StartedAt: time.Now(),
	}
	sp, err := writeSessionFile(sf)
	if err != nil {
		t.Fatalf("writeSessionFile failed: %v", err)
	}
	defer os.Remove(sp)

	mgr := newAgyManager()
	mgr.setBinding(agyBinding{
		WTPID:            selfPID,
		AgentPID:         selfPID,
		SessionStartedAt: sf.StartedAt,
		ConversationID:   convID,
		Source:           "hook",
		RunState:         "idle",
		UpdatedAt:        time.Now(),
	})

	store := newAgyQueueStore(filepath.Join(tmp, "queues.json"))
	if _, _, err := store.Enqueue(convID, selfPID, "first prompt", "id-1"); err != nil {
		t.Fatal(err)
	}

	origSend := queueSendPromptFn
	defer func() { queueSendPromptFn = origSend }()

	// 1. While BeginDirectSend is active, DrainOnce must NOT pop the queue.
	sendCalls := 0
	queueSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		sendCalls++
		return nil
	}
	dk := store.BeginDirectSend(convID, selfPID)
	if n := store.DrainOnce(mgr, nil); n != 0 || sendCalls != 0 {
		t.Fatalf("DrainOnce popped during active direct send: n=%d calls=%d", n, sendCalls)
	}
	store.EndDirectSend(dk, 0, false)

	// 2. When send fails with ErrBrokerAckTimeout, item must NOT be reinserted (prevent double-execution).
	queueSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		sendCalls++
		return fmt.Errorf("%w: simulated ack timeout", ErrBrokerAckTimeout)
	}
	_ = store.DrainOnce(mgr, nil)
	if sendCalls != 1 {
		t.Fatalf("expected 1 send attempt, got %d", sendCalls)
	}
	if rem := store.List(convID, selfPID); len(rem) != 0 {
		t.Fatalf("expected 0 remaining items after ErrBrokerAckTimeout (no double-send reinsert), got %d", len(rem))
	}

	// 3. Definite pre-write failure must reinsert item to front.
	if _, _, err := store.Enqueue(convID, selfPID, "second prompt", "id-2"); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	delete(store.dispatch, queueSessionKey(convID, selfPID))
	store.mu.Unlock()
	queueSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		return errors.New("dial tcp refused")
	}
	_ = store.DrainOnce(mgr, nil)
	if rem := store.List(convID, selfPID); len(rem) != 1 || rem[0].ID != "id-2" {
		t.Fatalf("expected pre-write error to preserve item id-2 in queue, got %+v", rem)
	}
}

func TestUpdateHookStatePreventsCrossConversationPeerHijack(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", "")
	t.Setenv("WT_MIRROR_STATE_DIR", "")
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("HOME", tmp)

	convA := "11111111-1111-4111-8111-111111111111"
	convB := "22222222-2222-4222-8222-222222222222"
	convC := "33333333-3333-4333-8333-333333333333"
	for _, cid := range []string{convA, convB, convC} {
		tp := agyTranscriptPath(cid)
		if err := os.MkdirAll(filepath.Dir(tp), 0700); err != nil {
			t.Fatal(err)
		}
		line := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-28T03:00:00Z","content":"hello"}` + "\n"
		if err := os.WriteFile(tp, []byte(line), 0600); err != nil {
			t.Fatal(err)
		}
	}

	selfPID := uint32(os.Getpid())
	parentPID := uint32(os.Getppid())
	if parentPID == 0 || parentPID == selfPID || !isProcessAlive(parentPID) {
		t.Fatalf("expected live parent PID distinct from selfPID (self=%d parent=%d)", selfPID, parentPID)
	}
	wtA := selfPID
	wtB := parentPID
	now := time.Now()
	spA, err := writeSessionFile(SessionFile{PID: wtA, Addr: "127.0.0.1:1", Token: "a", Title: "tabA", StartedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(spA)
	spB, err := writeSessionFile(SessionFile{PID: wtB, Addr: "127.0.0.1:2", Token: "b", Title: "tabB", StartedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(spB)

	mgr := newAgyManager()
	mgr.setBinding(agyBinding{
		WTPID:            wtA,
		AgentPID:         selfPID,
		SessionStartedAt: now,
		Provider:         providerAgy,
		ConversationID:   convA,
		Source:           "hook",
		RunState:         "running",
		UpdatedAt:        now,
	})
	mgr.setBinding(agyBinding{
		WTPID:            wtB,
		AgentPID:         selfPID,
		SessionStartedAt: now,
		Provider:         providerAgy,
		ConversationID:   convB,
		Source:           "auto",
		RunState:         "running",
		UpdatedAt:        now,
	})

	// 1. Peer Stop hook for convB arriving under wtA must NOT hijack wtA or clear wtB;
	// instead it forwards runState="idle" to wtB.
	mgr.updateHookState(wtA, 0, convB, "Stop")
	mgr.mu.RLock()
	bA := mgr.bindingsByWT[wtA]
	bB := mgr.bindingsByWT[wtB]
	mgr.mu.RUnlock()
	if bA.ConversationID != convA || bA.Cleared {
		t.Fatalf("expected wtA to remain bound to convA, got %+v", bA)
	}
	if bB.ConversationID != convB || bB.Cleared || bB.RunState != "idle" {
		t.Fatalf("expected wtB to keep convB with forwarded idle state, got %+v", bB)
	}

	// 2. Peer PreToolUse hook for convB arriving under wtA while wtB is live must NOT hijack wtA or clear wtB.
	mgr.updateHookState(wtA, 0, convB, "PreToolUse")
	mgr.mu.RLock()
	bA = mgr.bindingsByWT[wtA]
	bB = mgr.bindingsByWT[wtB]
	mgr.mu.RUnlock()
	if bA.ConversationID != convA || bA.Cleared {
		t.Fatalf("expected wtA to remain bound to convA on peer PreToolUse, got %+v", bA)
	}
	if bB.ConversationID != convB || bB.Cleared || bB.RunState != "running" {
		t.Fatalf("expected wtB to keep convB with forwarded running state, got %+v", bB)
	}

	// 3. Stray Stop hook for an unbound convC arriving under already-bound wtA must NOT switch wtA.
	mgr.updateHookState(wtA, 0, convC, "Stop")
	mgr.mu.RLock()
	bA = mgr.bindingsByWT[wtA]
	mgr.mu.RUnlock()
	if bA.ConversationID != convA || bA.Cleared {
		t.Fatalf("expected stray Stop hook not to overwrite wtA binding, got %+v", bA)
	}

	// 4. If wtB's agent process exited (dead AgentPID), PreToolUse on wtA for convB MUST allow takeover.
	mgr.setBinding(agyBinding{
		WTPID:            wtB,
		AgentPID:         999999,
		SessionStartedAt: now,
		Provider:         providerAgy,
		ConversationID:   convB,
		Source:           "auto",
		RunState:         "idle",
		UpdatedAt:        now,
	})
	mgr.updateHookState(wtA, 0, convB, "PreToolUse")
	mgr.mu.RLock()
	bA = mgr.bindingsByWT[wtA]
	mgr.mu.RUnlock()
	if bA.ConversationID != convB || bA.Cleared {
		t.Fatalf("expected PreToolUse takeover when other owner agent exited, got %+v", bA)
	}

	// 5. Explicit SessionStart (e.g. user ran /resume convA in wtA while wtB owns convA) MUST still switch wtA cleanly.
	mgr.setBinding(agyBinding{
		WTPID:            wtB,
		AgentPID:         selfPID,
		SessionStartedAt: now,
		Provider:         providerAgy,
		ConversationID:   convA,
		Source:           "hook",
		RunState:         "idle",
		UpdatedAt:        now,
	})
	mgr.updateHookState(wtA, 0, convA, "SessionStart")
	mgr.mu.RLock()
	bA = mgr.bindingsByWT[wtA]
	mgr.mu.RUnlock()
	if bA.ConversationID != convA || bA.Cleared {
		t.Fatalf("expected SessionStart to switch wtA to convA, got %+v", bA)
	}

	// 6. After /clear on wtA, PreToolUse for convC MUST bind wtA cleanly.
	mgr.markTabCleared(wtA)
	mgr.updateHookState(wtA, 0, convC, "PreToolUse")
	mgr.mu.RLock()
	bA = mgr.bindingsByWT[wtA]
	mgr.mu.RUnlock()
	if bA.ConversationID != convC || bA.Cleared {
		t.Fatalf("expected cleared wtA to bind convC on PreToolUse, got %+v", bA)
	}

	// 7. Claude Code sessions (provider != agy) are NOT blocked by the providerAgy peer guard.
	claudeA := "claude:aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa"
	claudeB := "claude:bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb"
	mgr.setBinding(agyBinding{
		WTPID:            wtA,
		AgentPID:         selfPID,
		SessionStartedAt: now,
		Provider:         providerClaude,
		ConversationID:   claudeA,
		Source:           "hook",
		RunState:         "running",
		UpdatedAt:        now,
	})
	mgr.setBinding(agyBinding{
		WTPID:            wtB,
		AgentPID:         selfPID,
		SessionStartedAt: now,
		Provider:         providerClaude,
		ConversationID:   claudeB,
		Source:           "hook",
		RunState:         "idle",
		UpdatedAt:        now,
	})
	mgr.updateHookState(wtA, 0, claudeB, "PreToolUse")
	mgr.mu.RLock()
	bA = mgr.bindingsByWT[wtA]
	mgr.mu.RUnlock()
	if bA.ConversationID != claudeB || bA.Cleared {
		t.Fatalf("expected Claude PreToolUse not to be blocked by agy peer guard, got %+v", bA)
	}
}

func TestHookNotifyExtractsConvAndPostsLoopback(t *testing.T) {
	if got := extractHookConvID("  aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa \n", nil); got != "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa" {
		t.Fatalf("unexpected env convID: %q", got)
	}

	// Small valid Claude JSON stdin.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.WriteString(`{"session_id":"claude-sess-99"}`)
	_ = w.Close()
	gotStdin := extractHookConvID("", r)
	_ = r.Close()
	if gotStdin != "claude:claude-sess-99" {
		t.Fatalf("expected claude stdin convID, got %q", gotStdin)
	}

	// Large (>8KB) valid Claude PreToolUse JSON stdin.
	rLarge, wLarge, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = wLarge.WriteString(`{"session_id":"claude-large-12k","tool_input":{"content":"` + strings.Repeat("x", 12*1024) + `"}}`)
		_ = wLarge.Close()
	}()
	gotLarge := extractHookConvID("", rLarge)
	_ = rLarge.Close()
	if gotLarge != "claude:claude-large-12k" {
		t.Fatalf("expected >8KB claude stdin convID, got %q", gotLarge)
	}

	// Massive (>maxHookStdinBytes) truncated Claude PreToolUse JSON stdin via regex fallback.
	rTrunc, wTrunc, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = wTrunc.WriteString(`{"session_id":"claude-trunc-300k","tool_input":{"content":"` + strings.Repeat("y", maxHookStdinBytes+8192) + `"}}`)
		_ = wTrunc.Close()
	}()
	gotTrunc := extractHookConvID("", rTrunc)
	_ = rTrunc.Close()
	if gotTrunc != "claude:claude-trunc-300k" {
		t.Fatalf("expected truncated >256KB claude stdin convID fallback, got %q", gotTrunc)
	}

	var gotTok string
	var gotPayload struct {
		WTPID          uint32 `json:"wt_pid"`
		AgyPID         uint32 `json:"agy_pid"`
		ConversationID string `json:"conversation_id"`
		Event          string `json:"event"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		gotTok = req.Header.Get("X-Hook-Token")
		_ = json.NewDecoder(req.Body).Decode(&gotPayload)
		rw.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	if err := postHookNotification(srv.URL, "secret-hook-tok", 7788, 4242, "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa", "Stop"); err != nil {
		t.Fatalf("postHookNotification failed: %v", err)
	}
	if gotTok != "secret-hook-tok" || gotPayload.WTPID != 7788 || gotPayload.AgyPID != 4242 || gotPayload.Event != "Stop" || gotPayload.ConversationID != "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa" {
		t.Fatalf("unexpected hook post: tok=%q payload=%+v", gotTok, gotPayload)
	}

	if !isOurHookCommand(`"C:\bin\iflyterm.exe" hook notify --port 7681 --event Stop`) {
		t.Fatal("expected native hook notify command to be recognized")
	}
	if !isOurHookCommand(`'/opt/my tool/bin' hook notify --port 7681 --event Stop`) {
		t.Fatal("expected renamed binary hook notify command with --port and --event to be recognized")
	}
	if !isOurHookCommand(`pwsh -File "agy-wt-bridge.ps1" -Event Stop`) {
		t.Fatal("expected legacy ps1 hook command to be recognized")
	}
	if isOurHookCommand(`powershell -File "peon.ps1"`) || isOurHookCommand(`other hook notify --port 9000`) {
		t.Fatal("unrelated hook command must NOT match isOurHookCommand")
	}

	// Verify mergeHooksJSON migrates legacy hooks -> native hook notify, preserves third-party hooks,
	// and cleanly removes our hooks on uninstall.
	hooksFile := filepath.Join(t.TempDir(), "hooks.json")
	legacyJSON := `{
  "hooks": {
    "Stop": [
      {"matcher": "", "hooks": [{"type": "command", "command": "pwsh -File agy-wt-bridge.ps1 -Event Stop"}]},
      {"matcher": "", "hooks": [{"type": "command", "command": "echo keep-me"}]}
    ],
    "PreToolUse": [
      {"matcher": "", "hooks": [{"type": "command", "command": "/home/demo/.local/bin/iflyterm-hook.sh PreToolUse"}]}
    ]
  }
}`
	if err := os.WriteFile(hooksFile, []byte(legacyJSON), 0600); err != nil {
		t.Fatal(err)
	}
	if err := mergeHooksJSON(hooksFile, `"/usr/local/bin/iflyterm" hook notify --port 7681 --event `, true); err != nil {
		t.Fatalf("mergeHooksJSON install failed: %v", err)
	}
	rawAfterInstall, err := os.ReadFile(hooksFile)
	if err != nil {
		t.Fatal(err)
	}
	sAfterInstall := string(rawAfterInstall)
	if strings.Contains(sAfterInstall, "agy-wt-bridge.ps1") || strings.Contains(sAfterInstall, "iflyterm-hook.sh") {
		t.Fatalf("expected legacy hooks to be replaced, got:\n%s", sAfterInstall)
	}
	if !strings.Contains(sAfterInstall, "echo keep-me") || !strings.Contains(sAfterInstall, "hook notify --port 7681 --event Stop") {
		t.Fatalf("expected third-party hook preserved and native hook installed, got:\n%s", sAfterInstall)
	}
	if err := mergeHooksJSON(hooksFile, "", false); err != nil {
		t.Fatalf("mergeHooksJSON uninstall failed: %v", err)
	}
	rawAfterUninstall, err := os.ReadFile(hooksFile)
	if err != nil {
		t.Fatal(err)
	}
	sAfterUninstall := string(rawAfterUninstall)
	if strings.Contains(sAfterUninstall, "hook notify") {
		t.Fatalf("expected native hooks removed on uninstall, got:\n%s", sAfterUninstall)
	}
	if !strings.Contains(sAfterUninstall, "echo keep-me") {
		t.Fatalf("expected third-party hook preserved after uninstall, got:\n%s", sAfterUninstall)
	}
}

func TestPersistClearedTombstoneAcrossRestartAndHistoryClear(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	oldConv := "23a4291a-6971-4f9b-a0f0-63ce3fb85fea"
	newConv := "69d1293d-6052-4579-a02e-e03e2cd656c8"
	sessionStart := time.Now().Add(-20 * time.Minute).Truncate(time.Second)

	// 1. Persisting a cleared tombstone survives a full agyManager restart (loadBindings),
	//    while normal non-cleared bindings still omit cleared_at.
	mgr := newAgyManager()
	mgr.setBinding(agyBinding{
		WTPID:            39400,
		AgentPID:         32376,
		SessionStartedAt: sessionStart,
		Provider:         providerAgy,
		ConversationID:   oldConv,
		Source:           "hook",
		UpdatedAt:        sessionStart.Add(2 * time.Minute),
	})
	rawActive, err := os.ReadFile(mgr.bindingsFile())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawActive), "cleared_at") {
		t.Fatalf("non-cleared persisted binding must omit cleared_at, got: %s", string(rawActive))
	}

	mgr.markTabCleared(39400)
	mgrReloaded := newAgyManager()
	mgrReloaded.mu.RLock()
	reloaded, ok := mgrReloaded.bindingsByWT[39400]
	mgrReloaded.mu.RUnlock()
	if !ok || !reloaded.Cleared || reloaded.ConversationID != "" || reloaded.PrevConvID != oldConv || reloaded.ClearedAt.IsZero() {
		t.Fatalf("cleared tombstone did not survive restart: ok=%v got=%+v", ok, reloaded)
	}

	// 2. history.jsonl /clear detection parses both ms/sec timestamps, skips non-reset lines,
	//    and honors resume-and-continue when transcript ModTime is after clearAt + 2s.
	clearTime := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
	oldTranscriptDir := filepath.Join(tmp, "brain", oldConv, ".system_generated", "logs")
	if err := os.MkdirAll(oldTranscriptDir, 0700); err != nil {
		t.Fatal(err)
	}
	oldTranscriptPath := filepath.Join(oldTranscriptDir, "transcript.jsonl")
	if err := os.WriteFile(oldTranscriptPath, []byte("{\"step_index\":0,\"type\":\"user\",\"text\":\"hi\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	oldMod := clearTime.Add(-2 * time.Minute)
	if err := os.Chtimes(oldTranscriptPath, oldMod, oldMod); err != nil {
		t.Fatal(err)
	}

	histPath := filepath.Join(tmp, "history.jsonl")
	histContent := strings.Join([]string{
		`{"display":"hello world","timestamp":` + fmt.Sprintf("%d", oldMod.UnixMilli()) + `,"conversationId":"` + oldConv + `"}`,
		`{"display":"/clear","timestamp":` + fmt.Sprintf("%d", clearTime.UnixMilli()) + `,"conversationId":"` + oldConv + `","type":"slash_command"}`,
		`{"display":"/new","timestamp":` + fmt.Sprintf("%d", clearTime.Add(-time.Minute).Unix()) + `,"conversation_id":"` + newConv + `","type":"slash_command"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(histPath, []byte(histContent), 0600); err != nil {
		t.Fatal(err)
	}

	clears := loadAgyHistoryClears()
	if gotAt, ok := isAgyConvClearedByHistory(oldConv, oldMod, clears); !ok || !gotAt.Equal(clearTime) {
		t.Fatalf("expected oldConv cleared at %v, got ok=%v at=%v", clearTime, ok, gotAt)
	}
	// If transcript was later modified strictly after clearTime + 2s (resumed & continued), not cleared.
	if _, ok := isAgyConvClearedByHistory(oldConv, clearTime.Add(10*time.Second), clears); ok {
		t.Fatalf("resumed conversation with newer transcript activity must not be reported as cleared")
	}
	// Non-agy providers must never match agy history.jsonl.
	if _, ok := isAgyConvClearedByHistory("claude:"+oldConv, oldMod, clears); ok {
		t.Fatalf("non-agy provider must not match agy history.jsonl")
	}

	// 3. markTabClearedFromHistory performs CAS on expectedConvID + expectedUpdatedAt and persists tombstone.
	autoUpdated := clearTime.Add(3 * time.Minute)
	mgr2 := newAgyManager()
	mgr2.setBinding(agyBinding{
		WTPID:            39401,
		AgentPID:         32377,
		SessionStartedAt: sessionStart,
		Provider:         providerAgy,
		ConversationID:   oldConv,
		Source:           "auto",
		UpdatedAt:        autoUpdated,
	})
	if _, ok := mgr2.markTabClearedFromHistory(39401, oldConv, autoUpdated.Add(-time.Second), clearTime); ok {
		t.Fatalf("markTabClearedFromHistory must reject mismatched UpdatedAt")
	}
	cb, ok := mgr2.markTabClearedFromHistory(39401, oldConv, autoUpdated, clearTime)
	if !ok || !cb.Cleared || cb.ConversationID != "" || cb.PrevConvID != oldConv || !cb.ClearedAt.Equal(clearTime) {
		t.Fatalf("markTabClearedFromHistory unexpected result: ok=%v cb=%+v", ok, cb)
	}
	// Reloading after history-triggered clear keeps the tombstone at clearTime.
	mgr3 := newAgyManager()
	mgr3.mu.RLock()
	reloaded2, ok := mgr3.bindingsByWT[39401]
	mgr3.mu.RUnlock()
	if !ok || !reloaded2.Cleared || reloaded2.PrevConvID != oldConv || !reloaded2.ClearedAt.Equal(clearTime) {
		t.Fatalf("history-cleared tombstone not persisted: ok=%v got=%+v", ok, reloaded2)
	}

	// 4. shouldClearBindingByHistory protects newly started agy --resume inside an older tab,
	//    and protects explicit manual/cmdline resume within 2s after /clear.
	tabOldStart := clearTime.Add(-10 * time.Minute)
	newAgentStart := clearTime.Add(5 * time.Minute)
	resumedAutoBinding := agyBinding{
		Source:         "auto",
		UpdatedAt:      newAgentStart.Add(3 * time.Second),
		AgentStartedAt: newAgentStart,
	}
	if shouldClearBindingByHistory(resumedAutoBinding, tabOldStart, newAgentStart, clearTime) {
		t.Fatalf("newly started agy --resume in older tab must NOT be cleared by older /clear")
	}
	manualResumeSoon := agyBinding{
		Source:    "manual",
		UpdatedAt: clearTime.Add(500 * time.Millisecond),
	}
	if shouldClearBindingByHistory(manualResumeSoon, tabOldStart, tabOldStart, clearTime) {
		t.Fatalf("explicit manual resume right after /clear must NOT be detached")
	}
	staleAutoAfterRestart := agyBinding{
		Source:         "auto",
		UpdatedAt:      clearTime.Add(7 * time.Minute),
		AgentStartedAt: tabOldStart,
	}
	if !shouldClearBindingByHistory(staleAutoAfterRestart, tabOldStart, tabOldStart, clearTime) {
		t.Fatalf("stale auto binding grafted onto already-cleared conv after restart MUST be cleared")
	}

	// 5. Tail-read (>256 KiB), oversized single trailing line, and file deletion cache invalidation.
	paddingLine := `{"display":"` + strings.Repeat("x", 1024) + `","timestamp":1700000000000}` + "\n"
	tailClearTime := time.Now().Add(-30 * time.Second).Truncate(time.Second)
	tailLine := `{"display":"/clear","timestamp":` + fmt.Sprintf("%d", tailClearTime.UnixMilli()) + `,"conversationId":"` + newConv + `","type":"slash_command"}` + "\n"
	bigHist := strings.Repeat(paddingLine, 300) + tailLine
	if err := os.WriteFile(histPath, []byte(bigHist), 0600); err != nil {
		t.Fatal(err)
	}
	bigClears := loadAgyHistoryClears()
	if gotAt, ok := isAgyConvClearedByHistory(newConv, tailClearTime.Add(-time.Minute), bigClears); !ok || !gotAt.Equal(tailClearTime) {
		t.Fatalf("expected >256KiB tail-read to find trailing /clear, got ok=%v at=%v", ok, gotAt)
	}
	// Oversized single trailing line (>256 KiB without newline) must return nil and cache cleanly.
	if err := os.WriteFile(histPath, []byte(strings.Repeat("a", agyHistoryClearTailBytes+1024)), 0600); err != nil {
		t.Fatal(err)
	}
	if got := loadAgyHistoryClears(); got != nil {
		t.Fatalf("expected nil clears on oversized single line, got %+v", got)
	}
	// Deleting history.jsonl invalidates cache and returns nil.
	if err := os.Remove(histPath); err != nil {
		t.Fatal(err)
	}
	if got := loadAgyHistoryClears(); got != nil {
		t.Fatalf("expected nil clears after history.jsonl removal, got %+v", got)
	}
}

func TestNestedCLIHookCannotHijackLiveParentTab(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	origResolve := resolveHookAncestorsFn
	origNonInteractive := isHookAgentNonInteractiveFn
	origVerifyAlive := verifyHookOwnerAgentAliveFn
	t.Cleanup(func() {
		resolveHookAncestorsFn = origResolve
		isHookAgentNonInteractiveFn = origNonInteractive
		verifyHookOwnerAgentAliveFn = origVerifyAlive
	})

	parentConv := "da027006-558a-4215-9380-abc6037f8e67"
	nestedConv := "f04744d7-8d87-44de-b3e6-1882b54ef352"
	restartedConv := "c9659705-5dfc-4045-91ee-14da79165a52"

	// Create confirmed main transcripts (step_index 0 USER_INPUT) for all three so
	// isConfirmedMainAgyTranscript returns true just like real `agy -p` invocations.
	for _, cid := range []string{parentConv, nestedConv, restartedConv} {
		dir := filepath.Join(tmp, "brain", cid, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		line := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"hi"}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(line), 0600); err != nil {
			t.Fatal(err)
		}
	}

	const (
		wtPID        uint32 = 2404
		claudeWTPID  uint32 = 2406
		nestedAgent  uint32 = 55101
		restartedPID uint32 = 55102
	)
	// Use the current test process PID as parentAgent so queryProcessStartTime returns a real
	// non-zero start time on Windows/Linux/macOS, letting us verify the steady-state fast-path too.
	parentAgent := uint32(os.Getpid())
	parentStart := queryProcessStartTime(parentAgent)

	mgr := newAgyManager()
	mgr.setBinding(agyBinding{
		WTPID:          wtPID,
		AgentPID:       parentAgent,
		AgentStartedAt: parentStart,
		Provider:       providerAgy,
		ConversationID: parentConv,
		Source:         "hook",
		RunState:       "idle",
		UpdatedAt:      time.Now(),
	})

	// 1. Nested child CLI (different agentPID) while parentAgent is STILL alive must NOT hijack wtPID,
	//    must NOT perturb RunState, and must NOT clear parent tab's manual dismissed state.
	mgr.dismissed.Dismiss(parentConv, wtPID, 0)
	resolveHookAncestorsFn = func(startPID uint32) (uint32, uint32) {
		return wtPID, startPID
	}
	nonInteractiveCalls := 0
	isHookAgentNonInteractiveFn = func(prov string, pid uint32) bool {
		nonInteractiveCalls++
		return false
	}
	verifyHookOwnerAgentAliveFn = func(pid uint32, prov string, start, updated time.Time) bool {
		return pid == parentAgent
	}

	mgr.updateHookStateWithMeta(wtPID, nestedAgent, nestedConv, "SessionStart", "")
	mgr.updateHookStateWithMeta(wtPID, nestedAgent, nestedConv, "PreToolUse", "")
	mgr.mu.RLock()
	got := mgr.bindingsByWT[wtPID]
	mgr.mu.RUnlock()
	if got.ConversationID != parentConv || got.AgentPID != parentAgent || got.RunState != "idle" {
		t.Fatalf("nested child CLI hijacked or perturbed live parent tab: got=%+v", got)
	}
	if !mgr.dismissed.IsDismissed(parentConv, wtPID, 0) {
		t.Fatalf("rejected nested child hook must not clear parent tab dismissed state")
	}

	// 1b. Nested child CLI reporting the SAME convID (e.g. inherited env var) must NOT overwrite
	//     prev.AgentPID / AgentStartedAt while parentAgent is still alive.
	mgr.updateHookStateWithMeta(wtPID, nestedAgent, parentConv, "PreToolUse", "")
	mgr.mu.RLock()
	got = mgr.bindingsByWT[wtPID]
	mgr.mu.RUnlock()
	if got.ConversationID != parentConv || got.AgentPID != parentAgent {
		t.Fatalf("same-conv nested child overwrote live parent AgentPID: got=%+v", got)
	}

	// 1c. Steady-state hook from the already-bound interactive parentAgent skips redundant
	//     isHookAgentNonInteractiveFn probing when AgentStartedAt matches (avoids macOS ps exec).
	if !parentStart.IsZero() {
		beforeCalls := nonInteractiveCalls
		mgr.updateHookStateWithMeta(wtPID, parentAgent, parentConv, "PreToolUse", "")
		if nonInteractiveCalls != beforeCalls {
			t.Fatalf("expected steady-state hook from bound parentAgent to skip cmdline probe, calls %d -> %d", beforeCalls, nonInteractiveCalls)
		}
	}

	// 2. Non-interactive headless CLI (`agy -p` / `claude -p`) must be ignored even on an unbound tab,
	//    and must not clear dismissed state on an existing conversation.
	mgr.dismissed.Dismiss(nestedConv, wtPID+10, 0)
	isHookAgentNonInteractiveFn = func(prov string, pid uint32) bool { return pid == nestedAgent }
	mgr.updateHookStateWithMeta(wtPID+10, nestedAgent, nestedConv, "PreToolUse", "")
	mgr.mu.RLock()
	_, boundHeadless := mgr.bindingsByWT[wtPID+10]
	mgr.mu.RUnlock()
	if boundHeadless {
		t.Fatalf("non-interactive headless CLI hook must not bind a tab")
	}
	if !mgr.dismissed.IsDismissed(nestedConv, wtPID+10, 0) {
		t.Fatalf("rejected non-interactive hook must not clear dismissed state")
	}

	// 3. After /clear (Cleared == true, parentAgent still alive), nested child CLI must still be
	//    blocked, while the same parentAgent binding a new conversation succeeds cleanly.
	isHookAgentNonInteractiveFn = func(prov string, pid uint32) bool { return false }
	mgr.markTabCleared(wtPID)
	mgr.updateHookStateWithMeta(wtPID, nestedAgent, nestedConv, "SessionStart", "")
	mgr.mu.RLock()
	got = mgr.bindingsByWT[wtPID]
	mgr.mu.RUnlock()
	if !got.Cleared || got.ConversationID != "" {
		t.Fatalf("nested child CLI hijacked cleared tab while parentAgent alive: got=%+v", got)
	}
	mgr.updateHookStateWithMeta(wtPID, parentAgent, restartedConv, "SessionStart", "")
	mgr.mu.RLock()
	got = mgr.bindingsByWT[wtPID]
	mgr.mu.RUnlock()
	if got.Cleared || got.ConversationID != restartedConv || got.AgentPID != parentAgent {
		t.Fatalf("same-agent bind after /clear should succeed, got=%+v", got)
	}

	// 4. Legitimate CLI restart (parentAgent exited -> verifyHookOwnerAgentAliveFn returns false)
	//    with a new agentPID MUST bind cleanly.
	verifyHookOwnerAgentAliveFn = func(pid uint32, prov string, start, updated time.Time) bool { return false }
	mgr.updateHookStateWithMeta(wtPID, restartedPID, parentConv, "SessionStart", "")
	mgr.mu.RLock()
	got = mgr.bindingsByWT[wtPID]
	mgr.mu.RUnlock()
	if got.ConversationID != parentConv || got.AgentPID != restartedPID {
		t.Fatalf("new CLI after old parent exited should bind cleanly, got=%+v", got)
	}

	// 5. wtPID == 0 resolved via resolveHookAncestorsFn + non-agy provider (claude) guard.
	claudeParentConv := providerClaude + ":11111111-1111-4111-8111-111111111111"
	claudeNestedConv := providerClaude + ":22222222-2222-4222-8222-222222222222"
	mgr.setBinding(agyBinding{
		WTPID:          claudeWTPID,
		AgentPID:       parentAgent,
		Provider:       providerClaude,
		ConversationID: claudeParentConv,
		Source:         "hook",
		RunState:       "idle",
		UpdatedAt:      time.Now(),
	})
	resolveHookAncestorsFn = func(startPID uint32) (uint32, uint32) {
		return claudeWTPID, startPID
	}
	verifyHookOwnerAgentAliveFn = func(pid uint32, prov string, start, updated time.Time) bool {
		return pid == parentAgent && prov == providerClaude
	}
	mgr.updateHookStateWithMeta(0, nestedAgent, claudeNestedConv, "SessionStart", "")
	mgr.mu.RLock()
	got = mgr.bindingsByWT[claudeWTPID]
	mgr.mu.RUnlock()
	if got.ConversationID != claudeParentConv || got.AgentPID != parentAgent {
		t.Fatalf("nested claude CLI hijacked live parent tab via wtPID=0 resolution: got=%+v", got)
	}

	// 6. Peer-forwarded PermissionRequest/PreToolUse (otherStillOwns) MUST clear peer tab's dismissed state.
	liveSelfPID := uint32(os.Getpid())
	liveParentPID := uint32(os.Getppid())
	if liveParentPID == 0 || liveParentPID == liveSelfPID || !isProcessAlive(liveParentPID) {
		t.Fatalf("expected live parent PID distinct from selfPID (self=%d parent=%d)", liveSelfPID, liveParentPID)
	}
	nowSess := time.Now().Truncate(time.Second)
	spSender, err := writeSessionFile(SessionFile{PID: liveSelfPID, Addr: "127.0.0.1:1", Token: "s", Title: "sender", StartedAt: nowSess})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(spSender) })
	spPeer, err := writeSessionFile(SessionFile{PID: liveParentPID, Addr: "127.0.0.1:2", Token: "p", Title: "peer", StartedAt: nowSess})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(spPeer) })
	mgr.setBinding(agyBinding{
		WTPID:            liveSelfPID,
		AgentPID:         restartedPID,
		SessionStartedAt: nowSess,
		Provider:         providerAgy,
		ConversationID:   parentConv,
		Source:           "hook",
		RunState:         "idle",
		UpdatedAt:        time.Now(),
	})
	mgr.setBinding(agyBinding{
		WTPID:            liveParentPID,
		AgentPID:         0,
		SessionStartedAt: nowSess,
		Provider:         providerAgy,
		ConversationID:   nestedConv,
		Source:           "hook",
		RunState:         "idle",
		UpdatedAt:        time.Now(),
	})
	mgr.dismissed.Dismiss(nestedConv, liveParentPID, 0)
	resolveHookAncestorsFn = func(startPID uint32) (uint32, uint32) {
		return liveSelfPID, restartedPID
	}
	// Trigger PermissionRequest for peer's conv under liveSelfPID (same agentPID as liveSelfPID so Defense B
	// does not block, hitting the otherStillOwns peer-forwarding branch).
	mgr.updateHookStateWithMeta(liveSelfPID, restartedPID, nestedConv, "PermissionRequest", "")
	mgr.mu.RLock()
	peerGot := mgr.bindingsByWT[liveParentPID]
	parentGot := mgr.bindingsByWT[liveSelfPID]
	mgr.mu.RUnlock()
	if parentGot.ConversationID != parentConv {
		t.Fatalf("peer-forwarded hook hijacked sender tab: got=%+v", parentGot)
	}
	if peerGot.RunState != stateNeedsReview {
		t.Fatalf("expected peer tab RunState=%q, got=%+v", stateNeedsReview, peerGot)
	}
	if mgr.dismissed.IsDismissed(nestedConv, liveParentPID, 0) {
		t.Fatalf("peer-forwarded PermissionRequest must clear peer tab dismissed state")
	}
}

func TestPlanStepsIncrementalAndClientVisibility(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", "")
	t.Setenv("WT_MIRROR_STATE_DIR", "")
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("HOME", tmp)

	convID := "33333333-3333-4333-8333-333333333333"
	tp := agyTranscriptPath(convID)
	if err := os.MkdirAll(filepath.Dir(tp), 0700); err != nil {
		t.Fatal(err)
	}
	nowISO := time.Now().UTC().Format(time.RFC3339)

	// Step 1: initial user input + update_steps (JSON string args like real agy transcript.jsonl)
	lines1 := strings.Join([]string{
		fmt.Sprintf(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"实现联邦 UI"}`, nowISO),
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"update_steps","args":{"steps":"[{\"status\":\"done\",\"title\":\"实现 Web 端\"},{\"status\":\"in_progress\",\"title\":\"补齐单测并跑远端 rbuild 验证\"},{\"status\":\"pending\",\"title\":\"汇报老 A\"}]"}}]}`, nowISO),
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(lines1), 0600); err != nil {
		t.Fatal(err)
	}

	mgr := newAgyManager()
	ct1, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("getParsedTranscript #1 failed: %v", err)
	}
	if len(ct1.planSteps) != 3 {
		t.Fatalf("expected 3 plan steps, got %+v", ct1.planSteps)
	}
	if ct1.planSteps[0].Status != "done" || ct1.planSteps[1].Status != "in_progress" || ct1.planSteps[2].Status != "pending" {
		t.Fatalf("unexpected step statuses: %+v", ct1.planSteps)
	}
	if len(ct1.items) < 2 || len(ct1.items[1].Tools) != 1 || !strings.Contains(ct1.items[1].Tools[0].Summary, "1/3 steps") {
		t.Fatalf("expected summarized update_steps tool card, got %+v", ct1.items)
	}
	// Incomplete steps remain visible even if session is idle/waiting.
	if got := planStepsForClient(ct1.planSteps, stateIdle); len(got) != 3 {
		t.Fatalf("expected incomplete steps kept visible when idle, got %+v", got)
	}

	// Step 2: incremental append marks all steps done while still running, then assistant replies (idle).
	f, err := os.OpenFile(tp, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	lines2 := strings.Join([]string{
		fmt.Sprintf(`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"done","title":"实现 Web 端"},{"status":"done","title":"补齐单测并跑远端 rbuild 验证"},{"status":"done","title":"汇报老 A"}]}}]}`, nowISO),
		fmt.Sprintf(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"全部完成了"}`, nowISO),
	}, "\n") + "\n"
	if _, err := f.WriteString(lines2); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	ct2, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("getParsedTranscript #2 failed: %v", err)
	}
	if len(ct2.planSteps) != 3 || !allPlanStepsTerminal(ct2.planSteps) {
		t.Fatalf("expected 3 terminal plan steps after incremental parse, got %+v", ct2.planSteps)
	}
	if got := planStepsForClient(ct2.planSteps, stateRunning); len(got) != 3 {
		t.Fatalf("expected all-done steps still shown while running, got %+v", got)
	}
	if got := planStepsForClient(ct2.planSteps, stateIdle); len(got) != 0 {
		t.Fatalf("expected all-done steps hidden once idle, got %+v", got)
	}

	// Step 3: next USER_INPUT clears previously completed checklist so next running turn starts clean.
	f, err = os.OpenFile(tp, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(fmt.Sprintf(`{"step_index":4,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"下一件事"}`+"\n", nowISO)); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	ct3, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("getParsedTranscript #3 failed: %v", err)
	}
	if len(ct3.planSteps) != 0 {
		t.Fatalf("expected completed plan steps cleared on next user turn, got %+v", ct3.planSteps)
	}

	// Step 4: Claude TodoWrite end-to-end JSONL parse + derivePlanStepsFromItems check.
	clPath := filepath.Join(tmp, "claude_todo.jsonl")
	clJSONL := strings.Join([]string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"run checks"}}`, nowISO),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"tool_use","id":"tu1","name":"TodoWrite","input":{"todos":[{"content":"Step A","status":"completed"},{"content":"Step B","status":"in_progress"},{"content":"Step C","status":"failed"}]}}]}}`, nowISO),
	}, "\n") + "\n"
	if err := os.WriteFile(clPath, []byte(clJSONL), 0600); err != nil {
		t.Fatal(err)
	}
	clItems, _, _, _, err := parseClaudeJSONL(clPath, 0)
	if err != nil {
		t.Fatalf("parseClaudeJSONL failed: %v", err)
	}
	clSteps := derivePlanStepsFromItems(clItems)
	if len(clSteps) != 3 || clSteps[0].Status != "done" || clSteps[1].Status != "in_progress" || clSteps[2].Status != "failed" {
		t.Fatalf("unexpected Claude TodoWrite steps: %+v", clSteps)
	}
	// Failed step stays visible when idle.
	if got := planStepsForClient(clSteps, stateIdle); len(got) != 3 {
		t.Fatalf("expected failed step kept visible when idle, got %+v", got)
	}

	// Step 5: Double-encoded JSON string with `\/` and UTF-16 surrogate emoji, >20 cap, and >140 rune truncation.
	dblEncoded := `"[\n{\"title\":\"a\/b \uD83D\uDE80 ` + strings.Repeat("字", 150) + `\",\"status\":\"in_progress\"}\n]"`
	parsedDbl := parsePlanStepsFromRaw(dblEncoded)
	if len(parsedDbl) != 1 || !strings.HasPrefix(parsedDbl[0].Title, "a/b 🚀 ") || len([]rune(parsedDbl[0].Title)) != 141 || !strings.HasSuffix(parsedDbl[0].Title, "…") {
		t.Fatalf("unexpected double-encoded step parse: %+v (runes=%d)", parsedDbl, len([]rune(parsedDbl[0].Title)))
	}
	many := make([]map[string]any, 25)
	for i := range many {
		many[i] = map[string]any{"title": fmt.Sprintf("step %d", i), "status": "pending"}
	}
	if got := parsePlanStepsFromRaw(many); len(got) != 20 {
		t.Fatalf("expected max 20 steps cap, got %d", len(got))
	}
}

func TestPlanStepsTurnRolloverAgyIncrementalAndFullParity(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", "")
	t.Setenv("WT_MIRROR_STATE_DIR", "")
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("HOME", tmp)

	appendLines := func(path string, lines ...string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
	}

	assertFullParity := func(convID string, inc cachedTranscript) {
		t.Helper()
		freshMgr := newAgyManager()
		full, err := freshMgr.getParsedTranscript(convID)
		if err != nil {
			t.Fatalf("full parse failed: %v", err)
		}
		if len(full.planSteps) != len(inc.planSteps) || full.planStepsTurnGap != inc.planStepsTurnGap {
			t.Fatalf("incremental vs full mismatch: inc=(len=%d gap=%d) full=(len=%d gap=%d)",
				len(inc.planSteps), inc.planStepsTurnGap, len(full.planSteps), full.planStepsTurnGap)
		}
		if !full.planStepsUpdatedAt.Equal(inc.planStepsUpdatedAt) {
			t.Fatalf("incremental vs full updatedAt mismatch: inc=%v full=%v", inc.planStepsUpdatedAt, full.planStepsUpdatedAt)
		}
	}

	baseTime := time.Now().UTC().Truncate(time.Second)
	t1 := baseTime.Add(-10 * time.Minute)
	t2 := baseTime.Add(-5 * time.Minute)

	// Case A: incomplete plan survives 1st USER_INPUT + tool calls + SYSTEM_MESSAGE,
	// resets gap on new update_steps, and clears on terminal assistant reply in gap==1 turn.
	convA := "33333333-3333-4333-8333-333333333341"
	tpA := agyTranscriptPath(convA)
	if err := os.MkdirAll(filepath.Dir(tpA), 0700); err != nil {
		t.Fatal(err)
	}
	initA := strings.Join([]string{
		fmt.Sprintf(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"开始任务"}`, t1.Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"done","title":"步骤一"},{"status":"in_progress","title":"步骤二"},{"status":"pending","title":"步骤三"}]}}]}`, t1.Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"步骤二需要你确认选 A 还是 B？"}`, t1.Add(10*time.Second).Format(time.RFC3339)),
	}, "\n") + "\n"
	if err := os.WriteFile(tpA, []byte(initA), 0600); err != nil {
		t.Fatal(err)
	}
	mgr := newAgyManager()
	ct, err := mgr.getParsedTranscript(convA)
	if err != nil {
		t.Fatalf("parse A1 failed: %v", err)
	}
	if len(ct.planSteps) != 3 || ct.planStepsTurnGap != 0 || !ct.planStepsUpdatedAt.Equal(t1) {
		t.Fatalf("expected same-turn assistant question to keep planSteps (gap=0, updatedAt=%v), got len=%d gap=%d updatedAt=%v",
			t1, len(ct.planSteps), ct.planStepsTurnGap, ct.planStepsUpdatedAt)
	}

	// 1st new USER_INPUT (gap 0 -> 1) + tool execution + background SYSTEM_MESSAGE + RUNNING response: MUST keep planSteps.
	appendLines(tpA,
		fmt.Sprintf(`{"step_index":3,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"选 A，继续"}`, t1.Add(time.Minute).Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"[Message] background task finished"}`, t1.Add(70*time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"go test"}}]}`, t1.Add(80*time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":6,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":%q,"content":"PASS"}`, t1.Add(90*time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_RUNNING","created_at":%q,"content":"正在整理结果"}`, t1.Add(95*time.Second).Format(time.RFC3339)),
	)
	ct, err = mgr.getParsedTranscript(convA)
	if err != nil {
		t.Fatalf("parse A2 failed: %v", err)
	}
	if len(ct.planSteps) != 3 || ct.planStepsTurnGap != 1 || !ct.planStepsUpdatedAt.Equal(t1) {
		t.Fatalf("expected gap=1 continuation turn in progress to keep planSteps, got len=%d gap=%d updatedAt=%v",
			len(ct.planSteps), ct.planStepsTurnGap, ct.planStepsUpdatedAt)
	}
	assertFullParity(convA, ct)

	// Model calls update_steps again in gap==1 turn -> resets gap to 0 and refreshes updatedAt.
	appendLines(tpA,
		fmt.Sprintf(`{"step_index":8,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"done","title":"步骤一"},{"status":"done","title":"步骤二"},{"status":"in_progress","title":"步骤三"}]}}]}`, t2.Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":9,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"已推进到步骤三"}`, t2.Add(5*time.Second).Format(time.RFC3339)),
	)
	ct, err = mgr.getParsedTranscript(convA)
	if err != nil {
		t.Fatalf("parse A3 failed: %v", err)
	}
	if len(ct.planSteps) != 3 || ct.planStepsTurnGap != 0 || !ct.planStepsUpdatedAt.Equal(t2) {
		t.Fatalf("expected update_steps to reset gap=0 and refresh updatedAt=%v, got len=%d gap=%d updatedAt=%v",
			t2, len(ct.planSteps), ct.planStepsTurnGap, ct.planStepsUpdatedAt)
	}
	assertFullParity(convA, ct)

	// New USER_INPUT (gap 0 -> 1) followed by terminal assistant reply without update_steps -> MUST clear planSteps.
	appendLines(tpA,
		fmt.Sprintf(`{"step_index":10,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"顺便帮我看个小问题"}`, t2.Add(time.Minute).Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","created_at":%q,"content":"看了下没有问题。"}`, t2.Add(70*time.Second).Format(time.RFC3339)),
	)
	ct, err = mgr.getParsedTranscript(convA)
	if err != nil {
		t.Fatalf("parse A4 failed: %v", err)
	}
	if len(ct.planSteps) != 0 || ct.planStepsTurnGap != 0 || !ct.planStepsUpdatedAt.IsZero() {
		t.Fatalf("expected terminal assistant reply in gap=1 turn to clear planSteps, got len=%d gap=%d updatedAt=%v",
			len(ct.planSteps), ct.planStepsTurnGap, ct.planStepsUpdatedAt)
	}
	assertFullParity(convA, ct)

	// Case B: 2 consecutive USER_INPUT turns without update_steps (gap >= 2) -> unconditionally clear.
	convB := "33333333-3333-4333-8333-333333333342"
	tpB := agyTranscriptPath(convB)
	if err := os.MkdirAll(filepath.Dir(tpB), 0700); err != nil {
		t.Fatal(err)
	}
	initB := strings.Join([]string{
		fmt.Sprintf(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"任务一"}`, t1.Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"in_progress","title":"未完成步骤"}]}}]}`, t1.Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":2,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"追问一"}`, t1.Add(time.Minute).Format(time.RFC3339)),
	}, "\n") + "\n"
	if err := os.WriteFile(tpB, []byte(initB), 0600); err != nil {
		t.Fatal(err)
	}
	ctB1, err := mgr.getParsedTranscript(convB)
	if err != nil {
		t.Fatalf("parse B1 failed: %v", err)
	}
	if len(ctB1.planSteps) != 1 || ctB1.planStepsTurnGap != 1 {
		t.Fatalf("expected 1 step with gap=1 after 1st follow-up user turn, got len=%d gap=%d", len(ctB1.planSteps), ctB1.planStepsTurnGap)
	}
	appendLines(tpB,
		fmt.Sprintf(`{"step_index":3,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"换个完全无关的新话题"}`, t1.Add(2*time.Minute).Format(time.RFC3339)),
	)
	ctB2, err := mgr.getParsedTranscript(convB)
	if err != nil {
		t.Fatalf("parse B2 failed: %v", err)
	}
	if len(ctB2.planSteps) != 0 || ctB2.planStepsTurnGap != 0 || !ctB2.planStepsUpdatedAt.IsZero() {
		t.Fatalf("expected gap>=2 user turn to clear planSteps, got len=%d gap=%d updatedAt=%v",
			len(ctB2.planSteps), ctB2.planStepsTurnGap, ctB2.planStepsUpdatedAt)
	}
	assertFullParity(convB, ctB2)

	// Case C: update_steps without created_at falls back to file mtime and preserves it across later non-plan appends.
	convC := "33333333-3333-4333-8333-333333333343"
	tpC := agyTranscriptPath(convC)
	if err := os.MkdirAll(filepath.Dir(tpC), 0700); err != nil {
		t.Fatal(err)
	}
	initC := strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"无时间戳测试"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"in_progress","title":"步骤 A"}]}}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tpC, []byte(initC), 0600); err != nil {
		t.Fatal(err)
	}
	mtime1 := baseTime.Add(-20 * time.Minute)
	if err := os.Chtimes(tpC, mtime1, mtime1); err != nil {
		t.Fatal(err)
	}
	ctC1, err := mgr.getParsedTranscript(convC)
	if err != nil {
		t.Fatalf("parse C1 failed: %v", err)
	}
	if !ctC1.planStepsUpdatedAt.Equal(mtime1) {
		t.Fatalf("expected fallback mtime1=%v, got %v", mtime1, ctC1.planStepsUpdatedAt)
	}
	appendLines(tpC, `{"step_index":2,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"继续"}`)
	mtime2 := baseTime.Add(-2 * time.Minute)
	if err := os.Chtimes(tpC, mtime2, mtime2); err != nil {
		t.Fatal(err)
	}
	ctC2, err := mgr.getParsedTranscript(convC)
	if err != nil {
		t.Fatalf("parse C2 failed: %v", err)
	}
	if len(ctC2.planSteps) != 1 || ctC2.planStepsTurnGap != 1 || !ctC2.planStepsUpdatedAt.Equal(mtime1) {
		t.Fatalf("expected preserved fallback updatedAt=%v after non-plan append, got len=%d gap=%d updatedAt=%v",
			mtime1, len(ctC2.planSteps), ctC2.planStepsTurnGap, ctC2.planStepsUpdatedAt)
	}
	appendLines(tpC, `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"done","title":"步骤 A"},{"status":"in_progress","title":"步骤 B"}]}}]}`)
	mtime3 := baseTime.Add(-1 * time.Minute)
	if err := os.Chtimes(tpC, mtime3, mtime3); err != nil {
		t.Fatal(err)
	}
	ctC3, err := mgr.getParsedTranscript(convC)
	if err != nil {
		t.Fatalf("parse C3 failed: %v", err)
	}
	if len(ctC3.planSteps) != 2 || ctC3.planStepsTurnGap != 0 || !ctC3.planStepsUpdatedAt.Equal(mtime3) {
		t.Fatalf("expected new update_steps without created_at to refresh fallback updatedAt=%v and reset gap=0, got len=%d gap=%d updatedAt=%v",
			mtime3, len(ctC3.planSteps), ctC3.planStepsTurnGap, ctC3.planStepsUpdatedAt)
	}
	assertFullParity(convC, ctC3)
}

func TestPlanStepsTurnRolloverNonAgyClaudeParity(t *testing.T) {
	tmp := t.TempDir()
	base := time.Now().UTC().Truncate(time.Second)
	t1 := base.Add(-15 * time.Minute)
	t2 := base.Add(-5 * time.Minute)

	writeAndParse := func(name string, lines []string) []AgyChatItem {
		t.Helper()
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		items, _, _, _, err := parseClaudeJSONL(p, 0)
		if err != nil {
			t.Fatalf("parseClaudeJSONL(%s) failed: %v", name, err)
		}
		return items
	}

	// 1) 1st follow-up user turn while model is still executing tools (even after a brief preamble text) -> KEEP.
	itemsKeep := writeAndParse("cl_keep.jsonl", []string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"开始实现"}}`, t1.Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"tool_use","id":"tu1","name":"TodoWrite","input":{"todos":[{"content":"Step A","status":"completed"},{"content":"Step B","status":"in_progress"}]}}]}}`, t1.Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"继续做 Step B"}}`, t1.Add(time.Minute).Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"我先读下相关代码"}]}}`, t1.Add(65*time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"tool_use","id":"tu2","name":"Read","input":{"file_path":"a.go"}}]}}`, t1.Add(70*time.Second).Format(time.RFC3339)),
	})
	steps, gap, updatedAt := derivePlanStepsWithMetaFromItems(itemsKeep, base)
	if len(steps) != 2 || gap != 1 || !updatedAt.Equal(t1) {
		t.Fatalf("expected Claude gap=1 with active tool to keep steps, got len=%d gap=%d updatedAt=%v", len(steps), gap, updatedAt)
	}

	// 2) Same gap=1 turn concludes with a terminal assistant reply (no further tool calls, no TodoWrite) -> CLEAR.
	itemsTerminalClear := writeAndParse("cl_clear_terminal.jsonl", []string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"开始实现"}}`, t1.Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"tool_use","id":"tu1","name":"TodoWrite","input":{"todos":[{"content":"Step A","status":"completed"},{"content":"Step B","status":"in_progress"}]}}]}}`, t1.Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"顺手回答个问题"}}`, t1.Add(time.Minute).Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"tool_use","id":"tu2","name":"Read","input":{"file_path":"a.go"}}]}}`, t1.Add(65*time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"查完了，结论如下。"}]}}`, t1.Add(75*time.Second).Format(time.RFC3339)),
	})
	steps, gap, updatedAt = derivePlanStepsWithMetaFromItems(itemsTerminalClear, base)
	if len(steps) != 0 || gap != 0 || !updatedAt.IsZero() {
		t.Fatalf("expected Claude terminal reply in gap=1 turn to clear steps, got len=%d gap=%d updatedAt=%v", len(steps), gap, updatedAt)
	}

	// 3) Re-calling TodoWrite in gap=1 resets gap to 0 so same-turn assistant reply keeps the updated checklist.
	itemsReset := writeAndParse("cl_reset.jsonl", []string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"开始实现"}}`, t1.Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"tool_use","id":"tu1","name":"TodoWrite","input":{"todos":[{"content":"Step A","status":"in_progress"}]}}]}}`, t1.Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"继续"}}`, t1.Add(time.Minute).Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"tool_use","id":"tu2","name":"TodoWrite","input":{"todos":[{"content":"Step A","status":"completed"},{"content":"Step B","status":"in_progress"}]}}]}}`, t2.Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"Step A 完成，接下来确认 Step B？"}]}}`, t2.Add(5*time.Second).Format(time.RFC3339)),
	})
	steps, gap, updatedAt = derivePlanStepsWithMetaFromItems(itemsReset, base)
	if len(steps) != 2 || gap != 0 || !updatedAt.Equal(t2) {
		t.Fatalf("expected Claude re-TodoWrite to reset gap=0 and refresh updatedAt=%v, got len=%d gap=%d updatedAt=%v", t2, len(steps), gap, updatedAt)
	}

	// 4) 2 consecutive user turns without TodoWrite (gap >= 2) -> CLEAR.
	itemsGap2 := writeAndParse("cl_gap2.jsonl", []string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"任务一"}}`, t1.Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","model":"claude-sonnet-4","content":[{"type":"tool_use","id":"tu1","name":"TodoWrite","input":{"todos":[{"content":"Step A","status":"in_progress"}]}}]}}`, t1.Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"第一轮追问"}}`, t1.Add(time.Minute).Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"第二轮新话题"}}`, t1.Add(2*time.Minute).Format(time.RFC3339)),
	})
	if got := derivePlanStepsFromItems(itemsGap2); len(got) != 0 {
		t.Fatalf("expected Claude gap>=2 to clear steps, got %+v", got)
	}
}

func TestPlanStepsClientVisibilityMainRunStateAndIdleCutoff(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	incomplete := []AgyPlanStep{
		{Title: "Step 1", Status: "done"},
		{Title: "Step 2", Status: "in_progress"},
	}
	terminal := []AgyPlanStep{
		{Title: "Step 1", Status: "done"},
		{Title: "Step 2", Status: "skipped"},
	}

	// 1) Pure function checks (zero sleep): mainRunState, 30m cutoff, and pendingPrompt guard.
	if got := planStepsForClientAt(terminal, stateRunning, now.Add(-2*time.Hour), false, now); len(got) != 2 {
		t.Fatalf("expected terminal steps visible while mainRunState=running, got %+v", got)
	}
	if got := planStepsForClientAt(terminal, stateIdle, now.Add(-time.Second), false, now); len(got) != 0 {
		t.Fatalf("expected terminal steps hidden when mainRunState=idle, got %+v", got)
	}
	if got := planStepsForClientAt(incomplete, stateIdle, now.Add(-29*time.Minute-59*time.Second), false, now); len(got) != 2 {
		t.Fatalf("expected incomplete steps kept before 30m cutoff, got %+v", got)
	}
	if got := planStepsForClientAt(incomplete, stateIdle, now.Add(-30*time.Minute), false, now); len(got) != 0 {
		t.Fatalf("expected incomplete steps cleared at 30m idle cutoff without pending prompt, got %+v", got)
	}
	if got := planStepsForClientAt(incomplete, stateIdle, now.Add(-2*time.Hour), true, now); len(got) != 2 {
		t.Fatalf("expected incomplete steps NEVER cleared when pendingQuestion/pendingAuthPrompt is active, got %+v", got)
	}
	if got := planStepsForClientAt(incomplete, stateRunning, now.Add(-2*time.Hour), false, now); len(got) != 2 {
		t.Fatalf("expected incomplete steps kept when mainRunState=running even past 30m, got %+v", got)
	}

	// 2) HTTP /api/agy/chat end-to-end checks:
	//    a) Main session idle + active background task (aggregate run_state=running, main_run_state=idle):
	//       stale (>30m) incomplete steps MUST be cleared because visibility uses main_run_state.
	//    b) Same stale (>30m) session with active pending_auth_prompt -> MUST keep steps.
	//    c) Stale (>30m) session with active ask_question (pending_question) -> MUST keep steps.
	tmp := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", "")
	t.Setenv("WT_MIRROR_STATE_DIR", "")
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("HOME", tmp)

	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(t.Context(), mux, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "" })

	fetchChat := func(convID string) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+convID, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("/api/agy/chat failed: %d %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode chat response failed: %v", err)
		}
		return out
	}

	staleTS := now.Add(-45 * time.Minute).Format(time.RFC3339)
	recentTS := now.Add(-5 * time.Second).Format(time.RFC3339)

	convBg := "33333333-3333-4333-8333-333333333351"
	tpBg := agyTranscriptPath(convBg)
	if err := os.MkdirAll(filepath.Dir(tpBg), 0700); err != nil {
		t.Fatal(err)
	}
	bgLines := strings.Join([]string{
		fmt.Sprintf(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"跑后台任务"}`, staleTS),
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"done","title":"准备"},{"status":"in_progress","title":"等待后台任务"}]}}]}`, staleTS),
		fmt.Sprintf(`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"long_build","toolSummary":"Long build"}}]}`, recentTS),
		fmt.Sprintf(`{"step_index":3,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-1\nTask Description: Long build"}`, recentTS, convBg),
		fmt.Sprintf(`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"后台任务已启动，主会话先空闲等待。"}`, recentTS),
	}, "\n") + "\n"
	if err := os.WriteFile(tpBg, []byte(bgLines), 0600); err != nil {
		t.Fatal(err)
	}
	boundPID := uint32(os.Getpid())
	startedAt := now.Add(-time.Hour).UTC().Truncate(time.Second)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, _ := json.Marshal(SessionFile{PID: boundPID, StartedAt: startedAt})
	if err := os.WriteFile(filepath.Join(sessionsDir(), "plan-steps-auth.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr.setBinding(agyBinding{
		WTPID:            boundPID,
		SessionStartedAt: startedAt,
		Provider:         providerAgy,
		ConversationID:   convBg,
		Source:           "hook",
		RunState:         stateIdle,
		UpdatedAt:        now,
	})

	respBg := fetchChat(convBg)
	if respBg["run_state"] != stateRunning || respBg["main_run_state"] != stateIdle {
		t.Fatalf("expected aggregate run_state=running and main_run_state=idle, got run_state=%v main_run_state=%v",
			respBg["run_state"], respBg["main_run_state"])
	}
	if steps, _ := respBg["plan_steps"].([]any); len(steps) != 0 {
		t.Fatalf("expected stale (>30m) plan_steps cleared when main_run_state=idle despite aggregate running, got %+v", respBg["plan_steps"])
	}

	// Activate pending_auth_prompt on the bound WT PID -> stale plan_steps MUST stay visible.
	mgr.authPrompts.OpenBrokerEvent(boundPID, PendingAuthPrompt{
		PromptID:    "auth-plan-guard-1",
		WTPID:       boundPID,
		Kind:        "pty_secret",
		Title:       "Enter sudo password:",
		CreatedAtMs: now.UnixMilli(),
		ExpiresAtMs: now.Add(5 * time.Minute).UnixMilli(),
	})
	t.Cleanup(func() { mgr.authPrompts.ClearBrokerEvent(boundPID) })
	respAuth := fetchChat(convBg)
	if respAuth["pending_auth_prompt"] == nil {
		t.Fatalf("expected active pending_auth_prompt in response (bound_pid=%v)", respAuth["bound_pid"])
	}
	if steps, _ := respAuth["plan_steps"].([]any); len(steps) != 2 {
		t.Fatalf("expected stale plan_steps preserved while pending_auth_prompt is active, got %+v", respAuth["plan_steps"])
	}
	mgr.authPrompts.ClearBrokerEvent(boundPID)

	// Stale (>30m) session with active ask_question (pending_question) -> MUST keep steps.
	convAsk := "33333333-3333-4333-8333-333333333352"
	tpAsk := agyTranscriptPath(convAsk)
	if err := os.MkdirAll(filepath.Dir(tpAsk), 0700); err != nil {
		t.Fatal(err)
	}
	askLines := strings.Join([]string{
		fmt.Sprintf(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"部署配置"}`, staleTS),
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"done","title":"检查环境"},{"status":"in_progress","title":"等待确认环境"}]}}]}`, staleTS),
		fmt.Sprintf(`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"发布到哪个环境？","options":["测试","生产"]}]}}]}`, staleTS),
	}, "\n") + "\n"
	if err := os.WriteFile(tpAsk, []byte(askLines), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tpAsk, now.Add(-45*time.Minute), now.Add(-45*time.Minute)); err != nil {
		t.Fatal(err)
	}
	respAsk := fetchChat(convAsk)
	if respAsk["pending_question"] == nil {
		t.Fatalf("expected active pending_question in response")
	}
	if steps, _ := respAsk["plan_steps"].([]any); len(steps) != 2 {
		t.Fatalf("expected stale plan_steps preserved while pending_question is active, got %+v", respAsk["plan_steps"])
	}
}

func TestPlanStepsWSIdleStaleAutoClearPush(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", "")
	t.Setenv("WT_MIRROR_STATE_DIR", "")
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("HOME", tmp)

	// Use a short cutoff so the WS poll loop naturally transitions from active -> expired
	// without touching the transcript file (1000ms gives ample headroom under -race / loaded hosts).
	planStepsIdleStaleCutoffForTest.Store(int64(1000 * time.Millisecond))
	t.Cleanup(func() { planStepsIdleStaleCutoffForTest.Store(0) })

	convID := "33333333-3333-4333-8333-333333333361"
	tp := agyTranscriptPath(convID)
	if err := os.MkdirAll(filepath.Dir(tp), 0700); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	_ = registerAgyChatRoutes(t.Context(), mux, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "" })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Write fresh timestamp right before dialing WS so initial snapshot always captures 3 active steps.
	nowISO := time.Now().UTC().Format(time.RFC3339Nano)
	lines := strings.Join([]string{
		fmt.Sprintf(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"测试 WS 自动清空"}`, nowISO),
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"done","title":"步骤 1"},{"status":"in_progress","title":"步骤 2"},{"status":"pending","title":"步骤 3"}]}}]}`, nowISO),
		fmt.Sprintf(`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"先暂停一下，等你确认。"}`, nowISO),
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(lines), 0600); err != nil {
		t.Fatal(err)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agy/chat?conversation_id=" + convID
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial failed: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	// Frame 1: initial snapshot must contain the 3 incomplete steps while still within cutoff.
	_, raw1, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("ws read snapshot failed: %v", err)
	}
	var frame1 map[string]any
	if err := json.Unmarshal(raw1, &frame1); err != nil {
		t.Fatalf("decode frame1 failed: %v", err)
	}
	if steps1, _ := frame1["plan_steps"].([]any); len(steps1) != 3 {
		t.Fatalf("expected 3 plan_steps in initial snapshot, got %+v (frame=%+v)", frame1["plan_steps"], frame1)
	}

	// Without any file change, WS poll loop MUST proactively push a frame with empty plan_steps: [].
	clearedFrame := waitWSFrameMatching(t, ctx, conn, func(f map[string]any) bool {
		if f["type"] != "tail" && f["type"] != "snapshot" {
			return false
		}
		steps, ok := f["plan_steps"].([]any)
		return ok && len(steps) == 0
	})
	if clearedFrame["main_run_state"] != stateIdle {
		t.Fatalf("expected main_run_state=idle on auto-clear frame, got %v", clearedFrame["main_run_state"])
	}

	// Confirm the WS loop does NOT spin and push redundant empty frames after clearing.
	quietCtx, quietCancel := context.WithTimeout(t.Context(), 750*time.Millisecond)
	defer quietCancel()
	if _, extraRaw, rerr := conn.Read(quietCtx); rerr == nil {
		t.Fatalf("expected no redundant WS frames after plan_steps cleared, got %s", string(extraRaw))
	}
}
