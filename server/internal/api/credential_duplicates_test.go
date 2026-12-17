package api_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/mcp"
	"github.com/ai-employee-platform/server/internal/secret"
)

func TestCredentialDuplicateReport(t *testing.T) {
	ctx := context.Background()
	users := auth.NewMemoryUserStore()
	hash, err := auth.HashPassword("synthetic-password")
	if err != nil {
		t.Fatal(err)
	}
	log := audit.NewMemory()
	a := auth.NewService(users, auth.NewMemorySessionStore(), log)
	vault, err := secret.NewMemoryVault()
	if err != nil {
		t.Fatal(err)
	}
	svc := mcp.NewService(mcp.NewMemoryStore(), secret.NewManager(vault, secret.NewMemoryBindings(), log))
	h := api.NewRouter(api.Deps{Auth: a, MCP: svc, Audit: log})
	login := func(restrict string) string {
		var grants []auth.PermissionGrant
		for _, code := range []string{"workflow.read", "workflow.write", "secret.read", "user.read"} {
			scope := "ALL"
			if code == restrict {
				scope = "OWN"
			}
			grants = append(grants, auth.PermissionGrant{Code: code, Scope: scope})
		}
		role := "REPORT_" + strings.ToUpper(strings.ReplaceAll(restrict, ".", "_"))
		if err := users.CreateRole(ctx, role, "", grants); err != nil {
			t.Fatal(err)
		}
		u := &auth.User{ID: role, Username: role, PasswordHash: hash, Status: auth.StatusActive, Roles: []string{role}}
		if err := users.Create(ctx, u); err != nil {
			t.Fatal(err)
		}
		sess, err := a.Login(ctx, u.Username, "synthetic-password", "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		return sess.Token
	}
	const path = "/api/credentials/duplicates"
	for _, restricted := range []string{"workflow.read", "workflow.write", "secret.read", "user.read"} {
		if code, _ := doJSON(t, h, "GET", path, login(restricted), nil); code != 403 {
			t.Fatalf("%s OWN: status %d", restricted, code)
		}
	}
	const shared = "abcd-shared-1234"
	add := func(owner, provider, value string, expiry *time.Time) *mcp.Credential {
		c, err := svc.CreateCredential(ctx, mcp.CreateCredentialInput{OwnerType: "USER", OwnerID: owner, CredentialName: "private-name", Provider: provider, SecretValue: value, ExpiresAt: expiry})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first := add("alice", "jira", shared, nil)
	add("alice", "jira", shared, nil)
	bob := add("bob", "jira", shared, nil)
	add("charlie", "jira", "abcd-other-1234", nil)
	add("dave", "gitlab", shared, nil)
	add("missing", "gitlab", "", nil)
	past := time.Now().Add(-time.Hour)
	add("expired", "jira", shared, &past)
	token := login("global")
	check := func(owners, n int) {
		t.Helper()
		code, body := doJSON(t, h, "GET", path, token, nil)
		if code != 200 {
			t.Fatal(code)
		}
		raw, _ := json.Marshal(body)
		for _, forbidden := range []string{"abcd-shared", "abcd****1234", "private-name", first.SecretRef, "fingerprint", "charlie", "expired", "dave"} {
			if strings.Contains(string(raw), forbidden) {
				t.Fatal("unexpected data in report")
			}
		}
		var report mcp.CredentialDuplicates
		if err := json.Unmarshal(raw, &report); err != nil {
			t.Fatal(err)
		}
		if report.Checked != 5 || report.Unavailable != 1 || len(report.Groups) != 1 {
			t.Fatalf("unexpected counts %d/%d/%d", report.Checked, report.Unavailable, len(report.Groups))
		}
		g := report.Groups[0]
		if g.Provider != "jira" || len(g.OwnerIDs) != owners || len(g.CredentialIDs) != n {
			t.Fatal("incorrect group")
		}
	}
	check(2, 3)
	if err := vault.Replace(bob.SecretRef, "abcd-rotated-1234"); err != nil {
		t.Fatal(err)
	}
	check(1, 2)
}
