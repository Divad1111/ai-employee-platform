package collector

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/ai-employee-platform/server/internal/feishu"
)

type WriteCards struct {
	Send      func(context.Context, string, string, string, string) (string, error)
	Patch     func(context.Context, string, string) error
	PublicURL string
}

type cardReceipt struct {
	App, OpenID, Message string
	Interactive          bool
}

func receiptKey(id string) string { return "write-card:" + id }

func (s *Service) sendWriteCard(ctx context.Context, r employeeRequest) bool {
	cards := s.EmployeeWrites.Cards
	if cards == nil || cards.Send == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	owner, p := r.Task.Owner, r.Preview
	account, err := s.FeishuAccountStatus(ctx, owner)
	if err != nil || account.OpenID == "" || !account.Available {
		return false
	}
	card := feishu.NewCard("数字员工申请写入", feishu.CardTemplateOrange, "待确认", p.Label)
	card.Config.EnableForward = false
	plain := func(v string) {
		card.Add(feishu.CardElement{"tag": "div", "text": feishu.CardTitle{Tag: "plain_text", Content: v}})
	}
	plain("员工 · " + p.Name + "\n任务 · " + p.Job + "\n有效期至 " + p.Expires.In(time.FixedZone("CST", 8*3600)).Format("15:04:05") + "（北京时间）")
	data, _ := json.MarshalIndent(p.Args, "", "  ")
	receipt := cardReceipt{App: account.AppID, OpenID: account.OpenID, Interactive: len(data) <= 2400}
	if receipt.Interactive {
		plain(string(data))
		for _, choice := range []struct{ label, style, decision string }{{"确认执行", "primary", "approve"}, {"拒绝", "danger", "reject"}} {
			card.Add(feishu.CallbackButton(choice.label, choice.style, feishu.CardElement{"action": "collector_write", "owner_id": owner, "request_id": p.ID, "decision": choice.decision}))
		}
	} else {
		plain("内容较长，请打开平台个人设置核对完整预览后处理。")
	}
	if strings.HasPrefix(cards.PublicURL, "https://") {
		card.Add(feishu.CardElement{"tag": "button", "type": "default", "text": feishu.CardTitle{Tag: "plain_text", Content: "在平台查看"},
			"behaviors": []feishu.CardElement{{"type": "open_url", "default_url": strings.TrimRight(cards.PublicURL, "/") + "/profile#pending-writes"}}})
	}
	receipt.Message, err = cards.Send(ctx, account.AppID, account.OpenID, card.MustJSON(), p.ID[:32])
	if err != nil || receipt.Message == "" {
		return false
	}
	return s.Store.Commit(ctx, []Record{record(owner, "state", receiptKey(p.ID), receipt)}) == nil
}

func (s *Service) DecideWriteCard(ctx context.Context, owner, id, operator, message string, approve bool) error {
	if id == "" || operator == "" || message == "" || s.active(ctx, owner) != nil {
		return ErrEmployeeWrite
	}
	receipt, err := load[cardReceipt](ctx, s.Store, owner, "state", receiptKey(id))
	if err != nil || !receipt.Interactive || receipt.OpenID != operator || receipt.Message != message {
		return ErrEmployeeWrite
	}
	a, err := s.FeishuAccountStatus(ctx, owner)
	if err != nil || a.OpenID != operator || a.AppID != receipt.App {
		return ErrEmployeeWrite
	}
	r, err := load[employeeRequest](ctx, s.Store, owner, employeePending, id)
	if err != nil || !time.Now().Before(r.Preview.Expires) {
		return ErrEmployeeWrite
	}
	// Acknowledge the SDK callback promptly. Both channels still compete for one atomic Take.
	go func() {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_, _ = s.decideWrite(work, owner, id, approve, "feishu")
	}()
	return nil
}

func (s *Service) finishWriteCard(ctx context.Context, r employeeRequest, status string) {
	if s.EmployeeWrites == nil || s.EmployeeWrites.Cards == nil || s.EmployeeWrites.Cards.Patch == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	receipt, err := load[cardReceipt](ctx, s.Store, r.Task.Owner, "state", receiptKey(r.Preview.ID))
	if err != nil {
		return
	}
	card := feishu.NewCard("数字员工 · "+r.Preview.Label, feishu.CardTemplateGrey, "", status)
	card.Config.EnableForward = false
	card.Footer(r.Preview.Name + " · " + r.Preview.Job)
	_ = s.EmployeeWrites.Cards.Patch(ctx, receipt.Message, card.MustJSON())
}
