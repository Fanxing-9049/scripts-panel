// items.go — 添加 / 删除受管脚本（jobs/<id>/ 统一目录 + 自动注册调度）
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	cronBegin = "# >>> sp-jobs (scripts-panel managed) >>>"
	cronEnd   = "# <<< sp-jobs <<<"
)

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,31}$`)

type createReq struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Desc     string `json:"desc"`
	Type     string `json:"type"` // process | cron | systemd
	Lang     string `json:"lang"` // python | bash
	Schedule string `json:"schedule"`
	Template string `json:"template"` // ""|"min" = 最小骨架；"example" = 编写范本
}

func runCmdTimeout(sec int, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	var buf strings.Builder
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return strings.TrimSpace(buf.String()), err
	case <-time.After(time.Duration(sec) * time.Second):
		_ = cmd.Process.Kill()
		return strings.TrimSpace(buf.String()), fmt.Errorf("%s %s 超时 %ds", name, strings.Join(args, " "), sec)
	}
}

func stopPattern(it Item) string {
	if it.Managed && strings.HasPrefix(it.Match, "/") {
		// 受管脚本：锚定到 "解释器 脚本路径" 开头，避免 pkill -f 误杀命令行里含该路径的其他进程
		return `^(/usr/bin/)?(python3|/bin/bash|bash) ` + regexp.QuoteMeta(it.Match)
	}
	return bracketEscape(it.Match)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func jobsDir() string  { return filepath.Join(cfg.ScriptsDir, "jobs") }
func logsDir() string  { return filepath.Join(cfg.ScriptsDir, "logs") }
func trashDir() string { return filepath.Join(cfg.ScriptsDir, "trash") }
func unitDir() string  { return "/etc/systemd/system" }

// saveConfig 原子写 panel.json（tmp + rename），保留上一份 .bak
func saveConfig() error {
	b, err := json.MarshalIndent(cfg, "", " ")
	if err != nil {
		return err
	}
	if old, err := os.ReadFile(cfgPath); err == nil {
		_ = os.WriteFile(cfgPath+".bak", old, 0o644)
	}
	tmp := cfgPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, cfgPath)
}

// reloadConfig 重新读 panel.json（恢复备份后调用）
func reloadConfig() error {
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		return err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return err
	}
	if c.BackupDir == "" {
		c.BackupDir = filepath.Join(c.ScriptsDir, "backups")
	}
	cfg = c
	return nil
}

// syncCronBlock 用受管 cron 条目重写 root crontab 的 sp-jobs 标记块，块外内容逐字保留
func syncCronBlock() error {
	cur, err := runCmd("crontab", "-l")
	if err != nil {
		if strings.Contains(strings.ToLower(cur), "no crontab") {
			cur = ""
		} else {
			return fmt.Errorf("读取 crontab 失败: %v %s", err, cur)
		}
	}
	lines := strings.Split(strings.ReplaceAll(cur, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines)+4)
	skip := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == cronBegin {
			skip = true
			continue
		}
		if skip {
			if t == cronEnd {
				skip = false
			}
			continue
		}
		out = append(out, ln)
	}
	// 去掉尾部空行
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	block := []string{cronBegin}
	for _, it := range cfg.Items {
		if !it.Managed || it.CronManual || it.Type != "cron" || it.Schedule == "" || it.Cmd == "" {
			continue
		}
		if it.CronPaused {
			block = append(block, "# sp-paused: "+it.Schedule+" "+it.Cmd)
			continue
		}
		block = append(block, it.Schedule+" "+it.Cmd)
	}
	block = append(block, cronEnd)
	if len(block) > 2 {
		out = append(out, block...)
	}
	text := strings.Join(out, "\n") + "\n"

	// 写前备份 crontab
	_ = os.MkdirAll(cfg.BackupDir, 0o755)
	bak := filepath.Join(cfg.BackupDir, "crontab-"+time.Now().Format("20060102-150405")+".bak")
	_ = os.WriteFile(bak, []byte(cur+"\n"), 0o600)

	cmd := exec.Command("crontab", "-")
	cmd.Stdin = strings.NewReader(text)
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("写入 crontab 失败: %v %s", err, strings.TrimSpace(string(b)))
	}
	return nil
}

func pyTemplate(name, desc, id string, once bool, logPath string) string {
	body := `        while running:
            # TODO: 在这里写你的逻辑
            log("INFO tick")
            for _ in range(60):
                if not running:
                    break
                time.sleep(1)
`
	if once {
		body = `        # TODO: 在这里写你的逻辑
        log("INFO tick")
`
	}
	return fmt.Sprintf(`#!/usr/bin/env python3
"""%s — %s
由 scripts-panel 创建；日志: %s
用法：--once 跑一轮退出（cron，自动加锁）；不带参数前台常驻
"""
import fcntl, os, signal, sys, time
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
    print(time.strftime("%%Y-%%m-%%d %%H:%%M:%%S"), msg, flush=True)


def acquire_lock():
    job = Path(__file__).resolve().parent.name
    f = open(f"/tmp/sp-{job}.lock", "w")
    try:
        fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        log("INFO SKIP lock busy")
        sys.exit(0)
    return f


def main():
    lock = acquire_lock() if once else None
    log("INFO start")
    try:
%s    finally:
        log("INFO done")
        if lock:
            lock.close()


if __name__ == "__main__":
    main()
`, name, desc, logPath, body)
}

func shTemplate(name, desc, id string, once bool, logPath string) string {
	loop := ""
	if !once {
		loop = `trap 'running=0' TERM INT
while [ "$running" = "1" ]; do
  # TODO: 在这里写你的逻辑
  log "INFO tick"
  sleep 60 & wait $! || true
done
`
	} else {
		loop = `# TODO: 在这里写你的逻辑
log "INFO tick"
`
	}
	return fmt.Sprintf(`#!/usr/bin/env bash
# %s — %s
# 由 scripts-panel 创建；日志: %s
# 用法：--once 跑一轮退出（cron，自动加锁）；不带参数前台常驻
set -euo pipefail
running=1
once=0
[ "${1:-}" = "--once" ] && once=1
trap 'running=0' TERM INT
log(){ echo "$(date '+%%F %%T') $*"; }
if [ "$once" = "1" ]; then
  job="$(basename "$(dirname "$(readlink -f "$0")")")"
  exec 9>"/tmp/sp-${job}.lock"
  if ! flock -n 9; then
    log "INFO SKIP lock busy"
    exit 0
  fi
fi
log "INFO start"
%slog "INFO done"
`, name, desc, logPath, loop)
}

func renderTemplate(s string) string {
	port := cfg.Port
	if port == 0 {
		port = 8799
	}
	s = strings.ReplaceAll(s, "{{SCRIPTS_DIR}}", cfg.ScriptsDir)
	s = strings.ReplaceAll(s, "{{PORT}}", strconv.Itoa(port))
	return s
}

func readTemplate(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return renderTemplate(string(b)), nil
}

func systemdUnit(name, dir, execStart, logPath string) string {
	return fmt.Sprintf(`[Unit]
Description=%s
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=%s
ExecStart=%s
Restart=on-failure
RestartSec=5
StandardOutput=append:%s
StandardError=append:%s

[Install]
WantedBy=multi-user.target
`, name, dir, execStart, logPath, logPath)
}

func handleItems(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		createItem(w, r)
	case http.MethodDelete:
		deleteItem(w, r)
	default:
		http.Error(w, "POST/DELETE only", 405)
	}
}

func createItem(w http.ResponseWriter, r *http.Request) {
	var req createReq
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "请求不是合法 JSON"})
		return
	}
	req.ID = strings.TrimSpace(strings.ToLower(req.ID))
	req.Name = strings.TrimSpace(req.Name)
	req.Desc = strings.TrimSpace(req.Desc)
	req.Type = strings.TrimSpace(req.Type)
	req.Lang = strings.TrimSpace(req.Lang)
	req.Schedule = strings.TrimSpace(req.Schedule)
	req.Template = strings.TrimSpace(req.Template)
	if req.Template == "" {
		req.Template = "min"
	}
	if req.Template != "min" && req.Template != "example" {
		writeJSON(w, map[string]any{"ok": false, "error": "模板只能是 min / example"})
		return
	}
	if !idRe.MatchString(req.ID) {
		writeJSON(w, map[string]any{"ok": false, "error": "id 只能用 2-32 位小写字母/数字/连字符，且以字母或数字开头"})
		return
	}
	if req.Name == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "名称不能为空"})
		return
	}
	if req.Type != "process" && req.Type != "cron" && req.Type != "systemd" {
		writeJSON(w, map[string]any{"ok": false, "error": "运行方式只能是 process / cron / systemd"})
		return
	}
	if req.Lang != "python" && req.Lang != "bash" {
		writeJSON(w, map[string]any{"ok": false, "error": "语言只能是 python / bash"})
		return
	}
	if req.Type == "cron" {
		if len(strings.Fields(req.Schedule)) != 5 || cronNext(req.Schedule, time.Now()).IsZero() {
			writeJSON(w, map[string]any{"ok": false, "error": "cron 表达式需为 5 段且能解析出下次运行时间"})
			return
		}
	}
	if strings.ContainsAny(req.Name+req.Desc+req.Schedule, "\r\n") {
		writeJSON(w, map[string]any{"ok": false, "error": "名称/描述/调度里不能有换行"})
		return
	}

	mu.Lock()
	defer mu.Unlock()

	for _, it := range cfg.Items {
		if it.ID == req.ID {
			writeJSON(w, map[string]any{"ok": false, "error": "id 已存在: " + req.ID})
			return
		}
	}
	dir := filepath.Join(jobsDir(), req.ID)
	cleanDir := filepath.Clean(dir)
	rootClean := filepath.Clean(jobsDir())
	if !strings.HasPrefix(cleanDir, rootClean+string(os.PathSeparator)) {
		writeJSON(w, map[string]any{"ok": false, "error": "非法路径"})
		return
	}
	if _, err := os.Stat(cleanDir); err == nil {
		writeJSON(w, map[string]any{"ok": false, "error": "目录已存在: " + cleanDir})
		return
	}
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "创建目录失败: " + err.Error()})
		return
	}
	if err := os.MkdirAll(logsDir(), 0o755); err != nil {
		_ = os.RemoveAll(cleanDir)
		writeJSON(w, map[string]any{"ok": false, "error": "创建 logs 目录失败: " + err.Error()})
		return
	}

	once := req.Type == "cron"
	logPath := filepath.Join(logsDir(), req.ID+".log")
	fileName := "main.py"
	var content string
	if req.Lang == "python" {
		content = pyTemplate(req.Name, req.Desc, req.ID, once, logPath)
	} else {
		fileName = "main.sh"
		content = shTemplate(req.Name, req.Desc, req.ID, once, logPath)
	}
	if req.Template == "example" {
		tpl := filepath.Join(cfg.ScriptsDir, "templates", "example.py")
		if req.Lang == "bash" {
			tpl = filepath.Join(cfg.ScriptsDir, "templates", "example.sh")
		}
		text, err := readTemplate(tpl)
		if err != nil {
			_ = os.RemoveAll(cleanDir)
			writeJSON(w, map[string]any{"ok": false, "error": "读取范本失败: " + err.Error()})
			return
		}
		content = text
	}
	scriptPath := filepath.Join(cleanDir, fileName)
	runBin := "/usr/bin/python3 " + shellQuote(scriptPath)
	if req.Lang == "bash" {
		runBin = "/bin/bash " + shellQuote(scriptPath)
	}
	if req.Type == "cron" {
		runBin += " --once"
	}
	if err := os.WriteFile(scriptPath, []byte(content), 0o755); err != nil {
		_ = os.RemoveAll(cleanDir)
		writeJSON(w, map[string]any{"ok": false, "error": "写脚本失败: " + err.Error()})
		return
	}
	_ = os.Chmod(scriptPath, 0o755)

	runCmdStr := fmt.Sprintf("cd %s && %s >> %s 2>&1", shellQuote(cleanDir), runBin, shellQuote(logPath))

	it := Item{
		ID:      req.ID,
		Name:    req.Name,
		Desc:    req.Desc,
		Type:    req.Type,
		Lang:    req.Lang,
		Script:  scriptPath,
		LogGlob: logPath,
		Managed: true,
		Created: time.Now().Format("2006-01-02 15:04"),
	}
	cleanup := func() { _ = os.RemoveAll(cleanDir) }

	switch req.Type {
	case "process":
		it.Cmd = runCmdStr
		it.Match = scriptPath
	case "cron":
		it.Schedule = req.Schedule
		it.Cmd = runCmdStr
	case "systemd":
		it.Unit = "sp-" + req.ID + ".service"
		unit := systemdUnit(req.Name, cleanDir, runBin, logPath)
		if err := os.WriteFile(filepath.Join(unitDir(), it.Unit), []byte(unit), 0o644); err != nil {
			cleanup()
			writeJSON(w, map[string]any{"ok": false, "error": "写 systemd unit 失败: " + err.Error()})
			return
		}
		_, _ = runCmd("systemctl", "daemon-reload")
	}

	// 写 job.json 清单（与规范一致，便于日后重新导入/迁移）
	manifest := map[string]any{
		"id": it.ID, "name": it.Name, "desc": it.Desc, "type": it.Type,
		"schedule": it.Schedule, "lang": it.Lang, "venv": false, "env": map[string]string{},
		"log": logPath,
	}
	if mb, err := json.MarshalIndent(manifest, "", " "); err == nil {
		_ = os.WriteFile(filepath.Join(cleanDir, "job.json"), append(mb, '\n'), 0o644)
	}

	cfg.Items = append(cfg.Items, it)
	if err := saveConfig(); err != nil {
		cfg.Items = cfg.Items[:len(cfg.Items)-1]
		cleanup()
		if it.Unit != "" {
			_ = os.Remove(filepath.Join(unitDir(), it.Unit))
			_, _ = runCmd("systemctl", "daemon-reload")
		}
		writeJSON(w, map[string]any{"ok": false, "error": "写 panel.json 失败: " + err.Error()})
		return
	}
	if req.Type == "cron" {
		if err := syncCronBlock(); err != nil {
			// 回滚条目，避免出现「面板有卡但 crontab 没注册」
			cfg.Items = cfg.Items[:len(cfg.Items)-1]
			_ = saveConfig()
			cleanup()
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	writeJSON(w, map[string]any{"ok": true, "item": it, "dir": cleanDir})
}

func deleteItem(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	mu.Lock()
	defer mu.Unlock()
	idx := -1
	for i, it := range cfg.Items {
		if it.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		writeJSON(w, map[string]any{"ok": false, "error": "未知脚本 id"})
		return
	}
	it := cfg.Items[idx]
	if !it.Managed {
		writeJSON(w, map[string]any{"ok": false, "error": "只允许删除面板创建的受管脚本"})
		return
	}
	warnings := []string{}
	switch it.Type {
	case "systemd":
		if it.Unit != "" {
			if _, err := runCmdTimeout(10, "systemctl", "stop", it.Unit); err != nil {
				_, _ = runCmd("systemctl", "kill", "--signal=SIGKILL", it.Unit)
				_, _ = runCmdTimeout(5, "systemctl", "stop", it.Unit)
			}
			_, _ = runCmd("systemctl", "disable", it.Unit)
			if strings.HasPrefix(it.Unit, "sp-") {
				_ = os.Remove(filepath.Join(unitDir(), it.Unit))
				_, _ = runCmd("systemctl", "daemon-reload")
			} else {
				warnings = append(warnings, "unit "+it.Unit+" 是原有服务，已停止并取消自启，但 unit 文件保留未删")
			}
		}
	case "process":
		if it.Match != "" {
			_, _ = runCmd("pkill", "-f", stopPattern(it))
		}
	}
	dir := filepath.Join(jobsDir(), it.ID)
	trashTo := ""
	if _, err := os.Stat(dir); err == nil {
		_ = os.MkdirAll(trashDir(), 0o755)
		trashTo = filepath.Join(trashDir(), fmt.Sprintf("%s-%s", it.ID, time.Now().Format("20060102-150405")))
		if err := os.Rename(dir, trashTo); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "移入 trash 失败: " + err.Error()})
			return
		}
	}
	cfg.Items = append(cfg.Items[:idx], cfg.Items[idx+1:]...)
	if err := saveConfig(); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "写 panel.json 失败: " + err.Error()})
		return
	}
	if it.Type == "cron" && it.CronManual {
		warnings = append(warnings, "crontab 中的手工行未删除，请手动清理（已停止登记）")
	}
	if it.Type == "cron" && !it.CronManual {
		if err := syncCronBlock(); err != nil {
			writeJSON(w, map[string]any{"ok": true, "warning": "已删除条目但 crontab 同步失败: " + err.Error(), "trash": trashTo})
			return
		}
	}
	resp := map[string]any{"ok": true, "trash": trashTo}
	if len(warnings) > 0 {
		resp["warning"] = strings.Join(warnings, "；")
	}
	writeJSON(w, resp)
}

// handleItemVisibility 从面板移出/恢复条目；只改 panel.json 的 hidden 标记，不删除脚本或 unit。
func handleItemVisibility(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	id := r.URL.Query().Get("id")
	hide := r.URL.Query().Get("hide") != "0"
	mu.Lock()
	defer mu.Unlock()
	idx := -1
	for i, it := range cfg.Items {
		if it.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		writeJSON(w, map[string]any{"ok": false, "error": "未知脚本 id"})
		return
	}
	it := &cfg.Items[idx]
	if hide && !it.Hidden {
		st := collectOne(*it, time.Now())
		if st.State == "running" || st.State == "scheduled" {
			writeJSON(w, map[string]any{"ok": false, "error": "脚本仍在运行或定时启用，请先停止/停用再移出面板"})
			return
		}
	}
	it.Hidden = hide
	if err := saveConfig(); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "写 panel.json 失败: " + err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "id": id, "hidden": hide, "item": *it})
}

// handleTemplate 预览「添加脚本」将生成的入口文件内容
func handleTemplate(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	lang := q.Get("lang")
	if lang != "python" && lang != "bash" {
		lang = "python"
	}
	tpl := q.Get("template")
	if tpl != "min" && tpl != "example" {
		tpl = "min"
	}
	id := q.Get("id")
	if !idRe.MatchString(id) {
		id = "my-job"
	}
	name := q.Get("name")
	if strings.TrimSpace(name) == "" {
		name = "我的任务"
	}
	if strings.ContainsAny(name, "\r\n") {
		name = "我的任务"
	}
	if tpl == "example" {
		f := filepath.Join(cfg.ScriptsDir, "templates", "example.py")
		if lang == "bash" {
			f = filepath.Join(cfg.ScriptsDir, "templates", "example.sh")
		}
		text, err := readTemplate(f)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "读取范本失败: " + err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "text": text})
		return
	}
	once := q.Get("type") == "cron"
	logPath := filepath.Join(logsDir(), id+".log")
	if lang == "bash" {
		writeJSON(w, map[string]any{"ok": true, "text": shTemplate(name, q.Get("desc"), id, once, logPath)})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "text": pyTemplate(name, q.Get("desc"), id, once, logPath)})
}

// setCronPaused 停用 / 启用受管 cron 条目（只改标记块里的行，加 # sp-paused 注释）
func setCronPaused(id string, paused bool) (string, error) {
	mu.Lock()
	defer mu.Unlock()
	idx := -1
	for i, it := range cfg.Items {
		if it.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", fmt.Errorf("未知脚本 id")
	}
	it := &cfg.Items[idx]
	if it.Type != "cron" || !it.Managed || it.CronManual {
		return "", fmt.Errorf("只有面板托管的 cron 条目可以停用/启用")
	}
	if it.CronPaused == paused {
		if paused {
			return "已是停用状态", nil
		}
		return "已是启用状态", nil
	}
	it.CronPaused = paused
	if err := saveConfig(); err != nil {
		it.CronPaused = !paused
		return "", fmt.Errorf("写 panel.json 失败: %v", err)
	}
	if err := syncCronBlock(); err != nil {
		it.CronPaused = !paused
		_ = saveConfig()
		return "", err
	}
	if paused {
		return "已停用（crontab 行已注释为 # sp-paused）", nil
	}
	return "已启用", nil
}
