/**
 * RBAC / 配额相关中文展示文案
 */

export const SCOPE_OPTIONS = [
  { value: 'ALL', label: '全部资源 (ALL)' },
  { value: 'OWN', label: '仅本人 (OWN)' },
  { value: 'ASSIGNED', label: '已分配 (ASSIGNED)' },
  { value: 'NONE', label: '无权限 (NONE)' },
] as const

const globalOnly = new Set(['user.grant', 'mcp.grant', 'collector.grant', 'collector.source.update', 'collector.source.delete', 'user.create', 'user.delete', 'user.disable', 'role.update', 'role.create', 'role.delete'])

export function permissionScopes(code: string) {
  return SCOPE_OPTIONS.filter(({ value }) => {
    if (value === 'NONE' || value === 'ALL') return true
    if (globalOnly.has(code) || code.startsWith('backup.') || code.startsWith('infra.')) return false
    return code !== 'mcp.manage' || value === 'OWN'
  })
}

export const SCOPE_LABEL: Record<string, string> = {
  ALL: '全部资源',
  OWN: '仅本人',
  ASSIGNED: '已分配',
  NONE: '无权限',
}

export const RESOURCE_TYPE_OPTIONS = [
  { value: 'ROLE', label: '角色预设' },
  { value: 'USER', label: '用户（例外）' },
  { value: 'USER_BONUS', label: '用户（额外）' },
  { value: 'WORKSTATION', label: '工作站' },
  { value: 'DIGITAL_EMPLOYEE', label: '数字员工' },
] as const

export const RESOURCE_TYPE_LABEL: Record<string, string> = {
  ROLE: '角色预设',
  USER: '用户（例外）',
  USER_BONUS: '用户（额外）',
  WORKSTATION: '工作站',
  DIGITAL_EMPLOYEE: '数字员工',
}

export function roleDisplayName(name: string, description?: string) {
  if (description && description.trim()) return description
  const map: Record<string, string> = {
    SUPER_ADMIN: '超级管理员',
    ADMIN: '管理员',
    OPERATOR: '操作员',
    USER: '普通用户',
    VIEWER: '只读',
  }
  return map[name] || name

}

const PERM_DESCRIPTIONS: Record<string, string> = {
  'mcp.create': '新建 MCP 服务（默认仅本人；不自动授予其他服务访问或导出权）',
  'infra.read': '查看 PVE、软件和部署记录',
  'user.grant': '调整其他用户角色（还需 user.update 全部资源）',
  'mcp.manage': '管理 MCP 服务及访问、导出角色',
  'mcp.grant': '管理外部 MCP 写入授权及代管员工采集器授权',
  'collector.source.read': '查看公共采集源',
  'collector.source.create': '登记新公共采集源',
  'collector.source.update': '管理公共源周期与启停',
  'collector.source.delete': '删除无订阅的公共源',
  'collector.source.run': '触发采集',
  'collector.subscription.manage': '管理采集订阅及工作事项',
  'collector.rule.manage': '管理个人匹配规则',
  'collector.history.read': '查看采集、匹配与投递历史',
  'collector.grant': '管理采集目标的应用身份读取授权',
  'infra.manage': '管理 PVE、软件和更新策略',
  'infra.deploy': '创建虚拟机、部署与回滚软件',
  'infra.console': '登录主机 SSH 终端',
  'infra.credential': '管理与查看基础设施凭证',
  'backup.view': '查看备份策略、存储目标与记录',
  'backup.create': '手动执行系统备份',
  'backup.manage': '管理备份策略与调度设置',
  'backup.destination': '管理备份存储目标',
  'backup.verify': '校验备份文件完整性',
  'backup.delete': '删除备份历史产物',
  'backup.restore': '执行系统全量容灾恢复',
}

export function permLabel(code: string, description?: string) {
  if (description && description.trim() && description !== code) {
    return `${description}（${code}）`
  }
  if (PERM_DESCRIPTIONS[code]) {
    return `${PERM_DESCRIPTIONS[code]}（${code}）`
  }
  return code
}

