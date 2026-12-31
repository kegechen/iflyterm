package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"wt-mirror/internal/relayproto"
)

const (
	maxFedHostHandleRunes = 16

	fedDefaultExposureTTL     = 2 * time.Hour
	fedMaxExposureTTL         = 24 * time.Hour
	fedDefaultMaxMsgBytes     = 32 * 1024
	fedHardMaxMsgBytes        = 64 * 1024
	fedDefaultMaxTurnsPerReq  = 6
	fedHardMaxTurnsPerReq     = 20
	fedDefaultMaxExecSec      = 600
	fedHardMaxExecSec         = 3600
	fedAuditMaxFileBytes      = 10 * 1024 * 1024 // 10 MiB
	fedAuditRetention         = 14 * 24 * time.Hour
	fedAuditDefaultTail       = 50
	fedAuditMaxTail           = 500
	fedAuditPreviewMaxRunes   = 120
	fedAuditMaxLineScanBytes  = 256 * 1024
)

var fedHostHandleReserved = map[string]bool{
	"local": true,
	"self":  true,
	"all":   true,
	"host":  true,
	"guest": true,
}

// FedStoreError carries a structured error code for federation store operations.
type FedStoreError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *FedStoreError) Error() string {
	if e == nil {
		return "federation store error"
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

// PairedHost represents a mutually trusted peer host persisted in paired_hosts.json.
// Paired hosts are strictly isolated from authorized_devices.json (mobile full-control plane).
type PairedHost struct {
	HostFP     string    `json:"host_fp"`
	NodeID     string    `json:"node_id"`
	Handle     string    `json:"handle"`
	NormHandle string    `json:"norm_handle"`
	HostLabel  string    `json:"host_label"`
	OS         string    `json:"os,omitempty"`
	ProtoCaps  []string  `json:"proto_caps,omitempty"`
	RelayURL   string    `json:"relay_url,omitempty"`
	AccountSub string    `json:"account_sub,omitempty"`
	PairedAt   time.Time `json:"paired_at"`
	LastSeen   time.Time `json:"last_seen,omitempty"`
	Revoked    bool      `json:"revoked"`
	RevokedAt  time.Time `json:"revoked_at,omitempty"`
}

type pairedHostsFile struct {
	Version int           `json:"version"`
	Hosts   []*PairedHost `json:"hosts"`
}

// FedExposureGrant defines an explicit, time-bounded, least-privilege cross-host access window
// for one local Agent session. Sessions default to zero exposure when no active grant exists.
type FedExposureGrant struct {
	GrantID           string   `json:"grant_id"`
	SessionKey        string   `json:"session_key"` // "conv:<cid>" | "pid:<wt_pid>"
	Tier              string   `json:"tier"`        // Phase 1: "read_only" | "controlled_task"
	AllowedPrincipals []string `json:"allowed_principals,omitempty"`
	AllowGuests       bool     `json:"allow_guests"` // Phase 1: forced false
	AllowedRoots      []string `json:"allowed_roots,omitempty"`
	UnsafeSoftCLI     bool     `json:"unsafe_soft_cli,omitempty"`
	CLIProvider       string   `json:"cli_provider,omitempty"`
	MaxMsgBytes       int      `json:"max_msg_bytes"`
	MaxTurnsPerReq    int      `json:"max_turns_per_req"`
	MaxExecSec        int      `json:"max_exec_sec"`
	CreatedAtMs       int64    `json:"created_at_ms"`
	ExpiresAtMs       int64    `json:"expires_at_ms"`
	SessionLifetime   bool     `json:"session_lifetime"`
	Revoked           bool     `json:"revoked"`
}

type fedExposuresFile struct {
	Version int                 `json:"version"`
	Grants  []*FedExposureGrant `json:"grants"`
}

// FedConfig stores host-level federation configuration including the global Kill Switch.
type FedConfig struct {
	Version        int    `json:"version"`
	Lockdown       bool   `json:"lockdown"`
	LockdownAtMs   int64  `json:"lockdown_at_ms,omitempty"`
	LockdownReason string `json:"lockdown_reason,omitempty"`
}

func pairedHostsPath() string {
	return filepath.Join(stateRootDir(), "paired_hosts.json")
}

func fedExposuresPath() string {
	return filepath.Join(stateRootDir(), "fed-exposures.json")
}

func fedConfigPath() string {
	return filepath.Join(stateRootDir(), "fed-config.json")
}

func fedAuditLogPath() string {
	return filepath.Join(stateRootDir(), "fed-audit.jsonl")
}

func fedTurnStateDir() string {
	return filepath.Join(stateRootDir(), "fed-turn-state")
}

// IsHardHookCLI reports whether the CLI provider supports PreToolUse hard tool interception.
// Only agy and claude currently support hard hooks; codex/pi/astudio are soft-constraint only.
func IsHardHookCLI(provider string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "agy", "claude":
		return true
	default:
		return false
	}
}

// NormalizeAndValidateHostHandle validates a local unique host short alias per §4.2:
// 1~16 runes, letters/digits/_/-, no leading '-', no all-digits, no 4-char hex,
// and not in reserved words (local/self/all/host/guest).
func NormalizeAndValidateHostHandle(raw string) (string, string, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimLeft(s, "@")
	if s == "" {
		return "", "", &FedStoreError{Code: "invalid_handle", Message: "主机短别名不能为空"}
	}
	n := utf8.RuneCountInString(s)
	if n > maxFedHostHandleRunes {
		return "", "", &FedStoreError{Code: "invalid_handle", Message: fmt.Sprintf("主机短别名长度不能超过 %d 个字符", maxFedHostHandleRunes)}
	}
	if strings.HasPrefix(s, "-") {
		return "", "", &FedStoreError{Code: "invalid_handle", Message: "主机短别名不能以连字符(-)开头"}
	}
	allDigits := true
	allASCIIHex := true
	hasAlphaNum := false
	for _, r := range s {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-') {
			return "", "", &FedStoreError{Code: "invalid_handle", Message: "主机短别名仅支持中英文、数字、下划线(_)和连字符(-)"}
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
		return "", "", &FedStoreError{Code: "invalid_handle", Message: "主机短别名至少包含 1 个字母或数字"}
	}
	if allDigits {
		return "", "", &FedStoreError{Code: "invalid_handle", Message: "主机短别名不能为纯数字"}
	}
	if n == 4 && allASCIIHex {
		return "", "", &FedStoreError{Code: "invalid_handle", Message: "主机短别名不能为 4 位纯十六进制字符"}
	}
	norm := strings.ToLower(s)
	if fedHostHandleReserved[norm] {
		return "", "", &FedStoreError{Code: "invalid_handle", Message: fmt.Sprintf("主机短别名 %q 为系统保留词", s)}
	}
	return s, norm, nil
}

func fedTruncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= max {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

// GenerateUniqueHostHandle sanitizes hostLabel into a valid unique handle against existingNorms.
func GenerateUniqueHostHandle(hostLabel, nodeID string, existingNorms map[string]bool) (string, string) {
	var cleaned strings.Builder
	for _, r := range strings.TrimSpace(hostLabel) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			cleaned.WriteRune(r)
		} else if unicode.IsSpace(r) || r == '.' {
			cleaned.WriteRune('-')
		}
	}
	base := strings.Trim(cleaned.String(), "-")
	for strings.Contains(base, "--") {
		base = strings.ReplaceAll(base, "--", "-")
	}
	base = fedTruncateRunes(base, maxFedHostHandleRunes)
	if h, n, err := NormalizeAndValidateHostHandle(base); err == nil {
		if !existingNorms[n] {
			return h, n
		}
	} else {
		pfx := "host"
		if len(nodeID) >= 4 {
			base = pfx + "-" + strings.ToLower(nodeID[:4])
		} else {
			base = "host-1"
		}
		if h2, n2, err2 := NormalizeAndValidateHostHandle(base); err2 == nil && !existingNorms[n2] {
			return h2, n2
		}
	}

	// Conflict resolution: append -2, -3, ..., or -<node[:4]>.
	if len(nodeID) >= 4 {
		suffix := "-" + strings.ToLower(nodeID[:4])
		cand := strings.TrimRight(fedTruncateRunes(base, maxFedHostHandleRunes-len(suffix)), "-") + suffix
		if h, n, err := NormalizeAndValidateHostHandle(cand); err == nil && !existingNorms[n] {
			return h, n
		}
	}
	for i := 2; i <= 999; i++ {
		suffix := fmt.Sprintf("-%d", i)
		cand := strings.TrimRight(fedTruncateRunes(base, maxFedHostHandleRunes-len(suffix)), "-") + suffix
		if h, n, err := NormalizeAndValidateHostHandle(cand); err == nil && !existingNorms[n] {
			return h, n
		}
	}
	fallback := "h-" + strings.ToLower(fedTruncateRunes(nodeID, 8))
	if fallback == "h-" {
		fallback = "host-alt"
	}
	return fallback, strings.ToLower(fallback)
}

// ValidateAndNormalizeExposureGrant validates Phase 1 invariants and populates safe defaults.
func ValidateAndNormalizeExposureGrant(g *FedExposureGrant, now time.Time) error {
	if g == nil {
		return &FedStoreError{Code: "invalid_grant", Message: "暴露策略不能为空"}
	}
	g.SessionKey = strings.TrimSpace(g.SessionKey)
	if g.SessionKey == "" || (!strings.HasPrefix(g.SessionKey, "conv:") && !strings.HasPrefix(g.SessionKey, "pid:")) {
		return &FedStoreError{Code: "invalid_session_key", Message: "session_key 必须为 conv:<id> 或 pid:<wt_pid>"}
	}
	g.Tier = strings.ToLower(strings.TrimSpace(g.Tier))
	switch g.Tier {
	case FedTierReadOnly, FedTierControlledTask:
	default:
		return &FedStoreError{Code: FedErrTierDenied, Message: fmt.Sprintf("一期仅支持 read_only 与 controlled_task，不支持档位 %q", g.Tier)}
	}
	// Phase 1 invariant: guests are strictly disabled.
	g.AllowGuests = false

	provider := strings.ToLower(strings.TrimSpace(g.CLIProvider))
	g.CLIProvider = provider
	if !IsHardHookCLI(provider) {
		if g.Tier == FedTierControlledTask {
			return &FedStoreError{
				Code:    FedErrSoftCLIControlledForbidden,
				Message: fmt.Sprintf("当前 CLI (%q) 不支持 PreToolUse 硬护栏，严禁开放 controlled_task 档位", provider),
			}
		}
		if !g.UnsafeSoftCLI {
			return &FedStoreError{
				Code:    FedErrSoftCLIRequiresOptIn,
				Message: fmt.Sprintf("当前 CLI (%q) 不支持工具级硬拦截，默认禁止开启跨机暴露；如确需开放只读档位请显式传入 --unsafe-soft-cli", provider),
			}
		}
	}

	nowMs := now.UnixMilli()
	if g.CreatedAtMs <= 0 {
		g.CreatedAtMs = nowMs
	}
	maxExpMs := now.Add(fedMaxExposureTTL).UnixMilli()
	if g.ExpiresAtMs <= 0 {
		g.ExpiresAtMs = now.Add(fedDefaultExposureTTL).UnixMilli()
	} else if g.ExpiresAtMs <= nowMs {
		return &FedStoreError{Code: "invalid_ttl", Message: "暴露过期时间必须晚于当前时间"}
	} else if g.ExpiresAtMs > maxExpMs {
		g.ExpiresAtMs = maxExpMs
	}

	if g.MaxMsgBytes <= 0 {
		g.MaxMsgBytes = fedDefaultMaxMsgBytes
	} else if g.MaxMsgBytes > fedHardMaxMsgBytes {
		g.MaxMsgBytes = fedHardMaxMsgBytes
	}
	if g.MaxTurnsPerReq <= 0 {
		g.MaxTurnsPerReq = fedDefaultMaxTurnsPerReq
	} else if g.MaxTurnsPerReq > fedHardMaxTurnsPerReq {
		g.MaxTurnsPerReq = fedHardMaxTurnsPerReq
	}
	if g.MaxExecSec <= 0 {
		g.MaxExecSec = fedDefaultMaxExecSec
	} else if g.MaxExecSec > fedHardMaxExecSec {
		g.MaxExecSec = fedHardMaxExecSec
	}

	if g.GrantID == "" {
		rnd, err := relayproto.RandomHex(8)
		if err != nil {
			return err
		}
		g.GrantID = "exp_" + rnd
	}

	// Normalize roots and principals.
	if len(g.AllowedRoots) > 0 {
		seen := make(map[string]bool, len(g.AllowedRoots))
		cleaned := make([]string, 0, len(g.AllowedRoots))
		for _, r := range g.AllowedRoots {
			r = strings.TrimSpace(r)
			if r == "" {
				continue
			}
			c := filepath.Clean(r)
			if !seen[c] {
				seen[c] = true
				cleaned = append(cleaned, c)
			}
		}
		g.AllowedRoots = cleaned
	}
	if len(g.AllowedPrincipals) > 0 {
		seen := make(map[string]bool, len(g.AllowedPrincipals))
		cleaned := make([]string, 0, len(g.AllowedPrincipals))
		for _, p := range g.AllowedPrincipals {
			p = strings.ToLower(strings.TrimSpace(p))
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			cleaned = append(cleaned, p)
		}
		g.AllowedPrincipals = cleaned
	}
	return nil
}

// IsActive reports whether the grant is currently usable at now.
func (g *FedExposureGrant) IsActive(now time.Time) bool {
	if g == nil || g.Revoked {
		return false
	}
	return g.ExpiresAtMs > now.UnixMilli()
}

// AllowsPrincipal checks whether the grant permits principal (Phase 1: owned_host only).
func (g *FedExposureGrant) AllowsPrincipal(p FedPrincipal, now time.Time) bool {
	if !g.IsActive(now) {
		return false
	}
	if p.Kind != FedPrincipalOwnedHost {
		if !g.AllowGuests {
			return false
		}
	}
	if len(g.AllowedPrincipals) == 0 {
		return p.Kind == FedPrincipalOwnedHost
	}
	fp := strings.ToLower(strings.TrimSpace(p.PeerFP))
	pid := strings.ToLower(strings.TrimSpace(p.PrincipalID))
	for _, allowed := range g.AllowedPrincipals {
		a := strings.ToLower(strings.TrimSpace(allowed))
		if a == pid || (fp != "" && (a == fp || a == "host:"+fp)) {
			return true
		}
	}
	return false
}

// AllowsTier checks whether requestedTier is permitted under this grant's tier.
func (g *FedExposureGrant) AllowsTier(requestedTier string) bool {
	if g == nil {
		return false
	}
	req := strings.ToLower(strings.TrimSpace(requestedTier))
	if req == "" {
		req = FedTierReadOnly
	}
	switch g.Tier {
	case FedTierReadOnly:
		return req == FedTierReadOnly
	case FedTierControlledTask:
		return req == FedTierReadOnly || req == FedTierControlledTask
	default:
		return false
	}
}

// --- Disk I/O helpers under unified relay-store.lock ---

func loadPairedHostsMapLocked(dir string) (map[string]*PairedHost, error) {
	out := make(map[string]*PairedHost)
	raw, err := os.ReadFile(filepath.Join(dir, "paired_hosts.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	var f pairedHostsFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	usedNorms := make(map[string]bool)
	for _, h := range f.Hosts {
		if h == nil || !relayproto.IsLowerHex(h.HostFP, 64) {
			continue
		}
		cp := *h
		if cp.Handle == "" || cp.NormHandle == "" {
			cp.Handle, cp.NormHandle = GenerateUniqueHostHandle(cp.HostLabel, cp.NodeID, usedNorms)
		} else {
			cp.NormHandle = strings.ToLower(cp.Handle)
		}
		if !cp.Revoked {
			usedNorms[cp.NormHandle] = true
		}
		out[cp.HostFP] = &cp
	}
	return out, nil
}

func savePairedHostsMapLocked(dir string, m map[string]*PairedHost) error {
	list := make([]*PairedHost, 0, len(m))
	for _, h := range m {
		if h == nil {
			continue
		}
		cp := *h
		list = append(list, &cp)
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].PairedAt.Equal(list[j].PairedAt) {
			return list[i].PairedAt.Before(list[j].PairedAt)
		}
		return list[i].HostFP < list[j].HostFP
	})
	raw, err := json.MarshalIndent(pairedHostsFile{
		Version: 1,
		Hosts:   list,
	}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(filepath.Join(dir, "paired_hosts.json"), append(raw, '\n'))
}

func loadFedExposuresMapLocked(dir string) (map[string]*FedExposureGrant, error) {
	out := make(map[string]*FedExposureGrant)
	raw, err := os.ReadFile(filepath.Join(dir, "fed-exposures.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	var f fedExposuresFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	for _, g := range f.Grants {
		if g == nil || strings.TrimSpace(g.GrantID) == "" {
			continue
		}
		cp := *g
		out[cp.GrantID] = &cp
	}
	return out, nil
}

func saveFedExposuresMapLocked(dir string, m map[string]*FedExposureGrant) error {
	list := make([]*FedExposureGrant, 0, len(m))
	for _, g := range m {
		if g == nil {
			continue
		}
		cp := *g
		list = append(list, &cp)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAtMs != list[j].CreatedAtMs {
			return list[i].CreatedAtMs < list[j].CreatedAtMs
		}
		return list[i].GrantID < list[j].GrantID
	})
	raw, err := json.MarshalIndent(fedExposuresFile{
		Version: 1,
		Grants:  list,
	}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(filepath.Join(dir, "fed-exposures.json"), append(raw, '\n'))
}

func loadFedConfigLocked(dir string) (FedConfig, error) {
	cfg := FedConfig{Version: 1}
	raw, err := os.ReadFile(filepath.Join(dir, "fed-config.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return FedConfig{Version: 1}, err
	}
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	return cfg, nil
}

func saveFedConfigLocked(dir string, cfg FedConfig) error {
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(filepath.Join(dir, "fed-config.json"), append(raw, '\n'))
}

// FedStore manages in-memory + durable federation state (paired hosts, exposure grants, config).
type FedStore struct {
	mu        sync.Mutex
	stateDir  string
	hosts     map[string]*PairedHost       // keyed by HostFP (64-hex)
	exposures map[string]*FedExposureGrant // keyed by GrantID
	cfg       FedConfig
	nowFn     func() time.Time
}

// NewFedStore loads persisted federation state from stateRootDir().
func NewFedStore() (*FedStore, error) {
	return NewFedStoreInDir(stateRootDir())
}

// NewFedStoreInDir loads persisted federation state from a specific state directory.
func NewFedStoreInDir(dir string) (*FedStore, error) {
	if strings.TrimSpace(dir) == "" {
		dir = stateRootDir()
	}
	s := &FedStore{
		stateDir:  dir,
		hosts:     make(map[string]*PairedHost),
		exposures: make(map[string]*FedExposureGrant),
		cfg:       FedConfig{Version: 1},
		nowFn:     time.Now,
	}
	err := withRelayStoreLock(func() error {
		var lerr error
		s.hosts, lerr = loadPairedHostsMapLocked(dir)
		if lerr != nil {
			return lerr
		}
		s.exposures, lerr = loadFedExposuresMapLocked(dir)
		if lerr != nil {
			return lerr
		}
		s.cfg, lerr = loadFedConfigLocked(dir)
		return lerr
	})
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (s *FedStore) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// UpsertPairedHost adds or updates a paired host in paired_hosts.json, assigning a unique handle.
func (s *FedStore) UpsertPairedHost(h *PairedHost, preferredHandle string) (*PairedHost, error) {
	if h == nil || !relayproto.IsLowerHex(h.HostFP, 64) {
		return nil, &FedStoreError{Code: "invalid_host", Message: "无效的主机指纹"}
	}
	if h.NodeID != "" && !relayproto.IsLowerHex(h.NodeID, 32) {
		return nil, &FedStoreError{Code: "invalid_host", Message: "无效的主机 node_id"}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	usedNorms := make(map[string]bool, len(s.hosts))
	for fp, cur := range s.hosts {
		if fp == h.HostFP || cur == nil || cur.Revoked {
			continue
		}
		usedNorms[cur.NormHandle] = true
	}

	prev, hadPrev := s.hosts[h.HostFP]
	cp := *h
	cp.HostLabel = relayproto.SanitizeMetadata(cp.HostLabel, 64)
	cp.OS = relayproto.SanitizeMetadata(cp.OS, 32)
	cp.Revoked = false
	cp.RevokedAt = time.Time{}
	if cp.PairedAt.IsZero() {
		cp.PairedAt = s.now().UTC()
	}
	if cp.LastSeen.IsZero() {
		cp.LastSeen = cp.PairedAt
	}

	if strings.TrimSpace(preferredHandle) != "" {
		validH, normH, err := NormalizeAndValidateHostHandle(preferredHandle)
		if err != nil {
			return nil, err
		}
		if usedNorms[normH] {
			return nil, &FedStoreError{Code: "handle_conflict", Message: fmt.Sprintf("主机短别名 @%s 已被其他主机占用", validH)}
		}
		cp.Handle = validH
		cp.NormHandle = normH
	} else if hadPrev && prev != nil && prev.Handle != "" && !usedNorms[prev.NormHandle] {
		cp.Handle = prev.Handle
		cp.NormHandle = prev.NormHandle
	} else {
		cp.Handle, cp.NormHandle = GenerateUniqueHostHandle(cp.HostLabel, cp.NodeID, usedNorms)
	}

	s.hosts[cp.HostFP] = &cp
	if err := withRelayStoreLock(func() error { return savePairedHostsMapLocked(s.stateDir, s.hosts) }); err != nil {
		if hadPrev {
			s.hosts[cp.HostFP] = prev
		} else {
			delete(s.hosts, cp.HostFP)
		}
		return nil, err
	}
	ret := cp
	return &ret, nil
}

// GetAuthorizedHost returns a copy of an active (non-revoked) paired host by SPKI fingerprint.
func (s *FedStore) GetAuthorizedHost(hostFP string) *PairedHost {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hosts[strings.ToLower(strings.TrimSpace(hostFP))]
	if h == nil || h.Revoked {
		return nil
	}
	cp := *h
	return &cp
}

// ResolveHost finds a non-revoked paired host by exact handle (case-insensitive),
// full host_fp, full node_id, or unambiguous 6~8+ hex prefix of node_id/host_fp.
func (s *FedStore) ResolveHost(selector string) (*PairedHost, error) {
	q := strings.ToLower(strings.TrimLeft(strings.TrimSpace(selector), "@"))
	if q == "" {
		return nil, &FedStoreError{Code: "host_not_found", Message: "主机标识不能为空"}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var prefixMatches []*PairedHost
	for _, h := range s.hosts {
		if h == nil || h.Revoked {
			continue
		}
		if h.NormHandle == q || h.HostFP == q || h.NodeID == q {
			cp := *h
			return &cp, nil
		}
		if len(q) >= 6 && (strings.HasPrefix(h.NodeID, q) || strings.HasPrefix(h.HostFP, q)) {
			cp := *h
			prefixMatches = append(prefixMatches, &cp)
		}
	}
	if len(prefixMatches) == 1 {
		return prefixMatches[0], nil
	}
	if len(prefixMatches) > 1 {
		return nil, &FedStoreError{Code: "host_ambiguous", Message: fmt.Sprintf("主机前缀 %q 匹配多台主机，请使用更长前缀或短别名", selector)}
	}
	return nil, &FedStoreError{Code: "host_not_found", Message: fmt.Sprintf("未找到已配对主机: %s", selector)}
}

// ListPairedHosts returns all paired hosts (active first, then revoked).
func (s *FedStore) ListPairedHosts(includeRevoked bool) []*PairedHost {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*PairedHost, 0, len(s.hosts))
	for _, h := range s.hosts {
		if h == nil {
			continue
		}
		if !includeRevoked && h.Revoked {
			continue
		}
		cp := *h
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Revoked != out[j].Revoked {
			return !out[i].Revoked
		}
		return out[i].PairedAt.Before(out[j].PairedAt)
	})
	return out
}

// RenameHostHandle updates the unique local short alias of a paired host.
func (s *FedStore) RenameHostHandle(selector, newHandle string) (*PairedHost, error) {
	validH, normH, err := NormalizeAndValidateHostHandle(newHandle)
	if err != nil {
		return nil, err
	}
	target, err := s.ResolveHost(selector)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	cur := s.hosts[target.HostFP]
	if cur == nil || cur.Revoked {
		return nil, &FedStoreError{Code: "host_not_found", Message: "目标主机不存在或已吊销"}
	}
	for fp, other := range s.hosts {
		if fp == cur.HostFP || other == nil || other.Revoked {
			continue
		}
		if other.NormHandle == normH {
			return nil, &FedStoreError{Code: "handle_conflict", Message: fmt.Sprintf("主机短别名 @%s 已被主机 %s 占用", validH, other.HostLabel)}
		}
	}
	oldH, oldNorm := cur.Handle, cur.NormHandle
	cur.Handle = validH
	cur.NormHandle = normH
	if err := withRelayStoreLock(func() error { return savePairedHostsMapLocked(s.stateDir, s.hosts) }); err != nil {
		cur.Handle, cur.NormHandle = oldH, oldNorm
		return nil, err
	}
	cp := *cur
	return &cp, nil
}

// RevokeHost marks a paired host as revoked on disk and in memory.
func (s *FedStore) RevokeHost(selector string) (*PairedHost, error) {
	target, err := s.ResolveHost(selector)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	cur := s.hosts[target.HostFP]
	if cur == nil {
		return nil, &FedStoreError{Code: "host_not_found", Message: "目标主机不存在"}
	}
	prevRevoked, prevAt := cur.Revoked, cur.RevokedAt
	cur.Revoked = true
	cur.RevokedAt = s.now().UTC()
	if err := withRelayStoreLock(func() error { return savePairedHostsMapLocked(s.stateDir, s.hosts) }); err != nil {
		cur.Revoked, cur.RevokedAt = prevRevoked, prevAt
		return nil, err
	}
	cp := *cur
	return &cp, nil
}

// TouchHostLastSeen updates in-memory LastSeen timestamp for an active paired host.
func (s *FedStore) TouchHostLastSeen(hostFP string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.hosts[hostFP]; h != nil && !h.Revoked {
		h.LastSeen = s.now().UTC()
	}
}

// SetLockdown toggles the global federation Kill Switch and persists to fed-config.json.
func (s *FedStore) SetLockdown(on bool, reason string) (FedConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.cfg
	s.cfg.Lockdown = on
	if on {
		s.cfg.LockdownAtMs = s.now().UnixMilli()
		s.cfg.LockdownReason = relayproto.SanitizeMetadata(reason, 128)
	} else {
		s.cfg.LockdownAtMs = 0
		s.cfg.LockdownReason = ""
	}
	if err := withRelayStoreLock(func() error { return saveFedConfigLocked(s.stateDir, s.cfg) }); err != nil {
		s.cfg = prev
		return prev, err
	}
	return s.cfg, nil
}

// IsLockdown reports whether the global federation Kill Switch is engaged.
func (s *FedStore) IsLockdown() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Lockdown
}

// Config returns a snapshot of FedConfig.
func (s *FedStore) Config() FedConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// SetExposure creates or replaces an exposure grant for SessionKey (one active grant per session).
func (s *FedStore) SetExposure(g *FedExposureGrant) (*FedExposureGrant, error) {
	now := s.now()
	cp := *g
	if err := ValidateAndNormalizeExposureGrant(&cp, now); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Revoke any previous active grant for the same session key.
	snapshot := make(map[string]*FedExposureGrant, len(s.exposures))
	for k, v := range s.exposures {
		vcp := *v
		snapshot[k] = &vcp
	}
	for id, existing := range s.exposures {
		if existing != nil && existing.SessionKey == cp.SessionKey && id != cp.GrantID {
			delete(s.exposures, id)
		}
	}
	s.exposures[cp.GrantID] = &cp
	if err := withRelayStoreLock(func() error { return saveFedExposuresMapLocked(s.stateDir, s.exposures) }); err != nil {
		s.exposures = snapshot
		return nil, err
	}
	ret := cp
	return &ret, nil
}

// GetActiveExposureForSession returns the active exposure grant for sessionKey, or nil.
func (s *FedStore) GetActiveExposureForSession(sessionKey string) *FedExposureGrant {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.exposures {
		if g != nil && g.SessionKey == sessionKey && g.IsActive(now) {
			cp := *g
			return &cp
		}
	}
	return nil
}

// ListActiveExposures returns all non-revoked, non-expired exposure grants.
func (s *FedStore) ListActiveExposures() []*FedExposureGrant {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*FedExposureGrant
	for _, g := range s.exposures {
		if g != nil && g.IsActive(now) {
			cp := *g
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAtMs < out[j].CreatedAtMs
	})
	return out
}

// RevokeExposure revokes a grant by grantID or sessionKey.
func (s *FedStore) RevokeExposure(grantIDOrSessionKey string) (int, error) {
	q := strings.TrimSpace(grantIDOrSessionKey)
	if q == "" {
		return 0, &FedStoreError{Code: "invalid_grant", Message: "grant_id 或 session_key 不能为空"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	snapshot := make(map[string]*FedExposureGrant, len(s.exposures))
	for k, v := range s.exposures {
		vcp := *v
		snapshot[k] = &vcp
	}

	removed := 0
	for id, g := range s.exposures {
		if g != nil && (id == q || g.SessionKey == q) {
			delete(s.exposures, id)
			removed++
		}
	}
	if removed == 0 {
		return 0, nil
	}
	if err := withRelayStoreLock(func() error { return saveFedExposuresMapLocked(s.stateDir, s.exposures) }); err != nil {
		s.exposures = snapshot
		return 0, err
	}
	return removed, nil
}

// RevokeAllExposures revokes every exposure grant (e.g., `iflyterm expose off --all`).
func (s *FedStore) RevokeAllExposures() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.exposures)
	if n == 0 {
		return 0, nil
	}
	snapshot := s.exposures
	s.exposures = make(map[string]*FedExposureGrant)
	if err := withRelayStoreLock(func() error { return saveFedExposuresMapLocked(s.stateDir, s.exposures) }); err != nil {
		s.exposures = snapshot
		return 0, err
	}
	return n, nil
}

// MigrateExposurePIDToConv migrates a blank-tab grant (`pid:<wtPID>`) to `conv:<cid>` on first bind.
func (s *FedStore) MigrateExposurePIDToConv(wtPID uint32, convID string) bool {
	if wtPID == 0 || strings.TrimSpace(convID) == "" {
		return false
	}
	pidKey := fmt.Sprintf("pid:%d", wtPID)
	convKey := "conv:" + strings.TrimSpace(convID)

	s.mu.Lock()
	defer s.mu.Unlock()

	changed := false
	for _, g := range s.exposures {
		if g != nil && g.SessionKey == pidKey {
			g.SessionKey = convKey
			changed = true
		}
	}
	if changed {
		_ = withRelayStoreLock(func() error { return saveFedExposuresMapLocked(s.stateDir, s.exposures) })
	}
	return changed
}

// RevokeSessionLifetimeExposures destroys session-lifetime grants when a tab/process exits or /clear runs.
func (s *FedStore) RevokeSessionLifetimeExposures(sessionKey string, forceOnClear bool) int {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	removed := 0
	for id, g := range s.exposures {
		if g != nil && g.SessionKey == sessionKey && (forceOnClear || g.SessionLifetime) {
			delete(s.exposures, id)
			removed++
		}
	}
	if removed > 0 {
		_ = withRelayStoreLock(func() error { return saveFedExposuresMapLocked(s.stateDir, s.exposures) })
	}
	return removed
}

// --- Audit Logging (fed-audit.jsonl, 0600, 10 MiB rotation, 14-day retention) ---

// FedAuditEntry records redacted metadata and summaries for every cross-host event.
type FedAuditEntry struct {
	TS                  int64          `json:"ts"`
	Direction           string         `json:"direction"` // "outbound" | "inbound"
	ReqID               string         `json:"req_id,omitempty"`
	MsgID               string         `json:"msg_id,omitempty"`
	TraceID             string         `json:"trace_id,omitempty"`
	Hop                 int            `json:"hop"`
	MaxHops             int            `json:"max_hops,omitempty"`
	PeerKind            string         `json:"peer_kind,omitempty"` // "owned_host" | "guest_token"
	PeerHostFPShort     string         `json:"peer_host_fp_short,omitempty"`
	PeerHandle          string         `json:"peer_handle,omitempty"`
	Decision            string         `json:"decision"` // "ALLOW" | "MASK" | "BLOCK" | "REJECT"
	RuleIDs             []string       `json:"rule_ids,omitempty"`
	Redactions          map[string]int `json:"redactions,omitempty"`
	PayloadSHA256Prefix string         `json:"payload_sha256_prefix,omitempty"`
	SanitizedPreview    string         `json:"sanitized_preview,omitempty"`
	Transport           string         `json:"transport,omitempty"`
	LatencyMs           int64          `json:"latency_ms,omitempty"`
	ErrorCode           string         `json:"error_code,omitempty"`
}

// FedAuditQuery filters entries returned by FedAuditLogger.Query.
type FedAuditQuery struct {
	Tail       int
	ReqID      string
	PeerHandle string
	Decision   string
	Direction  string
	PeerKind   string
}

// FedAuditLogger writes redacted audit records to fed-audit.jsonl with size rotation and retention cleanup.
type FedAuditLogger struct {
	mu           sync.Mutex
	path         string
	maxFileBytes int64
	retention    time.Duration
	nowFn        func() time.Time
}

// NewFedAuditLogger constructs an audit logger at path (defaults to <stateRootDir>/fed-audit.jsonl).
func NewFedAuditLogger(logPath string) *FedAuditLogger {
	if strings.TrimSpace(logPath) == "" {
		logPath = fedAuditLogPath()
	}
	return &FedAuditLogger{
		path:         logPath,
		maxFileBytes: fedAuditMaxFileBytes,
		retention:    fedAuditRetention,
		nowFn:        time.Now,
	}
}

func (l *FedAuditLogger) now() time.Time {
	if l.nowFn != nil {
		return l.nowFn()
	}
	return time.Now()
}

// Append writes one redacted FedAuditEntry as a JSONL line (0600) and rotates when >= maxFileBytes.
func (l *FedAuditLogger) Append(entry FedAuditEntry) error {
	if l == nil {
		return nil
	}
	if entry.TS <= 0 {
		entry.TS = l.now().UnixMilli()
	}
	if len(entry.PeerHostFPShort) > 8 {
		entry.PeerHostFPShort = entry.PeerHostFPShort[:8]
	}
	if entry.SanitizedPreview != "" {
		entry.SanitizedPreview = fedTruncateRunes(relayproto.SanitizeMetadata(entry.SanitizedPreview, fedAuditPreviewMaxRunes), fedAuditPreviewMaxRunes)
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()

	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if fi, err := os.Stat(l.path); err == nil && l.maxFileBytes > 0 && fi.Size()+int64(len(line)) > l.maxFileBytes {
		rotated := fmt.Sprintf("%s.%d", l.path, l.now().UnixNano())
		_ = os.Rename(l.path, rotated)
		l.pruneRotatedLocked()
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, werr := f.Write(line)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func (l *FedAuditLogger) pruneRotatedLocked() {
	if l.retention <= 0 {
		return
	}
	dir := filepath.Dir(l.path)
	base := filepath.Base(l.path) + "."
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := l.now().Add(-l.retention)
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), base) {
			continue
		}
		if fi, err := e.Info(); err == nil && fi.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// Query streams the active audit log line-by-line (O(tail) memory) and returns matching entries newest first.
func (l *FedAuditLogger) Query(q FedAuditQuery) ([]FedAuditEntry, error) {
	if l == nil {
		return nil, nil
	}
	tail := q.Tail
	if tail <= 0 {
		tail = fedAuditDefaultTail
	}
	if tail > fedAuditMaxTail {
		tail = fedAuditMaxTail
	}
	reqFilter := strings.ToUpper(strings.TrimSpace(q.ReqID))
	hostFilter := strings.ToLower(strings.TrimLeft(strings.TrimSpace(q.PeerHandle), "@"))
	decFilter := strings.ToUpper(strings.TrimSpace(q.Decision))
	dirFilter := strings.ToLower(strings.TrimSpace(q.Direction))
	kindFilter := strings.ToLower(strings.TrimSpace(q.PeerKind))

	l.mu.Lock()
	f, err := os.Open(l.path)
	l.mu.Unlock()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	// Bounded ring buffer keeping only the latest `tail` matching entries.
	ring := make([]FedAuditEntry, tail)
	totalMatched := 0

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), fedAuditMaxLineScanBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e FedAuditEntry
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		if reqFilter != "" && !strings.EqualFold(e.ReqID, reqFilter) {
			continue
		}
		if hostFilter != "" && !strings.EqualFold(strings.TrimLeft(e.PeerHandle, "@"), hostFilter) {
			continue
		}
		if decFilter != "" && !strings.EqualFold(e.Decision, decFilter) {
			continue
		}
		if dirFilter != "" && !strings.EqualFold(e.Direction, dirFilter) {
			continue
		}
		if kindFilter != "" && kindFilter != "all" && !strings.EqualFold(e.PeerKind, kindFilter) {
			continue
		}
		ring[totalMatched%tail] = e
		totalMatched++
	}
	if totalMatched == 0 {
		return nil, nil
	}
	count := totalMatched
	if count > tail {
		count = tail
	}
	out := make([]FedAuditEntry, count)
	for i := 0; i < count; i++ {
		idx := (totalMatched - 1 - i) % tail
		out[i] = ring[idx]
	}
	return out, nil
}
