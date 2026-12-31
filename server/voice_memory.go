package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	voiceMemoryFileName       = "voice_memory.json"
	voiceMemoryMaxFileBytes   = 32 * 1024
	voiceMemoryMaxEntries     = 6
	voiceMemoryPromptEntries  = 3
	voiceMemoryGreetingMaxAge = 48 * time.Hour
)

// voiceCallMemoryEntry stores a compact, redacted summary of one completed voice call
// outside the business repository (stateRootDir/voice_memory.json, mode 0600).
type voiceCallMemoryEntry struct {
	EndedAtMs     int64  `json:"ended_at_ms"`
	WTPID         uint32 `json:"wt_pid,omitempty"`
	SessionTitle  string `json:"session_title,omitempty"`
	LastUserTopic string `json:"last_user_topic,omitempty"`
	LastOutcome   string `json:"last_outcome,omitempty"`
	PendingDraft  string `json:"pending_draft,omitempty"`
	Turns         int    `json:"turns"`
}

type voiceMemoryFile struct {
	Version int                    `json:"version"`
	Entries []voiceCallMemoryEntry `json:"entries"`
}

func defaultVoiceMemoryPath() string {
	return filepath.Join(stateRootDir(), voiceMemoryFileName)
}

func (vc *voiceConciergeManager) resolveMemoryPath() string {
	if vc == nil {
		return ""
	}
	vc.mu.Lock()
	p := strings.TrimSpace(vc.memoryPath)
	isTest := vc.skipIPCheckForTest
	vc.mu.Unlock()
	if p != "" {
		return p
	}
	// Never touch user's real local memory file during unit tests unless memoryPath is explicitly set.
	if isTest {
		return ""
	}
	return defaultVoiceMemoryPath()
}

func stripControlAndFormatRunes(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// sanitizeVoiceMemoryText enforces the full safety chain (P0-3):
// 1) strip all Control and Cf (zero-width/BiDi) runes;
// 2) strip untrusted tag escapes and check containsForbiddenVoiceHabit on the FULL untruncated text;
// 3) redact secrets, collapse abs paths, clean & truncate via formatSpokenDraftSummary;
// 4) re-verify !containsForbiddenVoiceHabit on the final output.
func sanitizeVoiceMemoryText(raw string, maxRunes int) string {
	cleaned := stripControlAndFormatRunes(raw)
	cleaned = reVoiceUntrustedTag.ReplaceAllString(cleaned, "")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" || containsForbiddenVoiceHabit(cleaned) {
		return ""
	}
	out := formatSpokenDraftSummary(cleaned, maxRunes)
	out = reVoiceUntrustedTag.ReplaceAllString(out, "")
	out = strings.TrimSpace(out)
	if out == "" || containsForbiddenVoiceHabit(out) {
		return ""
	}
	return out
}

func isTrivialVoiceUtteranceForMemory(text string) bool {
	t := strings.TrimSpace(text)
	if utf8.RuneCountInString(t) < 4 {
		return true
	}
	if isExplicitVoiceSendConfirmation(t) || isPendingDraftVoiceConfirm(t) {
		return true
	}
	for _, bye := range []string{
		"挂了吧", "挂断", "先聊到这", "先这样吧", "拜拜", "再见", "没事了",
		"退下", "下线", "结束通话", "先忙", "歇着", "不聊了", "不用了",
		"没啥事", "没有事", "收工", "解散", "跪安",
	} {
		if strings.Contains(t, bye) && utf8.RuneCountInString(t) <= 14 {
			return true
		}
	}
	return false
}

// snapshotSessionMemoryLocked extracts a compact redacted memory record from a voice session.
// Caller MUST hold vc.mu and MUST NOT call external title callbacks or disk I/O until vc.mu is released.
func (vc *voiceConciergeManager) snapshotSessionMemoryLocked(s *voiceSession, activeDraft *voicePendingDispatch) (voiceCallMemoryEntry, bool) {
	if s == nil {
		return voiceCallMemoryEntry{}, false
	}
	var lastTopic, lastOutcome string
	turns := 0
	for i := len(s.Messages) - 1; i >= 0; i-- {
		m := s.Messages[i]
		if m.Role == "user" {
			turns++
			if lastTopic == "" && !isTrivialVoiceUtteranceForMemory(m.Content) {
				lastTopic = sanitizeVoiceMemoryText(m.Content, 48)
			}
		} else if m.Role == "assistant" && lastOutcome == "" {
			cleaned := sanitizeVoiceMemoryText(m.Content, 60)
			if cleaned != "" &&
				!strings.Contains(cleaned, "下次见") &&
				!strings.Contains(cleaned, "一路顺风") &&
				!strings.Contains(cleaned, "退下了") &&
				!strings.Contains(cleaned, "有事随时喊我") &&
				!strings.Contains(cleaned, "有事随时叫我") {
				lastOutcome = cleaned
			}
		}
	}
	pendingSummary := ""
	if activeDraft != nil {
		pendingSummary = sanitizeVoiceMemoryText(activeDraft.Summary, 36)
		if pendingSummary == "" {
			pendingSummary = sanitizeVoiceMemoryText(activeDraft.Prompt, 36)
		}
	}
	if lastTopic == "" && lastOutcome == "" && pendingSummary == "" {
		return voiceCallMemoryEntry{}, false
	}
	return voiceCallMemoryEntry{
		EndedAtMs:     vc.now().UnixMilli(),
		WTPID:         s.TargetWTPID,
		LastUserTopic: lastTopic,
		LastOutcome:   lastOutcome,
		PendingDraft:  pendingSummary,
		Turns:         turns,
	}, true
}

func (vc *voiceConciergeManager) loadRecentCallMemories() []voiceCallMemoryEntry {
	path := vc.resolveMemoryPath()
	if path == "" {
		return nil
	}
	vc.memoryMu.Lock()
	defer vc.memoryMu.Unlock()
	return readVoiceMemoryEntriesLocked(path)
}

func readVoiceMemoryEntriesLocked(path string) []voiceCallMemoryEntry {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	// Use LimitReader(max+1) directly on the open FD to prevent TOCTOU size bypass.
	raw, err := io.ReadAll(io.LimitReader(f, voiceMemoryMaxFileBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > voiceMemoryMaxFileBytes {
		return nil
	}
	var mf voiceMemoryFile
	if err := json.Unmarshal(raw, &mf); err != nil {
		return nil
	}
	out := make([]voiceCallMemoryEntry, 0, len(mf.Entries))
	for _, e := range mf.Entries {
		e.SessionTitle = sanitizeVoiceMemoryText(e.SessionTitle, 32)
		e.LastUserTopic = sanitizeVoiceMemoryText(e.LastUserTopic, 48)
		e.LastOutcome = sanitizeVoiceMemoryText(e.LastOutcome, 60)
		e.PendingDraft = sanitizeVoiceMemoryText(e.PendingDraft, 36)
		if e.LastUserTopic == "" && e.LastOutcome == "" && e.PendingDraft == "" {
			continue
		}
		out = append(out, e)
	}
	if len(out) > voiceMemoryMaxEntries {
		out = out[len(out)-voiceMemoryMaxEntries:]
	}
	return out
}

func (vc *voiceConciergeManager) recordCallMemory(entry voiceCallMemoryEntry) {
	path := vc.resolveMemoryPath()
	if path == "" {
		return
	}
	// Resolve cached session title outside vc.mu before acquiring memoryMu.
	if entry.SessionTitle == "" && entry.WTPID > 0 && vc.getCachedTitle != nil {
		entry.SessionTitle = vc.getCachedTitle(entry.WTPID)
	}
	entry.SessionTitle = sanitizeVoiceMemoryText(entry.SessionTitle, 32)
	entry.LastUserTopic = sanitizeVoiceMemoryText(entry.LastUserTopic, 48)
	entry.LastOutcome = sanitizeVoiceMemoryText(entry.LastOutcome, 60)
	entry.PendingDraft = sanitizeVoiceMemoryText(entry.PendingDraft, 36)
	if entry.LastUserTopic == "" && entry.LastOutcome == "" && entry.PendingDraft == "" {
		return
	}

	vc.memoryMu.Lock()
	defer vc.memoryMu.Unlock()
	entries := readVoiceMemoryEntriesLocked(path)
	entries = append(entries, entry)
	if len(entries) > voiceMemoryMaxEntries {
		entries = entries[len(entries)-voiceMemoryMaxEntries:]
	}
	raw, err := json.MarshalIndent(voiceMemoryFile{Version: 1, Entries: entries}, "", "  ")
	if err != nil {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, "voice_memory_*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	_ = os.Chmod(tmpName, 0o600)
	if err := renameWithRetry(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
	}
}

func spokenAssistantDisplayName(raw string) string {
	name := sanitizeAssistantName(raw)
	if name == "9527" {
		return "九五二七"
	}
	return name
}

func timeOfDayGreetingCN(now time.Time) string {
	h := now.Hour()
	switch {
	case h >= 5 && h < 9:
		return "早上好"
	case h >= 9 && h < 12:
		return "上午好"
	case h >= 12 && h < 14:
		return "中午好"
	case h >= 14 && h < 18:
		return "下午好"
	case h >= 18 && h < 23:
		return "晚上好"
	default:
		return "夜深了，辛苦了"
	}
}

// hasLiveUnsentDraftForPID performs a 0ms live memory check on synced input drafts
// (or active unconsumed voice drafts) so greetings never announce ghost drafts that
// the user already sent or cleared in the chat input box (P1-1).
func (vc *voiceConciergeManager) hasLiveUnsentDraftForPID(focusWTPID uint32) bool {
	if vc == nil || focusWTPID == 0 {
		return false
	}
	var convID string
	if tab, ok := vc.findTabByPID(focusWTPID); ok {
		convID = tab.ConversationID
	}
	if vc.getInputDraftFn != nil {
		if strings.TrimSpace(vc.getInputDraftFn(convID, focusWTPID).Text) != "" {
			return true
		}
	} else if vc.mgr != nil && vc.mgr.drafts != nil {
		if strings.TrimSpace(vc.mgr.drafts.Get(convID, focusWTPID).Text) != "" {
			return true
		}
	}
	now := vc.now()
	vc.mu.Lock()
	defer vc.mu.Unlock()
	for _, d := range vc.dispatches {
		if d != nil && d.TargetWTPID == focusWTPID && !d.Consumed && now.Before(d.ExpiresAt) {
			return true
		}
	}
	return false
}

// buildWarmSessionGreeting creates a polite, friendly time-aware greeting scoped strictly
// to focusWTPID (no cross-project leakage), verifies live draft existence before announcing
// a pending draft, and guarantees the output can never trigger looksLikeAssistantAskedToSend.
func (vc *voiceConciergeManager) buildWarmSessionGreeting(assistantName string, focusWTPID uint32) (string, int) {
	now := vc.now()
	greet := timeOfDayGreetingCN(now)
	displayName := spokenAssistantDisplayName(assistantName)
	profile := vc.loadUserProfile()
	greetPrefix := greet
	if profile.UserNickname != "" {
		greetPrefix = fmt.Sprintf("%s，%s", greet, profile.UserNickname)
	}
	neutral := fmt.Sprintf("%s，我是%s，随时待命，有什么需要直接说就好。", greetPrefix, displayName)
	if looksLikeAssistantAskedToSend(neutral) {
		neutral = fmt.Sprintf("%s，我是%s，随时待命，有什么需要直接说就好。", greet, displayName)
	}
	if looksLikeAssistantAskedToSend(neutral) {
		neutral = fmt.Sprintf("%s，我是九五二七，随时待命，有什么需要直接说就好。", greet)
	}
	memories := vc.loadRecentCallMemories()
	if len(memories) == 0 {
		return neutral, 0
	}

	var picked *voiceCallMemoryEntry
	if focusWTPID > 0 {
		// Strict session isolation (P1-1): never bleed project A's draft or topic into project B.
		for i := len(memories) - 1; i >= 0; i-- {
			if memories[i].WTPID == focusWTPID {
				picked = &memories[i]
				break
			}
		}
	} else {
		picked = &memories[len(memories)-1]
	}
	if picked == nil {
		cand := fmt.Sprintf("%s，我是%s，很高兴再次为你服务，有什么需要直接说就好。", greetPrefix, displayName)
		if looksLikeAssistantAskedToSend(cand) {
			return neutral, len(memories)
		}
		return cand, len(memories)
	}

	candidate := fmt.Sprintf("%s，我是%s，很高兴再次为你服务，有什么需要直接说就好。", greetPrefix, displayName)
	age := now.Sub(time.UnixMilli(picked.EndedAtMs))
	if age >= 0 && age <= voiceMemoryGreetingMaxAge && picked.PendingDraft != "" &&
		(focusWTPID == 0 || vc.hasLiveUnsentDraftForPID(focusWTPID)) {
		// Privacy-safe greeting: remind that an unsent draft exists without reciting
		// potentially sensitive draft content aloud on speaker.
		candidate = fmt.Sprintf("%s，我是%s。上次还有一条未发出的草稿，今天要先接着处理，还是聊点别的？",
			greetPrefix, displayName)
	}
	// Defense-in-depth (P0-2): never let interpolated memory text accidentally satisfy
	// looksLikeAssistantAskedToSend on Turn 0.
	if looksLikeAssistantAskedToSend(candidate) {
		return neutral, len(memories)
	}
	return candidate, len(memories)
}

func (vc *voiceConciergeManager) buildRecentCallMemoriesPromptJSON(focusWTPID uint32) string {
	memories := vc.loadRecentCallMemories()
	if len(memories) == 0 {
		return ""
	}
	filtered := make([]voiceCallMemoryEntry, 0, voiceMemoryPromptEntries)
	// Prefer memories from the same focusWTPID; strip PendingDraft on any non-matching WTPID
	// so project A's pending draft is never leaked into project B's prompt (P1-1).
	for i := len(memories) - 1; i >= 0 && len(filtered) < voiceMemoryPromptEntries; i-- {
		m := memories[i]
		if focusWTPID > 0 && m.WTPID != 0 && m.WTPID != focusWTPID {
			continue
		}
		if focusWTPID > 0 && m.PendingDraft != "" && !vc.hasLiveUnsentDraftForPID(focusWTPID) {
			m.PendingDraft = ""
		}
		filtered = append(filtered, m)
	}
	if len(filtered) == 0 {
		return ""
	}
	// Restore chronological order.
	for i, j := 0, len(filtered)-1; i < j; i, j = i+1, j-1 {
		filtered[i], filtered[j] = filtered[j], filtered[i]
	}
	return marshalToolJSON(map[string]any{
		"recent_call_memories": filtered,
	})
}
