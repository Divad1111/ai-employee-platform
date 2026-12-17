package collector

import (
	"context"
	"errors"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

const publicKind = "public_source"

var ErrSourceCreate = errors.New("登记新公共源需要 collector.source.create 权限")

type creationKey struct{}

func WithSourceCreation(ctx context.Context, allow bool) context.Context {
	return context.WithValue(ctx, creationKey{}, allow)
}

type PublicSource struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	Source          string         `json:"source"`
	URL             string         `json:"url"`
	Config          map[string]any `json:"config,omitempty"`
	Enabled         bool           `json:"enabled"`
	IntervalMinutes int            `json:"interval_minutes"`
	Cron            string         `json:"cron"`
	Timezone        string         `json:"timezone"`
	Version         int            `json:"version"`
}
type SourceView struct {
	PublicSource
	Subscribers   int        `json:"subscribers"`
	Subscriptions int        `json:"subscriptions"`
	Mine          string     `json:"mine,omitempty"`
	Status        string     `json:"status"`
	Last          *SourceRun `json:"last,omitempty"`
}
type SourceRun struct {
	Retry      *ScanRetry `json:"retry,omitempty"`
	previous   *ScanRetry
	fetchError error     // one failed upstream request per pass
	SourceID   string    `json:"source_id"`
	Started    time.Time `json:"started_at"`
	Finished   time.Time `json:"finished_at"`
	Next       time.Time `json:"next_at"`
	Status     string    `json:"status"`
	Count      int       `json:"count"`
	Changes    int       `json:"changes"`
}

func (s *Service) public(t Target) bool {
	return s.PublicSources && !(t.Source == "wiki" && boolean(t.Config, "search_only", false)) && (t.Source == "wiki" || t.Source == "sheet" || t.Source == "bitable")
}

// Exclude personal filters, identities, delivery settings and arbitrary
// imported metadata. Keep all fields that affect the upstream range or parser.
func publicSpec(t Target, p Profile) PublicSource {
	cfg := map[string]any{}
	keys := ""
	switch t.Source {
	case "wiki":
		keys += "recursive max_depth max_nodes include exclude include_sheets include_whiteboards obj_types"
	case "sheet":
		keys += "sheet_ids sheet_id range discover_wiki_siblings discover_sheets include exclude title_contains auto_header header_row skip_unmatched_sheets person_columns id_column duplicate_occurrence title_column_index title_column due_column status_column"
	case "bitable":
		keys += "table_id view_id filter person_field title_column due_column status_column"
	}
	for _, k := range strings.Fields(keys) {
		if v, ok := t.Config[k]; ok {
			cfg[k] = v
		}
	}
	site := strings.TrimSpace(t.URL)
	key := site
	if kind, token, err := sourceRef(site); err == nil {
		key = kind + "/" + token
		if t.Source == "sheet" && !boolean(cfg, "discover_sheets", false) && len(stringsOf(cfg["sheet_ids"])) == 0 && text(cfg, "sheet_id") == "" {
			if u, e := url.Parse(site); e == nil && u.Query().Get("sheet") != "" {
				cfg["sheet_id"] = u.Query().Get("sheet")
			}
		}
	}
	id := digest([]any{"public-v1", t.Source, key, cfg})
	return PublicSource{ID: id, Source: t.Source, Name: t.Name, URL: site, Config: cfg, Enabled: true, IntervalMinutes: max(1, t.IntervalMinutes), Cron: t.Cron, Timezone: valueOr(t.Timezone, "Asia/Shanghai"), Version: 1}
}

func (s *Service) spec(ctx context.Context, t Target) (PublicSource, error) {
	return publicSpec(t, Profile{}), nil
}

func (s *Service) ensureSource(ctx context.Context, t Target) (PublicSource, error) {
	src, e := s.spec(ctx, t)
	if e != nil {
		return src, e
	}
	existing, e := load[PublicSource](ctx, s.Store, "", publicKind, src.ID)
	if !errors.Is(e, ErrNotFound) {
		return existing, e
	}
	release, e := s.lock(ctx, "registry:"+src.ID, time.Minute)
	if e != nil {
		return src, e
	}
	defer release()
	return s.register(ctx, src, nil)
}
func (s *Service) register(ctx context.Context, src PublicSource, t *Target) (PublicSource, error) {
	existing, e := load[PublicSource](ctx, s.Store, "", publicKind, src.ID)
	var rows []Record
	if errors.Is(e, ErrNotFound) {
		if allow, ok := ctx.Value(creationKey{}).(bool); ok && !allow {
			return src, ErrSourceCreate
		}
		rows = append(rows, record("", publicKind, src.ID, src))
	} else if e != nil {
		return src, e
	} else {
		src = existing
	}
	if t != nil {
		t.SourceID = src.ID
		t.IntervalMinutes, t.Cron, t.Timezone = src.IntervalMinutes, src.Cron, src.Timezone
		rows = append(rows, record(t.OwnerID, "target", t.ID, t))
	}
	if len(rows) == 0 {
		return src, nil
	}
	return src, s.Store.Commit(ctx, rows)
}
func (s *Service) saveSubscription(ctx context.Context, t Target) (Target, error) {
	src, e := s.spec(ctx, t)
	if e != nil {
		return t, e
	}
	release, e := s.lock(ctx, "registry:"+src.ID, time.Minute)
	if e != nil {
		return t, e
	}
	defer release()
	targets, e := list[Target](ctx, s.Store, t.OwnerID, "target")
	if e != nil {
		return t, e
	}
	for _, v := range targets {
		if v.ID == t.ID || !s.public(v) || v.Source != t.Source {
			continue
		}
		other, e := s.spec(ctx, v)
		if e != nil {
			return t, e
		}
		if other.ID == src.ID {
			return t, errors.New("此公共源已有订阅，请编辑原订阅")
		}
	}
	_, e = s.register(ctx, src, &t)
	return t, e
}

// Existing targets are the subscription records. Never rewrite their IDs,
// grants, rules or schedules during registration.
func (s *Service) SyncPublicSources(ctx context.Context) error {
	targets, e := list[Target](ctx, s.Store, "*", "target")
	if e != nil {
		return e
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].Enabled != targets[j].Enabled {
			return targets[i].Enabled
		}
		if targets[i].IntervalMinutes != targets[j].IntervalMinutes {
			return targets[i].IntervalMinutes < targets[j].IntervalMinutes
		}
		return targets[i].ID < targets[j].ID
	})
	seen := map[string]bool{}
	for _, t := range targets {
		if !s.public(t) {
			continue
		}
		spec, e := s.spec(ctx, t)
		if e != nil {
			return e
		}
		if seen[spec.ID] {
			continue
		}
		if _, e = s.ensureSource(ctx, t); e != nil {
			return e
		}
		seen[spec.ID] = true
	}
	return nil
}

func (s *Service) Sources(ctx context.Context, owner string, all bool) ([]SourceView, error) {
	sources, e := list[PublicSource](ctx, s.Store, "", publicKind)
	if e != nil {
		return nil, e
	}
	targets, e := list[Target](ctx, s.Store, "*", "target")
	if e != nil {
		return nil, e
	}
	views := map[string]*SourceView{}
	unique := map[string]map[string]bool{}
	for _, src := range sources {
		if src.Source == "jira" {
			continue
		}
		views[src.ID] = &SourceView{PublicSource: src}
		unique[src.ID] = map[string]bool{}
	}
	for _, t := range targets {
		if !s.public(t) {
			continue
		}
		spec, e := s.spec(ctx, t)
		if e != nil {
			return nil, e
		}
		v := views[spec.ID]
		if v == nil {
			continue
		}
		v.Subscriptions++
		if t.OwnerID == owner {
			v.Mine = t.ID
			if !all {
				v.URL = t.URL
			}
		}
		if t.Enabled {
			unique[v.ID][t.OwnerID] = true
		}
	}
	appReady := false
	if s.PlatformApp != nil {
		app, secret, err := s.PlatformApp()
		appReady = err == nil && app != "" && secret != ""
	}
	out := []SourceView{}
	for _, v := range views {
		if !all && v.Mine == "" {
			continue
		}
		v.Subscribers = len(unique[v.ID])
		last, e := load[SourceRun](ctx, s.Store, "", "source_status", v.ID)
		if e == nil {
			v.Last = &last
		} else if !errors.Is(e, ErrNotFound) {
			return nil, e
		}
		switch {
		case !v.Enabled:
			v.Status = "已停用"
		case v.Subscribers == 0:
			v.Status = "无订阅，已暂停"
		case !appReady:
			v.Status = "待配置统一应用"
		case v.Last == nil:
			v.Status = "等待采集"
		case last.Status == "blocked":
			v.Status = "待授权"
		case last.Status == "failed" && last.Retry != nil && last.Retry.Open:
			v.Status = "已熔断"
		case last.Status == "failed" && last.Retry != nil:
			v.Status = "退避中"
		case last.Status == "failed":
			v.Status = "采集失败"
		default:
			v.Status = "运行中"
		}
		if !all {
			v.Config = nil
			if v.Last != nil {
				v.Last.Count = 0
				v.Last.Changes = 0
			}
		}
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Service) ChangeSource(ctx context.Context, id string, in PublicSource, remove bool) error {
	unlock, e := s.lock(ctx, "registry:"+id, time.Minute)
	if e != nil {
		return e
	}
	defer unlock()
	src, e := load[PublicSource](ctx, s.Store, "", publicKind, id)
	if e != nil {
		return e
	}
	if remove {
		views, e := s.Sources(ctx, "", true)
		if e != nil {
			return e
		}
		for _, v := range views {
			if v.ID == id && v.Subscriptions > 0 {
				return errors.New("仍有关联订阅，无法删除")
			}
		}
		if e = s.Store.Delete(ctx, "", "source_status", id); e != nil && !errors.Is(e, ErrNotFound) {
			return e
		}
		return s.Store.Delete(ctx, "", publicKind, id)
	}
	if src.Version != in.Version {
		return errors.New("配置已更新，请刷新")
	}
	if in.IntervalMinutes < 1 || in.IntervalMinutes > 10080 || strings.TrimSpace(in.Name) == "" || len(in.Name) > 500 {
		return errors.New("请检查名称与间隔")
	}
	if in.Cron != "" {
		if _, e = cron.ParseStandard("CRON_TZ=" + src.Timezone + " " + in.Cron); e != nil {
			return errors.New("无效 Cron")
		}
	}
	src.Name, src.Enabled, src.IntervalMinutes, src.Cron = in.Name, in.Enabled, in.IntervalMinutes, in.Cron
	src.Version++
	return s.Store.Commit(ctx, []Record{record("", publicKind, id, src)})
}

func (s *Service) PublicStats(ctx context.Context) map[string]int64 {
	stats := map[string]int64{}
	if st, ok := s.Store.(*pgStore); ok {
		var bytes, users, changes int64
		err := st.db.QueryRowContext(ctx, `SELECT pg_total_relation_size('collector_records'),
        (SELECT count(distinct owner_id) FROM collector_records WHERE kind='target' AND body->>'enabled'='true' AND body->>'source' IN ('wiki','sheet','bitable') AND coalesce(body->'config'->>'search_only','false')!='true'),
        (SELECT coalesce(sum((body->>'changes')::int),0) FROM collector_records WHERE kind='source_run' AND updated_at>=date_trunc('day',now(),'Asia/Shanghai'))`).Scan(&bytes, &users, &changes)
		if err == nil {
			stats["bytes"] = bytes
			stats["users"] = users
			stats["changes"] = changes
		}
	}
	return stats
}
