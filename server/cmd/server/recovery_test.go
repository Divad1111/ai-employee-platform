package main

import (
	"context"
	"testing"
	"time"

	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/ai-employee-platform/server/internal/job"
	"strings"
)

func TestRecoveryAppliesOnlyOnceAndPreservesCancellation(t *testing.T) {
	ctx := context.Background()
	store := job.NewMemoryStore()
	svc := job.NewService(store, audit.NewMemory(), nil)
	now := time.Now().Add(-time.Minute).UTC()
	for _, id := range []string{"blocked", "cancelled", "success"} {
		j := &job.Job{ID: id, Status: job.StatusRunning, StartedAt: now.Add(-time.Hour), WorkstationID: "ws"}
		if err := store.Save(ctx, j); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.MarkUnknown(ctx, id, "system", ""); err != nil {
			t.Fatal(err)
		}
		if id == "cancelled" {
			if _, err := svc.Cancel(ctx, id, "admin", ""); err != nil {
				t.Fatal(err)
			}
		}
		fields := map[string]string{"recovered": "true", "thread_id": "thread", "turn_id": "turn", "reply": "original", "outcome": "BLOCKED", "completed_at": now.Format(time.RFC3339Nano)}
		status := jobFailureStatus(fields)
		if status != job.StatusBlocked {
			t.Fatal(status)
		}
		if id == "success" {
			status = job.StatusSuccess
			delete(fields, "outcome")
		}
		got, err := svc.Transition(ctx, id, status, "workstation", "ws", fields)
		if id == "cancelled" {
			if err == nil {
				t.Fatal("cancelled job accepted result")
			}
			cur, _ := svc.Get(ctx, id)
			if cur.Result != "" || cur.Status != job.StatusCancelled {
				t.Fatal(cur)
			}
			continue
		}
		if err != nil || !got.Terminal() || !got.Recovered || !got.CompletedAt.Equal(now) || got.Result != "original" {
			t.Fatal(got, err)
		}
		if _, err := svc.Transition(ctx, id, job.StatusSuccess, "workstation", "ws", map[string]string{"reply": "duplicate"}); err == nil {
			t.Fatal("duplicate accepted")
		}
		cur, _ := svc.Get(ctx, id)
		events, _ := svc.ListEvents(ctx, id)
		if cur.Result != "original" || len(events) != 2 || events[0].Payload["to"] != job.StatusUnknown {
			t.Fatal(cur, events)
		}
	}
	card := feishu.TaskNotice{Status: job.StatusBlocked, Recovered: true, Summary: "draft only"}.Card().MustJSON()
	for _, word := range []string{"orange", "任务受阻", "已恢复执行结果", "draft only"} {
		if !strings.Contains(card, word) {
			t.Fatal(word, card)
		}
	}
}
