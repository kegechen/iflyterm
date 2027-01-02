package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type diagMeta struct {
	Device     string    `json:"device"`
	Version    string    `json:"version"`
	Reason     string    `json:"reason"`
	RemoteAddr string    `json:"remote_addr"`
	Bytes      int       `json:"bytes"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type diagClient struct {
	id         string
	device     string
	version    string
	remoteAddr string
	connected  time.Time
	ws         *wsConn
	sendCh     chan []byte
	done       chan struct{}
}

func (c *diagClient) enqueueText(payload []byte) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case c.sendCh <- payload:
		return true
	default:
		return false
	}
}

type diagHub struct {
	mu        sync.Mutex
	saveMu    sync.Mutex
	clients   map[string]*diagClient
	pending   map[string]chan diagReply
	voicePerf *voicePerfStore
}

type diagReply struct {
	Report string
	Err    string
}

func newDiagHub() *diagHub {
	return &diagHub{
		clients:   make(map[string]*diagClient),
		pending:   make(map[string]chan diagReply),
		voicePerf: newVoicePerfStore(stateRootDir()),
	}
}

func (h *diagHub) diagLogPath() string {
	return filepath.Join(stateRootDir(), "android-diag.log")
}

func (h *diagHub) diagMetaPath() string {
	return filepath.Join(stateRootDir(), "android-diag-meta.json")
}

func (h *diagHub) saveReport(report, device, version, reason, remoteAddr string) (diagMeta, error) {
	h.saveMu.Lock()
	defer h.saveMu.Unlock()

	now := time.Now()
	meta := diagMeta{
		Device:     strings.TrimSpace(device),
		Version:    strings.TrimSpace(version),
		Reason:     strings.TrimSpace(reason),
		RemoteAddr: strings.TrimSpace(remoteAddr),
		Bytes:      len(report),
		UpdatedAt:  now.UTC(),
	}
	// Archive previous report into android-diag-history/ (keep newest 5) so restarts never wipe prior logs.
	if prev, perr := os.ReadFile(h.diagLogPath()); perr == nil && len(prev) > 0 {
		histDir := filepath.Join(stateRootDir(), "android-diag-history")
		if os.MkdirAll(histDir, 0700) == nil {
			histName := fmt.Sprintf("android-diag-%s-%03d.log", now.Format("20060102-150405"), now.Nanosecond()/1e6)
			_ = os.WriteFile(filepath.Join(histDir, histName), prev, 0600)
			if entries, rerr := os.ReadDir(histDir); rerr == nil && len(entries) > 5 {
				for i := 0; i < len(entries)-5; i++ {
					_ = os.Remove(filepath.Join(histDir, entries[i].Name()))
				}
			}
		}
	}
	if err := os.WriteFile(h.diagLogPath(), []byte(report), 0600); err != nil {
		return meta, err
	}
	if raw, err := json.MarshalIndent(meta, "", "  "); err == nil {
		_ = os.WriteFile(h.diagMetaPath(), raw, 0600)
	}
	return meta, nil
}

func (h *diagHub) loadCached() (string, *diagMeta, error) {
	data, err := os.ReadFile(h.diagLogPath())
	if err != nil {
		return "", nil, err
	}
	var meta diagMeta
	if raw, err := os.ReadFile(h.diagMetaPath()); err == nil {
		if json.Unmarshal(raw, &meta) == nil {
			return string(data), &meta, nil
		}
	}
	fi, _ := os.Stat(h.diagLogPath())
	if fi != nil {
		meta.UpdatedAt = fi.ModTime().UTC()
		meta.Bytes = len(data)
	}
	return string(data), &meta, nil
}

func (h *diagHub) listClients() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]map[string]any, 0, len(h.clients))
	for _, c := range h.clients {
		out = append(out, map[string]any{
			"id":           c.id,
			"device":       c.device,
			"version":      c.version,
			"remote_addr":  c.remoteAddr,
			"connected_at": c.connected.UTC().Format(time.RFC3339),
		})
	}
	return out
}

func (h *diagHub) broadcastJSON(msg map[string]any) {
	payload, err := json.Marshal(msg)
	if err != nil {
		return
	}
	h.mu.Lock()
	targets := make([]*diagClient, 0, len(h.clients))
	for _, c := range h.clients {
		targets = append(targets, c)
	}
	h.mu.Unlock()
	for _, c := range targets {
		c.enqueueText(payload)
	}
}

// classifySessionNotificationEvent returns the push notification event type for a state transition.
// Silent states such as "waiting" MUST NEVER emit disruptive notifications.
func classifySessionNotificationEvent(prev, cur string) string {
	if prev == cur || cur == stateWaiting {
		return ""
	}
	switch {
	case cur == stateNeedsReview:
		return "needs_review"
	case cur == stateError:
		return "error"
	case prev == stateRunning && cur == stateIdle:
		return "completed"
	default:
		return ""
	}
}

// startSessionEventWatcher pushes real-time session completion / needs_review / error
// notifications to connected Android clients over /ws/diag/agent.
func (h *diagHub) startSessionEventWatcher(ctx context.Context, mgr *agyManager, getCachedTitle func(uint32) string) {
	go func() {
		prevStates := make(map[uint32]string)
		seeded := false
		tk := time.NewTicker(4 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
			}
			h.mu.Lock()
			hasClients := len(h.clients) > 0
			h.mu.Unlock()
			if !hasClients {
				continue
			}
			tabs, _ := mgr.listConversationsAndTabs(getCachedTitle)
			liveSet := make(map[uint32]bool, len(tabs))
			for _, t := range tabs {
				if !t.HasAgy {
					continue
				}
				liveSet[t.WTPID] = true
				prev, existed := prevStates[t.WTPID]
				cur := t.RunState
				if cur == "" {
					cur = stateIdle
				}
				prevStates[t.WTPID] = cur
				if !seeded || !existed || prev == cur {
					continue
				}
				evType := classifySessionNotificationEvent(prev, cur)
				if evType != "" {
					msg := map[string]any{
						"type":            "session_event",
						"event":           evType,
						"wt_pid":          t.WTPID,
						"conversation_id": t.ConversationID,
						"title":           t.Title,
						"preview":         t.Preview,
						"cwd":             t.Cwd,
						"ts":              time.Now().UTC().Format(time.RFC3339),
					}
					if t.StateReason != "" {
						msg["state_reason"] = t.StateReason
					}
					h.broadcastJSON(msg)
				}
			}
			for pid := range prevStates {
				if !liveSet[pid] {
					delete(prevStates, pid)
				}
			}
			seeded = true
		}
	}()
}

func (h *diagHub) latestClient() *diagClient {
	h.mu.Lock()
	defer h.mu.Unlock()
	var best *diagClient
	for _, c := range h.clients {
		if best == nil || c.connected.After(best.connected) {
			best = c
		}
	}
	return best
}

type diagClientSnapshot struct {
	Device     string
	Version    string
	RemoteAddr string
}

func (h *diagHub) pullLive(action string, timeout time.Duration) (string, *diagClientSnapshot, error) {
	c := h.latestClient()
	if c == nil {
		return "", nil, fmt.Errorf("no online android diag client")
	}
	if action == "" {
		action = "snapshot"
	}
	var rb [8]byte
	_, _ = rand.Read(rb[:])
	reqID := hex.EncodeToString(rb[:])
	ch := make(chan diagReply, 1)

	h.mu.Lock()
	h.pending[reqID] = ch
	snap := &diagClientSnapshot{
		Device:     c.device,
		Version:    c.version,
		RemoteAddr: c.remoteAddr,
	}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.pending, reqID)
		h.mu.Unlock()
	}()

	payload, _ := json.Marshal(map[string]any{
		"type":   "pull",
		"req_id": reqID,
		"action": action,
	})
	if !c.enqueueText(payload) {
		return "", snap, fmt.Errorf("write pull request: client queue full or closed")
	}

	select {
	case rep := <-ch:
		h.mu.Lock()
		snap.Device = c.device
		snap.Version = c.version
		h.mu.Unlock()
		if rep.Err != "" {
			return "", snap, fmt.Errorf("android error: %s", rep.Err)
		}
		return rep.Report, snap, nil
	case <-time.After(timeout):
		return "", snap, fmt.Errorf("timeout waiting for android live diag reply (%s)", timeout)
	}
}

func (h *diagHub) registerRoutes(mux *http.ServeMux, checkAuth func(http.ResponseWriter, *http.Request) bool) {
	h.registerVoicePerfRoutes(mux, checkAuth)

	// Manual or automatic HTTP upload / read of Android diagnostic report.
	mux.HandleFunc("/api/diag/log", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		switch r.Method {
		case http.MethodPost:
			r.Body = http.MaxBytesReader(w, r.Body, 768*1024)
			var req struct {
				Report  string `json:"report"`
				Device  string `json:"device"`
				Version string `json:"version"`
				Reason  string `json:"reason"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
			if req.Reason == "" {
				req.Reason = "manual_upload"
			}
			meta, err := h.saveReport(req.Report, req.Device, req.Version, req.Reason, r.RemoteAddr)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    true,
				"file":  filepath.Base(h.diagLogPath()),
				"bytes": meta.Bytes,
				"meta":  meta,
			})
		case http.MethodGet:
			data, _, err := h.loadCached()
			if err != nil {
				http.Error(w, "尚无已上传的手机诊断日志", http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(data))
		default:
			http.Error(w, "GET/POST only", http.StatusMethodNotAllowed)
		}
	})

	// Status summary for MCP & troubleshooting scripts.
	mux.HandleFunc("/api/diag/status", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		clients := h.listClients()
		_, meta, err := h.loadCached()
		hasCached := err == nil
		sessions := listLiveSessions()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                  true,
			"server_time":         time.Now().UTC().Format(time.RFC3339),
			"live_sessions_count": len(sessions),
			"android_online":      len(clients) > 0,
			"android_clients":     clients,
			"has_cached_report":   hasCached,
			"cached_meta":         meta,
			"cached_file":         filepath.Base(h.diagLogPath()),
		})
	})

	// Pull real-time diagnostic report from online Android client, or fall back to cached synced report.
	mux.HandleFunc("/api/diag/live", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		action := strings.TrimSpace(r.URL.Query().Get("action"))
		if action == "" {
			action = "snapshot"
		}
		timeoutSec := 6
		if raw := strings.TrimSpace(r.URL.Query().Get("timeout")); raw != "" {
			var parsed int
			if _, err := fmt.Sscanf(raw, "%d", &parsed); err == nil && parsed >= 1 && parsed <= 20 {
				timeoutSec = parsed
			}
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")

		report, snap, err := h.pullLive(action, time.Duration(timeoutSec)*time.Second)
		if err == nil && snap != nil {
			if action == "snapshot" && report != "" {
				_, _ = h.saveReport(report, snap.Device, snap.Version, "live_pull", snap.RemoteAddr)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":         true,
				"online":     true,
				"source":     "live_ws",
				"action":     action,
				"device":     snap.Device,
				"version":    snap.Version,
				"fetched_at": time.Now().UTC().Format(time.RFC3339),
				"report":     report,
			})
			return
		}

		// Fallback to cached report (auto-synced on previous connect or manual upload).
		cached, meta, cerr := h.loadCached()
		if cerr != nil {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       false,
				"online":   false,
				"source":   "none",
				"pull_err": err.Error(),
				"message":  "当前没有在线的安卓客户端，且本机尚无历史同步日志。请先在手机连上电脑后自动同步，或在手机诊断页复制日志。",
			})
			return
		}
		resp := map[string]any{
			"ok":       true,
			"online":   false,
			"source":   "cached_file",
			"pull_err": err.Error(),
			"meta":     meta,
			"report":   cached,
		}
		if meta != nil {
			resp["device"] = meta.Device
			resp["version"] = meta.Version
			resp["fetched_at"] = meta.UpdatedAt.UTC().Format(time.RFC3339)
		}
		_ = json.NewEncoder(w).Encode(resp)
	})

	// Bidirectional WebSocket channel for connected Android app diagnostics.
	mux.HandleFunc("/ws/diag/agent", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		ws, err := upgradeWebSocket(w, r)
		if err != nil {
			return
		}
		defer ws.Close()

		ws.SetReadIdleTimeout(70 * time.Second)
		var rb [6]byte
		_, _ = rand.Read(rb[:])
		cid := hex.EncodeToString(rb[:])
		done := make(chan struct{})
		client := &diagClient{
			id:         cid,
			device:     strings.TrimSpace(r.URL.Query().Get("device")),
			version:    strings.TrimSpace(r.URL.Query().Get("version")),
			remoteAddr: r.RemoteAddr,
			connected:  time.Now(),
			ws:         ws,
			sendCh:     make(chan []byte, 32),
			done:       done,
		}
		h.mu.Lock()
		h.clients[cid] = client
		h.mu.Unlock()
		defer func() {
			close(done)
			h.mu.Lock()
			delete(h.clients, cid)
			h.mu.Unlock()
		}()

		// Single writer + keepalive ping goroutine so slow/half-open clients never block broadcasts.
		go func() {
			tk := time.NewTicker(25 * time.Second)
			defer tk.Stop()
			for {
				select {
				case <-done:
					return
				case payload := <-client.sendCh:
					if err := ws.WriteFrame(wsOpText, payload); err != nil {
						_ = ws.Close()
						return
					}
				case <-tk.C:
					if err := ws.WriteFrame(wsOpPing, []byte("diag")); err != nil {
						_ = ws.Close()
						return
					}
				}
			}
		}()

		for {
			op, payload, err := ws.ReadFrame()
			if err != nil {
				return
			}
			switch op {
			case wsOpClose:
				return
			case wsOpText:
				var msg struct {
					Type    string          `json:"type"`
					ReqID   string          `json:"req_id"`
					Device  string          `json:"device"`
					Version string          `json:"version"`
					Reason  string          `json:"reason"`
					Report  string          `json:"report"`
					Perf    json.RawMessage `json:"perf"`
					Error   string          `json:"error"`
				}
				if json.Unmarshal(payload, &msg) != nil {
					continue
				}
				h.mu.Lock()
				if msg.Device != "" {
					client.device = msg.Device
				}
				if msg.Version != "" {
					client.version = msg.Version
				}
				curDevice := client.device
				curVersion := client.version
				h.mu.Unlock()
				switch msg.Type {
				case "report":
					if len(msg.Report) > 0 && len(msg.Report) <= 768*1024 {
						reason := msg.Reason
						if reason == "" {
							reason = "auto_sync"
						}
						_, _ = h.saveReport(msg.Report, curDevice, curVersion, reason, client.remoteAddr)
					}
				case "voice_perf":
					if h.voicePerf != nil && len(msg.Perf) > 0 && len(msg.Perf) <= voicePerfMaxReportBody {
						var rec voicePerfRecord
						if json.Unmarshal(msg.Perf, &rec) == nil {
							_ = h.voicePerf.RecordClientReport(rec, curDevice, curVersion)
						}
					}
				case "reply":
					h.mu.Lock()
					ch := h.pending[msg.ReqID]
					h.mu.Unlock()
					if ch != nil {
						select {
						case ch <- diagReply{Report: msg.Report, Err: msg.Error}:
						default:
						}
					}
				}
			}
		}
	})
}
