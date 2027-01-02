import { useEffect, useState, type FormEvent } from 'react'
import { Link } from 'react-router-dom'
import { listAutomations, type Automation } from '../api/automation'
import {
  deliverJira, jiraSettings, listJiraFilters, saveJiraSettings, searchJira,
  type JiraFilter, type JiraIssue, type JiraPage, type JiraSettings,
} from '../api/jira'
import { IconKey, IconRefresh } from '../components/Icons'
import { formatDateTime } from '../lib/time'
import { usePerm } from '../stores/permissions'
import { invalidJiraPAT, jiraHint } from './mcp/credentialAuth'
import './jiraTasks.css'

function JiraConnection({ settings, onSaved, onCancel }: {
  settings: JiraSettings
  onSaved: (settings: JiraSettings) => void
  onCancel: () => void
}) {
  const [site, setSite] = useState(settings.site)
  const [token, setToken] = useState('')
  const [error, setError] = useState('')
  const [saving, setSaving] = useState(false)

  async function save(event: FormEvent) {
    event.preventDefault()
    if (invalidJiraPAT(token) || !token.trim()) return setError(jiraHint)
    setSaving(true)
    setError('')
    try {
      onSaved(await saveJiraSettings(site.trim(), token.trim()))
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setSaving(false)
    }
  }

  return <form className="panel" onSubmit={save}>
    <div className="panel-header"><div>
      <h2>{settings.configured ? '更新 Jira 连接' : '连接我的 Jira'}</h2>
      <p>与工作采集共用个人站点和加密保存的 PAT。请只在可信站点使用令牌。</p>
    </div></div>
    <div className="jira-fields">
      <label>Jira 站点<input type="url" required placeholder="https://jira.example.com" value={site}
        onChange={e => setSite(e.target.value)} /></label>
      <label>个人访问令牌（PAT）<input type="password" required autoComplete="new-password" value={token}
        placeholder="仅填写令牌，无需 Bearer 前缀" onChange={e => setToken(e.target.value)} /></label>
      <button disabled={saving}>{saving ? '正在保存…' : '保存并查询'}</button>
      {settings.configured && <button type="button" className="btn-ghost" disabled={saving} onClick={onCancel}>取消</button>}
    </div>
    {error && <div className="error" role="alert">{error}</div>}
  </form>
}

function IssueActions({ issue, hooks }: { issue: JiraIssue; hooks: Automation[] }) {
  const { can } = usePerm()
  const [busy, setBusy] = useState('')
  const [result, setResult] = useState<{ text: string; error?: boolean; job?: string }>()

  async function send(rule: Automation) {
    setBusy(rule.id)
    setResult(undefined)
    try {
      const run = await deliverJira(rule, issue)
      const status = run.status === 'pending_review' ? '等待审核' : run.job_id ? '已创建任务' : '已投递'
      setResult({ text: rule.name + ' · ' + status, job: run.job_id })
    } catch (e) {
      setResult({ text: rule.name + ' · ' + (e as Error).message, error: true })
    } finally {
      setBusy('')
    }
  }

  return <>
    <div role="group" aria-label={issue.key + ' 的 Webhook'} className="jira-actions">
      {hooks.map(rule => <button key={rule.id} type="button" className="btn-sm"
        disabled={!!busy} aria-busy={busy === rule.id} onClick={() => void send(rule)}>
        {rule.name}
      </button>)}
    </div>
    {busy && <small role="status">投递中…</small>}
    {result && <small role={result.error ? 'alert' : 'status'}>
      {result.text} {result.job && can('job.read') && <Link to={'/jobs/' + result.job}>查看任务</Link>}
    </small>}
  </>
}

export function JiraTasksPage() {
  const { user, can, canAll } = usePerm()
  const [settings, setSettings] = useState<JiraSettings>()
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState('')
  const [query, setQuery] = useState({ jql: '', offsets: [0] })
  const [filters, setFilters] = useState<JiraFilter[]>()
  const [filterError, setFilterError] = useState('')
  const [filterRevision, setFilterRevision] = useState(0)
  const [syncingFilters, setSyncingFilters] = useState(false)
  const activeFilter = filters?.find(f => query.jql === 'filter = ' + f.id)
  const [page, setPage] = useState<JiraPage>()
  const [error, setError] = useState('')
  const [hooks, setHooks] = useState<Automation[]>([])
  const [hookError, setHookError] = useState('')
  const [revision, setRevision] = useState(0)
  const [loading, setLoading] = useState(true)
  const writable = can('automation.read', 'automation.write')
  const start = query.offsets.at(-1) ?? 0
  const end = start + (page?.items.length ?? 0)

  useEffect(() => {
    let active = true
    setLoading(true)
    setError('')
    setPage(undefined)
    jiraSettings().then(config => {
      if (!active) return
      setSettings(config)
      if (!config.configured) setLoading(false)
    }).catch(e => {
      if (!active) return
      setSettings(undefined)
      setError(e.message)
      setLoading(false)
    })
    return () => { active = false }
  }, [revision])

  useEffect(() => {
    if (!settings?.configured) return
    const onVisible = () => {
      if (document.visibilityState === 'visible') setFilterRevision(v => v + 1)
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => document.removeEventListener('visibilitychange', onVisible)
  }, [settings?.configured])

  useEffect(() => {
    if (!settings?.configured) return
    let active = true
    setFilterError('')
    setSyncingFilters(true)
    listJiraFilters().then(data => { if (active) setFilters(data.items) })
      .catch(e => { if (active) setFilterError(e.message) })
      .finally(() => { if (active) setSyncingFilters(false) })
    return () => { active = false }
  }, [settings, filterRevision])

  useEffect(() => {
    if (!settings?.configured) return
    const controller = new AbortController()
    const { signal } = controller
    setLoading(true)
    setError('')
    setPage(undefined)
    searchJira(query.jql, start, signal)
      .then(data => { if (!signal.aborted) setPage(data) })
      .catch(e => { if (!signal.aborted) setError(e.message) })
      .finally(() => { if (!signal.aborted) setLoading(false) })
    return () => controller.abort()
  }, [settings, query, start])

  useEffect(() => {
    if (!writable) return
    let active = true
    setHookError('')
    setHooks([])
    listAutomations('webhook').then(data => {
      if (active) setHooks((data.items ?? []).filter(rule => rule.trigger_type === 'webhook' && rule.enabled &&
        (canAll('automation.write') || rule.created_by === user?.id)))
    }).catch(e => { if (active) setHookError(e.message) })
    return () => { active = false }
  }, [writable, canAll, user?.id, revision])

  function search(raw: string) {
    setDraft(raw)
    setQuery({ jql: raw.trim(), offsets: [0] })
  }

  return <div className="page jira-tasks">
    <div className="page-header">
      <div><h1>Jira任务</h1><p>默认显示 SG 项目中分配给我的未完成任务和 Bug，按最近更新时间排序。</p></div>
      <div className="jira-actions">
        {settings?.configured && <button type="button" className="btn-ghost" aria-expanded={editing}
          onClick={() => setEditing(!editing)}><IconKey size={16} />连接设置</button>}
        <button type="button" className="btn-ghost" disabled={loading}
          onClick={() => setRevision(v => v + 1)}><IconRefresh />刷新</button>
      </div>
    </div>
    {settings && (editing || !settings.configured) && <JiraConnection settings={settings}
      onCancel={() => setEditing(false)} onSaved={next => {
        setFilters(undefined)
        setSettings(next)
        setEditing(false)
        search('')
      }} />}
    {settings?.configured && <form className="panel jira-search" onSubmit={e => { e.preventDefault(); search(draft) }}>
      <div className="jira-filters" role="group" aria-label="Jira 筛选器">
        <div className="jira-actions">
          <strong>筛选器</strong>
          <button type="button" className="btn-sm" aria-pressed={!query.jql} onClick={() => search('')}>我的未完成事项</button>
          {filters?.map(filter => <button key={filter.id} type="button" className="btn-sm"
            aria-pressed={activeFilter?.id === filter.id} title={filter.name + ' · #' + filter.id}
            onClick={() => search('filter = ' + filter.id)}>{filter.name}</button>)}
          {filterError ? <span role="alert">筛选器同步失败，仍可使用 JQL 查询。{filterError}</span>
            : filters?.length === 0 && <span className="muted">在 Jira 收藏筛选器后，点击刷新即可同步。</span>}
        </div>
        <button type="button" className="btn-ghost btn-sm" aria-label="刷新筛选器" title="从 Jira 同步筛选器"
          disabled={syncingFilters} aria-busy={syncingFilters} onClick={() => setFilterRevision(v => v + 1)}>
          <IconRefresh size={14} />{syncingFilters ? '同步中…' : '刷新'}
        </button>
      </div>
      <div className="jira-fields">
        <label htmlFor="jira-jql">JQL</label>
        <input id="jira-jql" autoComplete="off" value={draft} onChange={e => setDraft(e.target.value)}
          placeholder="例如 project = APP AND priority = High ORDER BY updated DESC" />
        <button disabled={loading}>查询</button>
        <button type="button" className="btn-ghost" disabled={loading || (!draft && !query.jql)}
          onClick={() => search('')}>恢复默认</button>
      </div>
      <p className="muted">自定义 JQL 会替换默认条件，可查询当前 PAT 有权查看的工单。</p>
    </form>}
    {error && <div role="alert" className="error">{error}</div>}
    {loading && <p role="status" className="muted">正在加载 Jira 工单…</p>}
    {page && <>
      <div className="panel-header">
        <h2>{activeFilter?.name ?? (query.jql ? '自定义查询' : '我的未完成事项')} <span className="badge badge-neutral">{page.total}</span></h2>
        {writable && <Link to="/automations?tab=webhook">管理 Webhook</Link>}
      </div>
      {hookError && <div role="alert" className="error">Webhook 加载失败，请刷新重试。{hookError}</div>}
      {writable && !hookError && !hooks.length && <p className="muted">暂无可用操作，请在自动化任务中启用 Webhook。</p>}
      {page.items.length ? <div className="table-wrapper">
        <table className="data-table">
          <thead><tr><th>工单</th><th>状态 / 优先级</th><th>负责人 / 更新时间</th>{hooks.length > 0 && <th>Webhook 操作</th>}</tr></thead>
          <tbody>{page.items.map(issue => <tr key={issue.jira_url}>
            <td className="jira-title">
              <div className="jira-actions">
                <span className={/bug|缺陷|错误|故障/i.test(issue.issue_type) ? 'badge badge-danger' : 'badge badge-info'}>{issue.issue_type}</span>
                <a href={issue.jira_url} target="_blank" rel="noreferrer">{issue.key}</a>
                <span className="muted">{issue.project}</span>
              </div>
              <strong>{issue.summary}</strong>
            </td>
            <td><span className="badge badge-neutral">{issue.status}</span><small>{issue.priority || '—'}</small></td>
            <td>{issue.assignee || '未分配'}<small>{formatDateTime(issue.updated)}</small></td>
            {hooks.length > 0 && <td className="jira-delivery"><IssueActions hooks={hooks} issue={issue} /></td>}
          </tr>)}</tbody>
        </table>
      </div> : <p className="panel muted">{start ? '当前页已无工单，请返回上一页。' : '没有符合条件的工单。'}</p>}
      {(start > 0 || end < page.total) && <div className="jira-actions jira-pagination">
        {page.items.length > 0 && <span className="muted">{start + 1}–{end} / {page.total}</span>}
        <button className="btn-ghost btn-sm" disabled={!start}
          onClick={() => setQuery({ ...query, offsets: query.offsets.slice(0, -1) })}>上一页</button>
        <button className="btn-ghost btn-sm" disabled={!page.items.length || end >= page.total}
          onClick={() => setQuery({ ...query, offsets: [...query.offsets, end] })}>下一页</button>
      </div>}
    </>}
  </div>
}
