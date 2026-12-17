package collector

import (
	"sort"
	"strings"
	"time"
)

func jiraTime(value string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999-0700"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed
		}
	}
	return time.Time{}
}

func notificationTime(at time.Time, timezone string) string {
	zone, err := time.LoadLocation(timezone)
	if timezone == "" || err != nil {
		zone = time.FixedZone("CST", 8*3600)
	}
	return at.In(zone).Format(time.RFC3339Nano)
}

func jiraPreview(value string, limit int) string {
	value = strings.TrimSpace(value)
	if chars := []rune(value); len(chars) > limit {
		return string(chars[:limit]) + "…（完整内容见 Jira）"
	}
	return value
}

func formatNewJiraNotification(e Event, p Profile) string {
	fields := e.Item.Fields
	at := jiraTime(text(fields, "created"))
	if at.IsZero() {
		at = e.At
	}
	return strings.Join([]string{
		"[JIRA] " + valueOr(e.Item.Title, e.Item.ExternalID),
		"类型: 新增",
		"描述: " + valueOr(jiraPreview(jiraNotificationValue(fields["description"]), 500), "(空)"),
		"时间: " + notificationTime(at, p.Timezone),
		"负责人: " + valueOr(jiraNotificationValue(fields["assignee"]), "未分配"),
		"链接: " + e.Item.URL,
	}, "\n")
}

func isJiraComment(change FieldChange) bool {
	return strings.EqualFold(change.FieldID, "comment") || strings.EqualFold(change.Field, "comment")
}

func jiraCommentChanges(history []JiraHistory, since time.Time) ([]FieldChange, time.Time) {
	var changes []FieldChange
	var latest time.Time
	for _, entry := range history {
		if !entry.At.After(since) {
			continue
		}
		for _, change := range entry.Changes {
			if !isJiraComment(change) || change.Old == change.New {
				continue
			}
			label := "编辑评论"
			switch {
			case change.New == "":
				label = "删除评论"
			case change.Old == "":
				label = "新增评论"
			}
			changes = append(changes, FieldChange{Field: label, FieldID: "comment", New: jiraPreview(change.New, 180), Actor: valueOr(change.Actor, entry.Actor)})
			if entry.At.After(latest) {
				latest = entry.At
			}
		}
	}
	return changes, latest
}

// Show each related Jira issue once, and only list the properties that changed.
func jiraReferenceChanges(field string, before, after any) []FieldChange {
	type reference struct {
		issue    map[string]any
		relation string
	}
	read := func(value any) map[string]reference {
		values := array(value)
		if field == "parent" {
			values = []any{value}
		}
		refs := map[string]reference{}
		for _, value := range values {
			issue := object(value)
			id, relation := text(issue, "key"), ""
			if field == "issuelinks" {
				link := issue
				direction := "inward"
				if link["outwardIssue"] != nil {
					direction = "outward"
				}
				issue = object(link[direction+"Issue"])
				id = valueOr(text(link, "id"), text(issue, "key"))
				relation = text(object(link["type"]), direction)
			}
			if id != "" && text(issue, "key") != "" {
				refs[id] = reference{issue: issue, relation: relation}
			}
		}
		return refs
	}
	old, next := read(before), read(after)
	ids := make([]string, 0, len(old)+len(next))
	for id := range old {
		ids = append(ids, id)
	}
	for id := range next {
		if _, exists := old[id]; !exists {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	label := map[string]string{"subtasks": "子任务", "issuelinks": "关联事项", "parent": "父任务"}[field]
	var changes []FieldChange
	for _, id := range ids {
		a, b := old[id], next[id]
		key := valueOr(text(b.issue, "key"), text(a.issue, "key"))
		if a.issue == nil || b.issue == nil {
			changes = append(changes, FieldChange{Field: label, FieldID: field, Old: text(a.issue, "key"), New: text(b.issue, "key")})
			continue
		}
		labelWithKey := label + " " + key
		if a.relation != b.relation {
			changes = append(changes, FieldChange{Field: labelWithKey + " · 关系", FieldID: field, Old: a.relation, New: b.relation})
		}
		for _, property := range []struct{ key, label string }{{"summary", "标题"}, {"status", "状态"}, {"assignee", "负责人"}, {"priority", "优先级"}} {
			oldValue := jiraNotificationValue(object(a.issue["fields"])[property.key])
			newValue := jiraNotificationValue(object(b.issue["fields"])[property.key])
			if oldValue != newValue {
				changes = append(changes, FieldChange{Field: labelWithKey + " · " + property.label, FieldID: field, Old: oldValue, New: newValue})
			}
		}
	}
	return changes
}
