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
	"unicode/utf8"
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
	rtMgr.defaultSpeakPacingMs = 0 // Legacy v1/v2 synchronous tests; v3 tests explicitly exercise SpeakPacingMs > 0.
	t.Cleanup(func() { rtMgr.Close() })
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

	// 1. max_rounds > 4 -> 400 invalid_max_rounds (v3 supports 1~4 rounds; default 3)
	rec := postCreate(`{"topic":"评审","selectors":["@架构师","@小二"],"max_rounds":5}`)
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

	// Create 3-seat review roundtable (max_rounds=2, manual mode to explicitly test POST /next).
	req := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables", strings.NewReader(`{
		"topic": "审查 v1.2.0 Doctor 与圆桌安全边界",
		"selectors": ["@架构师", "#2222", "1003"],
		"mode": "review",
		"max_rounds": 2,
		"auto_advance": false,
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
		if dc.env == nil || dc.env.HopCount != 0 || dc.env.MaxHops != 1 {
			t.Fatalf("expected HopCount=0 and MaxHops=1 (0-based inbound hop) for seat %s, got %+v", s.SeatID, dc.env)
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
	defer reloaded.Close()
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
		AutoAdvance:     boolPtr(false),
		AutoConverge:    boolPtr(false),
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
		Topic:        "LLM 正常收敛测试",
		Selectors:    []string{"@架构师", "@小二"},
		AutoAdvance:  boolPtr(false),
		AutoConverge: boolPtr(false),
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
		AutoAdvance: boolPtr(true),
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
		Topic:        "防无关 Stop 误收与防 R1 串轮测试",
		Selectors:    []string{"@架构师", "@小二"},
		MaxRounds:    2,
		AutoAdvance:  boolPtr(true),
		AutoConverge: boolPtr(false),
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

	// 2d. P1-2 regression: Temp Web MUST NOT advance a 2-seat multi-round roundtable via POST /next (403 forbidden_in_temp_web).
	rtMulti, stMulti, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:        "双席多轮防 Temp Web 推进",
		Selectors:    []string{"@架构师", "@小二"},
		MaxRounds:    2,
		AutoAdvance:  boolPtr(false),
		AutoConverge: boolPtr(false),
	})
	if stMulti != http.StatusCreated {
		t.Fatalf("create multi-round failed: %d", stMulti)
	}
	rTempNext := withTempWeb(httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rtMulti.RoundtableID+"/next", nil))
	wTempNext := httptest.NewRecorder()
	mux.ServeHTTP(wTempNext, rTempNext)
	if wTempNext.Code != http.StatusForbidden || !strings.Contains(wTempNext.Body.String(), "forbidden_in_temp_web") {
		t.Fatalf("P1-2 VIOLATION: Temp Web POST /next must return 403 forbidden_in_temp_web, got %d %s", wTempNext.Code, wTempNext.Body.String())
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
	t.Cleanup(func() { rtMgr.Close() })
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


// ============================================================================
// Roundtable 2.0 + P0 Zero-Mock End-to-End Integration Tests
// ============================================================================

// P0 Real Integration Test #1 (ZERO Mock on deliverSeatFn):
// Exercises the REAL chain: Create -> fanOutRoundLocked (HopCount=0, MaxHops=1) ->
// defaultDeliverSeat -> dispatchDirectPrompt -> peerState.EvaluateAndReserve -> directSendPromptFn.
// Verifies:
//   1. Both seats pass peerState.EvaluateAndReserve (Dropped==false, Delivered==true) and reach directSendPromptFn.
//   2. peerState records landed HopCount==1, MaxHops==1.
//   3. A secondary cascade attempt (HopCount=1, MaxHops=1) is strictly rejected with hop_limit_exceeded!
func TestRoundtableP0RealDeliverChainNoMock(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WT_MIRROR_STATE_DIR", dir)
	t.Setenv("IFLYTERM_STATE_DIR", dir)

	const (
		pid1  uint32 = 31001
		pid2  uint32 = 31002
		conv1        = "aaaaaaaa-1111-1111-1111-111111111111"
		conv2        = "bbbbbbbb-2222-2222-2222-222222222222"
	)
	startedAt := time.Now().UTC().Truncate(time.Second)

	origListLive := listLiveSessionsForTabsFn
	listLiveSessionsForTabsFn = func() []liveSession {
		return []liveSession{
			{Info: SessionInfo{PID: pid1, Title: "架构师", Cwd: dir, StartedAt: startedAt, LastActivity: startedAt}},
			{Info: SessionInfo{PID: pid2, Title: "测试", Cwd: dir, StartedAt: startedAt, LastActivity: startedAt}},
		}
	}
	t.Cleanup(func() { listLiveSessionsForTabsFn = origListLive })

	mgr := newAgyManager()
	mgr.queues = newAgyQueueStore(filepath.Join(dir, "queues.json"))
	mgr.peerState = newPeerCollabStore(filepath.Join(dir, "peer-collab-state.json"))
	mgr.aliases = newAgyAliasStore(filepath.Join(dir, "aliases.json"))
	mgr.roles = newAgyRoleStore(filepath.Join(dir, "roles.json"))
	mgr.SetUINonces(newFedUINonceManager())
	mgr.mu.Lock()
	mgr.bindingsByWT[pid1] = agyBinding{WTPID: pid1, ConversationID: conv1, Provider: providerAgy, Source: "hook", SessionStartedAt: startedAt, UpdatedAt: startedAt}
	mgr.bindingsByWT[pid2] = agyBinding{WTPID: pid2, ConversationID: conv2, Provider: providerAgy, Source: "hook", SessionStartedAt: startedAt, UpdatedAt: startedAt}
	mgr.mu.Unlock()
	_, _, _ = mgr.aliases.Set(conv1, pid1, "架构师", false, nil)
	_, _, _ = mgr.aliases.Set(conv2, pid2, "test", false, nil)

	// Stub ONLY the lowest-level PTY writer (directSendPromptFn); NEVER mock deliverSeatFn!
	var sentMu sync.Mutex
	sentByPID := make(map[uint32]string)
	sentCh := make(chan uint32, 4)
	origDirectSend := directSendPromptFn
	directSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		sentMu.Lock()
		sentByPID[wtPID] = text
		sentMu.Unlock()
		sentCh <- wtPID
		return nil
	}
	t.Cleanup(func() { directSendPromptFn = origDirectSend })

	rtMgr := newRoundtableManager(dir, mgr, func(uint32) string { return "" })
	t.Cleanup(func() { rtMgr.Close() })
	rtMgr.isAliveFn = func(pid uint32) bool { return pid == pid1 || pid == pid2 }
	mgr.roundtables = rtMgr

	rt, status, errCode, errMsg := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:     "P0 真实链路零丢单验证",
		Selectors: []string{"@架构师", "@test"},
	})
	if status != http.StatusCreated || errCode != "" {
		t.Fatalf("Create failed: status=%d code=%s msg=%s", status, errCode, errMsg)
	}

	for i := 0; i < 2; i++ {
		select {
		case <-sentCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for real directSendPromptFn (%d/2 delivered)", i)
		}
	}

	sentMu.Lock()
	txt1 := sentByPID[pid1]
	txt2 := sentByPID[pid2]
	sentMu.Unlock()
	if !strings.Contains(txt1, "["+rt.Seats[0].LastReqID+"]") {
		t.Fatalf("seat 1 prompt missing reqID %q: %q", rt.Seats[0].LastReqID, txt1)
	}
	if !strings.Contains(txt2, "["+rt.Seats[1].LastReqID+"]") {
		t.Fatalf("seat 2 prompt missing reqID %q: %q", rt.Seats[1].LastReqID, txt2)
	}

	// Verify peerState recorded landed HopCount==1, MaxHops==1 for both seats (wait briefly for post-send Commit).
	for _, s := range rt.Seats {
		var rec *PeerReqRecord
		var ok bool
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			rec, ok = mgr.peerState.Get(s.LastReqID)
			if ok && rec != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !ok || rec == nil {
			t.Fatalf("expected peerState record for %s", s.LastReqID)
		}
		if rec.HopCount != 1 || rec.MaxHops != 1 || rec.State != peerStateStateOpen {
			t.Fatalf("expected HopCount=1 MaxHops=1 State=OPEN for %s, got %+v", s.LastReqID, rec)
		}
	}
	// Ensure any concurrent Commit->persistSnapshot finishes writing before Windows t.TempDir() cleanup.
	mgr.peerState.persistMu.Lock()
	mgr.peerState.persistMu.Unlock()
	rtMgr.persistMu.Lock()
	rtMgr.persistMu.Unlock()

	// Verify secondary cascade from a seat (HopCount=1, MaxHops=1) is strictly blocked with hop_limit_exceeded!
	cascadeEnv := &PeerEnvelope{
		MsgID:       "rtmsg_cascade_test",
		ReqID:       "REQ-CASCADE-01",
		Kind:        "req",
		HopCount:    1,
		MaxHops:     1,
		CreatedAtMs: time.Now().UnixMilli(),
		TTLSec:      180,
	}
	resv, dec := mgr.peerState.EvaluateAndReserve(cascadeEnv, conv2, pid2, conv1)
	if resv != nil || dec.Allow || !dec.Dropped || dec.DropReason != "hop_limit_exceeded" {
		t.Fatalf("expected secondary cascade (HopCount=1, MaxHops=1) blocked with hop_limit_exceeded, got resv=%v dec=%+v", resv, dec)
	}
}

// P0 Real Integration Test #2 (ZERO Mock on deliverSeatFn):
// Verifies that when defaultDeliverSeat encounters real errors or peerState drops:
//   1. Seat transitions immediately (<1s) to "failed" with readable error_reason.
//   2. A kind="system" event message is appended to Messages.
//   3. When ALL seats fail, roundtable immediately exits RUNNING -> STOPPED instead of hanging 180s.
func TestRoundtableP0RealDeliverFailureAndDropImmediateExit(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WT_MIRROR_STATE_DIR", dir)
	t.Setenv("IFLYTERM_STATE_DIR", dir)

	const (
		pid1  uint32 = 32001
		pid2  uint32 = 32002
		conv1        = "cccccccc-1111-1111-1111-111111111111"
		conv2        = "dddddddd-2222-2222-2222-222222222222"
	)
	startedAt := time.Now().UTC().Truncate(time.Second)

	origListLive := listLiveSessionsForTabsFn
	listLiveSessionsForTabsFn = func() []liveSession {
		return []liveSession{
			{Info: SessionInfo{PID: pid1, Title: "席位1", Cwd: dir, StartedAt: startedAt, LastActivity: startedAt}},
			{Info: SessionInfo{PID: pid2, Title: "席位2", Cwd: dir, StartedAt: startedAt, LastActivity: startedAt}},
		}
	}
	t.Cleanup(func() { listLiveSessionsForTabsFn = origListLive })

	mgr := newAgyManager()
	mgr.queues = newAgyQueueStore(filepath.Join(dir, "queues.json"))
	mgr.peerState = newPeerCollabStore(filepath.Join(dir, "peer-collab-state.json"))
	mgr.aliases = newAgyAliasStore(filepath.Join(dir, "aliases.json"))
	mgr.SetUINonces(newFedUINonceManager())
	mgr.mu.Lock()
	mgr.bindingsByWT[pid1] = agyBinding{WTPID: pid1, ConversationID: conv1, Provider: providerAgy, Source: "hook", SessionStartedAt: startedAt, UpdatedAt: startedAt}
	mgr.bindingsByWT[pid2] = agyBinding{WTPID: pid2, ConversationID: conv2, Provider: providerAgy, Source: "hook", SessionStartedAt: startedAt, UpdatedAt: startedAt}
	mgr.mu.Unlock()
	_, _, _ = mgr.aliases.Set(conv1, pid1, "席1", false, nil)
	_, _, _ = mgr.aliases.Set(conv2, pid2, "席2", false, nil)

	// Make directSendPromptFn fail for BOTH seats (simulating dead PTY/broker).
	origDirectSend := directSendPromptFn
	directSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		return errors.New("broker pipe offline")
	}
	t.Cleanup(func() { directSendPromptFn = origDirectSend })

	rtMgr := newRoundtableManager(dir, mgr, func(uint32) string { return "" })
	t.Cleanup(func() { rtMgr.Close() })
	rtMgr.isAliveFn = func(pid uint32) bool { return pid == pid1 || pid == pid2 }
	mgr.roundtables = rtMgr

	var evMu sync.Mutex
	var failEvents []map[string]any
	origBC := rtMgr.broadcastFn
	rtMgr.broadcastFn = func(ev map[string]any) {
		evMu.Lock()
		failEvents = append(failEvents, ev)
		evMu.Unlock()
		origBC(ev)
	}

	// 1. All seats fail -> immediately exits RUNNING into STOPPED (never waits 180s).
	rt, status, errCode, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:     "全员失败即时中止验证",
		Selectors: []string{"@席1", "@席2"},
	})
	if status != http.StatusCreated || errCode != "" {
		t.Fatalf("Create failed: %d %s", status, errCode)
	}

	deadline := time.Now().Add(2 * time.Second)
	var finalRT *CollabRoundtable
	for time.Now().Before(deadline) {
		got, _ := rtMgr.Get(rt.RoundtableID)
		evMu.Lock()
		hasAbort := false
		for _, ev := range failEvents {
			if lm, ok := ev["latest_message"].(*RoundtableMessage); ok && lm != nil && strings.Contains(lm.Content, "已自动中止") {
				hasAbort = true
				break
			}
		}
		evMu.Unlock()
		if got != nil && got.Status == roundtableStatusStopped && hasAbort {
			finalRT = got
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if finalRT == nil {
		cur, _ := rtMgr.Get(rt.RoundtableID)
		t.Fatalf("expected all-failed roundtable to exit RUNNING -> STOPPED immediately, got %+v", cur)
	}
	// Verify every emitted roundtable_updated frame has a strictly increasing unique event_seq
	// (prevents duplicate event_seq causing Web/Android to drop the final auto-abort message).
	evMu.Lock()
	evsCopy := append([]map[string]any(nil), failEvents...)
	evMu.Unlock()
	seenSeq := make(map[uint64]bool)
	sawAbortEv := false
	for _, ev := range evsCopy {
		seq, _ := ev["event_seq"].(uint64)
		if seq == 0 {
			t.Fatalf("expected non-zero event_seq in broadcast: %+v", ev)
		}
		if seenSeq[seq] {
			t.Fatalf("P1-NEW VIOLATION: duplicate event_seq=%d emitted across broadcasts: %+v", seq, evsCopy)
		}
		seenSeq[seq] = true
		if lm, ok := ev["latest_message"].(*RoundtableMessage); ok && lm != nil && strings.Contains(lm.Content, "已自动中止") {
			sawAbortEv = true
		}
	}
	if !sawAbortEv {
		t.Fatalf("expected broadcast frame carrying auto-abort system message, got %+v", evsCopy)
	}
	for _, s := range finalRT.Seats {
		if s.State != roundtableSeatFailed || !strings.Contains(s.ErrorReason, "broker pipe offline") {
			t.Fatalf("expected seat %s state=failed with error_reason, got %+v", s.SeatID, s)
		}
	}
	hasSysFail := false
	hasSysAbort := false
	for _, msg := range finalRT.Messages {
		if msg.Kind == "system" && strings.Contains(msg.Content, "投递失败") {
			hasSysFail = true
		}
		if msg.Kind == "system" && strings.Contains(msg.Content, "已自动中止") {
			hasSysAbort = true
		}
	}
	if !hasSysFail || !hasSysAbort {
		t.Fatalf("expected system failure & auto-abort messages, got %+v", finalRT.Messages)
	}

	// 2. Verify defaultDeliverSeat propagates real peerState Dropped/DropReason cleanly.
	dropRes := rtMgr.defaultDeliverSeat(context.Background(), finalRT.Seats[0], "RT-DROP01-R1-S1", "hello", &PeerEnvelope{
		MsgID:       "msg_hop_drop",
		ReqID:       "RT-DROP01-R1-S1",
		Kind:        "req",
		HopCount:    1,
		MaxHops:     1,
		CreatedAtMs: time.Now().UnixMilli(),
		TTLSec:      180,
	})
	if dropRes.Delivered || !dropRes.Dropped || dropRes.DropReason != "hop_limit_exceeded" {
		t.Fatalf("expected defaultDeliverSeat to propagate Dropped=true DropReason=hop_limit_exceeded, got %+v", dropRes)
	}
}

// P0 Real Integration Test #3 (ZERO Mock on deliverSeatFn):
// Exercises real busy-seat peerMailbox.Enqueue -> seat state "queued" -> agy_queue.DrainOnce ->
// OnSeatDispatchedFromMailbox callback -> seat state "thinking" + deadline extension + reply collection!
func TestRoundtableP0RealPeerMailboxEnqueueDrainAndCallback(t *testing.T) {
	setupIsolatedBrainEnv(t)
	dir := stateRootDir()
	t.Setenv("IFLYTERM_STATE_DIR", dir)

	pidBusy := uint32(os.Getpid())
	const (
		pidIdle uint32 = 33002
		conv1          = "eeeeeeee-1111-1111-1111-111111111111"
		conv2          = "ffffffff-2222-2222-2222-222222222222"
	)
	startedAt := time.Now().UTC().Truncate(time.Second)

	// Write a real SessionFile for pidBusy (os.Getpid()) so real DrainOnce -> resolveBindingFast binds it cleanly.
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, _ := json.Marshal(SessionFile{PID: pidBusy, StartedAt: startedAt, Title: "忙席", Cwd: dir})
	if err := os.WriteFile(filepath.Join(sessionsDir(), "rt-busy-seat.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	origListLive := listLiveSessionsForTabsFn
	listLiveSessionsForTabsFn = func() []liveSession {
		return []liveSession{
			{Info: SessionInfo{PID: pidBusy, Title: "忙席", Cwd: dir, StartedAt: startedAt, LastActivity: startedAt}},
			{Info: SessionInfo{PID: pidIdle, Title: "闲席", Cwd: dir, StartedAt: startedAt, LastActivity: startedAt}},
		}
	}
	t.Cleanup(func() { listLiveSessionsForTabsFn = origListLive })

	mgr := newAgyManager()
	mgr.queues = newAgyQueueStore(filepath.Join(dir, "queues.json"))
	mgr.peerState = newPeerCollabStore(filepath.Join(dir, "peer-collab-state.json"))
	mgr.aliases = newAgyAliasStore(filepath.Join(dir, "aliases.json"))
	mgr.roles = newAgyRoleStore(filepath.Join(dir, "roles.json"))
	mgr.SetUINonces(newFedUINonceManager())
	mgr.mu.Lock()
	mgr.bindingsByWT[pidBusy] = agyBinding{WTPID: pidBusy, ConversationID: conv1, Provider: providerAgy, Source: "hook", SessionStartedAt: startedAt, UpdatedAt: startedAt}
	mgr.bindingsByWT[pidIdle] = agyBinding{WTPID: pidIdle, ConversationID: conv2, Provider: providerAgy, Source: "hook", SessionStartedAt: startedAt, UpdatedAt: startedAt}
	mgr.mu.Unlock()
	if _, _, err := mgr.aliases.Set(conv1, pidBusy, "忙席", false, nil); err != nil {
		t.Fatalf("aliases.Set(忙席): %v", err)
	}
	if _, _, err := mgr.aliases.Set(conv2, pidIdle, "闲席", false, nil); err != nil {
		t.Fatalf("aliases.Set(闲席): %v", err)
	}

	// Make pidBusy genuinely busy via running transcript + spinner title, while pidIdle is cleanly idle.
	// Note: Antigravity main-thread transcripts always start at step_index=0 (step_index>0 denotes a side thread).
	nowISO := time.Now().UTC().Format(time.RFC3339)
	writeTestAgyTranscript(t, conv1, []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"旧任务"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"` + nowISO + `","content":"旧任务运行中"}`,
	}, time.Now())
	writeTestAgyTranscript(t, conv2, []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"闲置"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"就绪"}`,
	}, time.Now())

	var titleMu sync.Mutex
	titles := map[uint32]string{pidBusy: "⠋ Working...", pidIdle: ""}
	getTitle := func(pid uint32) string {
		titleMu.Lock()
		defer titleMu.Unlock()
		return titles[pid]
	}

	var directSentMu sync.Mutex
	directSent := make(map[uint32]string)
	directDone := make(chan uint32, 4)
	origDirectSend := directSendPromptFn
	directSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		directSentMu.Lock()
		directSent[wtPID] = text
		directSentMu.Unlock()
		directDone <- wtPID
		return nil
	}
	t.Cleanup(func() { directSendPromptFn = origDirectSend })

	var queueDrainedMu sync.Mutex
	var queueDrained []string
	origQueueSend := queueSendPromptFn
	queueSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		queueDrainedMu.Lock()
		queueDrained = append(queueDrained, text)
		queueDrainedMu.Unlock()
		return nil
	}
	t.Cleanup(func() { queueSendPromptFn = origQueueSend })

	clockNow := time.Now()
	var clockMu sync.Mutex
	rtMgr := newRoundtableManager(dir, mgr, getTitle)
	rtMgr.defaultSpeakPacingMs = 0
	t.Cleanup(func() { rtMgr.Close() })
	rtMgr.isAliveFn = func(pid uint32) bool { return pid == pidBusy || pid == pidIdle }
	rtMgr.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clockNow
	}
	mgr.roundtables = rtMgr

	rt, status, errCode, errMsg := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:           "忙席入队与 DrainOnce 回调验证",
		Selectors:       []string{"@忙席", "@闲席"},
		MaxRounds:       1,
		AutoAdvance:     boolPtr(false),
		AutoConverge:    boolPtr(false),
		RoundTimeoutSec: 120,
	})
	if status != http.StatusCreated || errCode != "" {
		t.Fatalf("Create failed: status=%d code=%s msg=%s tabs=%+v", status, errCode, errMsg, mgr.listLiveTabsEnriched(getTitle))
	}
	initialDeadline := rt.RoundDeadlineMs

	// Idle seat receives direct prompt immediately.
	select {
	case p := <-directDone:
		if p != pidIdle {
			t.Fatalf("expected direct send to pidIdle=%d, got %d", pidIdle, p)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for direct send to idle seat")
	}

	// Busy seat MUST enter peerMailbox and transition to "queued".
	deadline := time.Now().Add(2 * time.Second)
	var queuedSnap *CollabRoundtable
	for time.Now().Before(deadline) {
		got, _ := rtMgr.Get(rt.RoundtableID)
		if got != nil && got.Seats[0].State == roundtableSeatQueued {
			queuedSnap = got
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if queuedSnap == nil {
		cur, _ := rtMgr.Get(rt.RoundtableID)
		t.Fatalf("expected busy seat to become queued, got %+v", cur.Seats[0])
	}
	if mgr.getPeerMailbox().Count(conv1, pidBusy) != 1 {
		t.Fatalf("expected 1 item in real peerMailbox for busy seat, got %d", mgr.getPeerMailbox().Count(conv1, pidBusy))
	}

	// Advance clock by 45s while seat 1 finishes its old work and becomes idle.
	clockMu.Lock()
	clockNow = clockNow.Add(45 * time.Second)
	clockMu.Unlock()

	titleMu.Lock()
	titles[pidBusy] = ""
	titleMu.Unlock()
	writeTestAgyTranscript(t, conv1, []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"旧任务"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"旧任务已完成"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"旧任务收尾日志"}`,
	}, time.Now().Add(2*time.Second))

	// Run real DrainOnce -> writes to PTY via queueSendPromptFn -> triggers OnSeatDispatchedFromMailbox!
	if n := mgr.queues.DrainOnce(mgr, getTitle); n != 1 {
		t.Fatalf("expected DrainOnce to dispatch 1 peerMailbox roundtable item, got %d", n)
	}
	queueDrainedMu.Lock()
	drainedCopy := append([]string(nil), queueDrained...)
	queueDrainedMu.Unlock()
	if len(drainedCopy) != 1 || !strings.Contains(drainedCopy[0], "["+rt.Seats[0].LastReqID+"]") {
		t.Fatalf("expected drained prompt to contain %s, got %+v", rt.Seats[0].LastReqID, drainedCopy)
	}

	afterDrain, ok := rtMgr.Get(rt.RoundtableID)
	if !ok {
		t.Fatalf("roundtable missing after drain")
	}
	if afterDrain.Seats[0].State != roundtableSeatThinking {
		t.Fatalf("expected seat 0 to transition queued -> thinking after DrainOnce callback, got %q", afterDrain.Seats[0].State)
	}
	if afterDrain.RoundDeadlineMs <= initialDeadline {
		t.Fatalf("expected RoundDeadlineMs extended after mailbox dispatch: initial=%d after=%d", initialDeadline, afterDrain.RoundDeadlineMs)
	}

	// Verify seat 0 can now reply cleanly and be harvested!
	if !rtMgr.OnPeerReply(afterDrain.Seats[0].LastReqID, "[DONE "+afterDrain.Seats[0].LastReqID+"] 忙席出队后成功发言", pidBusy, conv1, true) {
		t.Fatalf("expected OnPeerReply to succeed for seat 0 after mailbox dispatch")
	}
	finalRT, _ := rtMgr.Get(rt.RoundtableID)
	if finalRT.Seats[0].State != roundtableSeatReplied || finalRT.Seats[0].ReplyCount != 1 {
		t.Fatalf("expected seat 0 replied after drain, got %+v", finalRT.Seats[0])
	}
}

// Roundtable 2.0 Test #4: Default AutoAdvance=true & AutoConverge=true full lifecycle:
// R1 (initial_opinions) -> auto R2 (cross_debate with other seats' R1 opinions + 3-section prompt) ->
// structured_sections extraction -> auto CONVERGING -> DONE (completed) with dissents + monotonic WS event_seq!
func TestRoundtableV2DefaultAutoAdvanceCrossDebateAndAutoConverge(t *testing.T) {
	rtMgr, mgr, mux, _ := newTestRoundtableHarness(t)

	var promptMu sync.Mutex
	r2Prompts := make(map[string]string)
	r2Dispatched := make(chan string, 4)
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		if strings.Contains(reqID, "-R2-") {
			promptMu.Lock()
			r2Prompts[seat.SeatID] = prompt
			promptMu.Unlock()
			r2Dispatched <- seat.SeatID
		}
		return roundtableDeliverResult{Delivered: true}
	}
	rtMgr.summarizeFn = func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
		return &RoundtableSummaryCard{
			Consensus: []string{"双方同意将跳数改为 0-based"},
			Divergences: []RoundtableDivergence{
				{
					Point: "Redis 防重层保留与否",
					Positions: []RoundtableDivergencePosition{
						{Seat: "@架构师", ColorSlot: "indigo", Stance: "建议保留 5 秒防重"},
						{Seat: "@小二", ColorSlot: "sky", Stance: "直连 DB 唯一索引即可"},
					},
				},
			},
			Dissents: []RoundtableDissent{
				{Seat: "@架构师", ColorSlot: "indigo", Point: "防瞬时重试风暴", Reason: "高并发下需要 5 秒防重缓冲"},
			},
			DecisionsNeeded:       []string{"是否保留 5 秒 Redis 防重层"},
			RecommendedNextAction: "拍板 Redis 方案后进入编码",
			GeneratedBy:           "voice_llm",
		}, nil
	}

	evCh, unsub := mgr.subscribeEvents()
	defer unsub()

	// POST /api/collab/roundtables with explicit max_rounds=2 (v2 compat) and WITHOUT auto_advance/auto_converge -> both default to true!
	req := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables", strings.NewReader(`{
		"topic": "圆桌 2.0 全自动多轮辩论与收敛",
		"selectors": ["@架构师", "@小二"],
		"max_rounds": 2
	}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d %s", rec.Code, rec.Body.String())
	}
	var createResp struct {
		OK         bool             `json:"ok"`
		Roundtable CollabRoundtable `json:"roundtable"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createResp); err != nil {
		t.Fatal(err)
	}
	rt := createResp.Roundtable
	if !rt.AutoAdvance || !rt.AutoConverge || rt.RoundPhase != roundtablePhaseInitialOpinions || rt.MaxRounds != 2 || rt.EventSeq < 1 {
		t.Fatalf("unexpected v2 compat defaults: auto_adv=%v auto_conv=%v phase=%q max_rounds=%d seq=%d",
			rt.AutoAdvance, rt.AutoConverge, rt.RoundPhase, rt.MaxRounds, rt.EventSeq)
	}

	// Both seats reply to R1 -> MUST automatically advance to R2 (cross_debate).
	rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "建议保留 5 秒 Redis 防重层并改 0-based 跳数", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
	rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "赞同改 0-based 跳数，但建议直接用 DB 唯一索引", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)

	for i := 0; i < 2; i++ {
		select {
		case <-r2Dispatched:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for auto R2 fan-out (%d/2)", i)
		}
	}

	promptMu.Lock()
	p1 := r2Prompts["s1"]
	p2 := r2Prompts["s2"]
	promptMu.Unlock()
	if !strings.Contains(p1, "【逐一表态】") || !strings.Contains(p1, "【我的最终想法】") {
		t.Fatalf("R2 prompt missing werewolf cross-debate instructions: %q", p1)
	}
	if !strings.Contains(p1, "DB 唯一索引") || !strings.Contains(p2, "Redis 防重层") {
		t.Fatalf("R2 prompt should include other seat's R1 opinion: p1=%q p2=%q", p1, p2)
	}

	gotR2, _ := rtMgr.Get(rt.RoundtableID)
	if gotR2.CurrentRound != 2 || gotR2.RoundPhase != roundtablePhaseCrossDebate {
		t.Fatalf("expected R2 cross_debate, got round=%d phase=%q", gotR2.CurrentRound, gotR2.RoundPhase)
	}

	// Reply to R2 using 3-section debate format -> triggers structured_sections extraction & automatic async convergence!
	r2Reply1 := "[DONE " + gotR2.Seats[0].LastReqID + "]\n【认同】赞同 @小二 关于 0-based 跳数和单测的建议\n【反驳/保留意见】不同意 @小二 去掉 Redis 防重层，瞬时风暴风险高\n【补充与最终建议】先上线带降级开关的 5 秒防重层"
	r2Reply2 := "[DONE " + gotR2.Seats[1].LastReqID + "]\n【认同】认同 @架构师 的跳数修复方案\n【反驳/保留意见】保留意见：Redis 运维成本高\n【补充与最终建议】建议给防重层加配置开关，默认关闭按需开启"
	rtMgr.OnPeerReply(gotR2.Seats[0].LastReqID, r2Reply1, gotR2.Seats[0].WTPID, gotR2.Seats[0].ConversationID, true)
	rtMgr.OnPeerReply(gotR2.Seats[1].LastReqID, r2Reply2, gotR2.Seats[1].WTPID, gotR2.Seats[1].ConversationID, true)

	// Wait for automatic async CONVERGING -> DONE.
	deadline := time.Now().Add(3 * time.Second)
	var doneRT *CollabRoundtable
	for time.Now().Before(deadline) {
		cur, _ := rtMgr.Get(rt.RoundtableID)
		if cur != nil && cur.Status == roundtableStatusDone {
			doneRT = cur
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if doneRT == nil {
		cur, _ := rtMgr.Get(rt.RoundtableID)
		t.Fatalf("expected auto_converge to complete into DONE, got %+v", cur)
	}
	if doneRT.RoundPhase != roundtablePhaseCompleted || doneRT.SummaryCard == nil || len(doneRT.SummaryCard.Dissents) != 1 {
		t.Fatalf("expected completed phase + summary_card with dissents, got phase=%q card=%+v", doneRT.RoundPhase, doneRT.SummaryCard)
	}

	// Verify structured_sections extracted on R2 rebuttal messages.
	rebuttalWithSections := 0
	for _, m := range doneRT.Messages {
		if m.Kind == "rebuttal" && m.StructuredSections != nil &&
			len(m.StructuredSections.Agrees) > 0 && len(m.StructuredSections.Disagrees) > 0 && len(m.StructuredSections.Additions) > 0 {
			rebuttalWithSections++
		}
	}
	if rebuttalWithSections != 2 {
		t.Fatalf("expected 2 R2 rebuttal messages with StructuredSections, got %d", rebuttalWithSections)
	}

	// Drain WS event bus with a bounded deadline (Converge unlocks m.mu before persist + emitUpdate,
	// so the final DONE frame with summary_card may arrive slightly after Get() observes DONE),
	// asserting strictly increasing event_seq and v2 incremental payload fields.
	var prevSeq uint64
	sawSummaryCard := false
	sawLatestMessage := false
	sawPhase := false
	processEvent := func(raw []byte) {
		t.Helper()
		var ev map[string]any
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatalf("invalid WS JSON: %v", err)
		}
		if ev["type"] != "roundtable_updated" {
			return
		}
		seqFloat, ok := ev["event_seq"].(float64)
		if !ok || seqFloat <= 0 {
			t.Fatalf("invalid event_seq: ev=%v", ev)
		}
		seq := uint64(seqFloat)
		if seq <= prevSeq {
			t.Fatalf("non-monotonic event_seq: prev=%d cur=%d ev=%v", prevSeq, seq, ev)
		}
		prevSeq = seq
		if ph, _ := ev["round_phase"].(string); ph != "" {
			sawPhase = true
		}
		if ev["latest_message"] != nil {
			sawLatestMessage = true
		}
		if ev["summary_card"] != nil {
			sawSummaryCard = true
		}
	}

	wsTimer := time.NewTimer(2 * time.Second)
	defer wsTimer.Stop()
	for !(sawPhase && sawLatestMessage && sawSummaryCard) {
		select {
		case raw := <-evCh:
			processEvent(raw)
		case <-wsTimer.C:
			t.Fatalf("timed out waiting for WS roundtable_updated v2 fields: phase=%v latest_msg=%v summary=%v",
				sawPhase, sawLatestMessage, sawSummaryCard)
		}
	}
	// Non-blocking drain of any remaining already-buffered WS events to keep validating event_seq monotonicity.
drainBuffered:
	for {
		select {
		case raw := <-evCh:
			processEvent(raw)
		default:
			break drainBuffered
		}
	}
}

// Roundtable 2.0 Test #5: Three-layer summary parsing (strict JSON with fence -> Markdown fallback -> rule_fallback).
func TestRoundtableV2ThreeLayerSummaryParsing(t *testing.T) {
	rt := &CollabRoundtable{
		RoundtableID: "rt_parse01",
		Topic:        "三层容错收敛测试",
		CurrentRound: 2,
		Seats: []RoundtableSeat{
			{SeatID: "s1", Alias: "架构师", RoleBadge: "架构师", ColorSlot: "indigo", State: roundtableSeatReplied},
			{SeatID: "s2", Alias: "小二", RoleBadge: "后端", ColorSlot: "sky", State: roundtableSeatReplied},
		},
		Messages: []RoundtableMessage{
			{
				MsgID: "m_002", Round: 2, SeatID: "s1", Alias: "架构师", ColorSlot: "indigo", Kind: "rebuttal",
				Content: "【认同】统一使用 0-based 跳数\n【反驳/保留意见】反对去掉限流保护\n【补充与最终建议】加灰度开关",
				StructuredSections: &RoundtableDebateSections{
					Agrees:    []string{"统一使用 0-based 跳数"},
					Disagrees: []string{"反对去掉限流保护"},
					Additions: []string{"加灰度开关"},
				},
			},
			{
				MsgID: "m_003", Round: 2, SeatID: "s2", Alias: "小二", ColorSlot: "sky", Kind: "rebuttal",
				Content: "【认同】统一 0-based 跳数\n【反驳/保留意见】保留意见：限流阈值需调高\n【补充与最终建议】先压测",
				StructuredSections: &RoundtableDebateSections{
					Agrees:    []string{"统一 0-based 跳数"},
					Disagrees: []string{"限流阈值需调高"},
					Additions: []string{"先压测"},
				},
			},
		},
	}

	// Layer 1: Fenced strict JSON -> voice_llm + color_slot enrichment.
	fencedJSON := "```json\n" + `{
		"consensus": ["全员同意采用 0-based 跳数"],
		"divergences": [{"point":"限流策略","positions":[{"seat":"@架构师","stance":"保留严格限流"},{"seat":"@小二","stance":"放宽阈值"}]}],
		"dissents": [{"seat":"@架构师","point":"保留限流","reason":"防止级联风暴"}],
		"decisions_needed": ["确认限流阈值"],
		"recommended_next_action": "压测后合入"
	}` + "\n```"
	card1, err := parseRoundtableSummaryOutput(fencedJSON, rt)
	if err != nil || card1.GeneratedBy != "voice_llm" || len(card1.Dissents) != 1 || card1.Dissents[0].ColorSlot != "indigo" {
		t.Fatalf("Layer 1 fenced JSON parse failed: err=%v card=%+v", err, card1)
	}

	// Layer 2: Markdown three-stage output -> markdown_fallback with @seat, color_slot & valid UTF-8 reason preserved
	// (covers both full-width Chinese colon '：' and ASCII colon ':').
	mdOut := `## 达成共识
- 全员同意统一 0-based 跳数语义
- 新增 queued 与 failed 显式状态

## 保留意见与分歧
- @架构师：保留 5 秒 Redis 防重层以抵御重试风暴
- @小二: 直连 DB 唯一索引更轻量

## 待你决策
- 是否引入 Redis 依赖

## 推荐下一步
确认存储选型后开始实现`
	card2, err := parseRoundtableSummaryOutput(mdOut, rt)
	if err != nil || card2.GeneratedBy != "markdown_fallback" {
		t.Fatalf("Layer 2 markdown fallback failed: err=%v card=%+v", err, card2)
	}
	if len(card2.Consensus) != 2 || len(card2.Dissents) != 2 || len(card2.DecisionsNeeded) != 1 {
		t.Fatalf("Layer 2 markdown extracted wrong counts: %+v", card2)
	}
	if card2.Dissents[0].Seat != "@架构师" || card2.Dissents[0].ColorSlot != "indigo" || card2.Dissents[1].ColorSlot != "sky" {
		t.Fatalf("Layer 2 dissents seat/color mismatch: %+v", card2.Dissents)
	}
	if !utf8.ValidString(card2.Dissents[0].Reason) || card2.Dissents[0].Reason != "保留 5 秒 Redis 防重层以抵御重试风暴" {
		t.Fatalf("P1-1 UTF-8 full-width colon regression: got reason=%q valid=%v", card2.Dissents[0].Reason, utf8.ValidString(card2.Dissents[0].Reason))
	}
	if !utf8.ValidString(card2.Dissents[1].Reason) || card2.Dissents[1].Reason != "直连 DB 唯一索引更轻量" {
		t.Fatalf("ASCII colon reason mismatch: got %q", card2.Dissents[1].Reason)
	}

	// Verify extractDebateSections handles leading bullets and trailing colons after brackets.
	sec := extractDebateSections("- 【认同】：同意跳数方案\n1. 【反驳/保留意见】：保留 Redis 争议\n* 【补充与最终建议】：加降级开关")
	if sec == nil || len(sec.Agrees) != 1 || sec.Agrees[0] != "同意跳数方案" ||
		len(sec.Disagrees) != 1 || sec.Disagrees[0] != "保留 Redis 争议" ||
		len(sec.Additions) != 1 || sec.Additions[0] != "加降级开关" {
		t.Fatalf("extractDebateSections bullet/colon parsing mismatch: %+v", sec)
	}

	// Layer 3: Unparseable gibberish falls back to buildRuleFallbackSummaryCard preserving StructuredSections dissents!
	if _, err := parseRoundtableSummaryOutput("not json and not structured markdown", rt); err == nil {
		t.Fatalf("expected unparseable output to return error so Converge falls back to rule_fallback")
	}
	card3 := buildRuleFallbackSummaryCard(rt)
	if card3.GeneratedBy != "rule_fallback" || len(card3.Consensus) < 2 || len(card3.Dissents) != 2 {
		t.Fatalf("Layer 3 rule_fallback lost structured consensus/dissents: %+v", card3)
	}
}

// Roundtable 2.0 Test #6: POST /interject — RUNNING 409 guard, non-trigger note, DONE followup R3+,
// targeted @seat (others skipped without blocking convergence), 6-round / 4-interject hard cap,
// CONVERGING 409, Temp Web 403, and active security lock 403.
func TestRoundtableV2InterjectFollowupTargetedLimitsAndGuards(t *testing.T) {
	rtMgr, _, mux, _ := newTestRoundtableHarness(t)

	var dispMu sync.Mutex
	var lastPrompt string
	var lastDispatchedSeats []string
	dispDone := make(chan string, 16)
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		dispMu.Lock()
		lastPrompt = prompt
		lastDispatchedSeats = append(lastDispatchedSeats, seat.SeatID)
		dispMu.Unlock()
		dispDone <- seat.SeatID
		return roundtableDeliverResult{Delivered: true}
	}
	rtMgr.summarizeFn = func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
		return &RoundtableSummaryCard{
			Consensus:             []string{"阶段共识"},
			Divergences:           []RoundtableDivergence{},
			DecisionsNeeded:       []string{"继续确认"},
			RecommendedNextAction: "按插话意见推进",
			GeneratedBy:           "voice_llm",
		}, nil
	}

	rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:        "插话续轮与定向追问测试",
		Selectors:    []string{"@架构师", "@小二"},
		MaxRounds:    1,
		AutoAdvance:  boolPtr(false),
		AutoConverge: boolPtr(false),
	})
	if st != http.StatusCreated {
		t.Fatalf("create failed: %d", st)
	}
	for i := 0; i < 2; i++ {
		<-dispDone
	}

	postInterject := func(body string, modReq func(*http.Request) *http.Request) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/interject", strings.NewReader(body))
		if modReq != nil {
			req = modReq(req)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. RUNNING with thinking seats: trigger_round=true (default) -> 409 round_in_progress!
	w409 := postInterject(`{"content":"我想立刻开下一轮"}`, nil)
	if w409.Code != http.StatusConflict || !strings.Contains(w409.Body.String(), "round_in_progress") {
		t.Fatalf("expected 409 round_in_progress while seats thinking, got %d %s", w409.Code, w409.Body.String())
	}

	// 2. RUNNING with trigger_round=false -> allowed, records user_interject without interrupting round.
	wNote := postInterject(`{"content":"补充背景：优先保证零停机","trigger_round":false}`, nil)
	if wNote.Code != http.StatusOK || !strings.Contains(wNote.Body.String(), `"triggered_round":0`) {
		t.Fatalf("expected 200 for trigger_round=false during RUNNING, got %d %s", wNote.Code, wNote.Body.String())
	}

	// Complete R1 and converge -> DONE (creates historical summary message).
	rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "R1 架构观点", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
	rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "R1 后端观点", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)
	_, convSt, _, _ := rtMgr.Converge(context.Background(), rt.RoundtableID)
	if convSt != http.StatusOK {
		t.Fatalf("converge R1 failed: %d", convSt)
	}

	// 3. Temp Web gateway: BOTH trigger_round=true and trigger_round=false MUST return 403 forbidden_in_temp_web (P1-1).
	withTempWeb := func(r *http.Request) *http.Request {
		return r.WithContext(context.WithValue(r.Context(), relayDeviceCtxKey, RelayAuthContext{
			Transport:    RelayTransportWeb,
			WebSessionID: "web-temp-ij",
			GatewayFP:    "gw-fp-ij",
		}))
	}
	wTempBlock := postInterject(`{"content":"公网强开续轮","trigger_round":true}`, withTempWeb)
	if wTempBlock.Code != http.StatusForbidden || !strings.Contains(wTempBlock.Body.String(), "forbidden_in_temp_web") {
		t.Fatalf("expected 403 forbidden_in_temp_web on temp web interject trigger_round=true, got %d %s", wTempBlock.Code, wTempBlock.Body.String())
	}
	wTempNote := postInterject(`{"content":"公网仅记录备注","trigger_round":false}`, withTempWeb)
	if wTempNote.Code != http.StatusForbidden || !strings.Contains(wTempNote.Body.String(), "forbidden_in_temp_web") {
		t.Fatalf("expected 403 forbidden_in_temp_web for temp web trigger_round=false, got %d %s", wTempNote.Code, wTempNote.Body.String())
	}

	// 4. DONE -> targeted @小二 interject opens Round 2 (phase="followup"), marks @架构师 "skipped",
	// clears active SummaryCard while retaining historical kind="summary" message in timeline!
	dispMu.Lock()
	lastDispatchedSeats = nil
	dispMu.Unlock()
	wFollow := postInterject(`{"content":"方案选 B，请 @小二 单独评估回滚风险","target_seats":["@小二"],"trigger_round":true,"auto_converge":true}`, nil)
	if wFollow.Code != http.StatusOK {
		t.Fatalf("expected 200 on targeted followup interject, got %d %s", wFollow.Code, wFollow.Body.String())
	}
	select {
	case sid := <-dispDone:
		if sid != "s2" {
			t.Fatalf("expected targeted fan-out ONLY to s2, got %s", sid)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for targeted s2 delivery")
	}

	var followResp struct {
		OK             bool             `json:"ok"`
		Roundtable     CollabRoundtable `json:"roundtable"`
		TriggeredRound int              `json:"triggered_round"`
	}
	_ = json.Unmarshal(wFollow.Body.Bytes(), &followResp)
	if followResp.TriggeredRound != 2 || followResp.Roundtable.RoundPhase != roundtablePhaseFollowup ||
		followResp.Roundtable.Seats[0].State != roundtableSeatSkipped || followResp.Roundtable.Seats[1].State != roundtableSeatThinking ||
		followResp.Roundtable.SummaryCard != nil {
		t.Fatalf("unexpected followup roundtable state: %+v", followResp)
	}
	dispMu.Lock()
	gotPrompt := lastPrompt
	dispMu.Unlock()
	if !strings.Contains(gotPrompt, "【主持人（用户）最新插话/拍板】") || !strings.Contains(gotPrompt, "回滚风险") {
		t.Fatalf("followup prompt missing moderator interject section: %q", gotPrompt)
	}
	hasHistoricalSummary := false
	for _, m := range followResp.Roundtable.Messages {
		if m.Kind == "summary" {
			hasHistoricalSummary = true
		}
	}
	if !hasHistoricalSummary {
		t.Fatalf("historical summary message MUST be preserved in timeline after interject")
	}

	// Only s2 replies (s1 is skipped) -> MUST automatically converge into DONE without being blocked by skipped s1!
	rtMgr.OnPeerReply(followResp.Roundtable.Seats[1].LastReqID, "回滚风险可控，采用双写切换", followResp.Roundtable.Seats[1].WTPID, followResp.Roundtable.Seats[1].ConversationID, true)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := rtMgr.Get(rt.RoundtableID)
		if cur != nil && cur.Status == roundtableStatusDone {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	curDone, _ := rtMgr.Get(rt.RoundtableID)
	if curDone.Status != roundtableStatusDone {
		t.Fatalf("expected skipped seat not to block auto_converge, got status=%s", curDone.Status)
	}

	// 5. Exhaust remaining interject quota (max 4 interjects) and assert 5th returns 409 interject_limit_reached.
	for i := 2; i <= roundtableMaxInterjectCount; i++ {
		w := postInterject(`{"content":"续轮追问","target_seats":["s2"],"trigger_round":true,"auto_converge":false}`, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("interject #%d failed: %d %s", i, w.Code, w.Body.String())
		}
		<-dispDone
		snap, _ := rtMgr.Get(rt.RoundtableID)
		rtMgr.OnPeerReply(snap.Seats[1].LastReqID, "续轮回复", snap.Seats[1].WTPID, snap.Seats[1].ConversationID, true)
		_, _, _, _ = rtMgr.Converge(context.Background(), rt.RoundtableID)
	}
	wCap := postInterject(`{"content":"超过 4 次插话上限","trigger_round":true}`, nil)
	if wCap.Code != http.StatusConflict || !strings.Contains(wCap.Body.String(), "interject_limit_reached") {
		t.Fatalf("expected 409 interject_limit_reached after 4 interjects, got %d %s", wCap.Code, wCap.Body.String())
	}

	// 6. Active security lock blocks non-human Bearer callers on /interject (403 forbidden_during_active_lock).
	tmpLockDir := t.TempDir()
	t.Setenv("WT_MIRROR_STATE_DIR", tmpLockDir)
	t.Setenv("IFLYTERM_STATE_DIR", tmpLockDir)
	if err := WriteVoiceReadOnlyTurnInDir(tmpLockDir, VoiceReadOnlyTurnState{
		WTPID:          uint32(os.Getpid()),
		ConversationID: "11111111-1111-1111-1111-111111111111",
		AllowedRoots:   []string{tmpLockDir},
		StartedAtMs:    time.Now().UnixMilli(),
		ExpiresAtMs:    time.Now().Add(2 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	wLocked := postInterject(`{"content":"锁期非人类插话","trigger_round":false}`, func(r *http.Request) *http.Request {
		r.Header.Set("Authorization", "Bearer agent-token")
		return r
	})
	if wLocked.Code != http.StatusForbidden || !strings.Contains(wLocked.Body.String(), "forbidden_during_active_lock") {
		t.Fatalf("expected 403 forbidden_during_active_lock on /interject, got %d %s", wLocked.Code, wLocked.Body.String())
	}
}

// Roundtable 2.0 Test #7: Single-seat retry API (POST /seats/{seat_id}/retry & /retry):
// - Failed seat retry generates fresh -T1 req_id (never collides with peerState duplicate_req),
//   resumes STOPPED roundtable back to RUNNING, delivers only that seat, and harvests [DONE ...-T1].
// - Idempotency guards: thinking -> 409 seat_in_progress, replied -> 409 seat_already_replied.
// - Temp Web -> 403 forbidden_in_temp_web.
func TestRoundtableV2RetrySingleSeatIdempotencyAndGuards(t *testing.T) {
	rtMgr, _, mux, _ := newTestRoundtableHarness(t)

	var failMu sync.Mutex
	failS1 := true
	retryDispatched := make(chan string, 4)
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		failMu.Lock()
		shouldFail := failS1 && seat.SeatID == "s1"
		failMu.Unlock()
		if shouldFail {
			return roundtableDeliverResult{Err: errors.New("temporary offline")}
		}
		if strings.Contains(reqID, "-T1") {
			retryDispatched <- reqID
		}
		return roundtableDeliverResult{Delivered: true}
	}

	rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:        "单席失败重试测试",
		Selectors:    []string{"@架构师", "@小二"},
		MaxRounds:    1,
		AutoAdvance:  boolPtr(false),
		AutoConverge: boolPtr(false),
	})
	if st != http.StatusCreated {
		t.Fatalf("create failed: %d", st)
	}

	// Wait until s1 transitions to "failed".
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := rtMgr.Get(rt.RoundtableID)
		if cur != nil && cur.Seats[0].State == roundtableSeatFailed {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Temp Web cannot retry single seat -> 403 forbidden_in_temp_web.
	rTemp := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/seats/s1/retry", nil)
	rTemp = rTemp.WithContext(context.WithValue(rTemp.Context(), relayDeviceCtxKey, RelayAuthContext{
		Transport:    RelayTransportWeb,
		WebSessionID: "web-temp-retry",
		GatewayFP:    "gw-fp-retry",
	}))
	wTemp := httptest.NewRecorder()
	mux.ServeHTTP(wTemp, rTemp)
	if wTemp.Code != http.StatusForbidden || !strings.Contains(wTemp.Body.String(), "forbidden_in_temp_web") {
		t.Fatalf("expected 403 forbidden_in_temp_web on seat retry, got %d %s", wTemp.Code, wTemp.Body.String())
	}

	// Retrying s2 while still thinking -> 409 seat_in_progress.
	rBusy := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/seats/s2/retry", nil)
	wBusy := httptest.NewRecorder()
	mux.ServeHTTP(wBusy, rBusy)
	if wBusy.Code != http.StatusConflict || !strings.Contains(wBusy.Body.String(), "seat_in_progress") {
		t.Fatalf("expected 409 seat_in_progress for thinking seat, got %d %s", wBusy.Code, wBusy.Body.String())
	}

	// s2 replies -> retrying s2 returns 409 seat_already_replied.
	rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "小二已回复", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)
	rDoneSeat := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/seats/s2/retry", nil)
	wDoneSeat := httptest.NewRecorder()
	mux.ServeHTTP(wDoneSeat, rDoneSeat)
	if wDoneSeat.Code != http.StatusConflict || !strings.Contains(wDoneSeat.Body.String(), "seat_already_replied") {
		t.Fatalf("expected 409 seat_already_replied, got %d %s", wDoneSeat.Code, wDoneSeat.Body.String())
	}

	// Now recover s1 and retry via POST /api/collab/roundtables/{id}/seats/s1/retry.
	failMu.Lock()
	failS1 = false
	failMu.Unlock()
	rRetry := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/seats/s1/retry", nil)
	wRetry := httptest.NewRecorder()
	mux.ServeHTTP(wRetry, rRetry)
	if wRetry.Code != http.StatusOK {
		t.Fatalf("expected 200 on s1 retry, got %d %s", wRetry.Code, wRetry.Body.String())
	}
	var retryResp struct {
		OK            bool             `json:"ok"`
		Roundtable    CollabRoundtable `json:"roundtable"`
		RetriedSeatID string           `json:"retried_seat_id"`
		ReqID         string           `json:"req_id"`
	}
	_ = json.Unmarshal(wRetry.Body.Bytes(), &retryResp)
	if retryResp.RetriedSeatID != "s1" || !strings.HasSuffix(retryResp.ReqID, "-T1") || retryResp.Roundtable.Seats[0].State != roundtableSeatThinking {
		t.Fatalf("unexpected retry response: %+v", retryResp)
	}

	select {
	case gotReqID := <-retryDispatched:
		if gotReqID != retryResp.ReqID {
			t.Fatalf("expected dispatched retry reqID=%s, got %s", retryResp.ReqID, gotReqID)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for s1 retry dispatch")
	}

	// Parse [DONE RT-...-T1] and harvest reply cleanly!
	parsedTag, ok := parseRoundtableDoneFromText("[DONE " + retryResp.ReqID + "] 重试后成功发表意见")
	if !ok || parsedTag != retryResp.ReqID {
		t.Fatalf("parseRoundtableDoneFromText failed on retry reqID %q: got %q ok=%v", retryResp.ReqID, parsedTag, ok)
	}
	if !rtMgr.OnPeerReply(parsedTag, "[DONE "+retryResp.ReqID+"] 重试后成功发表意见", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true) {
		t.Fatalf("OnPeerReply failed for retried seat reqID %q", retryResp.ReqID)
	}
	finalRT, _ := rtMgr.Get(rt.RoundtableID)
	if finalRT.Seats[0].State != roundtableSeatReplied || finalRT.Seats[0].ReplyCount != 1 {
		t.Fatalf("expected retried s1 to reach replied state, got %+v", finalRT.Seats[0])
	}
}

// ============================================================================
// Go Track 1 Final Red-Team Regression Tests (P1-1, P1-2, P1-3 + P2-1..P2-5)
// ============================================================================

// P1-1 regression:
// 1. Temp Web POST /interject returns 403 forbidden_in_temp_web for BOTH trigger_round=true and false.
// 2. Non-trigger note interjects are capped at roundtableMaxNoteInterjects (16) -> 409 interject_limit_reached.
// 3. Total messages are capped at roundtableMaxMessages (80) for user /interject, WITHOUT blocking Converge/Stop.
func TestRoundtableP1_1InterjectLimitsAndTempWebBlock(t *testing.T) {
	rtMgr, _, mux, _ := newTestRoundtableHarness(t)
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		return roundtableDeliverResult{Delivered: true}
	}
	rtMgr.summarizeFn = func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
		return buildRuleFallbackSummaryCard(rt), nil
	}

	rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:        "P1-1 无界消息 DoS 与 Temp Web 封堵测试",
		Selectors:    []string{"@架构师", "@小二"},
		MaxRounds:    1,
		AutoAdvance:  boolPtr(false),
		AutoConverge: boolPtr(false),
	})
	if st != http.StatusCreated {
		t.Fatalf("create failed: %d", st)
	}

	withTempWeb := func(r *http.Request) *http.Request {
		return r.WithContext(context.WithValue(r.Context(), relayDeviceCtxKey, RelayAuthContext{
			Transport:    RelayTransportWeb,
			WebSessionID: "web-temp-p11",
			GatewayFP:    "gw-fp-p11",
		}))
	}
	for _, body := range []string{
		`{"content":"temp web trigger true","trigger_round":true}`,
		`{"content":"temp web trigger false","trigger_round":false}`,
	} {
		req := withTempWeb(httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/interject", strings.NewReader(body)))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "forbidden_in_temp_web") {
			t.Fatalf("Temp Web /interject (%s) expected 403 forbidden_in_temp_web, got %d %s", body, rec.Code, rec.Body.String())
		}
	}

	// 16 non-trigger notes succeed; 17th MUST return 409 interject_limit_reached.
	for i := 1; i <= roundtableMaxNoteInterjects; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/interject",
			strings.NewReader(`{"content":"常规备注","trigger_round":false}`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("note #%d failed: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	req17 := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/interject",
		strings.NewReader(`{"content":"超限第17条备注","trigger_round":false}`))
	rec17 := httptest.NewRecorder()
	mux.ServeHTTP(rec17, req17)
	if rec17.Code != http.StatusConflict || !strings.Contains(rec17.Body.String(), "interject_limit_reached") {
		t.Fatalf("17th note expected 409 interject_limit_reached, got %d %s", rec17.Code, rec17.Body.String())
	}

	// Create a second roundtable and fill its Messages to roundtableMaxMessages (80).
	rt2, st2, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:        "P1-1 总消息上限验证",
		Selectors:    []string{"@架构师", "@小二"},
		MaxRounds:    1,
		AutoAdvance:  boolPtr(false),
		AutoConverge: boolPtr(false),
	})
	if st2 != http.StatusCreated {
		t.Fatalf("create rt2 failed: %d", st2)
	}
	rtMgr.OnPeerReply(rt2.Seats[0].LastReqID, "意见1", rt2.Seats[0].WTPID, rt2.Seats[0].ConversationID, true)
	rtMgr.OnPeerReply(rt2.Seats[1].LastReqID, "意见2", rt2.Seats[1].WTPID, rt2.Seats[1].ConversationID, true)

	rtMgr.mu.Lock()
	cur2 := rtMgr.items[rt2.RoundtableID]
	for len(cur2.Messages) < roundtableMaxMessages {
		cur2.Messages = append(cur2.Messages, RoundtableMessage{
			MsgID: "m_pad", Round: 1, Kind: "system", Content: "pad", CreatedAtMs: cur2.CreatedAtMs,
		})
	}
	rtMgr.mu.Unlock()

	for _, body := range []string{
		`{"content":"总消息超限备注","trigger_round":false}`,
		`{"content":"总消息超限续轮","trigger_round":true}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt2.RoundtableID+"/interject", strings.NewReader(body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "interject_limit_reached") {
			t.Fatalf("message cap (%s) expected 409 interject_limit_reached, got %d %s", body, rec.Code, rec.Body.String())
		}
	}

	// Converge MUST still succeed and append its summary message even when len(Messages) >= 80!
	doneRT, convSt, convCode, _ := rtMgr.Converge(context.Background(), rt2.RoundtableID)
	if convSt != http.StatusOK || convCode != "" || doneRT.Status != roundtableStatusDone {
		t.Fatalf("Converge must NOT be blocked by roundtableMaxMessages: status=%d code=%s rt=%+v", convSt, convCode, doneRT)
	}
	// Stop on rt (already at note cap) MUST also succeed!
	stoppedRT, _, _, stopSt, stopCode, _ := rtMgr.Stop(rt.RoundtableID, false)
	if stopSt != http.StatusOK || stopCode != "" || stoppedRT.Status != roundtableStatusStopped {
		t.Fatalf("Stop must NOT be blocked by note cap: status=%d code=%s", stopSt, stopCode)
	}

	// Verify mixed followup interjects + non-trigger notes & legacy JSON without note_interject_count.
	legacyRT := &CollabRoundtable{
		InterjectCount:     2,
		NoteInterjectCount: 0, // simulating pre-v2.1 JSON without persisted note_interject_count
		Messages: []RoundtableMessage{
			{Kind: "topic"},
			{Kind: "user_interject"}, // followup 1
			{Kind: "user_interject"}, // followup 2
			{Kind: "user_interject"}, // note 1
			{Kind: "user_interject"}, // note 2
			{Kind: "user_interject"}, // note 3
		},
	}
	if gotNotes := countRoundtableNoteInterjects(legacyRT); gotNotes != 3 {
		t.Fatalf("expected legacy derived note count=3 (5 user_interject - 2 followup), got %d", gotNotes)
	}
}

// P1-2 regression:
// 1. Single-seat retry capped at roundtableMaxSeatRetries (5) -> 6th returns 409 retry_limit_reached.
// 2. Absolute lifetime ceiling (CreatedAtMs + 30m) clamps RetrySeat/Interject TTL/RoundDeadlineMs and rejects at >=30m.
// 3. Repeated RetrySeat derives child ctx from a single root roundCtx without chaining roundCancels,
//    and Stop() immediately cancels all active retry child contexts.
func TestRoundtableP1_2RetryLimitLifetimeCeilingAndNonChainedCancel(t *testing.T) {
	rtMgr, _, mux, advance := newTestRoundtableHarness(t)

	// Part A: Retry limit (max 5 retries per seat) + non-chaining root context verification.
	var retryCtxMu sync.Mutex
	var capturedRetryCtxs []context.Context
	retryRelease := make(chan struct{})
	retryEntered := make(chan struct{}, 2)

	failMode := true
	blockMode := false
	var modeMu sync.Mutex

	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		modeMu.Lock()
		isFail := failMode && seat.SeatID == "s1"
		isBlock := blockMode && seat.SeatID == "s1"
		modeMu.Unlock()
		if isBlock {
			retryCtxMu.Lock()
			capturedRetryCtxs = append(capturedRetryCtxs, ctx)
			retryCtxMu.Unlock()
			retryEntered <- struct{}{}
			select {
			case <-ctx.Done():
				return roundtableDeliverResult{Err: ctx.Err()}
			case <-retryRelease:
				return roundtableDeliverResult{Delivered: true}
			}
		}
		if isFail {
			return roundtableDeliverResult{Err: errors.New("seat offline")}
		}
		return roundtableDeliverResult{Delivered: true}
	}

	rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:        "P1-2 重试上限与非链式上下文测试",
		Selectors:    []string{"@架构师", "@小二"},
		MaxRounds:    1,
		AutoAdvance:  boolPtr(false),
		AutoConverge: boolPtr(false),
	})
	if st != http.StatusCreated {
		t.Fatalf("create failed: %d", st)
	}

	waitSeatFailed := func(rtID string) {
		t.Helper()
		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			cur, _ := rtMgr.Get(rtID)
			if cur != nil && cur.Seats[0].State == roundtableSeatFailed {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for s1 to reach failed state")
	}
	waitSeatFailed(rt.RoundtableID)

	rtMgr.mu.Lock()
	rootCtx0 := rtMgr.roundContexts[rt.RoundtableID]
	rtMgr.mu.Unlock()
	if rootCtx0 == nil {
		t.Fatalf("expected root roundContext to be recorded on Create")
	}

	// Perform 4 quick failing retries (attempts 1..4) and verify rootCtx stays identical (no chaining).
	for attempt := 1; attempt <= roundtableMaxSeatRetries-1; attempt++ {
		req := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/seats/s1/retry", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("retry attempt #%d failed: %d %s", attempt, rec.Code, rec.Body.String())
		}
		rtMgr.mu.Lock()
		curRootCtx := rtMgr.roundContexts[rt.RoundtableID]
		rtMgr.mu.Unlock()
		if curRootCtx != rootCtx0 {
			t.Fatalf("retry attempt #%d unexpectedly replaced root roundContext", attempt)
		}
		waitSeatFailed(rt.RoundtableID)
	}

	// 5th retry blocks inside deliverSeatFn so we can prove cancelling root roundCancel cancels child retryCtx immediately!
	modeMu.Lock()
	blockMode = true
	failMode = false
	modeMu.Unlock()
	req5 := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/seats/s1/retry", nil)
	rec5 := httptest.NewRecorder()
	mux.ServeHTTP(rec5, req5)
	if rec5.Code != http.StatusOK {
		t.Fatalf("retry attempt #5 failed: %d %s", rec5.Code, rec5.Body.String())
	}
	select {
	case <-retryEntered:
	case <-time.After(2 * time.Second):
		t.Fatalf("retry #5 did not enter deliverSeatFn")
	}

	// Stop() cancels root roundCancel -> MUST immediately cancel the active retry #5 child context!
	_, _, _, stopSt, _, _ := rtMgr.Stop(rt.RoundtableID, false)
	if stopSt != http.StatusOK {
		t.Fatalf("Stop failed: %d", stopSt)
	}
	retryCtxMu.Lock()
	c5 := capturedRetryCtxs[0]
	retryCtxMu.Unlock()
	select {
	case <-c5.Done():
	case <-time.After(1 * time.Second):
		t.Fatalf("P1-2 VIOLATION: cancelling root roundCancel did not cancel active retry child ctx")
	}
	close(retryRelease)

	// Mark s1 failed manually to test the 6th retry -> MUST return 409 retry_limit_reached!
	rtMgr.mu.Lock()
	rtMgr.items[rt.RoundtableID].Seats[0].State = roundtableSeatFailed
	rtMgr.mu.Unlock()
	req6 := httptest.NewRequest(http.MethodPost, "/api/collab/roundtables/"+rt.RoundtableID+"/seats/s1/retry", nil)
	rec6 := httptest.NewRecorder()
	mux.ServeHTTP(rec6, req6)
	if rec6.Code != http.StatusConflict || !strings.Contains(rec6.Body.String(), "retry_limit_reached") {
		t.Fatalf("6th retry expected 409 retry_limit_reached, got %d %s", rec6.Code, rec6.Body.String())
	}

	// Part B: 30-minute absolute lifetime ceiling clamps RetrySeat & Interject and rejects once >=30m.
	modeMu.Lock()
	blockMode = false
	failMode = true
	modeMu.Unlock()

	rtLife, stLife, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:           "P1-2 30 分钟绝对寿命天花板测试",
		Selectors:       []string{"@架构师", "@小二"},
		MaxRounds:       1,
		AutoAdvance:     boolPtr(false),
		AutoConverge:    boolPtr(false),
		RoundTimeoutSec: 180,
	})
	if stLife != http.StatusCreated {
		t.Fatalf("create rtLife failed: %d", stLife)
	}
	waitSeatFailed(rtLife.RoundtableID)
	absCeilingMs := rtLife.CreatedAtMs + roundtableMaxAbsoluteLifetime.Milliseconds()

	// Advance +43m (2m left before 45m ceiling). RetrySeat MUST clamp RoundDeadlineMs to absCeilingMs (NOT +180s)!
	advance(43 * time.Minute)
	snap43, _, _, rSt43, rCode43, _ := rtMgr.RetrySeat(context.Background(), rtLife.RoundtableID, "s1")
	if rSt43 != http.StatusOK || rCode43 != "" {
		t.Fatalf("RetrySeat at T+43m should succeed, got %d %s", rSt43, rCode43)
	}
	if snap43.RoundDeadlineMs != absCeilingMs {
		t.Fatalf("expected RoundDeadlineMs clamped to CreatedAtMs+45m (%d), got %d", absCeilingMs, snap43.RoundDeadlineMs)
	}
	waitSeatFailed(rtLife.RoundtableID)

	// Advance another +2m -> now at T+45m (reached absolute lifetime ceiling).
	// Both RetrySeat and Interject(trigger_round=true) MUST reject with 409 roundtable_lifetime_exceeded!
	advance(2 * time.Minute)
	_, _, _, rSt30, rCode30, _ := rtMgr.RetrySeat(context.Background(), rtLife.RoundtableID, "s1")
	if rSt30 != http.StatusConflict || rCode30 != "roundtable_lifetime_exceeded" {
		t.Fatalf("RetrySeat at T+30m expected 409 roundtable_lifetime_exceeded, got %d %s", rSt30, rCode30)
	}
	// Mark seats replied to verify Interject(trigger_round=true) is also rejected at T+30m.
	rtMgr.mu.Lock()
	rtMgr.items[rtLife.RoundtableID].Seats[0].State = roundtableSeatReplied
	rtMgr.items[rtLife.RoundtableID].Seats[1].State = roundtableSeatReplied
	rtMgr.mu.Unlock()
	_, _, _, ijSt30, ijCode30, _ := rtMgr.Interject(context.Background(), rtLife.RoundtableID, interjectRoundtableRequest{
		Content:      "超时后强行续轮",
		TriggerRound: boolPtr(true),
	})
	if ijSt30 != http.StatusConflict || ijCode30 != "roundtable_lifetime_exceeded" {
		t.Fatalf("Interject at T+30m expected 409 roundtable_lifetime_exceeded, got %d %s", ijSt30, ijCode30)
	}
}

// P1-3 regression:
// Proactive background time.Timer settlement WITHOUT any HTTP GET/List polling:
// 1. All-silent round naturally settles to TIMED_OUT and pushes WS roundtable_updated.
// 2. Partial-reply round naturally settles via timer -> triggers AutoConverge -> DONE + summary_card over WS.
// 3. Partial-reply round with 2 replied + 1 silent and AutoAdvance=true naturally advances to Round 2 via timer.
// 4. Stop and Converge cancel active timers cleanly without stray fires.
// 5. Persisted RUNNING roundtable recovered by loadLocked() auto-settles via timer.
func TestRoundtableP1_3BackgroundTimerSettlementBroadcastAndCleanup(t *testing.T) {
	dir := t.TempDir()
	mgr := &agyManager{
		queues: newAgyQueueStore(filepath.Join(dir, "queues.json")),
	}
	mgr.SetUINonces(newFedUINonceManager())
	rtMgr := newRoundtableManager(dir, mgr, nil)
	rtMgr.defaultSpeakPacingMs = 0
	t.Cleanup(func() { rtMgr.Close() })
	// Use real wall-clock time.Now so time.AfterFunc fires naturally!
	rtMgr.nowFn = time.Now
	rtMgr.isAliveFn = func(pid uint32) bool { return pid >= 1001 && pid <= 1003 }
	rtMgr.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{
			{WTPID: 1001, ConversationID: "11111111-1111-1111-1111-111111111111", Alias: "架构师", Provider: "agy"},
			{WTPID: 1002, ConversationID: "22222222-2222-2222-2222-222222222222", Alias: "小二", Provider: "agy"},
			{WTPID: 1003, ConversationID: "33333333-3333-3333-3333-333333333333", Alias: "小喽喽", Provider: "claude"},
		}
	}
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		return roundtableDeliverResult{Delivered: true}
	}
	rtMgr.summarizeFn = func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
		return &RoundtableSummaryCard{
			Consensus:             []string{"后台定时器自动收敛成功"},
			Divergences:           []RoundtableDivergence{},
			DecisionsNeeded:       []string{"无"},
			RecommendedNextAction: "完成",
			GeneratedBy:           "voice_llm",
		}, nil
	}

	evCh, unsub := mgr.subscribeEvents()
	defer unsub()

	waitEvent := func(rtID string, match func(map[string]any) bool) map[string]any {
		t.Helper()
		timeout := time.After(3 * time.Second)
		for {
			select {
			case raw := <-evCh:
				var ev map[string]any
				if err := json.Unmarshal(raw, &ev); err != nil {
					continue
				}
				if ev["type"] == "roundtable_updated" && ev["roundtable_id"] == rtID && match(ev) {
					return ev
				}
			case <-timeout:
				t.Fatalf("timed out waiting for WS roundtable_updated matching condition for %s", rtID)
			}
		}
	}

	// 1. All-silent round: shorten deadline to 120ms and wait purely on WS (ZERO GET/List calls!).
	rt1, st1, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:        "后台定时器全员超时测试",
		Selectors:    []string{"@架构师", "@小二"},
		MaxRounds:    1,
		AutoAdvance:  boolPtr(false),
		AutoConverge: boolPtr(false),
	})
	if st1 != http.StatusCreated {
		t.Fatalf("create rt1 failed: %d", st1)
	}
	rtMgr.mu.Lock()
	rtMgr.items[rt1.RoundtableID].RoundDeadlineMs = time.Now().Add(120 * time.Millisecond).UnixMilli()
	rtMgr.scheduleRoundTimeoutLocked(rtMgr.items[rt1.RoundtableID])
	rtMgr.mu.Unlock()

	evTimedOut := waitEvent(rt1.RoundtableID, func(ev map[string]any) bool {
		return ev["status"] == roundtableStatusTimedOut
	})
	if lm, ok := evTimedOut["latest_message"].(map[string]any); !ok || lm == nil || !strings.Contains(lm["content"].(string), "自动结束") {
		t.Fatalf("expected TIMED_OUT WS event to carry system timeout message, got %+v", evTimedOut)
	}

	// 2. Partial reply + AutoConverge=true: 1 seat replies, 1 silent -> timer auto-triggers Converge -> DONE over WS!
	rt2, st2, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:        "后台定时器自动收敛测试",
		Selectors:    []string{"@架构师", "@小二"},
		MaxRounds:    1,
		AutoAdvance:  boolPtr(false),
		AutoConverge: boolPtr(true),
	})
	if st2 != http.StatusCreated {
		t.Fatalf("create rt2 failed: %d", st2)
	}
	rtMgr.OnPeerReply(rt2.Seats[0].LastReqID, "唯一回复观点", rt2.Seats[0].WTPID, rt2.Seats[0].ConversationID, true)
	rtMgr.mu.Lock()
	rtMgr.items[rt2.RoundtableID].RoundDeadlineMs = time.Now().Add(120 * time.Millisecond).UnixMilli()
	rtMgr.scheduleRoundTimeoutLocked(rtMgr.items[rt2.RoundtableID])
	rtMgr.mu.Unlock()

	evDone := waitEvent(rt2.RoundtableID, func(ev map[string]any) bool {
		return ev["status"] == roundtableStatusDone && ev["summary_card"] != nil
	})
	if evDone["status"] != roundtableStatusDone {
		t.Fatalf("expected auto-converge DONE via timer, got %+v", evDone)
	}

	// 3. Partial reply (2 replied, 1 silent) + AutoAdvance=true + MaxRounds=2 -> timer auto-advances to Round 2!
	rt3, st3, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:        "后台定时器自动推进测试",
		Selectors:    []string{"@架构师", "@小二", "@小喽喽"},
		MaxRounds:    2,
		AutoAdvance:  boolPtr(true),
		AutoConverge: boolPtr(false),
	})
	if st3 != http.StatusCreated {
		t.Fatalf("create rt3 failed: %d", st3)
	}
	rtMgr.OnPeerReply(rt3.Seats[0].LastReqID, "R1 席1", rt3.Seats[0].WTPID, rt3.Seats[0].ConversationID, true)
	rtMgr.OnPeerReply(rt3.Seats[1].LastReqID, "R1 席2", rt3.Seats[1].WTPID, rt3.Seats[1].ConversationID, true)
	rtMgr.mu.Lock()
	rtMgr.items[rt3.RoundtableID].RoundDeadlineMs = time.Now().Add(120 * time.Millisecond).UnixMilli()
	rtMgr.scheduleRoundTimeoutLocked(rtMgr.items[rt3.RoundtableID])
	rtMgr.mu.Unlock()

	evR2 := waitEvent(rt3.RoundtableID, func(ev map[string]any) bool {
		cr, _ := ev["current_round"].(float64)
		return int(cr) == 2
	})
	if int(evR2["current_round"].(float64)) != 2 {
		t.Fatalf("expected timer to auto-advance to R2, got %+v", evR2)
	}

	// 4. Stop & Converge cancel active timers cleanly (no stray fire after 220ms).
	rtStop, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:        "Stop 清理定时器测试",
		Selectors:    []string{"@架构师", "@小二"},
		AutoAdvance:  boolPtr(false),
		AutoConverge: boolPtr(false),
	})
	rtMgr.mu.Lock()
	rtMgr.items[rtStop.RoundtableID].RoundDeadlineMs = time.Now().Add(100 * time.Millisecond).UnixMilli()
	rtMgr.scheduleRoundTimeoutLocked(rtMgr.items[rtStop.RoundtableID])
	rtMgr.mu.Unlock()
	stoppedSnap, _, _, stopCode, _, _ := rtMgr.Stop(rtStop.RoundtableID, false)
	if stopCode != http.StatusOK {
		t.Fatalf("Stop failed: %d", stopCode)
	}
	stopSeq := stoppedSnap.EventSeq

	rtConv, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:        "Converge 清理定时器测试",
		Selectors:    []string{"@架构师", "@小二"},
		AutoAdvance:  boolPtr(false),
		AutoConverge: boolPtr(false),
	})
	rtMgr.mu.Lock()
	rtMgr.items[rtConv.RoundtableID].RoundDeadlineMs = time.Now().Add(100 * time.Millisecond).UnixMilli()
	rtMgr.scheduleRoundTimeoutLocked(rtMgr.items[rtConv.RoundtableID])
	rtMgr.mu.Unlock()
	convSnap, convCode, _, _ := rtMgr.Converge(context.Background(), rtConv.RoundtableID)
	if convCode != http.StatusOK {
		t.Fatalf("Converge failed: %d", convCode)
	}
	convSeq := convSnap.EventSeq

	rtMgr.mu.Lock()
	_, stopHasTimer := rtMgr.deadlineTimers[rtStop.RoundtableID]
	_, convHasTimer := rtMgr.deadlineTimers[rtConv.RoundtableID]
	rtMgr.mu.Unlock()
	if stopHasTimer || convHasTimer {
		t.Fatalf("expected timers deleted on Stop/Converge: stop=%v conv=%v", stopHasTimer, convHasTimer)
	}

	time.Sleep(220 * time.Millisecond)
	rtMgr.mu.Lock()
	if rtMgr.items[rtStop.RoundtableID].Status != roundtableStatusStopped || rtMgr.items[rtStop.RoundtableID].EventSeq != stopSeq {
		rtMgr.mu.Unlock()
		t.Fatalf("stopped roundtable mutated after timer should have been cleared")
	}
	if rtMgr.items[rtConv.RoundtableID].Status != roundtableStatusDone || rtMgr.items[rtConv.RoundtableID].EventSeq != convSeq {
		rtMgr.mu.Unlock()
		t.Fatalf("converged roundtable mutated after timer should have been cleared")
	}
	rtMgr.mu.Unlock()

	// 5. Startup loadLocked() recovers an already-expired RUNNING roundtable and settles it automatically!
	recoverDir := t.TempDir()
	nowMs := time.Now().UnixMilli()
	persistedJSON := map[string]any{
		"roundtables": []*CollabRoundtable{
			{
				RoundtableID:    "rt_recover1",
				Topic:           "重启恢复超时圆桌",
				Mode:            roundtableModeReview,
				Status:          roundtableStatusRunning,
				RoundPhase:      roundtablePhaseInitialOpinions,
				CurrentRound:    1,
				MaxRounds:       1,
				RoundTimeoutSec: 60,
				RoundDeadlineMs: nowMs - 1000,
				CreatedAtMs:     nowMs - 61000,
				UpdatedAtMs:     nowMs - 61000,
				TTLAnchorMs:     nowMs - 61000,
				Seats: []RoundtableSeat{
					{SeatID: "s1", Alias: "席1", State: roundtableSeatThinking, LastReqID: "RT-RECOVER1-R1-S1"},
					{SeatID: "s2", Alias: "席2", State: roundtableSeatThinking, LastReqID: "RT-RECOVER1-R1-S2"},
				},
				Messages: []RoundtableMessage{},
			},
		},
	}
	rawBytes, _ := json.Marshal(persistedJSON)
	if err := os.WriteFile(filepath.Join(recoverDir, "roundtables.json"), rawBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	reloaded := newRoundtableManager(recoverDir, nil, nil)
	defer reloaded.Close()

	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) {
		reloaded.mu.Lock()
		st := reloaded.items["rt_recover1"].Status
		reloaded.mu.Unlock()
		if st == roundtableStatusTimedOut {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected loadLocked() startup timer to automatically settle expired persisted roundtable")
}

// P2-1..P2-5 regression suite:
// - P2-1: Single-seat timeout TOCTOU while deliverSeatFn enqueues into peerMailbox cleans up zombie mailbox item.
// - P2-2: peerMailbox expiry callback (PopForDrain / PruneExpired) triggers OnSeatDroppedFromMailbox (queued -> failed).
// - P2-3: rt.Topic strips control chars & redacts secrets via sanitizeRoundtableContent in both stored Topic and prompt.
// - P2-4: Relaxed Markdown heading suffixes & multi-fence JSON fallback in parseRoundtableSummaryOutput.
// - P2-5: canAutoAdvanceLocked strictly rejects roundtablePhaseFollowup.
func TestRoundtableP2HardeningSuite(t *testing.T) {
	// --- P2-1: Single-seat timeout TOCTOU purges zombie peerMailbox item ---
	t.Run("P2_1_SingleSeatTimeoutQueueTOCTOU", func(t *testing.T) {
		rtMgr, mgr, _, _ := newTestRoundtableHarness(t)
		mb := mgr.getPeerMailbox()

		s2Entered := make(chan struct{}, 1)
		allowS2Enqueue := make(chan struct{})
		s2Done := make(chan struct{}, 1)

		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			if seat.SeatID == "s1" {
				return roundtableDeliverResult{Delivered: true}
			}
			s2Entered <- struct{}{}
			<-allowS2Enqueue
			_, _, _, err := mb.Enqueue(seat.ConversationID, seat.WTPID, prompt, "", env, nil)
			defer func() { s2Done <- struct{}{} }()
			return roundtableDeliverResult{Queued: err == nil, Err: err}
		}

		rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:        "P2-1 单席超时入队 TOCTOU",
			Selectors:    []string{"@架构师", "@小二"},
			MaxRounds:    1,
			AutoAdvance:  boolPtr(false),
			AutoConverge: boolPtr(false),
		})
		if st != http.StatusCreated {
			t.Fatalf("create failed: %d", st)
		}
		select {
		case <-s2Entered:
		case <-time.After(2 * time.Second):
			t.Fatalf("s2 deliver goroutine did not start")
		}

		// s1 replies and s2 times out while roundtable STAYS RUNNING on Round 1!
		rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "s1 正常回复", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
		rtMgr.mu.Lock()
		rtMgr.items[rt.RoundtableID].Seats[1].State = roundtableSeatTimedOut
		rtMgr.mu.Unlock()

		// Release s2 goroutine so it enqueues AFTER s2 already became timed_out.
		close(allowS2Enqueue)
		select {
		case <-s2Done:
		case <-time.After(2 * time.Second):
			t.Fatalf("s2 enqueue did not finish")
		}

		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			if mb.Count(rt.Seats[1].ConversationID, rt.Seats[1].WTPID) == 0 {
				cur, _ := rtMgr.Get(rt.RoundtableID)
				if cur.Seats[1].State != roundtableSeatTimedOut {
					t.Fatalf("s2 state should remain timed_out, got %q", cur.Seats[1].State)
				}
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("P2-1 VIOLATION: zombie mailbox item remained after single-seat timeout TOCTOU: count=%d",
			mb.Count(rt.Seats[1].ConversationID, rt.Seats[1].WTPID))
	})

	// --- P2-2: peerMailbox PopForDrain / PruneExpired expiry callback transitions seat queued -> failed ---
	t.Run("P2_2_PeerMailboxExpiryCallback", func(t *testing.T) {
		rtMgr, mgr, _, _ := newTestRoundtableHarness(t)
		mb := mgr.getPeerMailbox()
		mbNow := time.Unix(1700000000, 0)
		var mbClockMu sync.Mutex
		mb.nowFn = func() time.Time {
			mbClockMu.Lock()
			defer mbClockMu.Unlock()
			return mbNow
		}

		s1Enqueued := make(chan struct{}, 1)
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			if seat.SeatID == "s1" {
				shortEnv := *env
				shortEnv.TTLSec = 10
				_, _, _, err := mb.Enqueue(seat.ConversationID, seat.WTPID, prompt, "", &shortEnv, nil)
				s1Enqueued <- struct{}{}
				return roundtableDeliverResult{Queued: err == nil, Err: err}
			}
			return roundtableDeliverResult{Delivered: true}
		}

		rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:        "P2-2 信箱过期回调测试",
			Selectors:    []string{"@架构师", "@小二"},
			MaxRounds:    1,
			AutoAdvance:  boolPtr(false),
			AutoConverge: boolPtr(false),
		})
		if st != http.StatusCreated {
			t.Fatalf("create failed: %d", st)
		}
		<-s1Enqueued

		// Wait until s1 transitions to queued.
		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			cur, _ := rtMgr.Get(rt.RoundtableID)
			if cur.Seats[0].State == roundtableSeatQueued {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		// Advance mailbox clock past 10s TTL and call PopForDrain -> MUST fire onDrop -> OnSeatDroppedFromMailbox!
		mbClockMu.Lock()
		mbNow = mbNow.Add(15 * time.Second)
		mbClockMu.Unlock()
		if _, ok := mb.PopForDrain(rt.Seats[0].ConversationID, rt.Seats[0].WTPID); ok {
			t.Fatalf("expected expired mailbox item not to pop")
		}

		curAfter, _ := rtMgr.Get(rt.RoundtableID)
		if curAfter.Seats[0].State != roundtableSeatFailed || !strings.Contains(curAfter.Seats[0].ErrorReason, "mailbox_expired") {
			t.Fatalf("P2-2 VIOLATION: expected s1 queued -> failed (mailbox_expired), got state=%q reason=%q",
				curAfter.Seats[0].State, curAfter.Seats[0].ErrorReason)
		}

		// Also verify PruneExpired() triggers onDrop -> OnSeatDroppedFromMailbox cleanly without deadlock!
		rtPrune, stPrune, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:        "P2-2 PruneExpired 回调测试",
			Selectors:    []string{"@架构师", "@小二"},
			MaxRounds:    1,
			AutoAdvance:  boolPtr(false),
			AutoConverge: boolPtr(false),
		})
		if stPrune != http.StatusCreated {
			t.Fatalf("create rtPrune failed: %d", stPrune)
		}
		<-s1Enqueued
		dlPrune := time.Now().Add(2 * time.Second)
		for time.Now().Before(dlPrune) {
			cur, _ := rtMgr.Get(rtPrune.RoundtableID)
			if cur.Seats[0].State == roundtableSeatQueued {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		mbClockMu.Lock()
		mbNow = mbNow.Add(15 * time.Second)
		mbClockMu.Unlock()
		if n := mb.PruneExpired(); n != 1 {
			t.Fatalf("expected PruneExpired to drop 1 expired item, got %d", n)
		}
		curPruned, _ := rtMgr.Get(rtPrune.RoundtableID)
		if curPruned.Seats[0].State != roundtableSeatFailed || !strings.Contains(curPruned.Seats[0].ErrorReason, "mailbox_expired") {
			t.Fatalf("P2-2 PruneExpired VIOLATION: expected s1 queued -> failed (mailbox_expired), got state=%q reason=%q",
				curPruned.Seats[0].State, curPruned.Seats[0].ErrorReason)
		}
	})

	// --- P2-3: rt.Topic sanitized via sanitizeRoundtableContent (strips control chars & secrets) ---
	t.Run("P2_3_TopicSanitization", func(t *testing.T) {
		rtMgr, _, _, _ := newTestRoundtableHarness(t)
		promptCh := make(chan string, 2)
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			promptCh <- prompt
			return roundtableDeliverResult{Delivered: true}
		}

		rawTopic := "\x1b[200~评审议题\x00含密匙 sk-secret1234567890abcdef\x1b[201~"
		rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:     rawTopic,
			Selectors: []string{"@架构师", "@小二"},
		})
		if st != http.StatusCreated {
			t.Fatalf("create failed: %d", st)
		}
		if strings.Contains(rt.Topic, "\x1b[200~") || strings.Contains(rt.Topic, "\x00") || strings.Contains(rt.Topic, "sk-secret1234567890abcdef") {
			t.Fatalf("P2-3 VIOLATION: rt.Topic was not sanitized: %q", rt.Topic)
		}
		select {
		case p := <-promptCh:
			if strings.Contains(p, "\x1b[200~") || strings.Contains(p, "\x00") || strings.Contains(p, "sk-secret1234567890abcdef") {
				t.Fatalf("P2-3 VIOLATION: prompt leaked unsanitized topic: %q", p)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for prompt")
		}
	})

	// --- P2-4: Relaxed Markdown heading suffixes & multi-fence JSON fallback ---
	t.Run("P2_4_RelaxedMarkdownAndMultiFenceJSON", func(t *testing.T) {
		rt := &CollabRoundtable{
			RoundtableID: "rt_p24",
			Seats: []RoundtableSeat{
				{SeatID: "s1", Alias: "架构师", ColorSlot: "indigo"},
				{SeatID: "s2", Alias: "小二", ColorSlot: "sky"},
			},
		}

		// 4a. Multi-fence: leading non-JSON ```go block MUST NOT prevent parsing the subsequent ```json block!
		multiFence := "参考改动：\n```go\nfunc demo() { return }\n```\n最终汇总：\n```json\n" +
			`{"consensus":["多围栏提取成功"],"divergences":[],"dissents":[],"decisions_needed":["确认"],"recommended_next_action":"合入"}` +
			"\n```"
		cardJSON, err := parseRoundtableSummaryOutput(multiFence, rt)
		if err != nil || cardJSON.GeneratedBy != "voice_llm" || len(cardJSON.Consensus) != 1 || cardJSON.Consensus[0] != "多围栏提取成功" {
			t.Fatalf("P2-4 multi-fence JSON fallback failed: err=%v card=%+v", err, cardJSON)
		}

		// 4b. Markdown headings with trailing counts/modifiers/colons.
		mdSuffix := `### 共识（3条）：
- 共识项一
- 共识项二

## 分歧与保留意见 (含持方):
- @架构师：保留重试上限保护

### 待拍板决策（1项）：
- 是否开启灰度

## 推荐下一步（高优）：立即执行回归测试`
		cardMD, err := parseRoundtableSummaryOutput(mdSuffix, rt)
		if err != nil || cardMD.GeneratedBy != "markdown_fallback" {
			t.Fatalf("P2-4 relaxed markdown heading parse failed: err=%v card=%+v", err, cardMD)
		}
		if len(cardMD.Consensus) != 2 || len(cardMD.Dissents) != 1 || len(cardMD.DecisionsNeeded) != 1 ||
			cardMD.RecommendedNextAction != "立即执行回归测试" {
			t.Fatalf("P2-4 markdown parsed unexpected fields: %+v", cardMD)
		}
	})

	// --- P2-5: canAutoAdvanceLocked rejects roundtablePhaseFollowup ---
	t.Run("P2_5_CanAutoAdvanceBlocksFollowup", func(t *testing.T) {
		rtMgr, _, _, _ := newTestRoundtableHarness(t)
		rt := &CollabRoundtable{
			RoundtableID: "rt_p25",
			Status:       roundtableStatusRunning,
			RoundPhase:   roundtablePhaseFollowup,
			CurrentRound: 2,
			MaxRounds:    4,
			AutoAdvance:  true,
			Seats: []RoundtableSeat{
				{SeatID: "s1", State: roundtableSeatReplied},
				{SeatID: "s2", State: roundtableSeatReplied},
			},
		}
		if rtMgr.canAutoAdvanceLocked(rt) {
			t.Fatalf("P2-5 VIOLATION: canAutoAdvanceLocked MUST return false during roundtablePhaseFollowup")
		}
		rt.RoundPhase = roundtablePhaseInitialOpinions
		if !rtMgr.canAutoAdvanceLocked(rt) {
			t.Fatalf("expected canAutoAdvanceLocked to return true for initial_opinions when 2 seats replied")
		}
	})
}

// REQ-3e11-627 Go P0-1: Negation priority in normalizeVoteChoice, normalizeStancePosition,
// and end-to-end R2/R3 parsers (no semantic inversion; no false-positive reserve on "不保留/无保留").
func TestRoundtableV3P0_1_VoteAndStanceNegationSemantics(t *testing.T) {
	cases := []struct {
		raw        string
		wantVote   string
		wantStance string
	}{
		// Explicit Chinese negations MUST NEVER invert to approve/support.
		{raw: "不同意", wantVote: "reject", wantStance: "oppose"},
		{raw: "不支持", wantVote: "reject", wantStance: "oppose"},
		{raw: "不赞成", wantVote: "reject", wantStance: "oppose"},
		{raw: "不赞同", wantVote: "reject", wantStance: "oppose"},
		{raw: "不认同", wantVote: "reject", wantStance: "oppose"},
		{raw: "不通过", wantVote: "reject", wantStance: "oppose"},
		{raw: "不采纳", wantVote: "reject", wantStance: "oppose"},
		{raw: "反对", wantVote: "reject", wantStance: "oppose"},
		{raw: "否决", wantVote: "reject", wantStance: "oppose"},
		{raw: "拒绝", wantVote: "reject", wantStance: "oppose"},
		{raw: "反驳", wantVote: "reject", wantStance: "oppose"},
		{raw: "质疑", wantVote: "reject", wantStance: "oppose"},
		// English negations.
		{raw: "disagree", wantVote: "reject", wantStance: "oppose"},
		{raw: "disapprove", wantVote: "reject", wantStance: "oppose"},
		{raw: "oppose", wantVote: "reject", wantStance: "oppose"},
		{raw: "reject", wantVote: "reject", wantStance: "oppose"},
		{raw: "against", wantVote: "reject", wantStance: "oppose"},
		{raw: "not agree", wantVote: "reject", wantStance: "oppose"},
		{raw: "do not agree", wantVote: "reject", wantStance: "oppose"},
		{raw: "don't agree", wantVote: "reject", wantStance: "oppose"},
		{raw: "not support", wantVote: "reject", wantStance: "oppose"},
		{raw: "no", wantVote: "reject", wantStance: "oppose"},
		// Positive choices.
		{raw: "同意", wantVote: "approve", wantStance: "support"},
		{raw: "支持", wantVote: "approve", wantStance: "support"},
		{raw: "赞成", wantVote: "approve", wantStance: "support"},
		{raw: "赞同", wantVote: "approve", wantStance: "support"},
		{raw: "认同", wantVote: "approve", wantStance: "support"},
		{raw: "通过", wantVote: "approve", wantStance: "support"},
		{raw: "采纳", wantVote: "approve", wantStance: "support"},
		{raw: "approve", wantVote: "approve", wantStance: "support"},
		{raw: "agree", wantVote: "approve", wantStance: "support"},
		{raw: "support", wantVote: "approve", wantStance: "support"},
		{raw: "yes", wantVote: "approve", wantStance: "support"},
		// Reserve / abstain / conditional choices.
		{raw: "保留", wantVote: "reserve", wantStance: "reserve"},
		{raw: "保留意见", wantVote: "reserve", wantStance: "reserve"},
		{raw: "弃权", wantVote: "reserve", wantStance: "reserve"},
		{raw: "中立", wantVote: "reserve", wantStance: "reserve"},
		{raw: "有条件", wantVote: "reserve", wantStance: "reserve"},
		{raw: "有条件同意", wantVote: "reserve", wantStance: "reserve"},
		{raw: "有条件支持", wantVote: "reserve", wantStance: "reserve"},
		{raw: "reserve", wantVote: "reserve", wantStance: "reserve"},
		{raw: "abstain", wantVote: "reserve", wantStance: "reserve"},
		{raw: "conditional", wantVote: "reserve", wantStance: "reserve"},
		// Boundary cases: "不保留/无保留" MUST NOT trigger reserve!
		{raw: "不保留", wantVote: "", wantStance: ""},
		{raw: "无保留", wantVote: "", wantStance: ""},
		{raw: "毫无保留支持", wantVote: "approve", wantStance: "support"},
		{raw: "无保留同意", wantVote: "approve", wantStance: "support"},
		{raw: "不保留意见，赞成", wantVote: "approve", wantStance: "support"},
	}

	for _, tc := range cases {
		gotVote, _ := normalizeVoteChoice(tc.raw)
		if gotVote != tc.wantVote {
			t.Errorf("normalizeVoteChoice(%q) = %q, want %q", tc.raw, gotVote, tc.wantVote)
		}
		gotStance := normalizeStancePosition(tc.raw)
		if gotStance != tc.wantStance {
			t.Errorf("normalizeStancePosition(%q) = %q, want %q", tc.raw, gotStance, tc.wantStance)
		}
	}

	// End-to-end R2 stance extraction check.
	seats := []RoundtableSeat{
		{SeatID: "s1", Alias: "架构师"},
		{SeatID: "s2", Alias: "小二"},
		{SeatID: "s3", Alias: "小喽喽"},
	}
	r2Content := "【逐一表态】\n" +
		"- 不同意 @小二：方案复杂度过高\n" +
		"- 不支持 @小喽喽：不具备回滚能力\n" +
		"- @架构师：同意，拆分边界清晰\n" +
		"- @小二：保留，需补充压测数据\n" +
		"【我的最终想法】按最小改动推进"
	stances, finalThought := extractRoundtableStancesAndFinalThought(r2Content, seats)
	if len(stances) != 4 || finalThought == "" {
		t.Fatalf("expected 4 stances and finalThought, got stances=%+v final=%q", stances, finalThought)
	}
	wantPos := []string{"oppose", "oppose", "support", "reserve"}
	for i, w := range wantPos {
		if stances[i].Position != w {
			t.Fatalf("R2 stance[%d] (%+v) position = %q, want %q", i, stances[i], stances[i].Position, w)
		}
	}

	// End-to-end R3 vote line extraction check.
	props := []RoundtableVoteProposal{
		{ProposalID: "P1", Title: "提案一"},
		{ProposalID: "P2", Title: "提案二"},
		{ProposalID: "P3", Title: "提案三"},
		{ProposalID: "P4", Title: "提案四"},
		{ProposalID: "P5", Title: "提案五"},
		{ProposalID: "P6", Title: "提案六"},
		{ProposalID: "P7", Title: "提案七"},
	}
	r3Content := strings.Join([]string{
		"P1: 不同意 | 理由：存在语义反转风险",
		"P2: 不支持 | 理由：依赖过重",
		"P3: 不通过 | 理由：缺少回归测试",
		"P4: disagree | 理由：breaks compatibility",
		"P5: 有条件同意 | 理由：补单测后再上",
		"P6: 毫无保留支持 | 理由：收益明确",
		"P7: 同意 | 理由：一致认可",
	}, "\n")
	votes := extractRoundtableVotes(r3Content, props, "测试")
	wantVotes := []string{"reject", "reject", "reject", "reject", "reserve", "approve", "approve"}
	if len(votes) != len(wantVotes) {
		t.Fatalf("expected %d votes, got %d: %+v", len(wantVotes), len(votes), votes)
	}
	for i, w := range wantVotes {
		if votes[i].Choice != w {
			t.Fatalf("R3 vote[%d] (%+v) choice = %q, want %q", i, votes[i], votes[i].Choice, w)
		}
	}
}

// REQ-3e11-627 Go P1-1: R2 -> R3 WS event_seq MUST be strictly monotonic and deliver the
// R2 last-seat message frame BEFORE preparing_vote and formal_vote on BOTH RecordSeatReply
// and collectTranscriptReplies paths.
func TestRoundtableV3P1_1_R2ToR3EventSeqMonotonicOrder(t *testing.T) {
	type capturedEvent struct {
		seq       uint64
		round     int
		phase     string
		latestMsg string
		msgRound  int
	}

	assertR2ToR3Sequence := func(t *testing.T, events []capturedEvent, lastR2Content string) {
		t.Helper()
		if len(events) == 0 {
			t.Fatalf("expected non-empty roundtable_updated events")
		}
		lastR2Idx := -1
		prepIdx := -1
		formalIdx := -1
		for i, ev := range events {
			if i > 0 && ev.seq <= events[i-1].seq {
				t.Fatalf("P1-1 VIOLATION: non-monotonic event_seq at idx %d: prev=%d cur=%d (all=%+v)",
					i, events[i-1].seq, ev.seq, events)
			}
			if ev.round == 2 && ev.phase == roundtablePhaseCrossDebate && strings.Contains(ev.latestMsg, lastR2Content) {
				lastR2Idx = i
			}
			if ev.phase == roundtablePhasePreparingVote && prepIdx < 0 {
				prepIdx = i
			}
			if ev.round == 3 && ev.phase == roundtablePhaseFormalVote && formalIdx < 0 {
				formalIdx = i
			}
		}
		if lastR2Idx < 0 {
			t.Fatalf("P1-1 VIOLATION: missing R2 last-seat cross_debate event for %q; events=%+v", lastR2Content, events)
		}
		if prepIdx < 0 || formalIdx < 0 {
			t.Fatalf("P1-1 VIOLATION: missing preparing_vote(%d) or formal_vote(%d); events=%+v", prepIdx, formalIdx, events)
		}
		if !(lastR2Idx < prepIdx && prepIdx < formalIdx) {
			t.Fatalf("P1-1 VIOLATION: expected R2 last-seat (%d) < preparing_vote (%d) < formal_vote (%d); events=%+v",
				lastR2Idx, prepIdx, formalIdx, events)
		}
	}

	captureFn := func(evMu *sync.Mutex, events *[]capturedEvent, rtID string) func(map[string]any) {
		return func(ev map[string]any) {
			if ev["type"] != "roundtable_updated" || ev["roundtable_id"] != rtID {
				return
			}
			seq, _ := ev["event_seq"].(uint64)
			round, _ := ev["current_round"].(int)
			phase, _ := ev["round_phase"].(string)
			msgText := ""
			msgRound := 0
			if lm, ok := ev["latest_message"].(*RoundtableMessage); ok && lm != nil {
				msgText = lm.Content
				msgRound = lm.Round
			}
			evMu.Lock()
			*events = append(*events, capturedEvent{
				seq:       seq,
				round:     round,
				phase:     phase,
				latestMsg: msgText,
				msgRound:  msgRound,
			})
			evMu.Unlock()
		}
	}

	t.Run("RecordSeatReplyPath", func(t *testing.T) {
		rtMgr, _, _, _ := newTestRoundtableHarness(t)
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			return roundtableDeliverResult{Delivered: true}
		}
		rtMgr.extractVoteProposalsFn = func(ctx context.Context, rt *CollabRoundtable) []RoundtableVoteProposal {
			time.Sleep(25 * time.Millisecond)
			return []RoundtableVoteProposal{
				{ProposalID: "P1", Title: "方案A"},
				{ProposalID: "P2", Title: "方案B"},
			}
		}

		rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:        "R2->R3 RecordSeatReply 顺序性测试",
			Selectors:    []string{"@架构师", "@小二"},
			MaxRounds:    3,
			AutoAdvance:  boolPtr(true),
			AutoConverge: boolPtr(false),
		})
		if st != http.StatusCreated {
			t.Fatalf("create failed: %d", st)
		}

		var evMu sync.Mutex
		var events []capturedEvent
		rtMgr.broadcastFn = captureFn(&evMu, &events, rt.RoundtableID)

		// Finish R1 -> R2.
		rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "R1 席1观点", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
		rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "R1 席2观点", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)

		gotR2, _ := rtMgr.Get(rt.RoundtableID)
		if gotR2.CurrentRound != 2 {
			t.Fatalf("expected R2, got %d", gotR2.CurrentRound)
		}
		// Finish R2 -> triggers preparing_vote -> formal_vote.
		rtMgr.OnPeerReply(gotR2.Seats[0].LastReqID, "R2 席1互评", gotR2.Seats[0].WTPID, gotR2.Seats[0].ConversationID, true)
		rtMgr.OnPeerReply(gotR2.Seats[1].LastReqID, "R2_LAST_SEAT_REPLY_RECORD", gotR2.Seats[1].WTPID, gotR2.Seats[1].ConversationID, true)

		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			evMu.Lock()
			gotFormal := false
			for _, ev := range events {
				if ev.round == 3 && ev.phase == roundtablePhaseFormalVote {
					gotFormal = true
					break
				}
			}
			evMu.Unlock()
			if gotFormal {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		evMu.Lock()
		copied := append([]capturedEvent(nil), events...)
		evMu.Unlock()
		assertR2ToR3Sequence(t, copied, "R2_LAST_SEAT_REPLY_RECORD")
	})

	t.Run("CollectTranscriptRepliesPath", func(t *testing.T) {
		rtMgr, _, _, _ := newTestRoundtableHarness(t)
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			return roundtableDeliverResult{Delivered: true}
		}
		rtMgr.extractVoteProposalsFn = func(ctx context.Context, rt *CollabRoundtable) []RoundtableVoteProposal {
			time.Sleep(25 * time.Millisecond)
			return []RoundtableVoteProposal{
				{ProposalID: "P1", Title: "方案A"},
				{ProposalID: "P2", Title: "方案B"},
			}
		}
		var trMu sync.Mutex
		transcripts := map[string][]AgyChatItem{}
		rtMgr.getTranscriptFn = func(convID string) (cachedTranscript, error) {
			trMu.Lock()
			defer trMu.Unlock()
			return cachedTranscript{items: append([]AgyChatItem(nil), transcripts[convID]...), runState: stateIdle}, nil
		}

		rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:        "R2->R3 collectTranscriptReplies 顺序性测试",
			Selectors:    []string{"@架构师", "@小二"},
			MaxRounds:    3,
			AutoAdvance:  boolPtr(true),
			AutoConverge: boolPtr(false),
		})
		if st != http.StatusCreated {
			t.Fatalf("create failed: %d", st)
		}

		var evMu sync.Mutex
		var events []capturedEvent
		rtMgr.broadcastFn = captureFn(&evMu, &events, rt.RoundtableID)

		// Finish R1 via transcript collection.
		trMu.Lock()
		transcripts[rt.Seats[0].ConversationID] = []AgyChatItem{
			{Seq: 1, Role: "assistant", Content: "[DONE " + rt.Seats[0].LastReqID + "] R1-s1", Status: "done"},
		}
		transcripts[rt.Seats[1].ConversationID] = []AgyChatItem{
			{Seq: 1, Role: "assistant", Content: "[DONE " + rt.Seats[1].LastReqID + "] R1-s2", Status: "done"},
		}
		trMu.Unlock()
		rtMgr.collectTranscriptReplies(map[string]bool{rt.RoundtableID: true})

		gotR2, _ := rtMgr.Get(rt.RoundtableID)
		if gotR2.CurrentRound != 2 {
			t.Fatalf("expected R2, got %d", gotR2.CurrentRound)
		}

		// Finish R2 via transcript collection (s1 first, then s2 triggers R2->R3).
		trMu.Lock()
		transcripts[gotR2.Seats[0].ConversationID] = append(transcripts[gotR2.Seats[0].ConversationID],
			AgyChatItem{Seq: 2, Role: "assistant", Content: "[DONE " + gotR2.Seats[0].LastReqID + "] R2-s1", Status: "done"})
		trMu.Unlock()
		rtMgr.collectTranscriptReplies(map[string]bool{rt.RoundtableID: true})

		trMu.Lock()
		transcripts[gotR2.Seats[1].ConversationID] = append(transcripts[gotR2.Seats[1].ConversationID],
			AgyChatItem{Seq: 2, Role: "assistant", Content: "[DONE " + gotR2.Seats[1].LastReqID + "] R2_LAST_SEAT_REPLY_COLLECT", Status: "done"})
		trMu.Unlock()
		rtMgr.collectTranscriptReplies(map[string]bool{rt.RoundtableID: true})

		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			evMu.Lock()
			gotFormal := false
			for _, ev := range events {
				if ev.round == 3 && ev.phase == roundtablePhaseFormalVote {
					gotFormal = true
					break
				}
			}
			evMu.Unlock()
			if gotFormal {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		evMu.Lock()
		copied := append([]capturedEvent(nil), events...)
		evMu.Unlock()
		assertR2ToR3Sequence(t, copied, "R2_LAST_SEAT_REPLY_COLLECT")
	})
}

// REQ-3e11-627 Go P1-2: AgyTabSummary / AgyConversationSummary MUST explicitly emit
// `"in_roundtable":false` (no omitempty) and zero all 8 roundtable fields for non-participants.
func TestRoundtableV3P1_2_InRoundtableExplicitFalseAndZeroed(t *testing.T) {
	rtMgr, _, _, _ := newTestRoundtableHarness(t)
	nowMs := rtMgr.now().UnixMilli()
	rtMgr.mu.Lock()
	rtMgr.items["rt_active01"] = &CollabRoundtable{
		RoundtableID: "rt_active01",
		Topic:        "活跃圆桌",
		Status:       roundtableStatusRunning,
		CurrentRound: 2,
		MaxRounds:    3,
		RoundPhase:   roundtablePhaseCrossDebate,
		UpdatedAtMs:  nowMs,
		Seats: []RoundtableSeat{
			{SeatID: "s1", WTPID: 1001, ConversationID: "11111111-1111-1111-1111-111111111111", Alias: "架构师", State: roundtableSeatThinking},
		},
	}
	rtMgr.mu.Unlock()

	makeDirtyTab := func(pid uint32, cid string) AgyTabSummary {
		return AgyTabSummary{
			WTPID:                 pid,
			ConversationID:        cid,
			InRoundtable:          true,
			ActiveRoundtableID:    "rt_stale",
			ActiveRoundtableCount: 2,
			RoundtableTopic:       "过期议题",
			RoundtableRound:       2,
			RoundtableMaxRounds:   3,
			RoundtablePhase:       roundtablePhaseCrossDebate,
			RoundtableSeatState:   roundtableSeatSpeaking,
		}
	}
	makeDirtyConv := func(pid uint32, cid string) AgyConversationSummary {
		return AgyConversationSummary{
			BoundPID:              pid,
			ConversationID:        cid,
			InRoundtable:          true,
			ActiveRoundtableID:    "rt_stale",
			ActiveRoundtableCount: 2,
			RoundtableTopic:       "过期议题",
			RoundtableRound:       2,
			RoundtableMaxRounds:   3,
			RoundtablePhase:       roundtablePhaseCrossDebate,
			RoundtableSeatState:   roundtableSeatSpeaking,
		}
	}

	assertZeroedTab := func(t *testing.T, tab AgyTabSummary) {
		t.Helper()
		if tab.InRoundtable || tab.ActiveRoundtableID != "" || tab.ActiveRoundtableCount != 0 ||
			tab.RoundtableTopic != "" || tab.RoundtableRound != 0 || tab.RoundtableMaxRounds != 0 ||
			tab.RoundtablePhase != "" || tab.RoundtableSeatState != "" {
			t.Fatalf("expected all 8 roundtable fields cleared on non-participant tab, got %+v", tab)
		}
		raw, err := json.Marshal(tab)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"in_roundtable":false`) {
			t.Fatalf("expected explicit \"in_roundtable\":false in tab JSON, got %s", string(raw))
		}
	}
	assertZeroedConv := func(t *testing.T, conv AgyConversationSummary) {
		t.Helper()
		if conv.InRoundtable || conv.ActiveRoundtableID != "" || conv.ActiveRoundtableCount != 0 ||
			conv.RoundtableTopic != "" || conv.RoundtableRound != 0 || conv.RoundtableMaxRounds != 0 ||
			conv.RoundtablePhase != "" || conv.RoundtableSeatState != "" {
			t.Fatalf("expected all 8 roundtable fields cleared on non-participant conv, got %+v", conv)
		}
		raw, err := json.Marshal(conv)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"in_roundtable":false`) {
			t.Fatalf("expected explicit \"in_roundtable\":false in conv JSON, got %s", string(raw))
		}
	}

	// Case 1: Active roundtable exists -> participant updated, non-participant explicitly cleared.
	tabs := []AgyTabSummary{
		makeDirtyTab(1001, "11111111-1111-1111-1111-111111111111"),
		makeDirtyTab(1006, "66666666-6666-6666-6666-666666666666"),
	}
	decorateTabsWithRoundtableState(tabs, rtMgr)
	if !tabs[0].InRoundtable || tabs[0].ActiveRoundtableID != "rt_active01" {
		t.Fatalf("expected tab 1001 decorated as active participant, got %+v", tabs[0])
	}
	assertZeroedTab(t, tabs[1])

	convs := []AgyConversationSummary{
		makeDirtyConv(1001, "11111111-1111-1111-1111-111111111111"),
		makeDirtyConv(1006, "66666666-6666-6666-6666-666666666666"),
	}
	decorateConvsWithRoundtableState(convs, rtMgr)
	if !convs[0].InRoundtable || convs[0].ActiveRoundtableID != "rt_active01" {
		t.Fatalf("expected conv 1001 decorated as active participant, got %+v", convs[0])
	}
	assertZeroedConv(t, convs[1])

	// Case 2: All roundtables ended (0 active) -> previously participating items MUST be cleared!
	rtMgr.mu.Lock()
	rtMgr.items["rt_active01"].Status = roundtableStatusDone
	rtMgr.mu.Unlock()
	decorateTabsWithRoundtableState(tabs, rtMgr)
	assertZeroedTab(t, tabs[0])
	decorateConvsWithRoundtableState(convs, rtMgr)
	assertZeroedConv(t, convs[0])

	// Case 3: nil rtMgr -> still clears stale fields.
	dirtyTab := []AgyTabSummary{makeDirtyTab(1001, "11111111-1111-1111-1111-111111111111")}
	decorateTabsWithRoundtableState(dirtyTab, nil)
	assertZeroedTab(t, dirtyTab[0])
	dirtyConv := []AgyConversationSummary{makeDirtyConv(1001, "11111111-1111-1111-1111-111111111111")}
	decorateConvsWithRoundtableState(dirtyConv, nil)
	assertZeroedConv(t, dirtyConv[0])
}

// REQ-3e11-627 Go P2-1..3 hardening regressions.
func TestRoundtableV3P2HardeningRegressions(t *testing.T) {
	// P2-1a: prepareVoteAndAdvanceToR3 panic MUST recover AND roll back RoundPhase from preparing_vote -> cross_debate.
	t.Run("P2_1_PrepareVotePanicRollsBackPhase", func(t *testing.T) {
		rtMgr, _, _, _ := newTestRoundtableHarness(t)
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			return roundtableDeliverResult{Delivered: true}
		}
		panickedOnce := false
		rtMgr.extractVoteProposalsFn = func(ctx context.Context, rt *CollabRoundtable) []RoundtableVoteProposal {
			if !panickedOnce {
				panickedOnce = true
				panic("simulated extractor crash")
			}
			return []RoundtableVoteProposal{
				{ProposalID: "P1", Title: "恢复提案1"},
				{ProposalID: "P2", Title: "恢复提案2"},
			}
		}

		rt, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:        "preparing_vote panic 回退测试",
			Selectors:    []string{"@架构师", "@小二"},
			MaxRounds:    3,
			AutoAdvance:  boolPtr(true),
			AutoConverge: boolPtr(false),
		})
		rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "R1-s1", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
		rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "R1-s2", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)
		gotR2, _ := rtMgr.Get(rt.RoundtableID)
		rtMgr.OnPeerReply(gotR2.Seats[0].LastReqID, "R2-s1", gotR2.Seats[0].WTPID, gotR2.Seats[0].ConversationID, true)
		rtMgr.OnPeerReply(gotR2.Seats[1].LastReqID, "R2-s2", gotR2.Seats[1].WTPID, gotR2.Seats[1].ConversationID, true)

		// Must recover and roll back RoundPhase to cross_debate (never stuck in preparing_vote!).
		dl := time.Now().Add(2 * time.Second)
		rolledBack := false
		for time.Now().Before(dl) {
			cur, _ := rtMgr.Get(rt.RoundtableID)
			if cur != nil && cur.CurrentRound == 2 && cur.RoundPhase == roundtablePhaseCrossDebate && panickedOnce {
				rolledBack = true
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !rolledBack {
			cur, _ := rtMgr.Get(rt.RoundtableID)
			t.Fatalf("P2-1 VIOLATION: roundtable stuck in phase=%q after extractor panic", cur.RoundPhase)
		}

		// Subsequent manual NextRound MUST succeed now that preparing_vote was rolled back!
		r3, st, code, _ := rtMgr.NextRound(context.Background(), rt.RoundtableID)
		if st != http.StatusOK || code != "" || r3.CurrentRound != 3 || r3.RoundPhase != roundtablePhaseFormalVote {
			t.Fatalf("expected NextRound recovery to R3 formal_vote, got st=%d code=%s rt=%+v", st, code, r3)
		}
	})

	// P2-1b: RetrySeat resuming a STOPPED/TIMED_OUT roundtable with stale preparing_vote phase resets phase cleanly.
	t.Run("P2_1_RetrySeatResetsStalePreparingVotePhase", func(t *testing.T) {
		rtMgr, _, _, _ := newTestRoundtableHarness(t)
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			return roundtableDeliverResult{Delivered: true}
		}
		rt, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:        "RetrySeat 清理残留 preparing_vote",
			Selectors:    []string{"@架构师", "@小二"},
			MaxRounds:    3,
			AutoAdvance:  boolPtr(false),
			AutoConverge: boolPtr(false),
		})
		rtMgr.mu.Lock()
		cur := rtMgr.items[rt.RoundtableID]
		cur.CurrentRound = 2
		cur.Status = roundtableStatusStopped
		cur.RoundPhase = roundtablePhasePreparingVote
		cur.Seats[0].State = roundtableSeatFailed
		rtMgr.mu.Unlock()

		retried, _, _, st, code, _ := rtMgr.RetrySeat(context.Background(), rt.RoundtableID, "s1")
		if st != http.StatusOK || code != "" {
			t.Fatalf("RetrySeat failed: st=%d code=%s", st, code)
		}
		if retried.RoundPhase == roundtablePhasePreparingVote || retried.RoundPhase != roundtablePhaseCrossDebate {
			t.Fatalf("P2-1 VIOLATION: RetrySeat left stale RoundPhase=%q, want cross_debate", retried.RoundPhase)
		}
	})

	// P2-2: triggerAutoConvergeAsync & Converge join bgWG and respect closeCtx cancellation on Close().
	t.Run("P2_2_AutoConvergeBgWGAndCloseCtxCancel", func(t *testing.T) {
		dir := t.TempDir()
		rtMgr := newRoundtableManager(dir, nil, nil)
		rtMgr.defaultSpeakPacingMs = 0
		rtMgr.isAliveFn = func(uint32) bool { return true }
		rtMgr.listTabsFn = func() []AgyTabSummary {
			return []AgyTabSummary{
				{WTPID: 1001, ConversationID: "11111111-1111-1111-1111-111111111111", Alias: "架构师", Provider: "agy"},
				{WTPID: 1002, ConversationID: "22222222-2222-2222-2222-222222222222", Alias: "小二", Provider: "agy"},
			}
		}
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			return roundtableDeliverResult{Delivered: true}
		}

		sumEntered := make(chan struct{}, 1)
		sumCanceled := make(chan struct{}, 1)
		rtMgr.summarizeFn = func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
			select {
			case sumEntered <- struct{}{}:
			default:
			}
			<-ctx.Done()
			select {
			case sumCanceled <- struct{}{}:
			default:
			}
			return nil, ctx.Err()
		}

		rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:        "AutoConverge bgWG & closeCtx 测试",
			Selectors:    []string{"@架构师", "@小二"},
			MaxRounds:    1,
			AutoAdvance:  boolPtr(false),
			AutoConverge: boolPtr(true),
		})
		if st != http.StatusCreated {
			t.Fatalf("create failed: %d", st)
		}
		rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "R1-s1", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
		rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "R1-s2", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)

		select {
		case <-sumEntered:
		case <-time.After(2 * time.Second):
			t.Fatalf("auto-converge did not enter summarizeFn")
		}

		closeStart := time.Now()
		rtMgr.Close()
		elapsed := time.Since(closeStart)
		if elapsed > 2*time.Second {
			t.Fatalf("P2-2 VIOLATION: Close() waited too long (%v) instead of canceling Converge via closeCtx", elapsed)
		}
		select {
		case <-sumCanceled:
		default:
			t.Fatalf("P2-2 VIOLATION: summarizeFn ctx was not canceled by Close()")
		}
		// Triggering after Close() MUST be a safe no-op.
		rtMgr.triggerAutoConvergeAsync(rt.RoundtableID)
		if _, stAfter, codeAfter, _ := rtMgr.Converge(context.Background(), rt.RoundtableID); stAfter != http.StatusConflict || codeAfter != "closed" {
			t.Fatalf("expected 409 closed after Close(), got st=%d code=%s", stAfter, codeAfter)
		}
	})

	// P2-3: detailPath trims rtID; loadLocked validates rt.RoundtableID == expectedID AND recovers from detailDir when index is missing.
	t.Run("P2_3_DetailPathTrimIDValidationAndMissingIndexRecovery", func(t *testing.T) {
		dir := t.TempDir()
		rtMgr := newRoundtableManager(dir, nil, nil)

		pTrim, okTrim := rtMgr.detailPath("  rt_trim01  ")
		if !okTrim || filepath.Base(pTrim) != "rt_trim01.json" {
			t.Fatalf("P2-3 VIOLATION: detailPath did not trim valid ID: ok=%v path=%q", okTrim, pTrim)
		}
		if _, okBad := rtMgr.detailPath("  ../evil  "); okBad {
			t.Fatalf("P2-3 VIOLATION: detailPath accepted traversal ID")
		}
		rtMgr.Close()

		// Prepare detailDir with 1 valid detail file and 1 tampered/mismatched ID file, WITHOUT roundtables_index.json!
		detailDir := filepath.Join(dir, "roundtables")
		if err := os.MkdirAll(detailDir, 0o700); err != nil {
			t.Fatal(err)
		}
		goodFile := persistedRoundtableFile{
			SchemaVersion: roundtableSchemaVersionV3,
			Roundtable: &CollabRoundtable{
				RoundtableID: "rt_good01",
				Topic:        "索引缺失兜底恢复测试",
				Status:       roundtableStatusDone,
				CurrentRound: 3,
				MaxRounds:    3,
				UpdatedAtMs:  time.Now().UnixMilli(),
				Seats:        []RoundtableSeat{{SeatID: "s1", Alias: "架构师", State: roundtableSeatReplied}},
				Messages:     []RoundtableMessage{{MsgID: "m_001", Round: 1, Kind: "topic", Content: "恢复成功"}},
			},
		}
		goodRaw, _ := json.Marshal(goodFile)
		if err := os.WriteFile(filepath.Join(detailDir, "rt_good01.json"), goodRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		tamperedFile := persistedRoundtableFile{
			SchemaVersion: roundtableSchemaVersionV3,
			Roundtable: &CollabRoundtable{
				RoundtableID: "rt_other99", // Mismatched with filename rt_tamper.json!
				Topic:        "篡改错位测试",
				Status:       roundtableStatusDone,
				UpdatedAtMs:  time.Now().UnixMilli(),
			},
		}
		tamperedRaw, _ := json.Marshal(tamperedFile)
		if err := os.WriteFile(filepath.Join(detailDir, "rt_tamper.json"), tamperedRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(filepath.Join(dir, "roundtables_index.json"))
		_ = os.Remove(filepath.Join(dir, "roundtables.json"))

		reloaded := newRoundtableManager(dir, nil, nil)
		defer reloaded.Close()

		gotGood, okGood := reloaded.Get("rt_good01")
		if !okGood || gotGood.Topic != "索引缺失兜底恢复测试" {
			t.Fatalf("P2-3 VIOLATION: failed to recover rt_good01 when index was missing: ok=%v got=%+v", okGood, gotGood)
		}
		if _, okTamper := reloaded.Get("rt_tamper"); okTamper {
			t.Fatalf("P2-3 VIOLATION: mismatched detail file loaded under filename rt_tamper")
		}
		if _, okOther := reloaded.Get("rt_other99"); okOther {
			t.Fatalf("P2-3 VIOLATION: tampered detail file injected rt_other99 into memory!")
		}
		if _, err := os.Stat(filepath.Join(dir, "roundtables_index.json")); err != nil {
			t.Fatalf("P2-3 VIOLATION: expected roundtables_index.json rebuilt after fallback scan: %v", err)
		}
	})
}
