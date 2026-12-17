package collector

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestNoJiraPolling(t *testing.T) {
	s := testService(t, func(w http.ResponseWriter, r *http.Request) { t.Error("Jira polling is disabled") })
	ctx := context.Background()
	v := Target{Source: "jira", ID: "old", OwnerID: "alice", Enabled: true, Name: "Jira", Config: map[string]any{"jql": "project=X"}}
	if _, e := s.SaveTarget(ctx, "alice", v); e != ErrJiraPolling {
		t.Fatal(e)
	}
	if e := s.Store.Commit(ctx, []Record{record("alice", "target", v.ID, v)}); e != nil {
		t.Fatal(e)
	}
	if _, e := s.RequestScan(ctx, "alice", v.ID); e != ErrJiraPolling {
		t.Fatal(e)
	}
	if _, e := s.Scan(ctx, "alice", v.ID, false, nil); e != ErrJiraPolling {
		t.Fatal(e)
	}
	if _, e := s.Scan(ctx, "alice", "", true, &v); e != ErrJiraPolling {
		t.Fatal(e)
	}
	if rows, _ := s.List(ctx, "alice", "target"); len(rows) != 0 {
		t.Fatal("old Jira subscription visible")
	}
}

func TestUnifiedJiraPush(t *testing.T) {
	ctx := context.Background()
	calls := []string{}
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(data), "synthetic change") {
			t.Error("missing content")
		}
		calls = append(calls, r.URL.Path)
		if r.URL.Path == "/bob" {
			fmt.Fprint(w, `{"code":500,"msg":"synthetic change"}`)
			return
		}
		fmt.Fprint(w, `{"code":0}`)
	})
	s.JiraWebhookSecret = "test-only"
	for _, id := range []string{"alice", "bob"} {
		if err := s.saveProfile(ctx, Profile{UserID: id, NotifyEnabled: true}, &Credentials{BotWebhook: s.FeishuURL + "/" + id}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetJiraRoute(ctx, id, JiraRoute{Site: "https://tracker.example/jira/", Account: id}); err != nil {
			t.Fatal(err)
		}
	}
	st := s.Store.(*memoryStore)
	before := len(st.records)
	payload := `{"webhookEvent":"jira:issue_updated","issue":{"self":"https://tracker.example/jira/rest/api/2/issue/1","key":"TEST-1","fields":{"summary":"synthetic change","assignee":{"name":"alice","key":"alice"}}},"changelog":{"items":[{"field":"status","fromString":"open","toString":"closed"}]}}`
	h := http.Header{}
	if _, err := s.ReceiveWebhook(ctx, "jira", h, strings.NewReader(payload)); err != ErrWebhookAuth {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(s.JiraWebhookSecret))
	mac.Write([]byte(payload))
	h.Set("X-Hub-Signature", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
	if n, err := s.ReceiveWebhook(ctx, "jira", h, strings.NewReader(payload)); err != nil || n != 1 || strings.Join(calls, ",") != "/alice" {
		t.Fatal(n, err, calls)
	}
	if _, err := s.ReceiveWebhook(ctx, "jira", h, strings.NewReader(payload+" ")); err != ErrWebhookAuth {
		t.Fatal(err)
	}
	h.Del("X-Hub-Signature")
	h.Set("Authorization", "Bearer test-only")
	raw := `{"site":"https://tracker.example/jira","assignees":["alice","alice","bob"],"message":"synthetic change"}`
	if n, err := s.ReceiveWebhook(ctx, "jira", h, strings.NewReader(raw)); n != 1 || err != ErrJiraForward || len(calls) != 3 {
		t.Fatal(n, err, calls)
	}
	if n, err := s.ReceiveWebhook(ctx, "jira", h, strings.NewReader(strings.Replace(raw, "tracker", "wrong", 1))); err != nil || n != 0 || len(calls) != 3 {
		t.Fatal(n, err, calls)
	}
	if len(st.records) != before || len(st.leases) != 0 {
		t.Fatal("new record or deduplication lease")
	}
	for _, r := range st.records {
		if strings.Contains(string(r.Body), "synthetic change") {
			t.Fatal("message retained")
		}
	}
}
