package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	rollbackReexecGuardEnv = "IFLYTERM_ROLLBACK_GUARD"
	guardStateFileName     = "guard.json"
	lkgMetaFileName        = "lkg.json"
	guardLockName          = "guard.lock"
	downloadLockName       = "download.lock"
	maxSmokeOutputBytes    = 64 * 1024
)

var (
	// Configurable thresholds (vars for deterministic unit testing).
	upgradeTrialCrashLimit = 2
	steadyCrashLimit       = 3
	crashWindow            = 5 * time.Minute
	trialConfirmDelay      = 5 * time.Second
	autoUpdateFreezePause  = 30 * time.Minute
	smokeTestTimeout       = 5 * time.Second
	guardLockTimeout       = 1500 * time.Millisecond

	// Test hooks.
	smokeTestBinaryFn     = defaultSmokeTestBinary
	isPIDAliveFn          = isProcessAlive
	queryPIDStartTimeFn   = queryProcessStartTime
	resolveCurrentExeFn   = resolveCurrentExecutable
	guardProcessStartedAt = time.Now().UTC()
)

type lkgBackupMeta struct {
	Version      string    `json:"version"`
	BinaryPath   string    `json:"binary_path"`
	BinarySHA256 string    `json:"binary_sha256"`
	SavedAt      time.Time `json:"saved_at"`
}

type trialBootEntry struct {
	PID           uint32    `json:"pid"`
	Command       string    `json:"command"`
	StartedAt     time.Time `json:"started_at"`
	ProcStartNano int64     `json:"proc_start_nano,omitempty"`
}

type upgradeTrialState struct {
	Version         string           `json:"version"`
	PreviousVersion string           `json:"previous_version"`
	StartedAt       time.Time        `json:"started_at"`
	ActiveBoots     []trialBootEntry `json:"active_boots,omitempty"`
	CleanExitPIDs   []uint32         `json:"clean_exit_pids,omitempty"`
	FailedBoots     int              `json:"failed_boots"`
}

type crashEvent struct {
	Version   string    `json:"version"`
	Command   string    `json:"command"`
	Reason    string    `json:"reason"`
	Timestamp time.Time `json:"timestamp"`
}

type frozenVersionInfo struct {
	Version  string    `json:"version"`
	Reason   string    `json:"reason"`
	FrozenAt time.Time `json:"frozen_at"`
}

type rollbackRecord struct {
	FromVersion string    `json:"from_version"`
	ToVersion   string    `json:"to_version"`
	Reason      string    `json:"reason"`
	At          time.Time `json:"at"`
}

type updateGuardState struct {
	PendingTrial          *upgradeTrialState           `json:"pending_trial,omitempty"`
	RecentCrashes         []crashEvent                 `json:"recent_crashes,omitempty"`
	FrozenVersions        map[string]frozenVersionInfo `json:"frozen_versions,omitempty"`
	AutoUpdatePausedUntil time.Time                    `json:"auto_update_paused_until,omitempty"`
	LastRollback          *rollbackRecord              `json:"last_rollback,omitempty"`
}

type startupGuardDecision int

const (
	guardActionNormal startupGuardDecision = iota
	guardActionTrialActive
	guardActionBypassToRawShell
)

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	remain := l.max - l.buf.Len()
	if remain > 0 {
		if len(p) > remain {
			_, _ = l.buf.Write(p[:remain])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	return l.buf.String()
}

func guardStatePathReadOnly() string {
	return filepath.Join(updatesDirReadOnly(), guardStateFileName)
}

func guardStatePath() string {
	return filepath.Join(updatesDir(), guardStateFileName)
}

func lkgMetaPathReadOnly() string {
	return filepath.Join(updatesDirReadOnly(), lkgMetaFileName)
}

func lkgMetaPath() string {
	return filepath.Join(updatesDir(), lkgMetaFileName)
}

func normalizeVersionKey(v string) string {
	s := strings.ToLower(strings.TrimSpace(v))
	if s == "" {
		return ""
	}
	if _, ok := parseSemver(s); ok {
		// Per SemVer 2.0: build metadata (+...) does not affect version precedence/identity,
		// whereas prerelease suffixes (-beta, -rc.1) MUST be preserved so freezing a beta
		// release (e.g. v1.2.1-beta) never blocks the formal v1.2.1 release.
		if plus := strings.IndexByte(s, '+'); plus >= 0 {
			s = s[:plus]
		}
		if !strings.HasPrefix(s, "v") {
			return "v" + s
		}
	}
	return s
}

func versionsMatch(a, b string) bool {
	na := normalizeVersionKey(a)
	nb := normalizeVersionKey(b)
	return na != "" && na == nb
}

func sanitizeVersionForFile(ver string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(ver) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), ".-_")
	if out == "" {
		return "unknown"
	}
	if len(out) > 24 {
		return out[:24]
	}
	return out
}

// acquireGuardLockWithRetry acquires the fast guard/install lock with bounded backoff
// so concurrent terminal tabs never silently drop crash records or PID unregistrations.
func acquireGuardLockWithRetry(timeout time.Duration) (func(), bool) {
	deadline := time.Now().Add(timeout)
	for {
		if unlock, ok := acquireUpdateLock(guardLockName); ok {
			return unlock, true
		}
		if time.Now().After(deadline) {
			return nil, false
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func loadGuardState() updateGuardState {
	var st updateGuardState
	if verifySecureUpdatesDir(updatesDirReadOnly()) != nil {
		return st
	}
	raw, err := os.ReadFile(guardStatePathReadOnly())
	if err != nil {
		return st
	}
	_ = json.Unmarshal(raw, &st)
	return st
}

func saveGuardStateLocked(st updateGuardState) {
	if len(st.FrozenVersions) == 0 {
		st.FrozenVersions = nil
	}
	if len(st.RecentCrashes) > 32 {
		st.RecentCrashes = st.RecentCrashes[len(st.RecentCrashes)-32:]
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	if err := atomicWriteFile(guardStatePath(), append(raw, '\n')); err != nil {
		fmt.Fprintf(os.Stderr, "[update] 警告: 写入 guard.json 失败: %v\n", err)
	}
}

func isVersionFrozenInState(st updateGuardState, ver string) (frozenVersionInfo, bool) {
	key := normalizeVersionKey(ver)
	if key == "" || len(st.FrozenVersions) == 0 {
		return frozenVersionInfo{}, false
	}
	info, ok := st.FrozenVersions[key]
	return info, ok
}

func isVersionFrozen(ver string) (frozenVersionInfo, bool) {
	return isVersionFrozenInState(loadGuardState(), ver)
}

func freezeVersionInState(st *updateGuardState, ver, reason string, now time.Time) bool {
	pauseUntil := now.UTC().Add(autoUpdateFreezePause)
	if pauseUntil.After(st.AutoUpdatePausedUntil) {
		st.AutoUpdatePausedUntil = pauseUntil
	}
	key := normalizeVersionKey(ver)
	if key == "" || isDevVersion(key) {
		return false
	}
	if st.FrozenVersions == nil {
		st.FrozenVersions = make(map[string]frozenVersionInfo)
	}
	st.FrozenVersions[key] = frozenVersionInfo{
		Version:  key,
		Reason:   strings.TrimSpace(reason),
		FrozenAt: now.UTC(),
	}
	return true
}

func pruneOldCrashes(events []crashEvent, now time.Time) []crashEvent {
	if len(events) == 0 {
		return nil
	}
	cutoff := now.Add(-crashWindow)
	out := make([]crashEvent, 0, len(events))
	for _, ev := range events {
		if ev.Timestamp.After(cutoff) {
			out = append(out, ev)
		}
	}
	return out
}

func countRecentCrashesForVersion(events []crashEvent, ver string, now time.Time) int {
	cutoff := now.Add(-crashWindow)
	n := 0
	for _, ev := range events {
		if ev.Timestamp.After(cutoff) && versionsMatch(ev.Version, ver) {
			n++
		}
	}
	return n
}

func isTrackedBootAlive(b trialBootEntry) bool {
	if b.PID == 0 || !isPIDAliveFn(b.PID) {
		return false
	}
	if b.ProcStartNano > 0 {
		curStart := queryPIDStartTimeFn(b.PID)
		if !curStart.IsZero() {
			diff := curStart.UnixNano() - b.ProcStartNano
			if diff < 0 {
				diff = -diff
			}
			// Tolerance of 2s handles clock granularity while catching recycled PIDs.
			if diff > int64(2*time.Second) {
				return false
			}
		}
	}
	return true
}

func newTrialBootEntry(pid uint32, cmdName string, now time.Time) trialBootEntry {
	var startNano int64
	if st := queryPIDStartTimeFn(pid); !st.IsZero() {
		startNano = st.UnixNano()
	}
	return trialBootEntry{
		PID:           pid,
		Command:       cmdName,
		StartedAt:     now,
		ProcStartNano: startNano,
	}
}

func loadLKGMeta() (lkgBackupMeta, bool) {
	var meta lkgBackupMeta
	if verifySecureUpdatesDir(updatesDirReadOnly()) != nil {
		return meta, false
	}
	raw, err := os.ReadFile(lkgMetaPathReadOnly())
	if err != nil {
		return meta, false
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return meta, false
	}
	if strings.TrimSpace(meta.Version) == "" || meta.BinaryPath == "" || !isValidHexSHA256(meta.BinarySHA256) {
		return meta, false
	}
	return meta, true
}

func verifyLKGBinary(meta lkgBackupMeta) bool {
	if strings.TrimSpace(meta.Version) == "" || meta.BinaryPath == "" || !isValidHexSHA256(meta.BinarySHA256) {
		return false
	}
	updDir := updatesDirReadOnly()
	if verifySecureUpdatesDir(updDir) != nil {
		return false
	}
	if !isDirectChildOfDir(meta.BinaryPath, updDir) {
		return false
	}
	fi, err := os.Lstat(meta.BinaryPath)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > maxExtractedBinarySize {
		return false
	}
	got, err := sha256File(meta.BinaryPath)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(got)), []byte(strings.ToLower(meta.BinarySHA256))) == 1
}

// backupCurrentAsLKGLocked saves a SHA-256 verified, versioned copy of targetExe as Last Known Good
// inside updatesDir() before installing a newer binary. Because each LKG binary uses a distinct
// version+sha8 filename and lkg.json is swapped atomically before pruning older files, an interrupted
// write never destroys the previously verified LKG. Caller MUST hold guardLockName.
func backupCurrentAsLKGLocked(targetExe, curVer, nextVer string) error {
	st := loadGuardState()
	// Never overwrite a known-good backup with the same version (--force reinstall), a frozen version,
	// or an unconfirmed trial version.
	if nextVer != "" && versionsMatch(curVer, nextVer) {
		return nil
	}
	if _, frozen := isVersionFrozenInState(st, curVer); frozen {
		return nil
	}
	if st.PendingTrial != nil && versionsMatch(st.PendingTrial.Version, curVer) {
		return nil
	}

	updDir := updatesDir()
	if err := verifySecureUpdatesDir(updDir); err != nil {
		return err
	}

	in, err := os.Open(targetExe)
	if err != nil {
		return err
	}
	defer in.Close()

	tmpFile, err := os.CreateTemp(updDir, ".lkg-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Chmod(0700)

	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmpFile, h), io.LimitReader(in, maxExtractedBinarySize+1))
	syncErr := tmpFile.Sync()
	closeErr := tmpFile.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil || n == 0 || n > maxExtractedBinarySize {
		_ = os.Remove(tmpPath)
		if copyErr != nil {
			return copyErr
		}
		if syncErr != nil {
			return syncErr
		}
		if closeErr != nil {
			return closeErr
		}
		return errors.New("备份当前版本二进制体积异常")
	}

	sumHex := hex.EncodeToString(h.Sum(nil))
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	lkgBinName := fmt.Sprintf("lkg-iflyterm-%s-%s%s", sanitizeVersionForFile(curVer), sumHex[:8], ext)
	lkgBinPath := filepath.Join(updDir, lkgBinName)

	prevLKG, hadPrev := loadLKGMeta()

	if err := renameWithRetry(tmpPath, lkgBinPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	meta := lkgBackupMeta{
		Version:      curVer,
		BinaryPath:   lkgBinPath,
		BinarySHA256: sumHex,
		SavedAt:      time.Now().UTC(),
	}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		_ = os.Remove(lkgBinPath)
		return err
	}
	if err := atomicWriteFile(lkgMetaPath(), append(raw, '\n')); err != nil {
		_ = os.Remove(lkgBinPath)
		return err
	}

	// Only remove older LKG binaries AFTER lkg.json atomically points to the new backup.
	if hadPrev && prevLKG.BinaryPath != "" && !sameCleanDir(prevLKG.BinaryPath, lkgBinPath) && isDirectChildOfDir(prevLKG.BinaryPath, updDir) {
		_ = os.Remove(prevLKG.BinaryPath)
	}
	if entries, rerr := os.ReadDir(updDir); rerr == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasPrefix(name, "lkg-iflyterm") && !strings.EqualFold(name, lkgBinName) {
				_ = os.Remove(filepath.Join(updDir, name))
			}
		}
	}
	return nil
}

// defaultSmokeTestBinary runs `<binPath> --version` in a guarded, windowless, output-bounded
// subprocess and strictly checks the first output line for brand identity and exact version token.
func defaultSmokeTestBinary(binPath, expectedVersion string) error {
	ctx, cancel := context.WithTimeout(context.Background(), smokeTestTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, binPath, "--version")
	configureSmokeTestCmd(cmd)
	env := envWithSetVar(os.Environ(), updateReexecGuardEnv, "1")
	env = envWithSetVar(env, rollbackReexecGuardEnv, "1")
	cmd.Env = env

	outBuf := &limitedBuffer{max: maxSmokeOutputBytes}
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf

	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("新版本启动自检超时 (%v)", smokeTestTimeout)
		}
		msg := strings.TrimSpace(outBuf.String())
		if msg != "" {
			return fmt.Errorf("新版本启动自检失败 (%v): %s", err, msg)
		}
		return fmt.Errorf("新版本启动自检失败: %w", err)
	}

	text := strings.TrimSpace(outBuf.String())
	firstLine := text
	if idx := strings.IndexAny(firstLine, "\r\n"); idx >= 0 {
		firstLine = strings.TrimSpace(firstLine[:idx])
	}
	lowLine := strings.ToLower(firstLine)
	if !strings.Contains(lowLine, "iflyterm") && !strings.Contains(lowLine, "wt-mirror") && !strings.Contains(lowLine, "tailterm") {
		return fmt.Errorf("新版本自检输出异常: %q", firstLine)
	}
	if expectedVersion != "" && !isDevVersion(expectedVersion) {
		matched := false
		for _, tok := range strings.Fields(firstLine) {
			cleaned := strings.Trim(tok, "(),[]")
			if versionsMatch(cleaned, expectedVersion) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("新版本自检版本号不匹配（期望 %s，实际首行 %q）", expectedVersion, firstLine)
		}
	}
	return nil
}

// installWithSafetyNetLocked performs TOCTOU-free verification + smoke test + Fail-Closed LKG backup
// + atomic install + PendingTrial arming. Caller MUST hold guardLockName.
func installWithSafetyNetLocked(targetExe, stagedBin, expectedSHA, fromVer, toVer string) error {
	if err := verifySecureUpdatesDir(updatesDir()); err != nil {
		return err
	}
	if !isDirectChildOfDir(stagedBin, updatesDirReadOnly()) {
		return errors.New("拒绝安装非 updates 目录下的二进制文件")
	}

	// 1. Copy stagedBin into targetDir temp file while verifying SHA-256 (eliminating TOCTOU).
	tmpPath, err := copyVerifiedBinaryToTemp(stagedBin, expectedSHA, filepath.Dir(targetExe))
	if err != nil {
		return err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	// 2. Smoke test the verified immutable temp copy BEFORE touching targetExe.
	if err := smokeTestBinaryFn(tmpPath, toVer); err != nil {
		return err
	}

	// 3. Fail-Closed LKG backup: never overwrite targetExe without a verified, usable rollback fallback.
	if err := backupCurrentAsLKGLocked(targetExe, fromVer, toVer); err != nil {
		stNow := loadGuardState()
		lkg, ok := loadLKGMeta()
		_, lkgFrozen := isVersionFrozenInState(stNow, lkg.Version)
		if !ok || !verifyLKGBinary(lkg) || versionsMatch(lkg.Version, toVer) || lkgFrozen {
			return fmt.Errorf("备份当前稳定版本 (%s) 失败，已中止升级以防无法回退: %w", fromVer, err)
		}
		fmt.Fprintf(os.Stderr, "[update] 警告: 刷新 LKG 备份失败 (%v)，继续保留已有稳定备份 %s。\n", err, lkg.Version)
	}

	// 4. Atomically swap verified temp binary over targetExe.
	if err := swapTempBinaryOverTarget(tmpPath, targetExe); err != nil {
		return err
	}
	cleanupTmp = false

	now := time.Now().UTC()
	st := loadGuardState()
	st.PendingTrial = &upgradeTrialState{
		Version:         toVer,
		PreviousVersion: fromVer,
		StartedAt:       now,
		FailedBoots:     0,
	}
	saveGuardStateLocked(st)
	clearStagedUpdateLocked()
	return nil
}

// rollbackToLKGLocked restores targetExe from the verified LKG backup (TOCTOU-free).
// Caller MUST hold guardLockName.
func rollbackToLKGLocked(targetExe, fromVer, reason string, freezeBad bool) (string, error) {
	now := time.Now().UTC()
	st := loadGuardState()
	if freezeBad {
		freezeVersionInState(&st, fromVer, reason, now)
	}

	lkg, ok := loadLKGMeta()
	if !ok || !verifyLKGBinary(lkg) {
		st.PendingTrial = nil
		saveGuardStateLocked(st)
		return "", errors.New("未找到已校验的上一个稳定版本备份 (LKG)")
	}
	if freezeBad && versionsMatch(lkg.Version, fromVer) {
		st.PendingTrial = nil
		saveGuardStateLocked(st)
		return "", fmt.Errorf("备份版本与当前异常版本相同 (%s)，跳过回退", lkg.Version)
	}
	if info, frozen := isVersionFrozenInState(st, lkg.Version); frozen {
		st.PendingTrial = nil
		saveGuardStateLocked(st)
		return "", fmt.Errorf("备份版本 %s 已被冻结 (%s)，跳过回退", lkg.Version, info.Reason)
	}

	tmpPath, err := copyVerifiedBinaryToTemp(lkg.BinaryPath, lkg.BinarySHA256, filepath.Dir(targetExe))
	if err != nil {
		saveGuardStateLocked(st)
		return "", fmt.Errorf("准备 LKG 备份失败: %w", err)
	}
	if err := smokeTestBinaryFn(tmpPath, lkg.Version); err != nil {
		_ = os.Remove(tmpPath)
		st.PendingTrial = nil
		saveGuardStateLocked(st)
		return "", fmt.Errorf("LKG 备份自检未通过: %w", err)
	}
	if err := swapTempBinaryOverTarget(tmpPath, targetExe); err != nil {
		_ = os.Remove(tmpPath)
		saveGuardStateLocked(st)
		return "", err
	}

	clearStagedUpdateLocked()
	st.PendingTrial = nil
	st.LastRollback = &rollbackRecord{
		FromVersion: fromVer,
		ToVersion:   lkg.Version,
		Reason:      strings.TrimSpace(reason),
		At:          now,
	}
	saveGuardStateLocked(st)
	return lkg.Version, nil
}

// rollbackAndFreezeNow acquires the guard lock (with retry), freezes badVersion, and rolls back targetExe to LKG.
func rollbackAndFreezeNow(targetExe, badVersion, reason string) (string, error) {
	unlock, locked := acquireGuardLockWithRetry(guardLockTimeout)
	if !locked {
		return "", errors.New("无法获取升级守护锁以执行自动回退")
	}
	defer unlock()
	return rollbackToLKGLocked(targetExe, badVersion, reason, true)
}

// registerTrialBootPID pre-registers a newly spawned trial child's PID from the supervised parent
// so even pre-main crashes (init panic, missing DLL, AV kill, SIGSEGV) leave an auditable record.
func registerTrialBootPID(ver string, pid uint32, cmdName string) {
	if pid == 0 || !shouldTrackTrialBootOnCommand(cmdName) {
		return
	}
	unlock, locked := acquireGuardLockWithRetry(guardLockTimeout)
	if !locked {
		return
	}
	defer unlock()

	st := loadGuardState()
	if st.PendingTrial == nil || !versionsMatch(st.PendingTrial.Version, ver) {
		return
	}
	for _, cleanPID := range st.PendingTrial.CleanExitPIDs {
		if cleanPID == pid {
			// Child already exited cleanly before parent acquired guard.lock: never re-insert!
			return
		}
	}
	for _, b := range st.PendingTrial.ActiveBoots {
		if b.PID == pid {
			return
		}
	}
	if len(st.PendingTrial.ActiveBoots) >= 16 {
		st.PendingTrial.ActiveBoots = st.PendingTrial.ActiveBoots[len(st.PendingTrial.ActiveBoots)-15:]
	}
	st.PendingTrial.ActiveBoots = append(st.PendingTrial.ActiveBoots, newTrialBootEntry(pid, cmdName, time.Now().UTC()))
	saveGuardStateLocked(st)
}

// isBootPIDStillActiveInTrial reports whether pid is still listed in PendingTrial.ActiveBoots
// (meaning the child exited abruptly without unregistering cleanly or confirming healthy).
func isBootPIDStillActiveInTrial(ver string, pid uint32) bool {
	if pid == 0 {
		return false
	}
	st := loadGuardState()
	if st.PendingTrial == nil || !versionsMatch(st.PendingTrial.Version, ver) {
		return false
	}
	for _, b := range st.PendingTrial.ActiveBoots {
		if b.PID == pid {
			return true
		}
	}
	return false
}

func shouldCheckGuardOnCommand(cmd string) bool {
	switch strings.ToLower(strings.TrimSpace(cmd)) {
	case "run", "web", "web-daemon":
		return true
	default:
		return false
	}
}

func shouldTrackTrialBootOnCommand(cmd string) bool {
	switch strings.ToLower(strings.TrimSpace(cmd)) {
	case "run", "web":
		return true
	default:
		return false
	}
}

// evaluateStartupGuard runs at CLI startup before auto-update and subcommand dispatch.
// Fast-path when healthy is a single Stat (or lock-free read).
// When a newly upgraded version repeatedly crashes or a steady version hits the crash-loop
// breaker, it automatically freezes the bad version, rolls back to LKG, and re-execs (or
// signals runMirror to bypass directly to the raw shell so terminals never become unusable).
func evaluateStartupGuard(args []string) startupGuardDecision {
	reexecedFromRollback := false
	if os.Getenv(rollbackReexecGuardEnv) == "1" {
		reexecedFromRollback = true
		_ = os.Unsetenv(rollbackReexecGuardEnv)
	}
	if len(args) < 2 || !shouldCheckGuardOnCommand(args[1]) {
		return guardActionNormal
	}

	// Fast path: zero lock overhead when no guard state exists or updatesDir is untrusted.
	if _, err := os.Stat(guardStatePathReadOnly()); err != nil {
		return guardActionNormal
	}
	if verifySecureUpdatesDir(updatesDirReadOnly()) != nil {
		return guardActionNormal
	}

	cmdName := strings.ToLower(strings.TrimSpace(args[1]))
	curVer := currentVersion()
	now := time.Now().UTC()

	// Lock-free pre-check: if there's no active trial for us, we're not frozen, and no recent crashes, skip lock.
	quickSt := loadGuardState()
	hasTrialForUs := quickSt.PendingTrial != nil && versionsMatch(quickSt.PendingTrial.Version, curVer)
	_, curFrozen := isVersionFrozenInState(quickSt, curVer)
	recentForUs := countRecentCrashesForVersion(quickSt.RecentCrashes, curVer, now)
	if !hasTrialForUs && !curFrozen && recentForUs < steadyCrashLimit {
		return guardActionNormal
	}

	unlock, locked := acquireGuardLockWithRetry(guardLockTimeout)
	if !locked {
		if curFrozen && cmdName == "run" {
			return guardActionBypassToRawShell
		}
		return guardActionNormal
	}

	st := loadGuardState()
	st.RecentCrashes = pruneOldCrashes(st.RecentCrashes, now)
	curPID := uint32(os.Getpid())

	triggerRollbackReason := ""
	stateDirty := false

	// 1. Check active upgrade trial for current version (never auto-promote on wall-clock age alone).
	if st.PendingTrial != nil && versionsMatch(st.PendingTrial.Version, curVer) {
		kept := make([]trialBootEntry, 0, len(st.PendingTrial.ActiveBoots)+1)
		alreadyTrackedSelf := false
		for _, b := range st.PendingTrial.ActiveBoots {
			if b.PID == 0 {
				stateDirty = true
				continue
			}
			if b.PID == curPID {
				alreadyTrackedSelf = true
				kept = append(kept, b)
				continue
			}
			if isTrackedBootAlive(b) {
				kept = append(kept, b)
			} else {
				st.PendingTrial.FailedBoots++
				stateDirty = true
			}
		}
		st.PendingTrial.ActiveBoots = kept

		if st.PendingTrial.FailedBoots >= upgradeTrialCrashLimit {
			triggerRollbackReason = fmt.Sprintf("升级试运行连续启动异常 (%d 次)", st.PendingTrial.FailedBoots)
		} else {
			if shouldTrackTrialBootOnCommand(cmdName) && !alreadyTrackedSelf {
				if len(st.PendingTrial.ActiveBoots) >= 16 {
					st.PendingTrial.ActiveBoots = st.PendingTrial.ActiveBoots[len(st.PendingTrial.ActiveBoots)-15:]
				}
				st.PendingTrial.ActiveBoots = append(st.PendingTrial.ActiveBoots, newTrialBootEntry(curPID, cmdName, now))
				stateDirty = true
			}
			if stateDirty {
				saveGuardStateLocked(st)
			}
		}
	}

	// 2. Check frozen version or steady crash-loop threshold.
	if triggerRollbackReason == "" {
		if info, frozen := isVersionFrozenInState(st, curVer); frozen {
			triggerRollbackReason = fmt.Sprintf("版本 %s 已被冻结 (%s)", curVer, info.Reason)
		} else if n := countRecentCrashesForVersion(st.RecentCrashes, curVer, now); n >= steadyCrashLimit {
			triggerRollbackReason = fmt.Sprintf("%v 内连续异常退出 %d 次，触发熔断保护", crashWindow, n)
		}
	}

	if triggerRollbackReason == "" {
		inTrial := st.PendingTrial != nil && versionsMatch(st.PendingTrial.Version, curVer)
		unlock()
		if inTrial {
			return guardActionTrialActive
		}
		return guardActionNormal
	}

	// 3. Auto-freeze + attempt auto-rollback to LKG.
	targetExe, exeErr := resolveCurrentExeFn()
	var rolledTo string
	var rbErr error
	if exeErr == nil {
		rolledTo, rbErr = rollbackToLKGLocked(targetExe, curVer, triggerRollbackReason, true)
	} else {
		freezeVersionInState(&st, curVer, triggerRollbackReason, now)
		st.PendingTrial = nil
		saveGuardStateLocked(st)
		rbErr = exeErr
	}
	unlock()

	if rbErr == nil && rolledTo != "" {
		fmt.Fprintf(os.Stderr, "[iFlyTerm] 检测到版本 %s 异常（%s），已主动冻结该版本并自动回退至稳定版本 %s。\n", curVer, triggerRollbackReason, rolledTo)
		if !reexecedFromRollback {
			if code, ok := reexecBinaryWithGuard(targetExe, args, rollbackReexecGuardEnv); ok {
				os.Exit(code)
			}
		}
	} else {
		fmt.Fprintf(os.Stderr, "[iFlyTerm] 版本 %s 已触发冻结保护（%s），且无法自动回退 (%v)。\n", curVer, triggerRollbackReason, rbErr)
	}

	if cmdName == "run" {
		return guardActionBypassToRawShell
	}
	return guardActionNormal
}

func isLastRollbackStale(rb *rollbackRecord, curVer string) bool {
	if rb == nil {
		return false
	}
	toVer := strings.TrimSpace(rb.ToVersion)
	curVer = strings.TrimSpace(curVer)
	if toVer == "" || curVer == "" {
		return false
	}
	return !versionsMatch(curVer, toVer)
}

func shouldClearStaleLastRollback(st updateGuardState, curVer string) bool {
	if !isLastRollbackStale(st.LastRollback, curVer) {
		return false
	}
	if _, frozen := isVersionFrozenInState(st, curVer); frozen {
		return false
	}
	// Never let a pre-rollback legacy process (e.g., an already-open terminal tab)
	// clear a rollback record that occurred after that process started.
	if !st.LastRollback.At.IsZero() && guardProcessStartedAt.Before(st.LastRollback.At) {
		return false
	}
	return true
}

// confirmCurrentVersionHealthy marks the current version as healthy, clearing any PendingTrial
// for currentVersion(), pruning stale LastRollback records from earlier versions, and cleaning
// leftover Windows `.old.*` files.
func confirmCurrentVersionHealthy() {
	if _, err := os.Stat(guardStatePathReadOnly()); err != nil {
		return
	}
	curVer := currentVersion()
	quickSt := loadGuardState()
	if _, frozen := isVersionFrozenInState(quickSt, curVer); frozen {
		return
	}
	hasTrial := quickSt.PendingTrial != nil && versionsMatch(quickSt.PendingTrial.Version, curVer)
	staleRollback := shouldClearStaleLastRollback(quickSt, curVer)
	if !hasTrial && !staleRollback {
		return
	}
	unlock, locked := acquireGuardLockWithRetry(guardLockTimeout)
	if !locked {
		return
	}
	defer unlock()

	st := loadGuardState()
	if _, frozen := isVersionFrozenInState(st, curVer); frozen {
		return
	}
	changed := false
	trialCleared := false
	if st.PendingTrial != nil && versionsMatch(st.PendingTrial.Version, curVer) {
		st.PendingTrial = nil
		changed = true
		trialCleared = true
	}
	if shouldClearStaleLastRollback(st, curVer) {
		st.LastRollback = nil
		changed = true
	}
	if changed {
		saveGuardStateLocked(st)
		if trialCleared && runtime.GOOS == "windows" {
			if targetExe, err := resolveCurrentExeFn(); err == nil {
				cleanupOldBackupBinaries(targetExe)
			}
		}
	}
}

// unregisterCurrentBootPID removes the current process from PendingTrial.ActiveBoots on
// clean/expected exit so normal short-lived shell sessions are never miscounted as crashes.
func unregisterCurrentBootPID() {
	if _, err := os.Stat(guardStatePathReadOnly()); err != nil {
		return
	}
	curVer := currentVersion()
	quickSt := loadGuardState()
	if quickSt.PendingTrial == nil || !versionsMatch(quickSt.PendingTrial.Version, curVer) {
		return
	}
	unlock, locked := acquireGuardLockWithRetry(guardLockTimeout)
	if !locked {
		return
	}
	defer unlock()

	st := loadGuardState()
	if st.PendingTrial == nil || !versionsMatch(st.PendingTrial.Version, curVer) {
		return
	}
	curPID := uint32(os.Getpid())
	kept := make([]trialBootEntry, 0, len(st.PendingTrial.ActiveBoots))
	for _, b := range st.PendingTrial.ActiveBoots {
		if b.PID == curPID {
			continue
		}
		kept = append(kept, b)
	}
	st.PendingTrial.ActiveBoots = kept
	alreadyClean := false
	for _, p := range st.PendingTrial.CleanExitPIDs {
		if p == curPID {
			alreadyClean = true
			break
		}
	}
	if !alreadyClean {
		if len(st.PendingTrial.CleanExitPIDs) >= 16 {
			st.PendingTrial.CleanExitPIDs = st.PendingTrial.CleanExitPIDs[len(st.PendingTrial.CleanExitPIDs)-15:]
		}
		st.PendingTrial.CleanExitPIDs = append(st.PendingTrial.CleanExitPIDs, curPID)
	}
	saveGuardStateLocked(st)
}

// recordRuntimeCrashAndMaybeRollback logs an explicit wrapper crash (panic, PTY init failure,
// broker init failure, web serve failure). If the trial limit or steady crash-loop threshold
// is reached, it immediately freezes currentVersion() and rolls back targetExe to LKG so the
// very next terminal tab opens cleanly on the last known-good version.
func recordRuntimeCrashAndMaybeRollback(cmdName, reason string) (rolledBackTo string, frozenNow bool) {
	unlock, locked := acquireGuardLockWithRetry(guardLockTimeout)
	if !locked {
		return "", false
	}
	defer unlock()

	now := time.Now().UTC()
	curVer := currentVersion()
	curPID := uint32(os.Getpid())

	st := loadGuardState()
	st.RecentCrashes = pruneOldCrashes(st.RecentCrashes, now)
	st.RecentCrashes = append(st.RecentCrashes, crashEvent{
		Version:   curVer,
		Command:   cmdName,
		Reason:    strings.TrimSpace(reason),
		Timestamp: now,
	})

	shouldRollback := false
	rollbackReason := reason

	if st.PendingTrial != nil && versionsMatch(st.PendingTrial.Version, curVer) {
		kept := make([]trialBootEntry, 0, len(st.PendingTrial.ActiveBoots))
		for _, b := range st.PendingTrial.ActiveBoots {
			if b.PID != curPID {
				kept = append(kept, b)
			}
		}
		st.PendingTrial.ActiveBoots = kept
		st.PendingTrial.FailedBoots++
		if st.PendingTrial.FailedBoots >= upgradeTrialCrashLimit {
			shouldRollback = true
			rollbackReason = fmt.Sprintf("升级试运行异常 (%d 次): %s", st.PendingTrial.FailedBoots, reason)
		}
	}

	if !shouldRollback {
		if n := countRecentCrashesForVersion(st.RecentCrashes, curVer, now); n >= steadyCrashLimit {
			shouldRollback = true
			rollbackReason = fmt.Sprintf("%v 内连续崩溃 %d 次: %s", crashWindow, n, reason)
		}
	}

	saveGuardStateLocked(st)
	if !shouldRollback {
		return "", false
	}

	targetExe, err := resolveCurrentExeFn()
	if err != nil {
		didFreeze := freezeVersionInState(&st, curVer, rollbackReason, now)
		st.PendingTrial = nil
		saveGuardStateLocked(st)
		return "", didFreeze
	}
	toVer, rbErr := rollbackToLKGLocked(targetExe, curVer, rollbackReason, true)
	didFreeze := !isDevVersion(curVer)
	if rbErr != nil {
		return "", didFreeze
	}
	return toVer, didFreeze
}

// execRawShellPassthrough launches the underlying shell directly without ConPTY/mirror wrapping,
// ensuring users always have a usable terminal even if the wrapper itself hits an unrecoverable error.
func execRawShellPassthrough(cmdArgs []string, cwd string) int {
	if len(cmdArgs) == 0 {
		cmdArgs = defaultShellCmd()
	}
	return execRawShellPassthroughPlatform(cmdArgs, cwd)
}

func isUserCommandOrCwdError(cmdArgs []string, explicitCwd string, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	if explicitCwd != "" {
		if fi, serr := os.Stat(explicitCwd); serr != nil || !fi.IsDir() {
			return true
		}
	}
	if len(cmdArgs) > 0 && strings.TrimSpace(cmdArgs[0]) != "" {
		if _, lerr := exec.LookPath(cmdArgs[0]); lerr != nil {
			return true
		}
	}
	return false
}

func unfreezeVersionsCLI(target string) int {
	unlock, locked := acquireGuardLockWithRetry(guardLockTimeout)
	if !locked {
		fmt.Fprintln(os.Stderr, "另一个升级任务正在进行中，请稍后再试。")
		return 1
	}
	defer unlock()

	st := loadGuardState()
	target = strings.TrimSpace(target)
	if target == "" || strings.EqualFold(target, "all") {
		count := len(st.FrozenVersions)
		hadRollback := st.LastRollback != nil
		st.FrozenVersions = nil
		st.AutoUpdatePausedUntil = time.Time{}
		st.RecentCrashes = nil
		st.LastRollback = nil
		saveGuardStateLocked(st)
		if hadRollback {
			fmt.Printf("已解除全部版本冻结（共 %d 个版本）、清除历史回退记录并恢复自动更新。\n", count)
		} else {
			fmt.Printf("已解除全部版本冻结（共 %d 个版本）并恢复自动更新。\n", count)
		}
		return 0
	}
	key := normalizeVersionKey(target)
	_, wasFrozen := st.FrozenVersions[key]
	clearMatchedRollback := st.LastRollback != nil && versionsMatch(st.LastRollback.FromVersion, key)
	if !wasFrozen && !clearMatchedRollback {
		fmt.Printf("版本 %s 当前未被冻结。\n", target)
		return 0
	}
	if wasFrozen {
		delete(st.FrozenVersions, key)
		st.AutoUpdatePausedUntil = time.Time{}
	}
	if clearMatchedRollback {
		st.LastRollback = nil
	}
	saveGuardStateLocked(st)
	if wasFrozen && clearMatchedRollback {
		fmt.Printf("已解除版本 %s 的冻结状态并清除历史回退记录。\n", key)
	} else if wasFrozen {
		fmt.Printf("已解除版本 %s 的冻结状态。\n", key)
	} else {
		fmt.Printf("已清除版本 %s 的历史回退记录。\n", key)
	}
	return 0
}

// serverGuardSummaryForAPI returns lightweight read-only rollback/freeze health fields
// for /api/agy/conversations without holding any locks or hashing binaries on every poll.
func serverGuardSummaryForAPI() (lkgVer string, frozenVers []string, lastRollback *rollbackRecord) {
	if lkg, ok := loadLKGMeta(); ok && isDirectChildOfDir(lkg.BinaryPath, updatesDirReadOnly()) {
		if fi, err := os.Lstat(lkg.BinaryPath); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			lkgVer = lkg.Version
		}
	}
	st := loadGuardState()
	if len(st.FrozenVersions) > 0 {
		frozenVers = make([]string, 0, len(st.FrozenVersions))
		for k := range st.FrozenVersions {
			frozenVers = append(frozenVers, k)
		}
		sort.Strings(frozenVers)
	}
	if st.LastRollback != nil && !isLastRollbackStale(st.LastRollback, currentVersion()) {
		cp := *st.LastRollback
		lastRollback = &cp
	}
	return lkgVer, frozenVers, lastRollback
}

func runRollbackCLI(args []string) int {
	noRestart := false
	freezeCurrent := true
	for _, a := range args {
		switch a {
		case "--no-restart":
			noRestart = true
		case "--no-freeze":
			freezeCurrent = false
		case "-h", "--help":
			fmt.Println(`用法: iflyterm rollback [选项]

将服务端二进制回退到升级前自动备份的上一个稳定版本 (LKG)。

选项:
  --no-restart   回退后不自动重启运行中的 web 守护进程
  --no-freeze    回退后不冻结当前版本（默认冻结当前版本防止自动升级再次切回）`)
			return 0
		default:
			fmt.Fprintf(os.Stderr, "未知选项: %s\n", a)
			return 2
		}
	}

	targetExe, err := resolveCurrentExeFn()
	if err != nil {
		fmt.Fprintf(os.Stderr, "无法定位当前可执行文件: %v\n", err)
		return 1
	}
	unlock, locked := acquireGuardLockWithRetry(guardLockTimeout)
	if !locked {
		fmt.Fprintln(os.Stderr, "另一个升级任务正在进行中，请稍后再试。")
		return 1
	}
	curVer := currentVersion()
	rolledTo, err := rollbackToLKGLocked(targetExe, curVer, "用户手动执行回退", freezeCurrent)
	unlock()
	if err != nil {
		fmt.Fprintf(os.Stderr, "回退失败: %v\n", err)
		return 1
	}
	fmt.Printf("已回退可执行文件: %s (%s -> %s)\n", targetExe, curVer, rolledTo)
	if freezeCurrent && !isDevVersion(curVer) {
		fmt.Printf("已自动冻结版本 %s（如需重新升级到该版本，请使用 iflyterm upgrade --unfreeze %s 或 --force）。\n", curVer, curVer)
	}
	if !noRestart {
		_, _, _, _ = restartWebDaemonIfRunningForVersion(targetExe, rolledTo)
	}
	fmt.Printf("回退完成: %s -> %s\n", curVer, rolledTo)
	return 0
}
