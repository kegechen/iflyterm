package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

// AgyContextStats summarizes the latest model & token context usage of an agy conversation.
type AgyContextStats struct {
	Model           string  `json:"model"`
	InputTokens     int     `json:"input_tokens"`
	CacheReadTokens int     `json:"cache_read_tokens"`
	OutputTokens    int     `json:"output_tokens"`
	ContextUsed     int     `json:"context_used"`
	ContextLimit    int     `json:"context_limit"`
	ContextPercent  float64 `json:"context_percent"`
	CacheHitPercent float64 `json:"cache_hit_percent"`
	UserTurns       int     `json:"user_turns"`
	CompactCount    int     `json:"compact_count"`
	TotalSteps      int     `json:"total_steps"`
	ToolCallsCount  int     `json:"tool_calls_count"`
	SubagentCount   int     `json:"subagent_count"`
	BtwCount        int     `json:"btw_count"`
	ActiveTitle     string  `json:"active_title,omitempty"`
	Cwd             string  `json:"cwd,omitempty"`
}

// AgySessionEntry represents one switchable session in the Monitor "会话" tab (main / subagent / btw).
type AgySessionEntry struct {
	ConversationID string `json:"conversation_id"`
	Kind           string `json:"kind"` // "main" | "subagent" | "btw"
	Title          string `json:"title"`
	Role           string `json:"role,omitempty"`
	AgentType      string `json:"agent_type,omitempty"`
	Status         string `json:"status"` // "running" | "idle" | "done" | "killed"
	Preview        string `json:"preview,omitempty"`
	Model          string `json:"model,omitempty"`
	StepCount      int    `json:"step_count,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

// ExternalBuildStatus describes the status reported by an external build tool (rbuild / winbuild / custom script).
type ExternalBuildStatus struct {
	Name   string `json:"name"`   // "rbuild" | "winbuild" | "custom"
	Status string `json:"status"` // "ok" | "offline" | "timeout"
	Output string `json:"output"`
}

// AgyBgTask describes a background shell/workflow task launched inside an agy conversation.
type AgyBgTask struct {
	TaskID          string `json:"task_id"`
	Kind            string `json:"kind,omitempty"`  // "winbuild" | "rbuild" | "build_tea" | "ibuild" | "devops" | "workflow" | "shell"
	Label           string `json:"label,omitempty"` // short tool badge label
	Description     string `json:"description"`
	Stage           string `json:"stage,omitempty"` // concise live stage inferred from log tail (sanitized)
	Status          string `json:"status"`          // "running" | "done" | "failed"
	IsDaemon        bool   `json:"is_daemon,omitempty"`
	IsTimer         bool   `json:"is_timer,omitempty"`
	DurationSeconds int    `json:"duration_seconds,omitempty"`
	CronExpression  string `json:"cron_expression,omitempty"`
	TimerCondition  string `json:"timer_condition,omitempty"`
	FireAt          string `json:"fire_at,omitempty"`
	ExitCode        *int   `json:"exit_code,omitempty"`
	Duration        string `json:"duration,omitempty"`
	LogPath         string `json:"log_path,omitempty"`
	LogBytes        int64  `json:"log_bytes,omitempty"`
	StartedAt       string `json:"started_at,omitempty"`
	UpdatedAt       string `json:"updated_at,omitempty"`
}

// AgyTaskSummary is a lightweight, path-free summary of an active background
// build/workflow/shell task exposed on conversation lists, chat snapshots, and WS frames.
type AgyTaskSummary struct {
	TaskID      string `json:"task_id"`
	Kind        string `json:"kind,omitempty"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description"`
	Stage       string `json:"stage,omitempty"`
	IsDaemon    bool   `json:"is_daemon,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	LogBytes    int64  `json:"log_bytes,omitempty"`
}

// AgyTimerSummary is a lightweight, path-free summary of an active schedule/cron timer
// exposed on conversation lists, chat snapshots, and WS frames for UI countdown popovers.
type AgyTimerSummary struct {
	TaskID          string `json:"task_id"`
	Description     string `json:"description"`
	DurationSeconds int    `json:"duration_seconds,omitempty"`
	CronExpression  string `json:"cron_expression,omitempty"`
	TimerCondition  string `json:"timer_condition,omitempty"`
	IsDaemon        bool   `json:"is_daemon,omitempty"`
	StartedAt       string `json:"started_at,omitempty"`
	FireAt          string `json:"fire_at,omitempty"`
}

// LocalBuildProc represents an active local build tool process on the workstation.
type LocalBuildProc struct {
	PID  uint32 `json:"pid"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type stepTimePoint struct {
	step int
	at   time.Time
}

type parentSubagentRef struct {
	ConversationID string
	Role           string
	AgentType      string
	Prompt         string
	LastReply      string
	CreatedAt      string
	UpdatedAt      string
	Killed         bool
}

type agyTranscriptMeta struct {
	firstStepAt  time.Time
	lastStepAt   time.Time
	maxStepIndex int
	stepTimes    []stepTimePoint
	subagents    map[string]*parentSubagentRef
	subOrder     []string
}

type cachedSideThreadMeta struct {
	size           int64
	modNano        int64
	kind           string // "subagent" | "btw" | "main"
	parentConvID   string
	firstStepIndex int
	firstStepAt    time.Time
	title          string
	preview        string
	model          string
	stepCount      int
	runState       string
	updatedAt      string
}

type cachedSideHeader struct {
	size           int64
	modNano        int64
	kind           string // "subagent" | "btw" | "main"
	parentConvID   string
	firstStepIndex int
	firstStepAt    time.Time
	title          string
	updatedAt      string
}

const (
	maxTelemetryCacheEntries   = 128
	defaultMonitorHistoryLimit = 5
	maxMonitorHistoryLimit     = 200
	sideThreadRunningCutoff    = 3 * time.Minute
)

type cachedFinishedTaskLogStat struct {
	logBytes  int64
	updatedAt string
}

// Test hooks invoked when real full parses / finished task log stats execute on disk.
var (
	onAgyTelemetryParsedForTest  func(convID string, incremental bool)
	onSideThreadFullParseForTest atomic.Pointer[func(string)]
	onFinishedTaskLogStatForTest atomic.Pointer[func(string)]
)

type pendingRunCall struct {
	summary         string
	kind            string
	label           string
	isDaemon        bool
	isTimer         bool
	durationSeconds int
	cronExpression  string
	timerCondition  string
}

type telemetryParseState struct {
	stats             AgyContextStats
	meta              agyTranscriptMeta
	tasksByID         map[string]*AgyBgTask
	taskOrder         []string
	pendingRunCalls   []pendingRunCall
	pendingSubCalls   []pendingSubagentCall
	lastSampleStep    int
	byteOffset        int64
	headerFingerprint fileHeaderFingerprint
	tailFingerprint   fileTailFingerprint
}

type telemetryFlightResult struct {
	ctx     AgyContextStats
	tasks   []AgyBgTask
	meta    agyTranscriptMeta
	modTime time.Time
}

type cachedTelemetry struct {
	size             int64
	modNano          int64
	ctx              AgyContextStats
	tasks            []AgyBgTask
	meta             agyTranscriptMeta
	state            *telemetryParseState
	accessedUnixNano *atomic.Int64
}

type telemetryStore struct {
	mu                     sync.RWMutex
	byConv                 map[string]cachedTelemetry
	sideByConv             map[string]cachedSideThreadMeta
	sideHeaderByConv       map[string]cachedSideHeader
	finishedTaskLogByPath  map[string]cachedFinishedTaskLogStat
	lruClock               atomic.Int64
	sf                     convSingleflight[telemetryFlightResult]
	extBuildMu             sync.Mutex
	extBuildsCache         []ExternalBuildStatus
	extBuildsReady         bool
	extBuildsRefreshing    bool
	rbuildCache            string
	rbuildAt               time.Time
}

func newTelemetryStore() *telemetryStore {
	return &telemetryStore{
		byConv:                make(map[string]cachedTelemetry),
		sideByConv:            make(map[string]cachedSideThreadMeta),
		sideHeaderByConv:      make(map[string]cachedSideHeader),
		finishedTaskLogByPath: make(map[string]cachedFinishedTaskLogStat),
	}
}

var (
	modelContextBracketRe = regexp.MustCompile(`(?i)[\[\(]\s*(\d+(?:\.\d+)?)\s*([mk])\s*[\]\)]`)
	modelContextTokenMRe  = regexp.MustCompile(`(?i)(?:^|[\s/_-])([1-8])m(?:$|[\s/_-])`)
)

// parseExplicitModelContextSuffix extracts an explicit context window annotation
// from a model ID such as "deepseek-v4.1-flash[1m]", "claude-opus-4-6[1m]",
// "group/smart-split(2m)", or "custom-model[200k]". Returns 0 if none is present.
func parseExplicitModelContextSuffix(model string) int {
	if m := modelContextBracketRe.FindStringSubmatch(model); len(m) == 3 {
		v, err := strconv.ParseFloat(m[1], 64)
		if err == nil && v > 0 {
			switch strings.ToLower(m[2]) {
			case "m":
				if v >= 0.5 && v <= 16 {
					return int(math.Round(v * 1_000_000))
				}
			case "k":
				if v >= 4 && v <= 4096 {
					return int(math.Round(v * 1_000))
				}
			}
		}
	}
	if m := modelContextTokenMRe.FindStringSubmatch(model); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil && v >= 1 && v <= 8 {
			return v * 1_000_000
		}
	}
	return 0
}

func estimateModelContextLimit(model string) int {
	if explicit := parseExplicitModelContextSuffix(model); explicit > 0 {
		return explicit
	}
	lower := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.Contains(lower, "gemini"):
		return 1_000_000
	case strings.Contains(lower, "deepseek-v4"), strings.Contains(lower, "deepseek_v4"):
		return 1_000_000
	case strings.Contains(lower, "deepseek"):
		return 128_000
	case strings.Contains(lower, "claude"):
		return 200_000
	case strings.Contains(lower, "gpt-4.1"):
		return 1_000_000
	case strings.Contains(lower, "gpt"):
		return 200_000
	default:
		return 1_000_000
	}
}

var (
	bgTaskStartRe        = regexp.MustCompile(`(?m)^Tool is running as a background task with task id:\s*[^\s/]+/(task-\d+)`)
	bgTaskDescRe         = regexp.MustCompile(`(?m)^Task Description:\s*(.+)$`)
	bgTaskLogRe          = regexp.MustCompile(`file:///([^\s\r\n]+?\.log)`)
	bgTaskDoneRe         = regexp.MustCompile(`Task id "[^"]*/(task-\d+)" finished with result:`)
	bgTaskSenderRe       = regexp.MustCompile(`sender=[^\s/]+/(task-\d+)`)
	msgAnySenderRe       = regexp.MustCompile(`sender=([^\s\]>]+)`)
	timerDescDurationRe  = regexp.MustCompile(`(?i)\bTimer:\s*([0-9]+(?:\.[0-9]+)?[a-zA-Z]+(?:[0-9]+[a-zA-Z]+)*)`)
	timerDescCronRe      = regexp.MustCompile(`(?i)\bCron:\s*([^,\r\n]+)`)
	bgTaskDurRe          = regexp.MustCompile(`(?m)^Duration:\s*([^\r\n]+)`)
	bgTaskExitRe         = regexp.MustCompile(`Command exited with code\s+(-?\d+)`)
	subagentCreatedRe    = regexp.MustCompile(`Created the following subagent:\s*\{[\s\S]*?"conversationId"\s*:\s*"([0-9a-fA-F-]{36})"`)
	subagentSenderRe     = regexp.MustCompile(`sender=([0-9a-fA-F-]{36})(?:\s|$)`)
	manageSubagentsArrRe = regexp.MustCompile(`You have \d+ active subagent\(s\):\s*(\[[^\r\n]+\])`)

	taskKindWinbuildCmdRe = regexp.MustCompile(`(?im)(?:^|[;&|(]\s*)(?:(?:["']?(?:[A-Za-z]:)?[^\s"'&|;()]*[/\\])?winbuild(?:\.exe)?["']?)(?:\s|$)`)
	taskKindWinbuildSumRe = regexp.MustCompile(`(?i)\bwinbuild\b`)
	taskKindRbuildCmdRe   = regexp.MustCompile(`(?im)(?:^|[;&|(]\s*)(?:(?:["']?(?:[A-Za-z]:)?[^\s"'&|;()]*[/\\])?rbuild(?:\.ps1|\.sh)?["']?)(?:\s|$)`)
	taskKindRbuildSumRe   = regexp.MustCompile(`(?i)\brbuild\b`)
	taskKindBuildTeaRe    = regexp.MustCompile(`(?i)(?:tea_build\.py|\bbuild_tea\b)`)
	taskKindDevopsCmdRe   = regexp.MustCompile(`(?im)(?:^|[;&|(]\s*)(?:(?:["']?(?:[A-Za-z]:)?[^\s"'&|;()]*[/\\])?devops-build(?:\.ps1|\.exe)?["']?(?:\s|$)|devops\s+(?:pipeline|build|run)\b)`)
	taskKindIbuildCmdRe   = regexp.MustCompile(`(?im)(?:^|[;&|(]\s*)(?:(?:["']?(?:[A-Za-z]:)?[^\s"'&|;()]*[/\\])?ibuild(?:\.py|\.ps1|\.exe)?["']?)(?:\s|$)`)
	winbuildQueuedPosRe   = regexp.MustCompile(`\bpos=(\d+)`)
	ansiEscapeStripRe     = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))`)
	taskStageIPv4Re       = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b`)
	taskStageWinPathRe    = regexp.MustCompile(`[A-Za-z]:[\\/][^\s"'<>|]+`)
	taskStageUNCPathRe    = regexp.MustCompile(`\\\\[^\s\\/"'<>|]+\\[^\s"'<>|]+`)
	taskStageUnixPathRe   = regexp.MustCompile(`(?:/Users/|/home/|/root/)[^\s"'<>|]+`)
	taskStageURLCredRe       = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s@]+@`)
	taskStageExtraKVRe       = regexp.MustCompile(`(?i)\b(clientKey|artifact_auth)(\s*[=:]\s*)[^\s&",;}\]]+`)
	taskStageCurlHeaderRe    = regexp.MustCompile(`(?i)^%\s*total\s+%\s*received\b`)
	taskStageCurlSubHeaderRe = regexp.MustCompile(`(?i)^dload\s+upload\s+total\s+spent\s+left\s+speed$`)
	taskStageBracketBarRe    = regexp.MustCompile(`[\[\|]\s*[=\-#\*>─━█▓▒░▌▍▎▏]{3,}(?:\s+[=\-#\*>─━█▓▒░▌▍▎▏]*)?\s*[\]\|]`)
	taskStagePercentRe       = regexp.MustCompile(`\b\d+(?:\.\d+)?%`)
	taskStageMeterNumRe      = regexp.MustCompile(`(?i)^(?:\d{1,3}(?:,\d{3})+|\d+(?:\.\d+)?)(?:%|(?:[kmgt]i?b?|b)(?:/s)?|it/s|ms|[smh](?:\d+[sm])?(?:\d+s)?)?$`)
	taskStageMeterRatRe      = regexp.MustCompile(`(?i)^(?:\d+(?:\.\d+)?(?:[kmgt]i?b?|b)?)/(?:\d+(?:\.\d+)?(?:[kmgt]i?b?|b)?)$`)
	taskStageMeterTimRe      = regexp.MustCompile(`^(?:--:--(?::--)?|\d{1,3}:\d{2}(?::\d{2})?)(?:<(?:--:--(?::--)?|\d{1,3}:\d{2}(?::\d{2})?))?$`)
	taskStagePctBarGlueRe    = regexp.MustCompile(`^\d+(?:\.\d+)?%[\[\|]?[=\-#\*>─━█▓▒░▌▍▎▏]+$`)
)

type cachedTaskLogStage struct {
	size    int64
	modNano int64
	curKind string
	kind    string
	stage   string
}

var (
	taskLogStageMu    sync.Mutex
	taskLogStageCache = make(map[string]cachedTaskLogStage)
)

func classifyBgTaskKind(toolName, commandLine, summary string) (string, string) {
	if strings.EqualFold(strings.TrimSpace(toolName), "run_workflow") {
		return "workflow", "workflow"
	}
	cmd := strings.TrimSpace(commandLine)
	sum := strings.TrimSpace(summary)
	if cmd != "" {
		switch {
		case taskKindWinbuildCmdRe.MatchString(cmd):
			return "winbuild", "winbuild"
		case taskKindRbuildCmdRe.MatchString(cmd):
			return "rbuild", "rbuild"
		case taskKindBuildTeaRe.MatchString(cmd):
			return "build_tea", "build_tea"
		case taskKindDevopsCmdRe.MatchString(cmd):
			return "devops", "devops"
		case taskKindIbuildCmdRe.MatchString(cmd):
			return "ibuild", "ibuild"
		default:
			return "shell", ""
		}
	}
	switch {
	case taskKindWinbuildSumRe.MatchString(sum):
		return "winbuild", "winbuild"
	case taskKindRbuildSumRe.MatchString(sum):
		return "rbuild", "rbuild"
	case taskKindBuildTeaRe.MatchString(sum):
		return "build_tea", "build_tea"
	default:
		return "shell", ""
	}
}

func labelForBgTaskKind(kind string) string {
	switch kind {
	case "winbuild", "rbuild", "build_tea", "ibuild", "devops", "workflow":
		return kind
	default:
		return ""
	}
}

func resolveCanonicalPathWithAncestor(p string) string {
	clean := filepath.Clean(p)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if eval, err := filepath.EvalSymlinks(clean); err == nil {
		return eval
	}
	// If leaf does not exist yet (e.g. task log not created, Windows 8.3 RUNNER~1 short path,
	// or macOS /var -> /private/var), resolve symlinks on the nearest existing ancestor.
	var suffix []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
		if eval, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(suffix))
			parts = append(parts, eval)
			for i := len(suffix) - 1; i >= 0; i-- {
				parts = append(parts, suffix[i])
			}
			return filepath.Join(parts...)
		}
	}
}

func isPathInsideDir(targetPath, baseDir string) bool {
	if targetPath == "" || baseDir == "" {
		return false
	}
	cleanBase := resolveCanonicalPathWithAncestor(baseDir)
	cleanTarget := resolveCanonicalPathWithAncestor(targetPath)
	if runtime.GOOS == "windows" {
		cleanBase = strings.ToLower(cleanBase)
		cleanTarget = strings.ToLower(cleanTarget)
	}
	rel, err := filepath.Rel(cleanBase, cleanTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

func isPathInsideAgyBrainDir(targetPath string) bool {
	if isPathInsideDir(targetPath, agyBrainDir()) {
		return true
	}
	if deskDir := agyBrainDirForProvider(providerAgyDesktop); deskDir != "" && deskDir != agyBrainDir() {
		return isPathInsideDir(targetPath, deskDir)
	}
	return false
}

func resolveSafeTaskLogPath(rawLog, defaultLogPath string) string {
	s := strings.TrimSpace(rawLog)
	if s == "" {
		return defaultLogPath
	}
	if runtime.GOOS != "windows" && !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	candidate := filepath.FromSlash(s)
	// Reject UNC paths and control characters before touching the filesystem.
	if strings.HasPrefix(candidate, `\\`) || strings.HasPrefix(s, "//") {
		return defaultLogPath
	}
	cleanCand, ok := sanitizeLocalPath(candidate)
	if !ok {
		return defaultLogPath
	}
	if !isPathInsideAgyBrainDir(cleanCand) {
		return defaultLogPath
	}
	return cleanCand
}

func sanitizeTaskDescription(raw string, redactPaths bool) string {
	s := ansiEscapeStripRe.ReplaceAllString(raw, "")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = taskStageURLCredRe.ReplaceAllString(s, "${1}***@")
	s = taskStageExtraKVRe.ReplaceAllString(s, "${1}${2}***")
	s = redactSearchSnippet(s)
	if redactPaths {
		s = taskStageUNCPathRe.ReplaceAllString(s, "[path]")
		s = taskStageWinPathRe.ReplaceAllString(s, "[path]")
		s = taskStageUnixPathRe.ReplaceAllString(s, "[path]")
		s = taskStageIPv4Re.ReplaceAllString(s, "[host]")
	}
	s = collapseSnippetWhitespace(s)
	return strings.TrimSpace(s)
}

func readTaskLogTail(logPath string, maxBytes int64) string {
	if logPath == "" || maxBytes <= 0 || !isPathInsideAgyBrainDir(logPath) {
		return ""
	}
	f, err := os.Open(logPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() || fi.Size() <= 0 {
		return ""
	}
	size := fi.Size()
	start := int64(0)
	if size > maxBytes {
		start = size - maxBytes
	}
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return ""
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil || len(raw) == 0 {
		return ""
	}
	if start > 0 {
		if idx := bytes.IndexAny(raw, "\r\n"); idx >= 0 && idx+1 < len(raw) {
			raw = raw[idx+1:]
		}
	}
	return strings.ToValidUTF8(string(raw), "")
}

func isTaskStageBarOrPunctToken(tok string) bool {
	if tok == "" {
		return true
	}
	for _, r := range tok {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func isTaskStageNoiseLine(s string) bool {
	if s == "" {
		return true
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "profile loaded in ") ||
		strings.HasPrefix(low, "ps ") ||
		strings.HasPrefix(s, "===") ||
		strings.HasPrefix(s, "---") {
		return true
	}
	runeCnt := 0
	hasAlphaNum := false
	for _, r := range s {
		runeCnt++
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			hasAlphaNum = true
		}
	}
	if runeCnt <= 1 || !hasAlphaNum {
		return true
	}
	if taskStageCurlHeaderRe.MatchString(low) ||
		(strings.Contains(low, "% total") && strings.Contains(low, "% received")) ||
		taskStageCurlSubHeaderRe.MatchString(low) {
		return true
	}
	if taskStageBracketBarRe.MatchString(s) && taskStagePercentRe.MatchString(s) {
		return true
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return true
	}
	allMeter := true
	nonAuxMeter := 0
	for _, f := range fields {
		if isTaskStageBarOrPunctToken(f) {
			nonAuxMeter++
			continue
		}
		trimmed := strings.Trim(f, "[](),;:")
		if trimmed == "" {
			nonAuxMeter++
			continue
		}
		fl := strings.ToLower(trimmed)
		if fl == "eta" || fl == "in" {
			continue
		}
		if taskStageMeterNumRe.MatchString(trimmed) ||
			taskStageMeterRatRe.MatchString(trimmed) ||
			taskStageMeterTimRe.MatchString(trimmed) ||
			taskStagePctBarGlueRe.MatchString(f) {
			nonAuxMeter++
			continue
		}
		allMeter = false
		break
	}
	return allMeter && nonAuxMeter > 0
}

func sanitizeTaskStageLine(raw string) string {
	s := ansiEscapeStripRe.ReplaceAllString(raw, "")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' {
			return ' '
		}
		return r
	}, s)
	s = collapseSnippetWhitespace(s)
	s = strings.TrimSpace(s)
	if s == "" || isTaskStageNoiseLine(s) {
		return ""
	}
	s = taskStageURLCredRe.ReplaceAllString(s, "${1}***@")
	s = taskStageExtraKVRe.ReplaceAllString(s, "${1}${2}***")
	s = redactSearchSnippet(s)
	s = taskStageUNCPathRe.ReplaceAllString(s, "[path]")
	s = taskStageWinPathRe.ReplaceAllString(s, "[path]")
	s = taskStageUnixPathRe.ReplaceAllString(s, "[path]")
	s = taskStageIPv4Re.ReplaceAllString(s, "[host]")
	s = collapseSnippetWhitespace(s)
	s = strings.TrimSpace(s)
	if s == "" || s == "[path]" || s == "[host]" || isTaskStageNoiseLine(s) {
		return ""
	}
	return truncateRunes(s, 44)
}

func inferBgTaskKindAndStage(curKind, logTail string) (string, string) {
	kind := curKind
	if logTail == "" {
		if kind == "workflow" {
			return kind, "执行工作流中"
		}
		return kind, ""
	}
	if kind == "" || kind == "shell" {
		lowTail := strings.ToLower(logTail)
		switch {
		case strings.Contains(logTail, "WINBUILD_EVENT:") || strings.Contains(lowTail, "[winbuild]") || strings.Contains(lowTail, "[winbuild-agent]"):
			kind = "winbuild"
		case strings.Contains(logTail, "RBUILD_EVENT:") || strings.Contains(lowTail, "[rbuild]"):
			kind = "rbuild"
		case strings.Contains(lowTail, "tea_build.py") || strings.Contains(lowTail, "[build_tea]"):
			kind = "build_tea"
		case strings.Contains(lowTail, "[devops-build]") || strings.Contains(lowTail, "devops_event:"):
			kind = "devops"
		case strings.Contains(lowTail, "[ibuild]") || strings.Contains(lowTail, "ibuild_event:"):
			kind = "ibuild"
		}
	}

	normalized := strings.ReplaceAll(logTail, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		ln := strings.TrimSpace(ansiEscapeStripRe.ReplaceAllString(lines[i], ""))
		if ln == "" {
			continue
		}
		low := strings.ToLower(ln)
		switch kind {
		case "winbuild":
			isWinbuildLine := strings.HasPrefix(ln, "WINBUILD_EVENT:") ||
				strings.HasPrefix(low, "[winbuild]") ||
				strings.HasPrefix(low, "[winbuild-agent]")
			if !isWinbuildLine {
				continue
			}
			switch {
			case strings.Contains(ln, "WINBUILD_EVENT:DONE"):
				return kind, "清理收尾中"
			case strings.Contains(low, "post-build cleanup") || strings.Contains(ln, "远端清理"):
				return kind, "清理远端缓存"
			case strings.Contains(ln, "WINBUILD_EVENT:STARTED") || strings.Contains(low, "[winbuild-agent] running"):
				return kind, "远端编译中"
			case strings.Contains(ln, "WINBUILD_EVENT:QUEUED"):
				if pm := winbuildQueuedPosRe.FindStringSubmatch(ln); len(pm) >= 2 && pm[1] != "0" {
					return kind, "排队中 #" + pm[1]
				}
				return kind, "排队等待中"
			case strings.Contains(ln, "WINBUILD_EVENT:SYNCED") || strings.Contains(ln, "同步完成"):
				return kind, "源码已同步"
			case strings.Contains(ln, "WINBUILD_EVENT:SYNCING") || strings.Contains(ln, "同步源码"):
				return kind, "同步源码中"
			case strings.Contains(ln, "降级") || strings.Contains(low, "fallback"):
				return kind, "本机降级编译"
			case strings.Contains(ln, "已连接远端构建机") || strings.Contains(ln, "连接远端"):
				return kind, "已连远端构建机"
			}
		case "rbuild":
			switch {
			case strings.HasPrefix(ln, "RBUILD_EVENT:DONE"):
				return kind, "清理收尾中"
			case strings.HasPrefix(ln, "RBUILD_EVENT:FETCHING") || strings.HasPrefix(ln, "RBUILD_EVENT:FETCHED"):
				return kind, "拉取产物中"
			case strings.HasPrefix(ln, "RBUILD_EVENT:STARTED"):
				return kind, "远端编译中"
			case strings.HasPrefix(ln, "RBUILD_EVENT:QUEUED"):
				return kind, "排队等待构建机"
			case strings.HasPrefix(ln, "RBUILD_EVENT:SYNCING") || strings.HasPrefix(ln, "RBUILD_EVENT:SYNCED"):
				return kind, "同步源码中"
			case strings.HasPrefix(low, "[rbuild]") && (strings.Contains(ln, "清理") || strings.Contains(low, "cleanup")):
				return kind, "清理远端缓存"
			case strings.HasPrefix(low, "[rbuild]") && (strings.Contains(ln, "下载") || strings.Contains(ln, "拉取")):
				return kind, "拉取产物中"
			case strings.HasPrefix(low, "[rbuild]") && (strings.Contains(ln, "排队") || strings.Contains(low, "queue")):
				return kind, "排队等待构建机"
			case strings.HasPrefix(low, "[rbuild]") && strings.Contains(ln, "同步"):
				return kind, "同步源码中"
			}
		case "build_tea", "ibuild", "devops":
			switch {
			case strings.Contains(ln, "下载") || strings.Contains(ln, "拉取") || strings.Contains(low, "download"):
				return kind, "下载产物中"
			case strings.Contains(ln, "构建中") || strings.Contains(ln, "打包") || strings.Contains(low, "building") || strings.Contains(low, "running") || strings.Contains(low, "in_progress"):
				return kind, "云端构建中"
			case strings.Contains(ln, "排队") || strings.Contains(low, "queued") || strings.Contains(low, "pending") || strings.Contains(low, "waiting"):
				return kind, "云端排队中"
			case strings.Contains(ln, "触发") || strings.Contains(ln, "已提交") || strings.Contains(low, "trigger"):
				return kind, "已触发云端构建"
			}
		}
	}

	if kind == "workflow" {
		return kind, "执行工作流中"
	}
	if kind == "winbuild" || kind == "rbuild" {
		return kind, "远端任务执行中"
	}
	if kind == "build_tea" || kind == "ibuild" || kind == "devops" {
		return kind, "云端构建执行中"
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if clean := sanitizeTaskStageLine(lines[i]); clean != "" {
			return kind, clean
		}
	}
	return kind, ""
}

func resolveCachedTaskLogStage(logPath string, size, modNano int64, curKind string) (string, string) {
	if logPath == "" || size <= 0 {
		return inferBgTaskKindAndStage(curKind, "")
	}
	taskLogStageMu.Lock()
	if c, ok := taskLogStageCache[logPath]; ok && c.size == size && c.modNano == modNano && c.curKind == curKind {
		taskLogStageMu.Unlock()
		return c.kind, c.stage
	}
	taskLogStageMu.Unlock()

	tail := readTaskLogTail(logPath, 16384)
	newKind, stage := inferBgTaskKindAndStage(curKind, tail)

	taskLogStageMu.Lock()
	if len(taskLogStageCache) > 128 {
		taskLogStageCache = make(map[string]cachedTaskLogStage)
	}
	taskLogStageCache[logPath] = cachedTaskLogStage{
		size:    size,
		modNano: modNano,
		curKind: curKind,
		kind:    newKind,
		stage:   stage,
	}
	taskLogStageMu.Unlock()
	return newKind, stage
}

// extractInterAgentMessage strips the <SYSTEM_MESSAGE> [Message] envelope and returns the inner content payload.
func extractInterAgentMessage(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	if idx := strings.Index(s, "<SYSTEM_MESSAGE>\n"); idx >= 0 {
		s = s[idx+len("<SYSTEM_MESSAGE>\n"):]
	} else if idx := strings.Index(s, "[Message]"); idx >= 0 {
		s = s[idx:]
	}
	if end := strings.LastIndex(s, "</SYSTEM_MESSAGE>"); end >= 0 {
		s = s[:end]
	}
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "[Message]") {
		return ""
	}
	// Skip background task completion notifications which also start with [Message].
	if bgTaskSenderRe.MatchString(s) || bgTaskDoneRe.MatchString(s) {
		return ""
	}
	if idx := strings.Index(s, " content="); idx >= 0 {
		return strings.TrimSpace(s[idx+len(" content="):])
	}
	return ""
}

type rawTelemetryStep struct {
	StepIndex       int             `json:"step_index"`
	Source          string          `json:"source"`
	Type            string          `json:"type"`
	Status          string          `json:"status"`
	CreatedAt       string          `json:"created_at"`
	Model           string          `json:"model"`
	InputTokens     int             `json:"input_tokens"`
	CacheReadTokens int             `json:"cache_read_tokens"`
	OutputTokens    int             `json:"output_tokens"`
	Content         string          `json:"content"`
	ToolCalls       []rawAgyToolReq `json:"tool_calls"`
}

func cleanOptionalArgString(args map[string]any, key string) string {
	if len(args) == 0 {
		return ""
	}
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	s := cleanArgString(v)
	if strings.EqualFold(s, "null") {
		return ""
	}
	return s
}

const maxTimerDurationSeconds = 365 * 24 * 3600

func cleanArgInt(raw any) int {
	if raw == nil {
		return 0
	}
	var val int64
	switch v := raw.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return 0
		}
		if v > float64(maxTimerDurationSeconds) {
			return maxTimerDurationSeconds
		}
		val = int64(v)
	case int:
		val = int64(v)
	case int64:
		val = v
	case json.Number:
		if n, err := v.Int64(); err == nil {
			val = n
		}
	case string:
		s := strings.TrimSpace(v)
		if unq, err := strconv.Unquote(s); err == nil {
			s = strings.TrimSpace(unq)
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			val = n
		}
	}
	if val <= 0 {
		return 0
	}
	if val > maxTimerDurationSeconds {
		return maxTimerDurationSeconds
	}
	return int(val)
}

func parseTimerDescDurationSeconds(content string) int {
	m := timerDescDurationRe.FindStringSubmatch(content)
	if len(m) < 2 {
		return 0
	}
	d, err := time.ParseDuration(strings.TrimSpace(m[1]))
	if err != nil || d <= 0 {
		return 0
	}
	sec := int64(d / time.Second)
	if sec <= 0 {
		sec = 1
	}
	if sec > maxTimerDurationSeconds {
		sec = maxTimerDurationSeconds
	}
	return int(sec)
}

func parseTimerDescCron(content string) string {
	m := timerDescCronRe.FindStringSubmatch(content)
	if len(m) < 2 {
		return ""
	}
	return truncateRunes(strings.TrimSpace(m[1]), 64)
}

func computeTimerFireAt(startedAt string, durationSeconds int) string {
	if startedAt == "" || durationSeconds <= 0 || durationSeconds > maxTimerDurationSeconds {
		return ""
	}
	ts, err := time.Parse(time.RFC3339Nano, startedAt)
	if err != nil {
		ts, err = time.Parse(time.RFC3339, startedAt)
		if err != nil {
			return ""
		}
	}
	return ts.Add(time.Duration(durationSeconds) * time.Second).UTC().Format(time.RFC3339)
}

func timerConditionMatchedBySender(cond, sender string) bool {
	c := strings.TrimSpace(cond)
	if c == "" || strings.EqualFold(c, "never") || sender == "" {
		return false
	}
	if strings.EqualFold(c, "any") {
		return true
	}
	return sender == c || strings.HasSuffix(sender, "/"+c) || strings.HasPrefix(sender, c+"/")
}

func extractTaskDescription(content, fallbackSummary, tid string) string {
	if fallbackSummary != "" {
		return truncateRunes(sanitizeTaskDescription(fallbackSummary, false), 140)
	}
	idx := strings.Index(content, "Task Description:")
	if idx >= 0 {
		rest := strings.ReplaceAll(content[idx+len("Task Description:"):], "\r\n", "\n")
		for _, rawLine := range strings.Split(rest, "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" ||
				strings.HasPrefix(line, "$ErrorActionPreference") ||
				strings.HasPrefix(line, "$env:") ||
				strings.HasPrefix(line, "#") ||
				strings.HasPrefix(line, "Log:") ||
				strings.HasPrefix(line, "Created At:") {
				continue
			}
			if cleaned := sanitizeTaskDescription(line, true); cleaned != "" {
				return truncateRunes(cleaned, 110)
			}
		}
	}
	if dm := bgTaskDescRe.FindStringSubmatch(content); len(dm) >= 2 {
		if cleaned := sanitizeTaskDescription(strings.TrimSpace(dm[1]), true); cleaned != "" {
			return truncateRunes(cleaned, 110)
		}
	}
	return tid
}

func (ts *telemetryStore) getForConversation(convID string) (AgyContextStats, []AgyBgTask) {
	ctx, tasks, _ := ts.getFullForConversation(convID)
	return ctx, tasks
}

func (ts *telemetryStore) getFullForConversation(convID string) (AgyContextStats, []AgyBgTask, agyTranscriptMeta) {
	if !isValidConvID(convID) {
		return AgyContextStats{}, nil, agyTranscriptMeta{}
	}
	prov, tp := resolveSessionPath(convID)
	if tp == "" {
		return AgyContextStats{}, nil, agyTranscriptMeta{}
	}
	fi, err := os.Stat(tp)
	if err != nil {
		return AgyContextStats{}, nil, agyTranscriptMeta{}
	}
	size := fi.Size()
	modNano := fi.ModTime().UnixNano()

	ts.mu.RLock()
	if c, ok := ts.byConv[convID]; ok && c.size == size && c.modNano == modNano {
		if c.accessedUnixNano != nil {
			c.accessedUnixNano.Store(nextMonotonicUnixNano(&ts.lruClock))
		}
		tasksCopy := make([]AgyBgTask, len(c.tasks))
		copy(tasksCopy, c.tasks)
		ctxCopy := c.ctx
		metaCopy := cloneTranscriptMeta(c.meta)
		ts.mu.RUnlock()
		refreshTaskLogStats(tasksCopy, fi.ModTime())
		return ctxCopy, tasksCopy, metaCopy
	}
	ts.mu.RUnlock()

	res, err := ts.sf.Do(convID, func() (telemetryFlightResult, error) {
		curFi, serr := os.Stat(tp)
		if serr != nil {
			return telemetryFlightResult{}, serr
		}
		curSize := curFi.Size()
		curModNano := curFi.ModTime().UnixNano()

		ts.mu.RLock()
		prev, hasPrev := ts.byConv[convID]
		if hasPrev && prev.size == curSize && prev.modNano == curModNano {
			if prev.accessedUnixNano != nil {
				prev.accessedUnixNano.Store(nextMonotonicUnixNano(&ts.lruClock))
			}
			hit := telemetryFlightResult{
				ctx:     prev.ctx,
				tasks:   prev.tasks,
				meta:    prev.meta,
				modTime: curFi.ModTime(),
			}
			ts.mu.RUnlock()
			return hit, nil
		}
		var prevState *telemetryParseState
		if hasPrev {
			prevState = prev.state
		}
		ts.mu.RUnlock()

		var (
			ctxStats      AgyContextStats
			tasks         []AgyBgTask
			meta          agyTranscriptMeta
			nextState     *telemetryParseState
			storedSize    = curSize
			storedModNano = curModNano
			modTime       = curFi.ModTime()
		)
		if isAgyFamilyProvider(prov) {
			ctxStats, tasks, meta, nextState, storedSize, storedModNano, modTime = parseAgyTelemetryIncremental(convID, tp, prevState)
		} else {
			ctxStats, tasks = parseTelemetryByConvID(convID)
		}

		accAtom := new(atomic.Int64)
		accAtom.Store(nextMonotonicUnixNano(&ts.lruClock))

		ts.mu.Lock()
		if ts.byConv == nil {
			ts.byConv = make(map[string]cachedTelemetry)
		}
		ts.byConv[convID] = cachedTelemetry{
			size:             storedSize,
			modNano:          storedModNano,
			ctx:              ctxStats,
			tasks:            tasks,
			meta:             meta,
			state:            nextState,
			accessedUnixNano: accAtom,
		}
		for len(ts.byConv) > maxTelemetryCacheEntries {
			var oldestKey string
			var oldestNano int64
			for k, v := range ts.byConv {
				if k == convID {
					continue
				}
				var tsNano int64
				if v.accessedUnixNano != nil {
					tsNano = v.accessedUnixNano.Load()
				}
				if oldestKey == "" || tsNano < oldestNano {
					oldestKey = k
					oldestNano = tsNano
				}
			}
			if oldestKey == "" {
				break
			}
			delete(ts.byConv, oldestKey)
		}
		ts.mu.Unlock()

		return telemetryFlightResult{
			ctx:     ctxStats,
			tasks:   tasks,
			meta:    meta,
			modTime: modTime,
		}, nil
	})
	if err != nil {
		return AgyContextStats{}, nil, agyTranscriptMeta{}
	}

	tasksCopy := make([]AgyBgTask, len(res.tasks))
	copy(tasksCopy, res.tasks)
	refreshTaskLogStats(tasksCopy, res.modTime)
	return res.ctx, tasksCopy, cloneTranscriptMeta(res.meta)
}

func cloneTranscriptMeta(m agyTranscriptMeta) agyTranscriptMeta {
	out := agyTranscriptMeta{
		firstStepAt:  m.firstStepAt,
		lastStepAt:   m.lastStepAt,
		maxStepIndex: m.maxStepIndex,
	}
	if len(m.stepTimes) > 0 {
		out.stepTimes = make([]stepTimePoint, len(m.stepTimes))
		copy(out.stepTimes, m.stepTimes)
	}
	if len(m.subagents) > 0 {
		out.subagents = make(map[string]*parentSubagentRef, len(m.subagents))
		for k, v := range m.subagents {
			if v != nil {
				cp := *v
				out.subagents[k] = &cp
			}
		}
	}
	if len(m.subOrder) > 0 {
		out.subOrder = make([]string, len(m.subOrder))
		copy(out.subOrder, m.subOrder)
	}
	return out
}

func parseTelemetryFromTranscript(convID, path string) (AgyContextStats, []AgyBgTask) {
	stats, tasks, _ := parseFullAgyTelemetry(convID, path)
	return stats, tasks
}

type pendingSubagentCall struct {
	role      string
	agentType string
	prompt    string
	createdAt string
}

func parseKillSubagentIDs(raw any) []string {
	if raw == nil {
		return nil
	}
	if arr, ok := raw.([]any); ok {
		var ids []string
		for _, v := range arr {
			if s := cleanArgString(v); s != "" {
				ids = append(ids, s)
			}
		}
		return ids
	}
	s := cleanArgString(raw)
	if s == "" {
		return nil
	}
	var ids []string
	if strings.HasPrefix(s, "[") && json.Unmarshal([]byte(s), &ids) == nil {
		return ids
	}
	return nil
}

func newTelemetryParseState() *telemetryParseState {
	return &telemetryParseState{
		stats: AgyContextStats{
			ContextLimit: 1_000_000,
		},
		meta: agyTranscriptMeta{
			subagents: make(map[string]*parentSubagentRef),
		},
		tasksByID:      make(map[string]*AgyBgTask),
		lastSampleStep: -100,
	}
}

func cloneTelemetryParseState(s *telemetryParseState) *telemetryParseState {
	if s == nil {
		return newTelemetryParseState()
	}
	out := &telemetryParseState{
		stats:             s.stats,
		meta:              cloneTranscriptMeta(s.meta),
		tasksByID:         make(map[string]*AgyBgTask, len(s.tasksByID)),
		lastSampleStep:    s.lastSampleStep,
		byteOffset:        s.byteOffset,
		headerFingerprint: s.headerFingerprint,
		tailFingerprint:   s.tailFingerprint,
	}
	if out.meta.subagents == nil {
		out.meta.subagents = make(map[string]*parentSubagentRef)
	}
	for k, v := range s.tasksByID {
		if v == nil {
			continue
		}
		cp := *v
		if v.ExitCode != nil {
			ec := *v.ExitCode
			cp.ExitCode = &ec
		}
		out.tasksByID[k] = &cp
	}
	if len(s.taskOrder) > 0 {
		out.taskOrder = make([]string, len(s.taskOrder))
		copy(out.taskOrder, s.taskOrder)
	}
	if len(s.pendingRunCalls) > 0 {
		out.pendingRunCalls = make([]pendingRunCall, len(s.pendingRunCalls))
		copy(out.pendingRunCalls, s.pendingRunCalls)
	}
	if len(s.pendingSubCalls) > 0 {
		out.pendingSubCalls = make([]pendingSubagentCall, len(s.pendingSubCalls))
		copy(out.pendingSubCalls, s.pendingSubCalls)
	}
	return out
}

func applyAgyTelemetryStep(state *telemetryParseState, prov, rawConvID string, st rawTelemetryStep) {
	ensureSubRef := func(subID string) *parentSubagentRef {
		if ref, ok := state.meta.subagents[subID]; ok {
			return ref
		}
		ref := &parentSubagentRef{ConversationID: subID}
		state.meta.subagents[subID] = ref
		state.meta.subOrder = append(state.meta.subOrder, subID)
		return ref
	}

	state.stats.TotalSteps++
	if st.StepIndex > state.meta.maxStepIndex {
		state.meta.maxStepIndex = st.StepIndex
	}
	if st.CreatedAt != "" {
		if ts, err := time.Parse(time.RFC3339, st.CreatedAt); err == nil {
			if state.meta.firstStepAt.IsZero() || ts.Before(state.meta.firstStepAt) {
				state.meta.firstStepAt = ts
			}
			if ts.After(state.meta.lastStepAt) {
				state.meta.lastStepAt = ts
			}
			if st.Type == "USER_INPUT" || st.StepIndex-state.lastSampleStep >= 15 {
				state.meta.stepTimes = append(state.meta.stepTimes, stepTimePoint{step: st.StepIndex, at: ts})
				state.lastSampleStep = st.StepIndex
			}
		}
	}

	switch {
	case st.Type == "USER_INPUT" && st.Source == "USER_EXPLICIT":
		state.pendingRunCalls = nil
		state.pendingSubCalls = nil
		if strings.Contains(st.Content, "<CONTEXT_SUMMARY>") {
			state.stats.CompactCount++
		} else {
			state.stats.UserTurns++
		}
	case st.Type == "CHECKPOINT":
		state.stats.CompactCount++
	case st.Type == "PLANNER_RESPONSE":
		state.pendingRunCalls = nil
		state.pendingSubCalls = nil
		if st.Model != "" {
			state.stats.Model = st.Model
		}
		if st.InputTokens > 0 || st.CacheReadTokens > 0 {
			state.stats.InputTokens = st.InputTokens
			state.stats.CacheReadTokens = st.CacheReadTokens
			state.stats.OutputTokens = st.OutputTokens
			state.stats.ContextUsed = st.InputTokens + st.CacheReadTokens
		}
		state.stats.ToolCallsCount += len(st.ToolCalls)
		for _, tc := range st.ToolCalls {
			switch tc.Name {
			case "run_command":
				summary := cleanOptionalArgString(tc.Args, "toolSummary")
				cmdLine := cleanOptionalArgString(tc.Args, "CommandLine")
				kind, label := classifyBgTaskKind("run_command", cmdLine, summary)
				isDaemon := false
				if d, ok := tc.Args["IsDaemon"].(bool); ok {
					isDaemon = d
				}
				state.pendingRunCalls = append(state.pendingRunCalls, pendingRunCall{
					summary:  summary,
					kind:     kind,
					label:    label,
					isDaemon: isDaemon,
				})
			case "run_workflow":
				summary := cleanOptionalArgString(tc.Args, "Description")
				if summary == "" {
					summary = "工作流任务"
				}
				state.pendingRunCalls = append(state.pendingRunCalls, pendingRunCall{
					summary: summary,
					kind:    "workflow",
					label:   "workflow",
				})
			case "schedule":
				summary := cleanOptionalArgString(tc.Args, "Prompt")
				if summary == "" {
					summary = "定时任务"
				}
				isDaemon := false
				if d, ok := tc.Args["IsDaemon"].(bool); ok {
					isDaemon = d
				}
				state.pendingRunCalls = append(state.pendingRunCalls, pendingRunCall{
					summary:         summary,
					isDaemon:        isDaemon,
					isTimer:         true,
					durationSeconds: cleanArgInt(tc.Args["DurationSeconds"]),
					cronExpression:  truncateRunes(cleanOptionalArgString(tc.Args, "CronExpression"), 64),
					timerCondition:  truncateRunes(cleanOptionalArgString(tc.Args, "TimerCondition"), 64),
				})
			case "manage_task":
				action := strings.ToLower(cleanArgString(tc.Args["Action"]))
				if action == "kill" {
					rawTID := cleanArgString(tc.Args["TaskId"])
					if idx := strings.LastIndex(rawTID, "/"); idx >= 0 {
						rawTID = rawTID[idx+1:]
					}
					if t, ok := state.tasksByID[rawTID]; ok && t.Status == "running" {
						t.Status = "done"
						if st.CreatedAt != "" {
							t.UpdatedAt = st.CreatedAt
						}
					}
				}
			case "invoke_subagent":
				state.pendingSubCalls = append(state.pendingSubCalls, pendingSubagentCall{
					role:      cleanArgString(tc.Args["Role"]),
					agentType: cleanArgString(tc.Args["TypeName"]),
					prompt:    cleanArgString(tc.Args["Prompt"]),
					createdAt: st.CreatedAt,
				})
			case "manage_subagents":
				action := strings.ToLower(cleanArgString(tc.Args["Action"]))
				if action == "kill_all" {
					for _, ref := range state.meta.subagents {
						ref.Killed = true
					}
				} else if action == "kill" {
					for _, id := range parseKillSubagentIDs(tc.Args["ConversationIds"]) {
						if ref, ok := state.meta.subagents[id]; ok {
							ref.Killed = true
						}
					}
				}
			}
		}
	case st.Type == "GENERIC" && st.Source == "MODEL":
		if m := bgTaskStartRe.FindStringSubmatch(st.Content); len(m) >= 2 {
			tid := m[1]
			if existing, exists := state.tasksByID[tid]; exists && existing.Status != "running" {
				return
			}
			fallbackSum := ""
			kind := ""
			label := ""
			isDaemon := false
			isTimer := false
			durationSec := 0
			cronExpr := ""
			timerCond := ""
			lowContent := strings.ToLower(st.Content)
			contentLooksTimer := strings.Contains(lowContent, "timer (") ||
				strings.Contains(lowContent, "timer:") ||
				strings.Contains(lowContent, "cron (") ||
				strings.Contains(lowContent, "cron:") ||
				strings.Contains(lowContent, "scheduled timer") ||
				strings.Contains(lowContent, "schedule tool") ||
				strings.Contains(lowContent, "one-shot timer")
			if len(state.pendingRunCalls) > 0 {
				matchIdx := -1
				rawDesc := extractTaskDescription(st.Content, "", "")
				if rawDesc != "" {
					lowDesc := strings.ToLower(rawDesc)
					for idx, cand := range state.pendingRunCalls {
						if cand.summary == "" {
							continue
						}
						lowSum := strings.ToLower(cand.summary)
						if lowDesc == lowSum || strings.Contains(lowDesc, lowSum) || strings.Contains(lowSum, lowDesc) {
							matchIdx = idx
							break
						}
					}
				}
				if matchIdx < 0 && contentLooksTimer {
					for idx, cand := range state.pendingRunCalls {
						if cand.isTimer {
							matchIdx = idx
							break
						}
					}
				}
				if matchIdx < 0 {
					matchIdx = 0
				}
				picked := state.pendingRunCalls[matchIdx]
				fallbackSum = picked.summary
				kind = picked.kind
				label = picked.label
				isDaemon = picked.isDaemon
				isTimer = picked.isTimer
				durationSec = picked.durationSeconds
				cronExpr = picked.cronExpression
				timerCond = picked.timerCondition
				state.pendingRunCalls = append(state.pendingRunCalls[:matchIdx], state.pendingRunCalls[matchIdx+1:]...)
			}
			if !isTimer && contentLooksTimer {
				isTimer = true
			}
			if isTimer {
				kind = ""
				label = ""
				if cronExpr == "" {
					cronExpr = parseTimerDescCron(st.Content)
				}
				if cronExpr == "" && durationSec == 0 {
					durationSec = parseTimerDescDurationSeconds(st.Content)
				}
			}
			fireAt := ""
			if isTimer && cronExpr == "" && durationSec > 0 {
				fireAt = computeTimerFireAt(st.CreatedAt, durationSec)
			}
			desc := extractTaskDescription(st.Content, fallbackSum, tid)
			if !isTimer && kind == "" {
				kind, label = classifyBgTaskKind("run_command", "", desc)
			}
			defaultLogPath := filepath.Join(agyBrainDirForProvider(prov), rawConvID, ".system_generated", "tasks", tid+".log")
			logPath := defaultLogPath
			if lm := bgTaskLogRe.FindStringSubmatch(st.Content); len(lm) >= 2 {
				logPath = resolveSafeTaskLogPath(lm[1], defaultLogPath)
			}
			if _, exists := state.tasksByID[tid]; !exists {
				state.taskOrder = append(state.taskOrder, tid)
			}
			state.tasksByID[tid] = &AgyBgTask{
				TaskID:          tid,
				Kind:            kind,
				Label:           label,
				Description:     desc,
				Status:          "running",
				IsDaemon:        isDaemon,
				IsTimer:         isTimer,
				DurationSeconds: durationSec,
				CronExpression:  cronExpr,
				TimerCondition:  timerCond,
				FireAt:          fireAt,
				LogPath:         logPath,
				StartedAt:       st.CreatedAt,
				UpdatedAt:       st.CreatedAt,
			}
		} else if sm := subagentCreatedRe.FindStringSubmatch(st.Content); len(sm) >= 2 {
			subID := sm[1]
			ref := ensureSubRef(subID)
			ref.Killed = false
			if len(state.pendingSubCalls) > 0 {
				call := state.pendingSubCalls[0]
				state.pendingSubCalls = state.pendingSubCalls[1:]
				if call.role != "" {
					ref.Role = call.role
				}
				if call.agentType != "" {
					ref.AgentType = call.agentType
				}
				if call.prompt != "" {
					ref.Prompt = call.prompt
				}
				if ref.CreatedAt == "" {
					ref.CreatedAt = call.createdAt
				}
			}
			if st.CreatedAt != "" {
				ref.UpdatedAt = st.CreatedAt
			}
		} else if mm := manageSubagentsArrRe.FindStringSubmatch(st.Content); len(mm) >= 2 {
			var activeList []struct {
				Role           string `json:"role"`
				Type           string `json:"type"`
				ConversationID string `json:"conversationId"`
			}
			if json.Unmarshal([]byte(mm[1]), &activeList) == nil {
				for _, item := range activeList {
					if !isValidConvID(item.ConversationID) {
						continue
					}
					ref := ensureSubRef(item.ConversationID)
					if ref.Role == "" && item.Role != "" {
						ref.Role = item.Role
					}
					if ref.AgentType == "" && item.Type != "" {
						ref.AgentType = item.Type
					}
				}
			}
		}
	case st.Type == "SYSTEM_MESSAGE":
		msgSender := ""
		if sm := msgAnySenderRe.FindStringSubmatch(st.Content); len(sm) >= 2 {
			msgSender = strings.TrimSpace(sm[1])
		}
		if m := bgTaskDoneRe.FindStringSubmatch(st.Content); len(m) >= 2 {
			tid := m[1]
			if msgSender == "" {
				msgSender = rawConvID + "/" + tid
			}
			t, ok := state.tasksByID[tid]
			if !ok {
				t = &AgyBgTask{
					TaskID:  tid,
					LogPath: filepath.Join(agyBrainDirForProvider(prov), rawConvID, ".system_generated", "tasks", tid+".log"),
				}
				state.tasksByID[tid] = t
				state.taskOrder = append(state.taskOrder, tid)
			}
			if dm := bgTaskDurRe.FindStringSubmatch(st.Content); len(dm) >= 2 {
				t.Duration = strings.TrimSpace(dm[1])
			}
			status := "done"
			if em := bgTaskExitRe.FindStringSubmatch(st.Content); len(em) >= 2 {
				if code, err := strconv.Atoi(em[1]); err == nil {
					t.ExitCode = &code
					if code != 0 {
						status = "failed"
					}
				}
			}
			t.Status = status
			t.UpdatedAt = st.CreatedAt
		} else if sm := bgTaskSenderRe.FindStringSubmatch(st.Content); len(sm) >= 2 {
			if t, ok := state.tasksByID[sm[1]]; ok && t.Status == "running" && t.CronExpression == "" {
				t.Status = "done"
				t.UpdatedAt = st.CreatedAt
			}
		} else if ssm := subagentSenderRe.FindStringSubmatch(st.Content); len(ssm) >= 2 {
			subID := ssm[1]
			if subID != rawConvID {
				ref := ensureSubRef(subID)
				if body := extractInterAgentMessage(st.Content); body != "" {
					ref.LastReply = truncateRunes(strings.ReplaceAll(body, "\n", " "), 96)
				}
				if st.CreatedAt != "" {
					ref.UpdatedAt = st.CreatedAt
				}
			}
		}
		// A one-shot timer with TimerCondition ("any" or matching sender) is silently
		// cancelled by the runtime when a matching message arrives, without emitting a
		// separate finished event for the timer task itself.
		if msgSender != "" {
			for _, t := range state.tasksByID {
				if t == nil || t.Status != "running" || !t.IsTimer || t.CronExpression != "" {
					continue
				}
				if strings.HasSuffix(msgSender, "/"+t.TaskID) {
					continue
				}
				if timerConditionMatchedBySender(t.TimerCondition, msgSender) {
					t.Status = "done"
					if st.CreatedAt != "" {
						t.UpdatedAt = st.CreatedAt
					}
				}
			}
		}
	}
}

func scanAgyTelemetryFromReader(r *bufio.Reader, state *telemetryParseState, prov, rawConvID string, allowEOFWithoutLF bool) {
	for {
		line, rawBytes, hasNewline, tooLong, err := readBoundedLine(r, maxAgyTranscriptLineBytes)
		if err != nil && !errors.Is(err, io.EOF) {
			return
		}
		if rawBytes == 0 && errors.Is(err, io.EOF) {
			return
		}
		if hasNewline {
			state.byteOffset += rawBytes
			if !tooLong {
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 {
					var st rawTelemetryStep
					if json.Unmarshal(trimmed, &st) == nil {
						applyAgyTelemetryStep(state, prov, rawConvID, st)
					}
				}
			}
			continue
		}
		// Trailing bytes without '\n' at EOF: NEVER advance committed byteOffset.
		if allowEOFWithoutLF && !tooLong {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var st rawTelemetryStep
				if json.Unmarshal(trimmed, &st) == nil {
					applyAgyTelemetryStep(state, prov, rawConvID, st)
				}
			}
		}
		return
	}
}

func finalizeTelemetrySnapshot(state *telemetryParseState) (AgyContextStats, []AgyBgTask, agyTranscriptMeta) {
	stats := state.stats
	stats.ContextLimit = estimateModelContextLimit(stats.Model)
	if stats.ContextLimit > 0 && stats.ContextUsed > 0 {
		stats.ContextPercent = float64(stats.ContextUsed) * 100.0 / float64(stats.ContextLimit)
		stats.CacheHitPercent = float64(stats.CacheReadTokens) * 100.0 / float64(stats.ContextUsed)
	}

	// Build task list: ALL active tasks first, then newest finished (up to maxMonitorHistoryLimit).
	var running, finished []AgyBgTask
	for i := len(state.taskOrder) - 1; i >= 0; i-- {
		t := state.tasksByID[state.taskOrder[i]]
		if t == nil {
			continue
		}
		cp := *t
		if t.ExitCode != nil {
			ec := *t.ExitCode
			cp.ExitCode = &ec
		}
		if isBgTaskActiveStatus(cp.Status) {
			running = append(running, cp)
		} else {
			finished = append(finished, cp)
		}
	}
	if len(finished) > maxMonitorHistoryLimit {
		finished = finished[:maxMonitorHistoryLimit]
	}
	out := append(running, finished...)
	if out == nil {
		out = []AgyBgTask{}
	}
	return stats, out, cloneTranscriptMeta(state.meta)
}

func parseAgyTelemetryIncremental(
	convID, path string,
	prev *telemetryParseState,
) (AgyContextStats, []AgyBgTask, agyTranscriptMeta, *telemetryParseState, int64, int64, time.Time) {
	prov, rawConvID := splitConvID(convID)
	f, err := os.Open(path)
	if err != nil {
		empty := newTelemetryParseState()
		stats, tasks, meta := finalizeTelemetrySnapshot(empty)
		return stats, tasks, meta, nil, 0, 0, time.Time{}
	}
	defer f.Close()

	curFP, fpErr := readHeaderFingerprint(f)
	preFi, stErr := f.Stat()
	if fpErr != nil || stErr != nil {
		empty := newTelemetryParseState()
		stats, tasks, meta := finalizeTelemetrySnapshot(empty)
		return stats, tasks, meta, nil, 0, 0, time.Time{}
	}

	canResume := prev != nil &&
		prev.byteOffset > 0 &&
		preFi.Size() >= prev.byteOffset &&
		headerFingerprintMatches(prev.headerFingerprint, curFP) &&
		tailFingerprintMatchesAt(f, prev.byteOffset, prev.tailFingerprint)

	var state *telemetryParseState
	incremental := false
	if canResume {
		incremental = true
		state = cloneTelemetryParseState(prev)
		if preFi.Size() > prev.byteOffset {
			if _, err := f.Seek(prev.byteOffset, io.SeekStart); err == nil {
				reader := bufio.NewReaderSize(f, 64*1024)
				scanAgyTelemetryFromReader(reader, state, prov, rawConvID, false)
			}
		}
	} else {
		state = newTelemetryParseState()
		if _, err := f.Seek(0, io.SeekStart); err == nil {
			reader := bufio.NewReaderSize(f, 64*1024)
			scanAgyTelemetryFromReader(reader, state, prov, rawConvID, false)
		}
	}
	if state.byteOffset > 0 {
		state.headerFingerprint, _ = readHeaderFingerprintUpTo(f, state.byteOffset)
		state.tailFingerprint, _ = readTailFingerprintAt(f, state.byteOffset)
	} else {
		state.headerFingerprint = fileHeaderFingerprint{}
		state.tailFingerprint = fileTailFingerprint{}
	}

	if onAgyTelemetryParsedForTest != nil {
		onAgyTelemetryParsedForTest(convID, incremental)
	}

	postFi, serr := f.Stat()
	if serr != nil {
		postFi = preFi
	}
	storedSize := state.byteOffset
	storedModNano := preFi.ModTime().UnixNano()
	if postFi.Size() == state.byteOffset {
		storedModNano = postFi.ModTime().UnixNano()
	}

	stats, tasks, meta := finalizeTelemetrySnapshot(state)
	return stats, tasks, meta, state, storedSize, storedModNano, postFi.ModTime()
}

func parseFullAgyTelemetry(convID, path string) (AgyContextStats, []AgyBgTask, agyTranscriptMeta) {
	prov, rawConvID := splitConvID(convID)
	state := newTelemetryParseState()
	f, err := os.Open(path)
	if err != nil {
		return state.stats, nil, state.meta
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 64*1024)
	scanAgyTelemetryFromReader(reader, state, prov, rawConvID, true)
	return finalizeTelemetrySnapshot(state)
}

// resolveParentConversationID inspects a subagent's leading SYSTEM_MESSAGE to recover its parent conversation UUID.
func resolveParentConversationID(convID string) string {
	prov, rawID := splitConvID(convID)
	if !isAgyFamilyProvider(prov) || rawID == "" {
		return ""
	}
	tp := agyTranscriptPathForProvider(prov, rawID)
	f, err := os.Open(tp)
	if err != nil {
		return ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var st rawTelemetryStep
		if json.Unmarshal(line, &st) != nil {
			return ""
		}
		if st.Type != "SYSTEM_MESSAGE" {
			return ""
		}
		if m := subagentSenderRe.FindStringSubmatch(st.Content); len(m) >= 2 && m[1] != rawID {
			return formatConvID(prov, m[1])
		}
		return ""
	}
	return ""
}

// parseMonitorHistoryLimit parses optional query parameters subagent_history_limit / task_history_limit:
// - "" -> defaultMonitorHistoryLimit (5)
// - "0" | "-1" | "all" -> 0 (return all history, bounded by maxMonitorHistoryLimit)
// - "1".."200" -> explicit limit (>200 clamped to 200)
// - invalid / other negative -> safely fallback to defaultMonitorHistoryLimit (5)
func parseMonitorHistoryLimit(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return defaultMonitorHistoryLimit
	}
	if strings.EqualFold(s, "all") || s == "0" || s == "-1" {
		return 0
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return defaultMonitorHistoryLimit
	}
	if n > maxMonitorHistoryLimit {
		return maxMonitorHistoryLimit
	}
	return n
}

func isSessionActiveStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "waiting", "needs_review", "pending":
		return true
	default:
		return false
	}
}

func isBgTaskActiveStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "waiting", "needs_review", "pending":
		return true
	default:
		return false
	}
}

// peekSideThreadHeader reads ONLY the first non-empty JSONL line of a side-thread transcript
// (with RAM caching) to classify kind/parentConvID/firstStep without full-scanning multi-MB history files.
func (ts *telemetryStore) peekSideThreadHeader(convID string, fi os.FileInfo) cachedSideHeader {
	prov, rawID := splitConvID(convID)
	size := fi.Size()
	modNano := fi.ModTime().UnixNano()
	cacheKey := formatConvID(prov, rawID)

	ts.mu.RLock()
	if c, ok := ts.sideByConv[cacheKey]; ok && c.size == size && c.modNano == modNano {
		ts.mu.RUnlock()
		return cachedSideHeader{
			size:           c.size,
			modNano:        c.modNano,
			kind:           c.kind,
			parentConvID:   c.parentConvID,
			firstStepIndex: c.firstStepIndex,
			firstStepAt:    c.firstStepAt,
			title:          c.title,
			updatedAt:      c.updatedAt,
		}
	}
	if h, ok := ts.sideHeaderByConv[cacheKey]; ok && h.size == size && h.modNano == modNano {
		ts.mu.RUnlock()
		return h
	}
	ts.mu.RUnlock()

	hdr := cachedSideHeader{
		size:      size,
		modNano:   modNano,
		kind:      "main",
		updatedAt: fi.ModTime().UTC().Format(time.RFC3339),
	}

	tp := agyTranscriptPathForProvider(prov, rawID)
	f, err := os.Open(tp)
	if err != nil {
		return hdr
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	firstParsed := false
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var st rawTelemetryStep
		if err := json.Unmarshal(line, &st); err != nil {
			continue
		}
		firstParsed = true
		hdr.firstStepIndex = st.StepIndex
		if st.CreatedAt != "" {
			if t, err := time.Parse(time.RFC3339, st.CreatedAt); err == nil {
				hdr.firstStepAt = t
			}
		}
		switch {
		case st.Type == "SYSTEM_MESSAGE":
			hdr.kind = "subagent"
			if m := subagentSenderRe.FindStringSubmatch(st.Content); len(m) >= 2 && m[1] != rawID {
				hdr.parentConvID = m[1]
			}
			if body := extractInterAgentMessage(st.Content); body != "" {
				hdr.title = firstMeaningfulLine(body, 40)
			}
		case st.Type == "USER_INPUT" && st.Source == "USER_EXPLICIT" && st.StepIndex > 0:
			hdr.kind = "btw"
			if text, _ := cleanUserInputContent(st.Content); text != "" {
				hdr.title = firstMeaningfulLine(text, 44)
			}
		default:
			hdr.kind = "main"
		}
		break
	}
	// P2-3: Never poison the header or full cache with "main" on scanner errors (e.g., bufio.ErrTooLong)
	// or empty/unparseable transient files.
	if !firstParsed || scanner.Err() != nil {
		return hdr
	}

	ts.mu.Lock()
	if ts.sideHeaderByConv == nil {
		ts.sideHeaderByConv = make(map[string]cachedSideHeader)
	}
	if len(ts.sideHeaderByConv) > 512 {
		ts.sideHeaderByConv = make(map[string]cachedSideHeader)
	}
	ts.sideHeaderByConv[cacheKey] = hdr
	if hdr.kind == "main" {
		if ts.sideByConv == nil {
			ts.sideByConv = make(map[string]cachedSideThreadMeta)
		}
		if len(ts.sideByConv) > 512 {
			ts.sideByConv = make(map[string]cachedSideThreadMeta)
		}
		ts.sideByConv[cacheKey] = cachedSideThreadMeta{
			size:      size,
			modNano:   modNano,
			kind:      "main",
			runState:  "idle",
			updatedAt: hdr.updatedAt,
		}
	}
	ts.mu.Unlock()
	return hdr
}

func (ts *telemetryStore) inspectSideThreadMeta(convID string, fi os.FileInfo) cachedSideThreadMeta {
	prov, rawID := splitConvID(convID)
	size := fi.Size()
	modNano := fi.ModTime().UnixNano()
	cacheKey := formatConvID(prov, rawID)

	ts.mu.RLock()
	if c, ok := ts.sideByConv[cacheKey]; ok && c.size == size && c.modNano == modNano {
		ts.mu.RUnlock()
		if c.runState == "running" && time.Since(fi.ModTime()) > sideThreadRunningCutoff {
			c.runState = "idle"
		}
		return c
	}
	ts.mu.RUnlock()

	if hookPtr := onSideThreadFullParseForTest.Load(); hookPtr != nil && *hookPtr != nil {
		(*hookPtr)(cacheKey)
	}

	meta := cachedSideThreadMeta{
		size:      size,
		modNano:   modNano,
		kind:      "main",
		runState:  "idle",
		updatedAt: fi.ModTime().UTC().Format(time.RFC3339),
	}

	tp := agyTranscriptPathForProvider(prov, rawID)
	f, err := os.Open(tp)
	if err != nil {
		return meta
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)

	firstSeen := false
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var st rawTelemetryStep
		if err := json.Unmarshal(line, &st); err != nil {
			continue
		}
		meta.stepCount++

		if !firstSeen {
			firstSeen = true
			meta.firstStepIndex = st.StepIndex
			if st.CreatedAt != "" {
				if t, err := time.Parse(time.RFC3339, st.CreatedAt); err == nil {
					meta.firstStepAt = t
				}
			}
			switch {
			case st.Type == "SYSTEM_MESSAGE":
				meta.kind = "subagent"
				if m := subagentSenderRe.FindStringSubmatch(st.Content); len(m) >= 2 && m[1] != rawID {
					meta.parentConvID = m[1]
				}
				if body := extractInterAgentMessage(st.Content); body != "" {
					meta.title = firstMeaningfulLine(body, 40)
				}
			case st.Type == "USER_INPUT" && st.Source == "USER_EXPLICIT" && st.StepIndex > 0:
				meta.kind = "btw"
				if text, _ := cleanUserInputContent(st.Content); text != "" {
					meta.title = firstMeaningfulLine(text, 44)
				}
			default:
				// Normal main conversation: stop scanning immediately to keep directory scans ultra-fast.
				meta.kind = "main"
				goto saveCache
			}
		}

		switch {
		case st.Type == "USER_INPUT" && st.Source == "USER_EXPLICIT":
			meta.runState = "running"
		case st.Type == "SYSTEM_MESSAGE":
			meta.runState = "running"
		case st.Type == "PLANNER_RESPONSE":
			if st.Model != "" {
				meta.model = st.Model
			}
			if len(st.ToolCalls) > 0 {
				meta.runState = "running"
				lastTool := st.ToolCalls[len(st.ToolCalls)-1].Name
				if lastTool != "" && (meta.preview == "" || strings.HasPrefix(meta.preview, "正在执行: ")) {
					meta.preview = "正在执行: " + lastTool
				}
			} else if strings.TrimSpace(st.Content) != "" {
				meta.preview = truncateRunes(strings.ReplaceAll(strings.TrimSpace(st.Content), "\n", " "), 96)
				if strings.EqualFold(st.Status, "RUNNING") {
					meta.runState = "running"
				} else {
					meta.runState = "idle"
				}
			} else if strings.EqualFold(st.Status, "RUNNING") {
				meta.runState = "running"
			}
		case st.Type == "GENERIC" && st.Source == "MODEL":
			meta.runState = "running"
		}
	}

	if meta.runState == "running" && time.Since(fi.ModTime()) > sideThreadRunningCutoff {
		meta.runState = "idle"
	}

saveCache:
	ts.mu.Lock()
	if len(ts.sideByConv) > 512 {
		ts.sideByConv = make(map[string]cachedSideThreadMeta)
	}
	ts.sideByConv[cacheKey] = meta
	ts.mu.Unlock()
	return meta
}

func firstMeaningfulLine(raw string, maxRunes int) string {
	for _, ln := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		t = strings.TrimLeft(t, "#-*•> ")
		t = strings.TrimSpace(t)
		if t != "" {
			return truncateRunes(t, maxRunes)
		}
	}
	return truncateRunes(strings.ReplaceAll(strings.TrimSpace(raw), "\n", " "), maxRunes)
}

func matchesBtwToParent(btw cachedSideThreadMeta, parent agyTranscriptMeta) bool {
	if btw.kind != "btw" || btw.firstStepIndex <= 0 || btw.firstStepAt.IsZero() {
		return false
	}
	if parent.firstStepAt.IsZero() || parent.lastStepAt.IsZero() {
		return false
	}
	if btw.firstStepIndex > parent.maxStepIndex+30 {
		return false
	}
	if btw.firstStepAt.Before(parent.firstStepAt.Add(-2*time.Minute)) ||
		btw.firstStepAt.After(parent.lastStepAt.Add(5*time.Minute)) {
		return false
	}
	if len(parent.stepTimes) == 0 {
		return true
	}
	// Find closest recorded parent step timestamp near btw.firstStepIndex.
	bestDiff := int(1 << 30)
	var refAt time.Time
	for _, pt := range parent.stepTimes {
		diff := pt.step - btw.firstStepIndex
		if diff < 0 {
			diff = -diff
		}
		if diff < bestDiff {
			bestDiff = diff
			refAt = pt.at
		}
	}
	if !refAt.IsZero() && bestDiff <= 40 {
		delta := btw.firstStepAt.Sub(refAt)
		if delta < 0 {
			delta = -delta
		}
		return delta <= 20*time.Minute
	}
	return true
}

type sessionFamilyPageResult struct {
	Entries        []AgySessionEntry
	SubagentCount  int
	BtwCount       int
	HistoryTotal   int
	HistoryShown   int
	HistoryHasMore bool
	HistoryLimit   int
}

func matchesBtwHeaderToParent(kind string, firstStepIndex int, firstStepAt time.Time, parent agyTranscriptMeta) bool {
	return matchesBtwToParent(cachedSideThreadMeta{
		kind:           kind,
		firstStepIndex: firstStepIndex,
		firstStepAt:    firstStepAt,
	}, parent)
}

func (ts *telemetryStore) discoverSessionFamily(
	mgr *agyManager,
	rootCID string,
	boundPID uint32,
	getCachedTitle func(uint32) string,
) (entries []AgySessionEntry, subCount int, btwCount int) {
	page := ts.discoverSessionFamilyPaginated(mgr, rootCID, boundPID, getCachedTitle, 0)
	return page.Entries, page.SubagentCount, page.BtwCount
}

// discoverSessionFamilyPaginated discovers the session family (main + active side threads + paginated
// historical subagents/btw) while performing TRUE server-side I/O skipping:
//   - All active/running side threads are ALWAYS parsed and returned in full.
//   - Terminal historical side threads (>3min old or killed) are ranked by lightweight ModTime/metadata FIRST;
//     ONLY the top `historyLimit` (default 5; 0 = all up to 200) historical items undergo full transcript.jsonl
//     parsing via inspectSideThreadMeta, skipping heavy disk reads for all truncated historical entries.
func (ts *telemetryStore) discoverSessionFamilyPaginated(
	mgr *agyManager,
	rootCID string,
	boundPID uint32,
	getCachedTitle func(uint32) string,
	historyLimit int,
) sessionFamilyPageResult {
	res := sessionFamilyPageResult{
		Entries:      []AgySessionEntry{},
		HistoryLimit: historyLimit,
	}
	if !isValidConvID(rootCID) {
		return res
	}
	prov, rawRootID := splitConvID(rootCID)
	rootStats, _, rootMeta := ts.getFullForConversation(rootCID)

	// Build main session entry (always first, never counted in history pagination).
	mainTitle := mgr.getCustomTitle(rootCID)
	mainPreview := ""
	mainStatus := "idle"
	mainUpdated := ""
	if parsed, err := mgr.getParsedTranscript(rootCID); err == nil {
		if mainTitle == "" {
			mainTitle = parsed.title
		}
		_, mainPreview = deriveTitleAndPreview(rootCID, parsed.items)
		mainStatus = parsed.runState
	}
	if mainTitle == "" {
		mainTitle = "主会话"
	}
	if boundPID != 0 {
		liveTitle := mgr.liveTitle(boundPID, getCachedTitle)
		if isRunningTitle(liveTitle) {
			mainStatus = "running"
		} else if isIdleTitle(liveTitle) && mainStatus == "idle" {
			mainStatus = "idle"
		}
	}
	if _, tp := resolveSessionPath(rootCID); tp != "" {
		if fi, err := os.Stat(tp); err == nil {
			mainUpdated = fi.ModTime().UTC().Format(time.RFC3339)
		}
	}
	mainEntry := AgySessionEntry{
		ConversationID: rootCID,
		Kind:           "main",
		Title:          mainTitle,
		Status:         mainStatus,
		Preview:        mainPreview,
		Model:          rootStats.Model,
		StepCount:      rootStats.TotalSteps,
		UpdatedAt:      mainUpdated,
	}

	if !isAgyFamilyProvider(prov) || rawRootID == "" {
		res.Entries = []AgySessionEntry{mainEntry}
		return res
	}

	type sideCand struct {
		rawID      string
		fullCID    string
		kind       string // "subagent" | "btw"
		ref        *parentSubagentRef
		fi         os.FileInfo
		hasFile    bool
		hdr        cachedSideHeader
		side       cachedSideThreadMeta
		fullParsed bool
		status     string
		updatedAt  string
		sortNano   int64
	}

	parseTimeNano := func(s string) int64 {
		if s == "" {
			return 0
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UnixNano()
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UnixNano()
		}
		return 0
	}

	buildEntryFromCand := func(c *sideCand) AgySessionEntry {
		if !c.fullParsed && c.hasFile {
			c.side = ts.inspectSideThreadMeta(c.fullCID, c.fi)
			c.fullParsed = true
		}
		if c.kind == "btw" {
			title := c.side.title
			if title == "" {
				title = c.hdr.title
			}
			if title == "" {
				title = "/btw 旁路提问"
			}
			status := c.status
			if status == "" {
				status = "done"
				if c.fullParsed && isSessionActiveStatus(c.side.runState) {
					status = c.side.runState
				}
			}
			updated := c.side.updatedAt
			if updated == "" {
				updated = c.updatedAt
			}
			return AgySessionEntry{
				ConversationID: c.fullCID,
				Kind:           "btw",
				Title:          title,
				Status:         status,
				Preview:        c.side.preview,
				Model:          c.side.model,
				StepCount:      c.side.stepCount,
				UpdatedAt:      updated,
			}
		}

		// Subagent entry
		var role, agentType, refPrompt, refLastReply, refUpdated string
		if c.ref != nil {
			role = c.ref.Role
			agentType = c.ref.AgentType
			refPrompt = c.ref.Prompt
			refLastReply = c.ref.LastReply
			refUpdated = c.ref.UpdatedAt
		}
		title := role
		if title == "" {
			title = c.side.title
		}
		if title == "" {
			title = c.hdr.title
		}
		if title == "" && refPrompt != "" {
			title = firstMeaningfulLine(refPrompt, 40)
		}
		if title == "" {
			title = "子 Agent " + c.rawID[:minInt(8, len(c.rawID))]
		}
		status := c.status
		if status == "" {
			status = "done"
			switch {
			case c.ref != nil && c.ref.Killed:
				status = "killed"
			case c.fullParsed && isSessionActiveStatus(c.side.runState):
				status = c.side.runState
			}
		}
		preview := c.side.preview
		if preview == "" {
			preview = refLastReply
		}
		if preview == "" && refPrompt != "" {
			preview = firstMeaningfulLine(refPrompt, 80)
		}
		updated := c.side.updatedAt
		if updated == "" {
			updated = c.updatedAt
		}
		if updated == "" {
			updated = refUpdated
		}
		return AgySessionEntry{
			ConversationID: c.fullCID,
			Kind:           "subagent",
			Title:          title,
			Role:           role,
			AgentType:      agentType,
			Status:         status,
			Preview:        preview,
			Model:          c.side.model,
			StepCount:      c.side.stepCount,
			UpdatedAt:      updated,
		}
	}

	now := time.Now()
	seenIDs := make(map[string]bool)
	var activeCands []*sideCand
	var historyCands []*sideCand

	// 1. Inspect subagents referenced in parent transcript:
	//    ONLY recently modified (<= 3min) non-killed subagents need upfront full parse to check if running;
	//    older/killed ones defer full transcript parsing until after history pagination!
	for _, subID := range rootMeta.subOrder {
		ref := rootMeta.subagents[subID]
		if ref == nil || subID == rawRootID || seenIDs[subID] {
			continue
		}
		seenIDs[subID] = true
		fullCID := formatConvID(prov, subID)
		c := &sideCand{
			rawID:   subID,
			fullCID: fullCID,
			kind:    "subagent",
			ref:     ref,
		}
		if fi, err := os.Stat(agyTranscriptPathForProvider(prov, subID)); err == nil && !fi.IsDir() {
			c.fi = fi
			c.hasFile = true
			c.updatedAt = fi.ModTime().UTC().Format(time.RFC3339)
			c.sortNano = fi.ModTime().UnixNano()
		} else {
			c.updatedAt = ref.UpdatedAt
			c.sortNano = parseTimeNano(ref.UpdatedAt)
		}

		res.SubagentCount++
		if ref.Killed {
			c.status = "killed"
			historyCands = append(historyCands, c)
			continue
		}
		if c.hasFile && now.Sub(c.fi.ModTime()) <= sideThreadRunningCutoff {
			c.side = ts.inspectSideThreadMeta(fullCID, c.fi)
			c.fullParsed = true
			if isSessionActiveStatus(c.side.runState) {
				c.status = c.side.runState
				activeCands = append(activeCands, c)
				continue
			}
		}
		c.status = "done"
		historyCands = append(historyCands, c)
	}

	// 2. Scan recent brain directories using lightweight 1-line header peek (NEVER full-scan unrelated or truncated dirs).
	brainRoot := agyBrainDirForProvider(prov)
	type dirCand struct {
		id string
		fi os.FileInfo
	}
	var dirCands []dirCand
	if dirEntries, err := os.ReadDir(brainRoot); err == nil {
		for _, de := range dirEntries {
			if !de.IsDir() {
				continue
			}
			id := de.Name()
			if id == rawRootID || seenIDs[id] || !validConvIDRe.MatchString(id) {
				continue
			}
			fi, err := os.Stat(agyTranscriptPathForProvider(prov, id))
			if err != nil || fi.IsDir() {
				continue
			}
			dirCands = append(dirCands, dirCand{id: id, fi: fi})
		}
	}
	sort.Slice(dirCands, func(i, j int) bool {
		return dirCands[i].fi.ModTime().After(dirCands[j].fi.ModTime())
	})
	if len(dirCands) > 100 {
		dirCands = dirCands[:100]
	}

	for _, dc := range dirCands {
		if seenIDs[dc.id] {
			continue
		}
		fullCID := formatConvID(prov, dc.id)
		hdr := ts.peekSideThreadHeader(fullCID, dc.fi)
		var kind string
		switch hdr.kind {
		case "subagent":
			if hdr.parentConvID != rawRootID {
				continue
			}
			kind = "subagent"
			res.SubagentCount++
		case "btw":
			if !matchesBtwHeaderToParent(hdr.kind, hdr.firstStepIndex, hdr.firstStepAt, rootMeta) {
				continue
			}
			kind = "btw"
			res.BtwCount++
		default:
			continue
		}
		seenIDs[dc.id] = true
		c := &sideCand{
			rawID:     dc.id,
			fullCID:   fullCID,
			kind:      kind,
			fi:        dc.fi,
			hasFile:   true,
			hdr:       hdr,
			updatedAt: dc.fi.ModTime().UTC().Format(time.RFC3339),
			sortNano:  dc.fi.ModTime().UnixNano(),
		}
		if now.Sub(dc.fi.ModTime()) <= sideThreadRunningCutoff {
			c.side = ts.inspectSideThreadMeta(fullCID, dc.fi)
			c.fullParsed = true
			if isSessionActiveStatus(c.side.runState) {
				c.status = c.side.runState
				activeCands = append(activeCands, c)
				continue
			}
		}
		c.status = "done"
		historyCands = append(historyCands, c)
	}

	sort.SliceStable(activeCands, func(i, j int) bool {
		if activeCands[i].sortNano != activeCands[j].sortNano {
			return activeCands[i].sortNano > activeCands[j].sortNano
		}
		return activeCands[i].updatedAt > activeCands[j].updatedAt
	})
	sort.SliceStable(historyCands, func(i, j int) bool {
		if historyCands[i].sortNano != historyCands[j].sortNano {
			return historyCands[i].sortNano > historyCands[j].sortNano
		}
		return historyCands[i].updatedAt > historyCands[j].updatedAt
	})

	res.HistoryTotal = len(historyCands)
	maxLoadable := res.HistoryTotal
	if maxLoadable > maxMonitorHistoryLimit {
		maxLoadable = maxMonitorHistoryLimit
	}
	effectiveCap := maxLoadable
	if historyLimit > 0 && historyLimit < effectiveCap {
		effectiveCap = historyLimit
	}
	selectedHistory := historyCands[:effectiveCap]
	res.HistoryShown = len(selectedHistory)
	// P1-2: Once all loadable items (up to maxMonitorHistoryLimit) are shown, or when caller asked
	// for "all"/0/-1 (historyLimit==0), report has_more=false so UI never loops on "load more".
	res.HistoryHasMore = historyLimit > 0 && res.HistoryShown < maxLoadable

	out := make([]AgySessionEntry, 0, 1+len(activeCands)+len(selectedHistory))
	out = append(out, mainEntry)
	for _, c := range activeCands {
		out = append(out, buildEntryFromCand(c))
	}
	// Heavy transcript.jsonl parsing happens ONLY for the selected top-N historical entries!
	for _, c := range selectedHistory {
		out = append(out, buildEntryFromCand(c))
	}
	res.Entries = out
	return res
}

// resolveSideThreadTitle looks up a concise title for an active subagent/btw thread that fell
// outside the current paginated history window (P2-4). Uses rootMeta + lightweight 1-line header peek.
func (ts *telemetryStore) resolveSideThreadTitle(rootCID, activeCID string) string {
	if ts == nil || !isValidConvID(activeCID) {
		return ""
	}
	prov, rawActiveID := splitConvID(activeCID)
	if !isAgyFamilyProvider(prov) || rawActiveID == "" {
		return ""
	}
	if isValidConvID(rootCID) {
		_, _, rootMeta := ts.getFullForConversation(rootCID)
		if ref := rootMeta.subagents[rawActiveID]; ref != nil {
			if strings.TrimSpace(ref.Role) != "" {
				return strings.TrimSpace(ref.Role)
			}
			if strings.TrimSpace(ref.Prompt) != "" {
				return firstMeaningfulLine(ref.Prompt, 40)
			}
		}
	}
	if fi, err := os.Stat(agyTranscriptPathForProvider(prov, rawActiveID)); err == nil && !fi.IsDir() {
		hdr := ts.peekSideThreadHeader(activeCID, fi)
		if strings.TrimSpace(hdr.title) != "" {
			return strings.TrimSpace(hdr.title)
		}
		if hdr.kind == "btw" {
			return "/btw 旁路提问"
		}
	}
	return "子 Agent " + rawActiveID[:minInt(8, len(rawActiveID))]
}

const staleBgTaskCutoff = 10 * time.Minute
const oneShotTimerExpiryGrace = 15 * time.Second

func refreshTaskLogStats(tasks []AgyBgTask, transcriptMod time.Time) {
	now := time.Now()
	for i := range tasks {
		// Skip os.Stat I/O for already-finished historical tasks during fast telemetry polling;
		// finished task log sizes are populated lazily ONLY for the paginated shown slice.
		if !isBgTaskActiveStatus(tasks[i].Status) {
			tasks[i].Stage = ""
			continue
		}
		var startedAt time.Time
		var lastTouch time.Time
		if tasks[i].StartedAt != "" {
			if ts, err := time.Parse(time.RFC3339Nano, tasks[i].StartedAt); err == nil {
				startedAt = ts
				lastTouch = ts
			} else if ts, err := time.Parse(time.RFC3339, tasks[i].StartedAt); err == nil {
				startedAt = ts
				lastTouch = ts
			}
		}
		var logModNano int64
		if tasks[i].LogPath != "" {
			if fi, err := os.Stat(tasks[i].LogPath); err == nil {
				tasks[i].LogBytes = fi.Size()
				logModNano = fi.ModTime().UnixNano()
				tasks[i].UpdatedAt = fi.ModTime().UTC().Format(time.RFC3339)
				if fi.ModTime().After(lastTouch) {
					lastTouch = fi.ModTime()
				}
			}
		}
		if lastTouch.IsZero() && !transcriptMod.IsZero() {
			lastTouch = transcriptMod
		}
		// One-shot timers with a known duration cannot remain running past fireAt + grace
		// (e.g. when silently auto-cancelled or missed notification).
		if tasks[i].Status == "running" && tasks[i].IsTimer && tasks[i].CronExpression == "" && tasks[i].DurationSeconds > 0 {
			var fireAt time.Time
			if tasks[i].FireAt != "" {
				if ft, err := time.Parse(time.RFC3339Nano, tasks[i].FireAt); err == nil {
					fireAt = ft
				} else if ft, err := time.Parse(time.RFC3339, tasks[i].FireAt); err == nil {
					fireAt = ft
				}
			}
			if fireAt.IsZero() && !startedAt.IsZero() {
				fireAt = startedAt.Add(time.Duration(tasks[i].DurationSeconds) * time.Second)
				tasks[i].FireAt = fireAt.UTC().Format(time.RFC3339)
			}
			if !fireAt.IsZero() && now.After(fireAt.Add(oneShotTimerExpiryGrace)) {
				tasks[i].Status = "done"
			}
		}
		// Prevent historical stale/killed tasks (including missing timestamps) from staying stuck in "running".
		if tasks[i].Status == "running" && !tasks[i].IsDaemon && !lastTouch.IsZero() {
			cutoff := staleBgTaskCutoff
			if tasks[i].IsTimer {
				cutoff = staleTimerTaskCutoff
			}
			if now.Sub(lastTouch) > cutoff {
				tasks[i].Status = "done"
			}
		}
		// Infer live tool kind fallback and concise sanitized stage for active background tasks.
		if tasks[i].Status == "running" && !tasks[i].IsTimer {
			newKind, stage := resolveCachedTaskLogStage(tasks[i].LogPath, tasks[i].LogBytes, logModNano, tasks[i].Kind)
			if newKind != "" {
				tasks[i].Kind = newKind
				tasks[i].Label = labelForBgTaskKind(newKind)
			}
			tasks[i].Stage = stage
		} else {
			tasks[i].Stage = ""
		}
	}
	// Keep genuinely active tasks at top after stale-status cleanup.
	sort.SliceStable(tasks, func(i, j int) bool {
		ri := isBgTaskActiveStatus(tasks[i].Status)
		rj := isBgTaskActiveStatus(tasks[j].Status)
		return ri && !rj
	})
}

type monitorTasksPageResult struct {
	Tasks          []AgyBgTask
	HistoryTotal   int
	HistoryShown   int
	HistoryHasMore bool
	HistoryLimit   int
}

func taskRecencyTimeNano(t AgyBgTask) int64 {
	for _, s := range []string{t.UpdatedAt, t.StartedAt} {
		if s == "" {
			continue
		}
		if parsed, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return parsed.UnixNano()
		}
		if parsed, err := time.Parse(time.RFC3339, s); err == nil {
			return parsed.UnixNano()
		}
	}
	return 0
}

// paginateMonitorTasks keeps 100% of active/running tasks, sorts terminal historical tasks by latest
// timestamp descending, slices history to `historyLimit` (default 5; 0 = all up to 200), and ONLY
// performs cached lazy log-file os.Stat enrichment on the selected shown historical tasks.
func (ts *telemetryStore) paginateMonitorTasks(tasks []AgyBgTask, historyLimit int) monitorTasksPageResult {
	res := monitorTasksPageResult{
		Tasks:        []AgyBgTask{},
		HistoryLimit: historyLimit,
	}
	if len(tasks) == 0 {
		return res
	}
	var active []AgyBgTask
	var history []AgyBgTask
	for _, t := range tasks {
		if isBgTaskActiveStatus(t.Status) {
			active = append(active, t)
		} else {
			history = append(history, t)
		}
	}
	sort.SliceStable(history, func(i, j int) bool {
		ti := taskRecencyTimeNano(history[i])
		tj := taskRecencyTimeNano(history[j])
		if ti != tj {
			return ti > tj
		}
		return false
	})

	res.HistoryTotal = len(history)
	maxLoadable := res.HistoryTotal
	if maxLoadable > maxMonitorHistoryLimit {
		maxLoadable = maxMonitorHistoryLimit
	}
	effectiveCap := maxLoadable
	if historyLimit > 0 && historyLimit < effectiveCap {
		effectiveCap = historyLimit
	}
	selectedHistory := make([]AgyBgTask, effectiveCap)
	copy(selectedHistory, history[:effectiveCap])

	// Lazy log stat ONLY for the shown historical tasks, backed by a bounded RAM cache (P2-2)
	// so repeated polling after expanding 50..200 historical tasks does not repeatedly stat disk.
	for i := range selectedHistory {
		if selectedHistory[i].LogPath != "" && selectedHistory[i].LogBytes == 0 {
			logKey := strings.ToLower(filepath.Clean(selectedHistory[i].LogPath))
			if ts != nil {
				ts.mu.RLock()
				cached, ok := ts.finishedTaskLogByPath[logKey]
				ts.mu.RUnlock()
				if ok {
					selectedHistory[i].LogBytes = cached.logBytes
					if selectedHistory[i].UpdatedAt == "" && cached.updatedAt != "" {
						selectedHistory[i].UpdatedAt = cached.updatedAt
					}
					continue
				}
			}
			if hookPtr := onFinishedTaskLogStatForTest.Load(); hookPtr != nil && *hookPtr != nil {
				(*hookPtr)(selectedHistory[i].TaskID)
			}
			if fi, err := os.Stat(selectedHistory[i].LogPath); err == nil {
				logBytes := fi.Size()
				modStr := fi.ModTime().UTC().Format(time.RFC3339)
				selectedHistory[i].LogBytes = logBytes
				if selectedHistory[i].UpdatedAt == "" {
					selectedHistory[i].UpdatedAt = modStr
				}
				if ts != nil {
					ts.mu.Lock()
					if ts.finishedTaskLogByPath == nil {
						ts.finishedTaskLogByPath = make(map[string]cachedFinishedTaskLogStat)
					}
					if len(ts.finishedTaskLogByPath) > 512 {
						ts.finishedTaskLogByPath = make(map[string]cachedFinishedTaskLogStat)
					}
					ts.finishedTaskLogByPath[logKey] = cachedFinishedTaskLogStat{
						logBytes:  logBytes,
						updatedAt: modStr,
					}
					ts.mu.Unlock()
				}
			}
		}
	}

	res.HistoryShown = len(selectedHistory)
	res.HistoryHasMore = historyLimit > 0 && res.HistoryShown < maxLoadable
	out := make([]AgyBgTask, 0, len(active)+len(selectedHistory))
	out = append(out, active...)
	out = append(out, selectedHistory...)
	res.Tasks = out
	return res
}

func extractActiveTimers(tasks []AgyBgTask) []AgyTimerSummary {
	var out []AgyTimerSummary
	for _, t := range tasks {
		if t.Status != "running" || !t.IsTimer {
			continue
		}
		out = append(out, AgyTimerSummary{
			TaskID:          t.TaskID,
			Description:     t.Description,
			DurationSeconds: t.DurationSeconds,
			CronExpression:  t.CronExpression,
			TimerCondition:  t.TimerCondition,
			IsDaemon:        t.IsDaemon,
			StartedAt:       t.StartedAt,
			FireAt:          t.FireAt,
		})
	}
	if len(out) == 0 {
		return nil
	}
	sort.SliceStable(out, func(i, j int) bool {
		fi, fj := out[i].FireAt, out[j].FireAt
		if fi != "" && fj != "" && fi != fj {
			return fi < fj
		}
		if fi != "" && fj == "" {
			return true
		}
		if fi == "" && fj != "" {
			return false
		}
		return out[i].StartedAt > out[j].StartedAt
	})
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

func activeTimersSig(timers []AgyTimerSummary) string {
	if len(timers) == 0 {
		return ""
	}
	var b strings.Builder
	for i, t := range timers {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(t.TaskID)
		b.WriteByte('@')
		b.WriteString(t.FireAt)
		if t.CronExpression != "" {
			b.WriteByte('#')
			b.WriteString(t.CronExpression)
		}
	}
	return b.String()
}

func extractActiveTasks(tasks []AgyBgTask) []AgyTaskSummary {
	var out []AgyTaskSummary
	for _, t := range tasks {
		if t.Status != "running" || t.IsTimer || t.IsDaemon {
			continue
		}
		out = append(out, AgyTaskSummary{
			TaskID:      t.TaskID,
			Kind:        t.Kind,
			Label:       t.Label,
			Description: sanitizeTaskDescription(t.Description, false),
			Stage:       t.Stage,
			IsDaemon:    t.IsDaemon,
			StartedAt:   t.StartedAt,
			LogBytes:    t.LogBytes,
		})
	}
	if len(out) == 0 {
		return nil
	}
	sort.SliceStable(out, func(i, j int) bool {
		bi := out[i].Label != ""
		bj := out[j].Label != ""
		if bi != bj {
			return bi
		}
		return out[i].StartedAt > out[j].StartedAt
	})
	if len(out) > 6 {
		out = out[:6]
	}
	return out
}

func activeTasksSig(tasks []AgyTaskSummary) string {
	if len(tasks) == 0 {
		return ""
	}
	var b strings.Builder
	for i, t := range tasks {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(t.TaskID)
		b.WriteByte('|')
		b.WriteString(t.Kind)
		// Only include discrete build/workflow stage transitions in WS signature so
		// noisy generic shell stdout does not trigger 500ms WS pushes.
		if t.Kind != "" && t.Kind != "shell" {
			b.WriteByte('|')
			b.WriteString(t.Stage)
		}
	}
	return b.String()
}

func countRunningTasks(tasks []AgyBgTask) int {
	n := 0
	for _, t := range tasks {
		if t.Status == "running" && !t.IsDaemon && !t.IsTimer {
			n++
		}
	}
	return n
}

func countWaitingTimers(tasks []AgyBgTask) int {
	n := 0
	for _, t := range tasks {
		if t.Status == "running" && !t.IsDaemon && t.IsTimer {
			n++
		}
	}
	return n
}

func (ts *telemetryStore) countRunningSubagentsFromMeta(prov, rawRootID string, rootMeta agyTranscriptMeta) int {
	if rawRootID == "" || len(rootMeta.subOrder) == 0 {
		return 0
	}
	running := 0
	for _, subID := range rootMeta.subOrder {
		ref := rootMeta.subagents[subID]
		if ref == nil || ref.Killed || subID == rawRootID {
			continue
		}
		fi, err := os.Stat(agyTranscriptPathForProvider(prov, subID))
		if err != nil || fi.IsDir() {
			continue
		}
		if time.Since(fi.ModTime()) > sideThreadRunningCutoff {
			continue
		}
		side := ts.inspectSideThreadMeta(formatConvID(prov, subID), fi)
		if side.runState == "running" {
			running++
		}
	}
	return running
}

// getActivitySummary fetches telemetry, background tasks, and running task/subagent counts in a single pass.
func (ts *telemetryStore) getActivitySummary(convID string) (AgyContextStats, []AgyBgTask, int, int) {
	ctxStats, bgTasks, runningTasks, runningSubagents, _ := ts.getActivitySummaryWithTimers(convID)
	return ctxStats, bgTasks, runningTasks, runningSubagents
}

// getActivitySummaryWithTimers fetches telemetry, background tasks, active running task/subagent counts,
// and active waiting timer counts in a single pass.
func (ts *telemetryStore) getActivitySummaryWithTimers(convID string) (AgyContextStats, []AgyBgTask, int, int, int) {
	ctxStats, bgTasks, rootMeta := ts.getFullForConversation(convID)
	runningTasks := countRunningTasks(bgTasks)
	waitingTimers := countWaitingTimers(bgTasks)
	prov, rawRootID := splitConvID(convID)
	runningSubagents := 0
	if isAgyFamilyProvider(prov) {
		runningSubagents = ts.countRunningSubagentsFromMeta(prov, rawRootID, rootMeta)
	}
	return ctxStats, bgTasks, runningTasks, runningSubagents, waitingTimers
}

// getActivityCounts returns active non-daemon background task & subagent counts with zero work for non-agy providers.
func (ts *telemetryStore) getActivityCounts(convID string) (int, int) {
	rt, rs, _ := ts.getActivityCountsWithTimers(convID)
	return rt, rs
}

// getCachedContextPercentReadOnly reads the cached context window percentage purely from RAM
// without parsing disk files or blocking on singleflight.
func (ts *telemetryStore) getCachedContextPercentReadOnly(convID string) (int, bool) {
	if ts == nil || !isValidConvID(convID) {
		return 0, false
	}
	ts.mu.RLock()
	ent, ok := ts.byConv[convID]
	ts.mu.RUnlock()
	if !ok || ent.ctx.ContextLimit <= 0 {
		return 0, false
	}
	pct := int(math.Round(ent.ctx.ContextPercent))
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return pct, true
}

// voiceSubagentSnapshot is a lightweight summary of one direct subagent from rootMeta.subOrder.
type voiceSubagentSnapshot struct {
	ConversationID string `json:"conversation_id"`
	ShortCode      string `json:"short_code"`
	Role           string `json:"role,omitempty"`
	Status         string `json:"status"` // "running" | "done" | "killed"
	Preview        string `json:"preview,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

// getDirectSubagentsFromMeta reads ONLY rootMeta.subOrder (never scans brain directories),
// returning up to maxCount subagents prioritized by running first then recency.
func (ts *telemetryStore) getDirectSubagentsFromMeta(convID string, maxCount int) ([]voiceSubagentSnapshot, int) {
	if ts == nil || !isValidConvID(convID) {
		return nil, 0
	}
	prov, rawRootID := splitConvID(convID)
	if !isAgyFamilyProvider(prov) || rawRootID == "" {
		return nil, 0
	}
	if maxCount <= 0 {
		maxCount = 6
	}
	_, _, rootMeta := ts.getFullForConversation(convID)
	if len(rootMeta.subOrder) == 0 {
		return []voiceSubagentSnapshot{}, 0
	}
	all := make([]voiceSubagentSnapshot, 0, len(rootMeta.subOrder))
	runningCount := 0
	for _, subID := range rootMeta.subOrder {
		ref := rootMeta.subagents[subID]
		if ref == nil || subID == rawRootID {
			continue
		}
		var side cachedSideThreadMeta
		hasFile := false
		if fi, err := os.Stat(agyTranscriptPathForProvider(prov, subID)); err == nil && !fi.IsDir() {
			side = ts.inspectSideThreadMeta(formatConvID(prov, subID), fi)
			hasFile = true
		}
		status := "done"
		switch {
		case ref.Killed:
			status = "killed"
		case hasFile && side.runState == stateRunning:
			status = stateRunning
			runningCount++
		}
		role := strings.TrimSpace(ref.Role)
		if role == "" {
			role = strings.TrimSpace(side.title)
		}
		if role == "" && ref.Prompt != "" {
			role = firstMeaningfulLine(ref.Prompt, 40)
		}
		preview := strings.TrimSpace(side.preview)
		if preview == "" {
			preview = strings.TrimSpace(ref.LastReply)
		}
		updated := side.updatedAt
		if updated == "" {
			updated = ref.UpdatedAt
		}
		fullCID := formatConvID(prov, subID)
		all = append(all, voiceSubagentSnapshot{
			ConversationID: fullCID,
			ShortCode:      voiceShortCode(fullCID, 0),
			Role:           role,
			Status:         status,
			Preview:        preview,
			UpdatedAt:      updated,
		})
	}
	// Prioritize running subagents first, then most recent order (reverse subOrder).
	sort.SliceStable(all, func(i, j int) bool {
		ri := all[i].Status == stateRunning
		rj := all[j].Status == stateRunning
		if ri != rj {
			return ri
		}
		return all[i].UpdatedAt > all[j].UpdatedAt
	})
	if len(all) > maxCount {
		all = all[:maxCount]
	}
	return all, runningCount
}

// getActivityCountsWithTimers returns active non-daemon/non-timer running tasks, running subagents,
// and active waiting schedule timers with zero work for non-agy providers.
func (ts *telemetryStore) getActivityCountsWithTimers(convID string) (int, int, int) {
	rt, rs, wt, _ := ts.getActivityCountsAndActiveTimers(convID)
	return rt, rs, wt
}

// getActivityCountsAndActiveTimers returns active counts plus path-free active timer summaries.
func (ts *telemetryStore) getActivityCountsAndActiveTimers(convID string) (int, int, int, []AgyTimerSummary) {
	rt, rs, wt, timers, _ := ts.getActivityCountsAndActiveItems(convID)
	return rt, rs, wt, timers
}

// getActivityCountsAndActiveItems returns active counts plus path-free active timer and task summaries.
func (ts *telemetryStore) getActivityCountsAndActiveItems(convID string) (int, int, int, []AgyTimerSummary, []AgyTaskSummary) {
	if ts == nil || !isValidConvID(convID) {
		return 0, 0, 0, nil, nil
	}
	prov, rawRootID := splitConvID(convID)
	if !isAgyFamilyProvider(prov) || rawRootID == "" {
		return 0, 0, 0, nil, nil
	}
	_, bgTasks, rootMeta := ts.getFullForConversation(convID)
	return countRunningTasks(bgTasks), ts.countRunningSubagentsFromMeta(prov, rawRootID, rootMeta), countWaitingTimers(bgTasks), extractActiveTimers(bgTasks), extractActiveTasks(bgTasks)
}

func promoteRunStateForActivity(runState string, runningTasks, runningSubagents int) string {
	if runState == "idle" && (runningTasks > 0 || runningSubagents > 0) {
		return "running"
	}
	return runState
}

func detectLocalBuildProcs() []LocalBuildProc {
	procs := snapshotProcesses()
	out := make([]LocalBuildProc, 0)
	for _, p := range procs {
		kind := ""
		switch stripExeSuffix(p.Name) {
		case "msbuild", "cl", "link", "cmake", "ninja":
			kind = "MSBuild / C++"
		case "clang", "clang++", "gcc", "g++", "cc", "c++", "make", "xcodebuild", "swiftc":
			kind = "C/C++ / Xcode 编译"
		case "go":
			kind = "Go 编译"
		case "cargo", "rustc":
			kind = "Rust / Cargo"
		case "dart", "flutter":
			kind = "Flutter / Dart"
		case "gradle":
			kind = "Gradle 构建"
		case "javac", "aapt2":
			kind = "Android / Java 编译"
		case "java":
			kind = "JVM / Gradle"
		}
		if kind != "" {
			out = append(out, LocalBuildProc{
				PID:  p.PID,
				Name: p.Name,
				Kind: kind,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].PID < out[j].PID
	})
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

type buildToolTarget struct {
	name string
	path string
}

func discoverExternalBuildTargets() []buildToolTarget {
	var targets []buildToolTarget
	seenPaths := make(map[string]bool)
	add := func(name, p string) {
		if p == "" {
			return
		}
		abs, err := filepath.Abs(p)
		if err == nil {
			p = abs
		}
		key := strings.ToLower(p)
		if seenPaths[key] {
			return
		}
		seenPaths[key] = true
		targets = append(targets, buildToolTarget{name: name, path: p})
	}

	if scriptPath := strings.TrimSpace(os.Getenv("IFLYTERM_BUILD_STATUS_SCRIPT")); scriptPath != "" {
		if fi, err := os.Stat(scriptPath); err == nil && !fi.IsDir() {
			add("custom", scriptPath)
		}
	}
	for _, tool := range []struct {
		name  string
		names []string
	}{
		{name: "rbuild", names: []string{"rbuild.ps1", "rbuild"}},
		{name: "winbuild", names: []string{"winbuild.exe", "winbuild"}},
	} {
		for _, cand := range tool.names {
			if p, err := exec.LookPath(cand); err == nil && p != "" {
				add(tool.name, p)
				break
			}
		}
	}
	return targets
}

func classifyExternalBuildStatus(out string, err error, ctxErr error) string {
	if ctxErr == context.DeadlineExceeded {
		return "timeout"
	}
	if err != nil {
		return "offline"
	}
	lower := strings.ToLower(out)
	hasOnline := strings.Contains(out, "在线") || strings.Contains(out, "空闲") || strings.Contains(out, "忙碌") ||
		strings.Contains(lower, "online") || strings.Contains(lower, "idle") || strings.Contains(lower, "busy")
	hasOffline := strings.Contains(out, "离线") || strings.Contains(out, "不可达") || strings.Contains(lower, "offline")
	if hasOffline && !hasOnline {
		return "offline"
	}
	return "ok"
}

var (
	discoverExternalBuildTargetsFn = discoverExternalBuildTargets
	runExternalBuildCmdFn          = runExternalBuildCmd
)

const (
	extBuildCacheFreshTTL = 20 * time.Second
	extBuildCacheSWRTTL   = 2 * time.Minute
)

func (ts *telemetryStore) queryExternalBuilds(ctx context.Context, perTargetTimeout time.Duration) ([]ExternalBuildStatus, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if perTargetTimeout <= 0 {
		perTargetTimeout = 10 * time.Second
	}
	targets := discoverExternalBuildTargetsFn()
	if len(targets) == 0 {
		return []ExternalBuildStatus{}, ""
	}
	results := make([]ExternalBuildStatus, len(targets))
	var wg sync.WaitGroup
	for i, tgt := range targets {
		wg.Add(1)
		go func(idx int, t buildToolTarget) {
			defer wg.Done()
			runCtx, cancel := context.WithTimeout(ctx, perTargetTimeout)
			defer cancel()
			raw, err := runExternalBuildCmdFn(runCtx, t.path, "status")
			out := strings.TrimSpace(string(raw))
			status := classifyExternalBuildStatus(out, err, runCtx.Err())
			if status == "timeout" && out == "" {
				out = fmt.Sprintf("查询超时 (%s)", perTargetTimeout.Round(100*time.Millisecond))
			} else if err != nil && out == "" {
				out = fmt.Sprintf("查询失败: %v", err)
			}
			results[idx] = ExternalBuildStatus{
				Name:   t.name,
				Status: status,
				Output: truncateRunes(out, 1600),
			}
		}(i, tgt)
	}
	wg.Wait()

	var combined []string
	for _, r := range results {
		if r.Output != "" {
			combined = append(combined, fmt.Sprintf("[%s]\n%s", r.Name, r.Output))
		}
	}
	legacy := truncateRunes(strings.Join(combined, "\n\n"), 2000)
	return results, legacy
}

func (ts *telemetryStore) refreshExternalBuildStatusesAsync() {
	defer func() {
		_ = recover()
		ts.mu.Lock()
		ts.extBuildsRefreshing = false
		ts.mu.Unlock()
	}()
	ts.extBuildMu.Lock()
	defer ts.extBuildMu.Unlock()
	ts.mu.RLock()
	fresh := ts.extBuildsReady && time.Since(ts.rbuildAt) < extBuildCacheFreshTTL
	ts.mu.RUnlock()
	if fresh {
		return
	}
	results, legacy := ts.queryExternalBuilds(context.Background(), 10*time.Second)
	hasTimeout := false
	for _, r := range results {
		if r.Status == "timeout" {
			hasTimeout = true
			break
		}
	}
	if !hasTimeout {
		ts.mu.Lock()
		ts.extBuildsCache = results
		ts.rbuildCache = legacy
		ts.rbuildAt = time.Now()
		ts.extBuildsReady = true
		ts.mu.Unlock()
	}
}

// getExternalBuildStatusesSWR implements Stale-While-Revalidate for voice tool queries:
// - Cache hit within 2min: returns immediately in 0ms (triggers async background refresh if >=20s old).
// - Cold start / expired: queries concurrently bounded by min(ctx, coldTimeout) (default 2.5s).
// - Never caches timeout results so a transient 2.5s cold timeout never poisons the shared cache.
func (ts *telemetryStore) getExternalBuildStatusesSWR(ctx context.Context, coldTimeout time.Duration) ([]ExternalBuildStatus, bool) {
	if ts == nil {
		return []ExternalBuildStatus{}, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if coldTimeout <= 0 {
		coldTimeout = 2500 * time.Millisecond
	}

	ts.mu.Lock()
	if ts.extBuildsReady && time.Since(ts.rbuildAt) < extBuildCacheSWRTTL {
		listCopy := make([]ExternalBuildStatus, len(ts.extBuildsCache))
		copy(listCopy, ts.extBuildsCache)
		needRefresh := time.Since(ts.rbuildAt) >= extBuildCacheFreshTTL && !ts.extBuildsRefreshing
		if needRefresh {
			ts.extBuildsRefreshing = true
		}
		ts.mu.Unlock()
		if needRefresh {
			go ts.refreshExternalBuildStatusesAsync()
		}
		return listCopy, true
	}
	ts.mu.Unlock()

	results, legacy := ts.queryExternalBuilds(ctx, coldTimeout)
	hasTimeout := false
	for _, r := range results {
		if r.Status == "timeout" {
			hasTimeout = true
			break
		}
	}
	if ctx.Err() == nil && !hasTimeout {
		ts.mu.Lock()
		ts.extBuildsCache = results
		ts.rbuildCache = legacy
		ts.rbuildAt = time.Now()
		ts.extBuildsReady = true
		ts.mu.Unlock()
	}
	listCopy := make([]ExternalBuildStatus, len(results))
	copy(listCopy, results)
	return listCopy, false
}

func (ts *telemetryStore) getExternalBuildStatuses() ([]ExternalBuildStatus, string) {
	ts.mu.RLock()
	if ts.extBuildsReady && time.Since(ts.rbuildAt) < extBuildCacheFreshTTL {
		listCopy := make([]ExternalBuildStatus, len(ts.extBuildsCache))
		copy(listCopy, ts.extBuildsCache)
		legacy := ts.rbuildCache
		ts.mu.RUnlock()
		return listCopy, legacy
	}
	ts.mu.RUnlock()

	ts.extBuildMu.Lock()
	defer ts.extBuildMu.Unlock()

	ts.mu.RLock()
	if ts.extBuildsReady && time.Since(ts.rbuildAt) < extBuildCacheFreshTTL {
		listCopy := make([]ExternalBuildStatus, len(ts.extBuildsCache))
		copy(listCopy, ts.extBuildsCache)
		legacy := ts.rbuildCache
		ts.mu.RUnlock()
		return listCopy, legacy
	}
	ts.mu.RUnlock()

	results, legacy := ts.queryExternalBuilds(context.Background(), 10*time.Second)

	ts.mu.Lock()
	ts.extBuildsCache = results
	ts.rbuildCache = legacy
	ts.rbuildAt = time.Now()
	ts.extBuildsReady = true
	ts.mu.Unlock()

	listCopy := make([]ExternalBuildStatus, len(results))
	copy(listCopy, results)
	return listCopy, legacy
}

func (ts *telemetryStore) getRbuildStatus() string {
	_, legacy := ts.getExternalBuildStatuses()
	return legacy
}
