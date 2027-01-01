package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	voiceHotwordsDefaultLimit = 50
	voiceHotwordsMaxLimit     = 60
	voiceHotwordsCacheTTL     = 30 * time.Second
	voiceHotwordsTTLSec       = 60
	voiceHotwordsMaxCacheKeys = 32
	voiceHotwordsMinRunes     = 2
	voiceHotwordsMaxRunes     = 32
)

type voiceHotwordItem struct {
	Text  string  `json:"text"`
	Score float64 `json:"score"`
}

type voiceHotwordsCacheEntry struct {
	items       []voiceHotwordItem
	versionHash string
	updatedAt   time.Time
}

var voiceDefaultDevHotwords = []string{
	"iFlyTerm",
	"winbuild",
	"rbuild",
	"ConPTY",
	"mTLS",
	"Relay",
	"Antigravity",
	"Claude",
	"Codex",
	"Whisper",
	"Zipformer",
	"PR",
	"diff",
	"commit",
	"push",
	"branch",
	"rebase",
	"merge",
	"hotfix",
	"refactor",
	"WebSocket",
	"SSE",
	"API",
	"JSON",
	"Kotlin",
	"Golang",
	"Flutter",
	"Gradle",
	"Tailscale",
	"PowerShell",
	"TypeScript",
	"Docker",
}

var voiceHotwordSensitiveSubstrings = []string{
	".env",
	"secret",
	"apikey",
	"api_key",
	"password",
	"passwd",
	"credential",
	"private_key",
	"id_rsa",
	"id_ed25519",
	"keystore",
	"bearer",
	"cookie",
	"clientkey",
	"artifact_auth",
	"access_token",
	"refresh_token",
	"auth_token",
}

func isHighEntropySecretLike(s string) bool {
	if len(s) < 16 {
		return false
	}
	allASCII := true
	hasDigit := false
	hasUpper := false
	hasLower := false
	allHex := true
	freq := make(map[byte]int, 32)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 {
			allASCII = false
			break
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '+' || c == '/' || c == '=') {
			return false
		}
		freq[c]++
		if c >= '0' && c <= '9' {
			hasDigit = true
		} else if c >= 'A' && c <= 'Z' {
			hasUpper = true
			if c > 'F' {
				allHex = false
			}
		} else if c >= 'a' && c <= 'z' {
			hasLower = true
			if c > 'f' {
				allHex = false
			}
		} else {
			allHex = false
		}
	}
	if !allASCII {
		return false
	}
	if allHex && len(s) >= 16 && hasDigit {
		return true
	}
	classes := 0
	if hasDigit {
		classes++
	}
	if hasUpper {
		classes++
	}
	if hasLower {
		classes++
	}
	if classes < 2 || !hasDigit {
		return false
	}
	var entropy float64
	n := float64(len(s))
	for _, cnt := range freq {
		p := float64(cnt) / n
		entropy -= p * math.Log2(p)
	}
	return entropy >= 3.6
}

func sanitizeVoiceHotwordCandidate(raw string) (string, bool) {
	w := strings.TrimSpace(raw)
	w = strings.TrimPrefix(w, "@")
	w = strings.TrimSpace(w)
	if w == "" {
		return "", false
	}
	// Reject path separators, colons, quotes, brackets, or whitespace/control chars inside a single hotword.
	if strings.ContainsAny(w, `/\:*?"<>|'`+"\r\n\t") {
		return "", false
	}
	nRunes := utf8.RuneCountInString(w)
	if nRunes < voiceHotwordsMinRunes || nRunes > voiceHotwordsMaxRunes {
		return "", false
	}
	hasAlphaOrHan := false
	for _, r := range w {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return "", false
		}
		if unicode.IsLetter(r) || unicode.Is(unicode.Han, r) {
			hasAlphaOrHan = true
		}
	}
	if !hasAlphaOrHan {
		return "", false
	}
	low := strings.ToLower(w)
	for _, sub := range voiceHotwordSensitiveSubstrings {
		if strings.Contains(low, sub) {
			return "", false
		}
	}
	if isSensitiveVoiceFileName(w) {
		return "", false
	}
	if strings.HasPrefix(low, "sk-") || strings.HasPrefix(low, "ghp_") || strings.HasPrefix(low, "gho_") ||
		strings.HasPrefix(low, "aiza") || strings.HasPrefix(low, "ift1") || strings.HasPrefix(low, "akia") {
		return "", false
	}
	if isHighEntropySecretLike(w) {
		return "", false
	}
	// If the unified redaction pipeline mutates the word at all, drop it conservatively.
	if scrubVoiceToolOutput(w) != w {
		return "", false
	}
	return w, true
}

func computeVoiceHotwordsVersionHash(items []voiceHotwordItem) string {
	var sb strings.Builder
	for _, it := range items {
		fmt.Fprintf(&sb, "%s|%.1f\n", it.Text, it.Score)
	}
	sum := sha256.Sum256([]byte(sb.String()))
	return hex.EncodeToString(sum[:])[:12]
}

// collectHotwordsUncached aggregates active session aliases/roles (2.0), project dir and
// shallow cached module/short names (1.8, zero blocking git subprocesses), and fixed dev terms (1.5).
func (vc *voiceConciergeManager) collectHotwordsUncached(focusWTPID uint32) []voiceHotwordItem {
	bestByKey := make(map[string]voiceHotwordItem, 64)
	add := func(raw string, score float64) {
		w, ok := sanitizeVoiceHotwordCandidate(raw)
		if !ok {
			return
		}
		key := strings.ToLower(w)
		if prev, exists := bestByKey[key]; !exists || score > prev.Score {
			bestByKey[key] = voiceHotwordItem{Text: w, Score: score}
		}
	}

	tabs := vc.listActiveTabs()
	var focusCwd string
	for _, t := range tabs {
		if t.WTPID == focusWTPID && strings.TrimSpace(t.Cwd) != "" {
			focusCwd = strings.TrimSpace(t.Cwd)
		}
		// Priority 1 (2.0): active session @alias and role short name.
		if alias := strings.TrimSpace(t.Alias); alias != "" {
			add(alias, 2.0)
		}
		if mention := strings.TrimSpace(t.MentionLabel); mention != "" {
			add(mention, 2.0)
		}
		if t.Role != nil {
			if rn := strings.TrimSpace(t.Role.Name); rn != "" {
				add(rn, 2.0)
			}
			if rb := strings.TrimSpace(t.Role.Badge); rb != "" {
				add(rb, 2.0)
			}
		}
		// Priority 2 (1.8): project directory basenames across active sessions.
		if cwd := strings.TrimSpace(t.Cwd); cwd != "" {
			base := filepath.Base(cwd)
			if base != "" && base != "." && base != string(filepath.Separator) {
				add(base, 1.8)
			}
		}
	}

	// Priority 2 (1.8): shallow top-level module/file short names of focus project dir (fast ReadDir only, never git).
	if focusCwd != "" {
		if entries, err := os.ReadDir(focusCwd); err == nil {
			added := 0
			for _, ent := range entries {
				if added >= 24 {
					break
				}
				name := strings.TrimSpace(ent.Name())
				if name == "" || strings.HasPrefix(name, ".") || voiceSkippedWalkDirs[strings.ToLower(name)] {
					continue
				}
				if isSensitiveVoiceFileName(name) {
					continue
				}
				stem := name
				if !ent.IsDir() {
					stem = strings.TrimSuffix(name, filepath.Ext(name))
				}
				if stem == "" || isSensitiveVoiceFileName(stem) {
					continue
				}
				if _, ok := sanitizeVoiceHotwordCandidate(stem); ok {
					add(stem, 1.8)
					added++
				}
			}
		}
	}

	// Priority 3 (1.5): fixed high-frequency iFlyTerm development hotwords.
	for _, hw := range voiceDefaultDevHotwords {
		add(hw, 1.5)
	}

	items := make([]voiceHotwordItem, 0, len(bestByKey))
	for _, it := range bestByKey {
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		return items[i].Text < items[j].Text
	})
	if len(items) > voiceHotwordsMaxLimit {
		items = items[:voiceHotwordsMaxLimit]
	}
	return items
}

func (vc *voiceConciergeManager) getHotwords(focusWTPID uint32, limit int) ([]voiceHotwordItem, string) {
	if limit <= 0 {
		limit = voiceHotwordsDefaultLimit
	}
	if limit > voiceHotwordsMaxLimit {
		limit = voiceHotwordsMaxLimit
	}
	now := vc.now()

	vc.hotwordsCacheMu.Lock()
	if vc.hotwordsCache != nil {
		if ent, ok := vc.hotwordsCache[focusWTPID]; ok && ent != nil && now.Sub(ent.updatedAt) < voiceHotwordsCacheTTL {
			items := ent.items
			vc.hotwordsCacheMu.Unlock()
			if len(items) > limit {
				sliced := append([]voiceHotwordItem(nil), items[:limit]...)
				return sliced, computeVoiceHotwordsVersionHash(sliced)
			}
			out := append([]voiceHotwordItem(nil), items...)
			return out, ent.versionHash
		}
	}
	vc.hotwordsCacheMu.Unlock()

	items := vc.collectHotwordsUncached(focusWTPID)
	fullHash := computeVoiceHotwordsVersionHash(items)

	vc.hotwordsCacheMu.Lock()
	if vc.hotwordsCache == nil {
		vc.hotwordsCache = make(map[uint32]*voiceHotwordsCacheEntry)
	}
	vc.hotwordsCache[focusWTPID] = &voiceHotwordsCacheEntry{
		items:       items,
		versionHash: fullHash,
		updatedAt:   now,
	}
	if len(vc.hotwordsCache) > voiceHotwordsMaxCacheKeys {
		var oldestKey uint32
		var oldestAt time.Time
		first := true
		for k, v := range vc.hotwordsCache {
			if k == focusWTPID {
				continue
			}
			if first || v.updatedAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = v.updatedAt
				first = false
			}
		}
		if !first {
			delete(vc.hotwordsCache, oldestKey)
		}
	}
	vc.hotwordsCacheMu.Unlock()

	if len(items) > limit {
		sliced := append([]voiceHotwordItem(nil), items[:limit]...)
		return sliced, computeVoiceHotwordsVersionHash(sliced)
	}
	return append([]voiceHotwordItem(nil), items...), fullHash
}

// getHotwordsCachedOnly returns hotwords strictly from RAM (0ms, never blocks on os.ReadDir
// or listConversationsAndTabs). On cache miss or staleness, it schedules a single-flight
// background warm-up (when mgr is available) and falls back immediately to default dev hotwords.
func (vc *voiceConciergeManager) getHotwordsCachedOnly(focusWTPID uint32, limit int) []voiceHotwordItem {
	if vc == nil {
		return nil
	}
	if limit <= 0 {
		limit = voiceHotwordsDefaultLimit
	}
	if limit > voiceHotwordsMaxLimit {
		limit = voiceHotwordsMaxLimit
	}
	if vc.listTabsFn != nil {
		items, _ := vc.getHotwords(focusWTPID, limit)
		return items
	}
	now := vc.now()
	vc.hotwordsCacheMu.Lock()
	var cached []voiceHotwordItem
	stale := true
	if vc.hotwordsCache != nil {
		if ent, ok := vc.hotwordsCache[focusWTPID]; ok && ent != nil && len(ent.items) > 0 {
			cached = ent.items
			stale = now.Sub(ent.updatedAt) >= voiceHotwordsCacheTTL
		}
	}
	shouldWarm := false
	if stale && vc.mgr != nil {
		if vc.hotwordsRefreshing == nil {
			vc.hotwordsRefreshing = make(map[uint32]bool)
		}
		if !vc.hotwordsRefreshing[focusWTPID] {
			vc.hotwordsRefreshing[focusWTPID] = true
			shouldWarm = true
		}
	}
	vc.hotwordsCacheMu.Unlock()

	if shouldWarm {
		go func() {
			defer func() {
				_ = recover()
				vc.hotwordsCacheMu.Lock()
				delete(vc.hotwordsRefreshing, focusWTPID)
				vc.hotwordsCacheMu.Unlock()
			}()
			_, _ = vc.getHotwords(focusWTPID, voiceHotwordsMaxLimit)
		}()
	}
	if len(cached) > 0 {
		if len(cached) > limit {
			return append([]voiceHotwordItem(nil), cached[:limit]...)
		}
		return append([]voiceHotwordItem(nil), cached...)
	}

	out := make([]voiceHotwordItem, 0, minInt(limit, len(voiceDefaultDevHotwords)))
	for _, hw := range voiceDefaultDevHotwords {
		if w, ok := sanitizeVoiceHotwordCandidate(hw); ok {
			out = append(out, voiceHotwordItem{Text: w, Score: 1.5})
			if len(out) >= limit {
				break
			}
		}
	}
	return out
}

// buildSTTHotwordsPrompt builds a concise Whisper prompt from Top-N sanitized hotwords within maxRunes.
func (vc *voiceConciergeManager) buildSTTHotwordsPrompt(focusWTPID uint32, maxWords int, maxRunes int) string {
	if vc == nil || maxWords <= 0 || maxRunes <= 0 {
		return ""
	}
	items, _ := vc.getHotwords(focusWTPID, maxWords)
	if len(items) == 0 {
		return ""
	}
	var sb strings.Builder
	used := 0
	for _, it := range items {
		seg := it.Text
		sep := ""
		if sb.Len() > 0 {
			sep = ", "
		}
		addRunes := utf8.RuneCountInString(sep) + utf8.RuneCountInString(seg)
		if used+addRunes > maxRunes {
			break
		}
		sb.WriteString(sep)
		sb.WriteString(seg)
		used += addRunes
	}
	return sb.String()
}

func (vc *voiceConciergeManager) handleVoiceHotwords(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	var focusPID uint32
	if rawPID := strings.TrimSpace(r.URL.Query().Get("focus_wt_pid")); rawPID != "" {
		if n, err := strconv.ParseUint(rawPID, 10, 32); err == nil && n > 0 {
			focusPID = uint32(n)
		}
	}
	limit := voiceHotwordsDefaultLimit
	if rawLim := strings.TrimSpace(r.URL.Query().Get("limit")); rawLim != "" {
		if n, err := strconv.Atoi(rawLim); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > voiceHotwordsMaxLimit {
		limit = voiceHotwordsMaxLimit
	}

	items, versionHash := vc.getHotwords(focusPID, limit)
	if items == nil {
		items = []voiceHotwordItem{}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":           true,
		"version_hash": versionHash,
		"ttl_sec":      voiceHotwordsTTLSec,
		"hotwords":     items,
	})
}
