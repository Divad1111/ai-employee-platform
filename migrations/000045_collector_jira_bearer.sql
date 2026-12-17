-- +goose Up
-- Jira profiles store the account separately. Leave the encrypted reference,
-- identity, routing and all standalone MCP credentials intact.
UPDATE collector_records
SET body = jsonb_set(body, '{jira_auth}', '"bearer"'::jsonb, false), updated_at = now()
WHERE kind = 'profile' AND id = 'self' AND body->>'jira_auth' = 'basic';

-- +goose Down
-- Existing Bearer profiles cannot be distinguished after migration.
-- A selective rollback requires the pre-migration list of affected profiles.
SELECT 1;
