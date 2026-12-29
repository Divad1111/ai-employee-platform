package api_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ai-employee-platform/server/internal/automation"
	"github.com/ai-employee-platform/server/internal/job"
)

func TestWebhookDeliveryLifecycle(t *testing.T) {
	h, tok, svc := setupAutomationAPI(t)
	call := func(method, path string, in any, want int) map[string]any {
		t.Helper()
		code, result := doJSON(t, h, method, "/api/automations"+path, tok, in)
		if code != want {
			t.Fatalf("%s %s got %d: %v", method, path, code, result)
		}
		return result
	}
	prompt := "内部规则 {{payload.order_id}} {{payload.secret}}"
	body := `{"order_id":9007199254740993,"secret":"do-not-store"}`
	sample := map[string]string{"body": body, "prompt": prompt}
	create := func() map[string]any {
		return call("POST", "", map[string]string{
			"name": "hook", "trigger_type": "webhook", "employee_id": "E1", "prompt": prompt,
		}, 201)
	}
	res := create()
	item := res["item"].(map[string]any)
	path := "/" + item["id"].(string)
	call("PATCH", path, map[string]string{"prompt": "{{payload[bad]}}"}, 400)
	call("POST", "/webhook-preview", map[string]string{"prompt": prompt, "body": "{}"}, 400)
	preview := call("POST", "/webhook-preview", sample, 200)
	want := preview["rendered_prompt"].(string)
	if !strings.Contains(want, `"payload.order_id":9007199254740993`) || !strings.Contains(want, `"payload.secret":"***"`) || preview["redacted"] != true {
		t.Fatal(preview)
	}
	call("POST", path+"/webhook-test", map[string]string{"prompt": "other", "body": body}, 409)
	if runs, _ := svc.ListRuns(context.Background(), item["id"].(string), 10); len(runs) != 0 {
		t.Fatal("preview created a run")
	}
	test := call("POST", path+"/webhook-test", sample, 202)
	if test["trigger_source"] != automation.SourceWebhookTest {
		t.Fatal(test)
	}
	j, err := svc.Jobs.Get(context.Background(), test["job_id"].(string))
	if err != nil || j.Prompt != want || j.Source != job.SourceWebhook {
		t.Fatal(j, err)
	}
	cfg := item["trigger_config"].(map[string]any)
	req := httptest.NewRequest("POST", "/api/integrations/automation/hooks/"+cfg["path_token"].(string), strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+res["secrets"].(map[string]any)["bearer_token"].(string))
	req.Header.Set("X-Idempotency-Key", "event-123")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != 202 || strings.Contains(rr.Body.String(), "内部规则") || strings.Contains(rr.Body.String(), "body_json") {
		t.Fatal(rr.Code, rr.Body.String())
	}
	call("PATCH", path, map[string]any{"prompt": "next", "enabled": false}, 200)
	call("POST", path+"/webhook-test", map[string]string{"prompt": "next", "body": body}, 400)
	list := call("GET", path+"/runs", nil, 200)["items"].([]any)
	if len(list) != 2 {
		t.Fatal(list)
	}
	for _, row := range list {
		run := row.(map[string]any)
		if run["payload"] != nil {
			t.Fatal("list contains delivery content")
		}
		detail := call("GET", path+"/runs/"+run["id"].(string), nil, 200)
		payload := detail["payload"].(map[string]any)
		raw, _ := json.Marshal(detail)
		if payload["rendered_prompt"] != want || payload["body_json"] != preview["body_json"] || strings.Contains(string(raw), "do-not-store") {
			t.Fatal(detail)
		}
	}
	other := create()["item"].(map[string]any)["id"].(string)
	call("GET", "/"+other+"/runs/"+test["id"].(string), nil, 404)
}
