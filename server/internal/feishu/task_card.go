package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// TaskNotice 保留通知各字段的原始含义，避免从展示文案反推任务状态。
type TaskNotice struct {
	Rule, Source, JobID, Status, Summary string
	EmployeeID, EmployeeName             string
	StartedAt, CompletedAt               time.Time
	Deliveries                           string
	ChainStopped                         bool
	Recovered                            bool
}

// FormatEmployee 统一卡片中的执行员工展示，兼容仅保存了姓名或 ID 的历史任务。
func FormatEmployee(name, id string) string {
	name, id = strings.TrimSpace(name), strings.TrimSpace(id)
	switch {
	case id == "":
		return name
	case name == "" || strings.EqualFold(name, id):
		return id
	default:
		return name + "(" + id + ")"
	}
}

func (s *Service) NotifyTask(ctx context.Context, chatID string, notice TaskNotice) error {
	if s == nil || s.Sender == nil || chatID == "" {
		return nil
	}
	if notice.EmployeeID != "" && notice.EmployeeName == "" {
		notice.EmployeeName = s.getEmployeeDisplayName(ctx, notice.EmployeeID)
	}
	if notice.JobID != "" && s.DeliveryLinks != nil && (notice.Status == "SUCCESS" || notice.Status == "FAILED" || notice.Status == "TIMEOUT" || notice.Status == "BLOCKED") {
		notice.Deliveries = s.DeliveryLinks(ctx, notice.JobID)
	}
	return s.Sender.Send(ctx, Reply{ChatID: chatID, Content: notice.Card().MustJSON()})
}

func BuildJobResultCard(jobID, status, summary string) *Card {
	return TaskNotice{JobID: jobID, Status: status, Summary: summary}.Card()
}

func BuildTaskCreatedCard(jobID, employeeID, employeeName, instructionPreview, identityNote string) *Card {
	return TaskNotice{
		JobID: jobID, Status: "CREATED", EmployeeID: employeeID, EmployeeName: employeeName,
		Summary: strings.TrimSpace(instructionPreview + "\n\n" + identityNote),
	}.Card()
}

func BuildTaskFailedCard(employeeID, employeeName string, err error, identityNote string) *Card {
	return TaskNotice{
		Status: "CREATE_FAILED", EmployeeID: employeeID, EmployeeName: employeeName,
		Summary: strings.TrimSpace(fmt.Sprint(err) + "\n\n" + identityNote),
	}.Card()
}

type taskStyle struct{ label, color, fallback string }

var taskStyles = map[string]taskStyle{
	"TRIGGERED":     {"已触发", "blue", "规则已触发，正在创建任务。"},
	"CREATED":       {"已创建", "blue", "正在调度工作站，执行结束后会通知你。"},
	"CREATE_FAILED": {"创建失败", "red", "未能创建任务，请检查规则配置。"},
	"QUEUED":        {"排队中", "blue", "正在等待可用的工作站。"},
	"STARTING":      {"启动中", "blue", "工作站正在启动任务。"},
	"RUNNING":       {"执行中", "blue", "工作站正在执行任务。"},
	"SUCCESS":       {"已完成", "green", "任务已完成，未返回文字结果。"},
	"BLOCKED":       {"任务受阻", "orange", "执行已结束，部分工作未完成。"},
	"FAILED":        {"执行失败", "red", "未返回错误详情，请查看任务时间线。"},
	"TIMEOUT":       {"已超时", "orange", "任务未在规定时间内完成。"},
	"CANCELLED":     {"已取消", "grey", "任务已停止。"},
}

func (n TaskNotice) Card() *Card {
	status := strings.ToUpper(strings.TrimSpace(n.Status))
	style, ok := taskStyles[status]
	if !ok {
		style = taskStyle{"状态更新", "blue", "请查看任务时间线。"}
	}
	title := strings.TrimSpace(n.Rule)
	if title == "" {
		title = "协同任务"
	}
	source := map[string]string{
		"cron": "定时任务", "manual": "手动触发", "calendar": "日历任务",
		"calendar_chain": "日历接续任务", "webhook": "Webhook 触发",
		"webhook_test": "Webhook 测试投递",
	}[n.Source]
	if source == "" && n.Rule != "" {
		source = "自动化任务"
	}
	var contextLine []string
	if source != "" {
		contextLine = append(contextLine, source)
	}
	if employee := FormatEmployee(n.EmployeeName, n.EmployeeID); employee != "" {
		contextLine = append(contextLine, "执行员工 "+employee)
	}
	if !n.StartedAt.IsZero() && n.CompletedAt.After(n.StartedAt) {
		contextLine = append(contextLine, "用时 "+taskDuration(n.CompletedAt.Sub(n.StartedAt)))
	}
	if n.Recovered {
		style.label += " · 已恢复执行结果"
	}
	card := NewCard(title, CardTemplate(style.color), style.label, strings.Join(contextLine, "  ·  "))
	summary := strings.TrimSpace(n.Summary)
	if summary == "" || summary == "status="+status {
		summary = style.fallback
	}
	// 只允许正文 Markdown，避免用户输入或 Agent 输出触发飞书专用标签。
	result := Markdown("")
	card.Add(result)
	if n.Deliveries != "" {
		card.Add(Markdown(n.Deliveries))
	}
	if n.ChainStopped {
		card.Add(Markdown("**日历任务已中断**，后续条目不会自动执行。"))
	}
	at := n.CompletedAt
	if at.IsZero() {
		at = time.Now()
	}
	footer := at.Local().Format("2006-01-02 15:04:05")
	if n.JobID != "" {
		footer = n.JobID + "  ·  " + footer
	}
	card.Footer(footer)
	result["content"] = LimitCardText(strings.ReplaceAll(summary, "secret", "***"), 28900-len(card.MustJSON()))
	return card
}

// LimitCardText 按 JSON 字节数限制正文。仅在超限时截断，避免破坏正常 Markdown。
func LimitCardText(text string, budget int) string {
	return limitMarkdown(text, budget, "…\n\n（内容较长，完整结果请在任务详情中查看。）")
}

func limitMarkdown(text string, budget int, tail string) string {
	summary := markdownText(text)
	b, _ := json.Marshal(summary)
	if len(b) <= budget {
		return summary
	}
	if budget < len(tail)+4 {
		return ""
	}
	runes := []rune(summary)
	lo, hi := 0, len(runes)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		b, _ := json.Marshal(string(runes[:mid]))
		if len(b)+len(tail) <= budget {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return string(runes[:lo]) + tail
}

func taskDuration(d time.Duration) string {
	seconds := int(d.Round(time.Second) / time.Second)
	switch {
	case seconds < 1:
		return "不到 1 秒"
	case seconds < 60:
		return fmt.Sprintf("%d 秒", seconds)
	default:
		return fmt.Sprintf("%d 分 %d 秒", seconds/60, seconds%60)
	}
}
