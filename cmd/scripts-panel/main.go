// scripts-panel — 脚本集中管理面板
// 状态总览 / 启停 / 立即运行 / 日志 / 备份与恢复
package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed index.html plate.png clamp.png
var assets embed.FS

type Item struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Desc       string `json:"desc"`
	Type       string `json:"type"` // systemd | process | cron
	Unit       string `json:"unit,omitempty"`
	Schedule   string `json:"schedule,omitempty"`
	Match      string `json:"match,omitempty"`
	Cmd        string `json:"cmd,omitempty"`
	StopCmd    string `json:"stop_cmd,omitempty"`
	LogGlob    string `json:"log_glob,omitempty"`
	Script     string `json:"script,omitempty"`
	Lang       string `json:"lang,omitempty"`
	Managed    bool   `json:"managed,omitempty"`
	Imported   bool   `json:"imported,omitempty"`
	CronManual bool   `json:"cron_manual,omitempty"`
	CronPaused bool   `json:"cron_paused,omitempty"`
	Hidden     bool   `json:"hidden,omitempty"`
	Created    string `json:"created,omitempty"`
}

type Config struct {
	Title         string `json:"title"`
	Port          int    `json:"port"`
	ScriptsDir    string `json:"scripts_dir"`
	BackupDir     string `json:"backup_dir"`
	WebhookConfig string `json:"webhook_config,omitempty"`
	Items         []Item `json:"items"`
}

type ItemState struct {
	Item
	State    string `json:"state"` // running / stopped / scheduled / unknown
	SubState string `json:"sub_state,omitempty"`
	Enabled  string `json:"enabled,omitempty"`
	PID      int    `json:"pid,omitempty"`
	Uptime   string `json:"uptime,omitempty"`
	Mem      string `json:"mem,omitempty"`
	NextRun  string `json:"next_run,omitempty"`
	LogPath  string `json:"log_path,omitempty"`
	LogSize  int64  `json:"log_size,omitempty"`
	LogMtime string `json:"log_mtime,omitempty"`
	Tail     string `json:"tail,omitempty"`
}

type BackupInfo struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Time string `json:"time"`
}

var (
	cfg     Config
	cfgPath string
	mu      sync.Mutex // 串行化 备份/恢复
)

func runCmd(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// bracketEscape 把 pattern 首字符写成 [x]，避免 pgrep/pkill -f 匹配到自己的命令行
func bracketEscape(p string) string {
	if p == "" {
		return p
	}
	return "[" + p[:1] + "]" + p[1:]
}

func humanDur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	s := int(d.Seconds())
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	m := s / 60
	if m < 60 {
		return fmt.Sprintf("%dm%ds", m, s%60)
	}
	h := m / 60
	if h < 24 {
		return fmt.Sprintf("%dh%dm", h, m%60)
	}
	return fmt.Sprintf("%dd%dh", h/24, h%24)
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2fG", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fK", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%dB", n)
}

func tailFile(path string, maxLines int, maxBytes int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	size := st.Size()
	off := int64(0)
	if size > maxBytes {
		off = size - maxBytes
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return ""
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

// ---------- cron 解析 ----------

func parseField(field string, min, max int) func(int) bool {
	field = strings.TrimSpace(field)
	if field == "*" {
		return func(int) bool { return true }
	}
	allowed := map[int]bool{}
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		step := 1
		if i := strings.Index(part, "/"); i >= 0 {
			s, err := strconv.Atoi(part[i+1:])
			if err != nil || s <= 0 {
				continue
			}
			step = s
			part = part[:i]
		}
		lo, hi := min, max
		if part != "*" {
			if i := strings.Index(part, "-"); i >= 0 {
				a, e1 := strconv.Atoi(part[:i])
				b, e2 := strconv.Atoi(part[i+1:])
				if e1 != nil || e2 != nil {
					continue
				}
				lo, hi = a, b
			} else {
				v, err := strconv.Atoi(part)
				if err != nil {
					continue
				}
				lo, hi = v, v
			}
		}
		if lo < min {
			lo = min
		}
		if hi > max {
			hi = max
		}
		for v := lo; v <= hi; v += step {
			allowed[v] = true
		}
	}
	return func(v int) bool { return allowed[v] }
}

func cronNext(spec string, now time.Time) time.Time {
	fields := strings.Fields(spec)
	if len(fields) < 5 {
		return time.Time{}
	}
	mi := parseField(fields[0], 0, 59)
	ho := parseField(fields[1], 0, 23)
	dom := parseField(fields[2], 1, 31)
	mo := parseField(fields[3], 1, 12)
	dow := parseField(fields[4], 0, 6)
	t := now.Truncate(time.Minute).Add(time.Minute)
	limit := now.Add(400 * 24 * time.Hour)
	for t.Before(limit) {
		if mi(t.Minute()) && ho(t.Hour()) && dom(t.Day()) && mo(int(t.Month())) && dow(int(t.Weekday())) {
			return t
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}
}

// ---------- 状态采集 ----------

func collectOne(it Item, now time.Time) ItemState {
	st := ItemState{Item: it}
	// 日志
	logPath := ""
	if it.LogGlob != "" {
		if m, _ := filepath.Glob(it.LogGlob); len(m) > 0 {
			sort.Slice(m, func(i, j int) bool {
				fi, _ := os.Stat(m[i])
				fj, _ := os.Stat(m[j])
				if fi == nil || fj == nil {
					return m[i] < m[j]
				}
				return fi.ModTime().After(fj.ModTime())
			})
			logPath = m[0]
		}
	}
	if logPath != "" {
		if fst, err := os.Stat(logPath); err == nil {
			st.LogPath = logPath
			st.LogSize = fst.Size()
			st.LogMtime = fst.ModTime().Format("01-02 15:04:05")
		}
	}

	switch it.Type {
	case "systemd":
		out, err := runCmd("systemctl", "show", it.Unit,
			"-p", "ActiveState", "-p", "SubState", "-p", "MainPID", "-p", "UnitFileState")
		if err != nil {
			st.State = "unknown"
			st.SubState = err.Error()
			break
		}
		kv := map[string]string{}
		for _, ln := range strings.Split(out, "\n") {
			if i := strings.Index(ln, "="); i > 0 {
				kv[ln[:i]] = ln[i+1:]
			}
		}
		active := kv["ActiveState"]
		st.SubState = kv["SubState"]
		st.Enabled = kv["UnitFileState"]
		pid, _ := strconv.Atoi(kv["MainPID"])
		st.PID = pid
		switch active {
		case "active":
			st.State = "running"
			if pid > 0 {
				if ps, err := runCmd("ps", "-o", "etimes=,rss=", "-p", strconv.Itoa(pid)); err == nil && ps != "" {
					fs := strings.Fields(ps)
					if len(fs) >= 2 {
						et, _ := strconv.Atoi(fs[0])
						st.Uptime = humanDur(time.Duration(et) * time.Second)
						rss, _ := strconv.Atoi(fs[1])
						st.Mem = humanSize(int64(rss) * 1024)
					}
				}
			}
		default:
			st.State = "stopped"
		}
	case "process":
		out, err := runCmd("pgrep", "-f", bracketEscape(it.Match))
		if err == nil && out != "" {
			lines := strings.Split(out, "\n")
			pid, _ := strconv.Atoi(strings.TrimSpace(lines[0]))
			st.State = "running"
			st.PID = pid
			if pid > 0 {
				if ps, err := runCmd("ps", "-o", "etimes=,rss=", "-p", strconv.Itoa(pid)); err == nil && ps != "" {
					fs := strings.Fields(ps)
					if len(fs) >= 2 {
						et, _ := strconv.Atoi(fs[0])
						st.Uptime = humanDur(time.Duration(et) * time.Second)
						rss, _ := strconv.Atoi(fs[1])
						st.Mem = humanSize(int64(rss) * 1024)
					}
				}
			}
		} else {
			st.State = "stopped"
		}
	case "cron":
		st.State = "scheduled"
		if it.CronPaused {
			st.State = "paused"
		}
		if it.Schedule != "" && !it.CronPaused {
			if nx := cronNext(it.Schedule, now); !nx.IsZero() {
				st.NextRun = nx.Format("01-02 15:04")
			}
		}
	default:
		st.State = "unknown"
	}
	if st.State == "running" || st.State == "stopped" || st.State == "scheduled" || st.State == "paused" {
		if st.LogPath != "" {
			st.Tail = tailFile(st.LogPath, 12, 4096)
		}
	}
	return st
}

func collectAll() []ItemState {
	now := time.Now()
	res := make([]ItemState, 0, len(cfg.Items))
	for _, it := range cfg.Items {
		res = append(res, collectOne(it, now))
	}
	return res
}

// ---------- 动作 ----------

func doAction(it Item, act string) (string, error) {
	switch it.Type {
	case "systemd":
		if it.Unit == "" {
			return "", fmt.Errorf("unit 为空")
		}
		switch act {
		case "start", "stop", "restart":
			if act == "start" && it.Managed {
				_, _ = runCmd("systemctl", "enable", it.Unit)
			}
			out, err := runCmd("systemctl", act, it.Unit)
			if err != nil {
				return out, fmt.Errorf("systemctl %s: %v %s", act, err, out)
			}
			return out, nil
		}
		return "", fmt.Errorf("不支持的动作: %s", act)
	case "process":
		switch act {
		case "start":
			if it.Cmd == "" {
				return "", fmt.Errorf("未配置启动命令")
			}
			cmd := exec.Command("sh", "-c", it.Cmd)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if err := cmd.Start(); err != nil {
				return "", err
			}
			return fmt.Sprintf("已启动 pid %d", cmd.Process.Pid), nil
		case "stop":
			if it.StopCmd != "" {
				out, err := runCmd("sh", "-c", it.StopCmd)
				return out, err
			}
			out, err := runCmd("pkill", "-f", stopPattern(it))
			return out, err
		}
		return "", fmt.Errorf("不支持的动作: %s", act)
	case "cron":
		if act != "run" {
			return "", fmt.Errorf("不支持的动作: %s", act)
		}
		if it.Cmd == "" {
			return "", fmt.Errorf("该条目没有可执行命令")
		}
		cmd := exec.Command("sh", "-c", it.Cmd)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return "", err
		}
		go cmd.Wait()
		return fmt.Sprintf("已触发 pid %d", cmd.Process.Pid), nil
	}
	return "", fmt.Errorf("未知类型")
}

// ---------- 备份 / 恢复 ----------

func createBackup() (BackupInfo, error) {
	if err := os.MkdirAll(cfg.BackupDir, 0o755); err != nil {
		return BackupInfo{}, err
	}
	name := "scripts-backup-" + time.Now().Format("20060102-150405") + ".tar.gz"
	dst := filepath.Join(cfg.BackupDir, name)
	f, err := os.Create(dst)
	if err != nil {
		return BackupInfo{}, err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	addBytes := func(name string, data []byte) {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: time.Now()})
		_, _ = tw.Write(data)
	}
	// 1. 脚本目录（跳过 backups / bin）
	_ = filepath.Walk(cfg.ScriptsDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(cfg.ScriptsDir, path)
		if rel == "." {
			return nil
		}
		base := strings.Split(rel, string(os.PathSeparator))[0]
		if base == "backups" || base == "bin" || base == "logs" || base == "trash" || base == "panel.log" {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return nil
		}
		hdr.Name = "scripts/" + filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return nil
		}
		src, err := os.Open(path)
		if err != nil {
			return nil
		}
		_, _ = io.Copy(tw, src)
		src.Close()
		return nil
	})
	// 2. crontab
	if out, err := runCmd("crontab", "-l"); err == nil {
		addBytes("meta/crontab.txt", []byte(out+"\n"))
	}
	// 3. systemd units（面板自身 + 受管的 sp-*.service + 条目里登记的 unit）
	units := []string{"scripts-panel.service"}
	if m, _ := filepath.Glob("/etc/systemd/system/sp-*.service"); len(m) > 0 {
		for _, f := range m {
			units = append(units, filepath.Base(f))
		}
	}
	for _, it := range cfg.Items {
		if it.Type == "systemd" && it.Unit != "" {
			units = append(units, it.Unit)
		}
	}
	seen := map[string]bool{}
	for _, u := range units {
		if seen[u] {
			continue
		}
		seen[u] = true
		if b, err := os.ReadFile(filepath.Join("/etc/systemd/system", u)); err == nil {
			addBytes("meta/units/"+u, b)
		}
	}
	if err := tw.Close(); err != nil {
		f.Close()
		os.Remove(dst)
		return BackupInfo{}, err
	}
	if err := gz.Close(); err != nil {
		f.Close()
		os.Remove(dst)
		return BackupInfo{}, err
	}
	f.Close()
	st, _ := os.Stat(dst)
	return BackupInfo{Name: name, Size: st.Size(), Time: st.ModTime().Format("2006-01-02 15:04:05")}, nil
}

func listBackups() []BackupInfo {
	res := []BackupInfo{}
	m, _ := filepath.Glob(filepath.Join(cfg.BackupDir, "scripts-backup-*.tar.gz"))
	sort.Sort(sort.Reverse(sort.StringSlice(m)))
	for _, p := range m {
		if st, err := os.Stat(p); err == nil {
			res = append(res, BackupInfo{Name: filepath.Base(p), Size: st.Size(), Time: st.ModTime().Format("2006-01-02 15:04:05")})
		}
	}
	return res
}

func restoreBackup(name string) (int, error) {
	// 防目录穿越
	if filepath.Base(name) != name || !strings.HasPrefix(name, "scripts-backup-") || !strings.HasSuffix(name, ".tar.gz") {
		return 0, fmt.Errorf("非法备份名")
	}
	src := filepath.Join(cfg.BackupDir, name)
	f, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	n := 0
	root := filepath.Clean(cfg.ScriptsDir)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return n, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if !strings.HasPrefix(hdr.Name, "scripts/") {
			continue
		}
		rel := strings.TrimPrefix(hdr.Name, "scripts/")
		rel = filepath.Clean(rel)
		if strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) || strings.HasPrefix(rel, "backups") {
			continue
		}
		target := filepath.Join(root, rel)
		if !strings.HasPrefix(target, root+string(os.PathSeparator)) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return n, err
		}
		mode := os.FileMode(hdr.Mode)
		if mode == 0 {
			mode = 0o644
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
		if err != nil {
			return n, err
		}
		if _, err := io.Copy(out, tr); err != nil {
			out.Close()
			return n, err
		}
		out.Close()
		n++
	}
	_, _ = runCmd("systemctl", "daemon-reload")
	return n, nil
}

// ---------- HTTP ----------

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func defaultConfigPath() string {
	if root := strings.TrimSpace(os.Getenv("SP_ROOT")); root != "" {
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
		return filepath.Join(root, "panel.json")
	}
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		p := filepath.Join(filepath.Dir(filepath.Dir(exe)), "panel.json")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if _, err := os.Stat("panel.json"); err == nil {
		return "panel.json"
	}
	return "panel.json"
}

func main() {
	var listen string
	var alertUnit, alertMsg string
	flag.StringVar(&cfgPath, "config", "", "配置文件路径（默认：$SP_ROOT/panel.json，或二进制上级目录/panel.json）")
	flag.StringVar(&listen, "listen", "", "监听地址，如 :8799（默认取配置里的 port）")
	flag.StringVar(&alertUnit, "alert", "", "发送 systemd 失败告警（传入 unit 名）")
	flag.StringVar(&alertMsg, "alert-msg", "", "告警附加信息")
	flag.Parse()

	if strings.TrimSpace(cfgPath) == "" {
		cfgPath = defaultConfigPath()
	}
	absCfg, err := filepath.Abs(cfgPath)
	if err != nil {
		log.Fatalf("解析配置路径失败: %v", err)
	}
	cfgDir := filepath.Dir(absCfg)

	b, err := os.ReadFile(cfgPath)
	if err != nil {
		log.Fatalf("读配置失败: %v", err)
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		log.Fatalf("解析配置失败: %v", err)
	}
	if strings.TrimSpace(cfg.ScriptsDir) == "" {
		log.Fatalf("配置缺少 scripts_dir: %s", cfgPath)
	}
	if !filepath.IsAbs(cfg.ScriptsDir) {
		cfg.ScriptsDir = filepath.Join(cfgDir, cfg.ScriptsDir)
	}
	cfg.ScriptsDir = filepath.Clean(cfg.ScriptsDir)
	if cfg.BackupDir == "" {
		cfg.BackupDir = filepath.Join(cfg.ScriptsDir, "backups")
	} else if !filepath.IsAbs(cfg.BackupDir) {
		cfg.BackupDir = filepath.Join(cfgDir, cfg.BackupDir)
	}
	cfg.BackupDir = filepath.Clean(cfg.BackupDir)
	if cfg.WebhookConfig != "" && !filepath.IsAbs(cfg.WebhookConfig) {
		cfg.WebhookConfig = filepath.Join(cfgDir, cfg.WebhookConfig)
	}
	if cfg.Port == 0 {
		cfg.Port = 8799
	}
	if alertUnit != "" {
		runAlert(alertUnit, alertMsg)
		return
	}
	if listen == "" {
		listen = fmt.Sprintf(":%d", cfg.Port)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		page, _ := assets.ReadFile("index.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(page)
	})
	mux.HandleFunc("/clamp.png", func(w http.ResponseWriter, r *http.Request) {
		img, _ := assets.ReadFile("clamp.png")
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(img)
	})
	mux.HandleFunc("/plate.png", func(w http.ResponseWriter, r *http.Request) {
		img, _ := assets.ReadFile("plate.png")
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(img)
	})
	mux.HandleFunc("/api/webhook", handleWebhook)
	mux.HandleFunc("/api/events", handleEvents)
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		wh := loadWebhook()
		writeJSON(w, map[string]any{
			"title":       cfg.Title,
			"time":        time.Now().Format("2006-01-02 15:04:05"),
			"items":       collectAll(),
			"backups":     listBackups(),
			"scripts_dir": cfg.ScriptsDir,
			"backup_dir":  cfg.BackupDir,
			"webhook":     map[string]any{"enabled": wh.Enabled},
		})
	})
	mux.HandleFunc("/api/log", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
		if lines <= 0 || lines > 2000 {
			lines = 200
		}
		for _, it := range cfg.Items {
			if it.ID != id {
				continue
			}
			st := collectOne(it, time.Now())
			body := ""
			if st.LogPath != "" {
				body = tailFile(st.LogPath, lines, 512*1024)
			}
			writeJSON(w, map[string]any{"id": id, "path": st.LogPath, "text": body})
			return
		}
		http.Error(w, "not found", 404)
	})
	mux.HandleFunc("/api/action", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", 405)
			return
		}
		id := r.URL.Query().Get("id")
		act := r.URL.Query().Get("act")
		if act == "pause" || act == "resume" {
			out, err := setCronPaused(id, act == "pause")
			if err != nil {
				writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "out": out})
				return
			}
			writeJSON(w, map[string]any{"ok": true, "out": out})
			return
		}
		for _, it := range cfg.Items {
			if it.ID != id {
				continue
			}
			out, err := doAction(it, act)
			if err != nil {
				writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "out": out})
				return
			}
			writeJSON(w, map[string]any{"ok": true, "out": out})
			return
		}
		writeJSON(w, map[string]any{"ok": false, "error": "未知脚本 id"})
	})
	mux.HandleFunc("/api/items", handleItems)
	mux.HandleFunc("/api/items/visibility", handleItemVisibility)
	mux.HandleFunc("/api/import/scan", handleImportScan)
	mux.HandleFunc("/api/import", handleImport)
	mux.HandleFunc("/api/template", handleTemplate)
	mux.HandleFunc("/api/script", handleScript)
	mux.HandleFunc("/api/backup", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", 405)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		info, err := createBackup()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "backup": info})
	})
	mux.HandleFunc("/api/backups", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, listBackups())
	})
	mux.HandleFunc("/api/backups/download", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("name")
		if filepath.Base(name) != name || !strings.HasSuffix(name, ".tar.gz") {
			http.Error(w, "bad name", 400)
			return
		}
		p := filepath.Join(cfg.BackupDir, name)
		if _, err := os.Stat(p); err != nil {
			http.Error(w, "not found", 404)
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		w.Header().Set("Content-Type", "application/gzip")
		http.ServeFile(w, r, p)
	})
	mux.HandleFunc("/api/backups/restore", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", 405)
			return
		}
		name := r.URL.Query().Get("name")
		mu.Lock()
		defer mu.Unlock()
		pre, err := createBackup()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "恢复前自动备份失败: " + err.Error()})
			return
		}
		n, err := restoreBackup(name)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "pre_backup": pre.Name})
			return
		}
		// 恢复后重读 panel.json，并让 crontab 的 sp-jobs 块与恢复后的条目保持一致
		_ = reloadConfig()
		_ = syncCronBlock()
		writeJSON(w, map[string]any{"ok": true, "restored_files": n, "pre_backup": pre.Name})
	})
	mux.HandleFunc("/api/backups/delete", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", 405)
			return
		}
		name := r.URL.Query().Get("name")
		if filepath.Base(name) != name || !strings.HasPrefix(name, "scripts-backup-") || !strings.HasSuffix(name, ".tar.gz") {
			writeJSON(w, map[string]any{"ok": false, "error": "非法备份名"})
			return
		}
		if err := os.Remove(filepath.Join(cfg.BackupDir, name)); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	srv := &http.Server{Addr: listen, Handler: mux}
	log.Printf("scripts-panel 启动: http://%s  scripts_dir=%s backups=%s items=%d", listen, cfg.ScriptsDir, cfg.BackupDir, len(cfg.Items))
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

var _ = bufio.NewReader
