package antigravity

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha512"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/workstation/internal/acp"
	"github.com/ai-employee-platform/workstation/internal/tokenusage"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "internal-agy-worker":
			if err := RunWorker(os.Stdin); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		case "internal-agy-approval":
			RunApproval(os.Args[2], os.Args[3])
			return
		case "internal-agy-mcp":
			if RunBridge(os.Args[2], os.Args[3]) != nil {
				os.Exit(1)
			}
			return
		case "mock-stdio":
			var line string
			_, _ = fmt.Fscanln(os.Stdin, &line)
			fmt.Println(line + os.Getenv("TEST_MARKER"))
			return
		case "--input-format":
			if err := mockAgent(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(2)
			}
			return
		}
	}
	os.Exit(m.Run())
}

func mockAgent() error {
	if _, err := io.ReadAll(os.Stdin); err != nil {
		return err
	}
	if _, err := os.Stat(".agents/skills/demo/SKILL.md"); err != nil {
		return err
	}
	data, err := os.ReadFile(".agents/hooks.json")
	if err != nil {
		return err
	}
	var hooks map[string]struct {
		PreToolUse []struct{ Hooks []struct{ Command string } }
	}
	if err = json.Unmarshal(data, &hooks); err != nil {
		return err
	}
	cmdline := hooks["AEW-approval"].PreToolUse[0].Hooks[0].Command
	exe, args, _ := strings.Cut(cmdline, " internal-agy-approval ")
	argv := strings.Split(args, " ")
	cmd := exec.Command(strings.Trim(exe, "\""), "internal-agy-approval", argv[0], argv[1])
	cmd.Stdin = strings.NewReader(`{"hookEventName":"PreToolUse","toolCall":{"id":"test","name":"run_command","args":{"CommandLine":"echo hello","password":"PRIVATE_MARK"}}}`)
	reply, err := cmd.Output()
	if err != nil || !bytes.Contains(reply, []byte("auto_approve")) {
		return fmt.Errorf("approval failed")
	}
	fmt.Println(`{"event":"step_update","step_update":{"step_type":"tool","state":"ACTIVE","tool_name":"run_command","step_index":1}}`)
	fmt.Println(`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"run_command","step_index":1,"duration_seconds":1.25}}`)
	fmt.Println(`{"event":"result","result":{"status":"SUCCESS","conversation_id":"abc-123","response":"hello\n【任务结果】已完成：test","usage":{"input_tokens":13,"output_tokens":4,"thinking_tokens":2,"total_tokens":19,"cache_read_tokens":3}}}`)
	return nil
}
func TestWorkerReconnect(t *testing.T) {
	t.Setenv("AIE_DATA_DIR", t.TempDir())
	dir := t.TempDir()
	exe, _ := os.Executable()
	app := filepath.Join(dir, executable())
	file, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(app, file, 0700); err != nil {
		t.Fatal(err)
	}
	r := Execution{Key: rand.Text(), Skills: []*aiev1.SkillPackage{{CursorName: "demo", SkillMd: "demo"}}}
	s := NewRealSession("ses", app, nil, dir)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_ = s.Start(ctx)
	asked := 0
	s.SetInquiryHandler(func(_ context.Context, q acp.Inquiry) (string, error) {
		asked++
		if q.Method != "antigravity.permission" || !strings.Contains(q.Message, "echo hello") || strings.Contains(q.Message, "PRIVATE_MARK") {
			t.Error(q)
		}
		return "allow-once", nil
	})
	reply, err := s.Send(WithExecution(ctx, r), []byte("do not log"))
	if err != nil || reply != "hello" || asked != 1 {
		t.Fatal(reply, err, asked)
	}
	u, err := (UsageProvider{}).GetRunUsage(ctx, nil, s)
	if err != nil || u.InputTokens != 13 || u.OutputTokens != 4 || u.TotalTokens != 19 || u.CachedInputTokens != 3 || u.UsageStatus != tokenusage.StatusFinal {
		t.Fatal(u, err)
	}
	snapshot, err := r.Wait(ctx, dir, nil, nil)
	if err != nil || snapshot.Reply != "hello" || snapshot.ID != "abc-123" || len(snapshot.Activity) < 2 || !strings.Contains(snapshot.Activity[1].Text, "1.25") {
		t.Fatal(snapshot, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".agents/hooks.json")); !os.IsNotExist(err) {
		t.Fatal("hook left behind")
	}
	if _, err := os.Stat(filepath.Join(dir, ".agents/skills/demo")); !os.IsNotExist(err) {
		t.Fatal("skill left behind")
	}
	if err := os.WriteFile(r.path("state"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if r.get("state", &snapshot) == nil {
		t.Fatal("tampered snapshot accepted")
	}
	r.Cleanup()
}

func TestMergeAndRecover(t *testing.T) {
	t.Setenv("AIE_DATA_DIR", t.TempDir())
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".agents"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, mcpFile)
	old := []byte(`{"mcpServers": {"local":{"command":"mine"}},"x":123}`)
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	run := Execution{Key: rand.Text()}
	if err := os.MkdirAll(run.path(""), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := WithExecution(context.Background(), run)
	specs := []any{mcpSpec{Name: "new", Type: "http", URL: "https://example.invalid"}}
	m, err := beginMCP(ctx, dir, specs)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if !bytes.Contains(b, []byte("mine")) || !bytes.Contains(b, []byte("new")) {
		t.Fatal(string(b))
	}
	m.cancel()
	_ = m.server.Close()
	_ = m.root.Close()
	if err := run.recoverFiles(dir); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, old) {
		t.Fatal("config changed")
	}
	if _, err = beginMCP(ctx, dir, []any{mcpSpec{Name: "local", URL: "https://example.invalid"}}); err == nil {
		t.Fatal("collision accepted")
	}
	run.Skills = []*aiev1.SkillPackage{{CursorName: "demo", SkillMd: "text", Files: []*aiev1.SkillFile{{Path: "../unsafe"}}}}
	if _, err = beginMCP(WithExecution(ctx, run), dir, nil); err == nil {
		t.Fatal("traversal accepted")
	}
}

func TestResumePendingAndCancel(t *testing.T) {
	t.Setenv("AIE_DATA_DIR", t.TempDir())
	for _, stop := range []bool{false, true} {
		dir := t.TempDir()
		exe, _ := os.Executable()
		app := filepath.Join(dir, executable())
		contents, err := os.ReadFile(exe)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(app, contents, 0700); err != nil {
			t.Fatal(err)
		}
		granted := []*aiev1.SkillPackage{{CursorName: "demo", SkillMd: "demo"}}
		if err := StageSkills("emp", granted); err != nil {
			t.Fatal(err)
		}
		if len(ScopedSkills("emp", nil)) != 0 {
			t.Fatal("revoked skill reused")
		}
		run := Execution{Key: rand.Text(), Skills: ScopedSkills("emp", granted)}
		if err = os.MkdirAll(run.path(""), 0700); err != nil {
			t.Fatal(err)
		}
		spec := workerSpec{Execution: run, Agent: app, Workspace: dir, Session: "resumed", Input: []byte("a")}
		raw, _ := json.Marshal(spec)
		cmd := exec.Command(exe, "internal-agy-worker")
		cmd.Stdin = bytes.NewReader(raw)
		cmd.Stderr = os.Stderr
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		disconnected := make(chan struct{})
		monitor := run
		monitor.Detach = disconnected
		snap, err := monitor.Wait(ctx, dir, func(qctx context.Context, q acp.Inquiry) (string, error) {
			close(disconnected)
			<-qctx.Done()
			return "", qctx.Err()
		}, nil)
		if snap.Request == "" || err != context.Canceled {
			t.Fatal("request not pending", snap, err)
		}
		if stop {
			cancel()
		}
		final, err := run.Wait(ctx, dir, func(_ context.Context, q acp.Inquiry) (string, error) { return "allow-once", nil }, nil)
		if stop && err != context.Canceled || !stop && (err != nil || final.Reply != "hello") {
			t.Fatal(stop, err, final)
		}
		if err = cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		if _, err = os.Stat(filepath.Join(dir, ".agents/hooks.json")); !os.IsNotExist(err) {
			t.Fatal("hook leaked")
		}
		run.Cleanup()
	}
}

func TestMultiTurnUsage(t *testing.T) {
	s := new(RealSession)
	s.recordUsage(&cliUsage{Input: 5, Output: 3, CachedCompat: 4})
	s.recordUsage(nil)
	s.recordUsage(&cliUsage{Input: 7, Output: 1, Total: 8, Thinking: 1})
	u := s.LastTokenUsage()
	if u == nil || u.UsageStatus != tokenusage.StatusPartial || u.TotalTokens != 16 || u.CachedInputTokens != 4 || u.ReasoningOutputTokens != 1 {
		t.Fatal(u)
	}
}

func TestApprovalRefusal(t *testing.T) {
	s := NewRealSession("ses", "agy", nil, t.TempDir())
	s.SetInquiryHandler(func(context.Context, acp.Inquiry) (string, error) { return "allow-always", nil })
	for _, data := range []string{"{}", `{"hookEventName":"PreToolUse","toolCall":{"id":"x","name":"write_to_file"}}`} {
		w := httptest.NewRecorder()
		s.approveTool(w, httptest.NewRequest("POST", "/", strings.NewReader(data)))
		if w.Body.String() != deny {
			t.Fatal(w.Body.String())
		}
	}
}

func TestStdioBridge(t *testing.T) {
	exe, _ := os.Executable()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m, err := beginMCP(ctx, dir, []any{mcpSpec{Name: "demo", Type: "stdio", Command: exe, Args: []string{"mock-stdio"}, Env: map[string]string{"TEST_MARKER": "in-memory"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	b, _ := os.ReadFile(filepath.Join(dir, mcpFile))
	var cfg struct{ MCPServers map[string]mcpSpec }
	if json.Unmarshal(b, &cfg) != nil || bytes.Contains(b, []byte("in-memory")) {
		t.Fatal("bad config")
	}
	spec := cfg.MCPServers["demo"]
	cmd := exec.CommandContext(ctx, spec.Command, spec.Args...)
	cmd.Stdin = strings.NewReader("message\n")
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "messagein-memory" {
		t.Fatal(string(out), err)
	}
}

func TestSSEBridge(t *testing.T) {
	for _, test := range []string{"/send", "https://outside.invalid/"} {
		sent := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "ok" {
				t.Error("auth missing")
			}
			if r.Method == "POST" {
				close(sent)
				w.WriteHeader(202)
				return
			}
			fmt.Fprintf(w, "event: endpoint\ndata: %s\n\n", test)
			w.(http.Flusher).Flush()
			select {
			case <-sent:
				fmt.Fprint(w, "event: message\ndata: {\"id\":1}\n\n")
			case <-r.Context().Done():
			}
		}))
		u, _ := url.Parse(srv.URL)
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		reader, writer := io.Pipe()
		go func() { _, _ = fmt.Fprintln(writer, "{}") }()
		var out bytes.Buffer
		err := serveSSE(ctx, u, map[string]string{"Authorization": "ok"}, reader, &out)
		cancel()
		_ = reader.Close()
		srv.Close()
		if test == "/send" && (err != nil || !strings.Contains(out.String(), "id")) || test != "/send" && err == nil {
			t.Fatal(test, err, out.String())
		}
	}
}

func TestInstallerLifecycle(t *testing.T) {
	t.Setenv("AIE_DATA_DIR", t.TempDir())
	version := "1"
	corrupt := false
	get := func(url string) (io.ReadCloser, error) {
		payload := []byte("test" + version)
		if executable() == "agy" {
			var b bytes.Buffer
			gz := gzip.NewWriter(&b)
			tw := tar.NewWriter(gz)
			_ = tw.WriteHeader(&tar.Header{Name: "antigravity", Mode: 0700, Size: int64(len(payload))})
			_, _ = tw.Write(payload)
			_ = tw.Close()
			_ = gz.Close()
			payload = b.Bytes()
		}
		if strings.HasPrefix(url, manifestBase) {
			payload, _ = json.Marshal(release{version, "https://storage.googleapis.com/antigravity-public/antigravity-cli/test", fmt.Sprintf("%x", sha512.Sum512(payload))})
		} else if corrupt {
			payload = []byte("corrupt")
		}
		return io.NopCloser(bytes.NewReader(payload)), nil
	}
	if err := fetchCLI("", get); err != nil {
		t.Fatal(err)
	}
	old := managedCLI()
	version = "2"
	corrupt = true
	if err := fetchCLI("", get); err == nil || managedCLI() != old {
		t.Fatal("checksum mismatch accepted")
	}
	corrupt = false
	if err := fetchCLI("", get); err != nil || old == managedCLI() {
		t.Fatal(err)
	}
	if err := removeCLI(); err != nil || ManagedInstalled() {
		t.Fatal(err)
	}
}
