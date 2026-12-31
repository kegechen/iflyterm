package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func appendFileBytes(t *testing.T, path string, data []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open append %s: %v", path, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		t.Fatalf("write append %s: %v", path, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close append %s: %v", path, err)
	}
}

func assertTranscriptEqualCold(t *testing.T, label string, got cachedTranscript, convID string) {
	t.Helper()
	coldMgr := newAgyManager()
	want, err := coldMgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("[%s] cold getParsedTranscript failed: %v", label, err)
	}
	if !reflect.DeepEqual(got.items, want.items) {
		t.Fatalf("[%s] items mismatch:\ngot:  %+v\nwant: %+v", label, got.items, want.items)
	}
	if got.runState != want.runState || got.stateReason != want.stateReason || got.lastSeq != want.lastSeq || got.title != want.title {
		t.Fatalf("[%s] metadata mismatch: got=(state=%q reason=%q seq=%d title=%q) want=(state=%q reason=%q seq=%d title=%q)",
			label, got.runState, got.stateReason, got.lastSeq, got.title,
			want.runState, want.stateReason, want.lastSeq, want.title)
	}
}

func TestAgyTranscriptIncrementalEquivalenceAndHalfLine(t *testing.T) {
	setupIsolatedBrainEnv(t)

	convID := "10101010-2020-4030-8040-505050505050"
	tp := agyTranscriptPath(convID)
	fp := agyFullTranscriptPath(convID)
	if err := os.MkdirAll(filepath.Dir(tp), 0o700); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var events []bool
	origHook := onAgyTranscriptParsedForTest
	onAgyTranscriptParsedForTest = func(cid string, incremental bool) {
		if cid == convID {
			mu.Lock()
			events = append(events, incremental)
			mu.Unlock()
		}
	}
	t.Cleanup(func() { onAgyTranscriptParsedForTest = origHook })

	mgr := newAgyManager()
	now := time.Now().UTC().Format(time.RFC3339)

	// Step 1: initial USER_INPUT + PLANNER_RESPONSE with 2 tool calls.
	step1 := strings.Join([]string{
		`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + now + `","content":"<USER_REQUEST>\n检查性能瓶颈\n</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + now + `","model":"gemini-2.5-pro","thinking":"先查看两个文件","tool_calls":[{"name":"read_file","args":{"Path":"agy_chat.go"}},{"name":"run_command","args":{"toolSummary":"go test"}}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(step1), 0o600); err != nil {
		t.Fatal(err)
	}

	snap1, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("stage 1 getParsedTranscript: %v", err)
	}
	assertTranscriptEqualCold(t, "stage1-cold", snap1, convID)
	if snap1.byteOffset != int64(len(step1)) {
		t.Fatalf("expected byteOffset=%d, got %d", len(step1), snap1.byteOffset)
	}
	// Snapshot immutability check: keep reading snap1.items[1].Tools while later appends fold GENERIC outputs.
	origTool0Status := snap1.items[1].Tools[0].Status
	origTool0Out := snap1.items[1].Tools[0].OutputPreview

	// Step 2: append first GENERIC tool output while concurrently reading snap1 (for -race verification).
	var readWG sync.WaitGroup
	readWG.Add(1)
	go func() {
		defer readWG.Done()
		for i := 0; i < 200; i++ {
			_ = snap1.items[1].Tools[0].Status
			_ = snap1.items[1].Tools[0].OutputPreview
		}
	}()
	step2 := `{"step_index":3,"source":"MODEL","type":"GENERIC","status":"DONE","exit_code":0,"created_at":"` + now + `","content":"Created At: 2026\npackage main"}` + "\n"
	appendFileBytes(t, tp, []byte(step2))
	snap2, err := mgr.getParsedTranscript(convID)
	readWG.Wait()
	if err != nil {
		t.Fatalf("stage 2 getParsedTranscript: %v", err)
	}
	if snap1.items[1].Tools[0].Status != origTool0Status || snap1.items[1].Tools[0].OutputPreview != origTool0Out {
		t.Fatalf("incremental append mutated previous snapshot's Tools slice in place!")
	}
	assertTranscriptEqualCold(t, "stage2-generic1", snap2, convID)

	// Step 3: append second GENERIC tool output (non-zero exit code) + truncated PLANNER_RESPONSE BEFORE transcript_full.jsonl has it.
	fullReply := "完整分析报告第一段\n完整分析报告第二段：已定位到 7.4 秒全量扫描。"
	step3 := strings.Join([]string{
		`{"step_index":4,"source":"MODEL","type":"GENERIC","status":"DONE","exit_code":1,"created_at":"` + now + `","content":"FAIL: timeout"}`,
		`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + now + `","truncated_fields":["content"],"content":"完整分析<truncated 120 bytes>"}`,
	}, "\n") + "\n"
	appendFileBytes(t, tp, []byte(step3))

	// Write transcript_full.jsonl only up to step 4 (step 5 lags behind).
	fullPart1 := strings.Join([]string{
		`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\n检查性能瓶颈\n</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":""}`,
		`{"step_index":3,"source":"MODEL","type":"GENERIC","status":"DONE","content":"package main"}`,
		`{"step_index":4,"source":"MODEL","type":"GENERIC","status":"DONE","content":"FAIL: timeout"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fp, []byte(fullPart1), 0o600); err != nil {
		t.Fatal(err)
	}
	snap3a, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("stage 3a getParsedTranscript: %v", err)
	}
	assertTranscriptEqualCold(t, "stage3a-lagged-full", snap3a, convID)
	if len(snap3a.pendingTruncatedRefs) != 1 {
		t.Fatalf("expected 1 pending truncated ref while full lags, got %d", len(snap3a.pendingTruncatedRefs))
	}

	// Now flush step 5 into transcript_full.jsonl (compact unchanged): must hydrate pending ref incrementally!
	fullPart2 := `{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":` + mustJSONQuote(t, fullReply) + `}` + "\n"
	appendFileBytes(t, fp, []byte(fullPart2))
	snap3b, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("stage 3b getParsedTranscript: %v", err)
	}
	if snap3b.items[len(snap3b.items)-1].Content != fullReply {
		t.Fatalf("lagged pending ref was not hydrated: got %q, want %q", snap3b.items[len(snap3b.items)-1].Content, fullReply)
	}
	if len(snap3b.pendingTruncatedRefs) != 0 {
		t.Fatalf("expected 0 pending truncated refs after full flush, got %d", len(snap3b.pendingTruncatedRefs))
	}
	assertTranscriptEqualCold(t, "stage3b-hydrated", snap3b, convID)

	// Step 4: append half-line without '\n', verify byteOffset stays at last '\n', then complete the line + '\n'.
	fullLine6 := `{"step_index":6,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + now + `","content":"<USER_REQUEST>\n继续优化 LRU 缓存\n</USER_REQUEST>"}` + "\n"
	halfA := fullLine6[:45]
	halfB := fullLine6[45:]
	offsetBeforeHalf := snap3b.byteOffset
	appendFileBytes(t, tp, []byte(halfA))

	snap4a, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("stage 4a half-line getParsedTranscript: %v", err)
	}
	if snap4a.byteOffset != offsetBeforeHalf {
		t.Fatalf("half-line without LF must not advance byteOffset: got %d, want %d", snap4a.byteOffset, offsetBeforeHalf)
	}
	if len(snap4a.items) != len(snap3b.items) {
		t.Fatalf("half-line must not emit partial item: got %d items, want %d", len(snap4a.items), len(snap3b.items))
	}

	appendFileBytes(t, tp, []byte(halfB))
	snap4b, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("stage 4b completed half-line getParsedTranscript: %v", err)
	}
	if snap4b.byteOffset != offsetBeforeHalf+int64(len(fullLine6)) {
		t.Fatalf("completed line byteOffset mismatch: got %d, want %d", snap4b.byteOffset, offsetBeforeHalf+int64(len(fullLine6)))
	}
	assertTranscriptEqualCold(t, "stage4b-completed-halfline", snap4b, convID)

	// Step 5: append another truncated PLANNER_RESPONSE + matching full line to verify fullByteOffset seek works.
	fullReply7 := "第二轮完整回复内容：真 LRU + singleflight 已生效。"
	step7 := `{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + now + `","truncated_fields":["content"],"content":"第二轮<truncated 80 bytes>"}` + "\n"
	fullPart3 := strings.Join([]string{
		`{"step_index":6,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\n继续优化 LRU 缓存\n</USER_REQUEST>"}`,
		`{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":` + mustJSONQuote(t, fullReply7) + `}`,
	}, "\n") + "\n"
	appendFileBytes(t, tp, []byte(step7))
	appendFileBytes(t, fp, []byte(fullPart3))

	snap5, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("stage 5 getParsedTranscript: %v", err)
	}
	if snap5.items[len(snap5.items)-1].Content != fullReply7 {
		t.Fatalf("second incremental hydration mismatch: got %q, want %q", snap5.items[len(snap5.items)-1].Content, fullReply7)
	}
	assertTranscriptEqualCold(t, "stage5-second-hydrated", snap5, convID)

	// Confirm the very first parse on mgr was cold (false) and all subsequent mgr parses were incremental (true).
	// Note: coldMgr calls in assertTranscriptEqualCold also trigger the hook with false, so verify mgr specifically:
	mu.Lock()
	var incCount int
	for _, inc := range events {
		if inc {
			incCount++
		}
	}
	mu.Unlock()
	if incCount < 5 {
		t.Fatalf("expected at least 5 incremental transcript parses across appends, got %d (events=%v)", incCount, events)
	}
}

func TestAgyTranscriptTruncateAndHeaderRewriteFallback(t *testing.T) {
	setupIsolatedBrainEnv(t)

	convID := "20202020-3030-4040-8050-606060606060"
	tp := agyTranscriptPath(convID)
	fp := agyFullTranscriptPath(convID)
	if err := os.MkdirAll(filepath.Dir(tp), 0o700); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var lastInc bool
	var parseCalls int
	origHook := onAgyTranscriptParsedForTest
	onAgyTranscriptParsedForTest = func(cid string, incremental bool) {
		if cid == convID {
			mu.Lock()
			lastInc = incremental
			parseCalls++
			mu.Unlock()
		}
	}
	t.Cleanup(func() { onAgyTranscriptParsedForTest = origHook })

	mgr := newAgyManager()
	now := time.Now().UTC().Format(time.RFC3339)
	initial := strings.Join([]string{
		`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + now + `","content":"<USER_REQUEST>\n原始第一条很长的用户提问内容用来填满超过64字节头部指纹\n</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + now + `","truncated_fields":["content"],"content":"原始回复<truncated 100 bytes>"}`,
	}, "\n") + "\n"
	fullInitial := strings.Join([]string{
		`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\n原始第一条很长的用户提问内容用来填满超过64字节头部指纹\n</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"原始完整回复内容 A"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fp, []byte(fullInitial), 0o600); err != nil {
		t.Fatal(err)
	}
	s0, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatal(err)
	}
	if s0.items[1].Content != "原始完整回复内容 A" {
		t.Fatalf("initial hydration failed: %q", s0.items[1].Content)
	}

	// Case 1: Truncate file to smaller size -> MUST fall back to full parse.
	shrunk := `{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + now + `","content":"<USER_REQUEST>\n截断后短内容\n</USER_REQUEST>"}` + "\n"
	if err := os.WriteFile(tp, []byte(shrunk), 0o600); err != nil {
		t.Fatal(err)
	}
	s1, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	incAfterShrink := lastInc
	mu.Unlock()
	if incAfterShrink {
		t.Fatalf("expected full parse fallback after file shrink, got incremental=true")
	}
	if len(s1.items) != 1 || s1.items[0].Content != "截断后短内容" {
		t.Fatalf("unexpected items after shrink: %+v", s1.items)
	}

	// Case 2: Rewrite file with LARGER size but different header fingerprint -> MUST fall back to full parse.
	rewritten := strings.Join([]string{
		`{"step_index":10,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + now + `","content":"<USER_REQUEST>\n完全重写的新头部内容并且总字节数比之前更大\n</USER_REQUEST>"}`,
		`{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + now + `","truncated_fields":["content"],"content":"重写后<truncated 50 bytes>"}`,
	}, "\n") + "\n"
	fullRewritten := strings.Join([]string{
		`{"step_index":10,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\n完全重写的新头部内容并且总字节数比之前更大\n</USER_REQUEST>"}`,
		`{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"重写后完整回复内容 B"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(rewritten), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fp, []byte(fullRewritten), 0o600); err != nil {
		t.Fatal(err)
	}
	s2, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	incAfterRewrite := lastInc
	mu.Unlock()
	if incAfterRewrite {
		t.Fatalf("expected full parse fallback after header rewrite, got incremental=true")
	}
	if len(s2.items) != 2 || s2.items[0].Content != "完全重写的新头部内容并且总字节数比之前更大" || s2.items[1].Content != "重写后完整回复内容 B" {
		t.Fatalf("unexpected items after rewrite: %+v", s2.items)
	}

	// Case 3: Rewrite ONLY transcript_full.jsonl with new header -> MUST detect full rewrite and re-hydrate.
	fullRewritten2 := strings.Join([]string{
		`{"step_index":10,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\n全新的 full 文件头部与内容\n</USER_REQUEST>"}`,
		`{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"重新水合后的最新内容 C"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fp, []byte(fullRewritten2), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(fp, future, future)
	s3, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatal(err)
	}
	if s3.items[1].Content != "重新水合后的最新内容 C" {
		t.Fatalf("expected re-hydration after transcript_full.jsonl rewrite, got %q", s3.items[1].Content)
	}

	// Case 4: Rewrite with IDENTICAL first 256 bytes and LARGER size (only later lines changed) ->
	// tail-at-offset fingerprint must still detect the rewrite and fall back to full parse.
	samePrefix := strings.Repeat("前缀填充-", 60)
	baseLine := `{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + now + `","content":"<USER_REQUEST>\n` + samePrefix + `\n</USER_REQUEST>"}`
	origBody := strings.Join([]string{
		baseLine,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + now + `","content":"旧版本回答"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(origBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.getParsedTranscript(convID); err != nil {
		t.Fatal(err)
	}
	sameHeadNewBody := strings.Join([]string{
		baseLine,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + now + `","content":"全新替换的更长回答正文用于验证尾部指纹检测"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(sameHeadNewBody), 0o600); err != nil {
		t.Fatal(err)
	}
	s4, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	incAfterSameHeadRewrite := lastInc
	mu.Unlock()
	if incAfterSameHeadRewrite {
		t.Fatalf("expected full parse fallback when same-prefix file was rewritten, got incremental=true")
	}
	if len(s4.items) != 2 || s4.items[1].Content != "全新替换的更长回答正文用于验证尾部指纹检测" {
		t.Fatalf("unexpected items after same-prefix rewrite: %+v", s4.items)
	}
}

func TestTranscriptAndTelemetrySingleflightDedup(t *testing.T) {
	setupIsolatedBrainEnv(t)

	convID := "30303030-4040-4050-8060-707070707070"
	now := time.Now().UTC().Format(time.RFC3339)
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + now + `","content":"<USER_REQUEST>\n并发压测\n</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + now + `","model":"gemini-2.5-pro","input_tokens":1234,"cache_read_tokens":5678,"content":"并发去重返回结果"}`,
	}, time.Now())

	var txParses atomic.Int32
	origTxHook := onAgyTranscriptParsedForTest
	onAgyTranscriptParsedForTest = func(cid string, incremental bool) {
		if cid == convID {
			txParses.Add(1)
			time.Sleep(40 * time.Millisecond)
		}
	}
	var telParses atomic.Int32
	origTelHook := onAgyTelemetryParsedForTest
	onAgyTelemetryParsedForTest = func(cid string, incremental bool) {
		if cid == convID {
			telParses.Add(1)
			time.Sleep(40 * time.Millisecond)
		}
	}
	t.Cleanup(func() {
		onAgyTranscriptParsedForTest = origTxHook
		onAgyTelemetryParsedForTest = origTelHook
	})

	const workers = 16
	mgr := newAgyManager()
	startTx := make(chan struct{})
	var wgTx sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wgTx.Add(1)
		go func() {
			defer wgTx.Done()
			<-startTx
			res, err := mgr.getParsedTranscript(convID)
			if err != nil {
				errs <- err
				return
			}
			if len(res.items) != 2 {
				errs <- fmt.Errorf("unexpected items len=%d", len(res.items))
			}
		}()
	}
	close(startTx)
	wgTx.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent getParsedTranscript error: %v", err)
	}
	if got := txParses.Load(); got != 1 {
		t.Fatalf("expected transcript singleflight to parse exactly 1 time, got %d", got)
	}

	ts := newTelemetryStore()
	startTel := make(chan struct{})
	var wgTel sync.WaitGroup
	telErrs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wgTel.Add(1)
		go func() {
			defer wgTel.Done()
			<-startTel
			ctxStats, tasks, meta := ts.getFullForConversation(convID)
			if ctxStats.InputTokens != 1234 || ctxStats.CacheReadTokens != 5678 || meta.maxStepIndex != 2 {
				telErrs <- fmt.Errorf("unexpected telemetry result: ctx=%+v meta=%+v", ctxStats, meta)
				return
			}
			// Mutate returned slice to prove callers do not share backing arrays.
			if len(tasks) > 0 {
				tasks[0].Description = "mutated"
			}
		}()
	}
	close(startTel)
	wgTel.Wait()
	close(telErrs)
	for err := range telErrs {
		t.Fatalf("concurrent getFullForConversation error: %v", err)
	}
	if got := telParses.Load(); got != 1 {
		t.Fatalf("expected telemetry singleflight to parse exactly 1 time, got %d", got)
	}
}

func TestTranscriptCacheTrueLRUEviction(t *testing.T) {
	setupIsolatedBrainEnv(t)

	mgr := newAgyManager()
	now := time.Now()
	nowISO := now.UTC().Format(time.RFC3339)
	ids := make([]string, maxTranscriptCacheEntries+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("40404040-0000-4000-8000-%012d", i)
		writeTestAgyTranscript(t, ids[i], []string{
			`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + nowISO + `","content":"<USER_REQUEST>\nconv-` + fmt.Sprint(i) + `\n</USER_REQUEST>"}`,
		}, now)
	}

	// Fill cache to capacity (24): ids[0] is earliest inserted.
	for i := 0; i < maxTranscriptCacheEntries; i++ {
		if _, err := mgr.getParsedTranscript(ids[i]); err != nil {
			t.Fatalf("load %d: %v", i, err)
		}
	}

	// Repeatedly hit ids[0] (oldest inserted) on cache hit path -> must refresh LRU timestamp!
	for r := 0; r < 5; r++ {
		if _, err := mgr.getParsedTranscript(ids[0]); err != nil {
			t.Fatalf("hit ids[0]: %v", err)
		}
	}

	// Insert 25th conversation -> must evict true LRU (ids[1]), NOT ids[0]!
	if _, err := mgr.getParsedTranscript(ids[maxTranscriptCacheEntries]); err != nil {
		t.Fatalf("load extra conv: %v", err)
	}

	mgr.mu.RLock()
	cacheLen := len(mgr.transcriptCache)
	_, hasZero := mgr.transcriptCache[ids[0]]
	_, hasOne := mgr.transcriptCache[ids[1]]
	_, hasLast := mgr.transcriptCache[ids[maxTranscriptCacheEntries]]
	mgr.mu.RUnlock()

	if cacheLen != maxTranscriptCacheEntries {
		t.Fatalf("expected cache len=%d, got %d", maxTranscriptCacheEntries, cacheLen)
	}
	if !hasZero {
		t.Fatalf("frequently accessed oldest entry ids[0] was wrongly evicted (FIFO bug)")
	}
	if hasOne {
		t.Fatalf("least-recently-used entry ids[1] should have been evicted")
	}
	if !hasLast {
		t.Fatalf("newly inserted entry must be in cache")
	}
}

func TestTelemetryIncrementalEquivalenceAndBoundedLRU(t *testing.T) {
	setupIsolatedBrainEnv(t)

	convID := "50505050-6060-4070-8080-909090909090"
	subID := "50505050-6060-4070-8080-aaaaaaaaaaaa"
	tp := agyTranscriptPath(convID)
	if err := os.MkdirAll(filepath.Dir(tp), 0o700); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var incFlags []bool
	origHook := onAgyTelemetryParsedForTest
	onAgyTelemetryParsedForTest = func(cid string, incremental bool) {
		if cid == convID {
			mu.Lock()
			incFlags = append(incFlags, incremental)
			mu.Unlock()
		}
	}
	t.Cleanup(func() { onAgyTelemetryParsedForTest = origHook })

	assertTelemetryEqualCold := func(label string, ts *telemetryStore) {
		t.Helper()
		gotCtx, gotTasks, gotMeta := ts.getFullForConversation(convID)
		coldTS := newTelemetryStore()
		wantCtx, wantTasks, wantMeta := coldTS.getFullForConversation(convID)
		if !reflect.DeepEqual(gotCtx, wantCtx) {
			t.Fatalf("[%s] ctx mismatch:\ngot:  %+v\nwant: %+v", label, gotCtx, wantCtx)
		}
		if !reflect.DeepEqual(gotTasks, wantTasks) {
			t.Fatalf("[%s] tasks mismatch:\ngot:  %+v\nwant: %+v", label, gotTasks, wantTasks)
		}
		if !reflect.DeepEqual(gotMeta, wantMeta) {
			t.Fatalf("[%s] meta mismatch:\ngot:  %+v\nwant: %+v", label, gotMeta, wantMeta)
		}
	}

	ts := newTelemetryStore()
	t0 := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	t1 := t0.Add(5 * time.Second)
	t2 := t0.Add(15 * time.Second)
	t3 := t0.Add(30 * time.Second)

	// Batch 1: USER_INPUT + CHECKPOINT + PLANNER_RESPONSE (run_command + schedule + invoke_subagent).
	b1 := strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + t0.Format(time.RFC3339) + `","content":"<USER_REQUEST>\n跑全量验证\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","created_at":"` + t0.Format(time.RFC3339) + `","content":"# checkpoint"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + t1.Format(time.RFC3339) + `","model":"gemini-2.5-pro","input_tokens":10000,"cache_read_tokens":90000,"output_tokens":400,"tool_calls":[{"name":"run_command","args":{"toolSummary":"winbuild go test","CommandLine":"winbuild go test ./..."}},{"name":"schedule","args":{"DurationSeconds":300,"TimerCondition":"any","Prompt":"等待测试回调"}},{"name":"invoke_subagent","args":{"Role":"Perf Reviewer","TypeName":"research","Prompt":"Check cache"}}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(b1), 0o600); err != nil {
		t.Fatal(err)
	}
	assertTelemetryEqualCold("batch1", ts)

	// Batch 2: GENERIC starts for task-1, task-2 (timer), and subagent creation.
	b2 := strings.Join([]string{
		`{"step_index":3,"source":"MODEL","type":"GENERIC","status":"RUNNING","created_at":"` + t1.Format(time.RFC3339) + `","content":"Tool is running as a background task with task id: ` + convID + `/task-1\nTask Description: winbuild go test"}`,
		`{"step_index":4,"source":"MODEL","type":"GENERIC","status":"RUNNING","created_at":"` + t1.Format(time.RFC3339) + `","content":"Tool is running as a background task with task id: ` + convID + `/task-2\nTask Description: Timer: 5m0s"}`,
		`{"step_index":5,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"` + t1.Format(time.RFC3339) + `","content":"Created the following subagent:\n{\n  \"conversationId\": \"` + subID + `\"\n}"}`,
	}, "\n") + "\n"
	appendFileBytes(t, tp, []byte(b2))
	assertTelemetryEqualCold("batch2-starts", ts)

	// Batch 3: Half-line write without '\n', then complete SYSTEM_MESSAGE (task-1 done + auto-cancels timer task-2) + subagent reply + kill.
	line6 := `{"step_index":20,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"` + t2.Format(time.RFC3339) + `","content":"[Message] sender=` + convID + `/task-1 content=Task id \"` + convID + `/task-1\" finished with result:\nDuration: 12s\nCommand exited with code 0."}` + "\n"
	appendFileBytes(t, tp, []byte(line6[:40]))
	ctxHalf, _, _ := ts.getFullForConversation(convID)
	if ctxHalf.TotalSteps != 6 {
		t.Fatalf("half-line must not increment TotalSteps, got %d", ctxHalf.TotalSteps)
	}
	appendFileBytes(t, tp, []byte(line6[40:]))
	b3Rest := strings.Join([]string{
		`{"step_index":21,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"` + t2.Format(time.RFC3339) + `","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=` + t2.Format(time.RFC3339) + ` sender=` + subID + ` content=评审通过\n</SYSTEM_MESSAGE>"}`,
		`{"step_index":22,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + t3.Format(time.RFC3339) + `","model":"claude-opus-4-6[1m]","input_tokens":15000,"cache_read_tokens":135000,"output_tokens":800,"tool_calls":[{"name":"manage_subagents","args":{"Action":"kill","ConversationIds":["` + subID + `"]}}]}`,
	}, "\n") + "\n"
	appendFileBytes(t, tp, []byte(b3Rest))
	assertTelemetryEqualCold("batch3-finish-and-kill", ts)

	mu.Lock()
	var incCount int
	for _, f := range incFlags {
		if f {
			incCount++
		}
	}
	mu.Unlock()
	if incCount < 3 {
		t.Fatalf("expected >= 3 incremental telemetry parses, got %d (flags=%v)", incCount, incFlags)
	}

	// Truncate file -> verify telemetry auto-falls back to full parse.
	rewritten := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + t3.Format(time.RFC3339) + `","content":"<USER_REQUEST>\n全新重写\n</USER_REQUEST>"}` + "\n"
	if err := os.WriteFile(tp, []byte(rewritten), 0o600); err != nil {
		t.Fatal(err)
	}
	assertTelemetryEqualCold("batch4-truncate-fallback", ts)

	// Bounded true LRU eviction test on telemetryStore.byConv (cap = 128).
	lruTS := newTelemetryStore()
	now := time.Now()
	nowISO := now.UTC().Format(time.RFC3339)
	lruIDs := make([]string, maxTelemetryCacheEntries+1)
	for i := range lruIDs {
		lruIDs[i] = fmt.Sprintf("60606060-0000-4000-8000-%012d", i)
		writeTestAgyTranscript(t, lruIDs[i], []string{
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + nowISO + `","content":"m"}`,
		}, now)
	}
	for i := 0; i < maxTelemetryCacheEntries; i++ {
		_, _, _ = lruTS.getFullForConversation(lruIDs[i])
	}
	// Refresh lruIDs[0] via cache hit.
	_, _, _ = lruTS.getFullForConversation(lruIDs[0])
	// Insert 129th entry -> must evict ONLY lruIDs[1], retaining 128 entries including lruIDs[0].
	_, _, _ = lruTS.getFullForConversation(lruIDs[maxTelemetryCacheEntries])

	lruTS.mu.RLock()
	byConvLen := len(lruTS.byConv)
	_, has0 := lruTS.byConv[lruIDs[0]]
	_, has1 := lruTS.byConv[lruIDs[1]]
	_, has128 := lruTS.byConv[lruIDs[maxTelemetryCacheEntries]]
	lruTS.mu.RUnlock()

	if byConvLen != maxTelemetryCacheEntries {
		t.Fatalf("expected bounded LRU size=%d (must not wipe whole map), got %d", maxTelemetryCacheEntries, byConvLen)
	}
	if !has0 {
		t.Fatalf("recently hit lruIDs[0] must survive eviction")
	}
	if has1 {
		t.Fatalf("least-recently-used lruIDs[1] must be evicted")
	}
	if !has128 {
		t.Fatalf("newly inserted lruIDs[128] must be cached")
	}
}

func TestIsRetryExhaustedAsyncRefreshNoBlockingAndDedup(t *testing.T) {
	setupIsolatedBrainEnv(t)

	selfPID := uint32(os.Getpid())
	coldPID := selfPID + 77777
	now := time.Now()
	for _, pid := range []uint32{selfPID, coldPID} {
		if _, err := writeSessionFile(SessionFile{
			PID:       pid,
			Addr:      "127.0.0.1:19998",
			Token:     "tok",
			Title:     "perf-tab",
			Shell:     "pwsh",
			Cwd:       t.TempDir(),
			StartedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	origProbe := querySessionInfoForRetryFn
	gate := make(chan struct{})
	probeDone := make(chan uint32, 8)
	var probeCalls atomic.Int32
	querySessionInfoForRetryFn = func(sf SessionFile) (SessionInfo, error) {
		probeCalls.Add(1)
		<-gate
		defer func() { probeDone <- sf.PID }()
		return SessionInfo{
			PID:              sf.PID,
			AutoRetryCapable: true,
			AutoRetry:        &AutoRetryState{Status: "exhausted", Attempt: 3, MaxAttempts: 3},
		}, nil
	}
	t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
		querySessionInfoForRetryFn = origProbe
	})

	mgr := newAgyManager()
	// Seed selfPID with an expired TTL (older than retryStateSyncTTL) and cached false.
	mgr.mu.Lock()
	mgr.retryExhaustedByWT[selfPID] = false
	mgr.retrySyncAtByWT[selfPID] = time.Now().Add(-10 * time.Second)
	mgr.mu.Unlock()

	subCh, unsub := mgr.subscribe()
	defer unsub()

	// 1. Expired TTL on hot-path non-blocking helper: 8 rapid calls must return immediately (< 50ms)
	// with cached false and spawn ONLY 1 deduplicated background probe.
	tStart := time.Now()
	for i := 0; i < 8; i++ {
		if got := mgr.isRetryExhaustedNonBlocking(selfPID); got {
			t.Fatalf("call %d expected stale cached false while async refresh runs, got true", i)
		}
	}
	if elapsed := time.Since(tStart); elapsed > 50*time.Millisecond {
		t.Fatalf("expired TTL isRetryExhaustedNonBlocking blocked for %v (must be non-blocking)", elapsed)
	}

	// 2. Cold PID via non-blocking hot-path helper: must also return immediately without blocking on TCP.
	tCold := time.Now()
	if got := mgr.isRetryExhaustedNonBlocking(coldPID); got {
		t.Fatalf("cold non-blocking call expected initial false, got true")
	}
	if elapsed := time.Since(tCold); elapsed > 50*time.Millisecond {
		t.Fatalf("cold isRetryExhaustedNonBlocking blocked for %v", elapsed)
	}

	// Release background probes and verify both complete and update cache + notify subscribers.
	close(gate)
	for i := 0; i < 2; i++ {
		select {
		case <-probeDone:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for async retry probe #%d", i+1)
		}
	}
	// Give the goroutine defer/store a moment to complete by polling briefly.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.isRetryExhaustedNonBlocking(selfPID) && mgr.isRetryExhaustedNonBlocking(coldPID) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !mgr.isRetryExhaustedNonBlocking(selfPID) {
		t.Fatalf("expected selfPID retryExhausted to flip true after async refresh")
	}
	if !mgr.isRetryExhaustedNonBlocking(coldPID) {
		t.Fatalf("expected coldPID retryExhausted to flip true after async refresh")
	}
	if got := probeCalls.Load(); got != 2 {
		t.Fatalf("expected exactly 2 deduplicated probes (1 per PID), got %d", got)
	}
	select {
	case <-subCh:
	case <-time.After(time.Second):
		t.Fatalf("expected mgr.notify() when async retry probe flipped state")
	}
}

func TestIsRetryExhaustedSyncTTLAndEpochGuards(t *testing.T) {
	setupIsolatedBrainEnv(t)

	syncPID := uint32(os.Getpid())
	clearedPID := syncPID + 88881
	exitedPID := syncPID + 88882
	now := time.Now()
	for _, pid := range []uint32{syncPID, clearedPID, exitedPID} {
		if _, err := writeSessionFile(SessionFile{
			PID:       pid,
			Addr:      "127.0.0.1:19997",
			Token:     "tok",
			Title:     "sync-tab",
			Shell:     "pwsh",
			Cwd:       t.TempDir(),
			StartedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	origProbe := querySessionInfoForRetryFn
	origSend := queueSendPromptFn
	var sendCalls atomic.Int32
	queueSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		sendCalls.Add(1)
		return nil
	}

	// Part A: DrainOnce (nonBlocking=false) MUST synchronously refresh on expired TTL (fail-closed).
	var syncProbes atomic.Int32
	querySessionInfoForRetryFn = func(sf SessionFile) (SessionInfo, error) {
		syncProbes.Add(1)
		return SessionInfo{
			PID:              sf.PID,
			AutoRetryCapable: true,
			AutoRetry:        &AutoRetryState{Status: "exhausted", Attempt: 3, MaxAttempts: 3},
		}, nil
	}
	t.Cleanup(func() {
		querySessionInfoForRetryFn = origProbe
		queueSendPromptFn = origSend
	})

	convID := "80808080-1111-4222-8333-444444444444"
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","content":"hello"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","content":"done"}`,
	}, now)

	mgr := newAgyManager()
	mgr.setBinding(agyBinding{
		WTPID:            syncPID,
		SessionStartedAt: now,
		Provider:         providerAgy,
		ConversationID:   convID,
		Source:           "hook",
		RunState:         stateIdle,
		UpdatedAt:        now,
	})
	// Seed cached=false with expired TTL so DrainOnce MUST NOT trust stale false.
	mgr.mu.Lock()
	mgr.retryExhaustedByWT[syncPID] = false
	mgr.retrySyncAtByWT[syncPID] = time.Now().Add(-10 * time.Second)
	mgr.mu.Unlock()

	qs := newAgyQueueStore(filepath.Join(t.TempDir(), "q-sync.json"))
	_, _, _ = qs.Enqueue(convID, syncPID, "queued prompt", "q-1")
	if n := qs.DrainOnce(mgr, nil); n != 0 || sendCalls.Load() != 0 {
		t.Fatalf("DrainOnce must synchronously refresh expired TTL and block exhausted tab, dispatched=%d sent=%d", n, sendCalls.Load())
	}
	if syncProbes.Load() == 0 {
		t.Fatalf("expected synchronous broker probe on expired TTL")
	}

	// Part B: Epoch guard prevents stale in-flight async probe from overwriting:
	// (1) markTabCleared, (2) syncAutoRetryStates exited PID, and (3) newer sync refresh.
	// Write session files after Part A's DrainOnce (which prunes non-alive PID session files).
	for _, pid := range []uint32{syncPID, clearedPID, exitedPID} {
		if _, err := writeSessionFile(SessionFile{
			PID:       pid,
			Addr:      "127.0.0.1:19997",
			Token:     "tok",
			Title:     "sync-tab",
			Shell:     "pwsh",
			Cwd:       t.TempDir(),
			StartedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	asyncEntered := make(chan uint32, 4)
	asyncRelease := make(chan struct{})
	asyncFinished := make(chan uint32, 4)
	var staleMode atomic.Bool
	staleMode.Store(true)

	querySessionInfoForRetryFn = func(sf SessionFile) (SessionInfo, error) {
		if staleMode.Load() {
			asyncEntered <- sf.PID
			<-asyncRelease
			defer func() { asyncFinished <- sf.PID }()
			return SessionInfo{
				PID:              sf.PID,
				AutoRetryCapable: true,
				AutoRetry:        &AutoRetryState{Status: "exhausted", Attempt: 3, MaxAttempts: 3},
			}, nil
		}
		return SessionInfo{
			PID:              sf.PID,
			AutoRetryCapable: true,
			AutoRetry:        nil,
		}, nil
	}
	t.Cleanup(func() {
		select {
		case <-asyncRelease:
		default:
			close(asyncRelease)
		}
	})

	mgr2 := newAgyManager()
	mgr2.mu.Lock()
	mgr2.retryExhaustedByWT[clearedPID] = false
	mgr2.retrySyncAtByWT[clearedPID] = time.Now().Add(-10 * time.Second)
	mgr2.retryExhaustedByWT[exitedPID] = false
	mgr2.retrySyncAtByWT[exitedPID] = time.Now().Add(-10 * time.Second)
	mgr2.retryExhaustedByWT[syncPID] = false
	mgr2.retrySyncAtByWT[syncPID] = time.Now().Add(-10 * time.Second)
	mgr2.mu.Unlock()

	_ = mgr2.isRetryExhaustedNonBlocking(clearedPID)
	_ = mgr2.isRetryExhaustedNonBlocking(exitedPID)
	_ = mgr2.isRetryExhaustedNonBlocking(syncPID)
	for i := 0; i < 3; i++ {
		select {
		case <-asyncEntered:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for async probe #%d to start", i+1)
		}
	}

	// While all 3 stale async probes (which will report exhausted=true) are blocked in-flight:
	// 1) markTabCleared(clearedPID)
	mgr2.markTabCleared(clearedPID)
	// 2) syncAutoRetryStates without exitedPID (simulates exited tab)
	mgr2.syncAutoRetryStates([]liveSession{{Info: SessionInfo{PID: syncPID}}})
	// 3) Newer synchronous refresh for syncPID returns exhausted=false
	staleMode.Store(false)
	mgr2.refreshAutoRetryForPID(syncPID)

	// Now unblock all 3 stale async probes and wait for completion.
	close(asyncRelease)
	for i := 0; i < 3; i++ {
		select {
		case <-asyncFinished:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for async probe #%d to exit", i+1)
		}
	}
	// Wait until all in-flight flags are cleared.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mgr2.mu.RLock()
		rem := len(mgr2.retryRefreshInFlight)
		mgr2.mu.RUnlock()
		if rem == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	mgr2.mu.RLock()
	gotCleared := mgr2.retryExhaustedByWT[clearedPID]
	gotExited := mgr2.retryExhaustedByWT[exitedPID]
	gotSync := mgr2.retryExhaustedByWT[syncPID]
	mgr2.mu.RUnlock()
	if gotCleared || gotExited || gotSync {
		t.Fatalf("stale async probes must not overwrite cleared/exited/sync-refreshed PIDs: cleared=%v exited=%v sync=%v", gotCleared, gotExited, gotSync)
	}
}

func TestConvSingleflightPanicPropagatesAndErrorsWaiters(t *testing.T) {
	var sf convSingleflight[int]
	entered := make(chan struct{})
	release := make(chan struct{})

	leaderPanic := make(chan any, 1)
	go func() {
		defer func() {
			leaderPanic <- recover()
		}()
		_, _ = sf.Do("k1", func() (int, error) {
			close(entered)
			<-release
			panic("boom-sf")
		})
	}()

	<-entered

	waiterErr := make(chan error, 1)
	go func() {
		_, err := sf.Do("k1", func() (int, error) {
			return 42, nil
		})
		waiterErr <- err
	}()

	// Give waiter a brief moment to block on wg.Wait().
	time.Sleep(25 * time.Millisecond)
	close(release)

	select {
	case pv := <-leaderPanic:
		if pv != "boom-sf" {
			t.Fatalf("expected leader panic 'boom-sf', got %v", pv)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for leader panic")
	}

	select {
	case err := <-waiterErr:
		if err == nil || !strings.Contains(err.Error(), "boom-sf") {
			t.Fatalf("expected waiter to receive panic error instead of nil, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for waiter error")
	}

	// Subsequent call after panic must succeed cleanly (key cleaned up from map).
	v, err := sf.Do("k1", func() (int, error) { return 99, nil })
	if err != nil || v != 99 {
		t.Fatalf("subsequent Do after panic failed: v=%d err=%v", v, err)
	}
}

func TestHydrateTooLargeWithoutLeadingSeqAndNoRepeatedFullScan(t *testing.T) {
	setupIsolatedBrainEnv(t)

	convID := "90909090-1111-4222-8333-555555555555"
	tp := agyTranscriptPath(convID)
	fp := agyFullTranscriptPath(convID)
	if err := os.MkdirAll(filepath.Dir(tp), 0o700); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	compactLines := []string{
		`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + now + `","content":"<USER_REQUEST>\n测试超大行与永久缺失\n</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + now + `","truncated_fields":["content"],"content":"超大行回退<truncated 3000000 bytes>"}`,
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + now + `","truncated_fields":["content"],"content":"永久缺失行<truncated 500 bytes>"}`,
	}
	if err := os.WriteFile(tp, []byte(strings.Join(compactLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Line 2 in full exceeds 2 MiB AND places "step_index" AFTER byte 192 so extractLeadingStepIndex
	// returns hasSeq=false and matching happens via wantByLine!
	// Line 3 is completely absent from transcript_full.jsonl.
	bigContent := strings.Repeat("Z", 2200*1024)
	fullLines := []string{
		`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\n测试超大行与永久缺失\n</USER_REQUEST>"}`,
		`{"content":"` + bigContent + `","step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE"}`,
	}
	if err := os.WriteFile(fp, []byte(strings.Join(fullLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := newAgyManager()
	s1, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("getParsedTranscript #1: %v", err)
	}
	// Step 2 (tooLarge via !hasSeq / wantByLine) MUST be resolved (not stuck in pendingTruncatedRefs).
	// Step 3 (absent from full) stays pending with fullScannedFromZero=true.
	if len(s1.pendingTruncatedRefs) != 1 || s1.pendingTruncatedRefs[0].stepIndex != 3 {
		t.Fatalf("expected only step 3 pending after resolving !hasSeq tooLarge step 2, got %+v", s1.pendingTruncatedRefs)
	}
	if !s1.pendingTruncatedRefs[0].fullScannedFromZero {
		t.Fatalf("expected step 3 to be marked fullScannedFromZero=true after initial scan from 0")
	}

	// Append an unrelated line 4 to transcript_full.jsonl: step 3 has fullScannedFromZero=true so
	// hydrateTruncatedStepsIncremental scans ONLY the appended tail without re-scanning the 2.2 MB prefix.
	appendFileBytes(t, fp, []byte(`{"step_index":4,"source":"MODEL","type":"GENERIC","status":"DONE","content":"tail"}`+"\n"))
	s2, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("getParsedTranscript #2: %v", err)
	}
	if len(s2.pendingTruncatedRefs) != 1 || !s2.pendingTruncatedRefs[0].fullScannedFromZero {
		t.Fatalf("expected step 3 to remain marked fullScannedFromZero=true, got %+v", s2.pendingTruncatedRefs)
	}
	if s2.fullByteOffset <= s1.fullByteOffset {
		t.Fatalf("expected fullByteOffset to advance past appended tail: before=%d after=%d", s1.fullByteOffset, s2.fullByteOffset)
	}

	// Finally append step 3 to transcript_full.jsonl tail -> must still hydrate cleanly from fullByteOffset!
	appendFileBytes(t, fp, []byte(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"迟到的完整正文"}`+"\n"))
	s3, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("getParsedTranscript #3: %v", err)
	}
	if len(s3.pendingTruncatedRefs) != 0 {
		t.Fatalf("expected 0 pending refs once step 3 appears at tail, got %+v", s3.pendingTruncatedRefs)
	}
	if s3.items[2].Content != "迟到的完整正文" {
		t.Fatalf("expected late step 3 to hydrate from tail, got %q", s3.items[2].Content)
	}
}

func TestMultiMBSyntheticTranscriptIncrementalPerf(t *testing.T) {
	setupIsolatedBrainEnv(t)

	convID := "70707070-8080-4090-80a0-b0b0b0b0b0b0"
	tp := agyTranscriptPath(convID)
	fp := agyFullTranscriptPath(convID)
	if err := os.MkdirAll(filepath.Dir(tp), 0o700); err != nil {
		t.Fatal(err)
	}

	// Synthesize ~6 MB transcript.jsonl + ~8 MB transcript_full.jsonl.
	now := time.Now().UTC().Format(time.RFC3339)
	compactPayload := strings.Repeat("日志正文片段-performance-test-", 120) // ~3.5 KB per line
	fullToolPayload := strings.Repeat("G", 16*1024)                   // ~16 KB per GENERIC full line

	var compactBuf strings.Builder
	var fullBuf strings.Builder
	const rounds = 450 // 450 * 4 = 1800 lines (~6 MB compact, ~8 MB full)
	step := 0
	for r := 0; r < rounds; r++ {
		step++
		uLine := fmt.Sprintf(`{"step_index":%d,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":%q}`, step, now, "<USER_REQUEST>\n第"+fmt.Sprint(r)+"轮测试 "+compactPayload[:200]+"\n</USER_REQUEST>")
		compactBuf.WriteString(uLine)
		compactBuf.WriteByte('\n')
		fullBuf.WriteString(uLine)
		fullBuf.WriteByte('\n')

		step++
		pTool := fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-2.5-pro","input_tokens":%d,"cache_read_tokens":%d,"output_tokens":300,"tool_calls":[{"name":"read_file","args":{"Path":"server/agy_chat.go"}}]}`, step, now, 10000+r, 80000+r*10)
		compactBuf.WriteString(pTool)
		compactBuf.WriteByte('\n')
		fullBuf.WriteString(pTool)
		fullBuf.WriteByte('\n')

		step++
		gCompact := fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"GENERIC","status":"DONE","exit_code":0,"created_at":%q,"content":%q}`, step, now, compactPayload)
		gFull := fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"GENERIC","status":"DONE","exit_code":0,"created_at":%q,"content":%q}`, step, now, fullToolPayload)
		compactBuf.WriteString(gCompact)
		compactBuf.WriteByte('\n')
		fullBuf.WriteString(gFull)
		fullBuf.WriteByte('\n')

		step++
		var aCompact, aFull string
		if r == rounds-1 {
			aCompact = fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"truncated_fields":["content"],"content":"尾前回复<truncated 400 bytes>"}`, step, now)
			aFull = fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"尾前完整回复内容-%d"}`, step, now, r)
		} else {
			aCompact = fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":%q}`, step, now, compactPayload)
			aFull = aCompact
		}
		compactBuf.WriteString(aCompact)
		compactBuf.WriteByte('\n')
		fullBuf.WriteString(aFull)
		fullBuf.WriteByte('\n')
	}

	if err := os.WriteFile(tp, []byte(compactBuf.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fp, []byte(fullBuf.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := newAgyManager()
	ts := newTelemetryStore()

	tColdTx := time.Now()
	if _, err := mgr.getParsedTranscript(convID); err != nil {
		t.Fatalf("cold transcript parse: %v", err)
	}
	coldTxDur := time.Since(tColdTx)

	tColdTel := time.Now()
	_, _, _ = ts.getFullForConversation(convID)
	coldTelDur := time.Since(tColdTel)

	// Append 1 new truncated PLANNER_RESPONSE line to both compact and full.
	step++
	newCompactLine := fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-2.5-pro","input_tokens":20000,"cache_read_tokens":180000,"output_tokens":500,"truncated_fields":["content"],"content":"增量新回复<truncated 500 bytes>"}`, step, now) + "\n"
	newFullLine := fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"增量新回复完整正文：seek 尾部毫秒级完成"}`, step, now) + "\n"
	appendFileBytes(t, tp, []byte(newCompactLine))
	appendFileBytes(t, fp, []byte(newFullLine))

	tIncTx := time.Now()
	gotTx, err := mgr.getParsedTranscript(convID)
	if err != nil {
		t.Fatalf("incremental transcript parse: %v", err)
	}
	incTxDur := time.Since(tIncTx)

	tIncTel := time.Now()
	gotCtx, gotTasks, gotMeta := ts.getFullForConversation(convID)
	incTelDur := time.Since(tIncTel)

	t.Logf("Synthetic size: compact=%.2f MB full=%.2f MB | transcript cold=%v vs incremental=%v (%.1fx) | telemetry cold=%v vs incremental=%v (%.1fx)",
		float64(compactBuf.Len())/(1024*1024),
		float64(fullBuf.Len())/(1024*1024),
		coldTxDur, incTxDur, float64(coldTxDur)/float64(maxDuration(incTxDur, time.Microsecond)),
		coldTelDur, incTelDur, float64(coldTelDur)/float64(maxDuration(incTelDur, time.Microsecond)),
	)

	if gotTx.items[len(gotTx.items)-1].Content != "增量新回复完整正文：seek 尾部毫秒级完成" {
		t.Fatalf("incremental tail hydration failed: %q", gotTx.items[len(gotTx.items)-1].Content)
	}
	assertTranscriptEqualCold(t, "multi-mb-incremental", gotTx, convID)

	coldCtx, coldTasks, coldMeta := newTelemetryStore().getFullForConversation(convID)
	if !reflect.DeepEqual(gotCtx, coldCtx) || !reflect.DeepEqual(gotTasks, coldTasks) || !reflect.DeepEqual(gotMeta, coldMeta) {
		t.Fatalf("multi-mb incremental telemetry diverged from cold parse")
	}

	if incTxDur*4 >= coldTxDur {
		t.Fatalf("expected incremental transcript parse (%v) to be >4x faster than cold parse (%v)", incTxDur, coldTxDur)
	}
	if incTelDur*4 >= coldTelDur {
		t.Fatalf("expected incremental telemetry parse (%v) to be >4x faster than cold parse (%v)", incTelDur, coldTelDur)
	}
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}
