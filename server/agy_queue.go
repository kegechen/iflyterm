package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxQueueItemsPerSession = 50
	maxQueueItemTextBytes   = 64 * 1024
	maxQueueSessions        = 200
	queueDispatchCooldown   = 3 * time.Second
	queueDispatchGrace      = 15 * time.Second
	queueErrorBackoff       = 5 * time.Second
)

// ServerQueuedPrompt represents a queued follow-up prompt stored persistently on the host PC.
type ServerQueuedPrompt struct {
	ID             string              `json:"id"`
	Text           string              `json:"text"`
	CreatedAt      int64               `json:"created_at"` // Unix milliseconds
	ReadOnlyLock   bool                `json:"read_only_lock,omitempty"`
	AllowedRoots   []string            `json:"allowed_roots,omitempty"`
	PeerQueued     bool                `json:"peer_queued,omitempty"`
	PeerSourceConv string              `json:"peer_source_conv,omitempty"`
	PeerEnvelope   *PeerEnvelope       `json:"peer_envelope,omitempty"`
	PeerFedTurn    *FedActiveTurnState `json:"peer_fed_turn,omitempty"`
}

// QueueStatusItem describes either the currently executing prompt or a pending queued prompt
// with a concise summary and explicit submission timestamp (never inferred from assistant digests).
type QueueStatusItem struct {
	ID           string `json:"id,omitempty"`
	Position     int    `json:"position,omitempty"`         // 1-based position for pending items
	Summary      string `json:"summary"`                    // Concise single-line summary
	SubmittedAt  int64  `json:"submitted_at,omitempty"`     // Unix milliseconds
	SubmittedISO string `json:"submitted_at_iso,omitempty"` // RFC3339 timestamp
	DispatchedAt int64  `json:"dispatched_at,omitempty"`    // Unix milliseconds (for in_progress)
	Source       string `json:"source,omitempty"`           // "queue" | "direct" | "transcript"
	wtPID        uint32 // internal binding for ClearActiveByPID
}

// SessionQueueStatus provides authoritative queue + in-progress status alongside the existing 5-state model.
type SessionQueueStatus struct {
	RunState          string            `json:"run_state"`
	StateReason       string            `json:"state_reason,omitempty"`
	PendingCount      int               `json:"pending_count"`
	TotalPendingCount int               `json:"total_pending_count,omitempty"`
	Truncated         bool              `json:"truncated,omitempty"`
	InProgress        *QueueStatusItem  `json:"in_progress"`
	PendingItems      []QueueStatusItem `json:"pending_items"`
}

func summarizeQueuePromptText(raw string, maxRunes int) string {
	if stripped, ok := stripLeadingVoiceDirective(raw); ok {
		raw = stripped
	}
	s := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if s == "" {
		return ""
	}
	if maxRunes <= 0 {
		maxRunes = 80
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes-1]) + "…"
}

func formatQueueUnixMsISO(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).Format(time.RFC3339)
}

func parseQueueISOMillis(iso string) int64 {
	s := strings.TrimSpace(iso)
	if s == "" {
		return 0
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixMilli()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UnixMilli()
	}
	return 0
}

type queueDispatchTracker struct {
	at         time.Time
	totalItems int
	backoffEnd time.Time
}

type directSendHandle struct {
	key   string
	wtPID uint32
}

type agyQueueStore struct {
	mu          sync.Mutex
	path        string
	queues      map[string][]ServerQueuedPrompt
	active      map[string]QueueStatusItem
	rev         uint64
	dispatch    map[string]queueDispatchTracker
	inFlight    map[string]int
	inFlightPID map[uint32]int
	pokeCh      chan struct{}
}

// Test hook for prompt dispatch.
var queueSendPromptFn = sendAgyPrompt

func newAgyQueueStore(path string) *agyQueueStore {
	if strings.TrimSpace(path) == "" {
		path = filepath.Join(stateRootDir(), "agy-queues.json")
	}
	s := &agyQueueStore{
		path:        path,
		queues:      make(map[string][]ServerQueuedPrompt),
		active:      make(map[string]QueueStatusItem),
		dispatch:    make(map[string]queueDispatchTracker),
		inFlight:    make(map[string]int),
		inFlightPID: make(map[uint32]int),
		pokeCh:      make(chan struct{}, 1),
	}
	s.loadLocked()
	return s
}

func queueSessionKey(convID string, wtPID uint32) string {
	cid := strings.TrimSpace(convID)
	if isValidConvID(cid) {
		return "conv:" + cid
	}
	if wtPID > 0 {
		return "pid:" + strconv.FormatUint(uint64(wtPID), 10)
	}
	return ""
}

func parseQueueSessionKey(key string) (convID string, wtPID uint32) {
	if strings.HasPrefix(key, "conv:") {
		return strings.TrimPrefix(key, "conv:"), 0
	}
	if strings.HasPrefix(key, "pid:") {
		if n, err := strconv.ParseUint(strings.TrimPrefix(key, "pid:"), 10, 32); err == nil {
			return "", uint32(n)
		}
	}
	return "", 0
}

func (s *agyQueueStore) loadLocked() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var disk struct {
		Queues map[string][]ServerQueuedPrompt `json:"queues"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil || disk.Queues == nil {
		return
	}
	strippedLegacyPeer := false
	for k, items := range disk.Queues {
		if len(items) == 0 {
			continue
		}
		valid := make([]ServerQueuedPrompt, 0, len(items))
		for _, it := range items {
			// Upgrade hygiene: purge any legacy PeerQueued agent messages previously mixed
			// into agy-queues.json so the human pending queue starts strictly pure.
			if it.PeerQueued {
				strippedLegacyPeer = true
				continue
			}
			txt := strings.TrimSpace(it.Text)
			if txt == "" {
				continue
			}
			if it.ID == "" {
				it.ID = randomHexToken(8)
			}
			if it.CreatedAt <= 0 {
				it.CreatedAt = time.Now().UnixMilli()
			}
			valid = append(valid, it)
			if len(valid) >= maxQueueItemsPerSession {
				break
			}
		}
		if len(valid) > 0 {
			s.queues[k] = valid
		}
	}
	if strippedLegacyPeer {
		s.persistLocked()
	}
}

func (s *agyQueueStore) persistLocked() {
	// Prune empty entries and cap total tracked sessions.
	for k, v := range s.queues {
		if len(v) == 0 {
			delete(s.queues, k)
		}
	}
	if len(s.queues) > maxQueueSessions {
		// Evict oldest session by earliest head item timestamp.
		for len(s.queues) > maxQueueSessions {
			var oldestKey string
			var oldestTS int64
			for k, v := range s.queues {
				ts := v[0].CreatedAt
				if oldestKey == "" || ts < oldestTS {
					oldestKey = k
					oldestTS = ts
				}
			}
			if oldestKey == "" {
				break
			}
			delete(s.queues, oldestKey)
		}
	}
	disk := struct {
		Queues map[string][]ServerQueuedPrompt `json:"queues"`
	}{Queues: s.queues}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(s.path, append(raw, '\n'))
}

func (s *agyQueueStore) poke() {
	select {
	case s.pokeCh <- struct{}{}:
	default:
	}
}

func (s *agyQueueStore) Revision() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rev
}

// migratePidToConvLocked seamlessly merges any pid:<wtPID> queued items into conv:<convID>
// once a newly spawned blank tab receives its real conversation ID.
func (s *agyQueueStore) migratePidToConvLocked(convID string, wtPID uint32) {
	if !isValidConvID(convID) || wtPID == 0 {
		return
	}
	pidKey := "pid:" + strconv.FormatUint(uint64(wtPID), 10)
	convKey := "conv:" + convID
	pidItems := s.queues[pidKey]
	if tr, ok := s.dispatch[pidKey]; ok {
		existingTr := s.dispatch[convKey]
		if tr.at.After(existingTr.at) {
			existingTr.at = tr.at
			existingTr.totalItems = tr.totalItems
		}
		if tr.backoffEnd.After(existingTr.backoffEnd) {
			existingTr.backoffEnd = tr.backoffEnd
		}
		s.dispatch[convKey] = existingTr
		delete(s.dispatch, pidKey)
	}
	if act, ok := s.active[pidKey]; ok {
		if existingAct, exists := s.active[convKey]; !exists || act.DispatchedAt >= existingAct.DispatchedAt {
			s.active[convKey] = act
		}
		delete(s.active, pidKey)
	}
	if len(pidItems) == 0 {
		return
	}
	existing := s.queues[convKey]
	seen := make(map[string]bool, len(existing))
	for _, it := range existing {
		seen[it.ID] = true
	}
	merged := make([]ServerQueuedPrompt, 0, len(existing)+len(pidItems))
	for _, it := range pidItems {
		if !seen[it.ID] && len(merged) < maxQueueItemsPerSession {
			seen[it.ID] = true
			merged = append(merged, it)
		}
	}
	for _, it := range existing {
		if len(merged) < maxQueueItemsPerSession {
			merged = append(merged, it)
		}
	}
	s.queues[convKey] = merged
	delete(s.queues, pidKey)
	s.rev++
	s.persistLocked()
}

// HasPendingOrRecentDispatch reports whether the target session currently has pending queued items,
// an active in-flight dispatch, or is still inside the post-dispatch cooldown window.
// Used by same-host peer busy detection so newly arriving non-steer peer messages preserve FIFO
// ordering behind queued items and never collide with a just-dispatched PTY write.
func (s *agyQueueStore) HasPendingOrRecentDispatch(convID string, wtPID uint32) bool {
	return s.hasPendingOrActiveDispatchInternal(convID, wtPID, 0, false, false)
}

// HasPendingOrActiveDispatch extends HasPendingOrRecentDispatch with the same 15s
// queueDispatchGrace unrecorded-transcript guard used by DrainOnce: if a prompt was recently
// dispatched to the PTY and the transcript has not yet recorded a new item (or has no transcript
// yet / unknown baseline), newly arriving non-steer peer messages wait in peerMailbox instead of
// colliding with the CLI's internal input queue.
func (s *agyQueueStore) HasPendingOrActiveDispatch(convID string, wtPID uint32, curTotalItems int, hasTranscript bool) bool {
	return s.hasPendingOrActiveDispatchInternal(convID, wtPID, curTotalItems, hasTranscript, true)
}

func (s *agyQueueStore) hasPendingOrActiveDispatchInternal(convID string, wtPID uint32, curTotalItems int, hasTranscript bool, checkGrace bool) bool {
	if s == nil {
		return false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if wtPID != 0 && s.inFlightPID[wtPID] > 0 {
		return true
	}
	checkKey := func(k string) bool {
		if k == "" {
			return false
		}
		if len(s.queues[k]) > 0 {
			return true
		}
		if s.inFlight[k] > 0 {
			return true
		}
		if tr, ok := s.dispatch[k]; ok && !tr.at.IsZero() {
			elapsed := now.Sub(tr.at)
			if elapsed < queueDispatchCooldown {
				return true
			}
			if checkGrace && elapsed < queueDispatchGrace && (!hasTranscript || tr.totalItems < 0 || curTotalItems <= tr.totalItems) {
				return true
			}
		}
		return false
	}
	if isValidConvID(convID) && checkKey("conv:"+strings.TrimSpace(convID)) {
		return true
	}
	if wtPID != 0 && checkKey("pid:"+strconv.FormatUint(uint64(wtPID), 10)) {
		return true
	}
	return false
}

// CountReadOnly returns the number of pending queued prompts purely from RAM (zero mutation / zero disk I/O).
func (s *agyQueueStore) CountReadOnly(convID string, wtPID uint32) int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if isValidConvID(convID) && wtPID > 0 {
		convItems := s.queues["conv:"+strings.TrimSpace(convID)]
		pidItems := s.queues["pid:"+strconv.FormatUint(uint64(wtPID), 10)]
		if len(pidItems) == 0 {
			return len(convItems)
		}
		if len(convItems) == 0 {
			return len(pidItems)
		}
		seen := make(map[string]struct{}, len(convItems)+len(pidItems))
		for _, it := range convItems {
			seen[it.ID] = struct{}{}
		}
		for _, it := range pidItems {
			seen[it.ID] = struct{}{}
		}
		return len(seen)
	}
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return 0
	}
	return len(s.queues[key])
}

// ListReadOnly returns pending queued prompts purely from RAM without triggering migration or disk persistence.
func (s *agyQueueStore) ListReadOnly(convID string, wtPID uint32) []ServerQueuedPrompt {
	if s == nil {
		return []ServerQueuedPrompt{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if isValidConvID(convID) && wtPID > 0 {
		convItems := s.queues["conv:"+strings.TrimSpace(convID)]
		pidItems := s.queues["pid:"+strconv.FormatUint(uint64(wtPID), 10)]
		if len(pidItems) == 0 {
			out := make([]ServerQueuedPrompt, len(convItems))
			copy(out, convItems)
			return out
		}
		if len(convItems) == 0 {
			out := make([]ServerQueuedPrompt, len(pidItems))
			copy(out, pidItems)
			return out
		}
		seen := make(map[string]struct{}, len(convItems))
		for _, it := range convItems {
			seen[it.ID] = struct{}{}
		}
		out := make([]ServerQueuedPrompt, 0, len(convItems)+len(pidItems))
		for _, it := range pidItems {
			if _, ok := seen[it.ID]; !ok {
				seen[it.ID] = struct{}{}
				out = append(out, it)
			}
		}
		out = append(out, convItems...)
		return out
	}
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return []ServerQueuedPrompt{}
	}
	items := s.queues[key]
	if len(items) == 0 {
		return []ServerQueuedPrompt{}
	}
	out := make([]ServerQueuedPrompt, len(items))
	copy(out, items)
	return out
}

func (s *agyQueueStore) List(convID string, wtPID uint32) []ServerQueuedPrompt {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return []ServerQueuedPrompt{}
	}
	items := s.queues[key]
	if len(items) == 0 {
		return []ServerQueuedPrompt{}
	}
	out := make([]ServerQueuedPrompt, len(items))
	copy(out, items)
	return out
}

func (s *agyQueueStore) Enqueue(convID string, wtPID uint32, text, clientID string) (ServerQueuedPrompt, []ServerQueuedPrompt, error) {
	return s.EnqueueWithOptions(convID, wtPID, text, clientID, false, nil)
}

func (s *agyQueueStore) EnqueueWithOptions(convID string, wtPID uint32, text, clientID string, readOnlyLock bool, allowedRoots []string) (ServerQueuedPrompt, []ServerQueuedPrompt, error) {
	cleaned := strings.TrimRight(sanitizeBracketedPaste(text), "\n")
	if strings.TrimSpace(cleaned) == "" {
		return ServerQueuedPrompt{}, nil, errors.New("消息内容为空")
	}
	if len(cleaned) > maxQueueItemTextBytes {
		return ServerQueuedPrompt{}, nil, errors.New("消息内容超过最大长度限制")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return ServerQueuedPrompt{}, nil, errors.New("缺少有效的 conversation_id 或 pid")
	}

	id := strings.TrimSpace(clientID)
	if id == "" || len(id) > 80 {
		id = randomHexToken(8)
	}

	cur := s.queues[key]
	// Idempotent deduplication by client_id so offline retries never duplicate queued messages.
	for _, it := range cur {
		if it.ID == id {
			out := make([]ServerQueuedPrompt, len(cur))
			copy(out, cur)
			return it, out, nil
		}
	}
	if len(cur) >= maxQueueItemsPerSession {
		return ServerQueuedPrompt{}, nil, fmt.Errorf("待发送队列已满（最多 %d 条）", maxQueueItemsPerSession)
	}

	var rootsCopy []string
	if readOnlyLock {
		rootsCopy = cleanVoiceAllowedRoots(allowedRoots)
	}
	item := ServerQueuedPrompt{
		ID:           id,
		Text:         cleaned,
		CreatedAt:    time.Now().UnixMilli(),
		ReadOnlyLock: readOnlyLock,
		AllowedRoots: rootsCopy,
	}
	cur = append(cur, item)
	s.queues[key] = cur
	s.rev++
	s.persistLocked()
	s.poke()

	out := make([]ServerQueuedPrompt, len(cur))
	copy(out, cur)
	return item, out, nil
}

// EnqueuePeerMessage queues a same-host peer collaboration prompt when the target main session
// is currently busy (MainRunState != idle, auth prompt, pending question, or launching).
// Returns (item, position1Based, duplicateReqInQueue, err).
func (s *agyQueueStore) EnqueuePeerMessage(
	convID string,
	wtPID uint32,
	text string,
	sourceConv string,
	env *PeerEnvelope,
	fedTurn *FedActiveTurnState,
) (ServerQueuedPrompt, int, bool, error) {
	cleaned := strings.TrimRight(sanitizeBracketedPaste(text), "\n")
	if strings.TrimSpace(cleaned) == "" {
		return ServerQueuedPrompt{}, 0, false, errors.New("消息内容为空")
	}
	if len(cleaned) > maxQueueItemTextBytes {
		return ServerQueuedPrompt{}, 0, false, errors.New("消息内容超过最大长度限制")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return ServerQueuedPrompt{}, 0, false, errors.New("缺少有效的 conversation_id 或 pid")
	}

	id := ""
	if env != nil && strings.TrimSpace(env.MsgID) != "" {
		id = "peer:" + strings.TrimSpace(env.MsgID)
	}
	if id == "" || len(id) > 80 {
		id = "peer:" + randomHexToken(8)
	}

	cur := s.queues[key]
	for idx, it := range cur {
		if it.ID == id {
			return it, idx + 1, false, nil
		}
		if env != nil && env.ReqID != "" && env.Kind == "req" &&
			it.PeerEnvelope != nil && it.PeerEnvelope.ReqID == env.ReqID && it.PeerEnvelope.Kind == "req" {
			return ServerQueuedPrompt{}, 0, true, nil
		}
	}
	if len(cur) >= maxQueueItemsPerSession {
		return ServerQueuedPrompt{}, 0, false, fmt.Errorf("待发送队列已满（最多 %d 条）", maxQueueItemsPerSession)
	}

	var envCopy *PeerEnvelope
	if env != nil {
		cp := *env
		envCopy = &cp
	}
	var fedCopy *FedActiveTurnState
	if fedTurn != nil {
		cp := *fedTurn
		cp.AllowedRoots = append([]string(nil), fedTurn.AllowedRoots...)
		cp.VisitedChain = append([]string(nil), fedTurn.VisitedChain...)
		fedCopy = &cp
	}
	item := ServerQueuedPrompt{
		ID:             id,
		Text:           cleaned,
		CreatedAt:      time.Now().UnixMilli(),
		PeerQueued:     true,
		PeerSourceConv: strings.TrimSpace(sourceConv),
		PeerEnvelope:   envCopy,
		PeerFedTurn:    fedCopy,
	}
	cur = append(cur, item)
	s.queues[key] = cur
	s.rev++
	s.persistLocked()
	s.poke()

	return item, len(cur), false, nil
}

func (s *agyQueueStore) Update(convID string, wtPID uint32, id, text string) ([]ServerQueuedPrompt, error) {
	cleaned := strings.TrimRight(sanitizeBracketedPaste(text), "\n")
	if strings.TrimSpace(cleaned) == "" {
		return nil, errors.New("消息内容为空")
	}
	if len(cleaned) > maxQueueItemTextBytes {
		return nil, errors.New("消息内容超过最大长度限制")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, errors.New("缺少队列项 id")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return nil, errors.New("缺少有效的 conversation_id 或 pid")
	}
	cur := s.queues[key]
	found := false
	for i := range cur {
		if cur[i].ID == id {
			cur[i].Text = cleaned
			found = true
			break
		}
	}
	if !found {
		return nil, errors.New("队列中未找到该条目（可能已发送）")
	}
	s.queues[key] = cur
	s.rev++
	s.persistLocked()
	out := make([]ServerQueuedPrompt, len(cur))
	copy(out, cur)
	return out, nil
}

func (s *agyQueueStore) Remove(convID string, wtPID uint32, id string) (ServerQueuedPrompt, bool, []ServerQueuedPrompt) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return ServerQueuedPrompt{}, false, []ServerQueuedPrompt{}
	}
	cur := s.queues[key]
	var removed ServerQueuedPrompt
	found := false
	next := make([]ServerQueuedPrompt, 0, len(cur))
	for _, it := range cur {
		if !found && it.ID == id {
			removed = it
			found = true
			continue
		}
		next = append(next, it)
	}
	if found {
		if len(next) == 0 {
			delete(s.queues, key)
		} else {
			s.queues[key] = next
		}
		s.rev++
		s.persistLocked()
	}
	out := make([]ServerQueuedPrompt, len(next))
	copy(out, next)
	return removed, found, out
}

func (s *agyQueueStore) ReinsertFront(convID string, wtPID uint32, item ServerQueuedPrompt) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return
	}
	cur := s.queues[key]
	for _, it := range cur {
		if it.ID == item.ID {
			return
		}
	}
	next := make([]ServerQueuedPrompt, 0, len(cur)+1)
	next = append(next, item)
	next = append(next, cur...)
	if len(next) > maxQueueItemsPerSession {
		next = next[:maxQueueItemsPerSession]
	}
	s.queues[key] = next
	s.rev++
	s.persistLocked()
}

func (s *agyQueueStore) RecordDispatched(convID string, wtPID uint32, totalItems int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return
	}
	s.dispatch[key] = queueDispatchTracker{
		at:         time.Now(),
		totalItems: totalItems,
	}
}

// BeginDirectSend marks both session key and wtPID as having an active direct send/steer in flight
// so DrainOnce never races with manual or WS sends even across pid: -> conv: migration.
func (s *agyQueueStore) BeginDirectSend(convID string, wtPID uint32) directSendHandle {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key != "" {
		if s.inFlight == nil {
			s.inFlight = make(map[string]int)
		}
		s.inFlight[key]++
	}
	if wtPID != 0 {
		if s.inFlightPID == nil {
			s.inFlightPID = make(map[uint32]int)
		}
		s.inFlightPID[wtPID]++
	}
	return directSendHandle{key: key, wtPID: wtPID}
}

// EndDirectSend clears the in-flight markers and, when delivered or uncertain, updates the
// dispatch cooldown tracker so DrainOnce respects the grace window before popping the next item.
func (s *agyQueueStore) EndDirectSend(h directSendHandle, totalItems int, deliveredOrUncertain bool) {
	if h.key == "" && h.wtPID == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if h.key != "" && s.inFlight != nil {
		if s.inFlight[h.key] <= 1 {
			delete(s.inFlight, h.key)
		} else {
			s.inFlight[h.key]--
		}
	}
	if h.wtPID != 0 && s.inFlightPID != nil {
		if s.inFlightPID[h.wtPID] <= 1 {
			delete(s.inFlightPID, h.wtPID)
		} else {
			s.inFlightPID[h.wtPID]--
		}
	}
	if deliveredOrUncertain && h.key != "" {
		s.dispatch[h.key] = queueDispatchTracker{
			at:         time.Now(),
			totalItems: totalItems,
		}
	}
}

func (s *agyQueueStore) Clear(convID string, wtPID uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return
	}
	if len(s.queues[key]) > 0 {
		delete(s.queues, key)
		s.rev++
		s.persistLocked()
	}
}

// RecordActivePrompt records the prompt just dispatched into a live session (via queue drain,
// steer, or direct send) so queue status queries report the exact in-progress item and submit
// timestamp without inferring from assistant task digests.
func (s *agyQueueStore) RecordActivePrompt(convID string, wtPID uint32, id, text string, submittedAtMs int64, source string) {
	summary := summarizeQueuePromptText(text, 80)
	if summary == "" {
		return
	}
	nowMs := time.Now().UnixMilli()
	if submittedAtMs <= 0 {
		submittedAtMs = nowMs
	}
	if strings.TrimSpace(source) == "" {
		source = "direct"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return
	}
	if s.active == nil {
		s.active = make(map[string]QueueStatusItem)
	}
	s.active[key] = QueueStatusItem{
		ID:           strings.TrimSpace(id),
		Summary:      summary,
		SubmittedAt:  submittedAtMs,
		SubmittedISO: formatQueueUnixMsISO(submittedAtMs),
		DispatchedAt: nowMs,
		Source:       source,
		wtPID:        wtPID,
	}
	s.rev++
}

func (s *agyQueueStore) ClearActivePrompt(convID string, wtPID uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	changed := false
	if key != "" {
		if _, ok := s.active[key]; ok {
			delete(s.active, key)
			changed = true
		}
	}
	if wtPID != 0 {
		for k, act := range s.active {
			if act.wtPID == wtPID {
				delete(s.active, k)
				changed = true
			}
		}
	}
	if changed {
		s.rev++
	}
}

func (s *agyQueueStore) ClearActiveByPID(wtPID uint32) {
	if wtPID == 0 {
		return
	}
	s.ClearActivePrompt("", wtPID)
}

func findLastTranscriptUserPrompt(items []AgyChatItem) *QueueStatusItem {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Role != "user" {
			continue
		}
		summary := summarizeQueuePromptText(it.Content, 80)
		if summary == "" {
			continue
		}
		tsMs := parseQueueISOMillis(it.CreatedAt)
		iso := strings.TrimSpace(it.CreatedAt)
		if iso == "" && tsMs > 0 {
			iso = formatQueueUnixMsISO(tsMs)
		}
		return &QueueStatusItem{
			ID:           fmt.Sprintf("turn:%d", it.Seq),
			Summary:      summary,
			SubmittedAt:  tsMs,
			SubmittedISO: iso,
			Source:       "transcript",
		}
	}
	return nil
}

// BuildStatus returns an authoritative snapshot of pending queued items and the currently
// executing prompt aligned with the existing 5-state model. It NEVER infers queue status
// from assistant summaries and strictly returns InProgress == nil when idle or error.
func (s *agyQueueStore) BuildStatus(
	convID string,
	wtPID uint32,
	runState string,
	stateReason string,
	transcriptItems []AgyChatItem,
) SessionQueueStatus {
	normState := normalizeVoiceFiveState(runState)
	s.mu.Lock()
	s.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	var rawPending []ServerQueuedPrompt
	var trackedActive QueueStatusItem
	hasTrackedActive := false
	if key != "" {
		if items := s.queues[key]; len(items) > 0 {
			rawPending = make([]ServerQueuedPrompt, len(items))
			copy(rawPending, items)
		}
		if act, ok := s.active[key]; ok && act.Summary != "" {
			trackedActive = act
			hasTrackedActive = true
		}
		if normState == stateIdle && hasTrackedActive {
			if time.Now().UnixMilli()-trackedActive.DispatchedAt >= queueDispatchCooldown.Milliseconds() {
				delete(s.active, key)
				s.rev++
			}
		}
	}
	s.mu.Unlock()

	pending := make([]QueueStatusItem, 0, len(rawPending))
	for idx, it := range rawPending {
		pending = append(pending, QueueStatusItem{
			ID:           it.ID,
			Position:     idx + 1,
			Summary:      summarizeQueuePromptText(it.Text, 80),
			SubmittedAt:  it.CreatedAt,
			SubmittedISO: formatQueueUnixMsISO(it.CreatedAt),
			Source:       "queue",
		})
	}

	var inProg *QueueStatusItem
	if normState == stateRunning || normState == stateNeedsReview || normState == stateWaiting {
		fromTranscript := findLastTranscriptUserPrompt(transcriptItems)
		switch {
		case hasTrackedActive && fromTranscript != nil:
			// Prefer newer local terminal user turn if transcript timestamp is >=2s after our tracked dispatch.
			if fromTranscript.SubmittedAt > 0 && trackedActive.DispatchedAt > 0 &&
				fromTranscript.SubmittedAt-trackedActive.DispatchedAt >= 2000 {
				inProg = fromTranscript
			} else {
				cp := trackedActive
				inProg = &cp
			}
		case hasTrackedActive:
			cp := trackedActive
			inProg = &cp
		case fromTranscript != nil:
			inProg = fromTranscript
		}
	}

	return SessionQueueStatus{
		RunState:          normState,
		StateReason:       strings.TrimSpace(stateReason),
		PendingCount:      len(pending),
		TotalPendingCount: len(pending),
		Truncated:         false,
		InProgress:        inProg,
		PendingItems:      pending,
	}
}

// BuildStatusReadOnly builds the same authoritative queue status as BuildStatus purely in RAM
// without migrating pid->conv, deleting active entries, or persisting to disk.
func (s *agyQueueStore) BuildStatusReadOnly(
	convID string,
	wtPID uint32,
	runState string,
	stateReason string,
	transcriptItems []AgyChatItem,
) SessionQueueStatus {
	normState := normalizeVoiceFiveState(runState)
	rawPending := s.ListReadOnly(convID, wtPID)
	var trackedActive QueueStatusItem
	hasTrackedActive := false
	if s != nil {
		s.mu.Lock()
		if isValidConvID(convID) {
			if act, ok := s.active["conv:"+strings.TrimSpace(convID)]; ok && act.Summary != "" {
				trackedActive = act
				hasTrackedActive = true
			}
		}
		if wtPID > 0 {
			if act, ok := s.active["pid:"+strconv.FormatUint(uint64(wtPID), 10)]; ok && act.Summary != "" {
				if !hasTrackedActive || act.DispatchedAt >= trackedActive.DispatchedAt {
					trackedActive = act
					hasTrackedActive = true
				}
			}
		}
		s.mu.Unlock()
	}

	pending := make([]QueueStatusItem, 0, len(rawPending))
	for idx, it := range rawPending {
		pending = append(pending, QueueStatusItem{
			ID:           it.ID,
			Position:     idx + 1,
			Summary:      summarizeQueuePromptText(it.Text, 80),
			SubmittedAt:  it.CreatedAt,
			SubmittedISO: formatQueueUnixMsISO(it.CreatedAt),
			Source:       "queue",
		})
	}

	var inProg *QueueStatusItem
	if normState == stateRunning || normState == stateNeedsReview || normState == stateWaiting {
		fromTranscript := findLastTranscriptUserPrompt(transcriptItems)
		switch {
		case hasTrackedActive && fromTranscript != nil:
			if fromTranscript.SubmittedAt > 0 && trackedActive.DispatchedAt > 0 &&
				fromTranscript.SubmittedAt-trackedActive.DispatchedAt >= 2000 {
				inProg = fromTranscript
			} else {
				cp := trackedActive
				inProg = &cp
			}
		case hasTrackedActive:
			cp := trackedActive
			inProg = &cp
		case fromTranscript != nil:
			inProg = fromTranscript
		}
	}

	return SessionQueueStatus{
		RunState:          normState,
		StateReason:       strings.TrimSpace(stateReason),
		PendingCount:      len(pending),
		TotalPendingCount: len(pending),
		Truncated:         false,
		InProgress:        inProg,
		PendingItems:      pending,
	}
}

func (s *agyQueueStore) snapshotKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.queues))
	for k, v := range s.queues {
		if len(v) > 0 {
			keys = append(keys, k)
		}
	}
	return keys
}

func (m *agyManager) hasPendingLaunch(wtPID uint32) bool {
	if m == nil || wtPID == 0 {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.pendingLaunch[wtPID] != nil
}

// DrainOnce scans all non-empty human queues AND the dedicated inter-agent peerMailbox,
// dispatching the next prompt for any idle bound session under shared session-level gates
// (inFlight, cooldown, pending launch, authPrompts, pendingQuestion, VoiceReadOnlyLock).
// Human queues strictly take priority over peerMailbox; peerMailbox items drain only when
// the session's human queue is empty, NEVER strip VoiceReadOnlyTurn, and NEVER pollute human
// in_progress queue status.
func (s *agyQueueStore) DrainOnce(mgr *agyManager, getCachedTitle func(uint32) string) int {
	humanKeys := s.snapshotKeys()
	var mb *peerMailbox
	if mgr != nil {
		mb = mgr.peekPeerMailbox()
	}
	var peerKeys []string
	if mb != nil {
		peerKeys = mb.SnapshotKeys()
	}
	if len(humanKeys) == 0 && len(peerKeys) == 0 {
		return 0
	}
	seenKey := make(map[string]struct{}, len(humanKeys)+len(peerKeys))
	keys := make([]string, 0, len(humanKeys)+len(peerKeys))
	for _, k := range humanKeys {
		if _, ok := seenKey[k]; !ok {
			seenKey[k] = struct{}{}
			keys = append(keys, k)
		}
	}
	for _, k := range peerKeys {
		if _, ok := seenKey[k]; !ok {
			seenKey[k] = struct{}{}
			keys = append(keys, k)
		}
	}

	now := time.Now()
	dispatched := 0

	for _, key := range keys {
		rawConv, rawPID := parseQueueSessionKey(key)
		cid, bpid, hookRun := mgr.resolveBindingFast(rawConv, int(rawPID), getCachedTitle)
		if bpid == 0 {
			continue
		}
		if mgr.hasPendingLaunch(bpid) {
			// Wait until async CLI startup (e.g. `claude --resume`) finishes before injecting queued prompts.
			continue
		}
		if mgr.authPrompts != nil && mgr.authPrompts.GetForWT(bpid) != nil {
			// Never inject queued chat prompts into a terminal waiting on a password/OTP/host-key/OAuth prompt.
			continue
		}
		if rawPID > 0 && isValidConvID(cid) {
			s.mu.Lock()
			s.migratePidToConvLocked(cid, rawPID)
			s.mu.Unlock()
			if mb != nil {
				mb.MigratePidToConv(cid, rawPID)
			}
			key = "conv:" + cid
		}

		// Check cooldown / backoff before inspecting transcript.
		s.mu.Lock()
		tr := s.dispatch[key]
		busy := s.inFlight[key] > 0 || (bpid != 0 && s.inFlightPID[bpid] > 0)
		s.mu.Unlock()
		if busy {
			continue
		}
		if !tr.backoffEnd.IsZero() && now.Before(tr.backoffEnd) {
			continue
		}
		if !tr.at.IsZero() && now.Sub(tr.at) < queueDispatchCooldown {
			continue
		}

		liveTitle := mgr.liveTitle(bpid, getCachedTitle)
		_, hookReason := mgr.hookStateReasonForBinding(bpid, cid)
		curTotalItems := 0
		hasTranscript := false
		transcriptState := stateIdle
		transcriptReason := ""
		stateSeq := 0
		var transcriptSize int64
		if isValidConvID(cid) {
			parsed, err := mgr.getParsedTranscript(cid)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					continue
				}
			} else {
				hasTranscript = true
				curTotalItems = len(parsed.items)
				transcriptState = parsed.runState
				transcriptReason = parsed.stateReason
				stateSeq = parsed.stateSeq
				transcriptSize = parsed.size
				if findPendingQuestion(parsed.items) != nil {
					// Never inject a queued prompt while an interactive ask_question picker is open.
					continue
				}
				// Grace guard: if we just dispatched a prompt and the transcript hasn't recorded
				// it yet (or RAM baseline was unknown, totalItems < 0), wait up to queueDispatchGrace.
				if !tr.at.IsZero() && now.Sub(tr.at) < queueDispatchGrace && (tr.totalItems < 0 || curTotalItems <= tr.totalItems) {
					continue
				}
			}
		}
		rt, rs, wt := 0, 0, 0
		if mgr.telemetry != nil && isValidConvID(cid) {
			rt, rs, wt = mgr.telemetry.getActivityCountsWithTimers(cid)
		}
		sv := mgr.resolveUnifiedSessionStateWithSize(cid, bpid, transcriptState, transcriptReason, stateSeq, transcriptSize, hookRun, hookReason, liveTitle, rt, rs, wt)
		s.mu.Lock()
		hasHumanPending := len(s.queues[key]) > 0
		headNeedsReadOnlyLock := hasHumanPending && s.queues[key][0].ReadOnlyLock
		s.mu.Unlock()

		// Non-ReadOnlyLock prompts (both human queue items and peerMailbox items) drain as soon
		// as the main session itself is genuinely idle (MainState == stateIdle), unless an active
		// voice read-only lock is still protecting running background subagents/tasks.
		// ReadOnlyLock items still strictly require complete idleness (checked below).
		mainSt := sv.MainState
		if mainSt == "" {
			mainSt = sv.State
		}
		if mainSt != stateIdle {
			continue
		}
		if (rs > 0 || rt > 0) && bpid != 0 {
			if roTurn, _ := ReadVoiceReadOnlyTurn(bpid); roTurn != nil {
				continue
			}
		}
		// Blank tab / not-yet-written transcript: also respect queueDispatchGrace to avoid double-sending.
		if !hasTranscript && !tr.at.IsZero() && now.Sub(tr.at) < queueDispatchGrace {
			continue
		}

		// Re-verify launch and auth prompt gates right before popping so a prompt opened
		// while parsing the transcript cannot be clobbered by a queued message.
		if mgr.hasPendingLaunch(bpid) || (mgr.authPrompts != nil && mgr.authPrompts.GetForWT(bpid) != nil) {
			continue
		}

		// Phase 3 hard read-only lock gate (performed OUTSIDE s.mu to prevent lock-order inversion
		// with fedTurnStateMu / OS store lock): ReadOnlyLock items require COMPLETE idleness
		// (main_run_state=="idle" && running_subagents==0 && running_bg_tasks==0 && no active fed-turn).
		if headNeedsReadOnlyLock {
			if sv.MainState != stateIdle || rs != 0 || rt != 0 || isActiveFedTurnPresent(bpid) {
				continue
			}
		}

		// Atomically re-check dispatch gates and reserve inFlight under s.mu.
		// Strictly prioritize human s.queues[key]; only pop from peerMailbox when human queue is empty.
		s.mu.Lock()
		nowPop := time.Now()
		curTr := s.dispatch[key]
		if s.inFlight[key] > 0 || (bpid != 0 && s.inFlightPID[bpid] > 0) ||
			(!curTr.backoffEnd.IsZero() && nowPop.Before(curTr.backoffEnd)) ||
			(!curTr.at.IsZero() && nowPop.Sub(curTr.at) < queueDispatchCooldown) ||
			(!curTr.at.IsZero() && nowPop.Sub(curTr.at) < queueDispatchGrace && (!hasTranscript || curTr.totalItems < 0 || curTotalItems <= curTr.totalItems)) {
			s.mu.Unlock()
			continue
		}
		var head ServerQueuedPrompt
		var poppedPeerItem PeerMailboxItem
		fromPeerMailbox := false
		cur := s.queues[key]
		if len(cur) > 0 {
			// If a ReadOnlyLock item arrived at the head between pre-check and acquiring s.mu,
			// defer to the next drain cycle so isActiveFedTurnPresent runs cleanly outside s.mu.
			if cur[0].ReadOnlyLock && !headNeedsReadOnlyLock {
				s.mu.Unlock()
				continue
			}
			head = cur[0]
			rest := cur[1:]
			if len(rest) == 0 {
				delete(s.queues, key)
			} else {
				s.queues[key] = rest
			}
			s.rev++
			s.persistLocked()
		} else {
			if mb == nil {
				s.mu.Unlock()
				continue
			}
			// Mark inFlight before releasing s.mu so no concurrent drain/send races with mailbox pop.
			if s.inFlight == nil {
				s.inFlight = make(map[string]int)
			}
			if s.inFlightPID == nil {
				s.inFlightPID = make(map[uint32]int)
			}
			s.inFlight[key]++
			if bpid != 0 {
				s.inFlightPID[bpid]++
			}
			s.mu.Unlock()

			pItem, ok := mb.PopForDrain(cid, bpid)
			if !ok {
				s.mu.Lock()
				if s.inFlight[key] <= 1 {
					delete(s.inFlight, key)
				} else {
					s.inFlight[key]--
				}
				if bpid != 0 {
					if s.inFlightPID[bpid] <= 1 {
						delete(s.inFlightPID, bpid)
					} else {
						s.inFlightPID[bpid]--
					}
				}
				s.mu.Unlock()
				continue
			}
			fromPeerMailbox = true
			poppedPeerItem = pItem
			head = ServerQueuedPrompt{
				ID:             pItem.ID,
				Text:           pItem.Text,
				CreatedAt:      pItem.CreatedAt,
				PeerQueued:     true,
				PeerSourceConv: pItem.SourceConv,
				PeerEnvelope:   pItem.Envelope,
				PeerFedTurn:    pItem.FedTurn,
			}
		}
		if !fromPeerMailbox {
			if s.inFlight == nil {
				s.inFlight = make(map[string]int)
			}
			if s.inFlightPID == nil {
				s.inFlightPID = make(map[uint32]int)
			}
			s.inFlight[key]++
			if bpid != 0 {
				s.inFlightPID[bpid]++
			}
			s.mu.Unlock()
		}

		releaseInFlightLocked := func() {
			if s.inFlight[key] <= 1 {
				delete(s.inFlight, key)
			} else {
				s.inFlight[key]--
			}
			if bpid != 0 {
				if s.inFlightPID[bpid] <= 1 {
					delete(s.inFlightPID, bpid)
				} else {
					s.inFlightPID[bpid]--
				}
			}
		}

		var sendErr error
		lockWritten := false
		fedTurnWritten := false
		peerDroppedOnDrain := false
		peerDropReason := ""
		peerRequeueOnDrain := false
		var peerResv *peerReservation
		peerCommitted := false
		func() {
			defer func() {
				if !peerCommitted && peerResv != nil && mgr.peerState != nil {
					mgr.peerState.Rollback(peerResv)
				}
			}()

			// Re-evaluate peer envelope right before PTY write: if a subagent already completed
			// (DONE/CLOSED) this req_id or TTL expired while queued, drop silently without waking main.
			// Transient in_flight_duplicate (another frame for the same req_id is mid-write) MUST NOT
			// drop the item — restore to front with a short backoff instead.
			if head.PeerEnvelope != nil && mgr.peerState != nil {
				var dec PeerGateDecision
				peerResv, dec = mgr.peerState.EvaluateAndReserve(head.PeerEnvelope, cid, bpid, head.PeerSourceConv)
				if !dec.Allow {
					if dec.DropReason == "in_flight_duplicate" {
						peerRequeueOnDrain = true
					} else {
						peerDroppedOnDrain = true
						peerDropReason = dec.DropReason
					}
					return
				}
			}

			if prov, rawID := splitConvID(cid); prov == providerAStudio && mgr.astudio != nil {
				sendText := appendSessionAliasMappingHint(head.Text, resolveActiveAliasTargetsFn(mgr, getCachedTitle))
				sendText, roleCompatRev := maybePrependSendCompatRole(mgr.roles, providerAStudio, cid, bpid, sendText)
				sendText = maybeAppendAStudioPeerReplyHint(sendText, head.PeerSourceConv, head.PeerEnvelope)
				sendCtx, sendCancel := context.WithTimeout(context.Background(), 30*time.Second)
				_, sendErr = mgr.astudio.SendMessage(sendCtx, rawID, "", sendText)
				sendCancel()
				if sendErr == nil {
					if roleCompatRev > 0 && mgr.roles != nil {
						mgr.roles.MarkSendCompatInjected(cid, bpid, roleCompatRev)
					}
					if peerResv != nil && mgr.peerState != nil {
						mgr.peerState.Commit(peerResv)
						peerCommitted = true
					}
				}
			} else {
				if head.PeerFedTurn != nil {
					ft := *head.PeerFedTurn
					ft.WTPID = bpid
					if werr := WriteActiveFedTurn(ft); werr != nil {
						sendErr = werr
						return
					}
					fedTurnWritten = true
				}
				if head.ReadOnlyLock {
					roots := cleanVoiceAllowedRoots(head.AllowedRoots)
					if len(roots) == 0 && mgr.sessionMeta != nil {
						if meta, ok := mgr.sessionMeta.Get(cid, bpid); ok && strings.TrimSpace(meta.Cwd) != "" {
							roots = cleanVoiceAllowedRoots([]string{meta.Cwd})
						}
					}
					if len(roots) == 0 {
						sendErr = errors.New("voice-readonly-turn: missing allowed_roots for queued read-only prompt")
						return
					}
					if werr := WriteVoiceReadOnlyTurnIfNoFedTurn(VoiceReadOnlyTurnState{
						WTPID:          bpid,
						ConversationID: cid,
						AllowedRoots:   roots,
					}); werr != nil {
						sendErr = werr
						return
					}
					lockWritten = true
				} else if !fromPeerMailbox && !head.PeerQueued {
					// Normal human-queued write prompt: clear any stale voice read-only lock.
					// Peer mailbox agent prompts MUST NEVER strip an active voice read-only lock.
					_ = ClearVoiceReadOnlyTurn(bpid)
				}
				mgr.recordTabInput(bpid)
				targetProv := mgr.resolveProviderForTarget(cid, bpid)
				sendText := appendSessionAliasMappingHint(head.Text, resolveActiveAliasTargetsFn(mgr, getCachedTitle))
				sendText, roleCompatRev := maybePrependSendCompatRole(mgr.roles, targetProv, cid, bpid, sendText)
				sendErr = queueSendPromptFn(bpid, sendText, false)
				deliveredOrUncertain := sendErr == nil || errors.Is(sendErr, ErrBrokerAckTimeout)
				if deliveredOrUncertain && roleCompatRev > 0 && mgr.roles != nil {
					mgr.roles.MarkSendCompatInjected(cid, bpid, roleCompatRev)
				}
				if deliveredOrUncertain && peerResv != nil && mgr.peerState != nil {
					mgr.peerState.Commit(peerResv)
					peerCommitted = true
				}
				if sendErr != nil && lockWritten && !errors.Is(sendErr, ErrBrokerAckTimeout) {
					_ = ClearVoiceReadOnlyTurn(bpid)
				}
				if sendErr != nil && fedTurnWritten && !errors.Is(sendErr, ErrBrokerAckTimeout) {
					_ = ClearActiveFedTurn(bpid)
				}
			}
		}()

		if peerRequeueOnDrain {
			if fromPeerMailbox && mb != nil {
				mb.ReinsertFront(cid, bpid, poppedPeerItem)
			}
			s.mu.Lock()
			if !fromPeerMailbox {
				existing := s.queues[key]
				dup := false
				for _, it := range existing {
					if it.ID == head.ID {
						dup = true
						break
					}
				}
				if !dup {
					again := make([]ServerQueuedPrompt, 0, len(existing)+1)
					again = append(again, head)
					again = append(again, existing...)
					if len(again) > maxQueueItemsPerSession {
						again = again[:maxQueueItemsPerSession]
					}
					s.queues[key] = again
				}
				s.rev++
				s.persistLocked()
			}
			s.dispatch[key] = queueDispatchTracker{
				at:         curTr.at,
				totalItems: curTr.totalItems,
				backoffEnd: time.Now().Add(300 * time.Millisecond),
			}
			releaseInFlightLocked()
			s.mu.Unlock()
			mgr.notify()
			continue
		}

		if peerDroppedOnDrain {
			s.mu.Lock()
			releaseInFlightLocked()
			s.mu.Unlock()
			if fromPeerMailbox && mgr.roundtables != nil && head.PeerEnvelope != nil &&
				strings.HasPrefix(strings.ToUpper(strings.TrimSpace(head.PeerEnvelope.ReqID)), "RT-") {
				mgr.roundtables.OnSeatDroppedFromMailbox(head.PeerEnvelope.ReqID, peerDropReason)
			}
			s.poke()
			mgr.notify()
			continue
		}

		if sendErr != nil {
			if !errors.Is(sendErr, ErrBrokerAckTimeout) && fromPeerMailbox && mb != nil {
				mb.ReinsertFront(cid, bpid, poppedPeerItem)
			}
			s.mu.Lock()
			if errors.Is(sendErr, ErrBrokerAckTimeout) {
				// Bytes were already written to the broker before the ack barrier timed out:
				// NEVER reinsert front (which would execute the prompt twice); apply backoff instead.
				s.dispatch[key] = queueDispatchTracker{
					at:         time.Now(),
					totalItems: curTotalItems,
					backoffEnd: time.Now().Add(queueErrorBackoff),
				}
			} else {
				// Definite pre-write failure: safely restore head item to front with backoff.
				if !fromPeerMailbox {
					existing := s.queues[key]
					dup := false
					for _, it := range existing {
						if it.ID == head.ID {
							dup = true
							break
						}
					}
					if !dup {
						again := make([]ServerQueuedPrompt, 0, len(existing)+1)
						again = append(again, head)
						again = append(again, existing...)
						if len(again) > maxQueueItemsPerSession {
							again = again[:maxQueueItemsPerSession]
						}
						s.queues[key] = again
					}
					s.rev++
					s.persistLocked()
				}
				s.dispatch[key] = queueDispatchTracker{
					at:         curTr.at,
					totalItems: curTr.totalItems,
					backoffEnd: time.Now().Add(queueErrorBackoff),
				}
			}
			releaseInFlightLocked()
			s.mu.Unlock()
			if errors.Is(sendErr, ErrBrokerAckTimeout) && fromPeerMailbox && mgr.roundtables != nil && head.PeerEnvelope != nil &&
				strings.HasPrefix(strings.ToUpper(strings.TrimSpace(head.PeerEnvelope.ReqID)), "RT-") {
				mgr.roundtables.OnSeatDispatchedFromMailbox(head.PeerEnvelope.ReqID)
			}
			mgr.notify()
			continue
		}

		if prov, _ := splitConvID(cid); prov != providerAStudio && isResetConversationCommand(head.Text) {
			mgr.markTabCleared(bpid)
			s.ClearActivePrompt(cid, bpid)
		} else {
			if mgr.teams != nil && isValidConvID(cid) {
				mgr.teams.IngestPromptSignals(cid, head.PeerSourceConv, head.Text, mgr.activeTabsSnapshotForTeam(), time.Now())
			}
			// Only record human-queued dispatches into human in_progress status; peerMailbox items
			// MUST NOT pollute human pending-queue UI status.
			if !fromPeerMailbox && !head.PeerQueued {
				s.RecordActivePrompt(cid, bpid, head.ID, head.Text, head.CreatedAt, "queue")
			}
		}
		s.mu.Lock()
		s.dispatch[key] = queueDispatchTracker{
			at:         time.Now(),
			totalItems: curTotalItems,
		}
		releaseInFlightLocked()
		s.mu.Unlock()
		dispatched++
		if fromPeerMailbox && mgr.roundtables != nil && head.PeerEnvelope != nil &&
			strings.HasPrefix(strings.ToUpper(strings.TrimSpace(head.PeerEnvelope.ReqID)), "RT-") {
			mgr.roundtables.OnSeatDispatchedFromMailbox(head.PeerEnvelope.ReqID)
		}
		mgr.notify()
	}
	return dispatched
}

func (s *agyQueueStore) StartDrainLoop(ctx context.Context, mgr *agyManager, getCachedTitle func(uint32) string) {
	if ctx.Err() != nil {
		return
	}
	notifyCh, unsub := mgr.subscribe()
	go func() {
		defer unsub()
		if ctx.Err() != nil {
			return
		}
		safeDrain := func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[agy-queue] recovered panic in DrainOnce: %v", r)
				}
			}()
			s.DrainOnce(mgr, getCachedTitle)
		}
		ticker := time.NewTicker(1200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.pokeCh:
				safeDrain()
			case <-notifyCh:
				safeDrain()
			case <-ticker.C:
				safeDrain()
			}
		}
	}()
}

func registerAgyQueueRoutes(mux *http.ServeMux, mgr *agyManager, queues *agyQueueStore, checkAuth func(http.ResponseWriter, *http.Request) bool, getCachedTitle func(uint32) string) {
	resolveQueueSession := func(reqConvID string, reqPID uint32, requireLiveForBlank bool) (string, uint32, error) {
		reqConvID = strings.TrimSpace(reqConvID)
		if reqConvID != "" && !isValidConvID(reqConvID) {
			return "", 0, fmt.Errorf("无效的 conversation_id")
		}
		if isValidConvID(reqConvID) {
			cid, bpid, _ := mgr.resolveBindingFast(reqConvID, int(reqPID), getCachedTitle)
			if bpid != 0 && cid == reqConvID {
				return cid, bpid, nil
			}
			if reqPID != 0 {
				altCID, altPID, _ := mgr.resolveBindingFast(reqConvID, 0, getCachedTitle)
				if altPID != 0 && altCID == reqConvID {
					return altCID, altPID, nil
				}
			}
			// Keep offline queue strictly scoped to reqConvID; never bind to an exited/switched reqPID.
			return reqConvID, 0, nil
		}
		if reqPID > 0 {
			cid, bpid, _ := mgr.resolveBindingFast("", int(reqPID), getCachedTitle)
			if bpid != 0 {
				return cid, bpid, nil
			}
			if requireLiveForBlank {
				return "", 0, fmt.Errorf("该终端标签未运行 AI 对话进程")
			}
			return "", reqPID, nil
		}
		return "", 0, nil
	}

	mux.HandleFunc("/api/agy/queue", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")

		switch r.Method {
		case http.MethodGet:
			convID := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
			pidNum, _ := strconv.Atoi(r.URL.Query().Get("pid"))
			var reqPID uint32
			if pidNum > 0 {
				reqPID = uint32(pidNum)
			}
			cid, bpid, _ := resolveQueueSession(convID, reqPID, false)
			items := queues.List(cid, bpid)

			runState := stateIdle
			stateReason := ""
			var transcriptItems []AgyChatItem
			if bpid != 0 {
				_, _, hookRun := mgr.resolveBindingFast(cid, int(bpid), getCachedTitle)
				_, hookReason := mgr.hookStateReasonForBinding(bpid, cid)
				liveTitle := mgr.liveTitle(bpid, getCachedTitle)
				tState := stateIdle
				tReason := ""
				tSeq := 0
				var tSize int64
				if isValidConvID(cid) {
					if parsed, perr := mgr.getParsedTranscript(cid); perr == nil {
						transcriptItems = parsed.items
						tState = parsed.runState
						tReason = parsed.stateReason
						tSeq = parsed.stateSeq
						tSize = parsed.size
					}
				}
				rt, rs, wt := 0, 0, 0
				if mgr.telemetry != nil && isValidConvID(cid) {
					rt, rs, wt = mgr.telemetry.getActivityCountsWithTimers(cid)
				}
				sv := mgr.resolveUnifiedSessionStateWithSize(cid, bpid, tState, tReason, tSeq, tSize, hookRun, hookReason, liveTitle, rt, rs, wt)
				runState = sv.State
				stateReason = sv.Reason
			} else if isValidConvID(cid) {
				if parsed, perr := mgr.getParsedTranscript(cid); perr == nil {
					transcriptItems = parsed.items
					runState = parsed.runState
					stateReason = parsed.stateReason
				}
			}
			qStatus := queues.BuildStatus(cid, bpid, runState, stateReason, transcriptItems)

			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":              true,
				"conversation_id": cid,
				"bound_pid":       bpid,
				"queued_prompts":  items,
				"queue_status":    qStatus,
				"run_state":       qStatus.RunState,
				"state_reason":    qStatus.StateReason,
				"pending_count":   qStatus.PendingCount,
				"in_progress":     qStatus.InProgress,
				"pending_items":   qStatus.PendingItems,
			})

		case http.MethodPost:
			r.Body = http.MaxBytesReader(w, r.Body, 256*1024)
			var req struct {
				PID                  uint32        `json:"pid"`
				ConversationID       string        `json:"conversation_id"`
				SourceWTPID          uint32        `json:"source_wt_pid"`
				SourceConversationID string        `json:"source_conversation_id"`
				Text                 string        `json:"text"`
				ID                   string        `json:"id"`
				Envelope             *PeerEnvelope `json:"envelope,omitempty"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
			explicitSrc := strings.TrimSpace(req.SourceConversationID)
			if explicitSrc == "" {
				explicitSrc = strings.TrimSpace(r.Header.Get("X-Source-Conv-Id"))
			}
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
			cid, bpid, rerr := resolveQueueSession(req.ConversationID, req.PID, true)
			if rerr != nil {
				http.Error(w, rerr.Error(), http.StatusConflict)
				return
			}
			// P0-5: Full causal guard & hop_count propagation on POST /api/agy/queue so confined
			// read_only / controlled_task agents cannot bypass /api/agy/send via queuing.
			var propFedTurn *FedActiveTurnState
			if !isVerifiedHumanBrowserOrMobile(r, mgr.getUINonces()) {
				selfNodeID := ""
				if fm := mgr.getFedMgr(); fm != nil && fm.id != nil {
					selfNodeID = fm.id.NodeID
				}
				var cerr error
				propFedTurn, cerr = prepareLocalPeerFedCausalTurn(srcPID, bpid, selfNodeID, explicitSrc)
				if cerr != nil {
					status := http.StatusForbidden
					if pe, ok := cerr.(*FedProtoError); ok && pe.HTTPStatus > 0 {
						status = pe.HTTPStatus
					}
					http.Error(w, cerr.Error(), status)
					return
				}
			}
			var item ServerQueuedPrompt
			var items []ServerQueuedPrompt
			var err error
			// Unified ingress split: agent/peer callers are strictly routed into the isolated
			// peerMailbox (NEVER polluting s.queues), while human desktop browser, mobile mTLS,
			// WebGateway, and Android direct LAN/Tailscale callers enqueue into human s.queues.
			isPeerQueueCaller := isAgentOrPeerRequestWithText(r, mgr.getUINonces(), req.Envelope, req.SourceWTPID, explicitSrc, propFedTurn, req.Text)
			if isPeerQueueCaller {
				normEnv, envErr := normalizeAndValidatePeerEnvelope(req.Envelope, req.Text, time.Now().UnixMilli())
				if envErr != nil {
					http.Error(w, envErr.Error(), http.StatusBadRequest)
					return
				}
				mbItem, _, _, mbErr := mgr.getPeerMailbox().Enqueue(cid, bpid, req.Text, explicitSrc, normEnv, propFedTurn)
				if mbErr != nil {
					http.Error(w, mbErr.Error(), http.StatusBadRequest)
					return
				}
				mgr.notify()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":              true,
					"conversation_id": cid,
					"bound_pid":       bpid,
					"mailbox":         true,
					"item": ServerQueuedPrompt{
						ID:             mbItem.ID,
						Text:           mbItem.Text,
						CreatedAt:      mbItem.CreatedAt,
						PeerQueued:     true,
						PeerSourceConv: mbItem.SourceConv,
						PeerEnvelope:   mbItem.Envelope,
						PeerFedTurn:    mbItem.FedTurn,
					},
					"queued_prompts": queues.List(cid, bpid),
				})
				return
			}
			item, items, err = queues.Enqueue(cid, bpid, req.Text, req.ID)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mgr.notify()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":              true,
				"conversation_id": cid,
				"bound_pid":       bpid,
				"item":            item,
				"queued_prompts":  items,
			})

		case http.MethodPut:
			r.Body = http.MaxBytesReader(w, r.Body, 256*1024)
			var req struct {
				PID                  uint32 `json:"pid"`
				ConversationID       string `json:"conversation_id"`
				SourceWTPID          uint32 `json:"source_wt_pid"`
				SourceConversationID string `json:"source_conversation_id"`
				ID                   string `json:"id"`
				Text                 string `json:"text"`
				SteerNow             bool   `json:"steer_now"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
			putExplicitSrc := strings.TrimSpace(req.SourceConversationID)
			if putExplicitSrc == "" {
				putExplicitSrc = strings.TrimSpace(r.Header.Get("X-Source-Conv-Id"))
			}
			putSrcPID := req.SourceWTPID
			if putSrcPID == 0 && putExplicitSrc != "" {
				for _, t := range mgr.listLiveTabsOnly(getCachedTitle) {
					if strings.EqualFold(strings.TrimSpace(t.ConversationID), putExplicitSrc) {
						putSrcPID = t.WTPID
						break
					}
				}
			}
			if cerr := enforceMissingFedSourceIdentityWithUI(r, mgr.getUINonces(), putSrcPID, putExplicitSrc); cerr != nil {
				http.Error(w, cerr.Error(), http.StatusForbidden)
				return
			}
			putIsHuman := isVerifiedHumanBrowserOrMobile(r, mgr.getUINonces())
			if !putIsHuman && (hasActiveNonExpiredFedTurn() || hasAnyActiveVoiceReadOnlyTurn()) {
				// P0-5 Fail-Closed: during any active security lock, non-human callers MUST NOT
				// mutate existing queued prompts (which could hijack PeerQueued=false human items
				// and launder hop_count/locks) or execute privileged steer_now takeovers.
				http.Error(w, "当前主机存在活跃受控/只读轮次，禁止非人类调用方修改队列条目或强制插队发送", http.StatusForbidden)
				return
			}
			if req.SteerNow {
				steerIsHuman := putIsHuman
				cid, bpid, werr := mgr.resolveWriteTarget(req.ConversationID, req.PID, getCachedTitle)
				if werr != nil {
					http.Error(w, werr.Error(), http.StatusConflict)
					return
				}
				if err := mgr.waitPendingLaunch(r.Context(), bpid); err != nil {
					http.Error(w, "session launch interrupted", http.StatusRequestTimeout)
					return
				}
				if mgr.authPrompts != nil && mgr.authPrompts.GetForWT(bpid) != nil {
					http.Error(w, "当前终端正在等待安全认证输入，请先完成或取消认证卡片", http.StatusConflict)
					return
				}
				handle := queues.BeginDirectSend(cid, bpid)
				totalItems := 0
				deliveredOrUncertain := false
				defer func() {
					queues.EndDirectSend(handle, totalItems, deliveredOrUncertain)
				}()

				removed, found, remaining := queues.Remove(cid, bpid, req.ID)
				if strings.TrimSpace(req.ID) != "" && !found {
					http.Error(w, "队列中未找到该条目（可能已发送）", http.StatusNotFound)
					return
				}
				promptText := strings.TrimSpace(req.Text)
				if promptText == "" && found {
					promptText = removed.Text
				}
				if promptText == "" {
					http.Error(w, "队列中未找到该条目", http.StatusNotFound)
					return
				}
				if mgr.authPrompts != nil && mgr.authPrompts.GetForWT(bpid) != nil {
					if found {
						queues.ReinsertFront(cid, bpid, removed)
					}
					http.Error(w, "当前终端正在等待安全认证输入，请先完成或取消认证卡片", http.StatusConflict)
					return
				}
				if isValidConvID(cid) {
					if parsed, perr := mgr.getParsedTranscript(cid); perr == nil {
						totalItems = len(parsed.items)
					}
				}
				var peerResv *peerReservation
				peerCommitted := false
				if found && removed.PeerEnvelope != nil && mgr.peerState != nil {
					var dec PeerGateDecision
					peerResv, dec = mgr.peerState.EvaluateAndReserve(removed.PeerEnvelope, cid, bpid, removed.PeerSourceConv)
					if !dec.Allow {
						if dec.DropReason == "in_flight_duplicate" {
							queues.ReinsertFront(cid, bpid, removed)
							http.Error(w, "同 req_id 正在发送中，请稍后重试", http.StatusConflict)
							return
						}
						mgr.notify()
						_ = json.NewEncoder(w).Encode(map[string]any{
							"ok":              true,
							"dropped":         true,
							"drop_reason":     dec.DropReason,
							"conversation_id": cid,
							"bound_pid":       bpid,
							"queued_prompts":  remaining,
						})
						return
					}
				}
				defer func() {
					if !peerCommitted && peerResv != nil && mgr.peerState != nil {
						mgr.peerState.Rollback(peerResv)
					}
				}()
				var sendErr error
				var roleCompatRev uint64
				fedTurnWritten := false
				if prov, rawID := splitConvID(cid); prov == providerAStudio && mgr.astudio != nil {
					sendText := appendSessionAliasMappingHint(promptText, resolveActiveAliasTargetsFn(mgr, getCachedTitle))
					sendText, roleCompatRev = maybePrependSendCompatRole(mgr.roles, providerAStudio, cid, bpid, sendText)
					_, sendErr = mgr.astudio.SendMessage(r.Context(), rawID, "", sendText)
					if sendErr == nil && roleCompatRev > 0 && mgr.roles != nil {
						mgr.roles.MarkSendCompatInjected(cid, bpid, roleCompatRev)
					}
				} else {
					if found && removed.PeerFedTurn != nil {
						ft := *removed.PeerFedTurn
						ft.WTPID = bpid
						if werr := WriteActiveFedTurn(ft); werr != nil {
							queues.ReinsertFront(cid, bpid, removed)
							http.Error(w, werr.Error(), http.StatusInternalServerError)
							return
						}
						fedTurnWritten = true
					}
					// Human steer_now takeover (closure point #4): ONLY verified human callers may clear
					// an active voice read-only lock before sending.
					if steerIsHuman {
						_ = ClearVoiceReadOnlyTurn(bpid)
					}
					mgr.recordTabInput(bpid)
					targetProv := mgr.resolveProviderForTarget(cid, bpid)
					sendText := appendSessionAliasMappingHint(promptText, resolveActiveAliasTargetsFn(mgr, getCachedTitle))
					sendText, roleCompatRev = maybePrependSendCompatRole(mgr.roles, targetProv, cid, bpid, sendText)
					sendErr = queueSendPromptFn(bpid, sendText, true)
					if (sendErr == nil || errors.Is(sendErr, ErrBrokerAckTimeout)) && roleCompatRev > 0 && mgr.roles != nil {
						mgr.roles.MarkSendCompatInjected(cid, bpid, roleCompatRev)
					}
				}
				deliveredOrUncertain = sendErr == nil || errors.Is(sendErr, ErrBrokerAckTimeout)
				if deliveredOrUncertain && peerResv != nil && mgr.peerState != nil {
					mgr.peerState.Commit(peerResv)
					peerCommitted = true
				}
				if sendErr != nil {
					if fedTurnWritten && !errors.Is(sendErr, ErrBrokerAckTimeout) {
						_ = ClearActiveFedTurn(bpid)
					}
					if found && !errors.Is(sendErr, ErrBrokerAckTimeout) {
						queues.ReinsertFront(cid, bpid, removed)
					}
					http.Error(w, sendErr.Error(), http.StatusBadGateway)
					return
				}
				if prov, _ := splitConvID(cid); prov != providerAStudio && isResetConversationCommand(promptText) {
					mgr.markTabCleared(bpid)
					queues.ClearActivePrompt(cid, bpid)
				} else {
					if mgr.teams != nil && isValidConvID(cid) {
						mgr.teams.IngestPromptSignals(cid, removed.PeerSourceConv, promptText, mgr.activeTabsSnapshotForTeam(), time.Now())
					}
					subAt := removed.CreatedAt
					if subAt <= 0 {
						subAt = time.Now().UnixMilli()
					}
					queues.RecordActivePrompt(cid, bpid, removed.ID, promptText, subAt, "queue")
				}
				mgr.notify()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":              true,
					"conversation_id": cid,
					"bound_pid":       bpid,
					"queued_prompts":  remaining,
				})
				return
			}
			cid, bpid, rerr := resolveQueueSession(req.ConversationID, req.PID, true)
			if rerr != nil {
				http.Error(w, rerr.Error(), http.StatusConflict)
				return
			}
			items, err := queues.Update(cid, bpid, req.ID, req.Text)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mgr.notify()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":              true,
				"conversation_id": cid,
				"bound_pid":       bpid,
				"queued_prompts":  items,
			})

		case http.MethodDelete:
			if !isVerifiedHumanBrowserOrMobile(r, mgr.getUINonces()) &&
				(hasActiveNonExpiredFedTurn() || hasAnyActiveVoiceReadOnlyTurn()) {
				http.Error(w, "当前主机存在活跃受控/只读轮次，禁止非人类调用方删除或清空待发送队列", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
			var req struct {
				PID            uint32 `json:"pid"`
				ConversationID string `json:"conversation_id"`
				ID             string `json:"id"`
				ClearAll       bool   `json:"clear_all"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.ConversationID == "" {
				req.ConversationID = strings.TrimSpace(r.URL.Query().Get("conversation_id"))
			}
			if req.PID == 0 {
				if n, err := strconv.Atoi(r.URL.Query().Get("pid")); err == nil && n > 0 {
					req.PID = uint32(n)
				}
			}
			if req.ID == "" {
				req.ID = strings.TrimSpace(r.URL.Query().Get("id"))
			}
			if !req.ClearAll && r.URL.Query().Get("clear_all") == "1" {
				req.ClearAll = true
			}
			cid, bpid, _ := resolveQueueSession(req.ConversationID, req.PID, false)
			if req.ClearAll {
				queues.Clear(cid, bpid)
			} else if req.ID != "" {
				queues.Remove(cid, bpid, req.ID)
			}
			mgr.notify()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":              true,
				"conversation_id": cid,
				"bound_pid":       bpid,
				"queued_prompts":  queues.List(cid, bpid),
			})

		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}
