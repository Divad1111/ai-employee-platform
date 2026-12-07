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

func TestCollectorAppReadGrantRequiresAdministrator(t *testing.T) {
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
	path := "/api/collector/targets/" + target.ID + "/app-read"
	code, _ := doJSON(t, h, "PUT", path, alice.Token, map[string]bool{"enabled": true})
	if code != 403 {
		t.Fatalf("ordinary grant: %d", code)
	}
	code, body := doJSON(t, h, "PUT", path+"?owner_id=alice", admin.Token, map[string]bool{"enabled": true})
	if code != 200 {
		t.Fatalf("admin grant: %d %v", code, body)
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
