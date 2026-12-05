#!/usr/bin/env bash
# lynet - one-command installer for Linux (server or client).
# Downloads the latest release binary from GitHub and configures systemd.
#
# Install a server (one command):
#   curl -fsSL https://raw.githubusercontent.com/yztcsn/lynet/main/install.sh | sudo bash -s -- -role server
# Install a client (one command, uses the public heartbeat server by default):
#   curl -fsSL https://raw.githubusercontent.com/yztcsn/lynet/main/install.sh | sudo bash -s -- -role client
# Join a specific server:
#   curl -fsSL https://raw.githubusercontent.com/yztcsn/lynet/main/install.sh | sudo bash -s -- -role client -s 1.2.3.4
#
# Other options: -k/--secret SECRET  -n/--name NAME  -p/--port PORT  -a/--advertise IP
set -euo pipefail

REPO="yztcsn/lynet"
DL_BASE="https://github.com/${REPO}/releases/latest/download"
PREFIX=/usr/local/bin
ETC=/etc/lynet
LIB=/var/lib/lynet
DEFAULT_SERVER="203.0.113.100"
DEFAULT_PORT=7788

RED='\033[0;31m'; GREEN='\033[0;32m'; YELLOW='\033[1;33m'; NC='\033[0m'
info() { echo -e "${GREEN}[lynet]${NC} $*"; }
warn() { echo -e "${YELLOW}[lynet]${NC} $*"; }
die()  { echo -e "${RED}[lynet]${NC} $*" >&2; exit 1; }

usage() { sed -n '2,13p' "$0"; }

[ "$(id -u)" -eq 0 ] || die "Run as root: curl ... | sudo bash -s -- -role <server|client>"

command -v tar >/dev/null 2>&1 || die "tar is required"
command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1 || die "curl or wget is required"

ROLE=""; SERVER=""; SECRET=""; NAME=""; MODE=""; PORT="$DEFAULT_PORT"; ADVERTISE=""
while [ $# -gt 0 ]; do
  case "$1" in
    -role|--role) ROLE="$2"; shift ;;
    server|srv)   ROLE=server ;;
    client|cli)   ROLE=client ;;
    -s|--server)  SERVER="$2"; shift ;;
    -k|--secret)  SECRET="$2"; shift ;;
    -n|--name)    NAME="$2"; shift ;;
    -m|--mode)    MODE="$2"; shift ;;
    -p|--port)    PORT="$2"; shift ;;
    -a|--advertise) ADVERTISE="$2"; shift ;;
    -h|--help)    usage; exit 0 ;;
    *) die "Unknown argument: $1" ;;
  esac
  shift
done

arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo amd64 ;;
    aarch64|arm64) echo arm64 ;;
    *) die "Unsupported architecture: $(uname -m)" ;;
  esac
}

download_bin() { # $1 = lynet | lynet-server ; echoes extracted binary path
  local kind="$1" a url tmp
  a=$(arch)
  tmp=$(mktemp -d)
  if [ "$kind" = "lynet-server" ]; then
    url="${DL_BASE}/lynet-server-linux-${a}.tar.gz"
  else
    url="${DL_BASE}/lynet-client-linux-${a}.tar.gz"
  fi
  info "Downloading latest ${kind} (linux-${a}) from GitHub ..."
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 --connect-timeout 10 "$url" -o "$tmp/pkg.tar.gz" || die "Download failed: $url"
  else
    wget -q -O "$tmp/pkg.tar.gz" "$url" || die "Download failed: $url"
  fi
  tar -xzf "$tmp/pkg.tar.gz" -C "$tmp" || die "Extract failed"
  [ -f "$tmp/$kind" ] || die "Archive does not contain $kind"
  chmod 0755 "$tmp/$kind"
  echo "$tmp/$kind"
}

install_kernel_hints() {
  if [ ! -e /dev/net/tun ]; then
    modprobe tun 2>/dev/null || true
    mkdir -p /dev/net
    [ -e /dev/net/tun ] || mknod /dev/net/tun c 10 200 2>/dev/null || true
    chmod 600 /dev/net/tun 2>/dev/null || true
  fi
  echo "tun" > /etc/modules-load.d/lynet.conf 2>/dev/null || true
}

firewall_open() { # $1 = tcp|udp  $2 = port
  local proto="$1" port="$2"
  if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -qi active; then
    ufw allow "$port/$proto" >/dev/null 2>&1 || true
  fi
  if command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
    firewall-cmd --permanent --add-port="$port/$proto" >/dev/null 2>&1 || true
    firewall-cmd --reload >/dev/null 2>&1 || true
  fi
  if command -v iptables >/dev/null 2>&1; then
    iptables -C INPUT -p "$proto" --dport "$port" -j ACCEPT 2>/dev/null || \
      iptables -I INPUT -p "$proto" --dport "$port" -j ACCEPT 2>/dev/null || true
  fi
}

tune_udp() {
  [ -f /etc/sysctl.d/99-lynet.conf ] && return 0
  cat >/etc/sysctl.d/99-lynet.conf <<'EOF'
net.core.rmem_max=67108864
net.core.wmem_max=67108864
net.core.rmem_default=8388608
net.core.wmem_default=8388608
net.ipv4.udp_rmem_min=8388608
net.ipv4.udp_wmem_min=8388608
EOF
  sysctl -q -p /etc/sysctl.d/99-lynet.conf || warn "sysctl tuning skipped (throughput may be lower)"
}

install_server() {
  local bin
  bin=$(download_bin lynet-server)
  info "Installing lynet server ..."
  install -m 0755 "$bin" "$PREFIX/lynet-server"
  if [ ! -x "$PREFIX/lynet" ]; then
    cat > "$PREFIX/lynet" <<'SHIM'
#!/bin/sh
echo "This host runs the lynet server; no client is installed."
echo "Use: lynet-server status | nodes | restart | logs"
SHIM
    chmod 0755 "$PREFIX/lynet"
  fi
  mkdir -p "$ETC" "$LIB"

  if [ -z "$SECRET" ]; then
    if [ -f "$ETC/server.json" ]; then
      SECRET=$(sed -n 's/.*"secret": *"\([^"]*\)".*/\1/p' "$ETC/server.json" | head -1)
      info "Reusing existing network secret"
    else
      SECRET=$(head -c 24 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 24)
      info "Generated network secret: $SECRET"
    fi
  fi
  EXIST_ADV=""
  [ -f "$ETC/server.json" ] && EXIST_ADV=$(sed -n 's/.*"advertise": *"\([^"]*\)".*/\1/p' "$ETC/server.json" | head -1)
  ADV="${ADVERTISE:-$EXIST_ADV}"

  cat > "$ETC/server.json" <<EOF
{
  "secret": "$SECRET",
  "listen": "0.0.0.0:$PORT",
  "cidr": "10.88.0.0/16",
  "advertise": "$ADV",
  "admin_listen": "0.0.0.0:19999",
  "state_path": "$LIB/state.json"
}
EOF
  chmod 600 "$ETC/server.json"

  cat > /etc/systemd/system/lynet-server.service <<EOF
[Unit]
Description=lynet coordination server
After=network-online.target
Wants=network-online.target
[Service]
Type=simple
ExecStart=$PREFIX/lynet-server -config $ETC/server.json
Restart=always
RestartSec=3
TimeoutStopSec=10
LimitNOFILE=65535
[Install]
WantedBy=multi-user.target
EOF
  tune_udp
  systemctl daemon-reload
  systemctl enable lynet-server >/dev/null 2>&1 || true
  systemctl restart lynet-server
  firewall_open tcp "$PORT"
  firewall_open udp "$PORT"
  firewall_open tcp 19999
  sleep 1
  systemctl is-active --quiet lynet-server || die "Server failed to start; check: journalctl -u lynet-server -n 50"
  local pubip
  pubip=$(curl -s -m 5 https://api.ipify.org 2>/dev/null || hostname -I | awk '{print $1}')
  info "Server installed."
  echo
  echo "  Web admin : http://$pubip:19999  (create admin account on first open)"
  echo "  Node port : $pubip:$PORT"
  echo "  Secret    : $SECRET"
  echo
  echo "  On each client run:"
  echo "  curl -fsSL https://raw.githubusercontent.com/${REPO}/main/install.sh | sudo bash -s -- -role client"
  echo
}

install_client() {
  local bin
  bin=$(download_bin lynet)
  info "Installing lynet client ..."
  install -m 0755 "$bin" "$PREFIX/lynet"
  mkdir -p "$ETC"

  if [ -z "$SERVER" ] && [ -f "$ETC/lynet.json" ]; then
    SERVER=$(sed -n 's/.*"server": *"\([^"]*\)".*/\1/p' "$ETC/lynet.json" | head -1)
  fi
  [ -n "$SERVER" ] || SERVER="$DEFAULT_SERVER"
  case "$SERVER" in
    *:*) : ;;
    *)   SERVER="$SERVER:$PORT" ;;
  esac

  if [ -z "$SECRET" ] && [ -f "$ETC/lynet.json" ]; then
    SECRET=$(sed -n 's/.*"secret": *"\([^"]*\)".*/\1/p' "$ETC/lynet.json" | head -1)
  fi
  if [ -z "$SECRET" ]; then
    info "Fetching network config from $SERVER ..."
    local join=""
    if command -v curl >/dev/null 2>&1; then
      join=$(curl -fsS -m 10 "http://$SERVER/api/join" 2>/dev/null || true)
    else
      join=$(wget -q -T 10 -O - "http://$SERVER/api/join" 2>/dev/null || true)
    fi
    SECRET=$(printf '%s' "$join" | sed -n 's/.*"secret": *"\([^"]*\)".*/\1/p')
    [ -n "$SECRET" ] || die "Could not fetch secret from $SERVER (open_join disabled?). Use -k SECRET."
    info "Network secret received."
  fi
  [ -n "$NAME" ] || NAME=$(hostname)
  [ -n "$MODE" ] || MODE=tun

  install_kernel_hints
  "$PREFIX/lynet" -config "$ETC/lynet.json" init -server "$SERVER" -secret "$SECRET" -name "$NAME" -mode "$MODE" || true

  cat > /etc/systemd/system/lynet.service <<EOF
[Unit]
Description=lynet virtual LAN client
After=network-online.target
Wants=network-online.target
[Service]
Type=simple
ExecStart=$PREFIX/lynet -config $ETC/lynet.json run
Restart=always
RestartSec=3
TimeoutStopSec=10
LimitNOFILE=65535
[Install]
WantedBy=multi-user.target
EOF
  tune_udp
  systemctl daemon-reload
  systemctl enable lynet >/dev/null 2>&1 || true
  systemctl restart lynet
  firewall_open udp 7789 || true
  sleep 2
  systemctl is-active --quiet lynet || warn "Client did not start; check: journalctl -u lynet -n 50"
  info "Client installed."
  echo
  echo "  Server   : $SERVER"
  echo "  Node name: $NAME"
  echo "  Commands : lynet status | lynet peers | lynet links | lynet join <segment>"
  echo
}

if [ -z "$ROLE" ]; then
  if [ -t 0 ]; then
    echo "Select role:"; echo "  1) server"; echo "  2) client"
    read -rp "Enter [1/2]: " sel
    case "$sel" in 1) ROLE=server ;; 2) ROLE=client ;; *) die "Invalid selection" ;; esac
  else
    info "No -role given; defaulting to client."
    ROLE=client
  fi
fi

if [ "$ROLE" = "server" ]; then install_server; else install_client; fi
