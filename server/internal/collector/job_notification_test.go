package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/mcpauth"
	"github.com/ai-employee-platform/server/internal/mcpserver"
	"github.com/ai-employee-platform/server/internal/secret"
	"github.com/ai-employee-platform/server/internal/workflowmcp"
	lark "github.com/larksuite/oapi-sdk-go/v3"
)

const directRequest = "229457 这版本号是谁提交的，给他飞书发一条消息，消息内容随便写"
const cronRequest = "检查 SVN 的 proto 文件。\n如果发现问题\n通过飞书机器人单独通知对应的 SVN 提交人，\n附上版本号、文件路径、代码行号\n没有发现问题则不发送消息。\n不要重复通知已经检查过的版本。"

func TestNoticeIntent(t *testing.T) {
	for _, p := range []string{directRequest, cronRequest, "通过飞书给 bob 发送消息", "r229457 是谁提交的？给他飞书发条消息"} {
		if !wantsNotification(p) {
			t.Fatal("missed request", p)
		}
	}
	for _, p := range []string{"不要通过飞书发送消息", "只检查 SVN", "怎么通过飞书发消息？", "飞书登录过期", "能否给我发一条飞书？", "不发送飞书通知", "请起草给 bob 的飞书通知，不要发送", "飞书通知 bob，暂不实际发送", "如何使用飞书发送消息"} {
		if wantsNotification(p) {
			t.Fatal("unexpected notification", p)
		}
	}
	for _, args := range []map[string]any{
		{"username": "bob", "text": "x"}, {"username": "bob", "text": "x", "revision": "r111"},
		{"username": "bob", "text": "x", "revision": "229457", "open_id": "ou_x"},
	} {
		if _, _, _, err := parseNotice(directRequest, args); err == nil {
			t.Fatal("unexpected args", args)
		}
	}
	if _, _, _, err := parseNotice("请给 bob2 发一条飞书", map[string]any{"username": "bob", "text": "x"}); err == nil {
		t.Fatal("partial match")
	}
}

func TestTaskBotMCP(t *testing.T) {
	ctx := context.Background()
	var targets, keys []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tenant-only", "expire": 7200})
		case "/open-apis/im/v1/messages":
			var v map[string]any
			if json.NewDecoder(r.Body).Decode(&v) != nil || r.Header.Get("Authorization") != "Bearer tenant-only" || r.URL.Query().Get("receive_id_type") != "open_id" || text(v, "uuid") == "" {
				t.Error("expected platform bot private card with UUID")
			}
			if got := checkCardMarkdown(t, v, false); got != "SVN r229457\n**review** ＜at id=all>" ||
				!strings.Contains(text(v, "content"), "平台任务 · alice") || !strings.Contains(text(v, "content"), "发送时间") {
				t.Errorf("unexpected task card: %v", v)
			}
			targets = append(targets, text(v, "receive_id"))
			keys = append(keys, text(v, "uuid"))
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_test"}})
		default:
			t.Error("unexpected Feishu request", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	const app = "test-notify-app"
	vault, _ := secret.NewMemoryVault()
	ref, _ := vault.Put("feishu.app_secret", "test")
	bot := feishu.NewService(vault)
	bot.SetConfig(feishu.Config{AppID: app, AppSecretRef: ref.ID, Enabled: true})
	bot.SetLarkClient(lark.NewClient(app, "test", lark.WithOpenBaseUrl(api.URL)))
	if _, err := bot.SendJobCard(ctx, "other", "ou_direct", "alice", "review", "key"); err == nil {
		t.Fatal("accepted changed app")
	}
	accounts := NewService(NewMemoryStore(), nil)
	accounts.PlatformApp = func() (string, string, error) { return app, "test", nil }
	accounts.UserIDByUsername = func(ctx context.Context, name string) (string, error) {
		if name == "bob" {
			return "b", nil
		}
		return "", ErrNotFound
	}
	expired := time.Now().Add(-time.Hour)
	if err := accounts.Store.Commit(ctx, []Record{
		record("b", "profile", "self", Profile{FeishuOpenID: "ou_fallback", OAuthAppID: app, ExpiresAt: &expired}),
		record("b", accountKind, "self", FeishuAccount{AppID: app, OpenID: "ou_direct"}),
	}); err != nil {
		t.Fatal(err)
	}
	j := &job.Job{ID: "job1", EmployeeID: "employee", CreatedBy: "alice", Source: job.SourceFeishu, Prompt: directRequest, Status: job.StatusStarting}
	var audits []string
	n := &JobNotifier{Accounts: accounts, GetJob: func(_ context.Context, id string) (*job.Job, error) {
		if id != j.ID {
			return nil, job.ErrNotFound
		}
		return j, nil
	},
		SendCard: func(ctx context.Context, owner, appID, openID, body, key string) (string, error) {
			if owner != "alice" {
				t.Error("wrong owner")
			}
			out, err := bot.SendJobCard(ctx, appID, openID, owner, body, key)
			if err != nil {
				return "", err
			}
			return out.MessageID, nil
		}, Audit: func(ctx context.Context, owner, result string, meta map[string]string) {
			if meta["target_id"] != j.ID || meta["text"] != "" || meta["open_id"] != "" {
				t.Error("unexpected audit data")
			}
			audits = append(audits, result)
		}}
	tokens := mcpauth.NewService(mcpauth.NewMemoryStore())
	issued, err := tokens.IssueFor(ctx, mcpauth.Workflow, mcpauth.SubjectEmployee, j.EmployeeID, mcpauth.ScopeRead, "employee-session", "scheduler", 0)
	if err != nil {
		t.Fatal(err)
	}
	var denied []string
	srv := (&mcpserver.Server{WF: workflowmcp.NewService(workflowmcp.NewMemoryStore()), MCPAuth: tokens, JobNotifications: n,
		ResolveEmployee: func(context.Context, string, string) (string, []string, []string, error) {
			return "alice", nil, denied, nil
		},
	}).Handler()
	const endpoint = "https://example.invalid/mcp"
	prepare := func(owner string) string {
		spec := &aiev1.MCPServerSpec{Name: mcpauth.Workflow, Type: "http", Url: endpoint, Headers: map[string]string{"Authorization": "Bearer " + issued.Secret}}
		start := &aiev1.StartJobPayload{Prompt: j.Prompt, McpServers: []*aiev1.MCPServerSpec{spec}}
		if err := n.Prepare(ctx, j, owner, start, endpoint); err != nil {
			t.Fatal(err)
		}
		grant := spec.Headers[mcpserver.JobGrantHeader]
		if grant != "" && (!strings.Contains(start.Prompt, mcpserver.NotifyTool) || strings.Contains(start.Prompt, grant)) {
			t.Fatal("incorrect prompt")
		}
		return grant
	}
	call := func(grant, method string, args map[string]any) string {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": map[string]any{"name": mcpserver.NotifyTool, "arguments": args}})
		req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+issued.Secret)
		req.Header.Set(mcpserver.JobGrantHeader, grant)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatal(rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	if prepare("another") != "" {
		t.Fatal("foreign owner")
	}
	j.Source = job.SourceWebhook
	if prepare("alice") != "" {
		t.Fatal("webhook grant")
	}
	j.Source = job.SourceFeishu
	grant := prepare("alice")
	if grant == "" || !strings.Contains(call(grant, "tools/list", nil), mcpserver.NotifyTool) || strings.Contains(call("", "tools/list", nil), mcpserver.NotifyTool) {
		t.Fatal("grant discovery")
	}
	args := map[string]any{"username": "bob", "revision": "r229457", "text": "**review** <at id=all>"}
	check := func(grant, want string) {
		t.Helper()
		out := call(grant, "tools/call", args)
		if !strings.Contains(out, want) || strings.Contains(out, "ou_") {
			t.Fatal(out)
		}
	}
	check(grant, "isError")
	j.Status = job.StatusRunning
	check("", "isError")
	check("forged", "isError")
	denied = []string{mcpserver.NotifyTool}
	check(grant, "isError")
	denied = nil
	if len(targets) != 0 {
		t.Fatal("unauthorized send")
	}
	check(grant, "om_test")
	check(grant, "already_sent")
	j.Status = job.StatusSuccess
	check(grant, "isError")
	if err := accounts.UnbindFeishuAccount(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	j.ID, j.Source, j.Prompt, j.Status = "job2", job.SourceCron, cronRequest, job.StatusRunning
	check(grant, "isError")
	check(prepare("alice"), "om_test")
	j.ID = "job3"
	check(prepare("alice"), "already_sent")
	if strings.Join(targets, ",") != "ou_direct,ou_fallback" || keys[0] == keys[1] || strings.Join(audits, ",") != "success,duplicate,success,duplicate" {
		t.Fatal(targets, keys, audits)
	}
}
