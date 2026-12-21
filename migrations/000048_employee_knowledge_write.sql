-- +goose Up
CREATE TABLE employee_knowledge_writes (
    employee_id TEXT NOT NULL REFERENCES employees(id) ON DELETE CASCADE,
    doc_id TEXT NOT NULL REFERENCES knowledge_docs(id) ON DELETE CASCADE,
    path TEXT NOT NULL,
    PRIMARY KEY(employee_id, doc_id)
);

CREATE TABLE employee_knowledge_events (
    id BIGSERIAL PRIMARY KEY,
    employee_id TEXT NOT NULL,
    doc_id TEXT NOT NULL,
    path TEXT NOT NULL,
    actor TEXT NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('grant','revoke','update','restore')),
    old_version TEXT NOT NULL DEFAULT '',
    new_version TEXT NOT NULL DEFAULT '',
    previous JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX employee_knowledge_history ON employee_knowledge_events(employee_id, id DESC);

-- +goose Down
DROP TABLE employee_knowledge_events;
DROP TABLE employee_knowledge_writes;
