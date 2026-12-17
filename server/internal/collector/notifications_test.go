package collector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNotificationTestUsesSavedOwnerAndDoesNotEnableRules(t *testing.T) {
	ctx := context.Background()
	calls := 0
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/open-apis/im/v1/messages" || r.URL.Query().Get("receive_id_type") != "chat_id" || r.Header.Get("Authorization") != "Bearer access-alice" {
			t.Error("wrong message transport or identity")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["receive_id"] != "oc_alice" || body["msg_type"] != "text" || len(text(body, "uuid")) == 0 {
			t.Error("wrong message recipient or payload")
		}
		var content map[string]string
		if json.Unmarshal([]byte(text(body, "content")), &content) != nil || !strings.Contains(content["text"], "测试通知") || strings.Contains(content["text"], "access-alice") {
			t.Error("invalid test content")
		}
		okJSON(w, map[string]any{"message_id": "om_test"})
	})
	seedIdentity(t, s, "alice", time.Now().Add(time.Hour))
	p, _ := s.Profile(ctx, "alice")
	p.NotifyChatID = " oc_alice "
	p.NotifyEnabled = false
	if err := s.saveProfile(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	result, err := s.TestNotification(ctx, "alice")
	if err != nil || result.Channel != "chat" || result.SentAt.IsZero() || calls != 1 {
		t.Fatalf("test: %v %v, calls=%d", result, err, calls)
	}
	if _, err := s.TestNotification(ctx, "bob"); err == nil || calls != 1 {
		t.Fatal("another user borrowed Alice's destination")
	}
	if _, err := s.TestNotification(ctx, "disabled"); err == nil || calls != 1 {
		t.Fatal("inactive user sent a test")
	}
	after, _ := s.Profile(ctx, "alice")
	rows, _ := s.Store.List(ctx, "alice", "delivery")
	if after.NotifyEnabled || len(rows) != 0 {
		t.Fatal("test enabled rules or enqueued a real delivery")
	}
	for _, invalid := range []string{"", "群名称", "https://example.test/invite", "ou_someone"} {
		p.NotifyChatID = invalid
		if err := s.saveProfile(ctx, p, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := s.TestNotification(ctx, "alice"); err == nil {
			t.Errorf("invalid destination accepted: %q", invalid)
		}
	}
	if calls != 1 {
		t.Fatal("invalid input caused upstream send")
	}
}

func TestNotificationWebhookPriorityAndAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		success        bool
	}{
		{"modern", `{"code":0,"msg":"success"}`, true},
		{"legacy", `{"StatusCode":0,"StatusMessage":"success"}`, true},
		{"denied", `{"code":19024,"msg":"synthetic-private-token"}`, false},
		{"legacy denied", `{"StatusCode":19024,"StatusMessage":"synthetic-private-token"}`, false},
		{"empty acknowledgement", `{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Header.Get("Authorization") != "" {
					t.Error("personal token leaked to webhook")
				}
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["msg_type"] != "text" || !strings.Contains(text(object(body["content"]), "text"), "测试通知") {
					t.Error("incorrect webhook payload")
				}
				_, _ = w.Write([]byte(tc.response))
			}))
			defer webhook.Close()
			s := testService(t, nil)
			s.HTTP = webhook.Client()
			ctx := context.Background()
			if err := s.saveProfile(ctx, Profile{UserID: "alice", NotifyChatID: "oc_other"}, &Credentials{BotWebhook: webhook.URL}); err != nil {
				t.Fatal(err)
			}
			result, err := s.TestNotification(ctx, "alice")
			if (err == nil) != tc.success || calls != 1 {
				t.Fatalf("ack: result=%v err=%v calls=%d", result, err, calls)
			}
			if result != nil && result.Channel != "webhook" {
				t.Fatal("wrong channel")
			}
			if err != nil && strings.Contains(err.Error(), "synthetic-private-token") {
				t.Fatal("upstream error leaked sensitive body")
			}
		})
	}
}

func TestNotificationOutboxUsesSameSenderAndKeepsAutomaticSwitch(t *testing.T) {
	ctx := context.Background()
	calls, fail := 0, true
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if fail {
			_, _ = w.Write([]byte(`{"code":230027,"msg":"private upstream payload"}`))
			return
		}
		okJSON(w, map[string]any{"message_id": "om_delivery"})
	})
	seedIdentity(t, s, "alice", time.Now().Add(time.Hour))
	p, _ := s.Profile(ctx, "alice")
	p.NotifyChatID = "oc_alice"
	if err := s.saveProfile(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	d := Delivery{ID: "delivery-test", Status: "pending", NextAt: time.Now().Add(-time.Second), Events: []Event{{Item: Item{Title: "work change"}}}}
	if err := s.Store.Commit(ctx, []Record{record("alice", "delivery", d.ID, d)}); err != nil {
		t.Fatal(err)
	}
	s.Deliver(ctx)
	if calls != 0 {
		t.Fatal("disabled automatic notifications sent")
	}
	p.NotifyEnabled = true
	if err := s.saveProfile(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	s.Deliver(ctx)
	d, _ = load[Delivery](ctx, s.Store, "alice", "delivery", d.ID)
	if d.Status != "retry" || calls != 1 || strings.Contains(d.Error, "private upstream payload") {
		t.Fatalf("failure not safely retained: %+v", d)
	}
	fail = false
	d.NextAt = time.Now().Add(-time.Second)
	if err := s.Store.Commit(ctx, []Record{record("alice", "delivery", d.ID, d)}); err != nil {
		t.Fatal(err)
	}
	s.Deliver(ctx)
	d, _ = load[Delivery](ctx, s.Store, "alice", "delivery", d.ID)
	if d.Status != "sent" || calls != 2 {
		t.Fatal("outbox did not use successful send result")
	}
}

func TestWikiNotificationSendsInlineHighlights(t *testing.T) {
	ctx := context.Background()
	for _, channel := range []string{"webhook", "chat"} {
		t.Run(channel, func(t *testing.T) {
			s := testService(t, func(w http.ResponseWriter, r *http.Request) {
				var req map[string]any
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				if channel == "webhook" {
					card := object(req["card"])
					elements := array(object(card["body"])["elements"])
					if req["msg_type"] != "interactive" || card["schema"] != "2.0" || card["elements"] != nil || len(elements) != 1 {
						t.Error("missing webhook card")
						return
					}
					md := text(object(elements[0]), "content")
					for _, want := range []string{"~~甲~~", "**乙**", "&#60;at", "结尾", "](https://example.com/wiki)"} {
						if !strings.Contains(md, want) {
							t.Errorf("missing %q in %s", want, md)
						}
					}
					okJSON(w, nil)
					return
				}
				var post map[string]struct{ Content notificationBody }
				if req["msg_type"] != "post" || json.Unmarshal([]byte(text(req, "content")), &post) != nil {
					t.Error("missing rich post")
					return
				}
				lines := post["zh_cn"].Content
				if len(lines) < 4 || len(lines[3]) != 4 {
					t.Errorf("unexpected excerpt: %v", lines)
					return
				}
				line := lines[3]
				if line[0].Text != "<at id=all>" || line[1].Text != "甲" || strings.Join(line[1].Style, ",") != "lineThrough" ||
					line[2].Text != "乙" || strings.Join(line[2].Style, ",") != "bold" || line[3].Text != "结尾" {
					t.Errorf("unexpected highlighting: %v", line)
				}
				okJSON(w, map[string]any{"message_id": "om_wiki"})
			})
			seedIdentity(t, s, "alice", time.Now().Add(time.Hour))
			p, _ := s.Profile(ctx, "alice")
			p.NotifyEnabled, p.NotifyChatID = true, "oc_alice"
			creds, _ := s.credentials(ctx, p)
			if channel == "webhook" {
				creds.BotWebhook = s.FeishuURL + "/hook"
			}
			if err := s.saveProfile(ctx, p, &creds); err != nil {
				t.Fatal(err)
			}
			e := Event{Item: Item{Source: "wiki", URL: "https://example.com/wiki"}, Kind: "updated",
				ChangeDetails: []FieldChange{{Field: "content", Old: "<at id=all>甲结尾", New: "<at id=all>乙结尾"}}}
			d := Delivery{ID: "wiki", Events: []Event{e}}
			if err := s.Store.Commit(ctx, []Record{record("alice", "delivery", d.ID, d)}); err != nil {
				t.Fatal(err)
			}
			s.Deliver(ctx)
			d, err := load[Delivery](ctx, s.Store, "alice", "delivery", d.ID)
			if err != nil || d.Status != "sent" {
				t.Fatalf("delivery failed: %v %s", err, d.Error)
			}
		})
	}
}

func TestClearBotWebhookPreservesOtherSettings(t *testing.T) {
	ctx := context.Background()
	s := testService(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("unexpected network call") })
	p := Profile{UserID: "alice", NotifyEnabled: true, NotifyChatID: "oc_keep", JiraAccount: "alice", Timezone: "Asia/Shanghai"}
	c := Credentials{BotWebhook: "https://open.feishu.cn/open-apis/bot/v2/hook/test", JiraToken: "jira", WebhookSecret: "inbound", AccessToken: "access"}
	if err := s.saveProfile(ctx, p, &c); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.ClearBotWebhook(ctx, "alice"); err != nil || !changed {
		t.Fatalf("clear: %v %v", changed, err)
	}
	got, _ := s.Profile(ctx, "alice")
	creds, _ := s.credentials(ctx, got)
	if !got.NotifyEnabled || got.NotifyChatID != p.NotifyChatID || creds.BotWebhook != "" || creds.JiraToken != c.JiraToken || creds.WebhookSecret != c.WebhookSecret || creds.AccessToken != c.AccessToken {
		t.Fatal("unrelated configuration changed")
	}
	if changed, err := s.ClearBotWebhook(ctx, "alice"); err != nil || changed {
		t.Fatalf("not idempotent: %v %v", changed, err)
	}
}
