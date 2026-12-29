package antigravity

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ai-employee-platform/workstation/internal/providers"
)

// Batch launchers must get untrusted text on stdin and never on the shell command line.
func TestWindowsCLIWrapper(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agy.cmd")
	script := "@echo off\r\n" +
		"if \"%1\"==\"models\" (echo gemini-test  Gemini Test& exit /b 0)\r\n" +
		"if not \"%1\"==\"--model\" exit /b 1\r\n" +
		"if not \"%2\"==\"gemini-test\" exit /b 2\r\n" +
		"if not \"%3\"==\"--input-format\" exit /b 3\r\n" +
		"if not \"%4\"==\"stream-json\" exit /b 4\r\n" +
		"if not \"%7\"==\"\" exit /b 5\r\n" +
		"set /p line=\r\n" +
		"if not defined line exit /b 6\r\n" +
		"if not exist .agents\\mcp_config.json exit /b 7\r\n" +
		"echo {\"event\":\"init\",\"conversation_id\":\"thread-123\"}\r\n" +
		"echo {\"event\":\"step_update\",\"step_update\":{\"step_type\":\"agent_response\",\"state\":\"DONE\",\"text_delta\":\"ok\"}}\r\n" +
		"echo {\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"response\":\"\"}}\r\n"
	if err := os.WriteFile(path, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	p := NewProvider(nil, path)
	models, err := p.ListModels(ctx)
	if err != nil || len(models) != 1 || models[0].ID != "gemini-test" {
		t.Fatal(models, err)
	}
	t.Setenv("AIE_DATA_DIR", t.TempDir())
	spec := providers.StartSpec{EmployeeID: "emp", SessionID: "ses-test", WorkspacePath: dir, Model: models[0].ID, MCPServers: []any{map[string]any{"name": "workflow-mcp", "url": "https://example.invalid"}}}
	agent, err := p.Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	s := agent.(*RealSession)
	if reply, err := s.runCLI(ctx, "中文 & English\nline 2"); err != nil || reply != "ok" || s.ConversationID() != "thread-123" {
		t.Fatal(reply, err)
	}
	if _, err := os.Stat(filepath.Join(dir, mcpFile)); !os.IsNotExist(err) {
		t.Fatal("config left behind")
	}
	restored, err := p.Start(ctx, spec)
	if err != nil || restored.(*RealSession).ConversationID() != "thread-123" {
		t.Fatal("restore failed", err)
	}
}
