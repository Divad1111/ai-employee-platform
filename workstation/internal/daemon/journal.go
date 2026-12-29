package daemon

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	aiev1 "github.com/ai-employee-platform/gen/go/aie/v1"
	"github.com/ai-employee-platform/workstation/internal/providers/codex"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"
)

// One journal per registered workstation. Never replay events under another identity.
type journal struct{ *sql.DB }
type execution struct {
	AntigravityKey                    string
	Job, Employee, Session, Workspace string
	Started, Last                     time.Time
	Timeout                           int32
	Native                            codex.NativeRun
	Stopped                           bool
}

func openJournal(dir, ws string) (*journal, error) {
	name := filepath.Join(dir, "execution-"+uuid.NewSHA1(uuid.NameSpaceOID, []byte(ws)).String()+".db")
	f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	f.Close()
	db, err := sql.Open("sqlite", name)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA busy_timeout=5000;
 PRAGMA journal_mode=WAL;
 PRAGMA synchronous=FULL;
 CREATE TABLE IF NOT EXISTS runs(job TEXT PRIMARY KEY, employee TEXT, workspace TEXT, record BLOB, last INTEGER, result BLOB, synced INTEGER DEFAULT 0);
 CREATE TABLE IF NOT EXISTS stops(job TEXT PRIMARY KEY, created INTEGER DEFAULT (unixepoch()));
 DELETE FROM stops WHERE created < unixepoch()-30*86400;
 CREATE TABLE IF NOT EXISTS pending(seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT UNIQUE, job TEXT, terminal INTEGER, event BLOB);
 DELETE FROM runs WHERE synced=1 AND last < unixepoch()-30*86400;`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &journal{db}, nil
}

func (j *journal) begin(r execution) (bool, error) {
	b, _ := json.Marshal(r)
	res, err := j.Exec(`INSERT OR IGNORE INTO runs(job,employee,workspace,record,last)
 SELECT ?,?,?,?,? WHERE NOT EXISTS(SELECT 1 FROM runs WHERE result IS NULL AND (employee=? OR (workspace<>'' AND workspace=? COLLATE NOCASE)))`, r.Job, r.Employee, r.Workspace, b, r.Started.Unix(), r.Employee, r.Workspace)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return true, nil
	}
	var found int
	if err := j.QueryRow("SELECT 1 FROM runs WHERE job=?", r.Job).Scan(&found); err == sql.ErrNoRows {
		return false, fmt.Errorf("该员工或工作区有尚未核实结果的执行记录")
	} else {
		return false, err
	}
}
func (j *journal) save(r execution) error {
	b, _ := json.Marshal(r)
	_, err := j.Exec("UPDATE runs SET record=? WHERE job=? AND result IS NULL", b, r.Job)
	return err
}
func (j *journal) active() ([]execution, error) {
	rows, err := j.Query("SELECT record,last,job IN (SELECT job FROM stops) FROM runs WHERE result IS NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []execution
	for rows.Next() {
		var r execution
		var b []byte
		var last int64
		var stopped bool
		if err := rows.Scan(&b, &last, &stopped); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		r.Last = time.Unix(last, 0)
		r.Stopped = stopped
		list = append(list, r)
	}
	return list, rows.Err()
}

// Sequence follows commit order even with multiple producers. Result and event
// must survive the same crash, including after Send and before EventAck.
func (j *journal) Enqueue(ev *aiev1.Event) (err error) {
	defer func() {
		if err != nil {
			fmt.Fprintf(os.Stderr, "工作站事件落盘失败 job=%s: %v\n", ev.JobId, err)
		}
	}()
	tx, err := j.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	terminal := ev.Type == aiev1.EventType_EVENT_TYPE_JOB_SUCCESS || ev.Type == aiev1.EventType_EVENT_TYPE_JOB_FAILED
	if terminal {
		var payload map[string]string
		if json.Unmarshal([]byte(ev.PayloadJson), &payload) == nil && payload != nil && payload["completed_at"] == "" {
			payload["completed_at"] = time.Now().UTC().Format(time.RFC3339Nano)
			raw, _ := json.Marshal(payload)
			ev.PayloadJson = string(raw)
		}
	}
	b, err := proto.Marshal(ev)
	if err != nil {
		return err
	}
	if terminal {
		if _, err = tx.Exec("UPDATE runs SET result=?,last=?,synced=0 WHERE job=? AND result IS NULL", b, time.Now().Unix(), ev.JobId); err != nil {
			return err
		}
	} else if ev.Type == aiev1.EventType_EVENT_TYPE_JOB_PROGRESS {
		var p struct{ Kind string }
		_ = json.Unmarshal([]byte(ev.PayloadJson), &p)
		if p.Kind == "agent_activity" || p.Kind == "agent_delta" {
			if _, err = tx.Exec("UPDATE runs SET last=? WHERE job=? AND result IS NULL", time.Now().Unix(), ev.JobId); err != nil {
				return err
			}
		}
	}
	if _, err = tx.Exec("INSERT OR IGNORE INTO pending(id,job,terminal,event) VALUES(?,?,?,?)", ev.EventId, ev.JobId, terminal, b); err != nil {
		return err
	}
	return tx.Commit()
}
func (j *journal) ListPending(limit int) ([]*aiev1.Event, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := j.Query("SELECT seq,event FROM pending ORDER BY seq LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []*aiev1.Event
	for rows.Next() {
		var b []byte
		var seq uint64
		if err := rows.Scan(&seq, &b); err != nil {
			return nil, err
		}
		ev := new(aiev1.Event)
		if err := proto.Unmarshal(b, ev); err != nil {
			return nil, err
		}
		// A single oversized result must not block every following event at
		// the default gRPC receive limit. Keep the full reply in the journal
		// and in the result artifact. The wire summary is explicitly labelled.
		if len(ev.PayloadJson) > 3<<20 && (ev.Type == aiev1.EventType_EVENT_TYPE_JOB_SUCCESS || ev.Type == aiev1.EventType_EVENT_TYPE_JOB_FAILED) {
			var fields map[string]string
			if err := json.Unmarshal([]byte(ev.PayloadJson), &fields); err != nil {
				return nil, err
			}
			for _, key := range []string{"reply", "evidence", "error", "message"} {
				if value := fields[key]; len(value) > 96<<10 {
					fields[key] = strings.ToValidUTF8(value[:96<<10], "") + "…（内容过长，已截取摘要）"
					fields["truncated"] = "true"
				}
			}
			payload, _ := json.Marshal(fields)
			ev.PayloadJson = string(payload)
		}
		ev.Meta.Sequence = seq
		events = append(events, ev)
	}
	return events, rows.Err()
}
func (j *journal) MarkSent(id string) error {
	tx, err := j.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE runs SET synced=1 WHERE job IN (SELECT job FROM pending WHERE id=? AND terminal=1)", id); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM pending WHERE id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}
