package feishu_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
)

func TestInquiryInputForm(t *testing.T) {
	for _, options := range [][]feishu.InquiryCardOption{nil, {{OptionID: "a", Name: "方案A"}, {OptionID: "b", Name: "方案B"}, {OptionID: "c", Name: "方案C"}}} {
		card := feishu.BuildInquiryCard("job", "员工", "inquiry", "请输入回答", options, true)
		var payload map[string]any
		if err := json.Unmarshal([]byte(card.MustJSON()), &payload); err != nil {
			t.Fatal(err)
		}
		if payload["schema"] != "2.0" || payload["elements"] != nil || payload["body"] == nil {
			t.Fatal(payload)
		}
		if !strings.Contains(card.Header.Title.Content, "员工") || !strings.Contains(card.MustJSON(), "等待回答") {
			t.Fatal(card.MustJSON())
		}
		elements := card.Body.Elements
		if len(elements) != len(options)+2 {
			t.Fatal(elements)
		}
		form := elements[len(elements)-1]
		fields := form["elements"].([]feishu.CardElement)
		if form["tag"] != "form" || fields[0]["name"] != feishu.InquiryAnswerField || fields[0]["input_type"] != "multiline_text" || fields[1]["name"] != feishu.InquiryTextSubmitPrefix+"inquiry" || fields[1]["form_action_type"] != "submit" || fields[1]["behaviors"] != nil {
			t.Fatal(form)
		}
	}
	if card := feishu.BuildInquiryCard("job", "employee", "permission", "允许执行？", nil, false); card.Schema != "2.0" || strings.Contains(card.MustJSON(), `"tag":"input"`) {
		t.Fatal("permission prompt gained text input")
	}
}

func TestBuildInquiryCardStructure(t *testing.T) {
	options := []feishu.InquiryCardOption{
		{OptionID: "opt-allow", Name: "允许执行"},
		{OptionID: "opt-deny", Name: "拒绝阻断"},
		{OptionID: "opt-custom", Name: "自定义方案"},
	}

	card := feishu.BuildInquiryCard("JOB-999", "测试工程师小李", "INQ-999", "请确认是否删除历史测试镜像", options)
	if card == nil {
		t.Fatal("BuildInquiryCard 返回 nil")
	}

	cardJSON := card.MustJSON()
	if cardJSON == "" || !feishu.IsCardJSON(cardJSON) {
		t.Fatalf("卡片未能序列化为合法的飞书 Card JSON: %s", cardJSON)
	}

	if card.Header == nil || !strings.Contains(card.Header.Title.Content, "测试工程师小李") || card.Schema != "2.0" || card.Elements != nil {
		t.Fatal(cardJSON)
	}
	var buttons []feishu.CardElement
	for _, el := range card.Body.Elements {
		if el["tag"] == "button" {
			buttons = append(buttons, el)
		}
	}
	if len(buttons) != len(options) || buttons[0]["type"] != "primary" || buttons[1]["type"] != "danger" {
		t.Fatalf("选项和按钮不匹配: %s", cardJSON)
	}
	for i, button := range buttons {
		actions := button["behaviors"].([]feishu.CardElement)
		value := actions[0]["value"].(feishu.CardElement)
		if actions[0]["type"] != "callback" || value["action"] != "resolve_inquiry" || value["inquiry_id"] != "INQ-999" ||
			value["job_id"] != "JOB-999" || value["option_id"] != options[i].OptionID || value["option_name"] != options[i].Name {
			t.Fatal(button)
		}
	}
	if strings.Contains(cardJSON, `"tag":"form"`) || strings.Contains(cardJSON, `"tag":"input"`) {
		t.Fatal("permission card allows free text")
	}

	// 测试回执卡片
	resolvedCard := feishu.BuildInquiryResolvedCard("JOB-999", "测试工程师小李", "INQ-999", "允许执行", "ou_admin", "飞书卡片按钮点击")
	if resolvedCard == nil || !feishu.IsCardJSON(resolvedCard.MustJSON()) {
		t.Fatalf("回执卡片生成非法: %+v", resolvedCard)
	}
}

type fakeInquiryHandler struct {
	calledAction bool
	calledReply  bool
	replyMatch   bool
}

func (f *fakeInquiryHandler) HandleCardAction(_ context.Context, _ *callback.CardActionTriggerEvent) (*callback.CardActionTriggerResponse, error) {
	f.calledAction = true
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: "success", Content: "ok"},
	}, nil
}

func (f *fakeInquiryHandler) CheckChatReply(_ context.Context, chatID, text, senderOpenID string) (bool, error) {
	f.calledReply = true
	if text == "1" || text == "允许" {
		f.replyMatch = true
		return true, nil
	}
	return false, nil
}

func TestHandleMessageWithInquiryHandler(t *testing.T) {
	ctx := context.Background()
	svc := feishu.NewService(nil)
	memSender := &feishu.MemorySender{}
	svc.Sender = memSender

	fakeInq := &fakeInquiryHandler{}
	svc.SetInquiryHandler(fakeInq)

	// 1. 模拟收到命中选项的文本回复 "1"
	evMatch := feishu.IncomingEvent{
		EventID:      "ev-1",
		ChatID:       "oc_chat_1",
		ChatType:     "p2p",
		SenderOpenID: "ou_user_1",
		Text:         "1",
	}

	jobID, dup, err := svc.HandleMessage(ctx, evMatch)
	if err != nil {
		t.Fatalf("预期无错误，得到: %v", err)
	}
	if dup {
		t.Fatal("不应为重复事件")
	}
	if jobID != "" {
		t.Fatalf("请示回复不应创建新 Job，实际 jobID: %s", jobID)
	}
	if !fakeInq.calledReply || !fakeInq.replyMatch {
		t.Fatal("未调用或未匹配 fakeInquiryHandler.CheckChatReply")
	}
	// 验证没有发送 "请@对应员工执行" 警告卡片
	if len(memSender.Sent) > 0 {
		for _, s := range memSender.Sent {
			if strings.Contains(s.Content, "请选择执行员工") || strings.Contains(s.Content, "@对应员工") {
				t.Fatalf("请示回复被错误回复了未识别员工卡片: %s", s.Content)
			}
		}
	}

	// 2. 模拟收到未命中选项的文本回复（例如普通闲聊）
	fakeInq.calledReply = false
	fakeInq.replyMatch = false
	evNoMatch := feishu.IncomingEvent{
		EventID:      "ev-2",
		ChatID:       "oc_chat_1",
		ChatType:     "p2p",
		SenderOpenID: "ou_user_1",
		Text:         "你好世界",
	}

	_, _, err = svc.HandleMessage(ctx, evNoMatch)
	if err != feishu.ErrNoEmployee {
		t.Fatalf("未点名员工且未匹配选项应返回 ErrNoEmployee, 得到: %v", err)
	}
	if !fakeInq.calledReply {
		t.Fatal("未命中的消息应先经过 CheckChatReply 校验")
	}
}
