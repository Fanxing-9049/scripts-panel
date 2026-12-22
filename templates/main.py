#!/usr/bin/env python3
"""scripts-panel 通配模板（Python）
用法：main.py --once  → 跑一轮就退出（cron，自动 flock 防重叠）
      main.py         → 前台常驻循环（process / systemd）
日志：只打印到 stdout/stderr，由面板 / cron / systemd 重定向到 {{SCRIPTS_DIR}}/logs/<id>.log
"""
import fcntl
import signal
import sys
import time
from pathlib import Path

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


def acquire_lock():
    job = Path(__file__).resolve().parent.name
    f = open(f"/tmp/sp-{job}.lock", "w")
    try:
        fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        log("INFO SKIP lock busy")
        sys.exit(0)
    return f


def work():
    # TODO: 在这里写你的逻辑
    log("INFO tick")


def main():
    lock = acquire_lock() if once else None
    log("INFO start")
    try:
        if once:
            work()
        else:
            while running:
                work()
                for _ in range(60):
                    if not running:
                        break
                    time.sleep(1)
    finally:
        log("INFO done")
        if lock:
            lock.close()


if __name__ == "__main__":
    main()
