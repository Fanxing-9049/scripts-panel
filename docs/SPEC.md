# 脚本规范 v1.0（scripts-panel 受管脚本）

状态：v1.0。适用于通过面板新建或导入的脚本；已有的旧脚本可以继续手工管理，不强制迁移。

> 本文档默认安装根目录为 `/vol1/scripts`（面板配置 `panel.json` 的 `scripts_dir` 可改；改后文中的 `/vol1/scripts` 相应替换）。

## 1. 目录布局（唯一）

```
/vol1/scripts/
├── jobs/<id>/
│   ├── main.py | main.sh   # 入口，文件名固定
│   ├── job.json            # 清单（面板创建时自动写；导入必读）
│   ├── .env                # 可选：敏感环境变量，脚本自己加载，不进 job.json
│   ├── .venv/              # 可选：依赖装在脚本目录内
│   └── files/              # 可选：配置/模板/数据；中间文件也留本目录
├── logs/<id>.log           # 唯一日志文件
├── templates/main.py|main.sh   # 通配模板
├── trash/                  # 删除时移入
├── backups/                # 面板备份
├── panel.json              # 运行期唯一事实源
└── bin/scripts-panel
```

- `<id>`：`^[a-z0-9][a-z0-9-]{1,31}$`，全局唯一，删除后不复用。
- 脚本内取自身目录用 `Path(__file__).resolve().parent` / `$(dirname "$(readlink -f "$0")")`，不写死绝对路径。

## 2. 入口与运行模式（强制）

一份脚本同时支持定时和常驻，`--once` 区分：

| 运行方式 | 启动命令 | 行为 |
|---|---|---|
| cron | `main.py --once` | 跑一轮即退出；退出码 0 成功 / 非 0 失败 |
| process | `main.py` | 前台常驻循环；SIGTERM/SIGINT 5 秒内退出 |
| systemd | `main.py` | 同 process，由 `sp-<id>.service` 托管 |

- 禁止 daemonize / fork 后父进程退出，必须前台运行。
- 常驻循环必须可中断：`for _ in range(60): if not running: break; time.sleep(1)`（bash 用 `sleep 60 & wait $!`）。
- **cron 模式自动加锁**：模板已内置 `flock /tmp/sp-<id>.lock`，拿不到锁打印 `INFO SKIP lock busy` 并退出 0；自己写脚本也要保留这段。
- 退出码：0 成功；非 0 失败。

## 3. 日志（强制）

- 只往 stdout/stderr 打印，不自己写日志文件；由 cron / systemd / 面板重定向到 `/vol1/scripts/logs/<id>.log`。
- 每行格式 `YYYY-MM-DD HH:MM:SS LEVEL 内容`，`LEVEL` 用 `INFO` / `WARN` / `ERROR`（面板按此高亮）。
- 单轮输出控制在 10MB 以内，超了打摘要。

## 4. 环境与依赖（强制）

- 工作目录固定 `jobs/<id>/`。
- 第三方库：在 `jobs/<id>/` 内建 `.venv`，`job.json` 写 `"venv": true`，启动器用 `.venv/bin/python`。
- 非敏感环境变量写 `job.json` 的 `"env"`；敏感值写 `jobs/<id>/.env`（权限 600），脚本自己加载，不写进 `job.json`。

## 5. job.json 清单

```json
{
  "id": "log-clean",
  "name": "日志清理",
  "desc": "清理 30 天前的旧日志",
  "type": "cron",
  "schedule": "0 4 * * *",
  "lang": "python",
  "venv": false,
  "env": {},
  "log": "/vol1/scripts/logs/log-clean.log"
}
```

- `type`：`cron` | `process` | `systemd`；`lang`：`python` | `bash`。
- `schedule`：`type=cron` 必填，标准 5 段。
- `log` 可省略，默认 `/vol1/scripts/logs/<id>.log`。
- **面板创建脚本时自动生成 job.json**；导入时读一次并写入 `panel.json`，之后运行配置只改 `panel.json`（面板界面/API），job.json 仅作迁移与再导入的清单。

## 6. 调度注册（强制）

- **cron**：只写 root crontab 末尾 `# >>> sp-jobs (scripts-panel managed) >>>` … `# <<< sp-jobs <<<` 标记块，命令模板：
  `schedule  cd '/vol1/scripts/jobs/<id>' && /usr/bin/python3 '/vol1/scripts/jobs/<id>/main.py' --once >> '/vol1/scripts/logs/<id>.log' 2>&1`
  块外内容逐字保留；写前自动备份 crontab。
- **systemd**：unit 固定 `/etc/systemd/system/sp-<id>.service`，`ExecStart` 指向入口，`StandardOutput/Error=append:/vol1/scripts/logs/<id>.log`，`Restart=on-failure`；新建不 enable，首次点「启动」自动 enable。
- **process**：`match` 为入口绝对路径；启动命令带 `cd jobs/<id>` 和日志重定向；停止 `pkill -f` 该绝对路径。

## 7. 导入规则

1. 扫描 `jobs/*/`：有 `main.py|main.sh` 且 `panel.json` 无同 id 条目的视为待导入。
2. 元数据来源：`job.json` 优先；缺字段时探测（root crontab 命令含该脚本路径 → `cron` + 该 schedule；`/etc/systemd/system/*.service` 的 `ExecStart` 含该路径 → `systemd` + 该 unit）；仍缺的由导入表单补。
3. 旧脚本若在 crontab 有手工行：导入器只登记、不重复写 cron；要交给面板托管需先删手工行（表单提示）。
4. 已有 `panel.json` 条目不覆盖；旧条目原样保留。

## 8. 监控能力边界

- 面板可见：进程存活 / systemd 状态、cron 下次运行与进度、日志尾部与全文、日志大小与时间。
- 面板不可见：业务正确性。业务失败用非 0 退出码或 `ERROR` 行表达。

## 9. 模板

- `/vol1/scripts/templates/main.py`、`main.sh`：最小骨架（`--once` 自动加锁、可中断常驻循环、日志格式）。
- `/vol1/scripts/templates/example.py`、`example.sh`、`example_job.json`：**编写范本**（可直接复制成 `jobs/<id>/main.py`；带 `.env` 加载、`state.json` 持久化、`--once`/常驻双模式、flock、错误退出码、`job.json` 样例）。
- `scripts-panel` 内嵌模板与本文件保持一致，新建脚本直接产出合规骨架。
