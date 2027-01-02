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

func TestRoundtableV3BgCollectorOnDemandLifecycle(t *testing.T) {
	rtMgr, _, _, _ := newTestRoundtableHarness(t)
	rtMgr.bgCollectInterval = 20 * time.Millisecond
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		return roundtableDeliverResult{Delivered: true}
	}

	// Idle manager MUST have 0 background collector goroutines.
	rtMgr.mu.Lock()
	if rtMgr.bgCollectorRunning {
		rtMgr.mu.Unlock()
		t.Fatalf("expected bgCollectorRunning=false when idle")
	}
	rtMgr.mu.Unlock()

	var trMu sync.Mutex
	transcripts := map[string][]AgyChatItem{}
	rtMgr.getTranscriptFn = func(convID string) (cachedTranscript, error) {
		trMu.Lock()
		defer trMu.Unlock()
		items := append([]AgyChatItem(nil), transcripts[convID]...)
		return cachedTranscript{items: items, runState: stateIdle}, nil
	}

	rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:        "无 Stop Hook 的 Codex/pi/AStudio 后台自主采集验证",
		Selectors:    []string{"@架构师", "@小助手"},
		MaxRounds:    1,
		AutoAdvance:  boolPtr(false),
		AutoConverge: boolPtr(false),
	})
	if st != http.StatusCreated {
		t.Fatalf("create failed: %d", st)
	}

	// Collector MUST be running while seats are thinking.
	rtMgr.mu.Lock()
	runningNow := rtMgr.bgCollectorRunning
	rtMgr.mu.Unlock()
	if !runningNow {
		t.Fatalf("expected bg collector to auto-start when thinking seats exist")
	}

	// Write transcript replies directly WITHOUT calling OnSeatStopped or GET/List!
	trMu.Lock()
	transcripts[rt.Seats[0].ConversationID] = []AgyChatItem{
		{Seq: 1, Role: "user", Content: "[" + rt.Seats[0].LastReqID + "] 议题", Status: "done"},
		{Seq: 2, Role: "assistant", Content: "[DONE " + rt.Seats[0].LastReqID + "]\n架构师后台回复内容", Status: "done"},
	}
	transcripts[rt.Seats[1].ConversationID] = []AgyChatItem{
		{Seq: 1, Role: "user", Content: "[" + rt.Seats[1].LastReqID + "] 议题", Status: "done"},
		{Seq: 2, Role: "assistant", Content: "[DONE " + rt.Seats[1].LastReqID + "]\nCodex 无 Hook 后台回复内容", Status: "done"},
	}
	trMu.Unlock()

	// Wait purely for bg collector to harvest both replies AND auto-exit to 0 goroutines!
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rtMgr.mu.Lock()
		cur := rtMgr.items[rt.RoundtableID]
		bothReplied := cur != nil && cur.Seats[0].State == roundtableSeatReplied && cur.Seats[1].State == roundtableSeatReplied
		collectorStopped := !rtMgr.bgCollectorRunning
		rtMgr.mu.Unlock()
		if bothReplied && collectorStopped {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	rtMgr.mu.Lock()
	cur := rtMgr.items[rt.RoundtableID]
	bgStill := rtMgr.bgCollectorRunning
	rtMgr.mu.Unlock()
	t.Fatalf("expected bg collector to harvest both replies and auto-exit; bgRunning=%v seats=%+v", bgStill, cur.Seats)
}

func TestRoundtableV3ConversationsOverviewDecorateAndExplicitWSReset(t *testing.T) {
	rtMgr, _, _, advance := newTestRoundtableHarness(t)
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		return roundtableDeliverResult{Delivered: true}
	}

	nowMs := rtMgr.now().UnixMilli()
	rtMgr.mu.Lock()
	rtMgr.items["rt_conv01"] = &CollabRoundtable{
		RoundtableID: "rt_conv01",
		Topic:        "收敛中圆桌",
		Status:       roundtableStatusConverging,
		CurrentRound: 2,
		MaxRounds:    3,
		RoundPhase:   roundtablePhaseConverging,
		UpdatedAtMs:  nowMs + 5000, // Newer than RUNNING, but RUNNING MUST win primary!
		Seats: []RoundtableSeat{
			{SeatID: "s1", WTPID: 1001, ConversationID: "11111111-1111-1111-1111-111111111111", Alias: "架构师", State: roundtableSeatReplied},
			{SeatID: "s2", WTPID: 1002, ConversationID: "22222222-2222-2222-2222-222222222222", Alias: "小二", State: roundtableSeatReplied},
		},
	}
	rtMgr.items["rt_run_b"] = &CollabRoundtable{
		RoundtableID:        "rt_run_b",
		Topic:               "进行中圆桌B",
		Status:              roundtableStatusRunning,
		CurrentRound:        2,
		MaxRounds:           3,
		RoundPhase:          roundtablePhaseCrossDebate,
		ActiveSpeakerSeatID: "s1",
		UpdatedAtMs:         nowMs + 2000,
		Seats: []RoundtableSeat{
			{SeatID: "s1", WTPID: 1001, ConversationID: "11111111-1111-1111-1111-111111111111", Alias: "架构师", State: roundtableSeatSpeaking},
			{SeatID: "s2", WTPID: 1003, ConversationID: "33333333-3333-3333-3333-333333333333", Alias: "小喽喽", State: roundtableSeatQueuedToSpeak},
		},
	}
	rtMgr.items["rt_run_a"] = &CollabRoundtable{
		RoundtableID: "rt_run_a",
		Topic:        "进行中圆桌A(同时间字典序优先)",
		Status:       roundtableStatusRunning,
		CurrentRound: 1,
		MaxRounds:    3,
		RoundPhase:   roundtablePhaseInitialOpinions,
		UpdatedAtMs:  nowMs + 2000, // Same UpdatedAtMs as rt_run_b -> rt_run_a wins lexicographically!
		Seats: []RoundtableSeat{
			{SeatID: "s1", WTPID: 1001, ConversationID: "11111111-1111-1111-1111-111111111111", Alias: "架构师", State: roundtableSeatThinking},
			{SeatID: "s2", WTPID: 1004, ConversationID: "44444444-4444-4444-4444-444444444444", Alias: "小助手", State: roundtableSeatThinking},
		},
	}
	rtMgr.items["rt_done_recent"] = &CollabRoundtable{
		RoundtableID: "rt_done_recent",
		Topic:        "刚结束的圆桌",
		Status:       roundtableStatusDone,
		CurrentRound: 3,
		MaxRounds:    3,
		RoundPhase:   roundtablePhaseCompleted,
		UpdatedAtMs:  nowMs - 2*60*1000, // 2m ago -> included in active_roundtables[]!
		SummaryCard: &RoundtableSummaryCard{
			AgreedItems:   []RoundtableVoteTally{{ProposalID: "P1", Topic: "共识1", Outcome: "agreed"}},
			DisputedItems: []RoundtableVoteTally{{ProposalID: "P2", Topic: "争议1", Outcome: "disputed"}},
		},
		Seats: []RoundtableSeat{{SeatID: "s1", WTPID: 1005, Alias: "UI", State: roundtableSeatReplied}},
	}
	rtMgr.items["rt_done_old"] = &CollabRoundtable{
		RoundtableID: "rt_done_old",
		Topic:        "很久前结束的圆桌",
		Status:       roundtableStatusDone,
		UpdatedAtMs:  nowMs - 20*60*1000, // 20m ago -> excluded from active_roundtables[]!
	}
	rtMgr.mu.Unlock()

	overviews := rtMgr.ListActiveOverviews()
	if len(overviews) != 4 {
		t.Fatalf("expected 4 overviews (2 RUNNING + 1 CONVERGING + 1 recent DONE), got %d: %+v", len(overviews), overviews)
	}
	if overviews[0].RoundtableID != "rt_run_a" || overviews[1].RoundtableID != "rt_run_b" ||
		overviews[2].RoundtableID != "rt_conv01" || overviews[3].RoundtableID != "rt_done_recent" {
		t.Fatalf("unexpected deterministic overview order: %+v", overviews)
	}
	if overviews[1].SpeakingAlias != "架构师" || overviews[1].QueuedCount != 1 {
		t.Fatalf("expected rt_run_b speaking=架构师 queued=1, got %+v", overviews[1])
	}
	if overviews[3].AgreedCount != 1 || overviews[3].DisputedCount != 1 {
		t.Fatalf("expected recent DONE agreed=1 disputed=1, got %+v", overviews[3])
	}

	// Deterministic tab decoration: tab 1001 is in 3 active roundtables (rt_run_a, rt_run_b, rt_conv01) -> rt_run_a MUST win!
	tabs := []AgyTabSummary{
		{WTPID: 1001, ConversationID: "11111111-1111-1111-1111-111111111111"},
		{WTPID: 1002, ConversationID: "22222222-2222-2222-2222-222222222222"},
		{WTPID: 1006, ConversationID: "66666666-6666-6666-6666-666666666666"},
	}
	decorateTabsWithRoundtableState(tabs, rtMgr)
	if !tabs[0].InRoundtable || tabs[0].ActiveRoundtableID != "rt_run_a" || tabs[0].ActiveRoundtableCount != 3 || tabs[0].RoundtableSeatState != roundtableSeatThinking {
		t.Fatalf("unexpected primary decoration for tab 1001: %+v", tabs[0])
	}
	if !tabs[1].InRoundtable || tabs[1].ActiveRoundtableID != "rt_conv01" || tabs[1].ActiveRoundtableCount != 1 {
		t.Fatalf("unexpected decoration for tab 1002: %+v", tabs[1])
	}
	if tabs[2].InRoundtable || tabs[2].ActiveRoundtableID != "" {
		t.Fatalf("unrelated tab 1006 should not be in_roundtable: %+v", tabs[2])
	}

	// Explicit false / "" emission on WS / chat snapshot when not in roundtable!
	frame := map[string]any{}
	applyRoundtableStateToMap(frame, rtMgr.LookupSessionRoundtableState("66666666-6666-6666-6666-666666666666", 1006))
	rawFrame, _ := json.Marshal(frame)
	if !strings.Contains(string(rawFrame), `"in_roundtable":false`) || !strings.Contains(string(rawFrame), `"active_roundtable_id":""`) {
		t.Fatalf("WS frame MUST explicitly emit in_roundtable:false and active_roundtable_id:\"\": %s", string(rawFrame))
	}

	// Advance clock 12m -> rt_done_recent drops out of recent DONE window.
	advance(12 * time.Minute)
	overviews2 := rtMgr.ListActiveOverviews()
	if len(overviews2) != 3 {
		t.Fatalf("expected rt_done_recent to age out after 10m, got %d", len(overviews2))
	}
}

func TestRoundtableV3FCFSSingleMicSpeakQueueAndAntiSpoiler(t *testing.T) {
	rtMgr, mgr, _, advance := newTestRoundtableHarness(t)
	rtMgr.defaultSpeakPacingMs = 90 // Real single-mic pacing window!
	rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
		return roundtableDeliverResult{Delivered: true}
	}

	var trMu sync.Mutex
	transcripts := map[string][]AgyChatItem{}
	rtMgr.getTranscriptFn = func(convID string) (cachedTranscript, error) {
		trMu.Lock()
		defer trMu.Unlock()
		return cachedTranscript{items: append([]AgyChatItem(nil), transcripts[convID]...), runState: stateIdle}, nil
	}

	evCh, unsub := mgr.subscribeEvents()
	defer unsub()

	rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
		Topic:        "FCFS 单麦顺序发言与防剧透测试",
		Selectors:    []string{"@架构师", "@小二", "@小喽喽", "@小助手"},
		MaxRounds:    1,
		AutoAdvance:  boolPtr(false),
		AutoConverge: boolPtr(false),
	})
	if st != http.StatusCreated {
		t.Fatalf("create failed: %d", st)
	}
	if rt.SchemaVersion != roundtableSchemaVersionV3 || rt.SpeakPacingMs != 90 {
		t.Fatalf("unexpected v3 create fields: schema=%d pacing=%d", rt.SchemaVersion, rt.SpeakPacingMs)
	}

	// Seat s3 (index 2) finishes thinking FIRST (+5s), s1 (index 0) finishes SECOND (+10s), s2 (index 1) finishes THIRD (+15s); s4 stays silent!
	advance(5 * time.Second)
	trMu.Lock()
	transcripts[rt.Seats[2].ConversationID] = []AgyChatItem{
		{Seq: 1, Role: "user", Content: "[" + rt.Seats[2].LastReqID + "] 议题", Status: "done"},
		{Seq: 2, Role: "assistant", Content: "[DONE " + rt.Seats[2].LastReqID + "]\nSECRET_S3_SPOILER_TEXT", Status: "done"},
	}
	trMu.Unlock()
	rtMgr.collectTranscriptReplies(map[string]bool{rt.RoundtableID: true})

	advance(5 * time.Second)
	rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "SECRET_S1_SPOILER_TEXT", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)

	advance(5 * time.Second)
	rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "SECRET_S2_SPOILER_TEXT", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)

	// Immediately inspect state DURING pacing window:
	// 1. Only s3 is speaking (single-mic invariant!), s1 is queued_to_speak (#1), s2 is queued_to_speak (#2), s4 is thinking.
	// 2. Client clone & JSON MUST NOT leak BufferedThought (zero spoiler!).
	// 3. s3's BaselineItems MUST NOT have advanced to 2 yet (only advances on commitActiveSpeakerLocked!).
	// 4. Duplicate OnPeerReply / collectTranscriptReplies during pacing window MUST be idempotent (no double-speak!).
	rtMgr.mu.Lock()
	live := rtMgr.items[rt.RoundtableID]
	if live.ActiveSpeakerSeatID != "s3" {
		rtMgr.mu.Unlock()
		t.Fatalf("expected FCFS active speaker s3, got %q", live.ActiveSpeakerSeatID)
	}
	if len(live.SpeakQueue) != 2 || live.SpeakQueue[0] != "s1" || live.SpeakQueue[1] != "s2" {
		rtMgr.mu.Unlock()
		t.Fatalf("expected FCFS speak_queue [s1 s2], got %v", live.SpeakQueue)
	}
	if live.Seats[2].State != roundtableSeatSpeaking || live.Seats[0].State != roundtableSeatQueuedToSpeak || live.Seats[0].QueuePosition != 1 ||
		live.Seats[1].State != roundtableSeatQueuedToSpeak || live.Seats[1].QueuePosition != 2 {
		rtMgr.mu.Unlock()
		t.Fatalf("unexpected seat states during pacing: %+v", live.Seats)
	}
	if live.Seats[2].BaselineItems != 0 {
		rtMgr.mu.Unlock()
		t.Fatalf("BaselineItems MUST NOT advance before commitActiveSpeakerLocked! got %d", live.Seats[2].BaselineItems)
	}
	clientSnap := cloneRoundtable(live)
	rtMgr.mu.Unlock()

	for _, s := range clientSnap.Seats {
		if s.BufferedThought != nil {
			t.Fatalf("ANTI-SPOILER VIOLATION: cloneRoundtable exposed BufferedThought on %s", s.SeatID)
		}
	}
	rawJSON, _ := json.Marshal(clientSnap)
	if strings.Contains(string(rawJSON), "SECRET_S1_SPOILER_TEXT") || strings.Contains(string(rawJSON), "SECRET_S2_SPOILER_TEXT") || strings.Contains(string(rawJSON), "SECRET_S3_SPOILER_TEXT") {
		t.Fatalf("ANTI-SPOILER VIOLATION: JSON leaked unspoken thought: %s", string(rawJSON))
	}

	// Trigger duplicate reply + round deadline timeout WHILE s3 is speaking and s1/s2 are queued_to_speak!
	// Deadline timeout MUST ONLY kill thinking seat s4, NEVER s3/s1/s2!
	rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "DUPLICATE_S1_SHOULD_IGNORE", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
	rtMgr.collectTranscriptReplies(map[string]bool{rt.RoundtableID: true})
	advance(200 * time.Second) // Past 180s RoundDeadlineMs!
	rtMgr.mu.Lock()
	te := rtMgr.evaluateTimeoutsLocked(rtMgr.items[rt.RoundtableID])
	if len(te.timedOutSeats) != 1 || te.timedOutSeats[0].SeatID != "s4" {
		rtMgr.mu.Unlock()
		t.Fatalf("round deadline MUST ONLY time out thinking seat s4, got %+v", te.timedOutSeats)
	}
	rtMgr.mu.Unlock()

	// Wait for all 3 paced speakers to finish committing in strict FCFS order!
	dl := time.Now().Add(3 * time.Second)
	var doneSnap *CollabRoundtable
	for time.Now().Before(dl) {
		cur, _ := rtMgr.Get(rt.RoundtableID)
		if cur != nil && cur.ActiveSpeakerSeatID == "" && len(cur.SpeakQueue) == 0 &&
			cur.Seats[0].State == roundtableSeatReplied && cur.Seats[1].State == roundtableSeatReplied && cur.Seats[2].State == roundtableSeatReplied {
			doneSnap = cur
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if doneSnap == nil {
		cur, _ := rtMgr.Get(rt.RoundtableID)
		t.Fatalf("timed out waiting for FCFS speak queue drain: %+v", cur)
	}

	// Verify exact FCFS speak_order: s3=#1, s1=#2, s2=#3, zero duplicates, s4=timed_out!
	var opinions []RoundtableMessage
	for _, msg := range doneSnap.Messages {
		if msg.Kind == "opinion" {
			opinions = append(opinions, msg)
		}
	}
	if len(opinions) != 3 {
		t.Fatalf("expected exactly 3 opinions (no duplicates!), got %d: %+v", len(opinions), opinions)
	}
	if opinions[0].SeatID != "s3" || opinions[0].SpeakOrder != 1 ||
		opinions[1].SeatID != "s1" || opinions[1].SpeakOrder != 2 ||
		opinions[2].SeatID != "s2" || opinions[2].SpeakOrder != 3 {
		t.Fatalf("expected FCFS order s3(#1)->s1(#2)->s2(#3), got %+v", opinions)
	}
	if doneSnap.Seats[3].State != roundtableSeatTimedOut {
		t.Fatalf("expected s4 timed_out, got %q", doneSnap.Seats[3].State)
	}
	// Verify BaselineItems advanced AFTER commit!
	rtMgr.mu.Lock()
	s3Base := rtMgr.items[rt.RoundtableID].Seats[2].BaselineItems
	rtMgr.mu.Unlock()
	if s3Base != 2 {
		t.Fatalf("expected s3 BaselineItems advanced to 2 after commit, got %d", s3Base)
	}

	// Verify WS roundtable_updated explicitly emitted empty active_speaker_seat_id and speak_queue!
	sawExplicitClear := false
	for drain := true; drain; {
		select {
		case raw := <-evCh:
			s := string(raw)
			if strings.Contains(s, `"active_speaker_seat_id":""`) && strings.Contains(s, `"speak_queue":[]`) {
				sawExplicitClear = true
			}
		default:
			drain = false
		}
	}
	if !sawExplicitClear {
		t.Fatalf("expected WS roundtable_updated to explicitly emit active_speaker_seat_id:\"\" and speak_queue:[]")
	}
}

func TestRoundtableV3FlushOnConvergeTTLAndLoadLockedRestartRecovery(t *testing.T) {
	// Part 1: Converge flushes speaking + queued_to_speak buffered thoughts before CONVERGING!
	t.Run("ConvergeFlushesBufferedThoughts", func(t *testing.T) {
		rtMgr, _, _, _ := newTestRoundtableHarness(t)
		rtMgr.defaultSpeakPacingMs = 2000 // Long pacing so seats stay buffered!
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			return roundtableDeliverResult{Delivered: true}
		}
		rtMgr.summarizeFn = func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
			return buildRuleFallbackSummaryCard(rt), nil
		}
		rt, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:        "Converge 刷落缓冲测试",
			Selectors:    []string{"@架构师", "@小二", "@小喽喽"},
			MaxRounds:    1,
			AutoAdvance:  boolPtr(false),
			AutoConverge: boolPtr(false),
		})
		rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "席1已完成观点", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
		rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "席2排队中观点", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)

		convRT, st, code, _ := rtMgr.Converge(context.Background(), rt.RoundtableID)
		if st != http.StatusOK || code != "" || convRT.Status != roundtableStatusDone {
			t.Fatalf("Converge failed: st=%d code=%s", st, code)
		}
		opinionCount := 0
		for _, m := range convRT.Messages {
			if m.Kind == "opinion" {
				opinionCount++
			}
		}
		if opinionCount != 2 {
			t.Fatalf("Converge MUST flush both speaking & queued_to_speak thoughts (expected 2 opinions, got %d)", opinionCount)
		}
		if convRT.ActiveSpeakerSeatID != "" || len(convRT.SpeakQueue) != 0 {
			t.Fatalf("expected clean speak queue after Converge, got active=%q queue=%v", convRT.ActiveSpeakerSeatID, convRT.SpeakQueue)
		}
	})

	// Part 2: Total TTL expiry flushes buffered thoughts first and leaves 0 seats in speaking/queued_to_speak!
	t.Run("TTLExpiryFlushesBufferedAndClearsSpeaking", func(t *testing.T) {
		rtMgr, _, _, advance := newTestRoundtableHarness(t)
		rtMgr.defaultSpeakPacingMs = 2000
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			return roundtableDeliverResult{Delivered: true}
		}
		rt, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:        "TTL 刷落缓冲测试",
			Selectors:    []string{"@架构师", "@小二"},
			MaxRounds:    1,
			AutoAdvance:  boolPtr(false),
			AutoConverge: boolPtr(false),
		})
		rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "TTL 前已想完的观点", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
		advance(roundtableTotalTTL + time.Second)
		got, _ := rtMgr.Get(rt.RoundtableID)
		if got.Status != roundtableStatusTimedOut {
			t.Fatalf("expected TIMED_OUT, got %q", got.Status)
		}
		if got.Seats[0].State != roundtableSeatReplied || got.Seats[1].State != roundtableSeatTimedOut {
			t.Fatalf("expected s1 flushed->replied and s2 timed_out, got %+v", got.Seats)
		}
		if got.ActiveSpeakerSeatID != "" || len(got.SpeakQueue) != 0 {
			t.Fatalf("TIMED_OUT must never leave active speaker or speak queue")
		}
	})

	// Part 3: Process restart (loadLocked) rolls back active speaker to front of SpeakQueue & resumes!
	t.Run("LoadLockedRestartRecoveryRollsBackActiveSpeakerToHead", func(t *testing.T) {
		dir := t.TempDir()
		rtMgr := newRoundtableManager(dir, nil, nil)
		rtMgr.defaultSpeakPacingMs = 2000 // Hold s2 in speaking and s1 in queued_to_speak
		rtMgr.isAliveFn = func(pid uint32) bool { return true }
		rtMgr.listTabsFn = func() []AgyTabSummary {
			return []AgyTabSummary{
				{WTPID: 1001, ConversationID: "11111111-1111-1111-1111-111111111111", Alias: "架构师", Provider: "agy"},
				{WTPID: 1002, ConversationID: "22222222-2222-2222-2222-222222222222", Alias: "小二", Provider: "agy"},
			}
		}
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			return roundtableDeliverResult{Delivered: true}
		}
		rt, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:        "重启恢复发言队列不丢字",
			Selectors:    []string{"@架构师", "@小二"},
			MaxRounds:    1,
			AutoAdvance:  boolPtr(false),
			AutoConverge: boolPtr(false),
		})
		// s2 finishes first -> speaking; s1 finishes second -> queued_to_speak.
		rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "重启前正在发言的席2内容", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)
		rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "重启前排队的席1内容", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
		// Shorten SpeakPacingMs on persisted copy so reload finishes quickly, then simulate crash (Close).
		rtMgr.mu.Lock()
		rtMgr.items[rt.RoundtableID].SpeakPacingMs = 40
		rtMgr.mu.Unlock()
		rtMgr.persistOne(rt.RoundtableID, false)
		rtMgr.Close()

		// Reload from split storage -> s2 MUST roll back to front of SpeakQueue and speak #1 before s1 (#2)!
		reloaded := newRoundtableManager(dir, nil, nil)
		defer reloaded.Close()

		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			cur, ok := reloaded.Get(rt.RoundtableID)
			if ok && cur.Seats[0].State == roundtableSeatReplied && cur.Seats[1].State == roundtableSeatReplied {
				var ops []RoundtableMessage
				for _, m := range cur.Messages {
					if m.Kind == "opinion" {
						ops = append(ops, m)
					}
				}
				if len(ops) != 2 || ops[0].SeatID != "s2" || ops[0].SpeakOrder != 1 || ops[1].SeatID != "s1" || ops[1].SpeakOrder != 2 {
					t.Fatalf("expected recovered FCFS order s2(#1)->s1(#2), got %+v", ops)
				}
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		cur, _ := reloaded.Get(rt.RoundtableID)
		t.Fatalf("timed out waiting for loadLocked restart recovery to finish speaking: %+v", cur)
	})
}

func TestRoundtableV3ThreeRoundWerewolfAgendaPreparingVoteAndTally(t *testing.T) {
	t.Run("Full3RoundVoteTallyAndR4FollowupWithEqualBudget", func(t *testing.T) {
		rtMgr, _, _, _ := newTestRoundtableHarness(t)
		var promptMu sync.Mutex
		r4Prompts := map[string]string{}
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			if strings.Contains(reqID, "-R4-") {
				promptMu.Lock()
				r4Prompts[seat.SeatID] = prompt
				promptMu.Unlock()
			}
			return roundtableDeliverResult{Delivered: true}
		}
		rtMgr.extractVoteProposalsFn = func(ctx context.Context, rt *CollabRoundtable) []RoundtableVoteProposal {
			return []RoundtableVoteProposal{
				{ProposalID: "P1", Title: "采用拆分持久化架构", Summary: "roundtables_index.json + 单场文件"},
				{ProposalID: "P2", Title: "强制开启全局压缩", Summary: "所有历史记录 gzip"},
				{ProposalID: "P3", Title: "删除旧接口兼容层", Summary: "不再兼容 max_rounds=2"},
			}
		}

		// Create with default max_rounds -> MUST default to 3!
		rt, st, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:     "圆桌 3.0 固定三轮议程与计票验证",
			Selectors: []string{"@架构师", "@小二", "@小喽喽"},
		})
		if st != http.StatusCreated || rt.MaxRounds != 3 || rt.RoundPhase != roundtablePhaseInitialOpinions {
			t.Fatalf("expected default 3 rounds initial_opinions, got st=%d max=%d phase=%q", st, rt.MaxRounds, rt.RoundPhase)
		}

		// Round 1: s1 sends a huge 12KB message; s2 and s3 send concise messages.
		bigS1 := "S1核心观点：" + strings.Repeat("长篇分析背景细节", 900)
		rtMgr.OnPeerReply(rt.Seats[0].LastReqID, bigS1, rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
		rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "S2独特观点：必须保留兼容层", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)
		rtMgr.OnPeerReply(rt.Seats[2].LastReqID, "S3独特观点：拆分持久化防写放大", rt.Seats[2].WTPID, rt.Seats[2].ConversationID, true)

		// Verify auto-advance to Round 2 (cross_debate) and equal per-seat budget doesn't starve s2/s3!
		gotR2, _ := rtMgr.Get(rt.RoundtableID)
		if gotR2.CurrentRound != 2 || gotR2.RoundPhase != roundtablePhaseCrossDebate {
			t.Fatalf("expected auto-advance to R2 cross_debate, got round=%d phase=%q", gotR2.CurrentRound, gotR2.RoundPhase)
		}
		ctxForS1 := buildPrevRoundSummaryContextForSeat(gotR2, 1, "")
		if !strings.Contains(ctxForS1, "S2独特观点") || !strings.Contains(ctxForS1, "S3独特观点") {
			t.Fatalf("equal per-seat budget violated: big s1 reply starved s2/s3: %s", ctxForS1)
		}

		// Round 2: Werewolf stances + final_thought!
		rtMgr.OnPeerReply(gotR2.Seats[0].LastReqID, "【逐一表态】\n- 支持 @小喽喽：拆分持久化收益极高\n- 反驳 @小二：gzip 会增加调试复杂度\n【我的最终想法】优先拆分持久化，暂不做 gzip", gotR2.Seats[0].WTPID, gotR2.Seats[0].ConversationID, true)
		rtMgr.OnPeerReply(gotR2.Seats[1].LastReqID, "【逐一表态】\n- 支持 @架构师：同意拆分持久化\n- 保留 @小喽喽：压缩可二期再议\n【我的最终想法】先拆分存储并保留兼容层", gotR2.Seats[1].WTPID, gotR2.Seats[1].ConversationID, true)
		rtMgr.OnPeerReply(gotR2.Seats[2].LastReqID, "【逐一表态】\n- 支持 @架构师：拆分最关键\n- 反驳 @小二：必须删冗余旧逻辑\n【我的最终想法】先上拆分持久化", gotR2.Seats[2].WTPID, gotR2.Seats[2].ConversationID, true)

		// Wait for async preparing_vote -> R3 formal_vote!
		dl := time.Now().Add(3 * time.Second)
		var gotR3 *CollabRoundtable
		for time.Now().Before(dl) {
			cur, _ := rtMgr.Get(rt.RoundtableID)
			if cur != nil && cur.CurrentRound == 3 && cur.RoundPhase == roundtablePhaseFormalVote {
				gotR3 = cur
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if gotR3 == nil || len(gotR3.VoteProposals) != 3 {
			t.Fatalf("expected auto-advance to R3 formal_vote with 3 proposals, got %+v", gotR3)
		}

		// Verify R2 stances + final_thought/final_view extracted!
		r2StanceMsgs := 0
		for _, m := range gotR3.Messages {
			if m.Round == 2 && m.Kind == "rebuttal" && len(m.Stances) >= 2 && m.FinalThought != "" && m.FinalView == m.FinalThought {
				r2StanceMsgs++
			}
		}
		if r2StanceMsgs != 3 {
			t.Fatalf("expected 3 R2 messages with stances + final_thought/final_view, got %d", r2StanceMsgs)
		}

		// Round 3 formal votes:
		// P1: 3 approve -> agreed (unanimous)
		// P2: 1 approve, 1 reject, 1 reserve -> disputed (has_rejection)
		// P3: 0 approve, 2 reject, 1 reserve -> rejected (majority_rejected)
		rtMgr.OnPeerReply(gotR3.Seats[0].LastReqID, "P1: 赞成 | 理由：彻底消除写放大\nP2: 反对 | 理由：运维排查不直观\nP3: 反对 | 理由：必须兼容旧端", gotR3.Seats[0].WTPID, gotR3.Seats[0].ConversationID, true)
		rtMgr.OnPeerReply(gotR3.Seats[1].LastReqID, "P1: 赞成 | 理由：性能收益大\nP2: 保留 | 理由：视磁盘情况定\nP3: 反对 | 理由：不能破坏灰度升级", gotR3.Seats[1].WTPID, gotR3.Seats[1].ConversationID, true)
		rtMgr.OnPeerReply(gotR3.Seats[2].LastReqID, "P1: 赞成 | 理由：完全赞同\nP2: 赞成 | 理由：省空间\nP3: 保留 | 理由：可下个大版本删", gotR3.Seats[2].WTPID, gotR3.Seats[2].ConversationID, true)

		// Wait for automatic Converge -> DONE with deterministic vote_tally!
		dlDone := time.Now().Add(3 * time.Second)
		var doneRT *CollabRoundtable
		for time.Now().Before(dlDone) {
			cur, _ := rtMgr.Get(rt.RoundtableID)
			if cur != nil && cur.Status == roundtableStatusDone && cur.SummaryCard != nil {
				doneRT = cur
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if doneRT == nil {
			t.Fatalf("expected R3 auto-converge to DONE")
		}
		sc := doneRT.SummaryCard
		if sc.GeneratedBy != "vote_tally" || len(sc.VoteTally) != 3 ||
			len(sc.AgreedItems) != 1 || sc.AgreedItems[0].ProposalID != "P1" || sc.AgreedItems[0].OutcomeReason != "unanimous" ||
			len(sc.DisputedItems) != 1 || sc.DisputedItems[0].ProposalID != "P2" || sc.DisputedItems[0].OutcomeReason != "has_rejection" ||
			len(sc.RejectedItems) != 1 || sc.RejectedItems[0].ProposalID != "P3" || sc.RejectedItems[0].OutcomeReason != "majority_rejected" {
			t.Fatalf("unexpected deterministic vote tally summary card: %+v", sc)
		}

		// Round 4 Interject MUST carry R3 vote context!
		r4RT, _, trigRound, ijSt, ijCode, _ := rtMgr.Interject(context.Background(), doneRT.RoundtableID, interjectRoundtableRequest{
			Content:      "关于 P2 是否需要压缩，请结合投票结果再补充成本评估",
			TargetSeats:  []string{"@架构师"},
			TriggerRound: boolPtr(true),
		})
		if ijSt != http.StatusOK || ijCode != "" || trigRound != 4 || r4RT.RoundPhase != roundtablePhaseFollowup {
			t.Fatalf("R4 interject failed: st=%d code=%s round=%d", ijSt, ijCode, trigRound)
		}
		dlR4 := time.Now().Add(2 * time.Second)
		for time.Now().Before(dlR4) {
			promptMu.Lock()
			p := r4Prompts["s1"]
			promptMu.Unlock()
			if p != "" {
				if !strings.Contains(p, "P1:赞成") || !strings.Contains(p, "P2:") {
					t.Fatalf("R4 followup prompt MUST include R3 vote context, got: %s", p)
				}
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for R4 prompt delivery")
	})

	t.Run("PreparingVoteSingleFlightAndStopAntiZombie", func(t *testing.T) {
		rtMgr, _, _, _ := newTestRoundtableHarness(t)
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			return roundtableDeliverResult{Delivered: true}
		}
		extractEntered := make(chan struct{}, 1)
		releaseExtract := make(chan struct{})
		rtMgr.extractVoteProposalsFn = func(ctx context.Context, rt *CollabRoundtable) []RoundtableVoteProposal {
			select {
			case extractEntered <- struct{}{}:
			default:
			}
			select {
			case <-ctx.Done():
			case <-releaseExtract:
			}
			return []RoundtableVoteProposal{
				{ProposalID: "P1", Title: "迟到提案1"},
				{ProposalID: "P2", Title: "迟到提案2"},
			}
		}

		rt, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:        "preparing_vote 单飞与 Stop 防诈尸测试",
			Selectors:    []string{"@架构师", "@小二"},
			MaxRounds:    3,
			AutoAdvance:  boolPtr(true),
			AutoConverge: boolPtr(false),
		})
		// Finish R1 -> R2
		rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "R1-s1", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
		rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "R1-s2", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)
		gotR2, _ := rtMgr.Get(rt.RoundtableID)
		// Finish R2 -> enters preparing_vote and blocks inside extractVoteProposalsFn!
		rtMgr.OnPeerReply(gotR2.Seats[0].LastReqID, "R2-s1", gotR2.Seats[0].WTPID, gotR2.Seats[0].ConversationID, true)
		rtMgr.OnPeerReply(gotR2.Seats[1].LastReqID, "R2-s2", gotR2.Seats[1].WTPID, gotR2.Seats[1].ConversationID, true)

		select {
		case <-extractEntered:
		case <-time.After(2 * time.Second):
			t.Fatalf("did not enter extractVoteProposalsFn")
		}

		// Concurrent NextRound / Interject(trigger=true) / RetrySeat MUST reject with 409 proposal_preparing!
		if _, st, code, _ := rtMgr.NextRound(context.Background(), rt.RoundtableID); st != http.StatusConflict || code != "proposal_preparing" {
			t.Fatalf("expected 409 proposal_preparing on NextRound, got %d %s", st, code)
		}
		if _, _, _, st, code, _ := rtMgr.Interject(context.Background(), rt.RoundtableID, interjectRoundtableRequest{
			Content: "并发插话", TriggerRound: boolPtr(true),
		}); st != http.StatusConflict || code != "proposal_preparing" {
			t.Fatalf("expected 409 proposal_preparing on Interject, got %d %s", st, code)
		}
		if _, _, _, st, code, _ := rtMgr.RetrySeat(context.Background(), rt.RoundtableID, "s1"); st != http.StatusConflict || code != "proposal_preparing" {
			t.Fatalf("expected 409 proposal_preparing on RetrySeat, got %d %s", st, code)
		}

		// Stop() during preparing_vote MUST cancel extraction and prevent late zombie transition to R3!
		if _, _, _, stopSt, _, _ := rtMgr.Stop(rt.RoundtableID, false); stopSt != http.StatusOK {
			t.Fatalf("Stop during preparing_vote failed: %d", stopSt)
		}
		close(releaseExtract)
		time.Sleep(60 * time.Millisecond)

		afterStop, _ := rtMgr.Get(rt.RoundtableID)
		if afterStop.Status != roundtableStatusStopped || afterStop.CurrentRound != 2 {
			t.Fatalf("ZOMBIE VIOLATION: stopped roundtable mutated after late extraction return: status=%q round=%d",
				afterStop.Status, afterStop.CurrentRound)
		}
	})

	t.Run("TwoSeatInsufficientVotesAndZeroValidVotesFallback", func(t *testing.T) {
		// 1. 2-seat game: 1 approve + 1 reserve -> disputed (insufficient_votes), NOT agreed!
		rt2 := &CollabRoundtable{
			RoundtableID: "rt_2seat",
			Topic:        "2席局测试",
			Seats: []RoundtableSeat{
				{SeatID: "s1", Alias: "架构师", ColorSlot: "indigo", State: roundtableSeatReplied},
				{SeatID: "s2", Alias: "小二", ColorSlot: "sky", State: roundtableSeatReplied},
			},
			VoteProposals: []RoundtableVoteProposal{{ProposalID: "P1", Title: "方案A"}},
			Messages: []RoundtableMessage{
				{Round: 3, SeatID: "s1", Alias: "架构师", Kind: "vote", Votes: []RoundtableVote{{ProposalID: "P1", Choice: "approve", Reason: "赞成"}}},
				{Round: 3, SeatID: "s2", Alias: "小二", Kind: "vote", Votes: []RoundtableVote{{ProposalID: "P1", Choice: "reserve", Reason: "再看看"}}},
			},
		}
		card, valid := buildVoteSummaryCard(rt2)
		if valid != 2 || card == nil || len(card.AgreedItems) != 0 || len(card.DisputedItems) != 1 ||
			card.DisputedItems[0].OutcomeReason != "insufficient_votes" {
			t.Fatalf("expected 2-seat 1A+1R to be disputed(insufficient_votes), got valid=%d card=%+v", valid, card)
		}

		// 2. 0 valid votes in R3 -> Converge falls back cleanly to LLM / rule_fallback (NEVER empty card!).
		rtMgr, _, _, _ := newTestRoundtableHarness(t)
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			return roundtableDeliverResult{Delivered: true}
		}
		rtMgr.summarizeFn = func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
			return nil, fmt.Errorf("llm offline")
		}
		rt0, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic:        "0 有效票降级测试",
			Selectors:    []string{"@架构师", "@小二"},
			MaxRounds:    3,
			AutoAdvance:  boolPtr(false),
			AutoConverge: boolPtr(false),
		})
		rtMgr.mu.Lock()
		cur0 := rtMgr.items[rt0.RoundtableID]
		cur0.CurrentRound = 3
		cur0.RoundPhase = roundtablePhaseFormalVote
		cur0.VoteProposals = []RoundtableVoteProposal{{ProposalID: "P1", Title: "提案1"}}
		cur0.Messages = append(cur0.Messages, RoundtableMessage{
			MsgID: "m_002", Round: 3, SeatID: "s1", Alias: "架构师", Kind: "vote",
			Content: "这是一段没有结构化选票的自由文本评论", Votes: nil,
		})
		cur0.Seats[0].State = roundtableSeatReplied
		cur0.Seats[1].State = roundtableSeatReplied
		rtMgr.mu.Unlock()

		convRT, st, _, _ := rtMgr.Converge(context.Background(), rt0.RoundtableID)
		if st != http.StatusOK || convRT.SummaryCard == nil || convRT.SummaryCard.GeneratedBy != "rule_fallback" || len(convRT.SummaryCard.Consensus) == 0 {
			t.Fatalf("expected 0-vote R3 to degrade to rule_fallback non-empty card, got st=%d card=%+v", st, convRT.SummaryCard)
		}
	})
}

func TestRoundtableV3FiveExitProjectionZeroNoiseAndBacktrack(t *testing.T) {
	rtMgr, _, _, _ := newTestRoundtableHarness(t)
	rtMgr.mu.Lock()
	rtMgr.items["rt_ab12cd34"] = &CollabRoundtable{
		RoundtableID: "rt_ab12cd34",
		Topic:        "手机端字体档位设计",
		CurrentRound: 2,
		MaxRounds:    3,
		RoundPhase:   roundtablePhaseCrossDebate,
	}
	rtMgr.mu.Unlock()

	rawPrompt := "[RT-AB12CD34-R2-S1] 【iFlyTerm 多模型圆桌 · 第 2/3 轮 · 互评表态】\n" +
		"【只读评审约束】严禁修改源码\n" +
		"【议题】手机端字体档位设计\n" +
		"请逐一表态。\n" +
		"回复首行请携带 [DONE RT-AB12CD34-R2-S1] 以便圆桌自动归集。\n" +
		"[iFlyTerm 别名映射: @架构师=#1111]"
	rawReplyNoTag := "支持 @UI 的三档字号设计，建议增加 1.3x 缩放校验。\n```txt\n示例协议头 [DONE RT-AB12CD34-R2-S1] 保留在代码块内\n```"
	rawNormalTech := "我们在日志里看到 RT-9999-R1-S1 和 RTFF-DEMO 只是排查文档里的普通字符串，不是圆桌。"

	// Build full transcript with 15 tool items between roundtable user prompt and assistant reply (testing 20-item left backtrack across pagination!).
	allItems := make([]AgyChatItem, 0, 22)
	allItems = append(allItems, AgyChatItem{Seq: 1, ID: "u0", Role: "user", Content: rawNormalTech, Status: "done"})
	allItems = append(allItems, AgyChatItem{Seq: 2, ID: "a0", Role: "assistant", Content: "收到，普通技术讨论含 RT-9999-R1-S1 原样保留。", Status: "done"})
	allItems = append(allItems, AgyChatItem{Seq: 3, ID: "u_rt", Role: "user", Content: rawPrompt, Status: "done"})
	for k := 0; k < 15; k++ {
		allItems = append(allItems, AgyChatItem{Seq: 4 + k, ID: fmt.Sprintf("t_%d", k), Role: "tool", Tools: []AgyChatTool{{Name: "read_file", Status: "done"}}, Status: "done"})
	}
	allItems = append(allItems, AgyChatItem{Seq: 19, ID: "a_rt", Role: "assistant", Content: rawReplyNoTag, Status: "done"})

	// Save original content snapshot to verify ZERO mutation of transcriptCache!
	origPrompt := allItems[2].Content
	origReply := allItems[len(allItems)-1].Content

	// Simulate tail window containing ONLY the last 3 items (so u_rt is OUTSIDE windowItems, requiring left-backtrack up to 20 items!).
	tailWindow, _ := sliceChatItems(allItems, 0, 3)
	projectedTail := projectRoundtableChatItems(allItems, tailWindow, rtMgr)
	lastItem := projectedTail[len(projectedTail)-1]
	if lastItem.RoundtableMeta == nil || !lastItem.RoundtableMeta.CollapsedByDefault ||
		lastItem.RoundtableMeta.RoundtableID != "rt_ab12cd34" || lastItem.RoundtableMeta.Kind != "reply" ||
		lastItem.RoundtableMeta.Topic != "手机端字体档位设计" || lastItem.RoundtableMeta.Round != 2 {
		t.Fatalf("pagination/tail left-backtrack failed to identify roundtable reply: %+v", lastItem.RoundtableMeta)
	}
	// Code block inside roundtable reply MUST be preserved!
	if !strings.Contains(lastItem.Content, "保留在代码块内") {
		t.Fatalf("fenced code block inside roundtable reply was mangled: %q", lastItem.Content)
	}

	// Full window projection: normal tech items MUST NOT be tagged or stripped; roundtable user prompt MUST be tagged & stripped!
	projectedAll := projectRoundtableChatItems(allItems, allItems, rtMgr)
	if projectedAll[0].RoundtableMeta != nil || projectedAll[0].Content != rawNormalTech {
		t.Fatalf("normal tech user message was falsely altered: meta=%+v content=%q", projectedAll[0].RoundtableMeta, projectedAll[0].Content)
	}
	if projectedAll[1].RoundtableMeta != nil || !strings.Contains(projectedAll[1].Content, "RT-9999-R1-S1") {
		t.Fatalf("normal tech assistant message was falsely altered: meta=%+v content=%q", projectedAll[1].RoundtableMeta, projectedAll[1].Content)
	}
	if projectedAll[2].RoundtableMeta == nil || projectedAll[2].RoundtableMeta.Kind != "prompt" ||
		strings.Contains(projectedAll[2].Content, "RT-AB12CD34") || strings.Contains(projectedAll[2].Content, "别名映射") {
		t.Fatalf("roundtable prompt projection leaked machine tags: meta=%+v content=%q", projectedAll[2].RoundtableMeta, projectedAll[2].Content)
	}

	// Transcript cache original MUST remain 100% untouched!
	if allItems[2].Content != origPrompt || allItems[2].RoundtableMeta != nil || allItems[len(allItems)-1].Content != origReply || allItems[len(allItems)-1].RoundtableMeta != nil {
		t.Fatalf("CACHE POLLUTION VIOLATION: projectRoundtableChatItems mutated allItems in place!")
	}

	// Exit 4: deriveTitleAndPreview MUST hide RT-/RTFF on roundtable items & preserve normal tech items!
	rtTitle, rtPreview := deriveTitleAndPreview("conv-rt-1", []AgyChatItem{
		{Seq: 1, Role: "user", Content: rawPrompt},
		{Seq: 2, Role: "assistant", Content: "[DONE RT-AB12CD34-R2-S1]\n赞同三档字号设计"},
	})
	if !strings.Contains(rtTitle, "圆桌会议 · 手机端字体档位设计") || strings.Contains(rtTitle, "RT-") ||
		strings.Contains(rtPreview, "RT-") || !strings.Contains(rtPreview, "圆桌会议") {
		t.Fatalf("deriveTitleAndPreview leaked RT- or lost readable label: title=%q preview=%q", rtTitle, rtPreview)
	}
	normTitle, normPreview := deriveTitleAndPreview("conv-norm-1", allItems[:2])
	if !strings.Contains(normTitle, "RT-9999") || !strings.Contains(normPreview, "RT-9999") {
		t.Fatalf("deriveTitleAndPreview falsely stripped normal technical text: title=%q preview=%q", normTitle, normPreview)
	}

	// Exit 5: Search matchTranscriptItems + buildRedactedSnippet strips RT- on roundtable items ONLY!
	rtSearchItems := []AgyChatItem{
		{Seq: 1, Role: "user", Content: rawPrompt},
		{Seq: 2, Role: "assistant", Content: "[DONE RT-AB12CD34-R2-S1]\n[RTFF-XYZ99] 赞同三档字号设计方案"},
	}
	mRT, okRT := matchTranscriptItems(rtSearchItems, []string{"三档字号"})
	if !okRT {
		t.Fatalf("expected search hit in roundtable reply")
	}
	snipRT := buildRedactedSnippet(mRT.rawText, []string{"三档字号"})
	if strings.Contains(snipRT, "RT-AB12CD34") || strings.Contains(snipRT, "RTFF-XYZ99") {
		t.Fatalf("search snippet leaked RT-/RTFF machine tags: %q", snipRT)
	}
	mNorm, okNorm := matchTranscriptItems(allItems[:2], []string{"rt-9999-r1-s1"})
	if !okNorm || !strings.Contains(buildRedactedSnippet(mNorm.rawText, []string{"rt-9999-r1-s1"}), "RT-9999-R1-S1") {
		t.Fatalf("search falsely stripped normal technical discussion mentioning RT-")
	}
}

func TestRoundtableV3SplitPersistenceMigrationActiveEvictionAndListProjection(t *testing.T) {
	// 1. Path traversal guard
	for _, badID := range []string{"../evil", "rt_../x", "rt_a/b", `rt_a\b`, "evil", ""} {
		if isValidRoundtableID(badID) {
			t.Fatalf("expected isValidRoundtableID(%q)=false", badID)
		}
	}

	// 2. Smooth migration from legacy roundtables.json -> roundtables_index.json + roundtables/<id>.json
	migDir := t.TempDir()
	nowMs := time.Now().UnixMilli()
	legacyPayload := map[string]any{
		"roundtables": []*CollabRoundtable{
			{
				RoundtableID: "rt_legacy01",
				Topic:        "旧版单文件迁移测试",
				Status:       roundtableStatusDone,
				CurrentRound: 2,
				MaxRounds:    2,
				UpdatedAtMs:  nowMs - 1000,
				Seats:        []RoundtableSeat{{SeatID: "s1", Alias: "架构师", State: roundtableSeatReplied}},
				Messages: []RoundtableMessage{
					{MsgID: "m_001", Round: 1, Kind: "opinion", SeatID: "s1", Alias: "架构师", Content: "[DONE RT-LEGACY01-R1-S1]\n旧回复正文"},
				},
			},
		},
	}
	rawLeg, _ := json.Marshal(legacyPayload)
	if err := os.WriteFile(filepath.Join(migDir, "roundtables.json"), rawLeg, 0o600); err != nil {
		t.Fatal(err)
	}

	migrated := newRoundtableManager(migDir, nil, nil)
	defer migrated.Close()

	if _, err := os.Stat(filepath.Join(migDir, "roundtables_index.json")); err != nil {
		t.Fatalf("expected roundtables_index.json created on migration: %v", err)
	}
	if _, err := os.Stat(filepath.Join(migDir, "roundtables", "rt_legacy01.json")); err != nil {
		t.Fatalf("expected per-roundtable detail file created on migration: %v", err)
	}
	if _, err := os.Stat(filepath.Join(migDir, "roundtables.json.migrated")); err != nil {
		t.Fatalf("expected legacy roundtables.json renamed to .migrated: %v", err)
	}
	gotLeg, ok := migrated.Get("rt_legacy01")
	if !ok || strings.Contains(gotLeg.Messages[0].Content, "RT-LEGACY01") {
		t.Fatalf("expected migrated message cleaned of RT- tag: %+v", gotLeg)
	}

	// 3. 100-item capacity NEVER evicts active roundtables + cleans evicted detail files!
	evictDir := t.TempDir()
	rtMgr := newRoundtableManager(evictDir, nil, nil)
	defer rtMgr.Close()
	rtMgr.mu.Lock()
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("rt_act_%03d", i)
		rtMgr.items[id] = &CollabRoundtable{
			RoundtableID: id,
			Topic:        "活跃会议",
			Status:       roundtableStatusRunning,
			CurrentRound: 1,
			MaxRounds:    3,
			UpdatedAtMs:  int64(i), // Oldest timestamps on purpose -> MUST NOT be evicted!
			Seats:        []RoundtableSeat{{SeatID: "s1", Alias: "席1", State: roundtableSeatReplied}},
			Messages:     []RoundtableMessage{{MsgID: "m_001", Round: 1, Kind: "topic", Content: "活跃议题"}},
		}
	}
	for i := 1; i <= 100; i++ {
		id := fmt.Sprintf("rt_done_%03d", i)
		rtMgr.items[id] = &CollabRoundtable{
			RoundtableID: id,
			Topic:        fmt.Sprintf("历史会议 #%d", i),
			Status:       roundtableStatusDone,
			CurrentRound: 3,
			MaxRounds:    3,
			UpdatedAtMs:  int64(1000 + i),
			Seats:        []RoundtableSeat{{SeatID: "s1", Alias: "席1", State: roundtableSeatReplied}},
			Messages:     []RoundtableMessage{{MsgID: "m_001", Round: 1, Kind: "topic", Content: strings.Repeat("A", 12*1024)}}, // Verify 16KB retention!
		}
	}
	rtMgr.mu.Unlock()
	rtMgr.persist()

	rtMgr.mu.Lock()
	totalCount := len(rtMgr.items)
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("rt_act_%03d", i)
		if rtMgr.items[id] == nil {
			rtMgr.mu.Unlock()
			t.Fatalf("ACTIVE EVICTION VIOLATION: active roundtable %s was evicted!", id)
		}
	}
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("rt_done_%03d", i)
		if rtMgr.items[id] != nil {
			rtMgr.mu.Unlock()
			t.Fatalf("expected oldest terminal %s to be evicted", id)
		}
	}
	rtMgr.mu.Unlock()
	if totalCount != roundtableMaxPersisted {
		t.Fatalf("expected totalCount=%d, got %d", roundtableMaxPersisted, totalCount)
	}

	// Verify 16KB message preserved on sanitizeRoundtableContent!
	long15KB := strings.Repeat("甲", 5000) // 15000 UTF-8 bytes (< 16KB)
	if len(sanitizeRoundtableContent(long15KB)) != len(long15KB) {
		t.Fatalf("expected 15KB message preserved under 16KB limit, got %d bytes", len(sanitizeRoundtableContent(long15KB)))
	}

	// 4. GET /api/collab/roundtables omits `messages` by default & paginates cleanly; detail endpoint returns full `messages`!
	mux := http.NewServeMux()
	registerCollabRoundtableRoutes(mux, nil, rtMgr)

	listReq := httptest.NewRequest(http.MethodGet, "/api/collab/roundtables?status=all&offset=0&limit=10", nil)
	listRec := httptest.NewRecorder()
	mux.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list failed: %d %s", listRec.Code, listRec.Body.String())
	}
	if strings.Contains(listRec.Body.String(), `"messages":[`) {
		t.Fatalf("GET /api/collab/roundtables MUST omit messages by default!")
	}
	var listResp struct {
		OK           bool               `json:"ok"`
		Roundtables  []CollabRoundtable `json:"roundtables"`
		Total        int                `json:"total"`
		ActiveCount  int                `json:"active_count"`
		HistoryCount int                `json:"history_count"`
		HasMore      bool               `json:"has_more"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if !listResp.OK || len(listResp.Roundtables) != 10 || listResp.Total != 100 ||
		listResp.ActiveCount != 5 || listResp.HistoryCount != 95 || !listResp.HasMore {
		t.Fatalf("unexpected list pagination payload: total=%d active=%d history=%d hasMore=%v len=%d",
			listResp.Total, listResp.ActiveCount, listResp.HistoryCount, listResp.HasMore, len(listResp.Roundtables))
	}
	if listResp.Roundtables[0].MessageCount != 1 || listResp.Roundtables[0].LatestMessagePreview == "" {
		t.Fatalf("expected message_count=1 and latest_message_preview populated on list item: %+v", listResp.Roundtables[0])
	}

	// Detail endpoint returns full 12KB message!
	detReq := httptest.NewRequest(http.MethodGet, "/api/collab/roundtables/rt_done_100", nil)
	detRec := httptest.NewRecorder()
	mux.ServeHTTP(detRec, detReq)
	if detRec.Code != http.StatusOK {
		t.Fatalf("detail failed: %d", detRec.Code)
	}
	var detResp struct {
		OK         bool             `json:"ok"`
		Roundtable CollabRoundtable `json:"roundtable"`
	}
	if err := json.Unmarshal(detRec.Body.Bytes(), &detResp); err != nil {
		t.Fatal(err)
	}
	if len(detResp.Roundtable.Messages) != 1 || len(detResp.Roundtable.Messages[0].Content) != 12*1024 {
		t.Fatalf("expected detail endpoint to return full 12KB message, got len=%d", len(detResp.Roundtable.Messages))
	}
}

func TestRoundtableV3RedTeamHardeningRegressions(t *testing.T) {
	// P0-1: Concurrent Close() while prepareVoteAndAdvanceToR3 is starting async goroutine MUST NOT race/panic on bgWG!
	t.Run("P0_1_PreparingVoteConcurrentCloseNoWGRace", func(t *testing.T) {
		for iter := 0; iter < 5; iter++ {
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
			rtMgr.extractVoteProposalsFn = func(ctx context.Context, rt *CollabRoundtable) []RoundtableVoteProposal {
				time.Sleep(15 * time.Millisecond)
				return []RoundtableVoteProposal{{ProposalID: "P1", Title: "提案A"}, {ProposalID: "P2", Title: "提案B"}}
			}
			rt, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
				Topic: "并发 Close 竞态压测", Selectors: []string{"@架构师", "@小二"}, MaxRounds: 3,
			})
			rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "R1-s1", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
			rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "R1-s2", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)
			gotR2, _ := rtMgr.Get(rt.RoundtableID)
			rtMgr.OnPeerReply(gotR2.Seats[0].LastReqID, "R2-s1", gotR2.Seats[0].WTPID, gotR2.Seats[0].ConversationID, true)

			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				rtMgr.OnPeerReply(gotR2.Seats[1].LastReqID, "R2-s2", gotR2.Seats[1].WTPID, gotR2.Seats[1].ConversationID, true)
			}()
			go func() {
				defer wg.Done()
				rtMgr.Close()
			}()
			wg.Wait()
		}
	})

	// P1-1: Batch collectTranscriptReplies with 2 active roundtables (1 advances, 1 does not) MUST persist BOTH!
	t.Run("P1_1_BatchCollectPersistsNonAdvancingRoundtable", func(t *testing.T) {
		rtMgr, _, _, _ := newTestRoundtableHarness(t)
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			return roundtableDeliverResult{Delivered: true}
		}
		var trMu sync.Mutex
		transcripts := map[string][]AgyChatItem{}
		rtMgr.getTranscriptFn = func(convID string) (cachedTranscript, error) {
			trMu.Lock()
			defer trMu.Unlock()
			return cachedTranscript{items: append([]AgyChatItem(nil), transcripts[convID]...), runState: stateIdle}, nil
		}

		// rtAdv: both seats reply -> auto-advances to R2.
		rtAdv, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic: "自动推进场", Selectors: []string{"@架构师", "@小二"}, MaxRounds: 2, AutoAdvance: boolPtr(true), AutoConverge: boolPtr(false),
		})
		// rtStay: only 1 of 2 seats replies -> stays in R1, MUST still be persisted to disk!
		rtStay, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic: "不推进场", Selectors: []string{"@小喽喽", "@小助手"}, MaxRounds: 2, AutoAdvance: boolPtr(true), AutoConverge: boolPtr(false),
		})

		trMu.Lock()
		transcripts[rtAdv.Seats[0].ConversationID] = []AgyChatItem{{Seq: 1, Role: "assistant", Content: "[DONE " + rtAdv.Seats[0].LastReqID + "] adv-s1", Status: "done"}}
		transcripts[rtAdv.Seats[1].ConversationID] = []AgyChatItem{{Seq: 1, Role: "assistant", Content: "[DONE " + rtAdv.Seats[1].LastReqID + "] adv-s2", Status: "done"}}
		transcripts[rtStay.Seats[0].ConversationID] = []AgyChatItem{{Seq: 1, Role: "assistant", Content: "[DONE " + rtStay.Seats[0].LastReqID + "] stay-s1-must-persist", Status: "done"}}
		trMu.Unlock()

		rtMgr.collectTranscriptReplies(nil)

		// Reload from disk to prove rtStay's reply was persisted despite rtAdv advancing in the same batch!
		reloaded := newRoundtableManager(rtMgr.stateDir, nil, nil)
		defer reloaded.Close()
		gotStay, ok := reloaded.Get(rtStay.RoundtableID)
		if !ok || gotStay.Seats[0].State != roundtableSeatReplied || len(gotStay.Messages) < 2 {
			t.Fatalf("P1-1 VIOLATION: non-advancing roundtable lost reply on disk after batch collect: %+v", gotStay)
		}
	})

	// P1-2: Manual NextRound flushes buffered speaking/queued_to_speak thoughts before switching round!
	t.Run("P1_2_ManualNextRoundFlushesBufferedThoughts", func(t *testing.T) {
		rtMgr, _, _, _ := newTestRoundtableHarness(t)
		rtMgr.defaultSpeakPacingMs = 2000 // Hold replies buffered!
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			return roundtableDeliverResult{Delivered: true}
		}
		rt, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic: "手动 NextRound 刷落缓冲", Selectors: []string{"@架构师", "@小二"}, MaxRounds: 3, AutoAdvance: boolPtr(false), AutoConverge: boolPtr(false),
		})
		rtMgr.OnPeerReply(rt.Seats[0].LastReqID, "席1缓冲发言不可丢", rt.Seats[0].WTPID, rt.Seats[0].ConversationID, true)
		rtMgr.OnPeerReply(rt.Seats[1].LastReqID, "席2排队发言不可丢", rt.Seats[1].WTPID, rt.Seats[1].ConversationID, true)

		r2Snap, st, code, _ := rtMgr.NextRound(context.Background(), rt.RoundtableID)
		if st != http.StatusOK || code != "" || r2Snap.CurrentRound != 2 {
			t.Fatalf("NextRound failed: st=%d code=%s", st, code)
		}
		r1Ops := 0
		for _, m := range r2Snap.Messages {
			if m.Round == 1 && m.Kind == "opinion" {
				r1Ops++
			}
		}
		if r1Ops != 2 {
			t.Fatalf("P1-2 VIOLATION: manual NextRound dropped buffered R1 opinions (expected 2, got %d)", r1Ops)
		}
	})

	// P1-3: R4 followup Converge synthesizes R4 conclusion AND preserves R3 VoteTally!
	t.Run("P1_3_R4FollowupConvergeSynthesizesNewSummaryAndKeepsVoteTally", func(t *testing.T) {
		rtMgr, _, _, _ := newTestRoundtableHarness(t)
		rtMgr.deliverSeatFn = func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
			return roundtableDeliverResult{Delivered: true}
		}
		rtMgr.summarizeFn = func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
			return &RoundtableSummaryCard{
				Consensus:             []string{"R4 追问后新增统一结论：暂缓压缩"},
				Divergences:           []RoundtableDivergence{},
				DecisionsNeeded:       []string{"按 R4 拍板执行"},
				RecommendedNextAction: "立即落地 R4 拍板方案",
				GeneratedBy:           "voice_llm",
			}, nil
		}
		rt, _, _, _ := rtMgr.Create(context.Background(), createRoundtableRequest{
			Topic: "R4 追问收敛融合测试", Selectors: []string{"@架构师", "@小二"}, MaxRounds: 3, AutoAdvance: boolPtr(false), AutoConverge: boolPtr(false),
		})
		rtMgr.mu.Lock()
		cur := rtMgr.items[rt.RoundtableID]
		cur.CurrentRound = 3
		cur.Status = roundtableStatusDone
		cur.RoundPhase = roundtablePhaseCompleted
		cur.VoteProposals = []RoundtableVoteProposal{{ProposalID: "P1", Title: "拆分存储"}}
		cur.Messages = append(cur.Messages,
			RoundtableMessage{MsgID: "m_002", Round: 3, SeatID: "s1", Alias: "架构师", Kind: "vote", Votes: []RoundtableVote{{ProposalID: "P1", Choice: "approve", Reason: "赞成"}}},
			RoundtableMessage{MsgID: "m_003", Round: 3, SeatID: "s2", Alias: "小二", Kind: "vote", Votes: []RoundtableVote{{ProposalID: "P1", Choice: "approve", Reason: "赞成"}}},
		)
		cur.Seats[0].State = roundtableSeatReplied
		cur.Seats[1].State = roundtableSeatReplied
		rtMgr.mu.Unlock()

		// Open R4 followup via Interject, reply, then Converge!
		r4, _, _, ijSt, _, _ := rtMgr.Interject(context.Background(), rt.RoundtableID, interjectRoundtableRequest{
			Content: "追问 R4 压缩成本", TargetSeats: []string{"@架构师"}, TriggerRound: boolPtr(true), AutoConverge: boolPtr(false),
		})
		if ijSt != http.StatusOK {
			t.Fatalf("R4 interject failed: %d", ijSt)
		}
		rtMgr.OnPeerReply(r4.Seats[0].LastReqID, "R4 追问补充：暂缓压缩，先观测磁盘水位", r4.Seats[0].WTPID, r4.Seats[0].ConversationID, true)
		doneR4, convSt, _, _ := rtMgr.Converge(context.Background(), rt.RoundtableID)
		if convSt != http.StatusOK || doneR4.SummaryCard == nil {
			t.Fatalf("R4 Converge failed: %d", convSt)
		}
		if doneR4.SummaryCard.GeneratedBy != "voice_llm" || len(doneR4.SummaryCard.Consensus) == 0 ||
			!strings.Contains(doneR4.SummaryCard.Consensus[0], "R4 追问后新增统一结论") {
			t.Fatalf("P1-3 VIOLATION: R4 Converge ignored R4 followup replies: %+v", doneR4.SummaryCard)
		}
		if len(doneR4.SummaryCard.VoteTally) != 1 || len(doneR4.SummaryCard.AgreedItems) != 1 {
			t.Fatalf("P1-3 VIOLATION: R4 Converge lost preserved R3 VoteTally: %+v", doneR4.SummaryCard)
		}
	})

	// P2-1 & P2-4: Inline hyphenless RTFF stripping & proposal title containing "支持" must not override "反对"!
	t.Run("P2_1_InlineRTFFAndP2_4_TitleKeywordSafety", func(t *testing.T) {
		clean := stripRoundtableProtocolNoise("这是观点正文 RTFF9A8B7C 结束")
		if strings.Contains(clean, "RTFF9A8B7C") {
			t.Fatalf("P2-1 VIOLATION: inline hyphenless RTFF token leaked: %q", clean)
		}
		props := []RoundtableVoteProposal{{ProposalID: "P1", Title: "支持旧客户端直接通过校验"}}
		votes := extractRoundtableVotes("1. 支持旧客户端直接通过校验：反对 | 理由：存在安全隐患", props, "测试")
		if len(votes) != 1 || votes[0].Choice != "reject" {
			t.Fatalf("P2-4 VIOLATION: proposal title keyword '支持/通过' overrode voter choice '反对': %+v", votes)
		}
	})
}

