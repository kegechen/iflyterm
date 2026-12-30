package main

import (
	"fmt"
	"hash/fnv"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	teamEdgeTTL             = 30 * time.Minute
	teamPaletteSlots        = 8
	teamColdHydrateMaxItems = 20
)

// AgyTeamMemberSummary describes a teammate session inside a teamwork squad.
type AgyTeamMemberSummary struct {
	ConversationID string `json:"conversation_id,omitempty"`
	ShortID        string `json:"short_id"`
	Alias          string `json:"alias,omitempty"`
	WTPID          uint32 `json:"wt_pid,omitempty"`
	Title          string `json:"title,omitempty"`
	Direct         bool   `json:"direct,omitempty"`
}

// SessionTeamInfo describes the isolated teamwork squad an active session currently belongs to.
type SessionTeamInfo struct {
	TeamID           string                 `json:"team_id"`                      // e.g. "team-a1b2" (min short code in squad)
	ColorIndex       int                    `json:"color_index"`                  // 0..7 deterministic collision-free palette index
	MemberCount      int                    `json:"member_count"`                 // >= 2
	DirectPeers      []string               `json:"direct_peers"`                 // short codes directly interacting with this session
	Peers            []string               `json:"peers"`                        // all teammates' short codes (sorted, excluding self)
	DirectPeerLabels []string               `json:"direct_peer_labels,omitempty"` // display labels (@alias preferred, fallback #xxxx)
	PeerLabels       []string               `json:"peer_labels,omitempty"`        // all teammates' display labels
	PeerAliases      map[string]string      `json:"peer_aliases,omitempty"`       // #xxxx -> alias map for teammates with aliases
	SummaryText      string                 `json:"summary_text,omitempty"`       // e.g. "与 @安卓端 协同" / "与 @安卓端 等 2 个协同"
	Members          []AgyTeamMemberSummary `json:"members,omitempty"`            // structured teammate list (excluding self)
	LastActiveAt     int64                  `json:"last_active_at"`               // Unix ms of latest squad edge activity
}

func formatTeamSummaryText(labels []string) string {
	if len(labels) == 0 {
		return ""
	}
	if len(labels) == 1 {
		return fmt.Sprintf("与 %s 协同", labels[0])
	}
	return fmt.Sprintf("与 %s 等 %d 个协同", labels[0], len(labels))
}

func teamInfoSig(ti *SessionTeamInfo) string {
	if ti == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s:%d:%d:%s|", ti.TeamID, ti.ColorIndex, ti.MemberCount, ti.SummaryText)
	for _, m := range ti.Members {
		fmt.Fprintf(&b, "%s=%s:%t,", m.ShortID, m.Alias, m.Direct)
	}
	return b.String()
}

type teamEdgeKey struct {
	src string
	dst string
}

type teamEdgeRecord struct {
	strongAt     time.Time
	mentionAt    time.Time
	mentionCount int
}

type agyTeamTracker struct {
	mu                   sync.Mutex
	bootAt               time.Time
	coldHydrateExhausted bool
	edges                map[teamEdgeKey]teamEdgeRecord
	hydratedRoster       map[string]string // active convID -> sorted active-tabs roster signature last hydrated against
	hydratedPeerItems    map[string]bool   // dedup key "<cid>|<seq>|<ts>|<kind>|<peerCID>" to avoid double-counting
}

func newAgyTeamTracker() *agyTeamTracker {
	return &agyTeamTracker{
		bootAt:            time.Now(),
		edges:             make(map[teamEdgeKey]teamEdgeRecord),
		hydratedRoster:    make(map[string]string),
		hydratedPeerItems: make(map[string]bool),
	}
}

// shortSessionCode mirrors Android UiFormatHelper.shortSessionCode exactly ("#xxxx").
func shortSessionCode(convID string) string {
	raw := strings.TrimSpace(convID)
	if idx := strings.IndexByte(raw, ':'); idx >= 0 {
		raw = strings.TrimSpace(raw[idx+1:])
	}
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(4)
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
			if b.Len() == 4 {
				break
			}
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "#" + b.String()
}

var (
	// Matches explicit cross-session headers on a single line such as:
	//   "[#b2c3 跨会话验收结论]"
	//   "[跨会话验收请求 | 来自 #a1b2 (wt_pid=1001)]"
	//   "[Teamwork | From #a1b2 ...]"
	teamHeaderPrefixShortRe = regexp.MustCompile(`(?im)^\s*\[#([0-9a-z]{4})\b[^\]\r\n]*?(?:跨会话|验收|复核|对齐|回复|结论|teamwork)`)
	teamHeaderFromShortRe   = regexp.MustCompile(`(?im)^\s*\[[^\]\r\n]*?(?:来自|from)\s*#([0-9a-z]{4})\b`)
	teamMentionShortRe      = regexp.MustCompile(`@#([0-9a-zA-Z]{4})\b`)
)

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func shortCodePrefix(convID string, n int) string {
	prov, raw := splitConvID(strings.TrimSpace(convID))
	raw = strings.TrimSpace(raw)
	if prov == providerAStudio {
		raw = strings.TrimPrefix(strings.ToLower(raw), "thread-")
	}
	var b strings.Builder
	b.Grow(n)
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
			if b.Len() == n {
				break
			}
		}
	}
	return b.String()
}

func (t *agyTeamTracker) RecordStrongEdge(srcConvID, dstConvID string, now time.Time) {
	if !isValidConvID(srcConvID) || !isValidConvID(dstConvID) || srcConvID == dstConvID {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	k := teamEdgeKey{src: srcConvID, dst: dstConvID}
	rec := t.edges[k]
	if now.After(rec.strongAt) {
		rec.strongAt = now
	}
	t.edges[k] = rec
}

func (t *agyTeamTracker) RecordMention(srcConvID, dstConvID string, now time.Time) {
	if !isValidConvID(srcConvID) || !isValidConvID(dstConvID) || srcConvID == dstConvID {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	k := teamEdgeKey{src: srcConvID, dst: dstConvID}
	rec := t.edges[k]
	if !rec.mentionAt.IsZero() && now.Sub(rec.mentionAt) > teamEdgeTTL {
		rec.mentionCount = 0
	}
	if now.After(rec.mentionAt) {
		rec.mentionAt = now
	}
	rec.mentionCount++
	t.edges[k] = rec
}

// buildUniqueShortCodeMap resolves `#xxxx` -> convID ONLY for unambiguous active tabs.
// If two active tabs collide on the same 4-char code, that code is omitted to avoid mis-grouping.
func buildUniqueShortCodeMap(tabs []AgyTabSummary) map[string]string {
	out := make(map[string]string, len(tabs))
	collided := make(map[string]bool)
	for _, tab := range tabs {
		if !tab.HasAgy || !isValidConvID(tab.ConversationID) {
			continue
		}
		code := shortSessionCode(tab.ConversationID)
		if code == "" || collided[code] {
			continue
		}
		if prev, exists := out[code]; exists && prev != tab.ConversationID {
			delete(out, code)
			collided[code] = true
			continue
		}
		out[code] = tab.ConversationID
	}
	return out
}

// buildUniqueAliasMap resolves normalized lowercase alias -> convID for active tabs.
func buildUniqueAliasMap(tabs []AgyTabSummary) map[string]string {
	out := make(map[string]string, len(tabs))
	for _, tab := range tabs {
		if !tab.HasAgy || !isValidConvID(tab.ConversationID) {
			continue
		}
		al := strings.TrimSpace(tab.Alias)
		if al == "" {
			continue
		}
		norm := strings.ToLower(al)
		if _, exists := out[norm]; !exists {
			out[norm] = tab.ConversationID
		}
	}
	return out
}

// IngestPromptSignals inspects a prompt delivered to targetCID (and optional explicitSourceCID)
// and records strong cross-session delivery edges or @#xxxx mention edges against active tabs.
func (t *agyTeamTracker) IngestPromptSignals(targetCID, explicitSourceCID, text string, activeTabs []AgyTabSummary, now time.Time) {
	t.ingestPromptSignalsInternal(targetCID, explicitSourceCID, text, activeTabs, now, "")
}

func (t *agyTeamTracker) ingestPromptSignalsInternal(targetCID, explicitSourceCID, text string, activeTabs []AgyTabSummary, now time.Time, coldDedupPrefix string) {
	if !isValidConvID(targetCID) {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	codeMap := buildUniqueShortCodeMap(activeTabs)
	resolveCode := func(four string) string {
		code := "#" + strings.ToLower(strings.TrimSpace(four))
		return codeMap[code]
	}
	claimColdEdge := func(kind, peerCID string) bool {
		if coldDedupPrefix == "" {
			return true
		}
		dk := coldDedupPrefix + "|" + kind + "|" + peerCID
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.hydratedPeerItems[dk] {
			return false
		}
		if len(t.hydratedPeerItems) > 4096 {
			t.hydratedPeerItems = make(map[string]bool)
		}
		t.hydratedPeerItems[dk] = true
		return true
	}

	if isValidConvID(explicitSourceCID) && explicitSourceCID != targetCID {
		if claimColdEdge("S", explicitSourceCID) {
			t.RecordStrongEdge(explicitSourceCID, targetCID, now)
		}
	}

	if strings.TrimSpace(text) == "" {
		return
	}
	// Only inspect the first 512 bytes (on a clean UTF-8 rune boundary) for cross-session header markers.
	head := truncateUTF8Bytes(text, 512)
	strongMatched := make(map[string]bool)
	for _, re := range []*regexp.Regexp{teamHeaderPrefixShortRe, teamHeaderFromShortRe} {
		for _, m := range re.FindAllStringSubmatch(head, 4) {
			if len(m) < 2 {
				continue
			}
			if srcCID := resolveCode(m[1]); srcCID != "" && srcCID != targetCID {
				if claimColdEdge("S", srcCID) {
					t.RecordStrongEdge(srcCID, targetCID, now)
				}
				strongMatched[srcCID] = true
			}
		}
	}

	// Scan @#xxxx mentions (deduplicated per single message so one message counts as 1 mention).
	mentionedOnce := make(map[string]bool)
	for _, m := range teamMentionShortRe.FindAllStringSubmatch(text, 8) {
		if len(m) < 2 {
			continue
		}
		peerCID := resolveCode(m[1])
		if peerCID == "" || peerCID == targetCID || strongMatched[peerCID] || mentionedOnce[peerCID] {
			continue
		}
		mentionedOnce[peerCID] = true
		if claimColdEdge("M", peerCID) {
			t.RecordMention(targetCID, peerCID, now)
		}
	}

	// Scan @alias mentions against active session aliases (skipping emails and file paths).
	if aliasMap := buildUniqueAliasMap(activeTabs); len(aliasMap) > 0 {
		for _, normAlias := range extractSessionAliasMentions(text, aliasMap) {
			peerCID := aliasMap[normAlias]
			if peerCID == "" || peerCID == targetCID || strongMatched[peerCID] || mentionedOnce[peerCID] {
				continue
			}
			mentionedOnce[peerCID] = true
			if claimColdEdge("M", peerCID) {
				t.RecordMention(targetCID, peerCID, now)
			}
		}
	}
}

// HydrateColdActiveTabs lazily scans pre-boot tail user messages (within TTL) of active tabs
// after daemon startup (and incrementally if a new active teammate arrives shortly after restart)
// so existing teamwork squads survive a server restart without missing late-binding peers or
// double-counting post-boot live-ingested messages.
func (t *agyTeamTracker) HydrateColdActiveTabs(tabs []AgyTabSummary, getItems func(convID string) []AgyChatItem, now time.Time) {
	if getItems == nil || len(tabs) < 2 {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	cutoff := now.Add(-teamEdgeTTL)

	t.mu.Lock()
	if t.coldHydrateExhausted {
		t.mu.Unlock()
		return
	}
	bootAt := t.bootAt
	if cutoff.After(bootAt) {
		// Daemon has been running longer than teamEdgeTTL: no pre-boot message can still be within TTL.
		t.coldHydrateExhausted = true
		if len(t.hydratedRoster) > 0 {
			t.hydratedRoster = make(map[string]string)
		}
		if len(t.hydratedPeerItems) > 0 {
			t.hydratedPeerItems = make(map[string]bool)
		}
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()

	activeSet := make(map[string]bool, len(tabs))
	activeList := make([]string, 0, len(tabs))
	for _, tab := range tabs {
		if !isValidConvID(tab.ConversationID) || !tab.HasAgy {
			continue
		}
		if !activeSet[tab.ConversationID] {
			activeSet[tab.ConversationID] = true
			activeList = append(activeList, tab.ConversationID)
		}
	}
	if len(activeList) < 2 {
		return
	}
	sort.Strings(activeList)
	rosterSig := strings.Join(activeList, "|")

	var pending []string
	t.mu.Lock()
	for cid := range t.hydratedRoster {
		if !activeSet[cid] {
			delete(t.hydratedRoster, cid)
		}
	}
	for _, cid := range activeList {
		if t.hydratedRoster[cid] != rosterSig {
			pending = append(pending, cid)
		}
	}
	t.mu.Unlock()

	for _, cid := range pending {
		items := getItems(cid)
		if items == nil {
			continue
		}
		scanned := 0
		for i := len(items) - 1; i >= 0 && scanned < teamColdHydrateMaxItems; i-- {
			it := items[i]
			if it.Role != "user" || strings.TrimSpace(it.Content) == "" {
				continue
			}
			scanned++
			rawTS := strings.TrimSpace(it.CreatedAt)
			if rawTS == "" {
				// Never fabricate `now` for items missing timestamps; skip to avoid reviving stale history.
				continue
			}
			parsed, err := time.Parse(time.RFC3339Nano, rawTS)
			if err != nil {
				parsed, err = time.Parse(time.RFC3339, rawTS)
			}
			if err != nil {
				continue
			}
			if parsed.Before(cutoff) {
				break
			}
			if parsed.After(bootAt) {
				// Messages created after server startup are already ingested by live send/queue/hook paths.
				continue
			}
			dedupPrefix := fmt.Sprintf("%s|%d|%s", cid, it.Seq, rawTS)
			t.ingestPromptSignalsInternal(cid, "", it.Content, tabs, parsed, dedupPrefix)
		}
		t.mu.Lock()
		if !t.coldHydrateExhausted {
			t.hydratedRoster[cid] = rosterSig
		}
		t.mu.Unlock()
	}
}

// ComputeTeams partitions active bound tabs into strictly isolated teamwork squads via Union-Find.
// Disjoint pairs like {A, B} and {C, D} always yield two separate squads with distinct team_id
// and distinct color_index, and never collapse into a 4-member squad.
func (t *agyTeamTracker) ComputeTeams(tabs []AgyTabSummary, now time.Time) map[string]*SessionTeamInfo {
	if now.IsZero() {
		now = time.Now()
	}
	activeCodes := make(map[string]string, len(tabs))
	activeTabsByCID := make(map[string]AgyTabSummary, len(tabs))
	for _, tab := range tabs {
		if !tab.HasAgy || !isValidConvID(tab.ConversationID) {
			continue
		}
		if code := shortSessionCode(tab.ConversationID); code != "" {
			activeCodes[tab.ConversationID] = code
			if _, exists := activeTabsByCID[tab.ConversationID]; !exists || strings.TrimSpace(tab.Alias) != "" {
				activeTabsByCID[tab.ConversationID] = tab
			}
		}
	}
	if len(activeCodes) < 2 {
		return nil
	}

	cutoff := now.Add(-teamEdgeTTL)

	type pairKey struct{ a, b string }
	type pairAgg struct {
		hasStrong   bool
		hasForward  bool
		hasReverse  bool
		mentions    int
		lastActive  time.Time
	}
	pairs := make(map[pairKey]*pairAgg)

	t.mu.Lock()
	for k, rec := range t.edges {
		strongValid := !rec.strongAt.IsZero() && !rec.strongAt.Before(cutoff)
		mentionValid := !rec.mentionAt.IsZero() && !rec.mentionAt.Before(cutoff) && rec.mentionCount > 0
		if !strongValid && !mentionValid {
			delete(t.edges, k)
			continue
		}
		if _, okA := activeCodes[k.src]; !okA {
			continue
		}
		if _, okB := activeCodes[k.dst]; !okB {
			continue
		}
		u, v := k.src, k.dst
		forward := true
		if u > v {
			u, v = v, u
			forward = false
		}
		pk := pairKey{a: u, b: v}
		agg := pairs[pk]
		if agg == nil {
			agg = &pairAgg{}
			pairs[pk] = agg
		}
		if strongValid {
			agg.hasStrong = true
			if rec.strongAt.After(agg.lastActive) {
				agg.lastActive = rec.strongAt
			}
		}
		if mentionValid {
			if forward {
				agg.hasForward = true
			} else {
				agg.hasReverse = true
			}
			agg.mentions += rec.mentionCount
			if rec.mentionAt.After(agg.lastActive) {
				agg.lastActive = rec.mentionAt
			}
		}
	}
	t.mu.Unlock()

	// Filter to activated undirected teamwork edges.
	parent := make(map[string]string)
	var find func(string) string
	find = func(x string) string {
		if parent[x] == "" {
			parent[x] = x
			return x
		}
		if parent[x] != x {
			parent[x] = find(parent[x])
		}
		return parent[x]
	}
	union := func(a, b string) {
		ra, rb := find(a), find(b)
		if ra != rb {
			if ra < rb {
				parent[rb] = ra
			} else {
				parent[ra] = rb
			}
		}
	}

	directAdj := make(map[string]map[string]bool)
	edgeLastActive := make(map[pairKey]time.Time)
	for pk, agg := range pairs {
		activated := agg.hasStrong || (agg.hasForward && agg.hasReverse) || agg.mentions >= 2
		if !activated {
			continue
		}
		union(pk.a, pk.b)
		if directAdj[pk.a] == nil {
			directAdj[pk.a] = make(map[string]bool)
		}
		if directAdj[pk.b] == nil {
			directAdj[pk.b] = make(map[string]bool)
		}
		directAdj[pk.a][pk.b] = true
		directAdj[pk.b][pk.a] = true
		edgeLastActive[pk] = agg.lastActive
	}
	if len(directAdj) == 0 {
		return nil
	}

	// Group connected components.
	comps := make(map[string][]string)
	for cid := range directAdj {
		r := find(cid)
		comps[r] = append(comps[r], cid)
	}

	type squadSpec struct {
		teamID       string
		anchorConvID string
		members      []string
		lastActive   time.Time
		colorIndex   int
	}
	var squads []*squadSpec
	for _, members := range comps {
		if len(members) < 2 {
			continue
		}
		sort.Slice(members, func(i, j int) bool {
			ci, cj := activeCodes[members[i]], activeCodes[members[j]]
			if ci != cj {
				return ci < cj
			}
			return members[i] < members[j]
		})
		minCode := strings.TrimPrefix(activeCodes[members[0]], "#")
		var maxTS time.Time
		for i := 0; i < len(members); i++ {
			for j := i + 1; j < len(members); j++ {
				u, v := members[i], members[j]
				if u > v {
					u, v = v, u
				}
				if ts, ok := edgeLastActive[pairKey{a: u, b: v}]; ok && ts.After(maxTS) {
					maxTS = ts
				}
			}
		}
		squads = append(squads, &squadSpec{
			teamID:       "team-" + minCode,
			anchorConvID: members[0],
			members:      members,
			lastActive:   maxTS,
		})
	}
	if len(squads) == 0 {
		return nil
	}

	// Disambiguate duplicate teamIDs (possible if two disjoint squads' anchors collide on 4-char code).
	teamIDCounts := make(map[string]int, len(squads))
	for _, sq := range squads {
		teamIDCounts[sq.teamID]++
	}
	for _, sq := range squads {
		if teamIDCounts[sq.teamID] > 1 {
			longPrefix := shortCodePrefix(sq.anchorConvID, 8)
			if longPrefix != "" {
				sq.teamID = "team-" + longPrefix
			}
		}
	}

	// Sort squads deterministically by (teamID, anchorConvID) and assign collision-free color slots.
	sort.Slice(squads, func(i, j int) bool {
		if squads[i].teamID != squads[j].teamID {
			return squads[i].teamID < squads[j].teamID
		}
		return squads[i].anchorConvID < squads[j].anchorConvID
	})
	usedColors := make(map[int]bool)
	for _, sq := range squads {
		h := fnv.New32a()
		_, _ = h.Write([]byte(sq.teamID))
		slot := int(h.Sum32() % teamPaletteSlots)
		for probe := 0; probe < teamPaletteSlots; probe++ {
			cand := (slot + probe) % teamPaletteSlots
			if !usedColors[cand] {
				slot = cand
				break
			}
		}
		usedColors[slot] = true
		sq.colorIndex = slot
	}

	out := make(map[string]*SessionTeamInfo)
	for _, sq := range squads {
		for _, selfCID := range sq.members {
			var allPeers []string
			var directPeers []string
			var allLabels []string
			var directLabels []string
			var peerAliases map[string]string
			members := make([]AgyTeamMemberSummary, 0, len(sq.members)-1)
			for _, otherCID := range sq.members {
				if otherCID == selfCID {
					continue
				}
				code := activeCodes[otherCID]
				otherTab := activeTabsByCID[otherCID]
				alias := strings.TrimSpace(otherTab.Alias)
				label := code
				if alias != "" {
					label = "@" + alias
					if peerAliases == nil {
						peerAliases = make(map[string]string)
					}
					peerAliases[code] = alias
				}
				isDirect := directAdj[selfCID][otherCID]
				allPeers = append(allPeers, code)
				allLabels = append(allLabels, label)
				if isDirect {
					directPeers = append(directPeers, code)
					directLabels = append(directLabels, label)
				}
				members = append(members, AgyTeamMemberSummary{
					ConversationID: otherCID,
					ShortID:        code,
					Alias:          alias,
					WTPID:          otherTab.WTPID,
					Title:          otherTab.Title,
					Direct:         isDirect,
				})
			}
			summaryLabels := directLabels
			if len(summaryLabels) == 0 {
				summaryLabels = allLabels
			}
			out[selfCID] = &SessionTeamInfo{
				TeamID:           sq.teamID,
				ColorIndex:       sq.colorIndex,
				MemberCount:      len(sq.members),
				DirectPeers:      directPeers,
				Peers:            allPeers,
				DirectPeerLabels: directLabels,
				PeerLabels:       allLabels,
				PeerAliases:      peerAliases,
				SummaryText:      formatTeamSummaryText(summaryLabels),
				Members:          members,
				LastActiveAt:     sq.lastActive.UnixMilli(),
			}
		}
	}
	return out
}
