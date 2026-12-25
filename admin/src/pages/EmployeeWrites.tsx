import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { apiGet, apiPost, apiPut } from '../api/client'
import type { EmployeeMCPBinding } from '../api/mcp'
import './EmployeeWrites.css'

type Modes = Record<string, 'confirm' | 'direct'>
type Settings = {
  policy: { binding_id: string; revision: string; modes: Modes }
  tools: Record<string, string>
}
const group = (key: string) => {
  if (/sheet|bitable/.test(key)) return '表格'
  if (/message|card/.test(key)) return '消息'
  if (/doc|wiki/.test(key)) return '文档与知识库'
  return '日程、任务与审批'
}
const message = (e: unknown) => e instanceof Error ? e.message : '请求失败，请重试'

export function EmployeeWrites({ binding }: { binding: EmployeeMCPBinding }) {
  const path = `/employees/${binding.employee_id}/collector-writes`
  const [settings, setSettings] = useState<Settings>()
  const [modes, setModes] = useState<Modes>({})
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [saved, setSaved] = useState(false)
  function apply(data: Settings) {
    setSettings(data)
    setModes(data.policy.modes)
  }
  useEffect(() => {
    let active = true
    apiGet<Settings>(path).then(data => { if (active) apply(data) })
      .catch(e => { if (active) setError(message(e)) })
    return () => { active = false }
  }, [path])
  const direct = Object.values(modes).filter(mode => mode === 'direct').length
  async function save() {
    if (!settings) return
    const newlyDirect = Object.keys(modes).filter(k => modes[k] === 'direct' && settings.policy.modes[k] !== 'direct')
    if (newlyDirect.length && !window.confirm('以下操作将以员工所有者的身份直接执行，定时任务也无需逐次确认。\n\n' +
      newlyDirect.map(k => settings.tools[k]).join('、') + '\n\n确定授权吗？')) return
    setBusy(true)
    setError('')
    try {
      apply(await apiPut<Settings>(path, { ...settings.policy, modes }))
      setSaved(true)
    } catch (e) { setError(message(e)) } finally { setBusy(false) }
  }
  const change = (next: Modes) => { setSaved(false); setModes(next) }
  return <section className="employee-write" aria-label="采集器写权限">
    <div className="panel-header">
      <div>
        <h2>采集器写权限</h2>
        <p>仅作用于该员工。默认只读，删除与附件发送未开放。每次确认由所有者在飞书私聊或<Link to="/profile#pending-writes">个人设置</Link>处理。</p>
      </div>
      <span className="badge">{Object.keys(modes).length - direct} 项需确认 · {direct} 项直接执行</span>
    </div>
    {!binding.enabled && <p className="muted">采集器绑定已停用，授权暂不生效。</p>}
    {error && <p className="error" role="alert">{error}</p>}
    {settings && <>
      <div className="ew-groups">
        {['文档与知识库', '表格', '消息', '日程、任务与审批'].map(title =>
          <fieldset key={title} disabled={busy}>
            <legend>{title}</legend>
            {Object.entries(settings.tools).filter(([k]) => group(k) === title).map(([key, label]) => {
              const blocked = binding.denied_tools?.some(t => t === '*' || t === key) ||
                (!!binding.allowed_tools?.length && !binding.allowed_tools.some(t => t === '*' || t === key))
              return <label key={key} title={key}>
                <span>{label}{blocked && <small>（绑定限制）</small>}</span>
                <select className="select" aria-label={label} data-mode={modes[key] || 'off'} value={modes[key] || 'off'}
                  onChange={e => {
                    const next = { ...modes }
                    const value = e.target.value
                    if (value === 'direct' || value === 'confirm') next[key] = value
                    else delete next[key]
                    change(next)
                  }}>
                  <option value="off">禁止写入</option>
                  <option value="confirm" disabled={blocked}>每次确认</option>
                  <option value="direct" disabled={blocked}>直接执行</option>
                </select>
              </label>
            })}
          </fieldset>)}
      </div>
      {direct > 0 && <p className="ew-warning">直接执行会立即写入所有者有权访问的飞书资源，包含定时任务。请只为可信任务开启。</p>}
      <p className="muted">保存后从新任务生效，旧任务的写权限和未处理的确认申请将失效。</p>
      <div className="ew-actions">
        <button type="button" className="btn-primary" disabled={busy || modes === settings.policy.modes} onClick={save}>保存写权限</button>
        <button type="button" className="btn-ghost" disabled={busy || !Object.keys(modes).length} onClick={() => change({})}>全部设为只读</button>
        {saved && <span role="status" className="ok-msg">写权限已保存</span>}
      </div>
    </>}
  </section>
}

type Preview = {
  id: string; employee_name: string; employee_id: string; job_id: string
  label: string; tool: string; expires_at: string; arguments: Record<string, unknown>
}
const pending = '/collector/pending-writes'
export function PendingWrites() {
  const [rows, setRows] = useState<Preview[]>([])
  const [busy, setBusy] = useState(false)
  const [revision, setRevision] = useState(0)
  const [error, setError] = useState('')
  const [feedback, setFeedback] = useState('')
  useEffect(() => {
    if (window.location.hash === '#pending-writes') document.getElementById('pending-writes')?.scrollIntoView()
  }, [])
  useEffect(() => {
    let active = true
    const fetchRows = () => apiGet<{ items: Preview[] }>(pending).then(data => {
      if (active) { setRows(data.items || []); setError('') }
    }).catch(e => { if (active) setError(message(e)) })
    void fetchRows()
    const timer = window.setInterval(() => { if (!document.hidden) void fetchRows() }, 15000)
    return () => { active = false; clearInterval(timer) }
  }, [revision])
  async function decide(row: Preview, approve: boolean) {
    setBusy(true)
    setFeedback('')
    try {
      await apiPost(pending + '/' + row.id, { approve })
      setFeedback(row.label + (approve ? '已执行' : '已拒绝'))
      setRows(prev => prev.filter(item => item.id !== row.id))
    } catch (e) { setFeedback(message(e)) } finally { setBusy(false); setRevision(n => n + 1) }
  }
  return <section className="panel" id="pending-writes">
    <div className="panel-header">
      <div><h2>待确认写入</h2><p>核对员工、操作对象和内容后再确认。申请 5 分钟内有效，飞书和网页只执行一次。</p></div>
      <button className="btn-ghost btn-sm" type="button" disabled={busy} onClick={() => setRevision(n => n + 1)}>刷新</button>
    </div>
    {error && <p role="alert" className="error">{error}</p>}
    {feedback && <p role="status">{feedback}</p>}
    {!rows.length && !error && <p className="muted">暂无待处理申请</p>}
    {rows.map(row => <article key={row.id} className="ew-request">
      <strong>{row.employee_name} · {row.label}</strong>
      <p><Link to={'/jobs/' + row.job_id}>任务 {row.job_id}</Link> · {new Date(row.expires_at).toLocaleTimeString()} 到期</p>
      <pre>{JSON.stringify(row.arguments, null, 2)}</pre>
      <div className="ew-actions">
        <button type="button" className="btn-primary" disabled={busy || Date.parse(row.expires_at) <= Date.now()} onClick={() => decide(row, true)}>确认执行</button>
        <button type="button" className="btn-ghost" disabled={busy} onClick={() => decide(row, false)}>拒绝</button>
      </div>
    </article>)}
  </section>
}
