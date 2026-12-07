-- +goose Up
ALTER TABLE mcp_tokens ADD COLUMN never_expires BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE mcp_servers ADD COLUMN created_by TEXT NOT NULL DEFAULT '';
ALTER TABLE mcp_servers ADD COLUMN access_roles JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE mcp_servers ADD COLUMN export_roles JSONB NOT NULL DEFAULT '[]'::jsonb;

-- Existing registrations were shared. Preserve their availability on upgrade;
-- the column defaults above apply only to newly created private services.
UPDATE mcp_servers SET access_roles = '["*"]'::jsonb, export_roles = '["*"]'::jsonb;

-- Recover creators from creation audit records. Unattributed legacy services
-- can have their access roles managed by administrators.
UPDATE mcp_servers s SET created_by = a.actor_id
FROM (
    SELECT DISTINCT ON (metadata->>'mcp_server_id') metadata->>'mcp_server_id' AS server_id, actor_id
    FROM audit_logs WHERE action = 'mcp.server.create' AND result = 'success' AND actor_type = 'USER'
    ORDER BY metadata->>'mcp_server_id', created_at ASC, id ASC
) a
WHERE s.id = a.server_id AND s.server_type = 'custom';

INSERT INTO permissions (id, code, description)
VALUES (gen_random_uuid(), 'mcp.create', '新建 MCP 服务（默认仅本人）') ON CONFLICT (code) DO NOTHING;
INSERT INTO role_permissions (role_id, permission_id, scope)
SELECT r.id, p.id, 'ALL' FROM roles r CROSS JOIN permissions p
WHERE r.name IN ('ADMIN', 'USER') AND p.code = 'mcp.create'
ON CONFLICT (role_id, permission_id) DO NOTHING;

-- +goose Down
-- Revoke permanent delegations before dropping their explicit lifetime marker.
UPDATE mcp_tokens SET revoked_at = COALESCE(revoked_at, NOW()) WHERE never_expires = TRUE;
DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE code = 'mcp.create');
DELETE FROM permissions WHERE code = 'mcp.create';
ALTER TABLE mcp_servers DROP COLUMN export_roles, DROP COLUMN access_roles, DROP COLUMN created_by;
ALTER TABLE mcp_tokens DROP COLUMN never_expires;
