package workflowmcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Lock the employee first to serialize grants and writes, then re-read the
// current workflow references inside the same transaction as the write.
func knowledgeScopeTx(ctx context.Context, tx *sql.Tx, employee string, lock bool) (*Scope, error) {
	query := "SELECT id FROM employees WHERE id=$1"
	if lock {
		query += " FOR UPDATE"
	}
	var id string
	if err := tx.QueryRowContext(ctx, query, employee).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	query = `SELECT w.knowledge_refs FROM employee_workflows g JOIN workflows w ON w.id=g.workflow_id WHERE g.employee_id=$1`
	if lock {
		query += " FOR SHARE OF g,w"
	}
	rows, err := tx.QueryContext(ctx, query, employee)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scope := &Scope{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var refs []string
		if err := json.Unmarshal(raw, &refs); err != nil {
			return nil, err
		}
		for _, ref := range refs {
			if ref == "*" {
				scope.AllKnowledge = true
			}
			scope.KnowledgePrefixes = append(scope.KnowledgePrefixes, ref)
		}
	}
	return scope, rows.Err()
}

func insertKnowledgeEvent(ctx context.Context, tx *sql.Tx, e KnowledgeEvent) error {
	var previous any
	if e.Previous != nil {
		raw, err := json.Marshal(e.Previous)
		if err != nil {
			return err
		}
		previous = string(raw)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO employee_knowledge_events
 (employee_id,doc_id,path,actor,action,old_version,new_version,previous,created_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`, e.EmployeeID, e.DocID, e.Path, e.Actor, e.Action, e.OldVersion, e.NewVersion, previous, e.CreatedAt)
	return err
}

func (s *PostgresStore) KnowledgeAccess(ctx context.Context, employee string, c *AccessChange) (*AccessView, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	scope, err := knowledgeScopeTx(ctx, tx, employee, c != nil)
	if err != nil {
		return nil, err
	}
	query := `SELECT d.id,d.path,d.title,d.version,g.path FROM knowledge_docs d
 LEFT JOIN employee_knowledge_writes g ON g.doc_id=d.id AND g.employee_id=$1 ORDER BY d.id`
	if c != nil {
		query += " FOR SHARE OF d"
	}
	rows, err := tx.QueryContext(ctx, query, employee)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grants := map[string]string{}
	var docs []*KnowledgeDoc
	for rows.Next() {
		d := new(KnowledgeDoc)
		var grant sql.NullString
		if err := rows.Scan(&d.ID, &d.Path, &d.Title, &d.Version, &grant); err != nil {
			return nil, err
		}
		if grant.Valid {
			grants[d.ID] = grant.String
		}
		docs = append(docs, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	view := accessView(scope, docs, grants)
	if c == nil {
		return view, nil
	}
	events, err := view.changes(employee, c)
	if err != nil {
		return nil, err
	}
	for _, e := range events {
		if e.Action == "grant" {
			_, err = tx.ExecContext(ctx, "INSERT INTO employee_knowledge_writes(employee_id,doc_id,path) VALUES ($1,$2,$3)", employee, e.DocID, e.Path)
			grants[e.DocID] = e.Path
		} else {
			_, err = tx.ExecContext(ctx, "DELETE FROM employee_knowledge_writes WHERE employee_id=$1 AND doc_id=$2", employee, e.DocID)
			delete(grants, e.DocID)
		}
		if err != nil {
			return nil, err
		}
		if err := insertKnowledgeEvent(ctx, tx, e); err != nil {
			return nil, err
		}
	}
	return accessView(scope, docs, grants), tx.Commit()
}

func (s *PostgresStore) KnowledgeHistory(ctx context.Context, employee string, before int64) ([]KnowledgeEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,employee_id,doc_id,path,actor,action,old_version,new_version,created_at
 FROM employee_knowledge_events WHERE employee_id=$1 AND ($2::bigint=0 OR id<$2) ORDER BY id DESC LIMIT 50`, employee, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []KnowledgeEvent{}
	for rows.Next() {
		var e KnowledgeEvent
		if err := rows.Scan(&e.ID, &e.EmployeeID, &e.DocID, &e.Path, &e.Actor, &e.Action, &e.OldVersion, &e.NewVersion, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CommitKnowledgeEdit(ctx context.Context, edit KnowledgeEdit) (*KnowledgeDoc, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	scope, err := knowledgeScopeTx(ctx, tx, edit.EmployeeID, true)
	if err != nil {
		return nil, err
	}
	doc, err := scanKnowledge(tx.QueryRowContext(ctx, `SELECT id,path,namespace,title,source,content,metadata,aliases,version,created_at,updated_at
 FROM knowledge_docs WHERE path=$1 FOR UPDATE`, edit.Path))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	if !canReadDoc(scope, doc) {
		return nil, ErrUnauthorized
	}
	var previous *KnowledgeDoc
	if edit.RestoreID != 0 {
		var raw []byte
		err = tx.QueryRowContext(ctx, `SELECT previous FROM employee_knowledge_events
 WHERE id=$1 AND employee_id=$2 AND doc_id=$3 AND previous IS NOT NULL`, edit.RestoreID, edit.EmployeeID, doc.ID).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &previous); err != nil {
			return nil, err
		}
	} else {
		var allowed bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM employee_knowledge_writes WHERE employee_id=$1 AND doc_id=$2 AND path=$3)`, edit.EmployeeID, doc.ID, doc.Path).Scan(&allowed)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, ErrUnauthorized
		}
	}
	next, e, err := buildEdit(doc, edit, previous)
	if err != nil {
		return nil, err
	}
	meta, err := json.Marshal(next.Metadata)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE knowledge_docs SET content=$2,metadata=$3,version=$4,updated_at=$5 WHERE id=$1`, doc.ID, next.Content, string(meta), next.Version, next.UpdatedAt); err != nil {
		return nil, err
	}
	if err := replaceChunksTx(ctx, tx, doc.ID, ChunkKnowledge(next)); err != nil {
		return nil, err
	}
	if err := insertKnowledgeEvent(ctx, tx, e); err != nil {
		return nil, err
	}
	return next, tx.Commit()
}
