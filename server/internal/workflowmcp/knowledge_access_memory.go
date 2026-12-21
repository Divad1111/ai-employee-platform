package workflowmcp

import "context"

func (m *MemoryStore) knowledgeScopeLocked(employee string) *Scope {
	s := &Scope{}
	for id := range m.grants[employee] {
		if wf := m.workflows[id]; wf != nil {
			for _, ref := range wf.KnowledgeRefs {
				if ref == "*" {
					s.AllKnowledge = true
				}
				s.KnowledgePrefixes = append(s.KnowledgePrefixes, ref)
			}
		}
	}
	return s
}

func (m *MemoryStore) KnowledgeAccess(_ context.Context, employee string, c *AccessChange) (*AccessView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	scope := m.knowledgeScopeLocked(employee)
	var docs []*KnowledgeDoc
	for _, d := range m.knowledge {
		docs = append(docs, d)
	}
	grants := m.writes[employee]
	view := accessView(scope, docs, grants)
	if c == nil {
		return view, nil
	}
	events, err := view.changes(employee, c)
	if err != nil {
		return nil, err
	}
	if grants == nil {
		grants = map[string]string{}
		m.writes[employee] = grants
	}
	for _, e := range events {
		if e.Action == "grant" {
			grants[e.DocID] = e.Path
		} else {
			delete(grants, e.DocID)
		}
		e.ID = int64(len(m.history) + 1)
		m.history = append(m.history, e)
	}
	return accessView(scope, docs, grants), nil
}

func (m *MemoryStore) KnowledgeHistory(_ context.Context, employee string, before int64) ([]KnowledgeEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []KnowledgeEvent{}
	for i := len(m.history) - 1; i >= 0 && len(out) < 50; i-- {
		e := m.history[i]
		if e.EmployeeID == employee && (before == 0 || e.ID < before) {
			e.Previous = nil
			out = append(out, e)
		}
	}
	return out, nil
}

func (m *MemoryStore) CommitKnowledgeEdit(_ context.Context, edit KnowledgeEdit) (*KnowledgeDoc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var doc, old *KnowledgeDoc
	for _, d := range m.knowledge {
		if d.Path == edit.Path {
			doc = d
			break
		}
	}
	if doc == nil || !canReadDoc(m.knowledgeScopeLocked(edit.EmployeeID), doc) {
		return nil, ErrUnauthorized
	}
	if edit.RestoreID != 0 {
		if edit.RestoreID < 1 || edit.RestoreID > int64(len(m.history)) {
			return nil, ErrNotFound
		}
		e := m.history[edit.RestoreID-1]
		if e.EmployeeID != edit.EmployeeID || e.DocID != doc.ID {
			return nil, ErrUnauthorized
		}
		old = e.Previous
	} else if path, ok := m.writes[edit.EmployeeID][doc.ID]; !ok || path != doc.Path {
		return nil, ErrUnauthorized
	}
	next, e, err := buildEdit(doc, edit, old)
	if err != nil {
		return nil, err
	}
	e.ID = int64(len(m.history) + 1)
	m.knowledge[doc.ID] = next
	m.chunks[doc.ID] = ChunkKnowledge(next)
	m.history = append(m.history, e)
	cp := *next
	return &cp, nil
}
