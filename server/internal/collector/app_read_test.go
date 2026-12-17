package collector

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAppReadGrantPinsTargetOwnerAndReadOnly(t *testing.T) {
	ctx := context.Background()
	appCalls, reads := 0, 0
	deny := false
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "tenant_access_token") {
			appCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "app-test", "expire": 7200})
			return
		}
		reads++
		if deny {
			_, _ = w.Write([]byte(`{"code":99991672}`))
			return
		}
		okJSON(w, map[string]any{"content": "approved document"})
	})
	s.PlatformApp = func() (string, string, error) { return "shared-app", "secret", nil }
	target, err := s.SaveTarget(ctx, "alice", Target{Name: "allowed", Source: "wiki", URL: "https://feishu.cn/docx/approved", Config: map[string]any{"identity": "auto"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.targetReadContext(ctx, target); err == nil {
		t.Fatal("ungranted target borrowed app")
	}
	if err = s.SetAppReadGrant(ctx, "alice", target.ID, "admin", true); err != nil {
		t.Fatal(err)
	}
	scoped, kind, err := s.targetReadContext(ctx, target)
	if err != nil || kind != "app" {
		t.Fatalf("%s %v", kind, err)
	}
	if _, err = s.Feishu(scoped, "alice", "auto", "GET", "/open-apis/docx/v1/documents/approved/raw_content", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Feishu(scoped, "bob", "auto", "GET", "/open-apis/docx/v1/documents/approved/raw_content", nil, nil); err == nil {
		t.Fatal("cross-owner read")
	}
	if _, err = s.Feishu(scoped, "alice", "auto", "POST", "/open-apis/docx/v1/documents", nil, map[string]any{}); err == nil {
		t.Fatal("write borrowed app")
	}
	if _, err = s.Feishu(ctx, "alice", "app", "GET", "/open-apis/docx/v1/documents/other/raw_content", nil, nil); err == nil {
		t.Fatal("raw app bypass")
	}
	for _, mutate := range []func(*Target){func(t *Target) { t.URL = "https://feishu.cn/docx/other" }, func(t *Target) { t.Config = map[string]any{"identity": "auto", "only_mine": false} }} {
		copy := target
		mutate(&copy)
		if _, _, e := s.targetReadContext(ctx, copy); e == nil {
			t.Fatal("changed resource inherited grant")
		}
	}
	if reads != 1 || appCalls != 1 {
		t.Fatal("rejected calls reached upstream")
	}
	if _, _, e := s.targetReadContext(ctx, target); e != nil || appCalls != 1 {
		t.Fatal("app token not cached")
	}
	seedIdentity(t, s, "alice", time.Now().Add(time.Hour))
	personalProfile, _ := s.Profile(ctx, "alice")
	personalProfile.FeishuAppID = ""
	personalProfile.OAuthAppID = "shared-app"
	_ = s.saveProfile(ctx, personalProfile, nil)
	deny = true
	personal, kind, err := s.targetReadContext(ctx, target)
	if err != nil || kind != "user" {
		t.Fatalf("personal identity not preferred: %s %v", kind, err)
	}
	if _, err = s.Feishu(personal, "alice", "auto", "GET", "/open-apis/docx/v1/documents/approved/raw_content", nil, nil); err == nil || appCalls != 1 {
		t.Fatal("resource denial fell back")
	}
	if err = s.SetAppReadGrant(ctx, "alice", target.ID, "admin", false); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Feishu(scoped, "alice", "auto", "GET", "/open-apis/docx/v1/documents/approved/raw_content", nil, nil); err == nil {
		t.Fatal("revoked in-flight grant used")
	}
}

func TestAppReadPinsMatchingIdentityAndHidesRevokedSnapshots(t *testing.T) {
	ctx := context.Background()
	s := testService(t, nil)
	s.PlatformApp = func() (string, string, error) { return "shared", "secret", nil }
	_ = s.saveProfile(ctx, Profile{UserID: "alice", DisplayName: "Alice", Aliases: []string{"alice"}}, nil)
	target, err := s.SaveTarget(ctx, "alice", Target{Name: "sheet", Source: "sheet", URL: "https://feishu.cn/sheets/a", Config: map[string]any{"identity": "auto", "only_mine": true, "discover_sheets": true}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetAppReadGrant(ctx, "alice", target.ID, "admin", true); err != nil {
		t.Fatal(err)
	}
	grant, _ := s.appGrant(ctx, target)
	scope := context.WithValue(ctx, readContextKey{}, &readIdentity{Owner: "alice", Kind: "app", Grant: grant})
	profile := readProfile(scope, Profile{DisplayName: "Bob", Aliases: []string{"bob"}})
	if profile.DisplayName != "Alice" || contains(profile.Aliases, "bob") {
		t.Fatal("editable aliases expanded app data")
	}
	snap := Snapshot{Items: []Item{{ID: "one", TargetID: target.ID, ReadIdentity: "app"}}}
	_ = s.Store.Commit(ctx, []Record{record("alice", "snapshot", target.ID, snap)})
	items, _ := s.Items(ctx, "alice")
	if len(items) != 1 {
		t.Fatal("granted snapshot hidden")
	}
	_ = s.SetAppReadGrant(ctx, "alice", target.ID, "admin", false)
	items, _ = s.Items(ctx, "alice")
	if len(items) != 0 {
		t.Fatal("revoked snapshot visible")
	}
	rows, _ := s.List(ctx, "alice", "snapshot")
	if len(rows) != 0 {
		t.Fatal("records endpoint bypass")
	}
}

func TestLegacyMigrationIsRepeatableAndPreservesCredentials(t *testing.T) {
	ctx := context.Background()
	s := testService(t, nil)
	s.PlatformApp = func() (string, string, error) { return "app", "secret", nil }
	p := map[string]any{"id": "alice", "display_name": "Alice", "jira_account": "alice", "jira_api_token": "legacy-token", "jira_jql": "assignee = alice", "notify_enabled": true}
	b := LegacyBundle{Env: map[string]string{"FEISHU_APP_ID": "app", "JIRA_BASE_URL": "https://jira.test"}, Sheets: map[string]any{"spreadsheets": []any{map[string]any{"id": "weekly", "name": "Weekly", "url": "https://feishu.cn/wiki/root", "discover_wiki_siblings": true, "discover_sheets": true}}}, Wiki: map[string]any{}, Rules: map[string]any{"rules": []any{map[string]any{"source": "jira", "when": map[string]any{"assignee": "me", "or_mentioned": true}, "notify": "instant"}}}}
	if err := s.saveProfile(ctx, Profile{UserID: "alice"}, &Credentials{JiraToken: "existing-token"}); err != nil {
		t.Fatal(err)
	}
	applied, err := s.ImportLegacyPerson(ctx, "alice", b, p)
	if err != nil || !applied {
		t.Fatalf("%v %v", applied, err)
	}
	profile, _ := s.Profile(ctx, "alice")
	creds, _ := s.credentials(ctx, profile)
	if creds.JiraToken != "existing-token" {
		t.Fatal("existing credential overwritten")
	}
	applied, err = s.ImportLegacyPerson(ctx, "alice", b, p)
	if err != nil || applied {
		t.Fatal("repeat migration reapplied")
	}
	targets, _ := list[Target](ctx, s.Store, "alice", "target")
	if len(targets) != 1 || targets[0].Source != "sheet" {
		t.Fatal("obsolete Jira collector imported")
	}
	for _, target := range targets {
		if target.Enabled || target.NotifyBaseline {
			t.Fatal("import sent notifications before baseline")
		}
	}
	rules, _ := list[Rule](ctx, s.Store, "alice", "rule")
	if len(rules) != 1 || !boolean(rules[0].LegacyWhen, "or_mentioned", false) {
		t.Fatal("legacy condition lost")
	}
	if !legacyRuleMatches(rules[0], Event{Item: Item{Source: "jira", Fields: map[string]any{"description": "hello [~alice]"}}}, profile) {
		t.Fatal("mention condition lost")
	}
	rules[0].LegacyWhen["unsupported"] = true
	if legacyRuleMatches(rules[0], Event{}, profile) {
		t.Fatal("unknown condition ignored")
	}
}

func TestSiblingSheetsDiscoverAndFilterRowsWithApp(t *testing.T) {
	ctx := context.Background()
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "tenant_access_token"):
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"app","expire":7200}`))
		case strings.HasSuffix(r.URL.Path, "get_node"):
			okJSON(w, map[string]any{"node": map[string]any{"space_id": "space", "parent_node_token": "parent", "obj_type": "sheet", "obj_token": "seed"}})
		case strings.HasSuffix(r.URL.Path, "/nodes"):
			if r.URL.Query().Get("parent_node_token") != "parent" {
				t.Error("wrong parent")
			}
			okJSON(w, map[string]any{"items": []any{map[string]any{"title": "周计划一", "obj_type": "sheet", "obj_token": "one"}, map[string]any{"title": "周计划二", "obj_type": "sheet", "obj_token": "two"}, map[string]any{"title": "其他", "obj_type": "sheet", "obj_token": "private"}}})
		case strings.HasSuffix(r.URL.Path, "/sheets/query"):
			if strings.Contains(r.URL.Path, "private") {
				t.Error("unmatched sibling read")
			}
			okJSON(w, map[string]any{"sheets": []any{map[string]any{"sheet_id": "tab", "title": "Sheet"}}})
		case strings.Contains(r.URL.Path, "/values/"):
			okJSON(w, map[string]any{"valueRange": map[string]any{"values": [][]string{{"标题", "开发人", "状态"}, {"mine", "alice", "doing"}, {"other", "bob", "doing"}}}})
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	})
	s.PlatformApp = func() (string, string, error) { return "app", "secret", nil }
	_ = s.saveProfile(ctx, Profile{UserID: "alice", DisplayName: "alice"}, nil)
	target, err := s.SaveTarget(ctx, "alice", Target{Name: "weekly", Source: "sheet", URL: "https://feishu.cn/wiki/seed", Config: map[string]any{"identity": "auto", "discover_wiki_siblings": true, "title_contains": "周计划", "discover_sheets": true, "only_mine": true}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetAppReadGrant(ctx, "alice", target.ID, "admin", true); err != nil {
		t.Fatal(err)
	}
	run, err := s.Scan(ctx, "alice", target.ID, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if run.Count != 2 || run.ReadIdentity != "app" || run.Samples[0].ID == run.Samples[1].ID {
		t.Fatalf("bad discovery: %+v", run)
	}
	for _, item := range run.Samples {
		if item.Title != "mine" {
			t.Fatal("other person's row leaked")
		}
	}
}
