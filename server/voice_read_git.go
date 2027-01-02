package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	voiceGitCmdTimeout   = 5 * time.Second
	voiceGitMaxOutBytes  = 12 * 1024
	voiceGitDefaultLimit = 10
	voiceGitMaxLimit     = 30
)

var (
	reVoiceSafeGitRef = regexp.MustCompile(`^[A-Za-z0-9._/~^@+-]{1,120}$`)
)

type voiceReadGitArgs struct {
	WTPID           uint32 `json:"wt_pid"`
	TargetSession   string `json:"target_session,omitempty"`
	Action          string `json:"action,omitempty"`
	Limit           int    `json:"limit,omitempty"`
	Since           string `json:"since,omitempty"`
	Author          string `json:"author,omitempty"`
	Ref             string `json:"ref,omitempty"`
	RelPath         string `json:"rel_path,omitempty"`
	IncludeStat     *bool  `json:"include_stat,omitempty"`
	Staged          bool   `json:"staged,omitempty"`
	SkipBranchProbe bool   `json:"-"` // internal: avoid spawning a 2nd git subprocess for rev-parse
}

type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (cb *cappedBuffer) Write(p []byte) (int, error) {
	if cb.limit <= 0 {
		return len(p), nil
	}
	remain := cb.limit - cb.buf.Len()
	if remain > 0 {
		if len(p) > remain {
			_, _ = cb.buf.Write(p[:remain])
			cb.truncated = true
		} else {
			_, _ = cb.buf.Write(p)
		}
	} else if len(p) > 0 {
		cb.truncated = true
	}
	// Always report len(p) written so the child process does not stall on broken pipe.
	return len(p), nil
}

func sanitizeGitFilterArg(raw string, maxRunes int) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if strings.HasPrefix(s, "-") {
		return "", errors.New("参数不能以连字符开头")
	}
	count := 0
	for _, r := range s {
		if r == 0 || r == '\r' || r == '\n' || unicode.IsControl(r) {
			return "", errors.New("参数包含非法控制字符")
		}
		count++
		if count > maxRunes {
			return "", errors.New("参数过长")
		}
	}
	return s, nil
}

func validateVoiceGitRef(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if strings.HasPrefix(s, "-") {
		return "", errors.New("ref 不能以连字符开头")
	}
	if strings.Contains(s, ":") || strings.Contains(s, "@{") {
		return "", errors.New("ref 包含受限语法")
	}
	if !reVoiceSafeGitRef.MatchString(s) {
		return "", errors.New("ref 格式无效")
	}
	return s, nil
}

func validateVoiceGitRelPath(canonCwd, relPath string) (string, error) {
	rel := strings.TrimSpace(strings.ReplaceAll(relPath, "\\", "/"))
	if rel == "" || rel == "." {
		return "", nil
	}
	if strings.HasPrefix(rel, "-") {
		return "", errors.New("rel_path 不能以连字符开头")
	}
	for _, r := range rel {
		if r == 0 || r == '\r' || r == '\n' || unicode.IsControl(r) {
			return "", errors.New("rel_path 包含非法控制字符")
		}
		if r == '*' || r == '?' || r == '[' || r == ']' {
			return "", errors.New("rel_path 不允许通配符")
		}
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.Contains(rel, ":") {
		return "", errors.New("仅允许项目目录内的相对路径")
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", errors.New("拒绝包含上级目录跳转")
		}
		if strings.EqualFold(seg, ".git") || isSensitiveVoiceFileName(seg) {
			return "", errors.New("拒绝访问 .git 或敏感凭证路径")
		}
	}
	joined := filepath.Clean(filepath.Join(canonCwd, filepath.FromSlash(rel)))
	if joined != canonCwd && !isStrictSubpath(canonCwd, joined) {
		return "", errors.New("拒绝访问项目目录之外的路径")
	}
	if isBlockedDownloadFile(joined) || isSensitiveVoiceFileName(filepath.Base(joined)) {
		return "", errors.New("拒绝访问敏感凭证或系统保护文件")
	}
	if resolved, err := filepath.EvalSymlinks(joined); err == nil {
		resolved = filepath.Clean(resolved)
		if resolved != canonCwd && !isStrictSubpath(canonCwd, resolved) {
			return "", errors.New("符号链接指向项目目录之外")
		}
		if isBlockedDownloadFile(resolved) || isSensitiveVoiceFileName(filepath.Base(resolved)) {
			return "", errors.New("拒绝访问敏感凭证或系统保护文件")
		}
	}
	return rel, nil
}

func runReadOnlyGitCmd(ctx context.Context, cwd string, gitArgs ...string) (string, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, voiceGitCmdTimeout)
	defer cancel()

	fullArgs := make([]string, 0, len(gitArgs)+8)
	fullArgs = append(fullArgs,
		"--no-pager",
		"-c", "core.quotepath=false",
		"-c", "color.ui=false",
		"-c", "core.fsmonitor=false",
	)
	fullArgs = append(fullArgs, gitArgs...)

	cmd := exec.CommandContext(runCtx, "git", fullArgs...)
	cmd.Dir = cwd
	cmd.WaitDelay = 250 * time.Millisecond
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"LC_ALL=C",
		"LC_MESSAGES=C",
		"LANGUAGE=en_US",
	)
	configureHiddenCmd(cmd)

	var stdout, stderr cappedBuffer
	stdout.limit = voiceGitMaxOutBytes
	stderr.limit = 2048
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if runCtx.Err() == context.DeadlineExceeded {
		return "", stdout.truncated, errors.New("读取本地 Git 仓库超时")
	}
	if err != nil {
		errText := strings.TrimSpace(stderr.buf.String())
		lowErr := strings.ToLower(errText)
		if strings.Contains(lowErr, "not a git repository") {
			return "", false, errors.New("当前工作目录不是 Git 仓库")
		}
		if strings.Contains(lowErr, "does not have any commits yet") || strings.Contains(lowErr, "your current branch") && strings.Contains(lowErr, "does not have any commits") {
			return "", false, nil
		}
		if errText == "" {
			errText = err.Error()
		}
		return "", stdout.truncated, fmt.Errorf("git 查询失败: %s", truncateRunes(scrubVoiceToolOutput(errText), 180))
	}
	outBytes := trimIncompleteTrailingUTF8(stdout.buf.Bytes())
	return scrubVoiceToolOutput(strings.TrimSpace(string(outBytes))), stdout.truncated, nil
}

func (vc *voiceConciergeManager) toolReadProjectGit(ctx context.Context, args voiceReadGitArgs) string {
	meta := voiceTurnMetaFromContext(ctx)
	tabs := vc.listActiveTabs()
	tab, found, resolveErr := vc.resolveTargetTab(tabs, args.WTPID, args.TargetSession, meta.FocusWTPID, meta.UserText, false)
	if !found {
		// Fallback to fresh scan once so newly opened tabs or freshly updated aliases are found immediately.
		tabs = vc.listActiveTabsFresh()
		tab, found, resolveErr = vc.resolveTargetTab(tabs, args.WTPID, args.TargetSession, meta.FocusWTPID, meta.UserText, false)
	}
	if resolveErr != "" {
		return marshalToolJSON(map[string]any{"error": resolveErr})
	}
	if !found {
		return marshalToolJSON(map[string]any{"error": fmt.Sprintf("未找到 wt_pid=%d 的活跃会话", args.WTPID)})
	}
	rawCwd := strings.TrimSpace(tab.Cwd)
	if rawCwd == "" {
		return marshalToolJSON(map[string]any{"error": "该会话缺少工作目录"})
	}
	canonCwd, err := filepath.EvalSymlinks(rawCwd)
	if err != nil {
		return marshalToolJSON(map[string]any{"error": "工作目录不可访问"})
	}
	canonCwd = filepath.Clean(canonCwd)
	if isBlockedDownloadFile(canonCwd) {
		return marshalToolJSON(map[string]any{"error": "拒绝访问受保护目录"})
	}

	action := strings.ToLower(strings.TrimSpace(args.Action))
	if action == "" {
		action = "log"
	}
	relPath, err := validateVoiceGitRelPath(canonCwd, args.RelPath)
	if err != nil {
		return marshalToolJSON(map[string]any{"error": err.Error()})
	}

	var gitArgs []string
	switch action {
	case "log":
		limit := args.Limit
		if limit <= 0 {
			limit = voiceGitDefaultLimit
		}
		if limit > voiceGitMaxLimit {
			limit = voiceGitMaxLimit
		}
		since, serr := sanitizeGitFilterArg(args.Since, 64)
		if serr != nil {
			return marshalToolJSON(map[string]any{"error": "since " + serr.Error()})
		}
		author, aerr := sanitizeGitFilterArg(args.Author, 64)
		if aerr != nil {
			return marshalToolJSON(map[string]any{"error": "author " + aerr.Error()})
		}
		ref, rerr := validateVoiceGitRef(args.Ref)
		if rerr != nil {
			return marshalToolJSON(map[string]any{"error": rerr.Error()})
		}
		gitArgs = append(gitArgs,
			"log",
			"-n", strconv.Itoa(limit),
			"--no-ext-diff",
			"--no-textconv",
			"--date=format:%Y-%m-%d %H:%M",
			"--pretty=format:%h | %ad | %an | %s",
		)
		includeStat := limit <= 10
		if args.IncludeStat != nil {
			includeStat = *args.IncludeStat
		}
		if includeStat {
			gitArgs = append(gitArgs, "--stat", "--stat-width=80", "--stat-count=8")
		}
		if since != "" {
			gitArgs = append(gitArgs, "--since="+since)
		}
		if author != "" {
			gitArgs = append(gitArgs, "--author="+author)
		}
		if ref != "" {
			gitArgs = append(gitArgs, ref)
		}
		if relPath != "" {
			gitArgs = append(gitArgs, "--", relPath)
		}
	case "status":
		gitArgs = append(gitArgs, "status", "--short", "--branch")
		if relPath != "" {
			gitArgs = append(gitArgs, "--", relPath)
		}
	case "diff":
		gitArgs = append(gitArgs, "diff", "--stat", "--stat-width=80", "--no-ext-diff", "--no-textconv")
		if args.Staged {
			gitArgs = append(gitArgs, "--cached")
		}
		if relPath != "" {
			gitArgs = append(gitArgs, "--", relPath)
		}
	case "show":
		ref := strings.TrimSpace(args.Ref)
		if ref == "" {
			ref = "HEAD"
		}
		validRef, rerr := validateVoiceGitRef(ref)
		if rerr != nil {
			return marshalToolJSON(map[string]any{"error": rerr.Error()})
		}
		// Use `git log -1 <ref>^{commit}` (never raw `git show`) so blob/tree object SHAs
		// fail closed instead of printing raw historical file contents or returning empty output.
		gitArgs = append(gitArgs,
			"log",
			"-1",
			"--stat",
			"--stat-width=80",
			"--no-ext-diff",
			"--no-textconv",
			"--date=format:%Y-%m-%d %H:%M",
			"--format=Commit: %h%nAuthor: %an%nDate: %ad%nSubject: %s%n%b",
			validRef+"^{commit}",
		)
		if relPath != "" {
			gitArgs = append(gitArgs, "--", relPath)
		}
	case "branch":
		gitArgs = append(gitArgs, "branch", "--list", "--no-color", "-v")
	default:
		return marshalToolJSON(map[string]any{"error": "仅支持只读 action: log / status / diff / show / branch"})
	}

	out, truncated, runErr := runReadOnlyGitCmd(ctx, canonCwd, gitArgs...)
	if runErr != nil {
		return marshalToolJSON(map[string]any{"error": runErr.Error()})
	}

	branchName := ""
	if action == "log" || action == "diff" || action == "show" {
		// Fast O(1) .git/HEAD read eliminates spawning a 2nd git subprocess on Windows repos.
		branchName = readGitHeadBranchFast(canonCwd)
		skipRevParse := args.SkipBranchProbe || (action == "log" && args.IncludeStat != nil && !*args.IncludeStat)
		if branchName == "" && !skipRevParse {
			if b, _, berr := runReadOnlyGitCmd(ctx, canonCwd, "rev-parse", "--abbrev-ref", "HEAD"); berr == nil {
				branchName = strings.TrimSpace(b)
			}
		}
	}

	res := map[string]any{
		"wt_pid":      tab.WTPID,
		"project_dir": filepath.Base(canonCwd),
		"action":      action,
		"truncated":   truncated,
		"output":      out,
	}
	if branchName != "" {
		res["branch"] = branchName
	}
	if out == "" {
		switch action {
		case "diff":
			if args.Staged {
				res["summary_hint"] = "暂存区没有改动"
			} else {
				res["summary_hint"] = "工作区没有未暂存改动"
			}
		case "log":
			res["summary_hint"] = "没有匹配条件的提交记录"
		}
	}
	return marshalToolJSON(res)
}

// readGitHeadBranchFast reads the current branch directly from .git/HEAD (supporting both
// standard repositories and git worktree/submodule .git pointer files) without spawning a
// second git child process. Returns "" if unreadable so callers may fall back when desired.
func readGitHeadBranchFast(cwd string) string {
	dir := filepath.Clean(strings.TrimSpace(cwd))
	if dir == "" {
		return ""
	}
	for depth := 0; depth < 16; depth++ {
		dotGit := filepath.Join(dir, ".git")
		info, err := os.Stat(dotGit)
		if err == nil {
			gitDir := dotGit
			if !info.IsDir() {
				if !info.Mode().IsRegular() {
					return ""
				}
				if isBlockedDownloadFile(dotGit) {
					return ""
				}
				// Git worktree or submodule pointer file: "gitdir: <path>"
				rawPtr, rerr := readFileBounded(dotGit, 1024)
				if rerr != nil {
					return ""
				}
				line := strings.TrimSpace(string(rawPtr))
				if idx := strings.IndexAny(line, "\r\n"); idx >= 0 {
					line = strings.TrimSpace(line[:idx])
				}
				low := strings.ToLower(line)
				if !strings.HasPrefix(low, "gitdir:") {
					return ""
				}
				target := strings.TrimSpace(line[len("gitdir:"):])
				if target == "" || strings.ContainsFunc(target, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
					return ""
				}
				if filepath.IsAbs(target) {
					gitDir = filepath.Clean(target)
				} else {
					gitDir = filepath.Clean(filepath.Join(dir, filepath.FromSlash(target)))
				}
			}
			headPath := filepath.Join(gitDir, "HEAD")
			if isBlockedDownloadFile(gitDir) || isBlockedDownloadFile(headPath) {
				return ""
			}
			headRaw, herr := readFileBounded(headPath, 512)
			if herr != nil {
				return ""
			}
			headLine := strings.TrimSpace(string(headRaw))
			if idx := strings.IndexAny(headLine, "\r\n"); idx >= 0 {
				headLine = strings.TrimSpace(headLine[:idx])
			}
			if strings.HasPrefix(headLine, "ref:") {
				ref := strings.TrimSpace(strings.TrimPrefix(headLine, "ref:"))
				if strings.HasPrefix(ref, "refs/heads/") {
					ref = strings.TrimPrefix(ref, "refs/heads/")
				}
				if isSafeVoiceGitBranchName(ref) {
					return ref
				}
				return ""
			}
			if isHexCommitHash(headLine) {
				return "HEAD"
			}
			return ""
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

func readFileBounded(path string, maxBytes int64) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		if err != nil {
			return nil, err
		}
		return nil, os.ErrInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fst, err := f.Stat()
	if err != nil || !fst.Mode().IsRegular() {
		if err != nil {
			return nil, err
		}
		return nil, os.ErrInvalid
	}
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func isHexCommitHash(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func isSafeVoiceGitBranchName(name string) bool {
	if name == "" || len([]rune(name)) > 128 {
		return false
	}
	for _, r := range name {
		if r <= 0x20 || r == 0x7f || r == '<' || r == '>' || r == '"' || r == '\'' || r == '`' || r == '\\' {
			return false
		}
	}
	return true
}
