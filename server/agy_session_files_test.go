package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func setupSessionFilesTestEnv(t *testing.T) (workDir string, uploadsDir string) {
	t.Helper()
	tmp := t.TempDir()
	// Keep HOME / APPDATA / LOCALAPPDATA / state / uploads isolated from host machine.
	homeDir := filepath.Join(tmp, "home")
	localApp := filepath.Join(tmp, "localappdata")
	stateDir := filepath.Join(tmp, "state")
	uploadsDir = filepath.Join(tmp, "uploads")
	workDir = filepath.Join(tmp, "workspace")
	for _, d := range []string{homeDir, localApp, stateDir, uploadsDir, workDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	t.Setenv("LOCALAPPDATA", localApp)
	t.Setenv("APPDATA", filepath.Join(tmp, "appdata"))
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)
	t.Setenv("IFLYTERM_UPLOADS_DIR", uploadsDir)
	t.Setenv("IFLYTERM_ALLOWED_FILE_ROOTS", "")
	t.Setenv("WT_MIRROR_ALLOWED_FILE_ROOTS", "")
	return workDir, uploadsDir
}

func mustWriteSessionFile(t *testing.T, p string, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

// 1. Long Content truncation resistance across Agy, Claude, Codex (apply_patch), Pi, and call_mcp_tool.
func TestSessionFiles_01_LongContentTruncationResistance(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	bigBody := strings.Repeat("A", 20*1024)

	agyFile := mustWriteSessionFile(t, filepath.Join(workDir, "agy_big.md"), "# agy")
	claudeFile := mustWriteSessionFile(t, filepath.Join(workDir, "claude_big.go"), "package main")
	codexFile := mustWriteSessionFile(t, filepath.Join(workDir, "codex_patch.ts"), "export const x = 1;")
	piFile := mustWriteSessionFile(t, filepath.Join(workDir, "pi_big.py"), "print(1)")
	mcpFile := mustWriteSessionFile(t, filepath.Join(workDir, "mcp_export.png"), "png")

	// Agy write_file: Content sorts alphabetically before Path so ArgsPreview truncates Path out,
	// yet FilePaths MUST preserve the full untruncated Path!
	agyTool := summarizeToolCall(rawAgyToolReq{
		Name: "write_file",
		Args: map[string]any{
			"Content": bigBody,
			"Path":    agyFile,
		},
	})
	if len(agyTool.FilePaths) != 1 || agyTool.FilePaths[0] != agyFile {
		t.Fatalf("Agy write_file lost Path under 20KB Content: %+v", agyTool.FilePaths)
	}

	// Agy call_mcp_tool nested Arguments (JSON string & map)
	mcpTool := summarizeToolCall(rawAgyToolReq{
		Name: "call_mcp_tool",
		Args: map[string]any{
			"ServerName": "mastergo",
			"ToolName":   "export",
			"Arguments": map[string]any{
				"Payload":    bigBody,
				"OutputPath": mcpFile,
			},
		},
	})
	if len(mcpTool.FilePaths) != 1 || mcpTool.FilePaths[0] != mcpFile {
		t.Fatalf("call_mcp_tool lost nested OutputPath: %+v", mcpTool.FilePaths)
	}

	// Claude JSONL parser with 20KB content
	claudeLog := filepath.Join(t.TempDir(), "claude.jsonl")
	clLine, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": "2027-01-01T10:00:00Z",
		"message": map[string]any{
			"role": "assistant",
			"content": []map[string]any{{
				"type": "tool_use",
				"id":   "tu-1",
				"name": "Write",
				"input": map[string]any{
					"content":   bigBody,
					"file_path": claudeFile,
				},
			}},
		},
	})
	mustWriteSessionFile(t, claudeLog, string(clLine)+"\n")
	clItems, _, _, _, err := parseClaudeJSONL(claudeLog, 0)
	if err != nil || len(clItems) == 0 || len(clItems[0].Tools) == 0 || len(clItems[0].Tools[0].FilePaths) != 1 || clItems[0].Tools[0].FilePaths[0] != claudeFile {
		t.Fatalf("Claude parser lost file_path under 20KB content: err=%v items=%+v", err, clItems)
	}

	// Codex JSONL parser with apply_patch > 20KB (relative path resolved against cwd)
	codexLog := filepath.Join(t.TempDir(), "codex.jsonl")
	patchText := "*** Begin Patch\n*** Update File: codex_patch.ts\n@@\n+" + bigBody + "\n*** End Patch\n"
	cxLine, _ := json.Marshal(map[string]any{
		"type":      "response_item",
		"timestamp": "2027-01-01T10:01:00Z",
		"payload": map[string]any{
			"type":    "custom_tool_call",
			"call_id": "cx-1",
			"name":    "apply_patch",
			"input":   patchText,
		},
	})
	mustWriteSessionFile(t, codexLog, string(cxLine)+"\n")
	cxItems, _, _, _, err := parseCodexJSONL(codexLog, 0)
	if err != nil || len(cxItems) == 0 || len(cxItems[0].Tools) == 0 || len(cxItems[0].Tools[0].FilePaths) != 1 || cxItems[0].Tools[0].FilePaths[0] != "codex_patch.ts" {
		t.Fatalf("Codex apply_patch parser lost path: err=%v items=%+v", err, cxItems)
	}

	// Pi JSONL parser with 20KB content
	piLog := filepath.Join(t.TempDir(), "pi.jsonl")
	piLine, _ := json.Marshal(map[string]any{
		"type":      "message",
		"timestamp": "2027-01-01T10:02:00Z",
		"message": map[string]any{
			"role": "assistant",
			"content": []map[string]any{{
				"type": "toolCall",
				"id":   "pi-1",
				"name": "write",
				"arguments": map[string]any{
					"content": bigBody,
					"path":    piFile,
				},
			}},
		},
	})
	mustWriteSessionFile(t, piLog, string(piLine)+"\n")
	piItems, _, _, _, err := parsePiJSONL(piLog, 0)
	if err != nil || len(piItems) == 0 || len(piItems[0].Tools) == 0 || len(piItems[0].Tools[0].FilePaths) != 1 || piItems[0].Tools[0].FilePaths[0] != piFile {
		t.Fatalf("Pi parser lost path under 20KB content: err=%v items=%+v", err, piItems)
	}

	// End-to-end aggregation across all extracted items confirms zero wire bloat (`FilePaths` json:"-")
	// and all 5 files present including relative codex_patch.ts resolved via cwd.
	allItems := []AgyChatItem{
		{Seq: 1, ID: "a1", Role: "tool", Tools: []AgyChatTool{agyTool, mcpTool}},
		{Seq: 2, ID: "c1", Role: "tool", Tools: clItems[0].Tools},
		{Seq: 3, ID: "x1", Role: "tool", Tools: cxItems[0].Tools},
		{Seq: 4, ID: "p1", Role: "tool", Tools: piItems[0].Tools},
	}
	wireBytes, _ := json.Marshal(allItems)
	if strings.Contains(string(wireBytes), "FilePaths") || strings.Contains(string(wireBytes), "file_paths") {
		t.Fatalf("AgyChatTool.FilePaths leaked into JSON wire payload: %s", string(wireBytes))
	}

	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: allItems, lastSeq: 4}, sessionFilesQueryParams{
		ConversationID: "conv-01",
		Cwd:            workDir,
		Scope:          sessionFilesScopeAll,
	})
	if resp.Total != 5 {
		t.Fatalf("expected 5 aggregated files, got %d: %+v", resp.Total, resp.Items)
	}
	wantCodexPath := codexFile
	if canon, cerr := evalCanonicalPath(codexFile); cerr == nil && canon != "" {
		wantCodexPath = canon
	}
	foundCodex := false
	for _, it := range resp.Items {
		if it.Name == "codex_patch.ts" && canonicalFileDedupKey(it.Path) == canonicalFileDedupKey(wantCodexPath) {
			foundCodex = true
		}
	}
	if !foundCodex {
		t.Fatalf("expected codex_patch.ts resolved to %s, got %+v", wantCodexPath, resp.Items)
	}
}

// 2. Multi-source extraction from Content without false positives on /api/agy/chat or /clear.
func TestSessionFiles_02_MultiSourceContentExtractionAndNoFalsePositives(t *testing.T) {
	workDir, uploadsDir := setupSessionFilesTestEnv(t)
	uploadImg := mustWriteSessionFile(t, filepath.Join(uploadsDir, "shot.png"), "pngdata")
	localDoc := mustWriteSessionFile(t, filepath.Join(workDir, "spec.md"), "# spec")
	mdFile := mustWriteSessionFile(t, filepath.Join(workDir, "linked.go"), "package main")

	mdURI := "file:///" + strings.TrimPrefix(filepath.ToSlash(mdFile), "/")
	items := []AgyChatItem{
		{
			Seq:     1,
			ID:      "u1",
			Role:    "user",
			Content: fmt.Sprintf("[附图路径: %s]\n请查看 /api/agy/chat 和 /clear 命令，还有 https://example.com/home/user/fake.png", uploadImg),
		},
		{
			Seq:     2,
			ID:      "a1",
			Role:    "assistant",
			Content: fmt.Sprintf("[本地路径：%s]\n详见 [linked.go](%s) 以及 %s:10-20", localDoc, mdURI, localDoc),
		},
	}

	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 2}, sessionFilesQueryParams{
		ConversationID: "conv-02",
		Cwd:            workDir,
		Scope:          sessionFilesScopeAll,
	})
	if resp.Total != 3 {
		t.Fatalf("expected exactly 3 valid files (no /api/agy/chat, /clear, or URL false positives), got %d: %+v", resp.Total, resp.Items)
	}
	byName := make(map[string]SessionFileItem)
	for _, it := range resp.Items {
		byName[it.Name] = it
	}
	if byName["shot.png"].SourceKind != "user_upload" {
		t.Fatalf("expected shot.png source_kind=user_upload, got %+v", byName["shot.png"])
	}
	if byName["spec.md"].Category != "doc" || byName["linked.go"].Category != "code" {
		t.Fatalf("unexpected categories: spec=%+v linked=%+v", byName["spec.md"], byName["linked.go"])
	}
	if _, bad := byName["chat"]; bad {
		t.Fatalf("false positive extracted /api/agy/chat")
	}
	if _, bad := byName["fake.png"]; bad {
		t.Fatalf("false positive extracted URL path fake.png")
	}
}

// 3. AStudio cloud attachments: searchable, categorized, jumpable, downloadable=false.
func TestSessionFiles_03_AStudioAttachments(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	sc := &astudioSessionCache{
		Turns: []astudioTurnWire{{
			TurnID: "turn-1",
			State:  "completed",
			Messages: []astudioMessageWire{{
				ID:        "msg-att-1",
				Role:      "user",
				Text:      "请帮我评审这份需求稿",
				CreatedAt: "2027-01-01T10:00:00Z",
				Attachments: []astudioMessageAttachmentWire{
					{Name: "architecture_review.pdf", MimeType: "application/pdf", SizeBytes: 40960},
					{Name: "ui_mockup.png", MimeType: "image/png", SizeBytes: 12000},
				},
			}},
		}},
	}
	items := buildAStudioChatItems(sc)
	if len(items) != 1 || len(items[0].Attachments) != 2 {
		t.Fatalf("buildAStudioChatItems did not populate Attachments: %+v", items)
	}
	// Attachments must be json:"-"
	wire, _ := json.Marshal(items)
	if strings.Contains(string(wire), "architecture_review.pdf") {
		t.Fatalf("AgyChatItem.Attachments leaked into wire JSON: %s", string(wire))
	}

	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 1, stateSeq: 1}, sessionFilesQueryParams{
		ConversationID: "astudio:sess-1",
		Cwd:            workDir,
		Query:          "pdf",
	})
	if resp.Total != 1 || len(resp.Items) != 1 {
		t.Fatalf("expected 1 matched AStudio pdf attachment, got %+v", resp)
	}
	got := resp.Items[0]
	if got.Name != "architecture_review.pdf" || got.Category != "doc" || got.Downloadable || got.Exists || got.SourceKind != "astudio_attachment" || got.LatestSeq != 1 {
		t.Fatalf("unexpected AStudio attachment item: %+v", got)
	}
}

// 4. Zero existence side-channel for sensitive files + symlinks + Windows NTFS directory junctions.
func TestSessionFiles_04_ZeroSideChannelSensitiveFilesAndJunction(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	homeDir := os.Getenv("HOME")

	safeFile := mustWriteSessionFile(t, filepath.Join(workDir, "readme.md"), "# safe")
	dotEnv := mustWriteSessionFile(t, filepath.Join(workDir, ".env"), "SECRET=123")
	webJSON := mustWriteSessionFile(t, filepath.Join(stateRootDir(), "web.json"), `{"token":"secret"}`)
	sshKey := mustWriteSessionFile(t, filepath.Join(homeDir, ".ssh", "id_rsa"), "PRIVATE KEY")

	toolPaths := []string{safeFile, dotEnv, webJSON, sshKey}

	// Symlink or Windows NTFS Junction pointing to sensitive target
	if runtime.GOOS == "windows" {
		juncDir := filepath.Join(workDir, "junc_state")
		cmd := exec.Command("cmd", "/c", "mklink", "/J", juncDir, stateRootDir())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
		}
		toolPaths = append(toolPaths, filepath.Join(juncDir, "web.json"))
	} else {
		linkEnv := filepath.Join(workDir, "disguised.txt")
		if err := os.Symlink(dotEnv, linkEnv); err != nil {
			t.Fatalf("symlink failed: %v", err)
		}
		toolPaths = append(toolPaths, linkEnv)
	}

	items := []AgyChatItem{{
		Seq:   10,
		ID:    "t10",
		Role:  "tool",
		Tools: []AgyChatTool{{Name: "read_file", FilePaths: toolPaths}},
	}}
	mgr := newAgyManager()

	allResp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 10}, sessionFilesQueryParams{
		ConversationID: "conv-04",
		Cwd:            workDir,
		Scope:          sessionFilesScopeAll,
	})
	if allResp.Total != 1 || allResp.Counts.All != 1 || len(allResp.Items) != 1 || allResp.Items[0].Name != "readme.md" {
		t.Fatalf("SIDE-CHANNEL VIOLATION: sensitive files leaked into items/counts/total: %+v", allResp)
	}

	for _, probe := range []string{".env", "web.json", "id_rsa", "disguised"} {
		qResp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 10}, sessionFilesQueryParams{
			ConversationID: "conv-04",
			Cwd:            workDir,
			Scope:          sessionFilesScopeAll,
			Query:          probe,
		})
		if qResp.Total != 0 || qResp.Counts.All != 0 || len(qResp.Items) != 0 {
			t.Fatalf("SIDE-CHANNEL VIOLATION: query %q leaked blocked file: %+v", probe, qResp)
		}
	}

	// Companion scope=clean assertions: write_file readme.md visible, sensitive files/junction/symlink remain zero side-channel.
	cleanItems := append(items, AgyChatItem{
		Seq:   11,
		ID:    "t11",
		Role:  "tool",
		Tools: []AgyChatTool{{Name: "write_file", FilePaths: toolPaths}},
	})
	cleanResp := mgr.querySessionFiles(cachedTranscript{items: cleanItems, lastSeq: 11}, sessionFilesQueryParams{
		ConversationID: "conv-04-clean",
		Cwd:            workDir,
	})
	if cleanResp.Total != 1 || cleanResp.Counts.All != 1 || len(cleanResp.Items) != 1 || cleanResp.Items[0].Name != "readme.md" {
		t.Fatalf("SIDE-CHANNEL VIOLATION (scope=clean): expected only readme.md, got %+v", cleanResp)
	}
	for _, probe := range []string{".env", "web.json", "id_rsa", "disguised"} {
		qResp := mgr.querySessionFiles(cachedTranscript{items: cleanItems, lastSeq: 11}, sessionFilesQueryParams{
			ConversationID: "conv-04-clean",
			Cwd:            workDir,
			Query:          probe,
		})
		if qResp.Total != 0 || qResp.Counts.All != 0 || len(qResp.Items) != 0 {
			t.Fatalf("SIDE-CHANNEL VIOLATION (scope=clean): query %q leaked blocked file: %+v", probe, qResp)
		}
	}
}

// 5 & 6. RelayTransportWeb workspace sandbox + display_path scrubbing + cache MUST NOT mix security contexts.
func TestSessionFiles_05_06_WebGatewaySandboxAndNoCrossContextCacheLeak(t *testing.T) {
	workDir, uploadsDir := setupSessionFilesTestEnv(t)
	outsideDir := filepath.Join(t.TempDir(), "secret_other_repo")

	insideFile := mustWriteSessionFile(t, filepath.Join(workDir, "server", "agy_chat.go"), "package main")
	insideDoc := mustWriteSessionFile(t, filepath.Join(workDir, "server", "guide.md"), "# guide")
	uploadFile := mustWriteSessionFile(t, filepath.Join(uploadsDir, "pic.png"), "png")
	outsideExisting := mustWriteSessionFile(t, filepath.Join(outsideDir, "payroll.xlsx"), "secret")
	outsideDeleted := filepath.Join(outsideDir, "deleted_secret.md") // does not exist

	items := []AgyChatItem{
		{
			Seq:   5,
			ID:    "m5",
			Role:  "tool",
			Tools: []AgyChatTool{{Name: "read_file", FilePaths: []string{insideFile, uploadFile, outsideExisting, outsideDeleted}}},
		},
		{
			Seq:   6,
			ID:    "m6",
			Role:  "tool",
			Tools: []AgyChatTool{{Name: "write_file", FilePaths: []string{insideDoc}}},
		},
	}
	ct := cachedTranscript{items: items, lastSeq: 6, size: 123, modNano: 456}
	mgr := newAgyManager()

	// Step A: Local caller (scope=all) warms L1 raw index cache -> sees all 5 files (outsideDeleted with exists=false).
	localResp := mgr.querySessionFiles(ct, sessionFilesQueryParams{
		ConversationID: "conv-05",
		Cwd:            workDir,
		Scope:          sessionFilesScopeAll,
		IsWebGateway:   false,
	})
	if localResp.Total != 5 {
		t.Fatalf("local caller (scope=all) expected 5 items (including deleted local history), got %d: %+v", localResp.Total, localResp.Items)
	}

	// Step B: Immediately query SAME conversation via RelayTransportWeb (hitting same L1 cache!),
	// even attempting Scope=all -> MUST enforce Web sandbox AND lock scope=clean (guide.md + uploads/pic.png only).
	webRoots := expandPathWithSymlinks([]string{workDir})
	webResp := mgr.querySessionFiles(ct, sessionFilesQueryParams{
		ConversationID:  "conv-05",
		Cwd:             workDir,
		Scope:           sessionFilesScopeAll,
		IsWebGateway:    true,
		WebAllowedRoots: webRoots,
	})
	if webResp.Total != 2 || webResp.Counts.All != 2 || len(webResp.Items) != 2 {
		t.Fatalf("WEB SANDBOX / CACHE ISOLATION VIOLATION: expected 2 allowed clean files (guide.md & pic.png), got %+v", webResp)
	}
	for _, it := range webResp.Items {
		if it.Name == "payroll.xlsx" || it.Name == "deleted_secret.md" || it.Name == "agy_chat.go" {
			t.Fatalf("disallowed or pure-read noise file leaked to RelayTransportWeb: %+v", it)
		}
		if strings.Contains(strings.ToLower(it.DisplayPath), "home") || filepath.IsAbs(it.DisplayPath) {
			t.Fatalf("RelayTransportWeb display_path leaked host absolute path: %q", it.DisplayPath)
		}
	}
	// Companion local scope=clean on SAME L1 cache must also isolate properly (keeps guide.md & pic.png; drops read-only agy_chat.go, payroll.xlsx, deleted_secret.md).
	localCleanResp := mgr.querySessionFiles(ct, sessionFilesQueryParams{
		ConversationID: "conv-05",
		Cwd:            workDir,
		IsWebGateway:   false,
	})
	if localCleanResp.Total != 2 || localCleanResp.Counts.All != 2 {
		t.Fatalf("local scope=clean expected 2 items (guide.md & pic.png), got %+v", localCleanResp)
	}
	// Querying outside file name under RelayTransportWeb must return total=0
	probeResp := mgr.querySessionFiles(ct, sessionFilesQueryParams{
		ConversationID:  "conv-05",
		Cwd:             workDir,
		IsWebGateway:    true,
		WebAllowedRoots: webRoots,
		Query:           "payroll",
	})
	if probeResp.Total != 0 || probeResp.Counts.All != 0 {
		t.Fatalf("RelayTransportWeb search leaked outside file: %+v", probeResp)
	}
}

// 7. Single-pass os.Lstat across the entire pipeline: 200 unique files referenced 3x each (600 raw refs)
// invoke statFn EXACTLY 200 times (zero duplicate Step-6 stat, zero repeated stat for duplicate refs).
func TestSessionFiles_07_DeferredLstatPerformanceCap(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	var paths []string
	for i := 0; i < 200; i++ {
		p := mustWriteSessionFile(t, filepath.Join(workDir, fmt.Sprintf("file_%03d.go", i)), "package p")
		paths = append(paths, p)
	}
	items := []AgyChatItem{
		{Seq: 1, ID: "m1", Role: "tool", Tools: []AgyChatTool{{Name: "read_file", FilePaths: paths}}},
		{Seq: 2, ID: "m2", Role: "tool", Tools: []AgyChatTool{{Name: "edit_file", FilePaths: paths}}},
		{Seq: 3, ID: "m3", Role: "tool", Tools: []AgyChatTool{{Name: "read_file", FilePaths: paths}}},
	}

	var statCalls atomic.Int32
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 3}, sessionFilesQueryParams{
		ConversationID: "conv-07",
		Cwd:            workDir,
		Scope:          sessionFilesScopeAll,
		Offset:         0,
		Limit:          20,
		StatFn: func(p string) (os.FileInfo, error) {
			statCalls.Add(1)
			return os.Lstat(p)
		},
	})
	if resp.Total != 200 || len(resp.Items) != 20 || !resp.HasMore {
		t.Fatalf("unexpected paging response: total=%d len=%d hasMore=%v", resp.Total, len(resp.Items), resp.HasMore)
	}
	if resp.Items[0].SizeBytes != int64(len("package p")) || resp.Items[0].MtimeMs <= 0 {
		t.Fatalf("expected SizeBytes & MtimeMs populated from single-pass Step 2 Lstat, got %+v", resp.Items[0])
	}
	if n := statCalls.Load(); n != 200 {
		t.Fatalf("DUPLICATE LSTAT VIOLATION: expected exactly 200 single-pass statFn calls across 600 refs (zero duplicate Step-6 stat), got %d", n)
	}

	// Companion scope=clean assertion: 100 written .md + 100 read-only .go (600 raw refs) ->
	// clean view returns Total=100 while still invoking statFn EXACTLY 200 times (zero extra Lstat).
	var cleanMDPaths, cleanGoPaths []string
	for i := 0; i < 100; i++ {
		cleanMDPaths = append(cleanMDPaths, mustWriteSessionFile(t, filepath.Join(workDir, fmt.Sprintf("doc_%03d.md", i)), "# doc"))
		cleanGoPaths = append(cleanGoPaths, mustWriteSessionFile(t, filepath.Join(workDir, fmt.Sprintf("src_%03d.go", i)), "package s"))
	}
	cleanItems := []AgyChatItem{
		{Seq: 1, ID: "cm1", Role: "tool", Tools: []AgyChatTool{{Name: "write_file", FilePaths: cleanMDPaths}, {Name: "read_file", FilePaths: cleanGoPaths}}},
		{Seq: 2, ID: "cm2", Role: "tool", Tools: []AgyChatTool{{Name: "read_file", FilePaths: cleanMDPaths}, {Name: "read_file", FilePaths: cleanGoPaths}}},
		{Seq: 3, ID: "cm3", Role: "tool", Tools: []AgyChatTool{{Name: "read_file", FilePaths: cleanMDPaths}, {Name: "read_file", FilePaths: cleanGoPaths}}},
	}
	var cleanStatCalls atomic.Int32
	cleanResp := mgr.querySessionFiles(cachedTranscript{items: cleanItems, lastSeq: 3}, sessionFilesQueryParams{
		ConversationID: "conv-07-clean",
		Cwd:            workDir,
		Offset:         0,
		Limit:          20,
		StatFn: func(p string) (os.FileInfo, error) {
			cleanStatCalls.Add(1)
			return os.Lstat(p)
		},
	})
	if cleanResp.Total != 100 || cleanResp.Counts.All != 100 || cleanResp.Counts.Doc != 100 || cleanResp.Counts.Code != 0 || len(cleanResp.Items) != 20 || !cleanResp.HasMore {
		t.Fatalf("unexpected scope=clean paging/counts response: %+v", cleanResp)
	}
	if n := cleanStatCalls.Load(); n != 200 {
		t.Fatalf("DUPLICATE LSTAT VIOLATION (scope=clean): expected exactly 200 statFn calls, got %d", n)
	}
}

// 8. Same-path deduplication preserves latest_seq, occurrence_count, and recent_seqs (<=5 descending).
func TestSessionFiles_08_SamePathDedupAndRecentSeqs(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	f := mustWriteSessionFile(t, filepath.Join(workDir, "main.go"), "package main")

	seqs := []int{10, 50, 120}
	var items []AgyChatItem
	for _, s := range seqs {
		items = append(items, AgyChatItem{
			Seq:       s,
			ID:        fmt.Sprintf("msg-%d", s),
			Role:      "tool",
			CreatedAt: fmt.Sprintf("2027-01-01T10:%02d:00Z", s%60),
			Tools:     []AgyChatTool{{Name: "edit_file", FilePaths: []string{f}}},
		})
	}
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 120}, sessionFilesQueryParams{
		ConversationID: "conv-08",
		Cwd:            workDir,
		Scope:          sessionFilesScopeAll,
	})
	if resp.Total != 1 || len(resp.Items) != 1 {
		t.Fatalf("expected 1 deduplicated item, got %+v", resp)
	}
	got := resp.Items[0]
	if got.LatestSeq != 120 || got.OccurrenceCount != 3 {
		t.Fatalf("expected latest_seq=120 occurrence_count=3, got %+v", got)
	}
	wantSeqs := []int{120, 50, 10}
	if len(got.RecentSeqs) != len(wantSeqs) {
		t.Fatalf("expected recent_seqs=%v, got %v", wantSeqs, got.RecentSeqs)
	}
	for i := range wantSeqs {
		if got.RecentSeqs[i] != wantSeqs[i] {
			t.Fatalf("expected recent_seqs=%v, got %v", wantSeqs, got.RecentSeqs)
		}
	}
}

// 9. Category classification (.md/.mdx -> doc) and counts sync with q.
func TestSessionFiles_09_CategoriesAndQuerySyncedCounts(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	files := []string{
		mustWriteSessionFile(t, filepath.Join(workDir, "arch_notes.md"), "# md"),
		mustWriteSessionFile(t, filepath.Join(workDir, "arch_guide.mdx"), "# mdx"),
		mustWriteSessionFile(t, filepath.Join(workDir, "arch_diagram.png"), "png"),
		mustWriteSessionFile(t, filepath.Join(workDir, "arch_engine.go"), "package p"),
		mustWriteSessionFile(t, filepath.Join(workDir, "arch_build.apk"), "apk"),
		mustWriteSessionFile(t, filepath.Join(workDir, "unrelated.txt"), "txt"),
	}
	items := []AgyChatItem{{
		Seq:   1,
		ID:    "m1",
		Role:  "tool",
		Tools: []AgyChatTool{{Name: "write_file", FilePaths: files}},
	}}
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 1}, sessionFilesQueryParams{
		ConversationID: "conv-09",
		Cwd:            workDir,
		Scope:          sessionFilesScopeAll,
		Category:       "doc",
		Query:          "arch",
	})
	if resp.Counts.All != 5 || resp.Counts.Doc != 2 || resp.Counts.Image != 1 || resp.Counts.Code != 1 || resp.Counts.Other != 1 {
		t.Fatalf("unexpected query-synced counts: %+v", resp.Counts)
	}
	if resp.Total != 2 || len(resp.Items) != 2 {
		t.Fatalf("expected 2 doc items matching 'arch', got total=%d items=%+v", resp.Total, resp.Items)
	}
	for _, it := range resp.Items {
		if it.Category != "doc" || !it.Previewable {
			t.Fatalf("expected .md/.mdx to be category=doc previewable=true, got %+v", it)
		}
	}
}

// 10. Full-history extension + fuzzy subsequence + multi-token AND search across unloaded items.
func TestSessionFiles_10_FullHistoryExtensionAndFuzzySearch(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	var items []AgyChatItem
	// Older target files (seq 5 and seq 6 — far beyond first page limit=10 of 100 items!)
	targetVBI := mustWriteSessionFile(t, filepath.Join(workDir, "voice_barge_in_arch.md"), "# vbi")
	targetPDF := mustWriteSessionFile(t, filepath.Join(workDir, "quarterly_report.pdf"), "%PDF")
	sparseNoise := mustWriteSessionFile(t, filepath.Join(workDir, "v1_aaaa_bbbb_cccc_dddd_index.txt"), "noise")

	items = append(items,
		AgyChatItem{Seq: 4, ID: "m4", Role: "tool", Tools: []AgyChatTool{{Name: "read_file", FilePaths: []string{sparseNoise}}}},
		AgyChatItem{Seq: 5, ID: "m5", Role: "tool", Tools: []AgyChatTool{{Name: "write_file", FilePaths: []string{targetVBI}}}},
		AgyChatItem{Seq: 6, ID: "m6", Role: "tool", Tools: []AgyChatTool{{Name: "read_file", FilePaths: []string{targetPDF}}}},
	)
	for i := 7; i <= 103; i++ {
		p := mustWriteSessionFile(t, filepath.Join(workDir, fmt.Sprintf("zz_filler_%03d.go", i)), "package f")
		items = append(items, AgyChatItem{
			Seq:   i,
			ID:    fmt.Sprintf("m%d", i),
			Role:  "tool",
			Tools: []AgyChatTool{{Name: "read_file", FilePaths: []string{p}}},
		})
	}
	ct := cachedTranscript{items: items, lastSeq: 103}
	mgr := newAgyManager()

	// Unfiltered page 1 (limit=10) only contains newest filler files, NOT seq 5 or 6.
	page1 := mgr.querySessionFiles(ct, sessionFilesQueryParams{ConversationID: "conv-10", Cwd: workDir, Scope: sessionFilesScopeAll, Limit: 10})
	if page1.Total != 100 || len(page1.Items) != 10 || !page1.HasMore {
		t.Fatalf("unexpected page 1: total=%d len=%d hasMore=%v", page1.Total, len(page1.Items), page1.HasMore)
	}

	// Search ".md" hits seq 5
	rMD := mgr.querySessionFiles(ct, sessionFilesQueryParams{ConversationID: "conv-10", Cwd: workDir, Scope: sessionFilesScopeAll, Query: ".md", Limit: 10})
	if rMD.Total != 1 || rMD.Items[0].Name != "voice_barge_in_arch.md" {
		t.Fatalf("search '.md' failed: %+v", rMD)
	}
	// Search dotless "pdf" hits seq 6
	rPDF := mgr.querySessionFiles(ct, sessionFilesQueryParams{ConversationID: "conv-10", Cwd: workDir, Scope: sessionFilesScopeAll, Query: "pdf", Limit: 10})
	if rPDF.Total != 1 || rPDF.Items[0].Name != "quarterly_report.pdf" {
		t.Fatalf("search 'pdf' failed: %+v", rPDF)
	}
	// Compact fuzzy "vbi" hits voice_barge_in_arch.md and MUST NOT match sparseNoise
	rVBI := mgr.querySessionFiles(ct, sessionFilesQueryParams{ConversationID: "conv-10", Cwd: workDir, Scope: sessionFilesScopeAll, Query: "vbi", Limit: 10})
	if rVBI.Total != 1 || rVBI.Items[0].Name != "voice_barge_in_arch.md" {
		t.Fatalf("fuzzy search 'vbi' failed or matched sparse noise: %+v", rVBI)
	}
	// Multi-token AND "voice .md"
	rMulti := mgr.querySessionFiles(ct, sessionFilesQueryParams{ConversationID: "conv-10", Cwd: workDir, Scope: sessionFilesScopeAll, Query: "voice .md", Limit: 10})
	if rMulti.Total != 1 || rMulti.Items[0].Name != "voice_barge_in_arch.md" {
		t.Fatalf("multi-token search 'voice .md' failed: %+v", rMulti)
	}
}

// 11. around_seq centered window jumps past 300-item limit cleanly.
func TestSessionFiles_11_AroundSeqCenteredWindowOver300Items(t *testing.T) {
	all := make([]AgyChatItem, 600)
	for i := 0; i < 600; i++ {
		all[i] = AgyChatItem{Seq: i + 1, ID: fmt.Sprintf("m-%d", i+1), Role: "assistant", Content: "msg"}
	}

	window, mode, anchor, hasOlder, hasNewer := sliceChatItemsAroundSeq(all, 80, 40)
	if mode != "around_seq" || anchor != 80 || !hasOlder || !hasNewer {
		t.Fatalf("unexpected around_seq metadata: mode=%q anchor=%d older=%v newer=%v", mode, anchor, hasOlder, hasNewer)
	}
	if len(window) != 40 {
		t.Fatalf("expected 40 items in centered window, got %d", len(window))
	}
	// idx=79, beforeCount=15 -> start=64 (seq 65), end=104 (seq 104)
	if window[0].Seq != 65 || window[len(window)-1].Seq != 104 {
		t.Fatalf("expected seq range [65..104], got [%d..%d]", window[0].Seq, window[len(window)-1].Seq)
	}

	// Near tail: hasMoreNewer == false, window_mode == "tail"
	tailWin, tailMode, tailAnchor, tailOlder, tailNewer := sliceChatItemsAroundSeq(all, 595, 40)
	if tailMode != "tail" || tailAnchor != 595 || !tailOlder || tailNewer || len(tailWin) != 40 || tailWin[len(tailWin)-1].Seq != 600 {
		t.Fatalf("unexpected near-tail around_seq result: mode=%q anchor=%d older=%v newer=%v len=%d last=%d",
			tailMode, tailAnchor, tailOlder, tailNewer, len(tailWin), tailWin[len(tailWin)-1].Seq)
	}
}

// 12. Directories and UNC paths are silently dropped with zero errors.
func TestSessionFiles_12_DirectoriesAndUNCSilentlyDropped(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	subDir := filepath.Join(workDir, "subdir")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatalf("mkdir subdir: %v", err)
	}
	okFile := mustWriteSessionFile(t, filepath.Join(workDir, "ok.txt"), "hello")

	items := []AgyChatItem{{
		Seq:  1,
		ID:   "m1",
		Role: "tool",
		Tools: []AgyChatTool{{
			Name: "read_file",
			FilePaths: []string{
				subDir,
				subDir + string(os.PathSeparator),
				`\\evil-server\share\leak.txt`,
				"file://evil-server/share/leak.txt",
				okFile,
			},
		}},
	}}
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 1}, sessionFilesQueryParams{
		ConversationID: "conv-12",
		Cwd:            workDir,
		Scope:          sessionFilesScopeAll,
	})
	if !resp.OK || resp.Total != 1 || resp.Counts.All != 1 || len(resp.Items) != 1 || resp.Items[0].Name != "ok.txt" {
		t.Fatalf("expected only ok.txt after dropping dirs & UNC, got %+v", resp)
	}
}

// 13. HTTP end-to-end integration test for GET /api/agy/session-files and GET /api/agy/chat?around_seq=80.
func TestSessionFiles_13_HTTPEndpointAndAroundSeqIntegration(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	convID := "11111111-2222-3333-4444-555555555555"
	docFile := mustWriteSessionFile(t, filepath.Join(workDir, "design_v2.md"), "# design")
	secretFile := mustWriteSessionFile(t, filepath.Join(workDir, ".env"), "SECRET=1")

	// Write a 400-message agy transcript so we can exercise both /api/agy/session-files and /api/agy/chat?around_seq=80
	brainDir := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(brainDir, 0o700); err != nil {
		t.Fatalf("mkdir brainDir: %v", err)
	}
	var sb strings.Builder
	for i := 1; i <= 400; i++ {
		if i == 80 {
			rec, _ := json.Marshal(map[string]any{
				"step_index": i,
				"type":       "PLANNER_RESPONSE",
				"status":     "DONE",
				"created_at": time.Now().UTC().Format(time.RFC3339),
				"tool_calls": []map[string]any{{
					"name": "write_file",
					"args": map[string]any{
						"Path":    docFile,
						"Content": strings.Repeat("x", 4096),
					},
				}, {
					"name": "read_file",
					"args": map[string]any{"Path": secretFile},
				}},
			})
			sb.Write(rec)
			sb.WriteByte('\n')
			continue
		}
		rec, _ := json.Marshal(map[string]any{
			"step_index": i,
			"type":       "USER_INPUT",
			"source":     "USER_EXPLICIT",
			"content":    fmt.Sprintf("msg %d", i),
			"created_at": time.Now().UTC().Format(time.RFC3339),
		})
		sb.Write(rec)
		sb.WriteByte('\n')
	}
	mustWriteSessionFile(t, filepath.Join(brainDir, "transcript.jsonl"), sb.String())

	mux := http.NewServeMux()
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool { return true }
	_ = registerAgyChatRoutes(rootCtx, mux, checkAuth, func(uint32) string { return "" })

	// 1. GET /api/agy/session-files
	req := httptest.NewRequest(http.MethodGet, "/api/agy/session-files?conversation_id="+convID+"&q=.md", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/agy/session-files failed: %d %s", rec.Code, rec.Body.String())
	}
	var sfResp SessionFilesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &sfResp); err != nil {
		t.Fatalf("decode session-files: %v", err)
	}
	if !sfResp.OK || sfResp.Total != 1 || len(sfResp.Items) != 1 || sfResp.Items[0].Name != "design_v2.md" || sfResp.Items[0].LatestSeq != 80 {
		t.Fatalf("unexpected HTTP session-files response: %+v", sfResp)
	}

	// 2. GET /api/agy/chat?around_seq=80&limit=40
	chatReq := httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+convID+"&around_seq=80&limit=40", nil)
	chatRec := httptest.NewRecorder()
	mux.ServeHTTP(chatRec, chatReq)
	if chatRec.Code != http.StatusOK {
		t.Fatalf("GET /api/agy/chat?around_seq=80 failed: %d %s", chatRec.Code, chatRec.Body.String())
	}
	var chatResp struct {
		WindowMode   string        `json:"window_mode"`
		AnchorSeq    int           `json:"anchor_seq"`
		HasMoreOlder bool          `json:"has_more_older"`
		HasMoreNewer bool          `json:"has_more_newer"`
		HasMore      bool          `json:"has_more"`
		Items        []AgyChatItem `json:"items"`
	}
	if err := json.Unmarshal(chatRec.Body.Bytes(), &chatResp); err != nil {
		t.Fatalf("decode chat around_seq: %v", err)
	}
	if chatResp.WindowMode != "around_seq" || chatResp.AnchorSeq != 80 || !chatResp.HasMoreOlder || !chatResp.HasMoreNewer || !chatResp.HasMore || len(chatResp.Items) != 40 {
		t.Fatalf("unexpected around_seq HTTP response: mode=%q anchor=%d older=%v newer=%v hasMore=%v len=%d",
			chatResp.WindowMode, chatResp.AnchorSeq, chatResp.HasMoreOlder, chatResp.HasMoreNewer, chatResp.HasMore, len(chatResp.Items))
	}
	// Verify before_seq > around_seq priority
	beforeReq := httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+convID+"&before_seq=100&around_seq=80&limit=10", nil)
	beforeRec := httptest.NewRecorder()
	mux.ServeHTTP(beforeRec, beforeReq)
	if beforeRec.Code != http.StatusOK {
		t.Fatalf("GET /api/agy/chat with before_seq+around_seq failed: %d", beforeRec.Code)
	}
	var beforeResp struct {
		Type       string `json:"type"`
		WindowMode string `json:"window_mode"`
	}
	_ = json.Unmarshal(beforeRec.Body.Bytes(), &beforeResp)
	if beforeResp.Type != "page" || beforeResp.WindowMode != "" {
		t.Fatalf("expected before_seq to take priority over around_seq, got %+v", beforeResp)
	}
	// Verify P1-3: negative before_seq does not swallow around_seq, and limit=0 / limit=300 clamp to 40 / 200.
	negBeforeReq := httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+convID+"&before_seq=-1&around_seq=80&limit=0", nil)
	negBeforeRec := httptest.NewRecorder()
	mux.ServeHTTP(negBeforeRec, negBeforeReq)
	var negBeforeResp struct {
		WindowMode string        `json:"window_mode"`
		AnchorSeq  int           `json:"anchor_seq"`
		Items      []AgyChatItem `json:"items"`
	}
	_ = json.Unmarshal(negBeforeRec.Body.Bytes(), &negBeforeResp)
	if negBeforeResp.WindowMode != "around_seq" || negBeforeResp.AnchorSeq != 80 || len(negBeforeResp.Items) != 40 {
		t.Fatalf("P1-3 VIOLATION: before_seq=-1&around_seq=80&limit=0 expected around_seq len=40, got %+v", negBeforeResp)
	}
	overLimReq := httptest.NewRequest(http.MethodGet, "/api/agy/chat?conversation_id="+convID+"&around_seq=80&limit=300", nil)
	overLimRec := httptest.NewRecorder()
	mux.ServeHTTP(overLimRec, overLimReq)
	var overLimResp struct {
		Items []AgyChatItem `json:"items"`
	}
	_ = json.Unmarshal(overLimRec.Body.Bytes(), &overLimResp)
	if len(overLimResp.Items) != 200 {
		t.Fatalf("P1-3 VIOLATION: around_seq=80&limit=300 expected clamped len=200, got %d", len(overLimResp.Items))
	}
}

// 14. Red-team regressions: P0 dir side-channel & paging, P1-1 double-JSON Agy args,
// P1-2 Chinese punctuation / '#' filenames / Markdown angle-bracket spaces, P2-3 URL-embedded file:///.
func TestSessionFiles_14_RedTeamFixesRegressions(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)

	// P0: Directory side-channel + pagination drift test
	secretSubdir := filepath.Join(workDir, "secret_subdir")
	if err := os.MkdirAll(secretSubdir, 0o700); err != nil {
		t.Fatalf("mkdir secret_subdir: %v", err)
	}
	f1 := mustWriteSessionFile(t, filepath.Join(workDir, "f1.go"), "package a")
	f2 := mustWriteSessionFile(t, filepath.Join(workDir, "f2.go"), "package a")
	f3 := mustWriteSessionFile(t, filepath.Join(workDir, "f3.go"), "package a")
	itemsP0 := []AgyChatItem{
		{Seq: 4, ID: "m4", Role: "tool", Tools: []AgyChatTool{{Name: "read_file", FilePaths: []string{secretSubdir}}}},
		{Seq: 3, ID: "m3", Role: "tool", Tools: []AgyChatTool{{Name: "read_file", FilePaths: []string{f3}}}},
		{Seq: 2, ID: "m2", Role: "tool", Tools: []AgyChatTool{{Name: "read_file", FilePaths: []string{f2}}}},
		{Seq: 1, ID: "m1", Role: "tool", Tools: []AgyChatTool{{Name: "read_file", FilePaths: []string{f1}}}},
	}
	mgr := newAgyManager()
	webRoots := expandPathWithSymlinks([]string{workDir})
	// Probe directory with offset=1&limit=1 under RelayTransportWeb -> MUST return counts.all=0, total=0!
	dirProbe := mgr.querySessionFiles(cachedTranscript{items: itemsP0, lastSeq: 4}, sessionFilesQueryParams{
		ConversationID:  "conv-p0",
		Cwd:             workDir,
		IsWebGateway:    true,
		WebAllowedRoots: webRoots,
		Query:           "secret_subdir",
		Offset:          1,
		Limit:           1,
	})
	if dirProbe.Counts.All != 0 || dirProbe.Total != 0 || len(dirProbe.Items) != 0 {
		t.Fatalf("P0 SIDE-CHANNEL VIOLATION: directory leaked via offset probe: %+v", dirProbe)
	}
	// P0 order check: outside-workspace directory under RelayTransportWeb MUST return 403 (NEVER 400 directory oracle!)
	outsideDir := filepath.Join(t.TempDir(), "outside_dir_oracle")
	if err := os.MkdirAll(outsideDir, 0o700); err != nil {
		t.Fatalf("mkdir outsideDir: %v", err)
	}
	if acc := checkSessionFileAccess(outsideDir, true, webRoots); acc.Allowed || acc.StatusCode != http.StatusForbidden {
		t.Fatalf("P0 DIRECTORY ORACLE VIOLATION: outside-workspace dir under RelayTransportWeb must return 403, got %+v", acc)
	}
	// P0-1 existence oracle check: outside-workspace NON-EXISTENT file under RelayTransportWeb MUST return 403 (NEVER 404!)
	outsideMissing := filepath.Join(outsideDir, "does_not_exist.txt")
	if acc := checkSessionFileAccess(outsideMissing, true, webRoots); acc.Allowed || acc.StatusCode != http.StatusForbidden {
		t.Fatalf("P0-1 EXISTENCE ORACLE VIOLATION: outside-workspace nonexistent path under RelayTransportWeb must return 403, got %+v", acc)
	}
	// Inside-workspace regular nonexistent path under RelayTransportWeb returns 404
	insideMissing := filepath.Join(workDir, "does_not_exist_inside.txt")
	if acc := checkSessionFileAccess(insideMissing, true, webRoots); acc.Allowed || acc.StatusCode != http.StatusNotFound {
		t.Fatalf("expected inside-workspace nonexistent regular path to return 404, got %+v", acc)
	}
	// Inside-workspace directory returns 400
	if acc := checkSessionFileAccess(secretSubdir, true, webRoots); acc.Allowed || acc.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected inside-workspace dir to return 400, got %+v", acc)
	}
	// Pagination with leading Dir0 dropped in Step 2 -> page1=[f3, f2] (has_more=true), page2=[f1] (has_more=false), zero duplicates!
	p1 := mgr.querySessionFiles(cachedTranscript{items: itemsP0, lastSeq: 4}, sessionFilesQueryParams{
		ConversationID: "conv-p0", Cwd: workDir, Scope: sessionFilesScopeAll, Offset: 0, Limit: 2,
	})
	p2 := mgr.querySessionFiles(cachedTranscript{items: itemsP0, lastSeq: 4}, sessionFilesQueryParams{
		ConversationID: "conv-p0", Cwd: workDir, Scope: sessionFilesScopeAll, Offset: 2, Limit: 2,
	})
	if p1.Total != 3 || !p1.HasMore || len(p1.Items) != 2 || p1.Items[0].Name != "f3.go" || p1.Items[1].Name != "f2.go" {
		t.Fatalf("P0 PAGING VIOLATION page1: %+v", p1)
	}
	if p2.Total != 3 || p2.HasMore || len(p2.Items) != 1 || p2.Items[0].Name != "f1.go" {
		t.Fatalf("P0 PAGING VIOLATION page2 (duplicate or bad has_more): %+v", p2)
	}

	// P1-1: Double-JSON-encoded Agy tool args (Path with \uXXXX + call_mcp_tool Arguments + JSON array Paths)
	cnDoc := mustWriteSessionFile(t, filepath.Join(workDir, "文档.md"), "# cn")
	mcpOut := mustWriteSessionFile(t, filepath.Join(workDir, "mcp_nested.png"), "png")
	arrF := mustWriteSessionFile(t, filepath.Join(workDir, "arr_item.go"), "package a")
	doubleEncodedPath, _ := json.Marshal(cnDoc)
	innerMCP, _ := json.Marshal(map[string]any{"OutputPath": mcpOut})
	doubleEncodedMCP, _ := json.Marshal(string(innerMCP))
	arrJSON, _ := json.Marshal([]string{arrF})
	doubleEncodedArr, _ := json.Marshal(string(arrJSON))

	t1 := summarizeToolCall(rawAgyToolReq{Name: "write_file", Args: map[string]any{"Path": string(doubleEncodedPath)}})
	t2 := summarizeToolCall(rawAgyToolReq{Name: "call_mcp_tool", Args: map[string]any{"ServerName": "mg", "ToolName": "exp", "Arguments": string(doubleEncodedMCP)}})
	t3 := summarizeToolCall(rawAgyToolReq{Name: "read_file", Args: map[string]any{"Paths": string(doubleEncodedArr)}})
	if len(t1.FilePaths) != 1 || t1.FilePaths[0] != cnDoc {
		t.Fatalf("P1-1 VIOLATION double-encoded Path: got %+v want %q", t1.FilePaths, cnDoc)
	}
	if len(t2.FilePaths) != 1 || t2.FilePaths[0] != mcpOut {
		t.Fatalf("P1-1 VIOLATION double-encoded call_mcp_tool Arguments: got %+v want %q", t2.FilePaths, mcpOut)
	}
	if len(t3.FilePaths) != 1 || t3.FilePaths[0] != arrF {
		t.Fatalf("P1-1 VIOLATION double-encoded Paths JSON array: got %+v want %q", t3.FilePaths, arrF)
	}

	// P1-2 & P2-3: Chinese punctuation, '#' in filename, Markdown <...> spaces, and URL-embedded file:///
	hashFile := mustWriteSessionFile(t, filepath.Join(workDir, "C#", "issue#42.md"), "# issue 42")
	spaceFile := mustWriteSessionFile(t, filepath.Join(workDir, "My Docs", "space spec.md"), "# space")
	aFile := mustWriteSessionFile(t, filepath.Join(workDir, "alpha.go"), "package a")
	bFile := mustWriteSessionFile(t, filepath.Join(workDir, "beta.md"), "# b")

	content := fmt.Sprintf(
		"修改了 %s，请评审！见 %s、%s（草稿），以及 [设计稿](<%s>) 和 %s#L10-L20；忽略 https://example.com/file:///tmp/evil.txt",
		aFile, aFile, bFile, filepath.ToSlash(spaceFile), hashFile,
	)
	respP12 := mgr.querySessionFiles(cachedTranscript{
		items:   []AgyChatItem{{Seq: 1, ID: "c1", Role: "assistant", Content: content}},
		lastSeq: 1,
	}, sessionFilesQueryParams{
		ConversationID: "conv-p12",
		Cwd:            workDir,
		Scope:          sessionFilesScopeAll,
	})
	gotNames := make(map[string]bool)
	for _, it := range respP12.Items {
		gotNames[it.Name] = true
	}
	for _, want := range []string{"alpha.go", "beta.md", "space spec.md", "issue#42.md"} {
		if !gotNames[want] {
			t.Fatalf("P1-2 VIOLATION: missing %q from extracted items: %+v", want, respP12.Items)
		}
	}
	if gotNames["evil.txt"] {
		t.Fatalf("P2-3 VIOLATION: URL-embedded file:/// was falsely extracted: %+v", respP12.Items)
	}

	// Cross-platform POSIX extraction check (runs on Windows too): verify #L10-L20 and :10-20 suffixes
	// are stripped BEFORE hasValidControlledPosixExt checks the file extension.
	posixCands := extractContentFileCandidates("见 /tmp/work/C#/issue#42.md#L10-L20 和 /home/alice/spec.md:10-20。", "assistant")
	posixGot := make(map[string]bool)
	for _, c := range posixCands {
		posixGot[c.rawPath] = true
	}
	if !posixGot["/tmp/work/C#/issue#42.md"] || !posixGot["/home/alice/spec.md"] {
		t.Fatalf("POSIX line-anchor extraction failed: got %+v", posixCands)
	}
}

func sessionFileNamesSet(items []SessionFileItem) map[string]SessionFileItem {
	out := make(map[string]SessionFileItem, len(items))
	for _, it := range items {
		out[it.Name] = it
	}
	return out
}

// T1. E1 Agent IPC noise filtering (including hex alpha short codes like req_edcd_01.txt).
func TestSessionFiles_T1_AgentIPCNoiseFiltering(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	noiseNames := []string{
		"msg_req644_arch.txt",
		"ack_610.py",
		"done_501.json",
		"ping_631.txt",
		"note_req_1a2b_01.txt",
		"prog_431_1.json",
		"progress_02.txt",
		"reply_0358.txt",
		"notify_task_01.txt",
		"send_done_508.mjs",
		"req_edcd_01.txt",
		"rt_abcd1234_r1.json",
		"peer_sync.txt",
	}
	var paths []string
	for _, n := range noiseNames {
		paths = append(paths, mustWriteSessionFile(t, filepath.Join(workDir, n), "ipc"))
	}
	keepMD := mustWriteSessionFile(t, filepath.Join(workDir, "final_report.md"), "# report")
	paths = append(paths, keepMD)

	items := []AgyChatItem{
		{Seq: 1, ID: "t1", Role: "tool", Tools: []AgyChatTool{{Name: "write_file", FilePaths: paths}}},
		{Seq: 2, ID: "a1", Role: "assistant", Content: strings.Join(paths, "\n")},
	}
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 2}, sessionFilesQueryParams{
		ConversationID: "conv-t1",
		Cwd:            workDir,
	})
	got := sessionFileNamesSet(resp.Items)
	if resp.Total != 1 || len(got) != 1 {
		t.Fatalf("T1 FAILED: expected only final_report.md, got total=%d items=%+v", resp.Total, resp.Items)
	}
	if _, ok := got["final_report.md"]; !ok {
		t.Fatalf("T1 FAILED: final_report.md missing from %+v", resp.Items)
	}
}

// T2. E2 Git commit message & patch temp file filtering.
func TestSessionFiles_T2_CommitAndPatchNoiseFiltering(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	noiseNames := []string{
		"commit_rt3.txt",
		"COMMIT_EDITMSG",
		"MERGE_MSG",
		"SQUASH_MSG",
		"fix.patch",
		"changes.diff",
	}
	var paths []string
	for _, n := range noiseNames {
		paths = append(paths, mustWriteSessionFile(t, filepath.Join(workDir, n), "commit"))
	}
	keepMD := mustWriteSessionFile(t, filepath.Join(workDir, "release_notes.md"), "# release")
	paths = append(paths, keepMD)

	items := []AgyChatItem{
		{Seq: 1, ID: "t1", Role: "tool", Tools: []AgyChatTool{{Name: "write_file", FilePaths: paths}}},
		{Seq: 2, ID: "a1", Role: "assistant", Content: strings.Join(paths, "\n")},
	}
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 2}, sessionFilesQueryParams{
		ConversationID: "conv-t2",
		Cwd:            workDir,
	})
	if resp.Total != 1 || len(resp.Items) != 1 || resp.Items[0].Name != "release_notes.md" {
		t.Fatalf("T2 FAILED: expected only release_notes.md, got %+v", resp)
	}
}

// T3. Anti-overkill guardrail: non-text deliverables with E1/E2 prefixes AND user uploads (uploads/ or explicit human tags) are 100% preserved.
func TestSessionFiles_T3_AntiOverkillPrefixAndUserUploadExemption(t *testing.T) {
	workDir, uploadsDir := setupSessionFilesTestEnv(t)
	deliverables := []string{
		mustWriteSessionFile(t, filepath.Join(workDir, "commit_guidelines.md"), "# commit guide"),
		mustWriteSessionFile(t, filepath.Join(workDir, "msg_protocol_design.md"), "# protocol"),
		mustWriteSessionFile(t, filepath.Join(workDir, "progress_report.docx"), "docx"),
		mustWriteSessionFile(t, filepath.Join(workDir, "note_summary.pdf"), "%PDF"),
		mustWriteSessionFile(t, filepath.Join(workDir, "peer_review.pdf"), "%PDF"),
		mustWriteSessionFile(t, filepath.Join(workDir, "msg_export.csv"), "a,b\n1,2"),
		mustWriteSessionFile(t, filepath.Join(workDir, "commit_audit.pdf"), "%PDF"),
	}
	uploadMsgTxt := mustWriteSessionFile(t, filepath.Join(uploadsDir, "msg_sample.txt"), "user uploaded txt")
	humanLocalCommitTxt := mustWriteSessionFile(t, filepath.Join(workDir, "commit_notes.txt"), "human explicit local path")

	items := []AgyChatItem{
		{Seq: 1, ID: "t1", Role: "tool", Tools: []AgyChatTool{{Name: "write_file", FilePaths: deliverables}}},
		{Seq: 2, ID: "t2", Role: "tool", Tools: []AgyChatTool{{Name: "read_file", FilePaths: []string{uploadMsgTxt}}}},
		{Seq: 3, ID: "u1", Role: "user", Content: fmt.Sprintf("[本地路径: %s]\n请帮我整理这份提交说明", humanLocalCommitTxt)},
	}
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 3}, sessionFilesQueryParams{
		ConversationID: "conv-t3",
		Cwd:            workDir,
	})
	got := sessionFileNamesSet(resp.Items)
	want := []string{
		"commit_guidelines.md",
		"msg_protocol_design.md",
		"progress_report.docx",
		"note_summary.pdf",
		"peer_review.pdf",
		"msg_export.csv",
		"commit_audit.pdf",
		"msg_sample.txt",
		"commit_notes.txt",
	}
	if resp.Total != len(want) {
		t.Fatalf("T3 FAILED: expected %d preserved files, got %d: %+v", len(want), resp.Total, resp.Items)
	}
	for _, name := range want {
		if _, ok := got[name]; !ok {
			t.Fatalf("T3 FAILED: false-positive filtered %q; got=%+v", name, resp.Items)
		}
	}
	if got["msg_sample.txt"].SourceKind != "user_upload" || got["msg_sample.txt"].ToolName != "" {
		t.Fatalf("T3 FAILED: uploads/msg_sample.txt must have source_kind=user_upload tool_name='', got %+v", got["msg_sample.txt"])
	}
	if got["commit_notes.txt"].SourceKind != "user_upload" || got["commit_notes.txt"].ToolName != "" {
		t.Fatalf("T3 FAILED: human [本地路径: commit_notes.txt] must have source_kind=user_upload tool_name='', got %+v", got["commit_notes.txt"])
	}
}

// T4. Lossless source bitmask, compaction-resilient uploads/ classification, ToolName sync, and same-seq read+write merge.
func TestSessionFiles_T4_SourceBitmaskCompactionAndSameSeqMerge(t *testing.T) {
	workDir, uploadsDir := setupSessionFilesTestEnv(t)
	shotA := mustWriteSessionFile(t, filepath.Join(uploadsDir, "shot.jpg"), "jpg")
	shotCompacted := mustWriteSessionFile(t, filepath.Join(uploadsDir, "compacted_shot.jpg"), "jpg")
	sameSeqDoc := mustWriteSessionFile(t, filepath.Join(workDir, "same_seq_spec.md"), "# spec")

	items := []AgyChatItem{
		// Uploaded by user at seq 1, then read_file at seq 5 -> must NOT degrade to tool_read or carry ToolName.
		{Seq: 1, ID: "u1", Role: "user", Content: fmt.Sprintf("[附图路径: %s]", shotA)},
		{Seq: 5, ID: "t5", Role: "tool", Tools: []AgyChatTool{{Name: "read_file", FilePaths: []string{shotA}}}},
		// Compaction scenario: original user message truncated; only tool read_file remains for uploads/ file -> still sfUserUpload!
		{Seq: 6, ID: "t6", Role: "tool", Tools: []AgyChatTool{{Name: "read_file", FilePaths: []string{shotCompacted}}}},
		// Same seq: read_file first, write_file second -> must preserve sfToolWrite & SourceKind=tool_write & ToolName=write_file!
		{Seq: 7, ID: "t7", Role: "tool", Tools: []AgyChatTool{
			{Name: "read_file", FilePaths: []string{sameSeqDoc}},
			{Name: "write_file", FilePaths: []string{sameSeqDoc}},
		}},
	}
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 7}, sessionFilesQueryParams{
		ConversationID: "conv-t4",
		Cwd:            workDir,
	})
	got := sessionFileNamesSet(resp.Items)
	if resp.Total != 3 {
		t.Fatalf("T4 FAILED: expected 3 preserved files, got %d: %+v", resp.Total, resp.Items)
	}
	for _, imgName := range []string{"shot.jpg", "compacted_shot.jpg"} {
		it, ok := got[imgName]
		if !ok {
			t.Fatalf("T4 FAILED: missing %s in %+v", imgName, resp.Items)
		}
		if it.SourceKind != "user_upload" || it.ToolName != "" {
			t.Fatalf("T4 FAILED: %s expected source_kind=user_upload tool_name='', got %+v", imgName, it)
		}
	}
	spec, ok := got["same_seq_spec.md"]
	if !ok {
		t.Fatalf("T4 FAILED: same_seq_spec.md dropped after same-seq read+write")
	}
	if spec.SourceKind != "tool_write" || spec.ToolName != "write_file" {
		t.Fatalf("T4 FAILED: same_seq_spec.md expected tool_write/write_file, got %+v", spec)
	}
}

// T5. Inter-agent protocol user messages ([REQ-...]/[DONE ...]/[RT-...]) route to sfPeerMsgRef:
// .md reports & images are kept, while listed .go/.kt source files are filtered.
func TestSessionFiles_T5_InterAgentProtocolUserMessageRouting(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	archMD := mustWriteSessionFile(t, filepath.Join(workDir, "arch_v2.md"), "# arch")
	mockupPNG := mustWriteSessionFile(t, filepath.Join(workDir, "mockup_ui.png"), "png")
	goSrc := mustWriteSessionFile(t, filepath.Join(workDir, "handler.go"), "package main")
	ktSrc := mustWriteSessionFile(t, filepath.Join(workDir, "MainActivity.kt"), "class MainActivity")
	humanGo := mustWriteSessionFile(t, filepath.Join(workDir, "human_sent.go"), "package main")

	items := []AgyChatItem{
		{
			Seq:     1,
			ID:      "p1",
			Role:    "user",
			Content: fmt.Sprintf("[REQ-1a2b-01] 请评审 %s 和 %s，涉及源码 %s", archMD, mockupPNG, goSrc),
		},
		{
			Seq:     2,
			ID:      "p2",
			Role:    "user",
			Content: fmt.Sprintf("[DONE RT-abcd1234-R1-S1] 结论见 %s，排查过 %s", archMD, ktSrc),
		},
		// Placeholder REQ-XXXX in human message must NOT be classified as peer protocol.
		{
			Seq:     3,
			ID:      "u3",
			Role:    "user",
			Content: fmt.Sprintf("[REQ-XXXX-01] 模板示例，请顺便看下我发的 %s", humanGo),
		},
	}
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 3}, sessionFilesQueryParams{
		ConversationID: "conv-t5",
		Cwd:            workDir,
	})
	got := sessionFileNamesSet(resp.Items)
	for _, keep := range []string{"arch_v2.md", "mockup_ui.png", "human_sent.go"} {
		if _, ok := got[keep]; !ok {
			t.Fatalf("T5 FAILED: expected %q kept, got %+v", keep, resp.Items)
		}
	}
	for _, drop := range []string{"handler.go", "MainActivity.kt"} {
		if _, bad := got[drop]; bad {
			t.Fatalf("T5 FAILED: peer protocol source code %q leaked into clean view: %+v", drop, resp.Items)
		}
	}
}

// T6. Leading [引用消息 ...] line-by-line state machine: strips closed quote block (incl. optional leading 【语音输入...】),
// and preserves content verbatim if closing [/引用消息] line is missing.
func TestSessionFiles_T6_LeadingQuoteBlockStateMachineStrip(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	quotedKT := mustWriteSessionFile(t, filepath.Join(workDir, "QuotedOnly.kt"), "class Q")
	userBodyMD := mustWriteSessionFile(t, filepath.Join(workDir, "user_real_doc.md"), "# real")
	unclosedKT := mustWriteSessionFile(t, filepath.Join(workDir, "UnclosedBody.kt"), "class U")

	items := []AgyChatItem{
		{
			Seq:  1,
			ID:   "u1",
			Role: "user",
			Content: fmt.Sprintf(
				"【语音输入】\n[引用消息 #10 | AI 助手]\n> 请查看 %s\n[/引用消息]\n\n请帮我更新 %s",
				quotedKT, userBodyMD,
			),
		},
		{
			Seq:  2,
			ID:   "u2",
			Role: "user",
			Content: fmt.Sprintf(
				"[引用消息 #11 | AI 助手]\n> 没有闭合行，用户正文里提了 %s",
				unclosedKT,
			),
		},
	}
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 2}, sessionFilesQueryParams{
		ConversationID: "conv-t6",
		Cwd:            workDir,
	})
	got := sessionFileNamesSet(resp.Items)
	if _, bad := got["QuotedOnly.kt"]; bad {
		t.Fatalf("T6 FAILED: quoted .kt inside closed [引用消息] block leaked: %+v", resp.Items)
	}
	if _, ok := got["user_real_doc.md"]; !ok {
		t.Fatalf("T6 FAILED: user body file after closed quote block lost: %+v", resp.Items)
	}
	if _, ok := got["UnclosedBody.kt"]; !ok {
		t.Fatalf("T6 FAILED: unclosed [引用消息] mistakenly stripped user body file: %+v", resp.Items)
	}
}

// T7. Precise directory boundaries: pol.geminiRoots/<id>/scratch/ vs user repo/scratch/,
// unconditional noise dirs, and build/outputs/apk deliverable exemption.
func TestSessionFiles_T7_PreciseDirectoryBoundariesAndBuildDeliverables(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	homeDir := os.Getenv("HOME")
	brainScratch := filepath.Join(homeDir, ".gemini", "antigravity-cli", "brain", "conv-t7-id", "scratch")

	// Inside brain/<id>/scratch/: .md & .png kept; .html/.mjs/.json/.tmp/.metadata.json filtered.
	scratchArchMD := mustWriteSessionFile(t, filepath.Join(brainScratch, "arch.md"), "# arch")
	scratchMockupPNG := mustWriteSessionFile(t, filepath.Join(brainScratch, "mockup.png"), "png")
	scratchHTML := mustWriteSessionFile(t, filepath.Join(brainScratch, "mockup.html"), "<html>")
	scratchMJS := mustWriteSessionFile(t, filepath.Join(brainScratch, "render.mjs"), "console.log(1)")
	scratchJSON := mustWriteSessionFile(t, filepath.Join(brainScratch, "trace.json"), "{}")
	scratchTmp := mustWriteSessionFile(t, filepath.Join(brainScratch, "draft.tmp"), "tmp")
	scratchMeta := mustWriteSessionFile(t, filepath.Join(brainScratch, "arch.md.metadata.json"), "{}")

	// User repository repo/scratch/: NOT brain scratch -> .md & .pdf written here MUST be preserved!
	repoScratchMD := mustWriteSessionFile(t, filepath.Join(workDir, "scratch", "notes.md"), "# repo scratch notes")
	repoScratchPDF := mustWriteSessionFile(t, filepath.Join(workDir, "scratch", "handout.pdf"), "%PDF")

	// Android build/ deliverable APK kept; build/intermediates/ cache filtered.
	releaseAPK := mustWriteSessionFile(t, filepath.Join(workDir, "android", "app", "build", "outputs", "apk", "release", "app.apk"), "apk")
	buildInterm := mustWriteSessionFile(t, filepath.Join(workDir, "android", "app", "build", "intermediates", "classes.dex"), "dex")

	// Unconditional noise dir (.agents/skills/ & node_modules/) filtered even on write_file.
	skillMD := mustWriteSessionFile(t, filepath.Join(workDir, ".agents", "skills", "demo", "SKILL.md"), "# skill")
	nodeModMD := mustWriteSessionFile(t, filepath.Join(workDir, "node_modules", "pkg", "README.md"), "# nm")

	allPaths := []string{
		scratchArchMD, scratchMockupPNG, scratchHTML, scratchMJS, scratchJSON, scratchTmp, scratchMeta,
		repoScratchMD, repoScratchPDF, releaseAPK, buildInterm, skillMD, nodeModMD,
	}
	items := []AgyChatItem{
		{Seq: 1, ID: "t1", Role: "tool", Tools: []AgyChatTool{{Name: "write_file", FilePaths: allPaths}}},
		{Seq: 2, ID: "a1", Role: "assistant", Content: fmt.Sprintf("产物：%s", releaseAPK)},
	}
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 2}, sessionFilesQueryParams{
		ConversationID: "conv-t7",
		Cwd:            workDir,
	})
	got := sessionFileNamesSet(resp.Items)
	wantKeep := []string{"arch.md", "mockup.png", "notes.md", "handout.pdf", "app.apk"}
	wantDrop := []string{"mockup.html", "render.mjs", "trace.json", "draft.tmp", "arch.md.metadata.json", "classes.dex", "SKILL.md", "README.md"}

	for _, k := range wantKeep {
		if _, ok := got[k]; !ok {
			t.Fatalf("T7 FAILED: expected %q kept, got %+v", k, resp.Items)
		}
	}
	for _, d := range wantDrop {
		if _, bad := got[d]; bad {
			t.Fatalf("T7 FAILED: expected %q filtered, got %+v", d, resp.Items)
		}
	}
}

// T8. Cross-platform Temp & cwd precedence guardrail: inCwd takes precedence over inSystemTemp
// (protects legitimate deliverables under t.TempDir() workspace while still filtering non-cwd system temp intermediates).
func TestSessionFiles_T8_CrossPlatformTempAndCwdPrecedenceGuardrail(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t) // workDir itself sits inside os.TempDir() via t.TempDir()!
	outsideTempDir := t.TempDir()             // inside os.TempDir(), OUTSIDE workDir

	// Inside cwd (which is under os.TempDir()): write_file .pdf/.md/.png MUST be preserved because inCwd > inSystemTemp.
	cwdPDF := mustWriteSessionFile(t, filepath.Join(workDir, "delivery_in_cwd.pdf"), "%PDF")
	cwdMD := mustWriteSessionFile(t, filepath.Join(workDir, "plan_in_cwd.md"), "# plan")
	cwdPNG := mustWriteSessionFile(t, filepath.Join(workDir, "diagram_in_cwd.png"), "png")

	// Outside cwd inside os.TempDir(): write_file intermediate .pdf/.html/.tmp filtered; .md/.png still allowed by R2.
	tempPDF := mustWriteSessionFile(t, filepath.Join(outsideTempDir, "temp_write_only.pdf"), "%PDF")
	tempHTML := mustWriteSessionFile(t, filepath.Join(outsideTempDir, "temp_preview.html"), "<html>")
	tempTmp := mustWriteSessionFile(t, filepath.Join(outsideTempDir, "scratch.tmp"), "tmp")
	tempMD := mustWriteSessionFile(t, filepath.Join(outsideTempDir, "temp_report.md"), "# md")

	items := []AgyChatItem{{
		Seq:  1,
		ID:   "t1",
		Role: "tool",
		Tools: []AgyChatTool{{
			Name:      "write_file",
			FilePaths: []string{cwdPDF, cwdMD, cwdPNG, tempPDF, tempHTML, tempTmp, tempMD},
		}},
	}}
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 1}, sessionFilesQueryParams{
		ConversationID: "conv-t8",
		Cwd:            workDir,
	})
	got := sessionFileNamesSet(resp.Items)
	for _, keep := range []string{"delivery_in_cwd.pdf", "plan_in_cwd.md", "diagram_in_cwd.png", "temp_report.md"} {
		if _, ok := got[keep]; !ok {
			t.Fatalf("T8 FAILED: expected %q preserved (inCwd > inSystemTemp or R2), got %+v", keep, resp.Items)
		}
	}
	for _, drop := range []string{"temp_write_only.pdf", "temp_preview.html", "scratch.tmp"} {
		if _, bad := got[drop]; bad {
			t.Fatalf("T8 FAILED: expected non-cwd system temp intermediate %q filtered, got %+v", drop, resp.Items)
		}
	}
}

// T9. R3 deliverable formats (.pdf/.docx/.apk/.exe) are preserved while incidental assistant source code refs (.go/.kt/.js) are filtered.
func TestSessionFiles_T9_DeliverableFormatsVsIncidentalSourceCode(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	delivPDF := mustWriteSessionFile(t, filepath.Join(workDir, "architecture.pdf"), "%PDF")
	delivDOCX := mustWriteSessionFile(t, filepath.Join(workDir, "proposal.docx"), "docx")
	delivAPK := mustWriteSessionFile(t, filepath.Join(workDir, "client_release.apk"), "apk")
	delivEXE := mustWriteSessionFile(t, filepath.Join(workDir, "server_cli.exe"), "exe")
	srcGo := mustWriteSessionFile(t, filepath.Join(workDir, "router.go"), "package main")
	srcKT := mustWriteSessionFile(t, filepath.Join(workDir, "ViewModel.kt"), "class VM")
	srcJS := mustWriteSessionFile(t, filepath.Join(workDir, "app.js"), "console.log(1)")

	items := []AgyChatItem{
		{Seq: 1, ID: "t1", Role: "tool", Tools: []AgyChatTool{{Name: "write_file", FilePaths: []string{delivDOCX, delivEXE, srcGo}}}},
		{Seq: 2, ID: "a1", Role: "assistant", Content: fmt.Sprintf("交付件：%s %s；顺手引用源码 %s %s %s", delivPDF, delivAPK, srcGo, srcKT, srcJS)},
	}
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 2}, sessionFilesQueryParams{
		ConversationID: "conv-t9",
		Cwd:            workDir,
	})
	got := sessionFileNamesSet(resp.Items)
	for _, keep := range []string{"architecture.pdf", "proposal.docx", "client_release.apk", "server_cli.exe"} {
		if _, ok := got[keep]; !ok {
			t.Fatalf("T9 FAILED: expected deliverable %q preserved, got %+v", keep, resp.Items)
		}
	}
	for _, drop := range []string{"router.go", "ViewModel.kt", "app.js"} {
		if _, bad := got[drop]; bad {
			t.Fatalf("T9 FAILED: incidental source code %q leaked into clean view: %+v", drop, resp.Items)
		}
	}
}

// T10. Local non-existent ghost paths are hidden in clean view while AStudio cloud attachments remain visible.
func TestSessionFiles_T10_GhostPathsHiddenWhileAStudioCloudKept(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	ghostMD := filepath.Join(workDir, "deleted_draft.md") // intentionally not created
	ghostNoExt := filepath.Join(workDir, "iflyterm-rt3-fake-src")
	realMD := mustWriteSessionFile(t, filepath.Join(workDir, "alive_spec.md"), "# alive")

	items := []AgyChatItem{
		{Seq: 1, ID: "a1", Role: "assistant", Content: fmt.Sprintf("旧草稿 %s 与 %s，当前文档 %s", ghostMD, ghostNoExt, realMD)},
		{
			Seq:  2,
			ID:   "u2",
			Role: "user",
			Attachments: []AgyChatAttachment{{
				Name:      "cloud_design.pdf",
				MimeType:  "application/pdf",
				SizeBytes: 8192,
			}},
		},
	}
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 2}, sessionFilesQueryParams{
		ConversationID: "conv-t10",
		Cwd:            workDir,
	})
	got := sessionFileNamesSet(resp.Items)
	if resp.Total != 2 || len(got) != 2 {
		t.Fatalf("T10 FAILED: expected 2 items (alive_spec.md + cloud_design.pdf), got %+v", resp)
	}
	if _, ok := got["alive_spec.md"]; !ok {
		t.Fatalf("T10 FAILED: alive_spec.md missing")
	}
	if cloud, ok := got["cloud_design.pdf"]; !ok || cloud.SourceKind != "astudio_attachment" || cloud.Downloadable {
		t.Fatalf("T10 FAILED: AStudio cloud attachment missing or malformed: %+v", cloud)
	}
	if _, bad := got["deleted_draft.md"]; bad {
		t.Fatalf("T10 FAILED: deleted ghost path leaked into clean view")
	}
}

// T11. Clean-view counts/total/has_more consistency & strict 200-file single-pass Lstat budget (zero extra Lstat).
func TestSessionFiles_T11_CleanViewCountsPagingAnd200FileLstatBudget(t *testing.T) {
	workDir, _ := setupSessionFilesTestEnv(t)
	var mdPaths, pngPaths, goPaths []string
	for i := 0; i < 40; i++ {
		mdPaths = append(mdPaths, mustWriteSessionFile(t, filepath.Join(workDir, fmt.Sprintf("spec_%02d.md", i)), "# spec"))
	}
	for i := 0; i < 15; i++ {
		pngPaths = append(pngPaths, mustWriteSessionFile(t, filepath.Join(workDir, fmt.Sprintf("fig_%02d.png", i)), "png"))
	}
	for i := 0; i < 145; i++ {
		goPaths = append(goPaths, mustWriteSessionFile(t, filepath.Join(workDir, fmt.Sprintf("impl_%03d.go", i)), "package p"))
	}
	items := []AgyChatItem{
		{Seq: 1, ID: "m1", Role: "tool", Tools: []AgyChatTool{
			{Name: "write_file", FilePaths: mdPaths},
			{Name: "generate_image", FilePaths: pngPaths},
			{Name: "read_file", FilePaths: goPaths},
		}},
		{Seq: 2, ID: "m2", Role: "tool", Tools: []AgyChatTool{
			{Name: "read_file", FilePaths: mdPaths},
			{Name: "read_file", FilePaths: goPaths},
		}},
	}

	var statCalls atomic.Int32
	mgr := newAgyManager()
	resp := mgr.querySessionFiles(cachedTranscript{items: items, lastSeq: 2}, sessionFilesQueryParams{
		ConversationID: "conv-t11",
		Cwd:            workDir,
		Offset:         0,
		Limit:          20,
		StatFn: func(p string) (os.FileInfo, error) {
			statCalls.Add(1)
			return os.Lstat(p)
		},
	})
	if resp.Counts.All != 55 || resp.Counts.Doc != 40 || resp.Counts.Image != 15 || resp.Counts.Code != 0 || resp.Counts.Other != 0 {
		t.Fatalf("T11 FAILED: counts mismatch: %+v", resp.Counts)
	}
	if resp.Total != 55 || len(resp.Items) != 20 || !resp.HasMore {
		t.Fatalf("T11 FAILED: paging mismatch: total=%d len=%d hasMore=%v", resp.Total, len(resp.Items), resp.HasMore)
	}
	if n := statCalls.Load(); n != 200 {
		t.Fatalf("T11 FAILED: expected exactly 200 single-pass Lstat calls across 200 unique files, got %d", n)
	}
}

// T12. Public Temp Web gateway locks scope=clean even when scope=all is requested,
// preserves 403-vs-404 zero existence side-channel, and allows local scope=all over HTTP.
func TestSessionFiles_T12_WebGatewayLocksCleanScopeAndZeroOracle(t *testing.T) {
	workDir, uploadsDir := setupSessionFilesTestEnv(t)
	outsideDir := filepath.Join(t.TempDir(), "outside_vault")
	convID := "22222222-3333-4444-5555-666666666666"

	keepMD := mustWriteSessionFile(t, filepath.Join(workDir, "public_spec.md"), "# spec")
	readOnlyGo := mustWriteSessionFile(t, filepath.Join(workDir, "internal.go"), "package main")
	uploadImg := mustWriteSessionFile(t, filepath.Join(uploadsDir, "preview.png"), "png")
	outsideSecret := mustWriteSessionFile(t, filepath.Join(outsideDir, "secret.md"), "# secret")
	outsideMissing := filepath.Join(outsideDir, "ghost_secret.md")

	brainDir := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(brainDir, 0o700); err != nil {
		t.Fatalf("mkdir brainDir: %v", err)
	}
	rec, _ := json.Marshal(map[string]any{
		"step_index": 1,
		"type":       "PLANNER_RESPONSE",
		"status":     "DONE",
		"created_at": time.Now().UTC().Format(time.RFC3339),
		"tool_calls": []map[string]any{
			{"name": "write_file", "args": map[string]any{"Path": keepMD, "Content": "# spec"}},
			{"name": "read_file", "args": map[string]any{"Path": readOnlyGo}},
			{"name": "read_file", "args": map[string]any{"Path": uploadImg}},
			{"name": "write_file", "args": map[string]any{"Path": outsideSecret, "Content": "# secret"}},
			{"name": "read_file", "args": map[string]any{"Path": outsideMissing}},
		},
	})
	mustWriteSessionFile(t, filepath.Join(brainDir, "transcript.jsonl"), string(rec)+"\n")

	mux := http.NewServeMux()
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool { return true }
	_ = registerAgyChatRoutes(rootCtx, mux, checkAuth, func(uint32) string { return "" })

	// 1. Local HTTP request with scope=all sees all 5 local files (including readOnlyGo & outsideMissing).
	localAllReq := httptest.NewRequest(http.MethodGet, "/api/agy/session-files?conversation_id="+convID+"&scope=all", nil)
	localAllRec := httptest.NewRecorder()
	mux.ServeHTTP(localAllRec, localAllReq)
	if localAllRec.Code != http.StatusOK {
		t.Fatalf("T12 local scope=all failed: %d %s", localAllRec.Code, localAllRec.Body.String())
	}
	var localAllResp SessionFilesResponse
	if err := json.Unmarshal(localAllRec.Body.Bytes(), &localAllResp); err != nil {
		t.Fatalf("decode localAllResp: %v", err)
	}
	if localAllResp.Total != 5 {
		t.Fatalf("T12 local scope=all expected 5 items, got %+v", localAllResp)
	}

	// 2. Local HTTP request with default scope (clean) hides readOnlyGo & outsideMissing, keeps keepMD, uploadImg, outsideSecret.
	localCleanReq := httptest.NewRequest(http.MethodGet, "/api/agy/session-files?conversation_id="+convID, nil)
	localCleanRec := httptest.NewRecorder()
	mux.ServeHTTP(localCleanRec, localCleanReq)
	var localCleanResp SessionFilesResponse
	if err := json.Unmarshal(localCleanRec.Body.Bytes(), &localCleanResp); err != nil {
		t.Fatalf("decode localCleanResp: %v", err)
	}
	if localCleanResp.Total != 3 {
		t.Fatalf("T12 local default clean expected 3 items, got %+v", localCleanResp)
	}

	// 3. Public Temp Web gateway HTTP request with scope=all MUST ignore scope=all (lock clean) AND enforce sandbox.
	webReq := httptest.NewRequest(http.MethodGet, "/api/agy/session-files?conversation_id="+convID+"&scope=all", nil)
	webReq = webReq.WithContext(context.WithValue(webReq.Context(), relayDeviceCtxKey, RelayAuthContext{
		Transport: RelayTransportWeb,
	}))
	webRec := httptest.NewRecorder()
	mux.ServeHTTP(webRec, webReq)
	if webRec.Code != http.StatusOK {
		t.Fatalf("T12 web gateway request failed: %d %s", webRec.Code, webRec.Body.String())
	}
	var webResp SessionFilesResponse
	if err := json.Unmarshal(webRec.Body.Bytes(), &webResp); err != nil {
		t.Fatalf("decode webResp: %v", err)
	}
	// With no live tabs in this isolated mux, only uploads/preview.png is in the WebGateway allowlist.
	if webResp.Total != 1 || len(webResp.Items) != 1 || webResp.Items[0].Name != "preview.png" {
		t.Fatalf("T12 WEB GATEWAY LOCK VIOLATION: expected only uploads/preview.png, got %+v", webResp)
	}

	// 4. Direct querySessionFiles with workDir in WebAllowedRoots + Scope=all still locks clean (drops readOnlyGo & outside files).
	webRoots := expandPathWithSymlinks([]string{workDir})
	mgr := newAgyManager()
	directWebResp := mgr.querySessionFiles(cachedTranscript{
		items: []AgyChatItem{{
			Seq:  1,
			ID:   "m1",
			Role: "tool",
			Tools: []AgyChatTool{
				{Name: "write_file", FilePaths: []string{keepMD, outsideSecret}},
				{Name: "read_file", FilePaths: []string{readOnlyGo, uploadImg, outsideMissing}},
			},
		}},
		lastSeq: 1,
	}, sessionFilesQueryParams{
		ConversationID:  convID,
		Cwd:             workDir,
		Scope:           sessionFilesScopeAll,
		IsWebGateway:    true,
		WebAllowedRoots: webRoots,
	})
	directGot := sessionFileNamesSet(directWebResp.Items)
	if directWebResp.Total != 2 || len(directGot) != 2 {
		t.Fatalf("T12 FAILED: web gateway scope=all must stay clean (keepMD + preview.png), got %+v", directWebResp)
	}
	if _, ok := directGot["public_spec.md"]; !ok {
		t.Fatalf("T12 FAILED: public_spec.md missing")
	}
	if _, ok := directGot["preview.png"]; !ok {
		t.Fatalf("T12 FAILED: preview.png missing")
	}
	if _, bad := directGot["internal.go"]; bad {
		t.Fatalf("T12 FAILED: read-only internal.go leaked despite WebGateway clean lock")
	}

	// 5. Verify 403-vs-404 zero existence oracle remains intact for outside existing vs non-existing paths.
	if acc := checkSessionFileAccess(outsideSecret, true, webRoots); acc.Allowed || acc.StatusCode != http.StatusForbidden {
		t.Fatalf("T12 ORACLE VIOLATION: outside existing file must return 403, got %+v", acc)
	}
	if acc := checkSessionFileAccess(outsideMissing, true, webRoots); acc.Allowed || acc.StatusCode != http.StatusForbidden {
		t.Fatalf("T12 ORACLE VIOLATION: outside missing file must return 403 (never 404), got %+v", acc)
	}
}
