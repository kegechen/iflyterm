package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func runMCPServer(args []string) int {
	baseURL := "http://127.0.0.1:7681"
	for i := 0; i < len(args); i++ {
		if args[i] == "--url" && i+1 < len(args) {
			baseURL = strings.TrimRight(args[i+1], "/")
			i++
		}
	}

	reader := bufio.NewReaderSize(os.Stdin, 1024*1024)
	writer := bufio.NewWriter(os.Stdout)

	sendResp := func(resp mcpResponse) {
		raw, err := json.Marshal(resp)
		if err != nil {
			return
		}
		_, _ = writer.Write(raw)
		_ = writer.WriteByte('\n')
		_ = writer.Flush()
	}

	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if err == io.EOF && len(bytes.TrimSpace(line)) == 0 {
				return 0
			}
			if len(bytes.TrimSpace(line)) == 0 {
				return 0
			}
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}

		var req mcpRequest
		if jerr := json.Unmarshal(trimmed, &req); jerr != nil {
			sendResp(mcpResponse{
				JSONRPC: "2.0",
				Error:   &mcpError{Code: -32700, Message: "parse error: " + jerr.Error()},
			})
			continue
		}

		// Notifications have no id; do not reply.
		isNotification := len(req.ID) == 0 || string(req.ID) == "null"
		switch req.Method {
		case "initialize":
			sendResp(mcpResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities": map[string]any{
						"tools": map[string]any{},
					},
					"serverInfo": map[string]any{
						"name":    "tailterm-diag",
						"version": "0.2.10",
					},
				},
			})
		case "notifications/initialized", "notifications/cancelled":
			// No-op notification.
		case "ping":
			if !isNotification {
				sendResp(mcpResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
			}
		case "tools/list":
			sendResp(mcpResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"tools": mcpDiagToolList(),
				},
			})
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			if perr := json.Unmarshal(req.Params, &p); perr != nil {
				sendResp(mcpResponse{
					JSONRPC: "2.0",
					ID:      req.ID,
					Error:   &mcpError{Code: -32602, Message: "invalid params: " + perr.Error()},
				})
				continue
			}
			text, isErr := dispatchMCPDiagTool(baseURL, p.Name, p.Arguments)
			sendResp(mcpResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"content": []map[string]any{
						{"type": "text", "text": text},
					},
					"isError": isErr,
				},
			})
		default:
			if !isNotification {
				sendResp(mcpResponse{
					JSONRPC: "2.0",
					ID:      req.ID,
					Error:   &mcpError{Code: -32601, Message: "method not found: " + req.Method},
				})
			}
		}
	}
}

func mcpDiagToolList() []map[string]any {
	return []map[string]any{
		{
			"name":        "tailterm_diag_status",
			"description": "获取 TailTerm 电脑服务端状态、Tailscale 节点与 DERP/直连状态、serve 映射，以及安卓端实时在线状态与最近一次同步的离线诊断日志摘要。",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			"name":        "tailterm_pull_android_diag",
			"description": "主动拉取安卓 TailTerm 应用的诊断日志（含连接设置、手机网卡/VPN、tsnet 底层 250 条日志、应用层连接/WS 错误及连不上时落盘保存的历史失败日志）。若手机当前在线则实时通过 WebSocket 拉取；若手机已离线则返回最近一次连上后自动同步或手动上传的缓存日志。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"snapshot", "clear"},
						"description": "snapshot（默认，拉取完整诊断报告）或 clear（清空手机端日志缓冲）。",
					},
					"max_chars": map[string]any{
						"type":        "integer",
						"description": "返回日志最大字符数（默认 24000，保留头尾关键信息）。",
					},
					"only_errors": map[string]any{
						"type":        "boolean",
						"description": "为 true 时只筛出包含 error/fail/timeout/offline/VPN/setting 的关键行。",
					},
				},
			},
		},
		{
			"name":        "tailterm_diag_server_logs",
			"description": "查看电脑端 wt-mirror 服务状态、活跃终端标签与后台日志文件尾部，便于与手机日志交叉定位问题。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"tail_lines": map[string]any{
						"type":        "integer",
						"description": "每个日志文件读取最后多少行（默认 80）。",
					},
				},
			},
		},
		{
			"name":        "tailterm_diag_adb_pull",
			"description": "当手机通过 USB 或无线 ADB 连接到电脑、但网络完全连不上服务端时，直接通过 ADB 拉取 TailTermDiag logcat、崩溃日志与安卓本地落盘的 tailterm-diag.log。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"serial": map[string]any{
						"type":        "string",
						"description": "可选：指定 ADB 设备序列号；留空自动选择第一台在线设备。",
					},
					"tail_lines": map[string]any{
						"type":        "integer",
						"description": "返回日志最后多少行（默认 150）。",
					},
				},
			},
		},
		{
			"name":        "tailterm_voice_perf",
			"description": "查询、开关或分析语音通话端到端性能埋点（按 trace_id 查单次全链路分段耗时，或按时间范围统计均值/P50/P90/P95 及最慢环节定位）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"analyze", "enable", "disable", "status", "clear"},
						"description": "analyze（默认，按 trace_id 或时间范围分析）、enable/disable（开关埋点）、status（查看开关状态）、clear（清空记录）。",
					},
					"trace_id": map[string]any{
						"type":        "string",
						"description": "可选，按单个 trace_id 查看该轮完整端云分段耗时明细。",
					},
					"since": map[string]any{
						"type":        "string",
						"description": "可选，起始时间或相对时长（如 1h、24h、7d 或 RFC3339）。",
					},
					"until": map[string]any{
						"type":        "string",
						"description": "可选，截止时间（RFC3339 或 YYYY-MM-DD HH:MM:SS）。",
					},
					"engine_mode": map[string]any{
						"type":        "string",
						"description": "可选，按引擎模式过滤（direct_main / light_http / agy_subagent）。",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "最多分析轮次（默认 100）。",
					},
				},
			},
		},
		{
			"name":        "iflyterm_fed_list_peers",
			"description": "列出已配对跨主机节点及其连通状态（reachable/transport）；可选查询指定主机或全部在线主机上已显式暴露的远端 Agent 会话列表。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"host": map[string]any{
						"type":        "string",
						"description": "可选：指定已配对主机句柄（如 kylin）或 node_id 前缀，不填则列出所有已配对主机。",
					},
					"include_sessions": map[string]any{
						"type":        "boolean",
						"description": "可选：为 true 时同步拉取目标主机已显式暴露的远端会话摘要列表。",
					},
				},
			},
		},
		{
			"name":        "iflyterm_fed_send",
			"description": "向跨主机已暴露的远端会话（@<host>/<session>）发送结构化跨机消息（req/ack/ping/done/note）。出站内容强制经过 EgressPrivacyGateway 四层脱敏/拦截；若命中高危凭证规则将阻断并返回 rule_id。",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"target", "text"},
				"properties": map[string]any{
					"target": map[string]any{
						"type":        "string",
						"description": "目标跨主机选择器，格式 @<host>/<alias|#short|pid>（如 @kylin/构建机）。",
					},
					"text": map[string]any{
						"type":        "string",
						"description": "要发送的正文内容（严禁包含私钥、token、内网凭据）。",
					},
					"kind": map[string]any{
						"type":        "string",
						"enum":        []string{"req", "ack", "ping", "done", "note"},
						"description": "消息类型，默认 req。",
					},
					"req_id": map[string]any{
						"type":        "string",
						"description": "可选：关联的跨机请求编号（ack/ping/done 时必填）。",
					},
					"tier": map[string]any{
						"type":        "string",
						"enum":        []string{"read_only", "controlled_task"},
						"description": "可选：请求权限档位（默认 read_only，不得高于对端会话暴露档位）。",
					},
					"ttl_sec": map[string]any{
						"type":        "integer",
						"description": "可选：消息有效期秒数（默认 1800）。",
					},
					"queue_if_busy": map[string]any{
						"type":        "boolean",
						"description": "可选：目标会话忙碌时是否入队等待（默认 false，忙时立即返回 409 session_busy）。",
					},
				},
			},
		},
		{
			"name":        "iflyterm_fed_poll_req",
			"description": "查询跨主机协同请求（req_id）的最新状态与已脱敏的结果正文（本地回推缓存或远端实时查询）。",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"req_id"},
				"properties": map[string]any{
					"req_id": map[string]any{
						"type":        "string",
						"description": "要查询的跨机请求编号（如 REQ-AB12-01）。",
					},
					"host": map[string]any{
						"type":        "string",
						"description": "可选：指定远端主机句柄以实时拉取远端请求状态。",
					},
				},
			},
		},
	}
}

func dispatchMCPDiagTool(baseURL, name string, args map[string]any) (string, bool) {
	switch name {
	case "tailterm_diag_status":
		return toolDiagStatus(baseURL), false
	case "tailterm_pull_android_diag":
		action, _ := args["action"].(string)
		if action == "" {
			action = "snapshot"
		}
		maxChars := 24000
		if v, ok := args["max_chars"].(float64); ok && int(v) >= 500 {
			maxChars = int(v)
		}
		onlyErrors, _ := args["only_errors"].(bool)
		return toolPullAndroidDiag(baseURL, action, maxChars, onlyErrors)
	case "tailterm_diag_server_logs":
		tailLines := 80
		if v, ok := args["tail_lines"].(float64); ok && int(v) > 0 {
			tailLines = int(v)
		}
		return toolDiagServerLogs(baseURL, tailLines), false
	case "tailterm_diag_adb_pull":
		serial, _ := args["serial"].(string)
		tailLines := 150
		if v, ok := args["tail_lines"].(float64); ok && int(v) > 0 {
			tailLines = int(v)
		}
		return toolDiagADBPull(serial, tailLines)
	case "tailterm_voice_perf":
		return toolDiagVoicePerf(baseURL, args)
	case "iflyterm_fed_list_peers":
		return toolFedListPeers(baseURL, args)
	case "iflyterm_fed_send":
		return toolFedSend(baseURL, args)
	case "iflyterm_fed_poll_req":
		return toolFedPollReq(baseURL, args)
	default:
		return "unknown tool: " + name, true
	}
}

func toolDiagVoicePerf(baseURL string, args map[string]any) (string, bool) {
	action, _ := args["action"].(string)
	if action == "" {
		action = "analyze"
	}
	switch action {
	case "enable", "disable":
		on := action == "enable"
		payload, _ := json.Marshal(map[string]bool{"enabled": on})
		req, err := http.NewRequest(http.MethodPost, baseURL+"/api/diag/voice-perf/config", bytes.NewReader(payload))
		if err != nil {
			return err.Error(), true
		}
		req.Header.Set("Content-Type", "application/json")
		if _, tok := readLocalWebDaemonAccess(); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := (&http.Client{Timeout: 4 * time.Second}).Do(req)
		if err != nil {
			st := newVoicePerfStore(stateRootDir())
			if serr := st.SetEnabled(on); serr != nil {
				return fmt.Sprintf("设置失败: %v", serr), true
			}
			return fmt.Sprintf("服务离线，已直接更新本地语音性能埋点开关为 %v。", on), false
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode >= 300 {
			return fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))), true
		}
		return fmt.Sprintf("语音性能埋点已设为 %v。", on), false
	case "clear":
		req, err := http.NewRequest(http.MethodDelete, baseURL+"/api/diag/voice-perf/traces", nil)
		if err == nil {
			if _, tok := readLocalWebDaemonAccess(); tok != "" {
				req.Header.Set("Authorization", "Bearer "+tok)
			}
			if resp, derr := (&http.Client{Timeout: 4 * time.Second}).Do(req); derr == nil {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
				if resp.StatusCode >= 300 {
					return fmt.Sprintf("清空失败 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))), true
				}
				return "已清空语音性能埋点记录。", false
			}
		}
		st := newVoicePerfStore(stateRootDir())
		if err := st.Clear(); err != nil {
			return fmt.Sprintf("清空失败: %v", err), true
		}
		return "已清空本地语音性能埋点记录。", false
	case "status":
		code, body, err := httpGetLocal(baseURL+"/api/diag/voice-perf/config", 4*time.Second)
		if err == nil && code == http.StatusOK {
			return string(body), false
		}
		st := newVoicePerfStore(stateRootDir())
		return fmt.Sprintf("enabled=%v file=%s", st.IsEnabled(), filepath.Base(st.traceLogPath())), false
	default:
		q := url.Values{}
		if v, _ := args["trace_id"].(string); strings.TrimSpace(v) != "" {
			q.Set("trace_id", strings.TrimSpace(v))
		}
		if v, _ := args["since"].(string); strings.TrimSpace(v) != "" {
			q.Set("since", strings.TrimSpace(v))
		}
		if v, _ := args["until"].(string); strings.TrimSpace(v) != "" {
			q.Set("until", strings.TrimSpace(v))
		}
		if v, _ := args["engine_mode"].(string); strings.TrimSpace(v) != "" {
			q.Set("engine_mode", strings.TrimSpace(v))
		}
		if v, ok := args["limit"].(float64); ok && int(v) > 0 {
			q.Set("limit", fmt.Sprintf("%d", int(v)))
		}
		target := baseURL + "/api/diag/voice-perf/traces"
		if enc := q.Encode(); enc != "" {
			target += "?" + enc
		}
		code, body, err := httpGetLocal(target, 5*time.Second)
		if err == nil {
			if code == http.StatusOK {
				var doc struct {
					Analysis voicePerfAnalysis `json:"analysis"`
				}
				if json.Unmarshal(body, &doc) == nil {
					return formatVoicePerfTextReport(doc.Analysis), false
				}
				return string(body), false
			}
			if code >= 400 && code < 500 {
				return fmt.Sprintf("请求参数错误 (HTTP %d): %s", code, strings.TrimSpace(string(body))), true
			}
		}
		st := newVoicePerfStore(stateRootDir())
		now := time.Now()
		since, serr := parseVoicePerfTimeParam(q.Get("since"), now)
		if serr != nil {
			return fmt.Sprintf("参数 since 无效: %v", serr), true
		}
		until, uerr := parseVoicePerfTimeParam(q.Get("until"), now)
		if uerr != nil {
			return fmt.Sprintf("参数 until 无效: %v", uerr), true
		}
		limit := 100
		if v, ok := args["limit"].(float64); ok && int(v) > 0 {
			limit = int(v)
		}
		a := st.Analyze(voicePerfQueryOpts{
			TraceID:    q.Get("trace_id"),
			Since:      since,
			Until:      until,
			EngineMode: q.Get("engine_mode"),
			Limit:      limit,
		})
		return formatVoicePerfTextReport(a), false
	}
}

func httpGetLocal(targetURL string, timeout time.Duration) (int, []byte, error) {
	req, err := http.NewRequest(http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, nil, err
	}
	if _, tok := readLocalWebDaemonAccess(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	cli := &http.Client{Timeout: timeout}
	resp, err := cli.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	return resp.StatusCode, body, err
}

func runCmdQuick(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func toolDiagStatus(baseURL string) string {
	var sb strings.Builder
	sb.WriteString("=== 1. TailTerm PC 服务端状态 ===\n")
	code, body, err := httpGetLocal(baseURL+"/api/diag/status", 4*time.Second)
	if err != nil {
		sb.WriteString(fmt.Sprintf("服务不可达 (%s): %v\n", baseURL, err))
	} else {
		sb.WriteString(fmt.Sprintf("HTTP %d: %s\n", code, string(body)))
	}

	sb.WriteString("\n=== 2. 本机 Tailscale 状态（含手机节点） ===\n")
	if raw, terr := runCmdQuick(4*time.Second, "tailscale", "status", "--json"); terr != nil {
		sb.WriteString(fmt.Sprintf("tailscale status 失败: %v\n", terr))
	} else {
		var ts struct {
			BackendState string `json:"BackendState"`
			Self         struct {
				HostName     string   `json:"HostName"`
				DNSName      string   `json:"DNSName"`
				TailscaleIPs []string `json:"TailscaleIPs"`
				Relay        string   `json:"Relay"`
				Online       bool     `json:"Online"`
			} `json:"Self"`
			Peer map[string]struct {
				HostName     string   `json:"HostName"`
				DNSName      string   `json:"DNSName"`
				OS           string   `json:"OS"`
				TailscaleIPs []string `json:"TailscaleIPs"`
				Relay        string   `json:"Relay"`
				CurAddr      string   `json:"CurAddr"`
				Online       bool     `json:"Online"`
				Active       bool     `json:"Active"`
				LastSeen     string   `json:"LastSeen"`
			} `json:"Peer"`
		}
		if json.Unmarshal([]byte(raw), &ts) == nil {
			sb.WriteString(fmt.Sprintf("BackendState=%s Self=%s (%s) IPs=%v Relay=%s Online=%v\n",
				ts.BackendState, ts.Self.HostName, strings.TrimSuffix(ts.Self.DNSName, "."), ts.Self.TailscaleIPs, ts.Self.Relay, ts.Self.Online))
			sb.WriteString("移动/TailTerm 节点:\n")
			found := 0
			for _, p := range ts.Peer {
				low := strings.ToLower(p.HostName + " " + p.OS)
				if strings.Contains(low, "android") || strings.Contains(low, "tailterm") || strings.Contains(low, "agy-chat") || strings.Contains(low, "xiaomi") || strings.Contains(low, "huawei") || strings.Contains(low, "iphone") {
					found++
					sb.WriteString(fmt.Sprintf("  - %s (OS=%s, IPs=%v, online=%v, active=%v, relay=%s, curAddr=%s, lastSeen=%s)\n",
						p.HostName, p.OS, p.TailscaleIPs, p.Online, p.Active, p.Relay, p.CurAddr, p.LastSeen))
				}
			}
			if found == 0 {
				sb.WriteString("  (未匹配到明显移动/TailTerm节点)\n")
			}
		} else {
			sb.WriteString("JSON 解析失败\n")
		}
	}

	sb.WriteString("\n=== 3. Tailscale Serve 状态 ===\n")
	if out, serr := runCmdQuick(3*time.Second, "tailscale", "serve", "status"); serr != nil {
		sb.WriteString(fmt.Sprintf("serve status 失败: %v\n", serr))
	} else if out == "" {
		sb.WriteString("(无 serve 规则)\n")
	} else {
		sb.WriteString(out + "\n")
	}
	return redactDiagOutput(sb.String())
}

func toolPullAndroidDiag(baseURL, action string, maxChars int, onlyErrors bool) (string, bool) {
	if action != "clear" {
		action = "snapshot"
	}
	q := url.Values{}
	q.Set("action", action)
	q.Set("timeout", "6")
	reqURL := fmt.Sprintf("%s/api/diag/live?%s", strings.TrimRight(baseURL, "/"), q.Encode())
	code, body, err := httpGetLocal(reqURL, 9*time.Second)
	if err != nil {
		// Fallback directly to local file if daemon is stopped.
		diagPath := filepath.Join(stateRootDir(), "android-diag.log")
		if raw, ferr := os.ReadFile(diagPath); ferr == nil {
			text := formatDiagReport(string(raw), maxChars, onlyErrors)
			return fmt.Sprintf("[来源: 本地离线文件 %s (服务端不可达: %v)]\n\n%s", diagPath, err, text), false
		}
		return fmt.Sprintf("拉取失败，服务端不可达 (%v)，且无本地缓存文件 %s", err, diagPath), true
	}
	if code != http.StatusOK {
		return fmt.Sprintf("HTTP %d: %s", code, string(body)), true
	}
	var resp struct {
		OK        bool   `json:"ok"`
		Online    bool   `json:"online"`
		Source    string `json:"source"`
		Device    string `json:"device"`
		Version   string `json:"version"`
		FetchedAt string `json:"fetched_at"`
		PullErr   string `json:"pull_err"`
		Message   string `json:"message"`
		Report    string `json:"report"`
	}
	if jerr := json.Unmarshal(body, &resp); jerr != nil {
		return string(body), false
	}
	if !resp.OK {
		return fmt.Sprintf("无法获取安卓日志: %s (detail: %s)", resp.Message, resp.PullErr), false
	}
	header := fmt.Sprintf("[来源: %s | 手机在线: %v | 设备: %s | 版本: %s | 时间: %s]",
		resp.Source, resp.Online, resp.Device, resp.Version, resp.FetchedAt)
	if !resp.Online && resp.PullErr != "" {
		header += fmt.Sprintf("\n[提示: 当前未检测到手机在线 (%s)，以下为上次连上后自动同步的诊断日志]", resp.PullErr)
	}
	text := formatDiagReport(resp.Report, maxChars, onlyErrors)
	return header + "\n\n" + text, false
}

func formatDiagReport(report string, maxChars int, onlyErrors bool) string {
	if onlyErrors {
		lines := strings.Split(report, "\n")
		var kept []string
		for _, ln := range lines {
			low := strings.ToLower(ln)
			if strings.HasPrefix(ln, "===") ||
				strings.HasPrefix(ln, "连接模式") ||
				strings.HasPrefix(ln, "target") ||
				strings.HasPrefix(ln, "direct") ||
				strings.HasPrefix(ln, "state:") ||
				strings.HasPrefix(ln, "ActiveNetwork") ||
				strings.Contains(low, "err") ||
				strings.Contains(low, "fail") ||
				strings.Contains(low, "timeout") ||
				strings.Contains(low, "offline") ||
				strings.Contains(low, "vpn") ||
				strings.Contains(low, "tun") ||
				strings.Contains(low, "derp") ||
				strings.Contains(low, "denied") ||
				strings.Contains(low, "refused") {
				kept = append(kept, ln)
			}
		}
		report = strings.Join(kept, "\n")
	}
	if maxChars > 0 && len(report) > maxChars {
		head := maxChars / 3
		tail := maxChars - head
		report = report[:head] + "\n\n... [中间省略 " + fmt.Sprintf("%d", len(report)-maxChars) + " 字节] ...\n\n" + report[len(report)-tail:]
	}
	return report
}

var (
	diagJWTRe          = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
	diagAWSKeyRe       = regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)
	diagTSAuthKeyRe    = regexp.MustCompile(`\btskey-auth-[A-Za-z0-9_-]+\b`)
	diagAdminHeaderRe  = regexp.MustCompile(`(?i)(X-IFlyTerm-(?:Admin-Token|UI-Nonce)\s*[:=]\s*)([^\s"',;]+)`)
)

func redactDiagOutput(raw string) string {
	s := redactSearchSnippet(raw)
	s = diagJWTRe.ReplaceAllString(s, "[REDACTED_JWT]")
	s = diagAWSKeyRe.ReplaceAllString(s, "[REDACTED_AWS_KEY]")
	s = diagTSAuthKeyRe.ReplaceAllString(s, "[REDACTED_TSKEY]")
	s = diagAdminHeaderRe.ReplaceAllString(s, "${1}[REDACTED]")
	return s
}

func toolDiagServerLogs(baseURL string, tailLines int) string {
	var sb strings.Builder
	sb.WriteString("=== 1. 活跃终端会话 (/api/sessions) ===\n")
	if code, body, err := httpGetLocal(baseURL+"/api/sessions", 3*time.Second); err != nil {
		sb.WriteString(fmt.Sprintf("请求失败: %v\n", err))
	} else {
		sb.WriteString(fmt.Sprintf("HTTP %d: %s\n", code, string(body)))
	}

	root := stateRootDir()
	entries, _ := os.ReadDir(root)
	sb.WriteString(fmt.Sprintf("\n=== 2. 服务端日志目录 (%s) ===\n", root))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".log") {
			continue
		}
		if strings.EqualFold(e.Name(), "android-diag.log") {
			continue
		}
		p := filepath.Join(root, e.Name())
		fi, _ := e.Info()
		if fi != nil {
			sb.WriteString(fmt.Sprintf("\n--- %s (%d bytes, mod=%s) ---\n", e.Name(), fi.Size(), fi.ModTime().Format(time.RFC3339)))
		}
		if raw, err := readFileTail(p, 512*1024); err == nil {
			lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
			if len(lines) > tailLines {
				lines = lines[len(lines)-tailLines:]
			}
			sb.WriteString(strings.Join(lines, "\n") + "\n")
		}
	}
	return redactDiagOutput(sb.String())
}

func readFileTail(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := fi.Size()
	if size > maxBytes {
		if _, err := f.Seek(size-maxBytes, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

var validADBSerialRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

func findADBPath() string {
	if envADB := strings.TrimSpace(os.Getenv("IFLYTERM_ADB_PATH")); envADB != "" {
		if _, err := os.Stat(envADB); err == nil {
			return envADB
		}
	}
	adbName := "adb"
	if runtime.GOOS == "windows" {
		adbName = "adb.exe"
	}
	if p, err := exec.LookPath(adbName); err == nil {
		return p
	}
	if adbName != "adb" {
		if p, err := exec.LookPath("adb"); err == nil {
			return p
		}
	}
	var candidates []string
	if sdk := strings.TrimSpace(os.Getenv("ANDROID_HOME")); sdk != "" {
		candidates = append(candidates, filepath.Join(sdk, "platform-tools", adbName))
	}
	if sdk := strings.TrimSpace(os.Getenv("ANDROID_SDK_ROOT")); sdk != "" {
		candidates = append(candidates, filepath.Join(sdk, "platform-tools", adbName))
	}
	if runtime.GOOS == "windows" {
		if localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localApp != "" {
			candidates = append(candidates, filepath.Join(localApp, "Android", "Sdk", "platform-tools", "adb.exe"))
		}
	} else if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates,
			filepath.Join(home, "Library", "Android", "sdk", "platform-tools", "adb"),
			filepath.Join(home, "Android", "Sdk", "platform-tools", "adb"),
			"/opt/homebrew/bin/adb",
			"/usr/local/bin/adb",
		)
	}
	for _, c := range candidates {
		if c != "" {
			if _, err := os.Stat(c); err == nil {
				return c
			}
		}
	}
	return ""
}

func toolDiagADBPull(serial string, tailLines int) (string, bool) {
	adb := findADBPath()
	if adb == "" {
		return "未找到 adb（请确认已安装 Android platform-tools 或配置 IFLYTERM_ADB_PATH）", true
	}
	devsOut, err := runCmdQuick(4*time.Second, adb, "devices")
	if err != nil {
		return fmt.Sprintf("adb devices 失败: %v (%s)", err, devsOut), true
	}
	serial = strings.TrimSpace(serial)
	if serial == "" {
		for _, ln := range strings.Split(devsOut, "\n") {
			fields := strings.Fields(ln)
			if len(fields) >= 2 && fields[1] == "device" {
				serial = fields[0]
				break
			}
		}
	}
	if serial == "" {
		return "当前没有通过 USB/无线 ADB 连接的在线安卓设备。\nadb devices 输出:\n" + devsOut, false
	}
	if strings.HasPrefix(serial, "-") || !validADBSerialRe.MatchString(serial) {
		return "非法的 ADB 设备序列号", true
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== ADB 设备: %s ===\n", serial))
	pkg := "io.qzz.ifly.term"
	pidOut, _ := runCmdQuick(3*time.Second, adb, "-s", serial, "shell", "pidof", pkg)
	if strings.TrimSpace(pidOut) == "" {
		if oldPid, _ := runCmdQuick(3*time.Second, adb, "-s", serial, "shell", "pidof", "io.qzz.ifly.agychat"); strings.TrimSpace(oldPid) != "" {
			pkg = "io.qzz.ifly.agychat"
			pidOut = oldPid
		}
	}
	sb.WriteString(fmt.Sprintf("iFlyTerm (%s) PID: %s\n\n", pkg, strings.TrimSpace(pidOut)))

	sb.WriteString("=== 1. 安卓本地持久化日志 (files/logs/tailterm-diag.log) ===\n")
	fileOut, ferr := runCmdQuick(5*time.Second, adb, "-s", serial, "shell", "run-as", pkg, "cat", "files/logs/tailterm-diag.log")
	if ferr != nil {
		sb.WriteString(fmt.Sprintf("(读取失败: %v)\n", ferr))
	} else {
		lines := strings.Split(strings.ReplaceAll(fileOut, "\r\n", "\n"), "\n")
		if len(lines) > tailLines {
			lines = lines[len(lines)-tailLines:]
		}
		sb.WriteString(strings.Join(lines, "\n") + "\n")
	}

	sb.WriteString("\n=== 2. 实时 Logcat (TailTermDiag + AndroidRuntime:E) ===\n")
	logOut, lerr := runCmdQuick(5*time.Second, adb, "-s", serial, "logcat", "-d", "-v", "time", "-s", "TailTermDiag:*", "AndroidRuntime:E")
	if lerr != nil {
		sb.WriteString(fmt.Sprintf("(logcat 失败: %v)\n", lerr))
	} else {
		lines := strings.Split(strings.ReplaceAll(logOut, "\r\n", "\n"), "\n")
		if len(lines) > tailLines {
			lines = lines[len(lines)-tailLines:]
		}
		sb.WriteString(strings.Join(lines, "\n") + "\n")
	}
	return sb.String(), false
}

// --- Phase 1 Cross-Host Federation MCP Tools (strictly 3 tools per R5) ---

func mcpFedHTTPJSON(method, endpoint string, body any, timeout time.Duration) (int, []byte, error) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, endpoint, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	if _, tok := readLocalWebDaemonAccess(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set(peerClientHeaderKey, "mcp")
	cli := &http.Client{
		Timeout:   timeout,
		Transport: &http.Transport{Proxy: nil},
	}
	resp, err := cli.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	return resp.StatusCode, raw, nil
}

func toolFedListPeers(baseURL string, args map[string]any) (string, bool) {
	base := strings.TrimRight(baseURL, "/")
	hostFilter, _ := args["host"].(string)
	hostFilter = strings.TrimPrefix(strings.TrimSpace(hostFilter), "@")
	includeSessions, _ := args["include_sessions"].(bool)

	code, raw, err := mcpFedHTTPJSON(http.MethodGet, base+"/api/fed/hosts", nil, 8*time.Second)
	if err != nil {
		return fmt.Sprintf("查询跨主机列表失败（服务端不可达）: %v", err), true
	}
	if code != http.StatusOK {
		return fmt.Sprintf("查询跨主机列表失败 (HTTP %d): %s", code, strings.TrimSpace(string(raw))), true
	}
	var hostsResp fedHostsAPIResp
	if err := json.Unmarshal(raw, &hostsResp); err != nil {
		return fmt.Sprintf("解析跨主机列表失败: %v", err), true
	}

	var matched []FedHostStatusView
	for _, h := range hostsResp.Hosts {
		if hostFilter == "" ||
			strings.EqualFold(h.Handle, hostFilter) ||
			strings.HasPrefix(strings.ToLower(h.NodeID), strings.ToLower(hostFilter)) {
			matched = append(matched, h)
		}
	}
	if hostFilter != "" && len(matched) == 0 {
		return fmt.Sprintf("未找到已配对主机 %q。", hostFilter), true
	}

	type peerResult struct {
		Host     FedHostStatusView          `json:"host"`
		Sessions []FedExposedSessionSummary `json:"sessions,omitempty"`
		Error    string                     `json:"error,omitempty"`
	}
	items := make([]peerResult, 0, len(matched))
	for _, h := range matched {
		item := peerResult{Host: h}
		if includeSessions && !hostsResp.Lockdown && h.Reachable != FedReachableCircuitOpen {
			sc, sraw, serr := mcpFedHTTPJSON(http.MethodGet, base+"/api/fed/hosts/"+url.PathEscape(h.Handle)+"/sessions", nil, 12*time.Second)
			if serr != nil {
				item.Error = serr.Error()
			} else if sc != http.StatusOK {
				item.Error = fmt.Sprintf("HTTP %d: %s", sc, strings.TrimSpace(string(sraw)))
			} else {
				var sr struct {
					Sessions []FedExposedSessionSummary `json:"sessions"`
				}
				if json.Unmarshal(sraw, &sr) == nil {
					item.Sessions = sr.Sessions
				}
			}
		}
		items = append(items, item)
	}
	outBytes, _ := json.MarshalIndent(map[string]any{
		"self_node_id":    hostsResp.SelfNodeID,
		"self_host_label": hostsResp.SelfHostLabel,
		"lockdown":        hostsResp.Lockdown,
		"peers":           items,
	}, "", "  ")
	return string(outBytes), false
}

func toolFedSend(baseURL string, args map[string]any) (string, bool) {
	base := strings.TrimRight(baseURL, "/")
	target, _ := args["target"].(string)
	text, _ := args["text"].(string)
	target = strings.TrimSpace(target)
	text = strings.TrimSpace(text)
	if target == "" || text == "" {
		return "缺少必填参数 target 或 text（target 格式应为 @<host>/<session>）。", true
	}
	kind, _ := args["kind"].(string)
	reqID, _ := args["req_id"].(string)
	tier, _ := args["tier"].(string)
	queueIfBusy, _ := args["queue_if_busy"].(bool)
	ttlSec := 0
	if v, ok := args["ttl_sec"].(float64); ok && int(v) > 0 {
		ttlSec = int(v)
	}

	payload := map[string]any{
		"target":        target,
		"text":          text,
		"kind":          strings.TrimSpace(kind),
		"req_id":        strings.TrimSpace(reqID),
		"tier":          strings.TrimSpace(tier),
		"ttl_sec":       ttlSec,
		"queue_if_busy": queueIfBusy,
		"source_wt_pid": parseEnvWTPID(),
	}
	if cid := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID")); cid != "" {
		payload["source_session"] = "conv:" + cid
	}

	code, raw, err := mcpFedHTTPJSON(http.MethodPost, base+"/api/fed/send", payload, 25*time.Second)
	if err != nil {
		return fmt.Sprintf("跨主机发送失败（服务端不可达）: %v", err), true
	}
	var respObj struct {
		OK              bool     `json:"ok"`
		ReqID           string   `json:"req_id"`
		State           string   `json:"state"`
		Code            string   `json:"code"`
		ErrorCode       string   `json:"error_code"`
		RuleID          string   `json:"rule_id"`
		RunState        string   `json:"run_state"`
		Transport       string   `json:"transport"`
		Queued          bool     `json:"queued"`
		PrivacyDecision string   `json:"privacy_decision"`
		RuleIDs         []string `json:"rule_ids"`
		Message         string   `json:"message"`
	}
	_ = json.Unmarshal(raw, &respObj)
	if code < 200 || code >= 300 || !respObj.OK {
		errCode := respObj.Code
		if errCode == "" {
			errCode = respObj.ErrorCode
		}
		if respObj.RuleID != "" {
			return fmt.Sprintf("跨主机发送被出站隐私网关拦截: code=%s rule_id=%s message=%s", errCode, respObj.RuleID, respObj.Message), true
		}
		if errCode != "" {
			extra := ""
			if respObj.RunState != "" {
				extra = " run_state=" + respObj.RunState
			}
			return fmt.Sprintf("跨主机发送失败 (HTTP %d): code=%s%s message=%s", code, errCode, extra, respObj.Message), true
		}
		return fmt.Sprintf("跨主机发送失败 (HTTP %d): %s", code, strings.TrimSpace(string(raw))), true
	}
	outBytes, _ := json.MarshalIndent(map[string]any{
		"ok":               true,
		"req_id":           respObj.ReqID,
		"state":            respObj.State,
		"transport":        respObj.Transport,
		"queued":           respObj.Queued,
		"privacy_decision": respObj.PrivacyDecision,
		"rule_ids":         respObj.RuleIDs,
	}, "", "  ")
	return string(outBytes), false
}

func toolFedPollReq(baseURL string, args map[string]any) (string, bool) {
	base := strings.TrimRight(baseURL, "/")
	reqID, _ := args["req_id"].(string)
	reqID = strings.ToUpper(strings.TrimSpace(reqID))
	if reqID == "" {
		return "缺少必填参数 req_id。", true
	}
	host, _ := args["host"].(string)
	host = strings.TrimPrefix(strings.TrimSpace(host), "@")
	endpoint := base + "/api/fed/reqs/" + url.PathEscape(reqID)
	if host != "" {
		endpoint += "?remote=" + url.QueryEscape(host)
	}
	code, raw, err := mcpFedHTTPJSON(http.MethodGet, endpoint, nil, 12*time.Second)
	if err != nil {
		return fmt.Sprintf("查询跨主机请求失败（服务端不可达）: %v", err), true
	}
	if code != http.StatusOK {
		return fmt.Sprintf("查询跨主机请求失败 (HTTP %d): %s", code, strings.TrimSpace(string(raw))), true
	}
	return strings.TrimSpace(string(raw)), false
}
