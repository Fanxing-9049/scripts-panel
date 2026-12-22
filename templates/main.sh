#!/usr/bin/env bash
# scripts-panel 通配模板（Bash）
# 用法：main.sh --once  → 跑一轮就退出（cron，自动 flock 防重叠）
#       main.sh         → 前台常驻循环（process / systemd）
# 日志：只打印到 stdout/stderr，由面板 / cron / systemd 重定向到 {{SCRIPTS_DIR}}/logs/<id>.log
set -euo pipefail

running=1
once=0
[ "${1:-}" = "--once" ] && once=1
trap 'running=0' TERM INT

log(){ echo "$(date '+%F %T') $*"; }

if [ "$once" = "1" ]; then
  job="$(basename "$(dirname "$(readlink -f "$0")")")"
  exec 9>"/tmp/sp-${job}.lock"
  if ! flock -n 9; then
    log "INFO SKIP lock busy"
    exit 0
  fi
fi

work(){
  # TODO: 在这里写你的逻辑
  log "INFO tick"
}

log "INFO start"
if [ "$once" = "1" ]; then
  work
else
  while [ "$running" = "1" ]; do
    work
    sleep 60 & wait $! || true
  done
fi
log "INFO done"
