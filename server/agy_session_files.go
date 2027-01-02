package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	sessionFilesDefaultLimit    = 30
	sessionFilesMaxLimit        = 100
	sessionFilesMaxQueryRunes   = 100
	sessionFilesMaxQueryTokens  = 5
	sessionFilesMaxRecentSeqs   = 5
	sessionFilesIndexCacheLimit = 64
	sessionFilesScopeClean      = "clean"
	sessionFilesScopeAll        = "all"
)

type sessionFileSourceFlags uint32

const (
	sfUserUpload        sessionFileSourceFlags = 1 << iota // uploads/ dir (any role), human explicit [附图路径/本地路径/附件:], or Attachment.LocalPath
	sfAStudioAttachment                                    // AStudio cloud attachment
	sfUserMsgRef                                           // Human (non-protocol) user message body reference (after stripping leading [引用消息] block)
	sfPeerMsgRef                                           // Inter-agent protocol message ([REQ/ACK/DONE/PING/PROGRESS/NOTE/RT]) reference
	sfAssistantMsgRef                                      // Assistant message body mention / deliverable
	sfToolGenerated                                        // Image generation / export / render tool output
	sfToolWrite                                            // write_file / edit_file / apply_patch write
	sfToolRead                                             // read_file / view pure read
)

// SessionFileCounts summarizes the 5 category tabs after security filtering, dedup, and query matching.
type SessionFileCounts struct {
	All   int `json:"all"`
	Image int `json:"image"`
	Doc   int `json:"doc"`
	Code  int `json:"code"`
	Other int `json:"other"`
}

// SessionFileItem represents one deduplicated file or cloud attachment in GET /api/agy/session-files.
type SessionFileItem struct {
	ID              string `json:"id"`
	Path            string `json:"path"`
	DisplayPath     string `json:"display_path"`
	Name            string `json:"name"`
	Ext             string `json:"ext"`
	Category        string `json:"category"` // "image" | "doc" | "code" | "other"
	MimeType        string `json:"mime_type"`
	SizeBytes       int64  `json:"size_bytes"`
	MtimeMs         int64  `json:"mtime_ms"`
	Exists          bool   `json:"exists"`
	Downloadable    bool   `json:"downloadable"`
	Previewable     bool   `json:"previewable"`
	SourceKind      string `json:"source_kind"` // "tool_write" | "tool_read" | "tool_generated" | "user_upload" | "message_ref" | "astudio_attachment"
	ToolName        string `json:"tool_name,omitempty"`
	LatestSeq       int    `json:"latest_seq"`
	LatestMsgID     string `json:"latest_msg_id"`
	LatestRole      string `json:"latest_role"`
	LatestAt        string `json:"latest_at,omitempty"`
	OccurrenceCount int    `json:"occurrence_count"`
	RecentSeqs      []int  `json:"recent_seqs"`
}

// SessionFilesResponse is the wire response for GET /api/agy/session-files.
type SessionFilesResponse struct {
	OK             bool              `json:"ok"`
	ConversationID string            `json:"conversation_id"`
	BoundPID       uint32            `json:"bound_pid"`
	Category       string            `json:"category"`
	Query          string            `json:"query"`
	Counts         SessionFileCounts `json:"counts"`
	Total          int               `json:"total"`
	Offset         int               `json:"offset"`
	Limit          int               `json:"limit"`
	HasMore        bool              `json:"has_more"`
	Items          []SessionFileItem `json:"items"`
}

// rawSessionFileEntry stores unvalidated raw candidates inside the L1 index cache.
// Security allow/deny decisions are NEVER stored here.
type rawSessionFileEntry struct {
	rawPath      string
	attName      string
	attMimeType  string
	attSizeBytes int64
	isCloudOnly  bool
	sourceKind   string
	sourceFlag   sessionFileSourceFlags
	toolName     string
	seq          int
	msgID        string
	role         string
	createdAt    string
}

type sessionFileIndexSig struct {
	size        int64
	modNano     int64
	fullSize    int64
	fullModNano int64
	lastSeq     int
	stateSeq    int
	itemCount   int
	cwd         string
}

type sessionFileIndexEntry struct {
	sig      sessionFileIndexSig
	entries  []rawSessionFileEntry
	accessed int64
}

type sessionFileIndexCache struct {
	mu      sync.Mutex
	clock   int64
	entries map[string]sessionFileIndexEntry
}

func newSessionFileIndexCache() *sessionFileIndexCache {
	return &sessionFileIndexCache{
		entries: make(map[string]sessionFileIndexEntry),
	}
}

func (c *sessionFileIndexCache) getOrBuild(convID string, parsed cachedTranscript, cwd string) []rawSessionFileEntry {
	sig := sessionFileIndexSig{
		size:        parsed.size,
		modNano:     parsed.modNano,
		fullSize:    parsed.fullSize,
		fullModNano: parsed.fullModNano,
		lastSeq:     parsed.lastSeq,
		stateSeq:    parsed.stateSeq,
		itemCount:   len(parsed.items),
		cwd:         cwd,
	}
	if c != nil && convID != "" {
		c.mu.Lock()
		if cur, ok := c.entries[convID]; ok && cur.sig == sig {
			c.clock++
			cur.accessed = c.clock
			c.entries[convID] = cur
			out := cur.entries
			c.mu.Unlock()
			return out
		}
		c.mu.Unlock()
	}

	built := buildRawSessionFileEntries(parsed.items, cwd)

	if c != nil && convID != "" {
		c.mu.Lock()
		c.clock++
		c.entries[convID] = sessionFileIndexEntry{
			sig:      sig,
			entries:  built,
			accessed: c.clock,
		}
		if len(c.entries) > sessionFilesIndexCacheLimit {
			oldestKey := ""
			var oldestTick int64
			for k, v := range c.entries {
				if oldestKey == "" || v.accessed < oldestTick {
					oldestKey = k
					oldestTick = v.accessed
				}
			}
			if oldestKey != "" {
				delete(c.entries, oldestKey)
			}
		}
		c.mu.Unlock()
	}
	return built
}

// ============================================================================
// Shared Security Access Check (100% shared between /api/agy/file & /api/agy/session-files)
// ============================================================================

type sessionFileAccessResult struct {
	Allowed       bool
	AbsPath       string
	CanonicalPath string
	Exists        bool
	SizeBytes     int64
	MtimeMs       int64
	FileInfo      os.FileInfo
	StatusCode    int
	ErrorMessage  string
	WebRootMatch  string
	InUploadsDir  bool
	InUploadsRoot bool
}

func (m *agyManager) collectWebGatewayAllowedRoots(getCachedTitle func(uint32) string) []string {
	var rawRoots []string
	if m != nil {
		for _, tab := range m.listLiveTabsOnly(getCachedTitle) {
			if c := strings.TrimSpace(tab.Cwd); c != "" && filepath.IsAbs(c) && !isOverlyBroadWebGatewayRoot(c) {
				rawRoots = append(rawRoots, c)
			}
			if m.sessionMeta != nil {
				if rec, ok := m.sessionMeta.Get(tab.ConversationID, tab.WTPID); ok {
					if c := strings.TrimSpace(rec.Cwd); c != "" && filepath.IsAbs(c) && !isOverlyBroadWebGatewayRoot(c) {
						rawRoots = append(rawRoots, c)
					}
				}
			}
		}
	}
	var allowed []string
	seen := make(map[string]bool, len(rawRoots)*2)
	for _, r := range expandPathWithSymlinks(rawRoots) {
		rc := filepath.Clean(r)
		if rc == "" || isBlockedDownloadFile(rc) || isOverlyBroadWebGatewayRoot(rc) {
			continue
		}
		key := rc
		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		allowed = append(allowed, rc)
	}
	return allowed
}

func sanitizeWebGatewayAllowedRoots(rawRoots []string, pol *downloadFilePolicy) []string {
	if len(rawRoots) == 0 {
		return nil
	}
	out := make([]string, 0, len(rawRoots))
	for _, rc := range rawRoots {
		rc = filepath.Clean(strings.TrimSpace(rc))
		if rc == "" || isOverlyBroadWebGatewayRoot(rc) {
			continue
		}
		if pol != nil {
			if pol.isBlockedDownloadFile(rc) {
				continue
			}
		} else if isBlockedDownloadFile(rc) {
			continue
		}
		out = append(out, rc)
	}
	return out
}

func matchWebGatewayAllowedPathFast(cleanTarget string, sanitizedWebAllowedRoots []string, pol *downloadFilePolicy) (matchedRoot string, inUploads bool, ok bool) {
	if strings.TrimSpace(cleanTarget) == "" {
		return "", false, false
	}
	if pol.isUploadedImageFile(cleanTarget) {
		return "", true, true
	}
	bestLen := -1
	for _, rc := range sanitizedWebAllowedRoots {
		if rc == "" {
			continue
		}
		if pathWithinDir(cleanTarget, rc) {
			if len(rc) > bestLen {
				bestLen = len(rc)
				matchedRoot = rc
			}
		}
	}
	if matchedRoot != "" {
		return matchedRoot, false, true
	}
	return "", false, false
}

func matchWebGatewayAllowedPath(cleanTarget string, webAllowedRoots []string) (matchedRoot string, inUploads bool, ok bool) {
	pol := newDownloadFilePolicy()
	return matchWebGatewayAllowedPathFast(cleanTarget, sanitizeWebGatewayAllowedRoots(webAllowedRoots, pol), pol)
}

func checkRegularFileKind(openPath, absPath string, statFn func(string) (os.FileInfo, error)) (fi os.FileInfo, ok bool, statusCode int, errMsg string) {
	if statFn == nil {
		statFn = os.Lstat
	}
	fi, lerr := statFn(openPath)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return nil, false, http.StatusNotFound, "文件不存在: " + filepath.Base(absPath)
		}
		return nil, false, http.StatusForbidden, "无法验证文件类型"
	}
	if fi.IsDir() {
		return nil, false, http.StatusBadRequest, "不支持直接下载目录"
	}
	if !fi.Mode().IsRegular() {
		return nil, false, http.StatusBadRequest, "仅支持下载普通文件"
	}
	return fi, true, 0, ""
}

// checkSessionFileAccess is the single-call convenience wrapper around checkSessionFileAccessWithPolicy.
func checkSessionFileAccess(rawPath string, isWebGateway bool, webAllowedRoots []string) sessionFileAccessResult {
	pol := newDownloadFilePolicy()
	var sanitizedRoots []string
	if isWebGateway {
		sanitizedRoots = sanitizeWebGatewayAllowedRoots(webAllowedRoots, pol)
	}
	return checkSessionFileAccessWithPolicy(rawPath, isWebGateway, sanitizedRoots, pol, os.Lstat)
}

// checkSessionFileAccessWithPolicy enforces the unified file access policy used by both /api/agy/file
// and GET /api/agy/session-files with pre-expanded policy roots (zero repeated blockedDirs expansion)
// and single-pass os.Lstat metadata capture:
//  1. normalizeDownloadPath (rejects relative, UNC, ADS, NUL)
//  2. evalCanonicalPath (symlinks + Windows NTFS junctions) + errCanonicalUNCPath
//  3. pol.isBlockedWithResolved(absPath, canonicalPath, resolvedOK)
//  4. Fail-Closed RelayTransportWeb workspace/uploads sandbox (BEFORE 404 or regular-file 400 so
//     outside-workspace nonexistent paths and directories both return 403 — zero existence oracle)
//  5. Single-pass regular-file Lstat (populates SizeBytes/MtimeMs/FileInfo & rejects dirs/non-regular)
func checkSessionFileAccessWithPolicy(
	rawPath string,
	isWebGateway bool,
	sanitizedWebAllowedRoots []string,
	pol *downloadFilePolicy,
	statFn func(string) (os.FileInfo, error),
) sessionFileAccessResult {
	if pol == nil {
		pol = newDownloadFilePolicy()
	}
	if statFn == nil {
		statFn = os.Lstat
	}
	absPath, err := normalizeDownloadPath(rawPath)
	if err != nil {
		return sessionFileAccessResult{
			Allowed:      false,
			StatusCode:   http.StatusBadRequest,
			ErrorMessage: err.Error(),
		}
	}

	resolvedPath, evalErr := evalCanonicalPath(absPath)
	if errors.Is(evalErr, errCanonicalUNCPath) {
		return sessionFileAccessResult{
			Allowed:      false,
			StatusCode:   http.StatusForbidden,
			ErrorMessage: "禁止下载敏感凭证文件",
		}
	}
	resolvedOK := evalErr == nil && resolvedPath != ""
	canonicalPath := absPath
	if resolvedOK {
		canonicalPath = filepath.Clean(resolvedPath)
	} else {
		canonicalPath = resolveCanonicalWithAncestors(absPath)
	}

	if pol.isBlockedWithResolved(absPath, canonicalPath, resolvedOK) {
		return sessionFileAccessResult{
			Allowed:      false,
			StatusCode:   http.StatusForbidden,
			ErrorMessage: "禁止下载敏感凭证文件",
		}
	}

	if isWebGateway {
		if !resolvedOK {
			// P0-1: Check workspace/uploads allowlist via ancestor canonical path BEFORE returning 404
			// so outside-workspace nonexistent paths ALWAYS return 403 (zero 403-vs-404 existence oracle).
			if canonicalPath == "" {
				return sessionFileAccessResult{
					Allowed:      false,
					StatusCode:   http.StatusForbidden,
					ErrorMessage: "公网网页会话仅允许读取活跃会话工作区或上传目录内的文件",
				}
			}
			_, _, inAllowed := matchWebGatewayAllowedPathFast(canonicalPath, sanitizedWebAllowedRoots, pol)
			if !inAllowed {
				return sessionFileAccessResult{
					Allowed:      false,
					StatusCode:   http.StatusForbidden,
					ErrorMessage: "公网网页会话仅允许读取活跃会话工作区或上传目录内的文件",
				}
			}
			// Even inside the allowlist, broken symlinks / reparse points MUST return 403.
			if fi, lerr := statFn(absPath); lerr == nil && fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				return sessionFileAccessResult{
					Allowed:      false,
					StatusCode:   http.StatusForbidden,
					ErrorMessage: "公网网页会话禁止访问无效符号链接",
				}
			}
			if os.IsNotExist(evalErr) {
				return sessionFileAccessResult{
					Allowed:      false,
					StatusCode:   http.StatusNotFound,
					ErrorMessage: "文件不存在: " + filepath.Base(absPath),
				}
			}
			return sessionFileAccessResult{
				Allowed:      false,
				StatusCode:   http.StatusForbidden,
				ErrorMessage: "公网网页会话禁止访问无法解析真实路径的文件",
			}
		}
		matchedRoot, inUploads, ok := matchWebGatewayAllowedPathFast(canonicalPath, sanitizedWebAllowedRoots, pol)
		if !ok {
			return sessionFileAccessResult{
				Allowed:      false,
				StatusCode:   http.StatusForbidden,
				ErrorMessage: "公网网页会话仅允许读取活跃会话工作区或上传目录内的文件",
			}
		}
		fi, regOK, code, msg := checkRegularFileKind(canonicalPath, absPath, statFn)
		if !regOK {
			return sessionFileAccessResult{
				Allowed:      false,
				StatusCode:   code,
				ErrorMessage: msg,
			}
		}
		return sessionFileAccessResult{
			Allowed:       true,
			AbsPath:       absPath,
			CanonicalPath: canonicalPath,
			Exists:        true,
			SizeBytes:     fi.Size(),
			MtimeMs:       fi.ModTime().UnixMilli(),
			FileInfo:      fi,
			WebRootMatch:  matchedRoot,
			InUploadsDir:  inUploads,
			InUploadsRoot: inUploads || pol.isInUploadsDir(canonicalPath),
		}
	}

	// Local / mobile mTLS path:
	if resolvedOK {
		fi, regOK, code, msg := checkRegularFileKind(canonicalPath, absPath, statFn)
		if !regOK {
			return sessionFileAccessResult{
				Allowed:      false,
				StatusCode:   code,
				ErrorMessage: msg,
			}
		}
		return sessionFileAccessResult{
			Allowed:       true,
			AbsPath:       absPath,
			CanonicalPath: canonicalPath,
			Exists:        true,
			SizeBytes:     fi.Size(),
			MtimeMs:       fi.ModTime().UnixMilli(),
			FileInfo:      fi,
			InUploadsDir:  pol.isUploadedImageFile(canonicalPath),
			InUploadsRoot: pol.isInUploadsDir(canonicalPath),
		}
	}
	if os.IsNotExist(evalErr) {
		// Reject broken symlinks/reparse points so dangling links to blocked targets never leak.
		if fi, lerr := statFn(absPath); lerr == nil && fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return sessionFileAccessResult{
				Allowed:      false,
				StatusCode:   http.StatusForbidden,
				ErrorMessage: "禁止访问无效符号链接",
			}
		}
		return sessionFileAccessResult{
			Allowed:       true,
			AbsPath:       absPath,
			CanonicalPath: absPath,
			Exists:        false,
			StatusCode:    http.StatusNotFound,
			ErrorMessage:  "文件不存在: " + filepath.Base(absPath),
			InUploadsDir:  pol.isUploadedImageFile(absPath),
			InUploadsRoot: pol.isInUploadsDir(absPath),
		}
	}
	return sessionFileAccessResult{
		Allowed:      false,
		StatusCode:   http.StatusForbidden,
		ErrorMessage: "无法验证文件真实路径",
	}
}

// ============================================================================
// Lossless File Path Extraction (Tool Inputs + Message Content + AStudio)
// ============================================================================

var toolFilePathAllowedKeys = map[string]bool{
	"path":             true,
	"targetfile":       true,
	"target_file":      true,
	"absolutepath":     true,
	"absolute_path":    true,
	"filepath":         true,
	"file_path":        true,
	"destinationpath":  true,
	"destination_path": true,
	"sourcepath":       true,
	"source_path":      true,
	"artifactpath":     true,
	"artifact_path":    true,
	"imagepath":        true,
	"image_path":       true,
	"outputpath":       true,
	"output_path":      true,
	"notebook_path":    true,
	"notebookpath":     true,
	"paths":            true,
}

var (
	applyPatchFileLineRe  = regexp.MustCompile(`(?m)^\*\*\*\s+(?:Update File|Add File|Delete File|Move to):\s+(.+?)\s*$`)
	explicitFileTagRe     = regexp.MustCompile(`\[(附图路径|本地路径|附件)\s*[:：]\s*([^\[\]\r\n]+?)\]`)
	markdownLinkTargetRe  = regexp.MustCompile(`!?\[[^\]\r\n]*\]\((?:<([^>\r\n]+)>|([^)\r\n]+))\)`)
	markdownLinkTitleRe   = regexp.MustCompile(`\s+["'][^"']*["']\s*$`)
	inlineFileURIRe       = regexp.MustCompile(`(?i)(?:^|[\s(\['"` + "`" + `，。、,;；:：（【《「『])(file:///[^\s"'<>|\)\]` + "`" + `，。；：、（）【】《》「」『』！？]+)`)
	windowsAbsPathRe      = regexp.MustCompile(`(?:^|[\s(\['"` + "`" + `，。、,;；:：（【《「『])([A-Za-z]:[\\/][^\s"'<>|\)\]` + "`" + `，。；：、（）【】《》「」『』！？]+)`)
	posixAbsPathRe        = regexp.MustCompile(`(?:^|[\s(\['"` + "`" + `，。、,;；:：（【《「『])((?:/Users|/home|/tmp|/var|/opt|/Volumes|/mnt|/data)/[^\s"'<>|\)\]` + "`" + `，。；：、（）【】《》「」『』！？]+)`)
	lineNumSuffixRe       = regexp.MustCompile(`:\d+(?:-\d+)?$`)
	markdownLineFragRe    = regexp.MustCompile(`(?i)#L\d+(?:-L?\d+)?$`)
	validFileExtRe        = regexp.MustCompile(`^\.[a-zA-Z0-9]{1,12}$`)

	// Voice directive / leading quote block / inter-agent protocol matchers (strictly linear-time).
	sfVoiceInlinePrefixRe = regexp.MustCompile(`^[ \t]*【语音输入[^】\r\n]*】[ \t]*`)
	sfQuoteHeaderRe       = regexp.MustCompile(`^\[引用消息(?:[ \t]*#(\d+))?(?:(?:[ \t]*[·•|\-][ \t]*|[ \t]+)([^\s·•|\-\]][^\]]*?))?(?:[ \t]*[·•|\-])?[ \t]*\]$`)
	sfQuoteFooterRe       = regexp.MustCompile(`^\[/引用消息\]\s*$`)
	sfPeerSingleTagRe     = regexp.MustCompile(`(?i)^\[\s*(?:(ACK|DONE|PING|PROGRESS|PROG|NOTE)\s+)?(REQ-[A-Za-z0-9][A-Za-z0-9_-]{1,59})(?:\s+@[^\]\r\n]{1,64})?\s*\]`)
	sfPeerPlaceholderRe   = regexp.MustCompile(`(?i)^REQ-(?:XXXX|0000)(?:-|$)`)
	sfRTBracketTagRe      = regexp.MustCompile(`(?i)^\[\s*(?:(?:REQ|DONE|ACK|PING|PROGRESS|NOTE)\s+)?(RT-[A-Za-z0-9][A-Za-z0-9_-]{2,48}|RTFF(?:[-_A-Za-z0-9]{1,48})?)(?:\s+@[^\]\r\n]{1,64})?\s*\]`)
	sfRTBareRTFFRe        = regexp.MustCompile(`(?i)^(?:(?:REQ|DONE)\s+)?RTFF(?:[-_][A-Za-z0-9_-]{1,48}|[A-Za-z0-9]{2,48})?(?:\s*[:：\-]|\s|$)`)
	sfRTCommentRe         = regexp.MustCompile(`(?i)^<!--\s*RT:[^>\r\n]{1,160}-->`)

	// Clean-view noise file name matchers (E1 Agent IPC, E2 Git commit/patch).
	sfAgentIPCNoiseNameRe = regexp.MustCompile(`^(?:(?:msg|ack|done|ping|note|prog|progress|reply|notify|peer|send[_-]?(?:done|ack|msg|note|ping))(?:[_.-].*)?|(?:req|rt)[_-][0-9a-f]+(?:[_.-].*)?)$`)
	sfCommitNoiseNameRe   = regexp.MustCompile(`^(?:commit(?:[_.-].*)?|commit_editmsg|merge_msg|squash_msg)$`)
)

// unquoteToolArgString unwraps single- or double-JSON-encoded string arguments produced by
// Agy transcript.jsonl (e.g. `"\"D:\\\\src\\\\\\u6587\\u6863.md\""`) without corrupting raw paths.
func unquoteToolArgString(raw string) string {
	s := strings.TrimSpace(raw)
	for i := 0; i < 2; i++ {
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			if unq, err := strconv.Unquote(s); err == nil {
				s = strings.TrimSpace(unq)
				continue
			}
		}
		break
	}
	return s
}

// cleanToolPathArg cleans a structured tool parameter path without stripping valid '#' or
// trailing punctuation that may be part of a real filename (e.g. C#\Program.cs, issue#42.md).
func cleanToolPathArg(raw string) string {
	s := unquoteToolArgString(raw)
	s = strings.TrimSpace(strings.Trim(s, "\"'`<>"))
	if s == "" || strings.ContainsAny(s, "\r\n\x00") {
		return ""
	}
	return s
}

// extractToolFilePaths extracts untruncated file paths from raw tool arguments before
// any preview truncation occurs. Handles Agy (incl. double-JSON-encoded args), Claude,
// Codex (incl. apply_patch), Pi, and call_mcp_tool.
func extractToolFilePaths(toolName string, args map[string]any, rawArgs string) []string {
	var out []string
	seen := make(map[string]bool)
	add := func(raw string) {
		p := cleanToolPathArg(raw)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}

	var scanMap func(m map[string]any, depth int)
	scanMap = func(m map[string]any, depth int) {
		if len(m) == 0 || depth > 4 {
			return
		}
		for k, v := range m {
			lk := strings.ToLower(strings.TrimSpace(k))
			if toolFilePathAllowedKeys[lk] {
				switch tv := v.(type) {
				case string:
					unq := unquoteToolArgString(tv)
					if lk == "paths" && strings.HasPrefix(unq, "[") {
						var arr []string
						if json.Unmarshal([]byte(unq), &arr) == nil {
							for _, item := range arr {
								add(item)
							}
							continue
						}
					}
					add(unq)
				case []string:
					for _, item := range tv {
						add(item)
					}
				case []any:
					for _, item := range tv {
						if s, ok := item.(string); ok {
							add(s)
						}
					}
				}
				continue
			}
			// call_mcp_tool wraps nested arguments under Arguments (map or possibly double-encoded JSON string).
			if lk == "arguments" && (strings.EqualFold(toolName, "call_mcp_tool") || strings.HasPrefix(strings.ToLower(toolName), "call ")) {
				switch tv := v.(type) {
				case map[string]any:
					scanMap(tv, depth+1)
				case string:
					unq := unquoteToolArgString(tv)
					var nested map[string]any
					if json.Unmarshal([]byte(unq), &nested) == nil {
						scanMap(nested, depth+1)
					}
				}
			}
			// Codex apply_patch may pass patch content inside JSON fields such as input/patch/diff.
			if lk == "patch" || lk == "input" || lk == "diff" {
				if s, ok := v.(string); ok {
					unq := unquoteToolArgString(s)
					if strings.Contains(unq, "*** ") {
						for _, match := range applyPatchFileLineRe.FindAllStringSubmatch(unq, -1) {
							if len(match) >= 2 {
								add(match[1])
							}
						}
					}
				}
			}
		}
	}

	scanMap(args, 0)

	if rawArgs != "" && (strings.Contains(strings.ToLower(toolName), "apply_patch") || strings.Contains(rawArgs, "*** ")) {
		unqRaw := unquoteToolArgString(rawArgs)
		for _, match := range applyPatchFileLineRe.FindAllStringSubmatch(unqRaw, -1) {
			if len(match) >= 2 {
				add(match[1])
			}
		}
	}
	return out
}

func cleanExtractedPathCandidate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Strip wrapping quotes/backticks/angle brackets.
	s = strings.Trim(s, "\"'`<>")
	s = strings.TrimSpace(s)
	// Strip trailing prose punctuation.
	s = strings.TrimRight(s, ".,;，。；、！？!?）)】》」』")
	if s == "" {
		return ""
	}
	// Strip ONLY line-anchor fragment (#L10 or #L10-L20), preserving legitimate '#' in filenames
	// such as C#\Program.cs or issue#42.md.
	s = markdownLineFragRe.ReplaceAllString(s, "")
	// Strip optional :line or :line-end suffix while preserving Windows drive letter C:\.
	if loc := lineNumSuffixRe.FindStringIndex(s); loc != nil && loc[0] > 2 {
		s = s[:loc[0]]
	}
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, "\r\n\x00") {
		return ""
	}
	return s
}

func hasTrailingPathSeparator(raw string) bool {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "\"'`")
	return strings.HasSuffix(s, "/") || strings.HasSuffix(s, `\`)
}

func classifyToolSourceKind(toolName string) string {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	switch {
	case strings.Contains(lower, "image") || strings.Contains(lower, "export") || strings.Contains(lower, "generate") || strings.Contains(lower, "render"):
		return "tool_generated"
	case strings.Contains(lower, "write") || strings.Contains(lower, "edit") || strings.Contains(lower, "replace") || strings.Contains(lower, "patch") || strings.Contains(lower, "create") || strings.Contains(lower, "save"):
		return "tool_write"
	case strings.Contains(lower, "read") || strings.Contains(lower, "view") || strings.Contains(lower, "open") || strings.Contains(lower, "cat"):
		return "tool_read"
	default:
		return "tool_read"
	}
}

func resolveToolPathWithCwd(rawPath, cwd string) string {
	s := strings.TrimSpace(rawPath)
	if s == "" {
		return ""
	}
	if hasTrailingPathSeparator(s) {
		return ""
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "file://") || strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, "//") {
		return s
	}
	// Check Windows drive-letter absolute path explicitly so cross-platform tests stay consistent.
	isWinAbs := len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/')
	if isWinAbs || filepath.IsAbs(s) {
		return s
	}
	c := strings.TrimSpace(cwd)
	if c == "" || !filepath.IsAbs(c) {
		return ""
	}
	return filepath.Join(c, filepath.FromSlash(s))
}

func hasValidControlledPosixExt(p string) bool {
	base := baseNameAnyOS(p)
	if base == "" || base == "." || base == ".." {
		return false
	}
	ext := filepath.Ext(base)
	return validFileExtRe.MatchString(ext)
}

func isLikelyWindowsFileCandidate(p string) bool {
	if hasTrailingPathSeparator(p) {
		return false
	}
	base := baseNameAnyOS(p)
	if base == "" || base == "." || base == ".." {
		return false
	}
	return true
}

func stripLeadingVoiceDirectiveForSessionFiles(normalized string) string {
	s := strings.TrimLeft(normalized, " \t\n")
	if strings.HasPrefix(s, "[语音模式指令]") {
		rest := s[len("[语音模式指令]"):]
		if endIdx := strings.Index(rest, "[/语音模式指令]"); endIdx >= 0 {
			s = strings.TrimLeft(rest[endIdx+len("[/语音模式指令]"):], " \t\n")
		}
	}
	for {
		loc := sfVoiceInlinePrefixRe.FindStringIndex(s)
		if loc == nil {
			break
		}
		s = strings.TrimLeft(s[loc[1]:], " \t\n")
	}
	return s
}

// isInterAgentProtocolUserMessage detects cross-session/roundtable protocol messages persisted
// as role=="user" (aligned with peer_state.go, collab_roundtable.go, and agent_protocol.js).
func isInterAgentProtocolUserMessage(content string) bool {
	if strings.TrimSpace(content) == "" {
		return false
	}
	head := content
	if len(head) > 4096 {
		head = head[:4096]
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(head, "\r\n", "\n"), "\r", "\n")
	trimmed := stripLeadingVoiceDirectiveForSessionFiles(normalized)
	if trimmed == "" || strings.HasPrefix(trimmed, "[引用消息") {
		return false
	}
	firstLine := trimmed
	if nl := strings.IndexByte(firstLine, '\n'); nl >= 0 {
		firstLine = firstLine[:nl]
	}
	firstLine = strings.TrimSpace(firstLine)
	if firstLine == "" {
		return false
	}

	// Roundtable bracket / bare RTFF / HTML comment protocol tags.
	if sfRTBracketTagRe.MatchString(firstLine) || sfRTBareRTFFRe.MatchString(firstLine) || sfRTCommentRe.MatchString(firstLine) {
		return true
	}

	// Standard 6-state peer protocol tags on the first line (bounded loop, rejecting REQ-XXXX/REQ-0000 placeholders).
	if !strings.HasPrefix(firstLine, "[") {
		return false
	}
	cursor := 0
	for count := 0; count < 8 && cursor < len(firstLine); count++ {
		for cursor < len(firstLine) && (firstLine[cursor] == ' ' || firstLine[cursor] == '\t') {
			cursor++
		}
		if cursor >= len(firstLine) || firstLine[cursor] != '[' {
			break
		}
		end := cursor + 160
		if end > len(firstLine) {
			end = len(firstLine)
		}
		slice := firstLine[cursor:end]
		m := sfPeerSingleTagRe.FindStringSubmatchIndex(slice)
		if m == nil {
			break
		}
		reqID := slice[m[4]:m[5]]
		cursor += m[1]
		if !sfPeerPlaceholderRe.MatchString(reqID) {
			return true
		}
	}
	return false
}

// stripLeadingUserQuoteBlock implements the exact line-by-line quote block state machine
// from ChatQuoteHelper.kt / markdown.js: strips ONLY a leading `[引用消息 ...]` block that has
// an explicit closing `[/引用消息]` line; if unclosed, returns content verbatim.
func stripLeadingUserQuoteBlock(content string) string {
	if !strings.Contains(content, "[引用消息") {
		return content
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", "\n"), "\r", "\n")
	afterVoice := stripLeadingVoiceDirectiveForSessionFiles(normalized)
	if !strings.Contains(afterVoice, "[引用消息") {
		return content
	}
	lines := strings.Split(afterVoice, "\n")
	idx := 0
	for idx < len(lines) && strings.TrimSpace(lines[idx]) == "" {
		idx++
	}
	if idx >= len(lines) || !sfQuoteHeaderRe.MatchString(strings.TrimSpace(lines[idx])) {
		return content
	}
	closeIdx := -1
	for j := idx + 1; j < len(lines); j++ {
		if sfQuoteFooterRe.MatchString(strings.TrimSpace(lines[j])) {
			closeIdx = j
			break
		}
	}
	if closeIdx <= idx {
		return content
	}
	if closeIdx+1 >= len(lines) {
		return ""
	}
	return strings.Join(lines[closeIdx+1:], "\n")
}

func extractContentFileCandidates(content, role string) []rawSessionFileEntry {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	isUserRole := strings.EqualFold(strings.TrimSpace(role), "user")
	isPeerProto := isUserRole && isInterAgentProtocolUserMessage(content)
	scanContent := content
	if isUserRole && !isPeerProto {
		scanContent = stripLeadingUserQuoteBlock(content)
	}
	if strings.TrimSpace(scanContent) == "" {
		return nil
	}

	bodyFlag := sfAssistantMsgRef
	if isUserRole {
		if isPeerProto {
			bodyFlag = sfPeerMsgRef
		} else {
			bodyFlag = sfUserMsgRef
		}
	}

	var out []rawSessionFileEntry
	seen := make(map[string]bool)
	add := func(raw string, sourceKind string, flag sessionFileSourceFlags) {
		p := cleanExtractedPathCandidate(raw)
		if p == "" || hasTrailingPathSeparator(p) {
			return
		}
		if seen[p] {
			return
		}
		seen[p] = true
		out = append(out, rawSessionFileEntry{
			rawPath:    p,
			sourceKind: sourceKind,
			sourceFlag: flag,
		})
	}

	// 1. Explicit tags: [附图路径: ...], [本地路径: ...], [附件: ...]
	for _, m := range explicitFileTagRe.FindAllStringSubmatch(scanContent, -1) {
		if len(m) < 3 {
			continue
		}
		tag := m[1]
		cand := cleanExtractedPathCandidate(m[2])
		if cand == "" {
			continue
		}
		sk := "message_ref"
		flag := bodyFlag
		if tag == "附图路径" {
			sk = "user_upload"
			flag = sfUserUpload
		} else if isUserRole && !isPeerProto {
			// Human user explicit [本地路径: ...] / [附件: ...] counts as user upload and is exempt from E1/E2.
			sk = "user_upload"
			flag = sfUserUpload
		}
		add(cand, sk, flag)
	}

	// 2. Markdown links/images: [label](file:///...) or ![alt](<abs_path with spaces>)
	for _, m := range markdownLinkTargetRe.FindAllStringSubmatch(scanContent, -1) {
		if len(m) < 3 {
			continue
		}
		var target string
		if m[1] != "" {
			// Angle-bracket CommonMark destination (<C:/My Docs/spec.md>): preserve spaces verbatim.
			target = strings.TrimSpace(m[1])
		} else {
			target = strings.TrimSpace(markdownLinkTitleRe.ReplaceAllString(strings.TrimSpace(m[2]), ""))
		}
		target = cleanExtractedPathCandidate(target)
		if target == "" {
			continue
		}
		low := strings.ToLower(target)
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "mailto:") {
			continue
		}
		if strings.HasPrefix(low, "file:///") {
			add(target, "message_ref", bodyFlag)
			continue
		}
		if len(target) >= 3 && ((target[0] >= 'A' && target[0] <= 'Z') || (target[0] >= 'a' && target[0] <= 'z')) && target[1] == ':' && (target[2] == '\\' || target[2] == '/') {
			if isLikelyWindowsFileCandidate(target) {
				add(target, "message_ref", bodyFlag)
			}
			continue
		}
		if hasControlledPosixRootPrefix(target) && hasValidControlledPosixExt(target) {
			add(target, "message_ref", bodyFlag)
		}
	}

	// 3. Inline file:/// URIs (leading boundary anchored so https://example.com/file:///... never matches)
	for _, m := range inlineFileURIRe.FindAllStringSubmatch(scanContent, -1) {
		if len(m) >= 2 {
			add(m[1], "message_ref", bodyFlag)
		}
	}

	// 4. Bare Windows absolute paths & controlled POSIX absolute paths (clean line suffixes/punctuation
	// BEFORE checking extension so POSIX paths like /tmp/.../issue#42.md#L10-L20 or /home/u/a.go:12 are preserved).
	for _, m := range windowsAbsPathRe.FindAllStringSubmatch(scanContent, -1) {
		if len(m) >= 2 {
			if cand := cleanExtractedPathCandidate(m[1]); cand != "" && isLikelyWindowsFileCandidate(cand) {
				add(cand, "message_ref", bodyFlag)
			}
		}
	}
	for _, m := range posixAbsPathRe.FindAllStringSubmatch(scanContent, -1) {
		if len(m) >= 2 {
			if cand := cleanExtractedPathCandidate(m[1]); cand != "" && hasValidControlledPosixExt(cand) {
				add(cand, "message_ref", bodyFlag)
			}
		}
	}

	// Zero syscalls in L1 index build: uploads-directory upgrade to sfUserUpload happens in Step 2
	// using acc.InUploadsRoot.
	return out
}

func hasControlledPosixRootPrefix(p string) bool {
	for _, prefix := range []string{"/Users/", "/home/", "/tmp/", "/var/", "/opt/", "/Volumes/", "/mnt/", "/data/"} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

func toolSourceKindToFlag(sourceKind string) sessionFileSourceFlags {
	switch sourceKind {
	case "tool_generated":
		return sfToolGenerated
	case "tool_write":
		return sfToolWrite
	default:
		return sfToolRead
	}
}

func buildRawSessionFileEntries(items []AgyChatItem, cwd string) []rawSessionFileEntry {
	var entries []rawSessionFileEntry
	for _, it := range items {
		// 1. Tool FilePaths (Agy / Claude / Codex / Pi)
		for _, tool := range it.Tools {
			if len(tool.FilePaths) == 0 {
				continue
			}
			sk := classifyToolSourceKind(tool.Name)
			sf := toolSourceKindToFlag(sk)
			for _, rawP := range tool.FilePaths {
				resolvedRaw := resolveToolPathWithCwd(rawP, cwd)
				if resolvedRaw == "" {
					continue
				}
				entries = append(entries, rawSessionFileEntry{
					rawPath:    resolvedRaw,
					sourceKind: sk,
					sourceFlag: sf,
					toolName:   tool.Name,
					seq:        it.Seq,
					msgID:      it.ID,
					role:       it.Role,
					createdAt:  it.CreatedAt,
				})
			}
		}

		// 2. Message Content references
		if it.Content != "" {
			contentCands := extractContentFileCandidates(it.Content, it.Role)
			for _, c := range contentCands {
				c.seq = it.Seq
				c.msgID = it.ID
				c.role = it.Role
				c.createdAt = it.CreatedAt
				entries = append(entries, c)
			}
		}

		// 3. AStudio / structured attachments
		for _, att := range it.Attachments {
			if strings.TrimSpace(att.LocalPath) != "" {
				entries = append(entries, rawSessionFileEntry{
					rawPath:      strings.TrimSpace(att.LocalPath),
					attName:      strings.TrimSpace(att.Name),
					attMimeType:  strings.TrimSpace(att.MimeType),
					attSizeBytes: att.SizeBytes,
					sourceKind:   "user_upload",
					sourceFlag:   sfUserUpload,
					seq:          it.Seq,
					msgID:        it.ID,
					role:         it.Role,
					createdAt:    it.CreatedAt,
				})
			} else if strings.TrimSpace(att.Name) != "" {
				entries = append(entries, rawSessionFileEntry{
					attName:      strings.TrimSpace(att.Name),
					attMimeType:  strings.TrimSpace(att.MimeType),
					attSizeBytes: att.SizeBytes,
					isCloudOnly:  true,
					sourceKind:   "astudio_attachment",
					sourceFlag:   sfAStudioAttachment,
					seq:          it.Seq,
					msgID:        it.ID,
					role:         it.Role,
					createdAt:    it.CreatedAt,
				})
			}
		}
	}
	return entries
}

// ============================================================================
// Category, Previewable, MIME, Display Path & 4-Tier Search Scoring
// ============================================================================

func classifySessionFileCategory(ext string) (category string, previewable bool) {
	e := strings.ToLower(strings.TrimSpace(ext))
	switch e {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".svg", ".ico", ".heic", ".avif":
		return "image", true
	case ".md", ".markdown", ".mdx", ".txt", ".csv", ".pdf":
		return "doc", true
	case ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".rtf", ".odt", ".ods", ".odp", ".epub":
		return "doc", false
	case ".go", ".kt", ".kts", ".java", ".js", ".mjs", ".cjs", ".ts", ".tsx", ".jsx",
		".py", ".rs", ".c", ".h", ".cpp", ".hpp", ".cs", ".rb", ".php", ".swift",
		".sh", ".ps1", ".bat", ".cmd", ".sql", ".json", ".yaml", ".yml", ".toml",
		".xml", ".html", ".css", ".scss", ".gradle", ".proto", ".ini", ".conf":
		return "code", true
	case ".log":
		return "other", true
	default:
		return "other", false
	}
}

func resolveSessionFileMimeType(ext, explicitMime string) string {
	if s := strings.TrimSpace(explicitMime); s != "" {
		return s
	}
	e := strings.ToLower(strings.TrimSpace(ext))
	switch e {
	case ".md", ".markdown", ".mdx":
		return "text/markdown; charset=utf-8"
	case ".apk":
		return "application/vnd.android.package-archive"
	case ".go", ".kt", ".kts", ".ts", ".tsx", ".jsx", ".py", ".rs", ".yaml", ".yml", ".toml", ".sh", ".ps1", ".log", ".proto", ".gradle", ".ini", ".conf":
		return "text/plain; charset=utf-8"
	}
	if e != "" {
		if ct := mime.TypeByExtension(e); ct != "" {
			return ct
		}
	}
	return "application/octet-stream"
}

func normalizeSessionFileCategoryParam(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "image", "doc", "code", "other":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "all"
	}
}

func canonicalFileDedupKey(canonicalPath string) string {
	clean := filepath.Clean(canonicalPath)
	if runtime.GOOS == "windows" {
		return strings.ToLower(filepath.ToSlash(clean))
	}
	return clean
}

func makeSessionFileID(dedupKey string) string {
	sum := sha256.Sum256([]byte(dedupKey))
	return "sf_" + hex.EncodeToString(sum[:6])
}

func formatSessionFileDisplayPath(acc sessionFileAccessResult, cwdRoots []string, homeCandidates []string, isWebGateway bool) string {
	target := filepath.Clean(acc.CanonicalPath)
	base := filepath.Base(target)

	if isWebGateway {
		if acc.InUploadsDir {
			return "uploads/" + base
		}
		if acc.WebRootMatch != "" {
			if rel, err := filepath.Rel(acc.WebRootMatch, target); err == nil && rel != "" && rel != "." && !strings.HasPrefix(rel, "..") {
				return filepath.ToSlash(rel)
			}
		}
		return base
	}

	if acc.InUploadsDir || acc.InUploadsRoot {
		return "uploads/" + base
	}
	for _, root := range cwdRoots {
		if pathWithinDir(target, root) {
			if rel, err := filepath.Rel(root, target); err == nil && rel != "" && rel != "." && !strings.HasPrefix(rel, "..") {
				return filepath.ToSlash(rel)
			}
		}
	}
	for _, hr := range homeCandidates {
		if pathWithinDir(target, hr) {
			if rel, rerr := filepath.Rel(hr, target); rerr == nil && rel != "" && rel != "." && !strings.HasPrefix(rel, "..") {
				return ".../" + filepath.ToSlash(rel)
			}
		}
	}
	return filepath.ToSlash(target)
}

var commonDotlessExtensions = map[string]bool{
	"md": true, "markdown": true, "mdx": true,
	"pdf": true, "doc": true, "docx": true, "xls": true, "xlsx": true, "ppt": true, "pptx": true,
	"txt": true, "rtf": true, "csv": true, "epub": true,
	"png": true, "jpg": true, "jpeg": true, "gif": true, "webp": true, "svg": true, "bmp": true, "ico": true, "heic": true, "avif": true,
	"go": true, "kt": true, "kts": true, "java": true, "js": true, "mjs": true, "cjs": true, "ts": true, "tsx": true, "jsx": true,
	"py": true, "rs": true, "c": true, "h": true, "cpp": true, "hpp": true, "cs": true, "rb": true, "php": true, "swift": true,
	"sh": true, "ps1": true, "bat": true, "cmd": true, "sql": true, "json": true, "yaml": true, "yml": true, "toml": true,
	"xml": true, "html": true, "css": true, "scss": true, "gradle": true, "proto": true, "ini": true, "conf": true,
	"apk": true, "zip": true, "tar": true, "gz": true, "7z": true, "log": true, "dmp": true, "mp3": true, "wav": true, "mp4": true,
}

func parseSessionFileQueryTokens(raw string) (normalizedQuery string, tokens []string) {
	q := strings.TrimSpace(raw)
	if q == "" {
		return "", nil
	}
	if utf8.RuneCountInString(q) > sessionFilesMaxQueryRunes {
		r := []rune(q)
		q = strings.TrimSpace(string(r[:sessionFilesMaxQueryRunes]))
	}
	fields := strings.Fields(strings.ToLower(q))
	if len(fields) == 0 {
		return "", nil
	}
	seen := make(map[string]bool, len(fields))
	for _, f := range fields {
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		tokens = append(tokens, f)
		if len(tokens) >= sessionFilesMaxQueryTokens {
			break
		}
	}
	return q, tokens
}

// scoreSessionFileSearch evaluates multi-token AND 4-tier matching:
//  1. Exact extension (100 / 95 / 90)
//  2. Filename substring (80 / 90)
//  3. Display path substring (60)
//  4. Compact fuzzy subsequence on filename (35..50, span <= tokLen * 4)
func scoreSessionFileSearch(lowerName, lowerDisplayPath, lowerExt string, tokens []string) (int, bool) {
	if len(tokens) == 0 {
		return 0, true
	}
	totalScore := 0
	for _, tok := range tokens {
		best := 0
		// Tier 1: exact / prefix extension match
		if strings.HasPrefix(tok, ".") {
			if lowerExt == tok {
				best = 100
			} else if len(tok) >= 2 && strings.HasPrefix(lowerExt, tok) {
				best = 90
			}
		} else if commonDotlessExtensions[tok] && lowerExt != "" && lowerExt[1:] == tok {
			best = 95
		}

		// Tier 2: filename substring
		if strings.Contains(lowerName, tok) {
			s := 80
			if strings.HasPrefix(lowerName, tok) {
				s = 90
			}
			if s > best {
				best = s
			}
		}

		// Tier 3: display path substring
		if best < 60 && strings.Contains(lowerDisplayPath, tok) {
			best = 60
		}

		// Tier 4: compact fuzzy subsequence on lowerName
		if best == 0 {
			if fs := scoreCompactFuzzySubsequence(lowerName, tok); fs > best {
				best = fs
			}
		}

		if best == 0 {
			return 0, false
		}
		totalScore += best
	}
	return totalScore, true
}

func isFuzzyWordBoundary(runes []rune, idx int) bool {
	if idx == 0 {
		return true
	}
	prev := runes[idx-1]
	return prev == '_' || prev == '-' || prev == '.' || prev == '/' || prev == ' '
}

func scoreCompactFuzzySubsequence(lowerName, tok string) int {
	tokRunes := []rune(tok)
	tokLen := len(tokRunes)
	if tokLen < 2 {
		return 0
	}
	nameRunes := []rune(lowerName)
	nameLen := len(nameRunes)
	if nameLen < tokLen {
		return 0
	}
	maxSpan := tokLen * 4
	bestScore := 0

	for startIdx := 0; startIdx <= nameLen-tokLen; startIdx++ {
		if nameRunes[startIdx] != tokRunes[0] {
			continue
		}
		ti := 1
		boundaries := 0
		if isFuzzyWordBoundary(nameRunes, startIdx) {
			boundaries++
		}
		lastIdx := startIdx
		for ni := startIdx + 1; ni < nameLen && ti < tokLen; ni++ {
			if ni-startIdx > maxSpan {
				break
			}
			if nameRunes[ni] == tokRunes[ti] {
				if isFuzzyWordBoundary(nameRunes, ni) {
					boundaries++
				}
				lastIdx = ni
				ti++
			}
		}
		if ti == tokLen {
			span := lastIdx - startIdx
			if span <= maxSpan {
				score := 35
				// Reward tighter span and word-boundary hits up to 50.
				if span <= tokLen*2 {
					score += 6
				}
				bonus := boundaries * 3
				if bonus > 9 {
					bonus = 9
				}
				score += bonus
				if score > 50 {
					score = 50
				}
				if score > bestScore {
					bestScore = score
				}
			}
		}
	}
	return bestScore
}

// ============================================================================
// Clean View Noise Filter (E1..E5 Exclusions, R1..R3 Retentions, 4 Guardrails)
// ============================================================================

func normalizeSessionFilesScopeParam(raw string, isWebGateway bool) string {
	// Public Temp Web gateway is unconditionally locked to clean view.
	if isWebGateway {
		return sessionFilesScopeClean
	}
	if strings.EqualFold(strings.TrimSpace(raw), sessionFilesScopeAll) {
		return sessionFilesScopeAll
	}
	return sessionFilesScopeClean
}

type sessionFilesCleanFilterCtx struct {
	cwdRoots    []string
	tempRoots   []string
	geminiRoots []string
}

func isCleanMarkdownExt(ext string) bool {
	switch ext {
	case ".md", ".markdown", ".mdx":
		return true
	default:
		return false
	}
}

func isCleanImageExt(ext string) bool {
	switch ext {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".svg", ".heic", ".avif":
		return true
	default:
		return false
	}
}

func isCleanDeliverableExt(ext string) bool {
	switch ext {
	case ".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".csv", ".epub",
		".zip", ".tar", ".gz", ".apk", ".exe", ".dmg", ".deb",
		".mp3", ".wav", ".m4a", ".mp4":
		return true
	default:
		return false
	}
}

func isBuildDeliverableArtifactExt(ext string) bool {
	if isCleanMarkdownExt(ext) || isCleanImageExt(ext) {
		return true
	}
	switch ext {
	case ".apk", ".exe", ".dmg", ".deb", ".zip":
		return true
	default:
		return false
	}
}

func isNoiseCandidateTextOrScriptExt(ext string) bool {
	switch ext {
	case "", ".txt", ".py", ".mjs", ".cjs", ".js", ".ts", ".json", ".jsonl",
		".sh", ".ps1", ".bat", ".cmd", ".log", ".patch", ".diff":
		return true
	default:
		return false
	}
}

func isAgentIPCNoiseFile(name, ext string) bool {
	if !isNoiseCandidateTextOrScriptExt(ext) {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	return sfAgentIPCNoiseNameRe.MatchString(lower)
}

func isCommitOrPatchNoiseFile(name, ext string) bool {
	if !isNoiseCandidateTextOrScriptExt(ext) {
		return false
	}
	if ext == ".patch" || ext == ".diff" {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	return sfCommitNoiseNameRe.MatchString(lower)
}

func isTempOrMetaSuffix(name, ext string) bool {
	switch ext {
	case ".tmp", ".bak", ".part", ".swp", ".jsonl":
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	return strings.HasSuffix(lower, ".metadata.json") || strings.Contains(lower, ".old.")
}

func normalizedParentDirSlashLower(canonicalPath string) string {
	dir := filepath.ToSlash(filepath.Dir(filepath.Clean(canonicalPath)))
	return "/" + strings.ToLower(strings.Trim(dir, "/")) + "/"
}

func isInUnconditionalNoiseDir(canonicalPath string) bool {
	if strings.TrimSpace(canonicalPath) == "" {
		return false
	}
	d := normalizedParentDirSlashLower(canonicalPath)
	for _, seg := range []string{
		"/.agents/skills/",
		"/.claude/rules/",
		"/.gemini/config/",
		"/node_modules/",
		"/.git/",
		"/__pycache__/",
	} {
		if strings.Contains(d, seg) {
			return true
		}
	}
	return false
}

func isInBuildCacheDir(canonicalPath string) bool {
	if strings.TrimSpace(canonicalPath) == "" {
		return false
	}
	d := normalizedParentDirSlashLower(canonicalPath)
	return strings.Contains(d, "/build/") || strings.Contains(d, "/dist/") || strings.Contains(d, "/target/")
}

func isPathWithinAnyDir(canonicalPath string, roots []string) bool {
	if strings.TrimSpace(canonicalPath) == "" || len(roots) == 0 {
		return false
	}
	for _, r := range roots {
		if r != "" && pathWithinDir(canonicalPath, r) {
			return true
		}
	}
	return false
}

// isInGeminiBrainScratch matches `<geminiRoot>/<conv_id>/scratch/...` strictly anchored under
// pre-expanded pol.geminiRoots so user repo directories like `repo/scratch/` are never misclassified.
func isInGeminiBrainScratch(canonicalPath string, geminiRoots []string) bool {
	if strings.TrimSpace(canonicalPath) == "" || len(geminiRoots) == 0 {
		return false
	}
	cleanTarget := filepath.Clean(canonicalPath)
	for _, root := range geminiRoots {
		if root == "" || !pathWithinDir(cleanTarget, root) {
			continue
		}
		rel, err := filepath.Rel(root, cleanTarget)
		if err != nil || rel == "" || rel == "." || strings.HasPrefix(rel, "..") {
			continue
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) >= 3 && parts[0] != "" && parts[0] != "." && parts[0] != ".." && strings.EqualFold(parts[1], "scratch") {
			return true
		}
	}
	return false
}

func shouldKeepSessionFileInCleanView(agg *aggregatedSessionFile, ctx sessionFilesCleanFilterCtx) bool {
	if agg == nil {
		return false
	}
	src := agg.sources
	hasUserUpload := src&sfUserUpload != 0
	hasAStudio := src&sfAStudioAttachment != 0
	hasUserMsgRef := src&sfUserMsgRef != 0
	hasPeerMsgRef := src&sfPeerMsgRef != 0
	hasAssistantMsgRef := src&sfAssistantMsgRef != 0
	hasToolGenerated := src&sfToolGenerated != 0
	hasToolWrite := src&sfToolWrite != 0

	// R1-②: AStudio cloud attachments are always kept.
	if agg.isCloudOnly || hasAStudio {
		return true
	}

	// E5-②: Non-existent local ghost paths are hidden in clean view.
	if !agg.item.Exists {
		return false
	}

	// R1-①: User uploads (uploads/ dir regardless of role, human explicit tags, Attachment.LocalPath)
	// are 100% preserved and exempt from E1/E2/E3/E4.
	if hasUserUpload {
		return true
	}

	// E4-①: Pure internal tool_read (no user upload/attachment/message ref/write/generate).
	if !hasUserMsgRef && !hasPeerMsgRef && !hasAssistantMsgRef && !hasToolGenerated && !hasToolWrite {
		return false
	}

	name := agg.item.Name
	ext := agg.lowerExt
	canon := agg.canonicalPath

	// E4-②: Unconditional noise directories (.agents/skills/, .claude/rules/, .gemini/config/,
	// node_modules/, .git/, __pycache__/).
	if isInUnconditionalNoiseDir(canon) {
		return false
	}

	// E1 & E2: Agent IPC files & Git commit/patch temp files (strictly text/script/data/patch/no-ext).
	if isAgentIPCNoiseFile(name, ext) || isCommitOrPatchNoiseFile(name, ext) {
		return false
	}

	// E4-③: build/ / dist/ / target/ cache dirs, exempting deliverable artifacts (.apk/.exe/.dmg/.deb/.zip/.md/images).
	if isInBuildCacheDir(canon) {
		isDeliverable := isBuildDeliverableArtifactExt(ext) &&
			(hasUserMsgRef || hasAssistantMsgRef || hasPeerMsgRef || hasToolGenerated || hasToolWrite)
		if !isDeliverable {
			return false
		}
	}

	// R1-③: Human (non-protocol) user message body reference.
	if hasUserMsgRef {
		return true
	}

	// Precompute E3 location flags (inCwd takes precedence over inSystemTemp).
	inScratch := isInGeminiBrainScratch(canon, ctx.geminiRoots)
	inCwd := isPathWithinAnyDir(canon, ctx.cwdRoots)
	inSystemTemp := !inCwd && isPathWithinAnyDir(canon, ctx.tempRoots)

	// R2: Core deliverables — Markdown & Images (kept even in brain/<id>/scratch/ or system temp).
	if isCleanMarkdownExt(ext) || isCleanImageExt(ext) {
		return true
	}

	// E3-③: Temp/metadata suffixes always excluded for non-userUpload/non-userMsgRef non-MD/non-image.
	if isTempOrMetaSuffix(name, ext) {
		return false
	}

	// R3: Explicit deliverable non-code formats (.pdf/.docx/.xlsx/.pptx/.csv/.epub/.zip/.tar/.gz/.apk/.exe/.dmg/.deb/.mp3/.wav/.m4a/.mp4).
	if isCleanDeliverableExt(ext) {
		return hasAssistantMsgRef || hasPeerMsgRef || hasToolGenerated || (hasToolWrite && !inScratch && !inSystemTemp)
	}

	// E3-①/② & E5-①: Non-deliverable intermediate/source/script/config files.
	return false
}

// ============================================================================
// Query Execution Pipeline (with injectable statFn for deferred-Lstat testing)
// ============================================================================

type sessionFilesQueryParams struct {
	ConversationID  string
	BoundPID        uint32
	Category        string
	Scope           string
	Query           string
	Offset          int
	Limit           int
	IsWebGateway    bool
	WebAllowedRoots []string
	Cwd             string
	StatFn          func(string) (os.FileInfo, error)
}

type aggregatedSessionFile struct {
	dedupKey         string
	canonicalPath    string
	isCloudOnly      bool
	sources          sessionFileSourceFlags
	item             SessionFileItem
	lowerName        string
	lowerDisplayPath string
	lowerExt         string
	score            int
	seqSet           map[int]bool
}

func (m *agyManager) getSessionFileIndexCache() *sessionFileIndexCache {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	c := m.sessionFileIndex
	m.mu.RUnlock()
	if c != nil {
		return c
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessionFileIndex == nil {
		m.sessionFileIndex = newSessionFileIndexCache()
	}
	return m.sessionFileIndex
}

func (c *SessionFileCounts) add(category string, delta int) {
	c.All += delta
	switch category {
	case "image":
		c.Image += delta
	case "doc":
		c.Doc += delta
	case "code":
		c.Code += delta
	default:
		c.Other += delta
	}
}

func (m *agyManager) querySessionFiles(parsed cachedTranscript, params sessionFilesQueryParams) SessionFilesResponse {
	category := normalizeSessionFileCategoryParam(params.Category)
	scope := normalizeSessionFilesScopeParam(params.Scope, params.IsWebGateway)
	normQuery, tokens := parseSessionFileQueryTokens(params.Query)
	offset := params.Offset
	if offset < 0 {
		offset = 0
	}
	limit := params.Limit
	if limit <= 0 {
		limit = sessionFilesDefaultLimit
	}
	if limit > sessionFilesMaxLimit {
		limit = sessionFilesMaxLimit
	}
	statFn := params.StatFn
	if statFn == nil {
		statFn = os.Lstat
	}

	// Step 1: L1 raw candidate cache (zero syscalls, zero security decisions).
	rawEntries := m.getSessionFileIndexCache().getOrBuild(params.ConversationID, parsed, params.Cwd)

	// Step 2: Pre-expand policy roots ONCE per request (~50x syscall reduction) and execute
	// real-time security + single-pass Lstat filtering BEFORE dedup, counts, total, search, or paging.
	pol := newDownloadFilePolicy()
	var sanitizedWebRoots []string
	if params.IsWebGateway {
		sanitizedWebRoots = sanitizeWebGatewayAllowedRoots(params.WebAllowedRoots, pol)
	}
	var cwdRoots []string
	if c := strings.TrimSpace(params.Cwd); c != "" && filepath.IsAbs(c) {
		cwdRoots = expandPathWithSymlinks([]string{c})
	}
	var tempRoots []string
	if scope == sessionFilesScopeClean {
		if td := strings.TrimSpace(os.TempDir()); td != "" {
			tempRoots = expandPathWithSymlinks([]string{td})
		}
	}
	accessCache := make(map[string]sessionFileAccessResult, 32)
	byKey := make(map[string]*aggregatedSessionFile, 32)

	for _, raw := range rawEntries {
		if raw.isCloudOnly {
			name := strings.TrimSpace(raw.attName)
			if name == "" {
				continue
			}
			ext := strings.ToLower(filepath.Ext(name))
			cat, _ := classifySessionFileCategory(ext)
			dedupKey := "astudio:" + strconv.Itoa(raw.seq) + ":" + strings.ToLower(name)
			agg, exists := byKey[dedupKey]
			if !exists {
				agg = &aggregatedSessionFile{
					dedupKey:    dedupKey,
					isCloudOnly: true,
					item: SessionFileItem{
						ID:           makeSessionFileID(dedupKey),
						Path:         "",
						DisplayPath:  name,
						Name:         name,
						Ext:          ext,
						Category:     cat,
						MimeType:     resolveSessionFileMimeType(ext, raw.attMimeType),
						SizeBytes:    raw.attSizeBytes,
						MtimeMs:      0,
						Exists:       false,
						Downloadable: false,
						Previewable:  false,
					},
					lowerName:        strings.ToLower(name),
					lowerDisplayPath: strings.ToLower(name),
					lowerExt:         ext,
					seqSet:           make(map[int]bool, 4),
				}
				byKey[dedupKey] = agg
			}
			agg.mergeOccurrence(raw, false)
			continue
		}

		if strings.TrimSpace(raw.rawPath) == "" || hasTrailingPathSeparator(raw.rawPath) {
			continue
		}
		acc, cached := accessCache[raw.rawPath]
		if !cached {
			acc = checkSessionFileAccessWithPolicy(raw.rawPath, params.IsWebGateway, sanitizedWebRoots, pol, statFn)
			accessCache[raw.rawPath] = acc
		}
		if !acc.Allowed {
			continue
		}

		dedupKey := canonicalFileDedupKey(acc.CanonicalPath)
		agg, exists := byKey[dedupKey]
		if !exists {
			name := filepath.Base(acc.CanonicalPath)
			if name == "" || name == "." || name == ".." {
				continue
			}
			ext := strings.ToLower(filepath.Ext(name))
			cat, catPreviewable := classifySessionFileCategory(ext)
			displayPath := formatSessionFileDisplayPath(acc, cwdRoots, pol.homeCandidates, params.IsWebGateway)
			sizeBytes := acc.SizeBytes
			if !acc.Exists && raw.attSizeBytes > 0 {
				sizeBytes = raw.attSizeBytes
			}
			agg = &aggregatedSessionFile{
				dedupKey:      dedupKey,
				canonicalPath: acc.CanonicalPath,
				item: SessionFileItem{
					ID:           makeSessionFileID(dedupKey),
					Path:         acc.CanonicalPath,
					DisplayPath:  displayPath,
					Name:         name,
					Ext:          ext,
					Category:     cat,
					MimeType:     resolveSessionFileMimeType(ext, raw.attMimeType),
					SizeBytes:    sizeBytes,
					MtimeMs:      acc.MtimeMs,
					Exists:       acc.Exists,
					Downloadable: acc.Exists,
					Previewable:  acc.Exists && catPreviewable,
				},
				lowerName:        strings.ToLower(name),
				lowerDisplayPath: strings.ToLower(displayPath),
				lowerExt:         ext,
				seqSet:           make(map[int]bool, 4),
			}
			byKey[dedupKey] = agg
		}
		agg.mergeOccurrence(raw, acc.InUploadsRoot)
	}

	// Step 2.5: Clean-view noise filter (zero additional os.Lstat; uses Step 2 acc.Exists & lossless source bitmask).
	if scope == sessionFilesScopeClean {
		filterCtx := sessionFilesCleanFilterCtx{
			cwdRoots:    cwdRoots,
			tempRoots:   tempRoots,
			geminiRoots: pol.geminiRoots,
		}
		for k, agg := range byKey {
			if !shouldKeepSessionFileInCleanView(agg, filterCtx) {
				delete(byKey, k)
			}
		}
	}

	// Step 3: Full-history search filtering + counts (after security & dedup & q, before category).
	var matched []*aggregatedSessionFile
	var counts SessionFileCounts
	for _, agg := range byKey {
		agg.finalizeRecentSeqs()
		score, ok := scoreSessionFileSearch(agg.lowerName, agg.lowerDisplayPath, agg.lowerExt, tokens)
		if !ok {
			continue
		}
		agg.score = score
		counts.add(agg.item.Category, 1)
		matched = append(matched, agg)
	}

	// Step 4: Sort deterministically (score DESC when searching, then latest_seq DESC, then id ASC).
	sort.Slice(matched, func(i, j int) bool {
		if len(tokens) > 0 && matched[i].score != matched[j].score {
			return matched[i].score > matched[j].score
		}
		if matched[i].item.LatestSeq != matched[j].item.LatestSeq {
			return matched[i].item.LatestSeq > matched[j].item.LatestSeq
		}
		return matched[i].item.ID < matched[j].item.ID
	})

	// Step 5: Filter by category.
	var catFiltered []*aggregatedSessionFile
	if category == "all" {
		catFiltered = matched
	} else {
		catFiltered = make([]*aggregatedSessionFile, 0, len(matched))
		for _, agg := range matched {
			if agg.item.Category == category {
				catFiltered = append(catFiltered, agg)
			}
		}
	}

	// Step 6: Slice the exact page [start:end] with zero redundant os.Lstat (SizeBytes & MtimeMs
	// were already captured in Step 2's single-pass checkRegularFileKind).
	total := len(catFiltered)
	start := offset
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}
	hasMore := end < total
	items := make([]SessionFileItem, 0, end-start)
	for _, agg := range catFiltered[start:end] {
		items = append(items, agg.item)
	}

	return SessionFilesResponse{
		OK:             true,
		ConversationID: params.ConversationID,
		BoundPID:       params.BoundPID,
		Category:       category,
		Query:          normQuery,
		Counts:         counts,
		Total:          total,
		Offset:         offset,
		Limit:          limit,
		HasMore:        hasMore,
		Items:          items,
	}
}

func sessionFileSourceKindPriority(sk string) int {
	switch sk {
	case "user_upload":
		return 6
	case "astudio_attachment":
		return 5
	case "tool_generated":
		return 4
	case "tool_write":
		return 3
	case "message_ref":
		return 2
	case "tool_read":
		return 1
	default:
		return 0
	}
}

func isToolSourceKind(sk string) bool {
	return sk == "tool_generated" || sk == "tool_write" || sk == "tool_read"
}

func inferSourceFlagFromRaw(raw rawSessionFileEntry) sessionFileSourceFlags {
	switch raw.sourceKind {
	case "user_upload":
		return sfUserUpload
	case "astudio_attachment":
		return sfAStudioAttachment
	case "tool_generated":
		return sfToolGenerated
	case "tool_write":
		return sfToolWrite
	case "tool_read":
		return sfToolRead
	case "message_ref":
		if strings.EqualFold(strings.TrimSpace(raw.role), "user") {
			return sfUserMsgRef
		}
		return sfAssistantMsgRef
	default:
		return sfToolRead
	}
}

func (a *aggregatedSessionFile) mergeOccurrence(raw rawSessionFileEntry, inUploadsRoot bool) {
	isFirst := a.item.OccurrenceCount == 0
	a.item.OccurrenceCount++
	if raw.seq > 0 {
		a.seqSet[raw.seq] = true
	}

	// 1. Unconditionally accumulate lossless source bitmask (outside LatestSeq guard).
	flag := raw.sourceFlag
	if flag == 0 {
		flag = inferSourceFlagFromRaw(raw)
	}
	if inUploadsRoot {
		flag |= sfUserUpload
	}
	a.sources |= flag

	// 2. Pick SourceKind strictly by semantic priority and keep ToolName synchronized.
	sk := raw.sourceKind
	if inUploadsRoot {
		sk = "user_upload"
	}
	curPrio := sessionFileSourceKindPriority(a.item.SourceKind)
	newPrio := sessionFileSourceKindPriority(sk)
	if newPrio > curPrio {
		a.item.SourceKind = sk
		if isToolSourceKind(sk) {
			a.item.ToolName = raw.toolName
		} else {
			a.item.ToolName = ""
		}
	} else if newPrio == curPrio && newPrio > 0 && isToolSourceKind(sk) {
		if isFirst || raw.seq >= a.item.LatestSeq {
			a.item.ToolName = raw.toolName
		}
	}
	if !isToolSourceKind(a.item.SourceKind) {
		a.item.ToolName = ""
	}

	// 3. Advance latest message pointer strictly on newer seq (or first occurrence).
	if isFirst || raw.seq > a.item.LatestSeq {
		a.item.LatestSeq = raw.seq
		a.item.LatestMsgID = raw.msgID
		a.item.LatestRole = raw.role
		a.item.LatestAt = raw.createdAt
	}
}

func (a *aggregatedSessionFile) finalizeRecentSeqs() {
	seqs := make([]int, 0, len(a.seqSet))
	for s := range a.seqSet {
		seqs = append(seqs, s)
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] > seqs[j] })
	if len(seqs) > sessionFilesMaxRecentSeqs {
		seqs = seqs[:sessionFilesMaxRecentSeqs]
	}
	a.item.RecentSeqs = seqs
}
