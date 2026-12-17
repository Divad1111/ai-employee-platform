-- +goose Up
ALTER TABLE task_conversations ADD COLUMN card_expired BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE task_conversations DROP COLUMN card_expired;
