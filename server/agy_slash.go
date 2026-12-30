package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// SlashArgOption describes one suggested argument or subcommand for a slash command
// (optionally chaining into next_args, e.g. /mcp -> restart -> <server-name>).
type SlashArgOption struct {
	Value       string           `json:"value"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description,omitempty"`
	NextArgs    []SlashArgOption `json:"next_args,omitempty"`
}

// SlashCommandItem represents a slash command or installed skill returned by /api/agy/commands.
type SlashCommandItem struct {
	Command        string           `json:"command"`
	Name           string           `json:"name"`
	Title          string           `json:"title,omitempty"`
	Description    string           `json:"description,omitempty"`
	Category       string           `json:"category"`         // "builtin" | "skill" | "command"
	Source         string           `json:"source,omitempty"` // "agy" | "claude" | "codex" | "pi" | "workspace" | "user" | "builtin"
	NeedsArgs      bool             `json:"needs_args,omitempty"`
	Confirm        bool             `json:"confirm,omitempty"`
	InteractiveTUI bool             `json:"interactive_tui,omitempty"`
	Args           []SlashArgOption `json:"args,omitempty"`
}

var slashNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$`)

type cachedSlashCatalog struct {
	items     []SlashCommandItem
	fetchedAt time.Time
}

type slashCatalogStore struct {
	mu      sync.RWMutex
	entries map[string]cachedSlashCatalog
}

func newSlashCatalogStore() *slashCatalogStore {
	return &slashCatalogStore{
		entries: make(map[string]cachedSlashCatalog),
	}
}

func normalizeSlashProvider(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case providerClaude:
		return providerClaude
	case providerCodex:
		return providerCodex
	case providerPi:
		return providerPi
	case providerAStudio:
		return providerAStudio
	default:
		return providerAgy
	}
}

func normalizeSafeLocalDir(raw string) string {
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, "//") {
		return ""
	}
	if runtime.GOOS == "windows" {
		if len(s) >= 2 && s[1] == ':' && strings.ContainsRune(s[2:], ':') {
			return ""
		}
		s = filepath.FromSlash(s)
	}
	cleaned := filepath.Clean(s)
	if strings.HasPrefix(cleaned, `\\`) || !filepath.IsAbs(cleaned) {
		return ""
	}
	fi, err := os.Stat(cleaned)
	if err != nil || !fi.IsDir() {
		return ""
	}
	return cleaned
}

func agyAppDataDir() string {
	if envDir := strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR")); envDir != "" {
		return filepath.FromSlash(envDir)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

func discoverMCPServerNames(provider string) []string {
	seen := make(map[string]bool)
	var names []string
	addName := func(raw string) {
		n := strings.TrimSpace(raw)
		if n == "" || len(names) >= 64 || !slashNameRe.MatchString(n) {
			return
		}
		key := strings.ToLower(n)
		if seen[key] {
			return
		}
		seen[key] = true
		names = append(names, n)
	}

	readMCPJSONKeys := func(path string) {
		raw, err := readSmallTextFile(path, 2*1024*1024)
		if err != nil {
			return
		}
		var doc struct {
			MCPServers map[string]json.RawMessage `json:"mcpServers"`
		}
		if json.Unmarshal([]byte(raw), &doc) == nil {
			for k := range doc.MCPServers {
				addName(k)
			}
		}
	}

	agyRoot := agyAppDataDir()
	home, _ := os.UserHomeDir()

	if provider == providerAgy || provider == "" {
		if agyRoot != "" {
			if entries, err := os.ReadDir(filepath.Join(agyRoot, "mcp")); err == nil {
				for _, de := range entries {
					if de.IsDir() && !strings.HasPrefix(de.Name(), ".") {
						addName(de.Name())
					}
				}
			}
			readMCPJSONKeys(filepath.Join(agyRoot, "mcp_config.json"))
		}
		if home != "" {
			readMCPJSONKeys(filepath.Join(home, ".gemini", "settings.json"))
		}
	}
	if provider == providerClaude && home != "" {
		readMCPJSONKeys(filepath.Join(home, ".claude.json"))
		readMCPJSONKeys(filepath.Join(home, ".claude", "settings.json"))
	}

	sort.Slice(names, func(i, j int) bool {
		return strings.ToLower(names[i]) < strings.ToLower(names[j])
	})
	return names
}

func cloneSlashArgs(src []SlashArgOption) []SlashArgOption {
	if len(src) == 0 {
		return nil
	}
	dst := make([]SlashArgOption, len(src))
	for i, opt := range src {
		dst[i] = opt
		if len(opt.NextArgs) > 0 {
			dst[i].NextArgs = cloneSlashArgs(opt.NextArgs)
		}
	}
	return dst
}

func cloneSlashCommands(src []SlashCommandItem) []SlashCommandItem {
	if len(src) == 0 {
		return []SlashCommandItem{}
	}
	dst := make([]SlashCommandItem, len(src))
	for i, item := range src {
		dst[i] = item
		if len(item.Args) > 0 {
			dst[i].Args = cloneSlashArgs(item.Args)
		}
	}
	return dst
}

func buildMCPArgs(serverNames []string) []SlashArgOption {
	serverOpts := make([]SlashArgOption, 0, len(serverNames))
	for _, s := range serverNames {
		serverOpts = append(serverOpts, SlashArgOption{
			Value:       s,
			Description: "MCP 服务",
		})
	}
	return []SlashArgOption{
		{Value: "status", Title: "查看状态", Description: "查看全部 MCP 服务连接与工具状态"},
		{Value: "list", Title: "列出服务", Description: "列出已配置的 MCP Server 列表"},
		{Value: "restart", Title: "重启服务", Description: "重启指定 MCP Server 进程", NextArgs: cloneSlashArgs(serverOpts)},
		{Value: "disable", Title: "禁用服务", Description: "临时禁用指定 MCP Server", NextArgs: cloneSlashArgs(serverOpts)},
		{Value: "enable", Title: "启用服务", Description: "重新启用指定 MCP Server", NextArgs: cloneSlashArgs(serverOpts)},
		{Value: "reconnect", Title: "重新连接", Description: "重连断开的 MCP Server", NextArgs: cloneSlashArgs(serverOpts)},
		{Value: "auth", Title: "重新授权", Description: "刷新 MCP Server 的 OAuth/凭证授权", NextArgs: cloneSlashArgs(serverOpts)},
	}
}

func builtinSlashCommandsForProvider(provider string) []SlashCommandItem {
	mcpArgs := buildMCPArgs(discoverMCPServerNames(provider))
	btwItem := SlashCommandItem{
		Command:     "/btw",
		Name:        "btw",
		Title:       "旁路提问",
		Description: "不打断主线，浮层快速旁路问答",
		Category:    "builtin",
		Source:      "app",
		NeedsArgs:   true,
	}
	switch provider {
	case providerClaude:
		return []SlashCommandItem{
			{Command: "/resume", Name: "resume", Title: "恢复 / 搜索历史会话", Description: "打开交互列表搜索并切换历史对话", Category: "builtin", Source: providerClaude, InteractiveTUI: true},
			btwItem,
			{Command: "/mcp", Name: "mcp", Title: "MCP 服务管理", Description: "查看、重启、启用或禁用 MCP Server", Category: "builtin", Source: providerClaude, NeedsArgs: true, InteractiveTUI: true, Args: mcpArgs},
			{Command: "/model", Name: "model", Title: "切换模型", Description: "交互选择或切换当前使用的模型", Category: "builtin", Source: providerClaude, NeedsArgs: true, InteractiveTUI: true, Args: []SlashArgOption{
				{Value: "sonnet", Title: "Sonnet", Description: "均衡速度与推理能力"},
				{Value: "opus", Title: "Opus", Description: "复杂任务高强度推理"},
				{Value: "haiku", Title: "Haiku", Description: "轻量快速响应"},
			}},
			{Command: "/plan", Name: "plan", Title: "规划模式", Description: "先制定分步计划再执行改动", Category: "builtin", Source: providerClaude, NeedsArgs: true},
			{Command: "/compact", Name: "compact", Title: "压缩上下文", Description: "总结当前会话以释放上下文窗口", Category: "builtin", Source: providerClaude},
			{Command: "/clear", Name: "clear", Title: "清空对话", Description: "清理当前上下文重新开始对话", Category: "builtin", Source: providerClaude, Confirm: true},
			{Command: "/config", Name: "config", Title: "配置与偏好", Description: "打开交互设置面板调整偏好项", Category: "builtin", Source: providerClaude, InteractiveTUI: true},
			{Command: "/permissions", Name: "permissions", Title: "权限管理", Description: "查看与调整工具调用审批权限规则", Category: "builtin", Source: providerClaude, InteractiveTUI: true},
			{Command: "/agents", Name: "agents", Title: "子代理管理", Description: "查看与切换自定义 Agent 及子代理", Category: "builtin", Source: providerClaude, InteractiveTUI: true},
			{Command: "/hooks", Name: "hooks", Title: "Hook 管理", Description: "查看或配置生命周期事件 Hook", Category: "builtin", Source: providerClaude, InteractiveTUI: true},
			{Command: "/theme", Name: "theme", Title: "切换终端主题", Description: "交互选择 CLI 终端配色主题", Category: "builtin", Source: providerClaude, InteractiveTUI: true},
			{Command: "/rewind", Name: "rewind", Title: "回退检查点", Description: "交互回退到先前的对话与代码检查点", Category: "builtin", Source: providerClaude, InteractiveTUI: true},
			{Command: "/context", Name: "context", Title: "上下文用量", Description: "查看当前会话 Token 与上下文分布", Category: "builtin", Source: providerClaude, InteractiveTUI: true},
			{Command: "/cost", Name: "cost", Title: "费用统计", Description: "查看本次会话的 Token 消耗与费用", Category: "builtin", Source: providerClaude, InteractiveTUI: true},
			{Command: "/review", Name: "review", Title: "代码评审", Description: "对当前改动或 PR 进行代码审查", Category: "builtin", Source: providerClaude, NeedsArgs: true},
			{Command: "/memory", Name: "memory", Title: "记忆管理", Description: "查看或编辑 CLAUDE.md 持久化记忆", Category: "builtin", Source: providerClaude, InteractiveTUI: true},
			{Command: "/status", Name: "status", Title: "会话状态", Description: "查看版本、模型、账号与连接状态", Category: "builtin", Source: providerClaude, InteractiveTUI: true},
			{Command: "/doctor", Name: "doctor", Title: "环境自检", Description: "检查 Claude Code 安装与配置健康状态", Category: "builtin", Source: providerClaude, InteractiveTUI: true},
			{Command: "/init", Name: "init", Title: "初始化项目指南", Description: "为当前仓库生成 CLAUDE.md 项目规范", Category: "builtin", Source: providerClaude},
			{Command: "/help", Name: "help", Title: "查看帮助", Description: "显示所有可用斜杠命令与快捷键", Category: "builtin", Source: providerClaude, InteractiveTUI: true},
			{Command: "/exit", Name: "exit", Title: "退出会话", Description: "退出当前终端里的 CLI 会话", Category: "builtin", Source: providerClaude, Confirm: true},
			{Command: "/rename", Name: "rename", Title: "自定义 / 更新标题", Description: "修改当前对话名称或按最新话题自动提炼", Category: "builtin", Source: "app"},
		}
	case providerCodex:
		return []SlashCommandItem{
			{Command: "/resume", Name: "resume", Title: "恢复 / 搜索历史会话", Description: "打开交互列表搜索并恢复历史会话", Category: "builtin", Source: providerCodex, InteractiveTUI: true},
			btwItem,
			{Command: "/new", Name: "new", Title: "新建对话", Description: "开启一个全新的空白会话", Category: "builtin", Source: providerCodex, Confirm: true},
			{Command: "/clear", Name: "clear", Title: "清空对话", Description: "清理当前上下文重新开始", Category: "builtin", Source: providerCodex, Confirm: true},
			{Command: "/compact", Name: "compact", Title: "压缩上下文", Description: "总结历史消息释放上下文窗口", Category: "builtin", Source: providerCodex},
			{Command: "/model", Name: "model", Title: "切换模型", Description: "交互切换推理模型与思考强度", Category: "builtin", Source: providerCodex, InteractiveTUI: true},
			{Command: "/approvals", Name: "approvals", Title: "审批模式", Description: "调整命令执行与文件写入审批策略", Category: "builtin", Source: providerCodex, NeedsArgs: true, InteractiveTUI: true, Args: []SlashArgOption{
				{Value: "suggest", Title: "建议模式", Description: "执行前询问确认"},
				{Value: "auto-edit", Title: "自动编辑", Description: "自动改文件，命令需确认"},
				{Value: "full-auto", Title: "全自动", Description: "沙箱内自动执行命令与修改"},
			}},
			{Command: "/permissions", Name: "permissions", Title: "权限与沙箱", Description: "查看或调整沙箱与审批策略", Category: "builtin", Source: providerCodex, InteractiveTUI: true},
			{Command: "/mcp", Name: "mcp", Title: "MCP 服务管理", Description: "查看或管理已配置的 MCP Server", Category: "builtin", Source: providerCodex, NeedsArgs: true, InteractiveTUI: true, Args: mcpArgs},
			{Command: "/diff", Name: "diff", Title: "查看 Git Diff", Description: "展示当前工作区未提交的改动差异", Category: "builtin", Source: providerCodex, InteractiveTUI: true},
			{Command: "/review", Name: "review", Title: "代码评审", Description: "审查当前分支或工作区改动", Category: "builtin", Source: providerCodex, NeedsArgs: true},
			{Command: "/status", Name: "status", Title: "会话状态", Description: "查看模型、上下文与工作目录状态", Category: "builtin", Source: providerCodex, InteractiveTUI: true},
			{Command: "/init", Name: "init", Title: "生成 AGENTS.md", Description: "为当前项目初始化 AGENTS.md 规范", Category: "builtin", Source: providerCodex},
			{Command: "/exit", Name: "exit", Title: "退出会话", Description: "退出当前终端里的 Codex 会话", Category: "builtin", Source: providerCodex, Confirm: true},
			{Command: "/rename", Name: "rename", Title: "自定义 / 更新标题", Description: "修改当前对话名称或按最新话题自动提炼", Category: "builtin", Source: "app"},
		}
	case providerPi:
		return []SlashCommandItem{
			{Command: "/resume", Name: "resume", Title: "恢复 / 搜索历史会话", Description: "打开交互列表搜索并切换历史会话", Category: "builtin", Source: providerPi, InteractiveTUI: true},
			btwItem,
			{Command: "/new", Name: "new", Title: "新建对话", Description: "开启全新空白会话", Category: "builtin", Source: providerPi, Confirm: true},
			{Command: "/compact", Name: "compact", Title: "压缩上下文", Description: "压缩当前上下文历史", Category: "builtin", Source: providerPi},
			{Command: "/model", Name: "model", Title: "切换模型", Description: "交互查看或切换当前模型", Category: "builtin", Source: providerPi, InteractiveTUI: true},
			{Command: "/settings", Name: "settings", Title: "配置偏好", Description: "打开交互设置面板调整选项", Category: "builtin", Source: providerPi, InteractiveTUI: true},
			{Command: "/session", Name: "session", Title: "会话信息", Description: "查看当前会话路径与统计信息", Category: "builtin", Source: providerPi, InteractiveTUI: true},
			{Command: "/tree", Name: "tree", Title: "会话分支树", Description: "交互浏览并切换会话分支树", Category: "builtin", Source: providerPi, InteractiveTUI: true},
			{Command: "/fork", Name: "fork", Title: "分叉会话", Description: "交互选择节点分叉出新会话", Category: "builtin", Source: providerPi, InteractiveTUI: true},
			{Command: "/reload", Name: "reload", Title: "重载配置与扩展", Description: "重新加载本地 Skill、扩展与主题", Category: "builtin", Source: providerPi},
			{Command: "/hotkeys", Name: "hotkeys", Title: "查看快捷键", Description: "显示终端内置快捷键列表", Category: "builtin", Source: providerPi, InteractiveTUI: true},
			{Command: "/exit", Name: "exit", Title: "退出会话", Description: "退出当前终端里的 Pi 会话", Category: "builtin", Source: providerPi, Confirm: true},
			{Command: "/rename", Name: "rename", Title: "自定义 / 更新标题", Description: "修改当前对话名称或按最新话题自动提炼", Category: "builtin", Source: "app"},
		}
	case providerAStudio:
		return []SlashCommandItem{
			btwItem,
			{Command: "/rename", Name: "rename", Title: "自定义 / 更新标题", Description: "修改当前对话名称或按最新话题自动提炼", Category: "builtin", Source: "app"},
		}
	default: // agy
		return []SlashCommandItem{
			{Command: "/resume", Name: "resume", Title: "恢复 / 搜索历史会话", Description: "打开终端交互会话选择器，支持搜索、分组与切换", Category: "builtin", Source: providerAgy, InteractiveTUI: true},
			btwItem,
			{Command: "/mcp", Name: "mcp", Title: "MCP 服务管理", Description: "查看、重启、启用或禁用 MCP Server", Category: "builtin", Source: providerAgy, NeedsArgs: true, InteractiveTUI: true, Args: mcpArgs},
			{Command: "/model", Name: "model", Title: "切换模型", Description: "打开交互列表切换当前对话使用的模型与思考强度", Category: "builtin", Source: providerAgy, InteractiveTUI: true},
			{Command: "/plan", Name: "plan", Title: "规划模式", Description: "复杂任务先做分步方案设计再执行", Category: "builtin", Source: providerAgy, NeedsArgs: true},
			{Command: "/boost", Name: "boost", Title: "深度模式", Description: "深度思考、多视角分析与严格验证", Category: "builtin", Source: providerAgy, NeedsArgs: true},
			{Command: "/grill-me", Name: "grill-me", Title: "需求澄清", Description: "通过交互式追问对齐关键设计决策", Category: "builtin", Source: providerAgy, NeedsArgs: true},
			{Command: "/goal", Name: "goal", Title: "长程目标模式", Description: "持续推进直至目标彻底完成", Category: "builtin", Source: providerAgy, NeedsArgs: true},
			{Command: "/compact", Name: "compact", Title: "压缩上下文", Description: "总结历史上下文以释放窗口空间", Category: "builtin", Source: providerAgy},
			{Command: "/new", Name: "new", Title: "新建对话", Description: "在当前终端开启全新空白对话", Category: "builtin", Source: providerAgy, Confirm: true},
			{Command: "/clear", Name: "clear", Title: "清空对话", Description: "清理当前会话上下文重新开始", Category: "builtin", Source: providerAgy, Confirm: true},
			{Command: "/config", Name: "config", Title: "交互配置面板", Description: "打开全屏配置面板修改 settings.json 偏好项", Category: "builtin", Source: providerAgy, InteractiveTUI: true},
			{Command: "/settings", Name: "settings", Title: "打开设置面板", Description: "同 /config，交互调整 CLI 偏好、权限与界面", Category: "builtin", Source: providerAgy, InteractiveTUI: true},
			{Command: "/permissions", Name: "permissions", Title: "权限与沙箱管理", Description: "交互配置工具调用权限、审批边界与沙箱规则", Category: "builtin", Source: providerAgy, InteractiveTUI: true},
			{Command: "/agents", Name: "agents", Title: "Agent 管理面板", Description: "切换自定义 Agent 或查看后台子代理", Category: "builtin", Source: providerAgy, InteractiveTUI: true},
			{Command: "/skills", Name: "skills", Title: "查看已加载 Skill", Description: "打开列表查看与检索当前工作区可用 Skill", Category: "builtin", Source: providerAgy, InteractiveTUI: true},
			{Command: "/hooks", Name: "hooks", Title: "Hook 钩子管理", Description: "查看与配置工具执行生命周期 Hook", Category: "builtin", Source: providerAgy, InteractiveTUI: true},
			{Command: "/plugin", Name: "plugin", Title: "插件管理", Description: "安装、启用、禁用或查看已装插件", Category: "builtin", Source: providerAgy, NeedsArgs: true, InteractiveTUI: true, Args: []SlashArgOption{
				{Value: "list", Title: "列出插件", Description: "查看已安装的插件清单"},
				{Value: "install", Title: "安装插件", Description: "安装指定插件"},
				{Value: "uninstall", Title: "卸载插件", Description: "卸载指定插件"},
				{Value: "enable", Title: "启用插件", Description: "启用指定插件"},
				{Value: "disable", Title: "禁用插件", Description: "禁用指定插件"},
			}},
			{Command: "/theme", Name: "theme", Title: "切换终端主题", Description: "交互选择 CLI 终端配色主题", Category: "builtin", Source: providerAgy, InteractiveTUI: true, Args: []SlashArgOption{
				{Value: "system", Title: "跟随系统", Description: "自动适配系统明暗主题"},
				{Value: "light", Title: "浅色主题", Description: "切换为浅色配色"},
				{Value: "dark", Title: "深色主题", Description: "切换为深色配色"},
			}},
			{Command: "/usage", Name: "usage", Title: "用量与额度统计", Description: "查看当前账号配额、5 小时/周用量汇总", Category: "builtin", Source: providerAgy, InteractiveTUI: true},
			{Command: "/credits", Name: "credits", Title: "AI 积分余额", Description: "查看剩余 AI Credits 及充值入口", Category: "builtin", Source: providerAgy, InteractiveTUI: true},
			{Command: "/statusline", Name: "statusline", Title: "状态栏配置", Description: "交互开关或定制终端底部状态栏元素", Category: "builtin", Source: providerAgy, InteractiveTUI: true},
			{Command: "/title", Name: "title", Title: "终端标题配置", Description: "配置动态窗口标题或自定义标题脚本", Category: "builtin", Source: providerAgy, InteractiveTUI: true},
			{Command: "/schedule", Name: "schedule", Title: "定时与周期任务", Description: "设置一次性定时器或周期巡检计划", Category: "builtin", Source: providerAgy, NeedsArgs: true, Args: []SlashArgOption{
				{Value: "list", Title: "查看任务", Description: "列出当前已激活的定时任务"},
				{Value: "in", Title: "倒计时提醒", Description: "设置一次性延时触发任务", NextArgs: []SlashArgOption{
					{Value: "5m", Title: "5 分钟后", Description: "5 分钟后触发一次"},
					{Value: "10m", Title: "10 分钟后", Description: "10 分钟后触发一次"},
					{Value: "30m", Title: "30 分钟后", Description: "30 分钟后触发一次"},
					{Value: "1h", Title: "1 小时后", Description: "1 小时后触发一次"},
				}},
				{Value: "every", Title: "周期巡检", Description: "按固定周期循环触发任务", NextArgs: []SlashArgOption{
					{Value: "10m", Title: "每 10 分钟", Description: "每隔 10 分钟执行一次"},
					{Value: "30m", Title: "每 30 分钟", Description: "每隔 30 分钟执行一次"},
					{Value: "1h", Title: "每 1 小时", Description: "每隔 1 小时执行一次"},
				}},
			}},
			{Command: "/browser", Name: "browser", Title: "浏览器模式", Description: "搜索网页或自动化交互 Web 应用", Category: "builtin", Source: providerAgy, NeedsArgs: true},
			{Command: "/teamwork", Name: "teamwork", Title: "团队多代理模式", Description: "大型任务拆分给多个自治代理协同完成", Category: "builtin", Source: providerAgy, NeedsArgs: true},
			{Command: "/swarm", Name: "swarm", Title: "蜂群协作", Description: "启动共享消息板多 Worker 并行协作", Category: "builtin", Source: providerAgy, NeedsArgs: true, Args: []SlashArgOption{
				{Value: "status", Title: "查看蜂群状态", Description: "查看全部 Worker 状态与模型"},
				{Value: "models", Title: "列出可用模型", Description: "查看可选 Worker 模型列表"},
				{Value: "add", Title: "新增 Worker", Description: "创建新的协作 Worker"},
				{Value: "kill", Title: "终止 Worker", Description: "结束指定 Worker 并清理工作区"},
			}},
			{Command: "/learn", Name: "learn", Title: "沉淀规则经验", Description: "把刚解决的偏好或规则持久化到记忆中", Category: "builtin", Source: providerAgy, NeedsArgs: true},
			{Command: "/help", Name: "help", Title: "帮助与快捷键", Description: "显示全部可用斜杠命令与快捷键列表", Category: "builtin", Source: providerAgy, InteractiveTUI: true},
			{Command: "/exit", Name: "exit", Title: "退出会话", Description: "退出当前终端里的 CLI 会话", Category: "builtin", Source: providerAgy, Confirm: true},
			{Command: "/rename", Name: "rename", Title: "自定义 / 更新标题", Description: "修改当前对话名称，或按最新话题自动更新", Category: "builtin", Source: "app"},
		}
	}
}

func defaultArgsForSkill(slug string) []SlashArgOption {
	switch strings.ToLower(slug) {
	case "rbuild":
		return []SlashArgOption{
			{Value: "status", Title: "查看构建机状态", Description: "查询远端构建机队列与磁盘占用"},
			{Value: "android", Title: "构建 Android", Description: "远端构建 Android APK/AAB"},
			{Value: "linux", Title: "构建 Linux", Description: "远端构建 Linux 安装包"},
			{Value: "test", Title: "运行测试", Description: "远端执行单元测试或静态分析"},
			{Value: "cancel", Title: "取消构建", Description: "取消当前排队或运行中的构建"},
			{Value: "clean", Title: "清理缓存", Description: "回收远端构建缓存空间"},
		}
	case "winbuild":
		return []SlashArgOption{
			{Value: "status", Title: "查看状态", Description: "查询远端 Windows 构建机在线状态"},
			{Value: "go", Title: "Go 构建与测试", Description: "通过远端构建机执行 Go 命令", NextArgs: []SlashArgOption{
				{Value: "test ./...", Title: "运行测试", Description: "执行当前模块 Go 单元测试"},
				{Value: "vet ./...", Title: "静态检查", Description: "执行 go vet 静态代码检查"},
				{Value: "build ./...", Title: "编译工程", Description: "编译当前 Go 工程"},
			}},
			{Value: "clean", Title: "清理缓存", Description: "清理远端 Windows 构建缓存"},
		}
	case "create-pr":
		return []SlashArgOption{
			{Value: "create", Title: "创建 PR", Description: "自动总结标题与描述并提交 Pull Request"},
			{Value: "list", Title: "列出 PR", Description: "查看当前仓库待处理 PR 列表"},
			{Value: "review", Title: "评审 PR", Description: "查看 diff 并给出审查意见"},
			{Value: "merge", Title: "合并 PR", Description: "合并已通过评审的 Pull Request"},
		}
	case "theme":
		return []SlashArgOption{
			{Value: "system", Title: "跟随系统", Description: "自动适配系统明暗主题"},
			{Value: "light", Title: "浅色主题", Description: "切换为浅色配色"},
			{Value: "dark", Title: "深色主题", Description: "切换为深色配色"},
		}
	default:
		return nil
	}
}

type parsedFrontmatter struct {
	name          string
	description   string
	slashDisabled bool
}

func parseSkillFrontmatter(raw string) parsedFrontmatter {
	var out parsedFrontmatter
	s := strings.TrimPrefix(raw, "\xef\xbb\xbf")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")

	start := -1
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		if t == "---" {
			start = i + 1
		}
		break
	}
	if start < 0 {
		// No YAML frontmatter: extract first non-heading summary line if available.
		for _, ln := range lines {
			t := strings.TrimSpace(ln)
			if t == "" || strings.HasPrefix(t, "#") {
				continue
			}
			out.description = cleanSingleLineDesc(t)
			break
		}
		return out
	}

	end := len(lines)
	for i := start; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "---" || t == "..." {
			end = i
			break
		}
	}
	fmLines := lines[start:end]

	for i := 0; i < len(fmLines); i++ {
		line := fmLines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// Skip indented continuation lines handled by block parser.
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(trimmed[:colon]))
		val := strings.TrimSpace(trimmed[colon+1:])

		if val == ">" || val == ">-" || val == "|" || val == "|-" || val == "" {
			var blockParts []string
			for j := i + 1; j < len(fmLines); j++ {
				next := fmLines[j]
				if strings.TrimSpace(next) == "" {
					continue
				}
				if strings.HasPrefix(next, " ") || strings.HasPrefix(next, "\t") {
					blockParts = append(blockParts, strings.TrimSpace(next))
					i = j
				} else {
					break
				}
			}
			if len(blockParts) > 0 {
				val = strings.Join(blockParts, " ")
			}
		} else {
			val = unquoteYAMLScalar(val)
		}

		switch key {
		case "name":
			out.name = strings.TrimSpace(val)
		case "description":
			out.description = cleanSingleLineDesc(val)
		case "disable-slash-command":
			if strings.EqualFold(strings.TrimSpace(val), "true") {
				out.slashDisabled = true
			}
		case "user-invocable":
			if strings.EqualFold(strings.TrimSpace(val), "false") {
				out.slashDisabled = true
			}
		}
	}
	return out
}

func unquoteYAMLScalar(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 {
		if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
			return strings.TrimSpace(v[1 : len(v)-1])
		}
	}
	return v
}

func cleanSingleLineDesc(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	s = strings.Join(strings.Fields(s), " ")
	return truncateRunes(s, 110)
}

func readSmallTextFile(path string, maxBytes int64) (string, error) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return "", os.ErrNotExist
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return "", err
	}
	return string(buf), nil
}

func scanSkillsDir(dir, source string) []SlashCommandItem {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	const maxEntries = 128
	const maxScan = 512
	var out []SlashCommandItem
	count := 0
	for idx, de := range entries {
		if count >= maxEntries || idx >= maxScan {
			break
		}
		name := strings.TrimSpace(de.Name())
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		skillFile := filepath.Join(dir, name, "SKILL.md")
		raw, err := readSmallTextFile(skillFile, 32*1024)
		if err != nil {
			continue
		}
		count++
		fm := parseSkillFrontmatter(raw)
		if fm.slashDisabled {
			continue
		}
		slug := fm.name
		if slug == "" {
			slug = name
		}
		slug = strings.TrimPrefix(strings.TrimSpace(slug), "/")
		if !slashNameRe.MatchString(slug) {
			continue
		}
		out = append(out, SlashCommandItem{
			Command:     "/" + slug,
			Name:        slug,
			Description: fm.description,
			Category:    "skill",
			Source:      source,
			NeedsArgs:   true,
			Args:        defaultArgsForSkill(slug),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func scanCommandsDir(dir, source string) []SlashCommandItem {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	const maxEntries = 128
	const maxScan = 512
	var out []SlashCommandItem
	count := 0
	for idx, de := range entries {
		if count >= maxEntries || idx >= maxScan {
			break
		}
		if de.IsDir() {
			continue
		}
		fname := de.Name()
		if !strings.HasSuffix(strings.ToLower(fname), ".md") || strings.HasPrefix(fname, ".") {
			continue
		}
		raw, err := readSmallTextFile(filepath.Join(dir, fname), 32*1024)
		if err != nil {
			continue
		}
		count++
		fm := parseSkillFrontmatter(raw)
		if fm.slashDisabled {
			continue
		}
		slug := fm.name
		if slug == "" {
			slug = strings.TrimSuffix(fname, filepath.Ext(fname))
		}
		slug = strings.TrimPrefix(strings.TrimSpace(slug), "/")
		if !slashNameRe.MatchString(slug) {
			continue
		}
		out = append(out, SlashCommandItem{
			Command:     "/" + slug,
			Name:        slug,
			Description: fm.description,
			Category:    "command",
			Source:      source,
			NeedsArgs:   true,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func (s *slashCatalogStore) list(provider, cwd string, forceRefresh bool) []SlashCommandItem {
	prov := normalizeSlashProvider(provider)
	cleanCwd := normalizeSafeLocalDir(cwd)
	cacheKey := prov + "\x00" + cleanCwd

	if !forceRefresh {
		s.mu.RLock()
		if c, ok := s.entries[cacheKey]; ok && time.Since(c.fetchedAt) < 30*time.Second {
			cp := cloneSlashCommands(c.items)
			s.mu.RUnlock()
			return cp
		}
		s.mu.RUnlock()
	}

	items := buildSlashCatalog(prov, cleanCwd)

	s.mu.Lock()
	if len(s.entries) > 32 {
		s.entries = make(map[string]cachedSlashCatalog)
	}
	s.entries[cacheKey] = cachedSlashCatalog{
		items:     items,
		fetchedAt: time.Now(),
	}
	s.mu.Unlock()

	return cloneSlashCommands(items)
}

func buildSlashCatalog(provider, cleanCwd string) []SlashCommandItem {
	seen := make(map[string]bool)
	var out []SlashCommandItem
	addAll := func(list []SlashCommandItem) {
		for _, item := range list {
			key := strings.ToLower(item.Name)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, item)
		}
	}

	// 1. Built-in agent slash commands (highest priority).
	addAll(builtinSlashCommandsForProvider(provider))

	// 2. Workspace-local skills & custom slash commands (when cwd is a valid local directory).
	if cleanCwd != "" {
		addAll(scanSkillsDir(filepath.Join(cleanCwd, ".agents", "skills"), "workspace"))
		addAll(scanSkillsDir(filepath.Join(cleanCwd, ".claude", "skills"), "workspace"))
		addAll(scanCommandsDir(filepath.Join(cleanCwd, ".claude", "commands"), "workspace"))
		addAll(scanSkillsDir(filepath.Join(cleanCwd, ".codex", "skills"), "workspace"))
	}

	// 3. User-level & provider-level skills / commands.
	home, _ := os.UserHomeDir()
	agyRoot := agyAppDataDir()

	if home != "" {
		addAll(scanSkillsDir(filepath.Join(home, ".agents", "skills"), "user"))
	}
	switch provider {
	case providerClaude:
		if home != "" {
			addAll(scanSkillsDir(filepath.Join(home, ".claude", "skills"), "claude"))
			addAll(scanCommandsDir(filepath.Join(home, ".claude", "commands"), "claude"))
		}
	case providerCodex:
		if home != "" {
			addAll(scanSkillsDir(filepath.Join(home, ".codex", "skills"), "codex"))
		}
	case providerPi:
		if home != "" {
			addAll(scanSkillsDir(filepath.Join(home, ".pi", "agent", "skills"), "pi"))
		}
	case providerAStudio:
		// AI Studio uses app-native slash commands only.
	default: // agy
		if agyRoot != "" {
			addAll(scanSkillsDir(filepath.Join(agyRoot, "skills"), "user"))
			addAll(scanSkillsDir(filepath.Join(agyRoot, "builtin", "skills"), "builtin"))
		}
		if home != "" {
			addAll(scanSkillsDir(filepath.Join(home, ".claude", "skills"), "user"))
			addAll(scanCommandsDir(filepath.Join(home, ".claude", "commands"), "user"))
		}
	}

	if out == nil {
		out = []SlashCommandItem{}
	}
	return out
}
