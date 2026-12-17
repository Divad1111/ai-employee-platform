import { useEffect, useState } from 'react'
import { apiDelete, apiGet, apiPost } from '../api/client'
import { ConfirmDialog } from '../components/ConfirmDialog'

type Account = {
  source: 'direct' | 'collector' | ''
  open_id: string
  name: string
  available: boolean
  needs_rebind: boolean
}

const endpoint = '/auth/me/feishu'

export function PersonalFeishuAccount({ username, revision }: { username: string; revision: number }) {
  const [account, setAccount] = useState<Account | null>(null)
  const [busy, setBusy] = useState(false)
  const [confirm, setConfirm] = useState(false)
  const [error, setError] = useState('')
  const [message, setMessage] = useState(() =>
    new URLSearchParams(window.location.search).get('account') === 'cancelled' ? '已取消绑定，原有设置保持不变。' : '')

  useEffect(() => {
    let active = true
    setError('')
    setAccount(null)
    if (revision) setMessage('')
    apiGet<Account>(endpoint).then(value => {
      if (active) setAccount(value)
    }).catch(err => {
      if (active) setError(err.message)
    })
    return () => { active = false }
  }, [revision])

  useEffect(() => {
    if (window.location.hash === '#feishu-account') document.getElementById('feishu-account')?.scrollIntoView()
  }, [])

  async function bind() {
    setBusy(true)
    setError('')
    setMessage('')
    try {
      const { authorize_url } = await apiPost<{ authorize_url: string }>(endpoint + '/bind')
      window.location.assign(authorize_url)
    } catch (err) {
      setError(err instanceof Error ? err.message : '发起绑定失败')
      setBusy(false)
    }
  }

  async function unbind() {
    setBusy(true)
    setError('')
    setMessage('')
    try {
      const next = await apiDelete<Account>(endpoint)
      setAccount(next)
      setMessage(next.source === 'collector' ? '已解除个人绑定，现使用采集器账号。' : '已解除个人绑定。')
    } catch (err) {
      setError(err instanceof Error ? err.message : '解除绑定失败')
    } finally {
      setBusy(false)
      setConfirm(false)
    }
  }

  const direct = account?.source === 'direct'
  const label = !account?.available ? '应用不可用' : account.needs_rebind ? '需重新绑定'
    : direct ? '个人绑定' : account.source === 'collector' ? '来自个人工作采集器' : '未绑定'
  return (
    <section className="panel" id="feishu-account" aria-labelledby="feishu-account-title">
      <div className="panel-header">
        <div>
          <h2 id="feishu-account-title">飞书账号绑定</h2>
          <p>按平台用户名 <strong>{username}</strong> 接收私聊通知。优先使用个人绑定，未绑定时自动使用个人工作采集器的飞书账号。</p>
        </div>
        {account && <span className={account.open_id ? 'badge badge-ok' : 'badge'}>{label}</span>}
      </div>
      {error && <div className="error" role="alert">{error}</div>}
      {message && <div className="ok-msg" role="status">{message}</div>}
      {account ? (
        <div className="personal-feishu-row">
          <div>
            {account.open_id ? <>
              <strong>{account.name || '飞书用户'}</strong>
              <code>{account.open_id}</code>
            </> : <span>{!account.available ? '请联系管理员启用平台飞书应用。'
              : account.needs_rebind ? '无法确认账号与当前平台应用一致，请重新绑定或更新采集器授权。'
              : '当前没有可用的飞书收件账号。'}</span>}
            <small>通过飞书验证本人身份。绑定、更换或解除收件账号均不改变采集器的读写授权。</small>
          </div>
          <div>
            <button type="button" disabled={busy || !account.available} onClick={() => void bind()}>
              {direct ? '重新绑定' : '绑定飞书账号'}
            </button>
            {direct && <button type="button" className="btn-ghost" disabled={busy} onClick={() => setConfirm(true)}>解除绑定</button>}
          </div>
        </div>
      ) : !error && <p className="muted">正在查询飞书账号…</p>}
      <ConfirmDialog
        open={confirm}
        title="解除个人飞书绑定？"
        description="解除后，如果个人工作采集器已在同一应用中授权，后续通知将发给该账号。否则将暂停按用户名接收通知。"
        targetLabel={account?.name || account?.open_id}
        busy={busy}
        confirmText="确认解除"
        onCancel={() => !busy && setConfirm(false)}
        onConfirm={() => void unbind()}
      />
    </section>
  )
}
