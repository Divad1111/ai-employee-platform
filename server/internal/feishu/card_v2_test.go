package feishu_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/ai-employee-platform/server/internal/taskconversation"
)

func TestHelpCardKeepsLiteralArguments(t *testing.T) {
	fs, sender, _, _, _ := commandFixture(t)
	_, _, err := fs.HandleMessage(context.Background(), feishu.IncomingEvent{
		EventID: "help", ChatID: "chat", ChatType: "group", SenderOpenID: "owner", Text: "/help",
	})
	if err != nil || len(sender.Sent) != 1 {
		t.Fatalf("help replies=%d err=%v", len(sender.Sent), err)
	}
	for _, raw := range []string{sender.Sent[0].Content, feishu.BuildGuideCard("").MustJSON()} {
		var card feishu.Card
		if err := json.Unmarshal([]byte(raw), &card); err != nil {
			t.Fatal(err)
		}
		text := card.Body.Elements[0]["content"].(string)
		for _, want := range []string{"/status <员工>", "/change model <员工> [Provider] <模型>", "/new <员工>"} {
			if !strings.Contains(text, want) || strings.Contains(text, "&lt;") {
				t.Fatalf("missing literal command %q in %s", want, text)
			}
		}
	}
}

func TestCardCodeSurvivesSerializationWithoutActiveMentions(t *testing.T) {
	const code = "`a < b && b > 0`\n```xml\n<item name=\"A&B\">'ok'</item>\n```"
	const input = code + "\n<at id=all></at> <AT id=ou_user></AT> <person id='ou_user'/>"
	c := &taskconversation.Conversation{CurrentJobID: "job", Status: "SUCCESS"}
	for _, card := range []*feishu.Card{
		feishu.BuildJobResultCard("job", "SUCCESS", input),
		taskconversation.BuildCard(c, []taskconversation.Message{{JobID: "job", Role: "assistant", Content: input}}, nil),
		feishu.BuildInquiryCard("job", "员工", "id", input, nil, true),
		feishu.BuildInquirySubmittedCard("job", "员工", input, time.Now(), true),
		feishu.BuildInquiryResolvedCard("job", "员工", "id", input, "user", "按钮"),
		feishu.NewMarkdownCard("MCP", feishu.CardTemplateBlue, input, ""),
	} {
		text := feishu.ParseMessageBody("interactive", card.MustJSON())
		if !strings.Contains(text, code) || strings.Contains(strings.ToLower(text), "<at") || strings.Contains(text, "<person") {
			t.Fatalf("%s: %q", card.Header.Title.Content, text)
		}
	}
}

func TestPlatformCardsUseV2(t *testing.T) {
	for _, card := range []*feishu.Card{
		feishu.BuildTaskCreatedCard("job", "EMP-1", "员工", "任务", ""),
		feishu.BuildTaskFailedCard("EMP-1", "员工", errors.New("失败"), ""),
		feishu.BuildJobResultCard("job", "SUCCESS", "done"),
		feishu.BuildWelcomeP2PCard("用户", "ou", "oc"),
		feishu.BuildWelcomeGroupCard("测试群", "oc"),
		feishu.BuildNotAssignableCard("员工", errors.New("暂时离线")),
		feishu.BuildGuideCard(""),
		feishu.BuildTestMessageCard(""),
		feishu.BuildInquiryCard("job", "员工", "id", "确认", nil, false),
		feishu.BuildInquiryCard("job", "员工", "id", "问题", nil, true),
		feishu.BuildInquirySubmittedCard("job", "员工", "回复", time.Now(), true),
		feishu.BuildInquiryResolvedCard("job", "员工", "id", "允许", "user", "按钮"),
	} {
		if card.Schema != "2.0" || card.Elements != nil || card.Body == nil || card.Header == nil ||
			!card.Config.UpdateMulti || card.Config.WideScreenMode || card.Body.Elements[0]["tag"] != "markdown" {
			t.Fatal(card.MustJSON())
		}
		for _, old := range []string{"lark_md", `"tag":"action"`, `"tag":"note"`} {
			if strings.Contains(card.MustJSON(), old) {
				t.Fatal(card.MustJSON())
			}
		}
	}
}

func TestQuotedCardIncludesBodyButNotActions(t *testing.T) {
	card := feishu.NewMarkdownCard("标题", feishu.CardTemplateBlue, "正文 **已完成**", "")
	card.Add(feishu.CallbackButton("停止任务", "danger", feishu.CardElement{"action": "task_stop"}))
	text := feishu.ParseMessageBody("interactive", card.MustJSON())
	if !strings.Contains(text, "标题") || !strings.Contains(text, "正文 **已完成**") || strings.Contains(text, "停止任务") {
		t.Fatal(text)
	}
}

func TestCardImagesUseOnlyFeishuImageKeys(t *testing.T) {
	text := feishu.Markdown("![截图](./images/result.png) ![](https://example.org/chart.jpg) ![上传](img_v3_123) ![内嵌](data:image/png;base64,AAAA)")["content"].(string)
	if strings.Count(text, "![") != 1 || !strings.Contains(text, "![上传](img_v3_123)") ||
		!strings.Contains(text, "[图片](https://example.org/chart.jpg)") || !strings.Contains(text, "./images/result.png") ||
		strings.Contains(text, "base64") {
		t.Fatal(text)
	}
}
