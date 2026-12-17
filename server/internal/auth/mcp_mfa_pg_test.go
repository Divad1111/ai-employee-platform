package auth_test

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/database"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// Use migrated database grants so memory defaults cannot hide migration drift.
func TestPostgresOrdinaryRolesDoNotRequireAdministratorMFA(t *testing.T) {
	dsn := os.Getenv("MCP_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL not configured")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	users := (&database.DB{SQL: db}).NewUserStore()
	svc := auth.NewService(users, auth.NewMemorySessionStore(), audit.NewMemory())
	svc.EnforceAdminMFA = true
	ctx := context.Background()
	grants, err := users.ListPermissionGrants(ctx, []string{"USER"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, grant := range grants {
		if grant.Code == "mcp.create" {
			found = true
			if grant.Scope != "OWN" {
				t.Fatalf("persisted USER mcp.create scope = %s, want OWN", grant.Scope)
			}
		}
	}
	if !found {
		t.Fatal("USER cannot create own MCP services")
	}
	for _, role := range []string{"USER", "OPERATOR", "VIEWER"} {
		if svc.RequiresMFA(ctx, []string{role}) {
			t.Errorf("persisted %s grants unexpectedly require admin MFA", role)
		}
	}
	for _, role := range []string{"ADMIN", "SUPER_ADMIN"} {
		if !svc.RequiresMFA(ctx, []string{role}) {
			t.Errorf("%s bypasses admin MFA", role)
		}
	}
}
