package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxDraftTextBytes       = 64 * 1024
	maxDraftSessions        = 300
	maxDraftPreviewRunes    = 200
)

// ServerSessionDraft represents an unsent composer draft (or an explicit clear tombstone
// with Text == "" and monotonic UpdatedAt > 0) persisted per conversation/tab on the host PC.
type ServerSessionDraft struct {
	Text      string `json:"text"`
	UpdatedAt int64  `json:"updated_at"` // Unix milliseconds (monotonic per session)
}

type agyDraftStore struct {
	mu            sync.Mutex
	path          string
	drafts        map[string]ServerSessionDraft
	rev           uint64
	onListeners   []func(convID string, wtPID uint32)
	undoConsumeFn func(convID string, wtPID uint32, ttl time.Duration) (string, bool)
	undoAppliedFn func(convID string, wtPID uint32, restored ServerSessionDraft)
}

func (s *agyDraftStore) SetVoiceUndoHooks(
	consumeFn func(convID string, wtPID uint32, ttl time.Duration) (string, bool),
	appliedFn func(convID string, wtPID uint32, restored ServerSessionDraft),
) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.undoConsumeFn = consumeFn
	s.undoAppliedFn = appliedFn
	s.mu.Unlock()
}

func (s *agyDraftStore) getVoiceUndoHooks() (
	func(convID string, wtPID uint32, ttl time.Duration) (string, bool),
	func(convID string, wtPID uint32, restored ServerSessionDraft),
) {
	if s == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.undoConsumeFn, s.undoAppliedFn
}

func (s *agyDraftStore) AddOnChangeListener(fn func(convID string, wtPID uint32)) {
	if s == nil || fn == nil {
		return
	}
	s.mu.Lock()
	s.onListeners = append(s.onListeners, fn)
	s.mu.Unlock()
}

func (s *agyDraftStore) notifyChangeListeners(convID string, wtPID uint32) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if len(s.onListeners) == 0 {
		s.mu.Unlock()
		return
	}
	listeners := make([]func(convID string, wtPID uint32), len(s.onListeners))
	copy(listeners, s.onListeners)
	s.mu.Unlock()
	for _, fn := range listeners {
		fn(convID, wtPID)
	}
}

func newAgyDraftStore(path string) *agyDraftStore {
	if strings.TrimSpace(path) == "" {
		path = filepath.Join(stateRootDir(), "agy-drafts.json")
	}
	s := &agyDraftStore{
		path:   path,
		drafts: make(map[string]ServerSessionDraft),
	}
	s.loadLocked()
	return s
}

func truncateDraftPreview(text string, maxRunes int) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || maxRunes <= 0 {
		return ""
	}
	r := []rune(trimmed)
	if len(r) <= maxRunes {
		return trimmed
	}
	return string(r[:maxRunes]) + "…"
}

func (s *agyDraftStore) loadLocked() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var disk struct {
		Drafts map[string]ServerSessionDraft `json:"drafts"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil || disk.Drafts == nil {
		return
	}
	nowMs := time.Now().UnixMilli()
	for k, d := range disk.Drafts {
		if k == "" || len(d.Text) > maxDraftTextBytes {
			continue
		}
		if d.Text == "" && d.UpdatedAt <= 0 {
			continue
		}
		if d.UpdatedAt <= 0 {
			d.UpdatedAt = nowMs
		}
		s.drafts[k] = d
	}
}

func (s *agyDraftStore) persistLocked() {
	for k, d := range s.drafts {
		if d.Text == "" && d.UpdatedAt <= 0 {
			delete(s.drafts, k)
		}
	}
	if len(s.drafts) > maxDraftSessions {
		for len(s.drafts) > maxDraftSessions {
			var oldestKey string
			var oldestTS int64
			for k, d := range s.drafts {
				if oldestKey == "" || d.UpdatedAt < oldestTS {
					oldestKey = k
					oldestTS = d.UpdatedAt
				}
			}
			if oldestKey == "" {
				break
			}
			delete(s.drafts, oldestKey)
		}
	}
	disk := struct {
		Drafts map[string]ServerSessionDraft `json:"drafts"`
	}{Drafts: s.drafts}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(s.path, append(raw, '\n'))
}

func (s *agyDraftStore) Revision() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rev
}

// migratePIDToConvLocked moves a blank-tab draft ("pid:<wtPID>") to its canonical "conv:<cid>" key once promoted.
func (s *agyDraftStore) migratePIDToConvLocked(convID string, wtPID uint32) bool {
	if !isValidConvID(convID) || wtPID == 0 {
		return false
	}
	pidKey := "pid:" + strconv.FormatUint(uint64(wtPID), 10)
	pidDraft, hasPID := s.drafts[pidKey]
	if !hasPID {
		return false
	}
	delete(s.drafts, pidKey)
	convKey := "conv:" + strings.TrimSpace(convID)
	cur, hasConv := s.drafts[convKey]
	if pidDraft.Text != "" && (!hasConv || cur.Text == "" || pidDraft.UpdatedAt > cur.UpdatedAt) {
		s.drafts[convKey] = pidDraft
	}
	s.rev++
	s.persistLocked()
	return true
}

// GetReadOnly returns the effective draft for a conversation or live tab purely from RAM
// without triggering migratePIDToConvLocked, map mutation, or disk persistence.
func (s *agyDraftStore) GetReadOnly(convID string, wtPID uint32) ServerSessionDraft {
	if s == nil {
		return ServerSessionDraft{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if isValidConvID(convID) && wtPID > 0 {
		convKey := "conv:" + strings.TrimSpace(convID)
		pidKey := "pid:" + strconv.FormatUint(uint64(wtPID), 10)
		convDraft, hasConv := s.drafts[convKey]
		pidDraft, hasPID := s.drafts[pidKey]
		if hasPID && pidDraft.Text != "" && (!hasConv || convDraft.Text == "" || pidDraft.UpdatedAt > convDraft.UpdatedAt) {
			return pidDraft
		}
		if hasConv {
			return convDraft
		}
		if hasPID {
			return pidDraft
		}
		return ServerSessionDraft{}
	}
	if key := queueSessionKey(convID, wtPID); key != "" {
		if d, ok := s.drafts[key]; ok {
			return d
		}
	}
	return ServerSessionDraft{}
}

// HasNonEmpty checks purely in RAM (zero mutation, zero disk writes) whether a non-empty draft exists.
func (s *agyDraftStore) HasNonEmpty(convID string, wtPID uint32) bool {
	return strings.TrimSpace(s.GetReadOnly(convID, wtPID).Text) != ""
}

// SnapshotNonEmpty returns a copy of all non-empty drafts purely from RAM with zero disk I/O.
func (s *agyDraftStore) SnapshotNonEmpty() map[string]ServerSessionDraft {
	out := make(map[string]ServerSessionDraft)
	if s == nil {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, d := range s.drafts {
		if strings.TrimSpace(d.Text) != "" {
			out[k] = d
		}
	}
	return out
}

// Get returns the persisted draft (or clear tombstone with UpdatedAt > 0) for a conversation
// or live blank tab, migrating pid->conv automatically when both are supplied.
func (s *agyDraftStore) Get(convID string, wtPID uint32) ServerSessionDraft {
	s.mu.Lock()
	defer s.mu.Unlock()
	if isValidConvID(convID) && wtPID > 0 {
		s.migratePIDToConvLocked(convID, wtPID)
	}
	if key := queueSessionKey(convID, wtPID); key != "" {
		if d, ok := s.drafts[key]; ok {
			return d
		}
	}
	return ServerSessionDraft{}
}

// Set saves or clears (when text == "") the draft for a conversation or live tab.
// Clearing writes a persistent tombstone ({Text: "", UpdatedAt: ts}) so other connected
// or reopening devices reliably clear stale local copies without resurrecting deleted text.
// Returns (draft, changed, err).
func (s *agyDraftStore) Set(convID string, wtPID uint32, text string) (ServerSessionDraft, bool, error) {
	if len(text) > maxDraftTextBytes {
		return ServerSessionDraft{}, false, fmt.Errorf("草稿内容超过 %d KB 上限", maxDraftTextBytes/1024)
	}
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return ServerSessionDraft{}, false, fmt.Errorf("缺少目标会话或终端标签")
	}

	s.mu.Lock()

	cur, hasCur := s.drafts[key]
	var pidKey string
	var pidDraft ServerSessionDraft
	var hasPID bool
	if isValidConvID(convID) && wtPID > 0 {
		pidKey = "pid:" + strconv.FormatUint(uint64(wtPID), 10)
		pidDraft, hasPID = s.drafts[pidKey]
	}

	// No-op clear when nothing is stored or already cleared (avoid disk write and WS churn).
	if text == "" && !hasPID && (!hasCur || cur.Text == "") {
		s.mu.Unlock()
		return cur, false, nil
	}
	if text != "" && !hasPID && hasCur && cur.Text == text {
		s.mu.Unlock()
		return cur, false, nil
	}

	ts := time.Now().UnixMilli()
	if hasCur && cur.UpdatedAt >= ts {
		ts = cur.UpdatedAt + 1
	}
	if hasPID {
		if pidDraft.UpdatedAt >= ts {
			ts = pidDraft.UpdatedAt + 1
		}
		delete(s.drafts, pidKey)
	}

	out := ServerSessionDraft{
		Text:      text,
		UpdatedAt: ts,
	}
	s.drafts[key] = out
	s.rev++
	s.persistLocked()
	s.mu.Unlock()
	s.notifyChangeListeners(convID, wtPID)
	return out, true, nil
}

// ClearByPID removes any blank-tab draft associated with wtPID (e.g. after /clear or /new).
func (s *agyDraftStore) ClearByPID(wtPID uint32) {
	if wtPID == 0 {
		return
	}
	pidKey := "pid:" + strconv.FormatUint(uint64(wtPID), 10)
	s.mu.Lock()
	cur, ok := s.drafts[pidKey]
	if !ok || cur.Text == "" {
		s.mu.Unlock()
		return
	}
	ts := time.Now().UnixMilli()
	if cur.UpdatedAt >= ts {
		ts = cur.UpdatedAt + 1
	}
	s.drafts[pidKey] = ServerSessionDraft{Text: "", UpdatedAt: ts}
	s.rev++
	s.persistLocked()
	s.mu.Unlock()
	s.notifyChangeListeners("", wtPID)
}

// resolveDraftTarget validates reqConvID and avoids pairing a stale reqPID from a
// switched or /clear'd terminal tab with an older conversation_id.
func resolveDraftTarget(
	mgr *agyManager,
	reqConvID string,
	reqPID uint32,
	getCachedTitle func(uint32) string,
) (string, uint32, error) {
	cid := strings.TrimSpace(reqConvID)
	if cid != "" && !isValidConvID(cid) {
		return "", 0, fmt.Errorf("无效的 conversation_id")
	}
	if isValidConvID(cid) {
		resolvedCID, bpid, _ := mgr.resolveBindingFast(cid, int(reqPID), getCachedTitle)
		if bpid != 0 && resolvedCID == cid {
			return cid, bpid, nil
		}
		if reqPID != 0 {
			altCID, altPID, _ := mgr.resolveBindingFast(cid, 0, getCachedTitle)
			if altPID != 0 && altCID == cid {
				return cid, altPID, nil
			}
		}
		// Never return stale reqPID if the tab switched conversations or was /clear'd.
		return cid, 0, nil
	}
	if reqPID > 0 {
		resolvedCID, bpid, _ := mgr.resolveBindingFast("", int(reqPID), getCachedTitle)
		if isValidConvID(resolvedCID) {
			return resolvedCID, bpid, nil
		}
		if bpid > 0 {
			return "", bpid, nil
		}
		return "", reqPID, nil
	}
	return "", 0, fmt.Errorf("缺少目标会话或终端标签")
}

func registerAgyDraftRoutes(
	mux *http.ServeMux,
	mgr *agyManager,
	drafts *agyDraftStore,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	getCachedTitle func(uint32) string,
) {
	mux.HandleFunc("/api/agy/draft", func(w http.ResponseWriter, r *http.Request) {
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
			cid, bpid, err := resolveDraftTarget(mgr, convID, reqPID, getCachedTitle)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			d := drafts.Get(cid, bpid)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":               true,
				"conversation_id":  cid,
				"bound_pid":        bpid,
				"draft_text":       d.Text,
				"draft_updated_at": d.UpdatedAt,
			})

		case http.MethodPost, http.MethodPut:
			r.Body = http.MaxBytesReader(w, r.Body, 128*1024)
			var req struct {
				PID            uint32 `json:"pid"`
				ConversationID string `json:"conversation_id"`
				Text           string `json:"text"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
			cid, bpid, err := resolveDraftTarget(mgr, req.ConversationID, req.PID, getCachedTitle)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			d, changed, err := drafts.Set(cid, bpid, req.Text)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if changed {
				mgr.notify()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":               true,
				"conversation_id":  cid,
				"bound_pid":        bpid,
				"draft_text":       d.Text,
				"draft_updated_at": d.UpdatedAt,
			})

		case http.MethodDelete:
			r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
			var req struct {
				PID            uint32 `json:"pid"`
				ConversationID string `json:"conversation_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.ConversationID == "" {
				req.ConversationID = strings.TrimSpace(r.URL.Query().Get("conversation_id"))
			}
			if req.PID == 0 {
				if p, err := strconv.Atoi(r.URL.Query().Get("pid")); err == nil && p > 0 {
					req.PID = uint32(p)
				}
			}
			cid, bpid, err := resolveDraftTarget(mgr, req.ConversationID, req.PID, getCachedTitle)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			d, changed, err := drafts.Set(cid, bpid, "")
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if changed {
				mgr.notify()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":               true,
				"conversation_id":  cid,
				"bound_pid":        bpid,
				"draft_text":       "",
				"draft_updated_at": d.UpdatedAt,
			})

		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})

	// Single-step undo for the most recent voice/composer draft replacement/revision (10m TTL).
	mux.HandleFunc("/api/agy/draft/undo", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		var req struct {
			PID            uint32 `json:"pid"`
			ConversationID string `json:"conversation_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  "invalid_json",
				"error": "invalid json",
			})
			return
		}
		cid, bpid, err := resolveDraftTarget(mgr, req.ConversationID, req.PID, getCachedTitle)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  "invalid_target",
				"error": err.Error(),
			})
			return
		}
		consumeFn, appliedFn := drafts.getVoiceUndoHooks()
		if consumeFn == nil {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  "no_undo_snapshot",
				"error": "没有可撤销的近期草稿快照",
			})
			return
		}
		prevText, ok := consumeFn(cid, bpid, 10*time.Minute)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  "no_undo_snapshot",
				"error": "没有可撤销的近期草稿快照",
			})
			return
		}
		d, changed, err := drafts.Set(cid, bpid, prevText)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  "draft_save_failed",
				"error": err.Error(),
			})
			return
		}
		if changed && mgr != nil {
			mgr.notify()
		}
		if appliedFn != nil {
			appliedFn(cid, bpid, d)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":               true,
			"conversation_id":  cid,
			"bound_pid":        bpid,
			"draft_text":       d.Text,
			"draft_chars":      utf8.RuneCountInString(strings.TrimSpace(d.Text)),
			"draft_updated_at": d.UpdatedAt,
		})
	})
}
