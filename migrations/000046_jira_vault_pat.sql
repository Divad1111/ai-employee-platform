-- +goose Up
-- Canonical Jira HTTP credentials use the PAT default Authorization: Bearer.
-- Keep the vault references, ownership, status and unrelated metadata.
UPDATE credentials
SET auth_type = 'pat',
    metadata = metadata - 'header_name' - 'header_prefix',
    updated_at = now()
WHERE lower(btrim(provider)) = 'jira'
  AND auth_type IN ('api_key', 'bearer', 'pat')
  AND NOT (metadata ? 'env_name')
  AND (auth_type <> 'pat' OR metadata ?| ARRAY['header_name','header_prefix']);

-- +goose Down
-- Restore individual header overrides only from the pre-deployment backup.
SELECT 1;
