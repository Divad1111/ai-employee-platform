package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/gen/webhookpolicy"
	"github.com/ai-employee-platform/workstation/internal/providers/antigravity"
	"github.com/ai-employee-platform/workstation/internal/providers/codex"
	"github.com/ai-employee-platform/workstation/internal/tokenusage"
	"google.golang.org/protobuf/proto"
)

func (d *Daemon) recoveryEvent(r execution, kind, reason string) {
	b, _ := json.Marshal(map[string]string{"kind": kind, "reason": reason, "session_id": r.Session, "thread_id": r.Native.Thread, "turn_id": r.Native.Turn})
	_ = d.Outbox.Enqueue(d.newEvent(r.Job, r.Session, r.Employee, aiev1.EventType_EVENT_TYPE_JOB_PROGRESS, string(b)))
}

// Reconnect/manual probes only inspect existing executions. Never call START_JOB.
func (d *Daemon) reportExecutions(id string) {
	if d.journal == nil {
		return
	}
	records, err := d.journal.active()
	if err != nil {
		fmt.Printf("查询原任务失败: %v\n", err)
		return
	}
	for _, r := range records {
		if id != "" && r.Job != id {
			continue
		}
		if r.Stopped {
			continue
		}
		if ch, ok := d.probes.Load(r.Job); ok {
			select {
			case ch.(chan struct{}) <- struct{}{}:
			default:
			}
		}
		reason := "已找到本机执行记录，正在跟踪原任务"
		if r.AntigravityKey != "" {
			reason = (antigravity.Execution{Key: r.AntigravityKey}).Health()
		}
		d.recoveryEvent(r, "recovery_check", reason)
		if id != "" {
			return
		}
	}
	if id == "" {
		return
	}
	var b []byte
	if err := d.journal.QueryRow("SELECT result FROM runs WHERE job=? AND job NOT IN (SELECT job FROM stops)", id).Scan(&b); err == nil && len(b) > 0 {
		ev := new(aiev1.Event)
		if proto.Unmarshal(b, ev) == nil && ev.JobId == id {
			_ = d.Outbox.Enqueue(d.newEvent(id, ev.SessionId, ev.EmployeeId, ev.Type, ev.PayloadJson))
			return
		}
	}
	d.recoveryEvent(execution{Job: id}, "recovery_check", "本机没有可匹配的原执行记录，未重跑任务")
}

func addRecovered(m map[string]string, r execution, result *codex.NativeResult) {
	if result.Turn != "" {
		m["recovered"] = "true"
	}
	m["thread_id"] = r.Native.Thread
	m["turn_id"] = result.Turn
	if result.Turn == "" {
		m["turn_id"] = r.Native.Turn
	}
	if result.Blocked {
		m["outcome"] = "BLOCKED"
	}
	if result.Evidence != "" {
		m["evidence"] = result.Evidence
	}
	if !result.Completed.IsZero() {
		m["completed_at"] = result.Completed.UTC().Format(time.RFC3339Nano)
	}
	addRunUsage(m, r, "codex", result.Usage)
}

func addRunUsage(m map[string]string, r execution, provider string, u tokenusage.TokenUsage) {
	if !u.HasAny() {
		return
	}
	m["usage_status"] = u.UsageStatus
	m["token_source"], m["usage_source"] = u.Source, u.Source
	m["agent"], m["provider"] = provider, provider
	m["provider_session_id"], m["provider_run_id"] = r.Session, r.Job+"-"+r.Session
	for k, v := range map[string]int64{"input_tokens": u.InputTokens, "output_tokens": u.OutputTokens, "total_tokens": u.TotalTokens, "reasoning_output_tokens": u.ReasoningOutputTokens, "cached_input_tokens": u.CachedInputTokens, "cache_write_input_tokens": u.CacheWriteInputTokens, "cache_read_input_tokens": u.CacheReadInputTokens} {
		m[k] = strconv.FormatInt(v, 10)
	}
}

func (d *Daemon) monitorOriginal(parent context.Context, r execution) {
	if r.AntigravityKey != "" {
		d.monitorAntigravity(parent, r)
		return
	}
	ctx, cancel := context.WithCancel(parent)
	d.jobCancelMu.Lock()
	d.jobCancels[r.Job] = cancel
	d.jobCancelMu.Unlock()
	if r.Stopped {
		cancel()
	}
	go func() {
		defer func() {
			cancel()
			d.jobCancelMu.Lock()
			delete(d.jobCancels, r.Job)
			d.jobCancelMu.Unlock()
		}()
		d.recoveryEvent(r, "agent_disconnected", "工作站重启，正在核实原 Codex 回合")
		last := r.Last
		kind := ""
		result := codex.WaitNative(ctx, r.Native, func(at time.Time) {
			if at.After(last) && !at.After(time.Now()) {
				last = at
				d.recoveryEvent(r, "native_progress", "已恢复跟踪原 Codex 回合")
			}
			if r.Timeout > 0 && time.Since(r.Started) >= time.Duration(r.Timeout)*time.Second {
				kind = "total"
				cancel()
			} else if time.Since(last) >= 30*time.Minute {
				kind = "idle"
				cancel()
			}
		})
		if parent.Err() != nil {
			return
		} // Service exit leaves ownership with the next daemon.
		fields := map[string]string{"session_id": r.Session, "agent": "codex", "provider": "codex", "reply": result.Reply, "usage_status": "UNAVAILABLE", "token_source": "unavailable"}
		addRecovered(fields, r, result)
		typ := aiev1.EventType_EVENT_TYPE_JOB_SUCCESS
		name := "result.md"
		if ctx.Err() != nil {
			if err := r.Native.Stop(); err != nil {
				fmt.Printf("停止原 Codex 回合失败 job=%s: %v\n", r.Job, err)
			}
			if kind != "" {
				fields["timeout_kind"] = kind
				result.Err = fmt.Errorf("原任务达到执行时限（%s）", kind)
			} else {
				result.Err = context.Canceled
			}
		}
		if result.Err != nil {
			typ = aiev1.EventType_EVENT_TYPE_JOB_FAILED
			fields["error"] = result.Err.Error()
			name = "result-partial.md"
		} else {
			if !strings.HasPrefix(r.Session, webhookpolicy.SessionPrefix) {
				result.Reply = d.ArtUpload.Deliver(ctx, r.Workspace, r.Job, result.Reply)
			}
			fields["reply"] = result.Reply
		}
		b, _ := json.Marshal(fields)
		_ = d.Outbox.Enqueue(d.newEvent(r.Job, r.Session, r.Employee, aiev1.EventType_EVENT_TYPE_SESSION_STOPPED, `{"status":"STOPPED"}`))
		_ = d.Outbox.Enqueue(d.newEvent(r.Job, r.Session, r.Employee, typ, string(b)))
		if result.Reply != "" {
			d.stageJobArtifact(r.Job, name, "md", []byte(result.Reply))
		}
	}()
}
