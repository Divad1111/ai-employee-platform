package feishu

import "time"

const InquiryTextSubmitPrefix = "inquiry_text_"
const InquiryAnswerField = "answer"

func answerForm(inquiryID string, hasOptions bool) CardElement {
	label := "你的回答"
	if hasOptions {
		label = "也可以输入其他回答"
	}
	return CardElement{
		"tag": "form", "name": "answer_form",
		"elements": []CardElement{
			{"tag": "input", "name": InquiryAnswerField, "required": true, "input_type": "multiline_text", "max_length": 1000, "width": "fill",
				"label":       map[string]any{"tag": "plain_text", "content": label},
				"placeholder": map[string]any{"tag": "plain_text", "content": "在这里输入内容，再点击提交回答"}},
			{"tag": "button", "name": InquiryTextSubmitPrefix + inquiryID, "form_action_type": "submit", "type": "primary_filled", "width": "fill",
				"text": map[string]any{"tag": "plain_text", "content": "提交回答"}},
		},
	}
}

// 旧版选择卡的原消息仍需使用相同的结构更新。新发请示均使用 2.0。
func BuildInquirySubmittedCard(jobID, employeeName, answer string, submittedAt time.Time, modern bool) *Card {
	if employeeName == "" {
		employeeName = "AI 员工"
	}
	title := employeeName + " · 已提交"
	text := "**你的回答**\n" + answer
	footer := jobID + "  ·  " + FormatCardTime(submittedAt)
	if !modern {
		return &Card{
			Config: CardConfig{WideScreenMode: true, UpdateMulti: true},
			Header: &CardHeader{Title: CardTitle{Tag: "plain_text", Content: title}, Template: "green"},
			Elements: []CardElement{Markdown(text + "\n\n" + footer)},
		}
	}
	card := NewCard(title, CardTemplateGreen, "", "")
	card.Config.EnableForward = false
	card.Add(Markdown(text))
	card.Footer(footer)
	return card
}
