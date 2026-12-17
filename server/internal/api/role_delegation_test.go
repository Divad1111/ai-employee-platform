package api_test

import (
	"testing"

	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/mcp"
	"github.com/ai-employee-platform/server/internal/mcpauth"
)

func TestRoleDelegationAndLiveRevocation(t *testing.T) {
	ctx := t.Context()
	users := auth.NewMemoryUserStore()
	log := audit.NewMemory()
	svc := auth.NewService(users, auth.NewMemorySessionStore(), log)
	registry := mcp.NewService(mcp.NewMemoryStore(), nil)
	h := api.NewRouter(api.Deps{Auth: svc, Audit: log, MCP: registry, MCPAuth: mcpauth.NewService(mcpauth.NewMemoryStore())})
	hash, _ := auth.HashPassword("example-password")
	for _, role := range []string{"TEAM_LEAD", "MEMBER", "OTHER"} {
		if err := users.CreateRole(ctx, role, role, nil); err != nil {
			t.Fatal(err)
		}
	}
	sessions := map[string]string{}
	for id, role := range map[string]string{"root": "SUPER_ADMIN", "lead": "TEAM_LEAD", "other": "OTHER", "admin": "ADMIN"} {
		if err := users.Create(ctx, &auth.User{ID: id, Username: id, PasswordHash: hash, Roles: []string{role}}); err != nil {
			t.Fatal(err)
		}
		s, err := svc.Login(ctx, id, "example-password", "")
		if err != nil {
			t.Fatal(err)
		}
		sessions[id] = s.Token
	}
	request := func(id, method, path string, in any, want int) map[string]any {
		t.Helper()
		code, body := doJSON(t, h, method, "/api/"+path, sessions[id], in)
		if code != want {
			t.Fatalf("%s %s %s got %d want %d %v", id, method, path, code, want, body)
		}
		return body
	}
	set := func(role, perm, scope string, want int) {
		t.Helper()
		request("root", "PATCH", "roles/"+role+"/permissions", map[string]string{"permission": perm, "scope": scope}, want)
	}
	for _, p := range []string{"user.update", "role.update", "user.grant", "mcp.grant", "mcp.manage"} {
		set("TEAM_LEAD", p, "ALL", 200)
	}
	set("TEAM_LEAD", "*", "ALL", 403)
	set("TEAM_LEAD", "user.grant", "OWN", 403)
	set("TEAM_LEAD", "unknown", "ALL", 403)
	set("TEAM_LEAD", "user.update", "INVALID", 403)
	set("SUPER_ADMIN", "mcp.grant", "NONE", 403)
	request("lead", "PATCH", "roles/MEMBER/permissions", map[string]string{"permission": "system.write", "scope": "ALL"}, 403)
	patchRole := func(target, role string, want int) {
		t.Helper()
		request("lead", "PATCH", "users/"+target, map[string]any{"roles": []string{role}}, want)
	}
	patchRole("other", "MEMBER", 200)
	patchRole("other", "SUPER_ADMIN", 403)
	patchRole("other", "ADMIN", 403)
	patchRole("lead", "MEMBER", 403)
	patchRole("root", "MEMBER", 403)
	set("TEAM_LEAD", "user.grant", "NONE", 200)
	patchRole("other", "OTHER", 403)
	policy := map[string]bool{"can_write": true}
	request("lead", "PUT", "users/other/mcp-policy", policy, 200)
	request("lead", "PUT", "users/root/mcp-policy", policy, 403)
	set("TEAM_LEAD", "mcp.grant", "NONE", 200)
	request("lead", "PUT", "users/other/mcp-policy", policy, 403)
	set("ADMIN", "mcp.grant", "NONE", 200)
	request("admin", "PUT", "users/other/mcp-policy", policy, 403)
	server, err := registry.CreateServer(ctx, mcp.CreateServerInput{CreatedBy: "other", Name: "sample", Endpoint: "https://example.test/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	edit := map[string]any{"access_roles": []string{"OTHER"}}
	request("lead", "PUT", "mcp-servers/"+server.ID, edit, 200)
	set("TEAM_LEAD", "mcp.manage", "OWN", 200)
	request("lead", "PUT", "mcp-servers/"+server.ID, edit, 403)
	set("ADMIN", "mcp.manage", "NONE", 200)
	request("admin", "PUT", "mcp-servers/"+server.ID, edit, 403)
	for _, raw := range request("admin", "GET", "auth/me", nil, 200)["permissions"].([]any) {
		if raw.(map[string]any)["scope"] == "NONE" {
			t.Fatal("inactive grant in effective permissions")
		}
	}
}
