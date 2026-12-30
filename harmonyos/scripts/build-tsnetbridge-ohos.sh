#!/usr/bin/env bash
set -euo pipefail

# Cross-compile android/tsnet-bridge into HarmonyOS arm64-v8a c-shared library (libtsnetbridge.so)
# using the OHOS NDK Clang bundled inside HarmonyOS Command Line Tools (musl aarch64-linux-ohos).

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
BRIDGE_DIR="${REPO_ROOT}/android/tsnet-bridge"
OUT_DIR="${REPO_ROOT}/harmonyos/entry/libs/arm64-v8a"
OUT_SO="${OUT_DIR}/libtsnetbridge.so"

find_ohos_ndk() {
  if [ -n "${OHOS_NDK_HOME:-}" ] && [ -d "${OHOS_NDK_HOME}/llvm/bin" ]; then
    echo "${OHOS_NDK_HOME}"
    return 0
  fi
  if [ -n "${OHOS_NDK_HOME:-}" ] && [ -d "${OHOS_NDK_HOME}/native/llvm/bin" ]; then
    echo "${OHOS_NDK_HOME}/native"
    return 0
  fi

  local candidates=()
  if [ -n "${OHOS_NDK_HOME:-}" ]; then
    candidates+=("${OHOS_NDK_HOME}")
  fi
  if [ -n "${HOS_SDK_HOME:-}" ]; then
    candidates+=("${HOS_SDK_HOME}")
  fi
  if [ -n "${DEVECO_SDK_HOME:-}" ]; then
    candidates+=("${DEVECO_SDK_HOME}")
  fi
  candidates+=("$HOME/ohos-sdk" "$HOME/harmonyos-sdk" "/opt/harmonyos" "/usr/local")

  for root in "${candidates[@]}"; do
    [ -d "$root" ] || continue
    local found
    found="$(find "$root" -maxdepth 6 -type f -name "clang" -path "*/native/llvm/bin/clang" 2>/dev/null | head -n 1 || true)"
    if [ -n "$found" ]; then
      dirname "$(dirname "$(dirname "$found")")"
      return 0
    fi
  done
  return 1
}

NDK_DIR="$(find_ohos_ndk || true)"
if [ -z "$NDK_DIR" ]; then
  echo "ERROR: Could not locate OHOS native NDK (native/llvm/bin/clang)." >&2
  echo "Checked OHOS_NDK_HOME=${OHOS_NDK_HOME:-} HOS_SDK_HOME=${HOS_SDK_HOME:-} DEVECO_SDK_HOME=${DEVECO_SDK_HOME:-}" >&2
  exit 1
fi

CLANG_BIN="${NDK_DIR}/llvm/bin/clang"
SYSROOT_DIR="${NDK_DIR}/sysroot"
if [ ! -x "$CLANG_BIN" ] || [ ! -d "$SYSROOT_DIR" ]; then
  echo "ERROR: Invalid OHOS NDK layout under ${NDK_DIR}" >&2
  exit 1
fi

echo "Using OHOS NDK: ${NDK_DIR}"
mkdir -p "${OUT_DIR}"

# Build a tiny wrapper script for CC because Go's CC env with spaces/flags can behave inconsistently.
CC_WRAPPER="$(mktemp /tmp/ohos-clang-XXXXXX.sh)"
trap 'rm -f "${CC_WRAPPER}"' EXIT
printf '#!/usr/bin/env bash\nexec %q --target=aarch64-linux-ohos --sysroot=%q -D__MUSL__ "$@"\n' \
  "${CLANG_BIN}" "${SYSROOT_DIR}" > "${CC_WRAPPER}"
chmod +x "${CC_WRAPPER}"

cd "${BRIDGE_DIR}"
CGO_ENABLED=1 \
GOOS=linux \
GOARCH=arm64 \
CC="${CC_WRAPPER}" \
CGO_CFLAGS="-O2 -fPIC" \
CGO_LDFLAGS="-Wl,-soname,libtsnetbridge.so -Wl,--build-id=sha1" \
go build -tags ohos -buildmode=c-shared -trimpath -ldflags="-s -w" -o "${OUT_SO}" .

# Remove generated .h beside .so so hvigor only packages clean .so binaries.
rm -f "${OUT_DIR}/libtsnetbridge.h"

ls -lh "${OUT_SO}"
file "${OUT_SO}" || true
