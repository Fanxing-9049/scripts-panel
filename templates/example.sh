#!/usr/bin/env bash
# scripts-panel 编写范本（Bash）— 符合 {{SCRIPTS_DIR}}/SPEC.md v1.0
# 用法：复制到 {{SCRIPTS_DIR}}/jobs/<id>/main.sh，chmod 755，配 job.json 后导入
set -euo pipefail

running=1
once=0
[ "${1:-}" = "--once" ] && once=1
trap 'running=0' TERM INT

ID="$(basename "$(dirname "$(readlink -f "$0")")")"
BASE="$(dirname "$(readlink -f "$0")")"
STATE="$BASE/state.txt"

log(){ echo "$(date '+%F %T') $*"; }

# 敏感变量（KEY=VALUE 每行一条，权限 600）自行加载
if [ -f "$BASE/.env" ]; then set -a; . "$BASE/.env"; set +a; fi

if [ "$once" = "1" ]; then
  exec 9>"/tmp/sp-${ID}.lock"
  if ! flock -n 9; then
    log "INFO SKIP lock busy"
    exit 0
  fi
fi

work(){
  # 一轮实际工作；出错时 log "ERROR ..." 并 return 1，退出码非 0 即失败
  local n=0
  [ -f "$STATE" ] && n=$(cat "$STATE")
  n=$((n + 1))
  echo "$n" > "$STATE"
  log "INFO tick runs=$n"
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
