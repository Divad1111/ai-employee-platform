import { useEffect, useState } from 'react'
import { apiGet, apiPost, apiPut } from '../api/client'

type Policy = { enabled: boolean; network: string; local_ip: string; source_ip: string; items: string[] }
const path = '/enrollment/allowed-ips'

export function EnrollmentIPs({ totpEnabled }: { totpEnabled: boolean }) {
  const [policy, setPolicy] = useState<Policy>()
  const [draft, setDraft] = useState('')
  const [password, setPassword] = useState('')
  const [totp, setTotp] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [saved, setSaved] = useState(false)

  function display(data: Policy) {
    setPolicy(data)
    setDraft(data.items?.join('\n') ?? '')
  }

  useEffect(() => {
    void apiGet<Policy>(path).then(display).catch(e => setError(e.message))
  }, [])

  const items = draft.split(/[\s,，]+/).filter(Boolean)
  async function save() {
    setBusy(true)
    setError('')
    setSaved(false)
    try {
      await apiPost('/auth/step-up', { password, totp: totp.trim() || undefined })
      display(await apiPut<Policy>(path, { items }))
      setSaved(true)
    } catch (e) {
      setError(e instanceof Error ? e.message : '保存失败')
    } finally {
      setPassword('')
      setTotp('')
      setBusy(false)
    }
  }

  return (
    <section className="panel" style={{ padding: '1.25rem', marginBottom: '1rem', display: 'grid', gap: '0.8rem' }}>
      <strong>工作站注册 IP 白名单</strong>
      {!policy && !error && <span>正在读取注册设置…</span>}
      {policy && !policy.enabled && <p>未启用来源限制。请在服务器配置 AIE_ENROLLMENT_LAN 并确认网关保留真实来源 IP。</p>}
      {policy?.enabled && <>
        <div>
          <div>本机（{policy.local_ip} 和回环地址）始终允许注册。当前浏览器来源为 {policy.source_ip}。</div>
          <div>只限制新注册，每台电脑仍需一次性令牌。移除 IP 不会断开已注册的工作站，如需停用请吊销证书。</div>
        </div>
        <label htmlFor="enrollment-ips">允许注册的其他电脑（限 {policy.network}，每行一个 IPv4 地址或 CIDR 网段）</label>
        <textarea id="enrollment-ips" rows={4} spellCheck={false} disabled={busy}
          value={draft} onChange={e => { setDraft(e.target.value); setSaved(false); setError('') }}
          placeholder="留空仅允许本机注册" style={{ width: '100%', resize: 'vertical', fontFamily: 'monospace', padding: '0.7rem' }} />
        {items.includes(policy.network) && <span role="alert">此设置允许整个局域网凭有效令牌注册。</span>}
        <form onSubmit={e => { e.preventDefault(); void save() }} style={{ display: 'flex', gap: '0.75rem', flexWrap: 'wrap' }}>
          <input type="password" aria-label="超级管理员密码" autoComplete="current-password" required disabled={busy}
            placeholder="超级管理员密码" value={password} onChange={e => setPassword(e.target.value)} />
          <input aria-label="动态验证码" autoComplete="one-time-code" inputMode="numeric" required={totpEnabled}
            placeholder={totpEnabled ? '动态验证码' : '动态验证码（如已启用）'} disabled={busy} value={totp} onChange={e => setTotp(e.target.value)} />
          <button className="btn" type="submit" disabled={busy || !password}>
            {busy ? '正在保存…' : items.length ? '保存白名单' : '保存为仅本机'}
          </button>
        </form>
        {saved && <span role="status">已生效。{policy.items.length ? '已保存 ' + policy.items.length + ' 条来源规则。' : '仅允许本机注册。'}</span>}
      </>}
      {error && <span role="alert" className="badge badge-err">{error}</span>}
    </section>
  )
}
