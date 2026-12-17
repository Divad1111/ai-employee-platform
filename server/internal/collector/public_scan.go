package collector

import (
	"context"
	"errors"
	"time"
)

func (s *Service) publicContext(ctx context.Context, t Target, p Profile) (context.Context, string, error) {
	g, e := s.appGrant(ctx, t)
	if e != nil {
		return ctx, "", e
	}
	pass, _ := ctx.Value(passKey{}).(*SourceRun)
	if pass != nil && pass.fetchError != nil {
		return ctx, "", pass.fetchError
	}
	token, e := s.platformReadToken(ctx, g.AppID)
	if e != nil {
		if pass != nil {
			pass.fetchError = e
		}
		return ctx, "", e
	}
	return context.WithValue(ctx, readContextKey{}, &readIdentity{Owner: t.OwnerID, TargetID: t.ID, Kind: "app", Grant: g, Token: token}), "app", nil
}

// Project on both publication and hydration. The personal match identity is
// pinned at grant time, never taken from the subscriber's editable profile.
func (s *Service) project(t Target, g AppReadGrant, items []Item) []Item {
	if s.public(t) && len(stringsOf(t.Config["done_statuses"])) > 0 {
		for i := range items {
			item := &items[i]
			item.Done = isDone(item.Status, t.Config)
		}
	}
	if s.public(t) && t.Source == "sheet" {
		fields := stringsOf(t.Config["notify_fields"])
		for i := range items {
			if items[i].Sheet != nil {
				items[i].Sheet.NotifyFields = fields
			}
		}
	}
	if !s.public(t) || t.Source == "wiki" || !boolean(t.Config, "only_mine", true) {
		return items
	}
	p := g.Profile
	names := []string{p.DisplayName, p.JiraAccount}
	if t.Source == "bitable" {
		names = []string{p.FeishuOpenID, p.DisplayName, p.FeishuName}
	}
	if t.Source == "sheet" {
		names = append(names, p.FeishuName)
	}
	names = append(names, p.Aliases...)
	visible := make([]Item, 0, len(items))
	for _, item := range items {
		if matchesAny(item.Assignees, names) {
			visible = append(visible, item)
		}
	}
	return visible
}

type passKey struct{}
type sourceGroup struct {
	src     PublicSource
	members []Target
	manual  bool
}

// Every replica may discover the same due source. Claim the source first,
// then check the persisted schedule again under the lease.
func (s *Service) scanGroup(ctx context.Context, g *sourceGroup) {
	release, e := s.lock(ctx, "public-run:"+g.src.ID, 10*time.Minute)
	if e != nil {
		return
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, 9*time.Minute)
	defer cancel()
	src, e := load[PublicSource](ctx, s.Store, "", publicKind, g.src.ID)
	if e != nil || !src.Enabled {
		return
	}
	last, e := load[SourceRun](ctx, s.Store, "", "source_status", src.ID)
	if e != nil && !errors.Is(e, ErrNotFound) {
		return
	}
	schedule := Target{IntervalMinutes: src.IntervalMinutes, Cron: src.Cron, Timezone: src.Timezone}
	manual := false
	if g.manual {
		// Another replica may already have consumed the same queued request.
		for _, member := range g.members {
			if _, err := s.Store.Get(ctx, member.OwnerID, "request", member.ID); err == nil {
				manual = true
				break
			} else if !errors.Is(err, ErrNotFound) {
				return
			}
		}
	}
	if !manual && !last.Started.IsZero() {
		next := last.Next
		if last.Status == "success" {
			next = nextRun(schedule, last.Started)
		}
		if time.Now().Before(next) {
			return
		}
	}
	pass := &SourceRun{SourceID: src.ID, Started: time.Now().UTC(), Status: "blocked", previous: last.Retry}
	var failure error
	ctx = context.WithValue(ctx, passKey{}, pass)
	for _, t := range g.members {
		if ctx.Err() != nil {
			if ctx.Err() == context.DeadlineExceeded {
				pass.Status, failure = "failed", ctx.Err()
			}
			break
		}
		if _, e = s.appGrant(ctx, t); e != nil && !manual {
			continue
		}
		run, e := s.Scan(ctx, t.OwnerID, t.ID, false, nil)
		if e == nil {
			pass.Status = "success"
		} else if pass.Status != "success" && (run.Status == "failed" || pass.fetchError != nil) {
			pass.Status, failure = "failed", e
		}
	}
	pass.Finished = time.Now().UTC()
	pass.Next = nextRun(schedule, pass.Started)
	if pass.Status == "failed" {
		if pass.fetchError != nil {
			failure = pass.fetchError
		}
		pass.Retry = nextFailure(last.Retry, schedule, pass.Finished, failure)
		pass.Next = pass.Retry.Next
	} else if pass.Status == "blocked" {
		pass.Next = pass.Finished.Add(5 * time.Minute)
	}
	rows := []Record{record("", "source_status", src.ID, pass)}
	if pass.Status == "failed" || pass.Changes > 0 {
		rows = append(rows, record("", "source_run", randomID(), pass))
	}
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	_ = s.Store.Commit(saveCtx, rows)
}
