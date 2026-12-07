package collector

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func jiraDumpFixture(t *testing.T) (string, string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/jira_development_values.json")
	if err != nil {
		t.Fatal(err)
	}
	var values struct{ Before, After string }
	if err = json.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	return values.Before, values.After
}

func TestJiraQueuedSubtaskNotificationNeverRestoresJavaDump(t *testing.T) {
	oldDump, newDump := jiraDumpFixture(t)
	subtask := func(status string) []any {
		return []any{map[string]any{"key": "SG-76944", "fields": map[string]any{"summary": "配置子任务", "status": map[string]any{"name": status}}}}
	}
	e := Event{Kind: "updated", ChangedFields: []string{"subtasks"}, At: time.Now(), Before: map[string]any{"customfield_10000": oldDump, "subtasks": subtask("未启动")}, Item: Item{ID: "parent", Source: "jira", Title: "父任务", Fields: map[string]any{"customfield_10000": newDump, "subtasks": subtask("关闭")}}}
	// Reproduce the persisted event: there is no previous Item ID and no details.
	message := formatEventNotification(e, Profile{Timezone: "Asia/Shanghai"})
	for _, want := range []string{"子任务 SG-76944 · 状态: 未启动 -> 关闭"} {
		if !strings.Contains(message, want) {
			t.Fatalf("missing %s: %s", want, message)
		}
	}
	for _, forbidden := range []string{"SummaryBean", "com.atlassian", "customfield_10000", "cachedValue"} {
		if strings.Contains(message, forbidden) {
			t.Fatalf("leaked %s: %s", forbidden, message)
		}
	}
	// Already-materialized buggy details from an old outbox must also be repaired.
	e.ChangeDetails = []FieldChange{{Field: "Development", Old: oldDump, New: newDump}}
	if next := formatEventNotification(e, Profile{}); strings.Contains(next, "SummaryBean") || !strings.Contains(next, "SG-76944") {
		t.Fatal(next)
	}
}

func TestJiraOnlyJavaIdentityChangesNeverSend(t *testing.T) {
	oldDump, newDump := jiraDumpFixture(t)
	e := Event{Kind: "updated", ChangedFields: []string{"customfield_10000"}, Before: map[string]any{"customfield_10000": oldDump}, Item: Item{ID: "issue", Source: "jira", Fields: map[string]any{"customfield_10000": newDump}}}
	if message := formatEventNotification(e, Profile{}); message != "" {
		t.Fatal(message)
	}
	s := testService(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("noise delivery reached network") })
	ctx := context.Background()
	p := Profile{UserID: "alice", NotifyEnabled: true}
	if err := s.saveProfile(ctx, p, &Credentials{BotWebhook: s.FeishuURL + "/hook"}); err != nil {
		t.Fatal(err)
	}
	d := Delivery{ID: "noise", Status: "pending", Events: []Event{e}}
	if err := s.Store.Commit(ctx, []Record{record("alice", "delivery", d.ID, d)}); err != nil {
		t.Fatal(err)
	}
	s.Deliver(ctx)
	got, err := load[Delivery](ctx, s.Store, "alice", "delivery", d.ID)
	if err != nil || got.Status != "cancelled" {
		t.Fatalf("noise not suppressed: %v %v", got, err)
	}
}

func TestRealDevelopmentChangeHasReadableSummary(t *testing.T) {
	oldDump, _ := jiraDumpFixture(t)
	newDump := strings.Replace(oldDump, `"repository":{"overall":{"count":0`, `"repository":{"overall":{"count":1`, 1)
	if newDump == oldDump {
		t.Fatal("fixture did not change")
	}
	e := Event{Kind: "updated", Before: map[string]any{"customfield_10000": oldDump}, Item: Item{ID: "issue", Source: "jira", Fields: map[string]any{"customfield_10000": newDump}, FieldNames: map[string]string{"customfield_10000": "Development"}}}
	message := formatEventNotification(e, Profile{})
	if !strings.Contains(message, "count=1") || strings.Contains(message, "SummaryBean") || strings.Contains(message, "com.atlassian") {
		t.Fatal(message)
	}
}

func TestNewJiraNotificationOnlyShowsKeyFields(t *testing.T) {
	event := Event{Kind: "created", Item: Item{Source: "jira", Title: "新任务", URL: "http://jira.example/browse/SG-77250", Fields: map[string]any{
		"description": "需求描述", "created": "2026-11-18T18:58:39.000+0800", "assignee": map[string]any{"displayName": "张卫"},
		"status": "待验收", "customfield_10100": "rank", "issuelinks": []any{"unrelated"},
	}}, ChangeDetails: []FieldChange{{Field: "Rank", New: "old queued event"}}}
	want := "[JIRA] 新任务\n类型: 新增\n描述: 需求描述\n时间: 2026-11-18T18:58:39+08:00\n负责人: 张卫\n链接: http://jira.example/browse/SG-77250"
	if got := formatEventNotification(event, Profile{Timezone: "Asia/Shanghai"}); got != want {
		t.Fatalf("unexpected new-issue notification:\n%s", got)
	}
}

func TestJiraCommentNotificationReportsOnlyCurrentCommentAction(t *testing.T) {
	before := map[string]any{"updated": "2026-11-19T20:00:00.000+0800", "status": "进行中"}
	fields := map[string]any{"updated": "2026-11-19T23:10:26.000+0800", "status": "进行中"}
	at := jiraTime("2026-11-19T23:10:26.211+0800")
	for _, tc := range []struct{ name, old, next, want string }{
		{"deleted", strings.Repeat("被删除的旧评论", 100), "", "- 删除评论"},
		{"edited", "旧评论", "调整后的内容", "- 编辑评论: 调整后的内容"},
		{"added", "", "新增的内容", "- 新增评论: 新增的内容"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := Event{Kind: "updated", Before: before, Item: Item{Source: "jira", Title: "事项", Fields: fields, JiraHistory: []JiraHistory{
				{At: at.Add(-24 * time.Hour), Actor: "旧操作人", Changes: []FieldChange{{Field: "Comment", New: "历史评论"}}},
				{At: at, Actor: "张世文", Changes: []FieldChange{{Field: "Comment", Old: tc.old, New: tc.next}}},
			}}}
			message := formatEventNotification(e, Profile{Timezone: "Asia/Shanghai"})
			for _, want := range []string{tc.want, "操作人: 张世文", "时间: 2026-11-19T23:10:26.211+08:00"} {
				if !strings.Contains(message, want) {
					t.Fatalf("missing %q in %s", want, message)
				}
			}
			for _, unwanted := range []string{"旧评论", "历史评论", "-> (空)", "- updated:", "进行中"} {
				if strings.Contains(message, unwanted) {
					t.Fatalf("unwanted %q in %s", unwanted, message)
				}
			}
		})
	}
	if got := formatEventNotification(Event{Kind: "updated", Before: before, Item: Item{Source: "jira", Fields: fields}}, Profile{}); got != "" {
		t.Fatalf("timestamp-only change should not send: %s", got)
	}
}
