import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { apiGet, apiPut } from '../api/client'
import type { EmployeeMCPBinding } from '../api/mcp'
import './EmployeeWrites.css'

type Sender = 'bot' | 'owner'
type Status = {
  sender: Sender
  revision: string
  account_key: string
  name: string
  problem?: string
  changed?: boolean
}

type Props = { employeeId: string; employeeName: string; bindings: EmployeeMCPBinding[] }
const message = (e: unknown) => e instanceof Error ? e.message : '请求失败，请重试'

export function JobSender({ employeeId, employeeName, bindings }: Props) {
  const path = `/employees/${employeeId}/job-sender`
  const [status, setStatus] = useState<Status>()
  const [sender, setSender] = useState<Sender>('bot')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [saved, setSaved] = useState(false)
  const workflow = bindings.find(b => b.mcp_server_id === 'mcp-workflow')
  const tool = 'send_platform_feishu_message'
  const blocked = bindings.length > 0 && (!workflow?.enabled ||
    workflow.denied_tools?.some(t => t === '*' || t === tool) ||
    (!!workflow.allowed_tools?.length && !workflow.allowed_tools.some(t => t === '*' || t === tool)))

  useEffect(() => {
    let active = true
    apiGet<Status>(path).then(data => {
      if (active) { setStatus(data); setSender(data.sender) }
    }).catch(e => { if (active) setError(message(e)) })
    return () => { active = false }
  }, [path])

  async function save() {
    if (!status) return
    if (sender === 'owner' && !window.confirm(`允许「${employeeName}」用你的飞书账号${status.name ? '（' + status.name + '）' : ''}自动通知审核未通过的 SVN 提交人吗？\n\n包括定时和日历任务，无需逐条确认。给你的副本和其他消息仍由平台机器人发送。`)) return
    setBusy(true)
    setError('')
    try {
      const data = await apiPut<Status>(path, { sender, revision: status.revision, account_key: status.account_key })
      setStatus(data)
      setSaved(true)
    } catch (e) { setError(message(e)) } finally { setBusy(false) }
  }

  return <section className="employee-write" aria-label="飞书任务私聊">
    <h2>飞书任务私聊</h2>
    <p className="muted">仅影响该员工通过 workflow-mcp 发送的审核失败通知。任务需明确要求通过飞书通知对应的 SVN 提交人。</p>
    {blocked && <p className="ew-warning">请启用 workflow-mcp 并允许 {tool}，否则任务无法发送私聊。</p>}
    {status && <>
      <div className="ew-actions">
        <label htmlFor="job-sender">审核失败通知发件人</label>
        <select className="select" id="job-sender" style={{ width: 'auto', maxWidth: '100%' }}
          value={sender} disabled={busy} onChange={e => { setSender(e.target.value as Sender); setSaved(false); setError('') }}>
          <option value="bot">平台机器人</option>
          <option value="owner" disabled={!!status.problem}>我的飞书账号{status.name && '（' + status.name + '）'}</option>
        </select>
        <button type="button" className="btn-primary" onClick={save}
          disabled={busy || (sender === status.sender && !status.changed) || (sender === 'owner' && !!status.problem)}>保存发件人</button>
        {saved && <span role="status" className="ok-msg">已保存，新任务生效</span>}
      </div>
      {status.problem && <p className="muted">{status.problem} <Link to="/profile">前往个人设置</Link></p>}
      {status.changed && <p className="ew-warning">飞书账号已更换。请核对当前账号并重新保存，否则个人发信将暂停。</p>}
      {sender === 'owner' && <p className="ew-warning">审核未通过时，以你的身份通知其他提交人。给你的副本及其他消息仍由平台机器人发送。个人授权失效时不会改用机器人代发。</p>}
    </>}
    {error && <p className="error" role="alert">{error}</p>}
  </section>
}
