package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxPeerMailboxItemsPerSession = 50
	maxPeerMailboxSessions        = 200
	defaultPeerMailboxItemTTL     = 30 * time.Minute
	maxPeerMailboxItemTTL         = 24 * time.Hour
)

// PeerMailboxItem represents an in-memory agent-to-agent collaboration message waiting
// for the target session to become idle. It is strictly isolated from human pending
// queues (agyQueueStore.queues), never persisted to agy-queues.json, and never exposed
// on human queue UI endpoints (GET /api/agy/queue, /api/agy/chat, /ws/agy/chat, PendingQueueCount).
type PeerMailboxItem struct {
	ID         string
	Text       string
	CreatedAt  int64 // Unix milliseconds
	ExpiresAt  int64 // Unix milliseconds
	SourceConv string
	Envelope   *PeerEnvelope
	FedTurn    *FedActiveTurnState
}

func clonePeerMailboxItem(it PeerMailboxItem) PeerMailboxItem {
	out := it
	if it.Envelope != nil {
		cp := *it.Envelope
		out.Envelope = &cp
	}
	if it.FedTurn != nil {
		cp := *it.FedTurn
		cp.AllowedRoots = append([]string(nil), it.FedTurn.AllowedRoots...)
		cp.VisitedChain = append([]string(nil), it.FedTurn.VisitedChain...)
		out.FedTurn = &cp
	}
	return out
}

// peerMailbox is a dedicated, memory-only per-session FIFO mailbox for inter-agent
// collaboration traffic (peer-cli, roundtable fan-out, controlled_task forwarding).
type peerMailbox struct {
	mu       sync.Mutex
	items    map[string][]PeerMailboxItem
	nowFn    func() time.Time
	onChange func()
	onDrop   func(item PeerMailboxItem, reason string)
}

func newPeerMailbox() *peerMailbox {
	return &peerMailbox{
		items: make(map[string][]PeerMailboxItem),
		nowFn: time.Now,
	}
}

func (m *peerMailbox) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *peerMailbox) SetOnChange(fn func()) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}

func (m *peerMailbox) SetOnDrop(fn func(item PeerMailboxItem, reason string)) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.onDrop = fn
	m.mu.Unlock()
}

func (m *peerMailbox) notifyChange() {
	if m == nil {
		return
	}
	m.mu.Lock()
	fn := m.onChange
	m.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (m *peerMailbox) notifyDropped(items []PeerMailboxItem, reason string) {
	if m == nil || len(items) == 0 {
		return
	}
	m.mu.Lock()
	fn := m.onDrop
	m.mu.Unlock()
	if fn == nil {
		return
	}
	for _, it := range items {
		fn(it, reason)
	}
}

func (m *peerMailbox) migratePidToConvLocked(convID string, wtPID uint32) {
	if !isValidConvID(convID) || wtPID == 0 {
		return
	}
	pidKey := "pid:" + strconv.FormatUint(uint64(wtPID), 10)
	convKey := "conv:" + strings.TrimSpace(convID)
	pidItems := m.items[pidKey]
	if len(pidItems) == 0 {
		return
	}
	existing := m.items[convKey]
	seen := make(map[string]bool, len(existing))
	for _, it := range existing {
		seen[it.ID] = true
	}
	merged := make([]PeerMailboxItem, 0, len(existing)+len(pidItems))
	for _, it := range pidItems {
		if !seen[it.ID] && len(merged) < maxPeerMailboxItemsPerSession {
			seen[it.ID] = true
			merged = append(merged, it)
		}
	}
	for _, it := range existing {
		if len(merged) < maxPeerMailboxItemsPerSession {
			merged = append(merged, it)
		}
	}
	if len(merged) > 0 {
		m.items[convKey] = merged
	}
	delete(m.items, pidKey)
}

func (m *peerMailbox) MigratePidToConv(convID string, wtPID uint32) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.migratePidToConvLocked(convID, wtPID)
	m.mu.Unlock()
}

func (m *peerMailbox) pruneExpiredLocked(nowMs int64) []PeerMailboxItem {
	var dropped []PeerMailboxItem
	for k, list := range m.items {
		if len(list) == 0 {
			delete(m.items, k)
			continue
		}
		kept := list[:0]
		for _, it := range list {
			if it.ExpiresAt > 0 && nowMs >= it.ExpiresAt {
				dropped = append(dropped, clonePeerMailboxItem(it))
				continue
			}
			kept = append(kept, it)
		}
		if len(kept) == 0 {
			delete(m.items, k)
		} else {
			m.items[k] = kept
		}
	}
	return dropped
}

func (m *peerMailbox) PruneExpired() int {
	if m == nil {
		return 0
	}
	nowMs := m.now().UnixMilli()
	m.mu.Lock()
	dropped := m.pruneExpiredLocked(nowMs)
	m.mu.Unlock()
	m.notifyDropped(dropped, "mailbox_expired")
	return len(dropped)
}

func (m *peerMailbox) evictOldestSessionLocked() {
	for len(m.items) > maxPeerMailboxSessions {
		var oldestKey string
		var oldestTS int64
		for k, list := range m.items {
			if len(list) == 0 {
				delete(m.items, k)
				continue
			}
			ts := list[0].CreatedAt
			if oldestKey == "" || ts < oldestTS {
				oldestKey = k
				oldestTS = ts
			}
		}
		if oldestKey == "" {
			break
		}
		delete(m.items, oldestKey)
	}
}

// Enqueue appends an inter-agent message to the target session's dedicated peer mailbox.
// Returns (item, 1-based position, duplicateReqInMailbox, error).
func (m *peerMailbox) Enqueue(
	convID string,
	wtPID uint32,
	text string,
	sourceConv string,
	env *PeerEnvelope,
	fedTurn *FedActiveTurnState,
) (PeerMailboxItem, int, bool, error) {
	return m.EnqueueWithClientMsgID(convID, wtPID, text, sourceConv, env, fedTurn, "")
}

// EnqueueWithClientMsgID behaves like Enqueue, using a validated clientMsgID as a
// deterministic fallback item ID when env.MsgID is absent so retried peer sends without
// an explicit PeerEnvelope deduplicate cleanly in the mailbox.
func (m *peerMailbox) EnqueueWithClientMsgID(
	convID string,
	wtPID uint32,
	text string,
	sourceConv string,
	env *PeerEnvelope,
	fedTurn *FedActiveTurnState,
	clientMsgID string,
) (PeerMailboxItem, int, bool, error) {
	if m == nil {
		return PeerMailboxItem{}, 0, false, errors.New("peer mailbox unavailable")
	}
	cleaned := strings.TrimRight(sanitizeBracketedPaste(text), "\n")
	if strings.TrimSpace(cleaned) == "" {
		return PeerMailboxItem{}, 0, false, errors.New("消息内容为空")
	}
	if len(cleaned) > maxQueueItemTextBytes {
		return PeerMailboxItem{}, 0, false, errors.New("消息内容超过最大长度限制")
	}

	now := m.now()
	nowMs := now.UnixMilli()

	m.mu.Lock()
	dropped := m.pruneExpiredLocked(nowMs)
	m.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		m.mu.Unlock()
		m.notifyDropped(dropped, "mailbox_expired")
		return PeerMailboxItem{}, 0, false, errors.New("缺少有效的 conversation_id 或 pid")
	}

	id := ""
	if env != nil && strings.TrimSpace(env.MsgID) != "" {
		cand := "peer:" + strings.TrimSpace(env.MsgID)
		if len(cand) <= 80 {
			id = cand
		}
	}
	if id == "" {
		if normCMID, err := normalizeClientMsgID(clientMsgID); err == nil && normCMID != "" {
			id = "peer:cm:" + normCMID
		}
	}
	if id == "" {
		id = "peer:" + randomHexToken(8)
	}

	cur := m.items[key]
	for idx, it := range cur {
		if it.ID == id {
			cp := clonePeerMailboxItem(it)
			m.mu.Unlock()
			m.notifyDropped(dropped, "mailbox_expired")
			return cp, idx + 1, false, nil
		}
		if env != nil && env.ReqID != "" && env.Kind == "req" &&
			it.Envelope != nil && strings.EqualFold(it.Envelope.ReqID, env.ReqID) && it.Envelope.Kind == "req" {
			m.mu.Unlock()
			m.notifyDropped(dropped, "mailbox_expired")
			return PeerMailboxItem{}, 0, true, nil
		}
	}
	if len(cur) >= maxPeerMailboxItemsPerSession {
		m.mu.Unlock()
		m.notifyDropped(dropped, "mailbox_expired")
		return PeerMailboxItem{}, 0, false, fmt.Errorf("Agent 协同信箱已满（最多 %d 条）", maxPeerMailboxItemsPerSession)
	}

	ttl := defaultPeerMailboxItemTTL
	if env != nil && env.TTLSec > 0 {
		envTTL := time.Duration(env.TTLSec) * time.Second
		if envTTL > maxPeerMailboxItemTTL {
			envTTL = maxPeerMailboxItemTTL
		}
		ttl = envTTL
	}
	item := clonePeerMailboxItem(PeerMailboxItem{
		ID:         id,
		Text:       cleaned,
		CreatedAt:  nowMs,
		ExpiresAt:  now.Add(ttl).UnixMilli(),
		SourceConv: strings.TrimSpace(sourceConv),
		Envelope:   env,
		FedTurn:    fedTurn,
	})
	cur = append(cur, item)
	m.items[key] = cur
	if len(m.items) > maxPeerMailboxSessions {
		m.evictOldestSessionLocked()
	}
	pos := len(cur)
	m.mu.Unlock()

	m.notifyDropped(dropped, "mailbox_expired")
	m.notifyChange()
	return clonePeerMailboxItem(item), pos, false, nil
}

// PopForDrain pops the oldest non-expired item for the target session in FIFO order.
func (m *peerMailbox) PopForDrain(convID string, wtPID uint32) (PeerMailboxItem, bool) {
	if m == nil {
		return PeerMailboxItem{}, false
	}
	nowMs := m.now().UnixMilli()
	m.mu.Lock()
	m.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		m.mu.Unlock()
		return PeerMailboxItem{}, false
	}
	cur := m.items[key]
	if len(cur) == 0 {
		m.mu.Unlock()
		return PeerMailboxItem{}, false
	}
	// Skip any expired entries at the front before popping.
	idx := 0
	var expired []PeerMailboxItem
	for idx < len(cur) && cur[idx].ExpiresAt > 0 && nowMs >= cur[idx].ExpiresAt {
		expired = append(expired, clonePeerMailboxItem(cur[idx]))
		idx++
	}
	if idx >= len(cur) {
		delete(m.items, key)
		m.mu.Unlock()
		m.notifyDropped(expired, "mailbox_expired")
		return PeerMailboxItem{}, false
	}
	head := clonePeerMailboxItem(cur[idx])
	rest := append([]PeerMailboxItem(nil), cur[idx+1:]...)
	if len(rest) == 0 {
		delete(m.items, key)
	} else {
		m.items[key] = rest
	}
	m.mu.Unlock()
	m.notifyDropped(expired, "mailbox_expired")
	return head, true
}

// ReinsertFront restores a popped item back to the head of the mailbox (used on transient
// in_flight_duplicate or definite pre-write failure) without duplicating IDs.
func (m *peerMailbox) ReinsertFront(convID string, wtPID uint32, item PeerMailboxItem) {
	if m == nil {
		return
	}
	nowMs := m.now().UnixMilli()
	if item.ExpiresAt > 0 && nowMs >= item.ExpiresAt {
		m.notifyDropped([]PeerMailboxItem{clonePeerMailboxItem(item)}, "mailbox_expired")
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return
	}
	cur := m.items[key]
	for _, it := range cur {
		if it.ID == item.ID {
			return
		}
	}
	next := make([]PeerMailboxItem, 0, len(cur)+1)
	next = append(next, clonePeerMailboxItem(item))
	next = append(next, cur...)
	if len(next) > maxPeerMailboxItemsPerSession {
		next = next[:maxPeerMailboxItemsPerSession]
	}
	m.items[key] = next
}

// RemoveByReqID removes all mailbox items matching reqID (either via Envelope.ReqID or
// bracketed [REQ_ID] tag in body) across both conv: and pid: keys for the session.
func (m *peerMailbox) RemoveByReqID(convID string, wtPID uint32, reqID string) int {
	if m == nil {
		return 0
	}
	reqID = strings.TrimSpace(reqID)
	if reqID == "" {
		return 0
	}
	tagUpper := "[" + strings.ToUpper(reqID) + "]"

	m.mu.Lock()
	defer m.mu.Unlock()
	m.migratePidToConvLocked(convID, wtPID)

	keys := make([]string, 0, 2)
	if isValidConvID(convID) {
		keys = append(keys, "conv:"+strings.TrimSpace(convID))
	}
	if wtPID > 0 {
		pidKey := "pid:" + strconv.FormatUint(uint64(wtPID), 10)
		if len(keys) == 0 || keys[0] != pidKey {
			keys = append(keys, pidKey)
		}
	}
	removed := 0
	for _, k := range keys {
		cur := m.items[k]
		if len(cur) == 0 {
			continue
		}
		next := make([]PeerMailboxItem, 0, len(cur))
		for _, it := range cur {
			matches := false
			if it.Envelope != nil && strings.EqualFold(strings.TrimSpace(it.Envelope.ReqID), reqID) {
				matches = true
			} else if strings.Contains(strings.ToUpper(it.Text), tagUpper) {
				matches = true
			}
			if matches {
				removed++
				continue
			}
			next = append(next, it)
		}
		if len(next) == 0 {
			delete(m.items, k)
		} else {
			m.items[k] = next
		}
	}
	return removed
}

// RemoveByReqPrefix removes all mailbox items whose Envelope.ReqID starts with reqPrefix
// or whose body contains a bracketed tag starting with "["+reqPrefix (case-insensitive),
// across both conv: and pid: keys for the session (used by roundtable Stop/Converge).
func (m *peerMailbox) RemoveByReqPrefix(convID string, wtPID uint32, reqPrefix string) int {
	if m == nil {
		return 0
	}
	reqPrefix = strings.TrimSpace(reqPrefix)
	if reqPrefix == "" {
		return 0
	}
	upperPrefix := strings.ToUpper(reqPrefix)
	tagPrefixUpper := "[" + upperPrefix

	m.mu.Lock()
	defer m.mu.Unlock()
	m.migratePidToConvLocked(convID, wtPID)

	keys := make([]string, 0, 2)
	if isValidConvID(convID) {
		keys = append(keys, "conv:"+strings.TrimSpace(convID))
	}
	if wtPID > 0 {
		pidKey := "pid:" + strconv.FormatUint(uint64(wtPID), 10)
		if len(keys) == 0 || keys[0] != pidKey {
			keys = append(keys, pidKey)
		}
	}
	removed := 0
	for _, k := range keys {
		cur := m.items[k]
		if len(cur) == 0 {
			continue
		}
		next := make([]PeerMailboxItem, 0, len(cur))
		for _, it := range cur {
			matches := false
			if it.Envelope != nil && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(it.Envelope.ReqID)), upperPrefix) {
				matches = true
			} else if strings.Contains(strings.ToUpper(it.Text), tagPrefixUpper) {
				matches = true
			}
			if matches {
				removed++
				continue
			}
			next = append(next, it)
		}
		if len(next) == 0 {
			delete(m.items, k)
		} else {
			m.items[k] = next
		}
	}
	return removed
}

// HasPending reports whether any non-expired inter-agent message is queued for the session.
func (m *peerMailbox) HasPending(convID string, wtPID uint32) bool {
	return m.Count(convID, wtPID) > 0
}

// Count returns the number of non-expired inter-agent items pending for the session
// (internal / test observability only; NEVER exposed as human PendingQueueCount).
func (m *peerMailbox) Count(convID string, wtPID uint32) int {
	if m == nil {
		return 0
	}
	nowMs := m.now().UnixMilli()
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := make(map[string]struct{})
	countKey := func(k string) {
		for _, it := range m.items[k] {
			if it.ExpiresAt > 0 && nowMs >= it.ExpiresAt {
				continue
			}
			seen[it.ID] = struct{}{}
		}
	}
	if isValidConvID(convID) {
		countKey("conv:" + strings.TrimSpace(convID))
	}
	if wtPID > 0 {
		countKey("pid:" + strconv.FormatUint(uint64(wtPID), 10))
	}
	return len(seen)
}

// List returns a snapshot copy of non-expired mailbox items for the session.
func (m *peerMailbox) List(convID string, wtPID uint32) []PeerMailboxItem {
	if m == nil {
		return []PeerMailboxItem{}
	}
	nowMs := m.now().UnixMilli()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.migratePidToConvLocked(convID, wtPID)
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return []PeerMailboxItem{}
	}
	cur := m.items[key]
	if len(cur) == 0 {
		return []PeerMailboxItem{}
	}
	out := make([]PeerMailboxItem, 0, len(cur))
	for _, it := range cur {
		if it.ExpiresAt > 0 && nowMs >= it.ExpiresAt {
			continue
		}
		out = append(out, clonePeerMailboxItem(it))
	}
	return out
}

// SnapshotKeys returns all session keys that currently hold at least one non-expired item.
func (m *peerMailbox) SnapshotKeys() []string {
	if m == nil {
		return nil
	}
	nowMs := m.now().UnixMilli()
	m.mu.Lock()
	dropped := m.pruneExpiredLocked(nowMs)
	keys := make([]string, 0, len(m.items))
	for k, list := range m.items {
		if len(list) > 0 {
			keys = append(keys, k)
		}
	}
	m.mu.Unlock()
	m.notifyDropped(dropped, "mailbox_expired")
	return keys
}
