// Package daemon 实现 aew daemon 启动流水线。
// Load Config → Identity → Store/Recover → IPC → Connect → Heartbeat → Ready。
// 设计依据：设计文档 §123、§68、§89。
package daemon

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	input "github.com/ai-employee-platform/gen/jobinput"
	"github.com/ai-employee-platform/gen/webhookpolicy"
	"github.com/ai-employee-platform/workstation/internal/acp"
	"github.com/ai-employee-platform/workstation/internal/artifactlocal"
	"github.com/ai-employee-platform/workstation/internal/config"
	"github.com/ai-employee-platform/workstation/internal/controlplane/ack"
	grpcclient "github.com/ai-employee-platform/workstation/internal/controlplane/grpc"
	"github.com/ai-employee-platform/workstation/internal/controlplane/heartbeat"
	"github.com/ai-employee-platform/workstation/internal/controlplane/outbox"
	"github.com/ai-employee-platform/workstation/internal/controlplane/reconnect"
	"github.com/ai-employee-platform/workstation/internal/identity"
	"github.com/ai-employee-platform/workstation/internal/ipc"
	"github.com/ai-employee-platform/workstation/internal/monitor"
	"github.com/ai-employee-platform/workstation/internal/platform"
	"github.com/ai-employee-platform/workstation/internal/providers"
	"github.com/ai-employee-platform/workstation/internal/providers/antigravity"
	"github.com/ai-employee-platform/workstation/internal/providers/codex"
	"github.com/ai-employee-platform/workstation/internal/providers/cursor"
	"github.com/ai-employee-platform/workstation/internal/runtime"
	"github.com/ai-employee-platform/workstation/internal/runtime/process"
	"github.com/ai-employee-platform/workstation/internal/runtime/recovery"
	"github.com/ai-employee-platform/workstation/internal/service"
	"github.com/ai-employee-platform/workstation/internal/skillsync"
)

// Options 启动选项。
type Options struct {
	Paths     platform.Paths
	Config    *config.Config
	Transport ipc.Transport
	// SkipConnect 测试时可跳过 gRPC
	SkipConnect bool
	Journal     ack.Journal
}

// Daemon 运行时实例。
type Daemon struct {
	Opts      Options
	Runtime   *runtime.Managers
	Recovery  *recovery.Manager
	Proc      *process.Manager
	Registry  *providers.Registry
	Monitor   *monitor.Sampler
	Outbox    outbox.Store
	journal   *journal
	probes    sync.Map
	Backoff   *reconnect.Backoff
	Ready     atomic.Bool
	sample    atomic.Pointer[monitor.Sample]
	eventSeq  atomic.Uint64 // Control Plane 事件严格递增序号（不可为 0）
	wsID      string
	Artifacts *artifactlocal.Queue
	ArtUpload *artifactlocal.Uploader

	modelMu         sync.Mutex
	modelCache      []heartbeat.ModelInfo
	modelErrors     map[string]string
	modelCheckedAt  time.Time
	modelRefreshing bool
	modelAgain      bool

	inqMu            sync.Mutex
	pendingInquiries map[string]chan string
	activeSessMu     sync.Mutex
	activeSess       *grpcclient.Session
	cancelMu         sync.Mutex
	cancel           context.CancelFunc
	jobCancelMu      sync.Mutex
	jobCancels       map[string]context.CancelFunc
}

// outputBatcher 合并 ACP token 事件，减少 Outbox 与 gRPC 事件数量。
type outputBatcher struct {
	daemon           *Daemon
	jobID            string
	session          string
	employee         string
	mu               sync.Mutex
	buffer           strings.Builder
	sequence         atomic.Uint64
	activitySequence atomic.Uint64
	timer            *time.Timer
}

func (b *outputBatcher) Add(text string) {
	if text == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buffer.WriteString(text)
	if b.buffer.Len() >= 512 {
		b.flushLocked()
		return
	}
	if b.timer == nil {
		b.timer = time.AfterFunc(350*time.Millisecond, func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.flushLocked()
		})
	}
}

func (b *outputBatcher) Flush() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.flushLocked()
}

func (b *outputBatcher) AddActivity(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if runes := []rune(text); len(runes) > 600 {
		text = string(runes[:600]) + "…"
	}
	payload, _ := json.Marshal(map[string]string{
		"kind": "agent_activity", "activity_sequence": strconv.FormatUint(b.activitySequence.Add(1), 10), "text": text,
	})
	_ = b.daemon.Outbox.Enqueue(b.daemon.newEvent(b.jobID, b.session, b.employee,
		aiev1.EventType_EVENT_TYPE_JOB_PROGRESS, string(payload)))
}

func (b *outputBatcher) flushLocked() {
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.buffer.Len() == 0 {
		return
	}
	text := b.buffer.String()
	b.buffer.Reset()
	for len(text) > 0 {
		size := min(len(text), 64<<10)
		for size < len(text) && !utf8.RuneStart(text[size]) && size > 0 {
			size--
		}
		if size == 0 {
			size = min(len(text), 64<<10)
		}
		chunk := text[:size]
		text = text[size:]
		payload, _ := json.Marshal(map[string]string{
			"kind": "agent_delta", "delta_sequence": strconv.FormatUint(b.sequence.Add(1), 10), "text": chunk,
		})
		_ = b.daemon.Outbox.Enqueue(b.daemon.newEvent(b.jobID, b.session, b.employee,
			aiev1.EventType_EVENT_TYPE_JOB_PROGRESS, string(payload)))
	}
}

// New 组装 Daemon。
func New(opts Options) *Daemon {
	if opts.Config == nil {
		opts.Config = config.Default()
	}
	if opts.Paths == nil {
		opts.Paths = platform.Detect()
	}
	if opts.Transport == nil {
		opts.Transport = ipc.DefaultTransport()
	}
	if opts.Journal == nil {
		opts.Journal = ack.NewMemoryJournal()
	}
	proc := process.NewManager(
		"agent", "agent.exe", "agent.cmd", "agent-fake", "cursor-fake",
		"codex", "codex.exe", "codex-fake",
		"antigravity", "antigravity.exe", "antigravity.cmd", "agy", "agy.exe", "agy.cmd",
		"language_server", "language_server.exe", "agentapi.bat", "antigravity-fake",
	)
	reg := providers.NewRegistry()
	curPath, codPath, agyPath := "", "", ""
	if opts.Config.Providers != nil {
		if p, ok := opts.Config.Providers["cursor"]; ok {
			curPath = p.Path
		}
		if p, ok := opts.Config.Providers["codex"]; ok {
			codPath = p.Path
		}
		if p, ok := opts.Config.Providers["antigravity"]; ok {
			agyPath = p.Path
		}
	}
	reg.Register(cursor.NewProvider(proc, curPath))
	reg.Register(codex.NewProvider(proc, codPath))
	reg.Register(antigravity.NewProvider(proc, agyPath))
	rt := runtime.NewManagers(opts.Paths, reg)
	rt.MaxSess = opts.Config.MaxSessions
	ob := outbox.NewMemoryStore()
	// 本地 runtime 状态不走 CP Outbox：否则会污染事件序号，导致 JOB_* 被 EventStore 拒绝。
	rt.Sink = nil
	d := &Daemon{
		Opts:       opts,
		Runtime:    rt,
		Proc:       proc,
		Registry:   reg,
		Recovery:   &recovery.Manager{Runtime: rt, Proc: proc},
		Monitor:    &monitor.Sampler{},
		Outbox:     ob,
		Backoff:    reconnect.NewBackoff(60 * time.Second),
		jobCancels: make(map[string]context.CancelFunc),
	}
	artRoot := opts.Paths.DataDir()
	if artRoot == "" {
		artRoot = opts.Paths.IdentityDir()
	}
	d.Artifacts = artifactlocal.New(artRoot)
	if b, err := identity.Load(opts.Paths); err == nil && b != nil {
		d.wsID = b.WorkstationID
		d.ArtUpload = &artifactlocal.Uploader{
			HTTPBase: opts.Config.ControlPlaneHTTPEndpoint,
			Bundle:   b,
			Queue:    d.Artifacts,
		}
	}
	d.pendingInquiries = make(map[string]chan string)
	d.Runtime.SetInquiryCallback(func(ctx context.Context, jobID, empID string, inq acp.Inquiry) (string, error) {
		return d.handleAgentInquiry(ctx, jobID, empID, inq)
	})
	return d
}

// newEvent 构造带严格递增 Sequence 的事件（CP EventStore 要求 sequence > 0）。
func (d *Daemon) newEvent(jobID, sessionID, employeeID string, typ aiev1.EventType, payload string) *aiev1.Event {
	seq := d.eventSeq.Add(1)
	now := time.Now()
	idKey := jobID
	if idKey == "" {
		idKey = sessionID
	}
	if idKey == "" {
		idKey = "sys"
	}
	if d.journal != nil {
		idKey += fmt.Sprintf("-%d", now.UnixNano())
	}
	return &aiev1.Event{
		EventId:       fmt.Sprintf("ev-%s-%d", idKey, seq),
		WorkstationId: d.wsID,
		JobId:         jobID,
		SessionId:     sessionID,
		EmployeeId:    employeeID,
		Type:          typ,
		Meta: &aiev1.EnvelopeMeta{
			MessageId:       fmt.Sprintf("msg-%s-%d", idKey, seq),
			Sequence:        seq,
			TimestampUnixMs: now.UnixMilli(),
		},
		PayloadJson: payload,
	}
}

// stopRunningJob 先取消任务上下文，再关闭 Agent 进程以确保不会在后台继续执行。
func (d *Daemon) stopRunningJob(ctx context.Context, jobID string) error {
	if d.journal != nil {
		if _, err := d.journal.Exec("INSERT OR IGNORE INTO stops(job) VALUES(?)", jobID); err != nil {
			fmt.Printf("保存终止状态失败: %v\n", err)
		}
	}
	d.jobCancelMu.Lock()
	cancel := d.jobCancels[jobID]
	d.jobCancelMu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopCancel()
	if err := d.Runtime.CancelJob(stopCtx, jobID); err != nil && err != runtime.ErrNotFound {
		return err
	}
	_ = ctx
	return nil
}

func (d *Daemon) newJobEvent(jobID string, typ aiev1.EventType, payload string) *aiev1.Event {
	return d.newEvent(jobID, "", "", typ, payload)
}

// Run 阻塞运行直到 ctx 取消。
func (d *Daemon) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	d.cancelMu.Lock()
	d.cancel = cancel
	d.cancelMu.Unlock()

	paths := d.Opts.Paths
	_ = os.MkdirAll(paths.DataDir(), 0o755)
	_ = os.MkdirAll(paths.LogDir(), 0o755)

	// Identity
	if _, err := identity.Load(paths); err != nil {
		fmt.Fprintf(os.Stderr, "警告: 未注册身份（%v），Control Plane 连接将跳过\n", err)
		d.Opts.SkipConnect = true
	}

	if !d.Opts.SkipConnect {
		j, err := openJournal(paths.DataDir(), d.wsID)
		if err != nil {
			return fmt.Errorf("打开工作站执行日志失败: %w", err)
		}
		d.journal, d.Outbox = j, j
		defer j.Close()
		records, err := j.active()
		if err != nil {
			return err
		}
		for _, r := range records {
			d.monitorOriginal(ctx, r)
		}
	}
	// Recover
	d.Recovery.BootRecover()

	// IPC
	ipcSrv := &ipc.Server{
		Transport: d.Opts.Transport,
		Handler:   d.handleIPC,
	}
	go func() { _ = ipcSrv.Serve(ctx) }()

	// Connect + Heartbeat（可选）
	if !d.Opts.SkipConnect {
		go d.maintainControlPlane(ctx)
	}

	d.Ready.Store(true)
	fmt.Printf("aew daemon ready\nIPC=%s\n", d.Opts.Transport.Addr())

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			d.Ready.Store(false)
			return nil
		case <-ticker.C:
			sample := d.Monitor.Sample()
			d.sample.Store(&sample)
		}
	}
}

func (d *Daemon) currentSample() monitor.Sample {
	if p := d.sample.Load(); p != nil {
		return *p
	}
	return monitor.Sample{}
}

func (d *Daemon) maintainControlPlane(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		b, err := identity.Load(d.Opts.Paths)
		if err != nil {
			time.Sleep(d.Backoff.BeginReconnect())
			continue
		}
		cli, err := grpcclient.Dial(ctx, d.Opts.Config.ControlPlaneEndpoint, b)
		if err != nil {
			d.Backoff.MarkDisconnected()
			time.Sleep(d.Backoff.BeginReconnect())
			continue
		}
		sess := grpcclient.NewSession(cli, d.Opts.Journal)
		sess.Outbox = &outbox.Dispatcher{Store: d.Outbox}
		sess.HeartbeatInterval = 5 * time.Second
		// 连上控制面（注册/重连）后上报一次运行时模型。
		sess.OnConnected = func() {
			d.reportExecutions("")
			go d.reportModels(context.Background())
		}
		// 使用当前工作站身份，冲刷重启后待上传的制品。
		if d.ArtUpload == nil {
			d.ArtUpload = &artifactlocal.Uploader{
				HTTPBase: d.Opts.Config.ControlPlaneHTTPEndpoint,
				Bundle:   b,
				Queue:    d.Artifacts,
			}
		}
		retryCtx, stopRetry := context.WithCancel(ctx)
		go func() {
			ticker := time.NewTicker(2 * time.Minute)
			defer ticker.Stop()
			for {
				_, _ = d.ArtUpload.Flush()
				select {
				case <-retryCtx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
		sess.Stats = func() heartbeat.Stats {
			e, _, s, _ := d.Runtime.Snapshot()
			sample := d.currentSample()
			if sample.CPUPercent == 0 && sample.MemoryPercent == 0 && d.Monitor != nil {
				sample = d.Monitor.Sample()
			}
			return heartbeat.Stats{
				Employees: uint32(e),
				Sessions:  uint32(s),
				CPU:       sample.CPUPercent,
				Memory:    sample.MemoryPercent,
				Disk:      sample.DiskPercent,
				Providers: d.installedProviders(context.Background()),
			}
		}
		sess.OnCommand = func(cctx context.Context, cmd *aiev1.Command) error {
			return d.handleCommand(cctx, sess, cmd)
		}
		d.Backoff.MarkConnected()
		d.setActiveSession(sess)
		_ = sess.Run(ctx)
		stopRetry()
		d.setActiveSession(nil)
		_ = cli.Close()
		d.Backoff.MarkDisconnected()
		if ctx.Err() != nil {
			return
		}
		time.Sleep(d.Backoff.BeginReconnect())
	}
}

func (d *Daemon) handleCommand(ctx context.Context, sess *grpcclient.Session, cmd *aiev1.Command) error {
	switch cmd.GetType() {
	case aiev1.CommandType_COMMAND_TYPE_SYNC_SKILLS:
		payload := cmd.GetSyncSkills()
		if payload == nil {
			return nil
		}
		var meta struct{ Provider string }
		if json.Unmarshal([]byte(cmd.GetPayloadJson()), &meta) == nil && meta.Provider == "antigravity" {
			return antigravity.StageSkills(payload.GetEmployeeId(), payload.GetPackages())
		}
		_, err := skillsync.Sync(payload.GetPackages(), payload.GetTargetDir(), payload.GetPruneCursorNames())
		return err

	case aiev1.CommandType_COMMAND_TYPE_START_JOB:
		jobID := cmd.GetJobId()
		empID := cmd.GetEmployeeId()
		fmt.Printf("[Daemon] 收到 START_JOB command=%s job=%s employee=%s seq=%d\n", cmd.GetCommandId(), jobID, empID, cmd.GetMeta().GetSequence())
		if jobID == "" || empID == "" {
			return nil
		}
		var payload struct {
			Prompt                 string       `json:"prompt"`
			WorkspaceID            string       `json:"workspace_id"`
			WorkspacePath          string       `json:"workspace_path"`
			WorkspaceRoot          string       `json:"workspace_root"`
			WorkspaceUserDirectory string       `json:"workspace_user_directory"`
			Model                  string       `json:"model"`
			Provider               string       `json:"provider"`
			SessionGeneration      int64        `json:"session_generation"`
			ConversationContext    string       `json:"conversation_context"`
			ResetSessionContext    bool         `json:"reset_session_context"`
			InputAttachments       []input.File `json:"input_attachments"`
			TimeoutSec             int32        `json:"timeout_sec"`
		}
		if pJSON := cmd.GetPayloadJson(); pJSON != "" {
			_ = json.Unmarshal([]byte(pJSON), &payload)
		}
		startJob := cmd.GetStartJob()
		if startJob != nil {
			if startJob.GetPrompt() != "" {
				payload.Prompt = startJob.GetPrompt()
			}
			if startJob.GetWorkspaceId() != "" {
				payload.WorkspaceID = startJob.GetWorkspaceId()
			}
			if startJob.GetWorkspacePath() != "" {
				payload.WorkspacePath = startJob.GetWorkspacePath()
			}

		}

		if d.journal != nil {
			var found int
			err := d.journal.QueryRow("SELECT 1 FROM runs WHERE job=?", jobID).Scan(&found)
			if err == nil {
				return nil
			}
		}
		// 确保本地员工视图，驱动引擎来自中心下发的员工配置
		provider := "cursor"
		if payload.Provider != "" {
			provider = payload.Provider
		}
		if startJob != nil && startJob.GetProvider() != "" {
			provider = startJob.GetProvider()
		}
		restricted := provider == webhookpolicy.Provider || payload.Provider == webhookpolicy.Provider
		if restricted {
			provider = "codex"
			payload.ResetSessionContext = true
			payload.InputAttachments = nil
			startJob = nil // No tools, workflows, shared skills or replayed context.
		}
		employee, ensureErr := d.Runtime.EnsureEmployee(empID, empID, provider)
		if ensureErr != nil {
			err := ensureErr
			_ = sess.EnqueueEvent(d.newEvent(jobID, "", empID, aiev1.EventType_EVENT_TYPE_JOB_FAILED,
				fmt.Sprintf(`{"error":%q}`, err.Error())))
			return err
		}

		// 确保工作区视图（使用 Control Plane 下发的本机路径，禁止静默落到默认目录）
		wsID := payload.WorkspaceID
		if wsID != "" {
			var workspace *runtime.Workspace
			var err error
			if payload.WorkspaceRoot != "" || payload.WorkspaceUserDirectory != "" {
				workspace, err = d.Runtime.EnsureUserWorkspace(wsID, empID, payload.WorkspaceRoot, payload.WorkspaceUserDirectory, payload.WorkspacePath)
			} else {
				workspace, err = d.Runtime.EnsureWorkspace(wsID, empID, payload.WorkspacePath)
			}
			if err != nil {
				_ = sess.EnqueueEvent(d.newEvent(jobID, "", empID, aiev1.EventType_EVENT_TYPE_JOB_FAILED,
					fmt.Sprintf(`{"error":%q,"workspace_id":%q}`, err.Error(), wsID)))
				return err
			}
			payload.WorkspacePath = workspace.Path
		}

		// 将会话 MCP 配置转为 []any
		var mcpServers []any
		if startJob != nil {
			for _, m := range startJob.GetMcpServers() {
				entry := map[string]any{"name": m.GetName()}
				if m.GetType() != "" {
					entry["type"] = m.GetType()
				}
				if m.GetCommand() != "" {
					entry["command"] = m.GetCommand()
				}
				if len(m.GetArgs()) > 0 {
					entry["args"] = m.GetArgs()
				}
				if len(m.GetEnv()) > 0 {
					entry["env"] = m.GetEnv()
				}
				if m.GetUrl() != "" {
					entry["url"] = m.GetUrl()
				}
				if len(m.GetHeaders()) > 0 {
					entry["headers"] = m.GetHeaders()
				}
				mcpServers = append(mcpServers, entry)
			}
		}

		// 会话复用或按需创建；MCP 变化时需重建
		var sessID string
		restoreContext := false
		activeSess := d.Runtime.FindActiveSession(empID)
		targetSessionID := "ses-" + empID
		if payload.SessionGeneration > 0 {
			targetSessionID += "-" + strconv.FormatInt(payload.SessionGeneration, 10)
		}
		if restricted {
			targetSessionID = webhookpolicy.SessionPrefix + jobID
		}
		if wsID == "" {
			payload.WorkspacePath = employee.Dir
		}
		rec := execution{Job: jobID, Employee: empID, Session: targetSessionID, Workspace: filepath.Clean(payload.WorkspacePath), Started: time.Now(), Timeout: payload.TimeoutSec}
		if payload.WorkspacePath == "" {
			rec.Workspace = ""
		}
		if d.journal != nil {
			if provider == "codex" || provider == "antigravity" {
				if provider == "antigravity" {
					rec.AntigravityKey = rand.Text()
				}
				ok, err := d.journal.begin(rec)
				if err != nil {
					_ = sess.EnqueueEvent(d.newEvent(jobID, "", empID, aiev1.EventType_EVENT_TYPE_JOB_FAILED, jobFailurePayload(ctx, err, map[string]string{})))
					return err
				}
				if !ok {
					return nil
				}
			} else {
				var busy int
				if err := d.journal.QueryRow("SELECT count(*) FROM runs WHERE result IS NULL AND (employee=? OR (workspace<>'' AND workspace=? COLLATE NOCASE))", empID, rec.Workspace).Scan(&busy); err != nil || busy > 0 {
					return sess.EnqueueEvent(d.newEvent(jobID, "", empID, aiev1.EventType_EVENT_TYPE_JOB_FAILED, `{"error":"工作区或员工尚有待核实的任务"}`))
				}
			}
		}
		if startJob != nil && provider != "antigravity" {
			_, _ = skillsync.SyncFromStartJob(startJob)
		}
		mcpFingerprint := runtime.SessionFingerprint(provider, mcpServers)
		if activeSess != nil && activeSess.Status == runtime.SessBusy {
			err := runtime.ErrActiveSession
			_ = sess.EnqueueEvent(d.newEvent(jobID, activeSess.ID, empID, aiev1.EventType_EVENT_TYPE_JOB_FAILED,
				fmt.Sprintf(`{"error":%q,"session_id":%q}`, err.Error(), activeSess.ID)))
			return err
		}
		if activeSess != nil && activeSess.ID == targetSessionID && activeSess.WorkspaceID == wsID && activeSess.WorkspacePath == payload.WorkspacePath && activeSess.Provider == provider && activeSess.Model == payload.Model && activeSess.MCPFingerprint == mcpFingerprint && d.Runtime.SessionReady(activeSess.ID) {
			sessID = activeSess.ID
		} else {
			restoreContext = true
			if activeSess != nil {
				_ = d.Runtime.StopSession(ctx, activeSess.ID)
			}
			sessID = targetSessionID
			_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_SESSION_STARTED,
				fmt.Sprintf(`{"status":"STARTING","provider":%q,"workspace_id":%q}`, provider, wsID)))
			startCtx, startCancel := context.WithTimeout(ctx, 2*time.Minute)
			started, err := d.Runtime.StartSessionWithMCP(startCtx, sessID, empID, wsID, provider, mcpServers, payload.Model)
			startCancel()
			if err != nil {
				_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_SESSION_ERROR,
					fmt.Sprintf(`{"status":"ERROR","error":%q}`, err.Error())))
				_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_JOB_FAILED,
					fmt.Sprintf(`{"error":%q,"session_id":%q}`, err.Error(), sessID)))
				return err
			}
			restoreContext = !started.NativeResumed
			_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_SESSION_READY,
				fmt.Sprintf(`{"status":"READY","provider":%q,"workspace_id":%q}`, provider, wsID)))
		}

		_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_JOB_STARTED,
			fmt.Sprintf(`{"status":"running","session_id":%q,"provider":%q,"model":%q,"session_generation":%d}`, sessID, provider, payload.Model, payload.SessionGeneration)))

		jobCtx, cancel := runtime.WithJobTimeout(context.Background(), time.Duration(payload.TimeoutSec)*time.Second)
		d.jobCancelMu.Lock()
		d.jobCancels[jobID] = cancel
		d.jobCancelMu.Unlock()
		if d.journal != nil {
			var stopped bool
			if err := d.journal.QueryRow("SELECT EXISTS(SELECT 1 FROM stops WHERE job=?)", jobID).Scan(&stopped); err != nil || stopped {
				cancel()
				d.jobCancelMu.Lock()
				delete(d.jobCancels, jobID)
				d.jobCancelMu.Unlock()
				return sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_JOB_FAILED, `{"error":"启动已取消"}`))
			}
		}
		go func() {
			defer func() {
				d.jobCancelMu.Lock()
				delete(d.jobCancels, jobID)
				d.jobCancelMu.Unlock()
				cancel()
			}()
			output := &outputBatcher{daemon: d, jobID: jobID, session: sessID, employee: empID}
			effectivePrompt := promptWithMarkdownDefault(payload.Prompt)
			if !restricted && d.ArtUpload != nil && payload.WorkspacePath != "" {
				effectivePrompt += artifactlocal.OutputPrompt(jobID)
			}
			files, fileErr := d.ArtUpload.DownloadInputs(jobCtx, jobID, payload.WorkspacePath, payload.InputAttachments)
			if fileErr != nil {
				pl := jobFailurePayload(jobCtx, fileErr, map[string]string{"session_id": sessID})
				if d.Runtime.SessionReady(sessID) {
					_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_SESSION_READY, `{"status":"READY"}`))
				}
				_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_JOB_FAILED, pl))
				return
			}
			effectivePrompt = acp.PromptWithFiles(effectivePrompt, files)
			jobCtx = acp.WithInputFiles(jobCtx, files)
			if restoreContext && !payload.ResetSessionContext && payload.ConversationContext != "" {
				effectivePrompt = "【此前同一会话的消息，仅用于理解背景；不要重复执行历史任务】\n" + payload.ConversationContext +
					"\n【本轮用户任务】\n" + effectivePrompt
			}
			var hook *codex.Recovery
			if provider == "antigravity" {
				run := antigravity.Execution{Key: rec.AntigravityKey}
				if startJob != nil {
					run.Skills = antigravity.ScopedSkills(empID, startJob.GetSkillPackages())
				}
				if deadline, ok := jobCtx.Deadline(); ok {
					run.Deadline = deadline
				}
				jobCtx = antigravity.WithExecution(jobCtx, run)
				if run.Key != "" {
					defer d.cleanupAntigravity(rec)
				}
			}
			if d.journal != nil && provider == "codex" {
				probe := make(chan struct{}, 1)
				d.probes.Store(jobID, probe)
				defer d.probes.Delete(jobID)
				hook = &codex.Recovery{
					Probe:        probe,
					Progress:     func() { d.recoveryEvent(rec, "native_progress", "已确认原 Codex 回合仍在执行") },
					Save:         func(run codex.NativeRun) error { rec.Native = run; return d.journal.save(rec) },
					Disconnected: func(reason string) { d.recoveryEvent(rec, "agent_disconnected", reason) },
				}
				jobCtx = codex.WithRecovery(jobCtx, hook)
			}
			if d.journal != nil && (provider == "codex" || provider == "antigravity") {
				jobCtx = runtime.WithProgressObserver(jobCtx, func(at time.Time) {
					if _, err := d.journal.Exec("UPDATE runs SET last=? WHERE job=? AND result IS NULL", at.Unix(), jobID); err != nil {
						fmt.Printf("更新执行进度失败 job=%s: %v\n", jobID, err)
					}
				})
			}
			localJob, reply, rerr := d.Runtime.RunJobWithEvents(jobCtx, jobID, empID, sessID,
				effectivePrompt, output.Add, output.AddActivity)
			if restricted {
				_ = d.Runtime.StopSession(context.Background(), sessID)
				_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_SESSION_STOPPED, `{"status":"STOPPED"}`))
			}
			output.Flush()
			usage := map[string]string{
				"session_id":    sessID,
				"reply":         reply,
				"input_tokens":  "0",
				"output_tokens": "0",
				"total_tokens":  "0",
				"agent":         "",
				"token_source":  "unavailable",
				"usage_status":  "UNAVAILABLE",
			}
			if localJob != nil {
				usage["input_tokens"] = strconv.FormatInt(localJob.InputTokens, 10)
				usage["output_tokens"] = strconv.FormatInt(localJob.OutputTokens, 10)
				usage["total_tokens"] = strconv.FormatInt(localJob.TotalTokens, 10)
				usage["agent"] = localJob.Agent
				usage["token_source"] = localJob.TokenSource
				usage["usage_status"] = localJob.UsageStatus
				if localJob.TokenUsage != nil {
					u := localJob.TokenUsage
					usage["cached_input_tokens"] = strconv.FormatInt(u.CachedInputTokens, 10)
					usage["cache_write_input_tokens"] = strconv.FormatInt(u.CacheWriteInputTokens, 10)
					usage["cache_read_input_tokens"] = strconv.FormatInt(u.CacheReadInputTokens, 10)
					usage["reasoning_output_tokens"] = strconv.FormatInt(u.ReasoningOutputTokens, 10)
					usage["provider"] = u.Provider
					usage["provider_session_id"] = u.ProviderSessionID
					usage["provider_run_id"] = u.ProviderRunID
					usage["usage_source"] = u.Source
					if u.TotalTokens > 0 {
						usage["total_tokens"] = strconv.FormatInt(u.TotalTokens, 10)
					}
					if u.UsageStatus != "" {
						usage["usage_status"] = u.UsageStatus
					}
				}
			}
			if hook != nil && hook.Result != nil {
				addRecovered(usage, rec, hook.Result)
				_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_SESSION_STOPPED, `{"status":"STOPPED"}`))
			}
			if rerr != nil {
				pl := jobFailurePayload(jobCtx, rerr, usage)
				if localJob != nil && localJob.Status == runtime.JobTimedOut && (hook == nil || hook.Result == nil) {
					_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_SESSION_STOPPED, `{"status":"STOPPED"}`))
				}
				_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_JOB_FAILED, pl))
				if reply != "" {
					d.stageJobArtifact(jobID, "result-partial.md", "md", []byte(reply))
				}
				if d.Runtime.SessionReady(sessID) {
					_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_SESSION_READY, `{"status":"READY"}`))
				}
				return
			}
			if !restricted {
				reply = d.ArtUpload.Deliver(jobCtx, payload.WorkspacePath, jobID, reply)
			}
			usage["reply"] = reply
			usage["status"] = "success"
			usage["message"] = "Job executed successfully"
			pl, _ := json.Marshal(usage)
			_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_JOB_SUCCESS, string(pl)))
			// 文本制品默认 Markdown；用户在任务里明确要求其他格式时，正文仍按其要求。
			if reply == "" {
				reply = "任务已完成，但没有文本回复。\n"
			}
			d.stageJobArtifact(jobID, "result.md", "md", []byte(reply))
			// 断线后从原生记录恢复的会话已关闭，不能再次标记 READY。
			if d.Runtime.SessionReady(sessID) {
				_ = sess.EnqueueEvent(d.newEvent(jobID, sessID, empID, aiev1.EventType_EVENT_TYPE_SESSION_READY, `{"status":"READY"}`))
			}
		}()
		return nil

	case aiev1.CommandType_COMMAND_TYPE_STOP_JOB:
		return d.stopRunningJob(ctx, cmd.GetJobId())

	case aiev1.CommandType_COMMAND_TYPE_RESOLVE_INQUIRY:
		var p struct {
			InquiryID        string `json:"inquiry_id"`
			SelectedOptionID string `json:"selected_option_id"`
		}
		if pJSON := cmd.GetPayloadJson(); pJSON != "" {
			_ = json.Unmarshal([]byte(pJSON), &p)
		}
		d.resolveInquiry(p.InquiryID, p.SelectedOptionID)
		return nil

	case aiev1.CommandType_COMMAND_TYPE_UPDATE_WORKSTATION:
		var p struct {
			Op string `json:"op"`
		}
		if pJSON := cmd.GetPayloadJson(); pJSON != "" {
			_ = json.Unmarshal([]byte(pJSON), &p)
		}
		if p.Op == "recover_job" && cmd.GetJobId() != "" {
			d.reportExecutions(cmd.GetJobId())
		}
		if p.Op == "refresh_models" {
			go d.reportModels(context.Background())
		}
		return nil

	case aiev1.CommandType_COMMAND_TYPE_SHUTDOWN:
		// 服务端通知本工作站已被删除：通知 aew 自动停止运行并清理本地证书
		go func() {
			time.Sleep(150 * time.Millisecond)
			if d.Runtime != nil {
				d.Runtime.StopAll(context.Background())
			}
			_ = identity.Clear(d.Opts.Paths)
			mgr := service.New()
			_ = mgr.Stop()
			d.cancelMu.Lock()
			if d.cancel != nil {
				d.cancel()
			}
			d.cancelMu.Unlock()
			time.Sleep(300 * time.Millisecond)
			os.Exit(0)
		}()
		return nil
	}
	return nil
}

// 沿用 JOB_FAILED 事件以兼容旧服务端，新服务端根据 timeout_kind 区分超时。
func jobFailurePayload(ctx context.Context, err error, fields map[string]string) string {
	var incomplete *acp.IncompleteError
	if timeout, ok := context.Cause(ctx).(*runtime.JobTimeout); ok {
		fields["timeout_kind"] = timeout.Kind
		err = timeout
	} else if errors.As(err, &incomplete) && fields["reply"] != "" {
		fields["outcome"] = "BLOCKED"
		fields["evidence"] = incomplete.Evidence
	}
	fields["error"] = err.Error()
	payload, _ := json.Marshal(fields)
	return string(payload)
}

func (d *Daemon) setActiveSession(sess *grpcclient.Session) {
	d.activeSessMu.Lock()
	defer d.activeSessMu.Unlock()
	d.activeSess = sess
}

func (d *Daemon) getActiveSession() *grpcclient.Session {
	d.activeSessMu.Lock()
	defer d.activeSessMu.Unlock()
	return d.activeSess
}

func (d *Daemon) resolveInquiry(inquiryID, optionID string) {
	d.inqMu.Lock()
	ch, ok := d.pendingInquiries[inquiryID]
	if ok {
		delete(d.pendingInquiries, inquiryID)
	}
	d.inqMu.Unlock()
	if ok && ch != nil {
		select {
		case ch <- optionID:
		default:
		}
	}
}

func (d *Daemon) handleAgentInquiry(ctx context.Context, jobID, empID string, inq acp.Inquiry) (string, error) {
	sess := d.getActiveSession()
	if sess == nil {
		return "", fmt.Errorf("工作站未连接，无法请求确认")
	}
	inquiryID := fmt.Sprintf("INQ-%s-%d", jobID, time.Now().UnixNano())
	ch := make(chan string, 1)

	d.inqMu.Lock()
	d.pendingInquiries[inquiryID] = ch
	d.inqMu.Unlock()

	defer func() {
		d.inqMu.Lock()
		delete(d.pendingInquiries, inquiryID)
		d.inqMu.Unlock()
	}()

	payload, _ := json.Marshal(map[string]any{
		"inquiry_id":  inquiryID,
		"method":      inq.Method,
		"job_id":      jobID,
		"employee_id": empID,
		"message":     inq.Message,
		"allow_text":  inq.AllowText,
		"options":     inq.Options,
	})
	ev := d.newEvent(jobID, inq.SessionID, empID, aiev1.EventType_EVENT_TYPE_JOB_INQUIRY, string(payload))
	if err := sess.EnqueueEvent(ev); err != nil {
		return "", err
	}

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(15 * time.Minute):
		return "", fmt.Errorf("询问 %s 等待用户超时", inquiryID)
	case opt := <-ch:
		if opt == "" {
			return "", fmt.Errorf("没有收到玩家选择")
		}
		return opt, nil
	}
}

func (d *Daemon) handleIPC(ctx context.Context, req ipc.Request) ipc.Response {
	switch req.Method {
	case "ping":
		return okResult(map[string]any{"pong": true, "ready": d.Ready.Load()})
	case "status":
		e, w, s, j := d.Runtime.Snapshot()
		lastHeartbeatAck := ""
		if session := d.getActiveSession(); session != nil {
			if stamp := session.LastHeartbeatAck(); !stamp.IsZero() {
				lastHeartbeatAck = stamp.Format(time.RFC3339Nano)
			}
		}
		return okResult(map[string]any{
			"last_heartbeat_ack": lastHeartbeatAck,
			"ready":              d.Ready.Load(),
			"version":            config.Version,
			"employees":          e,
			"workspaces":         w,
			"sessions":           s,
			"jobs":               j,
			"reconnect":          d.Backoff.State(),
			"cpu_percent":        d.currentSample().CPUPercent,
			"mem_percent":        d.currentSample().MemoryPercent,
			"disk_percent":       d.currentSample().DiskPercent,
			"providers":          d.Registry.List(),
		})
	case "doctor":
		return d.doctor()
	case "employee.ensure":
		var p struct{ ID, Name, Provider string }
		_ = json.Unmarshal(req.Params, &p)
		e, err := d.Runtime.EnsureEmployee(p.ID, p.Name, p.Provider)
		if err != nil {
			return errResp(err)
		}
		return okResult(e)
	case "workspace.ensure":
		var p struct{ ID, EmployeeID, Path string }
		_ = json.Unmarshal(req.Params, &p)
		w, err := d.Runtime.EnsureWorkspace(p.ID, p.EmployeeID, p.Path)
		if err != nil {
			return errResp(err)
		}
		return okResult(w)
	case "session.start":
		var p struct{ ID, EmployeeID, WorkspaceID, Provider, Model string }
		_ = json.Unmarshal(req.Params, &p)
		s, err := d.Runtime.StartSessionWithMCP(ctx, p.ID, p.EmployeeID, p.WorkspaceID, p.Provider, nil, p.Model)
		if err != nil {
			return errResp(err)
		}
		return okResult(s)
	case "session.stop":
		var p struct{ ID string }
		_ = json.Unmarshal(req.Params, &p)
		if err := d.Runtime.StopSession(ctx, p.ID); err != nil {
			return errResp(err)
		}
		return okResult(map[string]string{"status": "stopped"})
	case "job.run":
		var p struct{ ID, EmployeeID, SessionID, Prompt string }
		_ = json.Unmarshal(req.Params, &p)
		j, reply, err := d.Runtime.RunJob(ctx, p.ID, p.EmployeeID, p.SessionID, p.Prompt)
		if err != nil {
			return errResp(err)
		}
		return okResult(map[string]any{"job": j, "reply": reply})
	case "provider.detect", "provider.models":
		var p struct{ Name string }
		_ = json.Unmarshal(req.Params, &p)
		prov, err := d.Registry.Get(p.Name)
		if err != nil {
			return errResp(err)
		}
		if req.Method == "provider.models" {
			d.modelMu.Lock()
			defer d.modelMu.Unlock()
			list := []heartbeat.ModelInfo{}
			for _, item := range d.modelCache {
				if item.Provider == p.Name {
					list = append(list, item)
				}
			}
			problem := d.modelErrors[p.Name]
			if d.modelCheckedAt.IsZero() {
				problem = "尚未完成首次同步，请检查控制面连接或在后台刷新模型列表"
			}
			return okResult(map[string]any{
				"provider": p.Name, "models": list, "error": problem,
				"cached": problem != "" && len(list) != 0, "refreshing": d.modelRefreshing,
				"checked_at": d.modelCheckedAt,
			})
		}
		info, err := prov.Detect(ctx)
		if err != nil {
			return errResp(err)
		}
		return okResult(info)
	case "recovery.check":
		var p struct{ SessionID, JobID string }
		_ = json.Unmarshal(req.Params, &p)
		crashed, err := d.Recovery.CheckProcessCrash(ctx, p.SessionID, p.JobID)
		if err != nil {
			return errResp(err)
		}
		return okResult(map[string]any{"crashed": crashed})
	default:
		return ipc.Response{OK: false, Error: "未知方法: " + req.Method}
	}
}

func (d *Daemon) doctor() ipc.Response {
	checks := []map[string]string{}
	add := func(name, status, detail string) {
		checks = append(checks, map[string]string{"name": name, "status": status, "detail": detail})
	}
	if _, err := identity.Load(d.Opts.Paths); err != nil {
		add("identity", "WARN", err.Error())
	} else {
		add("identity", "OK", "已注册")
	}
	cfgPath := filepath.Join(d.Opts.Paths.ConfigDir(), "config.yaml")
	if _, err := os.Stat(cfgPath); err != nil {
		add("config", "WARN", "使用默认配置")
	} else {
		add("config", "OK", cfgPath)
	}
	for _, name := range d.Registry.List() {
		p, _ := d.Registry.Get(name)
		info, _ := p.Detect(context.Background())
		if info != nil && info.Path != "" {
			detail := info.Path
			status := "OK"
			if name == "cursor" {
				loggedIn := false
				email := ""
				home, _ := os.UserHomeDir()
				cfgCandidates := []string{filepath.Join(home, ".cursor", "cli-config.json")}
				sysDrive := os.Getenv("SystemDrive")
				if sysDrive == "" {
					sysDrive = "C:"
				}
				if entries, rerr := os.ReadDir(filepath.Join(sysDrive, "\\Users")); rerr == nil {
					for _, entry := range entries {
						if entry.IsDir() && entry.Name() != "Public" && entry.Name() != "Default" && entry.Name() != "All Users" {
							cfgCandidates = append(cfgCandidates, filepath.Join(sysDrive, "\\Users", entry.Name(), ".cursor", "cli-config.json"))
						}
					}
				}
				for _, cf := range cfgCandidates {
					if data, rerr := os.ReadFile(cf); rerr == nil {
						var parsed struct {
							AuthInfo struct {
								Email string `json:"email"`
							} `json:"authInfo"`
						}
						if json.Unmarshal(data, &parsed) == nil && parsed.AuthInfo.Email != "" {
							loggedIn = true
							email = parsed.AuthInfo.Email
							break
						}
					}
				}

				if loggedIn {
					status = "OK"
					detail = fmt.Sprintf("%s (已登录授权: %s)", info.Path, email)
				} else {
					checkCtx, checkCancel := context.WithTimeout(context.Background(), 8*time.Second)
					cmd := exec.CommandContext(checkCtx, info.Path, "status")
					if len(cfgCandidates) > 0 {
						targetHome := filepath.Dir(filepath.Dir(cfgCandidates[len(cfgCandidates)-1]))
						cmd.Env = append(os.Environ(),
							"USERPROFILE="+targetHome,
							"HOME="+targetHome,
							"LOCALAPPDATA="+filepath.Join(targetHome, "AppData", "Local"),
							"APPDATA="+filepath.Join(targetHome, "AppData", "Roaming"),
						)
					}
					out, err := cmd.CombinedOutput()
					checkCancel()
					outStr := string(out)
					if err == nil && strings.Contains(outStr, "Logged in as") {
						status = "OK"
						detail = fmt.Sprintf("%s (%s)", info.Path, strings.TrimSpace(outStr))
					} else {
						status = "WARN"
						detail = fmt.Sprintf("%s (未登录授权，请在终端执行 'agent login')", info.Path)
					}
				}
			} else if name == "antigravity" {
				if agy, ok := p.(*antigravity.Provider); ok {
					ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
					models, err := agy.ListModels(ctx)
					cancel()
					if err != nil || len(models) == 0 {
						status, detail = "WARN", antigravity.ModelErrorMessage(err)
					} else {
						status, detail = "OK", fmt.Sprintf("%s (已读取 %d 个模型)", info.Path, len(models))
					}
				}
			}
			add("provider."+name, status, detail)
		} else {
			add("provider."+name, "WARN", "未检测到本机安装（可用 Fake ACP）")
		}
	}
	if d.Ready.Load() {
		add("daemon", "OK", "ready")
	} else {
		add("daemon", "FAIL", "not ready")
	}
	return okResult(map[string]any{"checks": checks})
}

func (d *Daemon) installedProviders(ctx context.Context) []string {
	if d.Registry == nil {
		return nil
	}
	var out []string
	for _, name := range d.Registry.List() {
		prov, err := d.Registry.Get(name)
		if err != nil {
			continue
		}
		info, err := prov.Detect(ctx)
		if err != nil || info == nil || info.Path == "" {
			continue
		}
		base := strings.ToLower(filepath.Base(info.Path))
		if strings.Contains(base, "fake") {
			continue
		}
		out = append(out, name)
	}
	return out
}

// promptWithMarkdownDefault 文本回复默认 Markdown，用户明确要求其他格式时仍以用户要求为准。
func promptWithMarkdownDefault(prompt string) string {
	const note = "执行类任务请实际操作并核验用户要求的结果，在最终回复中给出可核对的结果或未完成的原因。需要玩家选择时通过交互询问，等待答复后继续。\n【输出格式】文本回复与任务制品默认使用 Markdown（标题、列表、表格、代码块）。仅当用户明确要求纯文本、JSON、HTML 或其他格式时，才按该要求输出。"
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return note
	}
	return note + "\n\n" + prompt
}

// reportModels 向控制面上报一次模型列表。注册连上时调用，或响应刷新命令。不进入心跳周期。
func (d *Daemon) reportModels(ctx context.Context) {
	d.modelMu.Lock()
	if d.modelRefreshing {
		d.modelAgain = true
		d.modelMu.Unlock()
		return
	}
	d.modelRefreshing = true
	d.modelMu.Unlock()

	for {
		d.collectAndSendModels(ctx)
		d.modelMu.Lock()
		again := d.modelAgain
		d.modelAgain = false
		if !again {
			d.modelRefreshing = false
			d.modelMu.Unlock()
			return
		}
		d.modelMu.Unlock()
	}
}

func (d *Daemon) collectAndSendModels(ctx context.Context) {
	out, problems := d.collectModels(ctx)
	if len(out) == 0 && len(problems) == 0 {
		return
	}
	d.sendModelReport(out, problems)
}

func (d *Daemon) collectModels(ctx context.Context) ([]heartbeat.ModelInfo, map[string]string) {
	if d.Registry == nil {
		return nil, nil
	}
	d.modelMu.Lock()
	cached := append([]heartbeat.ModelInfo(nil), d.modelCache...)
	d.modelMu.Unlock()

	byProv := map[string][]heartbeat.ModelInfo{}
	for _, item := range cached {
		byProv[item.Provider] = append(byProv[item.Provider], item)
	}
	// A slow provider must not consume the time budget of another provider.
	cctx, cancel := context.WithTimeout(ctx, 22*time.Second)
	defer cancel()
	names := d.Registry.List()
	type result struct {
		name   string
		models []providers.Model
		err    error
	}
	results := make(chan result, len(names))
	pending := map[string]bool{}
	for _, name := range names {
		prov, err := d.Registry.Get(name)
		if err != nil {
			continue
		}
		lister, ok := prov.(interface {
			ListModels(context.Context) ([]providers.Model, error)
		})
		if !ok {
			continue
		}
		pending[name] = true
		go func() {
			models, err := lister.ListModels(cctx)
			results <- result{name, models, err}
		}()
	}
	problems := map[string]string{}
	for len(pending) != 0 {
		var r result
		select {
		case <-cctx.Done():
			for name := range pending {
				problems[name] = "模型查询超时，请检查网络和本机 CLI"
			}
			clear(pending)
			continue
		case r = <-results:
			delete(pending, r.name)
		}
		name, models := r.name, r.models
		if r.err != nil || len(models) == 0 {
			problems[name] = "未能获取模型，请检查工作站上的 CLI 安装和登录状态"
			if name == "antigravity" && r.err != nil {
				problems[name] = antigravity.ModelErrorMessage(r.err)
			}
			continue
		}
		items := make([]heartbeat.ModelInfo, 0, len(models))
		for _, m := range models {
			if m.ID == "" {
				continue
			}
			label := m.Label
			if label == "" {
				label = m.ID
			}
			items = append(items, heartbeat.ModelInfo{Provider: name, ID: m.ID, Label: label})
		}
		if len(items) > 0 {
			byProv[name] = items
		}
	}
	var out []heartbeat.ModelInfo
	for _, name := range names {
		out = append(out, byProv[name]...)
	}
	d.modelMu.Lock()
	d.modelCache = out
	d.modelErrors = problems
	d.modelCheckedAt = time.Now()
	d.modelMu.Unlock()
	return out, problems
}

func (d *Daemon) sendModelReport(out []heartbeat.ModelInfo, problems map[string]string) {
	sess := d.getActiveSession()
	if sess == nil || d.Runtime == nil {
		return
	}
	e, _, s, _ := d.Runtime.Snapshot()
	sample := d.currentSample()
	if sample.CPUPercent == 0 && sample.MemoryPercent == 0 && d.Monitor != nil {
		sample = d.Monitor.Sample()
	}
	_ = sess.SendHeartbeat(context.Background(), heartbeat.Stats{
		Employees:   uint32(e),
		Sessions:    uint32(s),
		CPU:         sample.CPUPercent,
		Memory:      sample.MemoryPercent,
		Disk:        sample.DiskPercent,
		Providers:   d.installedProviders(context.Background()),
		Models:      out,
		ModelErrors: problems,
	})
}

func okResult(v any) ipc.Response {
	b, _ := json.Marshal(v)
	return ipc.Response{OK: true, Result: b}
}

func errResp(err error) ipc.Response {
	return ipc.Response{OK: false, Error: err.Error()}
}

// stageJobArtifact 本地 Stage 并尽力上传（失败保留队列）。
func (d *Daemon) stageJobArtifact(jobID, name, typ string, data []byte) {
	if d.Artifacts == nil || len(data) == 0 {
		return
	}
	if d.ArtUpload != nil {
		_, _ = d.ArtUpload.StageAndTryUpload(jobID, name, typ, data)
		return
	}
	_, _ = d.Artifacts.Stage(jobID, name, typ, data)
}
