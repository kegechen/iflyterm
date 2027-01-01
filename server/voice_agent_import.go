package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	voiceAutoCandidatesCacheTTL = 20 * time.Second
	voiceAutoCandidatesCacheMax = 32
)

type voiceAutoCandidatesCacheEntry struct {
	Candidates []voiceRouteCandidate
	ExpiresAt  time.Time
	UpdatedAt  time.Time
}

var (
	autoLightCandidatesMu    sync.Mutex
	autoLightCandidatesCache = make(map[string]*voiceAutoCandidatesCacheEntry)
	autoLightCandidatesNowFn = time.Now
)

func invalidateAutoLightVoiceCandidatesCache() {
	autoLightCandidatesMu.Lock()
	autoLightCandidatesCache = make(map[string]*voiceAutoCandidatesCacheEntry)
	autoLightCandidatesMu.Unlock()
}

func cloneVoiceRouteCandidates(src []voiceRouteCandidate, isBlockedPort func(uint16) bool) []voiceRouteCandidate {
	if len(src) == 0 {
		return nil
	}
	out := make([]voiceRouteCandidate, 0, len(src))
	for _, c := range src {
		if isBlockedPort != nil && strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.Config.APIBase)), "http://") {
			if u, err := url.Parse(strings.TrimSpace(c.Config.APIBase)); err == nil && isLoopbackVoiceURLBlocked(u, isBlockedPort) {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

func autoLightCandidatesCacheKey(targetProvider string, fallbackCfg VoiceConfig) string {
	home, _ := os.UserHomeDir()
	keyHash := ""
	if fallbackCfg.APIKey != "" {
		sum := sha256.Sum256([]byte(fallbackCfg.APIKey))
		keyHash = hex.EncodeToString(sum[:8])
	}
	return strings.Join([]string{
		strings.TrimSpace(home),
		strings.ToLower(strings.TrimSpace(targetProvider)),
		strconv.FormatBool(fallbackCfg.Enabled),
		strings.TrimRight(strings.TrimSpace(fallbackCfg.APIBase), "/"),
		strings.TrimSpace(fallbackCfg.Model),
		strings.ToLower(strings.TrimSpace(fallbackCfg.APIFormat)),
		strings.TrimSpace(fallbackCfg.Provider),
		strconv.FormatBool(fallbackCfg.NoKey),
		strings.ToLower(strings.TrimSpace(fallbackCfg.ToolMode)),
		strings.ToLower(strings.TrimSpace(fallbackCfg.ThinkingOffMode)),
		keyHash,
	}, "|")
}

// voiceRouteCandidate represents one validated, SSRF-checked lightweight HTTP model route.
type voiceRouteCandidate struct {
	Source string // "external" | "agent:pi" | "agent:claude" | "agent:codex" | "voice_file"
	Config VoiceConfig
	Score  int
}

// scoreFastLightModel ranks model IDs for fast, lightweight voice concierge workloads
// (spoken-text cleanup, homophone correction, queue lookup, dispatch drafting).
// Higher score = faster & lighter; heavy flagship/reasoning models are down-ranked.
func scoreFastLightModel(rawID string) int {
	id := strings.TrimSpace(rawID)
	if id == "" || strings.Contains(id, "*") {
		return -1000
	}
	low := strings.ToLower(id)
	score := 10
	switch {
	case strings.Contains(low, "flash-lite") || strings.Contains(low, "flash_lite"):
		score += 120
	case strings.Contains(low, "flash"):
		score += 110
	case strings.Contains(low, "haiku"):
		score += 105
	case strings.Contains(low, "mini") || strings.Contains(low, "nano") || strings.Contains(low, "lite"):
		score += 100
	case strings.Contains(low, "carbon"):
		score += 95
	case strings.Contains(low, "deepseek") && !strings.Contains(low, "r1") && !strings.Contains(low, "reasoner"):
		score += 90
	case strings.Contains(low, "sonnet"):
		score += 80
	case strings.Contains(low, "helium"):
		score += 75
	case strings.Contains(low, "smart-split"):
		score += 55
	}
	if strings.Contains(low, "opus") || strings.Contains(low, "o1") || strings.Contains(low, "o3") ||
		strings.Contains(low, "reasoner") || strings.Contains(low, "deepseek-r1") {
		score -= 60
	}
	if strings.Contains(low, "thinking") || strings.Contains(low, "gpt-5") {
		score -= 45
	}
	if strings.Contains(low, "-pro") || strings.Contains(low, "/pro") || strings.HasSuffix(low, "pro") {
		score -= 30
	}
	if strings.Contains(low, "xhigh") || strings.Contains(low, "high") {
		score -= 15
	}
	if strings.Contains(low, "low") {
		score += 15
	}
	return score
}

func pickFastestLightModel(candidates []string, preferred string) string {
	pref := strings.TrimSpace(preferred)
	if pref != "" {
		for _, c := range candidates {
			id := strings.TrimSpace(c)
			if id != "" && !strings.Contains(id, "*") && strings.EqualFold(id, pref) {
				return id
			}
		}
		for _, c := range candidates {
			id := strings.TrimSpace(c)
			if id != "" && !strings.Contains(id, "*") && strings.Contains(strings.ToLower(id), strings.ToLower(pref)) {
				return id
			}
		}
	}
	bestID := ""
	bestScore := -999
	for _, c := range candidates {
		id := strings.TrimSpace(c)
		sc := scoreFastLightModel(id)
		if sc > bestScore {
			bestScore = sc
			bestID = id
		}
	}
	return bestID
}

// parseClaudeCapabilityModels extracts concrete model IDs from CLAUDE_CODE_MODEL_CAPABILITIES.
func parseClaudeCapabilityModels(raw string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if eq := strings.IndexByte(part, '='); eq > 0 {
			part = strings.TrimSpace(part[:eq])
		}
		if part == "" || strings.Contains(part, "*") || seen[part] {
			continue
		}
		seen[part] = true
		out = append(out, part)
	}
	return out
}

func isLoopbackVoiceURLBlocked(u *url.URL, isBlockedPort func(uint16) bool) bool {
	if u == nil || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	pNum, err := strconv.Atoi(u.Port())
	if err != nil || pNum <= 0 || pNum > 65535 {
		return true
	}
	if isBlockedPort != nil && isBlockedPort(uint16(pNum)) {
		return true
	}
	return false
}

// resolveAutoLightVoiceCandidates discovers all valid, SSRF-checked lightweight HTTP model
// routes across local agent configs (pi / claude / codex) sorted by lightness + target affinity.
// Results are cached in RAM for 20s (deep-copied on return) to avoid per-request disk scans.
// Note: agy CLI subprocess fallback is intentionally excluded (P0-2: read-only sandbox & latency).
func resolveAutoLightVoiceCandidates(
	targetProvider string,
	fallbackCfg VoiceConfig,
	isBlockedPort func(uint16) bool,
) []voiceRouteCandidate {
	cacheKey := autoLightCandidatesCacheKey(targetProvider, fallbackCfg)
	now := autoLightCandidatesNowFn()
	autoLightCandidatesMu.Lock()
	if entry, ok := autoLightCandidatesCache[cacheKey]; ok && entry != nil {
		if now.Before(entry.ExpiresAt) {
			cached := cloneVoiceRouteCandidates(entry.Candidates, isBlockedPort)
			autoLightCandidatesMu.Unlock()
			return cached
		}
		delete(autoLightCandidatesCache, cacheKey)
	}
	autoLightCandidatesMu.Unlock()

	cands := discoverAutoLightVoiceCandidatesUncached(targetProvider, fallbackCfg)

	autoLightCandidatesMu.Lock()
	if autoLightCandidatesCache == nil {
		autoLightCandidatesCache = make(map[string]*voiceAutoCandidatesCacheEntry)
	}
	if _, exists := autoLightCandidatesCache[cacheKey]; !exists && len(autoLightCandidatesCache) >= voiceAutoCandidatesCacheMax {
		for k, v := range autoLightCandidatesCache {
			if v == nil || !now.Before(v.ExpiresAt) {
				delete(autoLightCandidatesCache, k)
			}
		}
		for len(autoLightCandidatesCache) >= voiceAutoCandidatesCacheMax {
			var oldestKey string
			var oldestAt time.Time
			for k, v := range autoLightCandidatesCache {
				if v == nil {
					oldestKey = k
					break
				}
				if oldestKey == "" || v.UpdatedAt.Before(oldestAt) {
					oldestKey = k
					oldestAt = v.UpdatedAt
				}
			}
			if oldestKey == "" {
				break
			}
			delete(autoLightCandidatesCache, oldestKey)
		}
	}
	autoLightCandidatesCache[cacheKey] = &voiceAutoCandidatesCacheEntry{
		Candidates: cloneVoiceRouteCandidates(cands, nil),
		ExpiresAt:  now.Add(voiceAutoCandidatesCacheTTL),
		UpdatedAt:  now,
	}
	autoLightCandidatesMu.Unlock()

	return cloneVoiceRouteCandidates(cands, isBlockedPort)
}

func discoverAutoLightVoiceCandidatesUncached(
	targetProvider string,
	fallbackCfg VoiceConfig,
) []voiceRouteCandidate {
	norm := strings.ToLower(strings.TrimSpace(targetProvider))
	order := []string{"pi", "claude", "codex"}
	switch norm {
	case "claude", "claude-code":
		order = []string{"claude", "pi", "codex"}
	case "pi":
		order = []string{"pi", "claude", "codex"}
	case "codex":
		order = []string{"codex", "pi", "claude"}
	}

	var cands []voiceRouteCandidate
	seen := make(map[string]int)
	addCandidate := func(src string, cfg VoiceConfig, bonus int) {
		if !cfg.Enabled || strings.TrimSpace(cfg.APIBase) == "" || strings.TrimSpace(cfg.Model) == "" {
			return
		}
		u, err := validateVoiceBaseURL(cfg.APIBase, cfg.NoKey)
		if err != nil {
			return
		}
		apiFmt := strings.ToLower(strings.TrimSpace(cfg.APIFormat))
		if apiFmt != "anthropic" {
			apiFmt = "openai"
		}
		cfg.APIFormat = apiFmt
		cfg.APIBaseHost = redactVoiceHostLabel(u)
		dedupKey := apiFmt + "|" + strings.TrimRight(cfg.APIBase, "/") + "|" + cfg.Model
		cand := voiceRouteCandidate{
			Source: src,
			Config: cfg,
			Score:  scoreFastLightModel(cfg.Model) + bonus,
		}
		if prevIdx, exists := seen[dedupKey]; exists {
			// If a higher-priority source (e.g. explicit voice_file +30) maps to the same model, upgrade it.
			if cand.Score > cands[prevIdx].Score {
				cands[prevIdx] = cand
			}
			return
		}
		seen[dedupKey] = len(cands)
		cands = append(cands, cand)
	}

	if fallbackCfg.Enabled {
		// Register user-imported/explicit voice.json first (+30) so it wins dedup & ranks above generic
		// auto-discovered defaults while preserving agent:* candidates for seamless fallback.
		addCandidate("voice_file", fallbackCfg, 30)
	}

	for idx, src := range order {
		var fc voiceFileConfig
		var err error
		switch src {
		case "pi":
			fc, err = readVoiceConfigFromPi("", "", "")
		case "claude":
			fc, err = readVoiceConfigFromClaude("", "")
		case "codex":
			fc, err = readVoiceConfigFromCodex("", "", "")
		}
		if err != nil {
			continue
		}
		bonus := 0
		if idx == 0 && norm != "" && norm != "agy" && norm != "antigravity" {
			bonus = 25
		}
		addCandidate("agent:"+src, VoiceConfig{
			Enabled:         true,
			APIBase:         fc.APIBase,
			Model:           fc.Model,
			APIFormat:       fc.APIFormat,
			Provider:        fc.Provider,
			APIKey:          fc.APIKey,
			NoKey:           fc.NoKey,
			ToolMode:        fallbackCfg.ToolMode,
			ThinkingOffMode: fallbackCfg.ThinkingOffMode,
			Mode:            "auto",
			AutoRoute:       true,
		}, bonus)
	}

	sort.SliceStable(cands, func(i, j int) bool {
		return cands[i].Score > cands[j].Score
	})
	return cands
}

// VoiceAgentProfile is the redacted discovery metadata returned to clients/CLI.
// It intentionally omits base URLs and API keys so secrets can never leak via discovery APIs.
type VoiceAgentProfile struct {
	Source    string `json:"source"`     // "pi" | "claude" | "codex" | "agy"
	Label     string `json:"label"`      // Human-friendly name
	APIFormat string `json:"api_format"` // "openai" | "anthropic" | ""
	Model     string `json:"model,omitempty"`
	Provider  string `json:"provider,omitempty"`
	HostLabel string `json:"host_label,omitempty"` // redacted: "local-gateway" | "ip-gateway" | domain
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

func claudeSettingsJSONPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "settings.json")
}

func codexConfigTOMLPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codex", "config.toml")
}

func codexAuthJSONPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codex", "auth.json")
}

func agySettingsJSONPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
}

// discoverVoiceAgentProfiles scans local CLI configs for all supported agents
// and returns strictly redacted profiles suitable for CLI display or mobile UI selection.
func discoverVoiceAgentProfiles() []VoiceAgentProfile {
	var out []VoiceAgentProfile

	// 1. pi (~/.pi/agent/models.json)
	if fc, err := readVoiceConfigFromPi("", "", ""); err == nil {
		u, _ := validateVoiceBaseURL(fc.APIBase, fc.NoKey)
		out = append(out, VoiceAgentProfile{
			Source:    "pi",
			Label:     "pi (DeepSeek / OpenAI 兼容)",
			APIFormat: "openai",
			Model:     fc.Model,
			Provider:  fc.Provider,
			HostLabel: redactVoiceHostLabel(u),
			Available: true,
		})
	} else {
		out = append(out, VoiceAgentProfile{
			Source:    "pi",
			Label:     "pi",
			Available: false,
			Reason:    err.Error(),
		})
	}

	// 2. Claude Code (~/.claude/settings.json)
	if fc, err := readVoiceConfigFromClaude("", ""); err == nil {
		u, _ := validateVoiceBaseURL(fc.APIBase, fc.NoKey)
		out = append(out, VoiceAgentProfile{
			Source:    "claude",
			Label:     "Claude Code (Anthropic Messages)",
			APIFormat: "anthropic",
			Model:     fc.Model,
			Provider:  fc.Provider,
			HostLabel: redactVoiceHostLabel(u),
			Available: true,
		})
	} else {
		out = append(out, VoiceAgentProfile{
			Source:    "claude",
			Label:     "Claude Code",
			Available: false,
			Reason:    err.Error(),
		})
	}

	// 3. Codex (~/.codex/config.toml + ~/.codex/auth.json)
	if fc, err := readVoiceConfigFromCodex("", "", ""); err == nil {
		u, _ := validateVoiceBaseURL(fc.APIBase, fc.NoKey)
		out = append(out, VoiceAgentProfile{
			Source:    "codex",
			Label:     "Codex (OpenAI 兼容)",
			APIFormat: "openai",
			Model:     fc.Model,
			Provider:  fc.Provider,
			HostLabel: redactVoiceHostLabel(u),
			Available: true,
		})
	} else {
		out = append(out, VoiceAgentProfile{
			Source:    "codex",
			Label:     "Codex",
			Available: false,
			Reason:    err.Error(),
		})
	}

	// 4. Antigravity (informational: OAuth-managed CLI without standalone API key)
	agyReason := "Antigravity 使用账号 OAuth 托管认证，无独立 API Key 可导出；请选择 pi / Claude / Codex"
	if _, err := os.Stat(agySettingsJSONPath()); err != nil {
		agyReason = "未检测到本机 Antigravity 配置（且其采用 OAuth 托管认证，无独立 API Key）"
	}
	out = append(out, VoiceAgentProfile{
		Source:    "agy",
		Label:     "Antigravity (agy)",
		Available: false,
		Reason:    agyReason,
	})

	return out
}

// readVoiceConfigFromAgent resolves voice concierge config from a specific supported agent CLI
// ("pi", "claude", "codex") or "auto" (tries pi -> claude -> codex in priority order).
func readVoiceConfigFromAgent(source, preferredProvider, preferredModel string) (voiceFileConfig, error) {
	src := strings.ToLower(strings.TrimSpace(source))
	if src == "" || src == "auto" {
		var errs []string
		for _, cand := range []string{"pi", "claude", "codex"} {
			fc, err := readVoiceConfigFromAgent(cand, preferredProvider, preferredModel)
			if err == nil {
				return fc, nil
			}
			errs = append(errs, fmt.Sprintf("%s: %v", cand, err))
		}
		return voiceFileConfig{}, fmt.Errorf("未从本机 Agent 配置找到可用的语音助手模型源 (%s)", strings.Join(errs, "; "))
	}
	switch src {
	case "pi":
		return readVoiceConfigFromPi("", preferredProvider, preferredModel)
	case "claude", "claude-code":
		return readVoiceConfigFromClaude("", preferredModel)
	case "codex":
		return readVoiceConfigFromCodex("", "", preferredModel)
	case "agy", "antigravity":
		return voiceFileConfig{}, errors.New("Antigravity 使用账号 OAuth 托管认证，不支持导出独立 API Key，请改选 pi / claude / codex")
	default:
		return voiceFileConfig{}, fmt.Errorf("不支持的 Agent 配置来源: %s（支持 auto / pi / claude / codex）", src)
	}
}

// readVoiceConfigFromClaude reads Anthropic-compatible credentials from ~/.claude/settings.json.
func readVoiceConfigFromClaude(customPath, preferredModel string) (voiceFileConfig, error) {
	p := strings.TrimSpace(customPath)
	if p == "" {
		p = claudeSettingsJSONPath()
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return voiceFileConfig{}, errors.New("未找到 ~/.claude/settings.json")
		}
		return voiceFileConfig{}, errors.New("无法读取 ~/.claude/settings.json")
	}
	var doc struct {
		Model string            `json:"model"`
		Env   map[string]string `json:"env"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return voiceFileConfig{}, errors.New("解析 ~/.claude/settings.json 失败")
	}
	apiBase := strings.TrimRight(strings.TrimSpace(doc.Env["ANTHROPIC_BASE_URL"]), "/")
	if apiBase == "" {
		apiBase = "https://api.anthropic.com"
	}
	apiKey := strings.TrimSpace(doc.Env["ANTHROPIC_AUTH_TOKEN"])
	if apiKey == "" {
		apiKey = strings.TrimSpace(doc.Env["ANTHROPIC_API_KEY"])
	}
	if apiKey == "" {
		return voiceFileConfig{}, errors.New("~/.claude/settings.json 中未配置 ANTHROPIC_AUTH_TOKEN / ANTHROPIC_API_KEY")
	}

	model := strings.TrimSpace(preferredModel)
	if model == "" {
		// Gather all configured Claude/fast/sonnet/capability models and pick the lightest/fastest one.
		var cands []string
		for _, k := range []string{
			"ANTHROPIC_SMALL_FAST_MODEL",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL",
			"ANTHROPIC_DEFAULT_SONNET_MODEL",
		} {
			if v := strings.TrimSpace(doc.Env[k]); v != "" {
				cands = append(cands, v)
			}
		}
		cands = append(cands, parseClaudeCapabilityModels(doc.Env["CLAUDE_CODE_MODEL_CAPABILITIES"])...)
		if v := strings.TrimSpace(doc.Model); v != "" {
			cands = append(cands, v)
		}
		model = pickFastestLightModel(cands, "")
	}
	if model == "" {
		model = "claude-3-5-haiku-latest"
	}

	if _, err := validateVoiceBaseURL(apiBase, false); err != nil {
		return voiceFileConfig{}, err
	}
	return voiceFileConfig{
		APIBase:   apiBase,
		Model:     model,
		APIKey:    apiKey,
		APIFormat: "anthropic",
		Provider:  "claude",
	}, nil
}

// readVoiceConfigFromCodex reads OpenAI-compatible credentials from ~/.codex/config.toml & ~/.codex/auth.json.
func readVoiceConfigFromCodex(customConfigPath, customAuthPath, preferredModel string) (voiceFileConfig, error) {
	cfgPath := strings.TrimSpace(customConfigPath)
	if cfgPath == "" {
		cfgPath = codexConfigTOMLPath()
	}
	authPath := strings.TrimSpace(customAuthPath)
	if authPath == "" {
		authPath = codexAuthJSONPath()
	}
	cfgRaw, err := os.ReadFile(cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return voiceFileConfig{}, errors.New("未找到 ~/.codex/config.toml")
		}
		return voiceFileConfig{}, errors.New("无法读取 ~/.codex/config.toml")
	}

	var topProvider, topModel string
	type codexProvider struct {
		BaseURL string
		WireAPI string
	}
	providers := make(map[string]*codexProvider)
	curSection := ""

	sc := bufio.NewScanner(strings.NewReader(string(cfgRaw)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			curSection = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := unquoteTOMLBasicValue(strings.TrimSpace(line[eq+1:]))

		if curSection == "" {
			switch key {
			case "model_provider":
				topProvider = val
			case "model":
				topModel = val
			}
		} else if strings.HasPrefix(curSection, "model_providers.") {
			pName := strings.Trim(strings.TrimPrefix(curSection, "model_providers."), `"'`)
			pr, ok := providers[pName]
			if !ok {
				pr = &codexProvider{}
				providers[pName] = pr
			}
			switch key {
			case "base_url":
				pr.BaseURL = val
			case "wire_api":
				pr.WireAPI = val
			}
		}
	}

	apiBase := "https://api.openai.com/v1"
	wireAPI := ""
	if topProvider != "" {
		if pr, ok := providers[topProvider]; ok {
			if strings.TrimSpace(pr.BaseURL) != "" {
				apiBase = strings.TrimRight(strings.TrimSpace(pr.BaseURL), "/")
			}
			wireAPI = strings.ToLower(strings.TrimSpace(pr.WireAPI))
		}
	} else {
		for _, pr := range providers {
			if strings.TrimSpace(pr.BaseURL) != "" {
				apiBase = strings.TrimRight(strings.TrimSpace(pr.BaseURL), "/")
				wireAPI = strings.ToLower(strings.TrimSpace(pr.WireAPI))
				break
			}
		}
	}
	if wireAPI != "" && wireAPI != "chat" && wireAPI != "chat_completions" && wireAPI != "openai" && wireAPI != "openai-completions" {
		return voiceFileConfig{}, fmt.Errorf("~/.codex/config.toml 使用非 Chat Completions 协议 (wire_api=%s)，已自动跳过", wireAPI)
	}

	apiKey := ""
	if authRaw, aerr := os.ReadFile(authPath); aerr == nil {
		var authDoc map[string]any
		if json.Unmarshal(authRaw, &authDoc) == nil {
			if s, ok := authDoc["OPENAI_API_KEY"].(string); ok {
				apiKey = strings.TrimSpace(s)
			}
		}
	}
	if apiKey == "" {
		return voiceFileConfig{}, errors.New("~/.codex/auth.json 中未找到 OPENAI_API_KEY")
	}

	model := strings.TrimSpace(preferredModel)
	if model == "" {
		model = topModel
	}
	if model == "" {
		model = "gpt-4o-mini"
	}

	if _, err := validateVoiceBaseURL(apiBase, false); err != nil {
		return voiceFileConfig{}, err
	}
	provTag := "codex"
	if topProvider != "" {
		provTag = "codex:" + topProvider
	}
	return voiceFileConfig{
		APIBase:   apiBase,
		Model:     model,
		APIKey:    apiKey,
		APIFormat: "openai",
		Provider:  provTag,
	}, nil
}

func unquoteTOMLBasicValue(raw string) string {
	// Strip trailing inline comments outside quotes.
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') {
		q := s[0]
		end := strings.IndexByte(s[1:], q)
		if end >= 0 {
			return s[1 : 1+end]
		}
	}
	if idx := strings.IndexByte(s, '#'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return strings.Trim(s, `"'`)
}
