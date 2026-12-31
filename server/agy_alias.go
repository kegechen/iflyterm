package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxAliasSessions       = 300
	maxAliasRunes          = 16
	maxInlineAliasMappings = 6

	aliasErrCodeInvalid  = "invalid_alias"
	aliasErrCodeConflict = "alias_conflict"
	aliasMappingPrefix   = "[iFlyTerm 别名映射:"
)

var aliasReservedWords = map[string]bool{
	"all":      true,
	"self":     true,
	"here":     true,
	"everyone": true,
	"list":     true,
	"set":      true,
	"show":     true,
	"get":      true,
	"clear":    true,
}

// SessionAliasRecord stores a unique human-readable alias bound to a conversation or live tab.
type SessionAliasRecord struct {
	Alias     string `json:"alias"`
	NormAlias string `json:"norm_alias"`
	UpdatedAt int64  `json:"updated_at"`
}

type aliasInvalidError struct {
	Message string
}

func (e *aliasInvalidError) Error() string {
	if e == nil {
		return "无效别名"
	}
	return e.Message
}

type aliasConflictError struct {
	Alias        string
	OwnerConvID  string
	OwnerShortID string
	OwnerPID     uint32
	OwnerTitle   string
	OwnerActive  bool
}

func (e *aliasConflictError) Error() string {
	if e == nil {
		return "别名已被其他活跃会话占用"
	}
	ownerRef := e.OwnerShortID
	if ownerRef == "" && e.OwnerPID > 0 {
		ownerRef = fmt.Sprintf("pid:%d", e.OwnerPID)
	}
	if ownerRef != "" {
		return fmt.Sprintf("别名 @%s 已被活跃会话 %s 占用，请换名或强制迁移", e.Alias, ownerRef)
	}
	return fmt.Sprintf("别名 @%s 已被另一活跃会话占用，请换名或强制迁移", e.Alias)
}

type aliasActiveOwner struct {
	ConvID string
	WTPID  uint32
	Title  string
}

type sessionAliasTarget struct {
	Alias    string
	ConvID   string
	WTPID    uint32
	BlankTab bool
}

type agyAliasStore struct {
	mu        sync.Mutex
	path      string
	byKey     map[string]SessionAliasRecord
	keyByNorm map[string]string
}

func newAgyAliasStore(path string) *agyAliasStore {
	if strings.TrimSpace(path) == "" {
		path = filepath.Join(stateRootDir(), "agy-aliases.json")
	}
	s := &agyAliasStore{
		path:      path,
		byKey:     make(map[string]SessionAliasRecord),
		keyByNorm: make(map[string]string),
	}
	s.loadLocked()
	return s
}

func normalizeAndValidateSessionAlias(raw string) (string, string, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimLeft(s, "@#")
	if s == "" {
		return "", "", &aliasInvalidError{Message: "别名不能为空"}
	}
	n := utf8.RuneCountInString(s)
	if n > maxAliasRunes {
		return "", "", &aliasInvalidError{Message: fmt.Sprintf("别名长度不能超过 %d 个字符", maxAliasRunes)}
	}
	if strings.HasPrefix(s, "-") {
		return "", "", &aliasInvalidError{Message: "别名不能以连字符(-)开头（避免与命令行参数冲突）"}
	}
	allDigits := true
	allASCIIHex := true
	hasAlphaNum := false
	for _, r := range s {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-') {
			return "", "", &aliasInvalidError{Message: "别名仅支持中英文、数字、下划线(_)和连字符(-)，不能包含空白或特殊符号"}
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			hasAlphaNum = true
		}
		if !unicode.IsDigit(r) {
			allDigits = false
		}
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			allASCIIHex = false
		}
	}
	if !hasAlphaNum {
		return "", "", &aliasInvalidError{Message: "别名至少需要包含 1 个字母或数字"}
	}
	if allDigits {
		return "", "", &aliasInvalidError{Message: "别名不能为纯数字（避免与终端 PID 冲突）"}
	}
	if n == 4 && allASCIIHex {
		return "", "", &aliasInvalidError{Message: "别名不能为 4 位纯十六进制字符（避免与会话短码冲突）"}
	}
	norm := strings.ToLower(s)
	if aliasReservedWords[norm] {
		return "", "", &aliasInvalidError{Message: fmt.Sprintf("别名 %q 为系统保留词，请换一个名称", s)}
	}
	return s, norm, nil
}

func aliasShortCode(convID string) string {
	code := peerShortCode(convID)
	if code == "" {
		return ""
	}
	return "#" + code
}

func ownerRefFromAliasKey(key, convID string, pid uint32) string {
	if isValidConvID(convID) {
		if code := aliasShortCode(convID); code != "" {
			return code
		}
	}
	if strings.HasPrefix(key, "conv:") {
		if code := aliasShortCode(strings.TrimPrefix(key, "conv:")); code != "" {
			return code
		}
	}
	if pid > 0 {
		return fmt.Sprintf("pid:%d", pid)
	}
	if strings.HasPrefix(key, "pid:") {
		return key
	}
	return ""
}

func (s *agyAliasStore) putLocked(key string, rec SessionAliasRecord) {
	if prev, ok := s.byKey[key]; ok {
		if s.keyByNorm[prev.NormAlias] == key {
			delete(s.keyByNorm, prev.NormAlias)
		}
	}
	if prevOwner, ok := s.keyByNorm[rec.NormAlias]; ok && prevOwner != key {
		delete(s.byKey, prevOwner)
	}
	s.byKey[key] = rec
	s.keyByNorm[rec.NormAlias] = key
}

func (s *agyAliasStore) deleteKeyLocked(key string) bool {
	prev, ok := s.byKey[key]
	if !ok {
		return false
	}
	delete(s.byKey, key)
	if s.keyByNorm[prev.NormAlias] == key {
		delete(s.keyByNorm, prev.NormAlias)
	}
	return true
}

func (s *agyAliasStore) loadLocked() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var disk struct {
		Aliases map[string]SessionAliasRecord `json:"aliases"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil || disk.Aliases == nil {
		return
	}
	nowMs := time.Now().UnixMilli()
	type entry struct {
		key string
		rec SessionAliasRecord
	}
	entries := make([]entry, 0, len(disk.Aliases))
	for k, rec := range disk.Aliases {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		alias, norm, verr := normalizeAndValidateSessionAlias(rec.Alias)
		if verr != nil {
			continue
		}
		rec.Alias = alias
		rec.NormAlias = norm
		if rec.UpdatedAt <= 0 {
			rec.UpdatedAt = nowMs
		}
		entries = append(entries, entry{key: k, rec: rec})
	}
	// Apply older entries first so newer records win if disk had duplicate norm aliases.
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].rec.UpdatedAt != entries[j].rec.UpdatedAt {
			return entries[i].rec.UpdatedAt < entries[j].rec.UpdatedAt
		}
		return entries[i].key < entries[j].key
	})
	for _, e := range entries {
		s.putLocked(e.key, e.rec)
	}
}

func (s *agyAliasStore) persistLocked() {
	if len(s.byKey) > maxAliasSessions {
		for len(s.byKey) > maxAliasSessions {
			var oldestKey string
			var oldestTS int64
			for k, rec := range s.byKey {
				if oldestKey == "" || rec.UpdatedAt < oldestTS {
					oldestKey = k
					oldestTS = rec.UpdatedAt
				}
			}
			if oldestKey == "" {
				break
			}
			s.deleteKeyLocked(oldestKey)
		}
	}
	disk := struct {
		Aliases map[string]SessionAliasRecord `json:"aliases"`
	}{Aliases: s.byKey}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(s.path, append(raw, '\n'))
}

// migratePIDToConvLocked moves a blank-tab or post-/clear alias (`pid:<wtPID>`) onto its bound `conv:<cid>`.
func (s *agyAliasStore) migratePIDToConvLocked(convID string, wtPID uint32) bool {
	if !isValidConvID(convID) || wtPID == 0 {
		return false
	}
	pidKey := queueSessionKey("", wtPID)
	convKey := queueSessionKey(convID, 0)
	if pidKey == "" || convKey == "" {
		return false
	}
	pRec, hasPID := s.byKey[pidKey]
	if !hasPID {
		return false
	}
	cRec, hasConv := s.byKey[convKey]
	s.deleteKeyLocked(pidKey)
	if !hasConv || pRec.UpdatedAt > cRec.UpdatedAt {
		s.putLocked(convKey, pRec)
	}
	return true
}

func (s *agyAliasStore) MigratePIDToConv(convID string, wtPID uint32) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.migratePIDToConvLocked(convID, wtPID) {
		s.persistLocked()
	}
}

// MoveOnClear moves an existing conversation alias back onto `pid:<wtPID>` so /clear keeps the
// terminal's alias without duplicating unique alias entries on the archived conversation.
func (s *agyAliasStore) MoveOnClear(prevConvID string, wtPID uint32) {
	if s == nil || wtPID == 0 {
		return
	}
	pidKey := queueSessionKey("", wtPID)
	if pidKey == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !isValidConvID(prevConvID) {
		return
	}
	convKey := queueSessionKey(prevConvID, 0)
	rec, ok := s.byKey[convKey]
	if !ok {
		return
	}
	s.deleteKeyLocked(convKey)
	rec.UpdatedAt = time.Now().UnixMilli()
	s.putLocked(pidKey, rec)
	s.persistLocked()
}

// MoveToConvIfUnset moves an alias from an older main conversation onto a freshly started
// post-/clear conversation on the same terminal without overwriting a resumed session's own alias.
func (s *agyAliasStore) MoveToConvIfUnset(fromConvID, toConvID string, wtPID uint32) {
	if s == nil || !isValidConvID(fromConvID) || !isValidConvID(toConvID) || fromConvID == toConvID {
		return
	}
	fromKey := queueSessionKey(fromConvID, 0)
	toKey := queueSessionKey(toConvID, 0)
	if fromKey == "" || toKey == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byKey[toKey]; exists {
		return
	}
	rec, ok := s.byKey[fromKey]
	if !ok {
		return
	}
	s.deleteKeyLocked(fromKey)
	if wtPID > 0 {
		if pidKey := queueSessionKey("", wtPID); pidKey != "" {
			if pRec, hasPID := s.byKey[pidKey]; hasPID && pRec.NormAlias == rec.NormAlias {
				s.deleteKeyLocked(pidKey)
			}
		}
	}
	rec.UpdatedAt = time.Now().UnixMilli()
	s.putLocked(toKey, rec)
	s.persistLocked()
}

func (s *agyAliasStore) Get(convID string, wtPID uint32) string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if isValidConvID(convID) && wtPID > 0 {
		if s.migratePIDToConvLocked(convID, wtPID) {
			s.persistLocked()
		}
	}
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return ""
	}
	if rec, ok := s.byKey[key]; ok {
		return rec.Alias
	}
	if isValidConvID(convID) && wtPID > 0 {
		if rec, ok := s.byKey[queueSessionKey("", wtPID)]; ok {
			return rec.Alias
		}
	}
	return ""
}

func findActiveAliasOwnerForKey(ownerKey string, activeOwners []aliasActiveOwner) *aliasActiveOwner {
	for i := range activeOwners {
		ao := &activeOwners[i]
		if isValidConvID(ao.ConvID) && queueSessionKey(ao.ConvID, 0) == ownerKey {
			return ao
		}
		if ao.WTPID > 0 && queueSessionKey("", ao.WTPID) == ownerKey {
			return ao
		}
	}
	return nil
}

// CheckConflict validates rawAlias and checks whether another active online session holds it.
// Used by POST /api/agy/new before spawning a new terminal tab.
func (s *agyAliasStore) CheckConflict(rawAlias string, forceTransfer bool, activeOwners []aliasActiveOwner) (string, *aliasConflictError, error) {
	alias, norm, err := normalizeAndValidateSessionAlias(rawAlias)
	if err != nil {
		return "", nil, err
	}
	if s == nil || forceTransfer {
		return alias, nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ownerKey, exists := s.keyByNorm[norm]
	if !exists {
		return alias, nil, nil
	}
	if activeOwner := findActiveAliasOwnerForKey(ownerKey, activeOwners); activeOwner != nil {
		return alias, &aliasConflictError{
			Alias:        alias,
			OwnerConvID:  activeOwner.ConvID,
			OwnerShortID: ownerRefFromAliasKey(ownerKey, activeOwner.ConvID, activeOwner.WTPID),
			OwnerPID:     activeOwner.WTPID,
			OwnerTitle:   activeOwner.Title,
			OwnerActive:  true,
		}, nil
	}
	return alias, nil, nil
}

func (s *agyAliasStore) Set(
	convID string,
	wtPID uint32,
	rawAlias string,
	forceTransfer bool,
	activeOwners []aliasActiveOwner,
) (SessionAliasRecord, string, error) {
	if s == nil {
		return SessionAliasRecord{}, "", errors.New("alias store unavailable")
	}
	alias, norm, err := normalizeAndValidateSessionAlias(rawAlias)
	if err != nil {
		return SessionAliasRecord{}, "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if isValidConvID(convID) && wtPID > 0 {
		s.migratePIDToConvLocked(convID, wtPID)
	}
	targetKey := queueSessionKey(convID, wtPID)
	if targetKey == "" {
		return SessionAliasRecord{}, "", &aliasInvalidError{Message: "conversation_id or pid required"}
	}

	selfKeys := map[string]bool{targetKey: true}
	if wtPID > 0 {
		selfKeys[queueSessionKey("", wtPID)] = true
	}
	for i := range activeOwners {
		ao := &activeOwners[i]
		sameConv := isValidConvID(convID) && ao.ConvID == convID
		samePID := wtPID > 0 && ao.WTPID == wtPID
		if sameConv || samePID {
			if isValidConvID(ao.ConvID) {
				selfKeys[queueSessionKey(ao.ConvID, 0)] = true
			}
			if ao.WTPID > 0 {
				selfKeys[queueSessionKey("", ao.WTPID)] = true
			}
		}
	}

	transferredFrom := ""
	if ownerKey, exists := s.keyByNorm[norm]; exists {
		if selfKeys[ownerKey] {
			if ownerKey != targetKey {
				s.deleteKeyLocked(ownerKey)
			}
		} else if activeOwner := findActiveAliasOwnerForKey(ownerKey, activeOwners); activeOwner != nil {
			ownerShort := ownerRefFromAliasKey(ownerKey, activeOwner.ConvID, activeOwner.WTPID)
			if !forceTransfer {
				return SessionAliasRecord{}, "", &aliasConflictError{
					Alias:        alias,
					OwnerConvID:  activeOwner.ConvID,
					OwnerShortID: ownerShort,
					OwnerPID:     activeOwner.WTPID,
					OwnerTitle:   activeOwner.Title,
					OwnerActive:  true,
				}
			}
			s.deleteKeyLocked(ownerKey)
			transferredFrom = ownerShort
		} else {
			// Owned only by an exited/historical session: silently take over.
			transferredFrom = ownerRefFromAliasKey(ownerKey, "", 0)
			s.deleteKeyLocked(ownerKey)
		}
	}

	rec := SessionAliasRecord{
		Alias:     alias,
		NormAlias: norm,
		UpdatedAt: time.Now().UnixMilli(),
	}
	s.putLocked(targetKey, rec)
	s.persistLocked()
	return rec, transferredFrom, nil
}

func (s *agyAliasStore) Clear(convID string, wtPID uint32) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	if key := queueSessionKey(convID, wtPID); key != "" {
		if s.deleteKeyLocked(key) {
			changed = true
		}
	}
	if isValidConvID(convID) && wtPID > 0 {
		if pk := queueSessionKey("", wtPID); pk != "" {
			if s.deleteKeyLocked(pk) {
				changed = true
			}
		}
	}
	if changed {
		s.persistLocked()
	}
	return changed
}

// PruneDeadPIDs removes orphaned `pid:<wtPID>` aliases whose terminal processes have exited.
// Process liveness probes run outside the store mutex to avoid deadlocks or lock stalls.
func (s *agyAliasStore) PruneDeadPIDs(livePIDs map[uint32]bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	var candidates []uint32
	for k := range s.byKey {
		if !strings.HasPrefix(k, "pid:") {
			continue
		}
		v, err := strconv.ParseUint(strings.TrimPrefix(k, "pid:"), 10, 32)
		if err != nil || v == 0 {
			continue
		}
		pid := uint32(v)
		if !livePIDs[pid] {
			candidates = append(candidates, pid)
		}
	}
	s.mu.Unlock()

	if len(candidates) == 0 {
		return
	}
	var dead []uint32
	for _, pid := range candidates {
		if !isProcessAlive(pid) {
			dead = append(dead, pid)
		}
	}
	if len(dead) == 0 {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, pid := range dead {
		if livePIDs[pid] {
			continue
		}
		if s.deleteKeyLocked(queueSessionKey("", pid)) {
			changed = true
		}
	}
	if changed {
		s.persistLocked()
	}
}

// --- @alias scanning & send-time inline mapping hint ---

func isASCIILetterOrDigit(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

func isAliasMentionDisallowedPrev(r rune) bool {
	return isASCIILetterOrDigit(r) || r == '.' || r == '_' || r == '-' || r == '+' || r == '/' || r == '\\' || r == '@'
}

func isAliasRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'
}

func isASCIIOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func endsWithNonASCII(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	return r != utf8.RuneError && r >= 0x80
}

// extractSessionAliasMentions scans text for `@<alias>` mentions referencing keys in activeNorms.
// It skips email addresses (e.g. foo@bar.com) and file/package paths (e.g. /dir/@app, @scope/pkg),
// and returns deduplicated normalized aliases in appearance order.
func extractSessionAliasMentions(text string, activeNorms map[string]string) []string {
	if strings.TrimSpace(text) == "" || len(activeNorms) == 0 {
		return nil
	}
	// Prepare sorted norm aliases (longest first) for safe CJK/non-ASCII contiguous prefix matching.
	var nonASCIIPrefixKeys []string
	var asciiPrefixKeys []string
	for norm := range activeNorms {
		if norm == "" {
			continue
		}
		if endsWithNonASCII(norm) {
			nonASCIIPrefixKeys = append(nonASCIIPrefixKeys, norm)
		} else {
			asciiPrefixKeys = append(asciiPrefixKeys, norm)
		}
	}
	sort.Slice(nonASCIIPrefixKeys, func(i, j int) bool {
		if len(nonASCIIPrefixKeys[i]) != len(nonASCIIPrefixKeys[j]) {
			return len(nonASCIIPrefixKeys[i]) > len(nonASCIIPrefixKeys[j])
		}
		return nonASCIIPrefixKeys[i] < nonASCIIPrefixKeys[j]
	})
	sort.Slice(asciiPrefixKeys, func(i, j int) bool {
		if len(asciiPrefixKeys[i]) != len(asciiPrefixKeys[j]) {
			return len(asciiPrefixKeys[i]) > len(asciiPrefixKeys[j])
		}
		return asciiPrefixKeys[i] < asciiPrefixKeys[j]
	})

	var out []string
	seen := make(map[string]bool)

	for i := 0; i < len(text); i++ {
		if text[i] != '@' {
			continue
		}
		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:i])
			if isAliasMentionDisallowedPrev(prev) {
				continue
			}
		}
		// Read maximal contiguous alias-character segment following '@'.
		start := i + 1
		end := start
		for end < len(text) {
			r, sz := utf8.DecodeRuneInString(text[end:])
			if r == utf8.RuneError && sz == 1 {
				break
			}
			if !isAliasRune(r) {
				break
			}
			end += sz
		}
		if end == start {
			continue
		}
		seg := text[start:end]
		segLow := strings.ToLower(seg)

		// Check trailing boundary for exact token match: skip domains (@bar.com) and paths (@scope/pkg).
		trailingBlocked := false
		if end < len(text) {
			nextR, sz := utf8.DecodeRuneInString(text[end:])
			if nextR == '/' || nextR == '\\' || nextR == '@' {
				trailingBlocked = true
			} else if nextR == '.' && end+sz < len(text) {
				afterDot, _ := utf8.DecodeRuneInString(text[end+sz:])
				if isASCIILetterOrDigit(afterDot) {
					trailingBlocked = true
				}
			}
		}

		matched := ""
		if !trailingBlocked {
			if _, ok := activeNorms[segLow]; ok {
				matched = segLow
			}
		}
		if matched == "" && !trailingBlocked && !isASCIIOnly(seg) {
			// Allow contiguous CJK phrasing like "请@安卓端看看" without truncating ASCII identifiers.
			for _, k := range nonASCIIPrefixKeys {
				if strings.HasPrefix(segLow, k) {
					matched = k
					break
				}
			}
			if matched == "" {
				for _, k := range asciiPrefixKeys {
					if strings.HasPrefix(segLow, k) && len(segLow) > len(k) {
						nextR, _ := utf8.DecodeRuneInString(segLow[len(k):])
						if nextR >= 0x80 {
							matched = k
							break
						}
					}
				}
			}
		}
		if matched != "" && !seen[matched] {
			seen[matched] = true
			out = append(out, matched)
		}
	}
	return out
}

// CrossHostMention represents a verified `@<host>/<session>` cross-host mention
// whose `<host>` matches a locally paired host handle (or unambiguous 6~8 hex node_id prefix).
type CrossHostMention struct {
	Raw        string
	HostHandle string
	HostFP     string
	SessionRef string
}

// extractCrossHostMentions scans text for `@<host>/<session>` mentions.
// To avoid false positives on npm scoped packages like `@types/node` or `@babel/core`,
// a mention is ONLY recognized when `<host>` resolves against locally paired hosts
// (exact case-insensitive handle match, or unambiguous 6~8 hex node_id prefix).
func extractCrossHostMentions(text string, pairedHosts []PairedHost) []CrossHostMention {
	if strings.TrimSpace(text) == "" || len(pairedHosts) == 0 {
		return nil
	}
	active := make([]PairedHost, 0, len(pairedHosts))
	byHandle := make(map[string]PairedHost, len(pairedHosts))
	for _, h := range pairedHosts {
		if h.Revoked {
			continue
		}
		active = append(active, h)
		if h.Handle != "" {
			byHandle[strings.ToLower(strings.TrimSpace(h.Handle))] = h
		}
	}
	if len(active) == 0 {
		return nil
	}

	resolveHostToken := func(tok string) (PairedHost, bool) {
		low := strings.ToLower(strings.TrimSpace(tok))
		if low == "" {
			return PairedHost{}, false
		}
		if h, ok := byHandle[low]; ok {
			return h, true
		}
		if len(low) >= 6 && len(low) <= 8 && isHexLower(low) {
			var matched []PairedHost
			for _, h := range active {
				if strings.HasPrefix(strings.ToLower(h.NodeID), low) {
					matched = append(matched, h)
				}
			}
			if len(matched) == 1 {
				return matched[0], true
			}
		}
		return PairedHost{}, false
	}

	var out []CrossHostMention
	seen := make(map[string]bool)
	for i := 0; i < len(text); i++ {
		if text[i] != '@' {
			continue
		}
		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:i])
			if isAliasMentionDisallowedPrev(prev) {
				continue
			}
		}
		// Read host segment before '/'.
		hStart := i + 1
		hEnd := hStart
		for hEnd < len(text) {
			r, sz := utf8.DecodeRuneInString(text[hEnd:])
			if r == utf8.RuneError && sz == 1 {
				break
			}
			if !isAliasRune(r) {
				break
			}
			hEnd += sz
		}
		if hEnd == hStart || hEnd >= len(text) || text[hEnd] != '/' {
			continue
		}
		hostTok := text[hStart:hEnd]
		host, ok := resolveHostToken(hostTok)
		if !ok {
			continue
		}
		// Read session segment after '/' (supports alias, #short, pid).
		sStart := hEnd + 1
		sEnd := sStart
		if sEnd < len(text) && text[sEnd] == '#' {
			sEnd++
		}
		for sEnd < len(text) {
			r, sz := utf8.DecodeRuneInString(text[sEnd:])
			if r == utf8.RuneError && sz == 1 {
				break
			}
			if !isAliasRune(r) {
				break
			}
			sEnd += sz
		}
		sessTok := strings.TrimSpace(text[sStart:sEnd])
		if sessTok == "" || sessTok == "#" {
			continue
		}
		key := strings.ToLower(host.HostFP + "/" + sessTok)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, CrossHostMention{
			Raw:        text[i:sEnd],
			HostHandle: host.Handle,
			HostFP:     host.HostFP,
			SessionRef: sessTok,
		})
	}
	return out
}

func isHexLower(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// appendSessionAliasMappingHint resolves `@alias` mentions in outgoing user text against active
// sessions and appends a single compact mapping line at the end for the receiving Agent.
func appendSessionAliasMappingHint(text string, targets []sessionAliasTarget) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || strings.HasPrefix(trimmed, "/") || len(targets) == 0 {
		return text
	}
	if strings.Contains(text, aliasMappingPrefix) {
		return text
	}
	byNorm := make(map[string]sessionAliasTarget, len(targets))
	normKeys := make(map[string]string, len(targets))
	for _, t := range targets {
		al := strings.TrimSpace(t.Alias)
		if al == "" {
			continue
		}
		norm := strings.ToLower(al)
		if _, dup := byNorm[norm]; dup {
			continue
		}
		byNorm[norm] = t
		normKeys[norm] = norm
	}
	if len(byNorm) == 0 {
		return text
	}
	matchedNorms := extractSessionAliasMentions(text, normKeys)
	if len(matchedNorms) == 0 {
		return text
	}
	if len(matchedNorms) > maxInlineAliasMappings {
		matchedNorms = matchedNorms[:maxInlineAliasMappings]
	}
	parts := make([]string, 0, len(matchedNorms))
	for _, norm := range matchedNorms {
		t := byNorm[norm]
		short := aliasShortCode(t.ConvID)
		hasRealPID := t.WTPID > 0 && !isAStudioVirtualPID(t.WTPID)
		switch {
		case hasRealPID && short != "":
			parts = append(parts, fmt.Sprintf("@%s => %s (wt_pid=%d)", t.Alias, short, t.WTPID))
		case hasRealPID && t.BlankTab:
			parts = append(parts, fmt.Sprintf("@%s => wt_pid=%d (待首轮对话)", t.Alias, t.WTPID))
		case hasRealPID:
			parts = append(parts, fmt.Sprintf("@%s => wt_pid=%d", t.Alias, t.WTPID))
		case short != "":
			parts = append(parts, fmt.Sprintf("@%s => %s", t.Alias, short))
		}
	}
	if len(parts) == 0 {
		return text
	}
	suffix := "\n" + aliasMappingPrefix + " " + strings.Join(parts, "; ") + "]"
	if len(text)+len(suffix) > maxDirectPromptBytes {
		return text
	}
	return text + suffix
}

// --- agyManager active snapshot helpers for alias resolution & conflict checking ---

func (m *agyManager) activeAliasOwners(getCachedTitle func(uint32) string) []aliasActiveOwner {
	if m == nil {
		return nil
	}
	tabs := m.listLiveTabsLightweight(getCachedTitle)
	out := make([]aliasActiveOwner, 0, len(tabs))
	for _, t := range tabs {
		if t.WTPID == 0 && !isValidConvID(t.ConversationID) {
			continue
		}
		out = append(out, aliasActiveOwner{
			ConvID: t.ConversationID,
			WTPID:  t.WTPID,
			Title:  t.Title,
		})
	}
	return out
}

var resolveActiveAliasTargetsFn = func(m *agyManager, getCachedTitle func(uint32) string) []sessionAliasTarget {
	return m.activeAliasTargets(getCachedTitle)
}

func (m *agyManager) activeAliasTargets(getCachedTitle func(uint32) string) []sessionAliasTarget {
	if m == nil {
		return nil
	}
	tabs := m.listLiveTabsLightweight(getCachedTitle)
	for i := range tabs {
		if m.aliases != nil {
			tabs[i].Alias = m.aliases.Get(tabs[i].ConversationID, tabs[i].WTPID)
		}
	}
	assignBlankTabMentionLabels(tabs)
	out := make([]sessionAliasTarget, 0, len(tabs))
	for _, t := range tabs {
		if !t.HasAgy && !isValidConvID(t.ConversationID) {
			continue
		}
		isBlankAgent := t.HasAgy && !isValidConvID(t.ConversationID) && t.WTPID > 0 && !isAStudioVirtualPID(t.WTPID)
		if al := strings.TrimSpace(t.Alias); al != "" {
			out = append(out, sessionAliasTarget{
				Alias:    al,
				ConvID:   t.ConversationID,
				WTPID:    t.WTPID,
				BlankTab: isBlankAgent,
			})
			continue
		}
		if isBlankAgent && strings.TrimSpace(t.MentionLabel) != "" {
			out = append(out, sessionAliasTarget{
				Alias:    strings.TrimSpace(t.MentionLabel),
				ConvID:   "",
				WTPID:    t.WTPID,
				BlankTab: true,
			})
		}
	}
	return out
}

// --- Title-derived mention labels for blank live Agent tabs (before first message) ---

const liveAgentCacheTTL = 2 * time.Second

func (m *agyManager) updateLiveAgentCache(liveSessions []liveSession, agentByWT map[uint32]detectedAgentProc) {
	if m == nil {
		return
	}
	copied := make(map[uint32]detectedAgentProc, len(agentByWT))
	for k, v := range agentByWT {
		copied[k] = v
	}
	seen := make(map[uint32]bool, len(liveSessions))
	for _, ls := range liveSessions {
		seen[ls.Info.PID] = true
	}
	m.mu.Lock()
	m.liveAgentByWT = copied
	m.liveAgentSeenPIDs = seen
	m.liveAgentAt = time.Now()
	m.mu.Unlock()
}

func (m *agyManager) detectLiveAgentsFast(liveSessions []liveSession, bindings map[uint32]agyBinding) map[uint32]detectedAgentProc {
	if m == nil || len(liveSessions) == 0 {
		return nil
	}
	m.mu.RLock()
	fresh := !m.liveAgentAt.IsZero() && time.Since(m.liveAgentAt) < liveAgentCacheTTL
	if fresh {
		for _, ls := range liveSessions {
			if !m.liveAgentSeenPIDs[ls.Info.PID] {
				fresh = false
				break
			}
		}
	}
	if fresh {
		copied := make(map[uint32]detectedAgentProc, len(m.liveAgentByWT))
		for k, v := range m.liveAgentByWT {
			copied[k] = v
		}
		m.mu.RUnlock()
		return copied
	}
	m.mu.RUnlock()

	preferred := make(map[uint32]uint32, len(bindings))
	for pid, b := range bindings {
		if b.AgentPID != 0 {
			preferred[pid] = b.AgentPID
		}
	}
	detected := m.mapAgentPIDsToWT(liveSessions, preferred)
	m.updateLiveAgentCache(liveSessions, detected)
	return detected
}

func stripLeadingSpinnerRunes(s string) string {
	s = strings.TrimSpace(s)
	for len(s) > 0 {
		r, sz := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && sz == 1 {
			break
		}
		if strings.ContainsRune("⟳↻⏳🔄⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⠁⠂⠐⠈⠠⠄◐◓◑◒✶✻✽✢", r) {
			s = strings.TrimSpace(s[sz:])
			continue
		}
		break
	}
	return s
}

func isGenericBlankTabTitle(title string) bool {
	if isGenericShellTitle(title) {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(title))
	for _, pref := range []string{"administrator:", "管理员:"} {
		if strings.HasPrefix(low, pref) {
			low = strings.TrimSpace(low[len(pref):])
			if isGenericShellTitle(low) {
				return true
			}
		}
	}
	low = strings.TrimSuffix(low, ".exe")
	switch low {
	case "", "command prompt", "wt", "windows terminal", "mintty", "terminal":
		return true
	}
	return false
}

func pathBaseDisplayName(p string) string {
	clean := strings.TrimRight(strings.TrimSpace(p), `/\`)
	if clean == "" {
		return ""
	}
	idx := strings.LastIndexAny(clean, `/\`)
	if idx >= 0 && idx+1 < len(clean) {
		return clean[idx+1:]
	}
	return clean
}

func looksLikeFilesystemPath(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) >= 3 && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return true
	}
	return strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~/") || strings.Contains(s, "\\")
}

func providerFallbackMentionName(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "agy", "antigravity", "agy-desktop":
		return "AGY"
	case "claude":
		return "Claude"
	case "codex":
		return "Codex"
	case "pi":
		return "Pi"
	case "astudio":
		return "AStudio"
	default:
		return "新会话"
	}
}

func sanitizeMentionLabelFromRaw(raw string) string {
	s := stripLeadingSpinnerRunes(raw)
	if s == "" {
		return ""
	}
	if looksLikeFilesystemPath(s) {
		s = pathBaseDisplayName(s)
	}
	var out []rune
	pendingSep := false
	lastASCII := false
	for _, r := range s {
		if isAliasRune(r) {
			if pendingSep && len(out) > 0 && lastASCII && r < 0x80 && out[len(out)-1] != '-' && out[len(out)-1] != '_' {
				if len(out)+2 > maxAliasRunes {
					break
				}
				out = append(out, '-')
			} else if len(out) >= maxAliasRunes {
				break
			}
			out = append(out, r)
			pendingSep = false
			lastASCII = r < 0x80
			if len(out) >= maxAliasRunes {
				break
			}
			continue
		}
		if len(out) > 0 {
			pendingSep = true
		}
	}
	res := strings.Trim(string(out), "-_")
	valid, _, err := normalizeAndValidateSessionAlias(res)
	if err != nil {
		return ""
	}
	return valid
}

func deriveBlankTabMentionBase(tab AgyTabSummary) string {
	title := stripLeadingSpinnerRunes(tab.Title)
	if !isGenericBlankTabTitle(title) {
		if cand := sanitizeMentionLabelFromRaw(title); cand != "" {
			return cand
		}
	}
	if cwdBase := pathBaseDisplayName(tab.Cwd); cwdBase != "" {
		if cand := sanitizeMentionLabelFromRaw(cwdBase); cand != "" {
			return cand
		}
	}
	return providerFallbackMentionName(tab.Provider)
}

func truncateRunesWithSuffix(base, suffix string, maxTotal int) string {
	sRunes := []rune(suffix)
	bRunes := []rune(base)
	keep := maxTotal - len(sRunes)
	if keep <= 0 {
		return suffix
	}
	if len(bRunes) > keep {
		bRunes = bRunes[:keep]
	}
	return strings.TrimRight(string(bRunes), "-_") + suffix
}

// assignBlankTabMentionLabels assigns deterministic, collision-free, human-readable mention labels
// derived from each blank Agent tab's list display title (falling back to cwd folder / provider name)
// so brand-new unprompted Agent tabs can be @-mentioned naturally without exposing raw PIDs.
func assignBlankTabMentionLabels(tabs []AgyTabSummary) {
	if len(tabs) == 0 {
		return
	}
	usedNorms := make(map[string]bool, len(tabs))
	blankIdxs := make([]int, 0)
	for i := range tabs {
		tabs[i].MentionLabel = ""
		if !tabs[i].HasAgy && !isValidConvID(tabs[i].ConversationID) {
			continue
		}
		if al := strings.TrimSpace(tabs[i].Alias); al != "" {
			usedNorms[strings.ToLower(al)] = true
		}
		if tabs[i].HasAgy && !isValidConvID(tabs[i].ConversationID) &&
			strings.TrimSpace(tabs[i].Alias) == "" &&
			tabs[i].WTPID > 0 && !isAStudioVirtualPID(tabs[i].WTPID) {
			blankIdxs = append(blankIdxs, i)
		}
	}
	if len(blankIdxs) == 0 {
		return
	}
	sort.Slice(blankIdxs, func(i, j int) bool {
		return tabs[blankIdxs[i]].WTPID < tabs[blankIdxs[j]].WTPID
	})
	for _, idx := range blankIdxs {
		base := deriveBlankTabMentionBase(tabs[idx])
		cand := base
		if usedNorms[strings.ToLower(cand)] {
			resolved := false
			for n := 2; n <= 99; n++ {
				tryCand := truncateRunesWithSuffix(base, fmt.Sprintf("-%d", n), maxAliasRunes)
				if valid, norm, err := normalizeAndValidateSessionAlias(tryCand); err == nil && !usedNorms[norm] {
					cand = valid
					resolved = true
					break
				}
			}
			if !resolved {
				fb := providerFallbackMentionName(tabs[idx].Provider)
				for n := 2; n <= 999; n++ {
					tryCand := truncateRunesWithSuffix(fb, fmt.Sprintf("-%d", n), maxAliasRunes)
					if valid, norm, err := normalizeAndValidateSessionAlias(tryCand); err == nil && !usedNorms[norm] {
						cand = valid
						break
					}
				}
			}
		}
		tabs[idx].MentionLabel = cand
		usedNorms[strings.ToLower(cand)] = true
	}
}

// --- HTTP Handler: POST /api/agy/alias ---

func writeAliasErrorHTTP(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	var conflictErr *aliasConflictError
	if errors.As(err, &conflictErr) {
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             false,
			"code":           aliasErrCodeConflict,
			"error":          conflictErr.Error(),
			"owner_conv_id":  conflictErr.OwnerConvID,
			"owner_short_id": conflictErr.OwnerShortID,
			"owner_pid":      conflictErr.OwnerPID,
			"owner_title":    conflictErr.OwnerTitle,
			"owner_active":   conflictErr.OwnerActive,
		})
		return
	}
	var invalidErr *aliasInvalidError
	if errors.As(err, &invalidErr) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":    false,
			"code":  aliasErrCodeInvalid,
			"error": invalidErr.Error(),
		})
		return
	}
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":    false,
		"code":  aliasErrCodeInvalid,
		"error": err.Error(),
	})
}

func handleAgyAliasHTTP(
	w http.ResponseWriter,
	r *http.Request,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	mgr *agyManager,
	aliases *agyAliasStore,
	getCachedTitle func(uint32) string,
) {
	if checkAuth != nil && !checkAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var req struct {
		ConversationID string `json:"conversation_id"`
		PID            uint32 `json:"pid"`
		Alias          string `json:"alias"`
		Clear          bool   `json:"clear"`
		ForceTransfer  bool   `json:"force_transfer"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		writeAliasErrorHTTP(w, &aliasInvalidError{Message: "invalid json"})
		return
	}
	cid := strings.TrimSpace(req.ConversationID)
	pid := req.PID
	if cid != "" && !isValidConvID(cid) {
		writeAliasErrorHTTP(w, &aliasInvalidError{Message: "invalid conversation_id"})
		return
	}
	cid, pid = resolveRoleTarget(mgr, cid, pid, getCachedTitle)
	if !isValidConvID(cid) && pid == 0 {
		writeAliasErrorHTTP(w, &aliasInvalidError{Message: "conversation_id or pid required"})
		return
	}

	if req.Clear || strings.TrimSpace(req.Alias) == "" {
		aliases.Clear(cid, pid)
		if mgr != nil {
			mgr.notify()
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":              true,
			"alias":           "",
			"conversation_id": cid,
			"pid":             pid,
		})
		return
	}

	activeOwners := mgr.activeAliasOwners(getCachedTitle)
	rec, transferredFrom, err := aliases.Set(cid, pid, req.Alias, req.ForceTransfer, activeOwners)
	if err != nil {
		writeAliasErrorHTTP(w, err)
		return
	}
	if mgr != nil {
		mgr.notify()
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	resp := map[string]any{
		"ok":              true,
		"alias":           rec.Alias,
		"conversation_id": cid,
		"pid":             pid,
	}
	if transferredFrom != "" {
		resp["transferred_from"] = transferredFrom
	}
	_ = json.NewEncoder(w).Encode(resp)
}

// --- `iflyterm alias` CLI fast-path subcommand ---

func printAliasCLIUsage(w io.Writer) {
	if w == nil {
		w = os.Stdout
	}
	fmt.Fprintln(w, `用法:
  iflyterm alias list [--json]
      列出当前所有已命名的活跃会话别名映射（@别名 -> #短码 / wt_pid）
  iflyterm alias show|get [--target <pid|alias|short_id>] [--json]
      查看当前或指定会话的别名
  iflyterm alias set <别名> [--force] [--target <pid|alias|short_id>] [--json]
      为当前或指定会话设置全局唯一别名（1~16 字，--force 允许从另一活跃会话强制迁移）
  iflyterm alias clear [--target <pid|alias|short_id>] [--json]
      清除当前或指定会话的别名`)
}

type aliasPostResponse struct {
	OK              bool   `json:"ok"`
	Alias           string `json:"alias"`
	ConversationID  string `json:"conversation_id"`
	PID             uint32 `json:"pid"`
	TransferredFrom string `json:"transferred_from,omitempty"`
}

type aliasHTTPAPIError struct {
	Action       string
	StatusCode   int
	RawBody      []byte
	Code         string
	Message      string
	OwnerShortID string
	OwnerPID     uint32
	OwnerTitle   string
	OwnerActive  bool
}

func (e *aliasHTTPAPIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return fmt.Sprintf("%s失败: %s", e.Action, e.Message)
	}
	return fmt.Sprintf("%s失败: %s", e.Action, strings.TrimSpace(string(e.RawBody)))
}

func postSessionAliasHTTP(baseURL, token string, bodyMap map[string]any, timeout time.Duration) (aliasPostResponse, error) {
	if timeout <= 0 {
		timeout = peerHTTPTimeout
	}
	body, err := json.Marshal(bodyMap)
	if err != nil {
		return aliasPostResponse{}, err
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/agy/alias"
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return aliasPostResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		return aliasPostResponse{}, errors.New("无法连接本机 iFlyTerm 守护服务")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != http.StatusOK {
		apiErr := &aliasHTTPAPIError{
			Action:     "更新别名",
			StatusCode: resp.StatusCode,
			RawBody:    bytes.TrimSpace(raw),
		}
		var env struct {
			Code         string `json:"code"`
			Error        string `json:"error"`
			OwnerShortID string `json:"owner_short_id"`
			OwnerPID     uint32 `json:"owner_pid"`
			OwnerTitle   string `json:"owner_title"`
			OwnerActive  bool   `json:"owner_active"`
		}
		if json.Unmarshal(raw, &env) == nil && (env.Code != "" || env.Error != "") {
			apiErr.Code = env.Code
			apiErr.Message = env.Error
			apiErr.OwnerShortID = env.OwnerShortID
			apiErr.OwnerPID = env.OwnerPID
			apiErr.OwnerTitle = env.OwnerTitle
			apiErr.OwnerActive = env.OwnerActive
		}
		return aliasPostResponse{}, apiErr
	}
	var out aliasPostResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return aliasPostResponse{}, err
	}
	return out, nil
}

func renderAliasCLIError(err error, asJSON bool, stdout, stderr io.Writer) int {
	var apiErr *aliasHTTPAPIError
	if errors.As(err, &apiErr) {
		if asJSON && len(apiErr.RawBody) > 0 && json.Valid(apiErr.RawBody) {
			_, _ = stdout.Write(append(bytes.TrimRight(apiErr.RawBody, "\r\n"), '\n'))
			return 1
		}
		if apiErr.Code == aliasErrCodeConflict {
			fmt.Fprintf(stderr, "[%s] %s", apiErr.Code, apiErr.Message)
			if apiErr.OwnerTitle != "" {
				fmt.Fprintf(stderr, " (title=%q)", apiErr.OwnerTitle)
			}
			fmt.Fprintln(stderr, "；如需抢占迁移请附加 --force。")
			return 1
		}
		if apiErr.Code != "" && apiErr.Message != "" {
			fmt.Fprintf(stderr, "[%s] %s\n", apiErr.Code, apiErr.Message)
			return 1
		}
	}
	fmt.Fprintln(stderr, err.Error())
	return 1
}

func runAliasCLI(args []string) int {
	return runAliasCLIWithIO(args, os.Stdout, os.Stderr)
}

func runAliasCLIWithIO(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if len(args) == 0 {
		printAliasCLIUsage(stderr)
		return 1
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	if sub == "-h" || sub == "--help" || sub == "help" {
		printAliasCLIUsage(stdout)
		return 0
	}
	switch sub {
	case "list", "ls", "show", "get", "set", "clear":
		for _, a := range args[1:] {
			if a == "-h" || a == "--help" {
				printAliasCLIUsage(stdout)
				return 0
			}
		}
	default:
		fmt.Fprintf(stderr, "未知 alias 子命令: %s\n", sub)
		printAliasCLIUsage(stderr)
		return 2
	}

	webInfo, ok := discoverLocalWebInfo()
	if !ok {
		fmt.Fprintln(stderr, "未检测到运行中的本机 iFlyTerm 守护服务（web.json 不存在或对应进程已退出）。")
		return 1
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", webInfo.Port)
	return runAliasCLIAgainstURL(sub, args[1:], baseURL, webInfo.Token, stdout, stderr)
}

func runAliasCLIAgainstURL(sub string, subArgs []string, baseURL, token string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	switch sub {
	case "list", "ls":
		asJSON := false
		for _, a := range subArgs {
			switch a {
			case "--json":
				asJSON = true
			default:
				fmt.Fprintf(stderr, "未知参数: %s\n", a)
				return 2
			}
		}
		tabs, err := fetchPeerTabs(baseURL, token, true, peerHTTPTimeout)
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		type aliasListItem struct {
			Alias          string `json:"alias"`
			ShortID        string `json:"short_id,omitempty"`
			WTPID          uint32 `json:"wt_pid,omitempty"`
			ConversationID string `json:"conversation_id,omitempty"`
			RunState       string `json:"run_state,omitempty"`
			Title          string `json:"title,omitempty"`
		}
		items := make([]aliasListItem, 0)
		for _, t := range tabs {
			al := strings.TrimSpace(t.Alias)
			if al == "" {
				continue
			}
			var outPID uint32
			if t.WTPID > 0 && !isAStudioVirtualPID(t.WTPID) {
				outPID = t.WTPID
			}
			items = append(items, aliasListItem{
				Alias:          al,
				ShortID:        peerShortCode(t.ConversationID),
				WTPID:          outPID,
				ConversationID: t.ConversationID,
				RunState:       t.RunState,
				Title:          t.Title,
			})
		}
		sort.Slice(items, func(i, j int) bool {
			li, lj := strings.ToLower(items[i].Alias), strings.ToLower(items[j].Alias)
			if li != lj {
				return li < lj
			}
			return items[i].WTPID < items[j].WTPID
		})
		if asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(items)
			return 0
		}
		if len(items) == 0 {
			fmt.Fprintln(stdout, "当前没有已命名的活跃会话别名。")
			return 0
		}
		for _, it := range items {
			target := "-"
			if it.ShortID != "" {
				target = "#" + it.ShortID
			} else if it.WTPID > 0 {
				target = fmt.Sprintf("pid:%d", it.WTPID)
			}
			if it.WTPID > 0 {
				fmt.Fprintf(stdout, "@%-16s => %-6s  wt_pid=%-7d  state=%-12s  title=%q\n",
					it.Alias, target, it.WTPID, it.RunState, it.Title)
			} else {
				fmt.Fprintf(stdout, "@%-16s => %-6s  state=%-12s  title=%q\n",
					it.Alias, target, it.RunState, it.Title)
			}
		}
		return 0

	case "show", "get":
		target := ""
		asJSON := false
		for i := 0; i < len(subArgs); i++ {
			switch subArgs[i] {
			case "--json":
				asJSON = true
			case "--target":
				if i+1 >= len(subArgs) || strings.HasPrefix(strings.TrimSpace(subArgs[i+1]), "-") {
					fmt.Fprintln(stderr, "--target 缺少参数值")
					return 2
				}
				target = strings.TrimSpace(subArgs[i+1])
				i++
			default:
				fmt.Fprintf(stderr, "未知参数: %s\n", subArgs[i])
				return 2
			}
		}
		pid, cid, err := resolveRoleCLITarget(baseURL, token, target, stderr)
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		tabs, err := fetchPeerTabs(baseURL, token, true, peerHTTPTimeout)
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		foundAlias := ""
		for _, t := range tabs {
			if (pid > 0 && t.WTPID == pid) || (cid != "" && strings.EqualFold(strings.TrimSpace(t.ConversationID), cid)) {
				foundAlias = strings.TrimSpace(t.Alias)
				if cid == "" {
					cid = strings.TrimSpace(t.ConversationID)
				}
				if pid == 0 {
					pid = t.WTPID
				}
				break
			}
		}
		var outPID uint32
		if pid > 0 && !isAStudioVirtualPID(pid) {
			outPID = pid
		}
		if asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			payload := map[string]any{
				"conversation_id": cid,
				"short_id":        peerShortCode(cid),
				"alias":           foundAlias,
			}
			if outPID > 0 {
				payload["wt_pid"] = outPID
			}
			_ = enc.Encode(payload)
			return 0
		}
		short := aliasShortCode(cid)
		if foundAlias == "" {
			if outPID > 0 {
				fmt.Fprintf(stdout, "未设置会话别名 (wt_pid=%d)\n", outPID)
			} else if short != "" {
				fmt.Fprintf(stdout, "未设置会话别名 (%s)\n", short)
			} else {
				fmt.Fprintln(stdout, "未设置会话别名")
			}
			return 0
		}
		switch {
		case short != "" && outPID > 0:
			fmt.Fprintf(stdout, "@%s (%s, wt_pid=%d)\n", foundAlias, short, outPID)
		case outPID > 0:
			fmt.Fprintf(stdout, "@%s (wt_pid=%d)\n", foundAlias, outPID)
		case short != "":
			fmt.Fprintf(stdout, "@%s (%s)\n", foundAlias, short)
		default:
			fmt.Fprintf(stdout, "@%s\n", foundAlias)
		}
		return 0

	case "set":
		aliasArg := ""
		target := ""
		force := false
		asJSON := false
		for i := 0; i < len(subArgs); i++ {
			a := subArgs[i]
			switch a {
			case "--force":
				force = true
			case "--json":
				asJSON = true
			case "--target":
				if i+1 >= len(subArgs) || strings.HasPrefix(strings.TrimSpace(subArgs[i+1]), "-") {
					fmt.Fprintln(stderr, "--target 缺少参数值")
					return 2
				}
				target = strings.TrimSpace(subArgs[i+1])
				i++
			default:
				if strings.HasPrefix(a, "-") {
					fmt.Fprintf(stderr, "未知参数: %s\n", a)
					return 2
				}
				if aliasArg == "" {
					aliasArg = a
				} else {
					fmt.Fprintf(stderr, "多余位置参数: %s\n", a)
					return 2
				}
			}
		}
		if strings.TrimSpace(aliasArg) == "" {
			fmt.Fprintln(stderr, "用法: iflyterm alias set <别名> [--force] [--target <pid|alias|short_id>] [--json]")
			return 2
		}
		pid, cid, err := resolveRoleCLITarget(baseURL, token, target, stderr)
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		res, err := postSessionAliasHTTP(baseURL, token, map[string]any{
			"pid":             pid,
			"conversation_id": cid,
			"alias":           aliasArg,
			"force_transfer":  force,
		}, peerHTTPTimeout)
		if err != nil {
			return renderAliasCLIError(err, asJSON, stdout, stderr)
		}
		if asJSON {
			if isAStudioVirtualPID(res.PID) {
				res.PID = 0
			}
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(res)
			return 0
		}
		var pidSeg string
		if res.PID > 0 && !isAStudioVirtualPID(res.PID) {
			pidSeg = fmt.Sprintf(" wt_pid=%d", res.PID)
		} else if short := aliasShortCode(res.ConversationID); short != "" {
			pidSeg = fmt.Sprintf(" short=%s", short)
		}
		if res.TransferredFrom != "" {
			fmt.Fprintf(stdout, "ok alias=@%s%s transferred_from=%s\n", res.Alias, pidSeg, res.TransferredFrom)
		} else {
			fmt.Fprintf(stdout, "ok alias=@%s%s\n", res.Alias, pidSeg)
		}
		return 0

	case "clear":
		target := ""
		asJSON := false
		for i := 0; i < len(subArgs); i++ {
			switch subArgs[i] {
			case "--json":
				asJSON = true
			case "--target":
				if i+1 >= len(subArgs) || strings.HasPrefix(strings.TrimSpace(subArgs[i+1]), "-") {
					fmt.Fprintln(stderr, "--target 缺少参数值")
					return 2
				}
				target = strings.TrimSpace(subArgs[i+1])
				i++
			default:
				fmt.Fprintf(stderr, "未知参数: %s\n", subArgs[i])
				return 2
			}
		}
		pid, cid, err := resolveRoleCLITarget(baseURL, token, target, stderr)
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		res, err := postSessionAliasHTTP(baseURL, token, map[string]any{
			"pid":             pid,
			"conversation_id": cid,
			"clear":           true,
		}, peerHTTPTimeout)
		if err != nil {
			return renderAliasCLIError(err, asJSON, stdout, stderr)
		}
		if asJSON {
			if isAStudioVirtualPID(res.PID) {
				res.PID = 0
			}
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(res)
			return 0
		}
		if res.PID > 0 && !isAStudioVirtualPID(res.PID) {
			fmt.Fprintf(stdout, "ok cleared wt_pid=%d\n", res.PID)
		} else if short := aliasShortCode(res.ConversationID); short != "" {
			fmt.Fprintf(stdout, "ok cleared short=%s\n", short)
		} else {
			fmt.Fprintln(stdout, "ok cleared")
		}
		return 0
	}
	return 2
}
