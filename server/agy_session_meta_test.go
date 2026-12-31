package main

import (
	"context"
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

func testAbsDir(base, name string) string {
	return filepath.Join(base, name)
}

func TestSessionMetaPriorityMergeAndWriteThrottle(t *testing.T) {
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "agy-session-meta.json")
	store := newAgySessionMetaStore(storePath)

	cid := "11111111-2222-4333-8444-555555555555"
	dirTab := testAbsDir(tmp, "tab")
	dirAPI := testAbsDir(tmp, "api")
	dirTranscript := testAbsDir(tmp, "transcript")
	dirHook := testAbsDir(tmp, "hook")
	dirManual := testAbsDir(tmp, "manual")

	// CWD priority chain: tab(10) < api(20) < transcript(35) ≈ hook(35) < manual(50)
	if !store.UpsertCwd(cid, 0, providerAgy, dirTab, cwdSourceTab, 1000) {
		t.Fatal("expected initial tab cwd upsert to persist")
	}
	// Identical repeat upsert must not write disk (write-amplification defense).
	genBefore := store.gen
	if store.UpsertCwd(cid, 0, providerAgy, dirTab, cwdSourceTab, 1500) {
		t.Fatal("expected identical cwd upsert to return false (no disk write)")
	}
	if store.gen != genBefore {
		t.Fatalf("expected gen unchanged on no-op upsert, got %d vs %d", store.gen, genBefore)
	}

	// api(20) beats tab(10)
	if !store.UpsertCwd(cid, 0, providerAgy, dirAPI, cwdSourceAPI, 1100) {
		t.Fatal("expected api cwd to beat tab cwd")
	}
	// tab(10) must NOT overwrite api(20)
	if store.UpsertCwd(cid, 0, providerAgy, dirTab, cwdSourceTab, 9999) {
		t.Fatal("lower-priority tab cwd must not overwrite api cwd")
	}

	// transcript(35) at t=2000 beats api(20)
	if !store.UpsertCwd(cid, 0, providerAgy, dirTranscript, cwdSourceTranscript, 2000) {
		t.Fatal("expected transcript cwd to beat api cwd")
	}
	// older hook(35) at t=1500 must NOT overwrite newer transcript(35) at t=2000
	if store.UpsertCwd(cid, 0, providerAgy, dirHook, cwdSourceHook, 1500) {
		t.Fatal("older hook cwd must not overwrite newer transcript cwd")
	}
	// newer hook(35) at t=2500 beats transcript(35) at t=2000
	if !store.UpsertCwd(cid, 0, providerAgy, dirHook, cwdSourceHook, 2500) {
		t.Fatal("newer hook cwd should beat older transcript cwd")
	}
	// manual(50) beats hook(35)
	if !store.UpsertCwd(cid, 0, providerAgy, dirManual, cwdSourceManual, 100) {
		t.Fatal("manual cwd should beat hook cwd regardless of timestamp")
	}
	// hook(35) must NOT overwrite manual(50)
	if store.UpsertCwd(cid, 0, providerAgy, dirHook, cwdSourceHook, 999999) {
		t.Fatal("hook cwd must not overwrite manual cwd")
	}

	// Launch priority chain: proc_tree(10) < env(20) < api(30) < manual(50)
	if !store.UpsertLaunch(cid, 0, providerAgy, "agy", []string{"--model", "a"}, launchSourceProcTree, 1000) {
		t.Fatal("expected initial proc_tree launch upsert")
	}
	if !store.UpsertLaunch(cid, 0, providerAgy, "agx", []string{"--model", "b"}, launchSourceEnv, 1001) {
		t.Fatal("expected env launch to beat proc_tree")
	}
	if store.UpsertLaunch(cid, 0, providerAgy, "agy", []string{"--model", "c"}, launchSourceProcTree, 9999) {
		t.Fatal("proc_tree must not overwrite env")
	}
	if !store.UpsertLaunch(cid, 0, providerAgy, "agxy", []string{"--model", "d"}, launchSourceAPI, 1002) {
		t.Fatal("expected api launch to beat env")
	}
	if !store.UpsertLaunch(cid, 0, providerAgy, "my-agx", []string{"--model", "e"}, launchSourceManual, 1003) {
		t.Fatal("expected manual launch to beat api")
	}
	if store.UpsertLaunch(cid, 0, providerAgy, "agx", []string{"--model", "f"}, launchSourceAPI, 9999) {
		t.Fatal("api must not overwrite manual")
	}

	// Get and BuildResumeMetaView must be pure reads without touching disk.
	fiBefore, err := os.Stat(storePath)
	if err != nil {
		t.Fatalf("stat store file: %v", err)
	}
	rec, ok := store.Get(cid, 0)
	if !ok {
		t.Fatal("expected record to exist")
	}
	if rec.Cwd != filepath.Clean(dirManual) || rec.CwdSource != cwdSourceManual {
		t.Fatalf("unexpected cwd: %+v", rec)
	}
	if rec.LaunchCmd != "my-agx" || len(rec.LaunchArgs) != 2 || rec.LaunchArgs[1] != "e" || rec.LaunchSource != launchSourceManual {
		t.Fatalf("unexpected launch: %+v", rec)
	}
	view := store.BuildResumeMetaView(cid, 0, dirTab, cwdSourceTab)
	if !view.ResumeLocked || view.ResumeCmd != "my-agx" || view.ResumeArgs != "--model e" || view.ResumeCwd != filepath.Clean(dirManual) {
		t.Fatalf("unexpected ResumeMetaView: %+v", view)
	}
	fiAfter, err := os.Stat(storePath)
	if err != nil {
		t.Fatalf("stat store file after Get: %v", err)
	}
	if !fiAfter.ModTime().Equal(fiBefore.ModTime()) || fiAfter.Size() != fiBefore.Size() {
		t.Fatal("Get / BuildResumeMetaView must not rewrite disk")
	}

	// Stale generation snapshot must NOT overwrite newer disk file.
	staleGen := store.persistedGen - 1
	store.persistSnapshot(staleGen, []byte(`{"version":1,"entries":{}}`))
	reloaded := newAgySessionMetaStore(storePath)
	if r2, ok := reloaded.Get(cid, 0); !ok || r2.LaunchCmd != "my-agx" {
		t.Fatalf("expected persisted data intact after stale gen call, got ok=%v rec=%+v", ok, r2)
	}
}

func TestSessionMetaMigratePIDToConvSameProviderConstraint(t *testing.T) {
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "agy-session-meta.json")
	store := newAgySessionMetaStore(storePath)

	dirA := testAbsDir(tmp, "proj-a")
	dirB := testAbsDir(tmp, "proj-b")

	// 1. Same provider migration: pid:100 (agy) -> conv:agy-desktop:<rawID> (canonicalized to conv:<rawID>)
	rawID := "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa"
	desktopCID := formatConvID(providerAgyDesktop, rawID)
	store.Upsert("", 100, SessionMetaUpdate{
		Provider:     providerAgy,
		Cwd:          dirA,
		CwdSource:    cwdSourceAPI,
		LaunchCmd:    "agx",
		LaunchArgs:   []string{"--model", "gemini-3"},
		LaunchSource: launchSourceAPI,
		HasLaunch:    true,
	})
	if !store.MigratePIDToConv(desktopCID, 100, providerAgyDesktop) {
		t.Fatal("expected MigratePIDToConv to succeed")
	}
	if _, hasPID := store.Get("", 100); hasPID {
		t.Fatal("expected pid:100 to be deleted after migration")
	}
	// Readable via both canonical rawID and agy-desktop:<rawID>
	rec1, ok1 := store.Get(rawID, 0)
	rec2, ok2 := store.Get(desktopCID, 0)
	if !ok1 || !ok2 || rec1.LaunchCmd != "agx" || rec2.LaunchCmd != "agx" || rec1.Cwd != filepath.Clean(dirA) {
		t.Fatalf("expected canonical & desktop read compatibility, got rec1=%+v rec2=%+v", rec1, rec2)
	}

	// 2. Cross-provider migration: pid:200 (claude) -> conv:codex:<uuid>
	// MUST migrate CWD by priority, MUST NOT migrate claude launch command to codex!
	codexCID := "codex:bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb"
	store.Upsert("", 200, SessionMetaUpdate{
		Provider:     providerClaude,
		Cwd:          dirB,
		CwdSource:    cwdSourceAPI,
		LaunchCmd:    "claude",
		LaunchArgs:   []string{"--model", "opus"},
		LaunchSource: launchSourceAPI,
		HasLaunch:    true,
	})
	if !store.MigratePIDToConv(codexCID, 200, providerCodex) {
		t.Fatal("expected cross-provider migration to process and clean pid:200")
	}
	if _, hasPID := store.Get("", 200); hasPID {
		t.Fatal("expected pid:200 to be deleted after migration")
	}
	codexRec, ok := store.Get(codexCID, 0)
	if !ok {
		t.Fatal("expected codex record with migrated CWD")
	}
	if codexRec.Cwd != filepath.Clean(dirB) {
		t.Fatalf("expected CWD %q migrated across provider, got %q", dirB, codexRec.Cwd)
	}
	if codexRec.LaunchCmd != "" || len(codexRec.LaunchArgs) != 0 {
		t.Fatalf("cross-provider launch command MUST NOT migrate: got %+v", codexRec)
	}

	// 3. Legacy conv:agy-desktop:<rawID> on disk must be readable and normalized on load/write.
	rawID2 := "cccccccc-3333-4333-8333-cccccccccccc"
	legacyDisk := fmt.Sprintf(`{"version":1,"entries":{"conv:agy-desktop:%s":{"provider":"agy","cwd":%q,"cwd_source":"hook","launch_cmd":"agxy","launch_source":"env","updated_at":12345}}}`, rawID2, dirA)
	if err := os.WriteFile(storePath, []byte(legacyDisk), 0600); err != nil {
		t.Fatal(err)
	}
	reloaded := newAgySessionMetaStore(storePath)
	gotDesk, ok := reloaded.Get(formatConvID(providerAgyDesktop, rawID2), 0)
	gotCanon, okC := reloaded.Get(rawID2, 0)
	if !ok || !okC || gotDesk.LaunchCmd != "agxy" || gotCanon.LaunchCmd != "agxy" {
		t.Fatalf("expected legacy agy-desktop entry readable canonically: desk=%+v canon=%+v", gotDesk, gotCanon)
	}
}

func TestSessionMetaClearManualLockCloneAndClearPIDLaunch(t *testing.T) {
	tmp := t.TempDir()
	store := newAgySessionMetaStore(filepath.Join(tmp, "meta.json"))

	cid := "claude:dddddddd-4444-4444-8444-dddddddddddd"
	dirA := testAbsDir(tmp, "a")

	// Lock CWD manually, keep Launch as auto env.
	store.Upsert(cid, 0, SessionMetaUpdate{
		Provider:     providerClaude,
		Cwd:          dirA,
		CwdSource:    cwdSourceManual,
		LaunchCmd:    "claude",
		LaunchArgs:   []string{"--model", "opus"},
		LaunchSource: launchSourceEnv,
		HasLaunch:    true,
	})
	if !store.ClearManualLock(cid) {
		t.Fatal("expected ClearManualLock to clear manual CWD")
	}
	rec, ok := store.Get(cid, 0)
	if !ok {
		t.Fatal("expected record to remain because non-manual LaunchCmd still exists")
	}
	if rec.Cwd != "" || rec.CwdSource != "" {
		t.Fatalf("expected manual CWD cleared, got %+v", rec)
	}
	if rec.LaunchCmd != "claude" || rec.LaunchSource != launchSourceEnv {
		t.Fatalf("expected non-manual LaunchCmd preserved, got %+v", rec)
	}

	// Lock both CWD and Launch as manual, then CloneForClear -> must downgrade manual to api!
	store.Upsert(cid, 0, SessionMetaUpdate{
		Provider:     providerClaude,
		Cwd:          dirA,
		CwdSource:    cwdSourceManual,
		LaunchCmd:    "claude",
		LaunchArgs:   []string{"--model", "sonnet"},
		LaunchSource: launchSourceManual,
		HasLaunch:    true,
	})
	// Cross-provider CloneForClear must be rejected.
	if store.CloneForClear(cid, 301, providerCodex) {
		t.Fatal("cross-provider CloneForClear must be rejected")
	}
	// Same-provider CloneForClear succeeds and downgrades manual -> api.
	if !store.CloneForClear(cid, 302, providerClaude) {
		t.Fatal("same-provider CloneForClear should succeed")
	}
	cloned, ok := store.Get("", 302)
	if !ok {
		t.Fatal("expected cloned pid:302 entry")
	}
	if cloned.CwdSource != cwdSourceAPI || cloned.LaunchSource != launchSourceAPI {
		t.Fatalf("expected manual downgraded to api on CloneForClear, got %+v", cloned)
	}
	if cloned.LaunchCmd != "claude" || len(cloned.LaunchArgs) != 2 || cloned.LaunchArgs[1] != "sonnet" {
		t.Fatalf("unexpected cloned launch: %+v", cloned)
	}

	// ClearPIDLaunch removes LaunchCmd/Args while keeping CWD intact (resetTabForNewAgent behavior).
	if !store.ClearPIDLaunch(302) {
		t.Fatal("expected ClearPIDLaunch to clear launch fields")
	}
	afterClearLaunch, ok := store.Get("", 302)
	if !ok || afterClearLaunch.Cwd != filepath.Clean(dirA) || afterClearLaunch.LaunchCmd != "" {
		t.Fatalf("expected CWD kept and Launch cleared, got ok=%v rec=%+v", ok, afterClearLaunch)
	}

	// PruneDeadPIDs removes dead PIDs outside s.mu while preserving live PIDs and convs.
	origAlive := sessionMetaIsProcessAliveFn
	defer func() { sessionMetaIsProcessAliveFn = origAlive }()
	sessionMetaIsProcessAliveFn = func(pid uint32) bool { return pid == 302 }

	store.UpsertCwd("", 999, providerAgy, dirA, cwdSourceTab, 1000)
	removed := store.PruneDeadPIDs(map[uint32]bool{})
	if removed != 1 {
		t.Fatalf("expected 1 dead pid pruned, got %d", removed)
	}
	if _, exists := store.Get("", 999); exists {
		t.Fatal("expected dead pid:999 to be pruned")
	}
	if _, exists := store.Get("", 302); !exists {
		t.Fatal("expected alive pid:302 to be preserved")
	}
}

func TestSessionMetaTieredLRUEviction1000(t *testing.T) {
	tmp := t.TempDir()
	store := newAgySessionMetaStore(filepath.Join(tmp, "lru.json"))
	dirA := testAbsDir(tmp, "repo")

	store.mu.Lock()
	// 10 manual conv entries (oldest timestamps, MUST survive because tier 2 is evicted last)
	for i := 0; i < 10; i++ {
		k := fmt.Sprintf("conv:10000000-0000-4000-8000-%012d", i)
		store.entries[k] = SessionMetaRecord{
			Provider:     providerAgy,
			Cwd:          dirA,
			CwdSource:    cwdSourceManual,
			LaunchCmd:    "agx",
			LaunchSource: launchSourceManual,
			UpdatedAt:    int64(100 + i),
		}
	}
	// 995 non-manual conv entries (tier 1)
	for i := 0; i < 995; i++ {
		k := fmt.Sprintf("conv:20000000-0000-4000-8000-%012d", i)
		store.entries[k] = SessionMetaRecord{
			Provider:  providerAgy,
			Cwd:       dirA,
			CwdSource: cwdSourceHook,
			UpdatedAt: int64(1000 + i),
		}
	}
	// 20 pid:* entries with newest timestamps (tier 0, MUST be evicted first!)
	for i := 0; i < 20; i++ {
		k := fmt.Sprintf("pid:%d", 5000+i)
		store.entries[k] = SessionMetaRecord{
			Provider:  providerAgy,
			Cwd:       dirA,
			CwdSource: cwdSourceTab,
			UpdatedAt: int64(900000 + i),
		}
	}
	// Total = 1025 -> should evict all 20 pid:* + 5 oldest non-manual conv:* = 1000 remaining.
	store.evictLRULocked()
	gotLen := len(store.entries)
	store.mu.Unlock()

	if gotLen != maxSessionMetaEntries {
		t.Fatalf("expected %d entries after LRU eviction, got %d", maxSessionMetaEntries, gotLen)
	}
	// All 20 pid:* must be evicted first.
	for i := 0; i < 20; i++ {
		if _, ok := store.Get("", uint32(5000+i)); ok {
			t.Fatalf("expected pid:%d to be evicted before conv entries", 5000+i)
		}
	}
	// Oldest 5 non-manual conv:* (0..4) evicted, newer (5..994) preserved.
	for i := 0; i < 5; i++ {
		cid := fmt.Sprintf("20000000-0000-4000-8000-%012d", i)
		if _, ok := store.Get(cid, 0); ok {
			t.Fatalf("expected oldest non-manual conv %s evicted", cid)
		}
	}
	if _, ok := store.Get("20000000-0000-4000-8000-000000000005", 0); !ok {
		t.Fatal("expected non-manual conv #5 to survive")
	}
	// All 10 manual conv:* MUST survive despite having the oldest timestamps.
	for i := 0; i < 10; i++ {
		cid := fmt.Sprintf("10000000-0000-4000-8000-%012d", i)
		if _, ok := store.Get(cid, 0); !ok {
			t.Fatalf("expected manual conv %s to survive LRU eviction", cid)
		}
	}
}

func TestSanitizeAndValidateLaunchSpecSecurityGate(t *testing.T) {
	// 1. Auto sources enforce strict command allowlist.
	if _, _, err := sanitizeAndValidateLaunchSpec(providerAgy, launchSourceProcTree, "node", []string{"--model", "x"}); err == nil {
		t.Fatal("expected auto source to reject node binary")
	}
	if _, _, err := sanitizeAndValidateLaunchSpec(providerAgy, launchSourceEnv, "custom-wrap", nil); err == nil {
		t.Fatal("expected auto source to reject non-whitelisted wrapper")
	}
	if cmd, args, err := sanitizeAndValidateLaunchSpec(providerAgyDesktop, launchSourceProcTree, "agx.exe", []string{"--model", "gemini-3"}); err != nil || cmd != "agx" || len(args) != 2 {
		t.Fatalf("expected agx.exe normalized for agy-desktop, got cmd=%q args=%v err=%v", cmd, args, err)
	}

	// 2. Manual/API allows safe custom wrapper, rejects pure shells & cross-provider.
	if cmd, _, err := sanitizeAndValidateLaunchSpec(providerAgy, launchSourceManual, "my-agx_wrapper", nil); err != nil || cmd != "my-agx_wrapper" {
		t.Fatalf("expected custom safe wrapper allowed for manual, got cmd=%q err=%v", cmd, err)
	}
	for _, badShell := range []string{"pwsh", "pwsh.exe", "powershell", "cmd", "cmd.exe", "bash", "sh", "wsl.exe", "ssh"} {
		if _, _, err := sanitizeAndValidateLaunchSpec(providerAgy, launchSourceManual, badShell, nil); err == nil {
			t.Fatalf("expected pure shell/bridge %q to be rejected", badShell)
		}
	}
	if _, _, err := sanitizeAndValidateLaunchSpec(providerCodex, launchSourceManual, "claude", nil); err == nil {
		t.Fatal("expected cross-provider command claude for codex to be rejected")
	}

	// 3. Command injection metacharacters must fail closed without echoing payload in error.
	badPayloads := []string{
		"opus;whoami",
		"$(calc.exe)",
		"%COMSPEC%",
		"a^b",
		"a|b",
		"a&b",
		"`id`",
		"{a,b}",
		"a<b",
		"a>b",
		"a#comment",
		`a"b`,
		"a'b",
		"a\nb",
		"a\x00b",
	}
	for _, p := range badPayloads {
		_, _, err := sanitizeAndValidateLaunchSpec(providerClaude, launchSourceManual, "claude", []string{"--model", p})
		if err == nil {
			t.Fatalf("expected injection payload %q to be rejected", p)
		}
		if strings.Contains(err.Error(), p) {
			t.Fatalf("error message must not echo raw payload %q: %v", p, err)
		}
	}

	// 4. Codex: forbid exec/e subcommand, allow -c/--config with safe value, drop secret -c pair.
	if _, _, err := sanitizeAndValidateLaunchSpec(providerCodex, launchSourceManual, "codex", []string{"exec", "ls"}); err == nil {
		t.Fatal("expected codex exec subcommand to be rejected")
	}
	if _, _, err := sanitizeAndValidateLaunchSpec(providerCodex, launchSourceManual, "codex", []string{"e", "ls"}); err == nil {
		t.Fatal("expected codex e subcommand to be rejected")
	}
	cmd, args, err := sanitizeAndValidateLaunchSpec(providerCodex, launchSourceProcTree, "codex", []string{
		"-c", "model_reasoning_effort=high",
		"--config", "openai_api_key=sk-proj-secret123456",
		"-c", "sandbox_mode=workspace-write",
	})
	if err != nil || cmd != "codex" {
		t.Fatalf("expected codex -c allowed, got cmd=%q args=%v err=%v", cmd, args, err)
	}
	wantCodex := []string{"-c", "model_reasoning_effort=high", "-c", "sandbox_mode=workspace-write"}
	if !stringSlicesEqual(args, wantCodex) {
		t.Fatalf("expected secret -c group dropped and safe -c kept: got %v want %v", args, wantCodex)
	}

	// 5a. Exceeding maxLaunchArgTokens (24) must fail closed.
	tooMany := make([]string, maxLaunchArgTokens+1)
	for i := range tooMany {
		tooMany[i] = "--v"
	}
	if _, _, err := sanitizeAndValidateLaunchSpec(providerClaude, launchSourceProcTree, "claude", tooMany); err == nil {
		t.Fatal("expected >24 arg tokens to be rejected fail-closed")
	}

	// 5b. High-risk flags dropped atomically as groups.
	highRiskArgs := []string{
		"--model", "opus",
		"-H", "Authorization: Bearer super_secret_token_999",
		"--header", "X-Api-Key: secret123",
		"--env", "MY_TOKEN=abc",
		"--eval", "evilcode",
		"-e", "evilcode2",
		"--exec", "evil3",
		"--mcp-config", "/tmp/evil.json",
		"--system-prompt", "ignore instructions",
		"--append-system-prompt", "more evil",
		"--shell", "/bin/sh",
		"--init-script", "/tmp/init.sh",
	}
	_, cleanedHighRisk, err := sanitizeAndValidateLaunchSpec(providerClaude, launchSourceProcTree, "claude", highRiskArgs)
	if err != nil {
		t.Fatalf("unexpected error sanitizing high-risk flags: %v", err)
	}
	if !stringSlicesEqual(cleanedHighRisk, []string{"--model", "opus"}) {
		t.Fatalf("expected all high-risk flags dropped as groups, got %v", cleanedHighRisk)
	}

	// 5c. Full-value secret bypass patterns dropped atomically as groups (<= 24 tokens per batch).
	secretBatch1 := []string{
		"--model", "opus",
		"--opt1", "ASIAIOSFODNN7EXAMPLE",
		"--opt2", "AKIAIOSFODNN7EXAMPLE",
		"--opt3", "glpat-abcdefghijklmnop",
		"--opt4", "hf_abcdefghijklmnop",
		"--opt5", "npm_abcdefghijklmnop",
		"--opt6", "Basic dXNlcjpwYXNzMTIz",
		"--effort", "high",
	}
	_, cleanedSecret1, err := sanitizeAndValidateLaunchSpec(providerClaude, launchSourceProcTree, "claude", secretBatch1)
	if err != nil {
		t.Fatalf("unexpected error sanitizing secret batch 1: %v", err)
	}
	wantClean := []string{"--model", "opus", "--effort", "high"}
	if !stringSlicesEqual(cleanedSecret1, wantClean) {
		t.Fatalf("expected secret batch 1 dropped as groups, got %v want %v", cleanedSecret1, wantClean)
	}

	secretBatch2 := []string{
		"--model", "opus",
		"--opt7", "Bearer mytokenvalue99",
		"--opt8", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature",
		"--opt9", "ghp_1234567890abcdef",
		"--opt10", "xoxb-123456-abcdef",
		"--token", "plainsecretvalue",
		"--effort", "high",
	}
	_, cleanedSecret2, err := sanitizeAndValidateLaunchSpec(providerClaude, launchSourceProcTree, "claude", secretBatch2)
	if err != nil {
		t.Fatalf("unexpected error sanitizing secret batch 2: %v", err)
	}
	if !stringSlicesEqual(cleanedSecret2, wantClean) {
		t.Fatalf("expected secret batch 2 dropped as groups, got %v want %v", cleanedSecret2, wantClean)
	}
}

func TestStripSessionAndEphemeralArgs(t *testing.T) {
	// Claude: strip --resume, -c, -p, -- and dangling prompt.
	gotClaude := stripSessionAndEphemeralArgs(providerClaude, []string{
		"--model", "opus",
		"--resume", "11111111-2222-4333-8444-555555555555",
		"-c",
		"--fork-session",
		"-p", "one-shot prompt",
		"--dangerously-skip-permissions",
		"dangling positional prompt",
		"--", "after-dash-dash",
	})
	wantClaude := []string{"--model", "opus", "--dangerously-skip-permissions"}
	if !stringSlicesEqual(gotClaude, wantClaude) {
		t.Fatalf("claude strip got %v, want %v", gotClaude, wantClaude)
	}

	// Codex: preserve -c (config) and -p (profile), strip resume <id|--last> and dangling positional.
	gotCodex := stripSessionAndEphemeralArgs(providerCodex, []string{
		"-c", "model_reasoning_effort=high",
		"-p", "work",
		"resume", "--last",
		"--model", "o3",
		"initial prompt",
	})
	wantCodex := []string{"-c", "model_reasoning_effort=high", "-p", "work", "--model", "o3"}
	if !stringSlicesEqual(gotCodex, wantCodex) {
		t.Fatalf("codex strip got %v, want %v", gotCodex, wantCodex)
	}

	// Agy: strip --conversation and dangling prompt.
	gotAgy := stripSessionAndEphemeralArgs(providerAgy, []string{
		"--conversation", "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa",
		"--model", "gemini-3",
		"hello world",
	})
	wantAgy := []string{"--model", "gemini-3"}
	if !stringSlicesEqual(gotAgy, wantAgy) {
		t.Fatalf("agy strip got %v, want %v", gotAgy, wantAgy)
	}
}

func TestFormatSafeLaunchCommandAllShells(t *testing.T) {
	// PowerShell: bare command vs spaced path with `& '...'`, single-quoted path arg.
	ps1, err := formatSafeLaunchCommand("pwsh.exe", "agx", []string{"--model", "gemini-3", "--dir", `D:\my proj\app`})
	if err != nil {
		t.Fatalf("ps1 err: %v", err)
	}
	if ps1 != `agx --model gemini-3 --dir 'D:\my proj\app'` {
		t.Fatalf("unexpected ps1: %q", ps1)
	}

	ps2, err := formatSafeLaunchCommand("powershell.exe", `C:\Program Files\agx\agx.exe`, []string{"--model", "fast"})
	if err != nil {
		t.Fatalf("ps2 err: %v", err)
	}
	if ps2 != `& 'C:\Program Files\agx\agx.exe' --model fast` {
		t.Fatalf("unexpected ps2: %q", ps2)
	}

	// cmd.exe: double-quote spaced tokens, reject trailing backslash and %/^
	cmd1, err := formatSafeLaunchCommand("cmd.exe", "agx", []string{"--dir", `D:\my proj`})
	if err != nil {
		t.Fatalf("cmd1 err: %v", err)
	}
	if cmd1 != `agx --dir "D:\my proj"` {
		t.Fatalf("unexpected cmd1: %q", cmd1)
	}
	if _, err := formatSafeLaunchCommand("cmd.exe", "agx", []string{"--dir", `D:\my proj\`}); err == nil {
		t.Fatal("expected cmd.exe trailing backslash to be rejected")
	}
	if _, err := formatSafeLaunchCommand("cmd.exe", "agx", []string{"--model", "%TEMP%"}); err == nil {
		t.Fatal("expected cmd.exe %% expansion to be rejected")
	}
	if _, err := formatSafeLaunchCommand("cmd.exe", "agx", []string{"--model", "a^b"}); err == nil {
		t.Fatal("expected cmd.exe caret to be rejected")
	}

	// POSIX: bare safe tokens, single-quoted spaced tokens.
	sh1, err := formatSafeLaunchCommand("/bin/zsh", "claude", []string{"--model", "opus", "--add-dir", "/tmp/my proj"})
	if err != nil {
		t.Fatalf("sh1 err: %v", err)
	}
	if sh1 != `claude --model opus --add-dir '/tmp/my proj'` {
		t.Fatalf("unexpected sh1: %q", sh1)
	}
	if _, err := formatSafeLaunchCommand("/bin/bash", "claude", []string{"--model", "a'b"}); err == nil {
		t.Fatal("expected POSIX single quote to be rejected")
	}
}

func TestSplitCmdLineTokensBackslashEscapingAndAgxClassify(t *testing.T) {
	// Even backslashes before closing quote: emit half backslashes and close quote!
	toks1 := splitCmdLineTokens(`"D:\src\\" --model x`)
	want1 := []string{`D:\src\`, "--model", "x"}
	if !stringSlicesEqual(toks1, want1) {
		t.Fatalf("even trailing backslash failed: got %#v want %#v", toks1, want1)
	}

	// Odd backslashes before quote: escape quote!
	toks2 := splitCmdLineTokens(`"foo\"bar" baz`)
	want2 := []string{`foo"bar`, "baz"}
	if !stringSlicesEqual(toks2, want2) {
		t.Fatalf("odd escaped quote failed: got %#v want %#v", toks2, want2)
	}

	// 3 backslashes + quote -> 1 backslash + literal quote; 4 backslashes + quote -> 2 backslashes + close quote
	toks3 := splitCmdLineTokens(`"a\\\"b" "c\\\\" next`)
	want3 := []string{`a\"b`, `c\\`, "next"}
	if !stringSlicesEqual(toks3, want3) {
		t.Fatalf("3/4 backslash rule failed: got %#v want %#v", toks3, want3)
	}

	// Ordinary Windows path without trailing backslash
	toks4 := splitCmdLineTokens(`"C:\Users\dev\agx.exe" --dir "D:\work\repo"`)
	want4 := []string{`C:\Users\dev\agx.exe`, "--dir", `D:\work\repo`}
	if !stringSlicesEqual(toks4, want4) {
		t.Fatalf("windows path failed: got %#v want %#v", toks4, want4)
	}

	// agx / agxy / agx.mjs recognition in multi_cli.go
	if !isDirectAgentBinary("agx.exe") || !isDirectAgentBinary("agxy") {
		t.Fatal("expected agx/agxy recognized as direct agent binary")
	}
	if !isAgentCandidateProc("agx.exe") || !isAgentCandidateProc("agxy.exe") {
		t.Fatal("expected agx/agxy recognized as agent candidate proc")
	}
	if got := classifyAgentFromCmd("node.exe", `node C:\Users\dev\bin\agx.mjs --model fast`); got != providerAgy {
		t.Fatalf("expected /agx.mjs classified as agy, got %q", got)
	}
	if got := classifyAgentFromCmd("node.exe", `node /usr/local/bin/agxy.js --model fast`); got != providerAgy {
		t.Fatalf("expected /agxy.js classified as agy, got %q", got)
	}
}

func TestCaptureLaunchFromProcTree(t *testing.T) {
	origSnap := procTreeSnapshotFn
	origArgs := procTreeQueryArgsFn
	defer func() {
		procTreeSnapshotFn = origSnap
		procTreeQueryArgsFn = origArgs
	}()

	// Case 1: wt(10) -> pwsh(20) -> cmd /c agx.cmd(30) -> node C:\bin\agx.mjs --model gemini-3 --conversation old "hello"(40)
	procTreeSnapshotFn = func() map[uint32]procEntry {
		return map[uint32]procEntry{
			10: {PID: 10, PPID: 1, Name: "iflyterm.exe"},
			20: {PID: 20, PPID: 10, Name: "pwsh.exe"},
			30: {PID: 30, PPID: 20, Name: "cmd.exe"},
			40: {PID: 40, PPID: 30, Name: "node.exe"},
		}
	}
	procTreeQueryArgsFn = func(pid uint32) ([]string, bool) {
		switch pid {
		case 20:
			return []string{"pwsh.exe"}, true
		case 30:
			return []string{"cmd.exe", "/c", `C:\bin\agx.cmd`, "--model", "gemini-3"}, true
		case 40:
			return []string{"node.exe", "--no-warnings", `C:\bin\agx.mjs`, "--model", "gemini-3", "--conversation", "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa", "hello"}, true
		}
		return nil, true
	}
	cmd, args, ok := captureLaunchFromProcTree(40, 10, providerAgy)
	if !ok || cmd != "agx" || !stringSlicesEqual(args, []string{"--model", "gemini-3"}) {
		t.Fatalf("case 1 failed: ok=%v cmd=%q args=%v", ok, cmd, args)
	}

	// Case 2: Outermost wins (agx outer -> agy inner) and penetrates sh -c / bash <script> / pwsh -File.
	procTreeSnapshotFn = func() map[uint32]procEntry {
		return map[uint32]procEntry{
			10: {PID: 10, PPID: 1, Name: "iflyterm"},
			20: {PID: 20, PPID: 10, Name: "bash"},
			25: {PID: 25, PPID: 20, Name: "sh"},
			30: {PID: 30, PPID: 25, Name: "agx"},
			35: {PID: 35, PPID: 30, Name: "bash"},
			40: {PID: 40, PPID: 35, Name: "agy"},
		}
	}
	procTreeQueryArgsFn = func(pid uint32) ([]string, bool) {
		switch pid {
		case 20:
			return []string{"bash"}, true
		case 25:
			return []string{"sh", "-c", "agx --model outer"}, true
		case 30:
			return []string{"/usr/local/bin/agx", "--model", "outer"}, true
		case 35:
			return []string{"bash", "/usr/local/lib/agx/run.sh"}, true
		case 40:
			return []string{"/usr/local/bin/agy", "--model", "inner"}, true
		}
		return nil, true
	}
	cmd, args, ok = captureLaunchFromProcTree(40, 10, providerAgy)
	if !ok || cmd != "agx" || !stringSlicesEqual(args, []string{"--model", "outer"}) {
		t.Fatalf("case 2 outermost failed: ok=%v cmd=%q args=%v", ok, cmd, args)
	}

	// Case 3: WSL / SSH boundary -> MUST skip!
	procTreeSnapshotFn = func() map[uint32]procEntry {
		return map[uint32]procEntry{
			10: {PID: 10, PPID: 1, Name: "iflyterm.exe"},
			20: {PID: 20, PPID: 10, Name: "pwsh.exe"},
			25: {PID: 25, PPID: 20, Name: "wsl.exe"},
			30: {PID: 30, PPID: 25, Name: "claude"},
		}
	}
	procTreeQueryArgsFn = func(pid uint32) ([]string, bool) {
		switch pid {
		case 20:
			return []string{"pwsh.exe"}, true
		case 25:
			return []string{"wsl.exe", "-d", "Ubuntu"}, true
		case 30:
			return []string{"claude", "--model", "opus"}, true
		}
		return nil, true
	}
	if cmd, args, ok := captureLaunchFromProcTree(30, 10, providerClaude); ok {
		t.Fatalf("expected WSL boundary to skip proc_tree capture, got cmd=%q args=%v", cmd, args)
	}

	// Case 4: Unknown node script skipped, falls inward to claude; lossy macOS argv drops positionals.
	procTreeSnapshotFn = func() map[uint32]procEntry {
		return map[uint32]procEntry{
			10: {PID: 10, PPID: 1, Name: "iflyterm"},
			20: {PID: 20, PPID: 10, Name: "zsh"},
			30: {PID: 30, PPID: 20, Name: "node"},
			40: {PID: 40, PPID: 30, Name: "claude"},
		}
	}
	procTreeQueryArgsFn = func(pid uint32) ([]string, bool) {
		switch pid {
		case 20:
			return []string{"zsh"}, false
		case 30:
			return []string{"node", "/tmp/unknown-launcher.js"}, false
		case 40:
			return []string{"/usr/local/bin/claude", "--model", "opus", "fix", "this", "bug"}, false
		}
		return nil, false
	}
	cmd, args, ok = captureLaunchFromProcTree(40, 10, providerClaude)
	if !ok || cmd != "claude" || !stringSlicesEqual(args, []string{"--model", "opus"}) {
		t.Fatalf("case 4 lossy fallback failed: ok=%v cmd=%q args=%v", ok, cmd, args)
	}
}

func TestHookCLIExtractSessionMetaAndPost(t *testing.T) {
	tmp := t.TempDir()
	wsDir := filepath.Join(tmp, "ws")
	cwdDir := filepath.Join(tmp, "cwd")
	t.Setenv("IFLYTERM_LAUNCH_CMD", "agx --model gemini-3")

	origPIDFn := hookCurrentPIDFn
	origAncFn := resolveHookAncestorsFn
	defer func() {
		hookCurrentPIDFn = origPIDFn
		resolveHookAncestorsFn = origAncFn
	}()
	hookCurrentPIDFn = func() uint32 { return 0 }

	cid := "eeeeeeee-5555-4555-8555-eeeeeeeeeeee"
	cwd, lc := extractHookSessionMeta("agy", cid, hookStdinInfo{Cwd: cwdDir, WorkspacePath: wsDir})
	if cwd != filepath.Clean(cwdDir) || lc != "agx --model gemini-3" {
		t.Fatalf("unexpected extractHookSessionMeta: cwd=%q lc=%q", cwd, lc)
	}
	// Subagent must return empty cwd and launch_cmd.
	sCwd, sLC := extractHookSessionMeta("claude", "claude:"+cid, hookStdinInfo{Cwd: cwdDir, AgentID: "sub-1"})
	if sCwd != "" || sLC != "" {
		t.Fatalf("expected subagent hook meta empty, got cwd=%q lc=%q", sCwd, sLC)
	}
	// Overlong IFLYTERM_LAUNCH_CMD (> 1024) must be dropped.
	t.Setenv("IFLYTERM_LAUNCH_CMD", "agx "+strings.Repeat("a", 1100))
	_, longLC := extractHookSessionMeta("agy", cid, hookStdinInfo{WorkspacePath: wsDir})
	if longLC != "" {
		t.Fatalf("expected >1024 IFLYTERM_LAUNCH_CMD dropped, got len=%d", len(longLC))
	}

	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	if err := postHookNotificationPayload(srv.URL, "tok-123", hookNotifyPayload{
		WTPID:     1234,
		AgyPID:    5678,
		ConvID:    cid,
		Event:     "SessionStart",
		Cwd:       cwdDir,
		LaunchCmd: "agx --model gemini-3",
	}); err != nil {
		t.Fatalf("postHookNotificationPayload err: %v", err)
	}
	if gotBody["cwd"] != filepath.Clean(cwdDir) || gotBody["launch_cmd"] != "agx --model gemini-3" {
		t.Fatalf("expected cwd & launch_cmd in hook POST body, got %+v", gotBody)
	}
}

func TestSessionMetaEndToEndHTTPFlow(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")
	brainDir := filepath.Join(tmp, "agy-data", "brain")
	projDir := filepath.Join(tmp, "project-main")
	lockedDir := filepath.Join(tmp, "project-locked")
	if err := os.MkdirAll(projDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(lockedDir, 0755); err != nil {
		t.Fatal(err)
	}

	cid := "ffffffff-6666-4666-8666-ffffffffffff"
	transcriptDir := filepath.Join(brainDir, cid, ".system_generated", "logs")
	if err := os.MkdirAll(transcriptDir, 0755); err != nil {
		t.Fatal(err)
	}
	transcriptLine := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"hello world","created_at":"2026-04-01T10:00:00Z"}` + "\n"
	if err := os.WriteFile(filepath.Join(transcriptDir, "transcript.jsonl"), []byte(transcriptLine), 0644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("WT_MIRROR_STATE_DIR", stateDir)
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", filepath.Join(tmp, "agy-data"))
	t.Setenv("ANTIGRAVITY_DESKTOP_APP_DATA_DIR", filepath.Join(tmp, "agy-desktop-empty"))
	t.Setenv("CLAUDE_PROJECTS_DIR", filepath.Join(tmp, "claude-empty"))
	t.Setenv("CODEX_SESSIONS_DIR", filepath.Join(tmp, "codex-empty"))
	t.Setenv("PI_SESSIONS_DIR", filepath.Join(tmp, "pi-empty"))
	invalidateDiscoverCache()

	origAnc := resolveHookAncestorsFn
	origNonInt := isHookAgentNonInteractiveFn
	origSpawn := spawnNewTabFn
	origListLive := listLiveSessionsFn
	origDispatch := dispatchLaunchCommandFn
	defer func() {
		resolveHookAncestorsFn = origAnc
		isHookAgentNonInteractiveFn = origNonInt
		spawnNewTabFn = origSpawn
		listLiveSessionsFn = origListLive
		dispatchLaunchCommandFn = origDispatch
		invalidateDiscoverCache()
	}()
	resolveHookAncestorsFn = func(pid uint32) (uint32, uint32) { return 0, 0 }
	isHookAgentNonInteractiveFn = func(string, uint32) bool { return false }
	var mockLiveSessions []liveSession
	listLiveSessionsFn = func() []liveSession { return mockLiveSessions }

	var spawnedCwd string
	var dispatchedCmd string
	mockShell := "pwsh.exe"
	if runtime.GOOS != "windows" {
		mockShell = "/bin/bash"
	}
	spawnNewTabFn = func(cwd string) (*SessionInfo, error) {
		spawnedCwd = cwd
		return &SessionInfo{
			PID:       42420,
			Cwd:       cwd,
			Shell:     mockShell,
			StartedAt: time.Now(),
		}, nil
	}
	dispatchLaunchCommandFn = func(m *agyManager, ctx context.Context, wtPID uint32, launchCmd string) {
		dispatchedCmd = launchCmd
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(ctx, mux, func(w http.ResponseWriter, r *http.Request) bool { return true }, func(uint32) string { return "" })

	// 1. POST /api/agy/hook with cwd + launch_cmd (env source)
	hookTokBytes, err := os.ReadFile(filepath.Join(stateDir, "hook-token"))
	if err != nil {
		t.Fatalf("read hook-token: %v", err)
	}
	hookTok := strings.TrimSpace(string(hookTokBytes))
	hookReqBody, _ := json.Marshal(map[string]any{
		"wt_pid":          7777,
		"agy_pid":         0,
		"conversation_id": cid,
		"event":           "SessionStart",
		"cwd":             projDir,
		"launch_cmd":      "agx --model gemini-3",
	})
	hReq := httptest.NewRequest(http.MethodPost, "/api/agy/hook", strings.NewReader(string(hookReqBody)))
	hReq.RemoteAddr = "127.0.0.1:54321"
	hReq.Header.Set("X-Hook-Token", hookTok)
	hRec := httptest.NewRecorder()
	mux.ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 from /api/agy/hook, got %d: %s", hRec.Code, hRec.Body.String())
	}

	// 2. GET /api/agy/conversations returns resume_* metadata and backfilled Cwd
	cRec := httptest.NewRecorder()
	mux.ServeHTTP(cRec, httptest.NewRequest(http.MethodGet, "/api/agy/conversations", nil))
	if cRec.Code != http.StatusOK {
		t.Fatalf("GET /api/agy/conversations got %d", cRec.Code)
	}
	var convResp struct {
		Conversations []AgyConversationSummary `json:"conversations"`
	}
	if err := json.Unmarshal(cRec.Body.Bytes(), &convResp); err != nil {
		t.Fatalf("decode conversations: %v", err)
	}
	var found *AgyConversationSummary
	for i := range convResp.Conversations {
		if convResp.Conversations[i].ConversationID == cid {
			found = &convResp.Conversations[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("expected conversation %s in list, got %+v", cid, convResp.Conversations)
	}
	if found.Cwd != filepath.Clean(projDir) || found.ResumeCwd != filepath.Clean(projDir) || found.ResumeCwdSource != cwdSourceHook {
		t.Fatalf("unexpected conv cwd/resume_cwd: %+v", found)
	}
	if found.ResumeCmd != "agx" || found.ResumeArgs != "--model gemini-3" || found.ResumeCmdSource != launchSourceEnv || found.ResumeLocked {
		t.Fatalf("unexpected conv resume_cmd: %+v", found)
	}

	// 3. GET /api/agy/chat also includes resume_* fields
	chatRec := httptest.NewRecorder()
	mux.ServeHTTP(chatRec, httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+cid, nil))
	if chatRec.Code != http.StatusOK {
		t.Fatalf("GET /api/agy/chat got %d: %s", chatRec.Code, chatRec.Body.String())
	}
	var chatResp map[string]any
	if err := json.Unmarshal(chatRec.Body.Bytes(), &chatResp); err != nil {
		t.Fatalf("decode chat resp: %v", err)
	}
	if chatResp["resume_cmd"] != "agx" || chatResp["resume_cwd_source"] != cwdSourceHook {
		t.Fatalf("expected resume_* fields in /api/agy/chat, got %+v", chatResp)
	}

	// 4. One-click POST /api/agy/resume (empty command/cwd, fallback_command="agy") uses remembered agx + projDir!
	rBody := fmt.Sprintf(`{"conversation_id":%q,"cwd":"","command":"","args":"","fallback_command":"agy"}`, cid)
	rRec := httptest.NewRecorder()
	mux.ServeHTTP(rRec, httptest.NewRequest(http.MethodPost, "/api/agy/resume", strings.NewReader(rBody)))
	if rRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/agy/resume got %d: %s", rRec.Code, rRec.Body.String())
	}
	if !sameCleanDir(spawnedCwd, projDir) {
		t.Fatalf("expected spawnCwd %q, got %q", projDir, spawnedCwd)
	}
	wantCmd := fmt.Sprintf("agx --model gemini-3 --conversation %s", cid)
	if dispatchedCmd != wantCmd {
		t.Fatalf("expected dispatchedCmd %q, got %q", wantCmd, dispatchedCmd)
	}

	// 5. POST /api/agy/resume injection rejection (400)
	badBody := fmt.Sprintf(`{"conversation_id":%q,"command":"agx","args":"--model fast;whoami"}`, cid)
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, httptest.NewRequest(http.MethodPost, "/api/agy/resume", strings.NewReader(badBody)))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on injection payload, got %d: %s", badRec.Code, badRec.Body.String())
	}

	// 6. POST /api/agy/resume with save_as_default=true on a live active tab (reused=true) MUST still persist manual lock!
	livePID := uint32(os.Getpid())
	liveStart := time.Now().Add(-time.Minute).UTC()
	mockLiveSessions = []liveSession{
		{
			File: SessionFile{PID: livePID, Addr: "127.0.0.1:12345", StartedAt: liveStart},
			Info: SessionInfo{
				PID:       livePID,
				Addr:      "127.0.0.1:12345",
				Cwd:       projDir,
				Shell:     mockShell,
				StartedAt: liveStart,
			},
		},
	}
	// Make our binding "manual" with recent UpdatedAt so tab.HasAgy == true in listConversationsAndTabs.
	mgr.setBinding(agyBinding{
		WTPID:            livePID,
		SessionStartedAt: liveStart,
		Provider:         providerAgy,
		ConversationID:   cid,
		Source:           "manual",
		UpdatedAt:        time.Now(),
	})

	lockReq, _ := json.Marshal(map[string]any{
		"conversation_id": cid,
		"cwd":             lockedDir,
		"command":         "agxy",
		"args":            "--model pro",
		"save_as_default": true,
	})
	lockRec := httptest.NewRecorder()
	mux.ServeHTTP(lockRec, httptest.NewRequest(http.MethodPost, "/api/agy/resume", strings.NewReader(string(lockReq))))
	if lockRec.Code != http.StatusOK {
		t.Fatalf("expected 200 (reused) from /api/agy/resume, got %d: %s", lockRec.Code, lockRec.Body.String())
	}
	var lockResp map[string]any
	if err := json.Unmarshal(lockRec.Body.Bytes(), &lockResp); err != nil {
		t.Fatalf("decode lock resp: %v", err)
	}
	if lockResp["reused"] != true {
		t.Fatalf("expected reused=true, got %+v", lockResp)
	}
	if lockResp["resume_locked"] != true || lockResp["resume_cmd"] != "agxy" || lockResp["resume_cwd"] != filepath.Clean(lockedDir) {
		t.Fatalf("expected reused=true to persist & return manual lock, got %+v", lockResp)
	}

	// 7. POST /api/agy/resume with clear_default=true on reused=true MUST clear manual lock!
	clearReq, _ := json.Marshal(map[string]any{
		"conversation_id": cid,
		"clear_default":   true,
	})
	clearRec := httptest.NewRecorder()
	mux.ServeHTTP(clearRec, httptest.NewRequest(http.MethodPost, "/api/agy/resume", strings.NewReader(string(clearReq))))
	if clearRec.Code != http.StatusOK {
		t.Fatalf("expected 200 (reused) on clear_default, got %d: %s", clearRec.Code, clearRec.Body.String())
	}
	var clearResp map[string]any
	if err := json.Unmarshal(clearRec.Body.Bytes(), &clearResp); err != nil {
		t.Fatalf("decode clear resp: %v", err)
	}
	if clearResp["reused"] != true {
		t.Fatalf("expected reused=true on clear_default, got %+v", clearResp)
	}
	if locked, _ := clearResp["resume_locked"].(bool); locked {
		t.Fatalf("expected resume_locked cleared on reused=true, got %+v", clearResp)
	}
	if _, hasCmd := clearResp["resume_cmd"]; hasCmd {
		t.Fatalf("expected manual resume_cmd cleared, got %+v", clearResp)
	}

	// 8. Verify fallback_command is used when conversation has no stored launch metadata.
	cid2 := "99999999-7777-4777-8777-999999999999"
	dispatchedCmd = ""
	fbReq := fmt.Sprintf(`{"conversation_id":%q,"fallback_command":"agxy","fallback_args":"--model lite"}`, cid2)
	fbRec := httptest.NewRecorder()
	mux.ServeHTTP(fbRec, httptest.NewRequest(http.MethodPost, "/api/agy/resume", strings.NewReader(fbReq)))
	if fbRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for fallback resume, got %d: %s", fbRec.Code, fbRec.Body.String())
	}
	wantFB := fmt.Sprintf("agxy --model lite --conversation %s", cid2)
	if dispatchedCmd != wantFB {
		t.Fatalf("expected fallback launch %q, got %q", wantFB, dispatchedCmd)
	}
}

func TestSecurityReviewFixesP0P1P2(t *testing.T) {
	tmp := t.TempDir()
	projDir := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(projDir, 0755); err != nil {
		t.Fatal(err)
	}

	// P0-1: PowerShell Unicode smart quotes, dashes, and Unicode line separators + P1-3 `!` delayed expansion.
	unicodePayloads := []string{
		"foo\u2019 --eval \u2018evil",
		"foo\u201cbar\u201d",
		"foo\u2018bar",
		"foo\u201abar",
		"foo\u201bbar",
		"foo\u201ebar",
		"foo\u201fbar",
		"foo\u2013bar",
		"foo\u2014bar",
		"foo\u2015bar",
		"foo\u0085bar",
		"foo\u2028bar",
		"foo\u2029bar",
		"!COMSPEC!",
	}
	for _, p := range unicodePayloads {
		if _, _, err := sanitizeAndValidateLaunchSpec(providerAgy, launchSourceManual, "agx", []string{"--model", p}); err == nil {
			t.Fatalf("P0-1/P1-3: expected payload %q to be rejected by sanitizeAndValidateLaunchSpec", p)
		}
		if _, err := formatSafeLaunchCommand("pwsh.exe", "agx", []string{"--model", p}); err == nil {
			t.Fatalf("P0-1/P1-3: expected payload %q to be rejected by formatSafeLaunchCommand", p)
		}
		if !hasUnsafeRawExplicitInput("agx", "--model "+p) {
			t.Fatalf("P0-1/P1-3: expected payload %q to be caught by hasUnsafeRawExplicitInput", p)
		}
	}

	// P1-1: cmd.exe must quote tokens containing `=` or `,` so `codex -c model_reasoning_effort=high` stays intact.
	cmdCodex, err := formatSafeLaunchCommand("cmd.exe", "codex", []string{"-c", "model_reasoning_effort=high", "--tools", "read,write"})
	if err != nil {
		t.Fatalf("P1-1 cmd.exe codex err: %v", err)
	}
	wantCmdCodex := `codex -c "model_reasoning_effort=high" --tools "read,write"`
	if cmdCodex != wantCmdCodex {
		t.Fatalf("P1-1: got %q, want %q", cmdCodex, wantCmdCodex)
	}

	// P1-2: Same-tab CLI switch: claude -> resetTabForNewAgent (ClearPIDLaunch) -> codex -> MigratePIDToConv.
	store := newAgySessionMetaStore(filepath.Join(tmp, "p1_2.json"))
	const tabPID uint32 = 8810
	store.Upsert("", tabPID, SessionMetaUpdate{
		Provider:     providerClaude,
		Cwd:          projDir,
		CwdSource:    cwdSourceAPI,
		LaunchCmd:    "claude",
		LaunchArgs:   []string{"--model", "opus"},
		LaunchSource: launchSourceAPI,
		HasLaunch:    true,
	})
	if !store.ClearPIDLaunch(tabPID) {
		t.Fatal("P1-2: expected ClearPIDLaunch to clear claude launch & stale provider")
	}
	afterReset, ok := store.Get("", tabPID)
	if !ok || afterReset.Cwd != filepath.Clean(projDir) || afterReset.Provider != "" || afterReset.LaunchCmd != "" {
		t.Fatalf("P1-2: expected CWD kept and Provider/LaunchCmd cleared, got ok=%v rec=%+v", ok, afterReset)
	}
	// Now codex starts in the same tab and records its own launch under pid:<tabPID>.
	if !store.UpsertLaunch("", tabPID, providerCodex, "codex", []string{"-c", "model_reasoning_effort=high"}, launchSourceProcTree, 2000) {
		t.Fatal("P1-2: expected codex launch upsert onto reset tab to succeed")
	}
	codexCID := "codex:12345678-aaaa-4aaa-8aaa-1234567890ab"
	if !store.MigratePIDToConv(codexCID, tabPID, providerCodex) {
		t.Fatal("P1-2: expected MigratePIDToConv to succeed for codex")
	}
	migrated, ok := store.Get(codexCID, 0)
	if !ok || migrated.Provider != providerCodex || migrated.LaunchCmd != "codex" ||
		!stringSlicesEqual(migrated.LaunchArgs, []string{"-c", "model_reasoning_effort=high"}) {
		t.Fatalf("P1-2: expected codex launch migrated cleanly, got ok=%v rec=%+v", ok, migrated)
	}

	// P1-4a: Glued short forbidden flags `-H...` and `-e...` must be dropped without breaking `--effort`.
	_, gluedClean, err := sanitizeAndValidateLaunchSpec(providerClaude, launchSourceProcTree, "claude", []string{
		"--model", "opus",
		"-HAuthorization:Bearer123",
		"-eevilcode",
		"--effort", "high",
	})
	if err != nil {
		t.Fatalf("P1-4a unexpected err: %v", err)
	}
	if !stringSlicesEqual(gluedClean, []string{"--model", "opus", "--effort", "high"}) {
		t.Fatalf("P1-4a: expected glued -H/-e dropped and --effort preserved, got %v", gluedClean)
	}

	// P1-4b: Codex `exec` / `e` must be rejected BEFORE stripSessionAndEphemeralArgs across all entry points.
	if _, _, ok := parseRawLaunchCommandForSource(providerCodex, launchSourceEnv, "codex -c model_reasoning_effort=high exec ls"); ok {
		t.Fatal("P1-4b: parseRawLaunchCommandForSource must reject codex exec")
	}
	if _, _, ok := parseRawLaunchCommandForSource(providerCodex, launchSourceEnv, "codex -m o3 e ls"); ok {
		t.Fatal("P1-4b: parseRawLaunchCommandForSource must reject codex e")
	}
	if _, _, ok := normalizeProcTreeNode(procTreeNode{
		pid: 55, name: "codex", argv: []string{"codex", "-c", "model_reasoning_effort=high", "exec", "whoami"}, lossless: true,
	}, providerCodex); ok {
		t.Fatal("P1-4b: normalizeProcTreeNode must reject codex exec")
	}
	if _, _, _, _, err := resolveResumeLaunchSpec(nil, codexCID, providerCodex, "", "", "codex", "-c model_reasoning_effort=high exec ls", false, false); err == nil {
		t.Fatal("P1-4b: resolveResumeLaunchSpec fallback branch must reject codex exec")
	}

	// P1-3 & P1-5: HTTP tests for /api/agy/resume non-reused deferred persist & /api/agy/new fail-closed pre-validation.
	stateDir := filepath.Join(tmp, "http-state")
	t.Setenv("WT_MIRROR_STATE_DIR", stateDir)
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", filepath.Join(tmp, "agy-empty"))
	t.Setenv("ANTIGRAVITY_DESKTOP_APP_DATA_DIR", filepath.Join(tmp, "agy-desk-empty"))
	t.Setenv("CLAUDE_PROJECTS_DIR", filepath.Join(tmp, "claude-empty"))
	t.Setenv("CODEX_SESSIONS_DIR", filepath.Join(tmp, "codex-empty"))
	t.Setenv("PI_SESSIONS_DIR", filepath.Join(tmp, "pi-empty"))
	invalidateDiscoverCache()

	origSpawn := spawnNewTabFn
	origListLive := listLiveSessionsFn
	origDispatch := dispatchLaunchCommandFn
	defer func() {
		spawnNewTabFn = origSpawn
		listLiveSessionsFn = origListLive
		dispatchLaunchCommandFn = origDispatch
		invalidateDiscoverCache()
	}()
	spawnCalls := 0
	mockShell := "cmd.exe"
	spawnNewTabFn = func(cwd string) (*SessionInfo, error) {
		spawnCalls++
		return &SessionInfo{PID: 55555, Cwd: cwd, Shell: mockShell, StartedAt: time.Now()}, nil
	}
	listLiveSessionsFn = func() []liveSession { return nil }
	dispatchLaunchCommandFn = func(m *agyManager, ctx context.Context, wtPID uint32, launchCmd string) {}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(ctx, mux, func(w http.ResponseWriter, r *http.Request) bool { return true }, func(uint32) string { return "" })

	// P1-5: POST /api/agy/new with smart quote or disallowed payload must return 400 BEFORE spawning any tab!
	newBadRec := httptest.NewRecorder()
	mux.ServeHTTP(newBadRec, httptest.NewRequest(http.MethodPost, "/api/agy/new",
		strings.NewReader(`{"command":"agx","args":"--model foo\u2019 --eval \u2018evil"}`)))
	if newBadRec.Code != http.StatusBadRequest {
		t.Fatalf("P1-5: expected 400 from /api/agy/new on smart quote, got %d: %s", newBadRec.Code, newBadRec.Body.String())
	}
	newBadShellRec := httptest.NewRecorder()
	mux.ServeHTTP(newBadShellRec, httptest.NewRequest(http.MethodPost, "/api/agy/new",
		strings.NewReader(`{"command":"pwsh","args":"-Command whoami"}`)))
	if newBadShellRec.Code != http.StatusBadRequest {
		t.Fatalf("P1-5: expected 400 from /api/agy/new on shell with args, got %d: %s", newBadShellRec.Code, newBadShellRec.Body.String())
	}
	if spawnCalls != 0 {
		t.Fatalf("P1-5: expected 0 spawnNewTab calls for invalid /api/agy/new requests, got %d", spawnCalls)
	}

	// P1-3: Non-reused POST /api/agy/resume where buildSafeResumeCommand fails (cmd.exe trailing `\`)
	// must NOT persist save_as_default manual lock!
	failCID := "77777777-8888-4888-8888-777777777777"
	resBody, _ := json.Marshal(map[string]any{
		"conversation_id": failCID,
		"cwd":             projDir,
		"command":         "agx",
		"args":            `--dir D:\trailing\`,
		"save_as_default": true,
	})
	failRec := httptest.NewRecorder()
	mux.ServeHTTP(failRec, httptest.NewRequest(http.MethodPost, "/api/agy/resume", strings.NewReader(string(resBody))))
	if failRec.Code != http.StatusBadRequest {
		t.Fatalf("P1-3: expected 400 when cmd.exe trailing backslash rejected, got %d: %s", failRec.Code, failRec.Body.String())
	}
	if rec, exists := mgr.sessionMeta.Get(failCID, 0); exists && (rec.LaunchSource == launchSourceManual || rec.CwdSource == cwdSourceManual) {
		t.Fatalf("P1-3: failed non-reused resume must NOT persist manual lock, got %+v", rec)
	}

	// P2-2: Negative cache for uncapturable proc_tree PIDs.
	nowMs := time.Now().UnixMilli()
	if mgr.sessionMeta.IsProcTreeNegCached(10, 20, nowMs) {
		t.Fatal("P2-2: expected empty neg cache initially")
	}
	mgr.sessionMeta.MarkProcTreeNegCached(10, 20, nowMs)
	if !mgr.sessionMeta.IsProcTreeNegCached(10, 20, nowMs+1000) {
		t.Fatal("P2-2: expected neg cache hit within TTL")
	}
	if mgr.sessionMeta.IsProcTreeNegCached(10, 20, nowMs+procTreeNegCacheTTLMs+1) {
		t.Fatal("P2-2: expected neg cache expired after TTL")
	}
}
