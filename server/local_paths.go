package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
)

const (
	localPathsMaxCount = 50
	localPathsMaxBody  = 32 * 1024
)

var errLocalPickerUnsupported = errors.New("native file picker is unavailable on this host")

type localPathEntry struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size"`
}

type localPickRequest struct {
	Mode       string `json:"mode"`
	InitialDir string `json:"initial_dir"`
}

type localStatRequest struct {
	Paths []string `json:"paths"`
}

var (
	localPickInFlight    atomic.Bool
	pickLocalPathsFn     = pickLocalPathsNative
	readClipboardPathsFn = readClipboardPathsNative
)

var localProxyHeaders = []string{
	"X-Forwarded-For",
	"X-Forwarded-Host",
	"X-Forwarded-Proto",
	"X-Forwarded-Port",
	"Forwarded",
	"X-Real-IP",
	"True-Client-IP",
	"Via",
	"Tailscale-User-Login",
	"Tailscale-User-Name",
	"CF-Connecting-IP",
}

// isDirectLoopbackDesktopRequest enforces the 5-layer security boundary for
// zero-upload local path access:
//  1. Not arriving over E2EE Relay / P2P tunnel (RelayAuthFromContext == false)
//  2. TCP RemoteAddr parses to a loopback IP (127.0.0.0/8 or ::1)
//  3. HTTP Host header (after stripping port & brackets) is strictly 127.0.0.1, localhost, or ::1
//  4. All reverse-proxy / tunnel headers are absent/empty
//  5. Query does not request embedded mode (embed=1)
func isDirectLoopbackDesktopRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if _, isRelay := RelayAuthFromContext(r.Context()); isRelay {
		return false
	}
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		return false
	}
	if !isLoopbackHostHeader(r.Host) {
		return false
	}
	for _, h := range localProxyHeaders {
		for _, v := range r.Header.Values(h) {
			if strings.TrimSpace(v) != "" {
				return false
			}
		}
		if len(r.Header.Values(h)) > 0 {
			return false
		}
	}
	if r.URL != nil && strings.TrimSpace(r.URL.Query().Get("embed")) == "1" {
		return false
	}
	if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		if u, err := url.Parse(ref); err == nil && strings.TrimSpace(u.Query().Get("embed")) == "1" {
			return false
		}
	}
	return true
}

func isLoopbackRemoteAddr(remoteAddr string) bool {
	raw := strings.TrimSpace(remoteAddr)
	if raw == "" {
		return false
	}
	host := raw
	if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	} else {
		host = strings.TrimPrefix(strings.TrimSuffix(raw, "]"), "[")
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.Unmap().IsLoopback()
}

func isLoopbackHostHeader(rawHost string) bool {
	s := strings.TrimSpace(rawHost)
	if s == "" {
		return false
	}
	var host string
	if strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end <= 1 {
			return false
		}
		host = s[1:end]
		rest := s[end+1:]
		if rest != "" {
			if !strings.HasPrefix(rest, ":") || len(rest) == 1 {
				return false
			}
			for _, ch := range rest[1:] {
				if ch < '0' || ch > '9' {
					return false
				}
			}
		}
	} else if h, port, err := net.SplitHostPort(s); err == nil {
		if port == "" {
			return false
		}
		for _, ch := range port {
			if ch < '0' || ch > '9' {
				return false
			}
		}
		host = h
	} else {
		host = s
	}
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

func isJSONContentType(ct string) bool {
	if strings.TrimSpace(ct) == "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return strings.EqualFold(mt, "application/json")
}

// sanitizeLocalPath rejects UNC paths, Win32 device paths, control characters,
// and non-absolute paths, returning the cleaned absolute path when safe.
func sanitizeLocalPath(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	for _, r := range raw {
		if r == 0 || r == '\r' || r == '\n' || r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, "//") {
		return "", false
	}
	// Guard mixed-slash UNC/device forms such as \/\ or /\/
	if len(s) >= 2 && (s[0] == '\\' || s[0] == '/') && (s[1] == '\\' || s[1] == '/') {
		return "", false
	}
	cleaned := filepath.Clean(s)
	if strings.HasPrefix(cleaned, `\\`) || strings.HasPrefix(cleaned, "//") {
		return "", false
	}
	if !filepath.IsAbs(cleaned) {
		return "", false
	}
	return cleaned, true
}

func localPathDedupKey(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

func statLocalPaths(rawPaths []string) []localPathEntry {
	capHint := min(len(rawPaths), localPathsMaxCount)
	entries := make([]localPathEntry, 0, capHint)
	seen := make(map[string]bool, capHint)
	for _, raw := range rawPaths {
		if len(entries) >= localPathsMaxCount {
			break
		}
		p, ok := sanitizeLocalPath(raw)
		if !ok {
			continue
		}
		key := localPathDedupKey(p)
		if seen[key] {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		if !fi.IsDir() && !fi.Mode().IsRegular() {
			continue
		}
		seen[key] = true
		name := filepath.Base(p)
		if name == "" || name == "." || name == string(filepath.Separator) {
			name = p
		}
		size := int64(0)
		if !fi.IsDir() {
			size = fi.Size()
		}
		entries = append(entries, localPathEntry{
			Path:  p,
			Name:  name,
			IsDir: fi.IsDir(),
			Size:  size,
		})
	}
	return entries
}

func resolveLocalPickInitialDir(raw string) string {
	if dir := sanitizeTabCwd(raw); dir != "" {
		return dir
	}
	if home, err := os.UserHomeDir(); err == nil {
		if dir := sanitizeTabCwd(home); dir != "" {
			return dir
		}
	}
	return ""
}

func requireLocalDesktopPOST(w http.ResponseWriter, r *http.Request, checkAuth func(http.ResponseWriter, *http.Request) bool) bool {
	w.Header().Set("Cache-Control", "no-store")
	if !checkAuth(w, r) {
		return false
	}
	if !isDirectLoopbackDesktopRequest(r) {
		writeLocalJSONError(w, http.StatusForbidden, "Forbidden: direct loopback desktop only")
		return false
	}
	if r.Method != http.MethodPost {
		writeLocalJSONError(w, http.StatusForbidden, "Forbidden: POST required")
		return false
	}
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		writeLocalJSONError(w, http.StatusForbidden, "Forbidden: application/json required")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, localPathsMaxBody)
	return true
}

func decodeLocalJSONBody(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil
	}
	return json.Unmarshal([]byte(trimmed), dst)
}

func writeLocalJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeLocalJSONError(w http.ResponseWriter, status int, msg string) {
	writeLocalJSON(w, status, map[string]any{
		"ok":    false,
		"error": msg,
	})
}

func registerLocalPathRoutes(mux *http.ServeMux, checkAuth func(http.ResponseWriter, *http.Request) bool) {
	mux.HandleFunc("/api/local/pick-paths", func(w http.ResponseWriter, r *http.Request) {
		if !requireLocalDesktopPOST(w, r, checkAuth) {
			return
		}
		var req localPickRequest
		if err := decodeLocalJSONBody(r, &req); err != nil {
			writeLocalJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		mode := strings.ToLower(strings.TrimSpace(req.Mode))
		if mode == "" {
			mode = "files"
		}
		if mode != "files" && mode != "folder" {
			writeLocalJSONError(w, http.StatusBadRequest, "mode must be 'files' or 'folder'")
			return
		}
		if !localPickInFlight.CompareAndSwap(false, true) {
			writeLocalJSONError(w, http.StatusConflict, "file picker dialog is already open")
			return
		}
		defer localPickInFlight.Store(false)

		initialDir := resolveLocalPickInitialDir(req.InitialDir)
		picked, cancelled, err := pickLocalPathsFn(r.Context(), mode, initialDir)
		if err != nil {
			if errors.Is(err, errLocalPickerUnsupported) {
				writeLocalJSONError(w, http.StatusNotImplemented, err.Error())
				return
			}
			writeLocalJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if cancelled {
			writeLocalJSON(w, http.StatusOK, map[string]any{
				"ok":        true,
				"cancelled": true,
				"paths":     []localPathEntry{},
			})
			return
		}
		writeLocalJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"cancelled": false,
			"paths":     statLocalPaths(picked),
		})
	})

	mux.HandleFunc("/api/local/clipboard-paths", func(w http.ResponseWriter, r *http.Request) {
		if !requireLocalDesktopPOST(w, r, checkAuth) {
			return
		}
		var dummy map[string]any
		if err := decodeLocalJSONBody(r, &dummy); err != nil {
			writeLocalJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		rawPaths, err := readClipboardPathsFn(r.Context())
		if err != nil {
			writeLocalJSON(w, http.StatusOK, map[string]any{
				"ok":    true,
				"paths": []localPathEntry{},
			})
			return
		}
		writeLocalJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"paths": statLocalPaths(rawPaths),
		})
	})

	mux.HandleFunc("/api/local/stat-paths", func(w http.ResponseWriter, r *http.Request) {
		if !requireLocalDesktopPOST(w, r, checkAuth) {
			return
		}
		var req localStatRequest
		if err := decodeLocalJSONBody(r, &req); err != nil {
			writeLocalJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		paths := req.Paths
		if len(paths) > localPathsMaxCount {
			paths = paths[:localPathsMaxCount]
		}
		writeLocalJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"paths": statLocalPaths(paths),
		})
	})
}

// parseFileURIList parses RFC 2483 text/uri-list lines into local file paths
// without double-unescaping percent-encoded characters (url.Parse already decodes u.Path).
func parseFileURIList(raw string) []string {
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		u, err := url.Parse(t)
		if err != nil || !strings.EqualFold(u.Scheme, "file") {
			continue
		}
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
			continue
		}
		if u.Path == "" {
			continue
		}
		out = append(out, filepath.Clean(u.Path))
		if len(out) >= localPathsMaxCount {
			break
		}
	}
	return out
}

var _ = context.Background
