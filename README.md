# iFlyTerm

[![License: MITNC-1.1](https://img.shields.io/badge/License-MITNC--1.1-red.svg)](LICENSE)

**Carry your desktop AI CLI & terminal sessions anywhere — in your browser or pocket.**

iFlyTerm consists of a lightweight cross-platform terminal mirror daemon (`iflyterm`, supporting Windows / macOS / Linux) + optional open-source zero-trust E2EE relay (`iflyterm-relay`) in `server/`, a built-in responsive **Web Chat Workbench**, and a native **Android client** (`android/`) with an embedded Go transport engine (`tsnet-bridge`).

It lets you seamlessly monitor, coordinate, and continue **Antigravity (`agy`) / Claude Code (`claude`) / Codex (`codex`) / pi (`pi`)** conversations and full interactive xterm terminals from any browser or Android phone — with zero changes to your local desktop workflow.

---

## Core Features

- **4 Unified Terminal AI CLIs & Brand Icons**:
  - Aggregates active and historical sessions across **Antigravity (`agy`)**, **Claude Code (`claude`)**, **Codex (`codex`)**, and **pi (`pi`)** with offline vector brand SVG icons across Web and Android, plus real-time `/` slash command & skill completion (including interactive TUI handoff such as `/resume`).
- **Session Roles (Presets, Incremental Hooks & Optional Write Guard)**:
  - 4 built-in presets (**Coordinator / 话事人**, **Architect**, **Reviewer**, **Engineer**) plus **Custom** roles with editable badges (≤12 chars), 5 color slots, editable preset base prompts (with one-click Restore Default), and stackable **Extra Constraints** (≤800 chars).
  - Zero-waste incremental Hook injection for `agy` / `claude` (0 extra tokens on normal turns, automatic re-injection on `/compact`, automatic inheritance across `/clear`, strict subagent isolation) and once-per-rev send-compat injection for `codex` / `pi`.
  - Optional `PreToolUse` `guard_write` hard block for code-editing tools (allowing `scratch`/`brain` and collaboration shell commands) and agent self-management via `iflyterm role append|set` (returning structured `role_limit_exceeded` + full `current_content` when over limit).
- **Cross-Session `#xxxx` Teamwork Squads & Session Management**:
  - Every session gets a 4-character short code (`#xxxx`), custom editable title (with Restore Default & AI Summary), pinning (`agy-pins.json`), and `@` quick-mention completion across all active Agent CLIs.
  - Collaborating sessions automatically display color-coded **Squad** badges with one-tap teammate switching and `@#xxxx` insertion, plus structured CLI peer messaging via `iflyterm peer`.
- **Unified 5-State View, Timers, Quotes, Drafts & Share Cards**:
  - Unified 5-state indicators (**Running / Needs Review / Waiting / Idle / Error**) across main sessions, subagents, and background tasks, with inline active timer countdown badges and animated monitor pulse.
  - Cross-device quote cards (ASCII-safe protocol for Windows ConPTY), PC-persisted text drafts (`agy-drafts.json`), per-session cached image/path attachment drafts (Web LRU 16), zero-upload native local file/folder picker on loopback (`127.0.0.1`), and high-DPI PNG chat share cards (light/dark themes, optional hidden header).
- **Mobile Polish, Preview, Resumable Downloads & Audio Cues**:
  - Silent cold start on Android with per-host persisted skeleton blueprints, built-in xterm.js terminal view, one-tap preview & HTTP `Range` resumable downloads with **local APK inspection** (icon, package, version, ABI, signature & SHA-256 comparison), right-swipe history archiving, and OpenPeon voice alerts (host packs or standalone Android packs).
- **3 Flexible Connection Modes (No Hard Tailscale or VPS Dependency)**:
  1. **Local / Private LAN Direct**: Open the built-in Web Workbench directly on loopback (`iflyterm url --open`), or connect over trusted private Wi-Fi (`--bind 0.0.0.0 --allow-lan` + `iflyterm pair --direct`) or your own HTTPS reverse proxy. Public internet cleartext HTTP is strictly blocked.
  2. **Official Public E2EE Relay (Recommended, Zero VPS/VPN)**: Sign in with GitHub to use the official zero-trust E2EE relay (`wss://relay-term.ifly.qzz.io:18445/v1`) with offline dual-root signed directory (`https://auth.ifly.qzz.io`), automatic LAN/WAN **P2P QUIC mTLS** direct acceleration, weekly silent background renewal, and App QR approval for additional PCs. End-to-end encrypted via **TLS 1.3 mutual SPKI-pinned Ed25519 mTLS + yamux**.
  3. **Embedded Tailscale (`tsnet`) or Self-Hosted `tailterm-relay` (Optional)**: Built-in `libtsnetbridge.so` on Android (no system VPN app required) or self-host the open-source `iflyterm-relay` binary via `--relay-url`.

---

## Web Chat Workbench & Connection Guide

Opening the server root `/` (or `/chat`) launches the built-in **Web Chat Workbench** in any desktop or mobile browser, with a one-click toggle to the raw xterm.js terminal (`/terminal` or `/?mode=terminal`) — no mobile app required.

### 1. Install & Start (Local Web-Only or Full Mobile Pairing)

```powershell
# Windows (PowerShell) — interactive wizard (Cloudflare-accelerated, SHA256SUMS-verified)
irm https://gh.ifly.qzz.io/iflyterm/main/server/scripts/get.ps1 | iex

# Windows — local Web-only mode (skip mobile pairing wizard)
& ([scriptblock]::Create((irm https://gh.ifly.qzz.io/iflyterm/main/server/scripts/get.ps1))) -Mode none
```

```bash
# macOS / Linux — interactive wizard
curl -fsSL https://gh.ifly.qzz.io/iflyterm/main/server/scripts/install.sh | bash

# macOS / Linux — local Web-only mode (skip mobile pairing wizard)
curl -fsSL https://gh.ifly.qzz.io/iflyterm/main/server/scripts/install.sh | bash -s -- --mode none
```

Manage the web server manually anytime:

```powershell
# Foreground or background daemon (defaults to port 7681, token auth enabled, loopback + Tailscale only)
iflyterm web [--port 7681] [--bind 127.0.0.1|0.0.0.0] [--no-auth] [--allow-lan]
iflyterm web-daemon start [--port 7681] [--bind 127.0.0.1|0.0.0.0] [--no-auth] [--allow-lan]
iflyterm web-daemon status
iflyterm web-daemon stop
```

> **Security boundary**: By default, `iflyterm web` accepts only `127.0.0.1` and verified Tailscale peers with Token authentication enabled (startup logs redact plaintext tokens). To access the Web UI from another device on a trusted private Wi-Fi, pass `--bind 0.0.0.0 --allow-lan` explicitly (RFC1918 private IPv4 only; public cleartext HTTP is always blocked). On loopback (`127.0.0.1`), the Web Workbench also enables zero-upload native local file/folder path picking.

### 2. Open Your Authenticated Web URL (`iflyterm url`) & Mobile Handoff

```bash
iflyterm url                # Print authenticated browser URLs (Web Chat mode at /)
iflyterm url --open         # Launch Web Chat mode directly in your default browser (-o)
iflyterm url --terminal     # Print/open raw xterm.js terminal mode (/terminal, --term)
iflyterm url --current      # Target the current `iflyterm run` terminal session (or --pid <wt_pid>)
iflyterm url --no-token     # Redacted output safe for logs/screenshots (supports --json)
```

From the Android app, tap **More Menu → Continue in Browser (在浏览器中继续对话)** inside any chat to open or copy the session's `/` or `/terminal` URL on a desktop or tablet.

### 3. Three Connection & Pairing Paths

1. **Local / Private LAN Direct**:
   ```bash
   iflyterm url --open                    # Open local Web Workbench directly
   iflyterm pair --direct [--ip <LAN_IP>] # Private LAN QR pairing (requires --allow-lan)
   ```
2. **Official Public E2EE Relay (`iflyterm relay` + P2P QUIC mTLS Acceleration)**:
   ```bash
   # Sign in with GitHub (https://auth.ifly.qzz.io/authorize) and start E2EE pairing
   iflyterm relay login
   iflyterm pair --relay --wait

   # Inspect relay status, NAT type, P2P direct acceleration & manage bound hosts
   iflyterm relay status
   iflyterm relay hosts
   iflyterm relay unbind <node_id|self>
   iflyterm relay transfer
   iflyterm relay refresh
   ```
   > On additional PCs, scan the login QR directly from your already-signed-in Android app (**+ → 扫码添加/批准主机**) for instant approval without opening a browser.
3. **Embedded Tailscale / Self-Hosted Open-Source `tailterm-relay` + Adaptive QR**:
   ```bash
   iflyterm pair                          # Tailscale QR pairing (Android has embedded tsnet)
   # Self-hosted open-source relay:
   iflyterm pair --relay --relay-url wss://relay.example.com/v1 --relay-token-file /path/to/relay.token --wait

   # Adaptive QR display: automatically opens crisp SVG QR in browser on small terminals,
   # or control explicitly with --browser-qr / --term-qr / --no-qr (--json).
   ```

---

## Quick CLI Reference

```bash
# Live Terminal Attach & Detach (background/headless sessions stay alive on detach)
iflyterm list                          # List live mirrored & headless terminal sessions
iflyterm attach [idx|PID|kw] [-r] [-s] # Attach interactively (Ctrl+] then d to detach; r readonly; s sync-size)
iflyterm detach [PID|kw|--all]         # Explicitly detach local attach viewer(s) without stopping the session

# Session Role & Cross-Session Peer IPC (support <pid|short_id>)
iflyterm role list|show|set|append|clear [...]
iflyterm peer list|send|status|req [...]

# Voice Concierge (auto-import pi/claude/codex, custom OpenAI/Anthropic API, or local Ollama)
iflyterm voice setup              # Interactive wizard for custom API / local Ollama (hot-reloads running daemon)
iflyterm voice import auto        # Import from local pi / claude / codex config
iflyterm voice status             # Show redacted active voice concierge config
iflyterm voice reset              # Clear custom voice.json and restore auto-routing
# Full voice setup guide (including Android in-app setup & voice.json): docs/USER_GUIDE.md

# Authorized mobile devices (instant revocation)
iflyterm devices list
iflyterm devices revoke <device_id>

# Ed25519-verified self-upgrade & LKG rollback
iflyterm --version
iflyterm upgrade --check
iflyterm upgrade
iflyterm rollback
```

---

## Repository Structure

```text
iflyterm/
├── server/                     # Go cross-platform daemon (iflyterm) + Web UI + Zero-Trust Relay (iflyterm-relay)
│   ├── assets/web/             # Built-in responsive Web Chat Workbench & xterm.js terminal UI
│   ├── cmd/tailterm-relay/     # Stateless single-binary public E2EE relay source (Linux / Windows)
│   ├── cmd/sign-release/       # Ed25519 release manifest signer (SHA256SUMS.txt.sig)
│   ├── internal/relayproto/    # Shared E2EE mTLS, HMAC/Ed25519 passport edge auth, and yamux framing
│   ├── internal/relaydir/      # Offline dual-root signed multi-node relay directory & revocations verifier
│   ├── deploy/relay/           # systemd unit & one-click Linux relay installer
│   └── scripts/                # One-line CF-accelerated bootstrapper (get.ps1), Windows/Unix wizards & uninstallers
├── p2p/                        # Shared LAN/WAN STUN + QUIC mTLS P2P direct acceleration library
├── android/                    # Native Android client (Kotlin) + Go JNI bridge (tsnet-bridge)
│   ├── app/                    # Android application (package: io.qzz.ifly.term)
│   └── tsnet-bridge/           # Go CGO library compiled to arm64-v8a libtsnetbridge.so
├── docs/
│   ├── USER_GUIDE.md           # Chinese quick-start, Web Workbench & full feature guide
│   ├── relay-e2ee-design.md    # Zero-Trust E2EE Relay architecture & threat model
│   ├── relay-open-access-design.md # Public open-access relay passport, quota & multi-node directory spec
│   ├── relay-keys-and-ops.md   # Offline dual-root key governance & relay operations runbook
│   └── cross-platform-multi-host-design.md # Multi-host & cross-platform daemon design
└── .github/workflows/
    └── release.yml             # CI/CD: tests, native .so cross-compile, signed Release APK & Ed25519 manifest
```

---

## Manual / Archive Install, Uninstall & Self-Hosting

**Manual / Offline Archive Install**: Download `iFlyTerm-server-*-windows-amd64.zip` or `iFlyTerm-server-*-{darwin,linux}-{arm64,amd64}.tar.gz` from [GitHub Releases](../../releases) (or [Cloudflare Mirror](https://gh.ifly.qzz.io/iflyterm/download/latest)), extract it, and run:

```powershell
# Windows: interactive wizard (or pass -Mode relay|tailscale|lan|none / -Pair)
.\scripts\install.ps1
```

```bash
# macOS / Linux: interactive wizard (or pass --mode relay|tailscale|lan|none / --pair)
./scripts/install.sh
```

**Clean Uninstall** (restores Windows Terminal `settings.json`, removes private firewall rules & background service):

```powershell
# Windows (add -PurgeState to also delete local keys/tokens under %LOCALAPPDATA%\wt-mirror)
& "$env:LOCALAPPDATA\iFlyTerm\scripts\uninstall.ps1"
```

```bash
# macOS
"$HOME/Library/Application Support/iFlyTerm/uninstall.sh"
# Linux
~/.local/state/iflyterm/uninstall.sh
```

**Build Server from Source**:

```powershell
cd server
go test ./...
go build -trimpath -ldflags "-s -w" -o iflyterm.exe .
```

**Self-Host the Open-Source Zero-Trust Relay (`tailterm-relay`, Optional)**:

```bash
cd server
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o iflyterm-relay ./cmd/tailterm-relay

sudo bash server/deploy/relay/install-relay.sh \
  --binary ./iflyterm-relay \
  --public-host relay.example.com \
  --tls-cert /etc/iflyterm-relay/certs/fullchain.pem \
  --tls-key /etc/iflyterm-relay/certs/privkey.pem
```

Pair your PC against your self-hosted relay:

```powershell
iflyterm pair --relay --relay-url wss://relay.example.com/v1 --relay-token-file C:\path\to\relay.token --wait
```

**Android App**: Install `iFlyTerm-*-arm64-release.apk` from [GitHub Releases](../../releases) or [Cloudflare Mirror](https://gh.ifly.qzz.io/iflyterm/download/latest), tap **+ → 扫码添加/批准主机** (or **+ → 主机管理与切换 → ＋ 手动添加**), verify the PC SPKI fingerprint (`pc_fp`) in Relay mode, and confirm pairing.

---

## Building Official Signed Release APKs via GitHub Actions

The workflow in [`.github/workflows/release.yml`](.github/workflows/release.yml) automatically:
1. Runs all Go unit & E2EE tests (`-race` on Linux) for `p2p/`, `server/`, and `android/tsnet-bridge/`.
2. Cross-compiles `android/app/src/main/jniLibs/arm64-v8a/libtsnetbridge.so` from source using Android NDK (with 16KB page-size alignment `-Wl,-z,max-page-size=16384`).
3. Builds the R8-minified, resource-shrunk Release APK and signs it using your repository secrets.
4. On pushing a tag (`v*`), generates `SHA256SUMS.txt`, signs it with Ed25519 (`SHA256SUMS.txt.sig`), and publishes a GitHub Release with all platform binaries and the signed APK.

### Configuring Release Signing Secrets

Generate a release keystore once (keep the `.jks` file backed up safely offline — **never commit it to Git**):

```bash
keytool -genkeypair -v -keystore iflyterm-release.jks -alias iflyterm \
  -keyalg RSA -keysize 2048 -validity 10000
base64 -w 0 iflyterm-release.jks
```

Add these 5 repository secrets under **Settings → Secrets and variables → Actions**:

| Secret Name | Description |
|---|---|
| `ANDROID_KEYSTORE_BASE64` | Base64-encoded `.jks` keystore file |
| `ANDROID_KEYSTORE_PASSWORD` | Keystore password |
| `ANDROID_KEY_ALIAS` | Key alias (e.g. `iflyterm`) |
| `ANDROID_KEY_PASSWORD` | Key password |
| `RELEASE_SIGNING_KEY` | Base64-encoded Ed25519 private key for signing `SHA256SUMS.txt.sig` |

Then trigger a release by tagging a version:

```bash
git tag -a v1.0.1 -m "Release v1.0.1"
git push origin v1.0.1
```

> **Server-only releases**: To release a server-only update without releasing a new Android APK (even if `main` has unreleased `android/` commits queued for later), do **not** bump `android/app/build.gradle.kts`. Simply push a new `vX.Y.Z` tag — CI detects that `versionName` still matches the previously published APK, skips the Android NDK/Gradle build, cryptographically verifies the previous release's Ed25519-signed `SHA256SUMS.txt.sig` and APK SHA-256, and carries the signed APK forward unchanged (existing Android users `>= v0.8.1` will not be prompted to reinstall). See [`AGENTS.md`](AGENTS.md) for full release rules.

---

## Security & Privacy Notes

- **Zero-Trust Relay & Offline Dual-Root Directory**: All payloads between PC and Android are end-to-end encrypted with TLS 1.3 mutual Ed25519 certificate pinning (`pc_fp` / `device_fp`) and channel-bound pairing proofs. Official public relay passports (`ift1`) are strictly domain-isolated to offline dual-root signed official nodes and never sent to third-party `--relay-url` endpoints. See [`docs/relay-e2ee-design.md`](docs/relay-e2ee-design.md), [`docs/relay-open-access-design.md`](docs/relay-open-access-design.md), and [`docs/relay-keys-and-ops.md`](docs/relay-keys-and-ops.md).
- **Verified Self-Updates**: The desktop server enforces Fail-Closed **Ed25519 signature verification (`SHA256SUMS.txt.sig`)** plus `SHA256SUMS.txt` checksum validation before staging or installing updates; the Android updater enforces HTTPS anti-downgrade redirects, `SHA256SUMS.txt` verification, and Android official APK signing key continuity.
- **File Download Hardening**: `/api/agy/file` rejects UNC/SMB paths, Win32 device paths, NTFS Alternate Data Streams, symlinks resolving to credential directories, and sensitive directories/extensions (`%LOCALAPPDATA%\wt-mirror`, `~/.ssh`, `~/.aws`, `~/.kube`, `.env`, `.key`, `.pem`, `.jks`, etc.). You may optionally restrict downloads to specific directories via `IFLYTERM_ALLOWED_FILE_ROOTS`.
- **DNS Rebinding, LAN Opt-In & CSRF Defense**: By default `iflyterm web` accepts only loopback and verified Tailscale (`100.64.0.0/10`) peers. Direct LAN access requires explicit opt-in via `--allow-lan`, which strictly limits access to RFC1918 private IPv4 peers (public IPs, IPv6 ULA, and unverified CGNAT remain blocked), and installer firewall rules are scoped solely to private LAN and Tailscale subnets. `--no-auth` mode also enforces a Host allowlist (loopback, RFC1918, Tailscale CGNAT, `*.ts.net`, or explicit `IFLYTERM_ALLOWED_HOSTS`). Local CLI hooks require a generated `X-Hook-Token` and direct loopback origin.
- **Strict Write Binding & Role Guardrails**: Terminal writes strictly validate bound conversation targets to prevent cross-session hijacking; new sessions default to launching `agy` without `--dangerously-skip-permissions` and reject shell metacharacter injection; Session Role `guard_write` isolates subagents and enforces fail-closed truncation checks.

## License

[MIT + No Capture License (MITNC-1.1)](LICENSE) (`SPDX-License-Identifier: LicenseRef-MITNC-1.1`, Source-Available License).

> Commercial use, forks, and redistribution remain permitted for everyone who is not an Excluded Party under Section 2 of [`LICENSE`](LICENSE). Third-party bundled components (such as xterm.js) retain their original upstream licenses.
