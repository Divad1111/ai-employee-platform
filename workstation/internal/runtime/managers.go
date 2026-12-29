// Package runtime 聚合本地 Employee / Workspace / Session / Job 管理。
// 设计依据：设计文档 §39、§49、§54、§56、§120。
package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ai-employee-platform/workstation/internal/acp"
	"github.com/ai-employee-platform/workstation/internal/platform"
	"github.com/ai-employee-platform/workstation/internal/providers"
	"github.com/ai-employee-platform/workstation/internal/providers/antigravity"
	"github.com/ai-employee-platform/workstation/internal/tokenusage"
	codexusage "github.com/ai-employee-platform/workstation/internal/tokenusage/codex"
	cursorusage "github.com/ai-employee-platform/workstation/internal/tokenusage/cursor"
)

// 状态常量。
const (
	JobCreated   = "CREATED"
	JobRunning   = "RUNNING"
	JobSuccess   = "SUCCESS"
	JobBlocked   = "BLOCKED"
	JobFailed    = "FAILED"
	JobTimedOut  = "TIMEOUT"
	JobUnknown   = "UNKNOWN"
	SessStarting = "STARTING"
	SessReady    = "READY"
	SessBusy     = "BUSY"
	SessStopped  = "STOPPED"
	SessUnknown  = "UNKNOWN"
)

var (
	ErrActiveSession = errors.New("已有 Active Session")
	ErrNotFound      = errors.New("不存在")
	ErrLocked        = errors.New("workspace 锁定中")
)

// Employee 本地视图。
type Employee struct {
	ID       string
	Name     string
	Provider string
	Dir      string
}

// Workspace 本地视图。
type Workspace struct {
	ID            string
	EmployeeID    string
	Path          string
	RootPath      string
	UserDirectory string
	DirectoryName string
	LockedBy      string // session_id
}

// Session 本地会话。
type Session struct {
	ID             string
	EmployeeID     string
	WorkspaceID    string
	WorkspacePath  string
	Provider       string
	Model          string
	MCPFingerprint string
	NativeResumed  bool `json:"-"`
	Status         string
	PID            int
}

// Job 本地任务。
type Job struct {
	ID           string
	EmployeeID   string
	SessionID    string
	Prompt       string
	Status       string
	InputTokens  int64
	OutputTokens int64
	TotalTokens  int64
	Agent        string
	TokenSource  string
	UsageStatus  string
	TokenUsage   *tokenusage.TokenUsage
	UsageSummary *tokenusage.TokenUsageSummary
}

// EventSink 上报事件（Outbox / 测试）。
type EventSink func(typ string, payload map[string]string)

// InquiryCallback 询问处理回调
type InquiryCallback func(ctx context.Context, jobID, employeeID string, inq acp.Inquiry) (string, error)

// Managers 本地运行时门面。
type Managers struct {
	Paths          platform.Paths
	Registry       *providers.Registry
	MaxSess        int
	Sink           EventSink
	UsageCollector *tokenusage.Collector

	mu              sync.Mutex
	employees       map[string]*Employee
	workspaces      map[string]*Workspace
	sessions        map[string]*Session
	jobs            map[string]*Job
	agentSess       map[string]providers.AgentSession
	inquiryCallback InquiryCallback
}

// SetInquiryCallback 设置 Agent 询问上报与交互回调
func (m *Managers) SetInquiryCallback(cb InquiryCallback) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inquiryCallback = cb
}

// NewManagers 创建。
func NewManagers(paths platform.Paths, reg *providers.Registry) *Managers {
	usageReg := tokenusage.NewRegistry()
	usageReg.Register(codexusage.New())
	usageReg.Register(cursorusage.New())
	usageReg.Register(antigravity.UsageProvider{})
	return &Managers{
		Paths:          paths,
		Registry:       reg,
		MaxSess:        1,
		UsageCollector: tokenusage.NewCollector(usageReg),
		employees:      map[string]*Employee{},
		workspaces:     map[string]*Workspace{},
		sessions:       map[string]*Session{},
		jobs:           map[string]*Job{},
		agentSess:      map[string]providers.AgentSession{},
	}
}

// EnsureEmployee 以 Employee ID 为键创建本地目录（§49）。
func (m *Managers) EnsureEmployee(id, name, provider string) (*Employee, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.employees[id]; ok {
		return e, nil
	}
	dir, err := m.secureWorkspacePath(id, "")
	dir = filepath.Dir(dir)
	if err != nil {
		return nil, err
	}
	e := &Employee{ID: id, Name: name, Provider: provider, Dir: dir}
	if e.Provider == "" {
		e.Provider = "cursor"
	}
	m.employees[id] = e
	return e, nil
}

// EnsureWorkspace 绑定路径；Q-01 独占。
func (m *Managers) EnsureWorkspace(id, employeeID, path string) (*Workspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old := m.workspaces[id]; old != nil && old.EmployeeID != employeeID {
		return nil, fmt.Errorf("工作区已属于其他员工")
	}
	path, err := m.secureWorkspacePath(employeeID, path)
	if err != nil {
		return nil, err
	}
	w := &Workspace{ID: id, EmployeeID: employeeID, Path: path}
	m.workspaces[id] = w
	return w, nil
}

// StartSession 按需启动；无 Job 时可不跑（调用方决定）。
func (m *Managers) StartSession(ctx context.Context, sessID, employeeID, workspaceID, provider string) (*Session, error) {
	return m.StartSessionWithMCP(ctx, sessID, employeeID, workspaceID, provider, nil, "")
}

// StartSessionWithMCP 启动 Session 并可注入 MCP Servers 与模型。
func (m *Managers) StartSessionWithMCP(ctx context.Context, sessID, employeeID, workspaceID, provider string, mcpServers []any, model string) (*Session, error) {
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.EmployeeID == employeeID && s.Status != SessStopped && s.Status != SessUnknown {
			m.mu.Unlock()
			return nil, ErrActiveSession
		}
	}
	w := m.employeeWorkspace(workspaceID, employeeID)
	if w != nil && w.EmployeeID != employeeID {
		m.mu.Unlock()
		return nil, fmt.Errorf("无权使用其他员工的工作区")
	}
	if w != nil && w.LockedBy != "" && w.LockedBy != sessID {
		m.mu.Unlock()
		return nil, ErrLocked
	}
	emp := m.employees[employeeID]
	if provider == "" && emp != nil {
		provider = emp.Provider
	}
	if provider == "" {
		provider = "cursor"
	}
	wsPath := ""
	if w != nil {
		wsPath = w.Path
		w.LockedBy = sessID
	} else if emp != nil && emp.Dir != "" {
		wsPath = emp.Dir
	}
	s := &Session{
		ID: sessID, EmployeeID: employeeID, WorkspaceID: workspaceID,
		WorkspacePath: wsPath, Provider: provider, Model: model, MCPFingerprint: SessionFingerprint(provider, mcpServers), Status: SessStarting,
	}
	m.sessions[sessID] = s
	m.mu.Unlock()

	prov, err := m.Registry.Get(provider)
	if err != nil {
		m.markSession(sessID, SessUnknown)
		return nil, err
	}
	if w != nil && w.RootPath != "" {
		_, err = managedWorkspacePath(w.RootPath, w.UserDirectory, w.DirectoryName)
	} else {
		_, err = m.secureWorkspacePath(employeeID, wsPath)
	}
	if err != nil {
		m.markSession(sessID, SessUnknown)
		return nil, err
	}
	agent, err := prov.Start(ctx, providers.StartSpec{
		EmployeeID: employeeID, WorkspacePath: wsPath, SessionID: sessID,
		Model:      model,
		MCPServers: mcpServers,
	})
	if err != nil {
		m.markSession(sessID, SessUnknown)
		return nil, err
	}
	m.mu.Lock()
	m.agentSess[sessID] = agent
	if native, ok := agent.(interface{ ConversationID() string }); ok && provider == "antigravity" {
		s.NativeResumed = native.ConversationID() != ""
	}
	s.Status = SessReady
	m.mu.Unlock()
	m.emit("session.status", map[string]string{"session_id": sessID, "status": SessReady})
	return s, nil
}

// An agy session keeps the exact forwarding headers, including rotating credentials.
func SessionFingerprint(provider string, servers []any) string {
	if provider == "antigravity" && len(servers) > 0 {
		raw, _ := json.Marshal(servers)
		return fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	return FingerprintMCPServers(servers)
}

// FingerprintMCPServers identifies the effective server configuration passed
// to ACP. Only the digest is retained; the built-in employee-scoped token is
// normalized because it may be reissued after a control-plane restart.
func FingerprintMCPServers(servers []any) string {
	if len(servers) == 0 {
		return ""
	}
	raw, err := json.Marshal(servers)
	if err != nil {
		return ""
	}
	var normalized []map[string]any
	if json.Unmarshal(raw, &normalized) == nil {
		for _, server := range normalized {
			name, _ := server["name"].(string)
			if !strings.EqualFold(name, "workflow-mcp") {
				continue
			}
			headers, _ := server["headers"].(map[string]any)
			if headers == nil {
				headers = map[string]any{}
				server["headers"] = headers
			}
			for key := range headers {
				if strings.EqualFold(key, "authorization") {
					headers[key] = "<employee-session-token>"
				}
			}
			headers["Authorization"] = "<employee-session-token>"
		}
		if normalizedBytes, marshalErr := json.Marshal(normalized); marshalErr == nil {
			raw = normalizedBytes
		}
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// FindActiveSession 查找员工当前活跃 Session。
func (m *Managers) FindActiveSession(employeeID string) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.EmployeeID == employeeID && s.Status != SessStopped && s.Status != SessUnknown {
			cp := *s
			return &cp
		}
	}
	return nil
}

// SessionReady requires both the lifecycle state and a live runtime binding.
func (m *Managers) SessionReady(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	return s != nil && s.Status == SessReady && agentReady(m.agentSess[id])
}

func agentReady(agent providers.AgentSession) bool {
	if agent == nil {
		return false
	}
	if state, ok := agent.(interface{ Ready() bool }); ok {
		return state.Ready()
	}
	return true
}

func (m *Managers) markSession(id, status string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok {
		s.Status = status
	}
}

// RunJob 在已有或按需 Session 上跑 Job；完成后不强制关 Session（可复用）。
// 返回的 Job.Prompt 对应输入；回复文本通过第二返回值给出。
func (m *Managers) RunJob(ctx context.Context, jobID, employeeID, sessionID, prompt string) (*Job, string, error) {
	return m.RunJobWithOutput(ctx, jobID, employeeID, sessionID, prompt, nil)
}

// RunJobWithOutput 在执行 Job 的同时转发 Agent 面向用户的增量文本。
func (m *Managers) RunJobWithOutput(ctx context.Context, jobID, employeeID, sessionID, prompt string, onOutput func(string)) (*Job, string, error) {
	return m.RunJobWithEvents(ctx, jobID, employeeID, sessionID, prompt, onOutput, nil)
}

// RunJobWithEvents 在执行 Job 时转发回复增量和安全的用户可见进度摘要。
func (m *Managers) RunJobWithEvents(ctx context.Context, jobID, employeeID, sessionID, prompt string, onOutput, onActivity func(string)) (*Job, string, error) {
	m.mu.Lock()
	j := &Job{ID: jobID, EmployeeID: employeeID, SessionID: sessionID, Prompt: prompt, Status: JobRunning}
	m.jobs[jobID] = j
	agent := m.agentSess[sessionID]
	session := m.sessions[sessionID]
	if !agentReady(agent) || session == nil || session.EmployeeID != employeeID || session.Status != SessReady {
		j.Status = JobFailed
		m.mu.Unlock()
		return j, "", fmt.Errorf("session 未就绪")
	}
	session.Status = SessBusy
	m.mu.Unlock()
	m.emit("job.status", map[string]string{"job_id": jobID, "status": JobRunning})

	m.mu.Lock()
	cb := m.inquiryCallback
	m.mu.Unlock()

	progress, _ := ctx.Value(progressKey{}).(*progressTimer)
	if cb != nil {
		if setter, ok := agent.(interface{ SetInquiryHandler(acp.InquiryHandler) }); ok {
			inquiryCtx, cancelInquiries := context.WithCancel(ctx)
			defer cancelInquiries()
			// One Feishu decision at a time per job. Parallel tool calls must not supersede each other.
			gate := make(chan struct{}, 1)
			setter.SetInquiryHandler(func(request context.Context, inq acp.Inquiry) (string, error) {
				inquiryCtx, finish := context.WithCancel(inquiryCtx)
				defer finish()
				if request != nil {
					stop := context.AfterFunc(request, finish)
					defer stop()
				}
				select {
				case gate <- struct{}{}:
					defer func() { <-gate }()
				case <-inquiryCtx.Done():
					return "", inquiryCtx.Err()
				}
				resume := progress.pause()
				defer resume()
				return cb(inquiryCtx, jobID, employeeID, inq)
			})
			defer setter.SetInquiryHandler(nil)
		}
	}

	providerName := ""
	m.mu.Lock()
	if s, ok := m.sessions[sessionID]; ok {
		providerName = s.Provider
	}
	m.mu.Unlock()

	runtimeName := tokenusage.AgentRuntime(providerName)
	execRec := &tokenusage.AgentExecution{
		TaskID:            jobID,
		DigitalEmployeeID: employeeID,
		Runtime:           runtimeName,
		ProviderSessionID: sessionID,
		ProviderRunID:     fmt.Sprintf("%s-%s", jobID, sessionID),
	}
	if m.UsageCollector != nil {
		_ = m.UsageCollector.Start(execRec)
	}

	streamDone := make(chan struct{})
	streamExited := make(chan struct{})
	if onOutput != nil || onActivity != nil || progress != nil {
		var events <-chan acp.Event
		if source, ok := agent.(interface{ Events() <-chan acp.Event }); ok {
			events = source.Events()
		}
		observer, _ := ctx.Value(progressObserverKey{}).(func(time.Time))
		var checkpoint time.Time
		forward := func(ev acp.Event) {
			if ev.Type == "agent_progress" || (ev.Type == "assistant_delta" || ev.Type == "agent_activity") && len(ev.Payload) > 0 {
				progress.progress()
				if observer != nil && time.Since(checkpoint) >= 10*time.Second {
					checkpoint = time.Now()
					observer(checkpoint)
				}
			}
			if ev.Type == "assistant_delta" && len(ev.Payload) > 0 {
				if onOutput != nil {
					onOutput(string(ev.Payload))
				}
			} else if ev.Type == "agent_activity" && len(ev.Payload) > 0 {
				if onActivity != nil {
					onActivity(string(ev.Payload))
				}
			}
		}
		go func() {
			defer close(streamExited)
			for {
				select {
				case <-streamDone:
					// Send 返回时 ACP 可能还有已缓冲的最后几段回复；先排空，
					// 避免终态事件先于最后的实时内容落到服务端。
					for {
						select {
						case ev, ok := <-events:
							if !ok {
								return
							}
							forward(ev)
						default:
							return
						}
					}
				case <-ctx.Done():
					return
				case ev, ok := <-events:
					if !ok {
						return
					}
					forward(ev)
				}
			}
		}()
	} else {
		close(streamExited)
	}
	reply, err := agent.Send(ctx, []byte(prompt))
	timeout, _ := context.Cause(ctx).(*JobTimeout)
	close(streamDone)
	<-streamExited

	var usage *tokenusage.TokenUsage
	if m.UsageCollector != nil {
		usage, _ = m.UsageCollector.CaptureFromSession(ctx, execRec, agent)
	} else if r, ok := agent.(tokenusage.SessionReporter); ok {
		usage = r.LastTokenUsage()
	}
	if usage == nil {
		usage = &tokenusage.TokenUsage{
			Provider:    providerName,
			Source:      "unavailable",
			UsageStatus: tokenusage.StatusUnavailable,
		}
	}
	usage.Normalize()
	var summary *tokenusage.TokenUsageSummary
	if m.UsageCollector != nil {
		summary, _ = m.UsageCollector.Finalize(jobID)
	} else {
		summary = tokenusage.Aggregate([]*tokenusage.TokenUsage{usage})
	}

	m.mu.Lock()
	if cur, ok := m.jobs[jobID]; ok {
		cur.InputTokens = summary.InputTokens
		cur.OutputTokens = summary.OutputTokens
		cur.TotalTokens = summary.TotalTokens
		cur.Agent = firstNonEmpty(usage.Provider, providerName)
		cur.TokenSource = usage.Source
		cur.UsageStatus = summary.UsageStatus
		cur.TokenUsage = usage
		cur.UsageSummary = summary
	}
	// A cancelled/stopped turn can finish after StopSession, or after a new
	// session with the same ID starts. Only this still-active instance may
	// transition back to READY; late completion must not resurrect it.
	if timeout == nil && m.sessions[sessionID] == session && session.Status == SessBusy && m.agentSess[sessionID] != nil {
		session.Status = SessReady
	}
	m.mu.Unlock()
	if timeout != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.stopSession(stopCtx, sessionID, session)
		m.setJob(jobID, JobTimedOut)
		return j, reply, timeout
	}
	if err != nil {
		var incomplete *acp.IncompleteError
		if errors.As(err, &incomplete) && reply != "" {
			m.setJob(jobID, JobBlocked)
		} else {
			m.setJob(jobID, JobFailed)
		}
		return j, reply, err
	}
	m.setJob(jobID, JobSuccess)
	m.emit("job.status", map[string]string{"job_id": jobID, "status": JobSuccess})
	return j, reply, nil
}

// CancelJob 中止正在运行该 Job 的 Agent 进程，并释放对应工作区锁。
func (m *Managers) CancelJob(ctx context.Context, jobID string) error {
	m.mu.Lock()
	j, ok := m.jobs[jobID]
	m.mu.Unlock()
	if !ok || j == nil || j.SessionID == "" {
		return ErrNotFound
	}
	return m.StopSession(ctx, j.SessionID)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func (m *Managers) setJob(id, status string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[id]; ok {
		j.Status = status
	}
}

// MarkUnknown 崩溃恢复：不标 SUCCESS。
func (m *Managers) MarkUnknown(sessionID, jobID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sessionID != "" {
		if s, ok := m.sessions[sessionID]; ok && s.Status != SessStopped {
			s.Status = SessUnknown
		}
	}
	if jobID != "" {
		if j, ok := m.jobs[jobID]; ok && j.Status == JobRunning {
			j.Status = JobUnknown
		}
	}
}

// StopSession 停止并释放 Workspace 锁。
func (m *Managers) StopSession(ctx context.Context, sessionID string) error {
	return m.stopSession(ctx, sessionID, nil)
}

// 超时回收只作用于执行本次任务的会话，避免误停同 ID 的新会话。
func (m *Managers) stopSession(ctx context.Context, sessionID string, expected *Session) error {
	m.mu.Lock()
	s, ok := m.sessions[sessionID]
	if expected != nil && s != expected {
		m.mu.Unlock()
		return ErrNotFound
	}
	agent := m.agentSess[sessionID]
	delete(m.agentSess, sessionID)
	if ok {
		if w := m.employeeWorkspace(s.WorkspaceID, s.EmployeeID); w != nil && w.LockedBy == sessionID {
			w.LockedBy = ""
		}
		s.Status = SessStopped
		provName := s.Provider
		m.mu.Unlock()
		if agent != nil {
			_ = agent.Stop(ctx)
		}
		if p, err := m.Registry.Get(provName); err == nil {
			_ = p.Stop(ctx, sessionID)
		}
		m.emit("session.status", map[string]string{"session_id": sessionID, "status": SessStopped})
		return nil
	}
	m.mu.Unlock()
	return ErrNotFound
}

// StopAll 停止当前全部活跃会话。
func (m *Managers) StopAll(ctx context.Context) {
	for _, s := range m.ListSessions() {
		_ = m.StopSession(ctx, s.ID)
	}
}

// Snapshot 状态快照。
func (m *Managers) Snapshot() (emps, wss, sess, jobs int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.employees), len(m.workspaces), len(m.sessions), len(m.jobs)
}

func (m *Managers) GetSession(id string) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, false
	}
	cp := *s
	return &cp, true
}

func (m *Managers) GetJob(id string) (*Job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return nil, false
	}
	cp := *j
	return &cp, true
}

func (m *Managers) ListSessions() []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		cp := *s
		out = append(out, &cp)
	}
	return out
}

func (m *Managers) ListJobs() []*Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Job, 0, len(m.jobs))
	for _, j := range m.jobs {
		cp := *j
		out = append(out, &cp)
	}
	return out
}

func (m *Managers) emit(typ string, payload map[string]string) {
	if m.Sink != nil {
		m.Sink(typ, payload)
	}
}

// RecoverRunning 将仍标记 RUNNING 的 Job / 非 STOPPED Session 标 UNKNOWN（重启恢复）。
func (m *Managers) RecoverRunning() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.Status != SessStopped && s.Status != SessUnknown {
			s.Status = SessUnknown
		}
	}
	for _, j := range m.jobs {
		if j.Status == JobRunning {
			j.Status = JobUnknown
		}
	}
}

func (m *Managers) employeeWorkspace(id, employeeID string) *Workspace {
	if w := m.workspaces[id+"\x00"+employeeID]; w != nil {
		return w
	}
	return m.workspaces[id]
}
func (m *Managers) EnsureUserWorkspace(id, employeeID, root, username, name string) (*Workspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !validResourceID(id) || !validResourceID(employeeID) {
		return nil, fmt.Errorf("非法工作区或员工 ID")
	}
	path, err := managedWorkspacePath(root, username, name)
	if err != nil {
		return nil, err
	}
	key := id + "\x00" + employeeID
	if old := m.workspaces[key]; old != nil && old.Path == path {
		return old, nil
	}
	w := &Workspace{ID: id, EmployeeID: employeeID, RootPath: root, UserDirectory: username, DirectoryName: name, Path: path}
	m.workspaces[key] = w
	return w, nil
}
