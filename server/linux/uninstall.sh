#!/usr/bin/env bash
# lynet 一键卸载脚本
#
# 用法:
#   bash uninstall.sh            卸载本机上已安装的 lynet（服务端与客户端都清理）
#   bash uninstall.sh -k         卸载但保留配置文件
set -uo pipefail

RED='\033[0;31m'; GREEN='\033[0;32m'; NC='\033[0m'
info() { echo -e "${GREEN}[lynet]${NC} $*"; }
die()  { echo -e "${RED}[lynet]${NC} $*" >&2; exit 1; }

[ "$(id -u)" -eq 0 ] || die "请以 root 身份运行: sudo bash uninstall.sh"

KEEP=0
for a in "$@"; do
  case "$a" in
    -k|--keep-config) KEEP=1 ;;
    -h|--help) sed -n '2,8p' "$0"; exit 0 ;;
    *) die "未知参数: $a" ;;
  esac
done

for svc in lynet lynet-server; do
  if systemctl list-unit-files | grep -q "^$svc.service"; then
    systemctl stop "$svc" >/dev/null 2>&1 || true
    systemctl disable "$svc" >/dev/null 2>&1 || true
    info "已停止并禁用服务 $svc"
  fi
  rm -f "/etc/systemd/system/$svc.service"
done
systemctl daemon-reload >/dev/null 2>&1 || true

# 清理可能残留的 TUN 设备
ip link delete lynet0 >/dev/null 2>&1 || true

rm -f /usr/local/bin/lynet /usr/local/bin/lynet-server
info "已删除可执行文件"

if [ "$KEEP" -eq 1 ]; then
  info "已保留配置: /etc/lynet"
else
  rm -rf /etc/lynet /var/lib/lynet
  info "已删除配置与状态数据"
fi
rm -f /etc/modules-load.d/lynet.conf

if command -v ufw >/dev/null 2>&1; then
  ufw delete allow 7788/tcp >/dev/null 2>&1 || true
  ufw delete allow 7788/udp >/dev/null 2>&1 || true
fi

info "lynet 已卸载完成"
