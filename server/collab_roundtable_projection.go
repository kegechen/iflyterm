package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// RoundtableChatMeta attaches read-time view projection metadata to a personal chat item
// belonging to a roundtable dispatch prompt or seat reply so Web & Android collapse it by default.
type RoundtableChatMeta struct {
	RoundtableID       string `json:"roundtable_id"`
	Topic              string `json:"topic"`
	Round              int    `json:"round"`
	MaxRounds          int    `json:"max_rounds"`
	PhaseLabel         string `json:"phase_label"`
	SeatID             string `json:"seat_id"`
	Kind               string `json:"kind"` // "prompt" | "reply"
	Summary            string `json:"summary"`
	CollapsedByDefault bool   `json:"collapsed_by_default"`
}

const roundtableProjectionMaxBacktrack = 20

var (
	rtPromptHeaderRe    = regexp.MustCompile(`(?i)^\s*(?:\[\s*(RT-[0-9A-Z_-]{4,32}-R(\d+)-S(\d+)(?:-T\d+)?)\s*\]|\[\s*(RTFF-[A-Z0-9_-]+)\s*\])\s*(?:【(?:iFlyTerm\s*多模型圆桌|圆桌会议)[^】\n]*】)?`)
	rtPromptRoundInfoRe = regexp.MustCompile(`第\s*(\d+)\s*/\s*(\d+)\s*轮(?:\s*[·•\-]\s*([^】\n]+))?`)
	rtPromptTopicLineRe = regexp.MustCompile(`(?m)^【议题】\s*(.+?)\s*$`)
	rtAnyLeadingTagRe   = regexp.MustCompile(`(?i)^\s*\[\s*(?:DONE\s+)?(?:RT-[0-9A-Z_-]{4,32}-R\d+-S\d+(?:-T\d+)?|RTFF[A-Z0-9_-]*)\s*\][：:\s]*`)
	rtDoneOrFFLineRe    = regexp.MustCompile(`(?i)^\s*(?:\[\s*(?:DONE\s+)?(?:RT-[0-9A-Z_-]{4,32}-R\d+-S\d+(?:-T\d+)?|RTFF[A-Z0-9_-]*)\s*\]|(?:DONE\s+)?RT-[0-9A-Z_-]{4,32}-R\d+-S\d+(?:-T\d+)?|RTFF-[A-Z0-9_-]+)[：:\s]*`)
	rtReplyFooterLineRe = regexp.MustCompile(`(?i)^\s*回复首行请携带\s*\[?\s*DONE\s+(?:RT-[0-9A-Z_-]{4,32}-R\d+-S\d+(?:-T\d+)?|RTFF[A-Z0-9_-]*)\s*\]?\s*以便圆桌自动归集[。.]?\s*$`)
	rtAliasMapLineRe    = regexp.MustCompile(`^\s*\[iFlyTerm\s*别名映射\s*[:：][^\]]*\]\s*$`)
	rtPromptBannerRe    = regexp.MustCompile(`(?i)^\s*(?:\[\s*(?:RT-[0-9A-Z_-]{4,32}-R\d+-S\d+(?:-T\d+)?|RTFF[A-Z0-9_-]*)\s*\]\s*)?【(?:iFlyTerm\s*多模型圆桌|圆桌会议)[^】\n]*】\s*$`)
	rtInlineMachineRe   = regexp.MustCompile(`(?i)\[?\s*(?:DONE\s+)?(?:RT-[0-9A-Z_-]{4,32}-R\d+-S\d+(?:-T\d+)?|RTFF[-_]?[A-Z0-9]{2,}[A-Z0-9_-]*)\s*\]?`)
	rtReplyTagDetectRe  = regexp.MustCompile(`(?i)^\s*\[\s*DONE\s+(RT-[0-9A-Z_-]{4,32}-R\d+-S\d+(?:-T\d+)?|RTFF[A-Z0-9_-]*)\s*\]`)
	rtFFAnyLeadingRe    = regexp.MustCompile(`(?i)^\s*(?:\[\s*)?(?:DONE\s+)?(RTFF[A-Z0-9_-]+)(?:\s*\])?`)
	rtConstraintLineRe  = regexp.MustCompile(`^\s*【(?:只读评审约束|只读约束|参会席位)】`)
)

func roundtablePhaseLabelFor(phase string, round int) string {
	switch strings.TrimSpace(phase) {
	case roundtablePhaseInitialOpinions:
		return "独立观点"
	case roundtablePhaseCrossDebate:
		return "互评表态"
	case roundtablePhasePreparingVote:
		return "准备投票"
	case roundtablePhaseFormalVote:
		return "投票表决"
	case roundtablePhaseFollowup:
		return "追问续聊"
	case roundtablePhaseConverging:
		return "收敛结论"
	case roundtablePhaseCompleted:
		return "已结束"
	}
	switch {
	case round <= 1:
		return "独立观点"
	case round == 2:
		return "互评表态"
	case round == 3:
		return "投票表决"
	default:
		return "追问续聊"
	}
}

type parsedRoundtablePromptInfo struct {
	RoundtableID string
	Round        int
	MaxRounds    int
	PhaseLabel   string
	Topic        string
	SeatID       string
}

func detectRoundtableUserPrompt(content string) (parsedRoundtablePromptInfo, bool) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return parsedRoundtablePromptInfo{}, false
	}
	if stripped, ok := stripLeadingVoiceDirective(trimmed); ok {
		trimmed = strings.TrimSpace(stripped)
	}
	// Require explicit roundtable protocol framing (avoid matching normal technical discussions).
	hasBanner := strings.Contains(trimmed, "【iFlyTerm 多模型圆桌") || strings.Contains(trimmed, "【圆桌会议")
	m := rtPromptHeaderRe.FindStringSubmatch(trimmed)
	if len(m) == 0 {
		return parsedRoundtablePromptInfo{}, false
	}
	reqID := strings.TrimSpace(m[1])
	ffTag := strings.TrimSpace(m[4])
	if !hasBanner && ffTag == "" {
		// Also accept a prompt starting with [RT-<hex>-R<n>-S<k>] followed by 【议题】 or 以便圆桌自动归集.
		if !strings.Contains(trimmed, "【议题】") && !strings.Contains(trimmed, "以便圆桌自动归集") {
			return parsedRoundtablePromptInfo{}, false
		}
	}

	var info parsedRoundtablePromptInfo
	if reqID != "" {
		if rtID, r, sID, ok := parseRoundtableReqID(reqID); ok {
			info.RoundtableID = rtID
			info.Round = r
			info.SeatID = sID
		}
	}
	if info.RoundtableID == "" && ffTag != "" {
		info.RoundtableID = strings.ToLower(ffTag)
	}
	if rm := rtPromptRoundInfoRe.FindStringSubmatch(trimmed); len(rm) >= 3 {
		if r, err := strconv.Atoi(rm[1]); err == nil && r > 0 {
			info.Round = r
		}
		if mr, err := strconv.Atoi(rm[2]); err == nil && mr > 0 {
			info.MaxRounds = mr
		}
		if len(rm) >= 4 && strings.TrimSpace(rm[3]) != "" {
			info.PhaseLabel = strings.TrimSpace(rm[3])
		}
	}
	if info.Round <= 0 {
		info.Round = 1
	}
	if info.MaxRounds <= 0 {
		info.MaxRounds = roundtableDefaultMaxRounds
	}
	if info.PhaseLabel == "" {
		info.PhaseLabel = roundtablePhaseLabelFor("", info.Round)
	}
	if tm := rtPromptTopicLineRe.FindStringSubmatch(trimmed); len(tm) == 2 {
		info.Topic = strings.TrimSpace(tm[1])
	}
	return info, true
}

func detectRoundtableAssistantReply(content string) (parsedRoundtablePromptInfo, bool) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return parsedRoundtablePromptInfo{}, false
	}
	if m := rtReplyTagDetectRe.FindStringSubmatch(trimmed); len(m) == 2 {
		tag := strings.TrimSpace(m[1])
		if rtID, r, sID, ok := parseRoundtableReqID(tag); ok {
			return parsedRoundtablePromptInfo{
				RoundtableID: rtID,
				Round:        r,
				SeatID:       sID,
				PhaseLabel:   roundtablePhaseLabelFor("", r),
			}, true
		}
		return parsedRoundtablePromptInfo{
			RoundtableID: strings.ToLower(tag),
			Round:        1,
			PhaseLabel:   roundtablePhaseLabelFor("", 1),
		}, true
	}
	if m := rtFFAnyLeadingRe.FindStringSubmatch(trimmed); len(m) == 2 {
		return parsedRoundtablePromptInfo{
			RoundtableID: strings.ToLower(strings.TrimSpace(m[1])),
			Round:        1,
			PhaseLabel:   roundtablePhaseLabelFor("", 1),
		}, true
	}
	return parsedRoundtablePromptInfo{}, false
}

// stripRoundtableProtocolNoise removes roundtable machine protocol headers, tags, alias mapping hints,
// and collection footers from ALREADY-IDENTIFIED roundtable text while strictly preserving Markdown
// fenced code blocks so technical examples inside code blocks are never altered.
func stripRoundtableProtocolNoise(raw string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(raw), "\r\n", "\n")
	if norm == "" {
		return ""
	}
	lines := strings.Split(norm, "\n")
	out := make([]string, 0, len(lines))
	inCodeFence := false
	prevBlank := false

	for idx, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inCodeFence = !inCodeFence
			out = append(out, rawLine)
			prevBlank = false
			continue
		}
		if inCodeFence {
			out = append(out, rawLine)
			prevBlank = false
			continue
		}
		if rtReplyFooterLineRe.MatchString(rawLine) || rtAliasMapLineRe.MatchString(rawLine) {
			continue
		}
		if rtPromptBannerRe.MatchString(rawLine) {
			continue
		}
		line := rawLine
		// Strip leading [DONE RT-...] / [RT-...] / RTFF-... prefix on lines (especially line 0).
		if idx == 0 || rtAnyLeadingTagRe.MatchString(line) {
			line = rtDoneOrFFLineRe.ReplaceAllString(line, "")
		}
		// Strip any remaining inline machine tracking tokens on non-code lines of roundtable messages.
		if strings.Contains(strings.ToUpper(line), "RT-") || strings.Contains(strings.ToUpper(line), "RTFF") {
			line = rtInlineMachineRe.ReplaceAllString(line, "")
		}
		lineTrim := strings.TrimSpace(line)
		if lineTrim == "" {
			if len(out) == 0 || prevBlank {
				continue
			}
			out = append(out, "")
			prevBlank = true
			continue
		}
		out = append(out, strings.TrimRight(line, " \t"))
		prevBlank = false
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func buildRoundtableMetaSummary(cleanText string, kind string, topic string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(cleanText), "\r\n", "\n")
	if norm == "" {
		if topic != "" {
			return truncateRunes(topic, 120)
		}
		return ""
	}
	lines := strings.Split(norm, "\n")
	var picked []string
	for _, rawLine := range lines {
		l := strings.TrimSpace(rawLine)
		if l == "" {
			continue
		}
		if kind == "prompt" {
			if rtConstraintLineRe.MatchString(l) || strings.HasPrefix(l, "【议题】") {
				continue
			}
		}
		picked = append(picked, l)
		if len([]rune(strings.Join(picked, " "))) >= 120 {
			break
		}
	}
	if len(picked) == 0 {
		if topic != "" {
			return truncateRunes(topic, 120)
		}
		return truncateRunes(strings.ReplaceAll(norm, "\n", " "), 120)
	}
	return truncateRunes(strings.Join(picked, " "), 120)
}

func enrichRoundtablePromptInfo(info *parsedRoundtablePromptInfo, rtMgr *roundtableManager) {
	if info == nil || rtMgr == nil || strings.TrimSpace(info.RoundtableID) == "" {
		return
	}
	rtMgr.mu.Lock()
	rt := rtMgr.items[info.RoundtableID]
	if rt != nil {
		if info.Topic == "" {
			info.Topic = rt.Topic
		}
		if rt.MaxRounds > 0 {
			info.MaxRounds = rt.MaxRounds
		}
		if info.Round == rt.CurrentRound && rt.RoundPhase != "" {
			info.PhaseLabel = roundtablePhaseLabelFor(rt.RoundPhase, info.Round)
		} else if info.PhaseLabel == "" {
			info.PhaseLabel = roundtablePhaseLabelFor("", info.Round)
		}
	}
	rtMgr.mu.Unlock()
}

// findPrecedingRoundtableUserPrompt walks backwards up to roundtableProjectionMaxBacktrack items
// in allItems starting at idx-1, skipping tool/system items, to pair an assistant reply with its
// preceding roundtable user prompt even across pagination/tail window boundaries.
func findPrecedingRoundtableUserPrompt(allItems []AgyChatItem, idx int) (parsedRoundtablePromptInfo, bool) {
	if idx <= 0 || idx > len(allItems) {
		return parsedRoundtablePromptInfo{}, false
	}
	steps := 0
	for j := idx - 1; j >= 0 && steps < roundtableProjectionMaxBacktrack; j-- {
		steps++
		it := allItems[j]
		switch it.Role {
		case "tool", "system":
			continue
		case "user":
			return detectRoundtableUserPrompt(it.Content)
		case "assistant":
			// An earlier assistant chunk in the same turn may precede this assistant message;
			// if it already has an explicit roundtable reply tag, reuse it, else keep scanning back to user.
			if info, ok := detectRoundtableAssistantReply(it.Content); ok {
				return info, true
			}
			continue
		default:
			continue
		}
	}
	return parsedRoundtablePromptInfo{}, false
}

// locateWindowStartIdx finds the starting index of windowItems inside allItems using Seq/ID matching.
func locateWindowStartIdx(allItems []AgyChatItem, windowItems []AgyChatItem) int {
	if len(windowItems) == 0 || len(allItems) == 0 {
		return -1
	}
	first := windowItems[0]
	// Fast path: suffix match (most common for snapshot / tail).
	if len(allItems) >= len(windowItems) {
		cand := len(allItems) - len(windowItems)
		if allItems[cand].Seq == first.Seq && allItems[cand].ID == first.ID {
			return cand
		}
	}
	for i := len(allItems) - 1; i >= 0; i-- {
		if allItems[i].Seq == first.Seq && allItems[i].ID == first.ID {
			return i
		}
	}
	return -1
}

// projectRoundtableChatItems returns a Copy-on-Slice view of windowItems where identified
// roundtable user prompts and assistant replies have RoundtableMeta attached and protocol noise
// stripped. NEVER mutates allItems (transcriptCache) or any nested Tools/Questions/Attachments slices.
// Non-roundtable messages are returned 100% verbatim.
func projectRoundtableChatItems(allItems []AgyChatItem, windowItems []AgyChatItem, rtMgr *roundtableManager) []AgyChatItem {
	if len(windowItems) == 0 {
		return windowItems
	}
	baseAll := allItems
	startIdx := locateWindowStartIdx(allItems, windowItems)
	if startIdx < 0 {
		baseAll = windowItems
		startIdx = 0
	}

	out := make([]AgyChatItem, len(windowItems))
	copy(out, windowItems)

	for i := range out {
		it := &out[i]
		allIdx := startIdx + i
		switch it.Role {
		case "user":
			info, ok := detectRoundtableUserPrompt(it.Content)
			if !ok {
				continue
			}
			enrichRoundtablePromptInfo(&info, rtMgr)
			clean := stripRoundtableProtocolNoise(it.Content)
			if clean == "" && info.Topic != "" {
				clean = fmt.Sprintf("【议题】%s", info.Topic)
			}
			it.Content = clean
			it.RoundtableMeta = &RoundtableChatMeta{
				RoundtableID:       info.RoundtableID,
				Topic:              info.Topic,
				Round:              info.Round,
				MaxRounds:          info.MaxRounds,
				PhaseLabel:         info.PhaseLabel,
				SeatID:             info.SeatID,
				Kind:               "prompt",
				Summary:            buildRoundtableMetaSummary(clean, "prompt", info.Topic),
				CollapsedByDefault: true,
			}
		case "assistant":
			info, ok := detectRoundtableAssistantReply(it.Content)
			if ok {
				// Also try pairing with preceding user prompt to fill topic/maxRounds if missing.
				if info.Topic == "" {
					if uInfo, uok := findPrecedingRoundtableUserPrompt(baseAll, allIdx); uok {
						if uInfo.RoundtableID == "" || info.RoundtableID == "" || uInfo.RoundtableID == info.RoundtableID {
							if info.Topic == "" {
								info.Topic = uInfo.Topic
							}
							if info.MaxRounds == 0 {
								info.MaxRounds = uInfo.MaxRounds
							}
							if info.PhaseLabel == "" {
								info.PhaseLabel = uInfo.PhaseLabel
							}
						}
					}
				}
			} else {
				info, ok = findPrecedingRoundtableUserPrompt(baseAll, allIdx)
				if !ok {
					continue
				}
			}
			enrichRoundtablePromptInfo(&info, rtMgr)
			if info.MaxRounds <= 0 {
				info.MaxRounds = roundtableDefaultMaxRounds
			}
			if info.PhaseLabel == "" {
				info.PhaseLabel = roundtablePhaseLabelFor("", info.Round)
			}
			clean := stripRoundtableProtocolNoise(it.Content)
			it.Content = clean
			it.RoundtableMeta = &RoundtableChatMeta{
				RoundtableID:       info.RoundtableID,
				Topic:              info.Topic,
				Round:              info.Round,
				MaxRounds:          info.MaxRounds,
				PhaseLabel:         info.PhaseLabel,
				SeatID:             info.SeatID,
				Kind:               "reply",
				Summary:            buildRoundtableMetaSummary(clean, "reply", info.Topic),
				CollapsedByDefault: true,
			}
		}
	}
	return out
}

// isRoundtableTranscriptItem reports whether items[idx] is a roundtable prompt or reply
// (with up to 20-item left backtrack for assistant replies without explicit [DONE RT-...]).
func isRoundtableTranscriptItem(items []AgyChatItem, idx int) (parsedRoundtablePromptInfo, string, bool) {
	if idx < 0 || idx >= len(items) {
		return parsedRoundtablePromptInfo{}, "", false
	}
	it := items[idx]
	switch it.Role {
	case "user":
		if info, ok := detectRoundtableUserPrompt(it.Content); ok {
			return info, "prompt", true
		}
	case "assistant":
		if info, ok := detectRoundtableAssistantReply(it.Content); ok {
			if info.Topic == "" {
				if uInfo, uok := findPrecedingRoundtableUserPrompt(items, idx); uok {
					info.Topic = uInfo.Topic
				}
			}
			return info, "reply", true
		}
		if info, ok := findPrecedingRoundtableUserPrompt(items, idx); ok {
			return info, "reply", true
		}
	}
	return parsedRoundtablePromptInfo{}, "", false
}

// formatRoundtableHumanLabel builds a human-readable label with zero RT-/RTFF machine tokens.
func formatRoundtableHumanLabel(topic string, round int) string {
	t := strings.TrimSpace(topic)
	if t != "" && round > 0 {
		return fmt.Sprintf("圆桌会议 · %s · 第 %d 轮", t, round)
	}
	if t != "" {
		return fmt.Sprintf("圆桌会议 · %s", t)
	}
	if round > 0 {
		return fmt.Sprintf("圆桌会议 · 第 %d 轮", round)
	}
	return "圆桌会议"
}

// deriveRoundtableTitleForItem returns a clean title if items[idx] is a roundtable prompt.
func deriveRoundtableTitleForItem(items []AgyChatItem, idx int) (string, bool) {
	info, kind, ok := isRoundtableTranscriptItem(items, idx)
	if !ok || kind != "prompt" {
		return "", false
	}
	if info.Topic != "" {
		return truncateRunes("圆桌会议 · "+info.Topic, 44), true
	}
	return "圆桌会议", true
}

// deriveRoundtablePreviewForItem returns a clean preview without RT-/RTFF tokens if items[idx]
// is a roundtable prompt or reply. Non-roundtable items return ok=false.
func deriveRoundtablePreviewForItem(items []AgyChatItem, idx int) (string, bool) {
	info, kind, ok := isRoundtableTranscriptItem(items, idx)
	if !ok {
		return "", false
	}
	if kind == "prompt" {
		label := formatRoundtableHumanLabel(info.Topic, info.Round)
		return truncateRunes(label, 72), true
	}
	clean := stripRoundtableProtocolNoise(items[idx].Content)
	cleanOneLine := strings.TrimSpace(strings.ReplaceAll(clean, "\n", " "))
	if cleanOneLine != "" {
		if info.Topic != "" {
			return truncateRunes(fmt.Sprintf("圆桌会议 · %s：%s", truncateRunes(info.Topic, 20), cleanOneLine), 72), true
		}
		return truncateRunes("圆桌会议 · "+cleanOneLine, 72), true
	}
	return truncateRunes(formatRoundtableHumanLabel(info.Topic, info.Round), 72), true
}

// cleanRoundtableSearchText strips roundtable protocol noise ONLY when items[idx] is an
// identified roundtable prompt or reply, leaving ordinary technical discussions untouched.
func cleanRoundtableSearchText(items []AgyChatItem, idx int, rawText string) string {
	if _, _, ok := isRoundtableTranscriptItem(items, idx); !ok {
		return rawText
	}
	clean := stripRoundtableProtocolNoise(rawText)
	if clean == "" {
		return "圆桌会议"
	}
	return clean
}
