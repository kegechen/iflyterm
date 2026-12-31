package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func newDirectLocalRequest(method, target, body string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:8765"
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestLocalPathIsDirectLoopbackDesktopRequest(t *testing.T) {
	allowCases := []struct {
		name       string
		remoteAddr string
		host       string
	}{
		{"ipv4_127", "127.0.0.1:12345", "127.0.0.1:8080"},
		{"ipv4_localhost", "127.0.0.1:12345", "localhost:8080"},
		{"ipv4_localhost_noport", "127.0.0.1:12345", "LOCALHOST"},
		{"ipv6_loopback_bracket", "[::1]:12345", "[::1]:8080"},
		{"ipv6_loopback_bare", "[::1]:12345", "::1"},
		{"ipv4_mapped_ipv6", "[::ffff:127.0.0.1]:12345", "127.0.0.1"},
	}
	for _, tc := range allowCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/local/stat-paths", nil)
			req.RemoteAddr = tc.remoteAddr
			req.Host = tc.host
			if !isDirectLoopbackDesktopRequest(req) {
				t.Fatalf("expected direct loopback request %+v to be allowed", tc)
			}
		})
	}

	denyHeaders := []string{
		"X-Forwarded-For",
		"X-Forwarded-Host",
		"X-Forwarded-Proto",
		"X-Forwarded-Port",
		"Forwarded",
		"X-Real-IP",
		"True-Client-IP",
		"Via",
		"Tailscale-User-Login",
		"Tailscale-User-Name",
		"CF-Connecting-IP",
	}
	for _, hdr := range denyHeaders {
		t.Run("deny_header_"+hdr, func(t *testing.T) {
			req := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/stat-paths", `{}`)
			req.Header.Set(hdr, "proxy-value")
			if isDirectLoopbackDesktopRequest(req) {
				t.Fatalf("expected request with header %s to be denied", hdr)
			}
		})
	}

	t.Run("deny_non_loopback_host", func(t *testing.T) {
		for _, host := range []string{"demo.ts.net", "192.168.1.50:8765", "example.com", "127.0.0.1.evil.test", ""} {
			req := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/stat-paths", `{}`)
			req.Host = host
			if isDirectLoopbackDesktopRequest(req) {
				t.Fatalf("expected host %q to be denied", host)
			}
		}
	})

	t.Run("deny_non_loopback_remote_addr", func(t *testing.T) {
		for _, addr := range []string{"192.168.1.10:12345", "100.64.0.1:12345", "invalid-addr", ""} {
			req := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/stat-paths", `{}`)
			req.RemoteAddr = addr
			if isDirectLoopbackDesktopRequest(req) {
				t.Fatalf("expected remoteAddr %q to be denied", addr)
			}
		}
	})

	t.Run("deny_relay_context", func(t *testing.T) {
		req := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/stat-paths", `{}`)
		ctx := context.WithValue(req.Context(), relayDeviceCtxKey, RelayAuthContext{
			MobileDeviceID: "dev-1",
			MobileDeviceFP: "fp-1",
			Transport:      RelayTransportMobileRelay,
		})
		req = req.WithContext(ctx)
		if isDirectLoopbackDesktopRequest(req) {
			t.Fatal("expected relay-authenticated request to be denied")
		}
	})

	t.Run("deny_embed_query", func(t *testing.T) {
		req := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/stat-paths?embed=1", `{}`)
		if isDirectLoopbackDesktopRequest(req) {
			t.Fatal("expected embed=1 request to be denied")
		}
	})

	t.Run("deny_embed_referer", func(t *testing.T) {
		req := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/stat-paths", `{}`)
		req.Header.Set("Referer", "http://127.0.0.1:8765/?embed=1&pid=123")
		if isDirectLoopbackDesktopRequest(req) {
			t.Fatal("expected Referer embed=1 request to be denied")
		}
	})
}

func TestLocalPathEndpointMethodAndContentTypeGuards(t *testing.T) {
	mux := http.NewServeMux()
	registerLocalPathRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

	endpoints := []string{
		"/api/local/pick-paths",
		"/api/local/clipboard-paths",
		"/api/local/stat-paths",
	}

	for _, ep := range endpoints {
		t.Run("non_post_"+ep, func(t *testing.T) {
			req := newDirectLocalRequest(http.MethodGet, "http://127.0.0.1:8765"+ep, "")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("GET %s expected 403, got %d", ep, rec.Code)
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("expected Cache-Control: no-store, got %q", rec.Header().Get("Cache-Control"))
			}
		})

		t.Run("non_json_"+ep, func(t *testing.T) {
			req := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765"+ep, `{}`)
			req.Header.Set("Content-Type", "text/plain")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("non-JSON POST %s expected 403, got %d", ep, rec.Code)
			}
		})

		t.Run("proxy_header_"+ep, func(t *testing.T) {
			req := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765"+ep, `{}`)
			req.Header.Set("X-Forwarded-For", "10.0.0.2")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("proxied POST %s expected 403, got %d", ep, rec.Code)
			}
		})

		t.Run("relay_ctx_"+ep, func(t *testing.T) {
			req := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765"+ep, `{}`)
			ctx := context.WithValue(req.Context(), relayDeviceCtxKey, RelayAuthContext{
				MobileDeviceFP: "fp-test",
				Transport:      RelayTransportMobileRelay,
			})
			req = req.WithContext(ctx)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("relay POST %s expected 403, got %d", ep, rec.Code)
			}
		})
	}
}

func TestLocalPathSanitizeRejectsUnsafe(t *testing.T) {
	tmpDir := t.TempDir()
	unsafe := []string{
		"",
		"   ",
		`\\fileserver\share\secret.txt`,
		`//fileserver/share/secret.txt`,
		`\\.\PhysicalDrive0`,
		`\\?\C:\Windows\System32`,
		`//./COM1`,
		`//?/C:/Windows`,
		tmpDir + "\x00evil",
		tmpDir + "\nline2",
		tmpDir + "\rline2",
		"relative/path/file.txt",
	}
	for _, raw := range unsafe {
		if got, ok := sanitizeLocalPath(raw); ok {
			t.Fatalf("expected unsafe path %q to be rejected, got %q", raw, got)
		}
	}
	if got, ok := sanitizeLocalPath(tmpDir); !ok || got != filepath.Clean(tmpDir) {
		t.Fatalf("expected temp dir %q to pass sanitizeLocalPath, got (%q, %v)", tmpDir, got, ok)
	}
}

func TestLocalPathStatEndpoint(t *testing.T) {
	tmpDir := t.TempDir()
	subDir := filepath.Join(tmpDir, "nested-folder")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fileA := filepath.Join(tmpDir, "sample.txt")
	if err := os.WriteFile(fileA, []byte("hello local path"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(tmpDir, "does-not-exist.txt")

	mux := http.NewServeMux()
	registerLocalPathRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

	payload, _ := json.Marshal(localStatRequest{
		Paths: []string{
			fileA,
			fileA, // duplicate should be deduped
			subDir,
			missing,
			`\\remote\share\a.txt`,
			`\\.\PhysicalDrive0`,
			fileA + "\n",
		},
	})
	req := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/stat-paths", string(payload))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", rec.Header().Get("Cache-Control"))
	}
	var resp struct {
		OK    bool             `json:"ok"`
		Paths []localPathEntry `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !resp.OK || len(resp.Paths) != 2 {
		t.Fatalf("expected 2 valid entries, got %+v", resp)
	}
	if resp.Paths[0].Path != fileA || resp.Paths[0].IsDir || resp.Paths[0].Size != int64(len("hello local path")) || resp.Paths[0].Name != "sample.txt" {
		t.Fatalf("unexpected file entry: %+v", resp.Paths[0])
	}
	if resp.Paths[1].Path != subDir || !resp.Paths[1].IsDir || resp.Paths[1].Size != 0 || resp.Paths[1].Name != "nested-folder" {
		t.Fatalf("unexpected dir entry: %+v", resp.Paths[1])
	}

	// Verify 50-item cap
	var many []string
	for i := 0; i < 60; i++ {
		p := filepath.Join(tmpDir, "f_"+string(rune('a'+(i%26)))+"_"+string(rune('0'+(i/26)))+".txt")
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		many = append(many, p)
	}
	capPayload, _ := json.Marshal(localStatRequest{Paths: many})
	capReq := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/stat-paths", string(capPayload))
	capRec := httptest.NewRecorder()
	mux.ServeHTTP(capRec, capReq)
	if capRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for capped stat, got %d", capRec.Code)
	}
	var capResp struct {
		Paths []localPathEntry `json:"paths"`
	}
	if err := json.Unmarshal(capRec.Body.Bytes(), &capResp); err != nil {
		t.Fatal(err)
	}
	if len(capResp.Paths) != localPathsMaxCount {
		t.Fatalf("expected %d capped entries, got %d", localPathsMaxCount, len(capResp.Paths))
	}
}

func TestLocalPathPickSingleFlightAndModes(t *testing.T) {
	tmpDir := t.TempDir()
	sampleFile := filepath.Join(tmpDir, "picked.md")
	if err := os.WriteFile(sampleFile, []byte("# demo"), 0o600); err != nil {
		t.Fatal(err)
	}

	origPick := pickLocalPathsFn
	t.Cleanup(func() {
		pickLocalPathsFn = origPick
		localPickInFlight.Store(false)
	})

	started := make(chan struct{})
	release := make(chan struct{})
	pickLocalPathsFn = func(ctx context.Context, mode, initialDir string) ([]string, bool, error) {
		close(started)
		<-release
		return []string{sampleFile}, false, nil
	}

	mux := http.NewServeMux()
	registerLocalPathRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/pick-paths", `{"mode":"files"}`)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		firstDone <- rec
	}()

	<-started

	// Concurrent second request must get 409 Conflict immediately.
	req2 := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/pick-paths", `{"mode":"files"}`)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusConflict {
		t.Fatalf("expected concurrent pick to return 409 Conflict, got %d: %s", rec2.Code, rec2.Body.String())
	}

	close(release)
	rec1 := <-firstDone
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected first pick to succeed with 200, got %d: %s", rec1.Code, rec1.Body.String())
	}
	var resp1 struct {
		OK        bool             `json:"ok"`
		Cancelled bool             `json:"cancelled"`
		Paths     []localPathEntry `json:"paths"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if !resp1.OK || resp1.Cancelled || len(resp1.Paths) != 1 || resp1.Paths[0].Path != sampleFile {
		t.Fatalf("unexpected pick response: %+v", resp1)
	}

	// Cancelled pick
	pickLocalPathsFn = func(ctx context.Context, mode, initialDir string) ([]string, bool, error) {
		return nil, true, nil
	}
	reqCancel := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/pick-paths", `{"mode":"folder"}`)
	recCancel := httptest.NewRecorder()
	mux.ServeHTTP(recCancel, reqCancel)
	if recCancel.Code != http.StatusOK {
		t.Fatalf("expected cancelled pick 200, got %d", recCancel.Code)
	}
	var respCancel struct {
		OK        bool             `json:"ok"`
		Cancelled bool             `json:"cancelled"`
		Paths     []localPathEntry `json:"paths"`
	}
	if err := json.Unmarshal(recCancel.Body.Bytes(), &respCancel); err != nil {
		t.Fatal(err)
	}
	if !respCancel.OK || !respCancel.Cancelled || len(respCancel.Paths) != 0 {
		t.Fatalf("unexpected cancel response: %+v", respCancel)
	}

	// Unsupported host picker returns 501
	pickLocalPathsFn = func(ctx context.Context, mode, initialDir string) ([]string, bool, error) {
		return nil, false, errLocalPickerUnsupported
	}
	req501 := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/pick-paths", `{"mode":"files"}`)
	rec501 := httptest.NewRecorder()
	mux.ServeHTTP(rec501, req501)
	if rec501.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501 for unsupported picker, got %d", rec501.Code)
	}

	// Invalid mode returns 400
	reqBad := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/pick-paths", `{"mode":"invalid"}`)
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid mode, got %d", recBad.Code)
	}
}

func TestLocalPathClipboardEndpoint(t *testing.T) {
	tmpDir := t.TempDir()
	clipFile := filepath.Join(tmpDir, "clip.log")
	if err := os.WriteFile(clipFile, []byte("logdata"), 0o600); err != nil {
		t.Fatal(err)
	}

	origClip := readClipboardPathsFn
	t.Cleanup(func() { readClipboardPathsFn = origClip })

	readClipboardPathsFn = func(ctx context.Context) ([]string, error) {
		return []string{clipFile, `\\server\share\skip.txt`, filepath.Join(tmpDir, "missing.log")}, nil
	}

	mux := http.NewServeMux()
	registerLocalPathRoutes(mux, func(w http.ResponseWriter, r *http.Request) bool { return true })

	req := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/clipboard-paths", `{}`)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK    bool             `json:"ok"`
		Paths []localPathEntry `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || len(resp.Paths) != 1 || resp.Paths[0].Path != clipFile {
		t.Fatalf("unexpected clipboard response: %+v", resp)
	}

	// Oversized body (> 32KB) rejected
	big := bytes.Repeat([]byte("a"), localPathsMaxBody+1024)
	reqBig := newDirectLocalRequest(http.MethodPost, "http://127.0.0.1:8765/api/local/stat-paths", `{"paths":["`+string(big)+`"]}`)
	recBig := httptest.NewRecorder()
	mux.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for oversized body, got %d", recBig.Code)
	}
}

func TestLocalPathFiltersSpecialDeviceFiles(t *testing.T) {
	specialPath := "/dev/null"
	if runtime.GOOS == "windows" {
		specialPath = `C:\NUL`
	}
	entries := statLocalPaths([]string{specialPath})
	if len(entries) != 0 {
		t.Fatalf("expected special device file %q to be filtered out, got %+v", specialPath, entries)
	}
}

func TestLocalPathParseFileURIListPreservesLiteralPercent(t *testing.T) {
	raw := strings.Join([]string{
		"# comment line",
		"file:///tmp/100%25%20done.txt",
		"file://localhost/tmp/a%2520b.txt",
		"file://remote-host/share/secret.txt",
		"https://example.com/ignored.txt",
	}, "\n")
	got := parseFileURIList(raw)
	want := []string{
		filepath.Clean("/tmp/100% done.txt"),
		filepath.Clean("/tmp/a%20b.txt"),
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d URIs (%v), got %d (%v)", len(want), want, len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("entry %d mismatch: want %q, got %q", i, want[i], got[i])
		}
	}
}
