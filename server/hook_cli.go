package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	maxHookStdinBytes          = 256 * 1024
	hookPeerQueryTimeout       = 300 * time.Millisecond
	collabStateMaxAge          = 24 * time.Hour
	roleInjectStateMaxAge      = 7 * 24 * time.Hour
	roleAnchorReminderInterval = 15
	agyHookEntryName           = "iflyterm"
)

var (
	hookConvIDCamelFallbackRe    = regexp.MustCompile(`"conversationId"\s*:\s*"([^"\\]+)"`)
	hookConvIDFallbackRe         = regexp.MustCompile(`"conversation_id"\s*:\s*"([^"\\]+)"`)
	hookSessionIDFallbackRe      = regexp.MustCompile(`"session_id"\s*:\s*"([^"\\]+)"`)
	hookToolNameFallbackRe       = regexp.MustCompile(`"(?:tool_name|toolName)"\s*:\s*"([^"\\]+)"`)
	hookToolCmdFallbackRe        = regexp.MustCompile(`"(?:CommandLine|command_line|command|cmd)"\s*:\s*"((?:[^"\\]|\\.)+)"`)
	hookTargetPathFallbackRe     = regexp.MustCompile(`"(?:TargetFile|target_file|file_path|filePath|Path|path|notebook_path|notebookPath|AbsolutePath|absolute_path|SearchPath|search_path|Directory|directory)"\s*:\s*"((?:[^"\\]|\\.)+)"`)
	hookAgentIDFallbackRe        = regexp.MustCompile(`"(?:agent_id|agentId)"\s*:\s*"([^"\\]+)"`)
	hookTranscriptPathFallbackRe = regexp.MustCompile(`"(?:transcript_path|transcriptPath)"\s*:\s*"((?:[^"\\]|\\.)+)"`)
	hookCurrentPIDFn             = func() uint32 { return uint32(os.Getpid()) }

	// Federation PreToolUse hard-guard Shell patterns (P0-2, P0-3).
	reFedForbiddenMgmtCmd     = regexp.MustCompile(`(?i)(?:^|[\s;|&()'"\\/` + "`" + `])(?:iflyterm|wt-mirror)(?:\.exe)?\s+(?:host|expose|hook|relay|devices|web|web-daemon)\b`)
	reFedForbiddenLocalURL    = regexp.MustCompile(`(?i)(?:127\.\d{1,3}(?:\.\d{1,3}){0,2}\s*:\s*\d{2,5}|localhost\s*:\s*\d{2,5}|\[::1\]\s*:\s*\d{2,5}|::ffff:127\.\d{1,3}\.\d{1,3}\.\d{1,3}|0\.0\.0\.0\s*:\s*\d{2,5}|\b0x7f[0-9a-f.]*\b|\b2130706433\b)`)
	reFedForbiddenFilesCmd    = regexp.MustCompile(`(?i)(?:web\.json|admin\.json|web-token|hook-token|hooks\.json|settings\.json|relay-config\.json|relay-identity\.(?:key|crt)|paired_hosts\.json|authorized_devices\.json|fed-turn-state|fed-exposures\.json|fed-config\.json|fed-reqs(?:-state)?\.json|fed-audit\.jsonl|wt-mirror[\\/]|\.ssh[\\/]|id_rsa|id_ed25519|\.aws[\\/]|\.kube[\\/]|\.gnupg[\\/])`)
	reFedForbiddenEnvStateCmd = regexp.MustCompile(`(?i)(?:(?:localappdata|iflyterm_state_dir|wt_mirror_state_dir)[^\r\n]*(?:wt-mirror|iflyterm|\.json|token)|(?:^|[\s;&|])(?:export\s+|set\s+|unset\s+|env\s+-u\s+|remove-item\s+env:|del\s+env:|\$env:)?(?:iflyterm_wt_pid|antigravity_conversation_id)\s*(?:=|$|[\s;&|]))`)
	reFedDangerousShellCmd    = regexp.MustCompile(`(?i)(?:\bgit\s+push\b[^\r\n]*(?:--force|-f\b|--force-with-lease)|\brm\s+-[a-z]*r[a-z]*f|\brm\s+-[a-z]*f[a-z]*r|\bremove-item\b[^\r\n]*-recurse[^\r\n]*-force|\brmdir\s+/s\b|\bschtasks\b|\b(?:register|start|stop|unregister)-scheduledtask\b|\bsystemctl\b|\blaunchctl\b|\bsc\.exe\b|\b(?:curl|wget|scp|sftp|rsync|ncat|invoke-webrequest|invoke-restmethod|iwr|irm)\b|(?:^|[;&|(\s])-(?:enc|encodedcommand)\b|\bfrombase64string\b|\b(?:iex|invoke-expression)\b)`)
)

// runHookCLI installs, removes, or triggers Antigravity / Claude CLI lifecycle hooks.
func runHookCLI(args []string) int {
	if len(args) == 0 {
		fmt.Println("用法: iflyterm hook install|uninstall|notify [--cli agy|claude] [--port 7681] [--event PreToolUse]")
		return 1
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	if sub == "notify" {
		return runHookNotify(args[1:])
	}
	port := 7681
	for i := 1; i < len(args); i++ {
		if (args[i] == "--port" || args[i] == "-p") && i+1 < len(args) {
			if p, err := strconv.Atoi(args[i+1]); err == nil && p > 0 && p < 65536 {
				port = p
			}
			i++
		}
	}

	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		fmt.Fprintf(os.Stderr, "无法获取用户目录: %v\n", err)
		return 1
	}
	agyLegacyDir := filepath.Join(home, ".gemini", "antigravity-cli")
	agyLegacyHooksPath := filepath.Join(agyLegacyDir, "hooks.json")
	agyConfigDir := filepath.Join(home, ".gemini", "config")
	agyHooksPath := filepath.Join(agyConfigDir, "hooks.json")
	claudeDir := filepath.Join(home, ".claude")
	claudeSettingsPath := filepath.Join(claudeDir, "settings.json")

	exePath, exeErr := os.Executable()
	if exeErr != nil || strings.TrimSpace(exePath) == "" {
		exePath = "iflyterm"
	}
	var legacyScriptPaths []string
	if runtime.GOOS == "windows" {
		legacyScriptPaths = append(legacyScriptPaths, filepath.Join(stateRootDir(), "agy-wt-bridge.ps1"))
		if exeErr == nil && strings.TrimSpace(exePath) != "" {
			legacyScriptPaths = append(legacyScriptPaths, filepath.Join(filepath.Dir(exePath), "agy-wt-bridge.ps1"))
		}
	} else {
		legacyScriptPaths = append(legacyScriptPaths, filepath.Join(home, ".local", "bin", "iflyterm-hook.sh"))
	}

	// Use the native Go subcommand directly (~15ms cold start vs 1.5-2.5s for pwsh.exe)
	// so hooks never time out under load and never expose hook-token in process argv.
	// Keep all trailing flags free of quotes/spaces for Windows cmd /c safety.
	buildCmdPrefix := func(cliKind string) string {
		if runtime.GOOS == "windows" {
			return fmt.Sprintf(`"%s" hook notify --cli %s --port %d --event `, exePath, cliKind, port)
		}
		return fmt.Sprintf("'%s' hook notify --cli %s --port %d --event ", escapePOSIXSingleQuote(exePath), cliKind, port)
	}

	isDir := func(p string) bool {
		fi, err := os.Stat(p)
		return err == nil && fi.IsDir()
	}

	switch sub {
	case "install":
		hasAgy := isDir(agyLegacyDir) || isDir(agyConfigDir)
		hasClaude := isDir(claudeDir)
		if !hasAgy && !hasClaude {
			fmt.Printf("未检测到 Antigravity CLI (%s / %s) 或 Claude Code (%s) 目录，跳过 Hook 安装。\n", agyConfigDir, agyLegacyDir, claudeDir)
			return 0
		}
		if hasAgy {
			if err := os.MkdirAll(agyConfigDir, 0700); err != nil {
				fmt.Fprintf(os.Stderr, "创建 Antigravity 配置目录 (%s) 失败: %v\n", agyConfigDir, err)
				return 1
			}
			if err := mergeAgyHooksJSON(agyHooksPath, buildCmdPrefix("agy"), true); err != nil {
				fmt.Fprintf(os.Stderr, "更新 Antigravity CLI (%s) 失败: %v\n", agyHooksPath, err)
				return 1
			}
			// Clean any legacy iFlyTerm hooks previously written under ~/.gemini/antigravity-cli/hooks.json.
			if _, err := os.Stat(agyLegacyHooksPath); err == nil {
				_ = mergeHooksJSON(agyLegacyHooksPath, "", false)
			}
			fmt.Printf("已为 Antigravity CLI 安装 Hook: %s\n", agyHooksPath)
		}
		if hasClaude {
			if err := mergeHooksJSON(claudeSettingsPath, buildCmdPrefix("claude"), true); err != nil {
				fmt.Fprintf(os.Stderr, "更新 Claude Code (%s) 失败: %v\n", claudeSettingsPath, err)
				return 1
			}
			fmt.Printf("已为 Claude Code 安装 Hook: %s\n", claudeSettingsPath)
		}
		for _, lp := range legacyScriptPaths {
			_ = os.Remove(lp)
		}
		return 0

	case "uninstall":
		if _, err := os.Stat(agyHooksPath); err == nil {
			if err := mergeAgyHooksJSON(agyHooksPath, "", false); err != nil {
				fmt.Fprintf(os.Stderr, "清理 Antigravity CLI (%s) 失败: %v\n", agyHooksPath, err)
				return 1
			}
		}
		if _, err := os.Stat(agyLegacyHooksPath); err == nil {
			_ = mergeHooksJSON(agyLegacyHooksPath, "", false)
		}
		if _, err := os.Stat(claudeSettingsPath); err == nil {
			if err := mergeHooksJSON(claudeSettingsPath, "", false); err != nil {
				fmt.Fprintf(os.Stderr, "清理 Claude Code (%s) 失败: %v\n", claudeSettingsPath, err)
				return 1
			}
		}
		for _, lp := range legacyScriptPaths {
			_ = os.Remove(lp)
		}
		fmt.Println("已移除 iFlyTerm CLI Hook 配置。")
		return 0

	default:
		fmt.Fprintf(os.Stderr, "未知 hook 子命令: %s\n", sub)
		return 1
	}
}

type hookStdinInfo struct {
	ConvID           string
	InvocationNum    int
	ParsedJSON       bool
	StdinTimedOut    bool
	StdinTruncated   bool
	Cwd              string
	WorkspacePath    string
	DetectedCLI      string         // "agy" | "claude" | ""
	NotificationType string         // Claude Code Notification hook notification_type (e.g. "permission_prompt", "elicitation_dialog")
	Source           string         // Claude Code SessionStart source (e.g. "startup", "resume", "clear", "compact")
	ToolName         string         // PreToolUse tool_name / toolName
	ToolCommand      string         // PreToolUse extracted shell CommandLine / command / cmd (P0-3)
	ToolArgs         map[string]any // PreToolUse merged tool_input / toolInput / arguments
	ToolTargetPaths  []string       // PreToolUse extracted target file paths
	AgentID          string         // Claude Code subagent agent_id
	AgentType        string         // Claude Code subagent agent_type
	TranscriptPath   string         // Claude Code transcript_path
}

func resolveHookConvAndCLI(cliFlag, envAgyConvID string, info hookStdinInfo) (convID, cliKind string) {
	cliKind = strings.ToLower(strings.TrimSpace(cliFlag))
	if cliKind == "" {
		if info.DetectedCLI != "" {
			cliKind = info.DetectedCLI
		} else if strings.TrimSpace(envAgyConvID) != "" {
			cliKind = "agy"
		}
	}
	if cliKind == "claude" {
		// Never let an inherited ANTIGRAVITY_CONVERSATION_ID hijack a Claude Code subshell hook.
		return strings.TrimSpace(info.ConvID), cliKind
	}
	if cid := strings.TrimSpace(info.ConvID); cid != "" {
		return cid, cliKind
	}
	return strings.TrimSpace(envAgyConvID), cliKind
}

// runHookNotify reports the current CLI conversation lifecycle event to the local daemon
// in a single fast native Go process (~15ms), optionally emits dynamic collaboration context
// on SessionStart / PreInvocation(0) / UserPromptSubmit, and always exits 0 (fail-open).
func runHookNotify(args []string) int {
	event := "PreToolUse"
	cliFlag := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--port", "-p":
			// Accepted for backward compatibility with existing hook commands; live daemon port
			// is always resolved via discoverLocalWebPort() so stopped daemons never stall or leak tokens.
			if i+1 < len(args) {
				i++
			}
		case "--event", "-e":
			if i+1 < len(args) {
				if ev := strings.TrimSpace(args[i+1]); ev != "" {
					event = ev
				}
				i++
			}
		case "--cli":
			if i+1 < len(args) {
				cliFlag = strings.ToLower(strings.TrimSpace(args[i+1]))
				i++
			}
		default:
			if !strings.HasPrefix(args[i], "-") && event == "PreToolUse" {
				if ev := strings.TrimSpace(args[i]); ev != "" {
					event = ev
				}
			}
		}
	}

	info := parseHookStdin(os.Stdin)
	convID, cliKind := resolveHookConvAndCLI(cliFlag, os.Getenv("ANTIGRAVITY_CONVERSATION_ID"), info)

	wtPID := parseEnvWTPID()
	notifyPort := discoverLocalWebPort()

	if isValidConvID(convID) && notifyPort > 0 {
		tokPath := filepath.Join(stateRootDirReadOnly(), "hook-token")
		hookTok := ""
		if raw, err := os.ReadFile(tokPath); err == nil {
			hookTok = strings.TrimSpace(string(raw))
		}
		hookCwd, hookLaunchCmd := extractHookSessionMeta(cliKind, convID, info)
		isSub := isSubagentHookInvocation(cliKind, convID, info)
		_ = postHookNotificationPayload(
			fmt.Sprintf("http://127.0.0.1:%d/api/agy/hook", notifyPort),
			hookTok,
			hookNotifyPayload{
				WTPID:            wtPID,
				AgyPID:           uint32(os.Getpid()),
				ConvID:           convID,
				Event:            event,
				NotificationType: info.NotificationType,
				Cwd:              hookCwd,
				LaunchCmd:        hookLaunchCmd,
				IsSubagent:       isSub,
			},
		)
	}

	maybeHandleHookOutput(os.Stdout, cliKind, event, stateRootDirReadOnly(), wtPID, convID, info, time.Now())
	return 0
}

func parseHookStdin(stdin *os.File) hookStdinInfo {
	if stdin == nil {
		return hookStdinInfo{}
	}
	fi, err := stdin.Stat()
	if err != nil || (fi.Mode()&os.ModeCharDevice) != 0 {
		return hookStdinInfo{}
	}
	dataCh := make(chan []byte, 1)
	go func() {
		buf, _ := io.ReadAll(io.LimitReader(stdin, maxHookStdinBytes+1))
		dataCh <- buf
	}()
	var raw []byte
	select {
	case raw = <-dataCh:
	case <-time.After(200 * time.Millisecond):
		return hookStdinInfo{StdinTimedOut: true}
	}
	truncated := len(raw) > maxHookStdinBytes
	if truncated {
		raw = raw[:maxHookStdinBytes]
	}
	info := parseHookStdinBytes(raw)
	info.StdinTruncated = truncated
	return info
}

func extractToolTargetPathsFromInput(input map[string]any) []string {
	if len(input) == 0 {
		return nil
	}
	pathKeys := []string{
		"TargetFile", "target_file",
		"TargetDir", "target_dir",
		"file_path", "filePath",
		"Path", "path",
		"notebook_path", "notebookPath",
		"AbsolutePath", "absolute_path",
		"Destination", "destination",
		"SearchPath", "search_path",
		"SearchDirectory", "search_directory",
		"SearchRoot", "search_root",
		"Directory", "directory",
		"DirectoryPath", "directory_path",
		"Dir", "dir",
		"Root", "root",
		"Cwd", "cwd",
	}
	seen := make(map[string]bool)
	var out []string
	addPath := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, k := range pathKeys {
		if v, ok := input[k]; ok {
			if s, ok := v.(string); ok {
				addPath(s)
			}
		}
	}
	return out
}

func extractToolCommandFromInput(input map[string]any) string {
	if len(input) == 0 {
		return ""
	}
	for _, k := range []string{"CommandLine", "command_line", "command", "Command", "cmd", "Cmd", "script"} {
		if v, ok := input[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func parseHookStdinBytes(raw []byte) hookStdinInfo {
	if len(bytes.TrimSpace(raw)) == 0 {
		return hookStdinInfo{}
	}
	var payload struct {
		ConversationIDCamel string         `json:"conversationId"`
		ConversationIDSnake string         `json:"conversation_id"`
		SessionID           string         `json:"session_id"`
		InvocationNum       int            `json:"invocationNum"`
		Cwd                 string         `json:"cwd"`
		WorkspacePaths      []string       `json:"workspacePaths"`
		NotificationType    string         `json:"notification_type"`
		Source              string         `json:"source"`
		ToolNameSnake       string         `json:"tool_name"`
		ToolNameCamel       string         `json:"toolName"`
		ToolInputSnake      map[string]any `json:"tool_input"`
		ToolInputCamel      map[string]any `json:"toolInput"`
		Arguments           map[string]any `json:"arguments"`
		AgentIDSnake        string         `json:"agent_id"`
		AgentIDCamel        string         `json:"agentId"`
		AgentTypeSnake      string         `json:"agent_type"`
		AgentTypeCamel      string         `json:"agentType"`
		TranscriptPathSnake string         `json:"transcript_path"`
		TranscriptPathCamel string         `json:"transcriptPath"`
	}
	if err := json.Unmarshal(raw, &payload); err == nil {
		out := hookStdinInfo{
			ParsedJSON:       true,
			InvocationNum:    payload.InvocationNum,
			Cwd:              strings.TrimSpace(payload.Cwd),
			NotificationType: strings.TrimSpace(payload.NotificationType),
			Source:           strings.TrimSpace(payload.Source),
			AgentID:          strings.TrimSpace(payload.AgentIDSnake),
			AgentType:        strings.TrimSpace(payload.AgentTypeSnake),
			TranscriptPath:   strings.TrimSpace(payload.TranscriptPathSnake),
		}
		if out.AgentID == "" {
			out.AgentID = strings.TrimSpace(payload.AgentIDCamel)
		}
		if out.AgentType == "" {
			out.AgentType = strings.TrimSpace(payload.AgentTypeCamel)
		}
		if out.TranscriptPath == "" {
			out.TranscriptPath = strings.TrimSpace(payload.TranscriptPathCamel)
		}
		if payload.ToolNameSnake != "" {
			out.ToolName = strings.TrimSpace(payload.ToolNameSnake)
		} else if payload.ToolNameCamel != "" {
			out.ToolName = strings.TrimSpace(payload.ToolNameCamel)
		}
		if len(payload.ToolInputSnake) > 0 {
			out.ToolTargetPaths = append(out.ToolTargetPaths, extractToolTargetPathsFromInput(payload.ToolInputSnake)...)
			if out.ToolCommand == "" {
				out.ToolCommand = extractToolCommandFromInput(payload.ToolInputSnake)
			}
			out.ToolArgs = payload.ToolInputSnake
		}
		if len(payload.ToolInputCamel) > 0 {
			out.ToolTargetPaths = append(out.ToolTargetPaths, extractToolTargetPathsFromInput(payload.ToolInputCamel)...)
			if out.ToolCommand == "" {
				out.ToolCommand = extractToolCommandFromInput(payload.ToolInputCamel)
			}
			if out.ToolArgs == nil {
				out.ToolArgs = payload.ToolInputCamel
			}
		}
		if len(payload.Arguments) > 0 {
			out.ToolTargetPaths = append(out.ToolTargetPaths, extractToolTargetPathsFromInput(payload.Arguments)...)
			if out.ToolCommand == "" {
				out.ToolCommand = extractToolCommandFromInput(payload.Arguments)
			}
			if out.ToolArgs == nil {
				out.ToolArgs = payload.Arguments
			}
		}
		if len(payload.WorkspacePaths) > 0 {
			out.WorkspacePath = strings.TrimSpace(payload.WorkspacePaths[0])
		}
		switch {
		case strings.TrimSpace(payload.ConversationIDCamel) != "":
			out.ConvID = strings.TrimSpace(payload.ConversationIDCamel)
			out.DetectedCLI = "agy"
		case strings.TrimSpace(payload.ConversationIDSnake) != "":
			out.ConvID = strings.TrimSpace(payload.ConversationIDSnake)
		case strings.TrimSpace(payload.SessionID) != "":
			out.ConvID = "claude:" + strings.TrimSpace(payload.SessionID)
			out.DetectedCLI = "claude"
		}
		return out
	}

	// Fallback for massive PreToolUse payloads truncated at maxHookStdinBytes:
	// session_id / conversation_id / conversationId appear near the start of JSON stdin.
	// Restrict to the first 2KB and pick whichever valid field appears earliest so a nested
	// tool_input "conversation_id" cannot hijack the top-level identifier.
	scan := raw
	if len(scan) > 2048 {
		scan = scan[:2048]
	}
	type matchCand struct {
		pos int
		val string
		cli string
	}
	best := matchCand{pos: -1}
	consider := func(re *regexp.Regexp, prefix, cli string) {
		idx := re.FindSubmatchIndex(scan)
		if len(idx) != 4 {
			return
		}
		v := strings.TrimSpace(string(scan[idx[2]:idx[3]]))
		if v == "" {
			return
		}
		if best.pos < 0 || idx[0] < best.pos {
			best = matchCand{pos: idx[0], val: prefix + v, cli: cli}
		}
	}
	consider(hookConvIDCamelFallbackRe, "", "agy")
	consider(hookConvIDFallbackRe, "", "")
	consider(hookSessionIDFallbackRe, "claude:", "claude")

	metaScan := raw
	if len(metaScan) > 4096 {
		metaScan = metaScan[:4096]
	}
	var out hookStdinInfo
	if best.pos >= 0 {
		out.ConvID = best.val
		out.DetectedCLI = best.cli
	}
	if m := hookToolNameFallbackRe.FindSubmatch(metaScan); len(m) == 2 {
		out.ToolName = strings.TrimSpace(string(m[1]))
	}
	if m := hookToolCmdFallbackRe.FindSubmatch(metaScan); len(m) == 2 {
		var unquoted string
		if json.Unmarshal([]byte(`"`+string(m[1])+`"`), &unquoted) == nil {
			out.ToolCommand = strings.TrimSpace(unquoted)
		} else {
			out.ToolCommand = strings.TrimSpace(string(m[1]))
		}
	}
	if m := hookAgentIDFallbackRe.FindSubmatch(metaScan); len(m) == 2 {
		out.AgentID = strings.TrimSpace(string(m[1]))
	}
	if m := hookTranscriptPathFallbackRe.FindSubmatch(metaScan); len(m) == 2 {
		var unquoted string
		if json.Unmarshal([]byte(`"`+string(m[1])+`"`), &unquoted) == nil {
			out.TranscriptPath = strings.TrimSpace(unquoted)
		} else {
			out.TranscriptPath = strings.TrimSpace(string(m[1]))
		}
	}
	if matches := hookTargetPathFallbackRe.FindAllSubmatch(metaScan, 4); len(matches) > 0 {
		for _, m := range matches {
			if len(m) == 2 {
				var unquoted string
				if json.Unmarshal([]byte(`"`+string(m[1])+`"`), &unquoted) == nil {
					if p := strings.TrimSpace(unquoted); p != "" {
						out.ToolTargetPaths = append(out.ToolTargetPaths, p)
					}
				}
			}
		}
	}
	return out
}

// extractHookConvID keeps compatibility with existing unit tests and callers.
func extractHookConvID(envConvID string, stdin *os.File) string {
	if s := strings.TrimSpace(envConvID); s != "" {
		return s
	}
	return parseHookStdin(stdin).ConvID
}

func buildCollabSessionStartPrompt(wtPID uint32, shortCode string) string {
	selfDesc := fmt.Sprintf("wt_pid=%d", wtPID)
	if shortCode != "" {
		selfDesc += fmt.Sprintf(", short=#%s", shortCode)
	}
	return fmt.Sprintf(`[iFlyTerm Multi-Session Collaboration]
当前会话运行于 iFlyTerm 托管终端（%s），支持通过原生 CLI 与同机其他活跃会话协同：
- 查询同工作树并发会话：iflyterm peer list --same-repo
- 向指定会话发送消息：iflyterm peer send [--req <id> --kind req|ack|ping|done] <pid|short_id> "<内容>"
- 查询目标会话/请求状态：iflyterm peer status <pid|short_id> / iflyterm peer req status <req_id>

并发工作区隔离规范：
1. 若检测到当前 Git 工作区存在非本会话产生的未提交改动、文件变更或新提交，应立即暂停对重叠文件的写入，严禁覆盖他人改动或使用 git add -A。
2. 主动执行 iflyterm peer list --same-repo 定位并发会话，通过 iflyterm peer send 携带请求编号 [REQ-<4位短码>-<序号>] 协商文件所有权与分工；接收方须在回执与结论中原样保留该编号（[ACK REQ-...] / [DONE REQ-...]）。
3. 协商完成后仅修改各自负责的文件，提交时使用精确路径 git add <files>；追问前请先通过 iflyterm peer req status <req_id> 检查状态，终态 DONE 通知由服务端自动结单，无需回复自然语言二次确认。`, selfDesc)
}

func buildWorkspacePeerNotice(peers []AgyTabSummary) string {
	parts := make([]string, 0, len(peers))
	for _, p := range peers {
		code := peerShortCode(p.ConversationID)
		if code != "" {
			code = "#" + code
		} else {
			code = fmt.Sprintf("pid:%d", p.WTPID)
		}
		if al := strings.TrimSpace(p.Alias); al != "" {
			code = fmt.Sprintf("@%s(%s)", al, code)
		}
		if p.Role != nil && strings.TrimSpace(p.Role.Badge) != "" {
			code = fmt.Sprintf("%s [%s]", code, strings.TrimSpace(p.Role.Badge))
		}
		state := p.RunState
		if state == "" {
			state = "idle"
		}
		title := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(p.Title, "\r", " "), "\n", " "))
		if len([]rune(title)) > 36 {
			title = string([]rune(title)[:36]) + "…"
		}
		if title != "" {
			parts = append(parts, fmt.Sprintf("%s (wt_pid=%d, state=%s, title=%q)", code, p.WTPID, state, title))
		} else {
			parts = append(parts, fmt.Sprintf("%s (wt_pid=%d, state=%s)", code, p.WTPID, state))
		}
	}
	firstTarget := fmt.Sprintf("%d", peers[0].WTPID)
	return fmt.Sprintf("[iFlyTerm Workspace Notice] 检测到当前 Git 工作树存在并发活跃会话：%s。在修改共享文件或执行 git commit 前，请先通过 iflyterm peer send %s 确认文件边界。",
		strings.Join(parts, "；"), firstTarget)
}

func buildPeerSetSignature(peers []AgyTabSummary) string {
	if len(peers) == 0 {
		return ""
	}
	parts := make([]string, 0, len(peers))
	for _, p := range peers {
		entry := fmt.Sprintf("%d:%s", p.WTPID, strings.TrimSpace(p.ConversationID))
		if al := strings.TrimSpace(p.Alias); al != "" {
			entry += ":@" + al
		}
		if p.Role != nil && strings.TrimSpace(p.Role.Badge) != "" {
			entry += ":" + strings.TrimSpace(p.Role.RoleID) + ":" + strings.TrimSpace(p.Role.Badge)
		}
		parts = append(parts, entry)
	}
	return strings.Join(parts, "|")
}

func collabStateFilePath(stateDir, convID string, wtPID uint32) string {
	key := strings.TrimSpace(convID)
	if key == "" {
		key = fmt.Sprintf("wt-%d", wtPID)
	}
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(stateDir, "collab-state", hex.EncodeToString(sum[:12])+".json")
}

func loadAndPruneCollabSignature(stateDir, convID string, wtPID uint32, now time.Time) (string, string) {
	dir := filepath.Join(stateDir, "collab-state")
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > collabStateMaxAge {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	path := collabStateFilePath(stateDir, convID, wtPID)
	raw, err := os.ReadFile(path)
	if err != nil {
		return path, ""
	}
	var st struct {
		Signature string `json:"signature"`
	}
	if json.Unmarshal(raw, &st) != nil {
		return path, ""
	}
	return path, st.Signature
}

func saveCollabSignature(path, sig string, now time.Time) {
	if sig == "" {
		_ = os.Remove(path)
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return
	}
	raw, err := json.Marshal(map[string]any{
		"signature":  sig,
		"updated_at": now.Unix(),
	})
	if err != nil {
		return
	}
	_ = atomicWriteFile(path, raw)
}

func writeHookInjectJSON(w io.Writer, cliKind, event, msg string) {
	if w == nil || strings.TrimSpace(msg) == "" {
		return
	}
	switch cliKind {
	case "agy":
		out := map[string]any{
			"injectSteps": []any{
				map[string]any{
					"systemMessage": map[string]any{
						"systemMessage": msg,
					},
				},
			},
		}
		if b, err := json.Marshal(out); err == nil {
			_, _ = w.Write(append(b, '\n'))
		}
	case "claude":
		evName := event
		if strings.EqualFold(event, "sessionstart") {
			evName = "SessionStart"
		} else if strings.EqualFold(event, "userpromptsubmit") {
			evName = "UserPromptSubmit"
		}
		out := map[string]any{
			"hookSpecificOutput": map[string]any{
				"hookEventName":     evName,
				"additionalContext": msg,
			},
		}
		if b, err := json.Marshal(out); err == nil {
			_, _ = w.Write(append(b, '\n'))
		}
	}
}

type roleInjectState struct {
	InjectedRev      uint64 `json:"injected_rev"`
	InjectedRoleID   string `json:"injected_role_id,omitempty"`
	InjectedBadge    string `json:"injected_badge,omitempty"`
	TurnsSinceInject int    `json:"turns_since_inject"`
	CompactCount     int    `json:"compact_count"`
	UpdatedAt        int64  `json:"updated_at"`
}

func roleInjectStateFilePath(stateDir, stateKey string) string {
	sum := sha256.Sum256([]byte(stateKey))
	return filepath.Join(stateDir, "role-inject-state", hex.EncodeToString(sum[:])+".json")
}

func loadAndPruneRoleInjectState(stateDir, stateKey string, now time.Time) (string, roleInjectState) {
	dir := filepath.Join(stateDir, "role-inject-state")
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > roleInjectStateMaxAge {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	p := roleInjectStateFilePath(stateDir, stateKey)
	raw, err := os.ReadFile(p)
	if err != nil {
		return p, roleInjectState{}
	}
	var st roleInjectState
	if json.Unmarshal(raw, &st) != nil {
		return p, roleInjectState{}
	}
	return p, st
}

func saveRoleInjectState(filePath string, st roleInjectState, now time.Time) {
	if filePath == "" {
		return
	}
	st.UpdatedAt = now.Unix()
	if err := os.MkdirAll(filepath.Dir(filePath), 0700); err != nil {
		return
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return
	}
	_ = atomicWriteFile(filePath, raw)
}

func buildRoleFullPrompt(role SessionRole) string {
	role = effectiveSessionRole(role)
	var b strings.Builder
	fmt.Fprintf(&b, "[iFlyTerm Session Role: %s (%s)]\n%s", role.Badge, role.RoleID, role.Prompt)
	if strings.TrimSpace(role.ExtraConstraints) != "" {
		b.WriteString("\n附加临时约束：\n")
		b.WriteString(strings.TrimSpace(role.ExtraConstraints))
	}
	b.WriteString("\n")
	b.WriteString(roleSelfManageGuidance)
	return b.String()
}

func buildRoleAnchorReminder(role SessionRole) string {
	return fmt.Sprintf("[iFlyTerm Role Reminder] 当前会话角色仍为【%s】（%s），请持续遵守既定角色职责与约束。", role.Badge, role.RoleID)
}

func buildRoleClearedNotice() string {
	return "[iFlyTerm Session Role Cleared] 当前会话角色限制已解除，恢复为常规默认助手模式。"
}

func isAgyCompactTranscriptLine(line []byte) bool {
	hasCheckpoint := bytes.Contains(line, []byte(`"CHECKPOINT"`))
	hasSummary := bytes.Contains(line, []byte("<CONTEXT_SUMMARY>"))
	if !hasCheckpoint && !hasSummary {
		return false
	}
	var st struct {
		Type    string `json:"type"`
		Source  string `json:"source"`
		Content string `json:"content"`
	}
	if json.Unmarshal(line, &st) != nil {
		return false
	}
	if st.Type == "CHECKPOINT" {
		return true
	}
	return st.Type == "USER_INPUT" && st.Source == "USER_EXPLICIT" && strings.Contains(st.Content, "<CONTEXT_SUMMARY>")
}

func countAgyContextSummaries(convID string) int {
	prov, _ := splitConvID(convID)
	if !isValidConvID(convID) || !isAgyFamilyProvider(prov) {
		return 0
	}
	tp := agyTranscriptPathForConvID(convID)
	f, err := os.Open(tp)
	if err != nil {
		return 0
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 32*1024)
	count := 0
	for {
		line, rerr := reader.ReadBytes('\n')
		if len(line) > 0 && isAgyCompactTranscriptLine(bytes.TrimSpace(line)) {
			count++
		}
		if rerr != nil {
			break
		}
	}
	return count
}

// isSubagentHookInvocation strictly identifies background subagents, /btw side branches,
// and non-interactive child CLI invocations so they NEVER inherit parent session roles or guard_write.
func isSubagentHookInvocation(cliKind, convID string, info hookStdinInfo) bool {
	if strings.TrimSpace(info.AgentID) != "" || strings.TrimSpace(info.AgentType) != "" {
		return true
	}
	if tp := strings.TrimSpace(info.TranscriptPath); tp != "" {
		norm := strings.ToLower(strings.ReplaceAll(tp, "\\", "/"))
		if strings.Contains(norm, "/subagents/") {
			return true
		}
	}
	if isValidConvID(convID) && isSubagentTranscript(convID) {
		return true
	}
	prov := ""
	if isValidConvID(convID) {
		prov, _ = splitConvID(convID)
	} else if cliKind == "claude" {
		prov = providerClaude
	} else if cliKind == "agy" {
		prov = providerAgy
	}
	if curPID := hookCurrentPIDFn(); curPID != 0 {
		_, agentPID := resolveHookAncestorsFn(curPID)
		if agentPID != 0 && isHookAgentNonInteractiveFn(prov, agentPID) {
			return true
		}
	}
	return false
}

// resolveHookSessionRole reads <stateDir>/agy-roles.json directly (<1ms, zero HTTP RTT)
// while enforcing strict subagent isolation and verified main-session PID fallback.
func resolveHookSessionRole(stateDir, cliKind, convID string, wtPID uint32, info hookStdinInfo) (*SessionRole, string, bool) {
	if isSubagentHookInvocation(cliKind, convID, info) {
		return nil, "", true
	}
	stateKey := queueSessionKey(convID, wtPID)
	if stateKey == "" {
		return nil, "", false
	}
	if strings.TrimSpace(stateDir) == "" {
		return nil, stateKey, false
	}
	rolesMap := loadRolesSnapshotFromFile(filepath.Join(stateDir, "agy-roles.json"))
	if len(rolesMap) == 0 {
		return nil, stateKey, false
	}

	if isValidConvID(convID) {
		convKey := queueSessionKey(convID, 0)
		if r, ok := rolesMap[convKey]; ok {
			eff := effectiveSessionRole(r)
			return &eff, convKey, false
		}
		if wtPID > 0 {
			// Only fall back to pid:<wtPID> if this convID is confirmed to be the tab's bound main
			// conversation (or the tab is cleared/unbound awaiting its first main conversation).
			if b, hasBind := loadBindingForWTFromFile(filepath.Join(stateDir, "agy-bindings.json"), wtPID); hasBind {
				if !b.Cleared && isValidConvID(b.ConversationID) && b.ConversationID != convID {
					return nil, convKey, false
				}
			}
			if r, ok := rolesMap[queueSessionKey("", wtPID)]; ok {
				eff := effectiveSessionRole(r)
				return &eff, convKey, false
			}
		}
		return nil, convKey, false
	}

	if wtPID > 0 {
		pidKey := queueSessionKey("", wtPID)
		if r, ok := rolesMap[pidKey]; ok {
			eff := effectiveSessionRole(r)
			return &eff, pidKey, false
		}
		return nil, pidKey, false
	}
	return nil, stateKey, false
}

func evaluateHookRoleInjection(stateDir, cliKind, event string, wtPID uint32, convID string, info hookStdinInfo, now time.Time) string {
	if cliKind != "agy" && cliKind != "claude" {
		return ""
	}
	evLower := strings.ToLower(strings.TrimSpace(event))
	isStart := evLower == "sessionstart" || evLower == "session_start"
	switch evLower {
	case "sessionstart", "session_start":
	case "preinvocation":
		if cliKind != "agy" || !info.ParsedJSON || info.InvocationNum != 0 {
			return ""
		}
	case "userpromptsubmit":
		if cliKind != "claude" {
			return ""
		}
	default:
		return ""
	}

	role, stateKey, isSub := resolveHookSessionRole(stateDir, cliKind, convID, wtPID, info)
	if isSub || stateKey == "" || strings.TrimSpace(stateDir) == "" {
		return ""
	}
	statePath, prev := loadAndPruneRoleInjectState(stateDir, stateKey, now)
	curCompact := 0
	if cliKind == "agy" && isValidConvID(convID) {
		curCompact = countAgyContextSummaries(convID)
	}

	if isStart {
		if role == nil {
			if prev.InjectedRev > 0 {
				saveRoleInjectState(statePath, roleInjectState{CompactCount: curCompact}, now)
			}
			return ""
		}
		saveRoleInjectState(statePath, roleInjectState{
			InjectedRev:      role.Rev,
			InjectedRoleID:   role.RoleID,
			InjectedBadge:    role.Badge,
			TurnsSinceInject: 0,
			CompactCount:     curCompact,
		}, now)
		return buildRoleFullPrompt(*role)
	}

	// PreInvocation(0) / UserPromptSubmit incremental injection (0 extra tokens on normal turns).
	if role == nil {
		if prev.InjectedRev > 0 {
			saveRoleInjectState(statePath, roleInjectState{CompactCount: curCompact}, now)
			return buildRoleClearedNotice()
		}
		return ""
	}

	needFull := prev.InjectedRev != role.Rev || (cliKind == "agy" && curCompact > prev.CompactCount)
	if needFull {
		saveRoleInjectState(statePath, roleInjectState{
			InjectedRev:      role.Rev,
			InjectedRoleID:   role.RoleID,
			InjectedBadge:    role.Badge,
			TurnsSinceInject: 0,
			CompactCount:     curCompact,
		}, now)
		return buildRoleFullPrompt(*role)
	}

	nextTurns := prev.TurnsSinceInject + 1
	if nextTurns >= roleAnchorReminderInterval {
		saveRoleInjectState(statePath, roleInjectState{
			InjectedRev:      role.Rev,
			InjectedRoleID:   role.RoleID,
			InjectedBadge:    role.Badge,
			TurnsSinceInject: 0,
			CompactCount:     curCompact,
		}, now)
		return buildRoleAnchorReminder(*role)
	}

	saveRoleInjectState(statePath, roleInjectState{
		InjectedRev:      role.Rev,
		InjectedRoleID:   role.RoleID,
		InjectedBadge:    role.Badge,
		TurnsSinceInject: nextTurns,
		CompactCount:     curCompact,
	}, now)
	return ""
}

func isDeterministicCodeWriteTool(cliKind, toolName string) bool {
	name := strings.TrimSpace(toolName)
	if name == "" {
		return false
	}
	if idx := strings.LastIndex(name, ":"); idx >= 0 {
		name = name[idx+1:]
	}
	lower := strings.ToLower(name)
	switch cliKind {
	case "agy":
		switch lower {
		case "write_to_file", "replace_file_content", "multi_replace_file_content", "edit_file", "write_file":
			return true
		}
	case "claude":
		switch lower {
		case "write", "edit", "multiedit", "notebookedit":
			return true
		}
	}
	return false
}

func normalizeSlashCleanLower(p string) string {
	s := strings.TrimSpace(p)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	// Handle Windows drive letter prefix cleanly before POSIX path.Clean.
	prefix := ""
	if len(s) >= 2 && s[1] == ':' && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) {
		prefix = strings.ToLower(s[:2])
		s = s[2:]
	}
	cleaned := path.Clean(s)
	return strings.ToLower(prefix + cleaned)
}

func isSafeNonCodePath(rawPath string) bool {
	norm := normalizeSlashCleanLower(rawPath)
	if norm == "" {
		return false
	}
	if idx := strings.Index(norm, "/.gemini/"); idx >= 0 {
		rest := norm[idx+len("/.gemini"):]
		if strings.Contains(rest, "/brain/") || strings.HasSuffix(rest, "/brain") {
			return true
		}
	}
	if strings.Contains(norm, "/scratch/") || strings.HasSuffix(norm, "/scratch") {
		return true
	}
	if strings.HasPrefix(norm, "/tmp/") || norm == "/tmp" ||
		strings.HasPrefix(norm, "/private/tmp/") || norm == "/private/tmp" ||
		strings.Contains(norm, "/appdata/local/temp/") ||
		(strings.HasPrefix(norm, "/var/folders/") && strings.Contains(norm, "/t/")) {
		return true
	}
	if tmpDir := normalizeSlashCleanLower(os.TempDir()); tmpDir != "" && tmpDir != "/" {
		if norm == tmpDir || strings.HasPrefix(norm, tmpDir+"/") {
			return true
		}
	}
	return false
}

func writeHookDenyJSON(w io.Writer, cliKind, reason string) {
	if w == nil || strings.TrimSpace(reason) == "" {
		return
	}
	switch cliKind {
	case "agy":
		out := map[string]any{
			"decision": "deny",
			"reason":   reason,
		}
		if b, err := json.Marshal(out); err == nil {
			_, _ = w.Write(append(b, '\n'))
		}
	case "claude":
		out := map[string]any{
			"hookSpecificOutput": map[string]any{
				"hookEventName":            "PreToolUse",
				"permissionDecision":       "deny",
				"permissionDecisionReason": reason,
			},
		}
		if b, err := json.Marshal(out); err == nil {
			_, _ = w.Write(append(b, '\n'))
		}
	}
}

// maybeEnforceHookWriteGuardForDir enforces optional guard_write protection on PreToolUse.
// When allowed, stdout MUST remain strictly empty (0 bytes).
func maybeEnforceHookWriteGuardForDir(w io.Writer, cliKind, event, stateDir string, wtPID uint32, convID string, info hookStdinInfo) bool {
	if (cliKind != "agy" && cliKind != "claude") || !strings.EqualFold(strings.TrimSpace(event), "pretooluse") {
		return false
	}
	if !isDeterministicCodeWriteTool(cliKind, info.ToolName) {
		return false
	}
	role, _, isSub := resolveHookSessionRole(stateDir, cliKind, convID, wtPID, info)
	if isSub || role == nil {
		return false
	}
	if role.Enforcement != roleEnforcementGuard || !roleSupportsGuardWrite(role.RoleID) {
		return false
	}
	// Automatically allow non-code safe directories (.gemini/.../brain/, /scratch/, temp dirs)
	// ONLY when the hook JSON stdin was parsed cleanly (fail-closed on truncated >256KB payloads).
	if info.ParsedJSON && len(info.ToolTargetPaths) > 0 {
		allSafe := true
		for _, p := range info.ToolTargetPaths {
			if !isSafeNonCodePath(p) {
				allSafe = false
				break
			}
		}
		if allSafe {
			return false
		}
	}
	reason := fmt.Sprintf("当前会话角色为【%s】（写保护已开启），请委派子 Agent 修改代码，或在 iFlyTerm 顶栏调整角色/关闭写保护。", role.Badge)
	writeHookDenyJSON(w, cliKind, reason)
	return true
}

// --- Cross-Host Federation Hard PreToolUse Guard (wt_pid:<N> covers entire Subagent tree, P0-2, P0-3, P0-5) ---

func normalizeHookToolName(raw string) string {
	name := strings.TrimSpace(raw)
	if idx := strings.LastIndex(name, ":"); idx >= 0 {
		name = name[idx+1:]
	}
	return strings.ToLower(strings.TrimSpace(name))
}

func isFedReadOnlyAllowedTool(cliKind, normTool string) bool {
	switch cliKind {
	case "agy":
		switch normTool {
		case "read_file", "view_file", "view_file_outline", "view_code_item", "grep_search", "find_by_name", "list_dir":
			return true
		}
	case "claude":
		switch normTool {
		case "read", "grep", "glob", "ls":
			return true
		}
	default:
		switch normTool {
		case "read_file", "view_file", "view_file_outline", "view_code_item", "grep_search", "find_by_name", "list_dir", "read", "grep", "glob", "ls":
			return true
		}
	}
	return false
}

func isFedShellTool(normTool string) bool {
	switch normTool {
	case "run_command", "bash", "shell", "powershell", "cmd", "execute_command", "terminal":
		return true
	}
	return false
}

// isFedSendMCPInvocation identifies direct, namespaced (`mcp__<server>__iflyterm_fed_send`),
// or `call_mcp_tool` invocations of `iflyterm_fed_send`, verifying the MCP server name (P0-2d).
func isFedSendMCPInvocation(normTool string, toolArgs map[string]any) bool {
	if normTool == "iflyterm_fed_send" {
		return true
	}
	if strings.HasPrefix(normTool, "mcp__") && strings.HasSuffix(normTool, "__iflyterm_fed_send") {
		srv := strings.TrimSuffix(strings.TrimPrefix(normTool, "mcp__"), "__iflyterm_fed_send")
		return isTrustedFedMCPServerName(srv)
	}
	if normTool == "call_mcp_tool" {
		tName := strings.TrimSpace(fmt.Sprint(toolArgs["ToolName"]))
		if !strings.EqualFold(tName, "iflyterm_fed_send") {
			return false
		}
		if rawSrv, ok := toolArgs["ServerName"]; ok {
			srv := strings.TrimSpace(fmt.Sprint(rawSrv))
			if srv != "" && !isTrustedFedMCPServerName(srv) {
				return false
			}
		}
		return true
	}
	return false
}

func isTrustedFedMCPServerName(serverName string) bool {
	s := strings.ToLower(strings.TrimSpace(serverName))
	return s == "tailterm-diag" || s == "tailterm_diag" || s == "iflyterm" || s == "tailterm" || s == "iflyterm-diag"
}

// verifyHardHookInstalled checks whether `~/.gemini/config/hooks.json` (for agy) or
// `~/.claude/settings.json` (for claude) has an enabled iFlyTerm PreToolUse hook installed (P1-2).
var verifyHardHookInstalledFn = verifyHardHookInstalledDefault

func verifyHardHookInstalledDefault(provider string) error {
	prov := strings.ToLower(strings.TrimSpace(provider))
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return &FedProtoError{HTTPStatus: 400, Code: "hook_not_installed", Message: "无法定位用户目录以校验硬护栏 Hook 安装状态"}
	}
	switch prov {
	case "agy":
		p := filepath.Join(home, ".gemini", "config", "hooks.json")
		raw, err := os.ReadFile(p)
		if err != nil {
			return &FedProtoError{HTTPStatus: 400, Code: "hook_not_installed", Message: "Antigravity CLI 未安装 iFlyTerm 硬护栏 Hook，请先执行 `iflyterm hook install`"}
		}
		raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
		var root map[string]any
		if json.Unmarshal(raw, &root) != nil {
			return &FedProtoError{HTTPStatus: 400, Code: "hook_not_installed", Message: "Antigravity hooks.json 解析失败，请重新执行 `iflyterm hook install`"}
		}
		entry, ok := root[agyHookEntryName].(map[string]any)
		if !ok || entry == nil {
			return &FedProtoError{HTTPStatus: 400, Code: "hook_not_installed", Message: "Antigravity hooks.json 缺少 iflyterm Hook 项，请先执行 `iflyterm hook install`"}
		}
		if en, hasEn := entry["enabled"].(bool); hasEn && !en {
			return &FedProtoError{HTTPStatus: 400, Code: "hook_not_installed", Message: "Antigravity hooks.json 中 iflyterm Hook 已禁用，请启用或重新执行 `iflyterm hook install`"}
		}
		if preList, ok := entry["PreToolUse"].([]any); !ok || len(preList) == 0 {
			return &FedProtoError{HTTPStatus: 400, Code: "hook_not_installed", Message: "Antigravity hooks.json 缺少 PreToolUse 硬护栏钩子，请先执行 `iflyterm hook install`"}
		}
		return nil
	case "claude":
		p := filepath.Join(home, ".claude", "settings.json")
		raw, err := os.ReadFile(p)
		if err != nil {
			return &FedProtoError{HTTPStatus: 400, Code: "hook_not_installed", Message: "Claude Code 未安装 iFlyTerm 硬护栏 Hook，请先执行 `iflyterm hook install`"}
		}
		raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
		var root map[string]any
		if json.Unmarshal(raw, &root) != nil {
			return &FedProtoError{HTTPStatus: 400, Code: "hook_not_installed", Message: "Claude settings.json 解析失败，请重新执行 `iflyterm hook install`"}
		}
		hooksMap, _ := root["hooks"].(map[string]any)
		preList, _ := hooksMap["PreToolUse"].([]any)
		for _, item := range preList {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			inner, _ := m["hooks"].([]any)
			for _, ih := range inner {
				ihm, ok := ih.(map[string]any)
				if !ok {
					continue
				}
				if cmd, _ := ihm["command"].(string); isOurHookCommand(cmd) {
					return nil
				}
			}
		}
		return &FedProtoError{HTTPStatus: 400, Code: "hook_not_installed", Message: "Claude settings.json 缺少 iFlyTerm PreToolUse 硬护栏钩子，请先执行 `iflyterm hook install`"}
	default:
		return nil
	}
}

// isFedUnsafeRootOrDriveRelativePath detects root-relative or drive-relative paths that
// filepath.IsAbs() reports as false on Windows yet resolve outside cwd at runtime
// (e.g. "/c/Users/...", "\other", "C:rel", "\\server\share").
func isFedUnsafeRootOrDriveRelativePath(raw string) bool {
	p := strings.TrimSpace(raw)
	if p == "" {
		return false
	}
	// Drive-relative path without separator after colon (e.g. "C:rel", "c:foo", "C:").
	if len(p) >= 2 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' {
		if len(p) == 2 || (p[2] != '/' && p[2] != '\\') {
			return true
		}
	}
	// Leading backslash (e.g. "\other" drive-root-relative or "\\server\share" UNC).
	if strings.HasPrefix(p, `\`) {
		return true
	}
	// Leading '/' on Windows where filepath.IsAbs() is false yet Git Bash/MSYS/WinAPI resolve to root.
	if strings.HasPrefix(p, "/") && !filepath.IsAbs(p) {
		return true
	}
	return false
}

// resolvePathWithAncestorSymlinks converts rawPath (resolved against cwd if relative) to a
// clean absolute path, resolving symlinks on the target OR its nearest existing ancestor so
// creating a new file inside a symlinked directory cannot escape AllowedRoots or hit stateDir (P0-2).
func resolvePathWithAncestorSymlinks(rawPath, cwd string) string {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return ""
	}
	if isFedUnsafeRootOrDriveRelativePath(p) {
		// Never join root-relative/drive-relative paths onto cwd; return unjoined so containment fails closed.
		return p
	}
	if !filepath.IsAbs(p) && strings.TrimSpace(cwd) != "" {
		p = filepath.Join(cwd, p)
	}
	if abs, err := filepath.Abs(p); err == nil && abs != "" {
		p = abs
	}
	p = filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(p); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	// Walk upward to nearest existing ancestor and resolve its symlinks, then rejoin suffix.
	var suffix []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		suffix = append([]string{filepath.Base(cur)}, suffix...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil && resolved != "" {
			parts := append([]string{filepath.Clean(resolved)}, suffix...)
			return filepath.Clean(filepath.Join(parts...))
		}
	}
	return p
}

func normalizeShellCmdForFedGuard(cmd string) string {
	if cmd == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(cmd))
	prevSpace := false
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if c == '"' || c == '\'' || c == '`' || c == '^' {
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = false
		b.WriteByte(c)
	}
	return strings.TrimSpace(b.String())
}

func isFedForbiddenPath(rawPath, cwd, stateDir string) bool {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return false
	}
	resolved := resolvePathWithAncestorSymlinks(p, cwd)
	norm := normalizeSlashCleanLower(resolved)
	rawNorm := normalizeSlashCleanLower(p)
	if norm == "" {
		return true
	}
	if stateDir != "" {
		sdResolved := resolvePathWithAncestorSymlinks(stateDir, "")
		sd := normalizeSlashCleanLower(sdResolved)
		if sd != "" && (norm == sd || strings.HasPrefix(norm, sd+"/")) {
			return true
		}
		sdRaw := normalizeSlashCleanLower(stateDir)
		if sdRaw != "" && (norm == sdRaw || strings.HasPrefix(norm, sdRaw+"/")) {
			return true
		}
	}
	// Check universal forbidden config & credential locations (P0-2).
	checkNorms := []string{norm}
	if rawNorm != "" && rawNorm != norm {
		checkNorms = append(checkNorms, rawNorm)
	}
	for _, cn := range checkNorms {
		for _, frag := range []string{
			"/.gemini/config/hooks.json",
			"/.gemini/antigravity-cli/hooks.json",
			"/.claude/settings",
			"/.codex/",
			"/.pi/",
			"/.ssh/",
			"/.aws/",
			"/.kube/",
			"/.gnupg/",
			"/wt-mirror/",
			"/iflyterm/web.json",
			"/iflyterm/admin.json",
			"/iflyterm/relay-config.json",
			"/iflyterm/fed-",
			"/iflyterm/paired_hosts.json",
			"/iflyterm/authorized_devices.json",
			"/etc/shadow",
			"/etc/passwd",
		} {
			if strings.Contains(cn, frag) || strings.HasSuffix(cn, strings.TrimSuffix(frag, "/")) {
				return true
			}
		}
	}
	base := path.Base(norm)
	if base == ".env" || strings.HasPrefix(base, ".env.") ||
		base == "id_rsa" || base == "id_ed25519" ||
		base == "web.json" || base == "admin.json" ||
		base == "web-token" || base == "hook-token" ||
		base == "relay-config.json" ||
		base == "fed-reqs.json" || base == "fed-reqs-state.json" ||
		base == "fed-audit.jsonl" || base == "fed-exposures.json" || base == "fed-config.json" ||
		base == "paired_hosts.json" || base == "authorized_devices.json" ||
		strings.HasSuffix(base, ".key") || strings.HasSuffix(base, ".pem") ||
		strings.HasSuffix(base, ".jks") || strings.HasSuffix(base, ".p12") || strings.HasSuffix(base, ".pfx") {
		return true
	}
	if filepath.IsAbs(resolved) && isBlockedDownloadFile(resolved) {
		return true
	}
	return false
}

func isPathWithinFedAllowedRoots(rawPath, cwd string, allowedRoots []string) bool {
	// P0-2: Fail-Closed when allowedRoots is empty!
	if len(allowedRoots) == 0 {
		return false
	}
	p := strings.TrimSpace(rawPath)
	if p == "" || isFedUnsafeRootOrDriveRelativePath(p) {
		return false
	}
	effCwd := strings.TrimSpace(cwd)
	if !filepath.IsAbs(p) && effCwd == "" {
		effCwd = allowedRoots[0]
	}
	resolvedP := resolvePathWithAncestorSymlinks(p, effCwd)
	normP := normalizeSlashCleanLower(resolvedP)
	if normP == "" {
		return false
	}
	for _, r := range allowedRoots {
		rc := strings.TrimSpace(r)
		if rc == "" {
			continue
		}
		resolvedR := resolvePathWithAncestorSymlinks(rc, "")
		normR := normalizeSlashCleanLower(resolvedR)
		if normR != "" && (normP == normR || strings.HasPrefix(normP, normR+"/")) {
			return true
		}
	}
	return false
}

func mentionsLocalDaemonPortInCmd(cmd, stateDir string) bool {
	if cmd == "" || stateDir == "" {
		return false
	}
	low := strings.ToLower(cmd)
	var ports []string
	if info, ok := discoverLocalWebInfoFromDir(stateDir); ok && info.Port > 0 {
		ports = append(ports, strconv.Itoa(info.Port))
	}
	if raw, err := os.ReadFile(filepath.Join(stateDir, "admin.json")); err == nil {
		var ai adminInfoFile
		if json.Unmarshal(raw, &ai) == nil && ai.Addr != "" {
			if idx := strings.LastIndex(ai.Addr, ":"); idx >= 0 {
				if p := strings.TrimSpace(ai.Addr[idx+1:]); p != "" {
					ports = append(ports, p)
				}
			}
		}
	}
	for _, p := range ports {
		if strings.Contains(low, "127.0.0.1:"+p) ||
			strings.Contains(low, "localhost:"+p) ||
			strings.Contains(low, "[::1]:"+p) ||
			strings.Contains(low, "0.0.0.0:"+p) {
			return true
		}
	}
	return false
}

func readActiveFedTurnFromDir(stateDir string, wtPID uint32) (*FedActiveTurnState, bool, error) {
	if strings.TrimSpace(stateDir) == "" || wtPID == 0 {
		return nil, false, nil
	}
	p := filepath.Join(stateDir, "fed-turn-state", fmt.Sprintf("%s%d.json", fedTurnStateFilePrefix, wtPID))
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, true, err
	}
	var st FedActiveTurnState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, true, err
	}
	return &st, true, nil
}

// maybeEnforceFedTurnGuardForDir enforces the non-escapable Cross-Host Federation PreToolUse
// hard guard keyed by wt_pid:<N> (NEVER exempts Subagents! Fail-Closed on parse/truncation/timeout).
func maybeEnforceFedTurnGuardForDir(w io.Writer, cliKind, event, stateDir string, wtPID uint32, info hookStdinInfo) bool {
	if (cliKind != "agy" && cliKind != "claude") || !strings.EqualFold(strings.TrimSpace(event), "pretooluse") {
		return false
	}
	if wtPID == 0 || strings.TrimSpace(stateDir) == "" {
		return false
	}
	// CRITICAL (P0-3): Read wt_pid_<wtPID>.json directly without calling isSubagentHookInvocation
	// so Subagents spawned by the session inherit the exact same hard guard!
	turn, exists, err := readActiveFedTurnFromDir(stateDir, wtPID)
	if !exists {
		return false
	}
	if err != nil || turn == nil {
		writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] 活跃跨机轮次状态损坏，按 Fail-Closed 策略拒绝工具调用。")
		return true
	}

	// P0-3: Strict Fail-Closed on stdin timeout, truncation (>256KB), or JSON parse failure.
	if info.StdinTimedOut || info.StdinTruncated || !info.ParsedJSON {
		writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] 工具参数解析失败、超时或超长截断，跨机受控轮次按 Fail-Closed 策略拒绝执行。")
		return true
	}

	normTool := normalizeHookToolName(info.ToolName)
	if normTool == "" {
		writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] 无法识别工具名，按 Fail-Closed 策略拒绝执行。")
		return true
	}

	// Universal Forbidden Zone (applies to BOTH read_only and controlled_task, P0-2).
	for _, p := range info.ToolTargetPaths {
		if isFedForbiddenPath(p, info.Cwd, stateDir) {
			writeHookDenyJSON(w, cliKind, fmt.Sprintf("[iFlyTerm 跨机护栏] 禁止访问系统敏感配置或凭证路径（%s）。", filepath.Base(p)))
			return true
		}
	}
	if cmd := strings.TrimSpace(info.ToolCommand); cmd != "" {
		unquoted := normalizeShellCmdForFedGuard(cmd)
		for _, cand := range []string{cmd, unquoted} {
			if cand == "" {
				continue
			}
			if reFedForbiddenMgmtCmd.MatchString(cand) ||
				reFedForbiddenLocalURL.MatchString(cand) ||
				reFedForbiddenFilesCmd.MatchString(cand) ||
				reFedForbiddenEnvStateCmd.MatchString(cand) ||
				mentionsLocalDaemonPortInCmd(cand, stateDir) {
				writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] 跨机受控轮次禁止调用管理命令、读取守护配置、篡改身份环境变量或访问本机守护端口。")
				return true
			}
			lowCand := strings.ToLower(cand)
			lowCandSlash := strings.ToLower(strings.ReplaceAll(cand, `\`, "/"))
			sdClean := filepath.Clean(stateDir)
			if strings.Contains(lowCand, strings.ToLower(sdClean)) ||
				strings.Contains(lowCandSlash, strings.ToLower(filepath.ToSlash(sdClean))) {
				writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] 跨机受控轮次禁止通过 Shell 访问 iFlyTerm 状态目录。")
				return true
			}
		}
	}

	// Tier 1: read_only — strict tool allowlist ONLY (P0-3).
	if turn.Tier == FedTierReadOnly {
		// Allow iflyterm_fed_send ONLY when replying ack/done to active ReqID AND verified non-empty origin host (P0-2d).
		if isFedSendMCPInvocation(normTool, info.ToolArgs) {
			argsMap := info.ToolArgs
			if normTool == "call_mcp_tool" {
				if sub, ok := info.ToolArgs["Arguments"].(map[string]any); ok {
					argsMap = sub
				}
			}
			gotReq, _ := argsMap["req_id"].(string)
			gotKind, _ := argsMap["kind"].(string)
			gotTarget, _ := argsMap["target"].(string)
			gotKind = strings.ToLower(strings.TrimSpace(gotKind))
			if turn.FromHostHandle == "" {
				writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] read_only 轮次缺少原发起主机绑定，按 Fail-Closed 拒绝调用 iflyterm_fed_send。")
				return true
			}
			hs, _, ok := ParseCrossHostSelector(gotTarget)
			if ok && strings.EqualFold(hs, turn.FromHostHandle) &&
				strings.EqualFold(strings.TrimSpace(gotReq), turn.ReqID) &&
				(gotKind == "ack" || gotKind == "done") {
				return false
			}
			writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] read_only 档位仅允许通过 iflyterm_fed_send 向原发起主机回传当前请求的 ack/done 结论。")
			return true
		}

		if isFedShellTool(normTool) || info.ToolCommand != "" {
			writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] read_only 档位严格禁止执行任何 Shell 命令。")
			return true
		}
		if !isFedReadOnlyAllowedTool(cliKind, normTool) {
			writeHookDenyJSON(w, cliKind, fmt.Sprintf("[iFlyTerm 跨机护栏] read_only 档位严格白名单已拦截非只读或未知工具 %q。", info.ToolName))
			return true
		}
		// Enforce AllowedRoots fence on every path parameter; when ToolTargetPaths is empty, validate info.Cwd (P0-2d).
		if len(info.ToolTargetPaths) == 0 {
			if !isPathWithinFedAllowedRoots(info.Cwd, "", turn.AllowedRoots) {
				writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] read_only 档位未提供合法工作区路径或当前目录不在允许围栏内。")
				return true
			}
		} else {
			for _, p := range info.ToolTargetPaths {
				if !isPathWithinFedAllowedRoots(p, info.Cwd, turn.AllowedRoots) {
					writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] read_only 档位禁止读取工作区目录围栏之外的文件。")
					return true
				}
			}
		}
		return false
	}

	// Tier 2: controlled_task — workspace fence + safe command prefix allowlist + M3.5 two-phase pre-approval (P0-2, M3.5).
	if turn.Tier == FedTierControlledTask {
		for _, p := range info.ToolTargetPaths {
			if !isPathWithinFedAllowedRoots(p, info.Cwd, turn.AllowedRoots) {
				writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] controlled_task 档位禁止越界读写工作区目录围栏之外的文件。")
				return true
			}
		}
		if isFedShellTool(normTool) || info.ToolCommand != "" {
			if strings.TrimSpace(info.ToolCommand) == "" {
				writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] 无法提取 Shell 命令行，按 Fail-Closed 策略拒绝执行。")
				return true
			}
			// P0-2c & M35-P1-2: Resolve effective Cwd; empty info.Cwd MUST NOT bypass AllowedRoots (Fail-Closed).
			effShellCwd := strings.TrimSpace(info.Cwd)
			if effShellCwd == "" {
				if wd, werr := os.Getwd(); werr == nil {
					effShellCwd = strings.TrimSpace(wd)
				}
			}
			if len(turn.AllowedRoots) == 0 || effShellCwd == "" || !isPathWithinFedAllowedRoots(effShellCwd, "", turn.AllowedRoots) {
				writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] controlled_task 档位缺少合法工作目录或当前目录位于工作区目录围栏之外，禁止执行 Shell 命令。")
				return true
			}
			unquoted := normalizeShellCmdForFedGuard(info.ToolCommand)
			if reFedDangerousShellCmd.MatchString(info.ToolCommand) || reFedDangerousShellCmd.MatchString(unquoted) {
				writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] controlled_task 档位已拦截高危 Shell 命令（强推/强制删除/系统服务修改/外传或编码执行）。")
				return true
			}
			// M35 3.1A: Direct pass-through ONLY for metacharacter-free allowlisted dev commands inside AllowedRoots.
			if isFedSafeControlledShellCommand(info.ToolCommand, effShellCwd, stateDir, turn.AllowedRoots) {
				return false
			}
			// M35 3.1B: Two-phase non-blocking action_hash pre-approval flow.
			actionHash := ComputeFedApprovalActionHash(
				turn.ReqID,
				wtPID,
				normTool,
				canonicalFedApprovalCwd(effShellCwd),
				canonicalFedApprovalTarget(info.ToolCommand, info.ToolTargetPaths, effShellCwd),
			)
			// Phase 3: Check & atomically consume a valid single-use pre-approved ticket.
			if consumeFedApprovalTicketFromDir(stateDir, wtPID, turn.ReqID, actionHash, time.Now()) {
				return false
			}
			// Phase 1: Register pending approval with local daemon (<250ms timeout) and immediately DENY.
			if approvalID, ok := requestFedPendingApprovalFromDir(stateDir, wtPID, turn, normTool, effShellCwd, info.ToolCommand, actionHash); ok {
				writeHookDenyJSON(w, cliKind, fmt.Sprintf("[iFlyTerm 跨机审批] 命令未在自动白名单内，已提交机主人工审批（approval_id=%s）。请暂停并等待机主批准后重试完全一致的命令。", approvalID))
				return true
			}
			writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机审批] 命令未在自动白名单内，提交机主人工审批失败（本机守护未就绪），按 Fail-Closed 策略拒绝执行。")
			return true
		}
		return false
	}

	// Unknown tier: Fail-Closed DENY.
	writeHookDenyJSON(w, cliKind, "[iFlyTerm 跨机护栏] 未知的跨机权限档位，按 Fail-Closed 策略拒绝工具调用。")
	return true
}

// maybeEnforceVoiceReadOnlyTurnForDir enforces the non-escapable voice-readonly-turn PreToolUse
// hard guard keyed by wt_pid:<N> (NEVER exempts Subagents! Fail-Closed on parse/truncation/timeout/empty AllowedRoots).
func maybeEnforceVoiceReadOnlyTurnForDir(w io.Writer, cliKind, event, stateDir string, wtPID uint32, info hookStdinInfo, now time.Time) bool {
	if (cliKind != "agy" && cliKind != "claude") || !strings.EqualFold(strings.TrimSpace(event), "pretooluse") {
		return false
	}
	if wtPID == 0 || strings.TrimSpace(stateDir) == "" {
		return false
	}
	// CRITICAL: Read wt_pid_<wtPID>.json directly WITHOUT exempting Subagents so any Subagent
	// spawned during a voice read-only turn inherits the exact same strict read-only lock!
	turn, exists, err := ReadVoiceReadOnlyTurnFromDir(stateDir, wtPID)
	if !exists {
		return false
	}
	if err != nil || turn == nil {
		writeHookDenyJSON(w, cliKind, "[iFlyTerm 语音只读护栏] 语音只读回合锁状态损坏，按 Fail-Closed 策略拒绝工具调用。")
		return true
	}
	// Auto-release once the 120s TTL has elapsed (prevents permanent lockout even if Stop hook was missed).
	if turn.ExpiresAtMs > 0 && now.UnixMilli() > turn.ExpiresAtMs {
		return false
	}

	// Strict Fail-Closed on stdin timeout, truncation (>256KB), or JSON parse failure.
	if info.StdinTimedOut || info.StdinTruncated || !info.ParsedJSON {
		writeHookDenyJSON(w, cliKind, "[iFlyTerm 语音只读护栏] 工具参数解析失败、超时或超长截断，按 Fail-Closed 策略拒绝执行。")
		return true
	}

	normTool := normalizeHookToolName(info.ToolName)
	if normTool == "" {
		writeHookDenyJSON(w, cliKind, "[iFlyTerm 语音只读护栏] 无法识别工具名，按 Fail-Closed 策略拒绝执行。")
		return true
	}

	// Universal Forbidden Zone: block sensitive config/credentials, stateDir, and local daemon ports.
	if strings.TrimSpace(info.Cwd) != "" && isFedForbiddenPath(info.Cwd, "", stateDir) {
		writeHookDenyJSON(w, cliKind, "[iFlyTerm 语音只读护栏] 当前工作目录位于禁止访问的敏感区域，已拒绝执行。")
		return true
	}
	for _, p := range info.ToolTargetPaths {
		if isFedForbiddenPath(p, info.Cwd, stateDir) {
			writeHookDenyJSON(w, cliKind, fmt.Sprintf("[iFlyTerm 语音只读护栏] 禁止访问系统敏感配置或凭证路径（%s）。", filepath.Base(p)))
			return true
		}
	}
	if cmd := strings.TrimSpace(info.ToolCommand); cmd != "" {
		if mentionsLocalDaemonPortInCmd(cmd, stateDir) {
			writeHookDenyJSON(w, cliKind, "[iFlyTerm 语音只读护栏] 语音只读回合禁止访问本机守护端口或执行 Shell 命令。")
			return true
		}
		writeHookDenyJSON(w, cliKind, "[iFlyTerm 语音只读护栏] 语音只读回合严格禁止执行任何 Shell 命令。")
		return true
	}
	if isFedShellTool(normTool) {
		writeHookDenyJSON(w, cliKind, "[iFlyTerm 语音只读护栏] 语音只读回合严格禁止执行任何 Shell 命令。")
		return true
	}

	// Strict read-only tool allowlist (blocks file writes, edits, unknown MCP write tools, etc.).
	if !isFedReadOnlyAllowedTool(cliKind, normTool) {
		writeHookDenyJSON(w, cliKind, fmt.Sprintf("[iFlyTerm 语音只读护栏] 语音只读回合白名单已拦截非只读或未知工具 %q。", info.ToolName))
		return true
	}

	// Strict workspace AllowedRoots fence (Fail-Closed when AllowedRoots is empty; resolves ancestor symlinks).
	if len(info.ToolTargetPaths) == 0 {
		if !isPathWithinFedAllowedRoots(info.Cwd, "", turn.AllowedRoots) {
			writeHookDenyJSON(w, cliKind, "[iFlyTerm 语音只读护栏] 未提供合法工作区路径或当前目录不在允许围栏内。")
			return true
		}
	} else {
		for _, p := range info.ToolTargetPaths {
			if !isPathWithinFedAllowedRoots(p, info.Cwd, turn.AllowedRoots) {
				writeHookDenyJSON(w, cliKind, "[iFlyTerm 语音只读护栏] 语音只读回合禁止读取工作区目录围栏之外的文件。")
				return true
			}
		}
	}
	return false
}

func maybeHandleHookOutput(w io.Writer, cliKind, event, stateDir string, wtPID uint32, convID string, info hookStdinInfo, now time.Time) {
	if strings.EqualFold(strings.TrimSpace(event), "pretooluse") {
		if maybeEnforceFedTurnGuardForDir(w, cliKind, event, stateDir, wtPID, info) {
			return
		}
		if maybeEnforceVoiceReadOnlyTurnForDir(w, cliKind, event, stateDir, wtPID, info, now) {
			return
		}
		maybeEnforceHookWriteGuardForDir(w, cliKind, event, stateDir, wtPID, convID, info)
		return
	}
	maybeEmitHookContextForDir(w, cliKind, event, stateDir, wtPID, convID, info, now)
}

func maybeEmitHookCollabContext(w io.Writer, cliKind, event string, wtPID uint32, convID string, info hookStdinInfo) {
	maybeEmitHookContextForDir(w, cliKind, event, stateRootDirReadOnly(), wtPID, convID, info, time.Now())
}

func maybeEmitHookContextForDir(w io.Writer, cliKind, event, stateDir string, wtPID uint32, convID string, info hookStdinInfo, now time.Time) {
	if cliKind != "agy" && cliKind != "claude" {
		return
	}
	collabEnabled := wtPID != 0 && strings.TrimSpace(os.Getenv("IFLYTERM_COLLAB_PROMPT")) != "0"
	evLower := strings.ToLower(strings.TrimSpace(event))
	switch evLower {
	case "sessionstart", "session_start":
		// Pure local context injection: zero network calls on startup.
		var msgs []string
		if collabEnabled {
			msgs = append(msgs, buildCollabSessionStartPrompt(wtPID, peerShortCode(convID)))
		}
		if roleMsg := evaluateHookRoleInjection(stateDir, cliKind, event, wtPID, convID, info, now); roleMsg != "" {
			msgs = append(msgs, roleMsg)
		}
		if len(msgs) > 0 {
			writeHookInjectJSON(w, cliKind, "SessionStart", strings.Join(msgs, "\n\n"))
		}
		return

	case "preinvocation":
		if cliKind != "agy" || !info.ParsedJSON || info.InvocationNum != 0 {
			return
		}
	case "userpromptsubmit":
		if cliKind != "claude" {
			return
		}
	default:
		// Never emit injectSteps on Stop / PreToolUse / unknown events.
		return
	}

	var msgs []string
	if roleMsg := evaluateHookRoleInjection(stateDir, cliKind, event, wtPID, convID, info, now); roleMsg != "" {
		msgs = append(msgs, roleMsg)
	}
	if collabEnabled {
		if peerMsg := computeWorkspacePeerNoticeForHook(stateDir, wtPID, convID, info, now); peerMsg != "" {
			msgs = append(msgs, peerMsg)
		}
	}
	if len(msgs) > 0 {
		writeHookInjectJSON(w, cliKind, event, strings.Join(msgs, "\n\n"))
	}
}

func computeWorkspacePeerNoticeForHook(stateDir string, wtPID uint32, convID string, info hookStdinInfo, now time.Time) string {
	workDir := info.Cwd
	if workDir == "" {
		workDir = info.WorkspacePath
	}
	if workDir == "" {
		workDir, _ = os.Getwd()
	}
	worktreeRoot := findGitWorktreeRoot(workDir)
	if worktreeRoot == "" {
		return ""
	}
	webInfo, ok := discoverLocalWebInfo()
	if !ok {
		return ""
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", webInfo.Port)
	tabs, err := fetchPeerTabs(baseURL, webInfo.Token, true, hookPeerQueryTimeout)
	if err != nil {
		return ""
	}
	return workspacePeerNoticeIfChanged(stateDir, worktreeRoot, wtPID, convID, tabs, now)
}

func workspacePeerNoticeIfChanged(
	stateDir, worktreeRoot string,
	wtPID uint32,
	convID string,
	tabs []AgyTabSummary,
	now time.Time,
) string {
	peers := filterSameWorktreePeers(tabs, worktreeRoot, wtPID, convID)
	sig := buildPeerSetSignature(peers)
	statePath, prevSig := loadAndPruneCollabSignature(stateDir, convID, wtPID, now)
	if len(peers) == 0 {
		if prevSig != "" {
			saveCollabSignature(statePath, "", now)
		}
		return ""
	}
	if sig == prevSig {
		return ""
	}
	saveCollabSignature(statePath, sig, now)
	return buildWorkspacePeerNotice(peers)
}

func emitWorkspacePeerNoticeIfChanged(
	w io.Writer,
	cliKind, event, stateDir, worktreeRoot string,
	wtPID uint32,
	convID string,
	tabs []AgyTabSummary,
	now time.Time,
) {
	if msg := workspacePeerNoticeIfChanged(stateDir, worktreeRoot, wtPID, convID, tabs, now); msg != "" {
		writeHookInjectJSON(w, cliKind, event, msg)
	}
}

type hookNotifyPayload struct {
	WTPID            uint32
	AgyPID           uint32
	ConvID           string
	Event            string
	NotificationType string
	Cwd              string
	LaunchCmd        string
	IsSubagent       bool
}

func extractHookSessionMeta(cliKind, convID string, info hookStdinInfo) (cwd, launchCmd string) {
	if isSubagentHookInvocation(cliKind, convID, info) {
		return "", ""
	}
	rawCwd := strings.TrimSpace(info.Cwd)
	if rawCwd == "" {
		rawCwd = strings.TrimSpace(info.WorkspacePath)
	}
	if rawCwd == "" {
		if wd, err := os.Getwd(); err == nil {
			rawCwd = wd
		}
	}
	cwd = sanitizeStoredCwd(rawCwd)
	if rawLC := strings.TrimSpace(os.Getenv("IFLYTERM_LAUNCH_CMD")); rawLC != "" && len(rawLC) <= maxHookLaunchCmdLen {
		launchCmd = rawLC
	}
	return cwd, launchCmd
}

func postHookNotification(endpoint, hookTok string, wtPID, agyPID uint32, convID, event string) error {
	return postHookNotificationPayload(endpoint, hookTok, hookNotifyPayload{
		WTPID:  wtPID,
		AgyPID: agyPID,
		ConvID: convID,
		Event:  event,
	})
}

func postHookNotificationWithMeta(endpoint, hookTok string, wtPID, agyPID uint32, convID, event, notificationType string) error {
	return postHookNotificationPayload(endpoint, hookTok, hookNotifyPayload{
		WTPID:            wtPID,
		AgyPID:           agyPID,
		ConvID:           convID,
		Event:            event,
		NotificationType: notificationType,
	})
}

func postHookNotificationPayload(endpoint, hookTok string, p hookNotifyPayload) error {
	payload := map[string]any{
		"wt_pid":          p.WTPID,
		"agy_pid":         p.AgyPID,
		"conversation_id": p.ConvID,
		"event":           p.Event,
	}
	if nt := strings.TrimSpace(p.NotificationType); nt != "" {
		payload["notification_type"] = nt
	}
	if cwd := sanitizeStoredCwd(p.Cwd); cwd != "" {
		payload["cwd"] = cwd
	}
	if lc := strings.TrimSpace(p.LaunchCmd); lc != "" && len(lc) <= maxHookLaunchCmdLen {
		payload["launch_cmd"] = lc
	}
	if p.IsSubagent {
		payload["is_subagent"] = true
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if hookTok != "" {
		req.Header.Set("X-Hook-Token", hookTok)
	}
	client := &http.Client{
		Timeout: 800 * time.Millisecond,
		Transport: &http.Transport{
			Proxy: nil,
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	_ = resp.Body.Close()
	return nil
}

func escapePOSIXSingleQuote(s string) string {
	return strings.ReplaceAll(s, "'", `'\''`)
}

func isOurHookCommand(cmd string) bool {
	l := strings.ToLower(cmd)
	if strings.Contains(l, "iflyterm-hook.sh") || strings.Contains(l, "agy-wt-bridge.ps1") {
		return true
	}
	return strings.Contains(l, "hook notify") &&
		(strings.Contains(l, "iflyterm") || strings.Contains(l, "wt-mirror") || strings.Contains(l, "tailterm") ||
			(strings.Contains(l, "--port") && strings.Contains(l, "--event")))
}

// mergeAgyHooksJSON manages the named "iflyterm" entry inside Antigravity CLI's
// ~/.gemini/config/hooks.json (top-level named objects; SessionStart/PreInvocation/Stop
// use flat handler arrays, PreToolUse uses matcher+hooks groups).
func mergeAgyHooksJSON(hooksPath, cmdPrefix string, install bool) error {
	root := make(map[string]any)
	raw, err := os.ReadFile(hooksPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("读取现有 Antigravity hooks.json 失败: %w", err)
		}
	} else {
		raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &root); err != nil {
				return fmt.Errorf("解析现有 Antigravity hooks.json 失败: %w", err)
			}
			if root == nil {
				root = make(map[string]any)
			}
		}
	}
	if install {
		flatHandler := func(ev string) []any {
			return []any{
				map[string]any{
					"type":    "command",
					"command": cmdPrefix + ev,
					"timeout": 3,
				},
			}
		}
		root[agyHookEntryName] = map[string]any{
			"enabled":       true,
			"SessionStart":  flatHandler("SessionStart"),
			"PreInvocation": flatHandler("PreInvocation"),
			"PreToolUse": []any{
				map[string]any{
					"matcher": ".*",
					"hooks":   flatHandler("PreToolUse"),
				},
			},
			"Stop": flatHandler("Stop"),
		}
	} else {
		delete(root, agyHookEntryName)
	}

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(hooksPath, append(out, '\n'))
}

// mergeHooksJSON manages Claude Code (~/.claude/settings.json) and legacy hooks.json entries
// using the {"hooks": {"Event": [{"matcher": "", "hooks": [...]}]}} structure.
func mergeHooksJSON(hooksPath, cmdPrefix string, install bool) error {
	root := make(map[string]any)
	raw, err := os.ReadFile(hooksPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("读取现有 hooks.json 失败: %w", err)
		}
	} else {
		raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &root); err != nil {
				return fmt.Errorf("解析现有 hooks.json 失败: %w", err)
			}
			if root == nil {
				root = make(map[string]any)
			}
		}
	}
	hooksMap, ok := root["hooks"].(map[string]any)
	if !ok || hooksMap == nil {
		if !install {
			return nil
		}
		hooksMap = make(map[string]any)
		root["hooks"] = hooksMap
	}

	events := []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PostToolUseFailure", "PermissionRequest", "Notification", "Stop"}
	if !install {
		seen := make(map[string]bool, len(events)+len(hooksMap))
		for _, ev := range events {
			seen[ev] = true
		}
		for ev := range hooksMap {
			if !seen[ev] {
				events = append(events, ev)
				seen[ev] = true
			}
		}
	}
	for _, ev := range events {
		var list []any
		if rawList, ok := hooksMap[ev].([]any); ok {
			list = rawList
		}
		var filtered []any
		for _, entry := range list {
			m, ok := entry.(map[string]any)
			if !ok {
				filtered = append(filtered, entry)
				continue
			}
			innerHooks, hasInner := m["hooks"].([]any)
			if !hasInner {
				filtered = append(filtered, entry)
				continue
			}
			var keptInner []any
			for _, ih := range innerHooks {
				ihm, ok := ih.(map[string]any)
				if !ok {
					keptInner = append(keptInner, ih)
					continue
				}
				if c, _ := ihm["command"].(string); !isOurHookCommand(c) {
					keptInner = append(keptInner, ih)
				}
			}
			if len(keptInner) > 0 {
				cp := make(map[string]any, len(m))
				for k, v := range m {
					cp[k] = v
				}
				cp["hooks"] = keptInner
				filtered = append(filtered, cp)
			}
		}
		if install {
			filtered = append(filtered, map[string]any{
				"matcher": "",
				"hooks": []any{
					map[string]any{
						"type":    "command",
						"command": cmdPrefix + ev,
						"timeout": 3,
					},
				},
			})
		}
		if len(filtered) > 0 {
			hooksMap[ev] = filtered
		} else {
			delete(hooksMap, ev)
		}
	}

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(hooksPath, append(out, '\n'))
}
