package collector

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
)

// The empty owner is reserved (active rejects it). Neither kind is exposed
// by Service.List. Each subscription advances independently, so paused or
// failed subscribers can still diff against their own last committed revision.
const (
	sourceHeadKind = "source_head"
	sourceDataKind = "source_data"
)

type snapshotRef struct {
	Scope    string `json:"scope"`
	Revision string `json:"revision"`
	Grant    string `json:"grant"`
}
type sourceHead struct {
	Revision  string              `json:"revision"`
	Previous  string              `json:"previous"`
	ScannedAt time.Time           `json:"scanned_at"`
	Changes   map[string][]string `json:"changes"`
}
type sharedResult struct {
	ref    snapshotRef
	head   sourceHead
	reused bool
}

// Only a pinned platform grant may share. In particular a user's own app
// credential also reports "app" but does not carry a platform grant.
func (s *Service) sourceScope(t Target, g AppReadGrant, p Profile) string {
	if s.public(t) && g.AppID != "" && g.Fingerprint == targetFingerprint(t) {
		return digest([]any{"common", s.FeishuURL, g.AppID, publicSpec(t, p).ID})
	}
	if text(t.Config, "identity") != "auto" || g.AppID == "" || g.Fingerprint != targetFingerprint(t) {
		return ""
	}
	switch t.Source {
	case "wiki":
		return digest([]any{"wiki-v1", s.FeishuURL, g.AppID, g.Fingerprint})
	case "sheet", "bitable":
		// Two personal filters are different visibility boundaries, even if
		// their upstream reads use the same application token.
		var filter any
		if boolean(t.Config, "only_mine", true) {
			filter = []any{g.Profile.UserID, g.Profile.DisplayName, g.Profile.FeishuName, g.Profile.FeishuOpenID, g.Profile.JiraAccount, g.Profile.Aliases}
		}
		return digest([]any{"table-v1", s.FeishuURL, g.AppID, g.Fingerprint, p.Timezone, filter})
	}
	return ""
}

func (s *Service) checkSubscription(ctx context.Context, t Target, grantHash string) error {
	if err := s.active(ctx, t.OwnerID); err != nil {
		return err
	}
	g, err := s.appGrant(ctx, t)
	if err != nil || digest(g) != grantHash {
		return errors.New("应用读取授权已撤销或发生变化")
	}
	return nil
}

func (s *Service) readSnapshot(ctx context.Context, owner, id string) (Snapshot, error) {
	snap, err := load[Snapshot](ctx, s.Store, owner, "snapshot", id)
	if err != nil || snap.Shared == nil {
		return snap, err
	}
	return s.resolveSnapshot(ctx, owner, id, snap)
}

func (s *Service) resolveSnapshot(ctx context.Context, owner, id string, snap Snapshot) (Snapshot, error) {
	ref := snap.Shared
	t, err := load[Target](ctx, s.Store, owner, "target", id)
	if err != nil {
		return Snapshot{}, err
	}
	if t.OwnerID != owner || t.ID != id || s.active(ctx, owner) != nil {
		return Snapshot{}, ErrNotFound
	}
	g, err := s.appGrant(ctx, t)
	if err != nil || digest(g) != ref.Grant {
		return Snapshot{}, ErrNotFound
	}
	p, err := s.Profile(ctx, owner)
	if err != nil {
		return Snapshot{}, err
	}
	if ref.Scope == "" || s.sourceScope(t, g, p) != ref.Scope {
		return Snapshot{}, ErrNotFound
	}
	items, err := s.revisionItems(ctx, ref.Scope, ref.Revision, id, snap.ScannedAt)
	if err != nil {
		return Snapshot{}, err
	}
	snap.Items = s.project(t, g, items)
	return snap, nil
}

func (s *Service) revisionItems(ctx context.Context, scope, revision, targetID string, at time.Time) ([]Item, error) {
	items, err := load[[]Item](ctx, s.Store, "", sourceDataKind, scope+":"+revision)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, errors.New("共享采集版本缺失，未推进订阅进度")
		}
		return nil, err
	}
	return localItems(items, targetID, at), nil
}

func localItems(items []Item, id string, at time.Time) []Item {
	for i := range items {
		// Embedded Wiki sheets encode their row IDs inside the document.
		// Restore the subscription prefix so switching from legacy snapshots
		// does not report a content change or expose a foreign target ID.
		item := &items[i]
		if kind := text(item.Fields, "obj_type"); item.Source == "wiki" && (kind == "sheet" || kind == "sheets") {
			var rows []struct {
				Fields json.RawMessage `json:"fields"`
				ID     string          `json:"id"`
			}
			if json.Unmarshal([]byte(item.Content), &rows) == nil {
				for j := range rows {
					rows[j].ID = id + ":" + strings.TrimPrefix(rows[j].ID, "source:")
				}
				if encoded, err := json.Marshal(rows); err == nil {
					item.Content = string(encoded)
					item.Fields["content"] = item.Content
				}
			}
		}
		items[i].ID = id + ":" + items[i].ID
		items[i].TargetID = id
		items[i].UpdatedAt = at
		items[i].ReadIdentity = "app"
	}
	return items
}

// Use the same store lease across workers and processes. Recheck the head
// after acquiring it: another worker may have published while we waited.
func (s *Service) lockSource(ctx context.Context, scope string) (func(), error) {
	for {
		release, err := s.lock(ctx, "source:"+scope, 5*time.Minute)
		if !errors.Is(err, ErrBusy) {
			return release, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (s *Service) collect(ctx context.Context, t Target, p Profile, old Snapshot, preview, manual bool, started time.Time) (fetchResult, *sharedResult, error) {
	v, _ := ctx.Value(readContextKey{}).(*readIdentity)
	scope := ""
	if !preview && v != nil && v.Kind == "app" && v.TargetID == t.ID && v.Owner == t.OwnerID {
		scope = s.sourceScope(t, v.Grant, p)
	}
	if scope == "" {
		f, err := s.fetch(ctx, t, p, old.ScannedAt)
		return f, nil, err
	}
	release, err := s.lockSource(ctx, scope)
	if err != nil {
		return fetchResult{}, nil, err
	}
	defer release()
	ref := snapshotRef{Scope: scope, Grant: digest(v.Grant)}
	if err = s.checkSubscription(ctx, t, ref.Grant); err != nil {
		return fetchResult{}, nil, err
	}
	head, err := load[sourceHead](ctx, s.Store, "", sourceHeadKind, scope)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return fetchResult{}, nil, err
	}
	// Scheduled consumers converge on the same interval. An explicit scan
	// forces a fresh read unless a concurrent read already satisfied it.
	fresh := head.ScannedAt.After(started)
	if pass, _ := ctx.Value(passKey{}).(*SourceRun); pass != nil {
		fresh = !head.ScannedAt.Before(pass.Started)
	}
	if ctx.Value(passKey{}) == nil && !manual && head.ScannedAt.After(old.ScannedAt) && time.Now().Before(nextRun(t, head.ScannedAt)) {
		fresh = true
	}
	if head.Revision != "" && fresh {
		ref.Revision = head.Revision
		items, err := s.revisionItems(ctx, scope, ref.Revision, t.ID, head.ScannedAt)
		return fetchResult{Items: s.project(t, v.Grant, items)}, &sharedResult{ref, head, true}, err
	}

	// Use a neutral target prefix even for nested sheet rows in Wiki content.
	neutral := t
	neutral.ID = "source"
	if s.public(t) {
		src := publicSpec(t, p)
		neutral.Config = src.Config
		neutral.Config["only_mine"] = false
		neutral.Config["identity"] = "auto"
		p.Timezone = t.Timezone
	}
	pass, _ := ctx.Value(passKey{}).(*SourceRun)
	if pass != nil && pass.fetchError != nil {
		return fetchResult{}, nil, pass.fetchError
	}
	f, err := s.fetch(ctx, neutral, p, time.Time{})
	if err != nil {
		if pass != nil {
			pass.fetchError = err
		}
		return fetchResult{}, nil, err
	}
	if err = s.checkSubscription(ctx, t, ref.Grant); err != nil {
		return fetchResult{}, nil, err
	}
	for i := range f.Items {
		item := &f.Items[i]
		item.ID = strings.TrimPrefix(item.ID, neutral.ID+":")
		item.TargetID = ""
		item.UpdatedAt = time.Time{}
		item.ReadIdentity = "app"
	}
	sort.Slice(f.Items, func(i, j int) bool { return f.Items[i].ID < f.Items[j].ID })
	ref.Revision = digest(f.Items)
	next := sourceHead{ScannedAt: time.Now().UTC(), Revision: ref.Revision, Previous: head.Revision}
	var records []Record
	if next.Revision != next.Previous {
		if head.Revision != "" {
			previous, err := load[[]Item](ctx, s.Store, "", sourceDataKind, scope+":"+head.Revision)
			if err != nil {
				return fetchResult{}, nil, err
			}
			next.Changes = sourceChanges(previous, f.Items)
		}
		records = append(records, record("", sourceDataKind, scope+":"+ref.Revision, f.Items))
	}
	records = append(records, record("", sourceHeadKind, scope, next))
	if err = s.Store.Commit(ctx, records); err != nil {
		return fetchResult{}, nil, err
	}
	if pass, _ := ctx.Value(passKey{}).(*SourceRun); pass != nil {
		pass.Count = len(f.Items)
		pass.Changes = len(next.Changes)
	}
	f.Items = s.project(t, v.Grant, localItems(f.Items, t.ID, next.ScannedAt))
	return f, &sharedResult{ref, next, false}, nil
}

// Compute the field diff once. A new or lagging subscriber falls back to
// its own baseline if it did not consume the immediately preceding revision.
func sourceChanges(previous, current []Item) map[string][]string {
	before := make(map[string]Item, len(previous))
	for _, item := range previous {
		before[item.ID] = item
	}
	changes := map[string][]string{}
	for _, item := range current {
		fields := changed(comparableFields(before[item.ID]), comparableFields(item))
		delete(before, item.ID)
		if len(fields) > 0 {
			changes[item.ID] = fields
		}
	}
	for id := range before {
		changes[id] = []string{"removed"}
	}
	return changes
}

func (r *sharedResult) fields(old Snapshot, previous, item Item) []string {
	if r != nil && old.Shared != nil && old.Shared.Scope == r.ref.Scope {
		if old.Shared.Revision == r.head.Revision {
			return nil
		}
		if old.Shared.Revision == r.head.Previous {
			return r.head.Changes[strings.TrimPrefix(item.ID, item.TargetID+":")]
		}
	}
	return changed(comparableFields(previous), comparableFields(item))
}

func (s *Service) snapshotRows(ctx context.Context, owner string, rows []Record) ([]Record, error) {
	out := make([]Record, 0, len(rows))
	for _, row := range rows {
		var snap Snapshot
		if err := json.Unmarshal(row.Body, &snap); err != nil {
			return nil, err
		}
		if snap.Shared != nil {
			resolved, err := s.resolveSnapshot(ctx, owner, row.ID, snap)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			resolved.Shared = nil
			row.Body, err = json.Marshal(resolved)
			if err != nil {
				return nil, err
			}
		}
		out = append(out, row)
	}
	return out, nil
}
