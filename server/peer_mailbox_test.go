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

func TestPeerMailbox_UnitCapDedupTTLAndRemoveByReqID(t *testing.T) {
	now := time.Unix(1700000000, 0)
	mb := newPeerMailbox()
	mb.nowFn = func() time.Time { return now }

	convID := "11111111-2222-3333-4444-555555555555"
	pid := uint32(9001)

	// 1. Enqueue under pid: then migrate cleanly on conv: lookup.
	it1, pos1, dup1, err := mb.Enqueue("", pid, "[REQ-MB-01] first", "src-1", &PeerEnvelope{
		MsgID:       "m1",
		ReqID:       "REQ-MB-01",
		Kind:        "req",
		CreatedAtMs: now.UnixMilli(),
		TTLSec:      60,
	}, nil)
	if err != nil || dup1 || pos1 != 1 || it1.ID != "peer:m1" {
		t.Fatalf("unexpected enqueue 1: it=%+v pos=%d dup=%v err=%v", it1, pos1, dup1, err)
	}
	// Idempotent same msg_id returns existing position without duplicating.
	_, posDupID, dupReq, err := mb.Enqueue(convID, pid, "[REQ-MB-01] first", "src-1", &PeerEnvelope{
		MsgID:       "m1",
		ReqID:       "REQ-MB-01",
		Kind:        "req",
		CreatedAtMs: now.UnixMilli(),
		TTLSec:      60,
	}, nil)
	if err != nil || dupReq || posDupID != 1 || mb.Count(convID, pid) != 1 {
		t.Fatalf("idempotent enqueue mismatch: pos=%d dup=%v count=%d err=%v", posDupID, dupReq, mb.Count(convID, pid), err)
	}
	// Distinct msg_id with same req_id & kind=req reports duplicate_req.
	_, _, dupReq2, err := mb.Enqueue(convID, pid, "[REQ-MB-01] retry", "src-1", &PeerEnvelope{
		MsgID:       "m2",
		ReqID:       "REQ-MB-01",
		Kind:        "req",
		CreatedAtMs: now.UnixMilli(),
		TTLSec:      60,
	}, nil)
	if err != nil || !dupReq2 {
		t.Fatalf("expected duplicate_req=true, got dup=%v err=%v", dupReq2, err)
	}

	// 2. RemoveByReqID removes matching entry and preserves unrelated entries.
	_, _, _, err = mb.Enqueue(convID, pid, "[REQ-KEEP-01] keep", "src-1", &PeerEnvelope{
		MsgID:       "m-keep",
		ReqID:       "REQ-KEEP-01",
		Kind:        "req",
		CreatedAtMs: now.UnixMilli(),
		TTLSec:      300,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if removed := mb.RemoveByReqID(convID, pid, "REQ-MB-01"); removed != 1 {
		t.Fatalf("expected 1 removed for REQ-MB-01, got %d", removed)
	}
	if mb.Count(convID, pid) != 1 {
		t.Fatalf("expected 1 remaining after RemoveByReqID, got %d", mb.Count(convID, pid))
	}

	// 3. TTL expiry prunes expired items automatically.
	now = now.Add(301 * time.Second)
	if mb.HasPending(convID, pid) || mb.PruneExpired() != 1 || mb.Count(convID, pid) != 0 {
		t.Fatalf("expected expired item pruned cleanly")
	}

	// 4. Per-session cap of 50 items.
	for i := 0; i < maxPeerMailboxItemsPerSession; i++ {
		if _, _, _, err := mb.Enqueue(convID, pid, "msg", "src", nil, nil); err != nil {
			t.Fatalf("enqueue %d failed: %v", i, err)
		}
	}
	if _, _, _, err := mb.Enqueue(convID, pid, "overflow", "src", nil, nil); err == nil {
		t.Fatal("expected 51st mailbox item to be rejected")
	}
}

func TestPeerMailbox_IngressClassifierZeroFalsePositivesOnHumans(t *testing.T) {
	uiNonces := newFedUINonceManager()
	uiNonces.SetWebToken("web-tok")
	uiSID := uiNonces.IssueBrowserSession()

	// 1. Desktop browser (cookie) typing "[REQ-1234-01]" in text (explicitEnv==nil) -> HUMAN (false).
	rDesktop := httptest.NewRequest(http.MethodPost, "/api/agy/queue", nil)
	rDesktop.RemoteAddr = "127.0.0.1:50001"
	rDesktop.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: uiSID})
	if isAgentOrPeerRequest(rDesktop, uiNonces, nil, 0, "", nil) {
		t.Fatal("desktop browser request must be classified as human")
	}

	// 2. Mobile mTLS -> HUMAN (false).
	rMobile := httptest.NewRequest(http.MethodPost, "/api/agy/queue", nil)
	rMobile = rMobile.WithContext(context.WithValue(rMobile.Context(), relayDeviceCtxKey, RelayAuthContext{
		Transport:      RelayTransportMobileRelay,
		MobileDeviceFP: "fp-mobile",
	}))
	if isAgentOrPeerRequest(rMobile, uiNonces, nil, 0, "", nil) {
		t.Fatal("mobile mTLS request must be classified as human")
	}

	// 3. Public WebGateway -> HUMAN (false).
	rWebGW := httptest.NewRequest(http.MethodPost, "/api/agy/queue", nil)
	rWebGW = rWebGW.WithContext(context.WithValue(rWebGW.Context(), relayDeviceCtxKey, RelayAuthContext{
		Transport:    RelayTransportWeb,
		WebSessionID: "ws-1",
		GatewayFP:    "gw-1",
	}))
	if isAgentOrPeerRequest(rWebGW, uiNonces, nil, 0, "", nil) {
		t.Fatal("public WebGateway request must be classified as human")
	}

	// 4. Android LAN / Tailscale direct-connect using Bearer auth -> HUMAN (false).
	for _, remote := range []string{"192.168.1.55:44123", "100.67.50.10:44123"} {
		rAndroidLAN := httptest.NewRequest(http.MethodPost, "/api/agy/queue", nil)
		rAndroidLAN.RemoteAddr = remote
		rAndroidLAN.Header.Set("Authorization", "Bearer web-tok")
		if isAgentOrPeerRequest(rAndroidLAN, uiNonces, nil, 0, "", nil) {
			t.Fatalf("Android direct client from %s must stay human", remote)
		}
	}

	// 5. Loopback non-admin Bearer, X-IFlyTerm-Client(cli/peer-cli/mcp), explicit envelope, source_wt_pid/conv, propFedTurn -> AGENT (true).
	rLoopBearer := httptest.NewRequest(http.MethodPost, "/api/agy/queue", nil)
	rLoopBearer.RemoteAddr = "127.0.0.1:50002"
	rLoopBearer.Header.Set("Authorization", "Bearer web-tok")
	if !isAgentOrPeerRequest(rLoopBearer, uiNonces, nil, 0, "", nil) {
		t.Fatal("loopback non-human Bearer must route to peerMailbox")
	}
	for _, hdrVal := range []string{"cli", "peer-cli", "mcp"} {
		rHdr := httptest.NewRequest(http.MethodPost, "/api/agy/queue", nil)
		rHdr.Header.Set(peerClientHeaderKey, hdrVal)
		if !isAgentOrPeerRequest(rHdr, uiNonces, nil, 0, "", nil) {
			t.Fatalf("X-IFlyTerm-Client=%q must route to peerMailbox", hdrVal)
		}
	}
	if !isAgentOrPeerRequest(rDesktop, uiNonces, &PeerEnvelope{ReqID: "REQ-1-01", Kind: "req"}, 0, "", nil) {
		t.Fatal("explicit req.Envelope must route to peerMailbox")
	}
	if !isAgentOrPeerRequest(rDesktop, uiNonces, nil, 1234, "", nil) {
		t.Fatal("source_wt_pid>0 must route to peerMailbox")
	}
	if !isAgentOrPeerRequest(rDesktop, uiNonces, nil, 0, "src-conv-id", nil) {
		t.Fatal("explicit source_conversation_id must route to peerMailbox")
	}
	if !isAgentOrPeerRequest(rDesktop, uiNonces, nil, 0, "", &FedActiveTurnState{ReqID: "fed-1"}) {
		t.Fatal("propFedTurn must route to peerMailbox")
	}
}

func TestPeerMailbox_IsolationHumanPriorityGatesAndLegacyUpgradeCleanup(t *testing.T) {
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

	convID := "77777777-3333-4444-5555-666666666666"
	livePID := uint32(os.Getpid())
	startedAt := time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sfBytes, _ := json.Marshal(SessionFile{PID: livePID, StartedAt: startedAt})
	if err := os.WriteFile(filepath.Join(sessionsDir(), "peer-mb-live.json"), sfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// (5) Upgrade hygiene: pre-seed legacy agy-queues.json containing peer_queued:true + human item.
	legacyQueuePath := filepath.Join(stateRootDir(), "agy-queues.json")
	legacyJSON := `{
  "queues": {
    "conv:` + convID + `": [
      {"id": "peer:legacy-1", "text": "[ACK REQ-OLD-01] old peer msg", "created_at": 1700000000000, "peer_queued": true},
      {"id": "human-legacy-1", "text": "保留的人类历史排队消息", "created_at": 1700000000001}
    ]
  }
}`
	if err := os.WriteFile(legacyQueuePath, []byte(legacyJSON), 0o600); err != nil {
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
	var drained []string
	directSendPromptFn = func(pid uint32, text string, steer bool) error { return nil }
	queueSendPromptFn = func(pid uint32, text string, steer bool) error {
		sendMu.Lock()
		drained = append(drained, text)
		sendMu.Unlock()
		return nil
	}
	takeDrained := func() []string {
		sendMu.Lock()
		defer sendMu.Unlock()
		out := append([]string(nil), drained...)
		drained = nil
		return out
	}

	bgCtx, stopBG := context.WithCancel(t.Context())
	stopBG()
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(bgCtx, mux, func(http.ResponseWriter, *http.Request) bool { return true }, getTitle)
	uiNonces := newFedUINonceManager()
	uiNonces.SetWebToken("test-tok")
	uiSID := uiNonces.IssueBrowserSession()
	mgr.SetUINonces(uiNonces)
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		ConversationID:   convID,
		SessionStartedAt: startedAt,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})

	// Verify legacy peer_queued:true item was stripped on startup load while human item remained.
	loaded := mgr.queues.List(convID, livePID)
	if len(loaded) != 1 || loaded[0].ID != "human-legacy-1" {
		t.Fatalf("legacy loadLocked should strip peer_queued:true and keep human item, got %+v", loaded)
	}
	if rawDisk, err := os.ReadFile(legacyQueuePath); err == nil && strings.Contains(string(rawDisk), "peer:legacy-1") {
		t.Fatalf("legacy peer_queued item should be purged from agy-queues.json on load, got: %s", string(rawDisk))
	}
	mgr.queues.Clear(convID, livePID)

	// (1) Busy peer send enters peerMailbox, while GET /api/agy/queue, GET /api/agy/chat, PendingQueueCount are ALL 0!
	sendBody, _ := json.Marshal(map[string]any{
		"pid":                    livePID,
		"conversation_id":        convID,
		"source_conversation_id": "src-arch-conv",
		"text":                   "[ACK REQ-3e11-516] 收到",
		"envelope": map[string]any{
			"msg_id":        "mb-ack-516",
			"req_id":        "REQ-3e11-516",
			"kind":          "ack",
			"created_at_ms": time.Now().UnixMilli(),
			"ttl_sec":       600,
		},
	})
	reqPeer := httptest.NewRequest(http.MethodPost, "/api/agy/send", bytes.NewReader(sendBody))
	reqPeer.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
	recPeer := httptest.NewRecorder()
	mux.ServeHTTP(recPeer, reqPeer)
	if recPeer.Code != http.StatusOK {
		t.Fatalf("peer send failed: %d %s", recPeer.Code, recPeer.Body.String())
	}
	var peerResp map[string]any
	_ = json.Unmarshal(recPeer.Body.Bytes(), &peerResp)
	if peerResp["queued"] != true || peerResp["delivery_state"] != "QUEUED" {
		t.Fatalf("expected peer send QUEUED, got %+v", peerResp)
	}
	if mgr.peerMailbox.Count(convID, livePID) != 1 {
		t.Fatalf("expected peerMailbox count=1, got %d", mgr.peerMailbox.Count(convID, livePID))
	}
	if mgr.queues.CountReadOnly(convID, livePID) != 0 {
		t.Fatalf("human PendingQueueCount MUST be 0, got %d", mgr.queues.CountReadOnly(convID, livePID))
	}

	// GET /api/agy/queue -> 0 pending_count and empty queued_prompts.
	recQ := httptest.NewRecorder()
	mux.ServeHTTP(recQ, httptest.NewRequest(http.MethodGet, "/api/agy/queue?conversation_id="+convID+"&pid=0", nil))
	var qResp struct {
		QueuedPrompts []ServerQueuedPrompt `json:"queued_prompts"`
		PendingCount  int                  `json:"pending_count"`
	}
	_ = json.Unmarshal(recQ.Body.Bytes(), &qResp)
	if qResp.PendingCount != 0 || len(qResp.QueuedPrompts) != 0 {
		t.Fatalf("GET /api/agy/queue leaked peerMailbox items: %+v", qResp)
	}

	// GET /api/agy/chat -> queued_prompts empty, pending_queue_count=0.
	recChat := httptest.NewRecorder()
	mux.ServeHTTP(recChat, httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+convID, nil))
	var chatResp map[string]any
	_ = json.Unmarshal(recChat.Body.Bytes(), &chatResp)
	if qp, _ := chatResp["queued_prompts"].([]any); len(qp) != 0 {
		t.Fatalf("GET /api/agy/chat leaked peerMailbox items: %+v", qp)
	}
	if pc, _ := chatResp["pending_queue_count"].(float64); pc != 0 {
		t.Fatalf("GET /api/agy/chat pending_queue_count=%v, want 0", pc)
	}

	// POST /api/agy/queue by agent caller also diverts strictly into peerMailbox (never s.queues).
	agentQBody, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convID,
		"text":            "[NOTE] agent posted to /api/agy/queue",
	})
	reqAgentQ := httptest.NewRequest(http.MethodPost, "/api/agy/queue", bytes.NewReader(agentQBody))
	reqAgentQ.Header.Set(peerClientHeaderKey, "mcp")
	recAgentQ := httptest.NewRecorder()
	mux.ServeHTTP(recAgentQ, reqAgentQ)
	if recAgentQ.Code != http.StatusOK || mgr.queues.CountReadOnly(convID, livePID) != 0 || mgr.peerMailbox.Count(convID, livePID) != 2 {
		t.Fatalf("agent POST /api/agy/queue must divert to peerMailbox: code=%d human=%d mb=%d",
			recAgentQ.Code, mgr.queues.CountReadOnly(convID, livePID), mgr.peerMailbox.Count(convID, livePID))
	}

	// (2) Human typing "[REQ-1234-01] 请帮我看一下" via POST /api/agy/queue goes into HUMAN queue (zero false split!).
	humanBody, _ := json.Marshal(map[string]any{
		"pid":             livePID,
		"conversation_id": convID,
		"text":            "[REQ-1234-01] 人类手打测试消息",
	})
	reqHumanQ := httptest.NewRequest(http.MethodPost, "/api/agy/queue", bytes.NewReader(humanBody))
	reqHumanQ.RemoteAddr = "127.0.0.1:50009"
	reqHumanQ.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: uiSID})
	recHumanQ := httptest.NewRecorder()
	mux.ServeHTTP(recHumanQ, reqHumanQ)
	if recHumanQ.Code != http.StatusOK {
		t.Fatalf("human POST /api/agy/queue failed: %d %s", recHumanQ.Code, recHumanQ.Body.String())
	}
	if list := mgr.queues.List(convID, livePID); len(list) != 1 || list[0].PeerQueued || list[0].Text != "[REQ-1234-01] 人类手打测试消息" {
		t.Fatalf("human [REQ-1234-01] must stay in human queue, got %+v", list)
	}

	// (3) DELETE /api/agy/queue?clear_all=1 clears ONLY human queue, never peerMailbox!
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/agy/queue?conversation_id="+convID+"&clear_all=1", nil)
	reqDel.RemoteAddr = "127.0.0.1:50009"
	reqDel.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: uiSID})
	recDel := httptest.NewRecorder()
	mux.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK || mgr.queues.CountReadOnly(convID, livePID) != 0 || mgr.peerMailbox.Count(convID, livePID) != 2 {
		t.Fatalf("clear_all must only clear human queue, preserve peerMailbox: code=%d human=%d mb=%d",
			recDel.Code, mgr.queues.CountReadOnly(convID, livePID), mgr.peerMailbox.Count(convID, livePID))
	}

	// Re-enqueue a human message to verify strict HUMAN-FIRST drain priority over peerMailbox!
	if _, _, err := mgr.queues.Enqueue(convID, livePID, "人类优先消息", "h-prio-1"); err != nil {
		t.Fatal(err)
	}

	// (4) Gate checks: authPrompts, pendingQuestion, and VoiceReadOnlyLock with active subagent MUST block peerMailbox drain!
	setTitle("")
	nowISO := time.Now().UTC().Format(time.RFC3339)
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"准备"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"已就绪"}`,
	}, time.Now())

	// 4a. authPrompts blocks drain.
	mgr.authPrompts.OpenBrokerEvent(livePID, PendingAuthPrompt{Kind: "pty_secret", Title: "Password"})
	if n := mgr.queues.DrainOnce(mgr, getTitle); n != 0 {
		t.Fatalf("authPrompts must block drain, got %d", n)
	}
	mgr.authPrompts.ClearBrokerEvent(livePID)

	// 4b. pendingQuestion blocks drain.
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"提问"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"选哪个？","options":["A","B"]}]}}]}`,
	}, time.Now())
	if n := mgr.queues.DrainOnce(mgr, getTitle); n != 0 {
		t.Fatalf("pendingQuestion must block drain, got %d", n)
	}

	// Restore clean idle transcript with active background subagent + VoiceReadOnlyTurn -> blocks drain!
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"后台子代理"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo hi"}}]}`,
		`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"` + nowISO + `","content":"Tool is running as a background task with task id: ` + convID + `/task-1\nTask Description: bg"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"主会话空闲"}`,
	}, time.Now())
	if err := WriteVoiceReadOnlyTurn(VoiceReadOnlyTurnState{WTPID: livePID, ConversationID: convID, AllowedRoots: []string{tmp}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ClearVoiceReadOnlyTurn(livePID) })
	if n := mgr.queues.DrainOnce(mgr, getTitle); n != 0 {
		t.Fatalf("VoiceReadOnlyLock with running bg task must block drain, got %d", n)
	}

	// Switch to completely clean idle transcript (rs=0, rt=0) while VoiceReadOnlyTurn is still active:
	// First drain MUST pop the HUMAN message first!
	writeTestAgyTranscript(t, convID, []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"` + nowISO + `","content":"完成"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowISO + `","content":"完成"}`,
	}, time.Now())
	if n := mgr.queues.DrainOnce(mgr, getTitle); n != 1 {
		t.Fatalf("expected human item drained first, got %d", n)
	}
	if got := takeDrained(); len(got) != 1 || !strings.Contains(got[0], "人类优先消息") {
		t.Fatalf("expected human message first, got %+v", got)
	}
	// Re-arm VoiceReadOnlyTurn and clear cooldown + human active prompt, then drain peerMailbox:
	// peerMailbox item MUST drain cleanly, MUST NOT clear VoiceReadOnlyTurn, and MUST NOT populate human in_progress!
	if err := WriteVoiceReadOnlyTurn(VoiceReadOnlyTurnState{WTPID: livePID, ConversationID: convID, AllowedRoots: []string{tmp}}); err != nil {
		t.Fatal(err)
	}
	mgr.queues.ClearActivePrompt(convID, livePID)
	mgr.queues.mu.Lock()
	delete(mgr.queues.dispatch, "conv:"+convID)
	mgr.queues.mu.Unlock()

	if n := mgr.queues.DrainOnce(mgr, getTitle); n != 1 {
		t.Fatalf("expected first peerMailbox item drained after human queue empty, got %d", n)
	}
	if got := takeDrained(); len(got) != 1 || !strings.Contains(got[0], "[ACK REQ-3e11-516]") {
		t.Fatalf("expected FIFO first peerMailbox item, got %+v", got)
	}
	if ro, err := ReadVoiceReadOnlyTurn(livePID); err != nil || ro == nil {
		t.Fatalf("peerMailbox drain MUST NOT clear active VoiceReadOnlyTurn: ro=%+v err=%v", ro, err)
	}
	if st := mgr.queues.BuildStatusReadOnly(convID, livePID, stateRunning, "", nil); st.InProgress != nil {
		t.Fatalf("peerMailbox drain MUST NOT pollute human queue in_progress, got %+v", st.InProgress)
	}

	// Roundtable /stop precise cancellation removes ONLY matching req_id from peerMailbox.
	rtMgr := newRoundtableManager(filepath.Join(tmp, "rt.json"), mgr, getTitle)
	seat := RoundtableSeat{SeatID: "s1", ConversationID: convID, WTPID: livePID}
	_, _, _, _ = mgr.peerMailbox.Enqueue(convID, livePID, "[RT-DEMO-R1-S1] round 1", "", &PeerEnvelope{ReqID: "RT-DEMO-R1-S1", Kind: "req"}, nil)
	if removed := rtMgr.removeQueuedPromptByReqID(seat, "RT-DEMO-R1-S1"); removed != 1 {
		t.Fatalf("expected roundtable removeQueuedPromptByReqID to cancel 1 mailbox item, got %d", removed)
	}
	if mgr.peerMailbox.Count(convID, livePID) != 1 {
		t.Fatalf("expected unrelated peerMailbox item preserved, got count=%d", mgr.peerMailbox.Count(convID, livePID))
	}
}

func TestPeerMailbox_RoundtableStopAndConvergeCancelMailboxPrompts(t *testing.T) {
	tmp := t.TempDir()
	mgr := newAgyManager()
	// Intentionally leave mgr.queues == nil first to verify cancelQueuedRoundtablePrompts
	// still purges peerMailbox even when human queues store is nil.
	convID := "abababab-1111-2222-3333-444444444444"
	const seatPID uint32 = 4242

	rtMgr := newRoundtableManager(filepath.Join(tmp, "rt-stop-converge.json"), mgr, func(uint32) string { return "" })
	rtMgr.summarizeFn = func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
		return buildRuleFallbackSummaryCard(rt), nil
	}

	seat := RoundtableSeat{SeatID: "s1", Alias: "席位1", ConversationID: convID, WTPID: seatPID, State: roundtableSeatPending}
	rtStopID := "rt_stopdemo"
	stopPrefix := roundtableReqPrefix(rtStopID)
	rtMgr.mu.Lock()
	rtMgr.items[rtStopID] = &CollabRoundtable{
		RoundtableID: rtStopID,
		Topic:        "急停清信箱测试",
		Status:       roundtableStatusRunning,
		CurrentRound: 1,
		Seats:        []RoundtableSeat{seat},
	}
	rtMgr.mu.Unlock()

	mb := mgr.getPeerMailbox()
	if _, _, _, err := mb.Enqueue(convID, seatPID, "["+stopPrefix+"R1-S1] round 1", "", &PeerEnvelope{ReqID: stopPrefix + "R1-S1", Kind: "req"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := mb.Enqueue(convID, seatPID, "["+stopPrefix+"R2-S1] round 2 body-only tag", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := mb.Enqueue(convID, seatPID, "[REQ-UNRELATED-01] keep me", "", &PeerEnvelope{ReqID: "REQ-UNRELATED-01", Kind: "req"}, nil); err != nil {
		t.Fatal(err)
	}

	_, cancelledQueued, _, status, _, msg := rtMgr.Stop(rtStopID, false)
	if status != http.StatusOK {
		t.Fatalf("Stop failed: status=%d msg=%s", status, msg)
	}
	if cancelledQueued != 2 {
		t.Fatalf("expected Stop to cancel 2 peerMailbox roundtable items, got %d", cancelledQueued)
	}
	if mb.Count(convID, seatPID) != 1 {
		t.Fatalf("expected 1 unrelated peerMailbox item left after Stop, got %d", mb.Count(convID, seatPID))
	}

	// Now verify Converge ALSO purges matching [RT-...] items from peerMailbox (and human queue compat).
	mgr.queues = newAgyQueueStore(filepath.Join(tmp, "queues.json"))
	rtConvID := "rt_convdemo"
	convPrefix := roundtableReqPrefix(rtConvID)
	rtMgr.mu.Lock()
	rtMgr.items[rtConvID] = &CollabRoundtable{
		RoundtableID: rtConvID,
		Topic:        "收敛清信箱测试",
		Status:       roundtableStatusRunning,
		CurrentRound: 1,
		Seats:        []RoundtableSeat{seat},
	}
	rtMgr.mu.Unlock()

	if _, _, _, err := mb.Enqueue(convID, seatPID, "["+convPrefix+"R1-S1] converge cancel me", "", &PeerEnvelope{ReqID: convPrefix + "R1-S1", Kind: "req"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := mb.Enqueue("", seatPID, "["+convPrefix+"R1-S2] pid-only cancel me", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.queues.Enqueue(convID, seatPID, "["+convPrefix+"R1-LEGACY] legacy queue item", ""); err != nil {
		t.Fatal(err)
	}

	_, status, _, msg = rtMgr.Converge(t.Context(), rtConvID)
	if status != http.StatusOK {
		t.Fatalf("Converge failed: status=%d msg=%s", status, msg)
	}
	if mb.Count(convID, seatPID) != 1 {
		t.Fatalf("expected Converge to purge all matching peerMailbox items leaving 1 unrelated, got %d", mb.Count(convID, seatPID))
	}
	if mgr.queues.CountReadOnly(convID, seatPID) != 0 {
		t.Fatalf("expected Converge legacy human queue compat cleanup, got %d", mgr.queues.CountReadOnly(convID, seatPID))
	}
}

func TestPeerMailbox_ClientMsgIDFallbackDedup(t *testing.T) {
	mb := newPeerMailbox()
	convID := "cdcdcdcd-1111-2222-3333-444444444444"
	const pid uint32 = 5151

	item1, pos1, dup1, err1 := mb.EnqueueWithClientMsgID(convID, pid, "no-envelope retryable peer msg", "", nil, nil, "cm-peer-fallback-01")
	if err1 != nil || dup1 || pos1 != 1 {
		t.Fatalf("first enqueue failed: pos=%d dup=%v err=%v", pos1, dup1, err1)
	}
	if item1.ID != "peer:cm:cm-peer-fallback-01" {
		t.Fatalf("expected client_msg_id fallback item ID, got %q", item1.ID)
	}
	item2, pos2, dup2, err2 := mb.EnqueueWithClientMsgID(convID, pid, "no-envelope retryable peer msg", "", nil, nil, "cm-peer-fallback-01")
	if err2 != nil || dup2 || pos2 != 1 || item2.ID != item1.ID {
		t.Fatalf("duplicate client_msg_id enqueue should collapse to existing item: item2=%+v pos=%d dup=%v err=%v", item2, pos2, dup2, err2)
	}
	if mb.Count(convID, pid) != 1 {
		t.Fatalf("expected mailbox count=1 after client_msg_id dedup, got %d", mb.Count(convID, pid))
	}
}
