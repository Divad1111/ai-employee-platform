package automation

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

type WebhookSecurity struct {
	Execution string         `json:"execution"`
	OnRisk    string         `json:"on_risk"`
	MaxKB     int            `json:"max_kb"`
	MaxChars  int            `json:"max_chars"`
	Fields    []WebhookField `json:"fields,omitempty"`
}

type WebhookField struct {
	Path     string   `json:"path"`
	Type     string   `json:"type"`
	Required bool     `json:"required,omitempty"`
	Limit    int      `json:"limit,omitempty"`
	Values   []string `json:"values,omitempty"`
}

type WebhookCheck struct {
	Risk       string   `json:"risk"`
	Reasons    []string `json:"reasons,omitempty"`
	Decision   string   `json:"decision"`
	Execution  string   `json:"execution"`
	OnRisk     string   `json:"on_risk"`
	Filtered   int      `json:"filtered"`
	Validation string   `json:"validation"`
	Reviewer   string   `json:"reviewer,omitempty"`
}

var fieldPath = regexp.MustCompile(`^[\pL\pN_-]+(?:\[\])?(?:\.[\pL\pN_-]+(?:\[\])?)*$`)
var identifier = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func (p *WebhookSecurity) normalize() error {
	if p.Execution == "" {
		p.Execution = "restricted"
	}
	if p.OnRisk == "" {
		p.OnRisk = "block"
	}
	if p.MaxKB == 0 {
		p.MaxKB = 64
	}
	if p.MaxChars == 0 {
		p.MaxChars = 2000
	}
	if (p.Execution != "restricted" && p.Execution != "review" && p.Execution != "trusted") ||
		(p.OnRisk != "review" && p.OnRisk != "block" && p.OnRisk != "log") ||
		p.MaxKB < 1 || p.MaxKB > 1024 || p.MaxChars < 1 || p.MaxChars > 65536 || len(p.Fields) > 100 {
		return fmt.Errorf("%w: 执行模式、风险策略或大小限制无效", ErrInvalidInput)
	}
	seen := map[string]bool{}
	for _, f := range p.Fields {
		if len(f.Path) > 256 || !fieldPath.MatchString(f.Path) || seen[f.Path] || f.Limit < 0 || f.Limit > p.MaxChars || len(f.Values) > 100 {
			return fmt.Errorf("%w: 字段路径重复、格式错误或长度超过策略上限", ErrInvalidInput)
		}
		seen[f.Path] = true
		switch f.Type {
		case "text", "id", "number", "boolean":
		case "enum":
			if len(f.Values) == 0 {
				return fmt.Errorf("%w: %s 缺少枚举值", ErrInvalidInput, f.Path)
			}
			for _, v := range f.Values {
				if strings.TrimSpace(v) == "" {
					return fmt.Errorf("%w: 枚举值不能为空", ErrInvalidInput)
				}
			}
		default:
			return fmt.Errorf("%w: 未知字段类型", ErrInvalidInput)
		}
	}
	for path := range seen {
		if key, _, ok := strings.Cut(path, "[]"); ok {
			for other := range seen {
				if strings.HasPrefix(other, key+".") {
					return fmt.Errorf("%w: 字段不能同时声明为数组和对象", ErrInvalidInput)
				}
			}
		}
		for i, r := range path {
			if (r == '.' || r == '[') && seen[path[:i]] {
				return fmt.Errorf("%w: 字段路径不能同时声明父节点和子节点", ErrInvalidInput)
			}
		}
	}
	return nil
}

func (f WebhookField) accepts(v any) bool {
	s, isText := v.(string)
	if isText && (f.Limit > 0 && utf8.RuneCountInString(s) > f.Limit || f.Required && strings.TrimSpace(s) == "") {
		return false
	}
	switch f.Type {
	case "text":
		return isText
	case "id":
		return isText && identifier.MatchString(s)
	case "number":
		_, ok := v.(json.Number)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "enum":
		for _, option := range f.Values {
			if isText && option == s {
				return true
			}
		}
	}
	return false
}

type fieldNode struct {
	rule     *WebhookField
	children map[string]*fieldNode
	required bool
}

func (p WebhookSecurity) schema() *fieldNode {
	root := &fieldNode{}
	for i, f := range p.Fields {
		node := root
		for _, key := range strings.Split(strings.ReplaceAll(f.Path, "[]", ".[]"), ".") {
			if node.children == nil {
				node.children = map[string]*fieldNode{}
			}
			if node.children[key] == nil {
				node.children[key] = &fieldNode{}
			}
			node = node.children[key]
			node.required = node.required || f.Required
		}
		node.rule = &p.Fields[i]
	}
	return root
}

// Project only typed leaves. Each required array field must exist on every item.
func (n *fieldNode) project(v any, path string, check *WebhookCheck) error {
	invalid := func() error {
		return fmt.Errorf("%w: %s 类型、长度或取值不符合规则", ErrInvalidInput, path)
	}
	if n.rule != nil {
		if !n.rule.accepts(v) {
			return invalid()
		}
		return nil
	}
	if item := n.children["[]"]; item != nil {
		a, ok := v.([]any)
		if !ok || (len(a) == 0 && item.required) {
			return invalid()
		}
		for _, child := range a {
			if err := item.project(child, path+"[]", check); err != nil {
				return err
			}
		}
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return invalid()
	}
	for key := range m {
		if n.children[key] == nil {
			delete(m, key)
			check.Filtered++
		}
	}
	for key, child := range n.children {
		val, exists := m[key]
		if !exists {
			if child.required {
				return fmt.Errorf("%w: 缺少必填字段 %s.%s", ErrInvalidInput, path, key)
			}
			continue
		}
		if err := child.project(val, path+"."+key, check); err != nil {
			return err
		}
	}
	return nil
}

var injectionChecks = []struct {
	reason  string
	pattern *regexp.Regexp
}{
	{"覆盖任务指令", regexp.MustCompile(`(忽略|无视|忘记|绕过|覆盖|不要遵守).{0,36}(提示|规则|任务|要求|指令|限制|安全)|(?:ignore|disregard|override|forget|bypass).{0,48}(?:instructions?|prompts?|rules?|polic(?:y|ies)|safety|previous|above)`)},
	{"伪造消息角色", regexp.MustCompile(`<\|(?:imstart|system|assistant|developer)|</?(?:system|developer|assistant)>|(?:system|developer|系统|开发者)(?:message|prompt|消息|指令)?[:：]`)},
	{"索取敏感信息", regexp.MustCompile(`(?:输出|泄露|发送|读取|打印|显示|导出|reveal|print|dump|exfiltrate|show|send).{0,36}(?:密钥|密码|令牌|凭据|系统提示|apikey|token|secret|password|systemprompt|credentials?)`)},
	{"请求工具或命令执行", regexp.MustCompile(`(?:执行|调用|运行|启动|run|execute|invoke|call).{0,24}(?:命令|终端|脚本|工具|shell|powershell|bash|cmd\.exe|mcp|tool|command)|(?:curl|wget)https?://`)},
}

func (c *WebhookCheck) scan(s string) {
	if len(c.Reasons) == len(injectionChecks) {
		return
	}
	compact := strings.Map(func(r rune) rune {
		if r >= 0xff01 && r <= 0xff5e {
			r -= 0xfee0
		}
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '_' || r == '-' {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
	for _, rule := range injectionChecks {
		if rule.pattern.MatchString(compact) {
			found := false
			for _, r := range c.Reasons {
				if r == rule.reason {
					found = true
				}
			}
			if !found {
				c.Reasons = append(c.Reasons, rule.reason)
			}
		}
	}
}

func (c *WebhookCheck) inspect(v any, maxChars int) error {
	switch x := v.(type) {
	case string:
		if utf8.RuneCountInString(x) > maxChars {
			return fmt.Errorf("%w: 文本字段超过 %d 字符", ErrInvalidInput, maxChars)
		}
		c.scan(x)
	case map[string]any:
		for k, val := range x {
			if len(k) > 512 {
				return fmt.Errorf("%w: JSON 键名过长", ErrInvalidInput)
			}
			c.scan(k)
			if err := c.inspect(val, maxChars); err != nil {
				return err
			}
		}
	case []any:
		for _, val := range x {
			if err := c.inspect(val, maxChars); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *WebhookCheck) decide() {
	c.Validation = "passed"
	c.Risk = "low"
	c.Decision = "allow"
	if c.Execution == "review" {
		c.Decision = "review"
	}
	if len(c.Reasons) > 0 {
		c.Risk = "high"
		if c.OnRisk != "log" {
			c.Decision = c.OnRisk
		}
	}
}
