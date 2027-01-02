package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/automation"
	"github.com/ai-employee-platform/server/internal/collector"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/secret"
)

func TestJiraTasksAndWebhook(t *testing.T) {
	const site = "https://jira.example"
	const link = site + "/browse/APP-2"
	t.Setenv("AIE_WEBHOOK_JIRA_ORIGINS", site)
	ctx := context.Background()
	users := auth.NewMemoryUserStore()
	if err := users.SeedAdmin("admin", "admin123", "Admin"); err != nil {
		t.Fatal(err)
	}
	aud := audit.NewMemory()
	authSvc := auth.NewService(users, auth.NewMemorySessionStore(), aud)
	vault, _ := secret.NewMemoryVault()
	work := collector.NewService(collector.NewMemoryStore(), secret.NewManager(vault, secret.NewMemoryBindings(), aud))
	jobs := job.NewService(job.NewMemoryStore(), aud, nil)
	auto := automation.New(automation.NewMemoryStore(), jobs, nil, vault, aud)
	h := api.NewRouter(api.Deps{Auth: authSvc, Audit: aud, Collector: work, Automation: auto, Jobs: jobs})
	token := login(t, h)
	request := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		status, out := doJSON(t, h, method, "/api/"+path, token, body)
		b, _ := json.Marshal(out)
		if status != want || strings.Contains(string(b), "synthetic-PAT") {
			t.Fatalf("%s: %d %s", path, status, b)
		}
		return out
	}
	var jql string
	var offset int
	onlyFavourites := false
	work.HTTP = &http.Client{Transport: notificationTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer synthetic-PAT" || r.URL.Host != "jira.example" {
			t.Fatal("unexpected authorization or destination")
		}
		respond := func(status int, raw string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(raw)), Header: make(http.Header)}, nil
		}
		if r.Method == "GET" {
			switch r.URL.Path {
			case "/rest/api/2/filter/favourite":
				return respond(200, `[{"id":"10001","name":"我的 Bug","jql":"private query","owner":{"name":"private owner"}}]`)
			case "/rest/api/2/filter/my":
				if onlyFavourites {
					return respond(404, "unsupported")
				}
				return respond(200, `[{"id":10001,"name":"我的 Bug"},{"id":"10002","name":"待验收"}]`)
			}
		}
		if r.Method != "POST" || r.URL.Path != "/rest/api/2/search" {
			t.Fatal(r.URL)
		}
		var in struct {
			JQL     string
			StartAt int
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Fatal(err)
		}
		jql, offset = in.JQL, in.StartAt
		switch jql {
		case "bad":
			return respond(400, `{"errorMessages":["synthetic-PAT"]}`)
		case "key = APP-3":
			return respond(200, `{"total":0,"issues":[]}`)
		}
		return respond(200, `{"total":51,"issues":[{"key":"APP-2","fields":{"summary":"修复登录","issuetype":{"name":"Bug"},"status":{"name":"进行中"},"assignee":{"displayName":"Alice"}}}]}`)
	})}
	request("POST", "jira/search", map[string]any{}, 400)
	request("PUT", "jira/settings", map[string]string{"site": site, "token": "Bearer synthetic-PAT"}, 400)
	request("PUT", "jira/settings", map[string]string{"site": "http://127.0.0.1", "token": "synthetic-PAT"}, 400)
	request("PUT", "jira/settings", map[string]string{"site": site + "/", "token": "synthetic-PAT"}, 200)
	if request("GET", "jira/settings", nil, 200)["configured"] != true {
		t.Fatal("missing settings")
	}
	filters := request("GET", "jira/filters", nil, 200)["items"].([]any)
	if len(filters) != 2 || len(filters[0].(map[string]any)) != 2 || filters[0].(map[string]any)["id"] != "10001" ||
		filters[1].(map[string]any)["name"] != "待验收" {
		t.Fatal(filters)
	}
	onlyFavourites = true
	if len(request("GET", "jira/filters", nil, 200)["items"].([]any)) != 1 {
		t.Fatal("expected favourite filters on older Jira")
	}
	request("POST", "jira/search", map[string]any{"jql": "filter = 10001"}, 200)
	if jql != "filter = 10001" {
		t.Fatal(jql)
	}
	admin, err := users.FindByUsername(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := work.UpdateProfile(ctx, admin.ID, collector.ProfileInput{Profile: collector.Profile{JiraURL: "https://other.example"}}); err == nil {
		t.Fatal("must not send an existing PAT to a different site")
	}
	page := request("POST", "jira/search", map[string]any{}, 200)
	item := page["items"].([]any)[0].(map[string]any)
	const expected = `project = SG AND ( (issuetype IN ("Bug", "子bug", "SG-子缺陷", "SG-tapd-缺陷") AND status NOT IN ("关闭", "已完成", "验收通过", "挂起", "待测试", "BUG关闭", "转【优化】", "已解决")) OR (status NOT IN ("测试中", "待测试", "挂起", "关闭", "已完成") AND issuetype NOT IN ("Bug", "子bug", "SG-子缺陷")) ) AND assignee = currentUser() ORDER BY updated DESC, key ASC`
	if strings.Join(strings.Fields(jql), " ") != expected ||
		item["jira_url"] != link || item["assignee"] != "Alice" || item["issue_type"] != "Bug" {
		t.Fatal(jql, item)
	}
	request("POST", "jira/search", map[string]any{"jql": "project = DEMO", "start_at": 30}, 200)
	if jql != "project = DEMO" || offset != 30 {
		t.Fatal(jql, offset)
	}
	request("POST", "jira/search", map[string]any{"jql": "  ", "start_at": 30}, 200)
	if strings.Join(strings.Fields(jql), " ") != expected || offset != 30 {
		t.Fatal(jql, offset)
	}
	request("POST", "jira/search", map[string]any{"jql": "bad"}, 400)
	request("POST", "jira/search", map[string]any{"owner_id": "other"}, 400)

	rule := request("POST", "automations", map[string]any{
		"name": "处理工单", "employee_id": "E1", "trigger_type": "webhook", "prompt": "处理 {{payload.jira_url}}",
	}, 201)["item"].(map[string]any)
	path := "automations/" + rule["id"].(string)
	send := func(key, url string, want int) map[string]any {
		t.Helper()
		return request("POST", path+"/jira", map[string]any{"key": key, "jira_url": url, "updated_at": rule["updated_at"]}, want)
	}
	send("APP-2 OR 1=1", link, 400)
	send("APP-2", "https://other.example/browse/APP-2", 409)
	send("APP-3", site+"/browse/APP-3", 400)
	run := send("APP-2", link, 202)
	saved, err := auto.Store.GetRun(ctx, run["id"].(string))
	if err != nil || saved.TriggerSource != automation.TriggerWebhook || saved.JobID == "" || jql != "key = APP-2" {
		t.Fatal(saved, err, jql)
	}
	var delivery automation.WebhookDelivery
	if json.Unmarshal(saved.Payload, &delivery) != nil || !strings.Contains(delivery.RenderedPrompt, link) ||
		!strings.Contains(delivery.BodyJSON, "jira_key") || strings.Contains(delivery.BodyJSON, "synthetic-PAT") {
		t.Fatal("unexpected delivery")
	}
	updated := request("PATCH", path, map[string]any{"trigger_config": map[string]any{"security": map[string]string{"execution": "review"}}}, 200)
	send("APP-2", link, 409)
	rule = updated
	if send("APP-2", link, 202)["status"] != automation.RunPendingReview {
		t.Fatal("review policy ignored")
	}
	rule = request("PATCH", path, map[string]any{"enabled": false}, 200)
	send("APP-2", link, 409)

	hash, _ := auth.HashPassword("other-password")
	if err := users.Create(ctx, &auth.User{ID: "other", Username: "other", PasswordHash: hash, Status: auth.StatusActive}); err != nil {
		t.Fatal(err)
	}
	other, err := authSvc.Login(ctx, "other", "other-password", "")
	if err != nil {
		t.Fatal(err)
	}
	token = other.Token
	if request("GET", "jira/settings?owner_id=admin", nil, 200)["configured"] != false {
		t.Fatal("other user's PAT was visible")
	}
	request("POST", "jira/search?owner_id=admin", map[string]any{}, 400)
	request("GET", "jira/filters?owner_id=admin", nil, 400)
}
