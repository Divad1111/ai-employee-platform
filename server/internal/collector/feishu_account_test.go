package collector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ai-employee-platform/server/internal/mcpserver"
)

func TestPersonalFeishuAccountAndUsernameRecipient(t *testing.T) {
	ctx := context.Background()
	appID := "platform"
	var sent []string
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["client_id"] != "platform" || body["code_verifier"] == "" {
				t.Error("wrong OAuth application or missing PKCE")
			}
			okJSON(w, map[string]string{"access_token": "temporary-token"})
		case "/open-apis/authen/v1/user_info":
			okJSON(w, map[string]string{"open_id": "ou_direct", "name": "direct"})
		case "/open-apis/im/v1/messages":
			if r.Header.Get("Authorization") != "Bearer access-alice" || r.URL.Query().Get("receive_id_type") != "open_id" {
				t.Error("sender or recipient type changed")
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if got := checkCardMarkdown(t, body, false); got != "review" {
				t.Errorf("unexpected private card: %s", got)
			}
			sent = append(sent, text(body, "receive_id"))
			okJSON(w, map[string]string{"message_id": "test"})
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	})
	s.PlatformApp = func() (string, string, error) { return appID, "secret", nil }
	s.UserIDByUsername = func(_ context.Context, name string) (string, error) {
		if name == "svn_bob" {
			return "bob", nil
		}
		return "", ErrNotFound
	}
	for _, owner := range []string{"alice", "bob"} {
		seedIdentity(t, s, owner, time.Now().Add(time.Hour))
		p, _ := s.Profile(ctx, owner)
		p.FeishuAppID, p.OAuthAppID = "", appID
		if err := s.saveProfile(ctx, p, nil); err != nil {
			t.Fatal(err)
		}
	}
	check := func(owner, source, openID string, stale bool) {
		t.Helper()
		status, err := s.FeishuAccountStatus(ctx, owner)
		if err != nil || status.Source != source || status.OpenID != openID || status.NeedsRebind != stale {
			t.Fatalf("unexpected account %+v, err %v", status, err)
		}
	}
	check("bob", "collector", "ou-bob", false)
	appID = "other"
	check("bob", "", "", true)
	appID = "platform"

	provider := &Provider{Service: s}
	caller := &mcpserver.Caller{Kind: "employee", SubjectID: "emp", UserID: "alice", CanWrite: true}
	preview := func() string {
		t.Helper()
		out, err := provider.Call(ctx, caller, "send_feishu_message", map[string]any{"username": "svn_bob", "text": "review"})
		if err != nil || text(object(out), "confirm_token") == "" {
			t.Fatalf("preview error %v", err)
		}
		return text(object(out), "confirm_token")
	}
	confirm := func(token string) error {
		_, err := provider.Call(ctx, caller, "send_feishu_message", map[string]any{"confirm_token": token})
		return err
	}
	old := preview()
	link, err := s.BeginAccountBinding(ctx, "bob", "https://platform.example/api/collector/oauth/callback", "browser")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	state := u.Query().Get("state")
	if u.Query().Has("scope") || u.Query().Get("client_id") != appID || !strings.HasPrefix(state, "account.") {
		t.Fatal("expected identity-only platform OAuth")
	}
	if _, err = s.CompleteOAuth(ctx, state, "code", "another"); err == nil {
		t.Fatal("accepted callback in wrong browser")
	}
	if _, err = s.CompleteOAuth(ctx, state, "code", "browser"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CompleteOAuth(ctx, state, "code", "browser"); err == nil {
		t.Fatal("replayed callback")
	}
	check("bob", "direct", "ou_direct", false)
	check("alice", "collector", "ou-alice", false)
	profile, _ := s.Profile(ctx, "bob")
	creds, _ := s.credentials(ctx, profile)
	raw, _ := s.Store.Get(ctx, "bob", accountKind, "self")
	if creds.AccessToken != "access-bob" || profile.FeishuOpenID != "ou-bob" || strings.Contains(string(raw), "temporary-token") {
		t.Fatal("binding changed delegated credentials or saved a temporary token")
	}
	if confirm(old) == nil || len(sent) != 0 {
		t.Fatal("sent after recipient changed")
	}
	if err = confirm(preview()); err != nil || len(sent) != 1 || sent[0] != "ou_direct" {
		t.Fatalf("direct send: %v, %v", sent, err)
	}
	appID = "other"
	check("bob", "direct", "", true)
	appID = "platform"
	if err = s.UnbindFeishuAccount(ctx, "bob"); err != nil {
		t.Fatal(err)
	}
	check("bob", "collector", "ou-bob", false)
	if err = confirm(preview()); err != nil || len(sent) != 2 || sent[1] != "ou-bob" {
		t.Fatalf("fallback send: %v, %v", sent, err)
	}
	if err := s.UpdateProfile(ctx, "bob", ProfileInput{ClearCredentials: []string{"feishu"}}); err != nil {
		t.Fatal(err)
	}
	check("bob", "", "", false)
	if _, err := s.recipientByUsername(ctx, "svn_bob"); err == nil {
		t.Fatal("disconnected account still addressable")
	}
}
