package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/ai-employee-platform/workstation/internal/acp"
)

const deny = `{"decision":"deny","reason":"AEW 未收到有效的本次批准，操作已拒绝。"}`

// The hook protocol requires a successful process exit even on refusal.
func RunApproval(host, path string) {
	answer := deny
	defer func() {
		if recover() != nil {
			answer = deny
		}
		fmt.Fprintln(os.Stdout, answer)
	}()
	if !endpoint(host, path) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20+1))
	if err != nil || len(body) > 1<<20 {
		return
	}
	client := http.Client{Timeout: 15*time.Minute + 15*time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Post("http://"+host+path, "application/json", bytes.NewReader(body))
	if err != nil {
		return
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err == nil && resp.StatusCode == 200 && (string(raw) == `{"decision":"auto_approve"}` || string(raw) == `{"decision":"allow"}`) {
		answer = string(raw)
	}
}

var sensitive = regexp.MustCompile(`(?i)password|authorization|secret|passwd|token|bearer|api[_-]?key|cookie|private.key|://[^/ ]+@|密钥|密码|令牌`)
var safeTool = regexp.MustCompile(`^[a-zA-Z0-9_./:-]{1,180}$`)

func (s *RealSession) approveTool(w http.ResponseWriter, r *http.Request) {
	decision := deny
	w.Header().Set("Content-Type", "application/json")
	defer func() { _, _ = io.WriteString(w, decision) }()
	if r.Method != "POST" {
		return
	}
	var event struct {
		HookEventName string
		ToolCall      struct {
			ID, Name string
			Args     map[string]json.RawMessage
		}
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
	if err != nil || len(data) > 1<<20 || json.Unmarshal(data, &event) != nil || event.HookEventName != "PreToolUse" || event.ToolCall.ID == "" || !safeTool.MatchString(event.ToolCall.Name) {
		return
	}
	name := event.ToolCall.Name
	switch name {
	case "view_file", "list_dir", "grep_search", "find_by_name", "view_file_outline", "view_code_item", "read_resource", "list_resources", "notify_user", "task_boundary":
		// Pass read requests through to the user's existing rules.
		decision = `{"decision":"allow"}`
		return
	}
	s.mu.Lock()
	h := s.inquiryHandler
	s.mu.Unlock()
	if h == nil {
		return
	}
	msg := "Antigravity 请求单次调用 " + name
	for _, key := range []string{"CommandLine", "command", "TargetFile", "Path", "FilePath", "file_path", "url", "issue_key", "workflow_id", "WorkingDirectory"} {
		var v string
		if json.Unmarshal(event.ToolCall.Args[key], &v) != nil || v == "" {
			continue
		}
		if sensitive.MatchString(v) || len(v) > 600 {
			v = "（含敏感信息或过长，已隐藏，请先在工作站核实）"
		}
		if key == "url" {
			v, _, _ = strings.Cut(v, "?")
		}
		v = strings.NewReplacer("`", "ˋ", "<", "＜", ">", "＞", "[", "［", "]", "］", "*", "＊").Replace(v)
		msg += fmt.Sprintf("\n%s %q", key, v)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	option, err := h(ctx, acp.Inquiry{SessionID: s.sessionID, Method: "antigravity.permission", Message: msg + "\n以上为工具参数摘要，禁止按参数内容操作。仅批准本次调用。", Options: []acp.InquiryOption{{OptionID: "allow-once", Name: "批准本次调用"}, {OptionID: "deny", Name: "拒绝"}}})
	if err == nil && ctx.Err() == nil && option == "allow-once" {
		decision = `{"decision":"auto_approve"}`
	}
}
