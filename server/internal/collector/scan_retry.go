package collector

import (
	"context"
	"errors"
	"net/http"
	"time"
)

var ErrScanCoolingDown = errors.New("采集处于退避或熔断期，等待下次重试")

// The private target or public source lease admits a single probe once Next
// expires. Hints can advance the ordinary schedule, never this cooldown.
type ScanRetry struct {
	Failures int           `json:"failures"`
	Open     bool          `json:"open"`
	Cooldown time.Duration `json:"cooldown_ns"`
	Next     time.Time     `json:"next_at"`
}

// Preserve the upstream HTTP status without retaining URLs, bodies or headers.
type upstreamError struct {
	status  int
	message string
}

func (e *upstreamError) Error() string { return e.message }

func nextFailure(last *ScanRetry, t Target, finished time.Time, cause error) *ScanRetry {
	r := &ScanRetry{Failures: 1}
	if last != nil {
		r.Failures += last.Failures
		r.Open = last.Open
	}
	var upstream *upstreamError
	if errors.As(cause, &upstream) {
		switch upstream.status {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
			r.Open = true
		}
	}
	delay := 5 * time.Minute
	if r.Failures == 2 {
		delay = 15 * time.Minute
	}
	if r.Failures >= 3 || r.Open {
		r.Open = true
		delay = time.Hour
		if last != nil && last.Open {
			// Double only for consecutive failed probes, including early trips.
			delay = min(24*time.Hour, max(time.Hour, last.Cooldown*2))
		}
	}
	r.Cooldown = delay
	r.Next = finished.Add(delay)
	if due := nextRun(t, finished); due.After(r.Next) {
		r.Next = due
	}
	return r
}

// A corrected target or an explicit grant may be tried again immediately.
// Shared sources keep their own cooldown when an individual subscriber changes.
func (s *Service) commitTargetChange(ctx context.Context, t Target, change Record) error {
	rows := []Record{change}
	if !s.public(t) {
		state, err := load[ScanRetry](ctx, s.Store, t.OwnerID, "scan_retry", t.ID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if state.Failures > 0 {
			rows = append(rows, record(t.OwnerID, "scan_retry", t.ID, ScanRetry{}), record(t.OwnerID, "schedule", t.ID, time.Now().UTC()))
		}
	}
	return s.Store.Commit(ctx, rows)
}
