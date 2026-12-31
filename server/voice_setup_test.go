package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestVoiceExternalConfigHTTPAndHotReload(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", tmpDir)
	cfgPath := filepath.Join(tmpDir, "voice.json")

	vc := newVoiceConciergeManager(VoiceConfig{Mode: "auto", AutoRoute: true}, nil, nil)
	vc.skipIPCheckForTest = false
	vc.SetConfigPath(cfgPath)
	vc.SetBlockedLoopbackPorts(7681)
	vc.autoCandidatesFn = func(targetProvider string, fallback VoiceConfig) []voiceRouteCandidate {
		return []voiceRouteCandidate{
			{
				Source: "agent:claude",
				Config: VoiceConfig{
					Enabled:     true,
					Mode:        "auto",
					AutoRoute:   true,
					APIBase:     "http://127.0.0.1:8300/v1",
					APIBaseHost: "local-gateway",
					Model:       "claude-haiku-4-5",
					APIFormat:   "anthropic",
					Provider:    "claude",
					APIKey:      "sk-ant-auto-secret-123456",
				},
				Score: 100,
			},
		}
	}

	mux := http.NewServeMux()
	vc.registerRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return false
		}
		return true
	})

	doReq := func(method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	doPost := func(path, token, body string) *httptest.ResponseRecorder {
		return doReq(http.MethodPost, path, token, body)
	}

	// 1. Auth & method guards
	if rec := doPost("/api/voice/config/external", "", `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", rec.Code)
	}
	if rec := doPost("/api/voice/config/reset-auto", "", `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on reset-auto without auth, got %d", rec.Code)
	}
	if rec := doReq(http.MethodGet, "/api/voice/config/external", "test-token", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET external, got %d", rec.Code)
	}
	if rec := doReq(http.MethodGet, "/api/voice/config/reset-auto", "test-token", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET reset-auto, got %d", rec.Code)
	}

	// 2. Auto mode /api/voice/status MUST NOT expose api_base_display of local agent gateway (P1-3)
	statusAuto := doReq(http.MethodGet, "/api/voice/status", "test-token", "")
	if statusAuto.Code != http.StatusOK {
		t.Fatalf("status failed: %d", statusAuto.Code)
	}
	if strings.Contains(statusAuto.Body.String(), "8300") {
		t.Fatalf("auto mode status leaked local gateway port: %s", statusAuto.Body.String())
	}
	var stAutoMap map[string]any
	if err := json.Unmarshal(statusAuto.Body.Bytes(), &stAutoMap); err != nil {
		t.Fatalf("status json invalid: %v", err)
	}
	if got, _ := stAutoMap["api_base_display"].(string); got != "" {
		t.Fatalf("expected empty api_base_display in auto mode, got %q", got)
	}

	// 3. Auto-imported key must NOT be silently promoted when user submits external with empty key (P1-5)
	vc.updateConfig(VoiceConfig{
		Enabled:          true,
		Mode:             "auto",
		ExternalOverride: false,
		AutoRoute:        true,
		APIBase:          "https://api.deepseek.com/v1",
		APIBaseHost:      "api.deepseek.com",
		Model:            "deepseek-chat",
		APIFormat:        "openai",
		Provider:         "pi:deepseek",
		APIKey:           "sk-auto-imported-secret-1234",
	})
	if rec := doPost("/api/voice/config/external", "test-token", `{"api_base":"https://api.deepseek.com/v1","model":"deepseek-chat","api_key":"","api_format":"openai"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting silent promotion of auto-imported key, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 4. Reject SSRF / malformed / oversized inputs
	oversized := `{"api_base":"https://api.deepseek.com/v1","model":"deepseek-chat","api_key":"` + strings.Repeat("a", 9000) + `"}`
	badBodies := []struct {
		name string
		body string
	}{
		{"remote_http", `{"api_base":"http://api.example.com/v1","model":"gpt-4o-mini","api_key":"sk-test-123456789012"}`},
		{"private_ip_https", `{"api_base":"https://192.168.1.10/v1","model":"gpt-4o-mini","api_key":"sk-test-123456789012"}`},
		{"link_local_metadata", `{"api_base":"https://169.254.169.254/latest","model":"gpt-4o-mini","api_key":"sk-test-123456789012"}`},
		{"zero_ip_https", `{"api_base":"https://0.0.0.0/v1","model":"gpt-4o-mini","api_key":"sk-test-123456789012"}`},
		{"ipv6_zone", `{"api_base":"https://[fe80::1%25eth0]/v1","model":"gpt-4o-mini","api_key":"sk-test-123456789012"}`},
		{"https_loopback", `{"api_base":"https://127.0.0.1:11434/v1","model":"qwen2.5:7b","api_key":"sk-test-123456789012"}`},
		{"https_localhost", `{"api_base":"https://localhost/v1","model":"qwen2.5:7b","no_key":true}`},
		{"https_bad_port", `{"api_base":"https://api.deepseek.com:99999/v1","model":"deepseek-chat","api_key":"sk-test-123456789012"}`},
		{"query_injection", `{"api_base":"https://api.deepseek.com/v1?x=1","model":"deepseek-chat","api_key":"sk-test-123456789012"}`},
		{"fragment_injection", `{"api_base":"https://api.deepseek.com/v1#frag","model":"deepseek-chat","api_key":"sk-test-123456789012"}`},
		{"blocked_local_port", `{"api_base":"http://127.0.0.1:7681/v1","model":"qwen2.5:7b","no_key":true}`},
		{"remote_no_key", `{"api_base":"https://api.deepseek.com/v1","model":"deepseek-chat","no_key":true}`},
		{"bad_format", `{"api_base":"https://api.deepseek.com/v1","model":"deepseek-chat","api_key":"sk-test-123456789012","api_format":"gemini"}`},
		{"unknown_field", `{"api_base":"https://api.deepseek.com/v1","model":"deepseek-chat","api_key":"sk-test-123456789012","extra":1}`},
		{"trailing_json", `{"api_base":"https://api.deepseek.com/v1","model":"deepseek-chat","api_key":"sk-test-123456789012"}{"x":1}`},
		{"oversized_body", oversized},
		{"missing_key", `{"api_base":"https://api.deepseek.com/v1","model":"deepseek-chat"}`},
	}
	for _, tc := range badBodies {
		rec := doPost("/api/voice/config/external", "test-token", tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 5. Save external HTTPS OpenAI-compatible config & verify hot reload, no-store, and zero key echo
	secretKey := "sk-live-secret-abcdef1234567890"
	rec := doPost("/api/voice/config/external", "test-token", `{
		"api_base": "https://api.deepseek.com/v1/",
		"model": "deepseek-chat",
		"api_key": "`+secretKey+`",
		"api_format": "openai"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("save external failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", rec.Header().Get("Cache-Control"))
	}
	if strings.Contains(rec.Body.String(), secretKey) {
		t.Fatalf("response must never echo api_key: %s", rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid json response: %v", err)
	}
	if resp["route_mode"] != "external" || resp["model"] != "deepseek-chat" || resp["has_key"] != true || resp["api_base_display"] != "https://api.deepseek.com/v1" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	rawDisk, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("expected voice.json written to %s: %v", cfgPath, err)
	}
	if !strings.Contains(string(rawDisk), `"mode": "external"`) {
		t.Fatalf("expected mode=external on disk, got: %s", string(rawDisk))
	}

	// 6. Same-origin + same-format model update with empty api_key reuses existing key
	rec = doPost("/api/voice/config/external", "test-token", `{
		"api_base": "https://api.deepseek.com/v1",
		"model": "deepseek-v3",
		"api_key": "",
		"api_format": "openai"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("same-origin reuse failed: %d %s", rec.Code, rec.Body.String())
	}
	if got := vc.currentConfig(); got.Model != "deepseek-v3" || got.APIKey != secretKey {
		t.Fatalf("expected preserved key & updated model, got model=%q keyLen=%d", got.Model, len(got.APIKey))
	}

	// 7. Same-origin but different api_format with empty key MUST be rejected (P1-5)
	rec = doPost("/api/voice/config/external", "test-token", `{
		"api_base": "https://api.deepseek.com/v1",
		"model": "claude-haiku-4-5",
		"api_key": "",
		"api_format": "anthropic"
	}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("cross-format empty key must return 400, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 8. Cross-origin change with empty api_key MUST be rejected (no cross-host key leak)
	rec = doPost("/api/voice/config/external", "test-token", `{
		"api_base": "https://api.other-host.example/v1",
		"model": "other-model",
		"api_key": "",
		"api_format": "openai"
	}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("cross-origin empty key must return 400, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 9. Local Ollama no_key mode succeeds
	rec = doPost("/api/voice/config/external", "test-token", `{
		"api_base": "http://127.0.0.1:11434/v1",
		"model": "qwen2.5:7b",
		"no_key": true,
		"api_format": "openai"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("local ollama no_key failed: %d %s", rec.Code, rec.Body.String())
	}
	if got := vc.currentConfig(); !got.NoKey || got.APIKey != "" || got.Model != "qwen2.5:7b" {
		t.Fatalf("unexpected ollama cfg: %+v", got)
	}

	// 10. Reset back to auto route removes voice.json and restores agent discovery
	rec = doPost("/api/voice/config/reset-auto", "test-token", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("reset-auto failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on reset-auto, got %q", rec.Header().Get("Cache-Control"))
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("expected voice.json removed after reset-auto, err=%v", err)
	}
	var resetResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resetResp); err != nil {
		t.Fatalf("invalid reset json: %v", err)
	}
	if resetResp["route_mode"] != "auto" || resetResp["model"] != "claude-haiku-4-5" {
		t.Fatalf("expected restored auto route, got %+v", resetResp)
	}

	// 11. Concurrent external + reset-auto calls stay serialized with zero disk/memory drift (P1-6)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = doPost("/api/voice/config/external", "test-token", `{"api_base":"http://127.0.0.1:11434/v1","model":"qwen2.5:7b","no_key":true}`)
		}()
		go func() {
			defer wg.Done()
			_ = doPost("/api/voice/config/reset-auto", "test-token", `{}`)
		}()
	}
	wg.Wait()
	// Final disk existence must agree with memory ExternalOverride
	finalCfg := vc.currentConfig()
	_, statErr := os.Stat(cfgPath)
	if finalCfg.ExternalOverride && statErr != nil {
		t.Fatalf("memory says external override but disk missing voice.json: %v", statErr)
	}
	if !finalCfg.ExternalOverride && !os.IsNotExist(statErr) {
		t.Fatalf("memory says auto mode but disk still has voice.json")
	}
}

func TestVoiceSetupCLIModesAndSecurity(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", tmpDir)
	cfgPath := filepath.Join(tmpDir, "voice.json")

	// 1. Plaintext --api-key rejected with exit code 2
	var out, errOut bytes.Buffer
	rc := runVoiceSetupCLIWithIO(
		[]string{"--api-base", "https://api.deepseek.com/v1", "--model", "deepseek-chat", "--api-key", "sk-secret-1234567890", "--config", cfgPath},
		strings.NewReader(""), &out, &errOut, false,
	)
	if rc != 2 {
		t.Fatalf("expected exit 2 for plaintext --api-key, got %d (%s)", rc, errOut.String())
	}

	// 2. Unknown flag with =value rejected with exit code 2 and does not echo value
	out.Reset()
	errOut.Reset()
	rc = runVoiceSetupCLIWithIO([]string{"--bogus=super-secret-value"}, strings.NewReader(""), &out, &errOut, false)
	if rc != 2 {
		t.Fatalf("expected exit 2 for unknown flag, got %d", rc)
	}
	if strings.Contains(errOut.String(), "super-secret-value") {
		t.Fatalf("unknown flag error leaked inline value: %s", errOut.String())
	}

	// 3. --flag=val syntax + --api-key-stdin writes voice.json cleanly without echoing key
	secret := "sk-cli-stdin-secret-9988776655"
	out.Reset()
	errOut.Reset()
	rc = runVoiceSetupCLIWithIO(
		[]string{"--api-base=https://api.anthropic.com", "--model=claude-haiku-4-5", "--format=anthropic", "--api-key-stdin", "--config=" + cfgPath},
		strings.NewReader(secret+"\n"), &out, &errOut, false,
	)
	if rc != 0 {
		t.Fatalf("setup --api-key-stdin failed rc=%d err=%s", rc, errOut.String())
	}
	if strings.Contains(out.String(), secret) {
		t.Fatalf("stdout must never echo secret key: %s", out.String())
	}
	loaded, err := loadVoiceConfig(VoiceCLIFlags{ConfigPath: cfgPath}, func(string) string { return "" })
	if err != nil {
		t.Fatalf("loadVoiceConfig failed: %v", err)
	}
	if !loaded.Enabled || !loaded.ExternalOverride || loaded.APIFormat != "anthropic" || loaded.Model != "claude-haiku-4-5" || loaded.APIKey != secret {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}

	// 4. Oversized --api-key-file rejected cleanly
	bigKeyPath := filepath.Join(tmpDir, "big.key")
	if err := os.WriteFile(bigKeyPath, bytes.Repeat([]byte("k"), 2048), 0600); err != nil {
		t.Fatalf("write big key file: %v", err)
	}
	out.Reset()
	errOut.Reset()
	rc = runVoiceSetupCLIWithIO(
		[]string{"--api-base", "https://api.deepseek.com/v1", "--model", "deepseek-chat", "--api-key-file", bigKeyPath, "--config", cfgPath},
		strings.NewReader(""), &out, &errOut, false,
	)
	if rc != 1 {
		t.Fatalf("expected exit 1 for oversized key file, got %d", rc)
	}

	// 5. Interactive wizard for local Ollama (no key)
	out.Reset()
	errOut.Reset()
	interactiveInput := "1\nhttp://127.0.0.1:11434/v1\nqwen2.5:7b\n\n"
	rc = runVoiceSetupCLIWithIO([]string{"--config", cfgPath}, strings.NewReader(interactiveInput), &out, &errOut, false)
	if rc != 0 {
		t.Fatalf("interactive ollama setup failed rc=%d err=%s out=%s", rc, errOut.String(), out.String())
	}
	loaded2, err := loadVoiceConfig(VoiceCLIFlags{ConfigPath: cfgPath}, func(string) string { return "" })
	if err != nil {
		t.Fatalf("loadVoiceConfig ollama failed: %v", err)
	}
	if !loaded2.Enabled || !loaded2.NoKey || loaded2.APIKey != "" || loaded2.Model != "qwen2.5:7b" {
		t.Fatalf("unexpected ollama config: %+v", loaded2)
	}

	// 6. Reset CLI removes file (supports --config=path)
	out.Reset()
	errOut.Reset()
	rc = runVoiceResetCLIWithIO([]string{"--config=" + cfgPath}, &out, &errOut, false)
	if rc != 0 {
		t.Fatalf("reset CLI failed rc=%d err=%s", rc, errOut.String())
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("expected voice.json removed by reset CLI")
	}
}
