package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseMonitorHistoryLimit(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 5},
		{"   ", 5},
		{"1", 1},
		{"5", 5},
		{"15", 15},
		{"200", 200},
		{"201", 200},
		{"9999", 200},
		{"0", 0},
		{"-1", 0},
		{"all", 0},
		{"ALL", 0},
		{" All ", 0},
		{"abc", 5},
		{"-2", 5},
		{"-99", 5},
	}
	for _, tc := range cases {
		if got := parseMonitorHistoryLimit(tc.in); got != tc.want {
			t.Fatalf("parseMonitorHistoryLimit(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestMonitorEndpointLazyPaginationSubagentsAndTasks(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	rootID := "10000000-0000-4000-8000-000000000001"
	now := time.Now().UTC().Truncate(time.Second)

	writeTranscript := func(id string, lines []string, mod time.Time) {
		dir := filepath.Join(tmp, "brain", id, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", id, err)
		}
		tp := filepath.Join(dir, "transcript.jsonl")
		if err := os.WriteFile(tp, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", id, err)
		}
		_ = os.Chtimes(tp, mod, mod)
	}

	// Prepare 12 completed historical subagents (all > 5m old) + 2 running subagents (< 15s old),
	// AND 12 completed background tasks + 2 running background tasks in the root transcript.
	var rootLines []string
	step := 0
	t0 := now.Add(-60 * time.Minute)
	rootLines = append(rootLines,
		fmt.Sprintf(`{"step_index":%d,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"%s","content":"<USER_REQUEST>\n验证监控抽屉懒加载分页\n</USER_REQUEST>"}`, step, t0.Format(time.RFC3339)),
	)
	step++

	histSubIDs := make([]string, 12) // index 0 = oldest, index 11 = newest
	for i := 0; i < 12; i++ {
		subID := fmt.Sprintf("20000000-0000-4000-8000-%012d", i+1)
		histSubIDs[i] = subID
		created := now.Add(-time.Duration(55-i*4) * time.Minute)
		doneAt := created.Add(30 * time.Second)

		rootLines = append(rootLines,
			fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s","model":"gemini-4-neon-high","tool_calls":[{"name":"invoke_subagent","args":{"Role":"HistSub-%02d","TypeName":"research","Prompt":"Analyze part %02d"}}]}`, step, created.Format(time.RFC3339), i+1, i+1),
		)
		step++
		rootLines = append(rootLines,
			fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"%s","content":"Created the following subagent:\n{\n  \"conversationId\": \"%s\"\n}"}`, step, created.Add(1*time.Second).Format(time.RFC3339), subID),
		)
		step++

		writeTranscript(subID, []string{
			fmt.Sprintf(`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"%s","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=Analyze part %02d\n</SYSTEM_MESSAGE>"}`, created.Format(time.RFC3339), created.Format(time.RFC3339), rootID, i+1),
			fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s","model":"gemini-4-neon-high","content":"Historical subagent %02d finished cleanly"}`, doneAt.Format(time.RFC3339), i+1),
		}, doneAt)
	}

	runningSubIDs := []string{
		"30000000-0000-4000-8000-000000000001",
		"30000000-0000-4000-8000-000000000002",
	}
	for i, subID := range runningSubIDs {
		created := now.Add(-time.Duration(20-i*5) * time.Second)
		rootLines = append(rootLines,
			fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s","model":"gemini-4-neon-high","tool_calls":[{"name":"invoke_subagent","args":{"Role":"RunSub-%02d","TypeName":"self","Prompt":"Active job %02d"}}]}`, step, created.Format(time.RFC3339), i+1, i+1),
		)
		step++
		rootLines = append(rootLines,
			fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"%s","content":"Created the following subagent:\n{\n  \"conversationId\": \"%s\"\n}"}`, step, created.Add(1*time.Second).Format(time.RFC3339), subID),
		)
		step++

		writeTranscript(subID, []string{
			fmt.Sprintf(`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"%s","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=Active job %02d\n</SYSTEM_MESSAGE>"}`, created.Format(time.RFC3339), created.Format(time.RFC3339), rootID, i+1),
			fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"%s","model":"gemini-4-neon-high","tool_calls":[{"name":"read_file","args":{"Path":"server/agy_monitor.go"}}]}`, now.Add(-5*time.Second).Format(time.RFC3339)),
		}, now.Add(-5*time.Second))
	}

	// Prepare 12 completed historical tasks + 2 running background tasks with log files inside brain/<rootID>/.system_generated/tasks/.
	tasksDir := filepath.Join(tmp, "brain", rootID, ".system_generated", "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatalf("mkdir tasksDir: %v", err)
	}
	histTaskIDs := make([]string, 12) // index 0 = oldest, index 11 = newest
	for i := 0; i < 12; i++ {
		tid := fmt.Sprintf("task-%d", 101+i)
		histTaskIDs[i] = tid
		started := now.Add(-time.Duration(50-i*3) * time.Minute)
		finished := started.Add(15 * time.Second)
		logPath := filepath.Join(tasksDir, tid+".log")
		_ = os.WriteFile(logPath, []byte(fmt.Sprintf("completed output for %s\n", tid)), 0o644)
		_ = os.Chtimes(logPath, finished, finished)

		rootLines = append(rootLines,
			fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s","model":"gemini-4-neon-high","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo %s","toolSummary":"HistTask %02d"}}]}`, step, started.Format(time.RFC3339), tid, i+1),
		)
		step++
		rootLines = append(rootLines,
			fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"%s","content":"Tool is running as a background task with task id: %s/%s\nTask logs are available at: file:///%s"}`, step, started.Add(1*time.Second).Format(time.RFC3339), rootID, tid, filepath.ToSlash(logPath)),
		)
		step++
		rootLines = append(rootLines,
			fmt.Sprintf(`{"step_index":%d,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"%s","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/%s priority=MESSAGE_PRIORITY_HIGH content=Task id \"%s/%s\" finished with result:\nDuration: 15s\nCommand exited with code 0.\n</SYSTEM_MESSAGE>"}`, step, finished.Format(time.RFC3339), finished.Format(time.RFC3339), rootID, tid, rootID, tid),
		)
		step++
	}

	runningTaskIDs := []string{"task-201", "task-202"}
	for i, tid := range runningTaskIDs {
		started := now.Add(-time.Duration(25-i*5) * time.Second)
		logPath := filepath.Join(tasksDir, tid+".log")
		_ = os.WriteFile(logPath, []byte(fmt.Sprintf("running output for %s\n", tid)), 0o644)
		_ = os.Chtimes(logPath, now.Add(-3*time.Second), now.Add(-3*time.Second))

		rootLines = append(rootLines,
			fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s","model":"gemini-4-neon-high","tool_calls":[{"name":"run_command","args":{"CommandLine":"winbuild go test ./...","toolSummary":"RunTask %02d"}}]}`, step, started.Format(time.RFC3339), i+1),
		)
		step++
		rootLines = append(rootLines,
			fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"%s","content":"Tool is running as a background task with task id: %s/%s\nTask logs are available at: file:///%s"}`, step, started.Add(1*time.Second).Format(time.RFC3339), rootID, tid, filepath.ToSlash(logPath)),
		)
		step++
	}

	writeTranscript(rootID, rootLines, now)

	// Install race-safe atomic disk I/O tracking hooks (P1-1) to prove truncated historical subagents & tasks
	// are NOT deeply parsed/statted!
	var hookMu sync.Mutex
	parsedSubIDs := make(map[string]int)
	stattedTaskIDs := make(map[string]int)
	subHook := func(convID string) {
		hookMu.Lock()
		parsedSubIDs[convID]++
		hookMu.Unlock()
	}
	taskHook := func(taskID string) {
		hookMu.Lock()
		stattedTaskIDs[taskID]++
		hookMu.Unlock()
	}
	prevSubHook := onSideThreadFullParseForTest.Swap(&subHook)
	prevTaskHook := onFinishedTaskLogStatForTest.Swap(&taskHook)
	t.Cleanup(func() {
		onSideThreadFullParseForTest.Store(prevSubHook)
		onFinishedTaskLogStatForTest.Store(prevTaskHook)
	})

	rootCtx, cancelRoot := context.WithCancel(context.Background())
	defer cancelRoot()
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(rootCtx, mux, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "" })

	type monitorResp struct {
		Sessions                []AgySessionEntry `json:"sessions"`
		SubagentsHistoryTotal   int               `json:"subagents_history_total"`
		SubagentsHistoryShown   int               `json:"subagents_history_shown"`
		SubagentsHistoryHasMore bool              `json:"subagents_history_has_more"`
		SubagentsHistoryLimit   int               `json:"subagents_history_limit"`
		Context                 AgyContextStats   `json:"context"`
		Tasks                   []AgyBgTask       `json:"tasks"`
		TasksHistoryTotal       int               `json:"tasks_history_total"`
		TasksHistoryShown       int               `json:"tasks_history_shown"`
		TasksHistoryHasMore     bool              `json:"tasks_history_has_more"`
		TasksHistoryLimit       int               `json:"tasks_history_limit"`
	}

	fetchMonitor := func(query string) monitorResp {
		t.Helper()
		url := "/api/agy/monitor?conversation_id=" + rootID
		if query != "" {
			url += "&" + query
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d: %s", url, rec.Code, rec.Body.String())
		}
		var out monitorResp
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode monitor json: %v", err)
		}
		return out
	}

	// 1. Default request (no limit params -> default 5):
	//    - Sessions: 1 main + 2 running + 5 newest completed = 8 total (history_total=12, shown=5, has_more=true, limit=5)
	//    - Tasks: 2 running + 5 newest completed = 7 total (history_total=12, shown=5, has_more=true, limit=5)
	rDef := fetchMonitor("")
	if len(rDef.Sessions) != 8 {
		t.Fatalf("default sessions len=%d, want 8 (1 main + 2 running + 5 history)", len(rDef.Sessions))
	}
	if rDef.SubagentsHistoryTotal != 12 || rDef.SubagentsHistoryShown != 5 || !rDef.SubagentsHistoryHasMore || rDef.SubagentsHistoryLimit != 5 {
		t.Fatalf("unexpected default subagent pagination meta: total=%d shown=%d has_more=%v limit=%d",
			rDef.SubagentsHistoryTotal, rDef.SubagentsHistoryShown, rDef.SubagentsHistoryHasMore, rDef.SubagentsHistoryLimit)
	}
	if rDef.Context.SubagentCount != 14 {
		t.Fatalf("expected full context.subagent_count=14 unaffected by pagination, got %d", rDef.Context.SubagentCount)
	}
	// Verify main first, then 2 running, then 5 newest completed (HistSub-12 down to HistSub-08).
	if rDef.Sessions[0].Kind != "main" {
		t.Fatalf("sessions[0] must be main, got %+v", rDef.Sessions[0])
	}
	if rDef.Sessions[1].Status != "running" || rDef.Sessions[2].Status != "running" {
		t.Fatalf("sessions[1..2] must be both running subagents, got %+v %+v", rDef.Sessions[1], rDef.Sessions[2])
	}
	for i := 0; i < 5; i++ {
		wantID := histSubIDs[11-i]
		if rDef.Sessions[3+i].ConversationID != wantID {
			t.Fatalf("sessions[%d] = %s, want newest completed %s", 3+i, rDef.Sessions[3+i].ConversationID, wantID)
		}
	}

	// Verify TRUE I/O skipping: the 7 older truncated subagents (histSubIDs[0..6]) were NEVER full-parsed!
	hookMu.Lock()
	for i := 0; i < 7; i++ {
		if n := parsedSubIDs[histSubIDs[i]]; n != 0 {
			hookMu.Unlock()
			t.Fatalf("truncated historical subagent %s should skip full transcript parse, but parsed %d times!", histSubIDs[i], n)
		}
	}
	hookMu.Unlock()

	// Verify default tasks pagination & TRUE log stat skipping!
	if len(rDef.Tasks) != 7 {
		t.Fatalf("default tasks len=%d, want 7 (2 running + 5 history)", len(rDef.Tasks))
	}
	if rDef.TasksHistoryTotal != 12 || rDef.TasksHistoryShown != 5 || !rDef.TasksHistoryHasMore || rDef.TasksHistoryLimit != 5 {
		t.Fatalf("unexpected default task pagination meta: total=%d shown=%d has_more=%v limit=%d",
			rDef.TasksHistoryTotal, rDef.TasksHistoryShown, rDef.TasksHistoryHasMore, rDef.TasksHistoryLimit)
	}
	if rDef.Tasks[0].Status != "running" || rDef.Tasks[1].Status != "running" {
		t.Fatalf("tasks[0..1] must be running tasks, got %+v %+v", rDef.Tasks[0], rDef.Tasks[1])
	}
	for i := 0; i < 5; i++ {
		wantTID := histTaskIDs[11-i]
		if rDef.Tasks[2+i].TaskID != wantTID {
			t.Fatalf("tasks[%d] = %s, want newest completed %s", 2+i, rDef.Tasks[2+i].TaskID, wantTID)
		}
		if rDef.Tasks[2+i].LogBytes <= 0 {
			t.Fatalf("shown historical task %s should have lazy-statted LogBytes > 0", wantTID)
		}
	}
	hookMu.Lock()
	for i := 0; i < 7; i++ {
		if n := stattedTaskIDs[histTaskIDs[i]]; n != 0 {
			hookMu.Unlock()
			t.Fatalf("truncated historical task %s should skip os.Stat, but statted %d times!", histTaskIDs[i], n)
		}
	}
	hookMu.Unlock()

	// 2. Incremental load-more: limit=10 -> returns 10 history items (has_more=true), does NOT hit stale 5-item cache,
	//    and ONLY parses the newly revealed 5 older subagents while the oldest 2 STILL skip full parse!
	r10 := fetchMonitor("subagent_history_limit=10&task_history_limit=10")
	if len(r10.Sessions) != 13 || r10.SubagentsHistoryTotal != 12 || r10.SubagentsHistoryShown != 10 || !r10.SubagentsHistoryHasMore || r10.SubagentsHistoryLimit != 10 {
		t.Fatalf("unexpected limit=10 subagent page: len=%d total=%d shown=%d has_more=%v limit=%d",
			len(r10.Sessions), r10.SubagentsHistoryTotal, r10.SubagentsHistoryShown, r10.SubagentsHistoryHasMore, r10.SubagentsHistoryLimit)
	}
	if len(r10.Tasks) != 12 || r10.TasksHistoryTotal != 12 || r10.TasksHistoryShown != 10 || !r10.TasksHistoryHasMore || r10.TasksHistoryLimit != 10 {
		t.Fatalf("unexpected limit=10 task page: len=%d total=%d shown=%d has_more=%v limit=%d",
			len(r10.Tasks), r10.TasksHistoryTotal, r10.TasksHistoryShown, r10.TasksHistoryHasMore, r10.TasksHistoryLimit)
	}
	hookMu.Lock()
	for i := 0; i < 2; i++ {
		if n := parsedSubIDs[histSubIDs[i]]; n != 0 {
			hookMu.Unlock()
			t.Fatalf("oldest 2 subagents (%s) must still skip full parse at limit=10, got %d", histSubIDs[i], n)
		}
	}
	// Previously parsed top 5 subagents should be served from sideByConv cache (parse count stays 1, not 2!).
	for i := 7; i < 12; i++ {
		if n := parsedSubIDs[histSubIDs[i]]; n != 1 {
			hookMu.Unlock()
			t.Fatalf("previously shown subagent %s should reuse RAM cache on limit=10, got %d parses", histSubIDs[i], n)
		}
	}
	hookMu.Unlock()

	// 3. Load all via limit=20, limit=all, limit=0, limit=-1 -> all 12 history items, has_more=false!
	for _, q := range []string{
		"subagent_history_limit=20&task_history_limit=20",
		"subagent_history_limit=all&task_history_limit=all",
		"subagent_history_limit=0&task_history_limit=0",
		"subagent_history_limit=-1&task_history_limit=-1",
	} {
		rAll := fetchMonitor(q)
		if len(rAll.Sessions) != 15 || rAll.SubagentsHistoryTotal != 12 || rAll.SubagentsHistoryShown != 12 || rAll.SubagentsHistoryHasMore {
			t.Fatalf("query %q unexpected subagent all-page: len=%d total=%d shown=%d has_more=%v",
				q, len(rAll.Sessions), rAll.SubagentsHistoryTotal, rAll.SubagentsHistoryShown, rAll.SubagentsHistoryHasMore)
		}
		if len(rAll.Tasks) != 14 || rAll.TasksHistoryTotal != 12 || rAll.TasksHistoryShown != 12 || rAll.TasksHistoryHasMore {
			t.Fatalf("query %q unexpected task all-page: len=%d total=%d shown=%d has_more=%v",
				q, len(rAll.Tasks), rAll.TasksHistoryTotal, rAll.TasksHistoryShown, rAll.TasksHistoryHasMore)
		}
	}

	// 4. Invalid / boundary parameters safely fall back to default 5 (or clamp to 200).
	rInvalid := fetchMonitor("subagent_history_limit=notanumber&task_history_limit=-5")
	if rInvalid.SubagentsHistoryLimit != 5 || rInvalid.SubagentsHistoryShown != 5 || !rInvalid.SubagentsHistoryHasMore {
		t.Fatalf("invalid subagent_history_limit should fallback to 5, got limit=%d shown=%d has_more=%v",
			rInvalid.SubagentsHistoryLimit, rInvalid.SubagentsHistoryShown, rInvalid.SubagentsHistoryHasMore)
	}
	if rInvalid.TasksHistoryLimit != 5 || rInvalid.TasksHistoryShown != 5 || !rInvalid.TasksHistoryHasMore {
		t.Fatalf("invalid task_history_limit should fallback to 5, got limit=%d shown=%d has_more=%v",
			rInvalid.TasksHistoryLimit, rInvalid.TasksHistoryShown, rInvalid.TasksHistoryHasMore)
	}
	rClamped := fetchMonitor("subagent_history_limit=999&task_history_limit=999")
	if rClamped.SubagentsHistoryLimit != 200 || rClamped.TasksHistoryLimit != 200 {
		t.Fatalf("expected >200 clamped to 200, got sub=%d task=%d", rClamped.SubagentsHistoryLimit, rClamped.TasksHistoryLimit)
	}

	// 5. Verify P2-2 finished task log stat RAM cache: repeated poll at limit=10 MUST NOT re-stat already cached tasks!
	hookMu.Lock()
	prevStatCount12 := stattedTaskIDs[histTaskIDs[11]]
	hookMu.Unlock()
	_ = fetchMonitor("subagent_history_limit=10&task_history_limit=10")
	hookMu.Lock()
	afterStatCount12 := stattedTaskIDs[histTaskIDs[11]]
	hookMu.Unlock()
	if afterStatCount12 != prevStatCount12 {
		t.Fatalf("P2-2: expected finished task %s log stat to be served from RAM cache on repeat poll, count %d -> %d",
			histTaskIDs[11], prevStatCount12, afterStatCount12)
	}

	// 6. Verify P2-4 ActiveTitle fallback when viewing an older historical subagent outside limit=5 window!
	recOldSub := httptest.NewRecorder()
	mux.ServeHTTP(recOldSub, httptest.NewRequest(http.MethodGet, "/api/agy/monitor?conversation_id="+histSubIDs[0]+"&root_conversation_id="+rootID+"&subagent_history_limit=5", nil))
	if recOldSub.Code != http.StatusOK {
		t.Fatalf("GET monitor for older subagent returned %d", recOldSub.Code)
	}
	var oldSubResp monitorResp
	if err := json.Unmarshal(recOldSub.Body.Bytes(), &oldSubResp); err != nil {
		t.Fatalf("decode oldSubResp: %v", err)
	}
	if oldSubResp.Context.ActiveTitle != "HistSub-01" {
		t.Fatalf("P2-4: expected ActiveTitle fallback 'HistSub-01' for subagent outside limit=5, got %q", oldSubResp.Context.ActiveTitle)
	}

	// 7. Verify P1-1 concurrent multi-goroutine requests with mixed limit=5 / 10 / all under -race!
	var wg sync.WaitGroup
	queries := []string{"", "subagent_history_limit=10&task_history_limit=10", "subagent_history_limit=all&task_history_limit=all"}
	for g := 0; g < 9; g++ {
		q := queries[g%len(queries)]
		wg.Add(1)
		go func(qs string) {
			defer wg.Done()
			for k := 0; k < 4; k++ {
				got := fetchMonitor(qs)
				if got.SubagentsHistoryTotal != 12 || got.TasksHistoryTotal != 12 {
					t.Errorf("concurrent query %q got wrong totals sub=%d task=%d", qs, got.SubagentsHistoryTotal, got.TasksHistoryTotal)
				}
			}
		}(q)
	}
	wg.Wait()

	// 8. Verify activity counters used by AgyTabSummary & voice inspect_session_state remain 100% exact!
	_, _, runTasks, runSubs, _ := mgr.telemetry.getActivitySummaryWithTimers(rootID)
	if runTasks != 2 || runSubs != 2 {
		t.Fatalf("expected exact running_tasks=2 running_subagents=2 unaffected by pagination, got tasks=%d subs=%d", runTasks, runSubs)
	}
}

func TestMonitorPaginationOver200CapHasMoreFalseAndHeaderErrorNotCached(t *testing.T) {
	// 1. P1-2: >200 historical tasks with limit=0 ("all") OR limit=200 MUST report has_more=false
	//    so frontend "load more" button never loops infinitely!
	ts := newTelemetryStore()
	now := time.Now().UTC()
	var tasks []AgyBgTask
	for i := 0; i < 205; i++ {
		tasks = append(tasks, AgyBgTask{
			TaskID:    fmt.Sprintf("task-%d", 1000+i),
			Status:    "done",
			StartedAt: now.Add(-time.Duration(300-i) * time.Minute).Format(time.RFC3339),
			UpdatedAt: now.Add(-time.Duration(300-i) * time.Minute).Format(time.RFC3339),
		})
	}

	pAll := ts.paginateMonitorTasks(tasks, 0)
	if pAll.HistoryTotal != 205 || pAll.HistoryShown != 200 || pAll.HistoryHasMore {
		t.Fatalf("P1-2 (all): expected total=205 shown=200 has_more=false, got total=%d shown=%d has_more=%v",
			pAll.HistoryTotal, pAll.HistoryShown, pAll.HistoryHasMore)
	}
	p200 := ts.paginateMonitorTasks(tasks, 200)
	if p200.HistoryTotal != 205 || p200.HistoryShown != 200 || p200.HistoryHasMore {
		t.Fatalf("P1-2 (limit=200): expected total=205 shown=200 has_more=false, got total=%d shown=%d has_more=%v",
			p200.HistoryTotal, p200.HistoryShown, p200.HistoryHasMore)
	}
	p50 := ts.paginateMonitorTasks(tasks, 50)
	if p50.HistoryTotal != 205 || p50.HistoryShown != 50 || !p50.HistoryHasMore {
		t.Fatalf("P1-2 (limit=50): expected total=205 shown=50 has_more=true, got total=%d shown=%d has_more=%v",
			p50.HistoryTotal, p50.HistoryShown, p50.HistoryHasMore)
	}

	// 2. P2-3: peekSideThreadHeader on empty/unparseable file MUST NOT poison sideByConv/sideHeaderByConv cache with "main"!
	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)
	badSubID := "99999999-9999-4999-8999-999999999999"
	dir := filepath.Join(tmp, "brain", badSubID, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	tp := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(tp, []byte("not-json-partial-line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(tp)
	if err != nil {
		t.Fatal(err)
	}
	_ = ts.peekSideThreadHeader(badSubID, fi)
	ts.mu.RLock()
	_, inHdrCache := ts.sideHeaderByConv[badSubID]
	_, inFullCache := ts.sideByConv[badSubID]
	ts.mu.RUnlock()
	if inHdrCache || inFullCache {
		t.Fatalf("P2-3: unparseable transcript must NOT be cached as 'main' (hdr=%v full=%v)", inHdrCache, inFullCache)
	}
}
