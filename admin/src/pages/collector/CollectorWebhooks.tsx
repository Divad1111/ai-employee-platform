import { useCallback, useEffect, useRef, useState } from 'react'
import {
  listWebhooks, saveWebhook, listJiraBindings, setJiraRoute,
  type JiraBinding, type WebhookCatalog, type WebhookView,
} from '../../api/collector'

const modes = { bearer: 'Bearer Token', hmac: 'HMAC-SHA256 签名', either: 'Bearer Token 或 HMAC 签名' }
const sources = { vault: '平台加密保存', environment: '使用环境密钥', none: '尚未设置' }

export function CollectorWebhooks() {
  const [catalog, setCatalog] = useState<WebhookCatalog>()
  const [error, setError] = useState('')
  const [selected, setSelected] = useState('')
  const request = useRef(0)
  const reload = useCallback(async (notice = '') => {
    const id = ++request.current
    setCatalog(undefined)
    setError(notice)
    try {
      const result = await listWebhooks()
      if (id === request.current) setCatalog(result)
    } catch (e) {
      if (id === request.current) setError((e as Error).message)
    }
  }, [])
  useEffect(() => { void reload(); return () => { request.current++ } }, [reload])
  const current = catalog?.items.find(p => p.id === selected) ?? catalog?.items[0]
  return <>
    <div className="col-card-title col-hook-title">
      <div className="col-actions">
        <h2>共享 Webhook</h2>
        {catalog && catalog.items.length > 1 && <select aria-label="接入来源" value={current?.id} onChange={e => setSelected(e.target.value)}>
          {catalog.items.map(p => <option key={p.id} value={p.id}>{p.name}</option>)}
        </select>}
        {catalog && !catalog.can_write && <span className="col-status warn">只读</span>}
      </div>
      <button type="button" className="btn-ghost" onClick={() => void reload()}>刷新</button>
    </div>
    {error && <div role="alert" className="col-alert error">{error}</div>}
    {!catalog && !error && <p className="col-muted">正在加载接入配置…</p>}
    {catalog && !catalog.can_write && <p className="col-muted">只有获得「个人工作采集」MCP 写权限的用户可以管理接入和分发绑定。</p>}
    {catalog && !current && <p className="col-muted">暂无可用的 Webhook。</p>}
    {catalog && current && <>
      <WebhookEditor key={current.id} item={current} url={(catalog.origin || window.location.origin) + current.path}
        writable={catalog.can_write} reload={reload} />
      {current.id === 'jira' && catalog.can_write && <JiraBindings reload={reload} />}
    </>}
  </>
}

function WebhookEditor({ item, url, writable, reload }: {
  item: WebhookView; url: string; writable: boolean; reload: (notice: string) => void
}) {
  const [saved, setSaved] = useState(item)
  const [enabled, setEnabled] = useState(item.enabled)
  const [mode, setMode] = useState(item.mode)
  const [token, setToken] = useState('')
  const [visible, setVisible] = useState(false)
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const [error, setError] = useState('')
  const hasToken = saved.token_source !== 'none'
  const dirty = !!token || enabled !== saved.enabled || mode !== saved.mode
  async function copy(value: string, label: string) {
    setError('')
    setMessage('')
    try { await navigator.clipboard.writeText(value); setMessage(label + '已复制') }
    catch { setError('无法访问剪贴板，请手动复制' + label) }
  }
  function generate() {
    const bytes = crypto.getRandomValues(new Uint8Array(32))
    setToken(Array.from(bytes, n => n.toString(16).padStart(2, '0')).join(''))
    setVisible(false)
    setError('')
    setMessage('已生成新 Token，请在保存前复制到发送端。')
  }
  async function save() {
    if (token && hasToken && !window.confirm('保存后旧密钥立即失效。确认已复制新 Token 并继续？')) return
    setBusy(true)
    setError('')
    setMessage('')
    try {
      const result = await saveWebhook(item.id, { enabled, mode, token, version: saved.version })
      setSaved(result)
      setToken('')
      setVisible(false)
      setMessage('接入配置已保存')
    } catch (e) {
      reload((e as Error).message)
    } finally { setBusy(false) }
  }
  return <section className="col-card col-hook">
    <div className="col-card-title">
      <div className="col-actions">
        <h2>{item.name} Webhook</h2>
        <span className={saved.enabled && hasToken ? 'col-status good' : 'col-status warn'}>{!hasToken ? '待配置' : saved.enabled ? '已启用' : '已停用'}</span>
      </div>
      {saved.version > 0 && <small className="col-muted">更新于 {new Date(saved.updated_at).toLocaleString()}</small>}
    </div>
    <p className="col-muted">{item.description}</p>
    <div className="col-hook-url">
      <strong>POST</strong><code>{url}</code>
      <button type="button" className="btn-ghost btn-sm" onClick={() => void copy(url, '地址')}>复制地址</button>
    </div>
    <div className="col-grid-2">
      <div>
        <h3>请求验证</h3>
        <p className="col-muted">当前方式 · {modes[saved.mode]}　密钥 · {sources[saved.token_source]}</p>
        {writable && <form onSubmit={e => { e.preventDefault(); void save() }}>
          <fieldset disabled={busy}>
            <label className="col-field">验证方式<select value={mode} onChange={e => setMode(e.target.value as WebhookView['mode'])}>
              {Object.entries(modes).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
            </select></label>
            <label className="col-field">接入 Token
              <input type={visible ? 'text' : 'password'} autoComplete="new-password" spellCheck={false} value={token}
                placeholder={hasToken ? '留空沿用现有密钥' : '请输入或生成 Token'} minLength={24} maxLength={256}
                required={enabled && !hasToken} pattern="[!-~]{24,256}" title="24 至 256 个可见 ASCII 字符，不含空格"
                onChange={e => { setToken(e.target.value); setMessage('') }} />
              <small>24 至 256 个可见 ASCII 字符，不能包含空格。保存后无法查看原文，更换后旧密钥立即失效。</small>
            </label>
            <div className="col-actions">
              <button type="button" className="btn-ghost btn-sm" onClick={generate}>生成 Token</button>
              {token && <>
                <button type="button" className="btn-ghost btn-sm" onClick={() => setVisible(!visible)}>{visible ? '隐藏' : '显示'}</button>
                <button type="button" className="btn-ghost btn-sm" onClick={() => void copy(token, 'Token')}>复制 Token</button>
              </>}
            </div>
            <div className="col-hook-save">
              <label className="col-check"><input type="checkbox" checked={enabled} onChange={e => setEnabled(e.target.checked)} />启用接入</label>
              <button type="submit" className="btn-primary" disabled={!dirty}>{busy ? '保存中…' : '保存配置'}</button>
            </div>
          </fieldset>
        </form>}
      </div>
      <aside>
        <h3>发送端配置{mode !== saved.mode && '（预览）'}</h3>
        <p className="col-muted">使用 HTTPS 发送 JSON。{mode === 'either' && '以下两种请求头任选一种。'}请勿将密钥放入地址或请求体。</p>
        {mode !== 'hmac' && <code>Authorization: Bearer &lt;Token&gt;</code>}
        {mode !== 'bearer' && <>
          <code>X-Hub-Signature: sha256=&lt;签名&gt;</code>
          <p className="col-muted">使用 Token 对原始请求体计算 HMAC-SHA256，将签名值转为十六进制。</p>
        </>}
        {item.id === 'jira' && <>
          <h3>Jira 分发</h3>
          <p className="col-muted">所有站点共用上方地址。支持 Jira 原生事件或以下 JSON。按站点和负责人匹配已绑定用户，实时转发，不保存消息内容或通知记录。</p>
          <code>{JSON.stringify({ site: 'https://jira.example.com', assignees: ['alice'], message: '任务状态已更新' }, null, 2)}</code>
          <p className="col-muted">接收人需在「接入与身份」中启用通知并配置接收群。</p>
        </>}
      </aside>
    </div>
    {message && <div role="status" className="col-alert good">{message}</div>}
    {error && <div role="alert" className="col-alert error">{error}</div>}
  </section>
}

const blankBinding: JiraBinding = { owner_id: '', username: '', site: '', account: '' }

function JiraBindings({ reload }: { reload: (notice: string) => void }) {
  const [rows, setRows] = useState<JiraBinding[]>()
  const [draft, setDraft] = useState<JiraBinding>()
  const [filter, setFilter] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    let active = true
    listJiraBindings().then(r => { if (active) setRows(r.items) })
      .catch(async e => {
        if (!active) return
        const latest = await listWebhooks().catch(() => undefined)
        if (!active) return
        if (latest && !latest.can_write) reload(e.message)
        else setError(e.message)
      })
    return () => { active = false }
  }, [reload])
  async function update(binding: JiraBinding, remove = false) {
    if (remove && !window.confirm('确认解除 ' + binding.username + ' 的 Jira 分发绑定？')) return
    setBusy(true)
    setError('')
    try {
      await setJiraRoute(remove ? { ...binding, site: '', account: '' } : binding)
      setDraft(undefined)
      setRows((await listJiraBindings()).items)
    } catch (e) {
      const message = (e as Error).message
      const latest = await listWebhooks().catch(() => undefined)
      if (!latest?.can_write) reload(message)
      else setError(message)
    } finally { setBusy(false) }
  }
  const filtered = rows?.filter(row => [row.username, row.site, row.account].some(v => v.toLowerCase().includes(filter.trim().toLowerCase())))
  return <section className="col-card col-hook">
    <div className="col-card-title">
      <h2>Jira 分发绑定{rows && ' · ' + rows.length}</h2>
      <button className="btn-ghost" disabled={!rows || busy || !!draft} onClick={() => { setDraft(blankBinding); setError('') }}>新增绑定</button>
    </div>
    <p className="col-muted">每个用户绑定一个站点和一个 Jira 负责人账号。站点需包含协议和部署子路径，账号可用 name、key 或 accountId。</p>
    {draft && <form onSubmit={e => { e.preventDefault(); void update(draft) }}>
      <fieldset disabled={busy} className="col-hook-binding">
        <label className="col-field">平台用户名<input required readOnly={!!draft.owner_id} value={draft.username} onChange={e => setDraft({ ...draft, username: e.target.value })} /></label>
        <label className="col-field">Jira 站点<input required type="url" placeholder="https://jira.example.com" value={draft.site} onChange={e => setDraft({ ...draft, site: e.target.value })} /></label>
        <label className="col-field">负责人账号<input required value={draft.account} onChange={e => setDraft({ ...draft, account: e.target.value })} /></label>
        <div className="col-actions">
          <button type="submit" className="btn-primary" disabled={!draft.username.trim() || (!draft.owner_id && rows?.some(r => r.username === draft.username.trim()))}>保存绑定</button>
          <button type="button" className="btn-ghost" onClick={() => { setDraft(undefined); setError('') }}>取消</button>
        </div>
      </fieldset>
      {!draft.owner_id && rows?.some(r => r.username === draft.username.trim()) && <p className="col-muted">该用户已有绑定，请在列表中编辑。</p>}
    </form>}
    {error && <div className="col-alert error" role="alert">{error}</div>}
    {rows && <div className="col-toolbar"><input aria-label="筛选分发绑定" placeholder="搜索用户名、站点或账号" value={filter} onChange={e => setFilter(e.target.value)} /></div>}
    {filtered && (filtered.length ? <div className="table-wrapper"><table className="table">
      <thead><tr><th>平台用户</th><th>Jira 站点</th><th>负责人账号</th><th>操作</th></tr></thead>
      <tbody>{filtered.map(row => <tr key={row.owner_id}>
        <td>{row.username || row.owner_id}</td><td>{row.site}</td><td>{row.account}</td>
        <td><div className="col-actions">
          <button className="btn-ghost btn-sm" disabled={busy || !!draft} onClick={() => { setDraft(row); setError('') }}>编辑</button>
          <button className="btn-ghost btn-sm" disabled={busy || !!draft} onClick={() => void update(row, true)}>解除</button>
        </div></td>
      </tr>)}</tbody>
    </table></div> : <p className="col-muted">{rows?.length ? '未找到匹配的绑定' : '暂无绑定'}</p>)}
  </section>
}
