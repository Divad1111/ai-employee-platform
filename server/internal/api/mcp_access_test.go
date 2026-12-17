package api_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/mcp"
	"github.com/ai-employee-platform/server/internal/mcpauth"
	"github.com/ai-employee-platform/server/internal/mcpserver"
	"github.com/ai-employee-platform/server/internal/workflowmcp"
)

func TestMCPServiceRolesAndPermanentExport(t *testing.T) {
	ctx := context.Background()
	users := auth.NewMemoryUserStore()
	hash, _ := auth.HashPassword("test-password")
	for id, roles := range map[string][]string{"alice": {"USER"}, "bob": {"VIEWER"}, "admin": {"ADMIN"}} {
		if err := users.Create(ctx, &auth.User{ID: id, Username: id, PasswordHash: hash, Status: auth.StatusActive, Roles: roles}); err != nil {
			t.Fatal(err)
		}
	}
	authSvc := auth.NewService(users, auth.NewMemorySessionStore(), audit.NewMemory())
	registry := mcp.NewService(mcp.NewMemoryStore(), nil)
	registry.ResolvePrincipal = func(ctx context.Context, id string) (mcp.Principal, error) {
		u, err := users.FindByID(ctx, id)
		if err != nil || u == nil || u.Status != auth.StatusActive {
			return mcp.Principal{}, auth.ErrForbidden
		}
		grants, err := users.ListPermissionGrants(ctx, u.Roles)
		return mcp.NewPrincipal(u.ID, u.Roles, grants), err
	}
	store := mcpauth.NewMemoryStore()
	tokens := mcpauth.NewService(store)
	h := api.NewRouter(api.Deps{Auth: authSvc, MCP: registry, MCPAuth: tokens})
	sessions := map[string]string{}
	for _, id := range []string{"alice", "bob", "admin"} {
		s, err := authSvc.Login(ctx, id, "test-password", "")
		if err != nil {
			t.Fatal(err)
		}
		sessions[id] = s.Token
	}
	expect := func(who, method, path string, body any, want int) map[string]any {
		t.Helper()
		code, data := doJSON(t, h, method, path, sessions[who], body)
		if code != want {
			t.Fatalf("%s %s %s: %d want %d: %v", who, method, path, code, want, data)
		}
		return data
	}
	created := expect("alice", "POST", "/api/mcp-servers", map[string]any{
		"name": "private-jira", "endpoint": "https://jira.example/mcp", "created_by": "bob", "config": map[string]any{"headers": map[string]string{"X-Key": "synthetic-shared"}},
	}, 201)["server"].(map[string]any)
	id := created["id"].(string)
	if created["created_by"] != "alice" || len(created["access_roles"].([]any)) != 0 || len(created["export_roles"].([]any)) != 0 {
		t.Fatal("new service not private or creator spoofed")
	}
	path := "/api/mcp-servers/" + id
	expect("bob", "GET", path, nil, 404)
	expect("bob", "PUT", path, map[string]any{"access_roles": []string{"*"}}, 403)
	expect("bob", "DELETE", path, nil, 403)
	expect("bob", "POST", "/api/mcp-servers", map[string]string{"name": "forbidden"}, 403)
	expect("alice", "PUT", path, map[string]any{"access_roles": []string{"missing-role"}}, 400)
	privateList := expect("bob", "GET", "/api/mcp-servers", nil, 200)
	if len(privateList["items"].([]any)) != 2 {
		t.Fatal("private service leaked or builtins missing")
	}
	selection := map[string]any{"format": "json", "servers": []map[string]string{{"server_id": id}}}
	expect("bob", "POST", "/api/me/mcp-export", selection, 400)
	expect("alice", "PUT", path, map[string]any{"access_roles": []string{"VIEWER"}}, 200)
	view := expect("bob", "GET", path, nil, 200)["server"].(map[string]any)
	if view["config"] != nil || view["endpoint"] != "" || view["can_manage"] != false || view["can_export"] != false {
		t.Fatal("access grant leaked shared config or management/export rights")
	}
	expect("bob", "POST", "/api/me/mcp-export", selection, 400)
	options := expect("bob", "GET", "/api/me/mcp-export-options", nil, 200)
	if len(options["servers"].([]any)) != 2 {
		t.Fatal("catalog ignored separate export grant")
	}
	expect("alice", "PUT", path, map[string]any{"export_roles": []string{"VIEWER"}}, 200)
	exported := expect("bob", "POST", "/api/me/mcp-export", selection, 200)
	if strings.Contains(exported["content"].(string), "synthetic-shared") {
		t.Fatal("shared credential exported")
	}
	srv, _ := registry.GetServer(ctx, id)
	if srv.Endpoint != "https://jira.example/mcp" {
		t.Fatal("role-only edit erased endpoint")
	}
	// A role change affects the existing session and export immediately.
	if err := users.SetRoles(ctx, "bob", []string{}); err != nil {
		t.Fatal(err)
	}
	expect("bob", "GET", path, nil, 404)
	expect("bob", "POST", "/api/me/mcp-export", selection, 400)
	// Losing create permission does not lose ownership of an existing service.
	if err := users.SetRolePermissionScope(ctx, "USER", "mcp.create", "NONE"); err != nil {
		t.Fatal(err)
	}
	expect("alice", "POST", "/api/mcp-servers", map[string]string{"name": "new"}, 403)
	expect("alice", "PUT", path, map[string]any{"access_roles": []string{}}, 200)
	expect("admin", "PUT", path, map[string]any{"access_roles": []string{"USER"}}, 200)
	// New builtin delegations can be permanent; the default remains 90 days.
	canUse := func(ctx context.Context, user, service string, external bool) bool {
		builtin, ok := mcpauth.FindBuiltin(service)
		return ok && registry.UserCanAccess(ctx, user, builtin.ID, external)
	}
	mcpHandler := (&mcpserver.Server{WF: workflowmcp.NewService(workflowmcp.NewMemoryStore()), Auth: authSvc, MCPAuth: tokens, CanUse: canUse}).Handler()
	call := func(secret string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Header.Set("Authorization", "Bearer "+secret)
		out := httptest.NewRecorder()
		mcpHandler.ServeHTTP(out, r)
		if out.Code != want {
			t.Fatalf("MCP call: %d want %d", out.Code, want)
		}
	}
	for _, format := range []string{"json", "codex"} {
		result := expect("alice", "POST", "/api/me/mcp-export", map[string]any{"format": format, "never_expires": true, "servers": []map[string]string{{"server_id": "mcp-workflow"}, {"server_id": "mcp-collector"}}}, 200)
		for _, raw := range result["tokens"].([]any) {
			meta := raw.(map[string]any)
			if meta["never_expires"] != true || meta["expires_at"] != nil {
				t.Fatal("permanent export has expiry")
			}
		}
		if format != "json" {
			continue
		}
		var cfg mcp.ClientConfig
		if err := json.Unmarshal([]byte(result["content"].(string)), &cfg); err != nil {
			t.Fatal(err)
		}
		secret := strings.TrimPrefix(cfg.MCPServers[mcpauth.Workflow].Headers["Authorization"], "Bearer ")
		tokenID := result["token"].(map[string]any)["id"].(string)
		call(secret, 200)
		// Export-only revocation is enforced on already exported credentials.
		expect("admin", "PUT", "/api/mcp-servers/mcp-workflow", map[string]any{"export_roles": []string{}}, 200)
		call(secret, 401)
		expect("alice", "POST", "/api/me/mcp-tokens", map[string]any{"never_expires": true}, 400)
		expect("admin", "PUT", "/api/mcp-servers/mcp-workflow", map[string]any{"export_roles": []string{"*"}}, 200)
		call(secret, 200)
		expect("admin", "PUT", "/api/mcp-servers/mcp-workflow", map[string]any{"access_roles": []string{}}, 200)
		call(secret, 401)
		expect("admin", "PUT", "/api/mcp-servers/mcp-workflow", map[string]any{"access_roles": []string{"*"}}, 200)
		call(secret, 200)
		// Missing expiry without the explicit new marker remains invalid.
		meta, _ := tokens.Get(ctx, tokenID)
		meta.NeverExpires = false
		if err := store.Update(ctx, meta); err != nil {
			t.Fatal(err)
		}
		call(secret, 401)
		meta.NeverExpires = true
		if err := store.Update(ctx, meta); err != nil {
			t.Fatal(err)
		}
		expect("bob", "DELETE", "/api/me/mcp-tokens/"+tokenID, nil, 404)
		expect("alice", "DELETE", "/api/me/mcp-tokens/"+tokenID, nil, 204)
		call(secret, 401)
	}
	finite := expect("alice", "POST", "/api/me/mcp-tokens", map[string]any{}, 201)["token"].(map[string]any)
	expiry, err := time.Parse(time.RFC3339Nano, finite["expires_at"].(string))
	if err != nil || finite["never_expires"] != false || time.Until(expiry) < 89*24*time.Hour || time.Until(expiry) > 90*24*time.Hour {
		t.Fatal("default lifetime changed")
	}
	expect("alice", "POST", "/api/me/mcp-tokens", map[string]any{"never_expires": true, "scope": "WRITE"}, 403)
}
