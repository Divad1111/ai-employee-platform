package api_test

import (
	"context"
	"testing"

	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/employee"
	"github.com/ai-employee-platform/server/internal/workflowmcp"
)

func TestKnowledgeAccessAPI(t *testing.T) {
	ctx := context.Background()
	log := audit.NewMemory()
	users := auth.NewMemoryUserStore()
	if err := users.SeedAdmin("admin", "admin123", "Admin"); err != nil {
		t.Fatal(err)
	}
	service := auth.NewService(users, auth.NewMemorySessionStore(), log)
	employees := employee.NewService(employee.NewMemoryStore(), log, nil)
	emp, err := employees.Create(ctx, employee.CreateInput{Name: "collector"}, "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	store := workflowmcp.NewMemoryStore()
	wf := workflowmcp.NewService(store)
	if err := store.UpsertWorkflow(ctx, &workflowmcp.Workflow{ID: "w", KnowledgeRefs: []string{"sg/a"}}); err != nil {
		t.Fatal(err)
	}
	if err := wf.GrantWorkflow(ctx, emp.ID, "w", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := wf.UpsertKnowledgeMD(ctx, "sg/a.md", "# first", ""); err != nil {
		t.Fatal(err)
	}
	h := api.NewRouter(api.Deps{Auth: service, Employees: employees, WorkflowMCP: wf, Audit: log})
	admin := login(t, h)
	path := "/api/employees/" + emp.ID + "/knowledge-access"
	if code, _ := doJSON(t, h, "GET", path, "", nil); code != 401 {
		t.Fatal(code)
	}
	hash, err := auth.HashPassword("operator-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := users.Create(ctx, &auth.User{ID: "op", Username: "limited", PasswordHash: hash, Roles: []string{"OPERATOR"}}); err != nil {
		t.Fatal(err)
	}
	limited, err := service.Login(ctx, "limited", "operator-test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := doJSON(t, h, "PUT", path, limited.Token, map[string]any{}); code != 403 {
		t.Fatal("operator", code)
	}
	code, v := doJSON(t, h, "GET", path, admin, nil)
	if code != 200 || v["revision"] == nil {
		t.Fatal(code, v)
	}
	payload := map[string]any{"ids": []string{"sg/a"}, "revision": v["revision"]}
	if code, out := doJSON(t, h, "PUT", path, admin, payload); code != 200 {
		t.Fatal(code, out)
	}
	if code, _ := doJSON(t, h, "PUT", path, admin, payload); code != 409 {
		t.Fatal("stale", code)
	}
	if _, err := wf.EditEmployeeKnowledge(ctx, emp.ID, "sg/a.md", "# second", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	code, history := doJSON(t, h, "GET", path+"/history", admin, nil)
	if code != 200 || len(history["items"].([]any)) != 2 {
		t.Fatal(code, history)
	}
	event := history["items"].([]any)[0].(map[string]any)
	grant := history["items"].([]any)[1].(map[string]any)
	if grant["actor_name"] != "Admin" || grant["action"] != "grant" || grant["old_version"] != "" {
		t.Fatal(grant)
	}
	if event["action"] != "update" || event["actor_name"] != "collector" || event["previous"] != nil || event["old_version"] != "1.0.0" || event["new_version"] != "1.0.1" {
		t.Fatal(event)
	}
	code, out := doJSON(t, h, "POST", path+"/restore", admin, map[string]any{"id": event["id"], "path": "sg/a.md", "expected_version": "1.0.1"})
	if code != 200 || out["version"] != "1.0.2" {
		t.Fatal(code, out)
	}
	code, history = doJSON(t, h, "GET", path+"/history", admin, nil)
	restore := history["items"].([]any)[0].(map[string]any)
	if code != 200 || restore["actor_name"] != "Admin" || restore["action"] != "restore" {
		t.Fatal(code, history)
	}

	// Replacing the live workflow declaration must invalidate writes without a new grant request.
	if err := store.UpsertWorkflow(ctx, &workflowmcp.Workflow{ID: "w", KnowledgeRefs: []string{"sg/b"}}); err != nil {
		t.Fatal(err)
	}
	code, v = doJSON(t, h, "GET", path, admin, nil)
	if code != 200 || v["items"].([]any)[0].(map[string]any)["readable"] != false {
		t.Fatal(code, v)
	}
	if _, err := wf.EditEmployeeKnowledge(ctx, emp.ID, "sg/a.md", "# blocked", "1.0.2"); err != workflowmcp.ErrUnauthorized {
		t.Fatal(err)
	}
}
