#!/usr/bin/env bash
# scripts-panel 卸载脚本：只停服务、删 unit 和二进制，不动数据目录里的脚本/日志/备份
set -euo pipefail

ROOT="${SP_ROOT:-/opt/scripts}"
case "$ROOT" in
  /*) ;;
  *) echo "SP_ROOT 必须是绝对路径: $ROOT" >&2; exit 1 ;;
esac

[ "$(id -u)" = 0 ] || { echo "请用 root 运行：sudo SP_ROOT=$ROOT bash uninstall.sh"; exit 1; }

systemctl disable --now scripts-panel 2>/dev/null || true
rm -f /etc/systemd/system/scripts-panel.service /etc/systemd/system/panel-alert@.service
systemctl daemon-reload 2>/dev/null || true
rm -f "$ROOT/bin/scripts-panel"
echo "已卸载服务与二进制；数据目录 $ROOT 保留（需要彻底清理请手动删除）。"
