package api_test

import (
	"context"
	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/collector"
	"github.com/ai-employee-platform/server/internal/mcpauth"
	"github.com/ai-employee-platform/server/internal/secret"
	"testing"
)

func TestCollectorAppReadGrantRequiresPermission(t *testing.T) {
	ctx := context.Background()
	users := auth.NewMemoryUserStore()
	hash, _ := auth.HashPassword("test-password")
	for _, u := range []*auth.User{{ID: "alice", Username: "alice", PasswordHash: hash, Status: auth.StatusActive, Roles: []string{"USER"}}, {ID: "admin", Username: "admin", PasswordHash: hash, Status: auth.StatusActive, Roles: []string{"ADMIN"}}} {
		if err := users.Create(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	authSvc := auth.NewService(users, auth.NewMemorySessionStore(), audit.NewMemory())
	vault, _ := secret.NewMemoryVault()
	svc := collector.NewService(collector.NewMemoryStore(), secret.NewManager(vault, secret.NewMemoryBindings(), nil))
	svc.PlatformApp = func() (string, string, error) { return "app", "secret", nil }
	target, err := svc.SaveTarget(ctx, "alice", collector.Target{Name: "test", Source: "wiki", URL: "https://feishu.cn/docx/test", Config: map[string]any{"identity": "auto"}})
	if err != nil {
		t.Fatal(err)
	}
	h := api.NewRouter(api.Deps{Auth: authSvc, MCPAuth: mcpauth.NewService(mcpauth.NewMemoryStore()), Collector: svc})
	alice, _ := authSvc.Login(ctx, "alice", "test-password", "")
	admin, _ := authSvc.Login(ctx, "admin", "test-password", "")
	// Revoking one role capability must not silently fall back to workflow or user permissions.
	for _, tc := range []struct{ perm, method, path string }{
		{"collector.source.read", "GET", "/api/collector/sources"},
		{"collector.subscription.manage", "GET", "/api/collector/records/target"},
		{"collector.rule.manage", "GET", "/api/collector/records/rule"},
		{"collector.history.read", "GET", "/api/collector/records/run"},
		{"collector.source.run", "POST", "/api/collector/targets/" + target.ID + "/scan"},
	} {
		if err := users.SetRolePermissionScope(ctx, "USER", tc.perm, "NONE"); err != nil {
			t.Fatal(err)
		}
		status, _ := doJSON(t, h, tc.method, tc.path, alice.Token, nil)
		if status != 403 {
			t.Fatalf("%s after revoke: %d", tc.path, status)
		}
		if err := users.SetRolePermissionScope(ctx, "USER", tc.perm, "OWN"); err != nil {
			t.Fatal(err)
		}
	}
	if err := users.SetRolePermissionScope(ctx, "USER", "collector.source.update", "OWN"); err != nil {
		t.Fatal(err)
	}
	if c, _ := doJSON(t, h, "PUT", "/api/collector/sources/"+target.SourceID, alice.Token, map[string]any{}); c != 403 {
		t.Fatal("OWN changed global source", c)
	}
	if c, _ := doJSON(t, h, "GET", "/api/collector/sources?owner_id=admin", alice.Token, nil); c != 403 {
		t.Fatal("cross-owner sources", c)
	}
	if c, _ := doJSON(t, h, "GET", "/api/collector/sources", alice.Token, nil); c != 200 {
		t.Fatal("own source unavailable", c)
	}
	if err := users.SetRolePermissionScope(ctx, "USER", "collector.source.create", "NONE"); err != nil {
		t.Fatal(err)
	}
	if c, _ := doJSON(t, h, "POST", "/api/collector/targets", alice.Token, map[string]any{"source": "wiki", "url": "https://feishu.cn/docx/second", "name": "new"}); c != 403 {
		t.Fatal("created without permission", c)
	}
	path := "/api/collector/targets/" + target.ID + "/app-read"
	code, _ := doJSON(t, h, "PUT", path, alice.Token, map[string]bool{"enabled": true})
	if code != 403 {
		t.Fatalf("ordinary grant: %d", code)
	}
	code, body := doJSON(t, h, "PUT", path+"?owner_id=alice", admin.Token, map[string]bool{"enabled": true})
	if code != 200 {
		t.Fatalf("admin grant: %d %v", code, body)
	}
	if err := users.SetRolePermissionScope(ctx, "ADMIN", "collector.grant", "NONE"); err != nil {
		t.Fatal(err)
	}
	code, _ = doJSON(t, h, "PUT", path+"?owner_id=alice", admin.Token, map[string]bool{"enabled": false})
	if code != 403 {
		t.Fatal("revoked admin could grant app access")
	}
	if err := users.CreateRole(ctx, "DELEGATE", "", []auth.PermissionGrant{{Code: "collector.grant", Scope: "ALL"}, {Code: "workflow.write", Scope: "ALL"}, {Code: "user.update", Scope: "ALL"}}); err != nil {
		t.Fatal(err)
	}
	if err := users.SetRoles(ctx, "admin", []string{"DELEGATE"}); err != nil {
		t.Fatal(err)
	}
	code, body = doJSON(t, h, "PUT", path+"?owner_id=alice", admin.Token, map[string]bool{"enabled": false})
	if code != 200 {
		t.Fatalf("delegated app grant failed: %d %v", code, body)
	}
	code, _ = doJSON(t, h, "GET", "/api/collector/records/app_read_grant", alice.Token, nil)
	if code != 400 {
		t.Fatalf("internal grant records exposed: %d", code)
	}
	code, _ = doJSON(t, h, "PUT", path+"?owner_id=alice", admin.Token, map[string]bool{"enabled": false})
	if code != 200 {
		t.Fatalf("admin revoke: %d", code)
	}
}
