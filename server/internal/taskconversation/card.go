package taskconversation

import (
	"fmt"
	"strings"
	"time"

	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/ai-employee-platform/server/internal/job"
)

// BuildCard 只展示当前任务，执行过程与操作按钮不混入回复正文。
func BuildCard(c *Conversation, messages []Message, activities []Activity) *feishu.Card {
	return buildCardAt(c, messages, activities, time.Now())
}

func buildCardAt(c *Conversation, messages []Message, activities []Activity, now time.Time) *feishu.Card {
	status, color := statusDisplay(c.Status)
	if c.Recovered {
		status += " · 已恢复执行结果"
	}
	if (c.Status == job.StatusCreated || c.Status == job.StatusQueued) && c.StatusReason != "" {
		status, color = "调度受阻，等待重试", "orange"
	}
	title := "AI 员工任务"
	if employee := feishu.FormatEmployee(c.EmployeeName, c.EmployeeID); employee != "" {
		title = employee + " · 任务"
	}
	subtitle := strings.Trim(strings.Join([]string{c.Provider, c.Model}, "  ·  "), " ·")
	card := feishu.NewCard(title, feishu.CardTemplate(color), status, subtitle)
	if c.StatusReason != "" {
		label := "等待原因"
		if isTerminal(c.Status) {
			label = "失败原因"
		}
		if c.Status == job.StatusTimeout {
			label = "超时原因"
		}
		card.Add(feishu.Markdown("**" + label + "**\n" + feishu.LimitCardText(c.StatusReason, 3200)))
	}

	var prompts, replies []string
	for _, m := range messages {
		if m.JobID != c.CurrentJobID || m.Content == "" {
			continue
		}
		if m.Role == "assistant" {
			replies = append(replies, m.Content)
		} else {
			prompts = append(prompts, m.Content)
		}
	}
	reply := strings.Join(replies, "\n\n")
	if reply == "" {
		reply = pendingReply(c.Status)
	} else if c.Status == job.StatusFailed || c.Status == job.StatusTimeout || c.Status == job.StatusCancelled {
		reply = "**已返回的内容**\n" + reply
	}
	// 先给元信息和操作预留空间。正文保留在一个组件内，避免拆断代码块和表格。
	result := feishu.Markdown("")
	card.Add(result)
	if c.Deliveries != "" {
		card.Add(feishu.Markdown(c.Deliveries))
	}
	if len(prompts) > 0 {
		card.Add(panel("任务指令", feishu.LimitCardText(strings.Join(prompts, "\n\n"), 3600), !isTerminal(c.Status)))
	}
	var steps []string
	for _, a := range activities {
		if (a.JobID == "" || a.JobID == c.CurrentJobID) && strings.TrimSpace(a.Content) != "" {
			steps = append(steps, "- "+a.Content)
		}
	}
	if len(steps) > 10 {
		steps = steps[len(steps)-10:]
	}
	if len(steps) > 0 {
		card.Add(panel("执行过程", feishu.LimitCardText(strings.Join(steps, "\n"), 4800), !isTerminal(c.Status)))
	}
	next := strings.Trim(strings.Join([]string{c.DefaultProvider, c.DefaultModel}, "  ·  "), " ·")
	if next != "" && next != subtitle {
		card.Add(feishu.Markdown("**下次任务配置**  " + next))
	}
	footer := c.CurrentJobID
	if !c.CreatedAt.IsZero() {
		footer += "  ·  创建于 " + c.CreatedAt.Local().Format("2006-01-02 15:04:05")
		if !isTerminal(c.Status) {
			seconds := max(0, int64(now.Sub(c.CreatedAt).Seconds()))
			footer += fmt.Sprintf("\n%d 秒前已接收，无需重复发送。", seconds)
		}
	}
	if !isTerminal(c.Status) {
		card.Add(feishu.CallbackButton("停止任务", "danger", feishu.CardElement{
			"action": "task_stop", "conversation_id": c.ID,
		}))
	}
	card.Footer(footer)
	result["content"] = feishu.LimitCardText(reply, 28900-len(card.MustJSON()))
	return card
}

func panel(title, content string, expanded bool) feishu.CardElement {
	return feishu.CardElement{
		"tag": "collapsible_panel", "expanded": expanded,
		"header":   feishu.CardElement{"title": feishu.CardTitle{Tag: "plain_text", Content: title}},
		"elements": []feishu.CardElement{feishu.Markdown(content)},
	}
}

// pendingReply 根据实际任务阶段提示，避免尚未启动或失败的任务仍显示正在生成回复。
func pendingReply(status string) string {
	switch status {
	case job.StatusCreated, job.StatusQueued:
		return "尚未开始执行，等待调度。"
	case job.StatusAssigned, job.StatusStarting:
		return "工作站正在启动任务，尚未生成回复。"
	case job.StatusSuccess:
		return "任务已完成，未返回文本回复。"
	case job.StatusFailed:
		return "任务执行失败，未返回回复；请查看失败原因。"
	case job.StatusCancelled:
		return "任务已停止。"
	case job.StatusTimeout:
		return "任务执行超时，未返回完整回复。"
	case job.StatusBlocked:
		return "本次执行已结束，部分工作未完成。"
	case job.StatusWaitingApproval:
		return "等待确认后继续执行。"
	case job.StatusUnknown:
		return "正在确认工作站上的任务状态。"
	default:
		return "正在生成回复…"
	}
}

func statusDisplay(status string) (string, string) {
	switch strings.ToUpper(status) {
	case "CREATED", "QUEUED":
		return "排队等待调度", "blue"
	case "ASSIGNED", "STARTING":
		return "等待工作站启动", "blue"
	case "RUNNING":
		return "正在执行", "wathet"
	case "SUCCESS":
		return "已完成", "green"
	case "FAILED":
		return "执行失败", "red"
	case "CANCELLED":
		return "已停止", "grey"
	case "TIMEOUT":
		return "执行超时", "orange"
	case "WAITING_APPROVAL":
		return "等待确认", "orange"
	case "BLOCKED":
		return "任务受阻", "orange"
	case "UNKNOWN":
		return "执行状态确认中", "orange"
	default:
		return status, "blue"
	}
}

func truncateRunes(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max]) + "…（卡片仅展示部分内容）"
}
