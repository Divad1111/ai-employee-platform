package antigravity

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ai-employee-platform/workstation/internal/runtimeenv"
)

func endpoint(host, path string) bool {
	addr, err := net.ResolveTCPAddr("tcp4", host)
	return err == nil && addr.IP.Equal(net.IPv4(127, 0, 0, 1)) && host == addr.String() && strings.HasPrefix(path, "/") && conversationIDPattern.MatchString("a"+path[1:])
}

// The stdio helper only sees a short-lived local route, never the command,
// environment or credentials bound to it by the workstation.
func RunBridge(host, path string) error {
	if !endpoint(host, path) {
		return errors.New("invalid route")
	}
	conn, err := net.DialTimeout("tcp4", host, 5*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\n\r\n", path, host); err != nil {
		return err
	}
	br := bufio.NewReader(conn)
	if line, err := br.ReadString('\n'); err != nil || line != "AEW-MCP\n" {
		return errors.New("MCP bridge unavailable")
	}
	go func() { _, _ = io.Copy(conn, os.Stdin); _ = conn.(*net.TCPConn).CloseWrite() }()
	_, err = io.Copy(os.Stdout, br)
	return err
}

func (m *mcpTurn) bridge(ctx context.Context, dir string, s mcpSpec) (http.Handler, error) {
	var target *url.URL
	var command string
	var err error
	if s.Type == "sse" {
		target, err = url.Parse(s.URL)
		if err != nil || target.Hostname() == "" || target.User != nil || target.Fragment != "" || target.Scheme != "https" && target.Scheme != "http" {
			return nil, errors.New("SSE MCP 地址无效")
		}
	} else {
		command, err = exec.LookPath(s.Command)
		// npm installs CMD wrappers on Windows. Pass arguments directly to
		// Node so shell metacharacters in bound values never reach cmd.exe.
		if err == nil && strings.EqualFold(filepath.Ext(command), ".cmd") {
			name := strings.ToLower(strings.TrimSuffix(filepath.Base(command), filepath.Ext(command)))
			if name == "npm" || name == "npx" {
				script := filepath.Join(filepath.Dir(command), "node_modules", "npm", "bin", name+"-cli.js")
				if st, e := os.Stat(script); e == nil && st.Mode().IsRegular() {
					command, err = exec.LookPath("node.exe")
					s.Args = append([]string{script}, s.Args...)
				}
			}
		}
		if err != nil || strings.HasSuffix(strings.ToLower(command), ".cmd") || strings.HasSuffix(strings.ToLower(command), ".bat") {
			return nil, fmt.Errorf("找不到可安全执行的 stdio MCP 程序 %s，请配置可执行文件", s.Name)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.ContentLength != 0 {
			http.NotFound(w, r)
			return
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		defer stop()
		if _, err = conn.Write([]byte("AEW-MCP\n")); err != nil {
			return
		}
		m.requests.Add(1)
		if target != nil {
			err = serveSSE(ctx, target, s.Headers, rw.Reader, conn)
		} else {
			cmd := exec.CommandContext(ctx, command, s.Args...)
			cmd.Dir = dir
			cmd.Env = runtimeenv.Base()
			for k, v := range s.Env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			cmd.Stdout = conn
			cmd.WaitDelay = time.Second
			in, e := cmd.StdinPipe()
			if e != nil {
				return
			}
			if err = cmd.Start(); err == nil {
				go func() { _, _ = io.Copy(in, rw.Reader); _ = in.Close() }()
				err = cmd.Wait()
			}
		}
		if err != nil && ctx.Err() == nil {
			m.lastFailure.Store(502)
		}
	}), nil
}

func serveSSE(parent context.Context, source *url.URL, headers map[string]string, input io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request := func(method string, u *url.URL, body io.Reader) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
		if err != nil {
			return nil, err
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if method == "GET" {
			req.Header.Set("Accept", "text/event-stream")
		} else {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			resp.Body.Close()
			return nil, errors.New("SSE MCP 请求失败")
		}
		return resp, nil
	}
	res, err := request("GET", source, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(nil, 8<<20)
	var data bytes.Buffer
	kind := ""
	connected := false
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event:") {
			kind = strings.TrimSpace(line[6:])
			continue
		}
		if strings.HasPrefix(line, "data:") {
			if data.Len()+len(line) > 8<<20 {
				return errors.New("SSE 消息过大")
			}
			data.WriteString(strings.TrimSpace(line[5:]))
			data.WriteByte('\n')
		}
		if line != "" {
			continue
		}
		if kind == "endpoint" {
			u, e := source.Parse(strings.TrimSpace(data.String()))
			if e != nil || connected || u.User != nil || u.Scheme != source.Scheme || !strings.EqualFold(u.Host, source.Host) || u.Fragment != "" {
				return errors.New("拒绝跨来源 SSE 端点")
			}
			connected = true
			go func() {
				defer cancel()
				lines := bufio.NewScanner(input)
				lines.Buffer(nil, 8<<20)
				for lines.Scan() {
					resp, e := request("POST", u, bytes.NewReader(lines.Bytes()))
					if e != nil {
						return
					}
					resp.Body.Close()
				}
			}()
		} else if data.Len() > 0 && (kind == "message" || kind == "") {
			var compact bytes.Buffer
			if err := json.Compact(&compact, data.Bytes()); err != nil {
				return err
			}
			compact.WriteByte('\n')
			if _, err := out.Write(compact.Bytes()); err != nil {
				return err
			}
		}
		data.Reset()
		kind = ""
	}
	return sc.Err()
}
