package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	voiceFocusSnapshotMaxBytes = 2200
	voiceReadConvMaxBytes      = 6 * 1024
	voiceFSScanTimeout         = 1500 * time.Millisecond
	voiceFSScanMaxFileBytes    = 512 * 1024
	voiceFindFilesMaxResults   = 30
	voiceGrepMaxResults         = 20
	voiceGrepMaxOutputBytes     = 6 * 1024
	voiceBuildColdTimeout       = 2500 * time.Millisecond
	voiceSaveDraftMaxBytes      = 4 * 1024
	voiceMaxSaveDraftPerTurn      = 1
	voiceDraftReplaceConfirmTTL   = 2 * time.Minute
	voiceDraftUndoTTL             = 10 * time.Minute
	voicePendingQuestionTTL       = 60 * time.Second
	voicePendingAuthTTL           = 60 * time.Second
	voiceAnswerCustomTextMaxRunes = 400
	voiceMaxTurnToolOutputBytes   = 28 * 1024
	voiceMaxDraftUndoEntries      = 32
)

var (
	// Shared bounded semaphore for recursive workspace filesystem scans (grep / find_files).
	voiceFSScanSem = make(chan struct{}, 2)

	reVoiceBridgeTokenHeader = regexp.MustCompile(`(?i)("|')?(X-Voice-Bridge-Token)("|')?(\s*[:=]\s*)(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s;,"'}\]\r\n]+)`)
	reVoiceExtraQuotedKV     = regexp.MustCompile(`(?i)("|')?(clientKey|artifact_auth)("|')?(\s*[=:]\s*)(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s&",;}\]\r\n]+)`)

	voiceSkippedWalkDirs = map[string]bool{
		".git":         true,
		"node_modules": true,
		"build":        true,
		"dist":         true,
		"target":       true,
		"vendor":       true,
		".gradle":      true,
		".dart_tool":   true,
		".venv":        true,
		"__pycache__":  true,
	}
)

func stripDangerousControlRunesKeepNewlines(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r == 0 || unicode.Is(unicode.Cf, r) {
			continue
		}
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func redactPrivateIPv4InText(s string) string {
	if s == "" {
		return ""
	}
	return taskStageIPv4Re.ReplaceAllStringFunc(s, func(m string) string {
		host := m
		if idx := strings.IndexByte(host, ':'); idx >= 0 {
			host = host[:idx]
		}
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is4() {
			return m
		}
		if addr.IsPrivate() || addr.IsLinkLocalUnicast() || voiceCGNATPrefix.Contains(addr) {
			return "[已脱敏内网IP]"
		}
		return m
	})
}

// scrubVoiceToolOutput is the unified high-strength redaction pipeline for all voice read-only
// tool outputs, drafts, queue entries, error tool summaries, git outputs, and build outputs.
// It chains:
//  1. dangerous control/BiDi stripping & <untrusted_workspace_data> tag escaping;
//  2. redactSearchSnippet (Basic/Bearer/Authorization/Cookie/X-Hook-Token/ift1/AIza/sk-/ghp_/KV/URL);
//  3. scrubSensitiveTokens & X-Voice-Bridge-Token redaction;
//  4. taskStageURLCredRe & taskStageExtraKVRe (URL credentials, clientKey, artifact_auth);
//  5. internal/private IPv4 (RFC1918 / CGNAT / link-local) redaction;
//  6. scrubVoiceInCallMemoryText PII rules (email, CN ID card, bank card, CN phone).
func scrubVoiceToolOutput(raw string) string {
	if raw == "" {
		return ""
	}
	s := stripDangerousControlRunesKeepNewlines(raw)
	s = reVoiceUntrustedTag.ReplaceAllString(s, "[redacted_untrusted_tag]")
	// Run scrubSensitiveTokens before redactSearchSnippet and sentinel-protect its canonical
	// [REDACTED_*] placeholders with ';' boundaries (excluded from searchKVSecretRe/searchAuthSchemeRe)
	// so markers like [REDACTED_KEY] / Bearer [REDACTED] stay intact while redactSearchSnippet still
	// catches Basic/Cookie/Authorization/X-Hook-Token/ift1/AIza/KV/URL secrets.
	s = scrubSensitiveTokens(s)
	s = strings.NewReplacer(
		"[REDACTED_PRIVATE_KEY]", ";__VRM_PRIVKEY__;",
		"[REDACTED_GH_TOKEN]", ";__VRM_GH__;",
		"[REDACTED_KEY]", ";__VRM_KEY__;",
		"Bearer [REDACTED]", "Bearer ;__VRM_BEARER__;",
	).Replace(s)
	s = redactSearchSnippet(s)
	s = strings.NewReplacer(
		";__VRM_PRIVKEY__;", "[REDACTED_PRIVATE_KEY]",
		";__VRM_GH__;", "[REDACTED_GH_TOKEN]",
		";__VRM_KEY__;", "[REDACTED_KEY]",
		"Bearer ;__VRM_BEARER__;", "Bearer [REDACTED]",
	).Replace(s)
	s = reVoiceBridgeTokenHeader.ReplaceAllString(s, "${1}${2}${3}${4}***")
	s = taskStageURLCredRe.ReplaceAllString(s, "${1}***@")
	s = reVoiceExtraQuotedKV.ReplaceAllString(s, "${1}${2}${3}${4}***")
	s = taskStageExtraKVRe.ReplaceAllString(s, "${1}${2}***")
	s = redactPrivateIPv4InText(s)
	s = reVoicePIIEmail.ReplaceAllString(s, "[已脱敏邮箱]")
	for i := 0; i < 2; i++ {
		s = reVoicePIIIDCardCN.ReplaceAllString(s, "${1}[已脱敏证件号]${3}")
		s = reVoicePIIBankCard.ReplaceAllString(s, "${1}[已脱敏卡号]${3}")
		s = reVoicePIIPhoneCN.ReplaceAllString(s, "${1}[已脱敏手机号]${3}")
	}
	return s
}

// ============================================================================
// Busy Breakdown & Focus Snapshot Helpers (0ms pure memory, <=2200B UTF-8)
// ============================================================================

type voiceBusyBreakdown struct {
	MainBusy             bool   `json:"main_busy"`
	RunningSubagents     int    `json:"running_subagents"`
	RunningBgTasks       int    `json:"running_bg_tasks"`
	WaitingTimers        int    `json:"waiting_timers"`
	HasPendingAuthPrompt bool   `json:"has_pending_auth_prompt"`
	HasPendingQuestion   bool   `json:"has_pending_question"`
	SummaryCN            string `json:"summary_cn"`
}

func effectiveMainRunState(tab AgyTabSummary) string {
	if strings.TrimSpace(tab.MainRunState) != "" {
		return normalizeVoiceFiveState(tab.MainRunState)
	}
	return normalizeVoiceFiveState(tab.RunState)
}

func computeVoiceBusyKind(tab AgyTabSummary, hasPendingAuth bool) string {
	eff := normalizeVoiceFiveState(tab.RunState)
	main := effectiveMainRunState(tab)
	if hasPendingAuth || tab.HasPendingAuth || eff == stateNeedsReview || main == stateNeedsReview {
		return stateNeedsReview
	}
	if eff == stateError || main == stateError {
		return stateError
	}
	if main == stateRunning {
		return "main_busy"
	}
	if tab.RunningSubagents > 0 {
		return "subagent_only"
	}
	if tab.RunningTasks > 0 {
		return "bg_task_only"
	}
	if tab.WaitingTimers > 0 || eff == stateWaiting || main == stateWaiting {
		return "waiting_timer"
	}
	if eff == stateRunning {
		return "main_busy"
	}
	return stateIdle
}

func buildVoiceBusyBreakdown(tab AgyTabSummary, hasPendingAuth, hasPendingQuestion bool) voiceBusyBreakdown {
	eff := normalizeVoiceFiveState(tab.RunState)
	main := effectiveMainRunState(tab)
	authFlag := hasPendingAuth || tab.HasPendingAuth
	mainBusy := main == stateRunning

	bd := voiceBusyBreakdown{
		MainBusy:             mainBusy,
		RunningSubagents:     tab.RunningSubagents,
		RunningBgTasks:       tab.RunningTasks,
		WaitingTimers:        tab.WaitingTimers,
		HasPendingAuthPrompt: authFlag,
		HasPendingQuestion:   hasPendingQuestion,
	}

	var bgParts []string
	if bd.RunningSubagents > 0 {
		bgParts = append(bgParts, fmt.Sprintf("%d个子Agent", bd.RunningSubagents))
	}
	if bd.RunningBgTasks > 0 {
		bgParts = append(bgParts, fmt.Sprintf("%d个后台任务", bd.RunningBgTasks))
	}

	switch {
	case authFlag:
		bd.SummaryCN = "主会话正等待权限或认证确认"
		if len(bgParts) > 0 {
			bd.SummaryCN += "，后台有" + strings.Join(bgParts, "和") + "在跑"
		}
	case hasPendingQuestion:
		bd.SummaryCN = "主会话正等待你回答选择问题"
	case eff == stateNeedsReview || main == stateNeedsReview:
		reason := truncateRunes(scrubVoiceToolOutput(cleanSpokenText(tab.StateReason)), 24)
		if reason != "" {
			bd.SummaryCN = "主会话待确认（" + reason + "）"
		} else {
			bd.SummaryCN = "主会话正等待你确认"
		}
	case eff == stateError || main == stateError:
		reason := truncateRunes(scrubVoiceToolOutput(cleanSpokenText(tab.StateReason)), 24)
		if reason != "" {
			bd.SummaryCN = "主会话执行出错（" + reason + "）"
		} else {
			bd.SummaryCN = "主会话执行出错"
		}
	case mainBusy:
		bd.SummaryCN = "主会话正在运行"
		if len(bgParts) > 0 {
			bd.SummaryCN += "，后台还有" + strings.Join(bgParts, "和") + "在跑"
		}
	case len(bgParts) > 0:
		bd.SummaryCN = "主会话空闲，后台有" + strings.Join(bgParts, "和") + "在跑"
		if bd.WaitingTimers > 0 {
			bd.SummaryCN += fmt.Sprintf("，另有%d个定时器等待", bd.WaitingTimers)
		}
	case bd.WaitingTimers > 0 || eff == stateWaiting || main == stateWaiting:
		if bd.WaitingTimers > 0 {
			bd.SummaryCN = fmt.Sprintf("主会话空闲，有%d个定时器在等待", bd.WaitingTimers)
		} else {
			bd.SummaryCN = "主会话处于定时等待状态"
		}
	default:
		bd.SummaryCN = "主会话空闲"
	}
	return bd
}

// Pure read-only helpers on voiceConciergeManager (NEVER hold vc.mu when calling these!).
func (vc *voiceConciergeManager) getInputDraftReadOnly(convID string, wtPID uint32) ServerSessionDraft {
	if vc == nil {
		return ServerSessionDraft{}
	}
	if vc.getInputDraftFn != nil {
		return vc.getInputDraftFn(convID, wtPID)
	}
	if vc.mgr != nil && vc.mgr.drafts != nil {
		return vc.mgr.drafts.GetReadOnly(convID, wtPID)
	}
	return ServerSessionDraft{}
}

func (vc *voiceConciergeManager) hasDraftReadOnly(convID string, wtPID uint32) bool {
	if vc == nil {
		return false
	}
	if vc.getInputDraftFn != nil {
		return strings.TrimSpace(vc.getInputDraftFn(convID, wtPID).Text) != ""
	}
	if vc.mgr != nil && vc.mgr.drafts != nil {
		return vc.mgr.drafts.HasNonEmpty(convID, wtPID)
	}
	return false
}

func (vc *voiceConciergeManager) getPendingAuthForWT(wtPID uint32) *PendingAuthPrompt {
	if vc == nil || wtPID == 0 {
		return nil
	}
	if vc.authPromptGetFn != nil {
		return vc.authPromptGetFn(wtPID)
	}
	if vc.mgr != nil && vc.mgr.authPrompts != nil {
		return vc.mgr.authPrompts.GetForWT(wtPID)
	}
	return nil
}

func (vc *voiceConciergeManager) hasPendingAuthReadOnly(wtPID uint32, tabFallback bool) bool {
	if vc != nil && wtPID != 0 {
		if vc.authPromptGetFn != nil {
			return vc.authPromptGetFn(wtPID) != nil
		}
		if vc.mgr != nil && vc.mgr.authPrompts != nil {
			return vc.mgr.authPrompts.GetForWT(wtPID) != nil
		}
	}
	return tabFallback
}

func (vc *voiceConciergeManager) pendingQueueCountReadOnly(convID string, wtPID uint32, tabFallback int) int {
	if vc != nil && vc.mgr != nil && vc.mgr.queues != nil {
		return vc.mgr.queues.CountReadOnly(convID, wtPID)
	}
	return tabFallback
}

// marshalFocusSnapshotWithBudget serializes the focus snapshot JSON while strictly enforcing
// len(out) <= maxBytes (2200B UTF-8) by progressively compacting and trimming lower-priority
// sections while preserving truncation metadata so the LLM never assumes omitted sessions are inactive:
// compact other_active_sessions -> trim recent_turns(80r) -> trim other_active_sessions (with
// other_active_sessions_total/truncated) -> recent_turns -> pending_items -> brief arrays.
func marshalFocusSnapshotWithBudget(
	sessionObj map[string]any,
	queueObj map[string]any,
	recent []map[string]any,
	others []map[string]any,
	totalOthers int,
	maxBytes int,
) string {
	if maxBytes <= 0 {
		maxBytes = voiceFocusSnapshotMaxBytes
	}
	if totalOthers < len(others) {
		totalOthers = len(others)
	}
	build := func(r []map[string]any, o []map[string]any, includeTruncMeta bool) string {
		payload := map[string]any{
			"session":      sessionObj,
			"queue_status": queueObj,
		}
		if len(r) > 0 {
			payload["recent_turns"] = r
		}
		if len(o) > 0 {
			payload["other_active_sessions"] = o
		}
		if includeTruncMeta && totalOthers > len(o) {
			payload["other_active_sessions_total"] = totalOthers
			payload["other_active_sessions_truncated"] = true
		}
		return marshalToolJSON(payload)
	}

	out := build(recent, others, true)
	if len(out) <= maxBytes {
		return out
	}

	// 1a. Compact other_active_sessions entries (keep core identity & state) before dropping any tab.
	compactOthers := make([]map[string]any, 0, len(others))
	for _, it := range others {
		cp := map[string]any{
			"wt_pid":     it["wt_pid"],
			"short_code": it["short_code"],
			"run_state":  it["run_state"],
		}
		aliasStr, _ := it["alias"].(string)
		titleStr, _ := it["title"].(string)
		if aliasStr != "" {
			cp["alias"] = truncateRunes(aliasStr, 16)
		}
		if titleStr != "" {
			cp["title"] = truncateRunes(titleStr, 20)
		}
		if aliasStr == "" && titleStr == "" {
			if roleStr, _ := it["role"].(string); roleStr != "" {
				cp["role"] = truncateRunes(roleStr, 12)
			}
		}
		if bk, _ := it["busy_kind"].(string); bk != "" && bk != stateIdle && bk != "main_busy" {
			cp["busy_kind"] = bk
		}
		compactOthers = append(compactOthers, cp)
	}
	if len(compactOthers) > 0 {
		out = build(recent, compactOthers, true)
		if len(out) <= maxBytes {
			return out
		}
	}

	// 1b. Lightly trim recent_turns to 80 runes before dropping other_active_sessions so multi-tab hosts stay visible.
	curRecent := make([]map[string]any, len(recent))
	for i := range recent {
		cp := make(map[string]any, len(recent[i]))
		for k, v := range recent[i] {
			cp[k] = v
		}
		if c, ok := cp["content"].(string); ok {
			cp["content"] = truncateRunes(c, 80)
		}
		curRecent[i] = cp
	}
	curOthers := compactOthers
	if len(curRecent) > 0 {
		out = build(curRecent, curOthers, true)
		if len(out) <= maxBytes {
			return out
		}
	}

	// 1c. Progressively trim other_active_sessions while emitting total/truncated metadata.
	for _, capN := range []int{8, 6, 3, 1, 0} {
		if len(curOthers) > capN {
			curOthers = curOthers[:capN]
			out = build(curRecent, curOthers, true)
			if len(out) <= maxBytes {
				return out
			}
		}
	}

	// 2. Progressively trim recent_turns content runes and count.
	for i := range curRecent {
		if c, ok := curRecent[i]["content"].(string); ok {
			curRecent[i]["content"] = truncateRunes(c, 40)
		}
	}
	out = build(curRecent, curOthers, true)
	if len(out) <= maxBytes {
		return out
	}
	if len(curRecent) > 1 {
		curRecent = curRecent[len(curRecent)-1:]
		out = build(curRecent, curOthers, true)
		if len(out) <= maxBytes {
			return out
		}
	}
	curRecent = nil
	out = build(curRecent, curOthers, true)
	if len(out) <= maxBytes {
		return out
	}

	// 3. Trim queue pending_items & brief lists while preserving session + busy_breakdown core.
	if items, ok := queueObj["pending_items"].([]QueueStatusItem); ok && len(items) > 0 {
		for _, capN := range []int{2, 0} {
			if len(items) > capN {
				queueObj["pending_items"] = items[:capN]
				out = build(nil, nil, true)
				if len(out) <= maxBytes {
					return out
				}
			}
		}
	}
	delete(sessionObj, "active_tasks_brief")
	delete(sessionObj, "active_timers_brief")
	if t, ok := sessionObj["title"].(string); ok {
		sessionObj["title"] = truncateRunes(t, 28)
	}
	out = build(nil, nil, true)
	if len(out) <= maxBytes {
		return out
	}
	// Final safeguard: drop in_progress summary if extraordinarily verbose.
	delete(queueObj, "in_progress")
	out = build(nil, nil, true)
	if len(out) <= maxBytes {
		return out
	}
	return build(nil, nil, false)
}

// patchFocusSnapshotLiveFields overlays live O(1) volatile fields (has_pending_auth_prompt,
// has_draft, pending_queue_count) onto a cached snapshot JSON without recomputing tabs/transcripts.
func patchFocusSnapshotLiveFields(
	cachedJSON string,
	hasAuth bool,
	hasDraft bool,
	pendingQueueCount int,
) string {
	var doc map[string]any
	if err := json.Unmarshal([]byte(cachedJSON), &doc); err != nil || doc == nil {
		return cachedJSON
	}
	if sess, ok := doc["session"].(map[string]any); ok {
		sess["has_draft"] = hasDraft
		sess["pending_queue_count"] = pendingQueueCount
		if bd, ok := sess["busy_breakdown"].(map[string]any); ok {
			bd["has_pending_auth_prompt"] = hasAuth
			if hasAuth {
				sess["busy_kind"] = stateNeedsReview
				sess["effective_run_state"] = stateNeedsReview
				sess["run_state"] = stateNeedsReview
				bd["summary_cn"] = "主会话正等待权限或认证确认"
			}
		}
	}
	if qs, ok := doc["queue_status"].(map[string]any); ok {
		qs["pending_count"] = pendingQueueCount
		if pendingQueueCount == 0 {
			qs["pending_items"] = []any{}
		}
	}
	out := marshalToolJSON(doc)
	if len(out) <= voiceFocusSnapshotMaxBytes {
		return out
	}
	// Trim lower-priority sections if live patch pushed bytes over 2200,
	// following the same progressive degradation chain as marshalFocusSnapshotWithBudget
	// so truncation metadata survives wherever possible and len(out) stays <= maxBytes.
	if rawOthers, ok := doc["other_active_sessions"].([]any); ok && len(rawOthers) > 0 {
		if _, hasTotal := doc["other_active_sessions_total"]; !hasTotal {
			doc["other_active_sessions_total"] = len(rawOthers)
		}
		doc["other_active_sessions_truncated"] = true
	}
	delete(doc, "other_active_sessions")
	out = marshalToolJSON(doc)
	if len(out) <= voiceFocusSnapshotMaxBytes {
		return out
	}
	delete(doc, "recent_turns")
	out = marshalToolJSON(doc)
	if len(out) <= voiceFocusSnapshotMaxBytes {
		return out
	}
	if qs, ok := doc["queue_status"].(map[string]any); ok {
		delete(qs, "pending_items")
		out = marshalToolJSON(doc)
		if len(out) <= voiceFocusSnapshotMaxBytes {
			return out
		}
	}
	if sess, ok := doc["session"].(map[string]any); ok {
		delete(sess, "active_tasks_brief")
		delete(sess, "active_timers_brief")
		if tl, ok := sess["title"].(string); ok {
			sess["title"] = truncateRunes(tl, 28)
		}
		out = marshalToolJSON(doc)
		if len(out) <= voiceFocusSnapshotMaxBytes {
			return out
		}
	}
	if qs, ok := doc["queue_status"].(map[string]any); ok {
		delete(qs, "in_progress")
		out = marshalToolJSON(doc)
		if len(out) <= voiceFocusSnapshotMaxBytes {
			return out
		}
	}
	delete(doc, "other_active_sessions_total")
	delete(doc, "other_active_sessions_truncated")
	return marshalToolJSON(doc)
}

// ============================================================================
// Unified Target Session Resolution
// ============================================================================

func (vc *voiceConciergeManager) resolveVoiceTargetTab(
	ctx context.Context,
	wtPID uint32,
	targetSession string,
) (AgyTabSummary, []AgyTabSummary, string) {
	meta := voiceTurnMetaFromContext(ctx)
	tabs := vc.listActiveTabs()
	tab, found, resolveErr := vc.resolveTargetTab(tabs, wtPID, targetSession, meta.FocusWTPID, meta.UserText, false)
	if !found {
		tabs = vc.listActiveTabsFresh()
		tab, found, resolveErr = vc.resolveTargetTab(tabs, wtPID, targetSession, meta.FocusWTPID, meta.UserText, false)
	}
	if resolveErr != "" {
		return AgyTabSummary{}, tabs, resolveErr
	}
	if !found {
		if wtPID > 0 {
			return AgyTabSummary{}, tabs, fmt.Sprintf("未找到 wt_pid=%d 的活跃会话", wtPID)
		}
		return AgyTabSummary{}, tabs, "未找到目标活跃会话"
	}
	return tab, tabs, ""
}

// ============================================================================
// Tool: inspect_session_state (4-in-1 + builds)
// ============================================================================

type voiceInspectSessionStateArgs struct {
	TargetSession  string   `json:"target_session,omitempty"`
	WTPID          uint32   `json:"wt_pid,omitempty"`
	Sections       []string `json:"sections,omitempty"`
	AllSessions    bool     `json:"all_sessions,omitempty"`
	QueueItemIndex *int     `json:"queue_item_index,omitempty"`
}

func normalizeInspectSections(raw []string) map[string]bool {
	allowed := map[string]bool{
		"activity": true,
		"queue":    true,
		"drafts":   true,
		"collab":   true,
		"builds":   true,
	}
	out := make(map[string]bool)
	for _, s := range raw {
		k := strings.ToLower(strings.TrimSpace(s))
		if allowed[k] {
			out[k] = true
		}
	}
	if len(out) == 0 {
		out["activity"] = true
		out["queue"] = true
		out["drafts"] = true
	}
	return out
}

func (vc *voiceConciergeManager) buildInspectBuildsSection(ctx context.Context) map[string]any {
	var extBuilds []ExternalBuildStatus
	fromCache := false
	if vc.mgr != nil && vc.mgr.telemetry != nil {
		extBuilds, fromCache = vc.mgr.telemetry.getExternalBuildStatusesSWR(ctx, voiceBuildColdTimeout)
	}
	scrubbedExt := make([]ExternalBuildStatus, 0, len(extBuilds))
	for _, eb := range extBuilds {
		scrubbedExt = append(scrubbedExt, ExternalBuildStatus{
			Name:   eb.Name,
			Status: eb.Status,
			Output: truncateRunes(scrubVoiceToolOutput(eb.Output), 800),
		})
	}
	localProcs := detectLocalBuildProcs()
	if len(localProcs) > 8 {
		localProcs = localProcs[:8]
	}
	return map[string]any{
		"from_cache":        fromCache,
		"external_builds":   scrubbedExt,
		"local_build_procs": localProcs,
	}
}

func scrubStringSlice(in []string, maxRunes int) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		cleaned := truncateRunes(scrubVoiceToolOutput(s), maxRunes)
		if cleaned != "" {
			out = append(out, cleaned)
		}
	}
	return out
}

func (vc *voiceConciergeManager) buildInspectCollabSection(allTabs []AgyTabSummary, targetConvID string) map[string]any {
	res := map[string]any{}
	if vc.mgr != nil && vc.mgr.teams != nil {
		teamByConv := vc.mgr.teams.ComputeTeams(allTabs, vc.now())
		if targetConvID != "" {
			if ti := teamByConv[targetConvID]; ti != nil {
				res["target_team"] = map[string]any{
					"team_id":      ti.TeamID,
					"member_count": ti.MemberCount,
					"summary_text": scrubVoiceToolOutput(ti.SummaryText),
					"peer_labels":  scrubStringSlice(ti.PeerLabels, 48),
				}
			}
		}
		seenTeams := make(map[string]bool)
		var squads []map[string]any
		for _, ti := range teamByConv {
			if ti == nil || seenTeams[ti.TeamID] {
				continue
			}
			seenTeams[ti.TeamID] = true
			squads = append(squads, map[string]any{
				"team_id":      ti.TeamID,
				"member_count": ti.MemberCount,
				"summary_text": scrubVoiceToolOutput(ti.SummaryText),
				"peer_labels":  scrubStringSlice(ti.PeerLabels, 48),
			})
			if len(squads) >= 8 {
				break
			}
		}
		sort.Slice(squads, func(i, j int) bool {
			return fmt.Sprint(squads[i]["team_id"]) < fmt.Sprint(squads[j]["team_id"])
		})
		res["teams"] = squads
	}
	if vc.mgr != nil && vc.mgr.peerState != nil {
		reqs := vc.mgr.peerState.List(true)
		if len(reqs) > 12 {
			reqs = reqs[:12]
		}
		items := make([]map[string]any, 0, len(reqs))
		for _, r := range reqs {
			items = append(items, map[string]any{
				"req_id":        r.ReqID,
				"state":         r.State,
				"last_kind":     r.LastKind,
				"source_short":  shortSessionCode(r.SourceConv),
				"target_short":  shortSessionCode(r.TargetConv),
				"target_pid":    r.TargetPID,
				"updated_at_ms": r.UpdatedAtMs,
			})
		}
		res["active_peer_reqs"] = items
	}
	return res
}

func (vc *voiceConciergeManager) toolInspectSessionState(
	ctx context.Context,
	voiceSessionID string,
	args voiceInspectSessionStateArgs,
) string {
	sections := normalizeInspectSections(args.Sections)

	// Minimal-exposure mode across all active sessions: NEVER return full draft/queue text.
	if args.AllSessions {
		tabs := vc.listActiveTabs()
		if len(tabs) == 0 {
			tabs = vc.listActiveTabsFresh()
		}
		type minSessionSummary struct {
			WTPID                uint32 `json:"wt_pid"`
			ShortCode            string `json:"short_code"`
			Alias                string `json:"alias,omitempty"`
			Role                 string `json:"role,omitempty"`
			ProjectDir           string `json:"project_dir,omitempty"`
			EffectiveRunState    string `json:"effective_run_state"`
			MainRunState         string `json:"main_run_state"`
			BusyKind             string `json:"busy_kind"`
			RunningSubagents     int    `json:"running_subagents"`
			RunningBgTasks       int    `json:"running_bg_tasks"`
			WaitingTimers        int    `json:"waiting_timers"`
			HasPendingAuthPrompt bool   `json:"has_pending_auth_prompt"`
			HasDraft             bool   `json:"has_draft"`
			DraftChars           int    `json:"draft_chars"`
			PendingCount         int    `json:"pending_count"`
			FirstQueueTitle      string `json:"first_queue_title,omitempty"`
		}
		summaries := make([]minSessionSummary, 0, minInt(len(tabs), 16))
		for _, t := range tabs {
			if len(summaries) >= 16 {
				break
			}
			hasAuth := vc.hasPendingAuthReadOnly(t.WTPID, t.HasPendingAuth)
			draft := vc.getInputDraftReadOnly(t.ConversationID, t.WTPID)
			draftTrim := strings.TrimSpace(draft.Text)
			hasDraft := draftTrim != ""
			draftChars := utf8.RuneCountInString(draftTrim)

			pendingCount := t.PendingQueueCount
			firstQTitle := ""
			if vc.mgr != nil && vc.mgr.queues != nil {
				rawQ := vc.mgr.queues.ListReadOnly(t.ConversationID, t.WTPID)
				pendingCount = len(rawQ)
				if len(rawQ) > 0 {
					firstQTitle = truncateRunes(scrubVoiceToolOutput(summarizeQueuePromptText(rawQ[0].Text, 40)), 40)
				}
			}
			roleName := ""
			if t.Role != nil {
				roleName = truncateRunes(scrubVoiceToolOutput(strings.TrimSpace(t.Role.Name)), 32)
			}
			summaries = append(summaries, minSessionSummary{
				WTPID:                t.WTPID,
				ShortCode:            voiceShortCode(t.ConversationID, t.WTPID),
				Alias:                truncateRunes(scrubVoiceToolOutput(strings.TrimSpace(t.Alias)), 32),
				Role:                 roleName,
				ProjectDir:           filepath.Base(strings.TrimSpace(t.Cwd)),
				EffectiveRunState:    normalizeVoiceFiveState(t.RunState),
				MainRunState:         effectiveMainRunState(t),
				BusyKind:             computeVoiceBusyKind(t, hasAuth),
				RunningSubagents:     t.RunningSubagents,
				RunningBgTasks:       t.RunningTasks,
				WaitingTimers:        t.WaitingTimers,
				HasPendingAuthPrompt: hasAuth,
				HasDraft:             hasDraft,
				DraftChars:           draftChars,
				PendingCount:         pendingCount,
				FirstQueueTitle:      firstQTitle,
			})
		}
		out := map[string]any{
			"all_sessions": true,
			"count":        len(summaries),
			"sessions":     summaries,
			"hint":         "all_sessions 模式仅返回最小元信息摘要；如需读取草稿或队列原文，请指定单个 target_session 或 wt_pid。",
		}
		if sections["collab"] {
			out["collab"] = vc.buildInspectCollabSection(tabs, "")
		}
		if sections["builds"] {
			out["builds"] = vc.buildInspectBuildsSection(ctx)
		}
		return marshalToolJSON(out)
	}

	tab, allTabs, errMsg := vc.resolveVoiceTargetTab(ctx, args.WTPID, args.TargetSession)
	if errMsg != "" {
		return marshalToolJSON(map[string]any{"error": errMsg})
	}

	hasAuth := vc.hasPendingAuthReadOnly(tab.WTPID, tab.HasPendingAuth)
	out := map[string]any{
		"wt_pid":          tab.WTPID,
		"short_code":      voiceShortCode(tab.ConversationID, tab.WTPID),
		"alias":           truncateRunes(scrubVoiceToolOutput(strings.TrimSpace(tab.Alias)), 32),
		"provider":        tab.Provider,
		"title":           truncateRunes(scrubVoiceToolOutput(tab.Title), 80),
		"project_dir":     filepath.Base(strings.TrimSpace(tab.Cwd)),
		"conversation_id": tab.ConversationID,
	}

	var transcriptItems []AgyChatItem
	if (sections["activity"] || sections["queue"]) && tab.ConversationID != "" {
		if parsed, err := vc.getTranscript(tab.ConversationID); err == nil {
			transcriptItems = parsed.items
		}
	}

	if sections["activity"] {
		hasPendingQ := findPendingQuestion(transcriptItems) != nil
		bd := buildVoiceBusyBreakdown(tab, hasAuth, hasPendingQ)
		act := map[string]any{
			"effective_run_state": normalizeVoiceFiveState(tab.RunState),
			"main_run_state":      effectiveMainRunState(tab),
			"busy_kind":           computeVoiceBusyKind(tab, hasAuth),
			"state_reason":        truncateRunes(scrubVoiceToolOutput(strings.TrimSpace(tab.StateReason)), 80),
			"busy_breakdown":      bd,
		}

		// Subagents: strictly read rootMeta.subOrder (<=6); non-agy marks subagent_telemetry_supported=false.
		isAgy := isAgyFamilyProvider(tab.Provider)
		act["subagent_telemetry_supported"] = isAgy
		if isAgy && vc.mgr != nil && vc.mgr.telemetry != nil && isValidConvID(tab.ConversationID) {
			subs, _ := vc.mgr.telemetry.getDirectSubagentsFromMeta(tab.ConversationID, 6)
			for i := range subs {
				subs[i].Role = truncateRunes(scrubVoiceToolOutput(subs[i].Role), 48)
				subs[i].Preview = truncateRunes(scrubVoiceToolOutput(subs[i].Preview), 120)
			}
			act["subagents"] = subs
		} else {
			act["subagents"] = []voiceSubagentSnapshot{}
		}

		// Background tasks (<=6, scrubbed) & timers (<=6, scrubbed) & context percent.
		var bgTaskList []map[string]any
		var timerList []map[string]any
		if vc.mgr != nil && vc.mgr.telemetry != nil && isValidConvID(tab.ConversationID) {
			ctxStats, bgTasks, _ := vc.mgr.telemetry.getFullForConversation(tab.ConversationID)
			if ctxStats.ContextLimit > 0 {
				pct := int(ctxStats.ContextPercent + 0.5)
				if pct < 0 {
					pct = 0
				}
				if pct > 100 {
					pct = 100
				}
				act["context_percent"] = pct
			}
			if strings.TrimSpace(ctxStats.Model) != "" {
				act["model"] = truncateRunes(scrubVoiceToolOutput(ctxStats.Model), 64)
			}
			for _, t := range bgTasks {
				if t.IsTimer {
					if t.Status == stateRunning && len(timerList) < 6 {
						timerList = append(timerList, map[string]any{
							"task_id":          t.TaskID,
							"description":      truncateRunes(scrubVoiceToolOutput(t.Description), 80),
							"duration_seconds": t.DurationSeconds,
							"cron_expression":  t.CronExpression,
							"fire_at":          t.FireAt,
						})
					}
					continue
				}
				if len(bgTaskList) >= 6 {
					continue
				}
				item := map[string]any{
					"task_id":     t.TaskID,
					"kind":        t.Kind,
					"label":       t.Label,
					"status":      t.Status,
					"is_daemon":   t.IsDaemon,
					"description": truncateRunes(scrubVoiceToolOutput(t.Description), 100),
					"stage":       truncateRunes(scrubVoiceToolOutput(t.Stage), 120),
					"duration":    t.Duration,
				}
				if t.ExitCode != nil {
					item["exit_code"] = *t.ExitCode
				}
				bgTaskList = append(bgTaskList, item)
			}
		} else {
			for i, t := range tab.ActiveTasks {
				if i >= 6 {
					break
				}
				bgTaskList = append(bgTaskList, map[string]any{
					"task_id":     t.TaskID,
					"kind":        t.Kind,
					"label":       t.Label,
					"status":      stateRunning,
					"description": truncateRunes(scrubVoiceToolOutput(t.Description), 100),
					"stage":       truncateRunes(scrubVoiceToolOutput(t.Stage), 120),
				})
			}
			for i, tm := range tab.ActiveTimers {
				if i >= 6 {
					break
				}
				timerList = append(timerList, map[string]any{
					"task_id":          tm.TaskID,
					"description":      truncateRunes(scrubVoiceToolOutput(tm.Description), 80),
					"duration_seconds": tm.DurationSeconds,
					"cron_expression":  tm.CronExpression,
					"fire_at":          tm.FireAt,
				})
			}
		}
		if len(bgTaskList) > 0 {
			act["bg_tasks"] = bgTaskList
		}
		if len(timerList) > 0 {
			act["timers"] = timerList
		}

		// Stuck pending auth prompt (scrubbed, no secrets/KeySteps).
		if ap := vc.getPendingAuthForWT(tab.WTPID); ap != nil {
			act["auth_prompt"] = map[string]any{
				"prompt_id":        ap.PromptID,
				"kind":             ap.Kind,
				"title":            truncateRunes(scrubVoiceToolOutput(ap.Title), 100),
				"source_hint":      truncateRunes(scrubVoiceToolOutput(ap.SourceHint), 100),
				"process_name":     truncateRunes(scrubVoiceToolOutput(ap.ProcessName), 40),
				"voice_approvable": vc.isAuthPromptVoiceApprovable(tab.WTPID, ap, isVoicePublicWebGatewayContext(ctx)),
				"options":          buildScrubbedAuthOptionSummaries(ap.Options),
			}
		}
		if pq := findPendingQuestion(transcriptItems); pq != nil && len(pq.Questions) > 0 {
			act["pending_question"] = buildPendingQuestionSummary(tab.ConversationID, pq)
		}

		// Role: SessionRoleSummary + truncated extra_constraints (<=160 runes), NEVER full role.Prompt!
		roleSum := tab.Role
		var extraConstraints string
		if vc.mgr != nil && vc.mgr.roles != nil {
			if fullRole, ok := vc.mgr.roles.Get(tab.ConversationID, tab.WTPID); ok {
				s := summarizeSessionRole(fullRole)
				roleSum = &s
				extraConstraints = truncateRunes(scrubVoiceToolOutput(strings.TrimSpace(fullRole.ExtraConstraints)), 160)
			}
		}
		if roleSum != nil {
			roleCopy := *roleSum
			roleCopy.Name = truncateRunes(scrubVoiceToolOutput(roleCopy.Name), 48)
			roleCopy.Badge = truncateRunes(scrubVoiceToolOutput(roleCopy.Badge), 24)
			act["role"] = &roleCopy
		}
		if extraConstraints != "" {
			act["extra_constraints"] = extraConstraints
		}
		out["activity"] = act
	}

	if sections["queue"] {
		var qStatus SessionQueueStatus
		var rawItems []ServerQueuedPrompt
		if vc.mgr != nil && vc.mgr.queues != nil {
			rawItems = vc.mgr.queues.ListReadOnly(tab.ConversationID, tab.WTPID)
			qStatus = vc.mgr.queues.BuildStatusReadOnly(tab.ConversationID, tab.WTPID, tab.RunState, tab.StateReason, transcriptItems)
		} else {
			qStatus = SessionQueueStatus{
				RunState:     normalizeVoiceFiveState(tab.RunState),
				StateReason:  strings.TrimSpace(tab.StateReason),
				PendingItems: []QueueStatusItem{},
			}
		}
		const maxToolPending = 10
		if qStatus.InProgress != nil {
			cp := *qStatus.InProgress
			cp.Summary = truncateRunes(scrubVoiceToolOutput(cleanSpokenText(cp.Summary)), 80)
			qStatus.InProgress = &cp
		}
		qStatus.TotalPendingCount = len(qStatus.PendingItems)
		if len(qStatus.PendingItems) > maxToolPending {
			qStatus.PendingItems = append([]QueueStatusItem(nil), qStatus.PendingItems[:maxToolPending]...)
			qStatus.Truncated = true
		} else {
			qStatus.PendingItems = append([]QueueStatusItem(nil), qStatus.PendingItems...)
		}
		for i := range qStatus.PendingItems {
			qStatus.PendingItems[i].Summary = truncateRunes(scrubVoiceToolOutput(cleanSpokenText(qStatus.PendingItems[i].Summary)), 80)
		}
		qMap := map[string]any{
			"run_state":           qStatus.RunState,
			"state_reason":        scrubVoiceToolOutput(qStatus.StateReason),
			"pending_count":       qStatus.PendingCount,
			"total_pending_count": qStatus.TotalPendingCount,
			"truncated":           qStatus.Truncated,
			"in_progress":         qStatus.InProgress,
			"pending_items":       qStatus.PendingItems,
		}
		if args.QueueItemIndex != nil {
			idx := *args.QueueItemIndex
			if idx >= 1 && idx <= len(rawItems) {
				rawIt := rawItems[idx-1]
				fullText := scrubVoiceToolOutput(strings.TrimSpace(rawIt.Text))
				trunc := utf8.RuneCountInString(fullText) > 1200
				qMap["queue_item_detail"] = map[string]any{
					"position":     idx,
					"id":           rawIt.ID,
					"submitted_at": rawIt.CreatedAt,
					"truncated":    trunc,
					"text":         truncateRunes(fullText, 1200),
				}
			} else {
				qMap["queue_item_error"] = fmt.Sprintf("queue_item_index=%d 超出当前队列范围（1..%d）", idx, len(rawItems))
			}
		}
		out["queue"] = qMap
	}

	if sections["drafts"] {
		d := vc.getInputDraftReadOnly(tab.ConversationID, tab.WTPID)
		rawDraft := strings.TrimSpace(d.Text)
		scrubbedDraft := scrubVoiceToolOutput(rawDraft)
		draftTrunc := utf8.RuneCountInString(scrubbedDraft) > 2400
		draftObj := map[string]any{
			"has_draft":     rawDraft != "",
			"updated_at_ms": d.UpdatedAt,
			"truncated":     draftTrunc,
			"text":          truncateRunes(scrubbedDraft, 2400),
		}
		if voiceSessionID != "" {
			if pd := vc.peekLatestActiveDispatchForSession(voiceSessionID, tab.WTPID); pd != nil && pd.TargetWTPID == tab.WTPID {
				draftObj["pending_voice_draft"] = map[string]any{
					"dispatch_id": pd.DispatchID,
					"summary":     truncateRunes(scrubVoiceToolOutput(pd.Summary), 160),
					"prompt":      truncateRunes(scrubVoiceToolOutput(pd.Prompt), 1200),
				}
			}
		}
		out["drafts"] = draftObj
	}

	if sections["collab"] {
		out["collab"] = vc.buildInspectCollabSection(allTabs, tab.ConversationID)
	}

	if sections["builds"] {
		out["builds"] = vc.buildInspectBuildsSection(ctx)
	}

	return marshalToolJSON(out)
}

// ============================================================================
// Tool: read_session_conversation (2-in-1: recent with before_seq + search)
// ============================================================================

type voiceReadConversationArgs struct {
	TargetSession string `json:"target_session,omitempty"`
	WTPID         uint32 `json:"wt_pid,omitempty"`
	Mode          string `json:"mode,omitempty"`          // "recent" | "search"
	BeforeSeq     int    `json:"before_seq,omitempty"`    // monotonic cursor
	Turns         int    `json:"turns,omitempty"`         // default 10, max 20
	IncludeTools  bool   `json:"include_tools,omitempty"` // include failed tool summaries
	Query         string `json:"query,omitempty"`         // search query
	Scope         string `json:"scope,omitempty"`         // "focus" | "same_repo" | "all"
}

func (vc *voiceConciergeManager) toolReadSessionConversation(ctx context.Context, args voiceReadConversationArgs) string {
	return vc.toolReadSessionConversationWithTurnState(ctx, "", args, nil)
}

func (vc *voiceConciergeManager) toolReadSessionConversationWithTurnState(
	ctx context.Context,
	voiceSessionID string,
	args voiceReadConversationArgs,
	turnActions *voiceTurnActionState,
) string {
	mode := strings.ToLower(strings.TrimSpace(args.Mode))
	if mode == "" {
		if strings.TrimSpace(args.Query) != "" {
			mode = "search"
		} else {
			mode = "recent"
		}
	}

	switch mode {
	case "recent":
		return vc.toolReadSessionConversationRecent(ctx, voiceSessionID, args, turnActions)
	case "search":
		return vc.toolReadSessionConversationSearch(ctx, args)
	default:
		return marshalToolJSON(map[string]any{"error": "mode 仅支持 recent 或 search"})
	}
}

func (vc *voiceConciergeManager) toolReadSessionConversationRecent(
	ctx context.Context,
	voiceSessionID string,
	args voiceReadConversationArgs,
	turnActions *voiceTurnActionState,
) string {
	tab, _, errMsg := vc.resolveVoiceTargetTab(ctx, args.WTPID, args.TargetSession)
	if errMsg != "" {
		return marshalToolJSON(map[string]any{"error": errMsg})
	}
	turns := args.Turns
	if turns <= 0 {
		turns = 10
	}
	if turns > 20 {
		turns = 20
	}

	type errToolBrief struct {
		Name          string `json:"name"`
		Status        string `json:"status"`
		ExitCode      *int   `json:"exit_code,omitempty"`
		Summary       string `json:"summary,omitempty"`
		OutputPreview string `json:"output_preview,omitempty"`
	}
	type convTurnItem struct {
		Seq       int            `json:"seq"`
		Role      string         `json:"role"`
		Status    string         `json:"status,omitempty"`
		Content   string         `json:"content,omitempty"`
		Tools     []errToolBrief `json:"error_tools,omitempty"`
		Questions []AgyQuestion  `json:"questions,omitempty"`
	}

	var parsedItems []AgyChatItem
	var latestItem AgyChatItem
	latestIdx := -1
	latestKey := ""
	parsedRunState := ""
	if tab.ConversationID != "" {
		if parsed, err := vc.getTranscript(tab.ConversationID); err == nil {
			parsedItems = parsed.items
			parsedRunState = parsed.runState
			latestItem, latestIdx = latestCompletedAssistantItemIndex(parsedItems)
			if latestIdx >= 0 {
				latestKey = buildMainReplyMessageKey(tab.ConversationID, latestItem)
			}
		}
	}

	// Filter relevant items while preserving monotonic Seq ordering for sliceChatItems pagination.
	filtered := make([]AgyChatItem, 0, len(parsedItems))
	for _, it := range parsedItems {
		switch it.Role {
		case "user", "assistant":
			filtered = append(filtered, it)
		case "tool":
			if !args.IncludeTools {
				continue
			}
			hasFailed := false
			for _, t := range it.Tools {
				if t.Status == "error" || (t.ExitCode != nil && *t.ExitCode != 0) {
					hasFailed = true
					break
				}
			}
			if hasFailed {
				filtered = append(filtered, it)
			}
		}
	}

	sliced, hasMore := sliceChatItems(filtered, args.BeforeSeq, turns)
	outItems := make([]convTurnItem, 0, len(sliced))
	latestOutIdx := -1
	for _, it := range sliced {
		var entry convTurnItem
		entry.Seq = it.Seq
		entry.Role = it.Role
		entry.Status = it.Status
		if it.Role == "user" || it.Role == "assistant" {
			raw := it.Content
			if it.Role == "user" {
				if stripped, ok := stripLeadingVoiceDirective(raw); ok {
					raw = stripped
				}
			}
			entry.Content = truncateRunes(scrubVoiceToolOutput(cleanSpokenText(raw)), 380)
			if len(it.Questions) > 0 {
				qs := make([]AgyQuestion, 0, len(it.Questions))
				for _, q := range it.Questions {
					opts := make([]string, 0, len(q.Options))
					for _, o := range q.Options {
						opts = append(opts, truncateRunes(scrubVoiceToolOutput(o), 60))
					}
					qs = append(qs, AgyQuestion{
						Question:      truncateRunes(scrubVoiceToolOutput(q.Question), 160),
						IsMultiSelect: q.IsMultiSelect,
						Options:       opts,
					})
				}
				entry.Questions = qs
			}
			if entry.Content == "" && len(entry.Questions) == 0 {
				continue
			}
		} else if it.Role == "tool" {
			for _, t := range it.Tools {
				if t.Status != "error" && (t.ExitCode == nil || *t.ExitCode == 0) {
					continue
				}
				entry.Tools = append(entry.Tools, errToolBrief{
					Name:          t.Name,
					Status:        t.Status,
					ExitCode:      t.ExitCode,
					Summary:       truncateRunes(scrubVoiceToolOutput(t.Summary), 120),
					OutputPreview: truncateRunes(scrubVoiceToolOutput(t.OutputPreview), 200),
				})
				if len(entry.Tools) >= 3 {
					break
				}
			}
			if len(entry.Tools) == 0 {
				continue
			}
		}
		outItems = append(outItems, entry)
		if latestIdx >= 0 && latestKey != "" && it.Role == "assistant" &&
			it.Status == latestItem.Status &&
			buildMainReplyMessageKey(tab.ConversationID, it) == latestKey {
			latestOutIdx = len(outItems) - 1
		}
	}

	// Always surface unanswered ask_question options (with question_hash) so the user can answer by voice.
	var pendingQuestions []AgyQuestion
	var pendingQuestionHash string
	if pq := findPendingQuestion(parsedItems); pq != nil && len(pq.Questions) > 0 {
		pendingQuestionHash = computeQuestionHash(tab.ConversationID, pq)
		for _, q := range pq.Questions {
			opts := make([]string, 0, len(q.Options))
			for _, o := range q.Options {
				opts = append(opts, truncateRunes(scrubVoiceToolOutput(o), 60))
			}
			pendingQuestions = append(pendingQuestions, AgyQuestion{
				Question:      truncateRunes(scrubVoiceToolOutput(q.Question), 160),
				IsMultiSelect: q.IsMultiSelect,
				Options:       opts,
			})
		}
	}

	// Enforce strict <= 6KB JSON output budget by dropping oldest items first if needed.
	truncated := false
	buildPayload := func(items []convTurnItem) string {
		nextCursor := 0
		if len(items) > 0 {
			nextCursor = items[0].Seq
		}
		doc := map[string]any{
			"mode":            "recent",
			"wt_pid":          tab.WTPID,
			"short_code":      voiceShortCode(tab.ConversationID, tab.WTPID),
			"title":           truncateRunes(scrubVoiceToolOutput(tab.Title), 80),
			"run_state":       normalizeVoiceFiveState(tab.RunState),
			"main_run_state":  effectiveMainRunState(tab),
			"has_more":        hasMore || truncated,
			"next_before_seq": nextCursor,
			"truncated":       truncated,
			"items":           items,
		}
		if len(pendingQuestions) > 0 {
			doc["pending_questions"] = pendingQuestions
			doc["question_hash"] = pendingQuestionHash
		}
		return marshalToolJSON(doc)
	}

	resJSON := buildPayload(outItems)
	for len(resJSON) > voiceReadConvMaxBytes && len(outItems) > 1 {
		outItems = outItems[1:]
		latestOutIdx--
		truncated = true
		resJSON = buildPayload(outItems)
	}
	if len(resJSON) > voiceReadConvMaxBytes && len(outItems) == 1 {
		outItems[0].Content = truncateRunes(outItems[0].Content, 160)
		truncated = true
		resJSON = buildPayload(outItems)
	}
	if args.BeforeSeq == 0 && latestIdx >= 0 && latestOutIdx >= 0 && normalizeVoiceFiveState(parsedRunState) != stateRunning {
		vc.recordPendingReplyWatermark(turnActions, voiceSessionID, tab, latestItem)
	}
	return resJSON
}

func (vc *voiceConciergeManager) toolReadSessionConversationSearch(ctx context.Context, args voiceReadConversationArgs) string {
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return marshalToolJSON(map[string]any{"error": "mode=search 需要提供 query 关键词"})
	}
	tokens, ok := parseSearchTokens(query)
	if !ok {
		return marshalToolJSON(map[string]any{"error": "搜索关键词过短，请提供至少 2 个字符或 1 个中文词"})
	}
	scope := strings.ToLower(strings.TrimSpace(args.Scope))
	if scope == "" {
		scope = "focus"
	}
	if scope != "focus" && scope != "same_repo" && scope != "all" {
		return marshalToolJSON(map[string]any{"error": "scope 仅支持 focus / same_repo / all"})
	}

	type voiceSearchHit struct {
		ConversationID string `json:"conversation_id"`
		ShortCode      string `json:"short_code"`
		BoundPID       uint32 `json:"bound_pid,omitempty"`
		Title          string `json:"title"`
		Seq            int    `json:"seq"`
		Role           string `json:"role,omitempty"`
		MatchField     string `json:"match_field,omitempty"`
		Snippet        string `json:"snippet"`
	}

	if scope == "focus" {
		tab, _, errMsg := vc.resolveVoiceTargetTab(ctx, args.WTPID, args.TargetSession)
		if errMsg != "" {
			return marshalToolJSON(map[string]any{"error": errMsg})
		}
		hits := make([]voiceSearchHit, 0, 6)
		if tab.ConversationID != "" {
			if parsed, err := vc.getTranscript(tab.ConversationID); err == nil {
				for i := len(parsed.items) - 1; i >= 0 && len(hits) < 6; i-- {
					it := parsed.items[i]
					var rawText, role, field string
					if (it.Role == "user" || it.Role == "assistant") && it.Content != "" {
						if containsAllTokensLower(strings.ToLower(stripBase64ForSearch(it.Content)), tokens) {
							rawText = it.Content
							role = it.Role
							field = "content"
						}
					}
					if rawText == "" && len(it.Tools) > 0 {
						for _, tl := range it.Tools {
							comb := buildToolSearchText(tl)
							if comb != "" && containsAllTokensLower(strings.ToLower(stripBase64ForSearch(comb)), tokens) {
								rawText = comb
								role = "tool"
								field = "tool"
								break
							}
						}
					}
					if rawText == "" {
						continue
					}
					snip := truncateRunes(scrubVoiceToolOutput(buildRedactedSnippet(rawText, tokens)), 120)
					hits = append(hits, voiceSearchHit{
						ConversationID: tab.ConversationID,
						ShortCode:      voiceShortCode(tab.ConversationID, tab.WTPID),
						BoundPID:       tab.WTPID,
						Title:          truncateRunes(scrubVoiceToolOutput(tab.Title), 60),
						Seq:            it.Seq,
						Role:           role,
						MatchField:     field,
						Snippet:        snip,
					})
				}
			}
		}
		return marshalToolJSON(map[string]any{
			"mode":  "search",
			"scope": "focus",
			"query": truncateRunes(scrubVoiceToolOutput(query), 80),
			"count": len(hits),
			"hits":  hits,
		})
	}

	// same_repo or all: reuse agy_search.go searchConversations.
	if vc.mgr == nil {
		return marshalToolJSON(map[string]any{"error": "会话搜索服务不可用"})
	}
	var targetRepoCanon string
	if scope == "same_repo" {
		tab, _, errMsg := vc.resolveVoiceTargetTab(ctx, args.WTPID, args.TargetSession)
		if errMsg != "" {
			return marshalToolJSON(map[string]any{"error": errMsg})
		}
		targetRepoCanon = canonicalizePathBestEffort(tab.Cwd)
		if targetRepoCanon == "" {
			return marshalToolJSON(map[string]any{"error": "当前目标会话缺少工作目录，无法按 same_repo 范围搜索，请改用 scope=focus 或 scope=all"})
		}
	}
	rawResp := vc.mgr.searchConversations(ctx, query, 20, vc.getCachedTitle)
	liveTabs := vc.listActiveTabs()
	cwdByConv := make(map[string]string, len(liveTabs))
	for _, t := range liveTabs {
		if t.ConversationID != "" && t.Cwd != "" {
			cwdByConv[t.ConversationID] = canonicalizePathBestEffort(t.Cwd)
		}
	}

	maxHits := 6
	maxSnippetRunes := 100
	hits := make([]voiceSearchHit, 0, maxHits)
	for _, h := range rawResp.Hits {
		if scope == "same_repo" && targetRepoCanon != "" {
			candCwd := cwdByConv[h.ConversationID]
			if candCwd == "" {
				candCwd = canonicalizePathBestEffort(lookupSessionCwd(h.ConversationID))
			}
			if !sameCanonicalPath(candCwd, targetRepoCanon) {
				continue
			}
		}
		hits = append(hits, voiceSearchHit{
			ConversationID: h.ConversationID,
			ShortCode:      voiceShortCode(h.ConversationID, h.BoundPID),
			BoundPID:       h.BoundPID,
			Title:          truncateRunes(scrubVoiceToolOutput(h.Title), 60),
			Seq:            h.BestSeq,
			Role:           h.BestRole,
			MatchField:     h.MatchField,
			Snippet:        truncateRunes(scrubVoiceToolOutput(h.Snippet), maxSnippetRunes),
		})
		if len(hits) >= maxHits {
			break
		}
	}
	resJSON := marshalToolJSON(map[string]any{
		"mode":      "search",
		"scope":     scope,
		"query":     truncateRunes(scrubVoiceToolOutput(query), 80),
		"truncated": rawResp.Truncated || len(rawResp.Hits) > len(hits),
		"count":     len(hits),
		"hits":      hits,
	})
	for len(resJSON) > voiceReadConvMaxBytes && len(hits) > 1 {
		hits = hits[:len(hits)-1]
		resJSON = marshalToolJSON(map[string]any{
			"mode":      "search",
			"scope":     scope,
			"query":     truncateRunes(scrubVoiceToolOutput(query), 80),
			"truncated": true,
			"count":     len(hits),
			"hits":      hits,
		})
	}
	return resJSON
}

// ============================================================================
// Tool: read_project_context (2-in-1: list | read | grep | find_files)
// ============================================================================

type voiceReadProjectContextArgs struct {
	TargetSession string `json:"target_session,omitempty"`
	WTPID         uint32 `json:"wt_pid,omitempty"`
	Action        string `json:"action,omitempty"`
	RelPath       string `json:"rel_path,omitempty"`
	Query         string `json:"query,omitempty"`
	StartLine     int    `json:"start_line,omitempty"`
	MaxLines      int    `json:"max_lines,omitempty"`
}

func sameCanonicalPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

// isUnsafeRecursiveSearchRoot refuses home directory (~), filesystem roots (/, C:\),
// top-level OS directories, and any blocked download/sensitive directory.
func isUnsafeRecursiveSearchRoot(canonDir string) bool {
	c := filepath.Clean(strings.TrimSpace(canonDir))
	if c == "" || c == "." {
		return true
	}
	// Filesystem root (e.g. "/" or "C:\").
	if filepath.Dir(c) == c {
		return true
	}
	if isBlockedDownloadFile(c) {
		return true
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		if sameCanonicalPath(c, canonicalizePathBestEffort(home)) || sameCanonicalPath(c, filepath.Clean(home)) {
			return true
		}
	}
	if runtime.GOOS == "windows" {
		low := strings.ToLower(c)
		if low == `c:\users` || low == `c:\windows` || low == `c:\programdata` {
			return true
		}
	} else {
		switch c {
		case "/Users", "/home", "/root", "/var", "/tmp", "/usr", "/opt", "/private/tmp":
			return true
		}
	}
	return false
}

func validateProjectRelPathSegments(rel string) error {
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.Contains(rel, ":") {
		return errors.New("仅允许读取项目目录内的相对路径")
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return errors.New("拒绝包含上级目录跳转")
		}
		if strings.EqualFold(seg, ".git") {
			return errors.New("拒绝读取 .git 目录内部文件")
		}
		if strings.HasPrefix(strings.ToLower(seg), ".env") || isSensitiveVoiceFileName(seg) {
			return errors.New("拒绝读取敏感凭证或系统保护文件")
		}
	}
	return nil
}

func (vc *voiceConciergeManager) toolReadProjectContextV2(ctx context.Context, args voiceReadProjectContextArgs) string {
	tab, _, errMsg := vc.resolveVoiceTargetTab(ctx, args.WTPID, args.TargetSession)
	if errMsg != "" {
		return marshalToolJSON(map[string]any{"error": errMsg})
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

	rel := strings.TrimSpace(strings.ReplaceAll(args.RelPath, "\\", "/"))
	action := strings.ToLower(strings.TrimSpace(args.Action))
	if action == "" {
		if rel == "" || rel == "." {
			action = "list"
		} else {
			action = "read"
		}
	}

	switch action {
	case "list":
		return voiceProjectListDir(canonCwd, rel)
	case "read":
		return voiceProjectReadFile(canonCwd, rel, args.StartLine, args.MaxLines)
	case "find_files":
		return voiceProjectFindFiles(ctx, canonCwd, rel, args.Query)
	case "grep":
		return voiceProjectGrep(ctx, canonCwd, rel, args.Query)
	default:
		return marshalToolJSON(map[string]any{"error": "action 仅支持 list / read / grep / find_files"})
	}
}

func validateResolvedWithinProject(canonCwd, resolved string) error {
	if !sameCanonicalPath(canonCwd, resolved) && !isStrictSubpath(canonCwd, resolved) {
		return errors.New("拒绝访问项目目录之外的路径")
	}
	if !sameCanonicalPath(canonCwd, resolved) {
		relResolved, err := filepath.Rel(canonCwd, resolved)
		if err != nil {
			return errors.New("拒绝访问项目目录之外的路径")
		}
		if err := validateProjectRelPathSegments(filepath.ToSlash(relResolved)); err != nil {
			return err
		}
	}
	if isBlockedDownloadFile(resolved) || isSensitiveVoiceFileName(filepath.Base(resolved)) {
		return errors.New("拒绝读取敏感凭证或系统保护文件")
	}
	return nil
}

func voiceProjectListDir(canonCwd, rel string) string {
	targetDir := canonCwd
	if rel != "" && rel != "." {
		if err := validateProjectRelPathSegments(rel); err != nil {
			return marshalToolJSON(map[string]any{"error": err.Error()})
		}
		joined := filepath.Clean(filepath.Join(canonCwd, filepath.FromSlash(rel)))
		resolved, err := filepath.EvalSymlinks(joined)
		if err != nil {
			return marshalToolJSON(map[string]any{"error": "目标目录不存在或不可访问"})
		}
		resolved = filepath.Clean(resolved)
		if err := validateResolvedWithinProject(canonCwd, resolved); err != nil {
			return marshalToolJSON(map[string]any{"error": err.Error()})
		}
		targetDir = resolved
	}

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return marshalToolJSON(map[string]any{"error": "无法读取项目目录"})
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		lower := strings.ToLower(n)
		if strings.HasPrefix(lower, ".env") || lower == ".git" || isSensitiveVoiceFileName(n) {
			continue
		}
		// Never list symlink entries pointing outside canonCwd or into blocked/.git/sensitive paths.
		if e.Type()&os.ModeSymlink != 0 {
			full := filepath.Join(targetDir, n)
			resolved, rerr := filepath.EvalSymlinks(full)
			if rerr != nil {
				continue
			}
			resolved = filepath.Clean(resolved)
			if !isStrictSubpath(canonCwd, resolved) || validateResolvedWithinProject(canonCwd, resolved) != nil {
				continue
			}
		}
		if e.IsDir() {
			n += "/"
		}
		names = append(names, n)
		if len(names) >= 80 {
			break
		}
	}
	sort.Strings(names)
	res := map[string]any{
		"action":      "list",
		"project_dir": filepath.Base(canonCwd),
		"entries":     names,
	}
	if rel != "" && rel != "." {
		res["rel_path"] = rel
	}
	return marshalToolJSON(res)
}

func voiceProjectReadFile(canonCwd, rel string, startLine, maxLines int) string {
	if rel == "" || rel == "." {
		return voiceProjectListDir(canonCwd, "")
	}
	if err := validateProjectRelPathSegments(rel); err != nil {
		return marshalToolJSON(map[string]any{"error": err.Error()})
	}
	joined := filepath.Clean(filepath.Join(canonCwd, filepath.FromSlash(rel)))
	resolvedTarget, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return marshalToolJSON(map[string]any{"error": "目标文件不存在或不可访问"})
	}
	resolvedTarget = filepath.Clean(resolvedTarget)
	if !isStrictSubpath(canonCwd, resolvedTarget) {
		return marshalToolJSON(map[string]any{"error": "拒绝访问项目目录之外的路径"})
	}
	if err := validateResolvedWithinProject(canonCwd, resolvedTarget); err != nil {
		return marshalToolJSON(map[string]any{"error": err.Error()})
	}

	f, err := openRegularFileReadOnly(resolvedTarget)
	if err != nil {
		return marshalToolJSON(map[string]any{"error": "无法打开目标文件"})
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return marshalToolJSON(map[string]any{"error": "仅支持读取普通文本文件"})
	}

	// Line-range reading mode when start_line or max_lines is explicitly provided.
	if startLine > 1 || maxLines > 0 {
		if startLine <= 0 {
			startLine = 1
		}
		if maxLines <= 0 {
			maxLines = 200
		}
		if maxLines > 400 {
			maxLines = 400
		}
		const maxScanBytes = 2 * 1024 * 1024
		lr := &io.LimitedReader{R: f, N: maxScanBytes}
		reader := bufio.NewReaderSize(lr, 32*1024)
		var outBuf bytes.Buffer
		lineNo := 0
		endLine := startLine - 1
		truncated := false
		hasMore := false
		for {
			lineBytes, rerr := reader.ReadBytes('\n')
			if len(lineBytes) > 0 {
				if lr.N == 0 && errors.Is(rerr, io.EOF) {
					lineBytes = trimIncompleteTrailingUTF8(lineBytes)
					truncated = true
					hasMore = true
				}
				if bytes.IndexByte(lineBytes, 0) >= 0 || !utf8.Valid(lineBytes) {
					return marshalToolJSON(map[string]any{"error": "拒绝读取二进制或非 UTF-8 文件"})
				}
				lineNo++
				if lineNo >= startLine {
					if lineNo-startLine >= maxLines {
						hasMore = true
						truncated = true
						break
					}
					if outBuf.Len()+len(lineBytes) > voiceMaxContextBytes {
						remain := voiceMaxContextBytes - outBuf.Len()
						if remain > 0 {
							part := trimIncompleteTrailingUTF8(lineBytes[:remain])
							outBuf.Write(part)
							endLine = lineNo
						}
						hasMore = true
						truncated = true
						break
					}
					outBuf.Write(lineBytes)
					endLine = lineNo
				}
			}
			if rerr != nil {
				if errors.Is(rerr, io.EOF) {
					break
				}
				return marshalToolJSON(map[string]any{"error": "读取文件失败"})
			}
		}
		content := scrubVoiceToolOutput(outBuf.String())
		return marshalToolJSON(map[string]any{
			"action":     "read",
			"rel_path":   rel,
			"start_line": startLine,
			"end_line":   endLine,
			"has_more":   hasMore,
			"truncated":  truncated,
			"content":    content,
		})
	}

	buf := make([]byte, voiceMaxContextBytes+1)
	n, rerr := io.ReadFull(f, buf)
	if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
		return marshalToolJSON(map[string]any{"error": "读取文件失败"})
	}
	truncated := n > voiceMaxContextBytes
	if truncated {
		n = voiceMaxContextBytes
	}
	data := buf[:n]
	if truncated {
		data = trimIncompleteTrailingUTF8(data)
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return marshalToolJSON(map[string]any{"error": "拒绝读取二进制或非 UTF-8 文件"})
	}
	content := scrubVoiceToolOutput(string(data))
	return marshalToolJSON(map[string]any{
		"action":    "read",
		"rel_path":  rel,
		"truncated": truncated,
		"content":   content,
	})
}

func resolveSafeWalkRoot(canonCwd, rel string) (string, error) {
	if isUnsafeRecursiveSearchRoot(canonCwd) {
		return "", errors.New("拒绝在家目录、磁盘根目录或受保护目录下执行递归扫描")
	}
	if rel == "" || rel == "." {
		return canonCwd, nil
	}
	if err := validateProjectRelPathSegments(rel); err != nil {
		return "", err
	}
	joined := filepath.Clean(filepath.Join(canonCwd, filepath.FromSlash(rel)))
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", errors.New("目标子目录不存在或不可访问")
	}
	resolved = filepath.Clean(resolved)
	if err := validateResolvedWithinProject(canonCwd, resolved); err != nil {
		return "", err
	}
	if isUnsafeRecursiveSearchRoot(resolved) {
		return "", errors.New("拒绝扫描受保护或敏感目录")
	}
	return resolved, nil
}

// verifySafeWalkEntry enforces strict symlink / Windows NTFS Junction / sensitive-file containment
// on every visited directory or file during WalkDir.
func verifySafeWalkEntry(canonCwd, path string, d fs.DirEntry) (resolved string, skipDir bool, skipEntry bool) {
	name := d.Name()
	lower := strings.ToLower(name)
	if d.IsDir() {
		if voiceSkippedWalkDirs[lower] {
			return "", true, true
		}
		if strings.HasPrefix(lower, ".env") || isSensitiveVoiceFileName(name) {
			return "", true, true
		}
	} else {
		if strings.HasPrefix(lower, ".env") || isSensitiveVoiceFileName(name) {
			return "", false, true
		}
	}

	// WalkDir uses Lstat, so symlinked directories have d.IsDir()==false and d.Type()&os.ModeSymlink!=0.
	// Unconditionally skip all symlinks during recursive walks so neither symlinked files nor
	// symlinked directories can escape, leak .git/sensitive targets, or masquerade as regular files.
	if d.Type()&os.ModeSymlink != 0 {
		if d.IsDir() {
			return "", true, true
		}
		return "", false, true
	}

	ev, err := filepath.EvalSymlinks(path)
	if err != nil {
		if d.IsDir() {
			return "", true, true
		}
		return "", false, true
	}
	ev = filepath.Clean(ev)
	if validateResolvedWithinProject(canonCwd, ev) != nil {
		if d.IsDir() {
			return "", true, true
		}
		return "", false, true
	}
	// On Windows, NTFS directory junctions may report d.IsDir()==true without ModeSymlink on some Go/OS combos;
	// if EvalSymlinks resolves a directory to a different canonical location than its clean path (relative to canonCwd),
	// never follow it to avoid cycles or unintended directory aliasing.
	if d.IsDir() && !sameCanonicalPath(ev, filepath.Clean(path)) {
		return "", true, true
	}
	return ev, false, false
}

func voiceProjectFindFiles(ctx context.Context, canonCwd, rel, query string) string {
	walkRoot, err := resolveSafeWalkRoot(canonCwd, rel)
	if err != nil {
		return marshalToolJSON(map[string]any{"error": err.Error()})
	}
	if ctx == nil {
		ctx = context.Background()
	}
	scanCtx, cancel := context.WithTimeout(ctx, voiceFSScanTimeout)
	defer cancel()

	select {
	case voiceFSScanSem <- struct{}{}:
		defer func() { <-voiceFSScanSem }()
	case <-scanCtx.Done():
		return marshalToolJSON(map[string]any{"error": "工作区扫描繁忙或超时，请稍后重试"})
	}

	qLower := strings.ToLower(strings.TrimSpace(query))
	var matches []string
	truncated := false
	visited := 0
	errStop := errors.New("stop")

	_ = filepath.WalkDir(walkRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		visited++
		if visited&31 == 0 && scanCtx.Err() != nil {
			truncated = true
			return errStop
		}
		if sameCanonicalPath(path, walkRoot) {
			return nil
		}
		_, skipDir, skipEntry := verifySafeWalkEntry(canonCwd, path, d)
		if skipDir {
			return filepath.SkipDir
		}
		if skipEntry || d.IsDir() {
			return nil
		}
		relP, rerr := filepath.Rel(canonCwd, path)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(relP)
		if qLower == "" || strings.Contains(strings.ToLower(relSlash), qLower) || strings.Contains(strings.ToLower(d.Name()), qLower) {
			matches = append(matches, scrubVoiceToolOutput(relSlash))
			if len(matches) >= voiceFindFilesMaxResults {
				truncated = true
				return errStop
			}
		}
		return nil
	})

	return marshalToolJSON(map[string]any{
		"action":      "find_files",
		"project_dir": filepath.Base(canonCwd),
		"query":       truncateRunes(scrubVoiceToolOutput(query), 80),
		"count":       len(matches),
		"truncated":   truncated,
		"files":       matches,
	})
}

func voiceProjectGrep(ctx context.Context, canonCwd, rel, query string) string {
	q := strings.TrimSpace(query)
	if q == "" {
		return marshalToolJSON(map[string]any{"error": "action=grep 需要提供 query 搜索关键词"})
	}
	walkRoot, err := resolveSafeWalkRoot(canonCwd, rel)
	if err != nil {
		return marshalToolJSON(map[string]any{"error": err.Error()})
	}
	if ctx == nil {
		ctx = context.Background()
	}
	scanCtx, cancel := context.WithTimeout(ctx, voiceFSScanTimeout)
	defer cancel()

	select {
	case voiceFSScanSem <- struct{}{}:
		defer func() { <-voiceFSScanSem }()
	case <-scanCtx.Done():
		return marshalToolJSON(map[string]any{"error": "工作区搜索繁忙或超时，请稍后重试"})
	}

	type grepMatch struct {
		RelPath string `json:"rel_path"`
		Line    int    `json:"line"`
		Snippet string `json:"snippet"`
	}

	qLower := strings.ToLower(q)
	var matches []grepMatch
	totalOutBytes := 0
	truncated := false
	visited := 0
	errStop := errors.New("stop")

	_ = filepath.WalkDir(walkRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		visited++
		if visited&31 == 0 && scanCtx.Err() != nil {
			truncated = true
			return errStop
		}
		if sameCanonicalPath(path, walkRoot) {
			return nil
		}
		resolved, skipDir, skipEntry := verifySafeWalkEntry(canonCwd, path, d)
		if skipDir {
			return filepath.SkipDir
		}
		if skipEntry || d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > voiceFSScanMaxFileBytes {
			return nil
		}
		f, ferr := openRegularFileReadOnly(resolved)
		if ferr != nil {
			return nil
		}
		data, rerr := io.ReadAll(io.LimitReader(f, voiceFSScanMaxFileBytes+1))
		_ = f.Close()
		if rerr != nil || len(data) == 0 || len(data) > voiceFSScanMaxFileBytes {
			return nil
		}
		if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
			return nil
		}
		// Quick whole-file pre-check before splitting lines.
		text := string(data)
		if !strings.Contains(strings.ToLower(text), qLower) {
			return nil
		}
		relP, rerr := filepath.Rel(canonCwd, path)
		if rerr != nil {
			return nil
		}
		relSlash := scrubVoiceToolOutput(filepath.ToSlash(relP))
		lines := strings.Split(text, "\n")
		for idx, ln := range lines {
			if strings.Contains(strings.ToLower(ln), qLower) {
				snip := truncateRunes(scrubVoiceToolOutput(strings.TrimSpace(ln)), 160)
				matches = append(matches, grepMatch{
					RelPath: relSlash,
					Line:    idx + 1,
					Snippet: snip,
				})
				totalOutBytes += len(relSlash) + len(snip) + 32
				if len(matches) >= voiceGrepMaxResults || totalOutBytes >= voiceGrepMaxOutputBytes {
					truncated = true
					return errStop
				}
			}
		}
		return nil
	})

	return marshalToolJSON(map[string]any{
		"action":      "grep",
		"project_dir": filepath.Base(canonCwd),
		"query":       truncateRunes(scrubVoiceToolOutput(q), 80),
		"count":       len(matches),
		"truncated":   truncated,
		"matches":     matches,
	})
}

// ============================================================================
// Live Focus State SSE Event Builder (used by voice_push.go /api/voice/events)
// ============================================================================

type voicePendingAuthOptionSummary struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Style string `json:"style,omitempty"`
}

type voicePendingAuthSummary struct {
	PromptID        string                          `json:"prompt_id"`
	Kind            string                          `json:"kind"`
	Title           string                          `json:"title"`
	VoiceApprovable bool                            `json:"voice_approvable"`
	Options         []voicePendingAuthOptionSummary `json:"options,omitempty"`
}

type voicePendingQuestionSummary struct {
	QuestionHash  string   `json:"question_hash"`
	Count         int      `json:"count"`
	FirstQuestion string   `json:"first_question"`
	IsMultiSelect bool     `json:"is_multi_select"`
	Options       []string `json:"options,omitempty"`
}

type voiceFocusStateEvent struct {
	WTPID                  uint32                       `json:"wt_pid"`
	ConversationID         string                       `json:"conversation_id,omitempty"`
	EffectiveRunState      string                       `json:"effective_run_state"`
	MainRunState           string                       `json:"main_run_state"`
	BusyKind               string                       `json:"busy_kind"`
	StateReason            string                       `json:"state_reason,omitempty"`
	RunningSubagents       int                          `json:"running_subagents"`
	RunningBgTasks         int                          `json:"running_bg_tasks"`
	WaitingTimers          int                          `json:"waiting_timers"`
	HasPendingAuthPrompt   bool                         `json:"has_pending_auth_prompt"`
	PendingQueueCount      int                          `json:"pending_queue_count"`
	HasDraft               bool                         `json:"has_draft"`
	SummaryCN              string                       `json:"summary_cn"`
	PendingAuthSummary     *voicePendingAuthSummary     `json:"pending_auth_summary,omitempty"`
	PendingQuestionSummary *voicePendingQuestionSummary `json:"pending_question_summary,omitempty"`
}

// findTabByPIDLiveForPush bypasses the 3-12s tabsCache when running against a real agyManager
// so mgr.notify() wakeups in /api/voice/events always observe fresh live tab states without stale dedup drops.
func (vc *voiceConciergeManager) findTabByPIDLiveForPush(focusWTPID uint32) (AgyTabSummary, bool) {
	if vc == nil || focusWTPID == 0 {
		return AgyTabSummary{}, false
	}
	var tabs []AgyTabSummary
	if vc.listTabsFn != nil {
		tabs = vc.listTabsFn()
	} else if vc.mgr != nil {
		tabs = vc.mgr.listLiveTabsOnly(vc.getCachedTitle)
	}
	for _, t := range tabs {
		if t.WTPID == focusWTPID {
			return t, true
		}
	}
	return AgyTabSummary{}, false
}

func buildScrubbedAuthOptionSummaries(options []PendingAuthOption) []voicePendingAuthOptionSummary {
	if len(options) == 0 {
		return nil
	}
	out := make([]voicePendingAuthOptionSummary, 0, minInt(len(options), 6))
	for _, opt := range options {
		key := strings.TrimSpace(opt.Key)
		lbl := truncateRunes(scrubVoiceToolOutput(strings.TrimSpace(opt.Label)), 40)
		if key == "" && lbl == "" {
			continue
		}
		out = append(out, voicePendingAuthOptionSummary{
			Key:   key,
			Label: lbl,
			Style: strings.TrimSpace(opt.Style),
		})
		if len(out) >= 6 {
			break
		}
	}
	return out
}

func buildPendingQuestionSummary(convID string, pq *AgyPendingQuestion) *voicePendingQuestionSummary {
	if pq == nil || len(pq.Questions) == 0 {
		return nil
	}
	first := pq.Questions[0]
	opts := make([]string, 0, minInt(len(first.Options), 8))
	for _, o := range first.Options {
		if s := truncateRunes(scrubVoiceToolOutput(strings.TrimSpace(o)), 60); s != "" {
			opts = append(opts, s)
		}
		if len(opts) >= 8 {
			break
		}
	}
	return &voicePendingQuestionSummary{
		QuestionHash:  computeQuestionHash(convID, pq),
		Count:         len(pq.Questions),
		FirstQuestion: truncateRunes(scrubVoiceToolOutput(strings.TrimSpace(first.Question)), 120),
		IsMultiSelect: first.IsMultiSelect,
		Options:       opts,
	}
}

func (vc *voiceConciergeManager) buildFocusStateEvent(focusWTPID uint32) (*voiceFocusStateEvent, string) {
	return vc.buildFocusStateEventForContext(focusWTPID, false)
}

func (vc *voiceConciergeManager) buildFocusStateEventForContext(focusWTPID uint32, isPublicWeb bool) (*voiceFocusStateEvent, string) {
	if vc == nil || focusWTPID == 0 {
		return nil, ""
	}
	tab, ok := vc.findTabByPIDLiveForPush(focusWTPID)
	if !ok {
		return nil, ""
	}
	liveAuth := vc.getPendingAuthForWT(tab.WTPID)
	hasAuth := liveAuth != nil || vc.hasPendingAuthReadOnly(tab.WTPID, tab.HasPendingAuth)
	var authSummary *voicePendingAuthSummary
	if liveAuth != nil {
		authSummary = &voicePendingAuthSummary{
			PromptID:        liveAuth.PromptID,
			Kind:            liveAuth.Kind,
			Title:           truncateRunes(scrubVoiceToolOutput(strings.TrimSpace(liveAuth.Title)), 100),
			VoiceApprovable: vc.isAuthPromptVoiceApprovable(tab.WTPID, liveAuth, isPublicWeb),
			Options:         buildScrubbedAuthOptionSummaries(liveAuth.Options),
		}
	}

	var questionSummary *voicePendingQuestionSummary
	if tab.ConversationID != "" {
		if parsed, err := vc.getTranscript(tab.ConversationID); err == nil {
			if pq := findPendingQuestion(parsed.items); pq != nil && len(pq.Questions) > 0 {
				questionSummary = buildPendingQuestionSummary(tab.ConversationID, pq)
			}
		}
	}

	hasDraft := vc.hasDraftReadOnly(tab.ConversationID, tab.WTPID)
	pendingQ := vc.pendingQueueCountReadOnly(tab.ConversationID, tab.WTPID, tab.PendingQueueCount)
	bd := buildVoiceBusyBreakdown(tab, hasAuth, questionSummary != nil)
	busyKind := computeVoiceBusyKind(tab, hasAuth)
	eff := normalizeVoiceFiveState(tab.RunState)
	if hasAuth {
		eff = stateNeedsReview
	}
	ev := &voiceFocusStateEvent{
		WTPID:                  tab.WTPID,
		ConversationID:         tab.ConversationID,
		EffectiveRunState:      eff,
		MainRunState:           effectiveMainRunState(tab),
		BusyKind:               busyKind,
		StateReason:            truncateRunes(scrubVoiceToolOutput(strings.TrimSpace(tab.StateReason)), 64),
		RunningSubagents:       tab.RunningSubagents,
		RunningBgTasks:         tab.RunningTasks,
		WaitingTimers:          tab.WaitingTimers,
		HasPendingAuthPrompt:   hasAuth,
		PendingQueueCount:      pendingQ,
		HasDraft:               hasDraft,
		SummaryCN:              bd.SummaryCN,
		PendingAuthSummary:     authSummary,
		PendingQuestionSummary: questionSummary,
	}
	authSig := ""
	if authSummary != nil {
		authSig = fmt.Sprintf("%s|%s|%s|%t|%d", authSummary.PromptID, authSummary.Kind, authSummary.Title, authSummary.VoiceApprovable, len(authSummary.Options))
	}
	qSig := ""
	if questionSummary != nil {
		qSig = fmt.Sprintf("%s|%d", questionSummary.QuestionHash, questionSummary.Count)
	}
	sig := fmt.Sprintf("%d|%s|%s|%s|%s|%s|%d|%d|%d|%t|%d|%t|%s|%s|%s",
		ev.WTPID, ev.ConversationID, ev.EffectiveRunState, ev.MainRunState, ev.BusyKind, ev.StateReason,
		ev.RunningSubagents, ev.RunningBgTasks, ev.WaitingTimers, ev.HasPendingAuthPrompt,
		ev.PendingQueueCount, ev.HasDraft, ev.SummaryCN, authSig, qSig)
	return ev, sig
}

// ============================================================================
// Phase 2: save_to_input_draft (Soft Draft Persistence + Overwrite Gate + SSE)
// ============================================================================

type voiceSaveToInputDraftArgs struct {
	TargetSession string `json:"target_session,omitempty"`
	WTPID         uint32 `json:"wt_pid,omitempty"`
	Text          string `json:"text"`
	Mode          string `json:"mode,omitempty"` // "append" (default) | "replace" | "revise" | "undo"
}

type voiceDraftUpdatedEvent struct {
	WTPID          uint32 `json:"wt_pid"`
	ConversationID string `json:"conversation_id,omitempty"`
	Mode           string `json:"mode"` // "append" | "replace" | "revise" | "undo"
	DraftChars     int    `json:"draft_chars"`
	Preview        string `json:"preview"`
	UpdatedAtMs    int64  `json:"updated_at_ms"`
	UndoAvailable  bool   `json:"undo_available"`
}

type voiceDraftUndoSnapshot struct {
	WTPID             uint32 `json:"wt_pid"`
	ConversationID    string `json:"conversation_id,omitempty"`
	PreviousText      string `json:"previous_text"`
	PreviousUpdatedAt int64  `json:"previous_updated_at"`
	ReplacedAtMs      int64  `json:"replaced_at_ms"`
}

type voicePendingDraftReplace struct {
	TargetWTPID  uint32
	TargetConvID string
	ExpiresAt    time.Time
}

type voiceSaveDraftResult struct {
	OutJSON              string
	Status               string // "draft_saved" | "draft_undone" | "need_replace_confirm" | "error"
	TargetWTPID          uint32
	TargetSpokenName     string
	ExistingDraftPreview string
	ShrinkGuardTriggered bool
	ErrorMessage         string
	DraftEvent           *voiceDraftUpdatedEvent
	CountedAction        bool // true when save_to_input_draft completed a valid call (saved, undone, or need_replace_confirm)
}

type voicePendingWatermarkAdvance struct {
	WTPID      uint32
	MessageKey string
}

type voiceTurnActionState struct {
	proposesUsed      int
	saveDraftsUsed    int
	answersUsed       int
	authsUsed         int
	ruleChangesUsed   int
	analysesUsed      int
	uiActionsUsed     int
	pendingUIAction   *voiceUIActionEvent
	pendingRuleChange *voicePendingRuleChange
	pendingWatermark  *voicePendingWatermarkAdvance
}

func (st *voiceTurnActionState) hasWriteActionUsed() bool {
	if st == nil {
		return false
	}
	return st.proposesUsed > 0 || st.saveDraftsUsed > 0 || st.answersUsed > 0 || st.authsUsed > 0 || st.ruleChangesUsed > 0
}

var (
	voiceDraftOverwriteNegatedPhrases = []string{
		"不要覆盖", "别覆盖", "不用覆盖", "不覆盖", "勿覆盖",
		"不要替换", "别替换", "不用替换", "不替换",
		"不要重写", "别重写", "不用重写", "不重写",
		"不要换掉", "别换掉", "不用换掉", "不换掉",
		"不要重新写", "别重新写", "不用重新写", "不重新写",
		"don't replace", "do not replace", "dont replace", "not replace",
		"don't overwrite", "do not overwrite",
	}
	voiceDraftOverwriteExplicitPhrases = []string{
		"覆盖", "替换", "重写", "换掉", "重新写", "全部改写", "整段替换",
		"overwrite", "replace",
	}
	voiceDraftReplaceNegateGuards = []string{
		"不要", "别", "不用", "不行", "不对", "不能", "算了", "取消", "不覆盖", "不替换", "先不", "暂不",
		"追加", "拼在后面", "接在后面", "加在后面", "保留原", "留着原",
		"吗", "呢", "?", "？", "么", "是不是", "要不要", "能不能", "可不可以",
		"cancel", "no", "not", "append",
	}
	voiceDraftReplaceAffirmTokens = []string{
		"覆盖", "覆盖吧", "覆盖掉", "直接覆盖", "确认覆盖", "就覆盖",
		"替换", "替换吧", "替换掉", "直接替换", "确认替换",
		"重写", "重写吧", "重新写", "换掉", "换掉吧",
		"确认", "确定", "可以", "可以的", "好的", "好", "好吧", "行", "行吧", "嗯", "嗯好", "对", "是的", "没问题", "同意", "ok", "yes",
	}
	voiceDraftReviseNegatedPhrases = []string{
		"不要改", "别改", "不用改", "不改", "勿改",
		"不要修改", "别修改", "不用修改", "不修改",
		"不要删", "别删", "不用删", "不删",
		"不要调整", "别调整", "不用调整", "不要动", "别动",
		"don't edit", "do not edit", "don't change", "do not change", "don't revise", "do not revise",
	}
	voiceDraftReviseIntentPhrases = []string{
		"改成", "改为", "改", "换成", "删掉", "删除", "去掉", "加上", "补充", "调整", "精简", "修改", "修订", "微调", "润色",
		"revise", "edit", "update", "change", "remove", "shorten", "polish",
	}
	voiceDraftHeavyShrinkPhrases = []string{
		"删掉大部分", "只保留", "只留", "仅保留", "全删只留", "删到只剩", "精简到只剩", "其他都删", "其余都删", "其它都删",
		"keep only", "delete most",
	}
)

func hasExplicitVoiceDraftReviseIntent(userText string) bool {
	raw := strings.TrimSpace(userText)
	if raw == "" {
		return false
	}
	low := strings.ToLower(raw)
	if strings.ContainsAny(raw, "?？") && (strings.Contains(raw, "改吗") || strings.Contains(raw, "删吗") || strings.Contains(raw, "换吗")) {
		return false
	}
	for _, neg := range voiceDraftOverwriteNegatedPhrases {
		if strings.Contains(low, neg) {
			return false
		}
	}
	for _, neg := range voiceDraftReviseNegatedPhrases {
		if strings.Contains(low, neg) {
			return false
		}
	}
	for _, kw := range voiceDraftReviseIntentPhrases {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func hasExplicitVoiceDraftHeavyShrinkIntent(userText string) bool {
	raw := strings.TrimSpace(userText)
	if raw == "" {
		return false
	}
	low := strings.ToLower(raw)
	for _, kw := range voiceDraftHeavyShrinkPhrases {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// hasExplicitVoiceDraftOverwriteIntent checks the user's raw utterance for explicit overwrite intent,
// rejecting negated phrases ("不要覆盖"/"别替换") and questions ("要覆盖吗？").
func hasExplicitVoiceDraftOverwriteIntent(userText string) bool {
	raw := strings.TrimSpace(userText)
	if raw == "" {
		return false
	}
	low := strings.ToLower(raw)
	for _, neg := range voiceDraftOverwriteNegatedPhrases {
		if strings.Contains(low, neg) {
			return false
		}
	}
	if strings.ContainsAny(raw, "?？") || strings.Contains(raw, "覆盖吗") || strings.Contains(raw, "替换吗") || strings.Contains(raw, "重写吗") {
		return false
	}
	for _, kw := range voiceDraftOverwriteExplicitPhrases {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// isVoiceDraftReplaceConfirm checks whether the user's current utterance explicitly confirms
// a pending overwrite confirmation from the prior turn.
func isVoiceDraftReplaceConfirm(userText string) bool {
	raw := strings.TrimSpace(userText)
	if raw == "" || utf8.RuneCountInString(raw) > 32 {
		return false
	}
	if hasExplicitVoiceDraftOverwriteIntent(raw) {
		return true
	}
	low := strings.ToLower(raw)
	for _, guard := range voiceDraftReplaceNegateGuards {
		if strings.Contains(low, guard) {
			return false
		}
	}
	norm := strings.NewReplacer(
		" ", "", "\t", "", "\n", "", "\r", "",
		"，", "", "。", "", "！", "", "!", "", "、", "", "：", "", ":", "", "；", "", ";", "", ",", "", ".", "",
	).Replace(low)
	if norm == "" {
		return false
	}
	for _, tok := range voiceDraftReplaceAffirmTokens {
		if norm == tok {
			return true
		}
	}
	return false
}

func (vc *voiceConciergeManager) clearPendingDraftReplaceIfNotConfirm(sid, userText string) {
	if vc == nil || sid == "" {
		return
	}
	if isVoiceDraftReplaceConfirm(userText) {
		return
	}
	vc.mu.Lock()
	if s, ok := vc.sessions[sid]; ok && s != nil && s.PendingDraftReplace != nil {
		s.PendingDraftReplace = nil
	}
	vc.mu.Unlock()
}

func (vc *voiceConciergeManager) hasActivePendingDraftReplace(sid string) bool {
	if vc == nil || sid == "" {
		return false
	}
	now := vc.now()
	vc.mu.Lock()
	defer vc.mu.Unlock()
	s, ok := vc.sessions[sid]
	if !ok || s == nil || s.PendingDraftReplace == nil {
		return false
	}
	if now.After(s.PendingDraftReplace.ExpiresAt) {
		s.PendingDraftReplace = nil
		return false
	}
	return true
}

func (vc *voiceConciergeManager) getLastDraftUndoSnapshot(convID string, wtPID uint32) (voiceDraftUndoSnapshot, bool) {
	if vc == nil {
		return voiceDraftUndoSnapshot{}, false
	}
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return voiceDraftUndoSnapshot{}, false
	}
	vc.mu.Lock()
	defer vc.mu.Unlock()
	snap, ok := vc.draftUndoByKey[key]
	if !ok && wtPID > 0 {
		snap, ok = vc.draftUndoByKey[queueSessionKey("", wtPID)]
	}
	return snap, ok
}

// consumeDraftUndoSnapshot atomically pops the most recent undo snapshot if within ttl.
func (vc *voiceConciergeManager) consumeDraftUndoSnapshot(convID string, wtPID uint32, ttl time.Duration) (voiceDraftUndoSnapshot, bool) {
	if vc == nil {
		return voiceDraftUndoSnapshot{}, false
	}
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return voiceDraftUndoSnapshot{}, false
	}
	nowMs := vc.now().UnixMilli()
	vc.mu.Lock()
	defer vc.mu.Unlock()
	usedKey := key
	snap, ok := vc.draftUndoByKey[usedKey]
	if !ok && wtPID > 0 {
		usedKey = queueSessionKey("", wtPID)
		snap, ok = vc.draftUndoByKey[usedKey]
	}
	if !ok {
		return voiceDraftUndoSnapshot{}, false
	}
	delete(vc.draftUndoByKey, usedKey)
	if ttl > 0 && nowMs-snap.ReplacedAtMs > ttl.Milliseconds() {
		return voiceDraftUndoSnapshot{}, false
	}
	return snap, true
}

func (vc *voiceConciergeManager) onDraftUndoneFromAPI(convID string, wtPID uint32, restored ServerSessionDraft) {
	if vc == nil {
		return
	}
	vc.invalidateFocusSnapshot(wtPID)
	ev := voiceDraftUpdatedEvent{
		WTPID:          wtPID,
		ConversationID: strings.TrimSpace(convID),
		Mode:           "undo",
		DraftChars:     utf8.RuneCountInString(strings.TrimSpace(restored.Text)),
		Preview:        truncateRunes(scrubVoiceToolOutput(cleanSpokenText(restored.Text)), 120),
		UpdatedAtMs:    restored.UpdatedAt,
		UndoAvailable:  false,
	}
	vc.emitDraftUpdatedEvent("", ev)
}

func (vc *voiceConciergeManager) recordDraftUndoSnapshot(convID string, wtPID uint32, prev ServerSessionDraft) {
	if vc == nil || strings.TrimSpace(prev.Text) == "" {
		return
	}
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return
	}
	nowMs := vc.now().UnixMilli()
	vc.mu.Lock()
	if vc.draftUndoByKey == nil {
		vc.draftUndoByKey = make(map[string]voiceDraftUndoSnapshot)
	}
	vc.draftUndoByKey[key] = voiceDraftUndoSnapshot{
		WTPID:             wtPID,
		ConversationID:    strings.TrimSpace(convID),
		PreviousText:      prev.Text,
		PreviousUpdatedAt: prev.UpdatedAt,
		ReplacedAtMs:      nowMs,
	}
	if len(vc.draftUndoByKey) > voiceMaxDraftUndoEntries {
		var oldestKey string
		var oldestAt int64
		for k, v := range vc.draftUndoByKey {
			if k == key {
				continue
			}
			if oldestKey == "" || v.ReplacedAtMs < oldestAt {
				oldestKey = k
				oldestAt = v.ReplacedAtMs
			}
		}
		if oldestKey != "" {
			delete(vc.draftUndoByKey, oldestKey)
		}
	}
	vc.mu.Unlock()
}

func (vc *voiceConciergeManager) emitDraftUpdatedEvent(sid string, ev voiceDraftUpdatedEvent) {
	if vc == nil {
		return
	}
	vc.mu.Lock()
	var targets []chan voiceDraftUpdatedEvent
	if sid != "" {
		if s, ok := vc.sessions[sid]; ok && s != nil && s.draftEventsCh != nil {
			targets = append(targets, s.draftEventsCh)
		}
	}
	// Also deliver to any other active SSE listener focused on the same wt_pid.
	for id, s := range vc.sessions {
		if id == sid || s == nil || s.draftEventsCh == nil {
			continue
		}
		if ev.WTPID != 0 && s.TargetWTPID == ev.WTPID {
			targets = append(targets, s.draftEventsCh)
		}
	}
	vc.mu.Unlock()
	for _, ch := range targets {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (vc *voiceConciergeManager) setInputDraft(convID string, wtPID uint32, text string) (ServerSessionDraft, error) {
	if vc == nil {
		return ServerSessionDraft{}, errors.New("语音服务不可用")
	}
	if vc.setInputDraftFn != nil {
		return vc.setInputDraftFn(convID, wtPID, text)
	}
	if vc.mgr == nil || vc.mgr.drafts == nil {
		return ServerSessionDraft{}, errors.New("草稿存储服务不可用")
	}
	d, changed, err := vc.mgr.drafts.Set(convID, wtPID, text)
	if err != nil {
		return ServerSessionDraft{}, err
	}
	if changed {
		vc.mgr.notify()
	}
	return d, nil
}

// resolveExactLiveDraftTarget strictly resolves target_session / wt_pid / focusWTPID against
// fresh live tabs WITHOUT step-5 fuzzy title/directory substring matching, and verifies liveness.
func (vc *voiceConciergeManager) resolveExactLiveDraftTarget(
	ctx context.Context,
	wtPID uint32,
	targetSession string,
) (AgyTabSummary, string) {
	meta := voiceTurnMetaFromContext(ctx)
	tabs := vc.listActiveTabsFresh()
	if len(tabs) == 0 {
		return AgyTabSummary{}, "当前没有存活的活跃会话，未写入草稿"
	}

	var tab AgyTabSummary
	var found bool
	if strings.TrimSpace(targetSession) != "" {
		var errMsg string
		tab, found, errMsg = resolveVoiceTargetSessionExact(tabs, targetSession)
		if errMsg != "" {
			return AgyTabSummary{}, errMsg
		}
	} else {
		pidToUse := wtPID
		if pidToUse == 0 {
			pidToUse = meta.FocusWTPID
		}
		if pidToUse == 0 {
			return AgyTabSummary{}, "缺少目标会话标识，请指定当前焦点会话或精确的 wt_pid/别名/短码"
		}
		for _, t := range tabs {
			if t.WTPID == pidToUse {
				tab = t
				found = true
				break
			}
		}
	}
	if !found {
		return AgyTabSummary{}, "目标会话未找到或已关闭，未写入草稿"
	}
	// Production liveness verification (skipped only when listTabsFn test seam is injected).
	if vc.listTabsFn == nil && tab.WTPID > 0 && !isProcessAlive(tab.WTPID) {
		return AgyTabSummary{}, fmt.Sprintf("目标会话 wt_pid=%d 已退出，未写入草稿", tab.WTPID)
	}
	return tab, ""
}

// clearPendingDispatchesForDraftWrite removes all unconsumed pending dispatches for this voice
// session so saying "可以/好的" after saving a draft can never trigger a stale dispatch.
func (vc *voiceConciergeManager) clearPendingDispatchesForDraftWrite(sid string) {
	if vc == nil || sid == "" {
		return
	}
	now := vc.now()
	vc.mu.Lock()
	for k, d := range vc.dispatches {
		if d != nil && d.VoiceSessionID == sid && !d.Consumed {
			d.Consumed = true
			delete(vc.dispatches, k)
		}
	}
	if s, ok := vc.sessions[sid]; ok && s != nil {
		s.LastDispatchResolvedAt = now
		s.UpdatedAt = now
	}
	vc.mu.Unlock()
}

// executeSaveToInputDraft is the single authoritative implementation shared by BOTH
// the `save_to_input_draft` LLM tool and `voice-bridge reply` `save_draft_*` fields.
// Strictly preserves lock order: never holds vc.mu across listActiveTabsFresh / agyDraftStore / notify.
func (vc *voiceConciergeManager) executeSaveToInputDraft(
	ctx context.Context,
	voiceSessionID string,
	args voiceSaveToInputDraftArgs,
) voiceSaveDraftResult {
	fail := func(msg string) voiceSaveDraftResult {
		return voiceSaveDraftResult{
			OutJSON:      marshalToolJSON(map[string]any{"ok": false, "status": "error", "error": msg}),
			Status:       "error",
			ErrorMessage: msg,
		}
	}

	mode := strings.ToLower(strings.TrimSpace(args.Mode))
	if mode == "" {
		mode = "append"
	}
	if mode != "append" && mode != "replace" && mode != "revise" && mode != "undo" {
		return fail("mode 仅支持 append、replace、revise 或 undo")
	}

	// Single-step undo: allows empty text, pops 10-minute TTL undo snapshot and restores draft.
	if mode == "undo" {
		tab, errMsg := vc.resolveExactLiveDraftTarget(ctx, args.WTPID, args.TargetSession)
		if errMsg != "" {
			return fail(errMsg)
		}
		vc.clearPendingDispatchesForDraftWrite(voiceSessionID)
		snap, ok := vc.consumeDraftUndoSnapshot(tab.ConversationID, tab.WTPID, voiceDraftUndoTTL)
		if !ok {
			msg := "没有可撤销的近期草稿快照（仅支持撤回 10 分钟内最近一次草稿修改）"
			return voiceSaveDraftResult{
				OutJSON:      marshalToolJSON(map[string]any{"ok": false, "status": "error", "code": "no_undo_snapshot", "error": msg}),
				Status:       "error",
				ErrorMessage: msg,
			}
		}
		savedDraft, err := vc.setInputDraft(tab.ConversationID, tab.WTPID, snap.PreviousText)
		if err != nil {
			return fail("撤销草稿失败: " + scrubVoiceToolOutput(err.Error()))
		}
		if voiceSessionID != "" {
			now := vc.now()
			vc.mu.Lock()
			if s, exists := vc.sessions[voiceSessionID]; exists && s != nil {
				s.PendingDraftReplace = nil
				s.LastDispatchResolvedAt = now
				vc.recordInCallRequirementLocked(s, "", "draft_undone", truncateRunes(savedDraft.Text, 80), savedDraft.Text, "已撤销并恢复上一版草稿")
			}
			vc.mu.Unlock()
		}
		vc.invalidateFocusSnapshot(tab.WTPID)
		preview := truncateRunes(scrubVoiceToolOutput(cleanSpokenText(savedDraft.Text)), 120)
		draftChars := utf8.RuneCountInString(strings.TrimSpace(savedDraft.Text))
		ev := &voiceDraftUpdatedEvent{
			WTPID:          tab.WTPID,
			ConversationID: tab.ConversationID,
			Mode:           "undo",
			DraftChars:     draftChars,
			Preview:        preview,
			UpdatedAtMs:    savedDraft.UpdatedAt,
			UndoAvailable:  false,
		}
		vc.emitDraftUpdatedEvent(voiceSessionID, *ev)
		outJSON := marshalToolJSON(map[string]any{
			"ok":              true,
			"status":          "draft_undone",
			"wt_pid":          tab.WTPID,
			"conversation_id": tab.ConversationID,
			"mode":            "undo",
			"draft_chars":     draftChars,
			"preview":         preview,
			"undo_available":  false,
			"instruction":     "已成功撤销并恢复上一版输入框草稿，请简短口语告知用户已撤回。",
		})
		return voiceSaveDraftResult{
			OutJSON:          outJSON,
			Status:           "draft_undone",
			TargetWTPID:      tab.WTPID,
			TargetSpokenName: voiceTabSpokenName(tab),
			DraftEvent:       ev,
			CountedAction:    true,
		}
	}

	rawText := strings.TrimSpace(args.Text)
	if rawText == "" {
		return fail("草稿内容不能为空，已拒绝清空或写入空草稿")
	}
	if containsForbiddenVoiceResetCommand(rawText) {
		return fail("安全策略禁止将重置类指令（/clear、/reset、/new）写入草稿箱")
	}
	if len(rawText) > voiceSaveDraftMaxBytes {
		return fail(fmt.Sprintf("草稿内容超过 %d KB 上限，请精简后再保存", voiceSaveDraftMaxBytes/1024))
	}

	tab, errMsg := vc.resolveExactLiveDraftTarget(ctx, args.WTPID, args.TargetSession)
	if errMsg != "" {
		return fail(errMsg)
	}

	// Read existing draft purely from RAM (zero disk write, outside vc.mu).
	existingDraft := vc.getInputDraftReadOnly(tab.ConversationID, tab.WTPID)
	existingText := strings.TrimSpace(existingDraft.Text)

	// Always clear stale pendingDispatch when the user enters draft-saving flow so a follow-up
	// "可以/好的" never accidentally fires an outdated propose_dispatch_to_agent.
	vc.clearPendingDispatchesForDraftWrite(voiceSessionID)

	meta := voiceTurnMetaFromContext(ctx)
	finalText := rawText
	effectiveMode := mode
	undoSaved := false

	if existingText != "" {
		switch mode {
		case "append":
			finalText = existingText + "\n\n" + rawText
			if len(finalText) > maxDraftTextBytes {
				return fail(fmt.Sprintf("追加后草稿总长超过 %d KB 上限，请先整理精简", maxDraftTextBytes/1024))
			}
		case "replace", "revise":
			// Check whether prior turn already granted PendingDraftReplace confirmation for this exact target.
			confirmedPending := false
			if voiceSessionID != "" {
				now := vc.now()
				vc.mu.Lock()
				if s, ok := vc.sessions[voiceSessionID]; ok && s != nil && s.PendingDraftReplace != nil {
					p := s.PendingDraftReplace
					if !now.After(p.ExpiresAt) && p.TargetWTPID == tab.WTPID && p.TargetConvID == tab.ConversationID &&
						isVoiceDraftReplaceConfirm(meta.UserText) {
						confirmedPending = true
					}
				}
				vc.mu.Unlock()
			}

			allowWrite := confirmedPending
			shrinkBlocked := false
			if mode == "replace" {
				if !allowWrite {
					allowWrite = hasExplicitVoiceDraftOverwriteIntent(meta.UserText)
				}
			} else {
				// mode == "revise": require revise/overwrite intent OR prior PendingDraftReplace confirmation,
				// PLUS a strict >80% shrink guard (new < 20% of existing runes) to prevent accidental truncation.
				if !allowWrite {
					allowWrite = hasExplicitVoiceDraftReviseIntent(meta.UserText) || hasExplicitVoiceDraftOverwriteIntent(meta.UserText)
				}
				if allowWrite && !confirmedPending {
					existingRunes := utf8.RuneCountInString(existingText)
					newRunes := utf8.RuneCountInString(rawText)
					if existingRunes >= 10 && newRunes*5 < existingRunes && !hasExplicitVoiceDraftHeavyShrinkIntent(meta.UserText) {
						allowWrite = false
						shrinkBlocked = true
					}
				}
			}

			if !allowWrite {
				// Record pending replace confirmation for this exact target & session (2m TTL).
				if voiceSessionID != "" {
					now := vc.now()
					vc.mu.Lock()
					s, ok := vc.sessions[voiceSessionID]
					if !ok {
						if len(vc.sessions) >= voiceMaxSessions {
							vc.evictOldestSessionLocked()
						}
						s = &voiceSession{ID: voiceSessionID, TargetWTPID: tab.WTPID}
						vc.sessions[voiceSessionID] = s
					}
					s.PendingDraftReplace = &voicePendingDraftReplace{
						TargetWTPID:  tab.WTPID,
						TargetConvID: tab.ConversationID,
						ExpiresAt:    now.Add(voiceDraftReplaceConfirmTTL),
					}
					s.UpdatedAt = now
					vc.mu.Unlock()
				}
				existingPreview := truncateRunes(scrubVoiceToolOutput(cleanSpokenText(existingText)), 120)
				instruction := "目标会话已有非空草稿，服务端拒绝未经用户明确确认直接覆盖。请先简短口语告知现有草稿内容摘要，询问用户是要追加在后面还是直接覆盖，绝不要问要发吗。"
				if shrinkBlocked {
					instruction = "修订后的新草稿比原草稿缩短了超过 80%，为防漏抄原有条款服务端已拦截。请先简短告知用户新草稿大幅缩短，询问是否确认覆盖原草稿，绝不要问要发吗。"
				}
				outJSON := marshalToolJSON(map[string]any{
					"ok":                     false,
					"status":                 "need_replace_confirm",
					"shrink_guard_triggered": shrinkBlocked,
					"wt_pid":                 tab.WTPID,
					"conversation_id":        tab.ConversationID,
					"existing_draft_chars":   utf8.RuneCountInString(existingText),
					"existing_draft_preview": existingPreview,
					"instruction":            instruction,
				})
				return voiceSaveDraftResult{
					OutJSON:              outJSON,
					Status:               "need_replace_confirm",
					TargetWTPID:          tab.WTPID,
					TargetSpokenName:     voiceTabSpokenName(tab),
					ExistingDraftPreview: existingPreview,
					ShrinkGuardTriggered: shrinkBlocked,
					CountedAction:        true,
				}
			}
			// Overwrite / revise authorized: keep 1 in-memory undo snapshot before replacing.
			vc.recordDraftUndoSnapshot(tab.ConversationID, tab.WTPID, existingDraft)
			undoSaved = true
		}
	}

	savedDraft, err := vc.setInputDraft(tab.ConversationID, tab.WTPID, finalText)
	if err != nil {
		return fail("写入草稿失败: " + scrubVoiceToolOutput(err.Error()))
	}

	// Clear any pending replace confirmation and record in-call memory under vc.mu.
	if voiceSessionID != "" {
		now := vc.now()
		vc.mu.Lock()
		s, ok := vc.sessions[voiceSessionID]
		if !ok {
			if len(vc.sessions) >= voiceMaxSessions {
				vc.evictOldestSessionLocked()
			}
			s = &voiceSession{ID: voiceSessionID, TargetWTPID: tab.WTPID}
			vc.sessions[voiceSessionID] = s
		}
		s.PendingDraftReplace = nil
		s.LastDispatchResolvedAt = now
		reason := "已追加存入输入框草稿"
		if effectiveMode == "replace" {
			reason = "已覆盖存入输入框草稿"
		} else if effectiveMode == "revise" {
			reason = "已修订更新输入框草稿"
		}
		vc.recordInCallRequirementLocked(s, "", "draft_saved", truncateRunes(rawText, 80), rawText, reason)
		vc.mu.Unlock()
	}

	vc.invalidateFocusSnapshot(tab.WTPID)

	preview := truncateRunes(scrubVoiceToolOutput(cleanSpokenText(savedDraft.Text)), 120)
	draftChars := utf8.RuneCountInString(strings.TrimSpace(savedDraft.Text))
	ev := &voiceDraftUpdatedEvent{
		WTPID:          tab.WTPID,
		ConversationID: tab.ConversationID,
		Mode:           effectiveMode,
		DraftChars:     draftChars,
		Preview:        preview,
		UpdatedAtMs:    savedDraft.UpdatedAt,
		UndoAvailable:  undoSaved,
	}
	vc.emitDraftUpdatedEvent(voiceSessionID, *ev)

	outJSON := marshalToolJSON(map[string]any{
		"ok":              true,
		"status":          "draft_saved",
		"wt_pid":          tab.WTPID,
		"conversation_id": tab.ConversationID,
		"mode":            effectiveMode,
		"draft_chars":     draftChars,
		"preview":         preview,
		"undo_available":  undoSaved,
		"instruction":     "已成功存入输入框草稿箱。请简短口语回复「已经帮你存进输入框草稿了，随时可以接着改或让我发」，绝不要反问「要发吗」或「确认发送吗」。",
	})
	return voiceSaveDraftResult{
		OutJSON:          outJSON,
		Status:           "draft_saved",
		TargetWTPID:      tab.WTPID,
		TargetSpokenName: voiceTabSpokenName(tab),
		DraftEvent:       ev,
		CountedAction:    true,
	}
}

// applyTurnToolOutputBudget enforces the per-turn 28KB cumulative tool output ceiling.
// When remaining budget is exhausted, it deterministically truncates the tail on a valid UTF-8
// boundary and appends a clear hint instructing the model to summarize for the user.
func applyTurnToolOutputBudget(outJSON string, usedBytes *int, limitBytes int) string {
	if usedBytes == nil || limitBytes <= 0 {
		return outJSON
	}
	rem := limitBytes - *usedBytes
	if rem <= 0 {
		return marshalToolJSON(map[string]any{
			"truncated":       true,
			"budget_exceeded": true,
			"hint":            "本轮工具返回累计已达 28KB 上限，请直接基于已获取信息做简短口语总结，勿继续调工具。",
		})
	}
	if len(outJSON) <= rem {
		*usedBytes += len(outJSON)
		return outJSON
	}
	const overheadReserve = 240
	keepBytes := rem - overheadReserve
	if keepBytes < 0 {
		keepBytes = 0
	}
	if keepBytes > len(outJSON) {
		keepBytes = len(outJSON)
	}
	build := func(n int) string {
		partial := ""
		if n > 0 {
			partial = string(trimIncompleteTrailingUTF8([]byte(outJSON[:n])))
		}
		return marshalToolJSON(map[string]any{
			"truncated":       true,
			"budget_exceeded": true,
			"partial_output":  partial,
			"hint":            "本轮工具返回累计已达 28KB 上限，尾部内容已截断，请先基于当前信息做简短口语总结。",
		})
	}
	res := build(keepBytes)
	for len(res) > rem && keepBytes > 0 {
		keepBytes /= 2
		res = build(keepBytes)
	}
	*usedBytes = limitBytes
	return res
}

// ============================================================================
// Wave 2: Controlled Voice Question Answering & Two-Stage Auth Approval
// ============================================================================

type voicePublicWebGatewayContextKey struct{}

func withVoicePublicWebGateway(ctx context.Context, isWebGateway bool) context.Context {
	if !isWebGateway {
		return ctx
	}
	return context.WithValue(ctx, voicePublicWebGatewayContextKey{}, true)
}

func isVoicePublicWebGatewayContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(voicePublicWebGatewayContextKey{}).(bool)
	return v
}

type voicePendingQuestion struct {
	TargetWTPID  uint32
	TargetConvID string
	QuestionHash string
	AnswersSig   string
	ExpiresAt    time.Time
}

type voicePendingAuth struct {
	TargetWTPID uint32
	PromptID    string
	OptionKey   string
	ActionHash  string
	ExpiresAt   time.Time
}

type voiceAnswerQuestionItemArg struct {
	QuestionIndex   int      `json:"question_index"`
	SelectedOptions []string `json:"selected_options,omitempty"`
	CustomText      string   `json:"custom_text,omitempty"`
}

type voiceAnswerSessionQuestionArgs struct {
	WTPID         uint32                       `json:"wt_pid,omitempty"`
	TargetSession string                       `json:"target_session,omitempty"`
	QuestionHash  string                       `json:"question_hash"`
	Answers       []voiceAnswerQuestionItemArg `json:"answers"`
}

type voiceApproveSessionAuthArgs struct {
	WTPID         uint32 `json:"wt_pid,omitempty"`
	TargetSession string `json:"target_session,omitempty"`
	PromptID      string `json:"prompt_id"`
	OptionKey     string `json:"option_key"`
}

var (
	voiceQuestionHighRiskKeywords = []string{
		"删除", "格式化", "强推", "覆盖生产", "密码", "secret", "token", "release", "publish",
		"rm -rf", "reset --hard", "drop", "force",
	}
	voiceAuthHighRiskKeywords = []string{
		"rm -rf", "rm -fr", "force", "reset --hard", "delete", "drop", "sudo", "schtasks",
		"publish", "release", "push", "format", "chmod", "chown", "credential", "token", "secret",
		"删除", "强推", "格式化", "覆盖生产", "密码", "密钥",
	}
	voiceAuthConfirmNegateGuards = []string{
		"不要", "别", "不用", "不行", "不对", "不能", "算了", "取消", "拒绝", "不批准", "不允许", "不同意", "先不", "暂不",
		"等等", "等一下", "稍等", "再说", "看看", "看一下", "查一下", "核对", "先看", "但是", "不过", "可是", "还是", "换一个", "改一下",
		"吗", "呢", "?", "？", "么", "是不是", "要不要", "能不能", "可不可以",
		"cancel", "no", "not", "deny", "reject", "exit", "wait",
	}
	voiceAuthConfirmAffirmTokens = []string{
		"确认", "确定", "确认批准", "确认允许", "确认信任", "确认通过", "确认回答", "确认提交",
		"允许", "允许吧", "批准", "批准吧", "通过", "通过吧", "信任", "信任吧", "同意", "同意吧",
		"可以", "可以的", "好的", "好", "好吧", "行", "行吧", "嗯", "嗯好", "对", "是的", "没问题", "ok", "yes",
	}
	voiceAuthConfirmActionVerbs = []string{
		"确认批准", "确认允许", "确认信任", "确认通过", "确认回答", "确认提交", "确认执行",
		"批准", "允许", "信任", "同意", "确认",
	}
	voiceChineseOrdinals = map[string]int{
		"一": 1, "二": 2, "三": 3, "四": 4, "五": 5, "六": 6, "七": 7, "八": 8, "九": 9, "十": 10,
	}
)

func computeQuestionHash(convID string, pq *AgyPendingQuestion) string {
	if pq == nil || len(pq.Questions) == 0 {
		return ""
	}
	canon, err := json.Marshal(pq.Questions)
	if err != nil {
		return ""
	}
	raw := fmt.Sprintf("%s:%d:%s", strings.TrimSpace(convID), pq.Seq, string(canon))
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])[:16]
}

func computeAuthActionHash(p *PendingAuthPrompt, wtPID uint32, optionKey string) string {
	if p == nil {
		return ""
	}
	raw := fmt.Sprintf("%s|%d|%s|%s|%s|%s",
		strings.TrimSpace(p.PromptID),
		wtPID,
		strings.TrimSpace(p.Kind),
		strings.TrimSpace(p.Title),
		strings.TrimSpace(p.SourceHint),
		strings.TrimSpace(optionKey),
	)
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])[:16]
}

func isVoiceAuthRejectOptionKey(optionKey string) bool {
	switch strings.ToLower(strings.TrimSpace(optionKey)) {
	case "exit", "cancel", "deny", "reject", "no":
		return true
	default:
		return false
	}
}

func isHighRiskAuthText(texts ...string) bool {
	for _, t := range texts {
		norm := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(t))), " ")
		if norm == "" {
			continue
		}
		for _, kw := range voiceAuthHighRiskKeywords {
			if strings.Contains(norm, kw) {
				return true
			}
		}
	}
	return false
}

func isHighRiskQuestionText(texts ...string) bool {
	for _, t := range texts {
		norm := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(t))), " ")
		if norm == "" {
			continue
		}
		for _, kw := range voiceQuestionHighRiskKeywords {
			if strings.Contains(norm, kw) {
				return true
			}
		}
	}
	return false
}

func isVoiceAuthApproveConfirm(userText string) bool {
	raw := strings.TrimSpace(userText)
	if raw == "" || utf8.RuneCountInString(raw) > 32 {
		return false
	}
	low := strings.ToLower(raw)
	for _, guard := range voiceAuthConfirmNegateGuards {
		if strings.Contains(low, guard) {
			return false
		}
	}
	norm := strings.NewReplacer(
		" ", "", "\t", "", "\n", "", "\r", "",
		"，", "", "。", "", "！", "", "!", "", "、", "", "：", "", ":", "", "；", "", ";", "", ",", "", ".", "",
	).Replace(low)
	if norm == "" {
		return false
	}
	for _, tok := range voiceAuthConfirmAffirmTokens {
		if norm == tok {
			return true
		}
	}
	// Strip at most one polite lead-in prefix (e.g. "好的确认批准", "好，批准吧", "嗯可以") after all negative/question guards passed.
	core := norm
	for _, pfx := range []string{"没问题", "好的", "好吧", "行吧", "嗯好", "可以", "嗯", "好", "行"} {
		if strings.HasPrefix(norm, pfx) && len(norm) > len(pfx) {
			rest := norm[len(pfx):]
			for _, tok := range voiceAuthConfirmAffirmTokens {
				if rest == tok {
					return true
				}
			}
			core = rest
			break
		}
	}
	// Mildly allow short affirmative phrases with a concise object/particle (e.g. "确认允许这个",
	// "好的，批准这个操作吧", "确认信任此目录") while strictly requiring an explicit authorization verb.
	if utf8.RuneCountInString(core) <= 16 {
		for _, verb := range voiceAuthConfirmActionVerbs {
			if strings.HasPrefix(core, verb) && len(core) > len(verb) {
				obj := core[len(verb):]
				if utf8.RuneCountInString(obj) <= 10 {
					return true
				}
			}
		}
	}
	return false
}

func (vc *voiceConciergeManager) isActiveFedTurnPresent(wtPID uint32) bool {
	if vc == nil || wtPID == 0 {
		return false
	}
	if vc.isActiveFedTurnFn != nil {
		return vc.isActiveFedTurnFn(wtPID)
	}
	st, err := ReadActiveFedTurn(wtPID)
	return err == nil && st != nil
}

func (vc *voiceConciergeManager) isAuthPromptVoiceApprovable(wtPID uint32, p *PendingAuthPrompt, isPublicWeb bool) bool {
	if p == nil || isPublicWeb {
		return false
	}
	if p.Kind != "tui_confirm" {
		return false
	}
	if vc.isActiveFedTurnPresent(wtPID) {
		return false
	}
	if isHighRiskAuthText(p.Title, p.SourceHint) {
		return false
	}
	for _, opt := range p.Options {
		if isVoiceAuthRejectOptionKey(opt.Key) {
			continue
		}
		if isHighRiskAuthText(opt.Label, opt.RawLabel) {
			return false
		}
	}
	return true
}

func (vc *voiceConciergeManager) hasActivePendingVoiceAuth(sid string) bool {
	if vc == nil || sid == "" {
		return false
	}
	now := vc.now()
	vc.mu.Lock()
	defer vc.mu.Unlock()
	s, ok := vc.sessions[sid]
	if !ok || s == nil || s.PendingVoiceAuth == nil {
		return false
	}
	if now.After(s.PendingVoiceAuth.ExpiresAt) {
		s.PendingVoiceAuth = nil
		return false
	}
	return true
}

func (vc *voiceConciergeManager) clearPendingVoiceAuthIfNotConfirm(sid, userText string) {
	if vc == nil || sid == "" || isVoiceAuthApproveConfirm(userText) {
		return
	}
	vc.mu.Lock()
	if s, ok := vc.sessions[sid]; ok && s != nil && s.PendingVoiceAuth != nil {
		s.PendingVoiceAuth = nil
	}
	vc.mu.Unlock()
}

func (vc *voiceConciergeManager) hasActivePendingVoiceQuestion(sid string) bool {
	if vc == nil || sid == "" {
		return false
	}
	now := vc.now()
	vc.mu.Lock()
	defer vc.mu.Unlock()
	s, ok := vc.sessions[sid]
	if !ok || s == nil || s.PendingVoiceQuestion == nil {
		return false
	}
	if now.After(s.PendingVoiceQuestion.ExpiresAt) {
		s.PendingVoiceQuestion = nil
		return false
	}
	return true
}

func (vc *voiceConciergeManager) clearPendingVoiceQuestionIfNotConfirm(sid, userText string) {
	if vc == nil || sid == "" || isVoiceAuthApproveConfirm(userText) {
		return
	}
	vc.mu.Lock()
	if s, ok := vc.sessions[sid]; ok && s != nil && s.PendingVoiceQuestion != nil {
		s.PendingVoiceQuestion = nil
	}
	vc.mu.Unlock()
}

func parseVoiceOrdinalIndex(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(s); err == nil && n >= 1 {
		return n, true
	}
	s = strings.TrimPrefix(s, "选")
	s = strings.TrimPrefix(s, "选项")
	s = strings.TrimPrefix(s, "方案")
	s = strings.TrimPrefix(s, "第")
	s = strings.TrimSuffix(s, "项")
	s = strings.TrimSuffix(s, "个")
	s = strings.TrimSpace(s)
	if n, err := strconv.Atoi(s); err == nil && n >= 1 {
		return n, true
	}
	if n, ok := voiceChineseOrdinals[s]; ok {
		return n, true
	}
	return 0, false
}

func matchVoiceQuestionOptionIndex(options []string, rawChoice string) (int, bool) {
	choice := strings.TrimSpace(rawChoice)
	if choice == "" || len(options) == 0 {
		return -1, false
	}
	for i, opt := range options {
		if strings.TrimSpace(opt) == choice {
			return i, true
		}
	}
	for i, opt := range options {
		if strings.EqualFold(strings.TrimSpace(opt), choice) {
			return i, true
		}
	}
	if ord, ok := parseVoiceOrdinalIndex(choice); ok && ord >= 1 && ord <= len(options) {
		return ord - 1, true
	}
	return -1, false
}

func (vc *voiceConciergeManager) answerQuestion(
	ctx context.Context,
	convID string,
	wtPID uint32,
	questions []AgyQuestion,
	answers []agyAnswerItem,
) error {
	if vc.answerQuestionFn != nil {
		return vc.answerQuestionFn(ctx, convID, wtPID, questions, answers)
	}
	if prov, rawID := splitConvID(convID); prov == providerAStudio && vc.mgr != nil && vc.mgr.astudio != nil {
		return vc.mgr.astudio.AnswerWaiting(ctx, rawID, answers)
	}
	return sendAgyQuestionAnswers(wtPID, questions, answers)
}

func (vc *voiceConciergeManager) submitPendingAuth(promptID string, wtPID uint32, optionKey string) (int, error) {
	if vc.authSubmitFn != nil {
		return vc.authSubmitFn(promptID, wtPID, optionKey)
	}
	if vc.mgr == nil || vc.mgr.authPrompts == nil {
		return 503, errors.New("认证弹窗管理器不可用")
	}
	return vc.mgr.authPrompts.Submit(
		promptID,
		wtPID,
		false,
		false,
		map[string]string{"option_key": optionKey},
		sendSecretToWTBroker,
	)
}

func (vc *voiceConciergeManager) executeAnswerSessionQuestion(
	ctx context.Context,
	voiceSessionID string,
	args voiceAnswerSessionQuestionArgs,
) (string, bool) {
	fail := func(status, msg string, extra map[string]any) (string, bool) {
		doc := map[string]any{"ok": false, "status": status, "error": msg}
		for k, v := range extra {
			doc[k] = v
		}
		return marshalToolJSON(doc), false
	}

	tab, errMsg := vc.resolveExactLiveDraftTarget(ctx, args.WTPID, args.TargetSession)
	if errMsg != "" {
		return fail("error", errMsg, nil)
	}
	if tab.ConversationID == "" {
		return fail("question_expired", "目标会话当前没有可回答的待确认问题", nil)
	}
	parsed, err := vc.getTranscript(tab.ConversationID)
	if err != nil {
		return fail("question_expired", "读取目标会话问题状态失败", nil)
	}
	pq := findPendingQuestion(parsed.items)
	if pq == nil || len(pq.Questions) == 0 {
		return fail("question_expired", "目标会话当前没有待回答的问题，可能已过期或已被回答", nil)
	}

	liveHash := computeQuestionHash(tab.ConversationID, pq)
	if strings.TrimSpace(args.QuestionHash) == "" || strings.TrimSpace(args.QuestionHash) != liveHash {
		return fail("question_expired", "待回答问题已变化或过期，已拒绝提交，请重新核对最新问题后再回答", map[string]any{
			"live_question_hash": liveHash,
		})
	}
	if len(args.Answers) == 0 {
		return fail("invalid_answer", "缺少回答内容 answers", nil)
	}

	mapped := make([]agyAnswerItem, len(pq.Questions))
	answeredIdx := make([]bool, len(pq.Questions))
	needsConfirm := false
	var summaryParts []string

	for _, ans := range args.Answers {
		if ans.QuestionIndex < 0 || ans.QuestionIndex >= len(pq.Questions) {
			return fail("invalid_answer", fmt.Sprintf("question_index=%d 超出题目范围", ans.QuestionIndex), nil)
		}
		if answeredIdx[ans.QuestionIndex] {
			return fail("invalid_answer", fmt.Sprintf("question_index=%d 重复提交", ans.QuestionIndex), nil)
		}
		answeredIdx[ans.QuestionIndex] = true
		q := pq.Questions[ans.QuestionIndex]

		custom := strings.TrimSpace(ans.CustomText)
		if custom != "" {
			if containsForbiddenVoiceResetCommand(custom) {
				return fail("forbidden_command", "自定义回答禁止包含重置类指令（/clear、/reset、/new）", nil)
			}
			if utf8.RuneCountInString(custom) > voiceAnswerCustomTextMaxRunes {
				return fail("invalid_answer", "custom_text 超过 400 字上限", nil)
			}
			mapped[ans.QuestionIndex] = agyAnswerItem{
				UseOther:  true,
				OtherText: custom,
			}
			needsConfirm = true
			summaryParts = append(summaryParts, fmt.Sprintf("自定义回答「%s」", truncateRunes(scrubVoiceToolOutput(custom), 40)))
			continue
		}

		if len(ans.SelectedOptions) == 0 {
			return fail("invalid_option", fmt.Sprintf("第 %d 题未选择任何选项", ans.QuestionIndex+1), nil)
		}
		if !q.IsMultiSelect && len(ans.SelectedOptions) > 1 {
			return fail("invalid_option", fmt.Sprintf("第 %d 题为单选题，禁止多选", ans.QuestionIndex+1), nil)
		}
		seenOpt := make(map[int]bool, len(ans.SelectedOptions))
		indices := make([]int, 0, len(ans.SelectedOptions))
		chosenLabels := make([]string, 0, len(ans.SelectedOptions))
		for _, rawChoice := range ans.SelectedOptions {
			idx, ok := matchVoiceQuestionOptionIndex(q.Options, rawChoice)
			if !ok {
				return fail("invalid_option", fmt.Sprintf("第 %d 题选项「%s」不匹配任何候选选项", ans.QuestionIndex+1, truncateRunes(scrubVoiceToolOutput(rawChoice), 40)), nil)
			}
			if !seenOpt[idx] {
				seenOpt[idx] = true
				indices = append(indices, idx)
				chosenLabels = append(chosenLabels, q.Options[idx])
			}
		}
		if isHighRiskQuestionText(append([]string{q.Question}, chosenLabels...)...) {
			needsConfirm = true
		}
		mapped[ans.QuestionIndex] = agyAnswerItem{
			SelectedIndices: indices,
		}
		summaryParts = append(summaryParts, truncateRunes(scrubVoiceToolOutput(strings.Join(chosenLabels, "、")), 50))
	}

	for qi, ok := range answeredIdx {
		if !ok {
			return fail("invalid_answer", fmt.Sprintf("第 %d 题尚未提供回答", qi+1), nil)
		}
	}

	if needsConfirm {
		answersSigBytes, _ := json.Marshal(mapped)
		answersSig := string(answersSigBytes)
		meta := voiceTurnMetaFromContext(ctx)
		confirmed := false
		now := vc.now()
		if voiceSessionID != "" {
			vc.mu.Lock()
			if s, ok := vc.sessions[voiceSessionID]; ok && s != nil && s.PendingVoiceQuestion != nil {
				p := s.PendingVoiceQuestion
				if now.After(p.ExpiresAt) {
					s.PendingVoiceQuestion = nil
				} else if p.TargetWTPID == tab.WTPID && p.TargetConvID == tab.ConversationID &&
					p.QuestionHash == liveHash && p.AnswersSig == answersSig &&
					isVoiceAuthApproveConfirm(meta.UserText) {
					// Atomically consume pending state under lock to prevent concurrent double-submit into PTY.
					s.PendingVoiceQuestion = nil
					confirmed = true
				}
			}
			vc.mu.Unlock()
		}
		if !confirmed {
			if voiceSessionID != "" {
				vc.mu.Lock()
				s, ok := vc.sessions[voiceSessionID]
				if !ok {
					if len(vc.sessions) >= voiceMaxSessions {
						vc.evictOldestSessionLocked()
					}
					s = &voiceSession{ID: voiceSessionID, TargetWTPID: tab.WTPID}
					vc.sessions[voiceSessionID] = s
				}
				s.PendingVoiceQuestion = &voicePendingQuestion{
					TargetWTPID:  tab.WTPID,
					TargetConvID: tab.ConversationID,
					QuestionHash: liveHash,
					AnswersSig:   answersSig,
					ExpiresAt:    now.Add(voicePendingQuestionTTL),
				}
				s.UpdatedAt = now
				vc.mu.Unlock()
			}
			summary := strings.Join(summaryParts, "；")
			return marshalToolJSON(map[string]any{
				"ok":            false,
				"status":        "need_voice_confirm",
				"wt_pid":        tab.WTPID,
				"question_hash": liveHash,
				"summary":       summary,
				"instruction":   fmt.Sprintf("该回答涉及高危关键词或自定义文本，需要用户二次口头确认。请简短朗读即将提交的答案「%s」，请用户明确说确认后再提交。", summary),
			}), true
		}
	}

	if err := vc.answerQuestion(ctx, tab.ConversationID, tab.WTPID, pq.Questions, mapped); err != nil {
		return fail("error", "提交问题回答失败: "+scrubVoiceToolOutput(err.Error()), nil)
	}

	if voiceSessionID != "" {
		vc.mu.Lock()
		if s, ok := vc.sessions[voiceSessionID]; ok && s != nil {
			s.PendingVoiceQuestion = nil
		}
		vc.mu.Unlock()
	}
	if vc.mgr != nil {
		vc.mgr.recordTabInput(tab.WTPID)
		if vc.mgr.dismissed != nil {
			vc.mgr.dismissed.Clear(tab.ConversationID, tab.WTPID)
		}
		vc.mgr.notify()
	}
	vc.invalidateFocusSnapshot(tab.WTPID)

	summary := strings.Join(summaryParts, "；")
	return marshalToolJSON(map[string]any{
		"ok":            true,
		"status":        "answered",
		"wt_pid":        tab.WTPID,
		"question_hash": liveHash,
		"summary":       summary,
		"instruction":   fmt.Sprintf("已把你的选择「%s」提交给目标会话，请简短口语告知用户已选好并继续推进。", summary),
	}), true
}

func (vc *voiceConciergeManager) executeApproveSessionAuth(
	ctx context.Context,
	voiceSessionID string,
	args voiceApproveSessionAuthArgs,
) (string, bool) {
	fail := func(status, msg string, extra map[string]any) (string, bool) {
		doc := map[string]any{"ok": false, "status": status, "error": msg}
		for k, v := range extra {
			doc[k] = v
		}
		return marshalToolJSON(doc), false
	}

	tab, errMsg := vc.resolveExactLiveDraftTarget(ctx, args.WTPID, args.TargetSession)
	if errMsg != "" {
		return fail("error", errMsg, nil)
	}

	// Context Fail-Closed gate: NEVER allow voice auth approval over public web gateway or active federated turns.
	if isVoicePublicWebGatewayContext(ctx) {
		return fail("blocked_context", "安全策略禁止在临时公网 Web 会话中通过语音审批权限，请在桌面或配对手机端操作", nil)
	}
	if vc.isActiveFedTurnPresent(tab.WTPID) {
		return fail("blocked_context", "当前会话正处于活跃跨机协作回合，安全策略禁止语音审批权限，请亲自核对屏幕操作", nil)
	}

	clearPendingAuth := func() {
		if voiceSessionID == "" {
			return
		}
		vc.mu.Lock()
		if s, ok := vc.sessions[voiceSessionID]; ok && s != nil {
			s.PendingVoiceAuth = nil
		}
		vc.mu.Unlock()
	}

	live := vc.getPendingAuthForWT(tab.WTPID)
	if live == nil {
		clearPendingAuth()
		return fail("no_pending_auth", "目标会话当前没有待处理的权限确认弹窗", nil)
	}

	reqPromptID := strings.TrimSpace(args.PromptID)
	if reqPromptID == "" {
		clearPendingAuth()
		return fail("invalid_prompt_id", "缺少必填参数 prompt_id，请先核对当前权限弹窗编号", map[string]any{
			"live_prompt_id": live.PromptID,
		})
	}
	if reqPromptID != live.PromptID {
		clearPendingAuth()
		return fail("auth_prompt_changed", "权限确认弹窗已变更，已拒绝执行，请重新查看最新弹窗", map[string]any{
			"live_prompt_id": live.PromptID,
		})
	}

	// Kind Fail-Closed gate: askpass / pty_secret / oauth_handoff are NEVER allowed via voice.
	if live.Kind != "tui_confirm" {
		clearPendingAuth()
		return fail("blocked_high_risk", "涉及密码或账号登录，安全策略不允许语音代填，请直接在手机屏幕上输入", map[string]any{
			"kind":        live.Kind,
			"instruction": "请直接告知用户「涉及密码或账号登录，安全策略不允许语音代填，请直接在手机屏幕上输入」。",
		})
	}

	optKey := strings.TrimSpace(args.OptionKey)
	var matchedOpt *PendingAuthOption
	for i := range live.Options {
		if live.Options[i].Key == optKey {
			cp := live.Options[i]
			matchedOpt = &cp
			break
		}
	}
	if matchedOpt == nil {
		return fail("invalid_option", "option_key 未精确命中当前权限弹窗的任何选项", nil)
	}

	isReject := isVoiceAuthRejectOptionKey(matchedOpt.Key)
	if !isReject && isHighRiskAuthText(live.Title, live.SourceHint, matchedOpt.Label, matchedOpt.RawLabel) {
		clearPendingAuth()
		return fail("blocked_high_risk", "该权限确认命中高危操作黑名单，安全策略禁止语音批准，仅允许语音拒绝或在手机屏幕亲自点按", map[string]any{
			"instruction": "请告知用户该弹窗涉及高危操作，安全策略不允许语音批准，请到手机屏幕上亲自点按，或者说「拒绝」让我帮你取消。",
		})
	}

	liveHash := computeAuthActionHash(live, tab.WTPID, matchedOpt.Key)
	meta := voiceTurnMetaFromContext(ctx)

	if !isReject {
		// Mandatory two-stage action_hash confirmation: NEVER auto-approve in a single turn.
		now := vc.now()
		stage2Authorized := false
		toctouChanged := false

		if voiceSessionID != "" {
			vc.mu.Lock()
			if s, ok := vc.sessions[voiceSessionID]; ok && s != nil && s.PendingVoiceAuth != nil {
				p := s.PendingVoiceAuth
				if now.After(p.ExpiresAt) {
					s.PendingVoiceAuth = nil
				} else if p.TargetWTPID == tab.WTPID {
					if p.PromptID != live.PromptID || p.ActionHash != liveHash {
						// Prompt swapped or mutated between Stage 1 and Stage 2 -> fail-closed TOCTOU reject!
						s.PendingVoiceAuth = nil
						toctouChanged = true
					} else if p.OptionKey == matchedOpt.Key && isVoiceAuthApproveConfirm(meta.UserText) {
						// Atomically consume pending auth under lock to prevent concurrent double-submit.
						s.PendingVoiceAuth = nil
						stage2Authorized = true
					}
				}
			}
			vc.mu.Unlock()
		}

		if toctouChanged {
			return fail("auth_prompt_changed", "检测到权限弹窗内容或编号在确认期间发生变化，已出于安全原因拒绝执行，请重新核对最新弹窗", map[string]any{
				"live_prompt_id": live.PromptID,
			})
		}

		if !stage2Authorized {
			if voiceSessionID != "" {
				vc.mu.Lock()
				s, ok := vc.sessions[voiceSessionID]
				if !ok {
					if len(vc.sessions) >= voiceMaxSessions {
						vc.evictOldestSessionLocked()
					}
					s = &voiceSession{ID: voiceSessionID, TargetWTPID: tab.WTPID}
					vc.sessions[voiceSessionID] = s
				}
				s.PendingVoiceAuth = &voicePendingAuth{
					TargetWTPID: tab.WTPID,
					PromptID:    live.PromptID,
					OptionKey:   matchedOpt.Key,
					ActionHash:  liveHash,
					ExpiresAt:   now.Add(voicePendingAuthTTL),
				}
				s.UpdatedAt = now
				vc.mu.Unlock()
			}
			actionSummary := truncateRunes(scrubVoiceToolOutput(strings.TrimSpace(
				strings.Join([]string{live.Title, live.SourceHint, matchedOpt.Label}, " · "),
			)), 140)
			return marshalToolJSON(map[string]any{
				"ok":             false,
				"status":         "need_voice_confirm",
				"wt_pid":         tab.WTPID,
				"prompt_id":      live.PromptID,
				"option_key":     matchedOpt.Key,
				"action_hash":    liveHash,
				"action_summary": actionSummary,
				"instruction":    fmt.Sprintf("已挂起权限审批待二次确认。请简短口语朗读真实操作摘要「%s」，请用户明确回复确认后再放行，绝不要声称已经批准。", actionSummary),
			}), true
		}
	}

	// Stage 2 final live re-check right before Submit to close any remaining TOCTOU window.
	liveCheck := vc.getPendingAuthForWT(tab.WTPID)
	if liveCheck == nil || liveCheck.PromptID != live.PromptID || computeAuthActionHash(liveCheck, tab.WTPID, matchedOpt.Key) != liveHash {
		clearPendingAuth()
		return fail("auth_prompt_changed", "权限确认弹窗在提交前已变化或消失，已拒绝执行", nil)
	}

	if _, err := vc.submitPendingAuth(liveCheck.PromptID, tab.WTPID, matchedOpt.Key); err != nil {
		clearPendingAuth()
		return fail("error", "提交权限操作失败: "+scrubVoiceToolOutput(err.Error()), nil)
	}

	clearPendingAuth()
	vc.invalidateFocusSnapshot(tab.WTPID)
	if vc.mgr != nil {
		vc.mgr.notify()
	}

	statusStr := "approved"
	instruction := fmt.Sprintf("已帮你批准「%s」，请简短口语回执已放行。", truncateRunes(scrubVoiceToolOutput(matchedOpt.Label), 32))
	if isReject {
		statusStr = "rejected"
		instruction = fmt.Sprintf("已帮你拒绝/取消该权限弹窗（%s），请简短口语回执。", truncateRunes(scrubVoiceToolOutput(matchedOpt.Label), 32))
	}
	log.Printf("[voice] approve_session_auth status=%s wt_pid=%d prompt_id=%s kind=%s option=%s action_hash=%s",
		statusStr, tab.WTPID, liveCheck.PromptID, liveCheck.Kind, matchedOpt.Key, liveHash)

	return marshalToolJSON(map[string]any{
		"ok":          true,
		"status":      statusStr,
		"wt_pid":      tab.WTPID,
		"prompt_id":   liveCheck.PromptID,
		"option_key":  matchedOpt.Key,
		"action_hash": liveHash,
		"instruction": instruction,
	}), true
}
