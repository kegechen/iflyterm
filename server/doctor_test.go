package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// Contract Test #1: Concurrent 5 checks with per-item 1.5s & total 3.0s timeout isolation + 10s cache + refresh=1.
func TestDoctorConcurrentTimeoutIsolationAndCache(t *testing.T) {
	now := time.Unix(1700000000, 0)
	var fastCalls atomic.Int32

	eng := newDoctorEngine(nil)
	eng.nowFn = func() time.Time { return now }
	eng.stateDirFn = func() string { return t.TempDir() }
	eng.binDirFn = func() string { return t.TempDir() }
	eng.itemTimeout = 1500 * time.Millisecond
	eng.totalTimeout = 3000 * time.Millisecond
	eng.cacheTTL = 10 * time.Second

	okCheck := func(id, title string) func(context.Context) DoctorCheckItem {
		return func(ctx context.Context) DoctorCheckItem {
			fastCalls.Add(1)
			return DoctorCheckItem{
				ID:      id,
				Title:   title,
				Status:  doctorStatusOK,
				Summary: "健康",
				Detail:  "ok",
				FixRisk: doctorRiskSafe,
			}
		}
	}

	eng.customChecks = map[string]func(context.Context) DoctorCheckItem{
		doctorCheckDaemonRuntime:   okCheck(doctorCheckDaemonRuntime, "守护进程与自更新"),
		doctorCheckNetworkRelay:    okCheck(doctorCheckNetworkRelay, "网络与中转通道"),
		doctorCheckHooksAndGuards:  okCheck(doctorCheckHooksAndGuards, "Hook 与安全护栏"),
		doctorCheckTerminalAndDisk: okCheck(doctorCheckTerminalAndDisk, "终端会话与缓存"),
		doctorCheckVoicePipeline: func(ctx context.Context) DoctorCheckItem {
			// Intentionally block for 3s without honoring ctx to verify hard 1.5s per-item isolation.
			time.Sleep(3 * time.Second)
			return DoctorCheckItem{ID: doctorCheckVoicePipeline, Status: doctorStatusOK}
		},
	}

	start := time.Now()
	report := eng.Run(context.Background(), true)
	elapsed := time.Since(start)

	if elapsed > 3100*time.Millisecond {
		t.Fatalf("doctor Run exceeded 3.1s hard ceiling: %v", elapsed)
	}
	if !report.OK {
		t.Fatalf("expected report.OK=true")
	}
	if len(report.Checks) != 5 {
		t.Fatalf("expected 5 checks, got %d", len(report.Checks))
	}
	if report.OverallStatus != doctorStatusWarn {
		t.Fatalf("expected overall_status=warn due to 1 timed-out item, got %q", report.OverallStatus)
	}

	byID := make(map[string]DoctorCheckItem, 5)
	for _, c := range report.Checks {
		byID[c.ID] = c
	}
	if byID[doctorCheckVoicePipeline].Status != doctorStatusWarn {
		t.Fatalf("expected blocked voice_pipeline check to be warn, got %q", byID[doctorCheckVoicePipeline].Status)
	}
	for _, id := range []string{doctorCheckDaemonRuntime, doctorCheckNetworkRelay, doctorCheckHooksAndGuards, doctorCheckTerminalAndDisk} {
		if byID[id].Status != doctorStatusOK {
			t.Fatalf("expected check %s to remain ok, got %q", id, byID[id].Status)
		}
	}

	// Verify 10s cache hit does NOT re-invoke checks AND deep-copies Metrics map (P2-2).
	callsBefore := fastCalls.Load()
	cached := eng.Run(context.Background(), false)
	if fastCalls.Load() != callsBefore {
		t.Fatalf("expected cache hit with zero extra check calls, before=%d after=%d", callsBefore, fastCalls.Load())
	}
	if len(cached.Checks) != 5 {
		t.Fatalf("cached report corrupted")
	}
	if cached.Checks[0].Metrics == nil {
		cached.Checks[0].Metrics = map[string]any{}
	}
	cached.Checks[0].Metrics["mutated_by_caller"] = true
	cached2 := eng.Run(context.Background(), false)
	if cached2.Checks[0].Metrics["mutated_by_caller"] != nil {
		t.Fatalf("cache hit leaked shared Metrics map across callers")
	}

	// Verify panic isolation + refresh=1 bypass via HTTP route.
	eng.customChecks[doctorCheckVoicePipeline] = func(ctx context.Context) DoctorCheckItem {
		panic("simulated probe crash")
	}
	mux := http.NewServeMux()
	registerDoctorRoutes(mux, nil, eng)

	req := httptest.NewRequest(http.MethodGet, "/api/doctor?refresh=1", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/doctor?refresh=1 status=%d body=%s", rec.Code, rec.Body.String())
	}
	var refreshed DoctorReport
	if err := json.Unmarshal(rec.Body.Bytes(), &refreshed); err != nil {
		t.Fatalf("unmarshal refreshed report: %v", err)
	}
	if fastCalls.Load() <= callsBefore {
		t.Fatalf("expected refresh=1 to bypass cache")
	}
	foundPanicWarn := false
	for _, c := range refreshed.Checks {
		if c.ID == doctorCheckVoicePipeline && c.Status == doctorStatusWarn && strings.Contains(c.Detail, "panic") {
			foundPanicWarn = true
		}
	}
	if !foundPanicWarn {
		t.Fatalf("expected panicked check to be isolated as warn, got %+v", refreshed.Checks)
	}
}

// Contract Test #2: Fix whitelist, prune_old_backups (.old/.prev keep newest 1, NEVER delete .bak*),
// restart_daemon_task confirm_high_impact guard, and RelayTransportWeb 403 restriction.
func TestDoctorFixWhitelistBackupsConfirmAndTempWeb(t *testing.T) {
	stateDir := t.TempDir()
	binDir := t.TempDir()

	// Seed 3 .old/.prev backups for wt-mirror.exe + 2 user manual .bak files (MUST NEVER BE DELETED).
	tBase := time.Now().Add(-3 * time.Hour)
	seedFile := func(name string, mod time.Time) string {
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte("bin"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
		_ = os.Chtimes(p, mod, mod)
		return p
	}
	old1 := seedFile("wt-mirror.exe.old.100", tBase)
	prev2 := seedFile("wt-mirror.exe.prev.200", tBase.Add(1*time.Hour))
	oldNewest := seedFile("wt-mirror.exe.old.300", tBase.Add(2*time.Hour))
	userBak1 := seedFile("wt-mirror.exe.bak", tBase)
	userBak2 := seedFile("iflyterm.exe.bak.manual", tBase)
	// Non-backup & third-party files in shared bin dir MUST NEVER be deleted!
	nonBackupPreview := seedFile("app.preview.exe", tBase)
	nonBackupOlder := seedFile("my.older.exe", tBase)
	thirdPartyOld1 := seedFile("other-tool.exe.old.1", tBase)
	thirdPartyOld2 := seedFile("other-tool.exe.old.2", tBase.Add(time.Hour))

	var restartCalled atomic.Int32
	var relayReloadCalled atomic.Int32
	var reinstallCalled atomic.Int32

	mgr := newAgyManager()
	mgr.SetUINonces(newFedUINonceManager())
	eng := newDoctorEngine(mgr)
	eng.stateDirFn = func() string { return stateDir }
	eng.binDirFn = func() string { return binDir }
	eng.hasActiveLockFn = func() bool { return false }
	eng.restartSvcFn = func(targetExe string) (bool, string) {
		restartCalled.Add(1)
		return true, "scheduled-task"
	}
	eng.relayReloadFn = func(ctx context.Context) error {
		relayReloadCalled.Add(1)
		return nil
	}
	eng.reinstallFn = func(ctx context.Context) error {
		reinstallCalled.Add(1)
		return nil
	}
	// Make checks fast & deterministic.
	fastOK := func(id string) func(context.Context) DoctorCheckItem {
		return func(ctx context.Context) DoctorCheckItem {
			return DoctorCheckItem{ID: id, Title: id, Status: doctorStatusOK, Summary: "ok", FixRisk: doctorRiskSafe}
		}
	}
	eng.customChecks = map[string]func(context.Context) DoctorCheckItem{
		doctorCheckDaemonRuntime:   fastOK(doctorCheckDaemonRuntime),
		doctorCheckNetworkRelay:    fastOK(doctorCheckNetworkRelay),
		doctorCheckHooksAndGuards:  fastOK(doctorCheckHooksAndGuards),
		doctorCheckVoicePipeline:   fastOK(doctorCheckVoicePipeline),
		doctorCheckTerminalAndDisk: fastOK(doctorCheckTerminalAndDisk),
	}

	mux := http.NewServeMux()
	registerDoctorRoutes(mux, nil, eng)

	postFix := func(body string, tempWeb bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/doctor/fix", strings.NewReader(body))
		if tempWeb {
			ctx := context.WithValue(req.Context(), relayDeviceCtxKey, RelayAuthContext{
				Transport:    RelayTransportWeb,
				WebSessionID: "temp-web-1",
				GatewayFP:    "gw-fp-1",
			})
			req = req.WithContext(ctx)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Non-whitelisted action -> 400 invalid_action.
	rec := postFix(`{"action_ids":["rm_rf_root"]}`, false)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_action") {
		t.Fatalf("expected 400 invalid_action, got code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Oversized body (>4KB) -> 400.
	bigBody := `{"action_ids":["` + strings.Repeat("a", 5000) + `"]}`
	rec = postFix(bigBody, false)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >4KB fix body, got %d", rec.Code)
	}

	// 3. prune_old_backups -> deletes old1 & prev2, keeps oldNewest, NEVER deletes .bak*.
	rec = postFix(`{"action_ids":["prune_old_backups"]}`, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("prune_old_backups failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(old1); !os.IsNotExist(err) {
		t.Fatalf("expected oldest backup %s to be pruned", old1)
	}
	if _, err := os.Stat(prev2); !os.IsNotExist(err) {
		t.Fatalf("expected second-oldest backup %s to be pruned", prev2)
	}
	if _, err := os.Stat(oldNewest); err != nil {
		t.Fatalf("expected newest backup %s to be retained: %v", oldNewest, err)
	}
	if _, err := os.Stat(userBak1); err != nil {
		t.Fatalf("SECURITY VIOLATION: user manual .bak file was deleted: %v", err)
	}
	if _, err := os.Stat(userBak2); err != nil {
		t.Fatalf("SECURITY VIOLATION: user manual .bak.manual file was deleted: %v", err)
	}
	for _, untouched := range []string{nonBackupPreview, nonBackupOlder, thirdPartyOld1, thirdPartyOld2} {
		if _, err := os.Stat(untouched); err != nil {
			t.Fatalf("SECURITY VIOLATION: non-managed file %s was deleted: %v", untouched, err)
		}
	}

	// 4. restart_daemon_task with verified human auth but confirm_high_impact=false -> 400 confirm_required.
	postHumanFix := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/doctor/fix", strings.NewReader(body))
		ctx := context.WithValue(req.Context(), relayDeviceCtxKey, RelayAuthContext{
			Transport:      RelayTransportMobileRelay,
			MobileDeviceID: "phone-1",
			MobileDeviceFP: "fp-phone-1",
		})
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	rec = postHumanFix(`{"action_ids":["restart_daemon_task"],"confirm_high_impact":false}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "confirm_required") {
		t.Fatalf("expected 400 confirm_required, got code=%d body=%s", rec.Code, rec.Body.String())
	}
	if restartCalled.Load() != 0 {
		t.Fatalf("restartSvcFn must not run without confirm_high_impact")
	}

	// 5. restart_daemon_task in temp Web Gateway -> 403 forbidden_in_temp_web even with confirm_high_impact=true!
	rec = postFix(`{"action_ids":["restart_daemon_task"],"confirm_high_impact":true}`, true)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "forbidden_in_temp_web") {
		t.Fatalf("expected 403 forbidden_in_temp_web on RelayTransportWeb, got code=%d body=%s", rec.Code, rec.Body.String())
	}
	if restartCalled.Load() != 0 {
		t.Fatalf("restartSvcFn must never run from temp Web Gateway")
	}

	// 6. Temp Web Gateway allows ONLY prune_stale_locks and reconnect_relay.
	rec = postFix(`{"action_ids":["prune_old_backups"]}`, true)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "forbidden_in_temp_web") {
		t.Fatalf("expected 403 for prune_old_backups in temp web, got code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = postFix(`{"action_ids":["prune_stale_locks","reconnect_relay"]}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected prune_stale_locks+reconnect_relay to succeed in temp web, got code=%d body=%s", rec.Code, rec.Body.String())
	}
	if relayReloadCalled.Load() != 1 {
		t.Fatalf("expected reconnect_relay invoked once, got %d", relayReloadCalled.Load())
	}
	// all_safe in temp web MUST filter strictly to prune_stale_locks + reconnect_relay (2 actions only).
	rec = postFix(`{"action_ids":["all_safe"]}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("all_safe in temp web failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var tempSafeResp DoctorFixResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tempSafeResp); err != nil {
		t.Fatalf("unmarshal tempSafeResp: %v", err)
	}
	if len(tempSafeResp.Results) != 2 {
		t.Fatalf("expected all_safe in temp web to run ONLY 2 allowed actions, got %d: %+v", len(tempSafeResp.Results), tempSafeResp.Results)
	}
	for _, r := range tempSafeResp.Results {
		if !isAllowedDoctorFixInTempWeb(r.ActionID) {
			t.Fatalf("SECURITY VIOLATION: temp web all_safe ran forbidden action %q", r.ActionID)
		}
	}

	// 7. W3-P0-2: Confirm-level restart_daemon_task MUST reject non-human callers (bare loopback,
	// static Bearer token, static wt_auth cookie, AND X-IFlyTerm-Client) with 403 forbidden_human_auth_required,
	// AND reject even verified human callers while an active security lock is held.
	for name, buildReq := range map[string]func() *http.Request{
		"bare_loopback": func() *http.Request {
			return httptest.NewRequest(http.MethodPost, "/api/doctor/fix", strings.NewReader(`{"action_ids":["restart_daemon_task"],"confirm_high_impact":true}`))
		},
		"bearer_token_agent_without_client_header": func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/api/doctor/fix", strings.NewReader(`{"action_ids":["restart_daemon_task"],"confirm_high_impact":true}`))
			r.Header.Set("Authorization", "Bearer web_json_token_from_disk")
			return r
		},
		"static_wt_auth_cookie": func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/api/doctor/fix", strings.NewReader(`{"action_ids":["restart_daemon_task"],"confirm_high_impact":true}`))
			r.AddCookie(&http.Cookie{Name: "wt_auth", Value: "static-cookie"})
			return r
		},
		"agent_client_header": func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/api/doctor/fix", strings.NewReader(`{"action_ids":["restart_daemon_task"],"confirm_high_impact":true}`))
			r.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
			return r
		},
	} {
		recDeny := httptest.NewRecorder()
		mux.ServeHTTP(recDeny, buildReq())
		if recDeny.Code != http.StatusForbidden || !strings.Contains(recDeny.Body.String(), "forbidden_human_auth_required") {
			t.Fatalf("%s: expected 403 forbidden_human_auth_required, got %d %s", name, recDeny.Code, recDeny.Body.String())
		}
	}
	if restartCalled.Load() != 0 {
		t.Fatalf("restartSvcFn must not run for unverified callers")
	}

	// Active lock guard blocks restart_daemon_task even for verified human mTLS.
	eng.hasActiveLockFn = func() bool { return true }
	recLock := postHumanFix(`{"action_ids":["restart_daemon_task"],"confirm_high_impact":true}`)
	if recLock.Code != http.StatusForbidden || !strings.Contains(recLock.Body.String(), "forbidden_during_active_lock") {
		t.Fatalf("expected 403 forbidden_during_active_lock when lock active, got %d %s", recLock.Code, recLock.Body.String())
	}
	if restartCalled.Load() != 0 {
		t.Fatalf("restartSvcFn must not run while active lock is held")
	}
	eng.hasActiveLockFn = func() bool { return false }

	// Verified human mTLS with confirm_high_impact=true -> 200 OK.
	rec = postHumanFix(`{"action_ids":["restart_daemon_task"],"confirm_high_impact":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected restart_daemon_task to succeed with verified human mTLS + confirm, got code=%d body=%s", rec.Code, rec.Body.String())
	}
	if restartCalled.Load() != 1 {
		t.Fatalf("expected restartSvcFn invoked once, got %d", restartCalled.Load())
	}

	// Verified human browser memory session (iflyterm_ui_sid issued via uiNonces) -> 200 OK.
	uiSID := mgr.getUINonces().IssueBrowserSession()
	uiReq := httptest.NewRequest(http.MethodPost, "/api/doctor/fix", strings.NewReader(`{"action_ids":["restart_daemon_task"],"confirm_high_impact":true}`))
	uiReq.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: uiSID})
	uiRec := httptest.NewRecorder()
	mux.ServeHTTP(uiRec, uiReq)
	if uiRec.Code != http.StatusOK {
		t.Fatalf("expected verified ui_sid browser session to succeed, got %d %s", uiRec.Code, uiRec.Body.String())
	}
	if restartCalled.Load() != 2 {
		t.Fatalf("expected restartSvcFn invoked twice, got %d", restartCalled.Load())
	}

	// 8. all_safe executes all 5 safe actions and returns fresh 5-item report.
	rec = postFix(`{"action_ids":["all_safe"]}`, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("all_safe failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var fixResp DoctorFixResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &fixResp); err != nil {
		t.Fatalf("unmarshal fixResp: %v", err)
	}
	if !fixResp.OK || len(fixResp.Results) != 5 || len(fixResp.Report.Checks) != 5 {
		t.Fatalf("unexpected all_safe response: %+v", fixResp)
	}
	if reinstallCalled.Load() != 1 {
		t.Fatalf("expected reinstall_hooks invoked in all_safe, got %d", reinstallCalled.Load())
	}
}

// Contract Test #3: Red-team bundle redaction (0 secret/PII/IP/path leaks) + <=64KB hard cap.
func TestDoctorBundleRedactionAndSizeCap(t *testing.T) {
	stateDir := t.TempDir()
	localWebToken := "tok_local_web_super_secret_9876543210"
	localAdminToken := "tok_local_admin_super_secret_1234567890"
	localRelayToken := "tok_relay_config_secret_abcdef987654"
	localVoiceKey := "tok_voice_api_secret_xyz123456789"
	localVoiceSTTKey := "tok_voice_stt_secret_uvw987654321"
	_ = os.WriteFile(filepath.Join(stateDir, "web.json"), []byte(`{"pid":99999,"port":7681,"token":"`+localWebToken+`"}`), 0o600)
	_ = os.WriteFile(filepath.Join(stateDir, "admin.json"), []byte(`{"token":"`+localAdminToken+`"}`), 0o600)
	_ = os.WriteFile(filepath.Join(stateDir, "relay-config.json"), []byte(`{"enabled":true,"relay_token":"`+localRelayToken+`"}`), 0o600)
	_ = os.WriteFile(filepath.Join(stateDir, "voice.json"), []byte(`{"api_key":"`+localVoiceKey+`","stt_api_key":"`+localVoiceSTTKey+`"}`), 0o600)

	fakePassport := "ift1.eyJzdWIiOiJ1c2VyMTIzIn0.AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"
	fakeSk := "sk-proj-AbCdEf1234567890ZzYyXx"
	fakeGhp := "ghp_1234567890abcdefghijklmnopQRSTUV"
	fakeBearer := "Bearer superSecretBearerTokenValue123456"
	fakeJWT := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	fakeAKIA := "AKIAIOSFODNN7EXAMPLE"
	fakePrivKeyBody := "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQCtestsecretkey"
	fakePrivKey := "-----BEGIN RSA PRIVATE KEY-----\n" + fakePrivKeyBody + "\n-----END RSA PRIVATE KEY-----"
	fakeWinPath := `C:\Users\alice\Documents\secret.txt`
	fakeWinBare := `C:\Users\alice`
	fakeMacPath := `/Users/bob/private/key.pem`
	fakeURLTok := `https://example.test/api?token=url_secret_token_99887766&foo=1`
	fakeIP1 := "192.168.42.88"
	fakeIP2 := "100.64.12.34"

	// Build an oversized >100KB daemon log with filler BEFORE the tail so all synthetic red-team
	// secrets AND the multiline fakePrivKey sit strictly inside the final 64KB / 50-line window (W3-P0-1).
	var logBuf bytes.Buffer
	for i := 0; i < 400; i++ {
		logBuf.WriteString("2026-04-20 INFO normal_heartbeat_line padding_padding_padding_padding_padding_padding_padding_padding_padding_padding_padding_padding\n")
	}
	for i := 0; i < 30; i++ {
		logBuf.WriteString("ERROR filler_line_" + strings.Repeat("Z", 3000) + "\n")
	}
	logBuf.WriteString("ERROR leaked passport=" + fakePassport + "\n")
	logBuf.WriteString("ERROR leaked sk=" + fakeSk + " ghp=" + fakeGhp + " auth=" + fakeBearer + "\n")
	logBuf.WriteString("ERROR leaked jwt=" + fakeJWT + " aws=" + fakeAKIA + "\n")
	logBuf.WriteString("ERROR leaked web=" + localWebToken + " admin=" + localAdminToken + " relay=" + localRelayToken + " voice=" + localVoiceKey + " stt=" + localVoiceSTTKey + "\n")
	logBuf.WriteString("ERROR leaked paths=" + fakeWinPath + " bare=" + fakeWinBare + " " + fakeMacPath + " url=" + fakeURLTok + " ips=" + fakeIP1 + " " + fakeIP2 + "\n")
	logBuf.WriteString(fakePrivKey + "\n")
	logBuf.WriteString("2026-04-20 INFO tail_sentinel_after_privkey\n")
	if err := os.WriteFile(filepath.Join(stateDir, "web-daemon.log"), logBuf.Bytes(), 0o600); err != nil {
		t.Fatalf("write daemon log: %v", err)
	}

	eng := newDoctorEngine(nil)
	eng.stateDirFn = func() string { return stateDir }
	eng.binDirFn = func() string { return t.TempDir() }
	eng.customChecks = map[string]func(context.Context) DoctorCheckItem{
		doctorCheckDaemonRuntime: func(ctx context.Context) DoctorCheckItem {
			return DoctorCheckItem{
				ID:      doctorCheckDaemonRuntime,
				Title:   "守护进程与自更新",
				Status:  doctorStatusWarn,
				Summary: "test summary with " + fakeSk + " and " + fakeIP1 + " " + fakeURLTok,
				Detail:  fakePassport + " " + fakeWinPath + " " + fakeWinBare + " " + localWebToken + " " + fakePrivKey,
				FixRisk: doctorRiskSafe,
			}
		},
		doctorCheckNetworkRelay: func(ctx context.Context) DoctorCheckItem {
			return DoctorCheckItem{ID: doctorCheckNetworkRelay, Title: "网络", Status: doctorStatusOK, Summary: "ok " + fakeIP2, Detail: fakeBearer + " " + fakeGhp, FixRisk: doctorRiskSafe}
		},
		doctorCheckHooksAndGuards: func(ctx context.Context) DoctorCheckItem {
			return DoctorCheckItem{ID: doctorCheckHooksAndGuards, Title: "Hook", Status: doctorStatusOK, Summary: "ok", Detail: fakeJWT + " " + fakeAKIA + " " + fakeMacPath, FixRisk: doctorRiskSafe}
		},
		doctorCheckVoicePipeline: func(ctx context.Context) DoctorCheckItem {
			return DoctorCheckItem{ID: doctorCheckVoicePipeline, Title: "语音", Status: doctorStatusOK, Summary: "ok", Detail: localAdminToken, FixRisk: doctorRiskSafe}
		},
		doctorCheckTerminalAndDisk: func(ctx context.Context) DoctorCheckItem {
			return DoctorCheckItem{ID: doctorCheckTerminalAndDisk, Title: "终端", Status: doctorStatusOK, Summary: "ok", Detail: "ok", FixRisk: doctorRiskSafe}
		},
	}

	mux := http.NewServeMux()
	registerDoctorRoutes(mux, nil, eng)

	forbiddenSubstrings := []string{
		"ift1.",
		fakeSk,
		fakeGhp,
		"superSecretBearerTokenValue123456",
		"url_secret_token_99887766",
		fakeJWT,
		fakeAKIA,
		localWebToken,
		localAdminToken,
		localRelayToken,
		localVoiceKey,
		localVoiceSTTKey,
		fakePrivKeyBody,
		"BEGIN RSA PRIVATE KEY",
		"END RSA PRIVATE KEY",
		"PRIVATE KEY",
		`C:\Users\alice`,
		`C:\\Users\\alice`,
		`/Users/bob`,
		"alice",
		"bob",
		fakeIP1,
		fakeIP2,
	}

	for _, format := range []string{"text", "json"} {
		req := httptest.NewRequest(http.MethodGet, "/api/doctor/bundle?format="+format, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/doctor/bundle?format=%s status=%d", format, rec.Code)
		}
		body := rec.Body.String()
		if len(body) == 0 {
			t.Fatalf("empty bundle for format=%s", format)
		}
		if len(body) > doctorMaxBundleBytes {
			t.Fatalf("bundle (%s) exceeded 64KB cap: %d bytes", format, len(body))
		}
		if !utf8.ValidString(body) {
			t.Fatalf("bundle (%s) truncated mid-UTF8 rune", format)
		}
		if format == "json" {
			if !json.Valid([]byte(body)) {
				t.Fatalf("JSON bundle is NOT valid JSON after redaction/truncation!")
			}
			var parsedBundle struct {
				RecentLogLines []string `json:"recent_log_lines"`
			}
			if err := json.Unmarshal([]byte(body), &parsedBundle); err != nil {
				t.Fatalf("unmarshal json bundle: %v", err)
			}
			foundRedactedPrivKey := false
			foundTailSentinel := false
			for _, ln := range parsedBundle.RecentLogLines {
				if strings.Contains(ln, "[REDACTED_PRIVATE_KEY]") {
					foundRedactedPrivKey = true
				}
				if strings.Contains(ln, "tail_sentinel_after_privkey") {
					foundTailSentinel = true
				}
			}
			if !foundRedactedPrivKey || !foundTailSentinel {
				t.Fatalf("expected tail PEM block to enter recent_log_lines and be redacted as [REDACTED_PRIVATE_KEY], got lines=%v", parsedBundle.RecentLogLines)
			}
		}
		if format == "text" && !strings.Contains(body, "[Config Switches]") {
			t.Fatalf("text bundle missing [Config Switches] section")
		}
		for _, secret := range forbiddenSubstrings {
			if strings.Contains(body, secret) {
				t.Fatalf("REDACTION LEAK in %s bundle: found forbidden substring %q", format, secret)
			}
		}
		if !strings.Contains(body, "~/") {
			t.Fatalf("expected user home path to be normalized to ~/ in %s bundle", format)
		}
	}
}

func TestDoctorCLIHelp(t *testing.T) {
	if code := runDoctorCLI([]string{"--help"}); code != 0 {
		t.Fatalf("expected --help exit code 0, got %d", code)
	}
	if code := runDoctorCLI([]string{"--unknown-flag"}); code != 2 {
		t.Fatalf("expected unknown flag exit code 2, got %d", code)
	}
}

func TestDoctorLocalLoopbackGuard(t *testing.T) {
	for _, okAddr := range []string{"127.0.0.1:7681", "[::1]:7681", "localhost:7681"} {
		if !isDoctorLoopbackAddr(okAddr) {
			t.Fatalf("expected loopback addr %q to be allowed", okAddr)
		}
	}
	for _, badAddr := range []string{"192.168.1.5:7681", "10.0.0.1:80", "evil.example.com:443", "127.0.0.1", ""} {
		if isDoctorLoopbackAddr(badAddr) {
			t.Fatalf("SECURITY VIOLATION: non-loopback addr %q must be rejected", badAddr)
		}
	}
	// Verify queryLocalRelayAdminStatus refuses non-loopback admin.json without making network calls.
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "admin.json"), []byte(`{"addr":"192.168.1.99:9999","token":"secret_tok_123456"}`), 0o600)
	if _, err := queryLocalRelayAdminStatus(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("expected loopback rejection error, got %v", err)
	}
}

// W3-P0-2 regression: Windows restart_daemon_task MUST NEVER synchronously execute schtasks /End
// inside web-daemon (which would self-kill permanently offline); it spawns a detached breakaway
// helper or fails closed with manual Start-ScheduledTask guidance.
func TestDoctorRestartDaemonTaskDetachedNoSyncSelfKill(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows scheduled-task detached restart test")
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		t.Fatalf("os.Executable failed: %v", err)
	}

	origQuery := winSchtasksQueryOutputFn
	origEnd := winSchtasksEndFn
	origRun := winSchtasksRunFn
	defer func() {
		winSchtasksQueryOutputFn = origQuery
		winSchtasksEndFn = origEnd
		winSchtasksRunFn = origRun
	}()

	var syncEndCalls atomic.Int32
	winSchtasksQueryOutputFn = func(_ context.Context, taskName string) (string, error) {
		if taskName == "wt-mirror-web" {
			return `<Task><Settings><Enabled>true</Enabled></Settings><Actions><Exec><Command>` + exe + `</Command><Arguments>web</Arguments></Exec></Actions></Task>`, nil
		}
		return "", errors.New("not found")
	}
	winSchtasksEndFn = func(_ context.Context, taskName string) error {
		syncEndCalls.Add(1)
		return errors.New("SECURITY/AVAILABILITY VIOLATION: synchronous schtasks /End must never be called from doctor")
	}
	winSchtasksRunFn = func(_ context.Context, taskName string) error {
		syncEndCalls.Add(1)
		return nil
	}

	eng := newDoctorEngine(nil)
	eng.stateDirFn = func() string { return t.TempDir() }
	eng.binDirFn = func() string { return t.TempDir() }

	var detachedTask string
	eng.winDetachedRestartFn = func(taskName string) error {
		detachedTask = taskName
		return nil
	}
	msg, rerr := eng.executeRestartDaemonTask(context.Background())
	if rerr != nil {
		t.Fatalf("expected detached restart to succeed, got err=%v", rerr)
	}
	if detachedTask != "wt-mirror-web" || !strings.Contains(msg, "wt-mirror-web") {
		t.Fatalf("unexpected detached restart result: task=%q msg=%q", detachedTask, msg)
	}
	if syncEndCalls.Load() != 0 {
		t.Fatalf("SECURITY/AVAILABILITY VIOLATION: synchronous schtasks /End or /Run was called (%d)", syncEndCalls.Load())
	}

	// Restricted Job Object failure MUST fail closed with Start-ScheduledTask guidance and NEVER self-kill.
	eng.winDetachedRestartFn = func(taskName string) error {
		return errors.New("access denied by restricted job object")
	}
	_, failErr := eng.executeRestartDaemonTask(context.Background())
	if failErr == nil || !strings.Contains(failErr.Error(), "Start-ScheduledTask -TaskName 'wt-mirror-web'") {
		t.Fatalf("expected explicit manual Start-ScheduledTask guidance on breakaway failure, got %v", failErr)
	}
	if syncEndCalls.Load() != 0 {
		t.Fatalf("synchronous schtasks /End must NEVER be used as fallback (%d)", syncEndCalls.Load())
	}
}

// W3-P1-WIN & W1-P1-EXP regression:
// 1. Detached Windows task restart uses PowerShell -Command with single-quoted System32 paths
//    and ZERO double quotes (preventing Go syscall.EscapeArg from breaking cmd.exe /c).
// 2. Expired active_fed_turn files do NOT block doctorEngine.hasActiveLock().
func TestDoctorWinDetachedTaskRestartCmdBuildAndEscaping(t *testing.T) {
	for _, task := range []string{"wt-mirror-web", "iFlyTerm-Web", "TailTerm-Web"} {
		psExe, args, err := buildWinDetachedTaskRestartCmd(task, `C:\Windows`)
		if err != nil {
			t.Fatalf("expected whitelisted task %q to build cleanly, got err=%v", task, err)
		}
		if psExe != `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe` {
			t.Fatalf("unexpected powershell path: %q", psExe)
		}
		if len(args) != 6 || args[0] != "-NoProfile" || args[1] != "-NonInteractive" ||
			args[2] != "-WindowStyle" || args[3] != "Hidden" || args[4] != "-Command" {
			t.Fatalf("unexpected powershell args: %+v", args)
		}
		script := args[5]
		if strings.Contains(script, `"`) {
			t.Fatalf("W3-P1-WIN VIOLATION: script must contain zero double quotes to avoid Windows EscapeArg breakage: %q", script)
		}
		wantEnd := `& 'C:\Windows\System32\schtasks.exe' /End /TN '` + task + `'`
		wantRun := `& 'C:\Windows\System32\schtasks.exe' /Run /TN '` + task + `'`
		if !strings.HasPrefix(script, "Start-Sleep -Seconds 1;") ||
			!strings.Contains(script, wantEnd) ||
			!strings.Contains(script, wantRun) {
			t.Fatalf("unexpected PowerShell restart script: %q", script)
		}
	}

	// Non-whitelisted task names & poisoned SystemRoot MUST be rejected.
	for _, badTask := range []string{"", "evil-task", "wt-mirror-web; calc.exe", "wt-mirror-web' & calc"} {
		if _, _, err := buildWinDetachedTaskRestartCmd(badTask, `C:\Windows`); err == nil {
			t.Fatalf("SECURITY VIOLATION: non-whitelisted task %q must be rejected", badTask)
		}
	}
	for _, badRoot := range []string{"", `C:\Win'dows`, `C:\Win"dows`, "C:\\Win\ndows", `C:\Win;calc`} {
		if _, _, err := buildWinDetachedTaskRestartCmd("wt-mirror-web", badRoot); err == nil {
			t.Fatalf("SECURITY VIOLATION: poisoned SystemRoot %q must be rejected", badRoot)
		}
	}

	// W1-P1-EXP: expired active_fed_turn file must NOT make doctorEngine.hasActiveLock() return true.
	tmpState := t.TempDir()
	t.Setenv("WT_MIRROR_STATE_DIR", tmpState)
	t.Setenv("IFLYTERM_STATE_DIR", tmpState)
	if err := WriteActiveFedTurn(FedActiveTurnState{
		WTPID:       uint32(os.Getpid()),
		ReqID:       "REQ-EXP-DOC",
		Tier:        FedTierReadOnly,
		StartedAtMs: time.Now().Add(-10 * time.Minute).UnixMilli(),
		ExpiresAtMs: time.Now().Add(-5 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("seed expired fed turn: %v", err)
	}
	eng := newDoctorEngine(nil)
	if eng.hasActiveLock() {
		t.Fatal("W1-P1-EXP VIOLATION: expired active_fed_turn caused doctorEngine.hasActiveLock() == true")
	}
}

// P1-LIVE-DOCTOR-HEALTH regression:
// 1. Real GET/HEAD /api/health route enforces checkAuth, rejects POST (405), and returns 200 JSON.
// 2. doctor checkDaemonRuntime probes /api/health with Authorization: Bearer <web.json token> -> ok.
// 3. When probing a legacy daemon (/api/health -> 404), doctor automatically falls back to /api/sessions -> ok.
func TestDoctorWebHealthRouteAndFallback(t *testing.T) {
	const webToken = "live_doctor_health_bearer_token_987654321"
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer "+webToken {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return false
		}
		return true
	}

	// 1. Real registerWebHealthRoute behavior: auth required, GET/HEAD 200, POST 405.
	mux := http.NewServeMux()
	registerWebHealthRoute(mux, checkAuth)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse srv url: %v", err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("parse srv port: %v", err)
	}

	// 1a. Unauthenticated -> 401.
	rrNoAuth := httptest.NewRecorder()
	mux.ServeHTTP(rrNoAuth, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rrNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token on /api/health, got %d", rrNoAuth.Code)
	}
	// 1b. POST -> 405.
	reqPost := httptest.NewRequest(http.MethodPost, "/api/health", nil)
	reqPost.Header.Set("Authorization", "Bearer "+webToken)
	rrPost := httptest.NewRecorder()
	mux.ServeHTTP(rrPost, reqPost)
	if rrPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /api/health, got %d", rrPost.Code)
	}
	// 1c. HEAD -> 200 empty body.
	reqHead := httptest.NewRequest(http.MethodHead, "/api/health", nil)
	reqHead.Header.Set("Authorization", "Bearer "+webToken)
	rrHead := httptest.NewRecorder()
	mux.ServeHTTP(rrHead, reqHead)
	if rrHead.Code != http.StatusOK || rrHead.Body.Len() != 0 {
		t.Fatalf("expected 200 empty body for HEAD /api/health, got code=%d len=%d", rrHead.Code, rrHead.Body.Len())
	}
	// 1d. GET -> 200 JSON with expected non-sensitive fields.
	reqGet := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	reqGet.Header.Set("Authorization", "Bearer "+webToken)
	rrGet := httptest.NewRecorder()
	mux.ServeHTTP(rrGet, reqGet)
	if rrGet.Code != http.StatusOK {
		t.Fatalf("expected 200 for GET /api/health, got %d %s", rrGet.Code, rrGet.Body.String())
	}
	var healthDoc struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
		PID     int    `json:"pid"`
		Role    string `json:"role"`
	}
	if err := json.Unmarshal(rrGet.Body.Bytes(), &healthDoc); err != nil {
		t.Fatalf("unmarshal /api/health response: %v", err)
	}
	if !healthDoc.OK || healthDoc.Role != "web-daemon" || healthDoc.PID != os.Getpid() || healthDoc.Version != currentVersion() {
		t.Fatalf("unexpected /api/health payload: %+v", healthDoc)
	}

	// 2. Doctor checkDaemonRuntime reads web.json (with token) and probes real /api/health -> status ok.
	stDir := t.TempDir()
	webJSON, _ := json.Marshal(map[string]any{
		"pid":   os.Getpid(),
		"port":  port,
		"token": webToken,
	})
	if err := os.WriteFile(filepath.Join(stDir, "web.json"), webJSON, 0o600); err != nil {
		t.Fatalf("write web.json: %v", err)
	}
	eng := newDoctorEngine(nil)
	eng.stateDirFn = func() string { return stDir }
	eng.binDirFn = func() string { return t.TempDir() }
	item := eng.checkDaemonRuntime(context.Background())
	if item.Status != doctorStatusOK || item.Metrics["daemon_online"] != true {
		t.Fatalf("expected daemon_runtime ok with real /api/health + Bearer token, got %+v", item)
	}
	// Wrong token MUST fail closed (401 -> false).
	if probeDoctorWebHealth(context.Background(), localWebInfo{PID: uint32(os.Getpid()), Port: port, Token: "wrong_token"}) {
		t.Fatal("expected probeDoctorWebHealth to return false when token is rejected with 401")
	}

	// 3. Legacy daemon fallback: /api/health returns 404 -> falls back to /api/sessions with Bearer token -> ok.
	var healthHits, sessionsHits atomic.Int32
	legacySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+webToken {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/health":
			healthHits.Add(1)
			http.NotFound(w, r)
		case "/api/sessions":
			sessionsHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer legacySrv.Close()

	lu, err := url.Parse(legacySrv.URL)
	if err != nil {
		t.Fatalf("parse legacy url: %v", err)
	}
	legacyPort, err := strconv.Atoi(lu.Port())
	if err != nil {
		t.Fatalf("parse legacy port: %v", err)
	}
	legacyJSON, _ := json.Marshal(map[string]any{
		"pid":   os.Getpid(),
		"port":  legacyPort,
		"token": webToken,
	})
	legacyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(legacyDir, "web.json"), legacyJSON, 0o600); err != nil {
		t.Fatalf("write legacy web.json: %v", err)
	}
	engLegacy := newDoctorEngine(nil)
	engLegacy.stateDirFn = func() string { return legacyDir }
	engLegacy.binDirFn = func() string { return t.TempDir() }
	legacyItem := engLegacy.checkDaemonRuntime(context.Background())
	if legacyItem.Status != doctorStatusOK || legacyItem.Metrics["daemon_online"] != true {
		t.Fatalf("expected 404 -> /api/sessions fallback to report ok, got %+v", legacyItem)
	}
	if healthHits.Load() != 1 || sessionsHits.Load() != 1 {
		t.Fatalf("expected 1 /api/health hit + 1 /api/sessions fallback hit, got health=%d sessions=%d", healthHits.Load(), sessionsHits.Load())
	}
}
