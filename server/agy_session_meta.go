package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxSessionMetaEntries   = 1000
	maxHookLaunchCmdLen     = 1024
	maxLaunchCmdLen         = 256
	maxLaunchArgTokens      = 24
	maxLaunchArgTokenLen    = 256
	maxLaunchArgsTotalLen   = 1024
	maxProcTreeHops         = 8
	maxLossyArgTokenLen     = 128
	procTreeNegCacheTTLMs   = 60 * 1000
	maxProcTreeNegCacheSize = 256

	// Unicode smart quotes, dashes, and line separators interpreted specially by PowerShell / shells.
	forbiddenUnicodeShellChars = "\u2018\u2019\u201a\u201b\u201c\u201d\u201e\u201f\u2013\u2014\u2015\u0085\u2028\u2029"

	// CWD 来源优先级（值越大越优先）
	cwdSourceTab        = "tab"        // 10: 终端 OSC 9;9 / live session info.Cwd
	cwdSourceAPI        = "api"        // 20: /api/agy/new 或 /api/agy/resume 非锁定传参
	cwdSourceTranscript = "transcript" // 35: JSONL transcript 内记录的 cwd
	cwdSourceHook       = "hook"       // 35: CLI hook 上报（与 transcript 同级，较新者胜）
	cwdSourceManual     = "manual"     // 50: 用户在自定义恢复中显式锁定

	// Launch 命令/参数来源优先级
	launchSourceProcTree = "proc_tree" // 10: 沿 agentPID 向上扫描进程树归一化所得
	launchSourceEnv      = "env"       // 20: IFLYTERM_LAUNCH_CMD 环境变量（hook 上报）
	launchSourceAPI      = "api"       // 30: /api/agy/new 或 /api/agy/resume 非锁定传参
	launchSourceManual   = "manual"    // 50: 用户在自定义恢复中显式锁定
)

// SessionMetaRecord persists a conversation or tab's working directory and launch command/args.
type SessionMetaRecord struct {
	Provider        string   `json:"provider,omitempty"`          // "agy" | "claude" | "codex" | "pi"
	Cwd             string   `json:"cwd,omitempty"`               // 经 sanitizeStoredCwd 清洗的绝对路径
	CwdSource       string   `json:"cwd_source,omitempty"`        // "manual"|"hook"|"transcript"|"api"|"tab"
	CwdUpdatedAt    int64    `json:"cwd_updated_at,omitempty"`    // Unix ms，用于 hook vs transcript 同级比较
	LaunchCmd       string   `json:"launch_cmd,omitempty"`        // 归一化后单命令 token（如 "agx" / "claude"）
	LaunchArgs      []string `json:"launch_args,omitempty"`       // 剥离旧会话 ID 与敏感参数后的安全参数切片
	LaunchSource    string   `json:"launch_source,omitempty"`     // "manual"|"api"|"env"|"proc_tree"
	LaunchUpdatedAt int64    `json:"launch_updated_at,omitempty"` // Unix ms
	UpdatedAt       int64    `json:"updated_at"`                  // LRU 淘汰时间戳（Unix ms）
}

// ResumeMetaView exposes effective resume defaults in /api/agy/conversations, /api/agy/chat, and /ws/agy/chat.
type ResumeMetaView struct {
	ResumeCwd       string   `json:"resume_cwd,omitempty"`        // 生效默认恢复目录
	ResumeCwdSource string   `json:"resume_cwd_source,omitempty"` // "manual"|"hook"|"transcript"|"api"|"tab"
	ResumeCmd       string   `json:"resume_cmd,omitempty"`        // 生效默认恢复命令（如 "agx"）
	ResumeArgs      string   `json:"resume_args,omitempty"`       // 空格分隔参数预览串
	ResumeArgsList  []string `json:"resume_args_list,omitempty"`  // 精确参数数组
	ResumeCmdSource string   `json:"resume_cmd_source,omitempty"` // "manual"|"api"|"env"|"proc_tree"
	ResumeLocked    bool     `json:"resume_locked,omitempty"`     // CWD 或 Cmd 任一为 manual 锁定时为 true
}

type sessionMetaDisk struct {
	Version int                          `json:"version"` // 1
	Entries map[string]SessionMetaRecord `json:"entries"` // key: "conv:<convID>" | "pid:<wtPID>"
}

// SessionMetaUpdate describes an atomic partial or full metadata update.
type SessionMetaUpdate struct {
	Provider        string
	Cwd             string
	CwdSource       string
	CwdUpdatedAt    int64
	LaunchCmd       string
	LaunchArgs      []string
	LaunchSource    string
	LaunchUpdatedAt int64
	HasLaunch       bool
}

// agySessionMetaStore implements lock-ordered, generation-guarded persistence for session metadata.
// Lock ordering:
//   - Level 2: s.mu (sync.RWMutex) — never acquired while holding agyManager.mu; never held during disk I/O or OS probes.
//   - Level 3: s.persistMu (sync.Mutex) — acquired strictly after releasing s.mu; checks gen > persistedGen before atomicWriteFile.
type agySessionMetaStore struct {
	mu               sync.RWMutex
	persistMu        sync.Mutex
	path             string
	entries          map[string]SessionMetaRecord
	procTreeNegCache map[uint64]int64 // (wtPID<<32 | agentPID) -> expire Unix ms
	gen              uint64
	persistedGen     uint64
}

var (
	procTreeSnapshotFn          = snapshotProcesses
	procTreeQueryArgsFn         = queryProcessCommandArgsNative
	sessionMetaIsProcessAliveFn = isProcessAlive

	safeManualCmdRe = regexp.MustCompile(`^[A-Za-z0-9._:/\\-]+$`)

	sensitiveKeyValueRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(api[_-]?key|token|secret|passwd|password|auth(?:orization)?|credential|cookie|private[_-]?key)\s*[:=]`)
	sensitiveFlagNameRe = regexp.MustCompile(`(?i)^--?(?:[a-z0-9_-]*[-_])?(api[_-]?key|token|secret|passwd|password|auth(?:orization)?|credential|cookie|private[_-]?key)$`)
	sensitiveValueRes   = []*regexp.Regexp{
		regexp.MustCompile(`\bsk-`),
		regexp.MustCompile(`\bghp_`),
		regexp.MustCompile(`\bgho_`),
		regexp.MustCompile(`\bgithub_pat_`),
		regexp.MustCompile(`\bAIza`),
		regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		regexp.MustCompile(`\bASIA[0-9A-Z]{16}\b`),
		regexp.MustCompile(`\bxox[baprs]-`),
		regexp.MustCompile(`\bglpat-`),
		regexp.MustCompile(`\bhf_`),
		regexp.MustCompile(`\bnpm_`),
		regexp.MustCompile(`(?i)\bBearer\s+\S{6,}`),
		regexp.MustCompile(`(?i)\bBasic\s+[A-Za-z0-9+/=]{8,}`),
		regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}`),
	}

	autoLaunchCmdAllowlist = map[string]bool{
		"agy":    true,
		"agx":    true,
		"agxy":   true,
		"claude": true,
		"codex":  true,
		"pi":     true,
	}

	disallowedPureShells = map[string]bool{
		"pwsh":       true,
		"powershell": true,
		"cmd":        true,
		"bash":       true,
		"sh":         true,
		"zsh":        true,
		"fish":       true,
		"dash":       true,
		"ash":        true,
		"ksh":        true,
		"csh":        true,
		"tcsh":       true,
		"nu":         true,
		"wsl":        true,
		"wslhost":    true,
		"wslrelay":   true,
		"ssh":        true,
		"sshd":       true,
		"ssh-agent":  true,
		"conhost":    true,
	}

	crossBoundaryProcs = map[string]bool{
		"wsl":         true,
		"wslhost":     true,
		"wslrelay":    true,
		"ssh":         true,
		"sshd":        true,
		"ssh-agent":   true,
		"plink":       true,
		"mosh-client": true,
		"docker":      true,
		"kubectl":     true,
	}

	shellExecutables = map[string]bool{
		"pwsh":       true,
		"powershell": true,
		"cmd":        true,
		"bash":       true,
		"zsh":        true,
		"sh":         true,
		"fish":       true,
		"dash":       true,
		"ash":        true,
		"ksh":        true,
		"nu":         true,
	}

	forbiddenLaunchFlags = map[string]bool{
		"--eval":                 true,
		"-e":                     true,
		"--exec":                 true,
		"--mcp-config":           true,
		"--system-prompt":        true,
		"--append-system-prompt": true,
		"--shell":                true,
		"--init-script":          true,
		"--env":                  true,
		"--header":               true,
		"-h":                     false, // -h is help, NOT header; -H is handled case-sensitively
	}
)

func newAgySessionMetaStore(path string) *agySessionMetaStore {
	if strings.TrimSpace(path) == "" {
		path = filepath.Join(stateRootDir(), "agy-session-meta.json")
	}
	s := &agySessionMetaStore{
		path:             path,
		entries:          make(map[string]SessionMetaRecord),
		procTreeNegCache: make(map[uint64]int64),
	}
	s.loadLocked()
	return s
}

func procTreeNegCacheKey(wtPID, agentPID uint32) uint64 {
	return (uint64(wtPID) << 32) | uint64(agentPID)
}

func (s *agySessionMetaStore) IsProcTreeNegCached(wtPID, agentPID uint32, nowMs int64) bool {
	if s == nil || agentPID == 0 {
		return false
	}
	s.mu.RLock()
	exp, ok := s.procTreeNegCache[procTreeNegCacheKey(wtPID, agentPID)]
	s.mu.RUnlock()
	return ok && exp > nowMs
}

func (s *agySessionMetaStore) MarkProcTreeNegCached(wtPID, agentPID uint32, nowMs int64) {
	if s == nil || agentPID == 0 {
		return
	}
	s.mu.Lock()
	if s.procTreeNegCache == nil {
		s.procTreeNegCache = make(map[uint64]int64)
	}
	if len(s.procTreeNegCache) >= maxProcTreeNegCacheSize {
		for k, exp := range s.procTreeNegCache {
			if exp <= nowMs {
				delete(s.procTreeNegCache, k)
			}
		}
		if len(s.procTreeNegCache) >= maxProcTreeNegCacheSize {
			s.procTreeNegCache = make(map[uint64]int64)
		}
	}
	s.procTreeNegCache[procTreeNegCacheKey(wtPID, agentPID)] = nowMs + procTreeNegCacheTTLMs
	s.mu.Unlock()
}

func normalizeMetaProvider(prov string) string {
	switch strings.ToLower(strings.TrimSpace(prov)) {
	case providerAgy, providerAgyDesktop:
		return providerAgy
	case providerClaude:
		return providerClaude
	case providerCodex:
		return providerCodex
	case providerPi:
		return providerPi
	default:
		return ""
	}
}

func cwdSourcePriority(src string) int {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case cwdSourceManual:
		return 50
	case cwdSourceHook, cwdSourceTranscript:
		return 35
	case cwdSourceAPI:
		return 20
	case cwdSourceTab:
		return 10
	default:
		return 0
	}
}

func launchSourcePriority(src string) int {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case launchSourceManual:
		return 50
	case launchSourceAPI:
		return 30
	case launchSourceEnv:
		return 20
	case launchSourceProcTree:
		return 10
	default:
		return 0
	}
}

func canonicalSessionMetaKey(convID string, wtPID uint32) string {
	cid := strings.TrimSpace(convID)
	if isValidConvID(cid) {
		prov, raw := splitConvID(cid)
		if prov == providerAgyDesktop {
			return "conv:" + raw
		}
		return queueSessionKey(cid, 0)
	}
	if wtPID > 0 {
		return queueSessionKey("", wtPID)
	}
	return ""
}

func legacyAgyDesktopMetaKey(convID string) string {
	cid := strings.TrimSpace(convID)
	if !isValidConvID(cid) {
		return ""
	}
	prov, raw := splitConvID(cid)
	if prov == providerAgyDesktop || prov == providerAgy {
		return "conv:" + providerAgyDesktop + ":" + raw
	}
	return ""
}

func cloneStrings(src []string) []string {
	if len(src) == 0 {
		return nil
	}
	dst := make([]string, len(src))
	copy(dst, src)
	return dst
}

func cloneSessionMetaRecord(rec SessionMetaRecord) SessionMetaRecord {
	rec.LaunchArgs = cloneStrings(rec.LaunchArgs)
	return rec
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sessionMetaContentEqual(a, b SessionMetaRecord) bool {
	return a.Provider == b.Provider &&
		a.Cwd == b.Cwd &&
		a.CwdSource == b.CwdSource &&
		a.LaunchCmd == b.LaunchCmd &&
		a.LaunchSource == b.LaunchSource &&
		stringSlicesEqual(a.LaunchArgs, b.LaunchArgs)
}

func shouldReplaceCwd(cur SessionMetaRecord, newCwd, newSrc string, newAt int64) bool {
	if newCwd == "" {
		return false
	}
	newPrio := cwdSourcePriority(newSrc)
	if newPrio == 0 {
		return false
	}
	if cur.Cwd == "" {
		return true
	}
	curPrio := cwdSourcePriority(cur.CwdSource)
	if newPrio > curPrio {
		return true
	}
	if newPrio < curPrio {
		return false
	}
	return newAt >= cur.CwdUpdatedAt
}

func shouldReplaceLaunch(cur SessionMetaRecord, newCmd string, newSrc string, newAt int64) bool {
	if newCmd == "" {
		return false
	}
	newPrio := launchSourcePriority(newSrc)
	if newPrio == 0 {
		return false
	}
	if cur.LaunchCmd == "" {
		return true
	}
	curPrio := launchSourcePriority(cur.LaunchSource)
	if newPrio > curPrio {
		return true
	}
	if newPrio < curPrio {
		return false
	}
	return newAt >= cur.LaunchUpdatedAt
}

func mergeSessionMetaRecords(base, incoming SessionMetaRecord, targetProv string, allowLaunch bool) SessionMetaRecord {
	out := cloneSessionMetaRecord(base)
	if normTarget := normalizeMetaProvider(targetProv); normTarget != "" {
		out.Provider = normTarget
	} else if out.Provider == "" {
		out.Provider = normalizeMetaProvider(incoming.Provider)
	}
	if incoming.Cwd != "" && shouldReplaceCwd(out, incoming.Cwd, incoming.CwdSource, incoming.CwdUpdatedAt) {
		out.Cwd = incoming.Cwd
		out.CwdSource = incoming.CwdSource
		out.CwdUpdatedAt = incoming.CwdUpdatedAt
	}
	if allowLaunch && incoming.LaunchCmd != "" && shouldReplaceLaunch(out, incoming.LaunchCmd, incoming.LaunchSource, incoming.LaunchUpdatedAt) {
		out.LaunchCmd = incoming.LaunchCmd
		out.LaunchArgs = cloneStrings(incoming.LaunchArgs)
		out.LaunchSource = incoming.LaunchSource
		out.LaunchUpdatedAt = incoming.LaunchUpdatedAt
	}
	if incoming.UpdatedAt > out.UpdatedAt {
		out.UpdatedAt = incoming.UpdatedAt
	}
	return out
}

func (s *agySessionMetaStore) loadLocked() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var disk sessionMetaDisk
	if err := json.Unmarshal(raw, &disk); err != nil || disk.Entries == nil {
		return
	}
	nowMs := time.Now().UnixMilli()
	for rawKey, rec := range disk.Entries {
		k := strings.TrimSpace(rawKey)
		if k == "" {
			continue
		}
		// Canonicalize legacy conv:agy-desktop:<rawID> -> conv:<rawID> on load.
		var convProv string
		if strings.HasPrefix(k, "conv:") {
			cid := strings.TrimPrefix(k, "conv:")
			if !isValidConvID(cid) {
				continue
			}
			p, rawID := splitConvID(cid)
			if p == providerAgyDesktop {
				k = "conv:" + rawID
			}
			convProv = normalizeMetaProvider(p)
		} else if strings.HasPrefix(k, "pid:") {
			v, perr := strconv.ParseUint(strings.TrimPrefix(k, "pid:"), 10, 32)
			if perr != nil || v == 0 {
				continue
			}
		} else {
			continue
		}

		cleanRec := SessionMetaRecord{
			Provider:  normalizeMetaProvider(rec.Provider),
			UpdatedAt: rec.UpdatedAt,
		}
		if cleanRec.Provider == "" && convProv != "" {
			cleanRec.Provider = convProv
		}
		if cleanRec.UpdatedAt <= 0 {
			cleanRec.UpdatedAt = nowMs
		}
		if cleanCwd := sanitizeStoredCwd(rec.Cwd); cleanCwd != "" && cwdSourcePriority(rec.CwdSource) > 0 {
			cleanRec.Cwd = cleanCwd
			cleanRec.CwdSource = strings.ToLower(strings.TrimSpace(rec.CwdSource))
			cleanRec.CwdUpdatedAt = rec.CwdUpdatedAt
		}
		if strings.TrimSpace(rec.LaunchCmd) != "" && launchSourcePriority(rec.LaunchSource) > 0 {
			src := strings.ToLower(strings.TrimSpace(rec.LaunchSource))
			if safeCmd, safeArgs, verr := sanitizeAndValidateLaunchSpec(cleanRec.Provider, src, rec.LaunchCmd, rec.LaunchArgs); verr == nil {
				cleanRec.LaunchCmd = safeCmd
				cleanRec.LaunchArgs = safeArgs
				cleanRec.LaunchSource = src
				cleanRec.LaunchUpdatedAt = rec.LaunchUpdatedAt
			}
		}
		if cleanRec.Cwd == "" && cleanRec.LaunchCmd == "" {
			continue
		}
		if existing, exists := s.entries[k]; exists {
			allowLaunch := cleanRec.Provider == "" || existing.Provider == "" || cleanRec.Provider == existing.Provider
			s.entries[k] = mergeSessionMetaRecords(existing, cleanRec, existing.Provider, allowLaunch)
		} else {
			s.entries[k] = cleanRec
		}
	}
	s.evictLRULocked()
}

func (s *agySessionMetaStore) evictLRULocked() {
	if len(s.entries) <= maxSessionMetaEntries {
		return
	}
	type candidate struct {
		key       string
		tier      int // 0: pid:*, 1: non-manual conv:*, 2: manual conv:*
		updatedAt int64
	}
	list := make([]candidate, 0, len(s.entries))
	for k, rec := range s.entries {
		tier := 1
		if strings.HasPrefix(k, "pid:") {
			tier = 0
		} else if rec.CwdSource == cwdSourceManual || rec.LaunchSource == launchSourceManual {
			tier = 2
		}
		list = append(list, candidate{
			key:       k,
			tier:      tier,
			updatedAt: rec.UpdatedAt,
		})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].tier != list[j].tier {
			return list[i].tier < list[j].tier
		}
		if list[i].updatedAt != list[j].updatedAt {
			return list[i].updatedAt < list[j].updatedAt
		}
		return list[i].key < list[j].key
	})
	drop := len(s.entries) - maxSessionMetaEntries
	for i := 0; i < drop && i < len(list); i++ {
		delete(s.entries, list[i].key)
	}
}

func (s *agySessionMetaStore) snapshotForPersistLocked() (gen uint64, data []byte, ok bool) {
	s.evictLRULocked()
	disk := sessionMetaDisk{
		Version: 1,
		Entries: s.entries,
	}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return 0, nil, false
	}
	s.gen++
	return s.gen, append(raw, '\n'), true
}

func (s *agySessionMetaStore) persistSnapshot(gen uint64, data []byte) {
	if s == nil || len(data) == 0 || strings.TrimSpace(s.path) == "" {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	if gen <= s.persistedGen {
		return
	}
	if err := atomicWriteFile(s.path, data); err == nil {
		s.persistedGen = gen
	}
}

// Get reads the effective metadata for (convID, wtPID) under pure RLock with zero disk writes.
func (s *agySessionMetaStore) Get(convID string, wtPID uint32) (SessionMetaRecord, bool) {
	if s == nil {
		return SessionMetaRecord{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	var (
		rec      SessionMetaRecord
		found    bool
		convProv string
	)
	if isValidConvID(convID) {
		p, _ := splitConvID(convID)
		convProv = normalizeMetaProvider(p)
		if key := canonicalSessionMetaKey(convID, 0); key != "" {
			if r, ok := s.entries[key]; ok {
				rec = cloneSessionMetaRecord(r)
				found = true
			}
		}
		if !found {
			if legKey := legacyAgyDesktopMetaKey(convID); legKey != "" {
				if r, ok := s.entries[legKey]; ok {
					rec = cloneSessionMetaRecord(r)
					found = true
				}
			}
		}
	}
	if wtPID > 0 {
		if pidKey := queueSessionKey("", wtPID); pidKey != "" {
			if pRec, ok := s.entries[pidKey]; ok {
				if !found {
					if convProv == "" || pRec.Provider == "" || normalizeMetaProvider(pRec.Provider) == convProv {
						rec = cloneSessionMetaRecord(pRec)
						found = true
					} else if pRec.Cwd != "" {
						// Different provider on the same tab: only CWD can be read, never launch command.
						rec = SessionMetaRecord{
							Provider:     convProv,
							Cwd:          pRec.Cwd,
							CwdSource:    pRec.CwdSource,
							CwdUpdatedAt: pRec.CwdUpdatedAt,
							UpdatedAt:    pRec.UpdatedAt,
						}
						found = true
					}
				} else {
					allowLaunch := pRec.Provider == "" || convProv == "" || normalizeMetaProvider(pRec.Provider) == convProv
					rec = mergeSessionMetaRecords(rec, pRec, convProv, allowLaunch)
				}
			}
		}
	}
	return rec, found
}

// HasLaunchAtOrAbove checks under pure RLock whether stored launch metadata already meets or exceeds minSource priority.
func (s *agySessionMetaStore) HasLaunchAtOrAbove(convID string, wtPID uint32, minSource string) bool {
	if s == nil {
		return false
	}
	rec, ok := s.Get(convID, wtPID)
	if !ok || rec.LaunchCmd == "" {
		return false
	}
	return launchSourcePriority(rec.LaunchSource) >= launchSourcePriority(minSource)
}

// BuildResumeMetaView computes the API ResumeMetaView under pure RLock with zero disk writes.
func (s *agySessionMetaStore) BuildResumeMetaView(convID string, wtPID uint32, fallbackCwd, fallbackCwdSource string) ResumeMetaView {
	var view ResumeMetaView
	var rec SessionMetaRecord
	if s != nil {
		rec, _ = s.Get(convID, wtPID)
	}
	effCwd := rec.Cwd
	effCwdSrc := rec.CwdSource
	if cleanFB := sanitizeStoredCwd(fallbackCwd); cleanFB != "" && cwdSourcePriority(fallbackCwdSource) > 0 {
		if effCwd == "" || cwdSourcePriority(fallbackCwdSource) > cwdSourcePriority(effCwdSrc) {
			effCwd = cleanFB
			effCwdSrc = strings.ToLower(strings.TrimSpace(fallbackCwdSource))
		}
	}
	if effCwd != "" {
		view.ResumeCwd = effCwd
		view.ResumeCwdSource = effCwdSrc
	}
	if rec.LaunchCmd != "" {
		view.ResumeCmd = rec.LaunchCmd
		view.ResumeCmdSource = rec.LaunchSource
		if len(rec.LaunchArgs) > 0 {
			view.ResumeArgsList = cloneStrings(rec.LaunchArgs)
			view.ResumeArgs = strings.Join(rec.LaunchArgs, " ")
		}
	}
	view.ResumeLocked = rec.CwdSource == cwdSourceManual || rec.LaunchSource == launchSourceManual
	return view
}

// Upsert merges CWD and/or Launch metadata according to source priorities.
// Deep-compares content to avoid redundant disk writes when nothing changed.
func (s *agySessionMetaStore) Upsert(convID string, wtPID uint32, upd SessionMetaUpdate) bool {
	if s == nil {
		return false
	}
	key := canonicalSessionMetaKey(convID, wtPID)
	if key == "" {
		return false
	}
	nowMs := time.Now().UnixMilli()

	normProv := normalizeMetaProvider(upd.Provider)
	if normProv == "" && isValidConvID(convID) {
		p, _ := splitConvID(convID)
		normProv = normalizeMetaProvider(p)
	}

	cleanCwd := sanitizeStoredCwd(upd.Cwd)
	cwdSrc := strings.ToLower(strings.TrimSpace(upd.CwdSource))
	if cwdSourcePriority(cwdSrc) == 0 {
		cleanCwd = ""
	}
	cwdAt := upd.CwdUpdatedAt
	if cwdAt <= 0 {
		cwdAt = nowMs
	}

	var (
		safeCmd   string
		safeArgs  []string
		launchSrc string
		launchAt  int64
		hasLaunch bool
	)
	if upd.HasLaunch || strings.TrimSpace(upd.LaunchCmd) != "" {
		launchSrc = strings.ToLower(strings.TrimSpace(upd.LaunchSource))
		if launchSourcePriority(launchSrc) > 0 {
			if sc, sa, err := sanitizeAndValidateLaunchSpec(normProv, launchSrc, upd.LaunchCmd, upd.LaunchArgs); err == nil {
				safeCmd = sc
				safeArgs = sa
				hasLaunch = true
				launchAt = upd.LaunchUpdatedAt
				if launchAt <= 0 {
					launchAt = nowMs
				}
			}
		}
	}
	if cleanCwd == "" && !hasLaunch {
		return false
	}

	legKey := ""
	if isValidConvID(convID) {
		lk := legacyAgyDesktopMetaKey(convID)
		if lk != "" && lk != key {
			legKey = lk
		}
	}

	s.mu.Lock()
	cur, existed := s.entries[key]
	migratedLegacy := false
	if legKey != "" {
		if legRec, hasLeg := s.entries[legKey]; hasLeg {
			delete(s.entries, legKey)
			migratedLegacy = true
			if !existed {
				cur = legRec
				existed = true
			} else {
				allowLaunch := legRec.Provider == "" || cur.Provider == "" || normalizeMetaProvider(legRec.Provider) == normalizeMetaProvider(cur.Provider)
				cur = mergeSessionMetaRecords(cur, legRec, cur.Provider, allowLaunch)
			}
		}
	}

	next := cloneSessionMetaRecord(cur)
	if normProv != "" && (next.Provider == "" || strings.HasPrefix(key, "conv:")) {
		next.Provider = normProv
	}
	if cleanCwd != "" && shouldReplaceCwd(cur, cleanCwd, cwdSrc, cwdAt) {
		next.Cwd = cleanCwd
		next.CwdSource = cwdSrc
		next.CwdUpdatedAt = cwdAt
	}
	if hasLaunch && shouldReplaceLaunch(cur, safeCmd, launchSrc, launchAt) {
		next.LaunchCmd = safeCmd
		next.LaunchArgs = cloneStrings(safeArgs)
		next.LaunchSource = launchSrc
		next.LaunchUpdatedAt = launchAt
		if normProv != "" {
			next.Provider = normProv
		}
	}

	if existed && !migratedLegacy && sessionMetaContentEqual(cur, next) {
		// Refresh timestamps in memory only if identical source & content came with newer timestamp,
		// without triggering disk write amplification.
		if cleanCwd != "" && cur.Cwd == cleanCwd && cur.CwdSource == cwdSrc && cwdAt > cur.CwdUpdatedAt {
			cur.CwdUpdatedAt = cwdAt
			s.entries[key] = cur
		}
		if hasLaunch && cur.LaunchCmd == safeCmd && cur.LaunchSource == launchSrc &&
			stringSlicesEqual(cur.LaunchArgs, safeArgs) && launchAt > cur.LaunchUpdatedAt {
			cur.LaunchUpdatedAt = launchAt
			s.entries[key] = cur
		}
		s.mu.Unlock()
		return false
	}
	if next.Cwd == "" && next.LaunchCmd == "" {
		s.mu.Unlock()
		return false
	}

	next.UpdatedAt = nowMs
	s.entries[key] = next
	gen, data, ok := s.snapshotForPersistLocked()
	s.mu.Unlock()

	if ok {
		s.persistSnapshot(gen, data)
	}
	return true
}

func (s *agySessionMetaStore) UpsertCwd(convID string, wtPID uint32, provider, cwd, source string, updatedAt int64) bool {
	return s.Upsert(convID, wtPID, SessionMetaUpdate{
		Provider:     provider,
		Cwd:          cwd,
		CwdSource:    source,
		CwdUpdatedAt: updatedAt,
	})
}

func (s *agySessionMetaStore) UpsertLaunch(convID string, wtPID uint32, provider, rawCmd string, rawArgs []string, source string, updatedAt int64) bool {
	return s.Upsert(convID, wtPID, SessionMetaUpdate{
		Provider:        provider,
		LaunchCmd:       rawCmd,
		LaunchArgs:      rawArgs,
		LaunchSource:    source,
		LaunchUpdatedAt: updatedAt,
		HasLaunch:       true,
	})
}

// MigratePIDToConv merges `pid:<wtPID>` metadata into canonical `conv:<convID>` and deletes `pid:<wtPID>`.
// Launch command/args are migrated ONLY when providers match (strict same-provider constraint);
// cross-provider tabs only migrate CWD by priority.
func (s *agySessionMetaStore) MigratePIDToConv(convID string, wtPID uint32, targetProvider string) bool {
	if s == nil || !isValidConvID(convID) || wtPID == 0 {
		return false
	}
	convKey := canonicalSessionMetaKey(convID, 0)
	pidKey := queueSessionKey("", wtPID)
	if convKey == "" || pidKey == "" {
		return false
	}
	normTarget := normalizeMetaProvider(targetProvider)
	if normTarget == "" {
		p, _ := splitConvID(convID)
		normTarget = normalizeMetaProvider(p)
	}
	legKey := legacyAgyDesktopMetaKey(convID)
	if legKey == convKey {
		legKey = ""
	}
	nowMs := time.Now().UnixMilli()

	s.mu.Lock()
	pidRec, hasPID := s.entries[pidKey]
	if !hasPID {
		s.mu.Unlock()
		return false
	}
	delete(s.entries, pidKey)

	convRec, hasConv := s.entries[convKey]
	if legKey != "" {
		if legRec, hasLeg := s.entries[legKey]; hasLeg {
			delete(s.entries, legKey)
			if !hasConv {
				convRec = legRec
				hasConv = true
			} else {
				allowLegLaunch := legRec.Provider == "" || convRec.Provider == "" || normalizeMetaProvider(legRec.Provider) == normalizeMetaProvider(convRec.Provider)
				convRec = mergeSessionMetaRecords(convRec, legRec, normTarget, allowLegLaunch)
			}
		}
	}

	// Enforce strict same-provider constraint for LaunchCmd/LaunchArgs migration.
	allowLaunch := pidRec.Provider == "" || (normTarget != "" && normalizeMetaProvider(pidRec.Provider) == normTarget)
	if allowLaunch && pidRec.LaunchCmd != "" {
		if safeCmd, safeArgs, err := sanitizeAndValidateLaunchSpec(normTarget, pidRec.LaunchSource, pidRec.LaunchCmd, pidRec.LaunchArgs); err == nil {
			pidRec.LaunchCmd = safeCmd
			pidRec.LaunchArgs = safeArgs
		} else {
			allowLaunch = false
		}
	}

	merged := mergeSessionMetaRecords(convRec, pidRec, normTarget, allowLaunch)
	if merged.Cwd != "" || merged.LaunchCmd != "" {
		merged.UpdatedAt = nowMs
		s.entries[convKey] = merged
	}
	gen, data, ok := s.snapshotForPersistLocked()
	s.mu.Unlock()

	if ok {
		s.persistSnapshot(gen, data)
	}
	return true
}

// ClearManualLock clears any manual-locked CWD and/or LaunchCmd on convID, keeping non-manual fields intact.
func (s *agySessionMetaStore) ClearManualLock(convID string) bool {
	if s == nil || !isValidConvID(convID) {
		return false
	}
	convKey := canonicalSessionMetaKey(convID, 0)
	if convKey == "" {
		return false
	}
	legKey := legacyAgyDesktopMetaKey(convID)
	if legKey == convKey {
		legKey = ""
	}
	nowMs := time.Now().UnixMilli()

	s.mu.Lock()
	cur, ok := s.entries[convKey]
	migratedLegacy := false
	if legKey != "" {
		if legRec, hasLeg := s.entries[legKey]; hasLeg {
			delete(s.entries, legKey)
			migratedLegacy = true
			if !ok {
				cur = legRec
				ok = true
			} else {
				cur = mergeSessionMetaRecords(cur, legRec, cur.Provider, true)
			}
		}
	}
	if !ok {
		s.mu.Unlock()
		return false
	}

	changed := migratedLegacy
	if cur.CwdSource == cwdSourceManual {
		cur.Cwd = ""
		cur.CwdSource = ""
		cur.CwdUpdatedAt = 0
		changed = true
	}
	if cur.LaunchSource == launchSourceManual {
		cur.LaunchCmd = ""
		cur.LaunchArgs = nil
		cur.LaunchSource = ""
		cur.LaunchUpdatedAt = 0
		changed = true
	}
	if !changed {
		s.mu.Unlock()
		return false
	}

	if cur.Cwd == "" && cur.LaunchCmd == "" {
		delete(s.entries, convKey)
	} else {
		cur.UpdatedAt = nowMs
		s.entries[convKey] = cur
	}
	gen, data, snapOK := s.snapshotForPersistLocked()
	s.mu.Unlock()

	if snapOK {
		s.persistSnapshot(gen, data)
	}
	return true
}

func downgradeManualCwdSource(src string) string {
	if strings.EqualFold(strings.TrimSpace(src), cwdSourceManual) {
		return cwdSourceAPI
	}
	return src
}

func downgradeManualLaunchSource(src string) string {
	if strings.EqualFold(strings.TrimSpace(src), launchSourceManual) {
		return launchSourceAPI
	}
	return src
}

// CloneForClear copies non-manual metadata (downgrading manual -> api) from oldConvID onto pid:<newWtPID>
// when a user executes /clear on the same provider. Cross-provider clones are rejected.
func (s *agySessionMetaStore) CloneForClear(oldConvID string, newWtPID uint32, provider string) bool {
	if s == nil || !isValidConvID(oldConvID) || newWtPID == 0 {
		return false
	}
	oldKey := canonicalSessionMetaKey(oldConvID, 0)
	pidKey := queueSessionKey("", newWtPID)
	if oldKey == "" || pidKey == "" {
		return false
	}
	oldProvRaw, _ := splitConvID(oldConvID)
	normOld := normalizeMetaProvider(oldProvRaw)
	normTarget := normalizeMetaProvider(provider)
	if normTarget == "" {
		normTarget = normOld
	}
	legKey := legacyAgyDesktopMetaKey(oldConvID)
	if legKey == oldKey {
		legKey = ""
	}
	nowMs := time.Now().UnixMilli()

	s.mu.Lock()
	oldRec, ok := s.entries[oldKey]
	if !ok && legKey != "" {
		oldRec, ok = s.entries[legKey]
	}
	if !ok {
		s.mu.Unlock()
		return false
	}
	srcProv := normalizeMetaProvider(oldRec.Provider)
	if srcProv == "" {
		srcProv = normOld
	}
	if srcProv != "" && normTarget != "" && srcProv != normTarget {
		s.mu.Unlock()
		return false
	}

	cloned := SessionMetaRecord{
		Provider:  normTarget,
		UpdatedAt: nowMs,
	}
	if oldRec.Cwd != "" {
		cloned.Cwd = oldRec.Cwd
		cloned.CwdSource = downgradeManualCwdSource(oldRec.CwdSource)
		cloned.CwdUpdatedAt = nowMs
	}
	if oldRec.LaunchCmd != "" {
		cloned.LaunchCmd = oldRec.LaunchCmd
		cloned.LaunchArgs = cloneStrings(oldRec.LaunchArgs)
		cloned.LaunchSource = downgradeManualLaunchSource(oldRec.LaunchSource)
		cloned.LaunchUpdatedAt = nowMs
	}
	if cloned.Cwd == "" && cloned.LaunchCmd == "" {
		s.mu.Unlock()
		return false
	}

	if prevPID, hasPrev := s.entries[pidKey]; hasPrev && sessionMetaContentEqual(prevPID, cloned) {
		s.mu.Unlock()
		return false
	}
	s.entries[pidKey] = cloned
	gen, data, snapOK := s.snapshotForPersistLocked()
	s.mu.Unlock()

	if snapOK {
		s.persistSnapshot(gen, data)
	}
	return true
}

// CloneToConvIfUnset inherits metadata from oldConvID to newConvID during same-provider SessionStart /clear
// transitions, downgrading manual locks to api and never overwriting higher-priority fields on newConvID.
func (s *agySessionMetaStore) CloneToConvIfUnset(oldConvID, newConvID, provider string) bool {
	if s == nil || !isValidConvID(oldConvID) || !isValidConvID(newConvID) || oldConvID == newConvID {
		return false
	}
	oldKey := canonicalSessionMetaKey(oldConvID, 0)
	newKey := canonicalSessionMetaKey(newConvID, 0)
	if oldKey == "" || newKey == "" || oldKey == newKey {
		return false
	}
	oldProvRaw, _ := splitConvID(oldConvID)
	newProvRaw, _ := splitConvID(newConvID)
	normOld := normalizeMetaProvider(oldProvRaw)
	normNew := normalizeMetaProvider(provider)
	if normNew == "" {
		normNew = normalizeMetaProvider(newProvRaw)
	}
	if normOld != "" && normNew != "" && normOld != normNew {
		return false
	}
	legOld := legacyAgyDesktopMetaKey(oldConvID)
	if legOld == oldKey {
		legOld = ""
	}
	nowMs := time.Now().UnixMilli()

	s.mu.Lock()
	oldRec, ok := s.entries[oldKey]
	if !ok && legOld != "" {
		oldRec, ok = s.entries[legOld]
	}
	if !ok {
		s.mu.Unlock()
		return false
	}
	srcProv := normalizeMetaProvider(oldRec.Provider)
	if srcProv == "" {
		srcProv = normOld
	}
	if srcProv != "" && normNew != "" && srcProv != normNew {
		s.mu.Unlock()
		return false
	}

	cloned := SessionMetaRecord{
		Provider:  normNew,
		UpdatedAt: nowMs,
	}
	if oldRec.Cwd != "" {
		cloned.Cwd = oldRec.Cwd
		cloned.CwdSource = downgradeManualCwdSource(oldRec.CwdSource)
		cloned.CwdUpdatedAt = nowMs
	}
	if oldRec.LaunchCmd != "" {
		cloned.LaunchCmd = oldRec.LaunchCmd
		cloned.LaunchArgs = cloneStrings(oldRec.LaunchArgs)
		cloned.LaunchSource = downgradeManualLaunchSource(oldRec.LaunchSource)
		cloned.LaunchUpdatedAt = nowMs
	}
	if cloned.Cwd == "" && cloned.LaunchCmd == "" {
		s.mu.Unlock()
		return false
	}

	existing, hasNew := s.entries[newKey]
	merged := mergeSessionMetaRecords(existing, cloned, normNew, true)
	if hasNew && sessionMetaContentEqual(existing, merged) {
		s.mu.Unlock()
		return false
	}
	merged.UpdatedAt = nowMs
	s.entries[newKey] = merged
	gen, data, snapOK := s.snapshotForPersistLocked()
	s.mu.Unlock()

	if snapOK {
		s.persistSnapshot(gen, data)
	}
	return true
}

// ClearPIDLaunch removes any LaunchCmd/LaunchArgs and stale Provider stored under pid:<wtPID> (preserving CWD if any).
// Called by resetTabForNewAgent so switching CLIs in the same tab never leaks the old CLI's launch command or provider.
func (s *agySessionMetaStore) ClearPIDLaunch(wtPID uint32) bool {
	if s == nil || wtPID == 0 {
		return false
	}
	pidKey := queueSessionKey("", wtPID)
	if pidKey == "" {
		return false
	}
	nowMs := time.Now().UnixMilli()

	s.mu.Lock()
	cur, ok := s.entries[pidKey]
	if !ok || (cur.LaunchCmd == "" && len(cur.LaunchArgs) == 0 && cur.LaunchSource == "" && cur.Provider == "") {
		s.mu.Unlock()
		return false
	}
	cur.Provider = ""
	cur.LaunchCmd = ""
	cur.LaunchArgs = nil
	cur.LaunchSource = ""
	cur.LaunchUpdatedAt = 0
	if cur.Cwd == "" {
		delete(s.entries, pidKey)
	} else {
		cur.UpdatedAt = nowMs
		s.entries[pidKey] = cur
	}
	gen, data, snapOK := s.snapshotForPersistLocked()
	s.mu.Unlock()

	if snapOK {
		s.persistSnapshot(gen, data)
	}
	return true
}

// PruneDeadPIDs removes orphaned `pid:<wtPID>` entries whose processes have exited.
// Process liveness probes execute strictly outside s.mu.
func (s *agySessionMetaStore) PruneDeadPIDs(livePIDs map[uint32]bool) int {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	var candidates []uint32
	for k := range s.entries {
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
	s.mu.RUnlock()

	if len(candidates) == 0 {
		return 0
	}
	var deadKeys []string
	for _, pid := range candidates {
		if !sessionMetaIsProcessAliveFn(pid) {
			deadKeys = append(deadKeys, queueSessionKey("", pid))
		}
	}
	if len(deadKeys) == 0 {
		return 0
	}

	s.mu.Lock()
	removed := 0
	for _, k := range deadKeys {
		if _, ok := s.entries[k]; ok {
			delete(s.entries, k)
			removed++
		}
	}
	if removed == 0 {
		s.mu.Unlock()
		return 0
	}
	gen, data, snapOK := s.snapshotForPersistLocked()
	s.mu.Unlock()

	if snapOK {
		s.persistSnapshot(gen, data)
	}
	return removed
}

// ============================================================================
// Dual-Stage Fail-Closed Security Gate & Safe Shell Quoting
// ============================================================================

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func hasForbiddenUnicodeShellChar(s string) bool {
	return strings.ContainsAny(s, forbiddenUnicodeShellChars)
}

func hasForbiddenCmdMeta(s string) bool {
	return strings.ContainsAny(s, ";|&`$%^(){}[]<>?*~!#\"'") || hasForbiddenUnicodeShellChar(s)
}

func hasForbiddenArgMeta(s string) bool {
	return strings.ContainsAny(s, ";|&`$%^(){}<>#\"'!") || hasForbiddenUnicodeShellChar(s)
}

func containsSensitiveLaunchValue(s string) bool {
	if s == "" {
		return false
	}
	if sensitiveKeyValueRe.MatchString(s) {
		return true
	}
	for _, re := range sensitiveValueRes {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

func isForbiddenLaunchFlag(rawFlag string) bool {
	if len(rawFlag) >= 2 && rawFlag[0] == '-' && rawFlag[1] != '-' && (rawFlag[1] == 'H' || rawFlag[1] == 'e') {
		return true
	}
	lower := strings.ToLower(rawFlag)
	return forbiddenLaunchFlags[lower]
}

func isGluedShortForbiddenFlag(rawFlag string) bool {
	return len(rawFlag) > 2 && rawFlag[0] == '-' && rawFlag[1] != '-' && (rawFlag[1] == 'H' || rawFlag[1] == 'e')
}

// hasForbiddenCodexSubcommand checks whether the first non-flag positional argument for Codex
// is a forbidden non-interactive subcommand (`exec` / `e`). Must be called BEFORE
// stripSessionAndEphemeralArgs so dangling positional stripping cannot mask `codex exec`.
func hasForbiddenCodexSubcommand(provider string, args []string) bool {
	if normalizeMetaProvider(provider) != providerCodex {
		return false
	}
	for i := 0; i < len(args); i++ {
		raw := strings.TrimSpace(args[i])
		if raw == "" {
			continue
		}
		if raw == "--" {
			return false
		}
		if strings.HasPrefix(raw, "-") {
			if !strings.Contains(raw, "=") && flagTakesSeparateValue(providerCodex, raw) && i+1 < len(args) && !strings.HasPrefix(strings.TrimSpace(args[i+1]), "-") {
				i++
			}
			continue
		}
		lower := strings.ToLower(raw)
		return lower == "exec" || lower == "e"
	}
	return false
}

func isSensitiveFlagName(rawFlag string) bool {
	return sensitiveFlagNameRe.MatchString(strings.TrimSpace(rawFlag))
}

func flagTakesSeparateValue(provider, rawFlag string) bool {
	f := strings.TrimSpace(rawFlag)
	if f == "" || !strings.HasPrefix(f, "-") || strings.Contains(f, "=") {
		return false
	}
	normProv := normalizeMetaProvider(provider)
	lower := strings.ToLower(f)
	if normProv == providerCodex && f == "-C" {
		return true
	}
	if providerFlagsWithValue(normProv)[lower] {
		return true
	}
	switch lower {
	case "--effort", "--reasoning-effort", "--thinking-level", "--thinking",
		"--approval-mode", "--permission-mode", "--sandbox", "-s",
		"--profile", "--model", "-m", "--config",
		"--provider", "--mode", "--tools", "--add-dir",
		"--cwd", "--dir", "--cd", "--agent", "--agents",
		"--settings", "--setting-sources", "--fallback-model",
		"--max-turns", "--allowed-tools", "--disallowed-tools",
		"--allowedtools", "--disallowedtools", "--betas",
		"--max-budget-usd", "--worktree", "-w", "--name", "-n",
		"--color", "--theme", "--output-format", "--input-format",
		"--log-file", "--ask-for-approval", "-a", "--image", "-i",
		"--output-last-message", "-o":
		return true
	}
	if normProv == providerCodex && (lower == "-c" || lower == "-p") {
		return true
	}
	return false
}

// sanitizeAndValidateLaunchSpec enforces dual-stage fail-closed validation on both storage
// and replay paths. Error messages NEVER echo raw command or argument contents.
func sanitizeAndValidateLaunchSpec(provider, source, rawCmd string, rawArgs []string) (string, []string, error) {
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return "", nil, errors.New("启动命令不能为空")
	}
	if len(cmd) > maxLaunchCmdLen {
		return "", nil, errors.New("启动命令长度超过上限")
	}
	if strings.HasPrefix(cmd, "-") {
		return "", nil, errors.New("启动命令不能以连字符开头")
	}
	if hasControlChar(cmd) || hasForbiddenCmdMeta(cmd) {
		return "", nil, errors.New("启动命令包含不允许的控制字符或 Shell 元字符")
	}
	if containsSensitiveLaunchValue(cmd) {
		return "", nil, errors.New("启动命令包含敏感凭据模式")
	}

	normProv := normalizeMetaProvider(provider)
	normSrc := strings.ToLower(strings.TrimSpace(source))
	isAutoSource := normSrc == launchSourceEnv || normSrc == launchSourceProcTree

	cmdBase := stripExeSuffix(cmd)
	for _, ext := range []string{".cmd", ".bat", ".ps1", ".sh"} {
		cmdBase = strings.TrimSuffix(cmdBase, ext)
	}
	if disallowedPureShells[cmdBase] {
		return "", nil, errors.New("不允许将纯 Shell 或远程桥接程序作为启动命令")
	}

	var safeCmd string
	if isAutoSource {
		if !autoLaunchCmdAllowlist[cmdBase] {
			return "", nil, errors.New("自动采集命令不在允许白名单内")
		}
		safeCmd = cmdBase
		cmdProv := inferLaunchProvider(safeCmd)
		if normProv != "" && cmdProv != normProv {
			return "", nil, errors.New("启动命令与会话 Provider 不匹配")
		}
	} else {
		if !safeManualCmdRe.MatchString(cmd) {
			return "", nil, errors.New("自定义启动命令包含不允许的字符")
		}
		safeCmd = cmd
		cmdProv := inferLaunchProvider(safeCmd)
		if normProv != "" && cmdProv != "" && cmdProv != normProv {
			return "", nil, errors.New("启动命令与会话 Provider 不匹配")
		}
	}

	if len(rawArgs) > maxLaunchArgTokens {
		return "", nil, errors.New("启动参数数量超过上限")
	}

	// For explicit API/manual input, fail closed immediately on any control char or shell metachar
	// anywhere in rawArgs so injection payloads can never be silently dropped.
	if !isAutoSource {
		totalRaw := 0
		for _, a := range rawArgs {
			if len(a) > maxLaunchArgTokenLen {
				return "", nil, errors.New("单个启动参数长度超过上限")
			}
			totalRaw += len(a)
			if totalRaw > maxLaunchArgsTotalLen {
				return "", nil, errors.New("启动参数总长度超过上限")
			}
			if hasControlChar(a) || hasForbiddenArgMeta(a) {
				return "", nil, errors.New("启动参数包含不允许的控制字符或 Shell 元字符")
			}
		}
	}

	if hasForbiddenCodexSubcommand(normProv, rawArgs) {
		return "", nil, errors.New("Codex 恢复模式禁止非交互子命令")
	}

	safeArgs := make([]string, 0, len(rawArgs))
	totalSafeLen := 0

	for i := 0; i < len(rawArgs); i++ {
		tok := strings.TrimSpace(rawArgs[i])
		if tok == "" {
			continue
		}

		if strings.HasPrefix(tok, "-") {
			// Handle --flag=value form
			if eqIdx := strings.IndexByte(tok, '='); eqIdx > 0 {
				flagPart := tok[:eqIdx]
				valPart := tok[eqIdx+1:]
				if isForbiddenLaunchFlag(flagPart) || isSensitiveFlagName(flagPart) {
					continue
				}
				if containsSensitiveLaunchValue(tok) || containsSensitiveLaunchValue(valPart) {
					continue
				}
				if len(tok) > maxLaunchArgTokenLen {
					return "", nil, errors.New("单个启动参数长度超过上限")
				}
				if hasControlChar(tok) || hasForbiddenArgMeta(tok) {
					return "", nil, errors.New("启动参数包含不允许的控制字符或 Shell 元字符")
				}
				totalSafeLen += len(tok)
				if totalSafeLen > maxLaunchArgsTotalLen {
					return "", nil, errors.New("启动参数总长度超过上限")
				}
				safeArgs = append(safeArgs, tok)
				continue
			}

			// Handle --flag [value] and glued short flag (-H..., -e...) forms
			hasNextVal := i+1 < len(rawArgs) && !strings.HasPrefix(strings.TrimSpace(rawArgs[i+1]), "-")
			if isForbiddenLaunchFlag(tok) || isSensitiveFlagName(tok) {
				if hasNextVal && !isGluedShortForbiddenFlag(tok) {
					i++
				}
				continue
			}

			if containsSensitiveLaunchValue(tok) {
				if hasNextVal && flagTakesSeparateValue(normProv, tok) {
					i++
				}
				continue
			}

			takesVal := flagTakesSeparateValue(normProv, tok)
			if hasNextVal {
				nextVal := strings.TrimSpace(rawArgs[i+1])
				// Inspect value and combined "flag=value" pair for secrets even if flag isn't in static table.
				if containsSensitiveLaunchValue(nextVal) || containsSensitiveLaunchValue(tok+"="+nextVal) {
					i++ // drop both flag and secret value as an atomic group
					continue
				}
				if takesVal {
					if len(tok) > maxLaunchArgTokenLen || len(nextVal) > maxLaunchArgTokenLen {
						return "", nil, errors.New("单个启动参数长度超过上限")
					}
					if hasControlChar(tok) || hasForbiddenArgMeta(tok) || hasControlChar(nextVal) || hasForbiddenArgMeta(nextVal) {
						return "", nil, errors.New("启动参数包含不允许的控制字符或 Shell 元字符")
					}
					totalSafeLen += len(tok) + len(nextVal)
					if totalSafeLen > maxLaunchArgsTotalLen {
						return "", nil, errors.New("启动参数总长度超过上限")
					}
					safeArgs = append(safeArgs, tok, nextVal)
					i++
					continue
				}
			}

			if len(tok) > maxLaunchArgTokenLen {
				return "", nil, errors.New("单个启动参数长度超过上限")
			}
			if hasControlChar(tok) || hasForbiddenArgMeta(tok) {
				return "", nil, errors.New("启动参数包含不允许的控制字符或 Shell 元字符")
			}
			totalSafeLen += len(tok)
			if totalSafeLen > maxLaunchArgsTotalLen {
				return "", nil, errors.New("启动参数总长度超过上限")
			}
			safeArgs = append(safeArgs, tok)
			continue
		}

		// Non-flag token (e.g. value of an unknown flag or positional)
		if containsSensitiveLaunchValue(tok) {
			continue
		}
		if len(tok) > maxLaunchArgTokenLen {
			return "", nil, errors.New("单个启动参数长度超过上限")
		}
		if hasControlChar(tok) || hasForbiddenArgMeta(tok) {
			return "", nil, errors.New("启动参数包含不允许的控制字符或 Shell 元字符")
		}
		totalSafeLen += len(tok)
		if totalSafeLen > maxLaunchArgsTotalLen {
			return "", nil, errors.New("启动参数总长度超过上限")
		}
		safeArgs = append(safeArgs, tok)
	}

	if len(safeArgs) == 0 {
		safeArgs = nil
	}
	return safeCmd, safeArgs, nil
}

// stripSessionAndEphemeralArgs removes old session ID flags, one-shot print flags,
// `--` and everything after it, and all dangling positional tokens so initial prompts
// or stale conversation IDs are never replayed.
func stripSessionAndEphemeralArgs(provider string, args []string) []string {
	if len(args) == 0 {
		return nil
	}
	normProv := normalizeMetaProvider(provider)
	out := make([]string, 0, len(args))

	for i := 0; i < len(args); i++ {
		raw := strings.TrimSpace(args[i])
		if raw == "" {
			continue
		}
		if raw == "--" {
			break
		}
		lower := strings.ToLower(raw)

		// Codex subcommand: `resume [<id>|--last]`
		if normProv == providerCodex && lower == "resume" {
			if i+1 < len(args) {
				next := strings.TrimSpace(args[i+1])
				if next == "--last" || (next != "" && !strings.HasPrefix(next, "-")) {
					i++
				}
			}
			continue
		}

		if !strings.HasPrefix(raw, "-") {
			// Dangling positional token (e.g., initial prompt text) — always strip.
			continue
		}

		flagName := lower
		hasInlineVal := false
		if eqIdx := strings.IndexByte(lower, '='); eqIdx > 0 {
			flagName = lower[:eqIdx]
			hasInlineVal = true
		}

		// Session-ID flags taking a value
		switch flagName {
		case "--conversation", "--resume", "-r", "--session", "--session-id":
			if !hasInlineVal && i+1 < len(args) && !strings.HasPrefix(strings.TrimSpace(args[i+1]), "-") {
				i++
			}
			continue
		case "--continue", "--fork-session":
			continue
		case "-c":
			// For Codex, `-c` is `--config` and MUST be preserved; for Agy/Claude/Pi, `-c` is `--continue`.
			if normProv != providerCodex {
				continue
			}
		case "--print":
			if !hasInlineVal && i+1 < len(args) && !strings.HasPrefix(strings.TrimSpace(args[i+1]), "-") {
				i++
			}
			continue
		case "-p":
			// For Codex, `-p` is `--profile` and MUST be preserved; for Agy/Claude/Pi, `-p` is `--print`.
			if normProv != providerCodex {
				if !hasInlineVal && i+1 < len(args) && !strings.HasPrefix(strings.TrimSpace(args[i+1]), "-") {
					i++
				}
				continue
			}
		}

		// Keep this flag (and its paired value if it takes a separate value).
		out = append(out, raw)
		if !hasInlineVal && flagTakesSeparateValue(normProv, raw) && i+1 < len(args) {
			next := strings.TrimSpace(args[i+1])
			if next != "" && !strings.HasPrefix(next, "-") {
				out = append(out, next)
				i++
			}
		}
	}

	if len(out) == 0 {
		return nil
	}
	return out
}

func isSafeBarePowerShellArg(tok string) bool {
	if tok == "" {
		return false
	}
	for _, r := range tok {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == '-' || r == '=') {
			return false
		}
	}
	return true
}

func isSafeBarePOSIXToken(tok string) bool {
	if tok == "" {
		return false
	}
	for _, r := range tok {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == '-' || r == '/' || r == ':' || r == '=' || r == '+' || r == '@') {
			return false
		}
	}
	return true
}

// formatSafeLaunchCommand formats cmd and args safely for the actual target shell (PowerShell / cmd.exe / POSIX).
func formatSafeLaunchCommand(targetShell, cmd string, args []string) (string, error) {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" || len(cmd) > maxLaunchCmdLen || strings.HasPrefix(cmd, "-") {
		return "", errors.New("无效的启动命令")
	}
	if hasControlChar(cmd) || hasForbiddenCmdMeta(cmd) {
		return "", errors.New("启动命令包含不允许的字符")
	}

	shBase := stripExeSuffix(targetShell)
	shellKind := "posix"
	switch shBase {
	case "pwsh", "powershell":
		shellKind = "powershell"
	case "cmd":
		shellKind = "cmd"
	case "":
		if runtime.GOOS == "windows" {
			shellKind = "powershell"
		}
	}

	for _, a := range args {
		if hasControlChar(a) || hasForbiddenArgMeta(a) {
			return "", errors.New("启动参数包含不允许的字符")
		}
	}

	parts := make([]string, 0, 1+len(args))
	switch shellKind {
	case "powershell":
		if strings.ContainsAny(cmd, " \t/\\:") {
			parts = append(parts, "& '"+cmd+"'")
		} else {
			parts = append(parts, cmd)
		}
		for _, a := range args {
			if isSafeBarePowerShellArg(a) {
				parts = append(parts, a)
			} else {
				parts = append(parts, "'"+a+"'")
			}
		}
	case "cmd":
		validateCmdTok := func(tok string) (string, error) {
			if strings.HasSuffix(tok, `\`) {
				return "", errors.New("cmd.exe 参数禁止以反斜杠结尾")
			}
			if strings.ContainsAny(tok, "%^\"&|<>!;") || hasForbiddenUnicodeShellChar(tok) {
				return "", errors.New("cmd.exe 参数包含不允许的元字符")
			}
			if strings.ContainsAny(tok, " \t=,") {
				return `"` + tok + `"`, nil
			}
			return tok, nil
		}
		qCmd, err := validateCmdTok(cmd)
		if err != nil {
			return "", err
		}
		parts = append(parts, qCmd)
		for _, a := range args {
			qa, err := validateCmdTok(a)
			if err != nil {
				return "", err
			}
			parts = append(parts, qa)
		}
	default: // posix
		if isSafeBarePOSIXToken(cmd) {
			parts = append(parts, cmd)
		} else {
			parts = append(parts, "'"+cmd+"'")
		}
		for _, a := range args {
			if isSafeBarePOSIXToken(a) {
				parts = append(parts, a)
			} else {
				parts = append(parts, "'"+a+"'")
			}
		}
	}
	return strings.Join(parts, " "), nil
}

// buildSafeResumeCommand validates cmd/args, appends the provider resume flag for rawID,
// and quotes the final command line for targetShell.
func buildSafeResumeCommand(targetShell, provider, rawID, source, cmd string, args []string) (string, error) {
	safeCmd, safeArgs, err := sanitizeAndValidateLaunchSpec(provider, source, cmd, args)
	if err != nil {
		return "", err
	}
	safeArgs = stripSessionAndEphemeralArgs(provider, safeArgs)
	normProv := normalizeMetaProvider(provider)
	finalArgs := cloneStrings(safeArgs)
	if rawID != "" {
		switch normProv {
		case providerClaude:
			finalArgs = append(finalArgs, "--resume", rawID)
		case providerCodex:
			finalArgs = append(finalArgs, "resume", rawID)
		case providerPi:
			finalArgs = append(finalArgs, "--session", rawID)
		default:
			finalArgs = append(finalArgs, "--conversation", rawID)
		}
	}
	return formatSafeLaunchCommand(targetShell, safeCmd, finalArgs)
}

// parseRawLaunchCommandForSource parses a single raw command string (e.g. from IFLYTERM_LAUNCH_CMD)
// into a validated (cmd, args) pair after checking Codex forbidden subcommands and stripping session/ephemeral arguments.
func parseRawLaunchCommandForSource(provider, source, rawCmdLine string) (string, []string, bool) {
	s := strings.TrimSpace(rawCmdLine)
	if s == "" || len(s) > maxHookLaunchCmdLen {
		return "", nil, false
	}
	tokens := splitCmdLineTokens(s)
	if len(tokens) == 0 {
		return "", nil, false
	}
	if hasForbiddenCodexSubcommand(provider, tokens[1:]) {
		return "", nil, false
	}
	stripped := stripSessionAndEphemeralArgs(provider, tokens[1:])
	safeCmd, safeArgs, err := sanitizeAndValidateLaunchSpec(provider, source, tokens[0], stripped)
	if err != nil {
		return "", nil, false
	}
	return safeCmd, safeArgs, true
}

// ============================================================================
// Process Tree Launch Capture & Normalization
// ============================================================================

type procTreeNode struct {
	pid      uint32
	name     string
	argv     []string
	lossless bool
}

func isNonInteractiveShellWrapper(shellBase string, argv []string) bool {
	if len(argv) <= 1 {
		return false
	}
	args := argv[1:]
	switch shellBase {
	case "cmd":
		for _, a := range args {
			l := strings.ToLower(strings.TrimSpace(a))
			if l == "/c" || l == "/k" || strings.HasPrefix(l, "/c") || strings.HasPrefix(l, "/k") {
				return true
			}
		}
		return false
	case "pwsh", "powershell":
		for _, a := range args {
			l := strings.ToLower(strings.TrimSpace(a))
			if l == "-file" || l == "-f" || l == "-command" || l == "-c" || l == "-encodedcommand" || l == "-enc" ||
				strings.HasPrefix(l, "-file:") || strings.HasPrefix(l, "-command:") {
				return true
			}
			if strings.HasSuffix(l, ".ps1") {
				return true
			}
		}
		return false
	case "sh", "bash", "zsh", "dash", "ash", "ksh", "fish":
		for i := 0; i < len(args); i++ {
			a := strings.TrimSpace(args[i])
			if a == "" {
				continue
			}
			if a == "--" {
				return i+1 < len(args)
			}
			if strings.HasPrefix(a, "-") {
				if a == "-c" || a == "-lc" || a == "-ic" || a == "-ec" || a == "-ce" {
					return true
				}
				if a == "-o" || a == "+o" {
					i++
				}
				continue
			}
			// Non-flag positional argument to sh/bash/zsh (e.g. `bash /path/to/wrapper.sh ...`)
			return true
		}
		return false
	}
	return false
}

func isRuntimeWrapperExecutable(exeBase string) bool {
	switch exeBase {
	case "node", "bun", "deno", "python", "python3":
		return true
	}
	return false
}

func findRuntimeScriptIndex(argv []string) int {
	idx := 1
	for idx < len(argv) {
		tok := strings.TrimSpace(argv[idx])
		if tok == "" {
			idx++
			continue
		}
		if tok == "--" {
			return idx + 1
		}
		if !strings.HasPrefix(tok, "-") {
			return idx
		}
		lower := strings.ToLower(tok)
		idx++
		if !strings.Contains(lower, "=") {
			switch lower {
			case "-r", "--require", "--import", "--loader", "--experimental-loader",
				"--conditions", "-c", "--env-file", "-e", "--eval", "-m", "-w",
				"--max-old-space-size", "--inspect", "--inspect-brk":
				if idx < len(argv) && !strings.HasPrefix(strings.TrimSpace(argv[idx]), "-") {
					idx++
				}
			}
		}
	}
	return len(argv)
}

func mapWrapperScriptToCanonicalCmd(scriptPath string) (cmd, provider string) {
	normPath := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(scriptPath), "\\", "/"))
	if normPath == "" {
		return "", ""
	}
	base := strings.ToLower(baseNameAnyOS(normPath))
	for _, ext := range []string{".mjs", ".cjs", ".js", ".ts", ".py", ".ps1", ".cmd", ".bat", ".exe"} {
		base = strings.TrimSuffix(base, ext)
	}
	switch {
	case base == "agx":
		return "agx", providerAgy
	case base == "agxy":
		return "agxy", providerAgy
	case base == "agy" || strings.HasPrefix(base, "antigravity"):
		return "agy", providerAgy
	case strings.Contains(normPath, "/antigravity-cli/bin/") && base != "statusline" && base != "title":
		return "agy", providerAgy
	case (base == "cli" && strings.Contains(normPath, "claude-code")) ||
		(base == "claude" && (strings.Contains(normPath, "claude-code") || strings.Contains(normPath, "/bin/claude") || strings.Contains(normPath, "/claude/"))):
		return "claude", providerClaude
	case base == "codex" && (strings.Contains(normPath, "@openai/codex") || strings.Contains(normPath, "/codex/") || strings.Contains(normPath, "/bin/codex")):
		return "codex", providerCodex
	case base == "pi" || strings.Contains(normPath, "pi-coding-agent") || strings.Contains(normPath, "/.pi/agent"):
		return "pi", providerPi
	default:
		return "", ""
	}
}

func extractProcNodeArgs(args []string, lossless bool, provider string) []string {
	if len(args) == 0 {
		return nil
	}
	if lossless {
		return args
	}
	// On lossy argv platforms (e.g. macOS `ps -o args=`), only extract well-formed flags
	// and their immediately following single short value; never capture positional tokens.
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		if tok == "" {
			continue
		}
		if tok == "--" {
			break
		}
		if !strings.HasPrefix(tok, "-") {
			continue
		}
		if len(tok) > maxLossyArgTokenLen {
			continue
		}
		if strings.Contains(tok, "=") {
			out = append(out, tok)
			continue
		}
		out = append(out, tok)
		if flagTakesSeparateValue(provider, tok) && i+1 < len(args) {
			next := strings.TrimSpace(args[i+1])
			if next != "" && !strings.HasPrefix(next, "-") && len(next) <= maxLossyArgTokenLen {
				out = append(out, next)
				i++
			}
		}
	}
	return out
}

func normalizeProcTreeNode(node procTreeNode, expectedProv string) (string, []string, bool) {
	if len(node.argv) == 0 {
		if autoLaunchCmdAllowlist[node.name] {
			p := inferLaunchProvider(node.name)
			if expectedProv == "" || p == expectedProv {
				return node.name, nil, true
			}
		}
		return "", nil, false
	}

	exeBase := node.name
	if exeBase == "" {
		exeBase = stripExeSuffix(node.argv[0])
	}

	// 1. Direct whitelisted agent binary (agy / agx / agxy / claude / codex / pi)
	if autoLaunchCmdAllowlist[exeBase] {
		candProv := inferLaunchProvider(exeBase)
		if expectedProv != "" && candProv != expectedProv {
			return "", nil, false
		}
		if hasForbiddenCodexSubcommand(candProv, node.argv[1:]) {
			return "", nil, false
		}
		rawArgs := extractProcNodeArgs(node.argv[1:], node.lossless, candProv)
		stripped := stripSessionAndEphemeralArgs(candProv, rawArgs)
		safeCmd, safeArgs, err := sanitizeAndValidateLaunchSpec(candProv, launchSourceProcTree, exeBase, stripped)
		if err != nil {
			return "", nil, false
		}
		return safeCmd, safeArgs, true
	}

	// 2. Runtime wrapper (node / bun / deno / python / python3)
	if isRuntimeWrapperExecutable(exeBase) {
		scriptIdx := findRuntimeScriptIndex(node.argv)
		if scriptIdx >= len(node.argv) {
			return "", nil, false
		}
		candCmd, candProv := mapWrapperScriptToCanonicalCmd(node.argv[scriptIdx])
		if candCmd == "" || (expectedProv != "" && candProv != expectedProv) {
			return "", nil, false
		}
		if hasForbiddenCodexSubcommand(candProv, node.argv[scriptIdx+1:]) {
			return "", nil, false
		}
		rawArgs := extractProcNodeArgs(node.argv[scriptIdx+1:], node.lossless, candProv)
		stripped := stripSessionAndEphemeralArgs(candProv, rawArgs)
		safeCmd, safeArgs, err := sanitizeAndValidateLaunchSpec(candProv, launchSourceProcTree, candCmd, stripped)
		if err != nil {
			return "", nil, false
		}
		return safeCmd, safeArgs, true
	}

	return "", nil, false
}

// captureLaunchFromProcTree walks up from agentPID toward wtPID (at most 8 hops),
// skipping WSL/SSH boundaries, passing through non-interactive shell wrappers (cmd /c, sh -c,
// bash <script>, pwsh -File), stopping at interactive shells or wtPID, and normalizing the
// outermost matching agent launch command/args.
func captureLaunchFromProcTree(agentPID, wtPID uint32, provider string) (string, []string, bool) {
	if agentPID == 0 {
		return "", nil, false
	}
	normProv := normalizeMetaProvider(provider)
	procs := procTreeSnapshotFn()
	if len(procs) == 0 {
		return "", nil, false
	}

	var chain []procTreeNode
	visited := make(map[uint32]bool, maxProcTreeHops)
	cur := agentPID
	var stopPID uint32

	for hop := 0; hop < maxProcTreeHops && cur != 0; hop++ {
		if cur == wtPID || visited[cur] {
			break
		}
		visited[cur] = true
		pe, exists := procs[cur]
		exeName := ""
		if exists {
			exeName = stripExeSuffix(pe.Name)
		}
		if crossBoundaryProcs[exeName] {
			return "", nil, false
		}

		argv, lossless := procTreeQueryArgsFn(cur)
		if exeName == "" && len(argv) > 0 {
			exeName = stripExeSuffix(argv[0])
		}
		if crossBoundaryProcs[exeName] {
			return "", nil, false
		}

		if shellExecutables[exeName] {
			if !isNonInteractiveShellWrapper(exeName, argv) {
				// Reached interactive shell: stop collecting candidates.
				if exists {
					stopPID = pe.PPID
				}
				break
			}
			// Non-interactive shell wrapper (cmd /c, sh -c, pwsh -File, bash <script>): pass through.
		} else if exeName != "" || len(argv) > 0 {
			chain = append(chain, procTreeNode{
				pid:      cur,
				name:     exeName,
				argv:     argv,
				lossless: lossless,
			})
		}

		if !exists || pe.PPID == 0 || pe.PPID == cur {
			break
		}
		cur = pe.PPID
	}

	// Also verify no cross-boundary process (wsl/ssh) sits between the stopped interactive shell and wtPID.
	for checkPID, steps := stopPID, 0; checkPID != 0 && checkPID != wtPID && steps < maxProcTreeHops; steps++ {
		pe, exists := procs[checkPID]
		if !exists {
			break
		}
		if crossBoundaryProcs[stripExeSuffix(pe.Name)] {
			return "", nil, false
		}
		if pe.PPID == 0 || pe.PPID == checkPID {
			break
		}
		checkPID = pe.PPID
	}

	// Outermost (closest to interactive shell) wins.
	for i := len(chain) - 1; i >= 0; i-- {
		if cmd, args, ok := normalizeProcTreeNode(chain[i], normProv); ok {
			return cmd, args, true
		}
	}
	return "", nil, false
}

// applyResumeMetaToMap writes non-empty ResumeMetaView fields into a JSON response map (matching omitempty).
func applyResumeMetaToMap(dst map[string]any, view ResumeMetaView) {
	if dst == nil {
		return
	}
	if view.ResumeCwd != "" {
		dst["resume_cwd"] = view.ResumeCwd
	}
	if view.ResumeCwdSource != "" {
		dst["resume_cwd_source"] = view.ResumeCwdSource
	}
	if view.ResumeCmd != "" {
		dst["resume_cmd"] = view.ResumeCmd
	}
	if view.ResumeArgs != "" {
		dst["resume_args"] = view.ResumeArgs
	}
	if len(view.ResumeArgsList) > 0 {
		dst["resume_args_list"] = view.ResumeArgsList
	}
	if view.ResumeCmdSource != "" {
		dst["resume_cmd_source"] = view.ResumeCmdSource
	}
	if view.ResumeLocked {
		dst["resume_locked"] = true
	}
}

func resumeMetaViewSig(v ResumeMetaView) string {
	return fmt.Sprintf("%s|%s|%s|%s|%s|%t",
		v.ResumeCwd, v.ResumeCwdSource, v.ResumeCmd, v.ResumeArgs, v.ResumeCmdSource, v.ResumeLocked)
}

// resolveResumeSpawnCwdWithMeta resolves the resume spawn directory following:
// explicit request CWD > persisted sessionMeta CWD > historical transcript CWD > server default.
// When ignoreManual is true, any manual-locked CWD in sessionMeta is ignored without mutating disk yet.
func resolveResumeSpawnCwdWithMeta(store *agySessionMetaStore, convID, rawReqConvID, explicitCwd string, ignoreManual bool) (spawnCwd, origCwd string, fallback bool) {
	storedCwd := ""
	if store != nil {
		if rec, ok := store.Get(convID, 0); ok && rec.Cwd != "" {
			if !ignoreManual || rec.CwdSource != cwdSourceManual {
				storedCwd = rec.Cwd
			}
		}
	}

	explicit := strings.TrimSpace(explicitCwd)
	if explicit != "" {
		if clean := sanitizeTabCwd(explicit); clean != "" {
			return clean, "", false
		}
		if storedCwd != "" {
			if cleanMeta := sanitizeTabCwd(storedCwd); cleanMeta != "" {
				return cleanMeta, explicit, true
			}
		}
		if hist := resolveConversationOriginalCwd(convID); hist != "" {
			if cleanHist := sanitizeTabCwd(hist); cleanHist != "" {
				return cleanHist, explicit, true
			}
		}
		if rawReqConvID != "" && rawReqConvID != convID {
			if hist := resolveConversationOriginalCwd(rawReqConvID); hist != "" {
				if cleanHist := sanitizeTabCwd(hist); cleanHist != "" {
					return cleanHist, explicit, true
				}
			}
		}
		return "", explicit, true
	}

	if storedCwd != "" {
		if cleanMeta := sanitizeTabCwd(storedCwd); cleanMeta != "" {
			return cleanMeta, "", false
		}
		// Recorded default directory no longer exists on disk; try transcript CWD before falling back to server default.
		if hist := resolveConversationOriginalCwd(convID); hist != "" && !sameCleanDir(hist, storedCwd) {
			if cleanHist := sanitizeTabCwd(hist); cleanHist != "" {
				return cleanHist, storedCwd, true
			}
		}
		return "", storedCwd, true
	}

	sp, orig, fb := resolveResumeSpawnCwd(convID, "")
	if sp == "" && orig == "" && rawReqConvID != "" && rawReqConvID != convID {
		return resolveResumeSpawnCwd(rawReqConvID, "")
	}
	return sp, orig, fb
}

func splitCommandAndExtraArgs(cmdStr, argsStr string) (string, []string) {
	cmdToks := splitCmdLineTokens(strings.TrimSpace(cmdStr))
	extraToks := splitCmdLineTokens(strings.TrimSpace(argsStr))
	if len(cmdToks) == 0 {
		return "", extraToks
	}
	outArgs := make([]string, 0, len(cmdToks)-1+len(extraToks))
	outArgs = append(outArgs, cmdToks[1:]...)
	outArgs = append(outArgs, extraToks...)
	return cmdToks[0], outArgs
}

func hasUnsafeRawExplicitInput(rawCmd, rawArgs string) bool {
	if hasControlChar(rawCmd) || hasControlChar(rawArgs) {
		return true
	}
	// Check raw strings for obvious shell injection metacharacters & Unicode smart quotes/dashes/linebreaks
	// before token stripping so payloads like `--resume old;whoami` or PowerShell smart quotes fail closed.
	for _, s := range []string{rawCmd, rawArgs} {
		if strings.ContainsAny(s, ";|&`$%^(){}<>#!") || hasForbiddenUnicodeShellChar(s) {
			return true
		}
	}
	return false
}

// resolveResumeLaunchSpec resolves and validates the (cmd, args, source) to use for /api/agy/resume.
// Priority: explicit request > stored sessionMeta > fallback_command/fallback_args > provider default.
// When ignoreManual is true, any manual-locked LaunchCmd in sessionMeta is ignored without mutating disk yet.
func resolveResumeLaunchSpec(
	store *agySessionMetaStore,
	effectiveConvID, effectiveProv string,
	reqCmd, reqArgs, fbCmd, fbArgs string,
	saveAsDefault bool,
	ignoreManual bool,
) (resolvedCmd string, resolvedArgs []string, replaySource string, usedExplicit bool, err error) {
	normProv := normalizeMetaProvider(effectiveProv)
	var stored SessionMetaRecord
	if store != nil {
		stored, _ = store.Get(effectiveConvID, 0)
		if ignoreManual && stored.LaunchSource == launchSourceManual {
			stored.LaunchCmd = ""
			stored.LaunchArgs = nil
			stored.LaunchSource = ""
		}
	}

	reqCmdTrim := strings.TrimSpace(reqCmd)
	reqArgsTrim := strings.TrimSpace(reqArgs)
	if reqCmdTrim != "" || reqArgsTrim != "" {
		if hasUnsafeRawExplicitInput(reqCmdTrim, reqArgsTrim) {
			return "", nil, "", false, errors.New("启动命令或参数包含不允许的控制字符或 Shell 元字符")
		}
		cmdTok, rawArgToks := splitCommandAndExtraArgs(reqCmdTrim, reqArgsTrim)
		src := launchSourceAPI
		if saveAsDefault {
			src = launchSourceManual
		}

		// Handle cross-provider explicit command: reject on save_as_default, gracefully fall through on legacy non-locking requests.
		crossProvLegacy := false
		if cmdTok != "" {
			if cmdProv := inferLaunchProvider(cmdTok); normProv != "" && cmdProv != "" && cmdProv != normProv {
				if saveAsDefault {
					return "", nil, "", false, errors.New("启动命令与会话 Provider 不匹配")
				}
				crossProvLegacy = true
			}
		}

		if !crossProvLegacy {
			if cmdTok == "" {
				if stored.LaunchCmd != "" {
					cmdTok = stored.LaunchCmd
				} else if fbTok, _ := splitCommandAndExtraArgs(fbCmd, ""); fbTok != "" {
					cmdTok = fbTok
				} else {
					defTok, _ := splitCommandAndExtraArgs(defaultLaunchCommandForProvider(normProv), "")
					cmdTok = defTok
				}
			}
			if hasForbiddenCodexSubcommand(normProv, rawArgToks) {
				return "", nil, "", false, errors.New("Codex 恢复模式禁止非交互子命令")
			}
			// Validate rawArgToks BEFORE stripping session flags so forbidden metacharacters anywhere fail closed.
			if _, _, preErr := sanitizeAndValidateLaunchSpec(normProv, src, cmdTok, rawArgToks); preErr != nil {
				return "", nil, "", false, preErr
			}
			stripped := stripSessionAndEphemeralArgs(normProv, rawArgToks)
			sc, sa, verr := sanitizeAndValidateLaunchSpec(normProv, src, cmdTok, stripped)
			if verr != nil {
				return "", nil, "", false, verr
			}
			return sc, sa, src, true, nil
		}
	}

	// 2. Stored session metadata (Stage 2 fail-closed validation before replay)
	if stored.LaunchCmd != "" {
		src := stored.LaunchSource
		if launchSourcePriority(src) == 0 {
			src = launchSourceAPI
		}
		if sc, sa, verr := sanitizeAndValidateLaunchSpec(normProv, src, stored.LaunchCmd, stored.LaunchArgs); verr == nil {
			return sc, sa, src, false, nil
		}
	}

	// 3. Fallback command/args from client
	fbCmdTrim := strings.TrimSpace(fbCmd)
	fbArgsTrim := strings.TrimSpace(fbArgs)
	if fbCmdTrim != "" || fbArgsTrim != "" {
		if hasUnsafeRawExplicitInput(fbCmdTrim, fbArgsTrim) {
			return "", nil, "", false, errors.New("兜底启动命令或参数包含不允许的控制字符或 Shell 元字符")
		}
		fCmdTok, fArgToks := splitCommandAndExtraArgs(fbCmdTrim, fbArgsTrim)
		if hasForbiddenCodexSubcommand(normProv, fArgToks) {
			return "", nil, "", false, errors.New("Codex 恢复模式禁止非交互子命令")
		}
		if fCmdTok == "" {
			fCmdTok, _ = splitCommandAndExtraArgs(defaultLaunchCommandForProvider(normProv), "")
		}
		if _, _, preErr := sanitizeAndValidateLaunchSpec(normProv, launchSourceAPI, fCmdTok, fArgToks); preErr == nil {
			stripped := stripSessionAndEphemeralArgs(normProv, fArgToks)
			if sc, sa, verr := sanitizeAndValidateLaunchSpec(normProv, launchSourceAPI, fCmdTok, stripped); verr == nil {
				return sc, sa, launchSourceAPI, false, nil
			}
		}
	}

	// 4. Provider default command
	defCmd, defArgs := splitCommandAndExtraArgs(defaultLaunchCommandForProvider(normProv), "")
	if sc, sa, verr := sanitizeAndValidateLaunchSpec(normProv, launchSourceAPI, defCmd, defArgs); verr == nil {
		return sc, sa, launchSourceAPI, false, nil
	}
	switch normProv {
	case providerClaude:
		return "claude", nil, launchSourceAPI, false, nil
	case providerCodex:
		return "codex", nil, launchSourceAPI, false, nil
	case providerPi:
		return "pi", nil, launchSourceAPI, false, nil
	default:
		return "agy", nil, launchSourceAPI, false, nil
	}
}
