// Package artifactlocal Workstation 本地产物与待上传队列（断网保留）。
// 设计依据：设计文档 §63、§23。
package artifactlocal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/ai-employee-platform/gen/joboutput"
)

// Pending 待上传项。
type Pending struct {
	JobID     string `json:"job_id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	SHA256    string `json:"sha256"`
	LocalPath string `json:"local_path"`
	Uploaded  bool   `json:"uploaded"`
}

// Queue 本地队列；上传失败不删本地副本。
type Queue struct {
	mu    sync.Mutex
	root  string
	items []Pending
}

var safeNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,178}$`)

// New 创建并尝试加载 queue.json。
func New(root string) *Queue {
	_ = os.MkdirAll(filepath.Join(root, "artifacts"), 0o755)
	q := &Queue{root: root}
	q.load()
	return q
}

func (q *Queue) load() {
	b, err := os.ReadFile(filepath.Join(q.root, "artifacts", "queue.json"))
	if err != nil {
		return
	}
	var items []Pending
	if json.Unmarshal(b, &items) == nil {
		q.items = items
	}
}

// SanitizeName 与 Control Plane 同规则。
func SanitizeName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", os.ErrInvalid
	}
	if strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return "", os.ErrInvalid
	}
	base := filepath.Base(name)
	if base == "." || base == ".." || !utf8.ValidString(base) || !safeNameRe.MatchString(base) {
		return "", os.ErrInvalid
	}
	return base, nil
}

// Stage 写入本地并入队。
func (q *Queue) Stage(jobID, name, typ string, data []byte) (Pending, error) {
	safe := name
	if typ == joboutput.Type {
		if !joboutput.ValidName(name) {
			return Pending{}, os.ErrInvalid
		}
	} else {
		var err error
		safe, err = SanitizeName(name)
		if err != nil {
			return Pending{}, err
		}
	}
	if typ == "" {
		typ = "bin"
	}
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	q.mu.Lock()
	defer q.mu.Unlock()
	path := filepath.Join(q.root, "artifacts", sha+"_"+safe)
	if typ == joboutput.Type {
		id := sha256.Sum256([]byte(jobID + "\x00" + safe + "\x00" + sha))
		path = filepath.Join(q.root, "artifacts", "output-"+hex.EncodeToString(id[:]))
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return Pending{}, err
	}
	p := Pending{JobID: jobID, Name: safe, Type: typ, SHA256: sha, LocalPath: path}
	for _, item := range q.items {
		if item == p {
			return p, nil
		}
	}
	q.items = append(q.items, p)
	if err := q.persistLocked(); err != nil {
		return p, err
	}
	return p, nil
}

// Confirm just this job's file. Identical bytes may belong to another job.
func (q *Queue) MarkUploaded(p Pending) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.items {
		if q.items[i] != p {
			continue
		}
		if p.Type == joboutput.Type {
			q.items = append(q.items[:i], q.items[i+1:]...)
			if q.persistLocked() == nil {
				_ = os.Remove(p.LocalPath)
			}
			return
		}
		q.items[i].Uploaded = true
	}
	q.persistLocked()
}

// PendingUploads 未确认列表。
func (q *Queue) PendingUploads() []Pending {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []Pending
	for _, p := range q.items {
		if !p.Uploaded {
			out = append(out, p)
		}
	}
	return out
}

func (q *Queue) persistLocked() error {
	b, _ := json.Marshal(q.items)
	path := filepath.Join(q.root, "artifacts", "queue.json")
	if err := os.WriteFile(path+".tmp", b, 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}
