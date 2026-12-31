#!/usr/bin/env bash
set -euo pipefail

# iFlyTerm Zero-Trust Relay one-click installer (Debian/Ubuntu x86_64/arm64)
# Usage:
#   Direct TLS (:443):
#     sudo bash install-relay.sh --binary ./iflyterm-relay --public-host relay.example.com \
#       --tls-cert /etc/iflyterm-relay/certs/fullchain.pem --tls-key /etc/iflyterm-relay/certs/privkey.pem
#   Behind reverse proxy / Cloudflare Tunnel (127.0.0.1:18445):
#     sudo bash install-relay.sh --binary ./iflyterm-relay --public-host relay.example.com \
#       --listen 127.0.0.1:18445 --trusted-proxy-cidrs 127.0.0.1/32 --client-ip-header CF-Connecting-IP
#   With optional public Remote Web Gateway (behind Caddy HTTPS :443 -> 127.0.0.1:18447):
#     sudo bash install-relay.sh --binary ./iflyterm-relay --public-host relay.example.com \
#       --listen 127.0.0.1:18445 --trusted-proxy-cidrs 127.0.0.1/32 \
#       --web-listen 127.0.0.1:18447 --web-public-host app.example.com
#
#   Example Caddyfile snippet for the Remote Web Gateway (443 -> 127.0.0.1:18447):
#     app.example.com {
#       header Strict-Transport-Security "max-age=31536000; includeSubDomains"
#       reverse_proxy 127.0.0.1:18447 {
#         flush_interval -1
#       }
#     }

BINARY="./iflyterm-relay"
LISTEN=":443"
PUBLIC_HOST=""
TLS_CERT=""
TLS_KEY=""
TRUSTED_PROXY_CIDRS=""
CLIENT_IP_HEADER=""
ADMIN_LISTEN=""
WEB_LISTEN=""
WEB_PUBLIC_HOST=""
ISSUER_PUBKEY_FILE=""
REVOCATION_PUBKEY_FILE=""
REVOKED_FILE=""
DIRECTORY_URL=""
REVOCATIONS_URL=""
STATIC_VIP_OWNER_SUB=""

validate_exec_arg() {
  local name="$1"
  local val="$2"
  if [[ -z "$val" ]]; then
    return 0
  fi
  if [[ "$val" =~ [[:space:][:cntrl:]%\$\`\"\'\\\;] ]]; then
    echo "ERROR: unsafe characters in ${name}: value must not contain whitespace, control chars, quotes, backslash, ';', '$', backtick, or '%'" >&2
    exit 1
  fi
}

require_arg_value() {
  if [[ "$2" -lt 2 ]]; then
    echo "ERROR: missing value for $1" >&2
    exit 1
  fi
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --binary) require_arg_value "$1" "$#"; BINARY="$2"; shift 2 ;;
    --listen) require_arg_value "$1" "$#"; LISTEN="$2"; shift 2 ;;
    --public-host) require_arg_value "$1" "$#"; PUBLIC_HOST="$2"; shift 2 ;;
    --tls-cert) require_arg_value "$1" "$#"; TLS_CERT="$2"; shift 2 ;;
    --tls-key) require_arg_value "$1" "$#"; TLS_KEY="$2"; shift 2 ;;
    --trusted-proxy-cidrs) require_arg_value "$1" "$#"; TRUSTED_PROXY_CIDRS="$2"; shift 2 ;;
    --client-ip-header) require_arg_value "$1" "$#"; CLIENT_IP_HEADER="$2"; shift 2 ;;
    --admin-listen) require_arg_value "$1" "$#"; ADMIN_LISTEN="$2"; shift 2 ;;
    --web-listen) require_arg_value "$1" "$#"; WEB_LISTEN="$2"; shift 2 ;;
    --web-public-host) require_arg_value "$1" "$#"; WEB_PUBLIC_HOST="$2"; shift 2 ;;
    --issuer-pubkey-file) require_arg_value "$1" "$#"; ISSUER_PUBKEY_FILE="$2"; shift 2 ;;
    --revocation-pubkey-file) require_arg_value "$1" "$#"; REVOCATION_PUBKEY_FILE="$2"; shift 2 ;;
    --revoked-file) require_arg_value "$1" "$#"; REVOKED_FILE="$2"; shift 2 ;;
    --directory-url) require_arg_value "$1" "$#"; DIRECTORY_URL="$2"; shift 2 ;;
    --revocations-url) require_arg_value "$1" "$#"; REVOCATIONS_URL="$2"; shift 2 ;;
    --static-vip-owner-sub) require_arg_value "$1" "$#"; STATIC_VIP_OWNER_SUB="$2"; shift 2 ;;
    *) echo "Unknown arg: $1" >&2; exit 1 ;;
  esac
done

if [[ -z "$PUBLIC_HOST" ]]; then
  echo "ERROR: --public-host is required (e.g. relay.example.com)" >&2
  exit 1
fi
if [[ ( -n "$TLS_CERT" && -z "$TLS_KEY" ) || ( -z "$TLS_CERT" && -n "$TLS_KEY" ) ]]; then
  echo "ERROR: --tls-cert and --tls-key must be specified together" >&2
  exit 1
fi
if [[ ( -n "$WEB_LISTEN" && -z "$WEB_PUBLIC_HOST" ) || ( -z "$WEB_LISTEN" && -n "$WEB_PUBLIC_HOST" ) ]]; then
  echo "ERROR: --web-listen and --web-public-host must be specified together" >&2
  exit 1
fi
if [[ -n "$WEB_PUBLIC_HOST" && ( "$WEB_PUBLIC_HOST" == *"://"* || "$WEB_PUBLIC_HOST" == *"/"* ) ]]; then
  echo "ERROR: --web-public-host must be a bare host[:port] without scheme or path (e.g. app.ifly.qzz.io)" >&2
  exit 1
fi
for kv in \
  "LISTEN:${LISTEN}" \
  "PUBLIC_HOST:${PUBLIC_HOST}" \
  "TLS_CERT:${TLS_CERT}" \
  "TLS_KEY:${TLS_KEY}" \
  "TRUSTED_PROXY_CIDRS:${TRUSTED_PROXY_CIDRS}" \
  "CLIENT_IP_HEADER:${CLIENT_IP_HEADER}" \
  "ADMIN_LISTEN:${ADMIN_LISTEN}" \
  "WEB_LISTEN:${WEB_LISTEN}" \
  "WEB_PUBLIC_HOST:${WEB_PUBLIC_HOST}" \
  "ISSUER_PUBKEY_FILE:${ISSUER_PUBKEY_FILE}" \
  "REVOCATION_PUBKEY_FILE:${REVOCATION_PUBKEY_FILE}" \
  "REVOKED_FILE:${REVOKED_FILE}" \
  "DIRECTORY_URL:${DIRECTORY_URL}" \
  "REVOCATIONS_URL:${REVOCATIONS_URL}" \
  "STATIC_VIP_OWNER_SUB:${STATIC_VIP_OWNER_SUB}"; do
  validate_exec_arg "${kv%%:*}" "${kv#*:}"
done
if [[ ! -f "$BINARY" && "$BINARY" == "./iflyterm-relay" && -f "./tailterm-relay" ]]; then
  BINARY="./tailterm-relay"
fi
if [[ ! -f "$BINARY" ]]; then
  echo "ERROR: binary not found: $BINARY" >&2
  exit 1
fi

if ! id -u iflyterm >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /usr/sbin/nologin iflyterm
fi

install -d -m 0755 /opt/iflyterm-relay
install -d -m 0750 -o root -g iflyterm /etc/iflyterm-relay
install -d -m 0750 -o root -g iflyterm /etc/iflyterm-relay/certs

install -m 0755 "$BINARY" /opt/iflyterm-relay/iflyterm-relay

TOKEN_FILE="/etc/iflyterm-relay/relay.token"
LEGACY_TOKEN_FILE="/etc/tailterm-relay/relay.token"
if [[ ! -f "$TOKEN_FILE" && -f "$LEGACY_TOKEN_FILE" ]]; then
  install -m 0640 -o root -g iflyterm "$LEGACY_TOKEN_FILE" "$TOKEN_FILE"
  echo "[OK] Migrated existing relay token from $LEGACY_TOKEN_FILE to $TOKEN_FILE"
elif [[ ! -f "$TOKEN_FILE" ]]; then
  NEW_TOKEN="$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  # Create with restrictive 0640 mode BEFORE writing secret (zero world-readable window)
  install -m 0640 -o root -g iflyterm /dev/null "$TOKEN_FILE"
  cat > "$TOKEN_FILE" <<EOF
# iFlyTerm Relay access tokens (one per line; supports multi-line zero-downtime rotation + SIGHUP reload)
${NEW_TOKEN}
EOF
  echo "[OK] Generated new relay access token at $TOKEN_FILE (keep secret!)"
else
  echo "[OK] Preserved existing $TOKEN_FILE"
fi

EXTRA_ARGS=""
if [[ -n "$TLS_CERT" && -n "$TLS_KEY" ]]; then
  EXTRA_ARGS+=" --tls-cert ${TLS_CERT} --tls-key ${TLS_KEY}"
fi
if [[ -n "$TRUSTED_PROXY_CIDRS" ]]; then
  EXTRA_ARGS+=" --trusted-proxy-cidrs ${TRUSTED_PROXY_CIDRS}"
fi
if [[ -n "$CLIENT_IP_HEADER" ]]; then
  EXTRA_ARGS+=" --client-ip-header ${CLIENT_IP_HEADER}"
fi
if [[ -n "$ADMIN_LISTEN" ]]; then
  EXTRA_ARGS+=" --admin-listen ${ADMIN_LISTEN}"
fi
if [[ -n "$WEB_LISTEN" && -n "$WEB_PUBLIC_HOST" ]]; then
  EXTRA_ARGS+=" --web-listen ${WEB_LISTEN} --web-public-host ${WEB_PUBLIC_HOST}"
fi
if [[ -n "$ISSUER_PUBKEY_FILE" ]]; then
  EXTRA_ARGS+=" --issuer-pubkey-file ${ISSUER_PUBKEY_FILE}"
fi
if [[ -n "$REVOCATION_PUBKEY_FILE" ]]; then
  EXTRA_ARGS+=" --revocation-pubkey-file ${REVOCATION_PUBKEY_FILE}"
fi
if [[ -n "$REVOKED_FILE" ]]; then
  EXTRA_ARGS+=" --revoked-file ${REVOKED_FILE}"
fi
if [[ -n "$DIRECTORY_URL" ]]; then
  EXTRA_ARGS+=" --directory-url ${DIRECTORY_URL}"
fi
if [[ -n "$REVOCATIONS_URL" ]]; then
  EXTRA_ARGS+=" --revocations-url ${REVOCATIONS_URL}"
fi
if [[ -n "$STATIC_VIP_OWNER_SUB" ]]; then
  EXTRA_ARGS+=" --static-vip-owner-sub ${STATIC_VIP_OWNER_SUB}"
fi

cat > /etc/systemd/system/iflyterm-relay.service <<EOF
[Unit]
Description=iFlyTerm Zero-Trust E2EE Relay Server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=iflyterm
Group=iflyterm
WorkingDirectory=/opt/iflyterm-relay
Environment="GOMEMLIMIT=128MiB"
Environment="GOGC=50"
ExecStart=/opt/iflyterm-relay/iflyterm-relay --listen ${LISTEN} --public-host ${PUBLIC_HOST} --token-file ${TOKEN_FILE} --state-dir /var/lib/iflyterm-relay${EXTRA_ARGS} --max-tcp-conns 512 --max-tcp-per-ip 32 --max-nodes 64 --public-max-nodes 48 --max-nodes-per-ip 12 --max-sessions 128 --public-max-sessions 96 --max-sessions-per-node 8 --public-max-sessions-per-node 4 --max-sessions-per-user 6 --max-pending-per-node 4 --max-pending-per-ip 2 --pending-timeout 6s --idle-timeout 90s --binding-ttl 720h
ExecReload=/bin/kill -HUP \$MAINPID
Restart=always
RestartSec=3
LimitNOFILE=8192
MemoryHigh=160M
MemoryMax=192M
StateDirectory=iflyterm-relay
StateDirectoryMode=0750
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadOnlyPaths=/etc/iflyterm-relay

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
if systemctl list-unit-files tailterm-relay.service >/dev/null 2>&1 || systemctl is-active --quiet tailterm-relay.service; then
  systemctl disable --now tailterm-relay.service 2>/dev/null || true
  echo "[OK] Stopped & disabled legacy tailterm-relay.service to avoid port conflict"
fi
systemctl enable iflyterm-relay.service
systemctl restart iflyterm-relay.service
systemctl status --no-pager iflyterm-relay.service
