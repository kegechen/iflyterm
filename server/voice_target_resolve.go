package main

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type voiceTurnMetaContextKey struct{}

type voiceTurnContextMeta struct {
	FocusWTPID uint32
	UserText   string
}

func withVoiceTurnMeta(ctx context.Context, focusWTPID uint32, userText string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, voiceTurnMetaContextKey{}, voiceTurnContextMeta{
		FocusWTPID: focusWTPID,
		UserText:   strings.TrimSpace(userText),
	})
}

func voiceTurnMetaFromContext(ctx context.Context) voiceTurnContextMeta {
	if ctx == nil {
		return voiceTurnContextMeta{}
	}
	m, _ := ctx.Value(voiceTurnMetaContextKey{}).(voiceTurnContextMeta)
	return m
}

type voiceTurnIDContextKey struct{}

func withVoiceTurnID(ctx context.Context, turnID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, voiceTurnIDContextKey{}, strings.TrimSpace(turnID))
}

func voiceTurnIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(voiceTurnIDContextKey{}).(string)
	return strings.TrimSpace(id)
}

type voiceClientEnvContextKey struct{}

func withVoiceClientEnv(ctx context.Context, env voiceClientEnv) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, voiceClientEnvContextKey{}, env)
}

func voiceClientEnvFromContext(ctx context.Context) (voiceClientEnv, bool) {
	if ctx == nil {
		return voiceClientEnv{}, false
	}
	env, ok := ctx.Value(voiceClientEnvContextKey{}).(voiceClientEnv)
	return env, ok
}

func voiceTabDisplayName(tab AgyTabSummary) string {
	if a := strings.TrimSpace(tab.Alias); a != "" {
		return "@" + strings.TrimPrefix(a, "@")
	}
	if tab.Role != nil && strings.TrimSpace(tab.Role.Name) != "" {
		return strings.TrimSpace(tab.Role.Name)
	}
	if t := strings.TrimSpace(tab.Title); t != "" {
		return truncateRunes(cleanSpokenText(t), 20)
	}
	if sc := voiceShortCode(tab.ConversationID, tab.WTPID); sc != "" {
		return "#" + sc
	}
	return fmt.Sprintf("会话%d", tab.WTPID)
}

func voiceTabSpokenName(tab AgyTabSummary) string {
	if a := strings.TrimSpace(tab.Alias); a != "" {
		return strings.TrimPrefix(a, "@")
	}
	if tab.Role != nil && strings.TrimSpace(tab.Role.Name) != "" {
		return strings.TrimSpace(tab.Role.Name)
	}
	if t := strings.TrimSpace(tab.Title); t != "" {
		return truncateRunes(cleanSpokenText(t), 18)
	}
	if sc := voiceShortCode(tab.ConversationID, tab.WTPID); sc != "" {
		return sc + "号会话"
	}
	return "目标会话"
}

func voiceDraftMatchesFocus(d *voicePendingDispatch, focusWTPID uint32) bool {
	if d == nil {
		return false
	}
	if focusWTPID == 0 {
		return true
	}
	if d.TargetWTPID == focusWTPID {
		return true
	}
	return d.OriginFocusWTPID > 0 && d.OriginFocusWTPID == focusWTPID
}

func normalizeVoiceSessionQueryToken(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, `"'「」【】()（）<>《》`)
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "@")
	s = strings.TrimPrefix(s, "#")
	s = strings.TrimSpace(s)
	for _, suf := range []string{"号会话", "这个会话", "那个会话", "的会话", "会话", "窗口", "那边"} {
		if strings.HasSuffix(s, suf) && len([]rune(s)) > len([]rune(suf)) {
			s = strings.TrimSpace(strings.TrimSuffix(s, suf))
		}
	}
	return strings.ToLower(s)
}

func voiceTabMatchesExactName(tab AgyTabSummary, normQuery string) bool {
	if normQuery == "" {
		return false
	}
	if a := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(tab.Alias, "@"))); a != "" && a == normQuery {
		return true
	}
	if m := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(tab.MentionLabel, "@"))); m != "" && m == normQuery {
		return true
	}
	if sc := strings.ToLower(strings.TrimSpace(voiceShortCode(tab.ConversationID, tab.WTPID))); sc != "" && sc == normQuery {
		return true
	}
	if tab.Role != nil {
		if rn := strings.ToLower(strings.TrimSpace(tab.Role.Name)); rn != "" && rn == normQuery {
			return true
		}
		if rid := strings.ToLower(strings.TrimSpace(tab.Role.RoleID)); rid != "" && rid == normQuery {
			return true
		}
	}
	return false
}

func formatVoiceActiveSessionChoices(tabs []AgyTabSummary) string {
	if len(tabs) == 0 {
		return "暂无活跃会话"
	}
	var parts []string
	for _, t := range tabs {
		if len(parts) >= 8 {
			break
		}
		sc := voiceShortCode(t.ConversationID, t.WTPID)
		label := voiceTabDisplayName(t)
		if sc != "" && !strings.Contains(label, sc) {
			parts = append(parts, fmt.Sprintf("%s(#%s, pid=%d)", label, sc, t.WTPID))
		} else {
			parts = append(parts, fmt.Sprintf("%s(pid=%d)", label, t.WTPID))
		}
	}
	return strings.Join(parts, "、")
}

// resolveVoiceTargetSessionByName matches a user- or model-supplied session identifier
// (e.g. "@小助手", "小助手", "#7001", "31552", "UI", "架构师") against active tabs.
// Returns (tab, found, errMsg). When errMsg != "", callers MUST NOT fall back to focusWTPID.
func resolveVoiceTargetSessionByName(tabs []AgyTabSummary, rawQuery string) (AgyTabSummary, bool, string) {
	q := strings.TrimSpace(rawQuery)
	if q == "" {
		return AgyTabSummary{}, false, ""
	}
	norm := normalizeVoiceSessionQueryToken(q)
	if norm == "" {
		return AgyTabSummary{}, false, ""
	}

	// 1. Exact numeric wt_pid match.
	if pidVal, err := strconv.ParseUint(norm, 10, 32); err == nil && pidVal > 0 {
		for _, t := range tabs {
			if t.WTPID == uint32(pidVal) {
				return t, true, ""
			}
		}
	}

	// 2. Exact short_code / conversation_id prefix (>=4 chars).
	var shortMatches []AgyTabSummary
	for _, t := range tabs {
		sc := strings.ToLower(strings.TrimSpace(voiceShortCode(t.ConversationID, t.WTPID)))
		cid := strings.ToLower(strings.TrimSpace(t.ConversationID))
		if (sc != "" && sc == norm) || (len(norm) >= 4 && cid != "" && strings.HasPrefix(cid, norm)) {
			shortMatches = append(shortMatches, t)
		}
	}
	if len(shortMatches) == 1 {
		return shortMatches[0], true, ""
	}
	if len(shortMatches) > 1 {
		return AgyTabSummary{}, false, fmt.Sprintf("「%s」匹配到多个活跃会话：%s，请明确指定哪一个", q, formatVoiceActiveSessionChoices(shortMatches))
	}

	// 3. Exact Alias or MentionLabel match (case-insensitive, '@' stripped).
	var aliasMatches []AgyTabSummary
	for _, t := range tabs {
		a := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(t.Alias, "@")))
		m := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(t.MentionLabel, "@")))
		if (a != "" && a == norm) || (m != "" && m == norm) {
			aliasMatches = append(aliasMatches, t)
		}
	}
	if len(aliasMatches) == 1 {
		return aliasMatches[0], true, ""
	}
	if len(aliasMatches) > 1 {
		return AgyTabSummary{}, false, fmt.Sprintf("别名「%s」匹配到多个活跃会话：%s，请说明具体短码", q, formatVoiceActiveSessionChoices(aliasMatches))
	}

	// 4. Exact Role Name / RoleID match.
	var roleMatches []AgyTabSummary
	for _, t := range tabs {
		if t.Role == nil {
			continue
		}
		rn := strings.ToLower(strings.TrimSpace(t.Role.Name))
		rid := strings.ToLower(strings.TrimSpace(t.Role.RoleID))
		if (rn != "" && rn == norm) || (rid != "" && rid == norm) {
			roleMatches = append(roleMatches, t)
		}
	}
	if len(roleMatches) == 1 {
		return roleMatches[0], true, ""
	}
	if len(roleMatches) > 1 {
		return AgyTabSummary{}, false, fmt.Sprintf("角色「%s」匹配到多个活跃会话：%s，请说明具体会话别名或短码", q, formatVoiceActiveSessionChoices(roleMatches))
	}

	// 5. Unique fuzzy match across Alias, Role.Name, Title, ProjectDir.
	if len([]rune(norm)) >= 2 {
		var fuzzyMatches []AgyTabSummary
		for _, t := range tabs {
			a := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(t.Alias, "@")))
			title := strings.ToLower(strings.TrimSpace(t.Title))
			proj := strings.ToLower(strings.TrimSpace(filepath.Base(strings.TrimSpace(t.Cwd))))
			roleName := ""
			if t.Role != nil {
				roleName = strings.ToLower(strings.TrimSpace(t.Role.Name))
			}
			if (a != "" && strings.Contains(a, norm)) ||
				(roleName != "" && strings.Contains(roleName, norm)) ||
				(title != "" && strings.Contains(title, norm)) ||
				(proj != "" && proj == norm) {
				fuzzyMatches = append(fuzzyMatches, t)
			}
		}
		if len(fuzzyMatches) == 1 {
			return fuzzyMatches[0], true, ""
		}
		if len(fuzzyMatches) > 1 {
			return AgyTabSummary{}, false, fmt.Sprintf("「%s」匹配到多个活跃会话：%s，请确认要发给哪一个", q, formatVoiceActiveSessionChoices(fuzzyMatches))
		}
	}

	return AgyTabSummary{}, false, fmt.Sprintf("未在当前活跃会话中找到「%s」（当前活跃会话：%s），未向当前主会话发送，请确认目标会话名称", q, formatVoiceActiveSessionChoices(tabs))
}

// resolveVoiceTargetSessionExact strictly matches ONLY exact wt_pid, exact short_code (or >=4-char
// conversation_id prefix), or exact Alias/MentionLabel. It intentionally omits fuzzy title/project/role
// substring matching so draft writes (save_to_input_draft) can never land in the wrong session.
func resolveVoiceTargetSessionExact(tabs []AgyTabSummary, rawQuery string) (AgyTabSummary, bool, string) {
	q := strings.TrimSpace(rawQuery)
	if q == "" {
		return AgyTabSummary{}, false, ""
	}
	norm := normalizeVoiceSessionQueryToken(q)
	if norm == "" {
		return AgyTabSummary{}, false, fmt.Sprintf("无法识别精确目标会话「%s」，请提供准确的别名、短码或 wt_pid", q)
	}

	// 1. Exact numeric wt_pid match.
	if pidVal, err := strconv.ParseUint(norm, 10, 32); err == nil && pidVal > 0 {
		for _, t := range tabs {
			if t.WTPID == uint32(pidVal) {
				return t, true, ""
			}
		}
		return AgyTabSummary{}, false, fmt.Sprintf("未找到 wt_pid=%d 的存活活跃会话，未写入草稿", pidVal)
	}

	// 2. Exact short_code / conversation_id prefix (>=4 chars).
	var shortMatches []AgyTabSummary
	for _, t := range tabs {
		sc := strings.ToLower(strings.TrimSpace(voiceShortCode(t.ConversationID, t.WTPID)))
		cid := strings.ToLower(strings.TrimSpace(t.ConversationID))
		if (sc != "" && sc == norm) || (len(norm) >= 4 && cid != "" && strings.HasPrefix(cid, norm)) {
			shortMatches = append(shortMatches, t)
		}
	}
	if len(shortMatches) == 1 {
		return shortMatches[0], true, ""
	}
	if len(shortMatches) > 1 {
		return AgyTabSummary{}, false, fmt.Sprintf("短码「%s」匹配到多个活跃会话：%s，请明确指定完整短码或 wt_pid", q, formatVoiceActiveSessionChoices(shortMatches))
	}

	// 3. Exact Alias or MentionLabel match (case-insensitive, '@' stripped).
	var aliasMatches []AgyTabSummary
	for _, t := range tabs {
		a := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(t.Alias, "@")))
		m := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(t.MentionLabel, "@")))
		if (a != "" && a == norm) || (m != "" && m == norm) {
			aliasMatches = append(aliasMatches, t)
		}
	}
	if len(aliasMatches) == 1 {
		return aliasMatches[0], true, ""
	}
	if len(aliasMatches) > 1 {
		return AgyTabSummary{}, false, fmt.Sprintf("别名「%s」匹配到多个活跃会话：%s，请说明具体短码", q, formatVoiceActiveSessionChoices(aliasMatches))
	}

	return AgyTabSummary{}, false, fmt.Sprintf("未精确匹配到活跃会话「%s」（写草稿仅支持当前焦点会话、精确 wt_pid、精确短码或精确别名，禁止模糊标题匹配；当前活跃会话：%s）", q, formatVoiceActiveSessionChoices(tabs))
}

var (
	reVoiceUtteranceDirectedVerb  = regexp.MustCompile(`(?:帮我)?(?:发消息给|传话给|带话给|派发给|发给|转给|派给)\s*@?`)
	reVoiceUtteranceAtMention     = regexp.MustCompile(`(?:^|[\s,，。；;：:（(「])@([^\s,，。；;：:！!？?、)）」]{1,24})`)
	reVoiceUtteranceHashShort     = regexp.MustCompile(`(?:^|[\s,，。；;：:（(「])#([0-9a-fA-F]{4,8})\b`)
	reVoiceUtteranceNegatedPrefix = regexp.MustCompile(`(?:不要再?|别再?|不是|而不是|不用|切勿|禁止|没有|没|未|如果|当|测试|为什么|为啥|为何|修一下|改一下|修复|排查)[^,，。；;：:！!？?]{0,6}$`)
	reVoiceUtteranceCoordJoin     = regexp.MustCompile(`^(?:和|与|及|以及|跟|、)\s*@?`)
)

func hasNegatedOrMetaPrefixBefore(text string, matchStartByte int) bool {
	if matchStartByte <= 0 {
		return false
	}
	prefix := text[:matchStartByte]
	runes := []rune(prefix)
	if len(runes) > 12 {
		runes = runes[len(runes)-12:]
	}
	return reVoiceUtteranceNegatedPrefix.MatchString(string(runes))
}

func isASCIIAlphaNumByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func aliasMatchesUtterancePrefix(seg, alias string) bool {
	if !strings.HasPrefix(seg, alias) {
		return false
	}
	if len(seg) == len(alias) {
		return true
	}
	// If the alias ends with an ASCII alphanumeric character (e.g. "ui", "v2"),
	// require the next byte not to be ASCII alphanumeric so "uid" never matches "ui".
	if isASCIIAlphaNumByte(alias[len(alias)-1]) && isASCIIAlphaNumByte(seg[len(alias)]) {
		return false
	}
	return true
}

// extractExplicitNonFocusTargetFromUtterance detects when the user's current utterance
// explicitly addresses another active session by exact alias (e.g. "发给小助手", "@小助手")
// or short code (e.g. "#7001"). It only triggers on a unique exact match against a non-focus
// live tab whose alias/short_code does not match the current focus tab, preventing false reroutes.
func extractExplicitNonFocusTargetFromUtterance(userText string, tabs []AgyTabSummary, focusWTPID uint32) (AgyTabSummary, bool) {
	text := strings.TrimSpace(userText)
	if text == "" || len(tabs) == 0 {
		return AgyTabSummary{}, false
	}
	var focusTab *AgyTabSummary
	for i := range tabs {
		if tabs[i].WTPID == focusWTPID {
			focusTab = &tabs[i]
			break
		}
	}

	matchExactNonFocus := func(candidate string) (AgyTabSummary, bool) {
		norm := normalizeVoiceSessionQueryToken(candidate)
		if norm == "" {
			return AgyTabSummary{}, false
		}
		if focusTab != nil && voiceTabMatchesExactName(*focusTab, norm) {
			return AgyTabSummary{}, false
		}
		var hits []AgyTabSummary
		for _, t := range tabs {
			if t.WTPID == focusWTPID {
				continue
			}
			a := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(t.Alias, "@")))
			sc := strings.ToLower(strings.TrimSpace(voiceShortCode(t.ConversationID, t.WTPID)))
			if (a != "" && a == norm) || (sc != "" && sc == norm) {
				hits = append(hits, t)
			}
		}
		if len(hits) == 1 {
			return hits[0], true
		}
		return AgyTabSummary{}, false
	}

	matchedByPID := make(map[uint32]AgyTabSummary)
	recordHit := func(tab AgyTabSummary) {
		if tab.WTPID != 0 && tab.WTPID != focusWTPID {
			matchedByPID[tab.WTPID] = tab
		}
	}

	// 1. Explicit @alias mention anywhere in utterance (skipping negated/meta mentions).
	for _, idx := range reVoiceUtteranceAtMention.FindAllStringSubmatchIndex(text, 6) {
		if len(idx) >= 4 && idx[2] >= 0 && idx[3] >= idx[2] {
			if hasNegatedOrMetaPrefixBefore(text, idx[0]) {
				continue
			}
			if tab, ok := matchExactNonFocus(text[idx[2]:idx[3]]); ok {
				recordHit(tab)
			}
		}
	}
	// 2. Explicit #short_code mention (skipping negated/meta mentions).
	for _, idx := range reVoiceUtteranceHashShort.FindAllStringSubmatchIndex(text, 6) {
		if len(idx) >= 4 && idx[2] >= 0 && idx[3] >= idx[2] {
			if hasNegatedOrMetaPrefixBefore(text, idx[0]) {
				continue
			}
			if tab, ok := matchExactNonFocus(text[idx[2]:idx[3]]); ok {
				recordHit(tab)
			}
		}
	}
	// 3. Directed Chinese phrasing ("发给小助手帮我查..." / "转给UI看一下").
	// Check prefix against every active non-focus tab's alias (longest alias first so "iflyterm小二" beats "小二").
	var nonFocusAliases []AgyTabSummary
	for _, t := range tabs {
		if t.WTPID == focusWTPID {
			continue
		}
		if strings.TrimSpace(strings.TrimPrefix(t.Alias, "@")) != "" {
			nonFocusAliases = append(nonFocusAliases, t)
		}
	}
	// Sort longest alias first.
	for i := 0; i < len(nonFocusAliases); i++ {
		for j := i + 1; j < len(nonFocusAliases); j++ {
			li := len([]rune(strings.TrimSpace(strings.TrimPrefix(nonFocusAliases[i].Alias, "@"))))
			lj := len([]rune(strings.TrimSpace(strings.TrimPrefix(nonFocusAliases[j].Alias, "@"))))
			if lj > li {
				nonFocusAliases[i], nonFocusAliases[j] = nonFocusAliases[j], nonFocusAliases[i]
			}
		}
	}
	matchAliasPrefix := func(seg string) (AgyTabSummary, int, bool) {
		if seg == "" {
			return AgyTabSummary{}, 0, false
		}
		var prefixHits []AgyTabSummary
		bestLen := 0
		bestBytes := 0
		for _, t := range nonFocusAliases {
			a := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(t.Alias, "@")))
			if a == "" {
				continue
			}
			if focusTab != nil && voiceTabMatchesExactName(*focusTab, a) {
				continue
			}
			if aliasMatchesUtterancePrefix(seg, a) {
				al := len([]rune(a))
				if al > bestLen {
					bestLen = al
					bestBytes = len(a)
					prefixHits = []AgyTabSummary{t}
				} else if al == bestLen {
					prefixHits = append(prefixHits, t)
				}
			}
		}
		if len(prefixHits) == 1 {
			return prefixHits[0], bestBytes, true
		}
		return AgyTabSummary{}, 0, false
	}

	for _, idx := range reVoiceUtteranceDirectedVerb.FindAllStringIndex(text, 8) {
		if len(idx) < 2 || idx[1] >= len(text) {
			continue
		}
		if hasNegatedOrMetaPrefixBefore(text, idx[0]) {
			continue
		}
		// Extract the contiguous segment after the verb up to whitespace/punctuation without
		// consuming later directed verbs in the same unspaced clause.
		rest := text[idx[1]:]
		end := strings.IndexAny(rest, " \t\r\n,，。；;：:！!？?、)）」")
		if end >= 0 {
			rest = rest[:end]
		}
		seg := strings.ToLower(strings.TrimSpace(rest))
		if seg == "" {
			continue
		}
		if tab, ok := matchExactNonFocus(seg); ok {
			recordHit(tab)
			continue
		}
		if tab, consumedBytes, ok := matchAliasPrefix(seg); ok {
			recordHit(tab)
			// Also detect coordinated multi-targets like "发给小助手和UI查状态".
			tail := seg[consumedBytes:]
			if m := reVoiceUtteranceCoordJoin.FindStringIndex(tail); m != nil && m[1] < len(tail) {
				if tab2, _, ok2 := matchAliasPrefix(tail[m[1]:]); ok2 {
					recordHit(tab2)
				}
			}
		}
	}
	// Only reroute when a SINGLE unambiguous non-focus session is targeted.
	if len(matchedByPID) == 1 {
		for _, tab := range matchedByPID {
			return tab, true
		}
	}
	return AgyTabSummary{}, false
}

// resolveTargetTab unifies target session resolution across propose_dispatch_to_agent,
// read_project_git, and agy_subagent replies.
func (vc *voiceConciergeManager) resolveTargetTab(
	tabs []AgyTabSummary,
	wtPID uint32,
	targetSession string,
	focusWTPID uint32,
	userText string,
	allowUtteranceReroute bool,
) (AgyTabSummary, bool, string) {
	// 1. Explicit target_session always takes priority (never silently fall back on miss/ambiguity).
	if strings.TrimSpace(targetSession) != "" {
		return resolveVoiceTargetSessionByName(tabs, targetSession)
	}
	// 2. If caller passed focusWTPID (or 0) without target_session, check whether the user's
	// current utterance explicitly directed the request to a unique non-focus aliased session.
	if allowUtteranceReroute && (wtPID == 0 || (focusWTPID > 0 && wtPID == focusWTPID)) {
		if rerouted, ok := extractExplicitNonFocusTargetFromUtterance(userText, tabs, focusWTPID); ok {
			return rerouted, true, ""
		}
	}
	// 3. Direct wt_pid lookup.
	pidToUse := wtPID
	if pidToUse == 0 {
		pidToUse = focusWTPID
	}
	if pidToUse == 0 {
		return AgyTabSummary{}, false, ""
	}
	for _, t := range tabs {
		if t.WTPID == pidToUse {
			return t, true, ""
		}
	}
	return AgyTabSummary{}, false, ""
}
