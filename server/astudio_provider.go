package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	providerAStudio = "astudio"

	// Virtual PID range reserved for remote AStudio sessions so Web Chat & Android
	// treat live online AStudio threads as directly writable without colliding with
	// real Windows/macOS/Linux OS PIDs.
	astudioVirtualPIDMin uint32 = 0x7F000000
	astudioVirtualPIDMax uint32 = 0x7FFFFFFF

	astudioMaxSubscribedSessions = 8
	astudioMaxActiveTabs         = 12
	astudioCatalogRefreshPeriod  = 30 * time.Second
	astudioMaxProjectsToScan     = 16
)

var (
	astudioAccountModelIDRe = regexp.MustCompile(`^account-[a-f0-9]{64}$`)
	astudioReqSenderCodeRe  = regexp.MustCompile(`(?i)^REQ-([a-f0-9]{4})-`)
)

// maybeAppendAStudioPeerReplyHint appends a concise reply-channel instruction when an
// iFlyTerm peer session sends a collaboration request to an AStudio session. Unlike managed
// local CLI terminals, AStudio sessions do not run iFlyTerm SessionStart hooks and would
// otherwise only print their answer in their own chat window without calling peer send back.
func maybeAppendAStudioPeerReplyHint(text, sourceConvID string, env *PeerEnvelope) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return text
	}
	reqID := ""
	kind := ""
	if env != nil {
		reqID = strings.TrimSpace(env.ReqID)
		kind = strings.ToLower(strings.TrimSpace(env.Kind))
	}
	// Only append for peer-originated requests/pings/notes; skip direct human chats and terminal ack/done replies.
	if strings.TrimSpace(sourceConvID) == "" && reqID == "" {
		return text
	}
	if kind == "ack" || kind == "done" {
		return text
	}
	if strings.Contains(strings.ToLower(trimmed), "peer send") {
		return text
	}
	srcShort := peerShortCode(sourceConvID)
	if srcShort == "" && reqID != "" {
		if m := astudioReqSenderCodeRe.FindStringSubmatch(reqID); len(m) == 2 {
			srcShort = strings.ToLower(m[1])
		}
	}
	if srcShort == "" {
		return text
	}
	if reqID != "" {
		return trimmed + fmt.Sprintf(
			"\n\n[iFlyTerm 协同回信指引] 本消息由 iFlyTerm 兄弟会话 #%s 发来。你在本窗口的直接文本输出不会自动回传给对方——收到后请先执行 `iflyterm peer send --req %s --kind ack %s \"[ACK %s] 已收到\"` 回执，完成后务必执行 `iflyterm peer send --req %s --kind done %s \"[DONE %s] <结论>\"` 回传结果。",
			srcShort, reqID, srcShort, reqID, reqID, srcShort, reqID,
		)
	}
	return trimmed + fmt.Sprintf(
		"\n\n[iFlyTerm 协同回信指引] 本消息由 iFlyTerm 兄弟会话 #%s 发来。你在本窗口的直接文本输出不会自动回传给对方——如需回复请执行 `iflyterm peer send %s \"<回复内容>\"`。",
		srcShort, srcShort,
	)
}

type astudioBadRequestError struct {
	msg string
}

func (e astudioBadRequestError) Error() string { return e.msg }

func isAStudioBadRequest(err error) bool {
	var br astudioBadRequestError
	return errors.As(err, &br)
}

func normalizeAStudioCrossPlatformPath(p string) string {
	s := strings.TrimSpace(p)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	s = strings.TrimRight(s, "/")
	return strings.ToLower(s)
}

func parseAStudioSessionParam(convID, sessionID string) (string, error) {
	if raw := strings.TrimSpace(sessionID); raw != "" {
		if strings.Contains(raw, ":") {
			prov, stripped := splitConvID(raw)
			if prov != providerAStudio || stripped == "" {
				return "", astudioBadRequestError{msg: fmt.Sprintf("无效的 AStudio session_id: %q", raw)}
			}
			return stripped, nil
		}
		return raw, nil
	}
	cid := strings.TrimSpace(convID)
	if cid == "" {
		return "", nil
	}
	if strings.Contains(cid, ":") {
		prov, stripped := splitConvID(cid)
		if prov != providerAStudio || stripped == "" {
			return "", astudioBadRequestError{msg: fmt.Sprintf("目标会话不是 AStudio 会话: %q", cid)}
		}
		return stripped, nil
	}
	return cid, nil
}

func isAStudioVirtualPID(pid uint32) bool {
	return pid >= astudioVirtualPIDMin && pid <= astudioVirtualPIDMax
}

type astudioReplyStreamState struct {
	TurnID string
	Cursor int64
	Text   string
	Seen   map[string]bool
}

type astudioApprovalChoiceMeta struct {
	Label        string
	Decision     string // "accept" | "decline"
	OptionID     string
	IsCancelTurn bool
}

type astudioSessionCache struct {
	Summary       astudioSessionSummaryWire
	ProjectTitle  string
	WorkspaceRoot string

	SubscriptionID string
	SubscribedAt   time.Time
	LastAccessed   time.Time

	Turns           []astudioTurnWire
	ActiveTurn      *astudioTurnWire
	PendingMessages []astudioMessageWire
	WaitingItems    []astudioWaitingItemWire
	Replies         map[string]*astudioReplyStreamState

	// Local optimistic user message appended on send before desktop snapshot arrives.
	OptimisticMsg   *astudioMessageWire
	OptimisticUntil time.Time

	Revision uint64
}

// astudioManager owns the background Cross-Dispatch visitor connection, session catalog,
// live transcript cache, and bidirectional RPC dispatch for the native "astudio" provider.
type astudioManager struct {
	auth     *astudioAuthStore
	onNotify func()

	mu                sync.RWMutex
	createMu          sync.Mutex // serializes temporary global default override + message.send + restore
	rootCtx           context.Context
	cancel            context.CancelFunc
	started           bool
	wakeupCh          chan struct{}
	connGen           uint64
	connCancel        context.CancelFunc
	ws                *astudioWSClient
	connected         bool
	desktopOnline     bool
	lastErr           string
	devices           []AStudioDesktopDevice
	projects          map[string]astudioProjectWire
	sessions          map[string]*astudioSessionCache // raw session_id -> cache
	subToSession      map[string]string               // subscription_id -> raw session_id
	pidBySession      map[string]uint32               // raw session_id -> virtual PID
	sessionByPID      map[uint32]string               // virtual PID -> raw session_id
	catalogRefreshing bool
	turnRefreshing    map[string]bool
	subscribing       map[string]chan struct{}
	globalRev         uint64
	reauthHalted      bool

	localEnvMu   sync.Mutex
	localEnv     astudioLocalEnv
	localEnvAt   time.Time
	lastLaunchAt time.Time
}

func newAStudioManager(auth *astudioAuthStore, onNotify func()) *astudioManager {
	if auth == nil {
		auth = newAStudioAuthStore("")
	}
	return &astudioManager{
		auth:           auth,
		onNotify:       onNotify,
		wakeupCh:       make(chan struct{}, 1),
		projects:       make(map[string]astudioProjectWire),
		sessions:       make(map[string]*astudioSessionCache),
		subToSession:   make(map[string]string),
		pidBySession:   make(map[string]uint32),
		sessionByPID:   make(map[uint32]string),
		turnRefreshing: make(map[string]bool),
		subscribing:    make(map[string]chan struct{}),
	}
}

func (m *astudioManager) Start(ctx context.Context) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.rootCtx, m.cancel = context.WithCancel(ctx)
	m.started = true
	m.mu.Unlock()

	go m.connectionLoop()
}

func (m *astudioManager) Stop() {
	if m == nil {
		return
	}
	m.mu.Lock()
	cancel := m.cancel
	connCancel := m.connCancel
	ws := m.ws
	m.connGen++
	m.connCancel = nil
	m.ws = nil
	m.connected = false
	m.desktopOnline = false
	m.started = false
	m.mu.Unlock()
	if connCancel != nil {
		connCancel()
	}
	if cancel != nil {
		cancel()
	}
	if ws != nil {
		ws.Close()
	}
}

func (m *astudioManager) triggerWakeup() {
	if m == nil {
		return
	}
	select {
	case m.wakeupCh <- struct{}{}:
	default:
	}
}

func (m *astudioManager) clearSessionStateLocked() {
	m.projects = make(map[string]astudioProjectWire)
	m.sessions = make(map[string]*astudioSessionCache)
	m.subToSession = make(map[string]string)
	m.pidBySession = make(map[string]uint32)
	m.sessionByPID = make(map[uint32]string)
	m.turnRefreshing = make(map[string]bool)
}

func (m *astudioManager) Reconnect(clearSessions bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.connGen++
	connCancel := m.connCancel
	m.connCancel = nil
	m.reauthHalted = false
	m.lastErr = ""
	ws := m.ws
	m.ws = nil
	m.connected = false
	m.desktopOnline = false
	if clearSessions {
		m.clearSessionStateLocked()
	} else {
		m.subToSession = make(map[string]string)
		for _, sc := range m.sessions {
			sc.SubscriptionID = ""
		}
	}
	m.mu.Unlock()
	if connCancel != nil {
		connCancel()
	}
	if ws != nil {
		ws.Close()
	}
	m.triggerWakeup()
	m.notifyChange()
}

func (m *astudioManager) notifyChange() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.globalRev++
	fn := m.onNotify
	m.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (m *astudioManager) Revision() uint64 {
	if m == nil {
		return 0
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.globalRev
}

func (m *astudioManager) SessionRevision(rawID string) uint64 {
	if m == nil {
		return 0
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if sc := m.sessions[rawID]; sc != nil {
		return sc.Revision
	}
	return 0
}

func (m *astudioManager) virtualPIDForSessionLocked(rawID string) uint32 {
	if pid, ok := m.pidBySession[rawID]; ok {
		return pid
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(rawID))
	span := astudioVirtualPIDMax - astudioVirtualPIDMin + 1
	cand := astudioVirtualPIDMin + (h.Sum32() % span)
	for {
		if existing, used := m.sessionByPID[cand]; !used || existing == rawID {
			m.pidBySession[rawID] = cand
			m.sessionByPID[cand] = rawID
			return cand
		}
		if cand == astudioVirtualPIDMax {
			cand = astudioVirtualPIDMin
		} else {
			cand++
		}
	}
}

func (m *astudioManager) VirtualPIDForSession(rawID string) uint32 {
	if m == nil || strings.TrimSpace(rawID) == "" {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.virtualPIDForSessionLocked(strings.TrimSpace(rawID))
}

func (m *astudioManager) SessionIDForVirtualPID(pid uint32) string {
	if m == nil || !isAStudioVirtualPID(pid) {
		return ""
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessionByPID[pid]
}

func (m *astudioManager) LocalEnv(forceRefresh bool) astudioLocalEnv {
	if m == nil {
		return astudioLocalEnv{}
	}
	m.localEnvMu.Lock()
	if !forceRefresh && !m.localEnvAt.IsZero() && time.Since(m.localEnvAt) < astudioLocalEnvCacheTTL {
		cached := m.localEnv
		m.localEnvMu.Unlock()
		return cached
	}
	m.localEnvMu.Unlock()

	detect := astudioDetectLocalEnvFn
	if detect == nil {
		detect = detectLocalAStudioEnv
	}
	env := detect()

	m.localEnvMu.Lock()
	m.localEnv = env
	m.localEnvAt = time.Now()
	m.localEnvMu.Unlock()
	return env
}

func (m *astudioManager) IsAvailable() bool {
	if m == nil {
		return false
	}
	if m.auth != nil && m.auth.IsSignedIn() {
		return true
	}
	env := m.LocalEnv(false)
	return (env.Installed || env.Running) && env.VersionSupported
}

func (m *astudioManager) LaunchLocalApp() error {
	if m == nil {
		return astudioBadRequestError{msg: "AStudio 服务不可用"}
	}
	env := m.LocalEnv(true)
	if env.Installed && !env.VersionSupported {
		return astudioBadRequestError{msg: fmt.Sprintf("本机 AStudio 版本为 %s，远程控制需要 3.8.6 及以上版本，请先升级 AStudio", env.Version)}
	}
	if env.Running {
		if m.auth != nil && m.auth.IsSignedIn() {
			m.triggerWakeup()
		}
		return nil
	}
	if !env.Installed || strings.TrimSpace(env.ExePath) == "" {
		return astudioBadRequestError{msg: "本机未检测到已安装的 AStudio 桌面程序"}
	}

	m.localEnvMu.Lock()
	if !m.lastLaunchAt.IsZero() && time.Since(m.lastLaunchAt) < astudioLocalLaunchCoolDn {
		m.localEnvMu.Unlock()
		return nil
	}
	m.lastLaunchAt = time.Now()
	m.localEnvMu.Unlock()

	launch := astudioLaunchLocalAppFn
	if launch == nil {
		launch = launchLocalAStudioApp
	}
	if err := launch(env.ExePath); err != nil {
		m.localEnvMu.Lock()
		m.lastLaunchAt = time.Time{}
		m.localEnvMu.Unlock()
		return err
	}
	m.localEnvMu.Lock()
	m.localEnvAt = time.Time{}
	m.localEnvMu.Unlock()
	if m.auth != nil && m.auth.IsSignedIn() {
		m.triggerWakeup()
	}
	return nil
}

func (m *astudioManager) Status(ctx context.Context, refreshDevices bool) AStudioStatusSummary {
	if m == nil {
		return AStudioStatusSummary{}
	}
	if refreshDevices && m.auth.IsSignedIn() {
		if devs, err := m.auth.QueryDesktopDevices(ctx); err == nil {
			m.auth.autoSelectTargetDevice(devs)
			m.mu.Lock()
			m.devices = devs
			m.mu.Unlock()
		}
	}
	m.mu.RLock()
	connected := m.connected
	online := m.desktopOnline
	sessCount := len(m.sessions)
	lastErr := m.lastErr
	devs := append([]AStudioDesktopDevice(nil), m.devices...)
	m.mu.RUnlock()
	summary := m.auth.BuildStatusSummary(connected, online, sessCount, lastErr, devs)
	env := m.LocalEnv(refreshDevices)
	summary.LocalInstalled = env.Installed
	summary.LocalRunning = env.Running
	summary.LocalVersion = env.Version
	summary.LocalVersionSupported = env.VersionSupported
	summary.Available = ((env.Installed || env.Running) && env.VersionSupported) || summary.SignedIn
	summary.CanLaunch = env.Installed && env.VersionSupported && strings.TrimSpace(env.ExePath) != "" && !env.Running
	return summary
}

func (m *astudioManager) connectionLoop() {
	backoff := time.Second
	for {
		m.mu.RLock()
		ctx := m.rootCtx
		halted := m.reauthHalted
		gen := m.connGen
		m.mu.RUnlock()
		if ctx == nil || ctx.Err() != nil {
			return
		}
		if halted || !m.auth.IsSignedIn() || m.auth.TargetDeviceID() == "" {
			select {
			case <-ctx.Done():
				return
			case <-m.wakeupCh:
				backoff = time.Second
				continue
			case <-time.After(10 * time.Second):
				continue
			}
		}

		err := m.runSingleConnection(ctx, gen)
		if ctx.Err() != nil {
			return
		}
		// If Reconnect() bumped connGen while this connection was active/dialing,
		// retry immediately without backoff or overwriting the new generation's state.
		m.mu.Lock()
		genChanged := m.connGen != gen
		if !genChanged && err != nil {
			if !m.reauthHalted {
				m.lastErr = sanitizeAStudioErrorText(err.Error())
			}
			m.connected = false
			m.desktopOnline = false
		}
		m.mu.Unlock()
		if genChanged {
			backoff = time.Second
			continue
		}
		if err != nil {
			m.notifyChange()
		}

		select {
		case <-ctx.Done():
			return
		case <-m.wakeupCh:
			backoff = time.Second
		case <-time.After(backoff):
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

func (m *astudioManager) runSingleConnection(rootCtx context.Context, gen uint64) error {
	targetID := m.auth.TargetDeviceID()
	if targetID == "" {
		return nil
	}

	connCtx, connCancel := context.WithCancel(rootCtx)
	defer connCancel()

	m.mu.Lock()
	if m.connGen != gen {
		m.mu.Unlock()
		return nil
	}
	m.connCancel = connCancel
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		if m.connGen == gen {
			m.connCancel = nil
		}
		m.mu.Unlock()
	}()

	visitorID, err := m.auth.EnsureVisitorDeviceID(connCtx)
	if err != nil {
		return err
	}
	routeToken, bearerToken, err := m.auth.IssueRouteToken(connCtx, targetID)
	if err != nil {
		return err
	}
	wsURL, err := m.auth.BuildVisitorChannelURL(visitorID, targetID, bearerToken, routeToken)
	if err != nil {
		return err
	}

	closedCh := make(chan error, 1)
	client, online, err := dialAStudioWSClient(
		connCtx,
		wsURL,
		targetID,
		func(method string, params json.RawMessage) {
			m.handleNotification(gen, method, params)
		},
		func(closeErr error) {
			select {
			case closedCh <- closeErr:
			default:
			}
		},
	)
	if err != nil {
		return err
	}

	m.mu.Lock()
	if m.connGen != gen || connCtx.Err() != nil {
		m.mu.Unlock()
		client.Close()
		return nil
	}
	m.ws = client
	m.connected = true
	m.desktopOnline = online
	m.lastErr = ""
	m.subToSession = make(map[string]string)
	for _, sc := range m.sessions {
		sc.SubscriptionID = ""
	}
	m.mu.Unlock()
	m.notifyChange()

	if online {
		_ = m.RefreshCatalog(connCtx)
	}

	refreshTicker := time.NewTicker(astudioCatalogRefreshPeriod)
	defer refreshTicker.Stop()

	for {
		select {
		case <-connCtx.Done():
			client.Close()
			return connCtx.Err()
		case <-m.wakeupCh:
			m.mu.RLock()
			stale := m.connGen != gen
			m.mu.RUnlock()
			if stale || m.auth.TargetDeviceID() != targetID || !m.auth.IsSignedIn() {
				client.Close()
				return nil
			}
			_ = m.RefreshCatalog(connCtx)
		case <-refreshTicker.C:
			m.mu.RLock()
			isOnline := m.desktopOnline && m.connGen == gen
			m.mu.RUnlock()
			if isOnline {
				_ = m.RefreshCatalog(connCtx)
			}
		case closeErr := <-closedCh:
			m.mu.Lock()
			if m.ws == client {
				m.ws = nil
				m.connected = false
				m.desktopOnline = false
				m.subToSession = make(map[string]string)
				for _, sc := range m.sessions {
					sc.SubscriptionID = ""
				}
			}
			m.mu.Unlock()
			return closeErr
		}
	}
}

func (m *astudioManager) activeWS() (*astudioWSClient, bool) {
	ws, online, _ := m.activeWSWithGen()
	return ws, online
}

func (m *astudioManager) activeWSWithGen() (*astudioWSClient, bool, uint64) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.ws == nil || m.ws.IsClosed() {
		return nil, false, m.connGen
	}
	return m.ws, m.desktopOnline, m.connGen
}

func (m *astudioManager) RefreshCatalog(ctx context.Context) error {
	ws, online := m.activeWS()
	if ws == nil || !online {
		return errors.New("AStudio desktop is offline")
	}

	m.mu.Lock()
	if m.catalogRefreshing {
		m.mu.Unlock()
		return nil
	}
	m.catalogRefreshing = true
	gen := m.connGen
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.catalogRefreshing = false
		m.mu.Unlock()
	}()

	var projResp struct {
		Projects []astudioProjectWire `json:"projects"`
	}
	projErr := ws.Call(ctx, "project.list", map[string]any{"limit": 50}, &projResp)

	projMap := make(map[string]astudioProjectWire, len(projResp.Projects))
	for _, p := range projResp.Projects {
		if strings.TrimSpace(p.ID) != "" {
			projMap[p.ID] = p
		}
	}

	var allSessions []astudioSessionSummaryWire
	seen := make(map[string]bool)
	fullScanOK := projErr == nil

	var dailyResp struct {
		Sessions []astudioSessionSummaryWire `json:"sessions"`
	}
	if err := ws.Call(ctx, "session.list", map[string]any{"scope": "daily", "limit": 50}, &dailyResp); err == nil {
		for _, s := range dailyResp.Sessions {
			if s.ID != "" && !seen[s.ID] {
				seen[s.ID] = true
				allSessions = append(allSessions, s)
			}
		}
	} else {
		fullScanOK = false
	}

	scanned := 0
	for _, p := range projResp.Projects {
		if scanned >= astudioMaxProjectsToScan {
			fullScanOK = false
			break
		}
		if strings.TrimSpace(p.ID) == "" {
			continue
		}
		scanned++
		var sessResp struct {
			Sessions []astudioSessionSummaryWire `json:"sessions"`
		}
		if err := ws.Call(ctx, "session.list", map[string]any{
			"scope":      "project",
			"project_id": p.ID,
			"limit":      30,
		}, &sessResp); err == nil {
			for _, s := range sessResp.Sessions {
				if s.ID != "" && !seen[s.ID] {
					seen[s.ID] = true
					if s.ProjectTitle == "" {
						s.ProjectTitle = p.Title
					}
					allSessions = append(allSessions, s)
				}
			}
		} else {
			fullScanOK = false
		}
	}

	m.mu.Lock()
	if m.connGen != gen {
		m.mu.Unlock()
		return nil
	}
	if projErr == nil {
		m.projects = projMap
	}
	for _, s := range allSessions {
		sc := m.sessions[s.ID]
		if sc == nil {
			sc = &astudioSessionCache{
				Replies: make(map[string]*astudioReplyStreamState),
			}
			m.sessions[s.ID] = sc
		}
		prevTitle := sc.Summary.Title
		sc.Summary = s
		if strings.HasPrefix(strings.TrimSpace(s.Title), "[iFlyTerm Session Role:") &&
			strings.TrimSpace(prevTitle) != "" &&
			!strings.HasPrefix(strings.TrimSpace(prevTitle), "[iFlyTerm Session Role:") {
			sc.Summary.Title = prevTitle
		}
		if p, ok := projMap[s.ProjectID]; ok {
			if sc.ProjectTitle == "" || p.Title != "" {
				sc.ProjectTitle = p.Title
			}
			if p.WorkspaceRoot != "" {
				sc.WorkspaceRoot = p.WorkspaceRoot
			}
		}
		if s.ProjectTitle != "" && sc.ProjectTitle == "" {
			sc.ProjectTitle = s.ProjectTitle
		}
		sc.Revision++
		m.virtualPIDForSessionLocked(s.ID)
	}
	// Prune sessions removed on desktop when a complete scan succeeded and the session is not actively subscribed.
	if fullScanOK {
		for id, sc := range m.sessions {
			if seen[id] || sc.SubscriptionID != "" {
				continue
			}
			if sc.OptimisticMsg != nil && time.Now().Before(sc.OptimisticUntil) {
				continue
			}
			delete(m.sessions, id)
			if pid, ok := m.pidBySession[id]; ok {
				delete(m.pidBySession, id)
				delete(m.sessionByPID, pid)
			}
		}
	}
	m.mu.Unlock()
	m.notifyChange()
	return nil
}

// EnsureSessionLoaded subscribes to an AStudio session for live streaming updates and ensures
// its turn history is populated in the local cache.
func (m *astudioManager) EnsureSessionLoaded(ctx context.Context, rawID string) error {
	rawID = strings.TrimSpace(rawID)
	if rawID == "" {
		return errors.New("empty AStudio session id")
	}

	ws, online, gen := m.activeWSWithGen()
	var hasTurns bool
	justSubscribed := false
	turnsBeforeSub := 0

	for {
		m.mu.Lock()
		sc := m.sessions[rawID]
		if sc == nil {
			sc = &astudioSessionCache{
				Summary: astudioSessionSummaryWire{ID: rawID},
				Replies: make(map[string]*astudioReplyStreamState),
			}
			m.sessions[rawID] = sc
		}
		sc.LastAccessed = time.Now()
		alreadySub := sc.SubscriptionID != ""
		turnsBeforeSub = len(sc.Turns)
		hasTurns = turnsBeforeSub > 0
		m.virtualPIDForSessionLocked(rawID)

		if ws == nil || !online {
			m.mu.Unlock()
			if hasTurns {
				return nil
			}
			return errors.New("AStudio desktop is offline")
		}
		if alreadySub {
			m.mu.Unlock()
			break
		}
		if waitCh, busy := m.subscribing[rawID]; busy {
			m.mu.Unlock()
			select {
			case <-waitCh:
			case <-ctx.Done():
				return ctx.Err()
			}
			ws, online, gen = m.activeWSWithGen()
			continue
		}
		subDone := make(chan struct{})
		m.subscribing[rawID] = subDone
		m.mu.Unlock()

		func() {
			defer func() {
				m.mu.Lock()
				if m.subscribing[rawID] == subDone {
					delete(m.subscribing, rawID)
				}
				m.mu.Unlock()
				close(subDone)
			}()
			m.evictExcessSubscriptions(ctx, ws, rawID)
			var subResp struct {
				SubscriptionID string `json:"subscription_id"`
			}
			if err := ws.Call(ctx, "session.subscribe", map[string]any{"session_id": rawID}, &subResp); err == nil {
				subID := strings.TrimSpace(subResp.SubscriptionID)
				if subID != "" {
					m.mu.Lock()
					if m.connGen == gen && m.ws == ws {
						if cur := m.sessions[rawID]; cur != nil {
							cur.SubscriptionID = subID
							cur.SubscribedAt = time.Now()
							m.subToSession[subID] = rawID
							justSubscribed = true
						}
					}
					m.mu.Unlock()
				}
			}
		}()
		break
	}

	needTurnFetch := !hasTurns
	if justSubscribed {
		// Re-subscribing after daemon restart or LRU eviction may have stale cached turns;
		// fetch fresh turns unless session.subscribe's snapshot already updated them.
		m.mu.RLock()
		curTurns := 0
		if cur := m.sessions[rawID]; cur != nil {
			curTurns = len(cur.Turns)
		}
		m.mu.RUnlock()
		if curTurns <= turnsBeforeSub {
			needTurnFetch = true
		}
	} else if !hasTurns {
		m.mu.RLock()
		if cur := m.sessions[rawID]; cur != nil && len(cur.Turns) > 0 {
			needTurnFetch = false
		}
		m.mu.RUnlock()
	}
	if needTurnFetch {
		if curWS, curOnline, curGen := m.activeWSWithGen(); curWS != nil && curOnline && curGen == gen {
			if err := m.fetchTurnList(ctx, ws, rawID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *astudioManager) fetchTurnList(ctx context.Context, ws *astudioWSClient, rawID string) error {
	m.mu.Lock()
	if m.turnRefreshing[rawID] {
		m.mu.Unlock()
		return nil
	}
	m.turnRefreshing[rawID] = true
	gen := m.connGen
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.turnRefreshing, rawID)
		m.mu.Unlock()
	}()

	var resp struct {
		Turns []astudioTurnWire `json:"turns"`
	}
	if err := ws.Call(ctx, "turn.list", map[string]any{
		"session_id": rawID,
		"limit":      50,
	}, &resp); err != nil {
		return err
	}
	m.mu.Lock()
	if m.connGen != gen {
		m.mu.Unlock()
		return nil
	}
	sc := m.sessions[rawID]
	if sc == nil {
		sc = &astudioSessionCache{
			Summary: astudioSessionSummaryWire{ID: rawID},
			Replies: make(map[string]*astudioReplyStreamState),
		}
		m.sessions[rawID] = sc
	}
	sc.Turns = mergeAStudioTurns(sc.Turns, resp.Turns)
	if len(resp.Turns) > 0 {
		last := resp.Turns[len(resp.Turns)-1]
		if last.State == "running" {
			cp := last
			sc.ActiveTurn = &cp
		} else if sc.ActiveTurn != nil && sc.ActiveTurn.TurnID == last.TurnID {
			sc.ActiveTurn = nil
		}
	}
	pruneCompletedRepliesLocked(sc)
	sc.Revision++
	m.mu.Unlock()
	m.notifyChange()
	return nil
}

func pruneCompletedRepliesLocked(sc *astudioSessionCache) {
	if sc == nil || len(sc.Replies) == 0 {
		return
	}
	finishedTurns := make(map[string]bool)
	finalizedMsgs := make(map[string]bool)
	for _, t := range sc.Turns {
		if !strings.EqualFold(t.State, "running") && !strings.EqualFold(t.State, "starting") {
			finishedTurns[t.TurnID] = true
		}
		for _, msg := range t.Messages {
			if !msg.Streaming {
				if mid := msg.canonicalID(); mid != "" {
					finalizedMsgs[mid] = true
				}
			}
		}
	}
	for mid, rep := range sc.Replies {
		if finalizedMsgs[mid] || (rep != nil && rep.TurnID != "" && finishedTurns[rep.TurnID]) {
			delete(sc.Replies, mid)
		}
	}
}

func (m *astudioManager) evictExcessSubscriptions(ctx context.Context, ws *astudioWSClient, keepRawID string) {
	m.mu.Lock()
	type subEntry struct {
		rawID string
		subID string
		at    time.Time
	}
	var subs []subEntry
	for rawID, sc := range m.sessions {
		if sc.SubscriptionID != "" && rawID != keepRawID {
			subs = append(subs, subEntry{rawID: rawID, subID: sc.SubscriptionID, at: sc.LastAccessed})
		}
	}
	if len(subs) < astudioMaxSubscribedSessions {
		m.mu.Unlock()
		return
	}
	sort.Slice(subs, func(i, j int) bool { return subs[i].at.Before(subs[j].at) })
	evict := subs[0]
	if sc := m.sessions[evict.rawID]; sc != nil && sc.SubscriptionID == evict.subID {
		sc.SubscriptionID = ""
	}
	delete(m.subToSession, evict.subID)
	m.mu.Unlock()

	_ = ws.Call(ctx, "session.unsubscribe", map[string]any{"subscription_id": evict.subID}, nil)
}

func (m *astudioManager) handleNotification(gen uint64, method string, rawParams json.RawMessage) {
	m.mu.RLock()
	stale := m.connGen != gen
	m.mu.RUnlock()
	if stale {
		return
	}
	switch method {
	case "device.status":
		var p struct {
			Online bool `json:"online"`
		}
		if json.Unmarshal(rawParams, &p) == nil {
			m.mu.Lock()
			if m.connGen != gen {
				m.mu.Unlock()
				return
			}
			prev := m.desktopOnline
			m.desktopOnline = p.Online
			if p.Online {
				m.lastErr = ""
			}
			m.mu.Unlock()
			m.notifyChange()
			if p.Online && !prev {
				go func() {
					m.mu.RLock()
					ctx := m.rootCtx
					m.mu.RUnlock()
					if ctx != nil {
						_ = m.RefreshCatalog(ctx)
					}
				}()
			}
		}
	case "device.access-invalidated":
		var p struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(rawParams, &p)
		m.mu.Lock()
		if m.connGen != gen {
			m.mu.Unlock()
			return
		}
		m.desktopOnline = false
		m.connected = false
		m.reauthHalted = true
		if p.Reason == "reauth_required" {
			m.lastErr = "AStudio 远程访问权限已被撤销，请重新扫码登录"
		} else {
			m.lastErr = "AStudio 桌面端已关闭远程控制权限"
		}
		m.mu.Unlock()
		m.notifyChange()
	case "catalog.changed":
		go func() {
			m.mu.RLock()
			stale := m.connGen != gen
			ctx := m.rootCtx
			m.mu.RUnlock()
			if !stale && ctx != nil {
				_ = m.RefreshCatalog(ctx)
			}
		}()
	case "session.snapshot":
		m.applySessionSnapshot(gen, rawParams)
	case "session.sync-state":
		m.applySessionSyncState(gen, rawParams)
	case "session.frames":
		m.applySessionFrames(gen, rawParams)
	case "session.event":
		m.applySessionEvent(gen, rawParams)
	}
}

func (m *astudioManager) resolveSessionBySubLocked(subID, sessionID string) *astudioSessionCache {
	rawID := strings.TrimSpace(sessionID)
	if rawID == "" && strings.TrimSpace(subID) != "" {
		rawID = m.subToSession[strings.TrimSpace(subID)]
	}
	if rawID == "" {
		return nil
	}
	sc := m.sessions[rawID]
	if sc == nil {
		sc = &astudioSessionCache{
			Summary: astudioSessionSummaryWire{ID: rawID},
			Replies: make(map[string]*astudioReplyStreamState),
		}
		m.sessions[rawID] = sc
	}
	return sc
}

func (m *astudioManager) applySessionSnapshot(gen uint64, rawParams json.RawMessage) {
	var p struct {
		SubscriptionID string                  `json:"subscription_id"`
		SessionID      string                  `json:"session_id"`
		Snapshot       astudioSessionStateWire `json:"snapshot"`
	}
	if err := json.Unmarshal(rawParams, &p); err != nil {
		return
	}
	m.mu.Lock()
	if m.connGen != gen {
		m.mu.Unlock()
		return
	}
	sc := m.resolveSessionBySubLocked(p.SubscriptionID, p.SessionID)
	if sc == nil {
		m.mu.Unlock()
		return
	}
	if len(p.Snapshot.Turns) > 0 {
		sc.Turns = mergeAStudioTurns(nil, p.Snapshot.Turns)
	}
	sc.ActiveTurn = p.Snapshot.ActiveTurn
	sc.PendingMessages = p.Snapshot.PendingMessages
	sc.WaitingItems = p.Snapshot.WaitingItems
	sc.Replies = make(map[string]*astudioReplyStreamState)
	for _, ar := range p.Snapshot.ActiveReplies {
		applyActiveReplyFrames(sc, ar.MessageID, ar.TurnID, ar.Frames)
	}
	sc.OptimisticMsg = nil
	pruneCompletedRepliesLocked(sc)
	sc.Revision++
	m.mu.Unlock()
	m.notifyChange()
}

func (m *astudioManager) applySessionSyncState(gen uint64, rawParams json.RawMessage) {
	var p struct {
		SubscriptionID string                  `json:"subscription_id"`
		SessionID      string                  `json:"session_id"`
		State          astudioSessionStateWire `json:"state"`
	}
	if err := json.Unmarshal(rawParams, &p); err != nil {
		return
	}
	var refreshID string
	m.mu.Lock()
	if m.connGen != gen {
		m.mu.Unlock()
		return
	}
	sc := m.resolveSessionBySubLocked(p.SubscriptionID, p.SessionID)
	if sc == nil {
		m.mu.Unlock()
		return
	}
	prevActive := ""
	if sc.ActiveTurn != nil {
		prevActive = sc.ActiveTurn.TurnID
	}
	sc.ActiveTurn = p.State.ActiveTurn
	if p.State.PendingMessages != nil {
		sc.PendingMessages = p.State.PendingMessages
	}
	if p.State.WaitingItems != nil {
		sc.WaitingItems = p.State.WaitingItems
		sc.Summary.HasPendingApprovals = false
		sc.Summary.HasPendingUserInput = false
		for _, w := range sc.WaitingItems {
			if w.Responding {
				continue
			}
			if w.Kind == "approval" {
				sc.Summary.HasPendingApprovals = true
			} else {
				sc.Summary.HasPendingUserInput = true
			}
		}
	}
	nextActive := ""
	if sc.ActiveTurn != nil {
		nextActive = sc.ActiveTurn.TurnID
		sc.Turns = upsertAStudioTurn(sc.Turns, *sc.ActiveTurn)
	} else if prevActive != "" {
		// Active turn finished: drop stale reply buffers for prevActive.
		for mid, rep := range sc.Replies {
			if rep != nil && rep.TurnID == prevActive {
				delete(sc.Replies, mid)
			}
		}
	}
	if prevActive != nextActive || (prevActive != "" && nextActive == "") {
		refreshID = sc.Summary.ID
		sc.OptimisticMsg = nil
	}
	sc.Revision++
	m.mu.Unlock()
	m.notifyChange()

	if refreshID != "" {
		go func() {
			ws, online, curGen := m.activeWSWithGen()
			if ws == nil || !online || curGen != gen {
				return
			}
			m.mu.RLock()
			ctx := m.rootCtx
			m.mu.RUnlock()
			if ctx != nil {
				_ = m.fetchTurnList(ctx, ws, refreshID)
			}
		}()
	}
}

func (m *astudioManager) applySessionFrames(gen uint64, rawParams json.RawMessage) {
	var p struct {
		SubscriptionID string                  `json:"subscription_id"`
		SessionID      string                  `json:"session_id"`
		MessageID      string                  `json:"message_id"`
		TurnID         string                  `json:"turn_id"`
		Frames         []astudioReplyFrameWire `json:"frames"`
	}
	if err := json.Unmarshal(rawParams, &p); err != nil || p.MessageID == "" {
		return
	}
	m.mu.Lock()
	if m.connGen != gen {
		m.mu.Unlock()
		return
	}
	sc := m.resolveSessionBySubLocked(p.SubscriptionID, p.SessionID)
	if sc == nil {
		m.mu.Unlock()
		return
	}
	changed := applyActiveReplyFrames(sc, p.MessageID, p.TurnID, p.Frames)
	if changed {
		sc.Revision++
	}
	m.mu.Unlock()
	if changed {
		m.notifyChange()
	}
}

func (m *astudioManager) applySessionEvent(gen uint64, rawParams json.RawMessage) {
	var p struct {
		SubscriptionID string `json:"subscription_id"`
		SessionID      string `json:"session_id"`
		Event          struct {
			Type     string               `json:"type"`
			TurnID   string               `json:"turn_id"`
			TurnID2  string               `json:"turnId"`
			Activity *astudioActivityWire `json:"activity,omitempty"`
			Message  *astudioMessageWire  `json:"message,omitempty"`
		} `json:"event"`
	}
	if err := json.Unmarshal(rawParams, &p); err != nil {
		return
	}
	var refreshID string
	m.mu.Lock()
	if m.connGen != gen {
		m.mu.Unlock()
		return
	}
	sc := m.resolveSessionBySubLocked(p.SubscriptionID, p.SessionID)
	if sc == nil {
		m.mu.Unlock()
		return
	}
	turnID := firstNonEmpty(p.Event.TurnID, p.Event.TurnID2)
	if p.Event.Activity != nil {
		act := *p.Event.Activity
		if turnID == "" {
			turnID = firstNonEmpty(act.TurnID, act.TurnIDAlt)
		}
		if turnID != "" {
			upsertAStudioTurnActivity(sc, turnID, act)
		}
	}
	if p.Event.Message != nil && turnID != "" {
		upsertAStudioTurnMessage(sc, turnID, *p.Event.Message)
		if !p.Event.Message.Streaming {
			delete(sc.Replies, p.Event.Message.canonicalID())
		}
	}
	if p.Event.Type == "turn.completed" || p.Event.Type == "turn.aborted" {
		refreshID = sc.Summary.ID
	}
	sc.Revision++
	m.mu.Unlock()
	m.notifyChange()

	if refreshID != "" {
		go func() {
			ws, online, curGen := m.activeWSWithGen()
			if ws == nil || !online || curGen != gen {
				return
			}
			m.mu.RLock()
			ctx := m.rootCtx
			m.mu.RUnlock()
			if ctx != nil {
				_ = m.fetchTurnList(ctx, ws, refreshID)
			}
		}()
	}
}

func applyActiveReplyFrames(sc *astudioSessionCache, msgID, turnID string, frames []astudioReplyFrameWire) bool {
	if sc.Replies == nil {
		sc.Replies = make(map[string]*astudioReplyStreamState)
	}
	st := sc.Replies[msgID]
	if st == nil {
		st = &astudioReplyStreamState{
			TurnID: turnID,
			Seen:   make(map[string]bool),
		}
		sc.Replies[msgID] = st
	}
	if st.TurnID == "" && turnID != "" {
		st.TurnID = turnID
	}
	changed := false
	for _, fr := range frames {
		if fr.Sequence > 0 && fr.Sequence <= st.Cursor {
			continue
		}
		if st.TurnID == "" && fr.Event.TurnID != "" {
			st.TurnID = fr.Event.TurnID
		}
		if fr.Event.EventID != "" && st.Seen[fr.Event.EventID] {
			if fr.Sequence > st.Cursor {
				st.Cursor = fr.Sequence
			}
			continue
		}
		if fr.Event.Type == "content.delta" && (fr.Event.Payload.StreamKind == "" || fr.Event.Payload.StreamKind == "assistant_text") && fr.Event.Payload.Delta != "" {
			st.Text += fr.Event.Payload.Delta
			changed = true
		}
		if fr.Event.EventID != "" {
			st.Seen[fr.Event.EventID] = true
		}
		if fr.Sequence > st.Cursor {
			st.Cursor = fr.Sequence
		}
	}
	return changed
}

func mergeAStudioTurns(existing, incoming []astudioTurnWire) []astudioTurnWire {
	byID := make(map[string]astudioTurnWire, len(existing)+len(incoming))
	var order []string
	for _, t := range existing {
		if t.TurnID == "" {
			continue
		}
		if _, ok := byID[t.TurnID]; !ok {
			order = append(order, t.TurnID)
		}
		byID[t.TurnID] = t
	}
	for _, t := range incoming {
		if t.TurnID == "" {
			continue
		}
		if prev, ok := byID[t.TurnID]; ok {
			if len(t.Messages) == 0 && len(prev.Messages) > 0 {
				t.Messages = prev.Messages
			}
			if len(t.Activities) == 0 && len(prev.Activities) > 0 {
				t.Activities = prev.Activities
			}
		} else {
			order = append(order, t.TurnID)
		}
		byID[t.TurnID] = t
	}
	out := make([]astudioTurnWire, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	sort.SliceStable(out, func(i, j int) bool {
		ti := parseAStudioTimeMs(firstNonEmpty(out[i].RequestedAt, out[i].StartedAt, out[i].CompletedAt))
		tj := parseAStudioTimeMs(firstNonEmpty(out[j].RequestedAt, out[j].StartedAt, out[j].CompletedAt))
		if ti == 0 || tj == 0 {
			return false
		}
		return ti < tj
	})
	return out
}

func upsertAStudioTurn(turns []astudioTurnWire, t astudioTurnWire) []astudioTurnWire {
	if t.TurnID == "" {
		return turns
	}
	for i := range turns {
		if turns[i].TurnID == t.TurnID {
			if len(t.Messages) == 0 && len(turns[i].Messages) > 0 {
				t.Messages = turns[i].Messages
			}
			if len(t.Activities) == 0 && len(turns[i].Activities) > 0 {
				t.Activities = turns[i].Activities
			}
			turns[i] = t
			return turns
		}
	}
	return append(turns, t)
}

func upsertAStudioTurnActivity(sc *astudioSessionCache, turnID string, act astudioActivityWire) {
	for i := range sc.Turns {
		if sc.Turns[i].TurnID != turnID {
			continue
		}
		for j := range sc.Turns[i].Activities {
			if act.ID != "" && sc.Turns[i].Activities[j].ID == act.ID {
				sc.Turns[i].Activities[j] = act
				return
			}
		}
		sc.Turns[i].Activities = append(sc.Turns[i].Activities, act)
		return
	}
	sc.Turns = append(sc.Turns, astudioTurnWire{
		TurnID:      turnID,
		State:       "running",
		RequestedAt: act.CreatedAt,
		Activities:  []astudioActivityWire{act},
	})
}

func upsertAStudioTurnMessage(sc *astudioSessionCache, turnID string, msg astudioMessageWire) {
	mid := msg.canonicalID()
	for i := range sc.Turns {
		if sc.Turns[i].TurnID != turnID {
			continue
		}
		for j := range sc.Turns[i].Messages {
			if mid != "" && sc.Turns[i].Messages[j].canonicalID() == mid {
				sc.Turns[i].Messages[j] = msg
				return
			}
		}
		sc.Turns[i].Messages = append(sc.Turns[i].Messages, msg)
		return
	}
	sc.Turns = append(sc.Turns, astudioTurnWire{
		TurnID:      turnID,
		State:       "running",
		RequestedAt: msg.CreatedAt,
		Messages:    []astudioMessageWire{msg},
	})
}

// --- Mapping AStudio Sessions to iFlyTerm Summaries & Transcripts ---

func (m *astudioManager) ListTabsAndConversations() ([]AgyTabSummary, []AgyConversationSummary) {
	if m == nil {
		return nil, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.sessions) == 0 {
		return nil, nil
	}

	type entry struct {
		rawID string
		sc    *astudioSessionCache
		ts    int64
	}
	list := make([]entry, 0, len(m.sessions))
	for rawID, sc := range m.sessions {
		ts := parseAStudioTimeMs(firstNonEmpty(sc.Summary.UpdatedAt, sc.Summary.CreatedAt))
		list = append(list, entry{rawID: rawID, sc: sc, ts: ts})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].sc.Summary.IsPinned != list[j].sc.Summary.IsPinned {
			return list[i].sc.Summary.IsPinned
		}
		return list[i].ts > list[j].ts
	})

	var tabs []AgyTabSummary
	var convs []AgyConversationSummary
	activeCount := 0

	for _, e := range list {
		sc := e.sc
		convID := formatConvID(providerAStudio, e.rawID)
		runState, stateReason := computeAStudioRunState(sc)
		var reviewKind string
		var reviewTargetSeq int
		if runState == stateNeedsReview {
			items := buildAStudioChatItems(sc)
			pq := buildAStudioPendingQuestion(sc, len(items))
			reviewKind, reviewTargetSeq = astudioReviewMeta(runState, stateReason, items, pq)
		}
		title := strings.TrimSpace(sc.Summary.Title)
		if title == "" {
			title = "AStudio 对话"
		}
		cwd := sc.WorkspaceRoot
		if cwd == "" && sc.ProjectTitle != "" {
			cwd = sc.ProjectTitle
		}
		updatedAt := firstNonEmpty(sc.Summary.UpdatedAt, sc.Summary.CreatedAt)
		preview := buildAStudioPreview(sc)
		vpid := m.pidBySession[e.rawID]

		// Expose running / waiting / pinned / recently updated sessions as live active tabs
		// whenever the desktop AStudio host is online so Web Chat and Android can chat immediately.
		isHot := m.desktopOnline && vpid > 0 && (runState == stateRunning || runState == stateNeedsReview || sc.Summary.IsPinned || sc.SubscriptionID != "" || activeCount < astudioMaxActiveTabs)
		boundPID := uint32(0)
		if isHot {
			boundPID = vpid
			activeCount++
			tabs = append(tabs, AgyTabSummary{
				WTPID:           vpid,
				HasAgy:          true,
				Provider:        providerAStudio,
				Title:           title,
				Cwd:             cwd,
				ConversationID:  convID,
				BindSource:      "astudio-remote",
				RunState:        runState,
				StateReason:     stateReason,
				StateSeq:        int(sc.Revision),
				ReviewKind:      reviewKind,
				ReviewTargetSeq: reviewTargetSeq,
				Preview:         preview,
				UpdatedAt:       updatedAt,
				LastActiveAt:    e.ts,
			})
		}

		convs = append(convs, AgyConversationSummary{
			ConversationID:  convID,
			Provider:        providerAStudio,
			Title:           title,
			Cwd:             cwd,
			Preview:         preview,
			UpdatedAt:       updatedAt,
			LastActiveAt:    e.ts,
			MessageCount:    countAStudioMessages(sc),
			BoundPID:        boundPID,
			RunState:        runState,
			StateReason:     stateReason,
			StateSeq:        int(sc.Revision),
			ReviewKind:      reviewKind,
			ReviewTargetSeq: reviewTargetSeq,
		})
	}
	return tabs, convs
}

// astudioReviewMeta computes structured review_kind and message-level review_target_seq
// for AStudio sessions. It NEVER uses sc.Revision as a message seq.
func astudioReviewMeta(runState, stateReason string, items []AgyChatItem, pendingQ *AgyPendingQuestion) (string, int) {
	if runState != stateNeedsReview {
		return "", 0
	}
	rk := reviewKindFromTranscript(runState, stateReason)
	if rk == "" || rk == reviewKindPermissionHook {
		rk = reviewKindQuestion
	}
	targetSeq := 0
	if pendingQ != nil && pendingQ.Seq > 0 {
		targetSeq = pendingQ.Seq
	} else if len(items) > 0 {
		targetSeq = items[len(items)-1].Seq
	}
	return rk, targetSeq
}

// GetTranscript converts an AStudio session cache into iFlyTerm's native cachedTranscript
// and optional AgyPendingQuestion (covering both approval and user-input waiting items).
func (m *astudioManager) GetTranscript(rawID string) (cachedTranscript, *AgyPendingQuestion, uint32, error) {
	if m == nil {
		return cachedTranscript{}, nil, 0, errors.New("AStudio manager unavailable")
	}
	m.mu.RLock()
	sc := m.sessions[rawID]
	online := m.desktopOnline
	vpid := m.pidBySession[rawID]
	if sc == nil {
		m.mu.RUnlock()
		return cachedTranscript{}, nil, 0, os.ErrNotExist
	}
	title := strings.TrimSpace(sc.Summary.Title)
	if title == "" {
		title = "AStudio 对话"
	}
	runState, stateReason := computeAStudioRunState(sc)
	items := buildAStudioChatItems(sc)
	pendingQ := buildAStudioPendingQuestion(sc, len(items))
	_, reviewTargetSeq := astudioReviewMeta(runState, stateReason, items, pendingQ)
	rev := int(sc.Revision)
	m.mu.RUnlock()

	if !online {
		vpid = 0
	}
	ct := cachedTranscript{
		items:           items,
		runState:        runState,
		stateReason:     stateReason,
		stateSeq:        rev,
		reviewTargetSeq: reviewTargetSeq,
		lastSeq:         len(items),
		title:           title,
		accessed:        time.Now(),
	}
	return ct, pendingQ, vpid, nil
}

func computeAStudioRunState(sc *astudioSessionCache) (state, reason string) {
	if sc == nil {
		return stateIdle, ""
	}
	for _, w := range sc.WaitingItems {
		if w.Responding {
			continue
		}
		if w.Kind == "approval" {
			return stateNeedsReview, "approval"
		}
		return stateNeedsReview, "question"
	}
	if sc.Summary.HasPendingApprovals {
		return stateNeedsReview, "approval"
	}
	if sc.Summary.HasPendingUserInput {
		return stateNeedsReview, "question"
	}
	if sc.ActiveTurn != nil && sc.ActiveTurn.State == "running" {
		return stateRunning, ""
	}
	if sc.Summary.LatestTurn != nil {
		switch strings.ToLower(sc.Summary.LatestTurn.State) {
		case "running", "starting", "in_progress":
			return stateRunning, ""
		case "error", "failed":
			return stateError, "error"
		}
	}
	if len(sc.Turns) > 0 {
		last := sc.Turns[len(sc.Turns)-1]
		switch strings.ToLower(last.State) {
		case "running", "starting", "in_progress":
			return stateRunning, ""
		case "error", "failed":
			return stateError, "error"
		}
	}
	return stateIdle, ""
}

func countAStudioMessages(sc *astudioSessionCache) int {
	if sc == nil {
		return 0
	}
	n := len(sc.PendingMessages)
	for _, t := range sc.Turns {
		n += len(t.Messages)
	}
	return n
}

func buildAStudioPreview(sc *astudioSessionCache) string {
	if sc == nil {
		return ""
	}
	for i := len(sc.Turns) - 1; i >= 0; i-- {
		msgs := sc.Turns[i].Messages
		for j := len(msgs) - 1; j >= 0; j-- {
			txt := strings.TrimSpace(msgs[j].Text)
			if txt != "" {
				return truncateRunesAStudio(txt, 120)
			}
		}
	}
	if sc.ProjectTitle != "" {
		return sc.ProjectTitle
	}
	return ""
}

func sortedReplyKeys(replies map[string]*astudioReplyStreamState) []string {
	if len(replies) == 0 {
		return nil
	}
	keys := make([]string, 0, len(replies))
	for k := range replies {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func buildAStudioChatItems(sc *astudioSessionCache) []AgyChatItem {
	var items []AgyChatItem
	seq := 0
	usedReplyIDs := make(map[string]bool)
	replyKeys := sortedReplyKeys(sc.Replies)

	for _, turn := range sc.Turns {
		tools := extractAStudioTurnTools(turn.Activities)
		assistantAttachedTools := false

		for _, msg := range turn.Messages {
			mid := msg.canonicalID()
			role := strings.ToLower(strings.TrimSpace(msg.Role))
			if role != "user" && role != "assistant" && role != "system" {
				role = "assistant"
			}
			text := msg.Text
			if role == "assistant" && mid != "" {
				if rep := sc.Replies[mid]; rep != nil && rep.Text != "" {
					usedReplyIDs[mid] = true
					if len(rep.Text) > len(text) {
						text = rep.Text
					}
				}
			}
			var itemAttachments []AgyChatAttachment
			if len(msg.Attachments) > 0 {
				itemAttachments = make([]AgyChatAttachment, 0, len(msg.Attachments))
				for _, a := range msg.Attachments {
					if strings.TrimSpace(a.Name) == "" {
						continue
					}
					itemAttachments = append(itemAttachments, AgyChatAttachment{
						Name:      strings.TrimSpace(a.Name),
						MimeType:  strings.TrimSpace(a.MimeType),
						SizeBytes: a.SizeBytes,
					})
				}
			}
			if strings.TrimSpace(text) == "" && len(msg.Attachments) > 0 {
				var names []string
				for _, a := range msg.Attachments {
					if a.Name != "" {
						names = append(names, a.Name)
					}
				}
				if len(names) > 0 {
					text = "[附件] " + strings.Join(names, ", ")
				}
			}
			status := "done"
			if msg.Streaming || (role == "assistant" && turn.State == "running") {
				status = "running"
			}
			if role == "assistant" && (turn.State == "error" || turn.State == "failed") {
				status = "error"
			}
			seq++
			item := AgyChatItem{
				Seq:         seq,
				ID:          firstNonEmpty(mid, fmt.Sprintf("%s-%d", turn.TurnID, seq)),
				Role:        role,
				Content:     text,
				Status:      status,
				CreatedAt:   firstNonEmpty(msg.CreatedAt, turn.RequestedAt),
				Attachments: itemAttachments,
			}
			if role == "assistant" && !assistantAttachedTools && len(tools) > 0 {
				item.Tools = tools
				assistantAttachedTools = true
			}
			items = append(items, item)
		}

		// Attach any streaming reply for this turn that isn't yet present in turn.Messages.
		for _, mid := range replyKeys {
			rep := sc.Replies[mid]
			if usedReplyIDs[mid] || rep == nil || rep.Text == "" {
				continue
			}
			if rep.TurnID != "" && rep.TurnID != turn.TurnID {
				continue
			}
			usedReplyIDs[mid] = true
			seq++
			item := AgyChatItem{
				Seq:       seq,
				ID:        mid,
				Role:      "assistant",
				Content:   rep.Text,
				Status:    "running",
				CreatedAt: firstNonEmpty(turn.StartedAt, turn.RequestedAt),
			}
			if !assistantAttachedTools && len(tools) > 0 {
				item.Tools = tools
				assistantAttachedTools = true
			}
			items = append(items, item)
		}

		if !assistantAttachedTools && len(tools) > 0 {
			seq++
			st := "done"
			if turn.State == "running" {
				st = "running"
			}
			items = append(items, AgyChatItem{
				Seq:       seq,
				ID:        turn.TurnID + ":tools",
				Role:      "assistant",
				Status:    st,
				CreatedAt: firstNonEmpty(turn.StartedAt, turn.RequestedAt),
				Tools:     tools,
			})
		}
	}

	// Render any remaining unattached live streaming replies in deterministic order.
	for _, mid := range replyKeys {
		rep := sc.Replies[mid]
		if usedReplyIDs[mid] || rep == nil || rep.Text == "" {
			continue
		}
		seq++
		items = append(items, AgyChatItem{
			Seq:     seq,
			ID:      mid,
			Role:    "assistant",
			Content: rep.Text,
			Status:  "running",
		})
	}

	// Render pending user messages queued on AStudio desktop.
	for _, pm := range sc.PendingMessages {
		seq++
		items = append(items, AgyChatItem{
			Seq:       seq,
			ID:        firstNonEmpty(pm.canonicalID(), fmt.Sprintf("pending-%d", seq)),
			Role:      "user",
			Content:   pm.Text,
			Status:    "done",
			CreatedAt: pm.CreatedAt,
		})
	}

	// Render local optimistic message briefly until desktop echoes it back.
	if sc.OptimisticMsg != nil && time.Now().Before(sc.OptimisticUntil) {
		found := false
		optID := sc.OptimisticMsg.canonicalID()
		for _, it := range items {
			if it.ID == optID {
				found = true
				break
			}
		}
		if !found {
			seq++
			items = append(items, AgyChatItem{
				Seq:       seq,
				ID:        optID,
				Role:      "user",
				Content:   sc.OptimisticMsg.Text,
				Status:    "done",
				CreatedAt: sc.OptimisticMsg.CreatedAt,
			})
		}
	}

	return items
}

func extractAStudioTurnTools(activities []astudioActivityWire) []AgyChatTool {
	if len(activities) == 0 {
		return nil
	}
	byKey := make(map[string]int)
	var out []AgyChatTool
	for _, act := range activities {
		k := strings.ToLower(strings.TrimSpace(act.Kind))
		if !strings.HasPrefix(k, "tool.") && k != "runtime.error" {
			continue
		}
		var payload struct {
			ToolName string `json:"toolName"`
			ItemType string `json:"itemType"`
			Detail   string `json:"detail"`
			Command  string `json:"command"`
			Status   string `json:"status"`
			Title    string `json:"title"`
			Summary  string `json:"summary"`
		}
		_ = json.Unmarshal(act.Payload, &payload)
		name := firstNonEmpty(payload.ToolName, payload.ItemType, act.Kind)
		summary := firstNonEmpty(payload.Summary, payload.Title, payload.Command, payload.Detail)
		status := "done"
		switch k {
		case "tool.started", "tool.updated":
			status = "running"
		case "tool.failed", "runtime.error":
			status = "error"
		case "tool.completed":
			if strings.EqualFold(payload.Status, "failed") || strings.EqualFold(payload.Status, "error") {
				status = "error"
			}
		}
		key := firstNonEmpty(act.ID, name+":"+summary)
		if idx, exists := byKey[key]; exists {
			if summary != "" {
				out[idx].Summary = truncateRunesAStudio(summary, 160)
			}
			out[idx].Status = status
			continue
		}
		byKey[key] = len(out)
		out = append(out, AgyChatTool{
			Name:        name,
			Summary:     truncateRunesAStudio(summary, 160),
			ArgsPreview: truncateRunesAStudio(payload.Command, 240),
			Status:      status,
		})
	}
	return out
}

func astudioApprovalChoices(w astudioWaitingItemWire) []astudioApprovalChoiceMeta {
	localize := func(label string) string {
		switch strings.TrimSpace(label) {
		case "Approve once":
			return "允许一次"
		case "Decline":
			return "拒绝"
		case "Cancel turn":
			return "终止当前任务"
		case "Don't ask again this turn":
			return "当前任务不再询问"
		case "Don't ask again for this session":
			return "本次会话不再询问"
		default:
			return strings.TrimSpace(label)
		}
	}
	var out []astudioApprovalChoiceMeta
	for _, opt := range w.Options {
		lbl := localize(opt.Label)
		if lbl == "" {
			if opt.Decision == "decline" {
				lbl = "拒绝"
			} else {
				lbl = "允许"
			}
		}
		out = append(out, astudioApprovalChoiceMeta{
			Label:    lbl,
			Decision: firstNonEmpty(opt.Decision, "accept"),
			OptionID: opt.OptionID,
		})
	}
	if len(out) == 0 {
		out = []astudioApprovalChoiceMeta{
			{Label: "允许一次", Decision: "accept"},
			{Label: "拒绝", Decision: "decline"},
		}
	}
	if w.CanStopTurn {
		out = append(out, astudioApprovalChoiceMeta{
			Label:        "终止当前任务",
			Decision:     "decline",
			IsCancelTurn: true,
		})
	}
	return out
}

func buildAStudioPendingQuestion(sc *astudioSessionCache, seq int) *AgyPendingQuestion {
	if sc == nil {
		return nil
	}
	for _, w := range sc.WaitingItems {
		if w.Responding {
			continue
		}
		if w.Kind == "approval" {
			choices := astudioApprovalChoices(w)
			opts := make([]string, 0, len(choices))
			for _, c := range choices {
				opts = append(opts, c.Label)
			}
			var qParts []string
			title := strings.TrimSpace(w.Title)
			if title == "" {
				title = "AStudio 请求批准执行操作"
			}
			qParts = append(qParts, "[AStudio 审批] "+title)
			if d := strings.TrimSpace(w.Description); d != "" && d != title {
				qParts = append(qParts, truncateRunesAStudio(d, 300))
			} else if cmd := strings.TrimSpace(w.Command); cmd != "" {
				qParts = append(qParts, truncateRunesAStudio(cmd, 300))
			}
			return &AgyPendingQuestion{
				Seq: seq,
				ID:  "astudio-wait:" + w.WaitingItemID,
				Questions: []AgyQuestion{{
					Question:      strings.Join(qParts, "\n"),
					IsMultiSelect: false,
					Options:       opts,
				}},
			}
		}
		if len(w.Questions) > 0 {
			qs := make([]AgyQuestion, 0, len(w.Questions))
			for _, q := range w.Questions {
				opts := make([]string, 0, len(q.Options))
				for _, o := range q.Options {
					lbl := firstNonEmpty(o.Label, o.Value)
					if lbl != "" {
						opts = append(opts, lbl)
					}
				}
				prompt := strings.TrimSpace(q.Question)
				if q.Header != "" && !strings.HasPrefix(prompt, q.Header) {
					prompt = q.Header + ": " + prompt
				}
				qs = append(qs, AgyQuestion{
					Question:      prompt,
					IsMultiSelect: q.Multiple,
					Options:       opts,
				})
			}
			return &AgyPendingQuestion{
				Seq:       seq,
				ID:        "astudio-wait:" + w.WaitingItemID,
				Questions: qs,
			}
		}
	}
	return nil
}

// --- Write Operations (message.send / turn.interrupt / approval.respond / user-input.respond) ---

func (m *astudioManager) SendMessage(ctx context.Context, rawID, projectID, text string) (sessionID string, err error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", errors.New("empty message text")
	}
	rawID = strings.TrimSpace(rawID)
	if rawID == "" {
		// Creating a new session reads desktop global defaults; serialize with CreateSessionWithOptions
		// and global UpdateSessionSettings to avoid inheriting temporary overrides.
		m.createMu.Lock()
		defer m.createMu.Unlock()
	}
	ws, online := m.activeWS()
	if ws == nil || !online {
		return "", errors.New("AStudio 桌面端当前未在线，无法发送消息")
	}

	reqID := astudioRandomHex16()
	msgID := astudioRandomHex16()
	params := map[string]any{
		"request_id": reqID,
		"message": map[string]any{
			"message_id":  msgID,
			"text":        text,
			"attachments": []any{},
		},
	}
	if strings.TrimSpace(rawID) != "" {
		params["session_id"] = strings.TrimSpace(rawID)
	} else if strings.TrimSpace(projectID) != "" {
		params["project_id"] = strings.TrimSpace(projectID)
	}

	var resp struct {
		SessionID string `json:"session_id"`
		MessageID string `json:"message_id"`
	}
	if err := ws.Call(ctx, "message.send", params, &resp); err != nil {
		return "", err
	}
	targetSession := firstNonEmpty(resp.SessionID, rawID)
	if targetSession == "" {
		return "", errors.New("AStudio 未返回有效的 session_id")
	}
	nowIso := time.Now().UTC().Format(time.RFC3339)

	m.mu.Lock()
	sc := m.sessions[targetSession]
	if sc == nil {
		sc = &astudioSessionCache{
			Summary: astudioSessionSummaryWire{
				ID:        targetSession,
				ProjectID: projectID,
				Title:     truncateRunesAStudio(text, 48),
				CreatedAt: nowIso,
				UpdatedAt: nowIso,
			},
			Replies: make(map[string]*astudioReplyStreamState),
		}
		m.sessions[targetSession] = sc
	}
	sc.Summary.UpdatedAt = nowIso
	sc.OptimisticMsg = &astudioMessageWire{
		ID:        firstNonEmpty(resp.MessageID, msgID),
		Role:      "user",
		Text:      text,
		CreatedAt: nowIso,
	}
	sc.OptimisticUntil = time.Now().Add(15 * time.Second)
	sc.Revision++
	m.virtualPIDForSessionLocked(targetSession)
	m.mu.Unlock()
	m.notifyChange()

	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = m.EnsureSessionLoaded(bgCtx, targetSession)
		if rawID == "" {
			_ = m.RefreshCatalog(bgCtx)
		}
	}()
	return targetSession, nil
}

func (m *astudioManager) SendControl(ctx context.Context, rawID, control string) error {
	ctrl := strings.ToLower(strings.TrimSpace(control))
	switch ctrl {
	case "ctrl+c", "ctrl_c", "esc", "escape", "interrupt", "stop":
	default:
		return astudioBadRequestError{msg: fmt.Sprintf("AStudio 暂不支持控制指令 %q", control)}
	}
	ws, online := m.activeWS()
	if ws == nil || !online {
		return errors.New("AStudio 桌面端当前未在线")
	}

	turnID := m.findActiveTurnID(rawID)
	if turnID == "" {
		_ = m.fetchTurnList(ctx, ws, rawID)
		turnID = m.findActiveTurnID(rawID)
	}
	if turnID == "" {
		return errors.New("当前没有运行中的 AStudio 回复可中断")
	}

	params := map[string]any{
		"request_id": astudioRandomHex16(),
		"session_id": rawID,
		"turn_id":    turnID,
	}
	if err := ws.Call(ctx, "turn.interrupt", params, nil); err != nil {
		return err
	}
	m.notifyChange()
	return nil
}

func (m *astudioManager) findActiveTurnID(rawID string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	sc := m.sessions[rawID]
	if sc == nil {
		return ""
	}
	if sc.ActiveTurn != nil && sc.ActiveTurn.TurnID != "" {
		return sc.ActiveTurn.TurnID
	}
	if sc.Summary.LatestTurn != nil && strings.EqualFold(sc.Summary.LatestTurn.State, "running") {
		return sc.Summary.LatestTurn.TurnID
	}
	for i := len(sc.Turns) - 1; i >= 0; i-- {
		if strings.EqualFold(sc.Turns[i].State, "running") {
			return sc.Turns[i].TurnID
		}
	}
	return ""
}

func (m *astudioManager) AnswerWaiting(ctx context.Context, rawID string, answers []agyAnswerItem) error {
	ws, online := m.activeWS()
	if ws == nil || !online {
		return errors.New("AStudio 桌面端当前未在线")
	}
	m.mu.RLock()
	sc := m.sessions[rawID]
	var target *astudioWaitingItemWire
	if sc != nil {
		for i := range sc.WaitingItems {
			if !sc.WaitingItems[i].Responding {
				cp := sc.WaitingItems[i]
				target = &cp
				break
			}
		}
	}
	m.mu.RUnlock()

	if target == nil {
		return errors.New("当前没有待处理的 AStudio 审批或提问")
	}

	if target.Kind == "approval" {
		choices := astudioApprovalChoices(*target)
		var chosen astudioApprovalChoiceMeta
		matched := false
		if len(answers) > 0 {
			ans := answers[0]
			if len(ans.SelectedIndices) > 0 {
				idx := ans.SelectedIndices[0]
				if idx >= 0 && idx < len(choices) {
					chosen = choices[idx]
					matched = true
				}
			} else if ans.UseOther && strings.TrimSpace(ans.OtherText) != "" {
				picked := strings.TrimSpace(ans.OtherText)
				for _, c := range choices {
					if strings.EqualFold(c.Label, picked) || (c.OptionID != "" && strings.EqualFold(c.OptionID, picked)) {
						chosen = c
						matched = true
						break
					}
				}
			}
		}
		if !matched {
			return errors.New("无效的 AStudio 审批选项，请明确选择允许或拒绝")
		}
		if chosen.IsCancelTurn {
			return m.SendControl(ctx, rawID, "interrupt")
		}
		params := map[string]any{
			"request_id":      astudioRandomHex16(),
			"session_id":      rawID,
			"waiting_item_id": target.WaitingItemID,
			"decision":        chosen.Decision,
			"client_kind":     "web",
		}
		if target.TurnID != "" {
			params["turn_id"] = target.TurnID
		}
		if target.LifecycleGeneration != "" {
			params["lifecycle_generation"] = target.LifecycleGeneration
		}
		if chosen.OptionID != "" {
			params["option_id"] = chosen.OptionID
		}
		if err := ws.Call(ctx, "approval.respond", params, nil); err != nil {
			return err
		}
	} else {
		ansMap := make(map[string]any, len(target.Questions))
		for idx, q := range target.Questions {
			vals := make([]string, 0)
			if idx < len(answers) {
				ans := answers[idx]
				for _, optIdx := range ans.SelectedIndices {
					if optIdx < 0 || optIdx >= len(q.Options) {
						continue
					}
					v := firstNonEmpty(q.Options[optIdx].Value, q.Options[optIdx].Label)
					if v != "" {
						vals = append(vals, v)
					}
				}
				if ans.UseOther {
					if ct := strings.TrimSpace(ans.OtherText); ct != "" {
						vals = append(vals, ct)
					}
				}
			}
			if q.Multiple {
				ansMap[q.ID] = vals
			} else if len(vals) > 0 {
				ansMap[q.ID] = vals[0]
			} else {
				ansMap[q.ID] = nil
			}
		}
		params := map[string]any{
			"request_id":      astudioRandomHex16(),
			"session_id":      rawID,
			"waiting_item_id": target.WaitingItemID,
			"answers":         ansMap,
			"client_kind":     "web",
		}
		if target.TurnID != "" {
			params["turn_id"] = target.TurnID
		}
		if target.LifecycleGeneration != "" {
			params["lifecycle_generation"] = target.LifecycleGeneration
		}
		if err := ws.Call(ctx, "user-input.respond", params, nil); err != nil {
			return err
		}
	}

	m.mu.Lock()
	if cur := m.sessions[rawID]; cur != nil {
		hasPendingApproval := false
		hasPendingInput := false
		for i := range cur.WaitingItems {
			if cur.WaitingItems[i].WaitingItemID == target.WaitingItemID {
				cur.WaitingItems[i].Responding = true
			}
			if !cur.WaitingItems[i].Responding {
				if cur.WaitingItems[i].Kind == "approval" {
					hasPendingApproval = true
				} else {
					hasPendingInput = true
				}
			}
		}
		cur.Summary.HasPendingApprovals = hasPendingApproval
		cur.Summary.HasPendingUserInput = hasPendingInput
		cur.Revision++
	}
	m.mu.Unlock()
	m.notifyChange()
	return nil
}

// --- Model Selection, Settings & Role-Aware New Session ---

type astudioNewSessionOptions struct {
	Text            string
	TitleHint       string
	ProjectID       string
	Cwd             string
	ModelID         string
	ReasoningEffort string
	PermissionMode  string
}

func (m *astudioManager) ProjectsSnapshot() []astudioProjectWire {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]astudioProjectWire, 0, len(m.projects))
	for _, p := range m.projects {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsPinned != out[j].IsPinned {
			return out[i].IsPinned
		}
		return out[i].Title < out[j].Title
	})
	return out
}

func (m *astudioManager) ResolveProjectID(projectIDOrPath, cwd string) string {
	raw := strings.TrimSpace(projectIDOrPath)
	m.mu.RLock()
	defer m.mu.RUnlock()
	if raw != "" {
		if _, ok := m.projects[raw]; ok {
			return raw
		}
		normRaw := normalizeAStudioCrossPlatformPath(raw)
		for id, p := range m.projects {
			if strings.EqualFold(strings.TrimSpace(p.Title), raw) {
				return id
			}
			if root := normalizeAStudioCrossPlatformPath(p.WorkspaceRoot); root != "" && root == normRaw {
				return id
			}
		}
		if !strings.ContainsAny(raw, `/\`) {
			return raw
		}
	}
	if dir := normalizeAStudioCrossPlatformPath(cwd); dir != "" {
		bestID := ""
		bestLen := 0
		for id, p := range m.projects {
			root := normalizeAStudioCrossPlatformPath(p.WorkspaceRoot)
			if root == "" {
				continue
			}
			if dir == root {
				return id
			}
			if strings.HasPrefix(dir, root+"/") && len(root) > bestLen {
				bestID = id
				bestLen = len(root)
			}
		}
		if bestID != "" {
			return bestID
		}
	}
	return ""
}

// GetSessionSettings queries AStudio desktop for available models, permission modes, and
// current settings (for a specific rawSessionID or global new-task defaults when empty).
func (m *astudioManager) GetSessionSettings(ctx context.Context, rawSessionID string) (AStudioSettingsPayload, error) {
	ws, online := m.activeWS()
	if ws == nil || !online {
		return AStudioSettingsPayload{}, errors.New("AStudio 桌面端当前未在线，无法读取模型列表")
	}
	params := map[string]any{}
	rawSessionID = strings.TrimSpace(rawSessionID)
	if rawSessionID != "" {
		params["session_id"] = rawSessionID
	}
	var resp AStudioSettingsPayload
	if err := ws.Call(ctx, "session.settings.get", params, &resp); err != nil {
		return AStudioSettingsPayload{}, err
	}
	resp.Projects = m.ProjectsSnapshot()
	return resp, nil
}

// ResolveAStudioModelOption matches a model query by exact model_id, exact name, or
// unambiguous case-insensitive substring against enabled models.
func resolveAStudioModelOption(models []AStudioModelOption, query string) (AStudioModelOption, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return AStudioModelOption{}, errors.New("empty model query")
	}
	for _, mod := range models {
		if mod.ModelID == q {
			if mod.Disabled {
				return AStudioModelOption{}, fmt.Errorf("模型 %q 当前不可用: %s", mod.Name, mod.Detail)
			}
			return mod, nil
		}
	}
	low := strings.ToLower(q)
	for _, mod := range models {
		if strings.EqualFold(mod.ModelID, q) || strings.EqualFold(strings.TrimSpace(mod.Name), q) {
			if mod.Disabled {
				return AStudioModelOption{}, fmt.Errorf("模型 %q 当前不可用: %s", mod.Name, mod.Detail)
			}
			return mod, nil
		}
	}
	var matches []AStudioModelOption
	for _, mod := range models {
		if mod.Disabled {
			continue
		}
		if strings.Contains(strings.ToLower(mod.ModelID), low) || strings.Contains(strings.ToLower(mod.Name), low) {
			matches = append(matches, mod)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		names := make([]string, 0, len(matches))
		for _, m := range matches {
			names = append(names, fmt.Sprintf("%s (%s)", m.Name, m.ModelID))
		}
		return AStudioModelOption{}, fmt.Errorf("模型关键字 %q 匹配到多个候选，请指定更精确的 model_id: %s", q, strings.Join(names, ", "))
	}
	return AStudioModelOption{}, fmt.Errorf("未找到可用模型 %q", q)
}

func (m *astudioManager) updateSingleSettingField(ctx context.Context, ws *astudioWSClient, rawSessionID string, expectedVer int, field, value string) (AStudioSessionSettings, error) {
	params := map[string]any{
		"request_id":                astudioRandomHex16(),
		"expected_settings_version": expectedVer,
		"field":                     field,
		"value":                     value,
	}
	if rawSessionID != "" {
		params["session_id"] = rawSessionID
	}
	var resp struct {
		Settings AStudioSessionSettings `json:"settings"`
	}
	err := ws.Call(ctx, "session.settings.update", params, &resp)
	if err != nil {
		var rpcErr *astudioRPCError
		if errors.As(err, &rpcErr) && rpcErr.Reason == "state_conflict" {
			// Refresh version once on optimistic concurrency conflict.
			cur, gerr := m.GetSessionSettings(ctx, rawSessionID)
			if gerr != nil {
				return AStudioSessionSettings{}, err
			}
			params["request_id"] = astudioRandomHex16()
			params["expected_settings_version"] = cur.Settings.Version
			if rerr := ws.Call(ctx, "session.settings.update", params, &resp); rerr != nil {
				return AStudioSessionSettings{}, rerr
			}
			return resp.Settings, nil
		}
		return AStudioSessionSettings{}, err
	}
	return resp.Settings, nil
}

func validateAStudioPermissionMode(perm string) error {
	if perm == "" {
		return nil
	}
	switch perm {
	case "approval-required", "auto", "full-access":
		return nil
	default:
		return astudioBadRequestError{msg: fmt.Sprintf("无效的权限模式 %q（支持 approval-required / auto / full-access）", perm)}
	}
}

// UpdateSessionSettings updates model_id, reasoning_effort, and/or permission_mode on an
// existing AStudio session (or global new-task defaults when rawSessionID is empty).
func (m *astudioManager) UpdateSessionSettings(ctx context.Context, rawSessionID, modelQuery, reasoningEffort, permissionMode string) (AStudioSessionSettings, error) {
	rawSessionID = strings.TrimSpace(rawSessionID)
	modelQuery = strings.TrimSpace(modelQuery)
	reasoningEffort = strings.TrimSpace(reasoningEffort)
	permissionMode = strings.TrimSpace(permissionMode)
	if modelQuery == "" && reasoningEffort == "" && permissionMode == "" {
		return AStudioSessionSettings{}, astudioBadRequestError{msg: "至少需要指定 model_id、reasoning_effort 或 permission_mode 之一"}
	}
	if err := validateAStudioPermissionMode(permissionMode); err != nil {
		return AStudioSessionSettings{}, err
	}
	if rawSessionID == "" {
		// Serialize global default updates with CreateSessionWithOptions temporary overrides.
		m.createMu.Lock()
		defer m.createMu.Unlock()
	}
	ws, online := m.activeWS()
	if ws == nil || !online {
		return AStudioSessionSettings{}, errors.New("AStudio 桌面端当前未在线，无法修改设置")
	}

	cur, err := m.GetSessionSettings(ctx, rawSessionID)
	if err != nil {
		return AStudioSessionSettings{}, err
	}
	settings := cur.Settings

	// Pre-validate all requested fields before issuing any mutating RPC.
	var targetModel *AStudioModelOption
	nextAccountModel := settings.AccountModel
	if modelQuery != "" {
		resolved, rerr := resolveAStudioModelOption(cur.Models, modelQuery)
		if rerr != nil {
			return AStudioSessionSettings{}, astudioBadRequestError{msg: rerr.Error()}
		}
		isAcc := astudioAccountModelIDRe.MatchString(resolved.ModelID)
		if rawSessionID == "" && isAcc {
			return AStudioSessionSettings{}, astudioBadRequestError{msg: "自定义/本地/混合模型不支持设为全局默认，请在具体会话中切换或新建会话时指定"}
		}
		targetModel = &resolved
		nextAccountModel = isAcc
	}
	if reasoningEffort != "" && nextAccountModel {
		return AStudioSessionSettings{}, astudioBadRequestError{msg: "当前为自定义/混合模型，推理强度由电脑端配置，不支持单独修改"}
	}

	if targetModel != nil && settings.ModelID != targetModel.ModelID {
		settings, err = m.updateSingleSettingField(ctx, ws, rawSessionID, settings.Version, "model_id", targetModel.ModelID)
		if err != nil {
			return AStudioSessionSettings{}, err
		}
	}
	if reasoningEffort != "" && settings.ReasoningEffort != reasoningEffort {
		settings, err = m.updateSingleSettingField(ctx, ws, rawSessionID, settings.Version, "reasoning_effort", reasoningEffort)
		if err != nil {
			return AStudioSessionSettings{}, err
		}
	}
	if permissionMode != "" && settings.PermissionMode != permissionMode {
		settings, err = m.updateSingleSettingField(ctx, ws, rawSessionID, settings.Version, "permission_mode", permissionMode)
		if err != nil {
			return AStudioSessionSettings{}, err
		}
	}

	m.notifyChange()
	return settings, nil
}

// CreateSessionWithOptions creates a brand-new AStudio remote session with optional project
// binding, specific model selection (supporting both builtin cloud models and account custom/
// local/hybrid models via message.prepare-mode), reasoning effort, and permission mode.
func (m *astudioManager) CreateSessionWithOptions(ctx context.Context, opts astudioNewSessionOptions) (sessionID string, resolvedModel string, err error) {
	text := strings.TrimSpace(opts.Text)
	if text == "" {
		return "", "", astudioBadRequestError{msg: "empty message text"}
	}
	ws, online := m.activeWS()
	if ws == nil || !online {
		return "", "", errors.New("AStudio 桌面端当前未在线，无法创建会话")
	}

	projectID := m.ResolveProjectID(opts.ProjectID, opts.Cwd)
	modelQuery := strings.TrimSpace(opts.ModelID)
	effort := strings.TrimSpace(opts.ReasoningEffort)
	perm := strings.TrimSpace(opts.PermissionMode)
	if err := validateAStudioPermissionMode(perm); err != nil {
		return "", "", err
	}

	// Always serialize new-session creation (even without explicit overrides) so concurrent
	// creations never inherit a temporary global default override (e.g. full-access) or race
	// with UpdateSessionSettings("") global default mutations.
	m.createMu.Lock()
	defer m.createMu.Unlock()

	ws, online = m.activeWS()
	if ws == nil || !online {
		return "", "", errors.New("AStudio 桌面端当前未在线，无法创建会话")
	}

	var accountModelID string
	var origDefaults *AStudioSessionSettings
	var modifiedDefaultModel, modifiedDefaultEffort, modifiedDefaultPerm bool
	var curSettings AStudioSessionSettings

	if modelQuery != "" || effort != "" || perm != "" {
		cur, gerr := m.GetSessionSettings(ctx, "")
		if gerr != nil {
			return "", "", gerr
		}
		curSettings = cur.Settings
		savedOrig := cur.Settings
		origDefaults = &savedOrig

		var targetMod *AStudioModelOption
		if modelQuery != "" {
			mod, rerr := resolveAStudioModelOption(cur.Models, modelQuery)
			if rerr != nil {
				return "", "", astudioBadRequestError{msg: rerr.Error()}
			}
			resolvedModel = mod.ModelID
			targetMod = &mod
			if astudioAccountModelIDRe.MatchString(mod.ModelID) {
				accountModelID = mod.ModelID
			}
		}
		if effort != "" && (accountModelID != "" || (targetMod == nil && curSettings.AccountModel)) {
			return "", "", astudioBadRequestError{msg: "自定义/混合模型由电脑端配置推理强度，不支持在新建时单独指定 effort"}
		}

		// Restore desktop global defaults after message.send completes so per-role model or
		// permission overrides never permanently mutate the user's desktop default settings.
		defer func() {
			if origDefaults == nil || (!modifiedDefaultModel && !modifiedDefaultEffort && !modifiedDefaultPerm) {
				return
			}
			restoreCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s := curSettings
			if modifiedDefaultModel && origDefaults.ModelID != "" && !astudioAccountModelIDRe.MatchString(origDefaults.ModelID) {
				if next, rerr := m.updateSingleSettingField(restoreCtx, ws, "", s.Version, "model_id", origDefaults.ModelID); rerr == nil {
					s = next
				}
			}
			if modifiedDefaultEffort && origDefaults.ReasoningEffort != "" && !s.AccountModel {
				if next, rerr := m.updateSingleSettingField(restoreCtx, ws, "", s.Version, "reasoning_effort", origDefaults.ReasoningEffort); rerr == nil {
					s = next
				}
			}
			if modifiedDefaultPerm && origDefaults.PermissionMode != "" {
				if next, rerr := m.updateSingleSettingField(restoreCtx, ws, "", s.Version, "permission_mode", origDefaults.PermissionMode); rerr == nil {
					s = next
				}
			}
		}()

		if targetMod != nil && accountModelID == "" && curSettings.ModelID != targetMod.ModelID {
			curSettings, err = m.updateSingleSettingField(ctx, ws, "", curSettings.Version, "model_id", targetMod.ModelID)
			if err != nil {
				return "", "", err
			}
			modifiedDefaultModel = true
		}
		if effort != "" && accountModelID == "" && !curSettings.AccountModel && curSettings.ReasoningEffort != effort {
			curSettings, err = m.updateSingleSettingField(ctx, ws, "", curSettings.Version, "reasoning_effort", effort)
			if err != nil {
				return "", "", err
			}
			modifiedDefaultEffort = true
		}
		if perm != "" && curSettings.PermissionMode != perm {
			curSettings, err = m.updateSingleSettingField(ctx, ws, "", curSettings.Version, "permission_mode", perm)
			if err != nil {
				return "", "", err
			}
			modifiedDefaultPerm = true
		}
	}

	msgID := astudioRandomHex16()
	reqID := astudioRandomHex16()
	if accountModelID != "" {
		// Account custom/local/hybrid models use AStudio's two-step prepare-mode handshake.
		reqID = "mode-" + astudioRandomHex16()
		prepParams := map[string]any{
			"request_id":    reqID,
			"message_id":    msgID,
			"mode":          "model",
			"task_model_id": accountModelID,
		}
		if projectID != "" {
			prepParams["project_id"] = projectID
		}
		if err := ws.Call(ctx, "message.prepare-mode", prepParams, nil); err != nil {
			return "", "", fmt.Errorf("准备自定义/本地模型失败: %w", err)
		}
	}

	sendParams := map[string]any{
		"request_id": reqID,
		"message": map[string]any{
			"message_id":  msgID,
			"text":        text,
			"attachments": []any{},
		},
	}
	if projectID != "" {
		sendParams["project_id"] = projectID
	}

	var resp struct {
		SessionID string `json:"session_id"`
		MessageID string `json:"message_id"`
	}
	if err := ws.Call(ctx, "message.send", sendParams, &resp); err != nil {
		return "", "", err
	}
	targetSession := strings.TrimSpace(resp.SessionID)
	if targetSession == "" {
		return "", "", errors.New("AStudio 未返回有效的 session_id")
	}

	titleSeed := firstNonEmpty(opts.TitleHint, text)
	nowIso := time.Now().UTC().Format(time.RFC3339)
	m.mu.Lock()
	sc := m.sessions[targetSession]
	if sc == nil {
		sc = &astudioSessionCache{
			Summary: astudioSessionSummaryWire{
				ID:        targetSession,
				ProjectID: projectID,
				Title:     truncateRunesAStudio(titleSeed, 48),
				CreatedAt: nowIso,
				UpdatedAt: nowIso,
			},
			Replies: make(map[string]*astudioReplyStreamState),
		}
		if p, ok := m.projects[projectID]; ok {
			sc.ProjectTitle = p.Title
			sc.WorkspaceRoot = p.WorkspaceRoot
		}
		m.sessions[targetSession] = sc
	}
	sc.Summary.UpdatedAt = nowIso
	sc.OptimisticMsg = &astudioMessageWire{
		ID:        firstNonEmpty(resp.MessageID, msgID),
		Role:      "user",
		Text:      text,
		CreatedAt: nowIso,
	}
	sc.OptimisticUntil = time.Now().Add(15 * time.Second)
	sc.Revision++
	m.virtualPIDForSessionLocked(targetSession)
	m.mu.Unlock()
	m.notifyChange()

	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = m.EnsureSessionLoaded(bgCtx, targetSession)
		_ = m.RefreshCatalog(bgCtx)
	}()
	return targetSession, resolvedModel, nil
}

// --- HTTP API Routes for AStudio Remote Control Management ---

func registerAStudioRoutes(mux *http.ServeMux, checkAuth func(http.ResponseWriter, *http.Request) bool, am *astudioManager, roles *agyRoleStore) {
	if am == nil {
		return
	}

	mux.HandleFunc("/api/astudio/status", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		refresh := r.URL.Query().Get("refresh") == "1"
		sum := am.Status(r.Context(), refresh)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(sum)
	})

	mux.HandleFunc("/api/astudio/qr-code", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		res, err := am.auth.CreateWechatQR(r.Context())
		if err != nil {
			http.Error(w, sanitizeAStudioErrorText(err.Error()), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(res)
	})

	mux.HandleFunc("/api/astudio/qr-poll", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
		var req struct {
			FD        string `json:"fd"`
			AccountID string `json:"account_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		res, err := am.auth.PollWechatQR(r.Context(), req.FD, req.AccountID)
		if err != nil {
			http.Error(w, sanitizeAStudioErrorText(err.Error()), http.StatusBadGateway)
			return
		}
		if res.Status == "authenticated" {
			am.mu.Lock()
			am.devices = res.Devices
			am.mu.Unlock()
			am.Reconnect(true)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(res)
	})

	mux.HandleFunc("/api/astudio/devices", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		devs, err := am.auth.QueryDesktopDevices(r.Context())
		if err != nil {
			http.Error(w, sanitizeAStudioErrorText(err.Error()), http.StatusBadGateway)
			return
		}
		am.mu.Lock()
		am.devices = devs
		projs := make([]astudioProjectWire, 0, len(am.projects))
		for _, p := range am.projects {
			projs = append(projs, p)
		}
		am.mu.Unlock()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"devices":          devs,
			"projects":         projs,
			"target_device_id": am.auth.TargetDeviceID(),
		})
	})

	mux.HandleFunc("/api/astudio/select-device", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
		var req struct {
			DeviceID  string `json:"device_id"`
			RemoteURL string `json:"remote_url"`
			Name      string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		raw := firstNonEmpty(req.DeviceID, req.RemoteURL)
		id, changed, err := am.auth.SetTargetDevice(raw, req.Name)
		if err != nil {
			http.Error(w, sanitizeAStudioErrorText(err.Error()), http.StatusBadRequest)
			return
		}
		am.Reconnect(changed)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":               true,
			"target_device_id": id,
			"summary":          am.Status(r.Context(), false),
		})
	})

	mux.HandleFunc("/api/astudio/auth/bearer", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
		var req struct {
			BearerToken string `json:"bearer_token"`
			Target      string `json:"target"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := am.auth.SetDirectBearer(req.BearerToken, req.Target); err != nil {
			http.Error(w, sanitizeAStudioErrorText(err.Error()), http.StatusBadRequest)
			return
		}
		am.Reconnect(true)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      true,
			"summary": am.Status(r.Context(), false),
		})
	})

	mux.HandleFunc("/api/astudio/models", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		rawID, perr := parseAStudioSessionParam(r.URL.Query().Get("conversation_id"), r.URL.Query().Get("session_id"))
		if perr != nil {
			http.Error(w, perr.Error(), http.StatusBadRequest)
			return
		}
		payload, err := am.GetSessionSettings(r.Context(), rawID)
		if err != nil {
			code := http.StatusBadGateway
			if isAStudioBadRequest(err) {
				code = http.StatusBadRequest
			}
			http.Error(w, sanitizeAStudioErrorText(err.Error()), code)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(payload)
	})

	mux.HandleFunc("/api/astudio/settings", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
		var req struct {
			ConversationID  string `json:"conversation_id"`
			SessionID       string `json:"session_id"`
			ModelID         string `json:"model_id"`
			ReasoningEffort string `json:"reasoning_effort"`
			PermissionMode  string `json:"permission_mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		rawID, perr := parseAStudioSessionParam(req.ConversationID, req.SessionID)
		if perr != nil {
			http.Error(w, perr.Error(), http.StatusBadRequest)
			return
		}
		settings, err := am.UpdateSessionSettings(r.Context(), rawID, req.ModelID, req.ReasoningEffort, req.PermissionMode)
		if err != nil {
			code := http.StatusBadGateway
			if isAStudioBadRequest(err) {
				code = http.StatusBadRequest
			}
			http.Error(w, sanitizeAStudioErrorText(err.Error()), code)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"settings": settings,
		})
	})

	mux.HandleFunc("/api/astudio/new", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 256*1024)
		var req struct {
			ProjectID        string `json:"project_id"`
			Cwd              string `json:"cwd"`
			ModelID          string `json:"model_id"`
			ReasoningEffort  string `json:"reasoning_effort"`
			PermissionMode   string `json:"permission_mode"`
			Text             string `json:"text"`
			RoleID           string `json:"role_id"`
			Name             string `json:"name"`
			Badge            string `json:"badge"`
			Color            string `json:"color"`
			Prompt           string `json:"prompt"`
			ExtraConstraints string `json:"extra_constraints"`
			Enforcement      string `json:"enforcement"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		hasInitialRole := strings.TrimSpace(req.RoleID) != ""
		var initialRoleInput SessionRoleInput
		var initialRole SessionRole
		if hasInitialRole {
			initialRoleInput = SessionRoleInput{
				RoleID:           req.RoleID,
				Name:             req.Name,
				Badge:            req.Badge,
				Color:            req.Color,
				Prompt:           req.Prompt,
				ExtraConstraints: req.ExtraConstraints,
				Enforcement:      req.Enforcement,
			}
			built, rerr := validateAndBuildSessionRole(initialRoleInput)
			if rerr != nil {
				http.Error(w, rerr.Error(), http.StatusBadRequest)
				return
			}
			initialRole = built
		}
		rawUserText := strings.TrimSpace(req.Text)
		if rawUserText == "" {
			http.Error(w, "empty text", http.StatusBadRequest)
			return
		}
		if len(rawUserText) > maxDirectPromptBytes {
			http.Error(w, fmt.Sprintf("prompt too large (%d bytes > %d max)", len(rawUserText), maxDirectPromptBytes), http.StatusRequestEntityTooLarge)
			return
		}
		sendText := rawUserText
		roleInjected := false
		if hasInitialRole && !strings.HasPrefix(rawUserText, "/") {
			prefix := formatSendCompatRolePrefix(effectiveSessionRole(initialRole))
			if prefix != "" && len(prefix)+2+len(sendText) <= maxDirectPromptBytes {
				sendText = prefix + "\n\n" + sendText
				roleInjected = true
			}
		}

		rawID, resolvedModel, err := am.CreateSessionWithOptions(r.Context(), astudioNewSessionOptions{
			Text:            sendText,
			TitleHint:       rawUserText,
			ProjectID:       req.ProjectID,
			Cwd:             req.Cwd,
			ModelID:         req.ModelID,
			ReasoningEffort: req.ReasoningEffort,
			PermissionMode:  req.PermissionMode,
		})
		if err != nil {
			code := http.StatusBadGateway
			if isAStudioBadRequest(err) {
				code = http.StatusBadRequest
			}
			http.Error(w, sanitizeAStudioErrorText(err.Error()), code)
			return
		}
		convID := formatConvID(providerAStudio, rawID)
		vpid := am.VirtualPIDForSession(rawID)
		var roleSum *SessionRoleSummary
		if hasInitialRole && roles != nil {
			if savedRole, rerr := roles.Set(convID, vpid, initialRoleInput); rerr == nil {
				if roleInjected {
					roles.MarkSendCompatInjected(convID, vpid, savedRole.Rev)
				}
				sum := summarizeSessionRole(savedRole)
				roleSum = &sum
				am.notifyChange()
			}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusCreated)
		resp := map[string]any{
			"ok":              true,
			"conversation_id": convID,
			"short_id":        peerShortCode(convID),
			"wt_pid":          vpid,
			"provider":        providerAStudio,
		}
		if resolvedModel != "" {
			resp["model_id"] = resolvedModel
		}
		if roleSum != nil {
			resp["role"] = roleSum
		}
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("/api/astudio/logout", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		if err := am.auth.Logout(); err != nil {
			http.Error(w, sanitizeAStudioErrorText(err.Error()), http.StatusInternalServerError)
			return
		}
		am.mu.Lock()
		am.devices = nil
		am.mu.Unlock()
		am.Reconnect(true)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/astudio/launch", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		if err := am.LaunchLocalApp(); err != nil {
			var badReq astudioBadRequestError
			if errors.As(err, &badReq) {
				http.Error(w, badReq.Error(), http.StatusBadRequest)
				return
			}
			http.Error(w, sanitizeAStudioErrorText(err.Error()), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"status": am.Status(r.Context(), false),
		})
	})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func parseAStudioTimeMs(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UnixMilli()
		}
	}
	return 0
}

func truncateRunesAStudio(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}
