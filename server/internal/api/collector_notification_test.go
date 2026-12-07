package api_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/collector"
	"github.com/ai-employee-platform/server/internal/mcpauth"
	"github.com/ai-employee-platform/server/internal/secret"
)

type notificationTransport func(*http.Request) (*http.Response, error)

func (f notificationTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCollectorNotificationEndpointUsesOnlyCurrentUser(t *testing.T) {
	ctx := context.Background()
	users := auth.NewMemoryUserStore()
	hash, _ := auth.HashPassword("test-password")
	for _, id := range []string{"alice", "bob"} {
		if err := users.Create(ctx, &auth.User{ID: id, Username: id, PasswordHash: hash, Status: auth.StatusActive, Roles: []string{"USER"}}); err != nil {
			t.Fatal(err)
		}
	}
	authSvc := auth.NewService(users, auth.NewMemorySessionStore(), audit.NewMemory())
	authSvc.EnforceAdminMFA = true
	vault, _ := secret.NewMemoryVault()
	svc := collector.NewService(collector.NewMemoryStore(), secret.NewManager(vault, secret.NewMemoryBindings(), nil))
	calls := 0
	svc.HTTP = &http.Client{Transport: notificationTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != "https://open.feishu.cn/open-apis/bot/v2/hook/alice-synthetic" {
			t.Error("wrong saved recipient")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0}`)), Header: make(http.Header)}, nil
	})}
	if err := svc.UpdateProfile(ctx, "alice", collector.ProfileInput{Credentials: collector.Credentials{BotWebhook: "https://open.feishu.cn/open-apis/bot/v2/hook/alice-synthetic"}}); err != nil {
		t.Fatal(err)
	}
	h := api.NewRouter(api.Deps{Auth: authSvc, MCPAuth: mcpauth.NewService(mcpauth.NewMemoryStore()), Collector: svc})
	alice, _ := authSvc.Login(ctx, "alice", "test-password", "")
	bob, _ := authSvc.Login(ctx, "bob", "test-password", "")
	path := "/api/collector/notifications/test"
	for _, tc := range []struct {
		token, path string
		body        any
		status      int
	}{
		{"", path, nil, 401},
		{bob.Token, path + "?owner_id=alice", nil, 403},
		{bob.Token, path, nil, 400},
		{alice.Token, path, map[string]string{"chat_id": "oc_other"}, 400},
		{alice.Token, path, map[string]string{"owner_id": "bob"}, 400},
		{alice.Token, path, map[string]string{"text": "custom message"}, 400},
	} {
		code, body := doJSON(t, h, "POST", tc.path, tc.token, tc.body)
		if code != tc.status {
			t.Fatalf("got %d want %d: %v", code, tc.status, body)
		}
	}
	if calls != 0 {
		t.Fatal("unauthorized or invalid request sent a message")
	}
	code, body := doJSON(t, h, "POST", path, alice.Token, map[string]any{})
	if code != 200 || body["channel"] != "webhook" || calls != 1 {
		t.Fatalf("personal test failed: %d %v", code, body)
	}
}
