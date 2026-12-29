// Package workergrpc 实现 Workstation 出站连接的 gRPC 服务端（mTLS）。
// 设计依据：设计文档 §20、§64、§21–§24、§67。
package workergrpc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/server/internal/certca"
	"github.com/ai-employee-platform/server/internal/reliability"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// Options 组装可靠通信依赖。
type Options struct {
	CA *certca.Authority
	// AllowedCIDRs limits the source networks that may open a workstation
	// connection. TLS and workstation certificate checks still apply after the
	// network filter.
	AllowedCIDRs  []*net.IPNet
	Commands      *reliability.CommandStore
	Events        *reliability.EventStore
	Presence      *reliability.Presence
	ValidateEvent func(wsID string, ev *aiev1.Event) error
	OnEvent       func(wsID string, ev *aiev1.Event)
	OnModels      func(wsID string, models map[string][]reliability.ModelOption)
}

// Server 实现 aiev1.WorkerServiceServer。
type Server struct {
	aiev1.UnimplementedWorkerServiceServer
	CA            *certca.Authority
	Commands      *reliability.CommandStore
	Events        *reliability.EventStore
	Presence      *reliability.Presence
	ValidateEvent func(wsID string, ev *aiev1.Event) error
	OnEvent       func(wsID string, ev *aiev1.Event)
	OnModels      func(wsID string, models map[string][]reliability.ModelOption)

	// ConfirmResult runs after applying a terminal event, before acknowledging it.
	ConfirmResult func(*aiev1.Event) bool
	mu            sync.Mutex
	streams       map[string]*connSession // workstation_id → 当前连接
}

type connSession struct {
	wsID   string
	stream aiev1.WorkerService_ConnectServer
	cancel context.CancelFunc
}

// NewServer 创建带可靠通信能力的 gRPC 服务。
func NewServer(opt Options) *Server {
	if opt.Commands == nil {
		opt.Commands = reliability.NewCommandStore(0)
	}
	if opt.Events == nil {
		opt.Events = reliability.NewEventStore(0)
	}
	if opt.Presence == nil {
		opt.Presence = reliability.NewPresence(5, 15)
	}
	return &Server{
		CA:            opt.CA,
		Commands:      opt.Commands,
		Events:        opt.Events,
		Presence:      opt.Presence,
		OnEvent:       opt.OnEvent,
		ValidateEvent: opt.ValidateEvent,
		OnModels:      opt.OnModels,
		streams:       make(map[string]*connSession),
	}
}

// Ping 连通性与 mTLS 探测。
func (s *Server) Ping(ctx context.Context, req *aiev1.PingRequest) (*aiev1.PingResponse, error) {
	wsID, err := s.authorizedWorkstation(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetWorkstationId() != "" && req.GetWorkstationId() != wsID {
		return nil, status.Error(codes.PermissionDenied, "workstation_id 与证书不符")
	}
	return &aiev1.PingResponse{
		Nonce:                  req.GetNonce(),
		ServerUnixMs:           time.Now().UnixMilli(),
		CurrentCommandSequence: s.Commands.CurrentSequence(wsID),
	}, nil
}

// Connect 双向流：首帧 Hello（Resume）→ 续传未确认命令；上行 Event/Heartbeat/Ack。
func (s *Server) Connect(stream aiev1.WorkerService_ConnectServer) error {
	wsID, err := s.authorizedWorkstation(stream.Context())
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	stream = &authorizedStream{WorkerService_ConnectServer: stream, server: s, ctx: ctx}
	type received struct {
		msg *aiev1.WorkerToServer
		err error
	}
	incoming := make(chan received)
	go func() {
		for {
			msg, err := stream.Recv()
			select {
			case incoming <- received{msg, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	receive := func() (*aiev1.WorkerToServer, error) {
		for {
			select {
			case <-ctx.Done():
				return nil, status.Error(codes.Canceled, "连接已关闭")
			case <-ticker.C:
				if _, err := s.authorizedWorkstation(stream.Context()); err != nil {
					return nil, err
				}
			case item := <-incoming:
				if _, err := s.authorizedWorkstation(stream.Context()); err != nil {
					return nil, err
				}
				return item.msg, item.err
			}
		}
	}
	first, err := receive()
	if err != nil {
		return err
	}
	hello := first.GetHello()
	if hello == nil {
		return status.Error(codes.InvalidArgument, "首帧必须是 WorkerHello")
	}
	if hello.GetWorkstationId() != "" && hello.GetWorkstationId() != wsID {
		return status.Error(codes.PermissionDenied, "hello.workstation_id 与证书不符")
	}

	// Workstation 重连后事件序号从 1 重计，必须重置游标，否则 JOB_* 全部被乱序拒绝。
	s.Events.ResetWorkstation(wsID)

	sess := &connSession{wsID: wsID, stream: stream, cancel: cancel}
	s.mu.Lock()
	if old, ok := s.streams[wsID]; ok {
		old.cancel()
	}
	s.streams[wsID] = sess
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.streams[wsID] == sess {
			delete(s.streams, wsID)
		}
		s.mu.Unlock()
	}()

	s.Presence.MarkOnline(wsID)

	// 控制平面重启后命令序号从 1 重新计，工作站仍记着旧的确认号。
	// 此时 last_acked 比本进程已分配的序号更大，必须从 0 续传，否则新的 START_JOB 永远送不出去。
	lastAck := hello.GetLastAckedCommandSequence()
	if lastAck > s.Commands.CurrentSequence(wsID) {
		lastAck = 0
	}
	for _, cmd := range s.Commands.UnackedAfter(wsID, lastAck) {
		if err := stream.Send(&aiev1.ServerToWorker{Body: &aiev1.ServerToWorker_Command{Command: cmd}}); err != nil {
			return err
		}
		fmt.Printf("[Worker] Resume 重发命令 ws=%s command=%s type=%s job=%s seq=%d\n", wsID, cmd.GetCommandId(), cmd.GetType(), cmd.GetJobId(), cmd.GetMeta().GetSequence())
	}

	for {
		msg, err := receive()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.handleUpstream(wsID, stream, msg); err != nil {
			return err
		}
	}
}

func (s *Server) handleUpstream(wsID string, stream aiev1.WorkerService_ConnectServer, msg *aiev1.WorkerToServer) error {
	if _, err := s.authorizedWorkstation(stream.Context()); err != nil {
		return err
	}

	switch body := msg.GetBody().(type) {
	case *aiev1.WorkerToServer_Heartbeat:
		hb := body.Heartbeat
		cpu, mem, disk := 0.0, 0.0, 0.0
		if r := hb.GetResources(); r != nil {
			cpu, mem, disk = r.CpuPercent, r.MemoryPercent, r.DiskPercent
		}
		s.Presence.Touch(wsID, hb.GetVersion(), hb.GetEmployees(), hb.GetSessions(), cpu, mem, disk)
		var providers []string
		for _, cap := range hb.GetCapabilities() {
			if cap.GetKey() == "provider" && cap.GetValue() != "" {
				providers = append(providers, cap.GetValue())
			}
		}
		s.Presence.SetProviders(wsID, providers)
		models := map[string][]reliability.ModelOption{}
		problems := map[string]string{}
		for _, cap := range hb.GetCapabilities() {
			if cap.GetKey() == "model_error" {
				name, reason, ok := strings.Cut(cap.GetValue(), ":")
				if ok && (name == "antigravity" || name == "cursor" || name == "codex") && len(reason) > 0 && len(reason) <= 512 {
					problems[name] = reason
				}
				continue
			}
			if cap.GetKey() != "model" || cap.GetValue() == "" {
				continue
			}
			var item struct {
				Provider string `json:"provider"`
				ID       string `json:"id"`
				Label    string `json:"label"`
			}
			if json.Unmarshal([]byte(cap.GetValue()), &item) != nil || item.Provider == "" || item.ID == "" {
				continue
			}
			if item.Label == "" {
				item.Label = item.ID
			}
			models[item.Provider] = append(models[item.Provider], reliability.ModelOption{ID: item.ID, Label: item.Label})
		}
		s.Presence.SetModelReport(wsID, models, problems)
		// A failed provider may include its in-memory fallback. It must not
		// overwrite a successful persisted list or advance its freshness.
		for name := range problems {
			delete(models, name)
		}
		if (len(models) > 0 || len(problems) > 0) && s.OnModels != nil {
			s.OnModels(wsID, models)
		}
		return stream.Send(&aiev1.ServerToWorker{
			Body: &aiev1.ServerToWorker_HeartbeatAck{HeartbeatAck: &aiev1.HeartbeatAck{
				MessageId:       hb.GetMeta().GetMessageId(),
				ServerUnixMs:    time.Now().UnixMilli(),
				NextIntervalSec: uint32(s.Presence.HeartbeatInterval().Seconds()),
			}},
		})
	case *aiev1.WorkerToServer_Event:
		ev := body.Event
		if ev == nil || (ev.WorkstationId != "" && ev.WorkstationId != wsID) {
			return status.Error(codes.PermissionDenied, "事件工作站与证书不符")
		}
		if s.ValidateEvent == nil {
			return status.Error(codes.FailedPrecondition, "事件授权未就绪")
		}
		if err := s.ValidateEvent(wsID, ev); err != nil {
			return status.Error(codes.PermissionDenied, "事件不属于该工作站")
		}
		if ev.GetWorkstationId() == "" {
			ev.WorkstationId = wsID
		}
		res := s.Events.Accept(ev)
		if !res.Accepted && res.Error != "" {
			fmt.Printf("event rejected ws=%s id=%s seq=%d: %s\n", wsID, ev.GetEventId(), ev.GetMeta().GetSequence(), res.Error)
		} else if res.Accepted && !res.Duplicate && ev.GetType() != aiev1.EventType_EVENT_TYPE_JOB_PROGRESS {
			fmt.Printf("[Worker] 收到事件 ws=%s type=%s job=%s seq=%d\n", wsID, ev.GetType(), ev.GetJobId(), ev.GetMeta().GetSequence())
		}
		if s.OnEvent != nil && res.Accepted && !res.Duplicate {
			// Apply lifecycle and progress events in wire order before acknowledging them.
			s.OnEvent(wsID, ev)
		}
		if res.Accepted && s.ConfirmResult != nil && !s.ConfirmResult(ev) {
			return status.Error(codes.Unavailable, "任务结果尚未提交，请重连补传")
		}
		return stream.Send(&aiev1.ServerToWorker{
			Body: &aiev1.ServerToWorker_EventAck{EventAck: &aiev1.EventAck{
				EventId:      ev.GetEventId(),
				Sequence:     ev.GetMeta().GetSequence(),
				Accepted:     res.Accepted,
				ErrorMessage: res.Error,
			}},
		})
	case *aiev1.WorkerToServer_CommandAck:
		ack := body.CommandAck
		// 拒绝的确认不能销掉命令，否则启动命令丢失，任务会一直停在 STARTING。
		if !ack.GetAccepted() {
			fmt.Printf("[Worker] 工作站拒绝命令 ws=%s command=%s seq=%d: %s\n", wsID, ack.GetCommandId(), ack.GetSequence(), ack.GetErrorMessage())
			return nil
		}
		err := s.Commands.Ack(wsID, ack.GetCommandId(), ack.GetSequence())
		if err != nil {
			fmt.Printf("[Worker] 命令 ACK 无法匹配 ws=%s command=%s seq=%d: %v\n", wsID, ack.GetCommandId(), ack.GetSequence(), err)
			return err
		}
		fmt.Printf("[Worker] 工作站已确认命令 ws=%s command=%s seq=%d\n", wsID, ack.GetCommandId(), ack.GetSequence())
		return nil
	case *aiev1.WorkerToServer_Hello:
		return status.Error(codes.FailedPrecondition, "重复 Hello")
	default:
		return status.Error(codes.InvalidArgument, "未知上行帧")
	}
}

// PushCommand 入队并尝试经当前连接下发。
func (s *Server) PushCommand(wsID string, typ aiev1.CommandType, employeeID, jobID, payloadJSON string) (*aiev1.Command, error) {
	return s.PushCommandFull(wsID, typ, employeeID, jobID, payloadJSON, nil)
}

// PushCommandFull 入队并下发，可附加结构化载荷。
func (s *Server) PushCommandFull(wsID string, typ aiev1.CommandType, employeeID, jobID, payloadJSON string, apply func(*aiev1.Command)) (*aiev1.Command, error) {
	cmd, _, err := s.Commands.EnqueueFull(wsID, typ, employeeID, jobID, payloadJSON, apply)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	sess := s.streams[wsID]
	s.mu.Unlock()
	if sess == nil {
		return cmd, nil // 入队，等 Resume
	}
	if err := sess.stream.Send(&aiev1.ServerToWorker{Body: &aiev1.ServerToWorker_Command{Command: cmd}}); err != nil {
		fmt.Printf("[Worker] 命令发送失败 ws=%s command=%s job=%s seq=%d: %v\n", wsID, cmd.GetCommandId(), jobID, cmd.GetMeta().GetSequence(), err)
		return cmd, fmt.Errorf("下发失败（已入队）: %w", err)
	}
	fmt.Printf("[Worker] 命令已发送 ws=%s command=%s type=%s job=%s seq=%d\n", wsID, cmd.GetCommandId(), cmd.GetType(), jobID, cmd.GetMeta().GetSequence())
	return cmd, nil
}

// AbortJobStart prevents an accepted-but-undelivered start from being replayed.
// Also enqueue a fresh stop in case the original start reached the worker but
// its acknowledgement was lost before the dispatch error was reported.
func (s *Server) AbortJobStart(wsID, employeeID, jobID, reason string) error {
	s.Commands.StopJobStarts(wsID, jobID)
	_, err := s.PushCommand(wsID, aiev1.CommandType_COMMAND_TYPE_STOP_JOB, employeeID, jobID, `{"reason":"scheduling_failed"}`)
	return err
}

// Disconnect 主动断开并清理指定工作站的双向流连接。
func (s *Server) Disconnect(wsID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.streams[wsID]; ok {
		sess.cancel()
		delete(s.streams, wsID)
	}
}

// StartCommandUnacked 启动命令是否还在等工作站确认。
func (s *Server) StartCommandUnacked(wsID, jobID string) bool {
	if s == nil || s.Commands == nil {
		return false
	}
	return s.Commands.HasUnackedJob(wsID, jobID)
}

// StartPresenceSweeper 后台扫描 Offline。
func (s *Server) StartPresenceSweeper(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = time.Second
	}
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.Presence.SweepOffline()
			}
		}
	}()
}

func workstationFromCtx(ctx context.Context) (string, error) {
	p, ok := peer.FromContext(ctx)
	if !ok || p.AuthInfo == nil {
		return "", status.Error(codes.Unauthenticated, "缺少对等身份")
	}
	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(tlsInfo.State.PeerCertificates) == 0 {
		return "", status.Error(codes.Unauthenticated, "缺少客户端证书")
	}
	return tlsInfo.State.PeerCertificates[0].Subject.CommonName, nil
}

// ListenAndServe 启动 mTLS gRPC（TLS 1.3）。
func ListenAndServe(addr string, ca *certca.Authority, serverCert tls.Certificate) (*grpc.Server, net.Listener, *Server, error) {
	return ListenAndServeWith(addr, ca, serverCert, Options{CA: ca})
}

// ListenAndServeWith 使用自定义 Options 启动。
func ListenAndServeWith(addr string, ca *certca.Authority, serverCert tls.Certificate, opt Options) (*grpc.Server, net.Listener, *Server, error) {
	opt.CA = ca
	pool := x509.NewCertPool()
	if ok := pool.AppendCertsFromPEM(ca.CAPEM()); !ok {
		return nil, nil, nil, fmt.Errorf("加载 CA 失败")
	}
	tlsCfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return fmt.Errorf("无客户端证书")
			}
			_, _, err := ca.VerifyClientRaw(rawCerts[0])
			return err
		},
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, nil, err
	}
	lis = &cidrListener{Listener: lis, allowed: opt.AllowedCIDRs}
	svc := NewServer(opt)
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsCfg)))
	aiev1.RegisterWorkerServiceServer(gs, svc)
	go func() { _ = gs.Serve(lis) }()
	return gs, lis, svc, nil
}

// cidrListener drops connections before TLS negotiation when the peer address
// is outside the configured workstation networks. This keeps an accidentally
// published gRPC port from accepting traffic from unrelated networks.
type cidrListener struct {
	net.Listener
	allowed []*net.IPNet
}

func (l *cidrListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if addressAllowed(conn.RemoteAddr(), l.allowed) {
			return conn, nil
		}
		_ = conn.Close()
	}
}

func addressAllowed(addr net.Addr, allowed []*net.IPNet) bool {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok || tcp == nil || tcp.IP == nil {
		return false
	}
	ip := tcp.IP
	if len(allowed) == 0 {
		return ip.IsLoopback()
	}
	for _, network := range allowed {
		if network != nil && network.Contains(ip) {
			return true
		}
	}
	return false
}

// LoadServerCertificate 用 CA 签发并加载服务端 TLS 证书。
func LoadServerCertificate(ca *certca.Authority, hosts ...string) (tls.Certificate, error) {
	if len(hosts) == 0 {
		hosts = []string{"localhost", "127.0.0.1"}
	}
	certPEM, keyPEM, err := ca.SignServerCertificate("control-plane", hosts, 365)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.X509KeyPair(certPEM, keyPEM)
}

// Re-check the actual peer certificate on every RPC and frame, including sends.
func (s *Server) authorizedWorkstation(ctx context.Context) (string, error) {
	id, err := workstationFromCtx(ctx)
	if err != nil {
		return "", err
	}
	if s.CA == nil {
		return "", status.Error(codes.Unauthenticated, "证书授权未就绪")
	}
	p, _ := peer.FromContext(ctx)
	info := p.AuthInfo.(credentials.TLSInfo)
	if _, _, err := s.CA.VerifyClientRaw(info.State.PeerCertificates[0].Raw); err != nil {
		return "", status.Error(codes.Unauthenticated, "工作站证书已失效")
	}
	return id, nil
}

type authorizedStream struct {
	aiev1.WorkerService_ConnectServer
	server *Server
	ctx    context.Context
	sendMu sync.Mutex
}

func (s *authorizedStream) Send(frame *aiev1.ServerToWorker) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.ctx.Err() != nil {
		return status.Error(codes.Canceled, "连接已关闭")
	}
	if _, err := s.server.authorizedWorkstation(s.Context()); err != nil {
		return err
	}
	return s.WorkerService_ConnectServer.Send(frame)
}
