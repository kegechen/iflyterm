package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAgyDesktopSplitAndValidation(t *testing.T) {
	rawID := "4079e0be-9a36-4c6a-a182-058d36d76b92"
	convID := formatConvID(providerAgyDesktop, rawID)
	if convID != "agy-desktop:"+rawID {
		t.Fatalf("expected agy-desktop prefix, got %q", convID)
	}
	prov, gotRaw := splitConvID(convID)
	if prov != providerAgyDesktop || gotRaw != rawID {
		t.Fatalf("splitConvID(%q) = (%q, %q), want (%q, %q)", convID, prov, gotRaw, providerAgyDesktop, rawID)
	}
	if !isValidMultiConvID(convID) {
		t.Fatalf("expected %q to be valid multi conv id", convID)
	}
	if !isAgyFamilyProvider(providerAgy) || !isAgyFamilyProvider(providerAgyDesktop) {
		t.Fatalf("expected both agy and agy-desktop to be in agy family")
	}
	if isAgyFamilyProvider(providerClaude) {
		t.Fatalf("claude should not be in agy family")
	}
}

func TestAgyDesktopDiscoverParseSearchAndFamily(t *testing.T) {
	tmpDir := t.TempDir()
	cliAppData := filepath.Join(tmpDir, "antigravity-cli")
	desktopAppData := filepath.Join(tmpDir, "antigravity")
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", cliAppData)
	t.Setenv("ANTIGRAVITY_DESKTOP_APP_DATA_DIR", desktopAppData)
	t.Setenv("IFLYTERM_AGY_DESKTOP_BRAIN_DIR", "")
	t.Setenv("CLAUDE_PROJECTS_DIR", filepath.Join(tmpDir, "claude"))
	t.Setenv("CODEX_SESSIONS_DIR", filepath.Join(tmpDir, "codex"))
	t.Setenv("PI_SESSIONS_DIR", filepath.Join(tmpDir, "pi"))
	invalidateDiscoverCache()
	t.Cleanup(invalidateDiscoverCache)

	mainRawID := "4079e0be-9a36-4c6a-a182-058d36d76b92"
	subRawID := "9999e0be-9a36-4c6a-a182-058d36d76b92"
	mainConvID := formatConvID(providerAgyDesktop, mainRawID)

	mainLogDir := filepath.Join(desktopAppData, "brain", mainRawID, ".system_generated", "logs")
	if err := os.MkdirAll(mainLogDir, 0755); err != nil {
		t.Fatal(err)
	}
	taskLogDir := filepath.Join(desktopAppData, "brain", mainRawID, ".system_generated", "tasks")
	if err := os.MkdirAll(taskLogDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskLogDir, "task-1.log"), []byte("running tests...\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mainLines := strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-21T06:47:37Z","content":"<USER_REQUEST>\n云同步异常修复排查\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T06:47:40Z","model":"gemini-4-neon-medium","input_tokens":12000,"output_tokens":400,"content":"已定位到 Antigravity Desktop 同步日志差异。"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(mainLogDir, "transcript.jsonl"), []byte(mainLines), 0644); err != nil {
		t.Fatal(err)
	}

	subLogDir := filepath.Join(desktopAppData, "brain", subRawID, ".system_generated", "logs")
	if err := os.MkdirAll(subLogDir, 0755); err != nil {
		t.Fatal(err)
	}
	subLines := strings.Join([]string{
		`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-21T06:47:41Z","content":"[Message] sender=` + mainRawID + ` content=check logs"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T06:47:42Z","content":"subagent done"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(subLogDir, "transcript.jsonl"), []byte(subLines), 0644); err != nil {
		t.Fatal(err)
	}

	found := discoverProviderSessions(providerAgyDesktop, 20)
	if len(found) != 1 {
		t.Fatalf("expected 1 desktop main session, got %d (%+v)", len(found), found)
	}
	if found[0].ConvID != mainConvID || found[0].Provider != providerAgyDesktop {
		t.Fatalf("unexpected discovered session: %+v", found[0])
	}

	// Ensure agy-desktop does not pollute sessionPathIndex.
	sessionPathMu.RLock()
	_, inIndex := sessionPathIndex[mainConvID]
	sessionPathMu.RUnlock()
	if inIndex {
		t.Fatalf("agy-desktop session %q should not be inserted into sessionPathIndex", mainConvID)
	}

	items, runState, lastSeq, err := parseTranscriptByConvID(mainConvID, 0)
	if err != nil {
		t.Fatalf("parseTranscriptByConvID failed: %v", err)
	}
	if len(items) < 2 || lastSeq < 1 || runState != "idle" {
		t.Fatalf("unexpected parsed desktop transcript: len=%d lastSeq=%d runState=%s", len(items), lastSeq, runState)
	}

	if gotParent := resolveParentConversationID(formatConvID(providerAgyDesktop, subRawID)); gotParent != mainConvID {
		t.Fatalf("resolveParentConversationID = %q, want %q", gotParent, mainConvID)
	}

	mgr := newAgyManager()
	ts := newTelemetryStore()
	entries, subCount, _ := ts.discoverSessionFamily(mgr, mainConvID, 0, nil)
	if subCount != 1 || len(entries) != 2 {
		t.Fatalf("expected 1 subagent in desktop session family, got subCount=%d len=%d", subCount, len(entries))
	}
	if entries[1].ConversationID != formatConvID(providerAgyDesktop, subRawID) {
		t.Fatalf("expected subagent convID to preserve agy-desktop prefix, got %q", entries[1].ConversationID)
	}

	searchResp := mgr.searchConversations(context.Background(), "Desktop 同步日志", 10, nil)
	if len(searchResp.Hits) != 1 || searchResp.Hits[0].ConversationID != mainConvID {
		t.Fatalf("expected search hit for desktop conversation, got %+v", searchResp.Hits)
	}
}

func TestAgyDesktopTelemetryAndActivitySummary(t *testing.T) {
	tmpDir := t.TempDir()
	cliAppData := filepath.Join(tmpDir, "antigravity-cli")
	desktopAppData := filepath.Join(tmpDir, "antigravity")
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", cliAppData)
	t.Setenv("ANTIGRAVITY_DESKTOP_APP_DATA_DIR", desktopAppData)
	t.Setenv("IFLYTERM_AGY_DESKTOP_BRAIN_DIR", "")

	mainRawID := "4079e0be-9a36-4c6a-a182-058d36d76b92"
	subRawID := "8888e0be-9a36-4c6a-a182-058d36d76b92"
	mainConvID := formatConvID(providerAgyDesktop, mainRawID)

	mainLogDir := filepath.Join(desktopAppData, "brain", mainRawID, ".system_generated", "logs")
	if err := os.MkdirAll(mainLogDir, 0755); err != nil {
		t.Fatal(err)
	}
	taskLogDir := filepath.Join(desktopAppData, "brain", mainRawID, ".system_generated", "tasks")
	if err := os.MkdirAll(taskLogDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskLogDir, "task-1.log"), []byte("running tests...\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mainLines := strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-21T06:47:37Z","content":"<USER_REQUEST>\n检查后台任务与子代理\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T06:47:38Z","model":"gemini-4-neon-medium","input_tokens":50000,"output_tokens":1200,"tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./...","toolSummary":"Run tests"}},{"name":"invoke_subagent","args":{"Role":"Log Auditor","TypeName":"research","Prompt":"audit desktop logs"}}]}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-21T06:47:39Z","content":"Tool is running as a background task with task id: ` + mainRawID + `/task-1"}`,
		`{"step_index":3,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-21T06:47:40Z","content":"Created the following subagent: {\"conversationId\":\"` + subRawID + `\"}"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(mainLogDir, "transcript.jsonl"), []byte(mainLines), 0644); err != nil {
		t.Fatal(err)
	}

	subLogDir := filepath.Join(desktopAppData, "brain", subRawID, ".system_generated", "logs")
	if err := os.MkdirAll(subLogDir, 0755); err != nil {
		t.Fatal(err)
	}
	subLines := strings.Join([]string{
		`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-21T06:47:40Z","content":"[Message] sender=` + mainRawID + ` content=audit desktop logs"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-12-21T06:47:41Z","content":"checking..."}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(subLogDir, "transcript.jsonl"), []byte(subLines), 0644); err != nil {
		t.Fatal(err)
	}

	ts := newTelemetryStore()
	ctxStats, tasks, meta := ts.getFullForConversation(mainConvID)
	if ctxStats.ContextUsed <= 0 || ctxStats.Model != "gemini-4-neon-medium" {
		t.Fatalf("expected valid ctxStats for desktop session, got %+v", ctxStats)
	}
	if len(tasks) != 1 || !strings.Contains(filepath.ToSlash(tasks[0].LogPath), "/antigravity/brain/"+mainRawID+"/.system_generated/tasks/task-1.log") {
		t.Fatalf("expected desktop task LogPath, got %+v", tasks)
	}
	if len(meta.subOrder) != 1 || meta.subagents[subRawID] == nil || meta.subagents[subRawID].Role != "Log Auditor" {
		t.Fatalf("expected invoke_subagent metadata preserved for desktop session, got %+v", meta.subagents)
	}
	_, _, runningTasks, runningSubagents := ts.getActivitySummary(mainConvID)
	if runningTasks != 1 || runningSubagents != 1 {
		t.Fatalf("expected runningTasks=1 runningSubagents=1, got tasks=%d subagents=%d", runningTasks, runningSubagents)
	}
}

func TestAgyDesktopLargeTranscriptMetaFast(t *testing.T) {
	tmpDir := t.TempDir()
	desktopAppData := filepath.Join(tmpDir, "antigravity")
	t.Setenv("ANTIGRAVITY_DESKTOP_APP_DATA_DIR", desktopAppData)
	t.Setenv("IFLYTERM_AGY_DESKTOP_BRAIN_DIR", "")

	rawID := "7777e0be-9a36-4c6a-a182-058d36d76b92"
	convID := formatConvID(providerAgyDesktop, rawID)
	logDir := filepath.Join(desktopAppData, "brain", rawID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		t.Fatal(err)
	}

	var sb strings.Builder
	sb.WriteString(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-21T06:47:37Z","content":"<USER_REQUEST>\n大体积 Desktop 会话标题提取验证\n</USER_REQUEST>"}` + "\n")
	pad := strings.Repeat("x", 4096)
	for i := 1; i <= 150; i++ {
		sb.WriteString(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T06:47:38Z","content":"` + pad + `"}` + "\n")
	}
	sb.WriteString(`{"step_index":151,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-12-21T06:48:00Z","content":"正在分析最新的 Desktop 日志差异"}` + "\n")

	tp := filepath.Join(logDir, "transcript.jsonl")
	if err := os.WriteFile(tp, []byte(sb.String()), 0644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(tp)
	if err != nil || fi.Size() <= 512*1024 {
		t.Fatalf("expected transcript > 512 KiB, got size=%d err=%v", fi.Size(), err)
	}

	summary, _ := summarizeConversationMetaFastWithToolState(convID, fi)
	if !strings.Contains(summary.Title, "大体积 Desktop 会话标题提取验证") {
		t.Fatalf("unexpected large desktop title: %q", summary.Title)
	}
	if !strings.Contains(summary.Preview, "正在分析最新的 Desktop 日志差异") {
		t.Fatalf("unexpected large desktop preview: %q", summary.Preview)
	}
	if summary.RunState != "running" {
		t.Fatalf("expected large desktop state=running, got %q", summary.RunState)
	}
}

func TestAgyDesktopDedupeAndSearch(t *testing.T) {
	tmpDir := t.TempDir()
	cliAppData := filepath.Join(tmpDir, "antigravity-cli")
	desktopAppData := filepath.Join(tmpDir, "antigravity")
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", cliAppData)
	t.Setenv("ANTIGRAVITY_DESKTOP_APP_DATA_DIR", desktopAppData)
	t.Setenv("IFLYTERM_AGY_DESKTOP_BRAIN_DIR", "")
	t.Setenv("CLAUDE_PROJECTS_DIR", filepath.Join(tmpDir, "claude"))
	t.Setenv("CODEX_SESSIONS_DIR", filepath.Join(tmpDir, "codex"))
	t.Setenv("PI_SESSIONS_DIR", filepath.Join(tmpDir, "pi"))
	invalidateDiscoverCache()
	t.Cleanup(invalidateDiscoverCache)

	rawID := "4079e0be-9a36-4c6a-a182-058d36d76b92"
	cliTP := filepath.Join(cliAppData, "brain", rawID, ".system_generated", "logs", "transcript.jsonl")
	deskTP := filepath.Join(desktopAppData, "brain", rawID, ".system_generated", "logs", "transcript.jsonl")
	for _, p := range []string{cliTP, deskTP} {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\n去重测试\n</USER_REQUEST>"}`+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	older := time.Now().Add(-5 * time.Minute)
	newer := time.Now()
	_ = os.Chtimes(deskTP, older, older)
	_ = os.Chtimes(cliTP, newer, newer)

	all := discoverAllSessions(20)
	if len(all) != 1 || all[0].ConvID != rawID || all[0].Provider != providerAgy {
		t.Fatalf("expected newer CLI copy to win dedupe, got %+v", all)
	}
	cands := discoverSearchCandidates(nil, 20)
	if len(cands) != 1 || cands[0].ConvID != rawID {
		t.Fatalf("expected search candidates deduped to 1 CLI entry, got %+v", cands)
	}
}

func TestSyncAgyDesktopSessionToCLI(t *testing.T) {
	tmpDir := t.TempDir()
	cliAppData := filepath.Join(tmpDir, "antigravity-cli")
	desktopAppData := filepath.Join(tmpDir, "antigravity")
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", cliAppData)
	t.Setenv("ANTIGRAVITY_DESKTOP_APP_DATA_DIR", desktopAppData)
	t.Setenv("IFLYTERM_AGY_DESKTOP_BRAIN_DIR", "")
	t.Setenv("CLAUDE_PROJECTS_DIR", filepath.Join(tmpDir, "claude"))
	t.Setenv("CODEX_SESSIONS_DIR", filepath.Join(tmpDir, "codex"))
	t.Setenv("PI_SESSIONS_DIR", filepath.Join(tmpDir, "pi"))

	// Reject prefixed/colon IDs strictly.
	if err := syncAgyDesktopSessionToCLI("agy-desktop:4079e0be-9a36-4c6a-a182-058d36d76b92"); err == nil {
		t.Fatalf("expected prefixed rawID with colon to be rejected")
	}

	rawID := "4079e0be-9a36-4c6a-a182-058d36d76b92"
	// Missing Desktop DB must fail explicitly rather than silently succeeding.
	if err := syncAgyDesktopSessionToCLI(rawID); err == nil {
		t.Fatalf("expected error when desktop .db is missing")
	}

	srcDB := filepath.Join(desktopAppData, "conversations", rawID+".db")
	if err := os.MkdirAll(filepath.Dir(srcDB), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcDB, []byte("desktop-db-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcDB+"-wal", []byte("desktop-wal-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcDB+"-shm", []byte("desktop-shm-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	srcTP := filepath.Join(desktopAppData, "brain", rawID, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(srcTP), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcTP, []byte("desktop-transcript\n"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := syncAgyDesktopSessionToCLI(rawID); err != nil {
		t.Fatalf("syncAgyDesktopSessionToCLI failed: %v", err)
	}

	dstDB := filepath.Join(cliAppData, "conversations", rawID+".db")
	gotDB, err := os.ReadFile(dstDB)
	if err != nil || string(gotDB) != "desktop-db-bytes" {
		t.Fatalf("unexpected synced db: %q err=%v", string(gotDB), err)
	}
	if gotWAL, err := os.ReadFile(dstDB + "-wal"); err != nil || string(gotWAL) != "desktop-wal-bytes" {
		t.Fatalf("expected WAL file synced, got %q err=%v", string(gotWAL), err)
	}
	if gotSHM, err := os.ReadFile(dstDB + "-shm"); err != nil || string(gotSHM) != "desktop-shm-bytes" {
		t.Fatalf("expected SHM file synced, got %q err=%v", string(gotSHM), err)
	}
	dstTP := filepath.Join(cliAppData, "brain", rawID, ".system_generated", "logs", "transcript.jsonl")
	gotTP, err := os.ReadFile(dstTP)
	if err != nil || string(gotTP) != "desktop-transcript\n" {
		t.Fatalf("unexpected synced transcript: %q err=%v", string(gotTP), err)
	}

	// Verify idempotency: existing CLI files must not be overwritten.
	if err := os.WriteFile(dstDB, []byte("cli-newer-db"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := syncAgyDesktopSessionToCLI(rawID); err != nil {
		t.Fatalf("second syncAgyDesktopSessionToCLI failed: %v", err)
	}
	gotDB2, _ := os.ReadFile(dstDB)
	if string(gotDB2) != "cli-newer-db" {
		t.Fatalf("existing CLI db should not be overwritten, got %q", string(gotDB2))
	}

	launchCmd, err := buildAgyLaunchCommand("", "", formatConvID(providerAgyDesktop, rawID))
	if err != nil {
		t.Fatalf("buildAgyLaunchCommand failed: %v", err)
	}
	if !strings.Contains(launchCmd, "--conversation "+rawID) {
		t.Fatalf("expected --conversation %s in launch cmd, got %q", rawID, launchCmd)
	}
	wrapperCmd, err := buildAgyLaunchCommand("agxy", "--model neon", formatConvID(providerAgyDesktop, rawID))
	if err != nil {
		t.Fatalf("buildAgyLaunchCommand wrapper failed: %v", err)
	}
	if wrapperCmd != "agxy --model neon --conversation "+rawID {
		t.Fatalf("expected agxy wrapper and args preserved for agy-desktop, got %q", wrapperCmd)
	}
	foreignCmd, err := buildAgyLaunchCommand("claude", "--model sonnet", formatConvID(providerAgyDesktop, rawID))
	if err != nil {
		t.Fatalf("buildAgyLaunchCommand foreign failed: %v", err)
	}
	if foreignCmd != "agy --conversation "+rawID {
		t.Fatalf("expected foreign claude cmd/args sanitized for agy-desktop, got %q", foreignCmd)
	}
}

func TestAgyDesktopResumeHTTPMissingDBAndInvalidID(t *testing.T) {
	tmpDir := t.TempDir()
	cliAppData := filepath.Join(tmpDir, "antigravity-cli")
	desktopAppData := filepath.Join(tmpDir, "antigravity")
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", cliAppData)
	t.Setenv("ANTIGRAVITY_DESKTOP_APP_DATA_DIR", desktopAppData)
	t.Setenv("IFLYTERM_AGY_DESKTOP_BRAIN_DIR", "")
	t.Setenv("WT_MIRROR_STATE_DIR", filepath.Join(tmpDir, "state"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mux := http.NewServeMux()
	registerAgyChatRoutes(ctx, mux, func(w http.ResponseWriter, r *http.Request) bool { return true }, func(uint32) string { return "" })

	// 1. Missing Desktop DB should fail cleanly with 500 rather than spawning a broken CLI tab.
	body := `{"conversation_id":"agy-desktop:4079e0be-9a36-4c6a-a182-058d36d76b92"}`
	req := httptest.NewRequest(http.MethodPost, "/api/agy/resume", strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when desktop db missing, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCopyDirIfMissingBudgetsAndSkipDir(t *testing.T) {
	tmpDir := t.TempDir()
	src := filepath.Join(tmpDir, "src")
	dst := filepath.Join(tmpDir, "dst")
	logsRel := filepath.Join(".system_generated", "logs")

	if err := os.MkdirAll(filepath.Join(src, logsRel), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, logsRel, "transcript.jsonl"), []byte("log-data"), 0644); err != nil {
		t.Fatal(err)
	}
	// Pre-existing file in dst should not be overwritten and must not consume copy budget.
	if err := os.MkdirAll(dst, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a_existing.bin"), []byte("1234567890"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "a_existing.bin"), []byte("keep-cli"), 0644); err != nil {
		t.Fatal(err)
	}
	// Three new 6-byte files; with maxTotalBytes=10 only the first should be copied.
	for _, name := range []string{"b_first.bin", "c_second.bin", "d_third.bin"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte("123456"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	if err := copyDirIfMissing(src, dst, true, 100, 10, 2, logsRel); err != nil {
		t.Fatalf("copyDirIfMissing failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dst, logsRel, "transcript.jsonl")); err == nil {
		t.Fatalf("expected skipped logs dir not to be copied")
	}
	if got, err := os.ReadFile(filepath.Join(dst, "a_existing.bin")); err != nil || string(got) != "keep-cli" {
		t.Fatalf("expected existing dst file preserved, got %q err=%v", string(got), err)
	}
	if got, err := os.ReadFile(filepath.Join(dst, "b_first.bin")); err != nil || string(got) != "123456" {
		t.Fatalf("expected first file within budget copied, got %q err=%v", string(got), err)
	}
	if _, err := os.Stat(filepath.Join(dst, "c_second.bin")); err == nil {
		t.Fatalf("expected second file exceeding total byte budget to be skipped")
	}

	// Verify maxFiles cap stops traversal once file count limit is hit.
	dst2 := filepath.Join(tmpDir, "dst2")
	if err := copyDirIfMissing(src, dst2, true, 100, 1024, 1, logsRel); err != nil {
		t.Fatalf("copyDirIfMissing maxFiles failed: %v", err)
	}
	copiedCount := 0
	for _, name := range []string{"a_existing.bin", "b_first.bin", "c_second.bin", "d_third.bin"} {
		if _, err := os.Stat(filepath.Join(dst2, name)); err == nil {
			copiedCount++
		}
	}
	if copiedCount != 1 {
		t.Fatalf("expected maxFiles=1 to copy exactly 1 file, got %d", copiedCount)
	}
}
