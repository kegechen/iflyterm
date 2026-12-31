package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

const (
	fsCompleteDefaultLimit = 30
	fsCompleteMaxLimit     = 100
	fsCompleteMaxScan      = 2500
)

type fsCompleteEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size,omitempty"`
}

type fsCompleteResponse struct {
	OS               string            `json:"os"`
	Sep              string            `json:"sep"`
	BaseDir          string            `json:"base_dir"`
	ParentDir        string            `json:"parent_dir"`
	HomeDir          string            `json:"home_dir"`
	DefaultCwd       string            `json:"default_cwd"`
	DefaultCwdIsHome bool              `json:"default_cwd_is_home"`
	Entries          []fsCompleteEntry `json:"entries"`
	Truncated        bool              `json:"truncated,omitempty"`
}

func isUnsafeFSQuery(raw string) bool {
	if len(raw) >= 2 && (raw[0] == '\\' || raw[0] == '/') && (raw[1] == '\\' || raw[1] == '/') {
		return true
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func cleanFSQueryInput(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", true
	}
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		s = s[7:]
		unesc, err := url.PathUnescape(s)
		if err != nil {
			return "", false
		}
		s = strings.TrimSpace(unesc)
		if runtime.GOOS == "windows" && len(s) >= 3 && s[0] == '/' && s[2] == ':' {
			s = s[1:]
		}
	}
	if isUnsafeFSQuery(s) {
		return "", false
	}
	// Expand leading ~ to home directory.
	if s == "~" || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if s == "~" {
				s = home + string(filepath.Separator)
			} else {
				hadTrail := strings.HasSuffix(s, "/") || strings.HasSuffix(s, `\`)
				s = filepath.Join(home, s[2:])
				if hadTrail {
					s += string(filepath.Separator)
				}
			}
		}
	}
	return s, true
}

func listWindowsDrives() []fsCompleteEntry {
	var out []fsCompleteEntry
	for c := 'A'; c <= 'Z'; c++ {
		root := string(c) + `:\`
		if fi, err := os.Stat(root); err == nil && fi.IsDir() {
			out = append(out, fsCompleteEntry{
				Name:  root,
				Path:  root,
				IsDir: true,
			})
		}
	}
	return out
}

func computeParentDir(baseDir string) string {
	cleaned := filepath.Clean(baseDir)
	if cleaned == "" || cleaned == "." {
		return ""
	}
	if runtime.GOOS == "windows" {
		// At Windows drive root (e.g. "D:\"), parent is "" so UI can navigate up to drive list.
		if len(cleaned) == 3 && cleaned[1] == ':' && (cleaned[2] == '\\' || cleaned[2] == '/') {
			return ""
		}
		p := filepath.Dir(cleaned)
		if strings.EqualFold(p, cleaned) {
			return ""
		}
		if !strings.HasSuffix(p, `\`) {
			p += `\`
		}
		return p
	}
	if cleaned == "/" {
		return ""
	}
	p := filepath.Dir(cleaned)
	if p == cleaned {
		return ""
	}
	if p != "/" && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

func completeHostPath(rawQuery, mode string, limit int) (fsCompleteResponse, bool) {
	if limit <= 0 {
		limit = fsCompleteDefaultLimit
	}
	if limit > fsCompleteMaxLimit {
		limit = fsCompleteMaxLimit
	}
	dirsOnly := strings.EqualFold(strings.TrimSpace(mode), "dir")
	homeDir, _ := os.UserHomeDir()
	defCwd := resolveSpawnCwd("")
	sep := string(filepath.Separator)

	resp := fsCompleteResponse{
		OS:               runtime.GOOS,
		Sep:              sep,
		HomeDir:          homeDir,
		DefaultCwd:       defCwd,
		DefaultCwdIsHome: sameCleanDir(defCwd, homeDir),
		Entries:          []fsCompleteEntry{},
	}

	q, ok := cleanFSQueryInput(rawQuery)
	if !ok {
		return resp, false
	}

	// Empty query: return drive roots on Windows or root/home directories on Unix.
	if q == "" {
		if runtime.GOOS == "windows" {
			resp.Entries = listWindowsDrives()
			return resp, true
		}
		q = "/"
	}

	// Normalize separators for the host OS.
	hasTrailingSep := strings.HasSuffix(q, "/") || strings.HasSuffix(q, `\`)
	if runtime.GOOS == "windows" {
		q = strings.ReplaceAll(q, "/", `\`)
		if isUnsafeFSQuery(q) {
			return resp, false
		}
		// Handle bare drive prefix like "D:" -> "D:\"
		if len(q) == 2 && ((q[0] >= 'A' && q[0] <= 'Z') || (q[0] >= 'a' && q[0] <= 'z')) && q[1] == ':' {
			q += `\`
			hasTrailingSep = true
		}
		// Partial drive letter like "d" -> filter drive list.
		if len(q) == 1 && ((q[0] >= 'A' && q[0] <= 'Z') || (q[0] >= 'a' && q[0] <= 'z')) {
			wantPrefix := strings.ToUpper(q) + ":"
			for _, d := range listWindowsDrives() {
				if strings.HasPrefix(strings.ToUpper(d.Name), wantPrefix) {
					resp.Entries = append(resp.Entries, d)
				}
			}
			return resp, true
		}
	}

	var dirToRead string
	var prefix string

	if hasTrailingSep {
		dirToRead = filepath.Clean(q)
		prefix = ""
	} else if fi, err := os.Stat(q); err == nil && fi.IsDir() {
		// Exact existing directory typed without trailing slash: list its children directly.
		dirToRead = filepath.Clean(q)
		prefix = ""
	} else {
		dirToRead = filepath.Dir(q)
		prefix = filepath.Base(q)
		if prefix == "." || prefix == string(filepath.Separator) {
			prefix = ""
		}
	}

	if !filepath.IsAbs(dirToRead) {
		return resp, true
	}
	if isBlockedDownloadFile(dirToRead) {
		return resp, true
	}

	baseWithSep := dirToRead
	if !strings.HasSuffix(baseWithSep, sep) {
		baseWithSep += sep
	}
	resp.BaseDir = baseWithSep
	resp.ParentDir = computeParentDir(dirToRead)

	dirEntries, err := os.ReadDir(dirToRead)
	if err != nil {
		return resp, true
	}

	lowPrefix := strings.ToLower(prefix)
	matches := make([]fsCompleteEntry, 0, min(len(dirEntries), limit))
	scanned := 0

	for _, de := range dirEntries {
		scanned++
		if scanned > fsCompleteMaxScan {
			resp.Truncated = true
			break
		}
		name := de.Name()
		if lowPrefix != "" && !strings.HasPrefix(strings.ToLower(name), lowPrefix) {
			continue
		}
		fullPath := filepath.Join(dirToRead, name)
		if isBlockedDownloadFile(fullPath) {
			continue
		}
		isDir := de.IsDir()
		var size int64
		if !isDir && de.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			if fi, serr := os.Stat(fullPath); serr == nil {
				isDir = fi.IsDir()
				if !isDir {
					size = fi.Size()
				}
			}
		}
		if dirsOnly && !isDir {
			continue
		}
		if !isDir && size == 0 {
			if fi, ierr := de.Info(); ierr == nil {
				size = fi.Size()
			}
		}
		matches = append(matches, fsCompleteEntry{
			Name:  name,
			Path:  fullPath,
			IsDir: isDir,
			Size:  size,
		})
	}

	sort.Slice(matches, func(i, j int) bool {
		if matches[i].IsDir != matches[j].IsDir {
			return matches[i].IsDir
		}
		// Keep hidden dot-entries after normal entries unless user explicitly typed a dot prefix.
		if lowPrefix == "" {
			di := strings.HasPrefix(matches[i].Name, ".")
			dj := strings.HasPrefix(matches[j].Name, ".")
			if di != dj {
				return !di
			}
		}
		return strings.ToLower(matches[i].Name) < strings.ToLower(matches[j].Name)
	})

	if len(matches) > limit {
		matches = matches[:limit]
		resp.Truncated = true
	}
	resp.Entries = matches
	return resp, true
}

func registerFSCompleteRoutes(mux *http.ServeMux, checkAuth func(http.ResponseWriter, *http.Request) bool) {
	mux.HandleFunc("/api/fs/complete", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query().Get("q")
		mode := r.URL.Query().Get("mode")
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		resp, ok := completeHostPath(q, mode, limit)
		if !ok {
			http.Error(w, "invalid path query", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(resp)
	})
}
