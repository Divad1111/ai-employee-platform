package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/workstation/internal/providers/codex"
)

func TestDurableJournalResumesUntilAck(t *testing.T) {
	dir := t.TempDir()
	j, err := openJournal(dir, "ws")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { j.Close() }()
	r := execution{Job: "job", Employee: "e", Workspace: "/repo", Started: time.Now()}
	if ok, err := j.begin(r); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := j.begin(r); ok || err != nil {
		t.Fatal("duplicate start", err)
	}
	for _, conflict := range []execution{{Job: "j2", Employee: "e"}, {Job: "j3", Workspace: "/repo"}} {
		if ok, err := j.begin(conflict); ok || err == nil {
			t.Fatal("concurrent start", conflict)
		}
	}
	r.Native = codex.NativeRun{Thread: "t", Turn: "turn", PID: 123, Stamp: "stamp"}
	if err := j.save(r); err != nil {
		t.Fatal(err)
	}
	d := Daemon{wsID: "ws", journal: j, Outbox: j}
	ev := d.newEvent("job", "s", "e", aiev1.EventType_EVENT_TYPE_JOB_PROGRESS, `{"kind":"agent_activity"}`)
	if err := j.Enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j, err = openJournal(dir, "ws")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := j.active()
	if err != nil || len(rows) != 1 || rows[0].Native != r.Native {
		t.Fatal(rows, err)
	}
	terminal := d.newEvent("job", "s", "e", aiev1.EventType_EVENT_TYPE_JOB_SUCCESS, `{"reply":"done"}`)
	if err := j.Enqueue(terminal); err != nil {
		t.Fatal(err)
	}
	pending, err := j.ListPending(0)
	if err != nil || len(pending) != 2 || pending[1].Meta.Sequence != pending[0].Meta.Sequence+1 {
		t.Fatal(pending, err)
	}
	if err := j.MarkSent(ev.EventId); err != nil {
		t.Fatal(err)
	}
	j.Close()
	j, err = openJournal(dir, "ws")
	if err != nil {
		t.Fatal(err)
	}
	pending, err = j.ListPending(0)
	if err != nil || len(pending) != 1 || pending[0].EventId != terminal.EventId {
		t.Fatal(pending, err)
	}
	if err := j.MarkSent(terminal.EventId); err != nil {
		t.Fatal(err)
	}
	var synced int
	if err := j.QueryRow("SELECT synced FROM runs WHERE job='job'").Scan(&synced); err != nil || synced != 1 {
		t.Fatal(synced, err)
	}
	if ok, err := j.begin(r); ok || err != nil {
		t.Fatal("completed job reran", err)
	}
	if pending, err := j.ListPending(0); err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
}

func TestOversizedReplyDoesNotBlockOutbox(t *testing.T) {
	j, err := openJournal(t.TempDir(), "ws")
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	d := Daemon{wsID: "ws", journal: j, Outbox: j}
	large := strings.Repeat("中文", 800000)
	b, _ := json.Marshal(map[string]string{"reply": large})
	if err := j.Enqueue(d.newEvent("job", "s", "e", aiev1.EventType_EVENT_TYPE_JOB_SUCCESS, string(b))); err != nil {
		t.Fatal(err)
	}
	if err := j.Enqueue(d.newEvent("next", "s", "e", aiev1.EventType_EVENT_TYPE_JOB_STARTED, "{}")); err != nil {
		t.Fatal(err)
	}
	pending, err := j.ListPending(0)
	if err != nil || len(pending) != 2 || len(pending[0].PayloadJson) > 3<<20 || !strings.Contains(pending[0].PayloadJson, "truncated") || pending[1].JobId != "next" {
		t.Fatal("oversize recovery", err)
	}
}

func TestRestartReconcilesWithoutAgent(t *testing.T) {
	dir := t.TempDir()
	j, err := openJournal(dir, "ws")
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	thread := "01a2837a-81b5-7d71-adc4-15cb659a244f"
	path := filepath.Join(dir, "rollout-test-"+thread+".jsonl")
	data := `{"type":"session_meta","payload":{"originator":"aew","id":"` + thread + `"}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"original"}}
{"timestamp":"2026-12-17T10:31:05Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"original","last_agent_message":"{\"status\":\"incomplete\",\"kind\":\"action\",\"reply\":\"draft only\",\"evidence\":\"offline\"}"}}
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	r := execution{Job: "job", Employee: "e", Session: "s", Started: time.Now(), Native: codex.NativeRun{Thread: thread, Path: path, Turn: "original"}}
	if ok, err := j.begin(r); !ok || err != nil {
		t.Fatal(err)
	}
	d := Daemon{wsID: "ws", journal: j, Outbox: j, jobCancels: make(map[string]context.CancelFunc)}
	d.monitorOriginal(context.Background(), r)
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		events, err := j.ListPending(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) < 3 {
			continue
		}
		var fields map[string]string
		if err := json.Unmarshal([]byte(events[2].PayloadJson), &fields); err != nil || fields["outcome"] != "BLOCKED" || fields["reply"] != "draft only" || fields["turn_id"] != "original" || fields["completed_at"] != "2026-12-17T10:31:05Z" {
			t.Fatal(fields, err)
		}
		return
	}
	t.Fatal("no recovered event")
}
