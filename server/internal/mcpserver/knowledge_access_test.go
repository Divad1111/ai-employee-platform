package mcpserver_test

import (
	"context"
	"testing"

	"github.com/ai-employee-platform/server/internal/mcpauth"
	"github.com/ai-employee-platform/server/internal/mcpserver"
	"github.com/ai-employee-platform/server/internal/workflowmcp"
)

func TestEmployeeKnowledgeWriteIsExactAndRevocable(t *testing.T) {
	ctx := context.Background()
	store := workflowmcp.NewMemoryStore()
	wf := workflowmcp.NewService(store)
	if err := store.UpsertWorkflow(ctx, &workflowmcp.Workflow{ID: "wf", KnowledgeRefs: []string{"sg"}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"E", "other"} {
		if err := wf.GrantWorkflow(ctx, id, "wf", "admin"); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"sg/a.md", "sg/b.md", "outside.md"} {
		if _, _, err := wf.UpsertKnowledgeMD(ctx, path, "# original", ""); err != nil {
			t.Fatal(err)
		}
	}
	tokens := mcpauth.NewService(mcpauth.NewMemoryStore())
	issue := func(id, scope string) string {
		v, err := tokens.IssueFor(ctx, mcpauth.Workflow, mcpauth.SubjectEmployee, id, scope, "employee-session", "scheduler", 0)
		if err != nil {
			t.Fatal(err)
		}
		return v.Secret
	}
	token := issue("E", mcpauth.ScopeEmployeeWorkflow)
	h := (&mcpserver.Server{WF: wf, MCPAuth: tokens}).Handler()
	check := func(token, name, path, version string, ok bool) {
		t.Helper()
		out := callTool(t, h, token, name, map[string]any{"id": "sg/a", "path": path, "content": "# updated", "expected_version": version})
		failed, _ := out["isError"].(bool)
		if ok == failed {
			t.Fatalf("unexpected response for %s %s: %v", name, path, out)
		}
	}
	grant := func(ids ...string) {
		t.Helper()
		view, err := store.KnowledgeAccess(ctx, "E", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.KnowledgeAccess(ctx, "E", &workflowmcp.AccessChange{IDs: ids, Actor: "admin", Revision: view.Revision}); err != nil {
			t.Fatal(err)
		}
	}
	check(token, "upsert_knowledge", "sg/a.md", "1.0.0", false)
	grant("sg/a")
	check(issue("E", mcpauth.ScopeRead), "upsert_knowledge", "sg/a.md", "1.0.0", false)
	check(issue("other", mcpauth.ScopeEmployeeWorkflow), "upsert_knowledge", "sg/a.md", "1.0.0", false)
	for _, path := range []string{"sg/b.md", "sg/new.md", "sg/a", "outside.md", "sg/../sg/a.md"} {
		check(token, "upsert_knowledge", path, "1.0.0", false)
	}
	check(token, "delete_knowledge", "sg/a.md", "1.0.0", false)
	check(token, "upsert_knowledge", "sg/a.md", "", false)
	check(token, "upsert_knowledge", "sg/a.md", "1.0.0", true)
	check(token, "upsert_knowledge", "sg/a.md", "1.0.0", false)
	grant([]string{}...)
	check(token, "upsert_knowledge", "sg/a.md", "1.0.1", false)
	grant("sg/a")
	if err := wf.RevokeWorkflow(ctx, "E", "wf"); err != nil {
		t.Fatal(err)
	}
	check(token, "upsert_knowledge", "sg/a.md", "1.0.1", false)
}
