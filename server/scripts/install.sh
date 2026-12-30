#!/usr/bin/env bash
set -euo pipefail

# iFlyTerm macOS / Linux All-in-One Installer & Interactive Setup Wizard
# One-liner (Cloudflare accelerated, mainland China friendly):
#   curl -fsSL https://gh.ifly.qzz.io/iflyterm/main/server/scripts/install.sh | bash
# Local usage:
#   ./scripts/install.sh [--mode interactive|relay|tailscale|lan|none] [--invite CODE]
#                        [--bin-dir ~/.local/bin] [--port 7681] [--bind 127.0.0.1|0.0.0.0|auto]
#                        [--with-auth|--no-auth] [--allow-lan] [--no-hooks] [--no-service]
#                        [--no-firewall] [--version vX.Y.Z] [--proxy URL] [--non-interactive] [--pair]

# Keep host and repo split so raw-file proxies never double-rewrite download URLs.
# Trust model: bootstrap fetches SHA256SUMS.txt only from built-in trusted HTTPS sources
# (Cloudflare mirror gh.ifly.qzz.io first, then direct github.com); subsequent `iflyterm upgrade`
# additionally enforces Ed25519 signature verification (SHA256SUMS.txt.sig).
GH_HOST="github.com"
REPO_SLUG="kegechen/iflyterm"
DEFAULT_PRIMARY_PROXY="https://gh.ifly.qzz.io/"
PUBLIC_PROXIES=("https://gh-proxy.com/" "https://ghfast.top/")
APK_PORTAL_URL="https://gh.ifly.qzz.io/iflyterm/download/latest"

TMP_WORK_DIR=""
cleanup_tmp() {
  if [[ -n "${TMP_WORK_DIR}" && -d "${TMP_WORK_DIR}" ]]; then
    rm -rf "${TMP_WORK_DIR}"
  fi
}
trap cleanup_tmp EXIT

# Portable BSD/GNU sed XML escaper (immune to Bash 5.2+ patsub_replacement).
xml_escape() {
  printf '%s' "$1" | sed \
    -e 's/&/\&amp;/g' \
    -e 's/</\&lt;/g' \
    -e 's/>/\&gt;/g' \
    -e 's/"/\&quot;/g' \
    -e "s/'/\&apos;/g"
}

# Verify controlling terminal is actually openable (prevents ENXIO crash in Docker/non-TTY SSH).
has_tty() {
  ( : </dev/tty >/dev/tty ) 2>/dev/null
}

PROMPT_EOF="0"
prompt_tty() {
  local prompt_msg="$1"
  local out_var="$2"
  local val=""
  PROMPT_EOF="0"
  printf '%s' "${prompt_msg}" > /dev/tty
  if ! IFS= read -r val < /dev/tty; then
    PROMPT_EOF="1"
    val=""
  fi
  val="${val%$'\r'}"
  printf -v "${out_var}" '%s' "${val}"
}

normalize_proxy_prefix() {
  local raw="${1:-}"
  raw="${raw#"${raw%%[![:space:]]*}"}"
  raw="${raw%"${raw##*[![:space:]]}"}"
  if [[ -z "${raw}" ]]; then printf ''; return 0; fi
  local low
  low="$(printf '%s' "${raw}" | tr '[:upper:]' '[:lower:]')"
  if [[ "${low}" == "direct" || "${low}" == "none" || "${low}" == "off" ]]; then
    printf ''; return 0
  fi
  if [[ "${raw}" =~ [[:space:]@#\?] ]] || [[ "${raw}" =~ [[:cntrl:]] ]]; then
    echo "错误：无效的加速前缀（禁止空白、@、?、# 或控制字符）: ${raw}" >&2
    return 1
  fi
  if [[ "${low}" != https://* ]]; then
    if [[ "${low}" == *"://"* ]]; then
      echo "错误：仅支持 https:// 加速前缀: ${raw}" >&2
      return 1
    fi
    raw="https://${raw}"
  fi
  local rest="${raw#https://}"
  local host="${rest%%/*}"
  if [[ -z "${host}" ]]; then
    echo "错误：加速前缀缺少有效主机名: ${raw}" >&2
    return 1
  fi
  [[ "${raw}" == */ ]] || raw="${raw}/"
  printf '%s' "${raw}"
}

build_tier_url() {
  local prefix="$1"
  local raw_url="$2"
  if [[ -z "${prefix}" ]]; then
    printf '%s' "${raw_url}"
    return
  fi
  case "${raw_url}" in
    "${prefix}"*) printf '%s' "${raw_url}" ;;
    *)            printf '%s%s' "${prefix}" "${raw_url}" ;;
  esac
}

http_get_to_file() {
  local url="$1"
  local out="$2"
  local timeout="${3:-30}"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 10 --max-time "${timeout}" -o "${out}" "${url}"
  elif command -v wget >/dev/null 2>&1; then
    wget -q --https-only --timeout="${timeout}" -O "${out}" "${url}"
  else
    echo "错误：未找到 curl 或 wget，无法自动下载安装包。" >&2
    return 1
  fi
}

calc_sha256() {
  local f="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "${f}" | awk '{print tolower($1)}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "${f}" | awk '{print tolower($1)}'
  elif command -v openssl >/dev/null 2>&1; then
    openssl dgst -sha256 "${f}" | awk '{print tolower($NF)}'
  else
    echo "错误：系统缺少 sha256sum / shasum / openssl，无法校验安装包完整性。" >&2
    return 1
  fi
}

get_installed_version_tag() {
  local bin="$1"
  if [[ ! -x "${bin}" ]]; then return 0; fi
  local out
  out="$("${bin}" --version 2>/dev/null || true)"
  if [[ "${out}" =~ (v[0-9]+\.[0-9]+\.[0-9]+) ]]; then
    printf '%s' "${BASH_REMATCH[1]}"
  fi
}

find_tailscale_cli() {
  if command -v tailscale >/dev/null 2>&1; then
    command -v tailscale
    return 0
  fi
  for cand in "/Applications/Tailscale.app/Contents/MacOS/Tailscale" "/opt/homebrew/bin/tailscale" "/usr/local/bin/tailscale"; do
    if [[ -x "${cand}" ]]; then
      printf '%s' "${cand}"
      return 0
    fi
  done
  return 1
}

download_latest_unix_bundle() {
  if [[ "${GOOS_NAME}" != "darwin" && "${GOOS_NAME}" != "linux" ]]; then
    echo "错误：暂不支持自动下载 ${GOOS_NAME}/${GOARCH_NAME}，请前往 ${APK_PORTAL_URL} 手动下载。" >&2
    return 1
  fi
  if [[ "${GOARCH_NAME}" != "amd64" && "${GOARCH_NAME}" != "arm64" ]]; then
    echo "错误：暂不支持自动下载 ${GOOS_NAME}/${GOARCH_NAME}，请前往 ${APK_PORTAL_URL} 手动下载。" >&2
    return 1
  fi

  local cf_prefix
  cf_prefix="$(normalize_proxy_prefix "${DEFAULT_PRIMARY_PROXY}")"
  local user_prefix=""
  if [[ -n "${CUSTOM_PROXY}" ]]; then
    user_prefix="$(normalize_proxy_prefix "${CUSTOM_PROXY}")"
  elif [[ -n "${IFLYTERM_GH_PROXY:-}" ]]; then
    user_prefix="$(normalize_proxy_prefix "${IFLYTERM_GH_PROXY}")"
  fi

  local rel_base
  if [[ -n "${TARGET_VERSION}" ]]; then
    local norm_tag="${TARGET_VERSION}"
    [[ "${norm_tag}" == v* ]] || norm_tag="v${norm_tag}"
    rel_base="https://${GH_HOST}/${REPO_SLUG}/releases/download/${norm_tag}"
  else
    rel_base="https://${GH_HOST}/${REPO_SLUG}/releases/latest/download"
  fi

  TMP_WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/iflyterm-setup.XXXXXX")"
  local sums_file="${TMP_WORK_DIR}/SHA256SUMS.txt"

  echo "      正在检查最新版本..."
  # Metadata only trusts built-in Cloudflare mirror + direct GitHub (never arbitrary third-party proxies).
  local sums_ok="0"
  local p u
  for p in "${cf_prefix}" ""; do
    u="$(build_tier_url "${p}" "${rel_base}/SHA256SUMS.txt")"
    if http_get_to_file "${u}" "${sums_file}" 20 2>/dev/null && [[ -s "${sums_file}" ]]; then
      sums_ok="1"
      break
    fi
  done
  if [[ "${sums_ok}" != "1" ]]; then
    echo "错误：无法获取最新版本清单，请检查网络后重试，或访问 ${APK_PORTAL_URL} 手动下载。" >&2
    return 1
  fi

  local asset_name="" expected_hash="" release_tag=""
  local line h f
  while IFS= read -r line || [[ -n "${line}" ]]; do
    line="${line%$'\r'}"
    if [[ "${line}" =~ ^([0-9a-fA-F]{64})[[:space:]]+\*?([^[:space:]]+)$ ]]; then
      h="$(printf '%s' "${BASH_REMATCH[1]}" | tr '[:upper:]' '[:lower:]')"
      f="${BASH_REMATCH[2]}"
      if [[ "${f}" =~ ^iFlyTerm-server-(v[0-9]+\.[0-9]+\.[0-9]+)-${GOOS_NAME}-${GOARCH_NAME}\.tar\.gz$ ]]; then
        asset_name="${f}"
        expected_hash="${h}"
        release_tag="${BASH_REMATCH[1]}"
      elif [[ "${f}" =~ ^iFlyTerm-v[0-9]+\.[0-9]+\.[0-9]+-arm64-release\.apk$ ]]; then
        DOWNLOADED_APK_NAME="${f}"
      fi
    fi
  done < "${sums_file}"

  if [[ -z "${asset_name}" || -z "${expected_hash}" ]]; then
    echo "错误：未在 SHA256SUMS.txt 中找到 ${GOOS_NAME}-${GOARCH_NAME} 安装包。" >&2
    return 1
  fi

  local existing_bin="${BIN_DIR}/iflyterm"
  local cur_tag
  cur_tag="$(get_installed_version_tag "${existing_bin}")"
  if [[ "${FORCE_DOWNLOAD}" != "1" && -n "${cur_tag}" && "${cur_tag}" == "${release_tag}" ]]; then
    echo "      本机已安装最新版本 ${release_tag}，跳过重复下载。"
    SRC_BIN="${existing_bin}"
    return 0
  fi

  local raw_archive_url="https://${GH_HOST}/${REPO_SLUG}/releases/download/${release_tag}/${asset_name}"
  local archive_path="${TMP_WORK_DIR}/${asset_name}"

  # Build deduplicated archive tier list: user --proxy (if any) -> Cloudflare gh.ifly.qzz.io -> public mirrors -> direct GitHub.
  local all_prefixes=()
  local seen_list="|"
  local cand_p
  for cand_p in "${user_prefix}" "${cf_prefix}" "${PUBLIC_PROXIES[@]}"; do
    if [[ -n "${cand_p}" ]]; then
      local np
      np="$(normalize_proxy_prefix "${cand_p}")"
      if [[ -n "${np}" && "${seen_list}" != *"|${np}|"* ]]; then
        all_prefixes+=("${np}")
        seen_list="${seen_list}${np}|"
      fi
    fi
  done
  all_prefixes+=("")

  echo "      发现最新版本 ${release_tag}，正在下载 ${asset_name} ..."
  local dl_ok="0" tier_idx=0
  for p in "${all_prefixes[@]}"; do
    u="$(build_tier_url "${p}" "${raw_archive_url}")"
    rm -f "${archive_path}"
    if http_get_to_file "${u}" "${archive_path}" 180 2>/dev/null && [[ -s "${archive_path}" ]]; then
      local actual_hash
      actual_hash="$(calc_sha256 "${archive_path}")"
      if [[ "${actual_hash}" == "${expected_hash}" ]]; then
        dl_ok="1"
        break
      fi
      if [[ "${tier_idx}" -lt $(( ${#all_prefixes[@]} - 1 )) ]]; then
        echo "      [警告] 安装包校验未通过，自动切换备用线路重试..."
      fi
      rm -f "${archive_path}"
    else
      if [[ "${tier_idx}" -lt $(( ${#all_prefixes[@]} - 1 )) ]]; then
        echo "      [警告] 当前线路下载失败，自动切换备用线路重试..."
      fi
    fi
    tier_idx=$((tier_idx + 1))
  done
  if [[ "${dl_ok}" != "1" ]]; then
    echo "错误：所有下载线路均失败或未通过 SHA-256 校验 (${asset_name})，请检查网络后重试。" >&2
    return 1
  fi
  echo "      已下载并校验通过 ${asset_name}"

  DOWNLOADED_BUNDLE_DIR="${TMP_WORK_DIR}/bundle"
  mkdir -p "${DOWNLOADED_BUNDLE_DIR}"
  tar -xzf "${archive_path}" -C "${DOWNLOADED_BUNDLE_DIR}"
  if [[ ! -f "${DOWNLOADED_BUNDLE_DIR}/iflyterm" ]]; then
    echo "错误：解压后的安装包中未找到 iflyterm 可执行文件。" >&2
    return 1
  fi
  SRC_BIN="${DOWNLOADED_BUNDLE_DIR}/iflyterm"
}

configure_unix_firewall() {
  local target_port="$1"
  if [[ "${CONFIGURE_FIREWALL}" != "1" ]]; then
    echo "      已跳过防火墙配置 (--no-firewall)"
    return 0
  fi
  if [[ "${OS}" == "Darwin" ]]; then
    local fw_bin="/usr/libexec/ApplicationFirewall/socketfilterfw"
    if [[ -x "${fw_bin}" ]]; then
      local fw_state
      fw_state="$("${fw_bin}" --getglobalstate 2>/dev/null || true)"
      if printf '%s' "${fw_state}" | grep -qi "enabled"; then
        echo "      [提示] 检测到 macOS 防火墙已开启：若系统弹出「是否允许 iflyterm 接收传入网络连接」，请点「允许」。"
      fi
    fi
    return 0
  fi
  if [[ "${OS}" == "Linux" ]]; then
    if command -v ufw >/dev/null 2>&1; then
      local ufw_out="" ufw_active="0"
      if [[ "$(id -u)" -eq 0 ]]; then
        ufw_out="$(ufw status 2>/dev/null || true)"
      elif command -v sudo >/dev/null 2>&1; then
        ufw_out="$(sudo -n ufw status 2>/dev/null || true)"
      fi
      if printf '%s' "${ufw_out}" | grep -qi "Status: active"; then
        ufw_active="1"
      fi
      if [[ "${ufw_active}" == "1" ]]; then
        echo "      检测到 Linux ufw 防火墙已启用，尝试放行私网/Tailscale 访问端口 ${target_port}..."
        local ufw_ok="0"
        if [[ "$(id -u)" -eq 0 ]]; then
          if ufw allow proto tcp from 10.0.0.0/8 to any port "${target_port}" >/dev/null 2>&1 && \
             ufw allow proto tcp from 172.16.0.0/12 to any port "${target_port}" >/dev/null 2>&1 && \
             ufw allow proto tcp from 192.168.0.0/16 to any port "${target_port}" >/dev/null 2>&1 && \
             ufw allow proto tcp from 100.64.0.0/10 to any port "${target_port}" >/dev/null 2>&1; then
            ufw_ok="1"
          fi
        elif command -v sudo >/dev/null 2>&1; then
          if sudo -n ufw allow proto tcp from 10.0.0.0/8 to any port "${target_port}" >/dev/null 2>&1 && \
             sudo -n ufw allow proto tcp from 172.16.0.0/12 to any port "${target_port}" >/dev/null 2>&1 && \
             sudo -n ufw allow proto tcp from 192.168.0.0/16 to any port "${target_port}" >/dev/null 2>&1 && \
             sudo -n ufw allow proto tcp from 100.64.0.0/10 to any port "${target_port}" >/dev/null 2>&1; then
            ufw_ok="1"
          fi
        fi
        if [[ "${ufw_ok}" == "1" ]]; then
          echo "      [OK] 已通过 ufw 放行端口 ${target_port}（仅限私有局域网与 Tailscale 网段）"
        else
          echo "      [提示] 需要管理员权限放行私网端口，请手动执行（仅放行私网/Tailscale，不暴露公网）："
          echo "             for s in 192.168.0.0/16 10.0.0.0/8 172.16.0.0/12 100.64.0.0/10; do sudo ufw allow proto tcp from \"\$s\" to any port ${target_port}; done"
        fi
      elif [[ "$(id -u)" -ne 0 ]]; then
        echo "      [提示] 如本机启用了 ufw 防火墙且手机连不上，请执行（仅放行私网与 Tailscale）："
        echo "             for s in 192.168.0.0/16 10.0.0.0/8 172.16.0.0/12 100.64.0.0/10; do sudo ufw allow proto tcp from \"\$s\" to any port ${target_port}; done"
      fi
    elif command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
      echo "      [提示] 检测到 Linux firewalld 已启用，如手机无法连接请放行私网与 Tailscale 端口 ${target_port}："
      echo "             for s in 192.168.0.0/16 10.0.0.0/8 172.16.0.0/12 100.64.0.0/10; do sudo firewall-cmd --permanent --add-rich-rule=\"rule family=ipv4 source address=\$s port port=${target_port} protocol=tcp accept\"; done && sudo firewall-cmd --reload"
    fi
  fi
}

register_and_start_service() {
  local svc_bind="$1"
  local svc_no_auth="$2"
  local svc_allow_lan="$3"
  local desc="$4"

  if [[ "${INSTALL_SERVICE}" != "1" ]]; then
    echo "      已跳过后台服务注册 (--no-service)"
    return 0
  fi

  # Always stop any stray web-daemon first so switching modes (e.g. relay -> lan) never collides on port.
  "${TARGET_BIN}" web-daemon stop 2>/dev/null || true

  if [[ "${OS}" == "Darwin" ]]; then
    echo "      注册并启动 macOS LaunchAgent 后台服务 (${desc})..."
    local plist_dir="${HOME}/Library/LaunchAgents"
    local plist_path="${plist_dir}/io.qzz.ifly.term.plist"
    mkdir -p "${plist_dir}"
    local uid_num
    uid_num="$(id -u)"

    local xml_bin xml_bin_dir xml_log extra_args_xml=""
    xml_bin="$(xml_escape "${TARGET_BIN}")"
    xml_bin_dir="$(xml_escape "${BIN_DIR}")"
    xml_log="$(xml_escape "${STATE_DIR}/web-daemon.log")"
    if [[ -n "${svc_bind}" && "${svc_bind}" != "auto" ]]; then
      local xml_bind
      xml_bind="$(xml_escape "${svc_bind}")"
      extra_args_xml="${extra_args_xml}
    <string>--bind</string>
    <string>${xml_bind}</string>"
    fi
    if [[ "${svc_no_auth}" == "1" ]]; then
      extra_args_xml="${extra_args_xml}
    <string>--no-auth</string>"
    fi
    if [[ "${svc_allow_lan}" == "1" ]]; then
      extra_args_xml="${extra_args_xml}
    <string>--allow-lan</string>"
    fi

    cat > "${plist_path}" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>io.qzz.ifly.term</string>
  <key>ProgramArguments</key>
  <array>
    <string>${xml_bin}</string>
    <string>web</string>
    <string>--port</string>
    <string>${PORT}</string>${extra_args_xml}
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>AbandonProcessGroup</key>
  <true/>
  <key>ProcessType</key>
  <string>Interactive</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>${xml_bin_dir}:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
    <key>LANG</key>
    <string>en_US.UTF-8</string>
  </dict>
  <key>StandardOutPath</key>
  <string>${xml_log}</string>
  <key>StandardErrorPath</key>
  <string>${xml_log}</string>
</dict>
</plist>
EOF
    launchctl bootout "gui/${uid_num}/io.qzz.ifly.term" 2>/dev/null || true
    launchctl bootstrap "gui/${uid_num}" "${plist_path}"
    launchctl kickstart -k "gui/${uid_num}/io.qzz.ifly.term" 2>/dev/null || true
    echo "      [OK] 已启动 LaunchAgent: ${plist_path}"

  elif [[ "${OS}" == "Linux" ]] && command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then
    echo "      注册并启动 Linux systemd --user 后台服务 (${desc})..."
    local unit_dir="${XDG_CONFIG_HOME:-${HOME}/.config}/systemd/user"
    local unit_path="${unit_dir}/iflyterm.service"
    mkdir -p "${unit_dir}"

    local sd_bin="${TARGET_BIN//\\/\\\\}"
    sd_bin="${sd_bin//\"/\\\"}"
    sd_bin="${sd_bin//%/%%}"
    local sd_bin_dir="${BIN_DIR//\\/\\\\}"
    sd_bin_dir="${sd_bin_dir//\"/\\\"}"
    sd_bin_dir="${sd_bin_dir//%/%%}"
    local exec_line="\"${sd_bin}\" web --port ${PORT}"
    if [[ -n "${svc_bind}" && "${svc_bind}" != "auto" ]]; then
      exec_line="${exec_line} --bind ${svc_bind}"
    fi
    if [[ "${svc_no_auth}" == "1" ]]; then
      exec_line="${exec_line} --no-auth"
    fi
    if [[ "${svc_allow_lan}" == "1" ]]; then
      exec_line="${exec_line} --allow-lan"
    fi

    cat > "${unit_path}" <<EOF
[Unit]
Description=iFlyTerm Remote Terminal & AI Chat Daemon
After=network-online.target

[Service]
Type=simple
ExecStart=${exec_line}
Restart=on-failure
RestartSec=3
KillMode=process
Environment="PATH=${sd_bin_dir}:/usr/local/bin:/usr/bin:/bin"
Environment="LANG=C.UTF-8"

[Install]
WantedBy=default.target
EOF
    systemctl --user daemon-reload
    systemctl --user enable iflyterm.service >/dev/null 2>&1 || true
    systemctl --user restart iflyterm.service
    local cur_user="${USER:-$(id -un)}"
    if command -v loginctl >/dev/null 2>&1; then
      loginctl enable-linger "${cur_user}" 2>/dev/null || \
        echo "      [提示] 未开启 linger。如需 SSH 注销后仍保持在线，可执行: sudo loginctl enable-linger ${cur_user}"
    fi
    echo "      [OK] 已启动 systemd 用户服务: ${unit_path}"
  else
    echo "      使用内建后台守护模式启动 (${desc})..."
    local daemon_args=("web-daemon" "start" "--port" "${PORT}")
    if [[ -n "${svc_bind}" && "${svc_bind}" != "auto" ]]; then
      daemon_args+=("--bind" "${svc_bind}")
    fi
    if [[ "${svc_no_auth}" == "1" ]]; then
      daemon_args+=("--no-auth")
    fi
    if [[ "${svc_allow_lan}" == "1" ]]; then
      daemon_args+=("--allow-lan")
    fi
    LAST_DAEMON_RESTART_CMD="iflyterm ${daemon_args[*]}"
    "${TARGET_BIN}" "${daemon_args[@]}" >/dev/null
  fi

  local ready="0" st=""
  for _ in $(seq 1 24); do
    st="$("${TARGET_BIN}" relay status --json 2>/dev/null || true)"
    if [[ -n "${st}" && "${st}" != *"web daemon not running"* ]]; then
      ready="1"
      break
    fi
    sleep 0.25
  done
  if [[ "${ready}" == "1" ]]; then
    echo "      [OK] 后台服务已就绪"
  else
    echo "      [警告] 等待后台守护就绪超时（6s），如配对失败可稍后重试"
  fi
}

relay_already_logged_in() {
  local st
  st="$("${TARGET_BIN}" relay status --json 2>/dev/null || true)"
  if [[ -n "${st}" ]] && printf '%s' "${st}" | grep -q '"enabled":[[:space:]]*true' && \
     printf '%s' "${st}" | grep -qE '"connected":[[:space:]]*true|"passport_sub":[[:space:]]*"[^"]+"'; then
    return 0
  fi
  return 1
}

FLOW_BACK="0"

run_relay_flow() {
  local interactive="$1"
  FLOW_BACK="0"
  echo
  echo "==> 配置方式：官方公网加密中转（无需改防火墙）"
  register_and_start_service "127.0.0.1" "${NO_AUTH}" "0" "仅本机 127.0.0.1:${PORT} + E2EE 中转"

  if [[ -n "${INVITE_CODE}" ]]; then
    echo "      正在使用邀请码激活并生成手机配对二维码..."
    printf '%s\n' "${INVITE_CODE}" | "${TARGET_BIN}" pair --relay --invite-stdin --wait
    return 0
  fi
  if [[ "${interactive}" != "1" ]]; then
    "${TARGET_BIN}" pair --relay --wait
    return 0
  fi
  if relay_already_logged_in; then
    echo "      [OK] 检测到本机已有中转通行证，直接生成手机扫码配对二维码..."
    "${TARGET_BIN}" pair --relay --wait
    return 0
  fi

  while true; do
    echo
    echo "请选择领取官方中转通行证的方式："
    echo "  [1] 我有邀请码（输入邀请码直接激活）"
    echo "  [2] 没有邀请码，自助领取（脚本打印授权链接，点击按提示操作即可）"
    echo "  [b] 返回重新选择连接方式"
    local sub=""
    prompt_tty "请输入 [1/2/b]（直接回车默认 2）: " sub
    if [[ "${PROMPT_EOF}" == "1" ]]; then return 0; fi
    sub="$(printf '%s' "${sub}" | tr '[:upper:]' '[:lower:]')"
    [[ -n "${sub}" ]] || sub="2"
    if [[ "${sub}" == "b" ]]; then FLOW_BACK="1"; return 0; fi
    if [[ "${sub}" == "1" ]]; then
      local code=""
      prompt_tty "请输入邀请码（输入 b 返回）: " code
      if [[ "${PROMPT_EOF}" == "1" ]]; then return 0; fi
      if [[ "${code}" == "b" || "${code}" == "B" ]]; then continue; fi
      if [[ -z "${code}" ]]; then echo "邀请码不能为空，请重新输入。"; continue; fi
      if printf '%s\n' "${code}" | "${TARGET_BIN}" pair --relay --invite-stdin --wait; then
        return 0
      fi
      echo "[警告] 邀请码验证或配对未完成，可重试其他邀请码或改用自助领取。"
    elif [[ "${sub}" == "2" ]]; then
      echo
      echo "接下来终端会显示一个授权链接和二维码："
      echo "  · 请在电脑或手机浏览器打开该链接，按网页提示完成自助领取；"
      echo "  · 领取完成后这里会自动继续，并立刻弹出手机配对二维码！"
      echo
      if "${TARGET_BIN}" pair --relay --wait; then
        return 0
      fi
      echo "[警告] 自助领取或配对未完成，可重试或按 Ctrl+C 退出。"
    else
      echo "请输入 1、2 或 b。"
    fi
  done
}

run_tailscale_flow() {
  local interactive="$1"
  FLOW_BACK="0"
  echo
  echo "==> 配置方式：Tailscale 组网（不走中转，出门也能直连）"

  local ts_ip=""
  while true; do
    local ts_cli=""
    if ts_cli="$(find_tailscale_cli)"; then
      local st_json
      st_json="$("${ts_cli}" status --json 2>/dev/null || true)"
      if printf '%s' "${st_json}" | grep -q '"BackendState":[[:space:]]*"Running"'; then
        ts_ip="$("${ts_cli}" ip -4 2>/dev/null | head -n 1 | tr -d '[:space:]' || true)"
        if [[ -n "${ts_ip}" ]]; then
          echo "      [OK] 已检测到 Tailscale 在线（IP：${ts_ip}）"
          break
        fi
      fi
      echo "      [提示] 已检测到 Tailscale，但当前尚未登录或未连接。"
      echo "             请先打开 Tailscale 客户端并登录你的账号（Linux 可运行 sudo tailscale up）。"
    else
      echo "      [提示] 当前电脑尚未安装 Tailscale。"
      echo
      echo "请先在电脑上装好免费版 Tailscale（手机 App 已内置，手机端不用装）："
      echo "  · 下载地址：https://tailscale.com/download"
      if [[ "${OS}" == "Linux" ]]; then
        echo "  · Linux 一键安装命令：curl -fsSL https://tailscale.com/install.sh | sh && sudo tailscale up"
      fi
      echo "  · 安装完成后登录你的账号并确认显示已连接即可"
    fi
    if [[ "${interactive}" != "1" ]]; then
      echo "      [警告] 非交互模式下跳过等待，安装并登录 Tailscale 后重跑本脚本即可。"
      return 0
    fi
    local ans=""
    prompt_tty $'\n装好并登录后按回车重新检测（输入 b 返回重选连接方式）: ' ans
    if [[ "${PROMPT_EOF}" == "1" ]]; then return 0; fi
    if [[ "${ans}" == "b" || "${ans}" == "B" ]]; then FLOW_BACK="1"; return 0; fi
  done

  local ts_no_auth="1"
  if [[ "${NO_AUTH_EXPLICIT}" == "1" ]]; then
    ts_no_auth="${NO_AUTH}"
  fi
  # Omit --bind so iflyterm binds both 127.0.0.1 and Tailscale IP.
  register_and_start_service "auto" "${ts_no_auth}" "0" "本机 + Tailscale (${ts_ip}:${PORT})"
  configure_unix_firewall "${PORT}"
  echo
  if "${TARGET_BIN}" pair --port "${PORT}"; then
    if [[ "${interactive}" == "1" ]]; then
      local _pair_pause=""
      prompt_tty "扫码配对完成后按回车继续查看后续指引: " _pair_pause
    fi
  else
    echo "[警告] 生成 Tailscale 配对二维码返回异常，请检查上方提示。"
  fi
}

run_lan_flow() {
  local interactive="$1"
  FLOW_BACK="0"
  echo
  echo "==> 配置方式：局域网直连（同 Wi-Fi，免账号免中转）"
  echo "    [安全提示] 局域网直连采用免密私网访问，仅建议在家庭或可信私有 Wi-Fi 使用，请勿在公共/公司/校园开放 Wi-Fi 开启。"

  local selected_ip=""
  local direct_json=""
  direct_json="$("${TARGET_BIN}" pair --direct --port "${PORT}" --json 2>/dev/null || true)"
  local cand_ips=()
  local cand_count=0
  if [[ -n "${direct_json}" ]] && printf '%s' "${direct_json}" | grep -q '"selected_ip"'; then
    while IFS= read -r ip_line || [[ -n "${ip_line}" ]]; do
      if [[ -n "${ip_line}" ]]; then
        cand_ips+=("${ip_line}")
        cand_count=$((cand_count + 1))
      fi
    done < <(printf '%s\n' "${direct_json}" | sed -n 's/.*"ip":[[:space:]]*"\([0-9.]*\)".*/\1/p')
  fi

  if (( cand_count == 1 )); then
    selected_ip="${cand_ips[0]}"
    echo "      [OK] 已自动识别局域网 IP：${selected_ip}"
  elif (( cand_count > 1 )); then
    if [[ "${interactive}" == "1" ]]; then
      echo "检测到多个局域网 IP，请选择和手机在同一 Wi-Fi/局域网的那个："
      local idx=1
      for ip_item in "${cand_ips[@]}"; do
        echo "  [${idx}] ${ip_item}"
        idx=$((idx + 1))
      done
      local pick=""
      prompt_tty "请输入序号 [1-${cand_count}]（直接回车默认 1）: " pick
      if [[ "${PROMPT_EOF}" == "1" ]]; then return 0; fi
      if [[ "${pick}" =~ ^[0-9]+$ ]] && (( pick >= 1 && pick <= cand_count )); then
        selected_ip="${cand_ips[$((pick - 1))]}"
      else
        selected_ip="${cand_ips[0]}"
      fi
    else
      selected_ip="${cand_ips[0]}"
    fi
    echo "      [OK] 已选择局域网 IP：${selected_ip}"
  elif [[ "${interactive}" == "1" ]]; then
    echo "      [提示] 未自动检测到局域网私有 IP（192.168.x.x / 10.x.x.x）。"
    prompt_tty "请确认电脑已连 Wi-Fi/网线，可手动输入电脑局域网 IP（输入 b 返回）: " selected_ip
    if [[ "${PROMPT_EOF}" == "1" ]]; then return 0; fi
    if [[ "${selected_ip}" == "b" || "${selected_ip}" == "B" ]]; then FLOW_BACK="1"; return 0; fi
  fi

  register_and_start_service "0.0.0.0" "1" "1" "局域网 0.0.0.0:${PORT}（仅放行私有局域网）"
  configure_unix_firewall "${PORT}"
  echo
  if printf '%s' "${direct_json}" | grep -q '"selected_ip"'; then
    local pair_ok="0"
    if [[ -n "${selected_ip}" ]]; then
      if "${TARGET_BIN}" pair --direct --ip "${selected_ip}" --port "${PORT}"; then
        pair_ok="1"
      fi
    else
      if "${TARGET_BIN}" pair --direct --port "${PORT}"; then
        pair_ok="1"
      fi
    fi
    if [[ "${pair_ok}" == "1" ]]; then
      if [[ "${interactive}" == "1" ]]; then
        local _pair_pause=""
        prompt_tty "扫码配对完成后按回车继续查看后续指引: " _pair_pause
      fi
    else
      echo "[警告] 生成局域网直连二维码返回异常，请检查上方提示。"
    fi
  else
    echo "[警告] 当前安装的 iflyterm 版本较旧，暂不支持局域网直连（需要 v0.7.1+）。请升级后重试：iflyterm upgrade"
    [[ -n "${selected_ip}" ]] && echo "  局域网地址：http://${selected_ip}:${PORT}"
  fi
}

main() {
  BIN_DIR="${HOME}/.local/bin"
  PORT="7681"
  BIND_ADDR=""
  BIND_EXPLICIT="0"
  NO_AUTH="0"
  NO_AUTH_EXPLICIT="0"
  ALLOW_LAN="0"
  INSTALL_HOOKS="1"
  INSTALL_SERVICE="1"
  CONFIGURE_FIREWALL="1"
  RUN_PAIR="0"
  MODE=""
  INVITE_CODE=""
  TARGET_VERSION=""
  CUSTOM_PROXY=""
  FORCE_DOWNLOAD="0"
  NON_INTERACTIVE="0"
  DOWNLOADED_APK_NAME=""
  DOWNLOADED_BUNDLE_DIR=""
  LAST_DAEMON_RESTART_CMD=""

  while [[ $# -gt 0 ]]; do
    case "$1" in
      --bin-dir)
        if [[ $# -lt 2 ]]; then echo "错误：--bin-dir 缺少参数" >&2; exit 1; fi
        BIN_DIR="$2"; shift 2 ;;
      --port|-p)
        if [[ $# -lt 2 ]]; then echo "错误：--port 缺少参数" >&2; exit 1; fi
        PORT="$2"; shift 2 ;;
      --bind|-b)
        if [[ $# -lt 2 ]]; then echo "错误：--bind 缺少参数" >&2; exit 1; fi
        BIND_ADDR="$2"; BIND_EXPLICIT="1"; shift 2 ;;
      --mode|-m)
        if [[ $# -lt 2 ]]; then echo "错误：--mode 缺少参数" >&2; exit 1; fi
        MODE="$2"; shift 2 ;;
      --invite)
        if [[ $# -lt 2 ]]; then echo "错误：--invite 缺少参数" >&2; exit 1; fi
        INVITE_CODE="$2"; shift 2 ;;
      --version)
        if [[ $# -lt 2 ]]; then echo "错误：--version 缺少参数" >&2; exit 1; fi
        TARGET_VERSION="$2"; shift 2 ;;
      --proxy)
        if [[ $# -lt 2 ]]; then echo "错误：--proxy 缺少参数" >&2; exit 1; fi
        CUSTOM_PROXY="$2"; shift 2 ;;
      --with-auth)
        NO_AUTH="0"; NO_AUTH_EXPLICIT="1"; shift ;;
      --no-auth)
        NO_AUTH="1"; NO_AUTH_EXPLICIT="1"; shift ;;
      --allow-lan)
        ALLOW_LAN="1"; shift ;;
      --no-hooks)
        INSTALL_HOOKS="0"; shift ;;
      --no-service)
        INSTALL_SERVICE="0"; shift ;;
      --no-firewall)
        CONFIGURE_FIREWALL="0"; shift ;;
      --force-download)
        FORCE_DOWNLOAD="1"; shift ;;
      --non-interactive)
        NON_INTERACTIVE="1"; shift ;;
      --pair)
        RUN_PAIR="1"; shift ;;
      -h|--help)
        cat <<'EOF'
Usage: install.sh [options]
  --mode interactive|relay|tailscale|lan|none  连接配置向导模式（默认交互式选择）
  --invite CODE                                使用邀请码激活官方公网中转
  --bin-dir DIR                                安装目录（默认 ~/.local/bin）
  --port 7681                                  监听端口（默认 7681）
  --bind 127.0.0.1|0.0.0.0|auto                监听地址
  --with-auth / --no-auth                      开启或关闭本地 Token 鉴权
  --allow-lan                                  允许私网局域网 IP 访问
  --no-hooks / --no-service / --no-firewall    跳过对应步骤
  --version vX.Y.Z                             指定下载版本（默认最新版）
  --proxy URL                                  指定 HTTPS 下载加速前缀（direct 表示直连）
  --force-download                             即使本地已是最新也重新下载
  --non-interactive                            非交互模式
  --pair                                       安装后直接启动官方中转配对
EOF
        exit 0 ;;
      *)
        echo "Unknown option: $1" >&2
        exit 1 ;;
    esac
  done

  if ! [[ "${PORT}" =~ ^[0-9]+$ ]] || (( PORT < 1 || PORT > 65535 )); then
    echo "错误：--port 必须为 1..65535 之间的数字（当前值: ${PORT}）" >&2
    exit 1
  fi
  if [[ -n "${BIND_ADDR}" && "${BIND_ADDR}" != "auto" ]] && ! [[ "${BIND_ADDR}" =~ ^[0-9A-Za-z:][0-9A-Za-z._:-]*$ ]]; then
    echo "错误：--bind 参数包含非法字符（当前值: ${BIND_ADDR}）" >&2
    exit 1
  fi
  if [[ -z "${BIN_DIR}" ]] || [[ "${BIN_DIR}" == *[$'"\047`$\r\n']* ]] || [[ "${BIN_DIR}" =~ [[:cntrl:]] ]]; then
    echo "错误：--bin-dir 包含不安全字符（禁止引号、反引号、\$ 或控制字符）" >&2
    exit 1
  fi
  if [[ -n "${MODE}" ]] && ! [[ "${MODE}" =~ ^(interactive|relay|tailscale|lan|none)$ ]]; then
    echo "错误：--mode 仅支持 interactive|relay|tailscale|lan|none（当前值: ${MODE}）" >&2
    exit 1
  fi
  if [[ -n "${TARGET_VERSION}" ]] && ! [[ "${TARGET_VERSION}" =~ ^v?[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "错误：--version 格式无效（例如 v0.7.1）" >&2
    exit 1
  fi

  OS="$(uname -s)"
  ARCH_RAW="$(uname -m)"
  case "${OS}" in
    Darwin) GOOS_NAME="darwin" ;;
    Linux)  GOOS_NAME="linux" ;;
    *)      GOOS_NAME="$(printf '%s' "${OS}" | tr '[:upper:]' '[:lower:]')" ;;
  esac
  case "${ARCH_RAW}" in
    x86_64|amd64)  GOARCH_NAME="amd64" ;;
    arm64|aarch64) GOARCH_NAME="arm64" ;;
    *)             GOARCH_NAME="${ARCH_RAW}" ;;
  esac

  echo "=========================================================="
  echo "  iFlyTerm 全自动一键安装与引导向导 (${OS}/${ARCH_RAW})"
  echo "=========================================================="

  local script_dir="" bundle_dir=""
  if [[ -n "${BASH_SOURCE[0]:-}" && -f "${BASH_SOURCE[0]}" ]]; then
    script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
    bundle_dir="$(cd "${script_dir}/.." && pwd)"
  fi

  echo "[1/4] 获取并安装可执行文件到 ${BIN_DIR}"
  SRC_BIN=""
  if [[ "${FORCE_DOWNLOAD}" != "1" ]]; then
    if [[ -n "${bundle_dir}" && -f "${bundle_dir}/iflyterm" ]]; then
      SRC_BIN="${bundle_dir}/iflyterm"
    elif [[ -n "${script_dir}" && -f "${script_dir}/iflyterm" ]]; then
      SRC_BIN="${script_dir}/iflyterm"
    elif [[ -n "${bundle_dir}" && -f "${bundle_dir}/tailterm" ]]; then
      SRC_BIN="${bundle_dir}/tailterm"
    elif [[ -n "${script_dir}" && -f "${script_dir}/tailterm" ]]; then
      SRC_BIN="${script_dir}/tailterm"
    fi
  fi

  if [[ -z "${SRC_BIN}" ]]; then
    download_latest_unix_bundle
  fi

  mkdir -p "${BIN_DIR}"
  BIN_DIR="$(cd "${BIN_DIR}" && pwd)"
  TARGET_BIN="${BIN_DIR}/iflyterm"
  local src_real
  src_real="$(cd "$(dirname "${SRC_BIN}")" && pwd)/$(basename "${SRC_BIN}")"
  if [[ "${src_real}" != "${TARGET_BIN}" ]]; then
    cp "${SRC_BIN}" "${TARGET_BIN}.tmp.$$"
    chmod 755 "${TARGET_BIN}.tmp.$$"
    mv -f "${TARGET_BIN}.tmp.$$" "${TARGET_BIN}"
  else
    chmod 755 "${TARGET_BIN}"
  fi

  # Keep legacy `tailterm` symlink if missing, already a symlink, or an older iFlyTerm/TailTerm binary.
  local legacy_bin="${BIN_DIR}/tailterm"
  if [[ ! -e "${legacy_bin}" || -L "${legacy_bin}" ]]; then
    ln -sfn "${TARGET_BIN}" "${legacy_bin}"
  elif [[ -f "${legacy_bin}" && -x "${legacy_bin}" ]]; then
    if "${legacy_bin}" --help 2>&1 | grep -qiE 'iFlyTerm|TailTerm|wt-mirror'; then
      ln -sfn "${TARGET_BIN}" "${legacy_bin}"
      echo "      已将旧版 ${legacy_bin} 迁移为指向 ${TARGET_BIN} 的软链接"
    fi
  fi
  echo "      [OK] 已安装程序: ${TARGET_BIN}"

  # Strictly match Go server/fs_unix.go stateRootDir()
  if [[ -n "${IFLYTERM_STATE_DIR:-}" ]]; then
    STATE_DIR="${IFLYTERM_STATE_DIR}"
  elif [[ -n "${WT_MIRROR_STATE_DIR:-}" ]]; then
    STATE_DIR="${WT_MIRROR_STATE_DIR}"
  elif [[ "${OS}" == "Darwin" ]]; then
    STATE_DIR="${HOME}/Library/Application Support/iFlyTerm"
  else
    if [[ -n "${XDG_STATE_HOME:-}" && "${XDG_STATE_HOME}" == /* ]]; then
      STATE_DIR="${XDG_STATE_HOME}/iflyterm"
    else
      STATE_DIR="${HOME}/.local/state/iflyterm"
    fi
  fi
  mkdir -p "${STATE_DIR}"
  chmod 700 "${STATE_DIR}"

  local uninstall_saved="${STATE_DIR}/uninstall.sh"
  if [[ -n "${DOWNLOADED_BUNDLE_DIR}" && -f "${DOWNLOADED_BUNDLE_DIR}/scripts/uninstall.sh" ]]; then
    cp "${DOWNLOADED_BUNDLE_DIR}/scripts/uninstall.sh" "${uninstall_saved}" && chmod 755 "${uninstall_saved}"
  elif [[ -n "${script_dir}" && -f "${script_dir}/uninstall.sh" ]]; then
    cp "${script_dir}/uninstall.sh" "${uninstall_saved}" && chmod 755 "${uninstall_saved}"
  fi

  case ":${PATH}:" in
    *":${BIN_DIR}:"*) ;;
    *)
      local shell_name rc_file=""
      shell_name="$(basename "${SHELL:-}")"
      case "${shell_name}" in
        zsh)  rc_file="${HOME}/.zshrc" ;;
        bash)
          if [[ "${OS}" == "Darwin" && ! -f "${HOME}/.bashrc" ]]; then
            rc_file="${HOME}/.bash_profile"
          else
            rc_file="${HOME}/.bashrc"
          fi
          ;;
      esac
      if [[ -n "${rc_file}" ]]; then
        local desired_line="export PATH=\"${BIN_DIR}:\$PATH\" # iFlyTerm PATH"
        if grep -Fq '# iFlyTerm PATH' "${rc_file}" 2>/dev/null; then
          if ! grep -Fqx "${desired_line}" "${rc_file}" 2>/dev/null; then
            local tmp_rc="${rc_file}.iflyterm.tmp.$$"
            (grep -Fv '# iFlyTerm PATH' "${rc_file}" || true) > "${tmp_rc}"
            printf '%s\n' "${desired_line}" >> "${tmp_rc}"
            cat "${tmp_rc}" > "${rc_file}" && rm -f "${tmp_rc}"
            echo "      已更新 ${rc_file} 中的 iFlyTerm PATH 为 ${BIN_DIR}"
          fi
        else
          printf '\n%s\n' "${desired_line}" >> "${rc_file}"
          echo "      已自动将 ${BIN_DIR} 写入 ${rc_file}（新开终端生效）"
        fi
      else
        echo "      [提示] 请将 ${BIN_DIR} 加入你的 PATH：export PATH=\"${BIN_DIR}:\$PATH\""
      fi
      export PATH="${BIN_DIR}:${PATH}"
      ;;
  esac

  if [[ "${INSTALL_HOOKS}" == "1" ]]; then
    echo "[2/4] 配置 AI CLI 会话感知 Hook (port=${PORT})..."
    "${TARGET_BIN}" hook install --port "${PORT}" || echo "      [提示] Hook 安装跳过或部分失败，可稍后手动运行: ${TARGET_BIN} hook install --port ${PORT}"
  else
    echo "[2/4] 跳过 Hook 安装 (--no-hooks)"
  fi

  echo "[3/4] 选择并配置手机连接方式"
  local can_interact="0"
  if [[ "${NON_INTERACTIVE}" != "1" ]] && has_tty; then
    can_interact="1"
  fi

  local effective_mode="${MODE}"
  if [[ -z "${effective_mode}" ]]; then
    if [[ "${RUN_PAIR}" == "1" || -n "${INVITE_CODE}" ]]; then
      effective_mode="relay"
    elif [[ "${ALLOW_LAN}" == "1" ]]; then
      effective_mode="lan"
    elif [[ "${BIND_EXPLICIT}" == "1" || "${NO_AUTH_EXPLICIT}" == "1" || "${can_interact}" != "1" ]]; then
      effective_mode="none"
    else
      effective_mode="interactive"
    fi
  fi

  if [[ "${effective_mode}" == "interactive" ]]; then
    while true; do
      echo
      echo "=========================================================="
      echo "  请选择手机连接这台电脑的方式（输入数字后按回车）"
      echo "=========================================================="
      echo
      echo "  [1] 官方公网加密中转（最省心，推荐）"
      echo "      · 简介：出门用 4G/5G 也能随时连电脑，全程端到端加密"
      echo "      · 依赖：无需配网络和防火墙；首次用邀请码或自助领取通行证"
      echo
      echo "  [2] Tailscale 组网（不走中转，出门也能直连）"
      echo "      · 简介：4G/5G 跨网直连电脑，流量完全不经过第三方中转"
      echo "      · 依赖：电脑需安装并登录免费 Tailscale（手机 App 已内置，免装）"
      echo
      echo "  [3] 局域网直连（不走中转，零账号依赖）"
      echo "      · 简介：延迟最低，不需要任何账号或第三方软件（仅建议家庭/可信私网）"
      echo "      · 依赖：手机和电脑必须在同一个 Wi-Fi / 内网下"
      echo
      echo "  [0] 暂不配对（仅启动本机服务，稍后再配对）"
      echo
      local choice=""
      prompt_tty "请输入选项 [1/2/3/0]（直接回车默认 1）: " choice
      if [[ "${PROMPT_EOF}" == "1" ]]; then break; fi
      [[ -n "${choice}" ]] || choice="1"

      FLOW_BACK="0"
      case "${choice}" in
        1) run_relay_flow "1" ;;
        2) run_tailscale_flow "1" ;;
        3) run_lan_flow "1" ;;
        0) register_and_start_service "127.0.0.1" "${NO_AUTH}" "0" "仅本机 127.0.0.1:${PORT}" ;;
        *) echo "无效选项：${choice}，请输入 1、2、3 或 0。"; FLOW_BACK="1" ;;
      esac
      if [[ "${FLOW_BACK}" != "1" ]]; then
        break
      fi
    done
  elif [[ "${effective_mode}" == "relay" ]]; then
    run_relay_flow "${can_interact}"
  elif [[ "${effective_mode}" == "tailscale" ]]; then
    run_tailscale_flow "${can_interact}"
  elif [[ "${effective_mode}" == "lan" ]]; then
    run_lan_flow "${can_interact}"
  else
    local svc_bind="${BIND_ADDR:-127.0.0.1}"
    register_and_start_service "${svc_bind}" "${NO_AUTH}" "${ALLOW_LAN}" "${svc_bind}:${PORT}"
    if [[ "${svc_bind}" != "127.0.0.1" && "${svc_bind}" != "localhost" ]]; then
      configure_unix_firewall "${PORT}"
    fi
  fi

  echo
  echo "[4/4] 全部就绪！你可以在浏览器或手机 App 中继续对话："
  echo "=========================================================="
  local web_urls_out=""
  if [[ "${INSTALL_SERVICE}" == "1" && -x "${TARGET_BIN}" ]]; then
    web_urls_out="$("${TARGET_BIN}" url --no-token 2>/dev/null || true)"
  fi
  if [[ -n "${web_urls_out}" ]]; then
    echo "  在浏览器中继续对话（免装手机 App 也可直接使用）："
    while IFS= read -r _url_line; do
      [[ -n "${_url_line}" ]] && echo "  ${_url_line}"
    done <<< "${web_urls_out}"
    echo "    一键打开浏览器：iflyterm url --open"
    echo
  else
    echo "  浏览器对话模式（免装 App）：运行 iflyterm url 查看链接，或 iflyterm url --open 一键打开"
    echo
  fi
  if [[ -n "${DOWNLOADED_APK_NAME}" ]]; then
    echo "  1. 还没装手机 App？下载安装 APK：${APK_PORTAL_URL}/${DOWNLOADED_APK_NAME}"
  else
    echo "  1. 还没装手机 App？前往下载最新版 APK：${APK_PORTAL_URL}"
  fi
  echo "  2. 日常在终端中使用：运行 iflyterm run 启动可同步到浏览器与手机的终端"
  echo
  if [[ "${INSTALL_SERVICE}" == "1" ]]; then
    echo "  后台服务管理（已静默在后台运行，关掉当前终端也不会停服务）："
    echo "    查看链接/打开： iflyterm url  /  iflyterm url --open"
    echo "    查看状态：      iflyterm web-daemon status"
    if [[ "${OS}" == "Darwin" ]]; then
      echo "    停止/关闭服务： launchctl bootout gui/\$(id -u)/io.qzz.ifly.term"
      echo "    重新启动服务：  launchctl kickstart -k gui/\$(id -u)/io.qzz.ifly.term"
    elif [[ "${OS}" == "Linux" ]] && command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then
      echo "    停止/关闭服务： systemctl --user stop iflyterm.service"
      echo "    重新启动服务：  systemctl --user restart iflyterm.service"
      echo "    禁用开机自启：  systemctl --user disable iflyterm.service"
    else
      local restart_cmd="${LAST_DAEMON_RESTART_CMD:-iflyterm web-daemon start --port ${PORT}}"
      echo "    停止/关闭服务： iflyterm web-daemon stop"
      echo "    重新启动服务：  iflyterm web-daemon stop && ${restart_cmd}"
    fi
  else
    echo "  后台服务管理（本次已通过 --no-service 跳过自动注册）："
    echo "    手动启动服务：  iflyterm web-daemon start --port ${PORT}"
    echo "    停止/关闭服务： iflyterm web-daemon stop"
  fi
  if [[ -f "${uninstall_saved}" ]]; then
    echo "    一键无痕卸载：  \"${uninstall_saved}\""
    echo "    彻底清除数据：  \"${uninstall_saved}\" --purge"
  fi
  echo
  echo "  重新扫码 / 切换方式："
  echo "    iflyterm pair --relay --wait   # 官方公网加密中转扫码"
  echo "    iflyterm pair                  # Tailscale 组网扫码"
  echo "    iflyterm pair --direct         # 局域网直连扫码"
  echo "=========================================================="
}

main "$@"
