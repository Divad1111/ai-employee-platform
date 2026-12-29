package automation

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWebhookPrompt(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	body := `{"user":{"name":"{{trigger.ip}}","apiKey":"hidden"},"items":[{"单价":2.30,"access_token":"hidden"}],"id":9007199254740993,"ok":false,"value":null}`
	template := "{{ payload.user.name }} {{payload.items[0].单价}} {{payload.id}} {{payload.ok}} {{payload.value}} {{trigger.ip}} {{trigger.time}} {{payload.user.apiKey}} {{payload.items}} {{payload}}"
	d, err := RenderWebhook(template, []byte(body), "127.0.0.1", now, true, WebhookSecurity{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.RenderedPrompt, `"payload.id":9007199254740993`) || !strings.Contains(d.RenderedPrompt, `"payload.user.name":"{{trigger.ip}}"`) ||
		!strings.Contains(d.RenderedPrompt, "127.0.0.1 2026-01-02T03:04:05Z") || !strings.Contains(d.RenderedPrompt, `"payload.items[0].单价":2.30`) ||
		!d.Redacted || strings.Contains(d.BodyJSON+d.RenderedPrompt, "hidden") {
		t.Fatal(d)
	}
	d, err = RenderWebhook("{{payload[1][0]}}", []byte(`[0,["B"]]`), "", now, true, WebhookSecurity{})
	if err != nil || !strings.Contains(d.RenderedPrompt, `"payload[1][0]":"B"`) {
		t.Fatal(d, err)
	}
	for _, tc := range []struct{ prompt, body string }{
		{"{{payload.missing}}", "{}"}, {"{{payload[1]}}", "[1]"},
		{"{{payload[0]}}", "{}"}, {"{{payload.x}}", `{"x":""}`},
		{"{{payload}}", "{} {}"}, {"{{payload}}", "invalid"},
		{"{{payload[-1]}}", "[1]"}, {"{{trigger.env}}", "{}"}, {"{{payload", "{}"},
		{"{{payload.x}}{{payload.x}}", `{"x":"` + strings.Repeat("a", 600000) + `"}`},
		{"{{payload}}", strings.Repeat("[", 66) + strings.Repeat("]", 66)},
	} {
		if _, err := RenderWebhook(tc.prompt, []byte(tc.body), "", now, true, WebhookSecurity{}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("accepted invalid input %q: %v", tc.prompt, err)
		}
	}
	if d, err := RenderWebhook("fixed", []byte("legacy"), "", now, false, WebhookSecurity{}); err != nil || d.BodyJSON != "" || d.RenderedPrompt != "fixed" {
		t.Fatal(d, err)
	}
}

func TestWebhookRenderingAfterAuthenticationBeforeReplayClaim(t *testing.T) {
	ctx := context.Background()
	svc, jobs, _ := newTestSvc(t)
	a, secrets, cfg := createWebhook(t, svc, `{"auth_modes":["hmac","bearer"]}`)
	prompt := "任务 {{payload.id}}"
	if _, err := svc.Update(ctx, a.ID, UpdateInput{Prompt: &prompt}, "admin"); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("X-Idempotency-Key", "one")
	fire := func(body string) error {
		_, j, err := svc.HandleWebhook(ctx, cfg.PathToken, r, []byte(body))
		if err == nil && !strings.Contains(j.Prompt, `"payload.id":42`) {
			t.Fatal(j)
		}
		return err
	}
	if !errors.Is(fire("{}"), ErrForbiddenWebhook) {
		t.Fatal("rendered before authentication")
	}
	r.Header.Set("Authorization", "Bearer "+secrets["bearer_token"])
	if !errors.Is(fire("{}"), ErrInvalidInput) || len(jobs.byID) != 0 {
		t.Fatal("missing field created a job")
	}
	body := `{ "id" : 42 }`
	if err := fire(body); err != nil || !errors.Is(fire(body), ErrWebhookReplay) {
		t.Fatal(err)
	}
	r.Header.Del("Authorization")
	ts := time.Now().UTC().Format(time.RFC3339)
	r.Header.Set("X-AIE-Timestamp", ts)
	r.Header.Set("X-AIE-Signature", signBody(secrets["hmac_secret"], ts, body))
	if err := fire(body); err != nil || len(jobs.byID) != 2 {
		t.Fatal(err)
	}
	stored, _ := svc.Get(ctx, a.ID)
	if stored.Prompt != prompt {
		t.Fatal("rendering changed template", stored.Prompt)
	}
}
