package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"wt-mirror/internal/relaydir"
	"wt-mirror/internal/relayproto"
)

// AdminAPIError preserves structured error_code / quota fields returned by local RelayAdminServer.
type AdminAPIError struct {
	Status     int
	Code       string
	Message    string
	MaxHosts   int
	BoundCount int
}

func (e *AdminAPIError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return fmt.Sprintf("admin HTTP %d", e.Status)
}

type adminInfoFile struct {
	PID   uint32 `json:"pid"`
	Addr  string `json:"addr"`
	Token string `json:"token"`
}

// RelayAdminServer runs on an isolated 127.0.0.1:0 port with a fresh per-boot CSPRNG token.
// It is NEVER mounted on the business mux, so Relay tunnels and Tailscale peers cannot reach it.
type RelayAdminServer struct {
	mgr        *RelayManager
	fedMgr     *FedManager
	fedExec    *ExistingTabExecutor
	token      string
	addr       string
	httpSrv    *http.Server
	ln         net.Listener
	onShutdown func()
}

func startRelayAdminServer(mgr *RelayManager, onShutdown func()) (*RelayAdminServer, error) {
	return startRelayAdminServerWithFed(mgr, nil, nil, onShutdown)
}

func startRelayAdminServerWithFed(mgr *RelayManager, fedMgr *FedManager, fedExec *ExistingTabExecutor, onShutdown func()) (*RelayAdminServer, error) {
	tok, err := relayproto.RandomHex(32) // 256-bit fresh per-boot token
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}

	as := &RelayAdminServer{
		mgr:        mgr,
		fedMgr:     fedMgr,
		fedExec:    fedExec,
		token:      tok,
		addr:       ln.Addr().String(),
		ln:         ln,
		onShutdown: onShutdown,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/admin/relay/status", as.auth(as.handleStatus))
	mux.HandleFunc("/admin/relay/reload", as.auth(as.handleReload))
	mux.HandleFunc("/admin/relay/pair/start", as.auth(as.handlePairStart))
	mux.HandleFunc("/admin/relay/pair/status", as.auth(as.handlePairStatus))
	mux.HandleFunc("/admin/relay/devices", as.auth(as.handleDevices))
	mux.HandleFunc("/admin/relay/devices/revoke", as.auth(as.handleRevoke))
	mux.HandleFunc("/admin/web-sessions/list", as.auth(as.handleWebSessionsList))
	mux.HandleFunc("/admin/web-sessions/revoke", as.auth(as.handleWebSessionsRevoke))
	mux.HandleFunc("/admin/shutdown", as.auth(as.handleShutdown))
	if fedMgr != nil {
		registerFedAdminRoutes(mux, as.auth, fedMgr, fedExec)
	}

	as.httpSrv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    16 * 1024,
	}

	info := adminInfoFile{
		PID:   uint32(os.Getpid()),
		Addr:  as.addr,
		Token: as.token,
	}
	if b, err := json.MarshalIndent(info, "", "  "); err == nil {
		_ = atomicWriteFile(relayAdminInfoPath(), append(b, '\n'))
	}

	go func() {
		_ = as.httpSrv.Serve(ln)
	}()
	return as, nil
}

func (as *RelayAdminServer) Close() {
	if as == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	_ = as.httpSrv.Shutdown(ctx)
	cancel()
	infoPath := relayAdminInfoPath()
	if raw, err := os.ReadFile(infoPath); err == nil {
		var cur adminInfoFile
		if json.Unmarshal(raw, &cur) == nil && cur.PID == uint32(os.Getpid()) {
			_ = os.Remove(infoPath)
		}
	}
}

func (as *RelayAdminServer) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Header.Get("Origin") != "" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		authHdr := r.Header.Get("Authorization")
		if !strings.HasPrefix(authHdr, "Bearer ") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		got := strings.TrimPrefix(authHdr, "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(as.token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func writeAdminJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (as *RelayAdminServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	writeAdminJSON(w, http.StatusOK, as.mgr.Status())
}

func (as *RelayAdminServer) handleReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Enabled    *bool   `json:"enabled"`
		RelayURL   *string `json:"relay_url"`
		RelayToken *string `json:"relay_token"`
		AuthURL    *string `json:"auth_url"`
		Rebind     bool    `json:"rebind"`
		WaitSec    int     `json:"wait_sec"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req)

	cfg, err := loadRelayConfig()
	if err != nil {
		writeAdminJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if req.Enabled != nil {
		cfg.Enabled = *req.Enabled
	}
	if req.RelayURL != nil {
		u := strings.TrimSpace(*req.RelayURL)
		if u != "" {
			if _, _, uerr := relayproto.BuildRelayWSURL(u, relayproto.PathPC, ""); uerr != nil {
				writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": uerr.Error()})
				return
			}
		}
		cfg.RelayURL = u
	}
	if req.RelayToken != nil {
		cfg.RelayToken = strings.TrimSpace(*req.RelayToken)
	}
	if req.AuthURL != nil {
		a := strings.TrimRight(strings.TrimSpace(*req.AuthURL), "/")
		if a != "" {
			if _, aerr := validateAuthBaseURL(a); aerr != nil {
				writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": aerr.Error()})
				return
			}
		}
		cfg.AuthURL = a
	}
	if cfg.Enabled && strings.TrimSpace(cfg.RelayURL) == "" {
		cfg.RelayURL = relaydir.DefaultOfficialRelayURL
	}
	if err := allowPassportForRelayURL(cfg.RelayURL, cfg.RelayToken); err != nil {
		writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if err := saveRelayConfig(cfg); err != nil {
		writeAdminJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	as.mgr.StartOrReloadWithRebind(cfg, req.Rebind)
	if cfg.Enabled && req.WaitSec > 0 {
		if req.WaitSec > 15 {
			req.WaitSec = 15
		}
		if werr := as.mgr.WaitRegistered(time.Duration(req.WaitSec) * time.Second); werr != nil {
			var rce *RelayConnectError
			if errors.As(werr, &rce) {
				writeAdminJSON(w, http.StatusBadGateway, map[string]any{
					"error":       rce.Error(),
					"error_code":  rce.Code,
					"max_hosts":   rce.MaxHosts,
					"bound_count": rce.BoundCount,
				})
				return
			}
		}
	}
	writeAdminJSON(w, http.StatusOK, as.mgr.Status())
}

func (as *RelayAdminServer) handlePairStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		RelayURL   string `json:"relay_url"`
		RelayToken string `json:"relay_token"`
		AuthURL    string `json:"auth_url"`
		TTLSec     int    `json:"ttl_sec"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req)

	// Dynamically cold-start or update RelayClient if new config passed or Relay not yet started.
	cfg, err := loadRelayConfig()
	if err != nil {
		writeAdminJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	changed := false
	if u := strings.TrimSpace(req.RelayURL); u != "" && u != cfg.RelayURL {
		cfg.RelayURL = u
		cfg.Enabled = true
		changed = true
	}
	if t := strings.TrimSpace(req.RelayToken); t != "" && t != cfg.RelayToken {
		cfg.RelayToken = t
		changed = true
	}
	if a := strings.TrimRight(strings.TrimSpace(req.AuthURL), "/"); a != "" && a != cfg.AuthURL {
		if _, aerr := validateAuthBaseURL(a); aerr != nil {
			writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": aerr.Error()})
			return
		}
		cfg.AuthURL = a
		changed = true
	}
	if cfg.RelayURL == "" {
		cfg.RelayURL = relaydir.DefaultOfficialRelayURL
		cfg.Enabled = true
		changed = true
	}
	if !cfg.Enabled {
		cfg.Enabled = true
		changed = true
	}
	if _, _, uerr := relayproto.BuildRelayWSURL(cfg.RelayURL, relayproto.PathPC, ""); uerr != nil {
		writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": uerr.Error()})
		return
	}
	if err := allowPassportForRelayURL(cfg.RelayURL, cfg.RelayToken); err != nil {
		writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if changed {
		if err := saveRelayConfig(cfg); err != nil {
			writeAdminJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
	}
	st := as.mgr.Status()
	if changed || !st.Enabled || !st.Connected {
		// Explicit pair --relay authorizes one-shot rebind when disconnected or unbound.
		as.mgr.StartOrReloadWithRebind(cfg, true)
		if err := as.mgr.WaitRegistered(10 * time.Second); err != nil {
			var rce *RelayConnectError
			if errors.As(err, &rce) {
				writeAdminJSON(w, http.StatusBadGateway, map[string]any{
					"error":       rce.Error(),
					"error_code":  rce.Code,
					"max_hosts":   rce.MaxHosts,
					"bound_count": rce.BoundCount,
				})
				return
			}
			writeAdminJSON(w, http.StatusBadGateway, map[string]any{
				"error": fmt.Sprintf("连接中转服务器失败（%s）：%v", cfg.RelayURL, relayproto.RedactSecrets(err.Error())),
			})
			return
		}
	}

	ttl := time.Duration(req.TTLSec) * time.Second
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	res, err := as.mgr.StartPairing(ttl)
	if err != nil {
		writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeAdminJSON(w, http.StatusOK, res)
}

func (as *RelayAdminServer) handlePairStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	writeAdminJSON(w, http.StatusOK, as.mgr.PairStatus())
}

func (as *RelayAdminServer) handleDevices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	writeAdminJSON(w, http.StatusOK, map[string]any{
		"devices": as.mgr.ListDevices(),
		"path":    authorizedDevicesPath(),
	})
}

func (as *RelayAdminServer) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req); err != nil {
		writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	dev, err := as.mgr.RevokeDevice(req.ID)
	if err != nil {
		writeAdminJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"device": dev,
	})
}

func (as *RelayAdminServer) handleWebSessionsList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	includeAll := r.URL.Query().Get("all") == "1" || strings.EqualFold(r.URL.Query().Get("all"), "true")
	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"sessions": as.mgr.ListWebSessions(includeAll),
		"path":     webSessionsPath(),
	})
}

func (as *RelayAdminServer) handleWebSessionsRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID           string `json:"id"`
		WebSessionID string `json:"web_session_id"`
		All          bool   `json:"all"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req); err != nil {
		writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if req.All {
		count, err := as.mgr.RevokeAllWebSessions()
		if err != nil {
			writeAdminJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"revoked_count": count,
		})
		return
	}
	target := strings.TrimSpace(req.WebSessionID)
	if target == "" {
		target = strings.TrimSpace(req.ID)
	}
	if target == "" {
		writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": "missing web_session_id or all=true"})
		return
	}
	count, err := as.mgr.RevokeWebSession(target)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errWebSessionNotFound) {
			status = http.StatusNotFound
		}
		writeAdminJSON(w, status, map[string]any{"error": err.Error()})
		return
	}
	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"revoked_count": count,
	})
}

func (as *RelayAdminServer) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true})
	if as.onShutdown != nil {
		go func() {
			time.Sleep(50 * time.Millisecond)
			as.onShutdown()
		}()
	}
}

// --- Client helper used by CLI processes to communicate with running wt-mirror web adminServer ---

func readLiveAdminInfo() (*adminInfoFile, bool) {
	raw, err := os.ReadFile(relayAdminInfoPath())
	if err != nil {
		return nil, false
	}
	var info adminInfoFile
	if json.Unmarshal(raw, &info) != nil || info.Addr == "" || info.Token == "" {
		return nil, false
	}
	if !isProcessAlive(info.PID) {
		_ = os.Remove(relayAdminInfoPath())
		return nil, false
	}
	return &info, true
}

func waitLiveAdminInfo(maxWait time.Duration) (*adminInfoFile, bool) {
	if info, ok := readLiveAdminInfo(); ok {
		return info, true
	}
	if maxWait <= 0 {
		return nil, false
	}
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		time.Sleep(250 * time.Millisecond)
		if info, ok := readLiveAdminInfo(); ok {
			return info, true
		}
	}
	return nil, false
}

func callRelayAdmin(method, path string, body any, out any, timeout time.Duration) (int, error) {
	info, alive := readLiveAdminInfo()
	if !alive {
		return 0, errors.New("wt-mirror web daemon is not running")
	}
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		r = bytes.NewReader(b)
	}
	if timeout <= 0 {
		timeout = 12 * time.Second
	}
	req, err := http.NewRequest(method, "http://"+info.Addr+path, r)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+info.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	cli := &http.Client{Timeout: timeout}
	resp, err := cli.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode >= 400 {
		var errObj struct {
			Error      string `json:"error"`
			ErrorCode  string `json:"error_code"`
			MaxHosts   int    `json:"max_hosts"`
			BoundCount int    `json:"bound_count"`
		}
		if json.Unmarshal(raw, &errObj) == nil && (errObj.Error != "" || errObj.ErrorCode != "") {
			return resp.StatusCode, &AdminAPIError{
				Status:     resp.StatusCode,
				Code:       errObj.ErrorCode,
				Message:    errObj.Error,
				MaxHosts:   errObj.MaxHosts,
				BoundCount: errObj.BoundCount,
			}
		}
		return resp.StatusCode, &AdminAPIError{
			Status:  resp.StatusCode,
			Message: fmt.Sprintf("admin HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw))),
		}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}
