package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAgyQueueStorePersistenceMigrationAndIdempotency(t *testing.T) {
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "agy-queues.json")
	store := newAgyQueueStore(storePath)

	// 1. Enqueue on blank tab (pid-only) with explicit client_id; duplicate enqueue is idempotent.
	it1, list1, err := store.Enqueue("", 12345, "first task", "cli-1")
	if err != nil || it1.ID != "cli-1" || len(list1) != 1 {
		t.Fatalf("enqueue 1 failed: err=%v item=%+v list=%+v", err, it1, list1)
	}
	_, listDup, err := store.Enqueue("", 12345, "first task duplicate", "cli-1")
	if err != nil || len(listDup) != 1 || listDup[0].Text != "first task" {
		t.Fatalf("duplicate client_id should be idempotent, got err=%v list=%+v", err, listDup)
	}
	_, _, err = store.Enqueue("", 12345, "second task", "cli-2")
	if err != nil {
		t.Fatalf("enqueue 2 failed: %v", err)
	}

	// 2. Migrate pid queue seamlessly when conversation_id is assigned.
	convID := "3e11242d-77f2-4f42-8af6-cd1377bcfdd3"
	migrated := store.List(convID, 12345)
	if len(migrated) != 2 || migrated[0].ID != "cli-1" || migrated[1].ID != "cli-2" {
		t.Fatalf("expected pid queue migrated to conv, got %+v", migrated)
	}

	// 3. Reload from disk confirms persistence across daemon restarts.
	reloaded := newAgyQueueStore(storePath)
	got := reloaded.List(convID, 0)
	if len(got) != 2 || got[0].Text != "first task" || got[1].Text != "second task" {
		t.Fatalf("reloaded queue mismatch: %+v", got)
	}

	// 4. Update, Remove, ReinsertFront, Clear.
	updated, err := reloaded.Update(convID, 0, "cli-2", "second task edited")
	if err != nil || updated[1].Text != "second task edited" {
		t.Fatalf("update failed: err=%v list=%+v", err, updated)
	}
	rem, ok, afterRem := reloaded.Remove(convID, 0, "cli-1")
	if !ok || rem.ID != "cli-1" || len(afterRem) != 1 {
		t.Fatalf("remove failed: ok=%v rem=%+v after=%+v", ok, rem, afterRem)
	}
	reloaded.ReinsertFront(convID, 0, rem)
	if l := reloaded.List(convID, 0); len(l) != 2 || l[0].ID != "cli-1" {
		t.Fatalf("reinsert front failed: %+v", l)
	}
	reloaded.Clear(convID, 0)
	if l := reloaded.List(convID, 0); len(l) != 0 {
		t.Fatalf("clear failed: %+v", l)
	}
}

func TestAgyQueueDrainAutoDispatchAndRestoreOnFailure(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	origSend := queueSendPromptFn
	t.Cleanup(func() { queueSendPromptFn = origSend })

	mgr := newAgyManager()
	convID := "11111111-2222-3333-4444-555555555555"
	livePID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, err := json.Marshal(SessionFile{
		PID:       livePID,
		StartedAt: startedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionsDir(), "live-test.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})

	store := newAgyQueueStore(filepath.Join(tmp, "queues.json"))
	_, _, err = store.Enqueue(convID, livePID, "queued offline msg", "q-1")
	if err != nil {
		t.Fatal(err)
	}

	// 1. If send fails, item MUST be restored to front so no message is lost.
	failedAttempts := 0
	queueSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		failedAttempts++
		return os.ErrPermission
	}
	if n := store.DrainOnce(mgr, func(uint32) string { return "" }); n != 0 {
		t.Fatalf("expected 0 dispatched on send failure, got %d", n)
	}
	if failedAttempts != 1 {
		t.Fatalf("expected send attempt=1 on live session, got %d", failedAttempts)
	}
	if list := store.List(convID, livePID); len(list) != 1 || list[0].ID != "q-1" {
		t.Fatalf("failed dispatch must restore item to queue, got %+v", list)
	}

	// Reset backoff and test successful auto-dispatch while idle, plus grace guard preventing double-send.
	store.mu.Lock()
	delete(store.dispatch, "conv:"+convID)
	store.mu.Unlock()

	var mu sync.Mutex
	var sent []string
	queueSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		mu.Lock()
		sent = append(sent, text)
		mu.Unlock()
		return nil
	}
	_, _, err = store.Enqueue(convID, livePID, "second offline msg", "q-2")
	if err != nil {
		t.Fatal(err)
	}
	if n := store.DrainOnce(mgr, func(uint32) string { return "" }); n != 1 {
		t.Fatalf("expected 1 dispatched when idle, got %d", n)
	}
	// Immediate second drain must be blocked by cooldown/grace guard (no double-send!).
	if n := store.DrainOnce(mgr, func(uint32) string { return "" }); n != 0 {
		t.Fatalf("expected 0 dispatched during cooldown/grace window, got %d", n)
	}
	// Running title must also block dispatch even after clearing cooldown.
	store.mu.Lock()
	delete(store.dispatch, "conv:"+convID)
	store.mu.Unlock()
	if n := store.DrainOnce(mgr, func(uint32) string { return "⠋ Running..." }); n != 0 {
		t.Fatalf("expected 0 dispatched while running title active, got %d", n)
	}
	mu.Lock()
	if len(sent) != 1 || sent[0] != "queued offline msg" {
		t.Fatalf("unexpected dispatched prompts: %+v", sent)
	}
	mu.Unlock()

	// Verify bracketed paste injection sanitization on enqueue.
	_, listSan, err := store.Enqueue(convID, 0, "safe\x1b[201~text", "q-san")
	if err != nil {
		t.Fatal(err)
	}
	foundSan := false
	for _, it := range listSan {
		if it.ID == "q-san" {
			foundSan = true
			if strings.Contains(it.Text, "\x1b") {
				t.Fatalf("queued text must strip ESC sequences, got %q", it.Text)
			}
		}
	}
	if !foundSan {
		t.Fatalf("expected q-san in queue: %+v", listSan)
	}
}

func TestAgyQueueBlockedByPendingLaunchAndAuthPrompt(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	origSend := queueSendPromptFn
	t.Cleanup(func() { queueSendPromptFn = origSend })

	mgr := newAgyManager()
	convID := "22222222-3333-4444-5555-666666666666"
	livePID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, err := json.Marshal(SessionFile{PID: livePID, StartedAt: startedAt})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionsDir(), "live-gate.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})

	store := newAgyQueueStore(filepath.Join(tmp, "queues-gate.json"))
	if _, _, err := store.Enqueue(convID, livePID, "should wait for gates", "q-gate"); err != nil {
		t.Fatal(err)
	}

	var sent []string
	queueSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		sent = append(sent, text)
		return nil
	}

	// 1. Active pendingLaunch barrier must block auto-drain.
	launchDone := make(chan struct{})
	mgr.mu.Lock()
	mgr.pendingLaunch[livePID] = launchDone
	mgr.mu.Unlock()
	if n := store.DrainOnce(mgr, func(uint32) string { return "" }); n != 0 {
		t.Fatalf("expected 0 dispatched while pendingLaunch is active, got %d", n)
	}
	mgr.mu.Lock()
	delete(mgr.pendingLaunch, livePID)
	mgr.mu.Unlock()
	close(launchDone)

	// 2. Active authPrompt must block BOTH auto-drain and HTTP steer_now (without losing queued item).
	ap := mgr.authPrompts.OpenBrokerEvent(livePID, PendingAuthPrompt{
		Kind:       "pty_secret",
		Title:      "Password",
		SourceHint: "Password:",
		Fields:     []PendingAuthField{{Key: "password", Label: "密码", Kind: "password", Required: true}},
		EchoState:  "disabled",
	})
	if ap == nil {
		t.Fatal("expected auth prompt to open")
	}
	if n := store.DrainOnce(mgr, func(uint32) string { return "" }); n != 0 {
		t.Fatalf("expected 0 dispatched while authPrompt is active, got %d", n)
	}

	mux := http.NewServeMux()
	registerAgyQueueRoutes(mux, mgr, store, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "" })
	steerBody, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convID,
		"id":              "q-gate",
		"steer_now":       true,
	})
	req := httptest.NewRequest(http.MethodPut, "/api/agy/queue", bytes.NewReader(steerBody))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on steer_now during active authPrompt, got %d %s", rec.Code, rec.Body.String())
	}
	if list := store.List(convID, livePID); len(list) != 1 || list[0].ID != "q-gate" {
		t.Fatalf("queued item must remain intact when steer_now is blocked by authPrompt, got %+v", list)
	}

	// 3. Clearing authPrompt allows auto-drain to proceed cleanly.
	mgr.authPrompts.ClearBrokerEvent(livePID)
	if n := store.DrainOnce(mgr, func(uint32) string { return "" }); n != 1 {
		t.Fatalf("expected 1 dispatched once authPrompt cleared, got %d", n)
	}
	if len(sent) != 1 || sent[0] != "should wait for gates" {
		t.Fatalf("unexpected dispatched prompts: %+v", sent)
	}
}

func TestQueueBuildStatus_IdleNullAndActivePriority(t *testing.T) {
	dir := t.TempDir()
	store := newAgyQueueStore(filepath.Join(dir, "queues.json"))
	convID := "agy:11111111-2222-3333-4444-555555555555"
	const pid uint32 = 4242

	if _, _, err := store.Enqueue(convID, pid, "第二条：补齐队列状态查询单测", "q-1"); err != nil {
		t.Fatalf("enqueue failed: %v", err)
	}
	rev0 := store.Revision()
	nowMs := time.Now().UnixMilli()
	store.RecordActivePrompt(convID, pid, "act-1", "第一条：正在修音频波形问题", nowMs-5000, "queue")
	if store.Revision() <= rev0 {
		t.Fatalf("expected RecordActivePrompt to bump revision")
	}

	// Running state: returns tracked active item + pending item with position and timestamps.
	stRun := store.BuildStatus(convID, pid, stateRunning, "tool_running", []AgyChatItem{
		{Seq: 1, Role: "user", Content: "更早的一条旧输入", CreatedAt: time.UnixMilli(nowMs - 60_000).Format(time.RFC3339)},
		{Seq: 2, Role: "assistant", Content: "最近任务摘要：绝不能拿这条来充数"},
	})
	if stRun.RunState != stateRunning || stRun.PendingCount != 1 || len(stRun.PendingItems) != 1 {
		t.Fatalf("unexpected running queue status: %+v", stRun)
	}
	if stRun.InProgress == nil || stRun.InProgress.ID != "act-1" || stRun.InProgress.Source != "queue" {
		t.Fatalf("expected tracked active item act-1, got %+v", stRun.InProgress)
	}
	if stRun.PendingItems[0].Position != 1 || stRun.PendingItems[0].SubmittedAt <= 0 {
		t.Fatalf("expected pending item position=1 and submitted_at>0, got %+v", stRun.PendingItems[0])
	}

	// Newer local terminal user turn (>=2s after tracked dispatch) overrides tracked active.
	stNewer := store.BuildStatus(convID, pid, stateRunning, "", []AgyChatItem{
		{Seq: 3, Role: "user", Content: "终端里刚手敲的新需求", CreatedAt: time.UnixMilli(nowMs + 5000).Format(time.RFC3339)},
	})
	if stNewer.InProgress == nil || stNewer.InProgress.Source != "transcript" || stNewer.InProgress.Summary != "终端里刚手敲的新需求" {
		t.Fatalf("expected newer transcript user turn to override active, got %+v", stNewer.InProgress)
	}

	// Idle state MUST strictly return InProgress == nil (never infer from assistant summary).
	stIdle := store.BuildStatus(convID, pid, stateIdle, "", []AgyChatItem{
		{Seq: 4, Role: "assistant", Content: "已完成全部改动"},
	})
	if stIdle.InProgress != nil {
		t.Fatalf("expected InProgress == nil when idle, got %+v", stIdle.InProgress)
	}

	// ClearActiveByPID bumps revision and clears active even after conv migration.
	rev1 := store.Revision()
	store.ClearActiveByPID(pid)
	if store.Revision() <= rev1 {
		t.Fatalf("expected ClearActiveByPID to bump revision")
	}
	stAfterClear := store.BuildStatus(convID, pid, stateRunning, "", nil)
	if stAfterClear.InProgress != nil {
		t.Fatalf("expected InProgress == nil after ClearActiveByPID, got %+v", stAfterClear.InProgress)
	}
}
