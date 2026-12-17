package collector

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRetryPolicy(t *testing.T) {
	now := time.Now().UTC()
	target := Target{IntervalMinutes: 1}
	var r *ScanRetry
	for i, minutes := range []int{5, 15, 60, 120, 240, 480, 960, 1440, 1440} {
		r = nextFailure(r, target, now, errors.New("unavailable"))
		if r.Failures != i+1 || r.Open != (i >= 2) || r.Next.Sub(now) != time.Duration(minutes)*time.Minute {
			t.Fatal(i, r)
		}
	}
	for _, code := range []int{400, 401, 403, 429} {
		err := fmt.Errorf("upstream: %w", &upstreamError{code, "failed"})
		first := nextFailure(nil, target, now, err)
		second := nextFailure(first, target, now, err)
		if !first.Open || first.Next.Sub(now) != time.Hour || second.Next.Sub(now) != 2*time.Hour {
			t.Fatal(code, first, second)
		}
	}
	if nextFailure(nil, Target{IntervalMinutes: 120}, now, nil).Next.Sub(now) != 2*time.Hour {
		t.Fatal("accelerated low-frequency target")
	}
}

func TestPrivateScanBreaker(t *testing.T)         { testPrivateScanBreaker(t, NewMemoryStore()) }
func TestPrivateScanBreakerPostgres(t *testing.T) { withCollectorDB(t, testPrivateScanBreaker) }
func testPrivateScanBreaker(t *testing.T, store Store) {
	ctx := context.Background()
	var calls atomic.Int32
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			http.Error(w, "denied", 401)
			return
		}
		okJSON(w, map[string]any{"items": []any{}})
	})
	s.Store = store
	seedIdentity(t, s, "alice", time.Now().Add(time.Hour))
	target, err := s.SaveTarget(ctx, "alice", Target{Source: "feishu_im", Name: "chat", Enabled: true, IntervalMinutes: 1, Config: map[string]any{"chat_id": "chat", "identity": "user"}})
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.Scan(ctx, "alice", target.ID, false, nil)
	if err == nil || run.Retry == nil || !run.Retry.Open || run.NextAt.Sub(run.FinishedAt) != time.Hour {
		t.Fatal(err, run)
	}
	s.ObserveFeishuEvent(ctx, "chat", "hint")
	due, e := load[time.Time](ctx, store, "alice", "schedule", target.ID)
	if e != nil || !due.Equal(run.NextAt) {
		t.Fatal("hint changed cooldown", due, e)
	}
	restarted := NewService(store, s.Secrets)
	if _, err = restarted.Scan(ctx, "alice", target.ID, false, nil); !errors.Is(err, ErrScanCoolingDown) || calls.Load() != 1 {
		t.Fatal("unexpected probe", calls.Load(), err)
	}
	if _, err = s.RequestScan(ctx, "alice", target.ID); err != nil {
		t.Fatal(err)
	}
	run, err = s.Scan(ctx, "alice", target.ID, false, nil)
	if err != nil || run.Retry != nil || calls.Load() != 2 {
		t.Fatal("manual recovery", err, run)
	}
	retry, e := load[ScanRetry](ctx, store, "alice", "scan_retry", target.ID)
	if e != nil || retry.Failures != 0 {
		t.Fatal(e, retry)
	}
}

func TestSourceBreaker(t *testing.T)         { testSourceBreaker(t, NewMemoryStore()) }
func TestSourceBreakerPostgres(t *testing.T) { withCollectorDB(t, testSourceBreaker) }
func testSourceBreaker(t *testing.T, store Store) {
	ctx := context.Background()
	var calls atomic.Int32
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "tenant_access_token") {
			fmt.Fprint(w, `{"code":0,"tenant_access_token":"platform","expire":7200}`)
			return
		}
		if calls.Add(1) <= 3 {
			http.Error(w, `{"code":503}`, 503)
			return
		}
		okJSON(w, map[string]any{"content": "ok"})
	})
	s.Store = store
	s.PublicSources = true
	s.PlatformApp = func() (string, string, error) { return "app", "key", nil }
	spec := Target{Source: "wiki", URL: "https://feishu.cn/docx/example", IntervalMinutes: 1, Config: map[string]any{"identity": "auto"}}
	a, b := subscribe(t, s, "alice", spec), subscribe(t, s, "bob", spec)
	src, e := s.ensureSource(ctx, a)
	if e != nil {
		t.Fatal(e)
	}
	group := &sourceGroup{src: src, members: []Target{a, b}}
	for i := 1; i <= 3; i++ {
		s.scanGroup(ctx, group)
		state, err := load[SourceRun](ctx, store, "", "source_status", src.ID)
		if err != nil || state.Retry == nil || state.Retry.Failures != i || state.Retry.Open != (i == 3) || state.Status != "failed" {
			t.Fatal(err, state)
		}
		if err = s.wakeTarget(ctx, a); err != nil {
			t.Fatal(err)
		}
		if _, err = store.Get(ctx, "alice", "request", a.ID); !errors.Is(err, ErrNotFound) {
			t.Fatal("hint bypassed cooldown")
		}
		s.scanGroup(ctx, group)
		if int(calls.Load()) != i {
			t.Fatal("requests per source", calls.Load())
		}
		state.Next = time.Now().Add(-time.Second)
		if err = store.Commit(ctx, []Record{record("", "source_status", src.ID, state)}); err != nil {
			t.Fatal(err)
		}
	}
	s.scanGroup(ctx, group)
	state, err := load[SourceRun](ctx, store, "", "source_status", src.ID)
	if err != nil || state.Retry != nil || state.Status != "success" || calls.Load() != 4 {
		t.Fatal("probe did not recover", state, err, calls.Load())
	}
}

func TestJiraProfileAuthPreference(t *testing.T) {
	ctx := context.Background()
	s := testService(t, nil)
	for _, mode := range []string{"basic", "bearer", "pat"} {
		if err := s.UpdateProfile(ctx, "alice", ProfileInput{Profile: Profile{JiraAuth: mode}}); err != nil {
			t.Fatal(err)
		}
		p, err := s.Profile(ctx, "alice")
		if mode == "basic" {
			mode = "bearer"
		}
		if err != nil || p.JiraAuth != mode {
			t.Fatal(mode, p.JiraAuth, err)
		}
	}
}
