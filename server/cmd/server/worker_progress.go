package main

import (
	"context"
	"strings"

	"github.com/ai-employee-platform/server/internal/job"
)

// 仅工作站明确报告的任务时限触发 TIMEOUT。工具自身的请求超时仍属于执行失败。
func jobFailureStatus(payload map[string]string) string {
	switch payload["timeout_kind"] {
	case "idle", "total":
		return job.StatusTimeout
	default:
		if payload["outcome"] == "BLOCKED" && strings.TrimSpace(payload["reply"]) != "" {
			// Live results carry structured evidence. A recovered result must
			// still identify the original thread and turn.
			if payload["recovered"] == "true" {
				if payload["turn_id"] != "" && payload["thread_id"] != "" {
					return job.StatusBlocked
				}
			} else if strings.TrimSpace(payload["evidence"]) != "" {
				return job.StatusBlocked
			}
		}
		return job.StatusFailed
	}
}

// 连接中断可能丢失 JOB_STARTED。只用已鉴权的 Agent 输出恢复仍在启动的任务。
func recoverJobStart(ctx context.Context, jobs *job.Service, jobID, wsID, sessionID string, payload map[string]string) *job.Job {
	kind := payload["kind"]
	if (kind != "agent_activity" && kind != "agent_delta") || payload["text"] == "" || sessionID == "" {
		return nil
	}
	j, err := jobs.Get(ctx, jobID)
	if err != nil || j.Status != job.StatusStarting || j.WorkstationID != wsID || (j.SessionID != "" && j.SessionID != sessionID) {
		return nil
	}
	running, err := jobs.TransitionFrom(ctx, jobID, job.StatusStarting, job.StatusRunning, "workstation", wsID,
		map[string]string{"session_id": sessionID, "reason": kind})
	if err != nil {
		return nil
	}
	return running
}
