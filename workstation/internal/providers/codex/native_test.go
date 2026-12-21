package codex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecoveryMatchesExactThreadAndTurn(t *testing.T) {
	const thread = "01a2837a-81b5-7d71-adc4-15cb659a244f"
	path := filepath.Join(t.TempDir(), "rollout-test-"+thread+".jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	emit := func(typ string, p any) {
		if err := json.NewEncoder(file).Encode(map[string]any{"timestamp": "2026-12-17T10:31:05.747Z", "type": typ, "payload": p}); err != nil {
			t.Fatal(err)
		}
	}
	emit("session_meta", map[string]string{"originator": "aew", "id": thread})
	emit("event_msg", map[string]string{"type": "task_started", "turn_id": "previous"})
	emit("event_msg", map[string]string{"type": "task_complete", "turn_id": "previous", "last_agent_message": `{"status":"completed","kind":"reply","reply":"wrong","evidence":"ok"}`})
	emit("event_msg", map[string]string{"type": "task_started", "turn_id": "target"})
	emit("event_msg", map[string]any{"type": "token_count", "info": map[string]any{"total_token_usage": map[string]int{"total_tokens": 1000}, "last_token_usage": map[string]int{"input_tokens": 8, "output_tokens": 2, "total_tokens": 10}}})
	n := nativeReader{run: NativeRun{Thread: thread, Turn: "target", Path: path}}
	if got, err := n.scan(); got != nil || err != nil {
		t.Fatalf("mixed turn: %+v %v", got, err)
	}
	// Ignore a large private field and retry a partially written final record.
	if _, err := file.WriteString(`{"type":"response_item","payload":"` + strings.Repeat("x", 9<<20) + "\"}\n" + `{"timestamp":"2026-12-17T10:31:05.747Z",`); err != nil {
		t.Fatal(err)
	}
	if got, err := n.scan(); got != nil || err != nil {
		t.Fatalf("partial: %+v %v", got, err)
	}
	_, _ = file.WriteString(`"type":"event_msg","payload":{"type":"task_complete","turn_id":"target","last_agent_message":"{\"status\":\"incomplete\",\"kind\":\"action\",\"reply\":\"完成了草稿\",\"evidence\":\"ComLib 不可用\"}"}}` + "\n")
	result, err := n.scan()
	if err != nil || result == nil || result.Err == nil || !result.Blocked || result.Reply != "完成了草稿" || result.Evidence != "ComLib 不可用" || result.Usage.TotalTokens != 10 || result.Completed.Unix() != 1797503465 {
		t.Fatalf("bad result: %+v %v", result, err)
	}
	n = nativeReader{run: NativeRun{Thread: thread, Turn: "another", Path: path}}
	if got, err := n.scan(); got != nil || err != nil {
		t.Fatalf("wrong turn: %+v %v", got, err)
	}
}

func TestNativeActionRequiresProof(t *testing.T) {
	thread := "01a2837a-81b5-7d71-adc4-15cb659a244f"
	path := filepath.Join(t.TempDir(), "rollout-test-"+thread+".jsonl")
	for _, tc := range []struct {
		origin, tool string
		ok           bool
	}{{"aew", "failed", false}, {"aew", "completed", true}, {"other", "completed", false}} {
		data := `{"type":"session_meta","payload":{"id":"` + thread + `","originator":"` + tc.origin + `"}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn"}}
{"type":"event_msg","payload":{"type":"item_completed","turn_id":"turn","item":{"type":"CommandExecution","status":"` + tc.tool + `"}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn","last_agent_message":"{\"status\":\"completed\",\"kind\":\"action\",\"reply\":\"done\",\"evidence\":\"build passed\"}"}}
`
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		n := nativeReader{run: NativeRun{Thread: thread, Turn: "turn", Path: path}}
		result, err := n.scan()
		if ok := err == nil && result != nil && result.Err == nil; ok != tc.ok {
			t.Fatalf("case %+v: %+v %v", tc, result, err)
		}
	}
}

func TestMonitorPreservesOtherPIDAndRespectsCancel(t *testing.T) {
	r := NativeRun{PID: os.Getpid(), Stamp: "wrong-start-time"}
	if err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := WaitNative(ctx, r, nil); got.Err != context.Canceled {
		t.Fatal(got)
	}
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer stop()
	r.Stamp, _ = processStamp(r.PID, "")
	if got := WaitNative(ctx, r, nil); got.Err != context.DeadlineExceeded {
		t.Fatal(got)
	}
}
