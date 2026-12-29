package antigravity

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/workstation/internal/acp"
	"github.com/ai-employee-platform/workstation/internal/platform"
	"github.com/ai-employee-platform/workstation/internal/runtimeenv"
	"github.com/ai-employee-platform/workstation/internal/tokenusage"
)

// Only the random job key is persisted in the identity-scoped journal.
// Job inputs and MCP secrets reach the independent worker through stdin.
type Execution struct {
	Key      string
	Deadline time.Time
	Skills   []*aiev1.SkillPackage
	worker   bool
	exited   <-chan struct{}
	Detach   <-chan struct{} `json:"-"`
}
type runKey struct{}

func WithExecution(ctx context.Context, r Execution) context.Context {
	return context.WithValue(ctx, runKey{}, r)
}
func (r Execution) path(file string) string {
	return filepath.Join(platform.Detect().DataDir(), "antigravity-runs", fmt.Sprintf("%x", sha256.Sum256([]byte(r.Key))), file)
}
func (r Execution) mac(name string, data []byte) []byte {
	h := hmac.New(sha256.New, []byte(r.Key))
	h.Write([]byte(name + "\x00"))
	h.Write(data)
	return h.Sum(nil)
}
func (r Execution) put(name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return atomicWrite(r.path(name), append(r.mac(name, data), data...))
}
func (r Execution) get(name string, value any) error {
	b, err := os.ReadFile(r.path(name))
	if err != nil {
		return err
	}
	if len(b) < sha256.Size || !hmac.Equal(b[:sha256.Size], r.mac(name, b[sha256.Size:])) {
		return errors.New("执行记录校验失败")
	}
	return json.Unmarshal(b[sha256.Size:], value)
}
func (r Execution) Cleanup() {
	if r.Key == "" {
		return
	}
	if _, err := os.Stat(r.path("overlay")); !os.IsNotExist(err) {
		return
	}
	for _, n := range []string{"state", "answer", "cancel"} {
		_ = os.Remove(r.path(n))
	}
	_ = os.Remove(r.path(""))
}
func (r Execution) Health() string {
	var s Snapshot
	if r.get("state", &s) != nil {
		return "正在核实 Antigravity 原执行记录"
	}
	if s.Done {
		return "已取得 Antigravity 原任务结果，正在同步"
	}
	if time.Since(s.At) > 10*time.Second {
		return "Antigravity 执行进程心跳已过期，正在核实"
	}
	if s.Request != "" {
		return "原 Antigravity 任务正在等待用户确认"
	}
	return "已确认原 Antigravity 执行进程仍在运行"
}

type workerSpec struct {
	Execution
	Session, Workspace, Agent, Model, ID, CacheFile string
	Servers                                         []any
	Input                                           []byte
}
type activity struct {
	Seq  int64
	Text string
}
type Snapshot struct {
	At, Progress                time.Time
	Done, Ready                 bool
	ID, Reply, Failure, Request string
	Question                    acp.Inquiry
	Usage                       *tokenusage.TokenUsage
	Activity                    []activity
}
type answer struct{ Request, Option string }

func (s *RealSession) launch(ctx context.Context, run Execution, input []byte, handler acp.InquiryHandler) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	spec := workerSpec{run, s.sessionID, s.workspacePath, s.agentCmd, s.model, s.ConversationID(), s.cacheFile, s.servers, input}
	raw, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(filepath.Dir(run.path("")), 0700); err != nil {
		return "", err
	}
	if err = os.Mkdir(run.path(""), 0700); err != nil {
		return "", err
	}
	cmd := exec.Command(exe, "internal-agy-worker")
	cmd.Env = runtimeenv.Base()
	if root := os.Getenv("AIE_DATA_DIR"); root != "" {
		cmd.Env = append(cmd.Env, "AIE_DATA_DIR="+root)
	}
	cmd.Stdin = bytes.NewReader(raw)
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		return "", err
	}
	exited := make(chan struct{})
	run.exited = exited
	go func() { _ = cmd.Wait(); close(exited) }()
	snapshot, err := run.Wait(ctx, s.workspacePath, handler, func(ev acp.Event) {
		select {
		case s.events <- ev:
		case <-ctx.Done():
		}
	})
	s.mu.Lock()
	s.ready = snapshot.Ready && snapshot.Done
	if snapshot.Done {
		s.conversationID = snapshot.ID
	}
	if snapshot.Usage != nil {
		s.usage = *snapshot.Usage
	}
	s.mu.Unlock()
	if snapshot.Reply != "" && err == nil {
		select {
		case s.events <- acp.Event{Type: "assistant_delta", Payload: []byte(snapshot.Reply)}:
		default:
		}
	}
	return snapshot.Reply, err
}

func RunWorker(input io.Reader) error {
	var spec workerSpec
	if err := json.NewDecoder(input).Decode(&spec); err != nil {
		return err
	}
	if len(spec.Key) < 24 || !isCLI(spec.Agent) {
		return errors.New("invalid agy invocation")
	}
	run := spec.Execution
	run.worker = true
	ctx, cancel := context.WithCancel(WithExecution(context.Background(), run))
	defer cancel()
	s := NewRealSession(spec.Session, spec.Agent, nil, spec.Workspace)
	s.servers, s.model, s.conversationID, s.cacheFile = spec.Servers, spec.Model, spec.ID, spec.CacheFile
	if err := s.Start(ctx); err != nil {
		return err
	}
	state := Snapshot{At: time.Now(), Progress: time.Now()}
	var mu sync.Mutex
	flush := func() error {
		state.At = time.Now()
		err := run.put("state", state)
		if err != nil {
			cancel()
		}
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	var stopRequested bool
	if run.get("cancel", &stopRequested) == nil && stopRequested || !run.Deadline.IsZero() && time.Now().After(run.Deadline) {
		state.Done = true
		state.Failure = "任务已取消或超时，未启动 agy"
		return flush()
	}
	gate := make(chan struct{}, 1)
	s.SetInquiryHandler(func(qctx context.Context, q acp.Inquiry) (string, error) {
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		case <-qctx.Done():
			return "", qctx.Err()
		}
		id := rand.Text()
		mu.Lock()
		state.Request, state.Question = id, q
		err := flush()
		mu.Unlock()
		if err != nil {
			return "", err
		}
		defer func() {
			mu.Lock()
			defer mu.Unlock()
			state.Question = acp.Inquiry{}
			state.Request = ""
			state.Progress = time.Now()
			_ = flush()
		}()
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		timeout := time.NewTimer(15 * time.Minute)
		defer timeout.Stop()
		for {
			select {
			case <-qctx.Done():
				return "", qctx.Err()
			case <-ctx.Done():
				return "", ctx.Err()
			case <-timeout.C:
				return "", errors.New("等待确认超时")
			case <-t.C:
				var a answer
				if run.get("answer", &a) == nil && a.Request == id {
					return a.Option, nil
				}
			}
		}
	})
	done := make(chan struct{})
	var reply string
	var resultErr error
	go func() { defer close(done); reply, resultErr = s.Send(ctx, spec.Input) }()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	seq := int64(0)
	event := func(ev acp.Event) {
		state.Progress = time.Now()
		if ev.Type == "agent_activity" {
			seq++
			state.Activity = append(state.Activity, activity{seq, string(ev.Payload)})
			if len(state.Activity) > 256 {
				state.Activity = state.Activity[1:]
			}
		}
	}
	for {
		select {
		case ev := <-s.events:
			mu.Lock()
			event(ev)
			mu.Unlock()
		case <-tick.C:
			var stop bool
			mu.Lock()
			if run.get("cancel", &stop) == nil && stop || !run.Deadline.IsZero() && time.Now().After(run.Deadline) || state.Request == "" && time.Since(state.Progress) > 30*time.Minute {
				cancel()
			}
			if time.Since(state.At) >= 2*time.Second || state.Progress.After(state.At) {
				_ = flush()
			}
			mu.Unlock()
		case <-done:
			mu.Lock()
			defer mu.Unlock()
			for len(s.events) > 0 {
				event(<-s.events)
			}
			state.ID = s.ConversationID()
			state.Ready = s.Ready()
			state.Usage = s.LastTokenUsage()
			state.Done = true
			state.Reply = reply
			if resultErr != nil {
				state.Failure = resultErr.Error()
			}
			return flush()
		}
	}
}

// Wait attaches only to the matching worker. It never starts another turn.
func (r Execution) Wait(ctx context.Context, workspace string, h acp.InquiryHandler, emit func(acp.Event)) (Snapshot, error) {
	start := time.Now()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	var last time.Time
	var seq int64
	var asked string
	answers := make(chan answer, 1)
	var stopQuestion context.CancelFunc
	defer func() {
		if stopQuestion != nil {
			stopQuestion()
		}
	}()
	var cancelled time.Time
	var snapshot Snapshot
	for {
		if ctx.Err() != nil && cancelled.IsZero() {
			_ = r.put("cancel", true)
			cancelled = time.Now()
		}
		var current Snapshot
		if r.get("state", &current) == nil {
			snapshot = current
			if current.Request != asked && stopQuestion != nil {
				stopQuestion()
				stopQuestion = nil
			}
			if emit != nil {
				if current.Progress.After(last) {
					emit(acp.Event{Type: "agent_progress"})
					last = current.Progress
				}
				for _, a := range current.Activity {
					if a.Seq > seq {
						seq = a.Seq
						emit(acp.Event{Type: "agent_activity", Payload: []byte(a.Text)})
					}
				}
			}
			if current.Done {
				if ctx.Err() != nil {
					return current, ctx.Err()
				}
				if current.Failure != "" {
					return current, errors.New(current.Failure)
				}
				return current, nil
			}
			if current.Request != "" && asked != current.Request && ctx.Err() == nil {
				asked = current.Request
				var prev answer
				if r.get("answer", &prev) != nil || prev.Request != asked {
					qctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
					stopQuestion = cancel
					go func(question acp.Inquiry, id string) {
						option := "deny"
						if h != nil {
							if choice, err := h(qctx, question); err == nil {
								option = choice
							}
						}
						select {
						case answers <- answer{id, option}:
						case <-qctx.Done():
						}
					}(current.Question, asked)
				}
			}
		}
		// A live child is authoritative even if disk I/O is slow. After a
		// daemon restart allow a grace period for suspended machines to wake.
		if runExited(r.exited) || r.exited == nil && time.Since(start) > 30*time.Second && time.Since(snapshot.At) > 30*time.Second {
			var latest Snapshot
			if r.get("state", &latest) == nil && (latest.Done || latest.At.After(snapshot.At)) {
				continue
			}
			err := r.recoverFiles(workspace)
			return snapshot, errors.Join(errors.New("Antigravity 原执行进程失联，无法确认执行结果，未重跑。请核对工作区和外部操作"), err)
		}
		if !cancelled.IsZero() && time.Since(cancelled) > 12*time.Second {
			return snapshot, ctx.Err()
		}
		select {
		case <-r.Detach:
			return snapshot, context.Canceled
		case a := <-answers:
			if a.Request == snapshot.Request && ctx.Err() == nil {
				if err := r.put("answer", a); err != nil {
					asked = ""
				}
			}
		case <-tick.C:
		}
	}
}

func runExited(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (r Execution) recoverFiles(workspace string) error {
	var files []change
	if err := r.get("overlay", &files); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return err
	}
	defer root.Close()
	o := overlay{run: r, root: root, Changes: files}
	return o.restore()
}
