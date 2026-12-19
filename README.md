# scripts-panel

一个单文件 Go 写的脚本管理面板：把散落的定时任务 / systemd 服务 / 后台常驻脚本收拢到统一目录，在网页里看状态、看日志、启停、立即运行、停用 cron、在线编辑、备份恢复。

- 单二进制（`CGO_ENABLED=0`），前端 `go:embed` 打包，无外部依赖
- 统一脚本目录：`<scripts_dir>/jobs/<id>/main.py|sh` + 可选 `job.json`
- 调度自动注册：root crontab 的 `# >>> sp-jobs >>>` 标记块 / `/etc/systemd/system/sp-<id>.service`
- 支持导入已有脚本（自动探测 crontab / systemd 元数据）、模板实时预览、语法检查后保存、一键备份（含 crontab/unit 快照）
- 四套界面皮肤：玻璃 / 金属 / 霓虹 / 岩石

> 面板没有登录鉴权，请只在可信内网使用，或自行用防火墙 / 反向代理加认证。

## 快速开始

### 方式 A：二进制安装（推荐）

从 [Releases](../../releases) 下载对应平台的 `scripts-panel-<os>-<arch>`，或自行构建：

```bash
make build          # 产物 bin/scripts-panel
sudo make install   # 安装到 /vol1/scripts 并注册 systemd 服务
```

### 方式 B：手动跑

```bash
make build
mkdir -p /vol1/scripts/{jobs,logs,trash,backups,templates,bin}
cp templates/* /vol1/scripts/templates/
cp examples/panel.json /vol1/scripts/panel.json
./bin/scripts-panel -config /vol1/scripts/panel.json
```

打开 `http://<服务器IP>:8799/`。

### 自定义目录 / 端口

编辑 `panel.json` 的 `scripts_dir`、`port`（以及 `deploy/scripts-panel.service` 里的路径）。

## 使用

1. **新建脚本**：右上角「＋ 添加脚本」，选语言（Python/Bash）、运行方式（定时 cron / 手动 process / 常驻 systemd）、模板（最小骨架或编写范本），下方实时预览将生成的代码。
2. **导入已有脚本**：按 [`docs/SPEC.md`](docs/SPEC.md) 把脚本放到 `jobs/<id>/main.py|sh`（可带 `job.json`），点「⤓ 导入脚本」，自动探测 crontab/systemd 元数据，展开可预览脚本开头与 `job.json`。
3. **管理**：卡片显示状态徽章、进度条、日志尾部；支持启动/停止/重启、立即运行、停用/启用 cron（写 `# sp-paused` 注释）、编辑（语法检查后保存，旧版留 `.bak`）、删除（移入 `trash/`）。
4. **备份**：一键打包 `scripts_dir`（排除 `logs/`、`trash/`）并附带 crontab、受管 systemd unit 快照；可下载、恢复、删除。
5. **Webhook 事件入口**：`POST /api/webhook`（请求头 `X-Webhook-Token`，JSON `{event,id,msg,source,severity,action}`）会写事件日志并推送 Telegram；`GET /api/events?limit=50` 查看最近事件。可选 `action=restart|start|stop|run` 触发对应条目。webhook 配置通过 `panel.json` 的 `webhook_config` 指向独立 JSON 文件（默认 `scripts_dir/webhook.json`），字段：`enabled`、`token`、`events_file`、`telegram.{bot_token,chat_id,proxy}`。systemd 失败告警：给 unit 加 `OnFailure=panel-alert@%n.service`，模板 `deploy/panel-alert@.service` 调用 `scripts-panel -alert %i`（面板不可达时直接回退发 Telegram）。

## 目录结构

```
cmd/scripts-panel/   Go 源码（main.go / items.go / import.go / edit.go / index.html / 皮肤素材）
templates/           脚本模板：最小骨架、编写范本、job.json 样例
docs/SPEC.md         脚本规范 v1.0（目录布局 / --once 双模式 / 日志 / job.json / 调度注册 / 导入规则）
deploy/              systemd unit 样例
examples/            空 panel.json 示例
```

## 开发

```bash
make build      # 本机编译
make build-all  # 交叉编译 linux/darwin amd64+arm64（依赖 crontab/systemd，仅类 Unix）
make vet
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
