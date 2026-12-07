import { useEffect, useState } from 'react'
import { apiGet, apiPost } from '../../api/client'
import type { MCPExportResult } from '../../api/mcp'

type Server = { id: string; name: string; server_type: string; transport: string }
type Credential = { id: string; credential_name: string; status: string }
type Choice = { selected: boolean; credential: string; key: string; header: string; prefix: string }

export function PersonalMcpExportDialog({ format, scope, collectorScope, onClose, onDone }: {
  format: 'json' | 'codex'; scope: 'READ' | 'WRITE'; collectorScope: 'READ' | 'WRITE'
  onClose: () => void; onDone: (message: string) => void
}) {
  const [servers, setServers] = useState<Server[]>([])
  const [credentials, setCredentials] = useState<Credential[]>([])
  const [choices, setChoices] = useState<Record<string, Choice>>({})
  const [busy, setBusy] = useState(false)
  const [loaded, setLoaded] = useState(false)
  const [neverExpires, setNeverExpires] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => {
    let active = true
    apiGet<{ servers: Server[]; credentials: Credential[] }>('/me/mcp-export-options').then(data => {
      if (!active) return
      setLoaded(true); setServers(data.servers); setCredentials(data.credentials)
      setChoices(Object.fromEntries(data.servers.map(s => [s.id, { selected: s.server_type === 'builtin', credential: '', key: '', header: 'Authorization', prefix: 'Bearer' }])))
    }).catch(e => { if (active) setError(e.message) })
    return () => { active = false }
  }, [])
  function update(id: string, patch: Partial<Choice>) {
    setChoices(current => ({ ...current, [id]: { ...current[id], ...patch } }))
  }
  async function download() {
    setBusy(true); setError('')
    try {
      const selected = servers.filter(s => choices[s.id]?.selected)
      if (!selected.length) throw new Error('请至少选择一个服务')
      for (const s of selected) {
        const c = choices[s.id]
        if (s.server_type !== 'builtin' && (!c.credential || c.credential === 'new' && (!c.key.trim() || !c.header.trim()))) {
          throw new Error(`服务 ${s.name}：请选择本人凭证、输入本人 Key，或明确选择不附加凭证`)
        }
      }
      const selections = []
      for (const s of selected) {
        const c = choices[s.id]
        let id = c.credential
        if (id === 'new') {
          const saved = await apiPost<{ credential: Credential }>('/me/mcp-credentials', {
            credential_name: `${s.name} · 我的凭证`, provider: s.name, auth_type: 'api_key', secret_value: c.key,
            metadata: { header_name: c.header.trim(), header_prefix: c.prefix.trim() },
          })
          id = saved.credential.id
          setCredentials(current => [...current, saved.credential])
          update(s.id, { credential: id, key: '' })
        }
        selections.push({ server_id: s.id, credential_id: id === 'none' ? '' : id })
      }
      const result = await apiPost<MCPExportResult>('/me/mcp-export', { format, scope, collector_scope: collectorScope, servers: selections, never_expires: neverExpires })
      const url = URL.createObjectURL(new Blob([result.content], { type: format === 'json' ? 'application/json;charset=utf-8' : 'text/plain;charset=utf-8' }))
      const link = document.createElement('a'); link.href = url; link.download = result.filename
      document.body.appendChild(link); link.click(); link.remove()
      window.setTimeout(() => URL.revokeObjectURL(url), 1000)
      onDone(`已导出 ${result.server_count} 个 MCP 服务。${format === 'json' ? '可导入 Cursor。' : '请合并到 ~/.codex/config.toml。'}${(result.warnings || []).join('；')}`)
      onClose()
    } catch (e) { setError(e instanceof Error ? e.message : String(e)) }
    finally { setBusy(false) }
  }
  return <div className="modal-backdrop"><div className="modal-card" role="dialog" aria-modal="true" aria-labelledby="personal-export-title" style={{ width: 'min(850px, calc(100vw - 32px))' }}>
    <div className="modal-header"><h3 id="personal-export-title">导出我的 MCP 配置</h3><button className="modal-close-btn" disabled={busy} onClick={onClose} aria-label="关闭">✕</button></div>
    <div className="modal-body">
      <p>选择需要的服务。第三方 MCP 使用你自己的访问 Key，与其他用户分别保存，无需绑定员工或修改全局服务。</p>
      <p className="form-hint">输入的 Key 会存为本人凭证并写入下载文件；不会导出共享请求头或其他人的凭证。本地 STDIO 服务请向管理员获取客户端配置。</p>
      {error && <div className="error" role="alert">{error}</div>}
      {!servers.length && !error && <p>{loaded ? '暂无获准导出的服务，请联系服务创建者或管理员分配导出角色。' : '正在加载可导出的服务…'}</p>}
      <label><input type="checkbox" checked={neverExpires} disabled={busy} onChange={e => setNeverExpires(e.target.checked)} /> 生成长期凭证（不过期，可随时吊销）</label>
      <p className="form-hint">未勾选时有效期为 90 天。仅影响平台为内置 MCP 签发的凭证，第三方 Key 的有效期由对应服务决定。可在「外部授权」中吊销；角色授权被收回后，内置 MCP 访问也会立即被拒绝。</p>
      {servers.map(s => { const c = choices[s.id]; if (!c) return null; return <fieldset key={s.id} disabled={busy} style={{ marginBottom: 12, border: '1px solid var(--border-subtle)', borderRadius: 6, padding: 12 }}>
        <label><input type="checkbox" checked={c.selected} onChange={e => update(s.id, { selected: e.target.checked })} /> {s.name} · {s.transport.toUpperCase()}</label>
        {c.selected && s.server_type !== 'builtin' && <div className="modal-form-group" style={{ marginTop: 10 }}>
          <label htmlFor={`export-cred-${s.id}`}>我的访问凭证</label>
          <select id={`export-cred-${s.id}`} value={c.credential} onChange={e => update(s.id, { credential: e.target.value })}>
            <option value="">请选择</option><option value="new">输入并保存本人的访问 Key</option>
            {credentials.filter(v => v.status === 'active').map(v => <option key={v.id} value={v.id}>{v.credential_name}</option>)}
            <option value="none">不附加凭证（服务免认证或稍后在客户端填写）</option>
          </select>
          {c.credential === 'new' && <>
            <label>访问 Key<input type="password" autoComplete="new-password" value={c.key} onChange={e => update(s.id, { key: e.target.value })} /></label>
            <label>请求头名称<input value={c.header} onChange={e => update(s.id, { header: e.target.value })} placeholder="Authorization 或 X-API-Key" /></label>
            <label>认证前缀<input value={c.prefix} onChange={e => update(s.id, { prefix: e.target.value })} placeholder="Bearer / Token；不加前缀则留空" /></label>
          </>}
        </div>}
      </fieldset> })}
    </div>
    <div className="modal-footer"><button className="btn-ghost" disabled={busy} onClick={onClose}>取消</button><button className="btn-primary" disabled={busy || !servers.some(s => choices[s.id]?.selected)} onClick={() => void download()}>{busy ? '正在导出…' : '下载配置'}</button></div>
  </div></div>
}
