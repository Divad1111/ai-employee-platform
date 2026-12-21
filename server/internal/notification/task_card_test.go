package notification_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/automation"
	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/notification"
	"github.com/ai-employee-platform/server/internal/secret"
)

func TestAutomationSendsOneResultCardPerChat(t *testing.T) {
	for _, status := range []string{job.StatusSuccess, job.StatusFailed, job.StatusTimeout} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			vault, _ := secret.NewMemoryVault()
			fs := feishu.NewService(vault)
			sender := &feishu.MemorySender{}
			fs.Sender = sender
			if err := fs.UpsertBinding(feishu.Binding{EmployeeID: "E1", FeishuAlias: "小智"}); err != nil {
				t.Fatal(err)
			}
			aud := audit.NewMemory()
			jobs := job.NewService(job.NewMemoryStore(), aud, nil)
			n := notification.New(fs, nil, jobs)
			auto := automation.New(automation.NewMemoryStore(), jobs, nil, vault, aud)
			auto.SetNotify(fs, n)
			rule, _, err := auto.Create(ctx, automation.CreateInput{
				Name: "协议字段检查", TriggerType: automation.TriggerCron, Timezone: "UTC",
				TriggerConfig: json.RawMessage(`{"expr":"0 1 * * *"}`),
				EmployeeID:    "E1", Prompt: "check", NotifyChatID: "oc_test", TimeoutSec: 3600,
			}, "owner")
			if err != nil {
				t.Fatal(err)
			}
			_, j, err := auto.Fire(ctx, automation.FireRequest{Automation: rule, TriggerSource: "cron"}, "owner", "")
			if err != nil {
				t.Fatal(err)
			}
			if j.TimeoutSec != 3600 {
				t.Fatalf("unexpected automation timeout: %d", j.TimeoutSec)
			}
			if len(sender.Sent) != 2 || !strings.Contains(sender.Sent[0].Content, "已触发") || !strings.Contains(sender.Sent[1].Content, "已创建") {
				t.Fatalf("unexpected task receipts: %+v", sender.Sent)
			}
			for _, st := range []string{job.StatusQueued, job.StatusAssigned, job.StatusStarting, job.StatusRunning} {
				if _, err := jobs.Transition(ctx, j.ID, st, "scheduler", "", nil); err != nil {
					t.Fatal(err)
				}
			}
			title, color := "已完成", "green"
			payload := map[string]string{}
			if status == job.StatusFailed {
				title, color = "执行失败", "red"
				payload["error"] = "工作站节点启动超时"
			} else if status == job.StatusTimeout {
				title, color = "已超时", "orange"
				payload["error"] = "连续 30 分钟未收到回复或执行进展，任务已超时"
			}
			j, err = jobs.Transition(ctx, j.ID, status, "workstation", "", payload)
			if err != nil {
				t.Fatal(err)
			}
			j.Result = "**SVN** 从 `r229720` 更新到 `r229732`。"
			j.CompletedAt = j.StartedAt.Add(65 * time.Second)
			if err := n.DispatchTerminal(ctx, j, auto); err != nil {
				t.Fatal(err)
			}
			if len(sender.Sent) != 3 {
				t.Fatalf("expected one terminal card after two receipts, got %d cards", len(sender.Sent))
			}
			for _, reply := range sender.Sent {
				if !strings.Contains(reply.Content, "定时任务  ·  执行员工 小智(E1)") {
					t.Fatal(reply.Content)
				}
			}
			last := sender.Sent[2]
			var card feishu.Card
			if err := json.Unmarshal([]byte(last.Content), &card); err != nil {
				t.Fatal(err)
			}
			if last.ChatID != "oc_test" || card.Schema != "2.0" || card.Header.Title.Content != rule.Name ||
				card.Header.Template != color || card.Body.Elements[0]["tag"] != "markdown" {
				t.Fatal(last)
			}
			for _, want := range []string{title, j.ID, "定时任务", "1 分 5 秒", j.Result, payload["error"]} {
				if !strings.Contains(last.Content, want) {
					t.Fatalf("missing %q in %s", want, last.Content)
				}
			}
			for _, unwanted := range []string{"AUTOMATION", "RUNNING", "###", "lark_md", "自动化结果", "详情与日志"} {
				if strings.Contains(last.Content, unwanted) {
					t.Fatalf("unexpected %q in %s", unwanted, last.Content)
				}
			}
		})
	}
}
