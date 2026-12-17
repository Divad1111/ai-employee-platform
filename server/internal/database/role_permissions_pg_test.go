package database_test

import (
	"database/sql"
	"os"
	"testing"

	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/database"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestPostgresRoleAssignments(t *testing.T) {
	dsn := os.Getenv("MCP_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated migrated database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	users := (&database.DB{SQL: db}).NewUserStore()
	roles, err := users.ListRoles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	scopes := map[string]string{}
	for _, role := range roles {
		for _, g := range role.Grants {
			scopes[role.Name+"/"+g.Code] = g.Scope
		}
	}
	for key, want := range map[string]string{"SUPER_ADMIN/*": "ALL", "USER/mcp.manage": "OWN", "USER/automation.write": "OWN", "ADMIN/mcp.manage": "ALL", "ADMIN/mcp.grant": "ALL", "ADMIN/collector.grant": "ALL"} {
		if scopes[key] != want {
			t.Errorf("%s=%s want %s", key, scopes[key], want)
		}
	}
	user := &auth.User{Username: "rbac-assignment-fixture", PasswordHash: "unused", Roles: []string{"USER"}}
	if err := users.Create(ctx, user); err != nil {
		t.Fatal(err)
	}
	defer db.Exec("DELETE FROM users WHERE id=$1::uuid", user.ID)
	if err := users.Create(ctx, &auth.User{Username: user.Username, PasswordHash: "duplicate", Roles: []string{"ADMIN"}}); err == nil {
		t.Fatal("duplicate username accepted")
	}
	if err := users.SetRoles(ctx, user.ID, []string{"VIEWER", "超级管理员"}); err == nil {
		t.Fatal("role description accepted")
	}
	u, err := users.FindByID(ctx, user.ID)
	if err != nil || u == nil || u.PasswordHash != "unused" || len(u.Roles) != 1 || u.Roles[0] != "USER" {
		t.Fatalf("failed operation changed original account: %v", err)
	}
	if err := users.SetRoles(ctx, user.ID, []string{"VIEWER"}); err != nil {
		t.Fatal(err)
	}
	u, err = users.FindByID(ctx, user.ID)
	if err != nil || u == nil || len(u.Roles) != 1 || u.Roles[0] != "VIEWER" {
		t.Fatalf("assignment failed: %v", err)
	}
}
