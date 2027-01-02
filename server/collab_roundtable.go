package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	roundtableModeReview     = "review"
	roundtableModeBrainstorm = "brainstorm"

	roundtableStatusRunning    = "RUNNING"
	roundtableStatusConverging = "CONVERGING"
	roundtableStatusDone       = "DONE"
	roundtableStatusStopped    = "STOPPED"
	roundtableStatusTimedOut   = "TIMED_OUT"

	roundtableSeatPending  = "pending"
	roundtableSeatQueued   = "queued"
	roundtableSeatThinking = "thinking"
	roundtableSeatReplied  = "replied"
	roundtableSeatFailed   = "failed"
	roundtableSeatTimedOut = "timed_out"
	roundtableSeatStopped  = "stopped"
	roundtableSeatSkipped  = "skipped"

	roundtablePhaseInitialOpinions = "initial_opinions"
	roundtablePhaseCrossDebate     = "cross_debate"
	roundtablePhaseFollowup        = "followup"
	roundtablePhaseConverging      = "converging"
	roundtablePhaseCompleted       = "completed"

	roundtableDefaultMaxRounds       = 3
	roundtableHardMaxRounds          = 4
	roundtableInterjectHardMaxRounds = 6
	roundtableMaxInterjectCount      = 4
	roundtableMaxNoteInterjects      = 16
	roundtableMaxMessages            = 120
	roundtableMaxSeatRetries         = 5
	roundtableMinSeats               = 2
	roundtableMaxSeats               = 5
	roundtableTempWebMaxSeats        = 2
	roundtableTempWebMaxRounds       = 1
	roundtableDefaultTimeoutSec      = 180
	roundtableMinTimeoutSec          = 60
	roundtableMaxTimeoutSec          = 300
	roundtableTotalTTL               = 25 * time.Minute
	roundtableMaxAbsoluteLifetime    = 45 * time.Minute
	roundtableMaxPersisted           = 100
	roundtableMaxMsgBytes            = 16 * 1024
	roundtableMaxNextCtxBytes        = 8 * 1024
	roundtableConvergeMaxPromptBytes = 12 * 1024
	roundtableConvergeLLMTimeout     = 12 * time.Second
)

// RoundtableSeat represents a participating Agent seat in a controlled multi-model roundtable.
type RoundtableSeat struct {
	SeatID                 string                     `json:"seat_id"`
	WTPID                  uint32                     `json:"wt_pid"`
	ConversationID         string                     `json:"conversation_id"`
	ShortCode              string                     `json:"short_code"`
	Alias                  string                     `json:"alias"`
	RoleBadge              string                     `json:"role_badge"`
	ColorSlot              string                     `json:"color_slot"`
	Provider               string                     `json:"provider"`
	HostHandle             string                     `json:"host_handle"`
	State                  string                     `json:"state"` // "pending" | "queued" | "thinking" | "queued_to_speak" | "speaking" | "replied" | "failed" | "timed_out" | "stopped" | "skipped"
	ErrorReason            string                     `json:"error_reason,omitempty"`
	LastReqID              string                     `json:"last_req_id"`
	ReplyCount             int                        `json:"reply_count"`
	RetryCount             int                        `json:"retry_count,omitempty"`
	QueuePosition          int                        `json:"queue_position,omitempty"`
	ThinkingStartedAtMs    int64                      `json:"thinking_started_at_ms,omitempty"`
	ThoughtCompletedAtMs   int64                      `json:"thought_completed_at_ms,omitempty"`
	SpokenAtMs             int64                      `json:"spoken_at_ms,omitempty"`
	ThinkingDurationMs     int64                      `json:"thinking_duration_ms,omitempty"`
	SpeakOrder             int                        `json:"speak_order,omitempty"`
	BufferedThought        *RoundtableBufferedThought `json:"-"` // NEVER exposed in client JSON; persisted via persistedRoundtableFile
	BaselineItems          int                        `json:"-"` // internal transcript item count; advanced ONLY in commitActiveSpeakerLocked
	mailboxDispatchedReqID string                     // guards against Enqueue-return overwriting an already-drained thinking state
}

// RoundtableDebateSections holds optional structured sections extracted from a rebuttal message.
type RoundtableDebateSections struct {
	Agrees    []string `json:"agrees,omitempty"`
	Disagrees []string `json:"disagrees,omitempty"`
	Additions []string `json:"additions,omitempty"`
}

// RoundtableMessage stores one redacted message in the roundtable timeline.
type RoundtableMessage struct {
	MsgID                string                    `json:"msg_id"`
	Round                int                       `json:"round"`
	SeatID               string                    `json:"seat_id"`
	Alias                string                    `json:"alias"`
	RoleBadge            string                    `json:"role_badge"`
	ColorSlot            string                    `json:"color_slot"`
	Kind                 string                    `json:"kind"` // "topic" | "opinion" | "rebuttal" | "vote" | "user_interject" | "summary" | "system"
	Content              string                    `json:"content"`
	ReqID                string                    `json:"req_id"`
	CreatedAtMs          int64                     `json:"created_at_ms"`
	SpeakOrder           int                       `json:"speak_order,omitempty"`
	ThoughtCompletedAtMs int64                     `json:"thought_completed_at_ms,omitempty"`
	SpokenAtMs           int64                     `json:"spoken_at_ms,omitempty"`
	ThinkingDurationMs   int64                     `json:"thinking_duration_ms,omitempty"`
	StructuredSections   *RoundtableDebateSections `json:"structured_sections,omitempty"`
	Stances              []RoundtableStance        `json:"stances,omitempty"`
	FinalThought         string                    `json:"final_thought,omitempty"`
	FinalView            string                    `json:"final_view,omitempty"`
	Votes                []RoundtableVote          `json:"votes,omitempty"`
}

type RoundtableDivergencePosition struct {
	Seat      string `json:"seat"`
	ColorSlot string `json:"color_slot"`
	Stance    string `json:"stance"`
}

type RoundtableDivergence struct {
	Point     string                         `json:"point"`
	Positions []RoundtableDivergencePosition `json:"positions"`
}

// RoundtableDissent represents a preserved dissenting/reserved opinion attributed to a specific seat.
type RoundtableDissent struct {
	Seat      string `json:"seat"`
	ColorSlot string `json:"color_slot"`
	Point     string `json:"point"`
	Reason    string `json:"reason"`
}

// RoundtableSummaryCard is the structured convergence output rendered by Web & Android.
type RoundtableSummaryCard struct {
	Consensus             []string               `json:"consensus"`
	Divergences           []RoundtableDivergence `json:"divergences"`
	Dissents              []RoundtableDissent    `json:"dissents,omitempty"`
	DecisionsNeeded       []string               `json:"decisions_needed"`
	RecommendedNextAction string                 `json:"recommended_next_action"`
	GeneratedBy           string                 `json:"generated_by"` // "vote_tally" | "voice_llm" | "markdown_fallback" | "rule_fallback"
	VoteTally             []RoundtableVoteTally  `json:"vote_tally,omitempty"`
	AgreedItems           []RoundtableVoteTally  `json:"agreed_items,omitempty"`
	DisputedItems         []RoundtableVoteTally  `json:"disputed_items,omitempty"`
	RejectedItems         []RoundtableVoteTally  `json:"rejected_items,omitempty"`
}

// CollabRoundtable represents one controlled multi-model roundtable session.
type CollabRoundtable struct {
	RoundtableID         string                   `json:"roundtable_id"`
	SchemaVersion        int                      `json:"schema_version,omitempty"`
	Topic                string                   `json:"topic"`
	Mode                 string                   `json:"mode"`   // "review" | "brainstorm"
	Status               string                   `json:"status"` // "RUNNING" | "CONVERGING" | "DONE" | "STOPPED" | "TIMED_OUT"
	RoundPhase           string                   `json:"round_phase,omitempty"`
	CurrentRound         int                      `json:"current_round"`
	MaxRounds            int                      `json:"max_rounds"`
	AutoAdvance          bool                     `json:"auto_advance"`
	AutoConverge         bool                     `json:"auto_converge"`
	InterjectCount       int                      `json:"interject_count,omitempty"`
	NoteInterjectCount   int                      `json:"note_interject_count,omitempty"`
	EventSeq             uint64                   `json:"event_seq,omitempty"`
	RoundTimeoutSec      int                      `json:"round_timeout_sec"`
	RoundDeadlineMs      int64                    `json:"round_deadline_ms"`
	CreatedAtMs          int64                    `json:"created_at_ms"`
	UpdatedAtMs          int64                    `json:"updated_at_ms"`
	TTLAnchorMs          int64                    `json:"ttl_anchor_ms,omitempty"`
	SpeakQueue           []string                 `json:"speak_queue"`
	ActiveSpeakerSeatID  string                   `json:"active_speaker_seat_id"`
	SpeakPacingMs        int64                    `json:"speak_pacing_ms,omitempty"`
	VoteProposals        []RoundtableVoteProposal `json:"vote_proposals,omitempty"`
	MessageCount         int                      `json:"message_count,omitempty"`
	LatestMessagePreview string                   `json:"latest_message_preview,omitempty"`
	Seats                []RoundtableSeat         `json:"seats"`
	Messages             []RoundtableMessage      `json:"messages,omitempty"`
	SummaryCard          *RoundtableSummaryCard   `json:"summary_card,omitempty"`
}

func (rt *CollabRoundtable) ttlAnchorMs() int64 {
	if rt == nil {
		return 0
	}
	if rt.TTLAnchorMs > 0 {
		return rt.TTLAnchorMs
	}
	return rt.CreatedAtMs
}

func (rt *CollabRoundtable) absoluteDeadlineMs() int64 {
	if rt == nil || rt.CreatedAtMs <= 0 {
		return 0
	}
	return rt.CreatedAtMs + roundtableMaxAbsoluteLifetime.Milliseconds()
}

func (rt *CollabRoundtable) ttlDeadlineMs() int64 {
	anchor := rt.ttlAnchorMs()
	if anchor <= 0 {
		return 0
	}
	d := anchor + roundtableTotalTTL.Milliseconds()
	if abs := rt.absoluteDeadlineMs(); abs > 0 && d > abs {
		d = abs
	}
	return d
}

func countRoundtableNoteInterjects(rt *CollabRoundtable) int {
	if rt == nil {
		return 0
	}
	totalUserInterjects := 0
	for _, msg := range rt.Messages {
		if msg.Kind == "user_interject" {
			totalUserInterjects++
		}
	}
	derived := totalUserInterjects - rt.InterjectCount
	if derived < 0 {
		derived = 0
	}
	if rt.NoteInterjectCount > derived {
		return rt.NoteInterjectCount
	}
	return derived
}

type createRoundtableRequest struct {
	Topic           string   `json:"topic"`
	Selectors       []string `json:"selectors"`
	Mode            string   `json:"mode"`
	MaxRounds       int      `json:"max_rounds"`
	AutoAdvance     *bool    `json:"auto_advance,omitempty"`
	AutoConverge    *bool    `json:"auto_converge,omitempty"`
	RoundTimeoutSec int      `json:"round_timeout_sec"`
	SpeakPacingMs   *int64   `json:"speak_pacing_ms,omitempty"`
}

type interjectRoundtableRequest struct {
	Content      string   `json:"content"`
	TargetSeats  []string `json:"target_seats"`
	TriggerRound *bool    `json:"trigger_round,omitempty"`
	AutoConverge *bool    `json:"auto_converge,omitempty"`
}

type retrySeatRequest struct {
	SeatID string `json:"seat_id"`
}

type stopRoundtableRequest struct {
	SendCtrlC bool `json:"send_ctrl_c"`
}

type roundtableDeliverResult struct {
	Delivered  bool
	Queued     bool
	Dropped    bool
	DropReason string
	Err        error
}

type roundSettlementAction int

const (
	settleNone roundSettlementAction = iota
	settleAutoAdvance
	settleAutoConverge
)

type roundtableManager struct {
	mu                   sync.Mutex
	persistMu            sync.Mutex
	stateDir             string
	path                 string // legacy roundtables.json path (kept for migration & test compatibility)
	indexPath            string // roundtables_index.json
	detailDir            string // roundtables/
	mgr                  *agyManager
	getCachedTitle       func(uint32) string
	items                map[string]*CollabRoundtable
	roundContexts        map[string]context.Context
	roundCancels         map[string]context.CancelFunc
	deadlineTimers       map[string]*time.Timer
	deadlineTimerGen     map[string]uint64
	speakTimers          map[string]*time.Timer
	speakTimerGen        map[string]uint64
	loadTimers           []*time.Timer
	advancingGen         map[string]uint64
	defaultSpeakPacingMs int64
	bgCollectInterval    time.Duration
	bgCollectorRunning   bool
	closeCh              chan struct{}
	closeCtx             context.Context
	closeCancel          context.CancelFunc
	bgWG                 sync.WaitGroup
	closed               bool

	// Injectable hooks for deterministic unit tests (default to real implementations).
	nowFn                  func() time.Time
	listTabsFn             func() []AgyTabSummary
	isAliveFn              func(uint32) bool
	getTranscriptFn        func(convID string) (cachedTranscript, error)
	deliverSeatFn          func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult
	sendCtrlCFn            func(wtPID uint32) error
	summarizeFn            func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error)
	extractVoteProposalsFn func(ctx context.Context, rt *CollabRoundtable) []RoundtableVoteProposal
	broadcastFn            func(event map[string]any)
}

func boolPtr(v bool) *bool {
	return &v
}

func (m *roundtableManager) getParsedTranscript(convID string) (cachedTranscript, error) {
	if m != nil && m.getTranscriptFn != nil {
		return m.getTranscriptFn(convID)
	}
	if m == nil || m.mgr == nil {
		return cachedTranscript{}, errors.New("agy manager unavailable")
	}
	return m.mgr.getParsedTranscript(convID)
}

func newRoundtableManager(stateDir string, mgr *agyManager, getCachedTitle func(uint32) string) *roundtableManager {
	if strings.TrimSpace(stateDir) == "" {
		stateDir = stateRootDir()
	}
	closeCtx, closeCancel := context.WithCancel(context.Background())
	m := &roundtableManager{
		stateDir:             stateDir,
		path:                 filepath.Join(stateDir, "roundtables.json"),
		indexPath:            filepath.Join(stateDir, "roundtables_index.json"),
		detailDir:            filepath.Join(stateDir, "roundtables"),
		mgr:                  mgr,
		getCachedTitle:       getCachedTitle,
		items:                make(map[string]*CollabRoundtable),
		roundContexts:        make(map[string]context.Context),
		roundCancels:         make(map[string]context.CancelFunc),
		deadlineTimers:       make(map[string]*time.Timer),
		deadlineTimerGen:     make(map[string]uint64),
		speakTimers:          make(map[string]*time.Timer),
		speakTimerGen:        make(map[string]uint64),
		advancingGen:         make(map[string]uint64),
		defaultSpeakPacingMs: roundtableDefaultSpeakPacingMs,
		bgCollectInterval:    roundtableBgCollectInterval,
		closeCh:              make(chan struct{}),
		closeCtx:             closeCtx,
		closeCancel:          closeCancel,
		nowFn:                time.Now,
		isAliveFn:            isProcessAlive,
		sendCtrlCFn: func(wtPID uint32) error {
			return sendAgyControl(wtPID, "ctrl_c")
		},
	}
	m.listTabsFn = func() []AgyTabSummary {
		if m.mgr == nil {
			return nil
		}
		return m.mgr.listLiveTabsEnriched(m.getCachedTitle)
	}
	m.deliverSeatFn = m.defaultDeliverSeat
	m.summarizeFn = m.defaultSummarizeWithLLM
	m.extractVoteProposalsFn = m.defaultExtractVoteProposals
	m.broadcastFn = func(ev map[string]any) {
		if m.mgr != nil {
			if m.mgr.diag != nil {
				m.mgr.diag.broadcastJSON(ev)
			}
			m.mgr.broadcastEvent(ev)
		}
	}
	m.loadLocked()
	if mgr != nil {
		if mb := mgr.getPeerMailbox(); mb != nil {
			mb.SetOnDrop(func(item PeerMailboxItem, reason string) {
				if item.Envelope != nil && strings.TrimSpace(item.Envelope.ReqID) != "" {
					m.OnSeatDroppedFromMailbox(item.Envelope.ReqID, reason)
				}
			})
		}
	}
	return m
}

func (m *roundtableManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	alreadyClosed := m.closed
	m.closed = true
	if !alreadyClosed && m.closeCh != nil {
		close(m.closeCh)
	}
	if m.closeCancel != nil {
		m.closeCancel()
	}
	for id, t := range m.deadlineTimers {
		if t != nil {
			t.Stop()
		}
		delete(m.deadlineTimers, id)
	}
	for id := range m.deadlineTimerGen {
		m.deadlineTimerGen[id]++
	}
	for id, t := range m.speakTimers {
		if t != nil {
			t.Stop()
		}
		delete(m.speakTimers, id)
	}
	for _, t := range m.loadTimers {
		if t != nil {
			t.Stop()
		}
	}
	m.loadTimers = nil
	for id := range m.speakTimerGen {
		m.speakTimerGen[id]++
	}
	for id := range m.advancingGen {
		m.advancingGen[id]++
	}
	for id, cancel := range m.roundCancels {
		if cancel != nil {
			cancel()
		}
		delete(m.roundCancels, id)
	}
	for id := range m.roundContexts {
		delete(m.roundContexts, id)
	}
	mgr := m.mgr
	m.mu.Unlock()

	// Wait for on-demand bg collector / async proposal extraction goroutines to exit cleanly.
	m.bgWG.Wait()

	if mgr != nil && (mgr.roundtables == nil || mgr.roundtables == m) {
		if mb := mgr.peekPeerMailbox(); mb != nil {
			mb.SetOnDrop(nil)
		}
	}

	// Drain any in-flight persist write so callers (and Windows t.TempDir cleanup) see no stray file handle.
	m.persistMu.Lock()
	m.persistMu.Unlock()
}

func (m *roundtableManager) isClosed() bool {
	if m == nil {
		return true
	}
	m.mu.Lock()
	c := m.closed
	m.mu.Unlock()
	return c
}

func (m *roundtableManager) cancelRoundContextLocked(rtID string) {
	if m == nil {
		return
	}
	if m.roundCancels != nil {
		if cancel := m.roundCancels[rtID]; cancel != nil {
			cancel()
			delete(m.roundCancels, rtID)
		}
	}
	if m.roundContexts != nil {
		delete(m.roundContexts, rtID)
	}
}

func (m *roundtableManager) clearRoundTimeoutLocked(rtID string) {
	if m == nil {
		return
	}
	if m.deadlineTimers != nil {
		if t := m.deadlineTimers[rtID]; t != nil {
			t.Stop()
			delete(m.deadlineTimers, rtID)
		}
	}
	if m.deadlineTimerGen != nil {
		m.deadlineTimerGen[rtID]++
	}
}

func (m *roundtableManager) scheduleRoundTimeoutLocked(rt *CollabRoundtable) {
	m.scheduleRoundTimeoutLockedWithMinDelay(rt, 0)
}

func (m *roundtableManager) scheduleRoundTimeoutLockedWithMinDelay(rt *CollabRoundtable, minDelay time.Duration) {
	if m == nil || rt == nil {
		return
	}
	rtID := rt.RoundtableID
	if m.closed || rt.Status != roundtableStatusRunning {
		m.clearRoundTimeoutLocked(rtID)
		return
	}
	hasPendingWork := false
	for _, s := range rt.Seats {
		if isRoundtableSeatPendingWork(s.State) {
			hasPendingWork = true
			break
		}
	}
	var targetMs int64
	if hasPendingWork && rt.RoundDeadlineMs > 0 {
		targetMs = rt.RoundDeadlineMs
	}
	if ttlCap := rt.ttlDeadlineMs(); ttlCap > 0 && (targetMs <= 0 || ttlCap < targetMs) {
		targetMs = ttlCap
	}
	if targetMs <= 0 {
		m.clearRoundTimeoutLocked(rtID)
		return
	}
	if m.deadlineTimers == nil {
		m.deadlineTimers = make(map[string]*time.Timer)
	}
	if m.deadlineTimerGen == nil {
		m.deadlineTimerGen = make(map[string]uint64)
	}
	if prev := m.deadlineTimers[rtID]; prev != nil {
		prev.Stop()
	}
	m.deadlineTimerGen[rtID]++
	gen := m.deadlineTimerGen[rtID]
	delay := time.Duration(targetMs-m.now().UnixMilli()) * time.Millisecond
	if delay < minDelay {
		delay = minDelay
	}
	if delay < 0 {
		delay = 0
	}
	m.deadlineTimers[rtID] = time.AfterFunc(delay, func() {
		m.onRoundDeadlineTimer(rtID, gen)
	})
}

func (m *roundtableManager) onRoundDeadlineTimer(rtID string, gen uint64) {
	if m == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[roundtable] recovered panic in deadline timer(%s): %v", rtID, r)
		}
	}()
	m.mu.Lock()
	if m.closed || m.deadlineTimerGen[rtID] != gen {
		m.mu.Unlock()
		return
	}
	delete(m.deadlineTimers, rtID)
	m.mu.Unlock()

	m.checkRoundTimeout(rtID)
}

func (m *roundtableManager) checkRoundTimeout(rtID string) {
	if m == nil || strings.TrimSpace(rtID) == "" || m.isClosed() {
		return
	}
	_ = m.collectTranscriptReplies(map[string]bool{rtID: true})

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	rt := m.items[rtID]
	if rt == nil || rt.Status != roundtableStatusRunning {
		m.clearRoundTimeoutLocked(rtID)
		m.mu.Unlock()
		return
	}
	te := m.evaluateTimeoutsLocked(rt)
	if !te.changed {
		// Timer fired slightly early or round was renewed/advanced while collecting replies.
		m.scheduleRoundTimeoutLockedWithMinDelay(rt, time.Millisecond)
		m.mu.Unlock()
		return
	}
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	if len(te.timedOutSeats) > 0 {
		m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
	}
	m.persistOne(rtID, false)
	m.emitUpdate(snap, te.settleMsg, "")
	switch te.action {
	case settleAutoAdvance:
		if advSnap, ok := m.tryAutoAdvance(rtID, te.round); ok && advSnap != nil {
			m.emitUpdate(advSnap, nil, "")
		}
	case settleAutoConverge:
		m.triggerAutoConvergeAsync(rtID)
	}
}

func (m *roundtableManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func defaultRoundPhaseForState(status string, round int) string {
	switch status {
	case roundtableStatusConverging:
		return roundtablePhaseConverging
	case roundtableStatusDone:
		return roundtablePhaseCompleted
	default:
		switch {
		case round <= 1:
			return roundtablePhaseInitialOpinions
		case round == 2:
			return roundtablePhaseCrossDebate
		case round == 3:
			return roundtablePhaseFormalVote
		default:
			return roundtablePhaseFollowup
		}
	}
}

func (m *roundtableManager) loadLocked() {
	loaded := make(map[string]*CollabRoundtable)
	loadedBT := make(map[string]map[string]*RoundtableBufferedThought)
	migratedFromLegacy := false
	rebuiltIndexFromDetails := false

	loadValidatedDetail := func(expectedID string) bool {
		cleanID := strings.TrimSpace(expectedID)
		if !isValidRoundtableID(cleanID) || loaded[cleanID] != nil {
			return false
		}
		p, ok := m.detailPath(cleanID)
		if !ok {
			return false
		}
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			return false
		}
		rt, btMap, pok := parseDetailFileBytes(raw)
		if !pok || rt == nil {
			return false
		}
		actualID := strings.TrimSpace(rt.RoundtableID)
		if !isValidRoundtableID(actualID) || actualID != cleanID {
			log.Printf("[roundtable] skipped mismatched detail file %s: expected id=%q got id=%q", p, cleanID, actualID)
			return false
		}
		rt.RoundtableID = cleanID
		loaded[cleanID] = rt
		if len(btMap) > 0 {
			loadedBT[cleanID] = btMap
		}
		return true
	}

	scanDetailDir := func() int {
		count := 0
		entries, derr := os.ReadDir(m.detailDir)
		if derr != nil {
			return 0
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
				continue
			}
			id := strings.TrimSuffix(ent.Name(), ".json")
			if loadValidatedDetail(id) {
				count++
			}
		}
		return count
	}

	indexRaw, idxErr := os.ReadFile(m.indexPath)
	if idxErr == nil {
		var idxFile roundtableIndexFile
		if json.Unmarshal(indexRaw, &idxFile) == nil {
			for _, ov := range idxFile.Items {
				loadValidatedDetail(ov.RoundtableID)
			}
		}
		// Scan roundtables/ directory for any detail file written right before a crash prior to index flush.
		if scanDetailDir() > 0 {
			rebuiltIndexFromDetails = true
		}
	} else if legacyRaw, lerr := os.ReadFile(m.path); lerr == nil {
		// Smooth automatic migration from legacy single-file roundtables.json -> split storage.
		var disk struct {
			Roundtables []*CollabRoundtable `json:"roundtables"`
		}
		if json.Unmarshal(legacyRaw, &disk) == nil {
			for _, rt := range disk.Roundtables {
				if rt == nil || !isValidRoundtableID(rt.RoundtableID) {
					continue
				}
				rt.RoundtableID = strings.TrimSpace(rt.RoundtableID)
				loaded[rt.RoundtableID] = rt
			}
			migratedFromLegacy = true
		}
		// Also recover any detail files already present in detailDir if index file was removed.
		if scanDetailDir() > 0 {
			rebuiltIndexFromDetails = true
		}
	} else if scanDetailDir() > 0 {
		// Index file missing/deleted: fall back to scanning detailDir to recover persisted history.
		rebuiltIndexFromDetails = true
	} else {
		return
	}

	var pumpIDs []string
	var reAdvanceR2IDs []string

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	for id, rt := range loaded {
		needPump, needReAdv := m.normalizeAndRecoverLoadedRoundtableLocked(rt, loadedBT[id])
		m.items[id] = rt
		if rt.Status == roundtableStatusRunning {
			// Grace delay ensures startup wiring completes before any already-expired timer settles.
			m.scheduleRoundTimeoutLockedWithMinDelay(rt, 50*time.Millisecond)
			if needPump {
				pumpIDs = append(pumpIDs, id)
			}
			if needReAdv {
				reAdvanceR2IDs = append(reAdvanceR2IDs, id)
			}
		}
	}
	for _, id := range pumpIDs {
		rtID := id
		if m.speakTimers == nil {
			m.speakTimers = make(map[string]*time.Timer)
		}
		if m.speakTimerGen == nil {
			m.speakTimerGen = make(map[string]uint64)
		}
		m.speakTimerGen[rtID]++
		gen := m.speakTimerGen[rtID]
		m.speakTimers[rtID] = time.AfterFunc(50*time.Millisecond, func() {
			m.mu.Lock()
			ok := !m.closed && m.speakTimerGen[rtID] == gen
			m.mu.Unlock()
			if ok {
				m.resumeSpeakQueueAfterLoad(rtID)
			}
		})
	}
	for _, id := range reAdvanceR2IDs {
		rtID := id
		t := time.AfterFunc(50*time.Millisecond, func() {
			if m.isClosed() {
				return
			}
			_, _ = m.tryAutoAdvance(rtID, 2)
		})
		m.loadTimers = append(m.loadTimers, t)
	}
	m.ensureBgCollectorLocked()
	m.mu.Unlock()

	if migratedFromLegacy {
		m.persist()
		if _, statErr := os.Stat(m.indexPath); statErr == nil {
			migratedPath := m.path + ".migrated"
			_ = os.Remove(migratedPath)
			_ = os.Rename(m.path, migratedPath)
		}
	} else if rebuiltIndexFromDetails {
		m.persist()
	}
}

func cloneDebateSections(sec *RoundtableDebateSections) *RoundtableDebateSections {
	if sec == nil {
		return nil
	}
	return &RoundtableDebateSections{
		Agrees:    append([]string(nil), sec.Agrees...),
		Disagrees: append([]string(nil), sec.Disagrees...),
		Additions: append([]string(nil), sec.Additions...),
	}
}

func cloneRoundtableMessage(msg RoundtableMessage) RoundtableMessage {
	cp := msg
	cp.StructuredSections = cloneDebateSections(msg.StructuredSections)
	if len(msg.Stances) > 0 {
		cp.Stances = append([]RoundtableStance(nil), msg.Stances...)
	} else {
		cp.Stances = nil
	}
	if len(msg.Votes) > 0 {
		cp.Votes = append([]RoundtableVote(nil), msg.Votes...)
	} else {
		cp.Votes = nil
	}
	return cp
}

// cloneRoundtable creates a client-safe deep copy of rt.
// SECURITY / ANTI-SPOILER INVARIANT: BufferedThought is ALWAYS cleared to nil on every seat.
func cloneRoundtable(rt *CollabRoundtable) *CollabRoundtable {
	if rt == nil {
		return nil
	}
	cp := *rt
	if len(rt.Seats) > 0 {
		cp.Seats = make([]RoundtableSeat, len(rt.Seats))
		for i, s := range rt.Seats {
			s.BufferedThought = nil // Strictly zero-spoiler: never leak unspoken thought to clients!
			cp.Seats[i] = s
		}
	} else {
		cp.Seats = []RoundtableSeat{}
	}
	if len(rt.SpeakQueue) > 0 {
		cp.SpeakQueue = append([]string(nil), rt.SpeakQueue...)
	} else {
		cp.SpeakQueue = []string{}
	}
	if len(rt.VoteProposals) > 0 {
		cp.VoteProposals = append([]RoundtableVoteProposal(nil), rt.VoteProposals...)
	} else {
		cp.VoteProposals = nil
	}
	cp.MessageCount = len(rt.Messages)
	cp.LatestMessagePreview = latestMessagePreviewForRoundtable(rt)
	if len(rt.Messages) > 0 {
		cp.Messages = make([]RoundtableMessage, len(rt.Messages))
		for i, msg := range rt.Messages {
			cp.Messages[i] = cloneRoundtableMessage(msg)
		}
	} else {
		cp.Messages = []RoundtableMessage{}
	}
	if rt.SummaryCard != nil {
		sc := *rt.SummaryCard
		if len(rt.SummaryCard.Consensus) > 0 {
			sc.Consensus = append([]string(nil), rt.SummaryCard.Consensus...)
		} else {
			sc.Consensus = []string{}
		}
		if len(rt.SummaryCard.DecisionsNeeded) > 0 {
			sc.DecisionsNeeded = append([]string(nil), rt.SummaryCard.DecisionsNeeded...)
		} else {
			sc.DecisionsNeeded = []string{}
		}
		if len(rt.SummaryCard.Divergences) > 0 {
			sc.Divergences = make([]RoundtableDivergence, len(rt.SummaryCard.Divergences))
			for i, d := range rt.SummaryCard.Divergences {
				sc.Divergences[i] = RoundtableDivergence{
					Point:     d.Point,
					Positions: append([]RoundtableDivergencePosition(nil), d.Positions...),
				}
			}
		} else {
			sc.Divergences = []RoundtableDivergence{}
		}
		if len(rt.SummaryCard.Dissents) > 0 {
			sc.Dissents = append([]RoundtableDissent(nil), rt.SummaryCard.Dissents...)
		} else {
			sc.Dissents = nil
		}
		sc.VoteTally = cloneVoteTallySlice(rt.SummaryCard.VoteTally)
		sc.AgreedItems = cloneVoteTallySlice(rt.SummaryCard.AgreedItems)
		sc.DisputedItems = cloneVoteTallySlice(rt.SummaryCard.DisputedItems)
		sc.RejectedItems = cloneVoteTallySlice(rt.SummaryCard.RejectedItems)
		cp.SummaryCard = &sc
	}
	return &cp
}

func (m *roundtableManager) emitUpdate(rt *CollabRoundtable, deltaMsg *RoundtableMessage, changedSeatID string) {
	if m == nil || rt == nil {
		return
	}
	latestMsgID := ""
	var latestMsg *RoundtableMessage
	if deltaMsg != nil {
		cp := cloneRoundtableMessage(*deltaMsg)
		latestMsg = &cp
		latestMsgID = cp.MsgID
	} else if n := len(rt.Messages); n > 0 {
		cp := cloneRoundtableMessage(rt.Messages[n-1])
		latestMsg = &cp
		latestMsgID = cp.MsgID
	}
	seatsOut := make([]RoundtableSeat, len(rt.Seats))
	for i, s := range rt.Seats {
		s.BufferedThought = nil
		seatsOut[i] = s
	}
	speakQueueOut := append([]string(nil), rt.SpeakQueue...)
	if speakQueueOut == nil {
		speakQueueOut = []string{}
	}
	ev := map[string]any{
		"type":                   "roundtable_updated",
		"roundtable_id":          rt.RoundtableID,
		"schema_version":         rt.SchemaVersion,
		"topic":                  rt.Topic,
		"event_seq":              rt.EventSeq,
		"status":                 rt.Status,
		"round_phase":            rt.RoundPhase,
		"current_round":          rt.CurrentRound,
		"max_rounds":             rt.MaxRounds,
		"round_deadline_ms":      rt.RoundDeadlineMs,
		"updated_at_ms":          rt.UpdatedAtMs,
		"active_speaker_seat_id": rt.ActiveSpeakerSeatID, // Always explicit (including "") so clients clear speaking banner!
		"speak_queue":            speakQueueOut,          // Always explicit (including []) so clients clear queue strip!
		"seats":                  seatsOut,
		"latest_msg_id":          latestMsgID,
	}
	if len(rt.VoteProposals) > 0 {
		ev["vote_proposals"] = append([]RoundtableVoteProposal(nil), rt.VoteProposals...)
	}
	if strings.TrimSpace(changedSeatID) != "" {
		ev["changed_seat_id"] = strings.TrimSpace(changedSeatID)
	}
	if latestMsg != nil {
		ev["latest_message"] = latestMsg
	}
	if rt.SummaryCard != nil {
		ev["summary_card"] = rt.SummaryCard
	}
	if m.broadcastFn != nil {
		m.broadcastFn(ev)
	}
	if m.mgr != nil {
		m.mgr.notify()
	}
}

func roundtableReqID(rtID string, round int, seatNum int) string {
	idPart := strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(rtID), "rt_"))
	return fmt.Sprintf("RT-%s-R%d-S%d", idPart, round, seatNum)
}

func roundtableRetryReqID(rtID string, round int, seatNum int, attempt int) string {
	base := roundtableReqID(rtID, round, seatNum)
	if attempt <= 0 {
		return base
	}
	return fmt.Sprintf("%s-T%d", base, attempt)
}

func roundtableReqPrefix(rtID string) string {
	idPart := strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(rtID), "rt_"))
	return fmt.Sprintf("RT-%s-", idPart)
}

var (
	roundtableReqIDRe       = regexp.MustCompile(`(?i)\bRT-([0-9A-F]{6,16})-R(\d+)-S(\d+)(?:-T\d+)?\b`)
	roundtableDoneTagTextRe = regexp.MustCompile(`(?i)^\s*\[\s*DONE\s+(RT-[0-9A-F]{6,16}-R\d+-S\d+(?:-T\d+)?)\s*\]`)
)

func parseRoundtableDoneFromText(text string) (string, bool) {
	m := roundtableDoneTagTextRe.FindStringSubmatch(strings.TrimSpace(text))
	if len(m) != 2 {
		return "", false
	}
	return strings.ToUpper(m[1]), true
}

func parseRoundtableReqID(reqID string) (rtID string, round int, seatID string, ok bool) {
	m := roundtableReqIDRe.FindStringSubmatch(strings.TrimSpace(reqID))
	if len(m) != 4 {
		return "", 0, "", false
	}
	r, err1 := strconv.Atoi(m[2])
	s, err2 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || r <= 0 || s <= 0 {
		return "", 0, "", false
	}
	return "rt_" + strings.ToLower(m[1]), r, fmt.Sprintf("s%d", s), true
}

func defaultSeatColorSlot(idx int) string {
	palette := []string{"indigo", "amber", "emerald", "sky", "rose"}
	return palette[idx%len(palette)]
}

func isRoundtableSeatSettled(state string) bool {
	switch state {
	case roundtableSeatReplied, roundtableSeatFailed, roundtableSeatTimedOut, roundtableSeatStopped, roundtableSeatSkipped:
		return true
	default:
		return false
	}
}

func isRoundtableSeatActive(state string) bool {
	switch state {
	case roundtableSeatPending, roundtableSeatQueued, roundtableSeatThinking, roundtableSeatQueuedToSpeak, roundtableSeatSpeaking:
		return true
	default:
		return false
	}
}

func readableDeliverFailureReason(res roundtableDeliverResult) string {
	if res.Dropped || strings.TrimSpace(res.DropReason) != "" {
		r := strings.TrimSpace(res.DropReason)
		switch r {
		case "hop_limit_exceeded":
			return "消息被跳数保护拦截 (hop_limit_exceeded)"
		case "expired_ttl":
			return "消息超过有效期被拦截 (expired_ttl)"
		case "mailbox_expired":
			return "排队消息超过有效期已过期 (mailbox_expired)"
		case "duplicate_msg_id", "duplicate_req":
			return fmt.Sprintf("重复投递被去重拦截 (%s)", r)
		case "already_done", "req_closed", "stale_state":
			return fmt.Sprintf("请求状态已终结被拦截 (%s)", r)
		case "in_flight_duplicate":
			return "目标会话正在处理同请求 (in_flight_duplicate)"
		case "":
			return "投递被策略拦截"
		default:
			return fmt.Sprintf("投递被策略拦截 (%s)", r)
		}
	}
	if res.Err != nil {
		clean := truncateUTF8Bytes(sanitizeRoundtableContent(res.Err.Error()), 200)
		if clean != "" {
			return clean
		}
	}
	return "目标终端离线或不可用"
}

func (m *roundtableManager) resolveSeats(selectors []string) ([]RoundtableSeat, string, string) {
	tabs := m.listTabsFn()
	isAlive := m.isAliveFn
	if isAlive == nil {
		isAlive = isProcessAlive
	}
	seenKey := make(map[string]bool)
	seats := make([]RoundtableSeat, 0, len(selectors))

	for _, rawSel := range selectors {
		sel := strings.TrimSpace(rawSel)
		if sel == "" {
			continue
		}
		// Cross-host selector "@host/session": Fail-Closed in v1/v2 until federated roundtable dispatch is wired.
		if _, _, isCross := ParseCrossHostSelector(sel); isCross {
			return nil, "cross_host_seat_not_ready", fmt.Sprintf("跨主机席位 %s 暂未开启圆桌直投，当前仅支持本机活跃会话", sel)
		}

		target, _, err := matchPeerTarget(tabs, sel)
		if err != nil || target == nil {
			return nil, "seat_not_found", fmt.Sprintf("未找到活跃席位 %q: %v", sel, err)
		}
		if target.WTPID == 0 || !isAlive(target.WTPID) {
			return nil, "seat_not_alive", fmt.Sprintf("席位 %q (pid=%d) 已退出，无法加入圆桌", sel, target.WTPID)
		}
		key := fmt.Sprintf("local:%d", target.WTPID)
		if seenKey[key] {
			continue
		}
		seenKey[key] = true
		idx := len(seats) + 1

		alias := strings.TrimSpace(target.Alias)
		roleBadge := ""
		colorSlot := ""
		if target.Role != nil {
			roleBadge = strings.TrimSpace(target.Role.Badge)
			if roleBadge == "" {
				roleBadge = strings.TrimSpace(target.Role.Name)
			}
			colorSlot = strings.TrimSpace(target.Role.Color)
		}
		if alias == "" {
			if ml := strings.TrimSpace(target.MentionLabel); ml != "" {
				alias = ml
			} else if roleBadge != "" {
				alias = roleBadge
			} else if sc := peerShortCode(target.ConversationID); sc != "" {
				alias = "#" + sc
			} else {
				alias = fmt.Sprintf("pid:%d", target.WTPID)
			}
		}
		if roleBadge == "" {
			roleBadge = alias
		}
		if colorSlot == "" {
			colorSlot = defaultSeatColorSlot(idx - 1)
		}
		sc := peerShortCode(target.ConversationID)
		if sc != "" {
			sc = "#" + sc
		}
		baseline := 0
		if isValidConvID(target.ConversationID) {
			if parsed, perr := m.getParsedTranscript(target.ConversationID); perr == nil {
				baseline = len(parsed.items)
			}
		}
		seats = append(seats, RoundtableSeat{
			SeatID:         fmt.Sprintf("s%d", idx),
			WTPID:          target.WTPID,
			ConversationID: target.ConversationID,
			ShortCode:      sc,
			Alias:          alias,
			RoleBadge:      roleBadge,
			ColorSlot:      colorSlot,
			Provider:       target.Provider,
			State:          roundtableSeatPending,
			BaselineItems:  baseline,
		})
	}

	if len(seats) < roundtableMinSeats || len(seats) > roundtableMaxSeats {
		return nil, "invalid_seats", fmt.Sprintf("圆桌有效席位须在 %d~%d 之间（当前去重后 %d 个）", roundtableMinSeats, roundtableMaxSeats, len(seats))
	}
	return seats, "", ""
}

func formatRoundtableParticipants(seats []RoundtableSeat) string {
	parts := make([]string, 0, len(seats))
	for _, s := range seats {
		if s.RoleBadge != "" && s.RoleBadge != s.Alias {
			parts = append(parts, fmt.Sprintf("@%s(%s)", s.Alias, s.RoleBadge))
		} else {
			parts = append(parts, fmt.Sprintf("@%s(%s)", s.Alias, s.Alias))
		}
	}
	return strings.Join(parts, "、")
}

func formatSinglePrevRoundEntry(msg RoundtableMessage, targetPhase string, perSeatBudget int) string {
	var body string
	switch msg.Kind {
	case "vote":
		if len(msg.Votes) > 0 {
			parts := make([]string, 0, len(msg.Votes))
			for _, v := range msg.Votes {
				choiceLabel := "保留"
				switch v.Choice {
				case "approve":
					choiceLabel = "赞成"
				case "reject":
					choiceLabel = "反对"
				}
				if v.Reason != "" {
					parts = append(parts, fmt.Sprintf("%s:%s(%s)", v.ProposalID, choiceLabel, v.Reason))
				} else {
					parts = append(parts, fmt.Sprintf("%s:%s", v.ProposalID, choiceLabel))
				}
			}
			body = "投票：" + strings.Join(parts, "；")
		} else {
			body = stripRoundtableProtocolNoise(msg.Content)
		}
	case "rebuttal":
		if targetPhase == roundtablePhaseFormalVote && (msg.FinalThought != "" || len(msg.Stances) > 0) {
			var parts []string
			if len(msg.Stances) > 0 {
				stParts := make([]string, 0, len(msg.Stances))
				for _, st := range msg.Stances {
					posLabel := "保留"
					switch st.Position {
					case "support":
						posLabel = "支持"
					case "oppose":
						posLabel = "反驳"
					}
					stParts = append(stParts, fmt.Sprintf("%s %s", posLabel, st.TargetSeat))
				}
				parts = append(parts, "表态："+strings.Join(stParts, "、"))
			}
			if msg.FinalThought != "" {
				parts = append(parts, "最终想法："+msg.FinalThought)
			}
			body = strings.Join(parts, "；")
		} else {
			body = stripRoundtableProtocolNoise(msg.Content)
		}
	default:
		body = stripRoundtableProtocolNoise(msg.Content)
	}
	if perSeatBudget > 0 {
		body = truncateUTF8Bytes(strings.TrimSpace(body), perSeatBudget)
	}
	return fmt.Sprintf("- @%s (%s): %s\n", msg.Alias, msg.RoleBadge, body)
}

func buildPrevRoundSummaryContextForSeatWithPhase(rt *CollabRoundtable, prevRound int, excludeSeatID string, targetPhase string) string {
	if rt == nil {
		return ""
	}
	collect := func(exclude string) []RoundtableMessage {
		var matched []RoundtableMessage
		for _, msg := range rt.Messages {
			if msg.Round != prevRound || (msg.Kind != "opinion" && msg.Kind != "rebuttal" && msg.Kind != "vote") {
				continue
			}
			if exclude != "" && msg.SeatID == exclude {
				continue
			}
			matched = append(matched, msg)
		}
		return matched
	}
	msgs := collect(excludeSeatID)
	if len(msgs) == 0 && excludeSeatID != "" {
		msgs = collect("")
	}
	if len(msgs) == 0 {
		return ""
	}
	// Equal per-seat byte budget so a single 16KB reply never starves subsequent seats.
	perSeatBudget := roundtableMaxNextCtxBytes / len(msgs)
	if perSeatBudget < 256 {
		perSeatBudget = 256
	}
	var sb strings.Builder
	for _, msg := range msgs {
		sb.WriteString(formatSinglePrevRoundEntry(msg, targetPhase, perSeatBudget))
	}
	return truncateUTF8Bytes(strings.TrimSpace(sb.String()), roundtableMaxNextCtxBytes)
}

func buildPrevRoundSummaryContextForSeat(rt *CollabRoundtable, prevRound int, excludeSeatID string) string {
	return buildPrevRoundSummaryContextForSeatWithPhase(rt, prevRound, excludeSeatID, "")
}

func buildPrevRoundSummaryContext(rt *CollabRoundtable, prevRound int) string {
	return buildPrevRoundSummaryContextForSeatWithPhase(rt, prevRound, "", "")
}

func formatRoundtableSeatPrompt(rt *CollabRoundtable, seat RoundtableSeat, round int, reqID string, phase string, prevRoundContext string, interjectText string) string {
	var sb strings.Builder
	phaseTitle := roundtablePhaseLabelFor(phase, round)
	fmt.Fprintf(&sb, "[%s] 【iFlyTerm 多模型圆桌 · 第 %d/%d 轮 · %s】\n", reqID, round, rt.MaxRounds, phaseTitle)
	if rt.Mode == roundtableModeReview {
		sb.WriteString("【只读评审约束】严禁修改源码、严禁执行写操作、严禁向其他会话发新 REQ；请直接在当前会话输出你的观点即可。\n")
	} else {
		sb.WriteString("【只读约束】受控头脑风暴：严禁修改源码、严禁执行写操作、严禁向其他会话发新 REQ；请直接在当前会话回复即可。\n")
	}
	if len(rt.Seats) > 0 {
		fmt.Fprintf(&sb, "【参会席位】%s\n", formatRoundtableParticipants(rt.Seats))
	}
	fmt.Fprintf(&sb, "【议题】%s\n", sanitizeRoundtableContent(rt.Topic))

	if cleanInterject := sanitizeRoundtableContent(interjectText); cleanInterject != "" {
		fmt.Fprintf(&sb, "\n【主持人（用户）最新插话/拍板】\n%s\n", cleanInterject)
	}

	switch {
	case phase == roundtablePhaseFormalVote:
		if strings.TrimSpace(prevRoundContext) != "" {
			prevLabel := round - 1
			if prevLabel < 1 {
				prevLabel = 1
			}
			fmt.Fprintf(&sb, "\n【第 %d 轮各席最终想法与表态摘要】\n%s\n", prevLabel, prevRoundContext)
		}
		if len(rt.VoteProposals) > 0 {
			sb.WriteString("\n【第 3 轮正式投票议案清单】\n")
			for _, p := range rt.VoteProposals {
				if p.Summary != "" {
					fmt.Fprintf(&sb, "- %s: %s（%s）\n", p.ProposalID, p.Title, p.Summary)
				} else {
					fmt.Fprintf(&sb, "- %s: %s\n", p.ProposalID, p.Title)
				}
			}
		}
		sb.WriteString("\n请针对上述每项议案逐一投出明确选票（赞成 / 反对 / 保留）并附一句话理由，严格按以下格式逐行输出：\n")
		sb.WriteString("P1: 赞成 | 理由：...\n")
		sb.WriteString("P2: 反对 | 理由：...\n")
		sb.WriteString("P3: 保留 | 理由：...\n")
	case round > 1 || strings.TrimSpace(prevRoundContext) != "" || strings.TrimSpace(interjectText) != "":
		if strings.TrimSpace(prevRoundContext) != "" {
			prevLabel := round - 1
			if prevLabel < 1 {
				prevLabel = 1
			}
			fmt.Fprintf(&sb, "\n【第 %d 轮其他席位观点】\n%s\n", prevLabel, prevRoundContext)
		}
		if strings.TrimSpace(interjectText) != "" {
			sb.WriteString("\n请围绕主持人的最新插话/拍板并结合前期讨论（含投票记录）作答，务必明确按以下结构输出（不要和稀泥）：\n")
			sb.WriteString("【认同】你赞同哪位席位的哪些观点及原因\n")
			sb.WriteString("【反驳/保留意见】你不同意哪位席位（请点名 @席位）的哪一点，给出反驳理由或保留意见\n")
			sb.WriteString("【我的最终想法】综合讨论后你定型的最终推荐方案\n")
		} else {
			sb.WriteString("\n请对在座其他席位的第 1 轮观点逐一显式表态（不要和稀泥），务必按以下结构输出：\n")
			sb.WriteString("【逐一表态】\n")
			sb.WriteString("- 支持 @席位：核心赞同点\n")
			sb.WriteString("- 反驳 @席位：具体分歧与依据\n")
			sb.WriteString("- 保留 @席位：尚需确认的风险点\n")
			sb.WriteString("【我的最终想法】综合各方观点后你最终坚持的方案与关键前提\n")
		}
	default:
		sb.WriteString("\n【独立盲述要求】本轮为第 1 轮独立观点阶段，请完全基于你自己的专业判断独立作答，严禁参考或迎合其他席位，建议按以下结构精炼输出（<=600字）：\n")
		sb.WriteString("1. 核心立场与结论\n")
		sb.WriteString("2. 关键依据/源码或风险证据\n")
		sb.WriteString("3. 建议方案与前提约束\n")
	}
	fmt.Fprintf(&sb, "\n回复首行请携带 [DONE %s] 以便圆桌自动归集。", reqID)
	return sb.String()
}

func (m *roundtableManager) defaultDeliverSeat(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return roundtableDeliverResult{Err: err}
		}
	}
	if m.mgr == nil {
		return roundtableDeliverResult{Err: errors.New("agy manager unavailable")}
	}
	if seat.HostHandle != "" {
		return roundtableDeliverResult{Err: errors.New("跨主机圆桌席位需通过联邦通道发送")}
	}
	if busy, _ := m.mgr.inspectLocalPeerMainBusy(seat.ConversationID, seat.WTPID, m.getCachedTitle); busy {
		// Pre-validate envelope before enqueuing into peerMailbox so hop/TTL/state violations
		// fail fast instead of sitting silently in the mailbox.
		if env != nil && m.mgr.peerState != nil {
			preDec := m.mgr.peerState.ValidateForQueue(env)
			if !preDec.Allow {
				return roundtableDeliverResult{
					Delivered:  false,
					Queued:     false,
					Dropped:    true,
					DropReason: preDec.DropReason,
				}
			}
		}
		_, _, dup, qerr := m.mgr.getPeerMailbox().Enqueue(seat.ConversationID, seat.WTPID, prompt, "", env, nil)
		if qerr != nil {
			return roundtableDeliverResult{Err: qerr}
		}
		if dup {
			return roundtableDeliverResult{Queued: true}
		}
		m.mgr.notify()
		return roundtableDeliverResult{Queued: true}
	}
	res, err := m.mgr.dispatchDirectPrompt(ctx, seat.ConversationID, seat.WTPID, prompt, "", "", env, m.getCachedTitle)
	if err != nil {
		// Consistent with DrainOnce: ErrBrokerAckTimeout means bytes were already handed to the broker
		// and peerState was committed, so keep the seat in thinking rather than falsely aborting it.
		if errors.Is(err, ErrBrokerAckTimeout) {
			return roundtableDeliverResult{Delivered: true}
		}
		return roundtableDeliverResult{Err: err}
	}
	return roundtableDeliverResult{
		Delivered:  res.Delivered,
		Dropped:    res.Dropped,
		DropReason: res.DropReason,
	}
}

func (m *roundtableManager) removeQueuedPromptByReqID(seat RoundtableSeat, reqID string) int {
	if m.mgr == nil || seat.HostHandle != "" || strings.TrimSpace(reqID) == "" {
		return 0
	}
	removedCount := m.mgr.getPeerMailbox().RemoveByReqID(seat.ConversationID, seat.WTPID, reqID)
	if m.mgr.queues != nil {
		for _, qItem := range m.mgr.queues.List(seat.ConversationID, seat.WTPID) {
			matches := false
			if qItem.PeerEnvelope != nil && strings.EqualFold(strings.TrimSpace(qItem.PeerEnvelope.ReqID), reqID) {
				matches = true
			} else if strings.Contains(strings.ToUpper(qItem.Text), "["+strings.ToUpper(reqID)+"]") {
				matches = true
			}
			if matches {
				if _, removed, _ := m.mgr.queues.Remove(seat.ConversationID, seat.WTPID, qItem.ID); removed {
					removedCount++
				}
			}
		}
	}
	return removedCount
}

func (m *roundtableManager) snapshotBaselinesOutsideLock(seats []RoundtableSeat) map[string]int {
	out := make(map[string]int, len(seats))
	if m == nil || (m.mgr == nil && m.getTranscriptFn == nil) {
		return out
	}
	for _, s := range seats {
		if s.HostHandle != "" || !isValidConvID(s.ConversationID) {
			continue
		}
		if parsed, perr := m.getParsedTranscript(s.ConversationID); perr == nil {
			out[s.SeatID] = len(parsed.items)
		}
	}
	return out
}

// evaluateRoundSettlementLocked inspects whether all seats in the current round have reached a
// settled state (replied | failed | timed_out | stopped | skipped) and decides the next transition.
// Caller MUST hold m.mu.
func (m *roundtableManager) evaluateRoundSettlementLocked(rt *CollabRoundtable) (roundSettlementAction, *RoundtableMessage, bool) {
	if rt == nil || rt.Status != roundtableStatusRunning || len(rt.Seats) == 0 {
		return settleNone, nil, false
	}
	repliedCount := 0
	failedCount := 0
	timedOutCount := 0
	for _, seat := range rt.Seats {
		if !isRoundtableSeatSettled(seat.State) {
			return settleNone, nil, false
		}
		switch seat.State {
		case roundtableSeatReplied:
			repliedCount++
		case roundtableSeatFailed:
			failedCount++
		case roundtableSeatTimedOut:
			timedOutCount++
		}
	}

	nowMs := m.now().UnixMilli()
	if repliedCount == 0 {
		m.clearRoundTimeoutLocked(rt.RoundtableID)
		m.cancelRoundContextLocked(rt.RoundtableID)
		var content string
		if failedCount > 0 && timedOutCount == 0 {
			rt.Status = roundtableStatusStopped
			content = "本轮所有席位均投递失败，已自动中止"
		} else {
			rt.Status = roundtableStatusTimedOut
			content = "本轮所有席位均未在时限内回复，已自动结束本轮"
		}
		msg := RoundtableMessage{
			MsgID:       fmt.Sprintf("m_%03d", len(rt.Messages)+1),
			Round:       rt.CurrentRound,
			Kind:        "system",
			Content:     content,
			CreatedAtMs: nowMs,
		}
		rt.Messages = append(rt.Messages, msg)
		rt.EventSeq++
		rt.UpdatedAtMs = nowMs
		return settleNone, &msg, true
	}

	// All seats in this round have settled; shift timer from RoundDeadlineMs to total TTL if staying RUNNING.
	m.scheduleRoundTimeoutLocked(rt)

	if rt.AutoAdvance && rt.RoundPhase != roundtablePhaseFollowup && rt.CurrentRound < rt.MaxRounds && repliedCount >= 2 {
		return settleAutoAdvance, nil, false
	}
	if rt.AutoConverge && repliedCount >= 1 {
		return settleAutoConverge, nil, false
	}
	return settleNone, nil, false
}

func (m *roundtableManager) triggerAutoConvergeAsync(rtID string) {
	if m == nil || strings.TrimSpace(rtID) == "" {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	closeCtx := m.closeCtx
	if closeCtx == nil {
		closeCtx = context.Background()
	}
	m.bgWG.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.bgWG.Done()
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[roundtable] recovered panic in auto-converge(%s): %v", rtID, r)
			}
		}()
		if closeCtx.Err() != nil || m.isClosed() {
			return
		}
		_, _, _, _ = m.Converge(closeCtx, rtID)
	}()
}

type roundtableDispatchTask struct {
	idx    int
	seat   RoundtableSeat
	reqID  string
	prompt string
	env    *PeerEnvelope
}

func (m *roundtableManager) launchSeatDeliveriesLocked(
	rt *CollabRoundtable,
	round int,
	tasks []roundtableDispatchTask,
	cancelPrior bool,
) {
	deliverFn := m.deliverSeatFn
	if deliverFn == nil {
		deliverFn = m.defaultDeliverSeat
	}
	rtID := rt.RoundtableID

	if m.roundContexts == nil {
		m.roundContexts = make(map[string]context.Context)
	}
	if m.roundCancels == nil {
		m.roundCancels = make(map[string]context.CancelFunc)
	}
	var parentCtx context.Context
	if cancelPrior {
		m.cancelRoundContextLocked(rtID)
		var parentCancel context.CancelFunc
		parentCtx, parentCancel = context.WithCancel(context.Background())
		m.roundContexts[rtID] = parentCtx
		m.roundCancels[rtID] = parentCancel
	} else {
		parentCtx = m.roundContexts[rtID]
		if parentCtx == nil || parentCtx.Err() != nil {
			m.cancelRoundContextLocked(rtID)
			var parentCancel context.CancelFunc
			parentCtx, parentCancel = context.WithCancel(context.Background())
			m.roundContexts[rtID] = parentCtx
			m.roundCancels[rtID] = parentCancel
		}
	}
	// Derive an independent child context from parentCtx so retries NEVER chain closures on
	// m.roundCancels[rtID]; defer dispatchCancel() detaches it immediately when delivery ends.
	dispatchCtx, dispatchCancel := context.WithCancel(parentCtx)

	go func() {
		defer dispatchCancel()
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[roundtable] recovered panic in fanOut(%s R%d): %v", rtID, round, r)
			}
		}()
		var wg sync.WaitGroup
		for _, tk := range tasks {
			task := tk
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() {
					if r := recover(); r != nil {
						log.Printf("[roundtable] recovered panic in seat deliver(%s): %v", task.reqID, r)
					}
				}()
				// Double-check state before calling deliverFn to prevent /stop race residual fan-out.
				m.mu.Lock()
				cur := m.items[rtID]
				stillActive := !m.closed && cur != nil && cur.Status == roundtableStatusRunning && cur.CurrentRound == round &&
					task.idx >= 0 && task.idx < len(cur.Seats) &&
					strings.EqualFold(cur.Seats[task.idx].LastReqID, task.reqID) &&
					isRoundtableSeatPendingWork(cur.Seats[task.idx].State)
				m.mu.Unlock()
				if !stillActive || dispatchCtx.Err() != nil {
					return
				}

				dCtx, cancel := context.WithTimeout(dispatchCtx, 10*time.Second)
				defer cancel()
				res := deliverFn(dCtx, task.seat, task.reqID, task.prompt, task.env)

				// Case 1: Delivery failed or dropped by peer guard -> immediately mark seat failed & settle round.
				if res.Err != nil || res.Dropped || (!res.Delivered && !res.Queued) {
					if res.Err != nil {
						log.Printf("[roundtable] seat deliver failed req=%s pid=%d: %v", task.reqID, task.seat.WTPID, res.Err)
					} else {
						log.Printf("[roundtable] seat deliver dropped req=%s pid=%d reason=%s", task.reqID, task.seat.WTPID, res.DropReason)
					}
					reason := readableDeliverFailureReason(res)
					m.handleSeatDeliveryFailure(rtID, round, task.seat.SeatID, task.reqID, reason)
					return
				}

				// Case 2: Target busy -> safely queued into peerMailbox.
				if res.Queued {
					m.mu.Lock()
					curAfter := m.items[rtID]
					shouldPurge := m.closed || curAfter == nil || curAfter.Status != roundtableStatusRunning || curAfter.CurrentRound != round
					var snap *CollabRoundtable
					if !shouldPurge {
						seatMatched := false
						for i := range curAfter.Seats {
							if curAfter.Seats[i].SeatID == task.seat.SeatID &&
								strings.EqualFold(curAfter.Seats[i].LastReqID, task.reqID) {
								seatMatched = true
								if isRoundtableSeatSettled(curAfter.Seats[i].State) {
									// P2-1 TOCTOU closure: seat already timed_out/stopped/failed/replied/skipped
									// before deliverFn returned Queued=true -> purge zombie mailbox item.
									shouldPurge = true
								} else if curAfter.Seats[i].State == roundtableSeatThinking &&
									!strings.EqualFold(curAfter.Seats[i].mailboxDispatchedReqID, task.reqID) {
									// Only transition thinking -> queued if mailbox drain hasn't ALREADY dispatched it.
									// Clear ThinkingStartedAtMs so mailbox queue wait time is NOT counted as thinking time.
									curAfter.Seats[i].State = roundtableSeatQueued
									curAfter.Seats[i].ThinkingStartedAtMs = 0
									curAfter.EventSeq++
									curAfter.UpdatedAtMs = m.now().UnixMilli()
									snap = cloneRoundtable(curAfter)
								}
								break
							}
						}
						if !seatMatched {
							// Seat removed or superseded by a newer retry reqID.
							shouldPurge = true
						}
					}
					m.mu.Unlock()
					// P0-2 & P2-1 TOCTOU closure: if /stop, /converge, round advance, seat timeout, or retry
					// raced while deliverFn was enqueuing into peerMailbox, retroactively remove it by reqID.
					if shouldPurge {
						m.removeQueuedPromptByReqID(task.seat, task.reqID)
						return
					}
					if snap != nil {
						m.persistOne(rtID, false)
						m.emitUpdate(snap, nil, task.seat.SeatID)
					}
				}
			}()
		}
		wg.Wait()
	}()
}

func (m *roundtableManager) handleSeatDeliveryFailure(rtID string, round int, seatID, reqID, reason string) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	cur := m.items[rtID]
	if cur == nil || cur.Status != roundtableStatusRunning || cur.CurrentRound != round {
		m.mu.Unlock()
		return
	}
	seatIdx := -1
	for i := range cur.Seats {
		if cur.Seats[i].SeatID == seatID && strings.EqualFold(cur.Seats[i].LastReqID, reqID) {
			seatIdx = i
			break
		}
	}
	if seatIdx < 0 || !isRoundtableSeatPendingWork(cur.Seats[seatIdx].State) {
		m.mu.Unlock()
		return
	}

	nowMs := m.now().UnixMilli()
	cur.Seats[seatIdx].State = roundtableSeatFailed
	cur.Seats[seatIdx].ErrorReason = reason
	failMsg := RoundtableMessage{
		MsgID:       fmt.Sprintf("m_%03d", len(cur.Messages)+1),
		Round:       round,
		SeatID:      cur.Seats[seatIdx].SeatID,
		Alias:       cur.Seats[seatIdx].Alias,
		RoleBadge:   cur.Seats[seatIdx].RoleBadge,
		ColorSlot:   cur.Seats[seatIdx].ColorSlot,
		Kind:        "system",
		Content:     fmt.Sprintf("@%s 第 %d 轮投递失败：%s", cur.Seats[seatIdx].Alias, round, reason),
		ReqID:       reqID,
		CreatedAtMs: nowMs,
	}
	cur.Messages = append(cur.Messages, failMsg)
	cur.EventSeq++
	cur.UpdatedAtMs = nowMs

	failSnap := cloneRoundtable(cur)
	action, settleMsg, _ := m.evaluateRoundSettlementLocked(cur)
	var settleSnap *CollabRoundtable
	if settleMsg != nil {
		settleSnap = cloneRoundtable(cur)
	}
	m.mu.Unlock()

	m.persistOne(rtID, false)
	m.emitUpdate(failSnap, &failMsg, seatID)
	if settleMsg != nil && settleSnap != nil {
		m.emitUpdate(settleSnap, settleMsg, "")
	}

	switch action {
	case settleAutoAdvance:
		if advSnap, ok := m.tryAutoAdvance(rtID, round); ok && advSnap != nil {
			m.emitUpdate(advSnap, nil, "")
		}
	case settleAutoConverge:
		m.triggerAutoConvergeAsync(rtID)
	}
}

// OnSeatDispatchedFromMailbox is invoked by agy_queue.go DrainOnce after a queued [RT-...]
// prompt is actually written into the target seat's ConPTY.
// Lock-order safe: NEVER called while holding agyQueueStore.mu or peerMailbox.mu.
func (m *roundtableManager) OnSeatDispatchedFromMailbox(reqID string) {
	if m == nil || strings.TrimSpace(reqID) == "" {
		return
	}
	rtID, round, seatID, ok := parseRoundtableReqID(reqID)
	if !ok {
		return
	}

	m.mu.Lock()
	rt := m.items[rtID]
	if rt == nil || rt.Status != roundtableStatusRunning || rt.CurrentRound != round {
		m.mu.Unlock()
		return
	}
	var convID string
	var prevBaseline int
	matched := false
	for i := range rt.Seats {
		if rt.Seats[i].SeatID == seatID && strings.EqualFold(rt.Seats[i].LastReqID, reqID) {
			convID = rt.Seats[i].ConversationID
			prevBaseline = rt.Seats[i].BaselineItems
			matched = true
			break
		}
	}
	m.mu.Unlock()
	if !matched {
		return
	}

	// Refresh baseline outside m.mu without skipping past an already-written reqID entry.
	newBaseline := prevBaseline
	if isValidConvID(convID) {
		if parsed, perr := m.getParsedTranscript(convID); perr == nil {
			upperReq := strings.ToUpper(strings.TrimSpace(reqID))
			startIdx := prevBaseline
			if startIdx < 0 {
				startIdx = 0
			}
			firstReqIdx := -1
			for j := startIdx; j < len(parsed.items); j++ {
				if strings.Contains(strings.ToUpper(parsed.items[j].Content), upperReq) {
					firstReqIdx = j
					break
				}
			}
			if firstReqIdx >= 0 {
				if firstReqIdx > newBaseline {
					newBaseline = firstReqIdx
				}
			} else if len(parsed.items) > newBaseline {
				newBaseline = len(parsed.items)
			}
		}
	}

	m.mu.Lock()
	rt = m.items[rtID]
	if rt == nil || rt.Status != roundtableStatusRunning || rt.CurrentRound != round {
		m.mu.Unlock()
		return
	}
	nowMs := m.now().UnixMilli()
	var snap *CollabRoundtable
	for i := range rt.Seats {
		if rt.Seats[i].SeatID == seatID && strings.EqualFold(rt.Seats[i].LastReqID, reqID) {
			rt.Seats[i].mailboxDispatchedReqID = reqID
			if rt.Seats[i].State == roundtableSeatQueued || rt.Seats[i].State == roundtableSeatThinking {
				rt.Seats[i].State = roundtableSeatThinking
				// Reset thinking_started_at_ms from actual terminal dispatch time (excluding mailbox wait).
				rt.Seats[i].ThinkingStartedAtMs = nowMs
				if newBaseline > rt.Seats[i].BaselineItems {
					rt.Seats[i].BaselineItems = newBaseline
				}
				desiredDeadline := nowMs + int64(rt.RoundTimeoutSec)*1000
				ttlCap := rt.ttlDeadlineMs()
				if ttlCap > 0 && desiredDeadline > ttlCap {
					desiredDeadline = ttlCap
				}
				if desiredDeadline > rt.RoundDeadlineMs {
					rt.RoundDeadlineMs = desiredDeadline
				}
				if ttlCap > 0 && rt.RoundDeadlineMs > ttlCap {
					rt.RoundDeadlineMs = ttlCap
				}
				m.scheduleRoundTimeoutLocked(rt)
				m.ensureBgCollectorLocked()
				rt.EventSeq++
				rt.UpdatedAtMs = nowMs
				snap = cloneRoundtable(rt)
			}
			break
		}
	}
	m.mu.Unlock()

	if snap != nil {
		m.persistOne(rtID, false)
		m.emitUpdate(snap, nil, seatID)
	}
}

// OnSeatDroppedFromMailbox is invoked by agy_queue.go DrainOnce if a queued [RT-...] prompt
// is dropped at drain time (e.g. expired_ttl while waiting in mailbox).
func (m *roundtableManager) OnSeatDroppedFromMailbox(reqID, dropReason string) {
	if m == nil || strings.TrimSpace(reqID) == "" {
		return
	}
	rtID, round, seatID, ok := parseRoundtableReqID(reqID)
	if !ok {
		return
	}
	reason := readableDeliverFailureReason(roundtableDeliverResult{
		Dropped:    true,
		DropReason: dropReason,
	})
	m.handleSeatDeliveryFailure(rtID, round, seatID, reqID, reason)
}

func (m *roundtableManager) fanOutRoundLocked(
	ctx context.Context,
	rt *CollabRoundtable,
	round int,
	phase string,
	prevRound int,
	interjectText string,
	targetSeatIDs map[string]bool,
	baselines map[string]int,
) {
	nowMs := m.now().UnixMilli()
	m.clearSpeakTimerLocked(rt.RoundtableID)
	rt.ActiveSpeakerSeatID = ""
	rt.SpeakQueue = []string{}
	rt.CurrentRound = round
	if strings.TrimSpace(phase) == "" {
		phase = defaultRoundPhaseForState(roundtableStatusRunning, round)
	}
	rt.RoundPhase = phase
	desiredDeadline := nowMs + int64(rt.RoundTimeoutSec)*1000
	if ttlCap := rt.ttlDeadlineMs(); ttlCap > 0 && desiredDeadline > ttlCap {
		desiredDeadline = ttlCap
	}
	rt.RoundDeadlineMs = desiredDeadline
	rt.UpdatedAtMs = nowMs

	tasks := make([]roundtableDispatchTask, 0, len(rt.Seats))
	for i := range rt.Seats {
		seatNum := i + 1
		// Reset per-round speak queue metrics & buffered thought for clean round start.
		rt.Seats[i].QueuePosition = 0
		rt.Seats[i].ThoughtCompletedAtMs = 0
		rt.Seats[i].SpokenAtMs = 0
		rt.Seats[i].ThinkingDurationMs = 0
		rt.Seats[i].SpeakOrder = 0
		rt.Seats[i].BufferedThought = nil
		if len(targetSeatIDs) > 0 && !targetSeatIDs[rt.Seats[i].SeatID] {
			rt.Seats[i].State = roundtableSeatSkipped
			rt.Seats[i].ThinkingStartedAtMs = 0
			rt.Seats[i].ErrorReason = ""
			rt.Seats[i].LastReqID = ""
			rt.Seats[i].mailboxDispatchedReqID = ""
			continue
		}
		reqID := roundtableReqID(rt.RoundtableID, round, seatNum)
		rt.Seats[i].State = roundtableSeatThinking
		rt.Seats[i].ThinkingStartedAtMs = nowMs
		rt.Seats[i].ErrorReason = ""
		rt.Seats[i].LastReqID = reqID
		rt.Seats[i].mailboxDispatchedReqID = ""
		if baselines != nil {
			if b, ok := baselines[rt.Seats[i].SeatID]; ok {
				rt.Seats[i].BaselineItems = b
			}
		}
		prevCtx := ""
		if prevRound > 0 {
			prevCtx = buildPrevRoundSummaryContextForSeatWithPhase(rt, prevRound, rt.Seats[i].SeatID, phase)
		}
		prompt := formatRoundtableSeatPrompt(rt, rt.Seats[i], round, reqID, phase, prevCtx, interjectText)
		env := &PeerEnvelope{
			MsgID:       "rtmsg_" + randomHexToken(6),
			ReqID:       reqID,
			Kind:        "req",
			HopCount:    0, // 0-based inbound hop: host coordinator sends hop 0 -> seat lands at effHopCount=1 -> secondary cascade blocked
			MaxHops:     1,
			CreatedAtMs: nowMs,
			TTLSec:      rt.RoundTimeoutSec + 60,
		}
		tasks = append(tasks, roundtableDispatchTask{
			idx:    i,
			seat:   rt.Seats[i],
			reqID:  reqID,
			prompt: prompt,
			env:    env,
		})
	}

	m.scheduleRoundTimeoutLocked(rt)
	m.ensureBgCollectorLocked()
	m.launchSeatDeliveriesLocked(rt, round, tasks, true)
	_ = ctx
}

// Create validates guardrails, persists the roundtable, fans out Round 1 concurrently, and returns 201 payload.
func (m *roundtableManager) Create(ctx context.Context, req createRoundtableRequest) (*CollabRoundtable, int, string, string) {
	topic := strings.TrimSpace(req.Topic)
	if topic == "" {
		return nil, http.StatusBadRequest, "empty_topic", "圆桌议题不能为空"
	}
	if len(topic) > 4096 {
		return nil, http.StatusBadRequest, "topic_too_long", "圆桌议题长度超出 4 KB 限制"
	}
	cleanTopic := sanitizeRoundtableContent(topic)
	if cleanTopic == "" {
		return nil, http.StatusBadRequest, "empty_topic", "圆桌议题不能为空"
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = roundtableModeReview
	}
	if mode != roundtableModeReview && mode != roundtableModeBrainstorm {
		return nil, http.StatusBadRequest, "invalid_mode", "不支持的圆桌讨论模式"
	}
	maxRounds := req.MaxRounds
	if maxRounds == 0 {
		maxRounds = roundtableDefaultMaxRounds
	}
	if maxRounds < 1 || maxRounds > roundtableHardMaxRounds {
		return nil, http.StatusBadRequest, "invalid_max_rounds", fmt.Sprintf("讨论轮数须在 1~%d 之间", roundtableHardMaxRounds)
	}
	timeoutSec := req.RoundTimeoutSec
	if timeoutSec == 0 {
		timeoutSec = roundtableDefaultTimeoutSec
	}
	if timeoutSec < roundtableMinTimeoutSec || timeoutSec > roundtableMaxTimeoutSec {
		return nil, http.StatusBadRequest, "invalid_round_timeout", fmt.Sprintf("单轮超时时间须在 %d~%d 秒之间", roundtableMinTimeoutSec, roundtableMaxTimeoutSec)
	}

	autoAdvance := true
	if req.AutoAdvance != nil {
		autoAdvance = *req.AutoAdvance
	}
	autoConverge := autoAdvance
	if req.AutoConverge != nil {
		autoConverge = *req.AutoConverge
	}

	seats, errCode, errMsg := m.resolveSeats(req.Selectors)
	if errCode != "" {
		return nil, http.StatusBadRequest, errCode, errMsg
	}

	pacingMs := m.defaultSpeakPacingMs
	if req.SpeakPacingMs != nil {
		pacingMs = *req.SpeakPacingMs
		if pacingMs < 0 {
			pacingMs = 0
		}
		if pacingMs > roundtableMaxSpeakPacingMs {
			pacingMs = roundtableMaxSpeakPacingMs
		}
	}

	nowMs := m.now().UnixMilli()
	rtID := "rt_" + randomHexToken(4)
	topicMsg := RoundtableMessage{
		MsgID:       "m_001",
		Round:       1,
		Kind:        "topic",
		Content:     cleanTopic,
		CreatedAtMs: nowMs,
	}
	rt := &CollabRoundtable{
		RoundtableID:        rtID,
		SchemaVersion:       roundtableSchemaVersionV3,
		Topic:               cleanTopic,
		Mode:                mode,
		Status:              roundtableStatusRunning,
		RoundPhase:          roundtablePhaseInitialOpinions,
		CurrentRound:        1,
		MaxRounds:           maxRounds,
		AutoAdvance:         autoAdvance,
		AutoConverge:        autoConverge,
		EventSeq:            1,
		RoundTimeoutSec:     timeoutSec,
		RoundDeadlineMs:     nowMs + int64(timeoutSec)*1000,
		CreatedAtMs:         nowMs,
		UpdatedAtMs:         nowMs,
		TTLAnchorMs:         nowMs,
		SpeakQueue:          []string{},
		ActiveSpeakerSeatID: "",
		SpeakPacingMs:       pacingMs,
		Seats:               seats,
		Messages:            []RoundtableMessage{topicMsg},
	}

	m.mu.Lock()
	m.items[rtID] = rt
	m.fanOutRoundLocked(ctx, rt, 1, roundtablePhaseInitialOpinions, 0, "", nil, nil)
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	m.persistOne(rtID, false)
	m.emitUpdate(snap, &topicMsg, "")
	return snap, http.StatusCreated, "", ""
}

func sanitizeRoundtableContent(raw string) string {
	s := strings.TrimSpace(redactDoctorBundle(sanitizeBracketedPaste(raw), nil))
	return truncateUTF8Bytes(s, roundtableMaxMsgBytes)
}

var (
	debateSectionAgreeRe    = regexp.MustCompile(`^(?:(?:[-*•·]+|\d+[.)、])\s+)?(?:#{1,4}\s*|\*\*)?(?:【\s*(?:认同|赞同|共识)\s*】\s*[：:]?|(?:认同|赞同)\s*[：:])(?:\*\*)?\s*(.*)$`)
	debateSectionDisagreeRe = regexp.MustCompile(`^(?:(?:[-*•·]+|\d+[.)、])\s+)?(?:#{1,4}\s*|\*\*)?(?:【\s*(?:反驳\s*/\s*保留意见|保留意见\s*/\s*反驳|反驳|保留意见|不同意见|质疑|分歧)\s*】\s*[：:]?|(?:反驳\s*/\s*保留意见|反驳|保留意见|不同意见)\s*[：:])(?:\*\*)?\s*(.*)$`)
	debateSectionAddRe      = regexp.MustCompile(`^(?:(?:[-*•·]+|\d+[.)、])\s+)?(?:#{1,4}\s*|\*\*)?(?:【\s*(?:补充与最终建议|补充建议|补充|最终建议|建议方案)\s*】\s*[：:]?|(?:补充与最终建议|补充建议|补充|最终建议)\s*[：:])(?:\*\*)?\s*(.*)$`)
	listBulletPrefixRe      = regexp.MustCompile(`^(?:[-*•·]+|\d+[.)、])\s+`)
)

func cleanDebateLineItem(line string) string {
	s := strings.TrimSpace(line)
	s = listBulletPrefixRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

// extractDebateSections parses structured 【认同】 / 【反驳/保留意见】 / 【补充与最终建议】
// segments from a rebuttal reply. Returns nil when none are present so clients fall back to raw Content.
func extractDebateSections(content string) *RoundtableDebateSections {
	norm := strings.ReplaceAll(strings.TrimSpace(content), "\r\n", "\n")
	if norm == "" {
		return nil
	}
	lines := strings.Split(norm, "\n")
	sec := &RoundtableDebateSections{}
	cur := "" // "agree" | "disagree" | "add"

	appendItem := func(bucket, item string) {
		item = cleanDebateLineItem(item)
		if item == "" {
			return
		}
		switch bucket {
		case "agree":
			sec.Agrees = append(sec.Agrees, item)
		case "disagree":
			sec.Disagrees = append(sec.Disagrees, item)
		case "add":
			sec.Additions = append(sec.Additions, item)
		}
	}

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		// Strip leading [DONE RT-...] prefix if placed on the same line as a section heading.
		if loc := roundtableDoneTagTextRe.FindStringIndex(line); loc != nil {
			line = strings.TrimSpace(line[loc[1]:])
			if line == "" {
				continue
			}
		}
		if m := debateSectionAgreeRe.FindStringSubmatch(line); len(m) == 2 {
			cur = "agree"
			appendItem(cur, m[1])
			continue
		}
		if m := debateSectionDisagreeRe.FindStringSubmatch(line); len(m) == 2 {
			cur = "disagree"
			appendItem(cur, m[1])
			continue
		}
		if m := debateSectionAddRe.FindStringSubmatch(line); len(m) == 2 {
			cur = "add"
			appendItem(cur, m[1])
			continue
		}
		if cur != "" {
			appendItem(cur, line)
		}
	}

	if len(sec.Agrees) == 0 && len(sec.Disagrees) == 0 && len(sec.Additions) == 0 {
		return nil
	}
	return sec
}

type timeoutEvalResult struct {
	changed       bool
	timedOutSeats []RoundtableSeat
	action        roundSettlementAction
	settleMsg     *RoundtableMessage
	round         int
}

func (m *roundtableManager) evaluateTimeoutsLocked(rt *CollabRoundtable) timeoutEvalResult {
	var out timeoutEvalResult
	if rt == nil || rt.Status != roundtableStatusRunning {
		return out
	}
	nowMs := m.now().UnixMilli()
	if ttlCap := rt.ttlDeadlineMs(); ttlCap > 0 && nowMs >= ttlCap {
		// Flush already-completed buffered thoughts FIRST so zero completed replies are lost
		// and no seat remains in illegal speaking/queued_to_speak state after TIMED_OUT!
		m.flushBufferedThoughtsLocked(rt)
		for i := range rt.Seats {
			if isRoundtableSeatPendingWork(rt.Seats[i].State) {
				out.timedOutSeats = append(out.timedOutSeats, rt.Seats[i])
				rt.Seats[i].State = roundtableSeatTimedOut
			}
		}
		rt.Status = roundtableStatusTimedOut
		rt.EventSeq++
		rt.UpdatedAtMs = nowMs
		m.clearRoundTimeoutLocked(rt.RoundtableID)
		m.clearSpeakTimerLocked(rt.RoundtableID)
		if m.advancingGen != nil {
			m.advancingGen[rt.RoundtableID]++
		}
		m.cancelRoundContextLocked(rt.RoundtableID)
		out.changed = true
		return out
	}
	if rt.RoundDeadlineMs > 0 && nowMs >= rt.RoundDeadlineMs {
		// Single-round deadline ONLY times out pending/queued/thinking seats — NEVER kills queued_to_speak or speaking!
		for i := range rt.Seats {
			if isRoundtableSeatPendingWork(rt.Seats[i].State) {
				out.timedOutSeats = append(out.timedOutSeats, rt.Seats[i])
				rt.Seats[i].State = roundtableSeatTimedOut
				out.changed = true
			}
		}
		if out.changed {
			rt.EventSeq++
			rt.UpdatedAtMs = nowMs
			action, settleMsg, _ := m.evaluateRoundSettlementLocked(rt)
			out.action = action
			out.settleMsg = settleMsg
			out.round = rt.CurrentRound
			if rt.Status != roundtableStatusRunning {
				m.clearRoundTimeoutLocked(rt.RoundtableID)
			}
		}
	}
	return out
}

func (m *roundtableManager) purgeTimedOutSeatMailboxes(seats []RoundtableSeat) {
	for _, seat := range seats {
		if seat.LastReqID != "" {
			m.removeQueuedPromptByReqID(seat, seat.LastReqID)
		}
	}
}

type transcriptReplyCandidate struct {
	rtID          string
	round         int
	seatID        string
	convID        string
	lastReqID     string
	baselineItems int
}

type harvestedSeatReply struct {
	cand       transcriptReplyCandidate
	content    string
	totalItems int
}

// extractRoundtableSeatReply strictly harvests only an assistant reply belonging to reqID:
//  1. If a user prompt containing reqID appears at/after baseline, harvest the latest finished
//     assistant item strictly AFTER that user prompt (prevents harvesting unrelated Stop replies
//     from a busy seat that just finished a prior task before its queued roundtable prompt ran).
//  2. Otherwise, ONLY accept a finished assistant item at/after baseline whose content explicitly
//     carries reqID.
func extractRoundtableSeatReply(items []AgyChatItem, baseline int, reqID string, runState string) (string, bool) {
	if baseline < 0 {
		baseline = 0
	}
	if len(items) <= baseline {
		return "", false
	}
	upperReqID := strings.ToUpper(strings.TrimSpace(reqID))
	if upperReqID == "" {
		return "", false
	}

	promptIdx := -1
	for j := len(items) - 1; j >= baseline; j-- {
		it := items[j]
		if it.Role == "user" && strings.Contains(strings.ToUpper(it.Content), upperReqID) {
			promptIdx = j
			break
		}
	}

	lastAssist := ""
	if promptIdx >= baseline {
		for j := len(items) - 1; j > promptIdx; j-- {
			it := items[j]
			if it.Role == "assistant" && it.Status != "running" && strings.TrimSpace(it.Content) != "" {
				lastAssist = strings.TrimSpace(it.Content)
				break
			}
		}
	} else {
		for j := len(items) - 1; j >= baseline; j-- {
			it := items[j]
			if it.Role == "assistant" && it.Status != "running" &&
				strings.TrimSpace(it.Content) != "" &&
				strings.Contains(strings.ToUpper(it.Content), upperReqID) {
				lastAssist = strings.TrimSpace(it.Content)
				break
			}
		}
	}
	if lastAssist == "" {
		return "", false
	}
	if runState == stateRunning && !strings.Contains(strings.ToUpper(lastAssist), upperReqID) {
		return "", false
	}
	return lastAssist, true
}

type collectedRoundtableDelta struct {
	snap          *CollabRoundtable
	latestMsg     *RoundtableMessage
	changedSeatID string
}

// collectTranscriptReplies inspects thinking seats OUTSIDE m.mu (avoiding disk I/O under lock),
// then briefly re-locks to idempotently commit harvested replies, triggers AutoAdvance / AutoConverge
// if eligible, and persists outside m.mu.
func (m *roundtableManager) collectTranscriptReplies(filterRTIDs map[string]bool) []collectedRoundtableDelta {
	if m == nil || (m.mgr == nil && m.getTranscriptFn == nil) {
		return nil
	}
	m.mu.Lock()
	var cands []transcriptReplyCandidate
	for _, rt := range m.items {
		if rt == nil || rt.Status != roundtableStatusRunning {
			continue
		}
		if len(filterRTIDs) > 0 && !filterRTIDs[rt.RoundtableID] {
			continue
		}
		for _, seat := range rt.Seats {
			if seat.State != roundtableSeatThinking || seat.HostHandle != "" || !isValidConvID(seat.ConversationID) {
				continue
			}
			cands = append(cands, transcriptReplyCandidate{
				rtID:          rt.RoundtableID,
				round:         rt.CurrentRound,
				seatID:        seat.SeatID,
				convID:        seat.ConversationID,
				lastReqID:     seat.LastReqID,
				baselineItems: seat.BaselineItems,
			})
		}
	}
	m.mu.Unlock()

	if len(cands) == 0 {
		return nil
	}

	// Perform transcript parsing completely outside m.mu.
	var harvested []harvestedSeatReply
	for _, c := range cands {
		parsed, err := m.getParsedTranscript(c.convID)
		if err != nil || len(parsed.items) <= c.baselineItems {
			continue
		}
		lastAssist, ok := extractRoundtableSeatReply(parsed.items, c.baselineItems, c.lastReqID, parsed.runState)
		if !ok {
			continue
		}
		harvested = append(harvested, harvestedSeatReply{
			cand:       c,
			content:    lastAssist,
			totalItems: len(parsed.items),
		})
	}
	if len(harvested) == 0 {
		return nil
	}

	type autoAdvanceCandidate struct {
		rtID  string
		round int
	}

	m.mu.Lock()
	changedIDs := make(map[string]bool)
	skipIndexByRT := make(map[string]bool)
	lastMsgByRT := make(map[string]*RoundtableMessage)
	lastSeatByRT := make(map[string]string)
	actionByRT := make(map[string]roundSettlementAction)
	roundByRT := make(map[string]int)
	for _, h := range harvested {
		rt := m.items[h.cand.rtID]
		if rt == nil || rt.Status != roundtableStatusRunning || rt.CurrentRound != h.cand.round {
			continue
		}
		idx := -1
		for i := range rt.Seats {
			if rt.Seats[i].SeatID == h.cand.seatID &&
				rt.Seats[i].State == roundtableSeatThinking &&
				strings.EqualFold(rt.Seats[i].LastReqID, h.cand.lastReqID) {
				idx = i
				break
			}
		}
		if idx < 0 {
			continue
		}
		out := m.enqueueSeatThoughtLocked(rt, idx, h.cand.lastReqID, h.content, h.totalItems, false)
		if !out.Changed {
			continue
		}
		changedIDs[rt.RoundtableID] = true
		if prevSkip, exists := skipIndexByRT[rt.RoundtableID]; !exists {
			skipIndexByRT[rt.RoundtableID] = out.PersistSkipIx
		} else {
			skipIndexByRT[rt.RoundtableID] = prevSkip && out.PersistSkipIx
		}
		lastSeatByRT[rt.RoundtableID] = rt.Seats[idx].SeatID
		if out.SettleMsg != nil {
			cp := cloneRoundtableMessage(*out.SettleMsg)
			lastMsgByRT[rt.RoundtableID] = &cp
		} else if out.CommittedMsg != nil {
			cp := cloneRoundtableMessage(*out.CommittedMsg)
			lastMsgByRT[rt.RoundtableID] = &cp
		}
		if out.Action != settleNone {
			actionByRT[rt.RoundtableID] = out.Action
			roundByRT[rt.RoundtableID] = out.Round
		}
	}

	var updated []collectedRoundtableDelta
	var toAdvance []autoAdvanceCandidate
	var toConverge []string
	updatedIndex := make(map[string]int, len(changedIDs))
	for rtID := range changedIDs {
		rt := m.items[rtID]
		if rt == nil {
			continue
		}
		switch actionByRT[rtID] {
		case settleAutoAdvance:
			toAdvance = append(toAdvance, autoAdvanceCandidate{rtID: rtID, round: roundByRT[rtID]})
		case settleAutoConverge:
			toConverge = append(toConverge, rtID)
		}
		updatedIndex[rtID] = len(updated)
		updated = append(updated, collectedRoundtableDelta{
			snap:          cloneRoundtable(rt),
			latestMsg:     lastMsgByRT[rtID],
			changedSeatID: lastSeatByRT[rtID],
		})
	}
	m.mu.Unlock()

	for _, u := range updated {
		rtID := u.snap.RoundtableID
		m.persistOne(rtID, skipIndexByRT[rtID])
		m.emitUpdate(u.snap, u.latestMsg, u.changedSeatID)
	}
	for _, adv := range toAdvance {
		if advSnap, ok := m.tryAutoAdvance(adv.rtID, adv.round); ok && advSnap != nil {
			m.emitUpdate(advSnap, nil, "")
			if idx, exists := updatedIndex[adv.rtID]; exists {
				updated[idx].snap = advSnap
			}
		}
	}
	for _, rtID := range toConverge {
		m.triggerAutoConvergeAsync(rtID)
	}
	return updated
}

// OnSeatStopped is triggered asynchronously from /api/agy/hook when a non-subagent session emits Stop,
// proactively harvesting its roundtable reply (or poking queued mailbox drain) and broadcasting updates.
func (m *roundtableManager) OnSeatStopped(wtPID uint32, convID string) {
	if m == nil || (wtPID == 0 && strings.TrimSpace(convID) == "") {
		return
	}
	cid := strings.TrimSpace(convID)
	m.mu.Lock()
	matched := make(map[string]bool)
	hasQueuedMatch := false
	for _, rt := range m.items {
		if rt == nil || rt.Status != roundtableStatusRunning {
			continue
		}
		for _, seat := range rt.Seats {
			if seat.HostHandle != "" {
				continue
			}
			isSeat := (wtPID > 0 && seat.WTPID == wtPID) || (cid != "" && strings.EqualFold(seat.ConversationID, cid))
			if !isSeat {
				continue
			}
			if seat.State == roundtableSeatThinking {
				matched[rt.RoundtableID] = true
				break
			}
			if seat.State == roundtableSeatQueued {
				hasQueuedMatch = true
			}
		}
	}
	m.mu.Unlock()

	if hasQueuedMatch && m.mgr != nil && m.mgr.queues != nil {
		m.mgr.queues.poke()
	}
	if len(matched) == 0 {
		return
	}
	_ = m.collectTranscriptReplies(matched)
}

func (m *roundtableManager) canAutoAdvanceLocked(rt *CollabRoundtable) bool {
	if rt == nil || !rt.AutoAdvance || rt.Status != roundtableStatusRunning ||
		rt.RoundPhase == roundtablePhaseFollowup || rt.RoundPhase == roundtablePhasePreparingVote ||
		rt.CurrentRound >= rt.MaxRounds {
		return false
	}
	if ttlCap := rt.ttlDeadlineMs(); ttlCap > 0 && m.now().UnixMilli() >= ttlCap {
		return false
	}
	if len(rt.Seats) == 0 {
		return false
	}
	repliedCount := 0
	for _, seat := range rt.Seats {
		if !isRoundtableSeatSettled(seat.State) {
			return false
		}
		if seat.State == roundtableSeatReplied {
			repliedCount++
		}
	}
	return repliedCount >= 2
}

// tryAutoAdvance refreshes each seat's transcript BaselineItems OUTSIDE m.mu before advancing
// to expectedRound+1 so R1 replies can NEVER be re-harvested as R2 replies.
// When advancing from Round 2 -> Round 3, routes through single-flight preparing_vote proposal extraction.
func (m *roundtableManager) tryAutoAdvance(rtID string, expectedRound int) (*CollabRoundtable, bool) {
	m.mu.Lock()
	rt := m.items[rtID]
	if !m.canAutoAdvanceLocked(rt) || rt.CurrentRound != expectedRound {
		m.mu.Unlock()
		return nil, false
	}
	isR2ToR3 := expectedRound == 2 && rt.MaxRounds >= 3
	seatsCopy := append([]RoundtableSeat(nil), rt.Seats...)
	m.mu.Unlock()

	if isR2ToR3 {
		_, ok, _, _, _ := m.prepareVoteAndAdvanceToR3(context.Background(), rtID, false)
		// prepareVoteAndAdvanceToR3 already persisted & emitted the preparing_vote snapshot;
		// return nil snap so callers do not emit a duplicate identical preparing_vote frame (P2-3).
		return nil, ok
	}

	baselines := m.snapshotBaselinesOutsideLock(seatsCopy)

	m.mu.Lock()
	rt = m.items[rtID]
	if !m.canAutoAdvanceLocked(rt) || rt.CurrentRound != expectedRound {
		m.mu.Unlock()
		return nil, false
	}
	nextRound := rt.CurrentRound + 1
	nextPhase := defaultRoundPhaseForState(roundtableStatusRunning, nextRound)
	rt.EventSeq++
	m.fanOutRoundLocked(context.Background(), rt, nextRound, nextPhase, rt.CurrentRound, "", nil, baselines)
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	m.persistOne(rtID, false)
	return snap, true
}

// OnPeerReply records a seat reply arriving via peer send (`[DONE RT-<id>-R<n>-S<idx>] ...`).
// When enforceSender is true, local seat replies MUST match srcPID or srcConvID to prevent spoofing.
func (m *roundtableManager) OnPeerReply(reqID, content string, srcPID uint32, srcConvID string, enforceSender bool) bool {
	if m == nil {
		return false
	}
	rtID, round, seatID, ok := parseRoundtableReqID(reqID)
	if !ok {
		return false
	}
	return m.RecordSeatReply(rtID, round, seatID, reqID, content, srcPID, srcConvID, enforceSender)
}

func (m *roundtableManager) RecordSeatReply(rtID string, round int, seatID, reqID, content string, srcPID uint32, srcConvID string, enforceSender bool) bool {
	m.mu.Lock()
	rt := m.items[rtID]
	if rt == nil || rt.Status != roundtableStatusRunning {
		m.mu.Unlock()
		return false
	}
	// Strictly require reply round to match current active round (prevent stale R1 / forged R99 pollution).
	if round != rt.CurrentRound {
		m.mu.Unlock()
		return false
	}
	idx := -1
	for i := range rt.Seats {
		if rt.Seats[i].SeatID == seatID && strings.EqualFold(rt.Seats[i].LastReqID, reqID) {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return false
	}
	// Sender authenticity check for local seats: prevent another session from spoofing a seat's reply.
	if enforceSender && rt.Seats[idx].HostHandle == "" {
		pidMatch := srcPID > 0 && rt.Seats[idx].WTPID > 0 && srcPID == rt.Seats[idx].WTPID
		cidMatch := strings.TrimSpace(srcConvID) != "" && rt.Seats[idx].ConversationID != "" &&
			strings.EqualFold(strings.TrimSpace(srcConvID), strings.TrimSpace(rt.Seats[idx].ConversationID))
		if !pidMatch && !cidMatch {
			m.mu.Unlock()
			return false
		}
	}

	out := m.enqueueSeatThoughtLocked(rt, idx, reqID, content, 0, true)
	if !out.Accepted {
		m.mu.Unlock()
		return false
	}
	if !out.Changed {
		m.mu.Unlock()
		return true
	}

	curRound := rt.CurrentRound
	latestMsg := out.CommittedMsg
	if out.SettleMsg != nil {
		latestMsg = out.SettleMsg
	}
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	m.persistOne(rtID, out.PersistSkipIx)
	m.emitUpdate(snap, latestMsg, seatID)

	switch out.Action {
	case settleAutoAdvance:
		if advSnap, ok := m.tryAutoAdvance(rtID, curRound); ok && advSnap != nil {
			m.emitUpdate(advSnap, nil, "")
		}
	case settleAutoConverge:
		m.triggerAutoConvergeAsync(rtID)
	}
	return true
}

func (m *roundtableManager) ListPaginated(statusFilter string, offset, limit int, includeMessages bool) RoundtableListResult {
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 || limit > roundtableMaxPersisted {
		limit = 30
	}
	normFilter := strings.ToLower(strings.TrimSpace(statusFilter))
	if normFilter == "" {
		normFilter = "all"
	}

	_ = m.collectTranscriptReplies(nil)

	type timeoutFollowup struct {
		rtID   string
		round  int
		action roundSettlementAction
	}

	m.mu.Lock()
	var updated []collectedRoundtableDelta
	var timedOutSeats []RoundtableSeat
	var followups []timeoutFollowup
	all := make([]*CollabRoundtable, 0, len(m.items))
	var timeoutChangedIDs []string
	for _, rt := range m.items {
		if rt == nil {
			continue
		}
		te := m.evaluateTimeoutsLocked(rt)
		if te.changed {
			timeoutChangedIDs = append(timeoutChangedIDs, rt.RoundtableID)
			timedOutSeats = append(timedOutSeats, te.timedOutSeats...)
			updated = append(updated, collectedRoundtableDelta{snap: cloneRoundtable(rt), latestMsg: te.settleMsg})
			if te.action != settleNone {
				followups = append(followups, timeoutFollowup{rtID: rt.RoundtableID, round: te.round, action: te.action})
			}
		}
		all = append(all, cloneRoundtable(rt))
	}
	m.mu.Unlock()

	if len(timedOutSeats) > 0 {
		m.purgeTimedOutSeatMailboxes(timedOutSeats)
	}
	for _, tid := range timeoutChangedIDs {
		m.persistOne(tid, false)
	}
	for _, u := range updated {
		m.emitUpdate(u.snap, u.latestMsg, u.changedSeatID)
	}
	for _, f := range followups {
		switch f.action {
		case settleAutoAdvance:
			if advSnap, ok := m.tryAutoAdvance(f.rtID, f.round); ok && advSnap != nil {
				m.emitUpdate(advSnap, nil, "")
			}
		case settleAutoConverge:
			m.triggerAutoConvergeAsync(f.rtID)
		}
	}

	sort.Slice(all, func(i, j int) bool {
		if all[i].UpdatedAtMs != all[j].UpdatedAtMs {
			return all[i].UpdatedAtMs > all[j].UpdatedAtMs
		}
		return all[i].RoundtableID < all[j].RoundtableID
	})

	activeCount := 0
	historyCount := 0
	filtered := make([]*CollabRoundtable, 0, len(all))
	for _, rt := range all {
		isAct := isRoundtableActiveStatus(rt.Status)
		if isAct {
			activeCount++
		} else {
			historyCount++
		}
		switch normFilter {
		case "active":
			if !isAct {
				continue
			}
		case "history":
			if isAct {
				continue
			}
		}
		if !includeMessages {
			rt.Messages = nil
		}
		filtered = append(filtered, rt)
	}

	total := len(filtered)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	page := filtered[offset:end]
	if page == nil {
		page = []*CollabRoundtable{}
	}
	return RoundtableListResult{
		Roundtables:  page,
		Total:        total,
		ActiveCount:  activeCount,
		HistoryCount: historyCount,
		HasMore:      end < total,
	}
}

func (m *roundtableManager) List(activeOnly bool, limit int) []*CollabRoundtable {
	statusFilter := "all"
	if activeOnly {
		statusFilter = "active"
	}
	if limit <= 0 || limit > roundtableMaxPersisted {
		limit = 20
	}
	return m.ListPaginated(statusFilter, 0, limit, true).Roundtables
}

func (m *roundtableManager) Get(id string) (*CollabRoundtable, bool) {
	rtID := strings.TrimSpace(id)
	_ = m.collectTranscriptReplies(map[string]bool{rtID: true})

	m.mu.Lock()
	rt := m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, false
	}
	te := m.evaluateTimeoutsLocked(rt)
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	if len(te.timedOutSeats) > 0 {
		m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
	}
	if te.changed {
		m.persistOne(rtID, false)
		m.emitUpdate(snap, te.settleMsg, "")
	}
	switch te.action {
	case settleAutoAdvance:
		if advSnap, ok := m.tryAutoAdvance(rtID, te.round); ok && advSnap != nil {
			m.emitUpdate(advSnap, nil, "")
			return advSnap, true
		}
	case settleAutoConverge:
		m.triggerAutoConvergeAsync(rtID)
	}
	return snap, true
}

func (m *roundtableManager) NextRound(ctx context.Context, id string) (*CollabRoundtable, int, string, string) {
	rtID := strings.TrimSpace(id)
	_ = m.collectTranscriptReplies(map[string]bool{rtID: true})

	m.mu.Lock()
	rt := m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, http.StatusNotFound, "not_found", "未找到指定圆桌会话"
	}
	seatsCopy := append([]RoundtableSeat(nil), rt.Seats...)
	m.mu.Unlock()

	baselines := m.snapshotBaselinesOutsideLock(seatsCopy)

	m.mu.Lock()
	rt = m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, http.StatusNotFound, "not_found", "未找到指定圆桌会话"
	}
	te := m.evaluateTimeoutsLocked(rt)
	if rt.Status != roundtableStatusRunning {
		st := rt.Status
		m.mu.Unlock()
		if len(te.timedOutSeats) > 0 {
			m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
		}
		if te.changed {
			m.persistOne(rtID, false)
		}
		return nil, http.StatusConflict, "invalid_state", fmt.Sprintf("当前圆桌状态为 %s，无法推进下一轮", st)
	}
	if rt.RoundPhase == roundtablePhasePreparingVote {
		m.mu.Unlock()
		if len(te.timedOutSeats) > 0 {
			m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
		}
		if te.changed {
			m.persistOne(rtID, false)
		}
		return nil, http.StatusConflict, "proposal_preparing", "正在提炼第 3 轮投票议案，请稍候"
	}
	if rt.CurrentRound >= rt.MaxRounds {
		m.mu.Unlock()
		if len(te.timedOutSeats) > 0 {
			m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
		}
		if te.changed {
			m.persistOne(rtID, false)
		}
		return nil, http.StatusConflict, "max_rounds_reached", fmt.Sprintf("已达到最大轮次上限 (%d/%d)，请调用 /converge 收敛", rt.CurrentRound, rt.MaxRounds)
	}
	prevRound := rt.CurrentRound
	// P1-2: Flush any completed thoughts sitting in speaking/queued_to_speak before advancing rounds!
	m.flushBufferedThoughtsLocked(rt)
	if prevRound == 2 && rt.MaxRounds >= 3 {
		m.mu.Unlock()
		if len(te.timedOutSeats) > 0 {
			m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
		}
		snap, _, status, code, msg := m.prepareVoteAndAdvanceToR3(ctx, rtID, true)
		return snap, status, code, msg
	}
	nextRound := prevRound + 1
	nextPhase := defaultRoundPhaseForState(roundtableStatusRunning, nextRound)
	rt.EventSeq++
	m.fanOutRoundLocked(ctx, rt, nextRound, nextPhase, prevRound, "", nil, baselines)
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	if len(te.timedOutSeats) > 0 {
		m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
	}
	m.persistOne(rtID, false)
	m.emitUpdate(snap, nil, "")
	return snap, http.StatusOK, "", ""
}

func resolveTargetSeatsInRoundtable(seats []RoundtableSeat, selectors []string) (map[string]bool, string) {
	if len(selectors) == 0 {
		return nil, ""
	}
	out := make(map[string]bool, len(selectors))
	for _, raw := range selectors {
		sel := strings.TrimSpace(raw)
		if sel == "" {
			continue
		}
		norm := strings.TrimPrefix(sel, "@")
		matchedID := ""
		for _, s := range seats {
			if strings.EqualFold(s.SeatID, norm) ||
				strings.EqualFold(s.Alias, norm) ||
				(s.ShortCode != "" && strings.EqualFold(strings.TrimPrefix(s.ShortCode, "#"), strings.TrimPrefix(norm, "#"))) ||
				(s.WTPID > 0 && strconv.FormatUint(uint64(s.WTPID), 10) == norm) {
				matchedID = s.SeatID
				break
			}
		}
		if matchedID == "" {
			return nil, fmt.Sprintf("未在当前圆桌中找到目标席位 %q", raw)
		}
		out[matchedID] = true
	}
	if len(out) == 0 {
		return nil, ""
	}
	return out, ""
}

// Interject allows a human moderator to inject guidance, decisions, or targeted @seat follow-ups
// into the roundtable timeline, optionally opening a follow-up round (hard-capped at 6 rounds / 4 interjects).
func (m *roundtableManager) Interject(ctx context.Context, id string, req interjectRoundtableRequest) (*CollabRoundtable, *RoundtableMessage, int, int, string, string) {
	content := strings.TrimSpace(req.Content)
	if content == "" {
		return nil, nil, 0, http.StatusBadRequest, "empty_content", "插话内容不能为空"
	}
	if len(content) > 4096 {
		return nil, nil, 0, http.StatusBadRequest, "content_too_long", "插话内容长度超出 4 KB 限制"
	}
	cleanContent := sanitizeRoundtableContent(content)
	if cleanContent == "" {
		return nil, nil, 0, http.StatusBadRequest, "empty_content", "插话内容不能为空"
	}
	triggerRound := true
	if req.TriggerRound != nil {
		triggerRound = *req.TriggerRound
	}

	rtID := strings.TrimSpace(id)
	_ = m.collectTranscriptReplies(map[string]bool{rtID: true})

	m.mu.Lock()
	rt := m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, nil, 0, http.StatusNotFound, "not_found", "未找到指定圆桌会话"
	}
	te := m.evaluateTimeoutsLocked(rt)
	flushTimeoutOnEarlyExit := func() {
		if len(te.timedOutSeats) > 0 {
			m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
		}
		if te.changed {
			m.persistOne(rtID, false)
		}
	}
	if rt.Status == roundtableStatusConverging {
		m.mu.Unlock()
		flushTimeoutOnEarlyExit()
		return nil, nil, 0, http.StatusConflict, "already_converging", "圆桌正在收敛结论中，请稍候再插话"
	}

	hasActiveSeat := false
	for _, s := range rt.Seats {
		if isRoundtableSeatActive(s.State) {
			hasActiveSeat = true
			break
		}
	}

	if !triggerRound {
		if len(rt.Messages) >= roundtableMaxMessages {
			m.mu.Unlock()
			flushTimeoutOnEarlyExit()
			return nil, nil, 0, http.StatusConflict, "interject_limit_reached", fmt.Sprintf("圆桌消息数已达到上限（最多 %d 条）", roundtableMaxMessages)
		}
		if countRoundtableNoteInterjects(rt) >= roundtableMaxNoteInterjects {
			m.mu.Unlock()
			flushTimeoutOnEarlyExit()
			return nil, nil, 0, http.StatusConflict, "interject_limit_reached", fmt.Sprintf("非续轮备注已达到上限（最多 %d 条）", roundtableMaxNoteInterjects)
		}
		nowMs := m.now().UnixMilli()
		msg := RoundtableMessage{
			MsgID:       fmt.Sprintf("m_%03d", len(rt.Messages)+1),
			Round:       rt.CurrentRound,
			Alias:       "主持人",
			RoleBadge:   "主持人",
			Kind:        "user_interject",
			Content:     cleanContent,
			CreatedAtMs: nowMs,
		}
		rt.NoteInterjectCount = countRoundtableNoteInterjects(rt) + 1
		rt.Messages = append(rt.Messages, msg)
		rt.EventSeq++
		rt.UpdatedAtMs = nowMs
		snap := cloneRoundtable(rt)
		m.mu.Unlock()

		if len(te.timedOutSeats) > 0 {
			m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
		}
		m.persistOne(rtID, false)
		m.emitUpdate(snap, &msg, "")
		return snap, &msg, 0, http.StatusOK, "", ""
	}

	if rt.Status == roundtableStatusRunning && rt.RoundPhase == roundtablePhasePreparingVote {
		m.mu.Unlock()
		flushTimeoutOnEarlyExit()
		return nil, nil, 0, http.StatusConflict, "proposal_preparing", "正在提炼第 3 轮投票议案，请稍候再插话续轮"
	}
	if rt.Status == roundtableStatusRunning && hasActiveSeat {
		m.mu.Unlock()
		flushTimeoutOnEarlyExit()
		return nil, nil, 0, http.StatusConflict, "round_in_progress", "本轮尚有席位发言中，请稍候或先点收敛/急停再追问"
	}
	if abs := rt.absoluteDeadlineMs(); abs > 0 && m.now().UnixMilli() >= abs {
		m.mu.Unlock()
		flushTimeoutOnEarlyExit()
		return nil, nil, 0, http.StatusConflict, "roundtable_lifetime_exceeded", fmt.Sprintf("圆桌已达到最大生命周期上限（%d 分钟），无法继续续轮", int(roundtableMaxAbsoluteLifetime/time.Minute))
	}
	if len(rt.Messages) >= roundtableMaxMessages || rt.InterjectCount >= roundtableMaxInterjectCount || rt.CurrentRound >= roundtableInterjectHardMaxRounds {
		m.mu.Unlock()
		flushTimeoutOnEarlyExit()
		return nil, nil, 0, http.StatusConflict, "interject_limit_reached", fmt.Sprintf("已达到单圆桌续轮/消息上限（最多 %d 轮 / %d 次插话续轮 / %d 条消息）", roundtableInterjectHardMaxRounds, roundtableMaxInterjectCount, roundtableMaxMessages)
	}
	targetSeatIDs, targetErr := resolveTargetSeatsInRoundtable(rt.Seats, req.TargetSeats)
	if targetErr != "" {
		m.mu.Unlock()
		flushTimeoutOnEarlyExit()
		return nil, nil, 0, http.StatusBadRequest, "invalid_target_seats", targetErr
	}
	seatsCopy := append([]RoundtableSeat(nil), rt.Seats...)
	m.mu.Unlock()

	if len(te.timedOutSeats) > 0 {
		m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
	}

	baselines := m.snapshotBaselinesOutsideLock(seatsCopy)

	m.mu.Lock()
	rt = m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, nil, 0, http.StatusNotFound, "not_found", "未找到指定圆桌会话"
	}
	if rt.Status == roundtableStatusConverging {
		m.mu.Unlock()
		return nil, nil, 0, http.StatusConflict, "already_converging", "圆桌正在收敛结论中，请稍候再插话"
	}
	if rt.Status == roundtableStatusRunning && rt.RoundPhase == roundtablePhasePreparingVote {
		m.mu.Unlock()
		return nil, nil, 0, http.StatusConflict, "proposal_preparing", "正在提炼第 3 轮投票议案，请稍候再插话续轮"
	}
	for _, s := range rt.Seats {
		if rt.Status == roundtableStatusRunning && isRoundtableSeatActive(s.State) {
			m.mu.Unlock()
			return nil, nil, 0, http.StatusConflict, "round_in_progress", "本轮尚有席位发言中，请稍候或先点收敛/急停再追问"
		}
	}
	nowMs := m.now().UnixMilli()
	if abs := rt.absoluteDeadlineMs(); abs > 0 && nowMs >= abs {
		m.mu.Unlock()
		return nil, nil, 0, http.StatusConflict, "roundtable_lifetime_exceeded", fmt.Sprintf("圆桌已达到最大生命周期上限（%d 分钟），无法继续续轮", int(roundtableMaxAbsoluteLifetime/time.Minute))
	}
	if len(rt.Messages) >= roundtableMaxMessages || rt.InterjectCount >= roundtableMaxInterjectCount || rt.CurrentRound >= roundtableInterjectHardMaxRounds {
		m.mu.Unlock()
		return nil, nil, 0, http.StatusConflict, "interject_limit_reached", fmt.Sprintf("已达到单圆桌续轮/消息上限（最多 %d 轮 / %d 次插话续轮 / %d 条消息）", roundtableInterjectHardMaxRounds, roundtableMaxInterjectCount, roundtableMaxMessages)
	}

	prevRound := rt.CurrentRound
	nextRound := prevRound + 1
	rt.InterjectCount++
	if nextRound > rt.MaxRounds {
		rt.MaxRounds = nextRound
	}
	if req.AutoConverge != nil {
		rt.AutoConverge = *req.AutoConverge
	}
	rt.Status = roundtableStatusRunning
	rt.TTLAnchorMs = nowMs
	rt.SummaryCard = nil // Clear active card while preserving historical summary messages in timeline.
	msg := RoundtableMessage{
		MsgID:       fmt.Sprintf("m_%03d", len(rt.Messages)+1),
		Round:       nextRound,
		Alias:       "主持人",
		RoleBadge:   "主持人",
		Kind:        "user_interject",
		Content:     cleanContent,
		CreatedAtMs: nowMs,
	}
	rt.Messages = append(rt.Messages, msg)
	rt.EventSeq++
	m.fanOutRoundLocked(ctx, rt, nextRound, roundtablePhaseFollowup, prevRound, cleanContent, targetSeatIDs, baselines)
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	m.persistOne(rtID, false)
	m.emitUpdate(snap, &msg, "")
	return snap, &msg, nextRound, http.StatusOK, "", ""
}

// RetrySeat re-dispatches the current round prompt to a single failed or timed_out seat
// using a fresh retry-suffixed req_id so peerState deduplication never blocks legitimate retries.
func (m *roundtableManager) RetrySeat(ctx context.Context, id, seatSelector string) (*CollabRoundtable, string, string, int, string, string) {
	rtID := strings.TrimSpace(id)
	sel := strings.TrimSpace(seatSelector)
	if sel == "" {
		return nil, "", "", http.StatusBadRequest, "missing_seat_id", "缺少待重试的席位标识 seat_id"
	}

	_ = m.collectTranscriptReplies(map[string]bool{rtID: true})

	m.mu.Lock()
	rt := m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, "", "", http.StatusNotFound, "not_found", "未找到指定圆桌会话"
	}
	te := m.evaluateTimeoutsLocked(rt)
	if rt.Status == roundtableStatusConverging {
		m.mu.Unlock()
		if len(te.timedOutSeats) > 0 {
			m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
		}
		if te.changed {
			m.persistOne(rtID, false)
		}
		return nil, "", "", http.StatusConflict, "already_converging", "圆桌正在收敛中，无法重试单席"
	}
	if rt.Status == roundtableStatusRunning && rt.RoundPhase == roundtablePhasePreparingVote {
		m.mu.Unlock()
		if len(te.timedOutSeats) > 0 {
			m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
		}
		if te.changed {
			m.persistOne(rtID, false)
		}
		return nil, "", "", http.StatusConflict, "proposal_preparing", "正在提炼第 3 轮投票议案，请稍候再重试单席"
	}
	if rt.Status == roundtableStatusDone {
		m.mu.Unlock()
		if len(te.timedOutSeats) > 0 {
			m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
		}
		if te.changed {
			m.persistOne(rtID, false)
		}
		return nil, "", "", http.StatusConflict, "invalid_state", "圆桌已完成收敛，请使用插话追问（@该席位）续开新一轮"
	}

	targetMap, terr := resolveTargetSeatsInRoundtable(rt.Seats, []string{sel})
	if terr != "" || len(targetMap) == 0 {
		m.mu.Unlock()
		if len(te.timedOutSeats) > 0 {
			m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
		}
		if te.changed {
			m.persistOne(rtID, false)
		}
		return nil, "", "", http.StatusNotFound, "seat_not_found", "未找到指定圆桌席位"
	}
	seatIdx := -1
	for i := range rt.Seats {
		if targetMap[rt.Seats[i].SeatID] {
			seatIdx = i
			break
		}
	}
	seatSnap := rt.Seats[seatIdx]
	flushTimeoutOnEarlyExit := func() {
		if len(te.timedOutSeats) > 0 {
			m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
		}
		if te.changed {
			m.persistOne(rtID, false)
		}
	}
	if abs := rt.absoluteDeadlineMs(); abs > 0 && m.now().UnixMilli() >= abs {
		m.mu.Unlock()
		flushTimeoutOnEarlyExit()
		return nil, "", "", http.StatusConflict, "roundtable_lifetime_exceeded", fmt.Sprintf("圆桌已达到最大生命周期上限（%d 分钟），无法继续重试", int(roundtableMaxAbsoluteLifetime/time.Minute))
	}
	switch seatSnap.State {
	case roundtableSeatFailed, roundtableSeatTimedOut:
	case roundtableSeatReplied:
		m.mu.Unlock()
		flushTimeoutOnEarlyExit()
		return nil, "", "", http.StatusConflict, "seat_already_replied", "该席位本轮已回复，无需重试"
	case roundtableSeatThinking, roundtableSeatQueued, roundtableSeatPending, roundtableSeatQueuedToSpeak, roundtableSeatSpeaking:
		m.mu.Unlock()
		flushTimeoutOnEarlyExit()
		return nil, "", "", http.StatusConflict, "seat_in_progress", "该席位正在思考、排队或发言中，请勿重复重试"
	default:
		m.mu.Unlock()
		flushTimeoutOnEarlyExit()
		return nil, "", "", http.StatusConflict, "seat_not_retryable", fmt.Sprintf("该席位当前状态为 %s，无法直接重试", seatSnap.State)
	}
	if seatSnap.RetryCount >= roundtableMaxSeatRetries {
		m.mu.Unlock()
		flushTimeoutOnEarlyExit()
		return nil, "", "", http.StatusConflict, "retry_limit_reached", fmt.Sprintf("该席位累计重试次数已达到上限（最多 %d 次）", roundtableMaxSeatRetries)
	}
	m.mu.Unlock()

	if len(te.timedOutSeats) > 0 {
		m.purgeTimedOutSeatMailboxes(te.timedOutSeats)
	}
	if seatSnap.LastReqID != "" {
		m.removeQueuedPromptByReqID(seatSnap, seatSnap.LastReqID)
	}
	baselines := m.snapshotBaselinesOutsideLock([]RoundtableSeat{seatSnap})

	m.mu.Lock()
	rt = m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, "", "", http.StatusNotFound, "not_found", "未找到指定圆桌会话"
	}
	if rt.Status == roundtableStatusConverging {
		m.mu.Unlock()
		return nil, "", "", http.StatusConflict, "already_converging", "圆桌正在收敛中，无法重试单席"
	}
	if rt.Status == roundtableStatusRunning && rt.RoundPhase == roundtablePhasePreparingVote {
		m.mu.Unlock()
		return nil, "", "", http.StatusConflict, "proposal_preparing", "正在提炼第 3 轮投票议案，请稍候再重试单席"
	}
	if rt.Status == roundtableStatusDone {
		m.mu.Unlock()
		return nil, "", "", http.StatusConflict, "invalid_state", "圆桌已完成收敛，请使用插话追问（@该席位）续开新一轮"
	}
	if seatIdx < 0 || seatIdx >= len(rt.Seats) || rt.Seats[seatIdx].SeatID != seatSnap.SeatID {
		m.mu.Unlock()
		return nil, "", "", http.StatusNotFound, "seat_not_found", "未找到指定圆桌席位"
	}
	nowMs := m.now().UnixMilli()
	if abs := rt.absoluteDeadlineMs(); abs > 0 && nowMs >= abs {
		m.mu.Unlock()
		return nil, "", "", http.StatusConflict, "roundtable_lifetime_exceeded", fmt.Sprintf("圆桌已达到最大生命周期上限（%d 分钟），无法继续重试", int(roundtableMaxAbsoluteLifetime/time.Minute))
	}
	curSeatState := rt.Seats[seatIdx].State
	if curSeatState != roundtableSeatFailed && curSeatState != roundtableSeatTimedOut {
		m.mu.Unlock()
		return nil, "", "", http.StatusConflict, "seat_in_progress", fmt.Sprintf("该席位状态已变更为 %s，请勿重复重试", curSeatState)
	}
	if rt.Seats[seatIdx].RetryCount >= roundtableMaxSeatRetries {
		m.mu.Unlock()
		return nil, "", "", http.StatusConflict, "retry_limit_reached", fmt.Sprintf("该席位累计重试次数已达到上限（最多 %d 次）", roundtableMaxSeatRetries)
	}

	round := rt.CurrentRound
	if round <= 0 {
		round = 1
		rt.CurrentRound = 1
	}
	rt.Seats[seatIdx].RetryCount++
	attempt := rt.Seats[seatIdx].RetryCount
	newReqID := roundtableRetryReqID(rt.RoundtableID, round, seatIdx+1, attempt)
	rt.Seats[seatIdx].State = roundtableSeatThinking
	rt.Seats[seatIdx].ThinkingStartedAtMs = nowMs
	rt.Seats[seatIdx].ThoughtCompletedAtMs = 0
	rt.Seats[seatIdx].SpokenAtMs = 0
	rt.Seats[seatIdx].ThinkingDurationMs = 0
	rt.Seats[seatIdx].SpeakOrder = 0
	rt.Seats[seatIdx].QueuePosition = 0
	rt.Seats[seatIdx].BufferedThought = nil
	rt.Seats[seatIdx].ErrorReason = ""
	rt.Seats[seatIdx].LastReqID = newReqID
	rt.Seats[seatIdx].mailboxDispatchedReqID = ""
	if b, ok := baselines[rt.Seats[seatIdx].SeatID]; ok {
		rt.Seats[seatIdx].BaselineItems = b
	}

	// Resume STOPPED/TIMED_OUT roundtable back to RUNNING when retrying a failed/timed_out seat.
	if rt.Status == roundtableStatusStopped || rt.Status == roundtableStatusTimedOut {
		rt.Status = roundtableStatusRunning
	}
	if rt.RoundPhase == "" || rt.RoundPhase == roundtablePhaseCompleted || rt.RoundPhase == roundtablePhaseConverging || rt.RoundPhase == roundtablePhasePreparingVote {
		rt.RoundPhase = defaultRoundPhaseForState(roundtableStatusRunning, round)
	}
	rt.TTLAnchorMs = nowMs
	desiredDeadline := nowMs + int64(rt.RoundTimeoutSec)*1000
	ttlCap := rt.ttlDeadlineMs()
	if ttlCap > 0 && desiredDeadline > ttlCap {
		desiredDeadline = ttlCap
	}
	if desiredDeadline > rt.RoundDeadlineMs {
		rt.RoundDeadlineMs = desiredDeadline
	}
	if ttlCap > 0 && rt.RoundDeadlineMs > ttlCap {
		rt.RoundDeadlineMs = ttlCap
	}

	prevCtx := ""
	if round > 1 {
		prevCtx = buildPrevRoundSummaryContextForSeatWithPhase(rt, round-1, rt.Seats[seatIdx].SeatID, rt.RoundPhase)
	}
	interjectText := ""
	for j := len(rt.Messages) - 1; j >= 0; j-- {
		if rt.Messages[j].Round == round && rt.Messages[j].Kind == "user_interject" {
			interjectText = rt.Messages[j].Content
			break
		}
	}
	prompt := formatRoundtableSeatPrompt(rt, rt.Seats[seatIdx], round, newReqID, rt.RoundPhase, prevCtx, interjectText)
	env := &PeerEnvelope{
		MsgID:       "rtmsg_" + randomHexToken(6),
		ReqID:       newReqID,
		Kind:        "req",
		HopCount:    0,
		MaxHops:     1,
		CreatedAtMs: nowMs,
		TTLSec:      rt.RoundTimeoutSec + 60,
	}
	sysMsg := RoundtableMessage{
		MsgID:       fmt.Sprintf("m_%03d", len(rt.Messages)+1),
		Round:       round,
		SeatID:      rt.Seats[seatIdx].SeatID,
		Alias:       rt.Seats[seatIdx].Alias,
		RoleBadge:   rt.Seats[seatIdx].RoleBadge,
		ColorSlot:   rt.Seats[seatIdx].ColorSlot,
		Kind:        "system",
		Content:     fmt.Sprintf("正在重试 @%s（第 %d 轮第 %d 次重试）", rt.Seats[seatIdx].Alias, round, attempt),
		ReqID:       newReqID,
		CreatedAtMs: nowMs,
	}
	rt.Messages = append(rt.Messages, sysMsg)
	rt.EventSeq++
	rt.UpdatedAtMs = nowMs

	m.scheduleRoundTimeoutLocked(rt)
	m.ensureBgCollectorLocked()
	m.launchSeatDeliveriesLocked(rt, round, []roundtableDispatchTask{
		{
			idx:    seatIdx,
			seat:   rt.Seats[seatIdx],
			reqID:  newReqID,
			prompt: prompt,
			env:    env,
		},
	}, false)
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	m.persistOne(rtID, false)
	m.emitUpdate(snap, &sysMsg, seatSnap.SeatID)
	_ = ctx
	return snap, seatSnap.SeatID, newReqID, http.StatusOK, "", ""
}

func collectBlockedLoopbackPortsForRoundtable(stateDir string) []uint16 {
	seen := make(map[uint16]bool)
	addPort := func(p int) {
		if p > 0 && p <= 65535 {
			seen[uint16(p)] = true
		}
	}
	addDir := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		if info, ok := discoverLocalWebInfoFromDir(dir); ok {
			addPort(info.Port)
		}
		if raw, err := os.ReadFile(filepath.Join(dir, "web.json")); err == nil {
			var w struct {
				Port int `json:"port"`
			}
			if json.Unmarshal(raw, &w) == nil {
				addPort(w.Port)
			}
		}
		if raw, err := os.ReadFile(filepath.Join(dir, "admin.json")); err == nil {
			var ai adminInfoFile
			if json.Unmarshal(raw, &ai) == nil && ai.Addr != "" {
				if _, pStr, err := net.SplitHostPort(ai.Addr); err == nil {
					if p, err := strconv.Atoi(pStr); err == nil {
						addPort(p)
					}
				}
			}
		}
	}
	addDir(stateDir)
	addDir(stateRootDir())
	if info, alive := readRunningWebDaemonInfo(); alive {
		addPort(info.Port)
	}
	ports := make([]uint16, 0, len(seen))
	for p := range seen {
		ports = append(ports, p)
	}
	return ports
}

func lookupSeatColorSlot(rt *CollabRoundtable, seatRef string) string {
	if rt == nil {
		return ""
	}
	norm := strings.TrimPrefix(strings.TrimSpace(seatRef), "@")
	if norm == "" {
		return ""
	}
	for _, s := range rt.Seats {
		if strings.EqualFold(s.Alias, norm) || strings.EqualFold(s.SeatID, norm) || strings.EqualFold(s.RoleBadge, norm) {
			return s.ColorSlot
		}
	}
	return ""
}

func enrichSummaryCardColors(card *RoundtableSummaryCard, rt *CollabRoundtable) {
	if card == nil {
		return
	}
	if card.Consensus == nil {
		card.Consensus = []string{}
	}
	if card.Divergences == nil {
		card.Divergences = []RoundtableDivergence{}
	}
	if card.DecisionsNeeded == nil {
		card.DecisionsNeeded = []string{}
	}
	for i := range card.Divergences {
		for j := range card.Divergences[i].Positions {
			if strings.TrimSpace(card.Divergences[i].Positions[j].ColorSlot) == "" {
				if c := lookupSeatColorSlot(rt, card.Divergences[i].Positions[j].Seat); c != "" {
					card.Divergences[i].Positions[j].ColorSlot = c
				} else {
					card.Divergences[i].Positions[j].ColorSlot = defaultSeatColorSlot(j)
				}
			}
		}
	}
	for i := range card.Dissents {
		if strings.TrimSpace(card.Dissents[i].ColorSlot) == "" {
			if c := lookupSeatColorSlot(rt, card.Dissents[i].Seat); c != "" {
				card.Dissents[i].ColorSlot = c
			} else {
				card.Dissents[i].ColorSlot = defaultSeatColorSlot(i)
			}
		}
	}
}

var (
	codeFenceStripRe     = regexp.MustCompile("(?s)```(?:[a-zA-Z0-9_-]+)?\\s*(.*?)\\s*```")
	mdHeadingConsensusRe = regexp.MustCompile(`^(?:(?:#{1,4}\s*)(?:\d+[.、]\s*)?(?:\*\*)?(?:达成共识|统一结论|共识|一致结论|达成一致)[^\n]{0,32}|(?:\*\*)?(?:\d+[.、]\s*)?(?:达成共识|统一结论|共识|一致结论|达成一致)(?:\s*[（(\[【][^）)\]】\n]{0,24}[）)\]】])?(?:\*\*)?\s*[：:]?)\s*$`)
	mdHeadingDissentRe   = regexp.MustCompile(`^(?:(?:#{1,4}\s*)(?:\d+[.、]\s*)?(?:\*\*)?(?:保留意见与分歧|分歧与保留意见|保留意见|分歧点|分歧|不同意见|争议点)[^\n]{0,32}|(?:\*\*)?(?:\d+[.、]\s*)?(?:保留意见与分歧|分歧与保留意见|保留意见|分歧点|分歧|不同意见|争议点)(?:\s*[（(\[【][^）)\]】\n]{0,24}[）)\]】])?(?:\*\*)?\s*[：:]?)\s*$`)
	mdHeadingDecisionRe  = regexp.MustCompile(`^(?:(?:#{1,4}\s*)(?:\d+[.、]\s*)?(?:\*\*)?(?:待拍板决策|待你决策|待拍板项|待用户拍板|待决策|决策项)[^\n]{0,32}|(?:\*\*)?(?:\d+[.、]\s*)?(?:待拍板决策|待你决策|待拍板项|待用户拍板|待决策|决策项)(?:\s*[（(\[【][^）)\]】\n]{0,24}[）)\]】])?(?:\*\*)?\s*[：:]?)\s*$`)
	mdHeadingActionRe    = regexp.MustCompile(`^(?:#{1,4}\s*|\*\*)?(?:\d+[.、]\s*)?(?:\*\*)?(?:推荐下一步|建议下一步|下一步行动|推荐行动)(?:\s*[（(\[【][^）)\]】\n]{0,24}[）)\]】])?(?:\*\*)?\s*[：:]?\s*(.*)$`)
	atSeatMentionRe      = regexp.MustCompile(`@([^\s：:（(，,。;；]+)`)
)

func parseMarkdownThreeStageSummary(rawOut string, rt *CollabRoundtable) (*RoundtableSummaryCard, bool) {
	norm := strings.ReplaceAll(strings.TrimSpace(rawOut), "\r\n", "\n")
	if norm == "" {
		return nil, false
	}
	card := &RoundtableSummaryCard{
		Consensus:       []string{},
		Divergences:     []RoundtableDivergence{},
		Dissents:        []RoundtableDissent{},
		DecisionsNeeded: []string{},
		GeneratedBy:     "markdown_fallback",
	}

	section := "" // "consensus" | "dissent" | "decision" | "action"
	for _, rawLine := range strings.Split(norm, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "```") {
			continue
		}
		if mdHeadingConsensusRe.MatchString(line) {
			section = "consensus"
			continue
		}
		if mdHeadingDissentRe.MatchString(line) {
			section = "dissent"
			continue
		}
		if mdHeadingDecisionRe.MatchString(line) {
			section = "decision"
			continue
		}
		if m := mdHeadingActionRe.FindStringSubmatch(line); len(m) == 2 {
			section = "action"
			if rest := strings.TrimSpace(m[1]); rest != "" {
				card.RecommendedNextAction = rest
			}
			continue
		}

		item := cleanDebateLineItem(line)
		if item == "" {
			continue
		}
		switch section {
		case "consensus":
			card.Consensus = append(card.Consensus, item)
		case "dissent":
			seat := ""
			if m := atSeatMentionRe.FindStringSubmatch(item); len(m) == 2 {
				seat = "@" + m[1]
			}
			point := item
			reason := item
			if idx := strings.IndexAny(item, "：:"); idx > 0 {
				_, sepLen := utf8.DecodeRuneInString(item[idx:])
				if sepLen > 0 && idx+sepLen < len(item) {
					left := strings.TrimSpace(item[:idx])
					right := strings.TrimSpace(item[idx+sepLen:])
					if left != "" && right != "" {
						point = left
						reason = right
					}
				}
			}
			if seat == "" {
				seat = "@未具名席位"
			}
			colorSlot := lookupSeatColorSlot(rt, seat)
			card.Dissents = append(card.Dissents, RoundtableDissent{
				Seat:      seat,
				ColorSlot: colorSlot,
				Point:     point,
				Reason:    reason,
			})
			card.Divergences = append(card.Divergences, RoundtableDivergence{
				Point: point,
				Positions: []RoundtableDivergencePosition{
					{
						Seat:      seat,
						ColorSlot: colorSlot,
						Stance:    reason,
					},
				},
			})
		case "decision":
			card.DecisionsNeeded = append(card.DecisionsNeeded, item)
		case "action":
			if card.RecommendedNextAction == "" {
				card.RecommendedNextAction = item
			} else {
				card.RecommendedNextAction += " " + item
			}
		}
	}

	if len(card.Consensus) == 0 && len(card.Dissents) == 0 && len(card.Divergences) == 0 && len(card.DecisionsNeeded) == 0 {
		return nil, false
	}
	if card.RecommendedNextAction == "" {
		card.RecommendedNextAction = "请核对以上共识与保留意见，确认待拍板项后推进执行"
	}
	enrichSummaryCardColors(card, rt)
	return card, true
}

func tryParseRoundtableSummaryJSON(candidate string, rt *CollabRoundtable) (*RoundtableSummaryCard, bool) {
	s := strings.TrimSpace(candidate)
	if s == "" {
		return nil, false
	}
	idx := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if idx < 0 || end <= idx {
		return nil, false
	}
	var card RoundtableSummaryCard
	if err := json.Unmarshal([]byte(s[idx:end+1]), &card); err != nil {
		return nil, false
	}
	hasContent := len(card.Consensus) > 0 || len(card.Divergences) > 0 || len(card.Dissents) > 0 ||
		len(card.DecisionsNeeded) > 0 || strings.TrimSpace(card.RecommendedNextAction) != ""
	if !hasContent {
		return nil, false
	}
	card.GeneratedBy = "voice_llm"
	enrichSummaryCardColors(&card, rt)
	return &card, true
}

// parseRoundtableSummaryOutput implements 2-stage LLM output parsing (Layer 1: strict JSON with
// multi-fence fallback -> Layer 2: Markdown three-stage fallback). Layer 3 rule_fallback runs in
// Converge when LLM is unavailable or both parsers fail.
func parseRoundtableSummaryOutput(rawOut string, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
	trimmed := strings.TrimSpace(rawOut)
	if trimmed == "" {
		return nil, errors.New("empty summary output")
	}

	// Layer 1: Strict JSON — try every fenced code block in sequence before falling back to raw text
	// so a preceding non-JSON fence (e.g. ```go ...```) never hides a subsequent ```json ...``` block.
	for _, m := range codeFenceStripRe.FindAllStringSubmatch(trimmed, -1) {
		if len(m) == 2 {
			if card, ok := tryParseRoundtableSummaryJSON(m[1], rt); ok {
				return card, nil
			}
		}
	}
	if card, ok := tryParseRoundtableSummaryJSON(trimmed, rt); ok {
		return card, nil
	}

	// Layer 2: Markdown three-stage structured parser.
	if mdCard, ok := parseMarkdownThreeStageSummary(trimmed, rt); ok {
		return mdCard, nil
	}

	return nil, errors.New("unable to parse summary output as JSON or three-stage Markdown")
}

func (m *roundtableManager) defaultSummarizeWithLLM(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
	cfg, err := loadVoiceConfig(VoiceCLIFlags{}, os.Getenv)
	if err != nil || strings.TrimSpace(cfg.APIBase) == "" || strings.TrimSpace(cfg.Model) == "" {
		return nil, errors.New("voice llm not configured")
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "议题: %s\n参会席位: %s\n讨论记录:\n", sanitizeRoundtableContent(rt.Topic), formatRoundtableParticipants(rt.Seats))
	for _, msg := range rt.Messages {
		switch msg.Kind {
		case "opinion", "rebuttal", "vote":
			fmt.Fprintf(&sb, "[第%d轮 @%s(%s)]: %s\n", msg.Round, msg.Alias, msg.RoleBadge, msg.Content)
		case "user_interject":
			fmt.Fprintf(&sb, "[第%d轮 主持人插话]: %s\n", msg.Round, msg.Content)
		}
	}
	sysPrompt := `你是多模型技术圆桌汇总器。请严格遵守以下红线：
1. 严禁强行抹平分歧或编造虚假一致；
2. 凡是任何席位明确提出反对、质疑或保留意见的观点，必须完整列入 divergences 和 dissents 并标明持方 @席位 与理由；
3. 将需要人类拍板的取舍整理为清晰的 decisions_needed。
请仅输出严格 JSON（不要附加解释文字）：
{"consensus":["达成一致的结论1"],"divergences":[{"point":"争议分歧点","positions":[{"seat":"@席位","color_slot":"indigo","stance":"该席位立场与理由"}]}],"dissents":[{"seat":"@席位","color_slot":"indigo","point":"保留意见或反驳点","reason":"具体理由"}],"decisions_needed":["待用户拍板的决策项"],"recommended_next_action":"下一步建议"}`
	msgs := []voiceMessage{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: truncateUTF8Bytes(sb.String(), roundtableConvergeMaxPromptBytes)},
	}
	sumCtx, cancel := context.WithTimeout(ctx, roundtableConvergeLLMTimeout)
	defer cancel()
	// P0-1 & W3-P1-3: Use newVoiceConciergeManager(cfg, nil, nil) with explicit SetBlockedLoopbackPorts
	// so we inherit Proxy:nil, no-redirect, SSRF IP filtering, AND block local daemon/relay ports.
	vc := newVoiceConciergeManager(cfg, nil, nil)
	vc.SetBlockedLoopbackPorts(collectBlockedLoopbackPortsForRoundtable(filepath.Dir(m.path))...)
	if vc.httpClient != nil {
		defer vc.httpClient.CloseIdleConnections()
	}
	rawOut, err := vc.callUpstreamTextOnlyWithOpts(sumCtx, cfg, msgs, 1000, 0.2)
	if err != nil {
		return nil, err
	}
	return parseRoundtableSummaryOutput(rawOut, rt)
}

func summarizeSeatMessageFallback(content string, maxRunes int) string {
	norm := strings.ReplaceAll(strings.TrimSpace(content), "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	parts := make([]string, 0, 3)
	for _, raw := range lines {
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		if loc := roundtableDoneTagTextRe.FindStringIndex(l); loc != nil {
			l = strings.TrimSpace(l[loc[1]:])
			if l == "" {
				continue
			}
		}
		parts = append(parts, l)
		if len([]rune(strings.Join(parts, " "))) >= maxRunes {
			break
		}
	}
	joined := strings.Join(parts, "；")
	runes := []rune(joined)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return joined
}

func buildRuleFallbackSummaryCard(rt *CollabRoundtable) *RoundtableSummaryCard {
	card := &RoundtableSummaryCard{
		Consensus:       []string{},
		Divergences:     []RoundtableDivergence{},
		Dissents:        []RoundtableDissent{},
		DecisionsNeeded: []string{},
		GeneratedBy:     "rule_fallback",
	}
	latestBySeat := make(map[string]RoundtableMessage)
	var structuredAgrees []string
	var structuredAdditions []string
	for _, msg := range rt.Messages {
		if msg.Kind == "opinion" || msg.Kind == "rebuttal" || msg.Kind == "vote" {
			latestBySeat[msg.SeatID] = msg
			if msg.StructuredSections != nil {
				for _, a := range msg.StructuredSections.Agrees {
					structuredAgrees = append(structuredAgrees, fmt.Sprintf("@%s：%s", msg.Alias, a))
				}
				for _, d := range msg.StructuredSections.Disagrees {
					card.Dissents = append(card.Dissents, RoundtableDissent{
						Seat:      "@" + msg.Alias,
						ColorSlot: msg.ColorSlot,
						Point:     fmt.Sprintf("@%s 的反驳/保留意见", msg.Alias),
						Reason:    d,
					})
				}
				for _, add := range msg.StructuredSections.Additions {
					structuredAdditions = append(structuredAdditions, fmt.Sprintf("@%s：%s", msg.Alias, add))
				}
			}
		}
	}

	positions := make([]RoundtableDivergencePosition, 0, len(rt.Seats))
	repliedCount := 0
	timedOutCount := 0
	failedCount := 0
	for _, seat := range rt.Seats {
		if msg, ok := latestBySeat[seat.SeatID]; ok {
			repliedCount++
			excerpt := summarizeSeatMessageFallback(msg.Content, 240)
			positions = append(positions, RoundtableDivergencePosition{
				Seat:      "@" + seat.Alias,
				ColorSlot: seat.ColorSlot,
				Stance:    excerpt,
			})
		} else if seat.State == roundtableSeatTimedOut {
			timedOutCount++
		} else if seat.State == roundtableSeatFailed {
			failedCount++
		}
	}

	if len(structuredAgrees) > 0 {
		card.Consensus = append(card.Consensus, structuredAgrees...)
	} else if repliedCount > 0 {
		card.Consensus = append(card.Consensus, fmt.Sprintf("已完成 %d/%d 个席位的观点采集（共 %d 轮）", repliedCount, len(rt.Seats), rt.CurrentRound))
	} else {
		card.Consensus = append(card.Consensus, "尚无席位返回有效观点")
	}

	if len(card.Dissents) > 0 {
		dissentPositions := make([]RoundtableDivergencePosition, 0, len(card.Dissents))
		for _, d := range card.Dissents {
			dissentPositions = append(dissentPositions, RoundtableDivergencePosition{
				Seat:      d.Seat,
				ColorSlot: d.ColorSlot,
				Stance:    d.Reason,
			})
		}
		card.Divergences = append(card.Divergences, RoundtableDivergence{
			Point:     "各席位反驳与保留意见（规则自动汇总）",
			Positions: dissentPositions,
		})
	}
	if len(positions) > 0 {
		card.Divergences = append(card.Divergences, RoundtableDivergence{
			Point:     "各席位核心观点并列对照（规则自动提取）",
			Positions: positions,
		})
	}

	if failedCount > 0 {
		card.DecisionsNeeded = append(card.DecisionsNeeded, fmt.Sprintf("%d 个席位投递失败，请决定是否重试/单独追问或直接采纳已有意见", failedCount))
	}
	if timedOutCount > 0 {
		card.DecisionsNeeded = append(card.DecisionsNeeded, fmt.Sprintf("%d 个席位本轮超时，请决定是否补充追问或直接采纳已有意见", timedOutCount))
	}
	if len(card.Dissents) > 0 {
		card.DecisionsNeeded = append(card.DecisionsNeeded, fmt.Sprintf("存在 %d 项保留意见/分歧，请审阅各席持方理由后拍板定夺", len(card.Dissents)))
	}
	if len(card.DecisionsNeeded) == 0 {
		card.DecisionsNeeded = append(card.DecisionsNeeded, "请结合以上观点确认最终方案")
	}
	if len(structuredAdditions) > 0 {
		card.RecommendedNextAction = truncateUTF8Bytes(strings.Join(structuredAdditions, "；"), 360)
	} else {
		card.RecommendedNextAction = "核对各席位共识与保留意见后拍板推进，或在底部继续插话追问"
	}
	enrichSummaryCardColors(card, rt)
	return card
}

func (m *roundtableManager) cancelQueuedRoundtablePrompts(seats []RoundtableSeat, prefix string) int {
	if m == nil || m.mgr == nil || strings.TrimSpace(prefix) == "" {
		return 0
	}
	cancelledQueued := 0
	upperPrefix := strings.ToUpper(prefix)
	mb := m.mgr.peekPeerMailbox()
	for _, seat := range seats {
		if seat.HostHandle != "" {
			continue
		}
		if mb != nil {
			cancelledQueued += mb.RemoveByReqPrefix(seat.ConversationID, seat.WTPID, prefix)
		}
		if m.mgr.queues == nil {
			continue
		}
		for _, qItem := range m.mgr.queues.List(seat.ConversationID, seat.WTPID) {
			matches := false
			if qItem.PeerEnvelope != nil && strings.HasPrefix(strings.ToUpper(qItem.PeerEnvelope.ReqID), upperPrefix) {
				matches = true
			} else if strings.Contains(strings.ToUpper(qItem.Text), "["+upperPrefix) {
				matches = true
			}
			if matches {
				if _, removed, _ := m.mgr.queues.Remove(seat.ConversationID, seat.WTPID, qItem.ID); removed {
					cancelledQueued++
				}
			}
		}
	}
	return cancelledQueued
}

func (m *roundtableManager) Converge(ctx context.Context, id string) (*CollabRoundtable, int, string, string) {
	rtID := strings.TrimSpace(id)
	_ = m.collectTranscriptReplies(map[string]bool{rtID: true})

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, http.StatusConflict, "closed", "圆桌服务已关闭"
	}
	closeCtx := m.closeCtx
	rt := m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, http.StatusNotFound, "not_found", "未找到指定圆桌会话"
	}
	if rt.Status == roundtableStatusStopped {
		m.mu.Unlock()
		return nil, http.StatusConflict, "already_stopped", "圆桌已急停，无法收敛"
	}
	if rt.Status == roundtableStatusConverging {
		m.mu.Unlock()
		return nil, http.StatusConflict, "already_converging", "圆桌正在收敛中，请勿重复提交"
	}
	if rt.Status == roundtableStatusDone {
		m.mu.Unlock()
		return nil, http.StatusConflict, "already_done", "圆桌已完成收敛"
	}
	// Flush already-completed buffered thoughts FIRST so Converge NEVER drops finished speakers!
	m.flushBufferedThoughtsLocked(rt)
	m.evaluateTimeoutsLocked(rt)
	// P0-2 & P1-3: Cancel in-flight round fan-out goroutines, proposal extraction, speak & timeout timers.
	m.clearRoundTimeoutLocked(rt.RoundtableID)
	m.clearSpeakTimerLocked(rt.RoundtableID)
	if m.advancingGen != nil {
		m.advancingGen[rt.RoundtableID]++
	}
	m.cancelRoundContextLocked(rt.RoundtableID)
	for i := range rt.Seats {
		if isRoundtableSeatPendingWork(rt.Seats[i].State) {
			rt.Seats[i].State = roundtableSeatStopped
		}
	}
	rt.Status = roundtableStatusConverging
	rt.RoundPhase = roundtablePhaseConverging
	rt.EventSeq++
	rt.UpdatedAtMs = m.now().UnixMilli()
	seatsCopy := append([]RoundtableSeat(nil), rt.Seats...)
	prefix := roundtableReqPrefix(rt.RoundtableID)
	snapForLLM := cloneRoundtable(rt)
	m.mu.Unlock()

	// W3-P1-3: Purge any unsent queued roundtable prompts immediately when entering CONVERGING.
	m.cancelQueuedRoundtablePrompts(seatsCopy, prefix)
	m.persistOne(rtID, false)
	m.emitUpdate(snapForLLM, nil, "")

	var card *RoundtableSummaryCard
	voteCard, validVotes := buildVoteSummaryCard(snapForLLM)
	if validVotes > 0 && voteCard != nil && !hasPostVoteFollowupReplies(snapForLLM) {
		card = voteCard
	} else {
		sumFn := m.summarizeFn
		if sumFn == nil {
			sumFn = m.defaultSummarizeWithLLM
		}
		if ctx == nil {
			ctx = context.Background()
		}
		sumCtx, cancel := context.WithTimeout(ctx, roundtableConvergeLLMTimeout)
		var stopCloseWatch func() bool
		if closeCtx != nil && closeCtx != ctx {
			stopCloseWatch = context.AfterFunc(closeCtx, cancel)
		}
		var err error
		card, err = sumFn(sumCtx, snapForLLM)
		if stopCloseWatch != nil {
			stopCloseWatch()
		}
		cancel()
		if err != nil || card == nil {
			card = buildRuleFallbackSummaryCard(snapForLLM)
		} else {
			enrichSummaryCardColors(card, snapForLLM)
		}
		// P1-3: Preserve R3 deterministic vote breakdown alongside the new R4+ followup conclusion!
		if validVotes > 0 && voteCard != nil && card != nil {
			card.VoteTally = cloneVoteTallySlice(voteCard.VoteTally)
			card.AgreedItems = cloneVoteTallySlice(voteCard.AgreedItems)
			card.DisputedItems = cloneVoteTallySlice(voteCard.DisputedItems)
			card.RejectedItems = cloneVoteTallySlice(voteCard.RejectedItems)
		}
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, http.StatusConflict, "closed", "圆桌服务已关闭"
	}
	rt = m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, http.StatusNotFound, "not_found", "圆桌会话不存在"
	}
	// Guard against concurrent Stop while LLM was summarizing.
	if rt.Status == roundtableStatusStopped {
		snap := cloneRoundtable(rt)
		m.mu.Unlock()
		return snap, http.StatusConflict, "already_stopped", "圆桌在收敛期间已被急停"
	}
	nowMs := m.now().UnixMilli()
	rt.SummaryCard = card
	rt.Status = roundtableStatusDone
	rt.RoundPhase = roundtablePhaseCompleted
	rt.EventSeq++
	rt.UpdatedAtMs = nowMs
	summaryText := fmt.Sprintf("【圆桌收敛结论】共识 %d 项，分歧 %d 项，保留意见 %d 项，建议下一步：%s",
		len(card.Consensus), len(card.Divergences), len(card.Dissents), card.RecommendedNextAction)
	if len(card.VoteTally) > 0 {
		summaryText = fmt.Sprintf("【圆桌投票结论】达成一致 %d 项，争议保留 %d 项，否决 %d 项，建议下一步：%s",
			len(card.AgreedItems), len(card.DisputedItems), len(card.RejectedItems), card.RecommendedNextAction)
	}
	summaryMsg := RoundtableMessage{
		MsgID:       fmt.Sprintf("m_%03d", len(rt.Messages)+1),
		Round:       rt.CurrentRound,
		Kind:        "summary",
		Content:     sanitizeRoundtableContent(summaryText),
		CreatedAtMs: nowMs,
	}
	rt.Messages = append(rt.Messages, summaryMsg)
	finalSnap := cloneRoundtable(rt)
	m.mu.Unlock()

	m.persistOne(rtID, false)
	m.emitUpdate(finalSnap, &summaryMsg, "")
	return finalSnap, http.StatusOK, "", ""
}

func (m *roundtableManager) Stop(id string, sendCtrlC bool) (*CollabRoundtable, int, int, int, string, string) {
	m.mu.Lock()
	rt := m.items[strings.TrimSpace(id)]
	if rt == nil {
		m.mu.Unlock()
		return nil, 0, 0, http.StatusNotFound, "not_found", "未找到指定圆桌会话"
	}
	nowMs := m.now().UnixMilli()
	var thinkingPIDs []uint32
	for i := range rt.Seats {
		if rt.Seats[i].State == roundtableSeatThinking && rt.Seats[i].HostHandle == "" && rt.Seats[i].WTPID > 0 {
			thinkingPIDs = append(thinkingPIDs, rt.Seats[i].WTPID)
		}
		if isRoundtableSeatActive(rt.Seats[i].State) {
			rt.Seats[i].State = roundtableSeatStopped
		}
		// Stop discards unspoken buffered thoughts & clears queue position.
		rt.Seats[i].QueuePosition = 0
		rt.Seats[i].BufferedThought = nil
	}
	rt.ActiveSpeakerSeatID = ""
	rt.SpeakQueue = []string{}
	rt.Status = roundtableStatusStopped
	rt.EventSeq++
	rt.UpdatedAtMs = nowMs
	m.clearRoundTimeoutLocked(rt.RoundtableID)
	m.clearSpeakTimerLocked(rt.RoundtableID)
	if m.advancingGen != nil {
		m.advancingGen[rt.RoundtableID]++
	}
	m.cancelRoundContextLocked(rt.RoundtableID)
	stopMsg := RoundtableMessage{
		MsgID:       fmt.Sprintf("m_%03d", len(rt.Messages)+1),
		Round:       rt.CurrentRound,
		Kind:        "system",
		Content:     "已触发圆桌全员急停，取消后续未发排队消息。",
		CreatedAtMs: nowMs,
	}
	rt.Messages = append(rt.Messages, stopMsg)
	seatsCopy := append([]RoundtableSeat(nil), rt.Seats...)
	prefix := roundtableReqPrefix(rt.RoundtableID)
	rtID := rt.RoundtableID
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	m.persistOne(rtID, false)

	// Cancel any unsent queued roundtable prompts matching this roundtable's req_id prefix.
	cancelledQueued := m.cancelQueuedRoundtablePrompts(seatsCopy, prefix)

	ctrlCSent := 0
	if sendCtrlC && m.sendCtrlCFn != nil {
		for _, pid := range thinkingPIDs {
			if m.sendCtrlCFn(pid) == nil {
				ctrlCSent++
			}
		}
	}

	m.emitUpdate(snap, &stopMsg, "")
	return snap, cancelledQueued, ctrlCSent, http.StatusOK, "", ""
}

// --- HTTP Routes ---

func isTempWebGatewayRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	ra, ok := RelayAuthFromContext(r.Context())
	return ok && (ra.IsWebGateway() || ra.Transport == RelayTransportWeb)
}

// enforceRoundtableActiveLockGuard blocks non-human loopback Bearer/Agent callers from
// creating, advancing, converging, interjecting, retrying, or Ctrl+C-stopping roundtables while
// an active_fed_turn or voice-readonly-turn lock is held on this host (P2-1).
func enforceRoundtableActiveLockGuard(r *http.Request, mgr *agyManager) (int, string, string) {
	if !hasActiveNonExpiredFedTurn() && !hasAnyActiveVoiceReadOnlyTurn() {
		return 0, "", ""
	}
	var uiNonces *fedUINonceManager
	if mgr != nil {
		uiNonces = mgr.getUINonces()
	}
	if isVerifiedHumanBrowserOrMobile(r, uiNonces) {
		return 0, "", ""
	}
	return http.StatusForbidden, "forbidden_during_active_lock", "当前主机存在活跃受控/只读安全锁，禁止非人类调用方操作圆桌广播或发送中断键"
}

func registerCollabRoundtableRoutes(
	mux *http.ServeMux,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	rtMgr *roundtableManager,
) {
	if mux == nil || rtMgr == nil {
		return
	}

	writeRTJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}

	mux.HandleFunc("/api/collab/roundtables", func(w http.ResponseWriter, r *http.Request) {
		if checkAuth != nil && !checkAuth(w, r) {
			return
		}
		switch r.Method {
		case http.MethodGet:
			q := r.URL.Query()
			statusFilter := strings.TrimSpace(q.Get("status"))
			if statusFilter == "" {
				if q.Get("active") == "1" || strings.EqualFold(q.Get("active"), "true") {
					statusFilter = "active"
				} else {
					statusFilter = "all"
				}
			}
			offset, _ := strconv.Atoi(q.Get("offset"))
			limit, _ := strconv.Atoi(q.Get("limit"))
			includeMsgs := q.Get("include_messages") == "1" || strings.EqualFold(q.Get("include_messages"), "true")
			res := rtMgr.ListPaginated(statusFilter, offset, limit, includeMsgs)
			writeRTJSON(w, http.StatusOK, map[string]any{
				"ok":            true,
				"roundtables":   res.Roundtables,
				"total":         res.Total,
				"active_count":  res.ActiveCount,
				"history_count": res.HistoryCount,
				"has_more":      res.HasMore,
			})
		case http.MethodPost:
			if st, code, msg := enforceRoundtableActiveLockGuard(r, rtMgr.mgr); code != "" {
				writeRTJSON(w, st, map[string]any{"ok": false, "code": code, "error": msg})
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
			var req createRoundtableRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeRTJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_json", "error": "无效的 JSON 请求体"})
				return
			}
			if isTempWebGatewayRequest(r) {
				reqAutoAdv := req.AutoAdvance != nil && *req.AutoAdvance
				reqAutoConv := req.AutoConverge != nil && *req.AutoConverge
				if len(req.Selectors) > roundtableTempWebMaxSeats || req.MaxRounds > roundtableTempWebMaxRounds || reqAutoAdv || reqAutoConv {
					writeRTJSON(w, http.StatusForbidden, map[string]any{
						"ok":    false,
						"code":  "forbidden_in_temp_web",
						"error": "公网临时网页会话不支持 3 席及以上并发派发、多轮或自动推进圆桌（最多支持 2 席单轮）",
					})
					return
				}
				if req.MaxRounds == 0 {
					req.MaxRounds = roundtableTempWebMaxRounds
				}
				// Hard-lock temp web to manual single-round mode.
				req.AutoAdvance = boolPtr(false)
				req.AutoConverge = boolPtr(false)
			}
			rt, status, errCode, errMsg := rtMgr.Create(r.Context(), req)
			if errCode != "" {
				writeRTJSON(w, status, map[string]any{"ok": false, "code": errCode, "error": errMsg})
				return
			}
			writeRTJSON(w, status, map[string]any{
				"ok":         true,
				"roundtable": rt,
			})
		default:
			http.Error(w, "GET or POST only", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/api/collab/roundtables/", func(w http.ResponseWriter, r *http.Request) {
		if checkAuth != nil && !checkAuth(w, r) {
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/collab/roundtables/")
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) == 0 || strings.TrimSpace(parts[0]) == "" {
			http.NotFound(w, r)
			return
		}
		rtID := strings.TrimSpace(parts[0])

		if len(parts) == 1 {
			if r.Method != http.MethodGet {
				http.Error(w, "GET only", http.StatusMethodNotAllowed)
				return
			}
			rt, ok := rtMgr.Get(rtID)
			if !ok {
				writeRTJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "not_found", "error": "未找到圆桌会话"})
				return
			}
			writeRTJSON(w, http.StatusOK, map[string]any{
				"ok":         true,
				"roundtable": rt,
			})
			return
		}

		// POST /api/collab/roundtables/{id}/seats/{seat_id}/retry
		if len(parts) == 4 && parts[1] == "seats" && parts[3] == "retry" && r.Method == http.MethodPost {
			if st, code, msg := enforceRoundtableActiveLockGuard(r, rtMgr.mgr); code != "" {
				writeRTJSON(w, st, map[string]any{"ok": false, "code": code, "error": msg})
				return
			}
			if isTempWebGatewayRequest(r) {
				writeRTJSON(w, http.StatusForbidden, map[string]any{
					"ok":    false,
					"code":  "forbidden_in_temp_web",
					"error": "公网临时网页会话不支持单席重试派发",
				})
				return
			}
			seatID := strings.TrimSpace(parts[2])
			rt, retriedSeatID, reqID, status, errCode, errMsg := rtMgr.RetrySeat(r.Context(), rtID, seatID)
			if errCode != "" {
				writeRTJSON(w, status, map[string]any{"ok": false, "code": errCode, "error": errMsg})
				return
			}
			writeRTJSON(w, status, map[string]any{
				"ok":              true,
				"roundtable":      rt,
				"retried_seat_id": retriedSeatID,
				"req_id":          reqID,
			})
			return
		}

		if len(parts) == 2 && r.Method == http.MethodPost {
			switch parts[1] {
			case "next":
				if st, code, msg := enforceRoundtableActiveLockGuard(r, rtMgr.mgr); code != "" {
					writeRTJSON(w, st, map[string]any{"ok": false, "code": code, "error": msg})
					return
				}
				if isTempWebGatewayRequest(r) {
					writeRTJSON(w, http.StatusForbidden, map[string]any{
						"ok":    false,
						"code":  "forbidden_in_temp_web",
						"error": "公网临时网页会话不支持推进多轮圆桌派发（最多支持 2 席单轮）",
					})
					return
				}
				rt, status, errCode, errMsg := rtMgr.NextRound(r.Context(), rtID)
				if errCode != "" {
					writeRTJSON(w, status, map[string]any{"ok": false, "code": errCode, "error": errMsg})
					return
				}
				writeRTJSON(w, status, map[string]any{"ok": true, "roundtable": rt})
				return
			case "interject":
				if st, code, msg := enforceRoundtableActiveLockGuard(r, rtMgr.mgr); code != "" {
					writeRTJSON(w, st, map[string]any{"ok": false, "code": code, "error": msg})
					return
				}
				if isTempWebGatewayRequest(r) {
					writeRTJSON(w, http.StatusForbidden, map[string]any{
						"ok":    false,
						"code":  "forbidden_in_temp_web",
						"error": "公网临时网页会话不支持圆桌插话或备注写入",
					})
					return
				}
				r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
				var req interjectRoundtableRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					writeRTJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_json", "error": "无效的 JSON 请求体"})
					return
				}
				rt, msg, triggeredRound, status, errCode, errMsg := rtMgr.Interject(r.Context(), rtID, req)
				if errCode != "" {
					writeRTJSON(w, status, map[string]any{"ok": false, "code": errCode, "error": errMsg})
					return
				}
				writeRTJSON(w, status, map[string]any{
					"ok":              true,
					"roundtable":      rt,
					"message":         msg,
					"triggered_round": triggeredRound,
				})
				return
			case "retry":
				if st, code, msg := enforceRoundtableActiveLockGuard(r, rtMgr.mgr); code != "" {
					writeRTJSON(w, st, map[string]any{"ok": false, "code": code, "error": msg})
					return
				}
				if isTempWebGatewayRequest(r) {
					writeRTJSON(w, http.StatusForbidden, map[string]any{
						"ok":    false,
						"code":  "forbidden_in_temp_web",
						"error": "公网临时网页会话不支持单席重试派发",
					})
					return
				}
				r.Body = http.MaxBytesReader(w, r.Body, 4*1024)
				var req retrySeatRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					writeRTJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_json", "error": "无效的 JSON 请求体"})
					return
				}
				rt, retriedSeatID, reqID, status, errCode, errMsg := rtMgr.RetrySeat(r.Context(), rtID, req.SeatID)
				if errCode != "" {
					writeRTJSON(w, status, map[string]any{"ok": false, "code": errCode, "error": errMsg})
					return
				}
				writeRTJSON(w, status, map[string]any{
					"ok":              true,
					"roundtable":      rt,
					"retried_seat_id": retriedSeatID,
					"req_id":          reqID,
				})
				return
			case "converge":
				if st, code, msg := enforceRoundtableActiveLockGuard(r, rtMgr.mgr); code != "" {
					writeRTJSON(w, st, map[string]any{"ok": false, "code": code, "error": msg})
					return
				}
				rt, status, errCode, errMsg := rtMgr.Converge(r.Context(), rtID)
				if errCode != "" {
					writeRTJSON(w, status, map[string]any{"ok": false, "code": errCode, "error": errMsg})
					return
				}
				writeRTJSON(w, status, map[string]any{"ok": true, "roundtable": rt})
				return
			case "stop":
				if st, code, msg := enforceRoundtableActiveLockGuard(r, rtMgr.mgr); code != "" {
					writeRTJSON(w, st, map[string]any{"ok": false, "code": code, "error": msg})
					return
				}
				r.Body = http.MaxBytesReader(w, r.Body, 4*1024)
				var req stopRoundtableRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				if isTempWebGatewayRequest(r) && req.SendCtrlC {
					writeRTJSON(w, http.StatusForbidden, map[string]any{
						"ok":    false,
						"code":  "forbidden_in_temp_web",
						"error": "公网临时网页会话不支持群发 Ctrl+C 中断终端，请使用普通急停",
					})
					return
				}
				rt, cancelledQ, ctrlCSent, status, errCode, errMsg := rtMgr.Stop(rtID, req.SendCtrlC)
				if errCode != "" {
					writeRTJSON(w, status, map[string]any{"ok": false, "code": errCode, "error": errMsg})
					return
				}
				writeRTJSON(w, status, map[string]any{
					"ok":               true,
					"roundtable":       rt,
					"cancelled_queued": cancelledQ,
					"ctrl_c_sent":      ctrlCSent,
				})
				return
			}
		}
		http.NotFound(w, r)
	})
}
