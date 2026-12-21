package scheduler_test

import (
	"context"
	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/server/internal/audit"
	"github.com/ai-employee-platform/server/internal/job"
	"github.com/ai-employee-platform/server/internal/scheduler"
	"testing"
)

func TestManualRecoveryNeverResubmitsPrompt(t *testing.T) {
	ctx := context.Background()
	store := job.NewMemoryStore()
	jobs := job.NewService(store, audit.NewMemory(), nil)
	p := &fakePusher{}
	s := scheduler.New(jobs, nil, nil, nil, p)
	if err := store.Save(ctx, &job.Job{ID: "job", Status: job.StatusUnknown, WorkstationID: "ws", EmployeeID: "e", Prompt: "never resend"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecoverJob(ctx, "job", "actor"); err != nil {
		t.Fatal(err)
	}
	if len(p.cmds) != 1 || p.cmds[0].Type != aiev1.CommandType_COMMAND_TYPE_UPDATE_WORKSTATION || p.cmds[0].PayloadJson != `{"op":"recover_job"}` || p.cmds[0].WorkstationId != "ws" || p.cmds[0].JobId != "job" {
		t.Fatal(p.cmds)
	}
	if _, err := jobs.Cancel(ctx, "job", "actor", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.RecoverJob(ctx, "job", "actor"); err == nil || len(p.cmds) != 1 {
		t.Fatal("cancelled job was probed")
	}
}
