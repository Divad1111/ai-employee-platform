package collector

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/sergi/go-diff/diffmatchpatch"
)

type notificationSpan struct {
	Tag   string   `json:"tag"`
	Text  string   `json:"text"`
	Style []string `json:"style,omitempty"`
	Href  string   `json:"href,omitempty"`
}

type notificationBody [][]notificationSpan

func plainLine(value string) []notificationSpan {
	return []notificationSpan{{Tag: "text", Text: value}}
}

// Equal runs shared by nearby edits appear only once. All offsets count Unicode code points.
func wikiContentChanges(old, next string) notificationBody {
	const contextChars, maxEdits, maxEditChars = 20, 8, 240
	diffs := diffmatchpatch.New().DiffMain(old, next, true)
	var body notificationBody
	var line []notificationSpan
	edits := 0
	add := func(value string) {
		line = append(line, notificationSpan{Tag: "text", Text: value})
	}
	for i, d := range diffs {
		chars := []rune(d.Text)
		if d.Type == diffmatchpatch.DiffEqual {
			switch {
			case i == 0 && len(chars) > contextChars:
				add("…" + string(chars[len(chars)-contextChars:]))
			case i == len(diffs)-1 && len(chars) > contextChars:
				add(string(chars[:contextChars]) + "…")
			case len(chars) > 2*contextChars:
				add(string(chars[:contextChars]) + "…")
				body = append(body, line)
				line = plainLine("…" + string(chars[len(chars)-contextChars:]))
			default:
				add(d.Text)
			}
			continue
		}
		if edits == maxEdits {
			// A trailing partial context would point at an undisplayed edit.
			if hasEdit(line) {
				body = append(body, line)
			}
			return append(body, plainLine("…（更多变更见文档）"))
		}
		edits++
		style := "bold"
		if d.Type == diffmatchpatch.DiffDelete {
			style = "lineThrough"
		}
		fragment := string(chars[:min(len(chars), maxEditChars)])
		if strings.TrimSpace(fragment) == "" {
			fragment = strconv.Quote(fragment)
		}
		line = append(line, notificationSpan{Tag: "text", Text: fragment, Style: []string{style}})
		if len(chars) > maxEditChars {
			add("…（已截断）")
		}
	}
	if edits > 0 {
		body = append(body, line)
	}
	return body
}

func hasEdit(line []notificationSpan) bool {
	for _, span := range line {
		if len(span.Style) > 0 {
			return true
		}
	}
	return false
}

func (body notificationBody) text() string {
	var out strings.Builder
	for i, line := range body {
		if i > 0 {
			out.WriteByte('\n')
		}
		for _, span := range line {
			out.WriteString(span.Text)
		}
	}
	return out.String()
}

// Feishu custom webhooks ignore post text styles. Use card Markdown there and
// structured post elements for the user-authenticated chat API.
func (body notificationBody) payload(webhook bool) (string, any) {
	for _, line := range body {
		if hasEdit(line) {
			if webhook {
				card := feishu.NewCard("工作采集中心", feishu.CardTemplateTurquoise, "内容变更", "绿色加粗为新增，红色删除线为移除")
				// cardMarkdown 已对原文转义，保留生成的差异色和链接。
				card.Add(feishu.CardElement{"tag": "markdown", "content": body.cardMarkdown()})
				return "interactive", card
			}
			return "post", map[string]any{"zh_cn": map[string]any{"content": body}}
		}
	}
	return "text", map[string]string{"text": body.text()}
}

func escapeCardText(value string) string {
	var out strings.Builder
	for _, r := range value {
		if strings.ContainsRune("&<>~!*_[]()#|\\`", r) {
			fmt.Fprintf(&out, "&#%d;", r)
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func (body notificationBody) cardMarkdown() string {
	var out strings.Builder
	for i, line := range body {
		if i > 0 {
			out.WriteByte('\n')
		}
		for _, span := range line {
			value := escapeCardText(span.Text)
			if len(span.Style) > 0 {
				// Color also identifies edits at punctuation and line boundaries.
				if span.Style[0] == "bold" {
					value = "<font color='green'> **" + value + "** </font>"
				} else {
					value = "<font color='red'> ~~" + value + "~~ </font>"
				}
			} else if u, err := url.Parse(span.Href); span.Tag == "a" && err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
				href := strings.NewReplacer("(", "%28", ")", "%29").Replace(u.String())
				value = "[" + value + "](" + href + ")"
			}
			out.WriteString(value)
		}
	}
	return out.String()
}
