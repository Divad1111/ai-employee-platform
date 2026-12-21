package workflowmcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

type AccessItem struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Title    string `json:"title"`
	Version  string `json:"version"`
	Readable bool   `json:"readable"`
	Writable bool   `json:"writable"`
}
type AccessView struct {
	Items    []AccessItem `json:"items"`
	Revision string       `json:"revision"`
}
type AccessChange struct {
	IDs      []string `json:"ids"`
	Revision string   `json:"revision"`
	Actor    string   `json:"-"`
}
type KnowledgeEvent struct {
	ID         int64         `json:"id"`
	EmployeeID string        `json:"employee_id"`
	Actor      string        `json:"actor"`
	Action     string        `json:"action"`
	DocID      string        `json:"doc_id"`
	Path       string        `json:"path"`
	OldVersion string        `json:"old_version"`
	NewVersion string        `json:"new_version"`
	CreatedAt  time.Time     `json:"created_at"`
	Previous   *KnowledgeDoc `json:"-"`
}
type KnowledgeEdit struct {
	EmployeeID, Actor, Path, ExpectedVersion, Markdown string
	RestoreID                                          int64
}

func canReadDoc(scope *Scope, d *KnowledgeDoc) bool {
	return scope.InScopeKnowledge(d.ID) || scope.InScopeKnowledge(d.Path)
}

// A formerly granted document outside the workflow is visible only for revocation.
func accessView(scope *Scope, docs []*KnowledgeDoc, grants map[string]string) *AccessView {
	v := &AccessView{Items: []AccessItem{}}
	for _, d := range docs {
		path, granted := grants[d.ID]
		readable := canReadDoc(scope, d)
		if !granted && !readable {
			continue
		}
		item := AccessItem{ID: d.ID, Path: d.Path, Title: d.Title, Version: d.Version, Readable: readable, Writable: granted}
		if granted && (!readable || path != d.Path) {
			item.Path = path
			item.Title = "已失效的授权"
			item.Readable = false
			item.Version = ""
		}
		v.Items = append(v.Items, item)
	}
	sort.Slice(v.Items, func(i, j int) bool { return v.Items[i].Path < v.Items[j].Path })
	data, _ := json.Marshal(v.Items)
	v.Revision = fmt.Sprintf("%x", sha256.Sum256(data))
	return v
}

func (v *AccessView) changes(employee string, c *AccessChange) ([]KnowledgeEvent, error) {
	if c.Actor == "" || c.IDs == nil {
		return nil, ErrInvalidInput
	}
	if c.Revision != v.Revision {
		return nil, ErrConflict
	}
	selected := make(map[string]bool, len(c.IDs))
	for _, id := range c.IDs {
		if id == "" || selected[id] {
			return nil, ErrInvalidInput
		}
		selected[id] = true
	}
	var result []KnowledgeEvent
	for _, d := range v.Items {
		want := selected[d.ID]
		delete(selected, d.ID)
		if want && !d.Readable {
			return nil, ErrUnauthorized
		}
		if want == d.Writable {
			continue
		}
		action := "revoke"
		if want {
			action = "grant"
		}
		result = append(result, KnowledgeEvent{Actor: c.Actor, EmployeeID: employee, Action: action, DocID: d.ID, Path: d.Path, CreatedAt: time.Now().UTC()})
	}
	if len(selected) > 0 {
		return nil, ErrUnauthorized
	}
	return result, nil
}

func (s *Service) EditEmployeeKnowledge(ctx context.Context, employee, path, markdown, expected string) (*KnowledgeDoc, error) {
	if employee == "" || path == "" || strings.TrimSpace(markdown) == "" || expected == "" {
		return nil, fmt.Errorf("%w，请先读取文档并提供完整 path、content 和 expected_version", ErrInvalidInput)
	}
	return s.store.CommitKnowledgeEdit(ctx, KnowledgeEdit{EmployeeID: employee, Actor: employee, Path: path, Markdown: markdown, ExpectedVersion: expected})
}

// The stored identity, aliases, namespace and source are never controlled by
// an employee. Merge front matter so maintenance cursors can be recorded.
func buildEdit(current *KnowledgeDoc, edit KnowledgeEdit, previous *KnowledgeDoc) (*KnowledgeDoc, KnowledgeEvent, error) {
	var event KnowledgeEvent
	if current == nil || edit.Path != current.Path || edit.EmployeeID == "" || edit.Actor == "" {
		return nil, event, ErrUnauthorized
	}
	if current.Version != edit.ExpectedVersion || edit.ExpectedVersion == "" {
		return nil, event, fmt.Errorf("%w，文档已更新，请重新读取最新版本", ErrConflict)
	}
	next := *current
	action := "update"
	if edit.RestoreID != 0 {
		if previous == nil || previous.ID != current.ID || previous.Path != current.Path || !previous.CreatedAt.Equal(current.CreatedAt) {
			return nil, event, ErrConflict
		}
		next.Content, next.Metadata = previous.Content, previous.Metadata
		action = "restore"
	} else {
		parsed, err := ParseKnowledgeMD(edit.Path, edit.Markdown)
		if err != nil || strings.TrimSpace(parsed.Content) == "" {
			return nil, event, ErrInvalidInput
		}
		next.Content = parsed.Content
		next.Metadata = make(map[string]any)
		for k, v := range current.Metadata {
			next.Metadata[k] = v
		}
		for k, v := range parsed.Metadata {
			next.Metadata[k] = v
		}
	}
	next.Version = BumpVersion(current.Version, "patch")
	next.UpdatedAt = time.Now().UTC()
	event = KnowledgeEvent{Actor: edit.Actor, EmployeeID: edit.EmployeeID, Action: action, DocID: current.ID, Path: current.Path, OldVersion: current.Version, NewVersion: next.Version, CreatedAt: next.UpdatedAt, Previous: current}
	return &next, event, nil
}
