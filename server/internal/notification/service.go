// Package notification 统一通知（飞书/Admin SSE）。
// 设计依据：设计文档 §109。
package notification

import (
	"context"
	"strings"
	"sync"

	"github.com/ai-employee-platform/server/internal/automation"
	"github.com/ai-employee-platform/server/internal/eventbus"
	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/ai-employee-platform/server/internal/job"
)

// Service 订阅 Job 终态并通知。
type Service struct {
	Feishu *feishu.Service
	Bus    *eventbus.Bus
	Jobs   *job.Service

	mu                  sync.Mutex
	chatByJob           map[string]string // job_id → feishu chat_id
	conversationManaged func(context.Context, string) bool
	conversationStatus  func(context.Context, string, string, string)
}

// SetConversationStatusUpdater 同步 Job 终态到对应的任务会话卡片。
func (s *Service) SetConversationStatusUpdater(update func(context.Context, string, string, string)) {
	s.mu.Lock()
	s.conversationStatus = update
	s.mu.Unlock()
}

// SetConversationLookup 让任务卡片作为终态回执，避免发送重复结果消息。
func (s *Service) SetConversationLookup(lookup func(context.Context, string) bool) {
	s.mu.Lock()
	s.conversationManaged = lookup
	s.mu.Unlock()
}

// New 创建。
func New(fs *feishu.Service, bus *eventbus.Bus, jobs *job.Service) *Service {
	return &Service{
		Feishu: fs, Bus: bus, Jobs: jobs,
		chatByJob: map[string]string{},
	}
}

// RememberChat 记录 Job 对应飞书会话。
func (s *Service) RememberChat(jobID, chatID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chatByJob[jobID] = chatID
}

// GetChat 获取 Job 对应的飞书会话。
func (s *Service) GetChat(jobID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chatByJob[jobID]
}

// OnJobTerminal Job 终态回调。
func (s *Service) OnJobTerminal(ctx context.Context, j *job.Job) error {
	if s != nil && j != nil && j.Status == job.StatusUnknown {
		s.mu.Lock()
		update := s.conversationStatus
		s.mu.Unlock()
		if update != nil {
			update(ctx, j.ID, j.Status, "")
		}
		return nil
	}
	return s.DispatchTerminal(ctx, j, nil)
}

// DispatchTerminal 保留状态广播和日历推进，同一会话只发送一张结果卡片。
func (s *Service) DispatchTerminal(ctx context.Context, j *job.Job, auto *automation.Service) error {
	if j == nil {
		return nil
	}
	if s == nil {
		if auto != nil {
			auto.OnJobTerminal(ctx, j)
		}
		return nil
	}
	if !j.Terminal() {
		return nil
	}
	s.mu.Lock()
	chat := s.chatByJob[j.ID]
	s.mu.Unlock()
	if chat == "" && s.Feishu != nil && j.EmployeeID != "" {
		chat = s.Feishu.ResolveTargetChat(j.EmployeeID)
	}
	summary := notifySummary(j.Status, j.Result, s.latestError(ctx, j))
	s.mu.Lock()
	statusUpdater := s.conversationStatus
	s.mu.Unlock()
	if statusUpdater != nil {
		statusUpdater(ctx, j.ID, j.Status, j.Result)
	}
	if s.Bus != nil {
		s.Bus.Publish(ctx, eventbus.TypeJobStatus, map[string]string{
			"job_id": j.ID, "status": j.Status,
		})
	}
	s.mu.Lock()
	managed := s.conversationManaged
	s.mu.Unlock()
	if auto != nil {
		if delivered := auto.NotifyTerminal(ctx, j, summary); delivered != "" && delivered == chat {
			return nil
		}
	}
	if managed != nil && managed(ctx, j.ID) {
		return nil
	}
	if s.Feishu != nil {
		return s.Feishu.NotifyTask(ctx, chat, feishu.TaskNotice{
			JobID: j.ID, Status: j.Status, Summary: summary, EmployeeID: j.EmployeeID, Recovered: j.Recovered,
			StartedAt: j.StartedAt, CompletedAt: j.CompletedAt,
		})
	}
	return nil
}

// latestError 取终态时间线上最近一条 error。失败通知不能只看 reply。
func (s *Service) latestError(ctx context.Context, j *job.Job) string {
	if j == nil || (j.Status != job.StatusFailed && j.Status != job.StatusTimeout) || s.Jobs == nil {
		return ""
	}
	events, err := s.Jobs.ListEvents(ctx, j.ID)
	if err != nil {
		return ""
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i] == nil || events[i].Payload == nil {
			continue
		}
		if msg := strings.TrimSpace(events[i].Payload["error"]); msg != "" {
			return msg
		}
		if msg := strings.TrimSpace(events[i].Payload["reason"]); msg != "" {
			return msg
		}
	}
	return ""
}

// notifySummary 成功只用回复；失败时无论回复是否为空，都带上 error。
func notifySummary(status, reply, errMsg string) string {
	reply = strings.TrimSpace(reply)
	errMsg = strings.TrimSpace(errMsg)
	if status != job.StatusFailed && status != job.StatusTimeout {
		if reply == "" {
			return "status=" + status
		}
		return reply
	}
	switch {
	case errMsg == "" && reply == "":
		return "status=" + status
	case errMsg == "":
		return reply
	case reply == "" || reply == errMsg:
		return errMsg
	default:
		return reply + "\n\n" + errMsg
	}
}
