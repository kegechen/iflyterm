package main

import (
	"path/filepath"
	"regexp"
	"strconv"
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
	Installed        bool
	Running          bool
	ExePath          string
	Version          string
	VersionSupported bool
}

var (
	astudioDetectLocalEnvFn = detectLocalAStudioEnv
	astudioLaunchLocalAppFn = launchLocalAStudioApp
	astudioSemverExtractRe  = regexp.MustCompile(`(?i)\bv?(\d+)\.(\d+)(?:\.(\d+))?(?:\.\d+)?`)
)

// parseAStudioSemver extracts the semantic (major, minor, patch) triple from version strings
// such as "3.8.7", "3.8.7.27", "v3.8.7-beta.1", or "AStudio 3.8.7".
func parseAStudioSemver(raw string) (major, minor, patch int, ok bool) {
	m := astudioSemverExtractRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) < 3 {
		return 0, 0, 0, false
	}
	maj, err1 := strconv.Atoi(m[1])
	min, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil {
		return 0, 0, 0, false
	}
	pat := 0
	if len(m) >= 4 && m[3] != "" {
		p, err3 := strconv.Atoi(m[3])
		if err3 != nil {
			return 0, 0, 0, false
		}
		pat = p
	}
	return maj, min, pat, true
}

// isAStudioVersionSupported reports whether raw satisfies the remote-control minimum
// requirement: >= 3.8.6 (inclusive).
func isAStudioVersionSupported(raw string) bool {
	maj, min, pat, ok := parseAStudioSemver(raw)
	if !ok {
		return false
	}
	if maj != 3 {
		return maj > 3
	}
	if min != 8 {
		return min > 8
	}
	return pat >= 6
}

func normalizeAStudioVersionString(raw string) string {
	maj, min, pat, ok := parseAStudioSemver(raw)
	if !ok {
		return ""
	}
	return strconv.Itoa(maj) + "." + strconv.Itoa(min) + "." + strconv.Itoa(pat)
}

func compareAStudioSemver(a, b string) int {
	aMaj, aMin, aPat, aOK := parseAStudioSemver(a)
	bMaj, bMin, bPat, bOK := parseAStudioSemver(b)
	if !aOK && !bOK {
		return 0
	}
	if aOK && !bOK {
		return 1
	}
	if !aOK && bOK {
		return -1
	}
	if aMaj != bMaj {
		if aMaj > bMaj {
			return 1
		}
		return -1
	}
	if aMin != bMin {
		if aMin > bMin {
			return 1
		}
		return -1
	}
	if aPat != bPat {
		if aPat > bPat {
			return 1
		}
		return -1
	}
	return 0
}

func computeLocalVersionSupported(installedOrRunning bool, version string) bool {
	if !installedOrRunning {
		return false
	}
	if strings.TrimSpace(version) == "" {
		// When a platform binary cannot expose a version string (e.g., portable Linux build),
		// avoid blocking detection; Windows/macOS always read version from PE/registry/Info.plist.
		return true
	}
	return isAStudioVersionSupported(version)
}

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
