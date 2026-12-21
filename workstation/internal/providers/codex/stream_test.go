package codex

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestLargeNotificationKeepsCodexTurnAndNextRPC(t *testing.T) {
	for _, method := range []string{"turn/diff/updated", "item/completed"} {
		t.Run(method, func(t *testing.T) {
			s := newAppServerSession("s", "unused", "", "")
			s.turnDone = make(chan struct{})
			rpc := make(chan rpcMsg, 1)
			s.pending[7] = rpc
			large := strings.Repeat("x", 5<<20)
			input := io.MultiReader(
				strings.NewReader(`{"method":"`+method+`","params":{"item":{"type":"fileChange","status":"completed"},"diff":"`),
				strings.NewReader(large),
				strings.NewReader(`"}}
{"method":"item/completed","params":{"item":{"type":"agentMessage","phase":"final_answer","text":"finished"}}}
{"method":"turn/completed","params":{"turn":{"status":"completed"}}}
{"id":7,"result":{"ok":true}}
`))
			s.read(input)
			if s.turnErr != "" || s.reply.String() != "finished" {
				t.Fatalf("lost final result after large message: %q %q", s.turnErr, s.reply.String())
			}
			if method == "item/completed" && !s.toolCompleted {
				t.Fatal("large tool completion was discarded")
			}
			if got := <-rpc; got.Error != nil || got.ID != 7 {
				t.Fatal("lost RPC response after large notification")
			}
		})
	}
}

func TestCodexStreamReadErrorReportsCause(t *testing.T) {
	s := newAppServerSession("s", "unused", "", "")
	s.turnDone = make(chan struct{})
	s.read(iotest.ErrReader(errors.New("broken pipe")))
	if !strings.Contains(s.turnErr, "broken pipe") || s.Ready() {
		t.Fatalf("read failure did not preserve cause: %q", s.turnErr)
	}
}

func TestCumulativeDiffIsDrainedBeyondRPCMessageLimit(t *testing.T) {
	var chunks []io.Reader
	chunks = append(chunks, strings.NewReader(`{"jsonrpc":"2.0","method":"turn/diff/updated","params":{"diff":"`))
	chunk := strings.Repeat("x", 1<<20)
	for i := 0; i <= maxRPCMessage/len(chunk); i++ {
		chunks = append(chunks, strings.NewReader(chunk))
	}
	chunks = append(chunks, strings.NewReader("\"}}\r\n{\"id\":42}\n"))
	r := bufio.NewReaderSize(io.MultiReader(chunks...), 64*1024)
	if line, err := readRPCLine(r); err != nil || len(line) != 0 {
		t.Fatalf("diff: %d bytes, err=%v", len(line), err)
	}
	if line, err := readRPCLine(r); err != nil || strings.TrimSpace(string(line)) != `{"id":42}` {
		t.Fatalf("next message: %q, err=%v", line, err)
	}
}

func TestBrokenStreamPreservesSessionProcess(t *testing.T) {
	if os.Getenv("AEW_TEST_CODEX_PIPE") == "child" {
		time.Sleep(10 * time.Second)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestBrokenStreamPreservesSessionProcess$")
	cmd.Env = append(os.Environ(), "AEW_TEST_CODEX_PIPE=child")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := newAppServerSession("s", "unused", "", "")
	s.cmd = cmd
	s.read(iotest.ErrReader(errors.New("broken pipe")))
	if cmd.ProcessState != nil || s.cmd == nil {
		t.Fatal("reader killed active process")
	}
	s.stopWithReason("manual stop")
	if cmd.ProcessState == nil || cmd.ProcessState.Success() || s.cmd != nil {
		t.Fatal("lost stream left the session process running")
	}
}
