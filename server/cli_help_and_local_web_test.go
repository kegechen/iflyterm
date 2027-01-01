package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsHelpOnlyInvocation(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want bool
	}{
		{"no args", []string{"iflyterm"}, true},
		{"top --help", []string{"iflyterm", "--help"}, true},
		{"top -h", []string{"iflyterm", "-h"}, true},
		{"top help", []string{"iflyterm", "help"}, true},
		{"web --help", []string{"iflyterm", "web", "--help"}, true},
		{"web -h", []string{"iflyterm", "web", "-h"}, true},
		{"web help", []string{"iflyterm", "web", "help"}, true},
		{"web with port and --help", []string{"iflyterm", "web", "--port", "7681", "--help"}, true},
		{"web normal", []string{"iflyterm", "web", "--port", "7681"}, false},
		{"web-daemon --help", []string{"iflyterm", "web-daemon", "--help"}, true},
		{"web-daemon start --help", []string{"iflyterm", "web-daemon", "start", "--help"}, true},
		{"web-daemon stop -h", []string{"iflyterm", "web-daemon", "stop", "-h"}, true},
		{"web-daemon status", []string{"iflyterm", "web-daemon", "status"}, false},
		{"doctor --help", []string{"iflyterm", "doctor", "--help"}, true},
		{"relay --help", []string{"iflyterm", "relay", "--help"}, true},
		{"run --help", []string{"iflyterm", "run", "--help"}, true},
		{"run headless -h", []string{"iflyterm", "run", "--headless", "-h"}, true},
		{"run child cmd --help preserved", []string{"iflyterm", "run", "pwsh", "--help"}, false},
		{"run after -- preserved", []string{"iflyterm", "run", "--", "--help"}, false},
		{"run titled child --help preserved", []string{"iflyterm", "run", "--title", "demo", "git", "--help"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isHelpOnlyInvocation(tc.args); got != tc.want {
				t.Fatalf("isHelpOnlyInvocation(%q) = %v, want %v", tc.args, got, tc.want)
			}
		})
	}
}

func TestRunWebServerHelpDoesNotTouchStateOrRelay(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)
	t.Setenv("WT_MIRROR_STATE_DIR", stateDir)

	var usageBuf bytes.Buffer
	if !runWebServerHelpIfRequested([]string{"--help"}, &usageBuf) {
		t.Fatal("expected runWebServerHelpIfRequested to intercept --help")
	}
	if !strings.Contains(usageBuf.String(), "iflyterm web") || !strings.Contains(usageBuf.String(), "--port") {
		t.Fatalf("unexpected web usage output: %q", usageBuf.String())
	}

	helpArgSets := [][]string{
		{"--help"},
		{"-h"},
		{"help"},
		{"--port", "19991", "--bind", "127.0.0.1", "--help"},
		{"--allow-lan", "-h"},
	}
	for _, args := range helpArgSets {
		rc := runWebServer(args)
		if rc != 0 {
			t.Fatalf("runWebServer(%q) = %d, want 0", args, rc)
		}
		if _, err := os.Stat(filepath.Join(stateDir, "web.json")); !os.IsNotExist(err) {
			t.Fatalf("runWebServer(%q) unexpectedly created web.json (err=%v)", args, err)
		}
		if _, err := os.Stat(filepath.Join(stateDir, "web-token")); !os.IsNotExist(err) {
			t.Fatalf("runWebServer(%q) unexpectedly created web-token (err=%v)", args, err)
		}
		if _, err := os.Stat(stateDir); !os.IsNotExist(err) {
			entries, rerr := os.ReadDir(stateDir)
			if rerr == nil && len(entries) > 0 {
				t.Fatalf("runWebServer(%q) wrote unexpected files into stateDir: %v", args, entries)
			}
		}
	}
}

func TestSubcommandsHelpFlagsZeroSideEffects(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)
	t.Setenv("WT_MIRROR_STATE_DIR", stateDir)

	cases := []struct {
		name string
		fn   func() int
	}{
		{"web-daemon --help", func() int { return runWebDaemon([]string{"--help"}) }},
		{"web-daemon -h", func() int { return runWebDaemon([]string{"-h"}) }},
		{"web-daemon help", func() int { return runWebDaemon([]string{"help"}) }},
		{"web-daemon start --help", func() int { return runWebDaemon([]string{"start", "--help"}) }},
		{"web-daemon stop --help", func() int { return runWebDaemon([]string{"stop", "--help"}) }},
		{"web-daemon status -h", func() int { return runWebDaemon([]string{"status", "-h"}) }},
		{"doctor --help", func() int { return runDoctorCLI([]string{"--help"}) }},
		{"doctor -h", func() int { return runDoctorCLI([]string{"-h"}) }},
		{"doctor help", func() int { return runDoctorCLI([]string{"help"}) }},
		{"relay --help", func() int { return runRelayCLI([]string{"--help"}) }},
		{"relay -h", func() int { return runRelayCLI([]string{"-h"}) }},
		{"relay help", func() int { return runRelayCLI([]string{"help"}) }},
		{"relay status --help", func() int { return runRelayCLI([]string{"status", "--help"}) }},
		{"relay hosts --help", func() int { return runRelayCLI([]string{"hosts", "--help"}) }},
		{"relay unbind --help", func() int { return runRelayCLI([]string{"unbind", "--help"}) }},
		{"relay transfer --help", func() int { return runRelayCLI([]string{"transfer", "--help"}) }},
		{"relay config --help", func() int { return runRelayCLI([]string{"config", "--help"}) }},
		{"devices --help", func() int { return runDevicesCLI([]string{"--help"}) }},
		{"devices revoke --help", func() int { return runDevicesCLI([]string{"revoke", "--help"}) }},
		{"web-sessions --help", func() int { return runWebSessionsCLI([]string{"--help"}) }},
		{"web-sessions revoke --help", func() int { return runWebSessionsCLI([]string{"revoke", "--help"}) }},
		{"run --help", func() int { return runMirror([]string{"--help"}, guardActionNormal) }},
		{"run -h", func() int { return runMirror([]string{"-h"}, guardActionNormal) }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rc := tc.fn(); rc != 0 {
				t.Fatalf("%s returned exit code %d, want 0", tc.name, rc)
			}
		})
	}

	if _, err := os.Stat(filepath.Join(stateDir, "web.json")); !os.IsNotExist(err) {
		t.Fatalf("help invocations unexpectedly created web.json (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "web.log")); !os.IsNotExist(err) {
		t.Fatalf("help invocations unexpectedly created web.log (err=%v)", err)
	}
}

func TestWebFaviconAndLocalSessionRoutes(t *testing.T) {
	const testToken = "local-web-token-0123456789abcdef0123456789"
	mux := http.NewServeMux()
	checkAuth := newWebCheckAuth(testToken, false, false, nil, nil)
	registerWebPageRoutes(mux, checkAuth)
	handler := withSecurityHeaders(mux)

	t.Run("favicon returns 200 SVG without requiring auth and supports HEAD/ETag/405", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/favicon.ico", nil)
		req.RemoteAddr = "127.0.0.1:54321"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /favicon.ico status = %d, want 200", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "image/svg+xml") {
			t.Fatalf("GET /favicon.ico Content-Type = %q, want image/svg+xml", ct)
		}
		if !strings.Contains(rec.Body.String(), "<svg") {
			t.Fatalf("GET /favicon.ico body missing <svg: %q", rec.Body.String())
		}
		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Fatal("GET /favicon.ico missing ETag")
		}

		req304 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/favicon.ico", nil)
		req304.Header.Set("If-None-Match", etag)
		rec304 := httptest.NewRecorder()
		handler.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified {
			t.Fatalf("conditional GET /favicon.ico status = %d, want 304", rec304.Code)
		}

		reqHead := httptest.NewRequest(http.MethodHead, "http://127.0.0.1:7681/favicon.ico", nil)
		recHead := httptest.NewRecorder()
		handler.ServeHTTP(recHead, reqHead)
		if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 {
			t.Fatalf("HEAD /favicon.ico status=%d bodyLen=%d, want 200/0", recHead.Code, recHead.Body.Len())
		}

		reqPost := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/favicon.ico", nil)
		recPost := httptest.NewRecorder()
		handler.ServeHTTP(recPost, reqPost)
		if recPost.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST /favicon.ico status = %d, want 405", recPost.Code)
		}
	})

	t.Run("index and terminal HTML declare favicon link and terminal guards local session mode", func(t *testing.T) {
		for _, path := range []string{"/", "/terminal"} {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681"+path, nil)
			req.RemoteAddr = "127.0.0.1:54321"
			req.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: testToken})
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want 200", path, rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, `rel="icon" href="/favicon.ico"`) {
				t.Fatalf("GET %s missing favicon <link> declaration", path)
			}
			if path == "/terminal" && (!strings.Contains(body, "data.remote === false") || !strings.Contains(body, "rawMode === 'local'")) {
				t.Fatalf("GET /terminal missing local-mode guard in probeRemoteWebSessionTerminal")
			}
		}
	})

	t.Run("/_web/api/session requires auth and returns explicit local payload without 404", func(t *testing.T) {
		reqUnauth := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/_web/api/session", nil)
		reqUnauth.RemoteAddr = "127.0.0.1:54321"
		recUnauth := httptest.NewRecorder()
		handler.ServeHTTP(recUnauth, reqUnauth)
		if recUnauth.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated GET /_web/api/session status = %d, want 401", recUnauth.Code)
		}

		reqOK := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/_web/api/session", nil)
		reqOK.RemoteAddr = "127.0.0.1:54321"
		reqOK.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: testToken})
		recOK := httptest.NewRecorder()
		handler.ServeHTTP(recOK, reqOK)
		if recOK.Code != http.StatusOK {
			t.Fatalf("authenticated GET /_web/api/session status = %d, want 200", recOK.Code)
		}
		if cc := recOK.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("GET /_web/api/session Cache-Control = %q, want no-store", cc)
		}
		var payload struct {
			OK     bool   `json:"ok"`
			Remote *bool  `json:"remote"`
			Mode   string `json:"mode"`
		}
		if err := json.Unmarshal(recOK.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode /_web/api/session JSON: %v (body=%q)", err, recOK.Body.String())
		}
		if !payload.OK || payload.Remote == nil || *payload.Remote != false || payload.Mode != "local" {
			t.Fatalf("unexpected local session payload: %+v (raw=%s)", payload, recOK.Body.String())
		}

		reqPost := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/_web/api/session", nil)
		reqPost.RemoteAddr = "127.0.0.1:54321"
		reqPost.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: testToken})
		recPost := httptest.NewRecorder()
		handler.ServeHTTP(recPost, reqPost)
		if recPost.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST /_web/api/session status = %d, want 405", recPost.Code)
		}
	})

	t.Run("/_web/api/session fails closed with 403 if reached via public web gateway context", func(t *testing.T) {
		muxNoAuth := http.NewServeMux()
		registerWebPageRoutes(muxNoAuth, func(w http.ResponseWriter, r *http.Request) bool { return true })
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/_web/api/session", nil)
		ctx := context.WithValue(req.Context(), relayDeviceCtxKey, RelayAuthContext{
			Transport:    RelayTransportWeb,
			WebSessionID: "ws_test_1",
			GatewayFP:    strings.Repeat("a", 64),
		})
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		muxNoAuth.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("web-gateway GET /_web/api/session status = %d, want 403", rec.Code)
		}
	})
}
