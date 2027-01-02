package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"wt-mirror/internal/relayproto"
)

const (
	webSessionPathGrant  = "/_iflyterm/web-session/grant"
	webSessionPathList   = "/_iflyterm/web-session/list"
	webSessionPathRevoke = "/_iflyterm/web-session/revoke"

	defaultMaxWebTotal        = 8
	maxWebConnsPerSession     = 2
	maxPersistedWebSessions   = 64
	maxWebSessionTTLSec       = 7 * 86400
	defaultTempWebTTLSec      = 2 * 3600
	defaultTrustWebTTLSec     = 24 * 3600
	defaultTempWebIdleSec     = 30 * 60
	defaultTrustWebIdleSec    = 2 * 3600
	maxWebSessionReqBodyBytes = 16 * 1024
	webSessionRetainHistory   = 7 * 24 * time.Hour
)

var errWebSessionNotFound = errors.New("web session not found")

// WebSession represents a mobile-authorized temporary public-web session persisted at
// <stateRootDir>/web_sessions.json (0600 atomic write).
type WebSession struct {
	WebSessionID       string    `json:"web_session_id"`
	LoginID            string    `json:"login_id"`
	GatewayHost        string    `json:"gateway_host"`
	GatewayFP          string    `json:"gw_fp"`
	Mode               string    `json:"mode"`
	SessionCookieOnly  bool      `json:"session_cookie_only"`
	IdleTimeoutSec     int64     `json:"idle_timeout_sec"`
	BrowserSummary     string    `json:"browser_summary,omitempty"`
	ClientIPMasked     string    `json:"client_ip_masked,omitempty"`
	IssuedByDeviceID   string    `json:"issued_by_device_id"`
	IssuedByDeviceFP   string    `json:"issued_by_device_fp"`
	IssuedByDeviceName string    `json:"issued_by_device_name,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
	ExpiresAt          time.Time `json:"expires_at"`
	LastSeenAt         time.Time `json:"last_seen_at,omitempty"`
	Revoked            bool      `json:"revoked"`
	RevokedAt          time.Time `json:"revoked_at,omitempty"`
}

// WebSessionView is the sanitized projection returned by mobile /list, Admin API, and CLI.
type WebSessionView struct {
	WebSessionID       string    `json:"web_session_id"`
	GatewayHost        string    `json:"gateway_host"`
	GWFPShort          string    `json:"gw_fp_short"`
	Mode               string    `json:"mode"`
	SessionCookieOnly  bool      `json:"session_cookie_only"`
	IdleTimeoutSec     int64     `json:"idle_timeout_sec"`
	BrowserSummary     string    `json:"browser_summary,omitempty"`
	ClientIPMasked     string    `json:"client_ip_masked,omitempty"`
	IssuedByDeviceID   string    `json:"issued_by_device_id"`
	IssuedByDeviceName string    `json:"issued_by_device_name,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
	ExpiresAt          time.Time `json:"expires_at"`
	LastSeenAt         time.Time `json:"last_seen_at,omitempty"`
	Revoked            bool      `json:"revoked"`
	RevokedAt          time.Time `json:"revoked_at,omitempty"`
	Connected          bool      `json:"connected"`
}

type webSessionsFile struct {
	Version  int           `json:"version"`
	Sessions []*WebSession `json:"sessions"`
}

// activeWebSession tracks a single live ALPNWeb (tailterm-web/1) mTLS+yamux tunnel.
// It is tracked separately from mobile activeSessions/activeTotal so long-lived web
// sessions never consume mobile quotas or block pendingControlRefresh.
type activeWebSession struct {
	webSessionID string
	gatewayFP    string
	sess         *yamux.Session
	tlsConn      *tls.Conn
	outerWS      *websocket.Conn
	cancel       context.CancelFunc
	createdAt    time.Time
}

func (s *activeWebSession) closeAll() {
	if s == nil {
		return
	}
	if s.cancel != nil {
		s.cancel()
	}
	if s.sess != nil {
		_ = s.sess.Close()
	}
	if s.tlsConn != nil {
		_ = s.tlsConn.Close()
	}
	if s.outerWS != nil {
		_ = s.outerWS.CloseNow()
	}
}

func shortHexFP(fp string) string {
	if len(fp) > 20 {
		return fp[:10] + "..." + fp[len(fp)-8:]
	}
	return fp
}

func toWebSessionView(ws *WebSession, connected bool) WebSessionView {
	return WebSessionView{
		WebSessionID:       ws.WebSessionID,
		GatewayHost:        ws.GatewayHost,
		GWFPShort:          shortHexFP(ws.GatewayFP),
		Mode:               ws.Mode,
		SessionCookieOnly:  ws.SessionCookieOnly,
		IdleTimeoutSec:     ws.IdleTimeoutSec,
		BrowserSummary:     ws.BrowserSummary,
		ClientIPMasked:     ws.ClientIPMasked,
		IssuedByDeviceID:   ws.IssuedByDeviceID,
		IssuedByDeviceName: ws.IssuedByDeviceName,
		CreatedAt:          ws.CreatedAt,
		ExpiresAt:          ws.ExpiresAt,
		LastSeenAt:         ws.LastSeenAt,
		Revoked:            ws.Revoked,
		RevokedAt:          ws.RevokedAt,
		Connected:          connected,
	}
}

func loadWebSessionsMapLocked() (map[string]*WebSession, error) {
	out := make(map[string]*WebSession)
	raw, err := os.ReadFile(webSessionsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	var f webSessionsFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	for _, s := range f.Sessions {
		if s == nil || !relayproto.IsLowerHex(s.WebSessionID, 32) || !relayproto.IsLowerHex(s.GatewayFP, 64) {
			continue
		}
		// Drop very old expired/revoked tombstones on load.
		if !now.Before(s.ExpiresAt) && now.Sub(s.ExpiresAt) > webSessionRetainHistory {
			continue
		}
		if s.Revoked && !s.RevokedAt.IsZero() && now.Sub(s.RevokedAt) > webSessionRetainHistory {
			continue
		}
		cp := *s
		out[cp.WebSessionID] = &cp
	}
	return out, nil
}

func saveWebSessionsMapLocked(m map[string]*WebSession) error {
	now := time.Now().UTC()
	list := make([]*WebSession, 0, len(m))
	for _, s := range m {
		if s == nil {
			continue
		}
		if !now.Before(s.ExpiresAt) && now.Sub(s.ExpiresAt) > webSessionRetainHistory {
			continue
		}
		if s.Revoked && !s.RevokedAt.IsZero() && now.Sub(s.RevokedAt) > webSessionRetainHistory {
			continue
		}
		cp := *s
		list = append(list, &cp)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	raw, err := json.MarshalIndent(webSessionsFile{
		Version:  1,
		Sessions: list,
	}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(webSessionsPath(), append(raw, '\n'))
}

func revokeWebSessionsByDeviceOfflineLocked(deviceFP string, now time.Time) error {
	if deviceFP == "" {
		return nil
	}
	m, err := loadWebSessionsMapLocked()
	if err != nil {
		return err
	}
	changed := false
	for _, ws := range m {
		if ws != nil && ws.IssuedByDeviceFP == deviceFP && !ws.Revoked {
			ws.Revoked = true
			ws.RevokedAt = now
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return saveWebSessionsMapLocked(m)
}

func loadWebSessionsOffline(includeInactive bool) ([]WebSessionView, error) {
	var out []WebSessionView
	err := withRelayStoreLock(func() error {
		devs, derr := loadAuthorizedDevicesMapLocked()
		if derr != nil {
			return derr
		}
		m, lerr := loadWebSessionsMapLocked()
		if lerr != nil {
			return lerr
		}
		now := time.Now().UTC()
		out = make([]WebSessionView, 0, len(m))
		for _, ws := range m {
			if ws == nil {
				continue
			}
			issuer := devs[ws.IssuedByDeviceFP]
			issuerActive := issuer != nil && !issuer.Revoked
			active := !ws.Revoked && now.Before(ws.ExpiresAt) && issuerActive
			if !includeInactive && !active {
				continue
			}
			out = append(out, toWebSessionView(ws, false))
		}
		sort.Slice(out, func(i, j int) bool {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		})
		return nil
	})
	return out, err
}

func revokeWebSessionOffline(idOrPrefix string, revokeAll bool) (int, error) {
	q := strings.ToLower(strings.TrimSpace(idOrPrefix))
	if !revokeAll && q == "" {
		return 0, errors.New("empty web session id")
	}
	revokedCount := 0
	err := withRelayStoreLock(func() error {
		m, lerr := loadWebSessionsMapLocked()
		if lerr != nil {
			return lerr
		}
		now := time.Now().UTC()
		matched := false
		if revokeAll {
			for _, ws := range m {
				if ws != nil && !ws.Revoked {
					ws.Revoked = true
					ws.RevokedAt = now
					revokedCount++
				}
			}
			matched = true
		} else {
			for _, ws := range m {
				if ws == nil {
					continue
				}
				if ws.WebSessionID == q || (len(q) >= 8 && strings.HasPrefix(ws.WebSessionID, q)) {
					matched = true
					if !ws.Revoked {
						ws.Revoked = true
						ws.RevokedAt = now
						revokedCount++
					}
					break
				}
			}
		}
		if !matched {
			return errWebSessionNotFound
		}
		if revokedCount == 0 {
			return nil
		}
		return saveWebSessionsMapLocked(m)
	})
	return revokedCount, err
}

// --- RelayManager Web Session Authorization, Tunnel Serving & Lifecycle ---

func (m *RelayManager) authorizedWebSessionByGWFPLocked(gwFP string, now time.Time) *WebSession {
	if m.stopped || !relayproto.IsLowerHex(gwFP, 64) {
		return nil
	}
	sid, ok := m.webSessionsByGWFP[gwFP]
	if !ok || sid == "" {
		return nil
	}
	return m.authorizedWebSessionByIDAndGWFPLocked(sid, gwFP, now)
}

func (m *RelayManager) authorizedWebSessionByIDAndGWFPLocked(webSessionID, gwFP string, now time.Time) *WebSession {
	if m.stopped || !relayproto.IsLowerHex(webSessionID, 32) || !relayproto.IsLowerHex(gwFP, 64) {
		return nil
	}
	ws := m.webSessions[webSessionID]
	if ws == nil || ws.Revoked || !now.Before(ws.ExpiresAt) {
		return nil
	}
	if subtle.ConstantTimeCompare([]byte(ws.GatewayFP), []byte(gwFP)) != 1 {
		return nil
	}
	// Cascade trust check: the issuing mobile device MUST still be authorized.
	if m.isAuthorizedLocked(ws.IssuedByDeviceFP) == nil {
		return nil
	}
	return ws
}

// IsWebSessionAuthorized atomically verifies under authMu that (webSessionID, gwFP) maps
// to a live, non-revoked, non-expired WebSession whose issuing mobile device is still authorized.
func (m *RelayManager) IsWebSessionAuthorized(webSessionID, gwFP string) bool {
	if m == nil {
		return false
	}
	m.authMu.Lock()
	defer m.authMu.Unlock()
	return m.authorizedWebSessionByIDAndGWFPLocked(webSessionID, gwFP, m.now()) != nil
}

func (m *RelayManager) handleWebMuxConn(tlsConn *tls.Conn, ws *websocket.Conn, cancel context.CancelFunc, gwFP, webSessionID string, expectedEpoch uint64) {
	sess, err := yamux.Server(tlsConn, relayproto.DefaultYamuxConfig())
	if err != nil {
		cancel()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
		return
	}

	aws := &activeWebSession{
		webSessionID: webSessionID,
		gatewayFP:    gwFP,
		sess:         sess,
		tlsConn:      tlsConn,
		outerWS:      ws,
		cancel:       cancel,
		createdAt:    m.now(),
	}

	// Atomic post-handshake re-check + registration under authMu (eliminates revoke/stop TOCTOU).
	var evicted []*activeWebSession
	m.authMu.Lock()
	if m.stopped || m.sessionEpoch != expectedEpoch {
		m.authMu.Unlock()
		aws.closeAll()
		return
	}
	wsRec := m.authorizedWebSessionByIDAndGWFPLocked(webSessionID, gwFP, m.now())
	if wsRec == nil {
		m.authMu.Unlock()
		aws.closeAll()
		return
	}
	wsRec.LastSeenAt = m.now().UTC()

	if m.activeWebSessions == nil {
		m.activeWebSessions = make(map[string]map[*activeWebSession]struct{})
	}
	maxWeb := m.maxWebTotal
	if maxWeb <= 0 {
		maxWeb = defaultMaxWebTotal
	}
	set := m.activeWebSessions[webSessionID]
	if set == nil {
		set = make(map[*activeWebSession]struct{})
		m.activeWebSessions[webSessionID] = set
	}
	// Evict oldest duplicate tunnel for the same webSessionID first (e.g. fast lazy reconnect).
	for len(set) >= maxWebConnsPerSession || (m.activeWebTotal >= maxWeb && len(set) > 0) {
		var oldest *activeWebSession
		for cur := range set {
			if oldest == nil || cur.createdAt.Before(oldest.createdAt) {
				oldest = cur
			}
		}
		if oldest == nil {
			break
		}
		delete(set, oldest)
		if m.activeWebTotal > 0 {
			m.activeWebTotal--
		}
		evicted = append(evicted, oldest)
	}
	if m.activeWebTotal >= maxWeb {
		if len(set) == 0 {
			delete(m.activeWebSessions, webSessionID)
		}
		m.authMu.Unlock()
		for _, old := range evicted {
			old.closeAll()
		}
		aws.closeAll()
		return
	}
	set[aws] = struct{}{}
	m.activeWebTotal++
	m.authMu.Unlock()

	for _, old := range evicted {
		old.closeAll()
	}

	defer func() {
		m.authMu.Lock()
		if curSet := m.activeWebSessions[webSessionID]; curSet != nil {
			if _, ok := curSet[aws]; ok {
				delete(curSet, aws)
				if m.activeWebTotal > 0 {
					m.activeWebTotal--
				}
			}
			if len(curSet) == 0 {
				delete(m.activeWebSessions, webSessionID)
			}
		}
		m.authMu.Unlock()
		aws.closeAll()
	}()

	for {
		stream, err := sess.AcceptStream()
		if err != nil {
			return
		}
		rc := &relayStreamConn{
			Conn:         stream,
			transport:    RelayTransportWeb,
			webSessionID: webSessionID,
			gatewayFP:    gwFP,
		}
		if !m.chanLn.Enqueue(rc) {
			return
		}
	}
}

// WebSessionGrantRequest is the mobile -> PC JSON payload for POST /_iflyterm/web-session/grant.
type WebSessionGrantRequest struct {
	WebSessionID      string `json:"web_session_id,omitempty"`
	LoginID           string `json:"login_id"`
	GatewayHost       string `json:"gateway_host"`
	GWFP              string `json:"gw_fp"`
	Mode              string `json:"mode,omitempty"`
	TTLSec            int64  `json:"ttl_sec,omitempty"`
	IdleTimeoutSec    int64  `json:"idle_timeout_sec,omitempty"`
	SessionCookieOnly *bool  `json:"session_cookie_only,omitempty"`
	BrowserSummary    string `json:"browser_summary,omitempty"`
	BrowserLabel      string `json:"browser_label,omitempty"`
	ClientIPMasked    string `json:"client_ip_masked,omitempty"`
	IPMasked          string `json:"ip_masked,omitempty"`
}

// WebSessionGrantResponse is returned by PC on POST /_iflyterm/web-session/grant.
type WebSessionGrantResponse struct {
	OK                bool   `json:"ok"`
	WebSessionID      string `json:"web_session_id"`
	NodeID            string `json:"node_id"`
	PCName            string `json:"pc_name"`
	PCFP              string `json:"pc_fp"`
	ExpiresAt         int64  `json:"expires_at"`
	IdleTimeoutSec    int64  `json:"idle_timeout_sec"`
	SessionCookieOnly bool   `json:"session_cookie_only"`
	Mode              string `json:"mode"`
	PCGrantSig        string `json:"pc_grant_sig"`
}

func validateGatewayHostParam(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n\x00/\\?#@") || strings.Contains(trimmed, "://") {
		return "", errors.New("invalid gateway_host")
	}
	canon := relayproto.CanonicalHost(trimmed)
	if canon == "" || strings.ContainsAny(canon, " \t\r\n\x00/\\?#@") {
		return "", errors.New("invalid gateway_host")
	}
	return canon, nil
}

// GrantWebSession validates a mobile-authorized grant request, persists WebSession (0600),
// and signs the Ed25519 pc_grant_sig receipt matching relayproto.VerifyWebGrantSig.
func (m *RelayManager) GrantWebSession(auth RelayAuthContext, req WebSessionGrantRequest) (*WebSessionGrantResponse, int, error) {
	if !auth.IsMobileMTLS() {
		return nil, http.StatusForbidden, errors.New("mobile mTLS required")
	}
	if !relayproto.IsLowerHex(req.LoginID, 32) {
		return nil, http.StatusBadRequest, errors.New("invalid login_id")
	}
	if !relayproto.IsLowerHex(req.GWFP, 64) {
		return nil, http.StatusBadRequest, errors.New("invalid gw_fp")
	}
	gatewayHost, err := validateGatewayHostParam(req.GatewayHost)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	sessionCookieOnly := true
	switch mode {
	case "", "temp", "temporary":
		mode = "temp"
		if req.SessionCookieOnly != nil && !*req.SessionCookieOnly {
			mode = "trust"
			sessionCookieOnly = false
		}
	case "trust", "trusted":
		mode = "trust"
		sessionCookieOnly = false
		if req.SessionCookieOnly != nil {
			sessionCookieOnly = *req.SessionCookieOnly
		}
	default:
		return nil, http.StatusBadRequest, errors.New("invalid mode")
	}

	ttlSec := req.TTLSec
	if ttlSec == 0 {
		if mode == "temp" {
			ttlSec = defaultTempWebTTLSec
		} else {
			ttlSec = defaultTrustWebTTLSec
		}
	}
	if ttlSec < 1 || ttlSec > maxWebSessionTTLSec {
		return nil, http.StatusBadRequest, errors.New("ttl_sec out of allowed range (1..604800)")
	}

	idleSec := req.IdleTimeoutSec
	if mode == "temp" {
		if idleSec <= 0 || idleSec > defaultTempWebIdleSec {
			idleSec = defaultTempWebIdleSec
		}
	} else {
		if idleSec <= 0 || idleSec > defaultTrustWebIdleSec {
			idleSec = defaultTrustWebIdleSec
		}
	}

	webSessionID := strings.TrimSpace(req.WebSessionID)
	if webSessionID == "" {
		var rerr error
		webSessionID, rerr = relayproto.RandomHex(16)
		if rerr != nil {
			return nil, http.StatusInternalServerError, errors.New("failed to generate web_session_id")
		}
	} else if !relayproto.IsLowerHex(webSessionID, 32) {
		return nil, http.StatusBadRequest, errors.New("invalid web_session_id")
	}

	browserRaw := req.BrowserSummary
	if strings.TrimSpace(browserRaw) == "" {
		browserRaw = req.BrowserLabel
	}
	browserSummary := relayproto.SanitizeMetadata(browserRaw, 128)
	if browserSummary == "" {
		browserSummary = "Desktop Browser"
	}
	ipRaw := req.ClientIPMasked
	if strings.TrimSpace(ipRaw) == "" {
		ipRaw = req.IPMasked
	}
	clientIPMasked := relayproto.SanitizeMetadata(ipRaw, 64)

	m.authMu.Lock()
	defer m.authMu.Unlock()

	if m.stopped {
		return nil, http.StatusServiceUnavailable, errors.New("relay manager stopped")
	}
	dev := m.isAuthorizedLocked(auth.MobileDeviceFP)
	if dev == nil {
		return nil, http.StatusForbidden, errors.New("mobile device not authorized or revoked")
	}

	if m.webSessions == nil {
		m.webSessions = make(map[string]*WebSession)
	}
	if m.webSessionsByGWFP == nil {
		m.webSessionsByGWFP = make(map[string]string)
	}

	now := m.now().UTC()
	// Prune expired mappings from webSessionsByGWFP and count active sessions.
	activeCount := 0
	for sid, existing := range m.webSessions {
		if existing == nil {
			delete(m.webSessions, sid)
			continue
		}
		if existing.Revoked || !now.Before(existing.ExpiresAt) {
			if m.webSessionsByGWFP[existing.GatewayFP] == sid {
				delete(m.webSessionsByGWFP, existing.GatewayFP)
			}
			continue
		}
		activeCount++
	}
	if activeCount >= maxPersistedWebSessions {
		return nil, http.StatusTooManyRequests, errors.New("active web sessions limit reached")
	}
	if _, exists := m.webSessions[webSessionID]; exists {
		return nil, http.StatusConflict, errors.New("web_session_id already exists")
	}
	if existingSID, dupFP := m.webSessionsByGWFP[req.GWFP]; dupFP && existingSID != "" {
		return nil, http.StatusConflict, errors.New("gw_fp already bound to an active session")
	}

	expiresAt := now.Add(time.Duration(ttlSec) * time.Second).Truncate(time.Second)
	expiresUnix := expiresAt.Unix()

	sig, err := relayproto.SignWebGrant(
		m.id.PrivateKey,
		gatewayHost,
		m.id.NodeID,
		m.id.SPKIFP,
		req.LoginID,
		webSessionID,
		req.GWFP,
		expiresUnix,
	)
	if err != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("sign web grant: %w", err)
	}

	ws := &WebSession{
		WebSessionID:       webSessionID,
		LoginID:            req.LoginID,
		GatewayHost:        gatewayHost,
		GatewayFP:          req.GWFP,
		Mode:               mode,
		SessionCookieOnly:  sessionCookieOnly,
		IdleTimeoutSec:     idleSec,
		BrowserSummary:     browserSummary,
		ClientIPMasked:     clientIPMasked,
		IssuedByDeviceID:   dev.DeviceID,
		IssuedByDeviceFP:   dev.DeviceFP,
		IssuedByDeviceName: dev.DeviceName,
		CreatedAt:          now,
		ExpiresAt:          expiresAt,
	}
	m.webSessions[webSessionID] = ws
	m.webSessionsByGWFP[req.GWFP] = webSessionID

	saveErr := withRelayStoreLock(func() error {
		return saveWebSessionsMapLocked(m.webSessions)
	})
	if saveErr != nil {
		delete(m.webSessions, webSessionID)
		delete(m.webSessionsByGWFP, req.GWFP)
		return nil, http.StatusInternalServerError, saveErr
	}

	return &WebSessionGrantResponse{
		OK:                true,
		WebSessionID:      webSessionID,
		NodeID:            m.id.NodeID,
		PCName:            m.pcName,
		PCFP:              m.id.SPKIFP,
		ExpiresAt:         expiresUnix,
		IdleTimeoutSec:    idleSec,
		SessionCookieOnly: sessionCookieOnly,
		Mode:              mode,
		PCGrantSig:        sig,
	}, http.StatusOK, nil
}

// ListWebSessions returns sanitized WebSession views sorted newest-first.
// When includeInactive is false, only active, non-revoked, non-expired sessions whose
// issuing mobile device is still authorized are returned.
func (m *RelayManager) ListWebSessions(includeInactive bool) []WebSessionView {
	m.authMu.Lock()
	defer m.authMu.Unlock()
	now := m.now().UTC()
	out := make([]WebSessionView, 0, len(m.webSessions))
	for _, ws := range m.webSessions {
		if ws == nil {
			continue
		}
		active := !ws.Revoked && now.Before(ws.ExpiresAt) && m.isAuthorizedLocked(ws.IssuedByDeviceFP) != nil
		if !includeInactive && !active {
			continue
		}
		connected := len(m.activeWebSessions[ws.WebSessionID]) > 0
		out = append(out, toWebSessionView(ws, connected))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

// RevokeWebSession revokes a single web session by exact ID or >=8-char prefix, persists
// web_sessions.json, and IMMEDIATELY terminates all active tunnels for that session.
func (m *RelayManager) RevokeWebSession(idOrPrefix string) (int, error) {
	q := strings.ToLower(strings.TrimSpace(idOrPrefix))
	if q == "" {
		return 0, errors.New("empty web_session_id")
	}

	var toClose []*activeWebSession
	var target *WebSession
	changed := false

	m.authMu.Lock()
	now := m.now().UTC()
	for _, ws := range m.webSessions {
		if ws == nil {
			continue
		}
		if ws.WebSessionID == q || (len(q) >= 8 && strings.HasPrefix(ws.WebSessionID, q)) {
			target = ws
			break
		}
	}
	if target == nil {
		m.authMu.Unlock()
		return 0, errWebSessionNotFound
	}
	if !target.Revoked {
		target.Revoked = true
		target.RevokedAt = now
		changed = true
	}
	if m.webSessionsByGWFP[target.GatewayFP] == target.WebSessionID {
		delete(m.webSessionsByGWFP, target.GatewayFP)
	}
	if changed {
		saveErr := withRelayStoreLock(func() error {
			return saveWebSessionsMapLocked(m.webSessions)
		})
		if saveErr != nil {
			m.authMu.Unlock()
			return 0, saveErr
		}
	}
	if set := m.activeWebSessions[target.WebSessionID]; len(set) > 0 {
		for aws := range set {
			toClose = append(toClose, aws)
		}
		m.activeWebTotal -= len(set)
		if m.activeWebTotal < 0 {
			m.activeWebTotal = 0
		}
		delete(m.activeWebSessions, target.WebSessionID)
	}
	m.authMu.Unlock()

	for _, aws := range toClose {
		aws.closeAll()
	}
	if changed {
		return 1, nil
	}
	return 0, nil
}

// RevokeAllWebSessions revokes every non-revoked web session, persists web_sessions.json,
// and IMMEDIATELY terminates all active web tunnels.
func (m *RelayManager) RevokeAllWebSessions() (int, error) {
	var toClose []*activeWebSession
	revokedCount := 0

	m.authMu.Lock()
	now := m.now().UTC()
	for sid, ws := range m.webSessions {
		if ws != nil && !ws.Revoked {
			ws.Revoked = true
			ws.RevokedAt = now
			if m.webSessionsByGWFP[ws.GatewayFP] == sid {
				delete(m.webSessionsByGWFP, ws.GatewayFP)
			}
			revokedCount++
		}
	}
	if revokedCount > 0 {
		saveErr := withRelayStoreLock(func() error {
			return saveWebSessionsMapLocked(m.webSessions)
		})
		if saveErr != nil {
			m.authMu.Unlock()
			return 0, saveErr
		}
	}
	for sid, set := range m.activeWebSessions {
		for aws := range set {
			toClose = append(toClose, aws)
		}
		delete(m.activeWebSessions, sid)
	}
	m.activeWebTotal = 0
	m.authMu.Unlock()

	for _, aws := range toClose {
		aws.closeAll()
	}
	return revokedCount, nil
}

// --- PC-Side Fail-Closed Web Gateway High-Risk Route Denylist (Defense-in-Depth §4.4) ---

func hasCleanPathSegmentPrefix(cleanPath, prefix string) bool {
	return cleanPath == prefix || strings.HasPrefix(cleanPath, prefix+"/")
}

// isWebGatewayBlockedPCRoute enforces PC-side Fail-Closed 403 blocking for high-risk routes
// whenever a request arrives over a temporary RelayTransportWeb tunnel (defense-in-depth alongside
// the relay Web gateway edge denylist).
func isWebGatewayBlockedPCRoute(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return true
	}
	raw := r.URL.Path
	rawEsc := r.URL.EscapedPath()
	lowerRaw := strings.ToLower(raw + " " + rawEsc)
	if strings.Contains(lowerRaw, "..") ||
		strings.Contains(lowerRaw, "\\") ||
		strings.Contains(lowerRaw, "%2e") ||
		strings.Contains(lowerRaw, "%2f") ||
		strings.Contains(lowerRaw, "%5c") {
		return true
	}

	p := strings.ToLower(path.Clean("/" + raw))
	blockedPrefixes := []string{
		"/_iflyterm",
		"/api/agy/hook",
		"/api/agy/internal",
		"/api/agy/auto-retry/config",
		"/api/fs/complete",
		"/api/local",
		"/api/voice/config",
		"/api/voice/habits",
		"/api/voice/profile",
		"/api/voice/rules",
		"/api/voice/agent-profiles",
		"/api/voice/import-agent",
		"/api/voice/import-pi",
		"/api/voice/memory/export",
		"/api/voice/memory/import",
		"/api/diag",
		"/api/astudio/launch",
		"/api/astudio/auth/bearer",
		"/api/astudio/select-device",
		"/api/astudio/logout",
		"/api/server/upgrade",
		"/api/sessions/open-terminal",
		"/api/fed/hosts/alias",
		"/api/fed/hosts/revoke",
		"/api/fed/lockdown",
		"/api/fed/send",
	}
	for _, pfx := range blockedPrefixes {
		if hasCleanPathSegmentPrefix(p, pfx) {
			return true
		}
	}
	if strings.HasPrefix(p, "/api/voice/import-") {
		return true
	}
	if strings.HasPrefix(p, "/api/fed/turns/") && strings.HasSuffix(p, "/takeover") {
		return true
	}
	if strings.HasPrefix(p, "/api/fed/reqs/") && strings.HasSuffix(p, "/cancel") {
		return true
	}
	// Fail-Closed: block ALL non-GET/HEAD write methods under /api/fed/* (incl. exposures write/delete).
	if hasCleanPathSegmentPrefix(p, "/api/fed") && r.Method != http.MethodGet && r.Method != http.MethodHead {
		return true
	}
	return false
}

// --- Mobile-Only PC Internal Signaling HTTP Handlers (/_iflyterm/web-session/*) ---

func decodeStrictWebSessionJSON(body []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("unexpected trailing json")
	}
	return nil
}

func handleRelayWebSessionGrant(relayMgr *RelayManager, w http.ResponseWriter, r *http.Request) {
	auth, ok := validateMobileInternalRequest(relayMgr, w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWebSessionReqBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeP2PJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
				"ok":    false,
				"code":  "payload_too_large",
				"error": "request body exceeds limit",
			})
			return
		}
		writeP2PJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"code":  "bad_request",
			"error": "failed to read request body",
		})
		return
	}
	var req WebSessionGrantRequest
	if err := decodeStrictWebSessionJSON(body, &req); err != nil {
		writeP2PJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"code":  "bad_request",
			"error": "invalid grant json",
		})
		return
	}

	resp, status, gerr := relayMgr.GrantWebSession(auth, req)
	if gerr != nil {
		writeP2PJSON(w, status, map[string]any{
			"ok":    false,
			"code":  "grant_failed",
			"error": gerr.Error(),
		})
		return
	}
	writeP2PJSON(w, http.StatusOK, resp)
}

func handleRelayWebSessionList(relayMgr *RelayManager, w http.ResponseWriter, r *http.Request) {
	if _, ok := validateMobileInternalRequest(relayMgr, w, r); !ok {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	sessions := relayMgr.ListWebSessions(false)
	writeP2PJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"sessions": sessions,
	})
}

func handleRelayWebSessionRevoke(relayMgr *RelayManager, w http.ResponseWriter, r *http.Request) {
	if _, ok := validateMobileInternalRequest(relayMgr, w, r); !ok {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWebSessionReqBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeP2PJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
				"ok":    false,
				"code":  "payload_too_large",
				"error": "request body exceeds limit",
			})
			return
		}
		writeP2PJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"code":  "bad_request",
			"error": "failed to read request body",
		})
		return
	}
	var req struct {
		WebSessionID string `json:"web_session_id,omitempty"`
		All          bool   `json:"all,omitempty"`
	}
	if err := decodeStrictWebSessionJSON(body, &req); err != nil {
		writeP2PJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"code":  "bad_request",
			"error": "invalid revoke json",
		})
		return
	}
	if !req.All && strings.TrimSpace(req.WebSessionID) == "" {
		writeP2PJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"code":  "bad_request",
			"error": "web_session_id or all=true is required",
		})
		return
	}

	var count int
	var rerr error
	if req.All {
		count, rerr = relayMgr.RevokeAllWebSessions()
	} else {
		count, rerr = relayMgr.RevokeWebSession(req.WebSessionID)
	}
	if rerr != nil {
		status := http.StatusInternalServerError
		code := "revoke_failed"
		if errors.Is(rerr, errWebSessionNotFound) {
			status = http.StatusNotFound
			code = "not_found"
		}
		writeP2PJSON(w, status, map[string]any{
			"ok":    false,
			"code":  code,
			"error": rerr.Error(),
		})
		return
	}
	writeP2PJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"revoked_count": count,
	})
}

// --- CLI: iflyterm web-sessions list|revoke <id|--all> ---

func printWebSessionsUsage(w io.Writer) {
	fmt.Fprintln(w, "用法:")
	fmt.Fprintln(w, "  iflyterm web-sessions list [--all] [--json]   列出当前活跃公网网页授权会话")
	fmt.Fprintln(w, "  iflyterm web-sessions revoke <id|--all>       撤销指定或全部公网网页会话并立即断开隧道")
}

func runWebSessionsCLI(args []string) int {
	if len(args) == 0 {
		printWebSessionsUsage(os.Stdout)
		return 1
	}
	if hasHelpFlag(args) {
		printWebSessionsUsage(os.Stdout)
		return 0
	}
	switch args[0] {
	case "list", "ls":
		asJSON := false
		includeAll := false
		for _, a := range args[1:] {
			switch a {
			case "--json":
				asJSON = true
			case "--all":
				includeAll = true
			}
		}
		var sessions []WebSessionView
		if _, alive := readLiveAdminInfo(); alive {
			q := "/admin/web-sessions/list"
			if includeAll {
				q += "?all=1"
			}
			var resp struct {
				Sessions []WebSessionView `json:"sessions"`
			}
			if _, err := callRelayAdmin(http.MethodGet, q, nil, &resp, 5*time.Second); err != nil {
				fmt.Fprintf(os.Stderr, "查询公网网页会话失败: %v\n", err)
				return 1
			}
			sessions = resp.Sessions
		} else {
			var err error
			sessions, err = loadWebSessionsOffline(includeAll)
			if err != nil {
				fmt.Fprintf(os.Stderr, "读取网页会话文件失败: %v\n", err)
				return 1
			}
		}
		if asJSON {
			b, _ := json.MarshalIndent(sessions, "", "  ")
			fmt.Println(string(b))
			return 0
		}
		fmt.Printf("网页会话文件: %s\n", webSessionsPath())
		if len(sessions) == 0 {
			fmt.Println("暂无活跃的公网网页授权会话。")
			return 0
		}
		fmt.Printf("%-14s %-8s %-6s %-20s %-18s %-19s\n", "会话ID", "状态", "模式", "网关域名", "浏览器/IP", "过期时间")
		fmt.Println(strings.Repeat("-", 96))
		now := time.Now()
		for _, s := range sessions {
			st := "活跃"
			if s.Revoked {
				st = "已撤销"
			} else if !now.Before(s.ExpiresAt) {
				st = "已过期"
			} else if s.Connected {
				st = "在线"
			}
			sidShort := s.WebSessionID
			if len(sidShort) > 12 {
				sidShort = sidShort[:12]
			}
			client := s.ClientIPMasked
			if client == "" {
				client = s.BrowserSummary
			}
			if len(client) > 18 {
				client = client[:18]
			}
			fmt.Printf("%-14s %-8s %-6s %-20s %-18s %-19s\n",
				sidShort, st, s.Mode, s.GatewayHost, client, s.ExpiresAt.Local().Format("2006-01-02 15:04:05"))
		}
		return 0

	case "revoke", "rm":
		if len(args) < 2 || strings.TrimSpace(args[1]) == "" {
			fmt.Fprintln(os.Stderr, "用法: iflyterm web-sessions revoke <web_session_id|--all>")
			return 1
		}
		target := strings.TrimSpace(args[1])
		revokeAll := target == "--all" || target == "-a"
		if _, alive := readLiveAdminInfo(); alive {
			payload := map[string]any{}
			if revokeAll {
				payload["all"] = true
			} else {
				payload["web_session_id"] = target
			}
			var resp struct {
				OK           bool `json:"ok"`
				RevokedCount int  `json:"revoked_count"`
			}
			if _, err := callRelayAdmin(http.MethodPost, "/admin/web-sessions/revoke", payload, &resp, 8*time.Second); err != nil {
				fmt.Fprintf(os.Stderr, "撤销网页会话失败: %v\n", err)
				return 1
			}
			if revokeAll {
				fmt.Printf("已撤销全部公网网页会话（共 %d 条），并立即断开对应活跃隧道。\n", resp.RevokedCount)
			} else {
				fmt.Printf("已撤销网页会话 %s（共 %d 条），并立即断开其活跃隧道。\n", target, resp.RevokedCount)
			}
			return 0
		}
		count, err := revokeWebSessionOffline(target, revokeAll)
		if err != nil {
			fmt.Fprintf(os.Stderr, "撤销网页会话失败: %v\n", err)
			return 1
		}
		fmt.Printf("已撤销 %d 条公网网页会话（当前 web 守护进程未运行，已更新 %s）。\n", count, webSessionsPath())
		return 0

	default:
		fmt.Fprintf(os.Stderr, "未知子命令: web-sessions %s\n", args[0])
		return 1
	}
}
