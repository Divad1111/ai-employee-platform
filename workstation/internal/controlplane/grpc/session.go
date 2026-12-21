package grpcclient

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/workstation/internal/config"
	"github.com/ai-employee-platform/workstation/internal/controlplane/ack"
	"github.com/ai-employee-platform/workstation/internal/controlplane/heartbeat"
	"github.com/ai-employee-platform/workstation/internal/controlplane/outbox"
	"github.com/ai-employee-platform/workstation/internal/controlplane/reconnect"
	"github.com/ai-employee-platform/workstation/internal/controlplane/resume"
	"github.com/ai-employee-platform/workstation/internal/controlplane/sequence"
)

// Session 管理 Connect 双向流：Resume、Heartbeat、ACK、Outbox。
type Session struct {
	Client    *Client
	Handler   *ack.Handler
	Outbox    *outbox.Dispatcher
	Backoff   *reconnect.Backoff
	Validator *sequence.Validator

	HeartbeatInterval time.Duration
	AgentVersion      string
	OnCommand         func(ctx context.Context, cmd *aiev1.Command) error
	// OnConnected 在 Hello 发出后调用一次（每次重连都会触发，用于注册时上报模型）。
	OnConnected func()
	Stats       heartbeat.StatsFunc

	mu               sync.Mutex
	stream           aiev1.WorkerService_ConnectClient
	sendMu           sync.Mutex
	lastHeartbeatAck atomic.Int64
}

// LastHeartbeatAck reports when the current stream last received an acknowledgement.
func (s *Session) LastHeartbeatAck() time.Time {
	stamp := s.lastHeartbeatAck.Load()
	if stamp == 0 {
		return time.Time{}
	}
	return time.UnixMilli(stamp)
}

// NewSession 组装会话（调用方注入 Journal）。
func NewSession(cli *Client, journal ack.Journal) *Session {
	v := sequence.NewValidator(0)
	if seq, err := journal.LastAckedSequence(); err == nil {
		v.SetLastSequence(seq)
	}
	return &Session{
		Client:            cli,
		Handler:           &ack.Handler{Journal: journal, Validator: v},
		Validator:         v,
		Backoff:           reconnect.NewBackoff(60 * time.Second),
		HeartbeatInterval: 5 * time.Second,
		AgentVersion:      config.Version,
	}
}

// Each connection owns its ACK channel. A successful stream.Send only means
// gRPC buffered the event. Keep it on disk until the server has applied it.
func (s *Session) dispatch(ctx context.Context, acks <-chan *aiev1.EventAck) {
	d := outbox.Dispatcher{Store: s.Outbox.Store, Interval: s.Outbox.Interval}
	d.Send = func(ctx context.Context, ev *aiev1.Event) error {
		ev.Meta.TimestampUnixMs = time.Now().UnixMilli()
		if err := s.send(ctx, &aiev1.WorkerToServer{Body: &aiev1.WorkerToServer_Event{Event: ev}}); err != nil {
			return err
		}
		timeout := time.NewTimer(30 * time.Second)
		defer timeout.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timeout.C:
				return fmt.Errorf("未收到事件确认")
			case ack := <-acks:
				if ack.GetEventId() != ev.EventId {
					continue
				}
				if !ack.GetAccepted() {
					return fmt.Errorf("事件被拒绝: %s", ack.GetErrorMessage())
				}
				return nil
			}
		}
	}
	_ = d.Run(ctx)
}

func (s *Session) send(_ context.Context, msg *aiev1.WorkerToServer) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	s.mu.Lock()
	stream := s.stream
	s.mu.Unlock()
	if stream == nil {
		return io.ErrClosedPipe
	}
	return stream.Send(msg)
}

// Run 维持连接：断线 → 指数退避重连 → Resume。ctx 取消后退出。
func (s *Session) Run(ctx context.Context) error {
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := s.runOnce(ctx)
		s.Backoff.MarkDisconnected()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		wait := s.Backoff.BeginReconnect()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		_ = err
	}
}

func (s *Session) runOnce(ctx context.Context) error {
	s.lastHeartbeatAck.Store(0)
	// The command sequence is kept by the control plane in memory. After a
	// control-plane restart it starts from zero, while this long-lived worker
	// still has the previous sequence in its Journal/Validator. Probe the
	// server before opening the stream so sequence reuse (especially old=1,
	// new=1) does not make the first command look like a duplicate/old command.
	if ping, err := s.Client.Ping(ctx, fmt.Sprintf("resume-%d", time.Now().UnixNano())); err == nil {
		serverSeq := ping.GetCurrentCommandSequence()
		localSeq := s.Validator.LastSequence()
		if serverSeq < localSeq {
			fmt.Printf("[Workstation] 检测到 Control Plane 命令序号重置: local=%d server=%d，恢复游标\n", localSeq, serverSeq)
			s.Validator.SetLastSequence(serverSeq)
		}
	} else {
		// Ping 只用于恢复游标。兼容只支持 Connect 的旧服务端，继续尝试建立流。
		fmt.Printf("[Workstation] 查询 Control Plane 命令序号失败，将继续连接: %v\n", err)
	}

	streamCtx, stopStream := context.WithCancel(ctx)
	defer stopStream()
	stream, err := s.Client.worker.Connect(streamCtx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.stream = stream
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.stream = nil
		s.mu.Unlock()
		_ = stream.CloseSend()
	}()

	lastAck, _ := s.Handler.Journal.LastAckedSequence()
	hello := resume.BuildHello(s.Client.wsID, s.AgentVersion, lastAck)
	if err := stream.Send(resume.HelloFrame(hello)); err != nil {
		return err
	}
	s.Backoff.MarkConnected()
	if s.OnConnected != nil {
		s.OnConnected()
	}

	hbCtx, hbCancel := context.WithCancel(ctx)
	defer hbCancel()
	hb := &heartbeat.Loop{
		WorkstationID: s.Client.wsID,
		Version:       s.AgentVersion,
		Interval:      s.HeartbeatInterval,
		Stats:         s.Stats,
		Send: func(c context.Context, h *aiev1.Heartbeat) error {
			return s.send(c, &aiev1.WorkerToServer{Body: &aiev1.WorkerToServer_Heartbeat{Heartbeat: h}})
		},
	}
	go func() { _ = hb.Run(hbCtx) }()
	acks := make(chan *aiev1.EventAck, 32)
	if s.Outbox != nil {
		done := make(chan struct{})
		go func() { defer close(done); s.dispatch(hbCtx, acks) }()
		defer func() { hbCancel(); stopStream(); <-done }()
	}

	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		if ack := msg.GetEventAck(); ack != nil {
			select {
			case acks <- ack:
			case <-ctx.Done():
				return ctx.Err()
			}
			continue
		}
		if msg.GetHeartbeatAck() != nil {
			s.lastHeartbeatAck.Store(time.Now().UnixMilli())
		}
		if cmd := msg.GetCommand(); cmd != nil {
			ackMsg, should, err := s.Handler.Process(cmd)
			if err != nil {
				fmt.Printf("[Workstation] 命令处理失败 command=%s job=%s seq=%d: %v\n", cmd.GetCommandId(), cmd.GetJobId(), cmd.GetMeta().GetSequence(), err)
				continue // COMMIT 失败不 ACK
			}
			if !should {
				continue // COMMIT 失败不 ACK
			}
			if err := s.send(ctx, &aiev1.WorkerToServer{Body: &aiev1.WorkerToServer_CommandAck{CommandAck: ackMsg}}); err != nil {
				fmt.Printf("[Workstation] 发送命令 ACK 失败 command=%s job=%s seq=%d: %v\n", cmd.GetCommandId(), cmd.GetJobId(), cmd.GetMeta().GetSequence(), err)
				return err
			}
			if !ackMsg.GetAccepted() {
				fmt.Printf("[Workstation] 拒绝命令 command=%s type=%s job=%s seq=%d: %s\n", cmd.GetCommandId(), cmd.GetType(), cmd.GetJobId(), cmd.GetMeta().GetSequence(), ackMsg.GetErrorMessage())
			} else {
				fmt.Printf("[Workstation] 已确认命令 command=%s type=%s job=%s seq=%d\n", cmd.GetCommandId(), cmd.GetType(), cmd.GetJobId(), cmd.GetMeta().GetSequence())
			}
			if s.OnCommand != nil && ackMsg.Accepted {
				go func(c *aiev1.Command) {
					if err := s.OnCommand(ctx, c); err != nil {
						fmt.Printf("[Workstation] 命令执行处理失败 command=%s type=%s job=%s: %v\n", c.GetCommandId(), c.GetType(), c.GetJobId(), err)
					}
				}(cmd)
			}
		}
	}
}

// SendHeartbeat 发送一帧心跳（注册或按需刷新模型时使用，不进入周期循环）。
func (s *Session) SendHeartbeat(ctx context.Context, st heartbeat.Stats) error {
	hb := heartbeat.Build(s.Client.WorkstationID(), s.AgentVersion, "", time.Now(), st)
	return s.send(ctx, &aiev1.WorkerToServer{Body: &aiev1.WorkerToServer_Heartbeat{Heartbeat: hb}})
}

// EnqueueEvent 经 Outbox 上报（断网不丢）。
func (s *Session) EnqueueEvent(ev *aiev1.Event) error {
	if s.Outbox == nil {
		return s.send(context.Background(), &aiev1.WorkerToServer{Body: &aiev1.WorkerToServer_Event{Event: ev}})
	}
	return s.Outbox.Enqueue(ev)
}
