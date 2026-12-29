package daemon

import (
	"context"
	"encoding/json"
	"time"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/workstation/internal/acp"
	"github.com/ai-employee-platform/workstation/internal/providers/antigravity"
)

func (d *Daemon) cleanupAntigravity(r execution) {
	var committed bool
	if d.journal.QueryRow("SELECT result IS NOT NULL FROM runs WHERE job=?", r.Job).Scan(&committed) == nil && committed {
		(antigravity.Execution{Key: r.AntigravityKey}).Cleanup()
	}
}
func (d *Daemon) monitorAntigravity(parent context.Context, r execution) {
	ctx, cancel := context.WithCancel(context.Background())
	d.jobCancelMu.Lock()
	d.jobCancels[r.Job] = cancel
	d.jobCancelMu.Unlock()
	if r.Stopped {
		cancel()
	}
	go func() {
		defer func() { cancel(); d.jobCancelMu.Lock(); delete(d.jobCancels, r.Job); d.jobCancelMu.Unlock() }()
		run := antigravity.Execution{Key: r.AntigravityKey, Detach: parent.Done()}
		d.recoveryEvent(r, "agent_disconnected", run.Health())
		output := &outputBatcher{daemon: d, jobID: r.Job, session: r.Session, employee: r.Employee}
		var last time.Time
		result, err := run.Wait(ctx, r.Workspace, func(qctx context.Context, q acp.Inquiry) (string, error) {
			for d.getActiveSession() == nil {
				select {
				case <-qctx.Done():
					return "", qctx.Err()
				case <-parent.Done():
					return "", parent.Err()
				case <-time.After(time.Second):
				}
			}
			return d.handleAgentInquiry(qctx, r.Job, r.Employee, q)
		}, func(e acp.Event) {
			if e.Type == "agent_activity" {
				output.AddActivity(string(e.Payload))
			}
			if e.Type == "agent_progress" && time.Since(last) > 10*time.Second {
				d.recoveryEvent(r, "native_progress", run.Health())
				last = time.Now()
			}
		})
		if parent.Err() != nil {
			return
		}
		fields := map[string]string{"session_id": r.Session, "provider": "antigravity", "agent": "antigravity", "usage_status": "UNAVAILABLE", "token_source": "unavailable", "reply": result.Reply}
		if result.Done {
			fields["recovered"] = "true"
			fields["completed_at"] = result.At.UTC().Format(time.RFC3339Nano)
		}
		if result.Usage != nil {
			addRunUsage(fields, r, "antigravity", *result.Usage)
		}
		typ := aiev1.EventType_EVENT_TYPE_JOB_SUCCESS
		name := "result.md"
		if err != nil {
			fields["error"] = err.Error()
			typ = aiev1.EventType_EVENT_TYPE_JOB_FAILED
			name = "result-partial.md"
		} else {
			fields["status"] = "success"
			fields["reply"] = d.ArtUpload.Deliver(ctx, r.Workspace, r.Job, result.Reply)
		}
		data, _ := json.Marshal(fields)
		_ = d.Outbox.Enqueue(d.newEvent(r.Job, r.Session, r.Employee, aiev1.EventType_EVENT_TYPE_SESSION_STOPPED, `{"status":"STOPPED"}`))
		if d.Outbox.Enqueue(d.newEvent(r.Job, r.Session, r.Employee, typ, string(data))) == nil {
			d.cleanupAntigravity(r)
		}
		if fields["reply"] != "" {
			d.stageJobArtifact(r.Job, name, "md", []byte(fields["reply"]))
		}
	}()
}
