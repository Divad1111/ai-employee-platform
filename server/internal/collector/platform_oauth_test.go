package collector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestOAuthUsesSharedPlatformAppAndPreservesUserIdentity(t *testing.T) {
	ctx := context.Background()
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["client_id"] != "platform-app" || body["client_secret"] != "platform-secret" {
				t.Error("wrong OAuth application")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "alice-access", "refresh_token": "alice-refresh", "expires_in": 7200, "scope": "docx:document offline_access"})
		} else {
			okJSON(w, map[string]string{"open_id": "ou-alice", "name": "Alice"})
		}
	})
	seedIdentity(t, s, "alice", time.Now().Add(time.Hour))
	s.PlatformApp = func() (string, string, error) { return "platform-app", "platform-secret", nil }
	link, err := s.BeginOAuth(ctx, "alice", "https://platform.example/api/collector/oauth/callback", "browser")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	if u.Query().Get("client_id") != "platform-app" {
		t.Fatal("personal app overrode platform configuration")
	}
	if _, err := s.CompleteOAuth(ctx, u.Query().Get("state"), "code", "browser"); err != nil {
		t.Fatal(err)
	}
	p, _ := s.Profile(ctx, "alice")
	c, _ := s.credentials(ctx, p)
	if p.OAuthAppID != "platform-app" || p.FeishuAppID != "" || c.AppSecret != "" || p.FeishuOpenID != "ou-alice" {
		t.Fatal("grant not bound to platform app and individual user")
	}
	if err := s.UpdateProfile(ctx, "alice", ProfileInput{Profile: Profile{FeishuAppID: "another-app"}}); err == nil {
		t.Fatal("accepted per-user application override")
	}
	s.PlatformApp = func() (string, string, error) { return "new-app", "new-secret", nil }
	if _, err := s.accessToken(ctx, "alice", "user"); err == nil {
		t.Fatal("old grant survived application change")
	}
}
