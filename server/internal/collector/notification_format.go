package collector

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Presentation metadata never participates in snapshot comparison.
type SheetMetadata struct {
	Name         string            `json:"name"`
	Cells        map[string]string `json:"cells"`
	Columns      []string          `json:"columns"`
	NotifyFields []string          `json:"notify_fields"`
}
type FieldChange struct {
	Field   string `json:"field"`
	FieldID string `json:"field_id,omitempty"`
	Cell    string `json:"cell,omitempty"`
	Old     string `json:"old"`
	New     string `json:"new"`
	Actor   string `json:"actor,omitempty"`
}
type JiraHistory struct {
	At      time.Time     `json:"at"`
	Actor   string        `json:"actor"`
	Changes []FieldChange `json:"changes"`
}

var rangeOrigin = regexp.MustCompile(`^([A-Z]+)([0-9]+):`)
var jiraIssueKey = regexp.MustCompile(`\b[A-Z][A-Z0-9_]*-[0-9]+\b`)

func sheetMetadata(region string, rowOffset int, labels []string, name string, notify []string) *SheetMetadata {
	col, row := 1, 1
	if m := rangeOrigin.FindStringSubmatch(region); m != nil {
		col = 0
		for _, c := range m[1] {
			col = col*26 + int(c-'A'+1)
		}
		row, _ = strconv.Atoi(m[2])
	}
	m := &SheetMetadata{Name: name, Cells: map[string]string{}, Columns: labels, NotifyFields: notify}
	for i, label := range labels {
		if label == "" {
			continue
		}
		x, letters := col+i, ""
		for x > 0 {
			x--
			letters = string(rune('A'+x%26)) + letters
			x /= 26
		}
		m.Cells[label] = letters + strconv.Itoa(row+rowOffset)
	}
	return m
}

func jiraHistories(issue map[string]any, since time.Time) []JiraHistory {
	out := []JiraHistory{}
	for _, raw := range array(object(issue["changelog"])["histories"]) {
		h := object(raw)
		at := jiraTime(text(h, "created"))
		if at.IsZero() || !at.After(since) {
			continue
		}
		author := object(h["author"])
		entry := JiraHistory{At: at, Actor: valueOr(text(author, "displayName"), text(author, "name"))}
		for _, raw := range array(h["items"]) {
			c := object(raw)
			entry.Changes = append(entry.Changes, FieldChange{Field: text(c, "field"), FieldID: text(c, "fieldId"), Old: valueOr(text(c, "fromString"), text(c, "from")), New: valueOr(text(c, "toString"), text(c, "to")), Actor: entry.Actor})
		}
		out = append(out, entry)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

func notificationValue(value any) string {
	if value == nil {
		return ""
	}
	if m, ok := value.(map[string]any); ok {
		for _, key := range []string{"displayName", "name", "value", "text", "key"} {
			if m[key] != nil {
				return notificationValue(m[key])
			}
		}
		b, _ := json.Marshal(m)
		return string(b)
	}
	if a, ok := value.([]any); ok {
		parts := []string{}
		for _, v := range a {
			parts = append(parts, notificationValue(v))
		}
		return strings.Join(parts, "、")
	}
	return cellText(value)
}

func enrichEventChanges(e *Event, previous Item, since time.Time) {
	if e.Item.Source == "jira" && e.Kind == "created" {
		return
	}
	if e.Kind == "removed" {
		// Falling out of a query is not evidence that source fields were cleared.
		e.Actor = ""
		e.ChangeDetails = []FieldChange{{Field: "监听范围", Old: "此前在监听范围内", New: "本次查询未返回（不代表原记录已删除或字段已清空）"}}
		return
	}
	before, after := previous.Fields, e.Item.Fields
	if e.Kind == "created" {
		before = nil
	}
	keys := changed(before, after)
	if e.Item.Source == "jira" {
		// Stored events retain raw Before fields, not a full previous Item.
		// Compare those fields directly; missing Item.ID must not imply a baseline.
		keys = changed(jiraComparableRawFields(before), jiraComparableRawFields(after))
	}
	if m := e.Item.Sheet; m != nil {
		order := map[string]int{}
		for i, k := range m.Columns {
			order[k] = i + 1
		}
		sort.SliceStable(keys, func(i, j int) bool { return order[keys[i]] < order[keys[j]] })
	}
	actors := []string{}
	latest := time.Time{}
	allAttributed := true
	for _, key := range keys {
		if _, a := before[key]; !a {
			if _, b := after[key]; !b {
				continue
			}
		}
		// Comment bodies come from the relevant history, never the snapshot's list.
		if e.Item.Source == "jira" && (key == "title" || key == "due_date" || key == "updated" || strings.EqualFold(key, "comment")) {
			continue
		}
		if e.Item.Source == "jira" && (key == "subtasks" || key == "issuelinks" || key == "parent") {
			changes := jiraReferenceChanges(key, before[key], after[key])
			e.ChangeDetails = append(e.ChangeDetails, changes...)
			allAttributed = allAttributed && len(changes) == 0
			continue
		}
		old, next := notificationValue(before[key]), notificationValue(after[key])
		if e.Item.Source == "jira" {
			old, next = jiraNotificationValue(before[key]), jiraNotificationValue(after[key])
		}
		if old == next {
			continue
		}
		d := FieldChange{Field: key, FieldID: key, Old: old, New: next}
		if name := e.Item.FieldNames[key]; name != "" && strings.HasPrefix(key, "customfield_") {
			d.Field = name + "（" + key + "）"
		}
		if e.Item.Sheet != nil {
			d.Cell = e.Item.Sheet.Cells[key]
		}
		// Only attribute histories that explain the complete observed transition.
		// Truncated/unavailable history must never turn an assignee into an actor.
		matched := []FieldChange{}
		lastAt := time.Time{}
		for _, h := range e.Item.JiraHistory {
			if !h.At.After(since) {
				continue
			}
			for _, c := range h.Changes {
				if c.FieldID == key || c.Field == key || c.Field == e.Item.FieldNames[key] {
					c.Field = d.Field
					matched = append(matched, c)
					lastAt = h.At
				}
			}
		}
		valid := len(matched) > 0 && matched[0].Old == old && matched[len(matched)-1].New == next
		for i := 1; i < len(matched); i++ {
			if matched[i-1].New != matched[i].Old {
				valid = false
			}
		}
		if valid {
			for _, c := range matched {
				if c.Actor != "" && !contains(actors, c.Actor) {
					actors = append(actors, c.Actor)
				}
				if c.Actor == "" {
					allAttributed = false
				}
				e.ChangeDetails = append(e.ChangeDetails, c)
			}
			if lastAt.After(latest) {
				latest = lastAt
			}
		} else {
			e.ChangeDetails = append(e.ChangeDetails, d)
			allAttributed = false
		}
	}
	if e.Item.Source == "jira" {
		// Jira may return comments only in changelog, with just the issue's updated
		// timestamp changing. Use the prior Jira timestamp for queued events too.
		if cutoff := jiraTime(text(before, "updated")); cutoff.After(since) {
			since = cutoff
		}
		if contains(keys, "updated") || contains(keys, "comment") || contains(keys, "Comment") {
			comments, at := jiraCommentChanges(e.Item.JiraHistory, since)
			for _, comment := range comments {
				if comment.Actor == "" {
					allAttributed = false
				} else if !contains(actors, comment.Actor) {
					actors = append(actors, comment.Actor)
				}
			}
			e.ChangeDetails = append(e.ChangeDetails, comments...)
			if at.After(latest) {
				latest = at
			}
		}
	}
	if e.Item.Source == "jira" && allAttributed && len(actors) > 0 {
		e.Actor = strings.Join(actors, "、")
		if !latest.IsZero() {
			e.At = latest
		}
	}
	if e.Item.Source == "sheet" {
		actorColumns := []string{"修改人", "操作人", "最后修改人", "更新人", "编辑人"}
		for _, change := range e.ChangeDetails {
			if contains(actorColumns, change.Field) && change.New != "" {
				e.Actor = change.New
				return
			}
		}
		for _, key := range actorColumns {
			if value := notificationValue(after[key]); value != "" {
				e.Actor = value
				break
			}
		}
	}
}

func eventNotification(e Event, p Profile) notificationBody {
	if e.Item.Source == "jira" && e.Kind == "created" {
		return notificationBody{plainLine(formatNewJiraNotification(e, p))}
	}
	if e.Item.Source == "jira" && e.Kind == "updated" && e.Before != nil {
		// Revalidate even previously queued events against the business diff.
		// Formatting must never resurrect filtered Java object identities.
		e.ChangedFields = changed(jiraComparableRawFields(e.Before), jiraComparableRawFields(e.Item.Fields))
		if len(e.ChangedFields) == 0 {
			return nil
		}
		e.ChangeDetails, e.Actor = nil, ""
	}
	// Old queued events may predate the additional presentation metadata.
	if len(e.ChangeDetails) == 0 {
		enrichEventChanges(&e, Item{Fields: e.Before}, time.Time{})
	}
	if e.Item.Source == "jira" && e.Kind == "updated" && len(e.ChangeDetails) == 0 {
		return nil
	}
	title := valueOr(e.Item.Title, e.Item.ExternalID)
	if e.Item.Sheet != nil && e.Item.Sheet.Name != "" {
		title = e.Item.Sheet.Name + " · " + title
	}
	kind := e.Kind
	if e.Item.Source == "sheet" && kind == "created" {
		kind = "added"
	}
	if kind == "removed" {
		kind = "移出监听范围"
	} else if e.Item.Source == "jira" && e.LeftScope {
		kind = "更新后移出监听范围"
		if contains(e.ChangedFields, "assignee") {
			kind = "负责人变更"
		}
	} else if e.Item.Source == "jira" {
		kind = "轮询对账"
	} else if kind == "updated" {
		kind = "更新"
	} else if kind == "created" {
		kind = "新建"
	}
	lines := notificationBody{plainLine("[" + strings.ToUpper(e.Item.Source) + "] " + title), plainLine("类型: " + kind)}
	if e.Actor != "" {
		lines = append(lines, plainLine("操作人: "+e.Actor))
	} else if e.Item.Source == "jira" && e.Kind != "removed" {
		lines = append(lines, plainLine("操作人: 未获取到对应变更历史"))
	}
	textValue := func(v string) string {
		if e.Item.Source == "jira" {
			v = jiraPreview(jiraNotificationValue(v), 500)
		}
		if strings.TrimSpace(v) == "" {
			return "(空)"
		}
		if e.Item.Source == "sheet" && p.JiraURL != "" {
			for _, key := range jiraIssueKey.FindAllString(v, -1) {
				link := strings.TrimRight(p.JiraURL, "/") + "/browse/" + key
				if !strings.Contains(v, link) {
					v += " " + link
				}
			}
		}
		return v
	}
	if m := e.Item.Sheet; m != nil && len(m.NotifyFields) > 0 {
		lines = append(lines, plainLine("字段:"))
		for _, field := range m.NotifyFields {
			lines = append(lines, plainLine("- "+field+": "+textValue(notificationValue(e.Item.Fields[field]))))
		}
	}
	if len(e.ChangeDetails) > 0 {
		lines = append(lines, plainLine("变更:"))
		for _, d := range e.ChangeDetails {
			if e.Item.Source == "wiki" && e.Kind == "updated" && d.Field == "content" {
				lines = append(lines, wikiContentChanges(d.Old, d.New)...)
				continue
			}
			line := fmt.Sprintf("- %s: %s -> %s", d.Field, textValue(d.Old), textValue(d.New))
			if e.Item.Source == "jira" && isJiraComment(d) {
				line = "- " + d.Field
				if d.New != "" {
					line += ": " + d.New
				}
			}
			if d.Cell != "" {
				line = fmt.Sprintf("- [%s] [%s]:\n  %s -> %s", d.Field, d.Cell, textValue(d.Old), textValue(d.New))
			}
			if d.Actor != "" && (e.Actor == "" || strings.Contains(e.Actor, "、")) {
				line += "（操作人: " + d.Actor + "）"
			}
			lines = append(lines, plainLine(line))
		}
	} else if len(e.ChangedFields) > 0 {
		lines = append(lines, plainLine("变更: "+strings.Join(e.ChangedFields, "、")))
	}
	link := plainLine("链接: ")
	if e.Item.URL != "" {
		link = append(link, notificationSpan{Tag: "a", Text: e.Item.URL, Href: e.Item.URL})
	}
	return append(lines, plainLine("时间: "+notificationTime(e.At, p.Timezone)), link)
}
