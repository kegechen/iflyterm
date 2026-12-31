package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestAgyRoleStoreCRUDValidationPersistenceAndLRU(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "agy-roles.json")
	store := newAgyRoleStore(storePath)

	const convA = "11111111-1111-4111-8111-111111111111"

	// 1. Default coordinator preset has badge "话事人", color "amber", prompt_only, effective prompt populated.
	role, err := store.Set(convA, 0, SessionRoleInput{
		RoleID: "coordinator",
	})
	if err != nil {
		t.Fatalf("Set coordinator failed: %v", err)
	}
	if role.Badge != "话事人" || role.Color != "amber" || role.Enforcement != roleEnforcementPrompt || role.Rev != 1 {
		t.Fatalf("unexpected default coordinator role: %+v", role)
	}
	if !strings.Contains(role.Prompt, "话事人") {
		t.Fatalf("expected effective preset prompt on return, got %q", role.Prompt)
	}

	// Disk should omit redundant preset prompt text, and have 0600 mode on Unix.
	rawDisk, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatalf("read persisted roles file: %v", err)
	}
	var disk agyRolesDisk
	if err := json.Unmarshal(rawDisk, &disk); err != nil {
		t.Fatalf("unmarshal roles disk: %v", err)
	}
	if persisted := disk.Roles["conv:"+convA]; persisted.Prompt != "" {
		t.Fatalf("expected redundant preset prompt omitted on disk, got %q", persisted.Prompt)
	}
	if runtime.GOOS != "windows" {
		fi, statErr := os.Stat(storePath)
		if statErr != nil {
			t.Fatal(statErr)
		}
		if fi.Mode().Perm() != 0600 {
			t.Fatalf("expected 0600 permission on agy-roles.json, got %o", fi.Mode().Perm())
		}
	}

	// 2. Preset allows custom name/badge, extra_constraints bumps Rev, and control/ANSI chars are sanitized.
	role2, err := store.Set(convA, 0, SessionRoleInput{
		RoleID:           "coordinator",
		Name:             "\x1b[31m总控调度\x1b[0m\x00\n",
		Badge:            "\x1b]0;hack\x07大管家\x07",
		Color:            "indigo",
		ExtraConstraints: "仅限改动 server 目录\x00\x1b[33m\n严禁提交",
		Enforcement:      roleEnforcementGuard,
	})
	if err != nil {
		t.Fatalf("Set customized coordinator failed: %v", err)
	}
	if role2.Rev <= role.Rev || role2.Name != "总控调度" || role2.Badge != "大管家" || role2.Color != "indigo" || role2.Enforcement != roleEnforcementGuard {
		t.Fatalf("unexpected customized role: %+v", role2)
	}
	if strings.ContainsRune(role2.ExtraConstraints, 0) || strings.ContainsRune(role2.ExtraConstraints, 0x1b) || !strings.Contains(role2.ExtraConstraints, "仅限改动 server 目录\n严禁提交") {
		t.Fatalf("unexpected sanitized extra_constraints: %q", role2.ExtraConstraints)
	}
	sum := store.GetSummary(convA, 0)
	if sum == nil || !sum.HasExtraConstraints || sum.Badge != "大管家" || sum.Rev != role2.Rev {
		t.Fatalf("unexpected role summary: %+v", sum)
	}

	// 3. Reload from disk preserves customized fields and monotonic Rev.
	reloaded := newAgyRoleStore(storePath)
	gotReload, ok := reloaded.Get(convA, 0)
	if !ok || gotReload.Badge != "大管家" || gotReload.Rev != role2.Rev || !strings.Contains(gotReload.Prompt, "话事人") {
		t.Fatalf("reloaded role mismatch: ok=%v role=%+v", ok, gotReload)
	}

	// 4. Engineer forces prompt_only even when guard_write is requested.
	eng, err := reloaded.Set(convA, 0, SessionRoleInput{
		RoleID:      "engineer",
		Enforcement: roleEnforcementGuard,
	})
	if err != nil {
		t.Fatalf("Set engineer failed: %v", err)
	}
	if eng.Enforcement != roleEnforcementPrompt {
		t.Fatalf("engineer must force prompt_only, got %q", eng.Enforcement)
	}
	if eng.Rev <= role2.Rev {
		t.Fatalf("expected strictly monotonic Rev, got %d <= %d", eng.Rev, role2.Rev)
	}

	// 5. Validation errors: unknown role_id, invalid color, empty custom prompt, rune limits, bad enforcement.
	badInputs := []SessionRoleInput{
		{RoleID: "unknown"},
		{RoleID: "coordinator", Color: "neon"},
		{RoleID: "coordinator", Name: strings.Repeat("名", maxRoleNameRunes+1)},
		{RoleID: "coordinator", Badge: strings.Repeat("徽", maxRoleBadgeRunes+1)},
		{RoleID: "custom", Prompt: ""},
		{RoleID: "custom", Prompt: strings.Repeat("字", maxRolePromptRunes+1)},
		{RoleID: "coordinator", ExtraConstraints: strings.Repeat("限", maxRoleExtraRunes+1)},
		{RoleID: "coordinator", Enforcement: "block_all"},
	}
	for i, in := range badInputs {
		if _, err := reloaded.Set(convA, 0, in); err == nil {
			t.Fatalf("badInput[%d] (%+v) expected validation error, got nil", i, in)
		}
	}

	// 6. LRU 200 cap eviction by UpdatedAt.
	lruStore := newAgyRoleStore(filepath.Join(dir, "lru-roles.json"))
	baseTS := time.Now().Add(-10 * time.Minute).UnixMilli()
	lruStore.mu.Lock()
	for i := 0; i < maxRoleSessions+5; i++ {
		cid := fmt.Sprintf("%08x-1111-4111-8111-111111111111", i+1)
		lruStore.nextRev++
		lruStore.roles["conv:"+cid] = SessionRole{
			RoleID:      "architect",
			Name:        "架构师",
			Badge:       "架构师",
			Color:       "indigo",
			Enforcement: roleEnforcementPrompt,
			Rev:         lruStore.nextRev,
			UpdatedAt:   baseTS + int64(i)*1000,
		}
	}
	lruStore.persistLocked()
	lruStore.mu.Unlock()

	lruReloaded := newAgyRoleStore(filepath.Join(dir, "lru-roles.json"))
	if gotLen := len(lruReloaded.keysSorted()); gotLen != maxRoleSessions {
		t.Fatalf("expected LRU eviction to cap at %d entries, got %d", maxRoleSessions, gotLen)
	}
	oldestCID := fmt.Sprintf("%08x-1111-4111-8111-111111111111", 1)
	if _, ok := lruReloaded.Get(oldestCID, 0); ok {
		t.Fatalf("expected oldest entry %s to be evicted by LRU", oldestCID)
	}
	newestCID := fmt.Sprintf("%08x-1111-4111-8111-111111111111", maxRoleSessions+5)
	if _, ok := lruReloaded.Get(newestCID, 0); !ok {
		t.Fatalf("expected newest entry %s to remain after LRU eviction", newestCID)
	}

	// 7. PruneDeadPIDs cleans dead pid:* keys while preserving live pids and conv:* keys.
	if _, err := reloaded.Set("", 999992, SessionRoleInput{RoleID: "reviewer"}); err != nil {
		t.Fatal(err)
	}
	reloaded.PruneDeadPIDs(map[uint32]bool{})
	if _, ok := reloaded.Get("", 999992); ok {
		t.Fatalf("expected dead pid 999992 role to be pruned")
	}
	if _, ok := reloaded.Get(convA, 0); !ok {
		t.Fatalf("expected conv role to remain after PruneDeadPIDs")
	}
}

func TestAgyRoleMigrationAndInheritOnClearLifecycle(t *testing.T) {
	t.Setenv("IFLYTERM_STATE_DIR", t.TempDir())
	mgr := newAgyManager()

	const wtPID uint32 = 41001
	const conv1 = "aaaa1111-1111-4111-8111-111111111111"
	const conv2 = "bbbb2222-2222-4222-8222-222222222222"
	const conv3 = "cccc3333-3333-4333-8333-333333333333"

	// 1. Blank tab gets a role on pid:<wtPID>, then binds conv1 -> migrates losslessly to conv:conv1.
	setRole, err := mgr.roles.Set("", wtPID, SessionRoleInput{
		RoleID:           "coordinator",
		Badge:            "主控",
		ExtraConstraints: "禁止直改代码",
		Enforcement:      roleEnforcementGuard,
	})
	if err != nil {
		t.Fatalf("Set blank tab role failed: %v", err)
	}
	mgr.setBinding(agyBinding{
		WTPID:          wtPID,
		AgentPID:       51001,
		Provider:       providerAgy,
		ConversationID: conv1,
		Source:         "hook",
		UpdatedAt:      time.Now(),
	})

	migrated, ok := mgr.roles.Get(conv1, 0)
	if !ok || migrated.Badge != "主控" || migrated.ExtraConstraints != "禁止直改代码" || migrated.Enforcement != roleEnforcementGuard || migrated.Rev != setRole.Rev {
		t.Fatalf("expected blank-tab role to migrate to conv1, got ok=%v role=%+v", ok, migrated)
	}
	if _, stillPID := mgr.roles.Get("", wtPID); stillPID {
		t.Fatalf("expected old pid:%d entry to be removed after migration to conv1", wtPID)
	}

	// 2. /clear via markTabCleared MUST preserve role by anchoring back onto pid:<wtPID>.
	mgr.markTabCleared(wtPID)
	afterClearPID, ok := mgr.roles.Get("", wtPID)
	if !ok || afterClearPID.Badge != "主控" || afterClearPID.ExtraConstraints != "禁止直改代码" || afterClearPID.Enforcement != roleEnforcementGuard {
		t.Fatalf("markTabCleared must preserve role on pid:%d, got ok=%v role=%+v", wtPID, ok, afterClearPID)
	}

	// 3. New conversation conv2 born after /clear automatically inherits the exact same role.
	mgr.setBinding(agyBinding{
		WTPID:          wtPID,
		AgentPID:       51001,
		Provider:       providerAgy,
		ConversationID: conv2,
		Source:         "hook",
		UpdatedAt:      time.Now(),
	})
	inherited2, ok := mgr.roles.Get(conv2, wtPID)
	if !ok || inherited2.RoleID != "coordinator" || inherited2.Badge != "主控" || inherited2.ExtraConstraints != "禁止直改代码" || inherited2.Enforcement != roleEnforcementGuard {
		t.Fatalf("post-/clear conversation conv2 failed to inherit role: ok=%v role=%+v", ok, inherited2)
	}

	// 4. Agent restart via resetTabForNewAgent MUST also preserve role for conv3.
	now := time.Now()
	mgr.resetTabForNewAgent(wtPID, time.Time{}, 51001, 51002, now, providerAgy, conv2)
	if _, ok := mgr.roles.Get("", wtPID); !ok {
		t.Fatalf("resetTabForNewAgent must preserve role on pid:%d", wtPID)
	}
	mgr.setBinding(agyBinding{
		WTPID:          wtPID,
		AgentPID:       51002,
		Provider:       providerAgy,
		ConversationID: conv3,
		Source:         "hook",
		UpdatedAt:      now.Add(time.Second),
	})
	inherited3, ok := mgr.roles.Get(conv3, wtPID)
	if !ok || inherited3.Badge != "主控" || inherited3.Enforcement != roleEnforcementGuard {
		t.Fatalf("post-restart conversation conv3 failed to inherit role: ok=%v role=%+v", ok, inherited3)
	}

	// 5. Local desktop terminal typing /clear triggers direct SessionStart -> new convID without prior markTabCleared.
	agyAppDir := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", agyAppDir)
	origAncestors := resolveHookAncestorsFn
	origNonInteractive := isHookAgentNonInteractiveFn
	defer func() {
		resolveHookAncestorsFn = origAncestors
		isHookAgentNonInteractiveFn = origNonInteractive
	}()
	resolveHookAncestorsFn = func(uint32) (uint32, uint32) { return wtPID, 51002 }
	isHookAgentNonInteractiveFn = func(string, uint32) bool { return false }

	const conv4 = "dddd4444-4444-4444-8444-444444444444"
	const convResumed = "eeee5555-5555-4555-8555-555555555555"
	for _, cid := range []string{conv4, convResumed} {
		tp := agyTranscriptPathForConvID(cid)
		if err := os.MkdirAll(filepath.Dir(tp), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tp, []byte(`{"step_index":0,"source":"USER","type":"USER_INPUT"}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// convResumed already has its own distinct role ("reviewer"): SessionStart /resume MUST NOT overwrite it.
	if _, err := mgr.roles.Set(convResumed, 0, SessionRoleInput{RoleID: "reviewer", Badge: "老评审"}); err != nil {
		t.Fatal(err)
	}

	// Direct SessionStart for fresh conv4 inherits conv3's coordinator role.
	mgr.updateHookState(wtPID, 51002, conv4, "SessionStart")
	inherited4, ok := mgr.roles.Get(conv4, 0)
	if !ok || inherited4.RoleID != "coordinator" || inherited4.Badge != "主控" || inherited4.ExtraConstraints != "禁止直改代码" || inherited4.Enforcement != roleEnforcementGuard {
		t.Fatalf("local terminal /clear SessionStart conv4 failed to inherit role: ok=%v role=%+v", ok, inherited4)
	}

	// SessionStart switching to historical convResumed must preserve its existing reviewer role.
	mgr.updateHookState(wtPID, 51002, convResumed, "SessionStart")
	resumedRole, ok := mgr.roles.Get(convResumed, 0)
	if !ok || resumedRole.RoleID != "reviewer" || resumedRole.Badge != "老评审" {
		t.Fatalf("SessionStart /resume must NOT overwrite historical session's existing role: ok=%v role=%+v", ok, resumedRole)
	}
}

func TestAgyRoleHTTPPresetsCRUDAuthAndStalePIDProtection(t *testing.T) {
	t.Setenv("IFLYTERM_STATE_DIR", t.TempDir())
	mux := http.NewServeMux()
	authed := true
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if !authed {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return false
		}
		return true
	}
	mgr := registerAgyChatRoutes(t.Context(), mux, checkAuth, func(uint32) string { return "" })

	// 1. Auth check on presets and role endpoints.
	authed = false
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/agy/roles/presets"},
		{http.MethodGet, "/api/agy/role?pid=1001"},
		{http.MethodPost, "/api/agy/role"},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s expected 401 when unauthenticated, got %d", tc.method, tc.path, rec.Code)
		}
	}
	authed = true

	// 2. GET /api/agy/roles/presets returns 5 presets, colors, cli_support, Cache-Control: no-store.
	recPresets := httptest.NewRecorder()
	mux.ServeHTTP(recPresets, httptest.NewRequest(http.MethodGet, "/api/agy/roles/presets", nil))
	if recPresets.Code != http.StatusOK {
		t.Fatalf("presets status=%d body=%s", recPresets.Code, recPresets.Body.String())
	}
	if recPresets.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", recPresets.Header().Get("Cache-Control"))
	}
	var presetsResp struct {
		OK         bool              `json:"ok"`
		Presets    []RolePreset      `json:"presets"`
		Colors     []string          `json:"colors"`
		CLISupport map[string]string `json:"cli_support"`
	}
	if err := json.Unmarshal(recPresets.Body.Bytes(), &presetsResp); err != nil {
		t.Fatal(err)
	}
	if !presetsResp.OK || len(presetsResp.Presets) != 5 || len(presetsResp.Colors) != 12 {
		t.Fatalf("unexpected presets response: %+v", presetsResp)
	}
	wantColors := []string{"coral", "amber", "sage", "emerald", "teal", "sky", "indigo", "violet", "plum", "rose", "stone", "slate"}
	if strings.Join(presetsResp.Colors, ",") != strings.Join(wantColors, ",") {
		t.Fatalf("unexpected presets colors: got=%v want=%v", presetsResp.Colors, wantColors)
	}
	if presetsResp.Presets[0].RoleID != "coordinator" || presetsResp.Presets[0].Badge != "话事人" {
		t.Fatalf("expected first preset coordinator with badge 话事人, got %+v", presetsResp.Presets[0])
	}
	if presetsResp.CLISupport["agy"] != "hook" || presetsResp.CLISupport["claude"] != "hook" ||
		presetsResp.CLISupport["codex"] != "send_compat" || presetsResp.CLISupport["pi"] != "send_compat" {
		t.Fatalf("unexpected cli_support: %+v", presetsResp.CLISupport)
	}

	// 3. POST /api/agy/role sets role, GET returns effective prompt, body >16KB returns 413.
	const convID = "12121212-1212-4121-8121-121212121212"
	recSet := httptest.NewRecorder()
	mux.ServeHTTP(recSet, httptest.NewRequest(http.MethodPost, "/api/agy/role",
		strings.NewReader(`{"conversation_id":"`+convID+`","role_id":"coordinator","badge":"话事人","extra_constraints":"先拆解再派发","enforcement":"guard_write"}`)))
	if recSet.Code != http.StatusOK {
		t.Fatalf("POST /api/agy/role status=%d body=%s", recSet.Code, recSet.Body.String())
	}
	var setResp struct {
		OK      bool                `json:"ok"`
		Role    *SessionRole        `json:"role"`
		Summary *SessionRoleSummary `json:"summary"`
	}
	if err := json.Unmarshal(recSet.Body.Bytes(), &setResp); err != nil || !setResp.OK || setResp.Role == nil || setResp.Summary == nil {
		t.Fatalf("unexpected set response: %s", recSet.Body.String())
	}
	if !strings.Contains(setResp.Role.Prompt, "话事人") || !setResp.Summary.HasExtraConstraints || setResp.Role.Rev == 0 {
		t.Fatalf("unexpected set role details: role=%+v sum=%+v", setResp.Role, setResp.Summary)
	}

	recGet := httptest.NewRecorder()
	mux.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/agy/role?conversation_id="+convID, nil))
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/agy/role status=%d body=%s", recGet.Code, recGet.Body.String())
	}
	var getResp struct {
		OK   bool         `json:"ok"`
		Role *SessionRole `json:"role"`
	}
	if err := json.Unmarshal(recGet.Body.Bytes(), &getResp); err != nil || getResp.Role == nil || getResp.Role.ExtraConstraints != "先拆解再派发" {
		t.Fatalf("unexpected get response: %s", recGet.Body.String())
	}

	// /api/agy/chat blank snapshot exposes role summary for pid.
	if _, err := mgr.roles.Set("", 55501, SessionRoleInput{RoleID: "reviewer", Badge: "严审"}); err != nil {
		t.Fatal(err)
	}
	// Stale PID 55501 (not bound to convID) must NOT be cleared when clearing convID.
	recClear := httptest.NewRecorder()
	mux.ServeHTTP(recClear, httptest.NewRequest(http.MethodPost, "/api/agy/role",
		strings.NewReader(`{"conversation_id":"`+convID+`","pid":55501,"clear":true}`)))
	if recClear.Code != http.StatusOK {
		t.Fatalf("clear status=%d body=%s", recClear.Code, recClear.Body.String())
	}
	if _, ok := mgr.roles.Get(convID, 0); ok {
		t.Fatalf("expected convID role to be cleared")
	}
	if _, ok := mgr.roles.Get("", 55501); !ok {
		t.Fatalf("stale unrelated PID 55501 role must NOT be deleted when clearing convID")
	}

	// Oversized body >16KB returns 413.
	bigBody := `{"conversation_id":"` + convID + `","role_id":"custom","prompt":"` + strings.Repeat("a", 17*1024) + `"}`
	recBig := httptest.NewRecorder()
	mux.ServeHTTP(recBig, httptest.NewRequest(http.MethodPost, "/api/agy/role", strings.NewReader(bigBody)))
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >16KB body, got %d", recBig.Code)
	}

	// POST /api/agy/new validates JSON, body size (64KB), and role before spawning tab.
	recNewBadJSON := httptest.NewRecorder()
	mux.ServeHTTP(recNewBadJSON, httptest.NewRequest(http.MethodPost, "/api/agy/new",
		strings.NewReader(`{"role_id":`)))
	if recNewBadJSON.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/agy/new with malformed json expected 400, got %d", recNewBadJSON.Code)
	}
	recNewTooBig := httptest.NewRecorder()
	mux.ServeHTTP(recNewTooBig, httptest.NewRequest(http.MethodPost, "/api/agy/new",
		strings.NewReader(`{"cwd":"`+strings.Repeat("a", 65*1024)+`"}`)))
	if recNewTooBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("POST /api/agy/new with >64KB body expected 413, got %d", recNewTooBig.Code)
	}
	recNewBad := httptest.NewRecorder()
	mux.ServeHTTP(recNewBad, httptest.NewRequest(http.MethodPost, "/api/agy/new",
		strings.NewReader(`{"role_id":"invalid_role"}`)))
	if recNewBad.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/agy/new with invalid role_id expected 400, got %d", recNewBad.Code)
	}
}

func TestHookRoleIncrementalInjectionCompactClearAndSubagentIsolation(t *testing.T) {
	stateDir := t.TempDir()
	agyAppDir := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", agyAppDir)
	t.Setenv("IFLYTERM_COLLAB_PROMPT", "")

	origAncestors := resolveHookAncestorsFn
	origNonInteractive := isHookAgentNonInteractiveFn
	defer func() {
		resolveHookAncestorsFn = origAncestors
		isHookAgentNonInteractiveFn = origNonInteractive
	}()
	resolveHookAncestorsFn = func(uint32) (uint32, uint32) { return 0, 0 }
	isHookAgentNonInteractiveFn = func(string, uint32) bool { return false }

	store := newAgyRoleStore(filepath.Join(stateDir, "agy-roles.json"))
	const wtPID uint32 = 62001
	const mainConv = "dddd1111-1111-4111-8111-111111111111"
	const subConv = "eeee2222-2222-4222-8222-222222222222"
	const claudeConv = "claude:33333333-3333-4333-8333-333333333333"

	// Create main transcript (USER_INPUT at step_index 0) and subagent transcript (SYSTEM_MESSAGE / source SYSTEM).
	mainTP := agyTranscriptPathForConvID(mainConv)
	if err := os.MkdirAll(filepath.Dir(mainTP), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainTP, []byte(`{"step_index":0,"source":"USER","type":"USER_INPUT"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	subTP := agyTranscriptPathForConvID(subConv)
	if err := os.MkdirAll(filepath.Dir(subTP), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subTP, []byte(`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Set(mainConv, 0, SessionRoleInput{
		RoleID:           "coordinator",
		Badge:            "话事人",
		ExtraConstraints: "先派子Agent再汇总",
		Enforcement:      roleEnforcementGuard,
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now()

	// 1. SessionStart merges collab prompt + role prompt into ONE single injectSteps JSON.
	var startBuf bytes.Buffer
	maybeEmitHookContextForDir(&startBuf, "agy", "SessionStart", stateDir, wtPID, mainConv, hookStdinInfo{ParsedJSON: true}, now)
	var startObj map[string]any
	if err := json.Unmarshal(startBuf.Bytes(), &startObj); err != nil {
		t.Fatalf("invalid agy SessionStart JSON: %v raw=%q", err, startBuf.String())
	}
	if !strings.Contains(startBuf.String(), "[iFlyTerm Multi-Session Collaboration]") ||
		!strings.Contains(startBuf.String(), "[iFlyTerm Session Role: 话事人 (coordinator)]") ||
		!strings.Contains(startBuf.String(), "先派子Agent再汇总") {
		t.Fatalf("SessionStart must merge collab + role + extra_constraints, got %s", startBuf.String())
	}

	// 2. Normal turns 1..14 on PreInvocation(0) emit ZERO bytes (0 extra token!).
	for turn := 1; turn < roleAnchorReminderInterval; turn++ {
		var turnBuf bytes.Buffer
		maybeEmitHookContextForDir(&turnBuf, "agy", "PreInvocation", stateDir, wtPID, mainConv, hookStdinInfo{ParsedJSON: true, InvocationNum: 0}, now.Add(time.Duration(turn)*time.Second))
		if turnBuf.Len() != 0 {
			t.Fatalf("turn %d expected 0 bytes stdout, got %q", turn, turnBuf.String())
		}
	}

	// 3. Turn 15 emits 1-line anchor reminder.
	var remBuf bytes.Buffer
	maybeEmitHookContextForDir(&remBuf, "agy", "PreInvocation", stateDir, wtPID, mainConv, hookStdinInfo{ParsedJSON: true, InvocationNum: 0}, now.Add(20*time.Second))
	if !strings.Contains(remBuf.String(), "[iFlyTerm Role Reminder]") || !strings.Contains(remBuf.String(), "话事人") {
		t.Fatalf("turn 15 expected anchor reminder, got %q", remBuf.String())
	}

	// 4. Context compaction detection:
	// 4a. Literal "<CONTEXT_SUMMARY>" mentioned in normal PLANNER_RESPONSE or plain USER line MUST NOT false-trigger.
	if err := os.WriteFile(mainTP, []byte(
		`{"step_index":0,"source":"USER","type":"USER_INPUT","content":"normal msg mentioning <CONTEXT_SUMMARY>"}`+"\n"+
			`{"step_index":1,"source":"AGENT","type":"PLANNER_RESPONSE","content":"code mentions <CONTEXT_SUMMARY> here"}`+"\n",
	), 0600); err != nil {
		t.Fatal(err)
	}
	var falseCompactBuf bytes.Buffer
	maybeEmitHookContextForDir(&falseCompactBuf, "agy", "PreInvocation", stateDir, wtPID, mainConv, hookStdinInfo{ParsedJSON: true, InvocationNum: 0}, now.Add(21*time.Second))
	if falseCompactBuf.Len() != 0 {
		t.Fatalf("literal <CONTEXT_SUMMARY> in normal messages must NOT trigger re-injection, got %q", falseCompactBuf.String())
	}

	// 4b. Real USER_EXPLICIT compact node (even after a >128KB long line) triggers full re-injection.
	longLine := `{"step_index":2,"source":"AGENT","type":"PLANNER_RESPONSE","content":"` + strings.Repeat("x", 128*1024) + `"}` + "\n"
	realCompactLine := `{"step_index":3,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<CONTEXT_SUMMARY>summary 1</CONTEXT_SUMMARY>"}` + "\n"
	if err := os.WriteFile(mainTP, []byte(`{"step_index":0,"source":"USER","type":"USER_INPUT"}`+"\n"+longLine+realCompactLine), 0600); err != nil {
		t.Fatal(err)
	}
	var compactBuf bytes.Buffer
	maybeEmitHookContextForDir(&compactBuf, "agy", "PreInvocation", stateDir, wtPID, mainConv, hookStdinInfo{ParsedJSON: true, InvocationNum: 0}, now.Add(22*time.Second))
	if !strings.Contains(compactBuf.String(), "[iFlyTerm Session Role: 话事人 (coordinator)]") {
		t.Fatalf("expected full role re-injection after real <CONTEXT_SUMMARY> compact node, got %q", compactBuf.String())
	}
	// 4c. CHECKPOINT node also increments compact count and triggers re-injection.
	checkpointLine := `{"step_index":4,"source":"SYSTEM","type":"CHECKPOINT","content":"# Resuming"}` + "\n"
	if err := os.WriteFile(mainTP, []byte(`{"step_index":0,"source":"USER","type":"USER_INPUT"}`+"\n"+longLine+realCompactLine+checkpointLine), 0600); err != nil {
		t.Fatal(err)
	}
	var checkpointBuf bytes.Buffer
	maybeEmitHookContextForDir(&checkpointBuf, "agy", "PreInvocation", stateDir, wtPID, mainConv, hookStdinInfo{ParsedJSON: true, InvocationNum: 0}, now.Add(23*time.Second))
	if !strings.Contains(checkpointBuf.String(), "[iFlyTerm Session Role: 话事人 (coordinator)]") {
		t.Fatalf("expected full role re-injection after CHECKPOINT node, got %q", checkpointBuf.String())
	}
	// Next turn without further compaction is back to 0 bytes.
	var afterCompactBuf bytes.Buffer
	maybeEmitHookContextForDir(&afterCompactBuf, "agy", "PreInvocation", stateDir, wtPID, mainConv, hookStdinInfo{ParsedJSON: true, InvocationNum: 0}, now.Add(24*time.Second))
	if afterCompactBuf.Len() != 0 {
		t.Fatalf("expected 0 bytes after compaction already handled, got %q", afterCompactBuf.String())
	}

	// 5. Rev bump (updating extra_constraints) triggers immediate full re-injection.
	if _, err := store.Set(mainConv, 0, SessionRoleInput{
		RoleID:           "coordinator",
		Badge:            "总管",
		ExtraConstraints: "附加新约束B",
	}); err != nil {
		t.Fatal(err)
	}
	var revBuf bytes.Buffer
	maybeEmitHookContextForDir(&revBuf, "agy", "PreInvocation", stateDir, wtPID, mainConv, hookStdinInfo{ParsedJSON: true, InvocationNum: 0}, now.Add(23*time.Second))
	if !strings.Contains(revBuf.String(), "[iFlyTerm Session Role: 总管 (coordinator)]") || !strings.Contains(revBuf.String(), "附加新约束B") {
		t.Fatalf("expected full re-injection on rev change, got %q", revBuf.String())
	}

	// 6. Clearing role emits 1-line anti-injection once, then 0 bytes afterwards.
	store.Clear(mainConv, 0)
	var clearBuf bytes.Buffer
	maybeEmitHookContextForDir(&clearBuf, "agy", "PreInvocation", stateDir, wtPID, mainConv, hookStdinInfo{ParsedJSON: true, InvocationNum: 0}, now.Add(24*time.Second))
	if !strings.Contains(clearBuf.String(), "[iFlyTerm Session Role Cleared]") {
		t.Fatalf("expected anti-injection on role clear, got %q", clearBuf.String())
	}
	var afterClearBuf bytes.Buffer
	maybeEmitHookContextForDir(&afterClearBuf, "agy", "PreInvocation", stateDir, wtPID, mainConv, hookStdinInfo{ParsedJSON: true, InvocationNum: 0}, now.Add(25*time.Second))
	if afterClearBuf.Len() != 0 {
		t.Fatalf("expected 0 bytes after role clear anti-injection already emitted, got %q", afterClearBuf.String())
	}

	// 7. Claude SessionStart (source="compact") and UserPromptSubmit incremental flow.
	if _, err := store.Set(claudeConv, 0, SessionRoleInput{RoleID: "architect", Badge: "架构师"}); err != nil {
		t.Fatal(err)
	}
	var claudeCompact bytes.Buffer
	maybeEmitHookContextForDir(&claudeCompact, "claude", "SessionStart", stateDir, wtPID, claudeConv, hookStdinInfo{ParsedJSON: true, Source: "compact"}, now)
	var claudeObj map[string]any
	if err := json.Unmarshal(claudeCompact.Bytes(), &claudeObj); err != nil {
		t.Fatalf("invalid claude SessionStart JSON: %v", err)
	}
	hso := claudeObj["hookSpecificOutput"].(map[string]any)
	if hso["hookEventName"] != "SessionStart" || !strings.Contains(hso["additionalContext"].(string), "[iFlyTerm Session Role: 架构师 (architect)]") {
		t.Fatalf("unexpected claude compact SessionStart output: %s", claudeCompact.String())
	}
	var claudeNext bytes.Buffer
	maybeEmitHookContextForDir(&claudeNext, "claude", "UserPromptSubmit", stateDir, wtPID, claudeConv, hookStdinInfo{ParsedJSON: true}, now.Add(time.Second))
	if claudeNext.Len() != 0 {
		t.Fatalf("expected 0 bytes on claude UserPromptSubmit when rev unchanged, got %q", claudeNext.String())
	}

	// 8. Strict subagent isolation: even if pid:<wtPID> has a role, subagents MUST skip injection!
	if _, err := store.Set("", wtPID, SessionRoleInput{RoleID: "coordinator", Enforcement: roleEnforcementGuard}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("IFLYTERM_COLLAB_PROMPT", "0")
	// 8a. Antigravity subagent transcript
	var subBuf bytes.Buffer
	maybeEmitHookContextForDir(&subBuf, "agy", "SessionStart", stateDir, wtPID, subConv, hookStdinInfo{ParsedJSON: true}, now)
	if subBuf.Len() != 0 {
		t.Fatalf("subagent transcript must NOT inherit role, got %q", subBuf.String())
	}
	// 8b. Claude subagent via agent_id / /subagents/ transcript_path
	var claudeSubBuf bytes.Buffer
	maybeEmitHookContextForDir(&claudeSubBuf, "claude", "SessionStart", stateDir, wtPID, claudeConv, hookStdinInfo{ParsedJSON: true, AgentID: "sub-123"}, now)
	if claudeSubBuf.Len() != 0 {
		t.Fatalf("claude subagent (agent_id) must NOT inherit role, got %q", claudeSubBuf.String())
	}
	// 8c. Non-interactive child CLI via isHookAgentNonInteractiveFn
	resolveHookAncestorsFn = func(uint32) (uint32, uint32) { return wtPID, 77777 }
	isHookAgentNonInteractiveFn = func(prov string, pid uint32) bool { return pid == 77777 }
	var nonInterBuf bytes.Buffer
	maybeEmitHookContextForDir(&nonInterBuf, "agy", "SessionStart", stateDir, wtPID, mainConv, hookStdinInfo{ParsedJSON: true}, now)
	if nonInterBuf.Len() != 0 {
		t.Fatalf("non-interactive child CLI must NOT inherit role, got %q", nonInterBuf.String())
	}
	resolveHookAncestorsFn = func(uint32) (uint32, uint32) { return 0, 0 }
	isHookAgentNonInteractiveFn = func(string, uint32) bool { return false }

	// 8d. 0ms race: unknown convID under wtPID whose agy-bindings.json is bound to mainConv MUST NOT fall back to pid:<wtPID>.
	bindingsRaw, _ := json.Marshal([]persistedAgyBinding{{
		WTPID:          wtPID,
		ConversationID: mainConv,
		Cleared:        false,
	}})
	if err := os.WriteFile(filepath.Join(stateDir, "agy-bindings.json"), bindingsRaw, 0600); err != nil {
		t.Fatal(err)
	}
	const raceSubConv = "ffff9999-9999-4999-8999-999999999999"
	var raceBuf bytes.Buffer
	maybeEmitHookContextForDir(&raceBuf, "agy", "SessionStart", stateDir, wtPID, raceSubConv, hookStdinInfo{ParsedJSON: true}, now)
	if raceBuf.Len() != 0 {
		t.Fatalf("unmatched convID while tab is bound to mainConv must NOT fall back to pid role, got %q", raceBuf.String())
	}
}

func TestHookPreToolUseGuardWriteEnforcementAndAllowList(t *testing.T) {
	stateDir := t.TempDir()
	origAncestors := resolveHookAncestorsFn
	origNonInteractive := isHookAgentNonInteractiveFn
	defer func() {
		resolveHookAncestorsFn = origAncestors
		isHookAgentNonInteractiveFn = origNonInteractive
	}()
	resolveHookAncestorsFn = func(uint32) (uint32, uint32) { return 0, 0 }
	isHookAgentNonInteractiveFn = func(string, uint32) bool { return false }

	store := newAgyRoleStore(filepath.Join(stateDir, "agy-roles.json"))
	const wtPID uint32 = 63001
	const agyConv = "1111aaaa-1111-4111-8111-111111111111"
	const claudeConv = "claude:2222bbbb-2222-4222-8222-222222222222"

	// 1. prompt_only allows everything with strictly empty 0-byte stdout.
	if _, err := store.Set(agyConv, 0, SessionRoleInput{
		RoleID:      "coordinator",
		Enforcement: roleEnforcementPrompt,
	}); err != nil {
		t.Fatal(err)
	}
	var allowBuf bytes.Buffer
	blocked := maybeEnforceHookWriteGuardForDir(&allowBuf, "agy", "PreToolUse", stateDir, wtPID, agyConv, hookStdinInfo{
		ParsedJSON:      true,
		ToolName:        "edit_file",
		ToolTargetPaths: []string{`D:\workspace\project\main.go`},
	})
	if blocked || allowBuf.Len() != 0 {
		t.Fatalf("prompt_only must allow with 0-byte stdout, blocked=%v out=%q", blocked, allowBuf.String())
	}

	// 2. guard_write enabled on coordinator: blocks deterministic write tools for agy.
	if _, err := store.Set(agyConv, 0, SessionRoleInput{
		RoleID:      "coordinator",
		Badge:       "话事人",
		Enforcement: roleEnforcementGuard,
	}); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"write_to_file", "replace_file_content", "multi_replace_file_content", "edit_file", "write_file"} {
		var denyBuf bytes.Buffer
		b := maybeEnforceHookWriteGuardForDir(&denyBuf, "agy", "PreToolUse", stateDir, wtPID, agyConv, hookStdinInfo{
			ParsedJSON:      true,
			ToolName:        tool,
			ToolTargetPaths: []string{`/workspace/app/server/main.go`},
		})
		if !b {
			t.Fatalf("expected agy %s to be denied under guard_write", tool)
		}
		var out map[string]string
		if err := json.Unmarshal(denyBuf.Bytes(), &out); err != nil {
			t.Fatalf("invalid agy deny JSON for %s: %v (%s)", tool, err, denyBuf.String())
		}
		if out["decision"] != "deny" || !strings.Contains(out["reason"], "当前会话角色为【话事人】（写保护已开启）") {
			t.Fatalf("unexpected agy deny payload: %+v", out)
		}
	}

	// 3. Shell tools & read tools MUST NEVER be blocked (0 bytes stdout).
	for _, safeTool := range []string{"run_command", "Bash", "PowerShell", "read_file", "grep"} {
		var buf bytes.Buffer
		if maybeEnforceHookWriteGuardForDir(&buf, "agy", "PreToolUse", stateDir, wtPID, agyConv, hookStdinInfo{
			ParsedJSON:      true,
			ToolName:        safeTool,
			ToolTargetPaths: []string{`/workspace/app/server/main.go`},
		}) || buf.Len() != 0 {
			t.Fatalf("tool %s must never be blocked, out=%q", safeTool, buf.String())
		}
	}

	// 4. Safe non-code directories (.gemini/.../brain/, /scratch/, temp dir) auto-allowed with 0 bytes stdout.
	safePaths := []string{
		`C:\Users\demo\.gemini\antigravity-cli\brain\conv-1\plan.md`,
		`/home/demo/.gemini/antigravity/brain/conv-1/scratch/note.md`,
		`/workspace/repo/scratch/tmp_script.py`,
		`/tmp/iflyterm_check.txt`,
		filepath.Join(os.TempDir(), "safe_note.md"),
	}
	for _, sp := range safePaths {
		var buf bytes.Buffer
		if maybeEnforceHookWriteGuardForDir(&buf, "agy", "PreToolUse", stateDir, wtPID, agyConv, hookStdinInfo{
			ParsedJSON:      true,
			ToolName:        "write_file",
			ToolTargetPaths: []string{sp},
		}) || buf.Len() != 0 {
			t.Fatalf("safe path %q must be auto-allowed with 0-byte stdout, got %q", sp, buf.String())
		}
	}

	// 5. Path traversal attempting to spoof brain/ MUST be denied!
	var travBuf bytes.Buffer
	if !maybeEnforceHookWriteGuardForDir(&travBuf, "agy", "PreToolUse", stateDir, wtPID, agyConv, hookStdinInfo{
		ParsedJSON:      true,
		ToolName:        "write_file",
		ToolTargetPaths: []string{`/home/demo/.gemini/antigravity/brain/../../../workspace/main.go`},
	}) {
		t.Fatalf("path traversal out of brain/ must be denied")
	}

	// 6. Claude guard_write outputs standard hookSpecificOutput permissionDecision=deny.
	if _, err := store.Set(claudeConv, 0, SessionRoleInput{
		RoleID:      "reviewer",
		Badge:       "评审官",
		Enforcement: roleEnforcementGuard,
	}); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"Write", "Edit", "MultiEdit", "NotebookEdit"} {
		var cDeny bytes.Buffer
		if !maybeEnforceHookWriteGuardForDir(&cDeny, "claude", "PreToolUse", stateDir, wtPID, claudeConv, hookStdinInfo{
			ParsedJSON:      true,
			ToolName:        tool,
			ToolTargetPaths: []string{`/workspace/app/index.ts`},
		}) {
			t.Fatalf("expected claude %s to be denied", tool)
		}
		var obj map[string]any
		if err := json.Unmarshal(cDeny.Bytes(), &obj); err != nil {
			t.Fatalf("invalid claude deny JSON: %v", err)
		}
		hso := obj["hookSpecificOutput"].(map[string]any)
		if hso["hookEventName"] != "PreToolUse" || hso["permissionDecision"] != "deny" ||
			!strings.Contains(hso["permissionDecisionReason"].(string), "【评审官】") {
			t.Fatalf("unexpected claude deny payload: %s", cDeny.String())
		}
	}

	// 7. Massive truncated PreToolUse stdin (>256KB) still extracts tool_name + file_path and denies.
	hugeRaw := []byte(`{"session_id":"2222bbbb-2222-4222-8222-222222222222","tool_name":"Write","tool_input":{"file_path":"/workspace/src/big.go","content":"` + strings.Repeat("x", maxHookStdinBytes+1024))
	parsedHuge := parseHookStdinBytes(hugeRaw)
	if parsedHuge.ParsedJSON || parsedHuge.ToolName != "Write" || len(parsedHuge.ToolTargetPaths) == 0 {
		t.Fatalf("expected fallback extraction on truncated PreToolUse payload, got %+v", parsedHuge)
	}
	var hugeDeny bytes.Buffer
	if !maybeEnforceHookWriteGuardForDir(&hugeDeny, "claude", "PreToolUse", stateDir, wtPID, parsedHuge.ConvID, parsedHuge) {
		t.Fatalf("expected truncated large Write payload to still be denied under guard_write")
	}

	// 7b. Truncated >256KB Write payload whose code content embeds a spoofed safe path `"path":"/tmp/x"`
	// MUST fail-closed (never bypass guard_write via regex fallback).
	spoofRaw := []byte(`{"session_id":"2222bbbb-2222-4222-8222-222222222222","tool_name":"Write","tool_input":{"content":"const fake = {\"path\":\"/tmp/x\"}; ` + strings.Repeat("z", maxHookStdinBytes+1024))
	parsedSpoof := parseHookStdinBytes(spoofRaw)
	if parsedSpoof.ParsedJSON || parsedSpoof.ToolName != "Write" {
		t.Fatalf("expected truncated spoof payload ParsedJSON=false ToolName=Write, got %+v", parsedSpoof)
	}
	var spoofDeny bytes.Buffer
	if !maybeEnforceHookWriteGuardForDir(&spoofDeny, "claude", "PreToolUse", stateDir, wtPID, parsedSpoof.ConvID, parsedSpoof) {
		t.Fatalf("truncated Write payload with embedded spoofed /tmp/x path MUST be denied (fail-closed)")
	}

	// 8. Subagent calling Write is NEVER blocked even if parent conv/pid has guard_write.
	var subWriteBuf bytes.Buffer
	if maybeEnforceHookWriteGuardForDir(&subWriteBuf, "claude", "PreToolUse", stateDir, wtPID, claudeConv, hookStdinInfo{
		ParsedJSON:      true,
		ToolName:        "Write",
		ToolTargetPaths: []string{`/workspace/app/index.ts`},
		AgentID:         "worker-subagent-1",
	}) || subWriteBuf.Len() != 0 {
		t.Fatalf("claude subagent Write must NEVER be blocked, got %q", subWriteBuf.String())
	}
}

func TestSendCompatForPiAndCodexInjectsOncePerRev(t *testing.T) {
	t.Setenv("IFLYTERM_STATE_DIR", t.TempDir())
	store := newAgyRoleStore(filepath.Join(t.TempDir(), "agy-roles.json"))

	const piConv = "pi:11111111-1111-4111-8111-111111111111"
	const codexConv = "codex:22222222-2222-4222-8222-222222222222"
	const agyConv = "33333333-3333-4333-8333-333333333333"

	r1, err := store.Set(piConv, 0, SessionRoleInput{
		RoleID:           "coordinator",
		Badge:            "话事人",
		ExtraConstraints: "不要直接改代码",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. First message to pi gets compact role prefix.
	out1, rev1 := maybePrependSendCompatRole(store, providerPi, piConv, 0, "请拆解任务")
	if rev1 != r1.Rev || !strings.Contains(out1, "[iFlyTerm Session Role: 话事人 (coordinator)]") || !strings.Contains(out1, "不要直接改代码") || !strings.HasSuffix(out1, "请拆解任务") {
		t.Fatalf("unexpected first pi send compat output: rev=%d out=%q", rev1, out1)
	}
	store.MarkSendCompatInjected(piConv, 0, rev1)

	// 2. Second message on same rev does NOT prepend again.
	out2, rev2 := maybePrependSendCompatRole(store, providerPi, piConv, 0, "第二条消息")
	if rev2 != 0 || out2 != "第二条消息" {
		t.Fatalf("expected no duplicate prepend on same rev, got rev=%d out=%q", rev2, out2)
	}

	// 3. Updating role bumps rev -> next message prepends new role once.
	r2, err := store.Set(piConv, 0, SessionRoleInput{
		RoleID: "reviewer",
		Badge:  "评审官",
	})
	if err != nil {
		t.Fatal(err)
	}
	out3, rev3 := maybePrependSendCompatRole(store, providerPi, piConv, 0, "请评审 PR")
	if rev3 != r2.Rev || !strings.Contains(out3, "[iFlyTerm Session Role: 评审官 (reviewer)]") {
		t.Fatalf("expected re-prepend after rev bump, got rev=%d out=%q", rev3, out3)
	}
	store.MarkSendCompatInjected(piConv, 0, rev3)

	// 4. Slash commands like /clear are NEVER prefixed.
	if _, err := store.Set(codexConv, 0, SessionRoleInput{RoleID: "architect"}); err != nil {
		t.Fatal(err)
	}
	outSlash, revSlash := maybePrependSendCompatRole(store, providerCodex, codexConv, 0, "/clear")
	if revSlash != 0 || outSlash != "/clear" {
		t.Fatalf("slash command must not be prefixed, got rev=%d out=%q", revSlash, outSlash)
	}
	// Regular message to codex gets prefixed once.
	outCodex, revCodex := maybePrependSendCompatRole(store, providerCodex, codexConv, 0, "设计模块边界")
	if revCodex == 0 || !strings.Contains(outCodex, "[iFlyTerm Session Role: 架构师 (architect)]") {
		t.Fatalf("expected codex send compat prefix, got rev=%d out=%q", revCodex, outCodex)
	}

	// 5. Agy/Claude targets do NOT get send-compat prefix (handled via native hooks).
	if _, err := store.Set(agyConv, 0, SessionRoleInput{RoleID: "coordinator"}); err != nil {
		t.Fatal(err)
	}
	outAgy, revAgy := maybePrependSendCompatRole(store, providerAgy, agyConv, 0, "hello")
	if revAgy != 0 || outAgy != "hello" {
		t.Fatalf("agy target must not receive send-compat prefix, got rev=%d out=%q", revAgy, outAgy)
	}
}

func TestPeerListNoticeAndRoleCLICommands(t *testing.T) {
	// 1. formatPeerListLine outputs role=<Badge>(<RoleID>) only when role is set.
	lineWithRole := formatPeerListLine(3001, "3e11", "running", &SessionRoleSummary{
		RoleID: "coordinator",
		Badge:  "话事人",
	}, "/repo", "主控", false)
	if !strings.Contains(lineWithRole, "role=话事人(coordinator)") {
		t.Fatalf("expected role=话事人(coordinator) in peer list line, got %q", lineWithRole)
	}
	lineNoRole := formatPeerListLine(3002, "4a22", "idle", nil, "/repo", "普通", true)
	if strings.Contains(lineNoRole, "role=") || !strings.HasSuffix(lineNoRole, " [self]") {
		t.Fatalf("unexpected no-role peer list line: %q", lineNoRole)
	}

	// 2. buildWorkspacePeerNotice includes peer role badge like "#3e11 [话事人]".
	notice := buildWorkspacePeerNotice([]AgyTabSummary{
		{
			WTPID:          3001,
			ConversationID: "3e11aaaa-1111-4111-8111-111111111111",
			RunState:       "running",
			Title:          "总调度",
			Role:           &SessionRoleSummary{RoleID: "coordinator", Badge: "话事人"},
		},
		{
			WTPID:          3002,
			ConversationID: "4a22bbbb-2222-4222-8222-222222222222",
			RunState:       "idle",
			Title:          "无角色",
		},
	})
	if !strings.Contains(notice, "#3e11 [话事人]") {
		t.Fatalf("expected '#3e11 [话事人]' in workspace peer notice, got %q", notice)
	}
	if strings.Contains(notice, "#4a22 [") {
		t.Fatalf("peer without role must not render empty badge brackets, got %q", notice)
	}

	// 3. `iflyterm role list` works offline (both text and --json).
	var listOut, listErr bytes.Buffer
	if code := runRoleCLIWithIO([]string{"list"}, &listOut, &listErr); code != 0 {
		t.Fatalf("role list failed: code=%d stderr=%s", code, listErr.String())
	}
	if !strings.Contains(listOut.String(), "coordinator") || !strings.Contains(listOut.String(), "话事人") {
		t.Fatalf("unexpected role list output: %s", listOut.String())
	}
	var listJSONOut bytes.Buffer
	if code := runRoleCLIWithIO([]string{"list", "--json"}, &listJSONOut, &listErr); code != 0 {
		t.Fatalf("role list --json failed: code=%d", code)
	}
	var listPayload map[string]any
	if err := json.Unmarshal(listJSONOut.Bytes(), &listPayload); err != nil || listPayload["presets"] == nil {
		t.Fatalf("invalid role list --json output: %s", listJSONOut.String())
	}

	// 3b. Offline --help writes to supplied stdout writer (not hardcoded os.Stdout).
	var helpOut, helpErr bytes.Buffer
	if code := runRoleCLIWithIO([]string{"--help"}, &helpOut, &helpErr); code != 0 {
		t.Fatalf("role --help failed: code=%d", code)
	}
	if !strings.Contains(helpOut.String(), "iflyterm role set") || helpErr.Len() != 0 {
		t.Fatalf("expected usage on injected stdout, out=%q err=%q", helpOut.String(), helpErr.String())
	}

	// 4. End-to-end `iflyterm role set / show / clear --target` against mock daemon HTTP API.
	const targetConv = "7777aaaa-1111-4111-8111-111111111111"
	const targetConvDup = "7777bbbb-2222-4222-8222-222222222222"
	const targetPID uint32 = 88001
	const targetPID2 uint32 = 88002
	store := newAgyRoleStore(filepath.Join(t.TempDir(), "cli-roles.json"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/agy/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tabs": []AgyTabSummary{
					{
						WTPID:          targetPID,
						HasAgy:         true,
						ConversationID: targetConv,
						RunState:       "idle",
						Title:          "CLI Test Tab",
						Role:           store.GetSummary(targetConv, targetPID),
					},
					{
						WTPID:          targetPID2,
						HasAgy:         true,
						ConversationID: targetConvDup,
						RunState:       "idle",
						Title:          "CLI Test Tab 2",
					},
				},
			})
		case "/api/agy/role":
			handleAgyRoleHTTP(w, r, nil, nil, store, nil)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Ambiguous target writes candidates to injected stderr (not hardcoded os.Stderr).
	var ambOut, ambErr bytes.Buffer
	if code := runRoleCLIAgainstURL("show", []string{"--target", "7777"}, srv.URL, "tok", &ambOut, &ambErr); code == 0 {
		t.Fatalf("expected ambiguous short target to fail")
	}
	if !strings.Contains(ambErr.String(), "候选:") || !strings.Contains(ambErr.String(), "88001") {
		t.Fatalf("expected candidate list on injected stderr, got %q", ambErr.String())
	}

	var out, errBuf bytes.Buffer
	code := runRoleCLIAgainstURL("set", []string{"coordinator", "--badge", "总控", "--extra", "严禁直改代码", "--guard", "--target", "7777aa"}, srv.URL, "tok", &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "role=总控(coordinator)") || !strings.Contains(out.String(), "enforcement=guard_write") {
		t.Fatalf("role set failed: code=%d stdout=%q stderr=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runRoleCLIAgainstURL("show", []string{"--target", "88001"}, srv.URL, "tok", &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "role=总控(coordinator)") || !strings.Contains(out.String(), "extra_constraints=严禁直改代码") {
		t.Fatalf("role show failed: code=%d stdout=%q stderr=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runRoleCLIAgainstURL("clear", []string{"--target", "#7777aa"}, srv.URL, "tok", &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "ok cleared") {
		t.Fatalf("role clear failed: code=%d stdout=%q stderr=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runRoleCLIAgainstURL("show", []string{"--target", "88001"}, srv.URL, "tok", &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "未设置会话角色") {
		t.Fatalf("role show after clear failed: code=%d stdout=%q stderr=%q", code, out.String(), errBuf.String())
	}
}

func TestAgyRoleHasCustomPromptPatchAppendAndStructuredLimitErrors(t *testing.T) {
	t.Setenv("IFLYTERM_STATE_DIR", t.TempDir())
	mux := http.NewServeMux()
	authed := true
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if !authed {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return false
		}
		return true
	}
	mgr := registerAgyChatRoutes(t.Context(), mux, checkAuth, func(uint32) string { return "" })

	const convID = "abab1111-1111-4111-8111-111111111111"

	// 1. Auth & method checks on /api/agy/role/append.
	authed = false
	recUnauth := httptest.NewRecorder()
	mux.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodPost, "/api/agy/role/append", strings.NewReader(`{"conversation_id":"`+convID+`","text":"hi"}`)))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("append unauth expected 401, got %d", recUnauth.Code)
	}
	authed = true

	recGet := httptest.NewRecorder()
	mux.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/agy/role/append", nil))
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("append GET expected 405, got %d", recGet.Code)
	}

	// 2. Patch / Append when no role is set returns 409 role_not_set.
	recPatchUnset := httptest.NewRecorder()
	mux.ServeHTTP(recPatchUnset, httptest.NewRequest(http.MethodPost, "/api/agy/role",
		strings.NewReader(`{"conversation_id":"`+convID+`","patch":true,"extra_constraints":"规则1"}`)))
	if recPatchUnset.Code != http.StatusConflict {
		t.Fatalf("patch unset role expected 409, got %d: %s", recPatchUnset.Code, recPatchUnset.Body.String())
	}
	var unsetResp map[string]any
	if err := json.Unmarshal(recPatchUnset.Body.Bytes(), &unsetResp); err != nil || unsetResp["code"] != roleErrCodeNotSet {
		t.Fatalf("unexpected 409 body: %s", recPatchUnset.Body.String())
	}

	recAppendUnset := httptest.NewRecorder()
	mux.ServeHTTP(recAppendUnset, httptest.NewRequest(http.MethodPost, "/api/agy/role/append",
		strings.NewReader(`{"conversation_id":"`+convID+`","text":"规则1"}`)))
	if recAppendUnset.Code != http.StatusConflict {
		t.Fatalf("append unset role expected 409, got %d: %s", recAppendUnset.Code, recAppendUnset.Body.String())
	}

	// 3. Set preset coordinator -> HasCustomPrompt=false; override prompt -> HasCustomPrompt=true & WS sig changes;
	// patch prompt="" restores preset default -> HasCustomPrompt=false.
	recSet := httptest.NewRecorder()
	mux.ServeHTTP(recSet, httptest.NewRequest(http.MethodPost, "/api/agy/role",
		strings.NewReader(`{"conversation_id":"`+convID+`","role_id":"coordinator","badge":"大总管","color":"indigo","enforcement":"guard_write","extra_constraints":"红线A"}`)))
	if recSet.Code != http.StatusOK {
		t.Fatalf("initial set failed: %d %s", recSet.Code, recSet.Body.String())
	}
	sum0 := mgr.roles.GetSummary(convID, 0)
	if sum0 == nil || sum0.HasCustomPrompt {
		t.Fatalf("default preset must have HasCustomPrompt=false, got %+v", sum0)
	}
	sig0 := roleSummarySig(sum0)

	// Patch ONLY prompt -> preserves badge/color/enforcement/extra_constraints and flips HasCustomPrompt=true.
	recPatchPrompt := httptest.NewRecorder()
	mux.ServeHTTP(recPatchPrompt, httptest.NewRequest(http.MethodPost, "/api/agy/role",
		strings.NewReader(`{"conversation_id":"`+convID+`","patch":true,"prompt":"自定义话事人核心职责"}`)))
	if recPatchPrompt.Code != http.StatusOK {
		t.Fatalf("patch prompt failed: %d %s", recPatchPrompt.Code, recPatchPrompt.Body.String())
	}
	role1, ok := mgr.roles.Get(convID, 0)
	sum1 := mgr.roles.GetSummary(convID, 0)
	if !ok || role1.Badge != "大总管" || role1.Color != "indigo" || role1.Enforcement != roleEnforcementGuard ||
		role1.ExtraConstraints != "红线A" || role1.Prompt != "自定义话事人核心职责" || !sum1.HasCustomPrompt {
		t.Fatalf("patch prompt clobbered fields or missed HasCustomPrompt: role=%+v sum=%+v", role1, sum1)
	}
	if roleSummarySig(sum1) == sig0 {
		t.Fatalf("roleSummarySig must change when HasCustomPrompt changes")
	}

	// Patch prompt="" restores default preset prompt and clears HasCustomPrompt.
	recRestore := httptest.NewRecorder()
	mux.ServeHTTP(recRestore, httptest.NewRequest(http.MethodPost, "/api/agy/role",
		strings.NewReader(`{"conversation_id":"`+convID+`","patch":true,"prompt":""}`)))
	if recRestore.Code != http.StatusOK {
		t.Fatalf("patch restore default prompt failed: %d %s", recRestore.Code, recRestore.Body.String())
	}
	role2, _ := mgr.roles.Get(convID, 0)
	sum2 := mgr.roles.GetSummary(convID, 0)
	if sum2.HasCustomPrompt || !strings.Contains(role2.Prompt, "话事人") || role2.Badge != "大总管" || role2.ExtraConstraints != "红线A" {
		t.Fatalf("restore default prompt failed: role=%+v sum=%+v", role2, sum2)
	}

	// 4. POST /api/agy/role/append normal + dedupe idempotent + dedupe=false + field=prompt + limit_exceeded.
	recApp1 := httptest.NewRecorder()
	mux.ServeHTTP(recApp1, httptest.NewRequest(http.MethodPost, "/api/agy/role/append",
		strings.NewReader(`{"conversation_id":"`+convID+`","text":"红线B"}`)))
	if recApp1.Code != http.StatusOK || recApp1.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("append 1 failed: code=%d cc=%q body=%s", recApp1.Code, recApp1.Header().Get("Cache-Control"), recApp1.Body.String())
	}
	var app1 roleAppendHTTPResponse
	if err := json.Unmarshal(recApp1.Body.Bytes(), &app1); err != nil || !app1.OK || app1.Deduped || app1.Field != "extra" || app1.MaxRunes != maxRoleExtraRunes {
		t.Fatalf("unexpected append 1 resp: %s", recApp1.Body.String())
	}
	if app1.Role == nil || app1.Role.ExtraConstraints != "红线A\n红线B" {
		t.Fatalf("unexpected extra_constraints after append 1: %+v", app1.Role)
	}
	revAfterApp1 := app1.Role.Rev

	// Duplicate append with default dedupe=true is idempotent (200, deduped=true, same rev).
	recAppDup := httptest.NewRecorder()
	mux.ServeHTTP(recAppDup, httptest.NewRequest(http.MethodPost, "/api/agy/role/append",
		strings.NewReader(`{"conversation_id":"`+convID+`","text":"红线B"}`)))
	if recAppDup.Code != http.StatusOK {
		t.Fatalf("append dedupe failed: %d %s", recAppDup.Code, recAppDup.Body.String())
	}
	var appDup roleAppendHTTPResponse
	if err := json.Unmarshal(recAppDup.Body.Bytes(), &appDup); err != nil || !appDup.Deduped || appDup.Role.Rev != revAfterApp1 {
		t.Fatalf("expected deduped=true without rev bump, got %s", recAppDup.Body.String())
	}

	// Overflow on append returns structured 400 role_limit_exceeded with current_content.
	recAppOver := httptest.NewRecorder()
	mux.ServeHTTP(recAppOver, httptest.NewRequest(http.MethodPost, "/api/agy/role/append",
		strings.NewReader(`{"conversation_id":"`+convID+`","text":"`+strings.Repeat("超", 796)+`"}`)))
	if recAppOver.Code != http.StatusBadRequest {
		t.Fatalf("append overflow expected 400, got %d: %s", recAppOver.Code, recAppOver.Body.String())
	}
	var overResp roleLimitError
	if err := json.Unmarshal(recAppOver.Body.Bytes(), &overResp); err != nil || overResp.Code != roleErrCodeLimitExceeded ||
		overResp.Field != "extra" || overResp.MaxRunes != 800 || overResp.CurrentContent != "红线A\n红线B" ||
		overResp.OverflowRunes <= 0 || !strings.Contains(overResp.Guidance, "iflyterm role set --extra") {
		t.Fatalf("unexpected structured role_limit_exceeded body: %s", recAppOver.Body.String())
	}

	// Overflow on POST /api/agy/role patch also returns structured 400 role_limit_exceeded with current_content.
	recSetOver := httptest.NewRecorder()
	mux.ServeHTTP(recSetOver, httptest.NewRequest(http.MethodPost, "/api/agy/role",
		strings.NewReader(`{"conversation_id":"`+convID+`","patch":true,"extra_constraints":"`+strings.Repeat("限", 805)+`"}`)))
	if recSetOver.Code != http.StatusBadRequest {
		t.Fatalf("patch overflow expected 400, got %d: %s", recSetOver.Code, recSetOver.Body.String())
	}
	var setOver roleLimitError
	if err := json.Unmarshal(recSetOver.Body.Bytes(), &setOver); err != nil || setOver.Code != roleErrCodeLimitExceeded ||
		setOver.CurrentContent != "红线A\n红线B" || setOver.OverflowRunes != 5 {
		t.Fatalf("unexpected patch role_limit_exceeded body: %s", recSetOver.Body.String())
	}

	// Append to field="prompt" appends onto effective preset prompt and marks HasCustomPrompt=true.
	recAppPrompt := httptest.NewRecorder()
	mux.ServeHTTP(recAppPrompt, httptest.NewRequest(http.MethodPost, "/api/agy/role/append",
		strings.NewReader(`{"conversation_id":"`+convID+`","field":"prompt","text":"补充职责：优先派发独立评审官"}`)))
	if recAppPrompt.Code != http.StatusOK {
		t.Fatalf("append prompt failed: %d %s", recAppPrompt.Code, recAppPrompt.Body.String())
	}
	var appPrompt roleAppendHTTPResponse
	if err := json.Unmarshal(recAppPrompt.Body.Bytes(), &appPrompt); err != nil || appPrompt.Field != "prompt" ||
		appPrompt.MaxRunes != maxRolePromptRunes || appPrompt.Summary == nil || !appPrompt.Summary.HasCustomPrompt ||
		!strings.Contains(appPrompt.Role.Prompt, "补充职责：优先派发独立评审官") {
		t.Fatalf("unexpected append prompt resp: %s", recAppPrompt.Body.String())
	}
}

func TestRoleCLIAppendGetPatchStdinAncestorAndGuardWriteShellAllow(t *testing.T) {
	const selfConv = "9999aaaa-1111-4111-8111-111111111111"
	const selfPID uint32 = 91001
	stateDir := t.TempDir()
	store := newAgyRoleStore(filepath.Join(stateDir, "agy-roles.json"))

	// Clear IFLYTERM_WT_PID and ANTIGRAVITY_CONVERSATION_ID to verify ancestor process tree fallback.
	t.Setenv("IFLYTERM_WT_PID", "")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
	origPIDFn := roleCLIProcessPIDFn
	origFindAnc := roleCLIFindAncestorWT
	defer func() {
		roleCLIProcessPIDFn = origPIDFn
		roleCLIFindAncestorWT = origFindAnc
	}()
	roleCLIProcessPIDFn = func() uint32 { return 91999 }
	roleCLIFindAncestorWT = func(pid uint32) (uint32, uint32) {
		if pid == 91999 {
			return selfPID, 91500
		}
		return 0, 0
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/agy/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tabs": []AgyTabSummary{
					{
						WTPID:          selfPID,
						HasAgy:         true,
						ConversationID: selfConv,
						RunState:       "running",
						Title:          "Self Tab",
						Role:           store.GetSummary(selfConv, selfPID),
					},
				},
			})
		case "/api/agy/role":
			handleAgyRoleHTTP(w, r, nil, nil, store, nil)
		case "/api/agy/role/append":
			handleAgyRoleAppendHTTP(w, r, nil, nil, store, nil)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Set coordinator without --target (resolved via ancestor wt_pid).
	var out, errBuf bytes.Buffer
	if code := runRoleCLIAgainstURLWithStdin("set", []string{"coordinator", "--badge", "话事人", "--guard"}, srv.URL, "tok", nil, &out, &errBuf); code != 0 {
		t.Fatalf("role set via ancestor failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// 2. Append constraint without --target.
	out.Reset()
	errBuf.Reset()
	if code := runRoleCLIAgainstURLWithStdin("append", []string{"严禁直接改业务代码"}, srv.URL, "tok", nil, &out, &errBuf); code != 0 {
		t.Fatalf("role append failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "ok wt_pid=91001 field=extra runes=9/800 remaining=791") {
		t.Fatalf("unexpected role append output: %q", out.String())
	}

	// 3. Duplicate append prints deduped=true.
	out.Reset()
	errBuf.Reset()
	if code := runRoleCLIAgainstURLWithStdin("append", []string{"严禁直接改业务代码"}, srv.URL, "tok", nil, &out, &errBuf); code != 0 {
		t.Fatalf("role append dedupe failed: code=%d err=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "deduped=true") {
		t.Fatalf("expected deduped=true in output, got %q", out.String())
	}

	// 4. Overflow append returns exit 1 and prints structured guidance + current_content to stderr.
	out.Reset()
	errBuf.Reset()
	if code := runRoleCLIAgainstURLWithStdin("append", []string{strings.Repeat("超", 795)}, srv.URL, "tok", nil, &out, &errBuf); code != 1 {
		t.Fatalf("overflow append expected exit 1, got %d (out=%q err=%q)", code, out.String(), errBuf.String())
	}
	errStr := errBuf.String()
	if !strings.Contains(errStr, "[role_limit_exceeded] 追加失败：field=extra 超出上限") ||
		!strings.Contains(errStr, "操作指引：") ||
		!strings.Contains(errStr, "--- current_content (9/800) ---") ||
		!strings.Contains(errStr, "严禁直接改业务代码") ||
		!strings.Contains(errStr, "--- end ---") {
		t.Fatalf("unexpected overflow stderr format: %q", errStr)
	}

	// 4b. Overflow append with --json exits 1 and echoes raw JSON to stdout.
	out.Reset()
	errBuf.Reset()
	if code := runRoleCLIAgainstURLWithStdin("append", []string{"--json", strings.Repeat("超", 795)}, srv.URL, "tok", nil, &out, &errBuf); code != 1 {
		t.Fatalf("overflow append --json expected exit 1, got %d", code)
	}
	var jsonErr map[string]any
	if err := json.Unmarshal(out.Bytes(), &jsonErr); err != nil || jsonErr["code"] != roleErrCodeLimitExceeded || jsonErr["current_content"] != "严禁直接改业务代码" {
		t.Fatalf("overflow append --json expected raw server JSON on stdout, got %q", out.String())
	}

	// 5. Partial `iflyterm role set --extra -` via stdin updates only extra without wiping badge/guard_write.
	out.Reset()
	errBuf.Reset()
	if code := runRoleCLIAgainstURLWithStdin("set", []string{"--extra", "-"}, srv.URL, "tok", strings.NewReader("精简合并后约束1\n精简合并后约束2"), &out, &errBuf); code != 0 {
		t.Fatalf("partial role set --extra - failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "role=话事人(coordinator) enforcement=guard_write") {
		t.Fatalf("partial set clobbered badge or guard_write: %q", out.String())
	}

	// 6. `iflyterm role get` (alias of show) prints prompt (n/1200) and extra (n/800).
	out.Reset()
	errBuf.Reset()
	if code := runRoleCLIAgainstURLWithStdin("get", nil, srv.URL, "tok", nil, &out, &errBuf); code != 0 {
		t.Fatalf("role get failed: code=%d err=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "prompt (") || !strings.Contains(out.String(), "/1200):") ||
		!strings.Contains(out.String(), "extra (17/800)") || !strings.Contains(out.String(), "精简合并后约束1") {
		t.Fatalf("unexpected role get output: %q", out.String())
	}

	// 7. Full hook prompt & send-compat prefix include concise self-management guidance.
	curRole, _ := store.Get(selfConv, 0)
	if !strings.Contains(buildRoleFullPrompt(curRole), "iflyterm role append") ||
		!strings.Contains(buildRoleFullPrompt(curRole), "role_limit_exceeded") {
		t.Fatalf("buildRoleFullPrompt missing self-management guidance")
	}
	if !strings.Contains(formatSendCompatRolePrefix(curRole), "iflyterm role append") ||
		!strings.Contains(formatSendCompatRolePrefix(curRole), "role_limit_exceeded") {
		t.Fatalf("formatSendCompatRolePrefix missing self-management guidance")
	}

	// 8. Regression: under guard_write, run_command / Bash invoking `iflyterm role append` MUST be strictly allowed (0-byte stdout).
	origHookAnc := resolveHookAncestorsFn
	origHookNonInter := isHookAgentNonInteractiveFn
	defer func() {
		resolveHookAncestorsFn = origHookAnc
		isHookAgentNonInteractiveFn = origHookNonInter
	}()
	resolveHookAncestorsFn = func(uint32) (uint32, uint32) { return 0, 0 }
	isHookAgentNonInteractiveFn = func(string, uint32) bool { return false }

	var agyCmdBuf bytes.Buffer
	if maybeEnforceHookWriteGuardForDir(&agyCmdBuf, "agy", "PreToolUse", stateDir, selfPID, selfConv, hookStdinInfo{
		ParsedJSON: true,
		ToolName:   "run_command",
	}) || agyCmdBuf.Len() != 0 {
		t.Fatalf("run_command invoking iflyterm role append must be allowed under guard_write, got %q", agyCmdBuf.String())
	}
	var claudeBashBuf bytes.Buffer
	if maybeEnforceHookWriteGuardForDir(&claudeBashBuf, "claude", "PreToolUse", stateDir, selfPID, selfConv, hookStdinInfo{
		ParsedJSON: true,
		ToolName:   "Bash",
	}) || claudeBashBuf.Len() != 0 {
		t.Fatalf("Bash invoking iflyterm role append must be allowed under guard_write, got %q", claudeBashBuf.String())
	}

	// 9. P2 edge cases:
	// 9a. `role set --extra` missing value MUST error (never hang waiting for stdin);
	//     `--stdin --extra --json` and `--stdin --extra --target 1234` MUST NOT swallow subsequent flags;
	//     `--prompt - --extra -` simultaneous stdin MUST error.
	if _, err := parseRoleSetArgs([]string{"--extra"}); err == nil {
		t.Fatalf("expected error for bare --extra without value or --stdin")
	}
	if _, err := parseRoleSetArgs([]string{"--prompt"}); err == nil {
		t.Fatalf("expected error for bare --prompt without value or --stdin")
	}
	optsStdinOrder, err := parseRoleSetArgs([]string{"--stdin", "--extra", "--json", "--target", "1234"})
	if err != nil || !optsStdinOrder.UseStdin || optsStdinOrder.StdinField != "extra" || !optsStdinOrder.AsJSON || optsStdinOrder.Target != "1234" {
		t.Fatalf("unexpected parse for --stdin --extra --json --target 1234: opts=%+v err=%v", optsStdinOrder, err)
	}
	if _, err := parseRoleSetArgs([]string{"--prompt", "-", "--extra", "-"}); err == nil {
		t.Fatalf("expected error when both --prompt - and --extra - request stdin")
	}

	// 9b. `role append "- 严禁直接修改业务代码"` Markdown bullet MUST NOT be rejected as unknown flag,
	//     and bare `-` is equivalent to `--stdin`.
	appBullet, err := parseRoleAppendArgs([]string{"- 严禁直接修改业务代码"})
	if err != nil || appBullet.UseStdin || appBullet.Text != "- 严禁直接修改业务代码" {
		t.Fatalf("expected Markdown bullet accepted by role append, opts=%+v err=%v", appBullet, err)
	}
	appDash, err := parseRoleAppendArgs([]string{"-"})
	if err != nil || !appDash.UseStdin {
		t.Fatalf("expected bare '-' equivalent to --stdin, opts=%+v err=%v", appDash, err)
	}

	// 9c. Patch switching role_id updates untouched old-preset default name/badge/color to new preset defaults
	//     while preserving user-customized fields and extra_constraints.
	const switchConv = "cdcd1111-1111-4111-8111-111111111111"
	if _, err := store.Set(switchConv, 0, SessionRoleInput{
		RoleID:           "coordinator",
		Color:            "indigo", // customized (coordinator default is amber)
		ExtraConstraints: "保留红线",
	}); err != nil {
		t.Fatal(err)
	}
	targetRole := "reviewer"
	switched, err := store.Patch(switchConv, 0, SessionRolePatch{RoleID: &targetRole})
	if err != nil {
		t.Fatalf("Patch role_id switch failed: %v", err)
	}
	if switched.RoleID != "reviewer" || switched.Name != "独立评审官" || switched.Badge != "评审官" ||
		switched.Color != "indigo" || switched.ExtraConstraints != "保留红线" {
		t.Fatalf("unexpected switched role metadata: %+v", switched)
	}
}

func TestAgyRoleMorandi12ColorsValidationPersistenceAndHTTP(t *testing.T) {
	wantColors := []string{
		"coral", "amber", "sage", "emerald", "teal", "sky",
		"indigo", "violet", "plum", "rose", "stone", "slate",
	}

	// 1. Whitelist and set must match the exact 12 Morandi color keys (including legacy 5 keys).
	if len(roleColorWhitelist) != len(wantColors) || len(roleColorSet) != len(wantColors) {
		t.Fatalf("color whitelist/set size mismatch: whitelist=%d set=%d want=%d",
			len(roleColorWhitelist), len(roleColorSet), len(wantColors))
	}
	for i, c := range wantColors {
		if roleColorWhitelist[i] != c || !roleColorSet[c] {
			t.Fatalf("color[%d] mismatch: whitelist=%q inSet=%v want=%q", i, roleColorWhitelist[i], roleColorSet[c], c)
		}
	}

	// 2. Built-in presets keep their backward-compatible default colors when color is omitted.
	presetDefaults := map[string]string{
		"coordinator": "amber",
		"architect":   "indigo",
		"reviewer":    "emerald",
		"engineer":    "sky",
		"custom":      "slate",
	}
	for roleID, wantDefault := range presetDefaults {
		in := SessionRoleInput{RoleID: roleID}
		if roleID == "custom" {
			in.Prompt = "自定义提示词"
		}
		built, err := validateAndBuildSessionRole(in)
		if err != nil {
			t.Fatalf("default color for preset %q failed: %v", roleID, err)
		}
		if built.Color != wantDefault {
			t.Fatalf("preset %q default color mismatch: got=%q want=%q", roleID, built.Color, wantDefault)
		}
	}

	// 3. Store Set/Get/GetSummary + disk reload cover all 12 colors including whitespace/case normalization.
	dir := t.TempDir()
	storePath := filepath.Join(dir, "morandi-roles.json")
	store := newAgyRoleStore(storePath)

	for i, c := range wantColors {
		cid := fmt.Sprintf("12c0%04d-1111-4111-8111-111111111111", i+1)
		rawColor := c
		if i%2 == 0 {
			rawColor = "  " + strings.ToUpper(c) + "\t"
		}
		saved, err := store.Set(cid, 0, SessionRoleInput{
			RoleID: "coordinator",
			Color:  rawColor,
		})
		if err != nil {
			t.Fatalf("store.Set color %q (raw=%q) failed: %v", c, rawColor, err)
		}
		if saved.Color != c {
			t.Fatalf("store.Set normalized color mismatch: got=%q want=%q", saved.Color, c)
		}
		got, ok := store.Get(cid, 0)
		if !ok || got.Color != c {
			t.Fatalf("store.Get color %q mismatch: ok=%v got=%+v", c, ok, got)
		}
		sum := store.GetSummary(cid, 0)
		if sum == nil || sum.Color != c {
			t.Fatalf("store.GetSummary color %q mismatch: sum=%+v", c, sum)
		}
	}

	reloaded := newAgyRoleStore(storePath)
	for i, c := range wantColors {
		cid := fmt.Sprintf("12c0%04d-1111-4111-8111-111111111111", i+1)
		got, ok := reloaded.Get(cid, 0)
		if !ok || got.Color != c {
			t.Fatalf("reloaded color %q mismatch: ok=%v got=%+v", c, ok, got)
		}
	}

	// 4. Disk load normalizes mixed-case valid colors and falls back to preset color on invalid colors.
	diskPath := filepath.Join(dir, "disk-norm-roles.json")
	diskPayload := agyRolesDisk{
		NextRev: 2,
		Roles: map[string]SessionRole{
			"conv:22220001-1111-4111-8111-111111111111": {
				RoleID:      "architect",
				Name:        "架构师",
				Badge:       "架构师",
				Color:       "  PlUm ",
				Enforcement: roleEnforcementPrompt,
				Rev:         1,
				UpdatedAt:   time.Now().UnixMilli(),
			},
			"conv:22220002-1111-4111-8111-111111111111": {
				RoleID:      "reviewer",
				Name:        "独立评审官",
				Badge:       "评审官",
				Color:       "invalid_neon",
				Enforcement: roleEnforcementPrompt,
				Rev:         2,
				UpdatedAt:   time.Now().UnixMilli(),
			},
		},
	}
	rawDisk, err := json.Marshal(diskPayload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(diskPath, rawDisk, 0600); err != nil {
		t.Fatal(err)
	}
	normStore := newAgyRoleStore(diskPath)
	if r, ok := normStore.Get("22220001-1111-4111-8111-111111111111", 0); !ok || r.Color != "plum" {
		t.Fatalf("expected disk color '  PlUm ' normalized to 'plum', got ok=%v role=%+v", ok, r)
	}
	if r, ok := normStore.Get("22220002-1111-4111-8111-111111111111", 0); !ok || r.Color != "emerald" {
		t.Fatalf("expected invalid disk color fallback to reviewer default 'emerald', got ok=%v role=%+v", ok, r)
	}

	// 5. HTTP POST/GET /api/agy/role + Patch + CLI list --json for all 12 colors, and reject invalid color names.
	t.Setenv("IFLYTERM_STATE_DIR", t.TempDir())
	mux := http.NewServeMux()
	registerAgyChatRoutes(t.Context(), mux, nil, func(uint32) string { return "" })

	const httpConv = "33330001-1111-4111-8111-111111111111"
	for i, c := range wantColors {
		body := fmt.Sprintf(`{"conversation_id":%q,"role_id":"coordinator","color":%q}`, httpConv, c)
		if i > 0 {
			body = fmt.Sprintf(`{"conversation_id":%q,"patch":true,"color":%q}`, httpConv, " "+strings.ToUpper(c)+" ")
		}
		recPost := httptest.NewRecorder()
		mux.ServeHTTP(recPost, httptest.NewRequest(http.MethodPost, "/api/agy/role", strings.NewReader(body)))
		if recPost.Code != http.StatusOK {
			t.Fatalf("POST /api/agy/role color=%q failed: code=%d body=%s", c, recPost.Code, recPost.Body.String())
		}

		recGet := httptest.NewRecorder()
		mux.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/agy/role?conversation_id="+httpConv, nil))
		if recGet.Code != http.StatusOK {
			t.Fatalf("GET /api/agy/role color=%q failed: code=%d body=%s", c, recGet.Code, recGet.Body.String())
		}
		var getResp struct {
			OK      bool                `json:"ok"`
			Role    *SessionRole        `json:"role"`
			Summary *SessionRoleSummary `json:"summary"`
		}
		if err := json.Unmarshal(recGet.Body.Bytes(), &getResp); err != nil || !getResp.OK ||
			getResp.Role == nil || getResp.Role.Color != c || getResp.Summary == nil || getResp.Summary.Color != c {
			t.Fatalf("GET /api/agy/role color=%q mismatch: body=%s", c, recGet.Body.String())
		}
	}

	invalidColors := []string{"neon", "red", "blue", "gray", "#c47d6e", "coral2", "cyan", "pink"}
	for _, bad := range invalidColors {
		if _, err := validateAndBuildSessionRole(SessionRoleInput{RoleID: "coordinator", Color: bad}); err == nil {
			t.Fatalf("validateAndBuildSessionRole expected error for invalid color %q", bad)
		} else if !strings.Contains(err.Error(), "coral") || !strings.Contains(err.Error(), "stone") {
			t.Fatalf("expected invalid color error to list updated 12 colors, got %q", err.Error())
		}

		badCopy := bad
		if _, err := store.Patch("12c00001-1111-4111-8111-111111111111", 0, SessionRolePatch{Color: &badCopy}); err == nil {
			t.Fatalf("store.Patch expected error for invalid color %q", bad)
		}

		recBad := httptest.NewRecorder()
		mux.ServeHTTP(recBad, httptest.NewRequest(http.MethodPost, "/api/agy/role",
			strings.NewReader(fmt.Sprintf(`{"conversation_id":%q,"role_id":"coordinator","color":%q}`, httpConv, bad))))
		if recBad.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/agy/role invalid color %q expected 400, got %d body=%s", bad, recBad.Code, recBad.Body.String())
		}
	}

	var listJSONOut, listErr bytes.Buffer
	if code := runRoleCLIWithIO([]string{"list", "--json"}, &listJSONOut, &listErr); code != 0 {
		t.Fatalf("role list --json failed: code=%d stderr=%s", code, listErr.String())
	}
	var cliList struct {
		Colors []string `json:"colors"`
	}
	if err := json.Unmarshal(listJSONOut.Bytes(), &cliList); err != nil {
		t.Fatalf("unmarshal role list --json failed: %v", err)
	}
	if strings.Join(cliList.Colors, ",") != strings.Join(wantColors, ",") {
		t.Fatalf("role list --json colors mismatch: got=%v want=%v", cliList.Colors, wantColors)
	}
}
