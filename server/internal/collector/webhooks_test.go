package collector

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestWebhookAuthAndRotation(t *testing.T) {
	testWebhookAuthAndRotation(t, NewMemoryStore())
}

func TestWebhookAuthAndRotationPostgres(t *testing.T) {
	withCollectorDB(t, testWebhookAuthAndRotation)
}

func testWebhookAuthAndRotation(t *testing.T, store Store) {
	ctx := context.Background()
	s := testService(t, nil)
	s.Store = store
	const first = "new-first-token-test-1234567890"
	const second = "new-second-token-test-123456789"
	const raw = `{"site":"https://tracker.example","message":"synthetic","assignees":[]}`
	send := func(h http.Header, want error) {
		t.Helper()
		if _, e := s.ReceiveWebhook(ctx, "jira", h, strings.NewReader(raw)); e != want {
			t.Fatalf("got %v, want %v", e, want)
		}
	}
	bearer := func(v string) http.Header { return http.Header{"Authorization": []string{"Bearer " + v}} }
	signed := func(v string) http.Header {
		mac := hmac.New(sha256.New, []byte(v))
		mac.Write([]byte(raw))
		return http.Header{"X-Hub-Signature": []string{fmt.Sprintf("sha256=%x", mac.Sum(nil))}}
	}
	save := func(version int, enabled bool, mode, key string) {
		t.Helper()
		v, e := s.SaveWebhook(ctx, "jira", WebhookUpdate{Enabled: enabled, Mode: mode, Token: key, Version: version})
		if e != nil || v.Version != version+1 || v.Enabled != enabled {
			t.Fatal(e, v)
		}
	}
	send(nil, ErrWebhookDisabled)
	if _, e := s.SaveWebhook(ctx, "jira", WebhookUpdate{Enabled: true, Mode: "bearer"}); e == nil {
		t.Fatal("allowed anonymous")
	}
	s.JiraWebhookSecret = "legacy"
	send(bearer("legacy"), nil)
	save(0, true, "bearer", first)
	stored, err := store.Get(ctx, "", webhookConfigKind, "jira")
	if err != nil || strings.Contains(string(stored), first) || !strings.Contains(string(stored), "enc:v1:") {
		t.Fatal("expected only the encrypted credential in storage")
	}
	send(nil, ErrWebhookAuth)
	send(signed(first), ErrWebhookAuth)
	send(bearer("legacy"), ErrWebhookAuth)
	send(bearer(first), nil)
	body, _ := s.Store.Get(ctx, "", webhookConfigKind, "jira")
	if strings.Contains(string(body), first) || !strings.Contains(string(body), "enc:v1:") {
		t.Fatal("token not encrypted")
	}
	save(1, true, "hmac", "")
	send(bearer(first), ErrWebhookAuth)
	send(signed(first), nil)
	save(2, true, "either", second)
	send(bearer(first), ErrWebhookAuth)
	send(signed(first), ErrWebhookAuth)
	send(bearer(second), nil)
	send(signed(second), nil)
	mixed := signed(second)
	mixed.Set("Authorization", "Bearer "+second)
	send(mixed, ErrWebhookAuth)
	save(3, false, "either", "")
	send(bearer(second), ErrWebhookDisabled)
	save(4, true, "either", "")
	send(bearer(second), nil)
	s.Secrets = nil
	send(bearer("legacy"), ErrWebhookUnavailable)
}
