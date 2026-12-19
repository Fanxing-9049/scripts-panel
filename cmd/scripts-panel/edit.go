// edit.go — 在线编辑 jobs/ 下受管脚本的入口文件内容
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func findItem(id string) (Item, bool) {
	mu.Lock()
	defer mu.Unlock()
	for _, it := range cfg.Items {
		if it.ID == id {
			return it, true
		}
	}
	return Item{}, false
}

// editableScript 校验并返回允许编辑的脚本路径（必须位于 jobs/<id>/ 下）
func editableScript(it Item) (string, string) {
	_, script, lang, ok := jobScript(it.ID)
	if !ok {
		return "", ""
	}
	if it.Script != "" && filepath.Clean(it.Script) != filepath.Clean(script) {
		// 条目指向旧位置（未迁移的旧脚本），不提供在线编辑
		return "", ""
	}
	root, _ := filepath.Abs(jobsDir())
	abs, _ := filepath.Abs(script)
	if !strings.HasPrefix(abs, root+string(os.PathSeparator)) {
		return "", ""
	}
	return script, lang
}

func handleScript(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	it, ok := findItem(id)
	if !ok {
		writeJSON(w, map[string]any{"ok": false, "error": "未知脚本 id"})
		return
	}
	script, lang := editableScript(it)
	if script == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "该脚本不在 jobs/<id>/ 下，不能在线编辑"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		b, err := os.ReadFile(script)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "读取失败: " + err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "path": script, "lang": lang, "text": string(b)})
	case http.MethodPost:
		var req struct {
			Text string `json:"text"`
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "请求不是合法 JSON"})
			return
		}
		if strings.TrimSpace(req.Text) == "" {
			writeJSON(w, map[string]any{"ok": false, "error": "内容不能为空"})
			return
		}
		if !strings.HasSuffix(req.Text, "\n") {
			req.Text += "\n"
		}
		// 先写临时文件做语法检查，通过后再替换
		tmp := filepath.Join(filepath.Dir(script), ".edit-check"+map[string]string{"python": ".py", "bash": ".sh"}[lang])
		if err := os.WriteFile(tmp, []byte(req.Text), 0o755); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "写临时文件失败: " + err.Error()})
			return
		}
		defer os.Remove(tmp)
		var check *exec.Cmd
		if lang == "python" {
			check = exec.Command("/usr/bin/python3", "-c", "import ast,sys\ntry: ast.parse(open(sys.argv[1], encoding='utf-8').read())\nexcept SyntaxError as e: print(f'{e.msg} (第 {e.lineno} 行)'); sys.exit(1)", tmp)
		} else {
			check = exec.Command("/bin/bash", "-n", tmp)
		}
		if out, err := check.CombinedOutput(); err != nil {
			msg := strings.TrimSpace(string(out))
			if len(msg) > 400 {
				msg = msg[:400] + "…"
			}
			writeJSON(w, map[string]any{"ok": false, "error": "语法检查未通过，未保存: " + msg})
			return
		}
		// 备份原文件（保留最近一份）
		if old, err := os.ReadFile(script); err == nil {
			_ = os.WriteFile(script+".bak", old, 0o755)
		}
		// 原子替换
		realTmp := script + ".tmp"
		if err := os.WriteFile(realTmp, []byte(req.Text), 0o755); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "保存失败: " + err.Error()})
			return
		}
		if err := os.Rename(realTmp, script); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "替换失败: " + err.Error()})
			return
		}
		_ = os.Chmod(script, 0o755)
		writeJSON(w, map[string]any{"ok": true, "path": script, "saved": time.Now().Format("15:04:05"), "backup": script + ".bak"})
	default:
		http.Error(w, "GET/POST only", 405)
	}
}
