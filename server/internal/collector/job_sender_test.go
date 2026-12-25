package collector

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/mcpauth"
	"github.com/ai-employee-platform/server/internal/mcpserver"
)

type legacyOwnerReceipts struct{ Store }

func (legacyOwnerReceipts) legacyNoticeSender(context.Context, string, string) (string, error) {
	return "owner", nil
}

func TestPreviousNoticeHonorsActualSender(t *testing.T) {
	ctx := context.Background()
	db := legacyOwnerReceipts{NewMemoryStore()}
	if err := db.Commit(ctx, []Record{record("alice", "job_notice", "legacy", "om_original")}); err != nil {
		t.Fatal(err)
	}
	// The old owner's send to an author must not repeat. An old self-sent
	// copy, on the other hand, must not block a new copy from the bot.
	if id, err := previousNotice(ctx, db, "alice", "new", "legacy", "owner"); err != nil || id != "om_original" {
		t.Fatal(id, err)
	}
	if _, err := previousNotice(ctx, db, "alice", "new", "legacy", "bot"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestOwnerJobSender(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		var msg map[string]string
		if r.Method != "POST" || r.URL.Path != "/open-apis/im/v1/messages" || r.URL.Query().Get("receive_id_type") != "open_id" ||
			r.Header.Get("Authorization") != "Bearer access-alice" || json.NewDecoder(r.Body).Decode(&msg) != nil ||
			msg["receive_id"] != "ou_yanggang" || msg["msg_type"] != "interactive" || len(msg["uuid"]) != 32 ||
			!strings.Contains(msg["content"], "SVN r23") || !strings.Contains(msg["content"], "字段类型变更") {
			t.Error("unexpected sender, recipient or payload")
		}
		switch calls.Add(1) {
		case 1:
			http.Error(w, `{"code":99991672}`, 403)
		case 2:
			okJSON(w, map[string]string{"message_id": "om_sent"})
		default:
			t.Error("unexpected duplicate delivery")
		}
	})
	s.PlatformApp = func() (string, string, error) { return "app", "secret", nil }
	s.UserIDByUsername = func(_ context.Context, username string) (string, error) {
		if username == "zhangwei" {
			return "alice", nil
		}
		if username == "yanggang" {
			return "bob", nil
		}
		return "", ErrNotFound
	}
	seedIdentity(t, s, "alice", time.Now().Add(time.Hour))
	p, _ := s.Profile(ctx, "alice")
	p.FeishuAppID, p.OAuthAppID, p.FeishuOpenID = "", "app", "ou_zhangwei"
	p.GrantedScopes = "im:message im:message.send_as_user"
	save := func() {
		t.Helper()
		if err := s.saveProfile(ctx, p, nil); err != nil {
			t.Fatal(err)
		}
	}
	save()
	if err := s.Store.Commit(ctx, []Record{record("bob", accountKind, "self", FeishuAccount{AppID: "app", OpenID: "ou_yanggang"})}); err != nil {
		t.Fatal(err)
	}
	j := &job.Job{ID: "scan1", CreatedBy: "alice", Source: job.SourceCron, Status: job.StatusRunning, EmployeeID: "megre",
		Prompt: "合并中如果有审核未通过的，则根据SVN的提交人，用数字员工归属的用户身份给他发送一条2.0版本飞书卡片消息，同样的消息也发送一份给数字员工归属的用户。"}
	botCalls := 0
	n := JobNotifier{Accounts: s, GetJob: func(context.Context, string) (*job.Job, error) { return j, nil },
		OwnerUsername: func(context.Context, string) (string, error) { return "zhangwei", nil },
		SendCard: func(_ context.Context, owner, app, openID, body, key string) (string, error) {
			botCalls++
			if owner != "alice" || app != "app" || (openID != "ou_zhangwei" && (openID != "ou_yanggang" || !strings.Contains(body, "日常提醒"))) {
				t.Fatal("unexpected bot fallback", openID)
			}
			return "om_bot", nil
		},
		Audit: func(_ context.Context, owner, result string, meta map[string]string) {
			if result == "success" && (owner != "alice" || meta["sender"] == "owner" && meta["username"] != "yanggang") {
				t.Fatal(meta)
			}
		}}
	c := &mcpserver.Caller{Kind: "employee", UserID: "alice", SubjectID: j.EmployeeID, Scope: mcpauth.ScopeEmployeeWorkflow}
	prepare := func() {
		t.Helper()
		spec := &aiev1.MCPServerSpec{Name: mcpauth.Workflow, Type: "http", Url: "https://example.invalid/mcp", Headers: map[string]string{"Authorization": "test"}}
		start := &aiev1.StartJobPayload{Prompt: j.Prompt, McpServers: []*aiev1.MCPServerSpec{spec}}
		if err := n.Prepare(ctx, j, "alice", start, spec.Url); err != nil || strings.Contains(start.Prompt, "飞书个人账号") != reviewRequest(j.Prompt) {
			t.Fatal(err, start.Prompt)
		}
		c.JobGrant = spec.Headers[mcpserver.JobGrantHeader]
	}
	settings, err := s.JobSenderStatus(ctx, "alice", "megre")
	if err != nil || settings.Sender != "bot" || settings.AccountKey == "" {
		t.Fatal(err, settings)
	}
	settings.Sender = "owner"
	settings, err = s.SetJobSender(ctx, "alice", "megre", settings.JobSender)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := s.JobSenderStatus(ctx, "alice", "other"); err != nil || other.Sender != "bot" {
		t.Fatal("affected another employee")
	}
	prepare()
	// This version already had a bot receipt from an earlier scheduled review.
	legacy := digest([]string{"alice", "svn:megre:", "yanggang", "23"})
	if err := s.Store.Commit(ctx, []Record{record("alice", "job_notice", legacy, "om_legacy")}); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"username": "yanggang", "revision": "r23", "text": "字段类型变更"}
	fail := func(reason string) {
		t.Helper()
		if _, err := n.Send(ctx, c, args); err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("wanted %s, got %v", reason, err)
		}
	}
	c.Scope = mcpauth.ScopeRead
	if n.Available(ctx, c) {
		t.Fatal("owner sender exposed to manual read token")
	}
	fail("没有有效")
	c.Scope = mcpauth.ScopeEmployeeWorkflow
	if !n.Available(ctx, c) {
		t.Fatal("missing owner sender")
	}
	fail("通知用途")
	args["purpose"] = "review_failed"
	args["sender"] = "bot"
	fail("仅支持")
	delete(args, "sender")
	args["username"] = "unbound"
	fail("收件账号")
	args["username"] = "yanggang"
	expired := time.Now().Add(-time.Hour)
	expires := p.ExpiresAt
	p.ExpiresAt, p.RefreshExpiresAt = &expired, &expired
	save()
	fail("授权已过期")
	checkBot := func(a map[string]any, want string) {
		t.Helper()
		out, err := n.Send(ctx, c, a)
		if err != nil || out.(map[string]string)["sender"] != "bot" || out.(map[string]string)["status"] != want {
			t.Fatal(out, err)
		}
	}
	copyArgs := map[string]any{"recipient": "owner", "revision": "r23", "text": "字段类型变更"}
	checkBot(copyArgs, "sent")
	checkBot(map[string]any{"username": "zhangwei", "revision": "r23", "text": "字段类型变更", "purpose": "review_failed"}, "already_sent")
	checkBot(map[string]any{"username": "yanggang", "revision": "r24", "text": "日常提醒", "purpose": "general"}, "sent")
	p.ExpiresAt, p.RefreshExpiresAt = expires, nil
	p.GrantedScopes = "im:message"
	save()
	fail("更新飞书授权")
	p.GrantedScopes = "im:message im:message.send_as_user"
	p.FeishuOpenID = "ou_other"
	save()
	fail("账号已变化")
	if _, err := s.SetJobSender(ctx, "alice", "megre", settings.JobSender); err == nil {
		t.Fatal("accepted stale account")
	}
	p.FeishuOpenID = "ou_zhangwei"
	save()
	fail("本人飞书账号发送失败")
	for _, want := range []string{"sent", "already_sent"} {
		out, err := n.Send(ctx, c, args)
		if err != nil || out.(map[string]string)["status"] != want || out.(map[string]string)["sender"] != "owner" || calls.Load() != 2 {
			t.Fatal(out, err)
		}
		j.ID = "scan2"
		prepare()
	}
	checkBot(copyArgs, "already_sent")
	j.Prompt = "请通过飞书通知 SVN 提交人本周的日常提醒"
	prepare()
	checkBot(map[string]any{"username": "yanggang", "revision": "r25", "text": "日常提醒", "purpose": "review_failed"}, "sent")
	if botCalls != 3 {
		t.Fatal(botCalls)
	}
	settings.Sender = "bot"
	if _, err := s.SetJobSender(ctx, "alice", "megre", settings.JobSender); err != nil {
		t.Fatal(err)
	}
	args["revision"] = "r24"
	if n.Available(ctx, c) {
		t.Fatal("old grant survived sender change")
	}
	fail("设置已变更")
}
