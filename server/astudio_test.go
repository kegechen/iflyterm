package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func makeTestHS256JWT(uid string, iat, exp int64) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payBytes, _ := json.Marshal(map[string]any{
		"uid": uid,
		"iat": iat,
		"exp": exp,
	})
	pay := base64.RawURLEncoding.EncodeToString(payBytes)
	sig := base64.RawURLEncoding.EncodeToString([]byte("test-signature-bytes"))
	return hdr + "." + pay + "." + sig
}

func TestParseAStudioDeviceID(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"device-00000000-0000-4000-8000-000000000001", "device-00000000-0000-4000-8000-000000000001", true},
		{"https://astudio.xf-yun.com/r/device-00000000-0000-4000-8000-000000000001/", "device-00000000-0000-4000-8000-000000000001", true},
		{"https://astudio.xf-yun.com/r/device-abc_123", "device-abc_123", true},
		{"https://astudio.xf-yun.com/other/device-abc", "", false},
		{"", "", false},
		{"bad id with spaces", "", false},
	}
	for _, tc := range cases {
		got, err := parseAStudioDeviceID(tc.in)
		if tc.ok {
			if err != nil || got != tc.want {
				t.Fatalf("parseAStudioDeviceID(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
			}
		} else if err == nil {
			t.Fatalf("parseAStudioDeviceID(%q) expected error, got %q", tc.in, got)
		}
	}
}

func TestParseAStudioBearerJWT(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	valid := makeTestHS256JWT("u-12345", now.Unix()-60, now.Unix()+3600)
	uid, exp, err := parseAStudioBearerJWT(valid, "u-12345", now)
	if err != nil || uid != "u-12345" || exp != now.Unix()+3600 {
		t.Fatalf("unexpected valid JWT result: uid=%q exp=%d err=%v", uid, exp, err)
	}
	if _, _, err := parseAStudioBearerJWT(valid, "u-other", now); err == nil {
		t.Fatal("expected uid mismatch error")
	}
	expired := makeTestHS256JWT("u-12345", now.Unix()-3600, now.Unix()-10)
	if _, _, err := parseAStudioBearerJWT(expired, "u-12345", now); err == nil {
		t.Fatal("expected expired JWT error")
	}
}

func TestAStudioWechatLoginAndMockCrossDispatchE2E(t *testing.T) {
	var mu sync.Mutex
	var pollCount int
	var sentMessages []string
	var interruptedTurns []string
	var approvalDecisions []map[string]any
	var userInputAnswers []map[string]any

	now := time.Now()
	testJWT := makeTestHS256JWT("uid-999", now.Unix()-30, now.Unix()+3600)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SSOService/wx/scanlogin/qrcode":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": srv.URL + "/mock-qr.png",
			})
			return
		case "/SSOService/wx/scanlogin/uids":
			mu.Lock()
			pollCount++
			c := pollCount
			mu.Unlock()
			if c == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": -1})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"headimgurl": "https://example.com/avatar.png",
					"infoList": []map[string]any{{
						"uid":          "acc-999",
						"ssoSessionId": "sso-secret-xyz",
						"username":     "Tester",
					}},
				},
			})
			return
		case "/xingchen-studio/userInfo":
			if !strings.Contains(r.Header.Get("Cookie"), "ssoSessionId=sso-secret-xyz") {
				http.Error(w, "missing cookie", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"flag": true,
				"code": 0,
				"data": map[string]any{
					"uid": "uid-999",
					"userInfo": map[string]any{
						"uid":      "uid-999",
						"nickname": "AStudioTester",
						"mobile":   "13800138000",
					},
				},
			})
			return
		case "/xingchen-studio/auth/bearer-token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"flag": true,
				"code": 0,
				"data": map[string]any{
					"modelBearerToken": testJWT,
				},
			})
			return
		case "/v1/astudio-cross-dispatch/devices/register":
			if r.Header.Get("Origin") == "" || r.Header.Get("Referer") == "" {
				http.Error(w, "403 Forbidden", http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"device_id": "device-visitor-01"},
			})
			return
		case "/v1/astudio-cross-dispatch/devices/query":
			if r.Header.Get("Origin") == "" || r.Header.Get("Referer") == "" {
				http.Error(w, "403 Forbidden", http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"page":      1,
					"page_size": 100,
					"total":     1,
					"devices": []map[string]any{{
						"device_id":      "device-desktop-01",
						"device_type":    "desktop",
						"name":           "MyWorkstation",
						"online":         true,
						"remote_enabled": true,
					}},
				},
			})
			return
		case "/v1/astudio-lb/route-tokens":
			if r.Header.Get("Origin") == "" || r.Header.Get("Referer") == "" {
				http.Error(w, "403 Forbidden", http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"route_token": "rt-001"},
			})
			return
		case "/v1/astudio-cross-dispatch/channel":
			if r.Header.Get("Origin") == "" {
				http.Error(w, "403 Forbidden", http.StatusForbidden)
				return
			}
			q := r.URL.Query()
			if q.Get("role") != "visitor" || q.Get("target_device_id") != "device-desktop-01" || q.Get("route_token") != "rt-001" {
				http.Error(w, "bad ws query", http.StatusBadRequest)
				return
			}
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close(websocket.StatusNormalClosure, "")

			writeJSON := func(v any) {
				b, _ := json.Marshal(v)
				_ = conn.Write(r.Context(), websocket.MessageText, b)
			}

			// Send admission device.status notification.
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"method":  "device.status",
				"params": map[string]any{
					"target_device_id": "device-desktop-01",
					"online":           true,
				},
			})

			for {
				_, raw, err := conn.Read(r.Context())
				if err != nil {
					return
				}
				var req struct {
					ID     string         `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if json.Unmarshal(raw, &req) != nil {
					continue
				}
				switch req.Method {
				case "project.list":
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result": map[string]any{
							"projects": []map[string]any{{
								"id":             "proj-1",
								"title":          "DemoRepo",
								"workspace_root": `D:\src\demo`,
							}},
						},
					})
				case "session.list":
					scope, _ := req.Params["scope"].(string)
					if scope == "daily" {
						writeJSON(map[string]any{
							"jsonrpc": "2.0",
							"id":      req.ID,
							"result": map[string]any{
								"sessions": []map[string]any{},
							},
						})
					} else {
						writeJSON(map[string]any{
							"jsonrpc": "2.0",
							"id":      req.ID,
							"result": map[string]any{
								"sessions": []map[string]any{{
									"id":                    "thread-demo-1001",
									"project_id":            "proj-1",
									"project_title":         "DemoRepo",
									"title":                 "修复登录异常",
									"updated_at":            "2026-12-30T07:00:00Z",
									"has_pending_approvals": false,
									"latest_turn": map[string]any{
										"turn_id": "turn-1",
										"state":   "running",
									},
								}},
							},
						})
					}
				case "session.subscribe":
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result":  map[string]any{"subscription_id": "sub-1"},
					})
					// Push initial snapshot + live reply delta + waiting approval.
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session.snapshot",
						"params": map[string]any{
							"subscription_id": "sub-1",
							"session_id":      "thread-demo-1001",
							"snapshot": map[string]any{
								"active_turn": map[string]any{
									"turn_id": "turn-1",
									"state":   "running",
								},
								"turns": []map[string]any{{
									"turn_id": "turn-1",
									"state":   "running",
									"messages": []map[string]any{
										{"id": "u-1", "role": "user", "text": "帮我看下登录报错"},
										{"id": "assistant:a-1", "role": "assistant", "text": "正在分析", "streaming": true},
									},
									"activities": []map[string]any{{
										"id":   "act-1",
										"kind": "tool.completed",
										"payload": map[string]any{
											"toolName": "read_file",
											"summary":  "读取 auth.go",
											"status":   "completed",
										},
									}},
								}},
								"waiting_items": []map[string]any{{
									"waiting_item_id":      "wait-appr-1",
									"kind":                 "approval",
									"turn_id":              "turn-1",
									"lifecycle_generation": "gen-1",
									"title":                "执行测试命令",
									"command":              "go test ./...",
									"options": []map[string]any{
										{"option_id": "opt-once", "label": "Approve once", "decision": "accept"},
										{"option_id": "opt-deny", "label": "Decline", "decision": "decline"},
									},
								}},
							},
						},
					})
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session.frames",
						"params": map[string]any{
							"subscription_id": "sub-1",
							"session_id":      "thread-demo-1001",
							"message_id":      "assistant:a-1",
							"turn_id":         "turn-1",
							"frames": []map[string]any{{
								"sequence": 1,
								"event": map[string]any{
									"eventId": "ev-1",
									"type":    "content.delta",
									"turnId":  "turn-1",
									"payload": map[string]any{
										"streamKind": "assistant_text",
										"delta":      "正在分析并定位到根因。",
									},
								},
							}},
						},
					})
				case "turn.list":
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result": map[string]any{
							"turns": []map[string]any{{
								"turn_id": "turn-1",
								"state":   "running",
								"messages": []map[string]any{
									{"id": "u-1", "role": "user", "text": "帮我看下登录报错"},
									{"id": "assistant:a-1", "role": "assistant", "text": "正在分析", "streaming": true},
								},
							}},
						},
					})
				case "message.send":
					msgObj, _ := req.Params["message"].(map[string]any)
					_, hasAtt := msgObj["attachments"].([]any)
					_, hasSess := req.Params["session_id"]
					_, hasProj := req.Params["project_id"]
					if !hasAtt || (hasSess && hasProj) {
						writeJSON(map[string]any{
							"jsonrpc": "2.0",
							"id":      req.ID,
							"error":   map[string]any{"code": 11004, "message": "Invalid params"},
						})
						continue
					}
					txt, _ := msgObj["text"].(string)
					mu.Lock()
					sentMessages = append(sentMessages, txt)
					mu.Unlock()
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result": map[string]any{
							"request_id": req.Params["request_id"],
							"session_id": "thread-demo-1001",
							"message_id": msgObj["message_id"],
						},
					})
				case "turn.interrupt":
					tid, _ := req.Params["turn_id"].(string)
					mu.Lock()
					interruptedTurns = append(interruptedTurns, tid)
					mu.Unlock()
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result":  map[string]any{"request_id": req.Params["request_id"]},
					})
				case "approval.respond":
					mu.Lock()
					approvalDecisions = append(approvalDecisions, req.Params)
					mu.Unlock()
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result":  map[string]any{"request_id": req.Params["request_id"]},
					})
				case "user-input.respond":
					mu.Lock()
					userInputAnswers = append(userInputAnswers, req.Params)
					mu.Unlock()
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result":  map[string]any{"request_id": req.Params["request_id"]},
					})
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	authPath := filepath.Join(t.TempDir(), "astudio-auth.json")
	store := newAStudioAuthStore(authPath)
	store.wechatSSOBase = srv.URL + "/"
	store.authBase = srv.URL + "/xingchen-studio/"
	store.dispatchAPIBase = srv.URL
	store.allowTestQRHost = true

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. WeChat QR login flow
	qr, err := store.CreateWechatQR(ctx)
	if err != nil || qr.FD == "" || qr.ImageURL == "" {
		t.Fatalf("CreateWechatQR failed: qr=%+v err=%v", qr, err)
	}
	p1, err := store.PollWechatQR(ctx, qr.FD, "")
	if err != nil || p1.Status != "pending" {
		t.Fatalf("expected pending on first poll, got %+v err=%v", p1, err)
	}
	p2, err := store.PollWechatQR(ctx, qr.FD, "")
	if err != nil || p2.Status != "authenticated" {
		t.Fatalf("expected authenticated on second poll, got %+v err=%v", p2, err)
	}
	if store.TargetDeviceID() != "device-desktop-01" {
		t.Fatalf("expected auto-selected desktop device, got %q", store.TargetDeviceID())
	}

	// 2. Start astudioManager and wait for catalog load
	mgr := newAStudioManager(store, nil)
	mgr.Start(ctx)
	defer mgr.Stop()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tabs, _ := mgr.ListTabsAndConversations()
		if len(tabs) == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	tabs, convs := mgr.ListTabsAndConversations()
	if len(tabs) != 1 || len(convs) != 1 {
		t.Fatalf("expected 1 AStudio tab and conv, got tabs=%d convs=%d", len(tabs), len(convs))
	}
	if tabs[0].Provider != providerAStudio || tabs[0].ConversationID != "astudio:thread-demo-1001" {
		t.Fatalf("unexpected tab summary: %+v", tabs[0])
	}
	if !isAStudioVirtualPID(tabs[0].WTPID) {
		t.Fatalf("expected virtual PID in AStudio range, got %d", tabs[0].WTPID)
	}

	// 3. Subscribe and verify streaming delta + tool call + pending approval question
	if err := mgr.EnsureSessionLoaded(ctx, "thread-demo-1001"); err != nil {
		t.Fatalf("EnsureSessionLoaded failed: %v", err)
	}
	waitStream := time.Now().Add(3 * time.Second)
	var ct cachedTranscript
	var pq *AgyPendingQuestion
	for time.Now().Before(waitStream) {
		ct, pq, _, err = mgr.GetTranscript("thread-demo-1001")
		if err == nil && len(ct.items) >= 2 && strings.Contains(ct.items[1].Content, "定位到根因") && pq != nil {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(ct.items) < 2 || !strings.Contains(ct.items[1].Content, "定位到根因") {
		t.Fatalf("expected streamed assistant delta, got items=%+v", ct.items)
	}
	if len(ct.items[1].Tools) != 1 || ct.items[1].Tools[0].Name != "read_file" {
		t.Fatalf("expected read_file tool card, got %+v", ct.items[1].Tools)
	}
	if ct.runState != stateNeedsReview || ct.stateReason != "approval" {
		t.Fatalf("expected needs_review/approval, got %q/%q", ct.runState, ct.stateReason)
	}
	if pq == nil || len(pq.Questions) != 1 || len(pq.Questions[0].Options) != 2 || pq.Questions[0].Options[0] != "允许一次" {
		t.Fatalf("unexpected approval pending question: %+v", pq)
	}

	// 4. Respond to approval
	if err := mgr.AnswerWaiting(ctx, "thread-demo-1001", []agyAnswerItem{{SelectedIndices: []int{0}}}); err != nil {
		t.Fatalf("AnswerWaiting approval failed: %v", err)
	}
	mu.Lock()
	if len(approvalDecisions) != 1 || approvalDecisions[0]["decision"] != "accept" || approvalDecisions[0]["option_id"] != "opt-once" || approvalDecisions[0]["client_kind"] != "web" {
		mu.Unlock()
		t.Fatalf("unexpected approval.respond params: %+v", approvalDecisions)
	}
	if reqID, _ := approvalDecisions[0]["request_id"].(string); len(reqID) != 32 {
		mu.Unlock()
		t.Fatalf("expected 32-hex approval request_id, got %q", reqID)
	}
	mu.Unlock()

	// 5. Send message (passing both rawID and projectID to verify session_id/project_id mutual exclusion) & interrupt turn
	if _, err := mgr.SendMessage(ctx, "thread-demo-1001", "proj-1", "继续修复并跑单测"); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}
	if err := mgr.SendControl(ctx, "thread-demo-1001", "ctrl_c"); err != nil {
		t.Fatalf("SendControl ctrl_c interrupt failed: %v", err)
	}
	mu.Lock()
	if len(sentMessages) != 1 || sentMessages[0] != "继续修复并跑单测" {
		mu.Unlock()
		t.Fatalf("unexpected sentMessages: %+v", sentMessages)
	}
	if len(interruptedTurns) != 1 || interruptedTurns[0] != "turn-1" {
		mu.Unlock()
		t.Fatalf("unexpected interruptedTurns: %+v", interruptedTurns)
	}
	mu.Unlock()

	// 6. Test user-input waiting item answer serialization (ProviderUserInputAnswers: string / []string)
	mgr.mu.Lock()
	mgr.sessions["thread-demo-1001"].WaitingItems = []astudioWaitingItemWire{{
		WaitingItemID: "wait-ui-1",
		Kind:          "user-input",
		TurnID:        "turn-1",
		Questions: []astudioUserInputQuestionWire{
			{ID: "q1", Question: "选择环境", Multiple: false, Options: []astudioUserInputOptionWire{{Value: "prod", Label: "生产环境"}}},
			{ID: "q2", Question: "选择模块", Multiple: true, Options: []astudioUserInputOptionWire{{Value: "web", Label: "Web"}, {Value: "app", Label: "App"}}},
		},
	}}
	mgr.mu.Unlock()

	if err := mgr.AnswerWaiting(ctx, "thread-demo-1001", []agyAnswerItem{
		{SelectedIndices: []int{0}},
		{SelectedIndices: []int{0, 1}},
	}); err != nil {
		t.Fatalf("AnswerWaiting user-input failed: %v", err)
	}
	mu.Lock()
	if len(userInputAnswers) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 user-input.respond call, got %d", len(userInputAnswers))
	}
	ansObj, _ := userInputAnswers[0]["answers"].(map[string]any)
	if ansObj["q1"] != "prod" {
		mu.Unlock()
		t.Fatalf("expected q1=prod, got %#v", ansObj["q1"])
	}
	q2Arr, _ := ansObj["q2"].([]any)
	if len(q2Arr) != 2 || q2Arr[0] != "web" || q2Arr[1] != "app" {
		mu.Unlock()
		t.Fatalf("expected q2=[web, app], got %#v", ansObj["q2"])
	}
	mu.Unlock()
}

func TestAStudioSplitConvIDAndHTTPRoutes(t *testing.T) {
	prov, raw := splitConvID("astudio:thread-abc-123456")
	if prov != providerAStudio || raw != "thread-abc-123456" {
		t.Fatalf("splitConvID returned (%q, %q)", prov, raw)
	}
	if !isValidMultiConvID("astudio:thread-abc-123456") {
		t.Fatal("expected astudio convID to be valid")
	}

	store := newAStudioAuthStore(filepath.Join(t.TempDir(), "astudio-auth.json"))
	am := newAStudioManager(store, nil)
	roles := newAgyRoleStore(filepath.Join(t.TempDir(), "agy-roles.json"))
	mux := http.NewServeMux()
	registerAStudioRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true }, am, roles)

	// 1. Select target device via full remote control URL
	reqBody := strings.NewReader(`{"remote_url":"https://astudio.xf-yun.com/r/device-00000000-0000-4000-8000-000000000002/"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/astudio/select-device", reqBody)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("select-device expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Verify sanitized status response never leaks credentials
	req2 := httptest.NewRequest(http.MethodGet, "/api/astudio/status", nil)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("status expected 200, got %d", rec2.Code)
	}
	var sum AStudioStatusSummary
	if err := json.Unmarshal(rec2.Body.Bytes(), &sum); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if sum.TargetDeviceID != "device-00000000-0000-4000-8000-000000000002" || sum.SignedIn {
		t.Fatalf("unexpected status summary: %+v", sum)
	}

	// 3. Seed a cached session and verify switching target device clears sessions & virtual PIDs
	am.mu.Lock()
	am.sessions["thread-old-1"] = &astudioSessionCache{
		Summary: astudioSessionSummaryWire{ID: "thread-old-1", Title: "旧设备对话"},
		Replies: make(map[string]*astudioReplyStreamState),
	}
	oldVPID := am.virtualPIDForSessionLocked("thread-old-1")
	am.mu.Unlock()
	if am.SessionIDForVirtualPID(oldVPID) != "thread-old-1" {
		t.Fatalf("expected virtual PID mapped to thread-old-1")
	}

	reqSwitch := httptest.NewRequest(http.MethodPost, "/api/astudio/select-device", strings.NewReader(`{"device_id":"device-00000000-0000-4000-8000-000000000003"}`))
	recSwitch := httptest.NewRecorder()
	mux.ServeHTTP(recSwitch, reqSwitch)
	if recSwitch.Code != http.StatusOK {
		t.Fatalf("select-device switch expected 200, got %d", recSwitch.Code)
	}
	if am.SessionIDForVirtualPID(oldVPID) != "" {
		t.Fatalf("expected virtual PID map cleared on device switch")
	}
}

func TestAStudioErrorSanitization(t *testing.T) {
	rawURL := "wss://astudio.xf-yun.com/v1/astudio-cross-dispatch/channel?role=visitor&authorization=QmVhcmVyIHNlY3JldC1qd3Q=&route_token=rt-super-secret"
	uerr := &http.ProtocolError{ErrorString: "dial failed"}
	wrapped := sanitizeAStudioURLError("AStudio WS dial failed", &url.Error{Op: "Get", URL: rawURL, Err: uerr})
	msg := wrapped.Error()
	if strings.Contains(msg, "QmVhcmVy") || strings.Contains(msg, "rt-super-secret") {
		t.Fatalf("sanitized error leaked secret query params: %q", msg)
	}
	if !strings.Contains(msg, "/v1/astudio-cross-dispatch/channel") {
		t.Fatalf("expected path preserved in sanitized error, got %q", msg)
	}

	textSan := sanitizeAStudioErrorText("failed url?authorization=SECRET1&route_token=SECRET2 Header: Bearer eyJhbGciOiJIUzI1NiJ9.secret.sig ok")
	if strings.Contains(textSan, "SECRET1") || strings.Contains(textSan, "SECRET2") || strings.Contains(textSan, "eyJhbGciOiJIUzI1NiJ9") {
		t.Fatalf("sanitizeAStudioErrorText leaked secrets: %q", textSan)
	}
	if !strings.Contains(textSan, "Bearer [REDACTED]") {
		t.Fatalf("expected Bearer token redaction, got %q", textSan)
	}
}

func TestAStudio401AutoRefreshAndApprovalSafety(t *testing.T) {
	now := time.Now()
	staleJWT := makeTestHS256JWT("uid-401", now.Unix()-30, now.Unix()+3600)
	freshJWT := makeTestHS256JWT("uid-401", now.Unix()-10, now.Unix()+7200)
	var refreshCalls int
	var queryCalls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/xingchen-studio/auth/bearer-token":
			refreshCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"flag": true,
				"code": 0,
				"data": map[string]any{"modelBearerToken": freshJWT},
			})
		case "/v1/astudio-cross-dispatch/devices/query":
			queryCalls++
			if r.Header.Get("Authorization") == "Bearer "+staleJWT {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"page":      1,
					"page_size": 100,
					"total":     1,
					"devices": []map[string]any{{
						"device_id":      "device-desktop-401",
						"device_type":    "desktop",
						"name":           "RefreshedHost",
						"online":         true,
						"remote_enabled": true,
					}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := newAStudioAuthStore(filepath.Join(t.TempDir(), "astudio-auth.json"))
	store.authBase = srv.URL + "/xingchen-studio/"
	store.dispatchAPIBase = srv.URL
	store.state = astudioAuthDisk{
		AccountID:        "acc-401",
		UID:              "uid-401",
		SSOSessionID:     "sso-401",
		Token:            "sso-401",
		ModelBearerToken: staleJWT,
		BearerExpiresAt:  now.Unix() + 3600,
	}

	ctx := context.Background()
	devs, err := store.QueryDesktopDevices(ctx)
	if err != nil || len(devs) != 1 || devs[0].DeviceID != "device-desktop-401" {
		t.Fatalf("expected 401 refresh retry to succeed, devs=%+v err=%v", devs, err)
	}
	if refreshCalls != 1 || queryCalls != 2 {
		t.Fatalf("expected 1 refresh and 2 queries, got refresh=%d query=%d", refreshCalls, queryCalls)
	}

	// Verify AnswerWaiting rejects empty/out-of-range/unmatched approval answers instead of defaulting to accept.
	mgr := newAStudioManager(store, nil)
	mgr.mu.Lock()
	mgr.ws = &astudioWSClient{done: make(chan struct{})}
	mgr.desktopOnline = true
	mgr.sessions["thread-appr-safety"] = &astudioSessionCache{
		Summary: astudioSessionSummaryWire{ID: "thread-appr-safety"},
		WaitingItems: []astudioWaitingItemWire{{
			WaitingItemID: "wait-safe-1",
			Kind:          "approval",
			TurnID:        "turn-1",
			Title:         "Dangerous command",
			Options: []astudioApprovalOptionWire{
				{OptionID: "opt-1", Label: "Approve once", Decision: "accept"},
				{OptionID: "opt-2", Label: "Decline", Decision: "decline"},
			},
		}},
		Replies: make(map[string]*astudioReplyStreamState),
	}
	mgr.mu.Unlock()

	if err := mgr.AnswerWaiting(ctx, "thread-appr-safety", nil); err == nil {
		t.Fatal("expected error for empty approval answer")
	}
	if err := mgr.AnswerWaiting(ctx, "thread-appr-safety", []agyAnswerItem{{SelectedIndices: []int{99}}}); err == nil {
		t.Fatal("expected error for out-of-range approval index")
	}
	if err := mgr.AnswerWaiting(ctx, "thread-appr-safety", []agyAnswerItem{{UseOther: true, OtherText: "unknown"}}); err == nil {
		t.Fatal("expected error for unmatched approval text")
	}
}

func TestAStudioRoleShortCodeAndModelSelectionE2E(t *testing.T) {
	// 1. Short code and matchPeerTarget must strip "thread-" prefix so AStudio sessions never collide on #thre.
	if got := peerShortCode("astudio:thread-91a4b2c1-0000-4000-8000-000000000001"); got != "91a4" {
		t.Fatalf("peerShortCode expected 91a4, got %q", got)
	}
	if got := shortCodePrefix("astudio:thread-7c3d9999-0000-4000-8000-000000000002", 4); got != "7c3d" {
		t.Fatalf("shortCodePrefix expected 7c3d, got %q", got)
	}
	matchedPeer, _, merr := matchPeerTarget([]AgyTabSummary{{
		WTPID:          astudioVirtualPIDMin + 42,
		HasAgy:         true,
		Provider:       providerAStudio,
		ConversationID: "astudio:thread-91a4b2c1-0000-4000-8000-000000000001",
		Title:          "AStudio Reviewer",
	}}, "#91a4")
	if merr != nil || matchedPeer == nil || matchedPeer.ConversationID != "astudio:thread-91a4b2c1-0000-4000-8000-000000000001" {
		t.Fatalf("matchPeerTarget failed on AStudio short code #91a4: matched=%+v err=%v", matchedPeer, merr)
	}

	// 2. Role injection must support providerAStudio via send_compat.
	roles := newAgyRoleStore(filepath.Join(t.TempDir(), "agy-roles.json"))
	if roleCLISupport[providerAStudio] != "send_compat" {
		t.Fatalf("expected roleCLISupport[astudio]=send_compat, got %q", roleCLISupport[providerAStudio])
	}
	if _, err := roles.Set("astudio:thread-91a4b2c1-0000-4000-8000-000000000001", 0, SessionRoleInput{RoleID: "reviewer"}); err != nil {
		t.Fatalf("roles.Set failed: %v", err)
	}
	outText, rev := maybePrependSendCompatRole(roles, providerAStudio, "astudio:thread-91a4b2c1-0000-4000-8000-000000000001", 0, "请审查 auth.go")
	if rev == 0 || !strings.Contains(outText, "独立评审官") || !strings.Contains(outText, "请审查 auth.go") {
		t.Fatalf("expected reviewer role prepended, rev=%d out=%q", rev, outText)
	}

	// 3. E2E test for model listing, session model update (with state_conflict retry),
	//    and role + custom account model new-session creation via message.prepare-mode + message.send.
	accountModelID := "account-" + strings.Repeat("a", 64)
	now := time.Now()
	testJWT := makeTestHS256JWT("uid-mod", now.Unix()-30, now.Unix()+3600)

	var mu sync.Mutex
	settingsVer := 1
	curModel := "spark-x2"
	updateCalls := 0
	var preparedParams map[string]any
	var createdSendParams map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/astudio-cross-dispatch/devices/register":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"device_id": "device-vis-mod"}})
		case "/v1/astudio-lb/route-tokens":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"route_token": "rt-mod"}})
		case "/v1/astudio-cross-dispatch/channel":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close(websocket.StatusNormalClosure, "")
			writeJSON := func(v any) {
				b, _ := json.Marshal(v)
				_ = conn.Write(r.Context(), websocket.MessageText, b)
			}
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"method":  "device.status",
				"params":  map[string]any{"target_device_id": "device-desk-mod", "online": true},
			})
			for {
				_, raw, err := conn.Read(r.Context())
				if err != nil {
					return
				}
				var req struct {
					ID     string         `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if json.Unmarshal(raw, &req) != nil {
					continue
				}
				switch req.Method {
				case "project.list":
					writeJSON(map[string]any{
						"jsonrpc": "2.0", "id": req.ID,
						"result": map[string]any{
							"projects": []map[string]any{{
								"id":             "proj-repo-1",
								"title":          "demo-repo",
								"workspace_root": "/workspace/demo-repo",
							}},
						},
					})
				case "session.list":
					writeJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"sessions": []any{}}})
				case "session.settings.get":
					mu.Lock()
					ver := settingsVer
					cm := curModel
					mu.Unlock()
					writeJSON(map[string]any{
						"jsonrpc": "2.0", "id": req.ID,
						"result": map[string]any{
							"settings": map[string]any{
								"version":          ver,
								"model_id":         cm,
								"reasoning_effort": "medium",
								"permission_mode":  "approval-required",
							},
							"models": []map[string]any{
								{"model_id": "spark-x2", "name": "Spark X2", "group": "builtin", "reasoning_efforts": []string{"medium", "high"}},
								{"model_id": "claude-sonnet-4-5", "name": "Claude Sonnet 4.5", "group": "builtin", "reasoning_efforts": []string{"medium", "high"}},
								{"model_id": accountModelID, "name": "Custom DeepSeek Coder", "group": "custom"},
							},
							"permission_modes": []map[string]any{
								{"value": "approval-required", "label": "操作前确认"},
								{"value": "full-access", "label": "完全访问"},
							},
						},
					})
				case "session.settings.update":
					mu.Lock()
					updateCalls++
					if updateCalls == 1 {
						settingsVer = 2
						mu.Unlock()
						writeJSON(map[string]any{
							"jsonrpc": "2.0", "id": req.ID,
							"error": map[string]any{"code": 11002, "message": "conflict", "data": map[string]any{"reason": "state_conflict"}},
						})
						continue
					}
					if f, _ := req.Params["field"].(string); f == "model_id" {
						curModel, _ = req.Params["value"].(string)
					}
					settingsVer++
					ver := settingsVer
					cm := curModel
					mu.Unlock()
					writeJSON(map[string]any{
						"jsonrpc": "2.0", "id": req.ID,
						"result": map[string]any{
							"request_id": req.Params["request_id"],
							"settings": map[string]any{
								"version":          ver,
								"model_id":         cm,
								"reasoning_effort": "medium",
								"permission_mode":  "approval-required",
							},
						},
					})
				case "message.prepare-mode":
					mu.Lock()
					preparedParams = req.Params
					mu.Unlock()
					writeJSON(map[string]any{
						"jsonrpc": "2.0", "id": req.ID,
						"result": map[string]any{"request_id": req.Params["request_id"], "mode": "model"},
					})
				case "message.send":
					msgObj, _ := req.Params["message"].(map[string]any)
					if _, hasAtt := msgObj["attachments"].([]any); !hasAtt {
						writeJSON(map[string]any{
							"jsonrpc": "2.0", "id": req.ID,
							"error": map[string]any{"code": 11004, "message": "Invalid params"},
						})
						continue
					}
					mu.Lock()
					createdSendParams = req.Params
					mu.Unlock()
					writeJSON(map[string]any{
						"jsonrpc": "2.0", "id": req.ID,
						"result": map[string]any{
							"request_id": req.Params["request_id"],
							"session_id": "thread-f4e91234-0000-4000-8000-000000000009",
							"message_id": msgObj["message_id"],
						},
					})
				case "session.subscribe":
					writeJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"subscription_id": "sub-mod"}})
				case "turn.list":
					writeJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"turns": []any{}}})
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := newAStudioAuthStore(filepath.Join(t.TempDir(), "astudio-auth.json"))
	store.dispatchAPIBase = srv.URL
	if err := store.SetDirectBearer(testJWT, "device-desk-mod"); err != nil {
		t.Fatalf("SetDirectBearer failed: %v", err)
	}
	am := newAStudioManager(store, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	am.Start(ctx)
	defer am.Stop()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, online := am.activeWS(); online && len(am.ProjectsSnapshot()) == 1 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	// Update existing session model using fuzzy name ("Sonnet") with state_conflict retry.
	updated, err := am.UpdateSessionSettings(ctx, "thread-existing-1", "Sonnet", "", "")
	if err != nil || updated.ModelID != "claude-sonnet-4-5" {
		t.Fatalf("UpdateSessionSettings failed: updated=%+v err=%v", updated, err)
	}

	// Create new AStudio session via HTTP /api/astudio/new with Role=reviewer + Custom account model + cwd matching project.
	mux := http.NewServeMux()
	registerAStudioRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true }, am, roles)

	// Reject foreign provider conversation_id on /api/astudio/settings instead of silently changing global defaults.
	badReq := httptest.NewRequest(http.MethodPost, "/api/astudio/settings", strings.NewReader(`{"conversation_id":"claude:abc12345","model_id":"spark-x2"}`))
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-astudio conversation_id, got %d: %s", badRec.Code, badRec.Body.String())
	}

	body := `{"role_id":"reviewer","model_id":"Custom DeepSeek Coder","cwd":"/workspace/demo-repo/server","text":"请评审本次 PR 改动"}`
	req := httptest.NewRequest(http.MethodPost, "/api/astudio/new", strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("/api/astudio/new expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var newResp struct {
		ConversationID string              `json:"conversation_id"`
		ShortID        string              `json:"short_id"`
		ModelID        string              `json:"model_id"`
		Role           *SessionRoleSummary `json:"role"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &newResp); err != nil {
		t.Fatalf("decode /api/astudio/new resp: %v", err)
	}
	if newResp.ShortID != "f4e9" || newResp.ModelID != accountModelID || newResp.Role == nil || newResp.Role.RoleID != "reviewer" {
		t.Fatalf("unexpected /api/astudio/new resp: %+v", newResp)
	}
	// Verify initial cached title uses original user prompt rather than the injected role prefix.
	ct, _, _, cerr := am.GetTranscript("thread-f4e91234-0000-4000-8000-000000000009")
	if cerr != nil || ct.title != "请评审本次 PR 改动" {
		t.Fatalf("expected clean initial title, got %q (err=%v)", ct.title, cerr)
	}

	mu.Lock()
	defer mu.Unlock()
	if preparedParams == nil || preparedParams["mode"] != "model" || preparedParams["task_model_id"] != accountModelID || preparedParams["project_id"] != "proj-repo-1" {
		t.Fatalf("unexpected message.prepare-mode params: %+v", preparedParams)
	}
	if createdSendParams == nil || createdSendParams["request_id"] != preparedParams["request_id"] {
		t.Fatalf("expected message.send request_id to match prepare-mode, got %+v", createdSendParams)
	}
	msgObj, _ := createdSendParams["message"].(map[string]any)
	sentText, _ := msgObj["text"].(string)
	if !strings.Contains(sentText, "独立评审官") || !strings.Contains(sentText, "请评审本次 PR 改动") {
		t.Fatalf("expected reviewer role injected into initial message, got %q", sentText)
	}
}

func TestAStudioSettingsWireFlexibility(t *testing.T) {
	raw := `{
		"settings": {"version": 5, "model_id": "spark-x2", "reasoning_effort": "high", "permission_mode": "approval-required"},
		"models": [
			{
				"model_id": "spark-x2",
				"name": "Spark X2",
				"group": "builtin",
				"badge": {"text": {"zh-CN": "推荐", "en-US": "Recommended"}, "tone": "accent"},
				"detail": {"zh-CN": "通用模型"},
				"credit_label": {"text": {"zh-CN": "免费"}},
				"reasoning_efforts": ["low", "high", null]
			},
			{
				"id": "legacy-model-1",
				"name": "Legacy Model",
				"group": "custom",
				"badge": "Beta",
				"unavailable": true
			}
		],
		"permission_modes": [
			"approval-required",
			{"value": "auto", "label": {"zh-CN": "自动模式"}},
			"full-access"
		]
	}`
	var payload AStudioSettingsPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("unmarshal AStudioSettingsPayload failed: %v", err)
	}
	if len(payload.Models) != 2 {
		t.Fatalf("expected 2 models, got %d", len(payload.Models))
	}
	if payload.Models[0].Badge != "推荐" || payload.Models[0].Detail != "通用模型" || payload.Models[0].CreditLabel != "免费" {
		t.Fatalf("unexpected localized model fields: %+v", payload.Models[0])
	}
	if len(payload.Models[0].ReasoningEfforts) != 2 {
		t.Fatalf("expected 2 filtered reasoning efforts, got %+v", payload.Models[0].ReasoningEfforts)
	}
	if payload.Models[1].ModelID != "legacy-model-1" || payload.Models[1].Badge != "Beta" || !payload.Models[1].Disabled {
		t.Fatalf("unexpected fallback/unavailable model: %+v", payload.Models[1])
	}
	if len(payload.PermissionModes) != 3 ||
		payload.PermissionModes[0].Value != "approval-required" || payload.PermissionModes[0].Label != "操作前确认" ||
		payload.PermissionModes[1].Value != "auto" || payload.PermissionModes[1].Label != "自动模式" ||
		payload.PermissionModes[2].Value != "full-access" || payload.PermissionModes[2].Label != "完全访问" {
		t.Fatalf("unexpected permission modes: %+v", payload.PermissionModes)
	}
	// Verify fallback extraction and Marshal->Unmarshal round-trip idempotency.
	if got := astudioExtractLocalizedText(json.RawMessage(`{"zh-CN":null,"text":123,"en-US":"Fallback"}`)); got != "Fallback" {
		t.Fatalf("expected en-US fallback, got %q", got)
	}
	var pm AStudioPermissionMode
	if err := json.Unmarshal([]byte(`{"value":"custom-mode","label":null}`), &pm); err != nil || pm.Value != "custom-mode" || pm.Label != "custom-mode" {
		t.Fatalf("unexpected unknown permission mode fallback: %+v (err=%v)", pm, err)
	}
	roundTripBytes, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal round-trip failed: %v", err)
	}
	var payload2 AStudioSettingsPayload
	if err := json.Unmarshal(roundTripBytes, &payload2); err != nil {
		t.Fatalf("unmarshal round-trip failed: %v", err)
	}
	if len(payload2.Models) != 2 || payload2.Models[0].Badge != "推荐" || payload2.Models[1].ModelID != "legacy-model-1" {
		t.Fatalf("round-trip mismatch: %+v", payload2.Models)
	}
}

func TestAStudioLogoutClearsTargetDevice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "astudio-auth.json")
	store := newAStudioAuthStore(path)
	jwt := makeTestHS256JWT("u-logout", time.Now().Unix(), time.Now().Add(time.Hour).Unix())
	if err := store.SetDirectBearer(jwt, "https://astudio.xf-yun.com/r/device-logout-test-01/"); err != nil {
		t.Fatalf("SetDirectBearer failed: %v", err)
	}
	if !store.IsSignedIn() || store.TargetDeviceID() != "device-logout-test-01" {
		t.Fatalf("expected signed in with target device, got signed=%v target=%q", store.IsSignedIn(), store.TargetDeviceID())
	}
	if err := store.Logout(); err != nil {
		t.Fatalf("Logout failed: %v", err)
	}
	if store.IsSignedIn() || store.TargetDeviceID() != "" {
		t.Fatalf("expected Logout to clear credentials and target device, got signed=%v target=%q", store.IsSignedIn(), store.TargetDeviceID())
	}
	reloaded := newAStudioAuthStore(path)
	if reloaded.IsSignedIn() || reloaded.TargetDeviceID() != "" {
		t.Fatalf("expected persisted Logout to clear credentials and target device, got signed=%v target=%q", reloaded.IsSignedIn(), reloaded.TargetDeviceID())
	}
}

func TestAStudioEnsureSessionLoadedSingleFlightAndConnGen(t *testing.T) {
	var subCalls int
	var mu sync.Mutex
	blockSub := make(chan struct{})
	firstSubStarted := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		writeJSON := func(v any) {
			b, _ := json.Marshal(v)
			_ = conn.Write(r.Context(), websocket.MessageText, b)
		}
		writeJSON(map[string]any{
			"jsonrpc": "2.0",
			"method":  "device.status",
			"params":  map[string]any{"target_device_id": "device-sf-01", "online": true},
		})
		for {
			_, raw, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var req struct {
				ID     string         `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(raw, &req) != nil {
				continue
			}
			switch req.Method {
			case "session.subscribe":
				mu.Lock()
				subCalls++
				c := subCalls
				mu.Unlock()
				if c == 1 {
					select {
					case firstSubStarted <- struct{}{}:
					default:
					}
					<-blockSub
				}
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"subscription_id": fmt.Sprintf("sub-%d", c)},
				})
			case "turn.list":
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"turns": []map[string]any{{"turn_id": "t1", "state": "completed"}}},
				})
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ws, online, err := dialAStudioWSClient(ctx, wsURL, "device-sf-01", nil, nil)
	if err != nil || !online {
		t.Fatalf("dial failed: online=%v err=%v", online, err)
	}
	defer ws.Close()

	mgr := newAStudioManager(newAStudioAuthStore(filepath.Join(t.TempDir(), "auth.json")), nil)
	mgr.mu.Lock()
	mgr.ws = ws
	mgr.connected = true
	mgr.desktopOnline = true
	mgr.connGen = 1
	mgr.mu.Unlock()

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- mgr.EnsureSessionLoaded(ctx, "thread-sf-1")
		}()
	}
	<-firstSubStarted
	time.Sleep(40 * time.Millisecond)
	close(blockSub)
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatalf("EnsureSessionLoaded failed: %v", e)
		}
	}
	mu.Lock()
	gotCalls := subCalls
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("expected single-flight session.subscribe to call once, got %d", gotCalls)
	}

	// Simulate reconnect (connGen bump) while a subscribe is in flight: stale SubscriptionID must not be stored.
	blockSub2 := make(chan struct{})
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		writeJSON := func(v any) {
			b, _ := json.Marshal(v)
			_ = conn.Write(r.Context(), websocket.MessageText, b)
		}
		writeJSON(map[string]any{
			"jsonrpc": "2.0",
			"method":  "device.status",
			"params":  map[string]any{"target_device_id": "device-sf-01", "online": true},
		})
		for {
			_, raw, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(raw, &req) != nil {
				continue
			}
			if req.Method == "session.subscribe" {
				<-blockSub2
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"subscription_id": "sub-stale"},
				})
			} else if req.Method == "turn.list" {
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"turns": []any{}},
				})
			}
		}
	}))
	defer srv2.Close()

	ws2, online2, err := dialAStudioWSClient(ctx, "ws"+strings.TrimPrefix(srv2.URL, "http"), "device-sf-01", nil, nil)
	if err != nil || !online2 {
		t.Fatalf("dial2 failed: online=%v err=%v", online2, err)
	}
	defer ws2.Close()

	mgr.mu.Lock()
	mgr.ws = ws2
	mgr.connGen = 2
	mgr.mu.Unlock()

	doneStale := make(chan error, 1)
	go func() {
		doneStale <- mgr.EnsureSessionLoaded(ctx, "thread-stale-1")
	}()
	time.Sleep(40 * time.Millisecond)
	mgr.mu.Lock()
	mgr.connGen = 3 // simulate reconnect generation change before subscribe response returns
	mgr.mu.Unlock()
	close(blockSub2)
	_ = <-doneStale

	mgr.mu.RLock()
	sc := mgr.sessions["thread-stale-1"]
	staleSub := ""
	if sc != nil {
		staleSub = sc.SubscriptionID
	}
	mgr.mu.RUnlock()
	if staleSub != "" {
		t.Fatalf("expected stale SubscriptionID not to be stored after connGen bump, got %q", staleSub)
	}
}

func TestMaybeAppendAStudioPeerReplyHint(t *testing.T) {
	// 1. Direct user message (no sourceConvID and no ReqID) stays untouched.
	if got := maybeAppendAStudioPeerReplyHint("普通聊天消息", "", nil); got != "普通聊天消息" {
		t.Fatalf("expected direct message untouched, got %q", got)
	}
	// 2. Peer request with ReqID appends ack+done reply instructions targeting sender short code.
	gotReq := maybeAppendAStudioPeerReplyHint(
		"[REQ-0828-01] 请评审鸿蒙改动",
		"08286258-6bc4-4f56-99cf-0f10dc686176",
		&PeerEnvelope{ReqID: "REQ-0828-01", Kind: "req"},
	)
	if !strings.Contains(gotReq, "iflyterm peer send --req REQ-0828-01 --kind ack 0828") ||
		!strings.Contains(gotReq, "iflyterm peer send --req REQ-0828-01 --kind done 0828") {
		t.Fatalf("expected ack+done reply hint, got %q", gotReq)
	}
	// 3. Fallback extracting sender short code from REQ-<4hex>-... when sourceConvID is empty.
	gotFallback := maybeAppendAStudioPeerReplyHint(
		"[REQ-0828-02] 再审一遍",
		"",
		&PeerEnvelope{ReqID: "REQ-0828-02", Kind: "req"},
	)
	if !strings.Contains(gotFallback, "--kind done 0828") {
		t.Fatalf("expected sender short code extracted from ReqID, got %q", gotFallback)
	}
	// 4. Terminal ack/done replies or messages already containing peer send are untouched.
	if got := maybeAppendAStudioPeerReplyHint("[DONE REQ-0828-01] ok", "08286258-0000", &PeerEnvelope{ReqID: "REQ-0828-01", Kind: "done"}); strings.Contains(got, "协同回信指引") {
		t.Fatalf("expected done message untouched, got %q", got)
	}
	manual := "[REQ-0828-03] 审完请跑 iflyterm peer send 0828 ok"
	if got := maybeAppendAStudioPeerReplyHint(manual, "08286258-0000", &PeerEnvelope{ReqID: "REQ-0828-03", Kind: "req"}); got != manual {
		t.Fatalf("expected message already mentioning peer send untouched, got %q", got)
	}
}

func TestAStudioLocalEnvDetectionAndLaunchRoute(t *testing.T) {
	// 1. DisplayName & registry exe value parsing helpers.
	if !isAStudioDisplayName("AStudio 3.8.7") || !isAStudioDisplayName("Astron Studio") || isAStudioDisplayName("Visual Studio Code") {
		t.Fatal("unexpected isAStudioDisplayName matching")
	}
	if got := extractWindowsExeFromRegValue(`D:\Apps\AStudio\AStudio.exe,0`); !strings.HasSuffix(got, "AStudio.exe") {
		t.Fatalf("expected AStudio.exe from icon value, got %q", got)
	}
	if got := extractWindowsExeFromRegValue(`"D:\Apps\AStudio\Uninstall AStudio.exe" /currentuser`); !strings.HasSuffix(got, "Uninstall AStudio.exe") {
		t.Fatalf("expected Uninstall AStudio.exe from quoted uninstall value, got %q", got)
	}

	origDetect := astudioDetectLocalEnvFn
	origLaunch := astudioLaunchLocalAppFn
	t.Cleanup(func() {
		astudioDetectLocalEnvFn = origDetect
		astudioLaunchLocalAppFn = origLaunch
	})

	// 2. Not installed & signed out => available=false, can_launch=false, POST /api/astudio/launch => 400.
	curEnv := astudioLocalEnv{Installed: false, Running: false, ExePath: ""}
	launchCalls := 0
	astudioDetectLocalEnvFn = func() astudioLocalEnv { return curEnv }
	astudioLaunchLocalAppFn = func(exePath string) error {
		launchCalls++
		curEnv.Running = true
		return nil
	}

	auth := newAStudioAuthStore(filepath.Join(t.TempDir(), "astudio.json"))
	mgr := newAStudioManager(auth, nil)
	if mgr.IsAvailable() {
		t.Fatal("expected IsAvailable=false when not installed and signed out")
	}
	st := mgr.Status(context.Background(), true)
	if st.Available || st.LocalInstalled || st.LocalRunning || st.CanLaunch {
		t.Fatalf("expected all local/available flags false, got %+v", st)
	}

	mux := http.NewServeMux()
	registerAStudioRoutes(mux, func(http.ResponseWriter, *http.Request) bool { return true }, mgr, nil)
	req400 := httptest.NewRequest(http.MethodPost, "/api/astudio/launch", nil)
	rec400 := httptest.NewRecorder()
	mux.ServeHTTP(rec400, req400)
	if rec400.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when AStudio not installed, got %d (%s)", rec400.Code, rec400.Body.String())
	}

	// 3. Installed with version < 3.8.6 => available=false, can_launch=false, POST /api/astudio/launch => 400.
	curEnv = astudioLocalEnv{Installed: true, Running: false, ExePath: `/fake/path/AStudio.exe`, Version: "3.8.5", VersionSupported: false}
	stOld := mgr.Status(context.Background(), true)
	if stOld.Available || !stOld.LocalInstalled || stOld.LocalVersionSupported || stOld.CanLaunch || stOld.LocalVersion != "3.8.5" {
		t.Fatalf("expected outdated 3.8.5 hidden & non-launchable, got %+v", stOld)
	}
	reqOld := httptest.NewRequest(http.MethodPost, "/api/astudio/launch", nil)
	recOld := httptest.NewRecorder()
	mux.ServeHTTP(recOld, reqOld)
	if recOld.Code != http.StatusBadRequest || !strings.Contains(recOld.Body.String(), "3.8.6") {
		t.Fatalf("expected 400 mentioning 3.8.6 for outdated local AStudio, got %d (%s)", recOld.Code, recOld.Body.String())
	}

	// 4. Installed (>= 3.8.6) but not running => available=true, can_launch=true; POST /api/astudio/launch starts app & never leaks exePath.
	curEnv = astudioLocalEnv{Installed: true, Running: false, ExePath: `/fake/path/AStudio.exe`, Version: "3.8.6", VersionSupported: true}
	st2 := mgr.Status(context.Background(), true)
	if !st2.Available || !st2.LocalInstalled || st2.LocalRunning || !st2.CanLaunch || !st2.LocalVersionSupported {
		t.Fatalf("expected available+installed+can_launch when stopped on 3.8.6, got %+v", st2)
	}
	reqLaunch := httptest.NewRequest(http.MethodPost, "/api/astudio/launch", nil)
	recLaunch := httptest.NewRecorder()
	mux.ServeHTTP(recLaunch, reqLaunch)
	if recLaunch.Code != http.StatusOK {
		t.Fatalf("expected 200 on launch, got %d (%s)", recLaunch.Code, recLaunch.Body.String())
	}
	if launchCalls != 1 {
		t.Fatalf("expected 1 launch call, got %d", launchCalls)
	}
	if strings.Contains(recLaunch.Body.String(), "/fake/path") {
		t.Fatalf("launch response must not leak local exe path: %s", recLaunch.Body.String())
	}
	// Second launch call while already running must be idempotent (0 extra launches).
	reqLaunch2 := httptest.NewRequest(http.MethodPost, "/api/astudio/launch", nil)
	recLaunch2 := httptest.NewRecorder()
	mux.ServeHTTP(recLaunch2, reqLaunch2)
	if recLaunch2.Code != http.StatusOK || launchCalls != 1 {
		t.Fatalf("expected idempotent launch when running, code=%d calls=%d", recLaunch2.Code, launchCalls)
	}

	// 4. Signed-in cross-machine user (local not installed) must still see available=true.
	curEnv = astudioLocalEnv{Installed: false, Running: false, ExePath: ""}
	mgr.LocalEnv(true)
	now := time.Now()
	jwt := makeTestHS256JWT("uid-remote", now.Unix()-10, now.Unix()+3600)
	if err := auth.SetDirectBearer(jwt, "device-remote-1"); err != nil {
		t.Fatalf("SetDirectBearer failed: %v", err)
	}
	if !mgr.IsAvailable() {
		t.Fatal("expected IsAvailable=true when signed in even if local AStudio not installed")
	}
	st3 := mgr.Status(context.Background(), false)
	if !st3.Available || st3.LocalInstalled || st3.CanLaunch {
		t.Fatalf("expected available=true, local_installed=false, can_launch=false for remote-only binding, got %+v", st3)
	}
}

func TestAStudioSafeWindowsPathAndStaleConnGenIsolation(t *testing.T) {
	// 1. Safe local Windows exe path validation rejects UNC, relative, traversal, and non-AStudio binaries.
	if !isSafeLocalWindowsExePath(`D:\Program Files\AStudio\AStudio.exe`) ||
		!isSafeLocalWindowsExePath(`C:/Apps/AStudio/astudio.exe`) {
		t.Fatal("expected valid drive-letter AStudio.exe paths accepted")
	}
	for _, bad := range []string{
		`\\attacker\share\AStudio.exe`,
		`//attacker/share/AStudio.exe`,
		`.\AStudio.exe`,
		`AStudio.exe`,
		`C:\Apps\..\AStudio\AStudio.exe`,
		`C:\Windows\System32\cmd.exe`,
		``,
	} {
		if isSafeLocalWindowsExePath(bad) {
			t.Fatalf("expected unsafe path rejected: %q", bad)
		}
	}

	// 2. Stale WS session.* notifications after Reconnect(true) must NOT resurrect ghost sessions.
	auth := newAStudioAuthStore(filepath.Join(t.TempDir(), "astudio.json"))
	mgr := newAStudioManager(auth, nil)
	mgr.mu.Lock()
	mgr.connGen = 2
	mgr.mu.Unlock()

	staleGen := uint64(1)
	mgr.applySessionSnapshot(staleGen, json.RawMessage(`{"session_id":"ghost-1","snapshot":{}}`))
	mgr.applySessionSyncState(staleGen, json.RawMessage(`{"session_id":"ghost-2","state":{}}`))
	mgr.applySessionFrames(staleGen, json.RawMessage(`{"session_id":"ghost-3","message_id":"m1","turn_id":"t1","frames":[{"sequence":1,"event":{"type":"delta","text":"hi"}}]}`))
	mgr.applySessionEvent(staleGen, json.RawMessage(`{"session_id":"ghost-4","event":{"type":"turn.completed","turn_id":"t1"}}`))

	mgr.mu.RLock()
	ghostCount := len(mgr.sessions)
	mgr.mu.RUnlock()
	if ghostCount != 0 {
		t.Fatalf("expected 0 ghost sessions from stale connGen notifications, got %d", ghostCount)
	}

	// 3. Redaction strips sso_sessionid and bare JWTs.
	sampleJWT := makeTestHS256JWT("uid-leak", time.Now().Unix()-10, time.Now().Unix()+3600)
	sanitized := sanitizeAStudioErrorText("cookie sso_sessionid=secret123 jwt=" + sampleJWT)
	if strings.Contains(sanitized, "secret123") || strings.Contains(sanitized, sampleJWT) {
		t.Fatalf("expected sso_sessionid and bare JWT redacted, got %q", sanitized)
	}
	if _, err := parseAStudioDeviceID("http://evil.example.com/r/device-123"); err == nil {
		t.Fatal("expected non-astudio/non-https URL rejected by parseAStudioDeviceID")
	}

	// 4. Version gate: >= 3.8.6 (inclusive).
	for _, okVer := range []string{"3.8.6", "3.8.6.27", "3.8.7", "3.9.0", "4.0.0", "AStudio 3.8.6", "v3.10.1"} {
		if !isAStudioVersionSupported(okVer) {
			t.Fatalf("expected version %q supported (>= 3.8.6)", okVer)
		}
	}
	for _, badVer := range []string{"", "3.8.5", "3.8.5.99", "3.7.9", "2.9.9", "AStudio 3.8.5", "invalid"} {
		if isAStudioVersionSupported(badVer) {
			t.Fatalf("expected version %q rejected (< 3.8.6)", badVer)
		}
	}
	if compareAStudioSemver("3.8.7", "3.8.6") <= 0 || compareAStudioSemver("3.8.6", "3.8.6.27") != 0 || compareAStudioSemver("3.8.5", "3.8.6") >= 0 {
		t.Fatal("unexpected compareAStudioSemver ordering")
	}
}
