package antigravity

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ai-employee-platform/workstation/internal/providers"
)

func TestModelsFormats(t *testing.T) {
	for _, raw := range []string{
		"Available models:\r\n\x1b[32mgemini-test\x1b[0m\tGemini Test\r\ngemini-test duplicate\r\n - claude-test   Claude Test",
		`{"models":[{"id":"gemini-test","display_name":"Gemini Test"},{"id":"claude-test","name":"Claude Test"}]}`,
		`[{"id":"gemini-test","displayName":"Gemini Test"},{"id":"claude-test","label":"Claude Test"}]`,
	} {
		got := parseModels(raw)
		if len(got) != 2 || got[0].ID != "gemini-test" || got[0].Label != "Gemini Test" || got[1].Label != "Claude Test" {
			t.Fatalf("%q => %+v", raw, got)
		}
	}
	for _, raw := range []string{"", "Error: login required", "Please sign in", "https://example.test/account", "[]", "Model ID  Display Name", "--unexpected"} {
		if len(parseModels(raw)) != 0 {
			t.Fatalf("unexpected model from %q", raw)
		}
	}
	if validModelID("--mode") || validModelID("model & bad") || validModelID("id\nextra") {
		t.Fatal("unsafe model accepted")
	}
}

func testCLI(t *testing.T, body string) *Provider {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX CLI fixture")
	}
	path := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	return NewProvider(nil, path)
}

func TestCLIModelAndContinuation(t *testing.T) {
	p := testCLI(t, `if [ "$1" = models ]; then printf 'gemini-test\tGemini Test\n'; exit 0; fi
[ "$1" = "--model" ] && [ "$2" = "gemini-test" ] || exit 2
shift 2
if [ -f first ]; then
  [ "$1" = "--conversation" ] && [ "$2" = "thread-123" ] || exit 3
  shift 2
else
  touch first
fi
if [ "$1" = "--input-format" ]; then
  [ "$2" = "stream-json" ] || exit 4
  read -r line
  if [ "${#line}" -gt 14000 ]; then
    printf '%s\n' '{"event":"result","result":{"conversation_id":"thread-123","status":"SUCCESS","response":"long"}}'
  else
    printf '%s\n' '{"event":"result","result":{"conversation_id":"thread-123","status":"SUCCESS","response":"ok\n【任务结果】已完成：已回复"}}'
  fi
else
  exit 5
fi`)
	ctx := context.Background()
	models, err := p.ListModels(ctx)
	if err != nil || len(models) != 1 {
		t.Fatal(models, err)
	}
	dir := t.TempDir()
	sess, err := p.Start(ctx, providers.StartSpec{Model: models[0].ID, WorkspacePath: dir})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if s, err := sess.Send(ctx, []byte("hello")); err != nil || s != "ok" {
			t.Fatal(s, err)
		}
	}
	if s, err := sess.(*RealSession).runCLI(ctx, strings.Repeat("a", 15000)); err != nil || s != "long" {
		t.Fatal(s, err)
	}
}

func TestCLIErrorHandling(t *testing.T) {
	p := testCLI(t, `echo 'Login required private-value' >&2; exit 1`)
	if _, err := p.ListModels(context.Background()); !errors.Is(err, errLogin) || strings.Contains(err.Error(), "private-value") {
		t.Fatal(err)
	}
	p = testCLI(t, `echo '{"status":"ERROR","error":"invalid model selection"}'; exit 1`)
	s := NewRealSession("test", p.BinaryOverride, nil, t.TempDir())
	if _, err := s.runCLI(context.Background(), "prompt"); !errors.Is(err, errModel) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond*30)
	defer cancel()
	p = testCLI(t, "exec sleep 5")
	if _, err := p.ListModels(ctx); !errors.Is(err, errTimeout) {
		t.Fatal(err)
	}
}
