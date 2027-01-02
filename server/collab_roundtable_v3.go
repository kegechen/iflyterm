package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	roundtableSchemaVersionV3 = 3

	roundtableSeatQueuedToSpeak = "queued_to_speak"
	roundtableSeatSpeaking      = "speaking"

	roundtablePhasePreparingVote = "preparing_vote"
	roundtablePhaseFormalVote    = "formal_vote"

	roundtableDefaultSpeakPacingMs    = int64(600)
	roundtableMaxSpeakPacingMs        = int64(3000)
	roundtableBgCollectInterval       = 3 * time.Second
	roundtableRecentDoneOverviewWindow = 10 * time.Minute
	roundtableProposalExtractTimeout  = 8 * time.Second
)

// RoundtableOverview is the lightweight summary exposed by GET /api/agy/conversations
// (`active_roundtables[]`) and persisted in roundtables_index.json.
type RoundtableOverview struct {
	RoundtableID  string `json:"roundtable_id"`
	Topic         string `json:"topic"`
	Status        string `json:"status"`
	CurrentRound  int    `json:"current_round"`
	MaxRounds     int    `json:"max_rounds"`
	RoundPhase    string `json:"round_phase"`
	SpeakingAlias string `json:"speaking_alias,omitempty"`
	QueuedCount   int    `json:"queued_count"`
	ThinkingCount int    `json:"thinking_count"`
	SeatCount     int    `json:"seat_count"`
	AgreedCount   int    `json:"agreed_count,omitempty"`
	DisputedCount int    `json:"disputed_count,omitempty"`
	UpdatedAtMs   int64  `json:"updated_at_ms"`
}

// TabRoundtableState represents the deterministic primary active roundtable membership of a session.
type TabRoundtableState struct {
	InRoundtable          bool   `json:"in_roundtable"`
	ActiveRoundtableID    string `json:"active_roundtable_id"`
	ActiveRoundtableCount int    `json:"active_roundtable_count"`
	RoundtableTopic       string `json:"roundtable_topic"`
	RoundtableRound       int    `json:"roundtable_round"`
	RoundtableMaxRounds   int    `json:"roundtable_max_rounds"`
	RoundtablePhase       string `json:"roundtable_phase"`
	RoundtableSeatState   string `json:"roundtable_seat_state"`
}

// RoundtableVoteProposal defines one concrete proposal to be voted on in Round 3 (formal_vote).
type RoundtableVoteProposal struct {
	ProposalID string `json:"proposal_id"`
	Title      string `json:"title"`
	Summary    string `json:"summary,omitempty"`
}

// RoundtableStance records an explicit per-seat werewolf-style stance in Round 2 (cross_debate).
type RoundtableStance struct {
	TargetSeat string `json:"target_seat"`
	Position   string `json:"position"` // "support" | "oppose" | "reserve"
	Reason     string `json:"reason,omitempty"`
}

// RoundtableVote records one seat's ballot on a single proposal in Round 3 (formal_vote).
type RoundtableVote struct {
	ProposalID string `json:"proposal_id"`
	Title      string `json:"title,omitempty"`
	Choice     string `json:"choice"` // "approve" | "reject" | "reserve"
	RawStance  string `json:"raw_stance,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// RoundtableVoterBallot attributes one seat's vote inside a proposal tally.
type RoundtableVoterBallot struct {
	SeatID    string `json:"seat_id"`
	Alias     string `json:"alias"`
	ColorSlot string `json:"color_slot,omitempty"`
	Choice    string `json:"choice"` // "approve" | "reject" | "reserve"
	Reason    string `json:"reason,omitempty"`
}

// RoundtableVoteTally summarizes deterministic Round 3 vote counts and outcome for one proposal.
type RoundtableVoteTally struct {
	ProposalID     string                         `json:"proposal_id"`
	Topic          string                         `json:"topic"`
	ApproveCount   int                            `json:"approve_count"`
	RejectCount    int                            `json:"reject_count"`
	ReserveCount   int                            `json:"reserve_count"`
	TotalVoters    int                            `json:"total_voters"`
	UnvotedSeats   []string                       `json:"unvoted_seats,omitempty"`
	Outcome        string                         `json:"outcome"`                  // "agreed" | "disputed" | "rejected"
	OutcomeReason  string                         `json:"outcome_reason,omitempty"` // "unanimous" | "majority_no_rejection" | "has_rejection" | "insufficient_votes" | "majority_rejected"
	DecisionPrompt string                         `json:"decision_prompt,omitempty"`
	Voters         []RoundtableVoterBallot        `json:"voters,omitempty"`
	Positions      []RoundtableDivergencePosition `json:"positions,omitempty"`
}

// RoundtableBufferedThought holds a seat's completed thought while waiting in speak_queue or
// actively speaking. NEVER exposed in client HTTP/WS JSON (RoundtableSeat.BufferedThought has json:"-").
// Persisted separately in persistedRoundtableFile for lossless crash recovery.
type RoundtableBufferedThought struct {
	ReqID                string                    `json:"req_id"`
	Round                int                       `json:"round"`
	Kind                 string                    `json:"kind"` // "opinion" | "rebuttal" | "vote"
	Content              string                    `json:"content"`
	ThoughtCompletedAtMs int64                     `json:"thought_completed_at_ms"`
	ThinkingDurationMs   int64                     `json:"thinking_duration_ms"`
	PendingBaselineItems int                       `json:"pending_baseline_items,omitempty"`
	StructuredSections   *RoundtableDebateSections `json:"structured_sections,omitempty"`
	Stances              []RoundtableStance        `json:"stances,omitempty"`
	FinalThought         string                    `json:"final_thought,omitempty"`
	Votes                []RoundtableVote          `json:"votes,omitempty"`
}

// RoundtableListResult is the paginated response returned by GET /api/collab/roundtables.
type RoundtableListResult struct {
	Roundtables  []*CollabRoundtable
	Total        int
	ActiveCount  int
	HistoryCount int
	HasMore      bool
}

type roundtableIndexFile struct {
	SchemaVersion int                  `json:"schema_version"`
	Items         []RoundtableOverview `json:"items"`
}

type persistedRoundtableFile struct {
	SchemaVersion    int                                   `json:"schema_version"`
	Roundtable       *CollabRoundtable                     `json:"roundtable"`
	BufferedThoughts map[string]*RoundtableBufferedThought `json:"buffered_thoughts,omitempty"`
}

var validRoundtableIDRe = regexp.MustCompile(`^rt_[a-zA-Z0-9_-]{1,64}$`)

func isValidRoundtableID(id string) bool {
	return validRoundtableIDRe.MatchString(strings.TrimSpace(id))
}

func (m *roundtableManager) detailPath(rtID string) (string, bool) {
	if m == nil {
		return "", false
	}
	dir := filepath.Clean(strings.TrimSpace(m.detailDir))
	cleanID := strings.TrimSpace(rtID)
	if dir == "" || dir == "." || !isValidRoundtableID(cleanID) {
		return "", false
	}
	full := filepath.Join(dir, cleanID+".json")
	if filepath.Dir(full) != dir {
		return "", false
	}
	return full, true
}

func isRoundtableActiveStatus(status string) bool {
	return status == roundtableStatusRunning || status == roundtableStatusConverging
}

func isRoundtableSeatPendingWork(state string) bool {
	switch state {
	case roundtableSeatPending, roundtableSeatQueued, roundtableSeatThinking:
		return true
	default:
		return false
	}
}

func isRoundtableSeatInSpeakPipeline(state string) bool {
	return state == roundtableSeatQueuedToSpeak || state == roundtableSeatSpeaking
}

func buildRoundtableOverview(rt *CollabRoundtable) RoundtableOverview {
	if rt == nil {
		return RoundtableOverview{}
	}
	ov := RoundtableOverview{
		RoundtableID: rt.RoundtableID,
		Topic:        rt.Topic,
		Status:       rt.Status,
		CurrentRound: rt.CurrentRound,
		MaxRounds:    rt.MaxRounds,
		RoundPhase:   rt.RoundPhase,
		SeatCount:    len(rt.Seats),
		UpdatedAtMs:  rt.UpdatedAtMs,
	}
	for _, s := range rt.Seats {
		if rt.ActiveSpeakerSeatID != "" && s.SeatID == rt.ActiveSpeakerSeatID {
			ov.SpeakingAlias = s.Alias
		}
		switch s.State {
		case roundtableSeatQueuedToSpeak:
			ov.QueuedCount++
		case roundtableSeatPending, roundtableSeatQueued, roundtableSeatThinking:
			ov.ThinkingCount++
		}
	}
	if rt.SummaryCard != nil {
		if len(rt.SummaryCard.VoteTally) > 0 || len(rt.SummaryCard.AgreedItems) > 0 || len(rt.SummaryCard.DisputedItems) > 0 {
			ov.AgreedCount = len(rt.SummaryCard.AgreedItems)
			ov.DisputedCount = len(rt.SummaryCard.DisputedItems)
		} else {
			ov.AgreedCount = len(rt.SummaryCard.Consensus)
			ov.DisputedCount = len(rt.SummaryCard.Dissents)
		}
	}
	return ov
}

func latestMessagePreviewForRoundtable(rt *CollabRoundtable) string {
	if rt == nil || len(rt.Messages) == 0 {
		return ""
	}
	for i := len(rt.Messages) - 1; i >= 0; i-- {
		msg := rt.Messages[i]
		clean := strings.TrimSpace(strings.ReplaceAll(stripRoundtableProtocolNoise(msg.Content), "\n", " "))
		if clean == "" {
			continue
		}
		if msg.Alias != "" && msg.Kind != "topic" && msg.Kind != "system" && msg.Kind != "summary" {
			return truncateRunes("@"+msg.Alias+"："+clean, 96)
		}
		return truncateRunes(clean, 96)
	}
	return ""
}

func cloneBufferedThought(bt *RoundtableBufferedThought) *RoundtableBufferedThought {
	if bt == nil {
		return nil
	}
	cp := *bt
	cp.StructuredSections = cloneDebateSections(bt.StructuredSections)
	if len(bt.Stances) > 0 {
		cp.Stances = append([]RoundtableStance(nil), bt.Stances...)
	}
	if len(bt.Votes) > 0 {
		cp.Votes = append([]RoundtableVote(nil), bt.Votes...)
	}
	return &cp
}

func cloneVoteTallySlice(in []RoundtableVoteTally) []RoundtableVoteTally {
	if len(in) == 0 {
		return nil
	}
	out := make([]RoundtableVoteTally, len(in))
	for i, item := range in {
		cp := item
		if len(item.UnvotedSeats) > 0 {
			cp.UnvotedSeats = append([]string(nil), item.UnvotedSeats...)
		}
		if len(item.Voters) > 0 {
			cp.Voters = append([]RoundtableVoterBallot(nil), item.Voters...)
		}
		if len(item.Positions) > 0 {
			cp.Positions = append([]RoundtableDivergencePosition(nil), item.Positions...)
		}
		out[i] = cp
	}
	return out
}

// cloneRoundtableForPersistLocked builds a deep copy + buffered thoughts map for disk persistence.
// Caller MUST hold m.mu.
func cloneRoundtableForPersistLocked(rt *CollabRoundtable) persistedRoundtableFile {
	cp := cloneRoundtable(rt)
	var btMap map[string]*RoundtableBufferedThought
	for _, s := range rt.Seats {
		if s.BufferedThought != nil {
			if btMap == nil {
				btMap = make(map[string]*RoundtableBufferedThought)
			}
			btMap[s.SeatID] = cloneBufferedThought(s.BufferedThought)
		}
	}
	return persistedRoundtableFile{
		SchemaVersion:    roundtableSchemaVersionV3,
		Roundtable:       cp,
		BufferedThoughts: btMap,
	}
}

// --- Split Persistence & Active-Preserving Eviction ---

func (m *roundtableManager) evictOverflowLocked() []string {
	if len(m.items) <= roundtableMaxPersisted {
		return nil
	}
	var active []*CollabRoundtable
	var terminal []*CollabRoundtable
	for _, rt := range m.items {
		if rt == nil {
			continue
		}
		if isRoundtableActiveStatus(rt.Status) {
			active = append(active, rt)
		} else {
			terminal = append(terminal, rt)
		}
	}
	maxTerminal := roundtableMaxPersisted - len(active)
	if maxTerminal < 0 {
		maxTerminal = 0
	}
	if len(terminal) <= maxTerminal {
		return nil
	}
	sort.Slice(terminal, func(i, j int) bool {
		if terminal[i].UpdatedAtMs != terminal[j].UpdatedAtMs {
			return terminal[i].UpdatedAtMs > terminal[j].UpdatedAtMs
		}
		return terminal[i].RoundtableID < terminal[j].RoundtableID
	})
	var evicted []string
	for _, rt := range terminal[maxTerminal:] {
		id := rt.RoundtableID
		m.clearRoundTimeoutLocked(id)
		m.clearSpeakTimerLocked(id)
		if m.deadlineTimerGen != nil {
			delete(m.deadlineTimerGen, id)
		}
		if m.speakTimerGen != nil {
			delete(m.speakTimerGen, id)
		}
		if m.advancingGen != nil {
			delete(m.advancingGen, id)
		}
		m.cancelRoundContextLocked(id)
		delete(m.items, id)
		evicted = append(evicted, id)
	}
	return evicted
}

func (m *roundtableManager) buildIndexLocked() roundtableIndexFile {
	list := make([]*CollabRoundtable, 0, len(m.items))
	for _, rt := range m.items {
		if rt != nil {
			list = append(list, rt)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].UpdatedAtMs != list[j].UpdatedAtMs {
			return list[i].UpdatedAtMs > list[j].UpdatedAtMs
		}
		return list[i].RoundtableID < list[j].RoundtableID
	})
	items := make([]RoundtableOverview, 0, len(list))
	for _, rt := range list {
		items = append(items, buildRoundtableOverview(rt))
	}
	return roundtableIndexFile{
		SchemaVersion: roundtableSchemaVersionV3,
		Items:         items,
	}
}

func (m *roundtableManager) writeDetailFile(pf persistedRoundtableFile) {
	if pf.Roundtable == nil {
		return
	}
	dst, ok := m.detailPath(pf.Roundtable.RoundtableID)
	if !ok {
		return
	}
	if err := os.MkdirAll(m.detailDir, 0o700); err != nil {
		return
	}
	raw, err := json.MarshalIndent(pf, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(dst, append(raw, '\n'))
}

func (m *roundtableManager) writeIndexFile(idx roundtableIndexFile) {
	if strings.TrimSpace(m.indexPath) == "" {
		return
	}
	raw, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(m.indexPath, append(raw, '\n'))
}

func (m *roundtableManager) removeEvictedDetailFiles(evicted []string) {
	for _, id := range evicted {
		if p, ok := m.detailPath(id); ok {
			_ = os.Remove(p)
		}
	}
}

// persistOne writes ONLY the single changed roundtable's detail file (plus index unless skipIndex).
// Lock order: persistMu -> m.mu (atomicWriteFile NEVER runs under m.mu).
func (m *roundtableManager) persistOne(rtID string, skipIndex bool) {
	if m == nil || strings.TrimSpace(m.indexPath) == "" {
		return
	}
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	evicted := m.evictOverflowLocked()
	var detail *persistedRoundtableFile
	if rt := m.items[rtID]; rt != nil {
		pf := cloneRoundtableForPersistLocked(rt)
		detail = &pf
	}
	var idx *roundtableIndexFile
	if !skipIndex || len(evicted) > 0 {
		i := m.buildIndexLocked()
		idx = &i
	}
	m.mu.Unlock()

	if detail != nil {
		m.writeDetailFile(*detail)
	}
	m.removeEvictedDetailFiles(evicted)
	if idx != nil {
		m.writeIndexFile(*idx)
	}
}

// persist writes all dirty / current roundtables to split storage under persistMu -> m.mu.
func (m *roundtableManager) persist() {
	if m == nil || strings.TrimSpace(m.indexPath) == "" {
		return
	}
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	evicted := m.evictOverflowLocked()
	details := make([]persistedRoundtableFile, 0, len(m.items))
	for _, rt := range m.items {
		if rt != nil {
			details = append(details, cloneRoundtableForPersistLocked(rt))
		}
	}
	idx := m.buildIndexLocked()
	m.mu.Unlock()

	for _, pf := range details {
		m.writeDetailFile(pf)
	}
	m.removeEvictedDetailFiles(evicted)
	m.writeIndexFile(idx)
}

func parseDetailFileBytes(raw []byte) (*CollabRoundtable, map[string]*RoundtableBufferedThought, bool) {
	var pf persistedRoundtableFile
	if err := json.Unmarshal(raw, &pf); err == nil && pf.Roundtable != nil && strings.TrimSpace(pf.Roundtable.RoundtableID) != "" {
		return pf.Roundtable, pf.BufferedThoughts, true
	}
	var plain CollabRoundtable
	if err := json.Unmarshal(raw, &plain); err == nil && strings.TrimSpace(plain.RoundtableID) != "" {
		return &plain, nil, true
	}
	return nil, nil, false
}

func (m *roundtableManager) normalizeAndRecoverLoadedRoundtableLocked(rt *CollabRoundtable, btMap map[string]*RoundtableBufferedThought) (needPump bool, needReAdvanceR2 bool) {
	if rt.Seats == nil {
		rt.Seats = []RoundtableSeat{}
	}
	if rt.Messages == nil {
		rt.Messages = []RoundtableMessage{}
	}
	if rt.SpeakQueue == nil {
		rt.SpeakQueue = []string{}
	}
	if strings.TrimSpace(rt.RoundPhase) == "" {
		rt.RoundPhase = defaultRoundPhaseForState(rt.Status, rt.CurrentRound)
	}
	// Clean any legacy persisted RT-/RTFF machine noise from message content on load.
	for i := range rt.Messages {
		if rt.Messages[i].Kind == "opinion" || rt.Messages[i].Kind == "rebuttal" || rt.Messages[i].Kind == "vote" {
			clean := stripRoundtableProtocolNoise(rt.Messages[i].Content)
			if clean != "" {
				rt.Messages[i].Content = clean
			}
		}
	}
	// Restore persisted BufferedThoughts onto seats.
	if len(btMap) > 0 {
		for i := range rt.Seats {
			if bt, ok := btMap[rt.Seats[i].SeatID]; ok && bt != nil {
				rt.Seats[i].BufferedThought = cloneBufferedThought(bt)
			}
		}
	}

	if rt.Status != roundtableStatusRunning {
		// Terminal/converging sessions must not keep active speak pointers.
		rt.ActiveSpeakerSeatID = ""
		rt.SpeakQueue = []string{}
		for i := range rt.Seats {
			rt.Seats[i].QueuePosition = 0
			rt.Seats[i].BufferedThought = nil
		}
		return false, false
	}

	// Recover mid-preparing_vote crash cleanly: roll phase back to cross_debate and re-advance if eligible.
	if rt.RoundPhase == roundtablePhasePreparingVote {
		rt.RoundPhase = roundtablePhaseCrossDebate
		if rt.CurrentRound == 2 && m.canAutoAdvanceLocked(rt) {
			needReAdvanceR2 = true
		}
	}

	// Recover an in-progress active speaker: roll back to the FRONT of SpeakQueue so zero words are lost!
	if rt.ActiveSpeakerSeatID != "" {
		speakerID := rt.ActiveSpeakerSeatID
		rt.ActiveSpeakerSeatID = ""
		speakerIdx := -1
		for i := range rt.Seats {
			if rt.Seats[i].SeatID == speakerID {
				speakerIdx = i
				break
			}
		}
		if speakerIdx >= 0 && rt.Seats[speakerIdx].BufferedThought != nil {
			rt.Seats[speakerIdx].State = roundtableSeatQueuedToSpeak
			// Prepend speakerID to SpeakQueue (deduplicated).
			newQueue := make([]string, 0, len(rt.SpeakQueue)+1)
			newQueue = append(newQueue, speakerID)
			for _, id := range rt.SpeakQueue {
				if id != speakerID {
					newQueue = append(newQueue, id)
				}
			}
			rt.SpeakQueue = newQueue
		} else if speakerIdx >= 0 && rt.Seats[speakerIdx].State == roundtableSeatSpeaking {
			// No buffered thought persisted -> fall back to thinking so collector can re-harvest.
			rt.Seats[speakerIdx].State = roundtableSeatThinking
		}
	}

	// Reconcile SpeakQueue vs seats' BufferedThought.
	inQueue := make(map[string]bool, len(rt.SpeakQueue))
	validQueue := make([]string, 0, len(rt.SpeakQueue))
	for _, id := range rt.SpeakQueue {
		if inQueue[id] {
			continue
		}
		seatIdx := findSeatIndexByID(rt.Seats, id)
		if seatIdx >= 0 && rt.Seats[seatIdx].BufferedThought != nil {
			rt.Seats[seatIdx].State = roundtableSeatQueuedToSpeak
			validQueue = append(validQueue, id)
			inQueue[id] = true
		}
	}
	for i := range rt.Seats {
		if rt.Seats[i].State == roundtableSeatQueuedToSpeak || rt.Seats[i].State == roundtableSeatSpeaking {
			if rt.Seats[i].BufferedThought != nil {
				rt.Seats[i].State = roundtableSeatQueuedToSpeak
				if !inQueue[rt.Seats[i].SeatID] {
					validQueue = append(validQueue, rt.Seats[i].SeatID)
					inQueue[rt.Seats[i].SeatID] = true
				}
			} else {
				rt.Seats[i].State = roundtableSeatThinking
			}
		}
	}
	rt.SpeakQueue = validQueue
	recalcSpeakQueuePositionsLocked(rt)

	if len(rt.SpeakQueue) > 0 {
		needPump = true
	}
	return needPump, needReAdvanceR2
}

// --- 3s On-Demand Background Autonomous Collector ---

func (m *roundtableManager) hasAnyThinkingSeatLocked() bool {
	if m == nil || m.closed {
		return false
	}
	for _, rt := range m.items {
		if rt == nil || rt.Status != roundtableStatusRunning {
			continue
		}
		for _, seat := range rt.Seats {
			if seat.State == roundtableSeatThinking && seat.HostHandle == "" && isValidConvID(seat.ConversationID) {
				return true
			}
		}
	}
	return false
}

// ensureBgCollectorLocked starts the lightweight 3s autonomous collector goroutine ONLY when at
// least one RUNNING roundtable has a seat in thinking state. Exits automatically when idle (0 goroutines).
// Caller MUST hold m.mu.
func (m *roundtableManager) ensureBgCollectorLocked() {
	if m == nil || m.closed || m.bgCollectorRunning {
		return
	}
	if m.mgr == nil && m.getTranscriptFn == nil {
		return
	}
	if !m.hasAnyThinkingSeatLocked() {
		return
	}
	m.bgCollectorRunning = true
	interval := m.bgCollectInterval
	if interval <= 0 {
		interval = roundtableBgCollectInterval
	}
	closeCh := m.closeCh
	m.bgWG.Add(1)
	go m.bgCollectorLoop(interval, closeCh)
}

func (m *roundtableManager) bgCollectorLoop(interval time.Duration, closeCh <-chan struct{}) {
	defer m.bgWG.Done()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[roundtable] recovered panic in bg collector: %v", r)
		}
		m.mu.Lock()
		m.bgCollectorRunning = false
		// Re-check in case a new thinking seat arrived right as we exited.
		if !m.closed && m.hasAnyThinkingSeatLocked() {
			m.ensureBgCollectorLocked()
		}
		m.mu.Unlock()
	}()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-closeCh:
			return
		case <-ticker.C:
			m.mu.Lock()
			active := !m.closed && m.hasAnyThinkingSeatLocked()
			m.mu.Unlock()
			if !active {
				return
			}
			_ = m.collectTranscriptReplies(nil)
			m.mu.Lock()
			stillActive := !m.closed && m.hasAnyThinkingSeatLocked()
			m.mu.Unlock()
			if !stillActive {
				return
			}
		}
	}
}

// --- Homepage Overview & Tab/Session Roundtable Decoration ---

func roundtableOverviewStatusRank(status string) int {
	switch status {
	case roundtableStatusRunning:
		return 0
	case roundtableStatusConverging:
		return 1
	case roundtableStatusDone:
		return 2
	default:
		return 3
	}
}

// ListActiveOverviews returns all RUNNING/CONVERGING roundtables plus DONE roundtables finished
// within the last 10 minutes (pure in-memory scan under m.mu, zero disk I/O).
func (m *roundtableManager) ListActiveOverviews() []RoundtableOverview {
	if m == nil {
		return []RoundtableOverview{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	nowMs := m.now().UnixMilli()
	cutoff := nowMs - roundtableRecentDoneOverviewWindow.Milliseconds()
	out := make([]RoundtableOverview, 0)
	for _, rt := range m.items {
		if rt == nil {
			continue
		}
		include := isRoundtableActiveStatus(rt.Status) || (rt.Status == roundtableStatusDone && rt.UpdatedAtMs >= cutoff)
		if !include {
			continue
		}
		out = append(out, buildRoundtableOverview(rt))
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := roundtableOverviewStatusRank(out[i].Status), roundtableOverviewStatusRank(out[j].Status)
		if ri != rj {
			return ri < rj
		}
		if out[i].UpdatedAtMs != out[j].UpdatedAtMs {
			return out[i].UpdatedAtMs > out[j].UpdatedAtMs
		}
		return out[i].RoundtableID < out[j].RoundtableID
	})
	return out
}

func sortedActiveRoundtablesLocked(items map[string]*CollabRoundtable) []*CollabRoundtable {
	active := make([]*CollabRoundtable, 0)
	for _, rt := range items {
		if rt != nil && isRoundtableActiveStatus(rt.Status) {
			active = append(active, rt)
		}
	}
	// Deterministic primary selection: RUNNING > CONVERGING -> UpdatedAtMs desc -> RoundtableID asc.
	sort.Slice(active, func(i, j int) bool {
		ri, rj := roundtableOverviewStatusRank(active[i].Status), roundtableOverviewStatusRank(active[j].Status)
		if ri != rj {
			return ri < rj
		}
		if active[i].UpdatedAtMs != active[j].UpdatedAtMs {
			return active[i].UpdatedAtMs > active[j].UpdatedAtMs
		}
		return active[i].RoundtableID < active[j].RoundtableID
	})
	return active
}

func lookupSessionRoundtableStateFromActive(active []*CollabRoundtable, convID string, wtPID uint32) TabRoundtableState {
	cid := strings.TrimSpace(convID)
	if len(active) == 0 || (cid == "" && wtPID == 0) {
		return TabRoundtableState{}
	}
	var primary TabRoundtableState
	count := 0
	for _, rt := range active {
		for _, seat := range rt.Seats {
			if seat.HostHandle != "" {
				continue
			}
			matched := (wtPID > 0 && seat.WTPID > 0 && seat.WTPID == wtPID) ||
				(cid != "" && seat.ConversationID != "" && strings.EqualFold(strings.TrimSpace(seat.ConversationID), cid))
			if !matched {
				continue
			}
			count++
			if !primary.InRoundtable {
				primary = TabRoundtableState{
					InRoundtable:        true,
					ActiveRoundtableID:  rt.RoundtableID,
					RoundtableTopic:     rt.Topic,
					RoundtableRound:     rt.CurrentRound,
					RoundtableMaxRounds: rt.MaxRounds,
					RoundtablePhase:     rt.RoundPhase,
					RoundtableSeatState: seat.State,
				}
			}
			break
		}
	}
	if primary.InRoundtable {
		primary.ActiveRoundtableCount = count
	}
	return primary
}

func (m *roundtableManager) LookupSessionRoundtableState(convID string, wtPID uint32) TabRoundtableState {
	if m == nil {
		return TabRoundtableState{}
	}
	m.mu.Lock()
	active := sortedActiveRoundtablesLocked(m.items)
	st := lookupSessionRoundtableStateFromActive(active, convID, wtPID)
	m.mu.Unlock()
	return st
}

// decorateTabsWithRoundtableState injects deterministic active roundtable membership into tabs (zero I/O).
func clearTabRoundtableState(tab *AgyTabSummary) {
	tab.InRoundtable = false
	tab.ActiveRoundtableID = ""
	tab.ActiveRoundtableCount = 0
	tab.RoundtableTopic = ""
	tab.RoundtableRound = 0
	tab.RoundtableMaxRounds = 0
	tab.RoundtablePhase = ""
	tab.RoundtableSeatState = ""
}

func clearConvRoundtableState(conv *AgyConversationSummary) {
	conv.InRoundtable = false
	conv.ActiveRoundtableID = ""
	conv.ActiveRoundtableCount = 0
	conv.RoundtableTopic = ""
	conv.RoundtableRound = 0
	conv.RoundtableMaxRounds = 0
	conv.RoundtablePhase = ""
	conv.RoundtableSeatState = ""
}

func decorateTabsWithRoundtableState(tabs []AgyTabSummary, rtMgr *roundtableManager) {
	if len(tabs) == 0 {
		return
	}
	if rtMgr == nil {
		for i := range tabs {
			clearTabRoundtableState(&tabs[i])
		}
		return
	}
	rtMgr.mu.Lock()
	active := sortedActiveRoundtablesLocked(rtMgr.items)
	for i := range tabs {
		st := lookupSessionRoundtableStateFromActive(active, tabs[i].ConversationID, tabs[i].WTPID)
		if st.InRoundtable {
			tabs[i].InRoundtable = true
			tabs[i].ActiveRoundtableID = st.ActiveRoundtableID
			tabs[i].ActiveRoundtableCount = st.ActiveRoundtableCount
			tabs[i].RoundtableTopic = st.RoundtableTopic
			tabs[i].RoundtableRound = st.RoundtableRound
			tabs[i].RoundtableMaxRounds = st.RoundtableMaxRounds
			tabs[i].RoundtablePhase = st.RoundtablePhase
			tabs[i].RoundtableSeatState = st.RoundtableSeatState
		} else {
			clearTabRoundtableState(&tabs[i])
		}
	}
	rtMgr.mu.Unlock()
}

// decorateConvsWithRoundtableState injects deterministic active roundtable membership into conversations (zero I/O).
func decorateConvsWithRoundtableState(convs []AgyConversationSummary, rtMgr *roundtableManager) {
	if len(convs) == 0 {
		return
	}
	if rtMgr == nil {
		for i := range convs {
			clearConvRoundtableState(&convs[i])
		}
		return
	}
	rtMgr.mu.Lock()
	active := sortedActiveRoundtablesLocked(rtMgr.items)
	for i := range convs {
		st := lookupSessionRoundtableStateFromActive(active, convs[i].ConversationID, convs[i].BoundPID)
		if st.InRoundtable {
			convs[i].InRoundtable = true
			convs[i].ActiveRoundtableID = st.ActiveRoundtableID
			convs[i].ActiveRoundtableCount = st.ActiveRoundtableCount
			convs[i].RoundtableTopic = st.RoundtableTopic
			convs[i].RoundtableRound = st.RoundtableRound
			convs[i].RoundtableMaxRounds = st.RoundtableMaxRounds
			convs[i].RoundtablePhase = st.RoundtablePhase
			convs[i].RoundtableSeatState = st.RoundtableSeatState
		} else {
			clearConvRoundtableState(&convs[i])
		}
	}
	rtMgr.mu.Unlock()
}

// applyRoundtableStateToMap ALWAYS explicitly writes in_roundtable and active_roundtable_id
// (including false / "") so clients immediately clear top-bar pills when a roundtable ends.
func applyRoundtableStateToMap(dst map[string]any, st TabRoundtableState) {
	if dst == nil {
		return
	}
	dst["in_roundtable"] = st.InRoundtable
	dst["active_roundtable_id"] = st.ActiveRoundtableID
	if st.InRoundtable {
		dst["active_roundtable_count"] = st.ActiveRoundtableCount
		dst["roundtable_topic"] = st.RoundtableTopic
		dst["roundtable_round"] = st.RoundtableRound
		dst["roundtable_max_rounds"] = st.RoundtableMaxRounds
		dst["roundtable_phase"] = st.RoundtablePhase
		dst["roundtable_seat_state"] = st.RoundtableSeatState
	} else {
		dst["active_roundtable_count"] = 0
		dst["roundtable_topic"] = ""
		dst["roundtable_round"] = 0
		dst["roundtable_max_rounds"] = 0
		dst["roundtable_phase"] = ""
		dst["roundtable_seat_state"] = ""
	}
}

func tabRoundtableStateSig(st TabRoundtableState) string {
	if !st.InRoundtable {
		return "0"
	}
	return fmt.Sprintf("1:%s:%d:%d:%d:%s:%s",
		st.ActiveRoundtableID, st.ActiveRoundtableCount, st.RoundtableRound, st.RoundtableMaxRounds, st.RoundtablePhase, st.RoundtableSeatState)
}

// --- FCFS Single-Mic Speak Queue Engine ---

func findSeatIndexByID(seats []RoundtableSeat, seatID string) int {
	for i := range seats {
		if seats[i].SeatID == seatID {
			return i
		}
	}
	return -1
}

func countRepliedInRound(rt *CollabRoundtable, round int) int {
	if rt == nil {
		return 0
	}
	n := 0
	for _, msg := range rt.Messages {
		if msg.Round == round && (msg.Kind == "opinion" || msg.Kind == "rebuttal" || msg.Kind == "vote") {
			n++
		}
	}
	return n
}

func recalcSpeakQueuePositionsLocked(rt *CollabRoundtable) {
	if rt == nil {
		return
	}
	posByID := make(map[string]int, len(rt.SpeakQueue))
	for i, seatID := range rt.SpeakQueue {
		posByID[seatID] = i + 1
	}
	for i := range rt.Seats {
		if p, ok := posByID[rt.Seats[i].SeatID]; ok {
			rt.Seats[i].QueuePosition = p
		} else {
			rt.Seats[i].QueuePosition = 0
		}
	}
}

func (m *roundtableManager) clearSpeakTimerLocked(rtID string) {
	if m == nil {
		return
	}
	if m.speakTimers != nil {
		if t := m.speakTimers[rtID]; t != nil {
			t.Stop()
			delete(m.speakTimers, rtID)
		}
	}
	if m.speakTimerGen != nil {
		m.speakTimerGen[rtID]++
	}
}

type enqueueThoughtOutcome struct {
	Accepted      bool
	Changed       bool
	CommittedMsg  *RoundtableMessage
	Action        roundSettlementAction
	SettleMsg     *RoundtableMessage
	Round         int
	PersistSkipIx bool
}

// enqueueSeatThoughtLocked is the single idempotent intake gate for both collectTranscriptReplies
// and RecordSeatReply. It enforces 4-way deduplication (Messages, BufferedThought, SpeakQueue,
// ActiveSpeakerSeatID), queues the thought in FCFS order, and pumps the single-mic speaker.
// BaselineItems is NOT advanced here — only inside commitActiveSpeakerLocked after actual commit.
// Caller MUST hold m.mu.
func (m *roundtableManager) enqueueSeatThoughtLocked(
	rt *CollabRoundtable,
	seatIdx int,
	reqID string,
	rawContent string,
	totalItems int,
	allowQueued bool,
) enqueueThoughtOutcome {
	if rt == nil || rt.Status != roundtableStatusRunning || seatIdx < 0 || seatIdx >= len(rt.Seats) {
		return enqueueThoughtOutcome{}
	}
	seat := &rt.Seats[seatIdx]
	round := rt.CurrentRound

	// Gate 1: Already buffered/queued_to_speak/speaking/replied -> idempotent accept.
	if seat.BufferedThought != nil ||
		seat.State == roundtableSeatQueuedToSpeak ||
		seat.State == roundtableSeatSpeaking ||
		seat.State == roundtableSeatReplied {
		return enqueueThoughtOutcome{Accepted: true, Changed: false}
	}

	// Gate 2: Only thinking (or queued when allowQueued is true for fast direct peer reply) may enqueue.
	if seat.State != roundtableSeatThinking && !(allowQueued && seat.State == roundtableSeatQueued) {
		return enqueueThoughtOutcome{}
	}

	// Gate 3: 4-way idempotency check across Messages (opinion|rebuttal|vote), BufferedThought, SpeakQueue, ActiveSpeakerSeatID.
	for _, existing := range rt.Messages {
		if (existing.Kind == "opinion" || existing.Kind == "rebuttal" || existing.Kind == "vote") &&
			existing.Round == round && existing.SeatID == seat.SeatID &&
			existing.ReqID != "" && strings.EqualFold(existing.ReqID, reqID) {
			return enqueueThoughtOutcome{Accepted: true, Changed: false}
		}
	}
	if rt.ActiveSpeakerSeatID == seat.SeatID {
		return enqueueThoughtOutcome{Accepted: true, Changed: false}
	}
	for _, qid := range rt.SpeakQueue {
		if qid == seat.SeatID {
			return enqueueThoughtOutcome{Accepted: true, Changed: false}
		}
	}

	nowMs := m.now().UnixMilli()
	thinkDur := int64(0)
	if seat.ThinkingStartedAtMs > 0 && nowMs >= seat.ThinkingStartedAtMs {
		thinkDur = nowMs - seat.ThinkingStartedAtMs
	}

	kind := "opinion"
	if rt.RoundPhase == roundtablePhaseFormalVote {
		kind = "vote"
	} else if round > 1 {
		kind = "rebuttal"
	}

	cleanContent := sanitizeRoundtableContent(stripRoundtableProtocolNoise(rawContent))
	if cleanContent == "" {
		cleanContent = sanitizeRoundtableContent(rawContent)
	}

	var sections *RoundtableDebateSections
	var stances []RoundtableStance
	var finalThought string
	var votes []RoundtableVote

	switch kind {
	case "rebuttal":
		sections = extractDebateSections(cleanContent)
		stances, finalThought = extractRoundtableStancesAndFinalThought(cleanContent, rt.Seats)
		if sections == nil && (len(stances) > 0 || finalThought != "") {
			sections = synthesizeDebateSectionsFromStances(stances, finalThought)
		}
	case "vote":
		votes = extractRoundtableVotes(cleanContent, rt.VoteProposals, rt.Topic)
	}

	seat.BufferedThought = &RoundtableBufferedThought{
		ReqID:                reqID,
		Round:                round,
		Kind:                 kind,
		Content:              cleanContent,
		ThoughtCompletedAtMs: nowMs,
		ThinkingDurationMs:   thinkDur,
		PendingBaselineItems: totalItems,
		StructuredSections:   sections,
		Stances:              stances,
		FinalThought:         finalThought,
		Votes:                votes,
	}
	seat.ThoughtCompletedAtMs = nowMs
	seat.ThinkingDurationMs = thinkDur
	seat.State = roundtableSeatQueuedToSpeak
	seat.ErrorReason = ""

	// Insert into SpeakQueue in FCFS order: ThoughtCompletedAtMs asc, tie-break SeatID asc.
	rt.SpeakQueue = append(rt.SpeakQueue, seat.SeatID)
	sort.SliceStable(rt.SpeakQueue, func(i, j int) bool {
		si := findSeatIndexByID(rt.Seats, rt.SpeakQueue[i])
		sj := findSeatIndexByID(rt.Seats, rt.SpeakQueue[j])
		if si < 0 || sj < 0 {
			return rt.SpeakQueue[i] < rt.SpeakQueue[j]
		}
		ti, tj := rt.Seats[si].ThoughtCompletedAtMs, rt.Seats[sj].ThoughtCompletedAtMs
		if ti != tj {
			return ti < tj
		}
		return rt.Seats[si].SeatID < rt.Seats[sj].SeatID
	})
	recalcSpeakQueuePositionsLocked(rt)
	rt.EventSeq++
	rt.UpdatedAtMs = nowMs

	// Pump the single-mic arbitrator (commits synchronously when SpeakPacingMs <= 0).
	committedMsg, action, settleMsg := m.pumpSpeakQueueLocked(rt)
	skipIdx := committedMsg == nil && settleMsg == nil
	return enqueueThoughtOutcome{
		Accepted:      true,
		Changed:       true,
		CommittedMsg:  committedMsg,
		Action:        action,
		SettleMsg:     settleMsg,
		Round:         round,
		PersistSkipIx: skipIdx,
	}
}

// pumpSpeakQueueLocked enforces the single-mic invariant: at most 1 seat in `speaking` at any time.
// Caller MUST hold m.mu.
func (m *roundtableManager) pumpSpeakQueueLocked(rt *CollabRoundtable) (*RoundtableMessage, roundSettlementAction, *RoundtableMessage) {
	if m == nil || rt == nil || m.closed || rt.Status != roundtableStatusRunning {
		return nil, settleNone, nil
	}
	if rt.ActiveSpeakerSeatID != "" || len(rt.SpeakQueue) == 0 {
		return nil, settleNone, nil
	}

	var lastCommitted *RoundtableMessage
	for rt.Status == roundtableStatusRunning && rt.ActiveSpeakerSeatID == "" && len(rt.SpeakQueue) > 0 {
		nextSeatID := rt.SpeakQueue[0]
		rt.SpeakQueue = rt.SpeakQueue[1:]
		idx := findSeatIndexByID(rt.Seats, nextSeatID)
		if idx < 0 || rt.Seats[idx].BufferedThought == nil {
			recalcSpeakQueuePositionsLocked(rt)
			continue
		}
		nowMs := m.now().UnixMilli()
		rt.ActiveSpeakerSeatID = nextSeatID
		rt.Seats[idx].State = roundtableSeatSpeaking
		rt.Seats[idx].QueuePosition = 0
		rt.Seats[idx].SpeakOrder = countRepliedInRound(rt, rt.CurrentRound) + 1
		recalcSpeakQueuePositionsLocked(rt)
		rt.EventSeq++
		rt.UpdatedAtMs = nowMs

		if rt.SpeakPacingMs <= 0 {
			msg, action, settleMsg := m.commitActiveSpeakerLocked(rt, rt.CurrentRound, nextSeatID)
			if msg != nil {
				lastCommitted = msg
			}
			if action != settleNone || settleMsg != nil {
				return lastCommitted, action, settleMsg
			}
			continue
		}

		// Schedule paced async commit guarded by speakTimerGen token.
		rtID := rt.RoundtableID
		round := rt.CurrentRound
		if m.speakTimers == nil {
			m.speakTimers = make(map[string]*time.Timer)
		}
		if m.speakTimerGen == nil {
			m.speakTimerGen = make(map[string]uint64)
		}
		if prev := m.speakTimers[rtID]; prev != nil {
			prev.Stop()
		}
		m.speakTimerGen[rtID]++
		gen := m.speakTimerGen[rtID]
		pacing := time.Duration(rt.SpeakPacingMs) * time.Millisecond
		m.speakTimers[rtID] = time.AfterFunc(pacing, func() {
			m.onSpeakTimer(rtID, round, nextSeatID, gen)
		})
		return lastCommitted, settleNone, nil
	}

	return lastCommitted, settleNone, nil
}

// commitActiveSpeakerLocked publishes the currently speaking seat's BufferedThought to rt.Messages,
// advances BaselineItems ONLY here, releases the mic, pumps the next speaker, or settles the round.
// Caller MUST hold m.mu.
func (m *roundtableManager) commitActiveSpeakerLocked(rt *CollabRoundtable, round int, seatID string) (*RoundtableMessage, roundSettlementAction, *RoundtableMessage) {
	if rt == nil || rt.Status != roundtableStatusRunning || rt.CurrentRound != round || rt.ActiveSpeakerSeatID != seatID {
		return nil, settleNone, nil
	}
	idx := findSeatIndexByID(rt.Seats, seatID)
	if idx < 0 {
		rt.ActiveSpeakerSeatID = ""
		return nil, settleNone, nil
	}
	bt := rt.Seats[idx].BufferedThought
	if bt == nil {
		rt.ActiveSpeakerSeatID = ""
		return nil, settleNone, nil
	}

	nowMs := m.now().UnixMilli()
	speakOrder := countRepliedInRound(rt, round) + 1
	msg := RoundtableMessage{
		MsgID:                fmt.Sprintf("m_%03d", len(rt.Messages)+1),
		Round:                round,
		SeatID:               rt.Seats[idx].SeatID,
		Alias:                rt.Seats[idx].Alias,
		RoleBadge:            rt.Seats[idx].RoleBadge,
		ColorSlot:            rt.Seats[idx].ColorSlot,
		Kind:                 bt.Kind,
		Content:              bt.Content,
		ReqID:                bt.ReqID,
		CreatedAtMs:          nowMs,
		SpeakOrder:           speakOrder,
		ThoughtCompletedAtMs: bt.ThoughtCompletedAtMs,
		SpokenAtMs:           nowMs,
		ThinkingDurationMs:   bt.ThinkingDurationMs,
		StructuredSections:   cloneDebateSections(bt.StructuredSections),
		Stances:              append([]RoundtableStance(nil), bt.Stances...),
		FinalThought:         bt.FinalThought,
		FinalView:            bt.FinalThought,
		Votes:                append([]RoundtableVote(nil), bt.Votes...),
	}
	rt.Messages = append(rt.Messages, msg)
	rt.Seats[idx].State = roundtableSeatReplied
	rt.Seats[idx].ErrorReason = ""
	rt.Seats[idx].ReplyCount++
	rt.Seats[idx].SpokenAtMs = nowMs
	rt.Seats[idx].SpeakOrder = speakOrder
	rt.Seats[idx].QueuePosition = 0
	// Advance BaselineItems ONLY on actual commit so restart before commit never loses a reply!
	if bt.PendingBaselineItems > rt.Seats[idx].BaselineItems {
		rt.Seats[idx].BaselineItems = bt.PendingBaselineItems
	}
	rt.Seats[idx].BufferedThought = nil
	rt.ActiveSpeakerSeatID = ""
	rt.EventSeq++
	rt.UpdatedAtMs = nowMs

	cpMsg := cloneRoundtableMessage(msg)

	if len(rt.SpeakQueue) > 0 {
		// Re-pump next speaker (only if SpeakPacingMs > 0; if <= 0 outer loop handles it).
		if rt.SpeakPacingMs > 0 {
			_, _, _ = m.pumpSpeakQueueLocked(rt)
		}
		return &cpMsg, settleNone, nil
	}

	// Queue empty & mic released -> evaluate round settlement!
	action, settleMsg, _ := m.evaluateRoundSettlementLocked(rt)
	return &cpMsg, action, settleMsg
}

func (m *roundtableManager) onSpeakTimer(rtID string, round int, seatID string, gen uint64) {
	if m == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[roundtable] recovered panic in speak timer(%s): %v", rtID, r)
		}
	}()

	m.mu.Lock()
	if m.closed || m.speakTimerGen[rtID] != gen {
		m.mu.Unlock()
		return
	}
	delete(m.speakTimers, rtID)
	rt := m.items[rtID]
	if rt == nil || rt.Status != roundtableStatusRunning || rt.CurrentRound != round || rt.ActiveSpeakerSeatID != seatID {
		m.mu.Unlock()
		return
	}
	msg, action, settleMsg := m.commitActiveSpeakerLocked(rt, round, seatID)
	snap := cloneRoundtable(rt)
	curRound := rt.CurrentRound
	m.mu.Unlock()

	if msg == nil && settleMsg == nil {
		return
	}
	m.persistOne(rtID, false)
	emitMsg := msg
	if settleMsg != nil {
		emitMsg = settleMsg
	}
	m.emitUpdate(snap, emitMsg, seatID)

	switch action {
	case settleAutoAdvance:
		if advSnap, ok := m.tryAutoAdvance(rtID, curRound); ok && advSnap != nil {
			m.emitUpdate(advSnap, nil, "")
		}
	case settleAutoConverge:
		m.triggerAutoConvergeAsync(rtID)
	}
}

func (m *roundtableManager) resumeSpeakQueueAfterLoad(rtID string) {
	if m == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[roundtable] recovered panic in resumeSpeakQueueAfterLoad(%s): %v", rtID, r)
		}
	}()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	rt := m.items[rtID]
	if rt == nil || rt.Status != roundtableStatusRunning || len(rt.SpeakQueue) == 0 || rt.ActiveSpeakerSeatID != "" {
		m.mu.Unlock()
		return
	}
	msg, action, settleMsg := m.pumpSpeakQueueLocked(rt)
	snap := cloneRoundtable(rt)
	curRound := rt.CurrentRound
	m.mu.Unlock()

	m.persistOne(rtID, msg == nil && settleMsg == nil)
	emitMsg := msg
	if settleMsg != nil {
		emitMsg = settleMsg
	}
	m.emitUpdate(snap, emitMsg, "")
	switch action {
	case settleAutoAdvance:
		if advSnap, ok := m.tryAutoAdvance(rtID, curRound); ok && advSnap != nil {
			m.emitUpdate(advSnap, nil, "")
		}
	case settleAutoConverge:
		m.triggerAutoConvergeAsync(rtID)
	}
}

// flushBufferedThoughtsLocked immediately commits all already-finished thoughts (active speaker
// first, then SpeakQueue in FCFS order, plus any orphaned buffered seats) before Converge or TTL
// expiry so zero completed thoughts are ever lost and no terminal state leaves seats in speaking/queued_to_speak.
// Caller MUST hold m.mu.
func (m *roundtableManager) flushBufferedThoughtsLocked(rt *CollabRoundtable) int {
	if rt == nil {
		return 0
	}
	m.clearSpeakTimerLocked(rt.RoundtableID)
	order := make([]string, 0, len(rt.SpeakQueue)+1)
	seen := make(map[string]bool)
	if rt.ActiveSpeakerSeatID != "" {
		order = append(order, rt.ActiveSpeakerSeatID)
		seen[rt.ActiveSpeakerSeatID] = true
	}
	for _, id := range rt.SpeakQueue {
		if !seen[id] {
			order = append(order, id)
			seen[id] = true
		}
	}
	for _, s := range rt.Seats {
		if s.BufferedThought != nil && !seen[s.SeatID] {
			order = append(order, s.SeatID)
			seen[s.SeatID] = true
		}
	}

	flushed := 0
	nowMs := m.now().UnixMilli()
	for _, seatID := range order {
		idx := findSeatIndexByID(rt.Seats, seatID)
		if idx < 0 || rt.Seats[idx].BufferedThought == nil {
			continue
		}
		bt := rt.Seats[idx].BufferedThought
		speakOrder := countRepliedInRound(rt, bt.Round) + 1
		msg := RoundtableMessage{
			MsgID:                fmt.Sprintf("m_%03d", len(rt.Messages)+1),
			Round:                bt.Round,
			SeatID:               rt.Seats[idx].SeatID,
			Alias:                rt.Seats[idx].Alias,
			RoleBadge:            rt.Seats[idx].RoleBadge,
			ColorSlot:            rt.Seats[idx].ColorSlot,
			Kind:                 bt.Kind,
			Content:              bt.Content,
			ReqID:                bt.ReqID,
			CreatedAtMs:          nowMs,
			SpeakOrder:           speakOrder,
			ThoughtCompletedAtMs: bt.ThoughtCompletedAtMs,
			SpokenAtMs:           nowMs,
			ThinkingDurationMs:   bt.ThinkingDurationMs,
			StructuredSections:   cloneDebateSections(bt.StructuredSections),
			Stances:              append([]RoundtableStance(nil), bt.Stances...),
			FinalThought:         bt.FinalThought,
			FinalView:            bt.FinalThought,
			Votes:                append([]RoundtableVote(nil), bt.Votes...),
		}
		rt.Messages = append(rt.Messages, msg)
		rt.Seats[idx].State = roundtableSeatReplied
		rt.Seats[idx].ErrorReason = ""
		rt.Seats[idx].ReplyCount++
		rt.Seats[idx].SpokenAtMs = nowMs
		rt.Seats[idx].SpeakOrder = speakOrder
		rt.Seats[idx].QueuePosition = 0
		if bt.PendingBaselineItems > rt.Seats[idx].BaselineItems {
			rt.Seats[idx].BaselineItems = bt.PendingBaselineItems
		}
		rt.Seats[idx].BufferedThought = nil
		flushed++
	}
	rt.ActiveSpeakerSeatID = ""
	rt.SpeakQueue = []string{}
	for i := range rt.Seats {
		rt.Seats[i].QueuePosition = 0
		rt.Seats[i].BufferedThought = nil
	}
	if flushed > 0 {
		rt.EventSeq++
		rt.UpdatedAtMs = nowMs
	}
	return flushed
}

// --- R2 Stance & Final Thought Parsing ---

var (
	rtFinalThoughtHeadingRe = regexp.MustCompile(`^(?:(?:[-*•·]+|\d+[.)、])\s+)?(?:#{1,4}\s*|\*\*)?(?:【\s*(?:我的最终想法|最终想法|最终观点|最终立场|最终结论|最终建议|补充与最终建议)\s*】\s*[：:]?|(?:我的最终想法|最终想法|最终观点|最终立场)\s*[：:])(?:\*\*)?\s*(.*)$`)
	rtStanceLineRe          = regexp.MustCompile(`^(?:(?:[-*•·]+|\d+[.)、])\s+)?(?:\*\*)?(?:对\s*)?(不同意|不支持|不赞成|不赞同|不认同|不通过|不采纳|反驳|反对|质疑|否决|拒绝|有条件(?:同意|支持|赞成|通过)?|保留意见|保留|中立|弃权|(?:毫无保留|无保留|不保留)(?:意见)?[，,\s]*(?:支持|认同|赞成|赞同|同意|通过|采纳)|支持|认同|赞成|赞同|同意|通过|采纳)\s*(?:@([^\s：:，,。;；(（]+))?(?:\*\*)?\s*[：:，,\-—]?\s*(.*)$`)
	rtTargetFirstStanceRe   = regexp.MustCompile(`^(?:(?:[-*•·]+|\d+[.)、])\s+)?(?:\*\*)?(?:对\s*)?@([^\s：:，,。;；(（]+)(?:\*\*)?\s*[：:，,\-—]?\s*(不同意|不支持|不赞成|不赞同|不认同|不通过|不采纳|反驳|反对|质疑|否决|拒绝|有条件(?:同意|支持|赞成|通过)?|保留意见|保留|中立|弃权|(?:毫无保留|无保留|不保留)(?:意见)?[，,\s]*(?:支持|认同|赞成|赞同|同意|通过|采纳)|支持|认同|赞成|赞同|同意|通过|采纳)\s*[：:，,\-—]?\s*(.*)$`)
)

func hasNegativeStanceKeyword(s string) bool {
	if s == "" {
		return false
	}
	for _, kw := range []string{
		"不同意", "不赞成", "不赞同", "不支持", "不认同", "不通过", "不采纳",
		"反对", "反驳", "质疑", "否决", "拒绝",
		"disagree", "disapprove", "oppose", "reject", "against",
		"not agree", "do not agree", "don't agree",
		"not support", "do not support", "don't support",
		"not approve", "do not approve", "don't approve",
	} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return s == "no"
}

func hasReserveStanceKeyword(s string) bool {
	if s == "" {
		return false
	}
	if strings.Contains(s, "保留") &&
		!strings.Contains(s, "不保留") &&
		!strings.Contains(s, "无保留") {
		return true
	}
	for _, kw := range []string{"弃权", "中立", "有条件", "reserve", "abstain", "neutral", "conditional"} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

func normalizeStancePosition(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case hasNegativeStanceKeyword(s):
		return "oppose"
	case hasReserveStanceKeyword(s):
		return "reserve"
	case strings.Contains(s, "支持"), strings.Contains(s, "认同"), strings.Contains(s, "赞成"), strings.Contains(s, "赞同"), strings.Contains(s, "同意"), strings.Contains(s, "通过"), strings.Contains(s, "采纳"), s == "support", s == "agree", s == "approve", s == "yes":
		return "support"
	default:
		return ""
	}
}

func resolveMentionedSeatAlias(rawTarget string, seats []RoundtableSeat) string {
	norm := strings.TrimPrefix(strings.TrimSpace(rawTarget), "@")
	if norm == "" {
		return ""
	}
	for _, s := range seats {
		if strings.EqualFold(s.Alias, norm) || strings.EqualFold(s.SeatID, norm) || strings.EqualFold(s.RoleBadge, norm) {
			return "@" + s.Alias
		}
	}
	return "@" + norm
}

func extractRoundtableStancesAndFinalThought(content string, seats []RoundtableSeat) ([]RoundtableStance, string) {
	norm := strings.ReplaceAll(strings.TrimSpace(content), "\r\n", "\n")
	if norm == "" {
		return nil, ""
	}
	lines := strings.Split(norm, "\n")
	var stances []RoundtableStance
	var finalLines []string
	inFinal := false
	inSection := "" // "support" | "oppose" | "reserve" | ""

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if m := rtFinalThoughtHeadingRe.FindStringSubmatch(line); len(m) == 2 {
			inFinal = true
			inSection = ""
			if rest := cleanDebateLineItem(m[1]); rest != "" {
				finalLines = append(finalLines, rest)
			}
			continue
		}
		if debateSectionAgreeRe.MatchString(line) {
			inFinal = false
			inSection = "support"
			if m := debateSectionAgreeRe.FindStringSubmatch(line); len(m) == 2 {
				rest := cleanDebateLineItem(m[1])
				if rest != "" {
					if at := atSeatMentionRe.FindStringSubmatch(rest); len(at) == 2 {
						stances = append(stances, RoundtableStance{
							TargetSeat: resolveMentionedSeatAlias(at[1], seats),
							Position:   "support",
							Reason:     rest,
						})
					}
				}
			}
			continue
		}
		if debateSectionDisagreeRe.MatchString(line) {
			inFinal = false
			inSection = "oppose"
			if m := debateSectionDisagreeRe.FindStringSubmatch(line); len(m) == 2 {
				rest := cleanDebateLineItem(m[1])
				if rest != "" {
					if at := atSeatMentionRe.FindStringSubmatch(rest); len(at) == 2 {
						stances = append(stances, RoundtableStance{
							TargetSeat: resolveMentionedSeatAlias(at[1], seats),
							Position:   "oppose",
							Reason:     rest,
						})
					}
				}
			}
			continue
		}
		if strings.HasPrefix(line, "【") && strings.Contains(line, "】") {
			inFinal = false
			if strings.Contains(line, "表态") || strings.Contains(line, "互评") {
				inSection = ""
				continue
			}
		}

		if inFinal {
			if item := cleanDebateLineItem(line); item != "" {
				finalLines = append(finalLines, item)
			}
			continue
		}

		if m := rtTargetFirstStanceRe.FindStringSubmatch(line); len(m) == 4 {
			pos := normalizeStancePosition(m[2])
			if pos != "" {
				stances = append(stances, RoundtableStance{
					TargetSeat: resolveMentionedSeatAlias(m[1], seats),
					Position:   pos,
					Reason:     strings.TrimSpace(m[3]),
				})
				continue
			}
		}
		if m := rtStanceLineRe.FindStringSubmatch(line); len(m) == 4 {
			pos := normalizeStancePosition(m[1])
			target := strings.TrimSpace(m[2])
			reason := strings.TrimSpace(m[3])
			if target == "" {
				if at := atSeatMentionRe.FindStringSubmatch(reason); len(at) == 2 {
					target = at[1]
				}
			}
			if pos != "" && (target != "" || reason != "") {
				tAlias := ""
				if target != "" {
					tAlias = resolveMentionedSeatAlias(target, seats)
				}
				stances = append(stances, RoundtableStance{
					TargetSeat: tAlias,
					Position:   pos,
					Reason:     reason,
				})
				continue
			}
		}
		if inSection != "" {
			if at := atSeatMentionRe.FindStringSubmatch(line); len(at) == 2 {
				stances = append(stances, RoundtableStance{
					TargetSeat: resolveMentionedSeatAlias(at[1], seats),
					Position:   inSection,
					Reason:     cleanDebateLineItem(line),
				})
			}
		}
	}

	finalThought := strings.TrimSpace(strings.Join(finalLines, " "))
	if len(stances) > 12 {
		stances = stances[:12]
	}
	return stances, truncateUTF8Bytes(finalThought, 1024)
}

func synthesizeDebateSectionsFromStances(stances []RoundtableStance, finalThought string) *RoundtableDebateSections {
	sec := &RoundtableDebateSections{}
	for _, st := range stances {
		entry := strings.TrimSpace(st.TargetSeat + " " + st.Reason)
		if entry == "" {
			continue
		}
		switch st.Position {
		case "support":
			sec.Agrees = append(sec.Agrees, entry)
		case "oppose", "reserve":
			sec.Disagrees = append(sec.Disagrees, entry)
		}
	}
	if finalThought != "" {
		sec.Additions = append(sec.Additions, finalThought)
	}
	if len(sec.Agrees) == 0 && len(sec.Disagrees) == 0 && len(sec.Additions) == 0 {
		return nil
	}
	return sec
}

// --- R2 -> R3 Single-Flight Proposal Extraction (`preparing_vote`) ---

func buildRuleVoteProposals(rt *CollabRoundtable) []RoundtableVoteProposal {
	proposals := make([]RoundtableVoteProposal, 0, 5)
	seen := make(map[string]bool)
	addProposal := func(title, summary string) {
		title = strings.TrimSpace(strings.ReplaceAll(stripRoundtableProtocolNoise(title), "\n", " "))
		title = truncateRunes(title, 64)
		if title == "" {
			return
		}
		key := strings.ToLower(title)
		if seen[key] || len(proposals) >= 5 {
			return
		}
		seen[key] = true
		proposals = append(proposals, RoundtableVoteProposal{
			ProposalID: fmt.Sprintf("P%d", len(proposals)+1),
			Title:      title,
			Summary:    truncateRunes(strings.TrimSpace(summary), 160),
		})
	}

	if rt != nil {
		// Priority 1: R2 final thoughts / additions from each seat.
		for _, msg := range rt.Messages {
			if msg.Round == 2 && msg.Kind == "rebuttal" {
				if strings.TrimSpace(msg.FinalThought) != "" {
					addProposal(fmt.Sprintf("采纳 @%s 的最终方案：%s", msg.Alias, truncateRunes(msg.FinalThought, 42)), msg.FinalThought)
				} else if msg.StructuredSections != nil && len(msg.StructuredSections.Additions) > 0 {
					addProposal(fmt.Sprintf("采纳 @%s 建议：%s", msg.Alias, truncateRunes(msg.StructuredSections.Additions[0], 42)), msg.StructuredSections.Additions[0])
				}
			}
		}
		// Priority 2: R2 explicit oppositions / disputes that need a vote.
		for _, msg := range rt.Messages {
			if msg.Round == 2 && msg.Kind == "rebuttal" {
				for _, st := range msg.Stances {
					if (st.Position == "oppose" || st.Position == "reserve") && strings.TrimSpace(st.Reason) != "" {
						addProposal(fmt.Sprintf("处理分歧（@%s → %s）：%s", msg.Alias, st.TargetSeat, truncateRunes(st.Reason, 34)), st.Reason)
					}
				}
			}
		}
		// Priority 3: R1 distinct viewpoints if still < 2 proposals.
		if len(proposals) < 2 {
			for _, msg := range rt.Messages {
				if msg.Round == 1 && msg.Kind == "opinion" {
					excerpt := summarizeSeatMessageFallback(msg.Content, 44)
					if excerpt != "" {
						addProposal(fmt.Sprintf("采纳 @%s 核心方案：%s", msg.Alias, excerpt), excerpt)
					}
				}
			}
		}
		// Guarantee at least 2 concrete proposals when topic exists.
		if len(proposals) == 0 && strings.TrimSpace(rt.Topic) != "" {
			addProposal("按当前讨论共识落地「"+truncateRunes(rt.Topic, 36)+"」", rt.Topic)
		}
		if len(proposals) == 1 {
			addProposal("保留分歧风险点并补齐灰度/回滚预案后再推进", "针对未完全消除的保留意见补充保护措施")
		}
	}
	return proposals
}

func parseVoteProposalsJSON(rawOut string) ([]RoundtableVoteProposal, bool) {
	trimmed := strings.TrimSpace(rawOut)
	if trimmed == "" {
		return nil, false
	}
	tryParse := func(s string) ([]RoundtableVoteProposal, bool) {
		s = strings.TrimSpace(s)
		start := strings.IndexAny(s, "{[")
		if start < 0 {
			return nil, false
		}
		sub := s[start:]
		var wrapped struct {
			Proposals []RoundtableVoteProposal `json:"proposals"`
		}
		if err := json.Unmarshal([]byte(sub), &wrapped); err == nil && len(wrapped.Proposals) > 0 {
			return normalizeExtractedProposals(wrapped.Proposals)
		}
		var arr []RoundtableVoteProposal
		if err := json.Unmarshal([]byte(sub), &arr); err == nil && len(arr) > 0 {
			return normalizeExtractedProposals(arr)
		}
		// Try trimmed to last '}' or ']'
		if end := strings.LastIndexAny(sub, "}]"); end > 0 {
			sub2 := sub[:end+1]
			if err := json.Unmarshal([]byte(sub2), &wrapped); err == nil && len(wrapped.Proposals) > 0 {
				return normalizeExtractedProposals(wrapped.Proposals)
			}
			if err := json.Unmarshal([]byte(sub2), &arr); err == nil && len(arr) > 0 {
				return normalizeExtractedProposals(arr)
			}
		}
		return nil, false
	}
	for _, m := range codeFenceStripRe.FindAllStringSubmatch(trimmed, -1) {
		if len(m) == 2 {
			if props, ok := tryParse(m[1]); ok {
				return props, true
			}
		}
	}
	return tryParse(trimmed)
}

func normalizeExtractedProposals(in []RoundtableVoteProposal) ([]RoundtableVoteProposal, bool) {
	out := make([]RoundtableVoteProposal, 0, 5)
	seen := make(map[string]bool)
	for _, p := range in {
		title := truncateRunes(strings.TrimSpace(stripRoundtableProtocolNoise(p.Title)), 72)
		if title == "" {
			continue
		}
		key := strings.ToLower(title)
		if seen[key] {
			continue
		}
		seen[key] = true
		pid := strings.TrimSpace(p.ProposalID)
		if pid == "" {
			pid = fmt.Sprintf("P%d", len(out)+1)
		}
		out = append(out, RoundtableVoteProposal{
			ProposalID: pid,
			Title:      title,
			Summary:    truncateRunes(strings.TrimSpace(stripRoundtableProtocolNoise(p.Summary)), 180),
		})
		if len(out) >= 5 {
			break
		}
	}
	if len(out) < 2 {
		return nil, false
	}
	return out, true
}

func (m *roundtableManager) defaultExtractVoteProposals(ctx context.Context, rt *CollabRoundtable) []RoundtableVoteProposal {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := loadVoiceConfig(VoiceCLIFlags{}, os.Getenv)
	if err == nil && strings.TrimSpace(cfg.APIBase) != "" && strings.TrimSpace(cfg.Model) != "" {
		var sb strings.Builder
		fmt.Fprintf(&sb, "议题: %s\n", sanitizeRoundtableContent(rt.Topic))
		for _, msg := range rt.Messages {
			if msg.Round == 2 && msg.Kind == "rebuttal" {
				if msg.FinalThought != "" {
					fmt.Fprintf(&sb, "- @%s 最终想法: %s\n", msg.Alias, msg.FinalThought)
				} else {
					fmt.Fprintf(&sb, "- @%s: %s\n", msg.Alias, summarizeSeatMessageFallback(msg.Content, 240))
				}
			}
		}
		if sb.Len() < 80 {
			for _, msg := range rt.Messages {
				if msg.Round == 1 && msg.Kind == "opinion" {
					fmt.Fprintf(&sb, "- @%s(R1): %s\n", msg.Alias, summarizeSeatMessageFallback(msg.Content, 200))
				}
			}
		}
		sysPrompt := `你是多模型圆桌议案提炼器。请从第 1~2 轮讨论中提炼 2~5 项清晰、可表决（赞成/反对/保留）的具体议案。
严格仅输出 JSON（不要附解释文字）：
{"proposals":[{"proposal_id":"P1","title":"简洁议案标题","summary":"一句话说明"}]}`
		msgs := []voiceMessage{
			{Role: "system", Content: sysPrompt},
			{Role: "user", Content: truncateUTF8Bytes(sb.String(), 6*1024)},
		}
		propCtx, cancel := context.WithTimeout(ctx, roundtableProposalExtractTimeout)
		vc := newVoiceConciergeManager(cfg, nil, nil)
		vc.SetBlockedLoopbackPorts(collectBlockedLoopbackPortsForRoundtable(filepath.Dir(m.path))...)
		if vc.httpClient != nil {
			defer vc.httpClient.CloseIdleConnections()
		}
		rawOut, callErr := vc.callUpstreamTextOnlyWithOpts(propCtx, cfg, msgs, 600, 0.1)
		cancel()
		if callErr == nil {
			if props, ok := parseVoteProposalsJSON(rawOut); ok {
				return props
			}
		}
	}
	return buildRuleVoteProposals(rt)
}

// prepareVoteAndAdvanceToR3 executes the single-flight `preparing_vote` R2 -> R3 transition.
// When syncWait is true (manual POST /next), blocks until R3 fan-out finishes and returns the R3 snapshot.
// When syncWait is false (auto-advance), immediately sets `preparing_vote` and finishes asynchronously.
func (m *roundtableManager) prepareVoteAndAdvanceToR3(ctx context.Context, rtID string, syncWait bool) (*CollabRoundtable, bool, int, string, string) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, false, http.StatusConflict, "closed", "圆桌服务已关闭"
	}
	rt := m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, false, http.StatusNotFound, "not_found", "未找到指定圆桌会话"
	}
	if rt.Status != roundtableStatusRunning {
		st := rt.Status
		m.mu.Unlock()
		return nil, false, http.StatusConflict, "invalid_state", fmt.Sprintf("当前圆桌状态为 %s，无法进入第 3 轮投票", st)
	}
	if rt.RoundPhase == roundtablePhasePreparingVote {
		m.mu.Unlock()
		return nil, false, http.StatusConflict, "proposal_preparing", "正在提炼第 3 轮投票议案，请稍候"
	}
	if rt.CurrentRound != 2 || rt.CurrentRound >= rt.MaxRounds {
		m.mu.Unlock()
		return nil, false, http.StatusConflict, "invalid_state", "当前轮次不满足进入第 3 轮投票的条件"
	}

	if m.advancingGen == nil {
		m.advancingGen = make(map[string]uint64)
	}
	// P1-2: Flush any completed thoughts sitting in speaking/queued_to_speak before snapshotting for R3 proposal extraction.
	m.flushBufferedThoughtsLocked(rt)
	m.advancingGen[rtID]++
	gen := m.advancingGen[rtID]

	// Bind a cancellable child context to m.roundContexts[rtID] so Stop/Converge cancels extraction immediately.
	if m.roundContexts == nil {
		m.roundContexts = make(map[string]context.Context)
	}
	if m.roundCancels == nil {
		m.roundCancels = make(map[string]context.CancelFunc)
	}
	parentCtx := m.roundContexts[rtID]
	if parentCtx == nil || parentCtx.Err() != nil {
		m.cancelRoundContextLocked(rtID)
		var parentCancel context.CancelFunc
		parentCtx, parentCancel = context.WithCancel(context.Background())
		m.roundContexts[rtID] = parentCtx
		m.roundCancels[rtID] = parentCancel
	}
	prepCtx, prepCancel := context.WithCancel(parentCtx)
	if ctx != nil && ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				prepCancel()
			case <-prepCtx.Done():
			}
		}()
	}

	nowMs := m.now().UnixMilli()
	rt.RoundPhase = roundtablePhasePreparingVote
	rt.EventSeq++
	rt.UpdatedAtMs = nowMs
	snapPrep := cloneRoundtable(rt)
	seatsCopy := append([]RoundtableSeat(nil), rt.Seats...)
	extractFn := m.extractVoteProposalsFn
	if extractFn == nil {
		extractFn = m.defaultExtractVoteProposals
	}
	// P0-1: Register bgWG.Add(1) while STILL holding m.mu (after m.closed guard) so Close() calling
	// bgWG.Wait() after setting m.closed=true can NEVER race with Add(1)!
	if !syncWait {
		m.bgWG.Add(1)
	}
	m.mu.Unlock()

	m.persistOne(rtID, false)
	m.emitUpdate(snapPrep, nil, "")

	finish := func() (*CollabRoundtable, bool) {
		defer prepCancel()
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[roundtable] recovered panic in prepareVoteAndAdvanceToR3(%s): %v", rtID, r)
				var rollbackSnap *CollabRoundtable
				m.mu.Lock()
				cur := m.items[rtID]
				if !m.closed && cur != nil && cur.Status == roundtableStatusRunning &&
					cur.RoundPhase == roundtablePhasePreparingVote && cur.CurrentRound == 2 &&
					m.advancingGen[rtID] == gen {
					cur.RoundPhase = roundtablePhaseCrossDebate
					m.advancingGen[rtID]++
					cur.EventSeq++
					cur.UpdatedAtMs = m.now().UnixMilli()
					rollbackSnap = cloneRoundtable(cur)
				}
				m.mu.Unlock()
				if rollbackSnap != nil {
					m.persistOne(rtID, false)
					m.emitUpdate(rollbackSnap, nil, "")
				}
			}
		}()
		baselines := m.snapshotBaselinesOutsideLock(seatsCopy)
		proposals := extractFn(prepCtx, snapPrep)
		if len(proposals) == 0 {
			proposals = buildRuleVoteProposals(snapPrep)
		}

		m.mu.Lock()
		cur := m.items[rtID]
		// Strict anti-zombie & single-flight generation gate!
		if m.closed || cur == nil || cur.Status != roundtableStatusRunning ||
			cur.RoundPhase != roundtablePhasePreparingVote || cur.CurrentRound != 2 ||
			m.advancingGen[rtID] != gen {
			m.mu.Unlock()
			return nil, false
		}
		cur.VoteProposals = proposals
		cur.EventSeq++
		m.fanOutRoundLocked(context.Background(), cur, 3, roundtablePhaseFormalVote, 2, "", nil, baselines)
		r3Snap := cloneRoundtable(cur)
		m.mu.Unlock()

		m.persistOne(rtID, false)
		m.emitUpdate(r3Snap, nil, "")
		return r3Snap, true
	}

	if syncWait {
		r3Snap, ok := finish()
		if !ok {
			return nil, false, http.StatusConflict, "invalid_state", "圆桌在准备投票期间状态已变更"
		}
		return r3Snap, true, http.StatusOK, "", ""
	}

	go func() {
		defer m.bgWG.Done()
		_, _ = finish()
	}()
	return snapPrep, true, http.StatusOK, "", ""
}

// --- Round 3 Vote Parsing & Deterministic Vote Tally ---

var (
	rtVoteLinePIDRe   = regexp.MustCompile(`(?i)^(?:(?:[-*•·]+|\d+[.)、])\s+)?(?:\*\*)?(?:议案\s*)?(P\d+|p_\d+)(?:\*\*)?(?:\s*[（(][^）)]*[）)])?\s*[：:\-\|]\s*(.+)$`)
	rtVoteChoiceToken = regexp.MustCompile(`(?i)(不赞成|不赞同|不同意|不支持|不认同|不通过|不采纳|反对|反驳|质疑|否决|拒绝|do\s+not\s+agree|don't\s+agree|not\s+agree|do\s+not\s+support|don't\s+support|not\s+support|do\s+not\s+approve|don't\s+approve|not\s+approve|disapprove|disagree|oppose|reject|against|\bno\b|有条件(?:同意|支持|赞成|通过)?|(?:毫无保留|无保留|不保留)(?:意见)?[，,\s]*(?:赞成|赞同|同意|认同|支持|通过|采纳)|(?:毫无保留|无保留|不保留)|保留意见|保留|弃权|中立|reserve|abstain|neutral|conditional|赞成|赞同|同意|认同|支持|通过|采纳|approve|agree|support|\byes\b)`)
	rtVoteReasonSplit = regexp.MustCompile(`\s*(?:\||｜|——|--|；|;)\s*(?:理由\s*[：:]\s*)?`)
)

func normalizeVoteChoice(raw string) (string, string) {
	rawTrim := strings.TrimSpace(raw)
	low := strings.ToLower(rawTrim)
	switch {
	case hasNegativeStanceKeyword(low):
		return "reject", rawTrim
	case hasReserveStanceKeyword(low):
		return "reserve", rawTrim
	case low == "approve" || low == "agree" || low == "support" || low == "yes" ||
		strings.Contains(low, "赞成") || strings.Contains(low, "赞同") || strings.Contains(low, "同意") ||
		strings.Contains(low, "认同") || strings.Contains(low, "支持") || strings.Contains(low, "通过") ||
		strings.Contains(low, "采纳"):
		return "approve", rawTrim
	default:
		return "", rawTrim
	}
}

func extractRoundtableVotes(content string, proposals []RoundtableVoteProposal, topic string) []RoundtableVote {
	norm := strings.ReplaceAll(strings.TrimSpace(content), "\r\n", "\n")
	if norm == "" {
		return nil
	}

	propByID := make(map[string]RoundtableVoteProposal, len(proposals))
	for _, p := range proposals {
		propByID[strings.ToUpper(strings.TrimSpace(p.ProposalID))] = p
	}

	// Layer 1: Check if reply contains a JSON votes array.
	if votes, ok := tryParseVotesJSON(norm, propByID, proposals); ok {
		return votes
	}

	// Layer 2: Line-by-line structured vote extraction.
	byPID := make(map[string]RoundtableVote)
	order := make([]string, 0, len(proposals))
	recordVote := func(pid, title, choice, rawStance, reason string) {
		key := strings.ToUpper(strings.TrimSpace(pid))
		if key == "" {
			key = "P1"
		}
		if p, ok := propByID[key]; ok {
			pid = p.ProposalID
			if title == "" {
				title = p.Title
			}
		} else {
			pid = key
		}
		if _, exists := byPID[key]; !exists {
			order = append(order, key)
		}
		byPID[key] = RoundtableVote{
			ProposalID: pid,
			Title:      title,
			Choice:     choice,
			RawStance:  rawStance,
			Reason:     truncateRunes(strings.TrimSpace(reason), 240),
		}
	}

	lines := strings.Split(norm, "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if m := rtVoteLinePIDRe.FindStringSubmatch(line); len(m) == 3 {
			rawPID := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(m[1]), "_", ""))
			if strings.HasPrefix(rawPID, "P") {
				rest := strings.TrimSpace(m[2])
				choice, rawStance, reason := parseChoiceAndReason(rest)
				if choice != "" {
					recordVote(rawPID, "", choice, rawStance, reason)
					continue
				}
			}
		}
		// Try matching numbered line "1. 赞成 | 理由：..." or matching proposal title (stripping title first so
		// keywords like "支持/反对/通过" inside the proposal title itself never override the voter's ballot!).
		if len(proposals) > 0 {
			for idx, p := range proposals {
				prefixNum := fmt.Sprintf("%d", idx+1)
				matchedLine := false
				parseSegment := line
				if p.Title != "" {
					if titlePos := strings.Index(line, p.Title); titlePos >= 0 {
						matchedLine = true
						parseSegment = strings.TrimSpace(line[titlePos+len(p.Title):])
					}
				}
				if !matchedLine && (strings.HasPrefix(line, prefixNum+".") || strings.HasPrefix(line, prefixNum+"、") || strings.HasPrefix(line, prefixNum+")")) {
					matchedLine = true
					parseSegment = strings.TrimSpace(strings.TrimLeft(line[len(prefixNum):], ".、) "))
				}
				if matchedLine && parseSegment != "" {
					choice, rawStance, reason := parseChoiceAndReason(parseSegment)
					if choice != "" {
						recordVote(p.ProposalID, p.Title, choice, rawStance, reason)
						break
					}
				}
			}
		}
	}

	// Single-vote fallback: if no per-proposal votes matched and there is 1 proposal (or none), check explicit vote keyword.
	if len(byPID) == 0 && len(proposals) <= 1 {
		for _, rawLine := range lines {
			line := strings.TrimSpace(rawLine)
			if strings.HasPrefix(line, "投票") || strings.HasPrefix(line, "表决") || strings.HasPrefix(line, "【投票】") || strings.HasPrefix(line, "【表决】") {
				choice, rawStance, reason := parseChoiceAndReason(line)
				if choice != "" {
					pid := "P1"
					title := topic
					if len(proposals) == 1 {
						pid = proposals[0].ProposalID
						title = proposals[0].Title
					}
					recordVote(pid, title, choice, rawStance, reason)
					break
				}
			}
		}
	}

	if len(order) == 0 {
		return nil
	}
	out := make([]RoundtableVote, 0, len(order))
	for _, k := range order {
		out = append(out, byPID[k])
	}
	return out
}

func parseChoiceAndReason(rest string) (choice, rawStance, reason string) {
	parts := rtVoteReasonSplit.Split(rest, 2)
	head := strings.TrimSpace(parts[0])
	if len(parts) == 2 {
		reason = strings.TrimSpace(parts[1])
	}
	if tok := rtVoteChoiceToken.FindStringSubmatch(head); len(tok) == 2 {
		c, rs := normalizeVoteChoice(tok[1])
		if c != "" {
			if reason == "" {
				// Extract trailing reason after the choice token in the same segment.
				if loc := rtVoteChoiceToken.FindStringIndex(head); loc != nil && loc[1] < len(head) {
					tail := strings.TrimLeft(strings.TrimSpace(head[loc[1]:]), "：:，,-—|｜")
					tail = strings.TrimPrefix(strings.TrimSpace(tail), "理由：")
					tail = strings.TrimPrefix(strings.TrimSpace(tail), "理由:")
					reason = strings.TrimSpace(tail)
				}
			}
			return c, rs, reason
		}
	}
	return "", "", ""
}

func tryParseVotesJSON(raw string, propByID map[string]RoundtableVoteProposal, proposals []RoundtableVoteProposal) ([]RoundtableVote, bool) {
	type wireVote struct {
		ProposalID string `json:"proposal_id"`
		Title      string `json:"title"`
		Choice     string `json:"choice"`
		Ballot     string `json:"ballot"`
		Reason     string `json:"reason"`
	}
	tryOne := func(s string) ([]RoundtableVote, bool) {
		s = strings.TrimSpace(s)
		start := strings.IndexAny(s, "{[")
		if start < 0 {
			return nil, false
		}
		sub := s[start:]
		if end := strings.LastIndexAny(sub, "}]"); end > 0 {
			sub = sub[:end+1]
		}
		var wrapped struct {
			Votes []wireVote `json:"votes"`
		}
		var arr []wireVote
		if err := json.Unmarshal([]byte(sub), &wrapped); err == nil && len(wrapped.Votes) > 0 {
			arr = wrapped.Votes
		} else if err := json.Unmarshal([]byte(sub), &arr); err != nil || len(arr) == 0 {
			return nil, false
		}
		out := make([]RoundtableVote, 0, len(arr))
		for i, w := range arr {
			rawC := strings.TrimSpace(w.Choice)
			if rawC == "" {
				rawC = strings.TrimSpace(w.Ballot)
			}
			c, rs := normalizeVoteChoice(rawC)
			if c == "" {
				continue
			}
			pid := strings.ToUpper(strings.TrimSpace(w.ProposalID))
			if pid == "" {
				if i < len(proposals) {
					pid = proposals[i].ProposalID
				} else {
					pid = fmt.Sprintf("P%d", i+1)
				}
			}
			title := strings.TrimSpace(w.Title)
			if p, ok := propByID[pid]; ok {
				pid = p.ProposalID
				if title == "" {
					title = p.Title
				}
			}
			out = append(out, RoundtableVote{
				ProposalID: pid,
				Title:      title,
				Choice:     c,
				RawStance:  rs,
				Reason:     truncateRunes(strings.TrimSpace(w.Reason), 240),
			})
		}
		return out, len(out) > 0
	}
	for _, m := range codeFenceStripRe.FindAllStringSubmatch(raw, -1) {
		if len(m) == 2 {
			if v, ok := tryOne(m[1]); ok {
				return v, true
			}
		}
	}
	if strings.Contains(raw, `"votes"`) || strings.Contains(raw, `"proposal_id"`) {
		return tryOne(raw)
	}
	return nil, false
}

// hasPostVoteFollowupReplies reports whether any seat replied in a followup round AFTER the latest
// formal vote round (e.g. R4 interject followup after R3 vote), so Converge synthesizes the new
// followup conclusion instead of returning the stale R3-only vote card.
func hasPostVoteFollowupReplies(rt *CollabRoundtable) bool {
	if rt == nil {
		return false
	}
	voteRound := 0
	for _, msg := range rt.Messages {
		if msg.Kind == "vote" && msg.Round > voteRound {
			voteRound = msg.Round
		}
	}
	if voteRound == 0 {
		return false
	}
	for _, msg := range rt.Messages {
		if msg.Round > voteRound && (msg.Kind == "opinion" || msg.Kind == "rebuttal") {
			return true
		}
	}
	return false
}

// buildVoteSummaryCard computes deterministic vote tallies from Round 3 `vote` messages.
// Returns (card, totalValidVotes). When totalValidVotes == 0, caller MUST fall back to Voice LLM /
// buildRuleFallbackSummaryCard so an empty card is NEVER produced!
func buildVoteSummaryCard(rt *CollabRoundtable) (*RoundtableSummaryCard, int) {
	if rt == nil {
		return nil, 0
	}
	// Collect latest vote message per seat in the latest vote round.
	voteRound := 0
	for _, msg := range rt.Messages {
		if msg.Kind == "vote" && msg.Round > voteRound {
			voteRound = msg.Round
		}
	}
	if voteRound == 0 {
		return nil, 0
	}
	voteMsgBySeat := make(map[string]RoundtableMessage)
	for _, msg := range rt.Messages {
		if msg.Kind == "vote" && msg.Round == voteRound {
			voteMsgBySeat[msg.SeatID] = msg
		}
	}

	// Build proposal list from rt.VoteProposals, supplemented by any proposal_ids found in votes.
	proposals := make([]RoundtableVoteProposal, 0, len(rt.VoteProposals))
	propSeen := make(map[string]bool)
	for _, p := range rt.VoteProposals {
		k := strings.ToUpper(strings.TrimSpace(p.ProposalID))
		if k != "" && !propSeen[k] {
			propSeen[k] = true
			proposals = append(proposals, p)
		}
	}
	totalValidVotes := 0
	for _, msg := range voteMsgBySeat {
		for _, v := range msg.Votes {
			if v.Choice != "approve" && v.Choice != "reject" && v.Choice != "reserve" {
				continue
			}
			totalValidVotes++
			k := strings.ToUpper(strings.TrimSpace(v.ProposalID))
			if k != "" && !propSeen[k] {
				propSeen[k] = true
				title := v.Title
				if title == "" {
					title = rt.Topic
				}
				proposals = append(proposals, RoundtableVoteProposal{
					ProposalID: v.ProposalID,
					Title:      title,
				})
			}
		}
	}
	if totalValidVotes == 0 || len(proposals) == 0 {
		return nil, 0
	}

	// Determine eligible voting seats: always include anyone who voted in voteRound, and when
	// summarizing after a later targeted followup round (CurrentRound != voteRound), do not let
	// followup skipped states hide seats that participated in voteRound!
	eligibleSeats := make([]RoundtableSeat, 0, len(rt.Seats))
	for _, s := range rt.Seats {
		if _, voted := voteMsgBySeat[s.SeatID]; voted || rt.CurrentRound != voteRound || s.State != roundtableSeatSkipped {
			eligibleSeats = append(eligibleSeats, s)
		}
	}
	if len(eligibleSeats) == 0 {
		eligibleSeats = append(eligibleSeats, rt.Seats...)
	}
	totalVoters := len(eligibleSeats)

	card := &RoundtableSummaryCard{
		Consensus:       []string{},
		Divergences:     []RoundtableDivergence{},
		Dissents:        []RoundtableDissent{},
		DecisionsNeeded: []string{},
		GeneratedBy:     "vote_tally",
		VoteTally:       make([]RoundtableVoteTally, 0, len(proposals)),
	}

	for _, prop := range proposals {
		tally := RoundtableVoteTally{
			ProposalID:  prop.ProposalID,
			Topic:       prop.Title,
			TotalVoters: totalVoters,
		}
		if tally.Topic == "" {
			tally.Topic = prop.ProposalID
		}
		propKey := strings.ToUpper(strings.TrimSpace(prop.ProposalID))

		for _, seat := range eligibleSeats {
			msg, hasMsg := voteMsgBySeat[seat.SeatID]
			var found *RoundtableVote
			if hasMsg {
				for i := range msg.Votes {
					if strings.EqualFold(strings.TrimSpace(msg.Votes[i].ProposalID), propKey) {
						found = &msg.Votes[i]
						break
					}
				}
			}
			if found == nil {
				tally.UnvotedSeats = append(tally.UnvotedSeats, "@"+seat.Alias)
				continue
			}
			ballot := RoundtableVoterBallot{
				SeatID:    seat.SeatID,
				Alias:     seat.Alias,
				ColorSlot: seat.ColorSlot,
				Choice:    found.Choice,
				Reason:    found.Reason,
			}
			tally.Voters = append(tally.Voters, ballot)
			stanceLabel := "保留"
			switch found.Choice {
			case "approve":
				tally.ApproveCount++
				stanceLabel = "赞成"
			case "reject":
				tally.RejectCount++
				stanceLabel = "反对"
			default:
				tally.ReserveCount++
				stanceLabel = "保留"
			}
			posText := stanceLabel
			if found.Reason != "" {
				posText += "：" + found.Reason
			}
			tally.Positions = append(tally.Positions, RoundtableDivergencePosition{
				Seat:      "@" + seat.Alias,
				ColorSlot: seat.ColorSlot,
				Stance:    posText,
			})
		}

		// Deterministic outcome rules (100% aligned with roundtable_v3_arch.md §4.3):
		// - agreed: reject_count == 0 && approve_count > total_voters/2 && approve_count >= 2
		// - rejected: approve_count == 0 && reject_count > total_voters/2
		// - disputed: everything else, distinguishing has_rejection vs insufficient_votes!
		switch {
		case tally.RejectCount == 0 && tally.ApproveCount > totalVoters/2 && tally.ApproveCount >= 2:
			tally.Outcome = "agreed"
			if tally.ApproveCount == totalVoters && len(tally.UnvotedSeats) == 0 {
				tally.OutcomeReason = "unanimous"
			} else {
				tally.OutcomeReason = "majority_no_rejection"
			}
			card.AgreedItems = append(card.AgreedItems, tally)
			card.Consensus = append(card.Consensus, fmt.Sprintf("[%s] %s（%d/%d 赞成）", tally.ProposalID, tally.Topic, tally.ApproveCount, totalVoters))
		case tally.ApproveCount == 0 && tally.RejectCount > totalVoters/2:
			tally.Outcome = "rejected"
			tally.OutcomeReason = "majority_rejected"
			card.RejectedItems = append(card.RejectedItems, tally)
			for _, vb := range tally.Voters {
				if vb.Choice == "reject" {
					card.Dissents = append(card.Dissents, RoundtableDissent{
						Seat:      "@" + vb.Alias,
						ColorSlot: vb.ColorSlot,
						Point:     fmt.Sprintf("[%s] %s（已否决）", tally.ProposalID, tally.Topic),
						Reason:    vb.Reason,
					})
				}
			}
		default:
			tally.Outcome = "disputed"
			if tally.RejectCount > 0 {
				tally.OutcomeReason = "has_rejection"
				tally.DecisionPrompt = fmt.Sprintf("存在 %d 票反对（赞成 %d / 反对 %d / 保留 %d），请审阅反方理由后拍板",
					tally.RejectCount, tally.ApproveCount, tally.RejectCount, tally.ReserveCount)
			} else {
				tally.OutcomeReason = "insufficient_votes"
				tally.DecisionPrompt = fmt.Sprintf("赞成票不足以达成共识（赞成 %d / 保留 %d / 未投 %d），请确认或追问补票",
					tally.ApproveCount, tally.ReserveCount, len(tally.UnvotedSeats))
			}
			card.DisputedItems = append(card.DisputedItems, tally)
			card.Divergences = append(card.Divergences, RoundtableDivergence{
				Point:     fmt.Sprintf("[%s] %s", tally.ProposalID, tally.Topic),
				Positions: append([]RoundtableDivergencePosition(nil), tally.Positions...),
			})
			card.DecisionsNeeded = append(card.DecisionsNeeded, fmt.Sprintf("[%s] %s：%s", tally.ProposalID, tally.Topic, tally.DecisionPrompt))
			for _, vb := range tally.Voters {
				if vb.Choice == "reject" || vb.Choice == "reserve" {
					card.Dissents = append(card.Dissents, RoundtableDissent{
						Seat:      "@" + vb.Alias,
						ColorSlot: vb.ColorSlot,
						Point:     fmt.Sprintf("[%s] %s", tally.ProposalID, tally.Topic),
						Reason:    vb.Reason,
					})
				}
			}
		}

		card.VoteTally = append(card.VoteTally, tally)
	}

	if len(card.AgreedItems) > 0 && len(card.DisputedItems) == 0 {
		card.RecommendedNextAction = fmt.Sprintf("全部 %d 项共识议案已通过表决，可直接按达成一致项推进执行", len(card.AgreedItems))
	} else if len(card.DisputedItems) > 0 {
		card.RecommendedNextAction = fmt.Sprintf("先推进 %d 项达成一致项，并对 %d 项争议保留项拍板或点名追问", len(card.AgreedItems), len(card.DisputedItems))
	} else if len(card.RejectedItems) > 0 {
		card.RecommendedNextAction = fmt.Sprintf("当前 %d 项议案均被多数否决，建议调整方向或补充新方案后复议", len(card.RejectedItems))
	} else {
		card.RecommendedNextAction = "请核对投票结果并确认后续方案"
	}
	if len(card.DecisionsNeeded) == 0 {
		card.DecisionsNeeded = append(card.DecisionsNeeded, "所有议案均已表决通过，可直接采纳执行")
	}
	enrichSummaryCardColors(card, rt)
	return card, totalValidVotes
}
