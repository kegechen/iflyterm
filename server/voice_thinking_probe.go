package main

import (
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	voiceReasoningNegCacheMax  = 64
	voiceReasoningNegCacheTTL  = 6 * time.Hour
	voiceThinkingProbeCacheMax = voiceReasoningNegCacheMax
	voiceThinkingProbeCacheTTL = voiceReasoningNegCacheTTL
	voiceUsageOptNegCacheMax   = 64
	voiceUsageOptNegCacheTTL   = 6 * time.Hour
)

// voiceThinkingStrategy identifies a single mutually-exclusive upstream parameter
// strategy used to suppress implicit chain-of-thought reasoning on OpenAI-compatible gateways.
type voiceThinkingStrategy string

const (
	thinkingStratReasoningNone       voiceThinkingStrategy = "reasoning_effort_none"
	thinkingStratReasoningMinimal    voiceThinkingStrategy = "reasoning_effort_minimal"
	thinkingStratReasoningLow        voiceThinkingStrategy = "reasoning_effort_low"
	thinkingStratEnableThinkingFalse voiceThinkingStrategy = "enable_thinking_false"
	thinkingStratThinkingDisabled    voiceThinkingStrategy = "thinking_disabled"
	thinkingStratChatTemplateNoThink voiceThinkingStrategy = "chat_template_enable_thinking_false"
	thinkingStratOmit                voiceThinkingStrategy = "omit"
)

type voiceThinkingProbeEntry struct {
	OverrideMode string
	Candidates   []voiceThinkingStrategy
	Cursor       int
	LockedOK     bool
	ExpiresAt    time.Time
	UpdatedAt    time.Time
}

// voiceUpstreamStreamMetrics captures per-call token usage, truncation, and thinking metadata.
type voiceUpstreamStreamMetrics struct {
	PromptTokens     int
	CompletionTokens int
	CachedTokens     int
	FinishReason     string
	ThinkingStrategy string
	ReasoningChars   int
}

// voiceOpenAI400Class classifies an OpenAI-compatible HTTP 400/422 rejection so
// stream_options.include_usage fallback stays strictly orthogonal to thinkingProbeState.
type voiceOpenAI400Class int

const (
	openai400None voiceOpenAI400Class = iota
	openai400Unrelated
	openai400UsageOnly
	openai400ThinkingOnly
	openai400Both
	openai400Generic
)

func normalizeVoiceThinkingOffMode(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func isClassicNonThinkingModel(base string) bool {
	if base == "" {
		return true
	}
	if strings.HasPrefix(base, "gpt-3.5") {
		return true
	}
	if base == "gpt-4o" ||
		strings.HasPrefix(base, "gpt-4o-") ||
		strings.HasPrefix(base, "gpt-4o_") ||
		strings.HasPrefix(base, "gpt-4o.") ||
		strings.HasPrefix(base, "gpt-4o:") {
		return true
	}
	return false
}

func isOpenAIStrongReasoningModel(base string) bool {
	for _, prefix := range []string{"o1", "o3", "o4"} {
		if base == prefix ||
			strings.HasPrefix(base, prefix+"-") ||
			strings.HasPrefix(base, prefix+"_") ||
			strings.HasPrefix(base, prefix+".") ||
			strings.HasPrefix(base, prefix+":") {
			return true
		}
	}
	return false
}

func isOfficialDashScopeBase(apiBase string) bool {
	u, err := url.Parse(strings.TrimSpace(apiBase))
	if err != nil || u == nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == "dashscope.aliyuncs.com" || host == "dashscope-intl.aliyuncs.com"
}

func isGeminiOpenAICompat(apiBase, baseModel string) bool {
	if strings.Contains(baseModel, "gemini") {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(apiBase))
	if err != nil || u == nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == "generativelanguage.googleapis.com"
}

func normalizedModelBaseName(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(m, "/"); idx >= 0 && idx+1 < len(m) {
		return m[idx+1:]
	}
	return m
}

// shouldSendReasoningEffortNone reports whether the model can accept reasoning_effort:"none"
// as its initial suppression candidate (retained for compatibility and unit tests).
func shouldSendReasoningEffortNone(model string) bool {
	base := normalizedModelBaseName(model)
	if base == "" {
		return false
	}
	if isOpenAIStrongReasoningModel(base) || isClassicNonThinkingModel(base) {
		return false
	}
	return true
}

// thinkingCandidateSequence returns the strictly mutually-exclusive ordered list of
// thinking-suppression strategies for the given upstream (apiBase, model, overrideMode).
func thinkingCandidateSequence(apiBase, model, overrideMode string) []voiceThinkingStrategy {
	switch normalizeVoiceThinkingOffMode(overrideMode) {
	case "omit", "off":
		return []voiceThinkingStrategy{thinkingStratOmit}
	case string(thinkingStratReasoningNone), "none":
		return []voiceThinkingStrategy{thinkingStratReasoningNone, thinkingStratOmit}
	case string(thinkingStratReasoningMinimal), "minimal":
		return []voiceThinkingStrategy{thinkingStratReasoningMinimal, thinkingStratOmit}
	case string(thinkingStratReasoningLow), "low":
		return []voiceThinkingStrategy{thinkingStratReasoningLow, thinkingStratOmit}
	case string(thinkingStratEnableThinkingFalse):
		return []voiceThinkingStrategy{thinkingStratEnableThinkingFalse, thinkingStratOmit}
	case string(thinkingStratThinkingDisabled):
		return []voiceThinkingStrategy{thinkingStratThinkingDisabled, thinkingStratOmit}
	case string(thinkingStratChatTemplateNoThink):
		return []voiceThinkingStrategy{thinkingStratChatTemplateNoThink, thinkingStratOmit}
	}

	base := normalizedModelBaseName(model)
	if isClassicNonThinkingModel(base) {
		return []voiceThinkingStrategy{thinkingStratOmit}
	}
	if isOpenAIStrongReasoningModel(base) {
		return []voiceThinkingStrategy{thinkingStratReasoningLow, thinkingStratOmit}
	}
	if isGeminiOpenAICompat(apiBase, base) {
		return []voiceThinkingStrategy{
			thinkingStratReasoningNone,
			thinkingStratReasoningMinimal,
			thinkingStratReasoningLow,
			thinkingStratOmit,
		}
	}
	if isOfficialDashScopeBase(apiBase) {
		return []voiceThinkingStrategy{
			thinkingStratEnableThinkingFalse,
			thinkingStratReasoningNone,
			thinkingStratOmit,
		}
	}
	return []voiceThinkingStrategy{
		thinkingStratReasoningNone,
		thinkingStratEnableThinkingFalse,
		thinkingStratThinkingDisabled,
		thinkingStratChatTemplateNoThink,
		thinkingStratOmit,
	}
}

// applyThinkingStrategyToPayload injects at most ONE mutually-exclusive thinking-suppression
// field into an OpenAI-compatible request payload.
func applyThinkingStrategyToPayload(payload map[string]any, strat voiceThinkingStrategy) {
	if payload == nil {
		return
	}
	delete(payload, "reasoning_effort")
	delete(payload, "enable_thinking")
	delete(payload, "thinking")
	delete(payload, "chat_template_kwargs")
	switch strat {
	case thinkingStratReasoningNone:
		payload["reasoning_effort"] = "none"
	case thinkingStratReasoningMinimal:
		payload["reasoning_effort"] = "minimal"
	case thinkingStratReasoningLow:
		payload["reasoning_effort"] = "low"
	case thinkingStratEnableThinkingFalse:
		payload["enable_thinking"] = false
	case thinkingStratThinkingDisabled:
		payload["thinking"] = map[string]any{"type": "disabled"}
	case thinkingStratChatTemplateNoThink:
		payload["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
	case thinkingStratOmit:
		// Intentionally omit all thinking fields.
	}
}

func thinkingProbeKey(apiBase, model string) string {
	b := strings.ToLower(strings.TrimRight(strings.TrimSpace(apiBase), "/"))
	m := strings.ToLower(strings.TrimSpace(model))
	return b + "|" + m
}

func isReasoningEffortRejectStatus(statusCode int, errSnippet string) bool {
	cls := classifyOpenAI400Error(statusCode, errSnippet)
	return cls == openai400ThinkingOnly || cls == openai400Both || cls == openai400Generic
}

func classifyOpenAI400Error(statusCode int, errSnippet string) voiceOpenAI400Class {
	if statusCode != http.StatusBadRequest && statusCode != http.StatusUnprocessableEntity {
		return openai400None
	}
	low := strings.ToLower(strings.TrimSpace(errSnippet))
	for _, unrelated := range []string{
		"context_length", "context length", "maximum context",
		"insufficient_quota", "quota", "billing", "balance",
		"rate_limit", "rate limit", "content_filter", "content_policy",
		"model_not_found", "invalid_api_key",
	} {
		if strings.Contains(low, unrelated) {
			return openai400Unrelated
		}
	}
	mentionsUsage := strings.Contains(low, "stream_options") || strings.Contains(low, "include_usage")
	mentionsThinking := strings.Contains(low, "reasoning_effort") ||
		strings.Contains(low, "reasoning") ||
		strings.Contains(low, "enable_thinking") ||
		strings.Contains(low, "chat_template_kwargs") ||
		strings.Contains(low, "thinking")
	switch {
	case mentionsUsage && mentionsThinking:
		return openai400Both
	case mentionsUsage:
		return openai400UsageOnly
	case mentionsThinking:
		return openai400ThinkingOnly
	default:
		return openai400Generic
	}
}

func indexOfThinkingStrategy(seq []voiceThinkingStrategy, target voiceThinkingStrategy) int {
	for i, s := range seq {
		if s == target {
			return i
		}
	}
	return -1
}

func (vc *voiceConciergeManager) currentThinkingStrategy(apiBase, model, overrideMode string) voiceThinkingStrategy {
	seq := thinkingCandidateSequence(apiBase, model, overrideMode)
	if len(seq) == 0 {
		return thinkingStratOmit
	}
	if vc == nil {
		return seq[0]
	}
	key := thinkingProbeKey(apiBase, model)
	normOverride := normalizeVoiceThinkingOffMode(overrideMode)
	now := vc.now()

	vc.thinkingProbeMu.Lock()
	defer vc.thinkingProbeMu.Unlock()
	if vc.thinkingProbeCache == nil {
		return seq[0]
	}
	entry, ok := vc.thinkingProbeCache[key]
	if !ok || entry == nil {
		return seq[0]
	}
	if now.After(entry.ExpiresAt) || entry.OverrideMode != normOverride || len(entry.Candidates) == 0 {
		delete(vc.thinkingProbeCache, key)
		return seq[0]
	}
	idx := entry.Cursor
	if idx < 0 {
		idx = 0
	}
	if idx >= len(entry.Candidates) {
		idx = len(entry.Candidates) - 1
	}
	return entry.Candidates[idx]
}

func (vc *voiceConciergeManager) nextThinkingStrategy(apiBase, model, overrideMode string, cur voiceThinkingStrategy) voiceThinkingStrategy {
	seq := thinkingCandidateSequence(apiBase, model, overrideMode)
	if len(seq) == 0 {
		return thinkingStratOmit
	}
	idx := indexOfThinkingStrategy(seq, cur)
	if idx < 0 || idx+1 >= len(seq) {
		return thinkingStratOmit
	}
	return seq[idx+1]
}

func (vc *voiceConciergeManager) upsertThinkingProbeEntryLocked(
	key string,
	normOverride string,
	seq []voiceThinkingStrategy,
	cursor int,
	lockedOK bool,
	now time.Time,
) {
	if vc.thinkingProbeCache == nil {
		vc.thinkingProbeCache = make(map[string]*voiceThinkingProbeEntry)
	}
	if cursor < 0 {
		cursor = 0
	}
	if cursor >= len(seq) {
		cursor = len(seq) - 1
	}
	if prev, exists := vc.thinkingProbeCache[key]; exists && prev != nil && !now.After(prev.ExpiresAt) && prev.OverrideMode == normOverride {
		// Monotonic forward guard: ignore stale/out-of-order callbacks from earlier strategies
		// so concurrent requests never regress the probe cursor or downgrade a locked-OK state.
		if prev.Cursor > cursor {
			return
		}
		if prev.Cursor == cursor && prev.LockedOK && !lockedOK {
			return
		}
	}
	if _, exists := vc.thinkingProbeCache[key]; !exists && len(vc.thinkingProbeCache) >= voiceThinkingProbeCacheMax {
		for k, v := range vc.thinkingProbeCache {
			if v == nil || now.After(v.ExpiresAt) {
				delete(vc.thinkingProbeCache, k)
			}
		}
		for len(vc.thinkingProbeCache) >= voiceThinkingProbeCacheMax {
			var oldestKey string
			var oldestTime time.Time
			for k, v := range vc.thinkingProbeCache {
				if v == nil {
					oldestKey = k
					break
				}
				if oldestKey == "" || v.UpdatedAt.Before(oldestTime) {
					oldestKey = k
					oldestTime = v.UpdatedAt
				}
			}
			if oldestKey == "" {
				break
			}
			delete(vc.thinkingProbeCache, oldestKey)
		}
	}
	candsCopy := append([]voiceThinkingStrategy(nil), seq...)
	vc.thinkingProbeCache[key] = &voiceThinkingProbeEntry{
		OverrideMode: normOverride,
		Candidates:   candsCopy,
		Cursor:       cursor,
		LockedOK:     lockedOK,
		ExpiresAt:    now.Add(voiceThinkingProbeCacheTTL),
		UpdatedAt:    now,
	}
}

// recordThinkingOutcome updates thinkingProbeState after an HTTP 200 response:
//   - If reasoningChars == 0 and !sawThink: locks the current strategy as OK (6h TTL).
//   - If reasoningChars > 0 or sawThink (Dimension 2 silent_noop): marks the current candidate
//     as ineffective and advances cursor to the next candidate for subsequent turns (6h TTL).
func (vc *voiceConciergeManager) recordThinkingOutcome(
	apiBase, model, overrideMode string,
	usedStrat voiceThinkingStrategy,
	reasoningChars int,
	sawThink bool,
) {
	if vc == nil {
		return
	}
	seq := thinkingCandidateSequence(apiBase, model, overrideMode)
	if len(seq) == 0 {
		return
	}
	idx := indexOfThinkingStrategy(seq, usedStrat)
	if idx < 0 {
		idx = len(seq) - 1
	}
	key := thinkingProbeKey(apiBase, model)
	normOverride := normalizeVoiceThinkingOffMode(overrideMode)
	now := vc.now()

	vc.thinkingProbeMu.Lock()
	defer vc.thinkingProbeMu.Unlock()
	if usedStrat == thinkingStratOmit {
		vc.upsertThinkingProbeEntryLocked(key, normOverride, seq, idx, true, now)
		return
	}
	if reasoningChars > 0 || sawThink {
		// Dimension 2: HTTP 200 silent_noop -> advance cursor for next turn.
		nextCursor := idx + 1
		if nextCursor >= len(seq) {
			nextCursor = len(seq) - 1
		}
		vc.upsertThinkingProbeEntryLocked(key, normOverride, seq, nextCursor, false, now)
		return
	}
	vc.upsertThinkingProbeEntryLocked(key, normOverride, seq, idx, true, now)
}

// recordThinkingExplicitReject advances the cursor past rejectedStrat when the upstream
// explicitly rejected that thinking parameter with HTTP 400/422.
func (vc *voiceConciergeManager) recordThinkingExplicitReject(
	apiBase, model, overrideMode string,
	rejectedStrat voiceThinkingStrategy,
) {
	if vc == nil || rejectedStrat == thinkingStratOmit {
		return
	}
	seq := thinkingCandidateSequence(apiBase, model, overrideMode)
	if len(seq) == 0 {
		return
	}
	idx := indexOfThinkingStrategy(seq, rejectedStrat)
	if idx < 0 {
		return
	}
	nextCursor := idx + 1
	if nextCursor >= len(seq) {
		nextCursor = len(seq) - 1
	}
	key := thinkingProbeKey(apiBase, model)
	normOverride := normalizeVoiceThinkingOffMode(overrideMode)
	now := vc.now()

	vc.thinkingProbeMu.Lock()
	defer vc.thinkingProbeMu.Unlock()
	vc.upsertThinkingProbeEntryLocked(key, normOverride, seq, nextCursor, false, now)
}

func (vc *voiceConciergeManager) isUsageOptUnsupported(apiBase, model string) bool {
	if vc == nil {
		return false
	}
	key := thinkingProbeKey(apiBase, model)
	now := vc.now()
	vc.usageOptNegMu.Lock()
	defer vc.usageOptNegMu.Unlock()
	if vc.usageOptNegCache == nil {
		return false
	}
	exp, ok := vc.usageOptNegCache[key]
	if !ok {
		return false
	}
	if now.After(exp) {
		delete(vc.usageOptNegCache, key)
		return false
	}
	return true
}

func (vc *voiceConciergeManager) markUsageOptUnsupported(apiBase, model string) {
	if vc == nil {
		return
	}
	key := thinkingProbeKey(apiBase, model)
	now := vc.now()
	exp := now.Add(voiceUsageOptNegCacheTTL)
	vc.usageOptNegMu.Lock()
	defer vc.usageOptNegMu.Unlock()
	if vc.usageOptNegCache == nil {
		vc.usageOptNegCache = make(map[string]time.Time)
	}
	if _, exists := vc.usageOptNegCache[key]; !exists && len(vc.usageOptNegCache) >= voiceUsageOptNegCacheMax {
		for k, v := range vc.usageOptNegCache {
			if now.After(v) {
				delete(vc.usageOptNegCache, k)
			}
		}
		for len(vc.usageOptNegCache) >= voiceUsageOptNegCacheMax {
			var oldestKey string
			var oldestExp time.Time
			for k, v := range vc.usageOptNegCache {
				if oldestKey == "" || v.Before(oldestExp) {
					oldestKey = k
					oldestExp = v
				}
			}
			if oldestKey == "" {
				break
			}
			delete(vc.usageOptNegCache, oldestKey)
		}
	}
	vc.usageOptNegCache[key] = exp
}

func (vc *voiceConciergeManager) clearThinkingAndUsageCaches() {
	if vc == nil {
		return
	}
	vc.thinkingProbeMu.Lock()
	vc.thinkingProbeCache = make(map[string]*voiceThinkingProbeEntry)
	vc.thinkingProbeMu.Unlock()

	vc.usageOptNegMu.Lock()
	vc.usageOptNegCache = make(map[string]time.Time)
	vc.usageOptNegMu.Unlock()
}

// voiceThinkBlockFilter strips <think>...</think> blocks incrementally across arbitrary
// SSE chunk boundaries while counting stripped reasoning runes for telemetry and Dimension 2 probing.
type voiceThinkBlockFilter struct {
	inThink        bool
	pending        string
	totalRunes     int
	sawThinkBlock  bool
	emittedVisible bool
	trimLeadingNL  bool
}

const (
	voiceThinkOpenTag  = "<think>"
	voiceThinkCloseTag = "</think>"
)

func indexFoldASCII(s, needle string) int {
	if len(needle) == 0 || len(s) < len(needle) {
		return -1
	}
	n := len(needle)
	for i := 0; i <= len(s)-n; i++ {
		if strings.EqualFold(s[i:i+n], needle) {
			return i
		}
	}
	return -1
}

// partialTagSuffixLen returns the longest suffix length of s (in [0, len(tag)-1])
// that matches a prefix of tag case-insensitively.
func partialTagSuffixLen(s, tag string) int {
	maxKeep := len(tag) - 1
	if maxKeep > len(s) {
		maxKeep = len(s)
	}
	for k := maxKeep; k >= 1; k-- {
		if strings.EqualFold(s[len(s)-k:], tag[:k]) {
			return k
		}
	}
	return 0
}

func (f *voiceThinkBlockFilter) Push(delta string) (string, int) {
	if delta == "" {
		return "", 0
	}
	f.pending += delta
	var out strings.Builder
	addedRunes := 0
	for len(f.pending) > 0 {
		if !f.inThink {
			idx := indexFoldASCII(f.pending, voiceThinkOpenTag)
			if idx >= 0 {
				if idx > 0 {
					seg := f.pending[:idx]
					if f.trimLeadingNL && !f.emittedVisible {
						seg = strings.TrimLeft(seg, "\r\n")
					}
					if seg != "" {
						f.emittedVisible = true
						f.trimLeadingNL = false
						out.WriteString(seg)
					}
				}
				f.pending = f.pending[idx+len(voiceThinkOpenTag):]
				f.inThink = true
				f.sawThinkBlock = true
				continue
			}
			keep := partialTagSuffixLen(f.pending, voiceThinkOpenTag)
			emitLen := len(f.pending) - keep
			if emitLen > 0 {
				seg := f.pending[:emitLen]
				if f.trimLeadingNL && !f.emittedVisible {
					seg = strings.TrimLeft(seg, "\r\n")
				}
				if seg != "" {
					f.emittedVisible = true
					f.trimLeadingNL = false
					out.WriteString(seg)
				}
				f.pending = f.pending[emitLen:]
			}
			break
		}

		// Inside <think>...</think>
		idx := indexFoldASCII(f.pending, voiceThinkCloseTag)
		if idx >= 0 {
			if idx > 0 {
				rc := utf8.RuneCountInString(f.pending[:idx])
				addedRunes += rc
				f.totalRunes += rc
			}
			f.pending = f.pending[idx+len(voiceThinkCloseTag):]
			f.inThink = false
			if !f.emittedVisible {
				f.trimLeadingNL = true
			}
			continue
		}
		keep := partialTagSuffixLen(f.pending, voiceThinkCloseTag)
		dropLen := len(f.pending) - keep
		if dropLen > 0 {
			rc := utf8.RuneCountInString(f.pending[:dropLen])
			addedRunes += rc
			f.totalRunes += rc
			f.pending = f.pending[dropLen:]
		}
		break
	}
	return out.String(), addedRunes
}

func (f *voiceThinkBlockFilter) Flush() (string, int) {
	if f.pending == "" {
		return "", 0
	}
	rem := f.pending
	f.pending = ""
	if f.inThink {
		rc := utf8.RuneCountInString(rem)
		f.totalRunes += rc
		return "", rc
	}
	if f.trimLeadingNL && !f.emittedVisible {
		rem = strings.TrimLeft(rem, "\r\n")
	}
	if rem != "" {
		f.emittedVisible = true
		f.trimLeadingNL = false
	}
	return rem, 0
}

func (f *voiceThinkBlockFilter) TotalThinkRunes() int {
	return f.totalRunes
}

func (f *voiceThinkBlockFilter) SawThinkBlock() bool {
	return f.sawThinkBlock
}

func stripThinkBlocksAndCount(raw string) (string, int, bool) {
	if raw == "" {
		return "", 0, false
	}
	var f voiceThinkBlockFilter
	vis1, _ := f.Push(raw)
	vis2, _ := f.Flush()
	return strings.TrimSpace(vis1 + vis2), f.TotalThinkRunes(), f.SawThinkBlock()
}
