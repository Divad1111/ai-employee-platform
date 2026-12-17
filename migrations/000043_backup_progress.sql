-- +goose Up
ALTER TABLE backup_runs ADD COLUMN progress JSONB;

-- The built-in LOCAL adapter already defaults to /data/backups. Remove only
-- migration 21's literal seed, without enabling it or touching user config.
UPDATE backup_destinations SET config_encrypted = ''
WHERE id = 'dest-local-default' AND type = 'LOCAL'
  AND config_encrypted = '{"path": "/data/backups"}';

-- +goose Down
ALTER TABLE backup_runs DROP COLUMN progress;
