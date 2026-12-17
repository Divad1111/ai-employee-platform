package collector

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
)

var (
	ErrJiraInput   = errors.New("无效的 Jira 变更消息")
	ErrJiraForward = errors.New("飞书未确认接收，请由发送方重试")
	ErrJiraPolling = errors.New("Jira 已改为 Webhook 直转，不再支持采集")
)

type jiraIdentity struct {
	Name      string `json:"name"`
	AccountID string `json:"accountId"`
	Key       string `json:"key"`
}
type JiraRoute struct {
	Site    string `json:"site"`
	Account string `json:"account"`
}

func jiraSite(raw string) string {
	u, e := url.Parse(strings.TrimSpace(raw))
	if e != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	u.Host = strings.ToLower(u.Host)
	return strings.TrimRight(u.String(), "/")
}

// Only collector MCP writers may change bindings through the management API.
// Personal profile edits cannot claim a different Jira account.
func (s *Service) SetJiraRoute(ctx context.Context, owner string, in JiraRoute) error {
	if e := s.active(ctx, owner); e != nil {
		return e
	}
	if in.Site == "" && in.Account == "" {
		return s.Store.Delete(ctx, owner, "jira_route", "self")
	}
	in.Site = jiraSite(in.Site)
	in.Account = strings.TrimSpace(in.Account)
	if in.Site == "" || len(in.Site) > 1024 || in.Account == "" || len(in.Account) > 256 {
		return errors.New("请填写有效 Jira 站点及账号")
	}
	release, e := s.lock(ctx, "jira-route:"+digest([]string{in.Site, in.Account}), time.Minute)
	if e != nil {
		return e
	}
	defer release()
	rows, e := s.Store.List(ctx, "*", "jira_route")
	if e != nil {
		return e
	}
	for _, r := range rows {
		var other JiraRoute
		if r.Owner != owner && json.Unmarshal(r.Body, &other) == nil && jiraSite(other.Site) == in.Site && other.Account == in.Account {
			return errors.New("该 Jira 账号已绑定其他用户")
		}
	}
	return s.Store.Commit(ctx, []Record{record(owner, "jira_route", "self", in)})
}
func (s *Service) JiraRoute(ctx context.Context, owner string) (JiraRoute, error) {
	r, e := load[JiraRoute](ctx, s.Store, owner, "jira_route", "self")
	if errors.Is(e, ErrNotFound) {
		return JiraRoute{}, nil
	}
	return r, e
}

type jiraPush struct {
	Site     string   `json:"site"`
	Accounts []string `json:"assignees"`
	Message  string   `json:"message"`
	Text     string   `json:"text"`
	Event    string   `json:"webhookEvent"`
	User     struct {
		DisplayName string `json:"displayName"`
	} `json:"user"`
	Issue struct {
		Key    string `json:"key"`
		Self   string `json:"self"`
		Fields struct {
			Assignee jiraIdentity `json:"assignee"`
			Summary  string       `json:"summary"`
			Status   struct {
				Name string `json:"name"`
			} `json:"status"`
		} `json:"fields"`
	} `json:"issue"`
	Changelog struct {
		Items []struct {
			Field string `json:"field"`
			From  string `json:"fromString"`
			To    string `json:"toString"`
		} `json:"items"`
	} `json:"changelog"`
	Comment struct {
		Body json.RawMessage `json:"body"`
	} `json:"comment"`
}

func (j jiraPush) render() string {
	for _, v := range []string{j.Message, j.Text} {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	key := strings.TrimSpace(j.Issue.Key)
	if key == "" {
		return ""
	}
	action := map[string]string{"jira:issue_created": "新建", "jira:issue_updated": "更新", "jira:issue_deleted": "删除", "comment_created": "新增评论", "comment_updated": "修改评论", "comment_deleted": "删除评论"}[j.Event]
	if action == "" {
		action = "变更"
	}
	lines := []string{"Jira " + action + " · " + key + " " + j.Issue.Fields.Summary}
	if j.User.DisplayName != "" {
		lines = append(lines, "操作人 "+j.User.DisplayName)
	}
	for _, c := range j.Changelog.Items {
		if c.Field == "" {
			continue
		}
		line := c.Field
		if c.From != "" || c.To != "" {
			line += "  " + valueOr(c.From, "空") + " → " + valueOr(c.To, "空")
		}
		lines = append(lines, line)
	}
	if len(j.Changelog.Items) == 0 && j.Issue.Fields.Status.Name != "" {
		lines = append(lines, "状态 "+j.Issue.Fields.Status.Name)
	}
	var comment string
	if json.Unmarshal(j.Comment.Body, &comment) == nil && comment != "" {
		lines = append(lines, comment)
	}
	return strings.Join(lines, "\n")
}

// Forward synchronously. There is deliberately no outbox, deduplication
// record, request trace, event, snapshot, or callback to Jira. Return only
// fixed errors so that upstream responses cannot expose the message.
func (s *Service) deliverJira(ctx context.Context, body []byte) (int, error) {
	var j jiraPush
	if json.Unmarshal(body, &j) != nil {
		return 0, ErrJiraInput
	}
	msg := j.render()
	if msg == "" || len(msg) > 16000 || len(j.Accounts) > 50 {
		return 0, ErrJiraInput
	}
	site := jiraSite(j.Site)
	if j.Issue.Self != "" {
		base, _, found := strings.Cut(j.Issue.Self, "/rest/api/")
		actual := jiraSite(base)
		if !found || actual == "" || j.Site != "" && actual != site {
			return 0, ErrJiraInput
		}
		site = actual
	}
	if site == "" {
		return 0, ErrJiraInput
	}
	a := j.Issue.Fields.Assignee
	names := map[string]bool{}
	for _, name := range append(j.Accounts, a.AccountID, a.Name, a.Key) {
		if name = strings.TrimSpace(name); name != "" {
			names[name] = true
		}
	}
	if len(names) == 0 {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	rows, err := s.Store.List(ctx, "*", "jira_route")
	if err != nil {
		return 0, ErrJiraForward
	}
	sent := 0
	seen := map[string]bool{}
	var failure error
	for _, row := range rows {
		var r JiraRoute
		if json.Unmarshal(row.Body, &r) != nil || jiraSite(r.Site) != site || !names[r.Account] || seen[row.Owner] {
			continue
		}
		owner := row.Owner
		seen[owner] = true
		if s.active(ctx, owner) != nil {
			continue
		}
		p, e := s.Profile(ctx, owner)
		if e != nil || p.UserID != owner {
			failure = ErrJiraForward
			continue
		}
		if !p.NotifyEnabled {
			continue
		}
		c, e := s.credentials(ctx, p)
		if e != nil || c.BotWebhook == "" && p.NotifyChatID == "" {
			failure = ErrJiraForward
			continue
		}
		if _, e = s.sendNotification(ctx, owner, p, c, notificationBody{plainLine(msg)}, randomID()); e != nil {
			failure = ErrJiraForward
			continue
		}
		sent++
	}
	return sent, failure
}
