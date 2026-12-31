#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
ANDROID_DIR="$REPO_ROOT/android"
BRIDGE_DIR="$ANDROID_DIR/tsnet-bridge"
JNI_OUT="$ANDROID_DIR/app/src/main/jniLibs/arm64-v8a"
LIBS_DIR="$ANDROID_DIR/app/libs"
AAR_NAME="sherpa-onnx-static-link-onnxruntime-1.13.8.aar"
AAR_SHA256="0dca55c15b73ddfe1e36a9f969b413ec357f94984344a51278595e29aa05fbd8"
AAR_CACHE="${HOME}/build-env/cache/${AAR_NAME}"
OUT_DIR="${RBUILD_OUT_DIR:-$HOME/build-env/out/voice-beta-poc}"

mkdir -p "$JNI_OUT" "$LIBS_DIR" "$(dirname "$AAR_CACHE")" "$OUT_DIR"

verify_sha256() {
  local f="$1" expected="$2"
  local actual
  actual=$(sha256sum "$f" | awk '{print tolower($1)}')
  if [ "$actual" != "$expected" ]; then
    echo "ERROR: SHA-256 mismatch for $f (got=$actual want=$expected)" >&2
    return 1
  fi
  echo "[SHA256 OK] $f"
}

# 1. Ensure sherpa-onnx 1.13.8 16KB-aligned AAR is cached and SHA-256 verified (fail-closed)
if [ -f "$AAR_CACHE" ]; then
  if ! verify_sha256 "$AAR_CACHE" "$AAR_SHA256"; then
    rm -f "$AAR_CACHE"
  fi
fi
if [ ! -f "$AAR_CACHE" ]; then
  echo "[voice-beta] Downloading $AAR_NAME to remote cache..."
  curl -fL --retry 3 --connect-timeout 15 --max-time 300 \
    "https://hf-mirror.com/csukuangfj2/sherpa-onnx-libs/resolve/main/android/aar/1.13.8/${AAR_NAME}" \
    -o "${AAR_CACHE}.tmp" || \
  curl -fL --retry 3 --connect-timeout 15 --max-time 300 \
    "https://github.com/k2-fsa/sherpa-onnx/releases/download/v1.13.8/${AAR_NAME}" \
    -o "${AAR_CACHE}.tmp"
  verify_sha256 "${AAR_CACHE}.tmp" "$AAR_SHA256"
  mv -f "${AAR_CACHE}.tmp" "$AAR_CACHE"
fi
cp -f "$AAR_CACHE" "$LIBS_DIR/$AAR_NAME"

# 2. Verify libsherpa-onnx-jni.so inside AAR meets Android 15 16KB ELF alignment
check_so_16k() {
  local so_path="$1"
  local aligns
  aligns=$(readelf -lW "$so_path" | awk '$1 == "LOAD" { print $NF }')
  if [ -z "$aligns" ]; then
    echo "ERROR: no PT_LOAD segments in $so_path" >&2
    exit 1
  fi
  local count=0
  while IFS= read -r align; do
    [ -z "$align" ] && continue
    local val=$((align))
    if (( val < 16384 )); then
      echo "ERROR: $so_path PT_LOAD Align=$align ($val) < 16384" >&2
      exit 1
    fi
    count=$((count + 1))
  done <<< "$aligns"
  echo "[16KB OK] $so_path ($count PT_LOAD segments >= 16384)"
}

TMP_AAR_CHECK="$(mktemp -d)"
trap 'rm -rf "$TMP_AAR_CHECK"' EXIT
unzip -q -o "$LIBS_DIR/$AAR_NAME" "jni/arm64-v8a/*.so" -d "$TMP_AAR_CHECK"
for so in "$TMP_AAR_CHECK"/jni/arm64-v8a/*.so; do
  check_so_16k "$so"
done

# 3. Ensure Go toolchain is available on remote build host
export PATH="/usr/local/go/bin:${HOME}/build-env/cache/go/bin:${HOME}/go/bin:${PATH}"
if ! command -v go >/dev/null 2>&1; then
  GO_VER="1.24.2"
  ARCH="$(uname -m)"
  case "$ARCH" in
    aarch64|arm64) GO_ARCH="arm64" ;;
    x86_64|amd64)  GO_ARCH="amd64" ;;
    *) echo "ERROR: unsupported arch $ARCH" >&2; exit 1 ;;
  esac
  GO_TAR="${HOME}/build-env/cache/go${GO_VER}.linux-${GO_ARCH}.tar.gz"
  echo "[voice-beta] Installing Go ${GO_VER} (linux-${GO_ARCH}) into remote cache..."
  curl -fL --retry 3 --connect-timeout 15 --max-time 300 \
    "https://mirrors.aliyun.com/golang/go${GO_VER}.linux-${GO_ARCH}.tar.gz" -o "${GO_TAR}.tmp" || \
  curl -fL --retry 3 --connect-timeout 15 --max-time 300 \
    "https://go.dev/dl/go${GO_VER}.linux-${GO_ARCH}.tar.gz" -o "${GO_TAR}.tmp"
  mv -f "${GO_TAR}.tmp" "$GO_TAR"
  rm -rf "${HOME}/build-env/cache/go"
  tar -C "${HOME}/build-env/cache" -xzf "$GO_TAR"
  rm -f "$GO_TAR"
fi
echo "[voice-beta] Using $(go version)"

# 4. Cross-compile libtsnetbridge.so with NDK (16KB aligned)
NDK_HOME="${ANDROID_NDK_HOME:-}"
if [ -z "$NDK_HOME" ]; then
  NDK_HOME="$(ls -d "${ANDROID_HOME:-$HOME/android-sdk}"/ndk/* "${HOME}/build-env/android-sdk"/ndk/* 2>/dev/null | sort -V | tail -n 1 || true)"
fi
if [ -z "$NDK_HOME" ] || [ ! -d "$NDK_HOME" ]; then
  echo "ERROR: Android NDK not found on build host" >&2
  exit 1
fi
NDK_CLANG="$(find "$NDK_HOME/toolchains/llvm/prebuilt" -name 'aarch64-linux-android24-clang' -type f | head -n 1)"
if [ -z "$NDK_CLANG" ]; then
  echo "ERROR: aarch64-linux-android24-clang not found under $NDK_HOME" >&2
  exit 1
fi
echo "[voice-beta] Building libtsnetbridge.so with $NDK_CLANG ..."
(
  cd "$BRIDGE_DIR"
  GOPROXY="https://goproxy.cn,direct" \
  GOOS=android GOARCH=arm64 CGO_ENABLED=1 CC="$NDK_CLANG" \
    CGO_LDFLAGS="-Wl,-z,max-page-size=16384" \
    go build -buildmode=c-shared -trimpath -ldflags "-s -w" \
    -o "$JNI_OUT/libtsnetbridge.so" .
  rm -f "$JNI_OUT/libtsnetbridge.h"
)
check_so_16k "$JNI_OUT/libtsnetbridge.so"

# 5. Build both standardDebug (regression check: 0 sherpa dependency) and voiceBetaDebug (installable POC APK)
echo "[voice-beta] Building Android APKs via Gradle..."
GRADLE_CMD="gradle"
if [ -x "$ANDROID_DIR/gradlew" ]; then
  GRADLE_CMD="./gradlew"
elif ! command -v gradle >/dev/null 2>&1; then
  # Fallback: locate cached gradle wrapper distribution on build host
  GRADLE_BIN="$(find "${HOME}/.gradle/wrapper/dists" "${HOME}/build-env" -path '*/bin/gradle' -type f 2>/dev/null | sort -V | tail -n 1 || true)"
  if [ -n "$GRADLE_BIN" ]; then
    GRADLE_CMD="$GRADLE_BIN"
  else
    echo "ERROR: gradle not found on build host" >&2
    exit 1
  fi
fi
echo "[voice-beta] Using Gradle: $GRADLE_CMD"
(
  cd "$ANDROID_DIR"
  USE_ALIYUN_MIRROR=1 "$GRADLE_CMD" --no-daemon :app:assembleStandardDebug :app:assembleVoiceBetaDebug
)

BETA_APK="$ANDROID_DIR/app/build/outputs/apk/voiceBeta/debug/app-voiceBeta-debug.apk"
if [ ! -f "$BETA_APK" ]; then
  echo "ERROR: Expected APK not found: $BETA_APK" >&2
  exit 1
fi

# 5. Verify EVERY .so inside the final built voiceBeta APK is 16KB aligned!
TMP_APK_CHECK="$TMP_AAR_CHECK/apk_so"
mkdir -p "$TMP_APK_CHECK"
unzip -q -o "$BETA_APK" "lib/arm64-v8a/*.so" -d "$TMP_APK_CHECK"
SO_COUNT=0
for so in "$TMP_APK_CHECK"/lib/arm64-v8a/*.so; do
  check_so_16k "$so"
  SO_COUNT=$((SO_COUNT + 1))
done
echo "[voice-beta] Verified all $SO_COUNT arm64-v8a .so files in final APK!"

cp -f "$BETA_APK" "$OUT_DIR/iFlyTerm-VoiceBeta-poc-arm64.apk"
ls -lh "$OUT_DIR/iFlyTerm-VoiceBeta-poc-arm64.apk"
