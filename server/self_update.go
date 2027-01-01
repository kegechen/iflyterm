package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
)

var (
	// buildVersion and buildCommit are injected at build time via -ldflags.
	// Local source builds default to a SemVer prerelease (e.g. 0.8.0-dev) instead of
	// bare "dev" so they still participate in automatic upgrades to v0.8.0 and newer releases.
	buildVersion = "0.8.0-dev"
	buildCommit  = ""
)

const (
	updateRepoSlug              = "kegechen/iflyterm"
	updateAllowedDownloadPath   = "/" + updateRepoSlug + "/releases/download/"
	updateAllowedTagPathPrefix  = "/" + updateRepoSlug + "/releases/tag/"
	updateReleaseLatestURL      = "https://github.com/" + updateRepoSlug + "/releases/latest"
	updateReleaseLatestSumsURL  = "https://github.com/" + updateRepoSlug + "/releases/latest/download/SHA256SUMS.txt"
	updateReleaseAtomURL        = "https://github.com/" + updateRepoSlug + "/releases.atom"
	updateReleaseAPIURL         = "https://api.github.com/repos/" + updateRepoSlug + "/releases/latest"
	updateReleasesListAPIURL    = "https://api.github.com/repos/" + updateRepoSlug + "/releases?per_page=10"
	updateDefaultPrimaryProxy   = "https://gh.ifly.qzz.io/"
	updateReexecGuardEnv        = "IFLYTERM_REEXEC_GUARD"
	remoteUpgradeTriggerEnv     = "IFLYTERM_REMOTE_UPGRADE_TRIGGER"
	updateChannelEnvVar         = "IFLYTERM_UPDATE_CHANNEL"
	updateUnifiedLockName       = "update.lock"
	updateConfigFileName        = "update_config.json"
	updateConfigLockName        = "update_config.lock"

	updateChannelStable = "stable"
	updateChannelBeta   = "beta"

	updateCheckInterval            = 6 * time.Hour
	remoteUpgradeMinAutoCooldown   = 60 * time.Second
	remoteUpgradeMinManualCooldown = 15 * time.Second
	remoteUpgradeStaleTimeout      = 6 * time.Minute
	remoteUpgradePIDStartupTimeout = 30 * time.Second
	remoteUpgradeSucceededGrace    = 30 * time.Second
	remoteUpgradeUpToDateTTL       = 6 * time.Hour
	remoteUpgradeStateLockName     = "remote_upgrade_state.lock"
	maxReleaseMetadataSize         = 2 * 1024 * 1024   // 2 MiB
	maxReleaseAtomSize             = 512 * 1024        // 512 KiB
	maxChecksumsSize               = 256 * 1024        // 256 KiB
	maxSignatureSize               = 4 * 1024          // 4 KiB
	maxArchiveDownloadSize         = 128 * 1024 * 1024 // 128 MiB
	maxExtractedBinarySize         = 128 * 1024 * 1024 // 128 MiB
	maxPrereleaseProbeCandidates   = 3

	updateReleaseSignPrefix    = "iflyterm-ed25519-v1:"
	updateReleaseSignPubKeyB64 = "cKIE1abIjJqzQAgyp373t/kBeehxCXVhHfjS7y47ock="
)

var (
	// Overridable in unit tests to inject an ephemeral Ed25519 keypair or mock discovery endpoints.
	updateReleasePubKeyB64         = updateReleaseSignPubKeyB64
	updateReleaseLatestTargetURL   = updateReleaseLatestURL
	updateReleaseSumsTargetURL     = updateReleaseLatestSumsURL
	updateReleaseAtomTargetURL     = updateReleaseAtomURL
	updateReleasesListAPITargetURL = updateReleasesListAPIURL
	updatePublicProxies            = []string{
		"https://gh-proxy.com/",
		"https://ghfast.top/",
	}
	// Download failover & low-speed circuit-breaker thresholds (overridable in unit tests).
	downloadHeaderTimeoutFallback = 15 * time.Second
	downloadHeaderTimeoutFinal    = 30 * time.Second
	downloadLowSpeedWindow        = 15 * time.Second
	downloadCheckInterval         = 1 * time.Second
	downloadMinSpeedBps           = int64(24 * 1024) // 24 KiB/s; slower tiers cannot finish within budget
	downloadStallTimeoutFallback  = 12 * time.Second
	downloadStallTimeoutFinal     = 30 * time.Second
	downloadMaxTierDuration       = 90 * time.Second
	downloadMaxFinalTierDuration  = 3 * time.Minute
	safeStableReleaseTagRe        = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)
	safeBetaReleaseTagRe          = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(?:-(?:beta|rc)(?:\.[0-9]+)?)?$`)
	safeReleaseTagRe              = safeBetaReleaseTagRe

	stagedAPICacheMu sync.Mutex
	stagedAPICache   struct {
		metaPath         string
		metaModNano      int64
		metaSize         int64
		guardExists      bool
		guardModNano     int64
		guardSize        int64
		binPath          string
		binModNano       int64
		binSize          int64
		binSHA256        string
		curVer           string
		effectiveChannel string
		resultVer        string
	}

	remoteUpgradeMu        sync.Mutex
	spawnDetachedUpgradeFn = spawnDetachedUpgrade

	updateConfigMu   sync.Mutex
	autoUpdatePokeCh = make(chan struct{}, 1)

	localIfIPsMu        sync.Mutex
	localIfIPsCachedAt  time.Time
	localIfIPsCacheList []net.IP

	releasesListETagMu    sync.Mutex
	releasesListETagCache = make(map[string]releasesListETagEntry)

	errInvalidUpdateChannel = errors.New("无效的更新通道（仅支持 stable 或 beta）")
	errChannelLockedByEnv   = errors.New("服务端升级通道已由环境变量 IFLYTERM_UPDATE_CHANNEL 锁定")
)

type releasesListETagEntry struct {
	etag string
	tags []string
}

type updateChannelConfig struct {
	Channel      string `json:"channel"`
	UpdatedAt    string `json:"updated_at,omitempty"`
	UpdatedBy    string `json:"updated_by,omitempty"`
	SourceDevice string `json:"source_device,omitempty"`
}

type updateChannelUpdateResult struct {
	Channel        string
	Changed        bool
	LockedByEnv    bool
	CurrentVersion string
	CheckTriggered bool
}

type updateProxyTier struct {
	Prefix             string
	Label              string
	TrustedForMetadata bool
}

type releaseAssetInfo struct {
	VersionTag      string
	ReleaseNotes    string
	AssetName       string
	AssetRawURL     string
	AssetSize       int64
	SHA256RawURL    string
	SHA256SigRawURL string
	ExpectedSHA256  string
	CheckedVia      string
}

type stagedUpdateMeta struct {
	Version      string    `json:"version"`
	BinaryPath   string    `json:"binary_path"`
	BinarySHA256 string    `json:"binary_sha256"`
	AssetName    string    `json:"asset_name"`
	AssetSHA256  string    `json:"asset_sha256"`
	StagedAt     time.Time `json:"staged_at"`
}

type updateCheckState struct {
	LastCheckedAt time.Time `json:"last_checked_at"`
	LatestVersion string    `json:"latest_version,omitempty"`
	Channel       string    `json:"channel,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
}

type remoteUpgradeState struct {
	State         string    `json:"state"` // "running" | "succeeded" | "up_to_date" | "failed"
	FromVersion   string    `json:"from_version"`
	TargetVersion string    `json:"target_version,omitempty"`
	Error         string    `json:"error,omitempty"`
	PID           uint32    `json:"pid,omitempty"`
	StartedAt     time.Time `json:"started_at"`
	FinishedAt    time.Time `json:"finished_at,omitempty"`
}

func currentVersion() string {
	v := strings.TrimSpace(buildVersion)
	if v == "" {
		return "dev"
	}
	return v
}

func isDevVersion(v string) bool {
	s := strings.ToLower(strings.TrimSpace(v))
	return s == "" ||
		s == "dev" ||
		strings.HasPrefix(s, "dev-") ||
		strings.Contains(s, "voicebeta") ||
		strings.Contains(s, "-voice") ||
		strings.Contains(s, "+voice")
}

func normalizeUpdateChannel(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case updateChannelStable:
		return updateChannelStable, true
	case updateChannelBeta:
		return updateChannelBeta, true
	default:
		return "", false
	}
}

func isSafeReleaseTag(tag string) bool {
	if strings.ContainsAny(tag, "\r\n\x00") {
		return false
	}
	return safeBetaReleaseTagRe.MatchString(strings.TrimSpace(tag))
}

func isSafeReleaseTagForChannel(tag, channel string) bool {
	if strings.ContainsAny(tag, "\r\n\x00") {
		return false
	}
	t := strings.TrimSpace(tag)
	if ch, ok := normalizeUpdateChannel(channel); ok && ch == updateChannelBeta {
		return safeBetaReleaseTagRe.MatchString(t)
	}
	return safeStableReleaseTagRe.MatchString(t)
}

func parseSemverParts(raw string) ([3]int, []string, bool) {
	var out [3]int
	s := strings.TrimSpace(raw)
	if strings.ContainsAny(s, "/\\") || strings.Contains(s, "..") {
		return out, nil, false
	}
	if len(s) > 0 && (s[0] == 'v' || s[0] == 'V') {
		s = s[1:]
	}
	if plus := strings.IndexByte(s, '+'); plus >= 0 {
		s = s[:plus]
	}
	core := s
	var preParts []string
	if dash := strings.IndexByte(s, '-'); dash >= 0 {
		core = s[:dash]
		preStr := s[dash+1:]
		if preStr == "" {
			return out, nil, false
		}
		preParts = strings.Split(preStr, ".")
		for _, seg := range preParts {
			if seg == "" {
				return out, nil, false
			}
		}
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return out, nil, false
	}
	for i := 0; i < 3; i++ {
		if parts[i] == "" {
			return out, nil, false
		}
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return out, nil, false
		}
		out[i] = n
	}
	return out, preParts, true
}

func parseSemver(raw string) ([3]int, bool) {
	nums, _, ok := parseSemverParts(raw)
	return nums, ok
}

func hasSemverPrerelease(raw string) bool {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	dash := strings.IndexByte(s, '-')
	return dash >= 0 && dash < len(s)-1
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func compareNumericIdent(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// compareSemverFull implements SemVer 2.0 total ordering (major.minor.patch + prerelease identifiers).
// Returns (-1 | 0 | 1, true) when both inputs are valid SemVer strings, or (0, false) otherwise.
func compareSemverFull(a, b string) (int, bool) {
	na, preA, okA := parseSemverParts(a)
	nb, preB, okB := parseSemverParts(b)
	if !okA || !okB {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if na[i] != nb[i] {
			if na[i] > nb[i] {
				return 1, true
			}
			return -1, true
		}
	}
	// Formal release (no prerelease) is strictly greater than any prerelease of the same X.Y.Z.
	if len(preA) == 0 && len(preB) == 0 {
		return 0, true
	}
	if len(preA) == 0 {
		return 1, true
	}
	if len(preB) == 0 {
		return -1, true
	}
	minLen := len(preA)
	if len(preB) < minLen {
		minLen = len(preB)
	}
	for i := 0; i < minLen; i++ {
		sa, sb := preA[i], preB[i]
		numA, numB := isAllASCIIDigits(sa), isAllASCIIDigits(sb)
		switch {
		case numA && numB:
			if c := compareNumericIdent(sa, sb); c != 0 {
				return c, true
			}
		case numA && !numB:
			return -1, true // SemVer 2.0 §11.4.3: numeric < non-numeric
		case !numA && numB:
			return 1, true
		default:
			la, lb := strings.ToLower(sa), strings.ToLower(sb)
			if la != lb {
				if la > lb {
					return 1, true
				}
				return -1, true
			}
		}
	}
	if len(preA) != len(preB) {
		if len(preA) > len(preB) {
			return 1, true
		}
		return -1, true
	}
	return 0, true
}

func isNewerSemver(remote, current string) bool {
	cmp, ok := compareSemverFull(remote, current)
	return ok && cmp > 0
}

func isValidHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func isValidReleaseAssetURL(rawURL, tag, assetName string) bool {
	if !isSafeReleaseTag(tag) || assetName == "" || strings.ContainsAny(assetName, "/\\") || strings.Contains(assetName, "..") {
		return false
	}
	if strings.Contains(rawURL, "..") || strings.ContainsAny(rawURL, "\r\n\x00\\") {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") || !strings.EqualFold(u.Host, "github.com") {
		return false
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	wantPath := updateAllowedDownloadPath + tag + "/" + assetName
	return u.Path == wantPath && u.EscapedPath() == wantPath
}

// normalizeHTTPSProxyPrefix validates an HTTPS proxy prefix (rejecting non-HTTPS schemes,
// embedded credentials, query/fragment, or control characters).
func normalizeHTTPSProxyPrefix(raw string) (string, bool) {
	if strings.ContainsAny(raw, "\r\n\x00") {
		return "", false
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", true
	}
	low := strings.ToLower(s)
	if low == "direct" || low == "none" || low == "off" {
		return "", true
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return "", false
		}
	}
	if strings.Contains(low, "://") {
		if !strings.HasPrefix(low, "https://") {
			return "", false
		}
	} else {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || strings.TrimSpace(u.Host) == "" {
		return "", false
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	base := u.String()
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return base, true
}

func buildUpdateProxyTiers(customProxy string) ([]updateProxyTier, error) {
	rawPrimary := strings.TrimSpace(customProxy)
	if rawPrimary == "" {
		if envP, ok := os.LookupEnv("IFLYTERM_GH_PROXY"); ok {
			rawPrimary = strings.TrimSpace(envP)
		} else {
			rawPrimary = updateDefaultPrimaryProxy
		}
	}
	primary, ok := normalizeHTTPSProxyPrefix(rawPrimary)
	if !ok {
		return nil, fmt.Errorf("无效的 HTTPS 代理前缀: %q（仅允许 https:// 且不含用户名或查询参数）", rawPrimary)
	}

	var tiers []updateProxyTier
	seen := make(map[string]bool)
	if primary != "" {
		u, _ := url.Parse(primary)
		host := primary
		if u != nil && u.Host != "" {
			host = u.Host
		}
		key := strings.ToLower(primary)
		seen[key] = true
		// Security redline: only the official self-hosted CF Worker (and Direct GitHub)
		// are trusted for version discovery & SHA256SUMS.txt/.sig metadata; user custom
		// proxies accelerate large archive downloads only (preventing freeze/replay attacks).
		isOfficialPrimary := strings.EqualFold(primary, updateDefaultPrimaryProxy)
		tiers = append(tiers, updateProxyTier{
			Prefix:             primary,
			Label:              host + " 加速",
			TrustedForMetadata: isOfficialPrimary,
		})
		if !isOfficialPrimary {
			if defNorm, dok := normalizeHTTPSProxyPrefix(updateDefaultPrimaryProxy); dok && defNorm != "" {
				defKey := strings.ToLower(defNorm)
				if !seen[defKey] {
					seen[defKey] = true
					du, _ := url.Parse(defNorm)
					dhost := defNorm
					if du != nil && du.Host != "" {
						dhost = du.Host
					}
					tiers = append(tiers, updateProxyTier{
						Prefix:             defNorm,
						Label:              dhost + " 加速",
						TrustedForMetadata: true,
					})
				}
			}
		}
	}
	for _, pub := range updatePublicProxies {
		norm, ok := normalizeHTTPSProxyPrefix(pub)
		if !ok || norm == "" {
			continue
		}
		key := strings.ToLower(norm)
		if seen[key] {
			continue
		}
		seen[key] = true
		u, _ := url.Parse(norm)
		host := norm
		if u != nil && u.Host != "" {
			host = u.Host
		}
		tiers = append(tiers, updateProxyTier{
			Prefix:             norm,
			Label:              "公共代理 (" + host + ")",
			TrustedForMetadata: false,
		})
	}
	tiers = append(tiers, updateProxyTier{
		Prefix:             "",
		Label:              "GitHub 直连",
		TrustedForMetadata: true,
	})
	return tiers, nil
}

func buildUpdateTierURL(prefix, rawURL string) string {
	if prefix == "" {
		return rawURL
	}
	return prefix + rawURL
}

func checkHTTPSOnlyRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("重定向次数过多")
	}
	if !strings.EqualFold(req.URL.Scheme, "https") {
		return fmt.Errorf("拒绝降级重定向到非 HTTPS 地址: %s", req.URL.Scheme)
	}
	return nil
}

func newUpdateHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: checkHTTPSOnlyRedirect,
	}
}

func newUpdateDownloadHTTPClient() *http.Client {
	var tr http.RoundTripper
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		cloned := base.Clone()
		cloned.DialContext = (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext
		cloned.TLSHandshakeTimeout = 10 * time.Second
		cloned.ResponseHeaderTimeout = 0
		tr = cloned
	}
	return &http.Client{
		Transport:     tr,
		CheckRedirect: checkHTTPSOnlyRedirect,
	}
}

func platformArchiveSpec(goos, goarch, tag string) (assetName, archiveKind, binaryName string, err error) {
	if !isSafeReleaseTag(tag) {
		return "", "", "", fmt.Errorf("无效的发布版本号: %q", tag)
	}
	switch goos {
	case "windows":
		if goarch != "amd64" {
			return "", "", "", fmt.Errorf("暂不支持 %s/%s 自动升级", goos, goarch)
		}
		return fmt.Sprintf("iFlyTerm-server-%s-windows-amd64.zip", tag), "zip", "iflyterm.exe", nil
	case "linux":
		if goarch != "amd64" && goarch != "arm64" {
			return "", "", "", fmt.Errorf("暂不支持 %s/%s 自动升级", goos, goarch)
		}
		return fmt.Sprintf("iFlyTerm-server-%s-linux-%s.tar.gz", tag, goarch), "targz", "iflyterm", nil
	case "darwin":
		if goarch != "amd64" && goarch != "arm64" {
			return "", "", "", fmt.Errorf("暂不支持 %s/%s 自动升级", goos, goarch)
		}
		return fmt.Sprintf("iFlyTerm-server-%s-darwin-%s.tar.gz", tag, goarch), "targz", "iflyterm", nil
	default:
		return "", "", "", fmt.Errorf("暂不支持 %s/%s 自动升级", goos, goarch)
	}
}

// stateRootDirReadOnly computes the state root directory without creating directories or calling chmod.
func stateRootDirReadOnly() string {
	if envDir := strings.TrimSpace(os.Getenv("IFLYTERM_STATE_DIR")); envDir != "" {
		return envDir
	}
	if envDir := strings.TrimSpace(os.Getenv("WT_MIRROR_STATE_DIR")); envDir != "" {
		return envDir
	}
	if runtime.GOOS == "windows" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			home, _ := os.UserHomeDir()
			return filepath.Join(home, ".wt-mirror")
		}
		return filepath.Join(base, "wt-mirror")
	}
	home, _ := os.UserHomeDir()
	if strings.TrimSpace(home) == "" {
		if u, err := user.Current(); err == nil && strings.TrimSpace(u.HomeDir) != "" {
			home = u.HomeDir
		}
	}
	if strings.TrimSpace(home) == "" {
		return filepath.Join(os.TempDir(), fmt.Sprintf("iflyterm-%d", os.Geteuid()))
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "iFlyTerm")
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "iflyterm")
	}
	return filepath.Join(home, ".local", "state", "iflyterm")
}

func updatesDirReadOnly() string {
	return filepath.Join(stateRootDirReadOnly(), "updates")
}

func stagedMetaPathReadOnly() string {
	return filepath.Join(updatesDirReadOnly(), "staged.json")
}

func updatesDir() string {
	d := filepath.Join(stateRootDir(), "updates")
	_ = os.MkdirAll(d, 0700)
	_ = os.Chmod(d, 0700)
	return d
}

func stagedMetaPath() string {
	return filepath.Join(updatesDir(), "staged.json")
}

func checkStatePath() string {
	return filepath.Join(updatesDir(), "check_state.json")
}

func remoteUpgradeStatePathReadOnly() string {
	return filepath.Join(updatesDirReadOnly(), "remote_upgrade_state.json")
}

func remoteUpgradeStatePath() string {
	return filepath.Join(updatesDir(), "remote_upgrade_state.json")
}

func updateConfigPathReadOnly() string {
	return filepath.Join(updatesDirReadOnly(), updateConfigFileName)
}

func updateConfigPath() string {
	return filepath.Join(updatesDir(), updateConfigFileName)
}

func withUpdateConfigLock(fn func()) bool {
	lockPath := filepath.Join(updatesDir(), updateConfigLockName)
	var unlock func()
	for i := 0; i < 20; i++ {
		if u, ok := tryAcquireOSFileLock(lockPath); ok {
			unlock = u
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if unlock != nil {
		defer unlock()
		fn()
		return true
	}
	return false
}

func resolveEnvUpdateChannel() (string, bool) {
	raw := strings.TrimSpace(os.Getenv(updateChannelEnvVar))
	if raw == "" {
		return "", false
	}
	return normalizeUpdateChannel(raw)
}

func loadUpdateChannelConfig() updateChannelConfig {
	cfg := updateChannelConfig{Channel: updateChannelStable}
	raw, err := os.ReadFile(updateConfigPathReadOnly())
	if err != nil {
		return cfg
	}
	var parsed updateChannelConfig
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return cfg
	}
	if ch, ok := normalizeUpdateChannel(parsed.Channel); ok {
		parsed.Channel = ch
		return parsed
	}
	parsed.Channel = updateChannelStable
	return parsed
}

// resolveEffectiveUpdateChannel resolves the active update channel following strict priority:
//  1. CLI one-shot flag (--channel / --prerelease)
//  2. Environment variable IFLYTERM_UPDATE_CHANNEL (locks remote writes)
//  3. Persisted updates/update_config.json
//  4. Default "stable"
func resolveEffectiveUpdateChannel(cliChannel string) (effective, persisted string, lockedByEnv bool, cfg updateChannelConfig) {
	cfg = loadUpdateChannelConfig()
	persisted = cfg.Channel
	if persisted == "" {
		persisted = updateChannelStable
		cfg.Channel = persisted
	}
	if envCh, locked := resolveEnvUpdateChannel(); locked {
		lockedByEnv = true
		effective = envCh
	} else {
		effective = persisted
	}
	if cliCh, ok := normalizeUpdateChannel(cliChannel); ok {
		effective = cliCh
	}
	return effective, persisted, lockedByEnv, cfg
}

func sanitizeUpdateChannelSource(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "mobile_sync", "web_ui", "cli":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "api"
	}
}

func sanitizeUpdateDeviceLabel(raw string) string {
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(raw) {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		count++
		if count >= 32 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func pokeAutoUpdateLoop() {
	select {
	case autoUpdatePokeCh <- struct{}{}:
	default:
	}
}

func clearUpToDateRemoteUpgradeState() {
	_ = withRemoteUpgradeStateLock(func() {
		st, ok := loadRemoteUpgradeState()
		if !ok {
			return
		}
		if st.State == "up_to_date" {
			_ = os.Remove(remoteUpgradeStatePath())
		}
	})
}

func invalidateStagedAPICache() {
	stagedAPICacheMu.Lock()
	stagedAPICache.metaPath = ""
	stagedAPICache.resultVer = ""
	stagedAPICacheMu.Unlock()
}

// setUpdateChannel atomically updates updates/update_config.json (0600) and executes
// channel-transition side effects:
//   - -> beta: clears check_state.LastCheckedAt and stale up_to_date state; pokes auto-update loop only when triggerCheck is true.
//   - -> stable: clears any uninstalled prerelease staged.json without ever downgrading a running beta.
func setUpdateChannel(newChannel, source, deviceLabel string, triggerCheck bool) (updateChannelUpdateResult, error) {
	ch, ok := normalizeUpdateChannel(newChannel)
	if !ok {
		return updateChannelUpdateResult{}, errInvalidUpdateChannel
	}
	updateConfigMu.Lock()
	defer updateConfigMu.Unlock()

	curVer := currentVersion()
	if envCh, locked := resolveEnvUpdateChannel(); locked {
		return updateChannelUpdateResult{
			Channel:        envCh,
			Changed:        false,
			LockedByEnv:    true,
			CurrentVersion: curVer,
		}, errChannelLockedByEnv
	}

	normSource := sanitizeUpdateChannelSource(source)
	normDevice := sanitizeUpdateDeviceLabel(deviceLabel)

	var changed bool
	var writeErr error
	writeFn := func() {
		prev := loadUpdateChannelConfig()
		changed = prev.Channel != ch
		next := updateChannelConfig{
			Channel:      ch,
			UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
			UpdatedBy:    normSource,
			SourceDevice: normDevice,
		}
		raw, merr := json.MarshalIndent(next, "", "  ")
		if merr != nil {
			writeErr = merr
			return
		}
		writeErr = atomicWriteFile(updateConfigPath(), append(raw, '\n'))
	}
	if !withUpdateConfigLock(writeFn) {
		writeFn()
	}
	if writeErr != nil {
		return updateChannelUpdateResult{}, writeErr
	}

	invalidateStagedAPICache()
	checkTriggered := false
	if ch == updateChannelBeta {
		if changed || triggerCheck {
			st := loadCheckState()
			st.LastCheckedAt = time.Time{}
			st.Channel = updateChannelBeta
			saveCheckState(st)
			clearUpToDateRemoteUpgradeState()
		}
		if triggerCheck {
			pokeAutoUpdateLoop()
			checkTriggered = true
		}
	} else {
		// Switching back to stable clears any uninstalled prerelease staged binary;
		// an already-running beta binary is NEVER downgraded.
		if unlock, locked := acquireGuardLockWithRetry(guardLockTimeout); locked {
			curEff, _, _, _ := resolveEffectiveUpdateChannel("")
			if curEff == updateChannelStable {
				if meta, mok := loadStagedMeta(); mok && hasSemverPrerelease(meta.Version) {
					clearStagedUpdateLocked()
				}
			}
			unlock()
			invalidateStagedAPICache()
		}
	}

	return updateChannelUpdateResult{
		Channel:        ch,
		Changed:        changed,
		LockedByEnv:    false,
		CurrentVersion: curVer,
		CheckTriggered: checkTriggered,
	}, nil
}

func parseRequestAddrIP(rawAddr string) net.IP {
	s := strings.TrimSpace(rawAddr)
	if s == "" {
		return nil
	}
	host, _, err := net.SplitHostPort(s)
	if err != nil {
		host = s
	}
	return net.ParseIP(strings.Trim(strings.TrimSpace(host), "[]"))
}

func isLocalHostInterfaceIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	localIfIPsMu.Lock()
	if time.Since(localIfIPsCachedAt) > 30*time.Second || localIfIPsCacheList == nil {
		addrs, err := net.InterfaceAddrs()
		if err == nil {
			ips := make([]net.IP, 0, len(addrs))
			for _, a := range addrs {
				switch v := a.(type) {
				case *net.IPNet:
					if v.IP != nil {
						ips = append(ips, v.IP)
					}
				case *net.IPAddr:
					if v.IP != nil {
						ips = append(ips, v.IP)
					}
				}
			}
			localIfIPsCacheList = ips
			localIfIPsCachedAt = time.Now()
		}
	}
	cached := localIfIPsCacheList
	localIfIPsMu.Unlock()
	for _, localIP := range cached {
		if localIP.Equal(ip) {
			return true
		}
	}
	return false
}

func isSelfHostOriginatingRequest(r *http.Request) bool {
	if r == nil {
		return true
	}
	remoteIP := parseRequestAddrIP(r.RemoteAddr)
	if remoteIP == nil {
		return false
	}
	if remoteIP.IsLoopback() {
		return true
	}
	if localAddr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && localAddr != nil {
		if localIP := parseRequestAddrIP(localAddr.String()); localIP != nil && localIP.Equal(remoteIP) {
			return true
		}
	}
	return isLocalHostInterfaceIP(remoteIP)
}

func isRemotePrivateClientNotSelf(r *http.Request) bool {
	if r == nil {
		return false
	}
	if !isDirectRemoteClientAddr(r.RemoteAddr) {
		return false
	}
	if isSelfHostOriginatingRequest(r) {
		return false
	}
	// Browser requests carrying Origin / Sec-Fetch-Site must authenticate via verified
	// browser session (iflyterm_ui_sid) + same-origin check rather than private IP alone.
	if strings.TrimSpace(r.Header.Get("Origin")) != "" ||
		strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")) != "" {
		return false
	}
	return true
}

func isCrossSiteBrowserRequest(r *http.Request) bool {
	if r == nil {
		return true
	}
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs == "cross-site" {
		return true
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || r.Host == "" || !strings.EqualFold(u.Host, r.Host) {
			return true
		}
	}
	return false
}

// isAllowedUpdateChannelWriter enforces Fail-Closed authorization for modifying the host's
// update channel or triggering remote server upgrades:
//   - DENY public temporary WebGateway (RelayTransportWeb) and unknown relay transports with 403
//   - DENY local Agent/CLI/MCP callers (X-IFlyTerm-Client) and cross-site browser CSRF with 403
//   - DENY self-host connections via loopback OR host LAN/Tailscale interface IPs unless backed by
//     loopback admin CLI header or verified memory-only browser session (iflyterm_ui_sid)
//   - ALLOW paired mobile mTLS, authenticated remote LAN/Tailscale mobile (non-self IP),
//     loopback admin CLI, and verified same-origin local desktop browser (iflyterm_ui_sid).
func isAllowedUpdateChannelWriter(r *http.Request, uiNonces *fedUINonceManager) (allowed bool, code, errMsg string) {
	if r == nil {
		return false, "forbidden", "无效请求"
	}
	if ra, ok := RelayAuthFromContext(r.Context()); ok {
		if ra.IsWebGateway() || ra.Transport == RelayTransportWeb {
			return false, "remote_web_forbidden", "公网临时网页会话仅支持查看更新通道，禁止修改宿主机更新通道"
		}
		if ra.IsMobileMTLS() {
			return true, "", ""
		}
		return false, "forbidden", "当前中转会话无权修改宿主机更新通道"
	}
	if isAgentClientRequest(r) {
		return false, "forbidden", "禁止 Agent/CLI 调用修改宿主机更新通道"
	}
	if isCrossSiteBrowserRequest(r) {
		return false, "forbidden", "拒绝跨站请求修改宿主机更新通道"
	}
	if verifyLoopbackAdminHeader(r) {
		return true, "", ""
	}
	if isRemotePrivateClientNotSelf(r) {
		return true, "", ""
	}
	if isVerifiedHumanBrowserOrMobile(r, uiNonces) {
		return true, "", ""
	}
	return false, "forbidden", "仅已配对移动端或本机桌面浏览器会话可修改更新通道"
}

func handleServerUpdateChannelHTTP(
	w http.ResponseWriter,
	r *http.Request,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	uiNonces *fedUINonceManager,
) {
	if checkAuth != nil && !checkAuth(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	// Enforce Fail-Closed 403 for all non-GET/HEAD methods arriving over RelayTransportWeb
	// before method dispatch so PUT/DELETE/PATCH match web_proxy.go behavior identically.
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if ra, ok := RelayAuthFromContext(r.Context()); ok && (ra.IsWebGateway() || ra.Transport == RelayTransportWeb) {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  "remote_web_forbidden",
				"error": "公网临时网页会话仅支持查看更新通道，禁止修改宿主机更新通道",
			})
			return
		}
	}

	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		eff, persisted, locked, cfg := resolveEffectiveUpdateChannel("")
		autoEnabled, _ := isAutoUpdateEnabled()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                  true,
			"channel":             eff,
			"persisted_channel":   persisted,
			"locked_by_env":       locked,
			"updated_at":          cfg.UpdatedAt,
			"updated_by":          cfg.UpdatedBy,
			"current_version":     currentVersion(),
			"auto_update_enabled": autoEnabled,
		})
		return

	case http.MethodPost:
		if ok, code, errMsg := isAllowedUpdateChannelWriter(r, uiNonces); !ok {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  code,
				"error": errMsg,
			})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 2048)
		var req struct {
			Channel      string `json:"channel"`
			TriggerCheck bool   `json:"trigger_check"`
			Source       string `json:"source"`
			DeviceLabel  string `json:"device_label"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  "invalid_json",
				"error": "无效的 JSON 请求体",
			})
			return
		}
		res, err := setUpdateChannel(req.Channel, req.Source, req.DeviceLabel, req.TriggerCheck)
		if err != nil {
			if errors.Is(err, errInvalidUpdateChannel) {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":    false,
					"code":  "invalid_channel",
					"error": err.Error(),
				})
				return
			}
			if errors.Is(err, errChannelLockedByEnv) {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":            false,
					"code":          "channel_locked_by_env",
					"error":         err.Error(),
					"channel":       res.Channel,
					"locked_by_env": true,
				})
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  "persist_failed",
				"error": err.Error(),
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":              true,
			"channel":         res.Channel,
			"changed":         res.Changed,
			"locked_by_env":   false,
			"current_version": res.CurrentVersion,
			"check_triggered": res.CheckTriggered,
		})
		return

	default:
		http.Error(w, "GET or POST only", http.StatusMethodNotAllowed)
		return
	}
}

func loadRemoteUpgradeState() (remoteUpgradeState, bool) {
	var st remoteUpgradeState
	raw, err := os.ReadFile(remoteUpgradeStatePathReadOnly())
	if err != nil {
		return st, false
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, false
	}
	st.State = strings.TrimSpace(st.State)
	if st.State == "" {
		return st, false
	}
	return st, true
}

func withRemoteUpgradeStateLock(fn func()) bool {
	lockPath := filepath.Join(updatesDir(), remoteUpgradeStateLockName)
	var unlock func()
	for i := 0; i < 20; i++ {
		if u, ok := tryAcquireOSFileLock(lockPath); ok {
			unlock = u
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if unlock != nil {
		defer unlock()
		fn()
		return true
	}
	return false
}

func saveRemoteUpgradeStateLocked(st remoteUpgradeState) {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(remoteUpgradeStatePath(), append(data, '\n'))
}

func saveRemoteUpgradeState(st remoteUpgradeState) {
	if !withRemoteUpgradeStateLock(func() {
		saveRemoteUpgradeStateLocked(st)
	}) {
		// Best-effort atomic fallback if lock is momentarily contended.
		saveRemoteUpgradeStateLocked(st)
	}
}

func truncateRemoteUpgradeErr(msg string) string {
	s := strings.TrimSpace(msg)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	runes := []rune(s)
	if len(runes) > 160 {
		return string(runes[:160]) + "…"
	}
	return s
}

// normalizeRemoteUpgradeState resolves stale "running" states (dead PID, PID-0 startup failure,
// or exceeded timeout), stale "succeeded" states that never restarted onto the new version,
// and clears obsolete records after the server has already upgraded to a newer version.
func normalizeRemoteUpgradeState(st remoteUpgradeState, curVer string, now time.Time) (remoteUpgradeState, bool, bool) {
	if st.FromVersion != "" && isNewerSemver(curVer, st.FromVersion) {
		return remoteUpgradeState{}, false, false
	}
	if st.TargetVersion != "" && !isDevVersion(curVer) && !isNewerSemver(st.TargetVersion, curVer) && st.State != "up_to_date" {
		return remoteUpgradeState{}, false, false
	}
	recoveredStale := false
	if st.State == "running" {
		missingStart := st.StartedAt.IsZero()
		staleByTime := !missingStart && now.Sub(st.StartedAt) > remoteUpgradeStaleTimeout
		pidZeroTimeout := st.PID == 0 && !missingStart && now.Sub(st.StartedAt) > remoteUpgradePIDStartupTimeout
		deadPID := st.PID != 0 && !isProcessAlive(st.PID) && (missingStart || now.Sub(st.StartedAt) > 3*time.Second)
		if missingStart || staleByTime || pidZeroTimeout || deadPID {
			recoveredStale = true
			st.State = "failed"
			if strings.TrimSpace(st.Error) == "" {
				switch {
				case missingStart:
					st.Error = "服务端升级状态异常，请重试或手动执行 iflyterm upgrade"
				case staleByTime:
					st.Error = "服务端升级超时未完成，请在电脑端手动执行 iflyterm upgrade"
				case pidZeroTimeout:
					st.Error = "服务端升级进程启动超时，请在电脑端手动执行 iflyterm upgrade"
				default:
					st.Error = "服务端升级进程提前退出，请在电脑端手动执行 iflyterm upgrade"
				}
			}
			// Derive FinishedAt from StartedAt (not live `now`) so recovered stale states
			// never cause a permanent cooldown deadlock on future retries.
			if staleByTime && !missingStart {
				st.FinishedAt = st.StartedAt.Add(remoteUpgradeStaleTimeout)
			} else if !missingStart {
				st.FinishedAt = st.StartedAt
			}
		}
	} else if st.State == "succeeded" && (st.FinishedAt.IsZero() || now.Sub(st.FinishedAt) > remoteUpgradeSucceededGrace) {
		recoveredStale = true
		st.State = "failed"
		if strings.TrimSpace(st.Error) == "" {
			st.Error = "新版本已安装，旧服务未能自动重启，请在电脑端手动重启 web 服务"
		}
	}
	if st.State == "up_to_date" && !st.FinishedAt.IsZero() && now.Sub(st.FinishedAt) > remoteUpgradeUpToDateTTL {
		return remoteUpgradeState{}, false, false
	}
	return st, true, recoveredStale
}

// remoteUpgradeSummaryForAPI returns the current remote-upgrade status for /api/agy/conversations.
func remoteUpgradeSummaryForAPI() (state, targetVer, errMsg string) {
	st, ok := loadRemoteUpgradeState()
	if !ok {
		return "", "", ""
	}
	norm, valid, _ := normalizeRemoteUpgradeState(st, currentVersion(), time.Now().UTC())
	if !valid {
		return "", "", ""
	}
	return norm.State, norm.TargetVersion, norm.Error
}

// triggerRemoteServerUpgrade validates guards/cooldown and launches a detached `iflyterm upgrade`
// process so the running web daemon can be upgraded safely without killing the upgrader mid-restart.
func triggerRemoteServerUpgrade(manual bool) (status, errMsg, curVer, targetVer string) {
	remoteUpgradeMu.Lock()
	defer remoteUpgradeMu.Unlock()

	curVer = currentVersion()
	if isDevVersion(curVer) {
		return "dev_skipped", "", curVer, ""
	}
	enabled, _ := isAutoUpdateEnabled()
	if !manual && !enabled {
		return "disabled", "服务端已禁用自动升级 (IFLYTERM_AUTO_UPDATE=0)", curVer, ""
	}

	now := time.Now().UTC()
	cooldown := remoteUpgradeMinAutoCooldown
	if manual {
		cooldown = remoteUpgradeMinManualCooldown
	}
	if prev, ok := loadRemoteUpgradeState(); ok {
		if norm, valid, recoveredStale := normalizeRemoteUpgradeState(prev, curVer, now); valid {
			if recoveredStale {
				// Persist recovered stale failure once so future polls don't re-derive it,
				// and allow this trigger to proceed immediately instead of deadlocking in cooldown.
				saveRemoteUpgradeState(norm)
			} else {
				if norm.State == "running" || norm.State == "succeeded" {
					return "in_progress", "", curVer, norm.TargetVersion
				}
				if !manual && norm.State == "up_to_date" {
					return "up_to_date", "", curVer, norm.TargetVersion
				}
				lastTs := norm.FinishedAt
				if lastTs.IsZero() {
					lastTs = norm.StartedAt
				}
				if !lastTs.IsZero() && now.Sub(lastTs) < cooldown {
					if norm.State == "up_to_date" {
						return "up_to_date", "", curVer, norm.TargetVersion
					}
					return "cooldown", norm.Error, curVer, norm.TargetVersion
				}
			}
		}
	}

	targetExe, err := resolveCurrentExecutable()
	if err != nil {
		msg := truncateRemoteUpgradeErr(fmt.Sprintf("无法定位服务端程序: %v", err))
		saveRemoteUpgradeState(remoteUpgradeState{
			State:       "failed",
			FromVersion: curVer,
			Error:       msg,
			StartedAt:   now,
			FinishedAt:  now,
		})
		return "failed", msg, curVer, ""
	}

	// Persist "running" before spawning so fast-exiting helpers and concurrent polls see a consistent state.
	initial := remoteUpgradeState{
		State:       "running",
		FromVersion: curVer,
		StartedAt:   now,
	}
	saveRemoteUpgradeState(initial)

	pid, err := spawnDetachedUpgradeFn(targetExe)
	if err != nil {
		msg := truncateRemoteUpgradeErr(fmt.Sprintf("启动服务端升级进程失败: %v", err))
		saveRemoteUpgradeState(remoteUpgradeState{
			State:       "failed",
			FromVersion: curVer,
			Error:       msg,
			StartedAt:   now,
			FinishedAt:  time.Now().UTC(),
		})
		return "failed", msg, curVer, ""
	}
	if pid != 0 {
		// Serialize PID writeback with child state writes via OS file lock to eliminate TOCTOU races.
		// If the lock cannot be acquired, skip PID writeback rather than risking an unserialized overwrite.
		_ = withRemoteUpgradeStateLock(func() {
			if latest, ok := loadRemoteUpgradeState(); ok &&
				latest.State == "running" &&
				latest.StartedAt.Equal(now) &&
				latest.PID == 0 {
				latest.PID = pid
				saveRemoteUpgradeStateLocked(latest)
			}
		})
	}
	return "started", "", curVer, ""
}

func handleServerUpgradeHTTP(w http.ResponseWriter, r *http.Request, checkAuth func(http.ResponseWriter, *http.Request) bool) {
	handleServerUpgradeHTTPWithUI(w, r, checkAuth, nil)
}

func handleServerUpgradeHTTPWithUI(
	w http.ResponseWriter,
	r *http.Request,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	uiNonces *fedUINonceManager,
) {
	if checkAuth != nil && !checkAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	// Unconditionally enforce write authorization before parsing body or triggering upgrade
	// (prevents omitting `channel` from bypassing Agent/CLI, loopback Bearer, self-host IP,
	// cross-site CSRF, or RelayTransportWeb restrictions).
	if uiNonces != nil {
		if allowed, code, errMsg := isAllowedUpdateChannelWriter(r, uiNonces); !allowed {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  code,
				"error": errMsg,
			})
			return
		}
	} else {
		if ra, ok := RelayAuthFromContext(r.Context()); ok {
			if ra.IsWebGateway() || ra.Transport == RelayTransportWeb {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":    false,
					"code":  "remote_web_forbidden",
					"error": "公网临时网页会话禁止触发服务端升级",
				})
				return
			}
			if !ra.IsMobileMTLS() {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":    false,
					"code":  "forbidden",
					"error": "当前中转会话无权触发服务端升级",
				})
				return
			}
		} else if isAgentClientRequest(r) || isCrossSiteBrowserRequest(r) || (isSelfHostOriginatingRequest(r) && !verifyLoopbackAdminHeader(r)) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  "forbidden",
				"error": "无权触发服务端升级",
			})
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var req struct {
		Manual  bool   `json:"manual"`
		Channel string `json:"channel,omitempty"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
	}
	if strings.TrimSpace(req.Channel) != "" {
		wantCh, ok := normalizeUpdateChannel(req.Channel)
		if !ok {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  "invalid_channel",
				"error": errInvalidUpdateChannel.Error(),
			})
			return
		}
		if allowed, code, errMsg := isAllowedUpdateChannelWriter(r, uiNonces); !allowed {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"code":  code,
				"error": errMsg,
			})
			return
		}
		effCh, persistedCh, lockedByEnv, _ := resolveEffectiveUpdateChannel("")
		if lockedByEnv {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":            false,
				"code":          "channel_locked_by_env",
				"error":         errChannelLockedByEnv.Error(),
				"channel":       effCh,
				"locked_by_env": true,
			})
			return
		}
		if persistedCh != wantCh {
			if res, serr := setUpdateChannel(wantCh, "api", "", false); serr != nil {
				if errors.Is(serr, errChannelLockedByEnv) {
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"ok":            false,
						"code":          "channel_locked_by_env",
						"error":         serr.Error(),
						"channel":       res.Channel,
						"locked_by_env": true,
					})
					return
				}
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":    false,
					"code":  "persist_failed",
					"error": serr.Error(),
				})
				return
			}
		}
	}
	status, errMsg, curVer, targetVer := triggerRemoteServerUpgrade(req.Manual)
	ok := status == "started" || status == "in_progress" || status == "up_to_date" || status == "dev_skipped"
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	resp := map[string]any{
		"ok":              ok,
		"status":          status,
		"current_version": curVer,
	}
	if targetVer != "" {
		resp["target_version"] = targetVer
	}
	if errMsg != "" {
		resp["error"] = errMsg
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func loadCheckState() updateCheckState {
	var st updateCheckState
	raw, err := os.ReadFile(filepath.Join(updatesDirReadOnly(), "check_state.json"))
	if err != nil {
		return st
	}
	_ = json.Unmarshal(raw, &st)
	return st
}

func saveCheckState(st updateCheckState) {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(checkStatePath(), append(data, '\n'))
}

// saveCLICheckStateIfNotOverride persists check_state.json (with Channel) for CLI upgrades,
// skipping writeback when a one-shot --channel / --prerelease flag overrides the standing channel
// so the standing channel's 6h auto-update throttle and latest-version record are not polluted.
func saveCLICheckStateIfNotOverride(cliChannel, effectiveChannel, baseChannel, latestVersion string) {
	if strings.TrimSpace(cliChannel) != "" && effectiveChannel != baseChannel {
		return
	}
	st := loadCheckState()
	st.LastCheckedAt = time.Now().UTC()
	st.Channel = effectiveChannel
	st.LatestVersion = latestVersion
	st.LastError = ""
	saveCheckState(st)
}

func loadStagedMeta() (stagedUpdateMeta, bool) {
	var meta stagedUpdateMeta
	raw, err := os.ReadFile(stagedMetaPathReadOnly())
	if err != nil {
		return meta, false
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return meta, false
	}
	if !isSafeReleaseTag(meta.Version) || meta.BinaryPath == "" || !isValidHexSHA256(meta.BinarySHA256) {
		return meta, false
	}
	return meta, true
}

func isDirectChildOfDir(filePath, dirPath string) bool {
	if strings.TrimSpace(filePath) == "" || strings.TrimSpace(dirPath) == "" {
		return false
	}
	cleanFile := filepath.Clean(filePath)
	cleanDir := filepath.Clean(dirPath)
	if !sameCleanDir(filepath.Dir(cleanFile), cleanDir) {
		return false
	}
	base := filepath.Base(cleanFile)
	if base == "" || base == "." || base == ".." {
		return false
	}
	// Resolve symlinks on directory and file to prevent symlink/junction traversal.
	resolvedDir, err := filepath.EvalSymlinks(cleanDir)
	if err != nil {
		return false
	}
	resolvedFile, err := filepath.EvalSymlinks(cleanFile)
	if err != nil {
		return false
	}
	return sameCleanDir(filepath.Dir(filepath.Clean(resolvedFile)), filepath.Clean(resolvedDir))
}

func clearStagedUpdateLocked() {
	updDir := updatesDirReadOnly()
	if meta, ok := loadStagedMeta(); ok {
		if isDirectChildOfDir(meta.BinaryPath, updDir) {
			_ = os.Remove(meta.BinaryPath)
		}
	}
	_ = os.Remove(stagedMetaPathReadOnly())
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// verifyStagedBinary checks strict direct-child containment (with EvalSymlinks) and SHA-256 integrity.
func verifyStagedBinary(meta stagedUpdateMeta) bool {
	if !isSafeReleaseTag(meta.Version) || meta.BinaryPath == "" || !isValidHexSHA256(meta.BinarySHA256) {
		return false
	}
	updDir := updatesDirReadOnly()
	if verifySecureUpdatesDir(updDir) != nil {
		return false
	}
	if !isDirectChildOfDir(meta.BinaryPath, updDir) {
		return false
	}
	fi, err := os.Lstat(meta.BinaryPath)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > maxExtractedBinarySize {
		return false
	}
	got, err := sha256File(meta.BinaryPath)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(got)), []byte(strings.ToLower(meta.BinarySHA256))) == 1
}

// acquireUpdateLock acquires a kernel-managed non-blocking exclusive lock under updatesDir.
func acquireUpdateLock(name string) (func(), bool) {
	lockPath := filepath.Join(updatesDir(), name)
	return tryAcquireOSFileLock(lockPath)
}

func parseReleaseAPIJSON(body []byte, checkedVia, goos, goarch string) (*releaseAssetInfo, error) {
	return parseReleaseAPIJSONForChannel(body, checkedVia, goos, goarch, updateChannelStable)
}

func parseReleaseAPIJSONForChannel(body []byte, checkedVia, goos, goarch, channel string) (*releaseAssetInfo, error) {
	var raw struct {
		TagName string `json:"tag_name"`
		Body    string `json:"body"`
		Draft   bool   `json:"draft"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
			Size               int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	if raw.Draft {
		return nil, errors.New("忽略草稿 Release")
	}
	tag := strings.TrimSpace(raw.TagName)
	if !isSafeReleaseTagForChannel(tag, channel) {
		return nil, fmt.Errorf("无效的发布版本号: %q", tag)
	}
	wantAsset, _, _, err := platformArchiveSpec(goos, goarch, tag)
	if err != nil {
		return nil, err
	}

	info := &releaseAssetInfo{
		VersionTag:   tag,
		ReleaseNotes: strings.TrimSpace(raw.Body),
		CheckedVia:   checkedVia,
	}
	for _, a := range raw.Assets {
		name := strings.TrimSpace(a.Name)
		dlURL := strings.TrimSpace(a.BrowserDownloadURL)
		if strings.EqualFold(name, wantAsset) && isValidReleaseAssetURL(dlURL, tag, wantAsset) {
			info.AssetName = wantAsset
			info.AssetRawURL = dlURL
			info.AssetSize = a.Size
		} else if strings.EqualFold(name, "SHA256SUMS.txt") && isValidReleaseAssetURL(dlURL, tag, "SHA256SUMS.txt") {
			info.SHA256RawURL = dlURL
		} else if strings.EqualFold(name, "SHA256SUMS.txt.sig") && isValidReleaseAssetURL(dlURL, tag, "SHA256SUMS.txt.sig") {
			info.SHA256SigRawURL = dlURL
		}
	}
	if info.AssetRawURL == "" {
		return nil, fmt.Errorf("Release %s 中未找到当前平台安装包 %s", tag, wantAsset)
	}
	if info.SHA256RawURL == "" {
		return nil, fmt.Errorf("Release %s 缺少 SHA256SUMS.txt 校验文件", tag)
	}
	if info.SHA256SigRawURL == "" {
		return nil, fmt.Errorf("Release %s 缺少 SHA256SUMS.txt.sig 签名文件", tag)
	}
	return info, nil
}

// verifySHA256SumsSignature verifies the detached Ed25519 signature over SHA256SUMS.txt
// against the pinned release signing public key (Fail-Closed).
func verifySHA256SumsSignature(sumsBytes, sigBytes []byte) error {
	pubRaw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(updateReleasePubKeyB64))
	if err != nil || len(pubRaw) != ed25519.PublicKeySize {
		return errors.New("内置发布签名公钥配置无效")
	}
	sigLine := strings.TrimSpace(string(sigBytes))
	if !strings.HasPrefix(sigLine, updateReleaseSignPrefix) {
		return errors.New("SHA256SUMS.txt.sig 格式无效（缺少签名版本前缀）")
	}
	sigB64 := strings.TrimSpace(strings.TrimPrefix(sigLine, updateReleaseSignPrefix))
	sigRaw, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sigRaw) != ed25519.SignatureSize {
		return errors.New("SHA256SUMS.txt.sig 签名解码失败或长度异常")
	}
	if !ed25519.Verify(ed25519.PublicKey(pubRaw), sumsBytes, sigRaw) {
		return errors.New("SHA256SUMS.txt Ed25519 签名校验失败，拒绝安装疑似被篡改的更新")
	}
	return nil
}

func parseSHA256Sums(content, targetAsset string) (string, bool) {
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		digest := strings.ToLower(strings.TrimSpace(fields[0]))
		name := strings.TrimPrefix(strings.TrimSpace(fields[len(fields)-1]), "*")
		name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
		if strings.EqualFold(name, targetAsset) && isValidHexSHA256(digest) {
			return digest, true
		}
	}
	return "", false
}

func isRedirectStatusCode(code int) bool {
	switch code {
	case http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func isRateLimitedHTTPResponse(resp *http.Response, body []byte) bool {
	if resp == nil {
		return false
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if resp.StatusCode == http.StatusForbidden {
		if strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining")) == "0" {
			return true
		}
		if strings.Contains(strings.ToLower(string(body)), "rate limit") {
			return true
		}
	}
	return false
}

func formatUpdateHTTPStatusError(tierLabel string, resp *http.Response, body []byte) error {
	if isRateLimitedHTTPResponse(resp, body) {
		return fmt.Errorf("%s 触发 GitHub API 限流 (HTTP %d)", tierLabel, resp.StatusCode)
	}
	return fmt.Errorf("%s 返回 HTTP %d", tierLabel, resp.StatusCode)
}

func isAllowedLocationHost(host string, allowedHosts []string) bool {
	if strings.EqualFold(host, "github.com") {
		return true
	}
	if u, err := url.Parse(updateDefaultPrimaryProxy); err == nil && u.Host != "" && strings.EqualFold(host, u.Host) {
		return true
	}
	for _, allowed := range allowedHosts {
		if allowed != "" && strings.EqualFold(host, allowed) {
			return true
		}
	}
	return false
}

// parseReleaseTagFromLocation validates a 3xx Location header returned by /releases/latest
// (supporting direct github.com URLs, CF Worker rewritten URLs, proxy-prefixed URLs, and
// same-origin relative paths) and strictly extracts a safe release tag for updateRepoSlug.
func parseReleaseTagFromLocation(rawLocation string, allowedHosts ...string) (string, error) {
	loc := strings.TrimSpace(rawLocation)
	if loc == "" {
		return "", errors.New("重定向响应缺少 Location 头")
	}
	if strings.ContainsAny(loc, "\r\n\x00\\") || strings.Contains(loc, "..") {
		return "", errors.New("重定向 Location 包含非法字符或路径穿越")
	}
	u, err := url.Parse(loc)
	if err != nil {
		return "", fmt.Errorf("重定向 Location 解析失败: %w", err)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("重定向 Location 包含不允许的凭据、查询参数或片段")
	}

	var path string
	isProxyHost := false
	if u.Scheme == "" && u.Host == "" {
		if !strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, "//") {
			return "", fmt.Errorf("拒绝非法相对路径 Location: %q", loc)
		}
		path = u.Path
	} else {
		if !strings.EqualFold(u.Scheme, "https") {
			return "", fmt.Errorf("拒绝降级重定向到非 HTTPS Location: %s", u.Scheme)
		}
		if strings.TrimSpace(u.Host) == "" {
			return "", errors.New("重定向 Location 缺少主机名")
		}
		if !isAllowedLocationHost(u.Host, allowedHosts) {
			return "", fmt.Errorf("拒绝不受信任的重定向主机: %s", u.Host)
		}
		path = u.Path
		isProxyHost = !strings.EqualFold(u.Host, "github.com")
	}

	if path != u.EscapedPath() {
		return "", errors.New("重定向 Location 包含转义路径字符")
	}

	var tag string
	switch {
	case strings.HasPrefix(path, updateAllowedTagPathPrefix):
		tag = strings.TrimPrefix(path, updateAllowedTagPathPrefix)
	case isProxyHost && strings.HasPrefix(path, "/https://github.com"+updateAllowedTagPathPrefix):
		tag = strings.TrimPrefix(path, "/https://github.com"+updateAllowedTagPathPrefix)
	default:
		return "", fmt.Errorf("重定向 Location 路径不匹配当前仓库发布页: %s", path)
	}
	if !isSafeReleaseTagForChannel(tag, updateChannelStable) {
		return "", fmt.Errorf("重定向 Location 中的发布版本号无效: %q", tag)
	}
	return tag, nil
}

func buildCanonicalReleaseAssetInfo(tag, checkedVia, goos, goarch string) (*releaseAssetInfo, error) {
	tag = strings.TrimSpace(tag)
	if !isSafeReleaseTag(tag) {
		return nil, fmt.Errorf("无效的发布版本号: %q", tag)
	}
	assetName, _, _, err := platformArchiveSpec(goos, goarch, tag)
	if err != nil {
		return nil, err
	}
	baseURL := "https://github.com" + updateAllowedDownloadPath + tag + "/"
	assetURL := baseURL + assetName
	sumsURL := baseURL + "SHA256SUMS.txt"
	sigURL := baseURL + "SHA256SUMS.txt.sig"
	if !isValidReleaseAssetURL(assetURL, tag, assetName) ||
		!isValidReleaseAssetURL(sumsURL, tag, "SHA256SUMS.txt") ||
		!isValidReleaseAssetURL(sigURL, tag, "SHA256SUMS.txt.sig") {
		return nil, fmt.Errorf("构造 Release %s 官方下载地址失败", tag)
	}
	return &releaseAssetInfo{
		VersionTag:      tag,
		AssetName:       assetName,
		AssetRawURL:     assetURL,
		SHA256RawURL:    sumsURL,
		SHA256SigRawURL: sigURL,
		CheckedVia:      checkedVia,
	}, nil
}

func extractReleaseTagFromSHA256Sums(content, goos, goarch string) (string, error) {
	placeholder, _, _, err := platformArchiveSpec(goos, goarch, "v0.0.0")
	if err != nil {
		return "", err
	}
	const marker = "v0.0.0"
	idx := strings.Index(placeholder, marker)
	if idx < 0 {
		return "", fmt.Errorf("无法构造 %s/%s 资产匹配规则", goos, goarch)
	}
	prefix := placeholder[:idx]
	suffix := placeholder[idx+len(marker):]

	foundTag := ""
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		digest := strings.ToLower(strings.TrimSpace(fields[0]))
		if !isValidHexSHA256(digest) {
			continue
		}
		name := strings.TrimPrefix(strings.TrimSpace(fields[len(fields)-1]), "*")
		name = strings.TrimPrefix(name, "./")
		if strings.ContainsAny(name, "/\\") || strings.Contains(name, "..") {
			continue
		}
		if len(name) <= len(prefix)+len(suffix) {
			continue
		}
		if !strings.EqualFold(name[:len(prefix)], prefix) || !strings.EqualFold(name[len(name)-len(suffix):], suffix) {
			continue
		}
		tag := name[len(prefix) : len(name)-len(suffix)]
		if !isSafeReleaseTagForChannel(tag, updateChannelStable) {
			continue
		}
		if foundTag != "" && !strings.EqualFold(foundTag, tag) {
			return "", fmt.Errorf("SHA256SUMS.txt 中存在冲突的 %s/%s 版本号 (%s, %s)", goos, goarch, foundTag, tag)
		}
		foundTag = tag
	}
	if foundTag == "" {
		return "", fmt.Errorf("SHA256SUMS.txt 中未找到当前平台 (%s/%s) 的有效发布记录", goos, goarch)
	}
	return foundTag, nil
}

func fetchReleaseViaRedirect(
	ctx context.Context,
	noRedirectClient *http.Client,
	latestRawURL string,
	tiers []updateProxyTier,
	goos, goarch, ua string,
) (*releaseAssetInfo, error) {
	var tierErrs []string
	for _, tier := range tiers {
		if !tier.TrustedForMetadata {
			continue
		}
		if ctx.Err() != nil {
			tierErrs = append(tierErrs, ctx.Err().Error())
			break
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildUpdateTierURL(tier.Prefix, latestRawURL), nil)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		req.Header.Set("User-Agent", ua)
		resp, err := noRedirectClient.Do(req)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		if !isRedirectStatusCode(resp.StatusCode) {
			snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				tierErrs = append(tierErrs, fmt.Sprintf("%s 返回 HTTP 200（未返回重定向）", tier.Label))
			} else {
				tierErrs = append(tierErrs, formatUpdateHTTPStatusError(tier.Label, resp, snippet).Error())
			}
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()

		tag, err := parseReleaseTagFromLocation(resp.Header.Get("Location"), req.URL.Host)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		rel, err := buildCanonicalReleaseAssetInfo(tag, tier.Label+" (重定向)", goos, goarch)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		return rel, nil
	}
	if len(tierErrs) == 0 {
		return nil, errors.New("无可用可信通道")
	}
	return nil, errors.New(strings.Join(tierErrs, "; "))
}

func fetchReleaseViaLatestSHA256Sums(
	ctx context.Context,
	client *http.Client,
	sumsRawURL string,
	tiers []updateProxyTier,
	goos, goarch, ua string,
) (*releaseAssetInfo, error) {
	var tierErrs []string
	for _, tier := range tiers {
		if !tier.TrustedForMetadata {
			continue
		}
		if ctx.Err() != nil {
			tierErrs = append(tierErrs, ctx.Err().Error())
			break
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildUpdateTierURL(tier.Prefix, sumsRawURL), nil)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		req.Header.Set("User-Agent", ua)
		resp, err := client.Do(req)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, maxChecksumsSize+1))
		_ = resp.Body.Close()
		if rerr != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, rerr))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			tierErrs = append(tierErrs, formatUpdateHTTPStatusError(tier.Label, resp, body).Error())
			continue
		}
		if int64(len(body)) > maxChecksumsSize {
			tierErrs = append(tierErrs, fmt.Sprintf("%s SHA256SUMS.txt 过大", tier.Label))
			continue
		}
		tag, err := extractReleaseTagFromSHA256Sums(string(body), goos, goarch)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		rel, err := buildCanonicalReleaseAssetInfo(tag, tier.Label+" (SHA256SUMS)", goos, goarch)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		return rel, nil
	}
	if len(tierErrs) == 0 {
		return nil, errors.New("无可用可信通道")
	}
	return nil, errors.New(strings.Join(tierErrs, "; "))
}

func fetchReleaseViaGitHubAPI(
	ctx context.Context,
	client *http.Client,
	apiRawURL string,
	tiers []updateProxyTier,
	goos, goarch, ua string,
) (*releaseAssetInfo, error) {
	var tierErrs []string
	for _, tier := range tiers {
		if !tier.TrustedForMetadata {
			continue
		}
		if ctx.Err() != nil {
			tierErrs = append(tierErrs, ctx.Err().Error())
			break
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildUpdateTierURL(tier.Prefix, apiRawURL), nil)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := client.Do(req)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, maxReleaseMetadataSize+1))
		_ = resp.Body.Close()
		if rerr != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, rerr))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			tierErrs = append(tierErrs, formatUpdateHTTPStatusError(tier.Label, resp, body).Error())
			continue
		}
		if int64(len(body)) > maxReleaseMetadataSize {
			tierErrs = append(tierErrs, fmt.Sprintf("%s 元数据过大", tier.Label))
			continue
		}
		parsed, perr := parseReleaseAPIJSON(body, tier.Label+" (GitHub API)", goos, goarch)
		if perr != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, perr))
			continue
		}
		return parsed, nil
	}
	if len(tierErrs) == 0 {
		return nil, errors.New("无可用可信通道")
	}
	return nil, errors.New(strings.Join(tierErrs, "; "))
}

// parseReleaseTagFromAtomLink strictly validates a GitHub Atom feed entry link/id and
// extracts a Beta-channel-whitelisted tag belonging to updateRepoSlug.
func parseReleaseTagFromAtomLink(rawLink string) (string, bool) {
	loc := strings.TrimSpace(rawLink)
	if loc == "" || strings.ContainsAny(loc, "\r\n\x00\\") || strings.Contains(loc, "..") {
		return "", false
	}
	u, err := url.Parse(loc)
	if err != nil {
		return "", false
	}
	if !strings.EqualFold(u.Scheme, "https") || !strings.EqualFold(u.Host, "github.com") {
		return "", false
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	if u.Path != u.EscapedPath() {
		return "", false
	}
	if !strings.HasPrefix(u.Path, updateAllowedTagPathPrefix) {
		return "", false
	}
	tag := strings.TrimPrefix(u.Path, updateAllowedTagPathPrefix)
	if !isSafeReleaseTagForChannel(tag, updateChannelBeta) {
		return "", false
	}
	return tag, true
}

func sortAndDedupeReleaseTagsDesc(tags []string) []string {
	seen := make(map[string]bool, len(tags))
	out := make([]string, 0, len(tags))
	for _, raw := range tags {
		t := strings.TrimSpace(raw)
		if !isSafeReleaseTagForChannel(t, updateChannelBeta) {
			continue
		}
		key := strings.ToLower(t)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if cmp, ok := compareSemverFull(out[i], out[j]); ok && cmp != 0 {
			return cmp > 0
		}
		return out[i] > out[j]
	})
	return out
}

// parseReleaseTagsFromAtom parses GitHub's /releases.atom XML feed (never trusting <content> HTML)
// and returns deduplicated Beta-whitelisted tags sorted by SemVer 2.0 descending.
func parseReleaseTagsFromAtom(body []byte) ([]string, error) {
	var feed struct {
		Entries []struct {
			ID    string `xml:"id"`
			Links []struct {
				Rel  string `xml:"rel,attr"`
				Href string `xml:"href,attr"`
			} `xml:"link"`
		} `xml:"entry"`
	}
	if err := xml.Unmarshal(body, &feed); err != nil {
		return nil, fmt.Errorf("解析 releases.atom 失败: %w", err)
	}
	var tags []string
	for _, entry := range feed.Entries {
		matched := ""
		for _, lk := range entry.Links {
			rel := strings.ToLower(strings.TrimSpace(lk.Rel))
			if rel != "" && rel != "alternate" {
				continue
			}
			if tag, ok := parseReleaseTagFromAtomLink(lk.Href); ok {
				matched = tag
				break
			}
		}
		if matched == "" && strings.TrimSpace(entry.ID) != "" {
			if tag, ok := parseReleaseTagFromAtomLink(entry.ID); ok {
				matched = tag
			}
		}
		if matched != "" {
			tags = append(tags, matched)
		}
	}
	sorted := sortAndDedupeReleaseTagsDesc(tags)
	if len(sorted) == 0 {
		return nil, errors.New("releases.atom 中未找到合法版本标签")
	}
	return sorted, nil
}

func fetchCandidateTagsViaAtom(
	ctx context.Context,
	client *http.Client,
	atomRawURL string,
	tiers []updateProxyTier,
	ua string,
) ([]string, string, error) {
	var tierErrs []string
	for _, tier := range tiers {
		if !tier.TrustedForMetadata {
			continue
		}
		if ctx.Err() != nil {
			tierErrs = append(tierErrs, ctx.Err().Error())
			break
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildUpdateTierURL(tier.Prefix, atomRawURL), nil)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept", "application/atom+xml, application/xml;q=0.9")
		resp, err := client.Do(req)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, maxReleaseAtomSize+1))
		_ = resp.Body.Close()
		if rerr != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, rerr))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			tierErrs = append(tierErrs, formatUpdateHTTPStatusError(tier.Label, resp, body).Error())
			continue
		}
		if int64(len(body)) > maxReleaseAtomSize {
			tierErrs = append(tierErrs, fmt.Sprintf("%s releases.atom 过大", tier.Label))
			continue
		}
		tags, perr := parseReleaseTagsFromAtom(body)
		if perr != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, perr))
			continue
		}
		return tags, tier.Label + " (Atom)", nil
	}
	if len(tierErrs) == 0 {
		return nil, "", errors.New("无可用可信通道")
	}
	return nil, "", errors.New(strings.Join(tierErrs, "; "))
}

func fetchCandidateTagsViaReleasesListAPI(
	ctx context.Context,
	client *http.Client,
	listRawURL string,
	tiers []updateProxyTier,
	ua string,
) ([]string, string, error) {
	var tierErrs []string
	for _, tier := range tiers {
		if !tier.TrustedForMetadata {
			continue
		}
		if ctx.Err() != nil {
			tierErrs = append(tierErrs, ctx.Err().Error())
			break
		}
		cacheKey := tier.Prefix + "|" + listRawURL
		releasesListETagMu.Lock()
		cached := releasesListETagCache[cacheKey]
		releasesListETagMu.Unlock()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildUpdateTierURL(tier.Prefix, listRawURL), nil)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept", "application/vnd.github+json")
		if cached.etag != "" && len(cached.tags) > 0 {
			req.Header.Set("If-None-Match", cached.etag)
		}
		resp, err := client.Do(req)
		if err != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		if resp.StatusCode == http.StatusNotModified && len(cached.tags) > 0 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			return append([]string(nil), cached.tags...), tier.Label + " (GitHub API 304)", nil
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, maxReleaseMetadataSize+1))
		_ = resp.Body.Close()
		if rerr != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, rerr))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			tierErrs = append(tierErrs, formatUpdateHTTPStatusError(tier.Label, resp, body).Error())
			continue
		}
		if int64(len(body)) > maxReleaseMetadataSize {
			tierErrs = append(tierErrs, fmt.Sprintf("%s 元数据过大", tier.Label))
			continue
		}
		var list []struct {
			TagName string `json:"tag_name"`
			Draft   bool   `json:"draft"`
		}
		if uerr := json.Unmarshal(body, &list); uerr != nil {
			tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, uerr))
			continue
		}
		var rawTags []string
		for _, item := range list {
			if item.Draft {
				continue
			}
			t := strings.TrimSpace(item.TagName)
			if isSafeReleaseTagForChannel(t, updateChannelBeta) {
				rawTags = append(rawTags, t)
			}
		}
		tags := sortAndDedupeReleaseTagsDesc(rawTags)
		if len(tags) == 0 {
			tierErrs = append(tierErrs, fmt.Sprintf("%s Releases API 中未找到合法版本标签", tier.Label))
			continue
		}
		if etag := strings.TrimSpace(resp.Header.Get("ETag")); etag != "" {
			releasesListETagMu.Lock()
			if len(releasesListETagCache) >= 32 {
				clear(releasesListETagCache)
			}
			releasesListETagCache[cacheKey] = releasesListETagEntry{
				etag: etag,
				tags: append([]string(nil), tags...),
			}
			releasesListETagMu.Unlock()
		}
		return tags, tier.Label + " (GitHub Releases API)", nil
	}
	if len(tierErrs) == 0 {
		return nil, "", errors.New("无可用可信通道")
	}
	return nil, "", errors.New(strings.Join(tierErrs, "; "))
}

// verifyReleaseChecksumsAndSig performs Stage 2 Fail-Closed verification for a candidate release:
// fetches tag-pinned SHA256SUMS.txt + SHA256SUMS.txt.sig ONLY via TrustedForMetadata tiers,
// verifies the detached Ed25519 signature, and extracts the expected SHA-256 for rel.AssetName.
func verifyReleaseChecksumsAndSig(
	ctx context.Context,
	safeClient *http.Client,
	rel *releaseAssetInfo,
	tiers []updateProxyTier,
	ua string,
) error {
	if !isValidReleaseAssetURL(rel.SHA256RawURL, rel.VersionTag, "SHA256SUMS.txt") ||
		!isValidReleaseAssetURL(rel.SHA256SigRawURL, rel.VersionTag, "SHA256SUMS.txt.sig") {
		return fmt.Errorf("Release %s 校验文件地址无效", rel.VersionTag)
	}
	var shaErrs []string
	for _, tier := range tiers {
		if !tier.TrustedForMetadata {
			continue
		}
		if ctx.Err() != nil {
			shaErrs = append(shaErrs, ctx.Err().Error())
			break
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildUpdateTierURL(tier.Prefix, rel.SHA256RawURL), nil)
		if err != nil {
			shaErrs = append(shaErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		req.Header.Set("User-Agent", ua)
		resp, err := safeClient.Do(req)
		if err != nil {
			shaErrs = append(shaErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, maxChecksumsSize+1))
		_ = resp.Body.Close()
		if rerr != nil {
			shaErrs = append(shaErrs, fmt.Sprintf("%s: %v", tier.Label, rerr))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			if isRateLimitedHTTPResponse(resp, body) {
				shaErrs = append(shaErrs, fmt.Sprintf("%s 读取 SHA256SUMS.txt 触发 GitHub API 限流 (HTTP %d)", tier.Label, resp.StatusCode))
			} else {
				shaErrs = append(shaErrs, fmt.Sprintf("%s 读取 SHA256SUMS.txt 失败 (HTTP %d)", tier.Label, resp.StatusCode))
			}
			continue
		}
		if int64(len(body)) > maxChecksumsSize {
			shaErrs = append(shaErrs, fmt.Sprintf("%s SHA256SUMS.txt 文件过大", tier.Label))
			continue
		}

		sigReq, err := http.NewRequestWithContext(ctx, http.MethodGet, buildUpdateTierURL(tier.Prefix, rel.SHA256SigRawURL), nil)
		if err != nil {
			shaErrs = append(shaErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		sigReq.Header.Set("User-Agent", ua)
		sigResp, err := safeClient.Do(sigReq)
		if err != nil {
			shaErrs = append(shaErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}
		sigBody, srerr := io.ReadAll(io.LimitReader(sigResp.Body, maxSignatureSize+1))
		_ = sigResp.Body.Close()
		if srerr != nil {
			shaErrs = append(shaErrs, fmt.Sprintf("%s: %v", tier.Label, srerr))
			continue
		}
		if sigResp.StatusCode != http.StatusOK {
			if isRateLimitedHTTPResponse(sigResp, sigBody) {
				shaErrs = append(shaErrs, fmt.Sprintf("%s 读取 SHA256SUMS.txt.sig 触发 GitHub API 限流 (HTTP %d)", tier.Label, sigResp.StatusCode))
			} else {
				shaErrs = append(shaErrs, fmt.Sprintf("%s 读取 SHA256SUMS.txt.sig 失败 (HTTP %d)", tier.Label, sigResp.StatusCode))
			}
			continue
		}
		if int64(len(sigBody)) > maxSignatureSize {
			shaErrs = append(shaErrs, fmt.Sprintf("%s SHA256SUMS.txt.sig 文件过大", tier.Label))
			continue
		}
		if err := verifySHA256SumsSignature(body, sigBody); err != nil {
			shaErrs = append(shaErrs, fmt.Sprintf("%s: %v", tier.Label, err))
			continue
		}

		digest, ok := parseSHA256Sums(string(body), rel.AssetName)
		if !ok {
			shaErrs = append(shaErrs, fmt.Sprintf("%s SHA256SUMS.txt 中未找到 %s 的有效 SHA-256 摘要", tier.Label, rel.AssetName))
			continue
		}
		rel.ExpectedSHA256 = digest
		return nil
	}
	if len(shaErrs) == 0 {
		return errors.New("无法获取经 Ed25519 验签通过的 SHA256SUMS.txt")
	}
	if len(shaErrs) == 1 {
		return errors.New(shaErrs[0])
	}
	return fmt.Errorf("无法获取经 Ed25519 验签通过的 SHA256SUMS.txt [%s]", strings.Join(shaErrs, "; "))
}

// fetchLatestServerRelease discovers the latest release tag via zero-rate-limit channels first
// (3xx redirect -> latest/download/SHA256SUMS.txt -> GitHub API JSON fallback), then fetches
// the tag-pinned SHA256SUMS.txt + SHA256SUMS.txt.sig ONLY through trusted tiers and verifies
// the detached Ed25519 signature Fail-Closed.
func fetchLatestServerRelease(ctx context.Context, tiers []updateProxyTier) (*releaseAssetInfo, error) {
	return fetchLatestServerReleaseForChannel(ctx, updateChannelStable, tiers)
}

func fetchLatestServerReleaseForChannel(ctx context.Context, channel string, tiers []updateProxyTier) (*releaseAssetInfo, error) {
	return fetchLatestServerReleaseForChannelWithClient(ctx, newUpdateHTTPClient(12*time.Second), channel, updateReleaseAPIURL, tiers, runtime.GOOS, runtime.GOARCH)
}

func fetchLatestServerReleaseForChannelWithClient(
	ctx context.Context,
	client *http.Client,
	channel string,
	apiRawURL string,
	tiers []updateProxyTier,
	goos, goarch string,
) (*releaseAssetInfo, error) {
	ch, ok := normalizeUpdateChannel(channel)
	if !ok || ch == updateChannelStable {
		return fetchLatestServerReleaseWithClient(ctx, client, apiRawURL, tiers, goos, goarch)
	}
	if client == nil {
		client = newUpdateHTTPClient(12 * time.Second)
	}
	safeClient := *client
	if safeClient.CheckRedirect == nil {
		safeClient.CheckRedirect = checkHTTPSOnlyRedirect
	}
	ua := "iFlyTerm-Server/" + currentVersion()

	var tags []string
	var checkedVia string
	var betaErrs []string

	// Channel A (primary, zero GitHub REST API rate limit): releases.atom
	if updateReleaseAtomTargetURL != "" && ctx.Err() == nil {
		t, via, err := fetchCandidateTagsViaAtom(ctx, &safeClient, updateReleaseAtomTargetURL, tiers, ua)
		if err == nil && len(t) > 0 {
			tags = t
			checkedVia = via
		} else if err != nil {
			betaErrs = append(betaErrs, "Beta通道A(Atom): "+err.Error())
		}
	}

	// Channel B (fallback, ETag 304 low rate limit): /releases?per_page=10
	if len(tags) == 0 && updateReleasesListAPITargetURL != "" && ctx.Err() == nil {
		t, via, err := fetchCandidateTagsViaReleasesListAPI(ctx, &safeClient, updateReleasesListAPITargetURL, tiers, ua)
		if err == nil && len(t) > 0 {
			tags = t
			checkedVia = via
		} else if err != nil {
			betaErrs = append(betaErrs, "Beta通道B(Releases API): "+err.Error())
		}
	}

	// Probe up to Top 3 SemVer-descending candidates through Stage 2 Fail-Closed Ed25519 + SHA-256 verification.
	// Incomplete/unsigned pre-releases (e.g. mid-CI build) are skipped automatically.
	if len(tags) > 0 {
		limit := len(tags)
		if limit > maxPrereleaseProbeCandidates {
			limit = maxPrereleaseProbeCandidates
		}
		for _, tag := range tags[:limit] {
			if ctx.Err() != nil {
				break
			}
			cand, cerr := buildCanonicalReleaseAssetInfo(tag, checkedVia, goos, goarch)
			if cerr != nil {
				betaErrs = append(betaErrs, fmt.Sprintf("候选 %s: %v", tag, cerr))
				continue
			}
			if verr := verifyReleaseChecksumsAndSig(ctx, &safeClient, cand, tiers, ua); verr != nil {
				betaErrs = append(betaErrs, fmt.Sprintf("候选 %s 跳过(%v)", tag, verr))
				continue
			}
			return cand, nil
		}
	}

	// Channel C (fallback): Stable release pipeline so Beta never performs worse than Stable.
	stableRel, stableErr := fetchLatestServerReleaseWithClient(ctx, client, apiRawURL, tiers, goos, goarch)
	if stableErr == nil {
		return stableRel, nil
	}
	if len(betaErrs) > 0 {
		return nil, fmt.Errorf("Beta 通道检查失败 [%s]；正式版兜底失败: %v", strings.Join(betaErrs, " | "), stableErr)
	}
	return nil, stableErr
}

func fetchLatestServerReleaseWithClient(
	ctx context.Context,
	client *http.Client,
	apiRawURL string,
	tiers []updateProxyTier,
	goos, goarch string,
) (*releaseAssetInfo, error) {
	if client == nil {
		client = newUpdateHTTPClient(12 * time.Second)
	}
	safeClient := *client
	if safeClient.CheckRedirect == nil {
		safeClient.CheckRedirect = checkHTTPSOnlyRedirect
	}
	noRedirectClient := *client
	noRedirectClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}

	ua := "iFlyTerm-Server/" + currentVersion()

	// Avoid hitting real github.com when a unit test explicitly passes a custom httptest apiRawURL
	// without overriding the Channel A / B target URLs.
	useDefaultDiscovery := apiRawURL == "" || apiRawURL == updateReleaseAPIURL
	latestRawURL := ""
	if updateReleaseLatestTargetURL != "" && (useDefaultDiscovery || updateReleaseLatestTargetURL != updateReleaseLatestURL) {
		latestRawURL = updateReleaseLatestTargetURL
	}
	sumsRawURL := ""
	if updateReleaseSumsTargetURL != "" && (useDefaultDiscovery || updateReleaseSumsTargetURL != updateReleaseLatestSumsURL) {
		sumsRawURL = updateReleaseSumsTargetURL
	}

	var rel *releaseAssetInfo
	var channelErrs []string

	// Channel A (primary, zero GitHub API rate limit): 3xx redirect from /releases/latest.
	if rel == nil && latestRawURL != "" && ctx.Err() == nil {
		discovered, err := fetchReleaseViaRedirect(ctx, &noRedirectClient, latestRawURL, tiers, goos, goarch, ua)
		if err == nil {
			rel = discovered
		} else {
			channelErrs = append(channelErrs, "通道A(重定向): "+err.Error())
		}
	}

	// Channel B (fallback, zero GitHub API rate limit): /releases/latest/download/SHA256SUMS.txt.
	if rel == nil && sumsRawURL != "" && ctx.Err() == nil {
		discovered, err := fetchReleaseViaLatestSHA256Sums(ctx, &safeClient, sumsRawURL, tiers, goos, goarch, ua)
		if err == nil {
			rel = discovered
		} else {
			channelErrs = append(channelErrs, "通道B(SHA256SUMS): "+err.Error())
		}
	}

	// Channel C (last resort): GitHub Releases API JSON.
	if rel == nil && apiRawURL != "" && ctx.Err() == nil {
		discovered, err := fetchReleaseViaGitHubAPI(ctx, &safeClient, apiRawURL, tiers, goos, goarch, ua)
		if err == nil {
			rel = discovered
		} else {
			channelErrs = append(channelErrs, "通道C(GitHub API): "+err.Error())
		}
	}

	if rel == nil {
		if len(channelErrs) > 0 {
			return nil, fmt.Errorf("所有版本发现通道均失败 [%s]", strings.Join(channelErrs, " | "))
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("无法获取最新版本信息")
	}

	if err := verifyReleaseChecksumsAndSig(ctx, &safeClient, rel, tiers, ua); err != nil {
		return nil, err
	}
	return rel, nil
}

type atomicCountingWriter struct {
	w                io.Writer
	n                *atomic.Int64
	start            time.Time
	lastProgOffsetNs *atomic.Int64
}

func (cw *atomicCountingWriter) Write(p []byte) (int, error) {
	n, err := cw.w.Write(p)
	if n > 0 {
		cw.n.Add(int64(n))
		if cw.lastProgOffsetNs != nil {
			cw.lastProgOffsetNs.Store(int64(time.Since(cw.start)))
		}
	}
	return n, err
}

type localErrorTrackingWriter struct {
	w   io.Writer
	err error
}

func (lw *localErrorTrackingWriter) Write(p []byte) (int, error) {
	n, err := lw.w.Write(p)
	if err != nil && lw.err == nil {
		lw.err = err
	}
	return n, err
}

// downloadAndVerifyArchive downloads the release archive across all tiers (primary -> public -> direct)
// with per-tier header timeout, zero-progress stall detection, and low-speed failover, and verifies
// its SHA-256 against rel.ExpectedSHA256 Fail-Closed.
func downloadAndVerifyArchive(ctx context.Context, rel *releaseAssetInfo, tiers []updateProxyTier, destPath string, progress func(string)) (string, error) {
	client := newUpdateDownloadHTTPClient()
	defer client.CloseIdleConnections()
	return downloadAndVerifyArchiveWithClient(ctx, client, rel, tiers, destPath, progress)
}

func downloadAndVerifyArchiveWithClient(
	ctx context.Context,
	client *http.Client,
	rel *releaseAssetInfo,
	tiers []updateProxyTier,
	destPath string,
	progress func(string),
) (string, error) {
	if !isValidReleaseAssetURL(rel.AssetRawURL, rel.VersionTag, rel.AssetName) {
		return "", errors.New("拒绝从非官方地址下载更新包")
	}
	if !isValidHexSHA256(rel.ExpectedSHA256) {
		return "", errors.New("缺少合法的预期 SHA-256 摘要")
	}
	if client == nil {
		client = newUpdateDownloadHTTPClient()
		defer client.CloseIdleConnections()
	}
	dlClient := *client
	if dlClient.CheckRedirect == nil {
		dlClient.CheckRedirect = checkHTTPSOnlyRedirect
	}
	ua := "iFlyTerm-Server/" + currentVersion()

	var tierErrs []string
	for idx, tier := range tiers {
		if ctx.Err() != nil {
			tierErrs = append(tierErrs, ctx.Err().Error())
			break
		}
		hasFallback := idx < len(tiers)-1
		if progress != nil && idx == 0 {
			progress(fmt.Sprintf("正在下载 %s ...", rel.AssetName))
		}
		tierErr, fatal := downloadSingleTierArchive(ctx, &dlClient, rel, tier, hasFallback, destPath, ua)
		if tierErr == nil {
			return tier.Label, nil
		}
		if fatal {
			return "", tierErr
		}
		tierErrs = append(tierErrs, fmt.Sprintf("%s: %v", tier.Label, tierErr))
		if ctx.Err() != nil {
			break
		}
		if progress != nil && hasFallback {
			reason := tierErr.Error()
			var ue *url.Error
			if errors.As(tierErr, &ue) && ue.Err != nil {
				reason = ue.Err.Error()
			}
			progress(fmt.Sprintf("当前线路下载异常（%s），正在切换备用线路重试...", reason))
		}
	}
	if len(tierErrs) == 0 {
		return "", errors.New("所有下载通道均失败")
	}
	return "", fmt.Errorf("所有下载通道均失败 [%s]", strings.Join(tierErrs, "; "))
}

func downloadSingleTierArchive(
	ctx context.Context,
	client *http.Client,
	rel *releaseAssetInfo,
	tier updateProxyTier,
	hasFallback bool,
	destPath string,
	ua string,
) (err error, fatal bool) {
	tierCtx, tierCancel := context.WithCancel(ctx)
	defer tierCancel()

	var abortMu sync.Mutex
	var abortReason string
	var headerDone bool
	setAbort := func(reason string) {
		abortMu.Lock()
		if abortReason == "" {
			abortReason = reason
		}
		abortMu.Unlock()
	}
	getAbort := func() string {
		abortMu.Lock()
		defer abortMu.Unlock()
		return abortReason
	}

	headerTimeout := downloadHeaderTimeoutFinal
	if hasFallback {
		headerTimeout = downloadHeaderTimeoutFallback
	}
	var headerTimer *time.Timer
	if headerTimeout > 0 {
		headerTimer = time.AfterFunc(headerTimeout, func() {
			abortMu.Lock()
			if headerDone {
				abortMu.Unlock()
				return
			}
			if abortReason == "" {
				abortReason = fmt.Sprintf("响应头超时 (%v)", headerTimeout)
			}
			abortMu.Unlock()
			tierCancel()
		})
	}
	stopHeaderTimer := func() {
		abortMu.Lock()
		headerDone = true
		abortMu.Unlock()
		if headerTimer != nil {
			headerTimer.Stop()
		}
	}

	req, err := http.NewRequestWithContext(tierCtx, http.MethodGet, buildUpdateTierURL(tier.Prefix, rel.AssetRawURL), nil)
	if err != nil {
		stopHeaderTimer()
		return err, false
	}
	req.Header.Set("User-Agent", ua)
	resp, err := client.Do(req)
	stopHeaderTimer()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err(), false
		}
		if reason := getAbort(); reason != "" {
			return errors.New(reason), false
		}
		return err, false
	}
	if reason := getAbort(); reason != "" {
		_ = resp.Body.Close()
		if ctx.Err() != nil {
			return ctx.Err(), false
		}
		return errors.New(reason), false
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return fmt.Errorf("返回 HTTP %d", resp.StatusCode), false
	}

	_ = os.Remove(destPath)
	out, cerr := os.OpenFile(destPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if cerr != nil {
		_ = resp.Body.Close()
		return cerr, true
	}

	start := time.Now()
	var downloaded atomic.Int64
	var lastProgOffsetNs atomic.Int64
	copyDone := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		checkInterval := downloadCheckInterval
		if checkInterval <= 0 {
			checkInterval = time.Second
		}
		lowSpeedWin := downloadLowSpeedWindow
		if lowSpeedWin <= 0 {
			lowSpeedWin = 15 * time.Second
		}
		stallLimit := downloadStallTimeoutFinal
		maxDur := downloadMaxFinalTierDuration
		if hasFallback {
			stallLimit = downloadStallTimeoutFallback
			maxDur = downloadMaxTierDuration
		}
		type speedSample struct {
			t time.Time
			b int64
		}
		samples := make([]speedSample, 0, 32)
		samples = append(samples, speedSample{t: start, b: 0})
		ticker := time.NewTicker(checkInterval)
		defer ticker.Stop()

		for {
			select {
			case <-copyDone:
				return
			case <-tierCtx.Done():
				return
			case now := <-ticker.C:
				cur := downloaded.Load()
				elapsed := now.Sub(start)
				idle := elapsed - time.Duration(lastProgOffsetNs.Load())
				samples = append(samples, speedSample{t: now, b: cur})
				for len(samples) > 2 && now.Sub(samples[1].t) >= lowSpeedWin {
					samples = samples[1:]
				}
				if maxDur > 0 && elapsed >= maxDur {
					setAbort(fmt.Sprintf("单通道下载耗时超过 %v", maxDur))
					tierCancel()
					return
				}
				if stallLimit > 0 && idle >= stallLimit {
					setAbort(fmt.Sprintf("下载停滞超过 %v", stallLimit))
					tierCancel()
					return
				}
				if hasFallback && downloadMinSpeedBps > 0 && elapsed >= lowSpeedWin {
					anchor := samples[0]
					dt := now.Sub(anchor.t).Seconds()
					if dt > 0 {
						bps := float64(cur-anchor.b) / dt
						if bps < float64(downloadMinSpeedBps) {
							setAbort(fmt.Sprintf("下载速度过慢 (%.1f KB/s < %.0f KB/s)", bps/1024.0, float64(downloadMinSpeedBps)/1024.0))
							tierCancel()
							return
						}
					}
				}
			}
		}
	}()

	localOut := &localErrorTrackingWriter{w: out}
	h := sha256.New()
	n, copyErr := io.Copy(&atomicCountingWriter{w: io.MultiWriter(localOut, h), n: &downloaded, start: start, lastProgOffsetNs: &lastProgOffsetNs}, io.LimitReader(resp.Body, maxArchiveDownloadSize+1))
	close(copyDone)
	wg.Wait()
	_ = resp.Body.Close()
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(destPath)
		if localOut.err != nil {
			return localOut.err, true
		}
		if copyErr == nil && closeErr != nil {
			return closeErr, true
		}
		if ctx.Err() != nil {
			return ctx.Err(), false
		}
		if reason := getAbort(); reason != "" {
			return errors.New(reason), false
		}
		if copyErr != nil {
			return copyErr, false
		}
		return closeErr, false
	}
	if n > maxArchiveDownloadSize {
		_ = os.Remove(destPath)
		return errors.New("安装包超过最大体积限制"), false
	}
	got := hex.EncodeToString(h.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(got)), []byte(strings.ToLower(rel.ExpectedSHA256))) != 1 {
		_ = os.Remove(destPath)
		if ctx.Err() != nil {
			return ctx.Err(), false
		}
		if reason := getAbort(); reason != "" {
			return errors.New(reason), false
		}
		return fmt.Errorf("下载包 SHA-256 校验失败（期望 %s，实际 %s）", rel.ExpectedSHA256[:12], got[:12]), false
	}
	return nil, false
}

func isRootBinaryEntry(entryName, wantBinary string) bool {
	cleaned := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(entryName), "\\", "/"), "./")
	if strings.Contains(cleaned, "/") || strings.Contains(cleaned, "..") {
		return false
	}
	if strings.EqualFold(cleaned, wantBinary) {
		return true
	}
	// Symmetrically accept iflyterm(.exe) <-> tailterm(.exe) for seamless upgrades across the rename boundary.
	if (strings.EqualFold(wantBinary, "iflyterm.exe") && strings.EqualFold(cleaned, "tailterm.exe")) ||
		(strings.EqualFold(wantBinary, "tailterm.exe") && strings.EqualFold(cleaned, "iflyterm.exe")) {
		return true
	}
	if (strings.EqualFold(wantBinary, "iflyterm") && strings.EqualFold(cleaned, "tailterm")) ||
		(strings.EqualFold(wantBinary, "tailterm") && strings.EqualFold(cleaned, "iflyterm")) {
		return true
	}
	return false
}

func extractBinaryFromArchive(archivePath, archiveKind, wantBinary, destBinPath string) (string, error) {
	switch archiveKind {
	case "zip":
		zr, err := zip.OpenReader(archivePath)
		if err != nil {
			return "", err
		}
		defer zr.Close()
		for _, f := range zr.File {
			if f.FileInfo().IsDir() || !f.Mode().IsRegular() {
				continue
			}
			if !isRootBinaryEntry(f.Name, wantBinary) {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return "", err
			}
			sha, werr := writeExtractedBinary(rc, destBinPath)
			_ = rc.Close()
			return sha, werr
		}
		return "", fmt.Errorf("压缩包内未找到 %s", wantBinary)

	case "targz":
		f, err := os.Open(archivePath)
		if err != nil {
			return "", err
		}
		defer f.Close()
		gr, err := gzip.NewReader(f)
		if err != nil {
			return "", err
		}
		defer gr.Close()
		tr := tar.NewReader(gr)
		for {
			hdr, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return "", err
			}
			if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
				continue
			}
			if !isRootBinaryEntry(hdr.Name, wantBinary) {
				continue
			}
			return writeExtractedBinary(tr, destBinPath)
		}
		return "", fmt.Errorf("压缩包内未找到 %s", wantBinary)

	default:
		return "", fmt.Errorf("未知压缩格式: %s", archiveKind)
	}
}

func writeExtractedBinary(src io.Reader, destPath string) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(destPath), ".extract-*.tmp")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	_ = f.Chmod(0700)
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(src, maxExtractedBinarySize+1))
	syncErr := f.Sync()
	closeErr := f.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil || n == 0 || n > maxExtractedBinarySize {
		_ = os.Remove(tmp)
		if copyErr != nil {
			return "", copyErr
		}
		if syncErr != nil {
			return "", syncErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		return "", errors.New("解压出的二进制体积异常")
	}
	if err := os.Rename(tmp, destPath); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// downloadAndStageRelease downloads, SHA256-verifies, extracts, smoke-tests, and atomically stages a release.
// Caller MUST hold downloadLockName.
func downloadAndStageRelease(ctx context.Context, rel *releaseAssetInfo, tiers []updateProxyTier, progress func(string)) (stagedUpdateMeta, string, error) {
	if !isSafeReleaseTag(rel.VersionTag) {
		return stagedUpdateMeta{}, "", fmt.Errorf("无效的发布版本号: %q", rel.VersionTag)
	}
	_, archiveKind, binaryName, err := platformArchiveSpec(runtime.GOOS, runtime.GOARCH, rel.VersionTag)
	if err != nil {
		return stagedUpdateMeta{}, "", err
	}
	updDir := updatesDir()
	if err := verifySecureUpdatesDir(updDir); err != nil {
		return stagedUpdateMeta{}, "", err
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	stagedBinPath := filepath.Join(updDir, fmt.Sprintf("iflyterm-%s%s", rel.VersionTag, ext))
	if !sameCleanDir(filepath.Dir(filepath.Clean(stagedBinPath)), filepath.Clean(updDir)) {
		return stagedUpdateMeta{}, "", errors.New("暂存路径异常")
	}

	// Reuse existing valid staged binary if version & asset SHA-256 already match.
	if existing, ok := loadStagedMeta(); ok &&
		strings.EqualFold(existing.Version, rel.VersionTag) &&
		strings.EqualFold(existing.AssetSHA256, rel.ExpectedSHA256) &&
		verifyStagedBinary(existing) {
		return existing, "本地已暂存缓存", nil
	}

	tmpArchive := filepath.Join(updDir, fmt.Sprintf("download-%s-%s.tmp", rel.VersionTag, randomShortHex(4)))
	defer os.Remove(tmpArchive)

	usedVia, err := downloadAndVerifyArchive(ctx, rel, tiers, tmpArchive, progress)
	if err != nil {
		return stagedUpdateMeta{}, "", err
	}
	if progress != nil {
		progress(fmt.Sprintf("SHA-256 校验通过 (%s)，正在解压...", rel.ExpectedSHA256[:12]))
	}
	binSHA, err := extractBinaryFromArchive(tmpArchive, archiveKind, binaryName, stagedBinPath)
	if err != nil {
		_ = os.Remove(stagedBinPath)
		return stagedUpdateMeta{}, "", err
	}
	if err := smokeTestBinaryFn(stagedBinPath, rel.VersionTag); err != nil {
		_ = os.Remove(stagedBinPath)
		return stagedUpdateMeta{}, "", err
	}

	// Briefly acquire guardLockName when committing staged.json and pruning older staged binaries
	// so we never race with concurrent install/rollback or stage a version that was just frozen.
	gUnlock, gLocked := acquireGuardLockWithRetry(guardLockTimeout)
	if !gLocked {
		_ = os.Remove(stagedBinPath)
		return stagedUpdateMeta{}, "", errors.New("无法获取升级守护锁以提交暂存版本")
	}
	defer gUnlock()

	if prev, ok := loadStagedMeta(); ok && prev.BinaryPath != stagedBinPath && isDirectChildOfDir(prev.BinaryPath, updDir) {
		_ = os.Remove(prev.BinaryPath)
	}

	meta := stagedUpdateMeta{
		Version:      rel.VersionTag,
		BinaryPath:   stagedBinPath,
		BinarySHA256: binSHA,
		AssetName:    rel.AssetName,
		AssetSHA256:  rel.ExpectedSHA256,
		StagedAt:     time.Now().UTC(),
	}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return stagedUpdateMeta{}, "", err
	}
	if err := atomicWriteFile(stagedMetaPath(), append(raw, '\n')); err != nil {
		return stagedUpdateMeta{}, "", err
	}
	return meta, usedVia, nil
}

func resolveCurrentExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		return resolved, nil
	}
	return exe, nil
}

func randomShortHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// envWithSetVar returns a deduplicated copy of env with key=val set cleanly.
func envWithSetVar(env []string, key, val string) []string {
	out := make([]string, 0, len(env)+1)
	prefix := key + "="
	for _, kv := range env {
		if runtime.GOOS == "windows" {
			if len(kv) >= len(prefix) && strings.EqualFold(kv[:len(prefix)], prefix) {
				continue
			}
		} else {
			if strings.HasPrefix(kv, prefix) {
				continue
			}
		}
		out = append(out, kv)
	}
	return append(out, prefix+val)
}

var (
	// Exponential backoff delays for Windows binary rename under transient Defender/AV locks (total 5s).
	windowsRenameRetryDelays = []time.Duration{
		50 * time.Millisecond,
		100 * time.Millisecond,
		200 * time.Millisecond,
		400 * time.Millisecond,
		800 * time.Millisecond,
		1200 * time.Millisecond,
		2250 * time.Millisecond,
	}
	renameFileFn = os.Rename

	// Testable Windows scheduled task & detached start hooks (used by self_update_windows.go).
	winSchtasksQueryOutputFn func(ctx context.Context, taskName string) (string, error)
	winSchtasksEndFn         func(ctx context.Context, taskName string) error
	winSchtasksRunFn         func(ctx context.Context, taskName string) error
	winSchtasksEndWait       = 150 * time.Millisecond
	winSpawnDetachedStartFn  func(targetExe string, webArgs []string, flags uint32) error
)

func decodePossibleUTF16Text(raw []byte) string {
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		u16 := make([]uint16, (len(raw)-2)/2)
		for i := range u16 {
			u16[i] = binary.LittleEndian.Uint16(raw[2+i*2 : 4+i*2])
		}
		return string(utf16.Decode(u16))
	}
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		u16 := make([]uint16, (len(raw)-2)/2)
		for i := range u16 {
			u16[i] = binary.BigEndian.Uint16(raw[2+i*2 : 4+i*2])
		}
		return string(utf16.Decode(u16))
	}
	return string(raw)
}

func normalizeWindowsPathForMatch(p string) string {
	s := strings.TrimSpace(p)
	s = strings.Trim(s, `"'`)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "/", `\`)
	// Collapse repeated backslashes while preserving leading UNC \\ if present.
	isUNC := strings.HasPrefix(s, `\\`)
	for strings.Contains(s, `\\`) {
		s = strings.ReplaceAll(s, `\\`, `\`)
	}
	if isUNC {
		s = `\` + s
	}
	return strings.ToLower(strings.TrimSpace(s))
}

func actionContainsTargetExe(action, normTarget string) bool {
	if normTarget == "" {
		return false
	}
	normAction := normalizeWindowsPathForMatch(action)
	if normAction == "" {
		return false
	}
	idx := 0
	for {
		pos := strings.Index(normAction[idx:], normTarget)
		if pos < 0 {
			return false
		}
		start := idx + pos
		end := start + len(normTarget)
		leftOK := start == 0 || normAction[start-1] == ' ' || normAction[start-1] == '\t' || normAction[start-1] == '"' || normAction[start-1] == '\''
		rightOK := end == len(normAction) || normAction[end] == ' ' || normAction[end] == '\t' || normAction[end] == '"' || normAction[end] == '\''
		if leftOK && rightOK {
			return true
		}
		idx = start + 1
	}
}

// scheduledTaskMatchesTargetExe verifies that a Windows Scheduled Task definition
// (from `schtasks /Query /TN <name> /XML` or `/FO LIST /V`) is enabled (not Disabled)
// and that its Exec action references targetExe (case-insensitive, normalized separators).
func scheduledTaskMatchesTargetExe(rawOutput, targetExe string) bool {
	normTarget := normalizeWindowsPathForMatch(targetExe)
	if normTarget == "" {
		return false
	}
	text := strings.TrimSpace(rawOutput)
	if text == "" {
		return false
	}

	// Path 1: Locale-independent Task Scheduler XML (`schtasks /Query /TN <name> /XML`).
	if strings.Contains(text, "<Task") {
		type xmlExec struct {
			Command   string `xml:"Command"`
			Arguments string `xml:"Arguments"`
		}
		type xmlTask struct {
			Settings struct {
				Enabled *bool `xml:"Enabled"`
			} `xml:"Settings"`
			Actions struct {
				Execs []xmlExec `xml:"Exec"`
			} `xml:"Actions"`
		}
		// Strip XML declaration encoding attribute if UTF-16 was already decoded to UTF-8 string.
		xmlBody := text
		if strings.HasPrefix(xmlBody, "<?xml") {
			if endDecl := strings.Index(xmlBody, "?>"); endDecl >= 0 {
				xmlBody = strings.TrimSpace(xmlBody[endDecl+2:])
			}
		}
		var parsed xmlTask
		if err := xml.Unmarshal([]byte(xmlBody), &parsed); err != nil {
			return false
		}
		if parsed.Settings.Enabled != nil && !*parsed.Settings.Enabled {
			return false
		}
		for _, ex := range parsed.Actions.Execs {
			combined := strings.TrimSpace(ex.Command + " " + ex.Arguments)
			if actionContainsTargetExe(ex.Command, normTarget) || actionContainsTargetExe(combined, normTarget) {
				return true
			}
		}
		return false
	}

	// Path 2: `/FO LIST /V` text format (English or Chinese locale).
	taskToRun := ""
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		colon := strings.IndexAny(line, ":：")
		if colon <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:colon]))
		val := strings.TrimSpace(line[colon+1:])
		lowVal := strings.ToLower(val)
		switch key {
		case "status", "scheduled task state", "状态", "计划任务状态":
			if lowVal == "disabled" || strings.Contains(val, "已禁用") || strings.Contains(val, "禁用") {
				return false
			}
		case "task to run", "要运行的任务":
			taskToRun = val
		}
	}
	return actionContainsTargetExe(taskToRun, normTarget)
}

func renameWithRetry(oldPath, newPath string) error {
	return renameWithRetryDelays(oldPath, newPath, runtime.GOOS == "windows")
}

func renameWithRetryDelays(oldPath, newPath string, useWindowsBackoff bool) error {
	var err error
	delays := []time.Duration{0}
	if useWindowsBackoff && len(windowsRenameRetryDelays) > 0 {
		delays = append([]time.Duration{0}, windowsRenameRetryDelays...)
	}
	for i, d := range delays {
		if i > 0 && d > 0 {
			time.Sleep(d)
		}
		err = renameFileFn(oldPath, newPath)
		if err == nil {
			return nil
		}
	}
	return err
}

// copyFileSync copies srcPath over dstPath and fsyncs dstPath to disk so a rollback
// succeeds even when Defender/AV holds a delete-sharing lock on backupPath that blocks os.Rename.
func copyFileSync(srcPath, dstPath string) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 100 * time.Millisecond)
		}
		if err := copyFileSyncOnce(srcPath, dstPath); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return lastErr
}

func copyFileSyncOnce(srcPath, dstPath string) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()

	fi, err := in.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > maxExtractedBinarySize {
		return fmt.Errorf("兜底恢复源二进制体积异常 (size=%d)", fi.Size())
	}
	expectedSize := fi.Size()

	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	succeeded := false
	defer func() {
		if !succeeded {
			_ = os.Remove(dstPath)
		}
	}()

	n, copyErr := io.Copy(out, io.LimitReader(in, maxExtractedBinarySize+1))
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n != expectedSize || n <= 0 || n > maxExtractedBinarySize {
		return fmt.Errorf("兜底恢复二进制写入长度不完整 (got=%d want=%d)", n, expectedSize)
	}
	_ = os.Chmod(dstPath, 0755)
	succeeded = true
	return nil
}

// copyVerifiedBinaryToTemp copies srcBin into targetDir as a new temp file while verifying
// its SHA-256 against expectedSHA256 (eliminating TOCTOU between verify/smoke-test and install).
func copyVerifiedBinaryToTemp(srcBin, expectedSHA256, targetDir string) (string, error) {
	if !isValidHexSHA256(expectedSHA256) {
		return "", errors.New("缺少合法的二进制 SHA-256 摘要")
	}
	suffix := ".tmp"
	if runtime.GOOS == "windows" {
		// Use .exe suffix on Windows so Defender/EDR/AppLocker allow running smokeTestBinaryFn.
		suffix = ".tmp.exe"
	}
	tmpPath := filepath.Join(targetDir, fmt.Sprintf(".iflyterm-upd-%s%s", randomShortHex(6), suffix))
	in, err := os.Open(srcBin)
	if err != nil {
		return "", err
	}
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
	if err != nil {
		_ = in.Close()
		return "", fmt.Errorf("无法写入目标目录 %s（请检查权限）: %w", targetDir, err)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(in, maxExtractedBinarySize+1))
	_ = in.Close()
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil || n == 0 || n > maxExtractedBinarySize {
		_ = os.Remove(tmpPath)
		if copyErr != nil {
			return "", copyErr
		}
		if syncErr != nil {
			return "", syncErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		return "", errors.New("复制新版本二进制体积异常")
	}
	gotSHA := hex.EncodeToString(h.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(gotSHA)), []byte(strings.ToLower(expectedSHA256))) != 1 {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("安装前 SHA-256 复核失败（期望 %s，实际 %s）", expectedSHA256[:12], gotSHA[:12])
	}
	_ = os.Chmod(tmpPath, 0755)
	return tmpPath, nil
}

// swapTempBinaryOverTarget atomically replaces targetExe with an already-verified tmpPath
// inside targetExe's directory. On Windows, renames locked targetExe out of the way with retry.
func swapTempBinaryOverTarget(tmpPath, targetExe string) error {
	if runtime.GOOS != "windows" {
		if err := renameFileFn(tmpPath, targetExe); err != nil {
			return err
		}
		return nil
	}
	return swapTempBinaryOverTargetWindows(tmpPath, targetExe)
}

func swapTempBinaryOverTargetWindows(tmpPath, targetExe string) error {
	backupPath := fmt.Sprintf("%s.old.%s-%s", targetExe, time.Now().Format("20060102-150405"), randomShortHex(2))
	if err := renameWithRetryDelays(targetExe, backupPath, true); err != nil {
		return fmt.Errorf("重命名当前可执行文件失败: %w", err)
	}
	if err := renameWithRetryDelays(tmpPath, targetExe, true); err != nil {
		// Roll back immediately so targetExe is never missing on disk.
		if rbErr := renameWithRetryDelays(backupPath, targetExe, true); rbErr != nil {
			if copyErr := copyFileSync(backupPath, targetExe); copyErr != nil {
				return fmt.Errorf("替换可执行文件失败且 rename/copyFileSync 回滚均失败 (swap=%v, rename_rb=%v, copy_rb=%v)", err, rbErr, copyErr)
			}
			return fmt.Errorf("替换可执行文件失败（rename 回滚遇锁，已通过 copyFileSync 兜底恢复原文件）: %w", err)
		}
		return fmt.Errorf("替换可执行文件失败（已回滚）: %w", err)
	}
	// Keep the just-swapped backupPath as the single previous-version backup and
	// prune all older `.old*` / `.prev*` backups for this executable (and companion binary).
	cleanupOldBackupBinaries(targetExe)
	return nil
}

// installBinaryOverTarget copies stagedBin into targetExe's directory while re-verifying its
// SHA-256 against expectedSHA256 (eliminating TOCTOU between verify and install), then swaps atomically.
func installBinaryOverTarget(stagedBin, expectedSHA256, targetExe string) error {
	tmpPath, err := copyVerifiedBinaryToTemp(stagedBin, expectedSHA256, filepath.Dir(targetExe))
	if err != nil {
		return err
	}
	if err := swapTempBinaryOverTarget(tmpPath, targetExe); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// cleanupOldBackupBinaries prunes leftover `.old*` / `.prev*` backup binaries created by
// previous Windows upgrades/hot-deploys, retaining at most the single newest backup per
// managed executable (`wt-mirror.exe`, `iflyterm.exe`, or targetExe) while preserving
// user manual `.bak*` files.
func cleanupOldBackupBinaries(targetExe string) {
	if runtime.GOOS != "windows" || targetExe == "" {
		return
	}
	pruneOldBackupBinariesInDir(filepath.Dir(targetExe), filepath.Base(targetExe), 1)
}

func managedBackupTargetBases(baseName string) []string {
	b := strings.TrimSpace(baseName)
	if b == "" {
		return nil
	}
	out := []string{b}
	addIfMissing := func(name string) {
		for _, existing := range out {
			if strings.EqualFold(existing, name) {
				return
			}
		}
		out = append(out, name)
	}
	if strings.EqualFold(b, "wt-mirror.exe") || strings.EqualFold(b, "iflyterm.exe") {
		addIfMissing("wt-mirror.exe")
		addIfMissing("iflyterm.exe")
	}
	return out
}

func isManagedBackupFileName(fileName, exeBase string) bool {
	lower := strings.ToLower(fileName)
	base := strings.ToLower(exeBase)
	if lower == "" || base == "" || lower == base {
		return false
	}
	for _, tag := range []string{".old", ".prev"} {
		prefix := base + tag
		if lower == prefix || strings.HasPrefix(lower, prefix+".") || strings.HasPrefix(lower, prefix+"-") {
			return true
		}
	}
	return false
}

func pruneOldBackupBinariesInDir(dir, targetBase string, keepLatest int) {
	if dir == "" || targetBase == "" {
		return
	}
	if keepLatest < 0 {
		keepLatest = 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type backupCandidate struct {
		name    string
		modNano int64
	}
	for _, base := range managedBackupTargetBases(targetBase) {
		var matches []backupCandidate
		for _, e := range entries {
			if !e.Type().IsRegular() || !isManagedBackupFileName(e.Name(), base) {
				continue
			}
			fi, ferr := e.Info()
			if ferr != nil || !fi.Mode().IsRegular() {
				continue
			}
			matches = append(matches, backupCandidate{name: e.Name(), modNano: fi.ModTime().UnixNano()})
		}
		if len(matches) <= keepLatest {
			continue
		}
		sort.Slice(matches, func(i, j int) bool {
			if matches[i].modNano != matches[j].modNano {
				return matches[i].modNano > matches[j].modNano
			}
			return strings.ToLower(matches[i].name) > strings.ToLower(matches[j].name)
		})
		for _, old := range matches[keepLatest:] {
			_ = os.Remove(filepath.Join(dir, old.name))
		}
	}
}

func shouldAutoApplyOnCommand(cmd string) bool {
	switch strings.ToLower(strings.TrimSpace(cmd)) {
	case "", "upgrade", "update", "rollback", "version", "-v", "--version", "help", "-h", "--help", "hook", "mcp", "mcp-diag":
		return false
	default:
		return true
	}
}

func isAutoUpdateEnabled() (enabled bool, forceOnDev bool) {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("IFLYTERM_AUTO_UPDATE")))
	switch raw {
	case "0", "false", "off", "no", "disable", "disabled":
		return false, false
	case "force":
		return true, true
	default:
		return true, false
	}
}

// maybeApplyStagedUpdateAndReexec checks at CLI startup whether a verified newer version was
// downloaded in the background. If so, it swaps the binary and seamlessly re-execs into the
// new version (just like agy / Claude Code CLI). Fast-path when no update is staged is one Stat.
func maybeApplyStagedUpdateAndReexec(args []string) {
	if os.Getenv(updateReexecGuardEnv) == "1" {
		// Clear guard immediately so child shells and daemon-spawned tabs do not inherit it.
		_ = os.Unsetenv(updateReexecGuardEnv)
		return
	}
	if len(args) < 2 || !shouldAutoApplyOnCommand(args[1]) {
		return
	}
	// Fast path: single Stat with zero directory creation or ReadDir overhead.
	if _, err := os.Stat(stagedMetaPathReadOnly()); err != nil {
		return
	}

	unlock, locked := acquireGuardLockWithRetry(guardLockTimeout)
	if !locked {
		return
	}
	meta, ok := loadStagedMeta()
	if !ok {
		clearStagedUpdateLocked()
		unlock()
		return
	}
	effCh, _, _, _ := resolveEffectiveUpdateChannel("")
	if !isSafeReleaseTagForChannel(meta.Version, effCh) {
		clearStagedUpdateLocked()
		unlock()
		return
	}
	if !isNewerSemver(meta.Version, currentVersion()) {
		clearStagedUpdateLocked()
		unlock()
		return
	}
	if !verifyStagedBinary(meta) {
		clearStagedUpdateLocked()
		unlock()
		return
	}
	if info, frozen := isVersionFrozen(meta.Version); frozen {
		clearStagedUpdateLocked()
		unlock()
		fmt.Fprintf(os.Stderr, "[update] 已跳过冻结版本 %s (%s)，继续使用当前版本 (%s)。\n", meta.Version, info.Reason, currentVersion())
		return
	}

	targetExe, err := resolveCurrentExecutable()
	if err != nil {
		unlock()
		return
	}
	curVer := currentVersion()
	if err := installWithSafetyNetLocked(targetExe, meta.BinaryPath, meta.BinarySHA256, curVer, meta.Version); err != nil {
		clearStagedUpdateLocked()
		unlock()
		fmt.Fprintf(os.Stderr, "[update] 自动切换到 %s 未通过安全检查，已保留当前版本 (%s): %v\n", meta.Version, curVer, err)
		return
	}
	unlock()

	cmdName := strings.ToLower(strings.TrimSpace(args[1]))
	fmt.Fprintf(os.Stderr, "[iFlyTerm] 已自动升级: %s -> %s（已备份 %s 支持自动回退）\n", curVer, meta.Version, curVer)
	if shouldRestartWebDaemonOnAutoApply(cmdName) {
		deps := defaultStaleWebDaemonDeps()
		deps.allowRollback = true
		if res := syncStaleWebDaemonIfNeeded(targetExe, meta.Version, os.Stderr, deps); res.attempted && res.rolledBack {
			// New web daemon failed health-check and auto-rolled back to LKG; continue this CLI command on known-good curVer.
			return
		}
	}
	startTime := time.Now()
	code, childPID, started := reexecSupervisedChild(targetExe, args, updateReexecGuardEnv, func(pid uint32) {
		registerTrialBootPID(meta.Version, pid, cmdName)
	})
	if !started {
		// Child process failed to even launch: immediately roll back and freeze bad version,
		// then seamlessly continue executing this known-good binary.
		reason := fmt.Sprintf("升级后进程无法启动 (%s)", meta.Version)
		if toVer, rbErr := rollbackAndFreezeNow(targetExe, meta.Version, reason); rbErr == nil {
			fmt.Fprintf(os.Stderr, "[iFlyTerm] 新版本 %s 无法启动，已主动冻结并自动回退至 %s。\n", meta.Version, toVer)
		}
		return
	}
	// Only treat early non-zero exit as a wrapper crash if this is a tracked runtime command (run/web)
	// AND the child's PID is STILL in PendingTrial.ActiveBoots (meaning it crashed abruptly without
	// cleanly unregistering its boot PID — never misclassify normal user non-zero shell commands!).
	if code != 0 && shouldTrackTrialBootOnCommand(cmdName) && time.Since(startTime) < trialConfirmDelay {
		if isBootPIDStillActiveInTrial(meta.Version, childPID) {
			reason := fmt.Sprintf("升级后立即异常退出 (exit=%d)", code)
			if toVer, rbErr := rollbackAndFreezeNow(targetExe, meta.Version, reason); rbErr == nil {
				fmt.Fprintf(os.Stderr, "[iFlyTerm] 检测到新版本 %s 刚启动即崩溃 (exit=%d)，已主动冻结并自动回退至 %s！\n", meta.Version, code, toVer)
				// Continue executing in this known-good process so the user's terminal tab stays alive.
				return
			}
		}
	}
	os.Exit(code)
}

// startAutoUpdateLoop runs inside the long-lived `web` daemon to periodically check GitHub Releases
// and silently stage verified updates for automatic switching on next startup.
func startAutoUpdateLoop(ctx context.Context) {
	cleanupBackupsIfStable := func(guardSt updateGuardState) {
		if runtime.GOOS == "windows" && guardSt.PendingTrial == nil {
			if targetExe, err := resolveCurrentExecutable(); err == nil {
				cleanupOldBackupBinaries(targetExe)
			}
		}
	}
	cleanupBackupsIfStable(loadGuardState())
	enabled, forceOnDev := isAutoUpdateEnabled()
	if !enabled || (isDevVersion(currentVersion()) && !forceOnDev) {
		// Even when auto-update is disabled or on local/dev builds, periodically prune
		// unlocked old `.old*`/`.prev*` backups on Windows once older tabs exit.
		if runtime.GOOS == "windows" {
			go func() {
				ticker := time.NewTicker(updateCheckInterval)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
						cleanupBackupsIfStable(loadGuardState())
					}
				}
			}()
		}
		return
	}

	shouldSkipAutoCheck := func(st updateCheckState, effCh string, forced bool) bool {
		if forced || st.LastCheckedAt.IsZero() {
			return false
		}
		if st.Channel != "" && st.Channel != effCh {
			return false
		}
		return time.Since(st.LastCheckedAt) < updateCheckInterval
	}

	runOnce := func(forced bool) {
		guardSt := loadGuardState()
		cleanupBackupsIfStable(guardSt)
		if !guardSt.AutoUpdatePausedUntil.IsZero() && time.Now().UTC().Before(guardSt.AutoUpdatePausedUntil) {
			return
		}
		effCh, _, _, _ := resolveEffectiveUpdateChannel("")
		st := loadCheckState()
		if shouldSkipAutoCheck(st, effCh, forced) {
			return
		}
		// Use dedicated downloadLockName so long HTTP downloads never block guard.lock / rollback!
		unlock, locked := acquireUpdateLock(downloadLockName)
		if !locked {
			return
		}
		defer unlock()

		// Re-check pause, active channel, and timestamp under lock.
		guardSt = loadGuardState()
		if !guardSt.AutoUpdatePausedUntil.IsZero() && time.Now().UTC().Before(guardSt.AutoUpdatePausedUntil) {
			return
		}
		effCh, _, _, _ = resolveEffectiveUpdateChannel("")
		st = loadCheckState()
		if shouldSkipAutoCheck(st, effCh, forced) {
			return
		}

		tiers, err := buildUpdateProxyTiers("")
		if err != nil {
			return
		}
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()

		rel, err := fetchLatestServerReleaseForChannel(checkCtx, effCh, tiers)
		st.LastCheckedAt = time.Now().UTC()
		st.Channel = effCh
		if err != nil {
			st.LastError = err.Error()
			saveCheckState(st)
			return
		}
		st.LatestVersion = rel.VersionTag
		st.LastError = ""
		saveCheckState(st)

		if !isNewerSemver(rel.VersionTag, currentVersion()) && !forceOnDev {
			return
		}
		if info, frozen := isVersionFrozenInState(guardSt, rel.VersionTag); frozen {
			fmt.Printf("[update] 跳过已冻结版本 %s（原因: %s）。\n", rel.VersionTag, info.Reason)
			return
		}
		if existing, ok := loadStagedMeta(); ok &&
			strings.EqualFold(existing.Version, rel.VersionTag) &&
			strings.EqualFold(existing.AssetSHA256, rel.ExpectedSHA256) &&
			verifyStagedBinary(existing) {
			return
		}
		meta, via, err := downloadAndStageRelease(checkCtx, rel, tiers, nil)
		if err != nil {
			st.LastError = err.Error()
			saveCheckState(st)
			return
		}
		// Re-check frozen status and active channel in case this version was frozen or
		// the channel was switched back to stable while downloading.
		curEffCh, _, _, _ := resolveEffectiveUpdateChannel("")
		if !isSafeReleaseTagForChannel(meta.Version, curEffCh) {
			if gu, gl := acquireGuardLockWithRetry(guardLockTimeout); gl {
				clearStagedUpdateLocked()
				gu()
				invalidateStagedAPICache()
			}
			fmt.Printf("[update] 下载完成后检测到通道已切换为 %s，已放弃暂存版本 %s。\n", curEffCh, meta.Version)
			return
		}
		if info, frozen := isVersionFrozen(meta.Version); frozen {
			if gu, gl := acquireGuardLockWithRetry(guardLockTimeout); gl {
				clearStagedUpdateLocked()
				gu()
				invalidateStagedAPICache()
			}
			fmt.Printf("[update] 下载完成后检测到版本 %s 已被冻结（%s），已放弃暂存。\n", meta.Version, info.Reason)
			return
		}
		fmt.Printf("[update] 已后台下载并校验新版本 %s -> %s（通道: %s, 来源: %s），下次启动或执行 iflyterm upgrade 时自动切换。\n", currentVersion(), meta.Version, effCh, via)
	}

	go func() {
		initialForced := false
		select {
		case <-ctx.Done():
			return
		case <-time.After(25 * time.Second):
		case <-autoUpdatePokeCh:
			initialForced = true
		}
		runOnce(initialForced)

		ticker := time.NewTicker(updateCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runOnce(false)
			case <-autoUpdatePokeCh:
				runOnce(true)
			}
		}
	}()
}

// stagedUpdateVersionForAPI returns the staged newer version tag if verified and ready.
// Uses an in-process cache keyed by file metadata so high-frequency API polling never re-hashes ~15MB binaries.
func stagedUpdateVersionForAPI() string {
	metaPath := stagedMetaPathReadOnly()
	mfi, err := os.Stat(metaPath)
	if err != nil {
		return ""
	}
	curVer := currentVersion()
	effCh, _, _, _ := resolveEffectiveUpdateChannel("")
	var guardExists bool
	var guardModNano, guardSize int64
	if gfi, gerr := os.Stat(guardStatePathReadOnly()); gerr == nil {
		guardExists = true
		guardModNano = gfi.ModTime().UnixNano()
		guardSize = gfi.Size()
	}

	stagedAPICacheMu.Lock()
	if stagedAPICache.metaPath == metaPath &&
		stagedAPICache.metaModNano == mfi.ModTime().UnixNano() &&
		stagedAPICache.metaSize == mfi.Size() &&
		stagedAPICache.guardExists == guardExists &&
		stagedAPICache.guardModNano == guardModNano &&
		stagedAPICache.guardSize == guardSize &&
		stagedAPICache.curVer == curVer &&
		stagedAPICache.effectiveChannel == effCh {
		if stagedAPICache.resultVer == "" {
			stagedAPICacheMu.Unlock()
			return ""
		}
		if bfi, berr := os.Lstat(stagedAPICache.binPath); berr == nil &&
			bfi.Mode().IsRegular() &&
			bfi.ModTime().UnixNano() == stagedAPICache.binModNano &&
			bfi.Size() == stagedAPICache.binSize {
			res := stagedAPICache.resultVer
			stagedAPICacheMu.Unlock()
			return res
		}
	}
	stagedAPICacheMu.Unlock()

	meta, ok := loadStagedMeta()
	resVer := ""
	var binModNano, binSize int64
	if ok && isSafeReleaseTagForChannel(meta.Version, effCh) && isNewerSemver(meta.Version, curVer) && verifyStagedBinary(meta) {
		if _, frozen := isVersionFrozen(meta.Version); !frozen {
			if bfi, berr := os.Lstat(meta.BinaryPath); berr == nil && bfi.Mode().IsRegular() {
				resVer = meta.Version
				binModNano = bfi.ModTime().UnixNano()
				binSize = bfi.Size()
			}
		}
	}

	stagedAPICacheMu.Lock()
	stagedAPICache.metaPath = metaPath
	stagedAPICache.metaModNano = mfi.ModTime().UnixNano()
	stagedAPICache.metaSize = mfi.Size()
	stagedAPICache.guardExists = guardExists
	stagedAPICache.guardModNano = guardModNano
	stagedAPICache.guardSize = guardSize
	stagedAPICache.binPath = meta.BinaryPath
	stagedAPICache.binModNano = binModNano
	stagedAPICache.binSize = binSize
	stagedAPICache.binSHA256 = meta.BinarySHA256
	stagedAPICache.curVer = curVer
	stagedAPICache.effectiveChannel = effCh
	stagedAPICache.resultVer = resVer
	stagedAPICacheMu.Unlock()
	return resVer
}

func runVersionCLI() int {
	ver := currentVersion()
	if buildCommit != "" {
		fmt.Printf("iFlyTerm %s (%s, %s/%s)\n", ver, buildCommit, runtime.GOOS, runtime.GOARCH)
	} else {
		fmt.Printf("iFlyTerm %s (%s/%s)\n", ver, runtime.GOOS, runtime.GOARCH)
	}
	effCh, _, _, _ := resolveEffectiveUpdateChannel("")
	if meta, ok := loadStagedMeta(); ok && isSafeReleaseTagForChannel(meta.Version, effCh) && isNewerSemver(meta.Version, ver) && verifyStagedBinary(meta) {
		if _, frozen := isVersionFrozen(meta.Version); !frozen {
			fmt.Printf("已暂存待切换新版本: %s -> %s（下次启动自动生效，或运行 iflyterm upgrade 立即生效）\n", ver, meta.Version)
		}
	}
	if lkg, ok := loadLKGMeta(); ok && verifyLKGBinary(lkg) {
		fmt.Printf("可用回退备份 (LKG): %s（运行 iflyterm rollback 可立即回退）\n", lkg.Version)
	}
	guardSt := loadGuardState()
	if len(guardSt.FrozenVersions) > 0 {
		var list []string
		for _, fv := range guardSt.FrozenVersions {
			list = append(list, fmt.Sprintf("%s (%s)", fv.Version, fv.Reason))
		}
		fmt.Printf("已冻结问题版本: %s（运行 iflyterm upgrade --unfreeze all 可解冻）\n", strings.Join(list, "; "))
	}
	if guardSt.LastRollback != nil && !isLastRollbackStale(guardSt.LastRollback, ver) {
		fmt.Printf("最近一次自动/手动回退: %s -> %s (%s)\n", guardSt.LastRollback.FromVersion, guardSt.LastRollback.ToVersion, guardSt.LastRollback.Reason)
	}
	return 0
}

func runUpgradeCLI(args []string) int {
	checkOnly := false
	stageOnly := false
	force := false
	noRestart := false
	doRollback := false
	doUnfreeze := false
	unfreezeTarget := ""
	customProxy := ""
	cliChannel := ""
	setChannelArg := ""

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--check", "-c":
			checkOnly = true
		case "--stage-only", "--download-only":
			stageOnly = true
		case "--force", "-f":
			force = true
		case "--no-restart":
			noRestart = true
		case "--rollback":
			doRollback = true
		case "--unfreeze":
			doUnfreeze = true
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				unfreezeTarget = args[i]
			} else {
				unfreezeTarget = "all"
			}
		case "--proxy":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "错误: --proxy 缺少 HTTPS 代理地址")
				return 2
			}
			i++
			customProxy = args[i]
		case "--channel":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "错误: --channel 缺少通道名（stable 或 beta）")
				return 2
			}
			i++
			ch, ok := normalizeUpdateChannel(args[i])
			if !ok {
				fmt.Fprintf(os.Stderr, "错误: 无效通道 %q（仅支持 stable 或 beta）\n", args[i])
				return 2
			}
			cliChannel = ch
		case "--prerelease":
			cliChannel = updateChannelBeta
		case "--set-channel":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "错误: --set-channel 缺少通道名（stable 或 beta）")
				return 2
			}
			i++
			ch, ok := normalizeUpdateChannel(args[i])
			if !ok {
				fmt.Fprintf(os.Stderr, "错误: 无效通道 %q（仅支持 stable 或 beta）\n", args[i])
				return 2
			}
			setChannelArg = ch
		case "-h", "--help":
			fmt.Println(`用法: iflyterm upgrade [选项]

选项:
  --check, -c               仅检查最新版本，不下载也不安装
  --stage-only              仅下载并校验暂存，下次启动时自动切换
  --force, -f               即使当前已是同版本/开发版/已冻结版本也强制重新安装
  --no-restart              替换可执行文件后不自动重启运行中的 web 守护进程
  --channel <stable|beta>   本次升级临时指定通道（不修改持久化配置）
  --prerelease              等价于 --channel beta
  --set-channel <stable|beta> 持久化设置默认更新通道并退出
  --rollback                立即回退到升级前自动备份的上一个稳定版本 (LKG)
  --unfreeze [ver|all]      解除指定版本（或全部）崩溃冻结状态
  --proxy <url>             临时指定 HTTPS 加速代理（或 "direct" 直连 GitHub）`)
			return 0
		default:
			fmt.Fprintf(os.Stderr, "未知选项: %s\n", args[i])
			return 2
		}
	}
	if setChannelArg != "" {
		res, err := setUpdateChannel(setChannelArg, "cli", "", true)
		if err != nil {
			fmt.Fprintf(os.Stderr, "设置更新通道失败: %v\n", err)
			return 1
		}
		fmt.Printf("已将更新通道设置为: %s（当前版本: %s）\n", res.Channel, res.CurrentVersion)
		return 0
	}
	if doRollback {
		var rbArgs []string
		if noRestart {
			rbArgs = append(rbArgs, "--no-restart")
		}
		return runRollbackCLI(rbArgs)
	}
	if doUnfreeze {
		return unfreezeVersionsCLI(unfreezeTarget)
	}

	curVer := currentVersion()
	baseChannel, _, _, _ := resolveEffectiveUpdateChannel("")
	effectiveChannel := baseChannel
	if cliCh, ok := normalizeUpdateChannel(cliChannel); ok {
		effectiveChannel = cliCh
	}
	remoteTriggered := os.Getenv(remoteUpgradeTriggerEnv) == "1"
	remoteStartedAt := time.Now().UTC()
	remoteFromVer := curVer
	recordRemoteState := func(state, targetVer, errMsg string) {
		if !remoteTriggered {
			return
		}
		st := remoteUpgradeState{
			State:         state,
			FromVersion:   remoteFromVer,
			TargetVersion: targetVer,
			Error:         truncateRemoteUpgradeErr(errMsg),
			PID:           uint32(os.Getpid()),
			StartedAt:     remoteStartedAt,
		}
		if state != "running" {
			st.FinishedAt = time.Now().UTC()
		}
		saveRemoteUpgradeState(st)
	}
	recordRemoteState("running", "", "")

	tiers, err := buildUpdateProxyTiers(customProxy)
	if err != nil {
		recordRemoteState("failed", "", fmt.Sprintf("代理配置错误: %v", err))
		fmt.Fprintf(os.Stderr, "代理配置错误: %v\n", err)
		return 2
	}

	fmt.Printf("当前版本: %s (%s/%s, 通道: %s)\n", curVer, runtime.GOOS, runtime.GOARCH, effectiveChannel)
	if effectiveChannel == updateChannelBeta {
		fmt.Println("正在检查最新 Beta 体验版本...")
	} else {
		fmt.Println("正在检查最新正式版本...")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	rel, err := fetchLatestServerReleaseForChannel(ctx, effectiveChannel, tiers)
	if err != nil {
		if info, alive := readRunningWebDaemonInfo(); alive && info.PID != uint32(os.Getpid()) && isWebDaemonVersionStale(info.Version, curVer) {
			fmt.Fprintf(os.Stderr, "提示: 本机磁盘已是 %s，但后台 web 守护进程仍运行旧版本 (%s)，可执行 `iflyterm web-daemon stop && iflyterm web-daemon start`（或重启系统托管服务）立即生效。\n", curVer, displayDaemonVersion(info.Version))
		}
		recordRemoteState("failed", "", fmt.Sprintf("检查更新失败: %v", err))
		fmt.Fprintf(os.Stderr, "检查更新失败: %v\n", err)
		return 1
	}

	saveCLICheckStateIfNotOverride(cliChannel, effectiveChannel, baseChannel, rel.VersionTag)

	needsUpgrade := force || isDevVersion(curVer) || isNewerSemver(rel.VersionTag, curVer)
	if !needsUpgrade {
		if info, alive := readRunningWebDaemonInfo(); alive && info.PID != uint32(os.Getpid()) && isWebDaemonVersionStale(info.Version, curVer) {
			if strings.TrimSpace(info.Version) != "" {
				remoteFromVer = strings.TrimSpace(info.Version)
			}
			if checkOnly || stageOnly || noRestart {
				recordRemoteState("up_to_date", curVer, "")
				fmt.Printf("当前磁盘版本已是最新 (%s)，但后台 web 守护进程仍运行旧版本 (%s)；运行 `iflyterm upgrade` 或 `iflyterm web-daemon stop && iflyterm web-daemon start` 可立即重启生效。\n", curVer, displayDaemonVersion(info.Version))
				return 0
			}
			targetExe, exeErr := resolveCurrentExecutable()
			if exeErr != nil {
				recordRemoteState("failed", curVer, fmt.Sprintf("无法定位当前可执行文件: %v", exeErr))
				fmt.Fprintf(os.Stderr, "无法定位当前可执行文件: %v\n", exeErr)
				return 1
			}
			recordRemoteState("running", curVer, "")
			deps := defaultStaleWebDaemonDeps()
			deps.allowRollback = hasActivePendingTrialWithLKG(curVer)
			res := syncStaleWebDaemonIfNeeded(targetExe, curVer, os.Stdout, deps)
			if res.attempted {
				if !res.succeeded {
					recordRemoteState("failed", curVer, res.errMsg)
					return 1
				}
				recordRemoteState("succeeded", curVer, "")
				fmt.Printf("已完成守护进程版本切换: %s -> %s\n", displayDaemonVersion(res.prevVersion), curVer)
				return 0
			}
		}
		recordRemoteState("up_to_date", rel.VersionTag, "")
		fmt.Printf("当前已是最新版本 (%s)。\n", rel.VersionTag)
		return 0
	}
	recordRemoteState("running", rel.VersionTag, "")

	fmt.Printf("发现新版本: %s -> %s（安装包: %s）\n", curVer, rel.VersionTag, rel.AssetName)
	if info, frozen := isVersionFrozen(rel.VersionTag); frozen && !force {
		recordRemoteState("failed", rel.VersionTag, fmt.Sprintf("版本 %s 因先前异常已冻结（%s）", rel.VersionTag, info.Reason))
		fmt.Fprintf(os.Stderr, "版本 %s 因先前异常已被主动冻结（原因: %s）。\n", rel.VersionTag, info.Reason)
		fmt.Fprintf(os.Stderr, "为防止破坏终端会话已拒绝自动安装；如需强行安装，请加 --force 或先执行 iflyterm upgrade --unfreeze %s。\n", rel.VersionTag)
		return 1
	}
	if checkOnly {
		if meta, ok := loadStagedMeta(); ok && strings.EqualFold(meta.Version, rel.VersionTag) && verifyStagedBinary(meta) {
			fmt.Println("该版本已后台下载并校验就绪，下次启动自动切换，或运行 `iflyterm upgrade` 立即生效。")
		} else {
			fmt.Println("运行 `iflyterm upgrade` 立即升级，或 `iflyterm upgrade --stage-only` 预下载待下次启动切换。")
		}
		return 0
	}

	dlUnlock, dlLocked := acquireUpdateLock(downloadLockName)
	if !dlLocked {
		recordRemoteState("failed", rel.VersionTag, "另一个下载/升级任务正在进行中")
		fmt.Fprintln(os.Stderr, "另一个下载/升级任务正在进行中，请稍后再试。")
		return 1
	}

	meta, _, err := downloadAndStageRelease(ctx, rel, tiers, func(msg string) {
		fmt.Println(" ", msg)
	})
	dlUnlock()
	if err != nil {
		recordRemoteState("failed", rel.VersionTag, fmt.Sprintf("下载或校验失败: %v", err))
		fmt.Fprintf(os.Stderr, "下载或校验失败: %v\n", err)
		return 1
	}
	fmt.Printf("已准备版本 %s（启动自检已通过）。\n", meta.Version)

	if stageOnly {
		fmt.Println("已暂存更新包，下次启动终端或 web 服务时将自动切换到新版本。")
		return 0
	}

	targetExe, err := resolveCurrentExecutable()
	if err != nil {
		recordRemoteState("failed", rel.VersionTag, fmt.Sprintf("无法定位当前可执行文件: %v", err))
		fmt.Fprintf(os.Stderr, "无法定位当前可执行文件: %v\n", err)
		return 1
	}

	unlock, locked := acquireGuardLockWithRetry(guardLockTimeout)
	if !locked {
		recordRemoteState("failed", rel.VersionTag, "另一个升级守护操作正在进行中")
		fmt.Fprintln(os.Stderr, "另一个升级守护操作正在进行中，请稍后再试。")
		return 1
	}
	if force {
		st := loadGuardState()
		key := normalizeVersionKey(rel.VersionTag)
		if st.FrozenVersions != nil {
			if _, ok := st.FrozenVersions[key]; ok {
				delete(st.FrozenVersions, key)
				st.AutoUpdatePausedUntil = time.Time{}
				saveGuardStateLocked(st)
			}
		}
	}
	if err := installWithSafetyNetLocked(targetExe, meta.BinaryPath, meta.BinarySHA256, curVer, rel.VersionTag); err != nil {
		unlock()
		recordRemoteState("failed", rel.VersionTag, fmt.Sprintf("安装新版本失败: %v", err))
		fmt.Fprintf(os.Stderr, "安装新版本失败: %v\n", err)
		return 1
	}
	unlock()
	fmt.Printf("已替换可执行文件: %s (%s -> %s，已自动备份 %s 作为回退版本)\n", targetExe, curVer, rel.VersionTag, curVer)

	if !noRestart {
		outcome := restartWebDaemonForVersionWithStatus(targetExe, rel.VersionTag, os.Stdout)
		if outcome.wasRunning && outcome.stopFailed {
			msg := fmt.Sprintf("新版本 %s 已安装，但停止旧 web 守护进程 (PID=%d) 失败 (%v)；未启动新版亦未冻结 %s，请手动重启 web 服务或系统计划任务",
				rel.VersionTag, outcome.prevInfo.PID, outcome.stopErr, rel.VersionTag)
			recordRemoteState("failed", rel.VersionTag, msg)
			fmt.Fprintf(os.Stderr, "[警告] %s。\n", msg)
			return 1
		}
		if outcome.wasRunning && !outcome.startedOK {
			fmt.Fprintf(os.Stderr, "[警告] 新版 %s web 守护进程启动失败，正在自动冻结并回退至稳定版本...\n", rel.VersionTag)
			if rolledTo, rbErr := rollbackAndFreezeNow(targetExe, rel.VersionTag, "升级后 web 守护进程未能健康启动"); rbErr == nil {
				recordRemoteState("failed", rel.VersionTag, fmt.Sprintf("升级 %s 启动失败，已自动回退至 %s", rel.VersionTag, rolledTo))
				fmt.Fprintf(os.Stderr, "[iFlyTerm] 已自动回退至 %s 并冻结 %s，正在重新拉起 web 服务...\n", rolledTo, rel.VersionTag)
				prevInfo := outcome.prevInfo
				prevInfo.Version = rolledTo
				restartWebDaemonWithFallback(targetExe, prevInfo, outcome.managedBySvc)
				return 1
			} else {
				recordRemoteState("failed", rel.VersionTag, fmt.Sprintf("升级启动失败且回退异常: %v", rbErr))
				fmt.Fprintf(os.Stderr, "[警告] 自动回退失败: %v（请检查 web.log 或运行 iflyterm rollback）\n", rbErr)
				return 1
			}
		}
		if outcome.wasRunning && outcome.prevInfo.PID != 0 {
			if curInfo, alive := readRunningWebDaemonInfo(); alive && curInfo.PID == outcome.prevInfo.PID {
				recordRemoteState("failed", rel.VersionTag, "新版本已安装，但旧 web 服务未能自动重启，请手动重启 web 服务")
				fmt.Printf("已安装新版本 %s，请手动重启旧 web 服务以生效。\n", rel.VersionTag)
				return 0
			}
		}
	}
	recordRemoteState("succeeded", rel.VersionTag, "")
	fmt.Printf("升级完成: %s -> %s\n", curVer, rel.VersionTag)
	return 0
}

type savedWebDaemonInfo struct {
	PID           uint32   `json:"pid"`
	Port          int      `json:"port"`
	Addrs         []string `json:"addrs,omitempty"`
	Token         string   `json:"token,omitempty"`
	NoAuth        bool     `json:"no_auth"`
	AllowLAN      bool     `json:"allow_lan"`
	Args          []string `json:"args"`
	Version       string   `json:"version"`
	ProcStartNano int64    `json:"proc_start_nano,omitempty"`
	Role          string   `json:"role,omitempty"`
}

func displayDaemonVersion(ver string) string {
	v := strings.TrimSpace(ver)
	if v == "" {
		return "未知旧版"
	}
	return v
}

// isWebDaemonVersionStale reports whether a running web daemon's version lags behind
// the installed disk binary version. Non-SemVer / dev / voicebeta disk builds never trigger restarts,
// and a daemon already running the same or a newer version is never considered stale.
func isWebDaemonVersionStale(runningVer, binaryVer string) bool {
	bin := strings.TrimSpace(binaryVer)
	if isDevVersion(bin) {
		return false
	}
	if _, ok := parseSemver(bin); !ok {
		return false
	}
	run := strings.TrimSpace(runningVer)
	if normalizeVersionKey(run) == normalizeVersionKey(bin) {
		return false
	}
	if run == "" {
		return true
	}
	if _, ok := parseSemver(run); !ok {
		return isDevVersion(run)
	}
	return isNewerSemver(bin, run)
}

func hasActivePendingTrialWithLKG(version string) bool {
	st := loadGuardState()
	if st.PendingTrial == nil || normalizeVersionKey(st.PendingTrial.Version) != normalizeVersionKey(version) {
		return false
	}
	lkg, ok := loadLKGMeta()
	if !ok {
		return false
	}
	return verifyLKGBinary(lkg)
}

func shouldRestartWebDaemonOnAutoApply(cmdName string) bool {
	switch strings.ToLower(strings.TrimSpace(cmdName)) {
	case "web", "web-daemon", "caddy":
		return false
	default:
		return true
	}
}

type webDaemonRestartOutcome struct {
	wasRunning   bool
	startedOK    bool
	stopFailed   bool
	stopErr      error
	prevInfo     savedWebDaemonInfo
	managedBySvc bool
}

type staleWebDaemonDeps struct {
	selfPID           uint32
	allowRollback     bool
	readInfo          func() (savedWebDaemonInfo, bool)
	restart           func(targetExe string, out io.Writer) (wasRunning bool, startedOK bool, prevInfo savedWebDaemonInfo, managedBySvc bool)
	restartForVersion func(targetExe, expectedVersion string, out io.Writer) (wasRunning bool, startedOK bool, prevInfo savedWebDaemonInfo, managedBySvc bool)
	restartDetailed   func(targetExe, expectedVersion string, out io.Writer) webDaemonRestartOutcome
	rollback          func(targetExe, badVersion, reason string) (string, error)
	restartAfter      func(targetExe string, prevInfo savedWebDaemonInfo, managedBySvc bool, out io.Writer)
}

func defaultStaleWebDaemonDeps() staleWebDaemonDeps {
	return staleWebDaemonDeps{
		selfPID:           uint32(os.Getpid()),
		allowRollback:     false,
		readInfo:          readRunningWebDaemonInfo,
		restart:           restartWebDaemonIfRunningTo,
		restartForVersion: restartWebDaemonIfRunningForVersionTo,
		restartDetailed:   restartWebDaemonForVersionWithStatus,
		rollback:          rollbackAndFreezeNow,
		restartAfter:      restartWebDaemonWithFallbackTo,
	}
}

type staleWebDaemonSyncResult struct {
	attempted   bool
	succeeded   bool
	rolledBack  bool
	stopFailed  bool
	prevVersion string
	errMsg      string
}

// syncStaleWebDaemonIfNeeded restarts a running web daemon when its reported version in web.json
// is older than binaryVer (e.g. after startup auto-apply swapped the binary on disk without
// restarting the background service). Messages are written to out (use os.Stderr for CLI
// startup paths so --json commands keep stdout clean).
func syncStaleWebDaemonIfNeeded(targetExe, binaryVer string, out io.Writer, deps staleWebDaemonDeps) staleWebDaemonSyncResult {
	if out == nil {
		out = os.Stdout
	}
	info, alive := deps.readInfo()
	if !alive || info.PID == 0 || info.PID == deps.selfPID || !isWebDaemonVersionStale(info.Version, binaryVer) {
		return staleWebDaemonSyncResult{}
	}
	fmt.Fprintf(out, "检测到后台 web 守护进程仍运行旧版本 (%s)，正在无缝重启以切换至 %s...\n", displayDaemonVersion(info.Version), binaryVer)
	var outcome webDaemonRestartOutcome
	switch {
	case deps.restartDetailed != nil:
		outcome = deps.restartDetailed(targetExe, binaryVer, out)
	case deps.restartForVersion != nil:
		outcome.wasRunning, outcome.startedOK, outcome.prevInfo, outcome.managedBySvc = deps.restartForVersion(targetExe, binaryVer, out)
	default:
		outcome.wasRunning, outcome.startedOK, outcome.prevInfo, outcome.managedBySvc = deps.restart(targetExe, out)
	}
	if !outcome.wasRunning {
		return staleWebDaemonSyncResult{}
	}
	res := staleWebDaemonSyncResult{
		attempted:   true,
		prevVersion: info.Version,
	}
	if outcome.stopFailed {
		res.stopFailed = true
		res.errMsg = fmt.Sprintf("停止旧 web 守护进程 (PID=%d) 失败 (%v)，未启动新版亦未冻结 %s，请手动重启 web 服务或系统计划任务",
			outcome.prevInfo.PID, outcome.stopErr, binaryVer)
		fmt.Fprintf(os.Stderr, "[警告] %s。\n", res.errMsg)
		return res
	}
	if !outcome.startedOK {
		if deps.allowRollback && deps.rollback != nil {
			fmt.Fprintf(os.Stderr, "[警告] 新版 %s web 守护进程启动失败，正在尝试自动冻结并回退至稳定版本...\n", binaryVer)
			if rolledTo, rbErr := deps.rollback(targetExe, binaryVer, "升级后 web 守护进程未能健康启动"); rbErr == nil {
				res.rolledBack = true
				res.errMsg = fmt.Sprintf("升级 %s 启动失败，已自动回退至 %s", binaryVer, rolledTo)
				fmt.Fprintf(os.Stderr, "[iFlyTerm] 已自动回退至 %s 并冻结 %s，正在重新拉起 web 服务...\n", rolledTo, binaryVer)
				if deps.restartAfter != nil {
					prevInfo := outcome.prevInfo
					prevInfo.Version = rolledTo
					deps.restartAfter(targetExe, prevInfo, outcome.managedBySvc, out)
				}
				return res
			} else {
				res.errMsg = fmt.Sprintf("重启新版 web 守护进程失败且无法回退: %v", rbErr)
				fmt.Fprintf(os.Stderr, "[警告] %s（请检查 web.log 或运行 iflyterm web-daemon stop && iflyterm web-daemon start）\n", res.errMsg)
				return res
			}
		}
		res.errMsg = fmt.Sprintf("重启新版 %s web 守护进程超时或失败，请检查 web.log 或运行 iflyterm web-daemon stop && iflyterm web-daemon start", binaryVer)
		fmt.Fprintf(os.Stderr, "[警告] %s。\n", res.errMsg)
		return res
	}
	curInfo, stillAlive := deps.readInfo()
	if !stillAlive || (outcome.prevInfo.PID != 0 && curInfo.PID == outcome.prevInfo.PID) {
		res.errMsg = "磁盘已是最新版本，但旧 web 服务未能自动切换，请手动重启 web 服务"
		fmt.Fprintf(os.Stderr, "[警告] %s。\n", res.errMsg)
		return res
	}
	if isWebDaemonVersionStale(curInfo.Version, binaryVer) {
		res.errMsg = fmt.Sprintf("web 守护进程已重启 (PID=%d) 但运行版本仍为旧版 (%s)，请检查系统服务配置指向的可执行文件路径", curInfo.PID, displayDaemonVersion(curInfo.Version))
		fmt.Fprintf(os.Stderr, "[警告] %s。\n", res.errMsg)
		return res
	}
	res.succeeded = true
	return res
}

var (
	// Configurable timeouts & test hooks for web daemon identity verification, stop, and health probing.
	webDaemonStartTimeout   = 15 * time.Second
	webDaemonPollInterval   = 150 * time.Millisecond
	webDaemonHealthInterval = 1500 * time.Millisecond
	webDaemonHealthWindow   = 3 * time.Second

	webDaemonIsAliveFn      = isProcessAlive
	webDaemonQueryStartFn   = queryProcessStartTime
	webDaemonQueryCmdArgsFn = queryProcessCommandArgsNative
	webDaemonTerminateFn    = terminateSessionProcess
	webDaemonCallShutdownFn = func() error {
		_, err := callRelayAdmin("POST", "/admin/shutdown", nil, nil, 2*time.Second)
		return err
	}
	webDaemonHealthProbeFn       = defaultProbeWebDaemonHealth
	webDaemonRestartDirectFn     = restartRunningManagedWebServiceDirect
	webDaemonStartManagedSvcFn   = startManagedWebServiceAfterStop
	webDaemonSpawnDetachedFn     = spawnDetachedWebStart
	webDaemonStopGracefulWaitMax = 3 * time.Second
	webDaemonStopKillWaitMax     = 2 * time.Second
)

func isIFlyTermBinaryName(base string) bool {
	b := strings.ToLower(strings.TrimSpace(base))
	if b == "" {
		return false
	}
	return strings.Contains(b, "iflyterm") || strings.Contains(b, "wt-mirror") || strings.Contains(b, "tailterm")
}

func webDaemonFlagTakesValue(tok string) bool {
	if strings.Contains(tok, "=") {
		return false
	}
	switch tok {
	case "-p", "--port",
		"-b", "--bind",
		"-t", "--title",
		"-c", "--config",
		"-o", "--out", "--output",
		"--cwd", "--dir", "--workdir",
		"--state-dir", "--log", "--log-file",
		"--token", "--token-file",
		"--relay-url", "--relay-token", "--relay-token-file",
		"--allowed-hosts", "--ip", "--host", "--invite", "--ttl",
		"--proxy", "--profile", "--shell", "--name", "--role", "--pid",
		"--voice-provider", "--voice-model", "--voice-url", "--voice-key-file":
		return true
	default:
		return false
	}
}

func nextWebDaemonPositionalArg(args []string, startIdx int) (val string, idx int, ok bool) {
	for i := startIdx; i < len(args); i++ {
		tok := strings.ToLower(strings.TrimSpace(args[i]))
		if tok == "" {
			continue
		}
		if tok == "--" {
			return "", -1, false
		}
		if strings.HasPrefix(tok, "-") {
			if webDaemonFlagTakesValue(tok) && i+1 < len(args) {
				i++
			}
			continue
		}
		return tok, i, true
	}
	return "", -1, false
}

// isWebDaemonCommandArgs verifies that argv belongs to an iFlyTerm/wt-mirror web daemon
// process (`web` or `web-daemon start`) while properly skipping value-taking flags
// (e.g. `--port 7681`, `--title web`, `--config path`, `--flag=val`) so `web-daemon --port 7681 start`
// is accepted and `wt-mirror --title web run` is strictly rejected.
func isWebDaemonCommandArgs(args []string) bool {
	if len(args) < 2 {
		return false
	}
	base := strings.ToLower(baseNameAnyOS(args[0]))
	if !isIFlyTermBinaryName(base) {
		return false
	}
	subcmd, subcmdIdx, ok := nextWebDaemonPositionalArg(args, 1)
	if !ok {
		return false
	}
	switch subcmd {
	case "web":
		return true
	case "web-daemon":
		action, _, aok := nextWebDaemonPositionalArg(args, subcmdIdx+1)
		return aok && action == "start"
	case "run", "mcp", "mcp-diag":
		return false
	default:
		return false
	}
}

func verifyWebDaemonProcessIdentity(info savedWebDaemonInfo) error {
	if info.PID == 0 {
		return errors.New("web.json 缺少合法 PID")
	}
	if !webDaemonIsAliveFn(info.PID) {
		return fmt.Errorf("进程 PID=%d 已退出", info.PID)
	}
	if role := strings.ToLower(strings.TrimSpace(info.Role)); role != "" && role != "web-daemon" && role != "web" {
		return fmt.Errorf("web.json 角色不匹配 (%q)", info.Role)
	}
	if info.ProcStartNano > 0 {
		curStart := webDaemonQueryStartFn(info.PID)
		if !curStart.IsZero() {
			diff := curStart.UnixNano() - info.ProcStartNano
			if diff < 0 {
				diff = -diff
			}
			// 5s tolerance accommodates slow startup / AV first-scan jitter while still catching PID reuse.
			if diff > int64(5*time.Second) {
				return fmt.Errorf("PID=%d 进程创建时间与 web.json 不一致，疑似 PID 复用", info.PID)
			}
		}
	}
	args, _ := webDaemonQueryCmdArgsFn(info.PID)
	if !isWebDaemonCommandArgs(args) {
		return fmt.Errorf("PID=%d 命令行校验未通过（非 web 守护进程，排除 run/mcp 误杀）", info.PID)
	}
	return nil
}

func readRunningWebDaemonInfo() (savedWebDaemonInfo, bool) {
	var info savedWebDaemonInfo
	raw, err := os.ReadFile(filepath.Join(stateRootDirReadOnly(), "web.json"))
	if err != nil {
		return info, false
	}
	if err := json.Unmarshal(raw, &info); err != nil || info.PID == 0 {
		return info, false
	}
	if err := verifyWebDaemonProcessIdentity(info); err != nil {
		return info, false
	}
	return info, true
}

func stopRunningWebDaemon(info savedWebDaemonInfo) error {
	if info.PID == 0 {
		return errors.New("无效的 web 守护进程 PID (0)")
	}
	if !webDaemonIsAliveFn(info.PID) {
		return nil
	}
	if err := verifyWebDaemonProcessIdentity(info); err != nil {
		return fmt.Errorf("拒绝停止 PID=%d: %w", info.PID, err)
	}
	if err := webDaemonCallShutdownFn(); err == nil {
		deadline := time.Now().Add(webDaemonStopGracefulWaitMax)
		for time.Now().Before(deadline) {
			if !webDaemonIsAliveFn(info.PID) {
				return nil
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	if !webDaemonIsAliveFn(info.PID) {
		return nil
	}
	// Re-verify process identity right before forced termination to prevent TOCTOU PID-reuse kills.
	if err := verifyWebDaemonProcessIdentity(info); err != nil {
		if !webDaemonIsAliveFn(info.PID) {
			return nil
		}
		return fmt.Errorf("强杀前复核 PID=%d 身份失败（已中止强杀以防误杀）: %w", info.PID, err)
	}
	if err := webDaemonTerminateFn(info.PID); err != nil {
		return fmt.Errorf("终止旧 web 守护进程 (PID=%d) 失败: %w", info.PID, err)
	}
	deadline := time.Now().Add(webDaemonStopKillWaitMax)
	for time.Now().Before(deadline) {
		if !webDaemonIsAliveFn(info.PID) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !webDaemonIsAliveFn(info.PID) {
		return nil
	}
	return fmt.Errorf("旧 web 守护进程 (PID=%d) 终止后仍未退出", info.PID)
}

func buildWebRestartArgs(info savedWebDaemonInfo) []string {
	if len(info.Args) > 0 {
		out := make([]string, len(info.Args))
		copy(out, info.Args)
		return out
	}
	var out []string
	if info.Port > 0 {
		out = append(out, "--port", strconv.Itoa(info.Port))
	}
	if info.NoAuth {
		out = append(out, "--no-auth")
	}
	if info.AllowLAN {
		out = append(out, "--allow-lan")
	}
	return out
}

// buildWebDaemonHealthProbeURLs derives ordered HTTP base URLs for local health probing
// from web.json's bound `addrs` (normalizing 0.0.0.0/empty -> 127.0.0.1 and :: -> [::1],
// preferring loopback first, then explicit LAN/Tailscale bind addresses). Falls back to
// http://127.0.0.1:<port> only when `addrs` has no usable entries.
func buildWebDaemonHealthProbeURLs(info savedWebDaemonInfo) []string {
	var loopbackURLs []string
	var otherURLs []string
	seen := make(map[string]struct{}, len(info.Addrs)+1)

	addAddr := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" {
			return
		}
		host, portStr, err := net.SplitHostPort(s)
		if err != nil {
			return
		}
		portNum, perr := strconv.Atoi(strings.TrimSpace(portStr))
		if perr != nil || portNum <= 0 || portNum > 65535 {
			return
		}
		h := strings.TrimSpace(host)
		switch h {
		case "", "0.0.0.0":
			h = "127.0.0.1"
		case "::":
			h = "::1"
		}
		hp := net.JoinHostPort(h, strconv.Itoa(portNum))
		u := "http://" + hp
		key := strings.ToLower(u)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		isLoop := strings.EqualFold(h, "localhost")
		if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
			isLoop = true
		}
		if isLoop {
			loopbackURLs = append(loopbackURLs, u)
		} else {
			otherURLs = append(otherURLs, u)
		}
	}

	for _, addr := range info.Addrs {
		addAddr(addr)
	}
	if len(loopbackURLs) == 0 && len(otherURLs) == 0 && info.Port > 0 && info.Port <= 65535 {
		loopbackURLs = append(loopbackURLs, fmt.Sprintf("http://127.0.0.1:%d", info.Port))
	}
	return append(loopbackURLs, otherURLs...)
}

func defaultProbeWebDaemonHealth(info savedWebDaemonInfo) bool {
	baseURLs := buildWebDaemonHealthProbeURLs(info)
	if len(baseURLs) == 0 {
		return false
	}
	client := &http.Client{Timeout: 2 * time.Second}
	doProbe := func(baseURL, path string) (int, error) {
		req, err := http.NewRequest(http.MethodGet, baseURL+path, nil)
		if err != nil {
			return 0, err
		}
		if tok := strings.TrimSpace(info.Token); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return resp.StatusCode, nil
	}
	for _, baseURL := range baseURLs {
		code, err := doProbe(baseURL, "/api/health")
		if err == nil && code == http.StatusOK {
			return true
		}
		// Backward compatibility: older/current web.go builds without /api/health return 404.
		if err == nil && code == http.StatusNotFound {
			code2, err2 := doProbe(baseURL, "/api/sessions")
			if err2 == nil && code2 == http.StatusOK {
				return true
			}
		}
	}
	return false
}

func daemonVersionMatchesExpected(actual, expected string) bool {
	exp := strings.TrimSpace(expected)
	if exp == "" || isDevVersion(exp) {
		return true
	}
	return versionsMatch(actual, exp)
}

func waitForNewWebDaemon(oldPID uint32, expectedVersion string, timeout time.Duration) (uint32, bool) {
	if timeout <= 0 {
		timeout = webDaemonStartTimeout
	}
	deadline := time.Now().Add(timeout)
	poll := webDaemonPollInterval
	if poll <= 0 {
		poll = 150 * time.Millisecond
	}
	interval := webDaemonHealthInterval
	if interval <= 0 {
		interval = 1500 * time.Millisecond
	}
	window := webDaemonHealthWindow
	if window <= 0 {
		window = 3 * time.Second
	}

	for time.Now().Before(deadline) {
		newInfo, ok := readRunningWebDaemonInfo()
		if !ok || newInfo.PID == 0 || newInfo.PID == oldPID {
			time.Sleep(poll)
			continue
		}
		if !daemonVersionMatchesExpected(newInfo.Version, expectedVersion) {
			time.Sleep(poll)
			continue
		}
		if !webDaemonHealthProbeFn(newInfo) {
			time.Sleep(poll)
			continue
		}
		// Require continuous healthy probes over webDaemonHealthWindow (default 3s)
		// with at least two 200 OK checks spaced by >= webDaemonHealthInterval (default 1.5s).
		stableSince := time.Now()
		okChecks := 1
		stable := true
		for okChecks < 2 || time.Since(stableSince) < window {
			sleepDur := interval
			if rem := window - time.Since(stableSince); okChecks >= 1 && rem > 0 && rem < sleepDur && okChecks >= 2 {
				sleepDur = rem
			}
			time.Sleep(sleepDur)
			curInfo, alive := readRunningWebDaemonInfo()
			if !alive || curInfo.PID != newInfo.PID || !daemonVersionMatchesExpected(curInfo.Version, expectedVersion) {
				stable = false
				break
			}
			if !webDaemonHealthProbeFn(curInfo) {
				stable = false
				break
			}
			okChecks++
		}
		if stable {
			return newInfo.PID, true
		}
		// The candidate daemon failed health stability during its startup window; fail fast for rollback.
		return 0, false
	}
	return 0, false
}

func restartWebDaemonIfRunning(targetExe string) (wasRunning bool, startedOK bool, prevInfo savedWebDaemonInfo, managedBySvc bool) {
	return restartWebDaemonIfRunningForVersionTo(targetExe, "", os.Stdout)
}

func restartWebDaemonIfRunningForVersion(targetExe, expectedVersion string) (wasRunning bool, startedOK bool, prevInfo savedWebDaemonInfo, managedBySvc bool) {
	return restartWebDaemonIfRunningForVersionTo(targetExe, expectedVersion, os.Stdout)
}

func restartWebDaemonIfRunningTo(targetExe string, out io.Writer) (wasRunning bool, startedOK bool, prevInfo savedWebDaemonInfo, managedBySvc bool) {
	return restartWebDaemonIfRunningForVersionTo(targetExe, "", out)
}

func restartWebDaemonIfRunningForVersionTo(targetExe, expectedVersion string, out io.Writer) (wasRunning bool, startedOK bool, prevInfo savedWebDaemonInfo, managedBySvc bool) {
	res := restartWebDaemonForVersionWithStatus(targetExe, expectedVersion, out)
	return res.wasRunning, res.startedOK, res.prevInfo, res.managedBySvc
}

func restartWebDaemonForVersionWithStatus(targetExe, expectedVersion string, out io.Writer) webDaemonRestartOutcome {
	if out == nil {
		out = os.Stdout
	}
	info, running := readRunningWebDaemonInfo()
	if !running {
		return webDaemonRestartOutcome{prevInfo: info}
	}
	fmt.Fprintf(out, "检测到 web 守护进程正在运行 (PID=%d)，正在无缝重启以应用新版本（不影响活跃终端页签）...\n", info.PID)

	// On Unix (macOS LaunchAgent with KeepAlive=true / Linux systemd --user), if the running PID
	// is owned by the system service manager, restart directly via the manager to avoid stop+kickstart races.
	if handled, desc := webDaemonRestartDirectFn(info.PID, targetExe); handled {
		if newPID, ok := waitForNewWebDaemon(info.PID, expectedVersion, webDaemonStartTimeout); ok {
			fmt.Fprintf(out, "已通过 %s 重启新版 web 守护进程 (PID=%d)。\n", desc, newPID)
			return webDaemonRestartOutcome{wasRunning: true, startedOK: true, prevInfo: info, managedBySvc: true}
		}
		fmt.Fprintf(os.Stderr, "[警告] 已通过 %s 触发重启，但未在 %v 内通过版本与健康稳定性校验。\n", desc, webDaemonStartTimeout)
		return webDaemonRestartOutcome{wasRunning: true, startedOK: false, prevInfo: info, managedBySvc: true}
	}

	if err := stopRunningWebDaemon(info); err != nil {
		fmt.Fprintf(os.Stderr, "[警告] 停止旧 web 守护进程 (PID=%d) 失败: %v\n", info.PID, err)
		return webDaemonRestartOutcome{wasRunning: true, startedOK: false, stopFailed: true, stopErr: err, prevInfo: info}
	}
	_ = os.Remove(filepath.Join(stateRootDirReadOnly(), "web.json"))
	_ = os.Remove(relayAdminInfoPath())

	if restarted, desc := webDaemonStartManagedSvcFn(targetExe); restarted {
		if newPID, ok := waitForNewWebDaemon(info.PID, expectedVersion, webDaemonStartTimeout); ok {
			fmt.Fprintf(out, "已通过 %s 重新拉起新版 web 守护进程 (PID=%d)。\n", desc, newPID)
			return webDaemonRestartOutcome{wasRunning: true, startedOK: true, prevInfo: info, managedBySvc: true}
		}
		// Do not blindly spawn an unmanaged orphan process when a managed service already failed to come up.
		fmt.Fprintf(os.Stderr, "[警告] 已通过 %s 启动，但未在 %v 内通过版本与健康稳定性校验。\n", desc, webDaemonStartTimeout)
		return webDaemonRestartOutcome{wasRunning: true, startedOK: false, prevInfo: info, managedBySvc: true}
	}

	restartArgs := append([]string{"start"}, buildWebRestartArgs(info)...)
	if err := webDaemonSpawnDetachedFn(targetExe, restartArgs); err != nil {
		fmt.Fprintf(os.Stderr, "[警告] 自动重启 web 守护进程失败: %v\n", err)
		return webDaemonRestartOutcome{wasRunning: true, startedOK: false, prevInfo: info}
	}
	if newPID, ok := waitForNewWebDaemon(info.PID, expectedVersion, webDaemonStartTimeout); ok {
		fmt.Fprintf(out, "新版 web 守护进程已启动并通过健康校验 (PID=%d)。\n", newPID)
		return webDaemonRestartOutcome{wasRunning: true, startedOK: true, prevInfo: info}
	}
	fmt.Fprintf(os.Stderr, "[警告] 未在 %v 内检测到新版 web 守护进程通过健康稳定性校验。\n", webDaemonStartTimeout)
	return webDaemonRestartOutcome{wasRunning: true, startedOK: false, prevInfo: info}
}

func restartWebDaemonWithFallback(targetExe string, prevInfo savedWebDaemonInfo, managedBySvc bool) {
	restartWebDaemonWithFallbackTo(targetExe, prevInfo, managedBySvc, os.Stdout)
}

func restartWebDaemonWithFallbackTo(targetExe string, prevInfo savedWebDaemonInfo, managedBySvc bool, out io.Writer) {
	if out == nil {
		out = os.Stdout
	}
	// Ensure any lingering failed new daemon process is stopped before restarting LKG.
	if curInfo, alive := readRunningWebDaemonInfo(); alive && curInfo.PID != 0 {
		_ = stopRunningWebDaemon(curInfo)
		_ = os.Remove(filepath.Join(stateRootDirReadOnly(), "web.json"))
		_ = os.Remove(relayAdminInfoPath())
	}
	if restarted, desc := webDaemonStartManagedSvcFn(targetExe); restarted {
		if newPID, ok := waitForNewWebDaemon(0, prevInfo.Version, webDaemonStartTimeout); ok {
			fmt.Fprintf(out, "已通过 %s 重新拉起回退版本 web 守护进程 (PID=%d)。\n", desc, newPID)
			return
		}
		if managedBySvc {
			fmt.Fprintf(os.Stderr, "[警告] 已通过 %s 触发回退版本重启，请稍后执行 iflyterm web-daemon status 确认。\n", desc)
			return
		}
	}
	restartArgs := append([]string{"start"}, buildWebRestartArgs(prevInfo)...)
	if err := webDaemonSpawnDetachedFn(targetExe, restartArgs); err != nil {
		fmt.Fprintf(os.Stderr, "[警告] 重新拉起回退版本 web 守护进程失败: %v\n", err)
		return
	}
	if newPID, ok := waitForNewWebDaemon(0, prevInfo.Version, webDaemonStartTimeout); ok {
		fmt.Fprintf(out, "回退版本 web 守护进程已恢复运行 (PID=%d)。\n", newPID)
	}
}
