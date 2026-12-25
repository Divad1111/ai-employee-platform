package collector

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/employee"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/mcp"
	"github.com/ai-employee-platform/server/internal/mcpauth"
	"github.com/ai-employee-platform/server/internal/mcpserver"
)

func TestEmployeeWrites(t *testing.T) {
	ctx := context.Background()
	var writes atomic.Int32
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access-alice" {
			t.Error("wrong actor")
		}
		writes.Add(1)
		okJSON(w, map[string]string{"message_id": "ok"})
	})
	seedIdentity(t, s, "alice", time.Now().Add(time.Hour))
	profile, _ := s.Profile(ctx, "alice")
	profile.FeishuAppID, profile.OAuthAppID, profile.FeishuOpenID = "", "platform", "ou_alice"
	if err := s.saveProfile(ctx, profile, nil); err != nil {
		t.Fatal(err)
	}
	s.PlatformApp = func() (string, string, error) { return "platform", "secret", nil }
	emps := employee.NewService(employee.NewMemoryStore(), audit.NewMemory(), nil)
	emp, err := emps.Create(ctx, employee.CreateInput{Name: "writer", OwnerUserID: "alice"}, "alice", "")
	if err != nil {
		t.Fatal(err)
	}
	registry := mcp.NewService(mcp.NewMemoryStore(), nil)
	b, err := registry.BindEmployee(ctx, emp.ID, mcp.BindEmployeeInput{MCPServerID: "mcp-collector"})
	if err != nil {
		t.Fatal(err)
	}
	tokens := mcpauth.NewService(mcpauth.NewMemoryStore())
	issued, err := tokens.IssueFor(ctx, mcpauth.Collector, mcpauth.SubjectEmployee, emp.ID, mcpauth.ScopeEmployeeCollector, "session", "scheduler", 0)
	if err != nil {
		t.Fatal(err)
	}
	j := &job.Job{ID: "job1", EmployeeID: emp.ID, CreatedBy: "alice", Status: job.StatusRunning}
	s.EmployeeWrites = &EmployeeWrites{MCP: registry, Employees: emps, Tokens: tokens, GetJob: func(context.Context, string) (*job.Job, error) { return j, nil }}
	c := &mcpserver.Caller{Kind: "employee", SubjectID: emp.ID, UserID: "alice", TokenID: issued.Token.ID, Scope: issued.Token.Scope}
	p := &Provider{Service: s}
	msg := map[string]any{"open_id": "ou_target", "text": "hello"}
	send := func() (any, error) { return p.Call(ctx, c, "send_feishu_message", msg) }
	if _, err = send(); err == nil {
		t.Fatal("default allowed")
	}
	policy, _, err := s.WritePolicy(ctx, "alice", emp.ID)
	if err != nil || len(policy.Modes) != 0 {
		t.Fatal(err)
	}
	policy.Modes = map[string]string{"delete_feishu_sheet_tab": DirectWrite}
	if _, err = s.SetWritePolicy(ctx, "alice", emp.ID, "alice", policy); err == nil {
		t.Fatal("delete allowed")
	}
	policy.Modes = map[string]string{"send_feishu_message": ConfirmWrite, "create_feishu_docx": DirectWrite}
	policy, err = s.SetWritePolicy(ctx, "alice", emp.ID, "alice", policy)
	if err != nil {
		t.Fatal(err)
	}
	start := &aiev1.StartJobPayload{McpServers: []*aiev1.MCPServerSpec{{Name: mcpauth.Collector, Type: "http", Url: "https://local/mcp/collector", Headers: map[string]string{"Authorization": "Bearer " + issued.Secret}}}}
	prepare := func() {
		if err = s.PrepareCollector(ctx, j, "alice", start, "https://local/mcp"); err != nil {
			t.Fatal(err)
		}
		c.JobGrant = start.McpServers[0].Headers[mcpauth.CollectorJobHeader]
	}
	prepare()
	c.Scope = mcpauth.ScopeRead
	if _, err = send(); err == nil {
		t.Fatal("manual token allowed")
	}
	c.Scope = issued.Token.Scope
	j.Status = job.StatusStarting
	visible := map[string]bool{}
	for _, tool := range p.ToolsFor(ctx, c) {
		visible[text(tool, "name")] = true
	}
	if !visible["create_feishu_docx"] || visible["append_feishu_docx"] || visible["delete_feishu_sheet_tab"] {
		t.Fatal(visible)
	}
	if _, err = send(); err == nil {
		t.Fatal("non-running job wrote")
	}
	j.Status = job.StatusRunning
	if _, err = p.Call(ctx, c, "create_feishu_docx", map[string]any{"title": "sample"}); err != nil || writes.Load() != 1 {
		t.Fatalf("direct %v", err)
	}
	if _, err = p.Call(ctx, c, "create_feishu_docx", map[string]any{"title": "sample", "identity": "app"}); err == nil {
		t.Fatal("app write")
	}
	preview := func() string {
		t.Helper()
		out, err := send()
		if err != nil || object(out)["confirm_token"] != nil {
			t.Fatalf("preview %v %v", out, err)
		}
		return object(out)["preview"].(WritePreview).ID
	}
	id := preview()
	if _, err = p.Call(ctx, c, "send_feishu_message", map[string]any{"confirm_token": id}); err == nil {
		t.Fatal("self confirmation")
	}
	if _, err = s.DecideWrite(ctx, "bob", id, true); err == nil || writes.Load() != 1 {
		t.Fatal("cross-user confirmation")
	}
	if _, err = s.DecideWrite(ctx, "alice", id, false); err != nil || writes.Load() != 1 {
		t.Fatal("rejection failed")
	}
	id = preview()
	if _, err = s.DecideWrite(ctx, "alice", id, true); err != nil || writes.Load() != 2 {
		t.Fatal(err)
	}
	if _, err = s.DecideWrite(ctx, "alice", id, true); err == nil {
		t.Fatal("double write")
	}
	patched := make(chan struct{}, 1)
	s.EmployeeWrites.Cards = &WriteCards{
		Send: func(_ context.Context, app, open, body, key string) (string, error) {
			if app != "platform" || open != "ou_alice" || !strings.Contains(body, "hello") || !strings.Contains(body, "collector_write") {
				t.Error(body)
			}
			return "om_1", nil
		}, Patch: func(context.Context, string, string) error { patched <- struct{}{}; return nil },
	}
	id = preview()
	if s.DecideWriteCard(ctx, "alice", id, "ou_other", "om_1", true) == nil || s.DecideWriteCard(ctx, "alice", id, "ou_alice", "om_other", true) == nil {
		t.Fatal("invalid card accepted")
	}
	if err = s.DecideWriteCard(ctx, "alice", id, "ou_alice", "om_1", true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-patched:
	case <-time.After(3 * time.Second):
		t.Fatal("no card update")
	}
	if _, err = s.DecideWrite(ctx, "alice", id, true); err == nil || writes.Load() != 3 {
		t.Fatal("card replay")
	}
	s.EmployeeWrites.Cards = nil
	id = preview()
	policy.Modes = map[string]string{}
	policy, err = s.SetWritePolicy(ctx, "alice", emp.ID, "alice", policy)
	if err != nil {
		t.Fatal(err)
	}
	policy.Modes = map[string]string{"send_feishu_message": DirectWrite}
	if _, err = s.SetWritePolicy(ctx, "alice", emp.ID, "alice", policy); err != nil {
		t.Fatal(err)
	}
	if _, err = send(); err == nil {
		t.Fatal("old job regained grant")
	}
	if _, err = s.DecideWrite(ctx, "alice", id, true); err == nil || writes.Load() != 3 {
		t.Fatal("stale approval")
	}
	prepare()
	if _, err = registry.UpdateBinding(ctx, b.ID, mcp.BindEmployeeInput{DeniedTools: []string{"send_feishu_message"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = send(); err == nil {
		t.Fatal("denied tool accepted")
	}
}
