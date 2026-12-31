package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSecurityNormalizeAndBlockDownloadPath(t *testing.T) {
	// 1. Reject UNC, Win32 device, and platform-invalid paths.
	badPaths := []string{
		`\\evil.example.com\share\file.txt`,
		`//evil.example.com/share/file.txt`,
		`file://evil.example.com/share/file.txt`,
		`\\?\C:\Windows\win.ini`,
		`\\.\PhysicalDrive0`,
		`relative/file.txt`,
	}
	if runtime.GOOS == "windows" {
		badPaths = append(badPaths, `C:\tmp\web-token::$DATA`, `relative\file.txt`)
	}
	for _, p := range badPaths {
		if got, err := normalizeDownloadPath(p); err == nil {
			t.Fatalf("expected error for unsafe path %q, got %q", p, got)
		}
	}

	// 2. Block sensitive directories, trailing-dot tricks, and secret filenames/extensions.
	sampleRoot := `/tmp/workspace`
	if runtime.GOOS == "windows" {
		sampleRoot = `C:\workspace`
	}
	sensitive := []string{
		filepath.Join(stateRootDir(), "relay-identity.key"),
		filepath.Join(stateRootDir(), "relay-config.json"),
		filepath.Join(stateRootDir(), "admin.json"),
		filepath.Join(sampleRoot, ".env"),
		filepath.Join(sampleRoot, ".env.production"),
		filepath.Join(sampleRoot, "server.key"),
		filepath.Join(sampleRoot, "cert.pem"),
		filepath.Join(sampleRoot, "release.jks"),
	}
	if runtime.GOOS == "windows" {
		sensitive = append(sensitive, filepath.Join(stateRootDir(), "web-token."))
	} else {
		sensitive = append(sensitive, "/etc/passwd", "/proc/self/environ", filepath.Join(sampleRoot, ".zsh_history"))
	}
	for _, p := range sensitive {
		if !isBlockedDownloadFile(p) {
			t.Fatalf("expected %q to be blocked", p)
		}
	}

	// 3. Normal file in a regular directory should be allowed when no allowlist env is set.
	t.Setenv("IFLYTERM_ALLOWED_FILE_ROOTS", "")
	t.Setenv("WT_MIRROR_ALLOWED_FILE_ROOTS", "")
	tmp := t.TempDir()
	okFile := filepath.Join(tmp, "report.txt")
	if err := os.WriteFile(okFile, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	if isBlockedDownloadFile(okFile) {
		t.Fatalf("expected regular file %q to be allowed", okFile)
	}

	// 4. Explicit allowlist restricts downloads strictly to configured roots.
	t.Setenv("IFLYTERM_ALLOWED_FILE_ROOTS", filepath.Join(tmp, "allowed"))
	if !isBlockedDownloadFile(okFile) {
		t.Fatalf("expected %q to be blocked outside IFLYTERM_ALLOWED_FILE_ROOTS", okFile)
	}
}

func TestSecuritySafeInlinePreviewImageExt(t *testing.T) {
	for _, ext := range []string{".png", ".PNG", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".avif"} {
		if !isSafeInlinePreviewImageExt(ext) {
			t.Fatalf("expected raster image ext %q to allow inline preview", ext)
		}
	}
	for _, ext := range []string{".svg", ".SVG", ".html", ".htm", ".xml", ".js", ".pdf", ".txt", ""} {
		if isSafeInlinePreviewImageExt(ext) {
			t.Fatalf("expected non-raster/scriptable ext %q to be denied inline preview", ext)
		}
	}
}

func TestSecurityBracketedPasteSanitization(t *testing.T) {
	in := "hello\x1b[201~; rm -rf /\x1b[200~\x00\x07\nline2\tok"
	got := sanitizeBracketedPaste(in)
	if strings.Contains(got, "\x1b") || strings.Contains(got, "\x00") || strings.Contains(got, "\x07") {
		t.Fatalf("unsafe escape/control bytes survived sanitization: %q", got)
	}
	if got != "hello; rm -rf /\nline2\tok" {
		t.Fatalf("unexpected sanitized paste: %q", got)
	}
}

func TestSecurityHostAndLaunchValidation(t *testing.T) {
	extra := map[string]bool{"custom.example.com": true}
	if !isAllowedHost("127.0.0.1:7681", extra) || !isAllowedHost("localhost:7681", extra) ||
		!isAllowedHost("100.64.1.2:7681", extra) || !isAllowedHost("192.168.1.10:7681", extra) ||
		!isAllowedHost("myhost.tail1234.ts.net:7681", extra) || !isAllowedHost("tailterm.relay.local", extra) ||
		!isAllowedHost("custom.example.com", extra) {
		t.Fatal("expected legitimate local/tailscale/configured hosts to be allowed")
	}
	if isAllowedHost("evil.com:7681", extra) || isAllowedHost("203.0.113.10:7681", extra) {
		t.Fatal("expected arbitrary public host to be blocked in --no-auth mode")
	}

	// Default launch command must NOT contain --dangerously-skip-permissions.
	t.Setenv("IFLYTERM_DEFAULT_CMD", "")
	cmd, err := buildAgyLaunchCommand("", "", "")
	if err != nil {
		t.Fatalf("buildAgyLaunchCommand default err: %v", err)
	}
	if strings.Contains(cmd, "dangerously-skip-permissions") {
		t.Fatalf("default launch command must not skip permissions: %q", cmd)
	}
	if _, err := buildAgyLaunchCommand("agy; calc.exe", "", ""); err == nil {
		t.Fatal("expected shell metacharacter injection in command to be rejected")
	}
	if _, err := buildAgyLaunchCommand("agy", "--model foo | whoami", ""); err == nil {
		t.Fatal("expected shell metacharacter injection in args to be rejected")
	}

	// wt.exe semicolon cwd injection must be rejected.
	if got := sanitizeTabCwd(`C:\Windows; new-tab cmd.exe`); got != "" {
		t.Fatalf("expected semicolon cwd to be rejected, got %q", got)
	}
}

func TestNativeQueryProcessCommandLine(t *testing.T) {
	// Current test process must return a non-empty command line via NtQueryInformationProcess.
	cl := queryProcessCommandLineNative(uint32(os.Getpid()))
	if cl == "" {
		t.Fatal("expected non-empty command line for current process via NtQueryInformationProcess")
	}
}

func TestIsSideThreadHead(t *testing.T) {
	mainHead := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"hello"}` + "\n"
	if isSideThreadHead(mainHead) {
		t.Fatal("expected normal step_index=0 main transcript NOT to be flagged as side thread")
	}
	subagentHead := `{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"subagent task"}` + "\n"
	if !isSideThreadHead(subagentHead) {
		t.Fatal("expected SYSTEM_MESSAGE-only subagent transcript to be flagged as side thread")
	}
	btwHead := `{"step_index":1951,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\nbtw\n</USER_REQUEST>"}` + "\n"
	if !isSideThreadHead(btwHead) {
		t.Fatal("expected /btw side branch with step_index>0 to be flagged as side thread")
	}
}

func TestSecurityHeadersAndFetchMetadata(t *testing.T) {
	handler := withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/", nil)
	handler.ServeHTTP(rec, req)

	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing X-Frame-Options=DENY, got %q", rec.Header().Get("X-Frame-Options"))
	}
	gotCSP := rec.Header().Get("Content-Security-Policy")
	if gotCSP != webChatCSP {
		t.Fatalf("unexpected default CSP: got %q, want %q", gotCSP, webChatCSP)
	}
	for _, directive := range []string{
		"default-src 'self'",
		"script-src 'self'",
		"object-src 'none'",
		"base-uri 'none'",
		"frame-ancestors 'none'",
	} {
		if !strings.Contains(gotCSP, directive) {
			t.Fatalf("CSP missing directive %q: %q", directive, gotCSP)
		}
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing X-Content-Type-Options=nosniff, got %q", rec.Header().Get("X-Content-Type-Options"))
	}
	if rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing Referrer-Policy=no-referrer, got %q", rec.Header().Get("Referrer-Policy"))
	}

	// Block iframe/embed/object destinations.
	for _, dest := range []string{"iframe", "frame", "embed", "object"} {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/", nil)
		r.Header.Set("Sec-Fetch-Dest", dest)
		if isSafeFetchMetadata(r) {
			t.Fatalf("expected Sec-Fetch-Dest=%s to be blocked", dest)
		}
	}

	// Block cross-site API & WS requests, allow top-level GET / document navigation.
	rCrossAPI := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/agy/send", nil)
	rCrossAPI.Header.Set("Sec-Fetch-Site", "cross-site")
	if isSafeFetchMetadata(rCrossAPI) {
		t.Fatal("expected cross-site POST /api/* to be blocked")
	}
	rCrossGetAPI := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/api/sessions", nil)
	rCrossGetAPI.Header.Set("Sec-Fetch-Site", "cross-site")
	if isSafeFetchMetadata(rCrossGetAPI) {
		t.Fatal("expected cross-site GET /api/* to be blocked")
	}
	rSameSiteAPI := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/api/sessions", nil)
	rSameSiteAPI.Header.Set("Sec-Fetch-Site", "same-site")
	if isSafeFetchMetadata(rSameSiteAPI) {
		t.Fatal("expected same-site cross-subdomain GET /api/* to be blocked")
	}
	for _, navPath := range []string{"/", "/chat", "/terminal"} {
		rTopNav := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681"+navPath, nil)
		rTopNav.Header.Set("Sec-Fetch-Site", "cross-site")
		rTopNav.Header.Set("Sec-Fetch-Dest", "document")
		if !isSafeFetchMetadata(rTopNav) {
			t.Fatalf("expected top-level GET %s document navigation to be allowed", navPath)
		}
	}
	rCrossAsset := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/assets/web/app.js", nil)
	rCrossAsset.Header.Set("Sec-Fetch-Site", "cross-site")
	rCrossAsset.Header.Set("Sec-Fetch-Dest", "script")
	if isSafeFetchMetadata(rCrossAsset) {
		t.Fatal("expected cross-site GET /assets/web/* to be blocked")
	}
}

func TestSecurityTailscaleAndTrustedRemote(t *testing.T) {
	if !isTailscaleInterfaceName("tailscale0") || !isTailscaleInterfaceName("Tailscale") {
		t.Fatal("expected tailscale interface names to match")
	}
	if isTailscaleInterfaceName("eth0") || isTailscaleInterfaceName("Ethernet") || isTailscaleInterfaceName("wlan0") {
		t.Fatal("ordinary LAN/ISP interfaces must NOT match Tailscale interface check")
	}
	if !isTrustedRemoteForLocal("127.0.0.1:54321", "127.0.0.1:7681", "") {
		t.Fatal("loopback must always be trusted")
	}
	if isTrustedRemoteForLocal("100.64.10.20:54321", "100.64.10.1:7681", "") {
		t.Fatal("ISP CGNAT 100.64.0.0/10 must be rejected when no verified Tailscale interface is active")
	}
	if isTrustedRemoteForLocal("100.64.10.20:54321", "100.64.99.1:7681", "100.64.10.1") {
		t.Fatal("CGNAT traffic arriving on non-Tailscale local IP must be rejected even when Tailscale exists")
	}
	if !isTrustedRemoteForLocal("100.64.10.20:54321", "100.64.10.1:7681", "100.64.10.1") {
		t.Fatal("Tailscale 100.64.0.0/10 peer arriving on verified Tailscale IP should be trusted")
	}
	if isTrustedRemoteForLocal("192.168.1.50:54321", "192.168.1.10:7681", "100.64.10.1") {
		t.Fatal("LAN IP must not bypass trusted remote check by default")
	}
	if !isTrustedRemoteForLocalWithLAN("192.168.1.50:54321", "192.168.1.10:7681", "", true) {
		t.Fatal("RFC1918 192.168.x.x peer should be trusted when --allow-lan is enabled")
	}
	if !isTrustedRemoteForLocalWithLAN("10.0.0.15:54321", "10.0.0.2:7681", "", true) {
		t.Fatal("RFC1918 10.x.x.x peer should be trusted when --allow-lan is enabled")
	}
	if !isTrustedRemoteForLocalWithLAN("172.16.8.9:54321", "172.16.8.1:7681", "", true) {
		t.Fatal("RFC1918 172.16-31.x.x peer should be trusted when --allow-lan is enabled")
	}
	if isTrustedRemoteForLocalWithLAN("8.8.8.8:54321", "0.0.0.0:7681", "", true) {
		t.Fatal("public internet IP must NEVER be trusted even when --allow-lan is enabled")
	}
	if isTrustedRemoteForLocalWithLAN("100.64.10.20:54321", "100.64.10.1:7681", "", true) {
		t.Fatal("ISP CGNAT 100.64.0.0/10 must still require verified Tailscale interface even with --allow-lan")
	}
	// RFC1918 boundary checks & IPv6 ULA rejection
	if isTrustedRemoteForLocalWithLAN("172.15.255.255:54321", "0.0.0.0:7681", "", true) {
		t.Fatal("172.15.255.255 is public, must be rejected")
	}
	if isTrustedRemoteForLocalWithLAN("172.32.0.1:54321", "0.0.0.0:7681", "", true) {
		t.Fatal("172.32.0.1 is public, must be rejected")
	}
	if isTrustedRemoteForLocalWithLAN("169.254.1.1:54321", "0.0.0.0:7681", "", true) {
		t.Fatal("169.254.1.1 link-local must be rejected")
	}
	if isTrustedRemoteForLocalWithLAN("[fd7a:115c:a1e0::1]:54321", "[::]:7681", "", true) {
		t.Fatal("IPv6 ULA must NOT be trusted under IPv4 RFC1918 --allow-lan")
	}
	if !isTrustedRemoteForLocalWithLAN("[::ffff:192.168.1.50]:54321", "[::]:7681", "", true) {
		t.Fatal("IPv4-mapped RFC1918 peer should be trusted when --allow-lan is enabled")
	}
	if isTrustedRemoteForLocalWithLAN("[::ffff:8.8.8.8]:54321", "[::]:7681", "", true) {
		t.Fatal("IPv4-mapped public peer must NEVER be trusted")
	}

	// HTTP request level: X-Forwarded-For spoofing must not bypass RemoteAddr check
	rSpoof := httptest.NewRequest(http.MethodGet, "http://192.168.1.10:7681/api/sessions", nil)
	rSpoof.RemoteAddr = "8.8.8.8:54321"
	rSpoof.Header.Set("X-Forwarded-For", "192.168.1.50")
	if isTrustedRequestWithLAN(rSpoof, true) {
		t.Fatal("X-Forwarded-For must NOT bypass RemoteAddr trust check")
	}
	rLAN := httptest.NewRequest(http.MethodGet, "http://192.168.1.10:7681/api/sessions", nil)
	rLAN.RemoteAddr = "192.168.1.50:54321"
	rLAN.Header.Set("Origin", "http://192.168.1.10:7681")
	if !isTrustedRequestWithLAN(rLAN, true) || !isSameOrigin(rLAN) || !isAllowedHost(rLAN.Host, nil) {
		t.Fatal("same-origin RFC1918 LAN request should be allowed when --allow-lan is enabled")
	}
	rCrossLAN := httptest.NewRequest(http.MethodPost, "http://192.168.1.10:7681/api/agy/send", nil)
	rCrossLAN.RemoteAddr = "192.168.1.50:54321"
	rCrossLAN.Header.Set("Origin", "https://evil.example.com")
	if isSameOrigin(rCrossLAN) {
		t.Fatal("cross-origin request from LAN peer must still be blocked by isSameOrigin")
	}
}
