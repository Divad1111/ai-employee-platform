package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/certca"
	"github.com/ai-employee-platform/server/internal/employee"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/reliability"
	"github.com/ai-employee-platform/server/internal/scheduler"
	"github.com/ai-employee-platform/server/internal/session"
	"github.com/ai-employee-platform/server/internal/workergrpc"
	"github.com/ai-employee-platform/server/internal/workstation"
)

func TestLiveIncompleteJobIsTerminalBlocked(t *testing.T) {
	ctx := context.Background()
	store := job.NewMemoryStore()
	jobs := job.NewService(store, audit.NewMemory(), nil)
	if err := store.Save(ctx, &job.Job{ID: "cron", Status: job.StatusRunning, Source: job.SourceCron}); err != nil {
		t.Fatal(err)
	}
	payload := map[string]string{"outcome": "BLOCKED", "reply": "6 merged", "evidence": "表格待回写"}
	j, err := jobs.Transition(ctx, "cron", jobFailureStatus(payload), "workstation", "ws", payload)
	if err != nil || j.Status != job.StatusBlocked || j.Recovered || !j.Terminal() || j.Result != payload["reply"] {
		t.Fatal(j, err)
	}
	for _, bad := range []map[string]string{
		{"reply": "6 merged", "error": "Codex 未确认完成任务：表格待回写"},
		{"outcome": "BLOCKED", "reply": "6 merged"},
		{"outcome": "BLOCKED", "evidence": "missing reply"},
		{"outcome": "BLOCKED", "reply": "6 merged", "evidence": "unverified", "recovered": "true"},
	} {
		if jobFailureStatus(bad) != job.StatusFailed {
			t.Fatal(bad)
		}
	}
	payload["timeout_kind"] = "total"
	if jobFailureStatus(payload) != job.StatusTimeout {
		t.Fatal("job timeout must take precedence")
	}
}

func TestJobTimeoutWhileWaitingOrDisconnected(t *testing.T) {
	ctx := context.Background()
	store := job.NewMemoryStore()
	jobs := job.NewService(store, audit.NewMemory(), nil)
	for _, state := range []string{job.StatusRunning, job.StatusWaitingApproval, job.StatusUnknown, job.StatusBlocked} {
		if err := store.Save(ctx, &job.Job{ID: state, Status: state}); err != nil {
			t.Fatal(err)
		}
		payload := map[string]string{"timeout_kind": "total", "error": "达到最长执行时间"}
		j, err := jobs.Transition(ctx, state, jobFailureStatus(payload), "workstation", "", payload)
		if err != nil || j.Status != job.StatusTimeout || j.CompletedAt.IsZero() {
			t.Fatalf("%s: %+v, %v", state, j, err)
		}
	}
	if jobFailureStatus(map[string]string{"timeout_kind": "idle"}) != job.StatusTimeout ||
		jobFailureStatus(map[string]string{"error": "context deadline exceeded"}) != job.StatusFailed {
		t.Fatal("idle and provider timeouts must be distinguished")
	}
}

func TestProgressRecoversMissedStartBeforeTimeout(t *testing.T) {
	for _, kind := range []string{"agent_activity", "agent_delta"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			store := job.NewMemoryStore()
			jobs := job.NewService(store, audit.NewMemory(), nil)
			j := &job.Job{ID: "cron", EmployeeID: "emp", WorkstationID: "node", SessionID: "session", Status: job.StatusStarting}
			if err := store.Save(ctx, j); err != nil {
				t.Fatal(err)
			}
			progress := map[string]string{"kind": kind, "text": "working"}
			if recoverJobStart(ctx, jobs, j.ID, "node", "other", progress) != nil ||
				recoverJobStart(ctx, jobs, j.ID, "node", "session", map[string]string{"kind": "heartbeat"}) != nil {
				t.Fatal("unrelated event changed job status")
			}
			got := recoverJobStart(ctx, jobs, j.ID, "node", "session", progress)
			if got == nil || got.Status != job.StatusRunning {
				t.Fatalf("progress did not recover start: %+v", got)
			}
			if _, err := jobs.TransitionFrom(ctx, j.ID, job.StatusStarting, job.StatusFailed, "scheduler", "", nil); !errors.Is(err, job.ErrInvalidTransition) {
				t.Fatalf("stale timeout was not rejected: %v", err)
			}
			if _, err := jobs.Transition(ctx, j.ID, job.StatusSuccess, "workstation", "node", nil); err != nil {
				t.Fatal(err)
			}
			if recoverJobStart(ctx, jobs, j.ID, "node", "session", progress) != nil {
				t.Fatal("late progress reopened a completed task")
			}
		})
	}
}

func TestScheduledWorkspaceAuthorizesSessionStart(t *testing.T) {
	for _, tc := range []struct{ name, requested, expected string }{
		{"employee default", "", "default"},
		{"explicit workspace", "project", "project"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			aud := audit.NewMemory()
			employees := employee.NewService(employee.NewMemoryStore(), aud, nil)
			emp, err := employees.Create(ctx, employee.CreateInput{
				Name: "test", WorkstationID: "node", WorkspaceID: "default",
			}, "owner", "")
			if err != nil {
				t.Fatal(err)
			}
			jobs := job.NewService(job.NewMemoryStore(), aud, nil)
			j, _, err := jobs.Create(ctx, job.CreateInput{
				EmployeeID: emp.ID, WorkspaceID: tc.requested, Source: job.SourceCron, IdempotencyKey: "cron",
			}, "owner", "")
			if err != nil {
				t.Fatal(err)
			}
			ca, err := certca.NewDevAuthority()
			if err != nil {
				t.Fatal(err)
			}
			presence := reliability.NewPresence(5, 15)
			nodes := workstation.NewService(ca, presence, nil)
			nodes.EnsureRegistered(ctx, "node", "test")
			presence.Touch("node", "v", 0, 0, 0, 0, 0)
			worker := workergrpc.NewServer(workergrpc.Options{})
			sched := scheduler.New(jobs, employees, nodes, presence, worker)
			if _, err := sched.ScheduleJob(ctx, j.ID); err != nil {
				t.Fatal(err)
			}
			cmds := worker.Commands.UnackedAfter("node", 0)
			if len(cmds) != 1 {
				t.Fatalf("expected one start command, got %d", len(cmds))
			}
			var start struct {
				WorkspaceID string `json:"workspace_id"`
			}
			if err := json.Unmarshal([]byte(cmds[0].PayloadJson), &start); err != nil || start.WorkspaceID != tc.expected {
				t.Fatalf("dispatched workspace=%q err=%v", start.WorkspaceID, err)
			}
			sessions := session.NewService(session.NewMemoryStore(), aud, nil)
			validate := resourceEventValidator(jobs, sessions, employees)
			payload, _ := json.Marshal(start)
			ev := &aiev1.Event{Type: aiev1.EventType_EVENT_TYPE_SESSION_STARTED, JobId: j.ID,
				EmployeeId: emp.ID, SessionId: "session", PayloadJson: string(payload)}
			if err := validate("node", ev); err != nil {
				t.Fatalf("dispatched session rejected: %v", err)
			}
			ev.PayloadJson = `{"workspace_id":"foreign"}`
			if err := validate("node", ev); err == nil {
				t.Fatal("foreign workspace accepted")
			}
		})
	}
}
