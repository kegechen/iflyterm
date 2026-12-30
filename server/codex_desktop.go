package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const codexDesktopQueueRoute = "/api/agy/codex-desktop/queue"

func codexHomeDir() string {
	if dir := strings.TrimSpace(os.Getenv("CODEX_HOME")); dir != "" {
		return dir
	}
	return filepath.Join(homeDirSafe(), ".codex")
}

// This path is configured by the host operator and is never taken from a request.
func codexDesktopQueueBinary() string {
	bin := strings.TrimSpace(os.Getenv("IFLYTERM_CODEX_DESKTOP_QUEUE_BIN"))
	if !filepath.IsAbs(bin) || (runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(bin), ".exe")) {
		return ""
	}
	return bin
}

func isCodexDesktopSession(convID, path string) bool {
	provider, id := splitConvID(convID)
	if provider != providerCodex || uuidInNameRe.FindString(id) != id || id == "" || path == "" {
		return false
	}
	// Queue and history must refer to the same Codex home, even when a separate
	// CODEX_SESSIONS_DIR is configured for reading history.
	root, err := filepath.EvalSymlinks(filepath.Join(codexHomeDir(), "sessions"))
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	file, err := os.Open(resolved)
	if err != nil {
		return false
	}
	defer file.Close()
	line, err := bufio.NewReader(io.LimitReader(file, 1024*1024)).ReadBytes('\n')
	if err != nil && err != io.EOF {
		return false
	}
	var meta struct {
		Type    string `json:"type"`
		Payload struct {
			ID         string `json:"id"`
			Originator string `json:"originator"`
		} `json:"payload"`
	}
	return json.Unmarshal(line, &meta) == nil && meta.Type == "session_meta" &&
		strings.EqualFold(meta.Payload.ID, id) && strings.EqualFold(meta.Payload.Originator, "Codex Desktop")
}

func registerCodexDesktopQueueRoute(mux *http.ServeMux, checkAuth func(http.ResponseWriter, *http.Request) bool) {
	mux.HandleFunc(codexDesktopQueueRoute, func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		handleCodexDesktopQueue(w, r)
	})
}

func handleCodexDesktopQueue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 80*1024)
	var req struct {
		ConversationID string `json:"conversation_id"`
		Text           string `json:"text"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	convID, text := strings.TrimSpace(req.ConversationID), req.Text
	// Keep the argument below Windows' command-line limit even after quoting.
	if len(text) > 12000 {
		http.Error(w, "Codex Desktop queue accepts at most 12000 bytes", http.StatusRequestEntityTooLarge)
		return
	}
	if strings.TrimSpace(text) == "" || strings.ContainsRune(text, 0) {
		http.Error(w, "Codex Desktop queue requires non-empty plain text", http.StatusBadRequest)
		return
	}
	bin := codexDesktopQueueBinary()
	if bin == "" {
		http.Error(w, "Codex Desktop queue is disabled on this host", http.StatusConflict)
		return
	}
	_, path := resolveSessionPath(convID)
	if !isCodexDesktopSession(convID, path) {
		http.Error(w, "Codex Desktop session is unavailable", http.StatusConflict)
		return
	}
	_, id := splitConvID(convID)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	// Submit plain text to the original thread. The Desktop runtime owns when
	// to drain the queue and continues to handle permissions and approvals.
	cmd := exec.CommandContext(ctx, bin, "queue", "--thread", id, "--message="+text)
	if err := cmd.Run(); err != nil {
		http.Error(w, "Codex Desktop queue could not be confirmed. Check the Desktop conversation before retrying.", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write([]byte(`{"ok":true,"queued":true}`))
}
