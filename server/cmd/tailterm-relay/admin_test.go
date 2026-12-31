package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsAllowedAdminListenAddr(t *testing.T) {
	origTF := *adminTokenFile
	defer func() {
		*adminTokenFile = origTF
		setActiveAdminTokens(nil)
	}()

	// 1. Without --admin-token-file: ONLY loopback addresses are allowed (backward compatible);
	// non-loopback LAN/Tailscale addresses MUST fail closed!
	*adminTokenFile = ""
	loopbackAllowed := []string{
		"127.0.0.1:18446",
		"[::1]:18446",
		"localhost:18446",
	}
	for _, addr := range loopbackAllowed {
		if !isAllowedAdminListenAddr(addr) {
			t.Fatalf("expected loopback admin addr %q to be allowed without token file", addr)
		}
	}
	nonLoopbackPrivate := []string{
		"100.64.0.1:18446",
		"100.127.255.254:18446",
		"192.168.1.20:18446",
		"10.0.0.5:18446",
		"172.16.8.9:18446",
	}
	for _, addr := range nonLoopbackPrivate {
		if isAllowedAdminListenAddr(addr) {
			t.Fatalf("expected non-loopback admin addr %q without --admin-token-file to be REJECTED (fail-closed)", addr)
		}
	}

	// 2. With valid --admin-token-file: loopback, LAN, and Tailscale addresses are allowed.
	tokPath := filepath.Join(t.TempDir(), "admin.token")
	const validTok = "admin-secret-token-1234567890"
	if err := os.WriteFile(tokPath, []byte(validTok+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	*adminTokenFile = tokPath
	for _, addr := range append(loopbackAllowed, nonLoopbackPrivate...) {
		if !isAllowedAdminListenAddr(addr) {
			t.Fatalf("expected private/loopback/tailscale admin addr %q with valid --admin-token-file to be allowed", addr)
		}
	}

	// 3. Public/wildcard/invalid addresses are ALWAYS rejected, even with --admin-token-file.
	rejected := []string{
		"",
		":18446",
		"0.0.0.0:18446",
		"[::]:18446",
		"8.8.8.8:18446",
		"100.63.255.255:18446",
		"100.128.0.1:18446",
		"example.com:18446",
		"127.0.0.1",
	}
	for _, addr := range rejected {
		if isAllowedAdminListenAddr(addr) {
			t.Fatalf("expected public/wildcard/invalid admin addr %q to be rejected", addr)
		}
	}

	// 4. Non-existent or empty token file must fail closed.
	*adminTokenFile = filepath.Join(t.TempDir(), "missing.token")
	if isAllowedAdminListenAddr("192.168.1.20:18446") {
		t.Fatal("expected missing --admin-token-file to fail closed")
	}
	*adminTokenFile = ""
	setActiveAdminTokens(nil)
}

func TestAdminDashboardEndpointsAndStats(t *testing.T) {
	srv := NewRelayServer(ServerConfig{
		PublicHost:     "relay.example.com",
		AllowAnonymous: true,
		MaxNodes:       32,
		MaxSessions:    64,
	})
	now := time.Now()
	srv.stateMu.Lock()
	srv.nodes["0123456789abcdef0123456789abcdef"] = &pcControlNode{
		nodeID:    "0123456789abcdef0123456789abcdef",
		clientIP:  "198.51.100.10",
		createdAt: now.Add(-120 * time.Second),
	}
	srv.nodeActive["0123456789abcdef0123456789abcdef"] = 2
	srv.totalActive = 2
	srv.peakNodes = 1
	srv.peakSessions = 2
	srv.recordNodeSeenLocked("0123456789abcdef0123456789abcdef", now)
	srv.stateMu.Unlock()
	srv.totalSessions.Store(5)
	srv.totalBytes.Store(1024 * 1024)
	srv.recordAuthFail("203.0.113.9", now)

	sampler := newTrendSampler(srv, time.Hour, 10)
	defer sampler.Close()
	handler := newAdminHandler(srv, sampler)

	// 1. HTML dashboard
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status=%d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "iFlyTerm Relay 实时看板") {
		t.Fatalf("expected dashboard HTML title")
	}

	// 2. JSON stats API
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/stats", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET /api/stats status=%d", rec2.Code)
	}
	var got adminStatsResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode /api/stats: %v", err)
	}
	if got.OnlineNodes != 1 || got.ActiveSessions != 2 || got.DAUNodes != 1 || got.WAUNodes != 1 {
		t.Fatalf("unexpected counts: %+v", got.RelayDashboardSnapshot)
	}
	if got.TotalSessions != 5 || got.TotalBytesRelayed != 1024*1024 || got.TotalAuthFails != 1 {
		t.Fatalf("unexpected counters: %+v", got.RelayDashboardSnapshot)
	}
	if len(got.Trend) != 1 || len(got.Nodes) != 1 || got.Nodes[0].NodeShort != "0123456789ab" {
		t.Fatalf("unexpected trend/nodes: trend=%d nodes=%+v", len(got.Trend), got.Nodes)
	}

	// 3. Healthz + security headers + 404/405 guards
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec3.Code != http.StatusOK || rec3.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("GET /healthz status=%d headers=%v", rec3.Code, rec3.Header())
	}
	rec4 := httptest.NewRecorder()
	handler.ServeHTTP(rec4, httptest.NewRequest(http.MethodPost, "/api/stats", nil))
	if rec4.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on POST /api/stats, got %d", rec4.Code)
	}
	rec5 := httptest.NewRecorder()
	handler.ServeHTTP(rec5, httptest.NewRequest(http.MethodGet, "/unknown", nil))
	if rec5.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on /unknown, got %d", rec5.Code)
	}

	// 4. Midnight DAU rollover must retain currently online nodes even when a new node joins first.
	nextDay := now.Add(25 * time.Hour)
	srv.nowFn = func() time.Time { return nextDay }
	srv.stateMu.Lock()
	srv.recordNodeSeenLocked("fedcba9876543210fedcba9876543210", nextDay)
	srv.stateMu.Unlock()
	snap2 := srv.DashboardSnapshot()
	if snap2.DAUNodes != 2 {
		t.Fatalf("expected midnight rollover to keep online node + new node (DAU=2), got %d", snap2.DAUNodes)
	}
}
