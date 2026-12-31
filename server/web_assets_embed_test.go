package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWebChatAllJSAssetsEmbedded(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("assets", "web"))
	if err != nil {
		t.Fatalf("read assets/web dir: %v", err)
	}
	cache := ensureWebChatAssetCache()
	jsCount := 0
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !strings.HasSuffix(name, ".js") || strings.Contains(name, ".test.") {
			continue
		}
		jsCount++
		if ct, ok := webChatAssetTypes[name]; !ok || !strings.Contains(ct, "javascript") {
			t.Errorf("assets/web/%s missing or invalid in webChatAssetTypes (got %q, ok=%v)", name, ct, ok)
		}
		asset, ok := cache[name]
		if !ok {
			t.Errorf("assets/web/%s missing from embedded webChatAssets cache (check //go:embed in server/web.go)", name)
			continue
		}
		if len(asset.raw) == 0 {
			t.Errorf("assets/web/%s embedded with empty content", name)
		}
		if asset.etag == "" {
			t.Errorf("assets/web/%s missing ETag", name)
		}
		// Ensure startup did NOT eagerly pre-compress Web Chat JS assets.
		if len(asset.gz) != 0 {
			t.Errorf("assets/web/%s should use lazy gzip caching instead of eager pre-compression", name)
		}
	}
	if jsCount < 14 {
		t.Fatalf("expected at least 14 JS assets in assets/web, got %d", jsCount)
	}
}

func TestLazyGzipAssetServing(t *testing.T) {
	asset, ok := ensureWebChatAssetCache()["app.js"]
	if !ok {
		t.Fatal("app.js missing from webChatAssets")
	}

	req := httptest.NewRequest(http.MethodGet, "/assets/web/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	servePreparedStaticAsset(rec, req, asset, "no-cache")

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected Content-Encoding: gzip, got %q", rec.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader failed: %v", err)
	}
	defer zr.Close()
	decoded, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read gunzip body: %v", err)
	}
	if string(decoded) != string(asset.raw) {
		t.Fatalf("gunzipped content mismatch: got %d bytes, want %d bytes", len(decoded), len(asset.raw))
	}
	if _, cached := lazyGzipCache.Load(asset.etag); !cached {
		t.Fatal("expected lazy gzip output cached in lazyGzipCache")
	}
}

func TestLimitedListenerEnforcesCap(t *testing.T) {
	base, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ln := newLimitedListener(base, 2)
	defer ln.Close()

	acceptCh := make(chan net.Conn, 4)
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			acceptCh <- c
		}
	}()

	c1, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("dial 1: %v", err)
	}
	defer c1.Close()
	s1 := <-acceptCh

	c2, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("dial 2: %v", err)
	}
	defer c2.Close()
	s2 := <-acceptCh

	c3, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("dial 3: %v", err)
	}
	defer c3.Close()

	select {
	case s3 := <-acceptCh:
		s3.Close()
		t.Fatal("expected 3rd connection to wait while cap=2 is full")
	case <-time.After(80 * time.Millisecond):
	}

	_ = s1.Close()
	select {
	case s3 := <-acceptCh:
		_ = s3.Close()
	case <-time.After(time.Second):
		t.Fatal("expected 3rd connection to be accepted after closing 1st server conn")
	}
	_ = s2.Close()
}

func TestWebAuthFailLimiterBackoff(t *testing.T) {
	now := time.Now()
	lim := newWebAuthFailLimiter()
	lim.nowFn = func() time.Time { return now }

	for i := 1; i < webAuthFailSoftThresh; i++ {
		delay, blocked := lim.RecordFailure("100.64.0.9")
		if delay != 0 || blocked {
			t.Fatalf("attempt %d should have zero delay & not blocked, got delay=%v blocked=%v", i, delay, blocked)
		}
	}
	delay, blocked := lim.RecordFailure("100.64.0.9")
	if delay <= 0 || blocked {
		t.Fatalf("attempt %d should apply soft backoff, got delay=%v blocked=%v", webAuthFailSoftThresh, delay, blocked)
	}
	// Success clears counter immediately.
	lim.RecordSuccess("100.64.0.9")
	delay, blocked = lim.RecordFailure("100.64.0.9")
	if delay != 0 || blocked {
		t.Fatalf("expected counter cleared after RecordSuccess, got delay=%v blocked=%v", delay, blocked)
	}
	// Reaching hard threshold returns 429 hard block.
	for i := 2; i < webAuthFailHardThresh; i++ {
		_, _ = lim.RecordFailure("100.64.0.9")
	}
	_, blocked = lim.RecordFailure("100.64.0.9")
	if !blocked {
		t.Fatalf("expected hard block at attempt %d", webAuthFailHardThresh)
	}
}

func TestWebSeqTrackerAndResyncDataB64(t *testing.T) {
	now := time.Unix(1700000000, 0)
	tr := newWebSeqTracker(100, 200*time.Millisecond)
	tr.nowFn = func() time.Time { return now }

	// First chunk emits immediately.
	seq, emit := tr.Advance(12)
	if !emit || seq != 112 {
		t.Fatalf("first Advance: got seq=%d emit=%v, want 112 true", seq, emit)
	}
	// Subsequent small chunk within 200ms coalesces until FlushDue or interval elapses.
	now = now.Add(50 * time.Millisecond)
	seq, emit = tr.Advance(8)
	if emit || seq != 120 {
		t.Fatalf("coalesced Advance: got seq=%d emit=%v, want 120 false", seq, emit)
	}
	if fseq, due := tr.FlushDue(); !due || fseq != 120 {
		t.Fatalf("FlushDue: got seq=%d due=%v, want 120 true", fseq, due)
	}
	if _, due := tr.FlushDue(); due {
		t.Fatal("second FlushDue without new output should be false")
	}

	// Resync resets seq and preserves invalid UTF-8 bytes losslessly via data_b64.
	tr.SetResync(500)
	if _, due := tr.FlushDue(); due {
		t.Fatal("FlushDue right after SetResync should be false")
	}
	rawBytes := []byte{0x1b, '[', '3', '1', 'm', 0xff, 0xfe, 'O', 'K'}
	frameBytes, err := buildWSResyncFrameJSON(500, rawBytes)
	if err != nil {
		t.Fatalf("buildWSResyncFrameJSON: %v", err)
	}
	var parsed struct {
		Type    string `json:"type"`
		Seq     uint64 `json:"seq"`
		DataB64 string `json:"data_b64"`
	}
	if err := json.Unmarshal(frameBytes, &parsed); err != nil {
		t.Fatalf("unmarshal resync JSON: %v", err)
	}
	if parsed.Type != "resync" || parsed.Seq != 500 {
		t.Fatalf("unexpected header: %+v", parsed)
	}
	decoded, err := base64.StdEncoding.DecodeString(parsed.DataB64)
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}
	if !bytes.Equal(decoded, rawBytes) {
		t.Fatalf("data_b64 mismatch: got %x, want %x", decoded, rawBytes)
	}
}

// W1-P1-SEQ regression: legacy snapshot collection accumulates snapRawBytes BEFORE advancing
// seqTracker so the 200ms ticker cannot race ahead of writeSanitizedOut and single-frame
// snapshots NEVER drop their first seq update.
func TestWebLegacySnapshotSeqDeferredUntilAfterWrite(t *testing.T) {
	now := time.Unix(1700000000, 0)
	tr := newWebSeqTracker(1000, 200*time.Millisecond)
	tr.nowFn = func() time.Time { return now }

	// Simulate collecting a single-frame legacy snapshot over >200ms without advancing seqTracker yet.
	snapRawBytes := 0
	snapRawBytes += 4096
	now = now.Add(350 * time.Millisecond)

	// Background 200ms ticker fires during collection -> MUST NOT emit any premature seq!
	if seq, due := tr.FlushDue(); due {
		t.Fatalf("W1-P1-SEQ VIOLATION: background ticker emitted premature seq=%d before writeSanitizedOut", seq)
	}

	// After writeSanitizedOut completes, commitLegacySnapshotSeq advances and emits initial seq=5096.
	var emitted []uint64
	if err := commitLegacySnapshotSeq(tr, snapRawBytes, func(seq uint64) error {
		emitted = append(emitted, seq)
		return nil
	}); err != nil {
		t.Fatalf("commitLegacySnapshotSeq failed: %v", err)
	}
	if len(emitted) != 1 || emitted[0] != 5096 {
		t.Fatalf("expected single initial seq=5096 after single-frame snapshot write, got %v", emitted)
	}
	// No duplicate FlushDue right after commit.
	if seq, due := tr.FlushDue(); due {
		t.Fatalf("unexpected duplicate FlushDue seq=%d after commitLegacySnapshotSeq", seq)
	}
}
