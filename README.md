# scripts-panel

一个单文件 Go 写的脚本管理面板：把散落的定时任务 / systemd 服务 / 后台常驻脚本收拢到统一目录，在网页里看状态、看日志、启停、立即运行、停用 cron、在线编辑、备份恢复。

- 单二进制（`CGO_ENABLED=0`），前端 `go:embed` 打包，无外部依赖
- 统一脚本目录：`<scripts_dir>/jobs/<id>/main.py|sh` + 可选 `job.json`
- 调度自动注册：root crontab 的 `# >>> sp-jobs >>>` 标记块 / `/etc/systemd/system/sp-<id>.service`
- 支持导入已有脚本（自动探测 crontab / systemd 元数据）、模板实时预览、语法检查后保存、一键备份（含 crontab/unit 快照）
- 四套界面皮肤：玻璃 / 金属 / 霓虹 / 岩石

> 面板没有登录鉴权，请只在可信内网使用，或自行用防火墙 / 反向代理加认证。

## 快速开始

要求：Linux / 类 Unix，构建需要 Go 1.22+；systemd 与 crontab 用于面板的调度功能。

### 方式 A：一键安装（推荐）

```bash
git clone https://github.com/Fanxing-9049/scripts-panel.git
cd scripts-panel
make build
sudo ./install.sh          # 默认安装到 /opt/scripts，端口 8799，注册 systemd
```

也可以自定义路径 / 端口：

```bash
sudo SP_ROOT=/srv/scripts SP_PORT=9000 ./install.sh
# 或
sudo make install ROOT=/srv/scripts PORT=9000
```

安装脚本会：

- 创建 `jobs/ logs/ trash/ backups/ templates/ bin/`
- 安装 `scripts-panel` 二进制和模板（模板里的 `{{SCRIPTS_DIR}}` / `{{PORT}}` 会替换成实际值）
- 只在 `panel.json` 不存在时生成空配置（`items: []`），不会打包或写入任何业务脚本
- 生成匹配 `SP_ROOT` 的 systemd unit（`scripts-panel.service` 与 `panel-alert@.service`）并启动

没有 systemd 或只想先试跑：

```bash
SP_ROOT="$PWD/.run" SP_PORT=8799 SP_NO_SERVICE=1 ./install.sh
./.run/bin/scripts-panel -config .run/panel.json
# 或直接
make run
```

打开 `http://<服务器IP>:8799/`。

### 方式 B：手动跑

```bash
make build
SP_ROOT="$PWD/.run" SP_PORT=8799 SP_NO_SERVICE=1 ./install.sh
./.run/bin/scripts-panel -config .run/panel.json
```

### 自定义目录 / 端口

- 安装时用 `SP_ROOT` / `SP_PORT`（或 `make install ROOT=... PORT=...`），unit 和空配置会按实际值生成。
- 也可以直接编辑 `panel.json` 的 `scripts_dir`、`backup_dir`、`port`；相对路径按 `panel.json` 所在目录解析。
- `deploy/*.service` 是默认 `/opt/scripts` 的样例；实际部署由 `install.sh` 生成对应路径的 unit。
- 不传 `-config` 时，二进制按 `$SP_ROOT/panel.json` → 可执行文件上级目录 `panel.json` → 当前目录 `panel.json` 查找配置。

## 使用

1. **新建脚本**：右上角「＋ 添加脚本」，选语言（Python/Bash）、运行方式（定时 cron / 手动 process / 常驻 systemd）、模板（最小骨架或编写范本），下方实时预览将生成的代码。
2. **导入已有脚本**：按 [`docs/SPEC.md`](docs/SPEC.md) 把脚本放到 `jobs/<id>/main.py|sh`（可带 `job.json`），点「⤓ 导入脚本」，自动探测 crontab/systemd 元数据，展开可预览脚本开头与 `job.json`。
3. **管理**：卡片显示状态徽章、进度条、日志尾部；支持启动/停止/重启、立即运行、停用/启用 cron（写 `# sp-paused` 注释）、编辑（语法检查后保存，旧版留 `.bak`）、删除（移入 `trash/`）。
4. **备份**：一键打包 `scripts_dir`（排除 `logs/`、`trash/`、`backups/`、`bin/`）并附带 crontab、受管 systemd unit 快照；可下载、恢复、删除。
5. **Webhook 事件入口**：`POST /api/webhook`（请求头 `X-Webhook-Token`，JSON `{event,id,msg,source,severity,action}`）会写事件日志并推送 Telegram；`GET /api/events?limit=50` 查看最近事件。可选 `action=restart|start|stop|run` 触发对应条目。webhook 配置通过 `panel.json` 的 `webhook_config` 指向独立 JSON 文件（默认 `scripts_dir/webhook.json`），字段：`enabled`、`token`、`events_file`、`telegram.{bot_token,chat_id,proxy}`。systemd 失败告警：给 unit 加 `OnFailure=panel-alert@%n.service`，模板 `deploy/panel-alert@.service` 调用 `scripts-panel -alert %i`（面板不可达时直接回退发 Telegram）。

## 目录结构

```
cmd/scripts-panel/   Go 源码（main.go / items.go / import.go / edit.go / index.html / 皮肤素材）
templates/           脚本模板：最小骨架、编写范本、job.json 样例
docs/SPEC.md         脚本规范 v1.0（目录布局 / --once 双模式 / 日志 / job.json / 调度注册 / 导入规则）
deploy/              systemd unit 样例
examples/            空 panel.json 示例
install.sh           一键安装（支持 SP_ROOT / SP_PORT / SP_NO_SERVICE）
uninstall.sh         卸载服务与二进制（保留数据目录）
```

## 开发

```bash
make build      # 本机编译
make run        # 用 .run/ 空目录本地试跑，不写系统目录
make build-all  # 交叉编译 linux/darwin amd64+arm64（依赖 crontab/systemd，仅类 Unix）
make vet
make test
make dist       # git archive 打源码包
```

依赖 Go 1.22+。前端是 `cmd/scripts-panel/index.html` 单文件，改完重新 `make build` 即生效（`go:embed`）。

## 脚本规范（摘要）

完整内容见 [`docs/SPEC.md`](docs/SPEC.md)：

- 入口固定 `jobs/<id>/main.py` 或 `main.sh`，同一份脚本支持 `--once`（跑一轮退出）和常驻（前台循环）
- cron 模式自动 `flock /tmp/sp-<id>.lock` 防重叠；禁止 daemonize
- 只往 stdout/stderr 打日志，格式 `YYYY-MM-DD HH:MM:SS LEVEL 内容`，由面板重定向到 `logs/<id>.log`
- `job.json` 声明 `type` / `schedule` / `lang` / `venv` / `env` / `log`
- 旧脚本可以继续手工管理，不强制迁移

## CI

`.github/workflows/release.yml`：推送 `v*` tag 时自动构建 Linux/macOS（amd64+arm64）二进制并挂到对应 GitHub Release，也可在 Actions 页面手动触发。

## License

[MIT](LICENSE)
