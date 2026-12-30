package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	astudioDefaultWechatSSOBase   = "https://sso.xfyun.cn/"
	astudioDefaultAuthBase        = "https://agent.xfyun.cn/xingchen-studio/"
	astudioDefaultDispatchAPIBase = "https://astudio.xf-yun.com"
	astudioDispatchUserAgent      = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	astudioWechatQRAlphabet  = "ABCDEFGHJKMNPQRSTWXYZabcdefhijkmnprstwxyz2345678"
	astudioWechatQRExpiresMs = 60_000
	astudioHTTPTimeout       = 15 * time.Second
	astudioJWTLeewaySec      = 120
)

var (
	astudioDeviceIDRe     = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	astudioWechatFDRe     = regexp.MustCompile(`^[A-Za-z0-9]{8}$`)
	astudioRemoteURLRe    = regexp.MustCompile(`^/r/([A-Za-z0-9_-]{1,64})/?$`)
	astudioSecretParam    = regexp.MustCompile(`(?i)(authorization|route_token|ssoSessionId|sso_sessionid|token)=([^&\s"']+)`)
	astudioBearerSecretRe = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+`)
	astudioJWTSecretRe    = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
)

var errAStudioUnauthorized = errors.New("AStudio credential unauthorized (401)")

// sanitizeAStudioErrorText strips sensitive query parameters (such as authorization JWTs
// and route_token), Bearer tokens, and bare JWTs from any error string before storing or returning it.
func sanitizeAStudioErrorText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = astudioSecretParam.ReplaceAllString(s, "$1=[REDACTED]")
	s = astudioBearerSecretRe.ReplaceAllString(s, "Bearer [REDACTED]")
	s = astudioJWTSecretRe.ReplaceAllString(s, "[REDACTED_JWT]")
	return s
}

// sanitizeAStudioURLError strips raw query strings from *url.Error wrappers and redacts
// any secret-bearing query params in the resulting error message.
func sanitizeAStudioURLError(prefix string, err error) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue != nil {
		safeURL := ue.URL
		if parsed, perr := url.Parse(ue.URL); perr == nil && parsed != nil {
			parsed.RawQuery = ""
			parsed.Fragment = ""
			safeURL = parsed.String()
		} else {
			safeURL = sanitizeAStudioErrorText(safeURL)
		}
		inner := ""
		if ue.Err != nil {
			inner = sanitizeAStudioErrorText(ue.Err.Error())
		}
		if prefix != "" {
			return fmt.Errorf("%s (%s %s): %s", prefix, ue.Op, safeURL, inner)
		}
		return fmt.Errorf("%s %s: %s", ue.Op, safeURL, inner)
	}
	msg := sanitizeAStudioErrorText(err.Error())
	if prefix != "" {
		return fmt.Errorf("%s: %s", prefix, msg)
	}
	return errors.New(msg)
}

// AStudioDesktopDevice describes one desktop AStudio host visible under the signed-in Astron account.
type AStudioDesktopDevice struct {
	DeviceID      string `json:"device_id"`
	Name          string `json:"name"`
	Online        bool   `json:"online"`
	RemoteEnabled bool   `json:"remote_enabled"`
	LastOnlineAt  string `json:"last_online_at,omitempty"`
}

// AStudioWechatQRResult is returned when initiating an official WeChat QR login session.
type AStudioWechatQRResult struct {
	FD           string `json:"fd"`
	ImageURL     string `json:"image_url"`
	ImageDataURL string `json:"image_data_url,omitempty"`
	ExpiresInMs  int    `json:"expires_in_ms"`
}

// AStudioWechatAccountChoice represents one Astron account bound to the scanned WeChat profile.
type AStudioWechatAccountChoice struct {
	AccountID    string `json:"account_id"`
	Username     string `json:"username,omitempty"`
	SSOSessionID string `json:"-"`
}

// AStudioWechatPollResult is returned when polling WeChat QR login progress.
type AStudioWechatPollResult struct {
	Status   string                       `json:"status"` // "pending" | "unbound" | "select_account" | "authenticated"
	Avatar   string                       `json:"avatar,omitempty"`
	Accounts []AStudioWechatAccountChoice `json:"accounts,omitempty"`
	Summary  *AStudioStatusSummary        `json:"summary,omitempty"`
	Devices  []AStudioDesktopDevice       `json:"devices,omitempty"`
}

// AStudioStatusSummary is the sanitized status payload exposed to Web Chat, Android, and CLI.
// It never contains bearer tokens, SSO session IDs, or cookies.
type AStudioStatusSummary struct {
	Configured            bool                   `json:"configured"`
	SignedIn              bool                   `json:"signed_in"`
	UID                   string                 `json:"uid,omitempty"`
	DisplayName           string                 `json:"display_name,omitempty"`
	MaskedAccount         string                 `json:"masked_account,omitempty"`
	VisitorDeviceID       string                 `json:"visitor_device_id,omitempty"`
	TargetDeviceID        string                 `json:"target_device_id,omitempty"`
	TargetDeviceName      string                 `json:"target_device_name,omitempty"`
	Connected             bool                   `json:"connected"`
	DesktopOnline         bool                   `json:"desktop_online"`
	SessionCount          int                    `json:"session_count"`
	LastError             string                 `json:"last_error,omitempty"`
	Devices               []AStudioDesktopDevice `json:"devices,omitempty"`
	LocalInstalled        bool                   `json:"local_installed"`
	LocalRunning          bool                   `json:"local_running"`
	LocalVersion          string                 `json:"local_version,omitempty"`
	LocalVersionSupported bool                   `json:"local_version_supported"`
	Available             bool                   `json:"available"`
	CanLaunch             bool                   `json:"can_launch"`
}

type astudioAuthDisk struct {
	AccountID        string `json:"account_id,omitempty"`
	UID              string `json:"uid,omitempty"`
	DisplayName      string `json:"display_name,omitempty"`
	MaskedAccount    string `json:"masked_account,omitempty"`
	SSOSessionID     string `json:"sso_session_id,omitempty"`
	Token            string `json:"token,omitempty"`
	ModelBearerToken string `json:"model_bearer_token,omitempty"`
	BearerExpiresAt  int64  `json:"bearer_expires_at,omitempty"`
	ClientRandomID   string `json:"client_random_id,omitempty"`
	VisitorDeviceID  string `json:"visitor_device_id,omitempty"`
	TargetDeviceID   string `json:"target_device_id,omitempty"`
	TargetDeviceName string `json:"target_device_name,omitempty"`
	UpdatedAt        string `json:"updated_at,omitempty"`
}

type astudioCachedWechatScan struct {
	Avatar    string
	Accounts  []AStudioWechatAccountChoice
	ExpiresAt time.Time
}

// astudioAuthStore manages Astron authentication, JWT auto-refresh, and Cross-Dispatch HTTP APIs.
type astudioAuthStore struct {
	mu              sync.Mutex
	path            string
	state           astudioAuthDisk
	authEpoch       uint64
	httpClient      *http.Client
	wechatSSOBase   string
	authBase        string
	dispatchAPIBase string
	allowTestQRHost bool
	wechatScans     map[string]astudioCachedWechatScan
	nowFn           func() time.Time
}

func newAStudioAuthStore(path string) *astudioAuthStore {
	if strings.TrimSpace(path) == "" {
		path = filepath.Join(stateRootDir(), "astudio-auth.json")
	}
	s := &astudioAuthStore{
		path:            path,
		httpClient:      &http.Client{Timeout: astudioHTTPTimeout},
		wechatSSOBase:   astudioDefaultWechatSSOBase,
		authBase:        astudioDefaultAuthBase,
		dispatchAPIBase: astudioDefaultDispatchAPIBase,
		wechatScans:     make(map[string]astudioCachedWechatScan),
		nowFn:           time.Now,
	}
	s.loadLocked()
	return s
}

func (s *astudioAuthStore) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func (s *astudioAuthStore) loadLocked() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var disk astudioAuthDisk
	if err := json.Unmarshal(raw, &disk); err != nil {
		return
	}
	s.state = disk
}

func (s *astudioAuthStore) persistLocked() error {
	s.state.UpdatedAt = s.now().UTC().Format(time.RFC3339)
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	if err := atomicWriteFile(s.path, data); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(s.path, 0o600)
	}
	return nil
}

// parseAStudioDeviceID extracts and validates a device ID from either a raw device ID
// (e.g. "device-00000000-...") or a full remote-control URL ("https://astudio.xf-yun.com/r/device-.../").
func parseAStudioDeviceID(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", errors.New("empty AStudio device id or remote URL")
	}
	if strings.Contains(v, "://") {
		u, err := url.Parse(v)
		if err != nil {
			return "", fmt.Errorf("invalid AStudio remote URL: %w", err)
		}
		if !strings.EqualFold(u.Scheme, "https") || !strings.EqualFold(u.Hostname(), "astudio.xf-yun.com") {
			return "", errors.New("AStudio remote URL must use https://astudio.xf-yun.com")
		}
		m := astudioRemoteURLRe.FindStringSubmatch(u.Path)
		if len(m) != 2 {
			return "", errors.New("AStudio remote URL path must match /r/<device_id>/")
		}
		v = m[1]
	}
	if !astudioDeviceIDRe.MatchString(v) {
		return "", fmt.Errorf("invalid AStudio device id %q", v)
	}
	return v, nil
}

func parseAStudioBearerJWT(jwtStr string, expectedUID string, now time.Time) (uid string, exp int64, err error) {
	jwtStr = strings.TrimSpace(jwtStr)
	if jwtStr == "" || len(jwtStr) > 4096 {
		return "", 0, errors.New("invalid bearer token length")
	}
	parts := strings.Split(jwtStr, ".")
	if len(parts) != 3 {
		return "", 0, errors.New("invalid JWT structure")
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", 0, fmt.Errorf("invalid JWT header: %w", err)
	}
	var hdr struct {
		Alg string `json:"alg"`
	}
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil || hdr.Alg != "HS256" {
		return "", 0, errors.New("unexpected JWT algorithm")
	}
	payBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", 0, fmt.Errorf("invalid JWT payload: %w", err)
	}
	var claims struct {
		UID string `json:"uid"`
		IAT int64  `json:"iat"`
		EXP int64  `json:"exp"`
	}
	if err := json.Unmarshal(payBytes, &claims); err != nil {
		return "", 0, fmt.Errorf("invalid JWT claims: %w", err)
	}
	if strings.TrimSpace(claims.UID) == "" || claims.EXP <= claims.IAT {
		return "", 0, errors.New("incomplete JWT claims")
	}
	if expectedUID != "" && claims.UID != expectedUID {
		return "", 0, errors.New("JWT uid mismatch")
	}
	if claims.EXP <= now.Unix() {
		return "", 0, errors.New("bearer token expired")
	}
	return claims.UID, claims.EXP, nil
}

func astudioRandomUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]),
		hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]),
		hex.EncodeToString(b[10:16]),
	)
}

func astudioRandomHex16() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func astudioRandomWechatFD() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	out := make([]byte, 8)
	for i := range b {
		out[i] = astudioWechatQRAlphabet[int(b[i])%len(astudioWechatQRAlphabet)]
	}
	return string(out)
}

func (s *astudioAuthStore) Snapshot() astudioAuthDisk {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *astudioAuthStore) IsSignedIn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return (s.state.AccountID != "" && s.state.SSOSessionID != "") ||
		(s.state.ModelBearerToken != "" && s.state.BearerExpiresAt > s.now().Unix())
}

func (s *astudioAuthStore) TargetDeviceID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.TrimSpace(s.state.TargetDeviceID)
}

func (s *astudioAuthStore) SetTargetDevice(rawIDOrURL, name string) (newID string, changed bool, err error) {
	id, err := parseAStudioDeviceID(rawIDOrURL)
	if err != nil {
		return "", false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed = s.state.TargetDeviceID != id
	s.state.TargetDeviceID = id
	if strings.TrimSpace(name) != "" {
		s.state.TargetDeviceName = strings.TrimSpace(name)
	} else if changed {
		s.state.TargetDeviceName = ""
	}
	if err := s.persistLocked(); err != nil {
		return "", false, err
	}
	return id, changed, nil
}

// SetDirectBearer allows explicitly configuring a user-provided Astron modelBearerToken
// (and optional target device URL/ID) without going through WeChat QR login.
func (s *astudioAuthStore) SetDirectBearer(bearerToken, rawTarget string) error {
	uid, exp, err := parseAStudioBearerJWT(bearerToken, "", s.now())
	if err != nil {
		return err
	}
	var targetID string
	if strings.TrimSpace(rawTarget) != "" {
		targetID, err = parseAStudioDeviceID(rawTarget)
		if err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authEpoch++
	uidChanged := s.state.UID != "" && s.state.UID != uid
	// Clear any previous SSO session fields so refresh never mixes credentials across accounts.
	s.state.AccountID = ""
	s.state.SSOSessionID = ""
	s.state.Token = ""
	s.state.MaskedAccount = ""
	if uidChanged {
		s.state.VisitorDeviceID = ""
		s.state.DisplayName = ""
	}
	s.state.UID = uid
	if s.state.DisplayName == "" {
		s.state.DisplayName = "AStudio 用户"
	}
	s.state.ModelBearerToken = strings.TrimSpace(bearerToken)
	s.state.BearerExpiresAt = exp
	if targetID != "" {
		s.state.TargetDeviceID = targetID
	}
	return s.persistLocked()
}

func (s *astudioAuthStore) Logout() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authEpoch++
	s.state = astudioAuthDisk{
		ClientRandomID: s.state.ClientRandomID,
	}
	return s.persistLocked()
}

func buildAstronCookieHeaderFromCreds(accountID, ssoSessionID, token string) string {
	var parts []string
	if ssoSessionID != "" {
		parts = append(parts, "ssoSessionId="+ssoSessionID)
		parts = append(parts, "sso_sessionid="+ssoSessionID)
	}
	if accountID != "" {
		parts = append(parts, "account_id="+accountID)
	}
	if token == "" {
		token = ssoSessionID
	}
	if token != "" {
		parts = append(parts, "token="+token)
	}
	return strings.Join(parts, "; ")
}

func (s *astudioAuthStore) pruneExpiredWechatScansLocked(now time.Time) {
	for k, v := range s.wechatScans {
		if !now.Before(v.ExpiresAt) {
			delete(s.wechatScans, k)
		}
	}
}

func (s *astudioAuthStore) isAllowedQRImageURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	if s.allowTestQRHost {
		return u.Scheme == "http" || u.Scheme == "https"
	}
	return u.Scheme == "https" && strings.EqualFold(u.Hostname(), "mp.weixin.qq.com")
}

func (s *astudioAuthStore) CreateWechatQR(ctx context.Context) (AStudioWechatQRResult, error) {
	fd := astudioRandomWechatFD()
	base, err := url.Parse(s.wechatSSOBase)
	if err != nil {
		return AStudioWechatQRResult{}, err
	}
	u, err := base.Parse("SSOService/wx/scanlogin/qrcode")
	if err != nil {
		return AStudioWechatQRResult{}, err
	}
	q := u.Query()
	q.Set("fd", fd)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return AStudioWechatQRResult{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return AStudioWechatQRResult{}, sanitizeAStudioURLError("request WeChat QR failed", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	var payload struct {
		Code any    `json:"code"`
		Desc string `json:"desc"`
		Data string `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return AStudioWechatQRResult{}, fmt.Errorf("invalid WeChat QR response (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !isZeroCode(payload.Code) {
		msg := strings.TrimSpace(payload.Desc)
		if msg == "" {
			msg = fmt.Sprintf("WeChat QR request failed (HTTP %d)", resp.StatusCode)
		}
		return AStudioWechatQRResult{}, errors.New(msg)
	}
	imgURL := strings.TrimSpace(payload.Data)
	parsedImg, err := url.Parse(imgURL)
	if err != nil || !s.isAllowedQRImageURL(parsedImg) {
		return AStudioWechatQRResult{}, errors.New("WeChat QR code image URL is invalid")
	}
	dataURL := s.fetchWechatQRDataURL(ctx, imgURL)
	return AStudioWechatQRResult{
		FD:           fd,
		ImageURL:     imgURL,
		ImageDataURL: dataURL,
		ExpiresInMs:  astudioWechatQRExpiresMs,
	}, nil
}

func (s *astudioAuthStore) fetchWechatQRDataURL(ctx context.Context, imgURL string) string {
	qrClient := &http.Client{
		Timeout: astudioHTTPTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 || !s.isAllowedQRImageURL(req.URL) {
				return errors.New("disallowed QR image redirect target")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imgURL, nil)
	if err != nil {
		return ""
	}
	resp, err := qrClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil || len(raw) == 0 {
		return ""
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	switch ct {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		detected := strings.ToLower(http.DetectContentType(raw))
		switch detected {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			ct = detected
		default:
			return ""
		}
	}
	return "data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(raw)
}

func (s *astudioAuthStore) PollWechatQR(ctx context.Context, fd, selectedAccountID string) (AStudioWechatPollResult, error) {
	fd = strings.TrimSpace(fd)
	if !astudioWechatFDRe.MatchString(fd) {
		return AStudioWechatPollResult{}, errors.New("invalid WeChat QR fd token")
	}
	selectedAccountID = strings.TrimSpace(selectedAccountID)

	var cached astudioCachedWechatScan
	var hasCached bool
	now := s.now()
	s.mu.Lock()
	s.pruneExpiredWechatScansLocked(now)
	if selectedAccountID != "" {
		if c, ok := s.wechatScans[fd]; ok && now.Before(c.ExpiresAt) {
			cached = c
			hasCached = true
		}
	}
	s.mu.Unlock()

	if !hasCached {
		base, err := url.Parse(s.wechatSSOBase)
		if err != nil {
			return AStudioWechatPollResult{}, err
		}
		u, err := base.Parse("SSOService/wx/scanlogin/uids")
		if err != nil {
			return AStudioWechatPollResult{}, err
		}
		q := u.Query()
		q.Set("fd", fd)
		u.RawQuery = q.Encode()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return AStudioWechatPollResult{}, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-Requested-With", "XMLHttpRequest")

		resp, err := s.httpClient.Do(req)
		if err != nil {
			return AStudioWechatPollResult{}, sanitizeAStudioURLError("poll WeChat QR failed", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
		var payload struct {
			Code any             `json:"code"`
			Desc string          `json:"desc"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return AStudioWechatPollResult{}, fmt.Errorf("invalid WeChat poll response (HTTP %d)", resp.StatusCode)
		}
		if isNegOneCode(payload.Code) {
			return AStudioWechatPollResult{Status: "pending"}, nil
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 || !isZeroCode(payload.Code) {
			msg := strings.TrimSpace(payload.Desc)
			if msg == "" {
				msg = fmt.Sprintf("WeChat QR poll failed (HTTP %d)", resp.StatusCode)
			}
			return AStudioWechatPollResult{}, errors.New(msg)
		}
		avatar, accounts := parseAStudioWechatScanData(payload.Data, s.wechatSSOBase)
		cached = astudioCachedWechatScan{
			Avatar:    avatar,
			Accounts:  accounts,
			ExpiresAt: s.now().Add(3 * time.Minute),
		}
		if len(accounts) > 1 {
			s.mu.Lock()
			s.pruneExpiredWechatScansLocked(s.now())
			s.wechatScans[fd] = cached
			s.mu.Unlock()
		}
	}

	if len(cached.Accounts) == 0 {
		return AStudioWechatPollResult{
			Status: "unbound",
			Avatar: cached.Avatar,
		}, nil
	}

	var chosen *AStudioWechatAccountChoice
	if selectedAccountID != "" {
		for i := range cached.Accounts {
			if cached.Accounts[i].AccountID == selectedAccountID {
				chosen = &cached.Accounts[i]
				break
			}
		}
	} else if len(cached.Accounts) == 1 {
		chosen = &cached.Accounts[0]
	}

	if chosen == nil {
		return AStudioWechatPollResult{
			Status:   "select_account",
			Avatar:   cached.Avatar,
			Accounts: cached.Accounts,
		}, nil
	}

	if err := s.completeSsoLogin(ctx, *chosen); err != nil {
		return AStudioWechatPollResult{}, err
	}
	s.mu.Lock()
	delete(s.wechatScans, fd)
	s.mu.Unlock()

	if _, err := s.EnsureVisitorDeviceID(ctx); err != nil {
		return AStudioWechatPollResult{}, err
	}
	devices, err := s.QueryDesktopDevices(ctx)
	if err == nil {
		s.autoSelectTargetDevice(devices)
	}
	sum := s.BuildStatusSummary(false, false, 0, "", devices)
	return AStudioWechatPollResult{
		Status:  "authenticated",
		Avatar:  cached.Avatar,
		Summary: &sum,
		Devices: devices,
	}, nil
}

func parseAStudioWechatScanData(raw json.RawMessage, ssoBase string) (string, []AStudioWechatAccountChoice) {
	var data struct {
		HeadImgURL string `json:"headimgurl"`
		InfoList   []struct {
			UID          string `json:"uid"`
			SSOSessionID string `json:"ssoSessionId"`
			SSOURL       string `json:"ssoUrl"`
			Username     string `json:"username"`
		} `json:"infoList"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", nil
	}
	expectedOrigin := ""
	if u, err := url.Parse(ssoBase); err == nil {
		expectedOrigin = u.Scheme + "://" + u.Host
	}
	var out []AStudioWechatAccountChoice
	for _, entry := range data.InfoList {
		uid := strings.TrimSpace(entry.UID)
		ssoID := strings.TrimSpace(entry.SSOSessionID)
		if (uid == "" || ssoID == "") && strings.TrimSpace(entry.SSOURL) != "" {
			if pu, err := url.Parse(strings.TrimSpace(entry.SSOURL)); err == nil {
				origin := pu.Scheme + "://" + pu.Host
				if origin == expectedOrigin && strings.TrimRight(pu.Path, "/") == "/login/setcookies" {
					if uid == "" {
						uid = strings.TrimSpace(pu.Query().Get("account_id"))
					}
					if ssoID == "" {
						ssoID = strings.TrimSpace(pu.Query().Get("ssoSessionId"))
					}
				}
			}
		}
		if uid == "" || ssoID == "" {
			continue
		}
		out = append(out, AStudioWechatAccountChoice{
			AccountID:    uid,
			Username:     strings.TrimSpace(entry.Username),
			SSOSessionID: ssoID,
		})
	}
	return strings.TrimSpace(data.HeadImgURL), out
}

func (s *astudioAuthStore) completeSsoLogin(ctx context.Context, acc AStudioWechatAccountChoice) error {
	// Fetch user info and bearer JWT completely before committing to state so network
	// failures never leave half-populated signed-in state in memory.
	cookie := buildAstronCookieHeaderFromCreds(acc.AccountID, acc.SSOSessionID, acc.SSOSessionID)
	uid, displayName, maskedAccount, err := s.fetchUserInfo(ctx, cookie)
	if err != nil {
		return err
	}
	bearer, exp, err := s.fetchModelBearerToken(ctx, cookie, uid)
	if err != nil {
		return err
	}
	if displayName == "" {
		displayName = acc.Username
	}
	if displayName == "" {
		displayName = "AStudio 用户"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.authEpoch++
	prevTarget := s.state.TargetDeviceID
	prevTargetName := s.state.TargetDeviceName
	prevRandom := s.state.ClientRandomID
	prevVisitor := ""
	if s.state.UID == uid {
		prevVisitor = s.state.VisitorDeviceID
	}
	s.state = astudioAuthDisk{
		AccountID:        acc.AccountID,
		UID:              uid,
		DisplayName:      displayName,
		MaskedAccount:    maskedAccount,
		SSOSessionID:     acc.SSOSessionID,
		Token:            acc.SSOSessionID,
		ModelBearerToken: bearer,
		BearerExpiresAt:  exp,
		ClientRandomID:   prevRandom,
		VisitorDeviceID:  prevVisitor,
		TargetDeviceID:   prevTarget,
		TargetDeviceName: prevTargetName,
	}
	return s.persistLocked()
}

func (s *astudioAuthStore) fetchUserInfo(ctx context.Context, cookieHeader string) (uid, displayName, masked string, err error) {
	base, err := url.Parse(s.authBase)
	if err != nil {
		return "", "", "", err
	}
	u, err := base.Parse("userInfo")
	if err != nil {
		return "", "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cookie", cookieHeader)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", "", "", sanitizeAStudioURLError("fetch Astron userInfo failed", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", "", "", errors.New("Astron session expired, please sign in again")
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	var payload struct {
		Flag *bool  `json:"flag"`
		Code any    `json:"code"`
		Desc string `json:"desc"`
		Data struct {
			UID      any `json:"uid"`
			UserInfo struct {
				UID       any    `json:"uid"`
				Nickname  string `json:"nickname"`
				Name      string `json:"name"`
				Mobile    string `json:"mobile"`
				Telephone string `json:"telephone"`
				Email     string `json:"email"`
			} `json:"userInfo"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", "", "", fmt.Errorf("invalid Astron userInfo response (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !isZeroCode(payload.Code) || (payload.Flag != nil && !*payload.Flag) {
		msg := strings.TrimSpace(payload.Desc)
		if msg == "" {
			msg = fmt.Sprintf("Astron userInfo failed (HTTP %d)", resp.StatusCode)
		}
		return "", "", "", errors.New(msg)
	}
	uid = stringifyAnyID(payload.Data.UserInfo.UID)
	if uid == "" {
		uid = stringifyAnyID(payload.Data.UID)
	}
	if uid == "" {
		return "", "", "", errors.New("Astron userInfo did not return uid")
	}
	displayName = strings.TrimSpace(payload.Data.UserInfo.Nickname)
	if displayName == "" {
		displayName = strings.TrimSpace(payload.Data.UserInfo.Name)
	}
	mob := strings.TrimSpace(payload.Data.UserInfo.Mobile)
	if mob == "" {
		mob = strings.TrimSpace(payload.Data.UserInfo.Telephone)
	}
	if len(mob) >= 7 {
		masked = mob[:3] + "****" + mob[len(mob)-4:]
	} else if em := strings.TrimSpace(payload.Data.UserInfo.Email); strings.Contains(em, "@") {
		at := strings.IndexByte(em, '@')
		masked = em[:1] + "***" + em[at:]
	}
	if displayName == "" {
		displayName = "AStudio 用户"
	}
	return uid, displayName, masked, nil
}

func (s *astudioAuthStore) fetchModelBearerToken(ctx context.Context, cookieHeader, expectedUID string) (string, int64, error) {
	base, err := url.Parse(s.authBase)
	if err != nil {
		return "", 0, err
	}
	u, err := base.Parse("auth/bearer-token")
	if err != nil {
		return "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cookie", cookieHeader)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", 0, sanitizeAStudioURLError("fetch Astron bearer token failed", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", 0, errors.New("Astron session expired, please sign in again")
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	var payload struct {
		Flag *bool  `json:"flag"`
		Code any    `json:"code"`
		Desc string `json:"desc"`
		Data struct {
			ModelBearerToken string `json:"modelBearerToken"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", 0, fmt.Errorf("invalid bearer-token response (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !isZeroCode(payload.Code) || (payload.Flag != nil && !*payload.Flag) {
		msg := strings.TrimSpace(payload.Desc)
		if msg == "" {
			msg = fmt.Sprintf("bearer-token request failed (HTTP %d)", resp.StatusCode)
		}
		return "", 0, errors.New(msg)
	}
	_, exp, err := parseAStudioBearerJWT(payload.Data.ModelBearerToken, expectedUID, s.now())
	if err != nil {
		return "", 0, err
	}
	return strings.TrimSpace(payload.Data.ModelBearerToken), exp, nil
}

// EnsureBearerToken returns a non-expired HS256 modelBearerToken, refreshing it via the
// persisted Astron SSO session when needed. Pass forceRefresh=true to ignore cached JWT.
func (s *astudioAuthStore) EnsureBearerToken(ctx context.Context) (string, error) {
	return s.ensureBearerToken(ctx, false)
}

func (s *astudioAuthStore) invalidateCachedBearer(failedBearer string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ModelBearerToken == failedBearer {
		s.state.ModelBearerToken = ""
		s.state.BearerExpiresAt = 0
		_ = s.persistLocked()
	}
	return s.state.AccountID != "" && s.state.SSOSessionID != ""
}

func (s *astudioAuthStore) ensureBearerToken(ctx context.Context, forceRefresh bool) (string, error) {
	s.mu.Lock()
	nowSec := s.now().Unix()
	if !forceRefresh && s.state.ModelBearerToken != "" && s.state.BearerExpiresAt > nowSec+astudioJWTLeewaySec {
		tok := s.state.ModelBearerToken
		s.mu.Unlock()
		return tok, nil
	}
	epoch := s.authEpoch
	cookie := buildAstronCookieHeaderFromCreds(s.state.AccountID, s.state.SSOSessionID, s.state.Token)
	expectedUID := s.state.UID
	hasSSO := s.state.AccountID != "" && s.state.SSOSessionID != ""
	cachedTok := s.state.ModelBearerToken
	cachedExp := s.state.BearerExpiresAt
	s.mu.Unlock()

	if !hasSSO {
		if !forceRefresh && cachedTok != "" && cachedExp > nowSec {
			return cachedTok, nil
		}
		return "", errors.New("AStudio is not signed in")
	}

	tok, exp, err := s.fetchModelBearerToken(ctx, cookie, expectedUID)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.authEpoch != epoch {
		return "", errors.New("AStudio auth session changed during token refresh")
	}
	s.state.ModelBearerToken = tok
	s.state.BearerExpiresAt = exp
	_ = s.persistLocked()
	return tok, nil
}

func (s *astudioAuthStore) postDispatchJSON(ctx context.Context, path string, reqPayload any, outData any) (bearerUsed string, err error) {
	bearer, err := s.ensureBearerToken(ctx, false)
	if err != nil {
		return "", err
	}
	err = s.postDispatchJSONOnce(ctx, path, bearer, reqPayload, outData)
	if errors.Is(err, errAStudioUnauthorized) && s.invalidateCachedBearer(bearer) {
		refreshed, rerr := s.ensureBearerToken(ctx, true)
		if rerr != nil {
			return "", rerr
		}
		bearer = refreshed
		err = s.postDispatchJSONOnce(ctx, path, bearer, reqPayload, outData)
	}
	return bearer, err
}

func (s *astudioAuthStore) postDispatchJSONOnce(ctx context.Context, path, bearer string, reqPayload any, outData any) error {
	rawBody, err := json.Marshal(reqPayload)
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(s.dispatchAPIBase, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("User-Agent", astudioDispatchUserAgent)
	if origin := astudioOriginForURL(s.dispatchAPIBase); origin != "" {
		req.Header.Set("Origin", origin)
		req.Header.Set("Referer", origin+"/")
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return sanitizeAStudioURLError("AStudio dispatch POST "+path+" failed", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return errAStudioUnauthorized
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	var env struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("invalid dispatch response from %s (HTTP %d)", path, resp.StatusCode)
	}
	if env.Code == 1002 || env.Code == 10002 {
		return errAStudioUnauthorized
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || env.Code != 0 {
		msg := strings.TrimSpace(env.Message)
		if msg == "" {
			msg = fmt.Sprintf("dispatch %s error (HTTP %d, code=%d)", path, resp.StatusCode, env.Code)
		}
		return errors.New(msg)
	}
	if outData != nil {
		if len(env.Data) == 0 || string(env.Data) == "null" {
			return fmt.Errorf("empty data from %s", path)
		}
		if err := json.Unmarshal(env.Data, outData); err != nil {
			return fmt.Errorf("decode %s data: %w", path, err)
		}
	}
	return nil
}

// EnsureVisitorDeviceID registers this iFlyTerm host as an AStudio remote visitor device
// once and persists the returned visitor device_id.
func (s *astudioAuthStore) EnsureVisitorDeviceID(ctx context.Context) (string, error) {
	s.mu.Lock()
	if astudioDeviceIDRe.MatchString(s.state.VisitorDeviceID) {
		vid := s.state.VisitorDeviceID
		s.mu.Unlock()
		return vid, nil
	}
	if s.state.ClientRandomID == "" {
		s.state.ClientRandomID = astudioRandomUUIDv4()
		_ = s.persistLocked()
	}
	randomID := s.state.ClientRandomID
	epoch := s.authEpoch
	s.mu.Unlock()

	plat := runtime.GOOS
	if plat == "windows" {
		plat = "win"
	}
	payload := map[string]any{
		"device_type":      "browser",
		"name":             "iFlyTerm",
		"client_random_id": strings.ToLower(randomID),
		"platform":         plat,
	}
	var resp struct {
		DeviceID string `json:"device_id"`
	}
	if _, err := s.postDispatchJSON(ctx, "/v1/astudio-cross-dispatch/devices/register", payload, &resp); err != nil {
		return "", err
	}
	if !astudioDeviceIDRe.MatchString(resp.DeviceID) {
		return "", fmt.Errorf("invalid visitor device_id returned: %q", resp.DeviceID)
	}
	s.mu.Lock()
	if s.authEpoch == epoch {
		s.state.VisitorDeviceID = resp.DeviceID
		_ = s.persistLocked()
	}
	s.mu.Unlock()
	return resp.DeviceID, nil
}

// QueryDesktopDevices lists desktop AStudio devices belonging to the signed-in account.
func (s *astudioAuthStore) QueryDesktopDevices(ctx context.Context) ([]AStudioDesktopDevice, error) {
	var all []AStudioDesktopDevice
	seen := make(map[string]bool)
	for page := 1; page <= 10; page++ {
		var resp struct {
			Page     int `json:"page"`
			PageSize int `json:"page_size"`
			Total    int `json:"total"`
			Devices  []struct {
				DeviceID      string `json:"device_id"`
				DeviceType    string `json:"device_type"`
				Name          string `json:"name"`
				Online        bool   `json:"online"`
				RemoteEnabled bool   `json:"remote_enabled"`
				LastOnlineAt  string `json:"last_online_at"`
			} `json:"devices"`
		}
		req := map[string]any{
			"device_type": "desktop",
			"page":        page,
			"page_size":   100,
		}
		if _, err := s.postDispatchJSON(ctx, "/v1/astudio-cross-dispatch/devices/query", req, &resp); err != nil {
			return nil, err
		}
		for _, d := range resp.Devices {
			if d.DeviceType != "desktop" || !astudioDeviceIDRe.MatchString(d.DeviceID) || seen[d.DeviceID] {
				continue
			}
			seen[d.DeviceID] = true
			all = append(all, AStudioDesktopDevice{
				DeviceID:      d.DeviceID,
				Name:          strings.TrimSpace(d.Name),
				Online:        d.Online,
				RemoteEnabled: d.RemoteEnabled,
				LastOnlineAt:  strings.TrimSpace(d.LastOnlineAt),
			})
		}
		if len(resp.Devices) < 100 || page*100 >= resp.Total {
			break
		}
	}
	return all, nil
}

func (s *astudioAuthStore) autoSelectTargetDevice(devices []AStudioDesktopDevice) {
	if len(devices) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.TargetDeviceID != "" {
		for _, d := range devices {
			if d.DeviceID == s.state.TargetDeviceID {
				if d.Name != "" {
					s.state.TargetDeviceName = d.Name
					_ = s.persistLocked()
				}
				return
			}
		}
	}
	for _, d := range devices {
		if d.Online && d.RemoteEnabled {
			s.state.TargetDeviceID = d.DeviceID
			s.state.TargetDeviceName = d.Name
			_ = s.persistLocked()
			return
		}
	}
	for _, d := range devices {
		if d.RemoteEnabled {
			s.state.TargetDeviceID = d.DeviceID
			s.state.TargetDeviceName = d.Name
			_ = s.persistLocked()
			return
		}
	}
	s.state.TargetDeviceID = devices[0].DeviceID
	s.state.TargetDeviceName = devices[0].Name
	_ = s.persistLocked()
}

// IssueRouteToken fetches a Cross-Dispatch routing ticket for connecting to targetDeviceID.
func (s *astudioAuthStore) IssueRouteToken(ctx context.Context, targetDeviceID string) (routeToken, bearerToken string, err error) {
	if !astudioDeviceIDRe.MatchString(targetDeviceID) {
		return "", "", fmt.Errorf("invalid target device id %q", targetDeviceID)
	}
	var resp struct {
		RouteToken string `json:"route_token"`
	}
	bearer, err := s.postDispatchJSON(ctx, "/v1/astudio-lb/route-tokens", map[string]any{
		"service":     "astudio-cross-dispatch",
		"routing_key": targetDeviceID,
	}, &resp)
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(resp.RouteToken) == "" {
		return "", "", errors.New("empty route_token returned")
	}
	return strings.TrimSpace(resp.RouteToken), bearer, nil
}

// BuildVisitorChannelURL constructs the wss:// Cross-Dispatch visitor channel URL.
func (s *astudioAuthStore) BuildVisitorChannelURL(visitorID, targetID, bearerToken, routeToken string) (string, error) {
	u, err := url.Parse(s.dispatchAPIBase)
	if err != nil {
		return "", err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = "/v1/astudio-cross-dispatch/channel"
	q := url.Values{}
	q.Set("role", "visitor")
	q.Set("current_device_id", visitorID)
	q.Set("target_device_id", targetID)
	q.Set("authorization", base64.StdEncoding.EncodeToString([]byte("Bearer "+bearerToken)))
	q.Set("route_token", routeToken)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (s *astudioAuthStore) BuildStatusSummary(connected, desktopOnline bool, sessionCount int, lastErr string, devices []AStudioDesktopDevice) AStudioStatusSummary {
	st := s.Snapshot()
	signedIn := (st.AccountID != "" && st.SSOSessionID != "") ||
		(st.ModelBearerToken != "" && st.BearerExpiresAt > s.now().Unix())
	return AStudioStatusSummary{
		Configured:       signedIn || st.TargetDeviceID != "",
		SignedIn:         signedIn,
		UID:              st.UID,
		DisplayName:      st.DisplayName,
		MaskedAccount:    st.MaskedAccount,
		VisitorDeviceID:  st.VisitorDeviceID,
		TargetDeviceID:   st.TargetDeviceID,
		TargetDeviceName: st.TargetDeviceName,
		Connected:        connected,
		DesktopOnline:    desktopOnline,
		SessionCount:     sessionCount,
		LastError:        sanitizeAStudioErrorText(lastErr),
		Devices:          devices,
	}
}

func isZeroCode(v any) bool {
	switch x := v.(type) {
	case float64:
		return x == 0
	case int:
		return x == 0
	case string:
		return strings.TrimSpace(x) == "0"
	default:
		return false
	}
}

func isNegOneCode(v any) bool {
	switch x := v.(type) {
	case float64:
		return x == -1
	case int:
		return x == -1
	case string:
		return strings.TrimSpace(x) == "-1"
	default:
		return false
	}
}

func stringifyAnyID(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	default:
		return ""
	}
}
