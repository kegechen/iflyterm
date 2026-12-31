package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func printHostCLIUsage() {
	fmt.Println(`用法:
  iflyterm host list [--json]                                               查看本机已配对主机与连通状态
  iflyterm host pair [--ttl 300] [--wait] [--json]                          发起跨主机配对，生成一次性配对口令链接（默认 5 分钟过期）
  iflyterm host accept [--stdin] [--handle <别名>] [pair_uri]               接受对端主机配对链接并完成双向 mTLS 绑定（推荐 --stdin 避免历史泄露）
  iflyterm host alias|rename <host> <new_handle>                            修改已配对主机的本地句柄名（@<handle>/<session>）
  iflyterm host status [host] [--json]                                      查看联邦主机连通性、链路类型与熔断冷却状态
  iflyterm host revoke <host>                                               吊销已配对主机并立刻切断其活跃联邦连接与在途任务
  iflyterm host lockdown [on|off|status] [--reason <原因>]                  一键急停 / 解除 / 查看跨主机联邦总闸`)
}

func printExposeCLIUsage() {
	fmt.Println(`用法:
  iflyterm expose set [pid|alias|short] --tier read_only|controlled_task [--ttl 2h] [--session-lifetime] [--hosts h1,h2] [--roots dir1,dir2] [--unsafe-soft-cli]
                                                                            将当前或指定会话显式暴露给已配对主机（默认零暴露）
  iflyterm expose list [--json]                                             查看当前活跃的跨主机暴露策略列表
  iflyterm expose off|revoke [pid|alias|short|grant_id|--all]               立即撤销指定或全部跨主机暴露策略`)
}

func runHostCLI(args []string) int {
	if len(args) == 0 {
		printHostCLIUsage()
		return 1
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	if sub == "-h" || sub == "--help" || sub == "help" {
		printHostCLIUsage()
		return 0
	}
	for _, a := range args[1:] {
		if a == "-h" || a == "--help" {
			printHostCLIUsage()
			return 0
		}
	}

	switch sub {
	case "list", "ls":
		asJSON := false
		for _, a := range args[1:] {
			if a == "--json" {
				asJSON = true
			} else {
				fmt.Fprintf(os.Stderr, "未知参数: %s\n", a)
				return 2
			}
		}
		var out struct {
			OK            bool                `json:"ok"`
			SelfNodeID    string              `json:"self_node_id"`
			SelfHostLabel string              `json:"self_host_label"`
			Lockdown      bool                `json:"lockdown"`
			Hosts         []FedHostStatusView `json:"hosts"`
		}
		if _, err := callRelayAdmin(http.MethodGet, "/admin/fed/hosts", nil, &out, 10*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "查询已配对主机失败: %v\n", err)
			return 1
		}
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(out)
			return 0
		}
		lockTag := ""
		if out.Lockdown {
			lockTag = "  [LOCKDOWN 急停中]"
		}
		fmt.Printf("本机节点: %s (%s)%s\n", out.SelfHostLabel, shortFedNodeID(out.SelfNodeID), lockTag)
		if len(out.Hosts) == 0 {
			fmt.Println("暂无已配对主机。使用 `iflyterm host pair` 发起跨机配对。")
			return 0
		}
		for _, h := range out.Hosts {
			cb := ""
			if h.CircuitCooldownSec > 0 {
				cb = fmt.Sprintf("  cooldown=%ds", h.CircuitCooldownSec)
			}
			fmt.Printf("  @%-16s  node=%s  reachable=%-12s  transport=%-7s  label=%q%s\n",
				h.Handle, shortFedNodeID(h.NodeID), h.Reachable, h.Transport, h.HostLabel, cb)
		}
		return 0

	case "pair":
		ttlSec := 300
		waitMode := false
		asJSON := false
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--ttl":
				if i+1 >= len(args) {
					fmt.Fprintln(os.Stderr, "--ttl 缺少参数值")
					return 2
				}
				v, err := parseFedTTLSeconds(args[i+1])
				if err != nil || v <= 0 {
					fmt.Fprintf(os.Stderr, "无效的 --ttl 参数: %s\n", args[i+1])
					return 2
				}
				ttlSec = v
				i++
			case "--wait":
				waitMode = true
			case "--json":
				asJSON = true
			default:
				fmt.Fprintf(os.Stderr, "未知参数: %s\n", args[i])
				return 2
			}
		}
		var startRes FedPairStartResult
		if _, err := callRelayAdmin(http.MethodPost, "/admin/fed/pair/start", map[string]any{
			"ttl_sec": ttlSec,
		}, &startRes, 15*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "发起主机配对失败: %v\n", err)
			return 1
		}
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(startRes)
			if !waitMode {
				return 0
			}
		} else {
			fmt.Println("已发起跨主机配对（一次性口令，默认 5 分钟过期，严禁泄露给不可信第三方）：")
			fmt.Printf("  配对链接: %s\n", startRes.PairURI)
			fmt.Printf("  过期时间: %s\n", startRes.ExpiresAt.Format(time.RFC3339))
			fmt.Println("  请在对端主机执行（推荐 --stdin 避免命令行历史留痕）：")
			fmt.Println("    iflyterm host accept --stdin")
		}
		if !waitMode {
			return 0
		}
		fmt.Fprintln(os.Stderr, "等待对端主机完成配对确认...")
		deadline := startRes.ExpiresAt.Add(2 * time.Second)
		for time.Now().Before(deadline) {
			var st FedPairStatusResult
			if _, err := callRelayAdmin(http.MethodGet, "/admin/fed/pair/status", nil, &st, 5*time.Second); err == nil {
				if st.Consumed && st.PairedHost != nil {
					fmt.Printf("配对成功: @%s (node=%s, label=%q)\n",
						st.PairedHost.Handle, shortFedNodeID(st.PairedHost.NodeID), st.PairedHost.HostLabel)
					return 0
				}
				if !st.Active {
					fmt.Fprintln(os.Stderr, "配对会话已结束或被取消。")
					return 1
				}
			}
			time.Sleep(1 * time.Second)
		}
		fmt.Fprintln(os.Stderr, "等待对端配对超时。")
		return 1

	case "accept":
		useStdin := false
		handle := ""
		uriArg := ""
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--stdin":
				useStdin = true
			case "--handle":
				if i+1 >= len(args) {
					fmt.Fprintln(os.Stderr, "--handle 缺少参数值")
					return 2
				}
				handle = strings.TrimSpace(args[i+1])
				i++
			default:
				if strings.HasPrefix(args[i], "-") {
					fmt.Fprintf(os.Stderr, "未知参数: %s\n", args[i])
					return 2
				}
				if uriArg == "" {
					uriArg = strings.TrimSpace(args[i])
				} else {
					fmt.Fprintf(os.Stderr, "多余位置参数: %s\n", args[i])
					return 2
				}
			}
		}
		if uriArg != "" && !useStdin {
			fmt.Fprintln(os.Stderr, "[安全提示] 检测到通过命令行参数传入配对口令，可能留在 shell 历史中；下次建议使用 `iflyterm host accept --stdin`。")
		}
		if useStdin || uriArg == "" {
			if !useStdin {
				fmt.Fprint(os.Stderr, "请粘贴对端配对链接 (iflyterm://fed-pair?...): ")
			}
			reader := bufio.NewReader(io.LimitReader(os.Stdin, 16*1024))
			line, err := reader.ReadString('\n')
			if err != nil && err != io.EOF {
				fmt.Fprintf(os.Stderr, "读取配对链接失败: %v\n", err)
				return 1
			}
			uriArg = strings.TrimSpace(line)
		}
		if uriArg == "" {
			fmt.Fprintln(os.Stderr, "配对链接为空。")
			return 2
		}
		var resp struct {
			OK   bool        `json:"ok"`
			Host *PairedHost `json:"host"`
		}
		if _, err := callRelayAdmin(http.MethodPost, "/admin/fed/pair/accept", map[string]any{
			"uri":    uriArg,
			"handle": handle,
		}, &resp, 30*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "主机配对失败: %s\n", RedactFedPairURI(err.Error()))
			return 1
		}
		if resp.Host != nil {
			fmt.Printf("配对成功: @%s (node=%s, label=%q)\n",
				resp.Host.Handle, shortFedNodeID(resp.Host.NodeID), resp.Host.HostLabel)
		} else {
			fmt.Println("配对成功。")
		}
		return 0

	case "alias", "rename":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "用法: iflyterm host alias <host> <new_handle>")
			return 2
		}
		var resp struct {
			OK   bool        `json:"ok"`
			Host *PairedHost `json:"host"`
		}
		if _, err := callRelayAdmin(http.MethodPost, "/admin/fed/hosts/alias", map[string]any{
			"host":       strings.TrimSpace(args[1]),
			"new_handle": strings.TrimSpace(args[2]),
		}, &resp, 10*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "修改主机别名失败: %v\n", err)
			return 1
		}
		if resp.Host != nil {
			fmt.Printf("ok handle=@%s node=%s\n", resp.Host.Handle, shortFedNodeID(resp.Host.NodeID))
		}
		return 0

	case "status":
		asJSON := false
		filterHost := ""
		for _, a := range args[1:] {
			if a == "--json" {
				asJSON = true
			} else if strings.HasPrefix(a, "-") {
				fmt.Fprintf(os.Stderr, "未知参数: %s\n", a)
				return 2
			} else if filterHost == "" {
				filterHost = strings.TrimPrefix(strings.TrimSpace(a), "@")
			}
		}
		var out struct {
			OK            bool                `json:"ok"`
			SelfNodeID    string              `json:"self_node_id"`
			SelfHostLabel string              `json:"self_host_label"`
			Lockdown      bool                `json:"lockdown"`
			LockdownAtMs  int64               `json:"lockdown_at_ms"`
			Hosts         []FedHostStatusView `json:"hosts"`
		}
		if _, err := callRelayAdmin(http.MethodGet, "/admin/fed/hosts", nil, &out, 10*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "查询主机状态失败: %v\n", err)
			return 1
		}
		if filterHost != "" {
			var filtered []FedHostStatusView
			low := strings.ToLower(filterHost)
			for _, h := range out.Hosts {
				if strings.EqualFold(h.Handle, filterHost) || strings.HasPrefix(strings.ToLower(h.NodeID), low) || strings.HasPrefix(strings.ToLower(h.HostFPShort), low) {
					filtered = append(filtered, h)
				}
			}
			if len(filtered) == 0 {
				fmt.Fprintf(os.Stderr, "未找到已配对主机: %s\n", filterHost)
				return 1
			}
			out.Hosts = filtered
		}
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(out)
			return 0
		}
		fmt.Printf("本机: %s (%s)  lockdown=%v\n", out.SelfHostLabel, shortFedNodeID(out.SelfNodeID), out.Lockdown)
		for _, h := range out.Hosts {
			lastSeen := "-"
			if h.LastSeenMs > 0 {
				lastSeen = time.UnixMilli(h.LastSeenMs).Format(time.RFC3339)
			}
			fmt.Printf("  @%-16s  reachable=%-12s  transport=%-7s  cooldown=%ds  last_seen=%s\n",
				h.Handle, h.Reachable, h.Transport, h.CircuitCooldownSec, lastSeen)
		}
		return 0

	case "revoke":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法: iflyterm host revoke <host>")
			return 2
		}
		var resp struct {
			OK   bool        `json:"ok"`
			Host *PairedHost `json:"host"`
		}
		if _, err := callRelayAdmin(http.MethodPost, "/admin/fed/hosts/revoke", map[string]any{
			"host": strings.TrimPrefix(strings.TrimSpace(args[1]), "@"),
		}, &resp, 10*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "吊销主机失败: %v\n", err)
			return 1
		}
		if resp.Host != nil {
			fmt.Printf("已吊销主机 @%s (node=%s)，已断开联邦连接并清理关联暴露授权。\n",
				resp.Host.Handle, shortFedNodeID(resp.Host.NodeID))
		}
		return 0

	case "lockdown":
		mode := "on"
		reason := ""
		for i := 1; i < len(args); i++ {
			a := strings.TrimSpace(args[i])
			switch strings.ToLower(a) {
			case "on", "off", "status":
				mode = strings.ToLower(a)
			case "--reason":
				if i+1 >= len(args) {
					fmt.Fprintln(os.Stderr, "--reason 缺少参数值")
					return 2
				}
				reason = strings.TrimSpace(args[i+1])
				i++
			default:
				fmt.Fprintf(os.Stderr, "未知参数: %s\n", a)
				return 2
			}
		}
		if mode == "status" {
			var out struct {
				OK     bool      `json:"ok"`
				Config FedConfig `json:"config"`
			}
			if _, err := callRelayAdmin(http.MethodGet, "/admin/fed/lockdown", nil, &out, 8*time.Second); err != nil {
				fmt.Fprintf(os.Stderr, "查询急停状态失败: %v\n", err)
				return 1
			}
			fmt.Printf("lockdown=%v  reason=%q\n", out.Config.Lockdown, out.Config.LockdownReason)
			return 0
		}
		enable := mode == "on"
		var out struct {
			OK     bool      `json:"ok"`
			Config FedConfig `json:"config"`
		}
		if _, err := callRelayAdmin(http.MethodPost, "/admin/fed/lockdown", map[string]any{
			"lockdown": enable,
			"reason":   reason,
		}, &out, 10*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "设置联邦急停状态失败: %v\n", err)
			return 1
		}
		if enable {
			fmt.Println("已开启跨主机联邦急停（Lockdown）：所有联邦连接已断开，在途跨机任务已终止。")
		} else {
			fmt.Println("已解除跨主机联邦急停（Lockdown）。")
		}
		return 0

	default:
		fmt.Fprintf(os.Stderr, "未知 host 子命令: %s\n", sub)
		printHostCLIUsage()
		return 2
	}
}

func runExposeCLI(args []string) int {
	if len(args) == 0 {
		printExposeCLIUsage()
		return 1
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	if sub == "-h" || sub == "--help" || sub == "help" {
		printExposeCLIUsage()
		return 0
	}
	for _, a := range args[1:] {
		if a == "-h" || a == "--help" {
			printExposeCLIUsage()
			return 0
		}
	}

	switch sub {
	case "list", "ls":
		asJSON := false
		for _, a := range args[1:] {
			if a == "--json" {
				asJSON = true
			} else {
				fmt.Fprintf(os.Stderr, "未知参数: %s\n", a)
				return 2
			}
		}
		var out struct {
			OK        bool               `json:"ok"`
			Exposures []FedExposureGrant `json:"exposures"`
		}
		if _, err := callRelayAdmin(http.MethodGet, "/admin/fed/exposures", nil, &out, 10*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "查询暴露策略失败: %v\n", err)
			return 1
		}
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(out.Exposures)
			return 0
		}
		if len(out.Exposures) == 0 {
			fmt.Println("当前没有任何活跃的跨主机暴露会话（默认零暴露）。")
			return 0
		}
		for _, g := range out.Exposures {
			expStr := formatFedExposureExpiry(g.SessionLifetime, g.ExpiresAtMs)
			fmt.Printf("  grant=%s  session=%s  tier=%s  cli=%s  expires=%s\n",
				g.GrantID, g.SessionKey, g.Tier, g.CLIProvider, expStr)
		}
		return 0

	case "set":
		selector := ""
		tier := ""
		ttlStr := "2h"
		sessionLifetime := false
		hostsCSV := ""
		rootsCSV := ""
		unsafeSoftCLI := false
		for i := 1; i < len(args); i++ {
			a := args[i]
			switch a {
			case "--tier":
				if i+1 >= len(args) {
					fmt.Fprintln(os.Stderr, "--tier 缺少参数值 (read_only|controlled_task)")
					return 2
				}
				tier = strings.ToLower(strings.TrimSpace(args[i+1]))
				i++
			case "--ttl":
				if i+1 >= len(args) {
					fmt.Fprintln(os.Stderr, "--ttl 缺少参数值")
					return 2
				}
				ttlStr = strings.TrimSpace(args[i+1])
				i++
			case "--session-lifetime":
				sessionLifetime = true
			case "--hosts":
				if i+1 >= len(args) {
					fmt.Fprintln(os.Stderr, "--hosts 缺少参数值")
					return 2
				}
				hostsCSV = strings.TrimSpace(args[i+1])
				i++
			case "--roots":
				if i+1 >= len(args) {
					fmt.Fprintln(os.Stderr, "--roots 缺少参数值")
					return 2
				}
				rootsCSV = strings.TrimSpace(args[i+1])
				i++
			case "--unsafe-soft-cli":
				unsafeSoftCLI = true
			default:
				if strings.HasPrefix(a, "-") {
					fmt.Fprintf(os.Stderr, "未知参数: %s\n", a)
					return 2
				}
				if selector == "" {
					selector = strings.TrimSpace(a)
				} else {
					fmt.Fprintf(os.Stderr, "多余位置参数: %s\n", a)
					return 2
				}
			}
		}
		if tier == "" {
			fmt.Fprintln(os.Stderr, "必须显式指定 --tier read_only 或 --tier controlled_task")
			return 2
		}
		var sessionKey string
		if selector == "" {
			if pid := parseEnvWTPID(); pid > 0 {
				sessionKey = fmt.Sprintf("pid:%d", pid)
			} else if cid := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID")); isValidConvID(cid) {
				sessionKey = "conv:" + cid
			} else {
				fmt.Fprintln(os.Stderr, "未检测到当前会话标识（IFLYTERM_WT_PID），请显式指定 <pid|alias|short>。")
				return 2
			}
		} else {
			sessionKey = formatSessionRefForWire(selector)
		}

		grant := FedExposureGrant{
			SessionKey:      sessionKey,
			Tier:            tier,
			SessionLifetime: sessionLifetime,
			UnsafeSoftCLI:   unsafeSoftCLI,
		}
		if !sessionLifetime {
			sec, err := parseFedTTLSeconds(ttlStr)
			if err != nil || sec <= 0 {
				fmt.Fprintf(os.Stderr, "无效的 --ttl 参数: %s\n", ttlStr)
				return 2
			}
			grant.ExpiresAtMs = time.Now().Add(time.Duration(sec) * time.Second).UnixMilli()
		}
		if hostsCSV != "" {
			var hostsResp struct {
				Paired []*PairedHost `json:"paired"`
			}
			if _, err := callRelayAdmin(http.MethodGet, "/admin/fed/hosts", nil, &hostsResp, 8*time.Second); err != nil {
				fmt.Fprintf(os.Stderr, "解析 --hosts 失败: %v\n", err)
				return 1
			}
			for _, rawH := range strings.Split(hostsCSV, ",") {
				tok := strings.TrimPrefix(strings.TrimSpace(rawH), "@")
				if tok == "" {
					continue
				}
				matchedFP := ""
				for _, h := range hostsResp.Paired {
					if h == nil || h.Revoked {
						continue
					}
					if strings.EqualFold(h.Handle, tok) || strings.HasPrefix(strings.ToLower(h.NodeID), strings.ToLower(tok)) || strings.EqualFold(h.HostFP, tok) {
						matchedFP = h.HostFP
						break
					}
				}
				if matchedFP == "" {
					fmt.Fprintf(os.Stderr, "未找到已配对主机 %q\n", tok)
					return 1
				}
				grant.AllowedPrincipals = append(grant.AllowedPrincipals, "host:"+matchedFP)
			}
		}
		if rootsCSV != "" {
			for _, rawR := range strings.Split(rootsCSV, ",") {
				if p := strings.TrimSpace(rawR); p != "" {
					if abs, err := filepath.Abs(p); err == nil {
						grant.AllowedRoots = append(grant.AllowedRoots, abs)
					} else {
						grant.AllowedRoots = append(grant.AllowedRoots, p)
					}
				}
			}
		}

		var out struct {
			OK       bool              `json:"ok"`
			Exposure *FedExposureGrant `json:"exposure"`
		}
		if _, err := callRelayAdmin(http.MethodPost, "/admin/fed/exposures", grant, &out, 10*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "设置跨主机暴露策略失败: %v\n", err)
			return 1
		}
		if out.Exposure != nil {
			expDesc := formatFedExposureExpiry(out.Exposure.SessionLifetime, out.Exposure.ExpiresAtMs)
			fmt.Printf("ok grant=%s session=%s tier=%s expires=%s\n",
				out.Exposure.GrantID, out.Exposure.SessionKey, out.Exposure.Tier, expDesc)
		}
		return 0

	case "off", "revoke":
		revokeAll := false
		selector := ""
		for _, a := range args[1:] {
			switch a {
			case "--all":
				revokeAll = true
			default:
				if strings.HasPrefix(a, "-") {
					fmt.Fprintf(os.Stderr, "未知参数: %s\n", a)
					return 2
				}
				if selector == "" {
					selector = strings.TrimSpace(a)
				}
			}
		}
		if revokeAll {
			var out struct {
				OK      bool `json:"ok"`
				Removed int  `json:"removed"`
			}
			if _, err := callRelayAdmin(http.MethodDelete, "/admin/fed/exposures", nil, &out, 10*time.Second); err != nil {
				fmt.Fprintf(os.Stderr, "撤销全部暴露策略失败: %v\n", err)
				return 1
			}
			fmt.Printf("已撤销全部跨主机暴露策略（共 %d 条）。\n", out.Removed)
			return 0
		}
		if selector == "" {
			if pid := parseEnvWTPID(); pid > 0 {
				selector = fmt.Sprintf("pid:%d", pid)
			} else if cid := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID")); isValidConvID(cid) {
				selector = "conv:" + cid
			} else {
				fmt.Fprintln(os.Stderr, "用法: iflyterm expose off <pid|alias|short|grant_id|--all>")
				return 2
			}
		} else if !strings.HasPrefix(strings.ToLower(selector), "exp_") &&
			!strings.HasPrefix(strings.ToLower(selector), "conv:") &&
			!strings.HasPrefix(strings.ToLower(selector), "pid:") {
			selector = formatSessionRefForWire(selector)
		}
		var out struct {
			OK      bool `json:"ok"`
			Removed int  `json:"removed"`
		}
		if _, err := callRelayAdmin(http.MethodDelete, "/admin/fed/exposures/"+url.PathEscape(selector), nil, &out, 10*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "撤销暴露策略失败: %v\n", err)
			return 1
		}
		fmt.Printf("ok removed=%d\n", out.Removed)
		return 0

	default:
		fmt.Fprintf(os.Stderr, "未知 expose 子命令: %s\n", sub)
		printExposeCLIUsage()
		return 2
	}
}

func parseFedTTLSeconds(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("empty ttl")
	}
	if sec, err := strconv.Atoi(s); err == nil {
		return sec, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	return int(d.Seconds()), nil
}

func formatFedExposureExpiry(sessionLifetime bool, expiresAtMs int64) string {
	if sessionLifetime {
		if expiresAtMs > 0 {
			return fmt.Sprintf("session-lifetime (max until %s)", time.UnixMilli(expiresAtMs).Format(time.RFC3339))
		}
		return "session-lifetime"
	}
	if expiresAtMs > 0 {
		return time.UnixMilli(expiresAtMs).Format(time.RFC3339)
	}
	return "-"
}

func shortFedNodeID(nodeID string) string {
	s := strings.TrimSpace(nodeID)
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// --- Cross-Host Peer CLI Helpers (called from peer_cli.go) ---

type fedHostsAPIResp struct {
	OK            bool                `json:"ok"`
	SelfNodeID    string              `json:"self_node_id"`
	SelfHostLabel string              `json:"self_host_label"`
	Lockdown      bool                `json:"lockdown"`
	Hosts         []FedHostStatusView `json:"hosts"`
}

func fedHTTPDoJSON(method, endpoint, token string, body any, timeout time.Duration) (int, []byte, error) {
	if timeout <= 0 {
		timeout = peerSendHTTPTimeout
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
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
	cli := &http.Client{
		Timeout:   timeout,
		Transport: &http.Transport{Proxy: nil},
	}
	resp, err := cli.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("无法连接本机 iFlyTerm 守护服务: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	return resp.StatusCode, raw, nil
}

func fetchPairedFedHostsHTTP(baseURL, token string) (*fedHostsAPIResp, error) {
	code, raw, err := fedHTTPDoJSON(http.MethodGet, strings.TrimRight(baseURL, "/")+"/api/fed/hosts", token, nil, peerHTTPTimeout)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("查询已配对主机失败: HTTP %d: %s", code, strings.TrimSpace(string(raw)))
	}
	var out fedHostsAPIResp
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func matchPairedFedHostHTTP(baseURL, token, hostSel string) (*FedHostStatusView, bool) {
	resp, err := fetchPairedFedHostsHTTP(baseURL, token)
	if err != nil || resp == nil {
		return nil, false
	}
	tok := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(hostSel), "@"))
	if tok == "" {
		return nil, false
	}
	for i := range resp.Hosts {
		if strings.EqualFold(resp.Hosts[i].Handle, tok) {
			cp := resp.Hosts[i]
			return &cp, true
		}
	}
	if len(tok) >= 6 && len(tok) <= 8 && isHexLower(tok) {
		var matched []FedHostStatusView
		for _, h := range resp.Hosts {
			if strings.HasPrefix(strings.ToLower(h.NodeID), tok) {
				matched = append(matched, h)
			}
		}
		if len(matched) == 1 {
			cp := matched[0]
			return &cp, true
		}
	}
	return nil, false
}

func fetchRemoteFedSessionsHTTP(baseURL, token, hostHandle string) ([]FedExposedSessionSummary, string, error) {
	endpoint := strings.TrimRight(baseURL, "/") + "/api/fed/hosts/" + url.PathEscape(hostHandle) + "/sessions"
	code, raw, err := fedHTTPDoJSON(http.MethodGet, endpoint, token, nil, peerSendHTTPTimeout)
	if err != nil {
		return nil, "", err
	}
	var out struct {
		OK        bool                       `json:"ok"`
		Transport string                     `json:"transport"`
		Message   string                     `json:"message"`
		Sessions  []FedExposedSessionSummary `json:"sessions"`
	}
	_ = json.Unmarshal(raw, &out)
	if code != http.StatusOK {
		msg := out.Message
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		return nil, out.Transport, fmt.Errorf("查询远端主机 @%s 会话失败 (HTTP %d): %s", hostHandle, code, msg)
	}
	return out.Sessions, out.Transport, nil
}

func runPeerRemoteList(baseURL, token, hostHandle string, asJSON bool) int {
	sessions, tr, err := fetchRemoteFedSessionsHTTP(baseURL, token, hostHandle)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"host":      hostHandle,
			"transport": tr,
			"sessions":  sessions,
		})
		return 0
	}
	if len(sessions) == 0 {
		fmt.Printf("@%s (%s) 暂无对外暴露的会话。\n", hostHandle, tr)
		return 0
	}
	fmt.Printf("远端主机 @%s (transport=%s):\n", hostHandle, tr)
	for _, s := range sessions {
		name := s.SessionKey
		if s.Alias != "" {
			name = "@" + hostHandle + "/" + s.Alias
		} else if s.ShortCode != "" {
			name = "@" + hostHandle + "/#" + s.ShortCode
		}
		stateStr := "idle"
		if s.Busy {
			stateStr = "busy"
		}
		fmt.Printf("  %-24s  tier=%-15s  state=%-6s  ws=%-14s  title=%q\n",
			name, s.Tier, stateStr, s.WorkspaceName, s.Title)
	}
	return 0
}

func runPeerAllHostsList(baseURL, token string, asJSON bool) int {
	hostsResp, err := fetchPairedFedHostsHTTP(baseURL, token)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	type hostBundle struct {
		Host      FedHostStatusView          `json:"host"`
		Transport string                     `json:"transport,omitempty"`
		Sessions  []FedExposedSessionSummary `json:"sessions,omitempty"`
		Error     string                     `json:"error,omitempty"`
	}
	bundles := make([]hostBundle, 0, len(hostsResp.Hosts))
	for _, h := range hostsResp.Hosts {
		b := hostBundle{Host: h}
		if !hostsResp.Lockdown && h.Reachable != FedReachableCircuitOpen {
			if sess, tr, serr := fetchRemoteFedSessionsHTTP(baseURL, token, h.Handle); serr == nil {
				b.Sessions = sess
				b.Transport = tr
			} else {
				b.Error = serr.Error()
			}
		}
		bundles = append(bundles, b)
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"lockdown": hostsResp.Lockdown,
			"hosts":    bundles,
		})
		return 0
	}
	if len(bundles) == 0 {
		fmt.Println("暂无已配对主机。")
		return 0
	}
	for _, b := range bundles {
		fmt.Printf("[@%s] reachable=%s transport=%s\n", b.Host.Handle, b.Host.Reachable, b.Host.Transport)
		if b.Error != "" {
			fmt.Printf("  (拉取会话失败: %s)\n", b.Error)
			continue
		}
		if len(b.Sessions) == 0 {
			fmt.Println("  (无暴露会话)")
			continue
		}
		for _, s := range b.Sessions {
			ref := s.SessionKey
			if s.Alias != "" {
				ref = "@" + b.Host.Handle + "/" + s.Alias
			} else if s.ShortCode != "" {
				ref = "@" + b.Host.Handle + "/#" + s.ShortCode
			}
			stateStr := "idle"
			if s.Busy {
				stateStr = "busy"
			}
			fmt.Printf("  %-24s  tier=%-15s  state=%-6s  title=%q\n", ref, s.Tier, stateStr, s.Title)
		}
	}
	return 0
}

func runPeerRemoteStatus(baseURL, token, hostHandle, sessSel string, asJSON bool) int {
	sessions, tr, err := fetchRemoteFedSessionsHTTP(baseURL, token, hostHandle)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	normSel := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(sessSel), "@"), "#"))
	var found *FedExposedSessionSummary
	for i := range sessions {
		s := sessions[i]
		if strings.EqualFold(s.Alias, normSel) ||
			strings.EqualFold(s.ShortCode, normSel) ||
			strings.EqualFold(s.SessionKey, sessSel) ||
			strings.EqualFold(s.SessionKey, "pid:"+normSel) {
			cp := s
			found = &cp
			break
		}
	}
	if found == nil {
		fmt.Fprintf(os.Stderr, "远端主机 @%s 未找到匹配且已暴露的会话 %q。\n", hostHandle, sessSel)
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"host":      hostHandle,
			"transport": tr,
			"session":   found,
		})
		return 0
	}
	stateStr := "idle"
	if found.Busy {
		stateStr = "busy"
	}
	fmt.Printf("host=@%s  session=%s  alias=%s  short=#%s  tier=%s  state=%s  transport=%s  title=%q\n",
		hostHandle, found.SessionKey, found.Alias, found.ShortCode, found.Tier, stateStr, tr, found.Title)
	return 0
}

func runPeerCrossHostSend(baseURL, token, hostHandle, sessSel string, envWTPID uint32, envConvID, msg string, opts peerSendOptions) int {
	payload := map[string]any{
		"host":          hostHandle,
		"session":       sessSel,
		"text":          msg,
		"kind":          opts.Kind,
		"req_id":        opts.ReqID,
		"tier":          opts.Tier,
		"ttl_sec":       opts.TTLSec,
		"queue_if_busy": opts.QueueIfBusy,
		"source_wt_pid": envWTPID,
	}
	if envConvID != "" {
		payload["source_session"] = "conv:" + envConvID
	}
	code, raw, err := fedHTTPDoJSON(http.MethodPost, strings.TrimRight(baseURL, "/")+"/api/fed/send", token, payload, 25*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	var out struct {
		OK              bool   `json:"ok"`
		ReqID           string `json:"req_id"`
		State           string `json:"state"`
		Code            string `json:"code"`
		RuleID          string `json:"rule_id"`
		RunState        string `json:"run_state"`
		Transport       string `json:"transport"`
		Queued          bool   `json:"queued"`
		PrivacyDecision string `json:"privacy_decision"`
		Message         string `json:"message"`
	}
	_ = json.Unmarshal(raw, &out)
	if code < 200 || code >= 300 || !out.OK {
		if out.RuleID != "" {
			fmt.Fprintf(os.Stderr, "跨主机发送被拦截: code=%s rule_id=%s %s\n", out.Code, out.RuleID, out.Message)
		} else if out.Code != "" {
			fmt.Fprintf(os.Stderr, "跨主机发送失败 (HTTP %d): code=%s %s\n", code, out.Code, out.Message)
		} else {
			fmt.Fprintf(os.Stderr, "跨主机发送失败 (HTTP %d): %s\n", code, strings.TrimSpace(string(raw)))
		}
		return 1
	}
	fmt.Printf("ok target=@%s/%s req_id=%s state=%s transport=%s queued=%v privacy=%s\n",
		hostHandle, sessSel, out.ReqID, out.State, out.Transport, out.Queued, out.PrivacyDecision)
	return 0
}

func runPeerFedReqStatus(baseURL, token, reqID, remoteHost string, asJSON bool) int {
	if rc := runPeerFedReqStatusQuiet(baseURL, token, reqID, remoteHost, asJSON); rc == 0 {
		return 0
	}
	fmt.Fprintf(os.Stderr, "未找到跨主机协同请求: %s\n", strings.ToUpper(strings.TrimSpace(reqID)))
	return 1
}

func runPeerFedReqStatusQuiet(baseURL, token, reqID, remoteHost string, asJSON bool) int {
	endpoint := strings.TrimRight(baseURL, "/") + "/api/fed/reqs/" + url.PathEscape(strings.ToUpper(strings.TrimSpace(reqID)))
	if remoteHost != "" {
		endpoint += "?remote=" + url.QueryEscape(remoteHost)
	}
	code, raw, err := fedHTTPDoJSON(http.MethodGet, endpoint, token, nil, peerHTTPTimeout)
	if err != nil || code != http.StatusOK {
		return 1
	}
	var out struct {
		OK     bool          `json:"ok"`
		Source string        `json:"source"`
		Req    *FedReqRecord `json:"req"`
	}
	if json.Unmarshal(raw, &out) != nil || !out.OK || out.Req == nil {
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return 0
	}
	r := out.Req
	fmt.Printf("req_id=%s  state=%s  peer=@%s  target=%s  tier=%s  source=%s  updated_at=%s\n",
		r.ReqID, r.State, r.PeerHandle, r.TargetSession, r.Tier, out.Source, time.UnixMilli(r.UpdatedAtMs).Format(time.RFC3339))
	if r.ResultBody != "" {
		fmt.Printf("result:\n%s\n", r.ResultBody)
	}
	return 0
}

func runPeerFedReqClose(baseURL, token, reqID, remoteHost string) int {
	if rc := runPeerFedReqCloseQuiet(baseURL, token, reqID, remoteHost); rc == 0 {
		return 0
	}
	fmt.Fprintf(os.Stderr, "关闭跨主机请求 %s 失败。\n", strings.ToUpper(strings.TrimSpace(reqID)))
	return 1
}

func runPeerFedReqCloseQuiet(baseURL, token, reqID, remoteHost string) int {
	endpoint := strings.TrimRight(baseURL, "/") + "/api/fed/reqs/" + url.PathEscape(strings.ToUpper(strings.TrimSpace(reqID))) + "/cancel"
	if remoteHost != "" {
		endpoint += "?remote=" + url.QueryEscape(remoteHost)
	}
	code, raw, err := fedHTTPDoJSON(http.MethodPost, endpoint, token, map[string]any{}, peerHTTPTimeout)
	if err != nil || code != http.StatusOK {
		return 1
	}
	var out struct {
		OK  bool          `json:"ok"`
		Req *FedReqRecord `json:"req"`
	}
	if json.Unmarshal(raw, &out) != nil || !out.OK {
		return 1
	}
	fmt.Printf("ok req_id=%s state=CLOSED\n", strings.ToUpper(strings.TrimSpace(reqID)))
	return 0
}

func runPeerAuditSubcommand(baseURL, token string, args []string) int {
	tail := 50
	reqID := ""
	host := ""
	decision := ""
	asJSON := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--tail":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--tail 缺少参数值")
				return 2
			}
			v, err := strconv.Atoi(strings.TrimSpace(args[i+1]))
			if err != nil || v <= 0 {
				fmt.Fprintf(os.Stderr, "无效的 --tail 参数: %s\n", args[i+1])
				return 2
			}
			tail = v
			i++
		case "--req":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--req 缺少参数值")
				return 2
			}
			reqID = strings.TrimSpace(args[i+1])
			i++
		case "--host":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--host 缺少参数值")
				return 2
			}
			host = strings.TrimPrefix(strings.TrimSpace(args[i+1]), "@")
			i++
		case "--decision":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--decision 缺少参数值")
				return 2
			}
			decision = strings.ToUpper(strings.TrimSpace(args[i+1]))
			i++
		case "--json":
			asJSON = true
		default:
			fmt.Fprintf(os.Stderr, "未知参数: %s\n", args[i])
			return 2
		}
	}
	q := url.Values{}
	q.Set("tail", strconv.Itoa(tail))
	if reqID != "" {
		q.Set("req_id", reqID)
	}
	if host != "" {
		q.Set("host", host)
	}
	if decision != "" {
		q.Set("decision", decision)
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/fed/audit?" + q.Encode()
	code, raw, err := fedHTTPDoJSON(http.MethodGet, endpoint, token, nil, peerHTTPTimeout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	if code != http.StatusOK {
		fmt.Fprintf(os.Stderr, "查询联邦审计日志失败: HTTP %d: %s\n", code, strings.TrimSpace(string(raw)))
		return 1
	}
	var out struct {
		OK      bool            `json:"ok"`
		Entries []FedAuditEntry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		fmt.Fprintf(os.Stderr, "解析审计日志失败: %v\n", err)
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out.Entries)
		return 0
	}
	if len(out.Entries) == 0 {
		fmt.Println("暂无匹配的跨主机审计记录。")
		return 0
	}
	for _, e := range out.Entries {
		rules := "-"
		if len(e.RuleIDs) > 0 {
			rules = strings.Join(e.RuleIDs, ",")
		}
		fmt.Printf("%s  %-8s  %-8s  peer=@%-12s  req=%-14s  rules=%s  err=%s\n",
			time.UnixMilli(e.TS).Format(time.RFC3339), e.Direction, e.Decision, e.PeerHandle, e.ReqID, rules, e.ErrorCode)
	}
	return 0
}
