package codex

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// The test binary doubles as an isolated dummy app-server on all platforms.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "app-server" && os.Getenv("AEW_TEST_RELAY_BIN") != "" {
		input := bufio.NewReader(os.Stdin)
		if _, err := input.ReadString('\n'); err != nil {
			os.Exit(2)
		}
		fmt.Println(`{"method":"turn/started"}`)
		time.Sleep(100 * time.Millisecond)
		if _, err := os.Stdout.Write(make([]byte, 262144)); err != nil {
			os.Exit(3)
		}
		fmt.Println()
		closed := make(chan struct{})
		go func() { _, _ = input.ReadByte(); close(closed) }()
		select {
		case <-closed:
			os.Exit(4)
		case <-time.After(100 * time.Millisecond):
		}
		if os.WriteFile("proof", []byte("finished"), 0600) != nil {
			os.Exit(5)
		}
		fmt.Println(`{"method":"turn/completed","params":{"turn":{"status":"completed"}}}`)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestRelayKeepsOriginalTurnAliveAfterDaemonExit(t *testing.T) {
	if bin := os.Getenv("AEW_TEST_RELAY_BIN"); bin != "" {
		if err := RunRelay(bin); err != nil {
			t.Fatal(err)
		}
		return
	}
	dir := t.TempDir()
	bin := os.Args[0]
	cmd := exec.Command(os.Args[0], "-test.run=^TestRelayKeepsOriginalTurnAliveAfterDaemonExit$")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "AEW_TEST_RELAY_BIN="+bin)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	timer := time.AfterFunc(10*time.Second, func() { _ = cmd.Process.Kill() })
	defer timer.Stop()
	r := bufio.NewReader(out)
	if _, err := r.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(in, `{"method":"turn/start"}`)
	if _, err := r.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	_ = out.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "proof")); err != nil {
		t.Fatal(err)
	}
}
