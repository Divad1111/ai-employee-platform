package antigravity

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ai-employee-platform/workstation/internal/providers"
)

func TestMCPIsolation(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/mcp?x=1" || r.Header.Get("Authorization") != "Bearer private" || r.Header.Get("Cookie") != "" || r.Header.Get("Mcp-Session-Id") != "test" {
			t.Error("request scope")
		}
		w.WriteHeader(202)
	}))
	defer srv.Close()
	servers := []any{map[string]any{"name": "workflow-mcp", "type": "http", "url": srv.URL + "/mcp?x=1", "headers": map[string]string{"Authorization": "Bearer private"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m, err := beginMCP(ctx, dir, servers)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if m != nil {
			_ = m.close()
		}
	}()
	if _, err := beginMCP(ctx, dir, servers); err == nil {
		t.Fatal("concurrent config replaced")
	}
	path := filepath.Join(dir, mcpFile)
	raw, err := os.ReadFile(path)
	var config struct {
		MCPServers map[string]struct{ ServerURL string }
	}
	if err != nil || strings.Contains(string(raw), "private") || strings.Contains(string(raw), srv.URL) || json.Unmarshal(raw, &config) != nil {
		t.Fatal("bad config", err)
	}
	endpoint := config.MCPServers["workflow-mcp"].ServerURL
	for _, tc := range []struct {
		url, origin string
		status      int
	}{{endpoint, "", 202}, {endpoint, "https://invalid.example", 404}, {endpoint + "?other=1", "", 404}, {endpoint + "x", "", 404}} {
		req, err := http.NewRequestWithContext(ctx, "POST", tc.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "fake")
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Mcp-Session-Id", "test")
		req.Header.Set("Cookie", "unsafe")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.status {
			t.Fatal(resp.StatusCode)
		}
	}
	if m.requests.Load() != 1 {
		t.Fatal("unexpected request count")
	}
	if err := m.close(); err != nil {
		t.Fatal(err)
	}
	m = nil
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("config left behind")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("mine"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := beginMCP(ctx, dir, servers); err == nil {
		t.Fatal("config replaced")
	}
	if raw, _ := os.ReadFile(path); string(raw) != "mine" {
		t.Fatal("config lost")
	}
}

func TestStreamRecovery(t *testing.T) {
	p := testCLI(t, `read -r line
[ -f .agents/mcp_config.json ] || exit 2
if [ -f first ]; then
 [ "$1" = "--conversation" ] && [ "$2" = "abc-123" ] || exit 3
 echo "conversation not found private" >&2
 exit 1
fi
touch first
echo '{"event":"init","conversation_id":"abc-123"}'
echo '{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","step_index":2,"text_delta":"re"}}'
echo '{"event":"step_update","step_update":{"step_type":"agent_response","state":"DONE","step_index":2,"text_delta":"ply"}}'
echo '{"event":"result","result":{"status":"SUCCESS","response":""}}'`)
	t.Setenv("AIE_DATA_DIR", t.TempDir())
	spec := providers.StartSpec{SessionID: "ses-test", EmployeeID: "emp", WorkspacePath: t.TempDir(), MCPServers: []any{map[string]any{"name": "jira", "url": "https://example.invalid"}}}
	ctx := context.Background()
	start := func(spec providers.StartSpec) *RealSession {
		agent, err := p.Start(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		return agent.(*RealSession)
	}
	s := start(spec)
	if reply, err := s.runCLI(ctx, "private"); err != nil || reply != "reply" {
		t.Fatal(reply, err)
	}
	other := spec
	other.SessionID += "-1"
	if start(other).ConversationID() != "" {
		t.Fatal("generation leak")
	}
	other = spec
	other.EmployeeID = "other"
	if start(other).ConversationID() != "" {
		t.Fatal("employee leak")
	}
	s = start(spec)
	if s.ConversationID() != "abc-123" {
		t.Fatal("did not resume")
	}
	if _, err := s.runCLI(ctx, "private"); err == nil || !strings.Contains(err.Error(), "失效") || strings.Contains(err.Error(), "private") || start(spec).ConversationID() != "" {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(spec.WorkspacePath, mcpFile)); !os.IsNotExist(err) {
		t.Fatal("config left behind")
	}
}

func TestEmptyAndMissingID(t *testing.T) {
	for _, tc := range []struct{ body, reply, reason string }{
		{`echo '{"status":"SUCCESS","response":"ok"}'`, "ok", ""},
		{`echo '{"status":"SUCCESS","response":"ok","conversation_id":"../bad"}'`, "", "无效"},
		{`echo '{"status":"SUCCESS","response":"","conversation_id":"thread"}'`, "", "空回复"},
		{`echo '{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"partial"}}'
echo '{"event":"result","result":{"status":"SUCCESS"}}'`, "", "空回复"},
		{`echo '{"event":"step_update","step_update":{"step_type":"agent_response","state":"DONE","text_delta":"old"}}'
echo '{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_info":{"error":{"message":"private"}}}}'
echo '{"event":"result","result":{"status":"SUCCESS"}}'`, "", "工具调用失败"},
		{`echo 'private' >&2; echo 'invalid'`, "", "最终结果"},
	} {
		s := NewRealSession("s", testCLI(t, "read -r line\n"+tc.body).BinaryOverride, nil, t.TempDir())
		reply, err := s.runCLI(context.Background(), "private")
		if reply != tc.reply || (err == nil) != (tc.reason == "") || err != nil && (!strings.Contains(err.Error(), tc.reason) || strings.Contains(err.Error(), "private")) {
			t.Fatal(reply, err)
		}
	}
}

func TestBoundedDiagnostic(t *testing.T) {
	b := &limitedOutput{max: 10}
	_, _ = io.Copy(b, io.LimitReader(strings.NewReader(strings.Repeat("x", 4096)), 4096))
	if b.buf.Len() != 10 {
		t.Fatal(b.buf.Len())
	}
}
