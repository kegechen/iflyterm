# iFlyTerm 使用指南

**iFlyTerm** 是一个源码公开（MITNC-1.1）的跨端 AI 对话与终端伴侣，让你在手机 App 或浏览器中以原生对话体验，随时查看和继续电脑上正在运行的 **Antigravity (`agy`) / Claude Code (`claude`) / Codex (`codex`) / pi (`pi`)** 以及任意桌面终端会话，完全不改变你原有的电脑开发工作流。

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

### 第 1 步：手机安装 Android App

从 [CF 加速下载站](https://gh.ifly.qzz.io/iflyterm/download/latest) 或 [GitHub Releases](https://github.com/kegechen/iflyterm/releases/latest) 下载 `iFlyTerm-v*-arm64-release.apk` 并安装到安卓手机（支持主流 64 位 Android 7.0+）。

### 第 2 步：电脑运行一行全自动安装与引导命令

无需手动下载压缩包或配置防火墙，复制对应系统的一行命令回车即可：

```powershell
# Windows（打开 PowerShell 直接粘贴回车）
irm https://gh.ifly.qzz.io/iflyterm/main/server/scripts/get.ps1 | iex
```

```bash
# macOS / Linux（打开终端直接粘贴回车）
curl -fsSL https://gh.ifly.qzz.io/iflyterm/main/server/scripts/install.sh | bash
```

脚本会自动完成：
- 通过 **Cloudflare 优先加速线路**（`gh.ifly.qzz.io`，可信源 `SHA256SUMS.txt` 强校验）下载最新正式版并解压安装，自动加入 `PATH`；
- Windows 自动备份 Windows Terminal 的 `settings.json` 并配置透明镜像包壳（卸载可无痕还原），同时自动安装 AI CLI Hook；
- 弹出中文交互式菜单让你按数字选择连接方式（`[1]` 官方公网加密中转 / `[2]` Tailscale 组网 / `[3]` 局域网直连），按需自动配置开机自启后台服务与仅限私网/Tailscale 的防火墙规则，并直接在终端打印手机扫码二维码。

> **离线/手动解压安装**：也可手动下载对应平台压缩包解压后运行 `.\scripts\install.ps1`（Windows）或 `bash scripts/install.sh`（macOS / Linux），同样支持交互向导或非交互参数（如 `-Mode relay|tailscale|lan`、`-Invite <邀请码>`、`--pair`）。

> **提示**：Windows 安装完成后，请**新开一个 Windows Terminal 窗口**，新开窗口里的终端会话才会实时同步到手机；macOS / Linux 日常执行 `iflyterm run` 即可。

---

### 连接方式详解（3 种方式任选其一，每台电脑独立选用）

| 菜单选项 | 适用场景 | 是否需要自建服务器 | 是否需要 Tailscale |
| --- | --- | --- | --- |
| **[1] 官方公网加密中转 (E2EE，默认推荐)** | 跨网 4G/5G 开箱即用、免配防火墙，免费绑定 3 台主机 | **不需要**（也支持自建） | **不需要** |
| **[2] 内置 Tailscale SDK（可选）** | 不走第三方中转，出门 4G/5G 也能直连 | 不需要 | 电脑需安装登录（脚本会检测并给链接），手机 App 已内置免装 |
| **[3] 局域网直连 / 反代直连** | 手机与电脑在同一可信 Wi-Fi，零账号依赖、延迟最低 | 不需要 | **不需要** |

#### 方式 A：官方公网加密中转（E2EE 端到端加密，默认推荐）

无需自己买 VPS 或部署中继服务器，也不用改防火墙：

1. **在脚本菜单选 `[1]`（或随时手动运行配对命令）**：
   ```powershell
   iflyterm pair --relay --wait
   ```
   > 有邀请码也可在脚本二级菜单选 `[1]` 输入，或直接运行：`iflyterm pair --relay --invite <邀请码> --wait`。
2. **首次领取个人通行证（仅首次需要）**：
   - **有邀请码**：输入邀请码直接激活（无需开浏览器）；
   - **没有邀请码（自助领取）**：终端打印设备授权链接（`https://auth.ifly.qzz.io/authorize`）与二维码，浏览器打开按指引完成领取即可（免费绑定 **3 台主机**）；
   - **已有账号（第 2 / 3 台电脑）**：在新电脑跑完脚本主菜单选 `1` 后，在二级菜单直接回车（选 `[2]`），直接用已登录的手机 App 点右上角 `+` →「**扫码添加/批准主机**」扫码批准即可秒领，免开浏览器。
3. **手机扫码完成 E2EE 配对**：
   - 通行证就绪后，终端自动输出配对二维码与一次性链接（`iflyterm://pair?...`，含 64 位电脑证书 SHA-256 指纹）；
   - 手机端点击首页右上角 `+` →「**扫码添加/批准主机**」扫码（或「**主机管理与切换**」粘贴链接），核对指纹一致后确认，双方即建立 **TLS 1.3 双向证书钉扎（mTLS）端到端加密隧道**，中转服务器无法解密任何终端与对话内容。
4. **名额管理与自动续期**：
   - 通行证每周会在后台随机错峰自动续期，正常使用无需手动重新登录；
   - 随时可在手机 App 首页右上角 `+` →「**官方中转名额管理**」或电脑端查看/解绑旧主机释放名额：
     ```powershell
     iflyterm relay hosts               # 查看当前账号已绑定的主机与在线状态
     iflyterm relay unbind <node_id>    # 主动解绑指定主机（或 unbind self 解绑本机）
     iflyterm relay transfer            # 生成 5 分钟转移码供另一台电脑快速登录
     ```

#### 方式 A-2：自建零信任公网中转（可选，不限主机数）

如果你希望使用自己的公网 VPS（无主机数配额限制），可部署 Release 中附带的 `iflyterm-relay`（详见 [docs/relay-e2ee-design.md](https://github.com/kegechen/iflyterm/blob/main/docs/relay-e2ee-design.md)），然后指定 `--relay-url` 配对：

```powershell
iflyterm pair --relay --relay-url wss://<你的中转域名>/v1 --relay-token-file <令牌文件路径> --wait
```

#### 方式 B：内置 Tailscale 组网（不走中转，跨网 4G/5G 直连）

1. 在安装脚本菜单选 `[2]`，脚本会自动检测电脑是否已安装并登录 [Tailscale](https://tailscale.com/download)；未安装时会给出下载链接并等待你装好登录；
2. 检测到 Tailscale 在线后，脚本自动配置服务并申请放行仅限内网的防火墙规则，随后运行 `iflyterm pair` 直接在终端打印配对二维码；
3. **手机端无需另装 Tailscale App**（已内置 `tsnet`，不占用系统 VPN），打开 iFlyTerm App 点右上角 `+` →「**扫码添加/批准主机**」扫码，按提示登录同一 Tailscale 账号即可跨网直连。

#### 方式 C：局域网直连 / 反代直连（不走中转，零账号依赖）

1. 在安装脚本菜单选 `[3]`，脚本会自动过滤虚拟网卡识别局域网 IP（多网卡时供你选择）、配置 `--bind 0.0.0.0 --no-auth --allow-lan`（仅放行 RFC1918 私有 IPv4，仍拦截公网）并放行私网防火墙，随后运行 `iflyterm pair --direct` 直接输出局域网地址与扫码二维码；
2. 手机与电脑连接同一 Wi-Fi，打开 App 点右上角 `+` →「**扫码添加/批准主机**」扫码即连（也可点右上角 `+` →「**主机管理与切换 → ＋ 手动添加 → 直连模式**」手动填入 `http://<电脑局域网IP>:7681` 或自有 `https://` 反代地址）；
3. **安全提示**：局域网直连采用免密私网访问，仅建议在家庭或可信私有 Wi-Fi 使用，请勿在公共/公司/校园开放 Wi-Fi 开启。

---

## 二、核心功能介绍

### 从手机浏览器继续 Codex Desktop 对话

1. 确认电脑上的 Codex CLI 支持 `codex queue --help`。让 iFlyTerm 服务和 Codex Desktop 以同一系统用户运行，并使用同一个 Codex 数据目录（默认 `~/.codex`）。
2. 在服务进程环境中设置 `IFLYTERM_CODEX_DESKTOP_QUEUE_BIN`，值为 Codex CLI 可执行文件的绝对路径。Windows 上请指定原生 `codex.exe`，例如 npm 安装目录中的 `vendor` 子目录下的二进制文件。设置后重新启动 iFlyTerm 服务。
3. 通过启用令牌认证的连接或已配对的中转连接，打开 iFlyTerm 网页聊天。在历史列表中打开 Codex Desktop 会话，点「发到 Codex Desktop」，输入文字并选择「加入队列」。
4. 保持 Codex Desktop 打开，并在电脑上打开原对话。网页显示「已加入队列」后，Codex Desktop 会按原对话状态处理消息。对话未加载或暂停时，消息可能继续等待。执行、权限确认和审批由 Codex Desktop 处理。

### 1. 多 CLI 统一对话体验与快捷补全
- **多 CLI 聚合**：自动识别 **Antigravity (`agy`)、Claude Code (`claude`)、Codex (`codex`)、pi (`pi`)** 的活跃会话与历史记录，按来源标注彩色标签；
- **实时 `/` 斜杠与参数补全**：在输入框键入 `/` 或点击底部 `/` 按钮，自动拉取当前 Agent 支持的命令、技能（Skills）与子参数推荐（如 MCP 操作等），并完整支持 `/resume` 等交互式 TUI 命令接管；
- **`@` 跨会话短码引用**：每个会话自动分配 4 位短码（如 `#c6ac`，活跃与历史会话均支持在列表或更多菜单中一键复制短码），输入框底部提供 `@` 快捷入口，实时补全所有 Agent CLI 的活跃会话；
- **会话级电脑端草稿持久化**：每个会话未发送的草稿自动持久化保存在电脑服务端（`agy-drafts.json`），切换会话或重开 App 都不丢失。

### 2. 高效移动端交互与首页整理
- **首页精简交互**：顶部栏统一收敛为信号强度与通道图标（默认 E2EE 极简信号格，`TS` / `LAN` 角标及重连/异常态，点击查看详情）和统一 `+` 菜单（新建对话 / 打开实时终端 / 扫码添加/批准主机 / 主机管理与切换 / 官方中转名额管理）；
- **历史对话右滑归档**：右滑历史会话可标记「✓ 完成」将其收拢到底部「更多历史对话」（不再自动回填旧记录，真正实现列表精简），随时可展开或右滑「↩ 恢复」；
- **待发送队列 & 立即引导**：AI 运行中发送消息自动进入底部待发送队列，长按发送或点击 `⚡` 可通过 `Alt+M` 立即插话引导；
- **消息时间、代码卡片与宽表格**：气泡与下载记录均显示时间；连续工具调用两级合并折叠；宽表格支持横滑、卡片视图与全屏浏览；
- **自动渐隐悬浮按钮**：聊天与终端模式均配备回到底部悬浮按钮，静止自动半透明渐隐不遮挡内容，滑动时自动显现。

### 3. 语音提醒与任务脉冲监控
- **独立语音提醒（OpenPeon）**：支持在**完成 / 需审核 / 出错 / 下载完成**等关键事件时播放前后台语音提示——既可自动复用电脑端语音 Hook，也可直接在 Android 端按需下载内置 OpenPeon 语音包（不依赖电脑配置），随时可一键开关；
- **子 Agent / 后台任务统一状态与脉冲监控**：只要主会话、子 Agent 或后台构建任务仍在运行，状态统一保持「运行中」，顶栏任务监控图标带脉冲动画与深浅色适配角标；点击可切 Tab 查看会话（含子 Agent）、后台任务日志与 Context Token 用量。

### 4. 一键切换顺滑终端 & 单击直开文件预览
- **内置 xterm.js 终端**：对话页右上角一键切入原始交互终端，优化移动端触控滑动、输入法弹起自适应与底部快捷按键条；
- **图片/文件单击直开预览与断点下载**：对话中的图片、代码、Markdown、文本支持**单击直接打开应用内预览**，远端文件在预览页顶栏即可一键下载；下载任务支持 HTTP `Range` 断点续传、文件大小展示、完成提示与系统分享转发。

### 5. 浏览器对话模式与 `iflyterm url`（免装 App 直接使用）
- **默认即对话视图**：在桌面或手机浏览器访问服务根路径 `/`（或 `/chat`）即可进入内置 Web 对话工作台，无需安装 App 即可体验多 CLI 会话切换、Markdown/代码块渲染、跨端草稿/待发队列同步与右侧分屏终端；
- **一键直达原始终端**：对话页右上角可随时切换至终端模式，也可直接访问 `/terminal`（或 `/?mode=terminal`）进入原始 xterm.js 终端界面；
- **`iflyterm url` 快捷命令**：服务端启动日志默认脱敏不打印明文 Token，日常可通过 `iflyterm url` 快速查看或打开访问链接：
  ```bash
  iflyterm url                # 查看当前运行中服务的浏览器访问链接（含 Token）
  iflyterm url --open         # 在系统默认浏览器中一键打开对话页
  iflyterm url --terminal     # 输出或打开原始终端模式路径（/terminal）
  iflyterm url --current      # 定位当前 iflyterm run 托管终端会话（或 --pid <wt_pid>）
  iflyterm url --no-token     # 脱敏输出（适合截屏或贴入日志，可配 --json）
  ```

### 6. 强校验自动更新（手机端 + 电脑服务端）
- **Android 客户端**：内置 GitHub Release 自动检测，支持 Cloudflare 优先三级 HTTPS 加速（禁止 HTTPS→HTTP 降级跳转）、`SHA256SUMS.txt` 强校验与 Android 官方 APK 签名一致性校验；
- **电脑服务端**：后台静默检查并预下载新版本，对更新清单执行 **Ed25519 签名（`SHA256SUMS.txt.sig`）Fail-Closed 验签 + `SHA256SUMS.txt` 强校验**，下次启动自动无缝切换（不打断已打开终端），也可随时运行 `iflyterm --version`、`iflyterm upgrade --check` 或 `iflyterm upgrade` 手动升级。

---

## 三、常见问题

**Q1：卸载或重装手机 App 会丢对话记录或草稿吗？**
不会丢失对话记录和已同步的会话草稿——所有历史对话、终端进程以及会话级草稿均保存在电脑端，重装后重新配对即可恢复（仅本地连接配置和未发出的本地待发送队列会在卸载时清除；正常覆盖升级不会清除任何配置）。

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

**Q4：官方中转 3 台主机名额满了，或者在手机端踢掉旧主机后想重新绑定怎么办？**
- **释放名额**：在手机 App 首页右上角 `+` →「**官方中转名额管理**」中点击解绑旧主机（即使旧电脑已重装系统或离线也能立即释放名额），或在任意电脑执行 `iflyterm relay hosts` 与 `iflyterm relay unbind <node_id>`；
- **重新绑定**：被解绑的主机再次需要接入时，只需在该电脑上运行一次 `iflyterm pair --relay --wait`，系统会自动重新占用名额并开启配对，手机扫码确认即可。

**Q5：官方中转通行证会过期吗？需要定期手动登录吗？**
普通使用完全无需人工干预。单张通行证有效期为 90 天，电脑端与手机端会每周在后台按随机抖动时间自动向 `https://auth.ifly.qzz.io` 静默续期；若电脑长期关机超过 90 天，下次执行 `iflyterm relay refresh` 或重新登录即可恢复。
