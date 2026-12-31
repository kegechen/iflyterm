package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	providerAgy        = "agy"
	providerAgyDesktop = "agy-desktop"
	providerClaude     = "claude"
	providerCodex      = "codex"
	providerPi         = "pi"
)

func isAgyFamilyProvider(provider string) bool {
	return provider == providerAgy || provider == providerAgyDesktop
}

func formatConvID(provider, rawID string) string {
	rawID = strings.TrimSpace(rawID)
	if rawID == "" {
		return ""
	}
	if provider == "" || provider == providerAgy {
		return rawID
	}
	return provider + ":" + rawID
}

type discoveredSession struct {
	ConvID   string
	Provider string
	Path     string
	Cwd      string
	Info     os.FileInfo
}

const (
	maxSessionPathIndexEntries = 2000
	maxSessionCwdIndexEntries  = 2000
	maxSessionCwdCacheEntries  = 2000
)

type cachedSessionCwd struct {
	path    string
	cwd     string
	modNano int64
	size    int64
	found   bool
	negDone bool // true only when scan exhausted leading line/byte window without finding cwd
	seq     uint64
}

var (
	sessionPathMu      sync.RWMutex
	sessionCacheSeq    uint64
	sessionPathIndex   = make(map[string]string)           // convID -> abs file path
	sessionPathSeq     = make(map[string]uint64)           // convID -> recency seq for independent trimming
	sessionCwdIndex    = make(map[string]string)           // convID -> cwd (if known)
	sessionCwdSeq      = make(map[string]uint64)           // convID -> recency seq for independent trimming
	sessionCwdCache    = make(map[string]cachedSessionCwd) // convID -> cached extraction result
	discoverCacheMu    sync.Mutex
	discoverCacheItems []discoveredSession
	discoverCacheAt    time.Time
)

func nextSessionCacheSeqLocked() uint64 {
	sessionCacheSeq++
	return sessionCacheSeq
}

func trimStringMapBySeqLocked(vals map[string]string, seqs map[string]uint64, maxEntries int) {
	if len(vals) <= maxEntries {
		return
	}
	keep := maxEntries / 2
	if keep < 1 {
		keep = 1
	}
	type keySeq struct {
		key string
		seq uint64
	}
	items := make([]keySeq, 0, len(vals))
	for k := range vals {
		items = append(items, keySeq{key: k, seq: seqs[k]})
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].seq < items[j].seq
	})
	dropCount := len(items) - keep
	for i := 0; i < dropCount; i++ {
		delete(vals, items[i].key)
		delete(seqs, items[i].key)
	}
	for k := range seqs {
		if _, ok := vals[k]; !ok {
			delete(seqs, k)
		}
	}
}

func trimSessionCwdCacheLocked(maxEntries int) {
	if len(sessionCwdCache) <= maxEntries {
		return
	}
	keep := maxEntries / 2
	if keep < 1 {
		keep = 1
	}
	type keySeq struct {
		key string
		seq uint64
	}
	items := make([]keySeq, 0, len(sessionCwdCache))
	for k, v := range sessionCwdCache {
		items = append(items, keySeq{key: k, seq: v.seq})
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].seq < items[j].seq
	})
	dropCount := len(items) - keep
	for i := 0; i < dropCount; i++ {
		delete(sessionCwdCache, items[i].key)
	}
}

func splitConvID(convID string) (provider, rawID string) {
	s := strings.TrimSpace(convID)
	for _, p := range []string{providerAgyDesktop, providerClaude, providerCodex, providerPi, providerAStudio} {
		prefix := p + ":"
		if strings.HasPrefix(s, prefix) {
			return p, strings.TrimPrefix(s, prefix)
		}
	}
	return providerAgy, s
}

func isValidMultiConvID(id string) bool {
	if id == "" || len(id) > 120 {
		return false
	}
	_, raw := splitConvID(id)
	if len(raw) < 6 || len(raw) > 96 {
		return false
	}
	for _, c := range raw {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func registerSessionPath(convID, absPath, cwd string) {
	sessionPathMu.Lock()
	if convID != "" {
		seq := nextSessionCacheSeqLocked()
		sessionPathIndex[convID] = absPath
		sessionPathSeq[convID] = seq
		trimStringMapBySeqLocked(sessionPathIndex, sessionPathSeq, maxSessionPathIndexEntries)
		if clean := sanitizeStoredCwd(cwd); clean != "" {
			sessionCwdIndex[convID] = clean
			sessionCwdSeq[convID] = seq
			trimStringMapBySeqLocked(sessionCwdIndex, sessionCwdSeq, maxSessionCwdIndexEntries)
		}
	}
	sessionPathMu.Unlock()
}

func rememberSessionCwd(convID, cwd string) {
	if convID == "" {
		return
	}
	clean := sanitizeStoredCwd(cwd)
	if clean == "" {
		return
	}
	sessionPathMu.Lock()
	sessionCwdIndex[convID] = clean
	sessionCwdSeq[convID] = nextSessionCacheSeqLocked()
	trimStringMapBySeqLocked(sessionCwdIndex, sessionCwdSeq, maxSessionCwdIndexEntries)
	sessionPathMu.Unlock()
}

func sanitizeStoredCwd(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 1024 {
		return ""
	}
	if strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, "//") {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == ';' {
			return ""
		}
	}
	isWinDrive := len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/')
	if !filepath.IsAbs(s) && !isWinDrive {
		return ""
	}
	cleaned := filepath.Clean(s)
	if strings.HasPrefix(cleaned, `\\`) {
		return ""
	}
	return cleaned
}

// readJSONLLineBounded reads one '\n'-terminated line from r using bufio.Reader (no 64KB scanner cap).
// Lines larger than maxKeep bytes have their tail drained cleanly up to maxDrain bytes and return
// skipped=true so subsequent lines in the file are still inspected without scanning corrupted
// newline-less files to EOF.
func readJSONLLineBounded(r *bufio.Reader, maxKeep, maxDrain int) (line []byte, skipped bool, bytesRead int, err error) {
	var buf []byte
	for {
		frag, rerr := r.ReadSlice('\n')
		bytesRead += len(frag)
		if !skipped {
			if len(buf)+len(frag) <= maxKeep {
				buf = append(buf, frag...)
			} else {
				buf = nil
				skipped = true
			}
		}
		if rerr == bufio.ErrBufferFull {
			if maxDrain > 0 && bytesRead >= maxDrain {
				return nil, true, bytesRead, io.EOF
			}
			continue
		}
		return bytes.TrimSpace(buf), skipped, bytesRead, rerr
	}
}

// extractSessionCwdFromFile scans the leading lines of a Claude/Codex/Pi JSONL transcript for its
// original working directory without failing on >64KB attachment/base64 lines.
func extractSessionCwdFromFile(provider, absPath string) string {
	cwd, _ := extractSessionCwdFromFileWithStatus(provider, absPath)
	return cwd
}

func extractSessionCwdFromFileWithStatus(provider, absPath string) (cwd string, windowExhausted bool) {
	if absPath == "" || isAgyFamilyProvider(provider) {
		return "", false
	}
	f, err := os.Open(absPath)
	if err != nil {
		return "", false
	}
	defer f.Close()

	maxLines := 64
	switch provider {
	case providerCodex:
		maxLines = 32
	case providerPi:
		maxLines = 16
	}
	const (
		maxLineKeep   = 512 * 1024
		maxTotalBytes = 2 * 1024 * 1024
	)

	r := bufio.NewReaderSize(f, 32*1024)
	totalRead := 0
	completeLines := 0
	for lineIdx := 0; lineIdx < maxLines && totalRead < maxTotalBytes; lineIdx++ {
		remaining := maxTotalBytes - totalRead
		line, skipped, n, rerr := readJSONLLineBounded(r, maxLineKeep, remaining)
		totalRead += n
		if rerr == nil {
			completeLines++
		}
		if !skipped && len(line) > 0 && line[0] == '{' {
			var rec struct {
				Type    string          `json:"type"`
				Cwd     string          `json:"cwd"`
				Payload json.RawMessage `json:"payload"`
			}
			if json.Unmarshal(line, &rec) == nil {
				cand := strings.TrimSpace(rec.Cwd)
				if cand == "" {
					pTrim := bytes.TrimSpace(rec.Payload)
					if len(pTrim) > 0 && pTrim[0] == '{' {
						var pl struct {
							Cwd string `json:"cwd"`
						}
						if json.Unmarshal(pTrim, &pl) == nil {
							cand = strings.TrimSpace(pl.Cwd)
						}
					}
				}
				if clean := sanitizeStoredCwd(cand); clean != "" {
					return clean, false
				}
			}
		}
		if rerr != nil {
			break
		}
	}
	return "", totalRead >= maxTotalBytes || completeLines >= maxLines
}

func extractSessionCwdCached(provider, convID, absPath string, fi os.FileInfo) string {
	if convID == "" {
		return ""
	}
	if isAgyFamilyProvider(provider) {
		return lookupSessionCwd(convID)
	}
	if absPath == "" {
		return lookupSessionCwd(convID)
	}
	var modNano, size int64
	if fi != nil {
		modNano = fi.ModTime().UnixNano()
		size = fi.Size()
	}

	sessionPathMu.RLock()
	cached, ok := sessionCwdCache[convID]
	existingCwd := sessionCwdIndex[convID]
	sessionPathMu.RUnlock()

	if ok && cached.path == absPath {
		if cached.found {
			return cached.cwd
		}
		if (cached.negDone && size >= cached.size) || (cached.modNano == modNano && cached.size == size) {
			return existingCwd
		}
	}

	cwd, exhausted := extractSessionCwdFromFileWithStatus(provider, absPath)

	sessionPathMu.Lock()
	seq := nextSessionCacheSeqLocked()
	entry := cachedSessionCwd{
		path:    absPath,
		cwd:     cwd,
		modNano: modNano,
		size:    size,
		found:   cwd != "",
		negDone: cwd == "" && exhausted,
		seq:     seq,
	}
	sessionCwdCache[convID] = entry
	trimSessionCwdCacheLocked(maxSessionCwdCacheEntries)
	if cwd != "" {
		sessionCwdIndex[convID] = cwd
		sessionCwdSeq[convID] = seq
		trimStringMapBySeqLocked(sessionCwdIndex, sessionCwdSeq, maxSessionCwdIndexEntries)
	}
	sessionPathMu.Unlock()

	if cwd != "" {
		return cwd
	}
	return existingCwd
}

func resolveConversationOriginalCwd(convID string) string {
	prov, absPath := resolveSessionPath(convID)
	if !isAgyFamilyProvider(prov) && absPath != "" {
		if fi, err := os.Stat(absPath); err == nil {
			if cwd := extractSessionCwdCached(prov, convID, absPath, fi); cwd != "" {
				return cwd
			}
		}
	}
	return lookupSessionCwd(convID)
}

// resolveResumeSpawnCwd determines the best launch directory for /api/agy/resume.
// Priority: valid explicit request cwd > valid historical session original cwd > server default.
// When an explicit or recorded original directory no longer exists on disk, fallback is true and
// origCwd carries the missing path so the UI can inform the user.
func resolveResumeSpawnCwd(convID, explicitCwd string) (spawnCwd, origCwd string, fallback bool) {
	explicit := strings.TrimSpace(explicitCwd)
	if explicit != "" {
		if clean := sanitizeTabCwd(explicit); clean != "" {
			return clean, "", false
		}
		if hist := resolveConversationOriginalCwd(convID); hist != "" {
			if cleanHist := sanitizeTabCwd(hist); cleanHist != "" {
				return cleanHist, explicit, true
			}
		}
		return "", explicit, true
	}
	hist := resolveConversationOriginalCwd(convID)
	if hist == "" {
		return "", "", false
	}
	if cleanHist := sanitizeTabCwd(hist); cleanHist != "" {
		return cleanHist, "", false
	}
	return "", hist, true
}

func resolveSessionPath(convID string) (provider, absPath string) {
	provider, rawID := splitConvID(convID)
	if isAgyFamilyProvider(provider) {
		return provider, agyTranscriptPathForProvider(provider, rawID)
	}
	sessionPathMu.RLock()
	p := sessionPathIndex[convID]
	sessionPathMu.RUnlock()
	if p != "" {
		if _, err := os.Stat(p); err == nil {
			return provider, p
		}
	}
	// Rescan that provider's directory if cache miss.
	for _, ds := range discoverProviderSessions(provider, 80) {
		if ds.ConvID == convID {
			return provider, ds.Path
		}
	}
	return provider, ""
}

func homeDirSafe() string {
	h, _ := os.UserHomeDir()
	return h
}

func claudeProjectsDir() string {
	if d := strings.TrimSpace(os.Getenv("CLAUDE_PROJECTS_DIR")); d != "" {
		return d
	}
	return filepath.Join(homeDirSafe(), ".claude", "projects")
}

func codexSessionsDir() string {
	if d := strings.TrimSpace(os.Getenv("CODEX_SESSIONS_DIR")); d != "" {
		return d
	}
	return filepath.Join(homeDirSafe(), ".codex", "sessions")
}

func piSessionsDir() string {
	if d := strings.TrimSpace(os.Getenv("PI_SESSIONS_DIR")); d != "" {
		return d
	}
	return filepath.Join(homeDirSafe(), ".pi", "agent", "sessions")
}

var uuidInNameRe = regexp.MustCompile(`([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`)

func discoverProviderSessions(provider string, limit int) []discoveredSession {
	var out []discoveredSession
	switch provider {
	case providerAgy, providerAgyDesktop:
		brainRoot := agyBrainDirForProvider(provider)
		if entries, err := os.ReadDir(brainRoot); err == nil {
			var candidates []discoveredSession
			for _, e := range entries {
				if !e.IsDir() || !isValidMultiConvID(e.Name()) {
					continue
				}
				cid := formatConvID(provider, e.Name())
				tp := agyTranscriptPathForProvider(provider, e.Name())
				if fi, err := os.Stat(tp); err == nil {
					candidates = append(candidates, discoveredSession{
						ConvID:   cid,
						Provider: provider,
						Path:     tp,
						Info:     fi,
					})
				}
			}
			// Sort newest-first before opening transcript heads so we never thrash subagentCache
			// across hundreds of historical brain directories.
			sort.Slice(candidates, func(i, j int) bool {
				return candidates[i].Info.ModTime().After(candidates[j].Info.ModTime())
			})
			for _, cand := range candidates {
				if isSubagentTranscript(cand.ConvID) {
					continue
				}
				out = append(out, cand)
				if limit > 0 && len(out) >= limit {
					break
				}
			}
		}

	case providerClaude:
		root := claudeProjectsDir()
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if strings.EqualFold(d.Name(), "subagents") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(strings.ToLower(d.Name()), ".jsonl") {
				return nil
			}
			base := strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
			if !isValidMultiConvID(providerClaude + ":" + base) {
				return nil
			}
			fi, err := d.Info()
			if err != nil || fi.Size() == 0 {
				return nil
			}
			cid := providerClaude + ":" + base
			out = append(out, discoveredSession{
				ConvID:   cid,
				Provider: providerClaude,
				Path:     p,
				Info:     fi,
			})
			return nil
		})

	case providerCodex:
		root := codexSessionsDir()
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(strings.ToLower(d.Name()), ".jsonl") {
				return nil
			}
			m := uuidInNameRe.FindStringSubmatch(d.Name())
			if len(m) < 2 {
				return nil
			}
			fi, err := d.Info()
			if err != nil || fi.Size() == 0 {
				return nil
			}
			cid := providerCodex + ":" + m[1]
			out = append(out, discoveredSession{
				ConvID:   cid,
				Provider: providerCodex,
				Path:     p,
				Info:     fi,
			})
			return nil
		})

	case providerPi:
		root := piSessionsDir()
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(strings.ToLower(d.Name()), ".jsonl") {
				return nil
			}
			m := uuidInNameRe.FindStringSubmatch(d.Name())
			if len(m) < 2 {
				return nil
			}
			fi, err := d.Info()
			if err != nil || fi.Size() == 0 {
				return nil
			}
			cid := providerPi + ":" + m[1]
			out = append(out, discoveredSession{
				ConvID:   cid,
				Provider: providerPi,
				Path:     p,
				Info:     fi,
			})
			return nil
		})
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].Info.ModTime().After(out[j].Info.ModTime())
	})
	if !isAgyFamilyProvider(provider) && len(out) > 0 {
		// Batch-register newest session paths (oldest-to-newest so newest get highest recency seq)
		// without thrashing sessionPathIndex across thousands of historical JSONL files.
		regCount := len(out)
		if regCount > maxSessionPathIndexEntries/4 {
			regCount = maxSessionPathIndexEntries / 4
		}
		if limit > regCount && limit <= len(out) {
			regCount = limit
		}
		sessionPathMu.Lock()
		for i := regCount - 1; i >= 0; i-- {
			sessionPathIndex[out[i].ConvID] = out[i].Path
			sessionPathSeq[out[i].ConvID] = nextSessionCacheSeqLocked()
		}
		trimStringMapBySeqLocked(sessionPathIndex, sessionPathSeq, maxSessionPathIndexEntries)
		sessionPathMu.Unlock()
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	// Resolve original working directories ONLY for the top-N recent sessions after sorting/truncation.
	for i := range out {
		out[i].Cwd = extractSessionCwdCached(out[i].Provider, out[i].ConvID, out[i].Path, out[i].Info)
	}
	return out
}

func invalidateDiscoverCache() {
	discoverCacheMu.Lock()
	discoverCacheItems = nil
	discoverCacheAt = time.Time{}
	discoverCacheMu.Unlock()
	sessionPathMu.Lock()
	sessionCwdCache = make(map[string]cachedSessionCwd)
	sessionPathMu.Unlock()
	convCreatedCacheMu.Lock()
	convCreatedCache = make(map[string]time.Time)
	convCreatedCacheMu.Unlock()
}

func dedupeAgyFamilySessions(sessions []discoveredSession) []discoveredSession {
	if len(sessions) <= 1 {
		return sessions
	}
	bestByRaw := make(map[string]discoveredSession, len(sessions))
	for _, s := range sessions {
		if !isAgyFamilyProvider(s.Provider) {
			continue
		}
		_, rawID := splitConvID(s.ConvID)
		if rawID == "" {
			continue
		}
		prev, exists := bestByRaw[rawID]
		if !exists {
			bestByRaw[rawID] = s
			continue
		}
		st := s.Info.ModTime()
		pt := prev.Info.ModTime()
		if st.After(pt) || (st.Equal(pt) && s.Provider == providerAgy && prev.Provider != providerAgy) {
			bestByRaw[rawID] = s
		}
	}
	out := make([]discoveredSession, 0, len(sessions))
	emitted := make(map[string]struct{}, len(bestByRaw))
	for _, s := range sessions {
		if !isAgyFamilyProvider(s.Provider) {
			out = append(out, s)
			continue
		}
		_, rawID := splitConvID(s.ConvID)
		if rawID == "" {
			out = append(out, s)
			continue
		}
		if _, done := emitted[rawID]; done {
			continue
		}
		if best, ok := bestByRaw[rawID]; ok && best.ConvID == s.ConvID {
			emitted[rawID] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

func discoverAllSessions(maxTotal int) []discoveredSession {
	discoverCacheMu.Lock()
	if len(discoverCacheItems) > 0 && time.Since(discoverCacheAt) < 4*time.Second {
		cached := discoverCacheItems
		discoverCacheMu.Unlock()
		if maxTotal > 0 && len(cached) > maxTotal {
			out := make([]discoveredSession, maxTotal)
			copy(out, cached[:maxTotal])
			return out
		}
		out := make([]discoveredSession, len(cached))
		copy(out, cached)
		return out
	}
	discoverCacheMu.Unlock()

	var all []discoveredSession
	all = append(all, discoverProviderSessions(providerAgy, 30)...)
	all = append(all, discoverProviderSessions(providerAgyDesktop, 30)...)
	all = append(all, discoverProviderSessions(providerClaude, 20)...)
	all = append(all, discoverProviderSessions(providerCodex, 15)...)
	all = append(all, discoverProviderSessions(providerPi, 15)...)
	all = dedupeAgyFamilySessions(all)
	sort.Slice(all, func(i, j int) bool {
		return all[i].Info.ModTime().After(all[j].Info.ModTime())
	})

	// Refresh recency seq for the active top-N sessions so independent capacity trimming
	// always protects currently visible sessions without coupled full-table wipes.
	if len(all) > 0 {
		sessionPathMu.Lock()
		for i := len(all) - 1; i >= 0; i-- {
			cid := all[i].ConvID
			seq := nextSessionCacheSeqLocked()
			if _, ok := sessionPathIndex[cid]; ok {
				sessionPathSeq[cid] = seq
			}
			if _, ok := sessionCwdIndex[cid]; ok {
				sessionCwdSeq[cid] = seq
			}
			if ce, ok := sessionCwdCache[cid]; ok {
				ce.seq = seq
				sessionCwdCache[cid] = ce
			}
		}
		trimStringMapBySeqLocked(sessionPathIndex, sessionPathSeq, maxSessionPathIndexEntries)
		trimStringMapBySeqLocked(sessionCwdIndex, sessionCwdSeq, maxSessionCwdIndexEntries)
		trimSessionCwdCacheLocked(maxSessionCwdCacheEntries)
		sessionPathMu.Unlock()
	}

	discoverCacheMu.Lock()
	discoverCacheItems = all
	discoverCacheAt = time.Now()
	discoverCacheMu.Unlock()

	if maxTotal > 0 && len(all) > maxTotal {
		out := make([]discoveredSession, maxTotal)
		copy(out, all[:maxTotal])
		return out
	}
	out := make([]discoveredSession, len(all))
	copy(out, all)
	return out
}

// detectedAgentProc describes an active AI CLI process found inside a live wt-mirror tab.
type detectedAgentProc struct {
	PID      uint32
	Provider string
	CmdLine  string
}

func classifyAgentFromCmd(procName, cmdLine string) string {
	base := stripExeSuffix(procName)
	lowerCmd := strings.ReplaceAll(strings.ToLower(cmdLine), "\\", "/")
	switch base {
	case "agy", "agx", "agxy":
		return providerAgy
	case "claude":
		return providerClaude
	case "codex":
		return providerCodex
	case "pi":
		return providerPi
	}
	// Node / Bun / Python / Shell wrapper scripts for Claude Code, Codex, pi, and agy.
	if strings.Contains(lowerCmd, "claude-code") ||
		strings.Contains(lowerCmd, "claude.ps1") ||
		strings.Contains(lowerCmd, "/claude/") ||
		strings.Contains(lowerCmd, "claude/cli") ||
		strings.Contains(lowerCmd, "/bin/claude") {
		return providerClaude
	}
	if strings.Contains(lowerCmd, "@openai/codex") ||
		strings.Contains(lowerCmd, "/codex/") ||
		strings.Contains(lowerCmd, "codex.ps1") ||
		strings.Contains(lowerCmd, "codex.js") ||
		strings.Contains(lowerCmd, "/bin/codex") {
		return providerCodex
	}
	if strings.Contains(lowerCmd, "/.pi/agent") ||
		strings.Contains(lowerCmd, "pi-coding-agent") ||
		strings.Contains(lowerCmd, "/pi.ps1") ||
		strings.Contains(lowerCmd, "/pi.js") ||
		strings.Contains(lowerCmd, "/bin/pi") {
		return providerPi
	}
	if strings.Contains(lowerCmd, "/antigravity-cli/bin/") ||
		strings.Contains(lowerCmd, "/bin/agy") ||
		strings.Contains(lowerCmd, "/bin/agx") ||
		strings.Contains(lowerCmd, "/bin/agxy") ||
		strings.Contains(lowerCmd, "/agx.mjs") ||
		strings.Contains(lowerCmd, "/agx.js") ||
		strings.Contains(lowerCmd, "/agxy.") {
		return providerAgy
	}
	return ""
}

// splitCmdLineTokens splits a Windows/POSIX command line into argument tokens while preserving
// quoted paths and Windows CRT consecutive-backslash escaping before double quotes
// (2n backslashes + " emits n backslashes and toggles quote; 2n+1 backslashes + " emits n backslashes + literal ").
func splitCmdLineTokens(cmdLine string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	inTok := false
	for i := 0; i < len(cmdLine); i++ {
		ch := cmdLine[i]
		if quote != 0 {
			if ch == '\\' && quote == '"' {
				j := i
				for j < len(cmdLine) && cmdLine[j] == '\\' {
					j++
				}
				bsCount := j - i
				if j < len(cmdLine) && cmdLine[j] == '"' {
					for k := 0; k < bsCount/2; k++ {
						cur.WriteByte('\\')
					}
					if bsCount%2 == 1 {
						cur.WriteByte('"')
					} else {
						quote = 0
					}
					i = j
					continue
				}
				for k := 0; k < bsCount; k++ {
					cur.WriteByte('\\')
				}
				i = j - 1
				continue
			}
			if ch == quote {
				quote = 0
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '\\' {
			j := i
			for j < len(cmdLine) && cmdLine[j] == '\\' {
				j++
			}
			bsCount := j - i
			if j < len(cmdLine) && cmdLine[j] == '"' {
				for k := 0; k < bsCount/2; k++ {
					cur.WriteByte('\\')
				}
				inTok = true
				if bsCount%2 == 1 {
					cur.WriteByte('"')
				} else {
					quote = '"'
				}
				i = j
				continue
			}
			for k := 0; k < bsCount; k++ {
				cur.WriteByte('\\')
			}
			inTok = true
			i = j - 1
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
			inTok = true
		case ' ', '\t', '\r', '\n':
			if inTok {
				out = append(out, cur.String())
				cur.Reset()
				inTok = false
			}
		default:
			cur.WriteByte(ch)
			inTok = true
		}
	}
	if inTok {
		out = append(out, cur.String())
	}
	return out
}

func providerFlagsWithValue(provider string) map[string]bool {
	switch provider {
	case providerAgy:
		return map[string]bool{
			"--conversation": true, "--resume": true, "-r": true,
			"--model": true, "-m": true, "--cwd": true, "--dir": true,
			"--config": true, "--profile": true, "--output-format": true,
			"--log-file": true, "--agent": true, "--settings": true,
			"--permission-mode": true, "--approval-mode": true,
		}
	case providerClaude:
		return map[string]bool{
			"--resume": true, "-r": true, "--model": true, "-m": true,
			"--output-format": true, "--input-format": true, "--permission-mode": true,
			"--settings": true, "--setting-sources": true, "--agent": true, "--agents": true,
			"--append-system-prompt": true, "--system-prompt": true, "--add-dir": true,
			"--mcp-config": true, "--session-id": true, "--fallback-model": true,
			"--max-turns": true, "--allowedtools": true, "--disallowedtools": true,
		}
	case providerCodex:
		return map[string]bool{
			"--model": true, "-m": true, "--profile": true, "-p": true,
			"--config": true, "-c": true, "--cd": true, "--sandbox": true, "-s": true,
			"--ask-for-approval": true, "-a": true, "--add-dir": true,
			"--image": true, "-i": true, "--output-last-message": true, "-o": true,
		}
	case providerPi:
		return map[string]bool{
			"--session": true, "--model": true, "--provider": true,
			"--cwd": true, "--dir": true, "--config": true, "--mode": true,
			"--tools": true, "--thinking": true, "--system-prompt": true,
			"--append-system-prompt": true,
		}
	default:
		return map[string]bool{
			"--conversation": true, "--resume": true, "--session": true,
			"--model": true, "--cwd": true, "--dir": true, "--config": true,
		}
	}
}

// isNonInteractiveAgentCmdArgs reports whether a detected agent process's argv represents a
// short-lived non-interactive helper command (e.g. `agy usage --json`, `agy --version`,
// `agy -p /usage`, `codex exec`) rather than a long-lived interactive CLI chat session.
// When losslessArgv is false (e.g. macOS `ps -o args=`, which drops quotes), multi-word
// positional text after a subcommand keyword is treated conservatively as an interactive prompt.
func isNonInteractiveAgentCmdArgs(provider string, tokens []string, losslessArgv bool) bool {
	if len(tokens) <= 1 {
		return false
	}
	args := tokens[1:]
	// If launched through a runtime wrapper (node/bun/deno/python), skip runtime flags and script path.
	switch stripExeSuffix(tokens[0]) {
	case "node", "bun", "deno", "python", "python3":
		idx := 0
		for idx < len(args) && strings.HasPrefix(args[idx], "-") {
			flag := strings.ToLower(args[idx])
			idx++
			// Runtime flags that take a separate value argument.
			if flag == "-r" || flag == "--require" || flag == "--import" || flag == "-e" || flag == "-m" || flag == "-c" {
				if idx < len(args) && !strings.HasPrefix(args[idx], "-") {
					idx++
				}
			}
		}
		if idx < len(args) {
			idx++ // skip wrapper script path (e.g. cli.js / codex.js)
		}
		if idx >= len(args) {
			return false
		}
		args = args[idx:]
	}

	flagsWithValue := providerFlagsWithValue(provider)
	var positionals []string
	for i := 0; i < len(args); i++ {
		rawTok := strings.TrimSpace(args[i])
		tok := strings.ToLower(rawTok)
		if tok == "" {
			continue
		}
		if tok == "--" {
			break
		}
		// Only recognize --version/-v/--help/-h when losslessArgv or before any positional prompt text,
		// so a lossy macOS prompt like `claude fix --help` is not misclassified as non-interactive.
		if (losslessArgv || len(positionals) == 0) &&
			(tok == "--version" || tok == "-v" || tok == "--help" || tok == "-h") {
			return true
		}
		if (provider == providerAgy || provider == providerClaude || provider == providerPi) &&
			(losslessArgv || len(positionals) == 0) &&
			(tok == "-p" || tok == "--print" || strings.HasPrefix(tok, "--print=")) {
			return true
		}
		if strings.HasPrefix(tok, "-") {
			// Match exact case for short flags like `-C` (codex) while lowercasing long flags.
			takesVal := flagsWithValue[tok] || (provider == providerCodex && rawTok == "-C")
			if takesVal && i+1 < len(args) && !strings.HasPrefix(strings.TrimSpace(args[i+1]), "-") {
				i++
			}
			continue
		}
		positionals = append(positionals, tok)
	}

	if len(positionals) == 0 {
		return false
	}
	firstPositional := positionals[0]
	// On lossy argv platforms (macOS `ps -o args=`), an interactive prompt like `agy "help me fix build"`
	// loses quotes and splits into multiple positional words. Be conservative for words that commonly
	// open natural-language prompts when extra free-text positionals follow (except `codex exec`).
	if !losslessArgv && len(positionals) > 1 {
		if provider == providerCodex && (firstPositional == "exec" || firstPositional == "e") {
			return true
		}
		return false
	}
	if firstPositional == "help" || firstPositional == "version" {
		return true
	}
	switch provider {
	case providerAgy:
		switch firstPositional {
		case "usage", "quota", "login", "logout", "auth", "update", "upgrade", "mcp", "doctor", "config", "install", "uninstall", "status":
			return true
		}
	case providerClaude:
		switch firstPositional {
		case "usage", "login", "logout", "auth", "update", "upgrade", "mcp", "doctor", "config", "install", "uninstall", "setup-token":
			return true
		}
	case providerCodex:
		switch firstPositional {
		case "login", "logout", "auth", "exec", "e", "mcp", "mcp-server", "app-server", "completion", "features", "sandbox", "apply", "cloud":
			return true
		}
	case providerPi:
		switch firstPositional {
		case "usage", "login", "logout", "auth", "update", "upgrade", "install", "uninstall", "config", "models":
			return true
		}
	}
	return false
}

// isNonInteractiveAgentCmd parses a quoted command line and delegates to isNonInteractiveAgentCmdArgs.
func isNonInteractiveAgentCmd(provider, cmdLine string) bool {
	tokens := splitCmdLineTokens(strings.TrimSpace(cmdLine))
	return isNonInteractiveAgentCmdArgs(provider, tokens, true)
}

type agentProcCandidate struct {
	PID       uint32
	Provider  string
	CmdLine   string
	Direct    bool
	Depth     int
	StartedAt time.Time
}

func isBetterAgentCandidate(cand, best agentProcCandidate, preferredPID uint32) bool {
	if preferredPID != 0 {
		candPref := cand.PID == preferredPID
		bestPref := best.PID == preferredPID
		if candPref != bestPref {
			return candPref
		}
	}
	if cand.Direct != best.Direct {
		return cand.Direct
	}
	if cand.Depth != best.Depth {
		return cand.Depth < best.Depth
	}
	if cand.StartedAt.IsZero() != best.StartedAt.IsZero() {
		return !cand.StartedAt.IsZero()
	}
	if !cand.StartedAt.IsZero() && !cand.StartedAt.Equal(best.StartedAt) {
		return cand.StartedAt.Before(best.StartedAt)
	}
	return cand.PID < best.PID
}

func selectPrimaryAgentCandidate(cands []agentProcCandidate, preferredPID uint32) (detectedAgentProc, bool) {
	if len(cands) == 0 {
		return detectedAgentProc{}, false
	}
	best := cands[0]
	for _, c := range cands[1:] {
		if isBetterAgentCandidate(c, best, preferredPID) {
			best = c
		}
	}
	return detectedAgentProc{
		PID:      best.PID,
		Provider: best.Provider,
		CmdLine:  best.CmdLine,
	}, true
}

func isDirectAgentBinary(procName string) bool {
	switch stripExeSuffix(procName) {
	case "agy", "agx", "agxy", "claude", "codex", "pi":
		return true
	}
	return false
}

func isAgentCandidateProc(procName string) bool {
	switch stripExeSuffix(procName) {
	case "agy", "agx", "agxy", "claude", "codex", "pi",
		"node", "bun", "deno", "python", "python3":
		return true
	}
	return false
}

// mapAgentPIDsToWT detects agy / claude / codex / pi child processes under live tailterm/wt-mirror tabs.
// preferredByWT optionally supplies the currently bound AgentPID per tab so a live main CLI process
// is never displaced by a sibling helper process (e.g. `agy usage --json`).
func (m *agyManager) mapAgentPIDsToWT(liveSessions []liveSession, preferredByWT map[uint32]uint32) map[uint32]detectedAgentProc {
	if len(liveSessions) == 0 {
		return make(map[uint32]detectedAgentProc)
	}
	procs := snapshotProcesses()
	if len(procs) == 0 {
		return make(map[uint32]detectedAgentProc)
	}
	wtSet := make(map[uint32]bool, len(liveSessions))
	for _, s := range liveSessions {
		wtSet[s.Info.PID] = true
	}

	// Build parent -> children adjacency list and BFS only from live session roots so
	// we never inspect unrelated system processes.
	children := make(map[uint32][]procEntry, len(procs)/2)
	for _, p := range procs {
		if p.PPID != 0 && p.PPID != p.PID {
			children[p.PPID] = append(children[p.PPID], p)
		}
	}

	type cand struct {
		wtPID uint32
		depth int
		proc  procEntry
	}
	var cands []cand
	var needCmdPIDs []uint32

	for wtPID := range wtSet {
		type node struct {
			pid   uint32
			depth int
		}
		queue := []node{{pid: wtPID, depth: 0}}
		visited := map[uint32]bool{wtPID: true}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			if cur.depth >= 12 {
				continue
			}
			for _, ch := range children[cur.pid] {
				if visited[ch.PID] {
					continue
				}
				visited[ch.PID] = true
				if isAgentCandidateProc(ch.Name) {
					cands = append(cands, cand{wtPID: wtPID, depth: cur.depth + 1, proc: ch})
					needCmdPIDs = append(needCmdPIDs, ch.PID)
				}
				queue = append(queue, node{pid: ch.PID, depth: cur.depth + 1})
			}
		}
	}

	cmdMap, argsMap := m.getProcCmdDetailsCached(needCmdPIDs)
	byWT := make(map[uint32][]agentProcCandidate)
	for _, c := range cands {
		cl := cmdMap[c.proc.PID]
		argEntry := argsMap[c.proc.PID]
		// Drop short-lived helper processes that already exited between snapshotProcesses()
		// and cmdline inspection so they cannot slip past isNonInteractiveAgentCmdArgs().
		if cl == "" && len(argEntry.args) == 0 && !isProcessAlive(c.proc.PID) {
			continue
		}
		prov := classifyAgentFromCmd(c.proc.Name, cl)
		if prov == "" || isNonInteractiveAgentCmdArgs(prov, argEntry.args, argEntry.lossless) {
			continue
		}
		byWT[c.wtPID] = append(byWT[c.wtPID], agentProcCandidate{
			PID:      c.proc.PID,
			Provider: prov,
			CmdLine:  cl,
			Direct:   isDirectAgentBinary(c.proc.Name),
			Depth:    c.depth,
		})
	}

	res := make(map[uint32]detectedAgentProc, len(byWT))
	for wtPID, list := range byWT {
		if len(list) > 1 {
			for i := range list {
				list[i].StartedAt = queryProcessStartTime(list[i].PID)
			}
		}
		var pref uint32
		if preferredByWT != nil {
			pref = preferredByWT[wtPID]
		}
		if chosen, ok := selectPrimaryAgentCandidate(list, pref); ok {
			res[wtPID] = chosen
		}
	}
	return res
}

type cachedProcArgs struct {
	args     []string
	lossless bool
}

func (m *agyManager) getProcCmdDetailsCached(pids []uint32) (map[uint32]string, map[uint32]cachedProcArgs) {
	if len(pids) == 0 {
		return nil, nil
	}
	result := make(map[uint32]string, len(pids))
	resultArgs := make(map[uint32]cachedProcArgs, len(pids))
	var missing []uint32

	m.mu.RLock()
	expired := time.Since(m.cmdCacheAt) >= 30*time.Second
	if !expired {
		for _, pid := range pids {
			cl, okCL := m.cmdCache[pid]
			ag, okAg := m.cmdArgsCache[pid]
			if okCL && okAg {
				result[pid] = cl
				resultArgs[pid] = ag
			} else {
				missing = append(missing, pid)
			}
		}
	} else {
		missing = append(missing, pids...)
	}
	m.mu.RUnlock()

	if len(missing) == 0 {
		return result, resultArgs
	}

	queried := make(map[uint32]string, len(missing))
	queriedArgs := make(map[uint32]cachedProcArgs, len(missing))
	for _, pid := range missing {
		// Always store entry (including empty for exited/inaccessible PIDs) to avoid hot re-queries.
		args, lossless := queryProcessCommandArgsNative(pid)
		cl := strings.Join(args, " ")
		if cl == "" {
			cl = queryProcessCommandLineNative(pid)
		}
		queried[pid] = cl
		queriedArgs[pid] = cachedProcArgs{args: args, lossless: lossless}
		result[pid] = cl
		resultArgs[pid] = queriedArgs[pid]
	}

	m.mu.Lock()
	if expired || len(m.cmdCache) > 256 {
		m.cmdCache = make(map[uint32]string, len(queried))
		m.cmdArgsCache = make(map[uint32]cachedProcArgs, len(queriedArgs))
		m.cmdCacheAt = time.Now()
	}
	if m.cmdArgsCache == nil {
		m.cmdArgsCache = make(map[uint32]cachedProcArgs, len(queriedArgs))
	}
	for pid, cl := range queried {
		m.cmdCache[pid] = cl
		m.cmdArgsCache[pid] = queriedArgs[pid]
	}
	m.mu.Unlock()
	return result, resultArgs
}

func (m *agyManager) getProcCmdLinesCached(pids []uint32) map[uint32]string {
	clMap, _ := m.getProcCmdDetailsCached(pids)
	return clMap
}

var sessionFlagRe = regexp.MustCompile(`(?:--conversation|--resume|--session|-r)(?:=|\s+)([^\s"']+)`)

func extractProviderConvIDFromCmdLine(provider, cmdLine string) string {
	m := sessionFlagRe.FindStringSubmatch(cmdLine)
	if len(m) < 2 {
		return ""
	}
	val := strings.Trim(m[1], "\"'")
	if um := uuidInNameRe.FindStringSubmatch(val); len(um) >= 2 {
		if provider == providerAgy {
			return um[1]
		}
		return provider + ":" + um[1]
	}
	if provider == providerAgy && isValidMultiConvID(val) {
		return val
	}
	return ""
}

// ============================================================================
// Unified Transcript & Telemetry Dispatchers
// ============================================================================

func parseTranscriptByConvID(convID string, limit int) ([]AgyChatItem, string, int, error) {
	prov, path := resolveSessionPath(convID)
	if path == "" {
		return nil, "idle", 0, os.ErrNotExist
	}
	var (
		items   []AgyChatItem
		rs      string
		lastSeq int
		err     error
	)
	switch prov {
	case providerClaude:
		items, rs, lastSeq, _, err = parseClaudeJSONL(path, limit)
	case providerCodex:
		items, rs, lastSeq, _, err = parseCodexJSONL(path, limit)
	case providerPi:
		items, rs, lastSeq, _, err = parsePiJSONL(path, limit)
	default:
		items, rs, lastSeq, err = parseAgyTranscript(convID, limit)
	}
	if err == nil && len(items) > 0 {
		items = sanitizeVoiceDirectiveItems(items)
	}
	return items, rs, lastSeq, err
}

func parseTelemetryByConvID(convID string) (AgyContextStats, []AgyBgTask) {
	prov, path := resolveSessionPath(convID)
	if path == "" {
		return AgyContextStats{}, []AgyBgTask{}
	}
	switch prov {
	case providerClaude:
		_, _, _, stats, _ := parseClaudeJSONL(path, 0)
		return stats, []AgyBgTask{}
	case providerCodex:
		_, _, _, stats, _ := parseCodexJSONL(path, 0)
		return stats, []AgyBgTask{}
	case providerPi:
		_, _, _, stats, _ := parsePiJSONL(path, 0)
		return stats, []AgyBgTask{}
	default:
		return parseTelemetryFromTranscript(convID, path)
	}
}

func summarizeGenericToolInput(name string, input map[string]any) (summary, preview string) {
	if len(input) == 0 {
		return "", ""
	}
	for _, key := range []string{"description", "command", "file_path", "path", "pattern", "query", "url"} {
		if v, ok := input[key]; ok {
			s := strings.TrimSpace(fmt.Sprintf("%v", v))
			if s != "" && s != "<nil>" {
				if key == "file_path" || key == "path" {
					s = baseNameAnyOS(s)
				}
				summary = truncateRunes(s, 90)
				break
			}
		}
	}
	var parts []string
	for k, v := range input {
		s := strings.TrimSpace(fmt.Sprintf("%v", v))
		if s == "" || s == "<nil>" {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s: %s", k, truncateRunes(s, 180)))
	}
	sort.Strings(parts)
	preview = truncateRunes(strings.Join(parts, "\n"), 600)
	return summary, preview
}

// ============================================================================
// Claude Code JSONL Parser (~/.claude/projects/<slug>/<uuid>.jsonl)
// ============================================================================

type claudeModelUsageEntry struct {
	ContextWindow int `json:"contextWindow"`
}

func claudeBetaContextLimit(betas []string) int {
	best := 0
	for _, b := range betas {
		lower := strings.ToLower(strings.TrimSpace(b))
		switch {
		case strings.Contains(lower, "context-2m"):
			if best < 2_000_000 {
				best = 2_000_000
			}
		case strings.Contains(lower, "context-1m"):
			if best < 1_000_000 {
				best = 1_000_000
			}
		}
	}
	return best
}

func modelKeyMatchesBase(candidate, base string) bool {
	cand := strings.ToLower(strings.TrimSpace(candidate))
	b := strings.ToLower(strings.TrimSpace(base))
	if cand == "" || b == "" {
		return false
	}
	if cand == b {
		return true
	}
	if strings.HasPrefix(cand, b) {
		rest := cand[len(b):]
		return strings.HasPrefix(rest, "[") || strings.HasPrefix(rest, "(")
	}
	return false
}

func matchClaudeCostStateContext(modelUsage map[string]claudeModelUsageEntry, currentModel string, allowSuffixUpgrade bool, betaConfirmed1M bool) (matchedModel string, contextLimit int) {
	if len(modelUsage) == 0 {
		return "", 0
	}
	keys := make([]string, 0, len(modelUsage))
	for k := range modelUsage {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	pick := func(k string, entry claudeModelUsageEntry) (string, int) {
		if entry.ContextWindow > 0 {
			return k, entry.ContextWindow
		}
		if explicit := parseExplicitModelContextSuffix(k); explicit > 0 {
			return k, explicit
		}
		return k, 0
	}

	cur := strings.TrimSpace(currentModel)
	if cur != "" {
		lowerCur := strings.ToLower(cur)
		exactKey := ""
		var exactEntry claudeModelUsageEntry
		for _, k := range keys {
			if strings.ToLower(strings.TrimSpace(k)) == lowerCur {
				exactKey = k
				exactEntry = modelUsage[k]
				break
			}
		}
		if exactKey != "" {
			mk, lim := pick(exactKey, exactEntry)
			if lim > 0 {
				return mk, lim
			}
			// Both an exact unsuffixed key and a suffixed variant (e.g. "claude-sonnet-4"
			// and "claude-sonnet-4[1m]") coexist after switching modes in the same session:
			// only upgrade to the suffixed variant if the latest api-request confirmed 1M beta.
			if !betaConfirmed1M || !allowSuffixUpgrade {
				return exactKey, 0
			}
		}
		if allowSuffixUpgrade {
			for _, k := range keys {
				if !modelKeyMatchesBase(k, cur) {
					continue
				}
				mk, lim := pick(k, modelUsage[k])
				if lim > 0 {
					return mk, lim
				}
			}
		}
		return exactKey, 0
	}
	if len(keys) == 1 {
		return pick(keys[0], modelUsage[keys[0]])
	}
	return "", 0
}

var (
	claudeSettingsCtxMu      sync.Mutex
	claudeSettingsCtxPath    string
	claudeSettingsCtxModTime time.Time
	claudeSettingsCtxSize    int64
	claudeSettingsCtxModels  []string

	piModelsCtxMu      sync.Mutex
	piModelsCtxPath    string
	piModelsCtxModTime time.Time
	piModelsCtxSize    int64
	piModelsCtxByKey   map[string]int
	piModelsCtxByID    map[string]int
)

func lookupClaudeSettingsModelContext(baseModel string) (string, int) {
	if strings.TrimSpace(baseModel) == "" {
		return "", 0
	}
	settingsPath := filepath.Join(homeDirSafe(), ".claude", "settings.json")
	fi, err := os.Stat(settingsPath)
	if err != nil {
		return "", 0
	}

	claudeSettingsCtxMu.Lock()
	var models []string
	if claudeSettingsCtxPath == settingsPath && claudeSettingsCtxModTime.Equal(fi.ModTime()) && claudeSettingsCtxSize == fi.Size() {
		models = claudeSettingsCtxModels
	} else {
		var parsed []string
		ok := false
		if raw, rerr := os.ReadFile(settingsPath); rerr == nil {
			var cfg struct {
				Model string `json:"model"`
				Env   struct {
					AnthropicModel string `json:"ANTHROPIC_MODEL"`
				} `json:"env"`
			}
			if json.Unmarshal(raw, &cfg) == nil {
				ok = true
				if m := strings.TrimSpace(cfg.Model); m != "" {
					parsed = append(parsed, m)
				}
				if m := strings.TrimSpace(cfg.Env.AnthropicModel); m != "" {
					parsed = append(parsed, m)
				}
			}
		}
		if ok {
			claudeSettingsCtxPath = settingsPath
			claudeSettingsCtxModTime = fi.ModTime()
			claudeSettingsCtxSize = fi.Size()
			claudeSettingsCtxModels = parsed
			models = parsed
		} else if claudeSettingsCtxPath == settingsPath {
			models = claudeSettingsCtxModels
		}
	}
	claudeSettingsCtxMu.Unlock()

	for _, cand := range models {
		if modelKeyMatchesBase(cand, baseModel) {
			if lim := parseExplicitModelContextSuffix(cand); lim > 0 {
				return cand, lim
			}
		}
	}
	return "", 0
}

func lookupPiModelContextWindow(provider, modelID string) int {
	id := strings.ToLower(strings.TrimSpace(modelID))
	if id == "" {
		return 0
	}
	prov := strings.ToLower(strings.TrimSpace(provider))
	modelsPath := filepath.Join(homeDirSafe(), ".pi", "agent", "models.json")
	fi, err := os.Stat(modelsPath)
	if err != nil {
		return 0
	}

	piModelsCtxMu.Lock()
	defer piModelsCtxMu.Unlock()
	byKey := piModelsCtxByKey
	byID := piModelsCtxByID
	if piModelsCtxPath != modelsPath || !piModelsCtxModTime.Equal(fi.ModTime()) || piModelsCtxSize != fi.Size() {
		nextByKey := make(map[string]int)
		nextByID := make(map[string]int)
		ok := false
		if raw, rerr := os.ReadFile(modelsPath); rerr == nil {
			var cfg struct {
				Providers map[string]struct {
					Models []struct {
						ID            string `json:"id"`
						ContextWindow int    `json:"contextWindow"`
					} `json:"models"`
				} `json:"providers"`
			}
			if json.Unmarshal(raw, &cfg) == nil {
				ok = true
				for pName, pCfg := range cfg.Providers {
					lp := strings.ToLower(strings.TrimSpace(pName))
					for _, m := range pCfg.Models {
						lid := strings.ToLower(strings.TrimSpace(m.ID))
						if lid == "" || m.ContextWindow <= 0 {
							continue
						}
						nextByKey[lp+"/"+lid] = m.ContextWindow
						if prev, exists := nextByID[lid]; !exists || m.ContextWindow > prev {
							nextByID[lid] = m.ContextWindow
						}
					}
				}
			}
		}
		if ok {
			piModelsCtxPath = modelsPath
			piModelsCtxModTime = fi.ModTime()
			piModelsCtxSize = fi.Size()
			piModelsCtxByKey = nextByKey
			piModelsCtxByID = nextByID
			byKey = nextByKey
			byID = nextByID
		} else if piModelsCtxPath != modelsPath {
			return 0
		}
	}

	if prov != "" {
		if lim := byKey[prov+"/"+id]; lim > 0 {
			return lim
		}
	}
	return byID[id]
}

func parseClaudeJSONL(path string, limit int) ([]AgyChatItem, string, int, AgyContextStats, error) {
	var stats AgyContextStats

	f, err := os.Open(path)
	if err != nil {
		return nil, "idle", 0, stats, err
	}
	defer f.Close()

	var items []AgyChatItem
	toolCardByUseID := make(map[string]struct{ itemIdx, toolIdx int })
	runState := "idle"
	seq := 0
	lastReqModel := ""
	lastReqHasBetas := false
	betaContextLimit := 0
	var lastCostModelUsage map[string]claudeModelUsageEntry

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 12*1024*1024)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec struct {
			Type        string          `json:"type"`
			Subtype     string          `json:"subtype"`
			IsSidechain bool            `json:"isSidechain"`
			IsError     bool            `json:"isError"`
			Error       json.RawMessage `json:"error"`
			Timestamp   string          `json:"timestamp"`
			Params      *struct {
				Model string   `json:"model"`
				Betas []string `json:"betas"`
			} `json:"params"`
			ModelUsage map[string]claudeModelUsageEntry `json:"modelUsage"`
			Message    *struct {
				Role       string          `json:"role"`
				Model      string          `json:"model"`
				StopReason string          `json:"stop_reason"`
				Content    json.RawMessage `json:"content"`
				Usage      *struct {
					InputTokens              int `json:"input_tokens"`
					CacheReadInputTokens     int `json:"cache_read_input_tokens"`
					CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
					OutputTokens             int `json:"output_tokens"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.IsSidechain {
			continue
		}
		if rec.Message == nil {
			switch rec.Type {
			case "api-request":
				runState = "running"
				if rec.Params != nil {
					if m := strings.TrimSpace(rec.Params.Model); m != "" {
						lastReqModel = m
					}
					lastReqHasBetas = len(rec.Params.Betas) > 0
					betaContextLimit = claudeBetaContextLimit(rec.Params.Betas)
				}
			case "call-started":
				runState = "running"
			case "cost-state":
				if len(rec.ModelUsage) > 0 {
					lastCostModelUsage = rec.ModelUsage
				}
			case "system":
				if rec.Subtype == "turn_duration" || rec.Subtype == "stop_hook_summary" {
					runState = "idle"
				}
			case "error":
				seq++
				errMsg := extractRawErrorMessage(rec.Error)
				if errMsg == "" {
					errMsg = "执行出错"
				}
				items = append(items, AgyChatItem{
					Seq:       seq,
					ID:        fmt.Sprintf("cl-%d", seq),
					Role:      "system",
					Content:   errMsg,
					Status:    "error",
					CreatedAt: rec.Timestamp,
				})
				runState = "error"
			}
			if rec.IsError {
				runState = "error"
			}
			continue
		}
		seq++
		stats.TotalSteps++

		switch rec.Type {
		case "user":
			rawContent := bytes.TrimSpace(rec.Message.Content)
			if len(rawContent) == 0 {
				continue
			}
			if rawContent[0] == '"' {
				var text string
				if json.Unmarshal(rawContent, &text) == nil {
					text = strings.TrimSpace(text)
					if text != "" && !strings.HasPrefix(text, "<local-command") && !strings.HasPrefix(text, "<command-name>") {
						items = append(items, AgyChatItem{
							Seq:       seq,
							ID:        fmt.Sprintf("cl-%d", seq),
							Role:      "user",
							Content:   text,
							Status:    "done",
							CreatedAt: rec.Timestamp,
						})
						stats.UserTurns++
						runState = "running"
					}
				}
			} else if rawContent[0] == '[' {
				var blocks []struct {
					Type      string          `json:"type"`
					Text      string          `json:"text"`
					ToolUseID string          `json:"tool_use_id"`
					Content   json.RawMessage `json:"content"`
					IsError   bool            `json:"is_error"`
				}
				if json.Unmarshal(rawContent, &blocks) == nil {
					var userTexts []string
					for _, b := range blocks {
						if b.Type == "tool_result" {
							outText := extractFlexContentText(b.Content)
							if loc, ok := toolCardByUseID[b.ToolUseID]; ok && loc.itemIdx < len(items) {
								card := &items[loc.itemIdx]
								if loc.toolIdx < len(card.Tools) {
									card.Tools[loc.toolIdx].OutputPreview = truncateRunes(outText, 1800)
									if b.IsError {
										card.Tools[loc.toolIdx].Status = "error"
									} else {
										card.Tools[loc.toolIdx].Status = "done"
									}
									recomputeToolCardStatus(card)
								}
							}
							runState = "running"
						} else if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
							userTexts = append(userTexts, strings.TrimSpace(b.Text))
						}
					}
					if len(userTexts) > 0 {
						items = append(items, AgyChatItem{
							Seq:       seq,
							ID:        fmt.Sprintf("cl-%d", seq),
							Role:      "user",
							Content:   strings.Join(userTexts, "\n"),
							Status:    "done",
							CreatedAt: rec.Timestamp,
						})
						stats.UserTurns++
						runState = "running"
					}
				}
			}

		case "assistant":
			if rec.Message.Model != "" {
				stats.Model = rec.Message.Model
			}
			if u := rec.Message.Usage; u != nil && (u.InputTokens > 0 || u.CacheReadInputTokens > 0 || u.CacheCreationInputTokens > 0) {
				stats.InputTokens = u.InputTokens + u.CacheCreationInputTokens
				stats.CacheReadTokens = u.CacheReadInputTokens
				stats.OutputTokens = u.OutputTokens
				stats.ContextUsed = stats.InputTokens + stats.CacheReadTokens
			}
			var blocks []struct {
				Type     string         `json:"type"`
				Text     string         `json:"text"`
				Thinking string         `json:"thinking"`
				ID       string         `json:"id"`
				Name     string         `json:"name"`
				Input    map[string]any `json:"input"`
			}
			if json.Unmarshal(rec.Message.Content, &blocks) != nil {
				continue
			}
			var thinkParts, textParts []string
			var tools []AgyChatTool
			var toolIDs []string
			for _, b := range blocks {
				switch b.Type {
				case "thinking":
					if s := strings.TrimSpace(b.Thinking); s != "" {
						thinkParts = append(thinkParts, s)
					}
				case "text":
					if s := strings.TrimSpace(b.Text); s != "" {
						textParts = append(textParts, s)
					}
				case "tool_use":
					sum, prev := summarizeGenericToolInput(b.Name, b.Input)
					var planSteps []AgyPlanStep
					if len(b.Input) > 0 && (strings.EqualFold(b.Name, "TodoWrite") || strings.EqualFold(b.Name, "todo_write") || strings.EqualFold(b.Name, "update_steps")) {
						if steps := parsePlanStepsFromToolCall(rawAgyToolReq{Name: b.Name, Args: b.Input}); len(steps) > 0 {
							planSteps = steps
							sum, prev = formatPlanStepsSummaryAndPreview(steps)
						}
					}
					tools = append(tools, AgyChatTool{
						Name:        b.Name,
						Summary:     sum,
						ArgsPreview: prev,
						Status:      "running",
						PlanSteps:   planSteps,
					})
					toolIDs = append(toolIDs, b.ID)
				}
			}
			thinking := truncateRunes(strings.Join(thinkParts, "\n"), 1200)
			if len(tools) > 0 {
				items = append(items, AgyChatItem{
					Seq:       seq,
					ID:        fmt.Sprintf("cl-%d", seq),
					Role:      "tool",
					Content:   strings.Join(textParts, "\n"),
					Thinking:  thinking,
					Status:    "running",
					CreatedAt: rec.Timestamp,
					Model:     rec.Message.Model,
					Tools:     tools,
				})
				itemIdx := len(items) - 1
				for ti, tid := range toolIDs {
					if tid != "" {
						toolCardByUseID[tid] = struct{ itemIdx, toolIdx int }{itemIdx, ti}
					}
				}
				runState = "running"
			} else if len(textParts) > 0 {
				items = append(items, AgyChatItem{
					Seq:       seq,
					ID:        fmt.Sprintf("cl-%d", seq),
					Role:      "assistant",
					Content:   strings.Join(textParts, "\n\n"),
					Thinking:  thinking,
					Status:    "done",
					CreatedAt: rec.Timestamp,
					Model:     rec.Message.Model,
				})
				if rec.Message.StopReason == "tool_use" {
					runState = "running"
				} else {
					runState = "idle"
				}
			} else if len(thinkParts) > 0 {
				runState = "running"
			}
		}
		if rec.IsError {
			if len(items) > 0 && items[len(items)-1].Seq == seq {
				items[len(items)-1].Status = "error"
			} else {
				errMsg := extractRawErrorMessage(rec.Error)
				if errMsg == "" {
					errMsg = "执行出错"
				}
				items = append(items, AgyChatItem{
					Seq:       seq,
					ID:        fmt.Sprintf("cl-%d", seq),
					Role:      "system",
					Content:   errMsg,
					Status:    "error",
					CreatedAt: rec.Timestamp,
				})
			}
			runState = "error"
		}
	}

	if stats.Model == "" && lastReqModel != "" {
		stats.Model = lastReqModel
	}
	reqMatchesModel := lastReqModel == "" || modelKeyMatchesBase(lastReqModel, stats.Model) || modelKeyMatchesBase(stats.Model, lastReqModel)
	betaConfirmed1M := reqMatchesModel && betaContextLimit > 0
	explicitNon1M := reqMatchesModel && lastReqHasBetas && betaContextLimit == 0

	if matchedModel, costLimit := matchClaudeCostStateContext(lastCostModelUsage, stats.Model, !explicitNon1M, betaConfirmed1M); matchedModel != "" {
		if parseExplicitModelContextSuffix(stats.Model) == 0 && parseExplicitModelContextSuffix(matchedModel) > 0 {
			stats.Model = matchedModel
		}
		if costLimit > 0 {
			stats.ContextLimit = costLimit
		}
	}
	if stats.ContextLimit <= 0 && betaConfirmed1M {
		stats.ContextLimit = betaContextLimit
	}
	if stats.ContextLimit <= 0 {
		if explicit := parseExplicitModelContextSuffix(stats.Model); explicit > 0 {
			stats.ContextLimit = explicit
		} else if !explicitNon1M {
			if settingsModel, settingsLimit := lookupClaudeSettingsModelContext(stats.Model); settingsLimit > 0 {
				stats.Model = settingsModel
				stats.ContextLimit = settingsLimit
			}
		}
	}

	finalizeProviderRunStateAndStats(path, items, &runState, &stats)
	if limit > 0 && len(items) > limit {
		items = items[len(items)-limit:]
	}
	return items, runState, seq, stats, nil
}

// ============================================================================
// pi Agent JSONL Parser (~/.pi/agent/sessions/<slug>/<ts>_<uuid>.jsonl)
// ============================================================================

func parsePiJSONL(path string, limit int) ([]AgyChatItem, string, int, AgyContextStats, error) {
	var stats AgyContextStats

	f, err := os.Open(path)
	if err != nil {
		return nil, "idle", 0, stats, err
	}
	defer f.Close()

	var items []AgyChatItem
	toolCardByCallID := make(map[string]struct{ itemIdx, toolIdx int })
	runState := "idle"
	seq := 0
	lastProvider := ""

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 12*1024*1024)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Provider  string `json:"provider"`
			ModelID   string `json:"modelId"`
			Message   *struct {
				Role         string          `json:"role"`
				Model        string          `json:"model"`
				ToolCallID   string          `json:"toolCallId"`
				ToolName     string          `json:"toolName"`
				IsError      bool            `json:"isError"`
				StopReason   string          `json:"stopReason"`
				ErrorMessage string          `json:"errorMessage"`
				Content      json.RawMessage `json:"content"`
				Usage        *struct {
					Input       int `json:"input"`
					Output      int `json:"output"`
					CacheRead   int `json:"cacheRead"`
					CacheWrite  int `json:"cacheWrite"`
					TotalTokens int `json:"totalTokens"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		seq++
		stats.TotalSteps++

		if rec.Type == "model_change" && rec.ModelID != "" {
			stats.Model = rec.ModelID
			if rec.Provider != "" {
				lastProvider = rec.Provider
			}
			continue
		}
		if rec.Type != "message" || rec.Message == nil {
			continue
		}

		switch rec.Message.Role {
		case "user":
			text := strings.TrimSpace(extractFlexContentText(rec.Message.Content))
			if text != "" {
				items = append(items, AgyChatItem{
					Seq:       seq,
					ID:        fmt.Sprintf("pi-%d", seq),
					Role:      "user",
					Content:   text,
					Status:    "done",
					CreatedAt: rec.Timestamp,
				})
				stats.UserTurns++
				runState = "running"
			}

		case "assistant":
			if rec.Message.Model != "" {
				stats.Model = rec.Message.Model
			}
			if u := rec.Message.Usage; u != nil && (u.Input > 0 || u.CacheRead > 0 || u.TotalTokens > 0) {
				stats.InputTokens = u.Input + u.CacheWrite
				stats.CacheReadTokens = u.CacheRead
				stats.OutputTokens = u.Output
				used := stats.InputTokens + stats.CacheReadTokens
				if used == 0 && u.TotalTokens > 0 {
					used = u.TotalTokens
				}
				stats.ContextUsed = used
			}
			isPiError := strings.EqualFold(strings.TrimSpace(rec.Message.StopReason), "error") ||
				strings.TrimSpace(rec.Message.ErrorMessage) != ""
			var blocks []struct {
				Type      string         `json:"type"`
				Text      string         `json:"text"`
				Thinking  string         `json:"thinking"`
				ID        string         `json:"id"`
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			blocksErr := json.Unmarshal(rec.Message.Content, &blocks)
			if blocksErr != nil && !isPiError {
				continue
			}
			var thinkParts, textParts []string
			var tools []AgyChatTool
			var callIDs []string
			if blocksErr == nil {
				for _, b := range blocks {
					switch b.Type {
					case "thinking":
						if s := strings.TrimSpace(b.Thinking); s != "" {
							thinkParts = append(thinkParts, s)
						}
					case "text":
						if s := strings.TrimSpace(b.Text); s != "" {
							textParts = append(textParts, s)
						}
					case "toolCall", "tool_use":
						sum, prev := summarizeGenericToolInput(b.Name, b.Arguments)
						tools = append(tools, AgyChatTool{
							Name:        b.Name,
							Summary:     sum,
							ArgsPreview: prev,
							Status:      "running",
						})
						callIDs = append(callIDs, b.ID)
					}
				}
			}
			thinking := truncateRunes(strings.Join(thinkParts, "\n"), 1200)
			if isPiError {
				errBody := strings.TrimSpace(rec.Message.ErrorMessage)
				if errBody == "" && len(textParts) > 0 {
					errBody = strings.Join(textParts, "\n\n")
				}
				if errBody == "" {
					errBody = "请求失败"
				}
				items = append(items, AgyChatItem{
					Seq:       seq,
					ID:        fmt.Sprintf("pi-%d", seq),
					Role:      "assistant",
					Content:   errBody,
					Thinking:  thinking,
					Status:    "error",
					CreatedAt: rec.Timestamp,
					Model:     stats.Model,
				})
				runState = "error"
			} else if len(tools) > 0 {
				items = append(items, AgyChatItem{
					Seq:       seq,
					ID:        fmt.Sprintf("pi-%d", seq),
					Role:      "tool",
					Content:   strings.Join(textParts, "\n"),
					Thinking:  thinking,
					Status:    "running",
					CreatedAt: rec.Timestamp,
					Model:     stats.Model,
					Tools:     tools,
				})
				itemIdx := len(items) - 1
				for ti, cid := range callIDs {
					if cid != "" {
						toolCardByCallID[cid] = struct{ itemIdx, toolIdx int }{itemIdx, ti}
					}
				}
				runState = "running"
			} else if len(textParts) > 0 {
				items = append(items, AgyChatItem{
					Seq:       seq,
					ID:        fmt.Sprintf("pi-%d", seq),
					Role:      "assistant",
					Content:   strings.Join(textParts, "\n\n"),
					Thinking:  thinking,
					Status:    "done",
					CreatedAt: rec.Timestamp,
					Model:     stats.Model,
				})
				runState = "idle"
			} else if len(thinkParts) > 0 {
				runState = "running"
			}

		case "toolResult":
			outText := extractFlexContentText(rec.Message.Content)
			if loc, ok := toolCardByCallID[rec.Message.ToolCallID]; ok && loc.itemIdx < len(items) {
				card := &items[loc.itemIdx]
				if loc.toolIdx < len(card.Tools) {
					card.Tools[loc.toolIdx].OutputPreview = truncateRunes(outText, 1800)
					if rec.Message.IsError {
						card.Tools[loc.toolIdx].Status = "error"
					} else {
						card.Tools[loc.toolIdx].Status = "done"
					}
					recomputeToolCardStatus(card)
				}
			}
			runState = "running"
		}
	}

	if stats.ContextLimit <= 0 {
		if lim := lookupPiModelContextWindow(lastProvider, stats.Model); lim > 0 {
			stats.ContextLimit = lim
		}
	}

	finalizeProviderRunStateAndStats(path, items, &runState, &stats)
	if limit > 0 && len(items) > limit {
		items = items[len(items)-limit:]
	}
	return items, runState, seq, stats, nil
}

// ============================================================================
// Codex CLI JSONL Parser (~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl)
// ============================================================================

func parseCodexJSONL(path string, limit int) ([]AgyChatItem, string, int, AgyContextStats, error) {
	var stats AgyContextStats

	f, err := os.Open(path)
	if err != nil {
		return nil, "idle", 0, stats, err
	}
	defer f.Close()

	var items []AgyChatItem
	toolCardByCallID := make(map[string]struct{ itemIdx, toolIdx int })
	runState := "idle"
	seq := 0
	lastUserText := ""

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 12*1024*1024)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec struct {
			Timestamp string          `json:"timestamp"`
			Type      string          `json:"type"`
			Payload   json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		seq++
		stats.TotalSteps++

		switch rec.Type {
		case "event_msg":
			var ev struct {
				Type           string          `json:"type"`
				Message        string          `json:"message"`
				Error          json.RawMessage `json:"error"`
				ThreadSettings *struct {
					Model string `json:"model"`
				} `json:"thread_settings"`
				Info *struct {
					LastTokenUsage *struct {
						InputTokens       int `json:"input_tokens"`
						CachedInputTokens int `json:"cached_input_tokens"`
						OutputTokens      int `json:"output_tokens"`
						TotalTokens       int `json:"total_tokens"`
					} `json:"last_token_usage"`
					ModelContextWindow int `json:"model_context_window"`
				} `json:"info"`
				Item *struct {
					Type    string          `json:"type"`
					Content json.RawMessage `json:"content"`
					Text    string          `json:"text"`
				} `json:"item"`
			}
			if json.Unmarshal(rec.Payload, &ev) != nil {
				continue
			}
			switch ev.Type {
			case "thread_settings_applied":
				if ev.ThreadSettings != nil && ev.ThreadSettings.Model != "" {
					stats.Model = ev.ThreadSettings.Model
				}
			case "token_count":
				if ev.Info != nil {
					if ev.Info.ModelContextWindow > 0 {
						stats.ContextLimit = ev.Info.ModelContextWindow
					}
					if u := ev.Info.LastTokenUsage; u != nil && (u.InputTokens > 0 || u.TotalTokens > 0) {
						stats.InputTokens = u.InputTokens - u.CachedInputTokens
						if stats.InputTokens < 0 {
							stats.InputTokens = u.InputTokens
						}
						stats.CacheReadTokens = u.CachedInputTokens
						stats.OutputTokens = u.OutputTokens
						stats.ContextUsed = u.InputTokens
					}
				}
			case "user_message":
				txt := strings.TrimSpace(ev.Message)
				if txt != "" && txt != lastUserText {
					lastUserText = txt
					items = append(items, AgyChatItem{
						Seq: seq, ID: fmt.Sprintf("cx-%d", seq), Role: "user",
						Content: txt, Status: "done", CreatedAt: rec.Timestamp,
					})
					stats.UserTurns++
					runState = "running"
				}
			case "agent_message":
				txt := strings.TrimSpace(ev.Message)
				if txt != "" {
					items = append(items, AgyChatItem{
						Seq: seq, ID: fmt.Sprintf("cx-%d", seq), Role: "assistant",
						Content: txt, Status: "done", CreatedAt: rec.Timestamp, Model: stats.Model,
					})
					runState = "idle"
				}
			case "item_completed":
				if ev.Item != nil && ev.Item.Type == "UserMessage" {
					txt := strings.TrimSpace(extractFlexContentText(ev.Item.Content))
					if txt != "" && txt != lastUserText {
						lastUserText = txt
						items = append(items, AgyChatItem{
							Seq: seq, ID: fmt.Sprintf("cx-%d", seq), Role: "user",
							Content: txt, Status: "done", CreatedAt: rec.Timestamp,
						})
						stats.UserTurns++
						runState = "running"
					}
				} else if ev.Item != nil && ev.Item.Type == "AgentMessage" {
					txt := strings.TrimSpace(ev.Item.Text)
					if txt == "" {
						txt = strings.TrimSpace(extractFlexContentText(ev.Item.Content))
					}
					if txt != "" {
						items = append(items, AgyChatItem{
							Seq: seq, ID: fmt.Sprintf("cx-%d", seq), Role: "assistant",
							Content: txt, Status: "done", CreatedAt: rec.Timestamp, Model: stats.Model,
						})
						runState = "idle"
					}
				}
			case "task_complete", "turn_aborted":
				runState = "idle"
			case "error", "task_failed":
				errMsg := strings.TrimSpace(ev.Message)
				if errMsg == "" {
					errMsg = extractRawErrorMessage(ev.Error)
				}
				if errMsg == "" {
					errMsg = "执行出错"
				}
				items = append(items, AgyChatItem{
					Seq: seq, ID: fmt.Sprintf("cx-%d", seq), Role: "system",
					Content: errMsg, Status: "error", CreatedAt: rec.Timestamp, Model: stats.Model,
				})
				runState = "error"
			}

		case "error", "task_failed":
			errMsg := extractRawErrorMessage(rec.Payload)
			if errMsg == "" {
				errMsg = "执行出错"
			}
			items = append(items, AgyChatItem{
				Seq: seq, ID: fmt.Sprintf("cx-%d", seq), Role: "system",
				Content: errMsg, Status: "error", CreatedAt: rec.Timestamp, Model: stats.Model,
			})
			runState = "error"

		case "response_item":
			var ri struct {
				Type      string          `json:"type"`
				Role      string          `json:"role"`
				Name      string          `json:"name"`
				CallID    string          `json:"call_id"`
				Arguments string          `json:"arguments"`
				Input     string          `json:"input"`
				Output    string          `json:"output"`
				Content   json.RawMessage `json:"content"`
			}
			if json.Unmarshal(rec.Payload, &ri) != nil {
				continue
			}
			switch ri.Type {
			case "message":
				if ri.Role == "assistant" {
					txt := strings.TrimSpace(extractFlexContentText(ri.Content))
					if txt != "" {
						items = append(items, AgyChatItem{
							Seq: seq, ID: fmt.Sprintf("cx-%d", seq), Role: "assistant",
							Content: txt, Status: "done", CreatedAt: rec.Timestamp, Model: stats.Model,
						})
						runState = "idle"
					}
				}
			case "reasoning":
				runState = "running"
			case "function_call", "custom_tool_call":
				rawArgs := ri.Arguments
				if rawArgs == "" {
					rawArgs = ri.Input
				}
				var argMap map[string]any
				_ = json.Unmarshal([]byte(rawArgs), &argMap)
				sum, prev := summarizeGenericToolInput(ri.Name, argMap)
				if prev == "" {
					prev = truncateRunes(rawArgs, 500)
				}
				items = append(items, AgyChatItem{
					Seq: seq, ID: fmt.Sprintf("cx-%d", seq), Role: "tool", Status: "running",
					CreatedAt: rec.Timestamp, Model: stats.Model,
					Tools: []AgyChatTool{{Name: ri.Name, Summary: sum, ArgsPreview: prev, Status: "running"}},
				})
				if ri.CallID != "" {
					toolCardByCallID[ri.CallID] = struct{ itemIdx, toolIdx int }{len(items) - 1, 0}
				}
				runState = "running"
			case "function_call_output", "custom_tool_call_output":
				if loc, ok := toolCardByCallID[ri.CallID]; ok && loc.itemIdx < len(items) {
					card := &items[loc.itemIdx]
					if loc.toolIdx < len(card.Tools) {
						card.Tools[loc.toolIdx].OutputPreview = truncateRunes(ri.Output, 1800)
						card.Tools[loc.toolIdx].Status = "done"
						recomputeToolCardStatus(card)
					}
				}
				runState = "running"
			}
		}
	}

	finalizeProviderRunStateAndStats(path, items, &runState, &stats)
	if limit > 0 && len(items) > limit {
		items = items[len(items)-limit:]
	}
	return items, runState, seq, stats, nil
}

func extractFlexContentText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
		return ""
	}
	if trimmed[0] == '[' {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(trimmed, &parts) == nil {
			var out []string
			for _, p := range parts {
				if (p.Type == "" || p.Type == "text" || p.Type == "input_text" || p.Type == "output_text") && strings.TrimSpace(p.Text) != "" {
					out = append(out, p.Text)
				}
			}
			return strings.Join(out, "\n")
		}
	}
	return ""
}

func recomputeToolCardStatus(card *AgyChatItem) {
	anyRunning, anyError := false, false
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

func finalizeProviderRunStateAndStats(path string, items []AgyChatItem, runState *string, stats *AgyContextStats) {
	if fi, err := os.Stat(path); err == nil {
		*runState = applyTranscriptIdleCutoff(*runState, fi.ModTime(), hasActiveRunningTool(items))
	}
	if stats.ContextLimit <= 0 {
		stats.ContextLimit = estimateModelContextLimit(stats.Model)
	}
	// Physical reality guard: if actual prompt usage exceeds the estimated/default window
	// by more than 20% (e.g. 839.8K tokens on an unannotated 1M model previously capped at 200K),
	// promote the window to the next standard tier rather than showing an impossible >100% ratio.
	if stats.ContextLimit > 0 && stats.ContextUsed > stats.ContextLimit+stats.ContextLimit/5 {
		switch {
		case stats.ContextUsed <= 1_000_000 && stats.ContextLimit < 1_000_000:
			stats.ContextLimit = 1_000_000
		case stats.ContextUsed <= 2_000_000 && stats.ContextLimit < 2_000_000:
			stats.ContextLimit = 2_000_000
		}
	}
	if stats.ContextLimit > 0 && stats.ContextUsed > 0 {
		stats.ContextPercent = float64(stats.ContextUsed) * 100.0 / float64(stats.ContextLimit)
		stats.CacheHitPercent = float64(stats.CacheReadTokens) * 100.0 / float64(stats.ContextUsed)
	}
}

// summarizeConversationMetaFast builds list-view metadata in <1ms even for multi-MB JSONL logs
// by reading only head+tail windows when file size exceeds 512 KiB.
func summarizeConversationMetaFast(convID string, fi os.FileInfo) AgyConversationSummary {
	s, _ := summarizeConversationMetaFastWithToolState(convID, fi)
	return s
}

func summarizeConversationMetaFastWithToolState(convID string, fi os.FileInfo) (AgyConversationSummary, bool) {
	prov, rawID := splitConvID(convID)
	s := AgyConversationSummary{
		ConversationID: convID,
		Provider:       prov,
		Title:          rawID[:minInt(8, len(rawID))],
		UpdatedAt:      fi.ModTime().UTC().Format(time.RFC3339),
		RunState:       "idle",
	}
	_, path := resolveSessionPath(convID)
	if path == "" {
		return s, false
	}
	if fi.Size() <= 512*1024 {
		items, runState, lastSeq, err := parseTranscriptByConvID(convID, 0)
		if err != nil {
			return s, false
		}
		runningTool := hasActiveRunningTool(items)
		s.RunState, s.StateReason = deriveRichRunStateWithReason(items, runState, fi.ModTime())
		s.StateSeq = lastSeq
		s.MessageCount = len(items)
		s.Title, s.Preview = deriveTitleAndPreview(convID, items)
		return s, runningTool
	}

	// Fast head + tail scan for large JSONL transcripts (>512 KiB).
	f, err := os.Open(path)
	if err != nil {
		return s, false
	}
	defer f.Close()

	headBuf := make([]byte, 96*1024)
	nHead, _ := f.Read(headBuf)
	headBuf = headBuf[:nHead]
	if idx := bytes.LastIndexByte(headBuf, '\n'); idx > 0 {
		headBuf = headBuf[:idx]
	}
	if title := quickExtractFirstUserText(prov, headBuf); title != "" {
		s.Title = truncateRunes(strings.ReplaceAll(title, "\n", " "), 44)
	}

	tailOff := fi.Size() - 96*1024
	if tailOff < 0 {
		tailOff = 0
	}
	_, _ = f.Seek(tailOff, 0)
	tailBuf := make([]byte, 96*1024)
	nTail, _ := f.Read(tailBuf)
	tailBuf = tailBuf[:nTail]
	if tailOff > 0 {
		if idx := bytes.IndexByte(tailBuf, '\n'); idx >= 0 && idx+1 < len(tailBuf) {
			tailBuf = tailBuf[idx+1:]
		}
	}
	tailMeta := quickExtractTailMeta(prov, tailBuf)
	if tailMeta.preview != "" {
		s.Preview = tailMeta.preview
	}
	if tailMeta.state == stateIdle && tailMeta.lastAssistantText != "" && time.Since(fi.ModTime()) <= richStateStaleCutoff {
		if detectNaturalLanguageNeedsReview(tailMeta.lastAssistantText) {
			tailMeta.state = stateNeedsReview
			tailMeta.reason = reasonDecisionPending
		}
	}
	s.RunState, s.StateReason = applyRichStateCutoff(tailMeta.state, tailMeta.reason, fi.ModTime(), tailMeta.runningTool)
	s.StateSeq = tailMeta.lastSeq
	// Estimate message count roughly from file size so UI shows a sensible non-zero count.
	est := int(fi.Size() / 4096)
	if est < 10 {
		est = 10
	}
	s.MessageCount = est
	return s, tailMeta.runningTool
}

func quickExtractFirstUserText(prov string, chunk []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(chunk))
	sc.Buffer(make([]byte, 32*1024), 2*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		switch prov {
		case providerAgy, providerAgyDesktop:
			var st rawAgyStep
			if json.Unmarshal(line, &st) == nil && st.Type == "USER_INPUT" && st.Source == "USER_EXPLICIT" {
				if txt, isSum := cleanUserInputContent(st.Content); !isSum && txt != "" {
					return txt
				}
			}
		case providerClaude:
			var rec struct {
				Type    string `json:"type"`
				Message *struct {
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Type == "user" && rec.Message != nil {
				txt := strings.TrimSpace(extractFlexContentText(rec.Message.Content))
				if txt != "" && !strings.HasPrefix(txt, "<local-command") && !strings.HasPrefix(txt, "<command-name>") {
					return txt
				}
			}
		case providerPi:
			var rec struct {
				Type    string `json:"type"`
				Message *struct {
					Role    string          `json:"role"`
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Type == "message" && rec.Message != nil && rec.Message.Role == "user" {
				if txt := strings.TrimSpace(extractFlexContentText(rec.Message.Content)); txt != "" {
					return txt
				}
			}
		case providerCodex:
			var rec struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Type == "event_msg" {
				var ev struct {
					Type    string `json:"type"`
					Message string `json:"message"`
					Item    *struct {
						Type    string          `json:"type"`
						Content json.RawMessage `json:"content"`
					} `json:"item"`
				}
				if json.Unmarshal(rec.Payload, &ev) == nil {
					if ev.Type == "user_message" && strings.TrimSpace(ev.Message) != "" {
						return strings.TrimSpace(ev.Message)
					}
					if ev.Type == "item_completed" && ev.Item != nil && ev.Item.Type == "UserMessage" {
						if txt := strings.TrimSpace(extractFlexContentText(ev.Item.Content)); txt != "" {
							return txt
						}
					}
				}
			}
		}
	}
	return ""
}

func isReviewToolName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return low == "ask_question" || low == "askuserquestion" || low == "exitplanmode" || low == "request_user_input"
}

func deriveRichRunState(items []AgyChatItem, baseState string, modTime time.Time) string {
	st, _ := deriveRichRunStateWithReason(items, baseState, modTime)
	return st
}

type quickTailMeta struct {
	preview           string
	state             string
	reason            string
	runningTool       bool
	lastAssistantText string
	lastSeq           int
}

func quickExtractTailPreview(prov string, chunk []byte) (preview string, state string) {
	p, st, _ := quickExtractTailPreviewWithTool(prov, chunk)
	return p, st
}

func quickExtractTailPreviewWithTool(prov string, chunk []byte) (preview string, state string, runningTool bool) {
	m := quickExtractTailMeta(prov, chunk)
	return m.preview, m.state, m.runningTool
}

func quickExtractTailMeta(prov string, chunk []byte) quickTailMeta {
	res := quickTailMeta{state: stateIdle}
	sc := bufio.NewScanner(bytes.NewReader(chunk))
	sc.Buffer(make([]byte, 32*1024), 2*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		switch prov {
		case providerAgy, providerAgyDesktop:
			var st rawAgyStep
			if json.Unmarshal(line, &st) == nil {
				if st.StepIndex > res.lastSeq {
					res.lastSeq = st.StepIndex
				}
				stUp := strings.ToUpper(strings.TrimSpace(st.Status))
				errDetail := extractRawErrorMessage(st.Error)
				if st.Type == "ERROR_MESSAGE" || (st.Type != "GENERIC" && (stUp == "ERROR" || stUp == "FAILED" || errDetail != "")) {
					res.state = stateError
					res.runningTool = false
					res.lastAssistantText = ""
					msg := errDetail
					if msg == "" {
						msg = strings.TrimSpace(st.Content)
					}
					res.reason = classifyErrorReason(msg)
					if msg != "" {
						res.preview = "出错: " + truncateRunes(strings.ReplaceAll(msg, "\n", " "), 64)
					}
					continue
				}
				if st.Type == "PLANNER_RESPONSE" && strings.TrimSpace(st.Content) != "" && len(st.ToolCalls) == 0 {
					trimmedContent := strings.TrimSpace(st.Content)
					res.preview = truncateRunes(strings.ReplaceAll(trimmedContent, "\n", " "), 72)
					res.runningTool = false
					if stUp == "RUNNING" {
						res.state = stateRunning
						res.reason = ""
						res.lastAssistantText = ""
					} else {
						res.state = stateIdle
						res.reason = ""
						res.lastAssistantText = trimmedContent
					}
				} else if st.Type == "USER_INPUT" && st.Source == "USER_EXPLICIT" {
					if txt, isSum := cleanUserInputContent(st.Content); !isSum && txt != "" {
						res.preview = truncateRunes("我: "+strings.ReplaceAll(txt, "\n", " "), 72)
						res.state = stateRunning
						res.reason = ""
						res.runningTool = false
						res.lastAssistantText = ""
					}
				} else if st.Type == "PLANNER_RESPONSE" && len(st.ToolCalls) > 0 {
					res.lastAssistantText = ""
					lastTool := st.ToolCalls[len(st.ToolCalls)-1].Name
					allTimers := true
					reviewName := ""
					for _, tc := range st.ToolCalls {
						if isReviewToolName(tc.Name) {
							reviewName = tc.Name
						}
						if !isTimerToolName(tc.Name) {
							allTimers = false
						}
					}
					if reviewName != "" {
						res.preview = "等待确认: " + reviewName
						res.state = stateNeedsReview
						res.reason = reviewToolReason(reviewName)
						res.runningTool = false
					} else if allTimers {
						res.preview = "定时等待中"
						res.state = stateWaiting
						res.reason = reasonTimerWaiting
						res.runningTool = false
					} else {
						res.preview = "正在执行: " + lastTool
						res.state = stateRunning
						res.reason = ""
						res.runningTool = true
					}
				} else if st.Type == "PLANNER_RESPONSE" && (stUp == "RUNNING" || strings.TrimSpace(st.Thinking) != "") {
					res.state = stateRunning
					res.reason = ""
					res.runningTool = false
					res.lastAssistantText = ""
				} else if st.Type == "SYSTEM_MESSAGE" || st.Type == "GENERIC" {
					res.lastAssistantText = ""
					res.state = stateRunning
					res.reason = ""
					res.runningTool = st.Type == "GENERIC" && stUp == "RUNNING"
				}
			}
		case providerClaude:
			var rec struct {
				Type    string          `json:"type"`
				Subtype string          `json:"subtype"`
				IsError bool            `json:"isError"`
				Error   json.RawMessage `json:"error"`
				Message *struct {
					StopReason string          `json:"stop_reason"`
					Content    json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &rec) == nil {
				if rec.Message == nil {
					switch rec.Type {
					case "api-request", "call-started":
						res.state = stateRunning
						res.reason = ""
						res.runningTool = false
						res.lastAssistantText = ""
					case "system":
						if rec.Subtype == "turn_duration" || rec.Subtype == "stop_hook_summary" {
							res.state = stateIdle
							res.reason = ""
							res.runningTool = false
						}
					case "error":
						res.state = stateError
						res.reason = classifyErrorReason(extractRawErrorMessage(rec.Error))
						res.runningTool = false
						res.lastAssistantText = ""
					}
					if rec.IsError {
						res.state = stateError
						res.reason = classifyErrorReason(extractRawErrorMessage(rec.Error))
						res.runningTool = false
						res.lastAssistantText = ""
					}
					continue
				}
				rawStr := string(rec.Message.Content)
				if rec.Type == "assistant" {
					if strings.Contains(rawStr, `"ExitPlanMode"`) {
						res.state = stateNeedsReview
						res.reason = reasonPlanReview
						res.runningTool = false
						res.lastAssistantText = ""
						res.preview = "等待确认: 计划审批"
					} else if strings.Contains(rawStr, `"AskUserQuestion"`) {
						res.state = stateNeedsReview
						res.reason = reasonQuestionSelect
						res.runningTool = false
						res.lastAssistantText = ""
						res.preview = "等待确认: 问题选择"
					} else if strings.Contains(rawStr, `"tool_use"`) {
						res.state = stateRunning
						res.reason = ""
						res.runningTool = true
						res.lastAssistantText = ""
						if txt := strings.TrimSpace(extractFlexContentText(rec.Message.Content)); txt != "" {
							res.preview = truncateRunes(strings.ReplaceAll(txt, "\n", " "), 72)
						} else {
							res.preview = "正在调用工具..."
						}
					} else if txt := strings.TrimSpace(extractFlexContentText(rec.Message.Content)); txt != "" {
						res.preview = truncateRunes(strings.ReplaceAll(txt, "\n", " "), 72)
						res.runningTool = false
						if rec.Message.StopReason == "tool_use" {
							res.state = stateRunning
							res.reason = ""
							res.lastAssistantText = ""
						} else {
							res.state = stateIdle
							res.reason = ""
							res.lastAssistantText = txt
						}
					} else if strings.Contains(rawStr, `"thinking"`) {
						res.state = stateRunning
						res.reason = ""
						res.runningTool = false
						res.lastAssistantText = ""
						res.preview = "思考中..."
					}
				} else if rec.Type == "user" {
					res.runningTool = false
					res.lastAssistantText = ""
					if strings.Contains(rawStr, `"tool_result"`) {
						res.state = stateRunning
						res.reason = ""
					} else if txt := strings.TrimSpace(extractFlexContentText(rec.Message.Content)); txt != "" {
						res.preview = truncateRunes("我: "+strings.ReplaceAll(txt, "\n", " "), 72)
						res.state = stateRunning
						res.reason = ""
					}
				}
				if rec.IsError {
					res.state = stateError
					res.reason = classifyErrorReason(extractRawErrorMessage(rec.Error))
					res.runningTool = false
					res.lastAssistantText = ""
				}
			}
		case providerPi:
			var rec struct {
				Type    string `json:"type"`
				Message *struct {
					Role         string          `json:"role"`
					StopReason   string          `json:"stopReason"`
					ErrorMessage string          `json:"errorMessage"`
					Content      json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Type == "message" && rec.Message != nil {
				rawStr := string(rec.Message.Content)
				if rec.Message.Role == "assistant" {
					if strings.EqualFold(strings.TrimSpace(rec.Message.StopReason), "error") || strings.TrimSpace(rec.Message.ErrorMessage) != "" {
						res.state = stateError
						res.reason = classifyErrorReason(rec.Message.ErrorMessage)
						res.runningTool = false
						res.lastAssistantText = ""
						if msg := strings.TrimSpace(rec.Message.ErrorMessage); msg != "" {
							res.preview = "出错: " + truncateRunes(strings.ReplaceAll(msg, "\n", " "), 64)
						}
					} else if strings.Contains(rawStr, `"toolCall"`) || strings.Contains(rawStr, `"tool_use"`) {
						res.state = stateRunning
						res.reason = ""
						res.runningTool = true
						res.lastAssistantText = ""
						if txt := strings.TrimSpace(extractFlexContentText(rec.Message.Content)); txt != "" {
							res.preview = truncateRunes(strings.ReplaceAll(txt, "\n", " "), 72)
						} else {
							res.preview = "正在调用工具..."
						}
					} else if txt := strings.TrimSpace(extractFlexContentText(rec.Message.Content)); txt != "" {
						res.preview = truncateRunes(strings.ReplaceAll(txt, "\n", " "), 72)
						res.state = stateIdle
						res.reason = ""
						res.runningTool = false
						res.lastAssistantText = txt
					} else if strings.Contains(rawStr, `"thinking"`) {
						res.state = stateRunning
						res.reason = ""
						res.runningTool = false
						res.lastAssistantText = ""
						res.preview = "思考中..."
					}
				} else if rec.Message.Role == "toolResult" {
					res.state = stateRunning
					res.reason = ""
					res.runningTool = false
					res.lastAssistantText = ""
				} else if rec.Message.Role == "user" {
					if txt := strings.TrimSpace(extractFlexContentText(rec.Message.Content)); txt != "" {
						res.preview = truncateRunes("我: "+strings.ReplaceAll(txt, "\n", " "), 72)
						res.state = stateRunning
						res.reason = ""
						res.runningTool = false
						res.lastAssistantText = ""
					}
				}
			}
		case providerCodex:
			var rec struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			}
			if json.Unmarshal(line, &rec) == nil {
				switch rec.Type {
				case "event_msg":
					var ev struct {
						Type    string          `json:"type"`
						Message string          `json:"message"`
						Error   json.RawMessage `json:"error"`
					}
					if json.Unmarshal(rec.Payload, &ev) == nil {
						if ev.Type == "agent_message" && strings.TrimSpace(ev.Message) != "" {
							txt := strings.TrimSpace(ev.Message)
							res.preview = truncateRunes(strings.ReplaceAll(txt, "\n", " "), 72)
							res.state = stateIdle
							res.reason = ""
							res.runningTool = false
							res.lastAssistantText = txt
						} else if ev.Type == "user_message" && strings.TrimSpace(ev.Message) != "" {
							res.preview = truncateRunes("我: "+strings.ReplaceAll(ev.Message, "\n", " "), 72)
							res.state = stateRunning
							res.reason = ""
							res.runningTool = false
							res.lastAssistantText = ""
						} else if ev.Type == "task_complete" || ev.Type == "turn_aborted" {
							res.state = stateIdle
							res.reason = ""
							res.runningTool = false
						} else if ev.Type == "error" || ev.Type == "task_failed" {
							errMsg := strings.TrimSpace(ev.Message)
							if errMsg == "" {
								errMsg = extractRawErrorMessage(ev.Error)
							}
							res.state = stateError
							res.reason = classifyErrorReason(errMsg)
							res.runningTool = false
							res.lastAssistantText = ""
							if errMsg != "" {
								res.preview = "出错: " + truncateRunes(strings.ReplaceAll(errMsg, "\n", " "), 64)
							}
						}
					}
				case "error", "task_failed":
					errMsg := extractRawErrorMessage(rec.Payload)
					res.state = stateError
					res.reason = classifyErrorReason(errMsg)
					res.runningTool = false
					res.lastAssistantText = ""
				case "response_item":
					var ri struct {
						Type string `json:"type"`
						Name string `json:"name"`
					}
					if json.Unmarshal(rec.Payload, &ri) == nil {
						switch ri.Type {
						case "function_call", "custom_tool_call":
							res.lastAssistantText = ""
							if isReviewToolName(ri.Name) {
								res.state = stateNeedsReview
								res.reason = reviewToolReason(ri.Name)
								res.runningTool = false
								res.preview = "等待确认: " + ri.Name
							} else {
								res.state = stateRunning
								res.reason = ""
								res.runningTool = true
								if ri.Name != "" {
									res.preview = "正在执行: " + ri.Name
								}
							}
						case "function_call_output", "custom_tool_call_output", "reasoning":
							res.state = stateRunning
							res.reason = ""
							res.runningTool = false
							res.lastAssistantText = ""
						}
					}
				}
			}
		}
	}
	return res
}
