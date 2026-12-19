// import.go — 导入 jobs/ 下已有脚本（按 SPEC.md v1.0 探测元数据并登记到 panel.json）
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type jobManifest struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Desc     string            `json:"desc"`
	Type     string            `json:"type"`
	Schedule string            `json:"schedule"`
	Lang     string            `json:"lang"`
	Venv     bool              `json:"venv"`
	Env      map[string]string `json:"env"`
	Log      string            `json:"log"`
}

type importCand struct {
	ID            string            `json:"id"`
	Dir           string            `json:"dir"`
	Script        string            `json:"script"`
	Lang          string            `json:"lang"`
	Name          string            `json:"name"`
	Desc          string            `json:"desc"`
	Type          string            `json:"type"`
	Schedule      string            `json:"schedule"`
	Log           string            `json:"log"`
	Venv          bool              `json:"venv"`
	Env           map[string]string `json:"env,omitempty"`
	HasJob        bool              `json:"has_job"`
	ManualCron    string            `json:"manual_cron,omitempty"` // crontab 里手工行（原样）
	ExistingUnit  string            `json:"existing_unit,omitempty"`
	Note          string            `json:"note,omitempty"`
	Preview       string            `json:"preview,omitempty"`
	JobRaw        string            `json:"job_raw,omitempty"`
}

type importReq struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Desc     string            `json:"desc"`
	Type     string            `json:"type"`
	Lang     string            `json:"lang"`
	Schedule string            `json:"schedule"`
	Log      string            `json:"log"`
	Venv     bool              `json:"venv"`
	Env      map[string]string `json:"env"`
}

func jobScript(id string) (dir, script, lang string, ok bool) {
	dir = filepath.Join(jobsDir(), id)
	for _, c := range []struct{ f, l string }{{"main.py", "python"}, {"main.sh", "bash"}} {
		p := filepath.Join(dir, c.f)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return dir, p, c.l, true
		}
	}
	return dir, "", "", false
}

// crontabLines 返回 sp-jobs 标记块之外的行
func crontabManualLines() []string {
	cur, err := runCmd("crontab", "-l")
	if err != nil && !strings.Contains(strings.ToLower(cur), "no crontab") {
		return nil
	}
	var out []string
	in := false
	for _, ln := range strings.Split(strings.ReplaceAll(cur, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(ln)
		if t == cronBegin {
			in = true
			continue
		}
		if in {
			if t == cronEnd {
				in = false
			}
			continue
		}
		if t != "" && !strings.HasPrefix(t, "#") {
			out = append(out, ln)
		}
	}
	return out
}

func findManualCron(script string) string {
	for _, ln := range crontabManualLines() {
		if strings.Contains(ln, script) || strings.Contains(ln, filepath.Dir(script)+"/") {
			return ln
		}
	}
	return ""
}

func findUnitByScript(script string) string {
	ents, _ := os.ReadDir(unitDir())
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".service") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(unitDir(), e.Name()))
		if err != nil {
			continue
		}
		for _, ln := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(ln), "ExecStart=") && strings.Contains(ln, script) {
				return e.Name()
			}
		}
	}
	return ""
}

// readHead 读取文件开头若干行（最多 maxBytes），用于导入前预览
func readHead(path string, maxLines, maxBytes int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if len(b) > maxBytes {
		b = b[:maxBytes]
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) > maxLines {
		lines = lines[:maxLines]
		lines = append(lines, "…（已截断，完整内容见 "+path+"）")
	}
	return strings.Join(lines, "\n")
}

func scanImport() []importCand {
	mu.Lock()
	known := map[string]bool{}
	for _, it := range cfg.Items {
		known[it.ID] = true
	}
	mu.Unlock()

	ents, _ := os.ReadDir(jobsDir())
	ids := []string{}
	for _, e := range ents {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)

	res := []importCand{}
	for _, id := range ids {
		if known[id] {
			continue
		}
		dir, script, lang, ok := jobScript(id)
		if !ok {
			continue
		}
		c := importCand{
			ID: id, Dir: dir, Script: script, Lang: lang, Name: id,
			Log: filepath.Join(logsDir(), id+".log"), Type: "process", Env: map[string]string{},
		}
		c.Preview = readHead(script, 18, 1800)
		if b, err := os.ReadFile(filepath.Join(dir, "job.json")); err == nil {
			c.JobRaw = strings.TrimSpace(string(b))
			var m jobManifest
			if json.Unmarshal(b, &m) == nil {
				c.HasJob = true
				if m.Name != "" {
					c.Name = m.Name
				}
				c.Desc = m.Desc
				if m.Lang == "python" || m.Lang == "bash" {
					c.Lang = m.Lang
				}
				if m.Type == "process" || m.Type == "cron" || m.Type == "systemd" {
					c.Type = m.Type
				}
				c.Schedule = m.Schedule
				c.Venv = m.Venv
				if m.Env != nil {
					c.Env = m.Env
				}
				if m.Log != "" {
					c.Log = m.Log
				}
			}
		}
		if mc := findManualCron(script); mc != "" {
			c.ManualCron = mc
			fs := strings.Fields(mc)
			if c.Schedule == "" && len(fs) >= 6 {
				c.Schedule = strings.Join(fs[:5], " ")
			}
			if !c.HasJob || c.Type == "process" {
				c.Type = "cron"
			}
		}
		if u := findUnitByScript(script); u != "" {
			c.ExistingUnit = u
			if !c.HasJob {
				c.Type = "systemd"
			}
		}
		if c.Type == "cron" && c.Schedule == "" {
			c.Note = "缺 cron 表达式，导入前请填写"
		}
		if c.Type == "systemd" && c.ExistingUnit == "" {
			c.Note = "将生成 sp-" + id + ".service"
		}
		if c.ManualCron != "" {
			if c.Note != "" {
				c.Note += "；"
			}
			c.Note += "crontab 已有手工行，导入只登记不重复写 cron"
		}
		res = append(res, c)
	}
	return res
}

func handleImportScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", 405)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "candidates": scanImport()})
}

func handleImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	var req importReq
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
	req.Log = strings.TrimSpace(req.Log)
	if !idRe.MatchString(req.ID) {
		writeJSON(w, map[string]any{"ok": false, "error": "id 不合法"})
		return
	}
	if req.Name == "" {
		req.Name = req.ID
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
			writeJSON(w, map[string]any{"ok": false, "error": "cron 表达式需为 5 段且能解析"})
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
			writeJSON(w, map[string]any{"ok": false, "error": "id 已在面板登记: " + req.ID})
			return
		}
	}
	dir, script, _, ok := jobScript(req.ID)
	if !ok {
		writeJSON(w, map[string]any{"ok": false, "error": "jobs/" + req.ID + " 下找不到 main.py 或 main.sh"})
		return
	}
	_ = os.Chmod(script, 0o755)

	runBin := "/usr/bin/python3 " + shellQuote(script)
	if req.Lang == "bash" {
		runBin = "/bin/bash " + shellQuote(script)
	}
	if req.Type == "cron" {
		runBin += " --once"
	}
	if req.Venv {
		venvPy := filepath.Join(dir, ".venv", "bin", "python")
		if _, err := os.Stat(venvPy); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "声明了 venv 但找不到 " + venvPy})
			return
		}
		if req.Lang == "python" {
			runBin = shellQuote(venvPy) + " " + shellQuote(script)
			if req.Type == "cron" {
				runBin += " --once"
			}
		}
	}
	// 非敏感环境变量前置：env 'K=V' ...
	if len(req.Env) > 0 {
		keys := make([]string, 0, len(req.Env))
		for k := range req.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := []string{"env"}
		for _, k := range keys {
			parts = append(parts, shellQuote(k+"="+req.Env[k]))
		}
		runBin = strings.Join(parts, " ") + " " + runBin
	}

	logPath := req.Log
	if logPath == "" {
		logPath = filepath.Join(logsDir(), req.ID+".log")
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "创建日志目录失败: " + err.Error()})
		return
	}
	runCmdStr := fmt.Sprintf("cd %s && %s >> %s 2>&1", shellQuote(dir), runBin, shellQuote(logPath))

	it := Item{
		ID: req.ID, Name: req.Name, Desc: req.Desc, Type: req.Type, Lang: req.Lang,
		Script: script, LogGlob: logPath, Managed: true, Imported: true,
		Created: time.Now().Format("2006-01-02 15:04"),
	}
	createdUnit := ""
	unitWritten := false

	switch req.Type {
	case "process":
		it.Cmd = runCmdStr
		it.Match = script
	case "cron":
		it.Schedule = req.Schedule
		it.Cmd = runCmdStr
		if findManualCron(script) != "" {
			it.CronManual = true // 手工 crontab 行已存在：只登记，不写标记块
		}
	case "systemd":
		if u := findUnitByScript(script); u != "" {
			it.Unit = u // 复用已有 unit，不改写
		} else {
			it.Unit = "sp-" + req.ID + ".service"
			unit := systemdUnit(req.Name, dir, runBin, logPath)
			if err := os.WriteFile(filepath.Join(unitDir(), it.Unit), []byte(unit), 0o644); err != nil {
				writeJSON(w, map[string]any{"ok": false, "error": "写 systemd unit 失败: " + err.Error()})
				return
			}
			createdUnit = it.Unit
			unitWritten = true
			_, _ = runCmd("systemctl", "daemon-reload")
		}
	}

	cfg.Items = append(cfg.Items, it)
	if err := saveConfig(); err != nil {
		cfg.Items = cfg.Items[:len(cfg.Items)-1]
		if unitWritten {
			_ = os.Remove(filepath.Join(unitDir(), createdUnit))
			_, _ = runCmd("systemctl", "daemon-reload")
		}
		writeJSON(w, map[string]any{"ok": false, "error": "写 panel.json 失败: " + err.Error()})
		return
	}
	if req.Type == "cron" && !it.CronManual {
		if err := syncCronBlock(); err != nil {
			cfg.Items = cfg.Items[:len(cfg.Items)-1]
			_ = saveConfig()
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	writeJSON(w, map[string]any{"ok": true, "item": it})
}
