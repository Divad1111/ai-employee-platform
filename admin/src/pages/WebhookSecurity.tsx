import type { Automation, WebhookDelivery, WebhookField, WebhookSecurity } from '../api/automation'

export function policyOf(rule?: Automation): WebhookSecurity {
  const p = rule?.trigger_config.security as Partial<WebhookSecurity> | undefined
  return {
    execution: p?.execution || 'restricted', on_risk: p?.on_risk || 'block',
    max_kb: p?.max_kb || 64, max_chars: p?.max_chars || 2000, fields: p?.fields ?? [],
  }
}

const actions: Record<string, string> = {
  block: '拦截', review: '人工审核', log: '仅记录', allow: '允许', approved: '已批准', rejected: '已拒绝',
}

export function PolicyEditor({ value, onChange, busy }: {
  value: WebhookSecurity; onChange: (value: WebhookSecurity) => void; busy: boolean
}) {
  const change = (patch: Partial<WebhookSecurity>) => onChange({ ...value, ...patch })
  const fields = value.fields
  const patchField = (index: number, patch: Partial<WebhookField>) =>
    change({ fields: fields.map((f, i) => index === i ? { ...f, ...patch } : f) })
  return (
    <details className="auto-policy">
      <summary>安全策略 · {value.execution === 'trusted' ? '无需审批' : value.execution === 'review' ? '逐单审核' : '受限执行'} · 风险{actions[value.on_risk]}</summary>
      <fieldset disabled={busy}>
        <label>执行权限
          <select value={value.execution} onChange={e => change({ execution: e.target.value })}>
            <option value="restricted">受限执行 · Codex 只读</option>
            <option value="review">逐单审核 · 批准后按员工权限执行</option>
            <option value="trusted">无需审批 · 按员工权限自动执行</option>
          </select>
        </label>
        <small className="muted">{value.execution === 'restricted'
          ? '仅支持升级后的 Codex 工作站。使用独立会话，禁用平台工具和工作流。无法确认限制时停止执行。'
          : value.execution === 'trusted'
            ? '仅用于可信来源。通过安全检查后自动创建任务，测试投递也会执行。可修改文件、运行命令或调用工具。工具自身的审批仍然生效。'
            : '待审核投递会私发给规则创建人绑定的飞书账号。可在飞书或平台确认，批准后按员工权限执行。'}</small>
        {value.on_risk === 'review' && value.execution !== 'review' && <small>命中风险规则时暂停执行，并向规则创建人发送飞书审批。</small>}
        {value.execution === 'trusted' && value.on_risk === 'log' && <small role="alert" className="auto-failure">仅记录会让高风险投递也自动执行。建议选择直接拦截。</small>}
        <label>命中注入风险时
          <select value={value.on_risk} onChange={e => change({ on_risk: e.target.value })}>
            <option value="block">直接拦截</option>
            <option value="review">人工审核</option>
            <option value="log">仅记录，遵循执行权限</option>
          </select>
        </label>
        <div className="auto-policy-grid">
          <label>请求上限 (KiB)<input type="number" min={1} max={1024} required value={value.max_kb || ''}
            onChange={e => change({ max_kb: Number(e.target.value) })} /></label>
          <label>单字段字符上限<input type="number" min={1} max={65536} required value={value.max_chars || ''}
            onChange={e => change({ max_chars: Number(e.target.value) })} /></label>
        </div>
        <strong>字段白名单 · {fields.length}</strong>
        <small className="muted">添加后仅保留声明的字段。使用 user.name 或 items[].name 匹配嵌套字段和数组。未配置时保留全部字段。</small>
        {fields.map((f, i) => <div key={i} className="auto-policy-row">
          <label>字段路径<input required placeholder="例如 order_id" value={f.path} onChange={e => patchField(i, { path: e.target.value })} /></label>
          <div className="auto-policy-grid">
            <label>类型<select value={f.type} onChange={e => patchField(i, { type: e.target.value, values: undefined, limit: undefined })}>
              <option value="text">文本</option><option value="id">编号</option><option value="number">数字</option>
              <option value="boolean">布尔值</option><option value="enum">枚举</option>
            </select></label>
            {['text', 'id'].includes(f.type) && <label>字符上限<input type="number" min={1} max={value.max_chars} placeholder={String(value.max_chars)}
              value={f.limit || ''} onChange={e => patchField(i, { limit: Number(e.target.value) || undefined })} /></label>}
          </div>
          {f.type === 'enum' && <label>枚举值（逗号分隔）<input required value={f.values?.join(',') ?? ''}
            onChange={e => patchField(i, { values: e.target.value.split(/[,，]/) })} /></label>}
          <div className="auto-variable-actions">
            <label className="check-row"><input type="checkbox" checked={!!f.required} onChange={e => patchField(i, { required: e.target.checked })} />必填</label>
            <button type="button" className="btn-ghost btn-sm" onClick={() => change({ fields: fields.filter((_, n) => i !== n) })}>移除字段</button>
          </div>
        </div>)}
        <button type="button" className="btn-ghost btn-sm" disabled={fields.length >= 100}
          onClick={() => change({ fields: [...fields, { path: '', type: 'text', required: true }] })}>添加字段</button>
      </fieldset>
    </details>
  )
}

export function SecurityResult({ check }: Pick<WebhookDelivery, 'check'>) {
  if (!check) return null
  return <div className="auto-security-result" role="status">
    <strong className={check.risk === 'low' ? '' : 'auto-failure'}>
      {check.risk === 'high' ? '高风险' : check.risk === 'low' ? '未命中风险规则' : '校验失败'} · {actions[check.decision]}
    </strong>
    {check.reasons?.length ? <div>{check.reasons.join('、')}</div> : null}
    <div>{check.execution === 'trusted' ? '无需审批 · 按员工权限自动执行' : check.execution === 'review' ? '逐单审核 · 批准后使用员工权限' : 'Codex 受限执行'} · 风险{actions[check.on_risk]}</div>
    <div>字段校验{check.validation === 'passed' ? '通过' : '失败'} · 已过滤 {check.filtered} 个字段</div>
    {check.reviewer && <div>审核人 {check.reviewer}</div>}
  </div>
}
