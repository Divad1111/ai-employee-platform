package mcp

import (
	"context"
	"database/sql"
	"os"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Runs against an isolated migrated database, never the deployment database.
func TestPostgresServiceAccessRoundTrip(t *testing.T) {
	dsn := os.Getenv("MCP_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL not configured")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	svc := NewService(NewPGStore(db), nil)
	s, err := svc.CreateServer(ctx, CreateServerInput{Name: "acl-roundtrip", Endpoint: "https://example.test/mcp", CreatedBy: "alice", AccessRoles: []string{"USER"}, ExportRoles: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.DeleteServer(ctx, s.ID)
	read, err := svc.GetServer(ctx, s.ID)
	if err != nil || read.CreatedBy != "alice" || len(read.AccessRoles) != 1 || len(read.ExportRoles) != 0 {
		t.Fatalf("read: %v %v", read, err)
	}
	_, err = svc.UpdateServer(ctx, s.ID, CreateServerInput{CreatedBy: "attacker", ExportRoles: []string{"USER"}})
	if err != nil {
		t.Fatal(err)
	}
	items, err := svc.ListServers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range items {
		if v.ID == s.ID {
			if v.CreatedBy != "alice" || v.Endpoint != s.Endpoint || !v.CanExport(Principal{UserID: "bob", Roles: []string{"USER"}}) {
				t.Fatal("update/list lost policy or ownership")
			}
			return
		}
	}
	t.Fatal("service missing from list")
}
