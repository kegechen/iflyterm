package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"time"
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
	TaskID      string `json:"task_id"`
	Description string `json:"description"`
	Status      string `json:"status"` // "running" | "done" | "failed"
	IsDaemon    bool   `json:"is_daemon,omitempty"`
	IsTimer     bool   `json:"is_timer,omitempty"`
	ExitCode    *int   `json:"exit_code,omitempty"`
	Duration    string `json:"duration,omitempty"`
	LogPath     string `json:"log_path,omitempty"`
	LogBytes    int64  `json:"log_bytes,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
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

type cachedTelemetry struct {
	size    int64
	modNano int64
	ctx     AgyContextStats
	tasks   []AgyBgTask
	meta    agyTranscriptMeta
}

type telemetryStore struct {
	mu             sync.RWMutex
	byConv         map[string]cachedTelemetry
	sideByConv     map[string]cachedSideThreadMeta
	extBuildMu     sync.Mutex
	extBuildsCache []ExternalBuildStatus
	extBuildsReady bool
	rbuildCache    string
	rbuildAt       time.Time
}

func newTelemetryStore() *telemetryStore {
	return &telemetryStore{
		byConv:     make(map[string]cachedTelemetry),
		sideByConv: make(map[string]cachedSideThreadMeta),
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
	bgTaskDurRe          = regexp.MustCompile(`(?m)^Duration:\s*([^\r\n]+)`)
	bgTaskExitRe         = regexp.MustCompile(`Command exited with code\s+(-?\d+)`)
	subagentCreatedRe    = regexp.MustCompile(`Created the following subagent:\s*\{[\s\S]*?"conversationId"\s*:\s*"([0-9a-fA-F-]{36})"`)
	subagentSenderRe     = regexp.MustCompile(`sender=([0-9a-fA-F-]{36})(?:\s|$)`)
	manageSubagentsArrRe = regexp.MustCompile(`You have \d+ active subagent\(s\):\s*(\[[^\r\n]+\])`)
)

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

func extractTaskDescription(content, fallbackSummary, tid string) string {
	if fallbackSummary != "" {
		return truncateRunes(fallbackSummary, 90)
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
			return truncateRunes(line, 110)
		}
	}
	if dm := bgTaskDescRe.FindStringSubmatch(content); len(dm) >= 2 {
		return truncateRunes(strings.TrimSpace(dm[1]), 110)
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
		tasksCopy := make([]AgyBgTask, len(c.tasks))
		copy(tasksCopy, c.tasks)
		ctxCopy := c.ctx
		metaCopy := cloneTranscriptMeta(c.meta)
		ts.mu.RUnlock()
		refreshTaskLogStats(tasksCopy, fi.ModTime())
		return ctxCopy, tasksCopy, metaCopy
	}
	ts.mu.RUnlock()

	var ctxStats AgyContextStats
	var tasks []AgyBgTask
	var meta agyTranscriptMeta
	if isAgyFamilyProvider(prov) {
		ctxStats, tasks, meta = parseFullAgyTelemetry(convID, tp)
	} else {
		ctxStats, tasks = parseTelemetryByConvID(convID)
	}
	refreshTaskLogStats(tasks, fi.ModTime())

	ts.mu.Lock()
	if len(ts.byConv) > 128 {
		ts.byConv = make(map[string]cachedTelemetry)
	}
	ts.byConv[convID] = cachedTelemetry{
		size:    size,
		modNano: modNano,
		ctx:     ctxStats,
		tasks:   tasks,
		meta:    meta,
	}
	ts.mu.Unlock()

	tasksCopy := make([]AgyBgTask, len(tasks))
	copy(tasksCopy, tasks)
	return ctxStats, tasksCopy, cloneTranscriptMeta(meta)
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

func parseFullAgyTelemetry(convID, path string) (AgyContextStats, []AgyBgTask, agyTranscriptMeta) {
	prov, rawConvID := splitConvID(convID)
	var stats AgyContextStats
	stats.ContextLimit = 1_000_000
	meta := agyTranscriptMeta{
		subagents: make(map[string]*parentSubagentRef),
	}

	f, err := os.Open(path)
	if err != nil {
		return stats, nil, meta
	}
	defer f.Close()

	tasksByID := make(map[string]*AgyBgTask)
	var taskOrder []string
	type pendingRunCall struct {
		summary  string
		isDaemon bool
		isTimer  bool
	}
	var pendingRunCalls []pendingRunCall
	var pendingSubCalls []pendingSubagentCall

	ensureSubRef := func(subID string) *parentSubagentRef {
		if ref, ok := meta.subagents[subID]; ok {
			return ref
		}
		ref := &parentSubagentRef{ConversationID: subID}
		meta.subagents[subID] = ref
		meta.subOrder = append(meta.subOrder, subID)
		return ref
	}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)

	lastSampleStep := -100
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var st rawTelemetryStep
		if err := json.Unmarshal(line, &st); err != nil {
			continue
		}
		stats.TotalSteps++
		if st.StepIndex > meta.maxStepIndex {
			meta.maxStepIndex = st.StepIndex
		}
		if st.CreatedAt != "" {
			if ts, err := time.Parse(time.RFC3339, st.CreatedAt); err == nil {
				if meta.firstStepAt.IsZero() || ts.Before(meta.firstStepAt) {
					meta.firstStepAt = ts
				}
				if ts.After(meta.lastStepAt) {
					meta.lastStepAt = ts
				}
				if st.Type == "USER_INPUT" || st.StepIndex-lastSampleStep >= 15 {
					meta.stepTimes = append(meta.stepTimes, stepTimePoint{step: st.StepIndex, at: ts})
					lastSampleStep = st.StepIndex
				}
			}
		}

		switch {
		case st.Type == "USER_INPUT" && st.Source == "USER_EXPLICIT":
			pendingRunCalls = nil
			pendingSubCalls = nil
			if strings.Contains(st.Content, "<CONTEXT_SUMMARY>") {
				stats.CompactCount++
			} else {
				stats.UserTurns++
			}
		case st.Type == "CHECKPOINT":
			stats.CompactCount++
		case st.Type == "PLANNER_RESPONSE":
			pendingRunCalls = nil
			pendingSubCalls = nil
			if st.Model != "" {
				stats.Model = st.Model
			}
			if st.InputTokens > 0 || st.CacheReadTokens > 0 {
				stats.InputTokens = st.InputTokens
				stats.CacheReadTokens = st.CacheReadTokens
				stats.OutputTokens = st.OutputTokens
				stats.ContextUsed = st.InputTokens + st.CacheReadTokens
			}
			stats.ToolCallsCount += len(st.ToolCalls)
			for _, tc := range st.ToolCalls {
				switch tc.Name {
				case "run_command":
					summary := ""
					if v, ok := tc.Args["toolSummary"]; ok {
						summary = cleanArgString(v)
					}
					isDaemon := false
					if d, ok := tc.Args["IsDaemon"].(bool); ok {
						isDaemon = d
					}
					pendingRunCalls = append(pendingRunCalls, pendingRunCall{
						summary:  summary,
						isDaemon: isDaemon,
					})
				case "schedule":
					summary := cleanArgString(tc.Args["Prompt"])
					if summary == "" {
						summary = "定时任务"
					}
					isDaemon := false
					if d, ok := tc.Args["IsDaemon"].(bool); ok {
						isDaemon = d
					}
					pendingRunCalls = append(pendingRunCalls, pendingRunCall{
						summary:  summary,
						isDaemon: isDaemon,
						isTimer:  true,
					})
				case "manage_task":
					action := strings.ToLower(cleanArgString(tc.Args["Action"]))
					if action == "kill" {
						rawTID := cleanArgString(tc.Args["TaskId"])
						if idx := strings.LastIndex(rawTID, "/"); idx >= 0 {
							rawTID = rawTID[idx+1:]
						}
						if t, ok := tasksByID[rawTID]; ok && t.Status == "running" {
							t.Status = "done"
							if st.CreatedAt != "" {
								t.UpdatedAt = st.CreatedAt
							}
						}
					}
				case "invoke_subagent":
					pendingSubCalls = append(pendingSubCalls, pendingSubagentCall{
						role:      cleanArgString(tc.Args["Role"]),
						agentType: cleanArgString(tc.Args["TypeName"]),
						prompt:    cleanArgString(tc.Args["Prompt"]),
						createdAt: st.CreatedAt,
					})
				case "manage_subagents":
					action := strings.ToLower(cleanArgString(tc.Args["Action"]))
					if action == "kill_all" {
						for _, ref := range meta.subagents {
							ref.Killed = true
						}
					} else if action == "kill" {
						for _, id := range parseKillSubagentIDs(tc.Args["ConversationIds"]) {
							if ref, ok := meta.subagents[id]; ok {
								ref.Killed = true
							}
						}
					}
				}
			}
		case st.Type == "GENERIC" && st.Source == "MODEL":
			if m := bgTaskStartRe.FindStringSubmatch(st.Content); len(m) >= 2 {
				tid := m[1]
				if existing, exists := tasksByID[tid]; exists && existing.Status != "running" {
					continue
				}
				fallbackSum := ""
				isDaemon := false
				isTimer := false
				lowContent := strings.ToLower(st.Content)
				contentLooksTimer := strings.Contains(lowContent, "timer (") ||
					strings.Contains(lowContent, "cron (") ||
					strings.Contains(lowContent, "scheduled timer") ||
					strings.Contains(lowContent, "schedule tool") ||
					strings.Contains(lowContent, "one-shot timer")
				if len(pendingRunCalls) > 0 {
					matchIdx := -1
					rawDesc := extractTaskDescription(st.Content, "", "")
					if rawDesc != "" {
						lowDesc := strings.ToLower(rawDesc)
						for idx, cand := range pendingRunCalls {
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
						for idx, cand := range pendingRunCalls {
							if cand.isTimer {
								matchIdx = idx
								break
							}
						}
					}
					if matchIdx < 0 {
						matchIdx = 0
					}
					picked := pendingRunCalls[matchIdx]
					fallbackSum = picked.summary
					isDaemon = picked.isDaemon
					isTimer = picked.isTimer
					pendingRunCalls = append(pendingRunCalls[:matchIdx], pendingRunCalls[matchIdx+1:]...)
				}
				if !isTimer && contentLooksTimer {
					isTimer = true
				}
				desc := extractTaskDescription(st.Content, fallbackSum, tid)
				logPath := filepath.Join(agyBrainDirForProvider(prov), rawConvID, ".system_generated", "tasks", tid+".log")
				if lm := bgTaskLogRe.FindStringSubmatch(st.Content); len(lm) >= 2 {
					rawLog := lm[1]
					if runtime.GOOS != "windows" && !strings.HasPrefix(rawLog, "/") {
						rawLog = "/" + rawLog
					}
					logPath = filepath.FromSlash(rawLog)
				}
				if _, exists := tasksByID[tid]; !exists {
					taskOrder = append(taskOrder, tid)
				}
				tasksByID[tid] = &AgyBgTask{
					TaskID:      tid,
					Description: desc,
					Status:      "running",
					IsDaemon:    isDaemon,
					IsTimer:     isTimer,
					LogPath:     logPath,
					StartedAt:   st.CreatedAt,
					UpdatedAt:   st.CreatedAt,
				}
			} else if sm := subagentCreatedRe.FindStringSubmatch(st.Content); len(sm) >= 2 {
				subID := sm[1]
				ref := ensureSubRef(subID)
				ref.Killed = false
				if len(pendingSubCalls) > 0 {
					call := pendingSubCalls[0]
					pendingSubCalls = pendingSubCalls[1:]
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
			if m := bgTaskDoneRe.FindStringSubmatch(st.Content); len(m) >= 2 {
				tid := m[1]
				t, ok := tasksByID[tid]
				if !ok {
					t = &AgyBgTask{
						TaskID:  tid,
						LogPath: filepath.Join(agyBrainDirForProvider(prov), rawConvID, ".system_generated", "tasks", tid+".log"),
					}
					tasksByID[tid] = t
					taskOrder = append(taskOrder, tid)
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
				if t, ok := tasksByID[sm[1]]; ok && t.Status == "running" {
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
		}
	}

	stats.ContextLimit = estimateModelContextLimit(stats.Model)
	if stats.ContextLimit > 0 && stats.ContextUsed > 0 {
		stats.ContextPercent = float64(stats.ContextUsed) * 100.0 / float64(stats.ContextLimit)
		stats.CacheHitPercent = float64(stats.CacheReadTokens) * 100.0 / float64(stats.ContextUsed)
	}

	// Build task list: running first, then newest finished (up to 15).
	var running, finished []AgyBgTask
	for i := len(taskOrder) - 1; i >= 0; i-- {
		t := tasksByID[taskOrder[i]]
		if t == nil {
			continue
		}
		if t.Status == "running" {
			running = append(running, *t)
		} else {
			finished = append(finished, *t)
		}
	}
	out := append(running, finished...)
	if out == nil {
		out = []AgyBgTask{}
	}
	if len(out) > 15 {
		out = out[:15]
	}
	return stats, out, meta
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

func (ts *telemetryStore) inspectSideThreadMeta(convID string, fi os.FileInfo) cachedSideThreadMeta {
	prov, rawID := splitConvID(convID)
	size := fi.Size()
	modNano := fi.ModTime().UnixNano()
	cacheKey := formatConvID(prov, rawID)

	ts.mu.RLock()
	if c, ok := ts.sideByConv[cacheKey]; ok && c.size == size && c.modNano == modNano {
		ts.mu.RUnlock()
		if c.runState == "running" && time.Since(fi.ModTime()) > 3*time.Minute {
			c.runState = "idle"
		}
		return c
	}
	ts.mu.RUnlock()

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

	if meta.runState == "running" && time.Since(fi.ModTime()) > 3*time.Minute {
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
	bestDiff := int(1<<30)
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

func (ts *telemetryStore) discoverSessionFamily(
	mgr *agyManager,
	rootCID string,
	boundPID uint32,
	getCachedTitle func(uint32) string,
) (entries []AgySessionEntry, subCount int, btwCount int) {
	if !isValidConvID(rootCID) {
		return []AgySessionEntry{}, 0, 0
	}
	prov, rawRootID := splitConvID(rootCID)
	rootStats, _, rootMeta := ts.getFullForConversation(rootCID)

	// Build main session entry (always first).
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
		return []AgySessionEntry{mainEntry}, 0, 0
	}

	// Scan recent brain directories to locate direct child subagents & /btw side threads.
	brainRoot := agyBrainDirForProvider(prov)
	type dirCand struct {
		id string
		fi os.FileInfo
	}
	var cands []dirCand
	if dirEntries, err := os.ReadDir(brainRoot); err == nil {
		for _, de := range dirEntries {
			if !de.IsDir() {
				continue
			}
			id := de.Name()
			if id == rawRootID || !validConvIDRe.MatchString(id) {
				continue
			}
			fi, err := os.Stat(agyTranscriptPathForProvider(prov, id))
			if err != nil || fi.IsDir() {
				continue
			}
			cands = append(cands, dirCand{id: id, fi: fi})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		return cands[i].fi.ModTime().After(cands[j].fi.ModTime())
	})
	if len(cands) > 100 {
		cands = cands[:100]
	}

	sideEntriesByID := make(map[string]AgySessionEntry)

	// 1. Add all subagents referenced in the parent transcript first.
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
		title := ref.Role
		if title == "" {
			title = side.title
		}
		if title == "" && ref.Prompt != "" {
			title = firstMeaningfulLine(ref.Prompt, 40)
		}
		if title == "" {
			title = "子 Agent " + subID[:minInt(8, len(subID))]
		}
		status := "done"
		switch {
		case ref.Killed:
			status = "killed"
		case hasFile && side.runState == "running":
			status = "running"
		}
		preview := side.preview
		if preview == "" {
			preview = ref.LastReply
		}
		if preview == "" && ref.Prompt != "" {
			preview = firstMeaningfulLine(ref.Prompt, 80)
		}
		updated := side.updatedAt
		if updated == "" {
			updated = ref.UpdatedAt
		}
		sideEntriesByID[subID] = AgySessionEntry{
			ConversationID: formatConvID(prov, subID),
			Kind:           "subagent",
			Title:          title,
			Role:           ref.Role,
			AgentType:      ref.AgentType,
			Status:         status,
			Preview:        preview,
			Model:          side.model,
			StepCount:      side.stepCount,
			UpdatedAt:      updated,
		}
	}

	// 2. Scan recent brain dirs to discover any additional child subagents (e.g. post-compaction) and /btw forks.
	for _, c := range cands {
		if _, exists := sideEntriesByID[c.id]; exists {
			continue
		}
		side := ts.inspectSideThreadMeta(formatConvID(prov, c.id), c.fi)
		switch side.kind {
		case "subagent":
			if side.parentConvID != rawRootID {
				continue
			}
			title := side.title
			if title == "" {
				title = "子 Agent " + c.id[:minInt(8, len(c.id))]
			}
			status := "done"
			if side.runState == "running" {
				status = "running"
			}
			sideEntriesByID[c.id] = AgySessionEntry{
				ConversationID: formatConvID(prov, c.id),
				Kind:           "subagent",
				Title:          title,
				Status:         status,
				Preview:        side.preview,
				Model:          side.model,
				StepCount:      side.stepCount,
				UpdatedAt:      side.updatedAt,
			}
		case "btw":
			if !matchesBtwToParent(side, rootMeta) {
				continue
			}
			title := side.title
			if title == "" {
				title = "/btw 旁路提问"
			}
			status := "done"
			if side.runState == "running" {
				status = "running"
			}
			sideEntriesByID[c.id] = AgySessionEntry{
				ConversationID: formatConvID(prov, c.id),
				Kind:           "btw",
				Title:          title,
				Status:         status,
				Preview:        side.preview,
				Model:          side.model,
				StepCount:      side.stepCount,
				UpdatedAt:      side.updatedAt,
			}
		}
	}

	sides := make([]AgySessionEntry, 0, len(sideEntriesByID))
	for _, e := range sideEntriesByID {
		if e.Kind == "subagent" {
			subCount++
		} else if e.Kind == "btw" {
			btwCount++
		}
		sides = append(sides, e)
	}
	sort.Slice(sides, func(i, j int) bool {
		ri := sides[i].Status == "running"
		rj := sides[j].Status == "running"
		if ri != rj {
			return ri
		}
		return sides[i].UpdatedAt > sides[j].UpdatedAt
	})
	if len(sides) > 24 {
		sides = sides[:24]
	}

	out := make([]AgySessionEntry, 0, 1+len(sides))
	out = append(out, mainEntry)
	out = append(out, sides...)
	return out, subCount, btwCount
}

const staleBgTaskCutoff = 10 * time.Minute

func refreshTaskLogStats(tasks []AgyBgTask, transcriptMod time.Time) {
	now := time.Now()
	for i := range tasks {
		var lastTouch time.Time
		if tasks[i].StartedAt != "" {
			if ts, err := time.Parse(time.RFC3339, tasks[i].StartedAt); err == nil {
				lastTouch = ts
			}
		}
		if tasks[i].LogPath != "" && (tasks[i].Status == "running" || tasks[i].LogBytes == 0) {
			if fi, err := os.Stat(tasks[i].LogPath); err == nil {
				tasks[i].LogBytes = fi.Size()
				tasks[i].UpdatedAt = fi.ModTime().UTC().Format(time.RFC3339)
				if fi.ModTime().After(lastTouch) {
					lastTouch = fi.ModTime()
				}
			}
		}
		if lastTouch.IsZero() && !transcriptMod.IsZero() {
			lastTouch = transcriptMod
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
	}
	// Keep genuinely running tasks at top after stale-status cleanup.
	sort.SliceStable(tasks, func(i, j int) bool {
		ri := tasks[i].Status == "running"
		rj := tasks[j].Status == "running"
		return ri && !rj
	})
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

// getActivityCountsWithTimers returns active non-daemon/non-timer running tasks, running subagents,
// and active waiting schedule timers with zero work for non-agy providers.
func (ts *telemetryStore) getActivityCountsWithTimers(convID string) (int, int, int) {
	if ts == nil || !isValidConvID(convID) {
		return 0, 0, 0
	}
	prov, rawRootID := splitConvID(convID)
	if !isAgyFamilyProvider(prov) || rawRootID == "" {
		return 0, 0, 0
	}
	_, bgTasks, rootMeta := ts.getFullForConversation(convID)
	return countRunningTasks(bgTasks), ts.countRunningSubagentsFromMeta(prov, rawRootID, rootMeta), countWaitingTimers(bgTasks)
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

func (ts *telemetryStore) getExternalBuildStatuses() ([]ExternalBuildStatus, string) {
	ts.mu.RLock()
	if ts.extBuildsReady && time.Since(ts.rbuildAt) < 20*time.Second {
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
	if ts.extBuildsReady && time.Since(ts.rbuildAt) < 20*time.Second {
		listCopy := make([]ExternalBuildStatus, len(ts.extBuildsCache))
		copy(listCopy, ts.extBuildsCache)
		legacy := ts.rbuildCache
		ts.mu.RUnlock()
		return listCopy, legacy
	}
	ts.mu.RUnlock()

	targets := discoverExternalBuildTargets()
	if len(targets) == 0 {
		ts.mu.Lock()
		ts.extBuildsCache = []ExternalBuildStatus{}
		ts.rbuildCache = ""
		ts.rbuildAt = time.Now()
		ts.extBuildsReady = true
		ts.mu.Unlock()
		return []ExternalBuildStatus{}, ""
	}

	results := make([]ExternalBuildStatus, len(targets))
	var wg sync.WaitGroup
	for i, tgt := range targets {
		wg.Add(1)
		go func(idx int, t buildToolTarget) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			raw, err := runExternalBuildCmd(ctx, t.path, "status")
			out := strings.TrimSpace(string(raw))
			status := classifyExternalBuildStatus(out, err, ctx.Err())
			if status == "timeout" && out == "" {
				out = "查询超时 (10s)"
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
