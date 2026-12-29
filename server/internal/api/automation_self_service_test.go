package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ai-employee-platform/server/internal/api"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/automation"
	"github.com/ai-employee-platform/server/internal/employee"
	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/secret"
)

type recordingScheduler struct{ ids []string }

func (s *recordingScheduler) ScheduleJob(_ context.Context, id string) (*job.Job, error) {
	s.ids = append(s.ids, id)
	return nil, nil
}

func TestEmployeeSelfServiceAndManualCron(t *testing.T) {
	ctx := context.Background()
	log := audit.NewMemory()
	users := auth.NewMemoryUserStore()
	if err := users.SeedAdmin("admin", "admin123", "Admin"); err != nil {
		t.Fatal(err)
	}
	if err := users.CreateRole(ctx, "LIMITED", "", []auth.PermissionGrant{{Code: "job.read", Scope: "OWN"}}); err != nil {
		t.Fatal(err)
	}
	vault, err := secret.NewMemoryVault()
	if err != nil {
		t.Fatal(err)
	}
	sched := &recordingScheduler{}
	jobs := job.NewService(job.NewMemoryStore(), log, nil)
	autos := automation.New(automation.NewMemoryStore(), jobs, sched, vault, log)
	h := api.NewRouter(api.Deps{
		Auth:      auth.NewService(users, auth.NewMemorySessionStore(), log),
		Audit:     log,
		Employees: employee.NewService(employee.NewMemoryStore(), log, nil),
		Feishu:    feishu.NewService(vault),
		Jobs:      jobs, Automation: autos,
	})
	admin := login(t, h)
	request := func(token, method, path string, body any, want int) map[string]any {
		t.Helper()
		code, out := doJSON(t, h, method, "/api/"+path, token, body)
		if code != want {
			t.Fatalf("%s %s got %d, want %d: %v", method, path, code, want, out)
		}
		return out
	}
	account := func(name, role string) (string, string) {
		t.Helper()
		credentials := map[string]any{"username": name, "password": "TestPass123!", "roles": []string{role}}
		u := request(admin, "POST", "users", credentials, http.StatusCreated)
		emp := request(admin, "POST", "employees", map[string]any{"name": name, "owner_user_id": u["id"]}, http.StatusCreated)
		delete(credentials, "roles")
		token := request("", "POST", "auth/login", credentials, http.StatusOK)
		return token["token"].(string), emp["id"].(string)
	}
	limited, own := account("limited", "LIMITED")
	writer, other := account("writer", "USER")

	t.Run("owner without employee grants", func(t *testing.T) {
		items := request(limited, "GET", "employees", nil, 200)["items"].([]any)
		if len(items) != 1 || items[0].(map[string]any)["id"] != own {
			t.Fatal(items)
		}
		request(limited, "GET", "employees/"+other+"/overview", nil, 404)
		request(limited, "PATCH", "employees/"+own, map[string]string{"name": "x"}, 403)
		const bindings = "integrations/feishu/bindings"
		body := map[string]string{"employee_id": own, "feishu_bot_alias": "helper", "feishu_open_id": "ou_user"}
		request(limited, "POST", bindings, body, 200)
		body["chat_id"] = "oc_team"
		request(limited, "PUT", bindings, body, 200)
		b := request(limited, "GET", "employees/"+own+"/overview", nil, 200)["feishu"].(map[string]any)
		if b["chat_id"] != "oc_team" || b["verified"] != true {
			t.Fatal(b)
		}
		body["employee_id"] = other
		request(limited, "PUT", bindings, body, 403)
		request(writer, "DELETE", bindings+"?alias=helper", nil, 403)
		request(limited, "DELETE", bindings+"?employee_id="+own+"&alias=helper", nil, 200)
	})

	t.Run("run edited cron independently of schedule", func(t *testing.T) {
		body := map[string]any{
			"name": "demo", "trigger_type": "cron", "employee_id": other, "prompt": "first",
			"timezone": "UTC", "trigger_config": map[string]string{"expr": "* * * * *"},
		}
		body["employee_id"] = own
		request(writer, "POST", "automations", body, 403)
		body["trigger_type"] = "webhook"
		request(writer, "POST", "automations", body, 403)
		body["employee_id"] = other
		hook := request(writer, "POST", "automations", body, 201)["item"].(map[string]any)["id"].(string)
		request(writer, "PATCH", "automations/"+hook, map[string]string{"employee_id": own}, 403)
		foreignHook := request(admin, "POST", "automations", body, 201)["item"].(map[string]any)["id"].(string)
		sample := map[string]string{"prompt": "first", "body": "{}"}
		request(writer, "POST", "automations/"+foreignHook+"/webhook-test", sample, 403)
		request(writer, "GET", "automations/"+foreignHook+"/runs/unknown", nil, 403)
		request(limited, "POST", "automations/webhook-preview", sample, 403)
		request(limited, "POST", "automations/"+hook+"/webhook-test", sample, 403)
		body["trigger_type"] = "cron"
		id := request(writer, "POST", "automations", body, 201)["item"].(map[string]any)["id"].(string)
		path := "automations/" + id
		request(writer, "PATCH", path, map[string]any{"prompt": "edited", "enabled": false}, 200)
		request(writer, "PATCH", path, map[string]string{"employee_id": own}, 403)
		request(limited, "POST", path+"/run", nil, 403)
		run := request(writer, "POST", path+"/run", nil, 202)
		if len(sched.ids) != 1 || sched.ids[0] != run["job_id"] || run["trigger_source"] != "manual" {
			t.Fatal(sched.ids, run)
		}
		j, err := jobs.Get(ctx, sched.ids[0])
		if err != nil || j.Prompt != "edited" || j.Source != job.SourceCron || j.EmployeeID != other {
			t.Fatal(j, err)
		}
		a, err := autos.Get(ctx, id)
		if err != nil || a.Enabled || a.LastFiredAt != nil || a.Timezone != "UTC" {
			t.Fatal(a, err)
		}
		request(writer, "PATCH", path, map[string]bool{"enabled": true}, 200)
		request(writer, "POST", path+"/run", nil, 202)
		now := time.Now()
		autos.Tick(ctx, now)
		autos.Tick(ctx, now)
		if len(sched.ids) != 3 {
			t.Fatal(sched.ids)
		}
		cal := request(writer, "POST", "automations", map[string]string{"name": "cal", "trigger_type": "calendar"}, 201)
		request(writer, "PUT", "automations/"+cal["item"].(map[string]any)["id"].(string)+"/calendar-items", map[string]any{"date": "2026-12-15", "items": []map[string]string{{"employee_id": own, "prompt": "x"}}}, 403)
		request(writer, "POST", "automations/"+cal["item"].(map[string]any)["id"].(string)+"/run", nil, 400)
		foreign := request(admin, "POST", "automations", body, 201)["item"].(map[string]any)["id"].(string)
		request(writer, "POST", "automations/"+foreign+"/run", nil, 403)
	})
}
