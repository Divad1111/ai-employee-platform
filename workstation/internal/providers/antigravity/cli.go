package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"time"

	"github.com/ai-employee-platform/workstation/internal/acp"
)

// Continue draining excess data so a noisy child cannot block on its pipes.
type limitedOutput struct {
	buf bytes.Buffer
	max int
}

func (b *limitedOutput) Write(p []byte) (int, error) {
	n := len(p)
	if left := b.max - b.buf.Len(); left > 0 {
		_, _ = b.buf.Write(p[:min(left, n)])
	}
	return n, nil
}

func runCommand(ctx context.Context, cli string, args []string, dir string, input io.Reader, limit int) ([]byte, string, error) {
	cmd := buildCommand(ctx, cli, args, dir)
	stdout := &limitedOutput{max: limit + 1}
	stderr := &limitedOutput{max: 16384}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, stdout, stderr
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if stdout.buf.Len() > limit {
		return nil, "", errors.New("Antigravity 输出超过限制")
	}
	return stdout.buf.Bytes(), stderr.buf.String(), err
}

type cliResult struct {
	Usage    *cliUsage `json:"usage"`
	ID       string    `json:"conversation_id"`
	Status   string    `json:"status"`
	Response string    `json:"response"`
	Error    string    `json:"error"`
}

type cliStream struct {
	line                                             bytes.Buffer
	reply                                            strings.Builder
	progress                                         func()
	activity                                         func(string)
	tools                                            map[int]string
	result                                           cliResult
	id                                               string
	step                                             int
	complete, invalid, overflow, received, toolError bool
}

func (c *cliStream) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		chunk, tail, found := bytes.Cut(p, []byte{'\n'})
		if c.line.Len()+len(chunk) > 16<<20 {
			c.overflow = true
		}
		if !c.overflow {
			c.line.Write(chunk)
		}
		if found {
			c.flush()
		}
		p = tail
	}
	return n, nil
}

func (c *cliStream) observeID(id string) {
	if id == "" {
		return
	}
	if !conversationIDPattern.MatchString(id) || c.id != "" && c.id != id {
		c.invalid = true
		return
	}
	c.id = id
}

func (c *cliStream) flush() {
	defer c.line.Reset()
	if c.overflow || c.line.Len() == 0 {
		return
	}
	var event struct {
		Event  string
		ID     string `json:"conversation_id"`
		Result cliResult
		Step   struct {
			ID      string  `json:"conversation_id"`
			Index   int     `json:"step_index"`
			Type    string  `json:"step_type"`
			Name    string  `json:"tool_name"`
			Seconds float64 `json:"duration_seconds"`
			State   string
			Delta   string `json:"text_delta"`
			Tool    struct {
				Name  string
				Error json.RawMessage
			} `json:"tool_info"`
		} `json:"step_update"`
	}
	if json.Unmarshal(c.line.Bytes(), &event) != nil {
		return
	}
	switch event.Event {
	case "init":
		c.observeID(event.ID)
		return
	case "step_update":
		if c.received {
			return
		}
		step := event.Step
		c.observeID(step.ID)
		if c.progress != nil {
			c.progress()
		}
		if step.Type == "tool" || step.Type == "user_input" {
			if step.Type == "tool" && c.activity != nil {
				if c.tools == nil {
					c.tools = map[int]string{}
				}
				name := step.Name
				if name == "" {
					name = step.Tool.Name
				}
				if !safeTool.MatchString(name) {
					name = "未命名工具"
				}
				if c.tools[step.Index] != step.State {
					c.tools[step.Index] = step.State
					if step.State == "ACTIVE" {
						c.activity(fmt.Sprintf("步骤 %d · 正在调用 %s", step.Index, name))
					}
					if step.State == "DONE" || step.State == "ERROR" || step.State == "FAILED" {
						status := "完成"
						if step.State != "DONE" || len(step.Tool.Error) > 0 && string(step.Tool.Error) != "null" {
							status = "失败"
						}
						c.activity(fmt.Sprintf("步骤 %d · %s %s · %.2f 秒", step.Index, name, status, step.Seconds))
					}
				}
			}
			c.reply.Reset()
			c.complete = false
			if e := step.Tool.Error; len(e) > 0 && string(e) != "null" {
				c.toolError = true
			}
		}
		if step.Type == "agent_response" {
			if c.step != step.Index {
				c.step = step.Index
				c.reply.Reset()
			}
			if c.reply.Len()+len(step.Delta) > 16<<20 {
				c.overflow = true
				return
			}
			c.reply.WriteString(step.Delta)
			c.complete = step.State == "DONE"
		}
		return
	case "result":
	case "":
		if json.Unmarshal(c.line.Bytes(), &event.Result) != nil || event.Result.Status == "" {
			return
		}
	default:
		return
	}
	if c.received {
		c.invalid = true
		return
	}
	c.observeID(event.Result.ID)
	c.result = event.Result
	c.received = true
}

func (s *RealSession) runCLI(ctx context.Context, prompt string) (reply string, runErr error) {
	started := time.Now()
	previous := s.ConversationID()
	args := []string{}
	if s.model != "" {
		args = append(args, "--model", s.model)
	}
	if previous != "" {
		args = append(args, "--conversation", previous)
	}
	// Keep prompt text out of the shell, process list and Windows argument limit.
	args = append(args, "--input-format", "stream-json", "--output-format", "stream-json")
	msg, err := json.Marshal(map[string]any{"event": "user", "message": map[string]string{"content": prompt}})
	if err != nil {
		return "", err
	}
	m, err := s.prepareTurn(ctx)
	if err != nil {
		log.Printf("antigravity session=%q MCP setup: %v", s.sessionID, err)
		return "", err
	}
	if m != nil {
		defer func() {
			if err := m.close(); err != nil {
				log.Print(err)
				runErr = errors.Join(runErr, err)
			}
		}()
	}
	stream := &cliStream{activity: func(text string) {
		select {
		case s.events <- acp.Event{Type: "agent_activity", Payload: []byte(text)}:
		case <-ctx.Done():
		}
	}, progress: func() {
		select {
		case s.events <- acp.Event{Type: "agent_progress"}:
		default:
		}
	}}
	stderr := &limitedOutput{max: 16384}
	cmd := buildCommand(ctx, s.agentCmd, args, s.workspacePath)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(append(msg, '\n')), stream, stderr
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	stream.flush()
	s.recordUsage(stream.result.Usage)
	exit := -1
	if cmd.ProcessState != nil {
		exit = cmd.ProcessState.ExitCode()
	}
	defer func() {
		if runErr != nil {
			log.Printf("antigravity session=%q exit=%d elapsed_ms=%d resumed=%t id_present=%t result=%t tool_error=%t error=%v%s", s.sessionID, exit, time.Since(started).Milliseconds(), previous != "", stream.id != "", stream.received, stream.toolError, runErr, m.diagnostic())
		} else if m != nil {
			log.Printf("antigravity session=%q elapsed_ms=%d resumed=%t tool_error=%t%s", s.sessionID, time.Since(started).Milliseconds(), previous != "", stream.toolError, m.diagnostic())
		}
	}()
	detail := strings.ToLower(stream.result.Error + "\n" + stderr.buf.String())
	if ctx.Err() != nil {
		return "", classifyError(ctx, err, "", ctx.Err())
	}
	if stream.overflow {
		return "", errors.New("Antigravity 单条事件或回复超过 16 MiB，未自动重试")
	}
	if err != nil || !stream.received || stream.result.Status != "SUCCESS" || stream.result.Error != "" {
		if previous != "" && (strings.Contains(detail, "conversation not found") || strings.Contains(detail, "conversation does not exist") || strings.Contains(detail, "conversation_not_found")) {
			s.remember("")
			s.mu.Lock()
			s.ready = false
			s.mu.Unlock()
			return "", errors.New("Antigravity 原会话已失效，已清除本地引用；请核对任务状态后重新执行")
		}
		fallback := errors.New("Antigravity 执行失败")
		if !stream.received {
			fallback = errors.New("Antigravity 未返回有效的最终结果，请检查 agy 版本和登录状态")
		}
		reason := classifyError(ctx, err, detail, fallback)
		return "", fmt.Errorf("%w（退出码 %d%s）", reason, exit, m.diagnostic())
	}
	if stream.invalid || previous != "" && stream.id != "" && stream.id != previous {
		return "", errors.New("Antigravity 会话 ID 无效或与当前会话不符，已停止接收回复")
	}
	if stream.id != "" {
		s.remember(stream.id)
	} else if previous == "" {
		log.Printf("antigravity session=%q missing conversation id", s.sessionID)
		// On the next job rebuild using the platform history instead of silently
		// starting a blank native conversation.
		s.mu.Lock()
		s.ready = false
		s.mu.Unlock()
		if strings.HasPrefix(strings.TrimSpace(stream.result.Response), "【玩家选择】") || strings.HasPrefix(strings.TrimSpace(stream.reply.String()), "【玩家选择】") {
			return "", errors.New("Antigravity 未返回会话 ID，无法在同一会话继续确认")
		}
	}
	reply = stream.result.Response
	if strings.TrimSpace(reply) == "" && stream.complete {
		reply = stream.reply.String()
	}
	if strings.TrimSpace(reply) == "" {
		reason := classifyError(ctx, nil, detail, errors.New("请检查模型权限及工具调用结果"))
		if stream.toolError {
			reason = errors.New("工具调用失败，请检查 MCP 服务和授权")
		}
		return "", fmt.Errorf("Antigravity 返回空回复，%w%s。请核对已执行操作，未自动重试", reason, m.diagnostic())
	}
	return reply, nil
}
