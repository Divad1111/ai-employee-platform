package collector

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// Queue and progress overwrite a stable per-subscription status. Only
// failures and changes get a history entry. Full details live in event.
func runRecords(owner string, run Run) []Record {
	run.Samples = nil
	events := run.Events
	run.Events = nil
	rows := []Record{record(owner, "run_status", run.TargetID, run)}
	if run.Status == "failed" || run.Status == "success" && run.Changes > 0 {
		if run.Status == "success" {
			for _, event := range events {
				run.EventIDs = append(run.EventIDs, event.ID)
			}
		}
		rows = append(rows, record(owner, "run", run.ID, run))
	}
	return rows
}

func changed(a, b map[string]any) []string {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	out := []string{}
	for k := range keys {
		if digest(a[k]) != digest(b[k]) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
func comparableFields(item Item) map[string]any {
	fields := map[string]any{}
	if item.ID == "" {
		return fields
	}
	for k, v := range item.Fields {
		if item.Source == "jira" {
			// Legacy reconciliation does not treat viewer/watch/vote metadata as
			// work-item edits. Keep real business and custom fields comparable.
			if k == "lastViewed" || k == "watches" || k == "votes" {
				continue
			}
			v = jiraComparableValue(v)
		}
		fields[k] = v
	}
	fields["status"], fields["title"], fields["assignee"], fields["due_date"] = item.Status, item.Title, item.Assignees, item.DueDate
	return fields
}
func eventValue(e Event, field string) string {
	switch field {
	case "source":
		return e.Item.Source
	case "event_kind":
		return e.Kind
	case "title":
		return e.Item.Title
	case "status":
		return e.Item.Status
	case "assignee":
		return strings.Join(e.Item.Assignees, ",")
	case "due_date":
		return e.Item.DueDate
	}
	return cellText(e.Item.Fields[field])
}
func matchCondition(c Condition, e Event, p Profile, now time.Time) bool {
	v := eventValue(e, c.Field)
	switch c.Operator {
	case "equals":
		return strings.EqualFold(v, c.Value)
	case "not_equals":
		return !strings.EqualFold(v, c.Value)
	case "contains":
		return strings.Contains(strings.ToLower(v), strings.ToLower(c.Value))
	case "changed":
		return contains(e.ChangedFields, c.Field)
	case "in":
		return matchesAny([]string{v}, stringsOf(c.Value))
	case "is_me":
		names := append([]string{p.DisplayName, p.FeishuName, p.FeishuOpenID, p.JiraAccount, p.MeegoUserKey}, p.Aliases...)
		if c.Field == "assignee" && e.Item.Source == "jira" && e.LeftScope && matchesAny(jiraAssigneeNames(object(e.Before["assignee"])), names) {
			return true
		}
		return matchesAny(stringsOf(v), names)
	case "exists":
		return v != ""
	case "due_within":
		n, err := strconv.Atoi(c.Value)
		if err != nil || n < 0 {
			return false
		}
		d, err := time.Parse("2006-01-02", v)
		loc, errLoc := time.LoadLocation(p.Timezone)
		if errLoc != nil {
			loc = time.UTC
		}
		return err == nil && !e.Item.Done && d.Format("2006-01-02") <= now.In(loc).AddDate(0, 0, n).Format("2006-01-02")
	}
	return false
}
func Evaluate(rules []Rule, e Event, p Profile, now time.Time) (string, string, string, int) {
	rules = append([]Rule(nil), rules...)
	sort.SliceStable(rules, func(i, j int) bool {
		if rules[i].Priority == rules[j].Priority {
			return rules[i].ID < rules[j].ID
		}
		return rules[i].Priority < rules[j].Priority
	})
	for _, r := range rules {
		if !r.Enabled || r.Source != "" && r.Source != e.Item.Source || r.TargetID != "" && r.TargetID != e.Item.TargetID {
			continue
		}
		if len(r.LegacyWhen) > 0 && !legacyRuleMatches(r, e, p) {
			continue
		}
		matches := 0
		for _, c := range r.Conditions {
			if matchCondition(c, e, p, now) {
				matches++
			}
		}
		if len(r.Conditions) == 0 || r.Match == "any" && matches > 0 || r.Match != "any" && matches == len(r.Conditions) {
			return r.Action, r.ID, "命中规则：" + r.Name, r.AggregateMinutes
		}
	}
	return "record", "", "未命中通知规则，仅记录", 0
}

func nextRun(t Target, now time.Time) time.Time {
	if t.Cron != "" {
		if schedule, err := cron.ParseStandard("CRON_TZ=" + t.Timezone + " " + t.Cron); err == nil {
			return schedule.Next(now)
		}
	}
	return now.Add(time.Duration(max(1, t.IntervalMinutes)) * time.Minute)
}

func (s *Service) RequestScan(ctx context.Context, owner, id string) (Run, error) {
	if err := s.active(ctx, owner); err != nil {
		return Run{}, err
	}
	unlock, err := s.lock(ctx, "scan:"+owner+":"+id, 6*time.Minute)
	if err != nil {
		return Run{}, err
	}
	defer unlock()
	target, err := load[Target](ctx, s.Store, owner, "target", id)
	if err != nil {
		return Run{}, err
	}
	if target.Source == "jira" {
		return Run{}, ErrJiraPolling
	}
	if boolean(target.Config, "search_only", false) {
		return Run{}, errors.New("此目录仅用于内容搜索；如需扫描，请先改为变更监控")
	}
	if s.public(target) {
		src, e := s.ensureSource(ctx, target)
		if e != nil {
			return Run{}, e
		}
		if !src.Enabled || !target.Enabled {
			return Run{}, errors.New("请先启用公共源及订阅")
		}
		if _, e = s.appGrant(ctx, target); e != nil {
			return Run{}, e
		}
	}
	if run, e := load[Run](ctx, s.Store, owner, "request", id); e == nil {
		return run, nil
	} else if !errors.Is(e, ErrNotFound) {
		return Run{}, e
	}
	run := Run{ID: randomID(), TargetID: id, TargetName: target.Name, Source: target.Source, Status: "queued", StartedAt: time.Now().UTC(), ConfigVersion: target.Version, Events: []Event{}, Samples: []Item{}}
	return run, s.Store.Commit(ctx, append(runRecords(owner, run), record(owner, "request", id, run)))
}

func (s *Service) Scan(ctx context.Context, owner, id string, preview bool, draft *Target) (Run, error) {
	if err := s.active(ctx, owner); err != nil {
		return Run{}, err
	}
	var target Target
	var err error
	if draft != nil && preview {
		target = *draft
		target.OwnerID = owner
		if target.ID == "" {
			target.ID = "preview"
		}
		if err = validateTarget(target); err != nil {
			return Run{}, err
		}
	} else {
		target, err = load[Target](ctx, s.Store, owner, "target", id)
		if err != nil {
			return Run{}, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	unlock, err := s.lock(ctx, "scan:"+owner+":"+target.ID, 6*time.Minute)
	if err != nil {
		return Run{}, err
	}
	defer unlock()
	if !preview {
		target, err = load[Target](ctx, s.Store, owner, "target", id)
		if err != nil {
			return Run{}, err
		}
	}
	if target.Source == "jira" {
		return Run{}, ErrJiraPolling
	}
	now := time.Now().UTC()
	run := Run{ID: randomID(), TargetID: target.ID, TargetName: target.Name, Source: target.Source, Preview: preview, Status: "running", StartedAt: now, ConfigVersion: target.Version, Events: []Event{}, Samples: []Item{}}
	var previous *ScanRetry
	pass, _ := ctx.Value(passKey{}).(*SourceRun)
	if pass != nil {
		previous = pass.previous
	}
	manual := false
	if !preview {
		if requested, e := load[Run](ctx, s.Store, owner, "request", target.ID); e == nil {
			manual = true
			ctx = context.WithValue(ctx, batchKey{}, (*readBatch)(nil))
			run.ID = requested.ID
			defer s.Store.Delete(context.Background(), owner, "request", target.ID)
		} else if !errors.Is(e, ErrNotFound) {
			return run, e
		}
		if !s.public(target) {
			state, e := load[ScanRetry](ctx, s.Store, owner, "scan_retry", target.ID)
			if e != nil && !errors.Is(e, ErrNotFound) {
				return run, e
			}
			if state.Failures > 0 {
				previous = &state
				if !manual && now.Before(state.Next) {
					// A push hint or a second scheduler may have seen an old due time.
					if e = s.Store.Commit(ctx, []Record{record(owner, "schedule", target.ID, state.Next)}); e != nil {
						return run, e
					}
					return Run{}, ErrScanCoolingDown
				}
			}
		}
		if err = s.Store.Commit(ctx, runRecords(owner, run)); err != nil {
			return run, err
		}
	}
	finishError := func(cause error) (Run, error) {
		run.Status, run.Error, run.FinishedAt = "failed", cause.Error(), time.Now().UTC()
		if !preview {
			run.Retry = nextFailure(previous, target, run.FinishedAt, cause)
			run.NextAt = run.Retry.Next
			failed := append(runRecords(owner, run), record(owner, "schedule", target.ID, run.NextAt))
			if !s.public(target) {
				failed = append(failed, record(owner, "scan_retry", target.ID, run.Retry))
			}
			if e := s.Store.Commit(context.Background(), failed); e != nil {
				return run, errors.Join(cause, e)
			}
		}
		return run, cause
	}
	p, err := s.Profile(ctx, owner)
	if err != nil {
		return finishError(err)
	}
	old, err := s.readSnapshot(ctx, owner, target.ID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return finishError(err)
	}
	baseline := errors.Is(err, ErrNotFound)
	rules, err := list[Rule](ctx, s.Store, owner, "rule")
	if err != nil {
		return finishError(err)
	}
	if !preview && s.public(target) {
		src, e := s.ensureSource(ctx, target)
		if e != nil {
			return finishError(e)
		}
		if !src.Enabled {
			return finishError(errors.New("公共源已停用"))
		}
		if pass != nil && (pass.SourceID != src.ID || !target.Enabled) {
			return finishError(errors.New("订阅已变更"))
		}
		target.IntervalMinutes, target.Cron, target.Timezone = src.IntervalMinutes, src.Cron, src.Timezone
		ctx, run.ReadIdentity, err = s.publicContext(ctx, target, p)
		if err != nil {
			return finishError(err)
		}
		p = readProfile(ctx, p)
	} else if target.Source != "meego" {
		ctx, run.ReadIdentity, err = s.targetReadContext(ctx, target)
		if err != nil {
			return finishError(err)
		}
		p = readProfile(ctx, p)
	}
	if (old.Shared != nil && readKind(ctx) != "app") || (len(old.Items) > 0 && old.Items[0].ReadIdentity != run.ReadIdentity) {
		old = Snapshot{}
		baseline = true
	}
	fetched, shared, err := s.collect(ctx, target, p, old, preview, manual, now)
	if err != nil {
		return finishError(err)
	}
	before := map[string]Item{}
	for _, item := range old.Items {
		before[item.ID] = item
	}
	after := map[string]Item{}
	if fetched.Incremental {
		for k, v := range before {
			if target.Source == "feishu_im" && v.UpdatedAt.Before(now.AddDate(0, 0, -max(1, integer(target.Config, "retention_days", 90)))) {
				continue
			}
			after[k] = v
		}
	}
	for _, item := range fetched.Items {
		item.ReadIdentity = run.ReadIdentity
		after[item.ID] = item
	}
	records := []Record{}
	deliveries := map[string]*Delivery{}
	// Serializes batch merge with other target scans and delivery claims.
	if !preview {
		outboxUnlock, e := s.waitOutboxLock(ctx, owner)
		if e != nil {
			return finishError(e)
		}
		defer outboxUnlock()
	}
	queue := func(e Event, minutes int) error {
		if preview || e.Action == "record" || !p.NotifyEnabled {
			return nil
		}
		key, next := e.ID, now
		if e.Action == "batched" {
			window := int64(max(1, minutes) * 60)
			bucket := now.Unix() / window
			key = digest([]any{"batch", e.RuleID, window, bucket})
			next = time.Unix((bucket+1)*window, 0).UTC()
		}
		d := deliveries[key]
		if d == nil {
			if e.Action == "batched" {
				existing, err := load[Delivery](ctx, s.Store, owner, "delivery", key)
				if err == nil && existing.Status == "pending" && existing.NextAt.After(now) {
					d = &existing
				} else if err != nil && !errors.Is(err, ErrNotFound) {
					return err
				}
			}
			if d == nil {
				d = &Delivery{Linked: true, ID: key, Status: "pending", NextAt: next, Events: []Event{}}
			}
			deliveries[key] = d
		}
		d.Events = append(d.Events, e)
		return nil
	}
	for id, item := range after {
		previous, exists := before[id]
		fields := shared.fields(old, previous, item)
		if exists && len(fields) == 0 {
			continue
		}
		kind := "updated"
		if !exists {
			kind = "created"
		}
		e := Event{ID: randomID(), Item: item, Kind: kind, ChangedFields: fields, Before: previous.Fields, At: now}
		enrichEventChanges(&e, previous, old.ScannedAt)
		action, ruleID, reason, minutes := Evaluate(rules, e, p, now)
		if baseline && !target.NotifyBaseline {
			if shared != nil && s.public(target) {
				continue
			}
			action, reason = "record", "首次扫描建立基线"
		}
		e.Action, e.RuleID, e.Reason = action, ruleID, reason
		run.Events = append(run.Events, e)
		records = append(records, record(owner, "event", e.ID, e))
		if err := queue(e, minutes); err != nil {
			return finishError(err)
		}
	}
	if !fetched.Incremental {
		for id, item := range before {
			if _, ok := after[id]; !ok {
				e := Event{ID: randomID(), Item: item, Kind: "removed", ChangedFields: []string{"removed"}, At: now, Before: item.Fields}
				enrichEventChanges(&e, item, old.ScannedAt)
				var minutes int
				e.Action, e.RuleID, e.Reason, minutes = Evaluate(rules, e, p, now)
				run.Events = append(run.Events, e)
				records = append(records, record(owner, "event", e.ID, e))
				if err := queue(e, minutes); err != nil {
					return finishError(err)
				}
			}
		}
	}
	items := make([]Item, 0, len(after))
	for _, item := range after {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	run.Count, run.Changes, run.Status = len(items), len(run.Events), "success"
	run.FinishedAt, run.NextAt = time.Now().UTC(), nextRun(target, now)
	run.Samples = items[:min(10, len(items))]
	if preview {
		return run, nil
	}
	snap := Snapshot{Items: items, ScannedAt: now, Version: target.Version}
	run.CollectionMode = "independent"
	if shared != nil {
		if err = s.checkSubscription(ctx, target, shared.ref.Grant); err != nil {
			return finishError(err)
		}
		snap.Items = nil
		snap.Shared = &shared.ref
		snap.ScannedAt = shared.head.ScannedAt
		run.SourceScannedAt = &snap.ScannedAt
		run.NextAt = nextRun(target, snap.ScannedAt)
		run.CollectionMode = "source"
		if shared.reused {
			run.CollectionMode = "reused"
		}
	}
	if s.PublicSources {
		for _, e := range run.Events {
			if e.RuleID != "" {
				records = append(records, record(owner, "match", e.ID, map[string]any{"event_id": e.ID, "rule_id": e.RuleID, "target_id": target.ID, "read_identity": run.ReadIdentity, "at": e.At, "action": e.Action}))
			}
		}
	}
	if previous != nil && !s.public(target) {
		records = append(records, record(owner, "scan_retry", target.ID, ScanRetry{}))
	}
	// Commit the subscriber cursor, events, delivery outbox and schedule together.
	records = append(records, runRecords(owner, run)...)
	records = append(records, record(owner, "snapshot", target.ID, snap), record(owner, "schedule", target.ID, run.NextAt))
	for _, d := range deliveries {
		records = append(records, deliveryRecord(owner, *d))
	}
	if err = s.Store.Commit(ctx, records); err != nil {
		return finishError(err)
	}
	return run, nil
}

func (s *Service) Run(ctx context.Context) {
	if s.PublicSources {
		_ = s.SyncPublicSources(ctx)
	}
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	sem := make(chan struct{}, 4)
	lastPrune := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if time.Since(lastPrune) > 24*time.Hour {
				if s.Store.Prune(ctx, time.Now().UTC()) == nil {
					lastPrune = time.Now()
				}
			}
			rows, err := s.Store.List(ctx, "*", "target")
			if err != nil {
				continue
			}
			requests, err := s.Store.List(ctx, "*", "request")
			if err != nil {
				continue
			}
			requested := make(map[[2]string]bool, len(requests))
			for _, row := range requests {
				requested[[2]string{row.Owner, row.ID}] = true
			}
			active := map[string]bool{}
			batchCtx := withReadBatch(ctx)
			groups := map[string]*sourceGroup{}
			for _, row := range rows {
				var t Target
				if json.Unmarshal(row.Body, &t) != nil || t.Source == "jira" || boolean(t.Config, "search_only", false) {
					continue
				}
				manual := requested[[2]string{t.OwnerID, t.ID}]
				if !manual && !t.Enabled {
					continue
				}
				if _, known := active[t.OwnerID]; !known {
					active[t.OwnerID] = s.active(ctx, t.OwnerID) == nil
				}
				if !active[t.OwnerID] {
					continue
				}
				if s.public(t) {
					spec, e := s.spec(ctx, t)
					if e != nil {
						continue
					}
					group := groups[spec.ID]
					if group == nil {
						src, e := s.ensureSource(ctx, t)
						if e != nil {
							continue
						}
						group = &sourceGroup{src: src}
						groups[src.ID] = group
					}
					group.members = append(group.members, t)
					group.manual = group.manual || manual
					continue
				}
				if !manual {
					next, e := load[time.Time](ctx, s.Store, t.OwnerID, "schedule", t.ID)
					if e != nil && !errors.Is(e, ErrNotFound) || e == nil && time.Now().Before(next) {
						continue
					}
				}
				select {
				case sem <- struct{}{}:
					go func(t Target) { defer func() { <-sem }(); _, _ = s.Scan(batchCtx, t.OwnerID, t.ID, false, nil) }(t)
				case <-ctx.Done():
					return
				}
			}
			for _, g := range groups {
				select {
				case sem <- struct{}{}:
					go func(group *sourceGroup) { defer func() { <-sem }(); s.scanGroup(batchCtx, group) }(g)
				case <-ctx.Done():
					return
				}
			}
			s.Deliver(ctx)
		}
	}
}

// Parallel scans for one owner serialize their short outbox transaction instead
// of reporting a failed scan after a successful upstream read.
func (s *Service) waitOutboxLock(ctx context.Context, owner string) (func(), error) {
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		unlock, err := s.lock(waitCtx, "outbox:"+owner, 2*time.Minute)
		if !errors.Is(err, ErrBusy) {
			return unlock, err
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			return nil, waitCtx.Err()
		case <-timer.C:
		}
	}
}

// New deliveries keep event references only. Legacy pending rows may
// still contain a payload and are readable until sent or cancelled.
func deliveryRecord(owner string, d Delivery) Record {
	if d.Linked || d.Status == "sent" || d.Status == "cancelled" {
		refs := make([]map[string]any, 0, len(d.Events))
		for _, e := range d.Events {
			refs = append(refs, map[string]any{"id": e.ID, "rule_id": e.RuleID, "item": map[string]any{"target_id": e.Item.TargetID, "read_identity": e.Item.ReadIdentity}})
		}
		return record(owner, "delivery", d.ID, map[string]any{"id": d.ID, "linked": true, "events": refs, "status": d.Status, "attempts": d.Attempts, "next_at": d.NextAt, "error": d.Error})
	}
	return record(owner, "delivery", d.ID, d)
}
func (s *Service) deliveryEvents(ctx context.Context, owner string, d Delivery) ([]Event, error) {
	if !d.Linked {
		return d.Events, nil
	}
	events := make([]Event, 0, len(d.Events))
	for _, ref := range d.Events {
		e, err := load[Event](ctx, s.Store, owner, "event", ref.ID)
		if err != nil {
			return nil, err
		}
		if e.ID != ref.ID || e.Item.TargetID != ref.Item.TargetID {
			return nil, ErrNotFound
		}
		events = append(events, e)
	}
	return events, nil
}
func (s *Service) Deliver(ctx context.Context) {
	var rows []Record
	var err error
	if st, ok := s.Store.(*pgStore); ok {
		rows, err = st.query(ctx, "*", "delivery", false, true)
	} else {
		rows, err = s.Store.List(ctx, "*", "delivery")
	}
	if err != nil {
		return
	}
	for _, row := range rows {
		var d Delivery
		if json.Unmarshal(row.Body, &d) != nil || d.Status == "sent" || d.Status == "cancelled" || d.Status == "failed" || time.Now().Before(d.NextAt) {
			continue
		}
		unlock, err := s.lock(ctx, "delivery:"+row.Owner+":"+d.ID, time.Minute)
		if err != nil {
			continue
		}
		func() {
			defer unlock()
			outboxUnlock, err := s.lock(ctx, "outbox:"+row.Owner, 2*time.Minute)
			if err != nil {
				return
			}
			defer outboxUnlock()
			current, err := load[Delivery](ctx, s.Store, row.Owner, "delivery", d.ID)
			if err != nil || current.Status == "sent" || current.Status == "cancelled" || current.Status == "failed" || time.Now().Before(current.NextAt) {
				return
			}
			d = current
			events, e := s.deliveryEvents(ctx, row.Owner, d)
			if e != nil {
				if errors.Is(e, ErrNotFound) {
					d.Status, d.Error = "cancelled", "变更详情已过期"
					_ = s.Store.Commit(ctx, []Record{deliveryRecord(row.Owner, d)})
				}
				return
			}
			d.Events = events
			for _, e := range d.Events {
				if e.Item.ReadIdentity == "app" && !s.appTargetReadable(ctx, row.Owner, e.Item.TargetID) {
					d.Status = "cancelled"
					d.Error = "App 读取授权已撤销"
					_ = s.Store.Commit(ctx, []Record{deliveryRecord(row.Owner, d)})
					return
				}
			}
			if s.active(ctx, row.Owner) != nil {
				return
			}
			p, err := s.Profile(ctx, row.Owner)
			if err != nil || !p.NotifyEnabled {
				return
			}
			c, err := s.credentials(ctx, p)
			if err != nil {
				return
			}
			var message notificationBody
			for _, e := range d.Events {
				if part := eventNotification(e, p); len(part) > 0 {
					if len(message) > 0 {
						message = append(message, plainLine(""))
					}
					message = append(message, part...)
				}
			}
			if len(message) == 0 {
				d.Status, d.Error = "cancelled", "已过滤无业务变化的通知"
				_ = s.Store.Commit(ctx, []Record{deliveryRecord(row.Owner, d)})
				return
			}
			_, err = s.sendNotification(ctx, row.Owner, p, c, message, d.ID)
			d.Attempts++
			if err != nil {
				d.Status, d.Error = "retry", err.Error()
				d.NextAt = time.Now().Add(time.Duration(min(60, 1<<min(d.Attempts, 6))) * time.Minute)
				if d.Attempts >= 8 {
					d.Status = "failed"
				}
			} else {
				d.Status, d.Error = "sent", ""
			}
			_ = s.Store.Commit(ctx, []Record{deliveryRecord(row.Owner, d)})
		}()
	}
}
