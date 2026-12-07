package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/employee"
	"github.com/ai-employee-platform/server/internal/eventbus"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/mcp"
	"github.com/ai-employee-platform/server/internal/mcpauth"
)

func TestOrdinaryUserAccessWithoutAdministratorTOTPEnrollment(t *testing.T) {
	ctx := context.Background()
	users := auth.NewMemoryUserStore()
	// Reproduce the persisted grant from migration 000039, rather than just
	// relying on the memory store's different OWN default.
	if err := users.SetRolePermissionScope(ctx, "USER", "mcp.create", "ALL"); err != nil {
		t.Fatal(err)
	}
	hash, _ := auth.HashPassword("user-password-123")
	u := &auth.User{ID: "ordinary", Username: "ordinary", PasswordHash: hash, Roles: []string{"USER"}, Status: auth.StatusActive}
	if err := users.Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	if err := users.SeedAdmin("manager", "admin-password-123", "Manager"); err != nil {
		t.Fatal(err)
	}
	aud := audit.NewMemory()
	service := auth.NewService(users, auth.NewMemorySessionStore(), aud)
	service.EnforceAdminMFA = true
	bus := eventbus.New(10)
	h := api.NewRouter(api.Deps{
		Auth:      service,
		Jobs:      job.NewService(job.NewMemoryStore(), aud, bus),
		Employees: employee.NewService(employee.NewMemoryStore(), aud, bus),
		MCP:       mcp.NewService(mcp.NewMemoryStore(), nil),
		MCPAuth:   mcpauth.NewService(mcpauth.NewMemoryStore()),
	})
	session, err := service.Login(ctx, u.Username, "user-password-123", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/jobs", "/api/users/ordinary", "/api/mcp-servers", "/api/me/mcp-export-options"} {
		code, body := doJSON(t, h, http.MethodGet, path, session.Token, nil)
		if code != http.StatusOK {
			t.Fatalf("ordinary user blocked at %s: %d %v", path, code, body)
		}
	}
	code, body := doJSON(t, h, http.MethodPost, "/api/mcp-servers", session.Token,
		map[string]string{"name": "my-service", "endpoint": "https://example.test/mcp", "created_by": "manager"})
	if code != http.StatusCreated || body["server"].(map[string]any)["created_by"] != u.ID {
		t.Fatalf("ordinary user's MCP creation must remain self-owned: %d %v", code, body)
	}
	// MFA policy follows live privileges; correcting them restores the same
	// existing session, without forcing a logout or TOTP enrollment.
	if err := users.SetRolePermissionScope(ctx, "USER", "workflow.write", "ALL"); err != nil {
		t.Fatal(err)
	}
	if code, _ := doJSON(t, h, http.MethodGet, "/api/jobs", session.Token, nil); code != http.StatusForbidden {
		t.Fatal("real global management privilege bypassed MFA")
	}
	if err := users.SetRolePermissionScope(ctx, "USER", "workflow.write", "OWN"); err != nil {
		t.Fatal(err)
	}
	if code, _ := doJSON(t, h, http.MethodGet, "/api/jobs", session.Token, nil); code != http.StatusOK {
		t.Fatal("corrected session still blocked by MFA")
	}
	admin, err := service.Login(ctx, "manager", "admin-password-123", "")
	if err != nil {
		t.Fatal(err)
	}
	code, body = doJSON(t, h, http.MethodGet, "/api/jobs", admin.Token, nil)
	if code != http.StatusForbidden || body["needs_mfa_enrollment"] != true {
		t.Fatalf("administrator MFA bypassed: %d %v", code, body)
	}
}
