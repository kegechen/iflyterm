package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestVoiceFocusSnapshot_FiltersBareShellsAndPreservesAllRealAgents(t *testing.T) {
	mgr := newAgyManager()
	mgr.drafts = newAgyDraftStore(filepath.Join(t.TempDir(), "drafts.json"))
	mgr.queues = newAgyQueueStore(filepath.Join(t.TempDir(), "queues.json"))
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, mgr, nil)
	vc.skipIPCheckForTest = true

	repoDir := filepath.Join(t.TempDir(), "demo-repo")
	tabs := []AgyTabSummary{
		// Focus session
		{
			WTPID:          36860,
			HasAgy:         true,
			Provider:       "agy",
			ConversationID: "3e110000-0000-0000-0000-000000000001",
			Alias:          "coord",
			Title:          "Coordinator",
			Cwd:            repoDir,
			RunState:       stateIdle,
			MainRunState:   stateIdle,
			Role:           &SessionRoleSummary{RoleID: "coordinator", Name: "总调度"},
		},
		// 5 bare shell tabs (including one with leftover Alias/Role from an exited CLI)
		{WTPID: 10001, Title: "pwsh.exe", Cwd: repoDir, RunState: stateIdle},
		{WTPID: 10002, Title: "pwsh.exe", Cwd: repoDir, RunState: stateIdle, Alias: "staleDev", Role: &SessionRoleSummary{RoleID: "engineer", Name: "研发"}},
		{WTPID: 10003, Title: "bash", Cwd: repoDir, RunState: stateIdle},
		{WTPID: 10004, Title: "cmd.exe", Cwd: repoDir, RunState: stateIdle},
		{WTPID: 10005, Title: "pwsh.exe", Cwd: repoDir, RunState: stateIdle},
		// 8 real agent sessions (simulating multi-agent workspace)
		{WTPID: 20001, HasAgy: true, Provider: "agy", ConversationID: "aa010000-0000-0000-0000-000000000001", Alias: "devA", Title: "研发 A", Cwd: repoDir, RunState: stateRunning, MainRunState: stateRunning, Role: &SessionRoleSummary{RoleID: "engineer", Name: "研发"}},
		{WTPID: 20002, HasAgy: true, Provider: "agy", ConversationID: "bb020000-0000-0000-0000-000000000002", Alias: "devB", Title: "研发 B", Cwd: repoDir, RunState: stateRunning, MainRunState: stateRunning, Role: &SessionRoleSummary{RoleID: "engineer", Name: "研发"}},
		{WTPID: 20003, HasAgy: true, Provider: "agy", ConversationID: "cc030000-0000-0000-0000-000000000003", Alias: "devC", Title: "研发 C", Cwd: repoDir, RunState: stateIdle, MainRunState: stateIdle, Role: &SessionRoleSummary{RoleID: "engineer", Name: "研发"}},
		{WTPID: 20004, HasAgy: true, Provider: "agy", ConversationID: "dd040000-0000-0000-0000-000000000004", Alias: "devD", Title: "研发 D", Cwd: repoDir, RunState: stateIdle, MainRunState: stateIdle, Role: &SessionRoleSummary{RoleID: "engineer", Name: "研发"}},
		{WTPID: 20005, HasAgy: true, Provider: "agy", ConversationID: "ee050000-0000-0000-0000-000000000005", Alias: "arch", Title: "架构设计", Cwd: repoDir, RunState: stateIdle, MainRunState: stateIdle, Role: &SessionRoleSummary{RoleID: "architect", Name: "架构师"}},
		{WTPID: 20006, HasAgy: true, Provider: "agy", ConversationID: "ff060000-0000-0000-0000-000000000006", Alias: "ui", Title: "UI 设计", Cwd: repoDir, RunState: stateIdle, MainRunState: stateIdle},
		{WTPID: 20007, HasAgy: true, Provider: "agy", ConversationID: "11070000-0000-0000-0000-000000000007", Alias: "qaA", Title: "测试 A", Cwd: repoDir, RunState: stateIdle, MainRunState: stateIdle},
		// Mock-style agent tab without HasAgy=true (must still be kept via ConversationID/Alias)
		{WTPID: 20008, ConversationID: "22080000-0000-0000-0000-000000000008", Alias: "qaB", Title: "测试 B", Cwd: repoDir, RunState: stateIdle, MainRunState: stateIdle},
	}
	vc.listTabsFn = func() []AgyTabSummary { return tabs }
	vc.getTranscriptFn = func(convID string) (cachedTranscript, error) {
		return cachedTranscript{
			items: []AgyChatItem{
				{Seq: 1, Role: "user", Content: "查一下各个研发会话当前状态"},
				{Seq: 2, Role: "assistant", Content: "好的，马上为你汇总所有活跃会话的运行状态"},
			},
		}, nil
	}

	snap, _, _ := vc.computeFocusContextSnapshotJSON(36860)
	if len(snap) > voiceFocusSnapshotMaxBytes {
		t.Fatalf("snapshot exceeded max bytes: got %d > %d", len(snap), voiceFocusSnapshotMaxBytes)
	}
	if !utf8.ValidString(snap) {
		t.Fatalf("snapshot is not valid UTF-8")
	}

	var doc map[string]any
	if err := json.Unmarshal([]byte(snap), &doc); err != nil {
		t.Fatalf("invalid snapshot JSON: %v\n%s", err, snap)
	}
	others, ok := doc["other_active_sessions"].([]any)
	if !ok {
		t.Fatalf("expected other_active_sessions array in snapshot: %s", snap)
	}
	if len(others) != 8 {
		t.Fatalf("expected all 8 real agent sessions preserved (5 bare shells excluded), got %d: %s", len(others), snap)
	}
	if _, hasTrunc := doc["other_active_sessions_truncated"]; hasTrunc {
		t.Fatalf("did not expect other_active_sessions_truncated when all 8 agents fit: %s", snap)
	}
	seenTitles := map[string]bool{}
	for _, rawItem := range others {
		m := rawItem.(map[string]any)
		pid := uint32(m["wt_pid"].(float64))
		if pid >= 10001 && pid <= 10005 {
			t.Fatalf("bare shell tab wt_pid=%d leaked into other_active_sessions", pid)
		}
		if tl, ok := m["title"].(string); ok {
			seenTitles[tl] = true
		}
	}
	for _, want := range []string{"研发 A", "研发 B", "研发 C", "研发 D", "测试 B"} {
		if !seenTitles[want] {
			t.Fatalf("expected title %q in other_active_sessions, got titles=%v\nsnap=%s", want, seenTitles, snap)
		}
	}

	// toolListActiveSessions must also exclude the 5 bare shells and report bare_terminal_count=5.
	listJSON := vc.toolListActiveSessions()
	var listDoc map[string]any
	if err := json.Unmarshal([]byte(listJSON), &listDoc); err != nil {
		t.Fatalf("invalid list_active_sessions JSON: %v", err)
	}
	if int(listDoc["count"].(float64)) != 9 || int(listDoc["total_count"].(float64)) != 9 {
		t.Fatalf("expected count=9 and total_count=9, got count=%v total_count=%v", listDoc["count"], listDoc["total_count"])
	}
	if int(listDoc["bare_terminal_count"].(float64)) != 5 {
		t.Fatalf("expected bare_terminal_count=5, got %v", listDoc["bare_terminal_count"])
	}
	if _, hasTrunc := listDoc["truncated"]; hasTrunc {
		t.Fatalf("did not expect truncated flag for 9 agents: %s", listJSON)
	}
}

func TestVoiceFocusSnapshot_TruncationMetadataUnderBudgetAndLivePatch(t *testing.T) {
	mgr := newAgyManager()
	mgr.drafts = newAgyDraftStore(filepath.Join(t.TempDir(), "drafts.json"))
	mgr.queues = newAgyQueueStore(filepath.Join(t.TempDir(), "queues.json"))
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, mgr, nil)
	vc.skipIPCheckForTest = true

	repoDir := filepath.Join(t.TempDir(), "demo-repo")
	tabs := []AgyTabSummary{
		{
			WTPID:          36860,
			HasAgy:         true,
			Provider:       "agy",
			ConversationID: "3e110000-0000-0000-0000-000000000001",
			Alias:          "coord",
			Title:          "Coordinator",
			Cwd:            repoDir,
			RunState:       stateRunning,
			MainRunState:   stateIdle,
			RunningSubagents: 2,
		},
	}
	// Add 18 real agent sessions + 3 bare shells so snapshot MUST truncate other_active_sessions under 2200B.
	for i := 0; i < 18; i++ {
		tabs = append(tabs, AgyTabSummary{
			WTPID:          uint32(40000 + i),
			HasAgy:         true,
			Provider:       "agy",
			ConversationID: fmt.Sprintf("a%03d0000-0000-0000-0000-000000000000", i),
			Alias:          fmt.Sprintf("worker_%02d", i),
			Title:          fmt.Sprintf("并发压测超长会话标题_%02d_任务执行中", i),
			Cwd:            filepath.Join(t.TempDir(), fmt.Sprintf("project-other-%02d", i)),
			RunState:       stateRunning,
			MainRunState:   stateRunning,
		})
	}
	for i := 0; i < 3; i++ {
		tabs = append(tabs, AgyTabSummary{WTPID: uint32(50000 + i), Title: "pwsh.exe", Cwd: repoDir, RunState: stateIdle})
	}
	vc.listTabsFn = func() []AgyTabSummary { return tabs }
	vc.getTranscriptFn = func(convID string) (cachedTranscript, error) {
		return cachedTranscript{
			items: []AgyChatItem{
				{Seq: 1, Role: "user", Content: strings.Repeat("这是一段较长的用户历史提问用于测试预算裁剪", 6)},
				{Seq: 2, Role: "assistant", Content: strings.Repeat("这是一段较长的助手历史答复用于测试预算裁剪", 6)},
			},
		}, nil
	}

	snap, _, _ := vc.computeFocusContextSnapshotJSON(36860)
	if len(snap) > voiceFocusSnapshotMaxBytes {
		t.Fatalf("snapshot exceeded %d bytes: got %d", voiceFocusSnapshotMaxBytes, len(snap))
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(snap), &doc); err != nil {
		t.Fatalf("invalid truncated snapshot JSON: %v", err)
	}
	if trunc, _ := doc["other_active_sessions_truncated"].(bool); !trunc {
		t.Fatalf("expected other_active_sessions_truncated=true, got %v\nsnap=%s", doc["other_active_sessions_truncated"], snap)
	}
	if total, ok := doc["other_active_sessions_total"].(float64); !ok || int(total) != 18 {
		t.Fatalf("expected other_active_sessions_total=18 (excluding 3 bare shells), got %v", doc["other_active_sessions_total"])
	}
	if rawOthers, ok := doc["other_active_sessions"].([]any); ok && len(rawOthers) >= 18 {
		t.Fatalf("expected truncated other_active_sessions count < 18, got %d", len(rawOthers))
	}

	// toolListActiveSessions with 19 real agents must report count=16, total_count=19, truncated=true, bare_terminal_count=3.
	listJSON := vc.toolListActiveSessions()
	var listDoc map[string]any
	if err := json.Unmarshal([]byte(listJSON), &listDoc); err != nil {
		t.Fatalf("invalid list JSON: %v", err)
	}
	if int(listDoc["count"].(float64)) != 16 || int(listDoc["total_count"].(float64)) != 19 {
		t.Fatalf("expected count=16 total_count=19, got count=%v total_count=%v", listDoc["count"], listDoc["total_count"])
	}
	if trunc, _ := listDoc["truncated"].(bool); !trunc {
		t.Fatalf("expected truncated=true in list_active_sessions: %s", listJSON)
	}
	if int(listDoc["bare_terminal_count"].(float64)) != 3 {
		t.Fatalf("expected bare_terminal_count=3, got %v", listDoc["bare_terminal_count"])
	}

	// patchFocusSnapshotLiveFields pushing over 2200B must drop other_active_sessions
	// AND preserve other_active_sessions_total / other_active_sessions_truncated metadata.
	nearLimitDoc := map[string]any{
		"session": map[string]any{
			"wt_pid":              36860,
			"run_state":           stateIdle,
			"effective_run_state": stateIdle,
			"busy_kind":           stateIdle,
			"has_draft":           false,
			"pending_queue_count": 0,
			"busy_breakdown": map[string]any{
				"main_busy":               false,
				"has_pending_auth_prompt": false,
				"summary_cn":              "idle",
			},
			"padding": "",
		},
		"queue_status": map[string]any{
			"pending_count": 0,
			"pending_items": []any{},
		},
		"other_active_sessions": []any{
			map[string]any{"wt_pid": 20001, "short_code": "aa01", "title": strings.Repeat("会话", 25), "run_state": stateRunning},
			map[string]any{"wt_pid": 20002, "short_code": "bb02", "title": strings.Repeat("会话", 25), "run_state": stateIdle},
			map[string]any{"wt_pid": 20003, "short_code": "cc03", "title": strings.Repeat("会话", 25), "run_state": stateIdle},
		},
	}
	baseLen := len(marshalToolJSON(nearLimitDoc))
	if padNeed := voiceFocusSnapshotMaxBytes - baseLen - 12; padNeed > 0 {
		nearLimitDoc["session"].(map[string]any)["padding"] = strings.Repeat("x", padNeed)
	}
	nearLimitJSON := marshalToolJSON(nearLimitDoc)
	if len(nearLimitJSON) > voiceFocusSnapshotMaxBytes {
		t.Fatalf("test setup error: base JSON already %d > %d", len(nearLimitJSON), voiceFocusSnapshotMaxBytes)
	}
	patched := patchFocusSnapshotLiveFields(nearLimitJSON, true, true, 12345)
	if len(patched) > voiceFocusSnapshotMaxBytes {
		t.Fatalf("patched snapshot exceeded %d bytes: got %d", voiceFocusSnapshotMaxBytes, len(patched))
	}
	var patchedDoc map[string]any
	if err := json.Unmarshal([]byte(patched), &patchedDoc); err != nil {
		t.Fatalf("invalid patched JSON: %v", err)
	}
	if _, stillHas := patchedDoc["other_active_sessions"]; stillHas {
		t.Fatalf("expected live patch overflow to drop other_active_sessions, got: %s", patched)
	}
	if trunc, _ := patchedDoc["other_active_sessions_truncated"].(bool); !trunc {
		t.Fatalf("expected other_active_sessions_truncated=true after live patch dropped other_active_sessions: %s", patched)
	}
	if int(patchedDoc["other_active_sessions_total"].(float64)) != 3 {
		t.Fatalf("expected other_active_sessions_total=3 after live patch, got %v", patchedDoc["other_active_sessions_total"])
	}

	// patchFocusSnapshotLiveFields when cachedJSON already dropped other_active_sessions/recent_turns
	// must trim pending_items / briefs first, stay <=2200B, and keep truncation metadata alive.
	preTrimmedDoc := map[string]any{
		"session": map[string]any{
			"wt_pid":              36860,
			"title":               strings.Repeat("很长的焦点标题", 8),
			"run_state":           stateIdle,
			"effective_run_state": stateIdle,
			"busy_kind":           stateIdle,
			"has_draft":           false,
			"pending_queue_count": 2,
			"busy_breakdown": map[string]any{
				"main_busy":               false,
				"has_pending_auth_prompt": false,
				"summary_cn":              "idle",
			},
			"active_tasks_brief": []string{strings.Repeat("构建中", 12), strings.Repeat("检查中", 12)},
			"padding":            "",
		},
		"queue_status": map[string]any{
			"pending_count": 2,
			"in_progress":   map[string]any{"summary": strings.Repeat("进行中的长任务摘要", 6)},
			"pending_items": []any{
				map[string]any{"id": "q1", "summary": strings.Repeat("排队消息一", 12)},
				map[string]any{"id": "q2", "summary": strings.Repeat("排队消息二", 12)},
			},
		},
		"other_active_sessions_total":     12,
		"other_active_sessions_truncated": true,
	}
	preLen := len(marshalToolJSON(preTrimmedDoc))
	if padNeed := voiceFocusSnapshotMaxBytes - preLen - 10; padNeed > 0 {
		preTrimmedDoc["session"].(map[string]any)["padding"] = strings.Repeat("y", padNeed)
	}
	preTrimmedJSON := marshalToolJSON(preTrimmedDoc)
	patchedPre := patchFocusSnapshotLiveFields(preTrimmedJSON, true, true, 2)
	if len(patchedPre) > voiceFocusSnapshotMaxBytes {
		t.Fatalf("pre-trimmed live patch exceeded %d bytes: got %d", voiceFocusSnapshotMaxBytes, len(patchedPre))
	}
	var patchedPreDoc map[string]any
	if err := json.Unmarshal([]byte(patchedPre), &patchedPreDoc); err != nil {
		t.Fatalf("invalid pre-trimmed patched JSON: %v", err)
	}
	if trunc, _ := patchedPreDoc["other_active_sessions_truncated"].(bool); !trunc {
		t.Fatalf("expected truncation flag to survive live patch by trimming pending_items/briefs first: %s", patchedPre)
	}
	if int(patchedPreDoc["other_active_sessions_total"].(float64)) != 12 {
		t.Fatalf("expected other_active_sessions_total=12 to survive live patch, got %v", patchedPreDoc["other_active_sessions_total"])
	}
}

func TestVoiceToolRegistry_ListActiveSessionsCuesAndTitleCrossRef(t *testing.T) {
	toolNames := func(tools []map[string]any) map[string]bool {
		res := make(map[string]bool, len(tools))
		for _, td := range tools {
			if fn, ok := td["function"].(map[string]any); ok {
				res[fmt.Sprint(fn["name"])] = true
			}
		}
		return res
	}

	positiveUtterances := []string{
		"帮我查一下活跃状态",
		"哪些会话活跃",
		"现在有哪些活跃的",
		"还有哪些窗口开着",
		"谁在跑任务",
		"谁在干活",
		"谁在线啊",
		"谁空闲着呢",
		"大家各自状态怎么样",
		"他们都什么状态",
		"研发 B 活不活跃",
	}
	for _, utt := range positiveUtterances {
		tools, mode := selectVoiceToolsForTurn(voiceToolSelectInput{
			ToolMode: voiceToolModeGated,
			UserText: utt,
		})
		if mode != voiceToolModeGated {
			t.Fatalf("expected gated mode, got %s", mode)
		}
		names := toolNames(tools)
		if !names["list_active_sessions"] {
			t.Fatalf("expected utterance %q to mount list_active_sessions, got %v", utt, names)
		}
	}

	// Normal non-session utterance must NOT mount list_active_sessions.
	normalTools, _ := selectVoiceToolsForTurn(voiceToolSelectInput{
		ToolMode: voiceToolModeGated,
		UserText: "帮我把刚才那段口语需求整理一下",
	})
	if toolNames(normalTools)["list_active_sessions"] {
		t.Fatalf("did not expect normal utterance to mount list_active_sessions")
	}

	// detectCrossSessionReference: short non-focus title matching ("研发 B" <-> "研发B"),
	// enforcing both left & right ASCII boundaries and ignoring bare shells / focus project title.
	repoDir := filepath.Join(t.TempDir(), "demo-repo")
	tabs := []AgyTabSummary{
		{WTPID: 36860, HasAgy: true, Provider: "agy", ConversationID: "3e110000-0000-0000-0000-000000000001", Title: "研发A", Cwd: repoDir},
		{WTPID: 11760, HasAgy: true, Provider: "agy", ConversationID: "1eb40000-0000-0000-0000-000000000002", Title: "研发 B", Cwd: repoDir},
		{WTPID: 16960, HasAgy: true, Provider: "agy", ConversationID: "03580000-0000-0000-0000-000000000003", Title: "测试B", Cwd: repoDir},
		{WTPID: 17001, HasAgy: true, Provider: "agy", ConversationID: "18270000-0000-0000-0000-000000000004", Title: "UI 设计", Cwd: repoDir},
		{WTPID: 17002, HasAgy: true, Provider: "agy", ConversationID: "18280000-0000-0000-0000-000000000005", Title: "Go 服务", Cwd: repoDir},
		{WTPID: 17003, HasAgy: true, Provider: "agy", ConversationID: "18290000-0000-0000-0000-000000000006", Title: "demo-repo", Cwd: repoDir},
		{WTPID: 17004, HasAgy: true, Provider: "agy", ConversationID: "18300000-0000-0000-0000-000000000007", Title: "研发 A", Cwd: repoDir},
		{WTPID: 99999, Title: "pwsh", Alias: "staleShell", Cwd: repoDir}, // bare shell with leftover alias must be ignored
	}
	if !detectCrossSessionReference("研发B现在在干嘛", 36860, tabs) {
		t.Fatalf("expected '研发B' without space to match tab titled '研发 B'")
	}
	if !detectCrossSessionReference("测试 B 刚干完什么", 36860, tabs) {
		t.Fatalf("expected '测试 B' with space to match tab titled '测试B'")
	}
	if !detectCrossSessionReference("看看 UI 设计那边", 36860, tabs) {
		t.Fatalf("expected 'UI 设计' with proper ASCII boundary to match")
	}
	if detectCrossSessionReference("研发 beta 版本发布了吗", 36860, tabs) {
		t.Fatalf("did not expect '研发 beta' to falsely match '研发 B'")
	}
	if detectCrossSessionReference("gui 设计方案看看 git log", 36860, tabs) {
		t.Fatalf("did not expect 'gui 设计' to falsely match 'UI 设计' across left ASCII boundary")
	}
	if detectCrossSessionReference("argo 服务最近提交记录", 36860, tabs) {
		t.Fatalf("did not expect 'argo 服务' to falsely match 'Go 服务' across left ASCII boundary")
	}
	if detectCrossSessionReference("demo-repo 最近 git log", 36860, tabs) {
		t.Fatalf("did not expect focus project name 'demo-repo' to falsely match blank tab titled 'demo-repo'")
	}
	if detectCrossSessionReference("研发 A 最近 git log", 36860, tabs) {
		t.Fatalf("did not expect focus title space-variant '研发 A' to falsely trigger cross-session when focus is '研发A'")
	}
	if detectCrossSessionReference("pwsh 或 staleShell 卡住了吗", 36860, tabs) {
		t.Fatalf("did not expect bare shell title/leftover alias to trigger cross-session reference")
	}

	// System prompt must explicitly forbid assuming unlisted/truncated sessions are inactive.
	prompt := buildVoiceSystemPrompt("brainstorm", 36860, voiceRuntimeIdentity{AssistantName: "小助手"})
	if !strings.Contains(prompt, "other_active_sessions_truncated=true") ||
		!strings.Contains(prompt, "list_active_sessions") ||
		!strings.Contains(prompt, "严禁凭快照未出现就臆断其他会话不活跃或已关闭") {
		t.Fatalf("buildVoiceSystemPrompt missing anti-hallucination guidance for truncated active sessions")
	}
}
