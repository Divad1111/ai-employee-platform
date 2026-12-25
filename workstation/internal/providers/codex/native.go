package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ai-employee-platform/workstation/internal/acp"
	"github.com/ai-employee-platform/workstation/internal/tokenusage"
	"github.com/google/uuid"
)

type NativeRun struct {
	Thread, Turn, Path, Stamp string
	PID                       int
	Requested                 time.Time
}

type Recovery struct {
	Save         func(NativeRun) error
	Disconnected func(string)
	Probe        <-chan struct{}
	Progress     func()
	Result       *NativeResult
}
type recoveryKey struct{}

func WithRecovery(ctx context.Context, h *Recovery) context.Context {
	return context.WithValue(ctx, recoveryKey{}, h)
}

type NativeResult struct {
	Reply, Evidence, Turn string
	Blocked               bool
	Completed             time.Time
	Usage                 tokenusage.TokenUsage
	Err                   error
}

func (r NativeRun) Stop() error {
	if r.PID <= 0 || r.Stamp == "" {
		return errors.New("缺少 Codex 进程身份，未终止任何进程")
	}
	_, err := processStamp(r.PID, r.Stamp)
	return err
}

func (r NativeRun) rolloutPath() string {
	if _, err := uuid.Parse(r.Thread); err != nil {
		return ""
	}
	suffix := "-" + r.Thread + ".jsonl"
	if filepath.IsAbs(r.Path) && strings.HasSuffix(filepath.Base(r.Path), suffix) {
		return r.Path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	paths, _ := filepath.Glob(filepath.Join(home, ".codex", "sessions", "*", "*", "*", "rollout-*"+suffix))
	if len(paths) == 1 {
		return paths[0]
	}
	return ""
}

type nativeReader struct {
	run                    NativeRun
	pos                    int64
	verified, active, tool bool
	usage                  tokenusage.TokenUsage
	last                   time.Time
}

// Consume only complete lines and keep a byte offset. Do not parse, copy or
// upload command output, reasoning, prompts or file changes.
func (n *nativeReader) scan() (*NativeResult, error) {
	path := n.run.rolloutPath()
	if path == "" {
		return nil, os.ErrNotExist
	}
	n.run.Path = path
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err = f.Seek(n.pos, io.SeekStart); err != nil {
		return nil, err
	}
	reader := bufio.NewReaderSize(f, 64<<10)
	for {
		var line []byte
		size := 0
		for {
			part, err := reader.ReadSlice('\n')
			size += len(part)
			if size <= 8<<20 {
				line = append(line, part...)
			}
			if err == bufio.ErrBufferFull {
				continue
			}
			if err == io.EOF {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			break
		}
		n.pos += int64(size)
		if size > 8<<20 {
			continue
		}
		var e struct {
			Type      string
			Timestamp time.Time
			Payload   struct {
				Type, ID, Originator string
				Thread               string `json:"thread_id"`
				Turn                 string `json:"turn_id"`
				Final                string `json:"last_agent_message"`
				Item                 struct {
					Type, Status string
					Exit         *int `json:"exit_code"`
				}
				Info struct {
					Last map[string]any `json:"last_token_usage"`
				}
			}
		}
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		p := e.Payload
		if e.Type == "session_meta" {
			if p.Originator != "aew" || p.ID != n.run.Thread {
				return nil, errors.New("Codex 线程身份不匹配")
			}
			n.verified = true
		}
		if !n.verified || e.Type != "event_msg" || p.Thread != "" && p.Thread != n.run.Thread {
			continue
		}
		if p.Type == "task_started" {
			// A lost turn/start response is recoverable only on the already bound
			// single-writer thread, after this request was issued.
			if n.run.Turn == "" && !n.run.Requested.IsZero() && !e.Timestamp.Before(n.run.Requested.Truncate(time.Millisecond)) && e.Timestamp.Before(n.run.Requested.Add(time.Minute)) {
				n.run.Turn = p.Turn
			}
			n.active = n.run.Turn != "" && p.Turn == n.run.Turn
		}
		if !n.active || p.Turn != "" && p.Turn != n.run.Turn {
			continue
		}
		n.last = e.Timestamp
		switch p.Type {
		case "item_completed":
			switch p.Item.Type {
			case "CommandExecution", "FileChange", "McpToolCall", "DynamicToolCall":
				if p.Item.Status == "completed" && (p.Item.Exit == nil || *p.Item.Exit == 0) {
					n.tool = true
				}
			}
		case "token_count":
			if len(p.Info.Last) > 0 {
				n.usage = tokenusage.TokenUsage{Provider: "codex", Source: "codex_cli_event", UsageStatus: tokenusage.StatusPartial}
				applyCodexUsageMap(&n.usage, p.Info.Last)
			}
		case "turn_aborted", "task_failed", "task_complete":
			if p.Turn != n.run.Turn {
				continue
			}
			result := &NativeResult{Turn: p.Turn, Completed: e.Timestamp, Usage: n.usage}
			if p.Type != "task_complete" {
				result.Err = fmt.Errorf("Codex 回合已终止（%s）", p.Type)
				return result, nil
			}
			if result.Usage.HasAny() {
				result.Usage.UsageStatus = tokenusage.StatusFinal
			}
			var final struct{ Evidence string }
			_ = json.Unmarshal([]byte(p.Final), &final)
			result.Evidence = final.Evidence
			s := &appServerSession{toolCompleted: n.tool}
			result.Reply, result.Err = s.parseJobResult(p.Final)
			_, result.Blocked = result.Err.(*acp.IncompleteError)
			return result, nil
		}
	}
}

// WaitNative never starts a thread, resumes a prompt, or retries tool calls.
func WaitNative(ctx context.Context, r NativeRun, progress func(time.Time)) *NativeResult {
	n := nativeReader{run: r}
	var gone time.Time
	for {
		if ctx.Err() != nil {
			return &NativeResult{Err: ctx.Err()}
		}
		result, err := n.scan()
		if result != nil {
			return result
		}
		if progress != nil {
			progress(n.last)
		}
		var alive bool
		if r.PID > 0 {
			stamp, checkErr := processStamp(r.PID, "")
			alive = checkErr != nil || stamp != "" && (r.Stamp == "" || r.Stamp == stamp)
		}
		if alive {
			gone = time.Time{}
		} else if gone.IsZero() {
			gone = time.Now()
		} else if time.Since(gone) >= 5*time.Second {
			reason := "Codex 进程已退出，未找到对应回合的完成记录"
			if err != nil {
				reason += "：" + err.Error()
			}
			return &NativeResult{Err: errors.New(reason)}
		}
		select {
		case <-ctx.Done():
			return &NativeResult{Err: ctx.Err()}
		case <-time.After(2 * time.Second):
		}
	}
}
