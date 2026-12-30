package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	astudioWSAdmitTimeout = 15 * time.Second
	astudioWSPingInterval = 25 * time.Second
	astudioWSReadLimit    = 16 * 1024 * 1024
	astudioRPCTimeout     = 30 * time.Second
)

type astudioRPCError struct {
	Code    int
	Message string
	Reason  string
}

func (e *astudioRPCError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("AStudio RPC error (%d, %s): %s", e.Code, e.Reason, e.Message)
	}
	return fmt.Sprintf("AStudio RPC error (%d): %s", e.Code, e.Message)
}

// --- Cross-Dispatch Wire Schemas ---

type astudioProjectWire struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	WorkspaceRoot string `json:"workspace_root,omitempty"`
	IsPinned      bool   `json:"is_pinned,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

type astudioLatestTurnWire struct {
	TurnID            string `json:"turn_id"`
	State             string `json:"state"`
	TerminationOrigin string `json:"termination_origin,omitempty"`
	RequestedAt       string `json:"requested_at,omitempty"`
	CompletedAt       string `json:"completed_at,omitempty"`
}

type astudioSessionSummaryWire struct {
	ID                  string                 `json:"id"`
	ProjectID           string                 `json:"project_id,omitempty"`
	ProjectTitle        string                 `json:"project_title,omitempty"`
	InDailyView         bool                   `json:"in_daily_view,omitempty"`
	IsPinned            bool                   `json:"is_pinned,omitempty"`
	Title               string                 `json:"title"`
	CreatedAt           string                 `json:"created_at,omitempty"`
	UpdatedAt           string                 `json:"updated_at,omitempty"`
	LatestTurn          *astudioLatestTurnWire `json:"latest_turn,omitempty"`
	HasPendingApprovals bool                   `json:"has_pending_approvals,omitempty"`
	HasPendingUserInput bool                   `json:"has_pending_user_input,omitempty"`
}

type astudioMessageAttachmentWire struct {
	Name      string `json:"name,omitempty"`
	MimeType  string `json:"mime_type,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

type astudioMessageWire struct {
	ID          string                         `json:"id,omitempty"`
	MessageID   string                         `json:"message_id,omitempty"`
	Role        string                         `json:"role"`
	Text        string                         `json:"text"`
	Streaming   bool                           `json:"streaming,omitempty"`
	CreatedAt   string                         `json:"created_at,omitempty"`
	UpdatedAt   string                         `json:"updated_at,omitempty"`
	Attachments []astudioMessageAttachmentWire `json:"attachments,omitempty"`
}

func (m astudioMessageWire) canonicalID() string {
	if strings.TrimSpace(m.ID) != "" {
		return strings.TrimSpace(m.ID)
	}
	return strings.TrimSpace(m.MessageID)
}

type astudioActivityWire struct {
	ID        string          `json:"id,omitempty"`
	Kind      string          `json:"kind"`
	TurnID    string          `json:"turn_id,omitempty"`
	TurnIDAlt string          `json:"turnId,omitempty"`
	CreatedAt string          `json:"created_at,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

type astudioTurnWire struct {
	TurnID            string                `json:"turn_id"`
	State             string                `json:"state"`
	TerminationOrigin string                `json:"termination_origin,omitempty"`
	RequestedAt       string                `json:"requested_at,omitempty"`
	StartedAt         string                `json:"started_at,omitempty"`
	CompletedAt       string                `json:"completed_at,omitempty"`
	Messages          []astudioMessageWire  `json:"messages,omitempty"`
	Activities        []astudioActivityWire `json:"activities,omitempty"`
}

type astudioApprovalOptionWire struct {
	OptionID string `json:"option_id"`
	Action   string `json:"action,omitempty"`
	Label    string `json:"label"`
	Decision string `json:"decision"` // "accept" | "decline"
}

type astudioUserInputOptionWire struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type astudioUserInputQuestionWire struct {
	ID       string                       `json:"id"`
	Question string                       `json:"question"`
	Header   string                       `json:"header,omitempty"`
	Multiple bool                         `json:"multiple,omitempty"`
	Required bool                         `json:"required,omitempty"`
	Options  []astudioUserInputOptionWire `json:"options,omitempty"`
}

type astudioWaitingItemWire struct {
	WaitingItemID       string                         `json:"waiting_item_id"`
	Kind                string                         `json:"kind"` // "approval" | "user-input"
	TurnID              string                         `json:"turn_id,omitempty"`
	LifecycleGeneration string                         `json:"lifecycle_generation,omitempty"`
	CreatedAt           string                         `json:"created_at,omitempty"`
	Responding          bool                           `json:"responding,omitempty"`
	Title               string                         `json:"title,omitempty"`
	Description         string                         `json:"description,omitempty"`
	Command             string                         `json:"command,omitempty"`
	RequestKind         string                         `json:"request_kind,omitempty"`
	Risk                string                         `json:"risk,omitempty"`
	CanStopTurn         bool                           `json:"can_stop_turn,omitempty"`
	Options             []astudioApprovalOptionWire    `json:"options,omitempty"`
	Questions           []astudioUserInputQuestionWire `json:"questions,omitempty"`
}

type astudioReplyFrameEventWire struct {
	EventID   string `json:"eventId,omitempty"`
	Type      string `json:"type"`
	TurnID    string `json:"turnId,omitempty"`
	CreatedAt string `json:"createdAt,omitempty"`
	Payload   struct {
		StreamKind string `json:"streamKind,omitempty"`
		Delta      string `json:"delta,omitempty"`
	} `json:"payload"`
}

type astudioReplyFrameWire struct {
	Sequence int64                      `json:"sequence"`
	Event    astudioReplyFrameEventWire `json:"event"`
}

type astudioActiveReplyWire struct {
	MessageID     string                  `json:"message_id"`
	TurnID        string                  `json:"turn_id,omitempty"`
	RecoveryState string                  `json:"recovery_state,omitempty"`
	Frames        []astudioReplyFrameWire `json:"frames,omitempty"`
}

type astudioSessionStateWire struct {
	ActiveTurn      *astudioTurnWire         `json:"active_turn,omitempty"`
	PendingMessages []astudioMessageWire     `json:"pending_messages,omitempty"`
	WaitingItems    []astudioWaitingItemWire `json:"waiting_items,omitempty"`
	ActiveReplies   []astudioActiveReplyWire `json:"active_replies,omitempty"`
	Turns           []astudioTurnWire        `json:"turns,omitempty"`
	NextCursor      string                   `json:"next_cursor,omitempty"`
}

// astudioExtractLocalizedText normalizes wire fields that AStudio may encode as either
// a plain string or a localized object such as {"text":{"zh-CN":"...","en-US":"..."}}.
func astudioExtractLocalizedText(raw json.RawMessage) string {
	return astudioExtractLocalizedTextDepth(raw, 0)
}

func astudioExtractLocalizedTextDepth(raw json.RawMessage, depth int) string {
	if depth >= 8 {
		return ""
	}
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return ""
	}
	for _, k := range []string{"zh-CN", "zh_CN", "zh", "text", "label", "en-US", "en_US", "en", "name"} {
		if sub, ok := obj[k]; ok {
			if v := astudioExtractLocalizedTextDepth(sub, depth+1); v != "" {
				return v
			}
		}
	}
	return ""
}

// AStudioModelOption describes one selectable model returned by AStudio's session.settings.get RPC.
type AStudioModelOption struct {
	ModelID                string   `json:"model_id"`
	Name                   string   `json:"name"`
	Group                  string   `json:"group,omitempty"` // "builtin" | "custom" | "local" | "hybrid"
	Source                 string   `json:"source,omitempty"`
	Badge                  string   `json:"badge,omitempty"`
	Detail                 string   `json:"detail,omitempty"`
	CreditType             string   `json:"credit_type,omitempty"`
	CreditLabel            string   `json:"credit_label,omitempty"`
	Disabled               bool     `json:"disabled,omitempty"`
	ReasoningEfforts       []string `json:"reasoning_efforts,omitempty"`
	DefaultReasoningEffort string   `json:"default_reasoning_effort,omitempty"`
}

func (m *AStudioModelOption) UnmarshalJSON(data []byte) error {
	var raw struct {
		ModelID                string            `json:"model_id"`
		ID                     string            `json:"id"`
		Name                   string            `json:"name"`
		Group                  string            `json:"group"`
		Source                 string            `json:"source"`
		Badge                  json.RawMessage   `json:"badge"`
		Detail                 json.RawMessage   `json:"detail"`
		CreditType             string            `json:"credit_type"`
		CreditLabel            json.RawMessage   `json:"credit_label"`
		Disabled               bool              `json:"disabled"`
		Unavailable            bool              `json:"unavailable"`
		ReasoningEfforts       []json.RawMessage `json:"reasoning_efforts"`
		DefaultReasoningEffort string            `json:"default_reasoning_effort"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	id := strings.TrimSpace(raw.ModelID)
	if id == "" {
		id = strings.TrimSpace(raw.ID)
	}
	var efforts []string
	for _, er := range raw.ReasoningEfforts {
		var es string
		if json.Unmarshal(er, &es) == nil && strings.TrimSpace(es) != "" {
			efforts = append(efforts, strings.TrimSpace(es))
		}
	}
	*m = AStudioModelOption{
		ModelID:                id,
		Name:                   strings.TrimSpace(raw.Name),
		Group:                  strings.TrimSpace(raw.Group),
		Source:                 strings.TrimSpace(raw.Source),
		Badge:                  astudioExtractLocalizedText(raw.Badge),
		Detail:                 astudioExtractLocalizedText(raw.Detail),
		CreditType:             strings.TrimSpace(raw.CreditType),
		CreditLabel:            astudioExtractLocalizedText(raw.CreditLabel),
		Disabled:               raw.Disabled || raw.Unavailable,
		ReasoningEfforts:       efforts,
		DefaultReasoningEffort: strings.TrimSpace(raw.DefaultReasoningEffort),
	}
	return nil
}

// AStudioPermissionMode describes one selectable permission mode on AStudio desktop.
type AStudioPermissionMode struct {
	Value string `json:"value"` // "approval-required" | "auto" | "full-access"
	Label string `json:"label"`
}

func defaultAStudioPermissionLabel(val string) string {
	switch strings.TrimSpace(val) {
	case "approval-required":
		return "操作前确认"
	case "auto":
		return "自动"
	case "full-access":
		return "完全访问"
	default:
		return strings.TrimSpace(val)
	}
}

func (p *AStudioPermissionMode) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*p = AStudioPermissionMode{}
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		s = strings.TrimSpace(s)
		*p = AStudioPermissionMode{
			Value: s,
			Label: defaultAStudioPermissionLabel(s),
		}
		return nil
	}
	var raw struct {
		Value string          `json:"value"`
		Label json.RawMessage `json:"label"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	val := strings.TrimSpace(raw.Value)
	lbl := astudioExtractLocalizedText(raw.Label)
	if lbl == "" {
		lbl = defaultAStudioPermissionLabel(val)
	}
	*p = AStudioPermissionMode{
		Value: val,
		Label: lbl,
	}
	return nil
}

// AStudioSessionSettings represents the active model/reasoning/permission settings for a session or global default.
type AStudioSessionSettings struct {
	Version         int    `json:"version"`
	ModelID         string `json:"model_id"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	AccountModel    bool   `json:"account_model,omitempty"`
	PermissionMode  string `json:"permission_mode,omitempty"`
}

// AStudioSettingsPayload is the normalized response from session.settings.get.
type AStudioSettingsPayload struct {
	SessionID       string                  `json:"session_id,omitempty"`
	Settings        AStudioSessionSettings  `json:"settings"`
	Models          []AStudioModelOption    `json:"models"`
	PermissionModes []AStudioPermissionMode `json:"permission_modes"`
	Projects        []astudioProjectWire    `json:"projects,omitempty"`
}

// --- JSON-RPC 2.0 WebSocket Client ---

type astudioRPCReply struct {
	result json.RawMessage
	err    error
}

type astudioWSClient struct {
	targetDeviceID string
	conn           *websocket.Conn
	onNotif        func(method string, params json.RawMessage)
	onClose        func(err error)

	writeMu sync.Mutex
	mu      sync.Mutex
	pending map[string]chan astudioRPCReply
	closed  bool
	done    chan struct{}
}

func astudioOriginForURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u == nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "wss":
		scheme = "https"
	case "ws":
		scheme = "http"
	case "http", "https":
	default:
		return ""
	}
	return scheme + "://" + u.Host
}

func dialAStudioWSClient(
	ctx context.Context,
	wsURL string,
	targetDeviceID string,
	onNotif func(method string, params json.RawMessage),
	onClose func(err error),
) (*astudioWSClient, bool, error) {
	dialCtx, cancel := context.WithTimeout(ctx, astudioWSAdmitTimeout)
	defer cancel()

	var dialOpts *websocket.DialOptions
	hdr := make(http.Header)
	if origin := astudioOriginForURL(wsURL); origin != "" {
		hdr.Set("Origin", origin)
	}
	hdr.Set("User-Agent", astudioDispatchUserAgent)
	if len(hdr) > 0 {
		dialOpts = &websocket.DialOptions{HTTPHeader: hdr}
	}

	conn, _, err := websocket.Dial(dialCtx, wsURL, dialOpts)
	if err != nil {
		return nil, false, sanitizeAStudioURLError("AStudio WS dial failed", err)
	}
	conn.SetReadLimit(astudioWSReadLimit)

	c := &astudioWSClient{
		targetDeviceID: targetDeviceID,
		conn:           conn,
		onNotif:        onNotif,
		onClose:        onClose,
		pending:        make(map[string]chan astudioRPCReply),
		done:           make(chan struct{}),
	}

	admitCh := make(chan struct {
		online bool
		err    error
	}, 1)

	go c.readLoop(admitCh)
	go c.pingLoop()

	select {
	case res := <-admitCh:
		if res.err != nil {
			c.Close()
			return nil, false, res.err
		}
		return c, res.online, nil
	case <-dialCtx.Done():
		c.Close()
		return nil, false, errors.New("AStudio WS admission timed out waiting for device.status")
	}
}

func (c *astudioWSClient) pingLoop() {
	ticker := time.NewTicker(astudioWSPingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
			pCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			err := c.conn.Ping(pCtx)
			cancel()
			if err != nil {
				c.failAndClose(fmt.Errorf("AStudio WS ping failed: %w", err))
				return
			}
		}
	}
}

func (c *astudioWSClient) readLoop(admitCh chan<- struct {
	online bool
	err    error
}) {
	admitted := false
	sendAdmit := func(online bool, err error) {
		if admitted {
			return
		}
		admitted = true
		select {
		case admitCh <- struct {
			online bool
			err    error
		}{online: online, err: err}:
		default:
		}
	}

	for {
		_, data, err := c.conn.Read(context.Background())
		if err != nil {
			sendAdmit(false, fmt.Errorf("AStudio WS closed during handshake: %w", err))
			c.failAndClose(err)
			return
		}
		var frame struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id,omitempty"`
			Method  string          `json:"method,omitempty"`
			Params  json.RawMessage `json:"params,omitempty"`
			Result  json.RawMessage `json:"result,omitempty"`
			Error   *struct {
				Code    int             `json:"code"`
				Message string          `json:"message"`
				Data    json.RawMessage `json:"data,omitempty"`
			} `json:"error,omitempty"`
		}
		if err := json.Unmarshal(data, &frame); err != nil || frame.JSONRPC != "2.0" {
			continue
		}

		// Server push notification (has method, no id).
		if frame.Method != "" && (len(frame.ID) == 0 || string(frame.ID) == "null") {
			var targetCheck struct {
				TargetDeviceID string `json:"target_device_id"`
				Online         *bool  `json:"online"`
				Reason         string `json:"reason"`
			}
			_ = json.Unmarshal(frame.Params, &targetCheck)
			if targetCheck.TargetDeviceID != "" && targetCheck.TargetDeviceID != c.targetDeviceID {
				continue
			}
			if frame.Method == "device.access-invalidated" {
				reason := strings.TrimSpace(targetCheck.Reason)
				if reason == "" {
					reason = "access_denied"
				}
				invErr := &astudioRPCError{Code: 4403, Message: "remote access invalidated", Reason: reason}
				if c.onNotif != nil {
					c.onNotif(frame.Method, frame.Params)
				}
				sendAdmit(false, invErr)
				c.failAndClose(invErr)
				return
			}
			if !admitted {
				if frame.Method == "device.status" && targetCheck.TargetDeviceID == c.targetDeviceID && targetCheck.Online != nil {
					sendAdmit(*targetCheck.Online, nil)
					if c.onNotif != nil {
						c.onNotif(frame.Method, frame.Params)
					}
				}
				continue
			}
			if c.onNotif != nil {
				c.onNotif(frame.Method, frame.Params)
			}
			continue
		}

		// JSON-RPC response (has id).
		if len(frame.ID) > 0 && string(frame.ID) != "null" {
			var idStr string
			if err := json.Unmarshal(frame.ID, &idStr); err != nil {
				idStr = strings.TrimSpace(string(frame.ID))
			}
			c.mu.Lock()
			ch, ok := c.pending[idStr]
			if ok {
				delete(c.pending, idStr)
			}
			c.mu.Unlock()
			if !ok {
				continue
			}
			if frame.Error != nil {
				var errData struct {
					Reason string `json:"reason"`
				}
				_ = json.Unmarshal(frame.Error.Data, &errData)
				ch <- astudioRPCReply{
					err: &astudioRPCError{
						Code:    frame.Error.Code,
						Message: frame.Error.Message,
						Reason:  strings.TrimSpace(errData.Reason),
					},
				}
			} else {
				ch <- astudioRPCReply{result: frame.Result}
			}
		}
	}
}

func (c *astudioWSClient) failAndClose(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	pending := c.pending
	c.pending = make(map[string]chan astudioRPCReply)
	close(c.done)
	c.mu.Unlock()

	if err == nil {
		err = errors.New("AStudio WS closed")
	}
	for _, ch := range pending {
		ch <- astudioRPCReply{err: err}
	}
	_ = c.conn.CloseNow()
	if c.onClose != nil {
		c.onClose(err)
	}
}

func (c *astudioWSClient) Close() {
	c.failAndClose(errors.New("closed locally"))
}

func (c *astudioWSClient) IsClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *astudioWSClient) Call(ctx context.Context, method string, params any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(ctx, astudioRPCTimeout)
	defer cancel()

	id := astudioRandomUUIDv4()
	reqObj := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	payload, err := json.Marshal(reqObj)
	if err != nil {
		return err
	}

	replyCh := make(chan astudioRPCReply, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errors.New("AStudio WS is not connected")
	}
	c.pending[id] = replyCh
	c.mu.Unlock()

	c.writeMu.Lock()
	werr := c.conn.Write(callCtx, websocket.MessageText, payload)
	c.writeMu.Unlock()
	if werr != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("AStudio RPC %s write failed: %w", method, werr)
	}

	select {
	case rep := <-replyCh:
		if rep.err != nil {
			return rep.err
		}
		if out != nil && len(rep.result) > 0 && string(rep.result) != "null" {
			if err := json.Unmarshal(rep.result, out); err != nil {
				return fmt.Errorf("decode AStudio RPC %s result: %w", method, err)
			}
		}
		return nil
	case <-callCtx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("AStudio RPC %s timed out: %w", method, callCtx.Err())
	case <-c.done:
		return fmt.Errorf("AStudio RPC %s aborted: connection closed", method)
	}
}
