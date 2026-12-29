package automation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ai-employee-platform/server/internal/feishu"
)

// Resolve checks the rule creator's current account, employee access and personal
// Feishu binding. A notification chat is never an approval destination.
type ReviewCards struct {
	Resolve   func(context.Context, *Automation) (app, openID, employee string, err error)
	Send      func(context.Context, string, string, string, string) (string, error)
	Patch     func(context.Context, string, string) error
	PublicURL string
}

type ReviewReceipt struct {
	Status    string `json:"status"`
	MessageID string `json:"message_id,omitempty"`
	Binding   string `json:"binding,omitempty"`
}

func (p *PostgresStore) SaveReviewReceipt(ctx context.Context, id string, card *ReviewReceipt) (bool, error) {
	raw, err := json.Marshal(card)
	if err != nil {
		return false, err
	}
	res, err := p.db.ExecContext(ctx, `UPDATE automation_runs SET payload=jsonb_set(payload,'{review_card}',$1::jsonb)
WHERE id=$2 AND status=$3`, string(raw), id, RunPendingReview)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (m *MemoryStore) SaveReviewReceipt(_ context.Context, id string, card *ReviewReceipt) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.runs[id]
	if r == nil || r.Status != RunPendingReview {
		return false, nil
	}
	var d WebhookDelivery
	if err := json.Unmarshal(r.Payload, &d); err != nil {
		return false, err
	}
	d.Receipt = card
	payload, err := json.Marshal(d)
	if err != nil {
		return false, err
	}
	r.Payload = payload
	return true, nil
}

func receiptBinding(app, openID, owner, run string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{app, openID, owner, run}, "\x00"))))
}

func (s *Service) cardAudit(ctx context.Context, a *Automation, id, status string) {
	if s.Audit != nil {
		s.Audit.Log(ctx, "SYSTEM", "feishu", "automation.webhook_card", status, "", map[string]string{
			"target_type": "automation", "target_id": a.ID, "run_id": id, "owner": a.CreatedBy,
		})
	}
}

func (s *Service) sendReviewCard(ctx context.Context, a *Automation, r *Run, d *WebhookDelivery) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 9*time.Second)
	defer cancel()
	cards := s.ReviewCards
	receipt := &ReviewReceipt{Status: "unavailable"}
	app, openID, employee, err := cards.Resolve(ctx, a)
	if err == nil && app != "" && openID != "" && a.CreatedBy != "" {
		source := "外部投递"
		if r.TriggerSource == SourceWebhookTest {
			source = "测试投递 · 批准后创建真实任务"
		}
		card := feishu.NewCard("Webhook 审批", feishu.CardTemplateOrange, "待审核", source)
		card.Config.EnableForward = false
		plain := func(text string) {
			card.Add(feishu.CardElement{"tag": "div", "text": feishu.CardTitle{Tag: "plain_text", Content: text}})
		}
		mode := "批准后按员工权限执行，可调用工具、访问工作区和运行命令。"
		if d.Check.Execution == "restricted" {
			mode = "批准后使用 Codex 受限只读会话。"
		}
		risk := "未命中风险规则"
		if d.Check.Risk == "high" {
			risk = "高风险 · " + strings.Join(d.Check.Reasons, "、")
		}
		plain("规则 · " + a.Name + "\n员工 · " + employee + "\n来源 IP · " + d.IP + "\n" +
			r.CreatedAt.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04:05") + "（北京时间）\n" + risk + "\n" + mode)
		// Never ask for approval against a truncated prompt. User-supplied
		// values stay in plain text, outside action values and URLs.
		interactive := len(d.RenderedPrompt) <= 6000 && d.RenderedPrompt != ""
		if interactive {
			plain("待执行 Prompt\n" + d.RenderedPrompt)
			for _, b := range []struct{ label, style, action string }{{"批准执行", "primary", "approve"}, {"拒绝投递", "danger", "reject"}} {
				card.Add(feishu.CallbackButton(b.label, b.style, feishu.CardElement{
					"action": "webhook_review", "request_id": r.ID, "decision": b.action,
				}))
			}
		} else {
			plain("完整内容过长，请到平台查看投递内容后审批。")
		}
		if strings.HasPrefix(cards.PublicURL, "https://") {
			card.Add(feishu.CardElement{"tag": "button", "type": "default", "text": feishu.CardTitle{Tag: "plain_text", Content: "查看自动化任务"},
				"behaviors": []feishu.CardElement{{"type": "open_url", "default_url": strings.TrimRight(cards.PublicURL, "/") + "/automations"}}})
		}
		card.Footer(r.ID)
		sendCtx, stop := context.WithTimeout(ctx, 6*time.Second)
		message, sendErr := cards.Send(sendCtx, app, openID, card.MustJSON(), "review-"+r.ID)
		stop()
		receipt.Status = "failed"
		if sendErr == nil && message != "" {
			receipt.MessageID = message
			receipt.Status = "platform_only"
			if interactive {
				receipt.Status = "sent"
				receipt.Binding = receiptBinding(app, openID, a.CreatedBy, r.ID)
			}
		}
	}
	ok, err := s.Store.SaveReviewReceipt(ctx, r.ID, receipt)
	if err != nil || !ok {
		s.cardAudit(ctx, a, r.ID, "receipt_unavailable")
		s.patchReviewCard(ctx, receipt.MessageID, "请在平台确认当前审批状态", a.Name, r.ID)
		return
	}
	d.Receipt = receipt
	r.Payload, _ = json.Marshal(d)
	s.cardAudit(ctx, a, r.ID, receipt.Status)
}

func (s *Service) reviewFromCard(ctx context.Context, id, operator, message string, approve bool) (*Automation, error) {
	if s.ReviewCards == nil || operator == "" || message == "" || id == "" {
		return nil, ErrReviewConflict
	}
	run, err := s.Store.GetRun(ctx, id)
	var d WebhookDelivery
	if err != nil || run.Status != RunPendingReview || json.Unmarshal(run.Payload, &d) != nil ||
		d.Check.Decision != "review" || d.Receipt == nil || d.Receipt.Status != "sent" || d.Receipt.MessageID != message {
		return nil, ErrReviewConflict
	}
	a, err := s.Store.Get(ctx, run.AutomationID)
	if err != nil || a.TriggerType != TriggerWebhook || (approve && (!a.Enabled || d.RuleStamp != webhookStamp(a))) {
		return nil, ErrReviewConflict
	}
	app, openID, _, err := s.ReviewCards.Resolve(ctx, a)
	if err != nil || app == "" || openID != operator || d.Receipt.Binding != receiptBinding(app, openID, a.CreatedBy, id) {
		s.cardAudit(ctx, a, id, "denied")
		return nil, ErrReviewConflict
	}
	return a, nil
}

// DecideReviewCard returns promptly to the Feishu callback. Re-read current
// authorization and rule state in the worker before the shared atomic claim.
func (s *Service) DecideReviewCard(ctx context.Context, id, operator, message string, approve bool) error {
	if _, err := s.reviewFromCard(ctx, id, operator, message, approve); err != nil {
		return err
	}
	go func() {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		a, err := s.reviewFromCard(work, id, operator, message, approve)
		if err != nil {
			return
		}
		_, err = s.ReviewWebhook(work, a, id, approve, a.CreatedBy, "")
		status := "rejected"
		if approve {
			status = "approved"
		}
		if err != nil {
			status = "decision_failed"
		}
		s.cardAudit(work, a, id, status)
	}()
	return nil
}

func (s *Service) finishReviewCard(ctx context.Context, a *Automation, message string, approve bool, r *Run) {
	status := "已拒绝投递"
	if approve {
		status = "已批准 · 请在平台核对任务创建结果"
		if r.JobID != "" {
			status = "已批准 · 已创建任务 " + r.JobID
		} else if r.Status == RunFailed {
			status = "已批准 · 创建任务失败"
		}
	}
	s.patchReviewCard(ctx, message, status, a.Name, r.ID)
}

func (s *Service) patchReviewCard(ctx context.Context, message, status, rule, id string) {
	if s.ReviewCards == nil || s.ReviewCards.Patch == nil || message == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	card := feishu.NewCard("Webhook 审批", feishu.CardTemplateGrey, "", status)
	card.Config.EnableForward = false
	card.Footer(rule + " · " + id)
	_ = s.ReviewCards.Patch(ctx, message, card.MustJSON())
}
