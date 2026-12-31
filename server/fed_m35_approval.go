package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"wt-mirror/internal/relayproto"
)

const (
	fedApprovalHashDomain      = "iflyterm-fed-approval-v1"
	fedApprovalPendingTTL      = 180 * time.Second
	fedApprovalTicketTTL       = 120 * time.Second
	fedApprovalHookHTTPTimeout = 250 * time.Millisecond
	fedApprovalMaxPending      = 128
	fedApprovalPreviewMaxRunes = 160
	fedMobilePairTTL           = 180 * time.Second
)

// FedPendingApproval represents a pending manual approval request raised when a
// controlled_task active_fed_turn attempts a non-whitelisted Shell command (M3.5 Phase 1).
type FedPendingApproval struct {
	ApprovalID     string `json:"approval_id"`
	WTPID          uint32 `json:"wt_pid"`
	ReqID          string `json:"req_id"`
	FromHostHandle string `json:"from_host_handle,omitempty"`
	ToolName       string `json:"tool_name"`
	CommandPreview string `json:"command_preview"`
	ActionHash     string `json:"action_hash"`
	CreatedAtMs    int64  `json:"created_at_ms"`
	ExpiresAtMs    int64  `json:"expires_at_ms"`
}

// FedApprovalTicket is a single-use, action_hash-bound disk ticket written atomically
// under withRelayStoreLock when the host owner approves a pending command (M3.5 Phase 2).
type FedApprovalTicket struct {
	ApprovalID  string `json:"approval_id"`
	WTPID       uint32 `json:"wt_pid"`
	ReqID       string `json:"req_id"`
	ActionHash  string `json:"action_hash"`
	CreatedAtMs int64  `json:"created_at_ms"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
	Used        bool   `json:"used"`
}

// canonicalFedApprovalCwd normalizes cwd deterministically across hook and daemon processes.
func canonicalFedApprovalCwd(cwd string) string {
	c := strings.TrimSpace(cwd)
	if c == "" {
		return ""
	}
	return normalizeSlashCleanLower(resolvePathWithAncestorSymlinks(c, ""))
}

// canonicalFedApprovalTarget returns exact command text for Shell tools, or sorted
// canonical target paths joined by '\n' when no command text is present.
func canonicalFedApprovalTarget(command string, targetPaths []string, cwd string) string {
	if command != "" {
		return command
	}
	if len(targetPaths) == 0 {
		return ""
	}
	norm := make([]string, 0, len(targetPaths))
	for _, p := range targetPaths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		norm = append(norm, normalizeSlashCleanLower(resolvePathWithAncestorSymlinks(p, cwd)))
	}
	sort.Strings(norm)
	return strings.Join(norm, "\n")
}

// ComputeFedApprovalActionHash computes the canonical 64-char lowercase hex SHA-256 digest:
//
//	sha256("iflyterm-fed-approval-v1\x00" + reqID + "\x00" + wtPID + "\x00" + normTool + "\x00" + canonicalCwd + "\x00" + exactCommandOrSortedTargetPaths)
func ComputeFedApprovalActionHash(reqID string, wtPID uint32, normTool, canonicalCwd, exactCommandOrSortedTargetPaths string) string {
	h := sha256.New()
	h.Write([]byte(fedApprovalHashDomain))
	h.Write([]byte{0})
	h.Write([]byte(reqID))
	h.Write([]byte{0})
	h.Write([]byte(strconv.FormatUint(uint64(wtPID), 10)))
	h.Write([]byte{0})
	h.Write([]byte(normTool))
	h.Write([]byte{0})
	h.Write([]byte(canonicalCwd))
	h.Write([]byte{0})
	h.Write([]byte(exactCommandOrSortedTargetPaths))
	return hex.EncodeToString(h.Sum(nil))
}

func fedApprovalTicketFilePath(stateDir string, wtPID uint32, actionHash string) string {
	if strings.TrimSpace(stateDir) == "" {
		stateDir = stateRootDir()
	}
	pfx := strings.ToLower(strings.TrimSpace(actionHash))
	if len(pfx) > 16 {
		pfx = pfx[:16]
	}
	return filepath.Join(stateDir, "fed-turn-state", fmt.Sprintf("%s%d_%s.json", fedApprovalTicketFilePrefix, wtPID, pfx))
}

// clearFedApprovalTicketsInDirLocked removes every unconsumed pre-approval ticket for wtPID.
// Caller must hold fedTurnStateMu + withRelayStoreLock.
func clearFedApprovalTicketsInDirLocked(stateDir string, wtPID uint32) {
	if wtPID == 0 {
		return
	}
	if strings.TrimSpace(stateDir) == "" {
		stateDir = stateRootDir()
	}
	dir := filepath.Join(stateDir, "fed-turn-state")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	prefix := fmt.Sprintf("%s%d_", fedApprovalTicketFilePrefix, wtPID)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".json") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// consumeFedApprovalTicketFromDir atomically verifies and deletes a single-use pre-approval
// ticket inside fedTurnStateMu + withRelayStoreLock (M3.5 Phase 3).
// Any mismatch, expiration, missing file, or concurrent consume returns false (Fail-Closed).
func consumeFedApprovalTicketFromDir(stateDir string, wtPID uint32, reqID, actionHash string, now time.Time) bool {
	if wtPID == 0 || strings.TrimSpace(reqID) == "" || !relayproto.IsLowerHex(actionHash, 64) {
		return false
	}
	ticketPath := fedApprovalTicketFilePath(stateDir, wtPID, actionHash)
	nowMs := now.UnixMilli()

	fedTurnStateMu.Lock()
	defer fedTurnStateMu.Unlock()

	consumed := false
	_ = withRelayStoreLock(func() error {
		raw, err := os.ReadFile(ticketPath)
		if err != nil {
			return nil
		}
		var tk FedApprovalTicket
		if json.Unmarshal(raw, &tk) != nil {
			return nil
		}
		if tk.ExpiresAtMs <= nowMs {
			_ = os.Remove(ticketPath)
			return nil
		}
		if tk.Used || tk.WTPID != wtPID {
			return nil
		}
		if subtle.ConstantTimeCompare([]byte(tk.ReqID), []byte(reqID)) != 1 {
			return nil
		}
		if subtle.ConstantTimeCompare([]byte(tk.ActionHash), []byte(actionHash)) != 1 {
			return nil
		}
		// Atomic single-use consumption: only allow if os.Remove succeeds.
		if err := os.Remove(ticketPath); err != nil {
			return nil
		}
		consumed = true
		return nil
	})
	return consumed
}

// --- Safe Dev Shell Command Prefix Whitelist (M3.5 3.1A) ---

// tokenizeFedShellCommand splits a simple shell command into tokens respecting '...' and "...".
// Returns ok=false on unclosed quotes (Fail-Closed).
func tokenizeFedShellCommand(raw string) ([]string, bool) {
	var tokens []string
	var cur strings.Builder
	inToken := false
	var quote byte

	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if quote != 0 {
			if c == quote {
				quote = 0
				continue
			}
			cur.WriteByte(c)
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			inToken = true
		case ' ', '\t':
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteByte(c)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, len(tokens) > 0
}

func isFedInlineScriptCmd(cmd0 string) bool {
	switch cmd0 {
	case "python", "python3", "py", "node", "nodejs", "pwsh", "powershell", "bash", "sh", "zsh", "dash", "ksh", "cmd":
		return true
	default:
		return false
	}
}

func isFedPathLikeArg(arg string) bool {
	if arg == "" {
		return false
	}
	if arg == "." || arg == ".." {
		return true
	}
	if strings.HasPrefix(arg, "~") || strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, `\`) ||
		strings.HasPrefix(arg, "./") || strings.HasPrefix(arg, `.\`) ||
		strings.HasPrefix(arg, "../") || strings.HasPrefix(arg, `..\`) {
		return true
	}
	if strings.Contains(arg, "/") || strings.Contains(arg, `\`) || strings.Contains(arg, "..") {
		return true
	}
	if len(arg) >= 2 && ((arg[0] >= 'a' && arg[0] <= 'z') || (arg[0] >= 'A' && arg[0] <= 'Z')) && arg[1] == ':' {
		return true
	}
	return false
}

func isFedPathTakingFlag(flag string) bool {
	switch strings.ToLower(strings.TrimSpace(flag)) {
	case "-c", "-o", "-f", "-d", "--dir", "--cwd", "--file", "--output", "--path", "--root", "--config", "--manifest-path":
		return true
	default:
		return false
	}
}

func validateFedSafeCommandPathArg(cand, effCwd, stateDir string, allowedRoots []string) bool {
	c := strings.TrimSpace(cand)
	if c == "" {
		return true
	}
	// Never permit home-dir tilde expansion, UNC network paths, or root/drive-relative escapes (M35-P0-2).
	if strings.HasPrefix(c, "~") || strings.HasPrefix(c, `\\`) || strings.HasPrefix(c, "//") || isFedUnsafeRootOrDriveRelativePath(c) {
		return false
	}
	// Normalize Go recursive package pattern ("./..." or "pkg/...") to its base directory for containment check.
	checkPath := c
	if checkPath == "./..." || checkPath == `.\...` || checkPath == "..." {
		checkPath = "."
	} else if strings.HasSuffix(checkPath, "/...") {
		checkPath = strings.TrimSuffix(checkPath, "/...")
	} else if strings.HasSuffix(checkPath, `\...`) {
		checkPath = strings.TrimSuffix(checkPath, `\...`)
	}
	if isFedForbiddenPath(checkPath, effCwd, stateDir) {
		return false
	}
	return isPathWithinFedAllowedRoots(checkPath, effCwd, allowedRoots)
}

// validateFedBareFileOrSymlinkToken enforces M35-P1-1 on positional tokens of search/list/read
// commands so bare sensitive filenames (e.g. `.env`, `priv.key`) and in-workspace symlinks
// pointing outside AllowedRoots (e.g. `ls symlink_to_passwd`) can never bypass the fence.
func validateFedBareFileOrSymlinkToken(tok, effCwd, stateDir string, allowedRoots []string) bool {
	t := strings.TrimSpace(tok)
	if t == "" {
		return true
	}
	low := strings.ToLower(t)
	if strings.HasPrefix(low, ".env") {
		return false
	}
	if isFedForbiddenPath(t, effCwd, stateDir) {
		return false
	}
	cand := filepath.Join(effCwd, t)
	if fi, err := os.Lstat(cand); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			linkTgt, rerr := os.Readlink(cand)
			if rerr != nil || strings.TrimSpace(linkTgt) == "" {
				return false
			}
			if isFedUnsafeRootOrDriveRelativePath(linkTgt) ||
				isFedForbiddenPath(linkTgt, effCwd, stateDir) ||
				!isPathWithinFedAllowedRoots(linkTgt, effCwd, allowedRoots) {
				return false
			}
		}
		if isFedForbiddenPath(cand, effCwd, stateDir) || !isPathWithinFedAllowedRoots(cand, effCwd, allowedRoots) {
			return false
		}
	}
	return true
}

// validateFedBackslashArg unconditionally rejects backslashes in auto-allowlisted commands so
// Windows / Git Bash / POSIX backslash escape semantics can never smuggle flags, traversal,
// or symlink names (complex backslash paths fall back to two-stage human approval).
func validateFedBackslashArg(tok, effCwd, stateDir string, allowedRoots []string) bool {
	return !strings.Contains(tok, `\`)
}

func normalizeFedFlagName(tok string) (flagName string, isFlag bool) {
	t := strings.TrimSpace(tok)
	if !strings.HasPrefix(t, "-") {
		return "", false
	}
	s := strings.TrimPrefix(t, "-")
	s = strings.TrimPrefix(s, "-")
	if eq := strings.IndexByte(s, '='); eq >= 0 {
		s = s[:eq]
	}
	return strings.ToLower(s), true
}

func hasDisallowedFedGoFlags(args []string) bool {
	for _, a := range args {
		if strings.Contains(a, `\`) && strings.HasPrefix(strings.TrimSpace(a), "-") {
			return true
		}
		name, ok := normalizeFedFlagName(a)
		if !ok {
			continue
		}
		switch name {
		case "exec", "toolexec", "overlay", "modfile",
			"vettool", "ldflags", "extld", "gccgoflags", "compiler", "pkgdir", "o":
			return true
		}
	}
	return false
}

func isAllowedFedFindstrSwitch(tok string) bool {
	switch strings.ToLower(strings.TrimSpace(tok)) {
	case "/s", "/i", "/n", "/m":
		return true
	default:
		return false
	}
}

func hasDisallowedShortFlagRune(tok string, forbidden rune) bool {
	if !strings.HasPrefix(tok, "-") || strings.HasPrefix(tok, "--") {
		return false
	}
	head := tok[1:]
	if eq := strings.IndexByte(head, '='); eq >= 0 {
		head = head[:eq]
	}
	return strings.ContainsRune(head, forbidden)
}

func isAllowedFedPytestTBValue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "auto", "long", "short", "line", "native", "no":
		return true
	default:
		return false
	}
}

// isAllowedFedPytestArgs enforces a strict read-only flag allowlist for pytest so Python argparse
// prefix abbreviations (allow_abbrev=True, e.g. --pyarg / --confcut / --rootdi) can never bypass.
func isAllowedFedPytestArgs(args []string) bool {
	expectVal := ""
	for _, a := range args {
		if expectVal != "" {
			kind := expectVal
			expectVal = ""
			if strings.HasPrefix(a, "-") {
				return false
			}
			if kind == "tb" && !isAllowedFedPytestTBValue(a) {
				return false
			}
			continue
		}
		if !strings.HasPrefix(a, "-") {
			continue
		}
		if eq := strings.IndexByte(a, '='); eq > 0 {
			flagName := a[:eq]
			val := a[eq+1:]
			if val == "" {
				return false
			}
			switch flagName {
			case "-k", "-m", "--maxfail", "--durations":
				continue
			case "--tb":
				if !isAllowedFedPytestTBValue(val) {
					return false
				}
				continue
			default:
				return false
			}
		}
		switch a {
		case "-q", "--quiet", "-v", "-vv", "-vvv", "--verbose",
			"-s", "-x", "--exitfirst",
			"--no-header", "--no-summary",
			"--collect-only", "--co",
			"--lf", "--last-failed", "--ff", "--failed-first",
			"--disable-warnings",
			"-ra", "-rf", "-rs", "-rx", "-rA":
			continue
		case "-k", "-m", "--maxfail", "--durations":
			expectVal = "any"
			continue
		case "--tb":
			expectVal = "tb"
			continue
		}
		// Allow combined safe zero-arg short flags consisting strictly of q/v/s/x (e.g. -qx, -vs).
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && len(a) > 2 {
			allSafe := true
			for _, r := range a[1:] {
				if r != 'q' && r != 'v' && r != 's' && r != 'x' {
					allSafe = false
					break
				}
			}
			if allSafe {
				continue
			}
		}
		return false
	}
	return expectVal == ""
}

func isAllowedFedGitBranchArgs(args []string) bool {
	expectVal := false
	for _, a := range args {
		if strings.Contains(a, `\`) {
			return false
		}
		if expectVal {
			expectVal = false
			if strings.HasPrefix(a, "-") {
				return false
			}
			continue
		}
		if !strings.HasPrefix(a, "-") {
			// Bare positional args on `git branch` create a new branch unless preceded by a read-only filter flag.
			return false
		}
		lowA := strings.ToLower(a)
		if eq := strings.IndexByte(lowA, '='); eq > 0 {
			flagName := lowA[:eq]
			switch flagName {
			case "--contains", "--no-contains", "--merged", "--no-merged", "--points-at", "--sort", "--format", "--abbrev", "--color", "--column":
				continue
			default:
				return false
			}
		}
		switch a {
		case "-a", "--all", "-r", "--remotes", "-v", "-vv", "--verbose", "--list", "--show-current",
			"--no-color", "--color", "--no-column", "--column", "-i", "--ignore-case":
			continue
		case "--contains", "--no-contains", "--merged", "--no-merged", "--points-at", "--sort", "--format", "--abbrev":
			expectVal = true
			continue
		default:
			return false
		}
	}
	return !expectVal
}

// isFedSafeControlledShellCommand implements M3.5 3.1A strict safe command prefix allowlist.
// Returns true ONLY when:
//  1. Command contains ZERO shell chaining/redirection/subshell/env-expansion/NUL metacharacters (;, |, &, `, >, <, \r, \n, $, %, \x00)
//  2. Command contains ZERO POSIX backslash escape sequences on command/subcommand/flags
//  3. Command is NOT an inline script interpreter invocation (python -c, node -e, pwsh -c, bash -c, sh -c, etc.)
//  4. First token (+ required subcommand) hits the hardened safe dev allowlist without dangerous executor/config/symlink flags
//  5. Effective Cwd and all path/bare-file/symlink arguments stay strictly inside allowedRoots and outside forbidden paths.
func isFedSafeControlledShellCommand(rawCmd, cwd, stateDir string, allowedRoots []string) bool {
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" || len(allowedRoots) == 0 {
		return false
	}
	// Hard reject shell chaining, pipes, redirection, backgrounding, subshells, env expansion ($/%),
	// NUL, multiline, backslashes (escape smuggling across cmd/Git Bash/POSIX), and shell globs (* ? [ ]).
	if strings.ContainsAny(cmd, ";|&`><\r\n$%\x00\\*?[]") {
		return false
	}

	tokens, ok := tokenizeFedShellCommand(cmd)
	if !ok || len(tokens) == 0 {
		return false
	}

	// Disallow path-qualified or backslash-escaped executable names (e.g. /tmp/git, ./go, g\o) in auto-pass-through.
	rawFirst := strings.TrimSpace(tokens[0])
	if rawFirst == "" || strings.ContainsAny(rawFirst, `/\`) {
		return false
	}
	cmd0 := strings.ToLower(strings.TrimSuffix(rawFirst, ".exe"))
	if isFedInlineScriptCmd(cmd0) {
		return false
	}

	// Verify command prefix hits safe dev allowlist.
	argStartIdx := 1
	checkBareFileTokens := false
	switch cmd0 {
	case "git":
		if len(tokens) < 2 || strings.Contains(tokens[1], `\`) {
			return false
		}
		sub := strings.ToLower(tokens[1])
		switch sub {
		case "status", "diff", "log", "show", "branch", "rev-parse":
		default:
			return false
		}
		argStartIdx = 2
		for _, a := range tokens[2:] {
			lowA := strings.ToLower(a)
			if lowA == "-c" || lowA == "-o" || lowA == "--output" ||
				strings.HasPrefix(lowA, "--output=") ||
				strings.HasPrefix(lowA, "--exec-path") ||
				strings.HasPrefix(lowA, "--upload-pack") ||
				strings.HasPrefix(lowA, "--ext-diff") ||
				strings.HasPrefix(lowA, "--textconv") ||
				strings.HasPrefix(lowA, "--config-env") ||
				strings.HasPrefix(lowA, "--git-dir") ||
				strings.HasPrefix(lowA, "--work-tree") {
				return false
			}
		}
		if sub == "branch" && !isAllowedFedGitBranchArgs(tokens[2:]) {
			return false
		}

	case "go":
		if len(tokens) < 2 || strings.Contains(tokens[1], `\`) {
			return false
		}
		sub := strings.ToLower(tokens[1])
		switch sub {
		case "test", "build", "vet", "list":
		default:
			return false
		}
		if hasDisallowedFedGoFlags(tokens[2:]) {
			return false
		}
		argStartIdx = 2

	case "winbuild":
		// Strictly allow ONLY `winbuild go test|build|vet|list` (NEVER `winbuild exec`!).
		if len(tokens) < 3 || strings.Contains(tokens[1], `\`) || strings.Contains(tokens[2], `\`) || strings.ToLower(tokens[1]) != "go" {
			return false
		}
		sub := strings.ToLower(tokens[2])
		switch sub {
		case "test", "build", "vet", "list":
		default:
			return false
		}
		if hasDisallowedFedGoFlags(tokens[3:]) {
			return false
		}
		for _, a := range tokens[3:] {
			lowA := strings.ToLower(a)
			if lowA == "--shell" || strings.HasPrefix(lowA, "--shell=") ||
				lowA == "--artifact" || strings.HasPrefix(lowA, "--artifact=") {
				return false
			}
		}
		argStartIdx = 3

	case "rbuild":
		// Strictly allow ONLY explicit read-only/test subcommands (NEVER `exec`/`ssh`).
		if len(tokens) < 2 || strings.Contains(tokens[1], `\`) {
			return false
		}
		switch strings.ToLower(tokens[1]) {
		case "test", "analyze", "status":
		default:
			return false
		}
		argStartIdx = 2

	case "pytest":
		argStartIdx = 1
		checkBareFileTokens = true
		if !isAllowedFedPytestArgs(tokens[1:]) {
			return false
		}

	case "npm":
		if len(tokens) < 2 || strings.Contains(tokens[1], `\`) {
			return false
		}
		sub1 := strings.ToLower(tokens[1])
		if sub1 == "test" {
			argStartIdx = 2
		} else if sub1 == "run" && len(tokens) >= 3 && !strings.Contains(tokens[2], `\`) {
			sub2 := strings.ToLower(tokens[2])
			if sub2 != "test" && sub2 != "build" {
				return false
			}
			argStartIdx = 3
		} else {
			return false
		}
		for _, a := range tokens[argStartIdx:] {
			name, ok := normalizeFedFlagName(a)
			if !ok {
				continue
			}
			switch name {
			case "script-shell", "shell", "onload-script", "node-options",
				"userconfig", "globalconfig", "prefix", "cache",
				"init-module", "local-prefix", "browser", "editor", "viewer", "c":
				return false
			}
		}

	case "cargo":
		if len(tokens) < 2 || strings.Contains(tokens[1], `\`) {
			return false
		}
		sub := strings.ToLower(tokens[1])
		if sub != "test" && sub != "check" {
			return false
		}
		argStartIdx = 2
		for _, a := range tokens[2:] {
			lowA := strings.ToLower(a)
			if lowA == "--config" || strings.HasPrefix(lowA, "--config=") ||
				a == "-Z" || strings.HasPrefix(a, "-Z") ||
				lowA == "--manifest-path" || strings.HasPrefix(lowA, "--manifest-path=") ||
				lowA == "--target-dir" || strings.HasPrefix(lowA, "--target-dir=") {
				return false
			}
		}

	case "ls", "dir", "rg", "grep", "findstr":
		argStartIdx = 1
		checkBareFileTokens = true
		if cmd0 == "rg" {
			for _, a := range tokens[1:] {
				lowA := strings.ToLower(a)
				if lowA == "--pre" || strings.HasPrefix(lowA, "--pre=") ||
					lowA == "--pre-glob" || strings.HasPrefix(lowA, "--pre-glob=") ||
					lowA == "--follow" || strings.HasPrefix(lowA, "--follow=") ||
					hasDisallowedShortFlagRune(a, 'L') {
					return false
				}
			}
		}
		if cmd0 == "grep" {
			for _, a := range tokens[1:] {
				lowA := strings.ToLower(a)
				if lowA == "--dereference-recursive" || strings.HasPrefix(lowA, "--dereference-recursive=") ||
					hasDisallowedShortFlagRune(a, 'R') {
					return false
				}
			}
		}

	default:
		return false
	}

	// M35-P1-2: Resolve effective working directory strictly without defaulting to allowedRoots[0] (Fail-Closed).
	effCwd := strings.TrimSpace(cwd)
	if effCwd == "" {
		if wd, err := os.Getwd(); err == nil {
			effCwd = strings.TrimSpace(wd)
		}
	}
	if effCwd == "" || !isPathWithinFedAllowedRoots(effCwd, "", allowedRoots) {
		return false
	}

	expectPathNext := false
	for _, tok := range tokens[argStartIdx:] {
		if expectPathNext {
			expectPathNext = false
			if !validateFedBackslashArg(tok, effCwd, stateDir, allowedRoots) ||
				!validateFedSafeCommandPathArg(tok, effCwd, stateDir, allowedRoots) {
				return false
			}
			continue
		}
		// M35-P0-2: findstr read-only switch allowlist (/s, /i, /n, /m) — reject /g:, /f:, /d:, etc.
		if cmd0 == "findstr" && strings.HasPrefix(tok, "/") {
			if isAllowedFedFindstrSwitch(tok) {
				continue
			}
			return false
		}
		if strings.HasPrefix(tok, "-") {
			// M35-P0-1: Strictly forbid ANY backslash inside any flag token (with or without '=').
			if strings.Contains(tok, `\`) {
				return false
			}
			if eq := strings.IndexByte(tok, '='); eq > 0 && eq < len(tok)-1 {
				val := tok[eq+1:]
				flagName := tok[:eq]
				if isFedPathTakingFlag(flagName) || isFedPathLikeArg(val) {
					if !validateFedSafeCommandPathArg(val, effCwd, stateDir, allowedRoots) {
						return false
					}
				}
			} else {
				// Fail-Closed against attached short-flag path escapes like -f/etc/passwd, -o/tmp/pwn, -fC:\Windows, -C../x.
				if strings.ContainsAny(tok, `/\~:`) || strings.Contains(tok, "..") {
					return false
				}
				if isFedPathTakingFlag(tok) {
					expectPathNext = true
				}
			}
			continue
		}
		if strings.Contains(tok, `\`) {
			if !validateFedBackslashArg(tok, effCwd, stateDir, allowedRoots) {
				return false
			}
		}
		if isFedPathLikeArg(tok) {
			if !validateFedSafeCommandPathArg(tok, effCwd, stateDir, allowedRoots) {
				return false
			}
		} else if checkBareFileTokens {
			// M35-P1-1: Validate bare filenames & in-workspace symlinks for search/list commands.
			if !validateFedBareFileOrSymlinkToken(tok, effCwd, stateDir, allowedRoots) {
				return false
			}
		}
	}
	return true
}

// --- Phase 1 Hook -> Local Daemon Internal Approval Registration (<250ms timeout) ---

type fedInternalApprovalReqBody struct {
	WTPID          uint32 `json:"wt_pid"`
	ReqID          string `json:"req_id"`
	FromHostHandle string `json:"from_host_handle,omitempty"`
	ToolName       string `json:"tool_name"`
	Cwd            string `json:"cwd,omitempty"`
	Command        string `json:"command"`
	ActionHash     string `json:"action_hash"`
}

type fedInternalApprovalRespBody struct {
	OK          bool   `json:"ok"`
	ApprovalID  string `json:"approval_id,omitempty"`
	ActionHash  string `json:"action_hash,omitempty"`
	ExpiresAtMs int64  `json:"expires_at_ms,omitempty"`
	Code        string `json:"code,omitempty"`
	Message     string `json:"message,omitempty"`
}

func requestFedPendingApprovalFromDir(stateDir string, wtPID uint32, turn *FedActiveTurnState, normTool, cwd, command, actionHash string) (string, bool) {
	if turn == nil || wtPID == 0 || strings.TrimSpace(stateDir) == "" {
		return "", false
	}
	webInfo, ok := discoverLocalWebInfoFromDir(stateDir)
	if !ok || webInfo.Port <= 0 {
		return "", false
	}
	rawTok, err := os.ReadFile(filepath.Join(stateDir, "hook-token"))
	if err != nil {
		return "", false
	}
	hookTok := strings.TrimSpace(string(rawTok))
	if len(hookTok) < 16 {
		return "", false
	}

	bodyBytes, err := json.Marshal(fedInternalApprovalReqBody{
		WTPID:          wtPID,
		ReqID:          turn.ReqID,
		FromHostHandle: turn.FromHostHandle,
		ToolName:       normTool,
		Cwd:            cwd,
		Command:        command,
		ActionHash:     actionHash,
	})
	if err != nil {
		return "", false
	}

	endpoint := fmt.Sprintf("http://127.0.0.1:%d/api/fed/internal/approval-request", webInfo.Port)
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hook-Token", hookTok)

	client := &http.Client{
		Timeout: fedApprovalHookHTTPTimeout,
		Transport: &http.Transport{
			Proxy: nil,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()

	var out fedInternalApprovalRespBody
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8*1024)).Decode(&out); err != nil {
		return "", false
	}
	if resp.StatusCode != http.StatusOK || !out.OK || strings.TrimSpace(out.ApprovalID) == "" {
		return "", false
	}
	return strings.TrimSpace(out.ApprovalID), true
}

// --- fedApprovalManager & Active Turn Cleanup Registry ---

var (
	fedTurnClearListenersMu sync.Mutex
	fedTurnClearListeners   = make(map[*fedApprovalManager]struct{})
)

func registerFedTurnClearListener(m *fedApprovalManager) {
	if m == nil {
		return
	}
	fedTurnClearListenersMu.Lock()
	fedTurnClearListeners[m] = struct{}{}
	fedTurnClearListenersMu.Unlock()
}

func unregisterFedTurnClearListener(m *fedApprovalManager) {
	if m == nil {
		return
	}
	fedTurnClearListenersMu.Lock()
	delete(fedTurnClearListeners, m)
	fedTurnClearListenersMu.Unlock()
}

func notifyFedTurnCleared(wtPID uint32) {
	if wtPID == 0 {
		return
	}
	fedTurnClearListenersMu.Lock()
	list := make([]*fedApprovalManager, 0, len(fedTurnClearListeners))
	for m := range fedTurnClearListeners {
		list = append(list, m)
	}
	fedTurnClearListenersMu.Unlock()
	for _, m := range list {
		m.ClearForWT(wtPID)
	}
}

// fedApprovalManager manages pending controlled_task manual approvals completely decoupled
// from authPromptManager.byWT so PTY output can never clear pending requests.
type fedApprovalManager struct {
	mu      sync.Mutex
	pending map[string]*FedPendingApproval
	privacy *EgressPrivacyGateway
	audit   *FedAuditLogger
	nowFn   func() time.Time
}

func newFedApprovalManager(privacy *EgressPrivacyGateway, audit *FedAuditLogger) *fedApprovalManager {
	m := &fedApprovalManager{
		pending: make(map[string]*FedPendingApproval),
		privacy: privacy,
		audit:   audit,
		nowFn:   time.Now,
	}
	registerFedTurnClearListener(m)
	return m
}

func (m *fedApprovalManager) Close() {
	unregisterFedTurnClearListener(m)
}

func (m *fedApprovalManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *fedApprovalManager) pruneExpiredLocked(nowMs int64) {
	for id, item := range m.pending {
		if item == nil || item.ExpiresAtMs <= nowMs {
			delete(m.pending, id)
		}
	}
}

func redactFedApprovalPreview(privacy *EgressPrivacyGateway, rawCmd string, allowedRoots []string) string {
	s := strings.TrimSpace(rawCmd)
	if s == "" {
		return ""
	}
	s = redactSearchSnippet(s)
	if privacy != nil {
		s = privacy.InspectMetadata(s, allowedRoots, fedApprovalPreviewMaxRunes)
	} else {
		s = fedTruncateRunes(relayproto.SanitizeMetadata(s, fedApprovalPreviewMaxRunes), fedApprovalPreviewMaxRunes)
	}
	return s
}

// RegisterRequest registers (or deduplicates) a pending controlled_task approval for wtPID.
func (m *fedApprovalManager) RegisterRequest(wtPID uint32, reqID, fromHostHandle, toolName, rawCommand, actionHash string) (*FedPendingApproval, error) {
	reqID = strings.TrimSpace(reqID)
	actionHash = strings.ToLower(strings.TrimSpace(actionHash))
	if wtPID == 0 || reqID == "" || !relayproto.IsLowerHex(actionHash, 64) {
		return nil, &FedProtoError{HTTPStatus: http.StatusBadRequest, Code: FedErrBadRequest, Message: "缺少有效的审批参数"}
	}
	now := m.now()
	nowMs := now.UnixMilli()

	turn, err := ReadActiveFedTurn(wtPID)
	if err != nil || turn == nil || !strings.EqualFold(turn.ReqID, reqID) || (turn.ExpiresAtMs > 0 && nowMs > turn.ExpiresAtMs) {
		return nil, &FedProtoError{HTTPStatus: http.StatusConflict, Code: FedErrTurnInactive, Message: "对应跨机受控轮次已结束或不匹配"}
	}
	if fromHostHandle == "" {
		fromHostHandle = turn.FromHostHandle
	}
	preview := redactFedApprovalPreview(m.privacy, rawCommand, turn.AllowedRoots)

	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneExpiredLocked(nowMs)

	// Deduplicate identical pending approval within TTL.
	for _, existing := range m.pending {
		if existing != nil && existing.WTPID == wtPID && existing.ReqID == turn.ReqID && existing.ActionHash == actionHash {
			cp := *existing
			return &cp, nil
		}
	}

	// Enforce bounded map size by evicting oldest entry.
	for len(m.pending) >= fedApprovalMaxPending {
		var oldestID string
		var oldestTS int64
		for id, it := range m.pending {
			if oldestID == "" || it.CreatedAtMs < oldestTS {
				oldestID = id
				oldestTS = it.CreatedAtMs
			}
		}
		if oldestID == "" {
			break
		}
		delete(m.pending, oldestID)
	}

	rnd, rerr := relayproto.RandomHex(4) // 8 lowercase hex chars
	if rerr != nil {
		rnd = fmt.Sprintf("%08x", uint32(now.UnixNano()))
	}
	approvalID := "fa_" + rnd
	for _, dup := m.pending[approvalID]; dup; _, dup = m.pending[approvalID] {
		rnd, _ = relayproto.RandomHex(4)
		approvalID = "fa_" + rnd
	}

	item := &FedPendingApproval{
		ApprovalID:     approvalID,
		WTPID:          wtPID,
		ReqID:          turn.ReqID,
		FromHostHandle: relayproto.SanitizeMetadata(fromHostHandle, 32),
		ToolName:       relayproto.SanitizeMetadata(toolName, 48),
		CommandPreview: preview,
		ActionHash:     actionHash,
		CreatedAtMs:    nowMs,
		ExpiresAtMs:    now.Add(fedApprovalPendingTTL).UnixMilli(),
	}
	m.pending[approvalID] = item
	cp := *item
	return &cp, nil
}

// ListPending returns all unexpired pending approvals whose active_fed_turn is still live.
func (m *fedApprovalManager) ListPending() []*FedPendingApproval {
	nowMs := m.now().UnixMilli()

	m.mu.Lock()
	m.pruneExpiredLocked(nowMs)
	snapshot := make([]*FedPendingApproval, 0, len(m.pending))
	for _, it := range m.pending {
		if it != nil {
			cp := *it
			snapshot = append(snapshot, &cp)
		}
	}
	m.mu.Unlock()

	var alive []*FedPendingApproval
	var staleIDs []string
	for _, it := range snapshot {
		turn, _ := ReadActiveFedTurn(it.WTPID)
		if turn == nil || !strings.EqualFold(turn.ReqID, it.ReqID) || (turn.ExpiresAtMs > 0 && nowMs > turn.ExpiresAtMs) {
			staleIDs = append(staleIDs, it.ApprovalID)
			continue
		}
		alive = append(alive, it)
	}
	if len(staleIDs) > 0 {
		m.mu.Lock()
		for _, id := range staleIDs {
			delete(m.pending, id)
		}
		m.mu.Unlock()
	}

	sort.Slice(alive, func(i, j int) bool {
		if alive[i].CreatedAtMs != alive[j].CreatedAtMs {
			return alive[i].CreatedAtMs > alive[j].CreatedAtMs
		}
		return alive[i].ApprovalID < alive[j].ApprovalID
	})
	return alive
}

// Decide approves or denies a pending approval after verifying byte-exact expected_action_hash
// and confirming the corresponding active_fed_turn is still active (zero TOCTOU).
func (m *fedApprovalManager) Decide(approvalID, decision, expectedActionHash string) (*FedPendingApproval, *FedApprovalTicket, error) {
	approvalID = strings.TrimSpace(approvalID)
	decision = strings.ToLower(strings.TrimSpace(decision))
	expectedActionHash = strings.ToLower(strings.TrimSpace(expectedActionHash))
	if decision != "approve" && decision != "deny" {
		return nil, nil, &FedProtoError{HTTPStatus: http.StatusBadRequest, Code: FedErrBadRequest, Message: "decision 必须为 approve 或 deny"}
	}
	if !relayproto.IsLowerHex(expectedActionHash, 64) {
		return nil, nil, &FedProtoError{HTTPStatus: http.StatusBadRequest, Code: FedErrActionHashMismatch, Message: "expected_action_hash 必须为 64 位小写十六进制"}
	}

	now := m.now()
	nowMs := now.UnixMilli()

	m.mu.Lock()
	m.pruneExpiredLocked(nowMs)
	item := m.pending[approvalID]
	if item == nil {
		m.mu.Unlock()
		return nil, nil, &FedProtoError{HTTPStatus: http.StatusNotFound, Code: FedErrNotFound, Message: "待审批记录不存在或已过期"}
	}
	if subtle.ConstantTimeCompare([]byte(item.ActionHash), []byte(expectedActionHash)) != 1 {
		m.mu.Unlock()
		return nil, nil, &FedProtoError{HTTPStatus: http.StatusConflict, Code: FedErrActionHashMismatch, Message: "expected_action_hash 与待审批命令哈希不匹配"}
	}
	cp := *item
	// Atomically remove pending entry under m.mu BEFORE unlocking so concurrent Decide
	// requests for the same approval_id strictly yield 1 winner + 404 not_found for others (P1-1).
	delete(m.pending, approvalID)
	m.mu.Unlock()

	if decision == "deny" {
		m.appendDecisionAudit(cp, "DENY")
		return &cp, nil, nil
	}

	// Approve: atomically re-verify active_fed_turn and write single-use 120s ticket under lock.
	var ticket FedApprovalTicket
	var writeErr error

	fedTurnStateMu.Lock()
	writeErr = withRelayStoreLock(func() error {
		turn, rerr := readActiveFedTurnUnlocked(cp.WTPID)
		if rerr != nil || turn == nil || !strings.EqualFold(turn.ReqID, cp.ReqID) || (turn.ExpiresAtMs > 0 && nowMs > turn.ExpiresAtMs) {
			return &FedProtoError{HTTPStatus: http.StatusConflict, Code: FedErrTurnInactive, Message: "对应跨机受控轮次已结束，无法签发预批票据"}
		}
		ticket = FedApprovalTicket{
			ApprovalID:  cp.ApprovalID,
			WTPID:       cp.WTPID,
			ReqID:       turn.ReqID,
			ActionHash:  cp.ActionHash,
			CreatedAtMs: nowMs,
			ExpiresAtMs: now.Add(fedApprovalTicketTTL).UnixMilli(),
			Used:        false,
		}
		raw, merr := json.MarshalIndent(ticket, "", "  ")
		if merr != nil {
			return merr
		}
		return atomicWriteFile(fedApprovalTicketFilePath(stateRootDir(), cp.WTPID, cp.ActionHash), append(raw, '\n'))
	})
	fedTurnStateMu.Unlock()

	if writeErr != nil {
		return nil, nil, writeErr
	}
	m.appendDecisionAudit(cp, "ALLOW")
	return &cp, &ticket, nil
}

// ClearForWT purges all pending approvals bound to wtPID when its active_fed_turn terminates.
func (m *fedApprovalManager) ClearForWT(wtPID uint32) int {
	if m == nil || wtPID == 0 {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := 0
	for id, it := range m.pending {
		if it != nil && it.WTPID == wtPID {
			delete(m.pending, id)
			removed++
		}
	}
	return removed
}

func (m *fedApprovalManager) appendDecisionAudit(item FedPendingApproval, decision string) {
	if m == nil || m.audit == nil {
		return
	}
	_ = m.audit.Append(FedAuditEntry{
		TS:               m.now().UnixMilli(),
		Direction:        "inbound",
		ReqID:            item.ReqID,
		PeerKind:         FedPrincipalOwnedHost,
		PeerHandle:       item.FromHostHandle,
		Decision:         decision,
		SanitizedPreview: fmt.Sprintf("approval=%s tool=%s cmd=%s", item.ApprovalID, item.ToolName, item.CommandPreview),
	})
}

// --- Mobile mTLS Dual-host_fp Bridged Pairing (M3.5 3.2) ---

// StartMobilePinnedPairing creates a 180s one-time pairing slot on Host B that cryptographically
// pins expectedPeerFP (and expectedPeerNodeID) so only Host A can redeem it over ALPNFedPair.
func (m *FedManager) StartMobilePinnedPairing(ttl time.Duration, expectedPeerNodeID, expectedPeerFP, peerLabel string) (FedPairStartResult, error) {
	if m.store.IsLockdown() {
		return FedPairStartResult{}, &FedProtoError{HTTPStatus: http.StatusServiceUnavailable, Code: FedErrLockdownActive, Message: "跨机全局急停生效中，禁止发起主机配对"}
	}
	expectedPeerNodeID = strings.ToLower(strings.TrimSpace(expectedPeerNodeID))
	expectedPeerFP = strings.ToLower(strings.TrimSpace(expectedPeerFP))
	if !relayproto.IsLowerHex(expectedPeerFP, 64) {
		return FedPairStartResult{}, &FedProtoError{HTTPStatus: http.StatusBadRequest, Code: FedErrBadRequest, Message: "expected_peer_fp 必须为 64 位小写十六进制指纹"}
	}
	if !relayproto.IsLowerHex(expectedPeerNodeID, 32) {
		return FedPairStartResult{}, &FedProtoError{HTTPStatus: http.StatusBadRequest, Code: FedErrBadRequest, Message: "expected_peer_node_id 必须为 32 位小写十六进制节点 ID"}
	}
	if expectedPeerFP == m.id.SPKIFP || expectedPeerNodeID == m.id.NodeID {
		return FedPairStartResult{}, &FedProtoError{HTTPStatus: http.StatusBadRequest, Code: FedErrBadRequest, Message: "不能与本机自身发起桥接配对"}
	}
	if ttl <= 0 || ttl > 5*time.Minute {
		ttl = fedMobilePairTTL
	}

	cfg, online := m.currentRelayConfig()
	if !cfg.Enabled || strings.TrimSpace(cfg.EffectiveRelayURL()) == "" {
		return FedPairStartResult{}, &FedProtoError{HTTPStatus: http.StatusBadRequest, Code: "relay_not_configured", Message: "请先启用并配置中转服务后再发起主机配对"}
	}
	if !online {
		return FedPairStartResult{}, &FedProtoError{HTTPStatus: http.StatusServiceUnavailable, Code: "relay_offline", Message: "本机中转控制面当前离线，请确认 Relay 在线后重试"}
	}

	code, err := relayproto.RandomHex(16) // 32-hex 128-bit CSPRNG
	if err != nil {
		return FedPairStartResult{}, err
	}
	now := m.now().UTC()
	exp := now.Add(ttl)

	uri, err := BuildFedPairURI(cfg.EffectiveRelayURL(), m.id.NodeID, m.id.SPKIFP, code, m.hostLabel)
	if err != nil {
		return FedPairStartResult{}, err
	}

	ps := &activeFedPairing{
		code:               code,
		expectedPeerNodeID: expectedPeerNodeID,
		expectedPeerFP:     expectedPeerFP,
		peerLabel:          relayproto.SanitizeMetadata(peerLabel, 64),
		createdAt:          now,
		expiresAt:          exp,
		maxAttempts:        5,
		doneCh:             make(chan struct{}),
	}
	m.authMu.Lock()
	if m.pairSession != nil {
		m.pairSession.finish()
	}
	m.pairSession = ps
	m.authMu.Unlock()

	return FedPairStartResult{
		PairURI:   uri,
		RelayURL:  cfg.EffectiveRelayURL(),
		NodeID:    m.id.NodeID,
		HostFP:    m.id.SPKIFP,
		Code:      code,
		ExpiresAt: exp,
		HostLabel: m.hostLabel,
	}, nil
}

// --- HTTP Route Guards & Registration (mounted inside registerFedControlRoutes) ---

func verifyFedInternalHookRequest(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return false
	}
	if _, isRelay := RelayAuthFromContext(r.Context()); isRelay {
		writeFedJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": FedErrUnauthorized, "message": "仅允许本机直连 Hook 调用"})
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		writeFedJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": FedErrUnauthorized, "message": "仅允许本机 loopback 调用"})
		return false
	}
	if r.Header.Get("Origin") != "" ||
		r.Header.Get("X-Forwarded-For") != "" ||
		r.Header.Get("X-Forwarded-Host") != "" ||
		r.Header.Get("Tailscale-User-Login") != "" {
		writeFedJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": FedErrUnauthorized, "message": "禁止代理或跨源调用内部 Hook 接口"})
		return false
	}
	rawTok, err := os.ReadFile(filepath.Join(stateRootDir(), "hook-token"))
	if err != nil {
		writeFedJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": FedErrUnauthorized, "message": "缺少 hook-token"})
		return false
	}
	expectedTok := strings.TrimSpace(string(rawTok))
	gotTok := strings.TrimSpace(r.Header.Get("X-Hook-Token"))
	if len(expectedTok) < 16 || subtle.ConstantTimeCompare([]byte(gotTok), []byte(expectedTok)) != 1 {
		writeFedJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": FedErrUnauthorized, "message": "X-Hook-Token 校验失败"})
		return false
	}
	return true
}

// requireMobileMTLSOnly strictly permits ONLY verified paired mobile mTLS clients
// (RelayTransportMobileRelay / RelayTransportMobileP2P). Loopback callers, admin tokens,
// browser sessions, and temporary public WebGateway sessions ALL receive 403.
func requireMobileMTLSOnly(w http.ResponseWriter, r *http.Request, relayMgr *RelayManager) bool {
	ra, ok := RelayAuthFromContext(r.Context())
	if !ok || !ra.IsMobileMTLS() || relayMgr == nil || !relayMgr.IsDeviceAuthorized(ra.MobileDeviceFP) {
		writeFedJSON(w, http.StatusForbidden, map[string]any{
			"ok":      false,
			"code":    FedErrUnauthorized,
			"message": "仅允许已认证手机 mTLS 客户端调用跨机桥接互配接口",
		})
		return false
	}
	return true
}

func decodeStrictFedJSON(r io.Reader, limit int64, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r, limit))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func registerFedM35Routes(
	mux *http.ServeMux,
	fedMgr *FedManager,
	_ *ExistingTabExecutor,
	relayMgr *RelayManager,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	privAuth func(http.ResponseWriter, *http.Request) bool,
) *fedApprovalManager {
	if mux == nil || fedMgr == nil {
		return nil
	}
	approvalMgr := newFedApprovalManager(fedMgr.Privacy(), fedMgr.Audit())
	fedMgr.setApprovalManager(approvalMgr)

	// POST /api/fed/internal/approval-request (loopback + X-Hook-Token ONLY)
	mux.HandleFunc("/api/fed/internal/approval-request", func(w http.ResponseWriter, r *http.Request) {
		if !verifyFedInternalHookRequest(w, r) {
			return
		}
		var req fedInternalApprovalReqBody
		if err := decodeStrictFedJSON(r.Body, 16*1024, &req); err != nil {
			writeFedJSON(w, http.StatusBadRequest, fedInternalApprovalRespBody{OK: false, Code: FedErrBadRequest, Message: "无效审批请求 JSON"})
			return
		}
		item, err := approvalMgr.RegisterRequest(req.WTPID, req.ReqID, req.FromHostHandle, req.ToolName, req.Command, req.ActionHash)
		if err != nil {
			status := http.StatusBadRequest
			code := FedErrBadRequest
			msg := err.Error()
			if pe, ok := err.(*FedProtoError); ok {
				if pe.HTTPStatus > 0 {
					status = pe.HTTPStatus
				}
				code = pe.Code
				msg = pe.Message
			}
			writeFedJSON(w, status, fedInternalApprovalRespBody{OK: false, Code: code, Message: msg})
			return
		}
		writeFedJSON(w, http.StatusOK, fedInternalApprovalRespBody{
			OK:          true,
			ApprovalID:  item.ApprovalID,
			ActionHash:  item.ActionHash,
			ExpiresAtMs: item.ExpiresAtMs,
		})
	})

	// GET /api/fed/approvals
	mux.HandleFunc("/api/fed/approvals", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		list := approvalMgr.ListPending()
		if list == nil {
			list = []*FedPendingApproval{}
		}
		writeFedJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"approvals": list,
		})
	})

	// POST /api/fed/approvals/{approval_id}/decide ★ (Strict anti-self-approval: privAuth ONLY)
	mux.HandleFunc("/api/fed/approvals/", func(w http.ResponseWriter, r *http.Request) {
		if !privAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/fed/approvals/")
		if !strings.HasSuffix(rest, "/decide") {
			http.NotFound(w, r)
			return
		}
		approvalID := strings.TrimSuffix(rest, "/decide")
		approvalID, _ = url.PathUnescape(approvalID)
		if approvalID == "" || strings.Contains(approvalID, "/") {
			http.NotFound(w, r)
			return
		}

		var req struct {
			Decision           string `json:"decision"`
			ExpectedActionHash string `json:"expected_action_hash"`
		}
		if err := decodeStrictFedJSON(r.Body, 8*1024, &req); err != nil {
			writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": FedErrBadRequest, "message": "无效审批决定 JSON"})
			return
		}
		item, ticket, err := approvalMgr.Decide(approvalID, req.Decision, req.ExpectedActionHash)
		if err != nil {
			status := http.StatusBadRequest
			code := FedErrBadRequest
			msg := err.Error()
			if pe, ok := err.(*FedProtoError); ok {
				if pe.HTTPStatus > 0 {
					status = pe.HTTPStatus
				}
				code = pe.Code
				msg = pe.Message
			}
			writeFedJSON(w, status, map[string]any{"ok": false, "code": code, "message": msg})
			return
		}
		resp := map[string]any{
			"ok":          true,
			"approval_id": item.ApprovalID,
			"decision":    strings.ToLower(strings.TrimSpace(req.Decision)),
			"action_hash": item.ActionHash,
		}
		if ticket != nil {
			resp["ticket_expires_at_ms"] = ticket.ExpiresAtMs
		}
		writeFedJSON(w, http.StatusOK, resp)
	})

	// POST /api/fed/pair/mobile-invite (STRICTLY authorized mobile mTLS ONLY)
	mux.HandleFunc("/api/fed/pair/mobile-invite", func(w http.ResponseWriter, r *http.Request) {
		if !requireMobileMTLSOnly(w, r, relayMgr) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			ExpectedPeerNodeID string `json:"expected_peer_node_id"`
			ExpectedPeerFP     string `json:"expected_peer_fp"`
			PeerLabel          string `json:"peer_label"`
		}
		if err := decodeStrictFedJSON(r.Body, 8*1024, &req); err != nil {
			writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": FedErrBadRequest, "message": "无效配对邀请 JSON"})
			return
		}
		res, err := fedMgr.StartMobilePinnedPairing(fedMobilePairTTL, req.ExpectedPeerNodeID, req.ExpectedPeerFP, req.PeerLabel)
		if err != nil {
			status := http.StatusBadRequest
			code := FedErrBadRequest
			msg := err.Error()
			if pe, ok := err.(*FedProtoError); ok {
				if pe.HTTPStatus > 0 {
					status = pe.HTTPStatus
				}
				code = pe.Code
				msg = pe.Message
			}
			writeFedJSON(w, status, map[string]any{"ok": false, "code": code, "message": msg})
			return
		}
		writeFedJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"pair_uri":      res.PairURI,
			"host_node_id":  res.NodeID,
			"host_fp":       res.HostFP,
			"expires_at_ms": res.ExpiresAt.UnixMilli(),
		})
	})

	// POST /api/fed/pair/mobile-accept (STRICTLY authorized mobile mTLS ONLY)
	mux.HandleFunc("/api/fed/pair/mobile-accept", func(w http.ResponseWriter, r *http.Request) {
		if !requireMobileMTLSOnly(w, r, relayMgr) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			PairURI          string `json:"pair_uri"`
			ExpectedTargetFP string `json:"expected_target_fp"`
			TargetHandle     string `json:"target_handle"`
		}
		if err := decodeStrictFedJSON(r.Body, 16*1024, &req); err != nil {
			writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": FedErrBadRequest, "message": "无效桥接接单 JSON"})
			return
		}
		expectedTargetFP := strings.ToLower(strings.TrimSpace(req.ExpectedTargetFP))
		if !relayproto.IsLowerHex(expectedTargetFP, 64) {
			writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": FedErrBadRequest, "message": "expected_target_fp 必须为 64 位小写十六进制指纹"})
			return
		}
		parsed, err := ParseFedPairURI(req.PairURI)
		if err != nil {
			status := http.StatusBadRequest
			code := FedErrBadRequest
			msg := err.Error()
			if pe, ok := err.(*FedProtoError); ok {
				if pe.HTTPStatus > 0 {
					status = pe.HTTPStatus
				}
				code = pe.Code
				msg = pe.Message
			}
			writeFedJSON(w, status, map[string]any{"ok": false, "code": code, "message": RedactFedPairURI(msg)})
			return
		}
		if subtle.ConstantTimeCompare([]byte(parsed.HostFP), []byte(expectedTargetFP)) != 1 {
			writeFedJSON(w, http.StatusForbidden, map[string]any{
				"ok":      false,
				"code":    FedErrTargetFPMismatch,
				"message": "pair_uri 主机指纹与 expected_target_fp 不匹配，拒绝拨号",
			})
			return
		}

		pairedHost, err := fedMgr.AcceptHostPairing(r.Context(), req.PairURI, req.TargetHandle)
		if err != nil {
			status := http.StatusBadRequest
			code := FedErrBadRequest
			msg := err.Error()
			if pe, ok := err.(*FedProtoError); ok {
				if pe.HTTPStatus > 0 {
					status = pe.HTTPStatus
				}
				code = pe.Code
				msg = pe.Message
			}
			writeFedJSON(w, status, map[string]any{"ok": false, "code": code, "message": RedactFedPairURI(msg)})
			return
		}
		writeFedJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"paired_host": pairedHost,
		})
	})

	return approvalMgr
}
