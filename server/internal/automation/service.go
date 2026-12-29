package automation

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/ai-employee-platform/server/internal/idgen"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/quota"
	"github.com/ai-employee-platform/server/internal/secret"
)

// JobCreator 创建 Job。
type JobCreator interface {
	Create(ctx context.Context, in job.CreateInput, actorID, ip string) (*job.Job, bool, error)
	Get(ctx context.Context, id string) (*job.Job, error)
}

// JobScheduler 立刻尝试派发。
type JobScheduler interface {
	ScheduleJob(ctx context.Context, jobID string) (*job.Job, error)
}

// UserRoles 查询自动化创建人的角色。
type UserRoles func(ctx context.Context, userID string) []string

// Service 自动化编排。
type Service struct {
	Store     Store
	Jobs      JobCreator
	Scheduler JobScheduler
	Vault     secret.Store
	Audit     Auditor
	Feishu    FeishuNotifier
	Notify    ChatBinder
	Quota     *quota.Service
	Roles     UserRoles

	ClaimReplay func(context.Context, string, time.Duration) (bool, error)
	replayMu    sync.Mutex
	replays     map[string]time.Time
	limiter     *webhookLimiter
}

// New 创建服务。
func New(store Store, jobs JobCreator, sched JobScheduler, vault secret.Store, audit Auditor) *Service {
	return &Service{
		Store: store, Jobs: jobs, Scheduler: sched, Vault: vault, Audit: audit,
		limiter: newWebhookLimiter(),
	}
}

// SetNotify 注入飞书与 chat 绑定。
func (s *Service) SetNotify(fs FeishuNotifier, chat ChatBinder) {
	s.Feishu = fs
	s.Notify = chat
}

// List 列出规则。
func (s *Service) List(ctx context.Context, triggerType string) ([]*Automation, error) {
	return s.Store.List(ctx, triggerType)
}

// Get 获取规则。
func (s *Service) Get(ctx context.Context, id string) (*Automation, error) {
	return s.Store.Get(ctx, id)
}

// Create 创建规则；webhook 类型自动生成 path_token 与密钥。
// 返回 webhookSecrets 仅创建时可见（hmac_secret / bearer_token）。
func (s *Service) Create(ctx context.Context, in CreateInput, actorID string) (*Automation, map[string]string, error) {
	if err := job.ValidateTimeoutSec(in.TimeoutSec); err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if in.Name == "" || in.TriggerType == "" {
		return nil, nil, ErrInvalidInput
	}
	switch in.TriggerType {
	case TriggerCron, TriggerCalendar, TriggerWebhook:
	default:
		return nil, nil, fmt.Errorf("%w: 未知 trigger_type", ErrInvalidInput)
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	tz := in.Timezone
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	now := time.Now().UTC()
	a := &Automation{
		ID:           idgen.New("AUTO"),
		Name:         in.Name,
		TriggerType:  in.TriggerType,
		Enabled:      enabled,
		EmployeeID:   in.EmployeeID,
		Prompt:       in.Prompt,
		Timezone:     tz,
		NotifyChatID: in.NotifyChatID,
		TimeoutSec:   in.TimeoutSec,
		CreatedBy:    actorID,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	secretsOut := map[string]string{}
	cfgRaw := in.TriggerConfig
	if cfgRaw == nil {
		cfgRaw = json.RawMessage(`{}`)
	}

	switch in.TriggerType {
	case TriggerCron:
		if in.EmployeeID == "" || in.Prompt == "" {
			return nil, nil, fmt.Errorf("%w: cron 需要 employee_id 与 prompt", ErrInvalidInput)
		}
		cfg, err := ParseCronConfig(cfgRaw)
		if err != nil {
			return nil, nil, err
		}
		b, _ := json.Marshal(cfg)
		a.TriggerConfig = b
	case TriggerCalendar:
		a.TriggerConfig = json.RawMessage(`{}`)
	case TriggerWebhook:
		if in.EmployeeID == "" || in.Prompt == "" {
			return nil, nil, fmt.Errorf("%w: webhook 需要 employee_id 与 prompt", ErrInvalidInput)
		}
		if _, err := renderWebhookPrompt(in.Prompt, nil, nil); err != nil {
			return nil, nil, err
		}
		var cfg WebhookConfig
		if json.Unmarshal(cfgRaw, &cfg) != nil {
			return nil, nil, ErrInvalidInput
		}
		if err := cfg.Security.normalize(); err != nil {
			return nil, nil, err
		}
		if cfg.PathToken == "" {
			cfg.PathToken = randomToken(16)
		}
		if len(cfg.AuthModes) == 0 {
			cfg.AuthModes = []string{"hmac", "bearer"}
		}
		if cfg.RateLimitPerMin <= 0 {
			cfg.RateLimitPerMin = 60
		}
		if s.Vault == nil {
			return nil, nil, fmt.Errorf("%w: secret vault 未配置", ErrInvalidInput)
		}
		if hasAuthMode(cfg.AuthModes, "hmac") {
			sec := randomToken(32)
			ref, err := s.Vault.Put("automation.hmac."+a.ID, sec)
			if err != nil {
				return nil, nil, err
			}
			cfg.SecretRef = ref.ID
			secretsOut["hmac_secret"] = sec
		}
		if hasAuthMode(cfg.AuthModes, "bearer") {
			tok := randomToken(32)
			ref, err := s.Vault.Put("automation.bearer."+a.ID, tok)
			if err != nil {
				return nil, nil, err
			}
			cfg.BearerRef = ref.ID
			secretsOut["bearer_token"] = tok
		}
		b, _ := json.Marshal(cfg)
		a.TriggerConfig = b
	}

	if err := s.Store.Save(ctx, a); err != nil {
		return nil, nil, err
	}
	if s.Audit != nil {
		s.Audit.Log(ctx, "USER", actorID, "automation.create", "success", "", map[string]string{
			"id": a.ID, "trigger_type": a.TriggerType, "target_type": "automation", "target_id": a.ID,
		})
	}
	return a, secretsOut, nil
}

// Update 更新规则。
func (s *Service) Update(ctx context.Context, id string, in UpdateInput, actorID string) (*Automation, error) {
	a, err := s.Store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.TimeoutSec != nil {
		if err := job.ValidateTimeoutSec(*in.TimeoutSec); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
		a.TimeoutSec = *in.TimeoutSec
	}
	if in.Name != nil {
		a.Name = *in.Name
	}
	if in.Enabled != nil {
		a.Enabled = *in.Enabled
	}
	if in.EmployeeID != nil {
		a.EmployeeID = *in.EmployeeID
	}
	if in.Prompt != nil {
		if a.TriggerType == TriggerWebhook {
			if _, err := renderWebhookPrompt(*in.Prompt, nil, nil); err != nil {
				return nil, err
			}
		}
		a.Prompt = *in.Prompt
	}
	if in.Timezone != nil {
		a.Timezone = *in.Timezone
	}
	if in.NotifyChatID != nil {
		a.NotifyChatID = *in.NotifyChatID
	}
	if a.TriggerType == TriggerCron && (strings.TrimSpace(a.Name) == "" || strings.TrimSpace(a.EmployeeID) == "" || strings.TrimSpace(a.Prompt) == "") {
		return nil, fmt.Errorf("%w: 请填写名称、数字员工和任务内容", ErrInvalidInput)
	}
	if in.TriggerConfig != nil {
		switch a.TriggerType {
		case TriggerCron:
			cfg, err := ParseCronConfig(*in.TriggerConfig)
			if err != nil {
				return nil, err
			}
			b, _ := json.Marshal(cfg)
			a.TriggerConfig = b
		case TriggerWebhook:
			var old, neu WebhookConfig
			if json.Unmarshal(a.TriggerConfig, &old) != nil {
				return nil, ErrInvalidInput
			}
			neu = old
			var patch struct {
				Security *WebhookSecurity `json:"security"`
			}
			if json.Unmarshal(*in.TriggerConfig, &patch) != nil {
				return nil, ErrInvalidInput
			}
			if patch.Security != nil {
				neu.Security = WebhookSecurity{}
			}
			if json.Unmarshal(*in.TriggerConfig, &neu) != nil {
				return nil, ErrInvalidInput
			}
			neu.PathToken, neu.SecretRef, neu.BearerRef = old.PathToken, old.SecretRef, old.BearerRef
			if len(neu.AuthModes) == 0 {
				neu.AuthModes = old.AuthModes
			}
			if neu.RateLimitPerMin <= 0 {
				neu.RateLimitPerMin = old.RateLimitPerMin
			}
			if err := neu.Security.normalize(); err != nil {
				return nil, err
			}
			b, _ := json.Marshal(neu)
			a.TriggerConfig = b
		default:
			a.TriggerConfig = *in.TriggerConfig
		}
	}
	a.UpdatedAt = time.Now().UTC()
	if err := s.Store.Save(ctx, a); err != nil {
		return nil, err
	}
	if s.Audit != nil {
		meta := map[string]string{
			"id": a.ID, "target_type": "automation", "target_id": a.ID,
		}
		if a.TriggerType == TriggerWebhook && in.TriggerConfig != nil {
			var cfg WebhookConfig
			if json.Unmarshal(a.TriggerConfig, &cfg) == nil {
				meta["execution"], meta["on_risk"] = cfg.Security.Execution, cfg.Security.OnRisk
				meta["fields"] = strconv.Itoa(len(cfg.Security.Fields))
				meta["max_kb"], meta["max_chars"] = strconv.Itoa(cfg.Security.MaxKB), strconv.Itoa(cfg.Security.MaxChars)
			}
		}
		s.Audit.Log(ctx, "USER", actorID, "automation.update", "success", "", meta)
	}
	return a, nil
}

// Delete 删除规则。
func (s *Service) Delete(ctx context.Context, id, actorID string) error {
	if err := s.Store.Delete(ctx, id); err != nil {
		return err
	}
	if s.Audit != nil {
		s.Audit.Log(ctx, "USER", actorID, "automation.delete", "success", "", map[string]string{
			"id": id, "target_type": "automation", "target_id": id,
		})
	}
	return nil
}

// normalizeRunClock 校验 HH:MM。空串表示不限制时刻。
func normalizeRunClock(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	h, m, ok := parseRunClock(raw)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%02d:%02d", h, m)
}

func parseRunClock(raw string) (hour, minute int, ok bool) {
	parts := strings.Split(raw, ":")
	if len(parts) != 2 {
		return 0, 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, false
	}
	return h, m, true
}

// calendarClockDue 空时刻立即到期；有时刻则当地时间到达后才启动当天链。
func calendarClockDue(clock string, local time.Time) bool {
	clock = strings.TrimSpace(clock)
	if clock == "" {
		return true
	}
	h, m, ok := parseRunClock(clock)
	if !ok {
		return true
	}
	slot := time.Date(local.Year(), local.Month(), local.Day(), h, m, 0, 0, local.Location())
	return !local.Before(slot)
}

// ReplaceCalendarItems 覆盖某日条目（seq 从 1 重排）。
func (s *Service) ReplaceCalendarItems(ctx context.Context, automationID, runDate string, drafts []CalendarItemInput, actorID string) ([]*CalendarItem, error) {
	a, err := s.Store.Get(ctx, automationID)
	if err != nil {
		return nil, err
	}
	if a.TriggerType != TriggerCalendar {
		return nil, fmt.Errorf("%w: 非日历规则", ErrInvalidInput)
	}
	if _, err := time.Parse("2006-01-02", runDate); err != nil {
		return nil, fmt.Errorf("%w: run_date", ErrInvalidInput)
	}
	now := time.Now().UTC()
	items := make([]*CalendarItem, 0, len(drafts))
	for i, d := range drafts {
		if d.EmployeeID == "" || d.Prompt == "" {
			return nil, fmt.Errorf("%w: 日历条目需要 employee_id 与 prompt", ErrInvalidInput)
		}
		en := true
		if d.Enabled != nil {
			en = *d.Enabled
		}
		clock := normalizeRunClock(d.RunClock)
		if strings.TrimSpace(d.RunClock) != "" && clock == "" {
			return nil, fmt.Errorf("%w: 执行时间须为 HH:MM", ErrInvalidInput)
		}
		items = append(items, &CalendarItem{
			ID:           idgen.New("ACI"),
			AutomationID: automationID,
			RunDate:      runDate,
			Seq:          i + 1,
			EmployeeID:   d.EmployeeID,
			Prompt:       d.Prompt,
			Enabled:      en,
			RunClock:     clock,
			CreatedAt:    now,
			UpdatedAt:    now,
		})
	}
	if err := s.Store.ReplaceCalendarItems(ctx, automationID, runDate, items); err != nil {
		return nil, err
	}
	if s.Audit != nil {
		s.Audit.Log(ctx, "USER", actorID, "automation.calendar_replace", "success", "", map[string]string{
			"id": automationID, "run_date": runDate, "count": fmt.Sprintf("%d", len(items)),
		})
	}
	return items, nil
}

// ListCalendarItems 列某日条目。
func (s *Service) ListCalendarItems(ctx context.Context, automationID, runDate string) ([]*CalendarItem, error) {
	return s.Store.ListCalendarItems(ctx, automationID, runDate)
}

// ListRuns 列出执行记录。
func (s *Service) ListRuns(ctx context.Context, automationID string, limit int) ([]*Run, error) {
	if limit <= 0 {
		limit = 50
	}
	return s.Store.ListRuns(ctx, automationID, limit)
}

// RotateWebhookSecrets 轮换 HMAC / Bearer，明文只返回一次。
func (s *Service) RotateWebhookSecrets(ctx context.Context, id, actorID string) (map[string]string, error) {
	a, err := s.Store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if a.TriggerType != TriggerWebhook {
		return nil, fmt.Errorf("%w: 非 webhook 规则", ErrInvalidInput)
	}
	var cfg WebhookConfig
	_ = json.Unmarshal(a.TriggerConfig, &cfg)
	out := map[string]string{}
	if s.Vault == nil {
		return nil, fmt.Errorf("%w: vault 未配置", ErrInvalidInput)
	}
	if hasAuthMode(cfg.AuthModes, "hmac") || cfg.SecretRef != "" {
		sec := randomToken(32)
		ref, err := s.Vault.Put("automation.hmac."+a.ID, sec)
		if err != nil {
			return nil, err
		}
		cfg.SecretRef = ref.ID
		out["hmac_secret"] = sec
		if !hasAuthMode(cfg.AuthModes, "hmac") {
			cfg.AuthModes = append(cfg.AuthModes, "hmac")
		}
	}
	if hasAuthMode(cfg.AuthModes, "bearer") || cfg.BearerRef != "" {
		tok := randomToken(32)
		ref, err := s.Vault.Put("automation.bearer."+a.ID, tok)
		if err != nil {
			return nil, err
		}
		cfg.BearerRef = ref.ID
		out["bearer_token"] = tok
		if !hasAuthMode(cfg.AuthModes, "bearer") {
			cfg.AuthModes = append(cfg.AuthModes, "bearer")
		}
	}
	b, _ := json.Marshal(cfg)
	a.TriggerConfig = b
	a.UpdatedAt = time.Now().UTC()
	if err := s.Store.Save(ctx, a); err != nil {
		return nil, err
	}
	if s.Audit != nil {
		s.Audit.Log(ctx, "USER", actorID, "automation.rotate_secrets", "success", "", map[string]string{
			"id": a.ID, "target_type": "automation", "target_id": a.ID,
		})
	}
	return out, nil
}

// resolveNotifyChat 优先使用规则配置的 Chat ID，若未填则智能兜底使用该数字员工绑定的飞书 OpenID 或默认群聊。
func (s *Service) resolveNotifyChat(employeeID, chatID string) string {
	chatID = strings.TrimSpace(chatID)
	if chatID != "" {
		return chatID
	}
	if s.Feishu != nil {
		return s.Feishu.ResolveTargetChat(employeeID)
	}
	return ""
}

// Fire 统一触发路径：通知 → 建 Job → 绑 chat → 调度。
func (s *Service) Fire(ctx context.Context, req FireRequest, actorID, ip string) (*Run, *job.Job, error) {
	a := req.Automation
	if a == nil {
		return nil, nil, ErrInvalidInput
	}
	idem := req.IdempotencyKey
	if idem == "" {
		idem = "auto:" + idgen.Raw()
	}
	if existing, err := s.Store.GetRunByIdempotency(ctx, idem); req.reviewed == nil && err == nil && existing != nil {
		var j *job.Job
		if existing.JobID != "" && s.Jobs != nil {
			j, _ = s.Jobs.Get(ctx, existing.JobID)
		}
		return existing, j, nil
	}

	empID, prompt := a.EmployeeID, a.Prompt
	if req.Delivery != nil {
		prompt = req.Delivery.RenderedPrompt
	}
	calID := ""
	if req.CalendarItem != nil {
		empID = req.CalendarItem.EmployeeID
		prompt = req.CalendarItem.Prompt
		calID = req.CalendarItem.ID
	}
	if empID == "" || prompt == "" {
		return nil, nil, fmt.Errorf("%w: 缺少 employee/prompt", ErrInvalidInput)
	}

	now := time.Now().UTC()
	run := &Run{
		ID:             idgen.New("ARUN"),
		AutomationID:   a.ID,
		CalendarItemID: calID,
		Status:         RunTriggered,
		TriggerSource:  req.TriggerSource,
		IdempotencyKey: idem,
		CreatedAt:      now,
	}
	if req.Delivery != nil {
		if req.reviewed != nil {
			run = req.reviewed
		} else {
			req.Delivery.RuleStamp = webhookStamp(a)
			switch req.Delivery.Check.Decision {
			case "review":
				run.Status = RunPendingReview
			case "block":
				run.Status = RunSecurityBlocked
				run.FinishedAt = &now
			case "allow":
			default:
				return nil, nil, ErrInvalidInput
			}
		}
		b, _ := json.Marshal(req.Delivery)
		run.Payload = b
	}
	if err := s.Store.SaveRun(ctx, run); err != nil {
		return nil, nil, err
	}
	if req.Delivery != nil {
		s.auditDelivery(ctx, run, req.Delivery, actorID, ip)
		if run.Status == RunPendingReview || run.Status == RunSecurityBlocked {
			return run, nil, nil
		}
	}

	notifyChat := s.resolveNotifyChat(empID, a.NotifyChatID)
	meta := map[string]string{
		"automation_id": a.ID, "run_id": run.ID, "source": req.TriggerSource,
		"target_type": "automation", "target_id": a.ID,
	}
	notice := feishu.TaskNotice{Rule: a.Name, Source: req.TriggerSource, EmployeeID: empID, Status: "TRIGGERED"}
	s.notifyEvent(ctx, "automation.trigger", "success", actorID, ip, notifyChat, meta, notice)

	if s.Jobs == nil {
		run.Status = RunFailed
		run.Error = "job service 未配置"
		fin := time.Now().UTC()
		run.FinishedAt = &fin
		_ = s.Store.SaveRun(ctx, run)
		return run, nil, errors.New(run.Error)
	}

	createdBy := strings.TrimSpace(a.CreatedBy)
	if createdBy == "" {
		createdBy = strings.TrimSpace(actorID)
	}
	if s.Quota != nil && createdBy != "" && createdBy != "SYSTEM" && !strings.HasPrefix(createdBy, "webhook") {
		var roles []string
		if s.Roles != nil {
			roles = s.Roles(ctx, createdBy)
		}
		if err := s.Quota.CheckUser(ctx, createdBy, roles, 1, 1); err != nil {
			run.Status = RunFailed
			if errors.Is(err, quota.ErrExceeded) {
				run.Error = "本月 Token 配额已用尽，无法创建新任务"
			} else {
				run.Error = err.Error()
			}
			fin := time.Now().UTC()
			run.FinishedAt = &fin
			_ = s.Store.SaveRun(ctx, run)
			notice.Status, notice.Summary = "CREATE_FAILED", run.Error
			s.notifyEvent(ctx, "automation.job_created", "failed", createdBy, ip, notifyChat, meta, notice)
			return run, nil, errors.New(run.Error)
		}
	}

	jobSource := req.TriggerSource
	if req.TriggerSource == SourceManual {
		jobSource = job.SourceCron
	} else if req.TriggerSource == SourceWebhookTest {
		jobSource = job.SourceWebhook
	}
	if req.reviewed != nil && req.Delivery.Check.Execution == "review" {
		jobSource = job.SourceWebhookReviewed
	}
	if jobSource == "" && a != nil {
		jobSource = a.TriggerType
	}
	if jobSource == "" {
		jobSource = job.SourceWebhook
	}

	j, _, err := s.Jobs.Create(ctx, job.CreateInput{
		EmployeeID:     empID,
		TimeoutSec:     a.TimeoutSec,
		Prompt:         prompt,
		IdempotencyKey: idem,
		CreatedBy:      createdBy,
		Source:         jobSource,
	}, createdBy, ip)
	if err != nil {
		run.Status = RunFailed
		run.Error = err.Error()
		fin := time.Now().UTC()
		run.FinishedAt = &fin
		_ = s.Store.SaveRun(ctx, run)
		notice.Status, notice.Summary = "CREATE_FAILED", run.Error
		s.notifyEvent(ctx, "automation.job_created", "failed", actorID, ip, notifyChat, meta, notice)
		return run, nil, err
	}

	run.JobID = j.ID
	run.Status = RunJobCreated
	_ = s.Store.SaveRun(ctx, run)

	if s.Notify != nil && notifyChat != "" {
		s.Notify.RememberChat(j.ID, notifyChat)
	}
	meta["job_id"] = j.ID
	meta["employee_id"] = empID
	notice.Status, notice.JobID = "CREATED", j.ID
	s.notifyEvent(ctx, "automation.job_created", "success", actorID, ip, notifyChat, meta, notice)

	// A manual run must not consume this minute's scheduled occurrence.
	if req.TriggerSource == TriggerWebhook {
		// Never overwrite a concurrent security edit or re-enable a disabled hook.
		_ = s.Store.MarkWebhookFired(ctx, a.ID, time.Now().UTC())
	} else if req.TriggerSource != SourceManual && req.TriggerSource != SourceWebhookTest {
		t := time.Now().UTC()
		a.LastFiredAt = &t
		a.UpdatedAt = t
		_ = s.Store.Save(ctx, a)
	}

	if s.Scheduler != nil {
		scheduled, err := s.Scheduler.ScheduleJob(ctx, j.ID)
		if req.TriggerSource == SourceManual && err != nil && scheduled != nil && scheduled.Status == job.StatusFailed {
			return run, scheduled, err
		}
	}
	return run, j, nil
}

// Tick 扫描 cron due 与日历当日首条。
func (s *Service) Tick(ctx context.Context, now time.Time) {
	s.tickCron(ctx, now)
	s.tickCalendar(ctx, now)
}

func (s *Service) tickCron(ctx context.Context, now time.Time) {
	list, err := s.Store.List(ctx, TriggerCron)
	if err != nil {
		return
	}
	for _, a := range list {
		if !a.Enabled {
			continue
		}
		cfg, err := ParseCronConfig(a.TriggerConfig)
		if err != nil {
			continue
		}
		loc := loadLocation(a.Timezone)
		due, err := cronDue(cfg.Expr, loc, a.LastFiredAt, now)
		if err != nil || !due {
			continue
		}
		idem := fmt.Sprintf("cron:%s:%s", a.ID, now.In(loc).Format("200601021504"))
		_, _, _ = s.Fire(ctx, FireRequest{
			Automation: a, TriggerSource: "cron", IdempotencyKey: idem,
		}, "system", "")
	}
}

func (s *Service) tickCalendar(ctx context.Context, now time.Time) {
	list, err := s.Store.List(ctx, TriggerCalendar)
	if err != nil {
		return
	}
	for _, a := range list {
		if !a.Enabled {
			continue
		}
		loc := loadLocation(a.Timezone)
		runDate := now.In(loc).Format("2006-01-02")
		items, err := s.Store.ListCalendarItems(ctx, a.ID, runDate)
		if err != nil || len(items) == 0 {
			continue
		}
		var first *CalendarItem
		for _, it := range items {
			if it.Enabled {
				first = it
				break
			}
		}
		if first == nil {
			continue
		}
		if !calendarClockDue(first.RunClock, now.In(loc)) {
			continue
		}
		has, _ := s.Store.HasActiveOrSuccessForItem(ctx, first.ID)
		if has {
			continue
		}
		idem := fmt.Sprintf("cal:%s:%s:%d", a.ID, runDate, first.Seq)
		_, _, _ = s.Fire(ctx, FireRequest{
			Automation: a, CalendarItem: first, TriggerSource: "calendar", IdempotencyKey: idem,
		}, "system", "")
	}
}

// OnJobTerminal Job 终态：更新 run、通知、推进日历链。
func (s *Service) OnJobTerminal(ctx context.Context, j *job.Job) {
	if j != nil {
		s.NotifyTerminal(ctx, j, j.Result)
	}
}

// NotifyTerminal 处理自动化终态，返回成功收到结果卡片的会话，供通用通知去重。
func (s *Service) NotifyTerminal(ctx context.Context, j *job.Job, summary string) string {
	run, err := s.Store.GetRunByJobID(ctx, j.ID)
	if err != nil || run == nil {
		return ""
	}
	a, _ := s.Store.Get(ctx, run.AutomationID)
	name := run.AutomationID
	chat := ""
	if a != nil {
		name = a.Name
		chat = s.resolveNotifyChat(j.EmployeeID, a.NotifyChatID)
	} else {
		chat = s.resolveNotifyChat(j.EmployeeID, "")
	}

	fin := j.CompletedAt
	if fin.IsZero() {
		fin = time.Now().UTC()
	}
	run.FinishedAt = &fin
	notice := feishu.TaskNotice{Recovered: j.Recovered,
		Rule: name, Source: run.TriggerSource, JobID: j.ID, Status: j.Status, Summary: summary,
		EmployeeID: j.EmployeeID, StartedAt: j.StartedAt, CompletedAt: j.CompletedAt,
	}
	var delivered string
	action := "automation.job_success"
	result := "success"

	switch j.Status {
	case job.StatusSuccess:
		run.Status = RunSuccess
		_ = s.Store.SaveRun(ctx, run)
		delivered = s.notifyEvent(ctx, action, result, "system", "", chat, map[string]string{
			"automation_id": run.AutomationID, "run_id": run.ID, "job_id": j.ID,
		}, notice)
		// 日历链：推进下一条
		if a != nil && a.TriggerType == TriggerCalendar && run.CalendarItemID != "" {
			item, err := s.Store.GetCalendarItem(ctx, run.CalendarItemID)
			if err == nil && item != nil {
				next, _ := s.Store.NextCalendarItem(ctx, a.ID, item.RunDate, item.Seq)
				if next != nil {
					idem := fmt.Sprintf("cal:%s:%s:%d", a.ID, item.RunDate, next.Seq)
					_, _, _ = s.Fire(ctx, FireRequest{
						Automation: a, CalendarItem: next, TriggerSource: "calendar_chain", IdempotencyKey: idem,
					}, "system", "")
				}
			}
		}
	case job.StatusFailed, job.StatusCancelled, job.StatusTimeout, job.StatusBlocked:
		run.Status = RunFailed
		run.Error = j.Status + ": " + j.Result
		if j.Status == job.StatusBlocked {
			run.Status = RunBlocked
		}
		if j.Status == job.StatusTimeout {
			run.Status = RunTimeout
			run.Error = summary
		}
		_ = s.Store.SaveRun(ctx, run)
		if a != nil && a.TriggerType == TriggerCalendar {
			notice.ChainStopped = true
		}
		action = "automation.job_failed"
		result = "failed"
		delivered = s.notifyEvent(ctx, action, result, "system", "", chat, map[string]string{
			"automation_id": run.AutomationID, "run_id": run.ID, "job_id": j.ID, "status": j.Status,
		}, notice)
	}
	return delivered
}

// HandleWebhook 处理入站 Webhook。
func (s *Service) HandleWebhook(ctx context.Context, pathToken string, r *http.Request, body []byte) (*Run, *job.Job, error) {
	a, err := s.Store.GetByWebhookPathToken(ctx, pathToken)
	if err != nil {
		return nil, nil, ErrNotFound
	}
	if !a.Enabled {
		return nil, nil, ErrForbiddenWebhook
	}
	var cfg WebhookConfig
	if json.Unmarshal(a.TriggerConfig, &cfg) != nil {
		return nil, nil, ErrForbiddenWebhook
	}

	ip := clientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !ipAllowed(ip, cfg.IPAllowlist) {
		s.auditWebhookDenied(ctx, a.ID, ip, "ip")
		return nil, nil, ErrForbiddenWebhook
	}
	if !s.limiter.allow(cfg.PathToken, cfg.RateLimitPerMin, time.Now().UTC()) {
		s.auditWebhookDenied(ctx, a.ID, ip, "rate")
		return nil, nil, ErrRateLimited
	}

	needHMAC := hasAuthMode(cfg.AuthModes, "hmac")
	needBearer := hasAuthMode(cfg.AuthModes, "bearer")
	if !needHMAC && !needBearer {
		needHMAC = true
	}

	authOK := false
	replayIdentity := ""
	replayTTL := 24 * time.Hour
	if needHMAC {
		sec := ""
		if cfg.SecretRef != "" && s.Vault != nil {
			sec, _ = s.Vault.Get(cfg.SecretRef)
		}
		ts := r.Header.Get("X-AIE-Timestamp")
		sig := r.Header.Get("X-AIE-Signature")
		if err := verifyHMAC(sec, ts, sig, string(body), time.Now().UTC(), 5*time.Minute); err == nil {
			authOK = true
			replayIdentity = "hmac:" + ts + ":" + strings.ToLower(strings.TrimSpace(sig))
			replayTTL = 11 * time.Minute
		}
	}
	if needBearer && !authOK {
		tok := ""
		if cfg.BearerRef != "" && s.Vault != nil {
			tok, _ = s.Vault.Get(cfg.BearerRef)
		}
		if err := verifyBearer(tok, r.Header.Get("Authorization")); err == nil {
			authOK = true
		}
	}
	// 若同时配置两种：要求至少一种通过；若只配一种则必须该种通过
	if needHMAC && needBearer {
		// 至少一种
		if !authOK {
			s.auditWebhookDenied(ctx, a.ID, ip, "auth")
			return nil, nil, ErrForbiddenWebhook
		}
	} else if !authOK {
		s.auditWebhookDenied(ctx, a.ID, ip, "auth")
		return nil, nil, ErrForbiddenWebhook
	}

	if replayIdentity == "" {
		key := strings.TrimSpace(r.Header.Get("X-Idempotency-Key"))
		if key == "" || len(key) > 256 {
			s.auditWebhookDenied(ctx, a.ID, ip, "idempotency")
			return nil, nil, ErrForbiddenWebhook
		}
		replayIdentity = "bearer:" + key
	}
	delivery, err := RenderWebhook(a.Prompt, body, ip, time.Now(), false, cfg.Security)
	if err != nil {
		s.invalidWebhook(ctx, a, "webhook", ip, TriggerWebhook, err)
		return nil, nil, err
	}
	digest := sha256.Sum256([]byte(a.ID + ":" + replayIdentity))
	idem := fmt.Sprintf("wh:%x", digest)
	claimed, err := s.claimWebhook(ctx, idem, replayTTL)
	if err != nil {
		return nil, nil, err
	}
	if !claimed {
		s.auditWebhookDenied(ctx, a.ID, ip, "replay")
		return nil, nil, ErrWebhookReplay
	}
	return s.Fire(ctx, FireRequest{
		Automation: a, TriggerSource: "webhook", IdempotencyKey: idem,
		Delivery: delivery,
	}, "webhook", ip)
}

func (s *Service) auditWebhookDenied(ctx context.Context, autoID, ip, reason string) {
	if s.Audit == nil {
		return
	}
	s.Audit.Log(ctx, "SYSTEM", "webhook", "automation.webhook_denied", "failed", ip, map[string]string{
		"automation_id": autoID, "reason": reason,
	})
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return idgen.Raw()
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
