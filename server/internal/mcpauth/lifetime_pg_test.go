package mcpauth

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestPostgresPermanentTokenRevocation(t *testing.T) {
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
	store := NewPostgresStore(db)
	svc := NewService(store)
	issued, err := svc.IssueFor(ctx, Workflow, SubjectExternalUser, "pg-test-user", ScopeRead, "lifetime test", "pg-test-user", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Delete(ctx, issued.Token.ID)
	stale, err := svc.Validate(ctx, issued.Secret)
	if err != nil || !stale.NeverExpires || stale.ExpiresAt != nil {
		t.Fatal("permanent token did not roundtrip")
	}
	listed, err := svc.ListBySubject(ctx, SubjectExternalUser, "pg-test-user")
	if err != nil || len(listed) != 1 || !listed[0].NeverExpires {
		t.Fatal("list lost lifetime flag")
	}
	if err := svc.Revoke(ctx, issued.Token.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Validate(ctx, issued.Secret); !errors.Is(err, ErrRevoked) {
		t.Fatal("stale usage update revived revoked permanent token")
	}
}
