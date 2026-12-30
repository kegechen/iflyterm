# iFlyTerm

[![License: MITNC-1.1](https://img.shields.io/badge/License-MITNC--1.1-red.svg)](LICENSE)

**Carry your active desktop AI CLI & terminal sessions in your pocket.**

iFlyTerm consists of a lightweight cross-platform terminal mirror daemon (`iflyterm`, supporting Windows / macOS / Linux) + optional zero-trust E2EE relay (`iflyterm-relay`) in `server/`, and a native Android client (`android/`) with an embedded Go transport engine (`tsnet-bridge`).

It lets you seamlessly continue **Antigravity (`agy`) / Claude Code (`claude`) / Codex (`codex`) / pi (`pi`)** conversations and full interactive xterm terminals from your phone — with zero changes to your local desktop workflow.

---

## Core Features

- **Chat-First Mobile Experience**:
  - Multi-CLI native conversation view (`agy`, `claude`, `codex`, `pi`) with Markdown rendering, collapsible Thinking blocks, two-level folded tool-call cards, per-block copyable code cards, scrollable/card/fullscreen Markdown tables, message timestamps, and downloadable file cards with file sizes.
  - **Real-Time `/` Slash & `@` Mention Completion**: Dynamic slash command & argument completion (including skills and interactive TUI handoff such as `/resume`), plus 4-character session short codes (`#xxxx`) and an `@` quick-mention button across all connected Agent CLIs.
  - **Session Pinning, Active Sort & Teamwork Squads**: Pin active or historical conversations (`agy-pins.json`), sort smoothly by pinned + latest activity, and see color-coded **Squad** badges for collaborating sessions with one-tap teammate switching and `@#xxxx` insertion.
  - **Clipboard & Keyboard Image Paste**: Paste screenshots or copied images directly into the chat input box (via system Paste, IME clipboard bar, or drag-and-drop) without saving to the gallery first, plus one-tap clear buttons across all search bars.
  - **Proactive Remote Server Upgrade**: Android tracks each connected host's server version, triggers safe detached self-upgrades via `POST /api/server/upgrade` (reusing Ed25519 verification and LKG rollback), and shows subtle amber status cues with retry or CLI copy actions when manual intervention is needed.
  - **PC-Persisted Per-Session Drafts**: Draft messages are saved per conversation/tab on the host server (`agy-drafts.json`) and synced automatically across session switches and app restarts.
  - **Streamlined Home & History Archiving**: Clean top bar with unified network/signal indicator and `+` menu, plus right-swipe archiving to mark history sessions done and fold them into **More History** without backfilling older records.
  - **Voice & State Notifications**: Unified running state for subagents and background tasks with animated monitor pulse, local notifications (`Completed` / `Needs Review` / `Error` / `Download Complete`), and audio feedback using either host hook packs or Android standalone on-demand OpenPeon voice packs.
- **One-Tap Preview & Resumable Downloads**:
  - Tap images or previewable text/code/Markdown files once to open in-app preview directly, with a top-bar Download button right inside preview.
  - HTTP `Range` + `If-Range` resumable background downloads in Download Manager with timestamps, completion tips, and optional voice cues.
- **Built-in Web Chat Mode (`/` & `/chat`, No App Required)**:
  - Opening the server root `/` (or `/chat`) launches a responsive Web Chat UI directly in desktop or mobile browsers — with multi-CLI session switching, Markdown/code/file preview, synced drafts/queues, and a split-pane terminal workbench.
  - Enable [Codex Desktop follow-ups](docs/USER_GUIDE.md#从手机浏览器继续-codex-desktop-对话) to queue text for an existing Desktop conversation from the browser.
  - Switch to the raw xterm.js terminal anytime via the top-right toggle or by opening `/terminal` (or `/?mode=terminal`).
  - Use `iflyterm url` / `iflyterm url --open` from the CLI to inspect or launch your authenticated browser URL without exposing plaintext tokens in daemon startup logs.
- **Built-in Raw Terminal View**:
  - Switch any session into a live xterm.js WebView directly inside the Android app with smooth mobile scrolling, IME-aware layout settling, auto-fading scroll-to-bottom FAB (both Chat and Terminal), and quick keys (`Alt+M` / `Ctrl+C` / `Esc` / arrows).
- **3 Flexible Transport Modes (No Hard Tailscale or VPS Dependency)**:
  1. **Zero-Config Official Public E2EE Relay (Recommended, No VPS/VPN Required)**: Built-in official public relay (`wss://relay-term.ifly.qzz.io:18445/v1`) with signed offline dual-root multi-node directory (`https://auth.ifly.qzz.io`). Unlock a free **3-host quota** via GitHub Star or invite code — weekly silent background renewal, App QR approval for 2nd/3rd PCs, and one-tap active host unbind from mobile or CLI. The relay remains an untrusted dumb pipe: PC and phone authenticate end-to-end via **TLS 1.3 mutual SPKI-pinned Ed25519 mTLS (Session Tickets disabled) + yamux multiplexing**, paired once via a 128-bit channel-bound URI and revocable in milliseconds (`devices revoke`). Full `--relay-url` self-hosting remains supported.
  2. **Direct Mode**: Connect directly over private LAN (`http://192.168.x.x:7681`, opt-in `--allow-lan` + `iflyterm pair --direct` terminal QR), Tailscale (`http://100.x.y.z:7681`), or your own HTTPS reverse proxy (`https://term.example.com`). Public internet cleartext HTTP is strictly blocked.
  3. **Embedded Tailscale (`tsnet`, Optional)**: Built directly into the Android app via `libtsnetbridge.so` — no need to keep the system Tailscale VPN app running, and completely optional if you use Relay or LAN.

---

## Repository Structure

```text
iflyterm/
├── server/                     # Go cross-platform daemon (iflyterm) + Zero-Trust Relay (iflyterm-relay)
│   ├── cmd/tailterm-relay/     # Stateless single-binary public E2EE relay source (Linux / Windows)
│   ├── cmd/sign-release/       # Ed25519 release manifest signer (SHA256SUMS.txt.sig)
│   ├── internal/relayproto/    # Shared E2EE mTLS, HMAC/Ed25519 passport edge auth, and yamux framing
│   ├── internal/relaydir/      # Offline dual-root signed multi-node relay directory & revocations verifier
│   ├── deploy/relay/           # systemd unit & one-click Linux relay installer
│   └── scripts/                # One-line CF-accelerated bootstrapper (get.ps1), Windows/Unix wizards (install.ps1 / install.sh) & uninstallers
├── android/                    # Native Android client (Kotlin) + Go JNI bridge (tsnet-bridge)
│   ├── app/                    # Android application (package: io.qzz.ifly.term)
│   └── tsnet-bridge/           # Go CGO library compiled to arm64-v8a libtsnetbridge.so
├── docs/
│   ├── USER_GUIDE.md           # Chinese quick-start & feature guide
│   ├── relay-e2ee-design.md    # Zero-Trust E2EE Relay architecture & threat model
│   ├── relay-open-access-design.md # Public open-access relay passport, quota & multi-node directory spec
│   ├── relay-keys-and-ops.md   # Offline dual-root key governance & relay operations runbook
│   └── cross-platform-multi-host-design.md # Multi-host & cross-platform daemon design
└── .github/workflows/
    └── release.yml             # CI/CD: tests, native .so cross-compile, signed Release APK & Ed25519 manifest
```

---

## Quick Start

### 1. Desktop Server (`server/`, Windows / macOS / Linux)

**One-Line Auto Install & Interactive Setup Wizard (Recommended, Cloudflare Accelerated)**:

Automatically downloads the latest release via first-party Cloudflare acceleration (`gh.ifly.qzz.io`, with trusted-source `SHA256SUMS.txt` verification), installs `iflyterm` & PATH / Windows Terminal transparent wrapper / AI CLI hooks, configures background services & private-only firewall rules, and guides you through choosing **Official E2EE Relay / Tailscale / LAN Direct** with a scannable terminal QR code:

```powershell
# Windows (PowerShell)
irm https://gh.ifly.qzz.io/iflyterm/main/server/scripts/get.ps1 | iex
```

```bash
# macOS / Linux
curl -fsSL https://gh.ifly.qzz.io/iflyterm/main/server/scripts/install.sh | bash
```

**Manual / Offline Archive Install**: Download `iFlyTerm-server-*-windows-amd64.zip` or `iFlyTerm-server-*-{darwin,linux}-{arm64,amd64}.tar.gz` from [GitHub Releases](../../releases) (or [Cloudflare Mirror](https://gh.ifly.qzz.io/iflyterm/download/latest)), extract it, and run:

```powershell
# Windows: interactive wizard (or pass -Mode relay|tailscale|lan / -Pair / -Invite <CODE>)
.\scripts\install.ps1
.\scripts\install.ps1 -Pair
```

```bash
# macOS / Linux: interactive wizard (or pass --mode relay|tailscale|lan / --pair / --invite <CODE>)
./scripts/install.sh
./scripts/install.sh --pair
```

Check browser access URLs, version, or upgrade anytime (daemon startup logs redact plaintext tokens by default; background auto-download stages Ed25519-verified updates for next startup):

```bash
iflyterm url                # Print browser access URLs (Web Chat mode at /)
iflyterm url --open         # Open Web Chat mode directly in your default browser
iflyterm url --terminal     # Output/open raw terminal mode (/terminal)
iflyterm url --current      # Target the current `iflyterm run` terminal session
iflyterm url --no-token     # Print redacted URLs (safe for logs/screenshots)

iflyterm --version
iflyterm upgrade --check
iflyterm upgrade
```

Uninstall cleanly at any time (restores Windows Terminal `settings.json`, cleans private firewall rules, and removes background service):

```powershell
# Windows (installed via one-liner or local archive)
& "$env:LOCALAPPDATA\iFlyTerm\scripts\uninstall.ps1"
# Add -PurgeState to also delete local keys/tokens under %LOCALAPPDATA%\wt-mirror
& "$env:LOCALAPPDATA\iFlyTerm\scripts\uninstall.ps1" -PurgeState
```

```bash
# macOS
"$HOME/Library/Application Support/iFlyTerm/uninstall.sh"
# Linux
~/.local/state/iflyterm/uninstall.sh
```

#### Build from source

```powershell
cd server
go test ./...
go build -trimpath -ldflags "-s -w" -o iflyterm.exe .
```

### 2. Connect via Zero-Trust E2EE Relay

#### Option A: Official Public E2EE Relay (Default, Zero VPS Setup)

Run on your PC (or pass `-Pair` / `--pair` during installation):

```powershell
# Start official public E2EE relay pairing (auto-prompts first-time GitHub Star / invite code login)
iflyterm pair --relay --wait

# Or redeem an invite code directly
iflyterm pair --relay --invite <INVITE_CODE> --wait
```

1. **First PC**: Open the displayed `https://auth.ifly.qzz.io/authorize` URL, sign in with GitHub and star `kegechen/iflyterm` (or enter an invite code) to claim your personal Ed25519 passport (**3 bound hosts free**, auto-renewed silently in the background every week).
2. **Pair phone**: Scan the printed QR code / paste the `iflyterm://pair` URI in the Android app and verify the 64-hex PC SPKI fingerprint (`pc_fp`).
3. **2nd / 3rd PC**: Run `iflyterm pair --relay --wait` and approve directly by scanning the login QR with your already-signed-in Android app — no browser needed.
4. **Manage bound hosts & devices anytime**:

```powershell
# View / unbind bound relay host slots (also available in Android App -> + -> 官方中转名额管理)
iflyterm relay hosts
iflyterm relay unbind <node_id|self>
iflyterm relay transfer          # Generate a 5-min transfer code for another PC

# List / revoke authorized phones in milliseconds
iflyterm devices list
iflyterm devices revoke <device_id>

# Tailscale or LAN Direct QR pairing anytime (LAN requires --allow-lan on server)
iflyterm pair                    # Tailscale pairing URI + terminal QR
iflyterm pair --direct           # Private LAN direct pairing URI + terminal QR
```

#### Option B: Self-Host the Zero-Trust Relay (Optional, Unlimited Hosts)

Build `iflyterm-relay` (or download from GitHub Releases):

```bash
cd server
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o iflyterm-relay ./cmd/tailterm-relay
```

Deploy on Debian/Ubuntu with systemd hardening (`GOMEMLIMIT=128MiB`, `MemoryMax=192M`):

```bash
sudo bash server/deploy/relay/install-relay.sh \
  --binary ./iflyterm-relay \
  --public-host relay.example.com \
  --tls-cert /etc/iflyterm-relay/certs/fullchain.pem \
  --tls-key /etc/iflyterm-relay/certs/privkey.pem
```

Pair your PC against your self-hosted relay:

```powershell
# Start one-time 5-minute E2EE pairing window against your own relay
iflyterm pair --relay --relay-url wss://relay.example.com/v1 --relay-token-file C:\path\to\relay.token --wait
```

### 3. Android App (`android/`)

Install `iFlyTerm-*-arm64-release.apk` from [GitHub Releases](../../releases) or [Cloudflare Mirror](https://gh.ifly.qzz.io/iflyterm/download/latest), tap **+ → 扫码添加/批准主机** (or **+ → 主机管理与切换 → ＋ 手动添加** for manual setup), verify the PC SPKI fingerprint (`pc_fp`) in Relay mode, and confirm pairing.

---

## Building Official Signed Release APKs via GitHub Actions

The workflow in [`.github/workflows/release.yml`](.github/workflows/release.yml) automatically:
1. Runs all Go unit & E2EE tests (`-race` on Linux) for `server/` and `android/tsnet-bridge/`.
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
git tag v0.8.0
git push origin v0.8.0
```

> **Server-only releases**: To release a server-only update without releasing a new Android APK (even if `main` has unreleased `android/` commits queued for later), do **not** bump `android/app/build.gradle.kts`. Simply push a new `vX.Y.Z` tag — CI detects that `versionName` still matches the previously published APK, skips the Android NDK/Gradle build, cryptographically verifies the previous release's Ed25519-signed `SHA256SUMS.txt.sig` and APK SHA-256, and carries the signed APK forward unchanged (existing Android users `>= v0.8.1` will not be prompted to reinstall). See [`AGENTS.md`](AGENTS.md) for full release rules.

---

## Security & Privacy Notes

- **Zero-Trust Relay & Offline Dual-Root Directory**: All payloads between PC and Android are end-to-end encrypted with TLS 1.3 mutual Ed25519 certificate pinning (`pc_fp` / `device_fp`) and channel-bound pairing proofs. Official public relay passports (`ift1`) are strictly domain-isolated to offline dual-root signed official nodes and never sent to third-party `--relay-url` endpoints. See [`docs/relay-e2ee-design.md`](docs/relay-e2ee-design.md), [`docs/relay-open-access-design.md`](docs/relay-open-access-design.md), and [`docs/relay-keys-and-ops.md`](docs/relay-keys-and-ops.md) for the complete protocol, threat model, and key governance.
- **Verified Self-Updates**: The desktop server enforces Fail-Closed **Ed25519 signature verification (`SHA256SUMS.txt.sig`)** plus `SHA256SUMS.txt` checksum validation before staging or installing updates; the Android updater enforces HTTPS anti-downgrade redirects, `SHA256SUMS.txt` verification, and Android official APK signing key continuity.
- **File Download Hardening**: `/api/agy/file` rejects UNC/SMB paths, Win32 device paths, NTFS Alternate Data Streams, symlinks resolving to credential directories, and sensitive directories/extensions (`%LOCALAPPDATA%\wt-mirror`, `~/.ssh`, `~/.aws`, `~/.kube`, `.env`, `.key`, `.pem`, `.jks`, etc.). You may optionally restrict downloads to specific directories via `IFLYTERM_ALLOWED_FILE_ROOTS`.
- **DNS Rebinding, LAN Opt-In & CSRF Defense**: By default `iflyterm web` accepts only loopback and verified Tailscale (`100.64.0.0/10`) peers. Direct LAN access requires explicit opt-in via `--allow-lan`, which strictly limits access to RFC1918 private IPv4 peers (public IPs, IPv6 ULA, and unverified CGNAT remain blocked), and installer firewall rules are scoped solely to private LAN and Tailscale subnets. `--no-auth` mode also enforces a Host allowlist (loopback, RFC1918, Tailscale CGNAT, `*.ts.net`, or explicit `IFLYTERM_ALLOWED_HOSTS`). Local CLI hooks require a generated `X-Hook-Token` and direct loopback origin.
- **Strict Write Binding & No Unwanted Permission Skipping**: Terminal writes strictly validate bound conversation targets to prevent cross-session hijacking; new sessions default to launching `agy` without `--dangerously-skip-permissions` and reject shell metacharacter injection.

## License

[MIT + No Capture License (MITNC-1.1)](LICENSE) (`SPDX-License-Identifier: LicenseRef-MITNC-1.1`, Source-Available License).

> Commercial use, forks, and redistribution remain 100% free for everyone who is not an Excluded Party under Section 2 of [`LICENSE`](LICENSE). Third-party bundled components (such as xterm.js) retain their original upstream licenses.
