import { useEffect, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { apiGet, apiPost, apiPut } from '../api/client'
import type { EmployeeMCPBinding } from '../api/mcp'
import { IconFileText, IconShield } from '../components/Icons'
import { StatusBadge } from '../components/StatusBadge'
import { ConfirmDialog } from '../components/ConfirmDialog'
import './EmployeeKnowledgeAccess.css'

type DocumentAccess = {
  id: string; path: string; title: string; version: string; readable: boolean; writable: boolean
}
type View = { items: DocumentAccess[]; revision: string }
const actions = { grant: '授予修改权限', revoke: '撤销修改权限', update: '员工修改', restore: '恢复版本' }
type Entry = {
  id: number; doc_id: string; path: string; actor_name: string; action: keyof typeof actions
  created_at: string; old_version: string; new_version: string
}
type Props = {
  employeeId: string
  bindings: EmployeeMCPBinding[]
  historyOpen: boolean
  openWorkflows: () => void
  openAccess: () => void
}

function Lock() {
  return <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" role="img" aria-label="无权限">
    <rect x="5" y="10" width="14" height="11" rx="2"/><path d="M8 10V7a4 4 0 0 1 8 0v3"/>
  </svg>
}

export function EmployeeIdentity({ employee }: { employee: { name: string; id: string; status: string } }) {
  return <div>
    <Link to="/employees" className="kg-back">← 返回员工列表</Link>
    <div className="kg-identity">
      <svg width="56" height="56" viewBox="0 0 32 32" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" aria-hidden>
        <rect x="6" y="10" width="20" height="16" rx="5"/><path d="M16 10V5M12 16v2m8-2v2M3 16v4m26-4v4M13 22h6"/><circle cx="16" cy="4" r="1.5"/>
      </svg>
      <div><h1>{employee.name}<StatusBadge status={employee.status} /></h1><code>{employee.id}</code></div>
    </div>
  </div>
}

const errorText = (err: unknown) => err instanceof Error ? err.message : '操作失败，请稍后重试'
const initialSelection = (view: View) => new Set(view.items.filter(d => d.writable).map(d => d.id))

export function EmployeeKnowledgeAccess({ employeeId, historyOpen, bindings, openWorkflows, openAccess }: Props) {
  const base = '/employees/' + encodeURIComponent(employeeId) + '/knowledge-access'
  const loaded = useRef('')
  const [view, setView] = useState<View | null>(null)
  const [selected, setSelected] = useState(new Set<string>())
  const [query, setQuery] = useState('')
  const [onlySelected, setOnlySelected] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [reload, setReload] = useState(0)
  const [history, setHistory] = useState<Entry[]>([])
  const [more, setMore] = useState(false)
  const [restore, setRestore] = useState<Entry | null>(null)
  const binding = bindings.find(b => b.mcp_server_id === 'mcp-workflow')
  const restricted = bindings.length > 0 && (!binding?.enabled || binding.denied_tools?.some(t => t === '*' || t === 'upsert_knowledge') ||
    (binding.allowed_tools?.length && !binding.allowed_tools.some(t => t === '*' || t === 'upsert_knowledge')))

  useEffect(() => {
    let active = true
    setBusy(true)
    setError('')
    void Promise.all([
      apiGet<View>(base),
      historyOpen ? apiGet<{ items: Entry[] }>(base + '/history') : null,
    ]).then(([next, events]) => {
      if (!active) return
      setView(next)
      const key = base + ':' + reload + ':' + next.revision
      if (loaded.current !== key) setSelected(initialSelection(next))
      loaded.current = key
      setHistory(events?.items || [])
      setMore(events?.items.length === 50)
    }).catch(err => { if (active) setError(errorText(err)) })
      .finally(() => { if (active) setBusy(false) })
    return () => { active = false }
  }, [base, historyOpen, reload])

  async function save() {
    if (!view) return
    setBusy(true)
    setNotice('')
    setError('')
    try {
      const next = await apiPut<View>(base, { ids: [...selected], revision: view.revision })
      setView(next)
      loaded.current = base + ':' + reload + ':' + next.revision
      setSelected(initialSelection(next))
      setNotice('授权已保存，已允许修改 ' + selected.size + ' 份文档。')
    } catch (err) { setError(errorText(err)) }
    finally { setBusy(false) }
  }

  async function loadMore() {
    setBusy(true)
    try {
      const page = await apiGet<{ items: Entry[] }>(base + '/history?before=' + history[history.length - 1].id)
      setHistory(old => old.concat(page.items))
      setMore(page.items.length === 50)
    } catch (err) { setError(errorText(err)) }
    finally { setBusy(false) }
  }

  const docFor = (entry: Entry) => view?.items.find(d => d.id === entry.doc_id && d.path === entry.path && d.readable)

  async function restoreVersion() {
    if (!restore) return
    setBusy(true)
    setNotice('')
    setError('')
    try {
      const result = await apiPost<{ version: string }>(base + '/restore', {
        id: restore.id, path: restore.path, expected_version: docFor(restore)?.version,
      })
      setNotice('已恢复正文和元数据，新版本为 ' + result.version)
      setReload(v => v + 1)
    } catch (err) { setError(errorText(err)) }
    finally { setBusy(false); setRestore(null) }
  }

  const term = query.trim().toLowerCase()
  const rows = view?.items.filter(d => (!onlySelected || selected.has(d.id)) &&
    (d.title + ' ' + d.path).toLowerCase().includes(term)) || []
  const dirty = view?.items.some(d => d.writable !== selected.has(d.id))
  const invalid = view?.items.some(d => !d.readable && selected.has(d.id))
  const feedback = <>
    {notice && <p role="status" className="ok-msg">{notice}</p>}
    {error && <div className="error" role="alert">{error} <button className="btn-ghost btn-sm" onClick={() => setReload(v => v + 1)}>重新加载</button></div>}
  </>

  function historyAction(entry: Entry) {
    if (!docFor(entry)) return '文档不可用'
    if (entry.action === 'grant' || entry.action === 'revoke') {
      return <button className="btn-ghost btn-sm" disabled={busy} onClick={() => {
        setOnlySelected(false)
        setQuery(entry.path)
        openAccess()
      }}>查看授权</button>
    }
    if (!entry.old_version) return '无可恢复版本'
    return <button className="btn-ghost btn-sm" disabled={busy} onClick={() => setRestore(entry)}>恢复至 {entry.old_version}</button>
  }

  if (historyOpen) return <section className="panel kg-panel">
    <div className="panel-header"><div><h2>授权记录与版本历史</h2>
      <p>授予或撤销权限不改变文档版本。修改文档或恢复历史内容时会生成新版本。</p></div></div>
    {feedback}
    <div className="table-wrapper"><table className="table kg-history">
      <thead><tr><th>时间</th><th>操作人</th><th>变更类型</th><th>知识文档</th><th>文档版本</th><th>操作</th></tr></thead>
      <tbody>{history.map(e => <tr key={e.id}>
        <td>{new Date(e.created_at).toLocaleString('zh-CN', { hour12: false })}</td>
        <td>{e.actor_name || '未知用户'}</td><td>{actions[e.action]}</td><td><code>{e.path}</code></td>
        <td>{e.action === 'grant' || e.action === 'revoke' ? '未变更' : e.old_version + ' → ' + e.new_version}</td>
        <td>{historyAction(e)}</td>
      </tr>)}
      {!history.length && <tr><td colSpan={6} className="empty-tip">{busy ? '加载中…' : '暂无记录'}</td></tr>}</tbody>
    </table></div>
    {more && <button className="btn-ghost" disabled={busy} onClick={loadMore}>加载更多</button>}
    <ConfirmDialog open={!!restore} title="恢复知识文档版本" targetLabel={restore?.path} busy={busy}
      description={restore && '将用 ' + restore.old_version + ' 的内容替换当前版本 ' + docFor(restore)?.version + '，并保留本次修改记录。'}
      confirmText="确认恢复" onConfirm={restoreVersion} onCancel={() => !busy && setRestore(null)} />
  </section>

  return <section className="panel kg-panel" aria-busy={busy}>
    <div className="panel-header"><div>
      <h2>知识库写入授权 <span className="kg-source">workflow-mcp</span></h2>
      <p>可读文档由已授权工作流的 knowledge 字段决定。仅在技能正文中提及的文档不会自动加入。<br/>默认只读，员工只能修改已勾选的文档，不能新建或删除文档。</p>
    </div></div>
    {feedback}
    {restricted && <p className="kg-warning">当前 MCP 绑定未开放知识写入。请检查 workflow-mcp 的启用状态及工具限制。</p>}
    {invalid && <p className="kg-warning">部分文档已不在可读范围内，写入权限已失效。请取消勾选后保存。</p>}
    <div className="kg-tools">
      <label className="kg-search">
        <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden><circle cx="10" cy="10" r="7"/><path d="m15 15 6 6"/></svg>
        <input type="search" placeholder="搜索文档名称或路径" aria-label="搜索文档名称或路径" value={query} onChange={e => setQuery(e.target.value)}/>
      </label>
      <strong>已选 {selected.size} 份文档</strong>
      <button className="kg-switch" type="button" role="switch" aria-checked={onlySelected} onClick={() => setOnlySelected(!onlySelected)}><span/>仅看已选</button>
    </div>
    <div className="table-wrapper"><table className="table kg-table">
      <thead><tr><th>知识文档</th><th>读取</th><th>修改</th><th>删除</th></tr></thead>
      <tbody>{rows.map(d => <tr key={d.id} className={selected.has(d.id) && d.readable ? 'kg-selected' : ''}>
        <td><label className="kg-doc" htmlFor={'knowledge-' + d.id}>
          <IconFileText size={23}/><span><b>{d.title || d.id}</b><code>{d.path}{d.version && ' · v' + d.version}</code></span>
        </label></td>
        <td>{d.readable ? <span className="kg-read" aria-label="可读取">✓</span> : <Lock/>}</td>
        <td><input id={'knowledge-' + d.id} type="checkbox" aria-label={'允许修改 ' + d.path}
          checked={selected.has(d.id)} disabled={busy || (!d.readable && !selected.has(d.id))}
          onChange={e => {
            const next = new Set(selected)
            if (e.target.checked) next.add(d.id)
            else next.delete(d.id)
            setSelected(next)
            setNotice('')
          }}/></td>
        <td><Lock/></td>
      </tr>)}
      {!rows.length && <tr><td colSpan={4} className="empty-tip">
        {busy ? '加载中…' : !view ? '暂无数据' : !view.items.length ? <>暂无可读知识文档，请先 <button className="btn-ghost btn-sm" onClick={openWorkflows}>授权工作流</button></> :
          onlySelected && !selected.size ? '暂未选择可修改的文档' : '未找到匹配的文档'}
      </td></tr>}
      </tbody></table></div>
    <div className="kg-footer">
      <span><IconShield size={18}/>保存后立即生效，变更将记入授权记录</span>
      <button className="btn-ghost" disabled={busy || !view} onClick={() => {
        if (view) setSelected(initialSelection(view))
        setQuery(''); setOnlySelected(false); setError(''); setNotice('')
      }}>取消</button>
      <button disabled={!dirty || busy || invalid} onClick={save}>保存授权</button>
    </div>
  </section>
}
