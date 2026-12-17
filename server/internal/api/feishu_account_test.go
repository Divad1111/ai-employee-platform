package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/collector"
)

func TestMyFeishuBinding(t *testing.T) {
	ctx := context.Background()
	users := auth.NewMemoryUserStore()
	hash, _ := auth.HashPassword("test-password")
	for _, name := range []string{"alice", "bob"} {
		if err := users.Create(ctx, &auth.User{ID: name, Username: name, PasswordHash: hash, Status: auth.StatusActive, Roles: []string{"VIEWER"}}); err != nil {
			t.Fatal(err)
		}
	}
	authSvc := auth.NewService(users, auth.NewMemorySessionStore(), audit.NewMemory())
	alice, _ := authSvc.Login(ctx, "alice", "test-password", "")
	bob, _ := authSvc.Login(ctx, "bob", "test-password", "")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "temporary"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"open_id": "ou_alice"}})
	}))
	defer upstream.Close()
	svc := collector.NewService(collector.NewMemoryStore(), nil)
	svc.PlatformApp = func() (string, string, error) { return "app", "secret", nil }
	svc.HTTP, svc.FeishuURL, svc.OAuthURL = upstream.Client(), upstream.URL, upstream.URL+"/token"
	h := api.NewRouter(api.Deps{Auth: authSvc, Collector: svc})
	const path = "/api/auth/me/feishu"
	if status, _ := doJSON(t, h, "GET", path, "", nil); status != 401 {
		t.Fatal("unauthenticated access")
	}
	if status, _ := doJSON(t, h, "POST", path+"/bind", bob.Token, map[string]string{"open_id": "ou_alice"}); status != 400 {
		t.Fatal("caller supplied an unverified ID")
	}
	r := httptest.NewRequest("POST", path+"/bind", nil)
	r.Header.Set("Authorization", "Bearer "+alice.Token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var link map[string]string
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &link) != nil || len(w.Result().Cookies()) != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	u, _ := url.Parse(link["authorize_url"])
	callback := httptest.NewRequest("GET", "/api/collector/oauth/callback?code=test&state="+u.Query().Get("state"), nil)
	callback.AddCookie(w.Result().Cookies()[0])
	w = httptest.NewRecorder()
	h.ServeHTTP(w, callback)
	if w.Code != 303 || w.Header().Get("Location") != "/profile?account=bound#feishu-account" {
		t.Fatal(w.Code, w.Body.String())
	}
	if status, body := doJSON(t, h, "GET", path, bob.Token, nil); status != 200 || body["open_id"] != "" {
		t.Fatal("other user saw account", status, body)
	}
	if status, _ := doJSON(t, h, "DELETE", path+"?owner_id=alice", bob.Token, nil); status != 400 {
		t.Fatal("other user could unbind")
	}
	if status, body := doJSON(t, h, "GET", path, alice.Token, nil); status != 200 || body["open_id"] != "ou_alice" || body["source"] != "direct" {
		t.Fatal(status, body)
	}
	if status, body := doJSON(t, h, "DELETE", path, alice.Token, nil); status != 200 || body["open_id"] != "" {
		t.Fatal(status, body)
	}
}
