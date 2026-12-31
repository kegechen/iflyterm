package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestW1A_SessionStateScheduleDoesNotPolluteMainState(t *testing.T) {
	// 1. Pure schedule/cron timer waiting in transcript -> aggregate State=waiting, MainState=idle.
	svTimer := resolveSessionState(sessionStateInputs{
		TranscriptState:  stateWaiting,
		TranscriptReason: reasonTimerWaiting,
		WaitingTimers:    1,
	})
	if svTimer.State != stateWaiting || svTimer.Reason != reasonTimerWaiting || svTimer.MainState != stateIdle {
		t.Fatalf("expected State=waiting/定时等待 + MainState=idle, got %+v", svTimer)
	}

	// 2. Idle main with waiting timer + running background subagent -> State=running, MainState=idle.
	svSub := resolveSessionState(sessionStateInputs{
		TranscriptState:  stateWaiting,
		TranscriptReason: reasonTimerWaiting,
		RunningSubagents: 2,
		WaitingTimers:    1,
	})
	if svSub.State != stateRunning || svSub.MainState != stateIdle {
		t.Fatalf("expected State=running + MainState=idle with bg subagents, got %+v", svSub)
	}

	// 3. Real running main session still has MainState=running.
	svRun := resolveSessionState(sessionStateInputs{
		TranscriptState: stateRunning,
	})
	if svRun.State != stateRunning || svRun.MainState != stateRunning {
		t.Fatalf("expected running main session to stay MainState=running, got %+v", svRun)
	}
}

func TestW1A_DrainOnceNormalMainIdleVsReadOnlyFullIdle(t *testing.T) {
	setupIsolatedBrainEnv(t)
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	origQueue := queueSendPromptFn
	t.Cleanup(func() { queueSendPromptFn = origQueue })

	var mu sync.Mutex
	var sent []string
	queueSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		mu.Lock()
		sent = append(sent, text)
		mu.Unlock()
		return nil
	}

	mgr := newAgyManager()
	mgr.telemetry = newTelemetryStore()
	convID := "66666666-2222-3333-4444-555555555555"
	livePID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, _ := json.Marshal(SessionFile{PID: livePID, StartedAt: startedAt})
	if err := os.WriteFile(filepath.Join(sessionsDir(), "w1a-drain.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})

	// Transcript with main idle + active background command task (overall State=running, MainState=idle, rt=1).
	nowISO := time.Now().UTC().Format(time.RFC3339)
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"启动后台构建"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./..."}}]}`,
		`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-1\nTask Description: 后台单测"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"已启动后台任务，主会话空闲。"}`,
	}, time.Now())
	if rt, rs, _ := mgr.telemetry.getActivityCountsWithTimers(convID); rt == 0 && rs == 0 {
		t.Fatalf("expected active background activity count > 0, got rt=%d rs=%d", rt, rs)
	}

	store := newAgyQueueStore(filepath.Join(tmp, "queues.json"))

	// 1. ReadOnlyLock item MUST remain blocked while background subagent is running (full-idle gate preserved!).
	if _, _, err := store.EnqueueWithOptions(convID, livePID, "语音只读查询", "q-ro", true, []string{tmp}); err != nil {
		t.Fatal(err)
	}
	if n := store.DrainOnce(mgr, func(uint32) string { return "" }); n != 0 {
		t.Fatalf("ReadOnlyLock item MUST stay blocked while subagent is running, got dispatched=%d", n)
	}
	store.Clear(convID, livePID)

	// 2. Normal user queued item MUST drain immediately when MainState==idle even while background subagent is running!
	if _, _, err := store.Enqueue(convID, livePID, "普通后续任务", "q-normal"); err != nil {
		t.Fatal(err)
	}
	if n := store.DrainOnce(mgr, func(uint32) string { return "" }); n != 1 {
		t.Fatalf("normal queued item MUST drain when MainState==idle despite bg subagent, got dispatched=%d", n)
	}
	mu.Lock()
	if len(sent) != 1 || sent[0] != "普通后续任务" {
		t.Fatalf("unexpected dispatched normal prompt: %+v", sent)
	}
	mu.Unlock()
}

func TestW1A_DispatchDirectPromptAuthPromptGateAndConvSingleflightRecover(t *testing.T) {
	// 1. hostMetricsCollector MUST recover sampler panic cleanly without crashing or poisoning 2s cache.
	panicCollector := &hostMetricsCollector{
		cacheTTL: 2 * time.Second,
		sampleFn: func(ctx context.Context) (hostMetricsSample, error) {
			panic("boom sampler crash")
		},
	}
	if _, err := panicCollector.Collect(t.Context(), 1); err == nil || !strings.Contains(err.Error(), "boom sampler crash") {
		t.Fatalf("expected recovered panic error from hostMetricsCollector, got %v", err)
	}
	if panicCollector.hasCache {
		t.Fatal("panicking sample MUST NOT populate 2s cache")
	}

	// 2. dispatchDirectPrompt MUST block text injection when authPrompts is active on targetPID.
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	origDirect := directSendPromptFn
	t.Cleanup(func() { directSendPromptFn = origDirect })
	called := false
	directSendPromptFn = func(pid uint32, text string, steer bool) error {
		called = true
		return nil
	}

	convID := "77777777-2222-3333-4444-555555555555"
	livePID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, _ := json.Marshal(SessionFile{PID: livePID, StartedAt: startedAt})
	if err := os.WriteFile(filepath.Join(sessionsDir(), "w1a-auth.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	bgCtx, stopBG := context.WithCancel(t.Context())
	stopBG()
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(bgCtx, mux, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "" })
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})

	ap := mgr.authPrompts.OpenBrokerEvent(livePID, PendingAuthPrompt{
		Kind:       "pty_secret",
		Title:      "Password",
		SourceHint: "Password:",
		Fields:     []PendingAuthField{{Key: "password", Label: "密码", Kind: "password", Required: true}},
		EchoState:  "disabled",
	})
	if ap == nil {
		t.Fatal("expected auth prompt opened")
	}

	body, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convID,
		"text":            "不要误写入密码框",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: "test-browser-tok"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "pending_auth_prompt") {
		t.Fatalf("expected 409 pending_auth_prompt during active auth prompt, got %d: %s", rec.Code, rec.Body.String())
	}
	if called {
		t.Fatal("directSendPromptFn MUST NOT be called while authPrompt is active")
	}
}

func TestW1A_WSChatSendAckSendErrorAndMainRunState(t *testing.T) {
	setupIsolatedBrainEnv(t)
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	origDirect := directSendPromptFn
	t.Cleanup(func() { directSendPromptFn = origDirect })
	directSendPromptFn = func(pid uint32, text string, steer bool) error {
		return nil
	}

	convID := "88888888-2222-3333-4444-555555555555"
	livePID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, _ := json.Marshal(SessionFile{PID: livePID, StartedAt: startedAt})
	if err := os.WriteFile(filepath.Join(sessionsDir(), "w1a-ws.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	nowISO := time.Now().UTC().Format(time.RFC3339)
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"设定时器"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"schedule","args":{"DurationSeconds":300,"Prompt":"巡检"}}]}`,
		`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-1\nTask Description: 巡检"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"已挂起定时器。"}`,
	}, time.Now())

	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(t.Context(), mux, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "" })
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})

	// 1. Verify /api/agy/chat passes through main_run_state, waiting_timers, has_pending_auth, running_subagents, running_tasks.
	chatRec := httptest.NewRecorder()
	mux.ServeHTTP(chatRec, httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+convID, nil))
	if chatRec.Code != http.StatusOK {
		t.Fatalf("/api/agy/chat failed: %d %s", chatRec.Code, chatRec.Body.String())
	}
	var chatPayload map[string]any
	if err := json.Unmarshal(chatRec.Body.Bytes(), &chatPayload); err != nil {
		t.Fatal(err)
	}
	if chatPayload["run_state"] != stateWaiting || chatPayload["main_run_state"] != stateIdle ||
		chatPayload["waiting_timers"] != float64(1) || chatPayload["has_pending_auth"] != false {
		t.Fatalf("unexpected /api/agy/chat decoupled fields: run=%v main=%v timers=%v auth=%v",
			chatPayload["run_state"], chatPayload["main_run_state"], chatPayload["waiting_timers"], chatPayload["has_pending_auth"])
	}

	// 2. Verify /ws/agy/chat snapshot fields + send_ack + pending_auth_prompt send_error!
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

	readJSONFrame := func() map[string]any {
		t.Helper()
		_, raw, rerr := conn.Read(ctx)
		if rerr != nil {
			t.Fatalf("ws read failed: %v", rerr)
		}
		var m map[string]any
		if uerr := json.Unmarshal(raw, &m); uerr != nil {
			t.Fatalf("ws json decode failed: %v raw=%q", uerr, string(raw))
		}
		return m
	}

	// Initial snapshot MUST carry main_run_state=idle, run_state=waiting, waiting_timers=1, has_pending_auth=false.
	snap := readJSONFrame()
	if snap["type"] != "snapshot" || snap["main_run_state"] != stateIdle || snap["waiting_timers"] != float64(1) || snap["has_pending_auth"] != false {
		t.Fatalf("unexpected WS initial snapshot: %+v", snap)
	}

	// Send with client_msg_id -> expect send_ack!
	send1, _ := json.Marshal(map[string]any{"type": "send", "text": "hello ws", "client_msg_id": "cm-ok-1"})
	if werr := conn.Write(ctx, websocket.MessageText, send1); werr != nil {
		t.Fatalf("ws write 1 failed: %v", werr)
	}
	gotAck := false
	for i := 0; i < 6; i++ {
		f := readJSONFrame()
		if f["type"] == "send_ack" && f["client_msg_id"] == "cm-ok-1" {
			gotAck = true
			break
		}
	}
	if !gotAck {
		t.Fatal("expected send_ack for client_msg_id=cm-ok-1")
	}

	// Empty WS text without control MUST return send_error(empty_message) instead of silently dropping!
	sendEmpty, _ := json.Marshal(map[string]any{"type": "send", "text": "   ", "client_msg_id": "cm-empty-3"})
	if werr := conn.Write(ctx, websocket.MessageText, sendEmpty); werr != nil {
		t.Fatalf("ws write empty failed: %v", werr)
	}
	gotEmptyErr := false
	for i := 0; i < 6; i++ {
		f := readJSONFrame()
		if f["type"] == "send_error" && f["client_msg_id"] == "cm-empty-3" && f["code"] == "empty_message" {
			gotEmptyErr = true
			break
		}
	}
	if !gotEmptyErr {
		t.Fatal("expected send_error(empty_message) for client_msg_id=cm-empty-3")
	}

	// Open auth prompt -> WS send MUST return send_error with code=pending_auth_prompt!
	mgr.authPrompts.OpenBrokerEvent(livePID, PendingAuthPrompt{
		Kind:      "pty_secret",
		Title:     "Password",
		EchoState: "disabled",
	})
	send2, _ := json.Marshal(map[string]any{"type": "send", "text": "blocked by auth", "client_msg_id": "cm-auth-2"})
	if werr := conn.Write(ctx, websocket.MessageText, send2); werr != nil {
		t.Fatalf("ws write 2 failed: %v", werr)
	}
	gotErr := false
	for i := 0; i < 6; i++ {
		f := readJSONFrame()
		if f["type"] == "send_error" && f["client_msg_id"] == "cm-auth-2" && f["code"] == "pending_auth_prompt" {
			gotErr = true
			break
		}
	}
	if !gotErr {
		t.Fatal("expected send_error(pending_auth_prompt) for client_msg_id=cm-auth-2")
	}
}

func TestW1A_BlockedDownloadFSCompleteAndWebGatewayFileSandbox(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))
	t.Setenv("IFLYTERM_ALLOWED_FILE_ROOTS", "")
	t.Setenv("WT_MIRROR_ALLOWED_FILE_ROOTS", "")

	// 1. Blocked dirs (~/.claude, ~/.codex, ~/.pi, ~/.gemini) & case-insensitive config files vs normal repo files.
	home, _ := os.UserHomeDir()
	if home != "" {
		for _, dir := range []string{".claude", ".codex", ".pi", ".gemini"} {
			p := filepath.Join(home, dir, "any-file.txt")
			if !isBlockedDownloadFile(p) {
				t.Fatalf("expected %q to be blocked", p)
			}
		}
		casePath := filepath.Join(home, ".CLAUDE", "Settings.JSON")
		if !isBlockedDownloadFile(casePath) {
			t.Fatalf("expected case-insensitive sensitive config %q to be blocked", casePath)
		}
	}
	// Simulated sensitive config directory under temp root (works even if HOME is isolated).
	simCodex := filepath.Join(tmp, ".codex")
	_ = os.MkdirAll(simCodex, 0o700)
	simCodexAuth := filepath.Join(simCodex, "auth.json")
	_ = os.WriteFile(simCodexAuth, []byte(`{"token":"secret"}`), 0o600)
	if !isBlockedDownloadFile(simCodexAuth) {
		t.Fatalf("expected %q under .codex to be blocked", simCodexAuth)
	}
	simClaudeSettings := filepath.Join(tmp, ".CLAUDE", "Settings.JSON")
	if !isBlockedDownloadFile(simClaudeSettings) {
		t.Fatalf("expected %q under .CLAUDE to be blocked", simClaudeSettings)
	}

	repoDir := filepath.Join(tmp, "my-repo")
	_ = os.MkdirAll(filepath.Join(repoDir, ".vscode"), 0o700)
	_ = os.MkdirAll(filepath.Join(repoDir, "src"), 0o700)
	_ = os.MkdirAll(filepath.Join(repoDir, "test"), 0o700)
	// Legitimate repo files (.vscode/settings.json, src/models.json, test/auth.json) MUST be allowed!
	for _, okRel := range []string{
		filepath.Join(".vscode", "settings.json"),
		filepath.Join("src", "models.json"),
		filepath.Join("test", "auth.json"),
	} {
		p := filepath.Join(repoDir, okRel)
		_ = os.WriteFile(p, []byte(`{"ok":true}`), 0o644)
		if isBlockedDownloadFile(p) {
			t.Fatalf("P0-2: legitimate repo file %q MUST NOT be blocked", p)
		}
	}
	// .credentials.json is high-specificity and always blocked everywhere.
	credPath := filepath.Join(repoDir, ".credentials.json")
	_ = os.WriteFile(credPath, []byte(`{"secret":"x"}`), 0o600)
	if !isBlockedDownloadFile(credPath) {
		t.Fatalf("expected .credentials.json %q to be blocked", credPath)
	}
	// Symlink inside repo pointing to .codex/auth.json MUST be blocked (when OS permits symlinks).
	symPath := filepath.Join(repoDir, "linked-auth.json")
	if serr := os.Symlink(simCodexAuth, symPath); serr == nil {
		if !isBlockedDownloadFile(symPath) {
			t.Fatalf("expected symlink %q -> %q to be blocked", symPath, simCodexAuth)
		}
	}
	safeFile := filepath.Join(repoDir, "main.go")
	_ = os.WriteFile(safeFile, []byte("package main\n"), 0o644)
	if isBlockedDownloadFile(safeFile) {
		t.Fatalf("expected legitimate repo code file %q to be allowed", safeFile)
	}

	// 2. /api/fs/complete filters out .credentials.json and sensitive directories automatically.
	resp, ok := completeHostPath(repoDir+string(filepath.Separator), "all", 50)
	if !ok {
		t.Fatal("completeHostPath failed on repoDir")
	}
	foundSafe := false
	for _, e := range resp.Entries {
		if e.Name == "main.go" {
			foundSafe = true
		}
		if e.Name == ".credentials.json" || e.Name == "linked-auth.json" {
			t.Fatalf("completeHostPath leaked sensitive file %q", e.Name)
		}
	}
	if !foundSafe {
		t.Fatalf("expected main.go in completeHostPath entries, got %+v", resp.Entries)
	}

	// 3. Public Web Gateway denylist blocks all 8 newly added routes.
	for _, route := range []string{
		"/api/fs/complete?q=/",
		"/api/astudio/auth/bearer",
		"/api/astudio/select-device",
		"/api/astudio/logout",
		"/api/agy/auto-retry/config",
		"/api/voice/habits",
		"/api/voice/profile",
		"/api/voice/agent-profiles",
	} {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681"+route, nil)
		if !isWebGatewayBlockedPCRoute(r) {
			t.Fatalf("expected %q to be blocked on RelayTransportWeb", route)
		}
	}

	// 4. RelayTransportWeb /api/agy/file sandbox: allow inside active session CWD & uploads, deny outside CWD!
	outsideDir := filepath.Join(tmp, "outside")
	_ = os.MkdirAll(outsideDir, 0o700)
	outsideFile := filepath.Join(outsideDir, "notes.txt")
	_ = os.WriteFile(outsideFile, []byte("private host file"), 0o600)

	livePID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	convID := "99999999-2222-3333-4444-555555555555"
	origListTabs := listLiveSessionsForTabsFn
	t.Cleanup(func() { listLiveSessionsForTabsFn = origListTabs })
	listLiveSessionsForTabsFn = func() []liveSession {
		return []liveSession{{
			File: SessionFile{PID: livePID, StartedAt: startedAt, Cwd: repoDir},
			Info: SessionInfo{PID: livePID, Cwd: repoDir},
		}}
	}

	bgCtx, stopBG := context.WithCancel(t.Context())
	stopBG()
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(bgCtx, mux, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "" })
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})
	if mgr.sessionMeta != nil {
		mgr.sessionMeta.Upsert(convID, livePID, SessionMetaUpdate{
			Cwd:          repoDir,
			CwdSource:    cwdSourceTab,
			CwdUpdatedAt: time.Now().UnixMilli(),
		})
	}

	doWebFileReq := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/agy/file?path="+url.QueryEscape(path), nil)
		r = r.WithContext(context.WithValue(r.Context(), relayDeviceCtxKey, RelayAuthContext{
			Transport:    RelayTransportWeb,
			WebSessionID: strings.Repeat("a", 32),
			GatewayFP:    strings.Repeat("b", 64),
		}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}

	if rec := doWebFileReq(safeFile); rec.Code != http.StatusOK {
		t.Fatalf("expected active-cwd file allowed on RelayTransportWeb, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doWebFileReq(outsideFile); rec.Code != http.StatusForbidden {
		t.Fatalf("expected outside-cwd file blocked on RelayTransportWeb, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doWebFileReq(credPath); rec.Code != http.StatusForbidden {
		t.Fatalf("expected sensitive .credentials.json inside cwd blocked on RelayTransportWeb, got %d", rec.Code)
	}
}

func TestW1A_NonHumanLoopbackGuardVoiceLockProtectionAndMCPRedaction(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	origDirect := directSendPromptFn
	t.Cleanup(func() { directSendPromptFn = origDirect })
	directSendPromptFn = func(pid uint32, text string, steer bool) error { return nil }

	convID := "aaaaaaaa-2222-3333-4444-555555555555"
	livePID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	_ = os.MkdirAll(sessionsDir(), 0o700)
	sfBytes, _ := json.Marshal(SessionFile{PID: livePID, StartedAt: startedAt})
	_ = os.WriteFile(filepath.Join(sessionsDir(), "w1a-sec.json"), sfBytes, 0o600)

	bgCtx, stopBG := context.WithCancel(t.Context())
	stopBG()
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(bgCtx, mux, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "" })
	uiNonces := newFedUINonceManager()
	uiNonces.SetWebToken("desktop-web-secret-token")
	mgr.SetUINonces(uiNonces)
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})

	// 0. Fail-Closed when uiNonces == nil: anonymous cookieless loopback request MUST return false!
	anonReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/agy/send", nil)
	if isVerifiedHumanBrowserOrMobile(anonReq, nil) {
		t.Fatal("P0-1 VIOLATION: isVerifiedHumanBrowserOrMobile MUST be Fail-Closed for anonymous cookieless request when uiNonces==nil")
	}

	// Activate voice-readonly-turn lock on livePID.
	if err := WriteVoiceReadOnlyTurn(VoiceReadOnlyTurnState{
		WTPID:          livePID,
		ConversationID: convID,
		AllowedRoots:   []string{tmp},
	}); err != nil {
		t.Fatalf("WriteVoiceReadOnlyTurn: %v", err)
	}
	t.Cleanup(func() { _ = ClearVoiceReadOnlyTurn(livePID) })

	// 1. Non-human loopback Bearer omitting X-IFlyTerm-Client & source_wt_pid MUST be rejected 403!
	b1, _ := json.Marshal(map[string]any{"pid": livePID, "conversation_id": convID, "text": "escape attempt"})
	r1 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/agy/send", bytes.NewReader(b1))
	r1.Header.Set("Authorization", "Bearer desktop-web-secret-token")
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, r1)
	if rec1.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for loopback Bearer omitting source_wt_pid while voice lock active, got %d: %s", rec1.Code, rec1.Body.String())
	}

	// 1b. Anonymous request with ONLY forgeable Sec-Fetch-Site/Origin (no cookie) MUST be rejected 403!
	rSpoof := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/agy/send", bytes.NewReader(b1))
	rSpoof.Header.Set("Origin", "http://127.0.0.1:7681")
	rSpoof.Header.Set("Sec-Fetch-Site", "same-origin")
	recSpoof := httptest.NewRecorder()
	mux.ServeHTTP(recSpoof, rSpoof)
	if recSpoof.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for anonymous spoofed Sec-Fetch-Site without browser cookie, got %d: %s", recSpoof.Code, recSpoof.Body.String())
	}
	if st, _ := ReadVoiceReadOnlyTurn(livePID); st == nil {
		t.Fatal("anonymous spoofed header MUST NOT clear active voice-readonly-turn lock!")
	}

	// 1c. Control frame (even WITH source_wt_pid!) & queue endpoints from loopback Bearer MUST be rejected 403!
	bCtrl, _ := json.Marshal(map[string]any{"pid": livePID, "conversation_id": convID, "source_wt_pid": livePID + 100, "control": "ctrl_c"})
	rCtrl := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/agy/send", bytes.NewReader(bCtrl))
	rCtrl.Header.Set("Authorization", "Bearer desktop-web-secret-token")
	recCtrl := httptest.NewRecorder()
	mux.ServeHTTP(recCtrl, rCtrl)
	if recCtrl.Code != http.StatusForbidden {
		t.Fatalf("P1-2 VIOLATION: expected 403 for non-human loopback Bearer control frame while voice lock active, got %d", recCtrl.Code)
	}
	bQ, _ := json.Marshal(map[string]any{"pid": livePID, "conversation_id": convID, "text": "sneak queue"})
	rQ := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/agy/queue", bytes.NewReader(bQ))
	rQ.Header.Set("Authorization", "Bearer desktop-web-secret-token")
	recQ := httptest.NewRecorder()
	mux.ServeHTTP(recQ, rQ)
	if recQ.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for loopback Bearer POST /api/agy/queue while voice lock active, got %d", recQ.Code)
	}
	bSteer, _ := json.Marshal(map[string]any{"pid": livePID, "conversation_id": convID, "text": "sneak steer", "steer_now": true})
	rSteer := httptest.NewRequest(http.MethodPut, "http://127.0.0.1:7681/api/agy/queue", bytes.NewReader(bSteer))
	rSteer.Header.Set("Authorization", "Bearer desktop-web-secret-token")
	recSteer := httptest.NewRecorder()
	mux.ServeHTTP(recSteer, rSteer)
	if recSteer.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for loopback Bearer PUT /api/agy/queue steer_now while voice lock active, got %d", recSteer.Code)
	}
	if st, _ := ReadVoiceReadOnlyTurn(livePID); st == nil {
		t.Fatal("blocked control/queue attempts MUST NOT clear active voice-readonly-turn lock!")
	}

	// 2. Peer agent providing source_wt_pid sending ordinary text MUST NOT strip voice-readonly-turn!
	b2, _ := json.Marshal(map[string]any{"pid": livePID, "conversation_id": convID, "source_wt_pid": livePID + 100, "text": "[NOTE] status"})
	r2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/agy/send", bytes.NewReader(b2))
	r2.Header.Set("Authorization", "Bearer desktop-web-secret-token")
	r2.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, r2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 for identified peer note, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if st, _ := ReadVoiceReadOnlyTurn(livePID); st == nil {
		t.Fatal("peer agent ordinary text send MUST NOT clear active voice-readonly-turn lock!")
	}

	// 3. Desktop browser carrying valid wt_mirror_token cookie (WITHOUT ui_ticket / iflyterm_ui_sid,
	// NO Authorization, NO X-IFlyTerm-Client) MUST queue with PeerQueued==false and succeed on human takeover!
	bBrowserQ, _ := json.Marshal(map[string]any{"pid": livePID, "conversation_id": convID, "text": "桌面浏览器正常排队"})
	rBrowserQ := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/agy/queue", bytes.NewReader(bBrowserQ))
	rBrowserQ.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: "desktop-web-secret-token"})
	recBrowserQ := httptest.NewRecorder()
	mux.ServeHTTP(recBrowserQ, rBrowserQ)
	if recBrowserQ.Code != http.StatusOK {
		t.Fatalf("P0-1: desktop browser cookie queue MUST succeed, got %d: %s", recBrowserQ.Code, recBrowserQ.Body.String())
	}
	if qItems := mgr.queues.List(convID, livePID); len(qItems) != 1 || qItems[0].PeerQueued {
		t.Fatalf("P0-1: desktop browser queue item MUST have PeerQueued==false, got %+v", qItems)
	}
	mgr.queues.Clear(convID, livePID)

	b3, _ := json.Marshal(map[string]any{"pid": livePID, "conversation_id": convID, "text": "桌面浏览器人工接管"})
	r3 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/agy/send", bytes.NewReader(b3))
	r3.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: "desktop-web-secret-token"})
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, r3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 for desktop browser takeover, got %d: %s", rec3.Code, rec3.Body.String())
	}
	if st, _ := ReadVoiceReadOnlyTurn(livePID); st != nil {
		t.Fatalf("desktop browser takeover MUST clear voice-readonly-turn lock, got %+v", st)
	}

	// 4. MCP toolDiagServerLogs MUST redact Bearer, sk-, ghp_, Cookie, X-Hook-Token, JWT, AKIA, tskey-auth, Admin-Token, UI-Nonce.
	logPath := filepath.Join(stateRootDir(), "web-daemon.log")
	_ = os.MkdirAll(stateRootDir(), 0o700)
	_ = os.WriteFile(logPath, []byte(
		"Authorization: Bearer supersecret_bearer_token_123456\n"+
			"openai=sk-proj-abcdefghijklmnopqrstuvwxyz123456\n"+
			"github=ghp_1234567890abcdefghijklmnopqrstuvwxyz\n"+
			"Cookie: wt_mirror_token=cookie_secret_987654321\n"+
			"X-Hook-Token: hook_secret_abcdef1234567890\n"+
			"jwt=eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c\n"+
			"aws=AKIAIOSFODNN7EXAMPLE\n"+
			"ts=tskey-auth-k123456CNTRL-abcdefghijklmnop\n"+
			"X-IFlyTerm-Admin-Token: admin_super_secret_000111222\n"+
			"X-IFlyTerm-UI-Nonce: nonce_super_secret_333444555\n",
	), 0o600)
	diagOut := toolDiagServerLogs("http://127.0.0.1:1", 50)
	for _, leak := range []string{
		"supersecret_bearer_token_123456",
		"sk-proj-abcdefghijklmnopqrstuvwxyz123456",
		"ghp_1234567890abcdefghijklmnopqrstuvwxyz",
		"cookie_secret_987654321",
		"hook_secret_abcdef1234567890",
		"SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
		"AKIAIOSFODNN7EXAMPLE",
		"tskey-auth-k123456CNTRL-abcdefghijklmnop",
		"admin_super_secret_000111222",
		"nonce_super_secret_333444555",
	} {
		if strings.Contains(diagOut, leak) {
			t.Fatalf("toolDiagServerLogs leaked secret %q in output:\n%s", leak, diagOut)
		}
	}
}

func TestW1A_HostMetricsEndpointAnd2sCache(t *testing.T) {
	var curTimeMu sync.Mutex
	curTime := time.Date(2027, 1, 1, 3, 0, 0, 0, time.UTC)
	var sampleCalls atomic.Int32

	collector := &hostMetricsCollector{
		cacheTTL: 2 * time.Second,
		nowFn: func() time.Time {
			curTimeMu.Lock()
			defer curTimeMu.Unlock()
			return curTime
		},
		sampleFn: func(ctx context.Context) (hostMetricsSample, error) {
			sampleCalls.Add(1)
			time.Sleep(15 * time.Millisecond)
			curTimeMu.Lock()
			ts := curTime
			curTimeMu.Unlock()
			return hostMetricsSample{
				CPUPercent:    24.34,
				MemUsedBytes:  16 * 1024 * 1024 * 1024,
				MemTotalBytes: 32 * 1024 * 1024 * 1024,
				UptimeSec:     86400,
				SampledAt:     ts,
			}, nil
		},
	}

	mux := http.NewServeMux()
	registerHostMetricsRouteWithCollector(mux, func(http.ResponseWriter, *http.Request) bool { return true }, collector, func() int { return 4 })

	// 1. Concurrent bursts hit singleflight + 2s cache -> exactly 1 sample call!
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/host/metrics", nil))
			if rec.Code != http.StatusOK {
				t.Errorf("expected 200, got %d", rec.Code)
				return
			}
			var got HostMetricsResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Errorf("decode failed: %v", err)
				return
			}
			if !got.OK || got.HostOS != runtime.GOOS || got.Arch != runtime.GOARCH ||
				got.CPUCores <= 0 || got.CPUPercent != 24.3 || got.MemPercent != 50.0 ||
				got.MemTotalBytes != 32*1024*1024*1024 || got.UptimeSec != 86400 ||
				got.LiveSessionsCount != 4 || got.SampledAtMs <= 0 {
				t.Errorf("unexpected metrics payload: %+v", got)
			}
		}()
	}
	wg.Wait()
	if got := sampleCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 sample call under singleflight + 2s cache, got %d", got)
	}

	// 2. Advancing clock past 2s TTL triggers fresh sample.
	curTimeMu.Lock()
	curTime = curTime.Add(2500 * time.Millisecond)
	curTimeMu.Unlock()
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/host/metrics", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 after TTL, got %d", rec2.Code)
	}
	if got := sampleCalls.Load(); got != 2 {
		t.Fatalf("expected 2nd sample call after 2s TTL, got %d", got)
	}

	// 3. Sampling error MUST NOT leak raw OS error string to HTTP response (P2-2).
	errCollector := &hostMetricsCollector{
		cacheTTL: 2 * time.Second,
		sampleFn: func(ctx context.Context) (hostMetricsSample, error) {
			return hostMetricsSample{}, os.ErrPermission
		},
	}
	errMux := http.NewServeMux()
	registerHostMetricsRouteWithCollector(errMux, func(http.ResponseWriter, *http.Request) bool { return true }, errCollector, nil)
	errRec := httptest.NewRecorder()
	errMux.ServeHTTP(errRec, httptest.NewRequest(http.MethodGet, "/api/host/metrics", nil))
	if errRec.Code != http.StatusInternalServerError || strings.Contains(strings.ToLower(errRec.Body.String()), "permission") {
		t.Fatalf("P2-2: expected sanitized 500 error without raw OS error, got %d: %s", errRec.Code, errRec.Body.String())
	}

	// 4. Real OS sampler smoke test (verifies real Win/Linux/Darwin implementation returns sane values).
	liveCollector := newHostMetricsCollector()
	liveResp, err := liveCollector.Collect(t.Context(), 2)
	if err != nil {
		t.Fatalf("live OS host metrics sample failed: %v", err)
	}
	if !liveResp.OK || liveResp.CPUCores <= 0 || liveResp.MemTotalBytes == 0 || liveResp.CPUPercent < 0 || liveResp.CPUPercent > 100 || liveResp.MemPercent < 0 || liveResp.MemPercent > 100 {
		t.Fatalf("unexpected live OS metrics: %+v", liveResp)
	}
}
