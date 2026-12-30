package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setupGuardTestEnv(t *testing.T) (tmpDir, targetExe string) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	origVer := buildVersion
	origSmoke := smokeTestBinaryFn
	origAlive := isPIDAliveFn
	origStart := queryPIDStartTimeFn
	origResolveExe := resolveCurrentExeFn
	origTrialLimit := upgradeTrialCrashLimit
	origSteadyLimit := steadyCrashLimit
	origWindow := crashWindow
	t.Cleanup(func() {
		buildVersion = origVer
		smokeTestBinaryFn = origSmoke
		isPIDAliveFn = origAlive
		queryPIDStartTimeFn = origStart
		resolveCurrentExeFn = origResolveExe
		upgradeTrialCrashLimit = origTrialLimit
		steadyCrashLimit = origSteadyLimit
		crashWindow = origWindow
	})

	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	targetExe = filepath.Join(binDir, "iflyterm.exe")
	resolveCurrentExeFn = func() (string, error) { return targetExe, nil }
	return tmp, targetExe
}

func sha256HexBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestInstallWithSafetyNetSmokeTestBackupAndRollback(t *testing.T) {
	tmp, targetExe := setupGuardTestEnv(t)

	oldBytes := []byte("known-good-v0.5.2-binary")
	newBytes := []byte("candidate-v0.5.3-binary")
	if err := os.WriteFile(targetExe, oldBytes, 0755); err != nil {
		t.Fatal(err)
	}

	updDir := updatesDir()
	stagedPath := filepath.Join(updDir, "iflyterm-v0.5.3.exe")
	if err := os.WriteFile(stagedPath, newBytes, 0700); err != nil {
		t.Fatal(err)
	}
	newSHA := sha256HexBytes(newBytes)

	// 1. Staged binary outside updatesDir must be rejected.
	outsidePath := filepath.Join(tmp, "outside.exe")
	_ = os.WriteFile(outsidePath, newBytes, 0700)
	smokeTestBinaryFn = func(binPath, expectedVersion string) error { return nil }
	if err := installWithSafetyNetLocked(targetExe, outsidePath, newSHA, "v0.5.2", "v0.5.3"); err == nil {
		t.Fatalf("expected staged binary outside updatesDir to be rejected")
	}

	// 2. Failing smoke test MUST reject upgrade before touching targetExe or LKG.
	smokeTestBinaryFn = func(binPath, expectedVersion string) error {
		return errors.New("binary crashed on --version")
	}
	if err := installWithSafetyNetLocked(targetExe, stagedPath, newSHA, "v0.5.2", "v0.5.3"); err == nil {
		t.Fatalf("expected smoke test failure to abort install")
	}
	got, _ := os.ReadFile(targetExe)
	if string(got) != string(oldBytes) {
		t.Fatalf("targetExe must stay untouched after smoke test failure, got %q", string(got))
	}
	if _, ok := loadLKGMeta(); ok {
		t.Fatalf("LKG should not be written when smoke test fails")
	}

	// 3. Fail-Closed when LKG backup fails (missing targetExe) and no prior LKG exists.
	smokeTestBinaryFn = func(binPath, expectedVersion string) error { return nil }
	missingTarget := filepath.Join(tmp, "bin", "does-not-exist.exe")
	if err := installWithSafetyNetLocked(missingTarget, stagedPath, newSHA, "v0.5.2", "v0.5.3"); err == nil {
		t.Fatalf("expected installWithSafetyNetLocked to fail closed when LKG backup cannot be created")
	}

	// 4. Passing smoke test backs up versioned LKG, swaps binary, and arms PendingTrial.
	if err := installWithSafetyNetLocked(targetExe, stagedPath, newSHA, "v0.5.2", "v0.5.3"); err != nil {
		t.Fatalf("installWithSafetyNetLocked failed: %v", err)
	}
	got, _ = os.ReadFile(targetExe)
	if string(got) != string(newBytes) {
		t.Fatalf("expected installed new binary, got %q", string(got))
	}

	lkg, ok := loadLKGMeta()
	if !ok || lkg.Version != "v0.5.2" || !verifyLKGBinary(lkg) {
		t.Fatalf("expected verified LKG v0.5.2 backup, got ok=%v meta=%+v", ok, lkg)
	}
	if !strings.Contains(filepath.Base(lkg.BinaryPath), "v0.5.2") {
		t.Fatalf("expected versioned LKG binary filename, got %q", lkg.BinaryPath)
	}
	st := loadGuardState()
	if st.PendingTrial == nil || st.PendingTrial.Version != "v0.5.3" || st.PendingTrial.PreviousVersion != "v0.5.2" {
		t.Fatalf("expected armed PendingTrial for v0.5.3, got %+v", st.PendingTrial)
	}

	// 5. Same-version reinstall (--force) or unconfirmed trial MUST NOT overwrite LKG v0.5.2.
	if err := backupCurrentAsLKGLocked(targetExe, "v0.5.3", "v0.5.4"); err != nil {
		t.Fatalf("backupCurrentAsLKGLocked unexpected err: %v", err)
	}
	if err := backupCurrentAsLKGLocked(targetExe, "v0.5.3", "v0.5.3"); err != nil {
		t.Fatalf("same-version backupCurrentAsLKGLocked unexpected err: %v", err)
	}
	lkgAfter, ok := loadLKGMeta()
	if !ok || lkgAfter.Version != "v0.5.2" {
		t.Fatalf("LKG v0.5.2 must not be overwritten, got %+v", lkgAfter)
	}

	// 6. Rollback restores targetExe to v0.5.2, freezes v0.5.3, and records LastRollback.
	rolledTo, err := rollbackToLKGLocked(targetExe, "v0.5.3", "启动连续崩溃", true)
	if err != nil {
		t.Fatalf("rollbackToLKGLocked failed: %v", err)
	}
	if rolledTo != "v0.5.2" {
		t.Fatalf("rolledTo = %q, want v0.5.2", rolledTo)
	}
	got, _ = os.ReadFile(targetExe)
	if string(got) != string(oldBytes) {
		t.Fatalf("expected rolled back v0.5.2 binary, got %q", string(got))
	}
	if info, frozen := isVersionFrozen("v0.5.3"); !frozen || info.Reason != "启动连续崩溃" {
		t.Fatalf("expected v0.5.3 to be frozen, got frozen=%v info=%+v", frozen, info)
	}
	st = loadGuardState()
	if st.PendingTrial != nil {
		t.Fatalf("PendingTrial should be cleared after rollback")
	}
	if st.LastRollback == nil || st.LastRollback.FromVersion != "v0.5.3" || st.LastRollback.ToVersion != "v0.5.2" {
		t.Fatalf("unexpected LastRollback: %+v", st.LastRollback)
	}
	if st.AutoUpdatePausedUntil.Before(time.Now().UTC()) {
		t.Fatalf("expected AutoUpdatePausedUntil to be set in the future")
	}
}

func TestRollbackDefenseBranches(t *testing.T) {
	_, targetExe := setupGuardTestEnv(t)
	smokeTestBinaryFn = func(binPath, expectedVersion string) error { return nil }

	lkgBytes := []byte("good-v0.5.2")
	_ = os.WriteFile(targetExe, lkgBytes, 0755)
	if err := backupCurrentAsLKGLocked(targetExe, "v0.5.2", "v0.5.3"); err != nil {
		t.Fatal(err)
	}

	// 1. freezeBad=false must NOT freeze fromVer.
	if rolledTo, err := rollbackToLKGLocked(targetExe, "v0.5.3", "manual no-freeze", false); err != nil || rolledTo != "v0.5.2" {
		t.Fatalf("no-freeze rollback failed: to=%q err=%v", rolledTo, err)
	}
	if _, frozen := isVersionFrozen("v0.5.3"); frozen {
		t.Fatalf("freezeBad=false must not freeze v0.5.3")
	}

	// 2. Same version LKG must be rejected when freezeBad=true.
	if _, err := rollbackToLKGLocked(targetExe, "v0.5.2", "bad", true); err == nil {
		t.Fatalf("expected rollback to same version to be rejected")
	}
	_ = unfreezeVersionsCLI("all")

	// 3. Frozen LKG must be rejected.
	st := loadGuardState()
	freezeVersionInState(&st, "v0.5.2", "already frozen", time.Now().UTC())
	saveGuardStateLocked(st)
	if _, err := rollbackToLKGLocked(targetExe, "v0.5.3", "bad", true); err == nil {
		t.Fatalf("expected rollback to frozen LKG to be rejected")
	}
	_ = unfreezeVersionsCLI("all")

	// 4. Failing LKG smoke test must abort rollback.
	smokeTestBinaryFn = func(binPath, expectedVersion string) error { return errors.New("lkg broken") }
	if _, err := rollbackToLKGLocked(targetExe, "v0.5.3", "bad", true); err == nil {
		t.Fatalf("expected rollback to fail when LKG smoke test fails")
	}
	smokeTestBinaryFn = func(binPath, expectedVersion string) error { return nil }
	_ = unfreezeVersionsCLI("all")

	// 5. Tampered LKG binary fails SHA-256 verification.
	lkg, _ := loadLKGMeta()
	_ = os.WriteFile(lkg.BinaryPath, []byte("tampered-bytes"), 0700)
	if verifyLKGBinary(lkg) {
		t.Fatalf("tampered LKG must fail verifyLKGBinary")
	}
	if _, err := rollbackToLKGLocked(targetExe, "v0.5.3", "bad", true); err == nil {
		t.Fatalf("expected rollback to reject tampered LKG")
	}
}

func TestTrialBootGuardConcurrentTabsPIDReuseAndAutoRollback(t *testing.T) {
	_, targetExe := setupGuardTestEnv(t)
	smokeTestBinaryFn = func(binPath, expectedVersion string) error { return nil }
	upgradeTrialCrashLimit = 2

	oldBytes := []byte("stable-v0.5.2")
	badBytes := []byte("crashing-v0.5.3")
	_ = os.WriteFile(targetExe, oldBytes, 0755)
	if err := backupCurrentAsLKGLocked(targetExe, "v0.5.2", "v0.5.3"); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(targetExe, badBytes, 0755)

	buildVersion = "v0.5.3"
	now := time.Now().UTC()
	origStart := now.Add(-10 * time.Second)

	// PID 90001 is alive with matching start time; PID 90002 is alive BUT start time changed (PID reused!).
	isPIDAliveFn = func(pid uint32) bool {
		return pid == 90001 || pid == 90002
	}
	queryPIDStartTimeFn = func(pid uint32) time.Time {
		if pid == 90001 {
			return origStart
		}
		if pid == 90002 {
			return now // reused 10s later -> treated as dead boot!
		}
		return time.Time{}
	}

	saveGuardStateLocked(updateGuardState{
		PendingTrial: &upgradeTrialState{
			Version:         "v0.5.3",
			PreviousVersion: "v0.5.2",
			StartedAt:       now,
			ActiveBoots: []trialBootEntry{
				{PID: 90001, Command: "run", StartedAt: origStart, ProcStartNano: origStart.UnixNano()},
				{PID: 90002, Command: "run", StartedAt: origStart, ProcStartNano: origStart.UnixNano()},
			},
			FailedBoots: 0,
		},
	})

	// 1. web-daemon checks trial, sees PID 90002 recycled -> FailedBoots becomes 1 and MUST be persisted!
	decision := evaluateStartupGuard([]string{"iflyterm", "web-daemon", "start"})
	if decision != guardActionTrialActive {
		t.Fatalf("expected guardActionTrialActive on 1st failed boot, got %v", decision)
	}
	st := loadGuardState()
	if st.PendingTrial == nil || st.PendingTrial.FailedBoots != 1 {
		t.Fatalf("expected web-daemon to persist FailedBoots=1, got %+v", st.PendingTrial)
	}

	// 2. Supervised parent pre-registers child PID 90003, then unregister checks work cleanly.
	registerTrialBootPID("v0.5.3", 90003, "run")
	if !isBootPIDStillActiveInTrial("v0.5.3", 90003) {
		t.Fatalf("expected pre-registered child PID 90003 to be active in PendingTrial")
	}

	// 3. Now PID 90003 dies -> next evaluateStartupGuard sees FailedBoots hit 2 -> freezes v0.5.3 and restores targetExe to LKG!
	// Set rollback guard env so test process does not os.Exit/reexec itself.
	t.Setenv(rollbackReexecGuardEnv, "1")
	decision = evaluateStartupGuard([]string{"iflyterm", "run"})
	if decision != guardActionBypassToRawShell {
		t.Fatalf("expected bypass decision when rollback guard prevents reexec, got %v", decision)
	}
	if _, frozen := isVersionFrozen("v0.5.3"); !frozen {
		t.Fatalf("expected v0.5.3 to be auto-frozen after 2 failed boots")
	}
	restoredBytes, rerr := os.ReadFile(targetExe)
	if rerr != nil || string(restoredBytes) != string(oldBytes) {
		t.Fatalf("expected targetExe to be auto-rolled back to LKG v0.5.2, err=%v got=%q", rerr, string(restoredBytes))
	}

	// 4. Clean exit & parent-late-register race immunity + healthy confirmation flow on a fresh trial.
	_ = unfreezeVersionsCLI("all")
	saveGuardStateLocked(updateGuardState{
		PendingTrial: &upgradeTrialState{
			Version:         "v0.5.3",
			PreviousVersion: "v0.5.2",
			StartedAt:       now,
		},
	})
	curPID := uint32(os.Getpid())
	// Child exits cleanly BEFORE parent calls registerTrialBootPID: parent must NOT re-insert curPID!
	unregisterCurrentBootPID()
	registerTrialBootPID("v0.5.3", curPID, "run")
	if isBootPIDStillActiveInTrial("v0.5.3", curPID) {
		t.Fatalf("parent registerTrialBootPID must not re-insert PID that already cleanly exited")
	}
	confirmCurrentVersionHealthy()
	if st := loadGuardState(); st.PendingTrial != nil {
		t.Fatalf("expected PendingTrial cleared after confirmCurrentVersionHealthy")
	}
}

func TestSteadyCrashLoopFreezeCacheInvalidationAndLockSeparation(t *testing.T) {
	_, _ = setupGuardTestEnv(t)
	steadyCrashLimit = 3
	buildVersion = "v0.5.4"

	// 1. Holding downloadLockName MUST NOT block guardLockName operations!
	dlUnlock, dlLocked := acquireUpdateLock(downloadLockName)
	if !dlLocked {
		t.Fatalf("expected downloadLockName to acquire cleanly")
	}
	defer dlUnlock()

	// Expired crashes outside crashWindow must be pruned and not trigger freeze.
	oldTime := time.Now().UTC().Add(-2 * crashWindow)
	saveGuardStateLocked(updateGuardState{
		RecentCrashes: []crashEvent{
			{Version: "v0.5.4", Command: "run", Reason: "old1", Timestamp: oldTime},
			{Version: "v0.5.4", Command: "run", Reason: "old2", Timestamp: oldTime},
		},
	})

	for i := 0; i < 2; i++ {
		_, frozen := recordRuntimeCrashAndMaybeRollback("run", "pty init failed")
		if frozen {
			t.Fatalf("should not freeze before reaching steadyCrashLimit (%d)", i+1)
		}
	}
	_, frozen := recordRuntimeCrashAndMaybeRollback("run", "pty init failed")
	if !frozen {
		t.Fatalf("expected 3rd crash within window to freeze v0.5.4 even while download.lock is held")
	}
	if _, ok := isVersionFrozen("v0.5.4"); !ok {
		t.Fatalf("expected v0.5.4 to be recorded in FrozenVersions")
	}

	// 2. Subsequent `run` invocation on frozen version with no LKG must bypass directly to raw shell.
	t.Setenv(rollbackReexecGuardEnv, "1")
	decision := evaluateStartupGuard([]string{"iflyterm", "run"})
	if decision != guardActionBypassToRawShell {
		t.Fatalf("expected guardActionBypassToRawShell when frozen with no LKG, got %v", decision)
	}

	// 3. stagedUpdateVersionForAPI cache MUST invalidate immediately on freeze & unfreeze!
	buildVersion = "v0.5.2"
	updDir := updatesDir()
	stagedPath := filepath.Join(updDir, "iflyterm-v0.5.4.exe")
	payload := []byte("frozen-v0.5.4-bin")
	_ = os.WriteFile(stagedPath, payload, 0700)
	meta := stagedUpdateMeta{
		Version:      "v0.5.4",
		BinaryPath:   stagedPath,
		BinarySHA256: sha256HexBytes(payload),
		AssetName:    "iFlyTerm-server-v0.5.4-windows-amd64.zip",
		AssetSHA256:  sha256HexBytes([]byte("zip")),
		StagedAt:     time.Now().UTC(),
	}
	raw, _ := json.Marshal(meta)
	_ = atomicWriteFile(stagedMetaPath(), raw)
	// Currently frozen -> must return "".
	if got := stagedUpdateVersionForAPI(); got != "" {
		t.Fatalf("frozen staged version must not be advertised by API, got %q", got)
	}
	// Unfreeze -> cache must invalidate and advertise v0.5.4!
	if rc := unfreezeVersionsCLI("v0.5.4"); rc != 0 {
		t.Fatalf("unfreezeVersionsCLI failed with rc=%d", rc)
	}
	if got := stagedUpdateVersionForAPI(); got != "v0.5.4" {
		t.Fatalf("expected stagedUpdateVersionForAPI to return v0.5.4 immediately after unfreeze, got %q", got)
	}
	// Freeze again -> cache must invalidate back to ""!
	unlock, ok := acquireGuardLockWithRetry(guardLockTimeout)
	if !ok {
		t.Fatal("failed to acquire guard lock")
	}
	st := loadGuardState()
	freezeVersionInState(&st, "v0.5.4", "re-frozen", time.Now().UTC())
	saveGuardStateLocked(st)
	unlock()
	if got := stagedUpdateVersionForAPI(); got != "" {
		t.Fatalf("expected stagedUpdateVersionForAPI to invalidate to empty after re-freeze, got %q", got)
	}
}

func TestSmokeTestStrictFirstLineAndUserCommandErrors(t *testing.T) {
	tmp := t.TempDir()
	badBin := filepath.Join(tmp, "corrupted.exe")
	_ = os.WriteFile(badBin, []byte("not-a-valid-executable"), 0755)
	if err := defaultSmokeTestBinary(badBin, "v0.5.3"); err == nil {
		t.Fatalf("expected non-executable file to fail defaultSmokeTestBinary")
	}

	// Nonexistent command or invalid explicit cwd must be recognized as user error (not wrapper crash).
	if !isUserCommandOrCwdError([]string{"definitely-not-a-real-binary-xyz-999"}, "", exec.ErrNotFound) {
		t.Fatalf("expected exec.ErrNotFound to be classified as user command error")
	}
	if !isUserCommandOrCwdError([]string{"cmd"}, filepath.Join(tmp, "missing-dir"), errors.New("chdir failed")) {
		t.Fatalf("expected missing explicit cwd to be classified as user error")
	}
}

func TestIsLastRollbackStale(t *testing.T) {
	cases := []struct {
		name   string
		rb     *rollbackRecord
		curVer string
		want   bool
	}{
		{name: "nil record", rb: nil, curVer: "v1.0.0", want: false},
		{name: "empty toVersion", rb: &rollbackRecord{FromVersion: "v0.9.0", ToVersion: ""}, curVer: "v1.0.0", want: false},
		{name: "empty curVer", rb: &rollbackRecord{FromVersion: "v0.9.0", ToVersion: "v0.8.9"}, curVer: "", want: false},
		{name: "exact match", rb: &rollbackRecord{ToVersion: "v0.9.0"}, curVer: "v0.9.0", want: false},
		{name: "missing v prefix matches", rb: &rollbackRecord{ToVersion: "v0.9.0"}, curVer: "0.9.0", want: false},
		{name: "uppercase V prerelease matches", rb: &rollbackRecord{ToVersion: "v0.9.0-voicebeta-f95f181"}, curVer: "V0.9.0-voicebeta-f95f181", want: false},
		{name: "prerelease vs release is stale", rb: &rollbackRecord{ToVersion: "v0.9.0-rc.1"}, curVer: "v0.9.0", want: true},
		{name: "newer version is stale", rb: &rollbackRecord{ToVersion: "v0.9.0-voicebeta-f95f181"}, curVer: "v1.0.0-voice", want: true},
		{name: "dev matches dev", rb: &rollbackRecord{ToVersion: "dev"}, curVer: "dev", want: false},
		{name: "release vs dev is stale", rb: &rollbackRecord{ToVersion: "v0.9.0"}, curVer: "dev", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isLastRollbackStale(tc.rb, tc.curVer); got != tc.want {
				t.Fatalf("isLastRollbackStale(%+v, %q) = %v, want %v", tc.rb, tc.curVer, got, tc.want)
			}
		})
	}
}

func TestStaleLastRollbackAutoClearedAndSuppressed(t *testing.T) {
	_, _ = setupGuardTestEnv(t)
	origStartedAt := guardProcessStartedAt
	t.Cleanup(func() { guardProcessStartedAt = origStartedAt })

	rollbackAt := time.Now().UTC().Add(-2 * time.Minute)
	guardProcessStartedAt = rollbackAt.Add(30 * time.Second)
	seedRollback := func() {
		saveGuardStateLocked(updateGuardState{
			FrozenVersions: map[string]frozenVersionInfo{
				"v0.9.0": {Version: "v0.9.0", Reason: "用户手动执行回退", FrozenAt: rollbackAt},
			},
			LastRollback: &rollbackRecord{
				FromVersion: "v0.9.0",
				ToVersion:   "v0.9.0-voicebeta-f95f181",
				Reason:      "用户手动执行回退",
				At:          rollbackAt,
			},
		})
	}

	// 1. Running on the rollback target version -> API still reports LastRollback and healthy check keeps it.
	seedRollback()
	buildVersion = "v0.9.0-voicebeta-f95f181"
	_, frozen, rb := serverGuardSummaryForAPI()
	if len(frozen) != 1 || frozen[0] != "v0.9.0" {
		t.Fatalf("expected v0.9.0 frozen, got %v", frozen)
	}
	if rb == nil || rb.FromVersion != "v0.9.0" || rb.ToVersion != "v0.9.0-voicebeta-f95f181" {
		t.Fatalf("expected active LastRollback while running on ToVersion, got %+v", rb)
	}
	confirmCurrentVersionHealthy()
	if st := loadGuardState(); st.LastRollback == nil {
		t.Fatalf("expected LastRollback preserved while still running on ToVersion")
	}

	// 2. P1 regression: a frozen version or a legacy process started BEFORE the rollback MUST NOT clear LastRollback.
	buildVersion = "v0.9.0"
	confirmCurrentVersionHealthy()
	if st := loadGuardState(); st.LastRollback == nil {
		t.Fatalf("frozen version must not clear LastRollback")
	}

	buildVersion = "v0.8.8"
	guardProcessStartedAt = rollbackAt.Add(-1 * time.Minute)
	confirmCurrentVersionHealthy()
	if st := loadGuardState(); st.LastRollback == nil {
		t.Fatalf("legacy process started before rollback must not clear LastRollback")
	}

	// 3. Process started AFTER rollback on a newer non-frozen version -> API suppresses stale LastRollback immediately,
	//    and confirmCurrentVersionHealthy clears LastRollback while preserving unrelated FrozenVersions / PendingTrial.
	guardProcessStartedAt = rollbackAt.Add(30 * time.Second)
	saveGuardStateLocked(updateGuardState{
		PendingTrial: &upgradeTrialState{Version: "v1.0.1", PreviousVersion: "v1.0.0-voice", StartedAt: rollbackAt},
		FrozenVersions: map[string]frozenVersionInfo{
			"v0.9.0": {Version: "v0.9.0", Reason: "用户手动执行回退", FrozenAt: rollbackAt},
		},
		LastRollback: &rollbackRecord{
			FromVersion: "v0.9.0",
			ToVersion:   "v0.9.0-voicebeta-f95f181",
			Reason:      "用户手动执行回退",
			At:          rollbackAt,
		},
	})
	buildVersion = "v1.0.0-voice"
	_, _, rb = serverGuardSummaryForAPI()
	if rb != nil {
		t.Fatalf("expected stale LastRollback suppressed on new version v1.0.0-voice, got %+v", rb)
	}
	confirmCurrentVersionHealthy()
	if st := loadGuardState(); st.LastRollback != nil || len(st.FrozenVersions) != 1 || st.PendingTrial == nil {
		t.Fatalf("expected only stale LastRollback cleared while preserving FrozenVersions & other PendingTrial, got %+v", st)
	}

	// 4. Simultaneous PendingTrial for current version + stale LastRollback -> both cleared on healthy confirmation.
	saveGuardStateLocked(updateGuardState{
		PendingTrial: &upgradeTrialState{Version: "v1.0.0-voice", PreviousVersion: "v0.9.0-voicebeta-f95f181", StartedAt: rollbackAt},
		LastRollback: &rollbackRecord{FromVersion: "v0.9.0", ToVersion: "v0.9.0-voicebeta-f95f181", At: rollbackAt},
	})
	confirmCurrentVersionHealthy()
	if st := loadGuardState(); st.PendingTrial != nil || st.LastRollback != nil {
		t.Fatalf("expected both PendingTrial and stale LastRollback cleared, got %+v", st)
	}

	// 5. `unfreeze all` and `unfreeze ""` clear both FrozenVersions and LastRollback even while still on ToVersion.
	for _, arg := range []string{"all", ""} {
		seedRollback()
		buildVersion = "v0.9.0-voicebeta-f95f181"
		if rc := unfreezeVersionsCLI(arg); rc != 0 {
			t.Fatalf("unfreeze %q failed: rc=%d", arg, rc)
		}
		if st := loadGuardState(); len(st.FrozenVersions) != 0 || st.LastRollback != nil {
			t.Fatalf("expected unfreeze %q to clear frozen & LastRollback, got %+v", arg, st)
		}
	}

	// 6. `unfreeze <from_version>` clears matching LastRollback (including when FrozenVersions is nil and without 'v' prefix).
	saveGuardStateLocked(updateGuardState{
		LastRollback: &rollbackRecord{FromVersion: "v0.9.0", ToVersion: "v0.9.0-voicebeta-f95f181", At: rollbackAt},
	})
	if rc := unfreezeVersionsCLI("0.9.0"); rc != 0 {
		t.Fatalf("unfreeze 0.9.0 failed: rc=%d", rc)
	}
	if st := loadGuardState(); st.LastRollback != nil {
		t.Fatalf("expected unfreeze 0.9.0 with nil FrozenVersions to clear matching LastRollback, got %+v", st)
	}

	// 7. Unfreezing an unrelated version or unknown version preserves LastRollback.
	saveGuardStateLocked(updateGuardState{
		FrozenVersions: map[string]frozenVersionInfo{
			"v0.9.0": {Version: "v0.9.0", Reason: "rb", FrozenAt: rollbackAt},
			"v0.9.1": {Version: "v0.9.1", Reason: "other", FrozenAt: rollbackAt},
		},
		LastRollback: &rollbackRecord{FromVersion: "v0.9.0", ToVersion: "v0.9.0-voicebeta-f95f181", At: rollbackAt},
	})
	if rc := unfreezeVersionsCLI("v0.9.1"); rc != 0 {
		t.Fatalf("unfreeze v0.9.1 failed: rc=%d", rc)
	}
	if st := loadGuardState(); st.LastRollback == nil || len(st.FrozenVersions) != 1 {
		t.Fatalf("expected unfreeze v0.9.1 to keep LastRollback and v0.9.0 freeze, got %+v", st)
	}
	if rc := unfreezeVersionsCLI("v9.9.9"); rc != 0 {
		t.Fatalf("unfreeze unknown failed: rc=%d", rc)
	}
	if st := loadGuardState(); st.LastRollback == nil {
		t.Fatalf("expected unfreeze unknown version to preserve LastRollback")
	}
}
