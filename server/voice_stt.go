package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	voiceSTTMaxBodyBytes          = 5 << 20                       // 5 MiB audio payload hard ceiling
	voiceSTTMaxMultipartBodyBytes = voiceSTTMaxBodyBytes + 256<<10 // 5 MiB audio + 256 KiB multipart boundary/header headroom
	voiceSTTTimeout               = 15 * time.Second
	voiceSTTRateWindow    = time.Minute
	voiceSTTRateLimit     = 20
	voiceSTTMaxConc       = 2
	voiceSTTMaxTextRunes  = 2000
	voiceSTTDefaultModel  = "whisper-1"
	voiceSTTDefaultLang   = "zh"
	voiceSTTPromptWords   = 20
	voiceSTTPromptRunes   = 220
)

var (
	reVoiceSTTLang      = regexp.MustCompile(`^[a-zA-Z-]{2,12}$`)
	errVoiceSTTDisabled = errors.New("服务端 STT 转写未启用")
)

type voiceResolvedSTTConfig struct {
	Enabled     bool
	Provider    string
	APIBase     string
	Model       string
	APIKey      string
	IsLocalHTTP bool
}

// resolveSTTConfig resolves and validates the optional OpenAI-compatible STT upstream.
// Security guarantees:
//   - Validates stt_api_base against validateVoiceBaseURL + loopback port blocklist + external IP SSRF filter.
//   - Reuses api_key ONLY when stt_api_key is empty AND stt_api_base shares the exact same normalized
//     origin (scheme + host + port) as api_base, preventing cross-origin credential leakage.
func (vc *voiceConciergeManager) resolveSTTConfig(effective VoiceConfig) (voiceResolvedSTTConfig, error) {
	vc.mu.Lock()
	baseCfg := vc.cfg
	skipIP := vc.skipIPCheckForTest
	vc.mu.Unlock()

	mode := strings.ToLower(strings.TrimSpace(baseCfg.STTMode))
	if mode == "" || mode == "disabled" {
		return voiceResolvedSTTConfig{}, errVoiceSTTDisabled
	}
	if mode != "openai_compatible" {
		return voiceResolvedSTTConfig{}, fmt.Errorf("不支持的 stt_mode: %s", mode)
	}

	rawBase := strings.TrimRight(strings.TrimSpace(baseCfg.STTAPIBase), "/")
	if rawBase == "" {
		rawBase = strings.TrimRight(strings.TrimSpace(baseCfg.APIBase), "/")
	}
	if rawBase == "" {
		rawBase = strings.TrimRight(strings.TrimSpace(effective.APIBase), "/")
	}
	if rawBase == "" {
		return voiceResolvedSTTConfig{}, errors.New("缺少 stt_api_base 配置")
	}
	if len(rawBase) > voiceMaxExternalAPIBaseLen || hasControlOrNewline(rawBase) || strings.ContainsAny(rawBase, " \t") {
		return voiceResolvedSTTConfig{}, errors.New("stt_api_base 格式无效或长度超限")
	}
	parsedURL, err := validateVoiceBaseURL(rawBase, true)
	if err != nil {
		return voiceResolvedSTTConfig{}, err
	}
	host := strings.TrimSpace(strings.Trim(parsedURL.Hostname(), "[]"))
	isLocalHTTP := strings.EqualFold(parsedURL.Scheme, "http")
	if isLocalHTTP {
		pNum, perr := strconv.Atoi(parsedURL.Port())
		if perr != nil || pNum <= 0 || pNum > 65535 || vc.isBlockedLoopbackPort(uint16(pNum)) {
			return voiceResolvedSTTConfig{}, errors.New("拒绝指向非法或 iFlyTerm 内部端口的 STT 地址")
		}
	} else {
		if isLocalhostNameOrLoopback(host) {
			return voiceResolvedSTTConfig{}, errors.New("本机回环 STT 服务请使用 http://127.0.0.1:<端口>")
		}
		if !skipIP {
			if addr, aerr := netip.ParseAddr(host); aerr == nil {
				if addr.Zone() != "" || isBlockedExternalVoiceIP(net.IP(addr.AsSlice())) {
					return voiceResolvedSTTConfig{}, errors.New("拒绝指向内网、链路本地或保留 IP 的 STT 地址")
				}
			}
		}
	}

	model := strings.TrimSpace(baseCfg.STTModel)
	if model == "" {
		model = voiceSTTDefaultModel
	}
	if len(model) > voiceMaxExternalModelLen || hasControlOrNewline(model) {
		return voiceResolvedSTTConfig{}, errors.New("stt_model 包含非法字符或长度超限")
	}

	key := strings.TrimSpace(baseCfg.STTAPIKey)
	if key == "" {
		// Same-origin (scheme + host + port) fallback ONLY; never leak api_key across origins.
		if baseCfg.APIKey != "" && baseCfg.APIBase != "" && sameVoiceBaseOrigin(rawBase, baseCfg.APIBase) {
			key = baseCfg.APIKey
		} else if effective.APIKey != "" && effective.APIBase != "" && sameVoiceBaseOrigin(rawBase, effective.APIBase) {
			key = effective.APIKey
		}
	}

	return voiceResolvedSTTConfig{
		Enabled:     true,
		Provider:    "openai_compatible",
		APIBase:     rawBase,
		Model:       model,
		APIKey:      key,
		IsLocalHTTP: isLocalHTTP,
	}, nil
}

// detectVoiceSTTAudioFormat strictly validates raw audio magic bytes against the allowed whitelist:
// wav (RIFF....WAVE), ogg (OggS), webm (EBML 0x1A45DFA3), mp4/m4a (ftyp), mp3 (ID3 or frame sync).
func detectVoiceSTTAudioFormat(data []byte) (filename string, ok bool) {
	if len(data) < 4 {
		return "", false
	}
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WAVE" {
		return "audio.wav", true
	}
	if string(data[0:4]) == "OggS" {
		return "audio.ogg", true
	}
	if data[0] == 0x1A && data[1] == 0x45 && data[2] == 0xDF && data[3] == 0xA3 {
		return "audio.webm", true
	}
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		return "audio.m4a", true
	}
	if string(data[0:3]) == "ID3" {
		return "audio.mp3", true
	}
	// MPEG audio frame sync: 11 set bits (0xFF followed by 0xE0 mask) with valid layer (not 00) and version (not 01).
	if data[0] == 0xFF && (data[1]&0xE0) == 0xE0 && (data[1]&0x18) != 0x08 && (data[1]&0x06) != 0x00 {
		return "audio.mp3", true
	}
	return "", false
}

func (vc *voiceConciergeManager) allowSTTRateLimit() (bool, int) {
	now := vc.now()
	cutoff := now.Add(-voiceSTTRateWindow)
	vc.mu.Lock()
	defer vc.mu.Unlock()
	kept := vc.sttRateTimestamps[:0]
	for _, ts := range vc.sttRateTimestamps {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	vc.sttRateTimestamps = kept
	if len(vc.sttRateTimestamps) >= voiceSTTRateLimit {
		retryAfter := int(vc.sttRateTimestamps[0].Add(voiceSTTRateWindow).Sub(now).Seconds()) + 1
		if retryAfter < 1 {
			retryAfter = 1
		}
		return false, retryAfter
	}
	vc.sttRateTimestamps = append(vc.sttRateTimestamps, now)
	return true, 0
}

func (vc *voiceConciergeManager) acquireSTTSem(ctx context.Context) (func(), bool) {
	sem := vc.sttSem
	if sem == nil {
		return func() {}, true
	}
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, true
	case <-ctx.Done():
		return nil, false
	}
}

func sanitizeSTTOutputText(raw string) string {
	scrubbed := scrubVoiceToolOutput(raw)
	var b strings.Builder
	b.Grow(len(scrubbed))
	for _, r := range scrubbed {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			if r == '\n' || r == '\t' {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteRune(r)
	}
	return truncateRunes(strings.TrimSpace(b.String()), voiceSTTMaxTextRunes)
}

func (vc *voiceConciergeManager) handleVoiceSTT(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	startAt := time.Now()

	// Check STT config and SSRF protection before buffering audio payload.
	cands := vc.resolveCandidatesForProvider("")
	var effective VoiceConfig
	if len(cands) > 0 {
		effective = cands[0].Config
	}
	sttCfg, cfgErr := vc.resolveSTTConfig(effective)
	if cfgErr != nil {
		if errors.Is(cfgErr, errVoiceSTTDisabled) {
			writeVoiceJSONError(w, http.StatusServiceUnavailable, "stt_disabled", "服务端 STT 未配置或已禁用", nil)
			return
		}
		writeVoiceJSONError(w, http.StatusBadRequest, "invalid_stt_config", scrubVoiceToolOutput(cfgErr.Error()), nil)
		return
	}

	if allowed, retryAfter := vc.allowSTTRateLimit(); !allowed {
		writeVoiceJSONError(w, http.StatusTooManyRequests, "rate_limited", "STT 请求过于频繁，请稍后再试", map[string]any{
			"retry_after_sec": retryAfter,
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, voiceSTTMaxMultipartBodyBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		writeVoiceJSONError(w, http.StatusBadRequest, "invalid_multipart", "请使用 multipart/form-data 上传音频", nil)
		return
	}

	var audioBuf bytes.Buffer
	hasAudio := false
	language := voiceSTTDefaultLang
	var focusWTPID uint32

	for {
		part, perr := mr.NextPart()
		if errors.Is(perr, io.EOF) {
			break
		}
		if perr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(perr, &maxErr) {
				writeVoiceJSONError(w, http.StatusRequestEntityTooLarge, "audio_too_large", "音频大小超过 5MiB 上限", nil)
				return
			}
			writeVoiceJSONError(w, http.StatusBadRequest, "invalid_multipart", "读取 multipart 请求失败", nil)
			return
		}
		field := part.FormName()
		switch field {
		case "audio":
			if hasAudio {
				_, _ = io.Copy(io.Discard, part)
				_ = part.Close()
				continue
			}
			n, cerr := io.Copy(&audioBuf, io.LimitReader(part, voiceSTTMaxBodyBytes+1))
			_ = part.Close()
			if cerr != nil {
				var maxErr *http.MaxBytesError
				if errors.As(cerr, &maxErr) {
					writeVoiceJSONError(w, http.StatusRequestEntityTooLarge, "audio_too_large", "音频大小超过 5MiB 上限", nil)
					return
				}
				writeVoiceJSONError(w, http.StatusBadRequest, "invalid_multipart", "读取音频数据失败", nil)
				return
			}
			if n > voiceSTTMaxBodyBytes {
				writeVoiceJSONError(w, http.StatusRequestEntityTooLarge, "audio_too_large", "音频大小超过 5MiB 上限", nil)
				return
			}
			hasAudio = true
		case "language":
			raw, _ := io.ReadAll(io.LimitReader(part, 64))
			_ = part.Close()
			if v := strings.TrimSpace(string(raw)); v != "" {
				language = v
			}
		case "focus_wt_pid":
			raw, _ := io.ReadAll(io.LimitReader(part, 32))
			_ = part.Close()
			if n, convErr := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 32); convErr == nil && n > 0 {
				focusWTPID = uint32(n)
			}
		default:
			_, _ = io.Copy(io.Discard, io.LimitReader(part, 64*1024))
			_ = part.Close()
		}
	}

	if !hasAudio || audioBuf.Len() == 0 {
		writeVoiceJSONError(w, http.StatusBadRequest, "missing_audio", "缺少 audio 音频文件域", nil)
		return
	}
	if !reVoiceSTTLang.MatchString(language) {
		writeVoiceJSONError(w, http.StatusBadRequest, "invalid_language", "language 参数格式无效", nil)
		return
	}

	safeFilename, okFormat := detectVoiceSTTAudioFormat(audioBuf.Bytes())
	if !okFormat {
		writeVoiceJSONError(w, http.StatusBadRequest, "invalid_audio_format", "不支持的音频格式或文件头魔数校验失败（仅支持 wav/ogg/webm/mp4/m4a/mp3）", nil)
		return
	}

	timeout := vc.sttTimeout
	if timeout <= 0 {
		timeout = voiceSTTTimeout
	}
	sttCtx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	release, acquired := vc.acquireSTTSem(sttCtx)
	if !acquired {
		if errors.Is(sttCtx.Err(), context.DeadlineExceeded) {
			writeVoiceJSONError(w, http.StatusGatewayTimeout, "upstream_timeout", "STT 转写排队超时，请重试", nil)
			return
		}
		writeVoiceJSONError(w, http.StatusServiceUnavailable, "request_canceled", "请求已取消", nil)
		return
	}
	defer release()

	// Build in-memory multipart body for POST <stt_api_base>/audio/transcriptions (zero temp files).
	var outBody bytes.Buffer
	mw := multipart.NewWriter(&outBody)
	fw, err := mw.CreateFormFile("file", safeFilename)
	if err != nil {
		writeVoiceJSONError(w, http.StatusInternalServerError, "encode_error", "构造转写请求失败", nil)
		return
	}
	if _, err := fw.Write(audioBuf.Bytes()); err != nil {
		writeVoiceJSONError(w, http.StatusInternalServerError, "encode_error", "写入音频缓冲失败", nil)
		return
	}
	_ = mw.WriteField("model", sttCfg.Model)
	_ = mw.WriteField("language", language)
	if focusWTPID > 0 {
		if prompt := vc.buildSTTHotwordsPrompt(focusWTPID, voiceSTTPromptWords, voiceSTTPromptRunes); prompt != "" {
			_ = mw.WriteField("prompt", prompt)
		}
	}
	if err := mw.Close(); err != nil {
		writeVoiceJSONError(w, http.StatusInternalServerError, "encode_error", "完成转写请求封装失败", nil)
		return
	}

	reqCtx := context.WithValue(sttCtx, voiceLocalHTTPKey{}, sttCfg.IsLocalHTTP)
	endpoint := strings.TrimRight(sttCfg.APIBase, "/") + "/audio/transcriptions"
	upReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(outBody.Bytes()))
	if err != nil {
		writeVoiceJSONError(w, http.StatusBadRequest, "invalid_stt_config", "构造 STT 上游请求失败", nil)
		return
	}
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	if sttCfg.APIKey != "" {
		upReq.Header.Set("Authorization", "Bearer "+sttCfg.APIKey)
	}

	resp, err := vc.httpClient.Do(upReq)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(sttCtx.Err(), context.DeadlineExceeded) {
			writeVoiceJSONError(w, http.StatusGatewayTimeout, "upstream_timeout", "STT 上游转写超时（15s）", nil)
			return
		}
		writeVoiceJSONError(w, http.StatusBadGateway, "upstream_error", fmt.Sprintf("STT 上游请求失败: %s", scrubVoiceToolOutput(err.Error())), nil)
		return
	}
	defer resp.Body.Close()

	respBytes, rerr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if rerr != nil {
		if errors.Is(rerr, context.DeadlineExceeded) || errors.Is(sttCtx.Err(), context.DeadlineExceeded) {
			writeVoiceJSONError(w, http.StatusGatewayTimeout, "upstream_timeout", "STT 上游读取响应超时（15s）", nil)
			return
		}
		writeVoiceJSONError(w, http.StatusBadGateway, "upstream_error", "读取 STT 上游响应失败", nil)
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		writeVoiceJSONError(w, http.StatusBadGateway, "upstream_error", fmt.Sprintf("STT 上游返回 HTTP %d", resp.StatusCode), nil)
		return
	}

	var transcriptText string
	var parsed struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err == nil {
		transcriptText = parsed.Text
	} else {
		transcriptText = string(respBytes)
	}
	transcriptText = sanitizeSTTOutputText(transcriptText)

	latencyMs := time.Since(startAt).Milliseconds()
	if latencyMs < 0 {
		latencyMs = 0
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":         true,
		"text":       transcriptText,
		"language":   language,
		"latency_ms": latencyMs,
	})
}
