package collector

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type LegacyBundle struct {
	Unavailable         map[string]string
	People              []map[string]any
	Sheets, Wiki, Rules map[string]any
	Env                 map[string]string
}

func ReadLegacyBundle(root string) (LegacyBundle, error) {
	b := LegacyBundle{Env: map[string]string{}}
	raw, err := os.ReadFile(filepath.Join(root, ".env"))
	if err != nil {
		return b, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok {
			b.Env[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), "\"'")
		}
	}
	read := func(path string) (map[string]any, error) {
		raw, e := os.ReadFile(filepath.Join(root, path))
		if e != nil {
			return nil, e
		}
		var m map[string]any
		e = yaml.Unmarshal(raw, &m)
		return m, e
	}
	people, err := read("data/people.yaml")
	if err != nil {
		return b, err
	}
	seen := map[string]bool{}
	for _, v := range array(people["people"]) {
		p := object(v)
		id := text(p, "id")
		if len(id) < 3 || len(id) > 32 || seen[id] {
			return b, errors.New("人员 ID 缺失、重复或长度不合要求")
		}
		seen[id] = true
		b.People = append(b.People, p)
	}
	if len(b.People) == 0 {
		return b, errors.New("旧人员名单为空")
	}
	b.Sheets, err = read("config/sheets.yaml")
	if err != nil {
		return b, err
	}
	b.Wiki, err = read("config/wiki.yaml")
	if err != nil {
		return b, err
	}
	b.Rules, err = read("config/rules.yaml")
	return b, err
}
func legacyID(parts ...string) string           { return "legacy-" + digest(parts)[:24] }
func LegacyUsername(p map[string]any) string    { return text(p, "id") }
func LegacyDisplayName(p map[string]any) string { return text(p, "display_name") }
func LegacyEmail(p map[string]any) string       { return text(p, "email") }
func (b LegacyBundle) Targets(p map[string]any) ([]Target, error) {
	interval, _ := strconv.Atoi(b.Env["RECONCILE_INTERVAL_MINUTES"])
	if interval < 1 {
		interval = 60
	}
	makeTarget := func(id, name, source, link string, cfg map[string]any) Target {
		return Target{ID: legacyID(source, id), Name: name, Source: source, URL: link, IntervalMinutes: interval, Timezone: "Asia/Shanghai", Config: cfg}
	}
	out := []Target{}
	if jql := text(p, "jira_jql"); jql != "" {
		out = append(out, makeTarget("personal", "我的 Jira 工作项", "jira", "", map[string]any{"jql": jql, "only_mine": false, "incremental": false, "overlap_minutes": 10}))
	}
	defaults := object(b.Sheets["defaults"])
	for _, v := range array(b.Sheets["spreadsheets"]) {
		r := object(v)
		cfg := map[string]any{}
		for k, v := range defaults {
			cfg[k] = v
		}
		for k, v := range r {
			switch k {
			case "id", "name", "url", "enabled", "sheets":
			default:
				cfg[k] = v
			}
		}
		cfg["identity"], cfg["only_mine"] = "auto", true
		cfg["title_column_index"], cfg["auto_header"], cfg["skip_unmatched_sheets"], cfg["duplicate_occurrence"] = 1, true, true, true
		tabs := array(r["sheets"])
		if len(tabs) == 0 {
			tabs = []any{map[string]any{}}
		}
		for i, tab := range tabs {
			c := map[string]any{}
			for k, v := range cfg {
				c[k] = v
			}
			for k, v := range object(tab) {
				if k != "name" {
					c[k] = v
				}
			}
			if id := text(c, "sheet_id"); id != "" {
				c["sheet_ids"] = []string{id}
			}
			t := makeTarget(text(r, "id")+strconv.Itoa(i), text(r, "name"), "sheet", text(r, "url"), c)
			if !boolean(r, "enabled", true) {
				t.MigrationNote = "旧配置已停用"
			}
			out = append(out, t)
		}
	}
	for _, section := range []string{"knowledge_roots", "documents"} {
		for _, v := range array(b.Wiki[section]) {
			r := object(v)
			search := section == "knowledge_roots"
			t := makeTarget(section+":"+text(r, "id"), text(r, "name"), "wiki", text(r, "url"), map[string]any{"identity": "auto", "search_only": search, "recursive": search, "max_depth": 5, "max_nodes": 200, "obj_types": []string{"docx", "doc"}})
			if !boolean(r, "enabled", true) {
				t.MigrationNote = "旧配置已停用"
			}
			out = append(out, t)
		}
	}
	for i := range out {
		if reason := b.Unavailable[out[i].ID]; reason != "" {
			out[i].MigrationNote = reason
		}
		if strings.Contains(out[i].MigrationNote, "实际类型为 sheet") {
			out[i].MigrationNote = ""
			out[i].Config["include_sheets"] = true
			out[i].Config["obj_types"] = []string{"docx", "doc", "sheet", "sheets"}
		}
		t := out[i]
		if err := validateTarget(t); err != nil {
			return nil, fmt.Errorf("目标 %s：%w", t.Name, err)
		}
	}
	return out, nil
}
func (b LegacyBundle) RulesFor(p map[string]any) []Rule {
	out := []Rule{}
	for i, v := range array(b.Rules["rules"]) {
		r := object(v)
		source := text(r, "source")
		rule := Rule{ID: legacyID("rule", source, strconv.Itoa(i)), Name: "原采集器 · " + source, Source: source, Priority: i + 1, Match: "all", Action: valueOr(text(r, "notify"), "record"), AggregateMinutes: integer(p, "notify_aggregate_minutes", 10), LegacyWhen: object(r["when"]), Conditions: []Condition{}}
		switch source {
		case "jira", "sheet", "wiki":
			rule.Enabled = true
		case "meego":
			rule.MigrationNote = "待补全飞书项目 Plugin ID、Secret、本人 User Key 和事件来源；已保留原事件类型条件"
		case "bitable":
			rule.MigrationNote = "待补全多维表格 App Token、Table ID 和扫描目标"
		case "feishu_im":
			rule.MigrationNote = "待补全群 Chat ID 和本人飞书身份映射，并配置群消息扫描目标"
		default:
			rule.MigrationNote = "旧来源暂未配置扫描目标"
		}
		out = append(out, rule)
	}
	return out
}

// ImportLegacyPerson is idempotent per source person; existing credentials win.
// It runs offline so file-vault writes cannot race with the server's cached vault.
func (s *Service) ImportLegacyPerson(ctx context.Context, owner string, b LegacyBundle, person map[string]any) (bool, error) {
	marker := legacyID("person", LegacyUsername(person))
	if _, err := s.Store.Get(ctx, owner, "migration", marker); err == nil {
		return false, nil
	} else if !errors.Is(err, ErrNotFound) {
		return false, err
	}
	targets, err := b.Targets(person)
	if err != nil {
		return false, err
	}
	p, err := s.Profile(ctx, owner)
	if err != nil {
		return false, err
	}
	c, err := s.credentials(ctx, p)
	if err != nil {
		return false, err
	}
	fill := func(dst *string, v string) {
		if *dst == "" {
			*dst = v
		}
	}
	fill(&p.DisplayName, text(person, "display_name"))
	fill(&p.JiraAccount, text(person, "jira_account"))
	fill(&p.JiraURL, b.Env["JIRA_BASE_URL"])
	fill(&p.JiraAuth, valueOr(text(person, "jira_auth_mode"), valueOr(b.Env["JIRA_AUTH_MODE"], "pat")))
	fill(&p.MeegoURL, b.Env["MEEGO_BASE_URL"])
	fill(&p.MeegoUserKey, text(person, "meego_user_key"))
	fill(&p.MeegoPluginID, b.Env["MEEGO_PLUGIN_ID"])
	fill(&c.JiraToken, text(person, "jira_api_token"))
	fill(&c.BotWebhook, valueOr(text(person, "bot_webhook_url"), b.Env["FEISHU_BOT_WEBHOOK_URL"]))
	fill(&c.MeegoSecret, b.Env["MEEGO_PLUGIN_SECRET"])
	if s.PlatformApp != nil {
		app, _, e := s.PlatformApp()
		if e == nil && app == b.Env["FEISHU_APP_ID"] {
			fill(&p.FeishuOpenID, text(person, "feishu_open_id"))
		}
	}
	for _, a := range append(stringsOf(person["aliases"]), LegacyUsername(person)) {
		if a != "" && !contains(p.Aliases, a) {
			p.Aliases = append(p.Aliases, a)
		}
	}
	fill(&p.Scopes, b.Env["FEISHU_OAUTH_SCOPES"])
	// First successful scan is a baseline, even when notification rules are enabled.
	p.NotifyEnabled = boolean(person, "notify_enabled", false)
	if err = s.saveProfile(ctx, p, &c); err != nil {
		return false, err
	}
	for _, t := range targets {
		if _, e := s.Store.Get(ctx, owner, "target", t.ID); errors.Is(e, ErrNotFound) {
			if _, err = s.SaveTarget(ctx, owner, t); err != nil {
				return false, err
			}
		} else if e != nil {
			return false, e
		}
		if text(t.Config, "identity") == "auto" {
			if err = s.SetAppReadGrant(ctx, owner, t.ID, "legacy-migration", true); err != nil {
				return false, err
			}
		}
	}
	for _, r := range b.RulesFor(person) {
		if _, e := s.Store.Get(ctx, owner, "rule", r.ID); errors.Is(e, ErrNotFound) {
			if _, err = s.SaveRule(ctx, owner, r); err != nil {
				return false, err
			}
		} else if e != nil {
			return false, e
		}
	}
	err = s.Store.Commit(ctx, []Record{record(owner, "migration", marker, map[string]any{"source": "personal-work-collector", "person_id": LegacyUsername(person), "at": time.Now().UTC(), "targets": len(targets), "rules": len(b.RulesFor(person)), "notify_enabled": p.NotifyEnabled})})
	return err == nil, err
}

func (s *Service) ActivateLegacyTargets(ctx context.Context, owner string) error {
	targets, err := list[Target](ctx, s.Store, owner, "target")
	if err != nil {
		return err
	}
	for _, t := range targets {
		if !strings.HasPrefix(t.ID, "legacy-") || t.MigrationNote != "" || boolean(t.Config, "search_only", false) {
			continue
		}
		if t.Enabled {
			continue
		}
		t.Enabled = true
		if _, err = s.SaveTarget(ctx, owner, t); err != nil {
			return err
		}
	}
	return nil
}
