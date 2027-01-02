package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// AgyChatTool represents one tool call and its folded result inside a chat item.
type AgyChatTool struct {
	Name          string        `json:"name"`
	Summary       string        `json:"summary,omitempty"`
	ArgsPreview   string        `json:"args_preview,omitempty"`
	OutputPreview string        `json:"output_preview,omitempty"`
	ExitCode      *int          `json:"exit_code,omitempty"`
	Status        string        `json:"status"` // "running" | "done" | "error"
	PlanSteps     []AgyPlanStep `json:"-"`
	FilePaths     []string      `json:"-"`
}

// AgyChatAttachment stores lossless attachment metadata (internal-only, zero wire bloat).
type AgyChatAttachment struct {
	Name      string `json:"-"`
	MimeType  string `json:"-"`
	SizeBytes int64  `json:"-"`
	LocalPath string `json:"-"`
}

// AgyPlanStep represents one checklist step from agy `update_steps` or Claude `TodoWrite`.
type AgyPlanStep struct {
	Title  string `json:"title"`
	Status string `json:"status"` // "pending" | "in_progress" | "done" | "skipped" | "failed"
}

// AgyQuestion represents one structured question inside an ask_question tool call.
type AgyQuestion struct {
	Question      string   `json:"question"`
	IsMultiSelect bool     `json:"is_multi_select"`
	Options       []string `json:"options"`
}

// AgyPendingQuestion represents an active ask_question waiting for user input.
type AgyPendingQuestion struct {
	Seq       int           `json:"seq"`
	ID        string        `json:"id"`
	Questions []AgyQuestion `json:"questions"`
}

// AgyChatItem is a normalized chat message rendered in the mobile/web Chat UI.
type AgyChatItem struct {
	Seq            int                 `json:"seq"`
	ID             string              `json:"id"`
	Role           string              `json:"role"` // "user" | "assistant" | "tool" | "system"
	Content        string              `json:"content,omitempty"`
	Thinking       string              `json:"thinking,omitempty"`
	Status         string              `json:"status"` // "done" | "running" | "error"
	CreatedAt      string              `json:"created_at,omitempty"`
	Model          string              `json:"model,omitempty"`
	Tools          []AgyChatTool       `json:"tools,omitempty"`
	Questions      []AgyQuestion       `json:"questions,omitempty"`
	Attachments    []AgyChatAttachment `json:"-"`
	RoundtableMeta *RoundtableChatMeta `json:"roundtable_meta,omitempty"`
}

// AgyTabSummary describes a live wt-mirror tab and its detected AI CLI child process.
type AgyTabSummary struct {
	WTPID          uint32              `json:"wt_pid"`
	AgyPID         uint32              `json:"agy_pid,omitempty"`
	HasAgy         bool                `json:"has_agy"`
	Headless       bool                `json:"headless,omitempty"`
	Provider       string              `json:"provider,omitempty"` // "agy" | "claude" | "codex" | "pi"
	Title          string              `json:"title"`
	Cwd            string              `json:"cwd"`
	ConversationID string              `json:"conversation_id,omitempty"`
	BindSource     string              `json:"bind_source,omitempty"` // "hook" | "manual" | "cmdline" | "auto"
	RunState          string              `json:"run_state"`             // "needs_review" | "error" | "running" | "waiting" | "idle"
	MainRunState      string              `json:"main_run_state,omitempty"`
	RunningSubagents  int                 `json:"running_subagents,omitempty"`
	RunningTasks      int                 `json:"running_tasks,omitempty"`
	WaitingTimers     int                 `json:"waiting_timers,omitempty"`
	HasPendingAuth    bool                `json:"has_pending_auth,omitempty"`
	PendingQueueCount int                 `json:"pending_queue_count,omitempty"`
	StateReason       string              `json:"state_reason,omitempty"`
	StateSeq          int                 `json:"state_seq,omitempty"`
	ReviewKind        string              `json:"review_kind,omitempty"`
	ReviewTargetSeq   int                 `json:"review_target_seq,omitempty"`
	Preview           string              `json:"preview,omitempty"`
	UpdatedAt      string              `json:"updated_at,omitempty"`
	StartedAt      int64               `json:"started_at,omitempty"`
	LastActiveAt   int64               `json:"last_active_at,omitempty"`
	Pinned         bool                `json:"pinned,omitempty"`
	PinnedAt       int64               `json:"pinned_at,omitempty"`
	Alias          string              `json:"alias,omitempty"`
	MentionLabel   string              `json:"mention_label,omitempty"`
	Role           *SessionRoleSummary `json:"role,omitempty"`
	Team           *SessionTeamInfo    `json:"team,omitempty"`
	ActiveTimers   []AgyTimerSummary   `json:"active_timers,omitempty"`
	ActiveTasks    []AgyTaskSummary    `json:"active_tasks,omitempty"`
	DraftText      string                `json:"draft_text,omitempty"`
	DraftUpdatedAt int64                 `json:"draft_updated_at,omitempty"`
	FedExposure           *FedExposureSummary   `json:"fed_exposure,omitempty"`
	ActiveFedTurn         *FedActiveTurnSummary `json:"active_fed_turn,omitempty"`
	InRoundtable          bool                  `json:"in_roundtable"`
	ActiveRoundtableID    string                `json:"active_roundtable_id,omitempty"`
	ActiveRoundtableCount int                   `json:"active_roundtable_count,omitempty"`
	RoundtableTopic       string                `json:"roundtable_topic,omitempty"`
	RoundtableRound       int                   `json:"roundtable_round,omitempty"`
	RoundtableMaxRounds   int                   `json:"roundtable_max_rounds,omitempty"`
	RoundtablePhase       string                `json:"roundtable_phase,omitempty"`
	RoundtableSeatState   string                `json:"roundtable_seat_state,omitempty"`
	ResumeMetaView
}

// AgyConversationSummary describes a conversation found across Agy / Claude / Codex / pi.
type AgyConversationSummary struct {
	ConversationID        string                `json:"conversation_id"`
	Provider              string                `json:"provider,omitempty"` // "agy" | "claude" | "codex" | "pi"
	Title                 string                `json:"title"`
	Cwd                   string                `json:"cwd,omitempty"`
	Preview               string                `json:"preview,omitempty"`
	UpdatedAt             string                `json:"updated_at"`
	LastActiveAt          int64                 `json:"last_active_at,omitempty"`
	Pinned                bool                  `json:"pinned,omitempty"`
	PinnedAt              int64                 `json:"pinned_at,omitempty"`
	Alias                 string                `json:"alias,omitempty"`
	Role                  *SessionRoleSummary   `json:"role,omitempty"`
	MessageCount          int                   `json:"message_count"`
	BoundPID              uint32                `json:"bound_pid,omitempty"`
	RunState              string                `json:"run_state"` // "needs_review" | "error" | "running" | "waiting" | "idle"
	StateReason           string                `json:"state_reason,omitempty"`
	StateSeq              int                   `json:"state_seq,omitempty"`
	ReviewKind            string                `json:"review_kind,omitempty"`
	ReviewTargetSeq       int                   `json:"review_target_seq,omitempty"`
	ActiveTimers          []AgyTimerSummary     `json:"active_timers,omitempty"`
	ActiveTasks           []AgyTaskSummary      `json:"active_tasks,omitempty"`
	DraftText             string                `json:"draft_text,omitempty"`
	DraftUpdatedAt        int64                 `json:"draft_updated_at,omitempty"`
	FedExposure           *FedExposureSummary   `json:"fed_exposure,omitempty"`
	ActiveFedTurn         *FedActiveTurnSummary `json:"active_fed_turn,omitempty"`
	InRoundtable          bool                  `json:"in_roundtable"`
	ActiveRoundtableID    string                `json:"active_roundtable_id,omitempty"`
	ActiveRoundtableCount int                   `json:"active_roundtable_count,omitempty"`
	RoundtableTopic       string                `json:"roundtable_topic,omitempty"`
	RoundtableRound       int                   `json:"roundtable_round,omitempty"`
	RoundtableMaxRounds   int                   `json:"roundtable_max_rounds,omitempty"`
	RoundtablePhase       string                `json:"roundtable_phase,omitempty"`
	RoundtableSeatState   string                `json:"roundtable_seat_state,omitempty"`
	ResumeMetaView
}

type agyBinding struct {
	WTPID            uint32    `json:"wt_pid"`
	AgyPID           uint32    `json:"agy_pid,omitempty"`
	AgentPID         uint32    `json:"agent_pid,omitempty"`
	AgentStartedAt   time.Time `json:"agent_started_at,omitempty"`
	SessionStartedAt time.Time `json:"session_started_at,omitempty"`
	Provider         string    `json:"provider,omitempty"`
	ConversationID   string    `json:"conversation_id"`
	Source           string    `json:"source"` // "hook" | "manual" | "cmdline" | "auto" | "clear" | "new" | "restart"
	RunState          string    `json:"run_state,omitempty"`
	StateReason       string    `json:"state_reason,omitempty"`
	RunStateUpdatedAt time.Time `json:"-"`
	UpdatedAt         time.Time `json:"updated_at"`
	Cleared          bool      `json:"-"`
	PrevConvID       string    `json:"-"`
	ClearedAt        time.Time `json:"-"`
}

type cachedMeta struct {
	size           int64
	modNano        int64
	hasRunningTool bool
	summary        AgyConversationSummary
}

const (
	headerFingerprintLen      = 256
	tailFingerprintLen        = 64
	maxAgyTranscriptLineBytes = 8 * 1024 * 1024
	maxTranscriptCacheEntries = 24
)

type fileHeaderFingerprint struct {
	data [headerFingerprintLen]byte
	n    int
}

type fileTailFingerprint struct {
	data [tailFingerprintLen]byte
	n    int
}

func readHeaderFingerprint(f *os.File) (fileHeaderFingerprint, error) {
	return readHeaderFingerprintUpTo(f, headerFingerprintLen)
}

func readHeaderFingerprintUpTo(f *os.File, limit int64) (fileHeaderFingerprint, error) {
	var fp fileHeaderFingerprint
	if limit <= 0 {
		return fp, nil
	}
	want := headerFingerprintLen
	if limit < int64(want) {
		want = int(limit)
	}
	n, err := f.ReadAt(fp.data[:want], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return fp, err
	}
	fp.n = n
	return fp, nil
}

func headerFingerprintMatches(prev, cur fileHeaderFingerprint) bool {
	return prev.n > 0 && cur.n >= prev.n && bytes.Equal(prev.data[:prev.n], cur.data[:prev.n])
}

func readTailFingerprintAt(f *os.File, endOffset int64) (fileTailFingerprint, error) {
	var fp fileTailFingerprint
	if endOffset <= 0 {
		return fp, nil
	}
	start := endOffset - tailFingerprintLen
	want := tailFingerprintLen
	if start < 0 {
		want = int(endOffset)
		start = 0
	}
	n, err := f.ReadAt(fp.data[:want], start)
	if err != nil && !errors.Is(err, io.EOF) {
		return fp, err
	}
	fp.n = n
	return fp, nil
}

func tailFingerprintMatchesAt(f *os.File, endOffset int64, prev fileTailFingerprint) bool {
	if prev.n == 0 || endOffset <= 0 {
		return false
	}
	cur, err := readTailFingerprintAt(f, endOffset)
	if err != nil {
		return false
	}
	return cur.n == prev.n && bytes.Equal(cur.data[:prev.n], prev.data[:prev.n])
}

// readBoundedLine reads one line from r, reporting exact raw bytes consumed and whether
// the line ended with '\n'. Oversized lines (> maxBytes) are drained up to '\n' or EOF
// without retaining them in memory.
func readBoundedLine(r *bufio.Reader, maxBytes int) ([]byte, int64, bool, bool, error) {
	var buf []byte
	var rawBytes int64
	tooLong := false
	for {
		frag, err := r.ReadSlice('\n')
		rawBytes += int64(len(frag))
		if !tooLong && len(frag) > 0 {
			if len(buf)+len(frag) > maxBytes {
				tooLong = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if err == nil {
			return buf, rawBytes, true, tooLong, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return buf, rawBytes, false, tooLong, io.EOF
		}
		return buf, rawBytes, false, tooLong, err
	}
}

type sfCall[T any] struct {
	wg       sync.WaitGroup
	val      T
	err      error
	panicked bool
	panicVal any
}

// convSingleflight deduplicates concurrent in-flight parses for the same conversation ID.
// Its zero value is ready to use.
type convSingleflight[T any] struct {
	mu sync.Mutex
	m  map[string]*sfCall[T]
}

func (g *convSingleflight[T]) Do(key string, fn func() (T, error)) (T, error) {
	g.mu.Lock()
	if g.m == nil {
		g.m = make(map[string]*sfCall[T])
	}
	if c, ok := g.m[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		if c.panicked {
			var zero T
			return zero, fmt.Errorf("singleflight call panicked: %v", c.panicVal)
		}
		return c.val, c.err
	}
	c := new(sfCall[T])
	c.wg.Add(1)
	g.m[key] = c
	g.mu.Unlock()

	normalReturn := false
	defer func() {
		if !normalReturn {
			c.panicked = true
			c.panicVal = recover()
			g.mu.Lock()
			delete(g.m, key)
			g.mu.Unlock()
			c.wg.Done()
			panic(c.panicVal)
		}
		g.mu.Lock()
		delete(g.m, key)
		g.mu.Unlock()
		c.wg.Done()
	}()

	c.val, c.err = fn()
	normalReturn = true
	return c.val, c.err
}

// nextMonotonicUnixNano returns a real UnixNano timestamp that strictly increases across
// calls even under coarse OS timer resolution (e.g. Windows tight loops).
func nextMonotonicUnixNano(clock *atomic.Int64) int64 {
	now := time.Now().UnixNano()
	for {
		prev := clock.Load()
		next := now
		if next <= prev {
			next = prev + 1
		}
		if clock.CompareAndSwap(prev, next) {
			return next
		}
	}
}

type cachedTranscript struct {
	size                  int64
	modNano               int64
	fullSize              int64
	fullModNano           int64
	hasRunningTool        bool
	items                 []AgyChatItem
	planSteps             []AgyPlanStep
	planStepsTurnGap      int
	planStepsUpdatedAt    time.Time
	runState              string
	rawRunState           string
	stateReason           string
	stateSeq              int
	reviewTargetSeq       int
	lastSeq               int
	title                 string
	accessed              time.Time
	accessedUnixNano      *atomic.Int64
	byteOffset            int64
	lineNo                int
	headerFingerprint     fileHeaderFingerprint
	tailFingerprint       fileTailFingerprint
	pendingToolIdx        int
	pendingToolSlot       int
	isSubagentMode        bool
	firstStepSeen         bool
	fullByteOffset        int64
	fullLineNo            int
	fullHeaderFingerprint fileHeaderFingerprint
	fullTailFingerprint   fileTailFingerprint
	pendingTruncatedRefs  []truncatedStepRef
	hadHydratedItems      bool
}

func (c cachedTranscript) effectiveAccessedNano() int64 {
	var ts int64
	if c.accessedUnixNano != nil {
		ts = c.accessedUnixNano.Load()
	}
	if !c.accessed.IsZero() {
		if a := c.accessed.UnixNano(); a > ts {
			ts = a
		}
	}
	return ts
}

type agyManager struct {
	mu                   sync.RWMutex
	persistMu            sync.Mutex
	telemetry            *telemetryStore
	diag                 *diagHub
	teams                *agyTeamTracker
	authPrompts          *authPromptManager
	peerState            *peerCollabStore
	titleGen             *titleSummarizer
	dismissed            *dismissedStateStore
	queues               *agyQueueStore
	peerMailbox          *peerMailbox
	drafts               *agyDraftStore
	roles                *agyRoleStore
	aliases              *agyAliasStore
	sessionMeta          *agySessionMetaStore
	astudio              *astudioManager
	retryExhaustedByWT   map[uint32]bool
	retrySyncAtByWT      map[uint32]time.Time
	retryRefreshInFlight map[uint32]bool
	retryEpochByWT       map[uint32]uint64
	bindingsByWT         map[uint32]agyBinding        // wt_pid -> binding
	liveAgentByWT        map[uint32]detectedAgentProc // wt_pid -> cached live agent child process
	liveAgentSeenPIDs    map[uint32]bool              // live session PIDs covered by liveAgentByWT
	liveAgentAt          time.Time                    // timestamp of liveAgentByWT snapshot
	liveTitleByWT        map[uint32]string            // wt_pid -> latest live OSC title
	liveTitleAtByWT      map[uint32]time.Time         // wt_pid -> timestamp of liveTitleByWT entry
	customTitles         map[string]string            // convID -> custom or auto-refreshed title
	cmdCache             map[uint32]string            // agy_pid -> cmdline
	cmdArgsCache         map[uint32]cachedProcArgs    // agy_pid -> parsed argv + lossless flag
	cmdCacheAt           time.Time
	lastFreshScanAt      map[uint32]time.Time
	lastInputAt          map[uint32]time.Time
	pendingLaunch        map[uint32]chan struct{}
	metaCache            map[string]cachedMeta
	transcriptCache      map[string]cachedTranscript
	transcriptLRUClock   atomic.Int64
	transcriptSF         convSingleflight[cachedTranscript]
	sessionFileIndex     *sessionFileIndexCache
	subscribers          map[chan struct{}]struct{}
	eventSubs            map[chan []byte]struct{}
	onTabCleared         func(uint32)
	fedMgr               *FedManager
	fedExec              *ExistingTabExecutor
	uiNonces             *fedUINonceManager
	doctor               *doctorEngine
	roundtables          *roundtableManager
	clientMsgDedup       *clientMsgDedupStore
}

func (m *agyManager) getClientMsgDedup() *clientMsgDedupStore {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	d := m.clientMsgDedup
	m.mu.RUnlock()
	if d != nil {
		return d
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.clientMsgDedup == nil {
		m.clientMsgDedup = newClientMsgDedupStore(clientMsgDedupMaxEntries, clientMsgDedupTTL)
	}
	return m.clientMsgDedup
}

// cachedTranscriptItemCount returns the last cached item count for convID purely from RAM
// without touching disk or triggering an expensive multi-MB transcript re-parse on the PTY
// send critical path. Returns -1 when no RAM baseline exists so DrainOnce conservatively
// respects queueDispatchGrace instead of misinterpreting cold cache as an empty transcript.
func (m *agyManager) cachedTranscriptItemCount(convID string) int {
	if m == nil || !isValidConvID(convID) {
		return -1
	}
	if prov, rawID := splitConvID(convID); prov == providerAStudio && m.astudio != nil {
		if ct, _, _, err := m.astudio.GetTranscript(rawID); err == nil {
			return len(ct.items)
		}
		return -1
	}
	m.mu.RLock()
	if c, ok := m.transcriptCache[convID]; ok {
		n := len(c.items)
		m.mu.RUnlock()
		return n
	}
	if mc, ok := m.metaCache[convID]; ok && mc.summary.MessageCount > 0 {
		n := mc.summary.MessageCount
		m.mu.RUnlock()
		return n
	}
	m.mu.RUnlock()
	return -1
}

// maybeAppendSessionAliasMappingHint skips enumerating live sessions/brokers on the send
// critical path when outgoing text has no '@' mention (or is a slash command / already tagged).
func (m *agyManager) maybeAppendSessionAliasMappingHint(text string, getCachedTitle func(uint32) string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || strings.HasPrefix(trimmed, "/") || !strings.Contains(text, "@") || strings.Contains(text, aliasMappingPrefix) {
		return text
	}
	return appendSessionAliasMappingHint(text, resolveActiveAliasTargetsFn(m, getCachedTitle))
}

func (m *agyManager) SetUINonces(u *fedUINonceManager) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.uiNonces = u
	m.mu.Unlock()
}

func (m *agyManager) getUINonces() *fedUINonceManager {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	u := m.uiNonces
	m.mu.RUnlock()
	return u
}

func (m *agyManager) SetFederation(fedMgr *FedManager, fedExec *ExistingTabExecutor) {
	m.mu.Lock()
	m.fedMgr = fedMgr
	m.fedExec = fedExec
	m.mu.Unlock()
}

func (m *agyManager) getFedMgr() *FedManager {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	fm := m.fedMgr
	m.mu.RUnlock()
	return fm
}

func (m *agyManager) getFedExec() *ExistingTabExecutor {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	fe := m.fedExec
	m.mu.RUnlock()
	return fe
}

// peekPeerMailbox returns the existing peerMailbox under m.mu.RLock without allocating.
func (m *agyManager) peekPeerMailbox() *peerMailbox {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	mb := m.peerMailbox
	m.mu.RUnlock()
	return mb
}

func (m *agyManager) getPeerMailbox() *peerMailbox {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	mb := m.peerMailbox
	m.mu.RUnlock()
	if mb != nil {
		return mb
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.peerMailbox == nil {
		m.peerMailbox = newPeerMailbox()
		if m.queues != nil {
			m.peerMailbox.SetOnChange(m.queues.poke)
		}
	}
	return m.peerMailbox
}

// isDirectRemoteClientAddr reports whether remoteAddr belongs to a non-loopback private LAN
// or Tailscale CGNAT client (e.g. Android direct-connect using Bearer auth without relay mTLS).
func isDirectRemoteClientAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || ip.IsLoopback() {
		return false
	}
	v4 := ip.To4()
	if v4 != nil {
		if v4.IsPrivate() {
			return true
		}
		_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
		if cgnat != nil && cgnat.Contains(v4) {
			return true
		}
	}
	return ip.IsPrivate()
}

func hasLeadingPeerProtocolTag(text string) bool {
	if reqID, _ := extractLeadingPeerTag(text); reqID != "" {
		return true
	}
	if rtID, ok := parseRoundtableDoneFromText(text); ok && rtID != "" {
		return true
	}
	return false
}

// isAgentOrPeerRequest is the unified ingress classifier separating inter-agent / CLI / MCP
// requests (routed to peerMailbox) from human desktop browser, mobile mTLS, WebGateway, and
// Android direct LAN/Tailscale requests (routed to human agyQueueStore).
// IMPORTANT: explicitEnv MUST come from the caller's JSON request field (req.Envelope), NEVER
// from text-extracted normEnv, so humans typing "[REQ-1234-01] ..." are never misclassified.
func isAgentOrPeerRequest(
	r *http.Request,
	uiNonces *fedUINonceManager,
	explicitEnv *PeerEnvelope,
	srcWTPID uint32,
	explicitSrc string,
	propFedTurn *FedActiveTurnState,
) bool {
	return isAgentOrPeerRequestWithText(r, uiNonces, explicitEnv, srcWTPID, explicitSrc, propFedTurn, "")
}

// isAgentOrPeerRequestWithText extends isAgentOrPeerRequest with no_auth loopback hardening:
// an unverified direct loopback caller (no human browser session cookie, no valid browser auth
// cookie, no browser Origin / proxy X-Forwarded-For, no mobile mTLS / WebGateway / admin header)
// sending a message with an anchored collaboration protocol tag ([REQ/ACK/DONE/PING/PROGRESS ...])
// is classified as a peer/agent request even when no_auth=true omits the Authorization header.
func isAgentOrPeerRequestWithText(
	r *http.Request,
	uiNonces *fedUINonceManager,
	explicitEnv *PeerEnvelope,
	srcWTPID uint32,
	explicitSrc string,
	propFedTurn *FedActiveTurnState,
	text string,
) bool {
	if propFedTurn != nil || explicitEnv != nil || srcWTPID > 0 || strings.TrimSpace(explicitSrc) != "" {
		return true
	}
	if r == nil {
		return false
	}
	if isAgentClientRequest(r) {
		return true
	}
	if isVerifiedHumanBrowserOrMobile(r, uiNonces) {
		return false
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" && !verifyLoopbackAdminHeader(r) {
		if isDirectRemoteClientAddr(r.RemoteAddr) {
			return false
		}
		return true
	}
	if isLoopbackRemoteAddr(r.RemoteAddr) &&
		strings.TrimSpace(r.Header.Get("Origin")) == "" &&
		strings.TrimSpace(r.Header.Get("X-Forwarded-For")) == "" &&
		!hasValidBrowserAuthCookie(r, uiNonces) &&
		hasLeadingPeerProtocolTag(text) {
		return true
	}
	return false
}

func newAgyManager() *agyManager {
	m := &agyManager{
		teams:                newAgyTeamTracker(),
		dismissed:            newDismissedStateStore(maxDismissedStateKeys),
		retryExhaustedByWT:   make(map[uint32]bool),
		retrySyncAtByWT:      make(map[uint32]time.Time),
		retryRefreshInFlight: make(map[uint32]bool),
		retryEpochByWT:       make(map[uint32]uint64),
		bindingsByWT:         make(map[uint32]agyBinding),
		liveAgentByWT:        make(map[uint32]detectedAgentProc),
		liveAgentSeenPIDs:    make(map[uint32]bool),
		liveTitleByWT:        make(map[uint32]string),
		liveTitleAtByWT:      make(map[uint32]time.Time),
		customTitles:         make(map[string]string),
		cmdCache:             make(map[uint32]string),
		cmdArgsCache:         make(map[uint32]cachedProcArgs),
		lastFreshScanAt:      make(map[uint32]time.Time),
		lastInputAt:          make(map[uint32]time.Time),
		pendingLaunch:        make(map[uint32]chan struct{}),
		metaCache:            make(map[string]cachedMeta),
		transcriptCache:      make(map[string]cachedTranscript),
		subscribers:          make(map[chan struct{}]struct{}),
	}
	m.authPrompts = newAuthPromptManager(m.notify)
	m.peerState = newPeerCollabStore("")
	m.peerMailbox = newPeerMailbox()
	m.titleGen = newTitleSummarizer()
	m.roles = newAgyRoleStore("")
	m.aliases = newAgyAliasStore("")
	m.sessionMeta = newAgySessionMetaStore("")
	m.clientMsgDedup = newClientMsgDedupStore(clientMsgDedupMaxEntries, clientMsgDedupTTL)
	m.loadBindings()
	m.loadCustomTitles()
	return m
}

const (
	runningThinkingIdleCutoff = 5 * time.Minute
	runningToolIdleCutoff     = 10 * time.Minute
	hookRunningStaleCutoff    = 5 * time.Minute
)

func hasActiveRunningTool(items []AgyChatItem) bool {
	if len(items) == 0 {
		return false
	}
	last := items[len(items)-1]
	if last.Role != "tool" {
		return false
	}
	if len(last.Tools) > 0 {
		for _, t := range last.Tools {
			if t.Status == "running" && !isTimerToolName(t.Name) {
				return true
			}
		}
		return false
	}
	return last.Status == "running"
}

func applyTranscriptIdleCutoff(runState string, modTime time.Time, hasRunningTool bool) string {
	if runState != "running" || modTime.IsZero() {
		return runState
	}
	cutoff := runningThinkingIdleCutoff
	if hasRunningTool {
		cutoff = runningToolIdleCutoff
	}
	if time.Since(modTime) > cutoff {
		return "idle"
	}
	return "running"
}

func freshHookRunState(runState string, updatedAt time.Time) string {
	st, _ := freshHookRunStateWithReason(runState, "", updatedAt)
	return st
}

func isRunningTitle(title string) bool {
	t := strings.TrimSpace(title)
	if t == "" {
		return false
	}
	for _, prefix := range []string{
		"⟳", "⏳", "🔄",
		"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏",
		"◐", "◓", "◑", "◒",
		"✶", "✻", "✽", "✢", "⠁", "⠂", "⠐", "⠈", "⠠", "⠄",
	} {
		if strings.HasPrefix(t, prefix) {
			return true
		}
	}
	return false
}

func isIdleTitle(title string) bool {
	t := strings.TrimSpace(title)
	return strings.HasPrefix(t, "✦")
}

// resolveEffectiveRunState is the single source of truth shared across /api/agy/conversations,
// /api/agy/chat, /ws/agy/chat, and server auto-drain queue so list badges, chat typing footer,
// and offline queue dispatch never disagree on whether a session is running or idle.
func resolveEffectiveRunState(transcriptState, hookState, liveTitle string) string {
	st, _ := resolveEffectiveRunStateWithReason(transcriptState, "", hookState, "", liveTitle)
	return st
}

const retryStateSyncTTL = 2 * time.Second

// Test hook for single-tab broker SessionInfo probing used by on-demand auto-retry state sync.
var querySessionInfoForRetryFn = querySessionInfo

func (m *agyManager) syncAutoRetryStates(liveSessions []liveSession) {
	if m == nil {
		return
	}
	now := time.Now()
	next := make(map[uint32]bool, len(liveSessions))
	nextAt := make(map[uint32]time.Time, len(liveSessions))
	for _, ls := range liveSessions {
		ar := ls.Info.AutoRetry
		if ar == nil && !ls.Info.AutoRetryCapable {
			ar = getLegacyRetryState(ls.Info.PID)
		}
		if ar != nil && ar.Status == "exhausted" {
			next[ls.Info.PID] = true
		}
		nextAt[ls.Info.PID] = now
	}
	m.mu.Lock()
	if m.retryEpochByWT == nil {
		m.retryEpochByWT = make(map[uint32]uint64)
	}
	bumped := make(map[uint32]struct{}, len(liveSessions)+len(m.retrySyncAtByWT)+len(m.retryRefreshInFlight))
	for pid := range m.retryExhaustedByWT {
		bumped[pid] = struct{}{}
	}
	for pid := range m.retrySyncAtByWT {
		bumped[pid] = struct{}{}
	}
	for pid := range m.retryRefreshInFlight {
		bumped[pid] = struct{}{}
	}
	for _, ls := range liveSessions {
		bumped[ls.Info.PID] = struct{}{}
	}
	for pid := range bumped {
		m.retryEpochByWT[pid]++
	}
	m.retryExhaustedByWT = next
	m.retrySyncAtByWT = nextAt
	m.mu.Unlock()
}

func (m *agyManager) clearRetryStateLocked(wtPID uint32) {
	delete(m.retryExhaustedByWT, wtPID)
	delete(m.retrySyncAtByWT, wtPID)
	if m.retryEpochByWT == nil {
		m.retryEpochByWT = make(map[uint32]uint64)
	}
	m.retryEpochByWT[wtPID]++
}

func (m *agyManager) setRetryExhausted(wtPID uint32, exhausted bool) {
	if m == nil || wtPID == 0 {
		return
	}
	now := time.Now()
	m.mu.Lock()
	if m.retryExhaustedByWT == nil {
		m.retryExhaustedByWT = make(map[uint32]bool)
	}
	if m.retrySyncAtByWT == nil {
		m.retrySyncAtByWT = make(map[uint32]time.Time)
	}
	if m.retryEpochByWT == nil {
		m.retryEpochByWT = make(map[uint32]uint64)
	}
	if exhausted {
		m.retryExhaustedByWT[wtPID] = true
	} else {
		delete(m.retryExhaustedByWT, wtPID)
	}
	m.retrySyncAtByWT[wtPID] = now
	m.retryEpochByWT[wtPID]++
	m.mu.Unlock()
}

func loadSessionFileByPID(wtPID uint32) (SessionFile, bool) {
	if wtPID == 0 {
		return SessionFile{}, false
	}
	p := filepath.Join(sessionsDir(), fmt.Sprintf("%d.json", wtPID))
	raw, err := os.ReadFile(p)
	if err != nil {
		return SessionFile{}, false
	}
	var sf SessionFile
	if json.Unmarshal(raw, &sf) != nil || sf.PID == 0 {
		return SessionFile{}, false
	}
	return sf, true
}

func (m *agyManager) refreshAutoRetryForPID(wtPID uint32) {
	m.refreshAutoRetryForPIDWithProbe(wtPID, querySessionInfoForRetryFn, false, 0)
}

func (m *agyManager) refreshAutoRetryForPIDWithProbe(
	wtPID uint32,
	probeFn func(SessionFile) (SessionInfo, error),
	checkEpoch bool,
	expectedEpoch uint64,
) bool {
	if m == nil || wtPID == 0 {
		return false
	}
	now := time.Now()
	sf, ok := loadSessionFileByPID(wtPID)
	if !ok || strings.TrimSpace(sf.Addr) == "" {
		m.mu.Lock()
		if !checkEpoch || m.retryEpochByWT[wtPID] == expectedEpoch {
			if m.retrySyncAtByWT == nil {
				m.retrySyncAtByWT = make(map[uint32]time.Time)
			}
			m.retrySyncAtByWT[wtPID] = now
			if !checkEpoch {
				if m.retryEpochByWT == nil {
					m.retryEpochByWT = make(map[uint32]uint64)
				}
				m.retryEpochByWT[wtPID]++
			}
		}
		m.mu.Unlock()
		return false
	}
	info, err := probeFn(sf)
	if err != nil {
		m.mu.Lock()
		if !checkEpoch || m.retryEpochByWT[wtPID] == expectedEpoch {
			if m.retrySyncAtByWT == nil {
				m.retrySyncAtByWT = make(map[uint32]time.Time)
			}
			m.retrySyncAtByWT[wtPID] = now
			if !checkEpoch {
				if m.retryEpochByWT == nil {
					m.retryEpochByWT = make(map[uint32]uint64)
				}
				m.retryEpochByWT[wtPID]++
			}
		}
		m.mu.Unlock()
		return false
	}
	ar := info.AutoRetry
	if ar == nil && !info.AutoRetryCapable {
		ar = getLegacyRetryState(wtPID)
	}
	ex := ar != nil && ar.Status == "exhausted"

	m.mu.Lock()
	if checkEpoch && m.retryEpochByWT[wtPID] != expectedEpoch {
		m.mu.Unlock()
		return false
	}
	if m.retryExhaustedByWT == nil {
		m.retryExhaustedByWT = make(map[uint32]bool)
	}
	if m.retrySyncAtByWT == nil {
		m.retrySyncAtByWT = make(map[uint32]time.Time)
	}
	prevEx := m.retryExhaustedByWT[wtPID]
	if ex {
		m.retryExhaustedByWT[wtPID] = true
	} else {
		delete(m.retryExhaustedByWT, wtPID)
	}
	m.retrySyncAtByWT[wtPID] = time.Now()
	if !checkEpoch {
		if m.retryEpochByWT == nil {
			m.retryEpochByWT = make(map[uint32]uint64)
		}
		m.retryEpochByWT[wtPID]++
	}
	m.mu.Unlock()
	return prevEx != ex
}

func (m *agyManager) triggerAsyncRetryRefresh(wtPID uint32) {
	if m == nil || wtPID == 0 {
		return
	}
	m.mu.Lock()
	if m.retryRefreshInFlight == nil {
		m.retryRefreshInFlight = make(map[uint32]bool)
	}
	if m.retryRefreshInFlight[wtPID] {
		m.mu.Unlock()
		return
	}
	m.retryRefreshInFlight[wtPID] = true
	epoch := m.retryEpochByWT[wtPID]
	m.mu.Unlock()

	probeFn := querySessionInfoForRetryFn
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[agy] recovered panic in triggerAsyncRetryRefresh(pid=%d): %v", wtPID, r)
			}
			m.mu.Lock()
			delete(m.retryRefreshInFlight, wtPID)
			m.mu.Unlock()
		}()
		if m.refreshAutoRetryForPIDWithProbe(wtPID, probeFn, true, epoch) {
			m.notify()
		}
	}()
}

func (m *agyManager) isRetryExhausted(wtPID uint32) bool {
	return m.isRetryExhaustedMode(wtPID, false)
}

func (m *agyManager) isRetryExhaustedNonBlocking(wtPID uint32) bool {
	return m.isRetryExhaustedMode(wtPID, true)
}

func (m *agyManager) isRetryExhaustedMode(wtPID uint32, nonBlocking bool) bool {
	if m == nil || wtPID == 0 {
		return false
	}
	if lr := getLegacyRetryState(wtPID); lr != nil && lr.Status == "exhausted" {
		return true
	}
	m.mu.RLock()
	ex := m.retryExhaustedByWT[wtPID]
	lastSync := m.retrySyncAtByWT[wtPID]
	m.mu.RUnlock()

	if lastSync.IsZero() || time.Since(lastSync) > retryStateSyncTTL {
		if nonBlocking {
			m.triggerAsyncRetryRefresh(wtPID)
			return ex
		}
		m.refreshAutoRetryForPID(wtPID)
		m.mu.RLock()
		ex = m.retryExhaustedByWT[wtPID]
		m.mu.RUnlock()
	}
	return ex
}

func (m *agyManager) hookStateReasonForBinding(wtPID uint32, convID string) (string, string) {
	if m == nil {
		return "", ""
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if wtPID != 0 {
		if b, ok := m.bindingsByWT[wtPID]; ok && !b.Cleared {
			return freshHookRunStateWithReason(b.RunState, b.StateReason, b.UpdatedAt)
		}
	}
	if convID != "" {
		for _, b := range m.bindingsByWT {
			if !b.Cleared && b.ConversationID == convID {
				return freshHookRunStateWithReason(b.RunState, b.StateReason, b.UpdatedAt)
			}
		}
	}
	return "", ""
}

// resolveUnifiedSessionState computes the authoritative 5-state view for a session/tab.
func (m *agyManager) resolveUnifiedSessionState(
	convID string,
	wtPID uint32,
	transcriptState string,
	transcriptReason string,
	stateSeq int,
	hookState string,
	hookReason string,
	liveTitle string,
	runningTasks int,
	runningSubagents int,
	waitingTimers int,
) sessionStateView {
	return m.resolveUnifiedSessionStateWithSize(
		convID, wtPID, transcriptState, transcriptReason, stateSeq, 0,
		hookState, hookReason, liveTitle, runningTasks, runningSubagents, waitingTimers,
	)
}

func (m *agyManager) resolveUnifiedSessionStateWithSize(
	convID string,
	wtPID uint32,
	transcriptState string,
	transcriptReason string,
	stateSeq int,
	curFileSize int64,
	hookState string,
	hookReason string,
	liveTitle string,
	runningTasks int,
	runningSubagents int,
	waitingTimers int,
) sessionStateView {
	return m.resolveUnifiedSessionStateInternal(
		convID, wtPID, transcriptState, transcriptReason, stateSeq, 0, curFileSize,
		hookState, hookReason, liveTitle, runningTasks, runningSubagents, waitingTimers, false,
	)
}

func (m *agyManager) resolveUnifiedSessionStateWithReviewTarget(
	convID string,
	wtPID uint32,
	transcriptState string,
	transcriptReason string,
	stateSeq int,
	reviewTargetSeq int,
	curFileSize int64,
	hookState string,
	hookReason string,
	liveTitle string,
	runningTasks int,
	runningSubagents int,
	waitingTimers int,
) sessionStateView {
	return m.resolveUnifiedSessionStateInternal(
		convID, wtPID, transcriptState, transcriptReason, stateSeq, reviewTargetSeq, curFileSize,
		hookState, hookReason, liveTitle, runningTasks, runningSubagents, waitingTimers, false,
	)
}

func (m *agyManager) resolveUnifiedSessionStateNonBlocking(
	convID string,
	wtPID uint32,
	transcriptState string,
	transcriptReason string,
	stateSeq int,
	hookState string,
	hookReason string,
	liveTitle string,
	runningTasks int,
	runningSubagents int,
	waitingTimers int,
) sessionStateView {
	return m.resolveUnifiedSessionStateInternal(
		convID, wtPID, transcriptState, transcriptReason, stateSeq, 0, 0,
		hookState, hookReason, liveTitle, runningTasks, runningSubagents, waitingTimers, true,
	)
}

func (m *agyManager) resolveUnifiedSessionStateWithSizeNonBlocking(
	convID string,
	wtPID uint32,
	transcriptState string,
	transcriptReason string,
	stateSeq int,
	curFileSize int64,
	hookState string,
	hookReason string,
	liveTitle string,
	runningTasks int,
	runningSubagents int,
	waitingTimers int,
) sessionStateView {
	return m.resolveUnifiedSessionStateInternal(
		convID, wtPID, transcriptState, transcriptReason, stateSeq, 0, curFileSize,
		hookState, hookReason, liveTitle, runningTasks, runningSubagents, waitingTimers, true,
	)
}

func (m *agyManager) resolveUnifiedSessionStateWithReviewTargetNonBlocking(
	convID string,
	wtPID uint32,
	transcriptState string,
	transcriptReason string,
	stateSeq int,
	reviewTargetSeq int,
	curFileSize int64,
	hookState string,
	hookReason string,
	liveTitle string,
	runningTasks int,
	runningSubagents int,
	waitingTimers int,
) sessionStateView {
	return m.resolveUnifiedSessionStateInternal(
		convID, wtPID, transcriptState, transcriptReason, stateSeq, reviewTargetSeq, curFileSize,
		hookState, hookReason, liveTitle, runningTasks, runningSubagents, waitingTimers, true,
	)
}

func (m *agyManager) hookUpdatedAtForBinding(wtPID uint32, convID string) time.Time {
	if m == nil {
		return time.Time{}
	}
	pick := func(b agyBinding) time.Time {
		if b.RunState == "" {
			return time.Time{}
		}
		if !b.RunStateUpdatedAt.IsZero() {
			return b.RunStateUpdatedAt
		}
		return b.UpdatedAt
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if wtPID != 0 {
		if b, ok := m.bindingsByWT[wtPID]; ok && !b.Cleared {
			return pick(b)
		}
	}
	if convID != "" {
		for _, b := range m.bindingsByWT {
			if !b.Cleared && b.ConversationID == convID {
				return pick(b)
			}
		}
	}
	return time.Time{}
}

func (m *agyManager) cachedTranscriptModTime(convID string) time.Time {
	if m == nil || !isValidConvID(convID) {
		return time.Time{}
	}
	var bestNano int64
	m.mu.RLock()
	if c, ok := m.transcriptCache[convID]; ok && c.modNano > bestNano {
		bestNano = c.modNano
	}
	if mc, ok := m.metaCache[convID]; ok && mc.modNano > bestNano {
		bestNano = mc.modNano
	}
	m.mu.RUnlock()
	if bestNano <= 0 {
		return time.Time{}
	}
	return time.Unix(0, bestNano)
}

func (m *agyManager) resolveUnifiedSessionStateInternal(
	convID string,
	wtPID uint32,
	transcriptState string,
	transcriptReason string,
	stateSeq int,
	reviewTargetSeq int,
	curFileSize int64,
	hookState string,
	hookReason string,
	liveTitle string,
	runningTasks int,
	runningSubagents int,
	waitingTimers int,
	nonBlockingRetry bool,
) sessionStateView {
	var authP *PendingAuthPrompt
	if m != nil && m.authPrompts != nil && wtPID != 0 {
		authP = m.authPrompts.GetForWT(wtPID)
	}
	retryEx := m.isRetryExhaustedMode(wtPID, nonBlockingRetry)
	dismissed := false
	if m != nil && m.dismissed != nil {
		dismissed = m.dismissed.IsDismissedWithSize(convID, wtPID, stateSeq, curFileSize)
	}
	var hookUpdatedAt time.Time
	var transcriptModTime time.Time
	if m != nil {
		if hookState != "" {
			hookUpdatedAt = m.hookUpdatedAtForBinding(wtPID, convID)
		}
		if transcriptState != "" && transcriptState != stateIdle {
			transcriptModTime = m.cachedTranscriptModTime(convID)
		}
	}
	return resolveSessionState(sessionStateInputs{
		ConvID:            convID,
		WTPID:             wtPID,
		TranscriptState:   transcriptState,
		TranscriptReason:  transcriptReason,
		TranscriptModTime: transcriptModTime,
		StateSeq:          stateSeq,
		ReviewTargetSeq:   reviewTargetSeq,
		HookState:         hookState,
		HookReason:        hookReason,
		HookUpdatedAt:     hookUpdatedAt,
		LiveTitle:         liveTitle,
		RunningTasks:      runningTasks,
		RunningSubagents:  runningSubagents,
		WaitingTimers:     waitingTimers,
		AuthPrompt:        authP,
		RetryExhausted:    retryEx,
		Dismissed:         dismissed,
	})
}

func (m *agyManager) dismissSessionState(convID string, wtPID uint32, seq int) {
	m.dismissSessionStateWithSize(convID, wtPID, seq, 0)
}

func (m *agyManager) dismissSessionStateWithSize(convID string, wtPID uint32, seq int, fileSize int64) {
	if m == nil {
		return
	}
	if m.dismissed != nil {
		m.dismissed.DismissWithSize(convID, wtPID, seq, fileSize)
	}
	// Also clear any cached hook needs_review on the bound tab so dismiss takes effect immediately.
	m.mu.Lock()
	changed := false
	now := time.Now()
	if wtPID != 0 {
		if b, ok := m.bindingsByWT[wtPID]; ok && b.RunState == stateNeedsReview {
			b.RunState = stateIdle
			b.StateReason = ""
			b.RunStateUpdatedAt = now
			b.UpdatedAt = now
			m.bindingsByWT[wtPID] = b
			changed = true
		}
	}
	if convID != "" {
		for pid, b := range m.bindingsByWT {
			if b.ConversationID == convID && b.RunState == stateNeedsReview {
				b.RunState = stateIdle
				b.StateReason = ""
				b.RunStateUpdatedAt = now
				b.UpdatedAt = now
				m.bindingsByWT[pid] = b
				changed = true
			}
		}
	}
	m.mu.Unlock()
	if changed {
		m.persistBindings()
	}
	m.notify()
}

func (m *agyManager) liveTitle(wtPID uint32, getCachedTitle func(uint32) string) string {
	if wtPID == 0 {
		return ""
	}
	if getCachedTitle != nil {
		if ct := strings.TrimSpace(getCachedTitle(wtPID)); ct != "" && !isGenericShellTitle(ct) {
			return ct
		}
	}
	m.mu.RLock()
	t := strings.TrimSpace(m.liveTitleByWT[wtPID])
	at := m.liveTitleAtByWT[wtPID]
	m.mu.RUnlock()
	if t != "" && !at.IsZero() && time.Since(at) <= 20*time.Second {
		return t
	}
	return ""
}

func agyDesktopAppDataDir() string {
	if envDir := strings.TrimSpace(os.Getenv("ANTIGRAVITY_DESKTOP_APP_DATA_DIR")); envDir != "" {
		return filepath.FromSlash(envDir)
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "antigravity")
}

func agyBrainDir() string {
	return filepath.Join(agyAppDataDir(), "brain")
}

func agyDesktopBrainDir() string {
	if envDir := strings.TrimSpace(os.Getenv("IFLYTERM_AGY_DESKTOP_BRAIN_DIR")); envDir != "" {
		return filepath.FromSlash(envDir)
	}
	return filepath.Join(agyDesktopAppDataDir(), "brain")
}

func agyBrainDirForProvider(provider string) string {
	if provider == providerAgyDesktop {
		return agyDesktopBrainDir()
	}
	return agyBrainDir()
}

func agyTranscriptPath(convID string) string {
	return agyTranscriptPathForConvID(convID)
}

func agyFullTranscriptPath(convID string) string {
	return agyFullTranscriptPathForConvID(convID)
}

func agyTranscriptPathForProvider(provider, rawID string) string {
	return filepath.Join(agyBrainDirForProvider(provider), rawID, ".system_generated", "logs", "transcript.jsonl")
}

func agyFullTranscriptPathForProvider(provider, rawID string) string {
	return filepath.Join(agyBrainDirForProvider(provider), rawID, ".system_generated", "logs", "transcript_full.jsonl")
}

func agyTranscriptPathForConvID(convID string) string {
	prov, rawID := splitConvID(convID)
	return agyTranscriptPathForProvider(prov, rawID)
}

func agyFullTranscriptPathForConvID(convID string) string {
	prov, rawID := splitConvID(convID)
	return agyFullTranscriptPathForProvider(prov, rawID)
}

const (
	maxDesktopSyncAuxFileBytes  = 32 * 1024 * 1024
	maxDesktopSyncAuxTotalBytes = 128 * 1024 * 1024
	maxDesktopSyncAuxFiles      = 256
)

func copyFileIfMissing(src, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	dstDir := filepath.Dir(dst)
	if err := os.MkdirAll(dstDir, 0755); err != nil {
		return err
	}
	out, err := os.CreateTemp(dstDir, ".iflyterm-sync-*.tmp")
	if err != nil {
		return err
	}
	tmp := out.Name()
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		if _, statErr := os.Stat(dst); statErr == nil {
			return nil
		}
		return err
	}
	return nil
}

func copyDirIfMissing(srcDir, dstDir string, bestEffort bool, maxFileBytes, maxTotalBytes int64, maxFiles int, skipRelDir string) error {
	var copiedBytes int64
	var copiedFiles int
	cleanSkip := ""
	if skipRelDir != "" {
		cleanSkip = filepath.Clean(skipRelDir)
	}
	return filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			if bestEffort {
				return nil
			}
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			if bestEffort {
				return nil
			}
			return err
		}
		if cleanSkip != "" && filepath.Clean(rel) == cleanSkip {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dstDir, rel)
		if info.IsDir() {
			if mkErr := os.MkdirAll(target, 0755); mkErr != nil && !bestEffort {
				return mkErr
			}
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if _, statErr := os.Stat(target); statErr == nil {
			return nil
		}
		size := info.Size()
		if maxFileBytes > 0 && size > maxFileBytes {
			return nil
		}
		if maxFiles > 0 && copiedFiles >= maxFiles {
			return filepath.SkipAll
		}
		if maxTotalBytes > 0 && copiedBytes+size > maxTotalBytes {
			return nil
		}
		if cpErr := copyFileIfMissing(path, target); cpErr != nil {
			if !bestEffort {
				return cpErr
			}
			return nil
		}
		copiedFiles++
		copiedBytes += size
		return nil
	})
}

// syncAgyDesktopSessionToCLI safely copies an Antigravity Desktop conversation's
// SQLite trajectory DB (including WAL/SHM companions when present) and brain artifacts
// into the Antigravity CLI data directory if missing, without modifying Desktop source
// files or overwriting existing CLI state.
func syncAgyDesktopSessionToCLI(rawID string) error {
	if !validConvIDRe.MatchString(rawID) {
		return fmt.Errorf("invalid desktop conversation id")
	}
	cliAppDir := agyAppDataDir()
	desktopAppDir := agyDesktopAppDataDir()
	srcDB := filepath.Join(desktopAppDir, "conversations", rawID+".db")
	dstDB := filepath.Join(cliAppDir, "conversations", rawID+".db")

	_, dstDBErr := os.Stat(dstDB)
	_, srcDBErr := os.Stat(srcDB)
	if dstDBErr != nil {
		if srcDBErr != nil {
			return fmt.Errorf("未找到 Antigravity Desktop 会话数据库 (%s.db)", rawID)
		}
		if err := copyFileIfMissing(srcDB, dstDB); err != nil {
			return err
		}
		for _, suffix := range []string{"-wal", "-shm"} {
			if _, err := os.Stat(srcDB + suffix); err == nil {
				_ = copyFileIfMissing(srcDB+suffix, dstDB+suffix)
			}
		}
	}

	srcBrain := filepath.Join(agyDesktopBrainDir(), rawID)
	dstBrain := filepath.Join(agyBrainDir(), rawID)
	if fi, err := os.Stat(srcBrain); err == nil && fi.IsDir() {
		logsRel := filepath.Join(".system_generated", "logs")
		srcLogs := filepath.Join(srcBrain, logsRel)
		dstLogs := filepath.Join(dstBrain, logsRel)
		if lfi, lerr := os.Stat(srcLogs); lerr == nil && lfi.IsDir() {
			if err := copyDirIfMissing(srcLogs, dstLogs, false, 0, 0, 0, ""); err != nil {
				return err
			}
		}
		// Copy auxiliary brain artifacts best-effort with total byte/file budgets so
		// locked or oversized temp assets never stall /api/agy/resume.
		_ = copyDirIfMissing(
			srcBrain,
			dstBrain,
			true,
			maxDesktopSyncAuxFileBytes,
			maxDesktopSyncAuxTotalBytes,
			maxDesktopSyncAuxFiles,
			logsRel,
		)
	}
	return nil
}

var validConvIDRe = regexp.MustCompile(`^[a-fA-F0-9-]{8,64}$`)

func isValidConvID(id string) bool {
	return isValidMultiConvID(id)
}

func (m *agyManager) bindingsFile() string {
	return filepath.Join(stateRootDir(), "agy-bindings.json")
}

func (m *agyManager) titlesFile() string {
	return filepath.Join(stateRootDir(), "agy-titles.json")
}

func (m *agyManager) loadCustomTitles() {
	raw, err := os.ReadFile(m.titlesFile())
	if err != nil {
		return
	}
	var mp map[string]string
	if json.Unmarshal(raw, &mp) != nil {
		return
	}
	m.mu.Lock()
	for cid, title := range mp {
		clean := truncateRunes(sanitizeSingleLine(title), 64)
		if isValidConvID(cid) && clean != "" {
			m.customTitles[cid] = clean
		}
	}
	m.mu.Unlock()
}

func (m *agyManager) persistCustomTitles() {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	m.mu.RLock()
	cp := make(map[string]string, len(m.customTitles))
	for k, v := range m.customTitles {
		if isValidConvID(k) && v != "" {
			cp[k] = v
		}
	}
	m.mu.RUnlock()

	data, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(m.titlesFile(), append(data, '\n'))
}

func (m *agyManager) getCustomTitle(convID string) string {
	if convID == "" {
		return ""
	}
	m.mu.RLock()
	t := m.customTitles[convID]
	m.mu.RUnlock()
	return t
}

func (m *agyManager) setCustomTitle(convID, title string) string {
	if !isValidConvID(convID) {
		return ""
	}
	clean := truncateRunes(sanitizeSingleLine(title), 64)
	m.mu.Lock()
	if clean == "" {
		delete(m.customTitles, convID)
	} else {
		if len(m.customTitles) > 512 && m.customTitles[convID] == "" {
			// Cap map size reasonably to avoid unbounded growth.
			for k := range m.customTitles {
				delete(m.customTitles, k)
				break
			}
		}
		m.customTitles[convID] = clean
	}
	m.mu.Unlock()
	m.persistCustomTitles()
	m.notify()
	return clean
}

// summarizeLatestTopicTitle extracts a fallback title from the most recent meaningful user prompt
// in the conversation transcript (skipping attachment markers, slash commands, and trivial
// acknowledgments/follow-ups when a more descriptive prompt exists).
func summarizeLatestTopicTitle(items []AgyChatItem) string {
	stripAttachmentLines := func(raw string) string {
		if stripped, ok := stripLeadingVoiceDirective(raw); ok {
			raw = stripped
		}
		raw = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "🎙️"))
		var lines []string
		for _, ln := range strings.Split(raw, "\n") {
			t := strings.TrimSpace(ln)
			if t == "" || strings.HasPrefix(t, "[附图路径:") || strings.HasPrefix(t, "[附件:") {
				continue
			}
			lines = append(lines, t)
		}
		return sanitizeSingleLine(strings.Join(lines, " "))
	}
	isTrivialFollowUp := func(s string) bool {
		norm := strings.ToLower(strings.Trim(strings.TrimSpace(s), "。.!！?？,，~～ "))
		if len([]rune(norm)) < 4 {
			return true
		}
		switch norm {
		case "再试一下", "改好了吗", "怎么样了", "不行还是卡", "还是不行", "帮我提交",
			"continue", "okay", "thanks", "thank you", "go ahead", "try again":
			return true
		}
		return false
	}
	fallback := ""
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Role != "user" || strings.TrimSpace(it.Content) == "" {
			continue
		}
		clean := stripAttachmentLines(it.Content)
		if clean == "" || strings.HasPrefix(clean, "/") {
			continue
		}
		if fallback == "" {
			fallback = clean
		}
		if !isTrivialFollowUp(clean) {
			return truncateRunes(clean, 44)
		}
	}
	if fallback != "" {
		return truncateRunes(fallback, 44)
	}
	return ""
}

type persistedAgyBinding struct {
	WTPID            uint32     `json:"wt_pid"`
	AgyPID           uint32     `json:"agy_pid,omitempty"`
	AgentPID         uint32     `json:"agent_pid,omitempty"`
	AgentStartedAt   *time.Time `json:"agent_started_at,omitempty"`
	SessionStartedAt *time.Time `json:"session_started_at,omitempty"`
	Provider         string     `json:"provider,omitempty"`
	ConversationID   string     `json:"conversation_id,omitempty"`
	Source           string     `json:"source"`
	RunState         string     `json:"run_state,omitempty"`
	StateReason      string     `json:"state_reason,omitempty"`
	UpdatedAt        time.Time  `json:"updated_at"`
	Cleared          bool       `json:"cleared,omitempty"`
	PrevConvID       string     `json:"prev_conv_id,omitempty"`
	ClearedAt        *time.Time `json:"cleared_at,omitempty"`
}

func (m *agyManager) loadBindings() {
	raw, err := os.ReadFile(m.bindingsFile())
	if err != nil {
		return
	}
	var list []persistedAgyBinding
	if json.Unmarshal(raw, &list) != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, pb := range list {
		if pb.WTPID == 0 {
			continue
		}
		b := agyBinding{
			WTPID:          pb.WTPID,
			AgyPID:         pb.AgyPID,
			AgentPID:       pb.AgentPID,
			Provider:       pb.Provider,
			ConversationID: pb.ConversationID,
			Source:         pb.Source,
			RunState:       pb.RunState,
			StateReason:    pb.StateReason,
			UpdatedAt:      pb.UpdatedAt,
			Cleared:        pb.Cleared,
			PrevConvID:     pb.PrevConvID,
		}
		if pb.AgentStartedAt != nil {
			b.AgentStartedAt = *pb.AgentStartedAt
		}
		if pb.SessionStartedAt != nil {
			b.SessionStartedAt = *pb.SessionStartedAt
		}
		if pb.ClearedAt != nil {
			b.ClearedAt = *pb.ClearedAt
		}
		if b.Cleared {
			if !b.ClearedAt.IsZero() && time.Since(b.ClearedAt) <= 7*24*time.Hour {
				b.ConversationID = ""
				if b.PrevConvID != "" && !isValidConvID(b.PrevConvID) {
					b.PrevConvID = ""
				}
				if b.Source == "" {
					b.Source = "clear"
				}
				m.bindingsByWT[b.WTPID] = b
			}
			continue
		}
		if isValidConvID(b.ConversationID) {
			m.bindingsByWT[b.WTPID] = b
		}
	}
}

// persistBindings serializes active bindings and cleared tombstones atomically outside m.mu.
// Lock hierarchy is strictly persistMu -> mu.RLock to prevent out-of-order writes and lock-held disk I/O.
func (m *agyManager) persistBindings() {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	m.mu.RLock()
	list := make([]persistedAgyBinding, 0, len(m.bindingsByWT))
	for _, b := range m.bindingsByWT {
		if b.WTPID == 0 {
			continue
		}
		if b.Cleared {
			if b.ClearedAt.IsZero() {
				continue
			}
		} else if !isValidConvID(b.ConversationID) {
			continue
		}
		pb := persistedAgyBinding{
			WTPID:          b.WTPID,
			AgyPID:         b.AgyPID,
			AgentPID:       b.AgentPID,
			Provider:       b.Provider,
			ConversationID: b.ConversationID,
			Source:         b.Source,
			RunState:       b.RunState,
			StateReason:    b.StateReason,
			UpdatedAt:      b.UpdatedAt,
		}
		if !b.AgentStartedAt.IsZero() {
			ts := b.AgentStartedAt
			pb.AgentStartedAt = &ts
		}
		if !b.SessionStartedAt.IsZero() {
			ts := b.SessionStartedAt
			pb.SessionStartedAt = &ts
		}
		if b.Cleared {
			pb.ConversationID = ""
			pb.Cleared = true
			pb.PrevConvID = b.PrevConvID
			ts := b.ClearedAt
			pb.ClearedAt = &ts
		}
		list = append(list, pb)
	}
	m.mu.RUnlock()

	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(m.bindingsFile(), append(data, '\n'))
}

func (m *agyManager) notify() {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for ch := range m.subscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (m *agyManager) subscribe() (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	m.mu.Lock()
	m.subscribers[ch] = struct{}{}
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		delete(m.subscribers, ch)
		m.mu.Unlock()
	}
}

func (m *agyManager) subscribeEvents() (chan []byte, func()) {
	ch := make(chan []byte, 16)
	m.mu.Lock()
	if m.eventSubs == nil {
		m.eventSubs = make(map[chan []byte]struct{})
	}
	m.eventSubs[ch] = struct{}{}
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		delete(m.eventSubs, ch)
		m.mu.Unlock()
	}
}

// broadcastEvent pushes a structured JSON frame (e.g. roundtable_updated) to all active /ws/agy/chat
// connections without creating any extra WebSocket endpoints.
func (m *agyManager) broadcastEvent(ev map[string]any) {
	if m == nil || len(ev) == 0 {
		return
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	m.mu.RLock()
	for ch := range m.eventSubs {
		select {
		case ch <- raw:
		default:
		}
	}
	m.mu.RUnlock()
}

func sameSessionStart(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return true
	}
	d := a.Sub(b)
	if d < 0 {
		d = -d
	}
	return d <= 2*time.Second
}

func firstLaunchToken(launchCmd string) string {
	s := strings.TrimSpace(launchCmd)
	if s == "" {
		return ""
	}
	if s[0] == '"' || s[0] == '\'' {
		quote := s[0]
		if end := strings.IndexByte(s[1:], quote); end >= 0 {
			return s[1 : 1+end]
		}
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	return strings.Trim(fields[0], "\"'")
}

func inferLaunchProvider(launchCmd string) string {
	bin := firstLaunchToken(launchCmd)
	if bin == "" {
		return ""
	}
	bin = strings.ToLower(baseNameAnyOS(bin))
	for _, ext := range []string{".exe", ".cmd", ".bat", ".ps1", ".mjs", ".js"} {
		bin = strings.TrimSuffix(bin, ext)
	}
	switch {
	case bin == "agy" || bin == "agx" || bin == "agxy" || strings.HasPrefix(bin, "antigravity"):
		return providerAgy
	case bin == "claude" || bin == "claude-code":
		return providerClaude
	case bin == "codex":
		return providerCodex
	case bin == "pi":
		return providerPi
	default:
		return ""
	}
}

func lookupLiveSessionStart(wtPID uint32) time.Time {
	if wtPID == 0 {
		return time.Time{}
	}
	for _, sf := range loadLiveSessionFiles() {
		if sf.PID == wtPID {
			return sf.StartedAt
		}
	}
	return time.Time{}
}

func sameCleanDir(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func lookupSessionCwd(convID string) string {
	sessionPathMu.RLock()
	cwd := sessionCwdIndex[convID]
	sessionPathMu.RUnlock()
	return cwd
}

// reclaimConflictingBindingsLocked detaches convID from any other WT tab. If another tab only
// held convID via heuristic "auto" matching, revert it cleanly to Cleared state so it neither
// leaks convID nor drops into Pass 3 to hijack another unrelated conversation.
func (m *agyManager) reclaimConflictingBindingsLocked(wtPID uint32, convID string, now time.Time) {
	for pid, existing := range m.bindingsByWT {
		if pid != wtPID && existing.ConversationID == convID {
			if existing.Source == "auto" {
				m.bindingsByWT[pid] = agyBinding{
					WTPID:            pid,
					AgyPID:           existing.AgyPID,
					AgentPID:         existing.AgentPID,
					AgentStartedAt:   existing.AgentStartedAt,
					SessionStartedAt: existing.SessionStartedAt,
					Provider:         existing.Provider,
					ConversationID:   "",
					Source:           "clear",
					RunState:         "idle",
					UpdatedAt:        now,
					Cleared:          true,
					PrevConvID:       convID,
					ClearedAt:        now,
				}
				delete(m.lastFreshScanAt, pid)
			} else {
				delete(m.bindingsByWT, pid)
				delete(m.lastFreshScanAt, pid)
			}
		}
	}
}

func (m *agyManager) setBinding(b agyBinding) {
	if b.WTPID == 0 || !isValidConvID(b.ConversationID) {
		return
	}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = time.Now()
	}
	if b.SessionStartedAt.IsZero() {
		b.SessionStartedAt = lookupLiveSessionStart(b.WTPID)
	}
	if b.AgentPID != 0 && b.AgentStartedAt.IsZero() {
		b.AgentStartedAt = queryProcessStartTime(b.AgentPID)
	}
	if b.Provider == "" {
		b.Provider, _ = splitConvID(b.ConversationID)
	}
	m.mu.Lock()
	// Ensure one conversation isn't stale-bound to another dead/older WT tab if newly bound via hook/manual.
	m.reclaimConflictingBindingsLocked(b.WTPID, b.ConversationID, b.UpdatedAt)
	if prev, ok := m.bindingsByWT[b.WTPID]; ok && sameSessionStart(prev.SessionStartedAt, b.SessionStartedAt) {
		if b.SessionStartedAt.IsZero() {
			b.SessionStartedAt = prev.SessionStartedAt
		}
		if b.AgyPID == 0 {
			b.AgyPID = prev.AgyPID
		}
		if b.AgentPID == 0 && prev.ConversationID == b.ConversationID {
			b.AgentPID = prev.AgentPID
			if b.AgentStartedAt.IsZero() {
				b.AgentStartedAt = prev.AgentStartedAt
			}
		} else if b.AgentPID != 0 && b.AgentPID == prev.AgentPID && b.AgentStartedAt.IsZero() {
			b.AgentStartedAt = prev.AgentStartedAt
		}
		if b.RunState == "" && prev.ConversationID == b.ConversationID {
			b.RunState = prev.RunState
			b.StateReason = prev.StateReason
			if !prev.RunStateUpdatedAt.IsZero() {
				b.RunStateUpdatedAt = prev.RunStateUpdatedAt
			} else if prev.RunState != "" {
				b.RunStateUpdatedAt = prev.UpdatedAt
			}
		}
	}
	if b.RunState != "" && b.RunStateUpdatedAt.IsZero() {
		b.RunStateUpdatedAt = b.UpdatedAt
	}
	b.Cleared = false
	b.PrevConvID = ""
	b.ClearedAt = time.Time{}
	m.bindingsByWT[b.WTPID] = b
	delete(m.lastFreshScanAt, b.WTPID)
	m.mu.Unlock()
	if m.roles != nil {
		m.roles.MigratePIDToConv(b.ConversationID, b.WTPID)
	}
	if m.aliases != nil {
		m.aliases.MigratePIDToConv(b.ConversationID, b.WTPID)
	}
	if m.sessionMeta != nil {
		m.sessionMeta.MigratePIDToConv(b.ConversationID, b.WTPID, b.Provider)
	}
	m.persistBindings()
	m.notify()
}

// bindIfStillCleared atomically binds a freshly discovered conversation only if the tab
// is still in the exact same cleared state and no other tab has claimed the conversation.
func (m *agyManager) bindIfStillCleared(wtPID uint32, expectedClearedAt time.Time, b agyBinding) bool {
	if wtPID == 0 || !isValidConvID(b.ConversationID) {
		return false
	}
	if b.AgentPID != 0 && b.AgentStartedAt.IsZero() {
		b.AgentStartedAt = queryProcessStartTime(b.AgentPID)
	}
	m.mu.Lock()
	cur, ok := m.bindingsByWT[wtPID]
	if !ok || !cur.Cleared || !cur.ClearedAt.Equal(expectedClearedAt) {
		m.mu.Unlock()
		return false
	}
	for pid, existing := range m.bindingsByWT {
		if pid != wtPID && !existing.Cleared && existing.ConversationID == b.ConversationID {
			m.mu.Unlock()
			return false
		}
	}
	b.WTPID = wtPID
	b.Cleared = false
	b.PrevConvID = ""
	b.ClearedAt = time.Time{}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = time.Now()
	}
	if b.SessionStartedAt.IsZero() {
		b.SessionStartedAt = cur.SessionStartedAt
	}
	if b.Provider == "" {
		b.Provider = cur.Provider
		if b.Provider == "" {
			b.Provider, _ = splitConvID(b.ConversationID)
		}
	}
	if b.AgyPID == 0 {
		b.AgyPID = cur.AgyPID
	}
	if b.AgentPID == 0 {
		b.AgentPID = cur.AgentPID
		if b.AgentStartedAt.IsZero() {
			b.AgentStartedAt = cur.AgentStartedAt
		}
	} else if b.AgentPID == cur.AgentPID && b.AgentStartedAt.IsZero() {
		b.AgentStartedAt = cur.AgentStartedAt
	}
	m.bindingsByWT[wtPID] = b
	delete(m.lastFreshScanAt, wtPID)
	m.mu.Unlock()
	if m.roles != nil {
		m.roles.MigratePIDToConv(b.ConversationID, wtPID)
	}
	if m.aliases != nil {
		m.aliases.MigratePIDToConv(b.ConversationID, wtPID)
	}
	if m.sessionMeta != nil {
		m.sessionMeta.MigratePIDToConv(b.ConversationID, wtPID, b.Provider)
	}
	m.persistBindings()
	m.notify()
	return true
}

// bindIfUnbound atomically persists a time-bounded auto-matched conversation only if the tab
// currently has no active or cleared binding and no other tab owns the conversation.
func (m *agyManager) bindIfUnbound(wtPID uint32, b agyBinding) bool {
	if wtPID == 0 || !isValidConvID(b.ConversationID) {
		return false
	}
	if b.AgentPID != 0 && b.AgentStartedAt.IsZero() {
		b.AgentStartedAt = queryProcessStartTime(b.AgentPID)
	}
	m.mu.Lock()
	if cur, ok := m.bindingsByWT[wtPID]; ok {
		if cur.Cleared || isValidConvID(cur.ConversationID) {
			m.mu.Unlock()
			return false
		}
	}
	for pid, existing := range m.bindingsByWT {
		if pid != wtPID && !existing.Cleared && existing.ConversationID == b.ConversationID {
			m.mu.Unlock()
			return false
		}
	}
	b.WTPID = wtPID
	b.Cleared = false
	b.PrevConvID = ""
	b.ClearedAt = time.Time{}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = time.Now()
	}
	if b.Provider == "" {
		b.Provider, _ = splitConvID(b.ConversationID)
	}
	m.bindingsByWT[wtPID] = b
	delete(m.lastFreshScanAt, wtPID)
	m.mu.Unlock()
	if m.roles != nil {
		m.roles.MigratePIDToConv(b.ConversationID, wtPID)
	}
	if m.aliases != nil {
		m.aliases.MigratePIDToConv(b.ConversationID, wtPID)
	}
	if m.sessionMeta != nil {
		m.sessionMeta.MigratePIDToConv(b.ConversationID, wtPID, b.Provider)
	}
	m.persistBindings()
	m.notify()
	return true
}

// bindCmdlineIfAllowed atomically records a startup cmdline binding without clobbering
// a concurrent /clear or live hook/manual/auto conversation switch on the same agent process.
func (m *agyManager) bindCmdlineIfAllowed(
	wtPID uint32,
	expectedSaved bool,
	expectedUpdatedAt time.Time,
	expectedClearedAt time.Time,
	b agyBinding,
) bool {
	if wtPID == 0 || !isValidConvID(b.ConversationID) {
		return false
	}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = time.Now()
	}
	if b.AgentPID != 0 && b.AgentStartedAt.IsZero() {
		b.AgentStartedAt = queryProcessStartTime(b.AgentPID)
	}
	if b.Provider == "" {
		b.Provider, _ = splitConvID(b.ConversationID)
	}
	m.mu.Lock()
	if cur, ok := m.bindingsByWT[wtPID]; ok && sameSessionStart(cur.SessionStartedAt, b.SessionStartedAt) {
		if b.AgentPID != 0 && cur.AgentPID == b.AgentPID {
			if cur.Cleared {
				m.mu.Unlock()
				return false
			}
			if cur.ConversationID != b.ConversationID &&
				(cur.Source == "hook" || cur.Source == "manual" ||
					(cur.Source == "auto" && b.Source != "session-file")) {
				m.mu.Unlock()
				return false
			}
		}
		if expectedSaved {
			if cur.Cleared && !cur.ClearedAt.Equal(expectedClearedAt) {
				m.mu.Unlock()
				return false
			}
			if !cur.Cleared && !cur.UpdatedAt.Equal(expectedUpdatedAt) {
				m.mu.Unlock()
				return false
			}
		} else if cur.Cleared || isValidConvID(cur.ConversationID) {
			// A concurrent hook/manual/clear arrived after our snapshot; let it win.
			m.mu.Unlock()
			return false
		}
		if b.SessionStartedAt.IsZero() {
			b.SessionStartedAt = cur.SessionStartedAt
		}
		if b.AgyPID == 0 {
			b.AgyPID = cur.AgyPID
		}
		if b.AgentPID == cur.AgentPID && b.AgentStartedAt.IsZero() {
			b.AgentStartedAt = cur.AgentStartedAt
		}
		if cur.ConversationID == b.ConversationID {
			if b.RunState == "" {
				b.RunState = cur.RunState
				b.StateReason = cur.StateReason
				if !cur.RunStateUpdatedAt.IsZero() {
					b.RunStateUpdatedAt = cur.RunStateUpdatedAt
				} else if cur.RunState != "" {
					b.RunStateUpdatedAt = cur.UpdatedAt
				}
			}
			if cur.Source != "" && b.Source == "cmdline" {
				b.Source = cur.Source
			}
		}
	}
	if b.RunState != "" && b.RunStateUpdatedAt.IsZero() {
		b.RunStateUpdatedAt = b.UpdatedAt
	}
	m.reclaimConflictingBindingsLocked(wtPID, b.ConversationID, b.UpdatedAt)
	b.WTPID = wtPID
	b.Cleared = false
	b.PrevConvID = ""
	b.ClearedAt = time.Time{}
	m.bindingsByWT[wtPID] = b
	delete(m.lastFreshScanAt, wtPID)
	m.mu.Unlock()
	if m.roles != nil {
		m.roles.MigratePIDToConv(b.ConversationID, wtPID)
	}
	if m.aliases != nil {
		m.aliases.MigratePIDToConv(b.ConversationID, wtPID)
	}
	if m.sessionMeta != nil {
		m.sessionMeta.MigratePIDToConv(b.ConversationID, wtPID, b.Provider)
	}
	m.persistBindings()
	m.notify()
	return true
}

// backfillBindingMeta atomically fills missing AgentPID/AgentStartedAt/SessionStartedAt/Provider on an
// unchanged active binding without overwriting concurrent hooks or /clear resets.
func (m *agyManager) backfillBindingMeta(
	wtPID uint32,
	expectedConvID string,
	expectedUpdatedAt time.Time,
	agentPID uint32,
	sessionStartedAt time.Time,
	provider string,
) bool {
	if wtPID == 0 || !isValidConvID(expectedConvID) {
		return false
	}
	var agentStart time.Time
	if agentPID != 0 {
		agentStart = queryProcessStartTime(agentPID)
	}
	m.mu.Lock()
	cur, ok := m.bindingsByWT[wtPID]
	if !ok || cur.Cleared || cur.ConversationID != expectedConvID || !cur.UpdatedAt.Equal(expectedUpdatedAt) || !sameSessionStart(cur.SessionStartedAt, sessionStartedAt) {
		m.mu.Unlock()
		return false
	}
	changed := false
	if cur.AgentPID == 0 && agentPID != 0 {
		cur.AgentPID = agentPID
		if !agentStart.IsZero() {
			cur.AgentStartedAt = agentStart
		}
		changed = true
	} else if cur.AgentPID != 0 && cur.AgentPID == agentPID && cur.AgentStartedAt.IsZero() && !agentStart.IsZero() {
		cur.AgentStartedAt = agentStart
		changed = true
	}
	if cur.SessionStartedAt.IsZero() && !sessionStartedAt.IsZero() {
		cur.SessionStartedAt = sessionStartedAt
		changed = true
	}
	if cur.Provider == "" && provider != "" {
		cur.Provider = provider
		changed = true
	}
	if !changed {
		m.mu.Unlock()
		return false
	}
	m.bindingsByWT[wtPID] = cur
	m.mu.Unlock()
	m.persistBindings()
	return true
}

// markTabFresh marks a newly spawned terminal tab (/api/agy/new) as a clean blank session so
// Pass 3 auto-match can never graft an unrelated historical conversation onto it.
func (m *agyManager) markTabFresh(wtPID uint32, sessionStartedAt time.Time, provider string) {
	if wtPID == 0 {
		return
	}
	now := time.Now()
	m.mu.Lock()
	m.bindingsByWT[wtPID] = agyBinding{
		WTPID:            wtPID,
		SessionStartedAt: sessionStartedAt,
		Provider:         provider,
		ConversationID:   "",
		Source:           "new",
		RunState:         "idle",
		UpdatedAt:        now,
		Cleared:          true,
		PrevConvID:       "",
		ClearedAt:        now,
	}
	delete(m.lastFreshScanAt, wtPID)
	delete(m.lastInputAt, wtPID)
	m.clearRetryStateLocked(wtPID)
	onClear := m.onTabCleared
	m.mu.Unlock()
	if m.dismissed != nil {
		m.dismissed.Clear("", wtPID)
	}
	if onClear != nil {
		onClear(wtPID)
	}
	// §5.1: Auto-close cross-host exposure grants on new blank tab so new sessions never inherit stale grants.
	m.mu.RLock()
	fm := m.fedMgr
	m.mu.RUnlock()
	if fm != nil {
		fm.Store().RevokeSessionLifetimeExposures(fmt.Sprintf("pid:%d", wtPID), true)
	}
	m.persistBindings()
	invalidateDiscoverCache()
	m.notify()
}

// resetTabForNewAgent transitions a tab to a fresh cleared state when its child agent CLI process
// restarts (different AgentPID) inside the same terminal tab. Calling it repeatedly for the same
// newAgentPID is idempotent and preserves ClearedAt so freshly created transcripts can still match.
// If expectedOldAgentPID is non-zero and the live binding was already updated concurrently to a
// different AgentPID (e.g. a fresh manual bind or hook), it refuses to clobber and returns cur.
func (m *agyManager) resetTabForNewAgent(
	wtPID uint32,
	sessionStartedAt time.Time,
	expectedOldAgentPID uint32,
	newAgentPID uint32,
	newAgentStartedAt time.Time,
	provider string,
	prevConvID string,
) agyBinding {
	if wtPID == 0 {
		return agyBinding{}
	}
	now := time.Now()
	m.mu.Lock()
	if cur, ok := m.bindingsByWT[wtPID]; ok {
		if cur.Cleared && cur.AgentPID == newAgentPID && sameSessionStart(cur.SessionStartedAt, sessionStartedAt) {
			m.mu.Unlock()
			return cur
		}
		if !cur.Cleared && cur.AgentPID == newAgentPID && isValidConvID(cur.ConversationID) && sameSessionStart(cur.SessionStartedAt, sessionStartedAt) {
			m.mu.Unlock()
			return cur
		}
		if expectedOldAgentPID != 0 && cur.AgentPID != expectedOldAgentPID && sameSessionStart(cur.SessionStartedAt, sessionStartedAt) {
			m.mu.Unlock()
			return cur
		}
		if prevConvID == "" {
			if cur.ConversationID != "" {
				prevConvID = cur.ConversationID
			} else {
				prevConvID = cur.PrevConvID
			}
		}
		if sessionStartedAt.IsZero() {
			sessionStartedAt = cur.SessionStartedAt
		}
	}
	clearedAt := now
	if !newAgentStartedAt.IsZero() && !newAgentStartedAt.After(now) {
		clearedAt = newAgentStartedAt
	}
	nb := agyBinding{
		WTPID:            wtPID,
		AgentPID:         newAgentPID,
		AgentStartedAt:   newAgentStartedAt,
		SessionStartedAt: sessionStartedAt,
		Provider:         provider,
		ConversationID:   "",
		Source:           "restart",
		RunState:         "idle",
		UpdatedAt:        now,
		Cleared:          true,
		PrevConvID:       prevConvID,
		ClearedAt:        clearedAt,
	}
	m.bindingsByWT[wtPID] = nb
	delete(m.lastFreshScanAt, wtPID)
	delete(m.lastInputAt, wtPID)
	m.clearRetryStateLocked(wtPID)
	onClear := m.onTabCleared
	m.mu.Unlock()
	if m.dismissed != nil {
		m.dismissed.Clear(prevConvID, wtPID)
	}
	if m.roles != nil {
		m.roles.InheritOnClear(prevConvID, wtPID)
	}
	if m.aliases != nil {
		m.aliases.MoveOnClear(prevConvID, wtPID)
	}
	if m.sessionMeta != nil {
		m.sessionMeta.ClearPIDLaunch(wtPID)
	}
	if onClear != nil {
		onClear(wtPID)
	}
	// §5.1: Auto-close cross-host exposure grants on agent restart / /clear so new sessions never inherit stale grants.
	m.mu.RLock()
	fm := m.fedMgr
	m.mu.RUnlock()
	if fm != nil {
		if isValidConvID(prevConvID) {
			fm.Store().RevokeSessionLifetimeExposures("conv:"+prevConvID, true)
		}
		fm.Store().RevokeSessionLifetimeExposures(fmt.Sprintf("pid:%d", wtPID), true)
	}
	m.persistBindings()
	invalidateDiscoverCache()
	m.notify()
	return nb
}

func (m *agyManager) backfillClearedAgent(wtPID uint32, expectedClearedAt time.Time, agentPID uint32, provider string) {
	if wtPID == 0 || agentPID == 0 {
		return
	}
	agentStart := queryProcessStartTime(agentPID)
	now := time.Now()
	m.mu.Lock()
	updated := false
	cur, ok := m.bindingsByWT[wtPID]
	if ok && cur.Cleared && cur.ClearedAt.Equal(expectedClearedAt) && cur.AgentPID == 0 {
		cur.AgentPID = agentPID
		if !agentStart.IsZero() {
			cur.AgentStartedAt = agentStart
		}
		cur.UpdatedAt = now
		if provider != "" {
			cur.Provider = provider
		}
		m.bindingsByWT[wtPID] = cur
		updated = true
	}
	m.mu.Unlock()
	if updated {
		m.persistBindings()
	}
}

func (m *agyManager) deleteBindingIfStale(
	wtPID uint32,
	expectedCleared bool,
	expectedConvID string,
	expectedAgentPID uint32,
	expectedStamp time.Time,
) bool {
	if wtPID == 0 {
		return false
	}
	m.mu.Lock()
	cur, ok := m.bindingsByWT[wtPID]
	if !ok || cur.Cleared != expectedCleared || cur.ConversationID != expectedConvID || cur.AgentPID != expectedAgentPID {
		m.mu.Unlock()
		return false
	}
	if !expectedStamp.IsZero() {
		if expectedCleared {
			if !cur.ClearedAt.Equal(expectedStamp) {
				m.mu.Unlock()
				return false
			}
		} else {
			if !cur.UpdatedAt.Equal(expectedStamp) {
				m.mu.Unlock()
				return false
			}
		}
	}
	delete(m.bindingsByWT, wtPID)
	delete(m.lastFreshScanAt, wtPID)
	delete(m.lastInputAt, wtPID)
	m.clearRetryStateLocked(wtPID)
	onClear := m.onTabCleared
	m.mu.Unlock()
	if m.dismissed != nil {
		m.dismissed.Clear(cur.ConversationID, wtPID)
	}
	if onClear != nil {
		onClear(wtPID)
	}
	// §5.1: Auto-close cross-host exposure grants when binding is dropped.
	m.mu.RLock()
	fm := m.fedMgr
	m.mu.RUnlock()
	if fm != nil {
		if isValidConvID(cur.ConversationID) {
			fm.Store().RevokeSessionLifetimeExposures("conv:"+cur.ConversationID, true)
		}
		fm.Store().RevokeSessionLifetimeExposures(fmt.Sprintf("pid:%d", wtPID), true)
	}
	m.persistBindings()
	m.notify()
	return true
}

// isResetConversationCommand reports whether a submitted CLI command starts a fresh conversation.
func isResetConversationCommand(line string) bool {
	s := strings.ToLower(strings.TrimSpace(line))
	return s == "/clear" || s == "/new" || s == "/reset"
}

// termResetSniffer inspects raw interactive terminal input bytes (handling ANSI CSI/OSC/SS3 sequences,
// bracketed paste boundaries, UTF-8 backspace, standalone ESC, and Ctrl+C/Ctrl+U) and detects
// submitted /clear, /new, /reset lines without false triggers on multi-line pastes.
type termResetSniffer struct {
	buf      []byte
	csiBuf   []byte
	inEsc    bool
	inCSI    bool
	inSS3    bool
	inOSC    bool
	oscEsc   bool
	inPaste  bool
	pasteNew bool
}

func newTermResetSniffer() *termResetSniffer {
	return &termResetSniffer{
		buf:    make([]byte, 0, 64),
		csiBuf: make([]byte, 0, 16),
	}
}

func (s *termResetSniffer) Feed(data []byte) bool {
	matched := false
	for i := 0; i < len(data); i++ {
		b := data[i]
		if s.inOSC {
			if s.oscEsc {
				s.oscEsc = false
				if b == '\\' {
					s.inOSC = false
				}
				continue
			}
			if b == 0x07 { // BEL terminates OSC
				s.inOSC = false
			} else if b == 0x1b {
				s.oscEsc = true
			}
			continue
		}
		if s.inCSI {
			if len(s.csiBuf) < 16 {
				s.csiBuf = append(s.csiBuf, b)
			}
			// CSI sequence ends at final byte 0x40..0x7E.
			if b >= 0x40 && b <= 0x7e {
				seq := string(s.csiBuf)
				if seq == "200~" {
					s.inPaste = true
					s.pasteNew = false
				} else if seq == "201~" {
					s.inPaste = false
					if s.pasteNew {
						// Multi-line paste is never a standalone slash reset command.
						s.buf = s.buf[:0]
					}
					s.pasteNew = false
				}
				s.csiBuf = s.csiBuf[:0]
				s.inCSI = false
			}
			continue
		}
		if s.inSS3 {
			s.inSS3 = false
			continue
		}
		if s.inEsc {
			s.inEsc = false
			switch b {
			case '[':
				s.inCSI = true
				s.csiBuf = s.csiBuf[:0]
				continue
			case ']':
				s.inOSC = true
				s.oscEsc = false
				continue
			case 'O':
				s.inSS3 = true
				continue
			default:
				// Treat Alt+<key> or unknown 2-byte escape as consumed.
				continue
			}
		}
		switch b {
		case 0x1b: // ESC
			if i == len(data)-1 {
				// Standalone ESC keypress frame (e.g. closing autocomplete popup): do not swallow next frame.
				continue
			}
			s.inEsc = true
		case '\r', '\n':
			if s.inPaste {
				s.pasteNew = true
				s.buf = s.buf[:0]
				continue
			}
			if isResetConversationCommand(string(s.buf)) {
				matched = true
			}
			s.buf = s.buf[:0]
		case 0x03, 0x15: // Ctrl+C, Ctrl+U
			s.buf = s.buf[:0]
		case 0x08, 0x7f: // Backspace / DEL (delete one full UTF-8 rune)
			if len(s.buf) > 0 {
				_, size := utf8.DecodeLastRune(s.buf)
				if size <= 0 || size > len(s.buf) {
					size = 1
				}
				s.buf = s.buf[:len(s.buf)-size]
			}
		case '\t':
			// Ignore Tab completion keystroke inside slash-command picker.
		default:
			if b >= 0x20 && len(s.buf) < 256 {
				s.buf = append(s.buf, b)
			}
		}
	}
	return matched
}

// markTabCleared detaches the active terminal tab from its previous conversation so chat views
// immediately reset to a fresh empty conversation until a new session transcript or hook arrives.
func (m *agyManager) setOnTabCleared(fn func(uint32)) {
	m.mu.Lock()
	m.onTabCleared = fn
	m.mu.Unlock()
}

func (m *agyManager) markTabCleared(wtPID uint32) {
	if wtPID == 0 {
		return
	}
	now := time.Now()
	liveStart := lookupLiveSessionStart(wtPID)
	m.mu.Lock()
	prev := m.bindingsByWT[wtPID]
	if !sameSessionStart(prev.SessionStartedAt, liveStart) {
		prev = agyBinding{}
	}
	activePrevConv := prev.ConversationID
	prevConv := prev.ConversationID
	if prevConv == "" && prev.PrevConvID != "" {
		prevConv = prev.PrevConvID
	}
	sessionStart := liveStart
	if sessionStart.IsZero() {
		sessionStart = prev.SessionStartedAt
	}
	prov := prev.Provider
	if prov == "" && prevConv != "" {
		prov, _ = splitConvID(prevConv)
	}
	m.bindingsByWT[wtPID] = agyBinding{
		WTPID:            wtPID,
		AgyPID:           prev.AgyPID,
		AgentPID:         prev.AgentPID,
		AgentStartedAt:   prev.AgentStartedAt,
		SessionStartedAt: sessionStart,
		Provider:         prov,
		ConversationID:   "",
		Source:           "clear",
		RunState:         "idle",
		UpdatedAt:        now,
		Cleared:          true,
		PrevConvID:       prevConv,
		ClearedAt:        now,
	}
	delete(m.lastFreshScanAt, wtPID)
	delete(m.lastInputAt, wtPID)
	m.clearRetryStateLocked(wtPID)
	onClear := m.onTabCleared
	m.mu.Unlock()
	if m.dismissed != nil {
		m.dismissed.Clear(prevConv, wtPID)
	}
	if m.roles != nil {
		m.roles.InheritOnClear(activePrevConv, wtPID)
	}
	if m.aliases != nil {
		m.aliases.MoveOnClear(activePrevConv, wtPID)
	}
	// Phase 3 closure point #2: /clear always releases any active voice-readonly-turn lock.
	_ = ClearVoiceReadOnlyTurn(wtPID)
	if m.sessionMeta != nil && isValidConvID(activePrevConv) {
		m.sessionMeta.CloneForClear(activePrevConv, wtPID, prov)
	}
	if onClear != nil {
		onClear(wtPID)
	}
	// §5.1: Auto-close cross-host exposure grants on /clear so new sessions never inherit stale grants.
	m.mu.RLock()
	fm := m.fedMgr
	m.mu.RUnlock()
	if fm != nil {
		if isValidConvID(activePrevConv) {
			fm.Store().RevokeSessionLifetimeExposures("conv:"+activePrevConv, true)
		}
		fm.Store().RevokeSessionLifetimeExposures(fmt.Sprintf("pid:%d", wtPID), true)
	}
	m.persistBindings()
	invalidateDiscoverCache()
	m.notify()
}

// markTabClearedFromHistory atomically transitions an active binding into a cleared tombstone
// when agy's history.jsonl records a /clear (/new, /reset) on the bound conversation.
// Uses expectedConvID + expectedUpdatedAt CAS so concurrent newer hooks/clears are never clobbered.
func (m *agyManager) markTabClearedFromHistory(wtPID uint32, expectedConvID string, expectedUpdatedAt time.Time, clearAt time.Time) (agyBinding, bool) {
	if wtPID == 0 || expectedConvID == "" || clearAt.IsZero() {
		return agyBinding{}, false
	}
	now := time.Now()
	if clearAt.After(now) {
		clearAt = now
	}
	liveStart := lookupLiveSessionStart(wtPID)
	m.mu.Lock()
	prev, ok := m.bindingsByWT[wtPID]
	if !ok || prev.Cleared || prev.ConversationID != expectedConvID || !prev.UpdatedAt.Equal(expectedUpdatedAt) || !sameSessionStart(prev.SessionStartedAt, liveStart) {
		m.mu.Unlock()
		return agyBinding{}, false
	}
	sessionStart := liveStart
	if sessionStart.IsZero() {
		sessionStart = prev.SessionStartedAt
	}
	prov := prev.Provider
	if prov == "" {
		prov, _ = splitConvID(expectedConvID)
	}
	cleared := agyBinding{
		WTPID:            wtPID,
		AgyPID:           prev.AgyPID,
		AgentPID:         prev.AgentPID,
		AgentStartedAt:   prev.AgentStartedAt,
		SessionStartedAt: sessionStart,
		Provider:         prov,
		ConversationID:   "",
		Source:           "clear",
		RunState:         "idle",
		UpdatedAt:        now,
		Cleared:          true,
		PrevConvID:       expectedConvID,
		ClearedAt:        clearAt,
	}
	m.bindingsByWT[wtPID] = cleared
	delete(m.lastFreshScanAt, wtPID)
	delete(m.lastInputAt, wtPID)
	m.clearRetryStateLocked(wtPID)
	onClear := m.onTabCleared
	m.mu.Unlock()
	if m.dismissed != nil {
		m.dismissed.Clear(expectedConvID, wtPID)
	}
	if m.roles != nil {
		m.roles.InheritOnClear(expectedConvID, wtPID)
	}
	if m.aliases != nil {
		m.aliases.MoveOnClear(expectedConvID, wtPID)
	}
	if m.sessionMeta != nil {
		m.sessionMeta.CloneForClear(expectedConvID, wtPID, prov)
	}
	if onClear != nil {
		onClear(wtPID)
	}
	// §5.1: Auto-close cross-host exposure grants on /clear so new sessions never inherit stale grants.
	m.mu.RLock()
	fm := m.fedMgr
	m.mu.RUnlock()
	if fm != nil {
		if isValidConvID(expectedConvID) {
			fm.Store().RevokeSessionLifetimeExposures("conv:"+expectedConvID, true)
		}
		fm.Store().RevokeSessionLifetimeExposures(fmt.Sprintf("pid:%d", wtPID), true)
	}
	m.persistBindings()
	invalidateDiscoverCache()
	m.notify()
	return cleared, true
}

const agyHistoryClearTailBytes = 256 * 1024

var (
	agyHistoryClearMu    sync.Mutex
	agyHistoryClearCache struct {
		path    string
		size    int64
		modNano int64
		clears  map[string]time.Time
	}
)

// loadAgyHistoryClears reads the tail of ~/.gemini/antigravity-cli/history.jsonl (cached by stat)
// and returns the latest /clear (/new, /reset) timestamp recorded per Agy conversation ID.
func loadAgyHistoryClears() map[string]time.Time {
	appDir := strings.TrimSpace(agyAppDataDir())
	if appDir == "" {
		return nil
	}
	path := filepath.Join(appDir, "history.jsonl")
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() || fi.Size() <= 0 {
		agyHistoryClearMu.Lock()
		if agyHistoryClearCache.path == path {
			agyHistoryClearCache.path = ""
			agyHistoryClearCache.size = 0
			agyHistoryClearCache.modNano = 0
			agyHistoryClearCache.clears = nil
		}
		agyHistoryClearMu.Unlock()
		return nil
	}
	size := fi.Size()
	modNano := fi.ModTime().UnixNano()

	agyHistoryClearMu.Lock()
	if agyHistoryClearCache.path == path &&
		agyHistoryClearCache.size == size &&
		agyHistoryClearCache.modNano == modNano {
		cached := agyHistoryClearCache.clears
		agyHistoryClearMu.Unlock()
		return cached
	}
	agyHistoryClearMu.Unlock()

	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	offset := int64(0)
	if size > agyHistoryClearTailBytes {
		offset = size - agyHistoryClearTailBytes
		if _, serr := f.Seek(offset, io.SeekStart); serr != nil {
			return nil
		}
	}
	buf, err := io.ReadAll(io.LimitReader(f, agyHistoryClearTailBytes+1))
	if err != nil {
		return nil
	}
	if offset > 0 {
		if nl := bytes.IndexByte(buf, '\n'); nl >= 0 {
			buf = buf[nl+1:]
		} else {
			// Single oversized trailing line (>256 KiB without newline): cache nil to avoid re-reading every poll.
			if int64(len(buf)) >= agyHistoryClearTailBytes {
				agyHistoryClearMu.Lock()
				agyHistoryClearCache.path = path
				agyHistoryClearCache.size = size
				agyHistoryClearCache.modNano = modNano
				agyHistoryClearCache.clears = nil
				agyHistoryClearMu.Unlock()
			}
			return nil
		}
	}

	var clears map[string]time.Time
	for len(buf) > 0 {
		var line []byte
		if nl := bytes.IndexByte(buf, '\n'); nl >= 0 {
			line = buf[:nl]
			buf = buf[nl+1:]
		} else {
			line = buf
			buf = nil
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		// Fast path: skip ordinary chat history lines that cannot be a reset slash command.
		if !bytes.Contains(line, []byte("/")) {
			continue
		}
		var rec struct {
			Display        string `json:"display"`
			Timestamp      int64  `json:"timestamp"`
			ConversationID string `json:"conversationId"`
			ConvIDSnake    string `json:"conversation_id"`
			Type           string `json:"type"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		if rec.Type != "" && rec.Type != "slash_command" {
			continue
		}
		if !isResetConversationCommand(rec.Display) || rec.Timestamp <= 0 {
			continue
		}
		cid := strings.TrimSpace(rec.ConversationID)
		if cid == "" {
			cid = strings.TrimSpace(rec.ConvIDSnake)
		}
		if !isValidConvID(cid) {
			continue
		}
		var ts time.Time
		if rec.Timestamp < 1e11 {
			ts = time.Unix(rec.Timestamp, 0)
		} else {
			ts = time.UnixMilli(rec.Timestamp)
		}
		if clears == nil {
			clears = make(map[string]time.Time)
		}
		if prev, ok := clears[cid]; !ok || ts.After(prev) {
			clears[cid] = ts
		}
	}

	agyHistoryClearMu.Lock()
	agyHistoryClearCache.path = path
	agyHistoryClearCache.size = size
	agyHistoryClearCache.modNano = modNano
	agyHistoryClearCache.clears = clears
	agyHistoryClearMu.Unlock()
	return clears
}

// isAgyConvClearedByHistory reports whether agy's history.jsonl records a reset command
// (/clear, /new, /reset) on convID after its last transcript write (2s flush tolerance).
func isAgyConvClearedByHistory(convID string, convMod time.Time, historyClears map[string]time.Time) (time.Time, bool) {
	if len(historyClears) == 0 || convID == "" {
		return time.Time{}, false
	}
	if prov, _ := splitConvID(convID); prov != providerAgy {
		return time.Time{}, false
	}
	clearAt, ok := historyClears[convID]
	if !ok || clearAt.IsZero() {
		return time.Time{}, false
	}
	if convMod.IsZero() {
		if fi, err := os.Stat(agyTranscriptPath(convID)); err == nil {
			convMod = fi.ModTime()
		}
	}
	if !convMod.IsZero() && convMod.After(clearAt.Add(2*time.Second)) {
		return time.Time{}, false
	}
	return clearAt, true
}

// shouldClearBindingByHistory reports whether an existing active binding should be detached
// because agy's history.jsonl recorded a /clear on that conversation at clearAt.
func shouldClearBindingByHistory(b agyBinding, tabStart, agentStart, clearAt time.Time) bool {
	if clearAt.IsZero() {
		return false
	}
	// Explicit manual/cmdline binds only clear on strictly newer /clear events so an immediate
	// /resume right after /clear is never mistakenly detached.
	if b.Source == "manual" || b.Source == "cmdline" {
		return clearAt.After(b.UpdatedAt)
	}
	if clearAt.After(b.UpdatedAt.Add(-2 * time.Second)) {
		return true
	}
	if b.Source == "auto" {
		effectiveStart := tabStart
		effAgentStart := agentStart
		if effAgentStart.IsZero() {
			effAgentStart = b.AgentStartedAt
		}
		if !effAgentStart.IsZero() && effAgentStart.After(effectiveStart) {
			effectiveStart = effAgentStart
		}
		if effectiveStart.IsZero() || !clearAt.Before(effectiveStart.Add(-5*time.Second)) {
			return true
		}
	}
	return false
}

var (
	subagentCacheMu sync.RWMutex
	subagentCache   = make(map[string]struct {
		size    int64
		modNano int64
		isSub   bool
	})
)

// isSideThreadHead reports whether the leading bytes of an Antigravity transcript.jsonl
// belong to a non-main side thread:
//  1. A background subagent (first step is SYSTEM_MESSAGE / source SYSTEM), or
//  2. A /btw branched side-question (first step starts at step_index > 0).
func isSideThreadHead(head string) bool {
	if head == "" {
		return false
	}
	for _, rawLine := range strings.Split(head, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		var first struct {
			StepIndex int    `json:"step_index"`
			Source    string `json:"source"`
			Type      string `json:"type"`
		}
		if json.Unmarshal([]byte(line), &first) == nil {
			if first.Type == "SYSTEM_MESSAGE" || first.Source == "SYSTEM" {
				return true
			}
			if first.StepIndex > 0 {
				return true
			}
			return false
		}
		// Fallback when the first line itself was truncated past the read buffer (>16KB):
		// inspect only the prefix before `"content":` so tool outputs inside content can never spoof USER_INPUT.
		metaPrefix := line
		if ci := strings.Index(line, `"content":`); ci > 0 {
			metaPrefix = line[:ci]
		}
		if strings.Contains(metaPrefix, `"type":"SYSTEM_MESSAGE"`) || strings.Contains(metaPrefix, `"source":"SYSTEM"`) {
			return true
		}
		if m := regexp.MustCompile(`"step_index"\s*:\s*(\d+)`).FindStringSubmatch(metaPrefix); len(m) >= 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				return true
			}
		}
		return false
	}
	return false
}

// isConfirmedMainAgyTranscript returns true only when an Antigravity transcript already exists on disk
// and its very first JSON step is a main-thread USER_INPUT at step_index == 0.
// This closes the 0ms race window where a newly spawned subagent fires SessionStart/PreToolUse hooks
// before its transcript.jsonl is written to disk.
func isConfirmedMainAgyTranscript(convID string) bool {
	prov, rawID := splitConvID(convID)
	if !isAgyFamilyProvider(prov) || rawID == "" {
		return true
	}
	tp := agyTranscriptPathForProvider(prov, rawID)
	f, err := os.Open(tp)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 4*1024)
	n, _ := f.Read(buf)
	if n <= 0 {
		return false
	}
	line := string(buf[:n])
	if nl := strings.IndexByte(line, '\n'); nl >= 0 {
		line = line[:nl]
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return false
	}
	var first struct {
		StepIndex int    `json:"step_index"`
		Source    string `json:"source"`
		Type      string `json:"type"`
	}
	if json.Unmarshal([]byte(line), &first) == nil {
		return first.StepIndex == 0 && (first.Type == "USER_INPUT" || first.Source == "USER" || first.Source == "USER_EXPLICIT")
	}
	metaPrefix := line
	if ci := strings.Index(line, `"content":`); ci > 0 {
		metaPrefix = line[:ci]
	}
	if strings.Contains(metaPrefix, `"type":"SYSTEM_MESSAGE"`) || strings.Contains(metaPrefix, `"source":"SYSTEM"`) {
		return false
	}
	if m := regexp.MustCompile(`"step_index"\s*:\s*(\d+)`).FindStringSubmatch(metaPrefix); len(m) >= 2 {
		if idx, err := strconv.Atoi(m[1]); err != nil || idx != 0 {
			return false
		}
	}
	return strings.Contains(metaPrefix, `"type":"USER_INPUT"`) || strings.Contains(metaPrefix, `"source":"USER"`) || strings.Contains(metaPrefix, `"source":"USER_EXPLICIT"`)
}

// isSubagentTranscript reports whether an Antigravity conversation ID belongs to a
// background subagent or /btw side branch rather than a user-facing main conversation.
func isSubagentTranscript(convID string) bool {
	prov, rawID := splitConvID(convID)
	if !isAgyFamilyProvider(prov) || rawID == "" {
		return false
	}
	tp := agyTranscriptPathForProvider(prov, rawID)
	fi, err := os.Stat(tp)
	if err != nil {
		return false
	}
	size := fi.Size()
	modNano := fi.ModTime().UnixNano()
	cacheKey := formatConvID(prov, rawID)

	subagentCacheMu.RLock()
	if c, ok := subagentCache[cacheKey]; ok && c.size == size && c.modNano == modNano {
		subagentCacheMu.RUnlock()
		return c.isSub
	}
	subagentCacheMu.RUnlock()

	f, err := os.Open(tp)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 16*1024)
	n, _ := f.Read(buf)
	isSub := false
	if n > 0 {
		isSub = isSideThreadHead(string(buf[:n]))
	}

	subagentCacheMu.Lock()
	if len(subagentCache) > 1024 {
		subagentCache = make(map[string]struct {
			size    int64
			modNano int64
			isSub   bool
		})
	}
	subagentCache[cacheKey] = struct {
		size    int64
		modNano int64
		isSub   bool
	}{size: size, modNano: modNano, isSub: isSub}
	subagentCacheMu.Unlock()
	return isSub
}

func (m *agyManager) updateHookState(wtPID, agyPID uint32, convID, event string) {
	m.updateHookStateWithMeta(wtPID, agyPID, convID, event, "")
}

func classifyHookEventState(event, notificationType string) (runState, stateReason string) {
	evLower := strings.ToLower(strings.TrimSpace(event))
	ntLower := strings.ToLower(strings.TrimSpace(notificationType))
	switch evLower {
	case "pretooluse", "posttooluse", "posttoolusefailure", "userpromptsubmit", "preinvocation", "running":
		return stateRunning, ""
	case "stop", "idle":
		return stateIdle, ""
	case "permissionrequest", "permission_request", "permission_prompt", "elicitation_dialog", "elicitation":
		return stateNeedsReview, reasonPermissionReview
	case "needs_review":
		return stateNeedsReview, reasonPermissionReview
	case "notification":
		switch ntLower {
		case "permission_prompt", "elicitation_dialog", "permission_request":
			return stateNeedsReview, reasonPermissionReview
		}
		return "", ""
	case "error":
		return stateError, reasonExecError
	}
	return "", ""
}

var (
	resolveHookAncestorsFn      = findAncestorWTAndAgentPID
	isHookAgentNonInteractiveFn = func(prov string, agentPID uint32) bool {
		if agentPID == 0 {
			return false
		}
		args, lossless := queryProcessCommandArgsNative(agentPID)
		return isNonInteractiveAgentCmdArgs(prov, args, lossless)
	}
	verifyHookOwnerAgentAliveFn = func(pid uint32, expectedProvider string, expectedAgentStart, recordedAt time.Time) bool {
		_, _, _, alive := verifyLiveAgentProcess(pid, expectedProvider, expectedAgentStart, recordedAt)
		return alive
	}
)

func (m *agyManager) updateHookStateWithMeta(wtPID, agyPID uint32, convID, event, notificationType string) {
	m.updateHookStateWithMetaFull(wtPID, agyPID, convID, event, notificationType, "", "")
}

func (m *agyManager) updateHookStateWithMetaFull(wtPID, agyPID uint32, convID, event, notificationType, hookCwd, hookLaunchCmd string) {
	m.updateHookStateWithMetaFullSubagent(wtPID, agyPID, convID, event, notificationType, hookCwd, hookLaunchCmd, false)
}

func (m *agyManager) updateHookStateWithMetaFullSubagent(wtPID, agyPID uint32, convID, event, notificationType, hookCwd, hookLaunchCmd string, isSubagent bool) {
	var agentPID uint32
	if agyPID != 0 {
		foundWT, foundAgent := resolveHookAncestorsFn(agyPID)
		if wtPID == 0 {
			wtPID = foundWT
		}
		agentPID = foundAgent
	}
	evLower := strings.ToLower(strings.TrimSpace(event))
	isSessionStart := evLower == "sessionstart" || evLower == "session_start"
	isStopEvent := evLower == "stop" || evLower == "idle"
	isSessionEnd := evLower == "sessionend" || evLower == "session_end"
	runState, stateReason := classifyHookEventState(event, notificationType)
	// P0-2a: Never let a background subagent or /btw side branch overwrite the parent terminal tab's
	// main binding OR fire OnSessionStopHook to prematurely tear down the parent active_fed_turn guard!
	if isSubagent || isSubagentTranscript(convID) {
		return
	}
	if wtPID != 0 && isValidConvID(convID) {
		prov, _ := splitConvID(convID)
		now := time.Now()
		liveStartByPID := make(map[uint32]time.Time)
		for _, sf := range loadLiveSessionFiles() {
			liveStartByPID[sf.PID] = sf.StartedAt
		}
		liveStart := liveStartByPID[wtPID]
		var agentStart time.Time
		if agentPID != 0 {
			agentStart = queryProcessStartTime(agentPID)
		}

		// Snapshot the tab's current binding once under RLock (outside any OS probing):
		// 1) Fast-path skip per-hook non-interactive cmdline probing when agentPID + start time
		//    already match the live tab's confirmed interactive owner (avoids repeated `ps` exec on macOS).
		// 2) Decide whether to verify the existing bound AgentPID outside m.mu.Lock so a nested child
		//    CLI process (different agentPID) under the same wtPID cannot hijack or overwrite the parent tab.
		sameBoundInteractiveOwner := false
		var prevAgentToVerify uint32
		var prevAgentProv string
		var prevAgentStart time.Time
		var prevAgentUpdated time.Time
		if agentPID != 0 {
			m.mu.RLock()
			if prevSnap, ok := m.bindingsByWT[wtPID]; ok &&
				sameSessionStart(prevSnap.SessionStartedAt, liveStart) &&
				prevSnap.AgentPID != 0 {
				if prevSnap.AgentPID == agentPID &&
					!prevSnap.AgentStartedAt.IsZero() &&
					!agentStart.IsZero() &&
					sameSessionStart(prevSnap.AgentStartedAt, agentStart) {
					sameBoundInteractiveOwner = true
				} else if prevSnap.AgentPID != agentPID && (prevSnap.Cleared || isValidConvID(prevSnap.ConversationID)) {
					prevAgentToVerify = prevSnap.AgentPID
					prevAgentProv = prevSnap.Provider
					prevAgentStart = prevSnap.AgentStartedAt
					prevAgentUpdated = prevSnap.UpdatedAt
				}
			}
			m.mu.RUnlock()
		}
		// Never let a nested non-interactive CLI invocation (e.g. `agy -p`, `claude -p`, `codex exec`)
		// running inside a tool command hijack or perturb its parent terminal tab's interactive binding.
		if agentPID != 0 && !sameBoundInteractiveOwner && isHookAgentNonInteractiveFn(prov, agentPID) {
			return
		}
		confirmedMain := isConfirmedMainAgyTranscript(convID)
		prevOwnerAlive := false
		if prevAgentToVerify != 0 {
			prevOwnerAlive = verifyHookOwnerAgentAliveFn(prevAgentToVerify, prevAgentProv, prevAgentStart, prevAgentUpdated)
		}

		// Detect whether another currently-live terminal tab already owns convID (outside m.mu.Lock
		// so process liveness and start-time checks never hold the manager lock).
		type otherOwnerCandidate struct {
			wtPID          uint32
			agentPID       uint32
			agentStartedAt time.Time
		}
		var otherCandidates []otherOwnerCandidate
		if prov == providerAgy && !isSessionStart {
			m.mu.RLock()
			for pid, existing := range m.bindingsByWT {
				if pid != wtPID && !existing.Cleared && existing.ConversationID == convID {
					if oStart, alive := liveStartByPID[pid]; alive && sameSessionStart(existing.SessionStartedAt, oStart) {
						otherCandidates = append(otherCandidates, otherOwnerCandidate{
							wtPID:          pid,
							agentPID:       existing.AgentPID,
							agentStartedAt: existing.AgentStartedAt,
						})
					}
				}
			}
			m.mu.RUnlock()
		}
		aliveOtherOwners := make(map[uint32]bool, len(otherCandidates))
		for _, c := range otherCandidates {
			if c.agentPID == 0 {
				aliveOtherOwners[c.wtPID] = true
				continue
			}
			if !isProcessAlive(c.agentPID) {
				continue
			}
			if !c.agentStartedAt.IsZero() {
				if st := queryProcessStartTime(c.agentPID); !st.IsZero() && !sameSessionStart(c.agentStartedAt, st) {
					continue
				}
			}
			aliveOtherOwners[c.wtPID] = true
		}

		m.mu.Lock()
		prev, hasPrev := m.bindingsByWT[wtPID]
		sameSession := hasPrev && sameSessionStart(prev.SessionStartedAt, liveStart)
		// Guard against nested child CLI processes (e.g. a tool command running a nested `agy` / `claude`)
		// hijacking the parent tab while the parent interactive AgentPID is still alive — including right
		// after /clear (prev.Cleared == true) while the same parent interactive CLI is still running.
		nestedUnderLiveOwner := prevOwnerAlive && sameSession &&
			prev.AgentPID != 0 && prev.AgentPID == prevAgentToVerify &&
			agentPID != 0 && agentPID != prev.AgentPID
		if nestedUnderLiveOwner && (prev.Cleared || (isValidConvID(prev.ConversationID) && prev.ConversationID != convID)) {
			m.mu.Unlock()
			return
		}
		// Guard the 0ms race where a freshly spawned subagent or /btw fires hooks before its
		// transcript.jsonl is flushed: never overwrite an active non-cleared main conversation
		// with an unconfirmed Agy convID on the same live terminal session.
		if sameSession && !prev.Cleared && isValidConvID(prev.ConversationID) && prev.ConversationID != convID &&
			prov == providerAgy && !confirmedMain {
			m.mu.Unlock()
			return
		}
		// Guard against cross-conversation peer hooks (e.g. Antigravity send_message waking a peer
		// conversation under the sender's agy.exe process tree): never let a non-SessionStart hook
		// hijack an already-bound live tab onto a conversation owned by another live tab, and never
		// let a trailing Stop/idle hook switch an already-bound live tab to a different conversation.
		if prov == providerAgy && !isSessionStart && sameSession && !prev.Cleared &&
			isValidConvID(prev.ConversationID) && prev.ConversationID != convID {
			otherStillOwns := false
			for opid := range aliveOtherOwners {
				if ob, ok := m.bindingsByWT[opid]; ok && !ob.Cleared && ob.ConversationID == convID {
					if oStart, alive := liveStartByPID[opid]; alive && sameSessionStart(ob.SessionStartedAt, oStart) {
						otherStillOwns = true
						break
					}
				}
			}
			if isStopEvent || otherStillOwns {
				var updatedPeerPIDs []uint32
				if runState != "" {
					for pid, existing := range m.bindingsByWT {
						if pid != wtPID && !existing.Cleared && existing.ConversationID == convID {
							if oStart, alive := liveStartByPID[pid]; alive && sameSessionStart(existing.SessionStartedAt, oStart) {
								existing.RunState = runState
								existing.StateReason = stateReason
								existing.RunStateUpdatedAt = now
								existing.UpdatedAt = now
								m.bindingsByWT[pid] = existing
								updatedPeerPIDs = append(updatedPeerPIDs, pid)
							}
						}
					}
				}
				senderCID := prev.ConversationID
				m.mu.Unlock()
				if otherStillOwns && m.teams != nil && isValidConvID(senderCID) && isValidConvID(convID) && senderCID != convID {
					m.teams.RecordStrongEdge(senderCID, convID, now)
				}
				if len(updatedPeerPIDs) > 0 {
					if m.dismissed != nil && (runState == stateNeedsReview || runState == stateRunning) {
						for _, peerPID := range updatedPeerPIDs {
							m.dismissed.Clear(convID, peerPID)
						}
					}
					m.notify()
				}
				return
			}
		}
		// Ignore a delayed Stop/idle hook from the old conversation right after /clear (atomic under write lock).
		if sameSession && prev.Cleared && prev.PrevConvID != "" && convID == prev.PrevConvID &&
			runState == "idle" && now.Sub(prev.ClearedAt) < 15*time.Second {
			m.mu.Unlock()
			return
		}
		m.reclaimConflictingBindingsLocked(wtPID, convID, now)
		sessionStart := liveStart
		if sessionStart.IsZero() && sameSession {
			sessionStart = prev.SessionStartedAt
		}
		nb := agyBinding{
			WTPID:            wtPID,
			AgyPID:           agyPID,
			AgentPID:         agentPID,
			AgentStartedAt:   agentStart,
			SessionStartedAt: sessionStart,
			Provider:         prov,
			ConversationID:   convID,
			Source:           "hook",
			RunState:         runState,
			StateReason:      stateReason,
			UpdatedAt:        now,
		}
		if runState != "" {
			nb.RunStateUpdatedAt = now
		}
		if sameSession && prev.ConversationID == convID {
			if nestedUnderLiveOwner {
				// Keep the live parent interactive CLI as owner so a nested child reporting
				// the same convID cannot overwrite AgentPID and trigger a false restart reset on exit.
				nb.AgyPID = prev.AgyPID
				nb.AgentPID = prev.AgentPID
				nb.AgentStartedAt = prev.AgentStartedAt
			} else {
				if nb.AgyPID == 0 {
					nb.AgyPID = prev.AgyPID
				}
				if nb.AgentPID == 0 {
					nb.AgentPID = prev.AgentPID
					if nb.AgentStartedAt.IsZero() {
						nb.AgentStartedAt = prev.AgentStartedAt
					}
				} else if nb.AgentPID == prev.AgentPID && nb.AgentStartedAt.IsZero() {
					nb.AgentStartedAt = prev.AgentStartedAt
				}
			}
			if nb.RunState == "" {
				nb.RunState = prev.RunState
				nb.StateReason = prev.StateReason
				if !prev.RunStateUpdatedAt.IsZero() {
					nb.RunStateUpdatedAt = prev.RunStateUpdatedAt
				} else if prev.RunState != "" {
					nb.RunStateUpdatedAt = prev.UpdatedAt
				}
			}
		}
		var inheritFromConv string
		if isSessionStart && sameSession && !prev.Cleared && isValidConvID(prev.ConversationID) && prev.ConversationID != convID {
			inheritFromConv = prev.ConversationID
		}
		effectiveAgentPID := nb.AgentPID
		m.bindingsByWT[wtPID] = nb
		delete(m.lastFreshScanAt, wtPID)
		m.mu.Unlock()
		// A fresh permission/review or active running hook invalidates any prior manual dismiss.
		if m.dismissed != nil && (runState == stateNeedsReview || runState == stateRunning) {
			m.dismissed.Clear(convID, wtPID)
		}
		if m.roles != nil {
			if inheritFromConv != "" {
				m.roles.InheritToConvIfUnset(inheritFromConv, convID, wtPID)
			}
			m.roles.MigratePIDToConv(convID, wtPID)
		}
		if m.aliases != nil {
			if inheritFromConv != "" {
				m.aliases.MoveToConvIfUnset(inheritFromConv, convID, wtPID)
			}
			m.aliases.MigratePIDToConv(convID, wtPID)
		}
		if m.sessionMeta != nil {
			if inheritFromConv != "" {
				m.sessionMeta.CloneToConvIfUnset(inheritFromConv, convID, prov)
			}
			m.sessionMeta.MigratePIDToConv(convID, wtPID, prov)
			nowMs := now.UnixMilli()
			// P2-3: merge hookCwd + Launch (env or proc_tree) into a single atomic Upsert to reduce disk writes.
			upd := SessionMetaUpdate{
				Provider: prov,
			}
			if cleanCwd := sanitizeStoredCwd(hookCwd); cleanCwd != "" {
				upd.Cwd = cleanCwd
				upd.CwdSource = cwdSourceHook
				upd.CwdUpdatedAt = nowMs
			}
			if rawLC := strings.TrimSpace(hookLaunchCmd); rawLC != "" && len(rawLC) <= maxHookLaunchCmdLen {
				if envCmd, envArgs, ok := parseRawLaunchCommandForSource(prov, launchSourceEnv, rawLC); ok {
					upd.LaunchCmd = envCmd
					upd.LaunchArgs = envArgs
					upd.LaunchSource = launchSourceEnv
					upd.LaunchUpdatedAt = nowMs
					upd.HasLaunch = true
				}
			}
			if !upd.HasLaunch && effectiveAgentPID != 0 &&
				!m.sessionMeta.HasLaunchAtOrAbove(convID, wtPID, launchSourceProcTree) &&
				!m.sessionMeta.IsProcTreeNegCached(wtPID, effectiveAgentPID, nowMs) {
				if ptCmd, ptArgs, ok := captureLaunchFromProcTree(effectiveAgentPID, wtPID, prov); ok {
					upd.LaunchCmd = ptCmd
					upd.LaunchArgs = ptArgs
					upd.LaunchSource = launchSourceProcTree
					upd.LaunchUpdatedAt = nowMs
					upd.HasLaunch = true
				} else {
					m.sessionMeta.MarkProcTreeNegCached(wtPID, effectiveAgentPID, nowMs)
				}
			}
			if upd.Cwd != "" || upd.HasLaunch {
				m.sessionMeta.Upsert(convID, wtPID, upd)
			}
		}
		if fm := m.getFedMgr(); fm != nil {
			fm.Store().MigrateExposurePIDToConv(wtPID, convID)
		}
		if (isStopEvent || isSessionEnd) && !isSubagent {
			// Phase 3 closure point #1: release voice-readonly-turn lock ONLY on main-session Stop/SessionEnd
			// (isSubagent is already rejected above so subagent Stop NEVER prematurely drops the parent lock).
			_ = ClearVoiceReadOnlyTurn(wtPID)
		}
		if isStopEvent && !isSubagent {
			if fe := m.getFedExec(); fe != nil {
				go fe.OnSessionStopHook(wtPID, convID)
			}
		}
		m.persistBindings()
		m.notify()
		return
	}
	// Even if wtPID couldn't be resolved, update runState for any matching binding.
	if isValidConvID(convID) && runState != "" {
		var matchedPIDs []uint32
		nowFallback := time.Now()
		m.mu.Lock()
		for pid, b := range m.bindingsByWT {
			if b.ConversationID == convID {
				b.RunState = runState
				b.StateReason = stateReason
				b.RunStateUpdatedAt = nowFallback
				b.UpdatedAt = nowFallback
				m.bindingsByWT[pid] = b
				matchedPIDs = append(matchedPIDs, pid)
			}
		}
		m.mu.Unlock()
		if m.dismissed != nil && (runState == stateNeedsReview || runState == stateRunning) {
			if len(matchedPIDs) == 0 {
				m.dismissed.Clear(convID, 0)
			} else {
				for _, pid := range matchedPIDs {
					m.dismissed.Clear(convID, pid)
				}
			}
		}
		if (isStopEvent || isSessionEnd) && !isSubagent {
			for _, pid := range matchedPIDs {
				_ = ClearVoiceReadOnlyTurn(pid)
			}
		}
		m.notify()
	}
}

func findAncestorWTAndAgentPID(startPID uint32) (uint32, uint32) {
	if startPID == 0 {
		return 0, 0
	}
	procs := snapshotProcesses()
	liveSet := make(map[uint32]bool)
	for _, sf := range loadLiveSessionFiles() {
		liveSet[sf.PID] = true
	}
	var wtPID, agentPID uint32
	cur := startPID
	for i := 0; i < 16 && cur != 0; i++ {
		if liveSet[cur] {
			wtPID = cur
			break
		}
		p, ok := procs[cur]
		if !ok || p.PPID == cur {
			break
		}
		if agentPID == 0 {
			if isDirectAgentBinary(p.Name) {
				agentPID = cur
			} else if isAgentCandidateProc(p.Name) {
				if classifyAgentFromCmd(p.Name, queryProcessCommandLineNative(cur)) != "" {
					agentPID = cur
				}
			}
		}
		cur = p.PPID
	}
	return wtPID, agentPID
}

func findAncestorWTPID(startPID uint32) uint32 {
	wtPID, _ := findAncestorWTAndAgentPID(startPID)
	return wtPID
}

var convFlagRe = regexp.MustCompile(`(?:--conversation|--resume|-r)(?:=|\s+)([a-fA-F0-9-]{8,64})`)

func extractConvIDFromCmdLine(cmdLine string) string {
	m := convFlagRe.FindStringSubmatch(cmdLine)
	if len(m) >= 2 && isValidConvID(m[1]) {
		return m[1]
	}
	return ""
}

// Raw JSONL line format written by Antigravity CLI into transcript.jsonl.
type rawAgyStep struct {
	StepIndex       int             `json:"step_index"`
	Source          string          `json:"source"`
	Type            string          `json:"type"`
	Status          string          `json:"status"`
	CreatedAt       string          `json:"created_at"`
	Model           string          `json:"model"`
	Content         string          `json:"content"`
	Thinking        string          `json:"thinking"`
	Error           json.RawMessage `json:"error,omitempty"`
	ExitCode        *int            `json:"exit_code"`
	ToolCalls       []rawAgyToolReq `json:"tool_calls"`
	TruncatedFields []string        `json:"truncated_fields,omitempty"`
}

var truncatedBytesMarkerRe = regexp.MustCompile(`<truncated \d+ bytes>`)

func stepHasTruncatedContent(st rawAgyStep) bool {
	hasContentTrunc := false
	hasThinkingTrunc := false
	for _, f := range st.TruncatedFields {
		switch f {
		case "content":
			hasContentTrunc = true
		case "thinking":
			hasThinkingTrunc = true
		}
	}
	if hasContentTrunc || truncatedBytesMarkerRe.MatchString(st.Content) {
		return true
	}
	// Item thinking is capped at 1200 runes for display; only hydrate thinking-only truncations
	// when the truncation marker actually falls inside the visible 1200-rune prefix.
	if hasThinkingTrunc && truncatedBytesMarkerRe.MatchString(truncateRunes(st.Thinking, 1200)) {
		return true
	}
	return false
}

// extractLeadingStepIndex parses `"step_index":<int>` from the first chunk of a JSONL line
// without allocating or unmarshaling the whole line (so multi-MB tool output lines cost 0 heap).
func extractLeadingStepIndex(chunk []byte) (int, bool) {
	head := chunk
	if len(head) > 192 {
		head = head[:192]
	}
	const key = `"step_index"`
	idx := bytes.Index(head, []byte(key))
	if idx < 0 {
		return 0, false
	}
	p := idx + len(key)
	for p < len(head) && (head[p] == ' ' || head[p] == '\t' || head[p] == ':') {
		p++
	}
	start := p
	for p < len(head) && head[p] >= '0' && head[p] <= '9' {
		p++
	}
	// If digits reached the artificial 192-byte boundary, don't return a partial integer.
	if p == start || p >= len(head) {
		return 0, false
	}
	n, err := strconv.Atoi(string(head[start:p]))
	if err != nil {
		return 0, false
	}
	return n, true
}

type truncatedStepRef struct {
	itemIdx             int
	stepIndex           int
	lineNo              int
	kind                string // "user" | "planner" | "subagent_sys"
	isSubagentMode      bool
	fullScannedFromZero bool
}

// Test hook invoked whenever parseAgyTranscriptIncremental executes a real parse (incremental vs full).
var onAgyTranscriptParsedForTest func(convID string, incremental bool)

// hydrateTruncatedStepsFromFull streams transcript_full.jsonl once and restores full untruncated
// content/thinking ONLY for user-facing steps marked truncated in compact transcript.jsonl.
// Unmatched lines (such as multi-MB GENERIC tool outputs) are skipped via ReadSlice with zero heap growth.
func hydrateTruncatedStepsFromFull(fullPath string, items []AgyChatItem, refs []truncatedStepRef, _ map[int]int) {
	_, _, _, _, _, _, _ = hydrateTruncatedStepsIncremental(fullPath, items, refs, 0, 0, fileHeaderFingerprint{}, fileTailFingerprint{})
}

// hydrateTruncatedStepsIncremental restores full untruncated content/thinking for refs from
// transcript_full.jsonl. When prevOffset > 0 and the file header/tail fingerprints match, it seeks
// directly to prevOffset and only scans newly appended lines, falling back to a full scan from
// offset 0 if any ref cannot be found after prevOffset.
func hydrateTruncatedStepsIncremental(
	fullPath string,
	items []AgyChatItem,
	refs []truncatedStepRef,
	prevOffset int64,
	prevLineNo int,
	prevFP fileHeaderFingerprint,
	prevTailFP fileTailFingerprint,
) (unresolved []truncatedStepRef, nextOffset int64, nextLineNo int, nextFP fileHeaderFingerprint, nextTailFP fileTailFingerprint, postSize int64, postModNano int64) {
	if len(refs) == 0 {
		return nil, prevOffset, prevLineNo, prevFP, prevTailFP, 0, 0
	}
	f, err := os.Open(fullPath)
	if err != nil {
		cp := make([]truncatedStepRef, len(refs))
		copy(cp, refs)
		return cp, prevOffset, prevLineNo, prevFP, prevTailFP, 0, 0
	}
	defer f.Close()

	curFP, err := readHeaderFingerprint(f)
	if err != nil {
		cp := make([]truncatedStepRef, len(refs))
		copy(cp, refs)
		return cp, prevOffset, prevLineNo, prevFP, prevTailFP, 0, 0
	}
	preFi, err := f.Stat()
	if err != nil {
		cp := make([]truncatedStepRef, len(refs))
		copy(cp, refs)
		return cp, prevOffset, prevLineNo, prevFP, prevTailFP, 0, 0
	}

	type indexedRef struct {
		idx int
		ref truncatedStepRef
	}

	const maxFullStepBytes = 2 * 1024 * 1024 // 2 MiB per hydrated message safety cap

	scanFull := func(startOffset int64, startLineNo int, activeRefs []truncatedStepRef) ([]truncatedStepRef, int64, int) {
		if len(activeRefs) == 0 {
			return nil, startOffset, startLineNo
		}
		if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
			cp := make([]truncatedStepRef, len(activeRefs))
			copy(cp, activeRefs)
			return cp, startOffset, startLineNo
		}

		refsBySeq := make(map[int][]indexedRef, len(activeRefs))
		lineToSeq := make(map[int]int, len(activeRefs))
		maxLineBySeq := make(map[int]int, len(activeRefs))
		hydrated := make([]bool, len(activeRefs))
		for i, r := range activeRefs {
			refsBySeq[r.stepIndex] = append(refsBySeq[r.stepIndex], indexedRef{idx: i, ref: r})
			if r.lineNo > 0 {
				lineToSeq[r.lineNo] = r.stepIndex
			}
			if r.lineNo > maxLineBySeq[r.stepIndex] {
				maxLineBySeq[r.stepIndex] = r.lineNo
			}
		}

		reader := bufio.NewReaderSize(f, 64*1024)
		curOffset := startOffset
		curLineNo := startLineNo

		for len(refsBySeq) > 0 {
			frag, rerr := reader.ReadSlice('\n')
			if rerr != nil && !errors.Is(rerr, bufio.ErrBufferFull) && !errors.Is(rerr, io.EOF) {
				break
			}
			if len(frag) == 0 && errors.Is(rerr, io.EOF) {
				break
			}

			lineBytes := int64(len(frag))
			nextLine := curLineNo + 1

			seq, hasSeq := extractLeadingStepIndex(frag)
			_, wantBySeq := refsBySeq[seq]
			lineSeq, wantByLine := lineToSeq[nextLine]
			want := (hasSeq && wantBySeq) || (!hasSeq && wantByLine)

			if !want {
				for errors.Is(rerr, bufio.ErrBufferFull) {
					frag, rerr = reader.ReadSlice('\n')
					lineBytes += int64(len(frag))
				}
				if rerr == nil {
					curOffset += lineBytes
					curLineNo = nextLine
				}
				if errors.Is(rerr, io.EOF) {
					break
				}
				continue
			}

			var buf []byte
			tooLarge := false
			if len(frag) > maxFullStepBytes {
				tooLarge = true
			} else {
				buf = append(buf, frag...)
			}
			for errors.Is(rerr, bufio.ErrBufferFull) {
				frag, rerr = reader.ReadSlice('\n')
				lineBytes += int64(len(frag))
				if !tooLarge {
					if len(buf)+len(frag) > maxFullStepBytes {
						tooLarge = true
						buf = nil
					} else {
						buf = append(buf, frag...)
					}
				}
			}
			if rerr == nil {
				curOffset += lineBytes
				curLineNo = nextLine
			}
			if !tooLarge {
				trimmed := bytes.TrimSpace(buf)
				if len(trimmed) > 0 {
					var fullSt rawAgyStep
					if json.Unmarshal(trimmed, &fullSt) == nil {
						if matchedRefs, ok := refsBySeq[fullSt.StepIndex]; ok {
							for _, mr := range matchedRefs {
								ref := mr.ref
								if ref.itemIdx < 0 || ref.itemIdx >= len(items) {
									hydrated[mr.idx] = true
									continue
								}
								switch ref.kind {
								case "user":
									if txt, isSum := cleanUserInputContent(fullSt.Content); txt != "" {
										items[ref.itemIdx].Content = txt
										if isSum {
											items[ref.itemIdx].Role = "system"
										} else {
											items[ref.itemIdx].Role = "user"
										}
									}
								case "planner":
									if c := strings.TrimSpace(fullSt.Content); c != "" {
										items[ref.itemIdx].Content = c
									}
									if t := strings.TrimSpace(fullSt.Thinking); t != "" {
										items[ref.itemIdx].Thinking = truncateRunes(t, 1200)
									}
								case "subagent_sys":
									if ref.isSubagentMode {
										if body := extractInterAgentMessage(fullSt.Content); body != "" {
											items[ref.itemIdx].Content = body
										}
									}
								}
								hydrated[mr.idx] = true
							}
							if nextLine >= maxLineBySeq[fullSt.StepIndex] {
								delete(refsBySeq, fullSt.StepIndex)
							}
						}
					}
				}
			} else {
				targetSeq, hasTarget := seq, hasSeq
				if !hasTarget && wantByLine {
					targetSeq, hasTarget = lineSeq, true
				}
				if hasTarget {
					if matchedRefs, ok := refsBySeq[targetSeq]; ok {
						for _, mr := range matchedRefs {
							hydrated[mr.idx] = true
						}
					}
					if nextLine >= maxLineBySeq[targetSeq] {
						delete(refsBySeq, targetSeq)
					}
				}
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
		}

		var rem []truncatedStepRef
		for i, r := range activeRefs {
			if !hydrated[i] {
				if startOffset == 0 {
					r.fullScannedFromZero = true
				}
				rem = append(rem, r)
			}
		}
		return rem, curOffset, curLineNo
	}

	canResumeFull := prevOffset > 0 &&
		preFi.Size() >= prevOffset &&
		headerFingerprintMatches(prevFP, curFP) &&
		tailFingerprintMatchesAt(f, prevOffset, prevTailFP)
	if canResumeFull {
		unresolved, nextOffset, nextLineNo = scanFull(prevOffset, prevLineNo, refs)
		if len(unresolved) > 0 {
			var alreadyScanned []truncatedStepRef
			var needFallback []truncatedStepRef
			for _, r := range unresolved {
				if r.fullScannedFromZero {
					alreadyScanned = append(alreadyScanned, r)
				} else {
					needFallback = append(needFallback, r)
				}
			}
			if len(needFallback) > 0 {
				var fbOffset int64
				var fbLineNo int
				var fbRem []truncatedStepRef
				fbRem, fbOffset, fbLineNo = scanFull(0, 0, needFallback)
				if fbOffset > nextOffset {
					nextOffset = fbOffset
					nextLineNo = fbLineNo
				}
				unresolved = append(alreadyScanned, fbRem...)
			} else {
				unresolved = alreadyScanned
			}
		}
	} else {
		unresolved, nextOffset, nextLineNo = scanFull(0, 0, refs)
	}

	if nextOffset > 0 {
		nextFP, _ = readHeaderFingerprintUpTo(f, nextOffset)
		nextTailFP, _ = readTailFingerprintAt(f, nextOffset)
	} else {
		nextFP = curFP
	}
	if postFi, serr := f.Stat(); serr == nil {
		postSize = postFi.Size()
		postModNano = postFi.ModTime().UnixNano()
	} else {
		postSize = preFi.Size()
		postModNano = preFi.ModTime().UnixNano()
	}
	return unresolved, nextOffset, nextLineNo, nextFP, nextTailFP, postSize, postModNano
}

type rawAgyToolReq struct {
	Name string                 `json:"name"`
	Args map[string]interface{} `json:"args"`
}

var (
	userReqTagRe  = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	metaBlockRe   = regexp.MustCompile(`(?s)<(?:ADDITIONAL_METADATA|USER_SETTINGS_CHANGE)>.*?</(?:ADDITIONAL_METADATA|USER_SETTINGS_CHANGE)>`)
	ctxSummaryRe  = regexp.MustCompile(`(?s)<CONTEXT_SUMMARY>.*?</CONTEXT_SUMMARY>`)
	unquoteTrimRe = regexp.MustCompile(`^"(.*)"$`)
)

func cleanUserInputContent(raw string) (string, bool) {
	if m := userReqTagRe.FindStringSubmatch(raw); len(m) >= 2 {
		return strings.TrimSpace(m[1]), false
	}
	if strings.Contains(raw, "<CONTEXT_SUMMARY>") {
		cleaned := strings.TrimSpace(ctxSummaryRe.ReplaceAllString(raw, ""))
		if cleaned == "" {
			return "已自动压缩较早的上下文历史", true
		}
		return cleaned, false
	}
	cleaned := strings.TrimSpace(metaBlockRe.ReplaceAllString(raw, ""))
	return cleaned, false
}

func cleanArgString(v interface{}) string {
	s, ok := v.(string)
	if !ok {
		b, _ := json.Marshal(v)
		s = string(b)
	}
	// Transcript often double-encodes string args as "\"...\"".
	if unq, err := strconv.Unquote(s); err == nil {
		s = unq
	}
	return strings.TrimSpace(s)
}

func parseAskQuestionsFromToolCall(tc rawAgyToolReq) []AgyQuestion {
	if tc.Name != "ask_question" || len(tc.Args) == 0 {
		return nil
	}
	rawVal, ok := tc.Args["questions"]
	if !ok {
		return nil
	}
	var jsonBytes []byte
	switch v := rawVal.(type) {
	case string:
		s := strings.TrimSpace(v)
		if unq, err := strconv.Unquote(s); err == nil {
			s = unq
		}
		jsonBytes = []byte(s)
	default:
		jsonBytes, _ = json.Marshal(v)
	}
	var qs []AgyQuestion
	if err := json.Unmarshal(jsonBytes, &qs); err != nil {
		return nil
	}
	out := make([]AgyQuestion, 0, len(qs))
	for _, q := range qs {
		q.Question = strings.TrimSpace(q.Question)
		if q.Question == "" && len(q.Options) == 0 {
			continue
		}
		out = append(out, q)
	}
	return out
}

func findPendingQuestion(items []AgyChatItem) *AgyPendingQuestion {
	if len(items) == 0 {
		return nil
	}
	last := items[len(items)-1]
	if last.Role == "tool" && last.Status == "running" && len(last.Questions) > 0 {
		return &AgyPendingQuestion{
			Seq:       last.Seq,
			ID:        last.ID,
			Questions: last.Questions,
		}
	}
	return nil
}

func parsePlanStepsFromRaw(rawVal any) []AgyPlanStep {
	if rawVal == nil {
		return nil
	}
	var jsonBytes []byte
	switch v := rawVal.(type) {
	case string:
		s := strings.TrimSpace(v)
		if len(s) > 0 && s[0] == '"' {
			var unq string
			if json.Unmarshal([]byte(s), &unq) == nil {
				s = unq
			}
		}
		jsonBytes = []byte(strings.TrimSpace(s))
	default:
		jsonBytes, _ = json.Marshal(v)
	}
	if len(jsonBytes) == 0 || jsonBytes[0] != '[' {
		return nil
	}
	var rawSteps []struct {
		Title      string `json:"title"`
		Content    string `json:"content"`
		ActiveForm string `json:"activeForm"`
		Status     string `json:"status"`
	}
	if err := json.Unmarshal(jsonBytes, &rawSteps); err != nil {
		return nil
	}
	const maxPlanSteps = 20
	initCap := len(rawSteps)
	if initCap > maxPlanSteps {
		initCap = maxPlanSteps
	}
	out := make([]AgyPlanStep, 0, initCap)
	for _, rs := range rawSteps {
		title := strings.TrimSpace(rs.Title)
		if title == "" {
			title = strings.TrimSpace(rs.Content)
		}
		if title == "" {
			title = strings.TrimSpace(rs.ActiveForm)
		}
		if title == "" {
			continue
		}
		out = append(out, AgyPlanStep{
			Title:  truncateRunes(title, 140),
			Status: normalizePlanStepStatus(rs.Status),
		})
		if len(out) >= maxPlanSteps {
			break
		}
	}
	return out
}

func normalizePlanStepStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "done", "completed", "complete", "finished":
		return "done"
	case "in_progress", "running", "active":
		return "in_progress"
	case "skipped", "cancelled", "canceled":
		return "skipped"
	case "failed", "error":
		return "failed"
	default:
		return "pending"
	}
}

func parsePlanStepsFromToolCall(tc rawAgyToolReq) []AgyPlanStep {
	if len(tc.Args) == 0 {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(tc.Name)) {
	case "update_steps":
		return parsePlanStepsFromRaw(tc.Args["steps"])
	case "todowrite", "todo_write":
		return parsePlanStepsFromRaw(tc.Args["todos"])
	default:
		return nil
	}
}

func allPlanStepsTerminal(steps []AgyPlanStep) bool {
	if len(steps) == 0 {
		return true
	}
	for _, st := range steps {
		if st.Status != "done" && st.Status != "skipped" {
			return false
		}
	}
	return true
}

func clonePlanSteps(steps []AgyPlanStep) []AgyPlanStep {
	if len(steps) == 0 {
		return nil
	}
	out := make([]AgyPlanStep, len(steps))
	copy(out, steps)
	return out
}

const planStepsIdleStaleCutoff = 30 * time.Minute

// planStepsIdleStaleCutoffForTest overrides planStepsIdleStaleCutoff in tests (nanoseconds; 0 = default).
var planStepsIdleStaleCutoffForTest atomic.Int64

func effectivePlanStepsIdleStaleCutoff() time.Duration {
	if ns := planStepsIdleStaleCutoffForTest.Load(); ns > 0 {
		return time.Duration(ns)
	}
	return planStepsIdleStaleCutoff
}

func planStepsForClient(steps []AgyPlanStep, runState string) []AgyPlanStep {
	return planStepsForClientAt(steps, runState, time.Time{}, false, time.Now())
}

func planStepsForClientWithMeta(steps []AgyPlanStep, mainRunState string, updatedAt time.Time, hasPendingPrompt bool) []AgyPlanStep {
	return planStepsForClientAt(steps, mainRunState, updatedAt, hasPendingPrompt, time.Now())
}

func planStepsForClientAt(steps []AgyPlanStep, mainRunState string, updatedAt time.Time, hasPendingPrompt bool, now time.Time) []AgyPlanStep {
	if len(steps) == 0 {
		return []AgyPlanStep{}
	}
	if mainRunState != stateRunning {
		if allPlanStepsTerminal(steps) {
			return []AgyPlanStep{}
		}
		cutoff := effectivePlanStepsIdleStaleCutoff()
		if !hasPendingPrompt && !updatedAt.IsZero() && cutoff > 0 && now.Sub(updatedAt) >= cutoff {
			return []AgyPlanStep{}
		}
	}
	return clonePlanSteps(steps)
}

func derivePlanStepsFromItems(items []AgyChatItem) []AgyPlanStep {
	steps, _, _ := derivePlanStepsWithMetaFromItems(items, time.Time{})
	return steps
}

func derivePlanStepsWithMetaFromItems(items []AgyChatItem, fallbackTime time.Time) ([]AgyPlanStep, int, time.Time) {
	var latest []AgyPlanStep
	turnGap := 0
	var updatedAt time.Time
	clearLatest := func() {
		latest = nil
		turnGap = 0
		updatedAt = time.Time{}
	}
	for i, it := range items {
		switch it.Role {
		case "user":
			if len(latest) > 0 {
				if allPlanStepsTerminal(latest) {
					clearLatest()
				} else {
					turnGap++
					if turnGap >= 2 {
						clearLatest()
					}
				}
			}
		case "tool":
			for _, t := range it.Tools {
				if len(t.PlanSteps) > 0 {
					latest = clonePlanSteps(t.PlanSteps)
					turnGap = 0
					if ts, ok := parseRFC3339Flexible(it.CreatedAt); ok {
						updatedAt = ts
					} else {
						updatedAt = time.Time{}
					}
				}
			}
		case "assistant":
			if len(latest) > 0 && turnGap >= 1 && it.Status == "done" && strings.TrimSpace(it.Content) != "" {
				hasFollowupTool := false
				for j := i + 1; j < len(items); j++ {
					if items[j].Role == "user" {
						break
					}
					if items[j].Role == "tool" {
						hasFollowupTool = true
						break
					}
				}
				if !hasFollowupTool {
					clearLatest()
				}
			}
		}
	}
	if len(latest) == 0 {
		return nil, 0, time.Time{}
	}
	if updatedAt.IsZero() && !fallbackTime.IsZero() {
		updatedAt = fallbackTime
	}
	return latest, turnGap, updatedAt
}

func formatPlanStepsSummaryAndPreview(steps []AgyPlanStep) (string, string) {
	if len(steps) == 0 {
		return "", ""
	}
	done := 0
	activeTitle := ""
	lines := make([]string, 0, len(steps))
	for _, s := range steps {
		var icon string
		switch s.Status {
		case "done":
			done++
			icon = "✓"
		case "in_progress":
			icon = "●"
			if activeTitle == "" {
				activeTitle = s.Title
			}
		case "failed":
			icon = "✕"
		case "skipped":
			icon = "–"
		default:
			icon = "○"
		}
		lines = append(lines, icon+" "+s.Title)
	}
	summary := fmt.Sprintf("%d/%d steps", done, len(steps))
	if activeTitle != "" {
		summary += " · " + truncateRunes(activeTitle, 64)
	}
	return summary, truncateRunes(strings.Join(lines, "\n"), 900)
}

func summarizeToolCall(tc rawAgyToolReq) AgyChatTool {
	t := AgyChatTool{
		Name:   tc.Name,
		Status: "done",
	}
	if len(tc.Args) == 0 {
		return t
	}
	t.FilePaths = extractToolFilePaths(tc.Name, tc.Args, "")
	if steps := parsePlanStepsFromToolCall(tc); len(steps) > 0 {
		t.PlanSteps = steps
		t.Summary, t.ArgsPreview = formatPlanStepsSummaryAndPreview(steps)
		return t
	}
	if qs := parseAskQuestionsFromToolCall(tc); len(qs) > 0 {
		t.Summary = truncateRunes(qs[0].Question, 90)
		var lines []string
		for i, q := range qs {
			mode := "单选"
			if q.IsMultiSelect {
				mode = "多选"
			}
			lines = append(lines, fmt.Sprintf("%d. [%s] %s", i+1, mode, q.Question))
			for j, opt := range q.Options {
				lines = append(lines, fmt.Sprintf("   %d) %s", j+1, opt))
			}
		}
		t.ArgsPreview = truncateRunes(strings.Join(lines, "\n"), 900)
		return t
	}
	if tc.Name == "call_mcp_tool" {
		if srv := cleanArgString(tc.Args["ServerName"]); srv != "" {
			t.Name = "call " + srv
		}
		if tn := cleanArgString(tc.Args["ToolName"]); tn != "" {
			t.Summary = truncateRunes(tn, 90)
		}
	}
	// Pick a human-readable summary depending on tool name.
	if t.Summary == "" {
		for _, key := range []string{"toolSummary", "Path", "query", "CommandLine", "TaskId", "Action", "Description"} {
			if v, ok := tc.Args[key]; ok {
				s := cleanArgString(v)
				if s != "" {
					if key == "Path" {
						s = baseNameAnyOS(s)
					}
					t.Summary = truncateRunes(s, 90)
					break
				}
			}
		}
	}
	// Compact args preview.
	var parts []string
	for k, v := range tc.Args {
		s := cleanArgString(v)
		if s == "" {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s: %s", k, truncateRunes(s, 180)))
	}
	sort.Strings(parts)
	t.ArgsPreview = truncateRunes(strings.Join(parts, "\n"), 500)
	return t
}

func cleanToolOutput(raw string) string {
	// Strip leading Created At / Completed At boilerplate lines for readability.
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	start := 0
	for start < len(lines) && start < 4 {
		l := strings.TrimSpace(lines[start])
		if strings.HasPrefix(l, "Created At:") || strings.HasPrefix(l, "Completed At:") || l == "" {
			start++
			continue
		}
		break
	}
	body := strings.TrimSpace(strings.Join(lines[start:], "\n"))
	return truncateRunes(body, 1800)
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

type agyTranscriptParseState struct {
	items              []AgyChatItem
	planSteps          []AgyPlanStep
	planStepsTurnGap   int
	planStepsUpdatedAt time.Time
	lastSeq            int
	rawRunState        string
	pendingToolIdx     int
	pendingToolSlot    int
	firstStepSeen      bool
	isSubagentMode     bool
	lineNo             int
	byteOffset         int64
	headerFingerprint  fileHeaderFingerprint
}

func (s *agyTranscriptParseState) clearPlanSteps() {
	s.planSteps = nil
	s.planStepsTurnGap = 0
	s.planStepsUpdatedAt = time.Time{}
}

func newAgyTranscriptParseState() agyTranscriptParseState {
	return agyTranscriptParseState{
		rawRunState:    "idle",
		pendingToolIdx: -1,
	}
}

func applyAgyTranscriptStep(state *agyTranscriptParseState, st rawAgyStep, lineNo int) *truncatedStepRef {
	if !state.firstStepSeen {
		state.firstStepSeen = true
		if st.Type == "SYSTEM_MESSAGE" {
			state.isSubagentMode = true
		}
	}
	if st.StepIndex > state.lastSeq {
		state.lastSeq = st.StepIndex
	}

	errDetail := extractRawErrorMessage(st.Error)
	stStatusUp := strings.ToUpper(strings.TrimSpace(st.Status))
	switch {
	case st.Type == "ERROR_MESSAGE" || (st.Type != "GENERIC" && (stStatusUp == "ERROR" || stStatusUp == "FAILED" || errDetail != "")):
		errText := errDetail
		if errText == "" {
			errText = strings.TrimSpace(st.Content)
		}
		if errText == "" {
			errText = "执行出错"
		}
		role := "system"
		if st.Type == "PLANNER_RESPONSE" {
			role = "assistant"
		}
		state.items = append(state.items, AgyChatItem{
			Seq:       st.StepIndex,
			ID:        fmt.Sprintf("step-%d", st.StepIndex),
			Role:      role,
			Content:   errText,
			Thinking:  truncateRunes(st.Thinking, 1200),
			Status:    "error",
			CreatedAt: st.CreatedAt,
			Model:     st.Model,
		})
		state.pendingToolIdx = -1
		state.pendingToolSlot = 0
		state.rawRunState = "error"

	case st.Type == "USER_INPUT" && st.Source == "USER_EXPLICIT":
		text, isSummary := cleanUserInputContent(st.Content)
		isTrunc := stepHasTruncatedContent(st)
		if text == "" {
			if !isTrunc {
				return nil
			}
			text = strings.TrimSpace(st.Content)
			if text == "" {
				return nil
			}
		}
		role := "user"
		if isSummary {
			role = "system"
		}
		state.items = append(state.items, AgyChatItem{
			Seq:       st.StepIndex,
			ID:        fmt.Sprintf("step-%d", st.StepIndex),
			Role:      role,
			Content:   text,
			Status:    "done",
			CreatedAt: st.CreatedAt,
		})
		state.pendingToolIdx = -1
		state.pendingToolSlot = 0
		if !isSummary {
			state.rawRunState = "running"
			if len(state.planSteps) > 0 {
				if allPlanStepsTerminal(state.planSteps) {
					state.clearPlanSteps()
				} else {
					state.planStepsTurnGap++
					if state.planStepsTurnGap >= 2 {
						state.clearPlanSteps()
					}
				}
			}
		}
		if isTrunc {
			return &truncatedStepRef{
				itemIdx:   len(state.items) - 1,
				stepIndex: st.StepIndex,
				lineNo:    lineNo,
				kind:      "user",
			}
		}

	case st.Type == "PLANNER_RESPONSE":
		status := "done"
		if stStatusUp == "RUNNING" || stStatusUp == "CORTEX_STEP_STATUS_RUNNING" {
			status = "running"
		}
		if len(st.ToolCalls) > 0 {
			tools := make([]AgyChatTool, 0, len(st.ToolCalls))
			var askQs []AgyQuestion
			for _, tc := range st.ToolCalls {
				t := summarizeToolCall(tc)
				t.Status = "running"
				tools = append(tools, t)
				if len(t.PlanSteps) > 0 {
					state.planSteps = clonePlanSteps(t.PlanSteps)
					state.planStepsTurnGap = 0
					if ts, ok := parseRFC3339Flexible(st.CreatedAt); ok {
						state.planStepsUpdatedAt = ts
					} else {
						state.planStepsUpdatedAt = time.Time{}
					}
				}
				if qs := parseAskQuestionsFromToolCall(tc); len(qs) > 0 {
					askQs = append(askQs, qs...)
				}
			}
			state.items = append(state.items, AgyChatItem{
				Seq:       st.StepIndex,
				ID:        fmt.Sprintf("step-%d", st.StepIndex),
				Role:      "tool",
				Content:   strings.TrimSpace(st.Content),
				Thinking:  truncateRunes(st.Thinking, 1200),
				Status:    "running",
				CreatedAt: st.CreatedAt,
				Model:     st.Model,
				Tools:     tools,
				Questions: askQs,
			})
			state.pendingToolIdx = len(state.items) - 1
			state.pendingToolSlot = 0
			state.rawRunState = "running"
			if stepHasTruncatedContent(st) {
				return &truncatedStepRef{
					itemIdx:   len(state.items) - 1,
					stepIndex: st.StepIndex,
					lineNo:    lineNo,
					kind:      "planner",
				}
			}
		} else if strings.TrimSpace(st.Content) != "" {
			state.items = append(state.items, AgyChatItem{
				Seq:       st.StepIndex,
				ID:        fmt.Sprintf("step-%d", st.StepIndex),
				Role:      "assistant",
				Content:   strings.TrimSpace(st.Content),
				Thinking:  truncateRunes(st.Thinking, 1200),
				Status:    status,
				CreatedAt: st.CreatedAt,
				Model:     st.Model,
			})
			state.pendingToolIdx = -1
			state.pendingToolSlot = 0
			if status == "running" {
				state.rawRunState = "running"
			} else {
				state.rawRunState = "idle"
				if len(state.planSteps) > 0 && state.planStepsTurnGap >= 1 {
					state.clearPlanSteps()
				}
			}
			if stepHasTruncatedContent(st) {
				return &truncatedStepRef{
					itemIdx:   len(state.items) - 1,
					stepIndex: st.StepIndex,
					lineNo:    lineNo,
					kind:      "planner",
				}
			}
		} else if strings.TrimSpace(st.Thinking) != "" || status == "running" {
			state.rawRunState = "running"
		}

	case st.Type == "SYSTEM_MESSAGE":
		// Inside a subagent transcript, render inter-agent [Message] prompts from the parent as user items.
		var truncRef *truncatedStepRef
		if state.isSubagentMode {
			if body := extractInterAgentMessage(st.Content); body != "" {
				state.items = append(state.items, AgyChatItem{
					Seq:       st.StepIndex,
					ID:        fmt.Sprintf("step-%d", st.StepIndex),
					Role:      "user",
					Content:   body,
					Status:    "done",
					CreatedAt: st.CreatedAt,
				})
				if stepHasTruncatedContent(st) {
					truncRef = &truncatedStepRef{
						itemIdx:        len(state.items) - 1,
						stepIndex:      st.StepIndex,
						lineNo:         lineNo,
						kind:           "subagent_sys",
						isSubagentMode: true,
					}
				}
				state.pendingToolIdx = -1
				state.pendingToolSlot = 0
				if len(state.planSteps) > 0 && allPlanStepsTerminal(state.planSteps) {
					state.clearPlanSteps()
				}
			}
		}
		// Subagent / background task / timer wakeup starts a fresh thinking turn.
		state.rawRunState = "running"
		return truncRef

	case st.Type == "GENERIC" && st.Source == "MODEL":
		// Fold tool output into the preceding tool card.
		if state.pendingToolIdx >= 0 && state.pendingToolIdx < len(state.items) {
			card := &state.items[state.pendingToolIdx]
			slot := state.pendingToolSlot
			if slot >= len(card.Tools) {
				slot = len(card.Tools) - 1
			}
			if slot >= 0 {
				t := &card.Tools[slot]
				t.OutputPreview = cleanToolOutput(st.Content)
				t.ExitCode = st.ExitCode
				if strings.EqualFold(st.Status, "RUNNING") {
					t.Status = "running"
				} else if st.ExitCode != nil && *st.ExitCode != 0 {
					t.Status = "error"
				} else {
					t.Status = "done"
				}
				state.pendingToolSlot++
			}
			// Recompute overall card status.
			anyRunning := false
			anyError := false
			for _, t := range card.Tools {
				if t.Status == "running" {
					anyRunning = true
				}
				if t.Status == "error" {
					anyError = true
				}
			}
			switch {
			case anyRunning:
				card.Status = "running"
			case anyError:
				card.Status = "error"
			default:
				card.Status = "done"
			}
		}
		state.rawRunState = "running"
	}
	return nil
}

func scanAgyTranscriptFromReader(r *bufio.Reader, state *agyTranscriptParseState, allowEOFWithoutLF bool) ([]truncatedStepRef, error) {
	var truncatedRefs []truncatedStepRef
	for {
		line, rawBytes, hasNewline, tooLong, err := readBoundedLine(r, maxAgyTranscriptLineBytes)
		if err != nil && !errors.Is(err, io.EOF) {
			return truncatedRefs, err
		}
		if rawBytes == 0 && errors.Is(err, io.EOF) {
			break
		}
		if hasNewline {
			state.byteOffset += rawBytes
			state.lineNo++
			if !tooLong {
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 {
					var st rawAgyStep
					if json.Unmarshal(trimmed, &st) == nil {
						if ref := applyAgyTranscriptStep(state, st, state.lineNo); ref != nil {
							truncatedRefs = append(truncatedRefs, *ref)
						}
					}
				}
			}
			continue
		}
		// Trailing bytes without '\n' at EOF: NEVER advance committed byteOffset or lineNo.
		if allowEOFWithoutLF && !tooLong {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var st rawAgyStep
				if json.Unmarshal(trimmed, &st) == nil {
					if ref := applyAgyTranscriptStep(state, st, state.lineNo+1); ref != nil {
						truncatedRefs = append(truncatedRefs, *ref)
					}
				}
			}
		}
		break
	}
	return truncatedRefs, nil
}

func sanitizeVoiceDirectiveItemInPlace(it *AgyChatItem) {
	if it == nil || it.Role != "user" || it.Content == "" {
		return
	}
	if clean, ok := stripLeadingVoiceDirective(it.Content); ok {
		if clean != "" && !strings.HasPrefix(clean, "🎙️") {
			it.Content = "🎙️ " + clean
		} else {
			it.Content = clean
		}
	}
}

// parseAgyTranscript reads transcript.jsonl and returns normalized chat items, runState, and lastSeq.
func parseAgyTranscript(convID string, limit int) ([]AgyChatItem, string, int, error) {
	path := agyTranscriptPath(convID)
	f, err := os.Open(path)
	if err != nil {
		return nil, "idle", 0, err
	}
	defer f.Close()

	state := newAgyTranscriptParseState()
	reader := bufio.NewReaderSize(f, 64*1024)
	truncatedRefs, err := scanAgyTranscriptFromReader(reader, &state, true)
	if err != nil {
		return state.items, state.rawRunState, state.lastSeq, err
	}

	if len(truncatedRefs) > 0 {
		hydrateTruncatedStepsFromFull(agyFullTranscriptPath(convID), state.items, truncatedRefs, nil)
	}

	runState := state.rawRunState
	// Allow longer silence (up to 10 min) when a tool call is still active (e.g. remote builds);
	// otherwise mark stale running sessions idle after 5 minutes of inactivity.
	if info, err := os.Stat(path); err == nil {
		runState = applyTranscriptIdleCutoff(runState, info.ModTime(), hasActiveRunningTool(state.items))
	}

	items := state.items
	if limit > 0 && len(items) > limit {
		items = items[len(items)-limit:]
	}
	return items, runState, state.lastSeq, nil
}

func parseAgyTranscriptIncremental(
	convID, prov, tp, fullPath string,
	prev cachedTranscript,
	hasPrev bool,
) (cachedTranscript, AgyConversationSummary, error) {
	f, err := os.Open(tp)
	if err != nil {
		return cachedTranscript{}, AgyConversationSummary{}, err
	}
	defer f.Close()

	curFP, err := readHeaderFingerprint(f)
	if err != nil {
		return cachedTranscript{}, AgyConversationSummary{}, err
	}
	preFi, err := f.Stat()
	if err != nil {
		return cachedTranscript{}, AgyConversationSummary{}, err
	}

	var curFullSize, curFullModNano int64
	if fullPath != "" {
		if ffi, ferr := os.Stat(fullPath); ferr == nil {
			curFullSize = ffi.Size()
			curFullModNano = ffi.ModTime().UnixNano()
		}
	}

	canResume := hasPrev &&
		prev.byteOffset > 0 &&
		preFi.Size() >= prev.byteOffset &&
		headerFingerprintMatches(prev.headerFingerprint, curFP) &&
		tailFingerprintMatchesAt(f, prev.byteOffset, prev.tailFingerprint)

	// If transcript_full.jsonl was truncated or its header/boundary was rewritten after we previously
	// hydrated items from it, fall back to a full re-parse so hydrated content stays accurate.
	if canResume && prev.hadHydratedItems && fullPath != "" {
		if curFullSize < prev.fullByteOffset || curFullSize < prev.fullSize {
			canResume = false
		} else if curFullSize > 0 && prev.fullHeaderFingerprint.n > 0 {
			if ff, ferr := os.Open(fullPath); ferr == nil {
				fullFP, fperr := readHeaderFingerprint(ff)
				tailOK := prev.fullByteOffset == 0 || tailFingerprintMatchesAt(ff, prev.fullByteOffset, prev.fullTailFingerprint)
				_ = ff.Close()
				if fperr != nil || !headerFingerprintMatches(prev.fullHeaderFingerprint, fullFP) || !tailOK {
					canResume = false
				}
			}
		}
	}

	var state agyTranscriptParseState
	var prevItemLen int
	var refsToHydrate []truncatedStepRef
	var prevFullOffset int64
	var prevFullLineNo int
	var prevFullFP fileHeaderFingerprint
	var prevFullTailFP fileTailFingerprint
	var hadHydrated bool
	incremental := false

	if canResume {
		incremental = true
		state = agyTranscriptParseState{
			planSteps:          clonePlanSteps(prev.planSteps),
			planStepsTurnGap:   prev.planStepsTurnGap,
			planStepsUpdatedAt: prev.planStepsUpdatedAt,
			lastSeq:            prev.lastSeq,
			rawRunState:        prev.rawRunState,
			pendingToolIdx:     prev.pendingToolIdx,
			pendingToolSlot:    prev.pendingToolSlot,
			firstStepSeen:      prev.firstStepSeen,
			isSubagentMode:     prev.isSubagentMode,
			lineNo:             prev.lineNo,
			byteOffset:         prev.byteOffset,
			headerFingerprint:  prev.headerFingerprint,
		}
		if state.rawRunState == "" {
			state.rawRunState = "idle"
		}
		prevFullOffset = prev.fullByteOffset
		prevFullLineNo = prev.fullLineNo
		prevFullFP = prev.fullHeaderFingerprint
		prevFullTailFP = prev.fullTailFingerprint
		hadHydrated = prev.hadHydratedItems

		// Fast path: transcript.jsonl itself did not grow past byteOffset AND there are no
		// pending truncated refs (e.g. only mtime or unrelated transcript_full.jsonl tail grew).
		if preFi.Size() == prev.byteOffset && len(prev.pendingTruncatedRefs) == 0 {
			state.items = prev.items
			if onAgyTranscriptParsedForTest != nil {
				onAgyTranscriptParsedForTest(convID, true)
			}
			postFi, serr := f.Stat()
			if serr != nil {
				postFi = preFi
			}
			storedSize := state.byteOffset
			storedModNano := preFi.ModTime().UnixNano()
			if postFi.Size() == state.byteOffset {
				storedModNano = postFi.ModTime().UnixNano()
			}
			modTime := postFi.ModTime()
			runningTool := hasActiveRunningTool(state.items)
			effectiveRun := applyTranscriptIdleCutoff(state.rawRunState, modTime, runningTool)
			richRunState, stateReason, reviewTargetSeq := deriveRichRunStateDetail(state.items, effectiveRun, modTime)
			reviewKind := reviewKindFromTranscript(richRunState, stateReason)
			title, preview := deriveTitleAndPreview(convID, state.items)
			planTurnGap := state.planStepsTurnGap
			planUpdatedAt := state.planStepsUpdatedAt
			if len(state.planSteps) == 0 {
				planTurnGap = 0
				planUpdatedAt = time.Time{}
			} else if planUpdatedAt.IsZero() {
				planUpdatedAt = modTime
			}
			entry := cachedTranscript{
				size:                  storedSize,
				modNano:               storedModNano,
				fullSize:              curFullSize,
				fullModNano:           curFullModNano,
				hasRunningTool:        runningTool,
				items:                 state.items,
				planSteps:             clonePlanSteps(state.planSteps),
				planStepsTurnGap:      planTurnGap,
				planStepsUpdatedAt:    planUpdatedAt,
				runState:              richRunState,
				rawRunState:           state.rawRunState,
				stateReason:           stateReason,
				stateSeq:              state.lastSeq,
				reviewTargetSeq:       reviewTargetSeq,
				lastSeq:               state.lastSeq,
				title:                 title,
				byteOffset:            state.byteOffset,
				lineNo:                state.lineNo,
				headerFingerprint:     prev.headerFingerprint,
				tailFingerprint:       prev.tailFingerprint,
				pendingToolIdx:        state.pendingToolIdx,
				pendingToolSlot:       state.pendingToolSlot,
				isSubagentMode:        state.isSubagentMode,
				firstStepSeen:         state.firstStepSeen,
				fullByteOffset:        prevFullOffset,
				fullLineNo:            prevFullLineNo,
				fullHeaderFingerprint: prevFullFP,
				fullTailFingerprint:   prevFullTailFP,
				hadHydratedItems:      hadHydrated,
			}
			summary := AgyConversationSummary{
				ConversationID:  convID,
				Provider:        prov,
				Title:           title,
				Preview:         preview,
				UpdatedAt:       modTime.UTC().Format(time.RFC3339),
				MessageCount:    len(state.items),
				RunState:        richRunState,
				StateReason:     stateReason,
				StateSeq:        state.lastSeq,
				ReviewKind:      reviewKind,
				ReviewTargetSeq: reviewTargetSeq,
			}
			return entry, summary, nil
		}

		// Clone outer items slice (and active pending tool card's Tools slice) so previously
		// published cachedTranscript snapshots remain 100% immutable for concurrent readers.
		state.items = make([]AgyChatItem, len(prev.items), len(prev.items)+16)
		copy(state.items, prev.items)
		if state.pendingToolIdx >= 0 && state.pendingToolIdx < len(state.items) && len(state.items[state.pendingToolIdx].Tools) > 0 {
			toolsCopy := make([]AgyChatTool, len(state.items[state.pendingToolIdx].Tools))
			copy(toolsCopy, state.items[state.pendingToolIdx].Tools)
			state.items[state.pendingToolIdx].Tools = toolsCopy
		}
		prevItemLen = len(state.items)
		if len(prev.pendingTruncatedRefs) > 0 {
			refsToHydrate = append(refsToHydrate, prev.pendingTruncatedRefs...)
		}

		if preFi.Size() > prev.byteOffset {
			if _, err := f.Seek(prev.byteOffset, io.SeekStart); err != nil {
				return cachedTranscript{}, AgyConversationSummary{}, err
			}
			reader := bufio.NewReaderSize(f, 64*1024)
			newRefs, serr := scanAgyTranscriptFromReader(reader, &state, false)
			if serr != nil {
				return cachedTranscript{}, AgyConversationSummary{}, serr
			}
			if len(newRefs) > 0 {
				refsToHydrate = append(refsToHydrate, newRefs...)
			}
		}
	} else {
		state = newAgyTranscriptParseState()
		state.headerFingerprint = curFP
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return cachedTranscript{}, AgyConversationSummary{}, err
		}
		reader := bufio.NewReaderSize(f, 64*1024)
		newRefs, serr := scanAgyTranscriptFromReader(reader, &state, false)
		if serr != nil {
			return cachedTranscript{}, AgyConversationSummary{}, serr
		}
		refsToHydrate = newRefs
	}

	if onAgyTranscriptParsedForTest != nil {
		onAgyTranscriptParsedForTest(convID, incremental)
	}

	var pendingRefs []truncatedStepRef
	nextFullOffset := prevFullOffset
	nextFullLineNo := prevFullLineNo
	nextFullFP := prevFullFP
	nextFullTailFP := prevFullTailFP
	storedFullSize := curFullSize
	storedFullModNano := curFullModNano

	if len(refsToHydrate) > 0 && fullPath != "" {
		var postFullSize, postFullModNano int64
		pendingRefs, nextFullOffset, nextFullLineNo, nextFullFP, nextFullTailFP, postFullSize, postFullModNano =
			hydrateTruncatedStepsIncremental(fullPath, state.items, refsToHydrate, prevFullOffset, prevFullLineNo, prevFullFP, prevFullTailFP)
		if len(pendingRefs) < len(refsToHydrate) {
			hadHydrated = true
		}
		if postFullSize > 0 || postFullModNano > 0 {
			storedFullSize = postFullSize
			storedFullModNano = postFullModNano
		}
	}

	// Sanitize voice directives on newly appended items and any newly hydrated user items.
	for i := prevItemLen; i < len(state.items); i++ {
		sanitizeVoiceDirectiveItemInPlace(&state.items[i])
	}
	for _, ref := range refsToHydrate {
		if ref.kind == "user" && ref.itemIdx >= 0 && ref.itemIdx < prevItemLen && ref.itemIdx < len(state.items) {
			sanitizeVoiceDirectiveItemInPlace(&state.items[ref.itemIdx])
		}
	}

	postFi, serr := f.Stat()
	if serr != nil {
		postFi = preFi
	}
	storedSize := state.byteOffset
	storedModNano := preFi.ModTime().UnixNano()
	if postFi.Size() == state.byteOffset {
		storedModNano = postFi.ModTime().UnixNano()
	}
	modTime := postFi.ModTime()

	var committedHeadFP fileHeaderFingerprint
	var committedTailFP fileTailFingerprint
	if state.byteOffset > 0 {
		committedHeadFP, _ = readHeaderFingerprintUpTo(f, state.byteOffset)
		committedTailFP, _ = readTailFingerprintAt(f, state.byteOffset)
	}

	runningTool := hasActiveRunningTool(state.items)
	effectiveRun := applyTranscriptIdleCutoff(state.rawRunState, modTime, runningTool)
	richRunState, stateReason, reviewTargetSeq := deriveRichRunStateDetail(state.items, effectiveRun, modTime)
	reviewKind := reviewKindFromTranscript(richRunState, stateReason)
	title, preview := deriveTitleAndPreview(convID, state.items)
	planTurnGap := state.planStepsTurnGap
	planUpdatedAt := state.planStepsUpdatedAt
	if len(state.planSteps) == 0 {
		planTurnGap = 0
		planUpdatedAt = time.Time{}
	} else if planUpdatedAt.IsZero() {
		planUpdatedAt = modTime
	}

	entry := cachedTranscript{
		size:                  storedSize,
		modNano:               storedModNano,
		fullSize:              storedFullSize,
		fullModNano:           storedFullModNano,
		hasRunningTool:        runningTool,
		items:                 state.items,
		planSteps:             clonePlanSteps(state.planSteps),
		planStepsTurnGap:      planTurnGap,
		planStepsUpdatedAt:    planUpdatedAt,
		runState:              richRunState,
		rawRunState:           state.rawRunState,
		stateReason:           stateReason,
		stateSeq:              state.lastSeq,
		reviewTargetSeq:       reviewTargetSeq,
		lastSeq:               state.lastSeq,
		title:                 title,
		byteOffset:            state.byteOffset,
		lineNo:                state.lineNo,
		headerFingerprint:     committedHeadFP,
		tailFingerprint:       committedTailFP,
		pendingToolIdx:        state.pendingToolIdx,
		pendingToolSlot:       state.pendingToolSlot,
		isSubagentMode:        state.isSubagentMode,
		firstStepSeen:         state.firstStepSeen,
		fullByteOffset:        nextFullOffset,
		fullLineNo:            nextFullLineNo,
		fullHeaderFingerprint: nextFullFP,
		fullTailFingerprint:   nextFullTailFP,
		pendingTruncatedRefs:  pendingRefs,
		hadHydratedItems:      hadHydrated,
	}
	summary := AgyConversationSummary{
		ConversationID:  convID,
		Provider:        prov,
		Title:           title,
		Preview:         preview,
		UpdatedAt:       modTime.UTC().Format(time.RFC3339),
		MessageCount:    len(state.items),
		RunState:        richRunState,
		StateReason:     stateReason,
		StateSeq:        state.lastSeq,
		ReviewKind:      reviewKind,
		ReviewTargetSeq: reviewTargetSeq,
	}
	return entry, summary, nil
}

func sliceChatItems(all []AgyChatItem, beforeSeq int, limit int) ([]AgyChatItem, bool) {
	if limit <= 0 {
		limit = 25
	}
	end := len(all)
	if beforeSeq > 0 {
		end = 0
		for end < len(all) && all[end].Seq < beforeSeq {
			end++
		}
	}
	start := end - limit
	if start < 0 {
		start = 0
	}
	hasMore := start > 0
	if start >= end {
		return []AgyChatItem{}, hasMore
	}
	out := make([]AgyChatItem, end-start)
	copy(out, all[start:end])
	return out, hasMore
}

// sliceChatItemsAfterAnchor validates an incremental (after_seq, after_id) anchor strictly
// against visible items[] (never hidden-step lastSeq). AStudio sessions, missing/mismatched
// anchors, or deltas exceeding limit fail closed with fullResetRequired=true and return a
// fresh tail window so the client can atomically replace its local snapshot in one round-trip.
func sliceChatItemsAfterAnchor(all []AgyChatItem, provider string, afterSeq int, afterID string, limit int) ([]AgyChatItem, bool, bool, bool) {
	if limit <= 0 {
		limit = 40
	} else if limit > 200 {
		limit = 200
	}
	fallback := func() ([]AgyChatItem, bool, bool, bool) {
		tail, hasMore := sliceChatItems(all, 0, limit)
		return tail, hasMore, false, true
	}
	if provider == providerAStudio || afterSeq < 0 || strings.TrimSpace(afterID) == "" {
		return fallback()
	}
	anchorIdx := -1
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Seq == afterSeq && all[i].ID == afterID {
			anchorIdx = i
			break
		}
	}
	if anchorIdx < 0 {
		return fallback()
	}
	delta := all[anchorIdx+1:]
	if len(delta) > limit {
		return fallback()
	}
	out := make([]AgyChatItem, len(delta))
	copy(out, delta)
	return out, false, true, false
}

func deriveTitleAndPreview(convID string, items []AgyChatItem) (string, string) {
	title := convID[:minInt(8, len(convID))]
	for i, it := range items {
		if it.Role == "user" && it.Content != "" {
			if rtTitle, ok := deriveRoundtableTitleForItem(items, i); ok {
				title = rtTitle
				break
			}
			clean, _ := stripLeadingVoiceDirective(it.Content)
			clean = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.ReplaceAll(clean, "\n", " ")), "🎙️"))
			if clean != "" {
				title = truncateRunes(clean, 44)
				break
			}
		}
	}
	preview := ""
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if (it.Role == "assistant" || it.Role == "user") && it.Content != "" {
			if rtPreview, ok := deriveRoundtablePreviewForItem(items, i); ok {
				preview = rtPreview
				break
			}
			prefix := ""
			body := it.Content
			if it.Role == "user" {
				if stripped, ok := stripLeadingVoiceDirective(body); ok {
					body = stripped
					prefix = "我: 🎙️ "
				} else {
					prefix = "我: "
				}
			}
			body = strings.TrimSpace(strings.ReplaceAll(body, "\n", " "))
			if prefix == "我: 🎙️ " && strings.HasPrefix(body, "🎙️") {
				body = strings.TrimSpace(strings.TrimPrefix(body, "🎙️"))
			}
			if body == "" {
				continue
			}
			preview = truncateRunes(prefix+body, 72)
			break
		}
		if it.Role == "tool" && len(it.Tools) > 0 {
			preview = "正在执行: " + it.Tools[len(it.Tools)-1].Name
			break
		}
	}
	return title, preview
}

func (m *agyManager) getParsedTranscript(convID string) (cachedTranscript, error) {
	if prov, rawID := splitConvID(convID); prov == providerAStudio && m.astudio != nil {
		ct, _, _, err := m.astudio.GetTranscript(rawID)
		if err == nil && len(ct.items) > 0 {
			ct.items = sanitizeVoiceDirectiveItems(ct.items)
		}
		return ct, err
	}
	prov, tp := resolveSessionPath(convID)
	if tp == "" {
		return cachedTranscript{}, os.ErrNotExist
	}
	fi, err := os.Stat(tp)
	if err != nil {
		return cachedTranscript{}, err
	}
	size := fi.Size()
	modNano := fi.ModTime().UnixNano()
	var fullPath string
	var fullSize, fullModNano int64
	if isAgyFamilyProvider(prov) {
		_, rawID := splitConvID(convID)
		fullPath = agyFullTranscriptPathForProvider(prov, rawID)
		if ffi, ferr := os.Stat(fullPath); ferr == nil {
			fullSize = ffi.Size()
			fullModNano = ffi.ModTime().UnixNano()
		}
	}

	m.mu.RLock()
	if c, ok := m.transcriptCache[convID]; ok &&
		c.size == size && c.modNano == modNano &&
		c.fullSize == fullSize && c.fullModNano == fullModNano {
		if c.accessedUnixNano != nil {
			c.accessedUnixNano.Store(nextMonotonicUnixNano(&m.transcriptLRUClock))
		}
		c.runState, c.stateReason = applyRichStateCutoff(c.runState, c.stateReason, fi.ModTime(), c.hasRunningTool)
		if c.runState != stateNeedsReview {
			c.reviewTargetSeq = 0
		}
		m.mu.RUnlock()
		return c, nil
	}
	m.mu.RUnlock()

	return m.transcriptSF.Do(convID, func() (cachedTranscript, error) {
		curFi, serr := os.Stat(tp)
		if serr != nil {
			return cachedTranscript{}, serr
		}
		curSize := curFi.Size()
		curModNano := curFi.ModTime().UnixNano()
		var curFullSize, curFullModNano int64
		if fullPath != "" {
			if ffi, ferr := os.Stat(fullPath); ferr == nil {
				curFullSize = ffi.Size()
				curFullModNano = ffi.ModTime().UnixNano()
			}
		}

		m.mu.RLock()
		prev, hasPrev := m.transcriptCache[convID]
		if hasPrev &&
			prev.size == curSize && prev.modNano == curModNano &&
			prev.fullSize == curFullSize && prev.fullModNano == curFullModNano {
			if prev.accessedUnixNano != nil {
				prev.accessedUnixNano.Store(nextMonotonicUnixNano(&m.transcriptLRUClock))
			}
			prev.runState, prev.stateReason = applyRichStateCutoff(prev.runState, prev.stateReason, curFi.ModTime(), prev.hasRunningTool)
			if prev.runState != stateNeedsReview {
				prev.reviewTargetSeq = 0
			}
			m.mu.RUnlock()
			return prev, nil
		}
		m.mu.RUnlock()

		var entry cachedTranscript
		var meta cachedMeta
		if isAgyFamilyProvider(prov) {
			var summary AgyConversationSummary
			var perr error
			entry, summary, perr = parseAgyTranscriptIncremental(convID, prov, tp, fullPath, prev, hasPrev)
			if perr != nil {
				return cachedTranscript{}, perr
			}
			meta = cachedMeta{
				size:           entry.size,
				modNano:        entry.modNano,
				hasRunningTool: entry.hasRunningTool,
				summary:        summary,
			}
		} else {
			items, runState, lastSeq, perr := parseTranscriptByConvID(convID, 0)
			if perr != nil {
				return cachedTranscript{}, perr
			}
			runningTool := hasActiveRunningTool(items)
			runState = applyTranscriptIdleCutoff(runState, curFi.ModTime(), runningTool)
			richRunState, stateReason, reviewTargetSeq := deriveRichRunStateDetail(items, runState, curFi.ModTime())
			reviewKind := reviewKindFromTranscript(richRunState, stateReason)
			title, preview := deriveTitleAndPreview(convID, items)
			planSteps, planStepsTurnGap, planStepsUpdatedAt := derivePlanStepsWithMetaFromItems(items, curFi.ModTime())
			entry = cachedTranscript{
				size:               curSize,
				modNano:            curModNano,
				fullSize:           curFullSize,
				fullModNano:        curFullModNano,
				hasRunningTool:     runningTool,
				items:              items,
				planSteps:          planSteps,
				planStepsTurnGap:   planStepsTurnGap,
				planStepsUpdatedAt: planStepsUpdatedAt,
				runState:           richRunState,
				rawRunState:        runState,
				stateReason:        stateReason,
				stateSeq:           lastSeq,
				reviewTargetSeq:    reviewTargetSeq,
				lastSeq:            lastSeq,
				title:              title,
			}
			meta = cachedMeta{
				size:           curSize,
				modNano:        curModNano,
				hasRunningTool: runningTool,
				summary: AgyConversationSummary{
					ConversationID:  convID,
					Provider:        prov,
					Title:           title,
					Preview:         preview,
					UpdatedAt:       curFi.ModTime().UTC().Format(time.RFC3339),
					MessageCount:    len(items),
					RunState:        richRunState,
					StateReason:     stateReason,
					StateSeq:        lastSeq,
					ReviewKind:      reviewKind,
					ReviewTargetSeq: reviewTargetSeq,
				},
			}
		}

		accNano := nextMonotonicUnixNano(&m.transcriptLRUClock)
		accAtom := new(atomic.Int64)
		accAtom.Store(accNano)
		entry.accessed = time.Unix(0, accNano)
		entry.accessedUnixNano = accAtom

		m.mu.Lock()
		if m.transcriptCache == nil {
			m.transcriptCache = make(map[string]cachedTranscript)
		}
		if m.metaCache == nil {
			m.metaCache = make(map[string]cachedMeta)
		}
		m.transcriptCache[convID] = entry
		m.metaCache[convID] = meta
		for len(m.transcriptCache) > maxTranscriptCacheEntries {
			var oldestKey string
			var oldestNano int64
			for k, v := range m.transcriptCache {
				if k == convID {
					continue
				}
				ts := v.effectiveAccessedNano()
				if oldestKey == "" || ts < oldestNano {
					oldestKey = k
					oldestNano = ts
				}
			}
			if oldestKey == "" {
				break
			}
			delete(m.transcriptCache, oldestKey)
		}
		m.mu.Unlock()
		return entry, nil
	})
}

func (m *agyManager) summarizeConversationMetaCached(convID string, fi os.FileInfo) AgyConversationSummary {
	size := fi.Size()
	modNano := fi.ModTime().UnixNano()

	m.mu.RLock()
	if c, ok := m.metaCache[convID]; ok && c.size == size && c.modNano == modNano {
		s := c.summary
		s.RunState, s.StateReason = applyRichStateCutoff(s.RunState, s.StateReason, fi.ModTime(), c.hasRunningTool)
		if s.RunState != stateNeedsReview {
			s.ReviewKind = ""
			s.ReviewTargetSeq = 0
		}
		m.mu.RUnlock()
		return s
	}
	m.mu.RUnlock()

	s, runningTool := summarizeConversationMetaFastWithToolState(convID, fi)
	m.mu.Lock()
	if len(m.metaCache) > 256 {
		m.metaCache = make(map[string]cachedMeta)
	}
	m.metaCache[convID] = cachedMeta{size: size, modNano: modNano, hasRunningTool: runningTool, summary: s}
	m.mu.Unlock()
	return s
}

var (
	convCreatedCacheMu sync.RWMutex
	convCreatedCache   = make(map[string]time.Time)
	firstTimestampRe   = regexp.MustCompile(`"(?:created_at|timestamp)"\s*:\s*"([^"]+)"`)
)

// verifyLiveAgentProcess verifies that a previously recorded AgentPID is still alive, was not
// recycled by the OS after the binding was recorded, and (when its command line/name is readable)
// still matches an interactive agent CLI of the expected provider. It returns the verified
// provider, process start time, and command line so callers avoid duplicate OS lookups.
func verifyLiveAgentProcess(pid uint32, expectedProvider string, expectedAgentStart, recordedAt time.Time) (string, time.Time, string, bool) {
	if pid == 0 || !isProcessAlive(pid) {
		return "", time.Time{}, "", false
	}
	st := queryProcessStartTime(pid)
	if !st.IsZero() {
		if !expectedAgentStart.IsZero() {
			if !sameSessionStart(expectedAgentStart, st) {
				return "", time.Time{}, "", false
			}
		} else if !recordedAt.IsZero() && st.After(recordedAt.Add(5*time.Second)) {
			return "", time.Time{}, "", false
		}
	}
	args, lossless := queryProcessCommandArgsNative(pid)
	cl := strings.TrimSpace(strings.Join(args, " "))
	procName := queryProcessNameNative(pid)
	if procName == "" && len(args) > 0 {
		procName = strings.ToLower(baseNameAnyOS(args[0]))
	}
	prov := expectedProvider
	if procName != "" || cl != "" {
		detected := classifyAgentFromCmd(procName, cl)
		if detected == "" || isNonInteractiveAgentCmdArgs(detected, args, lossless) {
			return "", time.Time{}, "", false
		}
		if expectedProvider != "" && detected != expectedProvider {
			return "", time.Time{}, "", false
		}
		prov = detected
	}
	return prov, st, cl, true
}

func parseFirstTranscriptTimestamp(path string) time.Time {
	if path == "" {
		return time.Time{}
	}
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}
	}
	defer f.Close()
	buf := make([]byte, 16*1024)
	n, _ := f.Read(buf)
	if n <= 0 {
		return time.Time{}
	}
	lines := strings.Split(string(buf[:n]), "\n")
	checked := 0
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		checked++
		if checked > 16 {
			break
		}
		var rec struct {
			CreatedAt string `json:"created_at"`
			Timestamp string `json:"timestamp"`
			Payload   *struct {
				Timestamp string `json:"timestamp"`
			} `json:"payload"`
			Snapshot *struct {
				Timestamp string `json:"timestamp"`
			} `json:"snapshot"`
		}
		if json.Unmarshal([]byte(line), &rec) == nil {
			for _, ts := range []string{rec.CreatedAt, rec.Timestamp} {
				if parsed, ok := parseRFC3339Flexible(ts); ok {
					return parsed
				}
			}
			if rec.Payload != nil {
				if parsed, ok := parseRFC3339Flexible(rec.Payload.Timestamp); ok {
					return parsed
				}
			}
			if rec.Snapshot != nil {
				if parsed, ok := parseRFC3339Flexible(rec.Snapshot.Timestamp); ok {
					return parsed
				}
			}
		} else {
			// Fallback when a single JSON line exceeds the 16KB head buffer: inspect prefix before content.
			prefix := line
			if ci := strings.Index(line, `"content":`); ci > 0 {
				prefix = line[:ci]
			}
			if m := firstTimestampRe.FindStringSubmatch(prefix); len(m) >= 2 {
				if parsed, ok := parseRFC3339Flexible(m[1]); ok {
					return parsed
				}
			}
		}
	}
	return time.Time{}
}

func parseRFC3339Flexible(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// getConversationCreatedAt returns the cached creation timestamp of a conversation transcript
// (the first step's created_at/timestamp). Once written, a conversation's initial timestamp is immutable.
func getConversationCreatedAt(convID, path string) time.Time {
	if convID == "" {
		return time.Time{}
	}
	convCreatedCacheMu.RLock()
	if ts, ok := convCreatedCache[convID]; ok {
		convCreatedCacheMu.RUnlock()
		return ts
	}
	convCreatedCacheMu.RUnlock()

	if path == "" {
		_, path = resolveSessionPath(convID)
	}
	ts := parseFirstTranscriptTimestamp(path)
	if !ts.IsZero() {
		convCreatedCacheMu.Lock()
		if len(convCreatedCache) > 1024 {
			convCreatedCache = make(map[string]time.Time)
		}
		convCreatedCache[convID] = ts
		convCreatedCacheMu.Unlock()
	}
	return ts
}

// isConversationCreatedAtOrAfter reports whether a conversation's initial timestamp is at or
// after `earliest`. When no embedded timestamp can be read, it falls back to file ModTime.
func isConversationCreatedAtOrAfter(convID, path string, fi os.FileInfo, earliest time.Time) bool {
	if earliest.IsZero() {
		return true
	}
	if createdAt := getConversationCreatedAt(convID, path); !createdAt.IsZero() {
		return !createdAt.Before(earliest)
	}
	if fi != nil {
		return fi.ModTime().After(earliest)
	}
	return false
}

// recordTabInput records that a terminal tab just received user/queue input so concurrent blank-tab
// auto-binding prioritizes tabs that actually submitted a prompt.
func (m *agyManager) recordTabInput(wtPID uint32) {
	if wtPID == 0 {
		return
	}
	m.mu.Lock()
	if m.lastInputAt == nil {
		m.lastInputAt = make(map[uint32]time.Time)
	}
	m.lastInputAt[wtPID] = time.Now()
	m.mu.Unlock()
}

// isConversationCreatedSince reports whether a conversation was genuinely created at or after `since`
// (allowing 1s clock/flush tolerance). This prevents a newly opened or /clear'd blank tab from
// hijacking an older historical conversation or a sibling blank tab's brand-new session.
func isConversationCreatedSince(convID, path string, fi os.FileInfo, since time.Time) bool {
	if since.IsZero() {
		return true
	}
	return isConversationCreatedAtOrAfter(convID, path, fi, since.Add(-1*time.Second))
}

// tryBindFreshAfterClear checks (throttled) whether a brand-new conversation transcript
// appeared on disk after a tab was cleared, and auto-binds the tab when found.
func (m *agyManager) tryBindFreshAfterClear(wtPID uint32, b agyBinding) (string, bool) {
	if wtPID == 0 || !b.Cleared || time.Since(b.ClearedAt) < 600*time.Millisecond {
		return "", false
	}
	wantProv := b.Provider
	if wantProv == "" && b.PrevConvID != "" {
		wantProv, _ = splitConvID(b.PrevConvID)
	}
	now := time.Now()
	m.mu.Lock()
	if last, ok := m.lastFreshScanAt[wtPID]; ok && now.Sub(last) < 1500*time.Millisecond {
		m.mu.Unlock()
		return "", false
	}
	m.lastFreshScanAt[wtPID] = now
	usedConvs := make(map[string]bool, len(m.bindingsByWT))
	siblingClearedCount := 0
	for pid, existing := range m.bindingsByWT {
		if pid != wtPID && isValidConvID(existing.ConversationID) {
			usedConvs[existing.ConversationID] = true
		}
		if pid != wtPID && existing.Cleared {
			ep := existing.Provider
			if ep == "" && existing.PrevConvID != "" {
				ep, _ = splitConvID(existing.PrevConvID)
			}
			if wantProv == "" || ep == "" || ep == wantProv {
				siblingClearedCount++
			}
		}
	}
	tabInputAt := m.lastInputAt[wtPID]
	m.mu.Unlock()

	if b.PrevConvID == "" && b.AgentPID == 0 && b.Provider == "" {
		// Pure shell tab with no prior agent conversation should not steal unrelated new chats.
		return "", false
	}
	// When multiple blank/cleared tabs of the same provider coexist, require this tab to have
	// observed input strictly at/after clearing (otherwise wait for the authoritative SessionStart hook).
	if siblingClearedCount > 0 && (tabInputAt.IsZero() || tabInputAt.Before(b.ClearedAt)) {
		return "", false
	}
	invalidateDiscoverCache()
	discovered := discoverAllSessions(40)
	historyClears := loadAgyHistoryClears()
	for _, d := range discovered {
		if d.ConvID == b.PrevConvID || usedConvs[d.ConvID] || isSubagentTranscript(d.ConvID) {
			continue
		}
		if !d.Info.ModTime().After(b.ClearedAt) {
			continue
		}
		if clearAt, clearedByHist := isAgyConvClearedByHistory(d.ConvID, d.Info.ModTime(), historyClears); clearedByHist && clearAt.After(b.ClearedAt) {
			continue
		}
		if !isConversationCreatedSince(d.ConvID, d.Path, d.Info, b.ClearedAt) {
			continue
		}
		if wantProv != "" && d.Provider != "" && d.Provider != wantProv {
			continue
		}
		if m.bindIfStillCleared(wtPID, b.ClearedAt, agyBinding{
			WTPID:            wtPID,
			AgyPID:           b.AgyPID,
			AgentPID:         b.AgentPID,
			SessionStartedAt: b.SessionStartedAt,
			Provider:         d.Provider,
			ConversationID:   d.ConvID,
			Source:           "auto",
			RunState:         "idle",
			UpdatedAt:        time.Now(),
		}) {
			return d.ConvID, true
		}
		return "", false
	}
	return "", false
}

// resolveBindingFast resolves (conversation_id, bound_wt_pid) using in-memory bindings and live session files
// without scanning all 40 transcript files or spawning PowerShell CIM queries.
func (m *agyManager) resolveBindingFast(convID string, pidNum int, getCachedTitle func(uint32) string) (string, uint32, string) {
	if m.astudio != nil {
		if pidNum > 0 && isAStudioVirtualPID(uint32(pidNum)) {
			if rawID := m.astudio.SessionIDForVirtualPID(uint32(pidNum)); rawID != "" {
				cid := formatConvID(providerAStudio, rawID)
				_, _, vpid, _ := m.astudio.GetTranscript(rawID)
				return cid, vpid, ""
			}
		}
		if prov, rawID := splitConvID(convID); prov == providerAStudio && rawID != "" {
			_, _, vpid, err := m.astudio.GetTranscript(rawID)
			if err == nil {
				return convID, vpid, ""
			}
			if _, online := m.astudio.activeWS(); online {
				return convID, m.astudio.VirtualPIDForSession(rawID), ""
			}
			return convID, 0, ""
		}
	}
	liveStartByPID := make(map[uint32]time.Time)
	for _, sf := range loadLiveSessionFiles() {
		liveStartByPID[sf.PID] = sf.StartedAt
	}

	m.mu.RLock()
	var resolvedConv = convID
	var boundPID uint32
	var boundAgentPID uint32
	var hookRunState string
	var clearedBinding agyBinding
	var isClearedTab bool
	var candidateConv string
	_, targetIsLive := liveStartByPID[uint32(pidNum)]

	// When the caller targets a live terminal tab (pidNum > 0), that tab's latest live binding
	// (including a fresh /clear or /new reset or a newly switched conversation) is authoritative over
	// any stale conversation_id the client held before switching to terminal mode.
	if pidNum > 0 && targetIsLive {
		liveStart := liveStartByPID[uint32(pidNum)]
		if b, ok := m.bindingsByWT[uint32(pidNum)]; ok && sameSessionStart(b.SessionStartedAt, liveStart) {
			if b.Cleared {
				isClearedTab = true
				clearedBinding = b
				resolvedConv = ""
				boundPID = uint32(pidNum)
				boundAgentPID = b.AgentPID
				hookRunState = "idle"
			} else if isValidConvID(b.ConversationID) {
				candidateConv = b.ConversationID
				boundPID = b.WTPID
				boundAgentPID = b.AgentPID
				hookRunState = freshHookRunState(b.RunState, b.UpdatedAt)
			}
		}
	} else if resolvedConv != "" {
		for pid, b := range m.bindingsByWT {
			liveStart, alive := liveStartByPID[pid]
			if !b.Cleared && b.ConversationID == resolvedConv && alive && sameSessionStart(b.SessionStartedAt, liveStart) {
				boundPID = pid
				boundAgentPID = b.AgentPID
				hookRunState = freshHookRunState(b.RunState, b.UpdatedAt)
				break
			}
		}
	}
	m.mu.RUnlock()

	// Check subagent/btw status outside m.mu.RLock() to avoid lock-held disk I/O.
	if candidateConv != "" {
		if isSubagentTranscript(candidateConv) {
			boundPID = 0
			boundAgentPID = 0
			hookRunState = ""
		} else {
			resolvedConv = candidateConv
		}
	}

	// If the previously bound agent CLI process already exited, do NOT serve the stale binding;
	// fall through to a live process-tree scan so a restarted CLI or plain shell is detected immediately.
	if boundPID != 0 && boundAgentPID != 0 && !isProcessAlive(boundAgentPID) {
		isClearedTab = false
		boundPID = 0
		hookRunState = ""
		resolvedConv = convID
	}

	// If a /new or /clear launch grace window expired without an AgentPID ever being observed,
	// fall through to a live process-tree scan so we backfill AgentPID or prune a failed launch.
	if isClearedTab && boundAgentPID == 0 &&
		(clearedBinding.Source == "new" || clearedBinding.Source == "clear") &&
		time.Since(clearedBinding.ClearedAt) >= 15*time.Second {
		isClearedTab = false
		boundPID = 0
		hookRunState = ""
		resolvedConv = convID
	}

	if isClearedTab {
		if freshID, ok := m.tryBindFreshAfterClear(uint32(pidNum), clearedBinding); ok {
			return freshID, uint32(pidNum), "idle"
		}
		return "", uint32(pidNum), "idle"
	}

	if boundPID == 0 && pidNum > 0 && targetIsLive {
		// Fallback to full tab match when the tab wasn't bound yet or its previous agent exited.
		tabs, _ := m.listConversationsAndTabs(getCachedTitle)
		for _, t := range tabs {
			if int(t.WTPID) == pidNum {
				if t.BindSource == "clear" || t.BindSource == "new" || t.BindSource == "restart" {
					return "", t.WTPID, "idle"
				}
				if t.ConversationID != "" {
					return t.ConversationID, t.WTPID, t.RunState
				}
				if t.HasAgy {
					// Live agent CLI running with no conversation yet (brand-new blank session):
					// do NOT leak a stale conversation_id query parameter.
					return "", t.WTPID, "idle"
				}
				// Tab is now a plain shell (CLI exited): preserve historical convID as read-only
				// (boundPID=0) so Chat UI neither wipes the chat nor injects input into raw shell.
				if convID != "" {
					return convID, 0, ""
				}
				return "", 0, "idle"
			}
		}
	} else if boundPID == 0 && resolvedConv != "" {
		// Check if any cmdline-bound live agy tab matches this conversation without re-parsing transcripts.
		m.mu.RLock()
		for _, cl := range m.cmdCache {
			if extractConvIDFromCmdLine(cl) == resolvedConv {
				m.mu.RUnlock()
				tabs, _ := m.listConversationsAndTabs(getCachedTitle)
				for _, t := range tabs {
					if t.ConversationID == resolvedConv {
						return resolvedConv, t.WTPID, t.RunState
					}
				}
				return resolvedConv, 0, ""
			}
		}
		m.mu.RUnlock()
	}

	return resolvedConv, boundPID, hookRunState
}

// summarizeConversationMeta quickly extracts title, latest preview, and message count for list views.
func summarizeConversationMeta(convID string, modTime time.Time) AgyConversationSummary {
	prov, rawID := splitConvID(convID)
	s := AgyConversationSummary{
		ConversationID: convID,
		Provider:       prov,
		Title:          rawID[:minInt(8, len(rawID))],
		UpdatedAt:      modTime.UTC().Format(time.RFC3339),
		RunState:       "idle",
	}
	items, runState, _, err := parseTranscriptByConvID(convID, 0)
	if err != nil {
		return s
	}
	s.RunState = runState
	s.MessageCount = len(items)
	for _, it := range items {
		if it.Role == "user" && it.Content != "" {
			clean, _ := stripLeadingVoiceDirective(it.Content)
			clean = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.ReplaceAll(clean, "\n", " ")), "🎙️"))
			if clean != "" {
				s.Title = truncateRunes(clean, 44)
				break
			}
		}
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if (it.Role == "assistant" || it.Role == "user") && it.Content != "" {
			prefix := ""
			body := it.Content
			if it.Role == "user" {
				if stripped, ok := stripLeadingVoiceDirective(body); ok {
					body = stripped
					prefix = "我: 🎙️ "
				} else {
					prefix = "我: "
				}
			}
			body = strings.TrimSpace(strings.ReplaceAll(body, "\n", " "))
			if prefix == "我: 🎙️ " && strings.HasPrefix(body, "🎙️") {
				body = strings.TrimSpace(strings.TrimPrefix(body, "🎙️"))
			}
			if body == "" {
				continue
			}
			s.Preview = truncateRunes(prefix+body, 72)
			break
		}
		if it.Role == "tool" && len(it.Tools) > 0 {
			s.Preview = "正在执行: " + it.Tools[len(it.Tools)-1].Name
			break
		}
	}
	return s
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (m *agyManager) listConversationsAndTabs(getCachedTitle func(uint32) string) ([]AgyTabSummary, []AgyConversationSummary) {
	liveSessions := listLiveSessionsFn()
	m.syncAutoRetryStates(liveSessions)
	m.mu.RLock()
	preferredAgentByWT := make(map[uint32]uint32, len(m.bindingsByWT))
	for pid, b := range m.bindingsByWT {
		if b.AgentPID != 0 {
			preferredAgentByWT[pid] = b.AgentPID
		}
	}
	m.mu.RUnlock()
	agentByWT := m.mapAgentPIDsToWT(liveSessions, preferredAgentByWT)
	m.updateLiveAgentCache(liveSessions, agentByWT)

	// Scan recent conversations across all supported providers (agy, claude, codex, pi).
	discovered := discoverAllSessions(60)
	convs := make([]AgyConversationSummary, 0, len(discovered))
	convByID := make(map[string]*AgyConversationSummary, len(discovered))
	convModByID := make(map[string]time.Time, len(discovered))
	convPathByID := make(map[string]string, len(discovered))
	convInfoByID := make(map[string]os.FileInfo, len(discovered))
	transcriptCwdByID := make(map[string]string, len(discovered))
	for _, d := range discovered {
		c := m.summarizeConversationMetaCached(d.ConvID, d.Info)
		c.Provider = d.Provider
		if d.Cwd != "" {
			c.Cwd = d.Cwd
			if !isAgyFamilyProvider(d.Provider) {
				transcriptCwdByID[d.ConvID] = d.Cwd
			}
		} else if knownCwd := lookupSessionCwd(d.ConvID); knownCwd != "" {
			c.Cwd = knownCwd
		} else if m.sessionMeta != nil {
			if rec, ok := m.sessionMeta.Get(d.ConvID, 0); ok && rec.Cwd != "" {
				c.Cwd = rec.Cwd
			}
		}
		convs = append(convs, c)
		convModByID[d.ConvID] = d.Info.ModTime()
		convPathByID[d.ConvID] = d.Path
		convInfoByID[d.ConvID] = d.Info
	}
	for i := range convs {
		convByID[convs[i].ConversationID] = &convs[i]
	}

	// Build tabs with explicit bindings (hook / manual / cmdline / session-file).
	usedConvs := make(map[string]bool)
	tabs := make([]AgyTabSummary, 0, len(liveSessions))
	tabStartByIdx := make([]time.Time, 0, len(liveSessions))
	tabAgentStartByIdx := make([]time.Time, 0, len(liveSessions))
	tabCmdLineByIdx := make([]string, 0, len(liveSessions))
	tabLiveByIdx := make([]liveSession, 0, len(liveSessions))

	liveStartByPID := make(map[uint32]time.Time, len(liveSessions))
	for _, ls := range liveSessions {
		liveStartByPID[ls.Info.PID] = ls.Info.StartedAt
	}

	// Collect non-live PIDs outside lock so isProcessAlive checks never run under m.mu.
	m.mu.RLock()
	var missingPIDs []uint32
	for pid := range m.bindingsByWT {
		if _, alive := liveStartByPID[pid]; !alive {
			missingPIDs = append(missingPIDs, pid)
		}
	}
	m.mu.RUnlock()

	deadPIDs := make(map[uint32]bool, len(missingPIDs))
	for _, pid := range missingPIDs {
		if !isProcessAlive(pid) {
			deadPIDs[pid] = true
		}
	}

	m.mu.Lock()
	pruned := false
	var prunedPIDs []uint32
	for pid, b := range m.bindingsByWT {
		if startAt, alive := liveStartByPID[pid]; alive {
			if !sameSessionStart(b.SessionStartedAt, startAt) {
				// OS recycled this PID for a brand-new terminal tab; discard old binding.
				delete(m.bindingsByWT, pid)
				delete(m.lastFreshScanAt, pid)
				delete(m.lastInputAt, pid)
				prunedPIDs = append(prunedPIDs, pid)
				pruned = true
			}
		} else if deadPIDs[pid] || (b.Cleared && time.Since(b.ClearedAt) > 24*time.Hour) || (!b.Cleared && time.Since(b.UpdatedAt) > 24*time.Hour) {
			delete(m.bindingsByWT, pid)
			delete(m.lastFreshScanAt, pid)
			delete(m.lastInputAt, pid)
			prunedPIDs = append(prunedPIDs, pid)
			pruned = true
		}
	}
	onClearFn := m.onTabCleared
	savedBindings := make(map[uint32]agyBinding, len(m.bindingsByWT))
	for k, v := range m.bindingsByWT {
		savedBindings[k] = v
	}
	nowTitles := time.Now()
	m.liveTitleByWT = make(map[uint32]string, len(liveSessions))
	m.liveTitleAtByWT = make(map[uint32]time.Time, len(liveSessions))
	for _, ls := range liveSessions {
		if t := strings.TrimSpace(ls.Info.Title); t != "" {
			m.liveTitleByWT[ls.Info.PID] = t
			m.liveTitleAtByWT[ls.Info.PID] = nowTitles
		}
	}
	m.mu.Unlock()
	if onClearFn != nil {
		for _, pid := range prunedPIDs {
			onClearFn(pid)
		}
	}
	if pruned {
		m.persistBindings()
	}

	type clearedPending struct {
		tabIdx           int
		binding          agyBinding
		agentPID         uint32
		sessionStartedAt time.Time
		cmdLine          string
	}
	var clearedTabs []clearedPending
	historyClears := loadAgyHistoryClears()

	// Pass 1: apply deterministic bindings (cmdline / hook / manual) and populate usedConvs first,
	// so cleared tabs in Pass 2 can never hijack an active conversation bound to a later tab.
	for _, ls := range liveSessions {
		info := ls.Info
		title := info.Title
		if title == "" || strings.EqualFold(title, info.Shell) {
			if cached := getCachedTitle(info.PID); cached != "" {
				title = cached
			}
		}
		ap := agentByWT[info.PID]
		var agentStart time.Time
		if ap.PID != 0 {
			agentStart = queryProcessStartTime(ap.PID)
		}
		tab := AgyTabSummary{
			WTPID:    info.PID,
			AgyPID:   ap.PID,
			HasAgy:   ap.PID != 0,
			Headless: info.Headless,
			Provider: ap.Provider,
			Title:    title,
			Cwd:      info.Cwd,
			RunState: "idle",
		}
		cmdCID := ""
		if ap.PID != 0 {
			if cid := extractProviderConvIDFromCmdLine(ap.Provider, ap.CmdLine); cid != "" && !isSubagentTranscript(cid) {
				cmdCID = cid
			}
		}
		b, hasSaved := savedBindings[info.PID]
		sameClearedProc := hasSaved && b.Cleared && (b.AgentPID == 0 || ap.PID == 0 || b.AgentPID == ap.PID)
		savedValid := hasSaved && !b.Cleared && isValidConvID(b.ConversationID) && !isSubagentTranscript(b.ConversationID)

		// Detect agent CLI restart inside the same terminal tab (different child AgentPID).
		// Only treat it as a real restart when the previously bound AgentPID has actually exited;
		// transient helper child processes (e.g. `agy usage --json`) must never wipe a live main CLI.
		if hasSaved && ap.PID != 0 && b.AgentPID != 0 && b.AgentPID != ap.PID {
			if vProv, vStart, vCL, alive := verifyLiveAgentProcess(b.AgentPID, b.Provider, b.AgentStartedAt, b.UpdatedAt); alive {
				ap.PID = b.AgentPID
				ap.Provider = vProv
				ap.CmdLine = vCL
				tab.AgyPID = ap.PID
				tab.HasAgy = true
				tab.Provider = ap.Provider
				agentStart = vStart
				cmdCID = ""
				if vCL != "" {
					if cid := extractProviderConvIDFromCmdLine(ap.Provider, vCL); cid != "" && !isSubagentTranscript(cid) {
						cmdCID = cid
					}
				}
				sameClearedProc = b.Cleared
			} else {
				savedValid = false
				sameClearedProc = false
				if cmdCID == "" {
					prevConv := b.ConversationID
					if prevConv == "" {
						prevConv = b.PrevConvID
					}
					rb := m.resetTabForNewAgent(info.PID, info.StartedAt, b.AgentPID, ap.PID, agentStart, ap.Provider, prevConv)
					if !rb.Cleared && isValidConvID(rb.ConversationID) && !isSubagentTranscript(rb.ConversationID) {
						b = rb
						savedValid = true
					} else {
						b = rb
						sameClearedProc = true
					}
				}
			}
		}

		// Detect agent CLI exiting back to a plain shell.
		if savedValid && ap.PID == 0 {
			if b.AgentPID != 0 {
				if vProv, vStart, vCL, alive := verifyLiveAgentProcess(b.AgentPID, b.Provider, b.AgentStartedAt, b.UpdatedAt); alive {
					ap.PID = b.AgentPID
					ap.Provider = vProv
					ap.CmdLine = vCL
					tab.AgyPID = ap.PID
					tab.HasAgy = true
					tab.Provider = ap.Provider
					agentStart = vStart
				} else {
					m.deleteBindingIfStale(info.PID, false, b.ConversationID, b.AgentPID, b.UpdatedAt)
					savedValid = false
				}
			} else if b.Source != "manual" || time.Since(b.UpdatedAt) > 30*time.Second {
				m.deleteBindingIfStale(info.PID, false, b.ConversationID, 0, b.UpdatedAt)
				savedValid = false
			}
		}
		if sameClearedProc && ap.PID == 0 {
			if b.AgentPID != 0 {
				if vProv, vStart, vCL, alive := verifyLiveAgentProcess(b.AgentPID, b.Provider, b.AgentStartedAt, b.UpdatedAt); alive {
					ap.PID = b.AgentPID
					ap.Provider = vProv
					ap.CmdLine = vCL
					tab.AgyPID = ap.PID
					tab.HasAgy = true
					tab.Provider = ap.Provider
					agentStart = vStart
				} else {
					m.deleteBindingIfStale(info.PID, true, "", b.AgentPID, b.ClearedAt)
					sameClearedProc = false
				}
			} else if b.Source == "new" && time.Since(b.ClearedAt) < 15*time.Second {
				// Launch grace while /api/agy/new CLI is still initializing in pwsh.
			} else if b.Source == "clear" && b.PrevConvID != "" && time.Since(b.ClearedAt) < 15*time.Second {
				// Brief grace right after /clear when AgentPID wasn't populated yet.
			} else {
				// Cleared/restarted CLI has exited back to plain shell (or launch timed out).
				m.deleteBindingIfStale(info.PID, true, "", b.AgentPID, b.ClearedAt)
				sameClearedProc = false
			}
		}

		if savedValid {
			if clearAt, clearedByHist := isAgyConvClearedByHistory(b.ConversationID, convModByID[b.ConversationID], historyClears); clearedByHist {
				if shouldClearBindingByHistory(b, info.StartedAt, agentStart, clearAt) {
					if cb, ok := m.markTabClearedFromHistory(info.PID, b.ConversationID, b.UpdatedAt, clearAt); ok {
						b = cb
						savedValid = false
						sameClearedProc = true
					}
				}
			}
		}

		// Claude Code natively writes ~/.claude/sessions/<PID>.json for every interactive
		// process (updating on /resume and /clear), giving deterministic session ID & CWD
		// even without hooks installed or newly written JSONL lines.
		pidSessCID := ""
		if ap.Provider == providerClaude && ap.PID != 0 {
			if scid, scwd, ok := lookupClaudePIDSession(ap.PID, agentStart); ok && !isSubagentTranscript(scid) {
				pidSessCID = scid
				if scwd != "" {
					tab.Cwd = scwd
				}
			}
		}

		// If a live hook, manual bind, session-file, or post-/clear auto-match already reported a conversation for
		// THIS exact agent process PID, prefer it over the immutable startup cmdline flag.
		sameProcLiveBind := savedValid && b.AgentPID != 0 && ap.PID != 0 && b.AgentPID == ap.PID &&
			(b.Source == "hook" || b.Source == "manual" || b.Source == "auto" || b.Source == "session-file")

		if sameClearedProc && pidSessCID != "" && pidSessCID != b.PrevConvID && !usedConvs[pidSessCID] {
			if m.bindIfStillCleared(info.PID, b.ClearedAt, agyBinding{
				WTPID:            info.PID,
				AgyPID:           b.AgyPID,
				AgentPID:         ap.PID,
				SessionStartedAt: info.StartedAt,
				Provider:         providerClaude,
				ConversationID:   pidSessCID,
				Source:           "session-file",
				UpdatedAt:        time.Now(),
			}) {
				sameClearedProc = false
				tab.ConversationID = pidSessCID
				tab.BindSource = "session-file"
				usedConvs[pidSessCID] = true
			}
		}

		if tab.ConversationID != "" {
			// Already deterministically promoted from cleared state via Claude PID session file.
		} else if sameClearedProc {
			// Emit "clear" on the wire so installed mobile clients treat new/restart/clear uniformly as blank.
			tab.BindSource = "clear"
			if ap.PID != 0 && b.AgentPID == 0 {
				m.backfillClearedAgent(info.PID, b.ClearedAt, ap.PID, ap.Provider)
				b.AgentPID = ap.PID
				if ap.Provider != "" {
					b.Provider = ap.Provider
				}
			}
			if tab.Provider == "" {
				if b.Provider != "" {
					tab.Provider = b.Provider
					tab.HasAgy = true
				} else if b.PrevConvID != "" {
					tab.Provider, _ = splitConvID(b.PrevConvID)
					tab.HasAgy = true
				}
			}
			clearedTabs = append(clearedTabs, clearedPending{
				tabIdx:           len(tabs),
				binding:          b,
				agentPID:         ap.PID,
				sessionStartedAt: info.StartedAt,
				cmdLine:          ap.CmdLine,
			})
		} else if pidSessCID != "" && !usedConvs[pidSessCID] &&
			(!sameProcLiveBind || ((b.Source == "auto" || b.Source == "session-file") && b.ConversationID != pidSessCID)) {
			tab.ConversationID = pidSessCID
			if hasSaved && b.ConversationID == pidSessCID && b.Source != "" {
				tab.BindSource = b.Source
			} else {
				tab.BindSource = "session-file"
			}
			if hasSaved && b.ConversationID == pidSessCID && b.RunState != "" {
				tab.RunState, tab.StateReason = freshHookRunStateWithReason(b.RunState, b.StateReason, b.UpdatedAt)
			}
			usedConvs[pidSessCID] = true
			if !hasSaved || b.ConversationID != pidSessCID || (ap.PID != 0 && b.AgentPID != ap.PID) || b.SessionStartedAt.IsZero() {
				src := "session-file"
				if hasSaved && b.ConversationID == pidSessCID && b.Source != "" {
					src = b.Source
				}
				m.bindCmdlineIfAllowed(info.PID, hasSaved, b.UpdatedAt, b.ClearedAt, agyBinding{
					WTPID:            info.PID,
					AgentPID:         ap.PID,
					SessionStartedAt: info.StartedAt,
					Provider:         providerClaude,
					ConversationID:   pidSessCID,
					Source:           src,
					UpdatedAt:        time.Now(),
				})
			}
		} else if cmdCID != "" && !sameProcLiveBind {
			tab.ConversationID = cmdCID
			if hasSaved && b.ConversationID == cmdCID && b.Source != "" {
				tab.BindSource = b.Source
			} else {
				tab.BindSource = "cmdline"
			}
			if hasSaved && b.ConversationID == cmdCID && b.RunState != "" {
				tab.RunState, tab.StateReason = freshHookRunStateWithReason(b.RunState, b.StateReason, b.UpdatedAt)
			}
			usedConvs[cmdCID] = true
			if !hasSaved || b.ConversationID != cmdCID || (ap.PID != 0 && b.AgentPID != ap.PID) || b.SessionStartedAt.IsZero() {
				src := "cmdline"
				if hasSaved && b.ConversationID == cmdCID && b.Source != "" {
					src = b.Source
				}
				m.bindCmdlineIfAllowed(info.PID, hasSaved, b.UpdatedAt, b.ClearedAt, agyBinding{
					WTPID:            info.PID,
					AgentPID:         ap.PID,
					SessionStartedAt: info.StartedAt,
					Provider:         ap.Provider,
					ConversationID:   cmdCID,
					Source:           src,
					UpdatedAt:        time.Now(),
				})
			}
		} else if savedValid {
			bProv, _ := splitConvID(b.ConversationID)
			if ap.Provider != "" && bProv != ap.Provider {
				// Tab is now running a different provider CLI; discard old provider's binding.
				m.deleteBindingIfStale(info.PID, false, b.ConversationID, b.AgentPID, b.UpdatedAt)
			} else {
				tab.ConversationID = b.ConversationID
				tab.BindSource = b.Source
				if tab.Provider == "" && (ap.PID != 0 || (b.Source == "manual" && time.Since(b.UpdatedAt) <= 30*time.Second)) {
					tab.Provider = bProv
					tab.HasAgy = true
				}
				if b.RunState != "" {
					// Avoid stale hook "running" stuck forever if Stop hook wasn't delivered.
					tab.RunState, tab.StateReason = freshHookRunStateWithReason(b.RunState, b.StateReason, b.UpdatedAt)
				}
				usedConvs[b.ConversationID] = true
				if (ap.PID != 0 && b.AgentPID == 0) || b.SessionStartedAt.IsZero() || b.Provider == "" {
					m.backfillBindingMeta(info.PID, b.ConversationID, b.UpdatedAt, ap.PID, info.StartedAt, bProv)
				}
			}
		}
		tabs = append(tabs, tab)
		tabStartByIdx = append(tabStartByIdx, info.StartedAt)
		tabAgentStartByIdx = append(tabAgentStartByIdx, agentStart)
		tabCmdLineByIdx = append(tabCmdLineByIdx, ap.CmdLine)
		tabLiveByIdx = append(tabLiveByIdx, ls)
	}

	// Pass 2: for tabs in cleared/new/restart state, bind only a genuinely newer unclaimed transcript
	// (ModTime > ClearedAt) via atomic bindIfStillCleared so newer hooks/clears are never overwritten.
	// When multiple blank/cleared tabs of the same provider coexist, require input at/after ClearedAt.
	clearedCountByProv := make(map[string]int, len(clearedTabs))
	for _, ct := range clearedTabs {
		p := tabs[ct.tabIdx].Provider
		if p == "" {
			p = ct.binding.Provider
		}
		if p == "" {
			p = providerAgy
		}
		clearedCountByProv[p]++
	}
	m.mu.RLock()
	inputAtSnap := make(map[uint32]time.Time, len(m.lastInputAt))
	for pid, ts := range m.lastInputAt {
		inputAtSnap[pid] = ts
	}
	m.mu.RUnlock()

	for _, ct := range clearedTabs {
		b := ct.binding
		tab := &tabs[ct.tabIdx]
		if b.Source == "new" && ct.agentPID == 0 {
			// Do not auto-claim another host session before the newly launched CLI process even starts.
			continue
		}
		if ct.agentPID == 0 && b.PrevConvID == "" && b.Provider == "" {
			// Pure shell tab without an active agent or previous conversation stays unbound.
			continue
		}
		wantProv := tab.Provider
		if wantProv == "" {
			wantProv = b.Provider
		}
		if wantProv == "" {
			wantProv = providerAgy
		}
		if clearedCountByProv[wantProv] > 1 {
			inAt := inputAtSnap[tab.WTPID]
			if inAt.IsZero() || inAt.Before(b.ClearedAt) {
				continue
			}
		}
		allowResumedHistory := isResumeWithoutIDCmdLine(wantProv, ct.cmdLine) ||
			(b.Source == "restart" && wantProv == providerClaude && !isClaudeHookInstalled())
		for _, c := range convs {
			cProv := c.Provider
			if cProv == "" {
				cProv = providerAgy
			}
			if c.ConversationID == b.PrevConvID || usedConvs[c.ConversationID] || isSubagentTranscript(c.ConversationID) {
				continue
			}
			if cProv != wantProv {
				continue
			}
			if mt, ok := convModByID[c.ConversationID]; ok && mt.After(b.ClearedAt) &&
				(allowResumedHistory || isConversationCreatedSince(c.ConversationID, convPathByID[c.ConversationID], convInfoByID[c.ConversationID], b.ClearedAt)) {
				if clearAt, clearedByHist := isAgyConvClearedByHistory(c.ConversationID, mt, historyClears); clearedByHist && clearAt.After(b.ClearedAt) {
					continue
				}
				if m.bindIfStillCleared(tab.WTPID, b.ClearedAt, agyBinding{
					WTPID:            tab.WTPID,
					AgyPID:           b.AgyPID,
					AgentPID:         ct.agentPID,
					SessionStartedAt: ct.sessionStartedAt,
					Provider:         wantProv,
					ConversationID:   c.ConversationID,
					Source:           "auto",
					UpdatedAt:        time.Now(),
				}) {
					tab.ConversationID = c.ConversationID
					tab.BindSource = "auto"
					usedConvs[c.ConversationID] = true
				}
				break
			}
		}
	}

	// Pass 3: strictly time-bounded auto-match for remaining unbound agent tabs.
	// Only match an unclaimed conversation whose transcript was actually modified AFTER both the
	// terminal tab and the active agent CLI process started (with 5s clock-skew tolerance),
	// preferring exact Cwd matches. Never graft older historical chats onto a brand-new blank CLI.
	nowAuto := time.Now()
	for i := range tabs {
		if !tabs[i].HasAgy || tabs[i].ConversationID != "" || tabs[i].BindSource == "clear" {
			continue
		}
		wantProv := tabs[i].Provider
		if wantProv == "" {
			wantProv = providerAgy
		}
		minModTime := nowAuto.Add(-2 * time.Minute)
		if !tabStartByIdx[i].IsZero() {
			minModTime = tabStartByIdx[i].Add(-5 * time.Second)
		}
		if !tabAgentStartByIdx[i].IsZero() {
			if cand := tabAgentStartByIdx[i].Add(-5 * time.Second); cand.After(minModTime) {
				minModTime = cand
			}
		}
		chosenID := ""
		fallbackID := ""
		legacyCwdFallbackID := ""
		legacyFallbackID := ""
		resumeFlag := isResumeWithoutIDCmdLine(wantProv, tabCmdLineByIdx[i])
		hookBackedProvider := wantProv == providerAgy || (wantProv == providerClaude && isClaudeHookInstalled())
		if resumeFlag {
			hookBackedProvider = false
		}
		for _, c := range convs {
			cProv := c.Provider
			if cProv == "" {
				cProv = providerAgy
			}
			if cProv != wantProv || usedConvs[c.ConversationID] || isSubagentTranscript(c.ConversationID) {
				continue
			}
			mt, ok := convModByID[c.ConversationID]
			if !ok || !mt.After(minModTime) {
				continue
			}
			if clearAt, clearedByHist := isAgyConvClearedByHistory(c.ConversationID, mt, historyClears); clearedByHist && clearAt.After(minModTime) {
				continue
			}
			// minModTime already includes a 5s tolerance; compare directly without double-subtracting.
			createdAfterStart := isConversationCreatedAtOrAfter(c.ConversationID, convPathByID[c.ConversationID], convInfoByID[c.ConversationID], minModTime)
			if !createdAfterStart {
				// Hook-backed providers (Agy/installed Claude) report resumed historical sessions via hook;
				// never let a fresh blank tab hijack an unrelated old conversation from background activity.
				if hookBackedProvider {
					continue
				}
				if legacyCwdFallbackID == "" && sameCleanDir(tabs[i].Cwd, lookupSessionCwd(c.ConversationID)) {
					legacyCwdFallbackID = c.ConversationID
				} else if legacyFallbackID == "" {
					legacyFallbackID = c.ConversationID
				}
				continue
			}
			if sameCleanDir(tabs[i].Cwd, lookupSessionCwd(c.ConversationID)) {
				chosenID = c.ConversationID
				break
			}
			if fallbackID == "" {
				fallbackID = c.ConversationID
			}
		}
		if chosenID == "" {
			chosenID = fallbackID
		}
		if chosenID == "" {
			chosenID = legacyCwdFallbackID
		}
		if chosenID == "" {
			chosenID = legacyFallbackID
		}
		if chosenID == "" && resumeFlag {
			if matched, ok := matchResumedSessionByScreen(wantProv, tabLiveByIdx[i], tabs[i].AgyPID, tabs[i].Title, tabs[i].Cwd, usedConvs); ok {
				registerSessionPath(matched.ConvID, matched.Path, matched.Cwd)
				chosenID = matched.ConvID
				if matched.Cwd != "" && tabs[i].Cwd != matched.Cwd {
					tabs[i].Cwd = matched.Cwd
				}
				if convByID[matched.ConvID] == nil && matched.Info != nil {
					c := m.summarizeConversationMetaCached(matched.ConvID, matched.Info)
					c.Provider = matched.Provider
					if matched.Cwd != "" {
						c.Cwd = matched.Cwd
					}
					convs = append(convs, c)
					convModByID[matched.ConvID] = matched.Info.ModTime()
					convPathByID[matched.ConvID] = matched.Path
					convInfoByID[matched.ConvID] = matched.Info
					convByID = make(map[string]*AgyConversationSummary, len(convs))
					for ci := range convs {
						convByID[convs[ci].ConversationID] = &convs[ci]
					}
				}
			}
		}
		if chosenID != "" {
			if m.bindIfUnbound(tabs[i].WTPID, agyBinding{
				WTPID:            tabs[i].WTPID,
				AgentPID:         tabs[i].AgyPID,
				SessionStartedAt: tabStartByIdx[i],
				Provider:         wantProv,
				ConversationID:   chosenID,
				Source:           "auto",
				UpdatedAt:        nowAuto,
			}) {
				tabs[i].ConversationID = chosenID
				tabs[i].BindSource = "auto"
				usedConvs[chosenID] = true
			}
		}
	}

	// Ensure every deterministically bound historical conversation (e.g. older session resumed
	// via Claude PID session file or --resume) is present in convs so the sidebar and chat view
	// render its full metadata even when it falls outside the top-N recent scan window.
	addedBound := false
	addedBoundSeen := make(map[string]bool)
	for i := range tabs {
		cid := tabs[i].ConversationID
		if cid == "" || convByID[cid] != nil || addedBoundSeen[cid] {
			continue
		}
		prov, p := resolveSessionPath(cid)
		if p == "" {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		c := m.summarizeConversationMetaCached(cid, fi)
		c.Provider = prov
		if cwd := lookupSessionCwd(cid); cwd != "" {
			c.Cwd = cwd
		} else if tabs[i].Cwd != "" {
			c.Cwd = tabs[i].Cwd
		}
		convs = append(convs, c)
		convModByID[cid] = fi.ModTime()
		convPathByID[cid] = p
		convInfoByID[cid] = fi
		addedBoundSeen[cid] = true
		addedBound = true
	}
	if addedBound {
		convByID = make(map[string]*AgyConversationSummary, len(convs))
		for ci := range convs {
			convByID[convs[ci].ConversationID] = &convs[ci]
		}
	}

	// Snapshot custom titles and recent user input timestamps for accurate activity sorting.
	m.mu.RLock()
	titleOverrides := make(map[string]string, len(m.customTitles))
	for k, v := range m.customTitles {
		titleOverrides[k] = v
	}
	inputSnapshot := make(map[uint32]time.Time, len(m.lastInputAt))
	for k, v := range m.lastInputAt {
		inputSnapshot[k] = v
	}
	m.mu.RUnlock()

	parseISOToMs := func(raw string) int64 {
		s := strings.TrimSpace(raw)
		if s == "" {
			return 0
		}
		if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return ts.UnixMilli()
		}
		if ts, err := time.Parse(time.RFC3339, s); err == nil {
			return ts.UnixMilli()
		}
		return 0
	}

	for i := range convs {
		if ct := titleOverrides[convs[i].ConversationID]; ct != "" {
			convs[i].Title = ct
		}
		convs[i].LastActiveAt = parseISOToMs(convs[i].UpdatedAt)
		var convFileSize int64
		if fi := convInfoByID[convs[i].ConversationID]; fi != nil {
			convFileSize = fi.Size()
		}
		if convs[i].RunState == stateNeedsReview && m.dismissed != nil &&
			m.dismissed.IsDismissedWithSize(convs[i].ConversationID, 0, convs[i].StateSeq, convFileSize) {
			convs[i].RunState = stateIdle
			convs[i].StateReason = ""
			convs[i].ReviewKind = ""
			convs[i].ReviewTargetSeq = 0
		} else if convs[i].RunState == stateNeedsReview && convs[i].ReviewKind == "" {
			convs[i].ReviewKind = reviewKindFromTranscript(convs[i].RunState, convs[i].StateReason)
		} else if convs[i].RunState != stateNeedsReview {
			convs[i].ReviewKind = ""
			convs[i].ReviewTargetSeq = 0
		}
	}

	// Cross-populate title/preview/bound_pid and compute last_active_at between tabs and conversations.
	for i := range tabs {
		var convMs int64
		if cid := tabs[i].ConversationID; cid != "" {
			if prov, rawID := splitConvID(cid); prov == providerAgy && rawID != "" {
				if dc, ok := convByID[formatConvID(providerAgyDesktop, rawID)]; ok {
					dc.BoundPID = tabs[i].WTPID
				}
			}
			if c, ok := convByID[cid]; ok {
				c.BoundPID = tabs[i].WTPID
				rt, rs, wt := 0, 0, 0
				var activeTimers []AgyTimerSummary
				var activeTasks []AgyTaskSummary
				if m.telemetry != nil {
					rt, rs, wt, activeTimers, activeTasks = m.telemetry.getActivityCountsAndActiveItems(cid)
				}
				var convFileSize int64
				if fi := convInfoByID[cid]; fi != nil {
					convFileSize = fi.Size()
				}
				sv := m.resolveUnifiedSessionStateWithReviewTarget(
					cid,
					tabs[i].WTPID,
					c.RunState,
					c.StateReason,
					c.StateSeq,
					c.ReviewTargetSeq,
					convFileSize,
					tabs[i].RunState,
					tabs[i].StateReason,
					tabs[i].Title,
					rt, rs, wt,
				)
				tabs[i].RunState = sv.State
				tabs[i].MainRunState = sv.MainState
				if tabs[i].MainRunState == "" {
					tabs[i].MainRunState = sv.State
				}
				tabs[i].RunningSubagents = rs
				tabs[i].RunningTasks = rt
				tabs[i].WaitingTimers = wt
				tabs[i].StateReason = sv.Reason
				tabs[i].StateSeq = sv.Seq
				tabs[i].ReviewKind = sv.ReviewKind
				tabs[i].ReviewTargetSeq = sv.ReviewTargetSeq
				tabs[i].ActiveTimers = activeTimers
				tabs[i].ActiveTasks = activeTasks
				c.RunState = sv.State
				c.StateReason = sv.Reason
				c.StateSeq = sv.Seq
				c.ReviewKind = sv.ReviewKind
				c.ReviewTargetSeq = sv.ReviewTargetSeq
				c.ActiveTimers = activeTimers
				c.ActiveTasks = activeTasks
				tabs[i].Preview = c.Preview
				tabs[i].UpdatedAt = c.UpdatedAt
				convMs = c.LastActiveAt
				if tabs[i].Cwd != "" && c.Cwd == "" {
					c.Cwd = tabs[i].Cwd
					rememberSessionCwd(cid, tabs[i].Cwd)
				}
				if ct := titleOverrides[cid]; ct != "" {
					tabs[i].Title = ct
				} else if isGenericShellTitle(tabs[i].Title) {
					tabs[i].Title = c.Title
				}
			} else {
				sv := m.resolveUnifiedSessionState(
					cid,
					tabs[i].WTPID,
					stateIdle,
					"",
					0,
					tabs[i].RunState,
					tabs[i].StateReason,
					tabs[i].Title,
					0, 0, 0,
				)
				tabs[i].RunState = sv.State
				tabs[i].MainRunState = sv.MainState
				if tabs[i].MainRunState == "" {
					tabs[i].MainRunState = sv.State
				}
				tabs[i].StateReason = sv.Reason
				tabs[i].ReviewKind = sv.ReviewKind
				tabs[i].ReviewTargetSeq = sv.ReviewTargetSeq
				if ct := titleOverrides[cid]; ct != "" {
					tabs[i].Title = ct
				}
			}
		} else {
			// Unbound/fresh tab (e.g. blocked on folder trust dialog or SSH askpass before transcript exists).
			sv := m.resolveUnifiedSessionState(
				"",
				tabs[i].WTPID,
				stateIdle,
				"",
				0,
				tabs[i].RunState,
				tabs[i].StateReason,
				tabs[i].Title,
				0, 0, 0,
			)
			tabs[i].RunState = sv.State
			tabs[i].MainRunState = sv.MainState
			if tabs[i].MainRunState == "" {
				tabs[i].MainRunState = sv.State
			}
			tabs[i].StateReason = sv.Reason
			tabs[i].ReviewKind = sv.ReviewKind
			tabs[i].ReviewTargetSeq = sv.ReviewTargetSeq
		}
		if m.authPrompts != nil && tabs[i].WTPID != 0 {
			tabs[i].HasPendingAuth = m.authPrompts.GetForWT(tabs[i].WTPID) != nil
		}
		if m.queues != nil {
			tabs[i].PendingQueueCount = m.queues.CountReadOnly(tabs[i].ConversationID, tabs[i].WTPID)
		}
		var inputMs int64
		if tIn, ok := inputSnapshot[tabs[i].WTPID]; ok && !tIn.IsZero() {
			inputMs = tIn.UnixMilli()
		}
		var startMs int64
		if i < len(tabStartByIdx) && !tabStartByIdx[i].IsZero() {
			startMs = tabStartByIdx[i].UnixMilli()
		}
		tabs[i].StartedAt = startMs
		var clearedMs int64
		if b, ok := savedBindings[tabs[i].WTPID]; ok && b.Cleared && !b.ClearedAt.IsZero() {
			clearedMs = b.ClearedAt.UnixMilli()
		}
		bestMs := convMs
		if inputMs > bestMs {
			bestMs = inputMs
		}
		if tabs[i].ConversationID == "" {
			if clearedMs > bestMs {
				bestMs = clearedMs
			}
			if startMs > bestMs {
				bestMs = startMs
			}
		} else if bestMs == 0 {
			bestMs = startMs
		}
		tabs[i].LastActiveAt = bestMs
	}

	if m.astudio != nil {
		atabs, aconvs := m.astudio.ListTabsAndConversations()
		for i := range atabs {
			if ct := titleOverrides[atabs[i].ConversationID]; ct != "" {
				atabs[i].Title = ct
			}
		}
		for i := range aconvs {
			if ct := titleOverrides[aconvs[i].ConversationID]; ct != "" {
				aconvs[i].Title = ct
			}
		}
		if len(atabs) > 0 {
			tabs = append(tabs, atabs...)
		}
		if len(aconvs) > 0 {
			convs = append(convs, aconvs...)
		}
	}

	if m.sessionMeta != nil {
		nowMetaMs := time.Now().UnixMilli()
		for i := range tabs {
			if tabs[i].Provider == providerAStudio {
				continue
			}
			if tabs[i].ConversationID != "" {
				upd := SessionMetaUpdate{Provider: tabs[i].Provider}
				if tabs[i].Cwd != "" {
					upd.Cwd = tabs[i].Cwd
					upd.CwdSource = cwdSourceTab
					upd.CwdUpdatedAt = nowMetaMs
				}
				if tabs[i].AgyPID != 0 &&
					!m.sessionMeta.HasLaunchAtOrAbove(tabs[i].ConversationID, tabs[i].WTPID, launchSourceProcTree) &&
					!m.sessionMeta.IsProcTreeNegCached(tabs[i].WTPID, tabs[i].AgyPID, nowMetaMs) {
					if ptCmd, ptArgs, ok := captureLaunchFromProcTree(tabs[i].AgyPID, tabs[i].WTPID, tabs[i].Provider); ok {
						upd.LaunchCmd = ptCmd
						upd.LaunchArgs = ptArgs
						upd.LaunchSource = launchSourceProcTree
						upd.LaunchUpdatedAt = nowMetaMs
						upd.HasLaunch = true
					} else {
						m.sessionMeta.MarkProcTreeNegCached(tabs[i].WTPID, tabs[i].AgyPID, nowMetaMs)
					}
				}
				if upd.Cwd != "" || upd.HasLaunch {
					m.sessionMeta.Upsert(tabs[i].ConversationID, tabs[i].WTPID, upd)
				}
			}
			tabs[i].ResumeMetaView = m.sessionMeta.BuildResumeMetaView(tabs[i].ConversationID, tabs[i].WTPID, tabs[i].Cwd, cwdSourceTab)
		}
		for i := range convs {
			if convs[i].Provider == providerAStudio {
				continue
			}
			if convs[i].Cwd == "" {
				if rec, ok := m.sessionMeta.Get(convs[i].ConversationID, convs[i].BoundPID); ok && rec.Cwd != "" {
					convs[i].Cwd = rec.Cwd
				}
			}
			// P2-1: only pass genuine transcript CWD as cwdSourceTranscript so tab/api CWDs are never promoted.
			trCwd := transcriptCwdByID[convs[i].ConversationID]
			trSrc := ""
			if trCwd != "" {
				trSrc = cwdSourceTranscript
			}
			convs[i].ResumeMetaView = m.sessionMeta.BuildResumeMetaView(convs[i].ConversationID, convs[i].BoundPID, trCwd, trSrc)
		}
	}

	return tabs, convs
}

// listLiveTabsOnly returns currently live terminal tabs with cached bindings, hook state,
// cached transcript state, and telemetry activity (running subagents/tasks/timers),
// bypassing full conversation history scanning so latency stays low while 4s tabs_only polls
// stay 100% consistent with full list refreshes (preventing running<->idle oscillation).
func (m *agyManager) listLiveTabsOnly(getCachedTitle func(uint32) string) []AgyTabSummary {
	return m.listLiveTabsInternal(getCachedTitle, true)
}

// listLiveTabsEnriched returns live terminal tabs enriched with Alias, Role, and MentionLabel
// so HTTP /api/agy/conversations?tabs_only=1, collab_roundtable, and internal peer/fed callers
// always read from one single source of truth.
func (m *agyManager) listLiveTabsEnriched(getCachedTitle func(uint32) string) []AgyTabSummary {
	return m.listLiveTabsInternal(getCachedTitle, true)
}

func (m *agyManager) enrichTabsWithAliasesAndRoles(tabs []AgyTabSummary) {
	if m == nil || len(tabs) == 0 {
		return
	}
	if m.aliases != nil {
		for i := range tabs {
			tabs[i].Alias = m.aliases.Get(tabs[i].ConversationID, tabs[i].WTPID)
		}
	}
	if m.roles != nil {
		for i := range tabs {
			tabs[i].Role = m.roles.GetSummary(tabs[i].ConversationID, tabs[i].WTPID)
		}
	}
	assignBlankTabMentionLabels(tabs)
}

// listLiveTabsLightweight returns live terminal tabs without transcript/telemetry hydration,
// used by hot send-path alias/mention lookup and search candidate discovery.
func (m *agyManager) listLiveTabsLightweight(getCachedTitle func(uint32) string) []AgyTabSummary {
	return m.listLiveTabsInternal(getCachedTitle, false)
}

var listLiveSessionsForTabsFn = listLiveSessions

func (m *agyManager) listLiveTabsInternal(getCachedTitle func(uint32) string, includeActivity bool) []AgyTabSummary {
	liveSessions := listLiveSessionsForTabsFn()
	m.syncAutoRetryStates(liveSessions)
	m.mu.RLock()
	bindings := make(map[uint32]agyBinding, len(m.bindingsByWT))
	for pid, b := range m.bindingsByWT {
		bindings[pid] = b
	}
	customTitles := make(map[string]string, len(m.customTitles))
	for cid, ct := range m.customTitles {
		customTitles[cid] = ct
	}
	m.mu.RUnlock()

	agentByWT := m.detectLiveAgentsFast(liveSessions, bindings)

	tabs := make([]AgyTabSummary, 0, len(liveSessions))
	for _, ls := range liveSessions {
		b, hasBind := bindings[ls.Info.PID]
		convID := ""
		prov := ""
		bindSrc := ""
		hasAgy := false
		hookRunState := ""
		hookStateReason := ""
		var agyPID uint32
		if hasBind && !b.Cleared && isValidConvID(b.ConversationID) &&
			sameSessionStart(b.SessionStartedAt, ls.Info.StartedAt) &&
			!isSubagentTranscript(b.ConversationID) &&
			(b.AgentPID == 0 || isProcessAlive(b.AgentPID)) {
			convID = b.ConversationID
			prov = b.Provider
			bindSrc = b.Source
			agyPID = b.AgentPID
			if agyPID == 0 {
				agyPID = b.AgyPID
			}
			hasAgy = true
			if b.RunState != "" {
				hookRunState, hookStateReason = freshHookRunStateWithReason(b.RunState, b.StateReason, b.UpdatedAt)
			}
		} else if ap, ok := agentByWT[ls.Info.PID]; ok && ap.PID != 0 && isProcessAlive(ap.PID) {
			hasAgy = true
			agyPID = ap.PID
			prov = ap.Provider
			if hasBind && b.Cleared && sameSessionStart(b.SessionStartedAt, ls.Info.StartedAt) {
				bindSrc = b.Source
			}
		}
		liveT := m.liveTitle(ls.Info.PID, getCachedTitle)
		stateTitle := strings.TrimSpace(ls.Info.Title)
		if stateTitle == "" || isGenericShellTitle(stateTitle) {
			stateTitle = liveT
		}
		title := ""
		if convID != "" {
			title = customTitles[convID]
		}
		if title == "" {
			title = stateTitle
		}
		if title == "" {
			title = ls.Info.Title
		}
		if title == "" {
			title = ls.File.Title
		}
		cwd := ls.Info.Cwd
		if cwd == "" {
			cwd = ls.File.Cwd
		}
		tState := stateIdle
		tReason := ""
		tSeq := 0
		tReviewTargetSeq := 0
		var tFileSize int64
		rt, rs, wt := 0, 0, 0
		var activeTimers []AgyTimerSummary
		var activeTasks []AgyTaskSummary
		if includeActivity && convID != "" {
			if _, tp := resolveSessionPath(convID); tp != "" {
				if fi, serr := os.Stat(tp); serr == nil && !fi.IsDir() {
					meta := m.summarizeConversationMetaCached(convID, fi)
					tState = meta.RunState
					tReason = meta.StateReason
					tSeq = meta.StateSeq
					tReviewTargetSeq = meta.ReviewTargetSeq
					tFileSize = fi.Size()
				}
			}
			if m.telemetry != nil {
				rt, rs, wt, activeTimers, activeTasks = m.telemetry.getActivityCountsAndActiveItems(convID)
			}
		}
		sv := m.resolveUnifiedSessionStateWithReviewTarget(
			convID, ls.Info.PID,
			tState, tReason, tSeq, tReviewTargetSeq, tFileSize,
			hookRunState, hookStateReason, stateTitle,
			rt, rs, wt,
		)
		var startedMs int64
		if !ls.Info.StartedAt.IsZero() {
			startedMs = ls.Info.StartedAt.UnixMilli()
		}
		mainRunState := sv.MainState
		if mainRunState == "" {
			mainRunState = sv.State
		}
		hasPendingAuth := m.authPrompts != nil && ls.Info.PID != 0 && m.authPrompts.GetForWT(ls.Info.PID) != nil
		pendingQueueCount := 0
		if m.queues != nil {
			pendingQueueCount = m.queues.CountReadOnly(convID, ls.Info.PID)
		}
		tabs = append(tabs, AgyTabSummary{
			WTPID:             ls.Info.PID,
			AgyPID:            agyPID,
			HasAgy:            hasAgy,
			Headless:          ls.Info.Headless,
			Provider:          prov,
			Title:             title,
			Cwd:               cwd,
			ConversationID:    convID,
			BindSource:        bindSrc,
			RunState:          sv.State,
			MainRunState:      mainRunState,
			RunningSubagents:  rs,
			RunningTasks:      rt,
			WaitingTimers:     wt,
			HasPendingAuth:    hasPendingAuth,
			PendingQueueCount: pendingQueueCount,
			StateReason:       sv.Reason,
			StateSeq:          sv.Seq,
			ReviewKind:        sv.ReviewKind,
			ReviewTargetSeq:   sv.ReviewTargetSeq,
			ActiveTimers:      activeTimers,
			ActiveTasks:       activeTasks,
			StartedAt:         startedMs,
			LastActiveAt:      ls.Info.LastActivity.UnixMilli(),
		})
	}
	if m.astudio != nil {
		atabs, _ := m.astudio.ListTabsAndConversations()
		for i := range atabs {
			if ct := customTitles[atabs[i].ConversationID]; ct != "" {
				atabs[i].Title = ct
			}
		}
		if len(atabs) > 0 {
			tabs = append(tabs, atabs...)
		}
	}
	m.enrichTabsWithAliasesAndRoles(tabs)
	return tabs
}

func (m *agyManager) activeTabsSnapshotForTeam() []AgyTabSummary {
	type cand struct {
		tab       AgyTabSummary
		knownLive bool
	}
	m.mu.RLock()
	cands := make([]cand, 0, len(m.bindingsByWT))
	for pid, b := range m.bindingsByWT {
		if b.Cleared || !isValidConvID(b.ConversationID) {
			continue
		}
		title, knownLive := m.liveTitleByWT[pid]
		if ct := m.customTitles[b.ConversationID]; ct != "" {
			title = ct
		}
		cands = append(cands, cand{
			tab: AgyTabSummary{
				WTPID:          pid,
				HasAgy:         true,
				Provider:       b.Provider,
				Title:          title,
				ConversationID: b.ConversationID,
			},
			knownLive: knownLive,
		})
	}
	customTitles := make(map[string]string, len(m.customTitles))
	for cid, ct := range m.customTitles {
		customTitles[cid] = ct
	}
	m.mu.RUnlock()

	out := make([]AgyTabSummary, 0, len(cands))
	for _, c := range cands {
		if !c.knownLive && !isProcessAlive(c.tab.WTPID) {
			continue
		}
		if m.aliases != nil {
			c.tab.Alias = m.aliases.Get(c.tab.ConversationID, c.tab.WTPID)
		}
		out = append(out, c.tab)
	}
	if m.astudio != nil {
		atabs, _ := m.astudio.ListTabsAndConversations()
		for i := range atabs {
			if ct := customTitles[atabs[i].ConversationID]; ct != "" {
				atabs[i].Title = ct
			}
			if m.aliases != nil {
				atabs[i].Alias = m.aliases.Get(atabs[i].ConversationID, atabs[i].WTPID)
			}
			out = append(out, atabs[i])
		}
	}
	return out
}

func (m *agyManager) computeTeamForSession(convID string) *SessionTeamInfo {
	if m == nil || m.teams == nil || !isValidConvID(convID) {
		return nil
	}
	teams := m.teams.ComputeTeams(m.activeTabsSnapshotForTeam(), time.Now())
	if teams == nil {
		return nil
	}
	return teams[convID]
}

var errWriteTargetConflict = errors.New("write target conflict")

// resolveWriteTarget strictly validates the live terminal write target for /api/agy/send,
// /api/agy/answer, /api/agy/queue (steer), and WS send frames.
// It NEVER falls back to an unverified client reqPID when the tab has exited to a plain shell,
// been /clear'd, or switched to another conversation.
func (m *agyManager) resolveWriteTarget(reqConvID string, reqPID uint32, getCachedTitle func(uint32) string) (string, uint32, error) {
	reqConvID = strings.TrimSpace(reqConvID)
	if reqConvID != "" && !isValidConvID(reqConvID) {
		return "", 0, fmt.Errorf("%w: 无效的 conversation_id", errWriteTargetConflict)
	}
	if isValidConvID(reqConvID) {
		resolvedCID, resolvedPID, _ := m.resolveBindingFast(reqConvID, int(reqPID), getCachedTitle)
		if resolvedPID != 0 && resolvedCID == reqConvID {
			return resolvedCID, resolvedPID, nil
		}
		if reqPID != 0 {
			// Check whether reqConvID is actually live on a different tab rather than writing to stale reqPID.
			altCID, altPID, _ := m.resolveBindingFast(reqConvID, 0, getCachedTitle)
			if altPID != 0 && altCID == reqConvID {
				return altCID, altPID, nil
			}
			if resolvedPID != 0 && resolvedCID != reqConvID {
				return "", 0, fmt.Errorf("%w: 该终端标签已切换或已重置对话，请刷新后再发送", errWriteTargetConflict)
			}
		}
		return "", 0, fmt.Errorf("%w: 该对话未绑定活跃终端标签，请先点击「恢复到终端」", errWriteTargetConflict)
	}

	if reqPID == 0 {
		return "", 0, fmt.Errorf("%w: 缺少目标会话或终端标签", errWriteTargetConflict)
	}
	resolvedCID, resolvedPID, _ := m.resolveBindingFast("", int(reqPID), getCachedTitle)
	if resolvedPID == 0 {
		return "", 0, fmt.Errorf("%w: 该终端标签未运行 AI 对话进程，已阻止写入裸终端", errWriteTargetConflict)
	}
	return resolvedCID, resolvedPID, nil
}

// ErrBrokerAckTimeout signals that msgIn bytes were already written to the broker socket
// before the trailing msgPong confirmation barrier failed/timed out. Callers must NOT
// automatically re-send or reinsert the prompt to avoid duplicate execution.
var ErrBrokerAckTimeout = errors.New("broker write ack timeout")

var (
	wtWriteLocksMu sync.Mutex
	wtWriteLocks   = make(map[uint32]*sync.Mutex)
)

func lockWTWrite(wtPID uint32) func() {
	wtWriteLocksMu.Lock()
	mu, ok := wtWriteLocks[wtPID]
	if !ok {
		if len(wtWriteLocks) > 256 {
			// Prune idle entries belonging to dead sessions to keep map bounded.
			live := make(map[uint32]bool)
			for _, sf := range loadLiveSessionFiles() {
				live[sf.PID] = true
			}
			for pid, m := range wtWriteLocks {
				if !live[pid] && m.TryLock() {
					m.Unlock()
					delete(wtWriteLocks, pid)
				}
			}
		}
		mu = &sync.Mutex{}
		wtWriteLocks[wtPID] = mu
	}
	wtWriteLocksMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

const (
	maxBracketedPasteChunkBytes = 1024
	maxDirectPromptBytes        = 128 * 1024
	pasteChunkPaceDelay         = 15 * time.Millisecond
	maxTotalPastePaceDelay      = 400 * time.Millisecond
	minPostPasteSubmitDelay     = 120 * time.Millisecond
	maxPostPasteSubmitDelay     = 800 * time.Millisecond
	minBrokerSendTimeout        = 8 * time.Second
	maxBrokerSendTimeout        = 45 * time.Second
	perStepBrokerTimeout        = 10 * time.Second
	minFinalStepTimeout         = 3 * time.Second
)

type brokerWriteStep struct {
	data      []byte
	waitAfter time.Duration
}

func postPasteSubmitDelay(byteLen, newlines int) time.Duration {
	if byteLen < 0 {
		byteLen = 0
	}
	if newlines < 0 {
		newlines = 0
	}
	delay := minPostPasteSubmitDelay +
		time.Duration(byteLen/512)*25*time.Millisecond +
		time.Duration(newlines)*8*time.Millisecond
	if delay < minPostPasteSubmitDelay {
		return minPostPasteSubmitDelay
	}
	if delay > maxPostPasteSubmitDelay {
		return maxPostPasteSubmitDelay
	}
	return delay
}

func defaultChunkWaitAfter(ch []byte) time.Duration {
	if bytes.HasSuffix(ch, []byte("\x1b[201~")) || len(ch) > 2048 {
		return postPasteSubmitDelay(len(ch), bytes.Count(ch, []byte("\n")))
	}
	return 100 * time.Millisecond
}

func splitUTF8Chunks(s string, maxBytes int) []string {
	if s == "" {
		return nil
	}
	if maxBytes <= 0 || len(s) <= maxBytes {
		return []string{s}
	}
	parts := make([]string, 0, (len(s)+maxBytes-1)/maxBytes)
	for start := 0; start < len(s); {
		end := start + maxBytes
		if end >= len(s) {
			end = len(s)
		} else {
			// A valid UTF-8 rune is at most utf8.UTFMax (4) bytes long, so bound the
			// backward scan to 3 bytes; if still not a RuneStart, the input contains
			// invalid continuation bytes and cutting at start+maxBytes avoids O(N*maxBytes).
			minEnd := end - (utf8.UTFMax - 1)
			if minEnd < start {
				minEnd = start
			}
			scan := end
			for scan > minEnd && !utf8.RuneStart(s[scan]) {
				scan--
			}
			if scan > start && utf8.RuneStart(s[scan]) {
				end = scan
			} else if scan == start {
				_, sz := utf8.DecodeRuneInString(s[start:])
				if sz <= 0 {
					sz = 1
				}
				end = start + sz
			}
		}
		parts = append(parts, s[start:end])
		start = end
	}
	return parts
}

func buildBracketedPasteSteps(normalized string, submit []byte) []brokerWriteStep {
	parts := splitUTF8Chunks(normalized, maxBracketedPasteChunkBytes)
	if len(parts) == 0 {
		if len(submit) > 0 {
			return []brokerWriteStep{{data: submit}}
		}
		return nil
	}
	newlines := strings.Count(normalized, "\n")
	submitWait := postPasteSubmitDelay(len(normalized), newlines)
	steps := make([]brokerWriteStep, 0, len(parts)+1)
	if len(parts) == 1 {
		pasted := make([]byte, 0, len("\x1b[200~")+len(parts[0])+len("\x1b[201~"))
		pasted = append(pasted, "\x1b[200~"...)
		pasted = append(pasted, parts[0]...)
		pasted = append(pasted, "\x1b[201~"...)
		steps = append(steps, brokerWriteStep{data: pasted, waitAfter: submitWait})
	} else {
		// Cap cumulative inter-chunk pacing so large 64KB+ pastes rely primarily on
		// real msgPong backpressure instead of burning seconds on synthetic sleeps.
		pace := pasteChunkPaceDelay
		if interChunks := len(parts) - 1; interChunks > 0 && time.Duration(interChunks)*pace > maxTotalPastePaceDelay {
			pace = maxTotalPastePaceDelay / time.Duration(interChunks)
		}
		for i, part := range parts {
			var buf []byte
			wait := pace
			switch i {
			case 0:
				buf = make([]byte, 0, len("\x1b[200~")+len(part))
				buf = append(buf, "\x1b[200~"...)
				buf = append(buf, part...)
			case len(parts) - 1:
				buf = make([]byte, 0, len(part)+len("\x1b[201~"))
				buf = append(buf, part...)
				buf = append(buf, "\x1b[201~"...)
				wait = submitWait
			default:
				buf = []byte(part)
			}
			steps = append(steps, brokerWriteStep{data: buf, waitAfter: wait})
		}
	}
	if len(submit) > 0 {
		steps = append(steps, brokerWriteStep{data: submit})
	}
	return steps
}

// sendToWTBroker injects bytes into a live wt-mirror session's ConPTY via its internal TCP broker.
// Writes to the same wtPID are serialized atomically so multi-chunk bracketed pastes never interleave.
func sendToWTBroker(wtPID uint32, chunks ...[]byte) error {
	steps := make([]brokerWriteStep, 0, len(chunks))
	for _, ch := range chunks {
		if len(ch) == 0 {
			continue
		}
		steps = append(steps, brokerWriteStep{
			data:      ch,
			waitAfter: defaultChunkWaitAfter(ch),
		})
	}
	return sendStepsToWTBroker(wtPID, steps...)
}

func sendStepsToWTBroker(wtPID uint32, steps ...brokerWriteStep) error {
	unlock := lockWTWrite(wtPID)
	defer unlock()

	var target *liveSession
	for _, s := range listLiveSessions() {
		if s.Info.PID == wtPID {
			cp := s
			target = &cp
			break
		}
	}
	if target == nil {
		return fmt.Errorf("未找到活跃终端会话 PID=%d", wtPID)
	}
	return sendStepsToBrokerAddr(target.File.Addr, target.File.Token, steps...)
}

// sendToBrokerAddr writes input chunks to a local broker with per-chunk msgPong barriers.
func sendToBrokerAddr(addr, token string, chunks ...[]byte) error {
	steps := make([]brokerWriteStep, 0, len(chunks))
	for _, ch := range chunks {
		if len(ch) == 0 {
			continue
		}
		steps = append(steps, brokerWriteStep{
			data:      ch,
			waitAfter: defaultChunkWaitAfter(ch),
		})
	}
	return sendStepsToBrokerAddr(addr, token, steps...)
}

// sendStepsToBrokerAddr writes input steps to a local broker and waits for a msgPong barrier
// after every step BEFORE sleeping step.waitAfter. Because the broker processes msgIn and
// msgPing strictly serially in one goroutine, the post-write settle delay (e.g. between
// \x1b[201~ and \r) is guaranteed to start only after ConPTY WriteFile has actually returned,
// preventing slow multi-KB pastes from arriving glued to the trailing Enter.
func sendStepsToBrokerAddr(addr, token string, steps ...brokerWriteStep) error {
	active := make([]brokerWriteStep, 0, len(steps))
	totalBytes := 0
	var totalWait time.Duration
	for _, st := range steps {
		if len(st.data) == 0 {
			continue
		}
		active = append(active, st)
		totalBytes += len(st.data)
	}
	if len(active) == 0 {
		return nil
	}
	for i := 0; i < len(active)-1; i++ {
		if active[i].waitAfter > 0 {
			totalWait += active[i].waitAfter
		}
	}

	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return fmt.Errorf("连接终端 broker 失败: %w", err)
	}
	defer conn.Close()

	overallTimeout := minBrokerSendTimeout + totalWait + time.Duration(totalBytes/256)*250*time.Millisecond
	if overallTimeout < minBrokerSendTimeout {
		overallTimeout = minBrokerSendTimeout
	}
	if overallTimeout > maxBrokerSendTimeout {
		overallTimeout = maxBrokerSendTimeout
	}
	overallDeadline := time.Now().Add(overallTimeout)

	authDeadline := time.Now().Add(4 * time.Second)
	if authDeadline.After(overallDeadline) {
		authDeadline = overallDeadline
	}
	_ = conn.SetDeadline(authDeadline)

	authPayload, _ := json.Marshal(authRequest{
		Token:    token,
		ReadOnly: false,
		NoSnap:   true,
		NoOut:    true,
		Client:   "agy-chat",
	})
	if err := writeFrame(conn, msgAuth, authPayload); err != nil {
		return err
	}
	ftyp, _, err := readFrame(conn)
	if err != nil || ftyp != msgAuthOK {
		return fmt.Errorf("终端 broker 认证失败")
	}

	// Clear socket read deadline before spawning the reader goroutine; per-step timeouts
	// are enforced via write deadlines + select timers so the reader never suffers stale
	// deadline races across step transitions or settle waits.
	_ = conn.SetReadDeadline(time.Time{})

	type brokerPongEvent struct {
		token string
		err   error
	}
	pongCh := make(chan brokerPongEvent, 16)
	readerStop := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[agy] recovered panic in broker pong reader: %v", r)
			}
			close(readerDone)
		}()
		for {
			ft, fp, rerr := readFrame(conn)
			if rerr != nil {
				select {
				case pongCh <- brokerPongEvent{err: rerr}:
				case <-readerStop:
				}
				return
			}
			if ft == msgPong {
				select {
				case pongCh <- brokerPongEvent{token: string(fp)}:
				case <-readerStop:
					return
				}
			}
		}
	}()
	defer func() {
		close(readerStop)
		_ = conn.Close()
		<-readerDone
	}()

	wroteAny := false
	for i, st := range active {
		isLast := i == len(active)-1
		remaining := time.Until(overallDeadline)
		if remaining <= 0 {
			if isLast && wroteAny {
				// All preceding paste chunks (including \x1b[201~) already landed; grant a short
				// final window so the trailing submit key (\r / Alt+M) is not starved.
				remaining = minFinalStepTimeout
			} else if wroteAny {
				return fmt.Errorf("%w: 终端写入超过总时限", ErrBrokerAckTimeout)
			} else {
				return fmt.Errorf("终端写入超时")
			}
		}
		stepTimeout := perStepBrokerTimeout
		if stepTimeout > remaining {
			stepTimeout = remaining
		}
		if isLast && wroteAny && stepTimeout < minFinalStepTimeout {
			stepTimeout = minFinalStepTimeout
		}
		_ = conn.SetWriteDeadline(time.Now().Add(stepTimeout))

		if err := writeFrame(conn, msgIn, st.data); err != nil {
			if wroteAny {
				return fmt.Errorf("%w: 终端分块写入中断: %v", ErrBrokerAckTimeout, err)
			}
			return err
		}
		wroteAny = true

		// Barrier after every step: wait for broker msgPong so b.pty.Write(st.data) is
		// guaranteed to have completed before any inter-step settle delay or subsequent step.
		ackToken := fmt.Sprintf("ack-%d", i)
		if err := writeFrame(conn, msgPing, []byte(ackToken)); err != nil {
			return fmt.Errorf("%w: 发送终端确认屏障失败: %v", ErrBrokerAckTimeout, err)
		}
		stepTimer := time.NewTimer(stepTimeout)
		for {
			var ev brokerPongEvent
			select {
			case ev = <-pongCh:
			case <-stepTimer.C:
				return fmt.Errorf("%w: 等待终端写入确认超时", ErrBrokerAckTimeout)
			}
			if ev.err != nil {
				stepTimer.Stop()
				return fmt.Errorf("%w: 等待终端写入确认失败: %v", ErrBrokerAckTimeout, ev.err)
			}
			if ev.token == ackToken {
				break
			}
		}
		if !stepTimer.Stop() {
			select {
			case <-stepTimer.C:
			default:
			}
		}

		if !isLast && st.waitAfter > 0 {
			wait := st.waitAfter
			// If this is an intermediate paste chunk (not the pre-submit settle wait),
			// trim synthetic pacing when overall budget is nearly exhausted; always preserve
			// the pre-submit settle wait right before the final step, exiting early on disconnect.
			if i+1 < len(active)-1 {
				if rem := time.Until(overallDeadline); rem <= minFinalStepTimeout {
					wait = 0
				} else if avail := rem - minFinalStepTimeout; wait > avail {
					wait = avail
				}
			}
			if wait > 0 {
				waitTimer := time.NewTimer(wait)
				select {
				case <-waitTimer.C:
				case <-readerDone:
					waitTimer.Stop()
					return fmt.Errorf("%w: 终端写入等待期间连接断开", ErrBrokerAckTimeout)
				}
			}
		}
	}
	return nil
}

// sanitizeBracketedPaste strips ESC / Bracketed Paste end markers and unsafe C0 control bytes
// so user text can never escape \x1b[200~...\x1b[201~ and inject raw terminal keystrokes.
func sanitizeBracketedPaste(text string) string {
	s := strings.ReplaceAll(text, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, "\x1b[200~", "")
	s = strings.ReplaceAll(s, "\x1b[201~", "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (m *agyManager) resolveProviderForTarget(convID string, wtPID uint32) string {
	if isValidConvID(convID) {
		prov, _ := splitConvID(convID)
		if prov != "" && prov != providerAgy {
			return prov
		}
	}
	if m != nil && wtPID != 0 {
		m.mu.RLock()
		b, ok := m.bindingsByWT[wtPID]
		m.mu.RUnlock()
		if ok && strings.TrimSpace(b.Provider) != "" {
			return strings.TrimSpace(b.Provider)
		}
	}
	if isValidConvID(convID) {
		prov, _ := splitConvID(convID)
		return prov
	}
	return ""
}

// Test hook for direct prompt delivery (/api/agy/send and /ws/agy/chat).
var directSendPromptFn = sendAgyPrompt

// sendAgyPrompt sends a chat message into an agy ConPTY tab using UTF-8-safe chunked
// Bracketed Paste with per-chunk PTY-write barriers and adaptive post-paste settle delay.
// When steer=true, submits with Alt+M (ESC + 'm') so agy treats it as an immediate mid-turn steer
// instead of queuing behind the active turn.
func sendAgyPrompt(wtPID uint32, text string, steer bool) error {
	normalized := strings.TrimRight(sanitizeBracketedPaste(text), "\n")
	if normalized == "" {
		return fmt.Errorf("消息内容为空")
	}
	if len(normalized) > maxDirectPromptBytes {
		return fmt.Errorf("消息内容超过单次发送上限 (%d KB)", maxDirectPromptBytes/1024)
	}
	submit := []byte("\r")
	if steer {
		submit = []byte{0x1b, 'm'} // Alt+M
	}
	return sendStepsToWTBroker(wtPID, buildBracketedPasteSteps(normalized, submit)...)
}

type agyAnswerItem struct {
	SelectedIndices []int  `json:"selected_indices"`
	UseOther        bool   `json:"use_other"`
	OtherText       string `json:"other_text"`
}

const (
	maxAnswerQuestions = 16
	maxAnswerOptionIdx = 64
	maxAnswerChunks    = 128
)

// sendAgyQuestionAnswers translates structured single-select / multi-select / "Other" custom text answers
// into exact ConPTY keystrokes for agy CLI's interactive ask_question picker.
func sendAgyQuestionAnswers(wtPID uint32, questions []AgyQuestion, answers []agyAnswerItem) error {
	if len(answers) == 0 {
		return fmt.Errorf("未选择任何选项")
	}
	if len(answers) > maxAnswerQuestions {
		return fmt.Errorf("回答题数超过上限 (%d)", maxAnswerQuestions)
	}
	var steps []brokerWriteStep
	downStep := brokerWriteStep{data: []byte("\x1b[B"), waitAfter: 100 * time.Millisecond}
	enterStep := brokerWriteStep{data: []byte("\r"), waitAfter: 100 * time.Millisecond}
	spaceStep := brokerWriteStep{data: []byte(" "), waitAfter: 100 * time.Millisecond}

	for qi, ans := range answers {
		var q AgyQuestion
		if qi < len(questions) {
			q = questions[qi]
		}
		optCount := len(q.Options)
		if optCount > maxAnswerOptionIdx {
			optCount = maxAnswerOptionIdx
		}
		otherText := strings.TrimSpace(sanitizeBracketedPaste(ans.OtherText))
		useOther := ans.UseOther || otherText != ""

		if !q.IsMultiSelect {
			// Single-select: navigate down to chosen index (or optCount for "Other") and press Enter.
			maxIdx := optCount
			if maxIdx <= 0 {
				maxIdx = maxAnswerOptionIdx
			}
			targetIdx := 0
			if useOther {
				targetIdx = optCount
			} else if len(ans.SelectedIndices) > 0 && ans.SelectedIndices[0] >= 0 {
				targetIdx = ans.SelectedIndices[0]
				if targetIdx > maxIdx {
					return fmt.Errorf("选项索引越界: %d", targetIdx)
				}
			}
			for step := 0; step < targetIdx; step++ {
				steps = append(steps, downStep)
				if len(steps) > maxAnswerChunks {
					return fmt.Errorf("按键序列超过安全上限")
				}
			}
			steps = append(steps, enterStep)
			if useOther && otherText != "" {
				pasteSteps := buildBracketedPasteSteps(otherText, []byte("\r"))
				if len(pasteSteps) > 0 {
					pasteSteps[len(pasteSteps)-1].waitAfter = 100 * time.Millisecond
				}
				steps = append(steps, pasteSteps...)
			}
		} else {
			// Multi-select: walk 0..optCount-1 toggling selected options with Space, then optional "Other", then Enter.
			selSet := make(map[int]bool, minInt(len(ans.SelectedIndices), optCount))
			for _, idx := range ans.SelectedIndices {
				if idx < 0 || idx >= optCount {
					continue
				}
				selSet[idx] = true
			}
			cur := 0
			for idx := 0; idx < optCount; idx++ {
				if selSet[idx] {
					for cur < idx {
						steps = append(steps, downStep)
						cur++
						if len(steps) > maxAnswerChunks {
							return fmt.Errorf("按键序列超过安全上限")
						}
					}
					steps = append(steps, spaceStep)
				}
			}
			if useOther && otherText != "" {
				for cur < optCount {
					steps = append(steps, downStep)
					cur++
					if len(steps) > maxAnswerChunks {
						return fmt.Errorf("按键序列超过安全上限")
					}
				}
				steps = append(steps, spaceStep)
				pasteSteps := buildBracketedPasteSteps(otherText, []byte("\r"))
				if len(pasteSteps) > 0 {
					pasteSteps[len(pasteSteps)-1].waitAfter = 100 * time.Millisecond
				}
				steps = append(steps, pasteSteps...)
			} else {
				steps = append(steps, enterStep)
			}
		}
		if len(steps) > maxAnswerChunks {
			return fmt.Errorf("按键序列超过安全上限")
		}
	}
	if len(questions) > 1 {
		if len(steps)+1 > maxAnswerChunks {
			return fmt.Errorf("按键序列超过安全上限")
		}
		// Multi-question pickers often show a final confirm screen; Enter submits it cleanly.
		steps = append(steps, enterStep)
	}
	if len(steps) == 0 {
		return fmt.Errorf("未选择任何选项")
	}
	steps[len(steps)-1].waitAfter = 0
	return sendStepsToWTBroker(wtPID, steps...)
}

func sendRawSecretToWTBroker(wtPID uint32, raw []byte) error {
	if wtPID == 0 || len(raw) == 0 {
		return fmt.Errorf("invalid secret write target")
	}
	return sendStepsToWTBroker(wtPID, brokerWriteStep{data: raw})
}

// sendSecretToWTBroker delivers a secret line via msgSecretIn so the target broker checks
// real-time PTY echo state atomically under ptyWriteMu right before writing to the PTY.
func sendSecretToWTBroker(wtPID uint32, raw []byte, confirmEchoOn bool) error {
	if wtPID == 0 || len(raw) == 0 {
		return fmt.Errorf("invalid secret write target")
	}
	var chosen *SessionFile
	for _, sf := range loadLiveSessionFiles() {
		if sf.PID == wtPID {
			cp := sf
			chosen = &cp
			break
		}
	}
	if chosen == nil {
		return fmt.Errorf("未找到目标终端会话 (PID %d)", wtPID)
	}
	return sendSecretToBrokerAddr(chosen.Addr, chosen.Token, raw, confirmEchoOn)
}

func sendSecretToBrokerAddr(addr, token string, raw []byte, confirmEchoOn bool) error {
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return fmt.Errorf("连接终端 broker 失败: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))

	authPayload, _ := json.Marshal(authRequest{
		Token:    token,
		ReadOnly: false,
		NoSnap:   true,
		NoOut:    true,
		Client:   "agy-secret",
	})
	if err := writeFrame(conn, msgAuth, authPayload); err != nil {
		return err
	}
	ftyp, _, err := readFrame(conn)
	if err != nil || ftyp != msgAuthOK {
		return fmt.Errorf("终端 broker 认证失败")
	}

	frameBuf := make([]byte, 1+len(raw))
	// Bit 0 = requireEchoDisabled (matches broker.go msgSecretIn).
	if !confirmEchoOn {
		frameBuf[0] = 0x01
	}
	copy(frameBuf[1:], raw)
	defer clear(frameBuf)

	if err := writeFrame(conn, msgSecretIn, frameBuf); err != nil {
		return err
	}
	const ackToken = "sec-ack"
	if err := writeFrame(conn, msgPing, []byte(ackToken)); err != nil {
		return err
	}
	for {
		ft, fp, rerr := readFrame(conn)
		if rerr != nil {
			return fmt.Errorf("等待终端凭据确认失败: %w", rerr)
		}
		if ft == msgSecretResp {
			resp := string(fp)
			if resp == "ok" {
				return nil
			}
			if strings.HasPrefix(resp, "echo_confirm_required") {
				return errAuthEchoConfirmReq
			}
			return fmt.Errorf("终端拒绝凭据写入 (%s)", resp)
		}
		if ft == msgPong && string(fp) == ackToken {
			// Legacy broker that does not understand msgSecretIn: fail-closed unless explicitly confirmed.
			if !confirmEchoOn {
				return errAuthEchoConfirmReq
			}
			return sendStepsToBrokerAddr(addr, token, brokerWriteStep{data: raw})
		}
	}
}

func sendAgyControl(wtPID uint32, control string) error {
	switch strings.ToLower(strings.TrimSpace(control)) {
	case "ctrl_c", "interrupt":
		return sendToWTBroker(wtPID, []byte{0x03})
	case "esc", "escape":
		return sendToWTBroker(wtPID, []byte{0x1b})
	case "enter":
		return sendToWTBroker(wtPID, []byte("\r"))
	case "yes":
		return sendToWTBroker(wtPID, []byte("y"), []byte("\r"))
	case "no":
		return sendToWTBroker(wtPID, []byte("n"), []byte("\r"))
	default:
		return fmt.Errorf("未知控制指令: %s", control)
	}
}

func isGenericShellTitle(title string) bool {
	t := strings.ToLower(strings.TrimSpace(title))
	if t == "" {
		return true
	}
	t = strings.TrimPrefix(t, "-")
	t = baseNameAnyOS(t)
	switch t {
	case "pwsh", "pwsh.exe", "powershell", "powershell.exe", "windows powershell",
		"cmd", "cmd.exe", "zsh", "bash", "sh", "fish", "dash", "ksh", "tcsh":
		return true
	}
	return false
}

func sanitizedHostName() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, r := range strings.TrimSpace(h) {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return truncateRunes(b.String(), 64)
}

func normalizeDownloadPath(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("缺少文件路径")
	}
	// Strip ONLY line-anchor fragment (#L10 or #L10-L20), preserving legitimate '#' in filenames
	// such as C#\Program.cs or issue#42.md.
	s = markdownLineFragRe.ReplaceAllString(s, "")
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", fmt.Errorf("无效的 file:// 链接: %w", err)
		}
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
			return "", fmt.Errorf("禁止访问网络共享 (UNC) 路径")
		}
		// url.Parse already percent-unescaped u.Path once; do NOT unescape a second time.
		p := u.Path
		// Windows: file:///D:/foo/bar -> /D:/foo/bar -> D:/foo/bar
		if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		s = p
	} else {
		if unesc, err := url.PathUnescape(s); err == nil {
			s = unesc
		}
	}
	s = strings.Trim(strings.TrimSpace(s), "\"'`")
	if strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, "//") {
		return "", fmt.Errorf("禁止访问 UNC 或设备路径")
	}
	if strings.ContainsRune(s, 0) {
		return "", fmt.Errorf("路径包含非法字符")
	}
	if runtime.GOOS == "windows" {
		// Reject NTFS Alternate Data Streams (any ':' other than drive letter C:).
		if len(s) >= 2 && s[1] == ':' {
			if strings.ContainsRune(s[2:], ':') {
				return "", fmt.Errorf("禁止访问 NTFS 备用数据流")
			}
		} else if strings.ContainsRune(s, ':') {
			return "", fmt.Errorf("路径包含非法冒号")
		}
		s = filepath.FromSlash(s)
	}
	cleaned := filepath.Clean(s)
	if strings.HasPrefix(cleaned, `\\`) || !filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("仅支持本地磁盘绝对路径")
	}
	return cleaned, nil
}

func pathWithinDir(target, dir string) bool {
	if dir == "" {
		return false
	}
	t := filepath.Clean(target)
	d := filepath.Clean(dir)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		t = strings.ToLower(t)
		d = strings.ToLower(d)
	}
	if t == d {
		return true
	}
	if !strings.HasSuffix(d, string(os.PathSeparator)) {
		d += string(os.PathSeparator)
	}
	return strings.HasPrefix(t, d)
}

func expandPathWithSymlinks(paths []string) []string {
	seen := make(map[string]bool, len(paths)*2)
	out := make([]string, 0, len(paths)*2)
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		cleaned := filepath.Clean(p)
		if !seen[cleaned] {
			seen[cleaned] = true
			out = append(out, cleaned)
		}
	}
	for _, p := range paths {
		add(p)
		if resolved, err := evalCanonicalPath(p); err == nil && resolved != "" {
			add(resolved)
		}
	}
	return out
}

// resolveCanonicalWithAncestors resolves p via evalCanonicalPath (including Windows NTFS
// directory junctions); if the leaf does not exist yet, walks up to the nearest existing
// ancestor, resolves its canonical path, and rejoins the remaining relative suffix.
func resolveCanonicalWithAncestors(absPath string) string {
	p := filepath.Clean(strings.TrimSpace(absPath))
	if p == "" {
		return ""
	}
	if resolved, err := evalCanonicalPath(p); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	} else if errors.Is(err, errCanonicalUNCPath) {
		return ""
	}
	var suffix []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
		if resolved, err := evalCanonicalPath(cur); err == nil && resolved != "" {
			parts := make([]string, 0, len(suffix)+1)
			parts = append(parts, filepath.Clean(resolved))
			for i := len(suffix) - 1; i >= 0; i-- {
				parts = append(parts, suffix[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		} else if errors.Is(err, errCanonicalUNCPath) {
			return ""
		}
	}
	return resolvePathWithAncestorSymlinks(absPath, "")
}

// isSafeInlinePreviewImageExt allowlists raster image extensions that may be served with
// Content-Disposition: inline (with sandbox CSP) for native browser full-resolution viewing.
// Active/scriptable formats such as .svg, .html, and .xml are intentionally excluded.
func isSafeInlinePreviewImageExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".avif":
		return true
	default:
		return false
	}
}

// hasSystemGeneratedPathSegment reports whether any path segment equals ".system_generated"
// (case-insensitive across Windows/Unix) to prevent access to internal runtime logs/transcripts.
func hasSystemGeneratedPathSegment(p string) bool {
	norm := strings.ToLower(strings.ReplaceAll(filepath.ToSlash(filepath.Clean(p)), `\`, "/"))
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".system_generated" {
			return true
		}
	}
	return false
}

// allowedAgentArtifactExemptRoot checks whether canonicalPath (already resolved via EvalSymlinks)
// falls strictly inside one of the 3 trusted user artifact directories under home without any
// ".system_generated" path segment, returning the corresponding parent root name (".gemini" or ".claude")
// whose directory-level denylist entry may be exempted while still enforcing all filename/ext guards.
func allowedAgentArtifactExemptRoot(canonicalPath, home string) string {
	cp := strings.TrimSpace(canonicalPath)
	h := strings.TrimSpace(home)
	if cp == "" || h == "" || strings.HasPrefix(cp, `\\`) {
		return ""
	}
	if hasSystemGeneratedPathSegment(cp) {
		return ""
	}
	homeCandidates := expandPathWithSymlinks([]string{h})
	type rootSpec struct {
		exemptName string
		rawRoots   []string
	}
	var specs []rootSpec
	var geminiRoots, claudeRoots []string
	for _, hc := range homeCandidates {
		geminiRoots = append(geminiRoots,
			filepath.Join(hc, ".gemini", "antigravity-cli", "brain"),
			filepath.Join(hc, ".gemini", "antigravity", "brain"),
		)
		claudeRoots = append(claudeRoots,
			filepath.Join(hc, ".claude", "plans"),
		)
	}
	specs = append(specs,
		rootSpec{exemptName: ".gemini", rawRoots: expandPathWithSymlinks(geminiRoots)},
		rootSpec{exemptName: ".claude", rawRoots: expandPathWithSymlinks(claudeRoots)},
	)
	for _, sp := range specs {
		for _, root := range sp.rawRoots {
			if pathWithinDir(cp, root) {
				return sp.exemptName
			}
		}
	}
	return ""
}

// isAllowedAgentArtifactPath reports whether canonicalPath (post-EvalSymlinks) is a permitted
// user-facing Antigravity brain/artifact or Claude Code plans file under home.
func isAllowedAgentArtifactPath(canonicalPath, home string) bool {
	return allowedAgentArtifactExemptRoot(canonicalPath, home) != ""
}

// downloadFilePolicy holds per-request pre-expanded denylist/allowlist/artifact/uploads roots
// so batch checks (e.g. GET /api/agy/session-files across hundreds of paths) avoid re-expanding
// ~25 sensitive directories on every candidate path (~50x fewer kernel syscalls).
type downloadFilePolicy struct {
	home            string
	homeCandidates  []string
	geminiRoots     []string
	claudeRoots     []string
	geminiExemptSet map[string]bool
	claudeExemptSet map[string]bool
	blockedDirs     []string
	allowedRoots    []string
	uploadsRoots    []string
}

func newDownloadFilePolicy() *downloadFilePolicy {
	pol := &downloadFilePolicy{}
	home, _ := os.UserHomeDir()
	pol.home = strings.TrimSpace(home)
	if pol.home != "" {
		pol.homeCandidates = expandPathWithSymlinks([]string{pol.home})
		var geminiRaw, claudeRaw []string
		for _, hc := range pol.homeCandidates {
			geminiRaw = append(geminiRaw,
				filepath.Join(hc, ".gemini", "antigravity-cli", "brain"),
				filepath.Join(hc, ".gemini", "antigravity", "brain"),
			)
			claudeRaw = append(claudeRaw,
				filepath.Join(hc, ".claude", "plans"),
			)
		}
		pol.geminiRoots = expandPathWithSymlinks(geminiRaw)
		pol.claudeRoots = expandPathWithSymlinks(claudeRaw)

		buildExempt := func(dirName string) map[string]bool {
			m := make(map[string]bool, 2)
			for _, ed := range expandPathWithSymlinks([]string{filepath.Join(pol.home, dirName)}) {
				key := filepath.Clean(ed)
				if runtime.GOOS == "windows" {
					key = strings.ToLower(key)
				}
				m[key] = true
			}
			return m
		}
		pol.geminiExemptSet = buildExempt(".gemini")
		pol.claudeExemptSet = buildExempt(".claude")
	}

	appData := os.Getenv("APPDATA")
	localAppData := os.Getenv("LOCALAPPDATA")
	rawBlockedDirs := []string{
		stateRootDir(),
	}
	if pol.home != "" {
		rawBlockedDirs = append(rawBlockedDirs,
			filepath.Join(pol.home, ".wt-mirror"),
			filepath.Join(pol.home, ".iflyterm"),
			filepath.Join(pol.home, ".claude"),
			filepath.Join(pol.home, ".codex"),
			filepath.Join(pol.home, ".pi"),
			filepath.Join(pol.home, ".gemini"),
			filepath.Join(pol.home, ".ssh"),
			filepath.Join(pol.home, ".aws"),
			filepath.Join(pol.home, ".kube"),
			filepath.Join(pol.home, ".gnupg"),
			filepath.Join(pol.home, ".docker"),
			filepath.Join(pol.home, ".azure"),
			filepath.Join(pol.home, ".config", "gcloud"),
			filepath.Join(pol.home, ".config", "gh"),
			filepath.Join(pol.home, ".config", "tailscale"),
			filepath.Join(pol.home, ".config", "iflyterm"),
			filepath.Join(pol.home, ".local", "state", "iflyterm"),
			filepath.Join(pol.home, ".local", "share", "iflyterm"),
			filepath.Join(pol.home, "Library", "Application Support", "iFlyTerm"),
			filepath.Join(pol.home, "Library", "Application Support", "iflyterm"),
			filepath.Join(pol.home, "Library", "Keychains"),
		)
	}
	if xdgState := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdgState != "" {
		rawBlockedDirs = append(rawBlockedDirs, filepath.Join(xdgState, "iflyterm"))
	}
	if appData != "" {
		rawBlockedDirs = append(rawBlockedDirs, filepath.Join(appData, "gcloud"))
	}
	if localAppData != "" {
		rawBlockedDirs = append(rawBlockedDirs,
			filepath.Join(localAppData, "wt-mirror"),
			filepath.Join(localAppData, "iFlyTerm"),
		)
	}
	if runtime.GOOS != "windows" {
		rawBlockedDirs = append(rawBlockedDirs,
			"/etc",
			"/proc",
			"/sys",
			"/dev",
			"/private/etc",
			"/private/var/db",
			"/var/run",
			"/run",
		)
	}
	pol.blockedDirs = expandPathWithSymlinks(rawBlockedDirs)

	allowedRootsRaw := strings.TrimSpace(os.Getenv("IFLYTERM_ALLOWED_FILE_ROOTS"))
	if allowedRootsRaw == "" {
		allowedRootsRaw = strings.TrimSpace(os.Getenv("WT_MIRROR_ALLOWED_FILE_ROOTS"))
	}
	if allowedRootsRaw != "" {
		var rawAllowedRoots []string
		for _, r := range filepath.SplitList(allowedRootsRaw) {
			if rc := strings.TrimSpace(r); rc != "" {
				rawAllowedRoots = append(rawAllowedRoots, rc)
			}
		}
		pol.allowedRoots = expandPathWithSymlinks(rawAllowedRoots)
	}
	pol.uploadsRoots = expandPathWithSymlinks([]string{uploadsRootDirPath()})
	return pol
}

func (pol *downloadFilePolicy) isUploadedImageFile(canonicalPath string) bool {
	if pol == nil {
		return isUploadedImageFile(canonicalPath)
	}
	if strings.TrimSpace(canonicalPath) == "" || !isAllowedImageExt(canonicalPath) {
		return false
	}
	for _, r := range pol.uploadsRoots {
		if pathWithinDir(canonicalPath, r) {
			return true
		}
	}
	return false
}

// isInUploadsDir checks whether canonicalPath lies within the pre-expanded uploads directory
// regardless of file extension. Security allowlists MUST continue to use isUploadedImageFile
// (strict image extension check); this helper is exclusively for clean-view classification.
func (pol *downloadFilePolicy) isInUploadsDir(canonicalPath string) bool {
	if strings.TrimSpace(canonicalPath) == "" {
		return false
	}
	var roots []string
	if pol != nil {
		roots = pol.uploadsRoots
	} else {
		roots = expandPathWithSymlinks([]string{uploadsRootDirPath()})
	}
	for _, r := range roots {
		if pathWithinDir(canonicalPath, r) {
			return true
		}
	}
	return false
}

func (pol *downloadFilePolicy) exemptDirSetFor(canonicalPath string) map[string]bool {
	if pol == nil || pol.home == "" {
		return nil
	}
	cp := strings.TrimSpace(canonicalPath)
	if cp == "" || strings.HasPrefix(cp, `\\`) || hasSystemGeneratedPathSegment(cp) {
		return nil
	}
	for _, root := range pol.geminiRoots {
		if pathWithinDir(cp, root) {
			return pol.geminiExemptSet
		}
	}
	for _, root := range pol.claudeRoots {
		if pathWithinDir(cp, root) {
			return pol.claudeExemptSet
		}
	}
	return nil
}

// isBlockedWithResolved runs the exact same denylist/allowlist checks as isBlockedDownloadFile
// using pre-expanded policy roots and an already-resolved canonicalPath (zero duplicate syscalls).
func (pol *downloadFilePolicy) isBlockedWithResolved(absPath, canonicalPath string, resolvedOK bool) bool {
	if pol == nil {
		return isBlockedDownloadFile(absPath)
	}
	rawAbs := strings.TrimSpace(absPath)
	rawCanon := strings.TrimSpace(canonicalPath)
	if rawAbs == "" || rawCanon == "" {
		return true
	}
	cleanAbs := filepath.Clean(rawAbs)
	cleanCanon := filepath.Clean(rawCanon)
	if cleanAbs == "" || strings.HasPrefix(cleanAbs, `\\`) || strings.HasPrefix(cleanCanon, `\\`) {
		return true
	}
	candidates := make([]string, 0, 2)
	candidates = append(candidates, cleanAbs)
	if cleanCanon != "" && cleanCanon != cleanAbs {
		candidates = append(candidates, cleanCanon)
	}

	isBrokenSymlink := false
	if !resolvedOK {
		if fi, err := os.Lstat(cleanAbs); err == nil && fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			isBrokenSymlink = true
		}
	}

	var exemptDirSet map[string]bool
	if !isBrokenSymlink && !hasSystemGeneratedPathSegment(cleanAbs) && !hasSystemGeneratedPathSegment(cleanCanon) {
		exemptDirSet = pol.exemptDirSetFor(cleanCanon)
	}

	if len(pol.allowedRoots) > 0 && !pol.isUploadedImageFile(cleanCanon) {
		okRoot := false
		for _, ar := range pol.allowedRoots {
			if pathWithinDir(cleanCanon, ar) {
				okRoot = true
				break
			}
		}
		if !okRoot {
			return true
		}
	}

	for _, p := range candidates {
		if strings.HasPrefix(p, `\\`) {
			return true
		}
		for _, bd := range pol.blockedDirs {
			if len(exemptDirSet) > 0 {
				bdKey := filepath.Clean(bd)
				if runtime.GOOS == "windows" {
					bdKey = strings.ToLower(bdKey)
				}
				if exemptDirSet[bdKey] {
					continue
				}
			}
			if pathWithinDir(p, bd) {
				return true
			}
		}
		baseName := filepath.Base(p)
		if runtime.GOOS == "windows" {
			baseName = strings.TrimRight(baseName, ". ")
		}
		base := strings.ToLower(baseName)
		switch base {
		case "web-token", "hook-token", "admin.json", "web.json",
			"relay-config.json", "authorized_devices.json", "web_sessions.json",
			"voice.json", "fed_hosts.json", "fed_exposures.json",
			"paired_hosts.json", "fed-exposures.json", "fed-config.json",
			"fed-audit.jsonl", "fed-reqs-state.json",
			".credentials.json", "oauth_creds.json",
			"relay-identity.key", "relay-identity.crt",
			"id_rsa", "id_ed25519", "id_ecdsa", "id_dsa",
			"authorized_keys", "known_hosts",
			"credentials", ".git-credentials", ".npmrc", ".netrc", ".pypirc",
			".pgpass", ".my.cnf", ".bash_history", ".zsh_history",
			"shadow", "sudoers",
			".env", ".env.local", ".env.production", ".env.development":
			return true
		}
		if base == "settings.json" || base == "auth.json" || base == "models.json" || strings.Contains(base, "oauth") {
			if hasSensitiveConfigAncestorDir(p) {
				return true
			}
		}
		if strings.HasPrefix(base, ".env.") ||
			strings.HasPrefix(base, "id_rsa") ||
			strings.HasPrefix(base, "id_ed25519") ||
			strings.HasPrefix(base, "id_ecdsa") {
			return true
		}
		ext := strings.ToLower(filepath.Ext(base))
		switch ext {
		case ".key", ".pem", ".p12", ".pfx", ".jks", ".keystore", ".kdbx", ".ppk":
			return true
		}
	}
	return false
}

func (pol *downloadFilePolicy) isBlockedDownloadFile(absPath string) bool {
	canonicalPath := filepath.Clean(absPath)
	resolvedOK := false
	if resolved, err := evalCanonicalPath(absPath); err == nil && resolved != "" {
		canonicalPath = filepath.Clean(resolved)
		resolvedOK = true
	} else {
		if errors.Is(err, errCanonicalUNCPath) {
			return true
		}
		canonicalPath = resolveCanonicalWithAncestors(absPath)
	}
	return pol.isBlockedWithResolved(absPath, canonicalPath, resolvedOK)
}

func isBlockedDownloadFile(absPath string) bool {
	return newDownloadFilePolicy().isBlockedDownloadFile(absPath)
}

// hasSensitiveConfigAncestorDir reports whether any ancestor directory segment of p belongs to a
// sensitive CLI/agent/OS configuration root (case-insensitive across Windows/Unix).
func hasSensitiveConfigAncestorDir(p string) bool {
	dir := filepath.Dir(filepath.Clean(p))
	norm := strings.ToLower(strings.ReplaceAll(filepath.ToSlash(dir), `\`, "/"))
	inWinAppDataTemp := strings.Contains(norm, "/appdata/local/temp/") || strings.HasSuffix(norm, "/appdata/local/temp")
	if !inWinAppDataTemp {
		if tmp := strings.TrimSpace(os.TempDir()); tmp != "" && pathWithinDir(p, tmp) {
			inWinAppDataTemp = true
		}
	}
	for _, seg := range strings.Split(norm, "/") {
		switch seg {
		case ".claude", ".codex", ".pi", ".gemini", ".config",
			".wt-mirror", ".iflyterm", "iflyterm", "wt-mirror",
			"application support":
			return true
		case "appdata", "localappdata":
			// Windows temp directories (e.g. C:\Users\...\AppData\Local\Temp) live under AppData;
			// do not treat arbitrary temp repos there as sensitive CLI config roots unless a
			// specific CLI/app config segment above is also present.
			if !inWinAppDataTemp {
				return true
			}
		}
	}
	for _, envDir := range []string{stateRootDirReadOnly(), os.Getenv("XDG_CONFIG_HOME"), os.Getenv("XDG_STATE_HOME")} {
		if c := strings.TrimSpace(envDir); c != "" && pathWithinDir(p, c) {
			return true
		}
	}
	return false
}

func sanitizeSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\x00", "")
	return strings.TrimSpace(s)
}

func hasUnsafeShellMeta(s string) bool {
	for _, bad := range []string{";", "|", "&", "`", "$(", "<", ">"} {
		if strings.Contains(s, bad) {
			return true
		}
	}
	return false
}

func defaultAgyLaunchCommand() string {
	if envCmd := sanitizeSingleLine(os.Getenv("IFLYTERM_DEFAULT_CMD")); envCmd != "" && !hasUnsafeShellMeta(envCmd) {
		return envCmd
	}
	return "agy"
}

func defaultLaunchCommandForProvider(prov string) string {
	switch prov {
	case providerClaude:
		return "claude"
	case providerCodex:
		return "codex"
	case providerPi:
		return "pi"
	default:
		defCmd := defaultAgyLaunchCommand()
		if defProv := inferLaunchProvider(defCmd); defProv != "" && defProv != providerAgy {
			return "agy"
		}
		return defCmd
	}
}

func buildAgyLaunchCommand(command, extraArgs, convID string) (string, error) {
	cmd := sanitizeSingleLine(command)
	args := sanitizeSingleLine(extraArgs)
	if hasUnsafeShellMeta(cmd) || hasUnsafeShellMeta(args) {
		return "", fmt.Errorf("命令或参数包含不允许的 Shell 元字符（; | & ` $() < >）")
	}

	if isValidConvID(convID) {
		prov, rawID := splitConvID(convID)
		targetProv := prov
		if targetProv == providerAgyDesktop {
			targetProv = providerAgy
		}
		cmdProv := inferLaunchProvider(cmd)
		if cmd == "" {
			cmd = defaultLaunchCommandForProvider(targetProv)
		} else if cmdProv != "" && cmdProv != targetProv {
			// Cross-CLI mismatch (e.g. resuming an agy session while client passed "pi"/"claude"):
			// replace the entire command (dropping foreign inline flags) and drop foreign extraArgs.
			cmd = defaultLaunchCommandForProvider(targetProv)
			args = ""
		}
		if args != "" {
			cmd = cmd + " " + args
		}
		lower := strings.ToLower(cmd)
		switch prov {
		case providerClaude:
			if !strings.Contains(lower, "--resume") && !strings.Contains(lower, " -r ") {
				cmd = fmt.Sprintf("%s --resume %s", cmd, rawID)
			}
			return cmd, nil
		case providerCodex:
			if !strings.Contains(lower, "resume") {
				cmd = fmt.Sprintf("%s resume %s", cmd, rawID)
			}
			return cmd, nil
		case providerPi:
			if !strings.Contains(lower, "--session") {
				cmd = fmt.Sprintf("%s --session %s", cmd, rawID)
			}
			return cmd, nil
		default:
			if !strings.Contains(lower, "--conversation") && !strings.Contains(lower, "--resume") && !strings.Contains(lower, " -r ") {
				cmd = fmt.Sprintf("%s --conversation %s", cmd, rawID)
			}
			return cmd, nil
		}
	}

	if cmd == "" {
		cmd = defaultAgyLaunchCommand()
	}
	if args != "" {
		cmd = cmd + " " + args
	}
	return cmd, nil
}

func normalizeCrossPlatformPath(p string) string {
	s := strings.TrimSpace(p)
	s = strings.ReplaceAll(s, `\`, "/")
	return path.Clean(s)
}

func isRedundantShellLaunch(command, extraArgs, tabShell string) bool {
	if strings.TrimSpace(extraArgs) != "" {
		return false
	}
	rawCmd := strings.TrimSpace(command)
	rawShell := strings.TrimSpace(tabShell)
	if rawCmd == "" || rawShell == "" {
		return false
	}
	// If user explicitly passed a path (which may contain spaces like "Program Files"),
	// only consider it redundant when the normalized full path matches tabShell.
	if strings.ContainsAny(rawCmd, `/\`) {
		return strings.EqualFold(normalizeCrossPlatformPath(rawCmd), normalizeCrossPlatformPath(rawShell))
	}
	if strings.ContainsAny(rawCmd, " \t") {
		return false
	}
	cmd := strings.ToLower(strings.TrimSuffix(rawCmd, ".exe"))
	shellBase := strings.ToLower(strings.TrimSuffix(path.Base(normalizeCrossPlatformPath(rawShell)), ".exe"))
	return cmd != "" && shellBase != "" && cmd == shellBase
}

func (m *agyManager) startLaunchCommandAsync(ctx context.Context, wtPID uint32, launchCmd string) {
	if wtPID == 0 || strings.TrimSpace(launchCmd) == "" {
		return
	}
	done := make(chan struct{})
	m.mu.Lock()
	if m.pendingLaunch == nil {
		m.pendingLaunch = make(map[uint32]chan struct{})
	}
	m.pendingLaunch[wtPID] = done
	m.mu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[agy] recovered panic in startLaunchCommandAsync(pid=%d): %v", wtPID, r)
			}
			m.mu.Lock()
			if m.pendingLaunch[wtPID] == done {
				delete(m.pendingLaunch, wtPID)
			}
			m.mu.Unlock()
			close(done)
		}()
		timer := time.NewTimer(1100 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if err := sendToWTBroker(wtPID, []byte(launchCmd+"\r")); err != nil {
			return
		}
		// Give the shell a brief moment to accept CR and spawn the CLI before any queued user prompt writes.
		settle := time.NewTimer(250 * time.Millisecond)
		defer settle.Stop()
		select {
		case <-ctx.Done():
		case <-settle.C:
		}
	}()
}

func (m *agyManager) waitPendingLaunch(ctx context.Context, wtPID uint32) error {
	if wtPID == 0 {
		return nil
	}
	m.mu.RLock()
	done := m.pendingLaunch[wtPID]
	m.mu.RUnlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *agyManager) waitPendingLaunchStop(stopCh <-chan struct{}, ctx context.Context, wtPID uint32) bool {
	if wtPID == 0 {
		return true
	}
	m.mu.RLock()
	done := m.pendingLaunch[wtPID]
	m.mu.RUnlock()
	if done == nil {
		return true
	}
	select {
	case <-done:
		return true
	case <-stopCh:
		return false
	case <-ctx.Done():
		return false
	}
}

func loadOrCreateHookToken() string {
	p := filepath.Join(stateRootDir(), "hook-token")
	if b, err := os.ReadFile(p); err == nil {
		if s := strings.TrimSpace(string(b)); len(s) >= 16 {
			return s
		}
	}
	var rb [24]byte
	_, _ = rand.Read(rb[:])
	tok := hex.EncodeToString(rb[:])
	_ = os.WriteFile(p, []byte(tok+"\n"), 0600)
	return tok
}

func registerAgyChatRoutes(
	rootCtx context.Context,
	mux *http.ServeMux,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	getCachedTitle func(uint32) string,
) *agyManager {
	mgr := newAgyManager()
	telemetry := newTelemetryStore()
	mgr.telemetry = telemetry
	slashCatalog := newSlashCatalogStore()
	soundPacks := newSoundPackStore()
	diag := newDiagHub()
	mgr.diag = diag
	btwMgr := newBtwManager()
	queues := newAgyQueueStore("")
	mgr.queues = queues
	if mb := mgr.getPeerMailbox(); mb != nil {
		mb.SetOnChange(queues.poke)
	}
	drafts := newAgyDraftStore("")
	mgr.drafts = drafts
	pins := newAgyPinStore("")
	roles := mgr.roles
	if roles == nil {
		roles = newAgyRoleStore("")
		mgr.roles = roles
	}
	aliases := mgr.aliases
	if aliases == nil {
		aliases = newAgyAliasStore("")
		mgr.aliases = aliases
	}
	mgr.setOnTabCleared(func(wtPID uint32) {
		drafts.ClearByPID(wtPID)
		pins.ClearByPID(wtPID)
		queues.ClearActiveByPID(wtPID)
		// Session role and alias are intentionally preserved across /clear via mgr.roles.InheritOnClear / mgr.aliases.MoveOnClear.
		if mgr.authPrompts != nil {
			mgr.authPrompts.Cancel("", wtPID, false, nil)
		}
	})
	hookToken := loadOrCreateHookToken()
	diag.registerRoutes(mux, checkAuth)
	diag.startSessionEventWatcher(rootCtx, mgr, getCachedTitle)
	registerAgyQueueRoutes(mux, mgr, queues, checkAuth, getCachedTitle)
	registerAgyDraftRoutes(mux, mgr, drafts, checkAuth, getCachedTitle)
	registerFSCompleteRoutes(mux, checkAuth)
	registerLocalPathRoutes(mux, checkAuth)
	mgr.astudio = newAStudioManager(newAStudioAuthStore(""), mgr.notify)
	mgr.astudio.Start(rootCtx)
	registerAStudioRoutes(mux, checkAuth, mgr.astudio, roles)
	queues.StartDrainLoop(rootCtx, mgr, getCachedTitle)
	StartVoiceReadOnlyTurnWatchdog(rootCtx)

	// Slash command & local skill catalog for real-time "/" autocomplete.
	mux.HandleFunc("/api/agy/commands", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		prov := strings.TrimSpace(r.URL.Query().Get("provider"))
		cwd := strings.TrimSpace(r.URL.Query().Get("cwd"))
		refresh := r.URL.Query().Get("refresh") == "1"

		items := slashCatalog.list(prov, cwd, refresh)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"provider": normalizeSlashProvider(prov),
			"commands": items,
		})
	})

	// Installed OpenPeon / CESP sound pack catalog and safe read-only audio clip streaming.
	mux.HandleFunc("/api/agy/sound-packs", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		refresh := r.URL.Query().Get("refresh") == "1"
		resp := soundPacks.list(refresh)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("/api/agy/sound-file", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		serveSoundFileHTTP(w, r, soundPacks)
	})

	// Session family, context, background tasks, and local/remote build monitor endpoint.
	mux.HandleFunc("/api/agy/monitor", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		convID := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
		rootParam := strings.TrimSpace(r.URL.Query().Get("root_conversation_id"))
		pidNum, _ := strconv.Atoi(r.URL.Query().Get("pid"))
		includeRbuild := r.URL.Query().Get("include_rbuild") == "1"
		subagentHistoryLimit := parseMonitorHistoryLimit(r.URL.Query().Get("subagent_history_limit"))
		taskHistoryLimit := parseMonitorHistoryLimit(r.URL.Query().Get("task_history_limit"))

		var rootCID string
		var bpid uint32
		if isValidConvID(rootParam) {
			rootCID, bpid, _ = mgr.resolveBindingFast(rootParam, pidNum, getCachedTitle)
			if !isValidConvID(rootCID) {
				rootCID = rootParam
			}
		} else if isValidConvID(convID) && isSubagentTranscript(convID) {
			if parent := resolveParentConversationID(convID); isValidConvID(parent) {
				rootCID, bpid, _ = mgr.resolveBindingFast(parent, pidNum, getCachedTitle)
				if !isValidConvID(rootCID) {
					rootCID = parent
				}
			} else {
				rootCID, bpid, _ = mgr.resolveBindingFast("", pidNum, getCachedTitle)
				if !isValidConvID(rootCID) {
					rootCID = convID
				}
			}
		} else {
			rootCID, bpid, _ = mgr.resolveBindingFast(convID, pidNum, getCachedTitle)
		}

		activeCID := rootCID
		if isValidConvID(convID) {
			activeCID = convID
		}

		sessionPage := telemetry.discoverSessionFamilyPaginated(mgr, rootCID, bpid, getCachedTitle, subagentHistoryLimit)
		sessions := sessionPage.Entries
		subCount := sessionPage.SubagentCount
		btwCount := sessionPage.BtwCount
		ctxStats, activeTasks := telemetry.getForConversation(activeCID)
		mergedTasks := activeTasks
		if rootCID != "" && rootCID != activeCID {
			_, rootTasks := telemetry.getForConversation(rootCID)
			if len(mergedTasks) == 0 {
				mergedTasks = rootTasks
			} else if len(rootTasks) > 0 {
				taskKey := func(cid string, t AgyBgTask) string {
					if t.LogPath != "" {
						return strings.ToLower(filepath.Clean(t.LogPath))
					}
					return cid + "/" + t.TaskID
				}
				seen := make(map[string]bool, len(mergedTasks))
				for _, t := range mergedTasks {
					seen[taskKey(activeCID, t)] = true
				}
				for _, t := range rootTasks {
					k := taskKey(rootCID, t)
					if !seen[k] {
						seen[k] = true
						mergedTasks = append(mergedTasks, t)
					}
				}
			}
		}
		tasksPage := telemetry.paginateMonitorTasks(mergedTasks, taskHistoryLimit)
		bgTasks := tasksPage.Tasks
		ctxStats.SubagentCount = subCount
		ctxStats.BtwCount = btwCount
		for _, se := range sessions {
			if se.ConversationID == activeCID {
				ctxStats.ActiveTitle = se.Title
				break
			}
		}
		if ctxStats.ActiveTitle == "" && activeCID != "" {
			if ct := mgr.getCustomTitle(activeCID); ct != "" {
				ctxStats.ActiveTitle = ct
			} else if activeCID != rootCID {
				// P2-4: Fallback lookup when viewing an older historical subagent outside the current limit window.
				ctxStats.ActiveTitle = telemetry.resolveSideThreadTitle(rootCID, activeCID)
			}
		}
		if bpid != 0 {
			for _, sf := range loadLiveSessionFiles() {
				if sf.PID == bpid && sf.Cwd != "" {
					ctxStats.Cwd = sf.Cwd
					break
				}
			}
		}

		localBuilds := detectLocalBuildProcs()
		extBuilds := []ExternalBuildStatus{}
		rbuildText := ""
		if includeRbuild {
			extBuilds, rbuildText = telemetry.getExternalBuildStatuses()
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"conversation_id":            activeCID,
			"root_conversation_id":       rootCID,
			"bound_pid":                  bpid,
			"sessions":                   sessions,
			"subagents_history_total":    sessionPage.HistoryTotal,
			"subagents_history_shown":    sessionPage.HistoryShown,
			"subagents_history_has_more": sessionPage.HistoryHasMore,
			"subagents_history_limit":    sessionPage.HistoryLimit,
			"context":                    ctxStats,
			"tasks":                      bgTasks,
			"tasks_history_total":        tasksPage.HistoryTotal,
			"tasks_history_shown":        tasksPage.HistoryShown,
			"tasks_history_has_more":     tasksPage.HistoryHasMore,
			"tasks_history_limit":        tasksPage.HistoryLimit,
			"local_builds":               localBuilds,
			"external_builds":            extBuilds,
			"rbuild_status":              rbuildText,
			"server_time":                time.Now().UTC().Format(time.RFC3339),
		})
	})

	// Download a file referenced in an agy conversation (Tailscale/loopback only via checkAuth).
	mux.HandleFunc("/api/agy/file", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "GET/HEAD only", http.StatusMethodNotAllowed)
			return
		}
		thumbPx := 0
		if rawThumb := strings.TrimSpace(r.URL.Query().Get("thumb")); rawThumb != "" {
			sz, ok := parseAllowedThumbSize(rawThumb)
			if !ok {
				http.Error(w, "invalid thumb size (allowed: 144, 360, 480)", http.StatusBadRequest)
				return
			}
			thumbPx = sz
		}
		pol := newDownloadFilePolicy()
		isWebGateway := false
		var webAllowedRoots []string
		if ra, ok := RelayAuthFromContext(r.Context()); ok && (ra.IsWebGateway() || ra.Transport == RelayTransportWeb) {
			isWebGateway = true
			webAllowedRoots = mgr.collectWebGatewayAllowedRoots(getCachedTitle)
		}
		acc := checkSessionFileAccessWithPolicy(r.URL.Query().Get("path"), isWebGateway, webAllowedRoots, pol, os.Lstat)
		if !acc.Allowed {
			code := acc.StatusCode
			if code == 0 {
				code = http.StatusForbidden
			}
			http.Error(w, acc.ErrorMessage, code)
			return
		}
		absPath := acc.AbsPath
		openPath := acc.CanonicalPath
		if !acc.Exists || acc.FileInfo == nil {
			http.Error(w, "文件不存在: "+filepath.Base(absPath), http.StatusNotFound)
			return
		}
		fi := acc.FileInfo
		f, err := openRegularFileReadOnly(openPath)
		if err != nil {
			http.Error(w, "打开文件失败: "+err.Error(), http.StatusForbidden)
			return
		}
		defer f.Close()
		fstat, err := f.Stat()
		if err != nil || !fstat.Mode().IsRegular() || !os.SameFile(fi, fstat) {
			http.Error(w, "文件状态已变更或非普通文件", http.StatusForbidden)
			return
		}
		// Post-open handle canonicalization to prevent TOCTOU reparse-point / junction swaps.
		handlePath, hpErr := canonicalPathByFile(f)
		if hpErr != nil || strings.TrimSpace(handlePath) == "" {
			http.Error(w, "禁止访问无法验证真实路径的文件", http.StatusForbidden)
			return
		}
		if pol.isBlockedWithResolved(handlePath, handlePath, true) {
			http.Error(w, "禁止下载敏感凭证文件", http.StatusForbidden)
			return
		}
		if isWebGateway {
			if _, _, ok := matchWebGatewayAllowedPathFast(filepath.Clean(handlePath), webAllowedRoots, pol); !ok {
				http.Error(w, "公网网页会话仅允许读取活跃会话工作区或上传目录内的文件", http.StatusForbidden)
				return
			}
		}

		baseName := filepath.Base(absPath)
		ext := strings.ToLower(filepath.Ext(baseName))
		mtimeMsStr := strconv.FormatInt(fstat.ModTime().UnixMilli(), 10)
		inlineAllowed := r.URL.Query().Get("inline") == "1" && isSafeInlinePreviewImageExt(ext)
		applyDisposition := func() {
			disposition := "attachment"
			if inlineAllowed {
				disposition = "inline"
				w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; sandbox")
			}
			w.Header().Set("Content-Disposition", fmt.Sprintf("%s; filename*=UTF-8''%s", disposition, url.PathEscape(baseName)))
		}

		// Check thumbnail eligibility (.jpg/.jpeg/.png and <= 20 MiB) BEFORE computing t1 ETag.
		if thumbPx > 0 && isThumbEligible(ext, fstat.Size()) {
			thumbETag := computeThumbFileETag(thumbPx, fstat)
			thumbLabel := strconv.Itoa(thumbPx)
			if matchIfNoneMatchValues(r.Header.Values("If-None-Match"), thumbETag) {
				w.Header().Set("ETag", thumbETag)
				w.Header().Set("X-File-Mtime-Ms", mtimeMsStr)
				w.Header().Set("X-iFlyTerm-Thumb", thumbLabel)
				w.Header().Set("Cache-Control", "private, no-store")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.WriteHeader(http.StatusNotModified)
				return
			}
			if r.Method == http.MethodHead {
				thumbCT := "image/jpeg"
				if ext == ".png" {
					thumbCT = "image/png"
				}
				w.Header().Set("Content-Type", thumbCT)
				w.Header().Set("ETag", thumbETag)
				w.Header().Set("X-File-Mtime-Ms", mtimeMsStr)
				w.Header().Set("X-iFlyTerm-Thumb", thumbLabel)
				w.Header().Set("Cache-Control", "private, no-store")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				applyDisposition()
				w.WriteHeader(http.StatusOK)
				return
			}
			thumbBytes, thumbCT, canceled, thumbErr := buildSafeThumbnail(r.Context(), f, thumbPx)
			if canceled {
				return
			}
			if thumbErr == nil && len(thumbBytes) > 0 {
				w.Header().Set("Content-Type", thumbCT)
				w.Header().Set("Content-Length", strconv.Itoa(len(thumbBytes)))
				w.Header().Set("ETag", thumbETag)
				w.Header().Set("X-File-Mtime-Ms", mtimeMsStr)
				w.Header().Set("X-iFlyTerm-Thumb", thumbLabel)
				w.Header().Set("Cache-Control", "private, no-store")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Last-Modified", fstat.ModTime().UTC().Format(http.TimeFormat))
				applyDisposition()
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(thumbBytes)
				return
			}
			// Fallback smoothly to original v1 path when decode fails or exceeds pixel-bomb limits.
			_, _ = f.Seek(0, io.SeekStart)
		}

		origETag := computeOriginalFileETag(fstat)
		w.Header().Set("ETag", origETag)
		w.Header().Set("X-File-Mtime-Ms", mtimeMsStr)
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if matchIfNoneMatchValues(r.Header.Values("If-None-Match"), origETag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}

		ct := mime.TypeByExtension(ext)
		if ext == ".apk" {
			ct = "application/vnd.android.package-archive"
		} else if ct == "" {
			ct = "application/octet-stream"
		}
		w.Header().Set("Content-Type", ct)
		applyDisposition()
		http.ServeContent(w, r, baseName, fstat.ModTime(), f)
	})

	// Session Files Hub: list, categorize, deduplicate, and full-history search files referenced in one session.
	mux.HandleFunc("/api/agy/session-files", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		convID := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
		pidNum, _ := strconv.Atoi(r.URL.Query().Get("pid"))
		category := normalizeSessionFileCategoryParam(r.URL.Query().Get("category"))
		scope := r.URL.Query().Get("scope")
		query := r.URL.Query().Get("q")
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		if offset < 0 {
			offset = 0
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 {
			limit = sessionFilesDefaultLimit
		}
		if limit > sessionFilesMaxLimit {
			limit = sessionFilesMaxLimit
		}

		convID, boundPID, _ := mgr.resolveBindingFast(convID, pidNum, getCachedTitle)
		emptyResp := func(cid string, bpid uint32) SessionFilesResponse {
			normQ, _ := parseSessionFileQueryTokens(query)
			return SessionFilesResponse{
				OK:             true,
				ConversationID: cid,
				BoundPID:       bpid,
				Category:       category,
				Query:          normQ,
				Counts:         SessionFileCounts{},
				Total:          0,
				Offset:         offset,
				Limit:          limit,
				HasMore:        false,
				Items:          []SessionFileItem{},
			}
		}

		isWebGateway := false
		var webAllowedRoots []string
		if ra, ok := RelayAuthFromContext(r.Context()); ok && (ra.IsWebGateway() || ra.Transport == RelayTransportWeb) {
			isWebGateway = true
			webAllowedRoots = mgr.collectWebGatewayAllowedRoots(getCachedTitle)
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if !isValidConvID(convID) {
			_ = json.NewEncoder(w).Encode(emptyResp("", boundPID))
			return
		}
		if prov, rawID := splitConvID(convID); prov == providerAStudio && mgr.astudio != nil {
			_ = mgr.astudio.EnsureSessionLoaded(r.Context(), rawID)
		}
		parsed, err := mgr.getParsedTranscript(convID)
		if err != nil {
			if boundPID != 0 && errors.Is(err, os.ErrNotExist) {
				_ = json.NewEncoder(w).Encode(emptyResp(convID, boundPID))
				return
			}
			if isWebGateway {
				http.Error(w, "读取对话日志失败", http.StatusNotFound)
			} else {
				http.Error(w, "读取对话日志失败: "+err.Error(), http.StatusNotFound)
			}
			return
		}
		sessionCwd := strings.TrimSpace(lookupSessionCwd(convID))
		if sessionCwd == "" && mgr.sessionMeta != nil {
			if rec, ok := mgr.sessionMeta.Get(convID, boundPID); ok && strings.TrimSpace(rec.Cwd) != "" {
				sessionCwd = strings.TrimSpace(rec.Cwd)
			}
		}
		if sessionCwd == "" && boundPID > 0 {
			for _, tab := range mgr.listLiveTabsOnly(getCachedTitle) {
				if tab.WTPID == boundPID && strings.TrimSpace(tab.Cwd) != "" {
					sessionCwd = strings.TrimSpace(tab.Cwd)
					break
				}
			}
		}

		resp := mgr.querySessionFiles(parsed, sessionFilesQueryParams{
			ConversationID:  convID,
			BoundPID:        boundPID,
			Category:        category,
			Scope:           scope,
			Query:           query,
			Offset:          offset,
			Limit:           limit,
			IsWebGateway:    isWebGateway,
			WebAllowedRoots: webAllowedRoots,
			Cwd:             sessionCwd,
		})
		_ = json.NewEncoder(w).Encode(resp)
	})

	// Upload a mobile chat image (PNG/JPEG/WEBP/GIF) to the host's isolated uploads directory.
	mux.HandleFunc("/api/agy/upload", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		handleAgyUpload(w, r)
	})

	verifyLoopbackHook := func(w http.ResponseWriter, r *http.Request) bool {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			http.Error(w, "loopback only", http.StatusForbidden)
			return false
		}
		// Reject requests arriving through E2EE relay, CORS/CSRF, or reverse proxies.
		if _, isRelay := RelayAuthFromContext(r.Context()); isRelay {
			http.Error(w, "direct loopback hook only", http.StatusForbidden)
			return false
		}
		if r.Header.Get("Origin") != "" ||
			r.Header.Get("X-Forwarded-For") != "" ||
			r.Header.Get("X-Forwarded-Host") != "" ||
			r.Header.Get("Tailscale-User-Login") != "" {
			http.Error(w, "direct loopback hook only", http.StatusForbidden)
			return false
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return false
		}
		gotTok := strings.TrimSpace(r.Header.Get("X-Hook-Token"))
		if subtle.ConstantTimeCompare([]byte(gotTok), []byte(hookToken)) != 1 {
			http.Error(w, "unauthorized hook token", http.StatusUnauthorized)
			return false
		}
		return true
	}

	// Loopback-only hook receiver called by local CLI hooks (SessionStart / PreToolUse / PermissionRequest / Notification / Stop).
	mux.HandleFunc("/api/agy/hook", func(w http.ResponseWriter, r *http.Request) {
		if !verifyLoopbackHook(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
		var req struct {
			WTPID            uint32 `json:"wt_pid"`
			AgyPID           uint32 `json:"agy_pid"`
			ConversationID   string `json:"conversation_id"`
			Event            string `json:"event"`
			NotificationType string `json:"notification_type"`
			Cwd              string `json:"cwd"`
			LaunchCmd        string `json:"launch_cmd"`
			IsSubagent       bool   `json:"is_subagent"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		mgr.updateHookStateWithMetaFullSubagent(req.WTPID, req.AgyPID, req.ConversationID, req.Event, req.NotificationType, req.Cwd, req.LaunchCmd, req.IsSubagent)
		if !req.IsSubagent && strings.EqualFold(strings.TrimSpace(req.Event), "Stop") && mgr.roundtables != nil {
			wtPID := req.WTPID
			convID := req.ConversationID
			go func() {
				defer func() {
					if r := recover(); r != nil {
						log.Printf("[roundtable] recovered panic in OnSeatStopped(pid=%d): %v", wtPID, r)
					}
				}()
				mgr.roundtables.OnSeatStopped(wtPID, convID)
			}()
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// Dismiss a soft needs_review state ("标为空闲") for (conversation_id, wt_pid, seq).
	// Hard-blocking authPrompts remain active until resolved; newer transcript seqs auto-invalidate dismisses.
	mux.HandleFunc("/api/agy/state/dismiss", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
		var req struct {
			ConversationID string `json:"conversation_id"`
			WTPID          uint32 `json:"wt_pid"`
			PID            uint32 `json:"pid"`
			Seq            int    `json:"seq"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		cid := strings.TrimSpace(req.ConversationID)
		wtPID := req.WTPID
		if wtPID == 0 {
			wtPID = req.PID
		}
		if cid != "" && !isValidConvID(cid) {
			http.Error(w, "invalid conversation_id", http.StatusBadRequest)
			return
		}
		if cid == "" && wtPID == 0 {
			http.Error(w, "missing conversation_id or wt_pid", http.StatusBadRequest)
			return
		}
		if wtPID != 0 || cid != "" {
			resolvedCID, resolvedPID, _ := mgr.resolveBindingFast(cid, int(wtPID), getCachedTitle)
			if cid == "" && isValidConvID(resolvedCID) {
				cid = resolvedCID
			}
			if wtPID == 0 && resolvedPID != 0 {
				wtPID = resolvedPID
			}
		}
		// Always compute authoritative seq & fileSize on the server; never trust a client-supplied
		// future seq (e.g. MaxInt32) that could permanently mask subsequent needs_review states.
		dismissSeq := 0
		var dismissFileSize int64
		var parsed cachedTranscript
		var hasParsed bool
		if isValidConvID(cid) {
			if _, tp := resolveSessionPath(cid); tp != "" {
				if fi, serr := os.Stat(tp); serr == nil {
					dismissFileSize = fi.Size()
				}
			}
			if p, err := mgr.getParsedTranscript(cid); err == nil {
				parsed = p
				hasParsed = true
				dismissSeq = p.stateSeq
				if dismissSeq == 0 {
					dismissSeq = p.lastSeq
				}
				if p.size > dismissFileSize {
					dismissFileSize = p.size
				}
			}
		}
		mgr.dismissSessionStateWithSize(cid, wtPID, dismissSeq, dismissFileSize)

		hookState, hookReason := mgr.hookStateReasonForBinding(wtPID, cid)
		liveTitle := mgr.liveTitle(wtPID, getCachedTitle)
		rt, rs, wt := 0, 0, 0
		if isValidConvID(cid) && mgr.telemetry != nil {
			rt, rs, wt = mgr.telemetry.getActivityCountsWithTimers(cid)
		}
		tState, tReason, curSeq, tReviewTargetSeq := stateIdle, "", dismissSeq, 0
		if hasParsed {
			tState = parsed.runState
			tReason = parsed.stateReason
			curSeq = parsed.stateSeq
			tReviewTargetSeq = parsed.reviewTargetSeq
		}
		sv := mgr.resolveUnifiedSessionStateWithReviewTarget(cid, wtPID, tState, tReason, curSeq, tReviewTargetSeq, dismissFileSize, hookState, hookReason, liveTitle, rt, rs, wt)
		resp := map[string]any{
			"ok":              true,
			"conversation_id": cid,
			"wt_pid":          wtPID,
			"dismissed_seq":   dismissSeq,
			"run_state":       sv.State,
			"state_seq":       sv.Seq,
		}
		if sv.Reason != "" {
			resp["state_reason"] = sv.Reason
		}
		if sv.ReviewKind != "" {
			resp["review_kind"] = sv.ReviewKind
		}
		if sv.ReviewTargetSeq > 0 {
			resp["review_target_seq"] = sv.ReviewTargetSeq
		}
		_ = json.NewEncoder(w).Encode(resp)
	})

	// Loopback-only internal auth prompt event from local broker tabs (pty_secret / oauth_handoff).
	mux.HandleFunc("/api/agy/internal/auth-event", func(w http.ResponseWriter, r *http.Request) {
		if !verifyLoopbackHook(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
		var req struct {
			WTPID  uint32             `json:"wt_pid"`
			Action string             `json:"action"` // "open" | "clear"
			Prompt *PendingAuthPrompt `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		switch strings.ToLower(strings.TrimSpace(req.Action)) {
		case "open":
			if req.Prompt != nil {
				mgr.authPrompts.OpenBrokerEvent(req.WTPID, *req.Prompt)
			}
		case "clear":
			mgr.authPrompts.ClearBrokerEvent(req.WTPID)
		default:
			http.Error(w, "invalid action", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// Loopback-only internal askpass long-poll called by `iflyterm-askpass` (SSH_ASKPASS / GIT_ASKPASS).
	mux.HandleFunc("/api/agy/internal/askpass", func(w http.ResponseWriter, r *http.Request) {
		if !verifyLoopbackHook(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8*1024)
		var req struct {
			WTPID       uint32 `json:"wt_pid"`
			Prompt      string `json:"prompt"`
			ProcessName string `json:"process_name"`
			Force       bool   `json:"force"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		secret, ok, err := mgr.authPrompts.OpenAskpass(r.Context(), req.WTPID, req.Prompt, req.ProcessName, req.Force)
		if secret != nil {
			defer clear(secret)
		}
		if errors.Is(err, errNoActiveMobileClient) {
			http.Error(w, "no active mobile client", http.StatusServiceUnavailable)
			return
		}
		if errors.Is(err, errAuthPromptTimeout) {
			http.Error(w, "timeout", http.StatusRequestTimeout)
			return
		}
		if err != nil || !ok {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(secret)
	})

	// Query active memory-only auth prompt for a terminal PID (used by TerminalActivity and fallback).
	mux.HandleFunc("/api/agy/auth/pending", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		if isRemoteOrMobileClient(r) {
			mgr.authPrompts.TouchMobileActivity()
		}
		pidVal, err := strconv.ParseUint(strings.TrimSpace(r.URL.Query().Get("pid")), 10, 32)
		if err != nil || pidVal == 0 {
			http.Error(w, "invalid pid", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                  true,
			"pending_auth_prompt": mgr.authPrompts.GetForWT(uint32(pidVal)),
		})
	})

	// Submit ephemeral secret credentials via sideband (never persisted or logged).
	mux.HandleFunc("/api/agy/auth/submit", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		if isRemoteOrMobileClient(r) {
			mgr.authPrompts.TouchMobileActivity()
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
		var req struct {
			PromptID      string            `json:"prompt_id"`
			WTPID         uint32            `json:"wt_pid"`
			ManualMode    bool              `json:"manual_mode"`
			ConfirmEchoOn bool              `json:"confirm_echo_on"`
			Values        map[string]string `json:"values"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		status, err := mgr.authPrompts.Submit(
			req.PromptID,
			req.WTPID,
			req.ManualMode,
			req.ConfirmEchoOn,
			req.Values,
			sendSecretToWTBroker,
		)
		if err != nil {
			code := "error"
			if errors.Is(err, errAuthEchoConfirmReq) {
				code = "echo_confirm_required"
			} else if errors.Is(err, errAuthPromptNotFound) {
				code = "expired"
			}
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  code,
				"error": err.Error(),
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})

	// Cancel an active auth prompt (optionally sending Ctrl+C for pty_secret).
	mux.HandleFunc("/api/agy/auth/cancel", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		if isRemoteOrMobileClient(r) {
			mgr.authPrompts.TouchMobileActivity()
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4*1024)
		var req struct {
			PromptID  string `json:"prompt_id"`
			WTPID     uint32 `json:"wt_pid"`
			SendCtrlC bool   `json:"send_ctrl_c"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		canceled := mgr.authPrompts.Cancel(req.PromptID, req.WTPID, req.SendCtrlC, sendRawSecretToWTBroker)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "canceled": canceled})
	})

	// Forward a validated localhost OAuth callback URL (e.g. wrangler login) once to desktop loopback.
	mux.HandleFunc("/api/agy/auth/oauth-callback", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		if isRemoteOrMobileClient(r) {
			mgr.authPrompts.TouchMobileActivity()
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
		var req struct {
			PromptID    string `json:"prompt_id"`
			WTPID       uint32 `json:"wt_pid"`
			CallbackURL string `json:"callback_url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		selfPort := uint16(discoverLocalWebPort())
		if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && la != nil {
			if _, pStr, perr := net.SplitHostPort(la.String()); perr == nil {
				if p, err := strconv.Atoi(pStr); err == nil && p > 0 && p < 65536 {
					selfPort = uint16(p)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		code, summary, err := mgr.authPrompts.ForwardOAuthCallback(
			req.PromptID,
			req.WTPID,
			req.CallbackURL,
			selfPort,
			collectForbiddenOAuthPorts(),
		)
		if err != nil {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"error": err.Error(),
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":          true,
			"http_status": code,
			"message":     summary,
		})
	})

	// List all active tabs and recent agy conversations.
	mux.HandleFunc("/api/agy/conversations", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if isRemoteOrMobileClient(r) && !strings.EqualFold(strings.TrimSpace(r.Header.Get(peerClientHeaderKey)), peerClientHeaderVal) {
			mgr.authPrompts.TouchMobileActivity()
		}
		if r.URL.Query().Get("tabs_only") == "1" {
			tabs := mgr.listLiveTabsEnriched(getCachedTitle)
			if mgr.sessionMeta != nil {
				for i := range tabs {
					tabs[i].ResumeMetaView = mgr.sessionMeta.BuildResumeMetaView(tabs[i].ConversationID, tabs[i].WTPID, tabs[i].Cwd, cwdSourceTab)
				}
			}
			decorateTabsWithFedState(tabs, mgr.getFedMgr())
			decorateTabsWithRoundtableState(tabs, mgr.roundtables)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			effUpdateCh, _, updateChLocked, updateChCfg := resolveEffectiveUpdateChannel("")
			tabsResp := map[string]any{
				"tabs":                  tabs,
				"conversations":         []AgyConversationSummary{},
				"active_roundtables":    mgr.roundtables.ListActiveOverviews(),
				"tabs_state_hydrated":   true,
				"local_desktop":         isDirectLoopbackDesktopRequest(r),
				"astudio_available":     mgr.astudio != nil && mgr.astudio.IsAvailable(),
				"update_channel":        effUpdateCh,
				"update_channel_locked": updateChLocked,
			}
			if updateChCfg.UpdatedBy != "" {
				tabsResp["update_channel_updated_by"] = updateChCfg.UpdatedBy
			}
			_ = json.NewEncoder(w).Encode(tabsResp)
			return
		}
		tabs, convs := mgr.listConversationsAndTabs(getCachedTitle)
		livePIDs := make(map[uint32]bool, len(tabs))
		for i := range tabs {
			if tabs[i].WTPID > 0 {
				livePIDs[tabs[i].WTPID] = true
			}
			tabs[i].Alias = aliases.Get(tabs[i].ConversationID, tabs[i].WTPID)
		}
		assignBlankTabMentionLabels(tabs)
		if mgr.teams != nil {
			nowTeam := time.Now()
			mgr.teams.HydrateColdActiveTabs(tabs, func(cid string) []AgyChatItem {
				if parsed, err := mgr.getParsedTranscript(cid); err == nil {
					return parsed.items
				}
				return nil
			}, nowTeam)
			teamByConv := mgr.teams.ComputeTeams(tabs, nowTeam)
			for i := range tabs {
				if ti := teamByConv[tabs[i].ConversationID]; ti != nil {
					tabs[i].Team = ti
				}
			}
		}
		pins.PruneDeadPIDs(livePIDs)
		roles.PruneDeadPIDs(livePIDs)
		aliases.PruneDeadPIDs(livePIDs)
		if mgr.sessionMeta != nil {
			mgr.sessionMeta.PruneDeadPIDs(livePIDs)
		}
		for i := range tabs {
			d := drafts.Get(tabs[i].ConversationID, tabs[i].WTPID)
			if d.Text != "" {
				tabs[i].DraftText = truncateDraftPreview(d.Text, maxDraftPreviewRunes)
			}
			if d.UpdatedAt > 0 {
				tabs[i].DraftUpdatedAt = d.UpdatedAt
			}
			if p, pat := pins.Get(tabs[i].ConversationID, tabs[i].WTPID); p {
				tabs[i].Pinned = true
				tabs[i].PinnedAt = pat
			}
			tabs[i].Role = roles.GetSummary(tabs[i].ConversationID, tabs[i].WTPID)
		}
		for i := range convs {
			d := drafts.Get(convs[i].ConversationID, convs[i].BoundPID)
			if d.Text != "" {
				convs[i].DraftText = truncateDraftPreview(d.Text, maxDraftPreviewRunes)
			}
			if d.UpdatedAt > 0 {
				convs[i].DraftUpdatedAt = d.UpdatedAt
			}
			if p, pat := pins.Get(convs[i].ConversationID, convs[i].BoundPID); p {
				convs[i].Pinned = true
				convs[i].PinnedAt = pat
			}
			convs[i].Alias = aliases.Get(convs[i].ConversationID, convs[i].BoundPID)
			convs[i].Role = roles.GetSummary(convs[i].ConversationID, convs[i].BoundPID)
		}
		sortAgyTabs(tabs)
		decorateTabsWithFedState(tabs, mgr.getFedMgr())
		decorateTabsWithRoundtableState(tabs, mgr.roundtables)
		decorateConvsWithRoundtableState(convs, mgr.roundtables)
		sortAgyConversations(convs)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		effUpdateCh, _, updateChLocked, updateChCfg := resolveEffectiveUpdateChannel("")
		resp := map[string]any{
			"tabs":                  tabs,
			"conversations":         convs,
			"active_roundtables":    mgr.roundtables.ListActiveOverviews(),
			"host_os":               runtime.GOOS,
			"host_name":             sanitizedHostName(),
			"server_version":        currentVersion(),
			"server_time":           time.Now().UTC().Format(time.RFC3339),
			"local_desktop":         isDirectLoopbackDesktopRequest(r),
			"astudio_available":     mgr.astudio != nil && mgr.astudio.IsAvailable(),
			"update_channel":        effUpdateCh,
			"update_channel_locked": updateChLocked,
		}
		if updateChCfg.UpdatedBy != "" {
			resp["update_channel_updated_by"] = updateChCfg.UpdatedBy
		}
		if stagedVer := stagedUpdateVersionForAPI(); stagedVer != "" {
			resp["staged_update_version"] = stagedVer
		}
		if upState, upTarget, upErr := remoteUpgradeSummaryForAPI(); upState != "" {
			resp["remote_upgrade_state"] = upState
			if upTarget != "" {
				resp["remote_upgrade_target"] = upTarget
			}
			if upErr != "" {
				resp["remote_upgrade_error"] = upErr
			}
		}
		if lkgVer, frozenVers, lastRB := serverGuardSummaryForAPI(); lkgVer != "" || len(frozenVers) > 0 || lastRB != nil {
			if lkgVer != "" {
				resp["lkg_version"] = lkgVer
			}
			if len(frozenVers) > 0 {
				resp["frozen_versions"] = frozenVers
			}
			if lastRB != nil {
				resp["last_rollback"] = lastRB
			}
		}
		_ = json.NewEncoder(w).Encode(resp)
	})

	// Read or switch the desktop server's release update channel (stable | beta).
	mux.HandleFunc("/api/server/update-channel", func(w http.ResponseWriter, r *http.Request) {
		handleServerUpdateChannelHTTP(w, r, checkAuth, mgr.getUINonces())
	})

	// Trigger a safe detached self-upgrade of the desktop server (e.g. requested by Android client).
	mux.HandleFunc("/api/server/upgrade", func(w http.ResponseWriter, r *http.Request) {
		handleServerUpgradeHTTPWithUI(w, r, checkAuth, mgr.getUINonces())
	})

	// Pin or unpin a conversation/tab on the host PC.
	mux.HandleFunc("/api/agy/pin", func(w http.ResponseWriter, r *http.Request) {
		handleAgyPinHTTP(w, r, checkAuth, mgr, pins, getCachedTitle)
	})
	// Session Role presets and per-session role CRUD.
	mux.HandleFunc("/api/agy/roles/presets", func(w http.ResponseWriter, r *http.Request) {
		handleAgyRolePresetsHTTP(w, r, checkAuth)
	})
	mux.HandleFunc("/api/agy/role", func(w http.ResponseWriter, r *http.Request) {
		handleAgyRoleHTTP(w, r, checkAuth, mgr, roles, getCachedTitle)
	})
	mux.HandleFunc("/api/agy/role/append", func(w http.ResponseWriter, r *http.Request) {
		handleAgyRoleAppendHTTP(w, r, checkAuth, mgr, roles, getCachedTitle)
	})
	mux.HandleFunc("/api/agy/alias", func(w http.ResponseWriter, r *http.Request) {
		handleAgyAliasHTTP(w, r, checkAuth, mgr, aliases, getCachedTitle)
	})
	mux.HandleFunc("/api/agy/btw", func(w http.ResponseWriter, r *http.Request) {
		handleAgyBtwHTTP(w, r, checkAuth, mgr, btwMgr, getCachedTitle)
	})
	registerAgySearchRoute(mux, checkAuth, mgr, getCachedTitle)

	// Fetch chat messages for a conversation with backward pagination (before_seq + limit).
	mux.HandleFunc("/api/agy/chat", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		convID := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
		pidNum, _ := strconv.Atoi(r.URL.Query().Get("pid"))
		beforeSeq, _ := strconv.Atoi(r.URL.Query().Get("before_seq"))
		aroundSeq, _ := strconv.Atoi(r.URL.Query().Get("around_seq"))
		includeSeq, _ := strconv.Atoi(r.URL.Query().Get("include_seq"))
		rawAfterSeq := strings.TrimSpace(r.URL.Query().Get("after_seq"))
		afterSeq, afterSeqErr := strconv.Atoi(rawAfterSeq)
		afterID := strings.TrimSpace(r.URL.Query().Get("after_id"))
		hasAfterReq := rawAfterSeq != "" && beforeSeq <= 0 && aroundSeq <= 0
		if hasAfterReq && afterSeqErr != nil {
			afterSeq = -1
		}
		limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
		if beforeSeq <= 0 && aroundSeq > 0 {
			if limit <= 0 {
				limit = 40
			} else if limit > 200 {
				limit = 200
			}
		} else if hasAfterReq {
			if limit <= 0 {
				limit = 40
			} else if limit > 200 {
				limit = 200
			}
		} else if limit <= 0 || limit > 200 {
			limit = 25
		}

		convID, boundPID, hookRunState := mgr.resolveBindingFast(convID, pidNum, getCachedTitle)
		_, hookStateReason := mgr.hookStateReasonForBinding(boundPID, convID)
		if !isValidConvID(convID) {
			curDraft := drafts.Get("", boundPID)
			liveTitle := mgr.liveTitle(boundPID, getCachedTitle)
			sv := mgr.resolveUnifiedSessionStateNonBlocking("", boundPID, stateIdle, "", 0, hookRunState, hookStateReason, liveTitle, 0, 0, 0)
			mainRunState := sv.MainState
			if mainRunState == "" {
				mainRunState = sv.State
			}
			pendingAuth := mgr.authPrompts.GetForWT(boundPID)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			resp := map[string]any{
				"type":                "snapshot",
				"conversation_id":     "",
				"title":               "新对话",
				"bound_pid":           boundPID,
				"run_state":           sv.State,
				"main_run_state":      mainRunState,
				"running_subagents":   0,
				"running_tasks":       0,
				"waiting_timers":      0,
				"has_pending_auth":    pendingAuth != nil,
				"state_seq":           sv.Seq,
				"alias":               aliases.Get("", boundPID),
				"role":                roles.GetSummary("", boundPID),
				"items":               []AgyChatItem{},
				"queued_prompts":      queues.List("", boundPID),
				"queue_status":        queues.BuildStatus("", boundPID, sv.State, sv.Reason, nil),
				"draft_text":          curDraft.Text,
				"draft_updated_at":    curDraft.UpdatedAt,
				"pending_auth_prompt": pendingAuth,
				"last_seq":            0,
				"total_count":         0,
				"has_more":            false,
				"active_timers":       []AgyTimerSummary{},
				"active_tasks":        []AgyTaskSummary{},
			}
			if sv.Reason != "" {
				resp["state_reason"] = sv.Reason
			}
			if sv.ReviewKind != "" {
				resp["review_kind"] = sv.ReviewKind
			}
			if sv.ReviewTargetSeq > 0 {
				resp["review_target_seq"] = sv.ReviewTargetSeq
			}
			if mgr.sessionMeta != nil {
				applyResumeMetaToMap(resp, mgr.sessionMeta.BuildResumeMetaView("", boundPID, "", ""))
			}
			applyRoundtableStateToMap(resp, mgr.roundtables.LookupSessionRoundtableState("", boundPID))
			if hasAfterReq {
				resp["incremental"] = false
				resp["full_reset_required"] = true
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}

		if prov, rawID := splitConvID(convID); prov == providerAStudio && mgr.astudio != nil {
			_ = mgr.astudio.EnsureSessionLoaded(r.Context(), rawID)
		}
		parsed, err := mgr.getParsedTranscript(convID)
		if err != nil {
			// A freshly created or /clear'd live session may not have written transcript.jsonl yet.
			if boundPID != 0 && errors.Is(err, os.ErrNotExist) {
				prov, _ := splitConvID(convID)
				curDraft := drafts.Get(convID, boundPID)
				liveTitle := mgr.liveTitle(boundPID, getCachedTitle)
				sv := mgr.resolveUnifiedSessionStateNonBlocking(convID, boundPID, stateIdle, "", 0, hookRunState, hookStateReason, liveTitle, 0, 0, 0)
				mainRunState := sv.MainState
				if mainRunState == "" {
					mainRunState = sv.State
				}
				pendingAuth := mgr.authPrompts.GetForWT(boundPID)
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				resp := map[string]any{
					"type":                "snapshot",
					"conversation_id":     convID,
					"provider":            prov,
					"title":               "新对话",
					"bound_pid":           boundPID,
					"run_state":           sv.State,
					"main_run_state":      mainRunState,
					"running_subagents":   0,
					"running_tasks":       0,
					"waiting_timers":      0,
					"has_pending_auth":    pendingAuth != nil,
					"state_seq":           sv.Seq,
					"alias":               aliases.Get(convID, boundPID),
					"role":                roles.GetSummary(convID, boundPID),
					"team":                mgr.computeTeamForSession(convID),
					"items":               []AgyChatItem{},
					"queued_prompts":      queues.List(convID, boundPID),
					"queue_status":        queues.BuildStatus(convID, boundPID, sv.State, sv.Reason, nil),
					"draft_text":          curDraft.Text,
					"draft_updated_at":    curDraft.UpdatedAt,
					"pending_auth_prompt": pendingAuth,
					"last_seq":            0,
					"total_count":         0,
					"has_more":            false,
					"running_tasks_count": 0,
					"active_timers":       []AgyTimerSummary{},
					"active_tasks":        []AgyTaskSummary{},
					"plan_steps":          []AgyPlanStep{},
				}
				if sv.Reason != "" {
					resp["state_reason"] = sv.Reason
				}
				if sv.ReviewKind != "" {
					resp["review_kind"] = sv.ReviewKind
				}
				if sv.ReviewTargetSeq > 0 {
					resp["review_target_seq"] = sv.ReviewTargetSeq
				}
				if mgr.sessionMeta != nil {
					applyResumeMetaToMap(resp, mgr.sessionMeta.BuildResumeMetaView(convID, boundPID, lookupSessionCwd(convID), cwdSourceTranscript))
				}
				applyRoundtableStateToMap(resp, mgr.roundtables.LookupSessionRoundtableState(convID, boundPID))
				if hasAfterReq {
					resp["incremental"] = false
					resp["full_reset_required"] = true
				}
				_ = json.NewEncoder(w).Encode(resp)
				return
			}
			http.Error(w, "读取对话日志失败: "+err.Error(), http.StatusNotFound)
			return
		}
		liveTitle := mgr.liveTitle(boundPID, getCachedTitle)
		ctxStats, bgTasks, runningTasks, runningSubagents, waitingTimers := telemetry.getActivitySummaryWithTimers(convID)
		activeTimers := extractActiveTimers(bgTasks)
		if activeTimers == nil {
			activeTimers = []AgyTimerSummary{}
		}
		activeTasks := extractActiveTasks(bgTasks)
		if activeTasks == nil {
			activeTasks = []AgyTaskSummary{}
		}
		sv := mgr.resolveUnifiedSessionStateWithReviewTargetNonBlocking(convID, boundPID, parsed.runState, parsed.stateReason, parsed.stateSeq, parsed.reviewTargetSeq, parsed.size, hookRunState, hookStateReason, liveTitle, runningTasks, runningSubagents, waitingTimers)
		prov, rawChatID := splitConvID(convID)
		var (
			pageItems         []AgyChatItem
			hasMore           bool
			windowMode        string
			anchorSeq         int
			hasMoreOlder      bool
			hasMoreNewer      bool
			incremental       bool
			fullResetRequired bool
		)
		if beforeSeq <= 0 && aroundSeq > 0 {
			pageItems, windowMode, anchorSeq, hasMoreOlder, hasMoreNewer = sliceChatItemsAroundSeq(parsed.items, aroundSeq, limit)
			hasMore = hasMoreOlder
		} else if hasAfterReq {
			pageItems, hasMore, incremental, fullResetRequired = sliceChatItemsAfterAnchor(parsed.items, prov, afterSeq, afterID, limit)
		} else {
			pageItems, hasMore = sliceChatItemsWithIncludeSeq(parsed.items, beforeSeq, includeSeq, limit)
		}
		pageItems = projectRoundtableChatItems(parsed.items, pageItems, mgr.roundtables)
		respType := "snapshot"
		if beforeSeq > 0 {
			respType = "page"
		}
		pendingQ := findPendingQuestion(parsed.items)
		if prov == providerAStudio && mgr.astudio != nil {
			if _, apq, avpid, aerr := mgr.astudio.GetTranscript(rawChatID); aerr == nil {
				pendingQ = apq
				if avpid > 0 {
					boundPID = avpid
				}
			}
		}
		curDraft := drafts.Get(convID, boundPID)

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		chatTitle := mgr.getCustomTitle(convID)
		if chatTitle == "" {
			chatTitle = parsed.title
		}
		mainRunState := sv.MainState
		if mainRunState == "" {
			mainRunState = sv.State
		}
		pendingAuth := mgr.authPrompts.GetForWT(boundPID)
		resp := map[string]any{
			"type":                    respType,
			"conversation_id":         convID,
			"provider":                prov,
			"title":                   chatTitle,
			"bound_pid":               boundPID,
			"run_state":               sv.State,
			"main_run_state":          mainRunState,
			"running_subagents":       runningSubagents,
			"running_tasks":           runningTasks,
			"waiting_timers":          waitingTimers,
			"has_pending_auth":        pendingAuth != nil,
			"state_seq":               sv.Seq,
			"alias":                   aliases.Get(convID, boundPID),
			"role":                    roles.GetSummary(convID, boundPID),
			"team":                    mgr.computeTeamForSession(convID),
			"items":                   pageItems,
			"queued_prompts":          queues.List(convID, boundPID),
			"queue_status":            queues.BuildStatus(convID, boundPID, sv.State, sv.Reason, parsed.items),
			"draft_text":              curDraft.Text,
			"draft_updated_at":        curDraft.UpdatedAt,
			"last_seq":                parsed.lastSeq,
			"total_count":             len(parsed.items),
			"has_more":                hasMore,
			"pending_question":        pendingQ,
			"pending_auth_prompt":     pendingAuth,
			"context":                 ctxStats,
			"running_tasks_count":     runningTasks,
			"running_subagents_count": runningSubagents,
			"active_timers":           activeTimers,
			"active_tasks":            activeTasks,
			"plan_steps":              planStepsForClientWithMeta(parsed.planSteps, mainRunState, parsed.planStepsUpdatedAt, pendingQ != nil || pendingAuth != nil),
		}
		if sv.Reason != "" {
			resp["state_reason"] = sv.Reason
		}
		if sv.ReviewKind != "" {
			resp["review_kind"] = sv.ReviewKind
		}
		if sv.ReviewTargetSeq > 0 {
			resp["review_target_seq"] = sv.ReviewTargetSeq
		}
		if windowMode != "" {
			resp["window_mode"] = windowMode
			resp["anchor_seq"] = anchorSeq
			resp["has_more_older"] = hasMoreOlder
			resp["has_more_newer"] = hasMoreNewer
		}
		if hasAfterReq {
			resp["incremental"] = incremental
			resp["full_reset_required"] = fullResetRequired
		}
		if mgr.sessionMeta != nil {
			applyResumeMetaToMap(resp, mgr.sessionMeta.BuildResumeMetaView(convID, boundPID, lookupSessionCwd(convID), cwdSourceTranscript))
		}
		applyRoundtableStateToMap(resp, mgr.roundtables.LookupSessionRoundtableState(convID, boundPID))
		_ = json.NewEncoder(w).Encode(resp)
	})

	// Answer an interactive ask_question prompt (single-select, multi-select, or "Other" custom text).
	mux.HandleFunc("/api/agy/answer", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 256*1024)
		var req struct {
			PID            uint32          `json:"pid"`
			ConversationID string          `json:"conversation_id"`
			Answers        []agyAnswerItem `json:"answers"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		cid, bpid, werr := mgr.resolveWriteTarget(req.ConversationID, req.PID, getCachedTitle)
		if werr != nil {
			http.Error(w, werr.Error(), http.StatusConflict)
			return
		}
		if prov, rawID := splitConvID(cid); prov == providerAStudio && mgr.astudio != nil {
			if err := mgr.astudio.AnswerWaiting(r.Context(), rawID, req.Answers); err != nil {
				http.Error(w, sanitizeAStudioErrorText(err.Error()), http.StatusBadGateway)
				return
			}
			mgr.dismissed.Clear(cid, bpid)
			mgr.notify()
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "pid": bpid})
			return
		}
		var questions []AgyQuestion
		if isValidConvID(cid) {
			if parsed, err := mgr.getParsedTranscript(cid); err == nil {
				if pq := findPendingQuestion(parsed.items); pq != nil {
					questions = pq.Questions
				}
			}
		}
		if err := mgr.waitPendingLaunch(r.Context(), bpid); err != nil {
			http.Error(w, "request canceled while waiting for tab launch", http.StatusRequestTimeout)
			return
		}
		mgr.recordTabInput(bpid)
		if err := sendAgyQuestionAnswers(bpid, questions, req.Answers); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		mgr.dismissed.Clear(cid, bpid)
		mgr.notify()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "pid": bpid})
	})

	// Send chat message or control key into the bound wt-mirror tab.
	mux.HandleFunc("/api/agy/send", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024*1024)
		var req struct {
			PID                  uint32        `json:"pid"`
			ConversationID       string        `json:"conversation_id"`
			SourceConversationID string        `json:"source_conversation_id"`
			SourceWTPID          uint32        `json:"source_wt_pid"`
			Text                 string        `json:"text"`
			Control              string        `json:"control"`
			Mode                 string        `json:"mode"` // "" | "steer"
			ClientMsgID          string        `json:"client_msg_id"`
			Envelope             *PeerEnvelope `json:"envelope,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if req.Control == "" {
			if strings.TrimSpace(req.Text) == "" {
				http.Error(w, "empty text", http.StatusBadRequest)
				return
			}
			if len(req.Text) > maxDirectPromptBytes {
				http.Error(w, fmt.Sprintf("prompt too large (%d bytes > %d max)", len(req.Text), maxDirectPromptBytes), http.StatusRequestEntityTooLarge)
				return
			}
			if _, idErr := normalizeClientMsgID(req.ClientMsgID); idErr != nil {
				http.Error(w, idErr.Error(), http.StatusBadRequest)
				return
			}
		}
		var normEnv *PeerEnvelope
		if req.Control == "" {
			var envErr error
			normEnv, envErr = normalizeAndValidatePeerEnvelope(req.Envelope, req.Text, time.Now().UnixMilli())
			if envErr != nil {
				http.Error(w, envErr.Error(), http.StatusBadRequest)
				return
			}
		}
		targetCID, targetPID, werr := mgr.resolveWriteTarget(req.ConversationID, req.PID, getCachedTitle)
		if werr != nil {
			http.Error(w, werr.Error(), http.StatusConflict)
			return
		}
		explicitSrc := strings.TrimSpace(req.SourceConversationID)
		if explicitSrc == "" {
			explicitSrc = strings.TrimSpace(r.Header.Get("X-Source-Conv-Id"))
		}

		// P0-3 & P0-5: Resolve source PID from explicitSrc first so genuine controlled_task
		// relays using source_conversation_id can be validated, then enforce Fail-Closed identity
		// & anti-spoofing checks before causal propagation (applies to BOTH text AND control).
		srcPID := req.SourceWTPID
		if srcPID == 0 && explicitSrc != "" {
			for _, t := range mgr.listLiveTabsOnly(getCachedTitle) {
				if strings.EqualFold(strings.TrimSpace(t.ConversationID), explicitSrc) {
					srcPID = t.WTPID
					break
				}
			}
		}
		if cerr := enforceMissingFedSourceIdentityWithUI(r, mgr.getUINonces(), srcPID, explicitSrc); cerr != nil {
			http.Error(w, cerr.Error(), http.StatusForbidden)
			return
		}
		var propFedTurn *FedActiveTurnState
		selfNodeID := ""
		if fm := mgr.getFedMgr(); fm != nil && fm.id != nil {
			selfNodeID = fm.id.NodeID
		}
		if req.Control == "" {
			var cerr error
			propFedTurn, cerr = prepareLocalPeerFedCausalTurn(srcPID, targetPID, selfNodeID, explicitSrc)
			if cerr != nil {
				status := http.StatusForbidden
				if pe, ok := cerr.(*FedProtoError); ok && pe.HTTPStatus > 0 {
					status = pe.HTTPStatus
				}
				http.Error(w, cerr.Error(), status)
				return
			}
		} else if !isVerifiedHumanBrowserOrMobile(r, mgr.getUINonces()) {
			if _, cerr := prepareLocalPeerFedCausalTurn(srcPID, targetPID, selfNodeID, explicitSrc); cerr != nil {
				status := http.StatusForbidden
				if pe, ok := cerr.(*FedProtoError); ok && pe.HTTPStatus > 0 {
					status = pe.HTTPStatus
				}
				http.Error(w, cerr.Error(), status)
				return
			}
			if hasActiveNonExpiredFedTurn() || hasAnyActiveVoiceReadOnlyTurn() {
				http.Error(w, "当前主机存在活跃受控/只读轮次，禁止非人类调用方发送控制键中断会话", http.StatusForbidden)
				return
			}
		}

		// Collab Roundtable v1 reply capture: recognize BOTH explicit peer envelope (`kind=done, req_id=RT-...`)
		// AND leading `[DONE RT-<id>-R<n>-S<idx>]` text tags (since peerLeadingTagRe only parses REQ-*),
		// with strict sender authenticity verification via validated (srcPID, explicitSrc).
		if req.Control == "" && mgr.roundtables != nil {
			var rtReqID string
			if normEnv != nil && normEnv.Kind == "done" && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(normEnv.ReqID)), "RT-") {
				rtReqID = strings.TrimSpace(normEnv.ReqID)
			} else if parsedID, ok := parseRoundtableDoneFromText(req.Text); ok {
				rtReqID = parsedID
			}
			if rtReqID != "" {
				mgr.roundtables.OnPeerReply(rtReqID, req.Text, srcPID, explicitSrc, true)
			}
		}

		// Same-host agent/peer busy routing: strictly route inter-agent traffic into the
		// dedicated memory-only peerMailbox (NEVER polluting human agyQueueStore.queues),
		// checked BEFORE waitPendingLaunch so a launching target returns immediate QUEUED.
		// Queues when the target main session itself is busy (MainRunState != idle, auth prompt,
		// pending ask_question, pending launch, or existing queue/mailbox FIFO backlog) without
		// preempting PeerReqRecord.State (ACKED) or clearing voice read-only locks.
		isAgentPeer := isAgentOrPeerRequestWithText(r, mgr.getUINonces(), req.Envelope, srcPID, explicitSrc, propFedTurn, req.Text)
		isSteerMode := strings.EqualFold(strings.TrimSpace(req.Mode), "steer")
		if req.Control == "" && isAgentPeer && !isSteerMode && !isResetConversationCommand(req.Text) {
			targetProv, _ := splitConvID(targetCID)
			if targetProv != providerAStudio {
				if busy, mainState := mgr.inspectLocalPeerMainBusy(targetCID, targetPID, getCachedTitle); busy {
					if normEnv != nil && mgr.peerState != nil {
						preDec := mgr.peerState.ValidateForQueue(normEnv)
						if !preDec.Allow {
							w.Header().Set("Content-Type", "application/json; charset=utf-8")
							w.Header().Set("Cache-Control", "no-store")
							resp := map[string]any{
								"ok":              true,
								"delivered":       false,
								"queued":          false,
								"dropped":         true,
								"drop_reason":     preDec.DropReason,
								"req_id":          preDec.ReqID,
								"state":           preDec.State,
								"seq":             preDec.Seq,
								"pid":             targetPID,
								"conversation_id": targetCID,
							}
							if preDec.HopCount > 0 || preDec.MaxHops > 0 {
								resp["hop_count"] = preDec.HopCount
								resp["max_hops"] = preDec.MaxHops
							}
							if preDec.ViaSubagent {
								resp["via_subagent"] = true
							}
							if preDec.SourceAgentID != "" {
								resp["source_agent_id"] = preDec.SourceAgentID
							}
							_ = json.NewEncoder(w).Encode(resp)
							return
						}
					}
					qItem, qPos, dupInQueue, qerr := mgr.getPeerMailbox().EnqueueWithClientMsgID(targetCID, targetPID, req.Text, explicitSrc, normEnv, propFedTurn, req.ClientMsgID)
					if qerr != nil {
						http.Error(w, qerr.Error(), http.StatusBadRequest)
						return
					}
					if dupInQueue {
						w.Header().Set("Content-Type", "application/json; charset=utf-8")
						w.Header().Set("Cache-Control", "no-store")
						resp := map[string]any{
							"ok":              true,
							"delivered":       false,
							"queued":          false,
							"dropped":         true,
							"drop_reason":     "duplicate_req",
							"pid":             targetPID,
							"conversation_id": targetCID,
						}
						if normEnv != nil {
							resp["req_id"] = normEnv.ReqID
						}
						_ = json.NewEncoder(w).Encode(resp)
						return
					}
					mgr.notify()
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.Header().Set("Cache-Control", "no-store")
					resp := map[string]any{
						"ok":                true,
						"delivered":         false,
						"queued":            true,
						"delivery_state":    "QUEUED",
						"queue_id":          qItem.ID,
						"queue_position":    qPos,
						"target_main_state": mainState,
						"dropped":           false,
						"pid":               targetPID,
						"conversation_id":   targetCID,
					}
					if normEnv != nil {
						if normEnv.ReqID != "" {
							resp["req_id"] = normEnv.ReqID
							if mgr.peerState != nil {
								if rec, ok := mgr.peerState.Get(normEnv.ReqID); ok && rec != nil {
									resp["state"] = rec.State
									resp["seq"] = rec.Seq
								}
							}
						}
						if normEnv.ViaSubagent {
							resp["via_subagent"] = true
						}
						if normEnv.SourceAgentID != "" {
							resp["source_agent_id"] = normEnv.SourceAgentID
						}
						if normEnv.Kind == "req" {
							effMax := normEnv.MaxHops
							if effMax <= 0 {
								effMax = peerDefaultMaxHops
							}
							resp["hop_count"] = normEnv.HopCount + 1
							resp["max_hops"] = effMax
						}
					}
					_ = json.NewEncoder(w).Encode(resp)
					return
				}
			}
		}

		if req.Control != "" {
			if err := mgr.waitPendingLaunch(r.Context(), targetPID); err != nil {
				http.Error(w, "request canceled while waiting for tab launch", http.StatusRequestTimeout)
				return
			}
			// Phase 3 closure point #3 (hardened): ONLY verified human callers may clear an active
			// voice read-only lock via control takeover, and only after control delivery succeeds.
			isHumanControl := isVerifiedHumanBrowserOrMobile(r, mgr.getUINonces())
			if targetProv, targetRawID := splitConvID(targetCID); targetProv == providerAStudio && mgr.astudio != nil {
				if err := mgr.astudio.SendControl(r.Context(), targetRawID, req.Control); err != nil {
					http.Error(w, sanitizeAStudioErrorText(err.Error()), http.StatusBadGateway)
					return
				}
			} else {
				mgr.recordTabInput(targetPID)
				if err := sendAgyControl(targetPID, req.Control); err != nil {
					http.Error(w, err.Error(), http.StatusBadGateway)
					return
				}
			}
			if isHumanControl {
				_ = ClearVoiceReadOnlyTurn(targetPID)
			}
			mgr.dismissed.Clear(targetCID, targetPID)
			mgr.notify()
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":              true,
				"delivered":       true,
				"dropped":         false,
				"pid":             targetPID,
				"conversation_id": targetCID,
			})
			return
		}

		// Cross-transport (WS + HTTP) client_msg_id idempotency guard: if a slow WS send is
		// still in-flight or already completed within TTL, wait/reuse its outcome instead of
		// writing to ConPTY a second time.
		dedupClaim, dedupHitRes, dedupHitErr, dedupHit := mgr.getClientMsgDedup().Acquire(r.Context(), targetCID, targetPID, req.ClientMsgID)
		if dedupHit {
			if dedupHitErr != nil {
				if errors.Is(dedupHitErr, errPendingAuthPrompt) {
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.Header().Set("Cache-Control", "no-store")
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"ok":              false,
						"code":            "pending_auth_prompt",
						"error":           dedupHitErr.Error(),
						"deduplicated":    true,
						"pid":             targetPID,
						"conversation_id": targetCID,
					})
					return
				}
				if errors.Is(dedupHitErr, context.Canceled) || errors.Is(dedupHitErr, context.DeadlineExceeded) {
					http.Error(w, "request canceled while waiting for duplicate send", http.StatusRequestTimeout)
					return
				}
				http.Error(w, dedupHitErr.Error(), http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			resp := map[string]any{
				"ok":              true,
				"delivered":       dedupHitRes.Delivered,
				"dropped":         dedupHitRes.Dropped,
				"deduplicated":    true,
				"pid":             targetPID,
				"conversation_id": targetCID,
			}
			if dedupHitRes.Dropped && dedupHitRes.DropReason != "" {
				resp["drop_reason"] = dedupHitRes.DropReason
			}
			if dedupHitRes.PeerDec.ReqID != "" {
				resp["req_id"] = dedupHitRes.PeerDec.ReqID
				resp["state"] = dedupHitRes.PeerDec.State
				resp["seq"] = dedupHitRes.PeerDec.Seq
			}
			if dedupHitRes.PeerDec.HopCount > 0 || dedupHitRes.PeerDec.MaxHops > 0 {
				resp["hop_count"] = dedupHitRes.PeerDec.HopCount
				resp["max_hops"] = dedupHitRes.PeerDec.MaxHops
			}
			if dedupHitRes.PeerDec.ViaSubagent {
				resp["via_subagent"] = true
			}
			if dedupHitRes.PeerDec.SourceAgentID != "" {
				resp["source_agent_id"] = dedupHitRes.PeerDec.SourceAgentID
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		if !dedupClaim.IsLeader {
			// Validation error (e.g. client_msg_id too long).
			http.Error(w, dedupHitErr.Error(), http.StatusBadRequest)
			return
		}
		defer dedupClaim.AbortIfPending(errors.New("send aborted"))

		if err := mgr.waitPendingLaunch(r.Context(), targetPID); err != nil {
			dedupClaim.Complete(err, false, clientMsgDedupResult{})
			http.Error(w, "request canceled while waiting for tab launch", http.StatusRequestTimeout)
			return
		}

		// Phase 3 closure point #3 (hardened): ONLY verified human callers (mobile mTLS, admin.json,
		// or verified human browser UI session) may clear an active voice read-only lock via ordinary
		// text send, and NEVER if blocked by an active authPrompt.
		if isVerifiedHumanBrowserOrMobile(r, mgr.getUINonces()) &&
			(mgr.authPrompts == nil || mgr.authPrompts.GetForWT(targetPID) == nil) {
			_ = ClearVoiceReadOnlyTurn(targetPID)
		}
		res, err := mgr.dispatchDirectPromptWithFedTurn(r.Context(), targetCID, targetPID, req.Text, req.Mode, explicitSrc, normEnv, propFedTurn, getCachedTitle)
		if err != nil {
			dedupClaim.Complete(err, errors.Is(err, ErrBrokerAckTimeout), clientMsgDedupResult{
				PID:            targetPID,
				ConversationID: targetCID,
			})
			if errors.Is(err, errPendingAuthPrompt) {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":              false,
					"code":            "pending_auth_prompt",
					"error":           err.Error(),
					"pid":             targetPID,
					"conversation_id": targetCID,
				})
				return
			}
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		dedupClaim.Complete(nil, false, clientMsgDedupResult{
			PID:            targetPID,
			ConversationID: targetCID,
			Delivered:      res.Delivered,
			Dropped:        res.Dropped,
			DropReason:     res.DropReason,
			PeerDec:        res.PeerDec,
		})
		if res.Dropped {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			resp := map[string]any{
				"ok":              true,
				"delivered":       false,
				"dropped":         true,
				"drop_reason":     res.DropReason,
				"req_id":          res.PeerDec.ReqID,
				"state":           res.PeerDec.State,
				"seq":             res.PeerDec.Seq,
				"pid":             targetPID,
				"conversation_id": targetCID,
			}
			if res.PeerDec.HopCount > 0 || res.PeerDec.MaxHops > 0 {
				resp["hop_count"] = res.PeerDec.HopCount
				resp["max_hops"] = res.PeerDec.MaxHops
			}
			if res.PeerDec.ViaSubagent {
				resp["via_subagent"] = true
			}
			if res.PeerDec.SourceAgentID != "" {
				resp["source_agent_id"] = res.PeerDec.SourceAgentID
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		resp := map[string]any{
			"ok":              true,
			"delivered":       true,
			"dropped":         false,
			"pid":             targetPID,
			"conversation_id": targetCID,
		}
		if res.PeerDec.ReqID != "" {
			resp["req_id"] = res.PeerDec.ReqID
			resp["state"] = res.PeerDec.State
			resp["seq"] = res.PeerDec.Seq
		}
		if res.PeerDec.HopCount > 0 || res.PeerDec.MaxHops > 0 {
			resp["hop_count"] = res.PeerDec.HopCount
			resp["max_hops"] = res.PeerDec.MaxHops
		}
		if res.PeerDec.ViaSubagent {
			resp["via_subagent"] = true
		}
		if res.PeerDec.SourceAgentID != "" {
			resp["source_agent_id"] = res.PeerDec.SourceAgentID
		}
		_ = json.NewEncoder(w).Encode(resp)
	})

	// Inspect tracked inter-session collaboration requests (idempotency & state machine status).
	mux.HandleFunc("/api/agy/peer/reqs", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		reqID := strings.TrimSpace(r.URL.Query().Get("req_id"))
		if reqID != "" {
			rec, ok := mgr.peerState.Get(reqID)
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "req_id not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "req": rec})
			return
		}
		activeOnly := r.URL.Query().Get("active") == "1" || strings.EqualFold(r.URL.Query().Get("active"), "true")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":   true,
			"reqs": mgr.peerState.List(activeOnly),
		})
	})

	// Explicitly mark a collaboration request as CLOSED to prevent late/stale delivery wakeups.
	mux.HandleFunc("/api/agy/peer/req/close", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4*1024)
		var req struct {
			ReqID string `json:"req_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		rec, err := mgr.peerState.CloseReq(req.ReqID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "req": rec})
	})

	// Set, auto-refresh, or reset a conversation's display title.
	mux.HandleFunc("/api/agy/title", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
		var req struct {
			ConversationID string `json:"conversation_id"`
			Title          string `json:"title"`
			Mode           string `json:"mode"` // "" (custom) | "auto" (latest topic) | "reset" (clear custom)
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !isValidConvID(req.ConversationID) {
			http.Error(w, "invalid conversation_id", http.StatusBadRequest)
			return
		}
		mode := strings.ToLower(strings.TrimSpace(req.Mode))
		var effectiveTitle string
		isCustom := false
		titleSource := ""
		switch mode {
		case "reset":
			mgr.setCustomTitle(req.ConversationID, "")
			titleSource = "reset"
			if parsed, err := mgr.getParsedTranscript(req.ConversationID); err == nil && parsed.title != "" {
				effectiveTitle = parsed.title
			} else {
				_, rawID := splitConvID(req.ConversationID)
				effectiveTitle = rawID[:minInt(8, len(rawID))]
			}
		case "auto":
			parsed, err := mgr.getParsedTranscript(req.ConversationID)
			if err != nil {
				http.Error(w, "读取对话内容失败: "+err.Error(), http.StatusNotFound)
				return
			}
			curTitle := mgr.getCustomTitle(req.ConversationID)
			if curTitle == "" {
				curTitle = parsed.title
			}
			autoTitle := ""
			if mgr.titleGen != nil {
				autoTitle, titleSource = mgr.titleGen.Summarize(r.Context(), req.ConversationID, parsed.items, curTitle)
			} else {
				autoTitle = summarizeLatestTopicTitle(parsed.items)
				titleSource = "fallback"
			}
			if r.Context().Err() != nil {
				return
			}
			if autoTitle == "" {
				autoTitle = parsed.title
			}
			effectiveTitle = mgr.setCustomTitle(req.ConversationID, autoTitle)
			isCustom = effectiveTitle != ""
		default:
			titleSource = "manual"
			effectiveTitle = mgr.setCustomTitle(req.ConversationID, req.Title)
			isCustom = effectiveTitle != ""
			if effectiveTitle == "" {
				if parsed, err := mgr.getParsedTranscript(req.ConversationID); err == nil && parsed.title != "" {
					effectiveTitle = parsed.title
				} else {
					_, rawID := splitConvID(req.ConversationID)
					effectiveTitle = rawID[:minInt(8, len(rawID))]
				}
			}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		resp := map[string]any{
			"ok":              true,
			"conversation_id": req.ConversationID,
			"title":           effectiveTitle,
			"is_custom":       isCustom,
		}
		if titleSource != "" {
			resp["source"] = titleSource
		}
		_ = json.NewEncoder(w).Encode(resp)
	})

	// Manually bind a wt_pid to an agy conversation_id.
	mux.HandleFunc("/api/agy/bind", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
		var req struct {
			PID            uint32 `json:"pid"`
			ConversationID string `json:"conversation_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.PID == 0 || !isValidConvID(req.ConversationID) {
			http.Error(w, "invalid pid or conversation_id", http.StatusBadRequest)
			return
		}
		mgr.setBinding(agyBinding{
			WTPID:          req.PID,
			ConversationID: req.ConversationID,
			Source:         "manual",
			UpdatedAt:      time.Now(),
		})
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})

	// Start a brand-new agy (or wrapper like agxy) session inside a new Windows Terminal tab.
	mux.HandleFunc("/api/agy/new", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		var req struct {
			Cwd              string `json:"cwd"`
			Command          string `json:"command"`
			Args             string `json:"args"`
			Alias            string `json:"alias"`
			ForceTransfer    bool   `json:"force_transfer"`
			RoleID           string `json:"role_id"`
			Name             string `json:"name"`
			Badge            string `json:"badge"`
			Color            string `json:"color"`
			Prompt           string `json:"prompt"`
			ExtraConstraints string `json:"extra_constraints"`
			Enforcement      string `json:"enforcement"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		reqCmdTrim := strings.TrimSpace(req.Command)
		reqArgsTrim := strings.TrimSpace(req.Args)
		if hasUnsafeRawExplicitInput(reqCmdTrim, reqArgsTrim) {
			http.Error(w, "启动命令或参数包含不允许的控制字符或 Shell 元字符", http.StatusBadRequest)
			return
		}
		launchCmd, lerr := buildAgyLaunchCommand(req.Command, req.Args, "")
		if lerr != nil {
			http.Error(w, lerr.Error(), http.StatusBadRequest)
			return
		}
		// P1-5: Fail-closed pre-validation of explicit non-shell launch command BEFORE spawning a new tab.
		isPlainShellTab := false
		if reqCmdTrim != "" && reqArgsTrim == "" && !strings.ContainsAny(reqCmdTrim, " \t") {
			switch stripExeSuffix(reqCmdTrim) {
			case "pwsh", "powershell", "bash", "zsh", "sh", "fish":
				isPlainShellTab = true
			}
		}
		var (
			newSafeCmd  string
			newSafeArgs []string
			newProv     string
		)
		if !isPlainShellTab {
			cmdTok, argToks := splitCommandAndExtraArgs(reqCmdTrim, reqArgsTrim)
			if cmdTok == "" {
				cmdTok, argToks = splitCommandAndExtraArgs(launchCmd, "")
			}
			newProv = inferLaunchProvider(cmdTok)
			if hasForbiddenCodexSubcommand(newProv, argToks) {
				http.Error(w, "Codex 模式禁止非交互子命令", http.StatusBadRequest)
				return
			}
			var serr error
			newSafeCmd, newSafeArgs, serr = sanitizeAndValidateLaunchSpec(newProv, launchSourceAPI, cmdTok, argToks)
			if serr != nil {
				http.Error(w, serr.Error(), http.StatusBadRequest)
				return
			}
		}
		hasInitialAlias := strings.TrimSpace(req.Alias) != ""
		var activeAliasOwnersSnapshot []aliasActiveOwner
		if hasInitialAlias {
			activeAliasOwnersSnapshot = mgr.activeAliasOwners(getCachedTitle)
			if _, conflictErr, aerr := aliases.CheckConflict(req.Alias, req.ForceTransfer, activeAliasOwnersSnapshot); aerr != nil {
				writeAliasErrorHTTP(w, aerr)
				return
			} else if conflictErr != nil {
				writeAliasErrorHTTP(w, conflictErr)
				return
			}
		}
		hasInitialRole := strings.TrimSpace(req.RoleID) != ""
		var initialRoleInput SessionRoleInput
		if hasInitialRole {
			initialRoleInput = SessionRoleInput{
				RoleID:           req.RoleID,
				Name:             req.Name,
				Badge:            req.Badge,
				Color:            req.Color,
				Prompt:           req.Prompt,
				ExtraConstraints: req.ExtraConstraints,
				Enforcement:      req.Enforcement,
			}
			if _, rerr := validateAndBuildSessionRole(initialRoleInput); rerr != nil {
				http.Error(w, rerr.Error(), http.StatusBadRequest)
				return
			}
		}
		info, err := spawnNewTabFn(req.Cwd)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		launchProv := newProv
		if launchProv == "" {
			launchProv = inferLaunchProvider(launchCmd)
		}
		effectiveCmd := reqCmdTrim
		if effectiveCmd == "" {
			effectiveCmd = launchCmd
		}
		needLaunch := !isRedundantShellLaunch(effectiveCmd, req.Args, info.Shell)
		if needLaunch && !isPlainShellTab {
			formatted, ferr := formatSafeLaunchCommand(info.Shell, newSafeCmd, newSafeArgs)
			if ferr != nil {
				http.Error(w, ferr.Error(), http.StatusBadRequest)
				return
			}
			launchCmd = formatted
		}
		mgr.markTabFresh(info.PID, info.StartedAt, launchProv)
		if mgr.sessionMeta != nil {
			nowMs := time.Now().UnixMilli()
			upd := SessionMetaUpdate{Provider: launchProv}
			effCwd := sanitizeTabCwd(req.Cwd)
			if effCwd == "" {
				effCwd = info.Cwd
			}
			if effCwd != "" {
				upd.Cwd = effCwd
				upd.CwdSource = cwdSourceAPI
				upd.CwdUpdatedAt = nowMs
			}
			if needLaunch && !isPlainShellTab && newSafeCmd != "" {
				upd.LaunchCmd = newSafeCmd
				upd.LaunchArgs = stripSessionAndEphemeralArgs(launchProv, newSafeArgs)
				upd.LaunchSource = launchSourceAPI
				upd.LaunchUpdatedAt = nowMs
				upd.HasLaunch = true
			}
			if upd.Cwd != "" || upd.HasLaunch {
				mgr.sessionMeta.Upsert("", info.PID, upd)
			}
		}
		initialAlias := ""
		initialAliasTransferred := ""
		if hasInitialAlias {
			freshOwners := mgr.activeAliasOwners(getCachedTitle)
			if rec, tf, aerr := aliases.Set("", info.PID, req.Alias, req.ForceTransfer, freshOwners); aerr == nil {
				initialAlias = rec.Alias
				initialAliasTransferred = tf
				mgr.notify()
			}
		}
		var initialRoleSum *SessionRoleSummary
		if hasInitialRole {
			if createdRole, rerr := roles.Set("", info.PID, initialRoleInput); rerr == nil {
				sum := summarizeSessionRole(createdRole)
				initialRoleSum = &sum
				mgr.notify()
			}
		}
		// Avoid spawning a redundant nested shell (e.g. running `pwsh` inside a fresh pwsh tab)
		// and inject CLI launch commands asynchronously so the HTTP response returns immediately.
		if needLaunch {
			dispatchLaunchCommandFn(mgr, rootCtx, info.PID, launchCmd)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusCreated)
		resp := map[string]any{
			"ok":         true,
			"wt_pid":     info.PID,
			"cwd":        info.Cwd,
			"launch_cmd": launchCmd,
		}
		if initialAlias != "" {
			resp["alias"] = initialAlias
			if initialAliasTransferred != "" {
				resp["transferred_from"] = initialAliasTransferred
			}
		}
		if initialRoleSum != nil {
			resp["role"] = initialRoleSum
		}
		_ = json.NewEncoder(w).Encode(resp)
	})

	// Resume an existing historical agy conversation in a new Windows Terminal tab.
	mux.HandleFunc("/api/agy/resume", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		var req struct {
			ConversationID  string `json:"conversation_id"`
			Cwd             string `json:"cwd"`
			Command         string `json:"command"`
			Args            string `json:"args"`
			FallbackCommand string `json:"fallback_command"`
			FallbackArgs    string `json:"fallback_args"`
			SaveAsDefault   bool   `json:"save_as_default"`
			ClearDefault    bool   `json:"clear_default"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !isValidConvID(req.ConversationID) {
			http.Error(w, "invalid conversation_id", http.StatusBadRequest)
			return
		}
		if prov, rawID := splitConvID(req.ConversationID); prov == providerAStudio && mgr.astudio != nil {
			if err := mgr.astudio.EnsureSessionLoaded(r.Context(), rawID); err != nil {
				http.Error(w, sanitizeAStudioErrorText(err.Error()), http.StatusBadGateway)
				return
			}
			vpid := mgr.astudio.VirtualPIDForSession(rawID)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":              true,
				"wt_pid":          vpid,
				"conversation_id": req.ConversationID,
				"reused":          true,
			})
			return
		}
		prov, rawID := splitConvID(req.ConversationID)
		effectiveConvID := req.ConversationID
		effectiveProv := prov
		if prov == providerAgyDesktop {
			effectiveConvID = rawID
			effectiveProv = providerAgy
		}

		wantClear := req.ClearDefault
		wantSave := req.SaveAsDefault && !wantClear

		// Resolve and validate launch spec & CWD purely in memory (zero disk mutation yet).
		resolvedCmd, resolvedArgs, replaySrc, usedExplicitLaunch, lerr := resolveResumeLaunchSpec(
			mgr.sessionMeta, effectiveConvID, effectiveProv,
			req.Command, req.Args, req.FallbackCommand, req.FallbackArgs,
			wantSave, wantClear,
		)
		if lerr != nil {
			http.Error(w, lerr.Error(), http.StatusBadRequest)
			return
		}

		spawnCwd, origCwd, cwdFallback := resolveResumeSpawnCwdWithMeta(mgr.sessionMeta, effectiveConvID, req.ConversationID, req.Cwd, wantClear)
		explicitValidCwd := sanitizeTabCwd(req.Cwd)
		nowMs := time.Now().UnixMilli()

		persistResumeMeta := func(extraFallbackCwd string) bool {
			if mgr.sessionMeta == nil {
				return false
			}
			mutated := false
			if wantClear {
				if mgr.sessionMeta.ClearManualLock(effectiveConvID) {
					mutated = true
				}
				return mutated
			}
			if wantSave {
				lockCwd := explicitValidCwd
				if lockCwd == "" {
					lockCwd = spawnCwd
				}
				if lockCwd == "" {
					lockCwd = sanitizeStoredCwd(extraFallbackCwd)
				}
				upd := SessionMetaUpdate{
					Provider:        effectiveProv,
					LaunchCmd:       resolvedCmd,
					LaunchArgs:      resolvedArgs,
					LaunchSource:    launchSourceManual,
					LaunchUpdatedAt: nowMs,
					HasLaunch:       true,
				}
				if lockCwd != "" {
					upd.Cwd = lockCwd
					upd.CwdSource = cwdSourceManual
					upd.CwdUpdatedAt = nowMs
				}
				if mgr.sessionMeta.Upsert(effectiveConvID, 0, upd) {
					mutated = true
				}
				return mutated
			}
			upd := SessionMetaUpdate{Provider: effectiveProv}
			if explicitValidCwd != "" {
				upd.Cwd = explicitValidCwd
				upd.CwdSource = cwdSourceAPI
				upd.CwdUpdatedAt = nowMs
			}
			if usedExplicitLaunch {
				upd.LaunchCmd = resolvedCmd
				upd.LaunchArgs = resolvedArgs
				upd.LaunchSource = launchSourceAPI
				upd.LaunchUpdatedAt = nowMs
				upd.HasLaunch = true
			}
			if upd.Cwd != "" || upd.HasLaunch {
				if mgr.sessionMeta.Upsert(effectiveConvID, 0, upd) {
					mutated = true
				}
			}
			return mutated
		}

		// If already bound to a live tab (reused: true), apply clear_default / save_as_default first (P1-4),
		// then return the latest resume_* fields.
		tabs, _ := mgr.listConversationsAndTabs(getCachedTitle)
		for _, t := range tabs {
			if (t.ConversationID == effectiveConvID || t.ConversationID == req.ConversationID) && t.HasAgy {
				if persistResumeMeta(t.Cwd) || wantClear {
					mgr.notify()
				}
				resp := map[string]any{
					"ok":              true,
					"wt_pid":          t.WTPID,
					"conversation_id": t.ConversationID,
					"cwd":             t.Cwd,
					"reused":          true,
				}
				if mgr.sessionMeta != nil {
					applyResumeMetaToMap(resp, mgr.sessionMeta.BuildResumeMetaView(t.ConversationID, t.WTPID, t.Cwd, cwdSourceTab))
				}
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				_ = json.NewEncoder(w).Encode(resp)
				return
			}
		}
		if prov == providerAgyDesktop {
			if err := syncAgyDesktopSessionToCLI(rawID); err != nil {
				http.Error(w, "同步 Antigravity Desktop 会话到 CLI 目录失败: "+err.Error(), http.StatusInternalServerError)
				return
			}
			invalidateDiscoverCache()
		}

		info, err := spawnNewTabFn(spawnCwd)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		launchCmd, ferr := buildSafeResumeCommand(info.Shell, effectiveProv, rawID, replaySrc, resolvedCmd, resolvedArgs)
		if ferr != nil {
			http.Error(w, ferr.Error(), http.StatusBadRequest)
			return
		}
		// P1-3: Persist sessionMeta ONLY after buildSafeResumeCommand succeeds so failed spawns/validations never leave stale locks.
		persistResumeMeta(info.Cwd)
		mgr.setBinding(agyBinding{
			WTPID:            info.PID,
			SessionStartedAt: info.StartedAt,
			Provider:         effectiveProv,
			ConversationID:   effectiveConvID,
			Source:           "manual",
			UpdatedAt:        time.Now(),
		})
		dispatchLaunchCommandFn(mgr, rootCtx, info.PID, launchCmd)

		resp := map[string]any{
			"ok":              true,
			"wt_pid":          info.PID,
			"conversation_id": effectiveConvID,
			"cwd":             info.Cwd,
			"reused":          false,
			"launch_cmd":      launchCmd,
		}
		if cwdFallback {
			resp["cwd_fallback"] = true
			if origCwd != "" {
				resp["orig_cwd"] = origCwd
			}
		}
		if mgr.sessionMeta != nil {
			applyResumeMetaToMap(resp, mgr.sessionMeta.BuildResumeMetaView(effectiveConvID, info.PID, info.Cwd, cwdSourceTab))
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(resp)
	})

	// Real-time WebSocket stream for a single agy conversation (initial tail + lightweight delta updates).
	mux.HandleFunc("/ws/agy/chat", func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("[agy-ws] recovered panic in /ws/agy/chat: %v", rec)
			}
		}()
		if !checkAuth(w, r) {
			return
		}
		convID := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
		pidNum, _ := strconv.Atoi(r.URL.Query().Get("pid"))
		initLimit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if initLimit <= 0 || initLimit > 100 {
			initLimit = 25
		}

		var lockedConvID string
		resolveTarget := func() (string, uint32, string) {
			cid, bpid, hookRun := mgr.resolveBindingFast(convID, pidNum, getCachedTitle)
			if convID == "" {
				if isValidConvID(cid) {
					lockedConvID = cid
				} else if bpid > 0 {
					// Live tab cleared (/clear) — drop previous lock so blank state propagates.
					lockedConvID = ""
				} else if lockedConvID != "" {
					// Bound terminal exited after promotion — keep serving the canonical history read-only.
					return lockedConvID, 0, ""
				}
			}
			return cid, bpid, hookRun
		}

		isRemoteClient := isRemoteOrMobileClient(r)
		wsIsHumanCaller := isVerifiedHumanBrowserOrMobile(r, mgr.getUINonces())
		ws, err := upgradeWebSocket(w, r)
		if err != nil {
			return
		}
		defer ws.Close()
		ws.SetReadIdleTimeout(70 * time.Second)

		var wsWriteMu sync.Mutex
		writeWSFrame := func(op byte, payload []byte) error {
			wsWriteMu.Lock()
			defer wsWriteMu.Unlock()
			return ws.WriteFrame(op, payload)
		}
		writeWSJSON := func(v any) error {
			payload, merr := json.Marshal(v)
			if merr != nil {
				return merr
			}
			return writeWSFrame(wsOpText, payload)
		}
		emitSendAck := func(clientMsgID string, queued bool, pid uint32, cid string, deduplicated bool) {
			ack := map[string]any{
				"type":            "send_ack",
				"queued":          queued,
				"pid":             pid,
				"conversation_id": cid,
			}
			if clientMsgID != "" {
				ack["client_msg_id"] = clientMsgID
			}
			if deduplicated {
				ack["deduplicated"] = true
			}
			_ = writeWSJSON(ack)
		}
		emitSendError := func(clientMsgID, code, errMsg string) {
			er := map[string]any{
				"type":  "send_error",
				"code":  code,
				"error": errMsg,
			}
			if clientMsgID != "" {
				er["client_msg_id"] = clientMsgID
			}
			_ = writeWSJSON(er)
		}

		done := make(chan struct{})
		wsCtx, wsCancel := context.WithCancel(rootCtx)
		var once sync.Once
		stop := func() {
			once.Do(func() {
				wsCancel()
				close(done)
				_ = ws.Close()
			})
		}
		defer stop()

		type wsSendReq struct {
			text        string
			control     string
			mode        string
			clientMsgID string
		}
		wsSendCh := make(chan wsSendReq, 16)
		go func() {
			defer func() {
				if rec := recover(); rec != nil {
					log.Printf("[agy-ws] recovered panic in send worker: %v", rec)
				}
			}()
			for {
				select {
				case <-done:
					return
				case req := <-wsSendCh:
					if req.control == "" && strings.TrimSpace(req.text) == "" {
						emitSendError(req.clientMsgID, "empty_message", "发送内容不能为空")
						continue
					}
					if req.control == "" {
						if _, idErr := normalizeClientMsgID(req.clientMsgID); idErr != nil {
							emitSendError("", "invalid_client_msg_id", idErr.Error())
							continue
						}
					}
					if !wsIsHumanCaller && (hasActiveNonExpiredFedTurn() || hasAnyActiveVoiceReadOnlyTurn()) {
						emitSendError(req.clientMsgID, "fed_causal_identity_missing", "当前主机存在活跃受控/只读轮次，非人类 WS 调用禁止直接写终端")
						continue
					}
					var reqPID uint32
					if pidNum > 0 {
						reqPID = uint32(pidNum)
					}
					targetCID, bpid, werr := mgr.resolveWriteTarget(convID, reqPID, getCachedTitle)
					if werr != nil || bpid == 0 {
						msg := "目标终端不可用或未绑定"
						if werr != nil {
							msg = werr.Error()
						}
						emitSendError(req.clientMsgID, "target_unavailable", msg)
						continue
					}
					if req.control != "" {
						if !mgr.waitPendingLaunchStop(done, rootCtx, bpid) {
							select {
							case <-done:
								return
							default:
								emitSendError(req.clientMsgID, "launch_canceled", "会话启动等待已取消，消息未发送")
								stop()
								return
							}
						}
						if targetProv, targetRawID := splitConvID(targetCID); targetProv == providerAStudio && mgr.astudio != nil {
							if serr := mgr.astudio.SendControl(rootCtx, targetRawID, req.control); serr != nil {
								emitSendError(req.clientMsgID, "send_failed", sanitizeAStudioErrorText(serr.Error()))
							} else {
								emitSendAck(req.clientMsgID, false, bpid, targetCID, false)
							}
						} else {
							mgr.recordTabInput(bpid)
							if serr := sendAgyControl(bpid, req.control); serr != nil {
								emitSendError(req.clientMsgID, "send_failed", serr.Error())
							} else {
								if wsIsHumanCaller {
									_ = ClearVoiceReadOnlyTurn(bpid)
								}
								emitSendAck(req.clientMsgID, false, bpid, targetCID, false)
							}
						}
						mgr.notify()
						continue
					}

					// Cross-transport (WS + HTTP) client_msg_id idempotency guard for text sends.
					dedupClaim, dedupHitRes, dedupHitErr, dedupHit := mgr.getClientMsgDedup().Acquire(wsCtx, targetCID, bpid, req.clientMsgID)
					if dedupHit {
						if dedupHitErr == nil {
							if dedupHitRes.Dropped {
								reason := dedupHitRes.DropReason
								if reason == "" {
									reason = "消息已被去重拦截"
								}
								emitSendError(req.clientMsgID, "dropped", reason)
							} else {
								emitSendAck(req.clientMsgID, false, bpid, targetCID, true)
							}
						} else if wsCtx.Err() != nil {
							return
						} else if errors.Is(dedupHitErr, errPendingAuthPrompt) {
							emitSendError(req.clientMsgID, "pending_auth_prompt", dedupHitErr.Error())
						} else {
							emitSendError(req.clientMsgID, "send_failed", dedupHitErr.Error())
						}
						continue
					}
					if !dedupClaim.IsLeader {
						emitSendError("", "invalid_client_msg_id", dedupHitErr.Error())
						continue
					}

					wsShouldStop := func() bool {
						defer dedupClaim.AbortIfPending(errors.New("ws send aborted"))
						if !mgr.waitPendingLaunchStop(done, rootCtx, bpid) {
							dedupClaim.Complete(errors.New("会话启动等待已取消，消息未发送"), false, clientMsgDedupResult{})
							select {
							case <-done:
								return true
							default:
								emitSendError(req.clientMsgID, "launch_canceled", "会话启动等待已取消，消息未发送")
								stop()
								return true
							}
						}
						if targetProv, targetRawID := splitConvID(targetCID); targetProv == providerAStudio && mgr.astudio != nil {
							totalItems := mgr.cachedTranscriptItemCount(targetCID)
							var sendErr error
							func() {
								handle := queues.BeginDirectSend(targetCID, bpid)
								delivered := false
								defer func() {
									queues.EndDirectSend(handle, totalItems, delivered)
								}()
								sendText := mgr.maybeAppendSessionAliasMappingHint(req.text, getCachedTitle)
								sendText, roleCompatRev := maybePrependSendCompatRole(roles, providerAStudio, targetCID, bpid, sendText)
								_, sendErr = mgr.astudio.SendMessage(rootCtx, targetRawID, "", sendText)
								if sendErr == nil {
									delivered = true
									if roleCompatRev > 0 {
										roles.MarkSendCompatInjected(targetCID, bpid, roleCompatRev)
									}
									if mgr.teams != nil && isValidConvID(targetCID) {
										mgr.teams.IngestPromptSignals(targetCID, "", req.text, mgr.activeTabsSnapshotForTeam(), time.Now())
									}
									mgr.dismissed.Clear(targetCID, bpid)
								}
							}()
							if sendErr != nil {
								cleanErr := errors.New(sanitizeAStudioErrorText(sendErr.Error()))
								dedupClaim.Complete(cleanErr, false, clientMsgDedupResult{PID: bpid, ConversationID: targetCID})
								emitSendError(req.clientMsgID, "send_failed", cleanErr.Error())
							} else {
								dedupClaim.Complete(nil, false, clientMsgDedupResult{PID: bpid, ConversationID: targetCID, Delivered: true})
								emitSendAck(req.clientMsgID, false, bpid, targetCID, false)
							}
							mgr.notify()
							return false
						}

						if mgr.authPrompts != nil && mgr.authPrompts.GetForWT(bpid) != nil {
							dedupClaim.Complete(errPendingAuthPrompt, false, clientMsgDedupResult{PID: bpid, ConversationID: targetCID})
							emitSendError(req.clientMsgID, "pending_auth_prompt", errPendingAuthPrompt.Error())
							return false
						}
						if wsIsHumanCaller {
							_ = ClearVoiceReadOnlyTurn(bpid)
						}
						totalItems := mgr.cachedTranscriptItemCount(targetCID)
						var sendErr error
						func() {
							handle := queues.BeginDirectSend(targetCID, bpid)
							deliveredOrUncertain := false
							defer func() {
								queues.EndDirectSend(handle, totalItems, deliveredOrUncertain)
							}()
							mgr.recordTabInput(bpid)
							targetProv := mgr.resolveProviderForTarget(targetCID, bpid)
							sendText := mgr.maybeAppendSessionAliasMappingHint(req.text, getCachedTitle)
							sendText, roleCompatRev := maybePrependSendCompatRole(roles, targetProv, targetCID, bpid, sendText)
							sendErr = directSendPromptFn(bpid, sendText, strings.EqualFold(req.mode, "steer"))
							deliveredOrUncertain = sendErr == nil || errors.Is(sendErr, ErrBrokerAckTimeout)
							if deliveredOrUncertain && roleCompatRev > 0 {
								roles.MarkSendCompatInjected(targetCID, bpid, roleCompatRev)
							}
							if sendErr == nil && isResetConversationCommand(req.text) {
								mgr.markTabCleared(bpid)
								queues.ClearActivePrompt(targetCID, bpid)
							} else if sendErr == nil {
								if mgr.teams != nil && isValidConvID(targetCID) {
									mgr.teams.IngestPromptSignals(targetCID, "", req.text, mgr.activeTabsSnapshotForTeam(), time.Now())
								}
								queues.RecordActivePrompt(targetCID, bpid, "", req.text, time.Now().UnixMilli(), "direct")
							}
							if sendErr == nil {
								mgr.dismissed.Clear(targetCID, bpid)
							}
						}()
						if sendErr != nil {
							dedupClaim.Complete(sendErr, errors.Is(sendErr, ErrBrokerAckTimeout), clientMsgDedupResult{PID: bpid, ConversationID: targetCID})
							emitSendError(req.clientMsgID, "send_failed", sendErr.Error())
						} else {
							dedupClaim.Complete(nil, false, clientMsgDedupResult{PID: bpid, ConversationID: targetCID, Delivered: true})
							emitSendAck(req.clientMsgID, false, bpid, targetCID, false)
						}
						mgr.notify()
						return false
					}()
					if wsShouldStop {
						return
					}
				}
			}
		}()

		// Read loop: allow sending chat messages/controls over WS too, and detect client close.
		go func() {
			defer func() {
				if rec := recover(); rec != nil {
					log.Printf("[agy-ws] recovered panic in read loop: %v", rec)
				}
				stop()
			}()
			for {
				op, data, err := ws.ReadFrame()
				if err != nil {
					return
				}
				if op == wsOpText && len(data) > 0 {
					var msg struct {
						Type        string `json:"type"`
						Text        string `json:"text"`
						Control     string `json:"control"`
						Mode        string `json:"mode"`
						ClientMsgID string `json:"client_msg_id"`
					}
					if json.Unmarshal(data, &msg) == nil && msg.Type == "send" {
						select {
						case wsSendCh <- wsSendReq{
							text:        msg.Text,
							control:     msg.Control,
							mode:        msg.Mode,
							clientMsgID: strings.TrimSpace(msg.ClientMsgID),
						}:
						case <-done:
							return
						default:
							emitSendError(strings.TrimSpace(msg.ClientMsgID), "send_queue_full", "发送队列已满，请稍后重试")
						}
					}
				}
			}
		}()

		notifyCh, unsub := mgr.subscribe()
		defer unsub()
		evCh, unsubEv := mgr.subscribeEvents()
		defer unsubEv()

		var lastSig string
		var lastSentConvID string
		var lastSentEmpty bool
		var lastSentBound uint32
		var lastSentRun string
		var lastSentMainRun string
		var lastSentReason string
		var lastSentReviewKind string
		var lastSentReviewTargetSeq int
		var lastSentHasPlanSteps bool
		var lastSentPlanStepsUpdatedAt time.Time
		var lastSentHasPendingPrompt bool
		var lastTailHash string
		var lastQueueRev uint64
		var lastDismissRev uint64
		var lastDraftAt int64
		var lastDraftLen int
		var lastAuthPromptSig string
		var lastRoleSig string
		var lastAlias string
		var lastTeamSig string
		var lastResumeMetaSig string
		var lastFedSig string
		var lastRTSig string
		var sentInitial bool
		var lastTotalCount int

		computeFedStateForWS := func(cid string, bpid uint32) (*FedExposureSummary, *FedActiveTurnSummary, string) {
			var expSum *FedExposureSummary
			var turnSum *FedActiveTurnSummary
			if fm := mgr.getFedMgr(); fm != nil {
				var g *FedExposureGrant
				if isValidConvID(cid) {
					g = fm.Store().GetActiveExposureForSession("conv:" + strings.TrimSpace(cid))
				}
				if g == nil && bpid > 0 {
					g = fm.Store().GetActiveExposureForSession(fmt.Sprintf("pid:%d", bpid))
				}
				expSum = fedExposureSummaryFromGrant(g, time.Now())
			}
			if bpid > 0 {
				if turn, _ := ReadActiveFedTurn(bpid); turn != nil {
					turnSum = turn.Summary()
				}
			}
			var sb strings.Builder
			if expSum != nil {
				fmt.Fprintf(&sb, "e:%s:%s:%t:%d", expSum.GrantID, expSum.Tier, expSum.UnsafeSoftCLI, expSum.ExpiresAtMs)
			}
			if turnSum != nil {
				fmt.Fprintf(&sb, "|t:%s:%s:%t:%d", turnSum.ReqID, turnSum.Tier, turnSum.DoneSent, turnSum.ExpiresAtMs)
			}
			return expSum, turnSum, sb.String()
		}

		authPromptSig := func(p *PendingAuthPrompt) string {
			if p == nil {
				return ""
			}
			return p.PromptID + ":" + p.EchoState
		}

		sendEmptySnapshot := func(cid, prov string, bpid uint32, curDraft ServerSessionDraft, pendingAuth *PendingAuthPrompt, curAlias string, curRole *SessionRoleSummary, curTeam *SessionTeamInfo, curResumeMeta ResumeMetaView, curRTState TabRoundtableState, sv sessionStateView) bool {
			qRev := queues.Revision()
			dRev := mgr.dismissed.Revision()
			authSig := authPromptSig(pendingAuth)
			rSig := roleSummarySig(curRole)
			tSig := teamInfoSig(curTeam)
			rmSig := resumeMetaViewSig(curResumeMeta)
			rtSig := tabRoundtableStateSig(curRTState)
			lastSig = ""
			lastSentConvID = cid
			lastSentEmpty = true
			lastSentBound = bpid
			lastSentRun = sv.State
			lastSentReason = sv.Reason
			lastSentReviewKind = sv.ReviewKind
			lastSentReviewTargetSeq = sv.ReviewTargetSeq
			lastTailHash = ""
			lastQueueRev = qRev
			lastDismissRev = dRev
			lastDraftAt = curDraft.UpdatedAt
			lastDraftLen = len(curDraft.Text)
			lastAuthPromptSig = authSig
			lastRoleSig = rSig
			lastAlias = curAlias
			lastTeamSig = tSig
			lastResumeMetaSig = rmSig
			lastRTSig = rtSig
			lastTotalCount = 0
			sentInitial = true
			mainRunState := sv.MainState
			if mainRunState == "" {
				mainRunState = sv.State
			}
			lastSentMainRun = mainRunState
			lastSentHasPlanSteps = false
			lastSentPlanStepsUpdatedAt = time.Time{}
			lastSentHasPendingPrompt = pendingAuth != nil
			frame := map[string]any{
				"type":                "snapshot",
				"conversation_id":     cid,
				"provider":            prov,
				"title":               "新对话",
				"bound_pid":           bpid,
				"run_state":           sv.State,
				"main_run_state":      mainRunState,
				"running_subagents":   0,
				"running_tasks":       0,
				"waiting_timers":      0,
				"has_pending_auth":    pendingAuth != nil,
				"state_seq":           sv.Seq,
				"alias":               curAlias,
				"role":                curRole,
				"team":                curTeam,
				"items":               []AgyChatItem{},
				"queued_prompts":      queues.List(cid, bpid),
				"queue_status":        queues.BuildStatus(cid, bpid, sv.State, sv.Reason, nil),
				"draft_text":          curDraft.Text,
				"draft_updated_at":    curDraft.UpdatedAt,
				"pending_auth_prompt": pendingAuth,
				"has_more":            false,
				"total_count":         0,
				"running_tasks_count": 0,
				"active_timers":       []AgyTimerSummary{},
				"active_tasks":        []AgyTaskSummary{},
				"plan_steps":          []AgyPlanStep{},
			}
			if sv.Reason != "" {
				frame["state_reason"] = sv.Reason
			}
			if sv.ReviewKind != "" {
				frame["review_kind"] = sv.ReviewKind
			}
			if sv.ReviewTargetSeq > 0 {
				frame["review_target_seq"] = sv.ReviewTargetSeq
			}
			if expSum, turnSum, fSig := computeFedStateForWS(cid, bpid); fSig != "" || lastFedSig != "" {
				lastFedSig = fSig
				if expSum != nil {
					frame["fed_exposure"] = expSum
				}
				if turnSum != nil {
					frame["active_fed_turn"] = turnSum
				}
			}
			applyResumeMetaToMap(frame, curResumeMeta)
			applyRoundtableStateToMap(frame, curRTState)
			return writeWSJSON(frame) == nil
		}

		pushUpdate := func(force bool) bool {
			if isRemoteClient {
				mgr.authPrompts.TouchMobileActivity()
			}
			cid, bpid, hookRun := resolveTarget()
			_, hookReason := mgr.hookStateReasonForBinding(bpid, cid)
			qRev := queues.Revision()
			dRev := mgr.dismissed.Revision()
			curDraft := drafts.Get(cid, bpid)
			curAlias := aliases.Get(cid, bpid)
			curRole := roles.GetSummary(cid, bpid)
			roleSig := roleSummarySig(curRole)
			curTeam := mgr.computeTeamForSession(cid)
			tSig := teamInfoSig(curTeam)
			var curResumeMeta ResumeMetaView
			if mgr.sessionMeta != nil {
				fbCwd := ""
				fbSrc := ""
				if isValidConvID(cid) {
					fbCwd = lookupSessionCwd(cid)
					if fbCwd != "" {
						fbSrc = cwdSourceTranscript
					}
				}
				curResumeMeta = mgr.sessionMeta.BuildResumeMetaView(cid, bpid, fbCwd, fbSrc)
			}
			rmSig := resumeMetaViewSig(curResumeMeta)
			pendingAuth := mgr.authPrompts.GetForWT(bpid)
			authSig := authPromptSig(pendingAuth)
			retryEx := mgr.isRetryExhaustedNonBlocking(bpid)
			curFedExp, curFedTurn, fedSig := computeFedStateForWS(cid, bpid)
			curRTState := mgr.roundtables.LookupSessionRoundtableState(cid, bpid)
			rtSig := tabRoundtableStateSig(curRTState)
			draftChanged := curDraft.UpdatedAt != lastDraftAt || len(curDraft.Text) != lastDraftLen || authSig != lastAuthPromptSig || dRev != lastDismissRev || roleSig != lastRoleSig || curAlias != lastAlias || tSig != lastTeamSig || rmSig != lastResumeMetaSig || fedSig != lastFedSig || rtSig != lastRTSig
			if !isValidConvID(cid) {
				liveTitle := mgr.liveTitle(bpid, getCachedTitle)
				sv := mgr.resolveUnifiedSessionStateNonBlocking("", bpid, stateIdle, "", 0, hookRun, hookReason, liveTitle, 0, 0, 0)
				if force || !sentInitial || !lastSentEmpty || lastSentConvID != "" || bpid != lastSentBound || qRev != lastQueueRev || draftChanged || sv.State != lastSentRun || sv.Reason != lastSentReason || sv.ReviewKind != lastSentReviewKind || sv.ReviewTargetSeq != lastSentReviewTargetSeq {
					return sendEmptySnapshot("", "", bpid, curDraft, pendingAuth, curAlias, curRole, nil, curResumeMeta, curRTState, sv)
				}
				return true
			}
			if prov, rawID := splitConvID(cid); prov == providerAStudio && mgr.astudio != nil {
				customTitle := mgr.getCustomTitle(cid)
				convSwitched := sentInitial && (cid != lastSentConvID || lastSentEmpty)
				if !sentInitial || convSwitched {
					loadCtx, loadCancel := context.WithTimeout(rootCtx, 12*time.Second)
					_ = mgr.astudio.EnsureSessionLoaded(loadCtx, rawID)
					loadCancel()
				}
				parsed, apq, avpid, aerr := mgr.astudio.GetTranscript(rawID)
				if aerr != nil {
					return true
				}
				if len(parsed.items) > 0 {
					parsed.items = sanitizeVoiceDirectiveItems(parsed.items)
				}
				if avpid > 0 {
					bpid = avpid
					curRTState = mgr.roundtables.LookupSessionRoundtableState(cid, bpid)
					rtSig = tabRoundtableStateSig(curRTState)
				}
				aReviewKind := reviewKindFromTranscript(parsed.runState, parsed.stateReason)
				aReviewTargetSeq := 0
				if parsed.runState == stateNeedsReview {
					aReviewTargetSeq = parsed.reviewTargetSeq
				}
				aRev := mgr.astudio.SessionRevision(rawID)
				sig := fmt.Sprintf("astudio:%s:%d:%d:%s:%d:%d:%d:%d:%s:%s:%s:%s:%d:%s", cid, aRev, bpid, customTitle, qRev, dRev, curDraft.UpdatedAt, len(curDraft.Text), roleSig, curAlias, tSig, aReviewKind, aReviewTargetSeq, rtSig)
				astudioPlanCutoff := effectivePlanStepsIdleStaleCutoff()
				astudioPlanExpired := lastSentHasPlanSteps &&
					lastSentMainRun != stateRunning &&
					!lastSentHasPendingPrompt &&
					!lastSentPlanStepsUpdatedAt.IsZero() &&
					astudioPlanCutoff > 0 &&
					time.Since(lastSentPlanStepsUpdatedAt) >= astudioPlanCutoff
				if !force && !convSwitched && !astudioPlanExpired && sig == lastSig && bpid == lastSentBound && aReviewKind == lastSentReviewKind && aReviewTargetSeq == lastSentReviewTargetSeq && rtSig == lastRTSig {
					return true
				}
				chatTitle := customTitle
				if chatTitle == "" {
					chatTitle = parsed.title
				}
				var outItems []AgyChatItem
				var hasMore bool
				msgType := "snapshot"
				if !sentInitial || force || convSwitched {
					outItems, hasMore = sliceChatItems(parsed.items, 0, initLimit)
					msgType = "snapshot"
				} else {
					deltaCount := len(parsed.items) - lastTotalCount + 4
					if deltaCount < 4 {
						deltaCount = 4
					}
					if deltaCount > initLimit {
						deltaCount = initLimit
					}
					outItems, hasMore = sliceChatItems(parsed.items, 0, deltaCount)
					msgType = "tail"
				}
				outItems = projectRoundtableChatItems(parsed.items, outItems, mgr.roundtables)
				activePlanSteps := planStepsForClientWithMeta(parsed.planSteps, parsed.runState, parsed.planStepsUpdatedAt, apq != nil)
				lastSig = sig
				lastSentConvID = cid
				lastSentEmpty = false
				lastSentBound = bpid
				lastSentRun = parsed.runState
				lastSentMainRun = parsed.runState
				lastSentReason = parsed.stateReason
				lastSentReviewKind = aReviewKind
				lastSentReviewTargetSeq = aReviewTargetSeq
				lastSentHasPlanSteps = len(activePlanSteps) > 0
				if lastSentHasPlanSteps {
					lastSentPlanStepsUpdatedAt = parsed.planStepsUpdatedAt
				} else {
					lastSentPlanStepsUpdatedAt = time.Time{}
				}
				lastSentHasPendingPrompt = apq != nil
				lastQueueRev = qRev
				lastDismissRev = dRev
				lastDraftAt = curDraft.UpdatedAt
				lastDraftLen = len(curDraft.Text)
				lastRoleSig = roleSig
				lastAlias = curAlias
				lastTeamSig = tSig
				lastRTSig = rtSig
				lastTotalCount = len(parsed.items)
				sentInitial = true
				frame := map[string]any{
					"type":                    msgType,
					"conversation_id":         cid,
					"provider":                providerAStudio,
					"title":                   chatTitle,
					"bound_pid":               bpid,
					"run_state":               parsed.runState,
					"main_run_state":          parsed.runState,
					"running_subagents":       0,
					"running_tasks":           0,
					"waiting_timers":          0,
					"has_pending_auth":        false,
					"state_seq":               parsed.stateSeq,
					"alias":                   curAlias,
					"role":                    curRole,
					"team":                    curTeam,
					"last_seq":                parsed.lastSeq,
					"total_count":             len(parsed.items),
					"has_more":                hasMore,
					"items":                   outItems,
					"queued_prompts":          queues.List(cid, bpid),
					"draft_text":              curDraft.Text,
					"draft_updated_at":        curDraft.UpdatedAt,
					"pending_question":        apq,
					"pending_auth_prompt":     nil,
					"running_tasks_count":     0,
					"running_subagents_count": 0,
					"active_timers":           []AgyTimerSummary{},
					"active_tasks":            []AgyTaskSummary{},
					"plan_steps":              activePlanSteps,
				}
				if parsed.stateReason != "" {
					frame["state_reason"] = parsed.stateReason
				}
				if aReviewKind != "" {
					frame["review_kind"] = aReviewKind
				}
				if aReviewTargetSeq > 0 {
					frame["review_target_seq"] = aReviewTargetSeq
				}
				applyRoundtableStateToMap(frame, curRTState)
				return writeWSJSON(frame) == nil
			}
			prov, tp := resolveSessionPath(cid)
			if tp == "" {
				liveTitle := mgr.liveTitle(bpid, getCachedTitle)
				sv := mgr.resolveUnifiedSessionStateNonBlocking(cid, bpid, stateIdle, "", 0, hookRun, hookReason, liveTitle, 0, 0, 0)
				if bpid != 0 && (force || !sentInitial || !lastSentEmpty || lastSentConvID != cid || bpid != lastSentBound || qRev != lastQueueRev || draftChanged || sv.State != lastSentRun || sv.Reason != lastSentReason || sv.ReviewKind != lastSentReviewKind || sv.ReviewTargetSeq != lastSentReviewTargetSeq) {
					return sendEmptySnapshot(cid, prov, bpid, curDraft, pendingAuth, curAlias, curRole, curTeam, curResumeMeta, curRTState, sv)
				}
				return true
			}
			fi, err := os.Stat(tp)
			if err != nil {
				liveTitle := mgr.liveTitle(bpid, getCachedTitle)
				sv := mgr.resolveUnifiedSessionStateNonBlocking(cid, bpid, stateIdle, "", 0, hookRun, hookReason, liveTitle, 0, 0, 0)
				if bpid != 0 && os.IsNotExist(err) && (force || !sentInitial || !lastSentEmpty || lastSentConvID != cid || bpid != lastSentBound || qRev != lastQueueRev || draftChanged || sv.State != lastSentRun || sv.Reason != lastSentReason || sv.ReviewKind != lastSentReviewKind || sv.ReviewTargetSeq != lastSentReviewTargetSeq) {
					return sendEmptySnapshot(cid, prov, bpid, curDraft, pendingAuth, curAlias, curRole, curTeam, curResumeMeta, curRTState, sv)
				}
				return true
			}
			liveTitle := mgr.liveTitle(bpid, getCachedTitle)
			titleHint := ""
			if isRunningTitle(liveTitle) {
				titleHint = "R"
			} else if isIdleTitle(liveTitle) {
				titleHint = "I"
			}
			customTitle := mgr.getCustomTitle(cid)
			convSwitched := sentInitial && (cid != lastSentConvID || lastSentEmpty)
			var fullSigSize int64
			if isAgyFamilyProvider(prov) {
				_, rawID := splitConvID(cid)
				if ffi, ferr := os.Stat(agyFullTranscriptPathForProvider(prov, rawID)); ferr == nil {
					fullSigSize = ffi.Size()
				}
			}
			ctxStats, bgTasks, runningTasks, runningSubagents, waitingTimers := telemetry.getActivitySummaryWithTimers(cid)
			activeTimers := extractActiveTimers(bgTasks)
			if activeTimers == nil {
				activeTimers = []AgyTimerSummary{}
			}
			activeTasks := extractActiveTasks(bgTasks)
			if activeTasks == nil {
				activeTasks = []AgyTaskSummary{}
			}
			timerSig := activeTimersSig(activeTimers)
			taskSig := activeTasksSig(activeTasks)
			sig := fmt.Sprintf("%s:%d:%d:%d:%s:%s:%d:%d:%d:%d:%d:%d:%d:%s:%s:%t:%s:%s:%s:%s:%s:%s:%s:%s:%s", cid, fi.Size(), fi.ModTime().UnixNano(), fullSigSize, titleHint, customTitle, qRev, dRev, curDraft.UpdatedAt, len(curDraft.Text), runningTasks, runningSubagents, waitingTimers, timerSig, taskSig, retryEx, authSig, hookRun, hookReason, roleSig, curAlias, tSig, rmSig, fedSig, rtSig)
			planCutoff := effectivePlanStepsIdleStaleCutoff()
			planStepsMayHaveExpired := lastSentHasPlanSteps &&
				lastSentMainRun != stateRunning &&
				!lastSentHasPendingPrompt &&
				!lastSentPlanStepsUpdatedAt.IsZero() &&
				planCutoff > 0 &&
				time.Since(lastSentPlanStepsUpdatedAt) >= planCutoff
			mayHaveTimedOut := ((lastSentRun == stateRunning || lastSentMainRun == stateRunning) && time.Since(fi.ModTime()) > runningThinkingIdleCutoff) ||
				((lastSentRun == stateNeedsReview || lastSentRun == stateError || lastSentRun == stateWaiting) && time.Since(fi.ModTime()) > richStateStaleCutoff) ||
				planStepsMayHaveExpired
			if !force && !convSwitched && !mayHaveTimedOut && sig == lastSig && bpid == lastSentBound && (hookRun == "" || hookRun == lastSentRun) {
				return true
			}
			parsed, err := mgr.getParsedTranscript(cid)
			if err != nil {
				return true
			}
			chatTitle := customTitle
			if chatTitle == "" {
				chatTitle = parsed.title
			}
			sv := mgr.resolveUnifiedSessionStateWithReviewTargetNonBlocking(cid, bpid, parsed.runState, parsed.stateReason, parsed.stateSeq, parsed.reviewTargetSeq, parsed.size, hookRun, hookReason, liveTitle, runningTasks, runningSubagents, waitingTimers)
			runState := sv.State
			mainRunState := sv.MainState
			if mainRunState == "" {
				mainRunState = sv.State
			}

			var outItems []AgyChatItem
			var hasMore bool
			msgType := "snapshot"
			if !sentInitial || force || convSwitched {
				outItems, hasMore = sliceChatItems(parsed.items, 0, initLimit)
				msgType = "snapshot"
			} else {
				// Send only newly appended items plus the last 4 items (in case the latest tool card updated).
				deltaCount := len(parsed.items) - lastTotalCount + 4
				if deltaCount < 4 {
					deltaCount = 4
				}
				if deltaCount > initLimit {
					deltaCount = initLimit
				}
				outItems, hasMore = sliceChatItems(parsed.items, 0, deltaCount)
				msgType = "tail"
			}
			outItems = projectRoundtableChatItems(parsed.items, outItems, mgr.roundtables)

			curQueue := queues.List(cid, bpid)
			curQueueStatus := queues.BuildStatus(cid, bpid, runState, sv.Reason, parsed.items)
			pendingQ := findPendingQuestion(parsed.items)
			hasPendingPrompt := pendingQ != nil || pendingAuth != nil
			activePlanSteps := planStepsForClientWithMeta(parsed.planSteps, mainRunState, parsed.planStepsUpdatedAt, hasPendingPrompt)
			rawItems, _ := json.Marshal(outItems)
			rawQueue, _ := json.Marshal(curQueue)
			rawQueueStatus, _ := json.Marshal(curQueueStatus)
			rawDraft, _ := json.Marshal(curDraft)
			rawPlanSteps, _ := json.Marshal(activePlanSteps)
			h := sha256.New()
			_, _ = h.Write(rawItems)
			_, _ = h.Write(rawQueue)
			_, _ = h.Write(rawQueueStatus)
			_, _ = h.Write(rawDraft)
			_, _ = h.Write(rawPlanSteps)
			sum := h.Sum(nil)
			curHash := fmt.Sprintf("%s|%d|%s|%s|%s|%s|%d|%d|%d|%s|%d|%d|%d|%s|%s|%s|%s|%s|%s|%s|%s|%s|%x", cid, bpid, runState, mainRunState, sv.Reason, sv.ReviewKind, sv.ReviewTargetSeq, sv.Seq, len(parsed.items), chatTitle, runningTasks, runningSubagents, waitingTimers, timerSig, taskSig, authSig, roleSig, curAlias, tSig, rmSig, fedSig, rtSig, sum)
			if !force && !convSwitched && sentInitial && curHash == lastTailHash && runState == lastSentRun && sv.Reason == lastSentReason && sv.ReviewKind == lastSentReviewKind && sv.ReviewTargetSeq == lastSentReviewTargetSeq && bpid == lastSentBound {
				lastSig = sig
				lastSentMainRun = mainRunState
				lastSentHasPlanSteps = len(activePlanSteps) > 0
				if lastSentHasPlanSteps {
					lastSentPlanStepsUpdatedAt = parsed.planStepsUpdatedAt
				} else {
					lastSentPlanStepsUpdatedAt = time.Time{}
				}
				lastSentHasPendingPrompt = hasPendingPrompt
				lastQueueRev = qRev
				lastDismissRev = dRev
				lastDraftAt = curDraft.UpdatedAt
				lastDraftLen = len(curDraft.Text)
				lastAuthPromptSig = authSig
				lastRoleSig = roleSig
				lastAlias = curAlias
				lastTeamSig = tSig
				lastResumeMetaSig = rmSig
				lastFedSig = fedSig
				lastRTSig = rtSig
				return true
			}
			lastSig = sig
			lastSentConvID = cid
			lastSentEmpty = false
			lastSentBound = bpid
			lastSentRun = runState
			lastSentMainRun = mainRunState
			lastSentReason = sv.Reason
			lastSentReviewKind = sv.ReviewKind
			lastSentReviewTargetSeq = sv.ReviewTargetSeq
			lastSentHasPlanSteps = len(activePlanSteps) > 0
			if lastSentHasPlanSteps {
				lastSentPlanStepsUpdatedAt = parsed.planStepsUpdatedAt
			} else {
				lastSentPlanStepsUpdatedAt = time.Time{}
			}
			lastSentHasPendingPrompt = hasPendingPrompt
			lastTailHash = curHash
			lastQueueRev = qRev
			lastDismissRev = dRev
			lastDraftAt = curDraft.UpdatedAt
			lastDraftLen = len(curDraft.Text)
			lastAuthPromptSig = authSig
			lastRoleSig = roleSig
			lastAlias = curAlias
			lastTeamSig = tSig
			lastResumeMetaSig = rmSig
			lastFedSig = fedSig
			lastRTSig = rtSig
			lastTotalCount = len(parsed.items)
			sentInitial = true

			frame := map[string]any{
				"type":                    msgType,
				"conversation_id":         cid,
				"provider":                prov,
				"title":                   chatTitle,
				"bound_pid":               bpid,
				"run_state":               runState,
				"main_run_state":          mainRunState,
				"running_subagents":       runningSubagents,
				"running_tasks":           runningTasks,
				"waiting_timers":          waitingTimers,
				"has_pending_auth":        pendingAuth != nil,
				"state_seq":               sv.Seq,
				"alias":                   curAlias,
				"role":                    curRole,
				"team":                    curTeam,
				"last_seq":                parsed.lastSeq,
				"total_count":             len(parsed.items),
				"has_more":                hasMore,
				"items":                   outItems,
				"queued_prompts":          curQueue,
				"queue_status":            curQueueStatus,
				"draft_text":              curDraft.Text,
				"draft_updated_at":        curDraft.UpdatedAt,
				"pending_question":        pendingQ,
				"pending_auth_prompt":     pendingAuth,
				"context":                 ctxStats,
				"running_tasks_count":     runningTasks,
				"running_subagents_count": runningSubagents,
				"active_timers":           activeTimers,
				"active_tasks":            activeTasks,
				"plan_steps":              activePlanSteps,
			}
			// Always emit fed_exposure & active_fed_turn (including null) so frontend clears badges/banners on revoke/stop (P2-2).
			frame["fed_exposure"] = curFedExp
			frame["active_fed_turn"] = curFedTurn
			if sv.Reason != "" {
				frame["state_reason"] = sv.Reason
			}
			if sv.ReviewKind != "" {
				frame["review_kind"] = sv.ReviewKind
			}
			if sv.ReviewTargetSeq > 0 {
				frame["review_target_seq"] = sv.ReviewTargetSeq
			}
			applyResumeMetaToMap(frame, curResumeMeta)
			applyRoundtableStateToMap(frame, curRTState)
			return writeWSJSON(frame) == nil
		}

		if !pushUpdate(true) {
			return
		}

		pollTick := time.NewTicker(500 * time.Millisecond)
		defer pollTick.Stop()
		pingTick := time.NewTicker(20 * time.Second)
		defer pingTick.Stop()

		for {
			select {
			case <-done:
				return
			case evPayload := <-evCh:
				if err := writeWSFrame(wsOpText, evPayload); err != nil {
					return
				}
			case <-notifyCh:
				if !pushUpdate(false) {
					return
				}
			case <-pollTick.C:
				if !pushUpdate(false) {
					return
				}
			case <-pingTick.C:
				if err := writeWSFrame(wsOpPing, []byte("ka")); err != nil {
					return
				}
			}
		}
	})

	// On-demand host CPU/memory/uptime metrics API (zero background polling; registered here to avoid server/web.go contention).
	registerHostMetricsRoute(mux, checkAuth, func() int {
		return len(mgr.listLiveTabsOnly(getCachedTitle))
	})

	// Wave 3 W3-B/W3-C: Doctor Engine (health checks, safe self-healing, redacted bundle)
	// and Collab Roundtable v1 (controlled multi-model roundtable). Registered here to
	// avoid contention on server/web.go during parallel development.
	mgr.doctor = newDoctorEngine(mgr)
	registerDoctorRoutes(mux, checkAuth, mgr.doctor)
	mgr.roundtables = newRoundtableManager(stateRootDir(), mgr, getCachedTitle)
	registerCollabRoundtableRoutes(mux, checkAuth, mgr.roundtables)
	return mgr
}

var (
	sendAgyPromptFn         = sendAgyPrompt
	spawnNewTabFn           = spawnNewTab
	listLiveSessionsFn      = listLiveSessions
	dispatchLaunchCommandFn = func(m *agyManager, ctx context.Context, wtPID uint32, launchCmd string) {
		m.startLaunchCommandAsync(ctx, wtPID, launchCmd)
	}
)

// inspectLocalPeerMainBusy reports whether the target main session itself is busy and should
// queue an inbound same-host peer collaboration message instead of writing directly to the PTY.
// Only checks native MainRunState (never misclassifies an idle main session that merely has
// background subagents/timers running) plus hard interactive blockers (launch/auth/ask_question).
func (m *agyManager) inspectLocalPeerMainBusy(targetCID string, targetPID uint32, getCachedTitle func(uint32) string) (bool, string) {
	if m == nil || targetPID == 0 {
		return false, stateIdle
	}
	if m.hasPendingLaunch(targetPID) {
		return true, "launching"
	}
	if m.authPrompts != nil && m.authPrompts.GetForWT(targetPID) != nil {
		return true, "auth_prompt"
	}

	cid, bpid, hookRun := m.resolveBindingFast(targetCID, int(targetPID), getCachedTitle)
	if bpid == 0 {
		bpid = targetPID
	}
	if bpid != targetPID {
		if m.hasPendingLaunch(bpid) {
			return true, "launching"
		}
		if m.authPrompts != nil && m.authPrompts.GetForWT(bpid) != nil {
			return true, "auth_prompt"
		}
	}
	if cid == "" {
		cid = targetCID
	}
	liveTitle := m.liveTitle(bpid, getCachedTitle)
	_, hookReason := m.hookStateReasonForBinding(bpid, cid)

	transcriptState := stateIdle
	transcriptReason := ""
	stateSeq := 0
	var transcriptSize int64
	curTotalItems := 0
	hasTranscript := false
	if isValidConvID(cid) {
		if parsed, err := m.getParsedTranscript(cid); err == nil {
			hasTranscript = true
			curTotalItems = len(parsed.items)
			transcriptState = parsed.runState
			transcriptReason = parsed.stateReason
			stateSeq = parsed.stateSeq
			transcriptSize = parsed.size
			if findPendingQuestion(parsed.items) != nil {
				return true, "pending_question"
			}
		}
	}
	rt, rs, wt := 0, 0, 0
	if m.telemetry != nil && isValidConvID(cid) {
		rt, rs, wt = m.telemetry.getActivityCountsWithTimers(cid)
	}
	sv := m.resolveUnifiedSessionStateWithSizeNonBlocking(
		cid, bpid,
		transcriptState, transcriptReason, stateSeq, transcriptSize,
		hookRun, hookReason, liveTitle,
		rt, rs, wt,
	)
	mainSt := sv.MainState
	if mainSt == "" {
		mainSt = sv.State
	}
	if mainSt != "" && mainSt != stateIdle && mainSt != stateWaiting {
		return true, mainSt
	}
	if m.queues != nil && m.queues.HasPendingOrActiveDispatch(cid, bpid, curTotalItems, hasTranscript) {
		return true, "queue_draining"
	}
	if mb := m.peekPeerMailbox(); mb != nil && mb.HasPending(cid, bpid) {
		return true, "queue_draining"
	}
	return false, stateIdle
}

var errPendingAuthPrompt = errors.New("当前终端正在等待安全认证输入，请先完成或取消认证卡片")

// isOverlyBroadWebGatewayRoot reports whether dir is a filesystem/drive root, user-home root,
// or system-wide container directory that MUST NEVER be exposed as a RelayTransportWeb CWD allowlist
// root (P1-6: prevents a terminal opened in `~` or `C:\` from exposing the entire home/drive).
func isOverlyBroadWebGatewayRoot(dir string) bool {
	checkSingle := func(candidate string) bool {
		clean := filepath.Clean(strings.TrimSpace(candidate))
		if clean == "" || clean == "." {
			return true
		}
		// Filesystem root ("/") or Windows drive root ("C:\").
		if filepath.Dir(clean) == clean {
			return true
		}
		norm := strings.ToLower(strings.TrimRight(filepath.ToSlash(clean), "/"))
		if norm == "" {
			return true
		}
		// Strip Windows drive prefix (e.g. "c:/users" -> "/users") for cross-platform checks.
		noDrive := norm
		if len(norm) >= 2 && norm[1] == ':' {
			noDrive = norm[2:]
			if noDrive == "" {
				return true
			}
		}
		switch noDrive {
		case "/", "/users", "/home", "/root", "/tmp", "/var", "/etc",
			"/private/tmp", "/private/var", "/private/etc",
			"/windows", "/program files", "/program files (x86)", "/programdata":
			return true
		}
		// Check against user home directory roots (both raw and EvalSymlinks-resolved).
		var homeCandidates []string
		if h, err := os.UserHomeDir(); err == nil && strings.TrimSpace(h) != "" {
			homeCandidates = append(homeCandidates, h)
		}
		for _, envKey := range []string{"HOME", "USERPROFILE"} {
			if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
				homeCandidates = append(homeCandidates, v)
			}
		}
		for _, h := range expandPathWithSymlinks(homeCandidates) {
			hc := strings.ToLower(strings.TrimRight(filepath.ToSlash(filepath.Clean(h)), "/"))
			if hc != "" && norm == hc {
				return true
			}
		}
		return false
	}
	if checkSingle(dir) {
		return true
	}
	if resolved, err := evalCanonicalPath(strings.TrimSpace(dir)); err == nil && resolved != "" {
		if checkSingle(resolved) {
			return true
		}
	}
	return false
}

// isPathAllowedForWebGatewayFile checks whether resolvedFilePath (already EvalSymlinks-resolved)
// lies inside either the uploads directory or an active live session's CWD allowlist.
func (m *agyManager) isPathAllowedForWebGatewayFile(resolvedFilePath string, getCachedTitle func(uint32) string) bool {
	if strings.TrimSpace(resolvedFilePath) == "" {
		return false
	}
	cleanTarget := filepath.Clean(resolvedFilePath)
	if isUploadedImageFile(cleanTarget) {
		return true
	}
	roots := m.collectWebGatewayAllowedRoots(getCachedTitle)
	_, _, ok := matchWebGatewayAllowedPath(cleanTarget, roots)
	return ok
}

type dispatchPromptResult struct {
	Delivered  bool
	Dropped    bool
	DropReason string
	PeerDec    PeerGateDecision
}

// dispatchDirectPrompt is the shared internal prompt delivery pipeline used by
// both /api/agy/send and /api/voice/dispatch/confirm so queue synchronization,
// input tracking, team signal ingestion, dismissal clearing, and notifications
// remain strictly consistent.
func (m *agyManager) dispatchDirectPrompt(
	ctx context.Context,
	targetCID string,
	targetPID uint32,
	text string,
	mode string,
	explicitSrc string,
	normEnv *PeerEnvelope,
	getCachedTitle func(uint32) string,
) (dispatchPromptResult, error) {
	return m.dispatchDirectPromptWithFedTurn(ctx, targetCID, targetPID, text, mode, explicitSrc, normEnv, nil, getCachedTitle)
}

func (m *agyManager) dispatchDirectPromptWithFedTurn(
	ctx context.Context,
	targetCID string,
	targetPID uint32,
	text string,
	mode string,
	explicitSrc string,
	normEnv *PeerEnvelope,
	propFedTurn *FedActiveTurnState,
	getCachedTitle func(uint32) string,
) (dispatchPromptResult, error) {
	if err := m.waitPendingLaunch(ctx, targetPID); err != nil {
		return dispatchPromptResult{}, err
	}
	// Hard authPrompt gate: block direct PTY text injection while an interactive password/confirm
	// auth prompt is active (prevents accidental password-box overwrite or \r auto-confirmation).
	if targetProv, _ := splitConvID(targetCID); targetProv != providerAStudio && m.authPrompts != nil && m.authPrompts.GetForWT(targetPID) != nil {
		return dispatchPromptResult{}, errPendingAuthPrompt
	}

	var peerResv *peerReservation
	var peerDec PeerGateDecision
	peerCommitted := false
	if normEnv != nil && m.peerState != nil {
		peerResv, peerDec = m.peerState.EvaluateAndReserve(normEnv, targetCID, targetPID, explicitSrc)
		if !peerDec.Allow {
			return dispatchPromptResult{
				Delivered:  false,
				Dropped:    true,
				DropReason: peerDec.DropReason,
				PeerDec:    peerDec,
			}, nil
		}
		defer func() {
			if !peerCommitted && peerResv != nil {
				m.peerState.Rollback(peerResv)
			}
		}()
	}

	totalItems := m.cachedTranscriptItemCount(targetCID)

	err := func() error {
		var handle directSendHandle
		hasHandle := false
		if m.queues != nil {
			handle = m.queues.BeginDirectSend(targetCID, targetPID)
			hasHandle = true
		}
		deliveredOrUncertain := false
		defer func() {
			if m.queues != nil && hasHandle {
				m.queues.EndDirectSend(handle, totalItems, deliveredOrUncertain)
			}
		}()
		if targetProv, targetRawID := splitConvID(targetCID); targetProv == providerAStudio && m.astudio != nil {
			sendText := m.maybeAppendSessionAliasMappingHint(text, getCachedTitle)
			sendText, roleCompatRev := maybePrependSendCompatRole(m.roles, providerAStudio, targetCID, targetPID, sendText)
			sendText = maybeAppendAStudioPeerReplyHint(sendText, explicitSrc, normEnv)
			_, serr := m.astudio.SendMessage(ctx, targetRawID, "", sendText)
			deliveredOrUncertain = serr == nil
			if deliveredOrUncertain {
				if roleCompatRev > 0 && m.roles != nil {
					m.roles.MarkSendCompatInjected(targetCID, targetPID, roleCompatRev)
				}
				if peerResv != nil {
					m.peerState.Commit(peerResv)
					peerCommitted = true
				}
				if m.queues != nil && strings.TrimSpace(text) != "" {
					m.queues.RecordActivePrompt(targetCID, targetPID, "", text, time.Now().UnixMilli(), "direct")
				}
			}
			if serr != nil {
				serr = errors.New(sanitizeAStudioErrorText(serr.Error()))
			}
			return serr
		}
		fedTurnWritten := false
		if propFedTurn != nil {
			ft := *propFedTurn
			ft.WTPID = targetPID
			if werr := WriteActiveFedTurn(ft); werr != nil {
				return werr
			}
			fedTurnWritten = true
		}
		m.recordTabInput(targetPID)
		steer := strings.EqualFold(strings.TrimSpace(mode), "steer")
		targetProv := m.resolveProviderForTarget(targetCID, targetPID)
		sendText := m.maybeAppendSessionAliasMappingHint(text, getCachedTitle)
		sendText, roleCompatRev := maybePrependSendCompatRole(m.roles, targetProv, targetCID, targetPID, sendText)
		serr := directSendPromptFn(targetPID, sendText, steer)
		deliveredOrUncertain = serr == nil || errors.Is(serr, ErrBrokerAckTimeout)
		if serr != nil && fedTurnWritten && !errors.Is(serr, ErrBrokerAckTimeout) {
			_ = ClearActiveFedTurn(targetPID)
		}
		if deliveredOrUncertain && roleCompatRev > 0 && m.roles != nil {
			m.roles.MarkSendCompatInjected(targetCID, targetPID, roleCompatRev)
		}
		if deliveredOrUncertain && peerResv != nil {
			m.peerState.Commit(peerResv)
			peerCommitted = true
		}
		if serr == nil && isResetConversationCommand(text) {
			m.markTabCleared(targetPID)
			if m.queues != nil {
				m.queues.ClearActivePrompt(targetCID, targetPID)
			}
		} else if deliveredOrUncertain && m.queues != nil && strings.TrimSpace(text) != "" {
			m.queues.RecordActivePrompt(targetCID, targetPID, "", text, time.Now().UnixMilli(), "direct")
		}
		return serr
	}()
	if err != nil {
		return dispatchPromptResult{}, err
	}

	if text != "" && m.teams != nil && isValidConvID(targetCID) {
		m.teams.IngestPromptSignals(targetCID, explicitSrc, text, m.activeTabsSnapshotForTeam(), time.Now())
	}
	if m.dismissed != nil {
		m.dismissed.Clear(targetCID, targetPID)
	}
	m.notify()
	return dispatchPromptResult{
		Delivered: true,
		Dropped:   false,
		PeerDec:   peerDec,
	}, nil
}
