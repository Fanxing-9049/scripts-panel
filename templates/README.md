# 脚本模板目录

| 文件 | 用途 |
|---|---|
| `main.py` / `main.sh` | 面板「添加脚本」生成的最小骨架 |
| `example.py` / `example.sh` | **编写范本**：带 `.env` 加载、状态持久化、`--once`/常驻、flock 防重叠、错误退出码，照抄改 `work()` 即可 |
| `example_job.json` | `job.json` 样例 |

## 用范本起一个新脚本

```bash
mkdir -p {{SCRIPTS_DIR}}/jobs/my-job
cp {{SCRIPTS_DIR}}/templates/example.py {{SCRIPTS_DIR}}/jobs/my-job/main.py
chmod 755 {{SCRIPTS_DIR}}/jobs/my-job/main.py
# 改 work() 里的逻辑，再写 job.json（id/name/schedule 换成自己的）
```

然后在面板点「⤓ 导入脚本」，或：

```bash
curl -sS -X POST http://127.0.0.1:{{PORT}}/api/import \
  -H 'Content-Type: application/json' \
  -d '{"id":"my-job","name":"我的任务","type":"cron","lang":"python","schedule":"0 4 * * *"}'
```

细节规范见 `{{SCRIPTS_DIR}}/SPEC.md`。
