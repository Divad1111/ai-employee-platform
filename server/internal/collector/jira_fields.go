package collector

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

func jiraAssigneeNames(assignee map[string]any) []string {
	return []string{text(assignee, "name"), text(assignee, "accountId"), text(assignee, "displayName")}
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
