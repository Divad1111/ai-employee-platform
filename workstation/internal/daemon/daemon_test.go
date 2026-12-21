package daemon_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ai-employee-platform/workstation/internal/config"
	"github.com/ai-employee-platform/workstation/internal/daemon"
	"github.com/ai-employee-platform/workstation/internal/ipc"
	"github.com/ai-employee-platform/workstation/internal/platform"
)

func TestDaemonIPCPipeline(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AIE_DATA_DIR", root)
	tr := ipc.NewMemoryTransport("daemon-test")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := config.Default()
	cfg.Providers = map[string]config.ProviderCfg{
		"cursor":      {Enabled: true, Path: "agent-fake"},
		"antigravity": {Enabled: true, Path: "antigravity-fake"},
	}
	d := daemon.New(daemon.Options{
		Paths: platform.Detect(), Config: cfg,
		Transport: tr, SkipConnect: true,
	})
	go func() { _ = d.Run(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for !d.Ready.Load() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !d.Ready.Load() {
		t.Fatal("daemon 未 ready")
	}
	cli := &ipc.Client{Transport: tr}
	raw, err := cli.Call(context.Background(), "status", nil)
	if err != nil {
		t.Fatal(err)
	}
	var st map[string]any
	_ = json.Unmarshal(raw, &st)
	if st["ready"] != true {
		t.Fatal(st)
	}

	_, err = cli.Call(context.Background(), "employee.ensure", map[string]string{
		"ID": "EMP-1", "Name": "A", "Provider": "cursor",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = cli.Call(context.Background(), "workspace.ensure", map[string]string{
		"ID": "W1", "EmployeeID": "EMP-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err = cli.Call(context.Background(), "session.start", map[string]string{
		"ID": "SES-1", "EmployeeID": "EMP-1", "WorkspaceID": "W1", "Provider": "cursor", "Model": "test-model",
	})
	if err != nil {
		t.Fatal(err)
	}
	var startedSession struct{ Model string }
	if err := json.Unmarshal(raw, &startedSession); err != nil || startedSession.Model != "test-model" {
		t.Fatalf("local diagnostic session lost the requested model: %s, %v", raw, err)
	}
	raw, err = cli.Call(context.Background(), "job.run", map[string]string{
		"ID": "JOB-1", "EmployeeID": "EMP-1", "SessionID": "SES-1", "Prompt": "hi",
	})
	if err != nil {
		t.Fatal(err)
	}
	var job map[string]any
	_ = json.Unmarshal(raw, &job)
	status := job["Status"]
	if status == nil {
		status = job["status"]
	}
	if nested, ok := job["job"].(map[string]any); ok {
		status = nested["Status"]
		if status == nil {
			status = nested["status"]
		}
	}
	if s, ok := status.(string); !ok || s != "SUCCESS" {
		t.Fatalf("job=%v", job)
	}
	doc, err := cli.Call(context.Background(), "doctor", nil)
	if err != nil || len(doc) == 0 {
		t.Fatal(err)
	}

	// 验证 Antigravity Provider 探测与执行
	det, err := cli.Call(context.Background(), "provider.detect", map[string]string{"Name": "antigravity"})
	if err != nil {
		t.Fatal(err)
	}
	var detInfo map[string]any
	_ = json.Unmarshal(det, &detInfo)
	if detInfo["Name"] != "antigravity" {
		t.Fatalf("expected antigravity, got %v", detInfo)
	}

	_, err = cli.Call(context.Background(), "employee.ensure", map[string]string{
		"ID": "EMP-AGY", "Name": "AgyBot", "Provider": "antigravity",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = cli.Call(context.Background(), "workspace.ensure", map[string]string{
		"ID": "W-AGY", "EmployeeID": "EMP-AGY",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = cli.Call(context.Background(), "session.start", map[string]string{
		"ID": "SES-AGY", "EmployeeID": "EMP-AGY", "WorkspaceID": "W-AGY", "Provider": "antigravity",
	})
	if err != nil {
		t.Fatal(err)
	}
	rawAgy, err := cli.Call(context.Background(), "job.run", map[string]string{
		"ID": "JOB-AGY", "EmployeeID": "EMP-AGY", "SessionID": "SES-AGY", "Prompt": "hello antigravity",
	})
	if err != nil {
		t.Fatal(err)
	}
	var jobAgy map[string]any
	_ = json.Unmarshal(rawAgy, &jobAgy)
	if jobAgy["reply"] == "" && (jobAgy["Reply"] == nil || jobAgy["Reply"] == "") {
		t.Fatalf("expected non-empty reply, got %v", jobAgy)
	}

	cancel()
}
