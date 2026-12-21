-- +goose Up
ALTER TABLE automations ADD COLUMN timeout_sec INTEGER NOT NULL DEFAULT 0 CHECK (timeout_sec >= 0);

-- +goose Down
ALTER TABLE automations DROP COLUMN timeout_sec;
