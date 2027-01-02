package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func newVoiceNavTestContext(platform, flavor string, focusWTPID uint32, userText, turnID string, isTempWeb bool) context.Context {
	ctx := context.Background()
	ctx = withVoiceTurnMeta(ctx, focusWTPID, userText)
	ctx = withVoiceTurnID(ctx, turnID)
	ctx = withVoiceClientEnv(ctx, voiceClientEnv{
		ServerVersion:  "v1.0.0",
		ServerOS:       "windows",
		ClientPlatform: platform,
		ClientFlavor:   flavor,
		EnvSource:      "body",
	})
	if isTempWeb {
		ctx = withVoicePublicWebGateway(ctx, true)
	}
	return ctx
}

func parseSSEEventsForNavTest(body string) []struct {
	Event string
	Data  string
} {
	var out []struct {
		Event string
		Data  string
	}
	blocks := strings.Split(body, "\n\n")
	for _, blk := range blocks {
		blk = strings.TrimSpace(blk)
		if blk == "" || strings.HasPrefix(blk, ":") {
			continue
		}
		var ev, data string
		for _, line := range strings.Split(blk, "\n") {
			if strings.HasPrefix(line, "event:") {
				ev = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") {
				data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
		if ev != "" {
			out = append(out, struct {
				Event string
				Data  string
			}{Event: ev, Data: data})
		}
	}
	return out
}

func TestVoiceNav_Whitelist30InvalidRejectionAndActionID(t *testing.T) {
	if len(voiceNavAllowedTargetIDs) != 30 {
		t.Fatalf("expected exactly 30 whitelisted target_ids, got %d", len(voiceNavAllowedTargetIDs))
	}
	if len(voiceNavTargetRegistry) != 30 {
		t.Fatalf("expected exactly 30 registry specs, got %d", len(voiceNavTargetRegistry))
	}
	if isSlowReadVoiceTool(voiceToolNameNavigateAppUI) {
		t.Fatalf("navigate_app_ui MUST NEVER be in isSlowReadVoiceTool")
	}

	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, nil, nil)
	vc.nowFn = func() time.Time { return now }
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{
			{
				WTPID:          21001,
				HasAgy:         true,
				Provider:       "agy",
				ConversationID: "aaaa1111-0000-0000-0000-000000000001",
				Title:          "Backend Server",
				Cwd:            "/workspace/project-a",
				Alias:          "@主会话",
			},
		}
	}

	seen := make(map[string]bool, 30)
	expectedSections := map[string]string{
		"federation_audit":   "audit",
		"voice_models":       "models",
		"voice_bargein":      "barge_in",
		"voice_voiceprint":   "voiceprint",
		"voice_tts_and_name": "voice_tts",
		"voice_pc_model":     "pc_route",
		"voice_perf_trace":   "perf_trace",
	}

	ctx := newVoiceNavTestContext("android", "voiceBeta", 21001, "打开设置", "turn-abc-9", false)
	for _, tid := range voiceNavAllowedTargetIDs {
		if seen[tid] {
			t.Fatalf("duplicate target_id in whitelist: %q", tid)
		}
		seen[tid] = true
		if _, ok := voiceNavTargetRegistry[tid]; !ok {
			t.Fatalf("target_id %q missing in registry", tid)
		}
		res := vc.buildValidatedUIAction(ctx, voiceNavigateAppUIArgs{
			Action:   voiceUIActionTypeOpenSettings,
			TargetID: tid,
		})
		if !res.OK || !res.Supported || res.Action == nil {
			t.Fatalf("android voiceBeta should allow whitelisted target %q, got %+v", tid, res)
		}
		if res.Action.ActionID != "uia_turn-abc-9_1" {
			t.Fatalf("deterministic action_id mismatch for %q: got %q", tid, res.Action.ActionID)
		}
		if res.Action.IssuedAtMs != now.UnixMilli() || res.Action.ExpiresAtMs != now.UnixMilli()+voiceUIActionTTLMs {
			t.Fatalf("unexpected timestamps for %q: issued=%d expires=%d", tid, res.Action.IssuedAtMs, res.Action.ExpiresAtMs)
		}
		if wantSec := expectedSections[tid]; res.Action.Section != wantSec {
			t.Fatalf("target %q section = %q, want %q", tid, res.Action.Section, wantSec)
		}
		if tid == "voice_voiceprint" && res.Action.SpokenHint != voiceVoiceprintSpokenHint {
			t.Fatalf("voice_voiceprint must include enroll spoken_hint, got %q", res.Action.SpokenHint)
		}
	}

	// Empty turn_id fallback -> uia_<12hex>.
	ctxNoTurn := newVoiceNavTestContext("android", "voiceBeta", 21001, "打开外观设置", "", false)
	resNoTurn := vc.buildValidatedUIAction(ctxNoTurn, voiceNavigateAppUIArgs{
		Action:   voiceUIActionTypeOpenSettings,
		TargetID: "appearance_theme",
	})
	if !resNoTurn.OK || resNoTurn.Action == nil {
		t.Fatalf("expected valid ui_action with empty turn_id")
	}
	reRandID := regexp.MustCompile(`^uia_[0-9a-f]{12}$`)
	if !reRandID.MatchString(resNoTurn.Action.ActionID) {
		t.Fatalf("empty turn_id fallback action_id = %q, want ^uia_[0-9a-f]{12}$", resNoTurn.Action.ActionID)
	}

	// Invalid / hallucinated target_ids and mutating actions MUST be rejected deterministically.
	for _, badID := range []string{
		"",
		"privacy_screenshot",
		"shortcuts_help",
		"chat_font_size",
		"delete_session",
		"restart_server",
		"voice_enroll_now",
	} {
		res := vc.buildValidatedUIAction(ctx, voiceNavigateAppUIArgs{
			Action:   voiceUIActionTypeOpenSettings,
			TargetID: badID,
		})
		if res.OK || res.Supported || res.Action != nil || res.Status != "invalid_target" {
			t.Fatalf("illegal target_id %q must be deterministically rejected, got %+v", badID, res)
		}
	}
	for _, badAction := range []string{"", "toggle_setting", "restart", "modify_config", "delete"} {
		res := vc.buildValidatedUIAction(ctx, voiceNavigateAppUIArgs{
			Action:   badAction,
			TargetID: "appearance_theme",
		})
		if res.OK || res.Supported || res.Action != nil || res.Status != "invalid_args" {
			t.Fatalf("illegal action %q must be rejected, got %+v", badAction, res)
		}
	}
}

func TestVoiceNav_PlatformFlavorTempWebAStudioAndTerminalGuards(t *testing.T) {
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, nil, nil)
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{
			{
				WTPID:          31001,
				HasAgy:         true,
				Provider:       "agy",
				ConversationID: "1111aaaa-0000-0000-0000-000000000001",
				Title:          "Local AI Session",
				Cwd:            "/workspace/app",
			},
			{
				WTPID:          31002,
				HasAgy:         true,
				Provider:       providerAStudio,
				ConversationID: "astudio:thread-99887766",
				Title:          "Cloud AStudio Session",
				Alias:          "@云端会话",
			},
			{
				WTPID:  31003,
				HasAgy: false,
				Title:  "Pure Shell",
				Cwd:    "/workspace/shell",
				Alias:  "@纯终端",
			},
		}
	}

	voiceBetaTargets := []string{
		"voice_settings", "voice_models", "voice_bargein", "voice_voiceprint",
		"voice_audio_route", "voice_tts_and_name", "voice_pc_model", "voice_perf_trace",
	}

	// 1. Android standard flavor: all 8 voice_* rejected; global settings allowed.
	ctxStd := newVoiceNavTestContext("android", "standard", 31001, "打开语音设置", "t-std", false)
	for _, vt := range voiceBetaTargets {
		res := vc.buildValidatedUIAction(ctxStd, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSettings, TargetID: vt})
		if res.OK || res.Supported || res.Action != nil || res.Status != "unsupported" {
			t.Fatalf("android standard must reject %q, got %+v", vt, res)
		}
		if !strings.Contains(res.SpokenReason, "标准版") {
			t.Fatalf("expected standard flavor explanation for %q, got %q", vt, res.SpokenReason)
		}
	}
	if res := vc.buildValidatedUIAction(ctxStd, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSettings, TargetID: "sound_settings"}); !res.OK {
		t.Fatalf("android standard should allow sound_settings, got %+v", res)
	}

	// 2. iOS, CLI, unknown & empty platform: fail-closed unsupported for settings and open_session.
	for _, plat := range []string{"ios", "cli", "unknown", ""} {
		ctxP := newVoiceNavTestContext(plat, "", 31001, "打开设置", "t-"+plat, false)
		for _, args := range []voiceNavigateAppUIArgs{
			{Action: voiceUIActionTypeOpenSettings, TargetID: "appearance_theme"},
			{Action: voiceUIActionTypeOpenSettings, TargetID: "web_sessions"},
			{Action: voiceUIActionTypeOpenSettings, TargetID: "voice_settings"},
			{Action: voiceUIActionTypeOpenSettings, TargetID: "session_monitor"},
			{Action: voiceUIActionTypeOpenSession, TargetSession: "31001"},
		} {
			res := vc.buildValidatedUIAction(ctxP, args)
			if res.OK || res.Supported || res.Action != nil || res.Status != "unsupported" {
				t.Fatalf("platform %q must fail-closed reject %+v, got %+v", plat, args, res)
			}
		}
	}

	// 3. Web (local desktop) vs TempWeb (public web gateway).
	ctxWebLocal := newVoiceNavTestContext("web_desktop", "", 31001, "打开设置", "t-web", false)
	for _, webBlocked := range append([]string{"sound_settings", "p2p_strategy", "relay_quota", "web_sessions"}, voiceBetaTargets...) {
		res := vc.buildValidatedUIAction(ctxWebLocal, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSettings, TargetID: webBlocked})
		if res.OK || res.Supported || res.Action != nil || res.Status != "unsupported" {
			t.Fatalf("local web must reject %q, got %+v", webBlocked, res)
		}
	}
	resWebAbout := vc.buildValidatedUIAction(ctxWebLocal, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSettings, TargetID: "about_upgrade"})
	if !resWebAbout.OK || !strings.Contains(resWebAbout.SpokenHint, "iflyterm upgrade") {
		t.Fatalf("web about_upgrade should succeed with CLI upgrade hint, got %+v", resWebAbout)
	}
	if res := vc.buildValidatedUIAction(ctxWebLocal, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSettings, TargetID: "session_fed_exposure"}); !res.OK {
		t.Fatalf("local web should allow session_fed_exposure on local AI session, got %+v", res)
	}

	ctxTempWeb := newVoiceNavTestContext("web_mobile", "", 31001, "打开设置", "t-tempweb", true)
	if res := vc.buildValidatedUIAction(ctxTempWeb, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSettings, TargetID: "web_sessions"}); !res.OK {
		t.Fatalf("TempWeb should allow web_sessions, got %+v", res)
	}
	if res := vc.buildValidatedUIAction(ctxTempWeb, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSettings, TargetID: "session_fed_exposure"}); res.OK || res.Supported || res.Status != "unsupported" {
		t.Fatalf("TempWeb MUST reject session_fed_exposure, got %+v", res)
	}
	for _, hintTarget := range []string{"auto_retry", "federation_hub", "roundtable_hub", "doctor_health", "downloads", "beta_channel"} {
		res := vc.buildValidatedUIAction(ctxTempWeb, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSettings, TargetID: hintTarget})
		if !res.OK || res.Action == nil || !strings.Contains(res.Action.SpokenHint, "临时公网网页") {
			t.Fatalf("TempWeb %q should succeed with TempWeb spoken_hint, got %+v", hintTarget, res)
		}
	}

	// 4. AStudio session guards: session_terminal & session_fed_exposure rejected; session_role/alias/files/monitor allowed.
	ctxAStudio := newVoiceNavTestContext("android", "voiceBeta", 31002, "打开面板", "t-as", false)
	for _, blocked := range []string{"session_terminal", "session_fed_exposure"} {
		res := vc.buildValidatedUIAction(ctxAStudio, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSettings, TargetID: blocked})
		if res.OK || res.Supported || res.Action != nil || res.Status != "unsupported" {
			t.Fatalf("AStudio session must reject %q, got %+v", blocked, res)
		}
	}
	for _, allowed := range []string{"session_role", "session_alias", "session_files", "session_monitor"} {
		res := vc.buildValidatedUIAction(ctxAStudio, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSettings, TargetID: allowed})
		if !res.OK || res.Action == nil || res.Action.WTPID != 31002 {
			t.Fatalf("AStudio session should allow %q, got %+v", allowed, res)
		}
	}

	// 5. Pure terminal session guards: session_role/alias/files/fed_exposure/monitor rejected;
	// session_terminal normalizes directly to open_session(terminal) so Android never opens blank ChatActivity.
	ctxTerm := newVoiceNavTestContext("android", "voiceBeta", 31003, "打开面板", "t-term", false)
	for _, blocked := range []string{"session_role", "session_alias", "session_files", "session_fed_exposure", "session_monitor"} {
		res := vc.buildValidatedUIAction(ctxTerm, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSettings, TargetID: blocked})
		if res.OK || res.Supported || res.Action != nil || res.Status != "unsupported" {
			t.Fatalf("pure terminal must reject %q, got %+v", blocked, res)
		}
	}
	resTermPanel := vc.buildValidatedUIAction(ctxTerm, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSettings, TargetID: "session_terminal"})
	if !resTermPanel.OK || resTermPanel.Action == nil ||
		resTermPanel.Action.Type != voiceUIActionTypeOpenSession ||
		resTermPanel.Action.TargetKind != voiceUITargetKindTerminal ||
		resTermPanel.Action.HasAgy {
		t.Fatalf("pure terminal session_terminal unexpected result: %+v", resTermPanel)
	}
}

func TestVoiceNav_OpenSessionResolutionRecentAmbiguousAndAlreadyFocused(t *testing.T) {
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, nil, nil)
	tabs := []AgyTabSummary{
		{
			WTPID:          41001,
			HasAgy:         true,
			Provider:       "agy",
			ConversationID: "a1b2c3d4-0000-0000-0000-000000000001",
			Title:          "Alpha Payment Gateway",
			Cwd:            "/workspace/payment-core",
			Alias:          "@主会话",
			LastActiveAt:   1000,
		},
		{
			WTPID:          41002,
			HasAgy:         true,
			Provider:       "claude",
			ConversationID: "e5f6a7b8-0000-0000-0000-000000000002",
			Title:          "Frontend Dashboard UI",
			Cwd:            "/workspace/web-portal",
			Alias:          "@前端助手",
			Role:           &SessionRoleSummary{RoleID: "architect", Name: "架构师"},
			LastActiveAt:   2000,
		},
		{
			WTPID:          41003,
			HasAgy:         true,
			Provider:       "codex",
			ConversationID: "99887766-0000-0000-0000-000000000003",
			Title:          "Frontend Mobile UI",
			Cwd:            "/workspace/mobile-ui",
			Alias:          "@移动助手",
			LastActiveAt:   1500,
		},
		{
			WTPID:        41004,
			HasAgy:       false,
			Title:        "Build Terminal",
			Cwd:          "/workspace/ops-shell",
			Alias:        "@构建终端",
			LastActiveAt: 9999, // newer than AI tabs; recent MUST still prefer AI tab!
		},
	}
	vc.listTabsFn = func() []AgyTabSummary { return tabs }
	ctx := newVoiceNavTestContext("android", "voiceBeta", 41001, "切一下会话", "t-open-1", false)

	// 1. Exact wt_pid, #short_code, @alias, role, unique fuzzy title/project.
	cases := []struct {
		name           string
		args           voiceNavigateAppUIArgs
		wantPID        uint32
		wantKind       string
		wantFocused    bool
		wantSwitchCall bool
	}{
		{
			name:           "exact_wt_pid_focus",
			args:           voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSession, WTPID: 41001},
			wantPID:        41001,
			wantKind:       voiceUITargetKindChat,
			wantFocused:    true,
			wantSwitchCall: false,
		},
		{
			name:           "short_code_and_switch_focus",
			args:           voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSession, TargetSession: "#e5f6", SwitchVoiceFocus: true},
			wantPID:        41002,
			wantKind:       voiceUITargetKindChat,
			wantFocused:    false,
			wantSwitchCall: true,
		},
		{
			name:           "exact_alias",
			args:           voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSession, TargetSession: "@移动助手"},
			wantPID:        41003,
			wantKind:       voiceUITargetKindChat,
			wantFocused:    false,
			wantSwitchCall: false,
		},
		{
			name:           "exact_role",
			args:           voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSession, TargetSession: "架构师"},
			wantPID:        41002,
			wantKind:       voiceUITargetKindChat,
			wantFocused:    false,
			wantSwitchCall: false,
		},
		{
			name:           "unique_fuzzy_title",
			args:           voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSession, TargetSession: "Dashboard"},
			wantPID:        41002,
			wantKind:       voiceUITargetKindChat,
			wantFocused:    false,
			wantSwitchCall: false,
		},
		{
			name:           "pure_terminal_disables_switch_focus",
			args:           voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSession, TargetSession: "构建终端", SwitchVoiceFocus: true},
			wantPID:        41004,
			wantKind:       voiceUITargetKindTerminal,
			wantFocused:    false,
			wantSwitchCall: false,
		},
		{
			name:           "recent_prefers_ai_over_newer_terminal",
			args:           voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSession, TargetSession: "recent"},
			wantPID:        41002,
			wantKind:       voiceUITargetKindChat,
			wantFocused:    false,
			wantSwitchCall: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := vc.buildValidatedUIAction(ctx, tc.args)
			if !res.OK || res.Action == nil {
				t.Fatalf("expected OK, got %+v", res)
			}
			if res.Action.WTPID != tc.wantPID || res.Action.TargetKind != tc.wantKind ||
				res.Action.AlreadyFocused != tc.wantFocused || res.Action.SwitchVoiceFocus != tc.wantSwitchCall {
				t.Fatalf("unexpected ui_action: %+v", res.Action)
			}
		})
	}

	// 2. "recent" when user asks for "刚才活跃的另一个" prefers non-focus AI session.
	ctxFocusLatest := newVoiceNavTestContext("android", "voiceBeta", 41002, "打开刚才活跃的另一个会话", "t-open-other", false)
	resOther := vc.buildValidatedUIAction(ctxFocusLatest, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSession, TargetSession: "最近活跃"})
	if !resOther.OK || resOther.Action == nil || resOther.Action.WTPID != 41003 {
		t.Fatalf("expected non-focus recent AI tab 41003, got %+v", resOther)
	}

	// 3. "recent" falls back to pure terminal only when zero AI sessions exist.
	vcTermOnly := newVoiceConciergeManager(VoiceConfig{Enabled: true}, nil, nil)
	vcTermOnly.listTabsFn = func() []AgyTabSummary { return []AgyTabSummary{tabs[3]} }
	resTermFallback := vcTermOnly.buildValidatedUIAction(ctx, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSession, TargetSession: "最近"})
	if !resTermFallback.OK || resTermFallback.Action == nil || resTermFallback.Action.WTPID != 41004 || resTermFallback.Action.TargetKind != voiceUITargetKindTerminal {
		t.Fatalf("expected terminal fallback when no AI tab exists, got %+v", resTermFallback)
	}

	// 4. Ambiguous match -> independent navigation wording (NO dispatch wording!).
	resAmb := vc.buildValidatedUIAction(ctx, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSession, TargetSession: "Frontend"})
	if resAmb.OK || resAmb.Action != nil || resAmb.Status != "ambiguous" {
		t.Fatalf("expected ambiguous status, got %+v", resAmb)
	}
	if !strings.Contains(resAmb.SpokenReason, "未切换会话") || strings.Contains(resAmb.SpokenReason, "未向当前主会话发送") {
		t.Fatalf("ambiguous wording must use navigation semantics, got %q", resAmb.SpokenReason)
	}

	// 5. Not found -> independent navigation wording (NO dispatch wording!).
	resNF := vc.buildValidatedUIAction(ctx, voiceNavigateAppUIArgs{Action: voiceUIActionTypeOpenSession, TargetSession: "不存在的神秘窗口"})
	if resNF.OK || resNF.Action != nil || resNF.Status != "not_found" {
		t.Fatalf("expected not_found status, got %+v", resNF)
	}
	if !strings.Contains(resNF.SpokenReason, "未切换会话") || strings.Contains(resNF.SpokenReason, "未向当前主会话发送") {
		t.Fatalf("not_found wording must use navigation semantics, got %q", resNF.SpokenReason)
	}
}

func TestVoiceNav_LightHTTPStreamHangupSpokenHintCancelAndTurnCacheTTL(t *testing.T) {
	// Scenario A: navigate_app_ui(voice_voiceprint) + end_voice_call in the same turn,
	// with step-0 text omitting spoken_hint -> server MUST inject spoken_hint, emit ui_action BEFORE hangup & done,
	// and replay ui_action from turnCache within 60s TTL (deep copy), then drop ui_action after 60s TTL.
	t.Run("voiceprint_with_hangup_spoken_hint_and_60s_turn_cache", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			// Stream brief ack that omits voiceprint hangup-then-enroll hint, plus two tool calls.
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"好的，帮您打开。\"} }]}\n\n")
			tcPayload := `[{"index":0,"id":"c_nav","type":"function","function":{"name":"navigate_app_ui","arguments":"{\"action\":\"open_settings\",\"target_id\":\"voice_voiceprint\"}"}},{"index":1,"id":"c_hang","type":"function","function":{"name":"end_voice_call","arguments":"{\"reason\":\"user_requested\",\"farewell_text\":\"好的，再见。\"}"}}]`
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":%s},\"finish_reason\":\"tool_calls\"}]}\n\n", tcPayload)
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		vc := newVoiceConciergeManager(VoiceConfig{
			Enabled:   true,
			APIBase:   srv.URL,
			Model:     "vendor/test-fast",
			APIFormat: "openai",
			NoKey:     true,
		}, nil, nil)
		vc.skipIPCheckForTest = true
		vc.tts.disablePrewarm = true
		vc.httpClient = srv.Client()
		vc.nowFn = func() time.Time { return now }

		mux := http.NewServeMux()
		vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

		bodyStr := `{"voice_session_id":"vs-nav-vp","turn_id":"turn_vp_1","client_platform":"android","client_flavor":"voiceBeta","text":"打开声纹设置然后挂断通话"}`
		rr1 := httptest.NewRecorder()
		mux.ServeHTTP(rr1, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(bodyStr)))
		if rr1.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d %s", rr1.Code, rr1.Body.String())
		}
		if calls.Load() != 1 {
			t.Fatalf("expected hangup short-circuit to consume 1 upstream call, got %d", calls.Load())
		}

		events := parseSSEEventsForNavTest(rr1.Body.String())
		uiIdx, hangupIdx, doneIdx := -1, -1, -1
		uiCount := 0
		var deltaText strings.Builder
		var uiEv voiceUIActionEvent
		for i, ev := range events {
			switch ev.Event {
			case "delta":
				var d struct{ Text string }
				_ = json.Unmarshal([]byte(ev.Data), &d)
				deltaText.WriteString(d.Text)
			case "ui_action":
				uiCount++
				uiIdx = i
				_ = json.Unmarshal([]byte(ev.Data), &uiEv)
			case "hangup":
				hangupIdx = i
			case "done":
				doneIdx = i
			}
		}
		if uiCount != 1 {
			t.Fatalf("expected exactly 1 ui_action event, got %d (body=%s)", uiCount, rr1.Body.String())
		}
		if uiIdx < 0 || hangupIdx < 0 || doneIdx < 0 || !(uiIdx < hangupIdx && hangupIdx < doneIdx) {
			t.Fatalf("expected order ui_action(%d) < hangup(%d) < done(%d)", uiIdx, hangupIdx, doneIdx)
		}
		if uiEv.ActionID != "uia_turn_vp_1_1" || uiEv.TargetID != "voice_voiceprint" || uiEv.Section != "voiceprint" {
			t.Fatalf("unexpected ui_action payload: %+v", uiEv)
		}
		if !strings.Contains(deltaText.String(), "挂断当前通话后点击开始录入") {
			t.Fatalf("expected forced voiceprint spoken_hint in delta stream, got %q", deltaText.String())
		}

		// Deep-copy safety + within-TTL cache replay (at +30s).
		now = now.Add(30 * time.Second)
		cached1 := vc.getTurnCache("vs-nav-vp", "turn_vp_1")
		if cached1 == nil || cached1.UIAction == nil || cached1.UIAction.ActionID != "uia_turn_vp_1_1" {
			t.Fatalf("expected cached UIAction within 60s TTL, got %+v", cached1)
		}
		cached1.UIAction.TargetID = "mutated_target"
		cached2 := vc.getTurnCache("vs-nav-vp", "turn_vp_1")
		if cached2 == nil || cached2.UIAction == nil || cached2.UIAction.TargetID != "voice_voiceprint" {
			t.Fatalf("getTurnCache MUST return a deep copy of UIAction, got %+v", cached2)
		}

		rrReplay := httptest.NewRecorder()
		mux.ServeHTTP(rrReplay, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(bodyStr)))
		if !strings.Contains(rrReplay.Body.String(), "event: ui_action") || !strings.Contains(rrReplay.Body.String(), `"replayed":true`) {
			t.Fatalf("expected turnCache replay to re-emit ui_action, got: %s", rrReplay.Body.String())
		}
		if calls.Load() != 1 {
			t.Fatalf("cache replay must not hit upstream LLM, calls=%d", calls.Load())
		}

		// After 60s TTL (+61s total), UIAction must expire and NOT replay.
		now = now.Add(31 * time.Second)
		cachedExpired := vc.getTurnCache("vs-nav-vp", "turn_vp_1")
		if cachedExpired == nil {
			t.Fatalf("turnCache entry itself still lives within voiceTurnCacheTTL")
		}
		if cachedExpired.UIAction != nil {
			t.Fatalf("UIAction MUST be cleared once past 60s ExpiresAtMs, got %+v", cachedExpired.UIAction)
		}
		rrExpired := httptest.NewRecorder()
		mux.ServeHTTP(rrExpired, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(bodyStr)))
		if strings.Contains(rrExpired.Body.String(), "event: ui_action") {
			t.Fatalf("expired UIAction (>60s) must NOT be replayed, got: %s", rrExpired.Body.String())
		}
	})

	// Scenario B: Same-turn navigation failure (ambiguous) + end_voice_call MUST cancel hangup and emit correction.
	t.Run("ambiguous_nav_cancels_same_turn_hangup", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"好的，已切换。\"}}]}\n\n")
			tcPayload := `[{"index":0,"id":"c_nav","type":"function","function":{"name":"navigate_app_ui","arguments":"{\"action\":\"open_session\",\"target_session\":\"前端\"}"}},{"index":1,"id":"c_hang","type":"function","function":{"name":"end_voice_call","arguments":"{\"reason\":\"user_requested\",\"farewell_text\":\"再见\"}"}}]`
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":%s},\"finish_reason\":\"tool_calls\"}]}\n\n", tcPayload)
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		vc := newVoiceConciergeManager(VoiceConfig{
			Enabled:   true,
			APIBase:   srv.URL,
			Model:     "vendor/test-fast",
			APIFormat: "openai",
			NoKey:     true,
		}, nil, nil)
		vc.skipIPCheckForTest = true
		vc.tts.disablePrewarm = true
		vc.httpClient = srv.Client()
		vc.listTabsFn = func() []AgyTabSummary {
			return []AgyTabSummary{
				{WTPID: 51001, HasAgy: true, Title: "前端一号", ConversationID: "11110000-0000-0000-0000-000000000001"},
				{WTPID: 51002, HasAgy: true, Title: "前端二号", ConversationID: "22220000-0000-0000-0000-000000000002"},
			}
		}

		mux := http.NewServeMux()
		vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
			"voice_session_id":"vs-nav-amb","turn_id":"turn_amb_1","client_platform":"android","client_flavor":"voiceBeta","text":"打开前端会话然后挂断"
		}`)))
		body := rr.Body.String()
		if strings.Contains(body, "event: hangup") {
			t.Fatalf("ambiguous navigate_app_ui MUST cancel same-turn hangup, got: %s", body)
		}
		if strings.Contains(body, "event: ui_action") {
			t.Fatalf("failed navigate_app_ui MUST NOT emit ui_action, got: %s", body)
		}
		if !strings.Contains(body, "等一下") || !strings.Contains(body, "找到多个匹配项") {
			t.Fatalf("expected deterministic correction prompt in SSE delta, got: %s", body)
		}
	})

	// Scenario C: tool_mode="off" must never emit ui_action even if upstream misbehaves with a tool_call.
	t.Run("tool_mode_off_blocks_ui_action", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"纯对话模式下请手动打开设置。\"},\"tool_calls\":[{\"index\":0,\"id\":\"c_off\",\"type\":\"function\",\"function\":{\"name\":\"navigate_app_ui\",\"arguments\":\"{\\\"action\\\":\\\"open_settings\\\",\\\"target_id\\\":\\\"appearance_theme\\\"}\"}}],\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		vc := newVoiceConciergeManager(VoiceConfig{
			Enabled:   true,
			APIBase:   srv.URL,
			Model:     "vendor/test-fast",
			APIFormat: "openai",
			NoKey:     true,
			ToolMode:  "off",
		}, nil, nil)
		vc.skipIPCheckForTest = true
		vc.tts.disablePrewarm = true
		vc.httpClient = srv.Client()

		mux := http.NewServeMux()
		vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
			"voice_session_id":"vs-nav-off","turn_id":"turn_off_1","client_platform":"android","client_flavor":"voiceBeta","text":"打开外观设置"
		}`)))
		if strings.Contains(rr.Body.String(), "event: ui_action") {
			t.Fatalf("tool_mode=off MUST NEVER emit ui_action, got: %s", rr.Body.String())
		}
	})
}

func TestVoiceNav_AgySubagentBridgeValidationTruncationAndPromptPlaceholders(t *testing.T) {
	// 1. Verify buildAgySubagentBootstrapPrompt preserves exact 15 %s placeholders with zero fmt errors.
	boot := buildAgySubagentBootstrapPrompt("sid_nav_test_123456", "9527", "handsfree", "iflyterm")
	for _, bad := range []string{"%!(", "MISSING", "EXTRA", "BADINDEX"} {
		if strings.Contains(boot, bad) {
			t.Fatalf("bootstrap prompt format defect (%q) in:\n%s", bad, boot)
		}
	}
	for _, want := range []string{"ui_action", "ui_target_id", "ui_target_session", "ui_wt_pid", "ui_switch_voice_focus"} {
		if !strings.Contains(boot, want) {
			t.Fatalf("bootstrap prompt missing bridge field %q", want)
		}
	}

	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, nil, nil)
	vc.skipIPCheckForTest = true
	vc.tts.disablePrewarm = true
	vc.listTabsFn = func() []AgyTabSummary {
		return []AgyTabSummary{
			{WTPID: 61001, HasAgy: true, Provider: "agy", ConversationID: "aaaa0000-0000-0000-0000-000000000001", Title: "Main"},
			{WTPID: 61002, HasAgy: true, Provider: "agy", ConversationID: "bbbb0000-0000-0000-0000-000000000002", Title: "Alpha Helper", Alias: "@小助手"},
		}
	}

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

	setupBridge := func(sid string) *voiceSubagentBridge {
		b, err := newVoiceSubagentBridge(sid, 61001, "aaaa0000-0000-0000-0000-000000000001", "")
		if err != nil {
			t.Fatalf("newVoiceSubagentBridge: %v", err)
		}
		b.mu.Lock()
		b.connected = true
		b.lastWaitAt = time.Now()
		b.mu.Unlock()
		vc.mu.Lock()
		vc.sessions[sid] = &voiceSession{
			ID:             sid,
			TargetWTPID:    61001,
			EngineMode:     voiceEngineAgySubagent,
			subagentBridge: b,
			UpdatedAt:      vc.now(),
		}
		vc.mu.Unlock()
		return b
	}

	// 2. Verify /api/voice/subagent/reply field truncation bounds (24/48/64).
	bTrunc := setupBridge("vs-bridge-trunc")
	defer bTrunc.Close()
	turnCh := make(chan voiceBridgeReplyMsg, 1)
	bTrunc.mu.Lock()
	bTrunc.activeTurnID = "t_trunc"
	bTrunc.activeReplyCh = turnCh
	bTrunc.mu.Unlock()
	replyPayload, _ := json.Marshal(map[string]any{
		"voice_session_id":      "vs-bridge-trunc",
		"turn_id":               "t_trunc",
		"text":                  "ok",
		"ui_action":             strings.Repeat("a", 50),
		"ui_target_id":          strings.Repeat("b", 90),
		"ui_target_session":     strings.Repeat("名", 100),
		"ui_wt_pid":             61002,
		"ui_switch_voice_focus": true,
	})
	reqTrunc := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18080/api/voice/subagent/reply", bytes.NewReader(replyPayload))
	reqTrunc.RemoteAddr = "127.0.0.1:54321"
	reqTrunc.Host = "127.0.0.1:18080"
	reqTrunc.Header.Set("X-Voice-Bridge-Token", bTrunc.token)
	rrTrunc := httptest.NewRecorder()
	mux.ServeHTTP(rrTrunc, reqTrunc)
	if rrTrunc.Code != http.StatusOK {
		t.Fatalf("subagent reply failed: %d %s", rrTrunc.Code, rrTrunc.Body.String())
	}
	gotMsg := <-turnCh
	if utf8.RuneCountInString(strings.TrimSuffix(gotMsg.UIAction, "…")) != 24 ||
		utf8.RuneCountInString(strings.TrimSuffix(gotMsg.UITargetID, "…")) != 48 ||
		utf8.RuneCountInString(strings.TrimSuffix(gotMsg.UITargetSession, "…")) != 64 ||
		gotMsg.UIWTPID != 61002 || !gotMsg.UISwitchVoiceFocus {
		t.Fatalf("unexpected truncated bridge reply msg: %+v", gotMsg)
	}

	// 3. End-to-end agy_subagent: invalid target_id MUST overwrite replyText BEFORE delta, suppress ui_action, and cancel hangup.
	bFail := setupBridge("vs-bridge-fail")
	defer bFail.Close()
	go func() {
		turn, _, _ := bFail.waitForTurn(context.Background())
		if turn != nil {
			bFail.submitReply(voiceBridgeReplyMsg{
				TurnID:     turn.TurnID,
				Text:       "好的，已为你打开隐藏设置页面，再见！",
				UIAction:   "open_settings",
				UITargetID: "ghost_nonexistent_page",
				Hangup:     true,
			})
		}
	}()
	rrFail := httptest.NewRecorder()
	mux.ServeHTTP(rrFail, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
		"voice_session_id":"vs-bridge-fail","turn_id":"t_bfail_1","focus_wt_pid":61001,"engine_mode":"agy_subagent","client_platform":"android","client_flavor":"voiceBeta","text":"打开隐藏设置"
	}`)))
	failBody := rrFail.Body.String()
	if strings.Contains(failBody, "已为你打开隐藏设置页面") {
		t.Fatalf("invalid subagent ui_action MUST overwrite replyText before delta, got: %s", failBody)
	}
	if strings.Contains(failBody, "event: ui_action") || strings.Contains(failBody, "event: hangup") {
		t.Fatalf("invalid subagent ui_action MUST NOT emit ui_action or hangup, got: %s", failBody)
	}
	if !strings.Contains(failBody, "未找到对应的设置入口") {
		t.Fatalf("expected deterministic server refusal in delta, got: %s", failBody)
	}

	// 4. End-to-end agy_subagent: valid voice_voiceprint appends spoken_hint and emits ui_action before done.
	bOK := setupBridge("vs-bridge-ok")
	defer bOK.Close()
	go func() {
		turn, _, _ := bOK.waitForTurn(context.Background())
		if turn != nil {
			bOK.submitReply(voiceBridgeReplyMsg{
				TurnID:     turn.TurnID,
				Text:       "好的，正在打开。",
				UIAction:   "open_settings",
				UITargetID: "voice_voiceprint",
			})
		}
	}()
	rrOK := httptest.NewRecorder()
	mux.ServeHTTP(rrOK, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
		"voice_session_id":"vs-bridge-ok","turn_id":"t_bok_1","focus_wt_pid":61001,"engine_mode":"agy_subagent","client_platform":"android","client_flavor":"voiceBeta","text":"打开声纹设置"
	}`)))
	okEvents := parseSSEEventsForNavTest(rrOK.Body.String())
	deltaIdx, uiIdx, doneIdx := -1, -1, -1
	var combinedDelta strings.Builder
	for i, ev := range okEvents {
		switch ev.Event {
		case "delta":
			deltaIdx = i
			var d struct{ Text string }
			_ = json.Unmarshal([]byte(ev.Data), &d)
			combinedDelta.WriteString(d.Text)
		case "ui_action":
			uiIdx = i
		case "done":
			doneIdx = i
		}
	}
	if deltaIdx < 0 || uiIdx < 0 || doneIdx < 0 || !(deltaIdx < uiIdx && uiIdx < doneIdx) {
		t.Fatalf("expected delta(%d) < ui_action(%d) < done(%d), body=%s", deltaIdx, uiIdx, doneIdx, rrOK.Body.String())
	}
	if !strings.Contains(combinedDelta.String(), voiceVoiceprintSpokenHint) {
		t.Fatalf("expected voiceprint spoken_hint appended to agy_subagent replyText, got %q", combinedDelta.String())
	}

	// 5. End-to-end agy_subagent under tool_mode="off": must reject ui_action & overwrite replyText.
	bOff := setupBridge("vs-bridge-off")
	defer bOff.Close()
	go func() {
		turn, _, _ := bOff.waitForTurn(context.Background())
		if turn != nil {
			bOff.submitReply(voiceBridgeReplyMsg{
				TurnID:     turn.TurnID,
				Text:       "好的，已打开外观设置。",
				UIAction:   "open_settings",
				UITargetID: "appearance_theme",
			})
		}
	}()
	rrOff := httptest.NewRecorder()
	mux.ServeHTTP(rrOff, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
		"voice_session_id":"vs-bridge-off","turn_id":"t_boff_1","focus_wt_pid":61001,"engine_mode":"agy_subagent","tool_mode":"off","client_platform":"android","client_flavor":"voiceBeta","text":"打开外观设置"
	}`)))
	offBody := rrOff.Body.String()
	if strings.Contains(offBody, "event: ui_action") || !strings.Contains(offBody, "纯对话模式") {
		t.Fatalf("agy_subagent under tool_mode=off MUST block ui_action and overwrite replyText, got: %s", offBody)
	}

	// 6. P1-2 regression: mutual-exclusion rejection (propose + save_draft + ui_action) MUST NOT emit ui_action
	// or overwrite refusal speech.
	bMutex := setupBridge("vs-bridge-mutex")
	defer bMutex.Close()
	go func() {
		turn, _, _ := bMutex.waitForTurn(context.Background())
		if turn != nil {
			bMutex.submitReply(voiceBridgeReplyMsg{
				TurnID:        turn.TurnID,
				Text:          "都处理好了。",
				ProposePrompt: "修改登录模块",
				SaveDraftText: "记录草稿",
				UIAction:      "open_settings",
				UITargetID:    "appearance_theme",
			})
		}
	}()
	rrMutex := httptest.NewRecorder()
	mux.ServeHTTP(rrMutex, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
		"voice_session_id":"vs-bridge-mutex","turn_id":"t_bmutex_1","focus_wt_pid":61001,"engine_mode":"agy_subagent","client_platform":"android","client_flavor":"voiceBeta","text":"同时存草稿和派单并打开设置"
	}`)))
	mutexBody := rrMutex.Body.String()
	if strings.Contains(mutexBody, "event: ui_action") {
		t.Fatalf("blocked propose+save_draft turn MUST NOT emit ui_action, got: %s", mutexBody)
	}
	if !strings.Contains(mutexBody, "不能同时写入草稿和发起派单") {
		t.Fatalf("blocked propose+save_draft refusal speech must be preserved, got: %s", mutexBody)
	}

	// 7. P1-2 regression: successful save_draft + invalid ui_action MUST preserve draft receipt and append nav error.
	bMixed := setupBridge("vs-bridge-mixed")
	defer bMixed.Close()
	vc.setInputDraftFn = func(convID string, wtPID uint32, text string) (ServerSessionDraft, error) {
		return ServerSessionDraft{Text: text, UpdatedAt: vc.now().UnixMilli()}, nil
	}
	go func() {
		turn, _, _ := bMixed.waitForTurn(context.Background())
		if turn != nil {
			bMixed.submitReply(voiceBridgeReplyMsg{
				TurnID:        turn.TurnID,
				Text:          "",
				SaveDraftText: "待会儿重构缓存层",
				UIAction:      "open_settings",
				UITargetID:    "ghost_page",
				Hangup:        true,
			})
		}
	}()
	rrMixed := httptest.NewRecorder()
	mux.ServeHTTP(rrMixed, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(`{
		"voice_session_id":"vs-bridge-mixed","turn_id":"t_bmixed_1","focus_wt_pid":61001,"engine_mode":"agy_subagent","client_platform":"android","client_flavor":"voiceBeta","text":"记进草稿顺便打开不存在页面"
	}`)))
	mixedBody := rrMixed.Body.String()
	if !strings.Contains(mixedBody, "event: draft_updated") || !strings.Contains(mixedBody, "输入框草稿") {
		t.Fatalf("draft_saved receipt MUST be preserved when co-occurring ui_action fails, got: %s", mixedBody)
	}
	if !strings.Contains(mixedBody, "另外，未找到对应的设置入口") {
		t.Fatalf("expected appended nav failure reason after draft receipt, got: %s", mixedBody)
	}
	if strings.Contains(mixedBody, "event: ui_action") || strings.Contains(mixedBody, "event: hangup") {
		t.Fatalf("invalid co-occurring ui_action MUST NOT emit ui_action or hangup, got: %s", mixedBody)
	}
}

func TestVoiceNav_SingleTurnLimitAndWave2RegistryParity(t *testing.T) {
	// 1. Single-turn UI action cap = 1 (independent of hasWriteActionUsed).
	vc := newVoiceConciergeManager(VoiceConfig{Enabled: true}, nil, nil)
	ctx := newVoiceNavTestContext("android", "voiceBeta", 0, "打开设置", "t-cap", false)
	st := &voiceTurnActionState{}
	out1, _, _, _, _, _ := vc.executeToolWithTurnState(ctx, "vs-cap", voiceToolNameNavigateAppUI, `{"action":"open_settings","target_id":"appearance_theme"}`, st)
	if !strings.Contains(out1, `"status":"ready"`) || st.uiActionsUsed != 1 || st.pendingUIAction == nil {
		t.Fatalf("first navigate_app_ui should succeed, got out=%s st=%+v", out1, st)
	}
	if st.hasWriteActionUsed() {
		t.Fatalf("navigate_app_ui MUST remain independent from hasWriteActionUsed()")
	}
	out2, _, _, _, _, _ := vc.executeToolWithTurnState(ctx, "vs-cap", voiceToolNameNavigateAppUI, `{"action":"open_settings","target_id":"downloads"}`, st)
	if !strings.Contains(out2, `"status":"limit_reached"`) || st.pendingUIAction.TargetID != "appearance_theme" {
		t.Fatalf("second navigate_app_ui must hit limit_reached without overwriting pendingUIAction, got out=%s pending=%+v", out2, st.pendingUIAction)
	}

	// 2. Wave 2 Core compact schema vs full voiceConciergeToolDefs() 100% parity for navigate_app_ui.
	fullByName := voiceFullToolDefsByName()
	compactByName := voiceCoreCompactToolDefs()
	fullNav, okFull := fullByName[voiceToolNameNavigateAppUI]
	compactNav, okCompact := compactByName[voiceToolNameNavigateAppUI]
	if !okFull || !okCompact {
		t.Fatalf("navigate_app_ui missing: full=%v compact=%v", okFull, okCompact)
	}
	fParams := fullNav["function"].(map[string]any)["parameters"].(map[string]any)
	cParams := compactNav["function"].(map[string]any)["parameters"].(map[string]any)
	if !reflect.DeepEqual(cParams["required"], fParams["required"]) {
		t.Fatalf("navigate_app_ui required mismatch: compact=%v full=%v", cParams["required"], fParams["required"])
	}
	fProps := fParams["properties"].(map[string]any)
	cProps := cParams["properties"].(map[string]any)
	if len(cProps) != len(fProps) {
		t.Fatalf("navigate_app_ui prop count mismatch: compact=%d full=%d", len(cProps), len(fProps))
	}
	for k, fv := range fProps {
		cv, ok := cProps[k]
		if !ok {
			t.Fatalf("compact navigate_app_ui missing prop %q", k)
		}
		fm := fv.(map[string]any)
		cm := cv.(map[string]any)
		if cm["type"] != fm["type"] || !reflect.DeepEqual(cm["enum"], fm["enum"]) {
			t.Fatalf("navigate_app_ui.%s parity mismatch: compact=%+v full=%+v", k, cm, fm)
		}
	}
	// Verify gated, auto, off modes.
	gatedDefs, _ := selectVoiceToolsForTurn(voiceToolSelectInput{ToolMode: "gated", UserText: "帮我打开外观设置"})
	autoDefs, _ := selectVoiceToolsForTurn(voiceToolSelectInput{ToolMode: "auto", UserText: "你好"})
	offDefs, _ := selectVoiceToolsForTurn(voiceToolSelectInput{ToolMode: "off", UserText: "打开外观设置"})
	if !containsString(extractToolNamesFromDefs(gatedDefs), voiceToolNameNavigateAppUI) {
		t.Fatalf("gated mode must mount navigate_app_ui")
	}
	if !containsString(extractToolNamesFromDefs(autoDefs), voiceToolNameNavigateAppUI) || len(autoDefs) != 16 {
		t.Fatalf("auto mode must mount all 16 tools including navigate_app_ui, got %d", len(autoDefs))
	}
	if len(offDefs) != 0 {
		t.Fatalf("off mode must mount 0 tools, got %d", len(offDefs))
	}

	// Verify concurrent cache access under -race.
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			tid := fmt.Sprintf("race_%d", id)
			vc.putTurnCacheWithUIAction("vs-race", tid, "ok", nil, nil, nil, &voiceUIActionEvent{
				ActionID:    "uia_" + tid + "_1",
				Type:        voiceUIActionTypeOpenSettings,
				TargetID:    "appearance_theme",
				IssuedAtMs:  vc.now().UnixMilli(),
				ExpiresAtMs: vc.now().UnixMilli() + voiceUIActionTTLMs,
			})
			if got := vc.getTurnCache("vs-race", tid); got != nil && got.UIAction != nil {
				got.UIAction.TargetID = "tampered"
			}
		}(g)
	}
	wg.Wait()
}

func TestVoiceNav_MixedToolTurnCacheAndLimitReachedCancelHangup(t *testing.T) {
	// Case A: Same-turn dispatch success (auto_dispatched or pending_dispatch) + navigate_app_ui failure
	// MUST preserve autoDispatchedEv / pendingDraft in turnCache and replay cleanly, AND mark turnFinished=true.
	t.Run("dispatch_auto_success_plus_nav_failure_preserves_turn_cache", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"好的，我来处理。\"}}]}\n\n")
			tcPayload := `[{"index":0,"id":"c_disp","type":"function","function":{"name":"propose_dispatch_to_agent","arguments":"{\"wt_pid\":52001,\"structured_prompt\":\"查询最近构建状态\",\"summary\":\"查询最近构建状态\",\"read_only_query\":true}"}},{"index":1,"id":"c_nav","type":"function","function":{"name":"navigate_app_ui","arguments":"{\"action\":\"open_settings\",\"target_id\":\"ghost_missing_page\"}"}}]`
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":%s},\"finish_reason\":\"tool_calls\"}]}\n\n", tcPayload)
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		now := time.Date(2027, 1, 2, 13, 0, 0, 0, time.UTC)
		vc := newVoiceConciergeManager(VoiceConfig{
			Enabled:   true,
			APIBase:   srv.URL,
			Model:     "vendor/test-fast",
			APIFormat: "openai",
			NoKey:     true,
		}, nil, nil)
		vc.skipIPCheckForTest = true
		vc.tts.disablePrewarm = true
		vc.httpClient = srv.Client()
		vc.nowFn = func() time.Time { return now }
		vc.listTabsFn = func() []AgyTabSummary {
			return []AgyTabSummary{
				{
					WTPID:          52001,
					HasAgy:         true,
					Provider:       "agy",
					ConversationID: "52001aaa-0000-0000-0000-000000000001",
					Title:          "主会话",
					Cwd:            "/workspace/app",
				},
			}
		}
		vc.dispatchFn = func(ctx context.Context, targetCID string, targetPID uint32, text string, enqueueIfBusy bool, targetState string) (string, error) {
			return "sent", nil
		}
		// Seed a prior heavy tool chain to verify stepActionReceipt fast-path sets turnFinished=true and clears it.
		vc.setSessionRecentHeavyTools("vs-mixed-auto", []string{"read_project_context"})

		mux := http.NewServeMux()
		vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

		bodyStr := `{"voice_session_id":"vs-mixed-auto","turn_id":"turn_mixed_auto_1","focus_wt_pid":52001,"client_platform":"android","client_flavor":"voiceBeta","text":"帮我查构建状态顺便打开不存在的设置"}`
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(bodyStr)))
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d %s", rr.Code, rr.Body.String())
		}
		body := rr.Body.String()
		if !strings.Contains(body, "event: auto_dispatched") {
			t.Fatalf("expected live auto_dispatched event, got: %s", body)
		}
		if strings.Contains(body, "event: ui_action") {
			t.Fatalf("failed navigate_app_ui must not emit ui_action, got: %s", body)
		}
		if !strings.Contains(body, "未找到对应的设置入口") {
			t.Fatalf("expected deterministic nav failure receipt in SSE delta, got: %s", body)
		}

		cached := vc.getTurnCache("vs-mixed-auto", "turn_mixed_auto_1")
		if cached == nil || cached.AutoDispatched == nil || cached.AutoDispatched.TargetWTPID != 52001 {
			t.Fatalf("turnCache MUST preserve autoDispatchedEv on stepActionReceipt fast-path, got: %+v", cached)
		}
		if cached.UIAction != nil {
			t.Fatalf("failed nav must not populate cached UIAction, got: %+v", cached.UIAction)
		}
		if prevHeavy := vc.getSessionRecentHeavyTools("vs-mixed-auto"); len(prevHeavy) != 0 {
			t.Fatalf("stepActionReceipt fast-path must mark turnFinished=true and clear prior heavy tools, got: %v", prevHeavy)
		}

		rrReplay := httptest.NewRecorder()
		mux.ServeHTTP(rrReplay, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(bodyStr)))
		if !strings.Contains(rrReplay.Body.String(), "event: auto_dispatched") || !strings.Contains(rrReplay.Body.String(), `"replayed":true`) {
			t.Fatalf("turnCache replay must re-emit preserved auto_dispatched, got: %s", rrReplay.Body.String())
		}
		if calls.Load() != 1 {
			t.Fatalf("expected single upstream call including replay, got %d", calls.Load())
		}
	})

	t.Run("dispatch_pending_draft_plus_nav_failure_preserves_turn_cache", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"收到，我来整理。\"}}]}\n\n")
			tcPayload := `[{"index":0,"id":"c_draft","type":"function","function":{"name":"propose_dispatch_to_agent","arguments":"{\"wt_pid\":52002,\"structured_prompt\":\"给登录接口补充限流测试\",\"summary\":\"给登录接口补充限流测试\",\"read_only_query\":false}"}},{"index":1,"id":"c_nav","type":"function","function":{"name":"navigate_app_ui","arguments":"{\"action\":\"open_settings\",\"target_id\":\"ghost_missing_page\"}"}}]`
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":%s},\"finish_reason\":\"tool_calls\"}]}\n\n", tcPayload)
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		now := time.Date(2027, 1, 2, 13, 5, 0, 0, time.UTC)
		vc := newVoiceConciergeManager(VoiceConfig{
			Enabled:   true,
			APIBase:   srv.URL,
			Model:     "vendor/test-fast",
			APIFormat: "openai",
			NoKey:     true,
		}, nil, nil)
		vc.skipIPCheckForTest = true
		vc.tts.disablePrewarm = true
		vc.httpClient = srv.Client()
		vc.nowFn = func() time.Time { return now }
		vc.listTabsFn = func() []AgyTabSummary {
			return []AgyTabSummary{
				{
					WTPID:          52002,
					HasAgy:         true,
					Provider:       "agy",
					ConversationID: "52002bbb-0000-0000-0000-000000000002",
					Title:          "主会话",
					Cwd:            "/workspace/app",
				},
			}
		}

		mux := http.NewServeMux()
		vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

		bodyStr := `{"voice_session_id":"vs-mixed-draft","turn_id":"turn_mixed_draft_1","focus_wt_pid":52002,"client_platform":"android","client_flavor":"voiceBeta","text":"帮我改登录限流顺便打开不存在的设置"}`
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(bodyStr)))
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d %s", rr.Code, rr.Body.String())
		}
		if !strings.Contains(rr.Body.String(), "event: pending_dispatch") {
			t.Fatalf("expected live pending_dispatch event, got: %s", rr.Body.String())
		}

		cached := vc.getTurnCache("vs-mixed-draft", "turn_mixed_draft_1")
		if cached == nil || cached.Pending == nil || cached.Pending.TargetWTPID != 52002 {
			t.Fatalf("turnCache MUST preserve pendingDraft on stepActionReceipt fast-path, got: %+v", cached)
		}

		rrReplay := httptest.NewRecorder()
		mux.ServeHTTP(rrReplay, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(bodyStr)))
		if !strings.Contains(rrReplay.Body.String(), "event: pending_dispatch") || !strings.Contains(rrReplay.Body.String(), `"replayed":true`) {
			t.Fatalf("turnCache replay must re-emit preserved pending_dispatch, got: %s", rrReplay.Body.String())
		}
		if calls.Load() != 1 {
			t.Fatalf("expected single upstream call including replay, got %d", calls.Load())
		}
	})

	// Case B: Same-step 1st navigate_app_ui succeeds + 2nd navigate_app_ui hits limit_reached + end_voice_call:
	// CancelHangup MUST cancel hangup WITHOUT clearing the 1st pendingUIAction, MUST emit 1st ui_action
	// before done, and MUST preserve it in turnCache for replay.
	t.Run("first_nav_success_second_limit_reached_with_hangup_preserves_first_ui_action", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"好的，帮您打开声纹设置和下载管理，再见。\"}}]}\n\n")
			tcPayload := `[{"index":0,"id":"c_nav1","type":"function","function":{"name":"navigate_app_ui","arguments":"{\"action\":\"open_settings\",\"target_id\":\"voice_voiceprint\"}"}},{"index":1,"id":"c_nav2","type":"function","function":{"name":"navigate_app_ui","arguments":"{\"action\":\"open_settings\",\"target_id\":\"downloads\"}"}},{"index":2,"id":"c_hang","type":"function","function":{"name":"end_voice_call","arguments":"{\"reason\":\"user_requested\",\"farewell_text\":\"再见。\"}"}}]`
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":%s},\"finish_reason\":\"tool_calls\"}]}\n\n", tcPayload)
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		now := time.Date(2027, 1, 2, 13, 10, 0, 0, time.UTC)
		vc := newVoiceConciergeManager(VoiceConfig{
			Enabled:   true,
			APIBase:   srv.URL,
			Model:     "vendor/test-fast",
			APIFormat: "openai",
			NoKey:     true,
		}, nil, nil)
		vc.skipIPCheckForTest = true
		vc.tts.disablePrewarm = true
		vc.httpClient = srv.Client()
		vc.nowFn = func() time.Time { return now }

		mux := http.NewServeMux()
		vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

		bodyStr := `{"voice_session_id":"vs-limit-hang","turn_id":"turn_lim_hang_1","client_platform":"android","client_flavor":"voiceBeta","text":"打开声纹设置再打开下载管理然后挂断"}`
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(bodyStr)))
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d %s", rr.Code, rr.Body.String())
		}
		events := parseSSEEventsForNavTest(rr.Body.String())
		uiIdx, doneIdx := -1, -1
		uiCount := 0
		var uiEv voiceUIActionEvent
		var deltaText strings.Builder
		for i, ev := range events {
			switch ev.Event {
			case "delta":
				var d struct{ Text string }
				_ = json.Unmarshal([]byte(ev.Data), &d)
				deltaText.WriteString(d.Text)
			case "ui_action":
				uiCount++
				uiIdx = i
				_ = json.Unmarshal([]byte(ev.Data), &uiEv)
			case "hangup":
				t.Fatalf("limit_reached CancelHangup MUST cancel same-turn hangup, got body=%s", rr.Body.String())
			case "done":
				doneIdx = i
			}
		}
		if uiCount != 1 {
			t.Fatalf("expected 1st successful ui_action to be emitted once, got %d (body=%s)", uiCount, rr.Body.String())
		}
		if uiIdx < 0 || doneIdx < 0 || !(uiIdx < doneIdx) {
			t.Fatalf("expected ui_action(%d) < done(%d)", uiIdx, doneIdx)
		}
		if uiEv.TargetID != "voice_voiceprint" || uiEv.Section != "voiceprint" {
			t.Fatalf("expected 1st ui_action voice_voiceprint to be preserved, got %+v", uiEv)
		}
		if !strings.Contains(deltaText.String(), "单轮至多执行一次界面跳转操作") {
			t.Fatalf("expected limit_reached correction prompt in delta, got %q", deltaText.String())
		}
		if !strings.Contains(deltaText.String(), "挂断当前通话后点击开始录入") {
			t.Fatalf("expected voiceprint spoken_hint preserved in delta, got %q", deltaText.String())
		}

		cached := vc.getTurnCache("vs-limit-hang", "turn_lim_hang_1")
		if cached == nil || cached.UIAction == nil || cached.UIAction.TargetID != "voice_voiceprint" {
			t.Fatalf("turnCache MUST preserve 1st UIAction on limit_reached CancelHangup, got %+v", cached)
		}
		if cached.Hangup != nil {
			t.Fatalf("cancelled hangup must not be cached, got %+v", cached.Hangup)
		}

		rrReplay := httptest.NewRecorder()
		mux.ServeHTTP(rrReplay, httptest.NewRequest(http.MethodPost, "/api/voice/chat", strings.NewReader(bodyStr)))
		replayBody := rrReplay.Body.String()
		if !strings.Contains(replayBody, "event: ui_action") || !strings.Contains(replayBody, `"target_id":"voice_voiceprint"`) || !strings.Contains(replayBody, `"replayed":true`) {
			t.Fatalf("turnCache replay must re-emit preserved 1st ui_action, got: %s", replayBody)
		}
		if strings.Contains(replayBody, "event: hangup") {
			t.Fatalf("turnCache replay must NOT emit cancelled hangup, got: %s", replayBody)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected single upstream call including replay, got %d", calls.Load())
		}
	})
}
