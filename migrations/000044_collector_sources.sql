-- +goose Up
INSERT INTO permissions (id,code,description) VALUES
 (gen_random_uuid(),'collector.source.read','查看公共采集源'),
 (gen_random_uuid(),'collector.source.create','登记新公共采集源'),
 (gen_random_uuid(),'collector.source.update','管理公共源周期与启停'),
 (gen_random_uuid(),'collector.source.delete','删除无订阅的公共源'),
 (gen_random_uuid(),'collector.source.run','触发采集'),
 (gen_random_uuid(),'collector.subscription.manage','管理采集订阅及工作事项'),
 (gen_random_uuid(),'collector.rule.manage','管理个人匹配规则'),
 (gen_random_uuid(),'collector.history.read','查看采集、匹配与投递历史')
ON CONFLICT (code) DO NOTHING;

INSERT INTO role_permissions (role_id,permission_id,scope)
SELECT r.id,p.id,CASE WHEN r.name='ADMIN' THEN 'ALL' ELSE 'OWN' END
FROM roles r CROSS JOIN permissions p
WHERE p.code IN ('collector.source.read','collector.source.create','collector.source.update','collector.source.delete','collector.source.run','collector.subscription.manage','collector.rule.manage','collector.history.read')
AND (r.name='ADMIN' OR (r.name IN ('USER','OPERATOR')
 AND p.code NOT IN ('collector.source.update','collector.source.delete'))
 OR (r.name='VIEWER' AND p.code IN ('collector.source.read','collector.history.read')))
ON CONFLICT DO NOTHING;

-- +goose Down
DELETE FROM role_permissions WHERE permission_id IN
 (SELECT id FROM permissions WHERE code IN ('collector.source.read','collector.source.create','collector.source.update','collector.source.delete','collector.source.run','collector.subscription.manage','collector.rule.manage','collector.history.read'));
DELETE FROM permissions WHERE code IN ('collector.source.read','collector.source.create','collector.source.update','collector.source.delete','collector.source.run','collector.subscription.manage','collector.rule.manage','collector.history.read');
