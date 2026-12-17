-- +goose Up
-- 000039 assigned ALL to USER, while the in-memory default is OWN. Creating
-- an MCP service always assigns its ownership to the caller, never to others.
-- Preserve explicit NONE/ASSIGNED overrides and every administrator grant.
UPDATE role_permissions rp
SET scope = 'OWN'
FROM roles r, permissions p
WHERE rp.role_id = r.id AND rp.permission_id = p.id
  AND r.name = 'USER' AND p.code = 'mcp.create' AND rp.scope = 'ALL';

-- +goose Down
-- Keep the corrected least-privilege scope on rollback; no schema to revert.
SELECT 1;
