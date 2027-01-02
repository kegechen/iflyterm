package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

const (
	voiceUIActionTypeOpenSettings = "open_settings"
	voiceUIActionTypeOpenSession  = "open_session"

	voiceUITargetKindChat     = "chat"
	voiceUITargetKindTerminal = "terminal"

	voiceUIActionTTLMs      = 60_000
	voiceUIActionMaxPerTurn = 1

	voiceVoiceprintSpokenHint = "已为你打开声纹设置，挂断当前通话后点击开始录入即可"
)

// voiceUIActionEvent is pushed via POST /api/voice/chat SSE (`event: ui_action`)
// strictly before `hangup` / `done` (at most 1 per turn). Read-only UI navigation only.
type voiceUIActionEvent struct {
	ActionID         string `json:"action_id"`
	TurnID           string `json:"turn_id,omitempty"`
	Type             string `json:"type"`
	TargetID         string `json:"target_id,omitempty"`
	Section          string `json:"section,omitempty"`
	TargetKind       string `json:"target_kind,omitempty"`
	HasAgy           bool   `json:"has_agy,omitempty"`
	WTPID            uint32 `json:"wt_pid,omitempty"`
	ConversationID   string `json:"conversation_id,omitempty"`
	Title            string `json:"title,omitempty"`
	Cwd              string `json:"cwd,omitempty"`
	AlreadyFocused   bool   `json:"already_focused,omitempty"`
	SwitchVoiceFocus bool   `json:"switch_voice_focus,omitempty"`
	SpokenHint       string `json:"spoken_hint,omitempty"`
	IssuedAtMs       int64  `json:"issued_at_ms"`
	ExpiresAtMs      int64  `json:"expires_at_ms"`
}

// voiceNavigateAppUIArgs is the schema input shared by the `navigate_app_ui` LLM tool
// and the `voice-bridge reply` UI navigation fields.
type voiceNavigateAppUIArgs struct {
	Action           string `json:"action"`
	TargetID         string `json:"target_id,omitempty"`
	TargetSession    string `json:"target_session,omitempty"`
	WTPID            uint32 `json:"wt_pid,omitempty"`
	SwitchVoiceFocus bool   `json:"switch_voice_focus,omitempty"`
}

type voiceNavTargetCategory int

const (
	voiceNavCatGlobal voiceNavTargetCategory = iota
	voiceNavCatVoiceBeta
	voiceNavCatSession
)

type voiceNavTargetSpec struct {
	ID              string
	LabelCN         string
	Category        voiceNavTargetCategory
	Section         string
	AndroidOnly     bool
	WebOnlyTempWeb  bool
	TempWebDisabled bool
	SpokenHint      string
	WebSpokenHint   string
	TempWebHint     string
	AndroidOnlyMsg  string
}

// voiceNavAllowedTargetIDs is the single authoritative 30-item whitelist in fixed order
// (16 global + 8 Android voiceBeta + 6 session-level panels) for KV Prefix Cache stability.
var voiceNavAllowedTargetIDs = []string{
	// 2.1 Global settings, connection & federation panels (16)
	"appearance_theme",
	"sound_settings",
	"host_manager",
	"host_connection",
	"p2p_strategy",
	"auto_retry",
	"relay_quota",
	"web_sessions",
	"federation_hub",
	"federation_audit",
	"roundtable_hub",
	"doctor_health",
	"diag_logs",
	"downloads",
	"beta_channel",
	"about_upgrade",

	// 2.2 Voice plugin & call settings (8, Android voiceBeta exclusive)
	"voice_settings",
	"voice_models",
	"voice_bargein",
	"voice_voiceprint",
	"voice_audio_route",
	"voice_tts_and_name",
	"voice_pc_model",
	"voice_perf_trace",

	// 2.3 Session-level panels (6)
	"session_role",
	"session_alias",
	"session_fed_exposure",
	"session_files",
	"session_monitor",
	"session_terminal",
}

var voiceNavTargetRegistry = map[string]voiceNavTargetSpec{
	// 2.1 Global settings, connection & federation panels (16)
	"appearance_theme": {
		ID:       "appearance_theme",
		LabelCN:  "外观与通用设置",
		Category: voiceNavCatGlobal,
	},
	"sound_settings": {
		ID:             "sound_settings",
		LabelCN:        "提示音与语音包设置",
		Category:       voiceNavCatGlobal,
		AndroidOnly:    true,
		AndroidOnlyMsg: "提示音与语音包设置仅在 Android 客户端中支持，当前端不支持自动打开",
	},
	"host_manager": {
		ID:       "host_manager",
		LabelCN:  "主机管理",
		Category: voiceNavCatGlobal,
	},
	"host_connection": {
		ID:       "host_connection",
		LabelCN:  "主机连接状态",
		Category: voiceNavCatGlobal,
	},
	"p2p_strategy": {
		ID:             "p2p_strategy",
		LabelCN:        "直连加速策略设置",
		Category:       voiceNavCatGlobal,
		AndroidOnly:    true,
		AndroidOnlyMsg: "直连加速策略设置仅在 Android 客户端中支持，当前端不支持自动打开",
	},
	"auto_retry": {
		ID:          "auto_retry",
		LabelCN:     "失败自动续跑配置",
		Category:    voiceNavCatGlobal,
		TempWebHint: "已为你打开设置面板，当前为临时公网网页，失败自动续跑配置仅限本机修改",
	},
	"relay_quota": {
		ID:             "relay_quota",
		LabelCN:        "官方中转名额管理",
		Category:       voiceNavCatGlobal,
		AndroidOnly:    true,
		AndroidOnlyMsg: "官方中转名额管理仅在 Android 客户端中支持，当前端不支持自动打开",
	},
	"web_sessions": {
		ID:             "web_sessions",
		LabelCN:        "已授权网页会话管理",
		Category:       voiceNavCatGlobal,
		WebOnlyTempWeb: true,
	},
	"federation_hub": {
		ID:          "federation_hub",
		LabelCN:     "跨主机协同与互信面板",
		Category:    voiceNavCatGlobal,
		TempWebHint: "已为你打开跨主机协同面板，当前为临时公网网页，仅支持只读查看",
	},
	"federation_audit": {
		ID:       "federation_audit",
		LabelCN:  "跨主机审计日志",
		Category: voiceNavCatGlobal,
		Section:  "audit",
	},
	"roundtable_hub": {
		ID:          "roundtable_hub",
		LabelCN:     "多模型圆桌讨论面板",
		Category:    voiceNavCatGlobal,
		TempWebHint: "已为你打开圆桌讨论面板，当前为临时公网网页，最多支持 2 席 1 轮",
	},
	"doctor_health": {
		ID:          "doctor_health",
		LabelCN:     "系统健康自检面板",
		Category:    voiceNavCatGlobal,
		TempWebHint: "已为你打开系统自检面板，当前为临时公网网页，仅支持轻量修复",
	},
	"diag_logs": {
		ID:       "diag_logs",
		LabelCN:  "连接诊断日志",
		Category: voiceNavCatGlobal,
	},
	"downloads": {
		ID:          "downloads",
		LabelCN:     "下载管理",
		Category:    voiceNavCatGlobal,
		TempWebHint: "已为你打开下载管理面板，当前为临时公网网页，目录补全能力受限",
	},
	"beta_channel": {
		ID:          "beta_channel",
		LabelCN:     "实验功能与体验版通道",
		Category:    voiceNavCatGlobal,
		TempWebHint: "已为你打开设置面板，当前为临时公网网页，实验功能仅支持只读查看",
	},
	"about_upgrade": {
		ID:            "about_upgrade",
		LabelCN:       "关于与检查更新",
		Category:      voiceNavCatGlobal,
		WebSpokenHint: "已为你打开主机状态面板，如需升级服务端可在电脑命令行运行 iflyterm upgrade",
	},

	// 2.2 Voice plugin & call settings (8, Android voiceBeta exclusive)
	"voice_settings": {
		ID:       "voice_settings",
		LabelCN:  "语音插件设置",
		Category: voiceNavCatVoiceBeta,
	},
	"voice_models": {
		ID:       "voice_models",
		LabelCN:  "离线语音模型设置",
		Category: voiceNavCatVoiceBeta,
		Section:  "models",
	},
	"voice_bargein": {
		ID:       "voice_bargein",
		LabelCN:  "播报防打断设置",
		Category: voiceNavCatVoiceBeta,
		Section:  "barge_in",
	},
	"voice_voiceprint": {
		ID:         "voice_voiceprint",
		LabelCN:    "声纹保护设置",
		Category:   voiceNavCatVoiceBeta,
		Section:    "voiceprint",
		SpokenHint: voiceVoiceprintSpokenHint,
	},
	"voice_audio_route": {
		ID:       "voice_audio_route",
		LabelCN:  "通话音频路由设置",
		Category: voiceNavCatVoiceBeta,
	},
	"voice_tts_and_name": {
		ID:       "voice_tts_and_name",
		LabelCN:  "播报音色与助手称呼设置",
		Category: voiceNavCatVoiceBeta,
		Section:  "voice_tts",
	},
	"voice_pc_model": {
		ID:       "voice_pc_model",
		LabelCN:  "电脑端语音模型设置",
		Category: voiceNavCatVoiceBeta,
		Section:  "pc_route",
	},
	"voice_perf_trace": {
		ID:       "voice_perf_trace",
		LabelCN:  "语音性能耗时记录设置",
		Category: voiceNavCatVoiceBeta,
		Section:  "perf_trace",
	},

	// 2.3 Session-level panels (6)
	"session_role": {
		ID:       "session_role",
		LabelCN:  "会话角色设置",
		Category: voiceNavCatSession,
	},
	"session_alias": {
		ID:       "session_alias",
		LabelCN:  "会话名称与别名设置",
		Category: voiceNavCatSession,
	},
	"session_fed_exposure": {
		ID:              "session_fed_exposure",
		LabelCN:         "当前会话跨机接入设置",
		Category:        voiceNavCatSession,
		TempWebDisabled: true,
	},
	"session_files": {
		ID:       "session_files",
		LabelCN:  "会话文件中心",
		Category: voiceNavCatSession,
	},
	"session_monitor": {
		ID:       "session_monitor",
		LabelCN:  "后台任务与上下文监控",
		Category: voiceNavCatSession,
	},
	"session_terminal": {
		ID:       "session_terminal",
		LabelCN:  "会话内嵌终端",
		Category: voiceNavCatSession,
	},
}

func cloneVoiceNavAllowedTargetIDs() []string {
	out := make([]string, len(voiceNavAllowedTargetIDs))
	copy(out, voiceNavAllowedTargetIDs)
	return out
}

func isVoiceAStudioTab(tab AgyTabSummary) bool {
	if strings.EqualFold(strings.TrimSpace(tab.Provider), providerAStudio) {
		return true
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(tab.ConversationID)), providerAStudio+":")
}

func isVoiceWebPlatform(platform string) bool {
	return platform == "web_desktop" || platform == "web_mobile"
}

func sanitizeVoiceNavTurnID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
			if b.Len() >= 64 {
				break
			}
		}
	}
	return b.String()
}

func buildVoiceNavActionID(turnID string) string {
	if clean := sanitizeVoiceNavTurnID(turnID); clean != "" {
		return "uia_" + clean + "_1"
	}
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return "uia_" + hex.EncodeToString(buf[:])
	}
	return "uia_fallback_1"
}

func sanitizeVoiceNavTitle(raw string) string {
	clean := cleanSpokenText(scrubSensitiveTokens(raw))
	return truncateRunes(sanitizeVoiceShortLabel(clean, 64), 64)
}

func sanitizeVoiceNavCwd(raw string) string {
	s := strings.TrimSpace(scrubSensitiveTokens(raw))
	if s == "" {
		return ""
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
		count++
		if count >= 512 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// voiceNavSessionResolveResult holds independent navigation-semantic session resolution results
// (never reuses dispatch wording such as "未向当前主会话发送").
type voiceNavSessionResolveResult struct {
	OK         bool
	Code       string // "" | "ambiguous" | "not_found"
	Tab        AgyTabSummary
	Candidates []AgyTabSummary
	Error      string
}

func isVoiceNavRecentQuery(rawQuery string) (isRecent bool, preferNonFocus bool) {
	q := strings.ToLower(strings.TrimSpace(rawQuery))
	q = strings.Trim(q, `"'「」【】()（）<>《》`)
	if q == "" {
		return false, false
	}
	switch q {
	case "recent", "latest", "last", "最近", "最近活跃", "最近的", "最近会话", "最近活跃会话", "最近活跃的会话", "刚才活跃", "刚才那个", "刚才那个会话", "上一个", "上一个会话":
		isRecent = true
	default:
		if strings.Contains(q, "最近活跃") || strings.Contains(q, "刚才活跃") || q == "recent_other" {
			isRecent = true
		}
	}
	if !isRecent {
		return false, false
	}
	for _, kw := range []string{"另一个", "另外一个", "别的", "其他", "other", "刚才那个", "上一个"} {
		if strings.Contains(q, kw) {
			preferNonFocus = true
			break
		}
	}
	return true, preferNonFocus
}

func utterancePrefersNonFocusRecent(userText string) bool {
	low := strings.ToLower(strings.TrimSpace(userText))
	if low == "" {
		return false
	}
	for _, kw := range []string{"另一个", "另外一个", "刚才活跃的另一个", "别的活跃", "其他活跃", "刚才那个", "上一个会话"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func pickMostRecentNavTab(tabs []AgyTabSummary, onlyAI bool, excludePID uint32) (AgyTabSummary, bool) {
	var pool []AgyTabSummary
	for _, t := range tabs {
		if onlyAI && !t.HasAgy {
			continue
		}
		if excludePID > 0 && t.WTPID == excludePID {
			continue
		}
		pool = append(pool, t)
	}
	if len(pool) == 0 {
		return AgyTabSummary{}, false
	}
	sort.SliceStable(pool, func(i, j int) bool {
		if pool[i].LastActiveAt != pool[j].LastActiveAt {
			return pool[i].LastActiveAt > pool[j].LastActiveAt
		}
		if pool[i].StartedAt != pool[j].StartedAt {
			return pool[i].StartedAt > pool[j].StartedAt
		}
		return pool[i].WTPID < pool[j].WTPID
	})
	return pool[0], true
}

// resolveVoiceNavSession resolves a navigation target session using independent navigation semantics:
//   - "recent" / "最近" / "最近活跃" prefers AI sessions (HasAgy=true) ordered by LastActiveAt DESC,
//     falling back to pure terminal only if no AI session exists.
//   - Otherwise matches by exact wt_pid -> exact short_code/conv_id prefix -> exact @alias/MentionLabel
//     -> exact role -> unique >=2 rune fuzzy match on alias/role/title/project dir.
func resolveVoiceNavSession(tabs []AgyTabSummary, wtPID uint32, rawQuery string, focusWTPID uint32, userText string) voiceNavSessionResolveResult {
	if len(tabs) == 0 {
		return voiceNavSessionResolveResult{
			Code:  "not_found",
			Error: "未切换会话，当前没有活跃的会话窗口",
		}
	}

	q := strings.TrimSpace(rawQuery)
	if isRecent, queryPrefersNonFocus := isVoiceNavRecentQuery(q); isRecent {
		preferOther := queryPrefersNonFocus || utterancePrefersNonFocusRecent(userText)
		if preferOther && focusWTPID > 0 {
			if tab, ok := pickMostRecentNavTab(tabs, true, focusWTPID); ok {
				return voiceNavSessionResolveResult{OK: true, Tab: tab}
			}
		}
		if tab, ok := pickMostRecentNavTab(tabs, true, 0); ok {
			return voiceNavSessionResolveResult{OK: true, Tab: tab}
		}
		if preferOther && focusWTPID > 0 {
			if tab, ok := pickMostRecentNavTab(tabs, false, focusWTPID); ok {
				return voiceNavSessionResolveResult{OK: true, Tab: tab}
			}
		}
		if tab, ok := pickMostRecentNavTab(tabs, false, 0); ok {
			return voiceNavSessionResolveResult{OK: true, Tab: tab}
		}
		return voiceNavSessionResolveResult{
			Code:  "not_found",
			Error: "未切换会话，当前没有活跃的会话窗口",
		}
	}

	// Explicit wt_pid when no textual query was provided.
	if q == "" {
		if wtPID == 0 {
			return voiceNavSessionResolveResult{
				Code:  "not_found",
				Error: "未指定要打开哪个会话，请说明会话名称、别名、短码或说最近活跃的会话",
			}
		}
		for _, t := range tabs {
			if t.WTPID == wtPID {
				return voiceNavSessionResolveResult{OK: true, Tab: t}
			}
		}
		return voiceNavSessionResolveResult{
			Code:  "not_found",
			Error: fmt.Sprintf("未切换会话，未找到 pid=%d 对应的活跃会话（当前活跃会话：%s）", wtPID, formatVoiceActiveSessionChoices(tabs)),
		}
	}

	norm := normalizeVoiceSessionQueryToken(q)
	if norm == "" {
		return voiceNavSessionResolveResult{
			Code:  "not_found",
			Error: fmt.Sprintf("未切换会话，无法识别目标会话「%s」（当前活跃会话：%s）", q, formatVoiceActiveSessionChoices(tabs)),
		}
	}

	// 1. Exact numeric wt_pid match.
	if pidVal, err := strconv.ParseUint(norm, 10, 32); err == nil && pidVal > 0 {
		for _, t := range tabs {
			if t.WTPID == uint32(pidVal) {
				return voiceNavSessionResolveResult{OK: true, Tab: t}
			}
		}
	}

	// 2. Exact short_code / conversation_id prefix (>=4 chars).
	var shortMatches []AgyTabSummary
	for _, t := range tabs {
		sc := strings.ToLower(strings.TrimSpace(voiceShortCode(t.ConversationID, t.WTPID)))
		cid := strings.ToLower(strings.TrimSpace(t.ConversationID))
		rawCID := cid
		if idx := strings.IndexByte(cid, ':'); idx >= 0 && idx+1 < len(cid) {
			rawCID = cid[idx+1:]
		}
		if (sc != "" && sc == norm) ||
			(len(norm) >= 4 && cid != "" && (strings.HasPrefix(cid, norm) || strings.HasPrefix(rawCID, norm))) {
			shortMatches = append(shortMatches, t)
		}
	}
	if len(shortMatches) == 1 {
		return voiceNavSessionResolveResult{OK: true, Tab: shortMatches[0]}
	}
	if len(shortMatches) > 1 {
		return voiceNavSessionResolveResult{
			Code:       "ambiguous",
			Candidates: shortMatches,
			Error:      fmt.Sprintf("未切换会话，找到多个匹配项：%s，请确认要打开哪一个", formatVoiceActiveSessionChoices(shortMatches)),
		}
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
		return voiceNavSessionResolveResult{OK: true, Tab: aliasMatches[0]}
	}
	if len(aliasMatches) > 1 {
		return voiceNavSessionResolveResult{
			Code:       "ambiguous",
			Candidates: aliasMatches,
			Error:      fmt.Sprintf("未切换会话，找到多个匹配项：%s，请确认要打开哪一个", formatVoiceActiveSessionChoices(aliasMatches)),
		}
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
		return voiceNavSessionResolveResult{OK: true, Tab: roleMatches[0]}
	}
	if len(roleMatches) > 1 {
		return voiceNavSessionResolveResult{
			Code:       "ambiguous",
			Candidates: roleMatches,
			Error:      fmt.Sprintf("未切换会话，找到多个匹配项：%s，请确认要打开哪一个", formatVoiceActiveSessionChoices(roleMatches)),
		}
	}

	// 5. Unique fuzzy match across Alias, Role.Name, Title, ProjectDir (>=2 runes).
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
			return voiceNavSessionResolveResult{OK: true, Tab: fuzzyMatches[0]}
		}
		if len(fuzzyMatches) > 1 {
			return voiceNavSessionResolveResult{
				Code:       "ambiguous",
				Candidates: fuzzyMatches,
				Error:      fmt.Sprintf("未切换会话，找到多个匹配项：%s，请确认要打开哪一个", formatVoiceActiveSessionChoices(fuzzyMatches)),
			}
		}
	}

	// Fallback check: if caller also provided an explicit wt_pid alongside a mismatched label,
	// fail closed rather than silently opening a different tab.
	return voiceNavSessionResolveResult{
		Code:  "not_found",
		Error: fmt.Sprintf("未切换会话，未在当前活跃会话中找到「%s」（当前活跃会话：%s），请确认要打开哪一个会话", q, formatVoiceActiveSessionChoices(tabs)),
	}
}

type voiceNavActionResult struct {
	OutJSON       string
	OK            bool
	Supported     bool
	Status        string // "ready" | "unsupported" | "ambiguous" | "not_found" | "invalid_target" | "invalid_args"
	SpokenReason  string
	SpokenReceipt string
	SpokenHint    string
	Action        *voiceUIActionEvent
}

func (vc *voiceConciergeManager) buildValidatedUIAction(ctx context.Context, args voiceNavigateAppUIArgs) voiceNavActionResult {
	meta := voiceTurnMetaFromContext(ctx)
	turnID := voiceTurnIDFromContext(ctx)
	env, ok := voiceClientEnvFromContext(ctx)
	if !ok {
		env = defaultVoiceClientEnv()
	}
	platform := strings.ToLower(strings.TrimSpace(env.ClientPlatform))
	flavor := strings.TrimSpace(env.ClientFlavor)
	isTempWeb := isVoicePublicWebGatewayContext(ctx)

	fail := func(status string, supported bool, reason string, extra map[string]any) voiceNavActionResult {
		payload := map[string]any{
			"ok":            false,
			"supported":     supported,
			"status":        status,
			"error":         reason,
			"spoken_reason": reason,
		}
		for k, v := range extra {
			payload[k] = v
		}
		return voiceNavActionResult{
			OutJSON:      marshalToolJSON(payload),
			OK:           false,
			Supported:    supported,
			Status:       status,
			SpokenReason: reason,
		}
	}

	actionType := strings.ToLower(strings.TrimSpace(args.Action))
	if actionType != voiceUIActionTypeOpenSettings && actionType != voiceUIActionTypeOpenSession {
		return fail("invalid_args", false, "不支持的界面操作类型，仅支持打开设置项或切换会话页面", nil)
	}

	// Platform hard gate for non-GUI / unsupported native platforms.
	if platform == "cli" {
		return fail("unsupported", false, "当前是命令行客户端，不支持自动打开界面页面或切换会话窗口", nil)
	}
	if platform == "ios" {
		return fail("unsupported", false, "当前 iOS 端暂无原生 App，暂不支持语音自动跳转页面，请在 Safari 网页中手动操作或使用 Android 语音体验版", nil)
	}
	if platform != "android" && !isVoiceWebPlatform(platform) {
		return fail("unsupported", false, "当前客户端类型未识别或不支持自动跳转界面，请在 Android 客户端或网页端中手动操作", nil)
	}

	nowMs := vc.now().UnixMilli()
	actionID := buildVoiceNavActionID(turnID)

	if actionType == voiceUIActionTypeOpenSession {
		tabs := vc.listActiveTabs()
		res := resolveVoiceNavSession(tabs, args.WTPID, args.TargetSession, meta.FocusWTPID, meta.UserText)
		if !res.OK {
			extra := map[string]any{}
			if len(res.Candidates) > 0 {
				candNames := make([]string, 0, len(res.Candidates))
				for _, c := range res.Candidates {
					candNames = append(candNames, voiceTabDisplayName(c))
				}
				extra["candidates"] = candNames
			}
			return fail(res.Code, true, res.Error, extra)
		}
		tab := res.Tab
		targetKind := voiceUITargetKindTerminal
		if tab.HasAgy {
			targetKind = voiceUITargetKindChat
		}
		alreadyFocused := meta.FocusWTPID > 0 && tab.WTPID == meta.FocusWTPID
		switchFocus := args.SwitchVoiceFocus && tab.HasAgy

		ev := &voiceUIActionEvent{
			ActionID:         actionID,
			TurnID:           turnID,
			Type:             voiceUIActionTypeOpenSession,
			TargetKind:       targetKind,
			HasAgy:           tab.HasAgy,
			WTPID:            tab.WTPID,
			ConversationID:   strings.TrimSpace(tab.ConversationID),
			Title:            sanitizeVoiceNavTitle(tab.Title),
			Cwd:              sanitizeVoiceNavCwd(tab.Cwd),
			AlreadyFocused:   alreadyFocused,
			SwitchVoiceFocus: switchFocus,
			IssuedAtMs:       nowMs,
			ExpiresAtMs:      nowMs + voiceUIActionTTLMs,
		}
		spokenName := voiceTabSpokenName(tab)
		receipt := fmt.Sprintf("好的，已为你打开%s。", spokenName)
		if alreadyFocused {
			receipt = fmt.Sprintf("好的，已切回当前会话%s。", spokenName)
		} else if targetKind == voiceUITargetKindTerminal {
			receipt = fmt.Sprintf("好的，已为你打开终端%s。", spokenName)
		} else if switchFocus {
			receipt = fmt.Sprintf("好的，已为你打开%s，说完这句后帮你切换通话焦点。", spokenName)
		}
		outJSON := marshalToolJSON(map[string]any{
			"ok":                 true,
			"supported":          true,
			"status":             "ready",
			"action_id":          ev.ActionID,
			"type":               ev.Type,
			"target_kind":        ev.TargetKind,
			"has_agy":            ev.HasAgy,
			"wt_pid":             ev.WTPID,
			"conversation_id":    ev.ConversationID,
			"title":              ev.Title,
			"already_focused":    ev.AlreadyFocused,
			"switch_voice_focus": ev.SwitchVoiceFocus,
			"instruction":        "服务端已下发只读界面跳转指令，请用一句简短自然口语告知用户已打开目标会话。",
		})
		return voiceNavActionResult{
			OutJSON:       outJSON,
			OK:            true,
			Supported:     true,
			Status:        "ready",
			SpokenReceipt: receipt,
			Action:        ev,
		}
	}

	// actionType == "open_settings"
	targetID := strings.ToLower(strings.TrimSpace(args.TargetID))
	spec, exists := voiceNavTargetRegistry[targetID]
	if !exists {
		return fail("invalid_target", false, "未找到对应的设置入口，当前仅支持跳转到应用内已有的只读设置页面", nil)
	}

	// Platform & flavor validation per category.
	switch spec.Category {
	case voiceNavCatVoiceBeta:
		if platform != "android" {
			if isVoiceWebPlatform(platform) {
				return fail("unsupported", false, fmt.Sprintf("%s仅在 Android 语音体验版客户端中可用，网页端不支持语音插件与通话设置", spec.LabelCN), nil)
			}
			return fail("unsupported", false, fmt.Sprintf("%s仅在 Android 语音体验版客户端中可用，当前客户端不支持", spec.LabelCN), nil)
		}
		if strings.EqualFold(flavor, "standard") {
			return fail("unsupported", false, fmt.Sprintf("当前使用的是标准版 Android 客户端，%s仅在语音体验版中可用，你可以在实验功能中切换到体验版", spec.LabelCN), nil)
		}

	case voiceNavCatGlobal:
		if spec.AndroidOnly && platform != "android" {
			msg := spec.AndroidOnlyMsg
			if msg == "" {
				msg = fmt.Sprintf("%s仅在 Android 客户端中支持，当前端不支持自动打开", spec.LabelCN)
			}
			return fail("unsupported", false, msg, nil)
		}
		if spec.WebOnlyTempWeb && isVoiceWebPlatform(platform) && !isTempWeb {
			return fail("unsupported", false, "已授权网页会话管理仅在公网远程网页登录态或 Android 客户端中可用", nil)
		}

	case voiceNavCatSession:
		if spec.TempWebDisabled && isTempWeb {
			return fail("unsupported", false, "临时公网网页模式出于安全限制不支持跨机接入设置，请在电脑本机或配对的 Android 客户端中操作", nil)
		}
	}

	ev := &voiceUIActionEvent{
		ActionID:    actionID,
		TurnID:      turnID,
		Type:        voiceUIActionTypeOpenSettings,
		TargetID:    spec.ID,
		Section:     spec.Section,
		IssuedAtMs:  nowMs,
		ExpiresAtMs: nowMs + voiceUIActionTTLMs,
	}

	// Session-level panel target resolution & AStudio / pure-terminal checks.
	var targetTabName string
	if spec.Category == voiceNavCatSession {
		tabs := vc.listActiveTabs()
		var tab AgyTabSummary
		if strings.TrimSpace(args.TargetSession) != "" || args.WTPID > 0 {
			res := resolveVoiceNavSession(tabs, args.WTPID, args.TargetSession, meta.FocusWTPID, meta.UserText)
			if !res.OK {
				extra := map[string]any{}
				if len(res.Candidates) > 0 {
					candNames := make([]string, 0, len(res.Candidates))
					for _, c := range res.Candidates {
						candNames = append(candNames, voiceTabDisplayName(c))
					}
					extra["candidates"] = candNames
				}
				return fail(res.Code, true, res.Error, extra)
			}
			tab = res.Tab
		} else {
			if meta.FocusWTPID == 0 {
				return fail("not_found", false, fmt.Sprintf("当前没有已绑定的焦点会话，无法打开%s，请先说明要操作哪个会话", spec.LabelCN), nil)
			}
			found := false
			for _, t := range tabs {
				if t.WTPID == meta.FocusWTPID {
					tab = t
					found = true
					break
				}
			}
			if !found {
				return fail("not_found", false, fmt.Sprintf("当前焦点会话已关闭或未找到，无法打开%s", spec.LabelCN), nil)
			}
		}

		isAStudio := isVoiceAStudioTab(tab)
		switch spec.ID {
		case "session_terminal":
			if isAStudio {
				return fail("unsupported", false, "当前目标为 AStudio 云端会话，没有本地内嵌终端", nil)
			}
		case "session_fed_exposure":
			if !tab.HasAgy {
				return fail("unsupported", false, "当前目标是纯终端窗口，不支持跨机接入设置，请选择 AI 对话会话", nil)
			}
			if isAStudio {
				return fail("unsupported", false, "当前目标为 AStudio 云端会话，不支持跨机接入设置", nil)
			}
		case "session_role", "session_alias", "session_files", "session_monitor":
			if !tab.HasAgy {
				return fail("unsupported", false, fmt.Sprintf("当前目标是纯终端窗口，不支持%s，请选择 AI 对话会话", spec.LabelCN), nil)
			}
		}

		ev.HasAgy = tab.HasAgy
		if tab.HasAgy {
			ev.TargetKind = voiceUITargetKindChat
		} else {
			ev.TargetKind = voiceUITargetKindTerminal
			if spec.ID == "session_terminal" {
				// Pure terminal has no ChatActivity; route directly to open_session(terminal).
				ev.Type = voiceUIActionTypeOpenSession
				ev.TargetID = ""
				ev.Section = ""
			}
		}
		ev.WTPID = tab.WTPID
		ev.ConversationID = strings.TrimSpace(tab.ConversationID)
		ev.Title = sanitizeVoiceNavTitle(tab.Title)
		ev.Cwd = sanitizeVoiceNavCwd(tab.Cwd)
		ev.AlreadyFocused = meta.FocusWTPID > 0 && tab.WTPID == meta.FocusWTPID
		targetTabName = voiceTabSpokenName(tab)
	}

	// Determine spoken_hint priority: fixed hint (e.g. voiceprint) > TempWeb hint > Web hint.
	spokenHint := spec.SpokenHint
	if spokenHint == "" && isTempWeb && spec.TempWebHint != "" {
		spokenHint = spec.TempWebHint
	}
	if spokenHint == "" && isVoiceWebPlatform(platform) && spec.WebSpokenHint != "" {
		spokenHint = spec.WebSpokenHint
	}
	ev.SpokenHint = spokenHint

	receipt := fmt.Sprintf("好的，已为你打开%s。", spec.LabelCN)
	if spokenHint != "" {
		receipt = ensureSpokenCNEndPunct(spokenHint)
	} else if targetTabName != "" && meta.FocusWTPID > 0 && ev.WTPID != meta.FocusWTPID {
		receipt = fmt.Sprintf("好的，已为你打开%s的%s。", targetTabName, spec.LabelCN)
	}

	instruction := "服务端已下发只读界面跳转指令，请用一句简短自然口语告知用户已打开目标页面，绝不要声称已修改任何设置开关。"
	if spokenHint != "" {
		instruction = fmt.Sprintf("服务端已下发只读界面跳转指令，请务必在回复中转达此关键提示：%s", spokenHint)
	}

	outPayload := map[string]any{
		"ok":          true,
		"supported":   true,
		"status":      "ready",
		"action_id":   ev.ActionID,
		"type":        ev.Type,
		"target_id":   ev.TargetID,
		"section":     ev.Section,
		"spoken_hint": ev.SpokenHint,
		"instruction": instruction,
	}
	if ev.WTPID > 0 {
		outPayload["wt_pid"] = ev.WTPID
		outPayload["conversation_id"] = ev.ConversationID
		outPayload["already_focused"] = ev.AlreadyFocused
	}
	return voiceNavActionResult{
		OutJSON:       marshalToolJSON(outPayload),
		OK:            true,
		Supported:     true,
		Status:        "ready",
		SpokenReceipt: receipt,
		SpokenHint:    spokenHint,
		Action:        ev,
	}
}

// voiceSpokenCoversHint checks whether the already-emitted spoken text already conveys
// the critical guidance from spoken_hint (e.g. hanging up before enrolling voiceprint).
func voiceSpokenCoversHint(spoken, hint string) bool {
	s := strings.TrimSpace(spoken)
	h := strings.TrimSpace(hint)
	if h == "" {
		return true
	}
	if s == "" {
		return false
	}
	if strings.Contains(s, h) {
		return true
	}
	if strings.Contains(h, "声纹") && strings.Contains(h, "挂断") {
		return strings.Contains(s, "挂断") && (strings.Contains(s, "录入") || strings.Contains(s, "声纹"))
	}
	if strings.Contains(h, "iflyterm upgrade") {
		return strings.Contains(strings.ToLower(s), "iflyterm upgrade")
	}
	if strings.Contains(h, "临时公网网页") {
		return strings.Contains(s, "公网") && (strings.Contains(s, "只读") || strings.Contains(s, "本机") || strings.Contains(s, "2 席") || strings.Contains(s, "轻量") || strings.Contains(s, "受限"))
	}
	return false
}
