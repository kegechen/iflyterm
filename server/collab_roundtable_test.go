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
	mgr.SetUINonces(newFedUINonceManager())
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
		if dc.env == nil || dc.env.HopCount != 1 || dc.env.MaxHops != 1 {
			t.Fatalf("expected HopCount=1 and MaxHops=1 for seat %s, got %+v", s.SeatID, dc.env)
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

	// Verified human browser memory session cookie (iflyterm_ui_sid issued via uiNonces) MUST succeed.
	uiSID := rtMgr.mgr.getUINonces().IssueBrowserSession()
	humanReq := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables", strings.NewReader(`{"topic":"锁期人类测试","selectors":["@架构师","@小二"]}`))
	humanReq.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: uiSID})
	humanRec := httptest.NewRecorder()
	mux.ServeHTTP(humanRec, humanReq)
	if humanRec.Code != http.StatusCreated {
		t.Fatalf("expected verified human iflyterm_ui_sid cookie to succeed (201), got %d %s", humanRec.Code, humanRec.Body.String())
	}
	var created struct {
		Roundtable CollabRoundtable `json:"roundtable"`
	}
	_ = json.Unmarshal(humanRec.Body.Bytes(), &created)

	// W3-P1-3: /converge MUST also enforce active lock guard for non-human Bearer callers.
	convAgentReq := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+created.Roundtable.RoundtableID+"/converge", nil)
	convAgentReq.Header.Set("Authorization", "Bearer fake_static_bearer_token")
	convAgentRec := httptest.NewRecorder()
	mux.ServeHTTP(convAgentRec, convAgentReq)
	if convAgentRec.Code != http.StatusForbidden || !strings.Contains(convAgentRec.Body.String(), "forbidden_during_active_lock") {
		t.Fatalf("expected 403 forbidden_during_active_lock for Bearer agent on /converge, got %d %s", convAgentRec.Code, convAgentRec.Body.String())
	}

	// W1-P1-EXP: once voice lock is cleared and only an EXPIRED active_fed_turn remains,
	// Bearer caller MUST NOT be falsely blocked by stale expired fed turn leftovers.
	_ = os.RemoveAll(voiceTurnStateDirFor(tmpHome))
	if err := WriteActiveFedTurn(FedActiveTurnState{
		WTPID:       uint32(os.Getpid()),
		ReqID:       "REQ-EXP-RT",
		Tier:        FedTierReadOnly,
		StartedAtMs: time.Now().Add(-10 * time.Minute).UnixMilli(),
		ExpiresAtMs: time.Now().Add(-5 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("seed expired fed turn: %v", err)
	}
	reqExp := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables", strings.NewReader(`{"topic":"过期联邦锁不应阻塞","selectors":["@架构师","@小二"]}`))
	reqExp.Header.Set("Authorization", "Bearer fake_static_bearer_token")
	recExp := httptest.NewRecorder()
	mux.ServeHTTP(recExp, reqExp)
	if recExp.Code != http.StatusCreated {
		t.Fatalf("W1-P1-EXP VIOLATION: expired active_fed_turn blocked roundtable create: %d %s", recExp.Code, recExp.Body.String())
	}
}

// W3-P1-1 regression:
// 1. Busy seat finishing an unrelated task (Stop hook) MUST NOT be harvested into the roundtable.
// 2. AutoAdvance R1->R2 refreshes per-seat BaselineItems outside m.mu and NEVER re-harvests R1 replies as R2.
func TestRoundtableStopIgnoresUnrelatedAndAutoAdvanceNoR1Bleed(t *testing.T) {
	rtMgr, _, _, _ := newTestRoundtableHarness(t)

	var trMu sync.Mutex
	transcripts := make(map[string]cachedTranscript)
	rtMgr.getTranscriptFn = func(convID string) (cachedTranscript, error) {
		trMu.Lock()
		defer trMu.Unlock()
		ct, ok := transcripts[convID]
		if !ok {
			return cachedTranscript{}, os.ErrNotExist
		}
		return ct, nil
	}
	setTranscript := func(convID string, items []AgyChatItem, runState string) {
		trMu.Lock()
		transcripts[convID] = cachedTranscript{
			items:    items,
			runState: runState,
		}
		trMu.Unlock()
	}

	c1 := "11111111-1111-1111-1111-111111111111"
	c2 := "22222222-2222-2222-2222-222222222222"
	setTranscript(c1, []AgyChatItem{
		{Seq: 1, Role: "user", Content: "手头的旧任务", Status: "done"},
		{Seq: 2, Role: "assistant", Content: "正在处理旧任务", Status: "running"},
	}, stateRunning)
	setTranscript(c2, []AgyChatItem{
		{Seq: 1, Role: "user", Content: "历史对话", Status: "done"},
		{Seq: 2, Role: "assistant", Content: "历史完成", Status: "done"},
	}, stateIdle)

	r2Dispatched := make(chan string, 4)
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		if strings.Contains(reqID, "-R2-") {
			r2Dispatched <- reqID
		}
		return roundtableDeliverResult{Delivered: true}
	}

	rt, status, errCode, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:       "防无关 Stop 误收与防 R1 串轮测试",
		Selectors:   []string{"@架构师", "@小二"},
		MaxRounds:   2,
		AutoAdvance: true,
	})
	if status != http.StatusCreated || errCode != "" {
		t.Fatalf("create failed: %d %s", status, errCode)
	}
	req1R1 := rt.Seats[0].LastReqID
	req2R1 := rt.Seats[1].LastReqID

	// Step 1: Seat 1 finishes its UNRELATED task and emits Stop -> MUST NOT be harvested!
	setTranscript(c1, []AgyChatItem{
		{Seq: 1, Role: "user", Content: "手头的旧任务", Status: "done"},
		{Seq: 2, Role: "assistant", Content: "正在处理旧任务", Status: "done"},
		{Seq: 3, Role: "assistant", Content: "手头的无关任务已经全部完成！", Status: "done"},
	}, stateIdle)
	rtMgr.OnSeatStopped(rt.Seats[0].WTPID, c1)

	gotAfterUnrelated, _ := rtMgr.Get(rt.RoundtableID)
	if gotAfterUnrelated.Seats[0].State != roundtableSeatThinking || len(gotAfterUnrelated.Messages) != 1 {
		t.Fatalf("W3-P1-1 VIOLATION: unrelated Stop reply was harvested! seat=%+v msgs=%+v", gotAfterUnrelated.Seats[0], gotAfterUnrelated.Messages)
	}

	// Step 2: Seat 1 & Seat 2 receive their actual R1 user prompts and produce R1 assistant replies.
	setTranscript(c1, []AgyChatItem{
		{Seq: 1, Role: "user", Content: "手头的旧任务", Status: "done"},
		{Seq: 2, Role: "assistant", Content: "正在处理旧任务", Status: "done"},
		{Seq: 3, Role: "assistant", Content: "手头的无关任务已经全部完成！", Status: "done"},
		{Seq: 4, Role: "user", Content: "[" + req1R1 + "] 圆桌议题", Status: "done"},
		{Seq: 5, Role: "assistant", Content: "架构师 R1 独立意见", Status: "done"},
	}, stateIdle)
	setTranscript(c2, []AgyChatItem{
		{Seq: 1, Role: "user", Content: "历史对话", Status: "done"},
		{Seq: 2, Role: "assistant", Content: "历史完成", Status: "done"},
		{Seq: 3, Role: "user", Content: "[" + req2R1 + "] 圆桌议题", Status: "done"},
		{Seq: 4, Role: "assistant", Content: "小二 R1 独立意见", Status: "done"},
	}, stateIdle)
	rtMgr.OnSeatStopped(rt.Seats[0].WTPID, c1)
	rtMgr.OnSeatStopped(rt.Seats[1].WTPID, c2)

	for i := 0; i < 2; i++ {
		select {
		case <-r2Dispatched:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected auto_advance to dispatch Round 2 (%d/2)", i)
		}
	}

	// Step 3: Now in Round 2 with transcripts UNCHANGED (still ending with R1 replies).
	// Calling Get / OnSeatStopped MUST NOT re-harvest R1 replies as R2!
	rtMgr.OnSeatStopped(rt.Seats[0].WTPID, c1)
	rtMgr.OnSeatStopped(rt.Seats[1].WTPID, c2)
	gotR2, _ := rtMgr.Get(rt.RoundtableID)
	if gotR2.CurrentRound != 2 {
		t.Fatalf("expected CurrentRound=2, got %d", gotR2.CurrentRound)
	}
	for _, s := range gotR2.Seats {
		if s.State != roundtableSeatThinking || s.ReplyCount != 1 {
			t.Fatalf("W3-P1-1 VIOLATION: R1 reply bled into R2 for seat %s: %+v", s.SeatID, s)
		}
	}
	if len(gotR2.Messages) != 3 { // 1 topic + 2 R1 opinions, ZERO R2 rebuttals
		t.Fatalf("expected exactly 3 messages (no R1->R2 bleed), got %d: %+v", len(gotR2.Messages), gotR2.Messages)
	}
}

// W3-P1-3 regression: /converge purges unsent queued roundtable prompts, RelayTransportWeb blocks
// large fan-out / auto_advance / send_ctrl_c, and collectBlockedLoopbackPortsForRoundtable captures daemon ports.
func TestRoundtableConvergePurgesQueueTempWebAndBlockedPorts(t *testing.T) {
	rtMgr, mgr, mux, _ := newTestRoundtableHarness(t)
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		return roundtableDeliverResult{Delivered: true}
	}
	rtMgr.summarizeFn = func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
		return &RoundtableSummaryCard{
			Consensus:             []string{"一致通过"},
			Divergences:           []RoundtableDivergence{},
			DecisionsNeeded:       []string{"无"},
			RecommendedNextAction: "收尾",
			GeneratedBy:           "voice_llm",
		}, nil
	}

	// 1. /converge clears queued roundtable prompts while preserving unrelated prompts.
	rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:     "收敛清队列测试",
		Selectors: []string{"@架构师", "@小二"},
	})
	if st != http.StatusCreated {
		t.Fatalf("create failed: %d", st)
	}
	prefix := roundtableReqPrefix(rt.RoundtableID)
	_, _, _, _ = mgr.queues.EnqueuePeerMessage(rt.Seats[0].ConversationID, rt.Seats[0].WTPID, "pending rt", "", &PeerEnvelope{ReqID: prefix + "R1-S1", Kind: "req"}, nil)
	_, _, _, _ = mgr.queues.EnqueuePeerMessage(rt.Seats[0].ConversationID, rt.Seats[0].WTPID, "keep other", "", &PeerEnvelope{ReqID: "REQ-KEEP-01", Kind: "req"}, nil)

	_, convSt, _, _ := rtMgr.Converge(context.Background(), rt.RoundtableID)
	if convSt != http.StatusOK {
		t.Fatalf("Converge failed: %d", convSt)
	}
	rem := mgr.queues.List(rt.Seats[0].ConversationID, rt.Seats[0].WTPID)
	if len(rem) != 1 || rem[0].PeerEnvelope == nil || rem[0].PeerEnvelope.ReqID != "REQ-KEEP-01" {
		t.Fatalf("expected /converge to purge only roundtable queued prompts, remaining=%+v", rem)
	}

	// 2. RelayTransportWeb restrictions (403 forbidden_in_temp_web).
	withTempWeb := func(r *http.Request) *http.Request {
		return r.WithContext(context.WithValue(r.Context(), relayDeviceCtxKey, RelayAuthContext{
			Transport:    RelayTransportWeb,
			WebSessionID: "web-temp-1",
			GatewayFP:    "gw-fp-1",
		}))
	}

	// 2a. 3-seat fan-out in temp web -> 403 forbidden_in_temp_web.
	rBig := withTempWeb(httptest.NewRequest(http.MethodPost, "/api/collab/roundtables", strings.NewReader(`{"topic":"大扇出","selectors":["@架构师","@小二","@小喽喽"]}`)))
	wBig := httptest.NewRecorder()
	mux.ServeHTTP(wBig, rBig)
	if wBig.Code != http.StatusForbidden || !strings.Contains(wBig.Body.String(), "forbidden_in_temp_web") {
		t.Fatalf("expected 403 forbidden_in_temp_web for 3-seat fan-out in temp web, got %d %s", wBig.Code, wBig.Body.String())
	}

	// 2b. auto_advance=true in temp web -> 403 forbidden_in_temp_web.
	rAuto := withTempWeb(httptest.NewRequest(http.MethodPost, "/api/collab/roundtables", strings.NewReader(`{"topic":"自动推进","selectors":["@架构师","@小二"],"auto_advance":true}`)))
	wAuto := httptest.NewRecorder()
	mux.ServeHTTP(wAuto, rAuto)
	if wAuto.Code != http.StatusForbidden || !strings.Contains(wAuto.Body.String(), "forbidden_in_temp_web") {
		t.Fatalf("expected 403 forbidden_in_temp_web for auto_advance in temp web, got %d %s", wAuto.Code, wAuto.Body.String())
	}

	// 2c. 2-seat single-round in temp web succeeds; /stop with send_ctrl_c=true is blocked (403); soft /stop succeeds.
	rOK := withTempWeb(httptest.NewRequest(http.MethodPost, "/api/collab/roundtables", strings.NewReader(`{"topic":"双席单轮","selectors":["@架构师","@小二"]}`)))
	wOK := httptest.NewRecorder()
	mux.ServeHTTP(wOK, rOK)
	if wOK.Code != http.StatusCreated {
		t.Fatalf("expected 201 for 2-seat single-round in temp web, got %d %s", wOK.Code, wOK.Body.String())
	}
	var tempRT struct {
		Roundtable CollabRoundtable `json:"roundtable"`
	}
	_ = json.Unmarshal(wOK.Body.Bytes(), &tempRT)

	rCtrlC := withTempWeb(httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+tempRT.Roundtable.RoundtableID+"/stop", strings.NewReader(`{"send_ctrl_c":true}`)))
	wCtrlC := httptest.NewRecorder()
	mux.ServeHTTP(wCtrlC, rCtrlC)
	if wCtrlC.Code != http.StatusForbidden || !strings.Contains(wCtrlC.Body.String(), "forbidden_in_temp_web") {
		t.Fatalf("expected 403 forbidden_in_temp_web for send_ctrl_c in temp web, got %d %s", wCtrlC.Code, wCtrlC.Body.String())
	}
	rSoftStop := withTempWeb(httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+tempRT.Roundtable.RoundtableID+"/stop", strings.NewReader(`{"send_ctrl_c":false}`)))
	wSoftStop := httptest.NewRecorder()
	mux.ServeHTTP(wSoftStop, rSoftStop)
	if wSoftStop.Code != http.StatusOK {
		t.Fatalf("expected soft stop in temp web to succeed, got %d %s", wSoftStop.Code, wSoftStop.Body.String())
	}

	// 3. collectBlockedLoopbackPortsForRoundtable captures local web.json & admin.json ports.
	stDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(stDir, "web.json"), []byte(`{"pid":1,"port":17681,"token":"tok"}`), 0o600)
	_ = os.WriteFile(filepath.Join(stDir, "admin.json"), []byte(`{"addr":"127.0.0.1:17682","token":"adm"}`), 0o600)
	ports := collectBlockedLoopbackPortsForRoundtable(stDir)
	portSet := make(map[uint16]bool, len(ports))
	for _, p := range ports {
		portSet[p] = true
	}
	if !portSet[17681] || !portSet[17682] {
		t.Fatalf("expected blocked loopback ports to include 17681 & 17682, got %v", ports)
	}
}

// Regression P0-LIVE-ROUNDTABLE-ALIAS: real agyManager (WITHOUT mocking rtMgr.listTabsFn) MUST
// enrich live tabs with Alias and Role so creating a roundtable by @alias ("@架构师", "@test")
// or by numeric PID resolves seats and preserves real Alias, RoleBadge, and ColorSlot.
func TestRoundtableCreateByAliasWithRealAgyManager(t *testing.T) {
	dir := t.TempDir()
	const (
		archPID  uint32 = 32876
		testPID  uint32 = 42332
		archConv        = "76932c49-7d60-4043-ab3a-c02849fab8e8"
		testConv        = "d675b7ba-edf9-40a5-96ee-06a5e32623f6"
	)
	startedAt := time.Now().UTC().Truncate(time.Second)

	origListLive := listLiveSessionsForTabsFn
	listLiveSessionsForTabsFn = func() []liveSession {
		return []liveSession{
			{
				Info: SessionInfo{PID: archPID, Title: "架构设计，方案评审", Cwd: dir, StartedAt: startedAt, LastActivity: startedAt},
			},
			{
				Info: SessionInfo{PID: testPID, Title: "测试 A", Cwd: dir, StartedAt: startedAt, LastActivity: startedAt},
			},
		}
	}
	t.Cleanup(func() { listLiveSessionsForTabsFn = origListLive })

	mgr := newAgyManager()
	mgr.queues = newAgyQueueStore(filepath.Join(dir, "queues.json"))
	mgr.aliases = newAgyAliasStore(filepath.Join(dir, "aliases.json"))
	mgr.roles = newAgyRoleStore(filepath.Join(dir, "roles.json"))
	mgr.SetUINonces(newFedUINonceManager())

	mgr.mu.Lock()
	mgr.bindingsByWT[archPID] = agyBinding{
		WTPID: archPID, ConversationID: archConv, Provider: providerAgy,
		Source: "hook", SessionStartedAt: startedAt, UpdatedAt: startedAt,
	}
	mgr.bindingsByWT[testPID] = agyBinding{
		WTPID: testPID, ConversationID: testConv, Provider: providerAgy,
		Source: "hook", SessionStartedAt: startedAt, UpdatedAt: startedAt,
	}
	mgr.mu.Unlock()

	if _, _, err := mgr.aliases.Set(archConv, archPID, "架构师", false, nil); err != nil {
		t.Fatalf("aliases.Set(架构师): %v", err)
	}
	if _, _, err := mgr.aliases.Set(testConv, testPID, "test", false, nil); err != nil {
		t.Fatalf("aliases.Set(test): %v", err)
	}
	// Use colors distinct from defaultSeatColorSlot (indigo/amber) to verify real Role ColorSlot is preserved.
	if _, err := mgr.roles.Set(archConv, archPID, SessionRoleInput{
		RoleID: "custom", Name: "架构设计", Badge: "架构师", Color: "violet", Prompt: "负责架构评审",
	}); err != nil {
		t.Fatalf("roles.Set(架构师): %v", err)
	}
	if _, err := mgr.roles.Set(testConv, testPID, SessionRoleInput{
		RoleID: "custom", Name: "测试验证", Badge: "测试", Color: "emerald", Prompt: "负责测试验收",
	}); err != nil {
		t.Fatalf("roles.Set(test): %v", err)
	}

	// Verify listLiveTabsOnly / listLiveTabsEnriched both expose Alias & Role directly.
	tabs := mgr.listLiveTabsOnly(nil)
	if len(tabs) != 2 {
		t.Fatalf("expected 2 live tabs, got %d", len(tabs))
	}
	for _, tab := range tabs {
		if tab.WTPID == archPID && (tab.Alias != "架构师" || tab.Role == nil || tab.Role.Badge != "架构师" || tab.Role.Color != "violet") {
			t.Fatalf("listLiveTabsOnly missing arch alias/role: %+v", tab)
		}
		if tab.WTPID == testPID && (tab.Alias != "test" || tab.Role == nil || tab.Role.Badge != "测试" || tab.Role.Color != "emerald") {
			t.Fatalf("listLiveTabsOnly missing test alias/role: %+v", tab)
		}
	}

	// Wire real roundtableManager WITHOUT mocking rtMgr.listTabsFn!
	rtMgr := newRoundtableManager(dir, mgr, nil)
	rtMgr.isAliveFn = func(pid uint32) bool { return pid == archPID || pid == testPID }
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		return roundtableDeliverResult{Delivered: true}
	}
	mux := http.NewServeMux()
	registerCollabRoundtableRoutes(mux, nil, rtMgr)

	// 1. Create roundtable via @alias selectors ("@架构师", "@test")
	reqAlias := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables", strings.NewReader(`{"topic":"别名发起圆桌回归","selectors":["@架构师","@test"]}`))
	recAlias := httptest.NewRecorder()
	mux.ServeHTTP(recAlias, reqAlias)
	if recAlias.Code != http.StatusCreated {
		t.Fatalf("expected 201 creating roundtable by @alias, got %d: %s", recAlias.Code, recAlias.Body.String())
	}
	var respAlias struct {
		OK         bool             `json:"ok"`
		Roundtable CollabRoundtable `json:"roundtable"`
	}
	if err := json.Unmarshal(recAlias.Body.Bytes(), &respAlias); err != nil {
		t.Fatalf("decode roundtable response: %v", err)
	}
	if len(respAlias.Roundtable.Seats) != 2 {
		t.Fatalf("expected 2 seats, got %+v", respAlias.Roundtable.Seats)
	}
	s0, s1 := respAlias.Roundtable.Seats[0], respAlias.Roundtable.Seats[1]
	if s0.WTPID != archPID || s0.Alias != "架构师" || s0.RoleBadge != "架构师" || s0.ColorSlot != "violet" {
		t.Fatalf("seat 0 lost alias/role metadata: %+v", s0)
	}
	if s1.WTPID != testPID || s1.Alias != "test" || s1.RoleBadge != "测试" || s1.ColorSlot != "emerald" {
		t.Fatalf("seat 1 lost alias/role metadata: %+v", s1)
	}

	// 2. Create roundtable via numeric PIDs -> MUST also preserve real Alias, RoleBadge, and ColorSlot!
	reqPID := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables", strings.NewReader(`{"topic":"PID 发起圆桌回归","selectors":["32876","42332"]}`))
	recPID := httptest.NewRecorder()
	mux.ServeHTTP(recPID, reqPID)
	if recPID.Code != http.StatusCreated {
		t.Fatalf("expected 201 creating roundtable by PID, got %d: %s", recPID.Code, recPID.Body.String())
	}
	var respPID struct {
		Roundtable CollabRoundtable `json:"roundtable"`
	}
	if err := json.Unmarshal(recPID.Body.Bytes(), &respPID); err != nil {
		t.Fatalf("decode PID roundtable response: %v", err)
	}
	p0, p1 := respPID.Roundtable.Seats[0], respPID.Roundtable.Seats[1]
	if p0.Alias != "架构师" || p0.RoleBadge != "架构师" || p0.ColorSlot != "violet" ||
		p1.Alias != "test" || p1.RoleBadge != "测试" || p1.ColorSlot != "emerald" {
		t.Fatalf("PID roundtable lost real alias/role/color: s0=%+v s1=%+v", p0, p1)
	}
}
