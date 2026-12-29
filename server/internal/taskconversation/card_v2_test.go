package taskconversation

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/ai-employee-platform/server/internal/job"
)

func TestRichTaskCardKeepsControlsAndCurrentReply(t *testing.T) {
	c := &Conversation{ID: "tc-1", CurrentJobID: "JOB-1", EmployeeID: "EMP-1", EmployeeName: "测试员", Status: job.StatusRunning}
	messages := []Message{
		{JobID: "JOB-1", Role: "user", Content: "检查字段"},
		{JobID: "JOB-0", Role: "assistant", Content: "不可混入的历史回复"},
		{JobID: "JOB-1", Role: "assistant", Content: "**检查** `proto` <at id=all></at>" + strings.Repeat("中文&\n", 15000)},
	}
	steps := []Activity{{JobID: "JOB-1", Content: "读取文件"}}
	card := BuildCard(c, messages, steps)
	if card.Header.Title.Content != "测试员(EMP-1) · 任务" {
		t.Fatal(card.Header.Title.Content)
	}
	data := card.MustJSON()
	if !json.Valid([]byte(data)) || len(data) > 29000 || card.Schema != "2.0" || card.Elements != nil ||
		strings.Contains(data, "历史回复") || !strings.Contains(data, "完整结果") {
		t.Fatalf("invalid task card length=%d", len(data))
	}
	result := card.Body.Elements[0]["content"].(string)
	if strings.Contains(result, "<at") || !strings.Contains(result, "**检查** `proto`") || strings.Contains(result, "�") {
		t.Fatal("unsafe or broken Markdown")
	}
	var stop bool
	for _, el := range card.Body.Elements {
		if el["tag"] == "button" {
			action := el["behaviors"].([]feishu.CardElement)[0]
			value := action["value"].(feishu.CardElement)
			stop = action["type"] == "callback" && value["action"] == "task_stop" && value["conversation_id"] == c.ID
		}
	}
	if !stop {
		t.Fatal("stop action missing")
	}
	c.Status = job.StatusSuccess
	c.Deliveries = "[报告.md](https://test.example/delivery/ART-1#123.test)"
	final := BuildCard(c, messages, steps).MustJSON()
	if len(final) > 29000 || !strings.Contains(final, c.Deliveries) {
		t.Fatal("missing delivery link on long reply")
	}
	if strings.Contains(final, "task_stop") || !strings.Contains(final, `"expanded":false`) || !strings.Contains(final, "读取文件") {
		t.Fatal("completed card must retain collapsed history without stop action")
	}
}
