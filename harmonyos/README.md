# iFlyTerm for HarmonyOS NEXT

iFlyTerm 的纯血鸿蒙（HarmonyOS NEXT / API 12+）客户端，采用「**原生 ArkTS 壳 + 内嵌 Go 传输引擎 (`libtsnetbridge.so` / NAPI) + ArkWeb 全功能工作区**」架构，支持 GitHub Actions 自动产出未签名 `.hap` 供用户自签侧载安装。

## 架构概览

- **传输引擎复用（零系统 VPN 依赖）**：
  - 直接复用 [android/tsnet-bridge/](../android/tsnet-bridge/) 中的 Go 引擎（支持 `ohos` 构建标签），通过 OHOS NDK (`aarch64-linux-ohos-clang`) 交叉编译为 `arm64-v8a` 的 `libtsnetbridge.so`。
  - 进程内监听 `127.0.0.1:<port>` 本地代理（`X-Local-Proxy-Token` / `tt_local_token` HttpOnly Cookie 校验），完整支持 **官方公网 E2EE Relay + QUIC P2P 加速**、**内置 Tailscale (`tsnet`)**、**局域网/HTTPS 直连** 三种模式。
  - [entry/src/main/cpp/napi_bridge.cpp](entry/src/main/cpp/napi_bridge.cpp) 提供 C++ NAPI 异步桥接层，耗时网络与生命周期调用均通过 `napi_create_async_work` 在后台线程执行，不阻塞 UI。
- **原生 ArkTS 能力**：
  - 多主机管理（敏感 `relay_token` 独立落沙箱 `secret.json` 原子写，不存 Preferences）、原子切换与 Cookie 隔离。
  - 系统级扫码配对（`@kit.ScanKit`）：自动识别 `iflyterm://pair` 配对码、`https://auth.ifly.qzz.io/authorize?code=` 电脑授权码以及直连地址。
  - 官方中转账号管理：GitHub OAuth PKCE 登录（`iflyterm://auth` Deep Link 回跳）、邀请码兑换、续期、云端绑定主机查询与解绑。
  - 剪贴板安全粘贴（`PasteButton`）、终端底部虚拟快捷键栏、ArkWeb 文件下载接管与 `DocumentViewPicker` 导出、电脑端远程一键安全自升级、合并诊断日志与版本检查。
- **工作区承载**：
  - 复用桌面服务端内置的响应式 Web Chat（多 CLI 会话、Markdown/代码/表格、工具折叠、`/` `@` 补全、草稿、任务监控）与 xterm.js 终端视图，后续可按需逐页替换为纯原生 ArkUI。

## 云端构建与侧载安装

1. 推送代码到 GitHub 后，`.github/workflows/harmonyos-build.yml` 会自动交叉编译 `libtsnetbridge.so` 并打包产出 `iFlyTerm-harmony-<sha>-arm64-unsigned.hap`。
2. 从 GitHub Actions Artifacts（或 Release）下载未签名的 `.hap` 与 `SHA256SUMS.txt`。
3. 开启鸿蒙手机开发者模式，使用 [小白调试助手 (`auto-installer`)](https://github.com/likuai2010/auto-installer) 登录你自己的华为开发者账号完成自签名与推送安装（实名认证开发者账号有效期为 180 天，新版覆盖重签可保留数据）。

## 与 Android 版本的已知平台差异

- **自更新**：鸿蒙侧载包无法在手机端直接拉起安装未签名 `.hap`，已改为检查 GitHub Release 新版并提供复制/打开下载页链接。
- **后台保活与离线推送**：侧载包无华为 Push Kit 资格且后台会被系统冻结，切回前台自动触发网络探测与重连。
- **剪贴板与文件导出**：遵循鸿蒙隐私沙箱，通过官方 `PasteButton` 安全控件读取剪贴板，通过 `DocumentViewPicker` 导出下载文件。
