package feishu

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// CardTemplate 飞书卡片顶栏主题色枚举
type CardTemplate string

const (
	CardTemplateBlue      CardTemplate = "blue"
	CardTemplateWathet    CardTemplate = "wathet"
	CardTemplateTurquoise CardTemplate = "turquoise"
	CardTemplateGreen     CardTemplate = "green"
	CardTemplateYellow    CardTemplate = "yellow"
	CardTemplateOrange    CardTemplate = "orange"
	CardTemplateRed       CardTemplate = "red"
	CardTemplateCarmine   CardTemplate = "carmine"
	CardTemplateViolet    CardTemplate = "violet"
	CardTemplatePurple    CardTemplate = "purple"
	CardTemplateIndigo    CardTemplate = "indigo"
	CardTemplateGrey      CardTemplate = "grey"
)

// Card 飞书消息卡片根对象 (支持 Markdown 风格内容)
type Card struct {
	Schema   string        `json:"schema,omitempty"`
	Config   CardConfig    `json:"config"`
	Header   *CardHeader   `json:"header,omitempty"`
	Elements []CardElement `json:"elements,omitempty"`
	Body     *CardBody     `json:"body,omitempty"`
}

type CardBody struct {
	Elements []CardElement `json:"elements"`
}

// CardConfig 卡片配置
type CardConfig struct {
	WideScreenMode bool   `json:"wide_screen_mode,omitempty"`
	EnableForward  bool   `json:"enable_forward"`
	UpdateMulti    bool   `json:"update_multi,omitempty"`
	WidthMode      string `json:"width_mode,omitempty"`
}

// CardHeader 卡片头部
type CardHeader struct {
	Title    CardTitle     `json:"title"`
	Template string        `json:"template,omitempty"`
	Subtitle *CardTitle    `json:"subtitle,omitempty"`
	Tags     []CardElement `json:"text_tag_list,omitempty"`
}

// CardTitle 卡片标题
type CardTitle struct {
	Tag     string `json:"tag"`
	Content string `json:"content"`
}

// CardElement 卡片组件
type CardElement map[string]interface{}

// ToJSON 将卡片序列化为 JSON 字符串
func (c *Card) ToJSON() (string, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// MustJSON 序列化为 JSON，如果出错则返回空字符串
func (c *Card) MustJSON() string {
	s, _ := c.ToJSON()
	return s
}

// IsCardJSON 只识别新发的 2.0 卡片，避免把带 schema 字段的普通正文当成卡片。
func IsCardJSON(str string) bool {
	str = strings.TrimSpace(str)
	var card struct {
		Schema string `json:"schema"`
		Body   struct {
			Elements []json.RawMessage `json:"elements"`
		} `json:"body"`
	}
	return strings.HasPrefix(str, "{") && json.Unmarshal([]byte(str), &card) == nil &&
		card.Schema == "2.0" && len(card.Body.Elements) > 0
}

// NewCard 为新发的卡片统一使用 2.0 结构。状态与副标题不参与 Markdown 解析。
func NewCard(title string, template CardTemplate, status, subtitle string) *Card {
	card := &Card{
		Schema: "2.0", Config: CardConfig{WidthMode: "default", EnableForward: true, UpdateMulti: true},
		Body: &CardBody{Elements: []CardElement{}},
	}
	if title == "" {
		return card
	}
	card.Header = &CardHeader{Title: CardTitle{Tag: "plain_text", Content: title}, Template: string(template)}
	if subtitle != "" {
		card.Header.Subtitle = &CardTitle{Tag: "plain_text", Content: subtitle}
	}
	if status != "" {
		color := string(template)
		if template == CardTemplateGrey {
			color = "neutral"
		}
		card.Header.Tags = []CardElement{{"tag": "text_tag", "color": color, "text": CardTitle{Tag: "plain_text", Content: status}}}
	}
	return card
}

// Markdown 保留 Markdown 排版，避免动态正文触发飞书专用标签。
func Markdown(content string) CardElement {
	return CardElement{"tag": "markdown", "content": markdownText(content)}
}

var cardImage = regexp.MustCompile(`!\[([^\]\n]*)\]\(([^)\n]*)\)`)

// 飞书仅能渲染已上传的图片资源。普通文件名会导致整张卡片被拒绝。
func formatCardImage(raw string) string {
	match := cardImage.FindStringSubmatch(raw)
	alt, target := strings.TrimSpace(match[1]), strings.TrimSpace(match[2])
	if strings.HasPrefix(target, "img_") && !strings.ContainsAny(target, "/. \\") {
		return raw
	}
	if alt == "" {
		alt = "图片"
	}
	switch {
	case strings.HasPrefix(target, "https://"), strings.HasPrefix(target, "http://"):
		return "[" + alt + "](" + target + ")"
	case target == "", strings.HasPrefix(target, "data:"):
		return alt + "（内嵌图片请在原文查看）"
	default:
		return alt + "（文件路径 `" + strings.ReplaceAll(target, "`", "&#96;") + "`）"
	}
}

// 飞书的代码片段会原样显示 HTML 实体。仅中和可能触发飞书行为的标签，
// 保留命令参数、比较表达式和普通 XML 中的半角尖括号。
var cardDirective = regexp.MustCompile(`(?i)<(/?(?:at|person|mention|font|text_tag|number_tag|link|a|img|local_datetime|br|hr))([\s/>])`)

func markdownText(content string) string {
	if strings.Contains(content, "![") {
		content = cardImage.ReplaceAllStringFunc(content, formatCardImage)
	}
	if strings.Contains(content, "<") {
		content = cardDirective.ReplaceAllString(content, "＜$1$2")
	}
	return strings.ReplaceAll(content, "\r\n", "\n")
}

func (c *Card) Add(elements ...CardElement) {
	c.Body.Elements = append(c.Body.Elements, elements...)
}

func (c *Card) Footer(text string) {
	if text == "" {
		return
	}
	if len(c.Body.Elements) > 0 {
		c.Add(CardElement{"tag": "hr"})
	}
	c.Add(CardElement{"tag": "div", "text": CardElement{
		"tag": "plain_text", "text_color": "grey", "text_size": "notation", "content": text,
	}})
}

func CallbackButton(label, style string, value CardElement) CardElement {
	return CardElement{
		"tag": "button", "type": style, "width": "fill",
		"text":      CardTitle{Tag: "plain_text", Content: truncateStr(label, 96)},
		"behaviors": []CardElement{{"type": "callback", "value": value}},
	}
}

func NewMarkdownCard(title string, template CardTemplate, content, footer string) *Card {
	card := NewCard(title, template, "", "")
	if content != "" {
		card.Add(Markdown(content))
	}
	card.Footer(footer)
	return card
}

// BuildMessageCard 将普通消息作为 Markdown 正文，即使内容是 JSON 也不会创建交互组件。
func BuildMessageCard(title, content string) *Card {
	return NewMarkdownCard(title, CardTemplateBlue, content, "发送时间 · "+FormatCardTime(time.Now()))
}

// BuildGuideCard 构建未识别数字员工时的使用指引卡片（兼容旧调用）。
func BuildGuideCard(rawText string) *Card {
	_ = rawText
	return BuildMentionRequiredCard(nil)
}

// BuildMentionRequiredCard 私聊未 @ 员工时的提示卡片：请 @ 对应员工执行。
func BuildMentionRequiredCard(aliases []string) *Card {
	return NewMarkdownCard("请选择执行员工", CardTemplateOrange, mentionGuidance(aliases), "可直接发送命令。群聊中的普通闲聊会被忽略。")
}

func mentionGuidance(aliases []string) string {
	var sb strings.Builder
	sb.WriteString("请先 **@对应员工**，再写明任务需求。\n\n")
	sb.WriteString("**派发示例**\n")
	if len(aliases) > 0 {
		sb.WriteString(fmt.Sprintf("• `@%s 任务需求`\n", aliases[0]))
		sb.WriteString(fmt.Sprintf("• `/emp %s 任务需求`\n", aliases[0]))
	} else {
		sb.WriteString("• `@数字员工别名 任务需求`\n")
		sb.WriteString("• `/emp 别名 任务需求`\n")
	}
	sb.WriteString("• `EMP-xxxx 任务需求`\n\n")
	if len(aliases) > 0 {
		sb.WriteString("**当前可 @ 的员工别名：** ")
		for i, a := range aliases {
			if i > 0 {
				sb.WriteString("、")
			}
			sb.WriteString("`@" + a + "`")
		}
		sb.WriteString("\n\n")
	}
	sb.WriteString(commandHelpMarkdown())
	return sb.String()
}

// BuildNotAssignableCard 展示无法派单的原因和处理建议。
func BuildNotAssignableCard(employeeName string, err error) *Card {
	card := NewCard("任务派发", CardTemplateOrange, "暂不可派单", employeeName)
	card.Add(Markdown(fmt.Sprint(err)))
	card.Footer("请确认员工已启用，且绑定的工作站在线。")
	return card
}

func BuildWelcomeP2PCard(userName, openID, chatID string) *Card {
	card := NewCard("欢迎使用 AI Employee", CardTemplateBlue, "", "数字员工助手")
	card.Config.EnableForward = false
	card.Add(Markdown(fmt.Sprintf("你好，**%s**！\n\n输入 `@员工别名 任务需求` 即可派发任务。进度和结果会在任务卡片中更新。\n\n发送 `/list emp` 查看员工，发送 `/help` 查看命令。", userName)))
	card.Footer("用户 OpenID  " + openID + "\n单聊 Chat ID  " + chatID)
	return card
}

func BuildWelcomeGroupCard(chatName, chatID string) *Card {
	card := NewCard("数字员工助手已加入群聊", CardTemplateBlue, "", chatName)
	card.Add(Markdown("**在群里派发任务**\n先 @ 机器人，再写明员工和需求，例如 `@测试员 跑回归测试`。\n\n发送 `/help` 查看可用命令。"))
	card.Footer("群聊 Chat ID  " + chatID)
	return card
}

func BuildTestMessageCard(content string) *Card {
	if content == "" {
		content = "收到这张卡片，说明消息通道可用。\n\n**格式示例**　行内代码 `/help` · **加粗文字**"
	}
	card := NewCard("飞书通信测试", CardTemplateBlue, "", "AI Employee  ·  Markdown 2.0")
	card.Add(Markdown(content))
	card.Footer("发送时间  " + FormatCardTime(time.Now()))
	return card
}

// InquiryCardOption 选项配置
type InquiryCardOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
}

// BuildInquiryCard 选择型请示只允许使用预设选项，问答型额外显示输入表单。
func BuildInquiryCard(jobID, employeeName, inquiryID, message string, options []InquiryCardOption, allowText ...bool) *Card {
	input := len(allowText) > 0 && allowText[0]
	if employeeName == "" {
		employeeName = "AI 员工"
	}
	title, status, color := employeeName+" · 操作确认", "待确认", CardTemplateOrange
	if input {
		title, status, color = employeeName+" · 任务提问", "等待回答", CardTemplateBlue
	}
	card := NewCard(title, color, status, jobID+"  ·  "+FormatCardTime(time.Now()))
	card.Config.EnableForward = false
	card.Add(Markdown(message))
	for i, opt := range options {
		style := "default"
		id := strings.ToLower(opt.OptionID)
		if strings.Contains(id, "deny") || strings.Contains(id, "reject") || strings.Contains(opt.Name, "拒绝") || strings.Contains(opt.Name, "阻断") {
			style = "danger"
		} else if !input && (strings.Contains(id, "allow") || strings.Contains(opt.Name, "允许") || strings.Contains(opt.Name, "通过")) {
			style = "primary"
		}
		label := opt.Name
		if !input {
			label = fmt.Sprintf("%d. %s", i+1, label)
		}
		if len([]rune(label)) > 96 {
			card.Add(CardElement{"tag": "div", "text": CardTitle{Tag: "plain_text", Content: label}})
			label = fmt.Sprintf("选择第 %d 项", i+1)
		}
		card.Add(CallbackButton(label, style, CardElement{
			"action": "resolve_inquiry", "inquiry_id": inquiryID, "option_id": opt.OptionID,
			"option_name": opt.Name, "job_id": jobID,
		}))
	}
	if input {
		card.Add(answerForm(inquiryID, len(options) > 0))
	} else {
		footer := "仅任务发起者可确认  ·  " + inquiryID
		if len(options) > 0 {
			footer += "\n也可回复「" + inquiryID + " 1」选择第一项。"
		}
		card.Footer(footer)
	}
	return card
}

// BuildInquiryResolvedCard 展示操作结果，不再附带可重复执行的按钮。
func BuildInquiryResolvedCard(jobID, employeeName, inquiryID, chosenName, chosenBy, via string) *Card {
	card := NewCard("操作确认", CardTemplateGreen, "已处理", employeeName)
	card.Config.EnableForward = false
	card.Add(Markdown("**选择结果**\n" + chosenName))
	info := []string{jobID, inquiryID, FormatCardTime(time.Now())}
	if chosenBy != "" {
		info = append(info, "操作人 "+chosenBy)
	}
	if via != "" {
		info = append(info, via)
	}
	card.Footer(strings.Join(info, "  ·  "))
	return card
}
