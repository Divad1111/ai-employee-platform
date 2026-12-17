package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func subscribe(t *testing.T, s *Service, owner string, target Target) Target {
	t.Helper()
	ctx := context.Background()
	if err := s.saveProfile(ctx, Profile{UserID: owner, DisplayName: owner, NotifyEnabled: true, Timezone: "Asia/Shanghai"}, nil); err != nil {
		t.Fatal(err)
	}
	target.Enabled = true
	target.Name = owner
	target.ID = owner + "-target"
	target, err := s.SaveTarget(ctx, owner, target)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetAppReadGrant(ctx, owner, target.ID, "admin", true); err != nil {
		t.Fatal(err)
	}
	return target
}

func TestSharedWiki(t *testing.T)              { testSharedWiki(t, NewMemoryStore()) }
func TestSharedWikiPostgres(t *testing.T)      { withCollectorDB(t, testSharedWiki) }
func TestPublicRetentionPostgres(t *testing.T) { withCollectorDB(t, testPublicRetention) }
func TestPublicSubscriptionsPostgres(t *testing.T) {
	withCollectorDB(t, testPublicSubscriptionIsolation)
}
func withCollectorDB(t *testing.T, check func(*testing.T, Store)) {
	dsn := os.Getenv("COLLECTOR_TEST_DSN")
	if dsn == "" {
		t.Skip("use isolated migrated test database")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin := stdlib.OpenDB(*cfg)
	defer admin.Close()
	schema := fmt.Sprintf("test_shared_%d", time.Now().UnixNano())
	if _, err = admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP SCHEMA " + schema + " CASCADE")
	cfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	for _, table := range []string{"collector_records", "collector_leases"} {
		if _, err = db.Exec("CREATE TABLE " + table + " (LIKE public." + table + " INCLUDING ALL)"); err != nil {
			t.Fatal(err)
		}
	}
	check(t, NewPostgresStore(db))
}

func testSharedWiki(t *testing.T, store Store) {
	ctx := context.Background()
	var reads, version atomic.Int32
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "tenant_access_token") {
			fmt.Fprint(w, `{"code":0,"tenant_access_token":"platform","expire":7200}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer platform" {
			t.Error("unexpected token")
		}
		reads.Add(1)
		okJSON(w, map[string]any{"content": fmt.Sprintf("document-v%d", version.Load())})
	})
	s.Store = store
	s.PlatformApp = func() (string, string, error) { return "shared", "secret", nil }
	target := Target{Source: "wiki", URL: "https://feishu.cn/docx/doc", Config: map[string]any{"identity": "auto"}}
	a, b := subscribe(t, s, "alice", target), subscribe(t, s, "bob", target)
	for _, sub := range []Target{a, b} {
		action := "record"
		if sub.OwnerID == "alice" {
			action = "instant"
		}
		if _, err := s.SaveRule(ctx, sub.OwnerID, Rule{Name: action, TargetID: sub.ID, Enabled: true, Action: action}); err != nil {
			t.Fatal(err)
		}
	}
	type result struct {
		run Run
		err error
	}
	done := make(chan result, 2)
	for _, sub := range []Target{a, b} {
		go func() {
			r, e := s.Scan(ctx, sub.OwnerID, sub.ID, false, nil)
			done <- result{r, e}
		}()
	}
	for range 2 {
		res := <-done
		if res.err != nil || res.run.Changes != 1 || res.run.Events[0].Action != "record" {
			t.Fatalf("initial baseline: %v %+v", res.err, res.run)
		}
	}
	if reads.Load() != 1 {
		t.Fatalf("concurrent subscriptions made %d reads", reads.Load())
	}
	data, err := store.List(ctx, "", sourceDataKind)
	if err != nil || len(data) != 1 || strings.Contains(string(data[0].Body), "alice-target") {
		t.Fatal("expected one neutral source", err)
	}
	if _, err = s.List(ctx, "alice", sourceDataKind); err == nil {
		t.Fatal("source exposed")
	}
	for _, sub := range []Target{a, b} {
		raw, err := store.Get(ctx, sub.OwnerID, "snapshot", sub.ID)
		if err != nil || strings.Contains(string(raw), "document-v") {
			t.Fatal("duplicate snapshot", err)
		}
		items, err := s.Items(ctx, sub.OwnerID)
		if err != nil || len(items) != 1 || items[0].ID != sub.ID+":doc" || items[0].TargetID != sub.ID {
			t.Fatalf("wrong projection: %v %+v", err, items)
		}
		runs, err := s.List(ctx, sub.OwnerID, "run")
		if err != nil || len(runs) != 1 || strings.Contains(string(runs[0].Body), "document-v") {
			t.Fatal("duplicate samples or events", err)
		}
	}
	version.Store(1)
	scan := func(tgt Target) Run {
		r, err := s.Scan(ctx, tgt.OwnerID, tgt.ID, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := scan(a)
	// Bob has not consumed this version yet.
	items, err := s.Items(ctx, "bob")
	if err != nil || len(items) != 1 || items[0].Content != "document-v0" {
		t.Fatal("cursor advanced before scan", err)
	}
	second := scan(b)
	if reads.Load() != 2 || first.Changes != 1 || second.Changes != 1 || first.Events[0].Action != "instant" || second.Events[0].Action != "record" || second.CollectionMode != "reused" {
		t.Fatalf("independent decisions: %d %+v %+v", reads.Load(), first, second)
	}
	for _, sub := range []Target{a, b} {
		d, err := list[Delivery](ctx, store, sub.OwnerID, "delivery")
		if err != nil || sub.OwnerID == "alice" && len(d) != 1 || sub.OwnerID == "bob" && len(d) != 0 {
			t.Fatal("outbox not independent", err)
		}
	}
	if scan(a).Changes != 0 || scan(b).Changes != 0 || reads.Load() != 3 {
		t.Fatal("same content produced a second event or fetch")
	}
	if _, err = s.RequestScan(ctx, "alice", a.ID); err != nil {
		t.Fatal(err)
	}
	scan(a)
	if _, err = s.RequestScan(ctx, "bob", b.ID); err != nil {
		t.Fatal(err)
	}
	scan(b)
	if reads.Load() != 5 {
		t.Fatal("manual scan returned stale cache")
	}
	if err = s.SetAppReadGrant(ctx, "bob", b.ID, "admin", false); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Scan(ctx, "bob", b.ID, false, nil); err == nil {
		t.Fatal("revoked grant reused source")
	}
	items, err = s.Items(ctx, "bob")
	if err != nil || len(items) > 0 {
		t.Fatal("revoked data visible", err)
	}
	if err = s.Delete(ctx, "bob", "target", b.ID); err != nil {
		t.Fatal(err)
	}
	if err = store.Prune(ctx, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	items, err = s.Items(ctx, "alice")
	data, _ = store.List(ctx, "", sourceDataKind)
	if err != nil || len(items) != 1 || len(data) != 1 {
		t.Fatal("deleted live revision or retained stale revision", err, len(data))
	}
	if err = s.Delete(ctx, "alice", "target", a.ID); err != nil {
		t.Fatal(err)
	}
	if err = store.Prune(ctx, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	data, _ = store.List(ctx, "", sourceDataKind)
	if len(data) != 0 {
		t.Fatal("unused source not collected")
	}
}

func TestLegacySnapshotAndMissedVersions(t *testing.T) {
	ctx := context.Background()
	var version atomic.Int32
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "tenant_access_token") {
			fmt.Fprint(w, `{"code":0,"tenant_access_token":"platform","expire":7200}`)
			return
		}
		okJSON(w, map[string]any{"content": fmt.Sprintf("document-v%d", version.Load())})
	})
	s.PlatformApp = func() (string, string, error) { return "shared", "secret", nil }
	target := Target{Source: "wiki", URL: "https://feishu.cn/docx/doc", Config: map[string]any{"identity": "auto"}}
	a, b := subscribe(t, s, "alice", target), subscribe(t, s, "bob", target)
	if _, err := s.Scan(ctx, "alice", a.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	preview, err := s.Scan(ctx, "bob", b.ID, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	old := Snapshot{Items: preview.Samples, ScannedAt: time.Now().Add(-time.Hour), Version: b.Version}
	if err = s.Store.Commit(ctx, []Record{record("bob", "snapshot", b.ID, old)}); err != nil {
		t.Fatal(err)
	}
	if r, err := s.Scan(ctx, "bob", b.ID, false, nil); err != nil || r.Changes != 0 || r.CollectionMode != "reused" {
		t.Fatalf("legacy transition: %v %+v", err, r)
	}
	for i := int32(1); i <= 2; i++ {
		version.Store(i)
		if _, err = s.Scan(ctx, "alice", a.ID, false, nil); err != nil {
			t.Fatal(err)
		}
	}
	r, err := s.Scan(ctx, "bob", b.ID, false, nil)
	if err != nil || r.Changes != 1 || r.Events[0].Before["content"] != "document-v0" || r.Events[0].Item.Content != "document-v2" {
		t.Fatalf("lagging subscriber: %v %+v", err, r)
	}
	embedded := Item{Source: "wiki", Fields: map[string]any{"obj_type": "sheet"}, Content: `[{"fields":{"name":"source:unrelated"},"id":"source:tab:1"}]`}
	projected := localItems([]Item{embedded}, "user-target", time.Now())[0]
	if projected.Content != `[{"fields":{"name":"source:unrelated"},"id":"user-target:tab:1"}]` || projected.Fields["content"] != projected.Content {
		t.Fatal(projected.Content)
	}
}

func TestSharedScopeAndPersonalFallback(t *testing.T) {
	ctx := withReadBatch(context.Background())
	var reads atomic.Int32
	var deny atomic.Bool
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "tenant_access_token") {
			fmt.Fprint(w, `{"code":0,"tenant_access_token":"platform","expire":7200}`)
			return
		}
		reads.Add(1)
		if deny.Load() {
			fmt.Fprint(w, `{"code":99991672}`)
			return
		}
		content := "public"
		if r.Header.Get("Authorization") == "Bearer access-bob" {
			content = "personal"
		}
		okJSON(w, map[string]any{"content": content})
	})
	s.PlatformApp = func() (string, string, error) { return "shared", "secret", nil }
	target := Target{Source: "wiki", URL: "https://feishu.cn/docx/doc", Config: map[string]any{"identity": "auto"}}
	a, b := subscribe(t, s, "alice", target), subscribe(t, s, "bob", target)
	if _, err := s.Scan(ctx, "alice", a.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	// A successful preview must bypass the published head and leave no subscription.
	preview, err := s.Scan(context.Background(), "bob", b.ID, true, nil)
	if err != nil || len(preview.Samples) != 1 || reads.Load() != 2 {
		t.Fatal("preview", err)
	}
	if _, err = s.Store.Get(ctx, "bob", "snapshot", b.ID); err != ErrNotFound {
		t.Fatal("preview advanced subscription")
	}
	b.Config["recursive"] = true
	b, err = s.SaveTarget(ctx, "bob", b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Scan(ctx, "bob", b.ID, false, nil); err == nil {
		t.Fatal("borrowed grant after configuration change")
	}
	if err = s.SetAppReadGrant(ctx, "bob", b.ID, "admin", true); err != nil {
		t.Fatal(err)
	}
	if r, e := s.Scan(ctx, "bob", b.ID, false, nil); e != nil || r.CollectionMode != "source" || reads.Load() != 3 {
		t.Fatal("different config reused cache", e)
	}
	delete(b.Config, "recursive")
	b, err = s.SaveTarget(ctx, "bob", b)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetAppReadGrant(ctx, "bob", b.ID, "admin", true); err != nil {
		t.Fatal(err)
	}
	seedIdentity(t, s, "bob", time.Now().Add(time.Hour))
	p, err := s.Profile(ctx, "bob")
	if err != nil {
		t.Fatal(err)
	}
	p.OAuthAppID = "shared"
	if err = s.saveProfile(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	run, err := s.Scan(ctx, "bob", b.ID, false, nil)
	if err != nil || run.CollectionMode != "independent" || run.ReadIdentity != "user" || len(run.Samples) != 1 || run.Samples[0].Content != "personal" {
		t.Fatal("personal authorization lost", err)
	}
	deny.Store(true)
	if _, err = s.Scan(ctx, "bob", b.ID, false, nil); err == nil {
		t.Fatal("denial borrowed app data")
	}
	items, err := s.Items(ctx, "bob")
	if err != nil || len(items) != 1 || items[0].Content != "personal" {
		t.Fatal("failed scan advanced snapshot", err)
	}
	items, err = s.Items(ctx, "alice")
	if err != nil || len(items) != 1 || items[0].Content != "public" {
		t.Fatal("personal data leaked", err)
	}
}

func TestSharedSheetFiltersBeforeStorage(t *testing.T) {
	ctx := withReadBatch(context.Background())
	var reads atomic.Int32
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "tenant_access_token"):
			fmt.Fprint(w, `{"code":0,"tenant_access_token":"app","expire":7200}`)
		case strings.HasSuffix(r.URL.Path, "/sheets/query"):
			okJSON(w, map[string]any{"sheets": []any{map[string]any{"sheet_id": "tab", "title": "Sheet"}}})
		case strings.Contains(r.URL.Path, "/values/"):
			reads.Add(1)
			okJSON(w, map[string]any{"valueRange": map[string]any{"values": [][]string{{"标题", "开发人"}, {"A", "alice"}, {"B", "bob"}, {"unrelated", "charlie"}}}})
		default:
			t.Errorf("unexpected URL: %s", r.URL.Path)
		}
	})
	s.PlatformApp = func() (string, string, error) { return "shared", "secret", nil }
	target := Target{Source: "sheet", URL: "https://feishu.cn/sheets/test", Config: map[string]any{"identity": "auto", "discover_sheets": true, "only_mine": true}}
	for _, owner := range []string{"alice", "bob"} {
		sub := subscribe(t, s, owner, target)
		run, err := s.Scan(ctx, owner, sub.ID, false, nil)
		if err != nil || run.Count != 1 {
			t.Fatalf("filter: %v %+v", err, run)
		}
		items, err := s.Items(ctx, owner)
		if err != nil || len(items) != 1 || items[0].Assignees[0] != owner {
			t.Fatalf("wrong subscriber: %v %+v", err, items)
		}
	}
	data, _ := s.Store.List(ctx, "", sourceDataKind)
	b, _ := json.Marshal(data)
	if reads.Load() != 1 || len(data) != 2 || strings.Contains(string(b), "unrelated") {
		t.Fatalf("read count %d or bad projection %s", reads.Load(), b)
	}
}
