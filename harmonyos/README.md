# iFlyTerm for HarmonyOS NEXT

iFlyTerm 的纯血鸿蒙（HarmonyOS NEXT / API 12+）客户端，采用「**原生 ArkTS 壳 + 内嵌 Go 传输引擎 (`libtsnetbridge.so` / NAPI) + ArkWeb 全功能工作区**」架构，支持 GitHub Actions 自动产出未签名 `.hap` 供用户自签侧载安装。

## 架构概览

- **传输引擎复用（零系统 VPN 依赖）**：
  - 直接复用 [android/tsnet-bridge/](../android/tsnet-bridge/) 中的 Go 引擎（支持 `ohos` 构建标签），通过 OHOS NDK (`aarch64-linux-ohos-clang`) 交叉编译为 `arm64-v8a` 的 `libtsnetbridge.so`。
  - 进程内监听 `127.0.0.1:<port>` 本地代理（`X-TailTerm-Local-Token` / `tt_local_token` HttpOnly Cookie 校验），完整支持 **官方公网 E2EE Relay + QUIC P2P 加速**、**内置 Tailscale (`tsnet`)**、**局域网/HTTPS 直连** 三种模式。
  - OHOS DNS 适配：在 [netmon_ohos.go](../android/tsnet-bridge/netmon_ohos.go) 中配置 `net.DefaultResolver`（`PreferGo: true`），优先使用鸿蒙 `@ohos.net.connection` 实时注入的系统 DNS，兜底公共 DNS，避免鸿蒙沙箱缺少 `/etc/resolv.conf` 导致解析失败；全部 22 个 `//export` 导出函数均加 `recover()` 兜底。
  - [entry/src/main/cpp/napi_bridge.cpp](entry/src/main/cpp/napi_bridge.cpp) 采用独立专用工作线程池（生命周期串行队列、独立高优 `tsnetStop` 通道、4 线程网络 I/O 池，彻底隔离于 libuv 线程池），通过 `napi_create_threadsafe_function` 回传 JS 线程，避免长耗时建连饿死停止操作。
- **原生 ArkTS 能力与安全加固**：
  - 多主机管理：敏感 `relay_token` 与官方 `ift1.` 通行证存入系统 TEE 硬件级加密存储（`@kit.AssetStoreKit`，`SYNC_TYPE=NEVER`），并通过 `backup_config.json`（`allowToBackupRestore: false`）禁止云备份与设备迁移导出。
  - 系统级扫码配对（`@kit.ScanKit`）：自动识别 `iflyterm://pair` 配对码、`https://auth.ifly.qzz.io/authorize?code=` 电脑授权码以及直连地址；对非官方自建中转给出醒目安全提示。
  - 官方中转账号管理：GitHub OAuth PKCE 登录（`iflyterm://auth` Deep Link 回跳）、邀请码兑换、续期、云端绑定主机查询与解绑。
  - ArkWeb 安全承载：本地代理鉴权通过 `WebCookieManager.configCookieSync` 写入 HttpOnly Cookie，URL 不携带 `local_token`；同源导航白名单、支持 `blob:`/`data:` 预览与下载接管（`DocumentViewPicker` 导出）、终端底部虚拟快捷键栏 + `PasteButton` 安全粘贴、电脑端远程一键安全自升级、合并脱敏诊断日志与 SemVer 版本检查。

## 云端构建与侧载安装

1. 推送代码到 GitHub 后，`.github/workflows/harmonyos-build.yml` 会依次执行：
   - Go `vet` 与单元测试（含 `-tags ohos`）
   - OHOS NDK 交叉编译 `libtsnetbridge.so`
   - 开启 `typeCheck: true` 的 `hvigorw assembleHap`
   - 自动化 HAP 审计（校验 `libtsnetbridge.so` / `libtsnetnapi.so` 无遗漏无重复、`SONAME`、`NEEDED`、`$ORIGIN` `RUNPATH` 及导出符号）
   - 生成 GitHub Build Provenance Attestation 与 `SHA256SUMS.txt` 并上传 Artifact（保留 90 天）。
2. 从 GitHub Actions Artifacts 下载 `iFlyTerm-harmony-unsigned-hap`，解压得到 `iFlyTerm-harmony-<sha>-arm64-unsigned.hap`。
3. 开启鸿蒙手机开发者模式，使用 [小白调试助手 (`auto-installer`)](https://github.com/likuai2010/auto-installer) 登录你自己的华为开发者账号完成自签名与推送安装（实名认证开发者账号有效期 180 天，新版覆盖重签可保留数据）。

## 与 Android 版本的已知平台差异

- **自更新**：鸿蒙侧载包无法在手机端直接拉起安装未签名 `.hap`，已改为 SemVer 检查 GitHub Release 新版并提供复制/打开下载页链接。
- **Chat / 文件预览 / 音效 UI**：当前阶段由 ArkWeb 承载服务端完整的 Web Chat 与 xterm.js 终端（含 Markdown、代码卡、表格、工具折叠、`/` `@` 补全与草稿同步），后续可按需逐页替换为纯原生 ArkUI。
- **后台保活与离线推送**：侧载包无华为 Push Kit 资格且后台会被系统冻结，终端长连接在后台会断开，切回前台自动触发网络探测与重连。
- **剪贴板与文件导出**：遵循鸿蒙隐私沙箱，通过官方 `PasteButton` 安全控件读取剪贴板，通过 `DocumentViewPicker` 导出下载文件。
- **截屏防护**：令牌与配对页暂未启用受限窗口防截屏权限，请避免在公共环境录屏时展示配对链接。

## 真机验收清单

在对外广泛分发前，建议在 HarmonyOS NEXT 真机上逐项实测确认：
1. 冷启动与自动重连（Relay / tsnet / Direct 三种模式各测一次，确认 Go DNS 与根证书握手成功）
2. 快速连续切换主机 5 次以上，确认旧隧道立即关闭且 UI 不卡顿
3. 断网 / Wi-Fi 切蜂窝网络自动恢复
4. 扫码配对、官方 GitHub PKCE 登录回跳、云端绑定查询与解绑
5. 终端输入、`PasteButton` 粘贴、快捷键栏、软键盘弹起
6. Chat 图片预览、`blob:` 文件下载并导出到系统「文件」App
7. 切后台 30 秒回前台自动重连恢复
