package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMultiCLIReadBoundedLineOversizedDoesNotFreeze(t *testing.T) {
	resetMultiCLIParseCache()
	defer resetMultiCLIParseCache()

	// Real >12MB single line (13 MiB) sandwiched between valid records for Claude, Pi, and Codex.
	dir := t.TempDir()
	hugePad := strings.Repeat("X", 13*1024*1024)

	// 1) Claude JSONL with a 13 MiB single line
	clPath := filepath.Join(dir, "claude-huge.jsonl")
	var clBuf bytes.Buffer
	clBuf.WriteString(`{"type":"user","timestamp":"2026-01-01T00:00:01Z","message":{"role":"user","content":"before huge line"}}` + "\n")
	clBuf.WriteString(`{"type":"assistant","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"`)
	clBuf.WriteString(hugePad)
	clBuf.WriteString(`"}]}}` + "\n")
	clBuf.WriteString(`{"type":"assistant","timestamp":"2026-01-01T00:00:03Z","message":{"role":"assistant","content":[{"type":"text","text":"after huge line ok"}]}}` + "\n")
	if err := os.WriteFile(clPath, clBuf.Bytes(), 0600); err != nil {
		t.Fatalf("write claude huge file: %v", err)
	}
	clItems, _, _, _, err := parseClaudeJSONL(clPath, 0)
	if err != nil {
		t.Fatalf("parseClaudeJSONL(huge) failed: %v", err)
	}
	if len(clItems) != 3 {
		t.Fatalf("expected 3 items (before, placeholder, after), got %d: %#v", len(clItems), clItems)
	}
	if clItems[0].Content != "before huge line" || !strings.Contains(clItems[1].Content, "已跳过") || clItems[2].Content != "after huge line ok" {
		t.Fatalf("unexpected claude huge items: %q | %q | %q", clItems[0].Content, clItems[1].Content, clItems[2].Content)
	}

	// 2) Fast small-threshold test for Pi and Codex
	origLimit := multiCLIMaxLineBytes.Swap(4096)
	t.Cleanup(func() { multiCLIMaxLineBytes.Store(origLimit) })
	big5K := strings.Repeat("Y", 5000)

	piPath := filepath.Join(dir, "pi-huge.jsonl")
	piData := `{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"user","content":"pi before"}}` + "\n" +
		`{"type":"message","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"` + big5K + `"}]}}` + "\n" +
		`{"type":"message","timestamp":"2026-01-01T00:00:03Z","message":{"role":"assistant","content":[{"type":"text","text":"pi after"}]}}` + "\n"
	if err := os.WriteFile(piPath, []byte(piData), 0600); err != nil {
		t.Fatalf("write pi file: %v", err)
	}
	piItems, _, _, _, err := parsePiJSONL(piPath, 0)
	if err != nil || len(piItems) != 3 || piItems[0].Content != "pi before" || !strings.Contains(piItems[1].Content, "已跳过") || piItems[2].Content != "pi after" {
		t.Fatalf("unexpected pi huge result: err=%v items=%#v", err, piItems)
	}

	cxPath := filepath.Join(dir, "codex-huge.jsonl")
	cxData := `{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"codex before"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:02Z","type":"event_msg","payload":{"type":"agent_message","message":"` + big5K + `"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:03Z","type":"event_msg","payload":{"type":"agent_message","message":"codex after"}}` + "\n"
	if err := os.WriteFile(cxPath, []byte(cxData), 0600); err != nil {
		t.Fatalf("write codex file: %v", err)
	}
	cxItems, _, _, _, err := parseCodexJSONL(cxPath, 0)
	if err != nil || len(cxItems) != 3 || cxItems[0].Content != "codex before" || !strings.Contains(cxItems[1].Content, "已跳过") || cxItems[2].Content != "codex after" {
		t.Fatalf("unexpected codex huge result: err=%v items=%#v", err, cxItems)
	}
}

func TestMultiCLIIncrementalOffsetCacheAndInvalidation(t *testing.T) {
	resetMultiCLIParseCache()
	defer resetMultiCLIParseCache()

	dir := t.TempDir()
	clPath := filepath.Join(dir, "claude-inc.jsonl")
	initial := strings.Join([]string{
		`{"type":"user","timestamp":"2026-01-01T00:00:01Z","message":{"role":"user","content":"run tests"}}`,
		`{"type":"assistant","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"tool_use","id":"tu-1","name":"Bash","input":{"command":"go test"}}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(clPath, []byte(initial), 0600); err != nil {
		t.Fatalf("write initial: %v", err)
	}

	// 1) First call -> full parse.
	items1, _, seq1, _, err := parseClaudeJSONL(clPath, 0)
	if err != nil || len(items1) != 2 || items1[1].Status != "running" {
		t.Fatalf("initial parse mismatch: err=%v items=%#v", err, items1)
	}
	if multiCLIFullParseCount.Load() != 1 || multiCLIIncrementalParseCount.Load() != 0 || multiCLICacheHitCount.Load() != 0 {
		t.Fatalf("unexpected counters after 1st parse: full=%d inc=%d hit=%d",
			multiCLIFullParseCount.Load(), multiCLIIncrementalParseCount.Load(), multiCLICacheHitCount.Load())
	}

	// 2) Second call on unchanged file -> pure cache hit (0 full, 0 incremental).
	items2, _, seq2, _, err := parseClaudeJSONL(clPath, 0)
	if err != nil || len(items2) != 2 || seq2 != seq1 {
		t.Fatalf("cache hit parse mismatch: err=%v len=%d seq=%d", err, len(items2), seq2)
	}
	if multiCLIFullParseCount.Load() != 1 || multiCLIIncrementalParseCount.Load() != 0 || multiCLICacheHitCount.Load() != 1 {
		t.Fatalf("expected pure cache hit: full=%d inc=%d hit=%d",
			multiCLIFullParseCount.Load(), multiCLIIncrementalParseCount.Load(), multiCLICacheHitCount.Load())
	}

	// 3) Append tool_result (referencing tu-1 from cached prefix!) + unterminated trailing line (no '\n').
	appendPartial := `{"type":"user","timestamp":"2026-01-01T00:00:03Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu-1","content":"PASS"}]}}` + "\n" +
		`{"type":"assistant","timestamp":"2026-01-01T00:00:04Z","message":{"role":"assistant","content":[{"type":"text","text":"all green"}]}}`
	f, err := os.OpenFile(clPath, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	_, _ = f.WriteString(appendPartial)
	_ = f.Close()

	items3, _, _, _, err := parseClaudeJSONL(clPath, 0)
	if err != nil || len(items3) != 3 {
		t.Fatalf("incremental parse mismatch: err=%v len=%d", err, len(items3))
	}
	if items3[1].Status != "done" || items3[1].Tools[0].OutputPreview != "PASS" {
		t.Fatalf("incremental tool_result failed to update cached tool card: %#v", items3[1])
	}
	if items3[2].Content != "all green" {
		t.Fatalf("expected ephemeral trailing line parsed, got %q", items3[2].Content)
	}
	if multiCLIFullParseCount.Load() != 1 || multiCLIIncrementalParseCount.Load() != 1 {
		t.Fatalf("expected incremental parse (full=1, inc=1), got full=%d inc=%d",
			multiCLIFullParseCount.Load(), multiCLIIncrementalParseCount.Load())
	}

	// 4) Flush '\n' + one more line -> committed offset cleanly picks up the formerly unterminated line without duplicating it.
	f2, err := os.OpenFile(clPath, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatalf("open append 2: %v", err)
	}
	_, _ = f2.WriteString("\n" + `{"type":"user","timestamp":"2026-01-01T00:00:05Z","message":{"role":"user","content":"next step"}}` + "\n")
	_ = f2.Close()

	items4, _, _, _, err := parseClaudeJSONL(clPath, 0)
	if err != nil || len(items4) != 4 || items4[2].Content != "all green" || items4[3].Content != "next step" {
		t.Fatalf("incremental post-newline parse mismatch: err=%v items=%#v", err, items4)
	}
	if multiCLIFullParseCount.Load() != 1 || multiCLIIncrementalParseCount.Load() != 2 {
		t.Fatalf("expected 2nd incremental parse (full=1, inc=2), got full=%d inc=%d",
			multiCLIFullParseCount.Load(), multiCLIIncrementalParseCount.Load())
	}

	// 5) Rewrite file from scratch (different head content) -> must invalidate cache and run full parse.
	rewritten := fmt.Sprintf(`{"type":"user","timestamp":"2026-01-01T00:01:00Z","message":{"role":"user","content":"brand new session %s"}}`+"\n", strings.Repeat("Z", 100))
	if err := os.WriteFile(clPath, []byte(rewritten), 0600); err != nil {
		t.Fatalf("rewrite file: %v", err)
	}
	items5, _, _, _, err := parseClaudeJSONL(clPath, 0)
	if err != nil || len(items5) != 1 || !strings.HasPrefix(items5[0].Content, "brand new session") {
		t.Fatalf("rewritten file parse mismatch: err=%v items=%#v", err, items5)
	}
	if multiCLIFullParseCount.Load() != 2 {
		t.Fatalf("expected cache invalidation full parse (full=2), got full=%d", multiCLIFullParseCount.Load())
	}
}
