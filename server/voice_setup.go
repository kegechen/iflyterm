package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/term"
)

const (
	voiceMaxExternalAPIBaseLen = 512
	voiceMaxExternalModelLen   = 128
	voiceMaxExternalAPIKeyLen  = 512
)

var errVoicePlaintextSetupKey = errors.New("出于安全原因禁止使用明文 --api-key / --voice-api-key 命令行参数，请改用交互输入、--api-key-stdin 或 --api-key-file")

type voiceExternalConfigRequest struct {
	APIBase   string `json:"api_base"`
	Model     string `json:"model"`
	APIKey    string `json:"api_key"`
	APIFormat string `json:"api_format"`
	NoKey     bool   `json:"no_key"`
}

func hasAnySTTFields(mode, apiBase, model, apiKey string) bool {
	return strings.TrimSpace(mode) != "" ||
		strings.TrimSpace(apiBase) != "" ||
		strings.TrimSpace(model) != "" ||
		strings.TrimSpace(apiKey) != ""
}

func mergePreservedSTTIntoFileConfig(dst *voiceFileConfig, src voiceFileConfig) {
	if dst == nil || !hasAnySTTFields(src.STTMode, src.STTAPIBase, src.STTModel, src.STTAPIKey) {
		return
	}
	if strings.TrimSpace(dst.STTMode) == "" {
		dst.STTMode = strings.ToLower(strings.TrimSpace(src.STTMode))
	}
	if strings.TrimSpace(dst.STTAPIBase) == "" {
		dst.STTAPIBase = strings.TrimRight(strings.TrimSpace(src.STTAPIBase), "/")
	}
	if strings.TrimSpace(dst.STTModel) == "" {
		dst.STTModel = strings.TrimSpace(src.STTModel)
	}
	if strings.TrimSpace(dst.STTAPIKey) == "" {
		dst.STTAPIKey = strings.TrimSpace(src.STTAPIKey)
	}
}

// mergePreservedVoiceOptionalConfig preserves optional non-LLM settings (STT*, tool_mode,
// thinking_off_mode) when setup/import rewrites only the core LLM endpoint/credentials.
func mergePreservedVoiceOptionalConfig(dst *voiceFileConfig, src voiceFileConfig) {
	if dst == nil {
		return
	}
	mergePreservedSTTIntoFileConfig(dst, src)
	if strings.TrimSpace(dst.ToolMode) == "" && strings.TrimSpace(src.ToolMode) != "" {
		dst.ToolMode = strings.ToLower(strings.TrimSpace(src.ToolMode))
	}
	if strings.TrimSpace(dst.ThinkingOffMode) == "" && strings.TrimSpace(src.ThinkingOffMode) != "" {
		dst.ThinkingOffMode = normalizeVoiceThinkingOffMode(src.ThinkingOffMode)
	}
}

func readEnvVoiceOptionalConfig(getenv func(string) string) (toolMode, thinkingOffMode string) {
	if getenv == nil {
		getenv = os.Getenv
	}
	return strings.ToLower(strings.TrimSpace(getenv("IFLYTERM_VOICE_TOOL_MODE"))),
		normalizeVoiceThinkingOffMode(getenv("IFLYTERM_VOICE_THINKING_OFF_MODE"))
}

func readVoiceFileConfigBestEffort(path string) (voiceFileConfig, bool) {
	p := strings.TrimSpace(path)
	if p == "" {
		p = filepath.Join(stateRootDir(), "voice.json")
	}
	raw, err := os.ReadFile(p)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return voiceFileConfig{}, false
	}
	var fc voiceFileConfig
	if json.Unmarshal(raw, &fc) != nil {
		return voiceFileConfig{}, false
	}
	return fc, true
}

func readEnvSTTConfig(getenv func(string) string) (mode, apiBase, model, apiKey string) {
	if getenv == nil {
		getenv = os.Getenv
	}
	return strings.ToLower(strings.TrimSpace(getenv("IFLYTERM_VOICE_STT_MODE"))),
		strings.TrimRight(strings.TrimSpace(getenv("IFLYTERM_VOICE_STT_API_BASE")), "/"),
		strings.TrimSpace(getenv("IFLYTERM_VOICE_STT_MODEL")),
		strings.TrimSpace(getenv("IFLYTERM_VOICE_STT_API_KEY"))
}

func (vc *voiceConciergeManager) SetConfigPath(path string) {
	vc.mu.Lock()
	vc.configPath = strings.TrimSpace(path)
	vc.mu.Unlock()
}

func (vc *voiceConciergeManager) resolveConfigPath() string {
	vc.mu.Lock()
	custom := strings.TrimSpace(vc.configPath)
	skipIP := vc.skipIPCheckForTest
	vc.mu.Unlock()
	if custom != "" {
		return custom
	}
	if skipIP {
		return ""
	}
	return filepath.Join(stateRootDir(), "voice.json")
}

func hasControlOrNewline(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || r == '\r' || r == '\n' {
			return true
		}
	}
	return false
}

func normalizedVoiceOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	host := strings.ToLower(strings.TrimSpace(strings.Trim(u.Hostname(), "[]")))
	if scheme == "" || host == "" {
		return "", false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return "", false
		}
		host = addr.Unmap().String()
	}
	port := strings.TrimSpace(u.Port())
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port), true
}

func sameVoiceBaseOrigin(a, b string) bool {
	oa, oka := normalizedVoiceOrigin(a)
	ob, okb := normalizedVoiceOrigin(b)
	return oka && okb && oa == ob
}

// redactVoiceBaseURL strips userinfo, query parameters, and fragments from a validated API base URL
// so settings UIs can safely pre-fill the user's configured endpoint path without exposing secrets.
func redactVoiceBaseURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	clean := &url.URL{
		Scheme: strings.ToLower(strings.TrimSpace(u.Scheme)),
		Host:   u.Host,
		Path:   strings.TrimRight(u.Path, "/"),
	}
	return strings.TrimRight(clean.String(), "/")
}

// buildExternalVoiceConfig validates and constructs a custom external/local voice concierge config.
// When apiKey is empty and noKey is false, existing.APIKey is reused ONLY when:
//   - existing is itself an explicit external override (never silently promoting auto-imported agent keys),
//   - existing.APIBase shares the exact same normalized scheme + host + port origin, AND
//   - api_format matches existing.APIFormat (preventing cross-protocol key reuse).
func buildExternalVoiceConfig(
	req voiceExternalConfigRequest,
	existing VoiceConfig,
	isBlockedPort func(uint16) bool,
	skipIPCheck bool,
) (voiceFileConfig, VoiceConfig, error) {
	cleanBase := strings.TrimRight(strings.TrimSpace(req.APIBase), "/")
	if cleanBase == "" {
		return voiceFileConfig{}, VoiceConfig{}, errors.New("请填写 API Base URL（例如 https://api.deepseek.com/v1 或 http://127.0.0.1:11434/v1）")
	}
	if len(cleanBase) > voiceMaxExternalAPIBaseLen || hasControlOrNewline(cleanBase) || strings.ContainsAny(cleanBase, " \t") {
		return voiceFileConfig{}, VoiceConfig{}, errors.New("API Base URL 格式无效或长度超限")
	}
	parsedURL, err := validateVoiceBaseURL(cleanBase, req.NoKey)
	if err != nil {
		return voiceFileConfig{}, VoiceConfig{}, err
	}
	host := strings.TrimSpace(strings.Trim(parsedURL.Hostname(), "[]"))
	isLoopback := isLocalhostNameOrLoopback(host)
	if strings.EqualFold(parsedURL.Scheme, "http") {
		pNum, perr := strconv.Atoi(parsedURL.Port())
		if perr != nil || pNum <= 0 || pNum > 65535 || (isBlockedPort != nil && isBlockedPort(uint16(pNum))) {
			return voiceFileConfig{}, VoiceConfig{}, errors.New("拒绝配置指向非法或 iFlyTerm 内部端口的本机地址")
		}
	} else {
		// DialContext enforces external non-loopback IPs for all HTTPS upstreams; reject loopback HTTPS upfront.
		if isLoopback {
			return voiceFileConfig{}, VoiceConfig{}, errors.New("本机回环服务请使用 http://127.0.0.1:<端口>（例如 http://127.0.0.1:11434/v1）")
		}
		if !skipIPCheck {
			if addr, aerr := netip.ParseAddr(host); aerr == nil {
				if addr.Zone() != "" || isBlockedExternalVoiceIP(net.IP(addr.AsSlice())) {
					return voiceFileConfig{}, VoiceConfig{}, errors.New("拒绝配置指向内网、链路本地或保留 IP 的外部 API 地址")
				}
			}
		}
	}

	cleanModel := strings.TrimSpace(req.Model)
	if cleanModel == "" {
		return voiceFileConfig{}, VoiceConfig{}, errors.New("请填写模型 ID（例如 deepseek-chat、gpt-4o-mini 或 qwen2.5:7b）")
	}
	if len(cleanModel) > voiceMaxExternalModelLen || hasControlOrNewline(cleanModel) {
		return voiceFileConfig{}, VoiceConfig{}, errors.New("模型 ID 包含非法字符或长度超限")
	}

	apiFmt := strings.ToLower(strings.TrimSpace(req.APIFormat))
	if apiFmt == "" {
		apiFmt = "openai"
	}
	if apiFmt != "openai" && apiFmt != "anthropic" {
		return voiceFileConfig{}, VoiceConfig{}, errors.New("api_format 仅支持 openai 或 anthropic")
	}

	cleanKey := strings.TrimSpace(req.APIKey)
	if hasControlOrNewline(cleanKey) || len(cleanKey) > voiceMaxExternalAPIKeyLen {
		return voiceFileConfig{}, VoiceConfig{}, errors.New("API Key 包含非法字符或长度超限")
	}

	if req.NoKey {
		if !isLoopback || !strings.EqualFold(parsedURL.Scheme, "http") {
			return voiceFileConfig{}, VoiceConfig{}, errors.New("仅本机 HTTP 服务（http://127.0.0.1:<端口> 或 localhost，如 Ollama）支持免 Key 模式")
		}
		cleanKey = ""
	} else if cleanKey == "" {
		existingFmt := strings.ToLower(strings.TrimSpace(existing.APIFormat))
		if existingFmt == "" {
			existingFmt = "openai"
		}
		if existing.ExternalOverride &&
			strings.TrimSpace(existing.APIKey) != "" &&
			sameVoiceBaseOrigin(existing.APIBase, cleanBase) &&
			existingFmt == apiFmt {
			cleanKey = strings.TrimSpace(existing.APIKey)
		} else {
			return voiceFileConfig{}, VoiceConfig{}, errors.New("请填写 API Key（若更改了服务器地址或协议须重新填写；本机 Ollama 请勾选免 Key）")
		}
	}

	fc := voiceFileConfig{
		Mode:      "external",
		APIBase:   cleanBase,
		Model:     cleanModel,
		APIKey:    cleanKey,
		APIFormat: apiFmt,
		NoKey:     req.NoKey,
		Provider:  "custom",
	}
	vcfg := VoiceConfig{
		Enabled:          true,
		Mode:             "external",
		ExternalOverride: true,
		AutoRoute:        false,
		APIBase:          cleanBase,
		APIBaseHost:      redactVoiceHostLabel(parsedURL),
		Model:            cleanModel,
		APIFormat:        apiFmt,
		Provider:         "custom",
		APIKey:           cleanKey,
		NoKey:            req.NoKey,
	}
	return fc, vcfg, nil
}

func (vc *voiceConciergeManager) registerConfigRoutes(
	mux *http.ServeMux,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
) {
	mux.HandleFunc("/api/voice/config/external", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		var req voiceExternalConfigRequest
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "请求参数格式错误", http.StatusBadRequest)
			return
		}
		var trailing any
		if err := dec.Decode(&trailing); err != io.EOF {
			http.Error(w, "请求体包含多余内容", http.StatusBadRequest)
			return
		}

		vc.configMu.Lock()
		defer vc.configMu.Unlock()

		existing := vc.currentConfig()
		vc.mu.Lock()
		skipIP := vc.skipIPCheckForTest
		vc.mu.Unlock()

		fc, newCfg, err := buildExternalVoiceConfig(req, existing, vc.isBlockedLoopbackPort, skipIP)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		cfgPath := vc.resolveConfigPath()
		if cfgPath != "" {
			if prevFile, ok := readVoiceFileConfigBestEffort(cfgPath); ok {
				mergePreservedVoiceOptionalConfig(&fc, prevFile)
			}
		}
		mergePreservedVoiceOptionalConfig(&fc, voiceFileConfig{
			STTMode:         existing.STTMode,
			STTAPIBase:      existing.STTAPIBase,
			STTModel:        existing.STTModel,
			STTAPIKey:       existing.STTAPIKey,
			ToolMode:        existing.ToolMode,
			ThinkingOffMode: existing.ThinkingOffMode,
		})
		if hasAnySTTFields(fc.STTMode, fc.STTAPIBase, fc.STTModel, fc.STTAPIKey) {
			newCfg.STTMode = fc.STTMode
			newCfg.STTAPIBase = fc.STTAPIBase
			newCfg.STTModel = fc.STTModel
			newCfg.STTAPIKey = fc.STTAPIKey
		}
		if strings.TrimSpace(fc.ToolMode) != "" {
			newCfg.ToolMode = fc.ToolMode
		}
		if strings.TrimSpace(fc.ThinkingOffMode) != "" {
			newCfg.ThinkingOffMode = fc.ThinkingOffMode
		}
		if cfgPath != "" {
			if err := saveVoiceConfigFile(cfgPath, fc); err != nil {
				http.Error(w, "保存 voice.json 失败", http.StatusInternalServerError)
				return
			}
		}
		vc.updateConfig(newCfg)

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":               true,
			"enabled":          true,
			"route_mode":       "external",
			"route_source":     "external",
			"api_base_host":    newCfg.APIBaseHost,
			"api_base_display": redactVoiceBaseURL(newCfg.APIBase),
			"model":            newCfg.Model,
			"api_format":       newCfg.APIFormat,
			"provider":         newCfg.Provider,
			"no_key":           newCfg.NoKey,
			"has_key":          newCfg.APIKey != "",
		})
	})

	mux.HandleFunc("/api/voice/config/reset-auto", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		_, _ = io.Copy(io.Discard, r.Body)

		vc.configMu.Lock()
		defer vc.configMu.Unlock()

		cfgPath := vc.resolveConfigPath()
		if cfgPath != "" {
			if err := os.Remove(cfgPath); err != nil && !os.IsNotExist(err) {
				http.Error(w, "清理 voice.json 失败", http.StatusInternalServerError)
				return
			}
		}
		// Explicitly replace runtime config so stale STT* / optional fields from deleted voice.json
		// are cleared instead of lingering in memory; only environment-injected overrides survive reset-auto.
		envSTTMode, envSTTBase, envSTTModel, envSTTKey := readEnvSTTConfig(os.Getenv)
		envToolMode, envThinkingOffMode := readEnvVoiceOptionalConfig(os.Getenv)
		vc.replaceConfig(VoiceConfig{
			Enabled:          false,
			Mode:             "auto",
			ExternalOverride: false,
			AutoRoute:        true,
			STTMode:          envSTTMode,
			STTAPIBase:       envSTTBase,
			STTModel:         envSTTModel,
			STTAPIKey:        envSTTKey,
			ToolMode:         envToolMode,
			ThinkingOffMode:  envThinkingOffMode,
		})

		cands := vc.resolveCandidatesForProvider("")
		routeMode := "disabled"
		routeSource := ""
		var effective VoiceConfig
		if len(cands) > 0 {
			effective = cands[0].Config
			routeSource = cands[0].Source
			routeMode = "auto"
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":            true,
			"enabled":       effective.Enabled,
			"route_mode":    routeMode,
			"route_source":  routeSource,
			"api_base_host": effective.APIBaseHost,
			"model":         effective.Model,
			"api_format":    effective.APIFormat,
			"provider":      effective.Provider,
			"no_key":        effective.NoKey,
			"has_key":       effective.APIKey != "",
		})
	})
}

func validateNoPlaintextSetupKeyArg(args []string) error {
	if err := validateNoPlaintextVoiceKeyArg(args); err != nil {
		return err
	}
	for _, a := range args {
		low := strings.ToLower(strings.TrimSpace(a))
		if low == "--api-key" || strings.HasPrefix(low, "--api-key=") ||
			low == "-api-key" || strings.HasPrefix(low, "-api-key=") {
			return errVoicePlaintextSetupKey
		}
	}
	return nil
}

type voiceDaemonSyncResult struct {
	running bool
	synced  bool
	status  int
	errMsg  string
}

func syncVoiceConfigToLocalDaemon(endpoint string, payload any) voiceDaemonSyncResult {
	info, alive := readRunningWebDaemonInfo()
	if !alive || info.Port <= 0 || info.Port > 65535 {
		return voiceDaemonSyncResult{running: false}
	}
	_, token := readLocalWebDaemonAccess()
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", info.Port)

	var bodyReader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return voiceDaemonSyncResult{running: true, errMsg: "序列化请求失败"}
		}
		bodyReader = bytes.NewReader(raw)
	} else {
		bodyReader = bytes.NewReader([]byte("{}"))
	}
	req, err := http.NewRequest(http.MethodPost, baseURL+endpoint, bodyReader)
	if err != nil {
		return voiceDaemonSyncResult{running: true, errMsg: "构造本地请求失败"}
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{
		Timeout: 2500 * time.Millisecond,
		Transport: &http.Transport{
			Proxy: nil, // never send local web-token / api_key through HTTP_PROXY
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return voiceDaemonSyncResult{running: true, errMsg: "连接本机服务超时"}
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return voiceDaemonSyncResult{running: true, synced: true, status: resp.StatusCode}
	}
	return voiceDaemonSyncResult{
		running: true,
		synced:  false,
		status:  resp.StatusCode,
		errMsg:  strings.TrimSpace(string(bodyBytes)),
	}
}

func readBoundedSecretFile(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("密钥路径必须是普通文件")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, voiceMaxExternalAPIKeyLen+64))
	if err != nil {
		return "", err
	}
	if len(raw) > voiceMaxExternalAPIKeyLen+32 {
		return "", errors.New("密钥文件内容超出长度上限")
	}
	return strings.TrimSpace(string(raw)), nil
}

func sanitizeUnknownFlagName(arg string) string {
	s := strings.TrimSpace(arg)
	if eq := strings.IndexByte(s, '='); eq >= 0 {
		s = s[:eq]
	}
	if len(s) > 48 {
		s = s[:48] + "..."
	}
	return s
}

func runVoiceSetupCLI(args []string) int {
	return runVoiceSetupCLIWithIO(args, os.Stdin, os.Stdout, os.Stderr, true)
}

func runVoiceSetupCLIWithIO(
	args []string,
	in io.Reader,
	out io.Writer,
	errOut io.Writer,
	allowDaemonSync bool,
) int {
	if err := validateNoPlaintextSetupKeyArg(args); err != nil {
		fmt.Fprintf(errOut, "[voice] %v\n", err)
		return 2
	}
	var (
		apiBase    string
		model      string
		apiFormat  string
		apiKeyFile string
		configPath string
		noKey      bool
		keyStdin   bool
		hasFlags   bool
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name := arg
		inlineVal := ""
		hasInline := false
		if strings.HasPrefix(arg, "--") {
			if eq := strings.IndexByte(arg, '='); eq >= 0 {
				name = arg[:eq]
				inlineVal = arg[eq+1:]
				hasInline = true
			}
		}
		consumeValue := func(flagName string) (string, bool) {
			if hasInline {
				return inlineVal, true
			}
			if i+1 >= len(args) {
				fmt.Fprintf(errOut, "[voice] %s 缺少参数值\n", flagName)
				return "", false
			}
			i++
			return args[i], true
		}

		switch name {
		case "-h", "--help", "help":
			fmt.Fprintln(out, "用法:")
			fmt.Fprintln(out, "  iflyterm voice setup                                  交互式引导配置自定义 API / 本机 Ollama")
			fmt.Fprintln(out, "  iflyterm voice setup --api-base <URL> --model <模型ID> [--format openai|anthropic] [--no-key|--api-key-stdin|--api-key-file <路径>] [--config <路径>]")
			fmt.Fprintln(out, "  iflyterm voice reset [--config <路径>]                 清除自定义 voice.json 并恢复自动路由")
			fmt.Fprintln(out, "")
			fmt.Fprintln(out, "安全说明:")
			fmt.Fprintln(out, "  - 禁止通过命令行明文传 Key（如 --api-key），请使用交互隐藏输入、--api-key-stdin 或 --api-key-file。")
			fmt.Fprintln(out, "  - 外网接口强制 https://；本机 Ollama 等服务允许 http://127.0.0.1:<端口> 并支持 --no-key。")
			return 0
		case "--api-base":
			v, ok := consumeValue("--api-base")
			if !ok {
				return 2
			}
			apiBase = v
			hasFlags = true
		case "--model":
			v, ok := consumeValue("--model")
			if !ok {
				return 2
			}
			model = v
			hasFlags = true
		case "--format":
			v, ok := consumeValue("--format")
			if !ok {
				return 2
			}
			apiFormat = v
			hasFlags = true
		case "--api-key-file":
			v, ok := consumeValue("--api-key-file")
			if !ok {
				return 2
			}
			apiKeyFile = v
			hasFlags = true
		case "--api-key-stdin":
			if hasInline {
				fmt.Fprintln(errOut, "[voice] --api-key-stdin 不接受等号赋值")
				return 2
			}
			keyStdin = true
			hasFlags = true
		case "--no-key":
			if hasInline {
				fmt.Fprintln(errOut, "[voice] --no-key 不接受等号赋值")
				return 2
			}
			noKey = true
			hasFlags = true
		case "--config":
			v, ok := consumeValue("--config")
			if !ok {
				return 2
			}
			configPath = v
		default:
			fmt.Fprintf(errOut, "[voice] 未知参数: %s（运行 `iflyterm voice setup --help` 查看用法）\n", sanitizeUnknownFlagName(arg))
			return 2
		}
	}

	if noKey && (keyStdin || apiKeyFile != "") {
		fmt.Fprintln(errOut, "[voice] --no-key 不能与 --api-key-stdin / --api-key-file 同时使用")
		return 2
	}
	if keyStdin && apiKeyFile != "" {
		fmt.Fprintln(errOut, "[voice] --api-key-stdin 与 --api-key-file 不能同时使用")
		return 2
	}

	targetPath := strings.TrimSpace(configPath)
	if targetPath == "" {
		targetPath = filepath.Join(stateRootDir(), "voice.json")
	}

	// Read existing voice.json (if any) so same-origin external edits can preserve saved API key and STT* settings.
	var existingCfg VoiceConfig
	var prevFileCfg voiceFileConfig
	if prev, ok := readVoiceFileConfigBestEffort(targetPath); ok {
		prevFileCfg = prev
		prevMode := strings.ToLower(strings.TrimSpace(prev.Mode))
		isExt := prevMode == "external" || (prevMode == "" && strings.TrimSpace(prev.APIBase) != "" && !isAgentImportedProvider(prev.Provider))
		existingCfg = VoiceConfig{
			ExternalOverride: isExt,
			APIBase:          prev.APIBase,
			Model:            prev.Model,
			APIKey:           prev.APIKey,
			APIFormat:        prev.APIFormat,
			NoKey:            prev.NoKey,
			STTMode:          prev.STTMode,
			STTAPIBase:       prev.STTAPIBase,
			STTModel:         prev.STTModel,
			STTAPIKey:        prev.STTAPIKey,
		}
	}

	var apiKey string
	if !hasFlags {
		reader := bufio.NewReader(in)
		readLine := func(prompt string) (string, error) {
			fmt.Fprint(out, prompt)
			line, err := reader.ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return "", err
			}
			return strings.TrimSpace(line), nil
		}
		readSecret := func(prompt string) (string, error) {
			if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) && reader.Buffered() == 0 {
				fmt.Fprint(out, prompt)
				pw, err := term.ReadPassword(int(f.Fd()))
				fmt.Fprintln(out)
				if err != nil {
					return "", err
				}
				return strings.TrimSpace(string(pw)), nil
			}
			return readLine(prompt)
		}

		fmt.Fprintln(out, "=== iFlyTerm 语音助手自定义 API 配置引导 ===")
		fmt.Fprintln(out, "支持任意 OpenAI 兼容接口（DeepSeek / OpenAI / 硅基流动 / 百炼等）、Anthropic 或本机 Ollama。")

		fmtChoice, err := readLine("1) 协议格式 [1=OpenAI 兼容 (默认), 2=Anthropic]: ")
		if err != nil {
			fmt.Fprintf(errOut, "[voice] 读取输入失败: %v\n", err)
			return 1
		}
		if fmtChoice == "2" || strings.EqualFold(fmtChoice, "anthropic") {
			apiFormat = "anthropic"
		} else {
			apiFormat = "openai"
		}

		baseHint := "https://api.deepseek.com/v1"
		if existingCfg.ExternalOverride {
			if safe := redactVoiceBaseURL(existingCfg.APIBase); safe != "" {
				baseHint = safe
			}
		}
		baseIn, err := readLine(fmt.Sprintf("2) API Base URL (回车默认 %s): ", baseHint))
		if err != nil {
			fmt.Fprintf(errOut, "[voice] 读取输入失败: %v\n", err)
			return 1
		}
		if baseIn == "" {
			apiBase = baseHint
		} else {
			apiBase = baseIn
		}

		modelHint := "deepseek-chat"
		if existingCfg.ExternalOverride && strings.TrimSpace(existingCfg.Model) != "" {
			modelHint = strings.TrimSpace(existingCfg.Model)
		}
		modelIn, err := readLine(fmt.Sprintf("3) 模型 ID (回车默认 %s): ", modelHint))
		if err != nil {
			fmt.Fprintf(errOut, "[voice] 读取输入失败: %v\n", err)
			return 1
		}
		if modelIn == "" {
			model = modelHint
		} else {
			model = modelIn
		}

		isLocalHTTP := false
		if u, uerr := url.Parse(strings.TrimSpace(apiBase)); uerr == nil {
			isLocalHTTP = strings.EqualFold(u.Scheme, "http") && isLocalhostNameOrLoopback(u.Hostname())
		}
		if isLocalHTTP {
			keyIn, err := readSecret("4) API Key (本机服务直接回车表示免 Key，输入不回显): ")
			if err != nil {
				fmt.Fprintf(errOut, "[voice] 读取输入失败: %v\n", err)
				return 1
			}
			if keyIn == "" {
				noKey = true
			} else {
				apiKey = keyIn
			}
		} else {
			prevFmt := strings.ToLower(strings.TrimSpace(existingCfg.APIFormat))
			if prevFmt == "" {
				prevFmt = "openai"
			}
			canReuse := existingCfg.ExternalOverride &&
				existingCfg.APIKey != "" &&
				sameVoiceBaseOrigin(existingCfg.APIBase, apiBase) &&
				prevFmt == apiFormat
			prompt := "4) API Key (输入不回显，仅写入 0600 权限 voice.json): "
			if canReuse {
				prompt = "4) API Key (输入不回显，直接回车沿用已保存密钥): "
			}
			keyIn, err := readSecret(prompt)
			if err != nil {
				fmt.Fprintf(errOut, "[voice] 读取输入失败: %v\n", err)
				return 1
			}
			apiKey = keyIn
		}
	} else {
		if apiKeyFile != "" {
			keyVal, err := readBoundedSecretFile(apiKeyFile)
			if err != nil {
				fmt.Fprintf(errOut, "[voice] 读取密钥文件失败: %v\n", err)
				return 1
			}
			apiKey = keyVal
		} else if keyStdin {
			rawKey, err := io.ReadAll(io.LimitReader(in, voiceMaxExternalAPIKeyLen+64))
			if err != nil {
				fmt.Fprintf(errOut, "[voice] 从标准输入读取密钥失败: %v\n", err)
				return 1
			}
			if len(rawKey) > voiceMaxExternalAPIKeyLen+32 {
				fmt.Fprintln(errOut, "[voice] 标准输入密钥长度超限")
				return 1
			}
			apiKey = strings.TrimSpace(string(rawKey))
		}
	}

	var isBlockedPort func(uint16) bool
	if allowDaemonSync {
		if info, alive := readRunningWebDaemonInfo(); alive && info.Port > 0 && info.Port <= 65535 {
			daemonPort := uint16(info.Port)
			isBlockedPort = func(p uint16) bool { return p == daemonPort }
		}
	}

	req := voiceExternalConfigRequest{
		APIBase:   apiBase,
		Model:     model,
		APIKey:    apiKey,
		APIFormat: apiFormat,
		NoKey:     noKey,
	}
	fc, vcfg, err := buildExternalVoiceConfig(req, existingCfg, isBlockedPort, false)
	if err != nil {
		fmt.Fprintf(errOut, "[voice] 配置校验失败: %v\n", err)
		return 1
	}
	mergePreservedVoiceOptionalConfig(&fc, prevFileCfg)
	if err := saveVoiceConfigFile(targetPath, fc); err != nil {
		fmt.Fprintf(errOut, "[voice] 写入配置文件失败: %v\n", err)
		return 1
	}

	var syncRes voiceDaemonSyncResult
	if allowDaemonSync && strings.TrimSpace(configPath) == "" {
		syncRes = syncVoiceConfigToLocalDaemon("/api/voice/config/external", voiceExternalConfigRequest{
			APIBase:   fc.APIBase,
			Model:     fc.Model,
			APIKey:    fc.APIKey,
			APIFormat: fc.APIFormat,
			NoKey:     fc.NoKey,
		})
	}

	keyDesc := "已安全保存密钥"
	if fc.NoKey {
		keyDesc = "本机免 Key"
	}
	fmt.Fprintf(out, "[voice] 自定义语音助手已保存：target=%s model=%s format=%s (%s)\n", vcfg.APIBaseHost, vcfg.Model, vcfg.APIFormat, keyDesc)
	if syncRes.synced {
		fmt.Fprintln(out, "[voice] 已热同步到运行中的 web 服务，无需重启即可生效。")
	} else if syncRes.running {
		fmt.Fprintf(errOut, "[voice] 配置已写入 voice.json，但热同步到运行中的 web 服务未成功（HTTP %d %s），重启 web 服务后将生效。\n", syncRes.status, syncRes.errMsg)
	} else if strings.TrimSpace(configPath) == "" {
		fmt.Fprintln(out, "[voice] 配置已写入受保护的 voice.json；启动或重启 `iflyterm web` 后立即生效。")
	}
	return 0
}

func runVoiceResetCLI(args []string) int {
	return runVoiceResetCLIWithIO(args, os.Stdout, os.Stderr, true)
}

func runVoiceResetCLIWithIO(args []string, out io.Writer, errOut io.Writer, allowDaemonSync bool) int {
	var configPath string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name := arg
		inlineVal := ""
		hasInline := false
		if strings.HasPrefix(arg, "--") {
			if eq := strings.IndexByte(arg, '='); eq >= 0 {
				name = arg[:eq]
				inlineVal = arg[eq+1:]
				hasInline = true
			}
		}
		switch name {
		case "-h", "--help", "help":
			fmt.Fprintln(out, "用法: iflyterm voice reset [--config <路径>]")
			return 0
		case "--config":
			if hasInline {
				configPath = inlineVal
			} else {
				if i+1 >= len(args) {
					fmt.Fprintln(errOut, "[voice] --config 缺少参数值")
					return 2
				}
				configPath = args[i+1]
				i++
			}
		default:
			fmt.Fprintf(errOut, "[voice] 未知参数: %s\n", sanitizeUnknownFlagName(arg))
			return 2
		}
	}
	targetPath := strings.TrimSpace(configPath)
	if targetPath == "" {
		targetPath = filepath.Join(stateRootDir(), "voice.json")
	}
	if err := os.Remove(targetPath); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(errOut, "[voice] 清理 voice.json 失败: %v\n", err)
		return 1
	}
	var syncRes voiceDaemonSyncResult
	if allowDaemonSync && strings.TrimSpace(configPath) == "" {
		syncRes = syncVoiceConfigToLocalDaemon("/api/voice/config/reset-auto", nil)
	}
	if syncRes.synced {
		fmt.Fprintln(out, "[voice] 已清除自定义 voice.json 并热切换回自动路由（pi / claude / codex）。")
	} else if syncRes.running {
		fmt.Fprintf(errOut, "[voice] 已清除 voice.json，但热同步到运行中的 web 服务未成功（HTTP %d %s），重启 web 服务后生效。\n", syncRes.status, syncRes.errMsg)
	} else {
		fmt.Fprintln(out, "[voice] 已清除自定义 voice.json，将使用自动路由（pi / claude / codex）。")
	}
	return 0
}
