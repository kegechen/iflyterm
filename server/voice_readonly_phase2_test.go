package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestVoicePhase2_SaveToInputDraftGuardsAndExactTarget(t *testing.T) {
	mgr := newAgyManager()
	mgr.drafts = newAgyDraftStore(filepath.Join(t.TempDir(), "drafts.json"))
	mgr.queues = newAgyQueueStore(filepath.Join(t.TempDir(), "queues.json"))
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, mgr, nil)
	vc.skipIPCheckForTest = true

	var dispatchCalled atomic.Int32
	vc.dispatchFn = func(ctx context.Context, targetCID string, targetPID uint32, text string, enqueueIfBusy bool, targetState string) (string, error) {
		dispatchCalled.Add(1)
		return "direct", nil
	}

	cidA := "aaaa1111-0000-0000-0000-000000000001"
	cidB := "bbbb2222-0000-0000-0000-000000000002"
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{
			{WTPID: 1001, ConversationID: cidA, Alias: "老A", Title: "服务端架构讨论", Cwd: filepath.Join(t.TempDir(), "repo-alpha"), RunState: stateIdle},
			{WTPID: 1002, ConversationID: cidB, Alias: "小助手", Title: "WebUI 样式优化", Cwd: filepath.Join(t.TempDir(), "repo-beta"), RunState: stateIdle},
		}
	}

	// Pre-seed existing draft on 1001 to verify failed guards never mutate or clear it.
	_, _, _ = mgr.drafts.Set(cidA, 1001, "原有需求草稿")

	baseCtx := withVoiceTurnMeta(context.Background(), 1001, "帮我把这段记进草稿箱")

	// 1. Empty / whitespace-only rejected (must not clear existing draft).
	for _, bad := range []string{"", "   \n\t  "} {
		res := vc.executeSaveToInputDraft(baseCtx, "vs-p2-guard", voiceSaveToInputDraftArgs{Text: bad})
		if res.Status != "error" {
			t.Fatalf("expected empty text %q to be rejected, got %+v", bad, res)
		}
	}
	if got := mgr.drafts.GetReadOnly(cidA, 1001).Text; got != "原有需求草稿" {
		t.Fatalf("existing draft modified on empty text rejection: %q", got)
	}

	// 2. /clear, /reset, /new rejected (including mixed-case, leading whitespace, multiline).
	for _, resetTxt := range []string{"/clear", "  /CLEAR  ", "/reset all", "/New", "第一行\n  /clear\n第三行"} {
		res := vc.executeSaveToInputDraft(baseCtx, "vs-p2-guard", voiceSaveToInputDraftArgs{Text: resetTxt})
		if res.Status != "error" {
			t.Fatalf("expected reset command %q to be rejected, got %+v", resetTxt, res)
		}
	}

	// 3. > 4KB rejected.
	oversize := strings.Repeat("a", voiceSaveDraftMaxBytes+1)
	resOver := vc.executeSaveToInputDraft(baseCtx, "vs-p2-guard", voiceSaveToInputDraftArgs{Text: oversize})
	if resOver.Status != "error" {
		t.Fatalf("expected >4KB draft to be rejected, got %+v", resOver)
	}

	// 4. Fuzzy title / project directory substring matching MUST be rejected!
	for _, fuzzy := range []string{"样式优化", "WebUI", "repo-beta", "服务端架构"} {
		res := vc.executeSaveToInputDraft(baseCtx, "vs-p2-guard", voiceSaveToInputDraftArgs{
			TargetSession: fuzzy,
			Text:          "模糊目标测试",
		})
		if res.Status != "error" {
			t.Fatalf("expected fuzzy target %q to be rejected for save_to_input_draft, got %+v", fuzzy, res)
		}
	}

	// 5. Non-live / dead session wt_pid MUST be rejected!
	resDead := vc.executeSaveToInputDraft(baseCtx, "vs-p2-guard", voiceSaveToInputDraftArgs{
		WTPID: 99999,
		Text:  "已关闭会话测试",
	})
	if resDead.Status != "error" {
		t.Fatalf("expected non-live wt_pid to be rejected, got %+v", resDead)
	}

	// 6. Exact alias ("小助手") & exact short code ("#bbbb") succeed without touching PTY, and record InCallRecords.
	resExact := vc.executeSaveToInputDraft(baseCtx, "vs-p2-guard", voiceSaveToInputDraftArgs{
		TargetSession: "小助手",
		Text:          "1. 补充暗黑主题对比度\n2. 补齐移动端适配",
	})
	if resExact.Status != "draft_saved" || resExact.TargetWTPID != 1002 {
		t.Fatalf("expected exact alias save to succeed on 1002, got %+v", resExact)
	}
	if got := mgr.drafts.GetReadOnly(cidB, 1002).Text; !strings.Contains(got, "补充暗黑主题对比度") {
		t.Fatalf("expected draft stored in agyDraftStore for 1002, got %q", got)
	}
	if dispatchCalled.Load() != 0 {
		t.Fatalf("save_to_input_draft must NEVER touch PTY dispatch, got %d calls", dispatchCalled.Load())
	}

	// Verify InCallRecords recorded draft_saved.
	vc.mu.Lock()
	s := vc.sessions["vs-p2-guard"]
	var foundInCall bool
	if s != nil {
		for _, r := range s.InCallRecords {
			if r.Status == "draft_saved" && strings.Contains(r.Summary, "补充暗黑主题对比度") {
				foundInCall = true
				break
			}
		}
	}
	vc.mu.Unlock()
	if !foundInCall {
		t.Fatalf("expected InCallRecords to contain draft_saved entry")
	}
}

func TestVoicePhase2_SaveToInputDraftOverwriteGateAndUndoSnapshot(t *testing.T) {
	mgr := newAgyManager()
	mgr.drafts = newAgyDraftStore(filepath.Join(t.TempDir(), "drafts.json"))
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, mgr, nil)
	vc.skipIPCheckForTest = true

	cid := "cccc3333-0000-0000-0000-000000000003"
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 2001, ConversationID: cid, Alias: "架构", Cwd: t.TempDir(), RunState: stateIdle}}
	}

	origDraft := "旧版方案：先做灰度开关 token ift1.secretOldDraftToken9999"
	_, _, _ = mgr.drafts.Set(cid, 2001, origDraft)
	sid := "vs-p2-overwrite"

	// 1. Default mode (empty -> append) appends safely without overwriting.
	ctxAppend := withVoiceTurnMeta(context.Background(), 2001, "再加一条监控告警")
	resApp := vc.executeSaveToInputDraft(ctxAppend, sid, voiceSaveToInputDraftArgs{Text: "新增：加上耗时监控告警"})
	if resApp.Status != "draft_saved" {
		t.Fatalf("expected append to succeed, got %+v", resApp)
	}
	afterAppend := mgr.drafts.GetReadOnly(cid, 2001).Text
	if !strings.Contains(afterAppend, "旧版方案") || !strings.Contains(afterAppend, "加上耗时监控告警") {
		t.Fatalf("expected both old and appended text, got %q", afterAppend)
	}

	// 2. LLM passes mode="replace", but user raw speech has NO overwrite intent -> DENIED with need_replace_confirm + redacted preview.
	ctxNoIntent := withVoiceTurnMeta(context.Background(), 2001, "把刚才聊的新架构记下来")
	resDeny := vc.executeSaveToInputDraft(ctxNoIntent, sid, voiceSaveToInputDraftArgs{
		Text: "全新架构V2大纲",
		Mode: "replace",
	})
	if resDeny.Status != "need_replace_confirm" {
		t.Fatalf("expected need_replace_confirm when user had no overwrite word, got %+v", resDeny)
	}
	if strings.Contains(resDeny.OutJSON, "secretOldDraftToken9999") {
		t.Fatalf("existing_draft_preview leaked secret token: %s", resDeny.OutJSON)
	}
	if mgr.drafts.GetReadOnly(cid, 2001).Text != afterAppend {
		t.Fatalf("existing draft must remain untouched on need_replace_confirm")
	}

	// 3. Negated overwrite phrase ("不要覆盖") MUST still be denied!
	ctxNegated := withVoiceTurnMeta(context.Background(), 2001, "不要覆盖原来的，记下这条")
	resNeg := vc.executeSaveToInputDraft(ctxNegated, sid, voiceSaveToInputDraftArgs{
		Text: "试图绕过覆盖",
		Mode: "replace",
	})
	if resNeg.Status != "need_replace_confirm" {
		t.Fatalf("expected negated overwrite to be denied, got %+v", resNeg)
	}

	// 4. User verbally confirms overwrite on next turn ("覆盖吧") -> ALLOWED + retains 1 in-memory undo snapshot!
	ctxConfirm := withVoiceTurnMeta(context.Background(), 2001, "覆盖吧")
	resAllow := vc.executeSaveToInputDraft(ctxConfirm, sid, voiceSaveToInputDraftArgs{
		Text: "全新架构V2大纲",
		Mode: "replace",
	})
	if resAllow.Status != "draft_saved" {
		t.Fatalf("expected confirmed replace to succeed, got %+v", resAllow)
	}
	if got := mgr.drafts.GetReadOnly(cid, 2001).Text; got != "全新架构V2大纲" {
		t.Fatalf("expected draft replaced with V2, got %q", got)
	}
	undoSnap, hasUndo := vc.getLastDraftUndoSnapshot(cid, 2001)
	if !hasUndo || undoSnap.PreviousText != afterAppend {
		t.Fatalf("expected undo snapshot preserving prior draft, got hasUndo=%v snap=%+v", hasUndo, undoSnap)
	}

	// 5. Direct explicit overwrite word in single turn ("直接帮我重写替换成V3") -> ALLOWED immediately + updates undo snapshot.
	ctxDirect := withVoiceTurnMeta(context.Background(), 2001, "直接帮我替换成V3版本")
	resDirect := vc.executeSaveToInputDraft(ctxDirect, sid, voiceSaveToInputDraftArgs{
		Text: "架构V3终稿",
		Mode: "replace",
	})
	if resDirect.Status != "draft_saved" {
		t.Fatalf("expected explicit overwrite word to allow replace, got %+v", resDirect)
	}
	undoSnap2, hasUndo2 := vc.getLastDraftUndoSnapshot(cid, 2001)
	if !hasUndo2 || undoSnap2.PreviousText != "全新架构V2大纲" {
		t.Fatalf("expected undo snapshot updated to V2, got hasUndo=%v snap=%+v", hasUndo2, undoSnap2)
	}
}

func TestVoicePhase2_MutualExclusionAndPendingDispatchPurgeNoMisdispatch(t *testing.T) {
	mgr := newAgyManager()
	mgr.drafts = newAgyDraftStore(filepath.Join(t.TempDir(), "drafts.json"))
	mgr.queues = newAgyQueueStore(filepath.Join(t.TempDir(), "queues.json"))

	var dispatchCalls atomic.Int32
	var llmStep atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := llmStep.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			// Turn 1: LLM calls save_to_input_draft.
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_save\",\"type\":\"function\",\"function\":{\"name\":\"save_to_input_draft\",\"arguments\":\"{\\\"text\\\":\\\"整理好的优化思路：先补齐监控再重构\\\"}\"}}]}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		// Turn 2: user says "可以", LLM simply acknowledges without dispatching.
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"好的，草稿就在输入框里，随时叫我。\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:   true,
		APIBase:   mockLLM.URL + "/v1",
		Model:     "test-model",
		APIFormat: "openai",
		NoKey:     true,
	}, mgr, nil)
	vc.skipIPCheckForTest = true
	vc.dispatchFn = func(ctx context.Context, targetCID string, targetPID uint32, text string, enqueueIfBusy bool, targetState string) (string, error) {
		dispatchCalls.Add(1)
		return "direct", nil
	}

	cid := "dddd4444-0000-0000-0000-000000000004"
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 3001, ConversationID: cid, Alias: "主控", Cwd: t.TempDir(), RunState: stateIdle}}
	}

	// 1. Unit check: same-turn mutual exclusion in both directions & max 1 save_to_input_draft per turn.
	ctx := withVoiceTurnMeta(context.Background(), 3001, "存草稿")
	st1 := &voiceTurnActionState{}
	out1, _, _, _, _, _ := vc.executeToolWithTurnState(ctx, "vs-mutex-1", "save_to_input_draft", `{"text":"第一条草稿"}`, st1)
	if !strings.Contains(out1, `"draft_saved"`) {
		t.Fatalf("expected first save_to_input_draft to succeed, got %s", out1)
	}
	out2, _, _, _, _, _ := vc.executeToolWithTurnState(ctx, "vs-mutex-1", "save_to_input_draft", `{"text":"第二条草稿"}`, st1)
	if !strings.Contains(out2, "limit reached") {
		t.Fatalf("expected second save_to_input_draft in same turn to fail, got %s", out2)
	}
	outProposeAfterSave, dAfter, aAfter, _, _, _ := vc.executeToolWithTurnState(ctx, "vs-mutex-1", "propose_dispatch_to_agent", `{"wt_pid":3001,"structured_prompt":"修改代码","summary":"修改代码"}`, st1)
	if dAfter != nil || aAfter != nil || !strings.Contains(outProposeAfterSave, "禁止同轮") {
		t.Fatalf("expected propose_dispatch_to_agent blocked after save_to_input_draft in same turn, got %s", outProposeAfterSave)
	}

	st2 := &voiceTurnActionState{}
	_, dFirst, _, _, _, _ := vc.executeToolWithTurnState(ctx, "vs-mutex-2", "propose_dispatch_to_agent", `{"wt_pid":3001,"structured_prompt":"重构 auth.go","summary":"重构auth"}`, st2)
	if dFirst == nil {
		t.Fatalf("expected first propose_dispatch_to_agent to create pending draft")
	}
	outSaveAfterPropose, _, _, _, _, _ := vc.executeToolWithTurnState(ctx, "vs-mutex-2", "save_to_input_draft", `{"text":"试图同轮写草稿"}`, st2)
	if !strings.Contains(outSaveAfterPropose, "禁止同轮") {
		t.Fatalf("expected save_to_input_draft blocked after propose_dispatch_to_agent in same turn, got %s", outSaveAfterPropose)
	}

	// 2. End-to-end /api/voice/chat: seed an active stale pendingDispatch + assistant "要发吗？",
	// then run save_to_input_draft -> stale pendingDispatch is purged, receipt never asks "要发吗",
	// and saying "可以" on next turn MUST NOT trigger Zero-LLM mis-dispatch!
	sid := "vs-no-misdispatch"
	vc.mu.Lock()
	vc.sessions[sid] = &voiceSession{
		ID:                 sid,
		TargetWTPID:        3001,
		Messages:           []voiceMessage{{Role: "user", Content: "改代码"}, {Role: "assistant", Content: "收到，改代码方案准备好了，要发吗？"}},
		LastAssistantMsgAt: vc.now(),
		UpdatedAt:          vc.now(),
	}
	vc.dispatches["disp-stale-1"] = &voicePendingDispatch{
		DispatchID:     "disp-stale-1",
		VoiceSessionID: sid,
		TargetWTPID:    3001,
		TargetConvID:   cid,
		Prompt:         "旧的危险写代码指令",
		Summary:        "旧写代码指令",
		ExpiresAt:      vc.now().Add(5 * time.Minute),
	}
	vc.mu.Unlock()

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })

	// Turn 1: triggers save_to_input_draft.
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(
		fmt.Sprintf(`{"voice_session_id":%q,"turn_id":"t1","focus_wt_pid":3001,"text":"先帮我记进草稿箱"}`, sid),
	))
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("turn 1 status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	body1 := rec1.Body.String()
	if !strings.Contains(body1, "event: draft_updated") {
		t.Fatalf("expected draft_updated event in /api/voice/chat SSE, got:\n%s", body1)
	}
	if !strings.Contains(body1, "已经帮你存进输入框草稿了") || strings.Contains(body1, "要发吗") {
		t.Fatalf("receipt must confirm saved and NEVER ask 要发吗, got:\n%s", body1)
	}
	if vc.peekLatestActiveDispatchForSession(sid, 3001) != nil {
		t.Fatalf("expected stale pendingDispatch to be purged immediately on save_to_input_draft")
	}

	// Turn 2: user says "可以" / "确认" -> MUST NOT trigger Zero-LLM dispatch of old pendingDispatch!
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(
		fmt.Sprintf(`{"voice_session_id":%q,"turn_id":"t2","focus_wt_pid":3001,"text":"确认"}`, sid),
	))
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("turn 2 status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	if dispatchCalls.Load() != 0 {
		t.Fatalf("saying 确认 after save_to_input_draft must NEVER trigger stale pendingDispatch, got %d dispatches", dispatchCalls.Load())
	}
	if strings.Contains(rec2.Body.String(), "auto_dispatched") {
		t.Fatalf("unexpected auto_dispatched after save_to_input_draft:\n%s", rec2.Body.String())
	}
}

func TestVoicePhase2_DraftUpdatedSSEBroadcastOnVoiceEvents(t *testing.T) {
	mgr := newAgyManager()
	mgr.drafts = newAgyDraftStore(filepath.Join(t.TempDir(), "drafts.json"))
	mgr.queues = newAgyQueueStore(filepath.Join(t.TempDir(), "queues.json"))
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, mgr, nil)
	vc.skipIPCheckForTest = true
	vc.pushPollInterval = 5 * time.Second

	cid := "eeee5555-0000-0000-0000-000000000005"
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 4001, ConversationID: cid, Alias: "草稿测试", Cwd: t.TempDir(), RunState: stateIdle}}
	}
	vc.getTranscriptFn = func(convID string) (cachedTranscript, error) {
		return cachedTranscript{}, nil
	}

	sid := "vs-draft-sse"
	vc.mu.Lock()
	vc.sessions[sid] = &voiceSession{ID: sid, TargetWTPID: 4001, UpdatedAt: time.Now()}
	vc.mu.Unlock()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/voice/events", vc.handleVoiceEvents)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/voice/events?session_id="+sid+"&focus_wt_pid=4001", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect /api/voice/events: %v", err)
	}
	defer resp.Body.Close()

	readyCh := make(chan struct{}, 1)
	draftEvCh := make(chan voiceDraftUpdatedEvent, 4)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		var curEv string
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "event: ") {
				curEv = strings.TrimSpace(strings.TrimPrefix(line, "event: "))
			} else if strings.HasPrefix(line, "data: ") {
				if curEv == "ready" {
					select {
					case readyCh <- struct{}{}:
					default:
					}
				} else if curEv == "draft_updated" {
					var ev voiceDraftUpdatedEvent
					if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev) == nil {
						draftEvCh <- ev
					}
				}
				curEv = ""
			}
		}
	}()

	select {
	case <-readyCh:
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for SSE ready")
	}

	saveCtx := withVoiceTurnMeta(context.Background(), 4001, "帮我存到草稿箱")
	res := vc.executeSaveToInputDraft(saveCtx, sid, voiceSaveToInputDraftArgs{
		Text: "架构思路记录 Cookie: sid=secretCookieSSE999",
	})
	if res.Status != "draft_saved" {
		t.Fatalf("save draft failed: %+v", res)
	}

	select {
	case dev := <-draftEvCh:
		if dev.WTPID != 4001 || dev.ConversationID != cid || dev.Mode != "append" || dev.DraftChars <= 0 {
			t.Fatalf("unexpected draft_updated payload: %+v", dev)
		}
		if strings.Contains(dev.Preview, "secretCookieSSE999") || !strings.Contains(dev.Preview, "架构思路记录") {
			t.Fatalf("draft_updated preview must be scrubbed and meaningful: %q", dev.Preview)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for draft_updated SSE on /api/voice/events")
	}
}

func TestVoicePhase2_VoiceBridgeReplySaveDraftAlignment(t *testing.T) {
	mgr := newAgyManager()
	mgr.drafts = newAgyDraftStore(filepath.Join(t.TempDir(), "drafts.json"))
	mgr.queues = newAgyQueueStore(filepath.Join(t.TempDir(), "queues.json"))
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, mgr, nil)
	vc.skipIPCheckForTest = true

	cid := "ffff6666-0000-0000-0000-000000000006"
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 5001, ConversationID: cid, Alias: "前厅", Provider: providerAgy, Cwd: t.TempDir(), RunState: stateIdle}}
	}

	sid := "vs-bridge-draft-p2"
	b, err := newVoiceSubagentBridge(sid, 5001, cid, "")
	if err != nil {
		t.Fatalf("newVoiceSubagentBridge: %v", err)
	}
	defer b.Close()
	b.mu.Lock()
	b.connected = true
	b.lastWaitAt = time.Now()
	b.mu.Unlock()

	vc.mu.Lock()
	vc.sessions[sid] = &voiceSession{
		ID:             sid,
		TargetWTPID:    5001,
		TargetProvider: providerAgy,
		EngineMode:     voiceEngineAgySubagent,
		subagentBridge: b,
		UpdatedAt:      time.Now(),
	}
	vc.mu.Unlock()

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Seed existing draft so we can verify bridge reply hits the EXACT SAME overwrite gate.
	_, _, _ = mgr.drafts.Set(cid, 5001, "桥接会话已有旧草稿")

	runBridgeTurn := func(turnID, userText string, replyPayload map[string]any) string {
		t.Helper()
		// Start subagent waiter goroutine that submits replyPayload when turn arrives.
		doneWait := make(chan struct{})
		go func() {
			defer close(doneWait)
			turn, closed, canceled := b.waitForTurn(context.Background())
			if closed || canceled || turn == nil {
				return
			}
			bodyMap := map[string]any{
				"voice_session_id": sid,
				"turn_id":          turn.TurnID,
			}
			for k, v := range replyPayload {
				bodyMap[k] = v
			}
			raw, _ := json.Marshal(bodyMap)
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/voice/subagent/reply", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Voice-Bridge-Token", b.token)
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()

		chatBody, _ := json.Marshal(map[string]any{
			"voice_session_id": sid,
			"turn_id":          turnID,
			"focus_wt_pid":     5001,
			"text":             userText,
		})
		chatResp, err := http.Post(srv.URL+"/api/voice/chat", "application/json", bytes.NewReader(chatBody))
		if err != nil {
			t.Fatalf("POST /api/voice/chat failed: %v", err)
		}
		defer chatResp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(chatResp.Body)
		<-doneWait
		return buf.String()
	}

	// 1. Bridge tries to overwrite without user overwrite intent -> denied with need_replace_confirm speech, old draft kept!
	out1 := runBridgeTurn("bt1", "帮我整理一下思路记下来", map[string]any{
		"text":            "已帮你覆盖了",
		"save_draft_text": "桥接新草稿",
		"save_draft_mode": "replace",
	})
	if !strings.Contains(out1, "已有草稿") || mgr.drafts.GetReadOnly(cid, 5001).Text != "桥接会话已有旧草稿" {
		t.Fatalf("bridge reply must enforce same overwrite gate! out=%s draft=%q", out1, mgr.drafts.GetReadOnly(cid, 5001).Text)
	}

	// 2. Bridge tries both propose_prompt and save_draft_text in same turn -> mutually exclusive rejection!
	out2 := runBridgeTurn("bt2", "随便聊聊", map[string]any{
		"text":            "双管齐下",
		"propose_prompt":  "修改代码",
		"propose_summary": "改代码",
		"save_draft_text": "同时写草稿",
	})
	if !strings.Contains(out2, "不能同时写入草稿和发起派单") || strings.Contains(out2, "pending_dispatch") {
		t.Fatalf("expected mutual exclusion in bridge reply, got:\n%s", out2)
	}

	// 3. User says explicit overwrite word + bridge tries asking "要发吗？" -> overwrite allowed, undo snapshot saved, "要发吗" replaced by safe receipt, draft_updated emitted!
	out3 := runBridgeTurn("bt3", "帮我直接覆盖成这个新草稿", map[string]any{
		"text":            "存好了，要发吗？",
		"save_draft_text": "桥接覆盖后的正式思路",
		"save_draft_mode": "replace",
	})
	if !strings.Contains(out3, "event: draft_updated") {
		t.Fatalf("expected draft_updated SSE from bridge save_draft, got:\n%s", out3)
	}
	if strings.Contains(out3, "要发吗") || !strings.Contains(out3, "已经帮你存进输入框草稿了") {
		t.Fatalf("bridge save_draft receipt must never ask 要发吗, got:\n%s", out3)
	}
	if got := mgr.drafts.GetReadOnly(cid, 5001).Text; got != "桥接覆盖后的正式思路" {
		t.Fatalf("expected overwritten draft in store, got %q", got)
	}
	if snap, ok := vc.getLastDraftUndoSnapshot(cid, 5001); !ok || snap.PreviousText != "桥接会话已有旧草稿" {
		t.Fatalf("expected bridge overwrite to keep undo snapshot, got ok=%v snap=%+v", ok, snap)
	}

	// 4. Verify save_draft_text="" + save_draft_mode="append" does NOT falsely trigger save_draft or mutual exclusion (P1-2).
	outChat := runBridgeTurn("bt4-chat", "帮我看看今天天气怎么样", map[string]any{
		"text":            "今天天气不错，适合写代码。",
		"save_draft_text": "",
		"save_draft_mode": "append",
	})
	if !strings.Contains(outChat, "今天天气不错") || strings.Contains(outChat, "草稿内容不能为空") {
		t.Fatalf("empty save_draft_text with default save_draft_mode=append must NOT break normal chat, got:\n%s", outChat)
	}
	outPropose := runBridgeTurn("bt4-propose", "帮我给电脑派个任务重构一下接口", map[string]any{
		"text":            "整理好了，要发给电脑吗？",
		"propose_prompt":  "请帮我重构登录接口并补齐单测",
		"propose_summary": "重构登录接口并补单测",
		"save_draft_text": "",
		"save_draft_mode": "append",
	})
	if !strings.Contains(outPropose, "event: pending_dispatch") || strings.Contains(outPropose, "不能同时写入草稿和发起派单") {
		t.Fatalf("empty save_draft_text with default save_draft_mode=append must NOT break propose_prompt, got:\n%s", outPropose)
	}
	// Empty save_draft_text with save_draft_mode="replace" MUST still be intercepted and rejected!
	outEmptyReplace := runBridgeTurn("bt4-empty-replace", "随便聊聊", map[string]any{
		"text":            "已清空",
		"save_draft_text": "",
		"save_draft_mode": "replace",
	})
	if !strings.Contains(outEmptyReplace, "草稿内容不能为空") || mgr.drafts.GetReadOnly(cid, 5001).Text != "桥接覆盖后的正式思路" {
		t.Fatalf("empty save_draft_text with save_draft_mode=replace must still be blocked! out=%s draft=%q", outEmptyReplace, mgr.drafts.GetReadOnly(cid, 5001).Text)
	}

	// 5. Verify CLI `voice-bridge reply --save-draft-text ... --save-draft-mode append` works end-to-end.
	t.Setenv("IFLYTERM_STATE_DIR", t.TempDir())
	if err := os.MkdirAll(voiceBridgeDir(), 0o700); err != nil {
		t.Fatalf("mkdir voiceBridgeDir: %v", err)
	}
	credBytes, _ := json.Marshal(voiceBridgeCredFile{URL: srv.URL, SessionID: sid, Token: b.token})
	if err := os.WriteFile(voiceBridgeCredPath(sid), credBytes, 0o600); err != nil {
		t.Fatalf("write cred: %v", err)
	}
	if code := runVoiceBridgeCLI([]string{"reply", "--sid", sid, "--turn", "cli-t1", "--text", "ok", "--save-draft-text", "cli草稿", "--save-draft-mode", "append"}); code != 0 {
		t.Fatalf("expected runVoiceBridgeCLI reply with --save-draft-* exit 0, got %d", code)
	}
}

func TestVoicePhase2_MaxTokens850_28KBToolBudget_AndAdvisorSystemPrompt(t *testing.T) {
	// 1. voiceMaxTokens == 850.
	if voiceMaxTokens != 850 {
		t.Fatalf("expected voiceMaxTokens==850, got %d", voiceMaxTokens)
	}

	// 2. 28KB cumulative per-turn tool output budget.
	used := 0
	chunk10KB := strings.Repeat("甲", 3400) // ~10.2KB UTF-8
	out1 := applyTurnToolOutputBudget(chunk10KB, &used, voiceMaxTurnToolOutputBytes)
	if out1 != chunk10KB || used != len(chunk10KB) {
		t.Fatalf("first 10KB chunk should pass untouched, used=%d", used)
	}
	out2 := applyTurnToolOutputBudget(chunk10KB, &used, voiceMaxTurnToolOutputBytes)
	if out2 != chunk10KB {
		t.Fatalf("second 10KB chunk should pass untouched, used=%d", used)
	}
	// Third 10KB chunk pushes cumulative total over 28KB -> must truncate deterministically with valid UTF-8 & JSON.
	out3 := applyTurnToolOutputBudget(chunk10KB, &used, voiceMaxTurnToolOutputBytes)
	if !strings.Contains(out3, `"budget_exceeded":true`) || !utf8.ValidString(out3) {
		t.Fatalf("expected 3rd chunk truncated at 28KB budget with valid UTF-8, got len=%d", len(out3))
	}
	var doc3 map[string]any
	if err := json.Unmarshal([]byte(out3), &doc3); err != nil {
		t.Fatalf("truncated budget output must be valid JSON: %v", err)
	}
	if used != voiceMaxTurnToolOutputBytes {
		t.Fatalf("expected used==%d after truncation, got %d", voiceMaxTurnToolOutputBytes, used)
	}
	// Fourth call after budget exhausted returns pure summary hint.
	out4 := applyTurnToolOutputBudget("more data", &used, voiceMaxTurnToolOutputBytes)
	if !strings.Contains(out4, `"budget_exceeded":true`) || strings.Contains(out4, "more data") {
		t.Fatalf("expected post-exhaustion call to return budget hint only, got %s", out4)
	}

	// 3. Tool schema includes save_to_input_draft and excludes legacy tools.
	defs := voiceConciergeToolDefs()
	names := make(map[string]bool, len(defs))
	for _, d := range defs {
		if fn, ok := d["function"].(map[string]any); ok {
			names[fmt.Sprint(fn["name"])] = true
		}
	}
	for _, want := range []string{
		"list_active_sessions",
		"inspect_session_state",
		"read_session_conversation",
		"read_project_context",
		"read_project_git",
		"start_readonly_analysis",
		"save_to_input_draft",
		"answer_session_question",
		"approve_session_auth",
		"propose_dispatch_to_agent",
		"remember_user_preference",
		"propose_voice_rule_change",
		"get_voice_rules",
		"lookup_iflyterm_help",
		"navigate_app_ui",
		"end_voice_call",
	} {
		if !names[want] {
			t.Fatalf("voiceConciergeToolDefs missing %q", want)
		}
	}
	if len(defs) != 16 {
		t.Fatalf("expected exactly 16 orthogonal tools in voiceConciergeToolDefs, got %d", len(defs))
	}
	for _, legacy := range []string{"get_session_queue_status", "get_session_digest", "save_voice_habit"} {
		if names[legacy] {
			t.Fatalf("voiceConciergeToolDefs must NOT expose legacy tool %q", legacy)
		}
	}

	// 4. Active Advisor System Prompt checks: four-way triage, <=40 char fact correction, <=90 char speech,
	// save_to_input_draft guidance, ZERO legacy tool names, ZERO unimplemented Phase 3 tool names.
	prompt := buildVoiceSystemPrompt("handsfree", 36860, voiceRuntimeIdentity{AssistantName: "9527"})
	for _, mustHave := range []string{
		"90 字",
		"四类意图分诊",
		"思路梳理/脑暴",
		"零延迟事实纠偏",
		"≤40 字",
		"save_to_input_draft",
		"已经帮你存进输入框草稿了，随时可以接着改或让我发",
		"inspect_session_state",
		"read_session_conversation",
		"start_readonly_analysis",
		"main_run_state",
		"busy_breakdown",
	} {
		if !strings.Contains(prompt, mustHave) {
			t.Fatalf("Phase 2 system prompt missing %q", mustHave)
		}
	}
	for _, mustNotHave := range []string{
		"get_session_queue_status",
		"get_session_digest",
		"save_voice_habit",
	} {
		if strings.Contains(prompt, mustNotHave) {
			t.Fatalf("Phase 2 system prompt must NOT mention %q", mustNotHave)
		}
	}

	// 5. Draft receipt wording checks: normal draft receipts must NOT look like ask-to-send,
	// whereas a disobedient LLM appending "要发吗？" after mentioning draft MUST still be caught.
	if looksLikeAssistantAskedToSend("已经帮你存进输入框草稿了，随时可以接着改或让我发。") {
		t.Fatalf("standard draft receipt must NOT trigger looksLikeAssistantAskedToSend")
	}
	if looksLikeAssistantAskedToSend("已经帮你存进前端的输入框草稿了，随时可以接着改或让我发。") {
		t.Fatalf("cross-target draft receipt must NOT trigger looksLikeAssistantAskedToSend")
	}
	if !looksLikeAssistantAskedToSend("已经帮你存进输入框草稿了，要发吗？") {
		t.Fatalf("draft receipt asking '要发吗？' MUST be caught by looksLikeAssistantAskedToSend")
	}
}

func TestVoicePhase2_LightHTTPStreamPrematureTextStillEmitsReplaceConfirmAndDefenseInDepth(t *testing.T) {
	mgr := newAgyManager()
	mgr.drafts = newAgyDraftStore(filepath.Join(t.TempDir(), "drafts.json"))
	mgr.queues = newAgyQueueStore(filepath.Join(t.TempDir(), "queues.json"))

	cid := "aaaa9999-0000-0000-0000-000000000009"
	_, _, _ = mgr.drafts.Set(cid, 6001, "主会话原有重要草稿")

	// Mock upstream OpenAI-compatible SSE server that streams premature text BEFORE calling save_to_input_draft(replace).
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`data: {"choices":[{"delta":{"content":"好的，已经帮你覆盖草稿了。"}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"tc_p1_1","type":"function","function":{"name":"save_to_input_draft","arguments":"{\"text\":\"新草稿内容\",\"mode\":\"replace\"}"}}]}}]}`,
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
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{{WTPID: 6001, ConversationID: cid, Alias: "主控", Provider: providerAgy, Cwd: t.TempDir(), RunState: stateIdle}}
	}
	dispatched := 0
	vc.dispatchFn = func(ctx context.Context, targetCID string, targetPID uint32, text string, enqueueIfBusy bool, targetState string) (string, error) {
		dispatched++
		return "direct", nil
	}

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	sid := "vs-p1-1-stream-replace"
	body, _ := json.Marshal(map[string]any{
		"voice_session_id": sid,
		"turn_id":          "turn-p1-1",
		"focus_wt_pid":     6001,
		"text":             "帮我记一下这个新思路",
	})
	resp, err := http.Post(srv.URL+"/api/voice/chat", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /api/voice/chat failed: %v", err)
	}
	var outBuf bytes.Buffer
	_, _ = outBuf.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	out := outBuf.String()

	// P1-1: Even though the model streamed premature text before the tool call, server MUST emit corrective
	// overwrite confirmation prompt ("等一下，当前输入框里已有草稿...") and preserve the original draft!
	if !strings.Contains(out, "等一下，当前输入框里已有草稿") || !strings.Contains(out, "追加在后面，还是直接覆盖") {
		t.Fatalf("expected corrective need_replace_confirm prompt after premature delta, got:\n%s", out)
	}
	if got := mgr.drafts.GetReadOnly(cid, 6001).Text; got != "主会话原有重要草稿" {
		t.Fatalf("original draft must remain untouched, got %q", got)
	}

	// P2-2 defense-in-depth: even if a pendingDispatch somehow exists alongside an active PendingDraftReplace,
	// saying "可以" must NEVER enter the Zero-LLM auto_dispatched fast-path!
	vc.mu.Lock()
	vc.dispatches["d-stale-p2-2"] = &voicePendingDispatch{
		DispatchID:     "d-stale-p2-2",
		VoiceSessionID: sid,
		TargetWTPID:    6001,
		TargetConvID:   cid,
		Summary:        "旧任务",
		Prompt:         "执行旧任务",
		ExpiresAt:      time.Now().Add(3 * time.Minute),
	}
	vc.mu.Unlock()

	body2, _ := json.Marshal(map[string]any{
		"voice_session_id": sid,
		"turn_id":          "turn-p2-2",
		"focus_wt_pid":     6001,
		"text":             "可以",
	})
	resp2, err := http.Post(srv.URL+"/api/voice/chat", "application/json", bytes.NewReader(body2))
	if err != nil {
		t.Fatalf("POST /api/voice/chat turn2 failed: %v", err)
	}
	var outBuf2 bytes.Buffer
	_, _ = outBuf2.ReadFrom(resp2.Body)
	_ = resp2.Body.Close()
	if dispatched != 0 || strings.Contains(outBuf2.String(), "event: auto_dispatched") {
		t.Fatalf("P2-2 defense-in-depth failed: dispatched=%d out=%s", dispatched, outBuf2.String())
	}
}
