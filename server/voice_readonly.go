package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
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
	voiceMaxSaveDraftPerTurn    = 1
	voiceDraftReplaceConfirmTTL = 2 * time.Minute
	voiceMaxTurnToolOutputBytes = 28 * 1024
	voiceMaxDraftUndoEntries    = 32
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

func (vc *voiceConciergeManager) hasPendingAuthReadOnly(wtPID uint32, tabFallback bool) bool {
	if vc != nil && vc.mgr != nil && vc.mgr.authPrompts != nil && wtPID != 0 {
		return vc.mgr.authPrompts.GetForWT(wtPID) != nil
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
// len(out) <= maxBytes (2200B UTF-8) by progressively trimming lower-priority sections:
// other_active_sessions -> recent_turns -> pending_items -> brief arrays/summary strings.
func marshalFocusSnapshotWithBudget(
	sessionObj map[string]any,
	queueObj map[string]any,
	recent []map[string]any,
	others []map[string]any,
	maxBytes int,
) string {
	if maxBytes <= 0 {
		maxBytes = voiceFocusSnapshotMaxBytes
	}
	build := func(r []map[string]any, o []map[string]any) string {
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
		return marshalToolJSON(payload)
	}

	out := build(recent, others)
	if len(out) <= maxBytes {
		return out
	}

	// 1. Progressively trim other_active_sessions (keep urgent/busy ones first, drop tail).
	curOthers := others
	for _, capN := range []int{6, 3, 1, 0} {
		if len(curOthers) > capN {
			curOthers = curOthers[:capN]
			out = build(recent, curOthers)
			if len(out) <= maxBytes {
				return out
			}
		}
	}

	// 2. Progressively trim recent_turns content runes and count.
	curRecent := make([]map[string]any, len(recent))
	for i := range recent {
		cp := make(map[string]any, len(recent[i]))
		for k, v := range recent[i] {
			cp[k] = v
		}
		curRecent[i] = cp
	}
	for _, maxR := range []int{80, 40} {
		for i := range curRecent {
			if c, ok := curRecent[i]["content"].(string); ok {
				curRecent[i]["content"] = truncateRunes(c, maxR)
			}
		}
		out = build(curRecent, curOthers)
		if len(out) <= maxBytes {
			return out
		}
	}
	if len(curRecent) > 1 {
		curRecent = curRecent[len(curRecent)-1:]
		out = build(curRecent, curOthers)
		if len(out) <= maxBytes {
			return out
		}
	}
	curRecent = nil
	out = build(curRecent, curOthers)
	if len(out) <= maxBytes {
		return out
	}

	// 3. Trim queue pending_items & brief lists while preserving session + busy_breakdown core.
	if items, ok := queueObj["pending_items"].([]QueueStatusItem); ok && len(items) > 0 {
		for _, capN := range []int{2, 0} {
			if len(items) > capN {
				queueObj["pending_items"] = items[:capN]
				out = build(nil, nil)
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
	out = build(nil, nil)
	if len(out) <= maxBytes {
		return out
	}
	// Final safeguard: drop in_progress summary if extraordinarily verbose.
	delete(queueObj, "in_progress")
	return build(nil, nil)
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
	// Trim other_active_sessions / recent_turns if live patch pushed bytes over 2200.
	delete(doc, "other_active_sessions")
	out = marshalToolJSON(doc)
	if len(out) <= voiceFocusSnapshotMaxBytes {
		return out
	}
	delete(doc, "recent_turns")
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
		if vc.mgr != nil && vc.mgr.authPrompts != nil && tab.WTPID != 0 {
			if ap := vc.mgr.authPrompts.GetForWT(tab.WTPID); ap != nil {
				optLabels := make([]string, 0, len(ap.Options))
				for _, opt := range ap.Options {
					if lbl := truncateRunes(scrubVoiceToolOutput(opt.Label), 40); lbl != "" {
						optLabels = append(optLabels, lbl)
					}
				}
				act["auth_prompt"] = map[string]any{
					"prompt_id":    ap.PromptID,
					"kind":         ap.Kind,
					"title":        truncateRunes(scrubVoiceToolOutput(ap.Title), 100),
					"source_hint":  truncateRunes(scrubVoiceToolOutput(ap.SourceHint), 100),
					"process_name": truncateRunes(scrubVoiceToolOutput(ap.ProcessName), 40),
					"options":      optLabels,
				}
			}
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
		return vc.toolReadSessionConversationRecent(ctx, args)
	case "search":
		return vc.toolReadSessionConversationSearch(ctx, args)
	default:
		return marshalToolJSON(map[string]any{"error": "mode 仅支持 recent 或 search"})
	}
}

func (vc *voiceConciergeManager) toolReadSessionConversationRecent(ctx context.Context, args voiceReadConversationArgs) string {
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
	if tab.ConversationID != "" {
		if parsed, err := vc.getTranscript(tab.ConversationID); err == nil {
			parsedItems = parsed.items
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
	}

	// Always surface unanswered ask_question options so the user can answer by voice.
	var pendingQuestions []AgyQuestion
	if pq := findPendingQuestion(parsedItems); pq != nil && len(pq.Questions) > 0 {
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
		}
		return marshalToolJSON(doc)
	}

	resJSON := buildPayload(outItems)
	for len(resJSON) > voiceReadConvMaxBytes && len(outItems) > 1 {
		outItems = outItems[1:]
		truncated = true
		resJSON = buildPayload(outItems)
	}
	if len(resJSON) > voiceReadConvMaxBytes && len(outItems) == 1 {
		outItems[0].Content = truncateRunes(outItems[0].Content, 160)
		truncated = true
		resJSON = buildPayload(outItems)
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

type voiceFocusStateEvent struct {
	WTPID                uint32 `json:"wt_pid"`
	ConversationID       string `json:"conversation_id,omitempty"`
	EffectiveRunState    string `json:"effective_run_state"`
	MainRunState         string `json:"main_run_state"`
	BusyKind             string `json:"busy_kind"`
	StateReason          string `json:"state_reason,omitempty"`
	RunningSubagents     int    `json:"running_subagents"`
	RunningBgTasks       int    `json:"running_bg_tasks"`
	WaitingTimers        int    `json:"waiting_timers"`
	HasPendingAuthPrompt bool   `json:"has_pending_auth_prompt"`
	PendingQueueCount    int    `json:"pending_queue_count"`
	HasDraft             bool   `json:"has_draft"`
	SummaryCN            string `json:"summary_cn"`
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

func (vc *voiceConciergeManager) buildFocusStateEvent(focusWTPID uint32) (*voiceFocusStateEvent, string) {
	if vc == nil || focusWTPID == 0 {
		return nil, ""
	}
	tab, ok := vc.findTabByPIDLiveForPush(focusWTPID)
	if !ok {
		return nil, ""
	}
	hasAuth := vc.hasPendingAuthReadOnly(tab.WTPID, tab.HasPendingAuth)
	hasDraft := vc.hasDraftReadOnly(tab.ConversationID, tab.WTPID)
	pendingQ := vc.pendingQueueCountReadOnly(tab.ConversationID, tab.WTPID, tab.PendingQueueCount)
	bd := buildVoiceBusyBreakdown(tab, hasAuth, false)
	busyKind := computeVoiceBusyKind(tab, hasAuth)
	eff := normalizeVoiceFiveState(tab.RunState)
	if hasAuth {
		eff = stateNeedsReview
	}
	ev := &voiceFocusStateEvent{
		WTPID:                tab.WTPID,
		ConversationID:       tab.ConversationID,
		EffectiveRunState:    eff,
		MainRunState:         effectiveMainRunState(tab),
		BusyKind:             busyKind,
		StateReason:          truncateRunes(scrubVoiceToolOutput(strings.TrimSpace(tab.StateReason)), 64),
		RunningSubagents:     tab.RunningSubagents,
		RunningBgTasks:       tab.RunningTasks,
		WaitingTimers:        tab.WaitingTimers,
		HasPendingAuthPrompt: hasAuth,
		PendingQueueCount:    pendingQ,
		HasDraft:             hasDraft,
		SummaryCN:            bd.SummaryCN,
	}
	sig := fmt.Sprintf("%d|%s|%s|%s|%s|%s|%d|%d|%d|%t|%d|%t|%s",
		ev.WTPID, ev.ConversationID, ev.EffectiveRunState, ev.MainRunState, ev.BusyKind, ev.StateReason,
		ev.RunningSubagents, ev.RunningBgTasks, ev.WaitingTimers, ev.HasPendingAuthPrompt,
		ev.PendingQueueCount, ev.HasDraft, ev.SummaryCN)
	return ev, sig
}

// ============================================================================
// Phase 2: save_to_input_draft (Soft Draft Persistence + Overwrite Gate + SSE)
// ============================================================================

type voiceSaveToInputDraftArgs struct {
	TargetSession string `json:"target_session,omitempty"`
	WTPID         uint32 `json:"wt_pid,omitempty"`
	Text          string `json:"text"`
	Mode          string `json:"mode,omitempty"` // "append" (default) | "replace"
}

type voiceDraftUpdatedEvent struct {
	WTPID          uint32 `json:"wt_pid"`
	ConversationID string `json:"conversation_id,omitempty"`
	Mode           string `json:"mode"` // "append" | "replace"
	DraftChars     int    `json:"draft_chars"`
	Preview        string `json:"preview"`
	UpdatedAtMs    int64  `json:"updated_at_ms"`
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
	Status               string // "draft_saved" | "need_replace_confirm" | "error"
	TargetWTPID          uint32
	TargetSpokenName     string
	ExistingDraftPreview string
	ErrorMessage         string
	DraftEvent           *voiceDraftUpdatedEvent
	CountedAction        bool // true when save_to_input_draft completed a valid call (saved or need_replace_confirm)
}

type voiceTurnActionState struct {
	proposesUsed   int
	saveDraftsUsed int
	analysesUsed   int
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
)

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

	mode := strings.ToLower(strings.TrimSpace(args.Mode))
	if mode == "" {
		mode = "append"
	}
	if mode != "append" && mode != "replace" {
		return fail("mode 仅支持 append 或 replace")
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
		if mode == "append" {
			finalText = existingText + "\n\n" + rawText
			if len(finalText) > maxDraftTextBytes {
				return fail(fmt.Sprintf("追加后草稿总长超过 %d KB 上限，请先整理精简", maxDraftTextBytes/1024))
			}
		} else {
			// Deterministic server-side overwrite gate: NEVER blindly trust LLM's mode="replace".
			allowReplace := hasExplicitVoiceDraftOverwriteIntent(meta.UserText)
			if !allowReplace && voiceSessionID != "" {
				now := vc.now()
				vc.mu.Lock()
				if s, ok := vc.sessions[voiceSessionID]; ok && s != nil && s.PendingDraftReplace != nil {
					p := s.PendingDraftReplace
					if !now.After(p.ExpiresAt) && p.TargetWTPID == tab.WTPID && p.TargetConvID == tab.ConversationID &&
						isVoiceDraftReplaceConfirm(meta.UserText) {
						allowReplace = true
					}
				}
				vc.mu.Unlock()
			}
			if !allowReplace {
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
				outJSON := marshalToolJSON(map[string]any{
					"ok":                     false,
					"status":                 "need_replace_confirm",
					"wt_pid":                 tab.WTPID,
					"conversation_id":        tab.ConversationID,
					"existing_draft_chars":   utf8.RuneCountInString(existingText),
					"existing_draft_preview": existingPreview,
					"instruction":            "目标会话已有非空草稿，服务端拒绝未经用户明确确认直接覆盖。请先简短口语告知现有草稿内容摘要，询问用户是要追加在后面还是直接覆盖，绝不要问要发吗。",
				})
				return voiceSaveDraftResult{
					OutJSON:              outJSON,
					Status:               "need_replace_confirm",
					TargetWTPID:          tab.WTPID,
					TargetSpokenName:     voiceTabSpokenName(tab),
					ExistingDraftPreview: existingPreview,
					CountedAction:        true,
				}
			}
			// Overwrite authorized: keep 1 in-memory undo snapshot before replacing.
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
