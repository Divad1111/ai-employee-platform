package automation

import (
	"context"

	"github.com/ai-employee-platform/server/internal/feishu"
)

// Auditor 审计接口（与 job 包约定一致）。
type Auditor interface {
	Log(ctx context.Context, actorType, actorID, action, result, ip string, meta map[string]string)
}

// FeishuNotifier 飞书发送能力。
type FeishuNotifier interface {
	NotifyTask(ctx context.Context, chatID string, notice feishu.TaskNotice) error
	ResolveTargetChat(employeeID string) string
}

// ChatBinder 绑定 Job → 飞书 chat（复用 notification.RememberChat）。
type ChatBinder interface {
	RememberChat(jobID, chatID string)
}

// notifyEvent 独立记录审计，仅在卡片成功送达时返回目标会话。
func (s *Service) notifyEvent(ctx context.Context, action, result, actorID, ip, chatID string, meta map[string]string, notice feishu.TaskNotice) string {
	if s.Audit != nil {
		s.Audit.Log(ctx, "SYSTEM", actorID, action, result, ip, meta)
	}
	if chatID == "" || s.Feishu == nil || s.Feishu.NotifyTask(ctx, chatID, notice) != nil {
		return ""
	}
	return chatID
}
