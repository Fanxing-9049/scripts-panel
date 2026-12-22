#!/usr/bin/env bash
# scripts-panel 安装脚本（空环境，不含任何脚本）
# 用法：sudo bash install.sh
# 可选环境变量：SP_ROOT（默认 /opt/scripts）、SP_PORT（默认 8799）、SP_NO_SERVICE=1（只铺文件不装 systemd）
set -euo pipefail

ROOT="${SP_ROOT:-/opt/scripts}"
PORT="${SP_PORT:-8799}"
NO_SERVICE="${SP_NO_SERVICE:-0}"
HERE="$(cd "$(dirname "$0")" && pwd)"

case "$ROOT" in
  /*) ;;
  *) echo "SP_ROOT 必须是绝对路径: $ROOT" >&2; exit 1 ;;
esac
case "$PORT" in
  ''|*[!0-9]*) echo "SP_PORT 必须是数字: $PORT" >&2; exit 1 ;;
esac
if [ "$PORT" -lt 1 ] || [ "$PORT" -gt 65535 ]; then
  echo "SP_PORT 超出范围: $PORT" >&2
  exit 1
fi
if [ "$NO_SERVICE" != "1" ]; then
  [ "$(id -u)" = 0 ] || { echo "安装 systemd 服务需要 root：sudo bash install.sh（或 SP_NO_SERVICE=1 仅铺文件）"; exit 1; }
fi

TMPBIN=""
trap 'rm -f "${TMPBIN:-}"' EXIT

esc_sed() { printf '%s' "$1" | sed -e 's/[\\&|]/\\&/g'; }
ROOT_ESC="$(esc_sed "$ROOT")"
PORT_ESC="$(esc_sed "$PORT")"
render_file() {
  local src="$1" dst="$2"
  sed -e "s|{{SCRIPTS_DIR}}|$ROOT_ESC|g" \
      -e "s|{{PORT}}|$PORT_ESC|g" \
      -e "s|/opt/scripts|$ROOT_ESC|g" \
      "$src" > "$dst"
}

echo "== 目录：$ROOT"
mkdir -p "$ROOT"/{jobs,logs,trash,backups,templates,bin}
chmod 755 "$ROOT" "$ROOT/jobs" "$ROOT/logs" "$ROOT/trash" "$ROOT/backups" "$ROOT/templates" "$ROOT/bin"

if [ -d "$HERE/templates" ]; then
  for f in "$HERE"/templates/*; do
    [ -f "$f" ] || continue
    out="$ROOT/templates/$(basename "$f")"
    render_file "$f" "$out"
    case "$(basename "$f")" in
      *.py|*.sh) chmod 755 "$out" ;;
      *) chmod 644 "$out" ;;
    esac
  done
fi

SPEC_SRC=""
if [ -f "$HERE/SPEC.md" ]; then
  SPEC_SRC="$HERE/SPEC.md"
elif [ -f "$HERE/docs/SPEC.md" ]; then
  SPEC_SRC="$HERE/docs/SPEC.md"
fi
if [ -n "$SPEC_SRC" ]; then
  render_file "$SPEC_SRC" "$ROOT/SPEC.md"
  chmod 644 "$ROOT/SPEC.md"
fi

echo "== 二进制"
HERE_REAL="$(cd "$HERE" && pwd -P)"
ROOT_REAL="$(cd "$ROOT" && pwd -P)"
if [ -x "$HERE/bin/scripts-panel" ] && [ "$HERE_REAL" != "$ROOT_REAL" ]; then
  install -m 755 "$HERE/bin/scripts-panel" "$ROOT/bin/scripts-panel"
elif [ -x "$ROOT/bin/scripts-panel" ]; then
  chmod 755 "$ROOT/bin/scripts-panel"
else
  ARCH="$(uname -m)"
  case "$ARCH" in
    x86_64|amd64) GOARCH="amd64" ;;
    aarch64|arm64) GOARCH="arm64" ;;
    *) GOARCH="" ;;
  esac
  PREBUILT="$HERE/dist/scripts-panel-linux-${GOARCH}"
  if [ -n "$GOARCH" ] && [ -f "$PREBUILT" ]; then
    install -m 755 "$PREBUILT" "$ROOT/bin/scripts-panel"
  else
    SRC_DIR=""
    if [ -f "$HERE/go.mod" ] && [ -d "$HERE/cmd/scripts-panel" ]; then
      SRC_DIR="$HERE"
    elif [ -f "$HERE/src/go.mod" ] && [ -d "$HERE/src/cmd/scripts-panel" ]; then
      SRC_DIR="$HERE/src"
    fi
    if [ -z "$SRC_DIR" ]; then
      echo "未找到预编译二进制，也没有 Go 源码；请先在源码目录 make build" >&2
      exit 1
    fi
    GO_BIN="$(command -v go || true)"
    if [ -z "$GO_BIN" ] && [ -x /usr/local/go/bin/go ]; then
      GO_BIN=/usr/local/go/bin/go
    fi
    if [ -z "$GO_BIN" ]; then
      echo "需要 Go 1.22+ 构建，或把对应平台二进制放到 $HERE/bin/scripts-panel" >&2
      exit 1
    fi
    echo "未找到预编译二进制，用 $GO_BIN 构建…"
    TMPBIN="$(mktemp "${TMPDIR:-/tmp}/scripts-panel.XXXXXX")"
    (cd "$SRC_DIR" && CGO_ENABLED=0 "$GO_BIN" build -trimpath -ldflags="-s -w" -o "$TMPBIN" ./cmd/scripts-panel)
    install -m 755 "$TMPBIN" "$ROOT/bin/scripts-panel"
  fi
fi

echo "== 配置"
if [ -f "$ROOT/panel.json" ]; then
  echo "已存在 $ROOT/panel.json，保留不动"
else
  cat > "$ROOT/panel.json" <<EOF
{
 "title": "脚本管理面板",
 "port": $PORT,
 "scripts_dir": "$ROOT",
 "backup_dir": "$ROOT/backups",
 "items": []
}
EOF
  chmod 600 "$ROOT/panel.json"
  echo "已写入空配置 $ROOT/panel.json（items 为空）"
fi

if [ "$NO_SERVICE" = "1" ]; then
  echo "SP_NO_SERVICE=1：跳过 systemd 安装。手动启动："
  echo "  $ROOT/bin/scripts-panel -config $ROOT/panel.json"
  exit 0
fi

if ! command -v systemctl >/dev/null 2>&1; then
  echo "未找到 systemctl；请用 SP_NO_SERVICE=1 手动启动" >&2
  exit 1
fi

echo "== systemd 服务"
cat > /etc/systemd/system/scripts-panel.service <<EOF
[Unit]
Description=Scripts Panel (脚本管理面板)
After=network.target
OnFailure=panel-alert@%n.service

[Service]
Type=simple
ExecStart=$ROOT/bin/scripts-panel -config $ROOT/panel.json
KillMode=process
Restart=always
RestartSec=3
StandardOutput=append:$ROOT/panel.log
StandardError=append:$ROOT/panel.log

[Install]
WantedBy=multi-user.target
EOF
cat > /etc/systemd/system/panel-alert@.service <<EOF
[Unit]
Description=scripts-panel failure alert (%i)
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=$ROOT/bin/scripts-panel -config $ROOT/panel.json -alert %i
EOF
systemctl daemon-reload
systemctl enable scripts-panel >/dev/null 2>&1 || true
systemctl restart scripts-panel
sleep 1
systemctl --no-pager --full status scripts-panel | head -5 || true

IP="$(hostname -I 2>/dev/null | awk '{print $1}' || true)"
echo
echo "安装完成：http://${IP:-127.0.0.1}:$PORT/"
echo "数据目录：$ROOT（jobs/ 放脚本，templates/ 放模板，backups/ 放备份）"
echo "下一步：打开面板点「＋ 添加脚本」，或把按 SPEC.md 写好的脚本放进 $ROOT/jobs/<id>/ 后点「⤓ 导入脚本」"
