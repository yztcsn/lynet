#!/usr/bin/env bash
# lynet 一键安装脚本（服务端 / Linux 客户端）
#
# 用法:
#   bash install.sh                 交互式选择安装角色
#   bash install.sh client -s <服务器IP>        # 只需服务器地址，其余全自动
#   bash install.sh server [-p 7788] [-k 网络密钥]
#
# 安装完成后使用: lynet start | lynet stop | lynet restart | lynet status | lynet peers
set -euo pipefail

PREFIX=/usr/local/bin
ETC=/etc/lynet
LIB=/var/lib/lynet
SRC_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

RED='\033[0;31m'; GREEN='\033[0;32m'; YELLOW='\033[1;33m'; NC='\033[0m'
info()  { echo -e "${GREEN}[lynet]${NC} $*"; }
warn()  { echo -e "${YELLOW}[lynet]${NC} $*"; }
die()   { echo -e "${RED}[lynet]${NC} $*" >&2; exit 1; }

[ "$(id -u)" -eq 0 ] || die "请以 root 身份运行: sudo bash install.sh"

ROLE=""
SERVER=""
SECRET=""
NAME=""
MODE=""
PORT="7788"
ADVERTISE=""

while [ $# -gt 0 ]; do
  case "$1" in
    server|srv) ROLE=server ;;
    client)     ROLE=client ;;
    -s|--server) SERVER="$2"; shift ;;
    -k|--secret) SECRET="$2"; shift ;;
    -n|--name)   NAME="$2"; shift ;;
    -m|--mode)   MODE="$2"; shift ;;
    -p|--port)   PORT="$2"; shift ;;
    -a|--advertise) ADVERTISE="$2"; shift ;;
    -h|--help)   sed -n '2,12p' "$0"; exit 0 ;;
    *) die "未知参数: $1" ;;
  esac
  shift
done

arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo amd64 ;;
    aarch64|arm64) echo arm64 ;;
    *) die "不支持的架构: $(uname -m)" ;;
  esac
}

find_bin() { # $1=lynet|lynet-server
  local a; a=$(arch)
  for p in "$SRC_DIR/$1-linux-$a" "$SRC_DIR/bin/$1-linux-$a" "$SRC_DIR/$1"; do
    [ -f "$p" ] && { echo "$p"; return 0; }
  done
  return 1
}

build_bin() { # 没有预编译二进制时尝试用本机 go 构建
  local out="$1"
  command -v go >/dev/null 2>&1 || return 1
  info "未找到预编译二进制，尝试用本地 Go 构建 $out ..."
  if [ "$out" = "lynet-server" ]; then
    (cd "$SRC_DIR" && go build -o "/tmp/$out" ./cmd/lynet-server)
  else
    (cd "$SRC_DIR" && go build -o "/tmp/$out" ./cmd/lynet)
  fi
  cp "/tmp/$out" "$SRC_DIR/$out" && chmod +x "$SRC_DIR/$out"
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

firewall_open() { # $1=tcp|udp $2=port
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

install_server() {
  info "开始安装 lynet 服务端 ..."
  local bin
  bin=$(find_bin lynet-server) || { build_bin lynet-server && bin=$(find_bin lynet-server); } || die "缺少 lynet-server 二进制"
  install -m 0755 "$bin" "$PREFIX/lynet-server"
  # 本机若有 lynet 客户端命令则不覆盖；否则放一个提示壳，避免误用客户端命令
  if [ ! -x "$PREFIX/lynet" ]; then
    cat > "$PREFIX/lynet" <<'SHIM'
#!/bin/sh
echo "本机运行的是 lynet 服务端，没有安装客户端。"
echo
echo "请使用："
echo "  lynet-server status     服务状态 + 在线节点"
echo "  lynet-server nodes      节点列表"
echo "  lynet-server restart    重启服务"
echo "  lynet-server logs       查看日志"
echo
echo "Web 管理界面: http://<服务器公网IP>:19999"
SHIM
    chmod 0755 "$PREFIX/lynet"
  fi
  mkdir -p "$ETC" "$LIB"

  if [ -z "$SECRET" ]; then
    if [ -f "$ETC/server.json" ]; then
      SECRET=$(sed -n 's/.*"secret": *"\([^"]*\)".*/\1/p' "$ETC/server.json" | head -1)
      info "沿用已有网络密钥"
    else
      SECRET=$(head -c 24 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 24)
      info "已生成网络密钥: $SECRET"
    fi
  fi

  EXIST_ADV=""
  if [ -f "$ETC/server.json" ]; then
    EXIST_ADV=$(sed -n 's/.*"advertise": *"\([^"]*\)".*/\1/p' "$ETC/server.json" | head -1)
  fi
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

  # 大吞吐必需：默认 UDP 缓冲太小（rmem_default 208KB），隧道突发会直接丢包
  cat >/etc/sysctl.d/99-lynet.conf <<'EOF'
net.core.rmem_max=67108864
net.core.wmem_max=67108864
net.core.rmem_default=8388608
net.core.wmem_default=8388608
net.ipv4.udp_rmem_min=8388608
net.ipv4.udp_wmem_min=8388608
EOF
  sysctl -q -p /etc/sysctl.d/99-lynet.conf || warn "写入 sysctl 调优失败（不影响运行，但吞吐会偏低）"

  systemctl daemon-reload
  systemctl enable lynet-server >/dev/null 2>&1
  systemctl restart lynet-server
  firewall_open tcp "$PORT"
  firewall_open udp "$PORT"
  firewall_open tcp 19999

  sleep 1
  systemctl is-active --quiet lynet-server || die "服务端启动失败，请执行 journalctl -u lynet-server -n 50 查看"
  local pubip
  pubip=$(curl -s -m 5 https://api.ipify.org 2>/dev/null || hostname -I | awk '{print $1}')
  info "服务端安装完成"
  echo
  echo "  Web 管理 : http://$pubip:19999  （首次打开时创建管理员账户）"
  echo "  节点端口 : $pubip:$PORT"
  echo "  网络密钥 : $SECRET"
  echo
  echo "  在其它机器上安装客户端:"
  echo "  bash install.sh client -s $pubip        # 客户端只需服务器地址"
  echo
  echo "  服务管理: lynet-server 由 systemd 托管 (systemctl status lynet-server)"
}

install_client() {
  info "开始安装 lynet 客户端 ..."
  local bin
  bin=$(find_bin lynet) || { build_bin lynet && bin=$(find_bin lynet); } || die "缺少 lynet 二进制"
  install -m 0755 "$bin" "$PREFIX/lynet"
  mkdir -p "$ETC"

  if [ -z "$SERVER" ] && [ -f "$ETC/lynet.json" ]; then
    SERVER=$(sed -n 's/.*"server": *"\([^"]*\)".*/\1/p' "$ETC/lynet.json" | head -1)
  fi
  [ -n "$SERVER" ] || die "请用 -s 指定服务器地址，如 -s 1.2.3.4"
  # 只给 IP 时自动补默认端口
  case "$SERVER" in
    *:*) : ;;
    *)   SERVER="$SERVER:$PORT" ;;
  esac

  # 网络密钥：命令行没给、也没旧配置时，向服务器自动领取
  if [ -z "$SECRET" ] && [ -f "$ETC/lynet.json" ]; then
    SECRET=$(sed -n 's/.*"secret": *"\([^"]*\)".*/\1/p' "$ETC/lynet.json" | head -1)
  fi
  if [ -z "$SECRET" ]; then
    info "正在向 $SERVER 自动获取网络配置 ..."
    local join
    if command -v curl >/dev/null 2>&1; then
      join=$(curl -fsS -m 10 "http://$SERVER/api/join" 2>/dev/null || true)
    elif command -v wget >/dev/null 2>&1; then
      join=$(wget -q -T 10 -O - "http://$SERVER/api/join" 2>/dev/null || true)
    else
      die "缺少 curl 或 wget，无法自动获取密钥；请用 -k 手动指定网络密钥"
    fi
    SECRET=$(printf '%s' "$join" | sed -n 's/.*"secret": *"\([^"]*\)".*/\1/p')
    [ -n "$SECRET" ] || die "无法从 $SERVER 自动获取密钥（服务端可能关闭了 open_join），请用 -k <密钥> 手动指定"
    info "已自动获取网络密钥"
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

  # 客户端同样需要大 UDP 缓冲（Linux 转 Windows 方向尤其明显）
  if [ ! -f /etc/sysctl.d/99-lynet.conf ]; then
    cat >/etc/sysctl.d/99-lynet.conf <<'EOF'
net.core.rmem_max=67108864
net.core.wmem_max=67108864
net.core.rmem_default=8388608
net.core.wmem_default=8388608
net.ipv4.udp_rmem_min=8388608
net.ipv4.udp_wmem_min=8388608
EOF
    sysctl -q -p /etc/sysctl.d/99-lynet.conf || warn "写入 sysctl 调优失败（不影响运行，但吞吐会偏低）"
  fi

  systemctl daemon-reload
  systemctl enable lynet >/dev/null 2>&1
  systemctl restart lynet
  firewall_open udp 7789 >/dev/null 2>&1 || true
  sleep 2
  systemctl is-active --quiet lynet || warn "客户端未启动成功，请执行 journalctl -u lynet -n 50 查看"

  info "客户端安装完成"
  echo
  echo "  服务器   : $SERVER"
  echo "  节点名称 : $NAME（默认取主机名）"
  echo "  运行模式 : $MODE"
  echo "  管理命令 : lynet start | lynet stop | lynet restart | lynet status | lynet peers"
  echo
}

if [ -z "$ROLE" ]; then
  if [ -t 0 ]; then
    echo "请选择安装角色:"
    echo "  1) 服务端（公网协调服务器）"
    echo "  2) 客户端（加入虚拟局域网）"
    read -rp "请输入序号 [1/2]: " sel
    case "$sel" in
      1) ROLE=server ;;
      2) ROLE=client ;;
      *) die "无效选择" ;;
    esac
  else
    ROLE=client
  fi
fi

if [ "$ROLE" = "server" ]; then
  install_server
else
  install_client
fi
