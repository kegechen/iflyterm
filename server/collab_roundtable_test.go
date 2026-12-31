package main

import (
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

func newTestRoundtableHarness(t *testing.T) (*roundtableManager, *agyManager, *http.ServeMux, func(time.Duration)) {
	t.Helper()
	dir := t.TempDir()
	now := time.Unix(1700000000, 0)
	var clockMu sync.Mutex

	mgr := &agyManager{
		queues: newAgyQueueStore(filepath.Join(dir, "queues.json")),
	}
	rtMgr := newRoundtableManager(dir, mgr, nil)
	rtMgr.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	alivePIDs := map[uint32]bool{1001: true, 1002: true, 1003: true, 1004: true, 1005: true, 1006: true}
	rtMgr.isAliveFn = func(pid uint32) bool { return alivePIDs[pid] }
	rtMgr.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{
			{WTPID: 1001, ConversationID: "11111111-1111-1111-1111-111111111111", Alias: "架构师", Role: &SessionRoleSummary{Name: "架构师", Color: "indigo"}, Provider: "agy"},
			{WTPID: 1002, ConversationID: "22222222-2222-2222-2222-222222222222", Alias: "小二", Role: &SessionRoleSummary{Name: "后端开发", Color: "sky"}, Provider: "agy"},
			{WTPID: 1003, ConversationID: "33333333-3333-3333-3333-333333333333", Alias: "小喽喽", Role: &SessionRoleSummary{Name: "前端开发", Color: "emerald"}, Provider: "claude"},
			{WTPID: 1004, ConversationID: "44444444-4444-4444-4444-444444444444", Alias: "小助手", Role: &SessionRoleSummary{Name: "语音专家", Color: "amber"}, Provider: "codex"},
			{WTPID: 1005, ConversationID: "55555555-5555-5555-5555-555555555555", Alias: "UI", Role: &SessionRoleSummary{Name: "设计师", Color: "rose"}, Provider: "agy"},
			{WTPID: 1006, ConversationID: "66666666-6666-6666-6666-666666666666", Alias: "测试", Role: &SessionRoleSummary{Name: "QA", Color: "slate"}, Provider: "agy"},
			{WTPID: 9999, ConversationID: "99999999-9999-9999-9999-999999999999", Alias: "僵尸", Role: &SessionRoleSummary{Name: "死进程", Color: "slate"}, Provider: "agy"},
		}
	}

	mux := http.NewServeMux()
	registerCollabRoundtableRoutes(mux, nil, rtMgr)
	return rtMgr, mgr, mux, advance
}

// Contract Test #4: Guardrails reject max_rounds>3, seats<2 or >5, invalid timeout, and dead PID seats.
func TestRoundtableGuardrailsValidation(t *testing.T) {
	rtMgr, _, mux, _ := newTestRoundtableHarness(t)
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		return roundtableDeliverResult{Delivered: true}
	}

	postCreate := func(payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables", strings.NewReader(payload))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. max_rounds > 3 -> 400 invalid_max_rounds
	rec := postCreate(`{"topic":"评审","selectors":["@架构师","@小二"],"max_rounds":4}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_max_rounds") {
		t.Fatalf("expected 400 invalid_max_rounds, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. seats < 2 -> 400 invalid_seats
	rec = postCreate(`{"topic":"评审","selectors":["@架构师"]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_seats") {
		t.Fatalf("expected 400 invalid_seats for 1 seat, got %d %s", rec.Code, rec.Body.String())
	}

	// 3. seats deduped to < 2 -> 400 invalid_seats
	rec = postCreate(`{"topic":"评审","selectors":["@架构师","#1111"]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_seats") {
		t.Fatalf("expected 400 invalid_seats after dedup, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. seats > 5 -> 400 invalid_seats
	rec = postCreate(`{"topic":"评审","selectors":["@架构师","@小二","@小喽喽","@小助手","@UI","@测试"]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_seats") {
		t.Fatalf("expected 400 invalid_seats for 6 seats, got %d %s", rec.Code, rec.Body.String())
	}

	// 5. dead PID seat -> 400 seat_not_alive
	rec = postCreate(`{"topic":"评审","selectors":["@架构师","@僵尸"]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "seat_not_alive") {
		t.Fatalf("expected 400 seat_not_alive, got %d %s", rec.Code, rec.Body.String())
	}

	// 6. round_timeout_sec out of [60, 300] -> 400 invalid_round_timeout
	rec = postCreate(`{"topic":"评审","selectors":["@架构师","@小二"],"round_timeout_sec":30}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_round_timeout") {
		t.Fatalf("expected 400 invalid_round_timeout, got %d %s", rec.Code, rec.Body.String())
	}

	// 7. invalid mode -> 400 invalid_mode
	rec = postCreate(`{"topic":"评审","selectors":["@架构师","@小二"],"mode":"deploy"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_mode") {
		t.Fatalf("expected 400 invalid_mode, got %d %s", rec.Code, rec.Body.String())
	}

	// 8. cross-host seat fail-closed in v1 -> 400 cross_host_seat_not_ready
	rec = postCreate(`{"topic":"评审","selectors":["@架构师","@macbook/dev"]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "cross_host_seat_not_ready") {
		t.Fatalf("expected 400 cross_host_seat_not_ready, got %d %s", rec.Code, rec.Body.String())
	}
}

// Contract Test #5: Round 1 concurrent fan-out (with busy-seat queueing), HopCount=1, review read-only wrapper,
// OnPeerReply capture, broadcast, persistence reload, and NextRound + max_rounds enforcement.
func TestRoundtableRound1FanOutBusyQueuePeerReplyAndPersist(t *testing.T) {
	rtMgr, mgr, mux, _ := newTestRoundtableHarness(t)

	var deliveredMu sync.Mutex
	type dispatchedCall struct {
		seat   RoundtableSeat
		reqID  string
		prompt string
		env    *PeerEnvelope
	}
	dispatched := make(map[string]dispatchedCall)
	dispatchedDone := make(chan struct{}, 10)

	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		deliveredMu.Lock()
		dispatched[seat.SeatID] = dispatchedCall{seat: seat, reqID: reqID, prompt: prompt, env: env}
		deliveredMu.Unlock()
		defer func() { dispatchedDone <- struct{}{} }()

		// Simulate seat 1003 being busy -> auto-queued via real EnqueuePeerMessage.
		if seat.WTPID == 1003 {
			_, _, _, err := mgr.queues.EnqueuePeerMessage(seat.ConversationID, seat.WTPID, prompt, "", env, nil)
			return roundtableDeliverResult{Queued: err == nil, Err: err}
		}
		return roundtableDeliverResult{Delivered: true}
	}

	// Subscribe to Web /ws/agy/chat event bus to verify real-time roundtable_updated delivery.
	evCh, unsubEv := mgr.subscribeEvents()
	defer unsubEv()

	var bcMu sync.Mutex
	var broadcasts []map[string]any
	origBC := rtMgr.broadcastFn
	rtMgr.broadcastFn = func(ev map[string]any) {
		bcMu.Lock()
		broadcasts = append(broadcasts, ev)
		bcMu.Unlock()
		origBC(ev)
	}

	// Create 3-seat review roundtable (max_rounds=2).
	req := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables", strings.NewReader(`{
		"topic": "审查 v1.2.0 Doctor 与圆桌安全边界",
		"selectors": ["@架构师", "#2222", "1003"],
		"mode": "review",
		"max_rounds": 2,
		"round_timeout_sec": 180
	}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d body=%s", rec.Code, rec.Body.String())
	}

	var createResp struct {
		OK         bool             `json:"ok"`
		Roundtable CollabRoundtable `json:"roundtable"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("unmarshal createResp: %v", err)
	}
	rt := createResp.Roundtable
	if !createResp.OK || rt.Status != roundtableStatusRunning || rt.CurrentRound != 1 || len(rt.Seats) != 3 {
		t.Fatalf("unexpected created roundtable: %+v", rt)
	}

	// Wait for all 3 concurrent dispatches to complete.
	for i := 0; i < 3; i++ {
		select {
		case <-dispatchedDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for concurrent fan-out (%d/3 done)", i)
		}
	}

	deliveredMu.Lock()
	for _, s := range rt.Seats {
		dc, ok := dispatched[s.SeatID]
		if !ok {
			t.Fatalf("seat %s not dispatched", s.SeatID)
		}
		if dc.env == nil || dc.env.HopCount != 1 {
			t.Fatalf("expected HopCount=1 for seat %s, got %+v", s.SeatID, dc.env)
		}
		if !strings.Contains(dc.prompt, "只读评审") || !strings.Contains(dc.prompt, "严禁修改") {
			t.Fatalf("expected read-only review wrapper prompt for seat %s, got %q", s.SeatID, dc.prompt)
		}
		if !strings.HasPrefix(dc.reqID, roundtableReqPrefix(rt.RoundtableID)+"R1-") {
			t.Fatalf("unexpected req_id format: %q", dc.reqID)
		}
	}
	deliveredMu.Unlock()

	// Verify busy seat 1003 actually has its roundtable prompt queued.
	qItems := mgr.queues.List(rt.Seats[2].ConversationID, rt.Seats[2].WTPID)
	if len(qItems) != 1 {
		t.Fatalf("expected 1 queued item for busy seat 1003, got %d", len(qItems))
	}

	// Security red-team check: seat 1 (pid=1002) attempting to spoof seat 0's reply MUST be rejected!
	if rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "spoofed reply from seat 1", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true) {
		t.Fatalf("SECURITY VIOLATION: seat 1 spoofed seat 0 reply!")
	}
	// Wrong round (R99) MUST be rejected!
	forgedReq := roundtableReqPrefix(rt.RoundtableID) + "R99-S1"
	if rtMgr.OnPeerReply(forgedReq, "forged round", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true) {
		t.Fatalf("SECURITY VIOLATION: forged round R99 was accepted!")
	}
	// Verify leading-tag parser recognizes [DONE RT-...] even without explicit --req envelope.
	rawSeat0Text := "[DONE " + rt.Seats[0].LastReqID + "] 同意按白名单落地，切勿泄露 sk-secret1234567890abcdef"
	parsedID, ok := parseRoundtableDoneFromText(rawSeat0Text)
	if !ok || !strings.EqualFold(parsedID, rt.Seats[0].LastReqID) {
		t.Fatalf("parseRoundtableDoneFromText failed to extract %q, got %q ok=%v", rt.Seats[0].LastReqID, parsedID, ok)
	}

	// Simulate authentic peer replies with matching srcPID/srcConvID.
	handled := rtMgr.OnPeerReply(parsedID, rawSeat0Text, rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
	if !handled {
		t.Fatalf("expected OnPeerReply to match seat 0 reqID %q", rt.Seats[0].LastReqID)
	}
	rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "[DONE "+rt.Seats[1].LastReqID+"] 建议加强 64KB 截断断言", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)
	rtMgr.OnPeerReply(rt.Seats[2].LastReqID, "[DONE "+rt.Seats[2].LastReqID+"] 前端已对齐字段 schema", rt.Seats[2].WTPID, rt.Seats[2].ConversationID, true)

	// Verify /ws/agy/chat event bus received roundtable_updated JSON frame!
	select {
	case rawEv := <-evCh:
		if !strings.Contains(string(rawEv), `"type":"roundtable_updated"`) {
			t.Fatalf("expected roundtable_updated event on /ws/agy/chat bus, got %s", string(rawEv))
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for roundtable_updated on /ws/agy/chat event bus")
	}

	// Verify GET /api/collab/roundtables/{id} reflects all 3 replied + redacted content.
	getReq := httptest.NewRequest(http.MethodGet, "/api/collab/roundtables/"+rt.RoundtableID, nil)
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET roundtable status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	var getResp struct {
		OK         bool             `json:"ok"`
		Roundtable CollabRoundtable `json:"roundtable"`
	}
	_ = json.Unmarshal(getRec.Body.Bytes(), &getResp)
	for _, s := range getResp.Roundtable.Seats {
		if s.State != roundtableSeatReplied || s.ReplyCount != 1 {
			t.Fatalf("expected seat %s replied (count=1), got state=%s count=%d", s.SeatID, s.State, s.ReplyCount)
		}
	}
	for _, m := range getResp.Roundtable.Messages {
		if strings.Contains(m.Content, "sk-secret1234567890abcdef") {
			t.Fatalf("roundtable message leaked secret token!")
		}
	}

	// Verify broadcast emitted roundtable_updated events.
	bcMu.Lock()
	bcCount := len(broadcasts)
	bcMu.Unlock()
	if bcCount < 4 {
		t.Fatalf("expected >=4 roundtable_updated broadcasts, got %d", bcCount)
	}

	// Verify persistence reload from disk.
	reloaded := newRoundtableManager(strings.TrimSuffix(rtMgr.path, "roundtables.json"), nil, nil)
	if got, ok := reloaded.Get(rt.RoundtableID); !ok || len(got.Messages) != len(getResp.Roundtable.Messages) {
		t.Fatalf("failed to reload persisted roundtable from roundtables.json")
	}

	// Advance to Round 2 via POST /next.
	nextReq := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/next", nil)
	nextRec := httptest.NewRecorder()
	mux.ServeHTTP(nextRec, nextReq)
	if nextRec.Code != http.StatusOK {
		t.Fatalf("POST /next failed: %d %s", nextRec.Code, nextRec.Body.String())
	}
	for i := 0; i < 3; i++ {
		select {
		case <-dispatchedDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for Round 2 fan-out")
		}
	}

	// Attempting Round 3 beyond max_rounds=2 -> 409 max_rounds_reached.
	nextReq2 := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/next", nil)
	nextRec2 := httptest.NewRecorder()
	mux.ServeHTTP(nextRec2, nextReq2)
	if nextRec2.Code != http.StatusConflict || !strings.Contains(nextRec2.Body.String(), "max_rounds_reached") {
		t.Fatalf("expected 409 max_rounds_reached, got %d %s", nextRec2.Code, nextRec2.Body.String())
	}
}

// Contract Test #6: Single-seat timeout does NOT block convergence; LLM failure falls back to rule_fallback;
// LLM success populates voice_llm summary_card.
func TestRoundtableTimeoutAndConvergeFallbackAndLLM(t *testing.T) {
	rtMgr, _, mux, advance := newTestRoundtableHarness(t)
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		return roundtableDeliverResult{Delivered: true}
	}
	rtMgr.summarizeFn = func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
		return nil, errors.New("simulated upstream LLM timeout")
	}

	rt, status, errCode, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:           "收敛超时降级验证",
		Selectors:       []string{"@架构师", "@小二", "@小喽喽"},
		MaxRounds:       2,
		RoundTimeoutSec: 120,
	})
	if status != http.StatusCreated || errCode != "" {
		t.Fatalf("create failed: %d %s", status, errCode)
	}

	// Only 2 of 3 seats reply; seat 2 stays silent.
	rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "方案 A 风险更低，建议优先落地", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
	rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "同意方案 A，但需要补充竞态单测", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)

	// Advance clock past round_timeout_sec (120s), still well under 15m TTL.
	advance(130 * time.Second)

	got, ok := rtMgr.Get(rt.RoundtableID)
	if !ok {
		t.Fatalf("roundtable missing")
	}
	if got.Seats[0].State != roundtableSeatReplied || got.Seats[1].State != roundtableSeatReplied {
		t.Fatalf("replied seats should remain replied")
	}
	if got.Seats[2].State != roundtableSeatTimedOut {
		t.Fatalf("silent seat should be marked timed_out, got %q", got.Seats[2].State)
	}

	// Converge should NOT be blocked by the timed_out seat and must fall back to rule_fallback.
	convReq := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/converge", nil)
	convRec := httptest.NewRecorder()
	mux.ServeHTTP(convRec, convReq)
	if convRec.Code != http.StatusOK {
		t.Fatalf("POST /converge failed: %d %s", convRec.Code, convRec.Body.String())
	}
	var convResp struct {
		OK         bool             `json:"ok"`
		Roundtable CollabRoundtable `json:"roundtable"`
	}
	_ = json.Unmarshal(convRec.Body.Bytes(), &convResp)
	if convResp.Roundtable.Status != roundtableStatusDone {
		t.Fatalf("expected status=DONE, got %q", convResp.Roundtable.Status)
	}
	card := convResp.Roundtable.SummaryCard
	if card == nil || card.GeneratedBy != "rule_fallback" {
		t.Fatalf("expected rule_fallback summary_card, got %+v", card)
	}
	if len(card.Consensus) == 0 || len(card.Divergences) == 0 || len(card.DecisionsNeeded) == 0 || card.RecommendedNextAction == "" {
		t.Fatalf("incomplete rule_fallback summary_card: %+v", card)
	}

	// Duplicate /converge on already DONE roundtable MUST be rejected with 409 already_done.
	convDupReq := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/converge", nil)
	convDupRec := httptest.NewRecorder()
	mux.ServeHTTP(convDupRec, convDupReq)
	if convDupRec.Code != http.StatusConflict || !strings.Contains(convDupRec.Body.String(), "already_done") {
		t.Fatalf("expected 409 already_done on duplicate converge, got %d %s", convDupRec.Code, convDupRec.Body.String())
	}

	// Also test happy-path voice_llm convergence.
	rtMgr.summarizeFn = func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
		return &RoundtableSummaryCard{
			Consensus:             []string{"全部同意保持单文件零冲突"},
			Divergences:           []RoundtableDivergence{},
			DecisionsNeeded:       []string{"确认上线窗口"},
			RecommendedNextAction: "立即合入并执行 winbuild 验收",
			GeneratedBy:           "voice_llm",
		}, nil
	}
	rt2, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:     "LLM 正常收敛测试",
		Selectors: []string{"@架构师", "@小二"},
	})
	rtMgr.OnPeerReply(rt2.Seats[0].LastReqID, "通过", rt2.Seats[0].WTPID, rt2.Seats[0].ConversationID, true)
	rtMgr.OnPeerReply(rt2.Seats[1].LastReqID, "通过", rt2.Seats[1].WTPID, rt2.Seats[1].ConversationID, true)
	final2, st2, _, _ := rtMgr.Converge(context.Background(), rt2.RoundtableID)
	if st2 != http.StatusOK || final2.SummaryCard == nil || final2.SummaryCard.GeneratedBy != "voice_llm" {
		t.Fatalf("expected voice_llm summary_card, got status=%d card=%+v", st2, final2.SummaryCard)
	}
}

// Contract Test #7: POST /stop immediately marks STOPPED, cancels unsent queued roundtable prompts
// without touching unrelated queued prompts, sends optional Ctrl+C to thinking seats, and blocks /next & /converge.
func TestRoundtableStopCancelsQueueAndCtrlC(t *testing.T) {
	rtMgr, mgr, mux, _ := newTestRoundtableHarness(t)
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		return roundtableDeliverResult{Delivered: true}
	}

	var ctrlCMu sync.Mutex
	var ctrlCPIDs []uint32
	rtMgr.sendCtrlCFn = func(wtPID uint32) error {
		ctrlCMu.Lock()
		ctrlCPIDs = append(ctrlCPIDs, wtPID)
		ctrlCMu.Unlock()
		return nil
	}

	rt, status, errCode, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:     "一键急停与队列撤销测试",
		Selectors: []string{"@架构师", "@小二"},
	})
	if status != http.StatusCreated || errCode != "" {
		t.Fatalf("create failed: %d %s", status, errCode)
	}

	// Seed 2 queued roundtable prompts + 1 unrelated normal prompt on seat 0 & seat 1.
	prefix := roundtableReqPrefix(rt.RoundtableID)
	_, _, _, _ = mgr.queues.EnqueuePeerMessage(rt.Seats[0].ConversationID, rt.Seats[0].WTPID, "rt msg 1", "", &PeerEnvelope{ReqID: prefix + "R1-S1", Kind: "req"}, nil)
	_, _, _, _ = mgr.queues.EnqueuePeerMessage(rt.Seats[1].ConversationID, rt.Seats[1].WTPID, "rt msg 2", "", &PeerEnvelope{ReqID: prefix + "R1-S2", Kind: "req"}, nil)
	_, _, _, _ = mgr.queues.EnqueuePeerMessage(rt.Seats[0].ConversationID, rt.Seats[0].WTPID, "unrelated peer msg", "", &PeerEnvelope{ReqID: "REQ-OTHER-01", Kind: "req"}, nil)

	// Mark seat 0 replied so only seat 1 is still thinking when /stop runs.
	rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "已回复", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)

	stopReq := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/stop", strings.NewReader(`{"send_ctrl_c":true}`))
	stopRec := httptest.NewRecorder()
	mux.ServeHTTP(stopRec, stopReq)
	if stopRec.Code != http.StatusOK {
		t.Fatalf("POST /stop failed: %d %s", stopRec.Code, stopRec.Body.String())
	}

	var stopResp struct {
		OK              bool             `json:"ok"`
		Roundtable      CollabRoundtable `json:"roundtable"`
		CancelledQueued int              `json:"cancelled_queued"`
		CtrlCSent       int              `json:"ctrl_c_sent"`
	}
	_ = json.Unmarshal(stopRec.Body.Bytes(), &stopResp)
	if !stopResp.OK || stopResp.Roundtable.Status != roundtableStatusStopped {
		t.Fatalf("expected STOPPED roundtable, got %+v", stopResp)
	}
	if stopResp.CancelledQueued != 2 {
		t.Fatalf("expected 2 cancelled roundtable queued items, got %d", stopResp.CancelledQueued)
	}
	if stopResp.CtrlCSent != 1 {
		t.Fatalf("expected Ctrl+C sent only to 1 thinking seat, got %d", stopResp.CtrlCSent)
	}
	ctrlCMu.Lock()
	if len(ctrlCPIDs) != 1 || ctrlCPIDs[0] != rt.Seats[1].WTPID {
		t.Fatalf("expected Ctrl+C to pid=%d, got %v", rt.Seats[1].WTPID, ctrlCPIDs)
	}
	ctrlCMu.Unlock()

	// Unrelated queued prompt on seat 0 MUST remain untouched.
	rem0 := mgr.queues.List(rt.Seats[0].ConversationID, rt.Seats[0].WTPID)
	if len(rem0) != 1 || rem0[0].PeerEnvelope == nil || rem0[0].PeerEnvelope.ReqID != "REQ-OTHER-01" {
		t.Fatalf("unrelated queued prompt was unexpectedly modified: %+v", rem0)
	}
	rem1 := mgr.queues.List(rt.Seats[1].ConversationID, rt.Seats[1].WTPID)
	if len(rem1) != 0 {
		t.Fatalf("expected seat 1 roundtable queue empty, got %d", len(rem1))
	}

	// Subsequent /next and /converge must be rejected with 409.
	for _, ep := range []string{"next", "converge"} {
		r := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/"+ep, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusConflict {
			t.Fatalf("expected 409 on /%s after /stop, got %d %s", ep, w.Code, w.Body.String())
		}
	}
}

// P1-3 regression: RoleBadge falls back to Role.Name (not Alias) when Badge is empty,
// and auto_advance=true automatically fans out Round 2 once all seats have replied.
func TestRoundtableAutoAdvanceAndRoleBadgeFallback(t *testing.T) {
	rtMgr, _, _, _ := newTestRoundtableHarness(t)

	var mu sync.Mutex
	var dispatchedReqs []string
	r2Done := make(chan struct{}, 4)
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		mu.Lock()
		dispatchedReqs = append(dispatchedReqs, reqID)
		mu.Unlock()
		if strings.Contains(reqID, "-R2-") {
			r2Done <- struct{}{}
		}
		return roundtableDeliverResult{Delivered: true}
	}

	rt, status, errCode, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:       "自动推进与角色徽章回退",
		Selectors:   []string{"@架构师", "@小二"},
		MaxRounds:   2,
		AutoAdvance: true,
	})
	if status != http.StatusCreated || errCode != "" {
		t.Fatalf("create failed: %d %s", status, errCode)
	}
	// Seat 1 has Alias="小二", Role.Badge="", Role.Name="后端开发" -> RoleBadge must be "后端开发".
	if rt.Seats[1].RoleBadge != "后端开发" {
		t.Fatalf("expected RoleBadge fallback to Role.Name '后端开发', got %q", rt.Seats[1].RoleBadge)
	}

	// Both seats reply to Round 1 -> auto_advance must automatically trigger Round 2!
	rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "R1 意见 A", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
	rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "R1 意见 B", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)

	for i := 0; i < 2; i++ {
		select {
		case <-r2Done:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for auto_advance Round 2 fan-out (%d/2)", i)
		}
	}
	got, ok := rtMgr.Get(rt.RoundtableID)
	if !ok || got.CurrentRound != 2 {
		t.Fatalf("expected roundtable auto-advanced to round 2, got %+v", got)
	}
}

// P0-2 regression: if POST /stop races with an in-flight deliverSeatFn that enqueues into mgr.queues,
// fanOutRoundLocked retroactively removes the stale queued item so zero residual prompts remain.
func TestRoundtableStopTOCTOUCleansRetroactiveQueue(t *testing.T) {
	rtMgr, mgr, _, _ := newTestRoundtableHarness(t)

	deliverStarted := make(chan struct{}, 2)
	allowEnqueue := make(chan struct{})
	enqueueDone := make(chan struct{}, 2)

	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		deliverStarted <- struct{}{}
		<-allowEnqueue
		_, _, _, err := mgr.queues.EnqueuePeerMessage(seat.ConversationID, seat.WTPID, prompt, "", env, nil)
		defer func() { enqueueDone <- struct{}{} }()
		return roundtableDeliverResult{Queued: err == nil, Err: err}
	}

	rt, status, errCode, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:     "Stop TOCTOU 队列防残留测试",
		Selectors: []string{"@架构师", "@小二"},
	})
	if status != http.StatusCreated || errCode != "" {
		t.Fatalf("create failed: %d %s", status, errCode)
	}

	// Wait until both goroutines have entered deliverSeatFn (past pre-check).
	for i := 0; i < 2; i++ {
		select {
		case <-deliverStarted:
		case <-time.After(2 * time.Second):
			t.Fatalf("deliver goroutine did not start")
		}
	}

	// Trigger Stop BEFORE the goroutines enqueue.
	_, _, _, st, _, _ := rtMgr.Stop(rt.RoundtableID, false)
	if st != http.StatusOK {
		t.Fatalf("Stop failed: %d", st)
	}

	// Release the in-flight goroutines so they finish enqueuing AFTER Stop.
	close(allowEnqueue)
	for i := 0; i < 2; i++ {
		select {
		case <-enqueueDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("enqueue goroutine did not finish")
		}
	}

	// Give post-check cleanup a brief tick to run removeQueuedPromptByReqID.
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		q0 := mgr.queues.List(rt.Seats[0].ConversationID, rt.Seats[0].WTPID)
		q1 := mgr.queues.List(rt.Seats[1].ConversationID, rt.Seats[1].WTPID)
		if len(q0) == 0 && len(q1) == 0 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("P0-2 TOCTOU violation: residual queued prompts left after Stop: q0=%d q1=%d",
		len(mgr.queues.List(rt.Seats[0].ConversationID, rt.Seats[0].WTPID)),
		len(mgr.queues.List(rt.Seats[1].ConversationID, rt.Seats[1].WTPID)))
}

// P2-1 regression: active voice-readonly-turn blocks non-human loopback Bearer callers from creating roundtables.
func TestRoundtableActiveLockBlocksNonHumanAgent(t *testing.T) {
	rtMgr, _, mux, _ := newTestRoundtableHarness(t)
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		return roundtableDeliverResult{Delivered: true}
	}

	// Seed an active voice-readonly-turn in an isolated state dir for this test.
	tmpHome := t.TempDir()
	t.Setenv("WT_MIRROR_STATE_DIR", tmpHome)
	t.Setenv("IFLYTERM_STATE_DIR", tmpHome)
	if err := WriteVoiceReadOnlyTurnInDir(tmpHome, VoiceReadOnlyTurnState{
		WTPID:          uint32(os.Getpid()),
		ConversationID: "11111111-1111-1111-1111-111111111111",
		AllowedRoots:   []string{tmpHome},
		StartedAtMs:    time.Now().UnixMilli(),
		ExpiresAtMs:    time.Now().Add(2 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("seed voice readonly lock: %v", err)
	}

	// Non-human Bearer agent call MUST be blocked with 403 forbidden_during_active_lock.
	req := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables", strings.NewReader(`{"topic":"锁期测试","selectors":["@架构师","@小二"]}`))
	req.Header.Set("Authorization", "Bearer fake_static_bearer_token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "forbidden_during_active_lock") {
		t.Fatalf("expected 403 forbidden_during_active_lock for Bearer agent, got %d %s", rec.Code, rec.Body.String())
	}

	// Verified human browser cookie session (wt_auth, no Bearer, no X-IFlyTerm-Client) MUST succeed.
	humanReq := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables", strings.NewReader(`{"topic":"锁期人类测试","selectors":["@架构师","@小二"]}`))
	humanReq.AddCookie(&http.Cookie{Name: "wt_auth", Value: "valid-session"})
	humanRec := httptest.NewRecorder()
	mux.ServeHTTP(humanRec, humanReq)
	if humanRec.Code != http.StatusCreated {
		t.Fatalf("expected verified human browser cookie to succeed (201), got %d %s", humanRec.Code, humanRec.Body.String())
	}
}
