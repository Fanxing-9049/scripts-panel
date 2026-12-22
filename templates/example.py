#!/usr/bin/env python3
"""scripts-panel 编写范本（Python）— 符合 {{SCRIPTS_DIR}}/SPEC.md v1.0

怎么用：
  1) 复制本文件到 {{SCRIPTS_DIR}}/jobs/<id>/main.py（<id> 换成你的任务名）
  2) 同目录放一个 job.json（见 templates/example_job.json），改 id/name/schedule
  3) 在面板点「⤓ 导入脚本」；或直接手工导入：
     curl -X POST http://127.0.0.1:{{PORT}}/api/import -H 'Content-Type: application/json' \
       -d '{"id":"<id>","type":"cron","lang":"python","schedule":"0 4 * * *"}'
  4) 日志统一落 {{SCRIPTS_DIR}}/logs/<id>.log（由面板/cron/systemd 重定向）

规范要点（照抄即可）：
  - 入口固定 main.py，支持 --once（跑一轮退出）和常驻（前台循环）两种模式
  - 禁止 daemonize；常驻循环必须可被 SIGTERM/SIGINT 立即打断
  - cron 模式自动 flock /tmp/sp-<id>.lock，防上一轮没跑完下一轮又起
  - 只打印到 stdout/stderr，每行 "YYYY-MM-DD HH:MM:SS LEVEL 内容"
  - 退出码：0 成功，非 0 失败（systemd 会按 on-failure 拉起）
"""
import fcntl
import json
import os
import signal
import sys
import time
from pathlib import Path

BASE = Path(__file__).resolve().parent      # jobs/<id>/
ID = BASE.name                               # 目录名即 id
LOCK = f"/tmp/sp-{ID}.lock"
STATE = BASE / "state.json"                  # 自己需要持久化的数据放这里
ENVFILE = BASE / ".env"                      # 敏感变量：KEY=VALUE 每行一条，权限 600

running = True
once = "--once" in sys.argv[1:]


def _stop(signum, frame):
    global running
    running = False
    sys.exit(0)


signal.signal(signal.SIGTERM, _stop)
signal.signal(signal.SIGINT, _stop)


def log(msg):
    print(time.strftime("%Y-%m-%d %H:%M:%S"), msg, flush=True)


def load_env():
    """读 .env 里的 KEY=VALUE 到环境变量（不写进 job.json）"""
    if not ENVFILE.exists():
        return
    for line in ENVFILE.read_text(encoding="utf-8").splitlines():
        line = line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        k, v = line.split("=", 1)
        os.environ.setdefault(k.strip(), v.strip())


def acquire_lock():
    f = open(LOCK, "w")
    try:
        fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        log("INFO SKIP lock busy")
        sys.exit(0)
    return f


def work():
    """一轮实际工作。改成你的逻辑；出错就 log ERROR 并 raise，让退出码非 0。"""
    state = {}
    if STATE.exists():
        state = json.loads(STATE.read_text(encoding="utf-8"))
    n = int(state.get("runs", 0)) + 1
    log(f"INFO tick runs={n}")
    STATE.write_text(json.dumps({"runs": n, "last": time.strftime("%F %T")}), encoding="utf-8")


def main():
    lock = acquire_lock() if once else None
    load_env()
    log("INFO start")
    try:
        if once:
            work()
        else:
            while running:
                work()
                # 可中断等待：不要裸 time.sleep(60)
                for _ in range(60):
                    if not running:
                        break
                    time.sleep(1)
    except Exception as e:  # 失败要留痕并让退出码非 0
        log(f"ERROR {type(e).__name__}: {e}")
        raise
    finally:
        log("INFO done")
        if lock:
            lock.close()


if __name__ == "__main__":
    main()
