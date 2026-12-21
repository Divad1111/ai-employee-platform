package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ai-employee-platform/workstation/internal/runtimeenv"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ai-employee-platform/workstation/internal/tokenusage"
)

// StdioSession 通过 stdio 连接真实 ACP Server（如 `agent acp`）。
// 传输：newline-delimited JSON-RPC 2.0；不启动 Cursor GUI。
type StdioSession struct {
	id      string
	binary  string
	args    []string
	workDir string
	env     []string

	mu             sync.Mutex
	cmd            *exec.Cmd
	stdin          io.WriteCloser
	ready          bool
	stopped        bool
	events         chan Event
	nextID         atomic.Int64
	pending        map[int64]chan rpcResult
	cancel         context.CancelFunc
	acpSessionID   string
	collecting     bool
	replyBuf       strings.Builder
	replyText      string
	lastUsage      tokenusage.TokenUsage
	agentModel     string
	promptText     string
	mcpServers     []any
	model          string
	inquiryHandler InquiryHandler
}

// InquiryOption 候选选项
type InquiryOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
}

// Inquiry Agent 发出的安全/决策询问
type Inquiry struct {
	AllowText bool            `json:"allow_text,omitempty"`
	SessionID string          `json:"sessionId"`
	Method    string          `json:"method"`
	Message   string          `json:"message"`
	Options   []InquiryOption `json:"options"`
}

// InquiryHandler 询问处理回调
type InquiryHandler func(ctx context.Context, inq Inquiry) (selectedOptionID string, err error)

type rpcResult struct {
	result json.RawMessage
	err    error
}

// NewStdioSession 创建 stdio ACP 会话；binary 应为 Cursor CLI `agent`，args 通常为 ["acp"]。
func NewStdioSession(sessionID, binary string, args []string, workDir string) *StdioSession {
	if len(args) == 0 {
		args = []string{"acp"}
	}
	return &StdioSession{
		id:      sessionID,
		binary:  binary,
		args:    append([]string{}, args...),
		workDir: workDir,
		events:  make(chan Event, 64),
		pending: map[int64]chan rpcResult{},
	}
}

// SetEnv 追加环境变量（如 CURSOR_API_KEY）。
func (s *StdioSession) SetEnv(env []string) { s.env = append([]string{}, env...) }

// SetMCPServers 设置注入 session/new 的 MCP 服务列表。
func (s *StdioSession) SetMCPServers(servers []any) {
	s.mcpServers = append([]any{}, servers...)
}

// SetModel 设置 session/new 使用的模型。空表示引擎默认。
func (s *StdioSession) SetModel(model string) { s.model = model }

// SetInquiryHandler 设置 Agent 询问回调处理器。
func (s *StdioSession) SetInquiryHandler(h InquiryHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inquiryHandler = h
}

func (s *StdioSession) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.ready {
		s.mu.Unlock()
		return nil
	}
	if s.stopped {
		s.mu.Unlock()
		return ErrNotStarted
	}
	if s.binary == "" {
		s.mu.Unlock()
		return fmt.Errorf("%w: 未配置 agent 二进制", ErrHandshake)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	cmd := exec.CommandContext(runCtx, s.binary, s.args...)
	if s.workDir != "" {
		cmd.Dir = s.workDir
	}
	cmd.Env = append(runtimeenv.Base(), s.env...)
	cmd.Stderr = os.Stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		s.mu.Unlock()
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		cancel()
		s.mu.Unlock()
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		cancel()
		s.mu.Unlock()
		return fmt.Errorf("启动 ACP Server 失败（请确认已安装 Cursor CLI `agent`，而非 GUI Cursor.app）: %w", err)
	}
	s.cmd = cmd
	s.stdin = stdin
	s.mu.Unlock()

	go s.readLoop(stdout)

	// 官方最小握手：initialize → authenticate → session/new
	if _, err := s.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
		"clientInfo": map[string]any{"name": "aie-workstation", "version": "0.1.0"},
	}); err != nil {
		_ = s.Stop(ctx)
		return fmt.Errorf("%w: initialize: %v", ErrHandshake, err)
	}
	authCtx, authCancel := context.WithTimeout(ctx, 10*time.Second)
	_, authErr := s.call(authCtx, "authenticate", map[string]any{"methodId": "cursor_login"})
	authCancel()
	if authErr != nil {
		// 若本机已 agent login，部分版本仍要求该方法；失败则继续尝试 session/new
		select {
		case s.events <- Event{Type: "auth_warn", Payload: []byte(authErr.Error())}:
		default:
		}
	}
	cwd := s.workDir
	if cwd == "" {
		cwd = os.TempDir()
	}
	mcpServers := normalizeMCPServers(s.mcpServers)
	params := map[string]any{
		"cwd":        cwd,
		"mcpServers": mcpServers,
	}
	raw, err := s.call(ctx, "session/new", params)
	if err != nil {
		_ = s.Stop(ctx)
		if strings.Contains(err.Error(), "Authentication required") {
			return fmt.Errorf("Cursor Agent 未授权：请在工作站终端运行 'agent login' 完成登录授权后再执行任务 (详情: %v)", err)
		}
		return fmt.Errorf("%w: session/new: %v", ErrHandshake, err)
	}
	var newRes struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(raw, &newRes)
	s.mu.Lock()
	if newRes.SessionID != "" {
		s.acpSessionID = newRes.SessionID
	} else {
		s.acpSessionID = s.id
	}
	sid := s.acpSessionID
	model := s.model
	s.mu.Unlock()
	// Cursor 忽略 session/new 的 model 字段，不设置就会停在 default[]（Auto）。
	if model != "" {
		setRaw, setErr := s.call(ctx, "session/set_config_option", map[string]any{
			"sessionId": sid,
			"configId":  "model",
			"value":     model,
		})
		if setErr != nil {
			_ = s.Stop(ctx)
			return fmt.Errorf("%w: 设置模型 %s 失败: %v", ErrHandshake, model, setErr)
		}
		if cur := configOptionValue(setRaw, "model"); cur != "" && cur != model {
			_ = s.Stop(ctx)
			return fmt.Errorf("%w: 模型未生效，请求 %s，会话仍是 %s", ErrHandshake, model, cur)
		}
	}
	s.mu.Lock()
	s.ready = true
	s.mu.Unlock()
	select {
	case s.events <- Event{Type: "ready", Payload: []byte(s.id)}:
	default:
	}
	return nil
}

func configOptionValue(raw json.RawMessage, id string) string {
	var body struct {
		ConfigOptions []struct {
			ID           string `json:"id"`
			ConfigID     string `json:"configId"`
			Category     string `json:"category"`
			CurrentValue string `json:"currentValue"`
		} `json:"configOptions"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return ""
	}
	for _, opt := range body.ConfigOptions {
		if opt.ID == id || opt.ConfigID == id || opt.Category == id {
			return opt.CurrentValue
		}
	}
	return ""
}

func (s *StdioSession) Send(ctx context.Context, input []byte) (string, error) {
	s.resetUsage(string(input))
	s.mu.Lock()
	ready := s.ready && !s.stopped
	sid := s.acpSessionID
	s.replyBuf.Reset()
	s.collecting = true
	s.mu.Unlock()
	if !ready {
		return "", ErrNotStarted
	}
	if sid == "" {
		sid = s.id
	}
	defer func() {
		s.mu.Lock()
		s.collecting = false
		s.mu.Unlock()
	}()

	blocks, err := PromptBlocks(ctx, ResultInstructions+"\n\n"+string(input))
	if err != nil {
		return "", err
	}
	raw, err := s.call(ctx, "session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    blocks,
	})
	// 短暂等待尾部 chunk
	time.Sleep(150 * time.Millisecond)

	s.mu.Lock()
	reply := s.replyBuf.String()
	s.mu.Unlock()
	s.absorbUsage(raw)
	s.rememberReply(reply)
	if err != nil {
		if ctx.Err() != nil {
			_ = s.Stop(context.Background())
		}
		return reply, err
	}
	var outcome struct {
		StopReason string `json:"stopReason"`
	}
	if json.Unmarshal(raw, &outcome) != nil || outcome.StopReason != "end_turn" {
		return reply, fmt.Errorf("ACP 任务未完成（stopReason=%q）", outcome.StopReason)
	}
	if strings.TrimSpace(reply) == "" {
		return "", fmt.Errorf("ACP 未返回任务结果")
	}
	reply, evidence, err := ReadResult(reply)
	if err == nil {
		select {
		case s.events <- Event{Type: "agent_activity", Payload: []byte("完成核验：" + evidence)}:
		default:
		}
	}
	return reply, err
}

func (s *StdioSession) appendReply(text string) {
	if text == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.collecting {
		s.replyBuf.WriteString(text)
	}
}

// extractAgentTextFromUpdate 解析 session/update params。
func extractAgentTextFromUpdate(params json.RawMessage) string {
	var u struct {
		Update struct {
			SessionUpdate string `json:"sessionUpdate"`
			Content       struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Text string `json:"text"`
		} `json:"update"`
	}
	if err := json.Unmarshal(params, &u); err != nil {
		return ""
	}
	switch u.Update.SessionUpdate {
	case "agent_message_chunk":
		if u.Update.Content.Text != "" {
			return u.Update.Content.Text
		}
		return u.Update.Text
	}
	return ""
}

func (s *StdioSession) Events() <-chan Event { return s.events }

func (s *StdioSession) Stop(_ context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	s.ready = false
	if s.cancel != nil {
		s.cancel()
	}
	if s.stdin != nil {
		_ = s.stdin.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
		_, _ = s.cmd.Process.Wait()
	}
	for id, ch := range s.pending {
		ch <- rpcResult{err: errors.New("ACP 会话已停止")}
		delete(s.pending, id)
	}
	return nil
}

func (s *StdioSession) Ready() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready && !s.stopped
}

func (s *StdioSession) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := s.nextID.Add(1)
	ch := make(chan rpcResult, 1)
	s.mu.Lock()
	if s.stopped || s.stdin == nil {
		s.mu.Unlock()
		return nil, ErrNotStarted
	}
	s.pending[id] = ch
	msg, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	msg = append(msg, '\n')
	_, err := s.stdin.Write(msg)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
		return nil, ctx.Err()
	case res := <-ch:
		return res.result, res.err
	}
}

func (s *StdioSession) readLoop(stdout io.Reader) {
	sc := bufio.NewScanner(stdout)
	// ACP 流式块可能较大
	buf := make([]byte, 0, 64*1024)
	sc.Buffer(buf, 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var msg struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      *int64          `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
			Result  json.RawMessage `json:"result"`
			Error   *struct {
				Code    int             `json:"code"`
				Message string          `json:"message"`
				Data    json.RawMessage `json:"data"`
			} `json:"error"`
		}
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		// 响应
		if msg.ID != nil && msg.Method == "" {
			s.mu.Lock()
			ch, ok := s.pending[*msg.ID]
			if ok {
				delete(s.pending, *msg.ID)
			}
			s.mu.Unlock()
			if ok {
				if msg.Error != nil {
					detail := msg.Error.Message
					if len(msg.Error.Data) > 0 && string(msg.Error.Data) != "null" {
						data := string(msg.Error.Data)
						if len(data) > 400 {
							data = data[:400] + "…"
						}
						detail = detail + ": " + data
					}
					ch <- rpcResult{err: fmt.Errorf("rpc %d: %s", msg.Error.Code, detail)}
				} else {
					ch <- rpcResult{result: msg.Result}
				}
			}
			continue
		}
		// 服务端请求/通知
		if msg.Method != "" {
			if msg.Method == "session/update" {
				text := extractAgentTextFromUpdate(msg.Params)
				s.appendReply(text)
				if userText := extractUserFacingAgentChunk(msg.Params); userText != "" {
					select {
					case s.events <- Event{Type: "assistant_delta", Payload: []byte(userText)}:
					default:
					}
				} else if text != "" {
					select {
					case s.events <- Event{Type: "agent_progress"}:
					default:
					}
				}
				if activity := extractUserFacingActivity(msg.Params); activity != "" {
					select {
					case s.events <- Event{Type: "agent_activity", Payload: []byte(activity)}:
					default:
					}
				}
				s.absorbUsage(msg.Params)
			}
			payload, _ := json.Marshal(map[string]any{"method": msg.Method, "params": msg.Params})
			select {
			case s.events <- Event{Type: msg.Method, Payload: payload}:
			default:
			}
			// 权限/决策选项请求（如 session/request_permission 等）
			if msg.ID != nil && (msg.Method == "session/request_permission" || msg.Method == "session/ask_user" || msg.Method == "session/user_choice") {
				reqID := *msg.ID
				method := msg.Method
				params := msg.Params
				go s.handleInquiryRequest(reqID, method, params)
			}
		}
	}
}

// extractUserFacingAgentChunk 只取 Agent 面向用户的回复增量，不同步内部思考内容。
func extractUserFacingAgentChunk(params json.RawMessage) string {
	var u struct {
		Update struct {
			SessionUpdate string `json:"sessionUpdate"`
			Content       struct {
				Text string `json:"text"`
			} `json:"content"`
			Text string `json:"text"`
		} `json:"update"`
	}
	if json.Unmarshal(params, &u) != nil || u.Update.SessionUpdate != "agent_message_chunk" {
		return ""
	}
	if u.Update.Content.Text != "" {
		return u.Update.Content.Text
	}
	return u.Update.Text
}

// extractUserFacingActivity 只抽取工具与计划状态，不转发思考/推理内容。
func extractUserFacingActivity(params json.RawMessage) string {
	type toolUpdate struct{ Title, Kind, Status string }
	type planEntry struct{ Content, Title, Status string }
	var u struct {
		Update struct {
			SessionUpdate            string
			Title, Kind, Status      string
			Entries                  []planEntry
			ToolCall, ToolCallUpdate toolUpdate
			Plan                     struct{ Entries []planEntry }
		}
	}
	if json.Unmarshal(params, &u) != nil {
		return ""
	}
	switch u.Update.SessionUpdate {
	case "tool_call", "tool_call_update":
		tool := u.Update.ToolCall
		if u.Update.SessionUpdate == "tool_call_update" {
			tool = u.Update.ToolCallUpdate
		}
		if tool == (toolUpdate{}) {
			tool = toolUpdate{Title: u.Update.Title, Kind: u.Update.Kind, Status: u.Update.Status}
		}
		kind := userFacingToolKind(tool.Kind)
		verb := userFacingToolStatus(tool.Status)
		if tool.Title != "" {
			return verb + kind + "：" + strings.TrimSpace(tool.Title)
		}
		return verb + kind
	case "plan":
		var items []string
		entries := u.Update.Entries
		if entries == nil {
			entries = u.Update.Plan.Entries
		}
		for _, entry := range entries {
			if entry.Status != "in_progress" && entry.Status != "pending" {
				continue
			}
			title := entry.Content
			if title == "" {
				title = entry.Title
			}
			if title == "" {
				continue
			}
			items = append(items, title)
			if len(items) == 2 {
				break
			}
		}
		if len(items) > 0 {
			return "当前计划：" + strings.Join(items, "；")
		}
	}
	return ""
}

func userFacingToolKind(kind string) string {
	switch strings.ToLower(kind) {
	case "execute", "command", "terminal":
		return "执行命令"
	case "read":
		return "读取文件"
	case "edit", "write":
		return "修改文件"
	case "search":
		return "搜索内容"
	case "fetch":
		return "获取信息"
	case "mcp", "tool":
		return "调用工具"
	default:
		return "处理任务"
	}
}

func userFacingToolStatus(status string) string {
	switch strings.ToLower(status) {
	case "pending":
		return "准备"
	case "in_progress", "running":
		return "正在"
	case "completed", "done":
		return "已完成："
	case "failed":
		return "执行失败："
	default:
		return "正在"
	}
}

func (s *StdioSession) handleInquiryRequest(reqID int64, method string, rawParams json.RawMessage) {
	s.mu.Lock()
	sid := s.acpSessionID
	if sid == "" {
		sid = s.id
	}
	handler := s.inquiryHandler
	s.mu.Unlock()

	inq := parseInquiry(sid, method, rawParams)

	var selectedID string
	var err error
	if handler != nil {
		selectedID, err = handler(context.Background(), inq)
	}
	valid := false
	for _, opt := range inq.Options {
		if selectedID != "" && opt.OptionID == selectedID {
			valid = true
			break
		}
	}
	if err != nil || !valid {
		_ = s.respond(reqID, map[string]any{"outcome": map[string]string{"outcome": "cancelled"}})
		return
	}

	_ = s.respond(reqID, map[string]any{
		"outcome": map[string]any{
			"outcome":  "selected",
			"optionId": selectedID,
		},
	})
}

func parseInquiry(sessionID, method string, params json.RawMessage) Inquiry {
	var body struct {
		Message  string `json:"message"`
		Prompt   string `json:"prompt"`
		Title    string `json:"title"`
		ToolCall struct {
			Name  string `json:"name"`
			Title string `json:"title"`
		} `json:"toolCall"`
		Options []struct {
			OptionID string `json:"optionId"`
			ID       string `json:"id"`
			Name     string `json:"name"`
			Label    string `json:"label"`
			Text     string `json:"text"`
		} `json:"options"`
		Choices []struct {
			OptionID string `json:"optionId"`
			ID       string `json:"id"`
			Name     string `json:"name"`
			Label    string `json:"label"`
			Text     string `json:"text"`
		} `json:"choices"`
	}
	_ = json.Unmarshal(params, &body)

	msg := body.Message
	if msg == "" {
		msg = body.Prompt
	}
	if msg == "" {
		msg = body.Title
	}
	if msg == "" {
		msg = body.ToolCall.Title
	}
	if msg == "" && body.ToolCall.Name != "" {
		msg = fmt.Sprintf("AI Agent 请求执行工具调用: %s", body.ToolCall.Name)
	}
	if msg == "" {
		msg = "AI Agent 请求确认操作/执行策略"
	}

	rawOpts := body.Options
	if len(rawOpts) == 0 && len(body.Choices) > 0 {
		rawOpts = body.Choices
	}

	opts := make([]InquiryOption, 0, len(rawOpts))
	for _, o := range rawOpts {
		oid := o.OptionID
		if oid == "" {
			oid = o.ID
		}
		name := o.Name
		if name == "" {
			name = o.Label
		}
		if name == "" {
			name = o.Text
		}
		if oid != "" || name != "" {
			if oid == "" {
				oid = name
			}
			if name == "" {
				name = oid
			}
			opts = append(opts, InquiryOption{OptionID: oid, Name: name})
		}
	}

	if len(opts) == 0 {
		opts = []InquiryOption{
			{OptionID: "allow-once", Name: "允许本次执行"},
			{OptionID: "deny", Name: "拒绝执行"},
		}
	}

	return Inquiry{
		SessionID: sessionID,
		Method:    method,
		Message:   msg,
		Options:   opts,
	}
}

func (s *StdioSession) respond(id int64, result any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stdin == nil {
		return ErrNotStarted
	}
	msg, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	msg = append(msg, '\n')
	_, err := s.stdin.Write(msg)
	return err
}

// StdioClient 按会话创建 StdioSession。
type StdioClient struct {
	Binary  string
	Args    []string
	WorkDir string
	Env     []string
}

func (c *StdioClient) Open(sessionID string) Session {
	s := NewStdioSession(sessionID, c.Binary, c.Args, c.WorkDir)
	if len(c.Env) > 0 {
		s.SetEnv(c.Env)
	}
	return s
}
