package antigravity

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

const mcpFile = ".agents/mcp_config.json"

var mcpName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

type mcpSpec struct {
	Name, Type, URL, Command string
	Headers                  map[string]string
	Args                     []string
	Env                      map[string]string
}

// Only a per-turn loopback capability goes into the workspace. The child
// cannot choose the upstream, attach forwarding headers or read credentials.
type mcpTurn struct {
	server      *http.Server
	root        *os.Root
	overlay     overlay
	cancel      context.CancelFunc
	count       int
	createdDir  bool
	requests    atomic.Int64
	lastFailure atomic.Int32
}

func (m *mcpTurn) proxy(target *url.URL, headers map[string]string) http.Handler {
	return &httputil.ReverseProxy{
		ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			m.requests.Add(1)
			u := *target
			p.Out.URL = &u
			p.Out.Host = u.Host
			p.Out.Trailer = nil
			p.Out.Header = make(http.Header)
			for _, key := range []string{"Accept", "Content-Type", "Mcp-Session-Id", "Mcp-Protocol-Version", "Last-Event-ID", "Mcp-Method", "Mcp-Name"} {
				if v := p.In.Header.Get(key); v != "" {
					p.Out.Header.Set(key, v)
				}
			}
			for k, v := range headers {
				p.Out.Header.Set(k, v)
			}
		},
		ModifyResponse: func(r *http.Response) error {
			r.Header.Del("Set-Cookie")
			r.Header.Del("Location")
			if r.StatusCode >= 300 {
				m.lastFailure.Store(int32(r.StatusCode))
			}
			if r.StatusCode < 200 || r.StatusCode >= 300 && r.StatusCode < 400 {
				return errors.New("unexpected MCP response")
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			m.lastFailure.Store(502)
			http.Error(w, "MCP upstream unavailable", http.StatusBadGateway)
		},
	}
}

func beginMCP(ctx context.Context, workspace string, servers []any) (*mcpTurn, error) {
	return setup(ctx, workspace, servers, nil)
}

func (s *RealSession) prepareTurn(ctx context.Context) (*mcpTurn, error) {
	s.mu.Lock()
	enabled := s.inquiryHandler != nil
	s.mu.Unlock()
	if !enabled {
		return beginMCP(ctx, s.workspacePath, s.servers)
	}
	return setup(ctx, s.workspacePath, s.servers, s)
}
func setup(ctx context.Context, workspace string, servers []any, session *RealSession) (*mcpTurn, error) {
	run, _ := ctx.Value(runKey{}).(Execution)
	if len(servers) == 0 && session == nil && len(run.Skills) == 0 {
		return nil, nil
	}
	if workspace == "" {
		return nil, errors.New("Antigravity MCP 需要独立工作区")
	}
	var specs []mcpSpec
	raw, err := json.Marshal(servers)
	if err != nil || json.Unmarshal(raw, &specs) != nil {
		return nil, errors.New("Antigravity MCP 配置格式错误")
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, errors.New("无法启动 Antigravity MCP 本机转发服务")
	}
	ctx, cancel := context.WithCancel(ctx)
	m := &mcpTurn{cancel: cancel, count: len(servers)}
	defer func() {
		if m.server == nil {
			cancel()
			_ = l.Close()
		}
	}()
	host := l.Addr().String()
	routes := map[string]http.Handler{}
	entries := map[string]any{}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	for _, spec := range specs {
		if !mcpName.MatchString(spec.Name) || entries[spec.Name] != nil {
			return nil, errors.New("Antigravity MCP 名称无效或重复")
		}
		path := "/" + rand.Text()
		if spec.Type == "stdio" || spec.Type == "sse" || spec.Type == "" && spec.Command != "" {
			route, err := m.bridge(ctx, workspace, spec)
			if err != nil {
				return nil, err
			}
			routes[path] = route
			entries[spec.Name] = map[string]any{"command": exe, "args": []string{"internal-agy-mcp", host, path}}
			continue
		}
		if (spec.Type != "" && spec.Type != "http" && spec.Type != "streamable-http") || spec.Command != "" {
			return nil, fmt.Errorf("Antigravity MCP 传输类型无效，请检查 %s", spec.Name)
		}
		u, err := url.Parse(spec.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
			return nil, fmt.Errorf("Antigravity MCP 地址无效，请检查 %s", spec.Name)
		}
		routes[path] = m.proxy(u, spec.Headers)
		entries[spec.Name] = map[string]string{"serverUrl": "http://" + host + path}
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, errors.New("无法打开 Antigravity MCP 工作区")
	}
	m.root = root
	defer func() {
		if m.server == nil {
			m.cleanupDir()
		}
	}()
	m.createdDir = root.Mkdir(".agents", 0700) == nil
	st, err := root.Lstat(".agents")
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("Antigravity 工作区 .agents 必须是普通目录")
	}
	m.overlay = overlay{root: root, run: run}
	defer func() {
		if m.server == nil {
			_ = m.overlay.restore()
		}
	}()
	if err = m.overlay.claim(); err != nil {
		return nil, err
	}
	if len(entries) > 0 {
		if err = m.overlay.merge(mcpFile, "mcpServers", entries); err != nil {
			return nil, err
		}
	}
	if session != nil {
		path := "/" + rand.Text()
		routes[path] = http.HandlerFunc(session.approveTool)
		if strings.ContainsAny(exe, "\"%\r\n`$!") {
			return nil, errors.New("工作站程序路径包含不安全的命令字符")
		}
		command := "\"" + exe + "\" internal-agy-approval " + host + " " + path
		hooks := map[string]any{"AEW-approval": map[string]any{"PreToolUse": []any{map[string]any{"matcher": ".*", "hooks": []any{map[string]any{"command": command, "timeout": 960}}}}}}
		if err = m.overlay.merge(".agents/hooks.json", "", hooks); err != nil {
			return nil, err
		}
	}
	if err = m.overlay.skills(); err != nil {
		return nil, err
	}
	m.server = &http.Server{
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768,
		BaseContext: func(net.Listener) context.Context { return ctx },
		ErrorLog:    log.New(io.Discard, "", 0),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route := routes[r.URL.Path]
			if route == nil || r.Host != host || r.Header.Get("Origin") != "" || r.URL.RawQuery != "" || r.URL.IsAbs() ||
				(r.Method != "POST" && r.Method != "GET" && r.Method != "DELETE") {
				http.NotFound(w, r)
				return
			}
			route.ServeHTTP(w, r)
		}),
	}
	go func() { _ = m.server.Serve(l) }()
	return m, nil
}

func (m *mcpTurn) cleanupDir() {
	if m.createdDir {
		_ = m.root.Remove(".agents")
	}
	_ = m.root.Close()
}

func (m *mcpTurn) close() error {
	m.cancel()
	_ = m.server.Close()
	defer m.cleanupDir()
	return m.overlay.restore()
}

func (m *mcpTurn) diagnostic() string {
	if m == nil || m.count == 0 {
		return ""
	}
	if m.requests.Load() == 0 {
		return "，MCP 未收到请求，请检查 agy 版本和工作区信任设置"
	}
	if n := m.lastFailure.Load(); n != 0 {
		return fmt.Sprintf("，MCP 曾返回 HTTP %d，请检查服务、凭据及证书", n)
	}
	return fmt.Sprintf("，MCP 请求数 %d", m.requests.Load())
}
