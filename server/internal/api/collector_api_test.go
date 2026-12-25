package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/collector"
	"github.com/ai-employee-platform/server/internal/employee"
	"github.com/ai-employee-platform/server/internal/mcp"
	"github.com/ai-employee-platform/server/internal/mcpauth"
	"github.com/ai-employee-platform/server/internal/mcpserver"
	"github.com/ai-employee-platform/server/internal/secret"
	"github.com/ai-employee-platform/server/internal/workflowmcp"
)

func TestCollectorSelfServiceIsolationAndServiceAudience(t *testing.T) {
	ctx := context.Background()
	users := auth.NewMemoryUserStore()
	if err := users.SeedAdmin("admin", "admin123", "Admin"); err != nil {
		t.Fatal(err)
	}
	aud := audit.NewMemory()
	authSvc := auth.NewService(users, auth.NewMemorySessionStore(), aud)
	tokens := mcpauth.NewService(mcpauth.NewMemoryStore())
	registry := mcp.NewService(mcp.NewMemoryStore(), nil)
	vault, _ := secret.NewMemoryVault()
	service := collector.NewService(collector.NewMemoryStore(), secret.NewManager(vault, secret.NewMemoryBindings(), aud))
	service.UserActive = func(ctx context.Context, id string) bool {
		u, err := users.FindByID(ctx, id)
		return err == nil && u.Status == auth.StatusActive
	}
	wf := workflowmcp.NewService(workflowmcp.NewMemoryStore())
	emps := employee.NewService(employee.NewMemoryStore(), aud, nil)
	service.EmployeeWrites = &collector.EmployeeWrites{Employees: emps, MCP: registry, Tokens: tokens}
	handler := api.NewRouter(api.Deps{Employees: emps, Auth: authSvc, Audit: aud, MCPAuth: tokens, MCP: registry, Collector: service, WorkflowMCP: wf})
	admin := login(t, handler)
	hash, _ := auth.HashPassword("test-password")
	for _, id := range []string{"alice", "bob"} {
		if err := users.Create(ctx, &auth.User{ID: id, Username: id, PasswordHash: hash, Status: auth.StatusActive}); err != nil {
			t.Fatal(err)
		}
	}
	alice, _ := authSvc.Login(ctx, "alice", "test-password", "")
	bob, _ := authSvc.Login(ctx, "bob", "test-password", "")
	expect := func(method, path, session string, body any, status int) map[string]any {
		t.Helper()
		code, out := doJSON(t, handler, method, path, session, body)
		if code != status {
			t.Fatalf("%s %s: %d %v", method, path, code, out)
		}
		return out
	}
	profile := map[string]any{"display_name": "Alice", "timezone": "Asia/Shanghai", "credentials": map[string]string{"jira_token": "synthetic-alice-secret"}}
	status := expect("PUT", "/api/collector/profile", alice.Token, profile, 200)
	b, _ := json.Marshal(status)
	if strings.Contains(string(b), "synthetic-alice-secret") || strings.Contains(string(b), "secret_ref") {
		t.Fatal("profile leaked secret")
	}
	expect("POST", "/api/collector/targets", alice.Token, map[string]any{"name": "Jira", "source": "jira"}, 400)
	expect("PUT", "/api/collector/jira-route", alice.Token, map[string]string{"site": "https://tracker.example", "account": "alice"}, 403)
	expect("PUT", "/api/collector/jira-route?owner_id=alice", admin, map[string]string{"site": "https://tracker.example", "account": "alice"}, 403)
	const integrations = "/api/collector/webhooks"
	const jira = integrations + "/jira"
	const credential = "synthetic-collector-token-0123456789"
	input := map[string]any{"enabled": true, "mode": "bearer", "token": credential, "version": 0}
	if expect("GET", integrations, alice.Token, nil, 200)["can_write"] != false {
		t.Fatal("read-only user appeared writable")
	}
	expect("PUT", jira, admin, input, 403)
	expect("PUT", "/api/users/bob/mcp-policy", admin, map[string]any{"service": mcpauth.Workflow, "can_write": true}, 200)
	expect("PUT", jira, bob.Token, input, 403)
	expect("GET", jira+"/bindings", bob.Token, nil, 403)
	expect("PUT", "/api/users/bob/mcp-policy", admin, map[string]any{"service": mcpauth.Workflow, "can_write": false}, 200)
	service.JiraWebhookSecret = "test-only"
	for _, tc := range []struct {
		auth string
		code int
	}{{"bad", 401}, {"test-only", 200}} {
		req := httptest.NewRequest("POST", "/api/collector/webhooks/jira", strings.NewReader(`{"site":"https://tracker.example","message":"synthetic payload","assignees":["alice"]}`))
		req.Header.Set("Authorization", "Bearer "+tc.auth)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.code || strings.Contains(rec.Body.String(), "synthetic payload") {
			t.Fatalf("unexpected Jira response %d", rec.Code)
		}
	}
	target := expect("POST", "/api/collector/targets", alice.Token, map[string]any{"name": "Private wiki", "source": "wiki", "url": "https://feishu.cn/docx/item"}, 200)
	id := target["id"].(string)
	expect("GET", "/api/collector/records/target?owner_id=alice", bob.Token, nil, 403)
	expect("DELETE", "/api/collector/records/target/"+id, bob.Token, nil, 204)
	items := expect("GET", "/api/collector/records/target", alice.Token, nil, 200)
	if len(items["items"].([]any)) != 1 {
		t.Fatal("bob deleted alice target")
	}
	expect("PUT", "/api/users/alice/mcp-policy", admin, map[string]any{"service": mcpauth.Collector, "can_write": true}, 200)
	policy := expect("GET", "/api/me/mcp-policy", alice.Token, nil, 200)
	if policy["can_write"] != false || policy["collector_can_write"] != true {
		t.Fatal("service policies coupled")
	}
	if expect("GET", integrations, alice.Token, nil, 200)["can_write"] != true {
		t.Fatal("missing collector write permission")
	}
	expect("PUT", "/api/collector/jira-route?username=bob", alice.Token, map[string]string{"site": "https://tracker.example", "account": "bob"}, 200)
	if len(expect("GET", jira+"/bindings", alice.Token, nil, 200)["items"].([]any)) != 1 {
		t.Fatal("missing binding")
	}
	expect("PUT", integrations+"/missing", alice.Token, input, 404)
	expect("PUT", jira, alice.Token, map[string]any{"mode": "hmac", "token": "weak"}, 400)
	view := expect("PUT", jira, alice.Token, input, 200)
	if view["token_source"] != "vault" {
		t.Fatal("expected encrypted token")
	}
	expect("PUT", jira, alice.Token, input, 409)
	for _, out := range []any{view, expect("GET", integrations, alice.Token, nil, 200)} {
		encoded, _ := json.Marshal(out)
		if strings.Contains(string(encoded), credential) || strings.Contains(string(encoded), "enc:v1:") {
			t.Fatal("secret in response")
		}
	}
	expect("GET", "/api/collector/records/webhook_config", alice.Token, nil, 400)
	result := expect("POST", "/api/me/mcp-tokens", alice.Token, map[string]any{"services": []any{
		map[string]string{"service": mcpauth.Workflow, "scope": "READ"},
		map[string]string{"service": mcpauth.Collector, "scope": "WRITE"},
	}}, 201)
	var cfg mcp.ClientConfig
	if err := json.Unmarshal([]byte(result["content"].(string)), &cfg); err != nil {
		t.Fatal(err)
	}
	collectorSecret := strings.TrimPrefix(cfg.MCPServers[mcpauth.Collector].Headers["Authorization"], "Bearer ")
	workflowSecret := strings.TrimPrefix(cfg.MCPServers[mcpauth.Workflow].Headers["Authorization"], "Bearer ")
	if collectorSecret == workflowSecret {
		t.Fatal("builtins shared a credential")
	}
	collectorHandler := (&mcpserver.Server{Auth: authSvc, MCPAuth: tokens, Provider: &collector.Provider{Service: service}}).Handler()
	workflowHandler := (&mcpserver.Server{Auth: authSvc, MCPAuth: tokens, WF: wf}).Handler()
	call := func(h http.Handler, token, name string, args map[string]any) (int, bool) {
		payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(string(payload)))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var result struct {
			Result struct {
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &result)
		return rec.Code, result.Result.IsError
	}
	if code, _ := call(collectorHandler, workflowSecret, "whoami", nil); code != 401 {
		t.Fatal("workflow credential accessed collector")
	}
	if code, _ := call(workflowHandler, collectorSecret, "list_workflows", nil); code != 401 {
		t.Fatal("collector credential accessed workflow")
	}
	if code, e := call(collectorHandler, collectorSecret, "whoami", nil); code != 200 || e {
		t.Fatal("self-service collector auth failed")
	}
	writeArgs := map[string]any{"open_id": "ou-other", "text": "preview only"}
	if code, e := call(collectorHandler, collectorSecret, "send_feishu_message", writeArgs); code != 200 || e {
		t.Fatal("explicit write grant did not allow preview")
	}
	expect("PUT", "/api/users/alice/mcp-policy", admin, map[string]any{"service": mcpauth.Collector, "can_write": false}, 200)
	expect("PUT", jira, alice.Token, input, 403)
	expect("PUT", "/api/collector/jira-route", alice.Token, map[string]string{}, 403)
	expect("GET", jira+"/bindings", alice.Token, nil, 403)
	if _, e := call(collectorHandler, collectorSecret, "send_feishu_message", writeArgs); !e {
		t.Fatal("write revocation not effective")
	}
	expect("GET", "/api/collector/profile", collectorSecret, nil, 401)
	emp, err := emps.Create(ctx, employee.CreateInput{Name: "assistant", OwnerUserID: "alice"}, "alice", "")
	if err != nil {
		t.Fatal(err)
	}
	binding, err := registry.BindEmployee(ctx, emp.ID, mcp.BindEmployeeInput{MCPServerID: "mcp-collector"})
	if err != nil {
		t.Fatal(err)
	}
	sender := "/api/employees/" + emp.ID + "/job-sender"
	expect("GET", sender, collectorSecret, nil, 401)
	expect("GET", sender, bob.Token, nil, 403)
	expect("PUT", sender, admin, map[string]string{"sender": "owner"}, 403)
	if view := expect("GET", sender, alice.Token, nil, 200); view["sender"] != "bot" || view["problem"] == nil {
		t.Fatal(view)
	}
	expect("PUT", sender, alice.Token, map[string]string{"sender": "owner"}, 400)
	expect("PUT", sender, alice.Token, map[string]string{"sender": "bot", "owner": "bob"}, 400)
	expect("PUT", sender, alice.Token, map[string]string{"sender": "bot"}, 200)
	expect("PUT", sender, alice.Token, map[string]string{"sender": "bot"}, 400)
	path := "/api/employees/" + emp.ID + "/collector-writes"
	inputPolicy := map[string]any{"binding_id": binding.ID, "modes": map[string]string{"create_feishu_docx": "direct"}}
	expect("GET", path, bob.Token, nil, 403)
	expect("PUT", path, bob.Token, inputPolicy, 403)
	expect("GET", path, collectorSecret, nil, 401)
	expect("GET", path, alice.Token, nil, 200)
	saved := expect("PUT", path, alice.Token, inputPolicy, 200)["policy"].(map[string]any)
	if saved["updated_by"] != "alice" {
		t.Fatal(saved)
	}
	expect("PUT", path, alice.Token, inputPolicy, 400)
	saved["modes"] = map[string]string{}
	expect("PUT", path, admin, saved, 200)
	expect("POST", "/api/collector/pending-writes/unknown", alice.Token, map[string]any{"approve": true, "arguments": map[string]string{}}, 400)
	expect("GET", "/api/collector/pending-writes", collectorSecret, nil, 401)
}
