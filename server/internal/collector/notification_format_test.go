package collector

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func formatEventNotification(e Event, p Profile) string {
	return eventNotification(e, p).text()
}

func TestWikiUpdateShowsEditInContext(t *testing.T) {
	const insertion = "，较大的共用图放Textures/BgDiCommonTex，Textures/BgDiOtherTex"
	prefix := strings.Repeat("原有内容 ", 1000) + "贴图放NewCommonAtlasTex"
	suffix := "\n" + strings.Repeat("其他规范 ", 1000)
	old, next := prefix+suffix, prefix+insertion+suffix
	e := Event{Kind: "updated", Before: map[string]any{"content": old},
		Item: Item{Source: "wiki", Title: "UI规范", URL: "https://example.com/wiki/ui", Fields: map[string]any{"content": next}}}
	for _, queued := range []bool{false, true} {
		if queued {
			e.ChangeDetails = []FieldChange{{Field: "content", Old: old, New: next}}
		}
		body := eventNotification(e, Profile{})
		message := body.text()
		left, right := []rune(prefix), []rune(suffix)
		want := "变更:\n…" + string(left[len(left)-20:]) + insertion + string(right[:20]) + "…\n时间:"
		if !strings.Contains(message, want) || !strings.Contains(message, e.Item.URL) {
			t.Fatalf("incorrect wiki update (queued details: %v): %s", queued, message)
		}
		if len(body[3]) != 3 || len(body[3][0].Style) != 0 || len(body[3][2].Style) != 0 ||
			body[3][1].Text != insertion || strings.Join(body[3][1].Style, ",") != "bold" {
			t.Fatalf("wrong highlighted range: %+v", body[3])
		}
	}
}

func TestWikiContentChangesMultipleEdits(t *testing.T) {
	old := "标题\n删掉\n保留的中间段落\n结尾"
	next := "标题\n保留的中间段落\n加入\n结尾"
	body := wikiContentChanges(old, next)
	got := body.text()
	if len(body) != 1 || !strings.Contains(got, "删掉") || !strings.Contains(got, "加入") || strings.Count(got, "保留的中间段落") != 1 {
		t.Fatal(got)
	}
	middle := strings.Repeat("😀", 41)
	distant := wikiContentChanges("旧"+middle+"甲", "新"+middle+"乙")
	if len(distant) != 2 || strings.Count(distant.text(), "😀") != 40 || !strings.Contains(distant.text(), "…\n…") {
		t.Fatal(distant)
	}
	got = wikiContentChanges("", strings.Repeat("图", 3000)).text()
	if !strings.Contains(got, "已截断") || len([]rune(got)) > 300 {
		t.Fatal("large insertion was not limited")
	}
}

func TestLegacySheetNotificationDetails(t *testing.T) {
	headers := []string{"任务", "空列", "空列2", "目标", "开发人", "验收人", "状态", "备注", "前端审核状态", "后端审核状态", "JIRA"}
	item := Item{ID: "row", Source: "sheet", Title: "区段排行榜", URL: "https://feishu.cn/wiki/doc?sheet=tab", Fields: map[string]any{"任务": "区段排行榜", "目标": "开发完", "开发人": "李智、", "验收人": "张卫", "状态": "进行中", "备注": "", "JIRA": "SG-71219"}, Sheet: sheetMetadata("A1:AZ1000", 8, headers, "2026.11.16-2026.11.20", []string{"状态", "开发人", "验收人", "备注", "JIRA"})}
	e := Event{Item: item, Kind: "created", At: time.Date(2026, 11, 18, 9, 48, 47, 0, time.UTC)}
	enrichEventChanges(&e, Item{}, time.Time{})
	message := formatEventNotification(e, Profile{Timezone: "Asia/Shanghai", JiraURL: "http://jira.example"})
	for _, want := range []string{"[SHEET] 2026.11.16-2026.11.20 · 区段排行榜", "类型: added", "字段:\n- 状态: 进行中", "- 备注: (空)", "[任务] [A9]:\n  (空) -> 区段排行榜", "[目标] [D9]:\n  (空) -> 开发完", "http://jira.example/browse/SG-71219", "时间: 2026-11-18T17:48:47+08:00", "链接: https://feishu.cn/wiki/doc?sheet=tab"} {
		if !strings.Contains(message, want) {
			t.Fatalf("missing %q in %s", want, message)
		}
	}
	if strings.Contains(message, "操作人:") || strings.Contains(message, "命中规则") {
		t.Fatal("invented actor or simplified template")
	}
	meta := sheetMetadata("D7:AZ100", 1, []string{"任务", "状态"}, "偏移范围", nil)
	if meta.Cells["任务"] != "D8" || meta.Cells["状态"] != "E8" {
		t.Fatalf("wrong range offsets: %v", meta.Cells)
	}
}

func TestLegacyJiraNotificationUsesMatchingHistory(t *testing.T) {
	since := time.Date(2026, 11, 18, 14, 0, 0, 0, time.UTC)
	before := Item{ID: "issue", Source: "jira", Fields: map[string]any{"assignee": map[string]any{"displayName": "张世文"}}}
	item := Item{ID: "issue", Source: "jira", Title: "入口刷新", URL: "http://jira.example/browse/SG-71219", Fields: map[string]any{"assignee": map[string]any{"displayName": "张卫"}}, Assignees: []string{"zhangwei", "张卫"}}
	before.Assignees = []string{"zhangshiwen", "张世文"}
	var issue map[string]any
	_ = json.Unmarshal([]byte(`{"changelog":{"histories":[{"created":"2026-11-18T22:24:21.496+0800","author":{"displayName":"张世文"},"items":[{"field":"assignee","fromString":"张世文","toString":"张卫"}]}]}}`), &issue)
	item.JiraHistory = jiraHistories(issue, since)
	e := Event{Item: item, Before: before.Fields, Kind: "updated", At: since.Add(time.Hour)}
	enrichEventChanges(&e, before, since)
	message := formatEventNotification(e, Profile{Timezone: "Asia/Shanghai"})
	for _, want := range []string{"[JIRA] 入口刷新", "类型: 轮询对账", "操作人: 张世文", "- assignee: 张世文 -> 张卫", "时间: 2026-11-18T22:24:21.496+08:00"} {
		if !strings.Contains(message, want) {
			t.Fatalf("missing %q in %s", want, message)
		}
	}
	item.JiraHistory[0].Changes[0].Old = "别人"
	e = Event{Item: item, Kind: "updated", At: since.Add(time.Hour)}
	enrichEventChanges(&e, before, since)
	if e.Actor != "" || !strings.Contains(formatEventNotification(e, Profile{}), "未获取到对应变更历史") {
		t.Fatal("unrelated history attributed to current change")
	}
	item.JiraHistory = nil
	e = Event{Item: item, Kind: "updated", At: since.Add(time.Hour)}
	enrichEventChanges(&e, before, since)
	if e.Actor != "" {
		t.Fatal("assignee substituted for actor")
	}
}

func TestRemovedFromQueryDoesNotInventFieldClearing(t *testing.T) {
	for _, source := range []string{"jira", "sheet"} {
		item := Item{ID: "item", Source: source, Title: "工作项", Fields: map[string]any{"assignee": map[string]any{"displayName": "张卫"}, "customfield_10000": "internal metadata"}}
		e := Event{Item: item, Kind: "removed", At: time.Now()}
		enrichEventChanges(&e, item, time.Time{})
		message := formatEventNotification(e, Profile{})
		if !strings.Contains(message, "移出监听范围") || !strings.Contains(message, "不代表原记录已删除或字段已清空") || strings.Contains(message, "customfield_10000") || strings.Contains(message, "张卫 ->") {
			t.Fatal(message)
		}
	}
}

func TestSheetNotifyFieldsArePresentationAndDeliveryHasDetails(t *testing.T) {
	goal := "未开始"
	message := ""
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/hook":
			var body struct {
				Content struct {
					Text string `json:"text"`
				} `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			message = body.Content.Text
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case strings.HasSuffix(r.URL.Path, "/sheets/query"):
			okJSON(w, map[string]any{"sheets": []any{map[string]any{"sheet_id": "tab", "title": "周计划"}}})
		default:
			okJSON(w, map[string]any{"valueRange": map[string]any{"values": []any{[]any{"单号", "标题", "开发人", "状态", "目标"}, []any{"T1", "任务", "alice", "进行中", goal}}}})
		}
	})
	ctx := context.Background()
	seedIdentity(t, s, "alice", time.Now().Add(time.Hour))
	p, _ := s.Profile(ctx, "alice")
	p.NotifyEnabled = true
	c, _ := s.credentials(ctx, p)
	c.BotWebhook = s.FeishuURL + "/hook"
	if err := s.saveProfile(ctx, p, &c); err != nil {
		t.Fatal(err)
	}
	target, err := s.SaveTarget(ctx, "alice", Target{Name: "sheet", Source: "sheet", URL: "https://test.feishu.cn/sheets/doc", Config: map[string]any{"sheet_ids": []string{"tab"}, "notify_fields": []string{"状态"}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.SaveRule(ctx, "alice", Rule{Name: "all", Enabled: true, Action: "instant", Source: "sheet"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Scan(ctx, "alice", target.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	s.Deliver(ctx)
	if message != "" {
		t.Fatal("baseline notification sent")
	}
	goal = "开发完"
	run, err := s.Scan(ctx, "alice", target.ID, false, nil)
	if err != nil || run.Changes != 1 {
		t.Fatalf("notify_fields suppressed real change: %v %v", run, err)
	}
	s.Deliver(ctx)
	for _, want := range []string{"[SHEET] 周计划 · 任务", "- 状态: 进行中", "[目标] [E2]:\n  未开始 -> 开发完"} {
		if !strings.Contains(message, want) {
			t.Fatalf("missing %q in delivered message %s", want, message)
		}
	}
	run, err = s.Scan(ctx, "alice", target.ID, false, nil)
	if err != nil || run.Changes != 0 {
		t.Fatalf("metadata caused repeat change: %v %v", run, err)
	}
}
