package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNonStaticCacheGuardWriterSingleValue302FlusherAndHijacker(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef"

	// Upstream backend simulating PC server with various Cache-Control headers, SSE, and 101 Upgrade.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/agy/file":
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("ETag", `"v1-0123456789abcdef"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("file-body"))
		case "/api/sessions":
			w.Header().Set("Cache-Control", "public, max-age=86400")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("[]"))
		case "/api/agy/btw":
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			fl, ok := w.(http.Flusher)
			if !ok {
				t.Error("upstream ResponseWriter does not implement http.Flusher")
				return
			}
			_, _ = fmt.Fprint(w, "data: event-1\n\n")
			fl.Flush()
			_, _ = fmt.Fprint(w, "data: event-2\n\n")
			fl.Flush()
		case "/assets/xterm/xterm.js":
			w.Header().Set("Cache-Control", "private, max-age=86400")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("// xterm"))
		case "/ws/echo":
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "no hijack", http.StatusInternalServerError)
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			_ = rw.Flush()
			buf := make([]byte, 4)
			if _, err := io.ReadFull(rw, buf); err == nil {
				_, _ = conn.Write([]byte("OK:" + string(buf)))
			}
		case "/api/noop":
			// Deliberately returns without calling WriteHeader/Write.
			return
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	upURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(upURL)
			pr.Out.Header.Del(localProxyTokenHeader)
			stripLocalTokenCookie(pr.Out.Header)
		},
		FlushInterval: -1,
	}

	// Bind a real loopback listener so we get the exact proxyPort for Host/Origin validation
	// and real TCP support for ReverseProxy + SSE Flusher + WebSocket Hijacker.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	srv := &http.Server{Handler: newLocalAuthMiddleware(port, tok, rp)}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	baseURL := "http://127.0.0.1:" + strconv.Itoa(port)
	noRedirectClient := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. /api/agy/file with upstream "private, no-store" -> MUST emit exact SINGLE Cache-Control: no-store (no duplicates!).
	reqFile, _ := http.NewRequest(http.MethodGet, baseURL+"/api/agy/file", nil)
	reqFile.Header.Set(localProxyTokenHeader, tok)
	respFile, err := noRedirectClient.Do(reqFile)
	if err != nil {
		t.Fatalf("GET /api/agy/file: %v", err)
	}
	_, _ = io.ReadAll(respFile.Body)
	respFile.Body.Close()
	if vals := respFile.Header.Values("Cache-Control"); len(vals) != 1 || vals[0] != "no-store" {
		t.Fatalf("/api/agy/file expected single Cache-Control [no-store], got %v", vals)
	}

	// 2. /api/sessions with upstream "public, max-age=86400" -> MUST overwrite to SINGLE Cache-Control: no-store.
	reqSess, _ := http.NewRequest(http.MethodGet, baseURL+"/api/sessions", nil)
	reqSess.Header.Set(localProxyTokenHeader, tok)
	respSess, err := noRedirectClient.Do(reqSess)
	if err != nil {
		t.Fatalf("GET /api/sessions: %v", err)
	}
	_, _ = io.ReadAll(respSess.Body)
	respSess.Body.Close()
	if vals := respSess.Header.Values("Cache-Control"); len(vals) != 1 || vals[0] != "no-store" {
		t.Fatalf("/api/sessions expected single Cache-Control [no-store], got %v", vals)
	}

	// 3. Static xterm asset -> MUST preserve upstream Cache-Control untouched.
	reqStatic, _ := http.NewRequest(http.MethodGet, baseURL+"/assets/xterm/xterm.js", nil)
	reqStatic.Header.Set(localProxyTokenHeader, tok)
	respStatic, err := noRedirectClient.Do(reqStatic)
	if err != nil {
		t.Fatalf("GET xterm.js: %v", err)
	}
	_, _ = io.ReadAll(respStatic.Body)
	respStatic.Body.Close()
	if vals := respStatic.Header.Values("Cache-Control"); len(vals) != 1 || vals[0] != "private, max-age=86400" {
		t.Fatalf("xterm.js expected preserved upstream Cache-Control, got %v", vals)
	}

	// 4. GET /?embed=1&local_token=<tok> -> 302 with single Cache-Control: no-store.
	resp302, err := noRedirectClient.Get(baseURL + "/?embed=1&local_token=" + tok)
	if err != nil {
		t.Fatalf("GET /?local_token: %v", err)
	}
	resp302.Body.Close()
	if resp302.StatusCode != http.StatusFound {
		t.Fatalf("expected 302, got %d", resp302.StatusCode)
	}
	if vals := resp302.Header.Values("Cache-Control"); len(vals) != 1 || vals[0] != "no-store" {
		t.Fatalf("302 redirect expected single Cache-Control [no-store], got %v", vals)
	}

	// 5. GET /?local_token=wrong -> 401 with single Cache-Control: no-store.
	respBadTok, err := noRedirectClient.Get(baseURL + "/?local_token=wrong")
	if err != nil {
		t.Fatalf("GET wrong local_token: %v", err)
	}
	respBadTok.Body.Close()
	if respBadTok.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", respBadTok.StatusCode)
	}
	if vals := respBadTok.Header.Values("Cache-Control"); len(vals) != 1 || vals[0] != "no-store" {
		t.Fatalf("401 invalid query token expected single Cache-Control [no-store], got %v", vals)
	}

	// 6. SSE streaming via Flusher through nonStaticCacheGuardWriter.
	reqSSE, _ := http.NewRequest(http.MethodGet, baseURL+"/api/agy/btw", nil)
	reqSSE.Header.Set(localProxyTokenHeader, tok)
	respSSE, err := noRedirectClient.Do(reqSSE)
	if err != nil {
		t.Fatalf("GET SSE: %v", err)
	}
	sseBody, _ := io.ReadAll(respSSE.Body)
	respSSE.Body.Close()
	if !strings.Contains(string(sseBody), "event-1") || !strings.Contains(string(sseBody), "event-2") {
		t.Fatalf("unexpected SSE body: %q", string(sseBody))
	}
	if vals := respSSE.Header.Values("Cache-Control"); len(vals) != 1 || vals[0] != "no-store" {
		t.Fatalf("SSE expected single Cache-Control [no-store], got %v", vals)
	}

	// 7. WebSocket 101 Switching Protocols Upgrade via Hijacker through nonStaticCacheGuardWriter.
	rawConn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 3*time.Second)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer rawConn.Close()
	_ = rawConn.SetDeadline(time.Now().Add(5 * time.Second))
	wsReq := fmt.Sprintf("GET /ws/echo HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n%s: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n",
		port, localProxyTokenHeader, tok)
	if _, err := rawConn.Write([]byte(wsReq)); err != nil {
		t.Fatalf("write ws upgrade: %v", err)
	}
	br := bufio.NewReader(rawConn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("expected 101 Switching Protocols, got %q (err=%v)", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read ws upgrade headers: %v", err)
		}
		if line == "\r\n" {
			break
		}
	}
	if _, err := rawConn.Write([]byte("PING")); err != nil {
		t.Fatalf("write ws payload: %v", err)
	}
	reply := make([]byte, 7)
	if _, err := io.ReadFull(br, reply); err != nil {
		t.Fatalf("read ws echo: %v", err)
	}
	if string(reply) != "OK:PING" {
		t.Fatalf("unexpected ws echo payload: %q", string(reply))
	}

	// 8. No-op handler that never calls WriteHeader/Write MUST still emit Cache-Control: no-store.
	mwDirect := newLocalAuthMiddleware(18999, tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	reqNoop := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18999/api/noop", nil)
	reqNoop.Header.Set(localProxyTokenHeader, tok)
	recNoop := httptest.NewRecorder()
	mwDirect.ServeHTTP(recNoop, reqNoop)
	if vals := recNoop.Header().Values("Cache-Control"); len(vals) != 1 || vals[0] != "no-store" {
		t.Fatalf("no-op handler expected single Cache-Control [no-store], got %v", vals)
	}
}
