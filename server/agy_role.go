package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
	maxRoleSessions       = 200
	maxRoleNameRunes      = 24
	maxRoleBadgeRunes     = 12
	maxRolePromptRunes    = 1200
	maxRoleExtraRunes     = 800
	roleEnforcementPrompt = "prompt_only"
	roleEnforcementGuard  = "guard_write"
)

// RolePreset describes one built-in session role preset (or the custom role template).
type RolePreset struct {
	RoleID             string `json:"role_id"`
	Name               string `json:"name"`
	Badge              string `json:"badge"`
	Color              string `json:"color"`
	Prompt             string `json:"prompt"`
	SupportsGuardWrite bool   `json:"supports_guard_write"`
	DefaultEnforcement string `json:"default_enforcement"`
}

// SessionRole is the full persisted configuration for a session's assigned role.
type SessionRole struct {
	RoleID           string `json:"role_id"`
	Name             string `json:"name"`
	Badge            string `json:"badge"`
	Color            string `json:"color"`
	Prompt           string `json:"prompt,omitempty"`
	ExtraConstraints string `json:"extra_constraints,omitempty"`
	Enforcement      string `json:"enforcement"`
	Rev              uint64 `json:"rev"`
	UpdatedAt        int64  `json:"updated_at"` // Unix milliseconds
}

// SessionRoleSummary is the lightweight projection exposed in lists, chat snapshots, WS frames, and peer output.
type SessionRoleSummary struct {
	RoleID              string `json:"role_id"`
	Name                string `json:"name"`
	Badge               string `json:"badge"`
	Color               string `json:"color"`
	Enforcement         string `json:"enforcement"`
	HasExtraConstraints bool   `json:"has_extra_constraints,omitempty"`
	Rev                 uint64 `json:"rev"`
}

// SessionRoleInput carries user-supplied role fields for creation or update.
type SessionRoleInput struct {
	RoleID           string `json:"role_id"`
	Name             string `json:"name"`
	Badge            string `json:"badge"`
	Color            string `json:"color"`
	Prompt           string `json:"prompt"`
	ExtraConstraints string `json:"extra_constraints"`
	Enforcement      string `json:"enforcement"`
}

var (
	roleColorWhitelist = []string{"amber", "indigo", "emerald", "sky", "slate"}
	roleColorSet       = map[string]bool{
		"amber":   true,
		"indigo":  true,
		"emerald": true,
		"sky":     true,
		"slate":   true,
	}
	roleCLISupport = map[string]string{
		"agy":     "hook",
		"claude":  "hook",
		"codex":   "send_compat",
		"pi":      "send_compat",
		"astudio": "send_compat",
	}
	ansiCSIRe = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	ansiOSCRe = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	ansiEscRe = regexp.MustCompile(`\x1b[@-Z\\-_]`)
)

var builtInRolePresets = []RolePreset{
	{
		RoleID:             "coordinator",
		Name:               "话事人（调度者）",
		Badge:              "话事人",
		Color:              "amber",
		Prompt:             "你是本会话的【话事人（调度者）】，只做需求拆解、技术拍板、委派子 Agent 或跨会话 peer 执行、跟进状态与最终质量把关；禁止主会话亲自修改业务代码、直接跑构建/测试或逐行代码细审；收到用户或其他 Agent 的开发、调研或评审任务一律合理派发并在交付前汇总把关。",
		SupportsGuardWrite: true,
		DefaultEnforcement: roleEnforcementPrompt,
	},
	{
		RoleID:             "architect",
		Name:               "架构师",
		Badge:              "架构师",
		Color:              "indigo",
		Prompt:             "你是本会话的【架构师】，负责系统边界设计、技术方案选型、接口契约与数据结构定稿以及风险评估。优先输出清晰的架构方案、权衡依据与可执行契约，不在主会话直接编写大段业务实现代码；需要编码落地时交由研发执行。",
		SupportsGuardWrite: true,
		DefaultEnforcement: roleEnforcementPrompt,
	},
	{
		RoleID:             "reviewer",
		Name:               "独立评审官",
		Badge:              "评审官",
		Color:              "emerald",
		Prompt:             "你是本会话的【独立评审官】，负责对代码改动、架构方案与测试验证进行独立客观审查，重点排查逻辑缺陷、并发与状态安全、边界条件、资源生命周期与回归风险。只输出基于源码与证据的分级评审意见及复审结论，不直接代改业务代码。",
		SupportsGuardWrite: true,
		DefaultEnforcement: roleEnforcementPrompt,
	},
	{
		RoleID:             "engineer",
		Name:               "研发工程师",
		Badge:              "研发",
		Color:              "sky",
		Prompt:             "你是本会话的【研发工程师】，负责按既定契约与最小改动原则完成编码实现、单元测试与构建验证。修改前先读相关实现与既有约定，严格把控边界条件与错误处理，验证通过后再汇报交付结果。",
		SupportsGuardWrite: false,
		DefaultEnforcement: roleEnforcementPrompt,
	},
	{
		RoleID:             "custom",
		Name:               "自定义角色",
		Badge:              "自定义",
		Color:              "slate",
		Prompt:             "",
		SupportsGuardWrite: true,
		DefaultEnforcement: roleEnforcementPrompt,
	},
}

func lookupRolePreset(roleID string) (RolePreset, bool) {
	norm := strings.ToLower(strings.TrimSpace(roleID))
	for _, p := range builtInRolePresets {
		if p.RoleID == norm {
			return p, true
		}
	}
	return RolePreset{}, false
}

func listRolePresetsCopy() []RolePreset {
	out := make([]RolePreset, len(builtInRolePresets))
	copy(out, builtInRolePresets)
	return out
}

func stripANSISequences(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	s = ansiOSCRe.ReplaceAllString(s, "")
	s = ansiCSIRe.ReplaceAllString(s, "")
	s = ansiEscRe.ReplaceAllString(s, "")
	return s
}

func sanitizeRoleSingleLine(raw string) string {
	s := stripANSISequences(raw)
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == 0 || r == 0x1b || r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func sanitizeRoleMultiline(raw string) string {
	s := stripANSISequences(raw)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if r == 0 || r == 0x1b || r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func effectiveSessionRole(r SessionRole) SessionRole {
	if r.Prompt == "" && r.RoleID != "" && r.RoleID != "custom" {
		if p, ok := lookupRolePreset(r.RoleID); ok {
			r.Prompt = p.Prompt
		}
	}
	if r.Enforcement == "" {
		r.Enforcement = roleEnforcementPrompt
	}
	if r.RoleID == "engineer" {
		r.Enforcement = roleEnforcementPrompt
	}
	return r
}

func summarizeSessionRole(r SessionRole) SessionRoleSummary {
	r = effectiveSessionRole(r)
	return SessionRoleSummary{
		RoleID:              r.RoleID,
		Name:                r.Name,
		Badge:               r.Badge,
		Color:               r.Color,
		Enforcement:         r.Enforcement,
		HasExtraConstraints: strings.TrimSpace(r.ExtraConstraints) != "",
		Rev:                 r.Rev,
	}
}

func roleSummarySig(s *SessionRoleSummary) string {
	if s == nil {
		return ""
	}
	return fmt.Sprintf("%s|%s|%s|%s|%s|%t|%d", s.RoleID, s.Name, s.Badge, s.Color, s.Enforcement, s.HasExtraConstraints, s.Rev)
}

func roleSupportsGuardWrite(roleID string) bool {
	p, ok := lookupRolePreset(roleID)
	return ok && p.SupportsGuardWrite
}

// validateAndBuildSessionRole validates and normalizes user role input into a persisted SessionRole
// (omitting redundant preset default prompts on disk while preserving user overrides).
func validateAndBuildSessionRole(in SessionRoleInput) (SessionRole, error) {
	roleID := strings.ToLower(strings.TrimSpace(in.RoleID))
	preset, ok := lookupRolePreset(roleID)
	if !ok {
		return SessionRole{}, fmt.Errorf("无效的 role_id: %q（可选: coordinator, architect, reviewer, engineer, custom）", in.RoleID)
	}

	name := sanitizeRoleSingleLine(in.Name)
	if name == "" {
		name = preset.Name
	}
	if utf8.RuneCountInString(name) > maxRoleNameRunes {
		return SessionRole{}, fmt.Errorf("角色名称过长（最多 %d 字符）", maxRoleNameRunes)
	}

	badge := sanitizeRoleSingleLine(in.Badge)
	if badge == "" {
		badge = preset.Badge
	}
	if utf8.RuneCountInString(badge) > maxRoleBadgeRunes {
		return SessionRole{}, fmt.Errorf("角色徽标过长（最多 %d 字符）", maxRoleBadgeRunes)
	}

	color := strings.ToLower(strings.TrimSpace(in.Color))
	if color == "" {
		color = preset.Color
	}
	if !roleColorSet[color] {
		return SessionRole{}, fmt.Errorf("无效的色槽 color: %q（可选: %s）", in.Color, strings.Join(roleColorWhitelist, ", "))
	}

	prompt := sanitizeRoleMultiline(in.Prompt)
	if utf8.RuneCountInString(prompt) > maxRolePromptRunes {
		return SessionRole{}, fmt.Errorf("角色提示词过长（最多 %d 字符）", maxRolePromptRunes)
	}
	if roleID == "custom" {
		if prompt == "" {
			return SessionRole{}, errors.New("自定义角色必须填写角色职责提示词（prompt）")
		}
	} else if prompt == preset.Prompt {
		// Avoid storing redundant preset prompt text on disk; GET / Hook expands effective prompt.
		prompt = ""
	}

	extra := sanitizeRoleMultiline(in.ExtraConstraints)
	if utf8.RuneCountInString(extra) > maxRoleExtraRunes {
		return SessionRole{}, fmt.Errorf("附加临时约束过长（最多 %d 字符）", maxRoleExtraRunes)
	}

	enforcement := strings.ToLower(strings.TrimSpace(in.Enforcement))
	if enforcement == "" {
		enforcement = preset.DefaultEnforcement
	}
	if enforcement != roleEnforcementPrompt && enforcement != roleEnforcementGuard {
		return SessionRole{}, fmt.Errorf("无效的 enforcement: %q（可选: prompt_only, guard_write）", in.Enforcement)
	}
	if !preset.SupportsGuardWrite {
		enforcement = roleEnforcementPrompt
	}

	return SessionRole{
		RoleID:           roleID,
		Name:             name,
		Badge:            badge,
		Color:            color,
		Prompt:           prompt,
		ExtraConstraints: extra,
		Enforcement:      enforcement,
	}, nil
}

type agyRolesDisk struct {
	NextRev uint64                 `json:"next_rev,omitempty"`
	Roles   map[string]SessionRole `json:"roles"`
}

type agyRoleStore struct {
	mu                 sync.Mutex
	path               string
	roles              map[string]SessionRole
	nextRev            uint64
	sendCompatInjected map[string]uint64 // session key -> last injected role Rev for pi/codex send compat
}

func newAgyRoleStore(path string) *agyRoleStore {
	if strings.TrimSpace(path) == "" {
		path = filepath.Join(stateRootDir(), "agy-roles.json")
	}
	s := &agyRoleStore{
		path:               path,
		roles:              make(map[string]SessionRole),
		sendCompatInjected: make(map[string]uint64),
	}
	s.loadLocked()
	return s
}

func loadRolesSnapshotFromFile(path string) map[string]SessionRole {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var disk agyRolesDisk
	if err := json.Unmarshal(raw, &disk); err != nil || disk.Roles == nil {
		return nil
	}
	return disk.Roles
}

func (s *agyRoleStore) loadLocked() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var disk agyRolesDisk
	if err := json.Unmarshal(raw, &disk); err != nil || disk.Roles == nil {
		return
	}
	nowMs := time.Now().UnixMilli()
	maxRev := disk.NextRev
	for k, r := range disk.Roles {
		if strings.TrimSpace(k) == "" {
			continue
		}
		preset, ok := lookupRolePreset(r.RoleID)
		if !ok {
			continue
		}
		r.RoleID = preset.RoleID
		if r.Name = sanitizeRoleSingleLine(r.Name); r.Name == "" {
			r.Name = preset.Name
		}
		if r.Badge = sanitizeRoleSingleLine(r.Badge); r.Badge == "" {
			r.Badge = preset.Badge
		}
		if !roleColorSet[r.Color] {
			r.Color = preset.Color
		}
		r.Prompt = sanitizeRoleMultiline(r.Prompt)
		if r.RoleID != "custom" && r.Prompt == preset.Prompt {
			r.Prompt = ""
		}
		r.ExtraConstraints = sanitizeRoleMultiline(r.ExtraConstraints)
		if r.Enforcement != roleEnforcementPrompt && r.Enforcement != roleEnforcementGuard {
			r.Enforcement = preset.DefaultEnforcement
		}
		if !preset.SupportsGuardWrite {
			r.Enforcement = roleEnforcementPrompt
		}
		if r.UpdatedAt <= 0 {
			r.UpdatedAt = nowMs
		}
		if r.Rev == 0 {
			r.Rev = 1
		}
		if r.Rev > maxRev {
			maxRev = r.Rev
		}
		s.roles[k] = r
	}
	s.nextRev = maxRev
}

func (s *agyRoleStore) persistLocked() {
	if len(s.roles) > maxRoleSessions {
		for len(s.roles) > maxRoleSessions {
			var oldestKey string
			var oldestTS int64
			for k, r := range s.roles {
				if oldestKey == "" || r.UpdatedAt < oldestTS || (r.UpdatedAt == oldestTS && k < oldestKey) {
					oldestKey = k
					oldestTS = r.UpdatedAt
				}
			}
			if oldestKey == "" {
				break
			}
			delete(s.roles, oldestKey)
			delete(s.sendCompatInjected, oldestKey)
		}
	}
	disk := agyRolesDisk{
		NextRev: s.nextRev,
		Roles:   s.roles,
	}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(s.path, append(raw, '\n'))
}

// migratePIDToConvLocked moves a blank-tab or post-/clear role (`pid:<wtPID>`) onto its newly bound `conv:<cid>` key.
func (s *agyRoleStore) migratePIDToConvLocked(convID string, wtPID uint32) bool {
	if !isValidConvID(convID) || wtPID == 0 {
		return false
	}
	pidKey := queueSessionKey("", wtPID)
	convKey := queueSessionKey(convID, 0)
	if pidKey == "" || convKey == "" {
		return false
	}
	pRole, hasPID := s.roles[pidKey]
	if !hasPID {
		return false
	}
	if cRole, hasConv := s.roles[convKey]; !hasConv || pRole.UpdatedAt >= cRole.UpdatedAt {
		s.roles[convKey] = pRole
	}
	if injRev, ok := s.sendCompatInjected[pidKey]; ok {
		if prev, exists := s.sendCompatInjected[convKey]; !exists || injRev > prev {
			s.sendCompatInjected[convKey] = injRev
		}
		delete(s.sendCompatInjected, pidKey)
	}
	delete(s.roles, pidKey)
	s.persistLocked()
	return true
}

func (s *agyRoleStore) MigratePIDToConv(convID string, wtPID uint32) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.migratePIDToConvLocked(convID, wtPID)
}

// InheritToConvIfUnset copies the previous main conversation's role onto a newly started
// conversation when a local desktop terminal runs /clear and transitions directly via SessionStart.
// It refuses to overwrite an existing role on newConvID (e.g. /resume into a historical conversation)
// and defers to any explicit blank-tab pid:<wtPID> role so MigratePIDToConv takes precedence.
func (s *agyRoleStore) InheritToConvIfUnset(prevConvID, newConvID string, wtPID uint32) bool {
	if s == nil || !isValidConvID(prevConvID) || !isValidConvID(newConvID) || prevConvID == newConvID {
		return false
	}
	prevKey := queueSessionKey(prevConvID, 0)
	newKey := queueSessionKey(newConvID, 0)
	if prevKey == "" || newKey == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, hasNew := s.roles[newKey]; hasNew {
		return false
	}
	if wtPID > 0 {
		if pidKey := queueSessionKey("", wtPID); pidKey != "" {
			if _, hasPID := s.roles[pidKey]; hasPID {
				return false
			}
		}
	}
	prevRole, ok := s.roles[prevKey]
	if !ok {
		return false
	}
	inherited := prevRole
	if inherited.Rev == 0 {
		inherited.Rev = 1
	}
	inherited.UpdatedAt = time.Now().UnixMilli()
	s.roles[newKey] = inherited
	delete(s.sendCompatInjected, newKey)
	s.persistLocked()
	return true
}

// InheritOnClear anchors the tab's role onto `pid:<wtPID>` during /clear or agent restart
// so the next fresh conversation spawned in the same terminal tab automatically inherits it.
// It NEVER clears an existing role on the tab.
func (s *agyRoleStore) InheritOnClear(prevConvID string, wtPID uint32) bool {
	if s == nil || wtPID == 0 {
		return false
	}
	pidKey := queueSessionKey("", wtPID)
	if pidKey == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	nowMs := time.Now().UnixMilli()
	// Reset send-compat injection tracking for the cleared tab so the fresh conversation gets re-injected.
	delete(s.sendCompatInjected, pidKey)

	if isValidConvID(prevConvID) {
		convKey := queueSessionKey(prevConvID, 0)
		if cRole, ok := s.roles[convKey]; ok {
			// Do not clobber a newer role already explicitly set on the blank tab.
			if existingPID, hasPID := s.roles[pidKey]; !hasPID || cRole.UpdatedAt >= existingPID.UpdatedAt {
				inherited := cRole
				inherited.UpdatedAt = nowMs
				s.roles[pidKey] = inherited
				s.persistLocked()
				return true
			}
			return true
		}
	}
	if existingPID, hasPID := s.roles[pidKey]; hasPID {
		existingPID.UpdatedAt = nowMs
		s.roles[pidKey] = existingPID
		s.persistLocked()
		return true
	}
	return false
}

func (s *agyRoleStore) Get(convID string, wtPID uint32) (SessionRole, bool) {
	if s == nil {
		return SessionRole{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if isValidConvID(convID) && wtPID > 0 {
		s.migratePIDToConvLocked(convID, wtPID)
	}
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return SessionRole{}, false
	}
	r, ok := s.roles[key]
	if !ok {
		return SessionRole{}, false
	}
	return effectiveSessionRole(r), true
}

func (s *agyRoleStore) GetSummary(convID string, wtPID uint32) *SessionRoleSummary {
	r, ok := s.Get(convID, wtPID)
	if !ok {
		return nil
	}
	sum := summarizeSessionRole(r)
	return &sum
}

func (s *agyRoleStore) Set(convID string, wtPID uint32, in SessionRoleInput) (SessionRole, error) {
	if s == nil {
		return SessionRole{}, errors.New("role store unavailable")
	}
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return SessionRole{}, errors.New("conversation_id or pid required")
	}
	built, err := validateAndBuildSessionRole(in)
	if err != nil {
		return SessionRole{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if isValidConvID(convID) && wtPID > 0 {
		s.migratePIDToConvLocked(convID, wtPID)
	}
	s.nextRev++
	if cur, ok := s.roles[key]; ok && cur.Rev >= s.nextRev {
		s.nextRev = cur.Rev + 1
	}
	built.Rev = s.nextRev
	built.UpdatedAt = time.Now().UnixMilli()
	s.roles[key] = built
	if isValidConvID(convID) && wtPID > 0 {
		if pk := queueSessionKey("", wtPID); pk != "" {
			delete(s.roles, pk)
			delete(s.sendCompatInjected, pk)
		}
	}
	s.persistLocked()
	return effectiveSessionRole(built), nil
}

func (s *agyRoleStore) Clear(convID string, wtPID uint32) bool {
	if s == nil {
		return false
	}
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	if _, ok := s.roles[key]; ok {
		delete(s.roles, key)
		delete(s.sendCompatInjected, key)
		changed = true
	}
	if isValidConvID(convID) && wtPID > 0 {
		if pk := queueSessionKey("", wtPID); pk != "" {
			if _, ok := s.roles[pk]; ok {
				delete(s.roles, pk)
				delete(s.sendCompatInjected, pk)
				changed = true
			}
		}
	}
	if changed {
		s.persistLocked()
	}
	return changed
}

// PruneDeadPIDs removes orphaned `pid:<wtPID>` roles whose terminal processes have exited.
func (s *agyRoleStore) PruneDeadPIDs(livePIDs map[uint32]bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	var candidates []uint32
	for k := range s.roles {
		if !strings.HasPrefix(k, "pid:") {
			continue
		}
		pidVal, err := strconv.ParseUint(strings.TrimPrefix(k, "pid:"), 10, 32)
		if err != nil || pidVal == 0 {
			continue
		}
		pid := uint32(pidVal)
		if livePIDs[pid] {
			continue
		}
		candidates = append(candidates, pid)
	}
	s.mu.Unlock()

	if len(candidates) == 0 {
		return
	}
	var deadKeys []string
	for _, pid := range candidates {
		if !isProcessAlive(pid) {
			deadKeys = append(deadKeys, queueSessionKey("", pid))
		}
	}
	if len(deadKeys) == 0 {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, k := range deadKeys {
		if _, ok := s.roles[k]; ok {
			delete(s.roles, k)
			delete(s.sendCompatInjected, k)
			changed = true
		}
	}
	if changed {
		s.persistLocked()
	}
}

// PrepareSendCompatRole checks whether a pi/codex send should prepend a compact session role header
// for the current role revision. Returns (role, revToMark, ok).
func (s *agyRoleStore) PrepareSendCompatRole(convID string, wtPID uint32) (SessionRole, uint64, bool) {
	if s == nil {
		return SessionRole{}, 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if isValidConvID(convID) && wtPID > 0 {
		s.migratePIDToConvLocked(convID, wtPID)
	}
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return SessionRole{}, 0, false
	}
	r, ok := s.roles[key]
	if !ok || r.Rev == 0 {
		return SessionRole{}, 0, false
	}
	if s.sendCompatInjected[key] == r.Rev {
		return SessionRole{}, 0, false
	}
	return effectiveSessionRole(r), r.Rev, true
}

func (s *agyRoleStore) MarkSendCompatInjected(convID string, wtPID uint32, rev uint64) {
	if s == nil || rev == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := queueSessionKey(convID, wtPID)
	if key == "" {
		return
	}
	s.sendCompatInjected[key] = rev
}

// formatSendCompatRolePrefix builds a compact one-shot prefix for CLIs without native lifecycle hooks (pi/codex).
func formatSendCompatRolePrefix(role SessionRole) string {
	role = effectiveSessionRole(role)
	var b strings.Builder
	fmt.Fprintf(&b, "[iFlyTerm Session Role: %s (%s)] %s", role.Badge, role.RoleID, role.Prompt)
	if strings.TrimSpace(role.ExtraConstraints) != "" {
		b.WriteString("\n附加临时约束：\n")
		b.WriteString(strings.TrimSpace(role.ExtraConstraints))
	}
	return b.String()
}

// maybePrependSendCompatRole prepends a compact session role declaration once per role_rev for pi/codex targets.
func maybePrependSendCompatRole(roles *agyRoleStore, provider, convID string, wtPID uint32, text string) (outText string, markRev uint64) {
	if roles == nil {
		return text, 0
	}
	if provider != providerPi && provider != providerCodex && provider != providerAStudio {
		return text, 0
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || strings.HasPrefix(trimmed, "/") {
		return text, 0
	}
	role, rev, should := roles.PrepareSendCompatRole(convID, wtPID)
	if !should {
		return text, 0
	}
	prefix := formatSendCompatRolePrefix(role)
	combined := prefix + "\n\n" + text
	if len(combined) > maxDirectPromptBytes {
		return text, 0
	}
	return combined, rev
}

func resolveRoleTarget(
	mgr *agyManager,
	cid string,
	pid uint32,
	getCachedTitle func(uint32) string,
) (string, uint32) {
	cid = strings.TrimSpace(cid)
	if mgr == nil {
		return cid, pid
	}
	if isValidConvID(cid) {
		resolvedCID, resolvedPID, _ := mgr.resolveBindingFast(cid, int(pid), getCachedTitle)
		switch {
		case resolvedPID != 0 && resolvedCID == cid:
			pid = resolvedPID
		case pid != 0:
			altCID, altPID, _ := mgr.resolveBindingFast(cid, 0, getCachedTitle)
			if altPID != 0 && altCID == cid {
				pid = altPID
			} else {
				// Never associate an unrelated/cleared tab PID with cid.
				pid = 0
			}
		default:
			pid = 0
		}
		return cid, pid
	}
	if pid > 0 {
		resolvedCID, resolvedPID, _ := mgr.resolveBindingFast("", int(pid), getCachedTitle)
		if resolvedPID != 0 && isValidConvID(resolvedCID) {
			return resolvedCID, resolvedPID
		}
	}
	return cid, pid
}

func handleAgyRolePresetsHTTP(
	w http.ResponseWriter,
	r *http.Request,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
) {
	if checkAuth != nil && !checkAuth(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	colors := make([]string, len(roleColorWhitelist))
	copy(colors, roleColorWhitelist)
	cliSupport := make(map[string]string, len(roleCLISupport))
	for k, v := range roleCLISupport {
		cliSupport[k] = v
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":          true,
		"presets":     listRolePresetsCopy(),
		"colors":      colors,
		"cli_support": cliSupport,
	})
}

func handleAgyRoleHTTP(
	w http.ResponseWriter,
	r *http.Request,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	mgr *agyManager,
	roles *agyRoleStore,
	getCachedTitle func(uint32) string,
) {
	if checkAuth != nil && !checkAuth(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		cid := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
		var pid uint32
		if pidStr := strings.TrimSpace(r.URL.Query().Get("pid")); pidStr != "" {
			v, err := strconv.ParseUint(pidStr, 10, 32)
			if err != nil {
				http.Error(w, "invalid pid", http.StatusBadRequest)
				return
			}
			pid = uint32(v)
		}
		if cid != "" && !isValidConvID(cid) {
			http.Error(w, "invalid conversation_id", http.StatusBadRequest)
			return
		}
		cid, pid = resolveRoleTarget(mgr, cid, pid, getCachedTitle)
		if !isValidConvID(cid) && pid == 0 {
			http.Error(w, "conversation_id or pid required", http.StatusBadRequest)
			return
		}
		var rolePtr *SessionRole
		var sumPtr *SessionRoleSummary
		if role, ok := roles.Get(cid, pid); ok {
			roleCopy := role
			sumCopy := summarizeSessionRole(role)
			rolePtr = &roleCopy
			sumPtr = &sumCopy
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":              true,
			"role":            rolePtr,
			"summary":         sumPtr,
			"conversation_id": cid,
			"pid":             pid,
		})

	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
		var req struct {
			ConversationID   string `json:"conversation_id"`
			PID              uint32 `json:"pid"`
			Clear            bool   `json:"clear"`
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
		cid := strings.TrimSpace(req.ConversationID)
		pid := req.PID
		if cid != "" && !isValidConvID(cid) {
			http.Error(w, "invalid conversation_id", http.StatusBadRequest)
			return
		}
		cid, pid = resolveRoleTarget(mgr, cid, pid, getCachedTitle)
		if !isValidConvID(cid) && pid == 0 {
			http.Error(w, "conversation_id or pid required", http.StatusBadRequest)
			return
		}

		if req.Clear || strings.TrimSpace(req.RoleID) == "" {
			roles.Clear(cid, pid)
			if mgr != nil {
				mgr.notify()
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":              true,
				"role":            nil,
				"summary":         nil,
				"conversation_id": cid,
				"pid":             pid,
			})
			return
		}

		role, err := roles.Set(cid, pid, SessionRoleInput{
			RoleID:           req.RoleID,
			Name:             req.Name,
			Badge:            req.Badge,
			Color:            req.Color,
			Prompt:           req.Prompt,
			ExtraConstraints: req.ExtraConstraints,
			Enforcement:      req.Enforcement,
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if mgr != nil {
			mgr.notify()
		}
		sum := summarizeSessionRole(role)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":              true,
			"role":            role,
			"summary":         sum,
			"conversation_id": cid,
			"pid":             pid,
		})

	default:
		http.Error(w, "GET or POST only", http.StatusMethodNotAllowed)
	}
}

// --- `iflyterm role` CLI fast-path subcommand ---

func printRoleCLIUsage(w io.Writer) {
	if w == nil {
		w = os.Stdout
	}
	fmt.Fprintln(w, `用法:
  iflyterm role list [--json]
      列出内置会话角色预设（名称、默认徽标、色槽与写保护支持）
  iflyterm role show [--target <pid|short_id>] [--json]
      查看当前或指定会话的角色配置
  iflyterm role set <coordinator|architect|reviewer|engineer|custom> [--name <名>] [--badge <徽标>] [--color <色槽>] [--prompt <提示词>] [--extra <附加约束>] [--guard] [--target <pid|short_id>] [--json]
      为当前或指定会话设置角色（--guard 开启写代码硬拦截）
  iflyterm role clear [--target <pid|short_id>] [--json]
      清空当前或指定会话的角色限制`)
}

type roleCLISetOptions struct {
	RoleID      string
	Name        string
	Badge       string
	Color       string
	Prompt      string
	Extra       string
	Enforcement string
	Target      string
	AsJSON      bool
	ShowHelp    bool
}

func parseRoleSetArgs(args []string) (roleCLISetOptions, error) {
	var opts roleCLISetOptions
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-h", "--help":
			opts.ShowHelp = true
			return opts, nil
		case "--json":
			opts.AsJSON = true
		case "--guard":
			opts.Enforcement = roleEnforcementGuard
		case "--no-guard":
			opts.Enforcement = roleEnforcementPrompt
		case "--name":
			if i+1 >= len(args) {
				return opts, errors.New("--name 缺少参数值")
			}
			opts.Name = args[i+1]
			i++
		case "--badge":
			if i+1 >= len(args) {
				return opts, errors.New("--badge 缺少参数值")
			}
			opts.Badge = args[i+1]
			i++
		case "--color":
			if i+1 >= len(args) {
				return opts, errors.New("--color 缺少参数值")
			}
			opts.Color = args[i+1]
			i++
		case "--prompt":
			if i+1 >= len(args) {
				return opts, errors.New("--prompt 缺少参数值")
			}
			opts.Prompt = args[i+1]
			i++
		case "--extra":
			if i+1 >= len(args) {
				return opts, errors.New("--extra 缺少参数值")
			}
			opts.Extra = args[i+1]
			i++
		case "--target":
			if i+1 >= len(args) {
				return opts, errors.New("--target 缺少参数值")
			}
			opts.Target = strings.TrimSpace(args[i+1])
			i++
		default:
			if strings.HasPrefix(a, "-") {
				return opts, fmt.Errorf("未知参数: %s", a)
			}
			if opts.RoleID == "" {
				opts.RoleID = strings.ToLower(strings.TrimSpace(a))
			} else {
				return opts, fmt.Errorf("多余的位置参数: %s", a)
			}
		}
	}
	if opts.RoleID == "" {
		return opts, errors.New("缺少角色类型（可选: coordinator, architect, reviewer, engineer, custom）")
	}
	return opts, nil
}

func fetchSessionRoleHTTP(baseURL, token, convID string, pid uint32, timeout time.Duration) (*SessionRole, error) {
	if timeout <= 0 {
		timeout = peerHTTPTimeout
	}
	q := url.Values{}
	if strings.TrimSpace(convID) != "" {
		q.Set("conversation_id", strings.TrimSpace(convID))
	}
	if pid > 0 {
		q.Set("pid", strconv.FormatUint(uint64(pid), 10))
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/agy/role?" + q.Encode()
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("无法连接本机 iFlyTerm 守护服务")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("查询角色失败: %s", strings.TrimSpace(string(raw)))
	}
	var payload struct {
		OK   bool         `json:"ok"`
		Role *SessionRole `json:"role"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload.Role, nil
}

func postSessionRoleHTTP(baseURL, token string, bodyMap map[string]any, timeout time.Duration) (*SessionRole, error) {
	if timeout <= 0 {
		timeout = peerHTTPTimeout
	}
	rawBody, err := json.Marshal(bodyMap)
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/agy/role"
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("无法连接本机 iFlyTerm 守护服务")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("更新角色失败: %s", strings.TrimSpace(string(raw)))
	}
	var payload struct {
		OK   bool         `json:"ok"`
		Role *SessionRole `json:"role"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload.Role, nil
}

func resolveRoleCLITarget(baseURL, token, targetSelector string, stderr io.Writer) (uint32, string, error) {
	envWTPID := parseEnvWTPID()
	envConvID := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))

	tabs, err := fetchPeerTabs(baseURL, token, true, peerHTTPTimeout)
	if err != nil {
		return 0, "", err
	}
	if strings.TrimSpace(targetSelector) != "" {
		target, cands, merr := matchPeerTarget(tabs, targetSelector)
		if merr != nil {
			if stderr == nil {
				stderr = os.Stderr
			}
			printPeerCandidates(stderr, cands)
			return 0, "", merr
		}
		return target.WTPID, strings.TrimSpace(target.ConversationID), nil
	}
	selfPID, selfConv := resolveSelfIdentity(tabs, envWTPID, envConvID)
	if selfPID == 0 && !isValidConvID(selfConv) {
		return 0, "", errors.New("无法识别当前会话，请通过 --target <pid|short_id> 显式指定目标会话")
	}
	return selfPID, selfConv, nil
}

func runRoleCLI(args []string) int {
	return runRoleCLIWithIO(args, os.Stdout, os.Stderr)
}

func runRoleCLIWithIO(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if len(args) == 0 {
		printRoleCLIUsage(stderr)
		return 1
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	if sub == "-h" || sub == "--help" || sub == "help" {
		printRoleCLIUsage(stdout)
		return 0
	}

	// Offline subcommands & --help checks before probing daemon web.json.
	if sub == "list" || sub == "ls" {
		asJSON := false
		for _, a := range args[1:] {
			switch a {
			case "--json":
				asJSON = true
			case "-h", "--help":
				printRoleCLIUsage(stdout)
				return 0
			default:
				fmt.Fprintf(stderr, "未知参数: %s\n", a)
				return 2
			}
		}
		presets := listRolePresetsCopy()
		if asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(map[string]any{
				"presets":     presets,
				"colors":      roleColorWhitelist,
				"cli_support": roleCLISupport,
			})
			return 0
		}
		for _, p := range presets {
			guard := "prompt_only"
			if p.SupportsGuardWrite {
				guard = "prompt_only|guard_write"
			}
			fmt.Fprintf(stdout, "%-12s  badge=%-6s  color=%-7s  guard=%-23s  name=%s\n",
				p.RoleID, p.Badge, p.Color, guard, p.Name)
		}
		return 0
	}

	switch sub {
	case "show", "clear":
		for _, a := range args[1:] {
			if a == "-h" || a == "--help" {
				printRoleCLIUsage(stdout)
				return 0
			}
		}
	case "set":
		if opts, _ := parseRoleSetArgs(args[1:]); opts.ShowHelp {
			printRoleCLIUsage(stdout)
			return 0
		}
	default:
		fmt.Fprintf(stderr, "未知 role 子命令: %s\n", sub)
		printRoleCLIUsage(stderr)
		return 2
	}

	webInfo, ok := discoverLocalWebInfo()
	if !ok {
		fmt.Fprintln(stderr, "未检测到运行中的本机 iFlyTerm 守护服务（web.json 不存在或对应进程已退出）。")
		return 1
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", webInfo.Port)
	return runRoleCLIAgainstURL(sub, args[1:], baseURL, webInfo.Token, stdout, stderr)
}

func runRoleCLIAgainstURL(sub string, subArgs []string, baseURL, token string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	switch sub {
	case "show":
		target := ""
		asJSON := false
		for i := 0; i < len(subArgs); i++ {
			switch subArgs[i] {
			case "--json":
				asJSON = true
			case "--target":
				if i+1 >= len(subArgs) {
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
		role, err := fetchSessionRoleHTTP(baseURL, token, cid, pid, peerHTTPTimeout)
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		if asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(map[string]any{
				"wt_pid":          pid,
				"conversation_id": cid,
				"role":            role,
			})
			return 0
		}
		if role == nil {
			fmt.Fprintf(stdout, "未设置会话角色 (wt_pid=%d)\n", pid)
			return 0
		}
		fmt.Fprintf(stdout, "role=%s(%s)  name=%s  color=%s  enforcement=%s  rev=%d\n",
			role.Badge, role.RoleID, role.Name, role.Color, role.Enforcement, role.Rev)
		if role.ExtraConstraints != "" {
			fmt.Fprintf(stdout, "extra_constraints=%s\n", role.ExtraConstraints)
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
				if i+1 >= len(subArgs) {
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
		if _, err := postSessionRoleHTTP(baseURL, token, map[string]any{
			"pid":             pid,
			"conversation_id": cid,
			"clear":           true,
		}, peerHTTPTimeout); err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		if asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(map[string]any{
				"ok":              true,
				"wt_pid":          pid,
				"conversation_id": cid,
				"role":            nil,
			})
			return 0
		}
		fmt.Fprintf(stdout, "ok cleared wt_pid=%d\n", pid)
		return 0

	case "set":
		opts, err := parseRoleSetArgs(subArgs)
		if opts.ShowHelp {
			printRoleCLIUsage(stdout)
			return 0
		}
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 2
		}
		// Local pre-validation before hitting daemon.
		if _, verr := validateAndBuildSessionRole(SessionRoleInput{
			RoleID:           opts.RoleID,
			Name:             opts.Name,
			Badge:            opts.Badge,
			Color:            opts.Color,
			Prompt:           opts.Prompt,
			ExtraConstraints: opts.Extra,
			Enforcement:      opts.Enforcement,
		}); verr != nil {
			fmt.Fprintln(stderr, verr.Error())
			return 2
		}
		pid, cid, err := resolveRoleCLITarget(baseURL, token, opts.Target, stderr)
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		body := map[string]any{
			"pid":             pid,
			"conversation_id": cid,
			"role_id":         opts.RoleID,
		}
		if opts.Name != "" {
			body["name"] = opts.Name
		}
		if opts.Badge != "" {
			body["badge"] = opts.Badge
		}
		if opts.Color != "" {
			body["color"] = opts.Color
		}
		if opts.Prompt != "" {
			body["prompt"] = opts.Prompt
		}
		if opts.Extra != "" {
			body["extra_constraints"] = opts.Extra
		}
		if opts.Enforcement != "" {
			body["enforcement"] = opts.Enforcement
		}
		role, err := postSessionRoleHTTP(baseURL, token, body, peerHTTPTimeout)
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		if asJSON := opts.AsJSON; asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(map[string]any{
				"ok":              true,
				"wt_pid":          pid,
				"conversation_id": cid,
				"role":            role,
			})
			return 0
		}
		if role != nil {
			fmt.Fprintf(stdout, "ok wt_pid=%d role=%s(%s) enforcement=%s rev=%d\n",
				pid, role.Badge, role.RoleID, role.Enforcement, role.Rev)
		} else {
			fmt.Fprintf(stdout, "ok wt_pid=%d\n", pid)
		}
		return 0
	}
	return 2
}

// loadBindingForWTFromFile reads persisted agy-bindings.json locally (<1ms) to check main-session ownership.
func loadBindingForWTFromFile(path string, wtPID uint32) (persistedAgyBinding, bool) {
	if wtPID == 0 {
		return persistedAgyBinding{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return persistedAgyBinding{}, false
	}
	var list []persistedAgyBinding
	if json.Unmarshal(raw, &list) != nil {
		return persistedAgyBinding{}, false
	}
	for _, b := range list {
		if b.WTPID == wtPID {
			return b, true
		}
	}
	return persistedAgyBinding{}, false
}

// roleKeysSorted is a small helper for deterministic debug/testing if needed.
func (s *agyRoleStore) keysSorted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.roles))
	for k := range s.roles {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
