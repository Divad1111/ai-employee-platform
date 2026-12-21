package workflowmcp

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestKnowledgeAccessInMemory(t *testing.T) {
	testKnowledgeAccess(t, NewMemoryStore())
}

func TestKnowledgeAccessPostgres(t *testing.T) {
	dsn := os.Getenv("KNOWLEDGE_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL not configured")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	raw, err := os.ReadFile("../../../migrations/000048_employee_knowledge_write.sql")
	if err != nil {
		t.Fatal(err)
	}
	ddl := `CREATE TEMP TABLE employees(id text PRIMARY KEY);
 INSERT INTO employees VALUES('E');
 CREATE TEMP TABLE workflows(id text PRIMARY KEY,knowledge_refs jsonb);
 INSERT INTO workflows VALUES('wf','["sg"]');
 CREATE TEMP TABLE employee_workflows(employee_id text, workflow_id text);
 INSERT INTO employee_workflows VALUES ('E','wf');
 CREATE TEMP TABLE knowledge_docs(id text PRIMARY KEY,path text UNIQUE,namespace text,title text,source text,content text,metadata jsonb,aliases jsonb,version text,created_at timestamptz,updated_at timestamptz);
 CREATE TEMP TABLE knowledge_chunks(doc_id text,chunk_index int,heading text,content text,tokens text,tsv tsvector);`
	if _, err = db.Exec(ddl + strings.ReplaceAll(strings.Split(string(raw), "-- +goose Down")[0], "CREATE TABLE", "CREATE TEMP TABLE")); err != nil {
		t.Fatal(err)
	}
	testKnowledgeAccess(t, NewPostgresStore(db))
}

func testKnowledgeAccess(t *testing.T, store Store) {
	ctx := context.Background()
	if m, ok := store.(*MemoryStore); ok {
		m.workflows["wf"] = &Workflow{ID: "wf", KnowledgeRefs: []string{"sg"}}
		if err := m.GrantWorkflow(ctx, EmployeeGrant{EmployeeID: "E", WorkflowID: "wf"}); err != nil {
			t.Fatal(err)
		}
	}
	svc := NewService(store)
	for _, path := range []string{"sg/a.md", "sg/b.md", "other/c.md"} {
		if _, _, err := svc.UpsertKnowledgeMD(ctx, path, "---\nsource: base\ncustom: keep\n---\n# original", ""); err != nil {
			t.Fatal(err)
		}
	}
	v, err := store.KnowledgeAccess(ctx, "E", nil)
	if err != nil || len(v.Items) != 2 || v.Items[0].Writable {
		t.Fatal(v, err)
	}
	change := &AccessChange{Actor: "admin", IDs: []string{"sg/a", "other/c"}, Revision: v.Revision}
	if _, err = store.KnowledgeAccess(ctx, "E", change); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	change.IDs = []string{"sg/a", "sg/b"}
	if _, err = store.KnowledgeAccess(ctx, "E", change); err != nil {
		t.Fatal(err)
	}
	if _, err = store.KnowledgeAccess(ctx, "E", change); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	updated, err := svc.EditEmployeeKnowledge(ctx, "E", "sg/a.md", "---\nid: override\nsource: override\n---\n# changed", "1.0.0")
	if err != nil || updated.Version != "1.0.1" || updated.Metadata["custom"] != "keep" || updated.Source != "base" || len(updated.Aliases) != 0 {
		t.Fatal(updated, err)
	}
	if _, err = svc.EditEmployeeKnowledge(ctx, "E", "sg/a.md", "old", "1.0.0"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	history, err := store.KnowledgeHistory(ctx, "E", 0)
	if err != nil || len(history) != 3 || history[0].Action != "update" || history[0].Previous != nil {
		t.Fatal(history, err)
	}
	restore := KnowledgeEdit{Actor: "admin", EmployeeID: "E", Path: "sg/a.md", ExpectedVersion: "1.0.1", RestoreID: history[0].ID}
	restored, err := store.CommitKnowledgeEdit(ctx, restore)
	if err != nil || !strings.Contains(restored.Content, "original") || restored.Version != "1.0.2" {
		t.Fatal(restored, err)
	}
	if _, err := store.CommitKnowledgeEdit(ctx, restore); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	v, err = store.KnowledgeAccess(ctx, "E", nil)
	if err != nil {
		t.Fatal(err)
	}
	change.Revision = v.Revision
	change.IDs = []string{}
	if _, err = store.KnowledgeAccess(ctx, "E", change); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.EditEmployeeKnowledge(ctx, "E", "sg/a.md", "no", "1.0.2"); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
}
