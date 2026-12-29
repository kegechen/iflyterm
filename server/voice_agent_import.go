package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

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
		return voiceFileConfig{}, fmt.Errorf("未从本机 Agent 配置找到可用的语音前厅源 (%s)", strings.Join(errs, "; "))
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
		// Prefer fast low-latency model for voice concierge if configured.
		for _, k := range []string{
			"ANTHROPIC_SMALL_FAST_MODEL",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL",
			"ANTHROPIC_DEFAULT_SONNET_MODEL",
		} {
			if v := strings.TrimSpace(doc.Env[k]); v != "" {
				model = v
				break
			}
		}
	}
	if model == "" {
		model = strings.TrimSpace(doc.Model)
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
	if topProvider != "" {
		if pr, ok := providers[topProvider]; ok && strings.TrimSpace(pr.BaseURL) != "" {
			apiBase = strings.TrimRight(strings.TrimSpace(pr.BaseURL), "/")
		}
	} else {
		for _, pr := range providers {
			if strings.TrimSpace(pr.BaseURL) != "" {
				apiBase = strings.TrimRight(strings.TrimSpace(pr.BaseURL), "/")
				break
			}
		}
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
