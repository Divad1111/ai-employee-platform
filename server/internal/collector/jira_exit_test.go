package collector

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestJiraReassignmentStillNotifiesPreviousAssignee(t *testing.T) {
	const key = "SG-77250"
	const filter = "assignee = currentUser()"
	stage := "assigned"
	lookups := 0
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/2/search" || r.Header.Get("Authorization") != "Bearer alice-token" {
			t.Error("lookup must use the original user's Jira credentials")
		}
		query := r.URL.Query().Get("jql")
		issues := []any{}
		assignee, status := "张卫", "待组长验收"
		switch query {
		case filter:
			if stage != "assigned" {
				_ = json.NewEncoder(w).Encode(map[string]any{"total": 0, "issues": issues})
				return
			}
		case `key in ("SG-77250")`:
			lookups++
			if stage == "lookup-error" {
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]any{})
				return
			}
			assignee, status = "张世文", "初步完成"
		default:
			t.Errorf("unexpected issue query: %s", query)
		}
		issues = append(issues, map[string]any{"key": key, "fields": map[string]any{"summary": "前端任务", "assignee": map[string]any{"displayName": assignee}, "status": map[string]any{"name": status}}})
		_ = json.NewEncoder(w).Encode(map[string]any{"total": len(issues), "issues": issues})
	})
	ctx := context.Background()
	profile := Profile{UserID: "alice", DisplayName: "张卫", JiraURL: s.FeishuURL, NotifyEnabled: true}
	if err := s.saveProfile(ctx, profile, &Credentials{JiraToken: "alice-token"}); err != nil {
		t.Fatal(err)
	}
	target, err := s.SaveTarget(ctx, "alice", Target{Name: "我的工作项", Source: "jira", Enabled: true, Config: map[string]any{"jql": filter}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.SaveRule(ctx, "alice", Rule{Name: "我的 Jira", Source: "jira", Enabled: true, Action: "instant", LegacyWhen: map[string]any{"assignee": "me"}})
	if err != nil {
		t.Fatal(err)
	}
	if run, err := s.Scan(ctx, "alice", target.ID, false, nil); err != nil || run.Count != 1 {
		t.Fatalf("initial scan: %d, %v", run.Count, err)
	}
	stage = "lookup-error"
	if _, err := s.Scan(ctx, "alice", target.ID, false, nil); err == nil {
		t.Fatal("transient lookup failure consumed the snapshot")
	}
	stage = "reassigned"
	run, err := s.Scan(ctx, "alice", target.ID, false, nil)
	if err != nil || run.Count != 0 || len(run.Events) != 1 {
		t.Fatalf("reassignment scan: %d issues, %d events, %v", run.Count, len(run.Events), err)
	}
	e := run.Events[0]
	if e.Kind != "updated" || !e.LeftScope || e.Action != "instant" {
		t.Fatalf("previous assignee did not match: %+v", e)
	}
	message := formatEventNotification(e, profile)
	for _, want := range []string{"类型: 负责人变更", "assignee: 张卫 -> 张世文", "status: 待组长验收 -> 初步完成"} {
		if !strings.Contains(message, want) {
			t.Fatalf("missing %q in %s", want, message)
		}
	}
	run, err = s.Scan(ctx, "alice", target.ID, false, nil)
	if err != nil || run.Changes != 0 || lookups != 2 {
		t.Fatalf("reassignment repeated: changes=%d lookups=%d err=%v", run.Changes, lookups, err)
	}
}
