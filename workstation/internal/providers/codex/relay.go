package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"
)

// Only enabled by the aew binary. The relay owns both native pipes, so
// losing the daemon does not send EOF to an executing Codex turn.
var RelayExecutable string

func RunRelay(bin string) error {
	signal.Ignore(syscall.SIGPIPE)
	cmd := exec.Command(bin, "app-server", "--listen", "stdio://")
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if _, err = fmt.Fprintln(os.Stdout, cmd.Process.Pid); err != nil {
		return err
	}
	var busy atomic.Bool
	var progress, deadline atomic.Int64
	progress.Store(time.Now().Unix())
	detached := make(chan struct{})
	go func() {
		defer close(detached)
		input := bufio.NewReader(os.Stdin)
		for {
			line, err := input.ReadBytes('\n')
			if err != nil {
				return
			}
			if bytes.HasPrefix(line, []byte(`{"aew_deadline_ms":`)) {
				var control struct {
					Deadline int64 `json:"aew_deadline_ms"`
				}
				if json.Unmarshal(line, &control) != nil {
					return
				}
				deadline.Store(control.Deadline)
				continue
			}
			if bytes.Contains(line, []byte(`"method":"turn/start"`)) {
				busy.Store(true)
				progress.Store(time.Now().Unix())
			}
			if _, err = in.Write(line); err != nil {
				return
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		reader := bufio.NewReaderSize(out, 64<<10)
		first, connected := true, true
		for {
			part, err := reader.ReadSlice('\n')
			if len(part) > 0 {
				progress.Store(time.Now().Unix())
				if connected {
					_, e := os.Stdout.Write(part)
					connected = e == nil
				}
				if first && (bytes.HasPrefix(part, []byte(`{"method":"turn/completed",`)) || bytes.HasPrefix(part, []byte(`{"jsonrpc":"2.0","method":"turn/completed",`))) {
					busy.Store(false)
				}
			}
			first = err != bufio.ErrBufferFull
			if err != nil && first {
				return
			}
		}
	}()
	select {
	case <-done:
		return nil
	case <-detached:
	}
	// Drain output without archiving private RPC bodies. Leave time for Codex
	// to flush the rollout, then retire only this session.
	for busy.Load() && time.Since(time.Unix(progress.Load(), 0)) < 30*time.Minute {
		if limit := deadline.Load(); limit > 0 && time.Now().UnixMilli() >= limit {
			break
		}
		select {
		case <-done:
			return nil
		case <-time.After(time.Second):
		}
	}
	_ = in.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
	return nil
}
