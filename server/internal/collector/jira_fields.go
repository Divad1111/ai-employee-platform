package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

func jiraAssigneeNames(assignee map[string]any) []string {
	return []string{text(assignee, "name"), text(assignee, "accountId"), text(assignee, "displayName")}
}

// Query only previously observed keys, on the same site and using the same
// user's credentials. Results explain exits but never enter the live snapshot.
func (s *Service) fetchJiraExits(ctx context.Context, target Target, p Profile, before, after map[string]Item, since time.Time) (map[string]Item, error) {
	ids := make([]string, 0)
	wanted := map[string]string{}
	base := strings.TrimRight(p.JiraURL, "/") + "/browse/"
	for id, item := range before {
		if _, exists := after[id]; exists {
			continue
		}
		key := item.ExternalID
		if key == "" || jiraIssueKey.FindString(key) != key || item.URL != base+key {
			continue
		}
		ids = append(ids, key)
		wanted[key] = id
	}
	sort.Strings(ids)
	verified := make(map[string]Item)
	for len(ids) > 0 {
		batch := ids[:min(50, len(ids))]
		ids = ids[len(batch):]
		lookup := target
		lookup.Config = map[string]any{}
		for key, value := range target.Config {
			lookup.Config[key] = value
		}
		lookup.Config["jql"] = `key in ("` + strings.Join(batch, `","`) + `")`
		lookup.Config["only_mine"] = false
		lookup.Config["incremental"] = false
		result, err := s.fetchJira(ctx, lookup, p, since)
		if err != nil {
			return nil, fmt.Errorf("退出监听范围的 Jira 事项核实失败: %w", err)
		}
		for _, item := range result.Items {
			if id, ok := wanted[item.ExternalID]; ok {
				verified[id] = item
			}
		}
	}
	return verified, nil
}

func jiraComparableRawFields(fields map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range fields {
		if key == "lastViewed" || key == "watches" || key == "votes" {
			continue
		}
		out[key] = jiraComparableValue(value)
	}
	return out
}

// Render source values without leaking Java object dumps. Referenced issues
// include their status, rather than collapsing all nested changes to a key.
func jiraNotificationValue(value any) string {
	if raw, ok := value.(string); ok && (strings.Contains(raw, "com.atlassian.jira.plugin.devstatus.") || strings.Contains(raw, "devSummaryJson=")) {
		data, ok := jiraComparableValue(raw).(map[string]any)
		if !ok {
			return "开发状态信息（内部对象内容已隐藏）"
		}
		summary := object(data["summary"])
		parts := []string{}
		labels := map[string]string{"repository": "提交", "branch": "分支", "pullrequest": "合并请求", "build": "构建", "review": "评审", "deployment-environment": "部署"}
		for _, key := range []string{"repository", "branch", "pullrequest", "build", "review", "deployment-environment"} {
			overall := object(object(summary[key])["overall"])
			if len(overall) == 0 {
				continue
			}
			values := []string{}
			for _, field := range []string{"count", "state", "stateCount", "successfulBuildCount", "failedBuildCount", "lastUpdated"} {
				if overall[field] != nil {
					values = append(values, field+"="+notificationValue(overall[field]))
				}
			}
			parts = append(parts, labels[key]+"（"+strings.Join(values, "，")+"）")
		}
		if len(parts) == 0 {
			return "开发状态摘要已更新（内部对象内容已隐藏）"
		}
		return strings.Join(parts, "；")
	}
	if items, ok := value.([]any); ok {
		parts := []string{}
		for _, item := range items {
			parts = append(parts, jiraNotificationValue(item))
		}
		sort.Strings(parts)
		return strings.Join(parts, "；")
	}
	if item, ok := value.(map[string]any); ok && text(item, "key") != "" && len(object(item["fields"])) > 0 {
		fields := object(item["fields"])
		parts := []string{text(item, "key")}
		if title := text(fields, "summary"); title != "" {
			parts = append(parts, title)
		}
		for _, key := range []string{"status", "assignee", "priority"} {
			label := map[string]string{"status": "状态", "assignee": "负责人", "priority": "优先级"}[key]
			if fields[key] != nil {
				parts = append(parts, fmt.Sprintf("%s: %s", label, notificationValue(fields[key])))
			}
		}
		return strings.Join(parts, " · ")
	}
	return notificationValue(value)
}

var jiraBeanAddress = regexp.MustCompile(`(com\.atlassian\.jira\.[A-Za-z0-9_.$]+)@[0-9a-fA-F]+`)

// Normalize both stored and fetched values: old snapshots remain useful, and
// volatile Java object identities must not generate business change events.
func jiraComparableValue(value any) any {
	s, ok := value.(string)
	if !ok || !strings.Contains(s, "com.atlassian.jira.plugin.devstatus.") {
		return value
	}
	if i := strings.Index(s, "devSummaryJson="); i >= 0 {
		var payload map[string]any
		decoder := json.NewDecoder(strings.NewReader(s[i+len("devSummaryJson="):]))
		if decoder.Decode(&payload) == nil {
			if cached, ok := payload["cachedValue"]; ok {
				return cached
			}
		}
	}
	return jiraBeanAddress.ReplaceAllString(s, "$1")
}
