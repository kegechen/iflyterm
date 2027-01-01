package main

import (
	"bytes"
	"context"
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

func TestPeerHopCountLoopGuardProgressAndViaSubagent(t *testing.T) {
	nowMs := int64(1700000000000)

	// 1. Envelope validation: hop_count, max_hops, source_agent_id, progress kind.
	if _, err := normalizeAndValidatePeerEnvelope(&PeerEnvelope{ReqID: "REQ-AAAA-01", Kind: "req", HopCount: -1}, "hi", nowMs); err == nil {
		t.Fatal("expected negative hop_count to fail")
	}
	if _, err := normalizeAndValidatePeerEnvelope(&PeerEnvelope{ReqID: "REQ-AAAA-01", Kind: "req", MaxHops: -1}, "hi", nowMs); err == nil {
		t.Fatal("expected negative max_hops to fail")
	}
	if _, err := normalizeAndValidatePeerEnvelope(&PeerEnvelope{ReqID: "REQ-AAAA-01", Kind: "req", MaxHops: peerMaxAllowedHops + 1}, "hi", nowMs); err == nil {
		t.Fatalf("expected max_hops > %d to fail", peerMaxAllowedHops)
	}
	if _, err := normalizeAndValidatePeerEnvelope(&PeerEnvelope{ReqID: "REQ-AAAA-01", Kind: "req", SourceAgentID: strings.Repeat("a", 65)}, "hi", nowMs); err == nil {
		t.Fatal("expected oversized source_agent_id to fail")
	}

	// Leading [PROGRESS REQ-...] tag auto-extracts cleanly.
	reqID, kind := extractLeadingPeerTag("[PROGRESS REQ-aaaa-12] 阶段进展 50%")
	if reqID != "REQ-AAAA-12" || kind != "progress" {
		t.Fatalf("expected (REQ-AAAA-12, progress), got (%q, %q)", reqID, kind)
	}
	// Metadata-only envelope (via_subagent / hop_count) must not be dropped to nil.
	envMeta, err := normalizeAndValidatePeerEnvelope(&PeerEnvelope{ViaSubagent: true, SourceAgentID: "sub-01", HopCount: 1}, "plain reply", nowMs)
	if err != nil || envMeta == nil || !envMeta.ViaSubagent || envMeta.SourceAgentID != "sub-01" || envMeta.HopCount != 1 {
		t.Fatalf("expected metadata envelope preserved, got env=%+v err=%v", envMeta, err)
	}

	// 2. Store state machine: hop_count loop breaker ONLY blocks kind="req".
	cur := time.Now().Truncate(time.Second)
	statePath := filepath.Join(t.TempDir(), "peer-hop-state.json")
	store := newPeerCollabStore(statePath)
	store.nowFn = func() time.Time { return cur }

	// hop=0 -> 1 (default max_hops=3) allowed.
	resv1, dec1 := store.EvaluateAndReserve(&PeerEnvelope{
		MsgID:         "m-hop-1",
		ReqID:         "REQ-HOP1-01",
		Kind:          "req",
		HopCount:      0,
		ViaSubagent:   true,
		SourceAgentID: "reviewer-sub-1",
		CreatedAtMs:   cur.UnixMilli(),
		TTLSec:        600,
	}, "target-conv", 3001, "src-conv")
	if !dec1.Allow || resv1 == nil || dec1.HopCount != 1 || dec1.MaxHops != peerDefaultMaxHops || !dec1.ViaSubagent || dec1.SourceAgentID != "reviewer-sub-1" {
		t.Fatalf("expected hop 0->1 allowed with subagent metadata, got dec=%+v resv=%+v", dec1, resv1)
	}
	store.Commit(resv1)

	// hop=2 -> 3 (default max_hops=3) allowed.
	resv2, dec2 := store.EvaluateAndReserve(&PeerEnvelope{
		MsgID:       "m-hop-2",
		ReqID:       "REQ-HOP2-01",
		Kind:        "req",
		HopCount:    2,
		CreatedAtMs: cur.UnixMilli(),
		TTLSec:      600,
	}, "target-conv", 3001, "src-conv")
	if !dec2.Allow || resv2 == nil || dec2.HopCount != 3 || dec2.MaxHops != 3 {
		t.Fatalf("expected hop 2->3 allowed, got dec=%+v", dec2)
	}
	store.Commit(resv2)

	// hop=3 with default max_hops=3 MUST be dropped with hop_limit_exceeded.
	if _, decBlock := store.EvaluateAndReserve(&PeerEnvelope{
		MsgID:       "m-hop-3",
		ReqID:       "REQ-HOP3-01",
		Kind:        "req",
		HopCount:    3,
		CreatedAtMs: cur.UnixMilli(),
		TTLSec:      600,
	}, "target-conv", 3001, "src-conv"); decBlock.Allow || decBlock.DropReason != "hop_limit_exceeded" || decBlock.HopCount != 3 || decBlock.MaxHops != 3 {
		t.Fatalf("expected hop_limit_exceeded at hop=3/3, got %+v", decBlock)
	}

	// Custom max_hops=1 blocks hop=1.
	if _, decCustom := store.EvaluateAndReserve(&PeerEnvelope{
		MsgID:       "m-hop-custom",
		ReqID:       "REQ-HOPC-01",
		Kind:        "req",
		HopCount:    1,
		MaxHops:     1,
		CreatedAtMs: cur.UnixMilli(),
		TTLSec:      600,
	}, "target-conv", 3001, "src-conv"); decCustom.Allow || decCustom.DropReason != "hop_limit_exceeded" || decCustom.MaxHops != 1 {
		t.Fatalf("expected custom max_hops=1 to block hop=1, got %+v", decCustom)
	}

	// 3. Non-req replies (ack, progress, ping, note, done) MUST NEVER be blocked by hop_count >= max_hops.
	// Also verify progress preserves OPEN/ACKED and never preempts ACKED or promotes to DONE.
	resvProgOpen, decProgOpen := store.EvaluateAndReserve(&PeerEnvelope{
		MsgID:       "m-prog-open",
		ReqID:       "REQ-HOP1-01",
		Kind:        "progress",
		HopCount:    5,
		MaxHops:     3,
		CreatedAtMs: cur.UnixMilli(),
		TTLSec:      600,
	}, "target-conv", 3001, "src-conv")
	if !decProgOpen.Allow || decProgOpen.State != peerStateStateOpen {
		t.Fatalf("expected progress on OPEN to keep OPEN despite hop=5, got %+v", decProgOpen)
	}
	store.Commit(resvProgOpen)

	resvAck, decAck := store.EvaluateAndReserve(&PeerEnvelope{
		MsgID:       "m-ack-high-hop",
		ReqID:       "REQ-HOP1-01",
		Kind:        "ack",
		HopCount:    6,
		MaxHops:     3,
		CreatedAtMs: cur.UnixMilli(),
		TTLSec:      600,
	}, "target-conv", 3001, "src-conv")
	if !decAck.Allow || decAck.State != peerStateStateAcked {
		t.Fatalf("expected ack despite hop=6, got %+v", decAck)
	}
	store.Commit(resvAck)

	// ValidateForQueue MUST be strictly read-only: no mutation of state, seenMsgIDs, or inFlight sets.
	progEnv := &PeerEnvelope{
		MsgID:       "m-prog-acked",
		ReqID:       "REQ-HOP1-01",
		Kind:        "progress",
		HopCount:    6,
		MaxHops:     3,
		CreatedAtMs: cur.UnixMilli(),
		TTLSec:      600,
	}
	if vDec := store.ValidateForQueue(progEnv); !vDec.Allow {
		t.Fatalf("expected ValidateForQueue to allow progress, got %+v", vDec)
	}
	// Calling EvaluateAndReserve with the EXACT SAME msg_id afterwards MUST NOT fail with duplicate_msg_id!
	resvProgAcked, decProgAcked := store.EvaluateAndReserve(progEnv, "target-conv", 3001, "src-conv")
	if !decProgAcked.Allow || decProgAcked.State != peerStateStateAcked {
		t.Fatalf("expected progress after ValidateForQueue to succeed and stay ACKED, got %+v", decProgAcked)
	}
	store.Commit(resvProgAcked)

	// ValidateForQueue still blocks hop_limit_exceeded and duplicate_msg_id without mutating store.
	if vHop := store.ValidateForQueue(&PeerEnvelope{
		MsgID:       "m-val-hop",
		ReqID:       "REQ-VALH-01",
		Kind:        "req",
		HopCount:    3,
		MaxHops:     3,
		CreatedAtMs: cur.UnixMilli(),
		TTLSec:      600,
	}); vHop.Allow || vHop.DropReason != "hop_limit_exceeded" {
		t.Fatalf("expected ValidateForQueue hop_limit_exceeded, got %+v", vHop)
	}
	if vDup := store.ValidateForQueue(progEnv); vDup.Allow || vDup.DropReason != "duplicate_msg_id" {
		t.Fatalf("expected ValidateForQueue duplicate_msg_id on committed msg_id, got %+v", vDup)
	}

	// DONE succeeds even with hop=7; subsequent progress is dropped as already_done.
	resvDone, decDone := store.EvaluateAndReserve(&PeerEnvelope{
		MsgID:       "m-done-high-hop",
		ReqID:       "REQ-HOP1-01",
		Kind:        "done",
		HopCount:    7,
		MaxHops:     3,
		CreatedAtMs: cur.UnixMilli(),
		TTLSec:      600,
	}, "target-conv", 3001, "src-conv")
	if !decDone.Allow || decDone.State != peerStateStateDone {
		t.Fatalf("expected done despite hop=7, got %+v", decDone)
	}
	store.Commit(resvDone)

	if _, decProgAfterDone := store.EvaluateAndReserve(&PeerEnvelope{
		MsgID:       "m-prog-after-done",
		ReqID:       "REQ-HOP1-01",
		Kind:        "progress",
		CreatedAtMs: cur.UnixMilli(),
		TTLSec:      600,
	}, "target-conv", 3001, "src-conv"); decProgAfterDone.Allow || decProgAfterDone.DropReason != "already_done" {
		t.Fatalf("expected already_done for progress after DONE, got %+v", decProgAfterDone)
	}

	// 4. Reload from disk confirms HopCount, MaxHops, ViaSubagent, SourceAgentID persistence.
	reloaded := newPeerCollabStore(statePath)
	reloaded.nowFn = func() time.Time { return cur }
	rec, ok := reloaded.Get("REQ-HOP1-01")
	if !ok || rec == nil || rec.HopCount != 1 || rec.MaxHops != 3 || !rec.ViaSubagent || rec.SourceAgentID != "reviewer-sub-1" || rec.State != peerStateStateDone {
		t.Fatalf("persisted peer record mismatch: ok=%v rec=%+v", ok, rec)
	}
}

func TestPeerSendBusyQueuingAndDrain(t *testing.T) {
	setupIsolatedBrainEnv(t)
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	origDirect := directSendPromptFn
	origQueue := queueSendPromptFn
	t.Cleanup(func() {
		directSendPromptFn = origDirect
		queueSendPromptFn = origQueue
	})

	convID := "44444444-2222-3333-4444-555555555555"
	livePID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, err := json.Marshal(SessionFile{PID: livePID, StartedAt: startedAt})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionsDir(), "peer-busy-live.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	var titleMu sync.Mutex
	curTitle := "⠋ Working..."
	getTitle := func(uint32) string {
		titleMu.Lock()
		defer titleMu.Unlock()
		return curTitle
	}
	setTitle := func(s string) {
		titleMu.Lock()
		curTitle = s
		titleMu.Unlock()
	}

	var sendMu sync.Mutex
	var directSent []string
	var queueSent []string
	directSendPromptFn = func(pid uint32, text string, steer bool) error {
		sendMu.Lock()
		directSent = append(directSent, text)
		sendMu.Unlock()
		return nil
	}
	queueSendPromptFn = func(pid uint32, text string, steer bool) error {
		sendMu.Lock()
		queueSent = append(queueSent, text)
		sendMu.Unlock()
		return nil
	}
	snapshotDirect := func() []string {
		sendMu.Lock()
		defer sendMu.Unlock()
		return append([]string(nil), directSent...)
	}
	snapshotQueue := func() []string {
		sendMu.Lock()
		defer sendMu.Unlock()
		return append([]string(nil), queueSent...)
	}

	mux := http.NewServeMux()
	// Cancel background drain loop context so manual DrainOnce assertions in this test are 100% deterministic.
	bgCtx, stopBG := context.WithCancel(t.Context())
	stopBG()
	mgr := registerAgyChatRoutes(bgCtx, mux, func(http.ResponseWriter, *http.Request) bool { return true }, getTitle)
	uiNonces := newFedUINonceManager()
	uiNonces.SetWebToken("test-browser-tok")
	uiSID := uiNonces.IssueBrowserSession()
	mgr.SetUINonces(uiNonces)
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})

	postSend := func(headers map[string]string, payload map[string]any) (int, map[string]any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(raw))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var out map[string]any
		if rec.Code == http.StatusOK {
			if derr := json.Unmarshal(rec.Body.Bytes(), &out); derr != nil {
				t.Fatalf("decode /api/agy/send response failed: %v body=%q", derr, rec.Body.String())
			}
		}
		return rec.Code, out
	}

	// Pre-seed REQ-BUSY-01 in ACKED state + active voice read-only lock to verify QUEUED never preempts ACKED or clears lock.
	rReq, _ := mgr.peerState.EvaluateAndReserve(&PeerEnvelope{MsgID: "seed-req", ReqID: "REQ-BUSY-01", Kind: "req", CreatedAtMs: time.Now().UnixMilli(), TTLSec: 600}, convID, livePID, "src-a")
	mgr.peerState.Commit(rReq)
	rAck, _ := mgr.peerState.EvaluateAndReserve(&PeerEnvelope{MsgID: "seed-ack", ReqID: "REQ-BUSY-01", Kind: "ack", CreatedAtMs: time.Now().UnixMilli(), TTLSec: 600}, convID, livePID, "src-a")
	mgr.peerState.Commit(rAck)
	if err := WriteVoiceReadOnlyTurn(VoiceReadOnlyTurnState{WTPID: livePID, ConversationID: convID, AllowedRoots: []string{tmp}}); err != nil {
		t.Fatalf("WriteVoiceReadOnlyTurn: %v", err)
	}

	// 1. Busy main (running title) + peer-cli -> QUEUED without PTY write, without clearing read-only lock, without preempting ACKED.
	code, resp := postSend(
		map[string]string{peerClientHeaderKey: peerClientHeaderVal},
		map[string]any{
			"pid":                    livePID,
			"conversation_id":        convID,
			"source_conversation_id": "src-peer-conv",
			"text":                   "[PROGRESS REQ-BUSY-01] 正在跑单测",
			"envelope": map[string]any{
				"msg_id":        "msg-q-prog-1",
				"req_id":        "REQ-BUSY-01",
				"kind":          "progress",
				"via_subagent":  true,
				"created_at_ms": time.Now().UnixMilli(),
				"ttl_sec":       600,
			},
		},
	)
	if code != http.StatusOK || resp["queued"] != true || resp["delivered"] != false || resp["delivery_state"] != "QUEUED" ||
		resp["target_main_state"] != stateRunning || resp["state"] != peerStateStateAcked || resp["via_subagent"] != true {
		t.Fatalf("unexpected QUEUED response while main busy: code=%d resp=%+v", code, resp)
	}
	if ds := snapshotDirect(); len(ds) != 0 {
		t.Fatalf("busy peer send must not write PTY directly, got %+v", ds)
	}
	if rec, ok := mgr.peerState.Get("REQ-BUSY-01"); !ok || rec.State != peerStateStateAcked {
		t.Fatalf("QUEUED must NOT preempt PeerReqRecord.State=ACKED, got ok=%v rec=%+v", ok, rec)
	}
	if lockState, lockErr := ReadVoiceReadOnlyTurn(livePID); lockErr != nil || lockState == nil {
		t.Fatalf("busy peer QUEUED must NOT clear active voice read-only lock: state=%+v err=%v", lockState, lockErr)
	}

	// Idempotent retry with same msg_id stays at position 1 without duplicating.
	code2, resp2 := postSend(
		map[string]string{peerClientHeaderKey: peerClientHeaderVal},
		map[string]any{
			"pid":                    livePID,
			"conversation_id":        convID,
			"source_conversation_id": "src-peer-conv",
			"text":                   "[PROGRESS REQ-BUSY-01] 正在跑单测",
			"envelope": map[string]any{
				"msg_id":        "msg-q-prog-1",
				"req_id":        "REQ-BUSY-01",
				"kind":          "progress",
				"created_at_ms": time.Now().UnixMilli(),
				"ttl_sec":       600,
			},
		},
	)
	if code2 != http.StatusOK || resp2["queued"] != true || resp2["queue_position"] != float64(1) {
		t.Fatalf("idempotent peer enqueue mismatch: code=%d resp=%+v", code2, resp2)
	}

	// Enqueue a fresh REQ-NEW-01 while busy; second distinct msg_id for same REQ-NEW-01 drops as duplicate_req.
	codeReq, respReq := postSend(
		map[string]string{peerClientHeaderKey: "peer-cli"},
		map[string]any{
			"pid":                    livePID,
			"conversation_id":        convID,
			"source_conversation_id": "src-peer-conv",
			"text":                   "[REQ-NEW-01] 请评审",
			"envelope": map[string]any{
				"msg_id":        "msg-q-req-1",
				"req_id":        "REQ-NEW-01",
				"kind":          "req",
				"hop_count":     1,
				"max_hops":      3,
				"created_at_ms": time.Now().UnixMilli(),
				"ttl_sec":       600,
			},
		},
	)
	if codeReq != http.StatusOK || respReq["queued"] != true || respReq["queue_position"] != float64(2) || respReq["hop_count"] != float64(2) {
		t.Fatalf("expected REQ-NEW-01 queued at pos 2 with hop_count=2, got code=%d resp=%+v", codeReq, respReq)
	}
	codeDupReq, respDupReq := postSend(
		map[string]string{peerClientHeaderKey: peerClientHeaderVal},
		map[string]any{
			"pid":                    livePID,
			"conversation_id":        convID,
			"source_conversation_id": "src-peer-conv",
			"text":                   "[REQ-NEW-01] 请评审重试",
			"envelope": map[string]any{
				"msg_id":        "msg-q-req-2",
				"req_id":        "REQ-NEW-01",
				"kind":          "req",
				"created_at_ms": time.Now().UnixMilli(),
				"ttl_sec":       600,
			},
		},
	)
	if codeDupReq != http.StatusOK || respDupReq["dropped"] != true || respDupReq["drop_reason"] != "duplicate_req" {
		t.Fatalf("expected in-queue duplicate_req drop, got code=%d resp=%+v", codeDupReq, respDupReq)
	}

	// Hop limit exceeded while busy is rejected immediately without enqueuing.
	codeHop, respHop := postSend(
		map[string]string{peerClientHeaderKey: peerClientHeaderVal},
		map[string]any{
			"pid":                    livePID,
			"conversation_id":        convID,
			"source_conversation_id": "src-peer-conv",
			"text":                   "[REQ-LOOP-01] loop",
			"envelope": map[string]any{
				"msg_id":        "msg-q-loop",
				"req_id":        "REQ-LOOP-01",
				"kind":          "req",
				"hop_count":     3,
				"max_hops":      3,
				"created_at_ms": time.Now().UnixMilli(),
				"ttl_sec":       600,
			},
		},
	)
	if codeHop != http.StatusOK || respHop["dropped"] != true || respHop["drop_reason"] != "hop_limit_exceeded" {
		t.Fatalf("expected hop_limit_exceeded before enqueue, got code=%d resp=%+v", codeHop, respHop)
	}

	// 2. Verified human browser send (memory-only iflyterm_ui_sid, no X-IFlyTerm-Client) and peer steer (mode="steer") MUST NOT be queued even when main is busy.
	codeHuman, respHuman := postSend(
		map[string]string{"Cookie": fedUISessionCookieName + "=" + uiSID + "; wt_mirror_token=test-browser-tok"},
		map[string]any{
			"pid":             livePID,
			"conversation_id": convID,
			"text":            "人类直接打断",
		},
	)
	if codeHuman != http.StatusOK || respHuman["delivered"] != true || respHuman["queued"] == true {
		t.Fatalf("human direct send must not be queued, got code=%d resp=%+v", codeHuman, respHuman)
	}
	codeSteer, respSteer := postSend(
		map[string]string{peerClientHeaderKey: peerClientHeaderVal},
		map[string]any{
			"pid":                    livePID,
			"conversation_id":        convID,
			"source_conversation_id": "src-peer-conv",
			"mode":                   "steer",
			"text":                   "紧急插队",
		},
	)
	if codeSteer != http.StatusOK || respSteer["delivered"] != true || respSteer["queued"] == true {
		t.Fatalf("mode=steer must bypass busy queuing, got code=%d resp=%+v", codeSteer, respSteer)
	}
	if ds := snapshotDirect(); len(ds) != 2 {
		t.Fatalf("expected 2 direct sends (human + steer), got %d (%+v)", len(ds), ds)
	}

	// 3. Pending launch returns immediate QUEUED (target_main_state="launching") without blocking waitPendingLaunch.
	launchCh := make(chan struct{})
	mgr.mu.Lock()
	mgr.pendingLaunch[livePID] = launchCh
	mgr.mu.Unlock()
	codeLaunch, respLaunch := postSend(
		map[string]string{peerClientHeaderKey: peerClientHeaderVal},
		map[string]any{
			"pid":                    livePID,
			"conversation_id":        convID,
			"source_conversation_id": "src-peer-conv",
			"text":                   "[NOTE] launch check",
			"envelope": map[string]any{
				"msg_id":        "msg-q-launch",
				"kind":          "note",
				"created_at_ms": time.Now().UnixMilli(),
				"ttl_sec":       600,
			},
		},
	)
	mgr.mu.Lock()
	delete(mgr.pendingLaunch, livePID)
	mgr.mu.Unlock()
	close(launchCh)
	if codeLaunch != http.StatusOK || respLaunch["queued"] != true || respLaunch["target_main_state"] != "launching" {
		t.Fatalf("expected immediate QUEUED during pendingLaunch, got code=%d resp=%+v", codeLaunch, respLaunch)
	}

	// 4. Mark REQ-BUSY-01 as DONE while its queued progress item is still sitting in queue (simulating subagent finish).
	rDone, _ := mgr.peerState.EvaluateAndReserve(&PeerEnvelope{MsgID: "sub-done-1", ReqID: "REQ-BUSY-01", Kind: "done", CreatedAtMs: time.Now().UnixMilli(), TTLSec: 600}, convID, livePID, "src-a")
	mgr.peerState.Commit(rDone)

	// 5. Switch main session to genuinely IDLE, BUT attach an active background timer so overall State=="waiting" while MainState=="idle".
	// Because queued items are still pending, inspectLocalPeerMainBusy MUST report (true, "queue_draining") to preserve FIFO order!
	setTitle("")
	nowISO := time.Now().UTC().Format(time.RFC3339)
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"设定时器"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"schedule","args":{"DurationSeconds":300,"Prompt":"巡检"}}]}`,
		`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-1\nTask Description: 巡检"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"已挂起定时器。"}`,
	}, time.Now())

	if busy, st := mgr.inspectLocalPeerMainBusy(convID, livePID, getTitle); !busy || st != "queue_draining" {
		t.Fatalf("idle main with pending queue must report queue_draining to preserve FIFO, got busy=%v state=%q", busy, st)
	}

	// Clear dispatch cooldown left by human/steer direct sends above so DrainOnce runs immediately.
	mgr.queues.mu.Lock()
	delete(mgr.queues.dispatch, "conv:"+convID)
	mgr.queues.mu.Unlock()

	// First DrainOnce pops head (msg-q-prog-1 for now-DONE REQ-BUSY-01) and MUST silently drop it without writing PTY!
	if n := mgr.queues.DrainOnce(mgr, getTitle); n != 0 {
		t.Fatalf("expected 0 PTY dispatches when stale DONE peer item is dropped, got %d", n)
	}
	if qs := snapshotQueue(); len(qs) != 0 {
		t.Fatalf("stale DONE peer item must NOT write PTY, got %+v", qs)
	}

	// Transient in_flight_duplicate on REQ-NEW-01 MUST NOT drop REQ-NEW-01 — it must restore it to front with short backoff!
	mgr.peerState.mu.Lock()
	mgr.peerState.inFlightReqIDs["REQ-NEW-01"] = struct{}{}
	mgr.peerState.mu.Unlock()
	if n := mgr.queues.DrainOnce(mgr, getTitle); n != 0 {
		t.Fatalf("expected 0 dispatched while REQ-NEW-01 is in-flight, got %d", n)
	}
	if list := mgr.peerMailbox.List(convID, livePID); len(list) == 0 || list[0].ID != "peer:msg-q-req-1" {
		t.Fatalf("in_flight_duplicate must restore REQ-NEW-01 to front of peerMailbox instead of dropping it, got %+v", list)
	}
	if hList := mgr.queues.List(convID, livePID); len(hList) != 0 {
		t.Fatalf("peer-cli busy messages MUST NOT pollute human queues, got %+v", hList)
	}
	mgr.peerState.mu.Lock()
	delete(mgr.peerState.inFlightReqIDs, "REQ-NEW-01")
	mgr.peerState.mu.Unlock()
	mgr.queues.mu.Lock()
	delete(mgr.queues.dispatch, "conv:"+convID)
	mgr.queues.mu.Unlock()

	// Next DrainOnce immediately dispatches REQ-NEW-01 (no duplicate_msg_id false drop!) even while background timer is waiting.
	if n := mgr.queues.DrainOnce(mgr, getTitle); n != 1 {
		t.Fatalf("expected REQ-NEW-01 to drain immediately once MainState==idle, got dispatched=%d", n)
	}
	if qs := snapshotQueue(); len(qs) != 1 || !strings.Contains(qs[0], "[REQ-NEW-01]") {
		t.Fatalf("expected REQ-NEW-01 written to PTY, got %+v", qs)
	}
	// Verify peerState committed REQ-NEW-01 with incremented hop_count=2 and state=OPEN.
	recNew, ok := mgr.peerState.Get("REQ-NEW-01")
	if !ok || recNew == nil || recNew.State != peerStateStateOpen || recNew.HopCount != 2 || recNew.MaxHops != 3 {
		t.Fatalf("expected REQ-NEW-01 committed on drain with state=OPEN hop=2/3, got ok=%v rec=%+v", ok, recNew)
	}

	// Drain remaining msg-q-launch item and clear cooldown so queue is completely empty.
	mgr.queues.mu.Lock()
	delete(mgr.queues.dispatch, "conv:"+convID)
	mgr.queues.mu.Unlock()
	if n := mgr.queues.DrainOnce(mgr, getTitle); n != 1 {
		t.Fatalf("expected msg-q-launch to drain next, got %d", n)
	}
	// Immediately after drain (within queueDispatchCooldown), inspectLocalPeerMainBusy still reports queue_draining.
	if busy, st := mgr.inspectLocalPeerMainBusy(convID, livePID, getTitle); !busy || st != "queue_draining" {
		t.Fatalf("expected queue_draining during post-dispatch cooldown, got busy=%v state=%q", busy, st)
	}
	mgr.queues.mu.Lock()
	delete(mgr.queues.dispatch, "conv:"+convID)
	mgr.queues.mu.Unlock()

	// Once queue is empty and cooldown elapsed, idle main with active background timer MUST NOT be treated as busy!
	if busy, st := mgr.inspectLocalPeerMainBusy(convID, livePID, getTitle); busy {
		t.Fatalf("idle main with background timer and empty queue must NOT be treated as busy, got busy=true state=%q", st)
	}

	// 6. Verify fresh peer-cli send with idle main + active background timer sends directly (NOT queued).
	codeIdle, respIdle := postSend(
		map[string]string{peerClientHeaderKey: peerClientHeaderVal},
		map[string]any{
			"pid":             livePID,
			"conversation_id": convID,
			"text":            "[NOTE] direct while timer waiting",
			"envelope": map[string]any{
				"msg_id":        "msg-direct-timer",
				"kind":          "note",
				"via_subagent":  true,
				"created_at_ms": time.Now().UnixMilli(),
				"ttl_sec":       600,
			},
		},
	)
	if codeIdle != http.StatusOK || respIdle["delivered"] != true || respIdle["queued"] == true || respIdle["via_subagent"] != true {
		t.Fatalf("expected direct delivery when MainState==idle with background timer, got code=%d resp=%+v", codeIdle, respIdle)
	}

	// 7. AuthPrompt busy gate + controlled_task active_fed_turn deferred propagation (must NOT pollute busy target until drain!).
	mgr.queues.mu.Lock()
	delete(mgr.queues.dispatch, "conv:"+convID)
	mgr.queues.mu.Unlock()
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
	srcFedPID := livePID + 9999
	if err := WriteActiveFedTurn(FedActiveTurnState{
		WTPID:        srcFedPID,
		ReqID:        "fed-req-1",
		Tier:         FedTierControlledTask,
		HopCount:     1,
		MaxHops:      3,
		AllowedRoots: []string{tmp},
		ExpiresAtMs:  time.Now().Add(10 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("WriteActiveFedTurn(src): %v", err)
	}
	t.Cleanup(func() {
		_ = ClearActiveFedTurn(srcFedPID)
		_ = ClearActiveFedTurn(livePID)
	})
	codeAuth, respAuth := postSend(
		map[string]string{peerClientHeaderKey: peerClientHeaderVal},
		map[string]any{
			"pid":                    livePID,
			"conversation_id":        convID,
			"source_wt_pid":          srcFedPID,
			"source_conversation_id": "src-fed-conv",
			"text":                   "[REQ-FED-01] controlled task forward",
			"envelope": map[string]any{
				"msg_id":        "msg-q-fed-1",
				"req_id":        "REQ-FED-01",
				"kind":          "req",
				"created_at_ms": time.Now().UnixMilli(),
				"ttl_sec":       600,
			},
		},
	)
	if codeAuth != http.StatusOK || respAuth["queued"] != true || respAuth["target_main_state"] != "auth_prompt" {
		t.Fatalf("expected QUEUED with target_main_state=auth_prompt, got code=%d resp=%+v", codeAuth, respAuth)
	}
	if tgtTurn, _ := ReadActiveFedTurn(livePID); tgtTurn != nil {
		t.Fatalf("busy target MUST NOT be polluted with active_fed_turn while queued, got %+v", tgtTurn)
	}
	// Clear authPrompt, then test DrainOnce pre-write failure (Rollback + restore) and subsequent success (persists active_fed_turn).
	mgr.authPrompts.ClearBrokerEvent(livePID)
	queueSendPromptFn = func(pid uint32, text string, steer bool) error {
		return os.ErrPermission
	}
	if n := mgr.queues.DrainOnce(mgr, getTitle); n != 0 {
		t.Fatalf("expected 0 dispatched on pre-write failure, got %d", n)
	}
	if list := mgr.peerMailbox.List(convID, livePID); len(list) != 1 || list[0].ID != "peer:msg-q-fed-1" {
		t.Fatalf("pre-write failure must restore peer item to front of peerMailbox, got %+v", list)
	}
	if hList := mgr.queues.List(convID, livePID); len(hList) != 0 {
		t.Fatalf("peer-cli busy messages MUST NOT pollute human queues, got %+v", hList)
	}
	if _, ok := mgr.peerState.Get("REQ-FED-01"); ok {
		t.Fatal("pre-write failure must rollback peerState reservation")
	}
	if tgtTurn, _ := ReadActiveFedTurn(livePID); tgtTurn != nil {
		t.Fatalf("pre-write failure must clear active_fed_turn on target, got %+v", tgtTurn)
	}
	mgr.queues.mu.Lock()
	delete(mgr.queues.dispatch, "conv:"+convID)
	mgr.queues.mu.Unlock()
	queueSendPromptFn = func(pid uint32, text string, steer bool) error {
		sendMu.Lock()
		queueSent = append(queueSent, text)
		sendMu.Unlock()
		return nil
	}
	if n := mgr.queues.DrainOnce(mgr, getTitle); n != 1 {
		t.Fatalf("expected REQ-FED-01 to drain after auth resolved, got %d", n)
	}
	if tgtTurn, _ := ReadActiveFedTurn(livePID); tgtTurn == nil || tgtTurn.HopCount != 2 || tgtTurn.Tier != FedTierControlledTask {
		t.Fatalf("expected propagated active_fed_turn persisted on drain with hop=2, got %+v", tgtTurn)
	}
}

func TestParsePeerSendArgsHopSubagentAndProgress(t *testing.T) {
	opts, err := parsePeerSendArgs([]string{
		"--req", "REQ-1EB4-05",
		"--kind", "progress",
		"--hop", "2",
		"--max-hops", "5",
		"--via-subagent",
		"--source-agent", "sub-reviewer-a",
		"#60b8",
		"阶段进展",
	})
	if err != nil {
		t.Fatalf("parsePeerSendArgs failed: %v", err)
	}
	if opts.ReqID != "REQ-1EB4-05" || opts.Kind != "progress" || opts.HopCount != 2 || opts.MaxHops != 5 ||
		!opts.ViaSubagent || opts.SourceAgentID != "sub-reviewer-a" || opts.Selector != "#60b8" || opts.Msg != "阶段进展" {
		t.Fatalf("unexpected parsed opts: %+v", opts)
	}

	if _, err := parsePeerSendArgs([]string{"--hop", "-1", "#60b8", "hi"}); err == nil {
		t.Fatal("expected negative --hop to fail")
	}
	if _, err := parsePeerSendArgs([]string{"--max-hops", "9", "#60b8", "hi"}); err == nil {
		t.Fatal("expected --max-hops > 8 to fail")
	}
	if _, err := parsePeerSendArgs([]string{"--max-hops", "0", "#60b8", "hi"}); err == nil {
		t.Fatal("expected --max-hops 0 to fail")
	}
}

func TestInspectLocalPeerMainBusyDispatchGraceWindow(t *testing.T) {
	setupIsolatedBrainEnv(t)
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	convID := "55555555-2222-3333-4444-666666666666"
	livePID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, err := json.Marshal(SessionFile{PID: livePID, StartedAt: startedAt})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionsDir(), "peer-grace-live.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	bgCtx, stopBG := context.WithCancel(t.Context())
	stopBG()
	mux := http.NewServeMux()
	getTitle := func(uint32) string { return "✦ Ready" }
	mgr := registerAgyChatRoutes(bgCtx, mux, func(http.ResponseWriter, *http.Request) bool { return true }, getTitle)
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})

	nowISO := time.Now().UTC().Format(time.RFC3339)
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"上一轮问题"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"上一轮回复"}`,
	}, time.Now())

	// Simulate a human prompt dispatched 12s ago (past 3s cooldown, still within 15s queueDispatchGrace)
	// while transcript has NOT yet recorded the new item (curTotalItems == 2 <= tr.totalItems == 2).
	mgr.queues.mu.Lock()
	mgr.queues.dispatch["conv:"+convID] = queueDispatchTracker{
		at:         time.Now().Add(-12 * time.Second),
		totalItems: 2,
	}
	mgr.queues.mu.Unlock()

	if busy, st := mgr.inspectLocalPeerMainBusy(convID, livePID, getTitle); !busy || st != "queue_draining" {
		t.Fatalf("within 15s unrecorded-transcript grace window, inspectLocalPeerMainBusy must return (true, queue_draining), got (%v, %q)", busy, st)
	}

	// Unknown pre-dispatch baseline (totalItems == -1) within 15s grace also stays protected.
	mgr.queues.mu.Lock()
	mgr.queues.dispatch["conv:"+convID] = queueDispatchTracker{
		at:         time.Now().Add(-10 * time.Second),
		totalItems: -1,
	}
	mgr.queues.mu.Unlock()
	if busy, st := mgr.inspectLocalPeerMainBusy(convID, livePID, getTitle); !busy || st != "queue_draining" {
		t.Fatalf("unknown baseline (-1) within 15s grace must return (true, queue_draining), got (%v, %q)", busy, st)
	}

	// Once transcript grows past tr.totalItems (curTotalItems=4 > 2) and is idle past 3s cooldown, release grace!
	mgr.queues.mu.Lock()
	mgr.queues.dispatch["conv:"+convID] = queueDispatchTracker{
		at:         time.Now().Add(-10 * time.Second),
		totalItems: 2,
	}
	mgr.queues.mu.Unlock()
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"上一轮问题"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"上一轮回复"}`,
		`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"新人类消息"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"新回复已完成"}`,
	}, time.Now().Add(time.Second))

	if busy, st := mgr.inspectLocalPeerMainBusy(convID, livePID, getTitle); busy {
		t.Fatalf("once transcript recorded new items (> totalItems) and turned idle past cooldown, must release grace, got (%v, %q)", busy, st)
	}

	// After 15s grace elapses even without transcript growth, grace expires cleanly.
	mgr.queues.mu.Lock()
	mgr.queues.dispatch["conv:"+convID] = queueDispatchTracker{
		at:         time.Now().Add(-16 * time.Second),
		totalItems: 4,
	}
	mgr.queues.mu.Unlock()
	if busy, st := mgr.inspectLocalPeerMainBusy(convID, livePID, getTitle); busy {
		t.Fatalf("after 15s queueDispatchGrace expires, must not report busy, got (%v, %q)", busy, st)
	}

	// Blank tab without transcript (!hasTranscript) stays protected within 15s grace.
	blankConv := "55555555-9999-3333-4444-666666666666"
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   blankConv,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})
	mgr.queues.mu.Lock()
	mgr.queues.dispatch["conv:"+blankConv] = queueDispatchTracker{
		at:         time.Now().Add(-10 * time.Second),
		totalItems: 0,
	}
	mgr.queues.mu.Unlock()
	if busy, st := mgr.inspectLocalPeerMainBusy(blankConv, livePID, getTitle); !busy || st != "queue_draining" {
		t.Fatalf("blank tab without transcript within 15s grace must report queue_draining, got (%v, %q)", busy, st)
	}
}

func TestPeerNoAuthLoopbackProtocolHardening(t *testing.T) {
	setupIsolatedBrainEnv(t)
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	uiNonces := newFedUINonceManager()
	uiNonces.SetWebToken("web-tok")
	uiSID := uiNonces.IssueBrowserSession()

	// 1. Classifier unit checks: unverified loopback no_auth request with protocol tag -> agent/peer (true).
	for _, msg := range []string{
		"[PING REQ-1827-13] 当前进展如何？",
		"[REQ-1827-14] 请评审一下",
		"[ACK REQ-1827-14] 收到",
		"[DONE REQ-1827-14] 已完成",
		"[PROGRESS REQ-1827-14] 50%",
	} {
		rLoop := httptest.NewRequest(http.MethodPost, "/api/agy/send", nil)
		rLoop.RemoteAddr = "127.0.0.1:54321"
		if !isAgentOrPeerRequestWithText(rLoop, uiNonces, nil, 0, "", nil, msg) {
			t.Fatalf("unverified loopback no_auth request with %q must classify as peer/agent", msg)
		}
	}

	// Plain non-protocol text over loopback no_auth stays false (no regression for generic local callers).
	rLoopPlain := httptest.NewRequest(http.MethodPost, "/api/agy/send", nil)
	rLoopPlain.RemoteAddr = "127.0.0.1:54321"
	if isAgentOrPeerRequestWithText(rLoopPlain, uiNonces, nil, 0, "", nil, "普通人类消息") {
		t.Fatal("plain text without protocol tag over loopback no_auth must not be misclassified")
	}

	// 2. Zero false positives on humans typing protocol text:
	// 2a. Verified desktop browser (iflyterm_ui_sid)
	rBrowser := httptest.NewRequest(http.MethodPost, "/api/agy/send", nil)
	rBrowser.RemoteAddr = "127.0.0.1:54322"
	rBrowser.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: uiSID})
	if isAgentOrPeerRequestWithText(rBrowser, uiNonces, nil, 0, "", nil, "[PING REQ-1827-13] 人类测试") {
		t.Fatal("verified desktop browser sending protocol text must remain human")
	}

	// 2b. Desktop browser with valid wt_mirror_token cookie
	rCookieBrowser := httptest.NewRequest(http.MethodPost, "/api/agy/send", nil)
	rCookieBrowser.RemoteAddr = "127.0.0.1:54323"
	rCookieBrowser.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: "web-tok"})
	if isAgentOrPeerRequestWithText(rCookieBrowser, uiNonces, nil, 0, "", nil, "[REQ-1827-13] 人类测试") {
		t.Fatal("browser with valid auth cookie sending protocol text must remain human")
	}

	// 2c. Bare no_auth localhost browser fetch (sends Origin header)
	rOriginBrowser := httptest.NewRequest(http.MethodPost, "/api/agy/send", nil)
	rOriginBrowser.RemoteAddr = "127.0.0.1:54324"
	rOriginBrowser.Header.Set("Origin", "http://127.0.0.1:8787")
	if isAgentOrPeerRequestWithText(rOriginBrowser, uiNonces, nil, 0, "", nil, "[PING REQ-1827-13] 浏览器直接发") {
		t.Fatal("browser fetch with Origin header sending protocol text must remain human")
	}

	// 2d. Mobile mTLS & WebGateway & Android LAN/Tailscale
	rMobile := httptest.NewRequest(http.MethodPost, "/api/agy/send", nil)
	rMobile = rMobile.WithContext(context.WithValue(rMobile.Context(), relayDeviceCtxKey, RelayAuthContext{
		Transport:      RelayTransportMobileRelay,
		MobileDeviceFP: "fp-mobile",
	}))
	if isAgentOrPeerRequestWithText(rMobile, uiNonces, nil, 0, "", nil, "[PING REQ-1827-13] 手机发") {
		t.Fatal("mobile mTLS sending protocol text must remain human")
	}

	rAndroidLAN := httptest.NewRequest(http.MethodPost, "/api/agy/send", nil)
	rAndroidLAN.RemoteAddr = "192.168.1.88:44123"
	if isAgentOrPeerRequestWithText(rAndroidLAN, uiNonces, nil, 0, "", nil, "[PING REQ-1827-13] 局域网手机发") {
		t.Fatal("Android LAN direct client sending protocol text must remain human")
	}

	// 3. End-to-end /api/agy/send: busy target queues no_auth loopback [PING REQ-...] into peerMailbox,
	// while human browser sending the same text delivers directly.
	origDirect := directSendPromptFn
	t.Cleanup(func() { directSendPromptFn = origDirect })
	var directSent []string
	directSendPromptFn = func(pid uint32, text string, steer bool) error {
		directSent = append(directSent, text)
		return nil
	}

	convID := "66666666-2222-3333-4444-777777777777"
	livePID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, _ := json.Marshal(SessionFile{PID: livePID, StartedAt: startedAt})
	if err := os.WriteFile(filepath.Join(sessionsDir(), "peer-noauth-live.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	bgCtx, stopBG := context.WithCancel(t.Context())
	stopBG()
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(bgCtx, mux, func(http.ResponseWriter, *http.Request) bool { return true }, func(uint32) string { return "⠋ Running..." })
	mgr.SetUINonces(uiNonces)
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})

	payload, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convID,
		"text":            "[PING REQ-1827-13] 确认当前进展",
	})
	reqAgent := httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(payload))
	reqAgent.RemoteAddr = "127.0.0.1:54999"
	recAgent := httptest.NewRecorder()
	mux.ServeHTTP(recAgent, reqAgent)
	if recAgent.Code != http.StatusOK {
		t.Fatalf("no_auth loopback peer send failed: code=%d body=%s", recAgent.Code, recAgent.Body.String())
	}
	var respAgent map[string]any
	_ = json.Unmarshal(recAgent.Body.Bytes(), &respAgent)
	if respAgent["queued"] != true || respAgent["delivery_state"] != "QUEUED" || len(directSent) != 0 {
		t.Fatalf("expected busy no_auth loopback [PING] queued into peerMailbox without PTY write, got resp=%+v directSent=%+v", respAgent, directSent)
	}
	if mgr.peerMailbox.Count(convID, livePID) != 1 || mgr.queues.CountReadOnly(convID, livePID) != 0 {
		t.Fatalf("expected peerMailbox=1 humanQueue=0, got mb=%d human=%d", mgr.peerMailbox.Count(convID, livePID), mgr.queues.CountReadOnly(convID, livePID))
	}

	reqHuman := httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(payload))
	reqHuman.RemoteAddr = "127.0.0.1:54998"
	reqHuman.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: uiSID})
	recHuman := httptest.NewRecorder()
	mux.ServeHTTP(recHuman, reqHuman)
	if recHuman.Code != http.StatusOK {
		t.Fatalf("human browser send failed: code=%d body=%s", recHuman.Code, recHuman.Body.String())
	}
	var respHuman map[string]any
	_ = json.Unmarshal(recHuman.Body.Bytes(), &respHuman)
	if respHuman["delivered"] != true || respHuman["queued"] == true || len(directSent) != 1 {
		t.Fatalf("human browser sending protocol text must deliver directly, got resp=%+v directSent=%+v", respHuman, directSent)
	}
}
