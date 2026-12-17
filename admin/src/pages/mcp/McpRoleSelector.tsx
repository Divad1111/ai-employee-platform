export type McpRole = { name: string; description: string }

export function McpRoleSelector({ title, roles, value, onChange }: {
  title: string; roles: McpRole[]; value: string[]; onChange: (roles: string[]) => void
}) {
  const all = value.includes('*')
  return <fieldset style={{ border: '1px solid var(--border-subtle)', borderRadius: 6, padding: 12, margin: '12px 0' }}>
    <legend>{title}</legend>
    <label style={{ display: 'block', marginBottom: 8 }}><input type="checkbox" checked={all} onChange={e => onChange(e.target.checked ? ['*'] : [])} /> 所有角色（含以后新增的角色）</label>
    <div style={{ display: 'flex', flexWrap: 'wrap', gap: 12 }}>
      {roles.map(role => <label key={role.name}><input type="checkbox" disabled={all} checked={all || value.includes(role.name)}
        onChange={e => onChange(e.target.checked ? [...value, role.name] : value.filter(v => v !== role.name))} /> {role.description || role.name} <small>({role.name})</small></label>)}
    </div>
    {!value.length && <p className="form-hint">仅具备该服务管理权限的用户</p>}
  </fieldset>
}

export function mcpRoleSummary(value: string[] | undefined, roles: McpRole[]) {
  if (value?.includes('*')) return '所有角色'
  if (!value?.length) return '仅具备该服务管理权限的用户'
  return value.map(name => roles.find(r => r.name === name)?.description || name).join('、')
}
