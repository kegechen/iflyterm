# iFlyTerm Repository Guidelines & Release Rules

This file provides repository-level conventions and release rules for coding agents working in `iflyterm`.

## Release Strategy (Server-Only vs. Full Dual-End Release)

iFlyTerm ships both the desktop/relay Go server (`server/`) and the Android client (`android/`) from this single repository. The GitHub Actions workflow in `.github/workflows/release.yml` gates tag releases by `android/app/build.gradle.kts` `versionName` (and gates non-tag CI by `android/` diff) so server-only hotfixes do **not** require rebuilding or re-releasing the Android APK.

### 1. Server-Only Release (Do Not Bump `build.gradle.kts`)

When you want to ship a server/Web/script/doc release without releasing a new Android APK — **even if `main` already has unreleased commits under `android/` that you want to batch for a later Android release**:

1. **Do NOT bump `versionCode` or `versionName` in `android/app/build.gradle.kts`.**
   - Keep `versionName` equal to the previously shipped Android APK version (`vA.B.C`).
2. Commit and push the server changes to `main` (server binary version is injected automatically by CI via `-ldflags "-X main.buildVersion=$REF_NAME"`).
3. Create and push the release tag:
   ```bash
   git tag vX.Y.Z
   git push origin vX.Y.Z
   ```
   - Pre-release tags containing `-` (e.g. `vX.Y.Z-rc.1`) are automatically published with `prerelease: true` and `make_latest: false`.
4. What `.github/workflows/release.yml` does automatically:
   - The `plan` job reads `versionName` (`vA.B.C`) from `android/app/build.gradle.kts` and compares it with the release tag's base SemVer (`vX.Y.Z`) and the latest ancestor stable GitHub Release's APK version.
   - When `versionName == vA.B.C` and `vA.B.C != vX.Y.Z` (and the previous release contains a signed `iFlyTerm-vA.B.C-arm64-release.apk`, `SHA256SUMS.txt`, and `SHA256SUMS.txt.sig`), `android-build` is **skipped**.
   - The `release` job downloads the previous `SHA256SUMS.txt`, `SHA256SUMS.txt.sig`, and APK, verifies the Ed25519 signature via `server/cmd/sign-release -verify` and the APK SHA-256 (fail-closed), carries the APK forward under its **original filename** (`iFlyTerm-vA.B.C-arm64-release.apk`), and regenerates/re-signs `SHA256SUMS.txt` + `SHA256SUMS.txt.sig`.
   - Any other mismatch between `build.gradle.kts` `versionName` and the release tag fails closed so a mismatched APK can never be published.
5. Client upgrade behavior:
   - Existing Android users on `vA.B.C` (`>= v0.8.1`) see the APK filename version `vA.B.C` and are **not** prompted to reinstall.
   - Older Android users (`< vA.B.C`) still upgrade cleanly to `vA.B.C`.
   - Desktop users running `iflyterm upgrade` (or one-click remote upgrade from Android) upgrade to the new server `vX.Y.Z`.

### 2. Full Dual-End Release (When Releasing New Android APKs)

When you are ready to ship accumulated `android/` changes together with the server:

1. In `android/app/build.gradle.kts`, bump both flavors using the **even/odd `versionCode` convention** (same `applicationId = "io.qzz.ifly.term"` so users can switch between Standard and Beta in-place without losing paired hosts or hitting Android downgrade blocks):
   - `defaultConfig` (`standard`): even `versionCode` (e.g. `46`, `+2` per dual-end release) and `versionName = "X.Y.Z"`.
   - `productFlavors.voiceBeta` (`voiceBeta`): odd `versionCode = standard + 1` (e.g. `47`) and `versionName = "X.Y.Z-beta"`.
2. Commit and push to `main`, then tag `vX.Y.Z` and push the tag.
3. CI verifies both `standard` (`X.Y.Z`) and `voiceBeta` (`X.Y.Z-beta`, `beta_code > std_code`), fetches & SHA-256/16KB-verifies the `sherpa-onnx` AAR, rebuilds `libtsnetbridge.so` (NDK) and both signed Release APKs (`iFlyTerm-vX.Y.Z-arm64-release.apk` and `iFlyTerm-vX.Y.Z-beta-arm64-release.apk`), and publishes all server + Android artifacts together.
   - Server-only releases carry forward both verified APKs from the previous stable release automatically.

### 3. Manual Workflow Dispatch Override

- `workflow_dispatch` provides input `build_android`:
  - `auto` (default): version-gated by `android/app/build.gradle.kts` on tag refs; `android/` diff-gated on non-tag CI runs.
  - `always`: force full Android build (on tag refs, still requires `versionName` to match the tag's base SemVer).
  - `skip`: skip Android build on non-tag CI runs only (ignored on `refs/tags/v*` refs, which fall back to `auto` so a Release is never published without a verified APK).

## Project Layout & Verification

- `server/`: Go daemon, CLI, Web UI (`server/assets/web/`), relay (`server/cmd/tailterm-relay/`), and release Ed25519 signer/verifier (`server/cmd/sign-release/`).
  - Unit tests: `go test -count=1 ./...` (inside `server/`).
- `android/`: Kotlin Android client + `android/tsnet-bridge/` (Go c-shared library).
  - Note: Android updater `AppUpdateManager.kt` + `DownloadTaskStore.kt` separate `versionTag` (APK version from filename) from `assetReleaseTag` (host GitHub Release tag) so carried-forward APKs remain fail-closed validated on both `SHA256SUMS.txt` and Release API fallback paths.
- **Public Repository Hygiene**: Never commit keystores (`.jks`), signing keys, OAuth/relay tokens, personal IPs, or local machine paths into this repository.
