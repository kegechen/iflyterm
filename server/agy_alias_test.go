package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSessionAliasValidation(t *testing.T) {
	validCases := []struct {
		in        string
		wantAlias string
		wantNorm  string
	}{
		{"安卓端", "安卓端", "安卓端"},
		{"@安卓端", "安卓端", "安卓端"},
		{"#安卓端", "安卓端", "安卓端"},
		{"@@##Web_UI-1", "Web_UI-1", "web_ui-1"},
		{"  后端-v2  ", "后端-v2", "后端-v2"},
		{"十六个字符刚好达到长度上限测试一", "十六个字符刚好达到长度上限测试一", "十六个字符刚好达到长度上限测试一"},
		{"abcde", "abcde", "abcde"},   // 5 hex chars allowed
		{"ab1", "ab1", "ab1"},         // 3 hex chars allowed
		{"3e1g", "3e1g", "3e1g"},      // 4 chars with non-hex 'g' allowed
		{"a1234", "a1234", "a1234"},   // mixed letter+digits allowed
	}
	for _, tc := range validCases {
		got, norm, err := normalizeAndValidateSessionAlias(tc.in)
		if err != nil {
			t.Fatalf("normalizeAndValidateSessionAlias(%q) unexpected err: %v", tc.in, err)
		}
		if got != tc.wantAlias || norm != tc.wantNorm {
			t.Fatalf("normalizeAndValidateSessionAlias(%q) = (%q, %q), want (%q, %q)", tc.in, got, norm, tc.wantAlias, tc.wantNorm)
		}
	}

	invalidCases := []string{
		"",
		"   ",
		"@",
		"###",
		"十七个字符超过了十六字符长度上限呀",
		"19948",      // pure digits (PID collision)
		"0",          // pure digit
		"3e11",       // 4-char hex (short code collision)
		"AbCd",       // 4-char hex uppercase
		"000f",       // 4-char hex
		"all",        // reserved
		"SELF",       // reserved case-insensitive
		"here",       // reserved
		"everyone",   // reserved
		"list",       // reserved
		"set",        // reserved
		"show",       // reserved
		"get",        // reserved
		"clear",      // reserved
		"hello world",
		"foo/bar",
		`foo\bar`,
		"foo:bar",
		"foo.bar",
		"foo@bar",
		"foo#bar",
		"foo(bar)",
		`foo"bar`,
		"foo\nbar",
		"foo\x1bbar",
		"-help",
		"--force",
		"-",
		"_",
		"___",
		"---",
		"_-_",
	}
	for _, in := range invalidCases {
		if got, _, err := normalizeAndValidateSessionAlias(in); err == nil {
			t.Fatalf("normalizeAndValidateSessionAlias(%q) expected error, got %q", in, got)
		}
	}
}

func TestSessionAliasStoreConflictForceAndHistoricalTakeover(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agy-aliases.json")
	store := newAgyAliasStore(path)

	cid1 := "70011111-1111-4111-8111-111111111111"
	cid2 := "80022222-2222-4222-8222-222222222222"
	cid3 := "90033333-3333-4333-8333-333333333333"

	active := []aliasActiveOwner{
		{ConvID: cid1, WTPID: 1001, Title: "Android Client"},
		{ConvID: cid2, WTPID: 1002, Title: "Web UI"},
	}

	// 1. Set alias on cid1.
	rec, tf, err := store.Set(cid1, 1001, "@安卓端", false, active)
	if err != nil || rec.Alias != "安卓端" || tf != "" {
		t.Fatalf("Set cid1 failed: rec=%+v tf=%q err=%v", rec, tf, err)
	}
	if _, serr := os.Stat(path); serr != nil {
		t.Fatalf("expected persisted file at %s: %v", path, serr)
	}
	if runtime.GOOS != "windows" {
		if fi, serr := os.Stat(path); serr == nil && fi.Mode().Perm() != 0600 {
			t.Fatalf("expected 0600 perm, got %o", fi.Mode().Perm())
		}
	}

	// 2. Same session updating case is allowed in-place without conflict.
	rec, tf, err = store.Set(cid1, 1001, "AndroidApp", false, active)
	if err != nil || rec.Alias != "AndroidApp" || tf != "" {
		t.Fatalf("Set cid1 rename failed: %+v %q %v", rec, tf, err)
	}
	rec, tf, err = store.Set(cid1, 1001, "androidapp", false, active)
	if err != nil || rec.Alias != "androidapp" || tf != "" {
		t.Fatalf("Set cid1 case update failed: %+v %q %v", rec, tf, err)
	}

	// 3. Another active session requesting the same alias without force -> 409 conflict error.
	_, _, err = store.Set(cid2, 1002, "ANDROIDAPP", false, active)
	var ce *aliasConflictError
	if err == nil || !errorAs(err, &ce) {
		t.Fatalf("expected aliasConflictError, got %v", err)
	}
	if !ce.OwnerActive || ce.OwnerConvID != cid1 || ce.OwnerShortID != "#7001" || ce.OwnerPID != 1001 || ce.OwnerTitle != "Android Client" {
		t.Fatalf("unexpected conflict details: %+v", ce)
	}

	// 4. With force_transfer=true -> atomically transfers from cid1 to cid2.
	rec, tf, err = store.Set(cid2, 1002, "AndroidApp", true, active)
	if err != nil || rec.Alias != "AndroidApp" || tf != "#7001" {
		t.Fatalf("force transfer failed: rec=%+v tf=%q err=%v", rec, tf, err)
	}
	if got := store.Get(cid1, 1001); got != "" {
		t.Fatalf("expected cid1 alias cleared after transfer, got %q", got)
	}
	if got := store.Get(cid2, 1002); got != "AndroidApp" {
		t.Fatalf("expected cid2 alias AndroidApp, got %q", got)
	}

	// 5. Historical (inactive) session takeover succeeds silently without force_transfer.
	// Only cid3 is active now; cid2 is historical.
	activeOnly3 := []aliasActiveOwner{
		{ConvID: cid3, WTPID: 1003, Title: "New Session"},
	}
	rec, tf, err = store.Set(cid3, 1003, "androidapp", false, activeOnly3)
	if err != nil || rec.Alias != "androidapp" || tf != "#8002" {
		t.Fatalf("historical takeover failed: rec=%+v tf=%q err=%v", rec, tf, err)
	}
	if got := store.Get(cid2, 0); got != "" {
		t.Fatalf("expected historical cid2 alias unbound, got %q", got)
	}

	// 6. Reload from disk preserves unique alias state.
	reloaded := newAgyAliasStore(path)
	if got := reloaded.Get(cid3, 1003); got != "androidapp" {
		t.Fatalf("expected reloaded alias androidapp, got %q", got)
	}
}

func TestSessionAliasStoreLRUEviction(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agy-aliases.json")
	store := newAgyAliasStore(path)

	for i := 0; i < maxAliasSessions+15; i++ {
		cid := fmt.Sprintf("a%07d-1111-4111-8111-111111111111", i)
		al := fmt.Sprintf("srv_%03d", i)
		store.mu.Lock()
		store.putLocked(queueSessionKey(cid, 0), SessionAliasRecord{
			Alias:     al,
			NormAlias: al,
			UpdatedAt: int64(1000 + i),
		})
		store.mu.Unlock()
	}
	store.mu.Lock()
	store.persistLocked()
	count := len(store.byKey)
	normCount := len(store.keyByNorm)
	store.mu.Unlock()

	if count != maxAliasSessions || normCount != maxAliasSessions {
		t.Fatalf("expected LRU cap %d, got byKey=%d keyByNorm=%d", maxAliasSessions, count, normCount)
	}
	oldestCID := fmt.Sprintf("a%07d-1111-4111-8111-111111111111", 0)
	if got := store.Get(oldestCID, 0); got != "" {
		t.Fatalf("expected oldest entry evicted, got %q", got)
	}
	newestCID := fmt.Sprintf("a%07d-1111-4111-8111-111111111111", maxAliasSessions+14)
	if got := store.Get(newestCID, 0); got == "" {
		t.Fatalf("expected newest entry preserved")
	}
}

func TestSessionAliasLifecycleMoveOnClearAndMigrate(t *testing.T) {
	store := newAgyAliasStore(filepath.Join(t.TempDir(), "agy-aliases.json"))

	// 1. Blank tab sets alias on pid:2001.
	if _, _, err := store.Set("", 2001, "安卓端", false, nil); err != nil {
		t.Fatalf("Set blank tab failed: %v", err)
	}
	// 2. First conversation binds -> MigratePIDToConv moves alias from pid:2001 to conv:cid1.
	cid1 := "1111aaaa-1111-4111-8111-111111111111"
	store.MigratePIDToConv(cid1, 2001)
	if got := store.Get(cid1, 2001); got != "安卓端" {
		t.Fatalf("expected migrated alias 安卓端, got %q", got)
	}

	// 3. /clear -> MoveOnClear moves alias off cid1 back onto pid:2001 (move, not copy).
	store.MoveOnClear(cid1, 2001)
	if got := store.Get(cid1, 0); got != "" {
		t.Fatalf("expected old cid1 unbound after MoveOnClear, got %q", got)
	}
	if got := store.Get("", 2001); got != "安卓端" {
		t.Fatalf("expected pid:2001 holding alias after MoveOnClear, got %q", got)
	}

	// 4. Post-/clear new conversation cid2 inherits alias cleanly via MigratePIDToConv.
	cid2 := "2222bbbb-2222-4222-8222-222222222222"
	store.MigratePIDToConv(cid2, 2001)
	if got := store.Get(cid2, 2001); got != "安卓端" {
		t.Fatalf("expected cid2 alias 安卓端, got %q", got)
	}

	// 5. Local terminal /clear triggering SessionStart direct conv switch -> MoveToConvIfUnset moves alias.
	cid3 := "3333cccc-3333-4333-8333-333333333333"
	store.MoveToConvIfUnset(cid2, cid3, 2001)
	if got := store.Get(cid2, 0); got != "" {
		t.Fatalf("expected cid2 unbound after MoveToConvIfUnset, got %q", got)
	}
	if got := store.Get(cid3, 2001); got != "安卓端" {
		t.Fatalf("expected cid3 alias 安卓端, got %q", got)
	}

	// 6. Resuming a historical session cid4 that already has its own alias must NOT overwrite cid4.
	cid4 := "4444dddd-4444-4444-8444-444444444444"
	if _, _, err := store.Set(cid4, 0, "旧架构", false, nil); err != nil {
		t.Fatalf("Set cid4 failed: %v", err)
	}
	store.MoveToConvIfUnset(cid3, cid4, 2001)
	if got := store.Get(cid4, 0); got != "旧架构" {
		t.Fatalf("expected resumed cid4 keep 旧架构, got %q", got)
	}
	if got := store.Get(cid3, 0); got != "安卓端" {
		t.Fatalf("expected cid3 still keep 安卓端 when target already set, got %q", got)
	}
}

func TestSessionAliasHTTPHandler(t *testing.T) {
	store := newAgyAliasStore(filepath.Join(t.TempDir(), "agy-aliases.json"))
	mgr := &agyManager{
		bindingsByWT: make(map[uint32]agyBinding),
		aliases:      store,
		subscribers:  make(map[chan struct{}]struct{}),
	}

	cid1 := "7001aaaa-1111-4111-8111-111111111111"
	cid2 := "8002bbbb-2222-4222-8222-222222222222"

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleAgyAliasHTTP(w, r, nil, mgr, store, nil)
	})

	// 1. GET -> 405.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agy/alias", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET expected 405, got %d", rec.Code)
	}

	// 2. Invalid alias (pure digits) -> 400 invalid_alias.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/agy/alias", strings.NewReader(`{"conversation_id":"`+cid1+`","alias":"12345"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid alias expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	var errResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &errResp)
	if errResp["code"] != aliasErrCodeInvalid {
		t.Fatalf("expected code=%s, got %+v", aliasErrCodeInvalid, errResp)
	}

	// 3. Valid set -> 200 OK.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/agy/alias", strings.NewReader(`{"conversation_id":"`+cid1+`","alias":"@安卓端"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("set alias expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var okResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &okResp)
	if okResp["alias"] != "安卓端" || okResp["ok"] != true {
		t.Fatalf("unexpected okResp: %+v", okResp)
	}

	// 4. Historical takeover via HTTP (neither cid1 nor cid2 is live process in test env) -> 200 + transferred_from.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/agy/alias", strings.NewReader(`{"conversation_id":"`+cid2+`","alias":"安卓端"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("takeover expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	okResp = map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &okResp)
	if okResp["transferred_from"] != "#7001" {
		t.Fatalf("expected transferred_from=#7001, got %+v", okResp)
	}

	// 5. Clear -> 200 OK with empty alias.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/agy/alias", strings.NewReader(`{"conversation_id":"`+cid2+`","clear":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("clear expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := store.Get(cid2, 0); got != "" {
		t.Fatalf("expected cleared alias, got %q", got)
	}

	// 6. Oversized body > 16KB -> 413.
	big := `{"conversation_id":"` + cid1 + `","alias":"` + strings.Repeat("a", 20*1024) + `"}`
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/agy/alias", strings.NewReader(big)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body expected 413, got %d", rec.Code)
	}
}

func TestSessionAliasMentionExtractionAndMappingHint(t *testing.T) {
	targets := []sessionAliasTarget{
		{Alias: "安卓端", ConvID: "70011111-1111-4111-8111-111111111111", WTPID: 19948},
		{Alias: "web", ConvID: "80022222-2222-4222-8222-222222222222", WTPID: 20100},
		{Alias: "远程端", ConvID: "astudio:thread-ab123456", WTPID: astudioVirtualPIDMin + 42},
		{Alias: "s4", ConvID: "44441111-1111-4111-8111-111111111111", WTPID: 20004},
		{Alias: "s5", ConvID: "55551111-1111-4111-8111-111111111111", WTPID: 20005},
		{Alias: "s6", ConvID: "66661111-1111-4111-8111-111111111111", WTPID: 20006},
		{Alias: "s7", ConvID: "77771111-1111-4111-8111-111111111111", WTPID: 20007},
	}

	// 1. Multi-alias + deduplication + AStudio virtual PID omits wt_pid.
	got := appendSessionAliasMappingHint("请让 @安卓端 和 @远程端 一起看下，顺便问下@安卓端", targets)
	wantSuffix := "\n[iFlyTerm 别名映射: @安卓端 => #7001 (wt_pid=19948); @远程端 => #ab12]"
	if !strings.HasSuffix(got, wantSuffix) {
		t.Fatalf("unexpected mapping hint:\ngot:  %q\nwant suffix: %q", got, wantSuffix)
	}

	// 2. Idempotent: does not append twice if mapping line already present.
	if got2 := appendSessionAliasMappingHint(got, targets); got2 != got {
		t.Fatalf("expected idempotent mapping hint, got %q", got2)
	}

	// 3. Skip emails, file paths, package scopes, and ASCII word prefixes (@webpack != @web).
	skipText := "contact foo@web.com or dev@web.io or /src/@web/index.ts or C:\\dir\\@web or @web/pkg or @webpack"
	if out := appendSessionAliasMappingHint(skipText, targets); out != skipText {
		t.Fatalf("expected email/path/webpack skipped, got %q", out)
	}

	// 4. Sentence-ending period and CJK contiguous phrasing DO match.
	cjk := "请@安卓端看看，然后告知 @web."
	outCJK := appendSessionAliasMappingHint(cjk, targets)
	if !strings.Contains(outCJK, "@安卓端 => #7001 (wt_pid=19948)") || !strings.Contains(outCJK, "@web => #8002 (wt_pid=20100)") {
		t.Fatalf("expected CJK and trailing-dot alias match, got %q", outCJK)
	}

	// 5. Slash commands are skipped.
	if out := appendSessionAliasMappingHint("/clear @安卓端", targets); out != "/clear @安卓端" {
		t.Fatalf("expected slash command untouched, got %q", out)
	}

	// 6. Cap at maxInlineAliasMappings (6).
	many := "@安卓端 @web @远程端 @s4 @s5 @s6 @s7"
	outMany := appendSessionAliasMappingHint(many, targets)
	if strings.Contains(outMany, "@s7 =>") {
		t.Fatalf("expected at most 6 mappings, got %q", outMany)
	}
	if !strings.Contains(outMany, "@s6 => #6666") {
		t.Fatalf("expected 6th alias included, got %q", outMany)
	}
}

func TestTeamIngestAndSummaryWithAliases(t *testing.T) {
	tr := newAgyTeamTracker()
	cidA := "aaaa1111-1111-4111-8111-111111111111"
	cidB := "bbbb2222-2222-4222-8222-222222222222"
	cidC := "cccc3333-3333-4333-8333-333333333333"
	now := time.Now()

	tabs := []AgyTabSummary{
		{WTPID: 101, HasAgy: true, ConversationID: cidA, Alias: "话事人端", Title: "Coord"},
		{WTPID: 102, HasAgy: true, ConversationID: cidB, Alias: "安卓端", Title: "Android"},
		{WTPID: 103, HasAgy: true, ConversationID: cidC, Alias: "", Title: "Worker C"},
	}

	// Email/path must NOT create mention edges.
	tr.IngestPromptSignals(cidA, "", "mail foo@安卓端.com and /path/@安卓端", tabs, now)
	if teams := tr.ComputeTeams(tabs, now); len(teams) != 0 {
		t.Fatalf("expected no team from email/path, got %+v", teams)
	}

	// Bidirectional @alias mentions activate a squad edge between A and B.
	tr.IngestPromptSignals(cidA, "", "请 @安卓端 验收一下", tabs, now)
	tr.IngestPromptSignals(cidB, "", "收到 @话事人端，马上处理", tabs, now)

	teams := tr.ComputeTeams(tabs, now)
	tiA := teams[cidA]
	if tiA == nil {
		t.Fatalf("expected team info for cidA")
	}
	if tiA.SummaryText != "与 @安卓端 协同" {
		t.Fatalf("expected SummaryText '与 @安卓端 协同', got %q", tiA.SummaryText)
	}
	if len(tiA.DirectPeerLabels) != 1 || tiA.DirectPeerLabels[0] != "@安卓端" {
		t.Fatalf("unexpected DirectPeerLabels: %+v", tiA.DirectPeerLabels)
	}
	if tiA.PeerAliases["#bbbb"] != "安卓端" {
		t.Fatalf("unexpected PeerAliases: %+v", tiA.PeerAliases)
	}
	if len(tiA.Members) != 1 || tiA.Members[0].Alias != "安卓端" || tiA.Members[0].ShortID != "#bbbb" || !tiA.Members[0].Direct {
		t.Fatalf("unexpected Members: %+v", tiA.Members)
	}

	// Renaming peer B updates SummaryText and changes teamInfoSig so WS pushes immediately.
	sigBefore := teamInfoSig(tiA)
	tabs[1].Alias = "客户端"
	teamsAfterRename := tr.ComputeTeams(tabs, now)
	tiAAfter := teamsAfterRename[cidA]
	if tiAAfter == nil || tiAAfter.SummaryText != "与 @客户端 协同" {
		t.Fatalf("expected updated SummaryText '与 @客户端 协同', got %+v", tiAAfter)
	}
	if teamInfoSig(tiAAfter) == sigBefore {
		t.Fatalf("expected teamInfoSig to change when peer alias changes")
	}

	// Add third member C (without alias -> falls back to #cccc) and check plural summary.
	tr.RecordStrongEdge(cidA, cidC, now)
	teams3 := tr.ComputeTeams(tabs, now)
	tiA3 := teams3[cidA]
	if tiA3 == nil || tiA3.SummaryText != "与 @客户端 等 2 个协同" {
		t.Fatalf("expected plural summary '与 @客户端 等 2 个协同', got %+v", tiA3)
	}
	if len(tiA3.Members) != 2 || tiA3.Members[1].Alias != "" || tiA3.Members[1].ShortID != "#cccc" {
		t.Fatalf("expected fallback short ID for alias-less member C, got %+v", tiA3.Members)
	}
}

func TestPeerMatchAndHookNoticeWithAlias(t *testing.T) {
	tabs := []AgyTabSummary{
		{
			WTPID:          3001,
			HasAgy:         true,
			ConversationID: "7001aaaa-1111-4111-8111-111111111111",
			Alias:          "安卓端",
			RunState:       "running",
			Role:           &SessionRoleSummary{RoleID: "coordinator", Badge: "话事人"},
			Cwd:            "/repo",
			Title:          "Android App",
		},
		{
			WTPID:          3002,
			HasAgy:         true,
			ConversationID: "8002bbbb-2222-4222-8222-222222222222",
			Alias:          "WebUI",
			RunState:       "idle",
			Cwd:            "/repo",
			Title:          "Web Frontend",
		},
	}

	// 1. matchPeerTarget supports @alias, bare alias, and case-insensitive match.
	for _, sel := range []string{"@安卓端", "安卓端", "webui", "@WEBUI"} {
		hit, _, err := matchPeerTarget(tabs, sel)
		if err != nil || hit == nil {
			t.Fatalf("matchPeerTarget(%q) failed: %v", sel, err)
		}
	}
	hit, _, err := matchPeerTarget(tabs, "3001")
	if err != nil || hit.WTPID != 3001 {
		t.Fatalf("matchPeerTarget numeric pid failed: %v", err)
	}

	// 2. formatPeerListLineWithAlias shows "@安卓端 (#7001)".
	line := formatPeerListLineWithAlias(3001, "安卓端", "7001", "running", tabs[0].Role, "/repo", "Android App", false)
	if !strings.Contains(line, "@安卓端 (#7001)") {
		t.Fatalf("expected '@安卓端 (#7001)' in peer list line, got %q", line)
	}

	// 3. buildWorkspacePeerNotice prioritizes "@安卓端(#7001)" + role badge.
	notice := buildWorkspacePeerNotice(tabs[:1])
	if !strings.Contains(notice, "@安卓端(#7001) [话事人]") {
		t.Fatalf("expected '@安卓端(#7001) [话事人]' in workspace notice, got %q", notice)
	}
	sig1 := buildPeerSetSignature(tabs[:1])
	tabsCopy := append([]AgyTabSummary(nil), tabs[:1]...)
	tabsCopy[0].Alias = "客户端"
	sig2 := buildPeerSetSignature(tabsCopy)
	if sig1 == sig2 {
		t.Fatalf("expected buildPeerSetSignature to reflect alias change")
	}
}

func TestAliasCLI(t *testing.T) {
	store := newAgyAliasStore(filepath.Join(t.TempDir(), "agy-aliases.json"))
	cid1 := "7001aaaa-1111-4111-8111-111111111111"
	cid2 := "8002bbbb-2222-4222-8222-222222222222"

	activeOwners := []aliasActiveOwner{
		{ConvID: cid1, WTPID: 4001, Title: "Tab One"},
		{ConvID: cid2, WTPID: 4002, Title: "Tab Two"},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/agy/conversations", func(w http.ResponseWriter, r *http.Request) {
		tabs := []AgyTabSummary{
			{WTPID: 4001, HasAgy: true, ConversationID: cid1, Alias: store.Get(cid1, 4001), RunState: "idle", Title: "Tab One"},
			{WTPID: 4002, HasAgy: true, ConversationID: cid2, Alias: store.Get(cid2, 4002), RunState: "running", Title: "Tab Two"},
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tabs": tabs})
	})
	mux.HandleFunc("/api/agy/alias", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ConversationID string `json:"conversation_id"`
			PID            uint32 `json:"pid"`
			Alias          string `json:"alias"`
			Clear          bool   `json:"clear"`
			ForceTransfer  bool   `json:"force_transfer"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Clear || strings.TrimSpace(req.Alias) == "" {
			store.Clear(req.ConversationID, req.PID)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "alias": "", "conversation_id": req.ConversationID, "pid": req.PID})
			return
		}
		rec, tf, err := store.Set(req.ConversationID, req.PID, req.Alias, req.ForceTransfer, activeOwners)
		if err != nil {
			writeAliasErrorHTTP(w, err)
			return
		}
		resp := map[string]any{"ok": true, "alias": rec.Alias, "conversation_id": req.ConversationID, "pid": req.PID}
		if tf != "" {
			resp["transferred_from"] = tf
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. set on 4001.
	var out, errBuf bytes.Buffer
	code := runAliasCLIAgainstURL("set", []string{"安卓端", "--target", "4001"}, srv.URL, "", &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "alias=@安卓端") {
		t.Fatalf("alias set failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// 2. show via @alias target!
	out.Reset()
	errBuf.Reset()
	code = runAliasCLIAgainstURL("show", []string{"--target", "@安卓端"}, srv.URL, "", &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "@安卓端 (#7001, wt_pid=4001)") {
		t.Fatalf("alias show failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// 3. conflict on 4002 without --force -> exit 1 with hint.
	out.Reset()
	errBuf.Reset()
	code = runAliasCLIAgainstURL("set", []string{"安卓端", "--target", "4002"}, srv.URL, "", &out, &errBuf)
	if code != 1 || !strings.Contains(errBuf.String(), "[alias_conflict]") || !strings.Contains(errBuf.String(), "--force") {
		t.Fatalf("expected conflict exit 1, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// 4. force transfer to 4002 -> exit 0 + transferred_from=#7001.
	out.Reset()
	errBuf.Reset()
	code = runAliasCLIAgainstURL("set", []string{"安卓端", "--force", "--target", "4002"}, srv.URL, "", &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "transferred_from=#7001") {
		t.Fatalf("expected force transfer success, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// 5. list --json shows single active alias on 4002.
	out.Reset()
	errBuf.Reset()
	code = runAliasCLIAgainstURL("list", []string{"--json"}, srv.URL, "", &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), `"alias": "安卓端"`) || !strings.Contains(out.String(), `"wt_pid": 4002`) {
		t.Fatalf("alias list --json unexpected: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// 6. clear via @安卓端 target -> exit 0.
	out.Reset()
	errBuf.Reset()
	code = runAliasCLIAgainstURL("clear", []string{"--target", "@安卓端"}, srv.URL, "", &out, &errBuf)
	if code != 0 || store.Get(cid2, 4002) != "" {
		t.Fatalf("alias clear failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// 7. --target followed immediately by another flag must return exit 2.
	out.Reset()
	errBuf.Reset()
	code = runAliasCLIAgainstURL("show", []string{"--target", "--json"}, srv.URL, "", &out, &errBuf)
	if code != 2 || !strings.Contains(errBuf.String(), "--target 缺少参数值") {
		t.Fatalf("expected --target --json rejected with exit 2, got code=%d err=%q", code, errBuf.String())
	}
}

func TestSessionAliasCLIVirtualPIDOmitsWTPID(t *testing.T) {
	store := newAgyAliasStore(filepath.Join(t.TempDir(), "agy-aliases.json"))
	cid := "astudio:thread-ab123456"
	vpid := astudioVirtualPIDMin + 7
	_, _, _ = store.Set(cid, vpid, "远程端", false, nil)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/agy/conversations", func(w http.ResponseWriter, r *http.Request) {
		tabs := []AgyTabSummary{
			{WTPID: vpid, HasAgy: true, Provider: providerAStudio, ConversationID: cid, Alias: store.Get(cid, vpid), RunState: "idle", Title: "Remote"},
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tabs": tabs})
	})
	mux.HandleFunc("/api/agy/alias", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ConversationID string `json:"conversation_id"`
			PID            uint32 `json:"pid"`
			Alias          string `json:"alias"`
			Clear          bool   `json:"clear"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Clear {
			store.Clear(req.ConversationID, req.PID)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "alias": "", "conversation_id": req.ConversationID, "pid": req.PID})
			return
		}
		rec, _, err := store.Set(req.ConversationID, req.PID, req.Alias, false, nil)
		if err != nil {
			writeAliasErrorHTTP(w, err)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "alias": rec.Alias, "conversation_id": req.ConversationID, "pid": req.PID})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	var out, errBuf bytes.Buffer
	if code := runAliasCLIAgainstURL("show", []string{"--target", "@远程端"}, srv.URL, "", &out, &errBuf); code != 0 || strings.Contains(out.String(), "wt_pid=") || !strings.Contains(out.String(), "@远程端 (#ab12)") {
		t.Fatalf("show virtual PID unexpected: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := runAliasCLIAgainstURL("set", []string{"新远程", "--target", "@远程端"}, srv.URL, "", &out, &errBuf); code != 0 || strings.Contains(out.String(), "wt_pid=") || !strings.Contains(out.String(), "short=#ab12") {
		t.Fatalf("set virtual PID unexpected: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := runAliasCLIAgainstURL("clear", []string{"--target", "@新远程"}, srv.URL, "", &out, &errBuf); code != 0 || strings.Contains(out.String(), "wt_pid=") || !strings.Contains(out.String(), "short=#ab12") {
		t.Fatalf("clear virtual PID unexpected: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
}

func TestQueueDrainOnceAppendsAliasMappingHint(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)

	origSend := queueSendPromptFn
	origResolve := resolveActiveAliasTargetsFn
	defer func() {
		queueSendPromptFn = origSend
		resolveActiveAliasTargetsFn = origResolve
	}()

	var sentText string
	queueSendPromptFn = func(wtPID uint32, text string, steer bool) error {
		sentText = text
		return nil
	}
	resolveActiveAliasTargetsFn = func(m *agyManager, getCachedTitle func(uint32) string) []sessionAliasTarget {
		return []sessionAliasTarget{
			{Alias: "安卓端", ConvID: "7001aaaa-1111-4111-8111-111111111111", WTPID: 19948},
		}
	}

	cid := "3e11aaaa-1111-4111-8111-111111111111"
	pid := uint32(os.Getpid())
	sf := SessionFile{
		PID:       pid,
		Addr:      "127.0.0.1:1",
		Token:     "tok",
		Title:     "Idle",
		StartedAt: time.Now(),
	}
	sp, err := writeSessionFile(sf)
	if err != nil {
		t.Fatalf("writeSessionFile failed: %v", err)
	}
	defer os.Remove(sp)

	mgr := newAgyManager()
	mgr.setBinding(agyBinding{
		WTPID:            pid,
		AgentPID:         pid,
		SessionStartedAt: sf.StartedAt,
		ConversationID:   cid,
		Provider:         providerAgy,
		Source:           "hook",
		RunState:         stateIdle,
		UpdatedAt:        time.Now(),
	})
	queues := newAgyQueueStore(filepath.Join(tmp, "agy-queues.json"))
	if _, _, err := queues.Enqueue(cid, pid, "请通知 @安卓端 开始验证", "cli-1"); err != nil {
		t.Fatalf("Enqueue failed: %v", err)
	}
	if dispatched := queues.DrainOnce(mgr, nil); dispatched != 1 {
		t.Fatalf("expected 1 dispatched queued prompt, got %d", dispatched)
	}
	wantSuffix := "\n[iFlyTerm 别名映射: @安卓端 => #7001 (wt_pid=19948)]"
	if !strings.HasSuffix(sentText, wantSuffix) {
		t.Fatalf("expected alias mapping suffix on drained queue prompt, got %q", sentText)
	}
}

func TestBlankTabMentionLabelsAndMappingHint(t *testing.T) {
	tabs := []AgyTabSummary{
		// Explicit alias occupied by a bound tab — blank tabs must not collide with it.
		{WTPID: 1000, HasAgy: true, ConversationID: "1111aaaa-1111-4111-8111-111111111111", Alias: "iflyterm", Title: "Bound"},
		// Bare shell (HasAgy=false) even with leftover Alias — must never get MentionLabel or occupy usedNorms.
		{WTPID: 1001, HasAgy: false, Alias: "语音重构", Title: "bare-shell", Cwd: `D:\src\bare`},
		// Blank tab with filesystem path title colliding with alias "iflyterm" -> "iflyterm-2".
		{WTPID: 1002, HasAgy: true, Provider: providerAgy, Title: `D:\src\iflyterm`, Cwd: `D:\src\iflyterm`},
		// Second blank tab in same dir with generic shell title -> "iflyterm-3".
		{WTPID: 1003, HasAgy: true, Provider: providerAgy, Title: "Administrator: Windows PowerShell", Cwd: `D:\src\iflyterm`},
		// Blank tab with spinner + CJK title -> "语音重构" (bare shell's leftover alias must NOT force -2).
		{WTPID: 1004, HasAgy: true, Provider: providerClaude, Title: "⟳ 语音重构", Cwd: `D:\src\voice`},
		// Blank tab with pure digits / 4-hex / reserved title -> falls back to cwd / provider.
		{WTPID: 1005, HasAgy: true, Provider: providerClaude, Title: "12345", Cwd: ""},
		{WTPID: 1006, HasAgy: true, Provider: providerCodex, Title: "3e11", Cwd: `D:\src\harness-demo`},
		{WTPID: 1007, HasAgy: true, Provider: providerAgy, Title: "all", Cwd: ""},
		// Blank tab with explicit alias -> keeps alias, MentionLabel remains empty.
		{WTPID: 1008, HasAgy: true, Provider: providerAgy, Alias: "新窗口", Title: "Custom"},
		// AStudio virtual PID without convID -> ignored.
		{WTPID: astudioVirtualPIDMin + 9, HasAgy: true, Provider: providerAStudio, Title: "Remote"},
		// 15-rune ASCII + space + ASCII title must NOT overflow to 17 runes and be dropped.
		{WTPID: 1009, HasAgy: true, Provider: providerAgy, Title: "project-manager app", Cwd: `D:\src\fallback`},
	}

	assignBlankTabMentionLabels(tabs)

	if tabs[0].MentionLabel != "" {
		t.Fatalf("bound tab should not have MentionLabel, got %q", tabs[0].MentionLabel)
	}
	if tabs[1].MentionLabel != "" {
		t.Fatalf("bare shell should not have MentionLabel, got %q", tabs[1].MentionLabel)
	}
	if tabs[2].MentionLabel != "iflyterm-2" {
		t.Fatalf("expected iflyterm-2, got %q", tabs[2].MentionLabel)
	}
	if tabs[3].MentionLabel != "iflyterm-3" {
		t.Fatalf("expected iflyterm-3, got %q", tabs[3].MentionLabel)
	}
	if tabs[4].MentionLabel != "语音重构" {
		t.Fatalf("expected 语音重构 (not blocked by bare shell alias), got %q", tabs[4].MentionLabel)
	}
	if tabs[5].MentionLabel != "Claude" {
		t.Fatalf("expected Claude fallback for pure-digit title, got %q", tabs[5].MentionLabel)
	}
	if tabs[6].MentionLabel != "harness-demo" {
		t.Fatalf("expected harness-demo fallback for 4-hex title, got %q", tabs[6].MentionLabel)
	}
	if tabs[7].MentionLabel != "AGY" {
		t.Fatalf("expected AGY fallback for reserved word title, got %q", tabs[7].MentionLabel)
	}
	if tabs[8].MentionLabel != "" {
		t.Fatalf("explicitly aliased blank tab should not get MentionLabel, got %q", tabs[8].MentionLabel)
	}
	if tabs[9].MentionLabel != "" {
		t.Fatalf("virtual PID tab should not get MentionLabel, got %q", tabs[9].MentionLabel)
	}
	if tabs[10].MentionLabel != "project-manager" {
		t.Fatalf("expected 15-rune title+space+ASCII to truncate cleanly to project-manager, got %q", tabs[10].MentionLabel)
	}

	// Verify mapping hint format for blank tabs (both MentionLabel and explicit alias).
	targets := []sessionAliasTarget{
		{Alias: tabs[2].MentionLabel, ConvID: "", WTPID: tabs[2].WTPID, BlankTab: true},
		{Alias: tabs[4].MentionLabel, ConvID: "", WTPID: tabs[4].WTPID, BlankTab: true},
		{Alias: tabs[8].Alias, ConvID: "", WTPID: tabs[8].WTPID, BlankTab: true},
	}
	got := appendSessionAliasMappingHint("请通知 @iflyterm-2 和 @语音重构，再同步 @新窗口", targets)
	wantSuffix := "\n[iFlyTerm 别名映射: @iflyterm-2 => wt_pid=1002 (待首轮对话); @语音重构 => wt_pid=1004 (待首轮对话); @新窗口 => wt_pid=1008 (待首轮对话)]"
	if !strings.HasSuffix(got, wantSuffix) {
		t.Fatalf("unexpected blank tab mapping hint:\ngot:  %q\nwant: %q", got, wantSuffix)
	}
}

func TestListLiveTabsOnlyAndActiveAliasTargetsPreserveBlankLiveAgent(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)

	pid := uint32(os.Getpid())
	startedAt := time.Now().Truncate(time.Second)
	info := SessionInfo{
		PID:       pid,
		Title:     "语音开发",
		Cwd:       `D:\src\iflyterm`,
		StartedAt: startedAt,
	}
	infoBytes, err := json.Marshal(info)
	if err != nil {
		t.Fatalf("marshal SessionInfo failed: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen failed: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				if typ, _, rerr := readFrame(c); rerr == nil && typ == msgInfoReq {
					_ = writeFrame(c, msgInfoResp, infoBytes)
				}
			}(conn)
		}
	}()

	sf := SessionFile{
		PID:       pid,
		Addr:      ln.Addr().String(),
		Token:     "tok",
		Title:     "语音开发",
		Cwd:       `D:\src\iflyterm`,
		StartedAt: startedAt,
	}
	sp, err := writeSessionFile(sf)
	if err != nil {
		t.Fatalf("writeSessionFile failed: %v", err)
	}
	defer os.Remove(sp)

	mgr := newAgyManager()
	// 1. Seed liveAgentByWT cache with our own guaranteed-alive PID and NO conversation binding.
	mgr.updateLiveAgentCache(
		[]liveSession{{Info: info}},
		map[uint32]detectedAgentProc{pid: {PID: pid, Provider: providerAgy}},
	)

	tabs := mgr.listLiveTabsOnly(nil)
	var found *AgyTabSummary
	for i := range tabs {
		if tabs[i].WTPID == pid {
			found = &tabs[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("expected live tab for pid=%d", pid)
	}
	if !found.HasAgy || found.Provider != providerAgy || found.ConversationID != "" {
		t.Fatalf("expected blank live agent tab (HasAgy=true, Provider=agy, ConvID=''), got %+v", *found)
	}

	// activeAliasTargets should emit a title-derived blank target even without explicit aliases.
	targets := mgr.activeAliasTargets(nil)
	var blankTarget *sessionAliasTarget
	for i := range targets {
		if targets[i].WTPID == pid {
			blankTarget = &targets[i]
			break
		}
	}
	if blankTarget == nil {
		t.Fatalf("expected blank agent target in activeAliasTargets, got %+v", targets)
	}
	if !blankTarget.BlankTab || blankTarget.Alias != "语音开发" || blankTarget.ConvID != "" {
		t.Fatalf("unexpected blank target: %+v", *blankTarget)
	}

	// 2. /clear-ed tab with alive Agent process preserves HasAgy=true and bindSource, ConvID="".
	mgr.mu.Lock()
	mgr.bindingsByWT[pid] = agyBinding{
		WTPID:            pid,
		AgentPID:         pid,
		SessionStartedAt: startedAt,
		ConversationID:   "",
		Provider:         providerAgy,
		Source:           "clear",
		Cleared:          true,
		UpdatedAt:        time.Now(),
	}
	mgr.mu.Unlock()
	clearedTabs := mgr.listLiveTabsOnly(nil)
	var clearedFound *AgyTabSummary
	for i := range clearedTabs {
		if clearedTabs[i].WTPID == pid {
			clearedFound = &clearedTabs[i]
			break
		}
	}
	if clearedFound == nil || !clearedFound.HasAgy || clearedFound.ConversationID != "" || clearedFound.BindSource != "clear" {
		t.Fatalf("expected /clear-ed live agent tab to preserve HasAgy and BindSource, got %+v", clearedFound)
	}

	// 3. Cached dead Agent PID + leftover explicit alias on bare shell -> HasAgy=false and excluded from activeAliasTargets.
	aliases := newAgyAliasStore(filepath.Join(tmp, "agy-aliases.json"))
	if _, _, aerr := aliases.Set("", pid, "残留别名", false, nil); aerr != nil {
		t.Fatalf("aliases.Set failed: %v", aerr)
	}
	mgr.aliases = aliases
	mgr.updateLiveAgentCache(
		[]liveSession{{Info: info}},
		map[uint32]detectedAgentProc{pid: {PID: 999999999, Provider: providerAgy}},
	)
	bareTabs := mgr.listLiveTabsOnly(nil)
	for _, bt := range bareTabs {
		if bt.WTPID == pid && bt.HasAgy {
			t.Fatalf("expected dead cached agent PID to be treated as bare shell, got %+v", bt)
		}
	}
	bareTargets := mgr.activeAliasTargets(nil)
	for _, tg := range bareTargets {
		if tg.WTPID == pid {
			t.Fatalf("expected bare shell with leftover alias to be excluded from activeAliasTargets, got %+v", tg)
		}
	}
}

func errorAs(err error, target any) bool {
	if err == nil {
		return false
	}
	switch t := target.(type) {
	case **aliasConflictError:
		if ce, ok := err.(*aliasConflictError); ok {
			*t = ce
			return true
		}
	}
	return false
}
