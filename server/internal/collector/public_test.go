package collector

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPublicSubscriptionIsolation(t *testing.T) {
	testPublicSubscriptionIsolation(t, NewMemoryStore())
}
func testPublicSubscriptionIsolation(t *testing.T, store Store) {
	ctx := context.Background()
	var reads atomic.Int32
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "tenant_access_token"):
			fmt.Fprint(w, `{"code":0,"tenant_access_token":"platform","expire":7200}`)
		case strings.HasSuffix(r.URL.Path, "/sheets/query"):
			okJSON(w, map[string]any{"sheets": []any{map[string]any{"sheet_id": "tab", "title": "Sheet"}}})
		case strings.Contains(r.URL.Path, "/values/"):
			if r.Header.Get("Authorization") != "Bearer platform" {
				t.Error("not using platform")
			}
			n := reads.Add(1)
			okJSON(w, map[string]any{"valueRange": map[string]any{"values": [][]string{{"标题", "开发人", "状态"}, {"A", "alice", fmt.Sprint(n)}, {"B", "bob", "todo"}, {"C", "carol", "todo"}}}})
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	})
	s.Store = store
	s.PublicSources = true
	s.PlatformApp = func() (string, string, error) { return "app", "key", nil }
	a := Target{Name: "test", Source: "sheet", URL: "https://feishu.cn/sheets/test", Config: map[string]any{"identity": "user", "discover_sheets": true, "only_mine": true}}
	if _, err := s.SaveTarget(WithSourceCreation(ctx, false), "alice", a); err == nil {
		t.Fatal("created without permission")
	}
	alice := subscribe(t, s, "alice", a)
	a.Config = map[string]any{"identity": "auto", "discover_sheets": true, "only_mine": true}
	bob := subscribe(t, s, "bob", a)
	if alice.SourceID == "" || alice.SourceID != bob.SourceID {
		t.Fatal("duplicate source")
	}
	if err := s.SyncPublicSources(ctx); err != nil {
		t.Fatal(err)
	}
	views, e := s.Sources(ctx, "alice", false)
	if e != nil || len(views) != 1 || views[0].Subscribers != 2 || views[0].Config != nil {
		t.Fatal(e, views)
	}
	src := views[0].PublicSource
	if e = s.ChangeSource(ctx, src.ID, src, true); e == nil {
		t.Fatal("deleted subscribed source")
	}
	g := &sourceGroup{src: src, members: []Target{alice, bob}}
	s.scanGroup(ctx, g)
	s.scanGroup(ctx, g)
	if _, ok := store.(*pgStore); ok {
		stats := s.PublicStats(ctx)
		if stats["users"] != 2 || stats["bytes"] == 0 {
			t.Fatal("stats", stats)
		}
		rows, e := s.Recent(ctx, "alice", "run_status")
		if e != nil || len(rows) != 1 {
			t.Fatal("recent", e, len(rows))
		}
	}
	for _, kind := range []string{"run", "source_run"} {
		if rows, e := store.List(ctx, "*", kind); e != nil || len(rows) != 0 {
			t.Fatal("unchanged history", kind, e, len(rows))
		}
	}
	data, _ := s.Store.List(ctx, "", sourceDataKind)
	if reads.Load() != 1 || len(data) != 1 {
		t.Fatalf("got reads %d revisions %d", reads.Load(), len(data))
	}
	for _, v := range g.members {
		items, err := s.Items(ctx, v.OwnerID)
		if err != nil || len(items) != 1 || items[0].Assignees[0] != v.OwnerID {
			t.Fatal(v.OwnerID, err, items)
		}
		rows, _ := s.List(ctx, v.OwnerID, "event")
		if len(rows) > 0 {
			t.Fatal("baseline stored as history")
		}
	}
	if e = s.Store.Commit(ctx, []Record{record("alice", "rule", "r", Rule{ID: "r", Name: "test", Enabled: true, Action: "record"})}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RequestScan(ctx, "alice", alice.ID); e != nil {
		t.Fatal(e)
	}
	g.manual = true
	s.scanGroup(ctx, g)
	if reads.Load() != 2 {
		t.Fatal("manual scans did not coalesce", reads.Load())
	}
	history, err := list[Run](ctx, s.Store, "alice", "run")
	if err != nil || len(history) != 1 || len(history[0].EventIDs) != 1 || len(history[0].Samples) > 0 || len(history[0].Events) > 0 {
		t.Fatal("unexpected run summary", err, history)
	}
	if rows, _ := store.List(ctx, "", "source_run"); len(rows) != 1 {
		t.Fatal("expected one change in source history", len(rows))
	}
	matches, _ := s.List(ctx, "alice", "match")
	other, _ := s.List(ctx, "bob", "match")
	if len(matches) != 1 || len(other) != 0 {
		t.Fatal("rule isolation", len(matches), len(other))
	}
	if e = s.SetAppReadGrant(ctx, "alice", alice.ID, "admin", false); e != nil {
		t.Fatal(e)
	}
	items, e := s.Items(ctx, "alice")
	if e != nil || len(items) != 0 {
		t.Fatal("revoked subscription sees data", e)
	}
	matches, _ = s.List(ctx, "alice", "match")
	if len(matches) != 0 {
		t.Fatal("revoked match leak")
	}
	for _, v := range g.members {
		v.Enabled = false
		if _, e = s.SaveTarget(ctx, v.OwnerID, v); e != nil {
			t.Fatal(e)
		}
	}
	views, e = s.Sources(ctx, "alice", false)
	if e != nil || len(views) != 1 || views[0].Subscribers != 0 || views[0].Status != "无订阅，已暂停" {
		t.Fatal(e, views)
	}
}

func TestPublicRetention(t *testing.T) { testPublicRetention(t, NewMemoryStore()) }
func testPublicRetention(t *testing.T, st Store) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	ev := Event{ID: "linked", Item: Item{TargetID: "t", Content: "sensitive body"}}
	row := record("alice", "event", ev.ID, ev)
	row.Updated = now.Add(-31 * 24 * time.Hour)
	d := Delivery{ID: "d", Linked: true, Status: "retry", Events: []Event{ev}}
	queue := deliveryRecord("alice", d)
	if strings.Contains(string(queue.Body), "sensitive body") {
		t.Fatal("duplicated delivery body")
	}
	if e := st.Commit(ctx, []Record{row, queue}); e != nil {
		t.Fatal(e)
	}
	if e := st.Prune(ctx, now); e != nil {
		t.Fatal(e)
	}
	service := NewService(st, nil)
	stored, e := load[Delivery](ctx, st, "alice", "delivery", "d")
	if e != nil {
		t.Fatal(e)
	}
	events, e := service.deliveryEvents(ctx, "alice", stored)
	if e != nil || len(events) != 1 || events[0].Item.Content != ev.Item.Content {
		t.Fatal("lost pending delivery", e)
	}
	d.Status = "sent"
	if e := st.Commit(ctx, []Record{deliveryRecord("alice", d)}); e != nil {
		t.Fatal(e)
	}
	if e := st.Prune(ctx, now); e != nil {
		t.Fatal(e)
	}
	if _, e := st.Get(ctx, "alice", "event", ev.ID); e != ErrNotFound {
		t.Fatal("retained expired event after send")
	}
	for _, v := range []struct {
		k, status string
		keep      bool
	}{
		{"run", "running", true}, {"run", "queued", true}, {"run", "failed", false}, {"delivery", "retry", true}, {"delivery", "sent", false}, {"delivery", "failed", false}, {"delivery", "pending", true}, {"rule", "", true}, {"snapshot", "", true}, {"event", "", false}, {"match", "", false}, {"source_run", "", false}, {"call", "", false}, {"job_notice", "", false},
	} {
		row := record("alice", v.k, v.status, map[string]string{"status": v.status})
		row.Updated = now.Add(-30 * 24 * time.Hour)
		if err := st.Commit(ctx, []Record{row}); err != nil {
			t.Fatal(err)
		}
		if err := st.Prune(ctx, now); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Get(ctx, "alice", v.k, v.status); err != nil {
			t.Fatal("deleted on boundary", v)
		}
		if err := st.Prune(ctx, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Get(ctx, "alice", v.k, v.status); (err == nil) != v.keep {
			t.Fatalf("%v err=%v", v, err)
		}
	}
}

func TestPublicScopeHonorsSheetQuery(t *testing.T) {
	a := Target{Source: "sheet", URL: "https://feishu.cn/sheets/book?sheet=A"}
	b := a
	b.URL = "https://feishu.cn/sheets/book?sheet=B"
	if publicSpec(a, Profile{}).ID == publicSpec(b, Profile{}).ID {
		t.Fatal("different sheet ranges shared")
	}
	b.Config = map[string]any{"sheet_id": "A", "only_mine": true}
	if publicSpec(a, Profile{}).ID != publicSpec(b, Profile{}).ID {
		t.Fatal("equivalent ranges split")
	}
}
