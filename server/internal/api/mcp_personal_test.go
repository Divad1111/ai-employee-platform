package api_test

import (
	"context"
	"encoding/json"
	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/mcp"
	"github.com/ai-employee-platform/server/internal/mcpauth"
	"github.com/ai-employee-platform/server/internal/secret"
	"strings"
	"testing"
)

func TestPersonalMCPExportUsesOnlyCallerCredentials(t *testing.T) {
	ctx := context.Background()
	users := auth.NewMemoryUserStore()
	hash, _ := auth.HashPassword("test-password")
	for _, id := range []string{"alice", "bob"} {
		if err := users.Create(ctx, &auth.User{ID: id, Username: id, PasswordHash: hash, Status: auth.StatusActive}); err != nil {
			t.Fatal(err)
		}
	}
	authSvc := auth.NewService(users, auth.NewMemorySessionStore(), audit.NewMemory())
	vault, _ := secret.NewMemoryVault()
	registry := mcp.NewService(mcp.NewMemoryStore(), secret.NewManager(vault, secret.NewMemoryBindings(), nil))
	srv, err := registry.CreateServer(ctx, mcp.CreateServerInput{AccessRoles: []string{"*"}, ExportRoles: []string{"*"}, Name: "jira", Endpoint: "https://jira.example/mcp", Config: map[string]any{"headers": map[string]string{"Authorization": "shared-secret", "X-Admin": "admin-secret"}}})
	if err != nil {
		t.Fatal(err)
	}
	tokens := mcpauth.NewService(mcpauth.NewMemoryStore())
	h := api.NewRouter(api.Deps{Auth: authSvc, MCP: registry, MCPAuth: tokens})
	alice, _ := authSvc.Login(ctx, "alice", "test-password", "")
	bob, _ := authSvc.Login(ctx, "bob", "test-password", "")
	create := func(session, value string) string {
		t.Helper()
		status, out := doJSON(t, h, "POST", "/api/me/mcp-credentials", session, map[string]any{"owner_type": "USER", "owner_id": "bob", "credential_name": "mine", "provider": "jira", "auth_type": "bearer", "secret_value": value})
		if status != 201 {
			t.Fatalf("create: %d %v", status, out)
		}
		id := out["credential"].(map[string]any)["id"].(string)
		return id
	}
	aid := create(alice.Token, "alice-secret")
	bid := create(bob.Token, "bob-secret")
	owned, _ := registry.GetCredential(ctx, aid)
	if owned.AuthType != mcp.AuthTypePAT {
		t.Fatal("legacy Jira type not normalized")
	}
	if owned.OwnerID != "alice" {
		t.Fatal("caller could forge credential ownership")
	}
	_, _ = registry.BindEmployee(ctx, "employee-bob", mcp.BindEmployeeInput{MCPServerID: srv.ID, CredentialID: bid})
	code, options := doJSON(t, h, "GET", "/api/me/mcp-export-options", alice.Token, nil)
	raw, _ := json.Marshal(options)
	if code != 200 || strings.Contains(string(raw), bid) || strings.Contains(string(raw), "secret") {
		t.Fatalf("catalog leaked credential/config: %d", code)
	}
	export := func(credential, format string) (int, map[string]any) {
		return doJSON(t, h, "POST", "/api/me/mcp-export", alice.Token, map[string]any{"format": format, "servers": []map[string]string{{"server_id": srv.ID, "credential_id": credential}, {"server_id": "mcp-workflow"}}})
	}
	for _, format := range []string{"json", "codex"} {
		status, out := export(aid, format)
		if status != 200 {
			t.Fatalf("personal export: %d %v", status, out)
		}
		content := out["content"].(string)
		if !strings.Contains(content, "Bearer alice-secret") || strings.Contains(content, "bob-secret") || strings.Contains(content, "shared-secret") || strings.Contains(content, "admin-secret") {
			t.Fatal("wrong exported identity")
		}
	}
	other, err := registry.CreateCredential(ctx, mcp.CreateCredentialInput{OwnerType: "USER", OwnerID: "alice", CredentialName: "other", Provider: "other", AuthType: "pat", SecretValue: "synthetic-other"})
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := export(other.ID, "json"); code != 400 {
		t.Fatal("personal Jira export accepted unrelated credential")
	}
	before, _ := tokens.ListBySubject(ctx, mcpauth.SubjectExternalUser, "alice")
	if code, _ := export(bid, "json"); code != 400 {
		t.Fatal("exported another user's credential")
	}
	after, _ := tokens.ListBySubject(ctx, mcpauth.SubjectExternalUser, "alice")
	if len(after) != len(before) {
		t.Fatal("failed export issued tokens")
	}
	status, out := export("", "json")
	if status != 200 || strings.Contains(out["content"].(string), "-secret") {
		t.Fatal("explicit no-credential mode inherited a secret")
	}
	if code, _ := doJSON(t, h, "POST", "/api/me/mcp-export", "", map[string]any{}); code != 401 {
		t.Fatal("anonymous export accepted")
	}
}
