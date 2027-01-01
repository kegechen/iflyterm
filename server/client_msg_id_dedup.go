package main

import (
	"container/list"
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

const (
	clientMsgDedupTTL        = 5 * time.Minute
	clientMsgDedupMaxEntries = 2048
	clientMsgIDMaxLen        = 128
)

var (
	errClientMsgIDTooLong      = errors.New("client_msg_id 超过 128 字符上限")
	errClientMsgIDInvalidChars = errors.New("client_msg_id 包含非法控制字符")
)

type clientMsgDedupState uint8

const (
	clientMsgStateInFlight clientMsgDedupState = iota + 1
	clientMsgStateSucceeded
	clientMsgStateUncertain
)

type clientMsgDedupKey struct {
	convID      string
	wtPID       uint32
	clientMsgID string
}

// clientMsgDedupResult captures the authoritative outcome of a deduplicated send so
// concurrent waiters (e.g. HTTP fallback racing an in-flight WS send) and TTL replays
// return consistent metadata without invoking ConPTY a second time.
type clientMsgDedupResult struct {
	PID            uint32
	ConversationID string
	Delivered      bool
	Dropped        bool
	DropReason     string
	PeerDec        PeerGateDecision
}

type clientMsgDedupEntry struct {
	key       clientMsgDedupKey
	state     clientMsgDedupState
	done      chan struct{}
	res       clientMsgDedupResult
	err       error
	expiresAt time.Time
	elem      *list.Element
}

// clientMsgDedupClaim represents an acquired leadership slot for a client_msg_id.
// When IsLeader is false, the caller hit an existing in-flight or completed entry and
// MUST NOT write to the terminal/provider again.
type clientMsgDedupClaim struct {
	store    *clientMsgDedupStore
	entry    *clientMsgDedupEntry
	IsLeader bool
	finished bool
	finishMu sync.Mutex
}

// Complete finalizes a leader claim.
//   - err == nil: transitions entry to succeeded and retains it for TTL.
//   - err != nil && uncertain (e.g. ErrBrokerAckTimeout where bytes already hit the broker):
//     retains the entry for TTL as uncertain so retries/fallbacks NEVER double-write ConPTY.
//   - err != nil && !uncertain (definite pre-write failure such as pending_auth_prompt or
//     offline target): removes the entry so the caller may safely retry with the same ID.
func (c *clientMsgDedupClaim) Complete(err error, uncertain bool, res clientMsgDedupResult) {
	if c == nil || !c.IsLeader || c.store == nil || c.entry == nil {
		return
	}
	c.finishMu.Lock()
	if c.finished {
		c.finishMu.Unlock()
		return
	}
	c.finished = true
	c.finishMu.Unlock()

	c.store.complete(c.entry, err, uncertain, res)
}

// AbortIfPending guarantees an in-flight claim is released and its waiters unblocked if the
// leader returns early or panics before calling Complete.
func (c *clientMsgDedupClaim) AbortIfPending(err error) {
	if c == nil || !c.IsLeader || c.store == nil || c.entry == nil {
		return
	}
	if err == nil {
		err = errors.New("send aborted before completion")
	}
	c.Complete(err, false, clientMsgDedupResult{})
}

type clientMsgDedupStore struct {
	mu         sync.Mutex
	maxEntries int
	ttl        time.Duration
	nowFn      func() time.Time
	entries    map[clientMsgDedupKey]*clientMsgDedupEntry
	lru        *list.List // front = most recently used, back = oldest
}

func newClientMsgDedupStore(maxEntries int, ttl time.Duration) *clientMsgDedupStore {
	if maxEntries <= 0 {
		maxEntries = clientMsgDedupMaxEntries
	}
	if ttl <= 0 {
		ttl = clientMsgDedupTTL
	}
	return &clientMsgDedupStore{
		maxEntries: maxEntries,
		ttl:        ttl,
		nowFn:      time.Now,
		entries:    make(map[clientMsgDedupKey]*clientMsgDedupEntry),
		lru:        list.New(),
	}
}

func normalizeClientMsgID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" {
		return "", nil
	}
	if len(id) > clientMsgIDMaxLen {
		return "", errClientMsgIDTooLong
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x20 || id[i] == 0x7f {
			return "", errClientMsgIDInvalidChars
		}
	}
	return id, nil
}

// Acquire atomically claims (convID, wtPID, rawClientMsgID) across both WS and HTTP paths.
//
// Return semantics:
//   - If rawClientMsgID is blank (legacy client): returns a no-op leader claim (no dedup).
//   - If caller wins leadership: returns (claim{IsLeader: true}, zero, nil, false).
//     Caller MUST call claim.Complete(...) (and defer claim.AbortIfPending(...)).
//   - If another request is in_flight: waits until the leader finishes or ctx is canceled.
//     If leader succeeded, returns (claim{IsLeader: false}, res, nil, true).
//     If leader failed, returns (claim{IsLeader: false}, zero, leaderErr, true).
//     If ctx is canceled while leader is still running, returns (claim{IsLeader: false}, zero, ctx.Err(), true)
//     WITHOUT touching the leader's slot and WITHOUT allowing a second write.
//   - If a completed entry is still within TTL: returns immediately with deduplicated=true.
func (s *clientMsgDedupStore) Acquire(
	ctx context.Context,
	convID string,
	wtPID uint32,
	rawClientMsgID string,
) (*clientMsgDedupClaim, clientMsgDedupResult, error, bool) {
	id, err := normalizeClientMsgID(rawClientMsgID)
	if err != nil {
		return &clientMsgDedupClaim{IsLeader: false}, clientMsgDedupResult{}, err, false
	}
	if id == "" || s == nil {
		return &clientMsgDedupClaim{IsLeader: true}, clientMsgDedupResult{}, nil, false
	}

	normConv := strings.TrimSpace(convID)
	key := clientMsgDedupKey{
		convID:      normConv,
		wtPID:       wtPID,
		clientMsgID: id,
	}

	s.mu.Lock()
	now := s.nowFn()
	s.evictExpiredLocked(now)

	existing, ok := s.entries[key]
	if !ok && normConv != "" && wtPID > 0 {
		blankKey := clientMsgDedupKey{
			convID:      "",
			wtPID:       wtPID,
			clientMsgID: id,
		}
		if blankEntry, hasBlank := s.entries[blankKey]; hasBlank {
			if blankEntry.state == clientMsgStateInFlight || now.Before(blankEntry.expiresAt) {
				// Blank tab promoted to convID mid-flight or within TTL: migrate entry key
				// so subsequent retries/fallbacks match the bound session directly.
				delete(s.entries, blankKey)
				blankEntry.key = key
				s.entries[key] = blankEntry
				existing, ok = blankEntry, true
			} else {
				s.removeEntryLocked(blankEntry)
			}
		}
	}

	if ok {
		switch existing.state {
		case clientMsgStateInFlight:
			doneCh := existing.done
			if existing.elem != nil {
				s.lru.MoveToFront(existing.elem)
			}
			s.mu.Unlock()

			if ctx == nil {
				<-doneCh
			} else {
				select {
				case <-doneCh:
				case <-ctx.Done():
					return &clientMsgDedupClaim{IsLeader: false}, clientMsgDedupResult{}, ctx.Err(), true
				}
			}

			s.mu.Lock()
			res := existing.res
			leadErr := existing.err
			s.mu.Unlock()
			return &clientMsgDedupClaim{IsLeader: false}, res, leadErr, true

		case clientMsgStateSucceeded, clientMsgStateUncertain:
			if now.Before(existing.expiresAt) {
				if existing.elem != nil {
					s.lru.MoveToFront(existing.elem)
				}
				res := existing.res
				leadErr := existing.err
				s.mu.Unlock()
				return &clientMsgDedupClaim{IsLeader: false}, res, leadErr, true
			}
			// Expired completed entry: drop and allow fresh claim below.
			s.removeEntryLocked(existing)
		}
	}

	s.evictOverflowLocked(s.maxEntries-1, nil)

	entry := &clientMsgDedupEntry{
		key:   key,
		state: clientMsgStateInFlight,
		done:  make(chan struct{}),
	}
	entry.elem = s.lru.PushFront(entry)
	s.entries[key] = entry
	s.mu.Unlock()

	return &clientMsgDedupClaim{
		store:    s,
		entry:    entry,
		IsLeader: true,
	}, clientMsgDedupResult{}, nil, false
}

func (s *clientMsgDedupStore) complete(entry *clientMsgDedupEntry, err error, uncertain bool, res clientMsgDedupResult) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.nowFn()
	entry.res = res
	entry.err = err
	switch {
	case err == nil:
		entry.state = clientMsgStateSucceeded
		entry.expiresAt = now.Add(s.ttl)
		if entry.elem != nil {
			s.lru.MoveToFront(entry.elem)
		}
		s.evictOverflowLocked(s.maxEntries, entry)
	case uncertain:
		// Post-write uncertain error (e.g. ErrBrokerAckTimeout): keep entry sealed for TTL
		// so retries/fallbacks NEVER inject a duplicate copy into ConPTY.
		entry.state = clientMsgStateUncertain
		entry.expiresAt = now.Add(s.ttl)
		if entry.elem != nil {
			s.lru.MoveToFront(entry.elem)
		}
		s.evictOverflowLocked(s.maxEntries, entry)
	default:
		// Definite pre-write failure: release key immediately so subsequent retries can succeed.
		if cur, ok := s.entries[entry.key]; ok && cur == entry {
			s.removeEntryLocked(entry)
		}
	}
	close(entry.done)
}

func (s *clientMsgDedupStore) removeEntryLocked(entry *clientMsgDedupEntry) {
	if entry == nil {
		return
	}
	if cur, ok := s.entries[entry.key]; ok && cur == entry {
		delete(s.entries, entry.key)
	}
	if entry.elem != nil {
		s.lru.Remove(entry.elem)
		entry.elem = nil
	}
}

func (s *clientMsgDedupStore) evictExpiredLocked(now time.Time) {
	// Walk from oldest (back) to front so expired completed entries are purged quickly;
	// never evict active in_flight entries.
	for el := s.lru.Back(); el != nil; {
		prev := el.Prev()
		entry, _ := el.Value.(*clientMsgDedupEntry)
		if entry != nil && entry.state != clientMsgStateInFlight && !now.Before(entry.expiresAt) {
			s.removeEntryLocked(entry)
		}
		el = prev
	}
}

func (s *clientMsgDedupStore) evictOverflowLocked(targetMax int, protect *clientMsgDedupEntry) {
	if s.maxEntries <= 0 || targetMax < 0 || len(s.entries) <= targetMax {
		return
	}
	for el := s.lru.Back(); el != nil && len(s.entries) > targetMax; {
		prev := el.Prev()
		entry, _ := el.Value.(*clientMsgDedupEntry)
		if entry != nil && entry != protect && entry.state != clientMsgStateInFlight {
			s.removeEntryLocked(entry)
		}
		el = prev
	}
}

func (s *clientMsgDedupStore) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}
