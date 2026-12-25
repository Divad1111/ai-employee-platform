package runtime

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ai-employee-platform/workstation/internal/acp"
	"github.com/ai-employee-platform/workstation/internal/providers"
)

type progressAgent struct {
	*lifecycleAgent
	events chan acp.Event
	ask    acp.InquiryHandler
}

func (a *progressAgent) Events() <-chan acp.Event               { return a.events }
func (a *progressAgent) SetInquiryHandler(h acp.InquiryHandler) { a.ask = h }

func TestIncompleteJobKeepsReplyAndReleasesSession(t *testing.T) {
	m := NewManagers(nil, providers.NewRegistry())
	a := newLifecycleAgent()
	blocked := &acp.IncompleteError{Provider: "Codex", Evidence: "表格待核实"}
	a.finish <- blocked
	m.agentSess["s"] = a
	m.sessions["s"] = &Session{ID: "s", EmployeeID: "e", Status: SessReady}
	j, reply, err := m.RunJob(context.Background(), "j", "e", "s", "merge")
	if err != blocked || reply != "reply" || j.Status != JobBlocked || !m.SessionReady("s") {
		t.Fatal(j, reply, err)
	}
}

func TestJobProgressAndApprovalResetIdleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := WithJobTimeout(context.Background(), 0)
		defer stop()
		m := NewManagers(nil, providers.NewRegistry())
		a := &progressAgent{lifecycleAgent: newLifecycleAgent(), events: make(chan acp.Event, 1)}
		m.agentSess["s"] = a
		m.sessions["s"] = &Session{ID: "s", EmployeeID: "e", Status: SessReady}
		m.SetInquiryCallback(func(ctx context.Context, _, _ string, _ acp.Inquiry) (string, error) {
			time.Sleep(8 * time.Minute)
			return "ok", ctx.Err()
		})
		done := make(chan error, 1)
		go func() {
			_, _, err := m.RunJob(ctx, "j", "e", "s", "test")
			done <- err
		}()
		<-a.entered
		for _, kind := range []string{"assistant_delta", "agent_activity", "agent_progress"} {
			time.Sleep(29 * time.Minute)
			if ctx.Err() != nil {
				t.Fatalf("active job was interrupted before %s", kind)
			}
			a.events <- acp.Event{Type: kind, Payload: []byte("progress")}
			synctest.Wait()
		}
		time.Sleep(29 * time.Minute)
		if ctx.Err() != nil {
			t.Fatal("job should still be running before approval")
		}
		if _, err := a.ask(ctx, acp.Inquiry{}); err != nil {
			t.Fatal("idle timeout ran during approval", err)
		}
		time.Sleep(29 * time.Minute)
		if ctx.Err() != nil {
			t.Fatal("approval did not restart the idle timer")
		}
		a.events <- acp.Event{Type: "heartbeat"}
		synctest.Wait()
		time.Sleep(time.Minute)
		synctest.Wait()
		if timeout, ok := context.Cause(ctx).(*JobTimeout); !ok || timeout.Kind != "idle" {
			t.Fatalf("expected idle timeout, got %v", context.Cause(ctx))
		}
		if err := <-done; err != context.Cause(ctx) || m.jobs["j"].Status != JobTimedOut {
			t.Fatalf("unexpected result %v, job %+v", err, m.jobs["j"])
		}
		if m.sessions["s"].Status != SessStopped || m.SessionReady("s") {
			t.Fatal("timed out session was left available for reuse")
		}
	})
}

func TestTotalLimitAndManualStopDuringApproval(t *testing.T) {
	for _, manual := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, stop := WithJobTimeout(context.Background(), time.Hour)
			defer stop()
			p := ctx.Value(progressKey{}).(*progressTimer)
			time.Sleep(25 * time.Minute)
			p.progress()
			time.Sleep(25 * time.Minute)
			resume := p.pause()
			defer resume()
			if manual {
				stop()
				if context.Cause(ctx) != context.Canceled {
					t.Fatal(context.Cause(ctx))
				}
				return
			}
			time.Sleep(10 * time.Minute)
			synctest.Wait()
			if timeout, ok := context.Cause(ctx).(*JobTimeout); !ok || timeout.Kind != "total" {
				t.Fatalf("expected total limit, got %v", context.Cause(ctx))
			}
		})
	}
}
