package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type JiraSettings struct {
	Site       string `json:"site"`
	Configured bool   `json:"configured"`
}

func (s *Service) JiraSettings(ctx context.Context, owner string) (JiraSettings, error) {
	p, err := s.Profile(ctx, owner)
	if err != nil {
		return JiraSettings{}, err
	}
	c, err := s.credentials(ctx, p)
	if err != nil {
		return JiraSettings{}, err
	}
	site := jiraSite(p.JiraURL)
	if site == "" {
		// A routing binding can suggest a site, never authorize sending a PAT to it.
		route, err := s.JiraRoute(ctx, owner)
		return JiraSettings{Site: route.Site}, err
	}
	return JiraSettings{Site: site, Configured: c.JiraToken != ""}, nil
}

func (s *Service) SetJiraSettings(ctx context.Context, owner, site, token string) error {
	if err := s.active(ctx, owner); err != nil {
		return err
	}
	site = jiraSite(site)
	if err := validateBaseURL(site); err != nil {
		return err
	}
	token = strings.TrimSpace(token)
	if token == "" || strings.EqualFold(token, "Bearer") || strings.IndexFunc(token, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return errors.New("请填写 Jira 个人访问令牌，不要包含 Bearer 前缀或空格")
	}
	unlock, err := s.lock(ctx, "identity:"+owner, time.Minute)
	if err != nil {
		return err
	}
	defer unlock()
	p, err := s.Profile(ctx, owner)
	if err != nil {
		return err
	}
	c, err := s.credentials(ctx, p)
	if err != nil {
		return err
	}
	p.JiraURL, p.JiraAuth, c.JiraToken = site, "pat", token
	return s.saveProfile(ctx, p, &c)
}

type JiraIssue struct {
	Key      string `json:"key"`
	URL      string `json:"jira_url"`
	Summary  string `json:"summary"`
	Type     string `json:"issue_type"`
	Status   string `json:"status"`
	Priority string `json:"priority"`
	Project  string `json:"project"`
	Assignee string `json:"assignee"`
	Updated  string `json:"updated"`
}

type JiraPage struct {
	Items []JiraIssue `json:"items"`
	Total int         `json:"total"`
}

func (s *Service) jiraConnection(ctx context.Context, owner string) (string, string, error) {
	p, err := s.Profile(ctx, owner)
	if err != nil {
		return "", "", err
	}
	c, err := s.credentials(ctx, p)
	if err != nil {
		return "", "", err
	}
	site := jiraSite(p.JiraURL)
	if validateBaseURL(site) != nil || c.JiraToken == "" {
		return "", "", errors.New("请先配置 Jira 站点和个人访问令牌")
	}
	return site, c.JiraToken, nil
}

type JiraFilter struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Keep only names and IDs. Jira resolves "filter = ID" at search time, including
// any changes to a shared filter since the page was opened.
func (s *Service) JiraFilters(ctx context.Context, owner string) ([]JiraFilter, error) {
	site, token, err := s.jiraConnection(ctx, owner)
	if err != nil {
		return nil, err
	}
	type entry struct {
		ID   json.Number
		Name string
	}
	var favourites, mine []entry
	if err := s.jiraRequest(ctx, site, token, "filter/favourite", nil, &favourites); err != nil {
		return nil, err
	}
	// Some Jira editions also list non-favourite filters created by this user.
	// Older Server/DC installations only expose the favourite list.
	status, err := s.requestJSON(ctx, http.MethodGet, site+"/rest/api/2/filter/my", token, nil, nil, &mine)
	if status != http.StatusOK || err != nil {
		mine = nil
	}
	items := make([]JiraFilter, 0, len(favourites)+len(mine))
	seen := make(map[string]bool)
	for _, f := range append(favourites, mine...) {
		id, name := f.ID.String(), strings.TrimSpace(f.Name)
		if n, err := strconv.ParseUint(id, 10, 64); err != nil || n == 0 || name == "" || seen[id] {
			continue
		}
		seen[id] = true
		items = append(items, JiraFilter{ID: id, Name: name})
	}
	return items, nil
}

func (s *Service) jiraRequest(ctx context.Context, site, token, path string, body, out any) error {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	status, err := s.requestJSON(ctx, method, site+"/rest/api/2/"+path, token, nil, body, out)
	if status == 0 && err != nil {
		return err
	}
	switch status {
	case 400:
		return errors.New("Jira 查询失败，请检查 JQL 语法、字段和项目权限")
	case 401, 403:
		return errors.New("Jira 拒绝访问，请检查个人访问令牌和项目权限")
	}
	if status != http.StatusOK || err != nil {
		return fmt.Errorf("Jira 响应异常（HTTP %d），请检查站点地址", status)
	}
	return nil
}

// SG-tapd-缺陷 intentionally participates in both branches of the SG filter.
const defaultJiraJQL = `project = SG AND (
  (issuetype IN ("Bug", "子bug", "SG-子缺陷", "SG-tapd-缺陷")
   AND status NOT IN ("关闭", "已完成", "验收通过", "挂起", "待测试", "BUG关闭", "转【优化】", "已解决"))
  OR (status NOT IN ("测试中", "待测试", "挂起", "关闭", "已完成")
      AND issuetype NOT IN ("Bug", "子bug", "SG-子缺陷"))
) AND assignee = currentUser()
ORDER BY updated DESC, key ASC`

// JiraSearch is an on-demand personal query, independent of collector scans and snapshots.
func (s *Service) JiraSearch(ctx context.Context, owner, jql string, start int) (JiraPage, error) {
	var page JiraPage
	if start < 0 || len(jql) > 16384 {
		return page, errors.New("JQL 过长或分页参数无效")
	}
	site, token, err := s.jiraConnection(ctx, owner)
	if err != nil {
		return page, err
	}
	jql = strings.TrimSpace(jql)
	if jql == "" {
		jql = defaultJiraJQL
	}
	body := map[string]any{
		"jql": jql, "startAt": start, "maxResults": 30,
		"fields": []string{"summary", "issuetype", "status", "priority", "project", "assignee", "updated"},
	}
	var result struct {
		Total  int
		Issues []struct {
			Key    string
			Fields struct {
				Summary, Updated                     string
				IssueType, Status, Priority, Project struct{ Name string }
				Assignee                             struct{ DisplayName string }
			}
		}
	}
	if err := s.jiraRequest(ctx, site, token, "search", body, &result); err != nil {
		return page, err
	}
	if result.Issues == nil {
		return page, errors.New("Jira 未返回工单列表，请检查站点地址")
	}
	page.Total = result.Total
	page.Items = make([]JiraIssue, 0, len(result.Issues))
	for _, issue := range result.Issues {
		if !validIssueKey(issue.Key) {
			return JiraPage{}, errors.New("Jira 返回了无效的工单编号")
		}
		f := issue.Fields
		page.Items = append(page.Items, JiraIssue{
			Key: issue.Key, URL: site + "/browse/" + issue.Key, Summary: f.Summary,
			Type: f.IssueType.Name, Status: f.Status.Name, Priority: f.Priority.Name,
			Project: f.Project.Name, Assignee: f.Assignee.DisplayName, Updated: f.Updated,
		})
	}
	return page, nil
}

func validIssueKey(key string) bool {
	return key != "" && len(key) <= 100 && jiraIssueKey.FindString(key) == key
}

// Re-read with the caller's PAT so arbitrary browser-supplied URLs cannot be dispatched.
func (s *Service) JiraIssue(ctx context.Context, owner, key string) (JiraIssue, error) {
	if !validIssueKey(key) {
		return JiraIssue{}, errors.New("无效的 Jira 工单编号")
	}
	page, err := s.JiraSearch(ctx, owner, "key = "+key, 0)
	if err != nil {
		return JiraIssue{}, err
	}
	if len(page.Items) != 1 || page.Items[0].Key != key {
		return JiraIssue{}, errors.New("工单已变更或无权访问，请刷新列表")
	}
	return page.Items[0], nil
}
