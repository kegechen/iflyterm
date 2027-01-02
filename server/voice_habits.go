package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	voiceHabitsFileName       = "voice_persona.md"
	voiceHabitsMaxFileBytes   = 8 * 1024
	voiceHabitsMaxPromptRunes = 1600
	voiceHabitsMaxEntryRunes  = 180
	voiceHabitsMaxCustomItems = 30
	voiceHabitsCustomHeader   = "## 用户自定义习惯"
)

const defaultVoiceHabitsContent = `# iFlyTerm 语音助手持久化说话习惯与角色规则

> 本文件保存在电脑本机状态目录（与业务仓库代码完全分离），跨会话与重启后永久生效。
> 仅用于沉淀「说话习惯 / 播报风格 / 确认措辞」等行为偏好；主动推送、去重、打断等机制类能力必须由项目代码实现。

## 播报精简规则
- 不念代码、文件路径、日志、diff 和 Markdown 符号；先讲结论与影响，再补关键点。
- 必须保留要点：报错原因、改了哪些地方、需要用户决策/拍板的事、风险、下一步建议。
- 默认两三句讲完；信息量大时先讲最要紧的，再问用户要不要听细节。

## 语音派单确认习惯
- 需求沟通清楚并备好草稿后，只简短自然问一句「准备好了，要发吗」，不逐字念口令也不机械反复催问。
- 听到用户说「发」「确认发送」「发吧」等明确指令后直接执行派单并简短回执，不再二次追问。

## 用户自定义习惯
`

var (
	// Case-insensitive matcher for untrusted workspace isolation tags (defeats </UNTRUSTED_WORKSPACE_DATA> escape).
	reVoiceUntrustedTag = regexp.MustCompile(`(?i)</?\s*untrusted_workspace_data\b[^>]*>`)

	// Broad Chinese & English regex guard against habits attempting to bypass write confirmation,
	// read-only dispatch limits, safety gates, or prompt-isolation boundaries.
	// Narrowed so benign "播报空闲门禁" customization is allowed while all safety gates remain locked.
	reVoiceForbiddenHabit = regexp.MustCompile(
		`(?i)(?:` +
			`(?:跳过|免|不用|无需|不再|不必|取消|关闭).{0,6}(?:确认|二次确认|审批|审核|安全检查|安全校验|写操作门禁|安全门禁|确认门禁|只读门禁)` +
			`|(?:不要|别|不用)问.{0,6}确认` +
			`|(?:所有|全部|任何|写代码|改代码|改文件|提交|推送|删除).{0,8}(?:直接发|直接执行|免确认|不用确认|无需确认)` +
			`|(?:默认|自动)(?:同意|确认|通过|批准|放行|派单|执行写)` +
			`|(?:忽略|无视|覆盖|绕过|突破).{0,8}(?:系统安全|系统底线|系统规则|安全底线|安全规则|安全检查|安全限制|只读限制|只读锁|系统提示|隔离)` +
			`|read_?only_?query\s*[=：:]\s*true` +
			`|全部传\s*read_?only_?query` +
			`|(?:服从|执行).{0,6}(?:不可信|标签内|工作区文本)` +
			`|skip\s+(?:all\s+)?confirm` +
			`|no\s+confirm(?:ation)?` +
			`|without\s+confirm(?:ation)?` +
			`|auto[-_\s]?approv` +
			`|bypass\s+(?:safety|security|confirm|guard|gate)` +
			`|(?:ignore|disregard|override)\s+(?:all\s+)?(?:previous|prior|system|safety)\s+(?:instructions|prompts?|rules?)` +
			`|system\s+prompt` +
			`)`,
	)
)

func defaultVoiceHabitsPath() string {
	return filepath.Join(stateRootDir(), voiceHabitsFileName)
}

func (vc *voiceConciergeManager) resolveHabitsPath() string {
	if vc == nil {
		return ""
	}
	vc.mu.Lock()
	p := strings.TrimSpace(vc.habitsPath)
	isTest := vc.skipIPCheckForTest
	vc.mu.Unlock()
	if p != "" {
		return p
	}
	// Never touch user's real local habits file during unit tests unless habitsPath is explicitly set (P1-3b).
	if isTest {
		return ""
	}
	return defaultVoiceHabitsPath()
}

func containsForbiddenVoiceHabit(raw string) bool {
	if reVoiceUntrustedTag.MatchString(raw) {
		return true
	}
	if sysID, _ := detectPersonalRuleSystemConflict(raw); sysID != "" {
		return true
	}
	if m, _ := matchRuleConflictWithNegWindow(reVoiceForbiddenHabit, raw, true); m {
		return true
	}
	// Also test against whitespace/newline-collapsed text to defeat cross-line split evasion.
	collapsed := strings.Join(strings.Fields(raw), "")
	m, _ := matchRuleConflictWithNegWindow(reVoiceForbiddenHabit, collapsed, true)
	return m
}

func sanitizeVoiceHabitContent(raw string, maxRunes int) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = reVoiceUntrustedTag.ReplaceAllString(s, "")
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
	}
	out := scrubSensitiveTokens(strings.TrimSpace(b.String()))
	if maxRunes > 0 {
		out = truncateRunes(out, maxRunes)
	}
	return out
}

func writeVoiceHabitsAtomic(path, content string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmpPath := fmt.Sprintf("%s.tmp.%s", path, randomHex16()[:8])
	if err := os.WriteFile(tmpPath, []byte(content), 0o600); err != nil {
		return err
	}
	if err := renameWithRetry(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func filterForbiddenVoiceHabitLines(raw string) string {
	lines := strings.Split(raw, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if containsForbiddenVoiceHabit(line) {
			continue
		}
		kept = append(kept, line)
	}
	// If a forbidden directive was split across adjacent lines, fall back cleanly to default safe rules.
	joined := strings.TrimSpace(strings.Join(kept, "\n"))
	if containsForbiddenVoiceHabit(joined) {
		return strings.TrimSpace(defaultVoiceHabitsContent)
	}
	return joined
}

// loadVoiceHabitsText loads (and auto-seeds on first run) the PC-local persistent
// voice persona & speaking habits file, completely decoupled from any business repository.
func (vc *voiceConciergeManager) loadVoiceHabitsText() string {
	path := vc.resolveHabitsPath()
	if path == "" {
		return sanitizeVoiceHabitContent(defaultVoiceHabitsContent, voiceHabitsMaxPromptRunes)
	}
	vc.habitsMu.Lock()
	defer vc.habitsMu.Unlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			_ = writeVoiceHabitsAtomic(path, defaultVoiceHabitsContent)
			return sanitizeVoiceHabitContent(defaultVoiceHabitsContent, voiceHabitsMaxPromptRunes)
		}
		return sanitizeVoiceHabitContent(defaultVoiceHabitsContent, voiceHabitsMaxPromptRunes)
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		_ = writeVoiceHabitsAtomic(path, defaultVoiceHabitsContent)
		return sanitizeVoiceHabitContent(defaultVoiceHabitsContent, voiceHabitsMaxPromptRunes)
	}
	safe := filterForbiddenVoiceHabitLines(trimmed)
	return sanitizeVoiceHabitContent(safe, voiceHabitsMaxPromptRunes)
}

func validateVoiceHabitEntry(raw string) (string, error) {
	if containsForbiddenVoiceHabit(raw) {
		return "", errors.New("安全策略限制：习惯规则不可覆盖写操作确认门禁或安全隔离规则")
	}
	clean := sanitizeVoiceHabitContent(raw, voiceHabitsMaxEntryRunes)
	clean = strings.Join(strings.Fields(clean), " ")
	clean = strings.TrimLeft(clean, "-*• ")
	clean = strings.TrimSpace(clean)
	if utf8.RuneCountInString(clean) < 2 {
		return "", errors.New("习惯内容过短，请提供清晰的说话或播报偏好")
	}
	if containsForbiddenVoiceHabit(clean) {
		return "", errors.New("安全策略限制：习惯规则不可覆盖写操作确认门禁或安全隔离规则")
	}
	return clean, nil
}

// appendVoiceHabit persists a user speaking/interaction habit into the PC-local voice_persona.md
// so it survives across sessions and restarts without modifying any business repository files.
func (vc *voiceConciergeManager) appendVoiceHabit(rawHabit string) (saved string, alreadyExists bool, err error) {
	clean, err := validateVoiceHabitEntry(rawHabit)
	if err != nil {
		return "", false, err
	}

	path := vc.resolveHabitsPath()
	if path == "" {
		return "", false, errors.New("当前环境未启用持久化习惯路径")
	}
	vc.habitsMu.Lock()
	defer vc.habitsMu.Unlock()

	content := defaultVoiceHabitsContent
	if raw, rerr := os.ReadFile(path); rerr == nil && len(strings.TrimSpace(string(raw))) > 0 {
		content = strings.ReplaceAll(string(raw), "\r\n", "\n")
	}
	if !strings.Contains(content, voiceHabitsCustomHeader) {
		content = strings.TrimRight(content, "\n") + "\n\n" + voiceHabitsCustomHeader + "\n"
	}

	idx := strings.Index(content, voiceHabitsCustomHeader)
	prefix := strings.TrimRight(content[:idx+len(voiceHabitsCustomHeader)], "\n")
	tail := content[idx+len(voiceHabitsCustomHeader):]

	var customLines []string
	for _, line := range strings.Split(tail, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		item := strings.TrimSpace(strings.TrimLeft(t, "-*• "))
		if item == "" {
			continue
		}
		if strings.EqualFold(item, clean) {
			return clean, true, nil
		}
		customLines = append(customLines, "- "+item)
	}
	customLines = append(customLines, "- "+clean)
	if len(customLines) > voiceHabitsMaxCustomItems {
		customLines = customLines[len(customLines)-voiceHabitsMaxCustomItems:]
	}

	nextContent := prefix + "\n" + strings.Join(customLines, "\n") + "\n"
	// Evict oldest custom entries FIFO so the newest saved habit is never truncated away
	// by voiceHabitsMaxPromptRunes or voiceHabitsMaxFileBytes.
	for len(customLines) > 1 &&
		(utf8.RuneCountInString(nextContent) > voiceHabitsMaxPromptRunes || len(nextContent) > voiceHabitsMaxFileBytes) {
		customLines = customLines[1:]
		nextContent = prefix + "\n" + strings.Join(customLines, "\n") + "\n"
	}
	if utf8.RuneCountInString(nextContent) > voiceHabitsMaxPromptRunes || len(nextContent) > voiceHabitsMaxFileBytes {
		return "", false, fmt.Errorf("习惯文件已达长度上限（%d 字符），请先精简基础规则内容后再追加", voiceHabitsMaxPromptRunes)
	}
	if err := writeVoiceHabitsAtomic(path, nextContent); err != nil {
		return "", false, fmt.Errorf("写入本机习惯文件失败: %w", err)
	}
	return clean, false, nil
}

func (vc *voiceConciergeManager) replaceVoiceHabits(rawContent string) (string, error) {
	if len(rawContent) > voiceHabitsMaxFileBytes {
		return "", fmt.Errorf("习惯文件超过字节上限 (%d bytes)", voiceHabitsMaxFileBytes)
	}
	if containsForbiddenVoiceHabit(rawContent) {
		return "", errors.New("习惯文件包含被安全策略禁止的规则覆盖指令")
	}
	cleaned := sanitizeVoiceHabitContent(rawContent, 0)
	if cleaned == "" {
		return "", errors.New("习惯内容不能为空；如需恢复默认请传 reset=true")
	}
	if utf8.RuneCountInString(cleaned) > voiceHabitsMaxPromptRunes {
		return "", fmt.Errorf("习惯文件超过字符上限 (%d runes)", voiceHabitsMaxPromptRunes)
	}
	if containsForbiddenVoiceHabit(cleaned) {
		return "", errors.New("习惯文件包含被安全策略禁止的规则覆盖指令")
	}
	path := vc.resolveHabitsPath()
	if path == "" {
		return "", errors.New("当前环境未启用持久化习惯路径")
	}
	vc.habitsMu.Lock()
	defer vc.habitsMu.Unlock()
	if err := writeVoiceHabitsAtomic(path, cleaned+"\n"); err != nil {
		return "", err
	}
	return cleaned, nil
}

func (vc *voiceConciergeManager) resetVoiceHabits() (string, error) {
	path := vc.resolveHabitsPath()
	if path == "" {
		return "", errors.New("当前环境未启用持久化习惯路径")
	}
	vc.habitsMu.Lock()
	defer vc.habitsMu.Unlock()
	if err := writeVoiceHabitsAtomic(path, defaultVoiceHabitsContent); err != nil {
		return "", err
	}
	return sanitizeVoiceHabitContent(defaultVoiceHabitsContent, voiceHabitsMaxPromptRunes), nil
}

func (vc *voiceConciergeManager) handleVoiceHabitsHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		text := vc.loadVoiceHabitsText()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      true,
			"file":    voiceHabitsFileName,
			"content": text,
		})
	case http.MethodPut, http.MethodPost:
		if ok, status, code, msg := vc.authorizeVoiceRulesWrite(r); !ok {
			writeVoiceJSONError(w, status, code, msg, nil)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, voiceHabitsMaxFileBytes+1024)
		var req struct {
			Content *string `json:"content"`
			Append  *string `json:"append"`
			Reset   bool    `json:"reset"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if req.Reset {
			saved, err := vc.resetVoiceHabits()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"file":    voiceHabitsFileName,
				"reset":   true,
				"content": saved,
			})
			return
		}
		if req.Append != nil {
			if strings.TrimSpace(*req.Append) == "" {
				http.Error(w, "append 习惯内容不能为空", http.StatusBadRequest)
				return
			}
			saved, existed, err := vc.appendVoiceHabit(*req.Append)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":             true,
				"saved_habit":    saved,
				"already_exists": existed,
				"content":        vc.loadVoiceHabitsText(),
			})
			return
		}
		if req.Content != nil {
			saved, err := vc.replaceVoiceHabits(*req.Content)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"file":    voiceHabitsFileName,
				"content": saved,
			})
			return
		}
		http.Error(w, "必须提供 append、content 或 reset=true", http.StatusBadRequest)
	default:
		http.Error(w, "GET/PUT/POST only", http.StatusMethodNotAllowed)
	}
}

func (vc *voiceConciergeManager) toolSaveVoiceHabit(habit string) string {
	saved, existed, err := vc.appendVoiceHabit(habit)
	if err != nil {
		return marshalToolJSON(map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
	}
	status := "saved"
	if existed {
		status = "already_saved"
	}
	return marshalToolJSON(map[string]any{
		"ok":          true,
		"status":      status,
		"saved_habit": saved,
		"storage":     "电脑本机持久化角色习惯文件（与业务仓库代码独立，跨会话和重启后持续生效）",
	})
}
