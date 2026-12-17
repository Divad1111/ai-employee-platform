import { useEffect, useRef, useState, type FormEvent } from 'react'
import { apiDelete, apiPost, apiPut } from '../api/client'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { usePerm } from '../stores/permissions'

export type FeishuBinding = {
  employee_id: string
  owner_user_id: string
  verified: boolean
  feishu_open_id: string
  feishu_bot_alias: string
  chat_id: string
}

const bindingsPath = '/integrations/feishu/bindings'

export function EmployeeFeishuBinding({ employee, binding, onChange }: {
  employee: { id: string; name: string; owner_user_id: string }
  binding: FeishuBinding | null
  onChange: (next: FeishuBinding | null) => void
}) {
  const { ready, user, canAll } = usePerm()
  const editable = ready && (canAll('employee.write') || (!!user?.id && employee.owner_user_id === user.id))
  const confirmed = binding?.verified && binding.owner_user_id === employee.owner_user_id
  const panel = useRef<HTMLDivElement>(null)
  const [editing, setEditing] = useState(false)
  const [removing, setRemoving] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [message, setMessage] = useState('')

  useEffect(() => {
    if (window.location.hash === '#feishu-bindings') panel.current?.scrollIntoView()
  }, [])

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const fields = new FormData(event.currentTarget)
    const body = {
      employee_id: employee.id,
      feishu_bot_alias: String(fields.get('alias') || '').trim().replace(/^@+/, '').trim(),
      feishu_open_id: String(fields.get('openId') || '').trim(),
      chat_id: String(fields.get('chatId') || '').trim(),
    }
    setMessage('')
    setError('')
    if (!body.feishu_bot_alias) return setError('请填写机器人别名')
    setBusy(true)
    try {
      const submit = binding ? apiPut : apiPost
      onChange(await submit<FeishuBinding>(bindingsPath, body))
      setEditing(false)
      setMessage('已保存飞书绑定')
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存绑定失败')
    } finally {
      setBusy(false)
    }
  }

  async function remove() {
    if (!binding) return
    setBusy(true)
    setError('')
    setMessage('')
    try {
      const query = new URLSearchParams({ employee_id: employee.id, feishu_bot_alias: binding.feishu_bot_alias })
      await apiDelete(`${bindingsPath}?${query}`)
      onChange(null)
      setMessage('已解除飞书绑定')
    } catch (err) {
      setError(err instanceof Error ? err.message : '解除绑定失败')
    } finally {
      setBusy(false)
      setRemoving(false)
    }
  }

  return (
    <div ref={panel} id="feishu-bindings" className="panel" style={{ scrollMarginTop: '5rem' }}>
      <div className="panel-header">
        <div>
          <h2>飞书协同绑定状态</h2>
          <p>{!binding ? '尚未绑定。为当前员工设置一个专属呼叫别名。'
            : !confirmed ? '此绑定需要重新确认，请检查飞书账号和允许的群聊后保存。'
            : !binding.feishu_open_id ? '已保存别名，补充飞书 OpenID 后才能从飞书发起任务。'
            : '已绑定飞书，可通过别名呼叫当前员工。'}</p>
        </div>
        {editable && !editing && (
          <div className="table-actions">
            <button type="button" className="btn-sm" onClick={() => { setMessage(''); setError(''); setEditing(true) }}>
              {binding ? '编辑绑定' : '绑定飞书'}
            </button>
            {binding && <button type="button" className="btn-ghost btn-sm" onClick={() => setRemoving(true)}>解除绑定</button>}
          </div>
        )}
      </div>
      {error && <div className="error" role="alert">{error}</div>}
      {message && <div className="ok-msg" role="status">{message}</div>}
      {editable && editing ? (
        <form className="stack-form" style={{ maxWidth: 'none', padding: 0 }} onSubmit={save}>
          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(min(100%, 220px), 1fr))', gap: '1rem' }}>
            <label>机器人别名
              <input name="alias" defaultValue={binding?.feishu_bot_alias} placeholder="例如 小智" required autoFocus disabled={busy} />
            </label>
            <label>飞书用户 OpenID
              <input name="openId" defaultValue={binding?.feishu_open_id} placeholder="ou_xxx" disabled={busy} />
            </label>
            <label>允许的群聊 Chat ID（可选）
              <input name="chatId" defaultValue={binding?.chat_id} placeholder="oc_xxx" disabled={busy} />
            </label>
          </div>
          <small className="muted">可在<a href="https://open.feishu.cn/api-explorer" target="_blank" rel="noreferrer">飞书 API 调试台</a>选择当前应用，复制个人 OpenID。群聊留空时仅允许私聊发起任务。首次 @ 机器人不会自动绑定。</small>
          <div className="table-actions" style={{ justifyContent: 'flex-start' }}>
            <button type="submit" disabled={busy}>{busy ? '保存中…' : '保存绑定'}</button>
            <button type="button" className="btn-ghost" disabled={busy} onClick={() => { setEditing(false); setError('') }}>取消</button>
          </div>
        </form>
      ) : binding && (
        <div style={{ display: 'flex', gap: '1rem', flexWrap: 'wrap', fontSize: '0.875rem', overflowWrap: 'anywhere' }}>
          <strong className="badge badge-ok">@{binding.feishu_bot_alias}</strong>
          <span>飞书 OpenID　<code>{binding.feishu_open_id || '未填写'}</code></span>
          <span>群聊 Chat ID　<code>{binding.chat_id || '未设置'}</code></span>
        </div>
      )}
      <ConfirmDialog
        open={removing}
        title="解除飞书绑定？"
        description="解除后将无法通过此别名呼叫该员工。"
        targetLabel={`${employee.name}（@${binding?.feishu_bot_alias}）`}
        confirmText="确认解除"
        busy={busy}
        onCancel={() => !busy && setRemoving(false)}
        onConfirm={() => void remove()}
      />
    </div>
  )
}
