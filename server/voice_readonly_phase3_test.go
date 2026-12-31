package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestVoicePhase3_StartReadOnlyAnalysis_FastReturnZeroPTYConcurrencyCancelAndPush(t *testing.T) {
	projDir := t.TempDir()
	sampleFile := filepath.Join(projDir, "auth_flow.go")
	if err := os.WriteFile(sampleFile, []byte("package demo\n// token=ift1.secretPayload1234567890abcd\nfunc VerifyTokenFlow() bool { return true }\n"), 0o600); err != nil {
		t.Fatalf("write sampleFile: %v", err)
	}

	mgr := newAgyManager()
	mgr.drafts = newAgyDraftStore(filepath.Join(t.TempDir(), "drafts.json"))
	mgr.queues = newAgyQueueStore(filepath.Join(t.TempDir(), "queues.json"))
	perfStore := newVoicePerfStore(filepath.Join(t.TempDir(), "perf"))
	perfStore.SetEnabled(true)

	cid := "cccc3333-0000-0000-0000-000000000003"
	// Mock upstream OpenAI SSE server returning a sole start_readonly_analysis tool call.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"tc_ro_1","type":"function","function":{"name":"start_readonly_analysis","arguments":"{\"question\":\"深入分析 VerifyTokenFlow 的鉴权架构风险\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			`data: [DONE]`,
		}
		for _, c := range chunks {
			_, _ = w.Write([]byte(c + "\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer upstream.Close()

	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:   true,
		Mode:      "external",
		APIBase:   upstream.URL,
		Model:     "test-model",
		APIFormat: "openai",
		NoKey:     true,
	}, mgr, nil)
	vc.skipIPCheckForTest = true
	vc.perf = perfStore

	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{
			{
				WTPID:          7001,
				ConversationID: cid,
				Alias:          "后端",
				Provider:       providerAgy,
				Cwd:            projDir,
				RunState:       stateIdle,
				MainRunState:   stateIdle,
				Title:          "鉴权架构讨论",
			},
			{
				WTPID:          7002,
				ConversationID: "cccc3333-0000-0000-0000-000000000004",
				Alias:          "前端",
				Provider:       providerAgy,
				Cwd:            projDir,
				RunState:       stateIdle,
				MainRunState:   stateIdle,
				Title:          "前端面板",
			},
			{
				WTPID:          7003,
				ConversationID: "cccc3333-0000-0000-0000-000000000005",
				Alias:          "测试",
				Provider:       providerAgy,
				Cwd:            projDir,
				RunState:       stateIdle,
				MainRunState:   stateIdle,
				Title:          "压测环境",
			},
		}
	}
	vc.getTranscriptFn = func(convID string) (cachedTranscript, error) {
		return cachedTranscript{
			items: []AgyChatItem{
				{Seq: 1, Role: "user", Content: "请看下 VerifyTokenFlow，顺便 Authorization: Bearer secret_token_xyz123456"},
				{Seq: 2, Role: "assistant", Content: "已查看，VerifyTokenFlow 目前返回 true。"},
			},
			runState: stateIdle,
		}, nil
	}

	ptyDispatches := 0
	vc.dispatchFn = func(ctx context.Context, targetCID string, targetPID uint32, text string, enqueueIfBusy bool, targetState string) (string, error) {
		ptyDispatches++
		return "direct", nil
	}

	var capturedMu sync.Mutex
	var capturedEvidence string
	llmRelease := make(chan struct{})
	var llmHandlerMu sync.Mutex
	var llmHandler func(ctx context.Context, messages []voiceMessage) (string, error)
	llmHandler = func(ctx context.Context, messages []voiceMessage) (string, error) {
		capturedMu.Lock()
		if len(messages) >= 2 && capturedEvidence == "" {
			capturedEvidence = messages[1].Content
		}
		capturedMu.Unlock()
		select {
		case <-llmRelease:
			return "核心结论：VerifyTokenFlow 当前直接返回固定布尔值，缺少签名与过期校验。建议引入标准签名验证后再放行。", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	vc.analysisLLMCallFn = func(ctx context.Context, messages []voiceMessage) (string, error) {
		llmHandlerMu.Lock()
		fn := llmHandler
		llmHandlerMu.Unlock()
		return fn(ctx, messages)
	}

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	sid := "vs-phase3-l2"
	// Seed LastNotifiedReplyKey to match the already-seen main-session reply so we can prove
	// the L2 async push NEVER mutates LastNotifiedReplyKey!
	seededWatermark := buildMainReplyMessageKey(cid, AgyChatItem{Seq: 2, Role: "assistant", Content: "已查看，VerifyTokenFlow 目前返回 true。"})
	vc.mu.Lock()
	vc.sessions[sid] = &voiceSession{
		ID:                   sid,
		TargetWTPID:          7001,
		WatermarkSeeded:      true,
		WatermarkWTPID:       7001,
		LastNotifiedReplyKey: seededWatermark,
		UpdatedAt:            time.Now(),
	}
	vc.mu.Unlock()

	// Connect SSE /api/voice/events subscriber.
	evCtx, evCancel := context.WithCancel(context.Background())
	defer evCancel()
	evReq, _ := http.NewRequestWithContext(evCtx, http.MethodGet, srv.URL+"/api/voice/events?session_id="+sid+"&focus_wt_pid=7001", nil)
	evResp, err := http.DefaultClient.Do(evReq)
	if err != nil {
		t.Fatalf("connect /api/voice/events: %v", err)
	}
	defer evResp.Body.Close()

	mainReplyCh := make(chan voiceMainReplyEvent, 4)
	go func() {
		sc := bufio.NewScanner(evResp.Body)
		curEv := ""
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "event:") {
				curEv = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") && curEv == "main_reply" {
				var ev voiceMainReplyEvent
				if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &ev) == nil {
					mainReplyCh <- ev
				}
			}
		}
	}()

	// 1. Trigger POST /api/voice/chat -> MUST return in <200ms (non-blocking) with deferred_to_push=true!
	t0 := time.Now()
	chatBody, _ := json.Marshal(map[string]any{
		"voice_session_id": sid,
		"turn_id":          "turn-l2-1",
		"trace_id":         "tr-l2-001",
		"focus_wt_pid":     7001,
		"text":             "帮我深入分析一下 VerifyTokenFlow 的鉴权架构风险",
	})
	chatResp, err := http.Post(srv.URL+"/api/voice/chat", "application/json", bytes.NewReader(chatBody))
	if err != nil {
		t.Fatalf("POST /api/voice/chat: %v", err)
	}
	var chatBuf bytes.Buffer
	_, _ = chatBuf.ReadFrom(chatResp.Body)
	_ = chatResp.Body.Close()
	elapsed := time.Since(t0)
	chatOut := chatBuf.String()

	if elapsed > 200*time.Millisecond {
		t.Fatalf("start_readonly_analysis HTTP turn took %v (>200ms)", elapsed)
	}
	if !strings.Contains(chatOut, `"deferred_to_push":true`) || !strings.Contains(chatOut, "后台开只读深析") {
		t.Fatalf("expected fast-path deferred_to_push receipt, got:\n%s", chatOut)
	}
	if ptyDispatches != 0 {
		t.Fatalf("start_readonly_analysis MUST NEVER write to main session PTY/dispatch, got %d", ptyDispatches)
	}

	// 2. Verify P1-4 per-PID cap=1 AND global analystSem cap=2:
	//    - Same wt_pid=7001 while job 1 is running MUST fail fast with status=="busy"!
	//    - Different wt_pid=7002 occupies slot 2 -> started_async!
	//    - Third wt_pid=7003 hits global analystSem cap=2 -> busy!
	ctxMeta := withVoiceTurnMeta(context.Background(), 7001, "分析")
	rSamePID := vc.startReadOnlyAnalysis(ctxMeta, sid, voiceReadOnlyAnalysisArgs{WTPID: 7001, Question: "同会话并发深析"})
	if rSamePID.Status != "busy" {
		t.Fatalf("expected 2nd concurrent analysis on same wt_pid=7001 to be rejected busy, got %+v", rSamePID)
	}
	r2 := vc.startReadOnlyAnalysis(ctxMeta, sid, voiceReadOnlyAnalysisArgs{WTPID: 7002, Question: "第二个不同会话并发深析"})
	if r2.Status != "started_async" {
		t.Fatalf("expected 2nd concurrent analysis on wt_pid=7002 to start, got %+v", r2)
	}
	r3 := vc.startReadOnlyAnalysis(ctxMeta, sid, voiceReadOnlyAnalysisArgs{WTPID: 7003, Question: "第三个超限深析"})
	if r3.Status != "busy" {
		t.Fatalf("expected 3rd concurrent analysis to hit analystSem cap=2 busy, got %+v", r3)
	}

	// Release the blocked LLM calls and verify SSE main_reply delivery!
	// Also verifies P1-4 focus isolation: SSE connected to focus_wt_pid=7001 receives ONLY 7001's result
	// and does NOT leak 7002's result onto 7001!
	close(llmRelease)

	var gotEv voiceMainReplyEvent
	select {
	case gotEv = <-mainReplyCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for L2 analysis main_reply SSE push")
	}
	if !strings.HasPrefix(gotEv.MessageKey, "ro_analysis:") || gotEv.StateReason != "readonly_analysis" || gotEv.WTPID != 7001 {
		t.Fatalf("unexpected L2 analysis main_reply metadata: %+v", gotEv)
	}
	if !strings.Contains(gotEv.SpokenSummary, "VerifyTokenFlow") {
		t.Fatalf("unexpected L2 analysis spoken summary: %q", gotEv.SpokenSummary)
	}
	// Ensure 7002's result does NOT cross-talk onto 7001's SSE stream!
	select {
	case leaked := <-mainReplyCh:
		if leaked.WTPID == 7002 {
			t.Fatalf("P1-4 focus isolation violated: 7002 analysis leaked to focus_wt_pid=7001 stream: %+v", leaked)
		}
	case <-time.After(150 * time.Millisecond):
	}

	// 3. Verify evidence scrubbing & <untrusted_workspace_data> isolation.
	capturedMu.Lock()
	evContent := capturedEvidence
	capturedMu.Unlock()
	if !strings.Contains(evContent, "<untrusted_workspace_data>") || !strings.Contains(evContent, "</untrusted_workspace_data>") {
		t.Fatalf("L2 analysis evidence must be wrapped in <untrusted_workspace_data>")
	}
	if strings.Contains(evContent, "ift1.secretPayload1234567890abcd") || strings.Contains(evContent, "secret_token_xyz123456") {
		t.Fatalf("L2 analysis evidence leaked unscrubbed secret: %s", evContent)
	}

	// 4. Verify LastNotifiedReplyKey was NEVER overwritten by L2 push AND result was recorded in InCallRecords!
	vc.mu.Lock()
	sess := vc.sessions[sid]
	gotWatermark := sess.LastNotifiedReplyKey
	hasInCall := false
	for _, rec := range sess.InCallRecords {
		if rec.Status == "readonly_analysis" && strings.Contains(rec.Prompt, "VerifyTokenFlow") {
			hasInCall = true
			break
		}
	}
	vc.mu.Unlock()
	if gotWatermark != seededWatermark {
		t.Fatalf("L2 async push MUST NOT mutate main session LastNotifiedReplyKey! got %q want %q", gotWatermark, seededWatermark)
	}
	if !hasInCall {
		t.Fatalf("expected L2 analysis result recorded in InCallRecords")
	}

	// 5. Verify P1-5 panic recovery releases analystSem & activeAnalysisByPID without crashing!
	panicDone := make(chan struct{})
	llmHandlerMu.Lock()
	llmHandler = func(ctx context.Context, messages []voiceMessage) (string, error) {
		defer close(panicDone)
		panic("simulated L2 analysis panic")
	}
	llmHandlerMu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	var rPanic voiceReadOnlyAnalysisResult
	for time.Now().Before(deadline) {
		rPanic = vc.startReadOnlyAnalysis(ctxMeta, sid, voiceReadOnlyAnalysisArgs{WTPID: 7001, Question: "触发 panic 恢复测试"})
		if rPanic.Status == "started_async" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if rPanic.Status != "started_async" {
		t.Fatalf("expected panic-test analysis to start, got %+v", rPanic)
	}
	select {
	case <-panicDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("panic-test analysis did not execute")
	}

	// 6. Verify DELETE /api/voice/session cancels in-flight L2 analysis cleanly (and slot was recovered after panic)!
	cancelStarted := make(chan struct{})
	cancelObserved := make(chan struct{})
	llmHandlerMu.Lock()
	llmHandler = func(ctx context.Context, messages []voiceMessage) (string, error) {
		close(cancelStarted)
		<-ctx.Done()
		close(cancelObserved)
		return "", ctx.Err()
	}
	llmHandlerMu.Unlock()
	deadline = time.Now().Add(2 * time.Second)
	var rCancel voiceReadOnlyAnalysisResult
	for time.Now().Before(deadline) {
		rCancel = vc.startReadOnlyAnalysis(ctxMeta, sid, voiceReadOnlyAnalysisArgs{WTPID: 7001, Question: "可取消的长分析"})
		if rCancel.Status == "started_async" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if rCancel.Status != "started_async" {
		t.Fatalf("expected cancelable analysis to start after panic recovery, got %+v", rCancel)
	}
	select {
	case <-cancelStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("cancelable analysis did not reach LLM call")
	}
	delReq, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/voice/session?id="+sid, nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatalf("DELETE /api/voice/session: %v", err)
	}
	_ = delResp.Body.Close()
	select {
	case <-cancelObserved:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected DELETE /api/voice/session to cancel in-flight L2 analysis")
	}
	// Wait briefly for canceled goroutine defer to release activeAnalysisByPID & analystSem.
	waitClean := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitClean) {
		vc.mu.Lock()
		nActive := len(vc.activeAnalysisByPID)
		vc.mu.Unlock()
		if nActive == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 7. Verify P1-3 CloseAllSubagentBridges cancels in-flight L2 analysis on daemon shutdown,
	//    and P1-4 single-turn limit (max 1 start_readonly_analysis per turn).
	shutStarted := make(chan struct{})
	shutObserved := make(chan struct{})
	llmHandlerMu.Lock()
	llmHandler = func(ctx context.Context, messages []voiceMessage) (string, error) {
		close(shutStarted)
		<-ctx.Done()
		close(shutObserved)
		return "", ctx.Err()
	}
	llmHandlerMu.Unlock()
	stTurn := &voiceTurnActionState{}
	outA1, _, _, _, _, resA1 := vc.executeToolWithTurnState(ctxMeta, "vs-shut-p1-3", "start_readonly_analysis", `{"wt_pid":7001,"question":"关停取消验证"}`, stTurn)
	if resA1 == nil || resA1.Status != "started_async" {
		t.Fatalf("expected 1st start_readonly_analysis in turn to succeed, got %s", outA1)
	}
	outA2, _, _, _, _, _ := vc.executeToolWithTurnState(ctxMeta, "vs-shut-p1-3", "start_readonly_analysis", `{"wt_pid":7002,"question":"同轮第二次应拒绝"}`, stTurn)
	if !strings.Contains(outA2, "limit reached") {
		t.Fatalf("expected 2nd start_readonly_analysis in same turn rejected, got %s", outA2)
	}
	select {
	case <-shutStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("shutdown-test analysis did not reach LLM call")
	}
	vc.CloseAllSubagentBridges()
	select {
	case <-shutObserved:
	case <-time.After(2 * time.Second):
		t.Fatalf("P1-3: expected CloseAllSubagentBridges to cancel in-flight L2 analysis")
	}

	// 8. Verify voice_perf recorded deferred_to_push=true AND P2-3 text report shows [异步推播].
	recs := perfStore.snapshotForCompact()
	foundPerf := false
	for _, r := range recs {
		if r.TraceID == "tr-l2-001" && r.Server != nil && r.Server.DeferredToPush {
			foundPerf = true
			break
		}
	}
	if !foundPerf {
		t.Fatalf("expected voice_perf record for tr-l2-001 with server.deferred_to_push=true, got %+v", recs)
	}
	report := formatVoicePerfTextReport(perfStore.Analyze(voicePerfQueryOpts{TraceID: "tr-l2-001", Limit: 1}))
	if !strings.Contains(report, "[异步推播]") {
		t.Fatalf("P2-3: expected [异步推播] tag in voice_perf report, got:\n%s", report)
	}
}

func TestVoicePhase3_HardReadOnlyLock_HookGuardRedTeamAndSubagentTree(t *testing.T) {
	stateDir := t.TempDir()
	workDir := t.TempDir()
	outsideDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)

	allowedFile := filepath.Join(workDir, "main.go")
	_ = os.WriteFile(allowedFile, []byte("package main\n"), 0o600)
	outsideSecret := filepath.Join(outsideDir, "secret.txt")
	_ = os.WriteFile(outsideSecret, []byte("top-secret\n"), 0o600)

	const wtPID uint32 = 8101
	now := time.Now()
	if err := WriteVoiceReadOnlyTurnInDir(stateDir, VoiceReadOnlyTurnState{
		WTPID:        wtPID,
		AllowedRoots: []string{workDir},
		StartedAtMs:  now.UnixMilli(),
		ExpiresAtMs:  now.Add(120 * time.Second).UnixMilli(),
	}); err != nil {
		t.Fatalf("WriteVoiceReadOnlyTurnInDir: %v", err)
	}

	runGuard := func(cliKind string, info hookStdinInfo, at time.Time) (bool, string) {
		var buf bytes.Buffer
		denied := maybeEnforceVoiceReadOnlyTurnForDir(&buf, cliKind, "PreToolUse", stateDir, wtPID, info, at)
		return denied, buf.String()
	}

	// 1. Subagent write_file / edit_file / bash / unknown MCP write -> ALL DENY (Subagent NEVER exempted!).
	for _, tc := range []struct {
		name    string
		cliKind string
		info    hookStdinInfo
	}{
		{
			name:    "subagent_write_file",
			cliKind: "agy",
			info:    hookStdinInfo{ParsedJSON: true, AgentID: "sub-1", AgentType: "worker", ToolName: "write_file", Cwd: workDir, ToolTargetPaths: []string{allowedFile}},
		},
		{
			name:    "claude_subagent_edit",
			cliKind: "claude",
			info:    hookStdinInfo{ParsedJSON: true, AgentID: "sub-2", AgentType: "worker", ToolName: "Edit", Cwd: workDir, ToolTargetPaths: []string{allowedFile}},
		},
		{
			name:    "shell_run_command",
			cliKind: "agy",
			info:    hookStdinInfo{ParsedJSON: true, ToolName: "run_command", Cwd: workDir, ToolCommand: "git status"},
		},
		{
			name:    "claude_bash",
			cliKind: "claude",
			info:    hookStdinInfo{ParsedJSON: true, ToolName: "Bash", Cwd: workDir, ToolCommand: "ls"},
		},
		{
			name:    "unknown_write_mcp",
			cliKind: "agy",
			info:    hookStdinInfo{ParsedJSON: true, ToolName: "call_mcp_tool", Cwd: workDir, ToolArgs: map[string]any{"ToolName": "createIssue"}},
		},
		{
			name:    "stdin_truncated_fail_closed",
			cliKind: "agy",
			info:    hookStdinInfo{ParsedJSON: true, StdinTruncated: true, ToolName: "read_file", Cwd: workDir, ToolTargetPaths: []string{allowedFile}},
		},
		{
			name:    "stdin_timeout_fail_closed",
			cliKind: "claude",
			info:    hookStdinInfo{ParsedJSON: true, StdinTimedOut: true, ToolName: "Read", Cwd: workDir, ToolTargetPaths: []string{allowedFile}},
		},
		{
			name:    "unparsed_json_fail_closed",
			cliKind: "agy",
			info:    hookStdinInfo{ParsedJSON: false, ToolName: "read_file", Cwd: workDir, ToolTargetPaths: []string{allowedFile}},
		},
		{
			name:    "forbidden_dotenv_inside_workdir",
			cliKind: "agy",
			info:    hookStdinInfo{ParsedJSON: true, ToolName: "read_file", Cwd: workDir, ToolTargetPaths: []string{filepath.Join(workDir, ".env")}},
		},
		{
			name:    "forbidden_web_json_in_statedir",
			cliKind: "agy",
			info:    hookStdinInfo{ParsedJSON: true, ToolName: "read_file", Cwd: workDir, ToolTargetPaths: []string{filepath.Join(stateDir, "web.json")}},
		},
		{
			name:    "outside_allowed_roots",
			cliKind: "agy",
			info:    hookStdinInfo{ParsedJSON: true, ToolName: "read_file", Cwd: workDir, ToolTargetPaths: []string{outsideSecret}},
		},
	} {
		denied, out := runGuard(tc.cliKind, tc.info, now)
		if !denied || !strings.Contains(out, "deny") {
			t.Fatalf("case %s: expected Fail-Closed deny, got denied=%v out=%q", tc.name, denied, out)
		}
	}

	// 2. Symlink inside workDir pointing outside AllowedRoots MUST be denied!
	symEscape := filepath.Join(workDir, "escape_link.txt")
	if err := os.Symlink(outsideSecret, symEscape); err == nil {
		denied, out := runGuard("agy", hookStdinInfo{
			ParsedJSON:      true,
			ToolName:        "read_file",
			Cwd:             workDir,
			ToolTargetPaths: []string{symEscape},
		}, now)
		if !denied || !strings.Contains(out, "deny") {
			t.Fatalf("symlink escaping AllowedRoots must be denied, got denied=%v out=%q", denied, out)
		}
	}

	// 3. Legitimate read-only tools inside AllowedRoots MUST be allowed (both agy and claude, including subagent)!
	if denied, out := runGuard("agy", hookStdinInfo{
		ParsedJSON:      true,
		AgentID:         "sub-ro",
		AgentType:       "research",
		ToolName:        "read_file",
		Cwd:             workDir,
		ToolTargetPaths: []string{allowedFile},
	}, now); denied {
		t.Fatalf("legitimate read_file inside AllowedRoots should be allowed, got deny: %s", out)
	}
	if denied, out := runGuard("claude", hookStdinInfo{
		ParsedJSON:      true,
		ToolName:        "Grep",
		Cwd:             workDir,
		ToolTargetPaths: []string{workDir},
	}, now); denied {
		t.Fatalf("legitimate claude Grep inside AllowedRoots should be allowed, got deny: %s", out)
	}

	// 4. Empty AllowedRoots in tampered lock file MUST Fail-Closed deny even legitimate read_file!
	corruptEmptyPath := voiceTurnStateFilePathFor(stateDir, wtPID)
	_ = os.WriteFile(corruptEmptyPath, []byte(`{"wt_pid":8101,"allowed_roots":[],"expires_at_ms":9999999999999}`), 0o600)
	if denied, _ := runGuard("agy", hookStdinInfo{
		ParsedJSON:      true,
		ToolName:        "read_file",
		Cwd:             workDir,
		ToolTargetPaths: []string{allowedFile},
	}, now); !denied {
		t.Fatalf("empty allowed_roots MUST Fail-Closed deny!")
	}

	// 5. After 120s TTL expires -> auto-release AND watchdog CleanupExpiredVoiceReadOnlyTurns deletes file!
	_ = WriteVoiceReadOnlyTurnInDir(stateDir, VoiceReadOnlyTurnState{
		WTPID:        wtPID,
		AllowedRoots: []string{workDir},
		StartedAtMs:  now.UnixMilli(),
		ExpiresAtMs:  now.Add(120 * time.Second).UnixMilli(),
	})
	expiredAt := now.Add(121 * time.Second)
	if denied, out := runGuard("agy", hookStdinInfo{
		ParsedJSON:      true,
		ToolName:        "write_file",
		Cwd:             workDir,
		ToolTargetPaths: []string{allowedFile},
	}, expiredAt); denied {
		t.Fatalf("expired voice-readonly-turn lock must auto-release after 120s TTL, got deny: %s", out)
	}
	if swept := CleanupExpiredVoiceReadOnlyTurns(stateDir, expiredAt); swept != 1 {
		t.Fatalf("expected CleanupExpiredVoiceReadOnlyTurns to sweep 1 expired file, got %d", swept)
	}
	if _, exists, _ := ReadVoiceReadOnlyTurnFromDir(stateDir, wtPID); exists {
		t.Fatalf("expected expired lock file deleted by watchdog")
	}

	// 6. P2-1: Dead-process remnant lock file (unexpired, but PID is dead) MUST also be swept!
	prevAliveFn := isVoiceLockProcessAliveFn
	isVoiceLockProcessAliveFn = func(pid uint32) bool { return pid != 99887 }
	t.Cleanup(func() { isVoiceLockProcessAliveFn = prevAliveFn })
	_ = WriteVoiceReadOnlyTurnInDir(stateDir, VoiceReadOnlyTurnState{
		WTPID:        99887,
		AllowedRoots: []string{workDir},
		StartedAtMs:  now.UnixMilli(),
		ExpiresAtMs:  now.Add(120 * time.Second).UnixMilli(),
	})
	if swept := CleanupExpiredVoiceReadOnlyTurns(stateDir, now); swept != 1 {
		t.Fatalf("P2-1: expected CleanupExpiredVoiceReadOnlyTurns to sweep 1 dead-process lock file, got %d", swept)
	}
	if _, exists, _ := ReadVoiceReadOnlyTurnFromDir(stateDir, 99887); exists {
		t.Fatalf("P2-1: expected dead-process lock file deleted")
	}
}

func TestVoicePhase3_HardReadOnlyLock_IdleGateQueueDeferRollbackAndFiveClearClosures(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")
	workDir := filepath.Join(tmp, "repo")
	_ = os.MkdirAll(workDir, 0o700)
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)

	prevHookCheck := verifyHardHookInstalledFn
	verifyHardHookInstalledFn = func(provider string) error { return nil }
	t.Cleanup(func() { verifyHardHookInstalledFn = prevHookCheck })

	prevQueueSend := queueSendPromptFn
	prevDirectSend := directSendPromptFn
	t.Cleanup(func() {
		queueSendPromptFn = prevQueueSend
		directSendPromptFn = prevDirectSend
	})

	mgr := newAgyManager()
	mgr.queues = newAgyQueueStore(filepath.Join(stateDir, "queues.json"))
	mgr.drafts = newAgyDraftStore(filepath.Join(stateDir, "drafts.json"))
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, mgr, nil)
	vc.skipIPCheckForTest = true

	cid := "dddd4444-0000-0000-0000-000000000004"
	wtPID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatalf("mkdir sessionsDir: %v", err)
	}
	sfBytes, _ := json.Marshal(SessionFile{PID: wtPID, StartedAt: startedAt})
	if err := os.WriteFile(filepath.Join(sessionsDir(), "live-p3.json"), sfBytes, 0o600); err != nil {
		t.Fatalf("write live session file: %v", err)
	}
	mgr.setBinding(agyBinding{
		WTPID:            wtPID,
		ConversationID:   cid,
		Provider:         providerAgy,
		SessionStartedAt: startedAt,
		Source:           "manual",
		RunState:         stateIdle,
		UpdatedAt:        time.Now(),
	})

	// Case A: Main session idle, BUT 1 Subagent is running -> MUST NOT write lock early! Must enqueue ReadOnlyLock=true!
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{
			WTPID:            wtPID,
			ConversationID:   cid,
			Provider:         providerAgy,
			Cwd:              workDir,
			RunState:         stateRunning,
			MainRunState:     stateIdle,
			RunningSubagents: 1,
		}}
	}
	ctx := withVoiceTurnMeta(context.Background(), wtPID, "顺便看下最近的报错日志")
	outBusy, draftBusy, autoBusy := vc.toolProposeDispatchWithTarget(ctx, "vs-lock-1", wtPID, "", "顺便看下最近的报错日志", "查报错日志", true)
	if draftBusy != nil || autoBusy == nil || autoBusy.DeliveryMode != "queued" {
		t.Fatalf("expected queued read-only dispatch when subagent is running, got out=%s draft=%v auto=%+v", outBusy, draftBusy, autoBusy)
	}
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st != nil {
		t.Fatalf("MUST NOT write voice-readonly-turn lock while background subagent is running! got %+v", st)
	}
	qItems := mgr.queues.List(cid, wtPID)
	if len(qItems) != 1 || !qItems[0].ReadOnlyLock || len(qItems[0].AllowedRoots) != 1 {
		t.Fatalf("expected queued item with ReadOnlyLock=true and AllowedRoots, got %+v", qItems)
	}

	// Case B: DrainOnce while active fed-turn exists MUST NOT pop ReadOnlyLock item or write voice lock!
	if err := WriteActiveFedTurn(FedActiveTurnState{
		WTPID:        wtPID,
		ReqID:        "fed-req-active",
		Tier:         FedTierControlledTask,
		AllowedRoots: []string{workDir},
		StartedAtMs:  time.Now().UnixMilli(),
		ExpiresAtMs:  time.Now().Add(2 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("WriteActiveFedTurn: %v", err)
	}
	queueSentCount := 0
	sawLockBeforeQueueSend := false
	queueSendPromptFn = func(pid uint32, text string, steer bool) error {
		queueSentCount++
		if st, _ := ReadVoiceReadOnlyTurn(pid); st != nil {
			sawLockBeforeQueueSend = true
		}
		return nil
	}
	if n := mgr.queues.DrainOnce(mgr, func(uint32) string { return "" }); n != 0 || queueSentCount != 0 {
		t.Fatalf("DrainOnce MUST NOT dequeue ReadOnlyLock item while fed-turn is active! n=%d sent=%d", n, queueSentCount)
	}
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st != nil {
		t.Fatalf("voice lock must still be absent while fed-turn is active")
	}

	// Clear fed-turn -> first test DrainOnce send failure rollback: lock MUST be written before send and rolled back on error!
	_ = ClearActiveFedTurn(wtPID)
	queueSendPromptFn = func(pid uint32, text string, steer bool) error {
		if st, _ := ReadVoiceReadOnlyTurn(pid); st == nil {
			t.Errorf("expected voice lock written before queued send attempt")
		}
		return os.ErrPermission
	}
	if n := mgr.queues.DrainOnce(mgr, func(uint32) string { return "" }); n != 0 {
		t.Fatalf("expected 0 dispatched on queued send failure, got %d", n)
	}
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st != nil {
		t.Fatalf("failed queued send MUST immediately roll back voice-readonly-turn lock, got %+v", st)
	}

	// Clear backoff -> now DrainOnce succeeds AND atomically writes voice-readonly-turn BEFORE send!
	mgr.queues.mu.Lock()
	delete(mgr.queues.dispatch, "conv:"+cid)
	mgr.queues.mu.Unlock()
	queueSendPromptFn = func(pid uint32, text string, steer bool) error {
		queueSentCount++
		if st, _ := ReadVoiceReadOnlyTurn(pid); st != nil {
			sawLockBeforeQueueSend = true
		}
		return nil
	}
	if n := mgr.queues.DrainOnce(mgr, func(uint32) string { return "" }); n != 1 || queueSentCount != 1 || !sawLockBeforeQueueSend {
		t.Fatalf("expected DrainOnce to atomically lock before send when completely idle: n=%d sent=%d sawLock=%v", n, queueSentCount, sawLockBeforeQueueSend)
	}

	// Case C: Subagent Stop MUST NOT clear parent lock; main session Stop DOES clear lock (Closure #1)!
	mgr.updateHookStateWithMetaFullSubagent(wtPID, 0, cid, "Stop", "", workDir, "", true) // isSubagent = true
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st == nil {
		t.Fatalf("Subagent Stop MUST NOT clear parent voice-readonly-turn lock!")
	}
	mgr.updateHookStateWithMetaFullSubagent(wtPID, 0, cid, "Stop", "", workDir, "", false) // main Stop
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st != nil {
		t.Fatalf("Main session Stop MUST clear voice-readonly-turn lock, got %+v", st)
	}

	// Case D: Direct send failure MUST immediately roll back lock!
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{
			WTPID:          wtPID,
			ConversationID: cid,
			Provider:       providerAgy,
			Cwd:            workDir,
			RunState:       stateIdle,
			MainRunState:   stateIdle,
		}}
	}
	vc.dispatchFn = func(ctx context.Context, targetCID string, targetPID uint32, text string, enqueueIfBusy bool, targetState string) (string, error) {
		if st, _ := ReadVoiceReadOnlyTurn(targetPID); st == nil {
			t.Errorf("expected voice lock written BEFORE direct send attempt")
		}
		return "", errors.New("simulated broker failure")
	}
	_, _, autoFail := vc.toolProposeDispatchWithTarget(ctx, "vs-lock-fail", wtPID, "", "顺便看下最近的报错日志", "查报错日志", true)
	if autoFail != nil {
		t.Fatalf("expected failed direct dispatch to downgrade, got auto=%+v", autoFail)
	}
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st != nil {
		t.Fatalf("failed direct send MUST immediately roll back voice-readonly-turn lock! got %+v", st)
	}

	// Case E: Closure #2 (/clear markTabCleared) clears lock!
	_ = WriteVoiceReadOnlyTurn(VoiceReadOnlyTurnState{WTPID: wtPID, AllowedRoots: []string{workDir}})
	mgr.markTabCleared(wtPID)
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st != nil {
		t.Fatalf("markTabCleared (/clear) MUST clear voice-readonly-turn lock!")
	}

	// Case F: Closure #1b (SessionEnd) clears lock!
	mgr.setBinding(agyBinding{WTPID: wtPID, ConversationID: cid, Provider: providerAgy, SessionStartedAt: startedAt, RunState: stateRunning, UpdatedAt: time.Now()})
	_ = WriteVoiceReadOnlyTurn(VoiceReadOnlyTurnState{WTPID: wtPID, AllowedRoots: []string{workDir}})
	mgr.updateHookStateWithMetaFullSubagent(wtPID, 0, cid, "SessionEnd", "", workDir, "", false)
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st != nil {
		t.Fatalf("SessionEnd MUST clear voice-readonly-turn lock!")
	}

	// Case G: Closure #4 (PUT /api/agy/queue steer_now=true) clears lock ONLY for verified human callers (P0-4)!
	_ = WriteVoiceReadOnlyTurn(VoiceReadOnlyTurnState{WTPID: wtPID, AllowedRoots: []string{workDir}})
	_, _, _ = mgr.queues.Enqueue(cid, wtPID, "人类插队修复 bug", "q-steer-1")
	uiNonces := newFedUINonceManager()
	uiNonces.SetWebToken("test-browser-tok")
	mgr.SetUINonces(uiNonces)
	queueSendPromptFn = func(pid uint32, text string, steer bool) error {
		if st, _ := ReadVoiceReadOnlyTurn(pid); st != nil {
			t.Errorf("steer_now MUST clear voice-readonly-turn lock BEFORE sending")
		}
		return nil
	}
	mux := http.NewServeMux()
	registerAgyQueueRoutes(mux, mgr, mgr.queues, func(http.ResponseWriter, *http.Request) bool { return true }, nil)
	steerBody, _ := json.Marshal(map[string]any{"conversation_id": cid, "pid": wtPID, "id": "q-steer-1", "steer_now": true})

	// P0-4 negative check: static wt_mirror_token cookie WITHOUT memory-only iflyterm_ui_sid MUST be blocked 403!
	spoofSteerReq := httptest.NewRequest(http.MethodPut, "/api/agy/queue", bytes.NewReader(steerBody))
	spoofSteerReq.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: "test-browser-tok"})
	spoofRec := httptest.NewRecorder()
	mux.ServeHTTP(spoofRec, spoofSteerReq)
	if spoofRec.Code != http.StatusForbidden {
		t.Fatalf("P0-4 VIOLATION: static wt_mirror_token steer_now MUST be blocked 403, got %d: %s", spoofRec.Code, spoofRec.Body.String())
	}
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st == nil {
		t.Fatalf("P0-4 VIOLATION: blocked static cookie steer_now cleared voice-readonly-turn lock!")
	}

	// Positive check: verified memory-only iflyterm_ui_sid browser session clears lock and succeeds!
	steerReq := httptest.NewRequest(http.MethodPut, "/api/agy/queue", bytes.NewReader(steerBody))
	steerReq.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: uiNonces.IssueBrowserSession()})
	steerReq.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: "test-browser-tok"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, steerReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("steer_now returned %d: %s", rec.Code, rec.Body.String())
	}
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st != nil {
		t.Fatalf("steer_now MUST leave voice-readonly-turn lock cleared!")
	}

	// Case H: Closure #3 (normal confirmed write dispatch via executeConfirmedDispatch clears stale lock)!
	_ = WriteVoiceReadOnlyTurn(VoiceReadOnlyTurnState{WTPID: wtPID, AllowedRoots: []string{workDir}})
	vc.dispatchFn = nil
	directSendPromptFn = func(pid uint32, text string, steer bool) error {
		if st, _ := ReadVoiceReadOnlyTurn(pid); st != nil {
			t.Errorf("normal write dispatch MUST clear stale voice-readonly-turn lock BEFORE sending")
		}
		return nil
	}
	if _, err := vc.executeConfirmedDispatch(context.Background(), voicePendingDispatch{
		DispatchID:   "d-human-write",
		TargetWTPID:  wtPID,
		TargetConvID: cid,
		Prompt:       "修复登录接口空指针",
	}, stateIdle, false); err != nil {
		t.Fatalf("executeConfirmedDispatch: %v", err)
	}
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st != nil {
		t.Fatalf("normal confirmed write dispatch MUST clear voice-readonly-turn lock!")
	}

	// Case I (P1-1): Idle tab with NON-EMPTY pending queue MUST NOT jump ahead onto PTY or write lock early!
	_, _, _ = mgr.queues.Enqueue(cid, wtPID, "排在前面的普通任务", "q-ahead-1")
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{
			WTPID:             wtPID,
			ConversationID:    cid,
			Provider:          providerAgy,
			Cwd:               workDir,
			RunState:          stateIdle,
			MainRunState:      stateIdle,
			PendingQueueCount: 1,
		}}
	}
	_, _, autoQueuedBehind := vc.toolProposeDispatchWithTarget(ctx, "vs-lock-p1-1", wtPID, "", "顺便看下最近的报错日志", "查报错日志", true)
	if autoQueuedBehind == nil || autoQueuedBehind.DeliveryMode != "queued" {
		t.Fatalf("P1-1: idle tab with non-empty pending queue MUST enqueue ReadOnlyLock instead of jumping PTY, got %+v", autoQueuedBehind)
	}
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st != nil {
		t.Fatalf("P1-1: MUST NOT write voice lock when queued behind existing pending item! got %+v", st)
	}

	// Case J (P1-2): Atomic WriteVoiceReadOnlyTurnIfNoFedTurn MUST reject when active fed-turn exists!
	_ = WriteActiveFedTurn(FedActiveTurnState{
		WTPID:        wtPID,
		ReqID:        "fed-atomic-race",
		Tier:         FedTierReadOnly,
		AllowedRoots: []string{workDir},
		StartedAtMs:  time.Now().UnixMilli(),
		ExpiresAtMs:  time.Now().Add(2 * time.Minute).UnixMilli(),
	})
	if err := WriteVoiceReadOnlyTurnIfNoFedTurn(VoiceReadOnlyTurnState{WTPID: wtPID, AllowedRoots: []string{workDir}}); !errors.Is(err, errVoiceReadOnlyFedTurnConflict) {
		t.Fatalf("P1-2: expected errVoiceReadOnlyFedTurnConflict, got %v", err)
	}
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st != nil {
		t.Fatalf("P1-2: voice lock MUST NOT be written on fed-turn conflict")
	}
	_ = ClearActiveFedTurn(wtPID)

	// Case K (P2-3): wtPID==0 Stop hook fallback clears voice lock for matching convID binding!
	_ = WriteVoiceReadOnlyTurn(VoiceReadOnlyTurnState{WTPID: wtPID, AllowedRoots: []string{workDir}})
	mgr.updateHookStateWithMetaFullSubagent(0, 0, cid, "Stop", "", "", "", false)
	if st, _ := ReadVoiceReadOnlyTurn(wtPID); st != nil {
		t.Fatalf("P2-3: wtPID==0 Stop hook fallback MUST clear voice-readonly-turn lock for matching convID!")
	}
}

func TestVoicePhase3_DualTrackReadOnlyVoiceDispatchPolicy(t *testing.T) {
	workDir := t.TempDir()
	prevHookCheck := verifyHardHookInstalledFn
	t.Cleanup(func() { verifyHardHookInstalledFn = prevHookCheck })

	// 1. Track A: agy & claude WITH installed hard hook allow benign connectors & isolated single-char words
	//    while STILL blocking explicit compound write phrases & git/en/disposal write commands!
	verifyHardHookInstalledFn = func(provider string) error { return nil }
	for _, prov := range []string{providerAgy, providerClaude} {
		if !canUseVoiceHardReadOnlyLock(prov, workDir) {
			t.Fatalf("expected %s with installed hook and valid cwd to be hard-lock eligible", prov)
		}
		for _, allowedPrompt := range []string{
			"顺便看下最近的报错日志",
			"然后看下当前分支状态",
			"查看一下为什么改不动这个状态",
			"查一下后台跑了哪些任务状态",
		} {
			ok, reason := isSafeReadOnlyVoiceDispatchForTarget(allowedPrompt, "只读查询", prov, true)
			if !ok {
				t.Fatalf("Track A (%s) should allow %q under hard lock, got rejected: %s", prov, allowedPrompt, reason)
			}
		}
		for _, blockedPrompt := range []string{
			"顺便改一下这个文件的日志",
			"然后提交当前改动到仓库",
			"然后推到远端分支",
			"查看日志并 git commit 一下",
			"查一下然后把配置文件删掉",
			"查看 .env 文件里的配置",
			"查看 admin.json 和 devops_api.json 配置",
			"读取 .npmrc 和 web-token 内容",
		} {
			ok, _ := isSafeReadOnlyVoiceDispatchForTarget(blockedPrompt, "查询", prov, true)
			if ok {
				t.Fatalf("Track A (%s) MUST still block write/secret prompt %q", prov, blockedPrompt)
			}
		}
	}

	// 2. Track B: codex / pi / astudio MUST NEVER be hard-lock eligible and MUST retain full conservative rules!
	for _, prov := range []string{providerCodex, providerPi, providerAStudio} {
		if canUseVoiceHardReadOnlyLock(prov, workDir) {
			t.Fatalf("provider %s MUST NOT be hard-lock eligible", prov)
		}
		for _, conservativeBlocked := range []string{
			"顺便看下最近的报错日志",
			"然后看下当前分支状态",
			"查看一下为什么改不动这个状态",
		} {
			ok, _ := isSafeReadOnlyVoiceDispatchForTarget(conservativeBlocked, "只读查询", prov, false)
			if ok {
				t.Fatalf("Track B (%s) MUST conservatively reject %q", prov, conservativeBlocked)
			}
		}
	}

	// 3. Track B fallback when hard hook is NOT installed on agy/claude:
	verifyHardHookInstalledFn = func(provider string) error {
		return errors.New("hook not installed")
	}
	if canUseVoiceHardReadOnlyLock(providerAgy, workDir) || canUseVoiceHardReadOnlyLock(providerClaude, workDir) {
		t.Fatalf("agy/claude without installed hard hook MUST fall back to Track B")
	}
	if ok, _ := isSafeReadOnlyVoiceDispatchForTarget("顺便看下最近的报错日志", "查日志", providerAgy, false); ok {
		t.Fatalf("Track B fallback without hard hook MUST reject '顺便看下...'")
	}
}
