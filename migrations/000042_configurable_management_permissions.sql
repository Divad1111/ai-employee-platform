-- +goose Up
INSERT INTO permissions (id,code,description) VALUES
 (gen_random_uuid(),'mcp.manage','管理 MCP 服务及访问、导出角色（本人或全部）'),
 (gen_random_uuid(),'mcp.grant','管理外部 MCP 写入授权（全部资源）'),
 (gen_random_uuid(),'collector.grant','授予或撤销采集目标的应用身份读取权限（全部资源）'),
 (gen_random_uuid(),'user.grant','调整其他用户的角色（需全局用户更新权限）')
ON CONFLICT (code) DO NOTHING;

-- Keep existing creators' management rights without making mcp.create an
-- enduring implicit grant. Never infer global management from create=ALL.
INSERT INTO role_permissions (role_id,permission_id,scope)
SELECT r.id, p.id, CASE WHEN r.name='ADMIN' THEN 'ALL' ELSE 'OWN' END
FROM roles r CROSS JOIN permissions p
WHERE p.code='mcp.manage' AND r.name<>'SUPER_ADMIN' AND (
 r.name='ADMIN' OR EXISTS (
  SELECT 1 FROM role_permissions rp JOIN permissions c ON c.id=rp.permission_id
  WHERE rp.role_id=r.id AND c.code='mcp.create' AND rp.scope IN ('ALL','OWN','ASSIGNED')
 ) OR EXISTS (
  SELECT 1 FROM user_roles ur JOIN mcp_servers s ON s.created_by=ur.user_id::text
  WHERE ur.role_id=r.id
 ))
ON CONFLICT DO NOTHING;

-- Preserve the previous ADMIN gates only where the prerequisites were active.
INSERT INTO role_permissions (role_id,permission_id,scope)
SELECT r.id,p.id,'ALL' FROM roles r CROSS JOIN permissions p
WHERE r.name='ADMIN' AND p.code IN ('mcp.grant','collector.grant')
AND EXISTS (SELECT 1 FROM role_permissions rp JOIN permissions c ON c.id=rp.permission_id
 WHERE rp.role_id=r.id AND c.code='user.update' AND rp.scope='ALL')
AND (p.code='mcp.grant' OR EXISTS (
 SELECT 1 FROM role_permissions rp JOIN permissions c ON c.id=rp.permission_id
 WHERE rp.role_id=r.id AND c.code='workflow.write' AND rp.scope='ALL'))
ON CONFLICT DO NOTHING;

-- user.grant is opt-in. Existing explicit NONE entries, including backup
-- permissions, cannot be distinguished reliably from intentional revocations.
-- +goose Down
DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions
 WHERE code IN ('mcp.manage','mcp.grant','collector.grant','user.grant'));
DELETE FROM permissions WHERE code IN ('mcp.manage','mcp.grant','collector.grant','user.grant');
