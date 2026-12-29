// Package main 是 Control Plane 服务进程入口。
// 启动 Admin REST / SSE / Feishu Webhook 与 Workstation mTLS gRPC。
// 设计依据：设计文档 §4–§5、§20、§78。
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	// 时区数据编进二进制。运行镜像没有 tzdata 时，Asia/Shanghai 会加载失败并按 UTC 计时。
	_ "time/tzdata"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/approval"
	"github.com/ai-employee-platform/server/internal/artifact"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/authz"
	"github.com/ai-employee-platform/server/internal/automation"
	"github.com/ai-employee-platform/server/internal/backup"
	backupdb "github.com/ai-employee-platform/server/internal/backup/database"
	"github.com/ai-employee-platform/server/internal/certca"
	"github.com/ai-employee-platform/server/internal/collector"
	"github.com/ai-employee-platform/server/internal/config"
	"github.com/ai-employee-platform/server/internal/database"
	"github.com/ai-employee-platform/server/internal/employee"
	"github.com/ai-employee-platform/server/internal/enrollment"
	"github.com/ai-employee-platform/server/internal/eventbus"
	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/ai-employee-platform/server/internal/infrastructure"
	"github.com/ai-employee-platform/server/internal/inquiry"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/jobinput"
	"github.com/ai-employee-platform/server/internal/mcp"
	"github.com/ai-employee-platform/server/internal/mcpauth"
	"github.com/ai-employee-platform/server/internal/mcpserver"
	"github.com/ai-employee-platform/server/internal/message"
	"github.com/ai-employee-platform/server/internal/metrics"
	"github.com/ai-employee-platform/server/internal/notification"
	"github.com/ai-employee-platform/server/internal/permission"
	"github.com/ai-employee-platform/server/internal/quota"
	"github.com/ai-employee-platform/server/internal/registry"
	"github.com/ai-employee-platform/server/internal/reliability"
	"github.com/ai-employee-platform/server/internal/scheduler"
	"github.com/ai-employee-platform/server/internal/secret"
	"github.com/ai-employee-platform/server/internal/session"
	"github.com/ai-employee-platform/server/internal/statepg"
	"github.com/ai-employee-platform/server/internal/taskconversation"
	"github.com/ai-employee-platform/server/internal/tokenusage"
	"github.com/ai-employee-platform/server/internal/workergrpc"
	"github.com/ai-employee-platform/server/internal/workflowmcp"
	"github.com/ai-employee-platform/server/internal/workspace"
	"github.com/ai-employee-platform/server/internal/workstation"
	"github.com/ai-employee-platform/server/internal/wsmember"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		fatal("加载配置失败: %v", err)
	}

	var auditor audit.Store = audit.NewMemory()
	bus := eventbus.New(500)

	var (
		users       auth.UserStore        = auth.NewMemoryUserStore()
		webSessions auth.SessionStore     = auth.NewMemorySessionStore()
		empStore    employee.Store        = employee.NewMemoryStore()
		wsStore     workspace.Store       = workspace.NewMemoryStore()
		sessStore   session.Store         = session.NewMemoryStore()
		jobStore    job.Store             = job.NewMemoryStore()
		wsMetaStore workstation.MetaStore = workstation.NewMemoryMeta()
		totpStore   approval.TOTPStore    = approval.NewMemoryTOTP()
		certStore   certca.CertificateStore
		wfStore     workflowmcp.Store      = workflowmcp.NewMemoryStore()
		mcpTokStore mcpauth.Store          = mcpauth.NewMemoryStore()
		autoStore   automation.Store       = automation.NewMemoryStore()
		artStore    artifact.Store         = artifact.NewMemoryStore()
		wsMembers   wsmember.Store         = wsmember.NewMemoryStore()
		wsShare     workstation.ShareStore = workstation.NewMemoryShare()
		quotaStore  quota.Store            = quota.NewMemoryStore()
		mcpStore    mcp.Store              = mcp.NewMemoryStore()
		pgSQL       *sql.DB
	)

	if cfg.DatabaseURL != "" {
		var db *database.DB
		var err error
		// Postgres 与本进程同时拉起时，第一次 ping 会拒绝连接。空库回退会让管理页误进首次设置。
		for attempt := 1; attempt <= 30; attempt++ {
			db, err = database.Open(cfg.DatabaseURL)
			if err == nil {
				break
			}
			fmt.Printf("⚠️ 连接 PostgreSQL 失败 (%v)，%d/30 秒后重试\n", err, attempt)
			time.Sleep(time.Second)
		}
		if err != nil {
			if strings.EqualFold(cfg.Env, "production") {
				fatal("PostgreSQL 连接失败且处于生产环境，禁止回退到内存存储: %v", err)
			}
			fmt.Printf("⚠️ 连接 PostgreSQL 仍失败 (%v)，回退到内存存储\n", err)
		} else {
			fmt.Println("✅ 数据库: 已连接 PostgreSQL，启用全量持久化 (Users, Employees, Workspaces, Jobs, Sessions, Workstations, TOTP, Certificates, WorkflowMCP, Automation, Artifacts)")
			defer db.Close()
			pgSQL = db.SQL
			auditor = audit.NewPostgres(pgSQL)
			users = db.NewUserStore()
			webSessions = db.NewWebSessionStore()
			empStore = db.NewEmployeeStore()
			wsStore = db.NewWorkspaceStore()
			sessStore = db.NewSessionStore()
			jobStore = db.NewJobStore()
			wsMetaStore = db.NewWorkstationMetaStore()
			totpStore = db.NewTOTPStore()
			certStore = db.NewCertStore()
			wfStore = workflowmcp.NewPostgresStore(db.SQL)
			mcpTokStore = mcpauth.NewPostgresStore(db.SQL)
			autoStore = automation.NewPostgresStore(db.SQL)
			artStore = artifact.NewPostgresStore(db.SQL)
			wsMembers = db.NewWSMemberStore()
			wsShare = db.NewShareStore()
			if err := db.EnsureWorkstationOwners(context.Background()); err != nil {
				fmt.Printf("⚠️ 回填工作站创建者成员失败: %v\n", err)
			}
			quotaStore = quota.NewPostgresStore(db.SQL)
			mcpStore = mcp.NewPGStore(db.SQL)
		}
	}

	if getenv("AIE_DEV_SEED_ADMIN", "0") == "1" {
		adminUser := getenv("AIE_ADMIN_USER", "admin")
		adminPass := getenv("AIE_ADMIN_PASSWORD", "admin123")
		if seeder, ok := users.(interface{ SeedAdmin(u, p, d string) error }); ok {
			_ = seeder.SeedAdmin(adminUser, adminPass, "Administrator")
		}
	}
	authSvc := auth.NewService(users, webSessions, auditor)
	authSvc.EnforceAdminMFA = cfg.RequireAdminMFA

	caDir := getenv("AIE_CA_DIR", "/var/lib/aie/ca")
	ca, err := certca.LoadOrNewAuthority(caDir)
	if err != nil {
		fatal("初始化 CA 失败: %v", err)
	}
	if certStore != nil {
		if err := ca.SetStore(certStore); err != nil {
			fatal("证书状态加载失败: %v", err)
		}
	}
	var enrollmentStore enrollment.Store = enrollment.NewMemoryStore()
	if pgSQL != nil {
		enrollmentStore = enrollment.NewPostgresStore(pgSQL)
	}
	enrollSvc := enrollment.NewService(enrollmentStore, ca, auditor)

	var vault secret.Store
	mv, err := secret.NewMemoryVault()
	if err != nil {
		fatal("初始化 Secret Vault 失败: %v", err)
	}
	vault = mv
	// 若设置 AIE_SECRET_DIR，改用文件加密 Vault（可插拔 Prod 路径）
	if dir := getenv("AIE_SECRET_DIR", ""); dir != "" {
		fv, err := secret.NewFileVault(dir)
		if err != nil {
			fatal("初始化 FileVault 失败: %v", err)
		}
		vault = fv
	}

	presence := reliability.NewPresence(5, 45)
	empSvc := employee.NewService(empStore, auditor, bus)
	wsSvc := workspace.NewService(wsStore, auditor)
	wsSvc.SetBinder(workspace.EmployeeBridge{
		GetByWorkspace: func(ctx context.Context, wsID string) (string, error) {
			e, err := empStore.FindByWorkspace(ctx, wsID)
			if err != nil || e == nil {
				return "", err
			}
			return e.ID, nil
		},
		SetWorkspace: func(ctx context.Context, empID, wsID string) error {
			e, err := empStore.Get(ctx, empID)
			if err != nil {
				return err
			}
			e.WorkspaceID = wsID
			e.UpdatedAt = time.Now().UTC()
			return empStore.Save(ctx, e)
		},
	})
	wsNodeSvc := workstation.NewService(ca, presence, wsMetaStore)
	sessSvc := session.NewService(sessStore, auditor, bus)
	jobSvc := job.NewService(jobStore, auditor, bus)
	var tokenUsageStore tokenusage.Store = tokenusage.NewMemoryStore()
	if pgSQL != nil {
		tokenUsageStore = tokenusage.NewPostgresStore(pgSQL)
	}
	tokenUsageSvc := tokenusage.NewService(tokenUsageStore, jobTokenBridge{jobs: jobSvc})
	msgSvc := message.NewService(message.NewMemoryStore(), auditor)

	artRoot := getenv("AIE_ARTIFACT_DIR", "")
	if artRoot == "" {
		secretDir := getenv("AIE_SECRET_DIR", "/data/secrets")
		artRoot = filepath.Join(filepath.Dir(secretDir), "artifacts")
	}
	_ = os.MkdirAll(artRoot, 0o750)
	artSvc := artifact.New(artStore, artRoot)
	artSvc.SetJobLookup(artifactJobLookup{jobs: jobSvc})
	outputDays, err := strconv.Atoi(getenv("AIE_OUTPUT_RETENTION_DAYS", "30"))
	if err != nil {
		fatal("交付文件保留天数配置错误: %v", err)
	}
	if err := artSvc.ConfigureOutputs(getenv("AIE_OUTPUT_DIR", filepath.Join(filepath.Dir(artRoot), "ai-outputs")), cfg.PublicServerURL, outputDays, caDir, getenv("AIE_SECRET_DIR", "/data/secrets")); err != nil {
		fatal("初始化交付目录失败: %v", err)
	}
	feishuSvc := feishu.NewService(vault)
	feishuSvc.DeliveryLinks = artSvc.DeliveryLinks
	if pgSQL != nil {
		feishuSvc.ClaimEvent = func(ctx context.Context, key string, ttl time.Duration) (bool, error) {
			return statepg.Claim(ctx, pgSQL, "feishu:"+feishuSvc.GetConfigPublic().AppID+":"+key, ttl)
		}
	}
	notifySvc := notification.New(feishuSvc, bus, jobSvc)

	// 启动飞书官方 WebSocket 长连接网关（若已配置并启用）
	if feishuSvc.Gateway != nil {
		_ = feishuSvc.Gateway.Restart(context.Background())
	}

	presence.OnOffline = func(wsID string) {
		bus.Publish(context.Background(), eventbus.TypeWorkstationOffline, map[string]string{"workstation_id": wsID})
		list, _ := jobSvc.List(context.Background())
		for _, j := range list {
			if j.WorkstationID == wsID && j.Status == job.StatusRunning {
				uj, err := jobSvc.MarkUnknown(context.Background(), j.ID, "system", "")
				if err == nil {
					_ = notifySvc.OnJobTerminal(context.Background(), uj)
				}
			}
		}
	}

	grpcHosts := append([]string{"localhost", "127.0.0.1", "::1"}, cfg.GRPCCertHosts...)
	if cfg.PublicServerURL != "" {
		if u, err := url.Parse(cfg.PublicServerURL); err == nil && u.Hostname() != "" {
			grpcHosts = append(grpcHosts, u.Hostname())
		}
	}
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			if addrs, err := iface.Addrs(); err == nil {
				for _, addr := range addrs {
					if ipNet, ok := addr.(*net.IPNet); ok && !ipNet.IP.IsLoopback() {
						grpcHosts = append(grpcHosts, ipNet.IP.String())
					}
				}
			}
		}
	}
	srvCert, err := workergrpc.LoadServerCertificate(ca, grpcHosts...)
	if err != nil {
		fatal("签发服务端证书失败: %v", err)
	}
	gs, lis, workerSvc, err := workergrpc.ListenAndServeWith(cfg.GRPCAddr, ca, srvCert, workergrpc.Options{
		CA:            ca,
		AllowedCIDRs:  cfg.GRPCAllowedCIDRs,
		Presence:      presence,
		ValidateEvent: resourceEventValidator(jobSvc, sessSvc, empSvc),
		OnModels: func(wsID string, models map[string][]reliability.ModelOption) {
			cached := make(map[string][]workstation.ModelOption, len(models))
			for provider, list := range models {
				for _, model := range list {
					cached[provider] = append(cached[provider], workstation.ModelOption{ID: model.ID, Label: model.Label})
				}
			}
			if err := wsNodeSvc.CacheModelsOnRefresh(context.Background(), wsID, cached); err != nil {
				fmt.Printf("[Workstation] 保存模型缓存失败 (ws=%s): %v\n", wsID, err)
			}
		},
	})
	if err != nil {
		fatal("启动 gRPC 失败: %v", err)
	}
	defer gs.GracefulStop()
	wsNodeSvc.SetCommander(workerSvc)
	sweepCtx, sweepCancel := context.WithCancel(context.Background())
	defer sweepCancel()
	go artSvc.RunOutputCleanup(sweepCtx)
	workerSvc.StartPresenceSweeper(sweepCtx, time.Second)
	if pgSQL != nil {
		statepg.StartReplayCleanup(sweepCtx, pgSQL)
	}

	sched := scheduler.New(jobSvc, empSvc, wsNodeSvc, presence, workerSvc)
	assignmentAuth := api.Deps{Config: cfg, Auth: authSvc, WSMembers: wsMembers, WSShare: wsShare}
	sched.AuthorizeAssignment = assignmentAuth.AuthorizeAssignment

	sched.SetWorkspaces(wsSvc)
	var taskConversationStore taskconversation.Store = taskconversation.NewMemoryStore()
	if pgSQL != nil {
		taskConversationStore = taskconversation.NewPostgresStore(pgSQL)
	}
	taskConversationSvc := taskconversation.NewService(taskConversationStore, feishuSvc, jobSvc, sched)
	taskConversationSvc.Employees = empSvc
	taskConversationSvc.Workstations = wsNodeSvc
	sched.SetTaskQueue(taskConversationSvc)
	feishuSvc.SetTaskConversationHandler(taskConversationSvc)
	notifySvc.SetConversationLookup(taskConversationSvc.ManagesJob)
	notifySvc.SetConversationStatusUpdater(taskConversationSvc.OnJobStatus)
	go taskConversationSvc.Run(sweepCtx)

	quotaSvc := quota.NewService(quotaStore)
	autoSvc := automation.New(autoStore, jobSvc, sched, vault, auditor)
	if pgSQL != nil {
		autoSvc.ClaimReplay = func(ctx context.Context, key string, ttl time.Duration) (bool, error) {
			return statepg.Claim(ctx, pgSQL, "automation:"+key, ttl)
		}
	}
	autoSvc.SetNotify(feishuSvc, notifySvc)
	sched.OnTerminal = func(ctx context.Context, j *job.Job) {
		taskConversationSvc.OnJobStatus(ctx, j.ID, j.Status, j.Result)
		_ = notifySvc.DispatchTerminal(ctx, j, autoSvc)
	}
	autoSvc.Quota = quotaSvc
	autoSvc.Roles = func(ctx context.Context, userID string) []string {
		u, err := users.FindByID(ctx, userID)
		if err != nil || u == nil {
			return nil
		}
		return u.Roles
	}

	inquirySvc := inquiry.NewService(workerSvc, jobSvc, empSvc, feishuSvc, notifySvc)
	inquirySvc.OnJobStatus = taskConversationSvc.OnJobStatus
	inquirySvc.ApproverForJob = func(ctx context.Context, jobID string) string {
		j, err := jobSvc.Get(ctx, jobID)
		if err != nil || j == nil {
			return ""
		}
		user, err := users.FindByID(ctx, j.CreatedBy)
		if err != nil || user == nil || user.Status != auth.StatusActive {
			return ""
		}
		verified := feishuSvc.BindingByEmployee(j.EmployeeID)
		if verified == nil || !verified.Verified || verified.OwnerUserID != j.CreatedBy {
			return ""
		}
		c, err := taskConversationStore.FindByJob(ctx, jobID)
		if err == nil && c != nil {
			if c.OwnerUserID == j.CreatedBy && c.EmployeeID == j.EmployeeID && feishuSvc.EmployeeHasOpenID(j.EmployeeID, c.OwnerOpenID) {
				return c.OwnerOpenID
			}
			return ""
		}
		e, err := empSvc.Get(ctx, j.EmployeeID)
		if err != nil || e == nil || e.OwnerUserID != j.CreatedBy {
			return ""
		}
		binding := feishuSvc.BindingByEmployee(e.ID)
		if binding == nil {
			return ""
		}
		return binding.FeishuOpenID
	}

	if feishuSvc != nil {
		if pgSQL != nil {
			if err := inquirySvc.SetPersistentStore(context.Background(), statepg.New(pgSQL, "inquiry.requests")); err != nil {
				fatal("审批请求恢复失败: %v", err)
			}
		}
		feishuSvc.SetInquiryHandler(inquirySvc)
	}

	workerSvc.ConfirmResult = func(ev *aiev1.Event) bool {
		if ev.Type != aiev1.EventType_EVENT_TYPE_JOB_SUCCESS && ev.Type != aiev1.EventType_EVENT_TYPE_JOB_FAILED {
			return true
		}
		j, err := jobSvc.Get(context.Background(), ev.JobId)
		return err == nil && j != nil && j.Terminal()
	}
	workerSvc.OnEvent = func(wsID string, ev *aiev1.Event) {
		ctx := context.Background()
		jobID := ev.GetJobId()
		sessID := ev.GetSessionId()
		empID := ev.GetEmployeeId()
		var payload map[string]string
		if pJSON := ev.GetPayloadJson(); pJSON != "" {
			_ = json.Unmarshal([]byte(pJSON), &payload)
		}
		if payload == nil {
			payload = make(map[string]string)
		}
		if sessID == "" {
			sessID = payload["session_id"]
		}
		if empID == "" {
			empID = payload["employee_id"]
		}
		if empID == "" && jobID != "" {
			if j, err := jobSvc.Get(ctx, jobID); err == nil && j != nil {
				empID = j.EmployeeID
			}
		}
		// 工作站没带上驱动引擎时，用员工默认引擎，避免会话被记成空值后在界面上被看成 Cursor。
		sessionProvider := strings.TrimSpace(payload["provider"])
		if sessionProvider == "" && empID != "" && ev.GetType() != aiev1.EventType_EVENT_TYPE_JOB_PROGRESS {
			if e, err := empSvc.Get(ctx, empID); err == nil && e != nil {
				sessionProvider = e.DefaultProvider
			}
		}

		switch ev.GetType() {
		case aiev1.EventType_EVENT_TYPE_SESSION_STARTED,
			aiev1.EventType_EVENT_TYPE_SESSION_READY,
			aiev1.EventType_EVENT_TYPE_SESSION_ERROR,
			aiev1.EventType_EVENT_TYPE_SESSION_STOPPED:
			st := payload["status"]
			if st == "" {
				switch ev.GetType() {
				case aiev1.EventType_EVENT_TYPE_SESSION_STARTED:
					st = session.StatusStarting
				case aiev1.EventType_EVENT_TYPE_SESSION_READY:
					st = session.StatusReady
				case aiev1.EventType_EVENT_TYPE_SESSION_ERROR:
					st = session.StatusError
				case aiev1.EventType_EVENT_TYPE_SESSION_STOPPED:
					st = session.StatusStopped
				}
			}
			if sessID != "" && empID != "" {
				_, _ = sessSvc.ReportFromWorkstation(ctx, sessID, empID, wsID, payload["workspace_id"], sessionProvider, st)
			}
			if jobID != "" {
				_ = jobSvc.AppendEvent(ctx, jobID, "SESSION", map[string]string{
					"session_id": sessID, "status": st, "event": ev.GetType().String(),
				})
				if sessID != "" {
					_ = jobSvc.BindSession(ctx, jobID, sessID)
				}
			}

		case aiev1.EventType_EVENT_TYPE_JOB_STARTED:
			if jobID != "" {
				sessionGeneration, _ := strconv.ParseInt(payload["session_generation"], 10, 64)
				taskConversationSvc.OnAgentSession(ctx, jobID, payload["provider"], payload["model"], sessionGeneration)
				if sessID != "" {
					_ = jobSvc.BindSession(ctx, jobID, sessID)
					_, _ = sessSvc.ReportFromWorkstation(ctx, sessID, empID, wsID, payload["workspace_id"], sessionProvider, session.StatusBusy)
				}
				if _, err := jobSvc.Transition(ctx, jobID, job.StatusRunning, "workstation", wsID, payload); err == nil {
					taskConversationSvc.OnJobStatus(ctx, jobID, job.StatusRunning, "")
				}
			}
		case aiev1.EventType_EVENT_TYPE_JOB_PROGRESS:
			switch payload["kind"] {
			case "agent_disconnected":
				if _, err := jobSvc.Transition(ctx, jobID, job.StatusUnknown, "workstation", wsID, payload); err == nil {
					taskConversationSvc.OnJobStatus(ctx, jobID, job.StatusUnknown, "")
				} else {
					_ = jobSvc.AppendEvent(ctx, jobID, "RECOVERY", payload)
				}
				return
			case "recovery_check":
				_ = jobSvc.AppendEvent(ctx, jobID, "RECOVERY", payload)
				return
			case "native_progress":
				if _, err := jobSvc.TransitionFrom(ctx, jobID, job.StatusUnknown, job.StatusRunning, "workstation", wsID, payload); err == nil {
					taskConversationSvc.OnJobStatus(ctx, jobID, job.StatusRunning, "")
				}
				return
			}
			if running := recoverJobStart(ctx, jobSvc, jobID, wsID, sessID, payload); running != nil {
				if e, err := empSvc.Get(ctx, running.EmployeeID); err == nil && e != nil {
					sessionProvider = e.DefaultProvider
				}
				if _, err := sessSvc.ReportFromWorkstation(ctx, sessID, running.EmployeeID, wsID, running.WorkspaceID, sessionProvider, session.StatusBusy); err == nil {
					_ = jobSvc.BindSession(ctx, jobID, sessID)
				}
				taskConversationSvc.OnJobStatus(ctx, jobID, job.StatusRunning, "")
			}
			switch payload["kind"] {
			case "agent_delta":
				sequence, _ := strconv.ParseUint(payload["delta_sequence"], 10, 64)
				taskConversationSvc.OnAgentDelta(ctx, ev.GetEventId(), jobID, sequence, payload["text"])
			case "agent_activity":
				sequence, _ := strconv.ParseUint(payload["activity_sequence"], 10, 64)
				taskConversationSvc.OnAgentActivity(ctx, ev.GetEventId(), jobID, sequence, payload["text"])
				_ = jobSvc.AppendEvent(ctx, jobID, "AGENT_ACTIVITY", map[string]string{"message": payload["text"]})
			}
		case aiev1.EventType_EVENT_TYPE_JOB_SUCCESS, aiev1.EventType_EVENT_TYPE_JOB_FAILED:
			if jobID == "" {
				return
			}
			status := job.StatusSuccess
			if ev.Type == aiev1.EventType_EVENT_TYPE_JOB_FAILED {
				status = jobFailureStatus(payload)
			}
			// Transition and result share one write under the status lock. Replayed
			// events cannot overwrite a cancellation or fire terminal effects twice.
			uj, err := jobSvc.Transition(ctx, jobID, status, "workstation", wsID, payload)
			if err != nil || uj == nil {
				return
			}
			if reply := payload["reply"]; reply != "" {
				data := map[string]string{"reply": reply}
				if status != job.StatusSuccess {
					data["partial"] = "true"
				}
				_ = jobSvc.AppendEvent(ctx, jobID, "AGENT_REPLY", data)
			}
			sched.Release(wsID)
			recordJobTokens(ctx, jobSvc, tokenUsageSvc, quotaStore, jobID, wsID, empID, payload)
			_ = notifySvc.DispatchTerminal(ctx, uj, autoSvc)
		case aiev1.EventType_EVENT_TYPE_JOB_INQUIRY:
			if inquirySvc != nil {
				inquirySvc.HandleInquiryEvent(ctx, wsID, ev)
			}
		}
	}
	var permStore permission.Store = permission.NewMemoryStore()
	var secretBindings secret.BindingStore = secret.NewMemoryBindings()
	var approvalStore approval.Store = approval.NewMemoryStore()
	if pgSQL != nil {
		permStore = permission.NewPostgresStore(pgSQL)
		secretBindings = secret.NewPostgresBindings(pgSQL)
		approvalStore = approval.NewPostgresStore(pgSQL)
	}
	if err := permission.EnsureDefault(permStore); err != nil {
		fatal("权限策略加载失败: %v", err)
	}
	permEng := permission.NewEngine(permStore, auditor)
	secretMgr := secret.NewManager(vault, secretBindings, auditor)
	if pgSQL != nil {
		if err := secretMgr.SetMetadataStore(context.Background(), statepg.New(pgSQL, "secret.metadata")); err != nil {
			fatal("Secret 元数据恢复失败: %v", err)
		}
	}
	approvalSvc := approval.New(approvalStore, totpStore, vault, jobSvc, permEng, auditor, bus)
	inputFiles := &jobinput.Store{Root: filepath.Join(artRoot, "inputs")}
	feishuSvc.InputFiles = inputFiles
	var infrastructureStore infrastructure.Store = infrastructure.NewMemoryStore()
	if pgSQL != nil {
		infrastructureStore = infrastructure.NewPostgresStore(pgSQL)
	}
	infrastructureSvc := infrastructure.New(infrastructureStore, secretMgr, vault, getenv("AIE_SOFTWARE_DIR", filepath.Join(artRoot, "software")))
	if err := infrastructureSvc.Seed(context.Background()); err != nil {
		fatal("初始化基础设施服务失败: %v", err)
	}
	infrastructureSvc.Enroll = func(ctx context.Context, label, actor string) (string, error) {
		token, _, err := enrollSvc.CreateToken(ctx, label, actor, "", 10*time.Minute, false, nil)
		return token, err
	}
	infrastructureSvc.WorkstationReady = func(ctx context.Context, id string) bool {
		return wsNodeSvc.Get(ctx, id).Status == reliability.StatusOnline
	}
	infrastructureSvc.Busy = sched.WorkstationBusy
	infrastructureSvc.RefreshModels = wsNodeSvc.RequestModelRefresh
	sched.Maintenance = infrastructureSvc.HostMaintenance
	go infrastructureSvc.Run(sweepCtx)

	var backupSvc *backup.Service
	if pgSQL != nil {
		backupStore := backup.NewPostgresStore(pgSQL)
		dbBackupProvider := backupdb.NewPostgresProvider(pgSQL)
		backupWorkDir := getenv("AIE_BACKUP_WORK_DIR", "/data/backup_work")
		backupDir := getenv("AIE_BACKUP_DIR", "/data/backups")
		_ = os.MkdirAll(backupDir, 0o750)
		_ = os.MkdirAll(backupWorkDir, 0o750)
		backupSvc = backup.NewService(backupStore, dbBackupProvider, backup.Config{
			CADir:       caDir,
			SecretDir:   getenv("AIE_SECRET_DIR", "/data/secrets"),
			ArtifactDir: artRoot,
			WorkDir:     backupWorkDir,
			MasterKey:   getenv("AIE_MASTER_KEY", ""),
		})
	}
	regSvc, _, err := registry.New(registry.NewMemoryStore(), getenv("AIE_PROVIDER_SIGNING_PUBKEY", ""))
	if err != nil {
		fatal("初始化 Provider Registry 失败: %v", err)
	}
	_ = regSvc.UpsertProvider(context.Background(), &registry.Provider{
		ID: "cursor", Name: "Cursor", Capabilities: map[string]bool{"acp": true, "headless": true},
	})
	_ = regSvc.UpsertProvider(context.Background(), &registry.Provider{
		ID: "codex", Name: "Codex", Capabilities: map[string]bool{"acp": true},
	})
	met := metrics.New()
	wfSvc := workflowmcp.NewService(wfStore)
	mcpAuthSvc := mcpauth.NewService(mcpTokStore)
	mcpSvc := mcp.NewService(mcpStore, secretMgr)
	mcpSvc.ResolvePrincipal = func(ctx context.Context, userID string) (mcp.Principal, error) {
		u, err := authSvc.Users().FindByID(ctx, userID)
		if err != nil || u == nil || u.Status != auth.StatusActive {
			return mcp.Principal{}, auth.ErrForbidden
		}
		grants, err := authSvc.Users().ListPermissionGrants(ctx, u.Roles)
		if err != nil {
			return mcp.Principal{}, err
		}
		return mcp.NewPrincipal(u.ID, u.Roles, grants), nil
	}
	var collectorStore collector.Store = collector.NewMemoryStore()
	if pgSQL != nil {
		collectorStore = collector.NewPostgresStore(pgSQL)
	}
	collectorSvc := collector.NewService(collectorStore, secretMgr)
	collectorSvc.PublicSources = true
	collectorSvc.JiraWebhookSecret = os.Getenv("AIE_JIRA_WEBHOOK_SECRET")
	collectorSvc.PlatformApp = func() (string, string, error) {
		c := feishuSvc.GetConfigPublic()
		if !c.Enabled {
			return "", "", fmt.Errorf("平台飞书应用未启用")
		}
		secret, err := feishuSvc.GetAppSecret()
		return c.AppID, secret, err
	}
	collectorSvc.UserIDByUsername = func(ctx context.Context, username string) (string, error) {
		u, err := users.FindByUsername(ctx, username)
		if err != nil || u == nil || u.Username != username || u.Status != auth.StatusActive {
			return "", auth.ErrForbidden
		}
		return u.ID, nil
	}
	collectorSvc.UserActive = func(ctx context.Context, id string) bool {
		u, err := users.FindByID(ctx, id)
		return err == nil && u != nil && u.Status == auth.StatusActive
	}
	collectorSvc.Audit = func(ctx context.Context, userID, tool, result string) {
		auditor.Log(ctx, "USER", userID, "collector.tool", result, "", map[string]string{"tool": tool})
	}
	collectorSvc.EmployeeWrites = &collector.EmployeeWrites{
		Employees: empSvc, MCP: mcpSvc, Tokens: mcpAuthSvc, GetJob: jobSvc.Get,
		Cards: &collector.WriteCards{Send: feishuSvc.SendWriteCard, Patch: feishuSvc.PatchMessageCard, PublicURL: cfg.PublicServerURL},
		Audit: func(ctx context.Context, owner, result string, meta map[string]string) {
			auditor.Log(ctx, "USER", owner, "collector.employee.write", result, "", meta)
		},
	}
	ownerUsername := func(ctx context.Context, owner string) (string, error) {
		u, err := users.FindByID(ctx, owner)
		if err != nil || u == nil || u.Status != auth.StatusActive {
			return "", auth.ErrForbidden
		}
		return u.Username, nil
	}
	jobNotifier := &collector.JobNotifier{
		Accounts: collectorSvc, GetJob: jobSvc.Get, OwnerUsername: ownerUsername,
		SendCard: func(ctx context.Context, owner, appID, openID, body, key string) (string, error) {
			username, err := ownerUsername(ctx, owner)
			if err != nil {
				return "", err
			}
			out, err := feishuSvc.SendJobCard(ctx, appID, openID, username, body, key)
			if err != nil {
				return "", err
			}
			return out.MessageID, nil
		},
		Audit: func(ctx context.Context, owner, result string, meta map[string]string) {
			auditor.Log(ctx, "USER", owner, "feishu.job_message", result, "", meta)
		},
	}
	feishuSvc.SetWriteAction(collectorSvc.DecideWriteCard)
	autoSvc.ReviewCards = &automation.ReviewCards{
		Send: feishuSvc.SendWriteCard, Patch: feishuSvc.PatchMessageCard, PublicURL: cfg.PublicServerURL,
		Resolve: func(ctx context.Context, a *automation.Automation) (string, string, string, error) {
			u, err := users.FindByID(ctx, a.CreatedBy)
			if err != nil || u == nil || u.Status != auth.StatusActive {
				return "", "", "", auth.ErrForbidden
			}
			perms, err := users.ListPermissionGrants(ctx, u.Roles)
			if err != nil {
				return "", "", "", err
			}
			var grants []authz.Grant
			for _, p := range perms {
				grants = append(grants, authz.Grant{Name: p.Code, Scope: authz.Scope(p.Scope)})
			}
			scope := authz.Resolve(grants, "automation.write")
			e, err := empSvc.Get(ctx, a.EmployeeID)
			if err != nil || e == nil || scope == authz.ScopeNONE || (scope != authz.ScopeALL && e.OwnerUserID != u.ID) {
				return "", "", "", auth.ErrForbidden
			}
			to, err := collectorSvc.FeishuAccountStatus(ctx, u.ID)
			if err != nil || !to.Available || to.NeedsRebind || to.OpenID == "" {
				return "", "", "", auth.ErrForbidden
			}
			return to.AppID, to.OpenID, e.Name, nil
		},
	}
	feishuSvc.SetWebhookAction(autoSvc.DecideReviewCard)
	sched.PrepareCollector = collectorSvc.PrepareCollector
	sched.PrepareNotifications = jobNotifier.Prepare
	feishuSvc.SetEventObserver(func(ctx context.Context, ev feishu.IncomingEvent) {
		collectorSvc.ObserveFeishuEvent(ctx, ev.ChatID, ev.MessageID)
	})
	go collectorSvc.Run(sweepCtx)

	bridge := &feishu.Bridge{
		AuthorizeUser: func(ctx context.Context, id string) error {
			u, err := users.FindByID(ctx, id)
			if err != nil || u == nil || u.Status != auth.StatusActive {
				return auth.ErrUnauthorized
			}
			return nil
		},
		Employees: empSvc, Jobs: jobSvc, Messages: msgSvc,
		Scheduler: sched, Notify: notifySvc, Feishu: feishuSvc,
		Workspaces:    wsSvc,
		Workstations:  wsNodeSvc,
		Conversations: taskConversationSvc,
		Quota:         quotaSvc,
		Roles: func(ctx context.Context, userID string) []string {
			u, err := users.FindByID(ctx, userID)
			if err != nil || u == nil {
				return nil
			}
			return u.Roles
		},
	}
	bridge.Wire()

	defaultMCPURL := "http://127.0.0.1:" + cfg.PublicHTTPPort + "/mcp"
	if cfg.PublicServerURL != "" {
		defaultMCPURL = strings.TrimRight(cfg.PublicServerURL, "/") + "/mcp"
	}
	mcpURL := cfg.MCPPublicURL
	if mcpURL == "" {
		mcpURL = defaultMCPURL
	}
	if strings.EqualFold(cfg.Env, "production") {
		endpoint, err := url.Parse(mcpURL)
		if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil {
			fatal("生产 MCP 公网地址必须使用可信 HTTPS")
		}
	}

	sched.SetWorkflowMCP(wfSvc, mcpURL)
	sched.SetMCPAuth(mcpAuthSvc)
	sched.SetMCP(mcpSvc)
	sched.SetFullPusher(workerSvc)

	// 生产/真实运行模式：默认不注入演示数据，只使用实际接入的工作站与业务数据
	if getenv("AIE_SEED_DEMO", "0") == "1" && cfg.Env != "production" {
		fmt.Println("调试模式: 正在注入开发演示数据...")
		seedDemoData(empSvc, wsSvc, wsNodeSvc, presence, jobSvc, feishuSvc, wfSvc)
		go func() {
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-sweepCtx.Done():
					return
				case <-t.C:
					presence.Touch("WS-DEMO-01", "0.0.1-dev", 1, 1, 32, 48, 55)
					presence.Touch("WS-DEMO-02", "0.0.1-dev", 0, 0, 71, 82, 40)
				}
			}
		}()
	}

	go func() {
		t := time.NewTicker(3 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-sweepCtx.Done():
				return
			case <-t.C:
				sched.Tick(context.Background())
				autoSvc.Tick(context.Background(), time.Now().UTC())
				if backupSvc != nil && backupSvc.Scheduler != nil {
					backupSvc.Scheduler.Tick(context.Background(), time.Now().UTC())
				}
				// 刷新基础 metrics
				nOnline := 0
				for _, v := range wsNodeSvc.List(context.Background()) {
					if v.Status == reliability.StatusOnline {
						nOnline++
					}
				}
				met.WorkstationOnline.Store(int64(nOnline))
				if n, err := jobSvc.ActiveCount(context.Background()); err == nil {
					met.JobRunning.Store(int64(n))
				}
				if list, err := sessSvc.List(context.Background()); err == nil {
					var n int64
					for _, s := range list {
						if s.Status == "READY" || s.Status == "BUSY" || s.Status == "STARTING" {
							n++
						}
					}
					met.ActiveSessions.Store(n)
				}
			}
		}
	}()

	var enrollmentIPs api.EnrollmentIPStore
	if pgSQL != nil {
		enrollmentIPs = statepg.New(pgSQL, "enrollment")
	} else if cfg.EnrollmentLAN.IsValid() {
		fatal("启用注册 IP 白名单需要 PostgreSQL")
	}
	httpHandler := api.NewRouter(api.Deps{
		Config:        cfg,
		Auth:          authSvc,
		Enrollment:    enrollSvc,
		EnrollmentIPs: enrollmentIPs,

		CA:              ca,
		Employees:       empSvc,
		Workspaces:      wsSvc,
		Workstations:    wsNodeSvc,
		Sessions:        sessSvc,
		Jobs:            jobSvc,
		TokenUsage:      tokenUsageSvc,
		Messages:        msgSvc,
		Bus:             bus,
		Audit:           auditor,
		Feishu:          feishuSvc,
		Scheduler:       sched,
		Notify:          notifySvc,
		Secrets:         vault,
		SecretMgr:       secretMgr,
		Permission:      permEng,
		PermissionStore: permStore,
		Approvals:       approvalSvc,
		Artifacts:       artSvc,
		OutputUploaded:  taskConversationSvc.RefreshOutputs,
		InputFiles:      inputFiles,
		Registry:        regSvc,
		Metrics:         met,
		WorkflowMCP:     wfSvc,
		MCPAuth:         mcpAuthSvc,
		MCP:             mcpSvc,
		Collector:       collectorSvc,
		SkillSyncer:     sched,
		Automation:      autoSvc,
		WSMembers:       wsMembers,
		WSShare:         wsShare,
		Quota:           quotaSvc,
		Backup:          backupSvc,
		Infrastructure:  infrastructureSvc,
	})
	mcpSrv := &mcpserver.Server{WF: wfSvc, MCPAuth: mcpAuthSvc, Auth: authSvc, Syncer: sched, JobNotifications: jobNotifier}
	resolveEmployee := func(ctx context.Context, id, service string) (string, []string, []string, error) {
		e, err := empSvc.Get(ctx, id)
		if err != nil || e == nil || e.Status == employee.StatusDisabled || !collectorSvc.UserActive(ctx, e.OwnerUserID) {
			return "", nil, nil, auth.ErrForbidden
		}
		bindings, err := mcpSvc.ListBindingsByEmployee(ctx, id)
		if err != nil {
			return "", nil, nil, err
		}
		for _, binding := range bindings {
			if b, ok := mcpauth.FindBuiltin(binding.MCPServerID); ok && b.Name == service && binding.Enabled {
				return e.OwnerUserID, binding.AllowedTools, binding.DeniedTools, nil
			}
		}
		if service == mcpauth.Workflow && len(bindings) == 0 {
			return e.OwnerUserID, nil, nil, nil
		}
		return "", nil, nil, auth.ErrForbidden
	}
	enabledBuiltin := func(ctx context.Context, service string) bool {
		b, ok := mcpauth.FindBuiltin(service)
		if !ok {
			return false
		}
		srv, err := mcpSvc.GetServer(ctx, b.ID)
		return err == nil && srv.Status == mcp.StatusActive
	}
	canUseMCP := func(ctx context.Context, userID, service string, export bool) bool {
		b, ok := mcpauth.FindBuiltin(service)
		return ok && mcpSvc.UserCanAccess(ctx, userID, b.ID, export)
	}
	mcpSrv.ResolveEmployee, mcpSrv.Enabled, mcpSrv.CanUse = resolveEmployee, enabledBuiltin, canUseMCP
	collectorMCP := &mcpserver.Server{MCPAuth: mcpAuthSvc, Auth: authSvc, Provider: &collector.Provider{Service: collectorSvc}, ResolveEmployee: resolveEmployee, Enabled: enabledBuiltin, CanUse: canUseMCP}
	mux := http.NewServeMux()
	mux.Handle("/", httpHandler)
	mux.Handle("/mcp", mcpSrv.Handler())
	mux.Handle("/mcp/collector", collectorMCP.Handler())
	httpSrv := &http.Server{Addr: cfg.HTTPAddr, Handler: api.SecureHTTP(mux, cfg),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 60 * time.Second, WriteTimeout: 120 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	go func() {
		fmt.Printf("HTTP 监听 %s\n", cfg.HTTPAddr)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "HTTP 错误: %v\n", err)
		}
	}()

	fmt.Printf("AI Employee Control Plane %s\n", config.Version)
	fmt.Printf("环境=%s gRPC(mTLS)=%s\n", cfg.Env, lis.Addr().String())
	if ok, _ := users.IsInitialized(context.Background()); ok {
		fmt.Println("系统认证: 已就绪 (已存在管理员)")
	} else {
		fmt.Println("系统认证: 尚未初始化，请访问 Web 完成首次部署设置 (http://localhost:8088/setup 或 POST /api/setup/init)")
	}

	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	<-ch
	_ = httpSrv.Close()
	fmt.Println("已关闭")
}

// jobTokenBridge 把 tokenusage.Summary 写入 jobs 汇总缓存。
type jobTokenBridge struct {
	jobs *job.Service
}

func (b jobTokenBridge) ApplyTokenSummary(ctx context.Context, jobID string, sum tokenusage.Summary, agent, source string) (string, error) {
	return b.jobs.ApplyTokenSummary(ctx, jobID, job.TokenSummary{
		InputTokens:           sum.InputTokens,
		OutputTokens:          sum.OutputTokens,
		CachedInputTokens:     sum.CachedInputTokens,
		CacheWriteInputTokens: sum.CacheWriteInputTokens,
		CacheReadInputTokens:  sum.CacheReadInputTokens,
		ReasoningOutputTokens: sum.ReasoningOutputTokens,
		TotalTokens:           sum.TotalTokens,
		UsageStatus:           sum.UsageStatus,
	}, agent, source)
}

func recordJobTokens(ctx context.Context, jobSvc *job.Service, usageSvc *tokenusage.Service, store quota.Store, jobID, wsID, empID string, payload map[string]string) {
	src := payload["usage_source"]
	if src == "" {
		src = payload["token_source"]
	}
	inTok, _ := strconv.ParseInt(payload["input_tokens"], 10, 64)
	outTok, _ := strconv.ParseInt(payload["output_tokens"], 10, 64)
	total, _ := strconv.ParseInt(payload["total_tokens"], 10, 64)
	if src == "" && inTok == 0 && outTok == 0 && total == 0 && payload["usage_status"] == "" {
		return
	}
	var first bool
	var userID string
	if usageSvc != nil {
		var err error
		_, first, err = usageSvc.UpsertFromEventPayload(ctx, jobID, wsID, empID, payload)
		if err != nil {
			fmt.Printf("[TokenUsage] 保存任务 %s 的用量失败: %v\n", jobID, err)
			return
		}
		if j, err := jobSvc.Get(ctx, jobID); err == nil && j != nil {
			userID = j.CreatedBy
		}
		// Only this new run is added to the monthly counter. The job summary
		// already includes earlier runs and would count them again on retries.
		if src == "estimate" {
			inTok, outTok, total = 0, 0, 0
		}
	} else {
		var err error
		userID, first, err = jobSvc.RecordTokens(ctx, jobID, inTok, outTok, payload["agent"], src)
		if err != nil {
			return
		}
	}
	if !first || store == nil {
		return
	}
	if userID == "" || userID == "feishu" || strings.HasPrefix(userID, "automation:") || strings.HasPrefix(userID, "feishu:") {
		return
	}
	delta := total
	if delta <= 0 {
		delta = inTok + outTok
	}
	if _, err := store.AddUsage(ctx, quota.TypeUser, userID, quota.PeriodMonthly, delta, 1); err != nil {
		fmt.Printf("[TokenUsage] 更新任务 %s 的用户统计失败: %v\n", jobID, err)
	}
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

// artifactJobLookup 将 job.Service 适配为 artifact.JobLookup。
type artifactJobLookup struct {
	jobs *job.Service
}

func (a artifactJobLookup) LookupJob(ctx context.Context, id string) (*artifact.JobInfo, error) {
	if a.jobs == nil {
		return nil, artifact.ErrJobRequired
	}
	j, err := a.jobs.Get(ctx, id)
	if err != nil || j == nil {
		return nil, artifact.ErrJobRequired
	}
	return &artifact.JobInfo{ID: j.ID, WorkstationID: j.WorkstationID, Status: j.Status}, nil
}
