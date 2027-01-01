package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Unified 5-state session model shared across backend APIs, WebSocket streams,
// server auto-drain queue, diagnostic push notifications, Web UI, and mobile clients.
const (
	stateNeedsReview = "needs_review" // 待确认
	stateError       = "error"        // 出错
	stateRunning     = "running"      // 运行中
	stateWaiting     = "waiting"      // 等待中
	stateIdle        = "idle"         // 空闲

	reasonDirTrust         = "目录信任"
	reasonPermissionReview = "权限审批"
	reasonCredentialAuth   = "凭据验证"
	reasonOAuthAuth        = "OAuth 授权"
	reasonAuthConfirm      = "认证确认"
	reasonQuestionSelect   = "问题选择"
	reasonPlanReview       = "计划审批"
	reasonDecisionPending  = "方案拍板"
	reasonExecError        = "执行出错"
	reasonRequestFailed    = "请求失败"
	reasonRetryExhausted   = "重试耗尽"
	reasonTimerWaiting     = "定时等待"

	richStateStaleCutoff   = 24 * time.Hour
	hookRichStateCutoff    = 24 * time.Hour
	staleTimerTaskCutoff   = 24 * time.Hour
	staleStopHookTolerance = 1 * time.Second
	maxDismissedStateKeys  = 512

	reviewKindAuthPrompt     = "auth_prompt"     // 终端硬阻塞：目录信任/凭据验证/OAuth/认证确认
	reviewKindPermissionHook = "permission_hook" // Hook 权限审批：PermissionRequest / permission_prompt / elicitation_dialog
	reviewKindQuestion       = "question"        // 结构化交互卡片：ask_question / AskUserQuestion / request_user_input / AStudio approval&question
	reviewKindPlanReview     = "plan_review"     // 计划审批：ExitPlanMode
	reviewKindDecisionText   = "decision_text"   // 自然语言启发式：方案拍板
)

// sessionStateView is the normalized output of the unified 5-state resolver.
type sessionStateView struct {
	State           string
	Reason          string
	Seq             int
	MainState       string // pre-activity-promotion state of the main session itself
	ReviewKind      string // non-empty only when State == stateNeedsReview
	ReviewTargetSeq int    // message seq triggering review (>0 for transcript/astudio interactive sources; 0 for auth_prompt/hook)
}

// reviewKindFromTranscript derives the structured review_kind for a transcript/AStudio needs_review state.
func reviewKindFromTranscript(runState, reason string) string {
	if runState != stateNeedsReview {
		return ""
	}
	switch reason {
	case reasonDecisionPending:
		return reviewKindDecisionText
	case reasonPlanReview:
		return reviewKindPlanReview
	case reasonQuestionSelect, "approval", "question":
		return reviewKindQuestion
	default:
		return reviewKindPermissionHook
	}
}

func fallbackSeq(preferred, fallback int) int {
	if preferred > 0 {
		return preferred
	}
	if fallback > 0 {
		return fallback
	}
	return 0
}

func authPromptStateReason(p *PendingAuthPrompt) string {
	if p == nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(p.Kind)) {
	case "tui_confirm":
		return reasonDirTrust
	case "askpass", "pty_secret":
		return reasonCredentialAuth
	case "oauth_handoff":
		return reasonOAuthAuth
	default:
		return reasonAuthConfirm
	}
}

func isTimerToolName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return low == "schedule" || low == "cron"
}

func reviewToolReason(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "exitplanmode":
		return reasonPlanReview
	case "ask_question", "askuserquestion", "request_user_input":
		return reasonQuestionSelect
	default:
		return ""
	}
}

func defaultReasonForState(state string) string {
	switch state {
	case stateNeedsReview:
		return reasonDecisionPending
	case stateError:
		return reasonExecError
	case stateWaiting:
		return reasonTimerWaiting
	default:
		return ""
	}
}

// applyRichStateCutoff enforces TTL cutoffs consistently across cache hits and fresh parses:
// - running: 5m thinking / 10m active tool
// - needs_review / error / waiting: 24h fallback to idle
func applyRichStateCutoff(runState, reason string, modTime time.Time, hasRunningTool bool) (string, string) {
	if runState == "" || runState == stateIdle {
		return stateIdle, ""
	}
	if modTime.IsZero() {
		return runState, reason
	}
	switch runState {
	case stateRunning:
		st := applyTranscriptIdleCutoff(stateRunning, modTime, hasRunningTool)
		if st == stateIdle {
			return stateIdle, ""
		}
		return stateRunning, ""
	case stateNeedsReview, stateError, stateWaiting:
		if time.Since(modTime) > richStateStaleCutoff {
			return stateIdle, ""
		}
		return runState, reason
	default:
		return runState, reason
	}
}

func freshHookRunStateWithReason(runState, reason string, updatedAt time.Time) (string, string) {
	if runState == "" {
		return "", ""
	}
	if updatedAt.IsZero() {
		return runState, reason
	}
	switch runState {
	case stateRunning:
		if time.Since(updatedAt) > hookRunningStaleCutoff {
			return stateIdle, ""
		}
		return stateRunning, ""
	case stateNeedsReview, stateError, stateWaiting:
		if time.Since(updatedAt) > hookRichStateCutoff {
			return stateIdle, ""
		}
		return runState, reason
	default:
		return runState, reason
	}
}

// extractRawErrorMessage extracts a readable single-line message from either a JSON string
// or a JSON object error payload (e.g. {"message":"..."} or {"error":"..."}).
func extractRawErrorMessage(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	if trimmed[0] == '{' {
		var obj struct {
			Message string `json:"message"`
			Error   string `json:"error"`
			Detail  string `json:"detail"`
			Code    any    `json:"code"`
		}
		if json.Unmarshal(trimmed, &obj) == nil {
			for _, cand := range []string{obj.Message, obj.Error, obj.Detail} {
				if s := strings.TrimSpace(cand); s != "" {
					return s
				}
			}
			if obj.Code != nil {
				return fmt.Sprintf("error code: %v", obj.Code)
			}
		}
	}
	return ""
}

func classifyErrorReason(msg string) string {
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return reasonExecError
	}
	if strings.Contains(low, "request failed") ||
		strings.Contains(low, "network") ||
		strings.Contains(low, "timeout") ||
		strings.Contains(low, "timed out") ||
		strings.Contains(low, "rate limit") ||
		strings.Contains(low, "429") ||
		strings.Contains(low, "502") ||
		strings.Contains(low, "503") ||
		strings.Contains(low, "connection refused") ||
		strings.Contains(low, "eof") ||
		strings.Contains(low, "api error") ||
		strings.Contains(low, "请求失败") {
		return reasonRequestFailed
	}
	return reasonExecError
}

// hasActiveTimerOnlyTool returns true when the last item is an active tool call whose
// running tools are exclusively timer/schedule tools (no active shell/edit/search tools).
func hasActiveTimerOnlyTool(items []AgyChatItem) bool {
	if len(items) == 0 {
		return false
	}
	last := items[len(items)-1]
	if last.Role != "tool" || len(last.Tools) == 0 {
		return false
	}
	hasRunningTimer := false
	for _, t := range last.Tools {
		if t.Status == "running" {
			if isTimerToolName(t.Name) {
				hasRunningTimer = true
			} else {
				return false
			}
		}
	}
	return hasRunningTimer
}

// deriveRichRunStateWithReason computes the unified transcript-level state and short Chinese reason.
func deriveRichRunStateWithReason(items []AgyChatItem, baseState string, modTime time.Time) (string, string) {
	st, reason, _ := deriveRichRunStateDetail(items, baseState, modTime)
	return st, reason
}

// deriveRichRunStateDetail computes the unified transcript-level state, short Chinese reason,
// and exact triggering message seq (reviewTargetSeq > 0 only for needs_review).
func deriveRichRunStateDetail(items []AgyChatItem, baseState string, modTime time.Time) (string, string, int) {
	if len(items) == 0 {
		if baseState == stateError {
			st, r := applyRichStateCutoff(stateError, reasonExecError, modTime, false)
			return st, r, 0
		}
		if baseState == stateWaiting {
			st, r := applyRichStateCutoff(stateWaiting, reasonTimerWaiting, modTime, false)
			return st, r, 0
		}
		if baseState == stateRunning {
			st, r := applyRichStateCutoff(stateRunning, "", modTime, false)
			return st, r, 0
		}
		return stateIdle, "", 0
	}
	within24h := modTime.IsZero() || time.Since(modTime) <= richStateStaleCutoff

	// 1. Structured interactive review tools (ask_question / AskUserQuestion / ExitPlanMode / request_user_input).
	if pq := findPendingQuestion(items); pq != nil && within24h {
		return stateNeedsReview, reasonQuestionSelect, pq.Seq
	}
	last := items[len(items)-1]
	if last.Role == "tool" {
		for _, t := range last.Tools {
			if reason := reviewToolReason(t.Name); reason != "" && (last.Status == "running" || baseState == stateRunning) && within24h {
				return stateNeedsReview, reason, last.Seq
			}
		}
		// Pure schedule/timer tool waiting without any other running tool -> waiting, not running.
		if hasActiveTimerOnlyTool(items) && within24h {
			return stateWaiting, reasonTimerWaiting, 0
		}
		if last.Status == "error" && baseState != stateRunning && within24h {
			return stateError, reasonExecError, 0
		}
	}

	// 2. Explicit error state from parser (ERROR_MESSAGE / status=ERROR / pi stopReason=error / codex task_failed).
	if baseState == stateError || (last.Status == "error" && baseState != stateRunning) {
		if within24h {
			return stateError, classifyErrorReason(last.Content), 0
		}
		return stateIdle, "", 0
	}

	// 3. Explicit waiting state from parser.
	if baseState == stateWaiting {
		if within24h {
			return stateWaiting, reasonTimerWaiting, 0
		}
		return stateIdle, "", 0
	}

	// 4. Active running state.
	if baseState == stateRunning {
		st, r := applyRichStateCutoff(stateRunning, "", modTime, hasActiveRunningTool(items))
		return st, r, 0
	}

	// 5. Conservative high-precision natural-language decision check:
	// ONLY when not running / hard-blocked / error / waiting and the last message is assistant text.
	if within24h && last.Role == "assistant" && last.Status != "running" && strings.TrimSpace(last.Content) != "" {
		if detectNaturalLanguageNeedsReview(last.Content) {
			return stateNeedsReview, reasonDecisionPending, last.Seq
		}
	}
	return stateIdle, "", 0
}

// ============================================================================
// Conservative Natural-Language "Needs Decision" (方案拍板) Detector
// ============================================================================

var (
	// Explicit named options:
	// - Chinese prefixes allow A-D / a-d / 1-4 / 一-四 with strict non-alphanumeric right boundary
	//   so "版本 10" / "版本 20" never match.
	// - English prefixes require digits 1-4 or UPPERCASE A-D with strict non-alphanumeric right boundary
	//   so prose like "plan a fix" or "approach between" never match.
	nlCNNamedOptionRe = regexp.MustCompile(`(?:方案|选项|路径|做法|版本|计划)\s*([A-Da-d1-4]|一|二|三|四)(?:$|[^A-Za-z0-9_])`)
	nlENNamedOptionRe = regexp.MustCompile(`\b(?:[Oo]ption|[Aa]pproach|[Pp]lan|[Cc]hoice)\s*(?:([1-4])(?:$|[^A-Za-z0-9_])|([A-D])(?:$|[^A-Za-z0-9_]))`)
	// Structured numbered or lettered list items at line start: "1) ", "1. ", "1、", "A) ", "A. ", "① ".
	nlListMarkerRe = regexp.MustCompile(`^\s*(?:[-*]\s*)?(?:([1-4])[)\.、:：]|([A-D])[)\.、:：]|([①②③④]))\s+\S`)
	// General list item recognition (not restricted to [1-4], prevents >=5 numbered lists or bullets
	// from leaking into closing sentences). Unordered list markers require trailing whitespace so
	// bold/italic closing lines like "**请拍板**：..." are never misclassified as list items.
	nlAnyListLineRe = regexp.MustCompile(
		`^\s*(?:` +
			`[-*•+]\s+\S` +
			`|(?:[-*•+]\s*)?(?:\*{1,2})?(?:` +
			`\d{1,2}(?:[)\.]\*{0,2}\s+\S|:\*{0,2}\s+\S|[、：]\*{0,2}\s*\S)` +
			`|[A-Za-z](?:[)\.]\*{0,2}\s+\S|、\*{0,2}\s*\S)` +
			`|[A-D](?::\*{0,2}\s+\S|：\*{0,2}\s*\S)` +
			`|[一二三四五六七八九十]+、\*{0,2}\s*\S` +
			`|[①②③④⑤⑥⑦⑧⑨⑩]\*{0,2}\s*\S` +
			`)` +
			`)`,
	)
	// Line-start anchored option definition lines (e.g. "方案 A：..." / "- **Option B**: ...").
	// Does NOT match closing sentences mentioning option names such as "请确认选择方案 A 还是方案 B。".
	nlOptionDefLineRe = regexp.MustCompile(`^\s*(?:[-*•+]\s*)?(?:\*{1,2})?(?:方案|选项|路径|做法|版本|计划|[Oo]ption|[Aa]pproach|[Pp]lan|[Cc]hoice)\s*(?:[A-Da-d1-4]|一|二|三|四)(?:\*{1,2})?\s*[:：\-—]`)
	// Trailing markdown emphasis / closing quotes to strip before checking ending ? / ？.
	nlTrailingDecorRe = regexp.MustCompile(`[\s*_` + "`" + `"'”’」』】）\)]+$`)
)

const maxNLDecisionScanBytes = 16 * 1024

// Polite closing formulas that MUST NEVER trigger needs_review (anti-false-positive red line).
var nlPoliteClosingPhrases = []string{
	"还需要我做别的吗",
	"还需要做别的吗",
	"还需要我做什么",
	"还需要我帮忙",
	"还需要帮忙吗",
	"还需要其他帮助",
	"还有什么我可以帮",
	"还有什么能帮",
	"还有其他需要",
	"还有其他问题",
	"如有其他问题",
	"如果有其他问题",
	"有任何问题随时",
	"请随时告诉我",
	"随时告诉我",
	"随时联系我",
	"随时叫我",
	"如需进一步",
	"希望这对你有帮助",
	"希望能帮到你",
	"祝你使用愉快",
	"anything else i can help",
	"anything else you need",
	"anything else you'd like",
	"anything else you would like",
	"is there anything else",
	"let me know if you need anything else",
	"let me know if you have any questions",
	"let me know if there's anything else",
	"let me know if there is anything else",
	"feel free to ask",
	"feel free to reach out",
	"happy to help",
	"hope this helps",
	"would you like me to help with anything else",
}

// Consultation cues paired with explicit multi-option enumerations (with trailing question mark).
var nlOptionAskCues = []string{
	"请确认",
	"请拍板",
	"请你拍板",
	"等你拍板",
	"待你拍板",
	"由你拍板",
	"需要你拍板",
	"麻烦拍板",
	"怎么选",
	"选哪",
	"你倾向",
	"你更倾向",
	"倾向于哪",
	"更倾向哪",
	"是否按此",
	"请告知",
	"请决定",
	"请选择",
	"采用哪种",
	"按哪个",
	"按哪种",
	"用哪个",
	"用哪种",
	"which option",
	"which approach",
	"which one",
	"please confirm",
	"should i proceed",
	"let me know which",
	"do you prefer",
	"would you prefer",
}

// High-certainty direct decision/selection cues allowed without a trailing question mark.
// Must NEVER include generic report phrases like bare "请确认" / "请告知" / "please confirm".
var nlStrongDirectAskCues = []string{
	"请拍板", "请你拍板", "等你拍板", "待你拍板", "由你拍板", "需要你拍板", "麻烦拍板",
	"怎么选", "选哪", "你倾向", "你更倾向", "倾向于哪", "更倾向哪",
	"请你选择", "请决定", "请确认选", "请确认采用", "是否按此",
	"采用哪种", "按哪个", "按哪种", "用哪个", "用哪种",
	"确认后我再", "等你确认", "待你确认",
	"which option", "which approach", "which one",
	"please choose which", "please confirm which", "let me know which",
	"do you prefer", "would you prefer",
}

// Strong blocking confirmation cues paired with a trailing question mark (? / ？).
var nlStrongBlockingCues = []string{
	"确认后我再",
	"确认后再",
	"等你确认",
	"等待你确认",
	"待你确认",
	"批准后",
	"同意后我再",
	"同意后再",
	"拍板后",
	"需要你决定",
	"需要你确认",
	"需要你提供",
	"需要你拍板",
	"请确认是否",
	"请先确认",
	"确认可以吗",
	"是否按此方案",
	"是否按这个方案",
	"before i proceed",
	"once you confirm",
	"waiting for your confirmation",
	"let me know which",
	"please confirm before",
	"need your confirmation",
	"need you to confirm",
	"need you to decide",
	"need you to provide",
	"should i proceed with",
	"do you want me to proceed",
}

// stripFencedCodeAndQuotes removes fenced code blocks (``` / ~~~) and blockquote lines (> ...)
// so code examples or quoted user messages never trigger natural-language decision detection.
func stripFencedCodeAndQuotes(raw string) string {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	for _, ln := range lines {
		trimmed := strings.TrimLeft(ln, " \t")
		if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			ch := trimmed[0]
			cnt := 0
			for cnt < len(trimmed) && trimmed[cnt] == ch {
				cnt++
			}
			if cnt >= 3 {
				if !inFence {
					inFence = true
					fenceChar = ch
					fenceLen = cnt
					continue
				}
				if ch == fenceChar && cnt >= fenceLen && strings.TrimSpace(trimmed[cnt:]) == "" {
					inFence = false
					fenceChar = 0
					fenceLen = 0
					continue
				}
			}
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(trimmed, ">") {
			continue
		}
		out = append(out, ln)
	}
	res := strings.Trim(strings.Join(out, "\n"), "\r\n")
	if strings.TrimSpace(res) == "" {
		return ""
	}
	return res
}

func leadingIndentWidth(s string) int {
	w := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ':
			w++
		case '\t':
			w += 4
		default:
			return w
		}
	}
	return w
}

type nlLine struct {
	raw         string
	trimmed     string
	indent      int
	isBlank     bool
	isList      bool
	isOptionDef bool
	inItemBody  bool
}

func isPoliteClosingSentence(sentence string) bool {
	low := strings.ToLower(strings.TrimSpace(sentence))
	if low == "" {
		return false
	}
	for _, phrase := range nlPoliteClosingPhrases {
		if strings.Contains(low, phrase) {
			return true
		}
	}
	return false
}

func containsAnySubstr(low string, cues []string) bool {
	for _, c := range cues {
		if strings.Contains(low, c) {
			return true
		}
	}
	return false
}

func hasNamedOptionEnumeration(text string) bool {
	// Path A: >= 2 distinct named options (e.g. 方案 A + 方案 B, Option 1 + Option 2).
	distinct := make(map[string]bool)
	for _, m := range nlCNNamedOptionRe.FindAllStringSubmatch(text, -1) {
		if len(m) >= 2 && m[1] != "" {
			distinct[strings.ToUpper(m[1])] = true
		}
	}
	for _, m := range nlENNamedOptionRe.FindAllStringSubmatch(text, -1) {
		if len(m) >= 3 {
			tok := m[1]
			if tok == "" {
				tok = m[2]
			}
			if tok != "" {
				distinct[strings.ToUpper(tok)] = true
			}
		}
	}
	return len(distinct) >= 2
}

func hasNumberedListEnumeration(text string) bool {
	// Path B: >= 2 structured numbered/lettered list items in the tail window.
	lines := strings.Split(text, "\n")
	listMarkers := make(map[string]bool)
	for _, ln := range lines {
		m := nlListMarkerRe.FindStringSubmatch(ln)
		if len(m) == 4 {
			key := m[1]
			if key == "" {
				key = strings.ToUpper(m[2])
			}
			if key == "" {
				key = m[3]
			}
			if key != "" {
				listMarkers[key] = true
			}
		}
	}
	return len(listMarkers) >= 2
}

func hasExplicitOptionEnumeration(text string) bool {
	return hasNamedOptionEnumeration(text) || hasNumberedListEnumeration(text)
}

func endsWithQuestionMark(line string) bool {
	s := nlTrailingDecorRe.ReplaceAllString(strings.TrimSpace(line), "")
	return strings.HasSuffix(s, "?") || strings.HasSuffix(s, "？")
}

func trimToTailBytes(raw string, maxBytes int) string {
	if maxBytes <= 0 || len(raw) <= maxBytes {
		return raw
	}
	tail := raw[len(raw)-maxBytes:]
	if idx := strings.IndexByte(tail, '\n'); idx >= 0 && idx+1 < len(tail) {
		return tail[idx+1:]
	}
	// Advance past any UTF-8 continuation bytes if no newline was found.
	i := 0
	for i < len(tail) && (tail[i]&0xC0) == 0x80 {
		i++
	}
	return tail[i:]
}

// detectNaturalLanguageNeedsReview conservatively identifies assistant closing messages
// that genuinely require a human decision before continuing, while rejecting polite
// closing questions and informational summaries.
func detectNaturalLanguageNeedsReview(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	bounded := trimToTailBytes(raw, maxNLDecisionScanBytes)
	cleaned := stripFencedCodeAndQuotes(bounded)
	if cleaned == "" {
		return false
	}

	// Preserve original leading indentation and blank lines to classify list/option item
	// bodies (including indented continuation lines) BEFORE stripping polite closings.
	rawLines := strings.Split(cleaned, "\n")
	nonEmpty := make([]nlLine, 0, len(rawLines))
	prevInItem := false
	for _, ln := range rawLines {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" {
			prevInItem = false
			continue
		}
		indent := leadingIndentWidth(ln)
		isList := nlAnyListLineRe.MatchString(ln)
		isOptDef := nlOptionDefLineRe.MatchString(ln)
		inItem := isList || isOptDef || (prevInItem && indent >= 2)
		nonEmpty = append(nonEmpty, nlLine{
			raw:         ln,
			trimmed:     trimmed,
			indent:      indent,
			isBlank:     false,
			isList:      isList,
			isOptionDef: isOptDef,
			inItemBody:  inItem,
		})
		prevInItem = inItem
	}
	if len(nonEmpty) == 0 {
		return false
	}

	// Strip up to 2 trailing pure polite closing lines first so a real decision prompt
	// followed by a polite sign-off ("如有其他问题随时告诉我") is not lost, while a
	// completed reply whose only question is a polite closing ("还需要我做别的吗？")
	// cleanly falls through to idle.
	for stripped := 0; stripped < 2 && len(nonEmpty) > 0; stripped++ {
		if isPoliteClosingSentence(nonEmpty[len(nonEmpty)-1].trimmed) {
			nonEmpty = nonEmpty[:len(nonEmpty)-1]
			continue
		}
		break
	}
	if len(nonEmpty) == 0 {
		return false
	}

	lastLine := nonEmpty[len(nonEmpty)-1].trimmed

	// Inspect the trailing window (up to last 12 non-empty lines / ~1200 runes) for options,
	// and the closing 3 lines for consultation / blocking confirmation phrasing.
	winStart := len(nonEmpty) - 12
	if winStart < 0 {
		winStart = 0
	}
	tailParts := make([]string, 0, len(nonEmpty)-winStart)
	for _, ln := range nonEmpty[winStart:] {
		tailParts = append(tailParts, ln.trimmed)
	}
	tailWindow := strings.Join(tailParts, "\n")
	if r := []rune(tailWindow); len(r) > 1200 {
		tailWindow = string(r[len(r)-1200:])
	}

	askStart := len(nonEmpty) - 3
	if askStart < 0 {
		askStart = 0
	}
	closingParts := make([]string, 0, len(nonEmpty)-askStart)
	closingNonItemLines := make([]string, 0, len(nonEmpty)-askStart)
	for _, ln := range nonEmpty[askStart:] {
		closingParts = append(closingParts, ln.trimmed)
		if !ln.inItemBody {
			closingNonItemLines = append(closingNonItemLines, ln.trimmed)
		}
	}
	closingLow := strings.ToLower(strings.Join(closingParts, "\n"))

	// Path 1A: explicit named option enumeration + non-item closing line with question/strong direct ask.
	if hasNamedOptionEnumeration(tailWindow) && len(closingNonItemLines) > 0 {
		lastNonItemLine := closingNonItemLines[len(closingNonItemLines)-1]
		closingNonItemLow := strings.ToLower(strings.Join(closingNonItemLines, "\n"))
		if (endsWithQuestionMark(lastNonItemLine) && containsAnySubstr(closingNonItemLow, nlOptionAskCues)) ||
			containsAnySubstr(closingNonItemLow, nlStrongDirectAskCues) {
			return true
		}
	}

	// Path 1B: numbered/lettered list enumeration + closing lines strictly AFTER the last item body.
	if hasNumberedListEnumeration(tailWindow) {
		lastItemIdx := -1
		for i := len(nonEmpty) - 1; i >= 0; i-- {
			if nonEmpty[i].inItemBody {
				lastItemIdx = i
				break
			}
		}
		if lastItemIdx >= 0 && lastItemIdx+1 < len(nonEmpty) {
			postStart := lastItemIdx + 1
			if postStart < askStart {
				postStart = askStart
			}
			postListLines := make([]string, 0, len(nonEmpty)-postStart)
			for _, ln := range nonEmpty[postStart:] {
				postListLines = append(postListLines, ln.trimmed)
			}
			if len(postListLines) > 0 {
				postListLow := strings.ToLower(strings.Join(postListLines, "\n"))
				if (endsWithQuestionMark(lastLine) && containsAnySubstr(postListLow, nlOptionAskCues)) ||
					containsAnySubstr(postListLow, nlStrongDirectAskCues) {
					return true
				}
			}
		}
	}

	// Path 2: trailing question mark (? / ？) + strong blocking confirmation phrase in the closing lines.
	if endsWithQuestionMark(lastLine) && containsAnySubstr(closingLow, nlStrongBlockingCues) {
		return true
	}

	return false
}

// ============================================================================
// Unified Effective RunState & Priority Fusion
// ============================================================================

func promoteRunStateForActivityWithTimers(runState, reason string, runningTasks, runningSubagents, waitingTimers int) (string, string) {
	if runState != stateIdle && runState != stateWaiting {
		return runState, reason
	}
	if runningTasks > 0 || runningSubagents > 0 {
		return stateRunning, ""
	}
	if runState == stateWaiting {
		if reason == "" {
			reason = reasonTimerWaiting
		}
		return stateWaiting, reason
	}
	if waitingTimers > 0 {
		return stateWaiting, reasonTimerWaiting
	}
	return stateIdle, ""
}

func resolveEffectiveRunStateWithReason(transcriptState, transcriptReason, hookState, hookReason, liveTitle string) (string, string) {
	return resolveEffectiveRunStateWithTimestamps(transcriptState, transcriptReason, hookState, hookReason, liveTitle, time.Time{}, time.Time{})
}

func resolveEffectiveRunStateWithTimestamps(
	transcriptState, transcriptReason, hookState, hookReason, liveTitle string,
	hookUpdatedAt, transcriptModTime time.Time,
) (string, string) {
	switch {
	case hookState == stateNeedsReview:
		r := hookReason
		if r == "" {
			r = reasonPermissionReview
		}
		return stateNeedsReview, r
	case transcriptState == stateNeedsReview:
		r := transcriptReason
		if r == "" {
			r = reasonDecisionPending
		}
		return stateNeedsReview, r
	case hookState == stateError:
		r := hookReason
		if r == "" {
			r = reasonExecError
		}
		return stateError, r
	case transcriptState == stateError:
		r := transcriptReason
		if r == "" {
			r = reasonExecError
		}
		return stateError, r
	case isRunningTitle(liveTitle):
		return stateRunning, ""
	case transcriptState == stateRunning:
		// A stale Stop/idle hook from a previous turn MUST NOT override a newer running
		// transcript (e.g. fresh USER_INPUT written to transcript.jsonl while PreInvocation
		// is delayed/timed out and the terminal title still displays the prior "✦" prefix).
		// Allow a 1s tolerance so same-turn Stop hooks arriving slightly before final file
		// flush jitter still resolve cleanly to idle.
		hookIsStale := !hookUpdatedAt.IsZero() && !transcriptModTime.IsZero() &&
			transcriptModTime.Sub(hookUpdatedAt) > staleStopHookTolerance
		if hookState == stateIdle && isIdleTitle(liveTitle) && !hookIsStale {
			return stateIdle, ""
		}
		return stateRunning, ""
	case hookState == stateRunning:
		if isIdleTitle(liveTitle) && (transcriptState == stateIdle || transcriptState == stateWaiting) {
			if transcriptState == stateWaiting {
				return stateWaiting, transcriptReason
			}
			return stateIdle, ""
		}
		return stateRunning, ""
	case transcriptState == stateWaiting:
		r := transcriptReason
		if r == "" {
			r = reasonTimerWaiting
		}
		return stateWaiting, r
	case hookState == stateWaiting:
		r := hookReason
		if r == "" {
			r = reasonTimerWaiting
		}
		return stateWaiting, r
	default:
		return stateIdle, ""
	}
}

type sessionStateInputs struct {
	ConvID            string
	WTPID             uint32
	TranscriptState   string
	TranscriptReason  string
	TranscriptModTime time.Time
	StateSeq          int
	ReviewTargetSeq   int
	HookState         string
	HookReason        string
	HookUpdatedAt     time.Time
	LiveTitle         string
	RunningTasks      int
	RunningSubagents  int
	WaitingTimers     int
	AuthPrompt        *PendingAuthPrompt
	RetryExhausted    bool
	Dismissed         bool
}

// resolveSessionState is the single authoritative 5-state resolver combining hard auth blocks,
// hooks, parsed transcripts, auto-retry exhaustion, live titles, background tasks/timers, and dismisses.
func resolveSessionState(in sessionStateInputs) sessionStateView {
	// 1. Hard blocking auth / TUI confirmation prompt always takes top precedence and is never dismissed.
	if in.AuthPrompt != nil {
		return sessionStateView{
			State:           stateNeedsReview,
			Reason:          authPromptStateReason(in.AuthPrompt),
			Seq:             in.StateSeq,
			MainState:       stateNeedsReview,
			ReviewKind:      reviewKindAuthPrompt,
			ReviewTargetSeq: 0,
		}
	}

	// Apply user dismiss to soft/transcript needs_review (and dismissed hook needs_review) when seq hasn't advanced.
	tState := in.TranscriptState
	tReason := in.TranscriptReason
	tTargetSeq := in.ReviewTargetSeq
	hState := in.HookState
	hReason := in.HookReason
	if in.Dismissed {
		if tState == stateNeedsReview {
			tState = stateIdle
			tReason = ""
			tTargetSeq = 0
		}
		if hState == stateNeedsReview {
			hState = stateIdle
			hReason = ""
		}
	}

	// 2. Hard review signals (structured ask_question / ExitPlanMode / AStudio approval&question
	// and hook PermissionRequest) beat everything below. When a structured interactive card exists
	// alongside a hook notification (e.g. Claude AskUserQuestion + Notification(elicitation_dialog)),
	// keep Reason and ReviewKind from the same structured card source (in-chat interaction beats terminal).
	hasStructuredTranscript := tState == stateNeedsReview && tReason != reasonDecisionPending
	if hasStructuredTranscript {
		switch tReason {
		case reasonPlanReview:
			return sessionStateView{
				State:           stateNeedsReview,
				Reason:          reasonPlanReview,
				Seq:             in.StateSeq,
				MainState:       stateNeedsReview,
				ReviewKind:      reviewKindPlanReview,
				ReviewTargetSeq: fallbackSeq(tTargetSeq, in.StateSeq),
			}
		case reasonQuestionSelect:
			return sessionStateView{
				State:           stateNeedsReview,
				Reason:          reasonQuestionSelect,
				Seq:             in.StateSeq,
				MainState:       stateNeedsReview,
				ReviewKind:      reviewKindQuestion,
				ReviewTargetSeq: fallbackSeq(tTargetSeq, in.StateSeq),
			}
		case "approval", "question":
			// AStudio approval/question: NEVER fall back to in.StateSeq (which is sc.Revision).
			return sessionStateView{
				State:           stateNeedsReview,
				Reason:          tReason,
				Seq:             in.StateSeq,
				MainState:       stateNeedsReview,
				ReviewKind:      reviewKindQuestion,
				ReviewTargetSeq: tTargetSeq,
			}
		default:
			r := tReason
			if r == "" {
				r = reasonPermissionReview
			}
			return sessionStateView{
				State:           stateNeedsReview,
				Reason:          r,
				Seq:             in.StateSeq,
				MainState:       stateNeedsReview,
				ReviewKind:      reviewKindFromTranscript(stateNeedsReview, r),
				ReviewTargetSeq: tTargetSeq,
			}
		}
	}
	if hState == stateNeedsReview {
		r := hReason
		if r == "" {
			r = reasonPermissionReview
		}
		return sessionStateView{
			State:           stateNeedsReview,
			Reason:          r,
			Seq:             in.StateSeq,
			MainState:       stateNeedsReview,
			ReviewKind:      reviewKindPermissionHook,
			ReviewTargetSeq: 0,
		}
	}

	// 3. Auto-retry exhausted promotes non-running sessions to error ("重试耗尽").
	if in.RetryExhausted {
		// Check whether the session is actively running right now; if so, running wins (user resumed).
		effCheck, _ := resolveEffectiveRunStateWithTimestamps(
			nonDecisionState(tState, tReason), "",
			hState, hReason, in.LiveTitle,
			in.HookUpdatedAt, in.TranscriptModTime,
		)
		effCheck, _ = promoteRunStateForActivityWithTimers(effCheck, "", in.RunningTasks, in.RunningSubagents, 0)
		if effCheck != stateRunning {
			return sessionStateView{
				State:     stateError,
				Reason:    reasonRetryExhausted,
				Seq:       in.StateSeq,
				MainState: stateError,
			}
		}
	}

	// 4. Standard fusion across error / running / waiting / decision needs_review / idle.
	// Note: natural-language decision (方案拍板) ONLY applies when NOT running / error / waiting.
	isNLDecision := tState == stateNeedsReview && tReason == reasonDecisionPending
	baseTState := tState
	baseTReason := tReason
	if isNLDecision {
		baseTState = stateIdle
		baseTReason = ""
	}
	mainSt, mainR := resolveEffectiveRunStateWithTimestamps(
		baseTState, baseTReason,
		hState, hReason, in.LiveTitle,
		in.HookUpdatedAt, in.TranscriptModTime,
	)
	st, r := promoteRunStateForActivityWithTimers(mainSt, mainR, in.RunningTasks, in.RunningSubagents, in.WaitingTimers)
	// Background schedule/cron timers must NEVER pollute MainState: when the main session
	// itself is not running/error/needs_review, keep MainState=stateIdle while aggregate State
	// reflects waiting/running background activity.
	effectiveMainSt := mainSt
	if effectiveMainSt == stateWaiting {
		effectiveMainSt = stateIdle
	}

	if st == stateIdle && isNLDecision {
		return sessionStateView{
			State:           stateNeedsReview,
			Reason:          reasonDecisionPending,
			Seq:             in.StateSeq,
			MainState:       stateNeedsReview,
			ReviewKind:      reviewKindDecisionText,
			ReviewTargetSeq: fallbackSeq(tTargetSeq, in.StateSeq),
		}
	}
	return sessionStateView{State: st, Reason: r, Seq: in.StateSeq, MainState: effectiveMainSt}
}

func nonDecisionState(st, reason string) string {
	if st == stateNeedsReview && reason == reasonDecisionPending {
		return stateIdle
	}
	return st
}

// ============================================================================
// Thread-safe Bounded LRU Store for Dismissed (Marked-Idle) States
// ============================================================================

type dismissedEntry struct {
	seq      int
	fileSize int64
	markedAt time.Time
	order    uint64
}

type dismissedStateStore struct {
	mu      sync.Mutex
	maxSize int
	clock   uint64
	rev     uint64
	byKey   map[string]dismissedEntry
}

func newDismissedStateStore(maxSize int) *dismissedStateStore {
	if maxSize <= 0 {
		maxSize = maxDismissedStateKeys
	}
	return &dismissedStateStore{
		maxSize: maxSize,
		byKey:   make(map[string]dismissedEntry),
	}
}

func dismissStateKey(convID string, wtPID uint32) string {
	if cid := strings.TrimSpace(convID); cid != "" {
		return "conv:" + cid
	}
	if wtPID != 0 {
		return fmt.Sprintf("pid:%d", wtPID)
	}
	return ""
}

func (s *dismissedStateStore) Dismiss(convID string, wtPID uint32, seq int) {
	s.DismissWithSize(convID, wtPID, seq, 0)
}

func (s *dismissedStateStore) DismissWithSize(convID string, wtPID uint32, seq int, fileSize int64) {
	if s == nil {
		return
	}
	key := dismissStateKey(convID, wtPID)
	if key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clock++
	s.rev++
	s.byKey[key] = dismissedEntry{
		seq:      seq,
		fileSize: fileSize,
		markedAt: time.Now(),
		order:    s.clock,
	}
	if len(s.byKey) > s.maxSize {
		var oldestKey string
		var oldestOrder uint64
		for k, v := range s.byKey {
			if k == key {
				continue
			}
			if oldestKey == "" || v.order < oldestOrder {
				oldestKey = k
				oldestOrder = v.order
			}
		}
		if oldestKey != "" {
			delete(s.byKey, oldestKey)
		}
	}
}

// IsDismissed returns true when (convID, wtPID) was dismissed at or after curSeq.
func (s *dismissedStateStore) IsDismissed(convID string, wtPID uint32, curSeq int) bool {
	return s.IsDismissedWithSize(convID, wtPID, curSeq, 0)
}

// IsDismissedWithSize returns true when (convID, wtPID) was dismissed at or after curSeq
// and (for >512KB fast-scanned transcripts whose tail seq is 0) the transcript file has not grown.
// Whenever a newer seq arrives or the file grows beyond the dismissed fileSize, the stale
// dismiss entry is automatically invalidated.
func (s *dismissedStateStore) IsDismissedWithSize(convID string, wtPID uint32, curSeq int, curFileSize int64) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	checkKey := func(key string) bool {
		if key == "" {
			return false
		}
		e, ok := s.byKey[key]
		if !ok {
			return false
		}
		invalidated := false
		if e.seq == 0 && e.fileSize > 0 {
			invalidated = curFileSize > e.fileSize
		} else {
			invalidated = curSeq > e.seq || (curSeq == 0 && e.fileSize > 0 && curFileSize > e.fileSize)
		}
		if invalidated {
			delete(s.byKey, key)
			s.rev++
			return false
		}
		s.clock++
		e.order = s.clock
		s.byKey[key] = e
		return true
	}

	if convID != "" && checkKey("conv:"+strings.TrimSpace(convID)) {
		return true
	}
	if wtPID != 0 && checkKey(fmt.Sprintf("pid:%d", wtPID)) {
		return true
	}
	return false
}

func (s *dismissedStateStore) Clear(convID string, wtPID uint32) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	if convID != "" {
		k := "conv:" + strings.TrimSpace(convID)
		if _, ok := s.byKey[k]; ok {
			delete(s.byKey, k)
			changed = true
		}
	}
	if wtPID != 0 {
		k := fmt.Sprintf("pid:%d", wtPID)
		if _, ok := s.byKey[k]; ok {
			delete(s.byKey, k)
			changed = true
		}
	}
	if changed {
		s.rev++
	}
}

func (s *dismissedStateStore) Revision() uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rev
}
