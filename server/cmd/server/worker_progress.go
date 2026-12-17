package main

import (
	"context"

	"github.com/ai-employee-platform/server/internal/job"
)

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
