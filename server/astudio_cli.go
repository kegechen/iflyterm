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
	"strconv"
	"strings"
	"time"
)

func runAStudioCLI(args []string) int {
	if len(args) == 0 {
		printAStudioUsage()
		return 0
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "login":
		return runAStudioLoginCLI(args[1:])
	case "status":
		return runAStudioStatusCLI(args[1:])
	case "devices":
		return runAStudioDevicesCLI(args[1:])
	case "select":
		return runAStudioSelectCLI(args[1:])
	case "models":
		return runAStudioModelsCLI(args[1:])
	case "model":
		return runAStudioModelSetCLI(args[1:])
	case "new":
		return runAStudioNewCLI(args[1:])
	case "logout":
		return runAStudioLogoutCLI()
	case "help", "-h", "--help":
		printAStudioUsage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "未知 astudio 子命令: %s\n", args[0])
		printAStudioUsage()
		return 2
	}
}

func printAStudioUsage() {
	fmt.Print(`iFlyTerm AStudio 远程控制原生接入管理

用法:
  iflyterm astudio login [--url <远控链接或device_id>] [--bearer <JWT>]  微信扫码登录 Astron 账号并绑定桌面 AStudio
  iflyterm astudio status [--json]                                       查看当前 AStudio 登录与远控绑定状态
  iflyterm astudio devices [--json]                                      列出账号下的 AStudio 桌面设备
  iflyterm astudio select <device_id|远控链接>                           切换目标 AStudio 桌面设备
  iflyterm astudio models [--session <会话ID>] [--json]                  列出桌面端可用模型（含内置/自定义/本地/混合）
  iflyterm astudio model <模型ID或名称> [--session <会话ID>] [--effort <级别>] [--permission <模式>]
                                                                         切换指定会话（或新建默认）的模型/推理强度/权限
  iflyterm astudio new [--role <reviewer|engineer|architect|coordinator>] [--model <模型>] [--effort <级别>]
                       [--permission <approval-required|auto|full-access>] [--project <id或目录>] [--cwd <目录>] [--extra <额外约束>] [--json] "<首条任务>"
                                                                         创建带角色与指定模型的 AStudio 协同会话
  iflyterm astudio logout                                                退出 AStudio 账号并清除本地凭据
`)
}

func callLocalAStudioAPI(method, path string, bodyObj any) ([]byte, int, error) {
	webInfo, ok := discoverLocalWebInfo()
	if !ok {
		return nil, 0, fmt.Errorf("未检测到运行中的本机 iFlyTerm 守护服务，请先启动 Web 后台服务")
	}
	var bodyReader io.Reader
	if bodyObj != nil {
		raw, err := json.Marshal(bodyObj)
		if err != nil {
			return nil, 0, err
		}
		bodyReader = bytes.NewReader(raw)
	}
	endpoint := fmt.Sprintf("http://127.0.0.1:%d%s", webInfo.Port, path)
	req, err := http.NewRequest(method, endpoint, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	if webInfo.Token != "" {
		req.Header.Set("Authorization", "Bearer "+webInfo.Token)
	}
	if bodyObj != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
	client := &http.Client{
		Timeout: 35 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	return data, resp.StatusCode, nil
}

func resolveAStudioCLISessionSelector(sel string) (string, error) {
	sel = strings.TrimSpace(sel)
	if sel == "" {
		return "", nil
	}
	if strings.HasPrefix(strings.ToLower(sel), providerAStudio+":") || strings.HasPrefix(strings.ToLower(sel), "thread-") {
		return sel, nil
	}
	webInfo, ok := discoverLocalWebInfo()
	if !ok {
		return sel, nil
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", webInfo.Port)
	tabs, err := fetchPeerTabs(baseURL, webInfo.Token, true, 3*time.Second)
	if err != nil {
		return sel, nil
	}
	var astudioTabs []AgyTabSummary
	for _, t := range tabs {
		if t.Provider == providerAStudio || strings.HasPrefix(strings.ToLower(t.ConversationID), providerAStudio+":") {
			astudioTabs = append(astudioTabs, t)
		}
	}
	if len(astudioTabs) == 0 {
		return sel, nil
	}
	matched, _, merr := matchPeerTarget(astudioTabs, sel)
	if merr != nil || matched == nil {
		return "", fmt.Errorf("未找到匹配的 AStudio 会话 %q: %v", sel, merr)
	}
	return matched.ConversationID, nil
}

func runAStudioModelsCLI(args []string) int {
	asJSON := false
	sessionID := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			asJSON = true
		case "--session", "-s":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "缺少 --session 参数值")
				return 2
			}
			sessionID = args[i+1]
			i++
		default:
			if strings.HasPrefix(args[i], "-") {
				fmt.Fprintf(os.Stderr, "未知选项: %s\n", args[i])
				return 2
			}
		}
	}
	if sessionID != "" {
		resolved, err := resolveAStudioCLISessionSelector(sessionID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			return 1
		}
		sessionID = resolved
	}
	path := "/api/astudio/models"
	if strings.TrimSpace(sessionID) != "" {
		path += "?conversation_id=" + url.QueryEscape(strings.TrimSpace(sessionID))
	}
	data, code, err := callLocalAStudioAPI(http.MethodGet, path, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "查询 AStudio 模型失败: %v\n", err)
		return 1
	}
	if code < 200 || code >= 300 {
		fmt.Fprintf(os.Stderr, "查询 AStudio 模型失败 (HTTP %d): %s\n", code, strings.TrimSpace(string(data)))
		return 1
	}
	if asJSON {
		fmt.Println(string(data))
		return 0
	}
	var payload AStudioSettingsPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		fmt.Fprintf(os.Stderr, "解析响应失败: %v\n", err)
		return 1
	}
	fmt.Printf("当前模型: %s", payload.Settings.ModelID)
	if payload.Settings.ReasoningEffort != "" {
		fmt.Printf("  推理强度: %s", payload.Settings.ReasoningEffort)
	}
	if payload.Settings.PermissionMode != "" {
		fmt.Printf("  权限模式: %s", payload.Settings.PermissionMode)
	}
	fmt.Println()
	if len(payload.Models) == 0 {
		fmt.Println("未返回可用模型列表。")
		return 0
	}
	fmt.Println("\n可用模型：")
	for _, m := range payload.Models {
		mark := " "
		if m.ModelID == payload.Settings.ModelID {
			mark = "*"
		}
		state := ""
		if m.Disabled {
			state = " [不可用]"
		}
		group := m.Group
		if group == "" {
			group = "builtin"
		}
		efforts := ""
		if len(m.ReasoningEfforts) > 0 {
			efforts = " efforts=" + strings.Join(m.ReasoningEfforts, "/")
		}
		fmt.Printf("  %s %-28s  [%s] %s%s%s\n", mark, m.Name, group, m.ModelID, efforts, state)
	}
	return 0
}

func runAStudioModelSetCLI(args []string) int {
	var modelID, sessionID, effort, perm string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--session", "-s":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "缺少 --session 参数值")
				return 2
			}
			sessionID = args[i+1]
			i++
		case "--effort", "-e":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "缺少 --effort 参数值")
				return 2
			}
			effort = args[i+1]
			i++
		case "--permission", "-p":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "缺少 --permission 参数值")
				return 2
			}
			perm = args[i+1]
			i++
		default:
			if strings.HasPrefix(args[i], "-") {
				fmt.Fprintf(os.Stderr, "未知选项: %s\n", args[i])
				return 2
			}
			if modelID == "" {
				modelID = args[i]
			}
		}
	}
	if sessionID != "" {
		resolved, err := resolveAStudioCLISessionSelector(sessionID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			return 1
		}
		sessionID = resolved
	}
	if modelID == "" && effort == "" && perm == "" {
		fmt.Fprintln(os.Stderr, "用法: iflyterm astudio model <模型ID或名称> [--session <会话ID>] [--effort <级别>] [--permission <模式>]")
		return 2
	}
	req := map[string]any{
		"conversation_id":  sessionID,
		"model_id":         modelID,
		"reasoning_effort": effort,
		"permission_mode":  perm,
	}
	data, code, err := callLocalAStudioAPI(http.MethodPost, "/api/astudio/settings", req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "更新 AStudio 设置失败: %v\n", err)
		return 1
	}
	if code < 200 || code >= 300 {
		fmt.Fprintf(os.Stderr, "更新 AStudio 设置失败 (HTTP %d): %s\n", code, strings.TrimSpace(string(data)))
		return 1
	}
	var resp struct {
		OK       bool                   `json:"ok"`
		Settings AStudioSessionSettings `json:"settings"`
	}
	_ = json.Unmarshal(data, &resp)
	fmt.Printf("已更新 AStudio 设置: model=%s effort=%s permission=%s\n",
		resp.Settings.ModelID, resp.Settings.ReasoningEffort, resp.Settings.PermissionMode)
	return 0
}

func runAStudioNewCLI(args []string) int {
	var roleID, modelID, effort, perm, projectID, cwd, extraConstraints string
	var promptParts []string
	asJSON := false
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			promptParts = append(promptParts, args[i+1:]...)
			break
		}
		switch args[i] {
		case "--role", "-r":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "缺少 --role 参数值")
				return 2
			}
			roleID = args[i+1]
			i++
		case "--model", "-m":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "缺少 --model 参数值")
				return 2
			}
			modelID = args[i+1]
			i++
		case "--effort", "-e":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "缺少 --effort 参数值")
				return 2
			}
			effort = args[i+1]
			i++
		case "--permission", "-p":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "缺少 --permission 参数值")
				return 2
			}
			perm = args[i+1]
			i++
		case "--project":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "缺少 --project 参数值")
				return 2
			}
			projectID = args[i+1]
			i++
		case "--cwd", "-C":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "缺少 --cwd 参数值")
				return 2
			}
			cwd = args[i+1]
			i++
		case "--extra":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "缺少 --extra 参数值")
				return 2
			}
			extraConstraints = args[i+1]
			i++
		case "--json":
			asJSON = true
		default:
			if strings.HasPrefix(args[i], "-") && len(promptParts) == 0 {
				fmt.Fprintf(os.Stderr, "未知选项: %s（如任务文本以 - 开头请先使用 -- 分隔）\n", args[i])
				return 2
			}
			promptParts = append(promptParts, args[i])
		}
	}
	text := strings.TrimSpace(strings.Join(promptParts, " "))
	if text == "" {
		fmt.Fprintln(os.Stderr, "请提供首条任务描述，例如：iflyterm astudio new --role reviewer --model claude-sonnet \"请评审 D:\\src\\xxx 改动\"")
		return 2
	}
	if cwd == "" && projectID == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	}
	req := map[string]any{
		"text":              text,
		"project_id":        projectID,
		"cwd":               cwd,
		"model_id":          modelID,
		"reasoning_effort":  effort,
		"permission_mode":   perm,
		"role_id":           roleID,
		"extra_constraints": extraConstraints,
	}
	data, code, err := callLocalAStudioAPI(http.MethodPost, "/api/astudio/new", req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "创建 AStudio 会话失败: %v\n", err)
		return 1
	}
	if code < 200 || code >= 300 {
		fmt.Fprintf(os.Stderr, "创建 AStudio 会话失败 (HTTP %d): %s\n", code, strings.TrimSpace(string(data)))
		return 1
	}
	if asJSON {
		fmt.Println(string(data))
		return 0
	}
	var resp struct {
		ConversationID string              `json:"conversation_id"`
		ShortID        string              `json:"short_id"`
		WTPID          uint32              `json:"wt_pid"`
		ModelID        string              `json:"model_id"`
		Role           *SessionRoleSummary `json:"role"`
	}
	_ = json.Unmarshal(data, &resp)
	roleStr := ""
	if resp.Role != nil {
		roleStr = fmt.Sprintf(" role=[%s]", resp.Role.Badge)
	}
	modelStr := ""
	if resp.ModelID != "" {
		modelStr = fmt.Sprintf(" model=%s", resp.ModelID)
	}
	fmt.Printf("已创建 AStudio 会话: wt_pid=%d short=#%s conv=%s%s%s\n",
		resp.WTPID, resp.ShortID, resp.ConversationID, roleStr, modelStr)
	fmt.Printf("后续可用 `iflyterm peer send %s \"...\"` 继续向该角色发送评审或编码指令。\n", resp.ShortID)
	return 0
}

func runAStudioLoginCLI(args []string) int {
	var targetRaw string
	var directBearer string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--url", "--device", "-d":
			if i+1 < len(args) {
				targetRaw = args[i+1]
				i++
			}
		case "--bearer":
			if i+1 < len(args) {
				directBearer = args[i+1]
				i++
			}
		}
	}

	store := newAStudioAuthStore("")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	if strings.TrimSpace(targetRaw) != "" {
		id, _, err := store.SetTargetDevice(targetRaw, "")
		if err != nil {
			fmt.Fprintf(os.Stderr, "解析目标设备失败: %v\n", err)
			return 1
		}
		fmt.Printf("已记录目标 AStudio 设备: %s\n", id)
	}

	if strings.TrimSpace(directBearer) != "" {
		if err := store.SetDirectBearer(directBearer, targetRaw); err != nil {
			fmt.Fprintf(os.Stderr, "设置 Bearer 凭据失败: %v\n", err)
			return 1
		}
		if _, err := store.EnsureVisitorDeviceID(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "注册访客设备失败: %v\n", err)
			return 1
		}
		if devs, err := store.QueryDesktopDevices(ctx); err == nil {
			store.autoSelectTargetDevice(devs)
			printAStudioDevicesTable(devs, store.TargetDeviceID())
		}
		fmt.Println("AStudio 凭据已保存。请重启或刷新 iFlyTerm Web 守护进程以立即生效。")
		return 0
	}

	qr, err := store.CreateWechatQR(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "获取微信扫码登录二维码失败: %v\n", err)
		return 1
	}

	fmt.Println("请打开以下二维码链接并用微信扫码登录 Astron / AStudio 账号：")
	fmt.Printf("  %s\n\n", qr.ImageURL)
	fmt.Println("正在等待微信扫码确认（60 秒内有效）...")

	deadline := time.Now().Add(time.Duration(qr.ExpiresInMs) * time.Millisecond)
	var selectedAccountID string
	for selectedAccountID != "" || time.Now().Before(deadline) {
		res, err := store.PollWechatQR(ctx, qr.FD, selectedAccountID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "轮询登录状态失败: %v\n", err)
			return 1
		}
		switch res.Status {
		case "pending":
			time.Sleep(2 * time.Second)
		case "unbound":
			fmt.Fprintln(os.Stderr, "该微信尚未绑定 Astron / AStudio 账号，请先在 AStudio 客户端或网页端完成绑定。")
			return 1
		case "select_account":
			fmt.Println("检测到多个绑定的 Astron 账号，请选择序号：")
			for i, a := range res.Accounts {
				name := a.Username
				if name == "" {
					name = a.AccountID
				}
				fmt.Printf("  [%d] %s (%s)\n", i+1, name, a.AccountID)
			}
			fmt.Print("输入序号并回车: ")
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			idx, err := strconv.Atoi(strings.TrimSpace(line))
			if err != nil || idx < 1 || idx > len(res.Accounts) {
				fmt.Fprintln(os.Stderr, "无效序号")
				return 1
			}
			selectedAccountID = res.Accounts[idx-1].AccountID
		case "authenticated":
			fmt.Printf("登录成功！账号: %s (UID: %s)\n", res.Summary.DisplayName, res.Summary.UID)
			if len(res.Devices) > 0 {
				printAStudioDevicesTable(res.Devices, store.TargetDeviceID())
			}
			fmt.Printf("当前目标桌面设备: %s\n", store.TargetDeviceID())
			fmt.Println("若 iFlyTerm 后台服务正在运行，请刷新页面或重启 iFlyTerm Web 后台服务立即生效。")
			return 0
		}
	}
	fmt.Fprintln(os.Stderr, "微信扫码登录已超时，请重新执行 iflyterm astudio login。")
	return 1
}

func runAStudioStatusCLI(args []string) int {
	asJSON := false
	for _, a := range args {
		if a == "--json" {
			asJSON = true
		}
	}
	store := newAStudioAuthStore("")
	sum := store.BuildStatusSummary(false, false, 0, "", nil)
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(sum)
		return 0
	}
	if !sum.SignedIn {
		fmt.Println("AStudio 远控状态: 未登录")
		if sum.TargetDeviceID != "" {
			fmt.Printf("已记录目标设备: %s\n", sum.TargetDeviceID)
		}
		fmt.Println("可执行 `iflyterm astudio login --url <远控链接>` 或在 iFlyTerm Web 端完成扫码登录。")
		return 0
	}
	fmt.Printf("AStudio 远控状态: 已登录 (%s, UID=%s)\n", sum.DisplayName, sum.UID)
	fmt.Printf("访客设备 ID: %s\n", sum.VisitorDeviceID)
	fmt.Printf("目标桌面设备: %s (%s)\n", sum.TargetDeviceID, sum.TargetDeviceName)
	return 0
}

func runAStudioDevicesCLI(args []string) int {
	asJSON := false
	for _, a := range args {
		if a == "--json" {
			asJSON = true
		}
	}
	store := newAStudioAuthStore("")
	if !store.IsSignedIn() {
		fmt.Fprintln(os.Stderr, "尚未登录 AStudio，请先执行 `iflyterm astudio login`。")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	devs, err := store.QueryDesktopDevices(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "查询 AStudio 桌面设备失败: %v\n", err)
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(devs)
		return 0
	}
	printAStudioDevicesTable(devs, store.TargetDeviceID())
	return 0
}

func runAStudioSelectCLI(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "用法: iflyterm astudio select <device_id|远控链接>")
		return 2
	}
	if _, ok := discoverLocalWebInfo(); ok {
		data, code, err := callLocalAStudioAPI(http.MethodPost, "/api/astudio/select-device", map[string]any{
			"remote_url": args[0],
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "通过本机守护进程设置目标设备失败: %v\n", err)
			return 1
		}
		if code < 200 || code >= 300 {
			fmt.Fprintf(os.Stderr, "设置目标设备失败 (HTTP %d): %s\n", code, strings.TrimSpace(string(data)))
			return 1
		}
		var resp struct {
			TargetDeviceID string `json:"target_device_id"`
		}
		_ = json.Unmarshal(data, &resp)
		id := resp.TargetDeviceID
		if id == "" {
			id = args[0]
		}
		fmt.Printf("已将目标 AStudio 桌面设备切换为: %s\n", id)
		return 0
	}
	store := newAStudioAuthStore("")
	id, _, err := store.SetTargetDevice(args[0], "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "设置目标设备失败: %v\n", err)
		return 1
	}
	fmt.Printf("已将目标 AStudio 桌面设备切换为: %s\n", id)
	return 0
}

func runAStudioLogoutCLI() int {
	if _, ok := discoverLocalWebInfo(); ok {
		data, code, err := callLocalAStudioAPI(http.MethodPost, "/api/astudio/logout", nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "通过本机守护进程退出失败: %v\n", err)
			return 1
		}
		if code < 200 || code >= 300 {
			fmt.Fprintf(os.Stderr, "清除凭据失败 (HTTP %d): %s\n", code, strings.TrimSpace(string(data)))
			return 1
		}
		fmt.Println("已退出 AStudio 账号并清除本地凭据。")
		return 0
	}
	store := newAStudioAuthStore("")
	if err := store.Logout(); err != nil {
		fmt.Fprintf(os.Stderr, "清除凭据失败: %v\n", err)
		return 1
	}
	fmt.Println("已退出 AStudio 账号并清除本地凭据。")
	return 0
}

func printAStudioDevicesTable(devs []AStudioDesktopDevice, activeID string) {
	if len(devs) == 0 {
		fmt.Println("未发现任何 AStudio 桌面设备。")
		return
	}
	fmt.Println("可用 AStudio 桌面设备：")
	for _, d := range devs {
		mark := " "
		if d.DeviceID == activeID {
			mark = "*"
		}
		online := "离线"
		if d.Online {
			online = "在线"
		}
		remote := "未开启远控"
		if d.RemoteEnabled {
			remote = "已开启远控"
		}
		fmt.Printf("  %s %-44s  %-16s  [%s / %s]\n", mark, d.DeviceID, d.Name, online, remote)
	}
}
