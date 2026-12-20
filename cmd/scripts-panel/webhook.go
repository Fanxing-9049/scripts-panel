package main

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type TelegramConfig struct {
	BotToken string `json:"bot_token"`
	ChatID   string `json:"chat_id"`
	Proxy    string `json:"proxy,omitempty"`
}

type WebhookFile struct {
	Enabled    bool           `json:"enabled"`
	Token      string         `json:"token"`
	EventsFile string         `json:"events_file,omitempty"`
	Telegram   TelegramConfig `json:"telegram"`
	// 推送路由：默认 Info 只落盘，Warning/Error 才推 Telegram
	NotifyMinSeverity string   `json:"notify_min_severity,omitempty"`
	NotifyEvents      []string `json:"notify_events,omitempty"`
	QuietEvents       []string `json:"quiet_events,omitempty"`
}

type WebhookEvent struct {
	Event       string `json:"event"`
	ID          string `json:"id,omitempty"`
	Msg         string `json:"msg,omitempty"`
	Message     string `json:"message,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Source      string `json:"source,omitempty"`
	Severity    string `json:"severity,omitempty"`
	Action      string `json:"action,omitempty"`
	TS          string `json:"ts,omitempty"`
	User        *struct {
		Name string `json:"name"`
		ID   string `json:"id"`
	} `json:"user,omitempty"`
	Item *struct {
		Name string `json:"name"`
		ID   string `json:"id"`
		Type string `json:"type"`
	} `json:"item,omitempty"`
	Server *struct {
		Name string `json:"name"`
	} `json:"server,omitempty"`
}

type EventRecord struct {
	Time     string `json:"time"`
	Event    string `json:"event"`
	ID       string `json:"id,omitempty"`
	Msg      string `json:"msg,omitempty"`
	Source   string `json:"source,omitempty"`
	Severity string `json:"severity,omitempty"`
	Action   string `json:"action,omitempty"`
	Result   string `json:"result,omitempty"`
}

var (
	whMu     sync.Mutex
	whCfg    WebhookFile
	whMod    time.Time
	whLoaded bool

	dedupeMu sync.Mutex
	dedupe   = map[string]time.Time{}
)

func webhookConfigPath() string {
	if cfg.WebhookConfig != "" {
		return cfg.WebhookConfig
	}
	return filepath.Join(cfg.ScriptsDir, "webhook.json")
}

// loadWebhook 读取并缓存 webhook 配置（按 mtime 热更新）。
func loadWebhook() WebhookFile {
	path := webhookConfigPath()
	st, err := os.Stat(path)
	if err != nil {
		return WebhookFile{}
	}
	whMu.Lock()
	defer whMu.Unlock()
	if whLoaded && st.ModTime().Equal(whMod) {
		return whCfg
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return WebhookFile{}
	}
	var w WebhookFile
	if err := json.Unmarshal(b, &w); err != nil {
		logf("webhook 配置解析失败 %s: %v", path, err)
		return WebhookFile{}
	}
	if w.EventsFile == "" {
		w.EventsFile = filepath.Join(cfg.ScriptsDir, "logs", "panel_events.jsonl")
	}
	whCfg, whMod, whLoaded = w, st.ModTime(), true
	return w
}

func tokenOK(want, got string) bool {
	if want == "" || got == "" || len(want) != len(got) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

func appendEvent(w WebhookFile, rec EventRecord) {
	if w.EventsFile == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(w.EventsFile), 0o755); err != nil {
		return
	}
	// 超过 5MB 轮转一份 .1
	if st, err := os.Stat(w.EventsFile); err == nil && st.Size() > 5*1024*1024 {
		_ = os.Remove(w.EventsFile + ".1")
		_ = os.Rename(w.EventsFile, w.EventsFile+".1")
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	f, err := os.OpenFile(w.EventsFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

func isDuplicate(key string, window time.Duration) bool {
	now := time.Now()
	dedupeMu.Lock()
	defer dedupeMu.Unlock()
	for k, t := range dedupe {
		if now.Sub(t) > 10*time.Minute {
			delete(dedupe, k)
		}
	}
	if t, ok := dedupe[key]; ok && now.Sub(t) < window {
		return true
	}
	dedupe[key] = now
	return false
}

func sendTelegram(tg TelegramConfig, text string) error {
	if tg.BotToken == "" || tg.ChatID == "" {
		return fmt.Errorf("telegram 未配置")
	}
	form := url.Values{}
	form.Set("chat_id", tg.ChatID)
	form.Set("text", text)
	tr := &http.Transport{}
	if tg.Proxy != "" {
		if pu, err := url.Parse(tg.Proxy); err == nil {
			tr.Proxy = http.ProxyURL(pu)
		}
	}
	client := &http.Client{Timeout: 15 * time.Second, Transport: tr}
	resp, err := client.PostForm("https://api.telegram.org/bot"+tg.BotToken+"/sendMessage", form)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != 200 {
		return fmt.Errorf("telegram HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	_ = json.Unmarshal(body, &out)
	if !out.OK {
		return fmt.Errorf("telegram: %s", out.Description)
	}
	return nil
}

var eventLabels = map[string]string{
	"systemd.failed":          "系统服务失败",
	"systemd.recovered":       "系统服务已恢复",
	"docker.die":              "容器已退出",
	"docker.oom":              "容器内存溢出",
	"docker.restart":          "容器已重启",
	"docker.unhealthy":        "容器健康检查异常",
	"vps.resource":            "VPS 资源告警",
	"vps.resource.recover":    "VPS 资源已恢复",
	"vps.ssh.login":           "VPS SSH 登录",
	"vps.backup.failed":       "VPS 备份失败",
	"vps.backup.ok":           "VPS 备份完成",
	"vps.tls.renew":           "VPS 证书续期",
	"vps.ed2k.new":            "VPS 新增 ED2K 链接",
	"vps.test":                "VPS 测试通知",
	"vps.test.warn":           "VPS 告警测试",
	"ingest.alert":            "入库告警",
	"ingest.moved":            "入库完成",
	"ingest.emby":             "Emby 刷新",
	"ingest.test":             "入库测试",
	"jav.strm.filled":         "JAV strm 已补全",
	"cron.ok":                 "定时任务完成",
	"cron.failed":             "定时任务失败",
	"cron.issue":              "定时任务有异常",
	"cron.activity":           "定时任务有产出",
	"cron.digest":             "定时任务日报",
	"playback.start":          "播放开始",
	"playback.stop":           "播放停止",
	"playback.pause":          "播放暂停",
	"playback.unpause":        "播放继续",
	"library.new":             "媒体库新增",
	"system.notificationtest": "系统通知测试",
}

var sourceLabels = map[string]string{
	"systemd":     "NAS 系统服务",
	"vps-systemd": "VPS 系统服务",
	"nas-docker":  "NAS Docker",
	"vps-docker":  "VPS Docker",
	"vps":         "VPS",
	"ingest":      "入库监控",
	"cron":        "定时任务",
	"dvmm-watch":  "DVMM 上传监控",
	"emby":        "Emby",
}

var severityLabels = map[string]string{
	"Error":   "错误",
	"Warning": "警告",
	"Info":    "信息",
}

var resultLabels = map[string]string{
	"duplicate-suppressed": "重复已抑制",
	"action-ok":            "动作成功",
	"action-error":         "动作失败",
}

func labelFor(m map[string]string, k string) string {
	if v, ok := m[k]; ok && v != "" {
		return v
	}
	return k
}

func normalizeSeverity(event, sev string) string {
	l := strings.ToLower(event)
	if strings.Contains(l, "failed") || strings.Contains(l, "error") ||
		strings.Contains(l, "oom") || strings.Contains(l, "die") {
		return "Error"
	}
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "error", "critical", "fatal", "err":
		return "Error"
	case "warning", "warn":
		return "Warning"
	default:
		return "Info"
	}
}

func severityRank(sev string) int {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "error", "critical", "fatal":
		return 3
	case "warning", "warn":
		return 2
	default:
		return 1
	}
}

func matchEventPatterns(patterns []string, event string) bool {
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if p == event {
			return true
		}
		if strings.HasSuffix(p, "*") && strings.HasPrefix(event, strings.TrimSuffix(p, "*")) {
			return true
		}
	}
	return false
}

func shouldPushEvent(w WebhookFile, event, severity string) (bool, string) {
	if matchEventPatterns(w.QuietEvents, event) {
		return false, "quiet"
	}
	min := w.NotifyMinSeverity
	if min == "" {
		min = "Warning"
	}
	if severityRank(severity) >= severityRank(min) || matchEventPatterns(w.NotifyEvents, event) {
		return true, ""
	}
	return false, "severity"
}

func handleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	wh := loadWebhook()
	if !wh.Enabled || wh.Token == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "webhook 未启用"})
		return
	}
	tok := r.Header.Get("X-Webhook-Token")
	if tok == "" {
		tok = r.URL.Query().Get("token")
	}
	if !tokenOK(wh.Token, tok) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	var ev WebhookEvent
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &ev); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "JSON 解析失败: " + err.Error()})
			return
		}
	}
	// 也支持 query 传 event/id/msg
	if ev.Event == "" {
		ev.Event = r.URL.Query().Get("event")
	}
	if ev.ID == "" {
		ev.ID = r.URL.Query().Get("id")
	}
	if ev.Msg == "" {
		ev.Msg = r.URL.Query().Get("msg")
	}
	if ev.Event == "" {
		ev.Event = "unknown"
	}
	if ev.Msg == "" {
		ev.Msg = ev.Message
	}
	if ev.Msg == "" {
		ev.Msg = strings.TrimSpace(ev.Title)
		if ev.Description != "" {
			if ev.Msg != "" {
				ev.Msg += "\n"
			}
			ev.Msg += ev.Description
		}
	}
	if ev.Source == "" && ev.Server != nil {
		ev.Source = ev.Server.Name
	}
	if ev.ID == "" && ev.Item != nil {
		if ev.Item.Name != "" {
			ev.ID = ev.Item.Name
		} else {
			ev.ID = ev.Item.ID
		}
	}
	if ev.Msg != "" && ev.Item != nil && ev.Item.Name != "" && !strings.Contains(ev.Msg, ev.Item.Name) {
		ev.Msg += "\n条目：" + ev.Item.Name
	}
	if ev.User != nil && ev.User.Name != "" {
		ev.Msg += "\n用户：" + ev.User.Name
	}
	now := time.Now()
	sev := normalizeSeverity(ev.Event, ev.Severity)
	rec := EventRecord{
		Time:     now.Format("2006-01-02 15:04:05"),
		Event:    ev.Event,
		ID:       ev.ID,
		Msg:      ev.Msg,
		Source:   ev.Source,
		Severity: sev,
		Action:   ev.Action,
	}
	resp := map[string]any{"ok": true, "event": ev.Event, "telegram": false, "severity": sev}
	key := ev.Event + "|" + ev.ID + "|" + ev.Msg
	if isDuplicate(key, 60*time.Second) {
		resp["duplicate"] = true
		rec.Result = "duplicate-suppressed"
		appendEvent(wh, rec)
		writeJSON(w, resp)
		return
	}
	// 可选动作：body 里带 action=restart/start/stop/run + id
	if ev.Action != "" && ev.ID != "" {
		for _, it := range cfg.Items {
			if it.ID != ev.ID {
				continue
			}
			out, err := doAction(it, ev.Action)
			if err != nil {
				rec.Result = "action-error: " + err.Error()
				resp["action_ok"] = false
				resp["action_error"] = err.Error()
				if out != "" {
					resp["action_out"] = out
				}
			} else {
				rec.Result = "action-ok"
				resp["action_ok"] = true
				resp["action_out"] = out
			}
			break
		}
	}
	text := fmt.Sprintf("[脚本面板] [%s] %s", labelFor(severityLabels, sev), labelFor(eventLabels, ev.Event))
	if ev.ID != "" {
		text += "\n对象：" + ev.ID
	}
	if ev.Source != "" {
		text += "\n来源：" + labelFor(sourceLabels, ev.Source)
	}
	if ev.Msg != "" {
		text += "\n" + ev.Msg
	}
	if rec.Result != "" {
		text += "\n结果：" + labelFor(resultLabels, rec.Result)
	}
	text += "\n时间：" + rec.Time
	if len(text) > 3800 {
		text = text[:3800] + "…"
	}
	push, why := shouldPushEvent(wh, ev.Event, sev)
	if !push {
		resp["telegram_suppressed"] = why
		appendEvent(wh, rec)
		writeJSON(w, resp)
		return
	}
	if err := sendTelegram(wh.Telegram, text); err != nil {
		resp["telegram_error"] = err.Error()
	} else {
		resp["telegram"] = true
	}
	appendEvent(wh, rec)
	writeJSON(w, resp)
}

func handleEvents(w http.ResponseWriter, r *http.Request) {
	wh := loadWebhook()
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconvAtoi(v); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	out := []json.RawMessage{}
	if wh.EventsFile != "" {
		if txt := tailFile(wh.EventsFile, limit, 1024*1024); txt != "" {
			for _, ln := range strings.Split(txt, "\n") {
				ln = strings.TrimSpace(ln)
				if ln == "" || !strings.HasPrefix(ln, "{") {
					continue
				}
				if json.Valid([]byte(ln)) {
					out = append(out, json.RawMessage(ln))
				}
			}
		}
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	writeJSON(w, map[string]any{"ok": true, "events": out})
}

// runAlert 是 systemd OnFailure 用的模式：POST 到本机 panel；panel 不可达时直接发 Telegram。
func runAlert(unit, msg string) {
	wh := loadWebhook()
	if unit == "" {
		unit = "unknown"
	}
	if msg == "" {
		msg = "systemd unit " + unit + " entered failed state"
	}
	ev := WebhookEvent{Event: "systemd.failed", ID: unit, Msg: msg, Source: "systemd", Severity: "Error"}
	payload, _ := json.Marshal(ev)
	port := cfg.Port
	if port == 0 {
		port = 8799
	}
	target := fmt.Sprintf("http://127.0.0.1:%d/api/webhook", port)
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(payload))
	if err == nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Webhook-Token", wh.Token)
		client := &http.Client{Timeout: 8 * time.Second}
		var resp *http.Response
		resp, err = client.Do(req)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if resp.StatusCode == 200 {
				fmt.Printf("webhook alert sent: %s\n", strings.TrimSpace(string(body)))
				return
			}
			err = fmt.Errorf("panel HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
	}
	// 回退：直接发 Telegram
	text := fmt.Sprintf("[scripts-panel] systemd.failed\nid: %s\n%s\n(receiver unreachable: %v)", unit, msg, err)
	if terr := sendTelegram(wh.Telegram, text); terr != nil {
		fmt.Fprintf(os.Stderr, "alert failed: %v; telegram fallback failed: %v\n", err, terr)
		os.Exit(1)
	}
	fmt.Printf("panel unreachable (%v), telegram fallback sent\n", err)
}

func strconvAtoi(s string) (int, error) {
	var n int
	_, err := fmt.Sscanf(strings.TrimSpace(s), "%d", &n)
	return n, err
}

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[scripts-panel] "+format+"\n", args...)
}
