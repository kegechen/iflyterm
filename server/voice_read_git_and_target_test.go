package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVoiceReadOnlyIntentGitHistoryAndWriteGuards(t *testing.T) {
	shouldAllow := []struct {
		prompt  string
		summary string
	}{
		{"查看最近 10 次提交", "查看最近 10 次提交"},
		{"查看今天的提交和每次提交的具体改动", "查今天提交和改动"},
		{"看看最近几次提交都改了什么", "看最近提交改动"},
		{"查看昨天到现在的提交说明和改动文件", "查提交说明和改动文件"},
		{"查看当前分支有哪些未推送的提交和未提交的改动", "查未推送提交与未提交改动"},
		{"看看提交日志里涉及哪些修改", "看提交日志涉及哪些修改"},
		{"查看最近 5 个 commit 的改动摘要", "查最近 5 个 commit 改动"},
		{"查看今天提交了几个 commit，分别改了哪些模块", "查今天提交数和改动模块"},
		{"查看 git show abc1234 的改动详情", "查看单次提交改动详情"},
		{"查一下最近有哪些提交和改动", "查最近提交和改动"},
		{"把最近 5 条提交记录列出来看看", "列出最近 5 条提交记录"},
		{"查看当前工作区删除了哪些文件", "查工作区删了哪些文件"},
		{"查看最近构建日志和编译报错原因", "查构建日志和编译报错"},
		{"查看今天项目的提交和改动", "查今天项目提交和改动"},
		{"查看 commit 记录和待审 pull request", "查 commit 记录和 PR"},
		{"check recent git commits and diff", "check recent commits"},
		{"inspect latest commit summary", "inspect commit summary"},
		{"check pull request status", "check pull request"},
		{"check build status", "check build status"},
	}
	for _, tc := range shouldAllow {
		if ok, reason := isSafeReadOnlyVoiceDispatch(tc.prompt, tc.summary); !ok {
			t.Fatalf("expected pure read-only query to pass: prompt=%q summary=%q (blocked reason=%s)", tc.prompt, tc.summary, reason)
		}
	}

	shouldBlock := []struct {
		name    string
		prompt  string
		summary string
	}{
		{"cn_commit_code", "帮我提交代码", "提交代码"},
		{"cn_commit_changes_up", "把当前改动提交上去", "提交当前改动"},
		{"cn_commit_changes_done", "把最近的改动提交了", "提交改动"},
		{"cn_check_and_commit", "查一下状态并提交", "查并提交"},
		{"cn_modify_main", "分析并改动 main.go 配置", "改动配置"},
		{"cn_modify_a_bit", "查看代码，改动一下 auth.go 配置", "改动配置"},
		{"cn_apply_diff", "把 auth.go 的改动应用到主分支", "应用改动"},
		{"cn_then_commit", "查看最近提交记录，然后提交一下", "查后提交"},
		{"cn_shunbian_commit", "查看最近提交，顺便提交代码", "顺便提交"},
		{"cn_rollback_last", "查看最近提交，回滚上次提交", "回滚提交"},
		{"cn_delete_history", "删除最近提交记录", "删除提交"},
		{"cn_resubmit", "重新提交上次提交", "重新提交"},
		{"cn_hidden_git_commit", "查看 git log，不修改任何文件，git commit -m test", "查日志"},
		{"en_push_after_read", "check recent git commits and push", "check and push"},
		{"en_imperative_commit", "commit recent changes", "commit"},
		{"en_reset_after_read", "check latest commit and reset HEAD~1", "reset"},
		{"ambiguous_request", "帮我处理一下刚才那个东西", "处理东西"},
		{"word_boundary_project", "帮我看下 project 里的说明", "看说明"},
		// P0-1 regression: verb+object write mutations must NEVER be stripped by noun rules.
		{"p0_modify_file", "查看代码并修改文件", "查看并修改文件"},
		{"p0_modify_part", "分析原因并修改部分代码", "分析并修改代码"},
		{"p0_modify_content", "帮我看下并修改内容", "看下并修改内容"},
		{"p0_change_file", "查看代码并改动文件", "查看并改动文件"},
		{"p0_modify_time", "排查问题并修改时间", "排查并修改时间"},
		{"p0_disposal_commit_code", "查看状态并把当前代码提交", "查状态并把当前代码提交"},
		{"p0_disposal_commit_staged", "查看工作区并把暂存区提交", "把暂存区提交"},
		{"p0_disposal_change_files", "检查完把所有文件改动", "把所有文件改动"},
		{"p0_disposal_comma_commit", "帮我看下，把本地代码提交", "把本地代码提交"},
		{"p0_commit_content", "查看一下并提交内容", "查看并提交内容"},
		{"p0_release_version", "查看代码并发布版本", "查看并发布版本"},
		{"p0_deploy_version", "查看状态并部署版本", "查看并部署版本"},
		{"p0_push_logs", "查看并推送日志", "查看并推送日志"},
		{"p0_update_timeout", "查看配置并更新超时时间", "更新超时时间"},
		{"p0_start_service", "查看状态并启动服务", "启动服务"},
		{"p0_send_to_group", "查看日志并发送给群里", "发送给群里"},
		{"p0_commit_changes_inline", "查看代码并提交改动", "查并提交改动"},
		{"p0_commit_changes_comma", "帮我看下代码，提交改动", "提交改动"},
		{"p0_commit_changes_after_diff", "查看 diff 后提交改动", "查 diff 后提交改动"},
		{"p1_update_log", "查看代码并更新日志", "更新日志"},
		{"p1_push_records", "查看并推送记录", "推送记录"},
		{"p1_cn_en_commit_changes", "查看代码并 commit 改动", "commit 改动"},
		{"p1_delete_file", "查看代码并删除文件", "删除文件"},
		{"p1_modify_module", "查看代码并改动模块", "改动模块"},
	}
	for _, tc := range shouldBlock {
		if ok, _ := isSafeReadOnlyVoiceDispatch(tc.prompt, tc.summary); ok {
			t.Fatalf("case %s: expected write/ambiguous prompt to be blocked: prompt=%q summary=%q", tc.name, tc.prompt, tc.summary)
		}
	}
}

func runTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=tester@example.com",
		"GIT_TERMINAL_PROMPT=0",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func TestVoiceToolReadProjectGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not installed")
	}

	repoA := t.TempDir()
	runTestGit(t, repoA, "init")
	if err := os.WriteFile(filepath.Join(repoA, "app.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repoA, "add", "app.go")
	runTestGit(t, repoA, "commit", "-m", "feat: initial commit")
	if err := os.WriteFile(filepath.Join(repoA, "app.go"), []byte("package main\nfunc main() { println(1) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repoA, "add", "app.go")
	runTestGit(t, repoA, "commit", "-m", "fix: print startup banner")
	// Leave one unstaged modification for status/diff checks.
	if err := os.WriteFile(filepath.Join(repoA, "app.go"), []byte("package main\nfunc main() { println(2) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	repoB := t.TempDir()
	runTestGit(t, repoB, "init")
	if err := os.WriteFile(filepath.Join(repoB, "helper.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repoB, "add", "helper.txt")
	runTestGit(t, repoB, "commit", "-m", "docs: helper repo commit")

	nonRepo := t.TempDir()

	vc := newVoiceConciergeManager(VoiceConfig{}, nil, nil)
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{
			{WTPID: 1001, ConversationID: "aaaa1111-0000-0000-0000-000000000001", Alias: "主会话", Cwd: repoA, RunState: stateIdle},
			{WTPID: 2002, ConversationID: "700153d6-0000-0000-0000-000000000002", Alias: "小助手", Cwd: repoB, RunState: stateIdle},
			{WTPID: 3003, ConversationID: "bbbb3333-0000-0000-0000-000000000003", Alias: "非仓库", Cwd: nonRepo, RunState: stateIdle},
		}
	}

	// 1. log
	logOut := vc.toolReadProjectGit(context.Background(), voiceReadGitArgs{WTPID: 1001, Action: "log", Limit: 5})
	if !strings.Contains(logOut, "fix: print startup banner") || !strings.Contains(logOut, "feat: initial commit") {
		t.Fatalf("expected commit subjects in log output, got: %s", logOut)
	}

	// 2. status
	statusOut := vc.toolReadProjectGit(context.Background(), voiceReadGitArgs{WTPID: 1001, Action: "status"})
	if !strings.Contains(statusOut, "app.go") {
		t.Fatalf("expected modified app.go in status output, got: %s", statusOut)
	}

	// 3. diff (--stat only, no secret/raw file leak)
	diffOut := vc.toolReadProjectGit(context.Background(), voiceReadGitArgs{WTPID: 1001, Action: "diff"})
	if !strings.Contains(diffOut, "app.go") {
		t.Fatalf("expected app.go in diff --stat output, got: %s", diffOut)
	}

	// 4. show HEAD
	showOut := vc.toolReadProjectGit(context.Background(), voiceReadGitArgs{WTPID: 1001, Action: "show", Ref: "HEAD"})
	if !strings.Contains(showOut, "fix: print startup banner") {
		t.Fatalf("expected HEAD subject in show output, got: %s", showOut)
	}

	// 5. branch
	branchOut := vc.toolReadProjectGit(context.Background(), voiceReadGitArgs{WTPID: 1001, Action: "branch"})
	if !strings.Contains(branchOut, "fix: print startup banner") {
		t.Fatalf("expected branch listing with commit subject, got: %s", branchOut)
	}

	// 6. Query another session's repo via target_session alias.
	helperOut := vc.toolReadProjectGit(context.Background(), voiceReadGitArgs{TargetSession: "小助手", Action: "log", Limit: 3})
	if !strings.Contains(helperOut, "docs: helper repo commit") {
		t.Fatalf("expected helper repo log via target_session, got: %s", helperOut)
	}

	// 7. Non-git directory returns friendly error.
	nonRepoOut := vc.toolReadProjectGit(context.Background(), voiceReadGitArgs{WTPID: 3003, Action: "log"})
	if !strings.Contains(nonRepoOut, "不是 Git 仓库") {
		t.Fatalf("expected friendly non-git error, got: %s", nonRepoOut)
	}

	// 8. Security hardening: flag injection, colon object read, blob SHA leak, path traversal, wildcards, sensitive files.
	blobHashCmd := exec.Command("git", "rev-parse", "HEAD:app.go")
	blobHashCmd.Dir = repoA
	blobHashRaw, berr := blobHashCmd.Output()
	if berr != nil {
		t.Fatalf("failed to get blob sha: %v", berr)
	}
	blobSHA := strings.TrimSpace(string(blobHashRaw))

	secCases := []voiceReadGitArgs{
		{WTPID: 1001, Action: "log", Since: "--exec=evil"},
		{WTPID: 1001, Action: "log", Author: "-n1"},
		{WTPID: 1001, Action: "show", Ref: "HEAD:.env"},
		{WTPID: 1001, Action: "show", Ref: blobSHA},
		{WTPID: 1001, Action: "show", Ref: "--output=evil.txt"},
		{WTPID: 1001, Action: "log", RelPath: "../secret.txt"},
		{WTPID: 1001, Action: "log", RelPath: ".git/config"},
		{WTPID: 1001, Action: "log", RelPath: ".env"},
		{WTPID: 1001, Action: "log", RelPath: ".e*"},
		{WTPID: 1001, Action: "log", RelPath: "web.json"},
		{WTPID: 1001, Action: "push"},
	}
	for i, sc := range secCases {
		out := vc.toolReadProjectGit(context.Background(), sc)
		if !strings.Contains(out, `"error"`) {
			t.Fatalf("security case #%d (%+v) must be rejected, got: %s", i, sc, out)
		}
	}
}

func TestVoiceTargetSessionResolutionAndCrossSessionDispatch(t *testing.T) {
	cwdMain := t.TempDir()
	cwdHelper := t.TempDir()
	cwdUI := t.TempDir()

	tabs := []AgyTabSummary{
		{
			WTPID:          36860,
			ConversationID: "3e11242d-77f2-4f42-8af6-cd1377bcfdd3",
			Alias:          "老A",
			Title:          "iFlyterm 话事人",
			Role:           &SessionRoleSummary{RoleID: "coordinator", Name: "话事人"},
			Cwd:            cwdMain,
			RunState:       stateIdle,
		},
		{
			WTPID:          31552,
			ConversationID: "700153d6-f3cc-4b0a-b71d-e1f69dac0acb",
			Alias:          "小助手",
			Title:          "iflyterm 小助手",
			Role:           &SessionRoleSummary{RoleID: "engineer", Name: "研发"},
			Cwd:            cwdHelper,
			RunState:       stateIdle,
		},
		{
			WTPID:          7368,
			ConversationID: "18275002-20e5-4d81-b5cd-64dc055f9f27",
			Alias:          "UI",
			Title:          "UI/UX 设计",
			Role:           &SessionRoleSummary{RoleID: "ui", Name: "UI设计"},
			Cwd:            cwdUI,
			RunState:       stateIdle,
		},
	}

	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, nil, nil)
	vc.listTabsFn = func() []AgyTabSummary { return tabs }
	type dispatchRec struct {
		pid  uint32
		text string
	}
	var dispatched []dispatchRec
	vc.dispatchFn = func(ctx context.Context, targetCID string, targetPID uint32, text string, enqueueIfBusy bool, targetState string) (string, error) {
		dispatched = append(dispatched, dispatchRec{pid: targetPID, text: text})
		return "direct", nil
	}

	// 1. Explicit target_session="@小助手" routes to wt_pid=31552 instead of focus 36860.
	ctxFromMain := withVoiceTurnMeta(context.Background(), 36860, "帮我发给小助手，查一下待评审的 PR 列表")
	out1, draft1, auto1 := vc.toolProposeDispatchWithTarget(
		ctxFromMain, "vs-route-1", 36860, "@小助手",
		"查看待评审的 PR 列表", "查待评审 PR", true,
	)
	if draft1 != nil || auto1 == nil || auto1.TargetWTPID != 31552 {
		t.Fatalf("expected read-only dispatch to route to @小助手(31552), got draft=%v auto=%+v out=%s", draft1, auto1, out1)
	}
	if len(dispatched) != 1 || dispatched[0].pid != 31552 {
		t.Fatalf("expected dispatch to PID 31552, got %+v", dispatched)
	}

	// 2. Utterance fallback guard: even if LLM forgets target_session and passes focusWTPID=36860,
	// "发给小助手..." deterministically reroutes to @小助手 (31552).
	out2, draft2, auto2 := vc.toolProposeDispatchWithTarget(
		ctxFromMain, "vs-route-1", 36860, "",
		"查看待评审的 PR 列表", "查待评审 PR", true,
	)
	if draft2 != nil || auto2 == nil || auto2.TargetWTPID != 31552 {
		t.Fatalf("expected utterance reroute to @小助手(31552), got draft=%v auto=%+v out=%s", draft2, auto2, out2)
	}

	// 3. No false reroute on casual non-directed mention, negated target, meta bug discussion, or multi-target ambiguity.
	noRerouteCases := []string{
		"帮我给 UI 加个按钮",
		"发给 uid 字段加个非空校验",
		"别发给小助手，直接让老A查一下待评审的 PR",
		"不要发给 @小助手，就在当前会话查",
		"帮我修一下发给小助手时错发的 bug",
		"帮我改下登录接口，失败时通知UI弹窗",
		"发给小助手和发给UI都查一下状态",
		"发给小助手和UI查一下状态",
	}
	for _, utt := range noRerouteCases {
		if tab, ok := extractExplicitNonFocusTargetFromUtterance(utt, tabs, 36860); ok {
			t.Fatalf("must NOT reroute utterance %q to tab %+v", utt, tab)
		}
	}
	// Spoken short-code label "7001号会话" must resolve back to @小助手 (31552).
	if tab7001, ok7001, err7001 := resolveVoiceTargetSessionByName(tabs, "7001号会话"); !ok7001 || err7001 != "" || tab7001.WTPID != 31552 {
		t.Fatalf("expected '7001号会话' to resolve to 31552, got ok=%v err=%q tab=%+v", ok7001, err7001, tab7001)
	}

	// 4. Unknown target_session MUST return error and NEVER silently fall back to focus session.
	outUnknown, draftUnknown, autoUnknown := vc.toolProposeDispatchWithTarget(
		ctxFromMain, "vs-route-1", 36860, "不存在的会话",
		"查看待评审的 PR 列表", "查待评审 PR", true,
	)
	if draftUnknown != nil || autoUnknown != nil || !strings.Contains(outUnknown, `"error"`) {
		t.Fatalf("unknown target_session must fail without fallback, got draft=%v auto=%v out=%s", draftUnknown, autoUnknown, outUnknown)
	}

	// 5. Cross-session write draft keeps OriginFocusWTPID=36860 and TargetWTPID=31552,
	// so voice confirm in focus 36860 consumes and dispatches to 31552, while focus 99999 does NOT.
	ctxWrite := withVoiceTurnMeta(context.Background(), 36860, "发给小助手，帮我修改登录超时时间")
	out3, draft3, auto3 := vc.toolProposeDispatchWithTarget(
		ctxWrite, "vs-route-confirm", 0, "小助手",
		"修改登录超时时间为 30 秒", "修改登录超时时间", false,
	)
	if draft3 == nil || auto3 != nil || draft3.TargetWTPID != 31552 || draft3.OriginFocusWTPID != 36860 {
		t.Fatalf("expected pending draft for 31552 with origin 36860, got draft=%+v auto=%v out=%s", draft3, auto3, out3)
	}
	// Another focus tab must NOT see or consume this draft.
	if vc.peekLatestActiveDispatchForSession("vs-route-confirm", 99999) != nil {
		t.Fatalf("unrelated focusWTPID 99999 must not peek draft created in 36860")
	}
	if _, okWrong := vc.consumeLatestActiveDispatchForSession("vs-route-confirm", 99999); okWrong {
		t.Fatalf("unrelated focusWTPID 99999 must not consume draft created in 36860")
	}
	// Confirming from original focus tab 36860 succeeds and targets 31552.
	consumed, okConfirm := vc.consumeLatestActiveDispatchForSession("vs-route-confirm", 36860)
	if !okConfirm || consumed.TargetWTPID != 31552 || consumed.TargetAlias != "小助手" {
		t.Fatalf("expected confirm from origin focus 36860 to consume draft for 31552, got ok=%v snap=%+v", okConfirm, consumed)
	}

	// 5b. End-to-end HTTP POST /api/voice/dispatch/confirm on a cross-session draft targets 31552,
	// returns target_alias, and does not inject main-session agy call-mode delegation prefix.
	vc.mu.Lock()
	vc.sessions["vs-route-http"] = &voiceSession{
		ID:          "vs-route-http",
		TargetWTPID: 36860,
		EngineMode:  voiceEngineAgySubagent,
		UpdatedAt:   time.Now(),
	}
	vc.mu.Unlock()
	tabs[1].Provider = "agy"
	_, draftHTTP, _ := vc.toolProposeDispatchWithTarget(
		ctxWrite, "vs-route-http", 0, "小助手",
		"修改登录超时时间为 30 秒", "修改登录超时时间", false,
	)
	if draftHTTP == nil {
		t.Fatalf("expected pending draft for HTTP confirm test")
	}
	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })
	confirmBody, _ := json.Marshal(map[string]any{
		"voice_session_id": "vs-route-http",
		"dispatch_id":      draftHTTP.DispatchID,
		"expected_hash":    draftHTTP.ExpectedHash,
	})
	confirmRec := httptest.NewRecorder()
	mux.ServeHTTP(confirmRec, httptest.NewRequest(http.MethodPost, "/api/voice/dispatch/confirm", strings.NewReader(string(confirmBody))))
	if confirmRec.Code != http.StatusOK {
		t.Fatalf("expected HTTP confirm 200, got %d body=%s", confirmRec.Code, confirmRec.Body.String())
	}
	if !strings.Contains(confirmRec.Body.String(), `"target_wt_pid":31552`) || !strings.Contains(confirmRec.Body.String(), `"target_alias":"小助手"`) {
		t.Fatalf("expected HTTP confirm response to include target_wt_pid=31552 and target_alias=小助手, got: %s", confirmRec.Body.String())
	}
	lastDisp := dispatched[len(dispatched)-1]
	if lastDisp.pid != 31552 || strings.Contains(lastDisp.text, voiceAgyCallModeDelegationPrefix) {
		t.Fatalf("expected HTTP cross-session dispatch to 31552 without call-mode delegation prefix, got %+v", lastDisp)
	}
	vc.mu.Lock()
	if vc.sessions["vs-route-http"].PendingDispatchedWatch {
		vc.mu.Unlock()
		t.Fatalf("cross-session confirm must NOT set focus session PendingDispatchedWatch")
	}
	vc.mu.Unlock()

	// 6. Focus snapshot includes other_active_sessions with alias & role; list_active_sessions includes alias & role.
	snapJSON := vc.buildFocusContextSnapshotJSON(36860)
	if !strings.Contains(snapJSON, `"other_active_sessions"`) || !strings.Contains(snapJSON, `"小助手"`) || !strings.Contains(snapJSON, `31552`) {
		t.Fatalf("expected focus snapshot to expose other_active_sessions with @小助手(31552), got: %s", snapJSON)
	}
	listJSON := vc.toolListActiveSessions()
	if !strings.Contains(listJSON, `"alias":"小助手"`) || !strings.Contains(listJSON, `"role":"UI设计"`) {
		t.Fatalf("expected list_active_sessions to include alias and role, got: %s", listJSON)
	}

	// 7. System prompt & subagent bootstrap prompt reflect local git handling and cross-session targeting.
	sysPrompt := buildVoiceSystemPrompt("brainstorm", 36860, voiceRuntimeIdentity{AssistantName: "9527"})
	if !strings.Contains(sysPrompt, "read_project_git") || !strings.Contains(sysPrompt, "other_active_sessions") {
		t.Fatalf("expected buildVoiceSystemPrompt to guide read_project_git and other_active_sessions")
	}
	bootPrompt := buildAgySubagentBootstrapPrompt("vs-12345678", "9527", "brainstorm", "wt-mirror")
	if !strings.Contains(bootPrompt, "propose_wt_pid") || !strings.Contains(bootPrompt, "propose_target") || !strings.Contains(bootPrompt, "git log/status/diff") {
		t.Fatalf("expected buildAgySubagentBootstrapPrompt to guide local git and cross-session target fields")
	}
}

func TestVoiceSubagentBridgeCrossSessionTargetRoute(t *testing.T) {
	cwdMain := t.TempDir()
	cwdHelper := t.TempDir()

	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, nil, nil)
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{
			{WTPID: 36860, ConversationID: "3e11242d-0000-0000-0000-000000000001", Alias: "老A", Cwd: cwdMain, RunState: stateIdle},
			{WTPID: 31552, ConversationID: "700153d6-0000-0000-0000-000000000002", Alias: "小助手", Cwd: cwdHelper, RunState: stateIdle},
		}
	}
	var gotPID uint32
	vc.dispatchFn = func(ctx context.Context, targetCID string, targetPID uint32, text string, enqueueIfBusy bool, targetState string) (string, error) {
		gotPID = targetPID
		return "direct", nil
	}

	b, err := newVoiceSubagentBridge("vs-bridge-target", 36860, "3e11242d-0000-0000-0000-000000000001", "http://127.0.0.1:7681")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	vc.mu.Lock()
	vc.sessions["vs-bridge-target"] = &voiceSession{
		ID:             "vs-bridge-target",
		TargetWTPID:    36860,
		EngineMode:     voiceEngineAgySubagent,
		subagentBridge: b,
		UpdatedAt:      time.Now(),
	}
	vc.mu.Unlock()

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

	go func() {
		turn, _, _ := b.waitForTurn(context.Background())
		if turn != nil {
			b.submitReply(voiceBridgeReplyMsg{
				TurnID:          turn.TurnID,
				Text:            "",
				ProposeSummary:  "查待评审 PR",
				ProposePrompt:   "查看待评审的 PR 列表",
				ProposeReadOnly: true,
				ProposeTarget:   "小助手",
			})
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for !b.IsConnected() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !b.IsConnected() {
		t.Fatalf("bridge waitForTurn goroutine did not connect in time")
	}

	reqBody, _ := json.Marshal(map[string]any{
		"voice_session_id": "vs-bridge-target",
		"focus_wt_pid":     36860,
		"text":             "帮我发给小助手查一下待评审的 PR",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(string(reqBody)))
	req.RemoteAddr = "127.0.0.1:12345"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if gotPID != 31552 {
		t.Fatalf("expected bridge reply with propose_target=小助手 to dispatch to 31552, got %d (body=%s)", gotPID, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "小助手") {
		t.Fatalf("expected spoken SSE receipt to mention 小助手, got: %s", rec.Body.String())
	}
}
