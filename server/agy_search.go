package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	agySearchMaxQueryRunes    = 200
	agySearchMaxTokens        = 5
	agySearchDefaultLimit     = 30
	agySearchMaxLimit         = 50
	agySearchMaxScanSessions  = 200
	agySearchMaxFileBytes     = 32 * 1024 * 1024 // 32 MiB safety cap per transcript
	agySearchTimeout          = 2500 * time.Millisecond
	agySearchChunkBytes       = 64 * 1024
	agySearchMinOverlapBytes  = 256
	agyChatMaxIncludeSeqItems = 300
)

// Limit concurrent full-text disk scans so rapid typing across multiple clients cannot thrash disk I/O.
var agySearchSem = make(chan struct{}, 2)

// AgySearchHit describes a single conversation matched by /api/agy/search.
type AgySearchHit struct {
	ConversationID string `json:"conversation_id"`
	BoundPID       uint32 `json:"bound_pid,omitempty"`
	Provider       string `json:"provider,omitempty"`
	Title          string `json:"title"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	LastActiveAt   int64  `json:"last_active_at,omitempty"`
	MatchCount     int    `json:"match_count"`
	BestSeq        int    `json:"best_seq"`
	BestRole       string `json:"best_role,omitempty"`   // "user" | "assistant" | "tool" | "thinking"
	MatchField     string `json:"match_field,omitempty"` // "content" | "tool" | "thinking" | "title"
	Snippet        string `json:"snippet,omitempty"`
}

type agySearchResponse struct {
	Query     string         `json:"query"`
	Truncated bool           `json:"truncated"`
	Scanned   int            `json:"scanned"`
	Hits      []AgySearchHit `json:"hits"`
}

// sliceChatItemsWithIncludeSeq returns a contiguous suffix ending at the newest item.
// When includeSeq > 0 (and beforeSeq == 0), it expands the suffix window backwards to include
// includeSeq plus up to 8 earlier context items, never shrinking below limit and capped at
// agyChatMaxIncludeSeqItems so large histories fall back cleanly to before_seq pagination.
func sliceChatItemsWithIncludeSeq(all []AgyChatItem, beforeSeq, includeSeq, limit int) ([]AgyChatItem, bool) {
	if limit <= 0 {
		limit = 25
	}
	if beforeSeq > 0 || includeSeq <= 0 {
		return sliceChatItems(all, beforeSeq, limit)
	}
	idx := -1
	for i := range all {
		if all[i].Seq >= includeSeq {
			idx = i
			break
		}
	}
	if idx < 0 {
		return sliceChatItems(all, 0, limit)
	}
	start := idx - 8
	if start < 0 {
		start = 0
	}
	if len(all)-start < limit {
		start = len(all) - limit
		if start < 0 {
			start = 0
		}
	}
	if len(all)-start > agyChatMaxIncludeSeqItems {
		return sliceChatItems(all, 0, limit)
	}
	out := make([]AgyChatItem, len(all)-start)
	copy(out, all[start:])
	return out, start > 0
}

// sliceChatItemsAroundSeq returns a centered history window around aroundSeq (roughly
// [idx-15, idx+25) for limit=40) so jumping to messages older than agyChatMaxIncludeSeqItems (300)
// completes in a single O(limit) request without pulling hundreds of intermediate items.
// Returns (items, windowMode, anchorSeq, hasMoreOlder, hasMoreNewer).
func sliceChatItemsAroundSeq(all []AgyChatItem, aroundSeq, limit int) ([]AgyChatItem, string, int, bool, bool) {
	if limit <= 0 {
		limit = 40
	}
	if limit > 200 {
		limit = 200
	}
	if len(all) == 0 || aroundSeq <= 0 {
		items, hasMore := sliceChatItems(all, 0, limit)
		return items, "tail", 0, hasMore, false
	}
	idx := -1
	for i := range all {
		if all[i].Seq >= aroundSeq {
			idx = i
			break
		}
	}
	if idx < 0 {
		items, hasMore := sliceChatItems(all, 0, limit)
		return items, "tail", 0, hasMore, false
	}

	beforeCount := (limit * 3) / 8 // 15 when limit == 40
	if beforeCount < 1 && limit > 1 {
		beforeCount = 1
	}
	start := idx - beforeCount
	if start < 0 {
		start = 0
	}
	end := start + limit
	if end > len(all) {
		end = len(all)
		start = end - limit
		if start < 0 {
			start = 0
		}
	}
	out := make([]AgyChatItem, end-start)
	copy(out, all[start:end])

	hasMoreOlder := start > 0
	hasMoreNewer := end < len(all)
	windowMode := "around_seq"
	if !hasMoreNewer {
		windowMode = "tail"
	}
	return out, windowMode, all[idx].Seq, hasMoreOlder, hasMoreNewer
}

func parseSearchTokens(raw string) ([]string, bool) {
	q := strings.TrimSpace(raw)
	if q == "" {
		return nil, false
	}
	if utf8.RuneCountInString(q) > agySearchMaxQueryRunes {
		runes := []rune(q)
		q = strings.TrimSpace(string(runes[:agySearchMaxQueryRunes]))
	}
	fields := strings.Fields(q)
	if len(fields) == 0 {
		return nil, false
	}
	// Require either >= 2 runes total or at least one non-ASCII rune (e.g. single CJK character).
	if utf8.RuneCountInString(q) < 2 {
		hasNonASCII := false
		for _, r := range q {
			if r >= 0x80 {
				hasNonASCII = true
				break
			}
		}
		if !hasNonASCII {
			return nil, false
		}
	}
	seen := make(map[string]struct{}, len(fields))
	tokens := make([]string, 0, minInt(len(fields), agySearchMaxTokens))
	for _, f := range fields {
		low := strings.ToLower(f)
		if _, dup := seen[low]; dup {
			continue
		}
		seen[low] = struct{}{}
		tokens = append(tokens, low)
		if len(tokens) >= agySearchMaxTokens {
			break
		}
	}
	return tokens, len(tokens) > 0
}

func foldASCIIBytesLower(buf []byte) {
	for i, b := range buf {
		if b >= 'A' && b <= 'Z' {
			buf[i] = b + ('a' - 'A')
		}
	}
}

func jsonEscapeForPreFilter(s string, escapeHTML, escapeNonASCII bool) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '<':
			if escapeHTML {
				b.WriteString(`\u003c`)
			} else {
				b.WriteRune(r)
			}
		case '>':
			if escapeHTML {
				b.WriteString(`\u003e`)
			} else {
				b.WriteRune(r)
			}
		case '&':
			if escapeHTML {
				b.WriteString(`\u0026`)
			} else {
				b.WriteRune(r)
			}
		default:
			if escapeNonASCII && r >= 0x80 && r <= 0xFFFF {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// buildTokenByteVariants builds lowercase ASCII-folded byte patterns for a search token,
// covering raw UTF-8, JSON backslash/HTML escapes, and \uXXXX non-ASCII escapes so raw
// byte pre-filtering never misses a valid match.
func buildTokenByteVariants(tokens []string) ([][][]byte, int) {
	result := make([][][]byte, len(tokens))
	maxLen := 0
	for i, tok := range tokens {
		seen := make(map[string]struct{}, 4)
		add := func(cand string) {
			if cand == "" {
				return
			}
			b := []byte(cand)
			foldASCIIBytesLower(b)
			key := string(b)
			if _, ok := seen[key]; ok {
				return
			}
			seen[key] = struct{}{}
			result[i] = append(result[i], b)
			if len(b) > maxLen {
				maxLen = len(b)
			}
		}
		add(tok)
		if strings.ContainsAny(tok, `\"<>&`+"\t\n\r") {
			add(jsonEscapeForPreFilter(tok, false, false))
			add(jsonEscapeForPreFilter(tok, true, false))
		}
		hasNonASCII := false
		for _, r := range tok {
			if r >= 0x80 {
				hasNonASCII = true
				break
			}
		}
		if hasNonASCII {
			add(jsonEscapeForPreFilter(tok, false, true))
			add(jsonEscapeForPreFilter(tok, true, true))
		}
	}
	return result, maxLen
}

// fileMayContainAllTokens streams a file in 64KB chunks with overlap >= max(256, maxVariantBytes-1)
// and ASCII lowercase folding, returning true iff every token has at least one matching variant.
func fileMayContainAllTokens(ctx context.Context, path string, tokenVariants [][][]byte, maxVariantBytes int, maxBytes int64) bool {
	if len(tokenVariants) == 0 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	overlap := agySearchMinOverlapBytes
	if maxVariantBytes > 1 && maxVariantBytes-1 > overlap {
		overlap = maxVariantBytes - 1
	}
	buf := make([]byte, overlap+agySearchChunkBytes)
	matched := make([]bool, len(tokenVariants))
	remaining := len(tokenVariants)
	carry := 0
	var totalRead int64

	for {
		if ctx.Err() != nil {
			return false
		}
		n, rerr := f.Read(buf[carry : carry+agySearchChunkBytes])
		if n > 0 {
			foldASCIIBytesLower(buf[carry : carry+n])
			window := buf[:carry+n]
			for ti, variants := range tokenVariants {
				if matched[ti] {
					continue
				}
				for _, v := range variants {
					if bytes.Contains(window, v) {
						matched[ti] = true
						remaining--
						break
					}
				}
			}
			if remaining == 0 {
				return true
			}
			totalRead += int64(n)
			if maxBytes > 0 && totalRead >= maxBytes {
				return false
			}
			if len(window) > overlap {
				copy(buf[:overlap], window[len(window)-overlap:])
				carry = overlap
			} else {
				carry = len(window)
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return false
			}
			return false
		}
	}
}

func containsAllTokensLower(lowerText string, tokens []string) bool {
	if lowerText == "" || len(tokens) == 0 {
		return false
	}
	for _, tok := range tokens {
		if !strings.Contains(lowerText, tok) {
			return false
		}
	}
	return true
}

func buildToolSearchText(t AgyChatTool) string {
	var parts []string
	if t.Name != "" {
		parts = append(parts, t.Name)
	}
	if t.Summary != "" {
		parts = append(parts, t.Summary)
	}
	if t.ArgsPreview != "" {
		parts = append(parts, t.ArgsPreview)
	}
	if t.OutputPreview != "" {
		parts = append(parts, t.OutputPreview)
	}
	return strings.Join(parts, " ")
}

type itemSearchMatch struct {
	tier    int // 3=content, 2=tool, 1=thinking
	index   int
	seq     int
	role    string
	field   string
	rawText string
	count   int
}

func stripBase64ForSearch(raw string) string {
	if raw == "" {
		return ""
	}
	s := searchBase64DataURIRe.ReplaceAllString(raw, " ")
	s = searchLongBase64Re.ReplaceAllString(s, " ")
	return s
}

// matchTranscriptItems scans parsed items for single-item multi-token AND matches,
// prioritizing user/assistant content > tool details > thinking, and picking the newest
// matching item in the highest priority tier as best_seq.
func matchTranscriptItems(items []AgyChatItem, tokens []string) (itemSearchMatch, bool) {
	var best itemSearchMatch
	matchedCount := 0

	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		tier := 0
		field := ""
		role := it.Role
		rawText := ""

		if (it.Role == "user" || it.Role == "assistant") && it.Content != "" {
			cleaned := cleanRoundtableSearchText(items, i, it.Content)
			if containsAllTokensLower(strings.ToLower(stripBase64ForSearch(cleaned)), tokens) {
				tier = 3
				field = "content"
				rawText = cleaned
			}
		}
		if tier == 0 && len(it.Tools) > 0 {
			for _, tool := range it.Tools {
				combined := buildToolSearchText(tool)
				if combined != "" && containsAllTokensLower(strings.ToLower(stripBase64ForSearch(combined)), tokens) {
					tier = 2
					field = "tool"
					role = "tool"
					rawText = combined
					break
				}
			}
		}
		if tier == 0 && it.Thinking != "" {
			cleanedThinking := cleanRoundtableSearchText(items, i, it.Thinking)
			if containsAllTokensLower(strings.ToLower(stripBase64ForSearch(cleanedThinking)), tokens) {
				tier = 1
				field = "thinking"
				role = "thinking"
				rawText = cleanedThinking
			}
		}
		if tier == 0 {
			continue
		}
		matchedCount++
		if tier > best.tier {
			best = itemSearchMatch{
				tier:    tier,
				index:   i,
				seq:     it.Seq,
				role:    role,
				field:   field,
				rawText: rawText,
			}
		}
	}
	if matchedCount == 0 {
		return itemSearchMatch{}, false
	}
	best.count = matchedCount
	return best, true
}

var (
	searchBase64DataURIRe = regexp.MustCompile(`(?i)data:image/[a-z0-9.+-]+;base64,[A-Za-z0-9+/=_\s-]{24,}`)
	searchLongBase64Re    = regexp.MustCompile(`[A-Za-z0-9+/=_-]{120,}`)
	searchPrivateKeyRe    = regexp.MustCompile(`(?is)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)
	searchAuthSchemeRe    = regexp.MustCompile(`(?i)\b(Bearer|Basic)([ \t]+)[A-Za-z0-9._+/=-]+`)
	searchGenericAuthRe   = regexp.MustCompile(`(?i)("|')?(Authorization)("|')?(\s*[:=]\s*)(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\r\n"|{}]+)`)
	searchTokenHeaderRe   = regexp.MustCompile(`(?i)("|')?(X-Hook-Token|X-TailTerm-Local-Token)("|')?(\s*[:=]\s*)(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s;,"'}\]]+)`)
	searchCookieHeaderRe  = regexp.MustCompile(`(?i)("|')?(Cookie|Set-Cookie)("|')?(\s*[:=]\s*)(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\r\n"|{}]+)`)
	searchPrefixTokenRe   = regexp.MustCompile(`\b(?:ift1\.[A-Za-z0-9._-]{8,}|AIza[0-9A-Za-z_-]{20,}|sk-[A-Za-z0-9_-]{12,}|ghp_[A-Za-z0-9]{12,}|github_pat_[A-Za-z0-9_]{12,}|gho_[A-Za-z0-9]{12,})`)
	searchKVSecretRe      = regexp.MustCompile(`(?i)("|')?((?:[A-Za-z0-9_]*_)?(?:password|passphrase|passwd|secret|token|api_key|apikey|access_token|refresh_token|id_token|client_secret|auth_token|private_key)|clientSecret|accessToken|refreshToken|idToken|deviceCode|authCode|codeVerifier)("|')?(\s*[=:]\s*)(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s&",;}\]]+)`)
	searchQuerySecretRe   = regexp.MustCompile(`(?i)([?&#](?:code|state|token|access_token|refresh_token|id_token|secret|key|auth|password)=)[^&#\s"']+`)
)

func redactSearchSnippet(raw string) string {
	if raw == "" {
		return ""
	}
	s := searchPrivateKeyRe.ReplaceAllString(raw, "[PRIVATE KEY REDACTED]")
	s = searchBase64DataURIRe.ReplaceAllString(s, "[图片]")
	s = searchGenericAuthRe.ReplaceAllString(s, "${1}${2}${3}${4}***")
	s = searchAuthSchemeRe.ReplaceAllString(s, "${1}${2}***")
	s = searchTokenHeaderRe.ReplaceAllString(s, "${1}${2}${3}${4}***")
	s = searchCookieHeaderRe.ReplaceAllString(s, "${1}${2}${3}${4}***")
	s = searchPrefixTokenRe.ReplaceAllString(s, "***")
	s = searchKVSecretRe.ReplaceAllString(s, "${1}${2}${3}${4}***")
	s = searchQuerySecretRe.ReplaceAllString(s, "${1}***")
	s = searchLongBase64Re.ReplaceAllString(s, "[已省略长编码]")
	return s
}

func collapseSnippetWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !inSpace && b.Len() > 0 {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func buildRedactedSnippet(raw string, tokens []string) string {
	cleaned := collapseSnippetWhitespace(redactSearchSnippet(raw))
	if cleaned == "" {
		return ""
	}
	runes := []rune(cleaned)
	const maxRunes = 140
	if len(runes) <= maxRunes {
		return cleaned
	}
	lowerStr := strings.ToLower(cleaned)
	bestByteIdx := -1
	for _, tok := range tokens {
		if idx := strings.Index(lowerStr, tok); idx >= 0 {
			if bestByteIdx < 0 || idx < bestByteIdx {
				bestByteIdx = idx
			}
		}
	}
	anchorRune := 0
	if bestByteIdx > 0 {
		anchorRune = utf8.RuneCountInString(lowerStr[:bestByteIdx])
	}
	start := anchorRune - 36
	if start < 0 {
		start = 0
	}
	end := start + maxRunes
	if end > len(runes) {
		end = len(runes)
		start = end - maxRunes
		if start < 0 {
			start = 0
		}
	}
	var out strings.Builder
	if start > 0 {
		out.WriteString("...")
	}
	out.WriteString(string(runes[start:end]))
	if end < len(runes) {
		out.WriteString("...")
	}
	return out.String()
}

// getCachedTranscriptReadOnly checks m.transcriptCache without modifying or evicting any LRU entries.
func (m *agyManager) getCachedTranscriptReadOnly(convID, prov, tp string, fi os.FileInfo) (cachedTranscript, bool) {
	if fi == nil || tp == "" {
		return cachedTranscript{}, false
	}
	size := fi.Size()
	modNano := fi.ModTime().UnixNano()
	var fullSize, fullModNano int64
	if isAgyFamilyProvider(prov) {
		_, rawID := splitConvID(convID)
		if ffi, ferr := os.Stat(agyFullTranscriptPathForProvider(prov, rawID)); ferr == nil {
			fullSize = ffi.Size()
			fullModNano = ffi.ModTime().UnixNano()
		}
	}
	m.mu.RLock()
	c, ok := m.transcriptCache[convID]
	m.mu.RUnlock()
	if !ok || c.size != size || c.modNano != modNano || c.fullSize != fullSize || c.fullModNano != fullModNano {
		return cachedTranscript{}, false
	}
	return c, true
}

func discoverSearchCandidates(liveTabs []AgyTabSummary, maxTotal int) []discoveredSession {
	if maxTotal <= 0 {
		maxTotal = agySearchMaxScanSessions
	}
	var all []discoveredSession
	all = append(all, discoverProviderSessions(providerAgy, 80)...)
	all = append(all, discoverProviderSessions(providerAgyDesktop, 80)...)
	all = append(all, discoverProviderSessions(providerClaude, 60)...)
	all = append(all, discoverProviderSessions(providerCodex, 30)...)
	all = append(all, discoverProviderSessions(providerPi, 30)...)

	seen := make(map[string]struct{}, len(all)+len(liveTabs))
	seenAgyRaw := make(map[string]struct{}, len(all)+len(liveTabs))
	ordered := make([]discoveredSession, 0, len(all)+len(liveTabs))

	// Always include live bound tabs first so active conversations are never crowded out.
	for _, tab := range liveTabs {
		cid := strings.TrimSpace(tab.ConversationID)
		if cid == "" {
			continue
		}
		if _, dup := seen[cid]; dup {
			continue
		}
		prov, path := resolveSessionPath(cid)
		if path == "" {
			continue
		}
		fi, err := os.Stat(path)
		if err != nil {
			continue
		}
		seen[cid] = struct{}{}
		if isAgyFamilyProvider(prov) {
			if _, rawID := splitConvID(cid); rawID != "" {
				seenAgyRaw[rawID] = struct{}{}
			}
		}
		ordered = append(ordered, discoveredSession{
			ConvID:   cid,
			Provider: prov,
			Path:     path,
			Cwd:      tab.Cwd,
			Info:     fi,
		})
	}

	all = dedupeAgyFamilySessions(all)
	sort.Slice(all, func(i, j int) bool {
		return all[i].Info.ModTime().After(all[j].Info.ModTime())
	})
	for _, d := range all {
		if _, dup := seen[d.ConvID]; dup {
			continue
		}
		if isAgyFamilyProvider(d.Provider) {
			if _, rawID := splitConvID(d.ConvID); rawID != "" {
				if _, dupRaw := seenAgyRaw[rawID]; dupRaw {
					continue
				}
				seenAgyRaw[rawID] = struct{}{}
			}
		}
		seen[d.ConvID] = struct{}{}
		ordered = append(ordered, d)
		if len(ordered) >= maxTotal {
			break
		}
	}
	return ordered
}

func (m *agyManager) searchConversations(ctx context.Context, rawQuery string, limit int, getCachedTitle func(uint32) string) agySearchResponse {
	resp := agySearchResponse{
		Query: strings.TrimSpace(rawQuery),
		Hits:  []AgySearchHit{},
	}
	tokens, ok := parseSearchTokens(rawQuery)
	if !ok {
		return resp
	}
	if limit <= 0 {
		limit = agySearchDefaultLimit
	}
	if limit > agySearchMaxLimit {
		limit = agySearchMaxLimit
	}

	searchCtx, cancel := context.WithTimeout(ctx, agySearchTimeout)
	defer cancel()

	// Bounded concurrency guard against rapid typing / multi-client disk-scan avalanche.
	select {
	case agySearchSem <- struct{}{}:
		defer func() { <-agySearchSem }()
	case <-searchCtx.Done():
		resp.Truncated = true
		return resp
	}

	liveTabs := m.listLiveTabsLightweight(getCachedTitle)
	boundPIDByConv := make(map[string]uint32, len(liveTabs))
	for _, t := range liveTabs {
		if t.ConversationID != "" && t.WTPID != 0 {
			boundPIDByConv[t.ConversationID] = t.WTPID
		}
	}
	candidates := discoverSearchCandidates(liveTabs, agySearchMaxScanSessions)
	tokenVariants, maxVarBytes := buildTokenByteVariants(tokens)

	type scoredHit struct {
		hit  AgySearchHit
		tier int
	}
	scored := make([]scoredHit, 0, minInt(len(candidates), limit))

	for _, cand := range candidates {
		if searchCtx.Err() != nil {
			resp.Truncated = true
			break
		}
		resp.Scanned++

		customTitle := m.getCustomTitle(cand.ConvID)
		modTime := cand.Info.ModTime()
		updatedAt := modTime.UTC().Format(time.RFC3339)
		lastActiveAt := modTime.UnixMilli()

		var (
			items        []AgyChatItem
			derivedTitle string
		)
		if cached, hit := m.getCachedTranscriptReadOnly(cand.ConvID, cand.Provider, cand.Path, cand.Info); hit {
			items = cached.items
			derivedTitle = cached.title
		} else {
			oversized := cand.Info.Size() > agySearchMaxFileBytes
			var fullPath string
			var fullSize int64
			if isAgyFamilyProvider(cand.Provider) {
				_, rawID := splitConvID(cand.ConvID)
				fullPath = agyFullTranscriptPathForProvider(cand.Provider, rawID)
				if ffi, ferr := os.Stat(fullPath); ferr == nil {
					fullSize = ffi.Size()
					if fullSize > agySearchMaxFileBytes {
						oversized = true
					}
				}
			}

			mayMatch := false
			if !oversized {
				mayMatch = fileMayContainAllTokens(searchCtx, cand.Path, tokenVariants, maxVarBytes, agySearchMaxFileBytes)
				if !mayMatch && isAgyFamilyProvider(cand.Provider) && fullSize > 0 && fullSize <= agySearchMaxFileBytes {
					mayMatch = fileMayContainAllTokens(searchCtx, fullPath, tokenVariants, maxVarBytes, agySearchMaxFileBytes)
				}
			}
			if !mayMatch {
				// Still allow title-only hits on custom titles or already-cached metadata titles.
				titleCand := customTitle
				if titleCand == "" {
					m.mu.RLock()
					if mc, ok := m.metaCache[cand.ConvID]; ok {
						titleCand = mc.summary.Title
					}
					m.mu.RUnlock()
				}
				if titleCand != "" && containsAllTokensLower(strings.ToLower(titleCand), tokens) {
					scored = append(scored, scoredHit{
						tier: 0,
						hit: AgySearchHit{
							ConversationID: cand.ConvID,
							BoundPID:       boundPIDByConv[cand.ConvID],
							Provider:       cand.Provider,
							Title:          titleCand,
							UpdatedAt:      updatedAt,
							LastActiveAt:   lastActiveAt,
							MatchCount:     1,
							BestSeq:        0,
							MatchField:     "title",
						},
					})
				}
				continue
			}

			parsedItems, _, _, perr := parseTranscriptByConvID(cand.ConvID, 0)
			if perr != nil {
				continue
			}
			items = parsedItems
			derivedTitle, _ = deriveTitleAndPreview(cand.ConvID, items)
		}

		title := customTitle
		if title == "" {
			title = derivedTitle
		}
		if title == "" {
			title = cand.ConvID[:minInt(8, len(cand.ConvID))]
		}

		if mRes, found := matchTranscriptItems(items, tokens); found {
			scored = append(scored, scoredHit{
				tier: mRes.tier,
				hit: AgySearchHit{
					ConversationID: cand.ConvID,
					BoundPID:       boundPIDByConv[cand.ConvID],
					Provider:       cand.Provider,
					Title:          title,
					UpdatedAt:      updatedAt,
					LastActiveAt:   lastActiveAt,
					MatchCount:     mRes.count,
					BestSeq:        mRes.seq,
					BestRole:       mRes.role,
					MatchField:     mRes.field,
					Snippet:        buildRedactedSnippet(mRes.rawText, tokens),
				},
			})
		} else if containsAllTokensLower(strings.ToLower(title), tokens) {
			scored = append(scored, scoredHit{
				tier: 0,
				hit: AgySearchHit{
					ConversationID: cand.ConvID,
					BoundPID:       boundPIDByConv[cand.ConvID],
					Provider:       cand.Provider,
					Title:          title,
					UpdatedAt:      updatedAt,
					LastActiveAt:   lastActiveAt,
					MatchCount:     1,
					BestSeq:        0,
					MatchField:     "title",
				},
			})
		}
	}

	sort.Slice(scored, func(i, j int) bool {
		if scored[i].tier != scored[j].tier {
			return scored[i].tier > scored[j].tier
		}
		if scored[i].hit.LastActiveAt != scored[j].hit.LastActiveAt {
			return scored[i].hit.LastActiveAt > scored[j].hit.LastActiveAt
		}
		return scored[i].hit.ConversationID < scored[j].hit.ConversationID
	})

	if len(scored) > limit {
		resp.Truncated = true
		scored = scored[:limit]
	}
	resp.Hits = make([]AgySearchHit, len(scored))
	for i := range scored {
		resp.Hits[i] = scored[i].hit
	}
	return resp
}

func registerAgySearchRoute(mux *http.ServeMux, checkAuth func(http.ResponseWriter, *http.Request) bool, mgr *agyManager, getCachedTitle func(uint32) string) {
	mux.HandleFunc("/api/agy/search", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		// Intentionally do NOT call mgr.authPrompts.TouchMobileActivity() on search requests.
		q := r.URL.Query().Get("q")
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		res := mgr.searchConversations(r.Context(), q, limit, getCachedTitle)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(res)
	})
}
