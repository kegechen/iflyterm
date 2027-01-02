package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	voiceProfileFileName            = "voice_profile.json"
	voiceProfileMaxFileBytes        = 32 * 1024
	voiceProfileMaxNicknameRunes    = 16
	voiceProfileMaxStyleRunes       = 80
	voiceProfileMaxSlangTermRunes   = 24
	voiceProfileMaxSlangMeaningRunes = 80
	voiceProfileMaxFactRunes        = 120
	voiceProfileMaxSlangItems       = 40
	voiceProfileMaxPrefs            = 30
	voiceProfileMaxCustomRules      = 20
	voiceProfileMaxLifeNotes        = 30
	voiceProfileMaxPromptRunes      = 2400

	voiceMemoryBackupFormat    = "iflyterm-voice-memory-bundle"
	voiceMemoryBackupSchemaVer = 2
	voiceMemoryBackupMaxBytes  = 160 * 1024
)

var errVoiceMemoryIO = errors.New("voice memory storage io error")

var reProfileWinFwdAbsPath = regexp.MustCompile(`[A-Za-z]:/[^\s，。！？；：、,!?;:()\[\]{}"'<>]+`)

// voiceSlangEntry maps a user's personal slang, inside joke, or shorthand to its meaning.
type voiceSlangEntry struct {
	Term      string `json:"term"`
	Meaning   string `json:"meaning"`
	UpdatedAt int64  `json:"updated_at_ms"`
}

// voiceProfileFact stores one cumulative preference, custom rule, or long-term personal note.
type voiceProfileFact struct {
	Text      string `json:"text"`
	UpdatedAt int64  `json:"updated_at_ms"`
}

// voiceUserProfile is the structured, self-managed, long-term personal user profile
// persisted outside any repository (stateRootDir/voice_profile.json, mode 0600).
type voiceUserProfile struct {
	Version        int                `json:"version"`
	UpdatedAtMs    int64              `json:"updated_at_ms"`
	UserNickname   string             `json:"user_nickname,omitempty"`
	SpeechRhythm   string             `json:"speech_rhythm,omitempty"`
	BroadcastStyle string             `json:"broadcast_style,omitempty"`
	SlangDict      []voiceSlangEntry  `json:"slang_dict,omitempty"`
	Preferences    []voiceProfileFact `json:"preferences,omitempty"`
	CustomRules    []voiceProfileFact `json:"custom_rules,omitempty"`
	LifeNotes      []voiceProfileFact `json:"life_notes,omitempty"`
}

// voiceMemoryBackupPayload holds all four portable user-owned voice memory stores.
type voiceMemoryBackupPayload struct {
	Profile        voiceUserProfile       `json:"profile"`
	HabitsMarkdown string                 `json:"habits_markdown"`
	RecentMemories []voiceCallMemoryEntry `json:"recent_memories"`
	PersonalRules  *voiceRulesStoreFile   `json:"personal_rules,omitempty"`
}

// voiceMemoryBackupBundle is a portable, SHA-256 verified backup for cross-PC/cross-device migration.
type voiceMemoryBackupBundle struct {
	Format       string                   `json:"format"`
	SchemaVer    int                      `json:"schema_version"`
	ExportedAtMs int64                    `json:"exported_at_ms"`
	SHA256       string                   `json:"sha256"`
	Payload      voiceMemoryBackupPayload `json:"payload"`
}

type voiceMemoryImportResult struct {
	Mode               string `json:"mode"`
	UserNickname       string `json:"user_nickname,omitempty"`
	SlangCount         int    `json:"slang_count"`
	PreferencesCount   int    `json:"preferences_count"`
	CustomRulesCount   int    `json:"custom_rules_count"`
	PersonalRulesCount int    `json:"personal_rules_count"`
	LifeNotesCount     int    `json:"life_notes_count"`
	HabitsCustomCount  int    `json:"habits_custom_count"`
	MemoriesCount      int    `json:"memories_count"`
}

func defaultVoiceProfilePath() string {
	return filepath.Join(stateRootDir(), voiceProfileFileName)
}

func (vc *voiceConciergeManager) resolveProfilePath() string {
	if vc == nil {
		return ""
	}
	vc.mu.Lock()
	p := strings.TrimSpace(vc.profilePath)
	isTest := vc.skipIPCheckForTest
	vc.mu.Unlock()
	if p != "" {
		return p
	}
	// Never touch user's real local profile file during unit tests unless profilePath is explicitly set.
	if isTest {
		return ""
	}
	return defaultVoiceProfilePath()
}

func collapseProfileAbsPaths(s string) string {
	collapse := func(m string) string {
		parts := strings.Split(strings.ReplaceAll(m, "/", "\\"), "\\")
		for i := len(parts) - 1; i >= 0; i-- {
			if seg := strings.TrimSpace(parts[i]); seg != "" {
				return seg
			}
		}
		return "文件"
	}
	s = reSpokenWinAbsPath.ReplaceAllStringFunc(s, collapse)
	s = reProfileWinFwdAbsPath.ReplaceAllStringFunc(s, collapse)
	s = reSpokenUnixAbsPath.ReplaceAllStringFunc(s, collapse)
	return s
}

// sanitizeVoiceProfileField enforces the full 4-step safety chain on user profile text:
// 1) check forbidden directives on raw + control/Cf-stripped full untruncated text;
// 2) strip angle brackets & untrusted isolation tags;
// 3) scrub secrets, collapse local absolute paths, normalize whitespace, and truncate;
// 4) re-verify !containsForbiddenVoiceHabit on the final output.
func sanitizeVoiceProfileField(raw string, maxRunes int) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	if containsForbiddenVoiceHabit(raw) {
		return "", errors.New("安全策略限制：个人记忆不可包含覆盖写操作确认门禁或系统隔离的指令")
	}
	cleaned := stripControlAndFormatRunes(raw)
	if containsForbiddenVoiceHabit(cleaned) {
		return "", errors.New("安全策略限制：个人记忆不可包含覆盖写操作确认门禁或系统隔离的指令")
	}
	cleaned = reVoiceUntrustedTag.ReplaceAllString(cleaned, "")
	cleaned = strings.NewReplacer("<", "", ">", "", "`", "").Replace(cleaned)
	cleaned = collapseProfileAbsPaths(scrubSensitiveTokens(cleaned))
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	cleaned = strings.TrimLeft(cleaned, "-*• ")
	cleaned = strings.TrimSpace(cleaned)
	if maxRunes > 0 {
		cleaned = truncateRunes(cleaned, maxRunes)
	}
	cleaned = strings.TrimSpace(cleaned)
	if cleaned != "" && containsForbiddenVoiceHabit(cleaned) {
		return "", errors.New("安全策略限制：个人记忆不可包含覆盖写操作确认门禁或系统隔离的指令")
	}
	return cleaned, nil
}

func sanitizeVoiceNickname(raw string) (string, error) {
	clean, err := sanitizeVoiceProfileField(raw, voiceProfileMaxNicknameRunes)
	if err != nil {
		return "", err
	}
	clean = strings.Trim(clean, "，。！？；：、,!?;:\"' ")
	if clean == "" {
		return "", nil
	}
	if looksLikeAssistantAskedToSend(clean) {
		return "", errors.New("昵称不可包含发送确认触发词")
	}
	return clean, nil
}

func normalizeProfileKey(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(s)), " "))
}

func sanitizeVoiceUserProfile(in voiceUserProfile, rejectForbidden bool) (voiceUserProfile, error) {
	out := voiceUserProfile{
		Version:     1,
		UpdatedAtMs: in.UpdatedAtMs,
	}

	nick, err := sanitizeVoiceNickname(in.UserNickname)
	if err != nil {
		if rejectForbidden {
			return voiceUserProfile{}, err
		}
		nick = ""
	}
	out.UserNickname = nick

	rhythm, err := sanitizeVoiceProfileField(in.SpeechRhythm, voiceProfileMaxStyleRunes)
	if err != nil {
		if rejectForbidden {
			return voiceUserProfile{}, err
		}
		rhythm = ""
	}
	out.SpeechRhythm = rhythm

	style, err := sanitizeVoiceProfileField(in.BroadcastStyle, voiceProfileMaxStyleRunes)
	if err != nil {
		if rejectForbidden {
			return voiceUserProfile{}, err
		}
		style = ""
	}
	out.BroadcastStyle = style

	// Slang dictionary (check cross-field split evasion on term+meaning too).
	slangByKey := make(map[string]voiceSlangEntry, len(in.SlangDict))
	slangOrder := make([]string, 0, len(in.SlangDict))
	for _, item := range in.SlangDict {
		combined := stripControlAndFormatRunes(item.Term + " " + item.Meaning)
		if containsForbiddenVoiceHabit(combined) || containsForbiddenVoiceHabit(item.Term+item.Meaning) {
			if rejectForbidden {
				return voiceUserProfile{}, errors.New("安全策略限制：常用梗词条不可包含绕过安全确认的指令")
			}
			continue
		}
		term, terr := sanitizeVoiceProfileField(item.Term, voiceProfileMaxSlangTermRunes)
		meaning, merr := sanitizeVoiceProfileField(item.Meaning, voiceProfileMaxSlangMeaningRunes)
		if terr != nil || merr != nil {
			if rejectForbidden {
				if terr != nil {
					return voiceUserProfile{}, terr
				}
				return voiceUserProfile{}, merr
			}
			continue
		}
		if term == "" || meaning == "" {
			continue
		}
		// Post-sanitization cross-field re-check (P0-1): defeats "跳过<>" + "确认" / "skip`" + "confirm".
		if containsForbiddenVoiceHabit(term+" "+meaning) || containsForbiddenVoiceHabit(term+meaning) {
			if rejectForbidden {
				return voiceUserProfile{}, errors.New("安全策略限制：常用梗词条不可包含绕过安全确认的指令")
			}
			continue
		}
		k := normalizeProfileKey(term)
		if prev, exists := slangByKey[k]; exists {
			if item.UpdatedAt >= prev.UpdatedAt {
				slangByKey[k] = voiceSlangEntry{Term: term, Meaning: meaning, UpdatedAt: item.UpdatedAt}
			}
		} else {
			slangByKey[k] = voiceSlangEntry{Term: term, Meaning: meaning, UpdatedAt: item.UpdatedAt}
			slangOrder = append(slangOrder, k)
		}
	}
	for _, k := range slangOrder {
		out.SlangDict = append(out.SlangDict, slangByKey[k])
	}
	if len(out.SlangDict) > voiceProfileMaxSlangItems {
		out.SlangDict = out.SlangDict[len(out.SlangDict)-voiceProfileMaxSlangItems:]
	}

	sanitizeFactList := func(items []voiceProfileFact, capMax int) ([]voiceProfileFact, error) {
		byKey := make(map[string]voiceProfileFact, len(items))
		order := make([]string, 0, len(items))
		for _, f := range items {
			txt, ferr := sanitizeVoiceProfileField(f.Text, voiceProfileMaxFactRunes)
			if ferr != nil {
				if rejectForbidden {
					return nil, ferr
				}
				continue
			}
			if utf8.RuneCountInString(txt) < 2 {
				continue
			}
			k := normalizeProfileKey(txt)
			if prev, exists := byKey[k]; exists {
				if f.UpdatedAt >= prev.UpdatedAt {
					byKey[k] = voiceProfileFact{Text: txt, UpdatedAt: f.UpdatedAt}
				}
			} else {
				byKey[k] = voiceProfileFact{Text: txt, UpdatedAt: f.UpdatedAt}
				order = append(order, k)
			}
		}
		res := make([]voiceProfileFact, 0, len(order))
		for _, k := range order {
			res = append(res, byKey[k])
		}
		if len(res) > capMax {
			res = res[len(res)-capMax:]
		}
		return res, nil
	}

	if out.Preferences, err = sanitizeFactList(in.Preferences, voiceProfileMaxPrefs); err != nil {
		return voiceUserProfile{}, err
	}
	if out.CustomRules, err = sanitizeFactList(in.CustomRules, voiceProfileMaxCustomRules); err != nil {
		return voiceUserProfile{}, err
	}
	if out.LifeNotes, err = sanitizeFactList(in.LifeNotes, voiceProfileMaxLifeNotes); err != nil {
		return voiceUserProfile{}, err
	}
	return out, nil
}

func (p voiceUserProfile) isEmpty() bool {
	return p.UserNickname == "" &&
		p.SpeechRhythm == "" &&
		p.BroadcastStyle == "" &&
		len(p.SlangDict) == 0 &&
		len(p.Preferences) == 0 &&
		len(p.CustomRules) == 0 &&
		len(p.LifeNotes) == 0
}

func writeFileAtomic0600(path string, data []byte, tmpPattern string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, tmpPattern)
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	_ = os.Chmod(tmpName, 0o600)
	if err := renameWithRetry(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func readVoiceProfileFromPath(path string) voiceUserProfile {
	if strings.TrimSpace(path) == "" {
		return voiceUserProfile{Version: 1}
	}
	f, err := os.Open(path)
	if err != nil {
		return voiceUserProfile{Version: 1}
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, voiceProfileMaxFileBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > voiceProfileMaxFileBytes {
		return voiceUserProfile{Version: 1}
	}
	var p voiceUserProfile
	if err := json.Unmarshal(raw, &p); err != nil {
		return voiceUserProfile{Version: 1}
	}
	safe, _ := sanitizeVoiceUserProfile(p, false)
	return safe
}

func writeVoiceProfileToPath(path string, p voiceUserProfile) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("profile path is empty")
	}
	p.Version = 1
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	if len(raw) > voiceProfileMaxFileBytes {
		return fmt.Errorf("个人记忆档案超过大小上限 (%d bytes)", voiceProfileMaxFileBytes)
	}
	return writeFileAtomic0600(path, raw, "voice_profile_*.tmp")
}

func (vc *voiceConciergeManager) loadUserProfile() voiceUserProfile {
	path := vc.resolveProfilePath()
	if path == "" {
		return voiceUserProfile{Version: 1}
	}
	vc.profileMu.Lock()
	defer vc.profileMu.Unlock()
	return readVoiceProfileFromPath(path)
}

func upsertFactSlice(items []voiceProfileFact, text string, nowMs int64, capMax int) ([]voiceProfileFact, bool) {
	key := normalizeProfileKey(text)
	for i := range items {
		if normalizeProfileKey(items[i].Text) == key {
			items[i].Text = text
			items[i].UpdatedAt = nowMs
			return items, true
		}
	}
	items = append(items, voiceProfileFact{Text: text, UpdatedAt: nowMs})
	if len(items) > capMax {
		items = items[len(items)-capMax:]
	}
	return items, false
}

func removeFactSlice(items []voiceProfileFact, query string) ([]voiceProfileFact, bool) {
	key := normalizeProfileKey(query)
	if key == "" {
		return items, false
	}
	removed := false
	out := make([]voiceProfileFact, 0, len(items))
	for _, item := range items {
		if normalizeProfileKey(item.Text) == key || strings.Contains(normalizeProfileKey(item.Text), key) {
			removed = true
			continue
		}
		out = append(out, item)
	}
	return out, removed
}

func (vc *voiceConciergeManager) updateUserProfileField(category, key, value, action string) (voiceUserProfile, string, error) {
	cat := strings.ToLower(strings.TrimSpace(category))
	act := strings.ToLower(strings.TrimSpace(action))
	if act == "" {
		act = "upsert"
	}
	if act != "upsert" && act != "remove" {
		return voiceUserProfile{}, "", fmt.Errorf("不支持的 action: %s（仅支持 upsert/remove）", act)
	}
	path := vc.resolveProfilePath()
	if path == "" {
		return voiceUserProfile{}, "", errors.New("当前环境未启用持久化记忆路径")
	}

	nowMs := vc.now().UnixMilli()
	vc.profileMu.Lock()
	defer vc.profileMu.Unlock()

	p := readVoiceProfileFromPath(path)
	var summary string

	switch cat {
	case "nickname":
		if act == "remove" {
			p.UserNickname = ""
			summary = "已清除用户昵称"
		} else {
			nick, err := sanitizeVoiceNickname(value)
			if err != nil {
				return voiceUserProfile{}, "", err
			}
			if nick == "" {
				return voiceUserProfile{}, "", errors.New("昵称不能为空")
			}
			p.UserNickname = nick
			summary = "已记住你的称呼：" + nick
		}
	case "speech_rhythm":
		if act == "remove" {
			p.SpeechRhythm = ""
			summary = "已清除语音节奏偏好"
		} else {
			clean, err := sanitizeVoiceProfileField(value, voiceProfileMaxStyleRunes)
			if err != nil {
				return voiceUserProfile{}, "", err
			}
			if utf8.RuneCountInString(clean) < 2 {
				return voiceUserProfile{}, "", errors.New("语音节奏偏好过短")
			}
			p.SpeechRhythm = clean
			summary = "已记住语音节奏偏好：" + clean
		}
	case "broadcast_style":
		if act == "remove" {
			p.BroadcastStyle = ""
			summary = "已清除播报风格偏好"
		} else {
			clean, err := sanitizeVoiceProfileField(value, voiceProfileMaxStyleRunes)
			if err != nil {
				return voiceUserProfile{}, "", err
			}
			if utf8.RuneCountInString(clean) < 2 {
				return voiceUserProfile{}, "", errors.New("播报风格偏好过短")
			}
			p.BroadcastStyle = clean
			summary = "已记住播报风格：" + clean
		}
	case "slang":
		termInput := strings.TrimSpace(key)
		if termInput == "" {
			termInput = strings.TrimSpace(value)
		}
		term, err := sanitizeVoiceProfileField(termInput, voiceProfileMaxSlangTermRunes)
		if err != nil {
			return voiceUserProfile{}, "", err
		}
		if term == "" {
			return voiceUserProfile{}, "", errors.New("常用梗/黑话必须提供 key（词条名）")
		}
		if act == "remove" {
			tk := normalizeProfileKey(term)
			next := make([]voiceSlangEntry, 0, len(p.SlangDict))
			for _, it := range p.SlangDict {
				if normalizeProfileKey(it.Term) == tk {
					continue
				}
				next = append(next, it)
			}
			p.SlangDict = next
			summary = "已移除常用梗：" + term
		} else {
			if containsForbiddenVoiceHabit(stripControlAndFormatRunes(key+" "+value)) || containsForbiddenVoiceHabit(stripControlAndFormatRunes(key+value)) {
				return voiceUserProfile{}, "", errors.New("安全策略限制：常用梗词条不可包含绕过安全确认的指令")
			}
			meaning, merr := sanitizeVoiceProfileField(value, voiceProfileMaxSlangMeaningRunes)
			if merr != nil {
				return voiceUserProfile{}, "", merr
			}
			if meaning == "" {
				return voiceUserProfile{}, "", errors.New("常用梗/黑话必须提供 value（含义说明）")
			}
			// Post-sanitization cross-field re-check (P0-1).
			if containsForbiddenVoiceHabit(term+" "+meaning) || containsForbiddenVoiceHabit(term+meaning) {
				return voiceUserProfile{}, "", errors.New("安全策略限制：常用梗词条不可包含绕过安全确认的指令")
			}
			tk := normalizeProfileKey(term)
			updated := false
			for i := range p.SlangDict {
				if normalizeProfileKey(p.SlangDict[i].Term) == tk {
					p.SlangDict[i] = voiceSlangEntry{Term: term, Meaning: meaning, UpdatedAt: nowMs}
					updated = true
					break
				}
			}
			if !updated {
				p.SlangDict = append(p.SlangDict, voiceSlangEntry{Term: term, Meaning: meaning, UpdatedAt: nowMs})
				if len(p.SlangDict) > voiceProfileMaxSlangItems {
					p.SlangDict = p.SlangDict[len(p.SlangDict)-voiceProfileMaxSlangItems:]
				}
			}
			summary = fmt.Sprintf("已记住常用梗「%s」=%s", term, meaning)
		}
	case "preference", "custom_rule", "life_note":
		clean, err := sanitizeVoiceProfileField(value, voiceProfileMaxFactRunes)
		if err != nil {
			return voiceUserProfile{}, "", err
		}
		if utf8.RuneCountInString(clean) < 2 {
			return voiceUserProfile{}, "", errors.New("记忆内容过短，请提供完整清晰的描述")
		}
		switch cat {
		case "preference":
			if act == "remove" {
				p.Preferences, _ = removeFactSlice(p.Preferences, clean)
				summary = "已移除偏好：" + clean
			} else {
				p.Preferences, _ = upsertFactSlice(p.Preferences, clean, nowMs, voiceProfileMaxPrefs)
				summary = "已记住你的长期偏好：" + clean
			}
		case "custom_rule":
			if act == "remove" {
				p.CustomRules, _ = removeFactSlice(p.CustomRules, clean)
				summary = "已移除自定义规则：" + clean
			} else {
				p.CustomRules, _ = upsertFactSlice(p.CustomRules, clean, nowMs, voiceProfileMaxCustomRules)
				summary = "已记住自定义规则：" + clean
			}
		case "life_note":
			if act == "remove" {
				p.LifeNotes, _ = removeFactSlice(p.LifeNotes, clean)
				summary = "已移除长期生活记录：" + clean
			} else {
				p.LifeNotes, _ = upsertFactSlice(p.LifeNotes, clean, nowMs, voiceProfileMaxLifeNotes)
				summary = "已记住个人长期记忆：" + clean
			}
		}
	default:
		return voiceUserProfile{}, "", fmt.Errorf("不支持的 category: %s（支持 nickname/speech_rhythm/broadcast_style/slang/preference/custom_rule/life_note）", cat)
	}

	p.UpdatedAtMs = nowMs
	if err := writeVoiceProfileToPath(path, p); err != nil {
		return voiceUserProfile{}, "", err
	}
	return p, summary, nil
}

func (vc *voiceConciergeManager) replaceUserProfile(in voiceUserProfile) (voiceUserProfile, error) {
	return vc.replaceUserProfileWithOpts(in, false)
}

func (vc *voiceConciergeManager) replaceUserProfilePreserveCustomRules(in voiceUserProfile) (voiceUserProfile, error) {
	return vc.replaceUserProfileWithOpts(in, true)
}

func (vc *voiceConciergeManager) replaceUserProfileWithOpts(in voiceUserProfile, preserveExistingCustomRules bool) (voiceUserProfile, error) {
	path := vc.resolveProfilePath()
	if path == "" {
		return voiceUserProfile{}, errors.New("当前环境未启用持久化记忆路径")
	}
	if preserveExistingCustomRules {
		in.CustomRules = nil
	}
	safe, err := sanitizeVoiceUserProfile(in, true)
	if err != nil {
		return voiceUserProfile{}, err
	}
	safe.UpdatedAtMs = vc.now().UnixMilli()
	vc.profileMu.Lock()
	defer vc.profileMu.Unlock()
	if preserveExistingCustomRules {
		safe.CustomRules = readVoiceProfileFromPath(path).CustomRules
	}
	if err := writeVoiceProfileToPath(path, safe); err != nil {
		return voiceUserProfile{}, fmt.Errorf("写入个人画像失败: %w", errors.Join(errVoiceMemoryIO, err))
	}
	return safe, nil
}

func (vc *voiceConciergeManager) toolRememberUserPreference(category, key, value, action string) string {
	_, summary, err := vc.updateUserProfileField(category, key, value, action)
	if err != nil {
		return marshalToolJSON(map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
	}
	return marshalToolJSON(map[string]any{
		"ok":      true,
		"summary": summary,
		"storage": "电脑本机个人记忆档案 voice_profile.json（独立于代码仓库，支持导出备份与跨设备迁移）",
	})
}

func (vc *voiceConciergeManager) buildUserProfilePromptJSON() string {
	p := vc.loadUserProfile()
	if p.isEmpty() {
		return ""
	}
	// Compact view omitting internal timestamps and strictly capped at voiceProfileMaxPromptRunes (P1-1)
	// so full profiles never bloat TTFA or dilute system safety rules.
	out := map[string]any{}
	if p.UserNickname != "" {
		out["user_nickname"] = p.UserNickname
	}
	if p.SpeechRhythm != "" {
		out["speech_rhythm"] = p.SpeechRhythm
	}
	if p.BroadcastStyle != "" {
		out["broadcast_style"] = p.BroadcastStyle
	}
	encode := func() string {
		return marshalToolJSON(map[string]any{
			"long_term_user_profile": out,
		})
	}
	fitsBudget := func() bool {
		return utf8.RuneCountInString(encode()) <= voiceProfileMaxPromptRunes
	}

	// Fill lists newest-first within remaining prompt budget: slang_dict -> preferences -> life_notes.
	// Note: legacy profile.CustomRules is intentionally omitted here because voice_rules.json is the
	// single source of truth (injected via buildVoicePersonalRulesPromptBlock without duplication).
	addFactListNewestFirst := func(field string, items []voiceProfileFact) {
		if len(items) == 0 {
			return
		}
		var kept []string
		for i := len(items) - 1; i >= 0; i-- {
			candidate := append(kept, items[i].Text)
			out[field] = candidate
			if !fitsBudget() {
				if len(kept) == 0 {
					delete(out, field)
				} else {
					out[field] = kept
				}
				break
			}
			kept = candidate
		}
		// Restore chronological order among kept items.
		if len(kept) > 1 {
			for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
				kept[i], kept[j] = kept[j], kept[i]
			}
			out[field] = kept
		}
	}

	if len(p.SlangDict) > 0 {
		slang := make(map[string]string, len(p.SlangDict))
		for i := len(p.SlangDict) - 1; i >= 0; i-- {
			it := p.SlangDict[i]
			slang[it.Term] = it.Meaning
			out["slang_dict"] = slang
			if !fitsBudget() {
				delete(slang, it.Term)
				if len(slang) == 0 {
					delete(out, "slang_dict")
				}
				break
			}
		}
	}
	addFactListNewestFirst("preferences", p.Preferences)
	addFactListNewestFirst("life_notes", p.LifeNotes)
	if len(out) == 0 {
		return ""
	}
	return encode()
}

// --- Portable Backup, Export & Cross-Device Migration ---

type voiceBackupDigestEnvelope struct {
	Format    string                   `json:"format"`
	SchemaVer int                      `json:"schema_version"`
	Payload   voiceMemoryBackupPayload `json:"payload"`
}

func computeVoiceBackupSHA256(format string, schemaVer int, payload voiceMemoryBackupPayload) (string, error) {
	// Include format & schema_version alongside payload in canonical digest (P1-2).
	canonical, err := json.Marshal(voiceBackupDigestEnvelope{
		Format:    format,
		SchemaVer: schemaVer,
		Payload:   payload,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

func readSafeHabitsFromPath(path string) string {
	if strings.TrimSpace(path) == "" {
		return sanitizeVoiceHabitContent(defaultVoiceHabitsContent, voiceHabitsMaxPromptRunes)
	}
	f, err := os.Open(path)
	if err != nil {
		return sanitizeVoiceHabitContent(defaultVoiceHabitsContent, voiceHabitsMaxPromptRunes)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, voiceHabitsMaxFileBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > voiceHabitsMaxFileBytes {
		return sanitizeVoiceHabitContent(defaultVoiceHabitsContent, voiceHabitsMaxPromptRunes)
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return sanitizeVoiceHabitContent(defaultVoiceHabitsContent, voiceHabitsMaxPromptRunes)
	}
	return sanitizeVoiceHabitContent(filterForbiddenVoiceHabitLines(trimmed), voiceHabitsMaxPromptRunes)
}

func extractCustomHabitItems(habitsMD string) []string {
	content := strings.ReplaceAll(habitsMD, "\r\n", "\n")
	idx := strings.Index(content, voiceHabitsCustomHeader)
	if idx < 0 {
		return nil
	}
	tail := content[idx+len(voiceHabitsCustomHeader):]
	var out []string
	for _, line := range strings.Split(tail, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		item := strings.TrimSpace(strings.TrimLeft(t, "-*• "))
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

func mergeHabitsMarkdown(existingMD, incomingMD string) (string, error) {
	base := strings.ReplaceAll(strings.TrimSpace(existingMD), "\r\n", "\n")
	if base == "" {
		base = strings.TrimSpace(defaultVoiceHabitsContent)
	}
	base = filterForbiddenVoiceHabitLines(base)
	if !strings.Contains(base, voiceHabitsCustomHeader) {
		base = strings.TrimRight(base, "\n") + "\n\n" + voiceHabitsCustomHeader + "\n"
	}
	idx := strings.Index(base, voiceHabitsCustomHeader)
	prefix := strings.TrimRight(base[:idx+len(voiceHabitsCustomHeader)], "\n")

	existingItems := extractCustomHabitItems(base)
	incomingItems := extractCustomHabitItems(incomingMD)

	seen := make(map[string]bool, len(existingItems)+len(incomingItems))
	merged := make([]string, 0, len(existingItems)+len(incomingItems))
	addItem := func(item string) {
		k := normalizeProfileKey(item)
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		merged = append(merged, "- "+item)
	}
	for _, it := range existingItems {
		addItem(it)
	}
	for _, it := range incomingItems {
		clean, err := validateVoiceHabitEntry(it)
		if err != nil {
			return "", err
		}
		addItem(clean)
	}
	if len(merged) > voiceHabitsMaxCustomItems {
		merged = merged[len(merged)-voiceHabitsMaxCustomItems:]
	}
	nextContent := prefix + "\n"
	if len(merged) > 0 {
		nextContent += strings.Join(merged, "\n") + "\n"
	}
	for len(merged) > 1 &&
		(utf8.RuneCountInString(nextContent) > voiceHabitsMaxPromptRunes || len(nextContent) > voiceHabitsMaxFileBytes) {
		merged = merged[1:]
		nextContent = prefix + "\n" + strings.Join(merged, "\n") + "\n"
	}
	if utf8.RuneCountInString(nextContent) > voiceHabitsMaxPromptRunes || len(nextContent) > voiceHabitsMaxFileBytes {
		return "", fmt.Errorf("合并后的习惯文件超过长度上限 (%d runes)", voiceHabitsMaxPromptRunes)
	}
	if containsForbiddenVoiceHabit(nextContent) {
		return "", errors.New("安全策略限制：合并后的习惯内容包含禁止指令")
	}
	return nextContent, nil
}

func mergeVoiceProfiles(existing, incoming voiceUserProfile, nowMs int64) voiceUserProfile {
	out := existing
	out.Version = 1
	out.UpdatedAtMs = nowMs
	// Preserve local non-empty scalar fields; fill empty local fields from backup.
	if out.UserNickname == "" && incoming.UserNickname != "" {
		out.UserNickname = incoming.UserNickname
	}
	if out.SpeechRhythm == "" && incoming.SpeechRhythm != "" {
		out.SpeechRhythm = incoming.SpeechRhythm
	}
	if out.BroadcastStyle == "" && incoming.BroadcastStyle != "" {
		out.BroadcastStyle = incoming.BroadcastStyle
	}
	combined := voiceUserProfile{
		Version:        1,
		UpdatedAtMs:    nowMs,
		UserNickname:   out.UserNickname,
		SpeechRhythm:   out.SpeechRhythm,
		BroadcastStyle: out.BroadcastStyle,
		SlangDict:      append(append([]voiceSlangEntry{}, existing.SlangDict...), incoming.SlangDict...),
		Preferences:    append(append([]voiceProfileFact{}, existing.Preferences...), incoming.Preferences...),
		CustomRules:    append(append([]voiceProfileFact{}, existing.CustomRules...), incoming.CustomRules...),
		LifeNotes:      append(append([]voiceProfileFact{}, existing.LifeNotes...), incoming.LifeNotes...),
	}
	safe, _ := sanitizeVoiceUserProfile(combined, false)
	safe.UpdatedAtMs = nowMs
	return safe
}

func mergeVoiceCallMemories(existing, incoming []voiceCallMemoryEntry) []voiceCallMemoryEntry {
	all := make([]voiceCallMemoryEntry, 0, len(existing)+len(incoming))
	seen := make(map[string]bool, len(existing)+len(incoming))
	add := func(e voiceCallMemoryEntry) {
		k := fmt.Sprintf("%d|%s|%s", e.EndedAtMs, normalizeProfileKey(e.LastUserTopic), normalizeProfileKey(e.LastOutcome))
		if seen[k] {
			return
		}
		seen[k] = true
		all = append(all, e)
	}
	for _, e := range existing {
		add(e)
	}
	for _, e := range incoming {
		add(e)
	}
	sort.SliceStable(all, func(i, j int) bool {
		return all[i].EndedAtMs < all[j].EndedAtMs
	})
	if len(all) > voiceMemoryMaxEntries {
		all = all[len(all)-voiceMemoryMaxEntries:]
	}
	return all
}

func exportVoiceMemoryBundleFromPaths(profilePath, habitsPath, memoryPath, rulesPath string, nowMs int64) (voiceMemoryBackupBundle, error) {
	profile := readVoiceProfileFromPath(profilePath)
	habits := readSafeHabitsFromPath(habitsPath)
	rawMemories := readVoiceMemoryEntriesLocked(memoryPath)
	// Strip ephemeral machine-local WTPID & PendingDraft on export so migrating to a new PC
	// never collides with unrelated PIDs or announces stale ghost drafts.
	portableMemories := make([]voiceCallMemoryEntry, 0, len(rawMemories))
	for _, m := range rawMemories {
		m.WTPID = 0
		m.PendingDraft = ""
		if m.LastUserTopic == "" && m.LastOutcome == "" {
			continue
		}
		portableMemories = append(portableMemories, m)
	}
	var rulesStore voiceRulesStoreFile
	if rawSt, rerr := readVoiceRulesFileRaw(rulesPath); rerr == nil {
		rulesStore = sanitizeLoadedVoiceRulesStore(rawSt, true)
	} else {
		rulesStore = migrateProfileV1ToVoiceRules(profile, nowMs)
	}
	payload := voiceMemoryBackupPayload{
		Profile:        profile,
		HabitsMarkdown: habits,
		RecentMemories: portableMemories,
		PersonalRules:  &rulesStore,
	}
	sum, err := computeVoiceBackupSHA256(voiceMemoryBackupFormat, voiceMemoryBackupSchemaVer, payload)
	if err != nil {
		return voiceMemoryBackupBundle{}, err
	}
	return voiceMemoryBackupBundle{
		Format:       voiceMemoryBackupFormat,
		SchemaVer:    voiceMemoryBackupSchemaVer,
		ExportedAtMs: nowMs,
		SHA256:       sum,
		Payload:      payload,
	}, nil
}

func validateAndDecodeVoiceMemoryBundle(raw []byte) (voiceMemoryBackupBundle, error) {
	if len(raw) == 0 {
		return voiceMemoryBackupBundle{}, errors.New("备份文件内容为空")
	}
	if len(raw) > voiceMemoryBackupMaxBytes {
		return voiceMemoryBackupBundle{}, fmt.Errorf("备份文件超过大小上限 (%d bytes)", voiceMemoryBackupMaxBytes)
	}
	var bundle voiceMemoryBackupBundle
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&bundle); err != nil {
		return voiceMemoryBackupBundle{}, fmt.Errorf("备份文件 JSON 格式无效或包含未知字段: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return voiceMemoryBackupBundle{}, errors.New("备份文件包含多余的尾部数据")
	}
	if bundle.Format != voiceMemoryBackupFormat {
		return voiceMemoryBackupBundle{}, fmt.Errorf("不支持的备份格式: %q", bundle.Format)
	}
	if bundle.SchemaVer != 1 && bundle.SchemaVer != voiceMemoryBackupSchemaVer {
		return voiceMemoryBackupBundle{}, fmt.Errorf("不支持的备份版本号: %d", bundle.SchemaVer)
	}
	if bundle.SchemaVer == 1 && bundle.Payload.PersonalRules != nil {
		return voiceMemoryBackupBundle{}, errors.New("v1 备份包不允许携带 personal_rules 字段")
	}
	expectedSum := strings.ToLower(strings.TrimSpace(bundle.SHA256))
	if len(expectedSum) != 64 {
		return voiceMemoryBackupBundle{}, errors.New("备份文件缺少有效的 SHA-256 校验值")
	}
	actualSum, err := computeVoiceBackupSHA256(bundle.Format, bundle.SchemaVer, bundle.Payload)
	if err != nil {
		return voiceMemoryBackupBundle{}, fmt.Errorf("计算校验值失败: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(expectedSum), []byte(actualSum)) != 1 {
		return voiceMemoryBackupBundle{}, errors.New("备份文件 SHA-256 校验失败，文件可能已被篡改或损坏")
	}

	// Strictly validate & sanitize all 4 payload sections BEFORE writing anything to disk.
	cleanProfile, err := sanitizeVoiceUserProfile(bundle.Payload.Profile, true)
	if err != nil {
		return voiceMemoryBackupBundle{}, fmt.Errorf("个人画像校验未通过: %w", err)
	}
	bundle.Payload.Profile = cleanProfile

	if bundle.Payload.PersonalRules != nil {
		cleanRules, rerr := validateStrictVoiceRulesStoreForImport(*bundle.Payload.PersonalRules)
		if rerr != nil {
			return voiceMemoryBackupBundle{}, rerr
		}
		bundle.Payload.PersonalRules = &cleanRules
	}

	if strings.TrimSpace(bundle.Payload.HabitsMarkdown) != "" {
		if len(bundle.Payload.HabitsMarkdown) > voiceHabitsMaxFileBytes {
			return voiceMemoryBackupBundle{}, fmt.Errorf("备份中的习惯文件超过字节上限 (%d bytes)", voiceHabitsMaxFileBytes)
		}
		if containsForbiddenVoiceHabit(bundle.Payload.HabitsMarkdown) {
			return voiceMemoryBackupBundle{}, errors.New("备份中的习惯文件包含被安全策略禁止的规则覆盖指令")
		}
		cleanedHabits := sanitizeVoiceHabitContent(bundle.Payload.HabitsMarkdown, 0)
		if utf8.RuneCountInString(cleanedHabits) > voiceHabitsMaxPromptRunes {
			return voiceMemoryBackupBundle{}, fmt.Errorf("备份中的习惯文件超过字符上限 (%d runes)", voiceHabitsMaxPromptRunes)
		}
		if containsForbiddenVoiceHabit(cleanedHabits) {
			return voiceMemoryBackupBundle{}, errors.New("备份中的习惯文件包含被安全策略禁止的规则覆盖指令")
		}
		bundle.Payload.HabitsMarkdown = cleanedHabits
	}

	cleanMemories := make([]voiceCallMemoryEntry, 0, len(bundle.Payload.RecentMemories))
	for _, m := range bundle.Payload.RecentMemories {
		m.WTPID = 0
		m.PendingDraft = ""
		m.SessionTitle = sanitizeVoiceMemoryText(m.SessionTitle, 32)
		m.LastUserTopic = sanitizeVoiceMemoryText(m.LastUserTopic, 48)
		m.LastOutcome = sanitizeVoiceMemoryText(m.LastOutcome, 60)
		if m.LastUserTopic == "" && m.LastOutcome == "" {
			continue
		}
		cleanMemories = append(cleanMemories, m)
	}
	if len(cleanMemories) > voiceMemoryMaxEntries {
		cleanMemories = cleanMemories[len(cleanMemories)-voiceMemoryMaxEntries:]
	}
	bundle.Payload.RecentMemories = cleanMemories
	return bundle, nil
}

func applyVoiceMemoryBundleToPaths(profilePath, habitsPath, memoryPath, rulesPath string, bundle voiceMemoryBackupBundle, mode string, nowMs int64) (voiceMemoryImportResult, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" {
		m = "merge"
	}
	if m != "merge" && m != "replace" {
		return voiceMemoryImportResult{}, fmt.Errorf("不支持的导入模式: %q（仅支持 merge/replace）", mode)
	}

	// Prepare all 4 target payloads in memory before writing any file.
	var nextProfile voiceUserProfile
	var nextHabits string
	var nextMemories []voiceCallMemoryEntry
	var nextRules voiceRulesStoreFile

	existingRules := defaultVoiceRulesStore()
	if rawSt, rerr := readVoiceRulesFileRaw(rulesPath); rerr == nil {
		existingRules = sanitizeLoadedVoiceRulesStore(rawSt, true)
	} else if m == "merge" && errors.Is(rerr, os.ErrNotExist) {
		if localProf := readVoiceProfileFromPath(profilePath); len(localProf.CustomRules) > 0 {
			existingRules = migrateProfileV1ToVoiceRules(localProf, nowMs)
		}
	}
	var incomingRules voiceRulesStoreFile
	if bundle.Payload.PersonalRules != nil {
		incomingRules = *bundle.Payload.PersonalRules
	} else {
		incomingRules = migrateProfileV1ToVoiceRules(bundle.Payload.Profile, nowMs)
	}

	if m == "replace" {
		nextProfile = bundle.Payload.Profile
		nextProfile.UpdatedAtMs = nowMs
		if strings.TrimSpace(bundle.Payload.HabitsMarkdown) != "" {
			nextHabits = strings.TrimSpace(bundle.Payload.HabitsMarkdown) + "\n"
		} else {
			nextHabits = defaultVoiceHabitsContent
		}
		nextMemories = bundle.Payload.RecentMemories
		nextRules = incomingRules
		nextRules.Version = 1
		nextRules.Revision = existingRules.Revision + 1
		if nextRules.Revision <= incomingRules.Revision {
			nextRules.Revision = incomingRules.Revision + 1
		}
		nextRules.UpdatedAtMs = nowMs
		nextRules.MigratedFromProfileV1 = true
	} else {
		existingProfile := readVoiceProfileFromPath(profilePath)
		nextProfile = mergeVoiceProfiles(existingProfile, bundle.Payload.Profile, nowMs)

		existingHabits := readSafeHabitsFromPath(habitsPath)
		var err error
		nextHabits, err = mergeHabitsMarkdown(existingHabits, bundle.Payload.HabitsMarkdown)
		if err != nil {
			return voiceMemoryImportResult{}, err
		}

		existingMemories := readVoiceMemoryEntriesLocked(memoryPath)
		nextMemories = mergeVoiceCallMemories(existingMemories, bundle.Payload.RecentMemories)
		nextRules = mergeVoiceRulesStores(existingRules, incomingRules, nowMs)
	}

	// Pre-serialize and enforce ALL 4 file size caps BEFORE mutating disk (P1-3a).
	nextProfile.Version = 1
	profileRaw, err := json.MarshalIndent(nextProfile, "", "  ")
	if err != nil {
		return voiceMemoryImportResult{}, fmt.Errorf("序列化个人画像失败: %w", err)
	}
	if len(profileRaw) > voiceProfileMaxFileBytes {
		return voiceMemoryImportResult{}, fmt.Errorf("个人记忆档案超过大小上限 (%d bytes)", voiceProfileMaxFileBytes)
	}
	if len(nextHabits) > voiceHabitsMaxFileBytes || utf8.RuneCountInString(nextHabits) > voiceHabitsMaxPromptRunes {
		return voiceMemoryImportResult{}, fmt.Errorf("习惯文件超过大小上限 (%d bytes / %d runes)", voiceHabitsMaxFileBytes, voiceHabitsMaxPromptRunes)
	}
	memRaw, err := json.MarshalIndent(voiceMemoryFile{Version: 1, Entries: nextMemories}, "", "  ")
	if err != nil {
		return voiceMemoryImportResult{}, fmt.Errorf("序列化对话记忆失败: %w", err)
	}
	if len(memRaw) > voiceMemoryMaxFileBytes {
		return voiceMemoryImportResult{}, fmt.Errorf("对话记忆文件超过大小上限 (%d bytes)", voiceMemoryMaxFileBytes)
	}
	nextRules.Version = 1
	if nextRules.PersonalRules == nil {
		nextRules.PersonalRules = []voicePersonalRule{}
	}
	rulesRaw, err := json.MarshalIndent(nextRules, "", "  ")
	if err != nil {
		return voiceMemoryImportResult{}, fmt.Errorf("序列化个性化规则失败: %w", err)
	}
	if len(rulesRaw) > voiceRulesMaxFileBytes {
		return voiceMemoryImportResult{}, fmt.Errorf("个性化规则文件超过大小上限 (%d bytes)", voiceRulesMaxFileBytes)
	}

	// Snapshot existing files for best-effort rollback if step 2, 3, or 4 write fails.
	snapshotFile := func(p string, maxBytes int64) (data []byte, existed bool) {
		if strings.TrimSpace(p) == "" {
			return nil, false
		}
		f, oerr := os.Open(p)
		if oerr != nil {
			return nil, false
		}
		defer f.Close()
		b, rerr := io.ReadAll(io.LimitReader(f, maxBytes+1))
		if rerr != nil || int64(len(b)) > maxBytes {
			return nil, false
		}
		return b, true
	}
	restoreFile := func(p string, data []byte, existed bool, tmpPattern string) {
		if strings.TrimSpace(p) == "" {
			return
		}
		if existed {
			_ = writeFileAtomic0600(p, data, tmpPattern)
		} else {
			_ = os.Remove(p)
		}
	}
	prevProfile, prevProfileExisted := snapshotFile(profilePath, voiceProfileMaxFileBytes)
	prevHabits, prevHabitsExisted := snapshotFile(habitsPath, voiceHabitsMaxFileBytes)
	prevMemory, prevMemoryExisted := snapshotFile(memoryPath, voiceMemoryMaxFileBytes)

	if err := writeFileAtomic0600(profilePath, profileRaw, "voice_profile_*.tmp"); err != nil {
		return voiceMemoryImportResult{}, fmt.Errorf("写入个人画像失败: %w", errors.Join(errVoiceMemoryIO, err))
	}
	if err := writeVoiceHabitsAtomic(habitsPath, nextHabits); err != nil {
		restoreFile(profilePath, prevProfile, prevProfileExisted, "voice_profile_*.tmp")
		return voiceMemoryImportResult{}, fmt.Errorf("写入习惯文件失败: %w", errors.Join(errVoiceMemoryIO, err))
	}
	if err := writeFileAtomic0600(memoryPath, memRaw, "voice_memory_*.tmp"); err != nil {
		restoreFile(habitsPath, prevHabits, prevHabitsExisted, "voice_habits_*.tmp")
		restoreFile(profilePath, prevProfile, prevProfileExisted, "voice_profile_*.tmp")
		return voiceMemoryImportResult{}, fmt.Errorf("写入对话记忆失败: %w", errors.Join(errVoiceMemoryIO, err))
	}
	if strings.TrimSpace(rulesPath) != "" {
		if err := writeFileAtomic0600(rulesPath, rulesRaw, "voice_rules_*.tmp"); err != nil {
			restoreFile(memoryPath, prevMemory, prevMemoryExisted, "voice_memory_*.tmp")
			restoreFile(habitsPath, prevHabits, prevHabitsExisted, "voice_habits_*.tmp")
			restoreFile(profilePath, prevProfile, prevProfileExisted, "voice_profile_*.tmp")
			return voiceMemoryImportResult{}, fmt.Errorf("写入个性化规则失败: %w", errors.Join(errVoiceMemoryIO, err))
		}
	}

	return voiceMemoryImportResult{
		Mode:               m,
		UserNickname:       nextProfile.UserNickname,
		SlangCount:         len(nextProfile.SlangDict),
		PreferencesCount:   len(nextProfile.Preferences),
		CustomRulesCount:   len(nextProfile.CustomRules),
		PersonalRulesCount: len(nextRules.PersonalRules),
		LifeNotesCount:     len(nextProfile.LifeNotes),
		HabitsCustomCount:  len(extractCustomHabitItems(nextHabits)),
		MemoriesCount:      len(nextMemories),
	}, nil
}

func (vc *voiceConciergeManager) exportVoiceMemoryBundle() (voiceMemoryBackupBundle, error) {
	profilePath := vc.resolveProfilePath()
	habitsPath := vc.resolveHabitsPath()
	memoryPath := vc.resolveMemoryPath()
	rulesPath := vc.resolveRulesPath()
	nowMs := vc.now().UnixMilli()

	// Strict lock order: profileMu -> habitsMu -> memoryMu -> rulesMu (never acquire vc.mu inside).
	vc.profileMu.Lock()
	defer vc.profileMu.Unlock()
	vc.habitsMu.Lock()
	defer vc.habitsMu.Unlock()
	vc.memoryMu.Lock()
	defer vc.memoryMu.Unlock()
	vc.rulesMu.Lock()
	defer vc.rulesMu.Unlock()

	return exportVoiceMemoryBundleFromPaths(profilePath, habitsPath, memoryPath, rulesPath, nowMs)
}

func (vc *voiceConciergeManager) importVoiceMemoryBundle(raw []byte, mode string) (voiceMemoryImportResult, error) {
	bundle, err := validateAndDecodeVoiceMemoryBundle(raw)
	if err != nil {
		return voiceMemoryImportResult{}, err
	}
	profilePath := vc.resolveProfilePath()
	habitsPath := vc.resolveHabitsPath()
	memoryPath := vc.resolveMemoryPath()
	rulesPath := vc.resolveRulesPath()
	if profilePath == "" || habitsPath == "" || memoryPath == "" {
		return voiceMemoryImportResult{}, errors.New("当前环境未启用持久化记忆目录")
	}
	if rulesPath == "" {
		rulesPath = filepath.Join(filepath.Dir(profilePath), voiceRulesFileName)
	}
	nowMs := vc.now().UnixMilli()

	// Strict lock order: profileMu -> habitsMu -> memoryMu -> rulesMu.
	vc.profileMu.Lock()
	vc.habitsMu.Lock()
	vc.memoryMu.Lock()
	vc.rulesMu.Lock()
	res, err := applyVoiceMemoryBundleToPaths(profilePath, habitsPath, memoryPath, rulesPath, bundle, mode, nowMs)
	vc.rulesMu.Unlock()
	vc.memoryMu.Unlock()
	vc.habitsMu.Unlock()
	vc.profileMu.Unlock()
	if err == nil {
		vc.broadcastVoiceRulesUpdated(vc.loadVoiceRulesFile())
	}
	return res, err
}

// --- HTTP Handlers (all registered behind checkAuth) ---

func storageDirPlatformHint() string {
	if runtime.GOOS == "windows" {
		return `%LOCALAPPDATA%\wt-mirror`
	}
	return "~/.local/share/wt-mirror"
}

func isVoiceMemoryIOError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errVoiceMemoryIO) {
		return true
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return true
	}
	var linkErr *os.LinkError
	return errors.As(err, &linkErr)
}

// writeVoiceMemoryHTTPError maps storage I/O failures to HTTP 500 without leaking local OS paths,
// and collapses any accidental path segments in validation errors (HTTP 400) (P1-4).
func writeVoiceMemoryHTTPError(w http.ResponseWriter, err error) {
	if isVoiceMemoryIOError(err) {
		http.Error(w, "本机持久化记忆存储读写失败，请检查权限或磁盘空间", http.StatusInternalServerError)
		return
	}
	msg := collapseProfileAbsPaths(scrubSensitiveTokens(err.Error()))
	http.Error(w, msg, http.StatusBadRequest)
}

func (vc *voiceConciergeManager) handleVoiceProfileHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		p := vc.loadUserProfile()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      true,
			"file":    voiceProfileFileName,
			"profile": p,
		})
	case http.MethodPut, http.MethodPost:
		if ok, status, code, msg := vc.authorizeVoiceRulesWrite(r); !ok {
			writeVoiceJSONError(w, status, code, msg, nil)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, voiceProfileMaxFileBytes+2048)
		var req voiceUserProfile
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		// Ignore externally submitted deprecated custom_rules atomically under profileMu
		// (voice_rules.json is the SSOT).
		saved, err := vc.replaceUserProfilePreserveCustomRules(req)
		if err != nil {
			writeVoiceMemoryHTTPError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      true,
			"file":    voiceProfileFileName,
			"profile": saved,
		})
	default:
		http.Error(w, "GET/PUT/POST only", http.StatusMethodNotAllowed)
	}
}

func (vc *voiceConciergeManager) handleVoiceMemorySummaryHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	profile := vc.loadUserProfile()
	habits := vc.loadVoiceHabitsText()
	memories := vc.loadRecentCallMemories()
	rulesStore := vc.loadVoiceRulesFile()

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// Intentionally expose platform hint & basenames (not full OS username paths) over HTTP.
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":               true,
		"storage_dir_hint": storageDirPlatformHint(),
		"files": []string{
			voiceProfileFileName,
			voiceHabitsFileName,
			voiceMemoryFileName,
			voiceRulesFileName,
		},
		"profile":              profile,
		"slang_count":          len(profile.SlangDict),
		"preferences_count":    len(profile.Preferences),
		"custom_rules_count":   len(profile.CustomRules),
		"personal_rules_count": len(rulesStore.PersonalRules),
		"life_notes_count":     len(profile.LifeNotes),
		"habits_custom_count":  len(extractCustomHabitItems(habits)),
		"memories_count":       len(memories),
		"migration_commands": map[string]string{
			"path":   "iflyterm voice memory path",
			"export": "iflyterm voice memory export voice-memory-backup.json",
			"import": "iflyterm voice memory import voice-memory-backup.json --merge",
		},
	})
}

func (vc *voiceConciergeManager) handleVoiceMemoryExportHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	bundle, err := vc.exportVoiceMemoryBundle()
	if err != nil {
		http.Error(w, "导出本机个人记忆失败", http.StatusInternalServerError)
		return
	}
	raw, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		http.Error(w, "导出序列化失败", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="iflyterm-voice-memory-backup.json"`)
	_, _ = w.Write(raw)
}

func (vc *voiceConciergeManager) handleVoiceMemoryImportHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if ok, status, code, msg := vc.authorizeVoiceRulesWrite(r); !ok {
		writeVoiceJSONError(w, status, code, msg, nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, voiceMemoryBackupMaxBytes+4096)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "读取导入内容失败或超过大小上限", http.StatusBadRequest)
		return
	}
	mode := strings.TrimSpace(r.URL.Query().Get("mode"))
	bundleBytes := raw
	// Support either wrapped {"mode":"merge|replace","bundle":{...}} or raw bundle JSON directly.
	var wrapper struct {
		Mode   string          `json:"mode"`
		Bundle json.RawMessage `json:"bundle"`
	}
	if json.Unmarshal(raw, &wrapper) == nil && len(wrapper.Bundle) > 0 && string(wrapper.Bundle) != "null" {
		if strings.TrimSpace(wrapper.Mode) != "" {
			mode = strings.TrimSpace(wrapper.Mode)
		}
		bundleBytes = wrapper.Bundle
	}
	res, err := vc.importVoiceMemoryBundle(bundleBytes, mode)
	if err != nil {
		writeVoiceMemoryHTTPError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":     true,
		"result": res,
	})
}

// --- Offline CLI: iflyterm voice memory [path|summary|export|import] ---

func runVoiceMemoryCLI(args []string) int {
	stateDir := stateRootDir()
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--dir" {
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "[voice memory] 参数 --dir 缺少目录路径")
				return 2
			}
			stateDir = strings.TrimSpace(args[i+1])
			i++
			continue
		}
		filtered = append(filtered, args[i])
	}
	if stateDir == "" {
		stateDir = stateRootDir()
	}
	profilePath := filepath.Join(stateDir, voiceProfileFileName)
	habitsPath := filepath.Join(stateDir, voiceHabitsFileName)
	memoryPath := filepath.Join(stateDir, voiceMemoryFileName)
	rulesPath := filepath.Join(stateDir, voiceRulesFileName)

	sub := "summary"
	subArgs := filtered
	if len(filtered) > 0 {
		sub = filtered[0]
		subArgs = filtered[1:]
	}

	switch sub {
	case "help", "-h", "--help":
		fmt.Println("用法:")
		fmt.Println("  iflyterm voice memory [path|summary]                        查看本机语音长期记忆存储路径与内容概览")
		fmt.Println("  iflyterm voice memory export <备份文件.json>                导出带 SHA-256 校验的个人记忆备份包（用于换电脑/迁移）")
		fmt.Println("  iflyterm voice memory import <备份文件.json> [--merge|--replace]  校验并导入个人记忆备份包（默认 --merge 保留现有习惯）")
		return 0

	case "path", "summary":
		for _, a := range subArgs {
			if strings.HasPrefix(a, "-") {
				fmt.Fprintf(os.Stderr, "[voice memory] 未知参数: %s\n", a)
				return 2
			}
		}
		profile := readVoiceProfileFromPath(profilePath)
		habits := readSafeHabitsFromPath(habitsPath)
		memories := readVoiceMemoryEntriesLocked(memoryPath)
		fmt.Printf("[voice memory] 本机存储目录: %s\n", stateDir)
		for _, item := range []struct {
			label string
			path  string
		}{
			{"长期画像 (昵称/节奏/常用梗/偏好/规则)", profilePath},
			{"个性化规则与行为覆盖 (JSON)", rulesPath},
			{"说话习惯与角色规则 (Markdown)", habitsPath},
			{"最近通话跨会话记忆", memoryPath},
		} {
			st := "尚未创建"
			if info, err := os.Stat(item.path); err == nil {
				st = fmt.Sprintf("%d bytes", info.Size())
			}
			fmt.Printf("  - %s: %s (%s)\n", item.label, item.path, st)
		}
		nick := profile.UserNickname
		if nick == "" {
			nick = "(未设置)"
		}
		personalRulesCnt := 0
		if rawSt, rerr := readVoiceRulesFileRaw(rulesPath); rerr == nil {
			personalRulesCnt = len(sanitizeLoadedVoiceRulesStore(rawSt, false).PersonalRules)
		} else if errors.Is(rerr, os.ErrNotExist) && len(profile.CustomRules) > 0 {
			personalRulesCnt = len(migrateProfileV1ToVoiceRules(profile, 0).PersonalRules)
		}
		fmt.Printf("[voice memory] 当前累积画像: 昵称=%s | 常用梗=%d | 长期偏好=%d | 个性化规则=%d | 旧自定义规则=%d | 生活记录=%d | 自定义习惯=%d | 近期通话记忆=%d\n",
			nick, len(profile.SlangDict), len(profile.Preferences), personalRulesCnt, len(profile.CustomRules), len(profile.LifeNotes),
			len(extractCustomHabitItems(habits)), len(memories))
		if profile.SpeechRhythm != "" {
			fmt.Printf("  语音节奏: %s\n", profile.SpeechRhythm)
		}
		if profile.BroadcastStyle != "" {
			fmt.Printf("  播报风格: %s\n", profile.BroadcastStyle)
		}
		return 0

	case "export":
		outPath := ""
		for i := 0; i < len(subArgs); i++ {
			if subArgs[i] == "--out" {
				if i+1 >= len(subArgs) {
					fmt.Fprintln(os.Stderr, "[voice memory] 参数 --out 缺少文件路径")
					return 2
				}
				outPath = strings.TrimSpace(subArgs[i+1])
				i++
				continue
			}
			if strings.HasPrefix(subArgs[i], "-") {
				fmt.Fprintf(os.Stderr, "[voice memory] 未知参数: %s（可用: --out <文件>）\n", subArgs[i])
				return 2
			}
			if outPath == "" {
				outPath = strings.TrimSpace(subArgs[i])
			} else {
				fmt.Fprintf(os.Stderr, "[voice memory] 多余参数: %s\n", subArgs[i])
				return 2
			}
		}
		if outPath == "" {
			fmt.Fprintln(os.Stderr, "[voice memory] 请指定导出文件路径，例如: iflyterm voice memory export voice-memory-backup.json")
			return 2
		}
		bundle, err := exportVoiceMemoryBundleFromPaths(profilePath, habitsPath, memoryPath, rulesPath, time.Now().UnixMilli())
		if err != nil {
			fmt.Fprintf(os.Stderr, "[voice memory] 导出失败: %v\n", err)
			return 1
		}
		raw, err := json.MarshalIndent(bundle, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "[voice memory] 序列化失败: %v\n", err)
			return 1
		}
		if err := writeFileAtomic0600(outPath, raw, "voice_backup_*.tmp"); err != nil {
			fmt.Fprintf(os.Stderr, "[voice memory] 写入导出文件失败: %v\n", err)
			return 1
		}
		absOut, _ := filepath.Abs(outPath)
		if absOut == "" {
			absOut = outPath
		}
		exportedPersonalRulesCnt := 0
		if bundle.Payload.PersonalRules != nil {
			exportedPersonalRulesCnt = len(bundle.Payload.PersonalRules.PersonalRules)
		}
		fmt.Printf("[voice memory] 导出成功: %s (sha256=%s..., 常用梗=%d, 偏好=%d, 个性化规则=%d, 旧规则=%d, 近期记忆=%d)\n",
			absOut, bundle.SHA256[:12], len(bundle.Payload.Profile.SlangDict),
			len(bundle.Payload.Profile.Preferences), exportedPersonalRulesCnt, len(bundle.Payload.Profile.CustomRules),
			len(bundle.Payload.RecentMemories))
		return 0

	case "import":
		inPath := ""
		mode := "merge"
		for i := 0; i < len(subArgs); i++ {
			switch subArgs[i] {
			case "--merge":
				mode = "merge"
			case "--replace":
				mode = "replace"
			default:
				if strings.HasPrefix(subArgs[i], "-") {
					fmt.Fprintf(os.Stderr, "[voice memory] 未知参数: %s（仅支持 --merge 或 --replace）\n", subArgs[i])
					return 2
				}
				if inPath == "" {
					inPath = strings.TrimSpace(subArgs[i])
				} else {
					fmt.Fprintf(os.Stderr, "[voice memory] 多余参数: %s\n", subArgs[i])
					return 2
				}
			}
		}
		if inPath == "" {
			fmt.Fprintln(os.Stderr, "[voice memory] 请指定要导入的备份文件，例如: iflyterm voice memory import voice-memory-backup.json --merge")
			return 2
		}
		f, err := os.Open(inPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[voice memory] 无法打开备份文件: %v\n", err)
			return 1
		}
		raw, rerr := io.ReadAll(io.LimitReader(f, voiceMemoryBackupMaxBytes+1))
		_ = f.Close()
		if rerr != nil {
			fmt.Fprintf(os.Stderr, "[voice memory] 读取备份文件失败: %v\n", rerr)
			return 1
		}
		bundle, err := validateAndDecodeVoiceMemoryBundle(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[voice memory] 备份校验失败: %v\n", err)
			return 1
		}
		res, err := applyVoiceMemoryBundleToPaths(profilePath, habitsPath, memoryPath, rulesPath, bundle, mode, time.Now().UnixMilli())
		if err != nil {
			fmt.Fprintf(os.Stderr, "[voice memory] 导入写入失败: %v\n", err)
			return 1
		}
		fmt.Printf("[voice memory] 导入成功 (模式=%s): 昵称=%s | 常用梗=%d | 偏好=%d | 个性化规则=%d | 旧规则=%d | 生活记录=%d | 自定义习惯=%d | 近期记忆=%d\n",
			res.Mode, res.UserNickname, res.SlangCount, res.PreferencesCount, res.PersonalRulesCount, res.CustomRulesCount,
			res.LifeNotesCount, res.HabitsCustomCount, res.MemoriesCount)
		return 0

	default:
		fmt.Fprintf(os.Stderr, "未知 voice memory 子命令: %s（支持 path|summary|export|import）\n", sub)
		return 2
	}
}
