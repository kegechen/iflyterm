package main

import (
	"path/filepath"
	"strings"
	"time"
)

const (
	astudioLocalEnvCacheTTL  = 20 * time.Second
	astudioLocalLaunchCoolDn = 5 * time.Second
)

// astudioLocalEnv describes local AStudio desktop installation/running state.
// ExePath is strictly internal and must NEVER be serialized to API responses or logs.
type astudioLocalEnv struct {
	Installed bool
	Running   bool
	ExePath   string
}

var (
	astudioDetectLocalEnvFn = detectLocalAStudioEnv
	astudioLaunchLocalAppFn = launchLocalAStudioApp
)

func isAStudioDisplayName(name string) bool {
	s := strings.ToLower(strings.TrimSpace(name))
	if s == "" {
		return false
	}
	if s == "astudio" || strings.HasPrefix(s, "astudio ") || strings.HasPrefix(s, "astudio-") || strings.HasPrefix(s, "astudio_") {
		return true
	}
	if s == "astron studio" || strings.HasPrefix(s, "astron studio ") || s == "astronstudio" || strings.HasPrefix(s, "astronstudio ") {
		return true
	}
	return false
}

// extractWindowsExeFromRegValue extracts a clean executable path from Windows Uninstall
// registry values such as:
//   - `D:\Program Files\AStudio\AStudio.exe,0`
//   - `"D:\Program Files\AStudio\AStudio.exe",0`
//   - `"D:\Program Files\AStudio\Uninstall AStudio.exe" /currentuser`
func extractWindowsExeFromRegValue(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, `"`) {
		if idx := strings.Index(s[1:], `"`); idx >= 0 {
			s = s[1 : 1+idx]
		} else {
			s = strings.TrimPrefix(s, `"`)
		}
	} else {
		// Strip trailing ",<iconIndex>" if present (e.g. DisplayIcon).
		if idx := strings.LastIndex(s, ","); idx > 0 {
			suffix := strings.TrimSpace(s[idx+1:])
			isDigits := suffix != ""
			for i := 0; i < len(suffix); i++ {
				ch := suffix[i]
				if ch == '-' && i == 0 && len(suffix) > 1 {
					continue
				}
				if ch < '0' || ch > '9' {
					isDigits = false
					break
				}
			}
			if isDigits {
				s = strings.TrimSpace(s[:idx])
			}
		}
		// Strip trailing CLI flags after ".exe " if unquoted.
		low := strings.ToLower(s)
		if exeIdx := strings.Index(low, ".exe "); exeIdx >= 0 {
			s = s[:exeIdx+4]
		}
	}
	s = strings.TrimSpace(strings.Trim(s, `"`))
	if s == "" {
		return ""
	}
	return filepath.Clean(s)
}

// isSafeLocalWindowsExePath validates that p is a local drive-letter absolute path
// ending in AStudio.exe (rejecting UNC/network shares, relative paths, and traversal).
func isSafeLocalWindowsExePath(p string) bool {
	s := strings.TrimSpace(p)
	if len(s) < 3 {
		return false
	}
	// Reject UNC paths (\\server\share\...) and device/network prefixes (//...).
	if strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, `//`) {
		return false
	}
	// Require ASCII drive letter + ':' + path separator.
	c := s[0]
	isDrive := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
	if !isDrive || s[1] != ':' || (s[2] != '\\' && s[2] != '/') {
		return false
	}
	// Reject any ".." segment before cleaning.
	for _, seg := range strings.FieldsFunc(s[3:], func(r rune) bool { return r == '\\' || r == '/' }) {
		if seg == ".." {
			return false
		}
	}
	// Check executable basename (handle both backslash and slash on non-Windows test hosts).
	lastSep := strings.LastIndexAny(s, `\/`)
	base := s
	if lastSep >= 0 {
		base = s[lastSep+1:]
	}
	return strings.EqualFold(base, "AStudio.exe")
}
