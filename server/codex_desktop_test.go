package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexDesktopSessionRequiresMatchingSourceAndHome(t *testing.T) {
	const thread = "12345678-1234-4123-8123-123456789abc"
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	t.Setenv("CODEX_SESSIONS_DIR", "")
	root := filepath.Join(home, "sessions")
	if got := codexSessionsDir(); got != root {
		t.Fatalf("sessions directory = %q, want %q", got, root)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	meta := func(id, origin string) string {
		return fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"originator":%q,"source":"vscode"}}`, id, origin)
	}
	for _, tc := range []struct {
		name, provider, dir, record string
		want                        bool
	}{
		{"desktop", providerCodex, root, meta(thread, "Codex Desktop"), true},
		{"cli", providerCodex, root, meta(thread, "codex-tui"), false},
		{"ide", providerCodex, root, meta(thread, "codex_vscode"), false},
		{"wrong thread", providerCodex, root, meta("different", "Codex Desktop"), false},
		{"wrong provider", providerClaude, root, meta(thread, "Codex Desktop"), false},
		{"different home", providerCodex, t.TempDir(), meta(thread, "Codex Desktop"), false},
		{"incomplete", providerCodex, root, `{"type":"session_meta"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(tc.dir, "rollout-"+thread+".jsonl")
			if err := os.WriteFile(file, []byte(tc.record+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if got := isCodexDesktopSession(formatConvID(tc.provider, thread), file); got != tc.want {
				t.Fatalf("Desktop eligibility = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCodexDesktopQueueRouteRequiresAuthenticationAndOptIn(t *testing.T) {
	t.Setenv("IFLYTERM_CODEX_DESKTOP_QUEUE_BIN", "")
	const token = "test-token"
	for _, tc := range []struct {
		name, auth, method, body string
		noAuth                   bool
		want                     int
	}{
		{"no-auth mode", "", http.MethodPost, `{"text":"hello"}`, true, http.StatusUnauthorized},
		{"missing token", "", http.MethodPost, `{"text":"hello"}`, false, http.StatusUnauthorized},
		{"disabled", token, http.MethodPost, `{"text":"hello"}`, false, http.StatusConflict},
		{"control rejected", token, http.MethodPost, `{"text":"hello","control":"enter"}`, false, http.StatusBadRequest},
		{"wrong method", token, http.MethodGet, "", false, http.StatusMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			registerCodexDesktopQueueRoute(mux, newWebCheckAuth(token, tc.noAuth, false, nil, nil))
			req := httptest.NewRequest(tc.method, "http://127.0.0.1"+codexDesktopQueueRoute, strings.NewReader(tc.body))
			req.RemoteAddr = "127.0.0.1:12345"
			if tc.auth != "" {
				req.Header.Set("Authorization", "Bearer "+tc.auth)
			}
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, req)
			if res.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", res.Code, tc.want, res.Body)
			}
		})
	}
}
