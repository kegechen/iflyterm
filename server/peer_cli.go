package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	peerMaxMessageBytes = 8 * 1024
	peerHTTPTimeout     = 8 * time.Second
	peerSendHTTPTimeout = 15 * time.Second
	peerClientHeaderKey = "X-IFlyTerm-Client"
	peerClientHeaderVal = "cli"
)

type localWebInfo struct {
	PID   uint32 `json:"pid"`
	Port  int    `json:"port"`
	Token string `json:"token"`
}

func discoverLocalWebInfo() (localWebInfo, bool) {
	return discoverLocalWebInfoFromDir(stateRootDirReadOnly())
}

func discoverLocalWebInfoFromDir(dir string) (localWebInfo, bool) {
	if dir == "" {
		return localWebInfo{}, false
	}
	raw, err := os.ReadFile(filepath.Join(dir, "web.json"))
	if err != nil {
		return localWebInfo{}, false
	}
	var meta localWebInfo
	if err := json.Unmarshal(raw, &meta); err != nil {
		return localWebInfo{}, false
	}
	if meta.Port <= 0 || meta.Port >= 65536 || meta.PID == 0 || !isProcessAlive(meta.PID) {
		return localWebInfo{}, false
	}
	meta.Token = strings.TrimSpace(meta.Token)
	return meta, true
}

// findGitWorktreeRoot walks upward from dir to locate the active Git worktree root
// (the directory containing a `.git` directory or `.git` worktree pointer file).
// Distinct `git worktree` checkouts intentionally return distinct roots because their
// working trees do not share file edit conflict boundaries.
func findGitWorktreeRoot(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	cur := filepath.Clean(abs)
	if resolved, rerr := filepath.EvalSymlinks(cur); rerr == nil && resolved != "" {
		cur = filepath.Clean(resolved)
	}
	if fi, err := os.Stat(cur); err == nil && !fi.IsDir() {
		cur = filepath.Dir(cur)
	}
	for {
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return normalizeWorktreePath(cur)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

func normalizeWorktreePath(p string) string {
	p = filepath.Clean(strings.TrimSpace(p))
	if p == "" {
		return ""
	}
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// peerShortCode returns the 4-char lowercase short identifier after stripping any provider prefix.
func peerShortCode(convID string) string {
	prov, raw := splitConvID(strings.TrimSpace(convID))
	raw = strings.ToLower(strings.TrimSpace(raw))
	if prov == providerAStudio {
		raw = strings.TrimPrefix(raw, "thread-")
	}
	if len(raw) >= 4 {
		return raw[:4]
	}
	return raw
}

func parseEnvWTPID() uint32 {
	s := strings.TrimSpace(os.Getenv("IFLYTERM_WT_PID"))
	if s == "" {
		return 0
	}
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0
	}
	return uint32(v)
}

func sanitizePeerMessage(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if r == 0 || r == 0x1b || r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func fetchPeerTabs(baseURL, token string, tabsOnly bool, timeout time.Duration) ([]AgyTabSummary, error) {
	if timeout <= 0 {
		timeout = peerHTTPTimeout
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/agy/conversations"
	if tabsOnly {
		endpoint += "?tabs_only=1"
	}
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
	client := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil,
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接本机 iFlyTerm 守护服务: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("查询会话列表失败: HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Tabs []AgyTabSummary `json:"tabs"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("解析会话列表失败: %w", err)
	}
	return payload.Tabs, nil
}

type peerSendResponse struct {
	OK              bool   `json:"ok"`
	Delivered       bool   `json:"delivered"`
	Queued          bool   `json:"queued"`
	DeliveryState   string `json:"delivery_state"`
	QueueID         string `json:"queue_id"`
	QueuePosition   int    `json:"queue_position"`
	TargetMainState string `json:"target_main_state"`
	Dropped         bool   `json:"dropped"`
	DropReason      string `json:"drop_reason"`
	ReqID           string `json:"req_id"`
	State           string `json:"state"`
	Seq             uint64 `json:"seq"`
	HopCount        int    `json:"hop_count"`
	MaxHops         int    `json:"max_hops"`
	ViaSubagent     bool   `json:"via_subagent"`
	SourceAgentID   string `json:"source_agent_id"`
}

func sendPeerMessageHTTP(baseURL, token string, targetPID uint32, targetConvID, sourceConvID, text string, env *PeerEnvelope, timeout time.Duration) (peerSendResponse, error) {
	if timeout <= 0 {
		timeout = peerSendHTTPTimeout
	}
	bodyMap := map[string]any{
		"pid":             targetPID,
		"conversation_id": targetConvID,
		"text":            text,
	}
	if srcPID := parseEnvWTPID(); srcPID > 0 {
		bodyMap["source_wt_pid"] = srcPID
	}
	if strings.TrimSpace(sourceConvID) != "" {
		bodyMap["source_conversation_id"] = strings.TrimSpace(sourceConvID)
	}
	if env != nil {
		bodyMap["envelope"] = env
	}
	body, err := json.Marshal(bodyMap)
	if err != nil {
		return peerSendResponse{}, err
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/agy/send"
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return peerSendResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
	client := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil,
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return peerSendResponse{}, fmt.Errorf("无法连接本机 iFlyTerm 守护服务: %v", err)
	}
	defer resp.Body.Close()
	respRaw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(respRaw))
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return peerSendResponse{}, fmt.Errorf("投递协同消息失败: %s", msg)
	}
	var out peerSendResponse
	if err := json.Unmarshal(respRaw, &out); err != nil {
		// Backward compatibility with older daemons that omit delivered/dropped fields.
		return peerSendResponse{OK: true, Delivered: true}, nil
	}
	if !out.Dropped && !out.Delivered && !out.Queued {
		out.Delivered = out.OK
	}
	return out, nil
}

func fetchPeerReqStatusHTTP(baseURL, token, reqID string, timeout time.Duration) (*PeerReqRecord, bool, error) {
	if timeout <= 0 {
		timeout = peerHTTPTimeout
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/agy/peer/reqs?req_id=" + url.QueryEscape(reqID)
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, false, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, errors.New("无法连接本机 iFlyTerm 守护服务")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		return nil, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		return nil, false, fmt.Errorf("查询请求状态失败: HTTP %d", resp.StatusCode)
	}
	var payload struct {
		OK  bool           `json:"ok"`
		Req *PeerReqRecord `json:"req"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&payload); err != nil {
		return nil, false, err
	}
	return payload.Req, payload.Req != nil, nil
}

func fetchPeerReqsListHTTP(baseURL, token string, activeOnly bool, timeout time.Duration) ([]PeerReqRecord, error) {
	if timeout <= 0 {
		timeout = peerHTTPTimeout
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/agy/peer/reqs"
	if activeOnly {
		endpoint += "?active=1"
	}
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接本机 iFlyTerm 守护服务: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("查询请求列表失败: HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Reqs []PeerReqRecord `json:"reqs"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1024*1024)).Decode(&payload); err != nil {
		return nil, err
	}
	return payload.Reqs, nil
}

func closePeerReqHTTP(baseURL, token, reqID string, timeout time.Duration) (*PeerReqRecord, error) {
	if timeout <= 0 {
		timeout = peerHTTPTimeout
	}
	body, err := json.Marshal(map[string]string{"req_id": reqID})
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/agy/peer/req/close"
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接本机 iFlyTerm 守护服务: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("关闭请求失败: %s", strings.TrimSpace(string(raw)))
	}
	var payload struct {
		Req *PeerReqRecord `json:"req"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	if payload.Req == nil {
		return nil, errors.New("服务端返回空请求记录")
	}
	return payload.Req, nil
}

func resolveSelfIdentity(tabs []AgyTabSummary, envWTPID uint32, envConvID string) (uint32, string) {
	selfPID := envWTPID
	selfConv := strings.TrimSpace(envConvID)
	if selfPID != 0 {
		// Trust the daemon's authoritative WTPID -> ConversationID binding over inherited
		// environment variables (e.g. child Claude terminal or post-/clear sessions).
		for _, t := range tabs {
			if t.WTPID == selfPID {
				return selfPID, strings.TrimSpace(t.ConversationID)
			}
		}
		return selfPID, selfConv
	}
	if selfConv != "" {
		for _, t := range tabs {
			if strings.EqualFold(strings.TrimSpace(t.ConversationID), selfConv) {
				selfPID = t.WTPID
				break
			}
		}
	}
	return selfPID, selfConv
}

func isSameSessionTab(t AgyTabSummary, selfPID uint32, selfConvID string) bool {
	if selfPID != 0 && t.WTPID == selfPID {
		return true
	}
	if selfConvID != "" && t.ConversationID != "" && strings.EqualFold(strings.TrimSpace(t.ConversationID), strings.TrimSpace(selfConvID)) {
		return true
	}
	return false
}

// matchPeerTarget resolves a target session by exact wt_pid, exact alias (optional leading '@',
// case-insensitive), exact conversation_id, or unambiguous provider-stripped prefix (min 4 chars).
func matchPeerTarget(tabs []AgyTabSummary, selector string) (*AgyTabSummary, []AgyTabSummary, error) {
	sel := strings.TrimSpace(selector)
	if sel == "" {
		return nil, nil, errors.New("缺少目标会话标识（wt_pid、别名或 conversation_id 短码）")
	}

	// 1. Exact numeric wt_pid match.
	if v, err := strconv.ParseUint(sel, 10, 32); err == nil && v > 0 {
		pid := uint32(v)
		for i := range tabs {
			if tabs[i].WTPID == pid {
				cp := tabs[i]
				return &cp, nil, nil
			}
		}
	}

	// 2. Exact session alias match (allows optional leading '@', case-insensitive).
	aliasCand := strings.TrimPrefix(sel, "@")
	if aliasCand != "" && !strings.HasPrefix(sel, "#") {
		var aliasMatches []AgyTabSummary
		for _, t := range tabs {
			al := strings.TrimSpace(t.Alias)
			if al != "" && strings.EqualFold(al, aliasCand) {
				aliasMatches = append(aliasMatches, t)
			}
		}
		if len(aliasMatches) == 1 {
			cp := aliasMatches[0]
			return &cp, nil, nil
		}
		if len(aliasMatches) > 1 {
			return nil, aliasMatches, fmt.Errorf("别名 %q 命中多个会话，请改用 wt_pid 精确指定", selector)
		}
	}

	norm := strings.ToLower(strings.TrimPrefix(sel, "#"))
	if norm == "" {
		return nil, nil, errors.New("无效的目标会话标识")
	}

	// 3. Exact full conversation_id or exact raw UUID (provider-stripped, plus AStudio "thread-" stripped) match.
	var exact []AgyTabSummary
	for _, t := range tabs {
		cid := strings.ToLower(strings.TrimSpace(t.ConversationID))
		if cid == "" {
			continue
		}
		prov, raw := splitConvID(cid)
		rawLow := strings.ToLower(raw)
		trimmedAStudio := rawLow
		if prov == providerAStudio {
			trimmedAStudio = strings.TrimPrefix(rawLow, "thread-")
		}
		if cid == norm || rawLow == norm || trimmedAStudio == norm {
			exact = append(exact, t)
		}
	}
	if len(exact) == 1 {
		cp := exact[0]
		return &cp, nil, nil
	}
	if len(exact) > 1 {
		return nil, exact, fmt.Errorf("目标标识 %q 命中多个会话，请改用 wt_pid 精确指定", selector)
	}

	// 4. Prefix match on provider-stripped conversation ID (min 4 chars).
	if len(norm) < 4 {
		return nil, nil, fmt.Errorf("未找到匹配会话 %q（短码匹配至少需要 4 位字符，或请指定 wt_pid / 别名）", selector)
	}
	var prefixed []AgyTabSummary
	for _, t := range tabs {
		cid := strings.TrimSpace(t.ConversationID)
		if cid == "" {
			continue
		}
		prov, raw := splitConvID(cid)
		rawLow := strings.ToLower(raw)
		if strings.HasPrefix(rawLow, norm) || (prov == providerAStudio && strings.HasPrefix(strings.TrimPrefix(rawLow, "thread-"), norm)) {
			prefixed = append(prefixed, t)
		}
	}
	if len(prefixed) == 1 {
		cp := prefixed[0]
		return &cp, nil, nil
	}
	if len(prefixed) > 1 {
		return nil, prefixed, fmt.Errorf("短码 %q 存在歧义（命中 %d 个会话），请改用 wt_pid 或更长前缀", selector, len(prefixed))
	}
	return nil, nil, fmt.Errorf("未找到活跃目标会话: %s", selector)
}

func filterSameWorktreePeers(tabs []AgyTabSummary, worktreeRoot string, selfPID uint32, selfConvID string) []AgyTabSummary {
	if worktreeRoot == "" {
		return nil
	}
	var out []AgyTabSummary
	for _, t := range tabs {
		if !t.HasAgy && strings.TrimSpace(t.ConversationID) == "" {
			continue
		}
		if isSameSessionTab(t, selfPID, selfConvID) {
			continue
		}
		if findGitWorktreeRoot(t.Cwd) == worktreeRoot {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].WTPID != out[j].WTPID {
			return out[i].WTPID < out[j].WTPID
		}
		return out[i].ConversationID < out[j].ConversationID
	})
	return out
}

func printPeerUsage() {
	fmt.Println(`用法:
  iflyterm peer list [--same-repo] [--remote <host>|--all-hosts] [--json]                   列出活跃 Agent 会话（支持跨主机远端已暴露会话）
  iflyterm peer send <pid|alias|short_id|@host/target> [--req|--req-id <id>] [--kind req|ack|ping|progress|done|note] [--hop <n>] [--max-hops <n>] [--via-subagent] [--source-agent <id>] [--tier read_only|controlled_task] [--queue-if-busy] [--ttl <秒>] [--msg-id <id>] [--stdin] [--allow-self] [--text|-m "<消息>" | "<消息>"]
                                                                                            向同机或跨主机目标会话发送结构化协同消息
  iflyterm peer status <pid|alias|short_id|@host/target> [--json]                           查询同机或远端已暴露会话当前运行状态
  iflyterm peer req status <req_id> [--remote <host>] [--json]                              查询协同请求状态机当前状态（支持跨主机查询）
  iflyterm peer req list [--active] [--json]                                                列出近期协同请求记录
  iflyterm peer req close <req_id> [--remote <host>]                                        将指定协同请求显式标记为 CLOSED（支持远端取消）
  iflyterm peer audit [--tail 50] [--req <id>] [--host <host>] [--decision <d>] [--json]    查看跨主机联邦脱敏与策略审计日志`)
}

type peerSendOptions struct {
	Selector      string
	Msg           string
	UseStdin      bool
	AllowSelf     bool
	ShowHelp      bool
	ReqID         string
	Kind          string
	Tier          string
	QueueIfBusy   bool
	TTLSec        int
	MsgID         string
	HopCount      int
	MaxHops       int
	ViaSubagent   bool
	SourceAgentID string
}

func consumePeerSendFlag(args []string, i int, opts *peerSendOptions, hasTextFlag *bool) (bool, int, error) {
	a := args[i]
	name, inlineVal, hasInline := a, "", false
	if strings.HasPrefix(a, "-") {
		if eq := strings.IndexByte(a, '='); eq > 0 {
			name = a[:eq]
			inlineVal = a[eq+1:]
			hasInline = true
		}
	}
	nextVal := func(flagLabel string) (string, int, error) {
		if hasInline {
			return inlineVal, i + 1, nil
		}
		if i+1 >= len(args) {
			return "", i, fmt.Errorf("%s 缺少参数值", flagLabel)
		}
		return args[i+1], i + 2, nil
	}
	switch name {
	case "--stdin":
		if hasInline {
			return true, i, fmt.Errorf("%s 不接受参数值", name)
		}
		opts.UseStdin = true
		return true, i + 1, nil
	case "--allow-self":
		if hasInline {
			return true, i, fmt.Errorf("%s 不接受参数值", name)
		}
		opts.AllowSelf = true
		return true, i + 1, nil
	case "--queue-if-busy":
		if hasInline {
			return true, i, fmt.Errorf("%s 不接受参数值", name)
		}
		opts.QueueIfBusy = true
		return true, i + 1, nil
	case "--via-subagent":
		if hasInline {
			return true, i, fmt.Errorf("%s 不接受参数值", name)
		}
		opts.ViaSubagent = true
		return true, i + 1, nil
	case "-h", "--help":
		if hasInline {
			return true, i, fmt.Errorf("%s 不接受参数值", name)
		}
		opts.ShowHelp = true
		return true, i + 1, nil
	case "--req", "--req-id":
		v, next, err := nextVal(name)
		if err != nil {
			return true, i, err
		}
		opts.ReqID = strings.TrimSpace(v)
		return true, next, nil
	case "--kind":
		v, next, err := nextVal(name)
		if err != nil {
			return true, i, err
		}
		opts.Kind = strings.ToLower(strings.TrimSpace(v))
		return true, next, nil
	case "--tier":
		v, next, err := nextVal(name)
		if err != nil {
			return true, i, err
		}
		opts.Tier = strings.ToLower(strings.TrimSpace(v))
		return true, next, nil
	case "--ttl":
		v, next, err := nextVal(name)
		if err != nil {
			return true, i, err
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 0 {
			return true, i, fmt.Errorf("无效的 --ttl 参数: %s", v)
		}
		opts.TTLSec = n
		return true, next, nil
	case "--msg-id":
		v, next, err := nextVal(name)
		if err != nil {
			return true, i, err
		}
		opts.MsgID = strings.TrimSpace(v)
		return true, next, nil
	case "--hop":
		v, next, err := nextVal(name)
		if err != nil {
			return true, i, err
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 0 {
			return true, i, fmt.Errorf("无效的 --hop 参数: %s", v)
		}
		opts.HopCount = n
		return true, next, nil
	case "--max-hops":
		v, next, err := nextVal(name)
		if err != nil {
			return true, i, err
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 1 || n > peerMaxAllowedHops {
			return true, i, fmt.Errorf("无效的 --max-hops 参数: %s（允许 1..%d）", v, peerMaxAllowedHops)
		}
		opts.MaxHops = n
		return true, next, nil
	case "--source-agent":
		v, next, err := nextVal(name)
		if err != nil {
			return true, i, err
		}
		opts.SourceAgentID = strings.TrimSpace(v)
		return true, next, nil
	case "--text", "-m":
		if *hasTextFlag {
			return true, i, errors.New("--text/-m 不能重复指定")
		}
		v, next, err := nextVal(name)
		if err != nil {
			return true, i, err
		}
		*hasTextFlag = true
		opts.Msg = v
		return true, next, nil
	default:
		return false, i, nil
	}
}

func parsePeerSendArgs(args []string) (peerSendOptions, error) {
	var opts peerSendOptions
	hasTextFlag := false
	flagsEnded := false
	i := 0

	// 1. Parse flags BEFORE positional <selector> (or until "--").
	for i < len(args) {
		if args[i] == "--" {
			flagsEnded = true
			i++
			break
		}
		matched, next, err := consumePeerSendFlag(args, i, &opts, &hasTextFlag)
		if err != nil {
			return opts, err
		}
		if opts.ShowHelp {
			return opts, nil
		}
		if matched {
			i = next
			continue
		}
		if strings.HasPrefix(args[i], "-") {
			return opts, fmt.Errorf("未知参数: %s", args[i])
		}
		break
	}
	if i >= len(args) {
		return opts, errors.New("用法: iflyterm peer send <pid|short_id> [--req|--req-id <id>] [--kind req|ack|progress|ping|done|note] [--hop <n>] [--max-hops <n>] [--via-subagent] [--source-agent <id>] [--ttl <秒>] [--stdin] [--allow-self] [--text|-m \"<消息>\" | \"<消息>\"]")
	}
	opts.Selector = args[i]
	i++

	// 2. Continue parsing known flags AFTER <selector> until "--" or the first positional message token.
	for !flagsEnded && i < len(args) {
		if args[i] == "--" {
			flagsEnded = true
			i++
			break
		}
		matched, next, err := consumePeerSendFlag(args, i, &opts, &hasTextFlag)
		if err != nil {
			return opts, err
		}
		if opts.ShowHelp {
			return opts, nil
		}
		if matched {
			i = next
			continue
		}
		break
	}

	rest := args[i:]
	if opts.UseStdin && hasTextFlag {
		return opts, errors.New("--stdin 不能与 --text/-m 同时使用")
	}
	if opts.UseStdin {
		if len(rest) > 0 {
			return opts, errors.New("--stdin 不能与位置消息参数同时使用")
		}
	} else if hasTextFlag {
		if len(rest) > 0 {
			return opts, errors.New("--text/-m 不能与位置消息参数同时使用")
		}
		if strings.TrimSpace(opts.Msg) == "" {
			return opts, errors.New("缺少消息内容（或请使用 --stdin 从标准输入读取）")
		}
	} else {
		if len(rest) == 0 {
			return opts, errors.New("缺少消息内容（或请使用 --stdin 从标准输入读取）")
		}
		opts.Msg = strings.Join(rest, " ")
	}
	return opts, nil
}

func formatPeerMessageWithEnvelopePrefix(msg string, env *PeerEnvelope, now time.Time) string {
	if env == nil || env.ReqID == "" || env.Kind == "" || env.Kind == "note" {
		return msg
	}
	if existingReq, _ := extractLeadingPeerTag(msg); existingReq != "" {
		return msg
	}
	ts := now.Format("15:04")
	var tag string
	if env.Kind == "req" {
		tag = fmt.Sprintf("[%s @%s]", env.ReqID, ts)
	} else {
		tag = fmt.Sprintf("[%s %s @%s]", strings.ToUpper(env.Kind), env.ReqID, ts)
	}
	return tag + " " + msg
}

func runPeerCLI(args []string) int {
	if len(args) == 0 {
		printPeerUsage()
		return 1
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	if sub == "-h" || sub == "--help" || sub == "help" {
		printPeerUsage()
		return 0
	}
	// Handle subcommand --help offline BEFORE probing web.json / daemon connectivity.
	switch sub {
	case "list", "ls", "status", "audit":
		for _, a := range args[1:] {
			if a == "-h" || a == "--help" {
				printPeerUsage()
				return 0
			}
		}
	case "send":
		if opts, _ := parsePeerSendArgs(args[1:]); opts.ShowHelp {
			printPeerUsage()
			return 0
		}
	case "req":
		if len(args) > 1 {
			rsub := strings.ToLower(strings.TrimSpace(args[1]))
			if rsub == "-h" || rsub == "--help" || rsub == "help" {
				printPeerUsage()
				return 0
			}
			for _, a := range args[2:] {
				if a == "-h" || a == "--help" {
					printPeerUsage()
					return 0
				}
			}
		}
	}

	webInfo, ok := discoverLocalWebInfo()
	if !ok {
		fmt.Fprintln(os.Stderr, "未检测到运行中的本机 iFlyTerm 守护服务（web.json 不存在或对应进程已退出）。")
		return 1
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", webInfo.Port)
	envWTPID := parseEnvWTPID()
	envConvID := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))

	switch sub {
	case "list", "ls":
		sameRepo := false
		asJSON := false
		remoteHost := ""
		allHosts := false
		for i := 1; i < len(args); i++ {
			a := args[i]
			switch a {
			case "--same-repo":
				sameRepo = true
			case "--json":
				asJSON = true
			case "--all-hosts":
				allHosts = true
			case "--remote":
				if i+1 >= len(args) {
					fmt.Fprintln(os.Stderr, "--remote 缺少主机句柄参数")
					return 2
				}
				remoteHost = strings.TrimPrefix(strings.TrimSpace(args[i+1]), "@")
				i++
			case "-h", "--help":
				printPeerUsage()
				return 0
			default:
				fmt.Fprintf(os.Stderr, "未知参数: %s\n", a)
				return 2
			}
		}
		if remoteHost != "" {
			return runPeerRemoteList(baseURL, webInfo.Token, remoteHost, asJSON)
		}
		if allHosts {
			return runPeerAllHostsList(baseURL, webInfo.Token, asJSON)
		}

		tabs, err := fetchPeerTabs(baseURL, webInfo.Token, true, peerHTTPTimeout)
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			return 1
		}
		selfPID, selfConv := resolveSelfIdentity(tabs, envWTPID, envConvID)

		var filtered []AgyTabSummary
		if sameRepo {
			cwd, _ := os.Getwd()
			root := findGitWorktreeRoot(cwd)
			if root == "" {
				if asJSON {
					fmt.Println("[]")
				} else {
					fmt.Println("当前目录不在 Git 工作树内，无同仓库并发会话。")
				}
				return 0
			}
			filtered = filterSameWorktreePeers(tabs, root, selfPID, selfConv)
		} else {
			for _, t := range tabs {
				if !t.HasAgy && strings.TrimSpace(t.ConversationID) == "" {
					continue
				}
				filtered = append(filtered, t)
			}
			sort.Slice(filtered, func(i, j int) bool {
				return filtered[i].WTPID < filtered[j].WTPID
			})
		}

		type peerItem struct {
			WTPID          uint32              `json:"wt_pid"`
			Alias          string              `json:"alias,omitempty"`
			ShortID        string              `json:"short_id"`
			ConversationID string              `json:"conversation_id"`
			RunState       string              `json:"run_state"`
			Role           *SessionRoleSummary `json:"role,omitempty"`
			Cwd            string              `json:"cwd"`
			Title          string              `json:"title"`
			IsSelf         bool                `json:"is_self"`
		}
		items := make([]peerItem, 0, len(filtered))
		for _, t := range filtered {
			items = append(items, peerItem{
				WTPID:          t.WTPID,
				Alias:          strings.TrimSpace(t.Alias),
				ShortID:        peerShortCode(t.ConversationID),
				ConversationID: t.ConversationID,
				RunState:       t.RunState,
				Role:           t.Role,
				Cwd:            t.Cwd,
				Title:          t.Title,
				IsSelf:         isSameSessionTab(t, selfPID, selfConv),
			})
		}
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(items)
			return 0
		}
		if len(items) == 0 {
			if sameRepo {
				fmt.Println("当前 Git 工作树未检测到其他并发活跃会话。")
			} else {
				fmt.Println("未检测到活跃 Agent 会话。")
			}
			return 0
		}
		for _, it := range items {
			fmt.Println(formatPeerListLineWithAlias(it.WTPID, it.Alias, it.ShortID, it.RunState, it.Role, it.Cwd, it.Title, it.IsSelf))
		}
		return 0

	case "status":
		asJSON := false
		selector := ""
		for _, a := range args[1:] {
			switch a {
			case "--json":
				asJSON = true
			case "-h", "--help":
				printPeerUsage()
				return 0
			default:
				if strings.HasPrefix(a, "-") {
					fmt.Fprintf(os.Stderr, "未知参数: %s\n", a)
					return 2
				}
				if selector == "" {
					selector = a
				}
			}
		}
		if selector == "" {
			fmt.Fprintln(os.Stderr, "用法: iflyterm peer status <pid|alias|short_id|@host/target> [--json]")
			return 2
		}
		if hostSel, sessSel, isCross := ParseCrossHostSelector(selector); isCross {
			if matchedHost, ok := matchPairedFedHostHTTP(baseURL, webInfo.Token, hostSel); ok {
				return runPeerRemoteStatus(baseURL, webInfo.Token, matchedHost.Handle, sessSel, asJSON)
			}
		}

		tabs, err := fetchPeerTabs(baseURL, webInfo.Token, true, peerHTTPTimeout)
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			return 1
		}
		target, cands, merr := matchPeerTarget(tabs, selector)
		if merr != nil {
			fmt.Fprintln(os.Stderr, merr.Error())
			printPeerCandidates(os.Stderr, cands)
			return 1
		}
		out := map[string]any{
			"wt_pid":          target.WTPID,
			"short_id":        peerShortCode(target.ConversationID),
			"conversation_id": target.ConversationID,
			"run_state":       target.RunState,
			"cwd":             target.Cwd,
			"title":           target.Title,
		}
		if al := strings.TrimSpace(target.Alias); al != "" {
			out["alias"] = al
		}
		if target.Role != nil {
			out["role"] = target.Role
		}
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(out)
			return 0
		}
		roleSeg := ""
		if target.Role != nil && strings.TrimSpace(target.Role.Badge) != "" {
			roleSeg = fmt.Sprintf("  role=%s(%s)", target.Role.Badge, target.Role.RoleID)
		}
		shortSeg := "#" + peerShortCode(target.ConversationID)
		if al := strings.TrimSpace(target.Alias); al != "" {
			shortSeg = fmt.Sprintf("@%s (%s)", al, shortSeg)
		}
		fmt.Printf("wt_pid=%d  short=%s  state=%s%s  cwd=%s  title=%q\n",
			target.WTPID, shortSeg, target.RunState, roleSeg, target.Cwd, target.Title)
		return 0

	case "send":
		opts, perr := parsePeerSendArgs(args[1:])
		if opts.ShowHelp {
			printPeerUsage()
			return 0
		}
		if perr != nil {
			fmt.Fprintln(os.Stderr, perr.Error())
			return 2
		}
		rawMsg := opts.Msg
		if opts.UseStdin {
			buf, err := io.ReadAll(io.LimitReader(os.Stdin, peerMaxMessageBytes+1))
			if err != nil {
				fmt.Fprintf(os.Stderr, "读取标准输入失败: %v\n", err)
				return 1
			}
			if len(buf) > peerMaxMessageBytes {
				fmt.Fprintf(os.Stderr, "消息超过单次发送上限 (%d bytes)\n", peerMaxMessageBytes)
				return 1
			}
			rawMsg = string(buf)
		} else if len(rawMsg) > peerMaxMessageBytes {
			fmt.Fprintf(os.Stderr, "消息超过单次发送上限 (%d bytes)\n", peerMaxMessageBytes)
			return 1
		}
		cleanMsg := sanitizePeerMessage(rawMsg)
		if cleanMsg == "" {
			fmt.Fprintln(os.Stderr, "消息内容为空（控制字符已过滤）")
			return 1
		}

		now := time.Now()
		msgID := opts.MsgID
		if msgID == "" {
			msgID = newPeerMsgID()
		}
		envInput := &PeerEnvelope{
			MsgID:         msgID,
			ReqID:         opts.ReqID,
			Kind:          opts.Kind,
			CreatedAtMs:   now.UnixMilli(),
			TTLSec:        opts.TTLSec,
			HopCount:      opts.HopCount,
			MaxHops:       opts.MaxHops,
			ViaSubagent:   opts.ViaSubagent,
			SourceAgentID: opts.SourceAgentID,
		}
		normEnv, envErr := normalizeAndValidatePeerEnvelope(envInput, cleanMsg, now.UnixMilli())
		if envErr != nil {
			fmt.Fprintf(os.Stderr, "信封参数校验失败: %v\n", envErr)
			return 2
		}
		if opts.ReqID != "" || opts.Kind != "" {
			cleanMsg = formatPeerMessageWithEnvelopePrefix(cleanMsg, normEnv, now)
		}

		// Cross-host routing ONLY when selector contains '/' AND left segment matches a locally paired host.
		// Non-paired '@scope/pkg' strings are NOT misrouted to federation.
		if hostSel, sessSel, isCross := ParseCrossHostSelector(opts.Selector); isCross {
			if matchedHost, ok := matchPairedFedHostHTTP(baseURL, webInfo.Token, hostSel); ok {
				return runPeerCrossHostSend(baseURL, webInfo.Token, matchedHost.Handle, sessSel, envWTPID, envConvID, cleanMsg, opts)
			}
			fmt.Fprintf(os.Stderr, "未找到已配对主机 %q（如需查看已配对主机请执行 `iflyterm host list`）。\n", hostSel)
			return 1
		}

		tabs, err := fetchPeerTabs(baseURL, webInfo.Token, true, peerHTTPTimeout)
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			return 1
		}
		selfPID, selfConv := resolveSelfIdentity(tabs, envWTPID, envConvID)
		target, cands, merr := matchPeerTarget(tabs, opts.Selector)
		if merr != nil {
			fmt.Fprintln(os.Stderr, merr.Error())
			printPeerCandidates(os.Stderr, cands)
			return 1
		}
		if !opts.AllowSelf && isSameSessionTab(*target, selfPID, selfConv) {
			fmt.Fprintln(os.Stderr, "已拒绝向当前自身会话发送协同消息（如需强制发送请加 --allow-self）。")
			return 1
		}
		sendResp, err := sendPeerMessageHTTP(baseURL, webInfo.Token, target.WTPID, target.ConversationID, selfConv, cleanMsg, normEnv, peerSendHTTPTimeout)
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			return 1
		}
		metaSuffix := ""
		if sendResp.ViaSubagent {
			metaSuffix += " via_subagent=true"
		}
		if sendResp.HopCount > 0 && sendResp.MaxHops > 0 {
			metaSuffix += fmt.Sprintf(" hop=%d/%d", sendResp.HopCount, sendResp.MaxHops)
		}
		if sendResp.Dropped {
			fmt.Printf("ok delivered=false dropped=true reason=%s req_id=%s state=%s seq=%d%s\n",
				sendResp.DropReason, sendResp.ReqID, sendResp.State, sendResp.Seq, metaSuffix)
			return 0
		}
		if sendResp.Queued {
			deliveryState := sendResp.DeliveryState
			if deliveryState == "" {
				deliveryState = "QUEUED"
			}
			if sendResp.ReqID != "" && sendResp.State != "" {
				fmt.Printf("ok delivered=false queued=true delivery_state=%s target_main_state=%s queue_pos=%d wt_pid=%d short=#%s req_id=%s state=%s seq=%d%s\n",
					deliveryState, sendResp.TargetMainState, sendResp.QueuePosition, target.WTPID, peerShortCode(target.ConversationID), sendResp.ReqID, sendResp.State, sendResp.Seq, metaSuffix)
			} else if sendResp.ReqID != "" {
				fmt.Printf("ok delivered=false queued=true delivery_state=%s target_main_state=%s queue_pos=%d wt_pid=%d short=#%s req_id=%s%s\n",
					deliveryState, sendResp.TargetMainState, sendResp.QueuePosition, target.WTPID, peerShortCode(target.ConversationID), sendResp.ReqID, metaSuffix)
			} else {
				fmt.Printf("ok delivered=false queued=true delivery_state=%s target_main_state=%s queue_pos=%d wt_pid=%d short=#%s%s\n",
					deliveryState, sendResp.TargetMainState, sendResp.QueuePosition, target.WTPID, peerShortCode(target.ConversationID), metaSuffix)
			}
			return 0
		}
		if sendResp.ReqID != "" {
			fmt.Printf("ok delivered=true wt_pid=%d short=#%s req_id=%s state=%s seq=%d%s\n",
				target.WTPID, peerShortCode(target.ConversationID), sendResp.ReqID, sendResp.State, sendResp.Seq, metaSuffix)
		} else {
			fmt.Printf("ok wt_pid=%d short=#%s%s\n", target.WTPID, peerShortCode(target.ConversationID), metaSuffix)
		}
		return 0

	case "req":
		return runPeerReqSubcommand(baseURL, webInfo.Token, args[1:])

	case "audit":
		return runPeerAuditSubcommand(baseURL, webInfo.Token, args[1:])

	default:
		fmt.Fprintf(os.Stderr, "未知 peer 子命令: %s\n", sub)
		printPeerUsage()
		return 2
	}
}

func runPeerReqSubcommand(baseURL, token string, args []string) int {
	if len(args) == 0 {
		printPeerUsage()
		return 2
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	switch sub {
	case "status":
		asJSON := false
		reqID := ""
		remoteHost := ""
		for i := 1; i < len(args); i++ {
			a := args[i]
			switch a {
			case "--json":
				asJSON = true
			case "--remote":
				if i+1 >= len(args) {
					fmt.Fprintln(os.Stderr, "--remote 缺少主机参数")
					return 2
				}
				remoteHost = strings.TrimPrefix(strings.TrimSpace(args[i+1]), "@")
				i++
			case "-h", "--help":
				printPeerUsage()
				return 0
			default:
				if strings.HasPrefix(a, "-") {
					fmt.Fprintf(os.Stderr, "未知参数: %s\n", a)
					return 2
				}
				if reqID == "" {
					reqID = a
				}
			}
		}
		if reqID == "" {
			fmt.Fprintln(os.Stderr, "用法: iflyterm peer req status <req_id> [--remote <host>] [--json]")
			return 2
		}
		if remoteHost != "" {
			return runPeerFedReqStatus(baseURL, token, reqID, remoteHost, asJSON)
		}
		rec, found, err := fetchPeerReqStatusHTTP(baseURL, token, reqID, peerHTTPTimeout)
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			return 1
		}
		if !found {
			// Fallback to local/remote federation req store when not found in same-host peer store.
			if code := runPeerFedReqStatusQuiet(baseURL, token, reqID, "", asJSON); code == 0 {
				return 0
			}
			fmt.Fprintf(os.Stderr, "未找到协同请求记录: %s\n", strings.ToUpper(strings.TrimSpace(reqID)))
			return 1
		}
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(rec)
			return 0
		}
		fmt.Printf("req_id=%s  state=%s  last_kind=%s  seq=%d  target_pid=%d  updated_at=%s\n",
			rec.ReqID, rec.State, rec.LastKind, rec.Seq, rec.TargetPID, time.UnixMilli(rec.UpdatedAtMs).Format(time.RFC3339))
		return 0

	case "list", "ls":
		activeOnly := false
		asJSON := false
		for _, a := range args[1:] {
			switch a {
			case "--active":
				activeOnly = true
			case "--json":
				asJSON = true
			case "-h", "--help":
				printPeerUsage()
				return 0
			default:
				fmt.Fprintf(os.Stderr, "未知参数: %s\n", a)
				return 2
			}
		}
		reqs, err := fetchPeerReqsListHTTP(baseURL, token, activeOnly, peerHTTPTimeout)
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			return 1
		}
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(reqs)
			return 0
		}
		if len(reqs) == 0 {
			fmt.Println("暂无协同请求记录。")
			return 0
		}
		for _, r := range reqs {
			fmt.Printf("req_id=%s  state=%s  last_kind=%s  seq=%d  target_pid=%d  updated_at=%s\n",
				r.ReqID, r.State, r.LastKind, r.Seq, r.TargetPID, time.UnixMilli(r.UpdatedAtMs).Format(time.RFC3339))
		}
		return 0

	case "close":
		reqID := ""
		remoteHost := ""
		for i := 1; i < len(args); i++ {
			a := args[i]
			if a == "-h" || a == "--help" {
				printPeerUsage()
				return 0
			}
			if a == "--remote" {
				if i+1 >= len(args) {
					fmt.Fprintln(os.Stderr, "--remote 缺少主机参数")
					return 2
				}
				remoteHost = strings.TrimPrefix(strings.TrimSpace(args[i+1]), "@")
				i++
				continue
			}
			if strings.HasPrefix(a, "-") {
				fmt.Fprintf(os.Stderr, "未知参数: %s\n", a)
				return 2
			}
			if reqID == "" {
				reqID = a
			}
		}
		if reqID == "" {
			fmt.Fprintln(os.Stderr, "用法: iflyterm peer req close <req_id> [--remote <host>]")
			return 2
		}
		if remoteHost != "" {
			return runPeerFedReqClose(baseURL, token, reqID, remoteHost)
		}
		rec, err := closePeerReqHTTP(baseURL, token, reqID, peerHTTPTimeout)
		if err != nil {
			if code := runPeerFedReqCloseQuiet(baseURL, token, reqID, ""); code == 0 {
				return 0
			}
			fmt.Fprintln(os.Stderr, err.Error())
			return 1
		}
		fmt.Printf("ok req_id=%s state=%s seq=%d\n", rec.ReqID, rec.State, rec.Seq)
		return 0

	default:
		fmt.Fprintf(os.Stderr, "未知 peer req 子命令: %s\n", sub)
		printPeerUsage()
		return 2
	}
}

func formatPeerListLine(wtPID uint32, shortID, runState string, role *SessionRoleSummary, cwd, title string, isSelf bool) string {
	return formatPeerListLineWithAlias(wtPID, "", shortID, runState, role, cwd, title, isSelf)
}

func formatPeerListLineWithAlias(wtPID uint32, alias, shortID, runState string, role *SessionRoleSummary, cwd, title string, isSelf bool) string {
	selfTag := ""
	if isSelf {
		selfTag = " [self]"
	}
	code := shortID
	if code != "" {
		code = "#" + code
	} else {
		code = "-"
	}
	if al := strings.TrimSpace(alias); al != "" {
		if code != "-" {
			code = fmt.Sprintf("@%s (%s)", al, code)
		} else {
			code = "@" + al
		}
	}
	roleSeg := ""
	if role != nil && strings.TrimSpace(role.Badge) != "" {
		roleSeg = fmt.Sprintf("  role=%s(%s)", role.Badge, role.RoleID)
	}
	return fmt.Sprintf("wt_pid=%d  short=%s  state=%s%s  cwd=%s  title=%q%s",
		wtPID, code, runState, roleSeg, cwd, title, selfTag)
}

func printPeerCandidates(w io.Writer, cands []AgyTabSummary) {
	for _, c := range cands {
		shortSeg := "#" + peerShortCode(c.ConversationID)
		if al := strings.TrimSpace(c.Alias); al != "" {
			shortSeg = fmt.Sprintf("@%s (%s)", al, shortSeg)
		}
		fmt.Fprintf(w, "  候选: wt_pid=%d  short=%s  state=%s  title=%q\n",
			c.WTPID, shortSeg, c.RunState, c.Title)
	}
}
