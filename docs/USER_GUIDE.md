# iFlyTerm 使用指南

**iFlyTerm** 是一个源码公开（MITNC-1.1）的跨端 AI 对话与终端伴侣，让你在**浏览器 Web 工作台**或 **Android 手机 App** 中以原生对话体验，随时查看、操控并继续电脑上正在运行的 **Antigravity (`agy`) / Claude Code (`claude`) / Codex (`codex`) / pi (`pi`)** 以及任意桌面终端会话，完全不改变你原有的电脑开发工作流。

- **源代码仓库（MITNC-1.1）**：https://github.com/kegechen/iflyterm
- **产品官网**：https://term.ifly.qzz.io（Cloudflare 加速） / https://kegechen.github.io/iflyterm/
- **最新版本下载**：
  - **CF 加速下载站（国内推荐，免翻墙）**：https://gh.ifly.qzz.io/iflyterm/download/latest
  - **GitHub Releases 最新版**：https://github.com/kegechen/iflyterm/releases/latest
  - **Windows 电脑端**：`iFlyTerm-server-v*-windows-amd64.zip`
  - **macOS / Linux 电脑端**：`iFlyTerm-server-v*-{darwin,linux}-{arm64,amd64}.tar.gz`
  - **Android 手机端**：`iFlyTerm-v*-arm64-release.apk`（仅支持 `arm64-v8a`，Android 7.0+）

---

## 一、两步快速开始

### 第 1 步：电脑运行一行全自动安装与引导命令

无需手动下载压缩包或配置防火墙，打开终端粘贴回车即可（若仅在本机用浏览器 Web 对话工作台，无需安装手机 App）：

```powershell
# Windows（PowerShell，默认进入中文交互向导）
irm https://gh.ifly.qzz.io/iflyterm/main/server/scripts/get.ps1 | iex

# Windows（纯本地 Web 免配对模式，跳过手机配对向导）
& ([scriptblock]::Create((irm https://gh.ifly.qzz.io/iflyterm/main/server/scripts/get.ps1))) -Mode none
```

```bash
# macOS / Linux（默认进入中文交互向导）
curl -fsSL https://gh.ifly.qzz.io/iflyterm/main/server/scripts/install.sh | bash

# macOS / Linux（纯本地 Web 免配对模式，跳过手机配对向导）
curl -fsSL https://gh.ifly.qzz.io/iflyterm/main/server/scripts/install.sh | bash -s -- --mode none
```

脚本会自动完成：
- 通过 **Cloudflare 优先加速线路**（`gh.ifly.qzz.io`，可信源 `SHA256SUMS.txt` 强校验）下载最新正式版并解压安装，自动加入 `PATH`；
- Windows 自动备份 Windows Terminal 的 `settings.json` 并配置透明镜像包壳（卸载可无痕还原），同时自动为支持的 AI CLI 安装生命周期 Hook；
- 交互模式下提供连接方式选择（`[1]` 官方公网加密中转 / `[2]` Tailscale 组网 / `[3]` 局域网直连），按需配置开机自启后台服务与仅限私网/Tailscale 的防火墙规则，并输出手机扫码二维码。

> **离线/手动解压安装**：也可手动下载对应平台压缩包解压后运行 `.\scripts\install.ps1`（Windows，支持 `-Mode relay|tailscale|lan|none`、`-Pair`）或 `bash scripts/install.sh`（macOS / Linux，支持 `--mode relay|tailscale|lan|none`、`--pair`）。

> **提示**：Windows 安装完成后，请**新开一个 Windows Terminal 窗口**，新开窗口里的终端会话才会实时同步到 Web 与手机；macOS / Linux 日常执行 `iflyterm run` 即可。

### 第 2 步：手机安装 Android App（可选，移动随时续聊）

从 [CF 加速下载站](https://gh.ifly.qzz.io/iflyterm/download/latest) 或 [GitHub Releases](https://github.com/kegechen/iflyterm/releases/latest) 下载 `iFlyTerm-v*-arm64-release.apk` 并安装到安卓手机（支持主流 64 位 Android 7.0+）。

---

## 二、Web 对话工作台使用与连接指南

iFlyTerm 内置了与移动端体验统一、针对大屏深度优化的 **Web 对话工作台**（根路径 `/` 或 `/chat`），支持右侧分屏或全屏一键切换原始终端（`/terminal` 或 `/?mode=terminal`），免装 App、打开浏览器即可使用。

### 1. 手动启停与安全鉴权边界

除安装脚本自动配置的常驻后台服务外，你也可以随时通过命令手动启停 Web 服务：

```powershell
# 前台启动 Web 与移动端服务（默认端口 7681）
iflyterm web [--port 7681] [--bind 127.0.0.1|0.0.0.0] [--no-auth] [--allow-lan]

# 后台守护模式启停与状态查询
iflyterm web-daemon start [--port 7681] [--bind 127.0.0.1|0.0.0.0] [--no-auth] [--allow-lan]
iflyterm web-daemon status
iflyterm web-daemon stop
```

安全与访问边界默认遵循最小暴露原则：
- **默认来源限制**：未显式传 `--allow-lan` 时，仅允许本机回环（`127.0.0.1` / `::1`）与已校验的 Tailscale 网段访问；
- **默认开启 Token 鉴权**：服务端自动生成访问 Token，且启动日志**默认脱敏不打印明文 Token**，避免录屏或日志泄露；
- **开启局域网其他设备浏览器访问**：需显式传入 `--bind 0.0.0.0 --allow-lan`（仅放行 RFC1918 私有局域网 IPv4，公网明文 HTTP 请求一律拒绝；仅建议在家庭或可信私有 Wi-Fi 使用）；
- **本机零上传路径直选**：在电脑本机浏览器（`127.0.0.1`）打开 Web 工作台时，可直接调起系统原生文件/目录选择器插入本机绝对路径，无需上传文件内容。

### 2. 获取与一键打开 Web 链接（`iflyterm url`）+ Android 跨端接力

由于启动日志不打印明文 Token，日常请使用 `iflyterm url` 快速查看或在默认浏览器中打开带鉴权的 Web 工作台链接：

```powershell
iflyterm url                  # 输出当前运行中服务的浏览器对话页链接（含 Token）
iflyterm url --open           # 在系统默认浏览器中一键打开对话页（简写 -o）
iflyterm url --terminal       # 输出或打开原始 xterm.js 终端页 /terminal（简写 --term）
iflyterm url --current        # 精准定位当前 iflyterm run 托管终端会话
iflyterm url --pid <wt_pid>   # 精准定位指定 wt_pid 对应的终端会话
iflyterm url --no-token       # 脱敏输出（不含明文 Token，适合截屏或贴入日志）
iflyterm url --json           # 以结构化 JSON 输出（可与上述参数组合）
```

**Android 跨端接力到浏览器**：在手机 App 对话页点击右上角「**更多菜单 → 在浏览器中继续对话**」，可一键打开或复制当前会话的对话页（`/`）或终端页（`/terminal`）链接，无缝切换到电脑或平板大屏继续编辑与审阅。

### 3. 三种连接与配对方式全解

| 连接方式 | 适用场景 | 是否需要自建服务器 | 是否需要 Tailscale |
| --- | --- | --- | --- |
| **① 本地 / 局域网直连** | 本机浏览器工作台或同 Wi-Fi 手机/平板访问，零账号依赖、延迟最低 | 不需要 | 不需要 |
| **② 官方公网 E2EE 中转（默认推荐）** | 跨网 4G/5G 开箱即用、免配防火墙，同局域网自动尝试 P2P QUIC mTLS 直连加速 | 不需要（也支持自建开源 `tailterm-relay`） | 不需要 |
| **③ 内置 Tailscale / 自建开源中转** | 偏好私有组网或自部署中转服务器，出门 4G/5G 直连 | 自建中转需自有 VPS；Tailscale 不需要 | Tailscale 模式电脑需登录，手机 App 已内置免装 |

#### （1）本地浏览器 / 局域网直连（`iflyterm url --open` / `iflyterm pair --direct`）

- **纯本机浏览器使用**：启动 `iflyterm web-daemon start` 后运行 `iflyterm url --open` 即可直接进入 Web 工作台；
- **同局域网手机/平板直连**：在可信私有 Wi-Fi 下以 `--bind 0.0.0.0 --allow-lan` 启动服务，再运行 `iflyterm pair --direct`（多网卡时可用 `--ip <局域网IP>` 指定），打开手机 App 点右上角 `+` →「**扫码添加/批准主机**」扫码即连（也可在「主机管理与切换 → ＋ 手动添加」填写局域网地址或自有 HTTPS 反代地址）。

#### （2）官方公网 E2EE 中转（支持 GitHub 登录 + 自动 P2P 直连加速）

支持通过 GitHub 账号登录使用官方零信任 E2EE 中转（或自建开源 `tailterm-relay`），无需自购服务器或改动路由器/防火墙：

1. **首次登录与配对**：
   - 运行 `iflyterm relay login` 或直接运行 `iflyterm pair --relay --wait`；
   - 浏览器打开终端输出的 `https://auth.ifly.qzz.io/authorize`，登录 GitHub 完成授权后自动签发个人 Ed25519 通行证；
   - 随后手机 App 扫码（或粘贴 `iflyterm://pair?...` 链接）并核对 64 位电脑证书 SHA-256 指纹，双方即建立 **TLS 1.3 双向证书钉扎（mTLS）端到端加密隧道**，中转节点无法解密任何终端与对话内容；
   - 后续添加新电脑时，在新电脑运行 `iflyterm pair --relay --wait`，直接用已登录的手机 App 点右上角 `+` →「**扫码添加/批准主机**」扫码批准即可快速登录，免开浏览器。
2. **多主机管理与状态查看**：
   - 通行证每周会在后台随机错峰自动续期，正常使用无需人工干预；
   - 随时可在手机 App「**官方中转名额管理**」或电脑端查看状态与管理绑定主机：
     ```powershell
     iflyterm relay status              # 查看中转在线状态、NAT 类型及同局域网/公网 P2P QUIC mTLS 直连加速状态
     iflyterm relay hosts               # 查看当前账号已绑定的主机与在线状态
     iflyterm relay unbind <node_id>    # 主动解绑指定主机（或 unbind self 解绑本机）
     iflyterm relay transfer            # 生成 5 分钟转移码供另一台电脑快速登录
     iflyterm relay refresh             # 手动同步刷新通行证状态
     ```

#### （3）内置 Tailscale / 自建开源中转 + 小屏自适应二维码

- **内置 Tailscale 组网**：电脑安装并登录 [Tailscale](https://tailscale.com/download) 后运行 `iflyterm pair` 生成配对二维码；手机 App 已内置 `tsnet`（无需另装 Tailscale App，也不占用系统 VPN），扫码并登录同一 Tailscale 账号即可跨网直连。
- **自建开源零信任中转（`tailterm-relay`）**：可部署 Release 附带的 `iflyterm-relay`（详见 [docs/relay-e2ee-design.md](https://github.com/kegechen/iflyterm/blob/main/docs/relay-e2ee-design.md)），然后指定 `--relay-url` 配对：
  ```powershell
  iflyterm pair --relay --relay-url wss://<你的中转域名>/v1 --relay-token-file <令牌文件路径> --wait
  ```
- **小屏自适应二维码显示**：执行 `iflyterm pair`（任意模式）时，若检测到当前终端窗口尺寸偏小，会自动在浏览器中弹出高清晰 SVG 二维码，也支持手动指定显示模式：
  ```powershell
  iflyterm pair --browser-qr             # 强制在浏览器打开高清晰 SVG 二维码
  iflyterm pair --term-qr                # 强制在终端打印字符二维码
  iflyterm pair --no-qr                  # 仅输出配对链接与指纹，不打印二维码（可配 --json）
  ```

---

## 三、核心功能全景（Web + Android + CLI）

### 1. 四大终端 AI CLI 聚合与统一品牌标识
- **4 家主流终端 CLI 原生聚合**：自动识别并聚合 **Antigravity (`agy`)、Claude Code (`claude`)、Codex (`codex`)、pi (`pi`)** 的活跃会话与历史记录，Web 侧边栏/聊天顶栏与 Android 端均配备统一的离线品牌矢量 SVG 图标；
- **实时 `/` 斜杠与参数补全**：在输入框键入 `/` 或点击 `/` 按钮动态拉取当前引擎的内置命令、本地 Skills 与子参数推荐，完整支持 `/resume` 等交互式 TUI 命令接管。

### 2. 会话角色（Session Role）体系
为不同会话赋予明确职责边界与持久化人设，避免多会话并行协同时角色串台：
- **4 套内置预设 + 自定义角色**：内置 **话事人（调度者）**、**架构师**、**评审官**、**研发** 4 套预设以及**自定义角色**；支持自由修改徽标名称（≤12 字）、5 色标签与预设基础提示词（≤1200 字，带一键「恢复默认」），并可随时叠加**临时附加约束**（≤800 字）；
- **零浪费增量注入与可选写保护**：
  - Antigravity (`agy`) 与 Claude Code (`claude`) 通过 Hook 增量注入（常规轮次零冗余开销，`/compact` 自动重注、`/clear` 自动保留继承角色，且严格隔离派出的子 Agent 绝不误继承写保护）；
  - 支持对调度/架构/评审/自定义角色开启可选 `PreToolUse` 写代码硬拦截（`guard_write`，仅拦截代码编辑工具，自动放行 `scratch`/`brain` 与 Shell 协同命令）；
  - Codex / pi 走发送期兼容注入（每个版本仅注入一次）；
- **Agent 自主维护约束 & CLI**：在对话中口头要求 Agent 追加角色约束时，Agent 可自行调用 `iflyterm role append` 更新（超字数上限返回结构化 `role_limit_exceeded` 与完整现有内容，引导 Agent 精简合并或交由用户取舍）：
  ```powershell
  iflyterm role list [--json]
  iflyterm role show|get [--target <pid|short_id>] [--json]
  iflyterm role set [<role_id>] [--badge <徽标>] [--color <色槽>] [--prompt <内容|->] [--extra <约束|->] [--guard|--no-guard] [--target ...]
  iflyterm role append [--field extra|prompt] [--stdin] [--target ...] "<新增约束>"
  iflyterm role clear [--target ...]
  ```

### 3. `#短码` 跨会话协同与多会话管理
每个会话自动分配唯一的 4 位 `#短码`（如 `#c6ac`），配合自定义会话标题、置顶排序与协同小队，高效并行管理多个 Agent 会话：
- **跨会话 `@` 短码引用与小队协同**：在 Web 与 Android 输入框键入 `@` 或点击 `@` 快捷入口，实时联想所有活跃 Agent 会话的 `#短码` 与标题；发生跨会话协同的会话自动显示彩色**协同小队**徽标（如「与 `#7001` 协同」），点击小队弹窗即可一键切换队友或插入 `#短码`；
- **会话标题编辑与置顶**：支持随时自定义会话标题（含一键「恢复默认」与「✨ AI 总结」），以及置顶重点会话与右滑归档历史对话；
- **跨会话协同 CLI（`iflyterm peer`）**：支持直接通过 `wt_pid` 或 4 位短码查询同机活跃会话并发送结构化协同消息：
  ```powershell
  iflyterm peer list [--same-repo] [--json]
  iflyterm peer send [--req <id>] [--kind req|ack|ping|done|note] <pid|short_id> "<消息>"
  iflyterm peer status <pid|short_id> [--json]
  iflyterm peer req list|status|close [...]
  ```

### 4. 统一 5 态、定时闹钟、跨端引用、草稿附件与分享卡片
- **统一 5 态与活跃任务/闹钟**：会话状态统一收敛为 **运行中 / 待确认 / 等待中 / 空闲 / 异常**；只要主会话、子 Agent 或后台构建仍在运行即保持运行态，并将活跃定时闹钟倒计时与后台任务徽标内联展示于卡片状态栏，点击任务脉冲图标可查看子 Agent、后台任务日志与 Context Token 用量；
- **跨端聊天引用卡片**：在 Web 与 Android 气泡上点击「引用」，自动在输入框生成结构化引用卡片并采用纯 ASCII 协议安全送达终端，避免 Windows ConPTY 吞符；
- **草稿与附件缓存**：未发出的文字草稿自动持久化保存在电脑服务端（`agy-drafts.json`），Web 端切换会话自动按 LRU（16 会话）保留待发图片与本地路径附件草稿；
- **高清 PNG 分享卡片**：Web 端支持选中对话气泡一键导出高清 PNG 长图卡片，支持切换浅/深色主题与隐藏头部元信息；
- **顺滑终端、文件预览与 Android 体验增强**：一键切入 xterm.js 原始交互终端；图片/代码/Markdown 单击直开预览并支持 HTTP `Range` 断点下载；Android 端配备静默冷启动与按主机持久化几何蓝图的零分配骨架屏，并在下载管理器中内置 **APK 本地巡检**（异步解析图标、包名、版本、ABI、签名与 SHA-256，支持与已装应用版本/签名冲突对比与一键卸载）；
- **独立语音提醒（OpenPeon）**：在完成 / 需审核 / 出错 / 下载完成等事件提供语音提醒，支持复用电脑端语音包或 Android 端按需独立下载。

### 5. 强校验自动更新（手机端 + 电脑服务端）
- **Android 客户端**：内置版本更新检测，支持多级 HTTPS 加速（严禁 HTTPS→HTTP 降级跳转）、`SHA256SUMS.txt` 强校验与官方 APK 签名一致性校验；
- **电脑服务端**：后台静默检查并预下载新版本，对更新清单执行 **Ed25519 签名（`SHA256SUMS.txt.sig`）Fail-Closed 验签 + `SHA256SUMS.txt` 强校验**，并支持防崩溃自熔断与自动回退（LKG）；也可随时在手机端远程一键触发升级，或在电脑端手动运行：
  ```powershell
  iflyterm --version
  iflyterm upgrade --check
  iflyterm upgrade
  iflyterm rollback               # 如需回退到升级前自动备份的上一个稳定版本
  ```

### 6. 语音助手前厅模型配置（自动导入 / 自定义 API / 本机 Ollama）
语音助手（VoiceBeta）在手机端完成离线语音识别（原始音频不上传云端），仅把转写文字通过加密通道发往电脑端「轻量前厅」整理口语、查队列或派单。前厅支持 **自动复用本机 Agent** 或 **接入任意自定义 API / 本机 Ollama**：

#### 方式 A：已安装 `pi` / `Claude Code` / `Codex`（零配置自动路由）
电脑端 `iflyterm web` 启动时默认自动探测本机 `pi`、`claude`、`codex` 配置并择优使用最快的轻量模型，无需手工配置；也可显式查看或导入：
```powershell
iflyterm voice sources           # 扫描本机可用的 pi / claude / codex 轻量模型（脱敏展示）
iflyterm voice import auto       # 一键导入并写入受保护的 voice.json
iflyterm voice status            # 查看当前语音前厅状态（不回显密钥）
```

#### 方式 B：没有上述 Agent，或想用自己的 API（推荐：手机端表单 / 交互命令）
支持任意 **OpenAI 兼容接口**（DeepSeek、OpenAI、硅基流动、阿里云百炼等）、**Anthropic 接口**，以及**本机免 Key 服务**（如 Ollama / vLLM）：

1. **手机端设置页（零碰文件、即时热生效）**：
   打开「语音助手设置 → 电脑端模型 → **自定义 API（OpenAI / Anthropic / Ollama）**」，选择协议、填写 API Base URL、模型 ID 与 API Key（本机 Ollama 勾选「本机服务免 Key」），点击「保存并生效」即可写入电脑端受保护的 `voice.json` 并立即生效；后续可随时点击「恢复自动路由」切回本机 Agent。
2. **电脑端交互式命令（`iflyterm voice setup`）**：
   ```powershell
   # 交互式引导（依次选择协议、地址、模型与密钥，支持热同步运行中的 web 服务）
   iflyterm voice setup

   # 或非交互脚本方式（通过标准输入或密钥文件传入，禁止命令行明文 --api-key）
   echo "sk-你的Key" | iflyterm voice setup --api-base https://api.deepseek.com/v1 --model deepseek-chat --api-key-stdin
   iflyterm voice setup --api-base http://127.0.0.1:11434/v1 --model qwen2.5:7b --no-key

   # 校验与恢复默认自动路由
   iflyterm voice status
   iflyterm voice reset
   ```
3. **手动编辑 `voice.json` 或环境变量**（适合容器/脚本部署）：
   - 配置文件路径：
     - Windows：`%LOCALAPPDATA%\wt-mirror\voice.json`
     - macOS：`~/Library/Application Support/iFlyTerm/voice.json`
     - Linux：`${XDG_STATE_HOME:-~/.local/state}/iflyterm/voice.json`（Unix 权限 `0600`）
   - OpenAI 兼容示例（Anthropic 协议把 `api_format` 改为 `"anthropic"`）：
     ```json
     {
       "mode": "external",
       "api_base": "https://api.deepseek.com/v1",
       "api_key": "sk-你的Key",
       "model": "deepseek-chat",
       "api_format": "openai"
     }
     ```
   - 本机 Ollama 免 Key 示例：
     ```json
     {
       "mode": "external",
       "api_base": "http://127.0.0.1:11434/v1",
       "model": "qwen2.5:7b",
       "api_format": "openai",
       "no_key": true
     }
     ```
   - 环境变量覆盖（优先级高于 `voice.json`）：`IFLYTERM_VOICE_API_BASE`、`IFLYTERM_VOICE_API_KEY`（或 `DEEPSEEK_API_KEY`）、`IFLYTERM_VOICE_MODEL`、`IFLYTERM_VOICE_NO_KEY=1`；也支持启动参数 `--voice-api-base`、`--voice-model`、`--voice-api-key-file <路径>`。

> **安全边界**：外网接口强制要求 `https://`（且拦截内网/保留 IP 防 SSRF）；仅本机 loopback（`127.0.0.1` / `localhost` / `::1` + 显式端口）允许 `http://` 与免 Key 模式；命令行严禁明文 `--api-key` / `--voice-api-key`，所有日志与状态输出均不回显密钥。

---

## 四、本地终端附着与无损断开（`iflyterm attach` / `detach`）

除了通过浏览器 Web 与手机 App 远程操控外，你也可以直接在电脑桌面终端（或 SSH 登录到 Linux/macOS 开发机后）实时接管任意后台无头会话（`iflyterm run --headless`）或已托管的终端会话，并且随时**无损断开（detach）**——断开后原会话与里面运行中的 `agy` / `claude` / `codex` / `pi` 均保持后台运行不受影响。

### 1. 查看与附着会话

```powershell
iflyterm list                              # 列出当前所有活跃托管终端（含 PID、标题、尺寸与目录）
iflyterm attach                            # 交互选择会话并实时附着（简写: iflyterm a）
iflyterm attach <PID|编号|关键字>          # 精准附着到指定会话
iflyterm attach <PID> -r                   # 只读模式附着（仅观察输出，不发送键盘输入）
iflyterm attach <PID> -s                   # 同步当前窗口尺寸到目标会话（断开时自动恢复原尺寸）
```

> **提示**：在 Web 端会话卡片菜单点击「**在桌面显示**」会在 Windows Terminal 新标签页自动执行 `iflyterm attach --sync-size <PID>`；关闭该附着标签页等同于安全 detach，不会终止后台会话。

### 2. 无损断开（Detach）与附着快捷键

| 操作方式 | 说明 |
| --- | --- |
| **`Ctrl + ]` 再按 `d`**（大小写均可） | **推荐快捷键**：在任意场景（包括 `agy` / `vim` 等全屏 TUI 内部）立即无损断开，同时恢复原终端尺寸（兼容原始 `0x1d` 与 Kitty/CSI-u 增强键盘协议） |
| **`Ctrl + ]` 再按 `r`** | 在只读模式与交互模式之间实时切换 |
| **`Ctrl + ]` 再按 `s`** | 实时切换是否将本窗口尺寸同步到目标会话（取消或断开时自动恢复原尺寸） |
| **`Ctrl + ]` 再按 `Ctrl + ]`** | 向远端会话发送一个字面 `Ctrl+]` 控制字符 |
| **`iflyterm detach`**（简写 `d`） | **显式命令断开**：在已附着的普通 Shell 提示符下直接运行，或在**任意另开终端**执行 `iflyterm detach [PID\|关键字\|--all]` 立即断开对应会话的本地 `attach` 连接（默认保留 Web/手机端连接；加 `--all-clients` 可一并断开） |

> **为什么在 `agy` 输入框里直接打 `iflyterm detach` 不会断开？**
> 当附着目标正在运行 `agy`、`claude`、`vim` 等交互式 TUI 时，所有键盘输入都会直接送给该 TUI 程序而非 Shell（与 `tmux` / `screen` / `docker attach` 原理相同）。此时请使用 **`Ctrl + ]` 再按 `d`**，或直接关闭「在桌面显示」标签页，或在另一个终端里运行 `iflyterm detach <PID>`。

---

## 五、常见问题

**Q1：卸载或重装手机 App 会丢对话记录或草稿吗？**
不会丢失对话记录、会话角色以及已同步的会话草稿——所有历史对话、终端进程和会话元数据均保存在电脑端，重装后重新配对即可恢复（仅手机本地连接配置与未发出的本地队列会在卸载时清除；正常覆盖升级不会清除任何配置）。

**Q2：如果手机丢了，怎么撤销授权？**
使用公网加密中转模式时，在电脑端运行以下命令即可毫秒级吊销指定手机设备的访问权限：

```powershell
iflyterm devices list
iflyterm devices revoke <device-id>
```

**Q3：如何彻底卸载电脑端并还原 Windows Terminal？**
按系统运行对应一键无痕卸载脚本即可恢复 Windows Terminal 原始配置、清理开机自启服务及防火墙规则：

```powershell
# Windows（一键安装或解压安装均适用）
& "$env:LOCALAPPDATA\iFlyTerm\scripts\uninstall.ps1"

# 如需连同本地密钥、授权设备列表和配置一并清除：
& "$env:LOCALAPPDATA\iFlyTerm\scripts\uninstall.ps1" -PurgeState
```

```bash
# macOS
"$HOME/Library/Application Support/iFlyTerm/uninstall.sh"
# Linux
~/.local/state/iflyterm/uninstall.sh
```

**Q4：已绑定主机名额满了，或者在手机端踢掉旧主机后想重新绑定怎么办？**
- **释放名额**：在手机 App 首页右上角 `+` →「**官方中转名额管理**」中点击解绑旧主机（即使旧电脑已重装系统或离线也能立即释放名额），或在任意电脑执行 `iflyterm relay hosts` 与 `iflyterm relay unbind <node_id>`；
- **重新绑定**：被解绑的主机再次需要接入时，只需在该电脑上运行一次 `iflyterm pair --relay --wait`，系统会自动重新绑定并开启配对，手机扫码确认即可。

**Q5：官方中转通行证会过期吗？需要定期手动登录吗？**
普通使用完全无需人工干预。单张通行证有效期为 90 天，电脑端与手机端会每周在后台按随机抖动时间自动向 `https://auth.ifly.qzz.io` 静默续期；若电脑长期关机超过 90 天，下次执行 `iflyterm relay refresh` 或重新登录即可恢复。
