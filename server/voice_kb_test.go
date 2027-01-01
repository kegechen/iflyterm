package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestVoiceKB_SchemaAndHygiene(t *testing.T) {
	// 1. Embedded JSON size ceiling <= 120 KB.
	if len(embeddedHelpKBJSON) == 0 {
		t.Fatal("embeddedHelpKBJSON is empty")
	}
	if len(embeddedHelpKBJSON) > 120*1024 {
		t.Fatalf("embeddedHelpKBJSON size %d exceeds 120KB ceiling", len(embeddedHelpKBJSON))
	}

	rawStr := string(embeddedHelpKBJSON)
	lowRaw := strings.ToLower(rawStr)

	// 2. Zero legacy codenames (constructed via concat to keep test itself clean).
	for _, forbidden := range []string{"wt-" + "mirror", "wt_" + "mirror"} {
		if strings.Contains(lowRaw, forbidden) {
			t.Fatalf("KB contains forbidden legacy codename %q", forbidden)
		}
	}

	// 3. Zero RFC1918 private IPv4 addresses (boundary-aware so SemVer like v1.10.0 is never flagged).
	reRFC1918 := regexp.MustCompile(`(?:^|[^0-9.])(?:10\.\d{1,3}|192\.168|172\.(?:1[6-9]|2\d|3[01]))\.\d{1,3}\.\d{1,3}(?:[^0-9.]|$)`)
	if loc := reRFC1918.FindString(rawStr); loc != "" {
		t.Fatalf("KB contains forbidden RFC1918 private IP: %q", loc)
	}

	// 4. Zero personal/dev machine paths or secret prefixes (generic patterns only; no fixed drive letters or usernames).
	reLocalDrivePath := regexp.MustCompile(`(?i)\b[A-Z]:[/\\](?:Users|src|workspace)[/\\]`)
	if loc := reLocalDrivePath.FindString(rawStr); loc != "" {
		t.Fatalf("KB contains forbidden local drive path: %q", loc)
	}
	for _, forbidden := range []string{"/Users/", "/home/", "sk-", "ghp_", "AIza", "ift1."} {
		if strings.Contains(rawStr, forbidden) {
			t.Fatalf("KB contains forbidden path or secret pattern %q", forbidden)
		}
	}

	// 5. Parse & structural schema validation.
	idx := buildVoiceKBIndex(embeddedHelpKBJSON)
	if idx.loadErr != nil {
		t.Fatalf("failed to parse embedded KB: %v", idx.loadErr)
	}
	if idx.doc.SchemaVersion != 1 {
		t.Fatalf("unexpected schema_version: %d", idx.doc.SchemaVersion)
	}
	if len(idx.doc.Entries) != 28 {
		t.Fatalf("expected exactly 28 KB entries, got %d", len(idx.doc.Entries))
	}

	seenIDs := make(map[string]bool, len(idx.doc.Entries))
	requiredPlatforms := []string{"android", "ios", "web_desktop", "web_mobile", "cli"}
	for _, e := range idx.doc.Entries {
		if e.ID == "" {
			t.Fatal("KB entry has empty id")
		}
		if seenIDs[e.ID] {
			t.Fatalf("duplicate KB entry id %q", e.ID)
		}
		seenIDs[e.ID] = true
		if !voiceKBAllowedCategories[e.Category] {
			t.Fatalf("entry %q has invalid category %q", e.ID, e.Category)
		}
		if strings.TrimSpace(e.Title) == "" || strings.TrimSpace(e.SummarySpoken) == "" {
			t.Fatalf("entry %q missing title or summary_spoken", e.ID)
		}
		if e.MinServerVersion != "" {
			if _, ok := compareSemverFull(e.MinServerVersion, "v0.0.0"); !ok {
				t.Fatalf("entry %q has invalid min_server_version %q", e.ID, e.MinServerVersion)
			}
		}
		if e.MinClientVersion != "" {
			if _, ok := compareSemverFull(e.MinClientVersion, "v0.0.0"); !ok {
				t.Fatalf("entry %q has invalid min_client_version %q", e.ID, e.MinClientVersion)
			}
		}
		if e.RequiresFlavor != "" && e.RequiresFlavor != "voiceBeta" && e.RequiresFlavor != "standard" {
			t.Fatalf("entry %q has invalid requires_flavor %q", e.ID, e.RequiresFlavor)
		}
		for pk := range e.Platforms {
			if !voiceKBAllowedPlatforms[pk] {
				t.Fatalf("entry %q has invalid platform key %q", e.ID, pk)
			}
		}
		for _, pk := range requiredPlatforms {
			p, ok := e.Platforms[pk]
			if !ok || strings.TrimSpace(p.StepsSpoken) == "" {
				t.Fatalf("entry %q missing platform %q steps_spoken", e.ID, pk)
			}
		}

		// 6. Full 28-entry x 5-platform x 3-OS scrubVoiceToolOutput zero-false-redaction gate.
		for _, pk := range requiredPlatforms {
			for _, osName := range []string{"windows", "darwin", "linux"} {
				env := voiceClientEnv{
					ServerVersion:  "v1.2.1",
					ServerOS:       osName,
					ClientPlatform: pk,
					ClientVersion:  "1.2.1-beta",
					ClientFlavor:   "voiceBeta",
					EnvSource:      "body",
				}
				item := renderVoiceKBItem(e, pk, env)
				out := marshalVoiceKBResultWithBudget(voiceKBResult{
					Matched: true,
					EnvSummary: voiceKBEnvSummary{
						ServerVersion:  env.ServerVersion,
						ServerOS:       env.ServerOS,
						ClientPlatform: env.ClientPlatform,
						TargetPlatform: pk,
						ClientVersion:  env.ClientVersion,
						ClientFlavor:   env.ClientFlavor,
					},
					Items: []voiceKBItemOut{item},
				}, voiceKBMaxOutputRunes)
				if !json.Valid([]byte(out)) {
					t.Fatalf("entry %q platform %q os %q produced invalid JSON", e.ID, pk, osName)
				}
				if utf8.RuneCountInString(out) > voiceKBMaxOutputRunes {
					t.Fatalf("entry %q platform %q os %q exceeded rune budget: %d", e.ID, pk, osName, utf8.RuneCountInString(out))
				}
				if scrubbed := scrubVoiceToolOutput(out); scrubbed != out {
					t.Fatalf("entry %q platform %q os %q triggered false redaction in scrubVoiceToolOutput!\norig: %s\nscrub: %s", e.ID, pk, osName, out, scrubbed)
				}
			}
		}
	}
}

func TestVoiceKB_RecallMatrix(t *testing.T) {
	// Warm sync.Once index before measuring per-query latency.
	_ = getVoiceKBIndex()

	env := voiceClientEnv{
		ServerVersion:  "v1.2.1",
		ServerOS:       "windows",
		ClientPlatform: "android",
		ClientVersion:  "1.2.1-beta",
		ClientFlavor:   "voiceBeta",
		EnvSource:      "body",
	}

	cases := []struct {
		name   string
		query  string
		wantID string
	}{
		{"remote_meeting", "如何发起远程会议", "roundtable_start"},
		{"roundtable_direct", "怎么开圆桌讨论", "roundtable_start"},
		{"roundtable_asr", "怎么开远桌", "roundtable_start"},
		{"role_setup", "如何设置角色", "role_setup_and_guard"},
		{"role_setup_asr", "怎么给绘画设角色", "role_setup_and_guard"},
		{"role_filter_bar", "顶部角色筛选栏怎么打开", "role_filter_bar_toggle"},
		{"fed_cross_host", "如何跨机接入", "fed_host_pairing"},
		{"fed_cross_asr", "怎么跨级配对两台电脑", "fed_host_pairing"},
		{"fed_expose_tier", "跨机暴露权限只读和受控怎么设", "fed_session_expose_tiers"},
		{"compound_s1b", "s1-b 排队引导切换条怎么用", "composer_steer_queue_and_slash"},
		{"compound_m35", "m3.5 跨机高危命令怎么审批", "fed_cross_mention_and_approval"},
		{"compound_altp", "alt+p 整理需求怎么用", "composer_ai_polish_and_undo"},
		{"compound_403_exp", "403 exposure_closed 报错怎么修", "fed_cross_mention_and_approval"},
		{"compound_409_auth", "409 pending_auth_prompt 消息发不出去", "troubleshoot_send_and_queue"},
		{"asr_relay_503", "中专离线 503 怎么办", "troubleshoot_connect_and_relay"},
		{"asr_ios", "水果机能用吗", "ios_platform_support"},
		{"platform_matrix", "正式版和体验版有什么区别", "platform_capability_matrix"},
		{"install_pc", "怎么安装电脑端", "install_and_first_start"},
		{"daemon_restart", "怎么重启电脑守护 web-daemon", "daemon_service_manage"},
		{"pair_qr", "怎么扫码配对电脑", "pair_modes_and_relay"},
		{"p2p_accel", "P2P 直连加速策略怎么切", "p2p_direct_accel"},
		{"remote_web_qr", "公网远程网页怎么扫码登录", "remote_web_qr_login"},
		{"alias_rename", "怎么给会话起别名", "alias_and_mention_five_states"},
		{"queue_asr", "代发队列怎么看", "queue_and_peer_collab"},
		{"voiceprint_asr", "开车播报老被打断声文怎么录", "voice_bargein_and_voiceprint"},
		{"bluetooth_route", "蓝牙声音发闷怎么调", "voice_bluetooth_route_and_eou"},
		{"offline_longpress", "空框长按纯离线语音怎么用", "composer_offline_longpress_stt"},
		{"session_files", "会话里的历史文件在哪找", "session_files_hub"},
		{"beta_sync", "怎么开启 Beta 体验版双端联动", "upgrade_rollback_and_beta_sync"},
		{"doctor_bundle", "怎么跑系统体检导出诊断日志", "doctor_health_and_diag_bundle"},
		{"web_no_mic", "网页端看不到麦克风按钮怎么办", "troubleshoot_voice_and_audio"},
	}

	var totalDur time.Duration
	for _, tc := range cases {
		start := time.Now()
		raw := lookupIFlyTermHelp(voiceKBQueryArgs{Query: tc.query}, env)
		elapsed := time.Since(start)
		totalDur += elapsed

		if elapsed >= 5*time.Millisecond {
			t.Fatalf("case %q took %v (>= 5ms)", tc.name, elapsed)
		}
		if !json.Valid([]byte(raw)) {
			t.Fatalf("case %q returned invalid JSON: %s", tc.name, raw)
		}
		if utf8.RuneCountInString(raw) > voiceKBMaxOutputRunes {
			t.Fatalf("case %q exceeded %d runes: got %d", tc.name, voiceKBMaxOutputRunes, utf8.RuneCountInString(raw))
		}
		var res voiceKBResult
		if err := json.Unmarshal([]byte(raw), &res); err != nil {
			t.Fatalf("case %q unmarshal failed: %v", tc.name, err)
		}
		if !res.Matched || len(res.Items) == 0 {
			t.Fatalf("case %q (%q) did not match; raw=%s", tc.name, tc.query, raw)
		}
		found := false
		for _, it := range res.Items {
			if it.ID == tc.wantID {
				found = true
				break
			}
		}
		if !found {
			ids := make([]string, 0, len(res.Items))
			for _, it := range res.Items {
				ids = append(ids, it.ID)
			}
			t.Fatalf("case %q (%q): want %q in Top-2, got %v", tc.name, tc.query, tc.wantID, ids)
		}
	}
	avg := totalDur / time.Duration(len(cases))
	if avg >= 2*time.Millisecond {
		t.Fatalf("average KB lookup latency too high: %v", avg)
	}
}

func TestVoiceKB_PlatformRouting(t *testing.T) {
	androidEnv := voiceClientEnv{
		ServerVersion:  "v1.2.1",
		ServerOS:       "windows",
		ClientPlatform: "android",
		ClientVersion:  "1.2.1-beta",
		ClientFlavor:   "voiceBeta",
		EnvSource:      "body",
	}

	// 1. Android asks roundtable -> Android buttons only, no Web buttons mixed in.
	var res1 voiceKBResult
	if err := json.Unmarshal([]byte(lookupIFlyTermHelp(voiceKBQueryArgs{Query: "怎么发起圆桌讨论"}, androidEnv)), &res1); err != nil {
		t.Fatal(err)
	}
	if !res1.Matched || res1.EnvSummary.TargetPlatform != "android" || res1.EnvSummary.PlatformOverridden {
		t.Fatalf("unexpected android routing: %+v", res1.EnvSummary)
	}
	if !strings.Contains(res1.Items[0].StepsSpoken, "启动圆桌讨论") || strings.Contains(res1.Items[0].StepsSpoken, "左侧栏") {
		t.Fatalf("android roundtable steps should only contain Android UI path, got: %s", res1.Items[0].StepsSpoken)
	}

	// 2. Android explicitly asks about Web -> overrides to web_desktop.
	var res2 voiceKBResult
	if err := json.Unmarshal([]byte(lookupIFlyTermHelp(voiceKBQueryArgs{Query: "网页端怎么开圆桌"}, androidEnv)), &res2); err != nil {
		t.Fatal(err)
	}
	if !res2.Matched || res2.EnvSummary.TargetPlatform != "web_desktop" || !res2.EnvSummary.PlatformOverridden {
		t.Fatalf("expected web_desktop override, got %+v", res2.EnvSummary)
	}
	if !strings.Contains(res2.Items[0].StepsSpoken, "开启圆桌讨论") {
		t.Fatalf("expected web_desktop roundtable steps, got: %s", res2.Items[0].StepsSpoken)
	}

	// 3. Android asks restarting desktop daemon -> Android steps + server_os-specific CLI command.
	for _, osCase := range []struct {
		osName  string
		wantCmd string
	}{
		{"windows", "Start-ScheduledTask"},
		{"darwin", "launchctl"},
		{"linux", "systemctl --user"},
	} {
		envOS := androidEnv
		envOS.ServerOS = osCase.osName
		var resOS voiceKBResult
		if err := json.Unmarshal([]byte(lookupIFlyTermHelp(voiceKBQueryArgs{Query: "怎么重启电脑守护"}, envOS)), &resOS); err != nil {
			t.Fatal(err)
		}
		if !resOS.Matched || len(resOS.Items) == 0 || resOS.Items[0].ID != "daemon_service_manage" {
			t.Fatalf("os=%s unexpected daemon match: %+v", osCase.osName, resOS)
		}
		if resOS.EnvSummary.TargetPlatform != "android" {
			t.Fatalf("os=%s expected android target platform, got %s", osCase.osName, resOS.EnvSummary.TargetPlatform)
		}
		if !strings.Contains(resOS.Items[0].CLICommand, osCase.wantCmd) {
			t.Fatalf("os=%s expected cli_command containing %q, got %q", osCase.osName, osCase.wantCmd, resOS.Items[0].CLICommand)
		}
	}

	// 4. iOS user asks generic "怎么用" -> no native app + Safari path.
	iosEnv := voiceClientEnv{
		ServerVersion:  "v1.2.1",
		ServerOS:       "darwin",
		ClientPlatform: "ios",
		EnvSource:      "transport_ua",
	}
	var resIOS voiceKBResult
	if err := json.Unmarshal([]byte(lookupIFlyTermHelp(voiceKBQueryArgs{Query: "怎么用"}, iosEnv)), &resIOS); err != nil {
		t.Fatal(err)
	}
	if !resIOS.Matched || len(resIOS.Items) == 0 || resIOS.Items[0].ID != "ios_platform_support" {
		t.Fatalf("expected ios_platform_support match, got %+v", resIOS)
	}
	if resIOS.Items[0].Supported || !strings.Contains(resIOS.Items[0].StepsSpoken, "Safari") {
		t.Fatalf("expected unsupported + Safari alternative for iOS, got %+v", resIOS.Items[0])
	}
}

func TestVoiceKB_VersionAndFlavorAlerts(t *testing.T) {
	// 1. Old server v1.1.1 asks roundtable (min v1.2.0-rc.1) -> server_upgrade_required.
	var r1 voiceKBResult
	_ = json.Unmarshal([]byte(lookupIFlyTermHelp(voiceKBQueryArgs{Query: "怎么发起圆桌讨论"}, voiceClientEnv{
		ServerVersion:  "v1.1.1",
		ServerOS:       "windows",
		ClientPlatform: "android",
		ClientVersion:  "1.2.1-beta",
		ClientFlavor:   "voiceBeta",
	})), &r1)
	if !r1.Matched || r1.Items[0].ServerUpgradeRequired == "" {
		t.Fatalf("expected server_upgrade_required for v1.1.1 roundtable, got %+v", r1)
	}

	// 2. v1.2.1-beta asks Beta dual-end sync (min v1.2.1) -> triggers upgrade; v1.2.1 -> no alert.
	var r2a, r2b voiceKBResult
	_ = json.Unmarshal([]byte(lookupIFlyTermHelp(voiceKBQueryArgs{Query: "怎么开启 Beta 体验版双端联动"}, voiceClientEnv{
		ServerVersion:  "v1.2.1-beta",
		ServerOS:       "windows",
		ClientPlatform: "android",
		ClientVersion:  "1.2.1-beta",
		ClientFlavor:   "voiceBeta",
	})), &r2a)
	if !r2a.Matched || r2a.Items[0].ID != "upgrade_rollback_and_beta_sync" || r2a.Items[0].ServerUpgradeRequired == "" {
		t.Fatalf("expected server_upgrade_required for v1.2.1-beta on v1.2.1 feature, got %+v", r2a)
	}
	if r2a.Items[0].ClientUpgradeRequired == "" {
		t.Fatalf("expected client_upgrade_required for 1.2.1-beta on v1.2.1 feature, got %+v", r2a)
	}

	_ = json.Unmarshal([]byte(lookupIFlyTermHelp(voiceKBQueryArgs{Query: "怎么开启 Beta 体验版双端联动"}, voiceClientEnv{
		ServerVersion:  "v1.2.1",
		ServerOS:       "windows",
		ClientPlatform: "android",
		ClientVersion:  "1.2.1",
		ClientFlavor:   "standard",
	})), &r2b)
	if !r2b.Matched || r2b.Items[0].ServerUpgradeRequired != "" || r2b.Items[0].ClientUpgradeRequired != "" {
		t.Fatalf("expected zero upgrade alerts on v1.2.1, got %+v", r2b)
	}

	// 3. Local dev build "0.8.0-dev" -> isKBDevVersion == true (no alert), while self_update.go isDevVersion stays false.
	if !isKBDevVersion("0.8.0-dev") {
		t.Fatal("expected isKBDevVersion(\"0.8.0-dev\") == true")
	}
	if isDevVersion("0.8.0-dev") {
		t.Fatal("self_update.go isDevVersion(\"0.8.0-dev\") must remain false")
	}
	var r3 voiceKBResult
	_ = json.Unmarshal([]byte(lookupIFlyTermHelp(voiceKBQueryArgs{Query: "怎么发起圆桌讨论"}, voiceClientEnv{
		ServerVersion:  "0.8.0-dev",
		ServerOS:       "windows",
		ClientPlatform: "android",
		ClientVersion:  "1.2.1-beta",
		ClientFlavor:   "voiceBeta",
	})), &r3)
	if !r3.Matched || r3.Items[0].ServerUpgradeRequired != "" {
		t.Fatalf("dev version 0.8.0-dev must not trigger server_upgrade_required, got %+v", r3)
	}

	// 4. Client version without "v" prefix matches v-prefixed min_client_version equivalently.
	var r4 voiceKBResult
	_ = json.Unmarshal([]byte(lookupIFlyTermHelp(voiceKBQueryArgs{Query: "顶部角色筛选栏怎么打开"}, voiceClientEnv{
		ServerVersion:  "v1.2.1-beta",
		ServerOS:       "windows",
		ClientPlatform: "android",
		ClientVersion:  "1.2.1-beta",
		ClientFlavor:   "voiceBeta",
	})), &r4)
	if !r4.Matched || r4.Items[0].ClientUpgradeRequired != "" {
		t.Fatalf("1.2.1-beta without v prefix should equal v1.2.1-beta, got %+v", r4)
	}

	// 5. Android standard asks about voiceprint (requires voiceBeta) -> flavor_alert.
	var r5 voiceKBResult
	_ = json.Unmarshal([]byte(lookupIFlyTermHelp(voiceKBQueryArgs{Query: "端侧声纹怎么录"}, voiceClientEnv{
		ServerVersion:  "v1.2.1",
		ServerOS:       "windows",
		ClientPlatform: "android",
		ClientVersion:  "1.2.1",
		ClientFlavor:   "standard",
	})), &r5)
	if !r5.Matched || r5.Items[0].ID != "voice_bargein_and_voiceprint" || r5.Items[0].FlavorAlert == "" {
		t.Fatalf("expected flavor_alert for android standard on voiceprint, got %+v", r5)
	}
}

func TestVoiceKB_ResolveClientEnv(t *testing.T) {
	// 1. Body takes precedence over Header, RelayAuth, and UA.
	req1 := httptest.NewRequest(http.MethodPost, "/api/voice/chat", nil)
	req1.Header.Set("X-IFlyTerm-Client-Platform", "web_desktop")
	req1.Header.Set("X-IFlyTerm-Client-Version", "0.9.0")
	req1.Header.Set("X-IFlyTerm-Client-Flavor", "standard")
	req1.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X)")
	env1 := resolveVoiceClientEnv(req1, "android", "1.2.1-beta", "voiceBeta")
	if env1.ClientPlatform != "android" || env1.ClientVersion != "1.2.1-beta" || env1.ClientFlavor != "voiceBeta" || env1.EnvSource != "body" || env1.FlavorInferred {
		t.Fatalf("unexpected body env: %+v", env1)
	}

	// 2. Header overrides Transport & UA.
	req2 := httptest.NewRequest(http.MethodPost, "/api/voice/chat", nil)
	req2.Header.Set("X-IFlyTerm-Client-Platform", "web_mobile")
	req2.Header.Set("X-IFlyTerm-Client-Version", "1.2.0")
	req2.Header.Set("User-Agent", "okhttp/4.12.0")
	env2 := resolveVoiceClientEnv(req2, "", "", "")
	if env2.ClientPlatform != "web_mobile" || env2.ClientVersion != "1.2.0" || env2.EnvSource != "header" {
		t.Fatalf("unexpected header env: %+v", env2)
	}

	// 3. X-IFlyTerm-Client: cli -> cli.
	reqCLI := httptest.NewRequest(http.MethodPost, "/api/voice/chat", nil)
	reqCLI.Header.Set("X-IFlyTerm-Client", "cli")
	envCLI := resolveVoiceClientEnv(reqCLI, "", "", "")
	if envCLI.ClientPlatform != "cli" {
		t.Fatalf("expected cli platform, got %+v", envCLI)
	}

	// 4. RelayAuthFromContext: IsMobileMTLS -> android (inferred voiceBeta for legacy APK).
	reqMobile := httptest.NewRequest(http.MethodPost, "/api/voice/chat", nil)
	reqMobile = reqMobile.WithContext(context.WithValue(reqMobile.Context(), relayDeviceCtxKey, RelayAuthContext{
		Transport:      RelayTransportMobileRelay,
		MobileDeviceID: "dev1",
		MobileDeviceFP: "fp1234",
	}))
	envMobile := resolveVoiceClientEnv(reqMobile, "", "", "")
	if envMobile.ClientPlatform != "android" || envMobile.ClientFlavor != "voiceBeta" || !envMobile.FlavorInferred || envMobile.EnvSource != "transport_ua" {
		t.Fatalf("unexpected mobile mTLS env: %+v", envMobile)
	}

	// 5. RelayAuthFromContext: IsWebGateway + iPhone Safari UA -> ios.
	reqWebIOS := httptest.NewRequest(http.MethodPost, "/api/voice/chat", nil)
	reqWebIOS.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_4 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148 Safari/604.1")
	reqWebIOS = reqWebIOS.WithContext(context.WithValue(reqWebIOS.Context(), relayDeviceCtxKey, RelayAuthContext{
		Transport:    RelayTransportWeb,
		WebSessionID: "ws1",
		GatewayFP:    "gwfp1",
	}))
	envWebIOS := resolveVoiceClientEnv(reqWebIOS, "", "", "")
	if envWebIOS.ClientPlatform != "ios" || envWebIOS.EnvSource != "transport_ua" {
		t.Fatalf("unexpected web gateway iOS env: %+v", envWebIOS)
	}

	// 6. Direct UA fallback: okhttp/4.12.0 -> android; iFlyTerm-Android/1.2.1-beta extracts version; Desktop Chrome -> web_desktop.
	reqOk := httptest.NewRequest(http.MethodPost, "/api/voice/chat", nil)
	reqOk.Header.Set("User-Agent", "okhttp/4.12.0")
	envOk := resolveVoiceClientEnv(reqOk, "", "", "")
	if envOk.ClientPlatform != "android" || !envOk.FlavorInferred {
		t.Fatalf("unexpected okhttp env: %+v", envOk)
	}

	reqUA := httptest.NewRequest(http.MethodPost, "/api/voice/chat", nil)
	reqUA.Header.Set("User-Agent", "iFlyTerm-Android/1.2.1-beta (arm64)")
	envUA := resolveVoiceClientEnv(reqUA, "", "", "")
	if envUA.ClientPlatform != "android" || envUA.ClientVersion != "1.2.1-beta" || envUA.ClientFlavor != "voiceBeta" || envUA.FlavorInferred {
		t.Fatalf("unexpected iFlyTerm-Android UA env: %+v", envUA)
	}

	reqChrome := httptest.NewRequest(http.MethodPost, "/api/voice/chat", nil)
	reqChrome.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/131.0.0.0 Safari/537.36")
	envChrome := resolveVoiceClientEnv(reqChrome, "", "", "")
	if envChrome.ClientPlatform != "web_desktop" {
		t.Fatalf("unexpected desktop chrome env: %+v", envChrome)
	}

	// 7. Invalid / oversized enum injection rejected cleanly.
	reqBad := httptest.NewRequest(http.MethodPost, "/api/voice/chat", nil)
	envBad := resolveVoiceClientEnv(reqBad, "evil_platform_injection_payload_1234567890", "1.0;rm -rf /", "hackerFlavor")
	if envBad.ClientPlatform != "unknown" || envBad.ClientVersion != "" || envBad.ClientFlavor != "" {
		t.Fatalf("expected invalid fields sanitized away, got %+v", envBad)
	}
}

func TestVoiceKB_NegativeNoMatch(t *testing.T) {
	env := defaultVoiceClientEnv()
	for _, q := range []string{"今天天气怎么样", "帮我写个快速排序", "   "} {
		raw := lookupIFlyTermHelp(voiceKBQueryArgs{Query: q}, env)
		var res voiceKBResult
		if err := json.Unmarshal([]byte(raw), &res); err != nil {
			t.Fatalf("query %q invalid json: %v", q, err)
		}
		if res.Matched || len(res.Items) != 0 || res.Hint == "" {
			t.Fatalf("query %q should NOT match, got %+v", q, res)
		}
	}
}

func TestVoiceKB_AntiHallucination(t *testing.T) {
	env := voiceClientEnv{
		ServerVersion:  "v1.2.1",
		ServerOS:       "windows",
		ClientPlatform: "android",
		ClientVersion:  "1.2.1-beta",
		ClientFlavor:   "voiceBeta",
	}

	checks := []struct {
		query    string
		wantSub  string
	}{
		{"如何跨机接入", "iflyterm fed"},
		{"怎么开启 Beta 体验版双端联动", "iflyterm channel"},
		{"怎么重启电脑守护 web-daemon", "iflyterm start"},
		{"斜杠按钮去哪了", "[/]"},
	}
	for _, c := range checks {
		var res voiceKBResult
		_ = json.Unmarshal([]byte(lookupIFlyTermHelp(voiceKBQueryArgs{Query: c.query}, env)), &res)
		if !res.Matched || len(res.Items) == 0 {
			t.Fatalf("query %q did not match", c.query)
		}
		if !strings.Contains(res.Items[0].AntiHallucination, c.wantSub) {
			t.Fatalf("query %q anti_hallucination missing %q, got %q", c.query, c.wantSub, res.Items[0].AntiHallucination)
		}
	}
}

func TestVoiceKB_LightHTTPAndVoiceBridge(t *testing.T) {
	// 1. Slow-tool & status label checks.
	if isSlowReadVoiceTool("lookup_iflyterm_help") {
		t.Fatal("lookup_iflyterm_help MUST NOT be in isSlowReadVoiceTool")
	}
	if got := describeToolStatusCN("lookup_iflyterm_help"); got != "正在查阅 iFlyTerm 使用帮助" {
		t.Fatalf("unexpected describeToolStatusCN: %q", got)
	}

	// 2. Bootstrap prompt includes voice-bridge help and has zero fmt formatting errors.
	boot := buildAgySubagentBootstrapPrompt("sid_kb_test_1234", "9527", "handsfree", "iflyterm")
	if !strings.Contains(boot, "voice-bridge help") || strings.Contains(boot, "%!") {
		t.Fatalf("invalid bootstrap prompt: %s", boot)
	}

	// 3. CLI `voice-bridge help` with no --sid returns exit code 0.
	if code := runVoiceBridgeCLI([]string{"help"}); code != 0 {
		t.Fatalf("expected runVoiceBridgeCLI(help) == 0, got %d", code)
	}

	// 4. End-to-end light_http turn invoking lookup_iflyterm_help without filler speech,
	// persisting voiceSession.LastClientEnv from request body.
	step := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step++
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		if step == 1 {
			chunks := []string{
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"tc_kb_1","type":"function","function":{"name":"lookup_iflyterm_help","arguments":"{\"query\":\"端侧声纹怎么录\"}"}}]}}]}`,
				`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`data: [DONE]`,
			}
			for _, c := range chunks {
				_, _ = w.Write([]byte(c + "\n\n"))
				if flusher != nil {
					flusher.Flush()
				}
			}
			return
		}
		// Step 2: verify tool output contains flavor_alert for android standard!
		var reqBody map[string]any
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		bodyJSON, _ := json.Marshal(reqBody)
		if !strings.Contains(string(bodyJSON), "flavor_alert") {
			t.Errorf("expected tool result sent to LLM to contain flavor_alert, got: %s", string(bodyJSON))
		}
		chunks := []string{
			`data: {"choices":[{"delta":{"content":"声纹保护仅体验版支持，请先切到体验版通道升级。"}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			`data: [DONE]`,
		}
		for _, c := range chunks {
			_, _ = w.Write([]byte(c + "\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer upstream.Close()

	vc := newVoiceConciergeManager(VoiceConfig{
		Enabled:          true,
		Mode:             "external",
		ExternalOverride: true,
		APIBase:          upstream.URL,
		Model:            "test-fast",
		APIFormat:        "openai",
		NoKey:            true,
	}, nil, nil)
	vc.skipIPCheckForTest = true
	vc.listTabsFn = func() []AgyTabSummary { return nil }

	chatReqBody := `{"voice_session_id":"vs_kb_e2e","turn_id":"t_kb_1","text":"端侧声纹怎么录","client_platform":"android","client_version":"1.2.1","client_flavor":"standard"}`
	req := httptest.NewRequest(http.MethodPost, "/api/voice/chat", bytes.NewBufferString(chatReqBody))
	req.RemoteAddr = "127.0.0.1:54321"
	rec := httptest.NewRecorder()
	vc.handleVoiceChat(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("voice chat failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	sseBody := rec.Body.String()
	if strings.Contains(sseBody, "我先帮你查一下") || strings.Contains(sseBody, "我先核对一下") {
		t.Fatalf("lookup_iflyterm_help must NOT emit slow-tool filler speech, got: %s", sseBody)
	}
	if !strings.Contains(sseBody, "声纹保护仅体验版支持") {
		t.Fatalf("expected final spoken reply in SSE, got: %s", sseBody)
	}
	savedEnv, ok := vc.getSessionClientEnv("vs_kb_e2e")
	if !ok || savedEnv.ClientPlatform != "android" || savedEnv.ClientFlavor != "standard" {
		t.Fatalf("expected LastClientEnv persisted on session, got ok=%v env=%+v", ok, savedEnv)
	}

	// 5. POST /api/voice/subagent/help auth & LastClientEnv sharing + fallback.
	mux := http.NewServeMux()
	vc.registerSubagentBridgeRoutes(mux)

	bridge, err := newVoiceSubagentBridge("vs_kb_e2e", 0, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	vc.mu.Lock()
	vc.sessions["vs_kb_e2e"].subagentBridge = bridge
	vc.mu.Unlock()

	// 5a. Non-loopback -> 403 Forbidden.
	req403 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/voice/subagent/help", bytes.NewBufferString(`{"voice_session_id":"vs_kb_e2e","query":"端侧声纹怎么录"}`))
	req403.RemoteAddr = "203.0.113.9:54321"
	req403.Header.Set("X-Voice-Bridge-Token", bridge.token)
	rec403 := httptest.NewRecorder()
	mux.ServeHTTP(rec403, req403)
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback, got %d", rec403.Code)
	}

	// 5b. Wrong token -> 401 Unauthorized.
	req401 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/voice/subagent/help", bytes.NewBufferString(`{"voice_session_id":"vs_kb_e2e","query":"端侧声纹怎么录"}`))
	req401.RemoteAddr = "127.0.0.1:54321"
	req401.Header.Set("X-Voice-Bridge-Token", "wrong-token")
	rec401 := httptest.NewRecorder()
	mux.ServeHTTP(rec401, req401)
	if rec401.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong token, got %d", rec401.Code)
	}

	// 5c. Valid token -> 200 OK & uses persisted LastClientEnv (android standard -> flavor_alert).
	req200 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/voice/subagent/help", bytes.NewBufferString(`{"voice_session_id":"vs_kb_e2e","query":"端侧声纹怎么录"}`))
	req200.RemoteAddr = "127.0.0.1:54321"
	req200.Header.Set("X-Voice-Bridge-Token", bridge.token)
	rec200 := httptest.NewRecorder()
	mux.ServeHTTP(rec200, req200)
	if rec200.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid bridge help, got %d body=%s", rec200.Code, rec200.Body.String())
	}
	var helpRes voiceKBResult
	if err := json.Unmarshal(rec200.Body.Bytes(), &helpRes); err != nil {
		t.Fatalf("invalid json from /api/voice/subagent/help: %v", err)
	}
	if !helpRes.Matched || len(helpRes.Items) == 0 || helpRes.Items[0].FlavorAlert == "" {
		t.Fatalf("expected flavor_alert from persisted session LastClientEnv, got %+v", helpRes)
	}

	// 5d. Bridge session with empty LastClientEnv falls back to default server env.
	bridgeEmpty, err := newVoiceSubagentBridge("vs_kb_empty_env", 0, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer bridgeEmpty.Close()
	vc.mu.Lock()
	vc.sessions["vs_kb_empty_env"] = &voiceSession{ID: "vs_kb_empty_env", subagentBridge: bridgeEmpty, UpdatedAt: time.Now()}
	vc.mu.Unlock()

	reqFallback := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/voice/subagent/help", bytes.NewBufferString(`{"voice_session_id":"vs_kb_empty_env","query":"怎么发起圆桌讨论"}`))
	reqFallback.RemoteAddr = "127.0.0.1:54321"
	reqFallback.Header.Set("X-Voice-Bridge-Token", bridgeEmpty.token)
	recFallback := httptest.NewRecorder()
	mux.ServeHTTP(recFallback, reqFallback)
	if recFallback.Code != http.StatusOK {
		t.Fatalf("expected 200 for fallback bridge help, got %d", recFallback.Code)
	}
	var fbRes voiceKBResult
	if err := json.Unmarshal(recFallback.Body.Bytes(), &fbRes); err != nil {
		t.Fatal(err)
	}
	if !fbRes.Matched || fbRes.EnvSummary.ServerOS != runtime.GOOS || fbRes.EnvSummary.ClientPlatform != "unknown" {
		t.Fatalf("expected default server env fallback, got %+v", fbRes.EnvSummary)
	}
}
