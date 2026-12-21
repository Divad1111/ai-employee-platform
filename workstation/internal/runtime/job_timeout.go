package runtime

import (
	"context"
	"fmt"
	"sync"
	"time"
)

const jobIdleLimit = 30 * time.Minute

// JobTimeout 区分工作站自己的两种时限，避免把工具内部的请求超时误判为任务超时。
type JobTimeout struct {
	Kind  string
	limit time.Duration
}

func (e *JobTimeout) Error() string {
	if e.Kind == "idle" {
		return fmt.Sprintf("连续 %d 分钟未收到回复或执行进展，任务已超时", e.limit/time.Minute)
	}
	return fmt.Sprintf("已达到设置的最长执行时间（%d 秒），任务已超时", e.limit/time.Second)
}

type progressKey struct{}
type progressObserverKey struct{}

// WithProgressObserver checkpoints activity times without relaying private output.
func WithProgressObserver(ctx context.Context, fn func(time.Time)) context.Context {
	return context.WithValue(ctx, progressObserverKey{}, fn)
}

type progressTimer struct {
	mu       sync.Mutex
	timer    *time.Timer
	deadline time.Time
	cancel   context.CancelCauseFunc
}

// WithJobTimeout 总时限只在明确指定时启用。空闲计时只由本任务的 Agent 事件刷新。
func WithJobTimeout(parent context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	stopLimit := func() {}
	if limit > 0 {
		parent, stopLimit = context.WithTimeoutCause(parent, limit, &JobTimeout{Kind: "total", limit: limit})
	}
	ctx, cancel := context.WithCancelCause(parent)
	p := &progressTimer{cancel: cancel, deadline: time.Now().Add(jobIdleLimit)}
	p.mu.Lock()
	p.timer = time.AfterFunc(jobIdleLimit, p.check)
	p.mu.Unlock()
	return context.WithValue(ctx, progressKey{}, p), sync.OnceFunc(func() {
		cancel(context.Canceled)
		stopLimit()
		p.mu.Lock()
		p.timer.Stop()
		p.timer = nil
		p.mu.Unlock()
	})
}

func (p *progressTimer) check() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.timer == nil || p.deadline.IsZero() {
		return
	}
	// 到期回调与新进展可能并发；每次以最新截止时间为准。
	if remaining := time.Until(p.deadline); remaining > 0 {
		p.timer.Reset(remaining)
		return
	}
	p.cancel(&JobTimeout{Kind: "idle", limit: jobIdleLimit})
}

func (p *progressTimer) progress() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.deadline.IsZero() {
		p.deadline = time.Now().Add(jobIdleLimit)
	}
}

// 同一任务的请示由调用方串行处理，收到答复视为新进展。
func (p *progressTimer) pause() func() {
	if p == nil {
		return func() {}
	}
	p.mu.Lock()
	if p.timer != nil {
		p.timer.Stop()
		p.deadline = time.Time{}
	}
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.timer != nil {
			p.deadline = time.Now().Add(jobIdleLimit)
			p.timer.Reset(jobIdleLimit)
		}
	}
}
