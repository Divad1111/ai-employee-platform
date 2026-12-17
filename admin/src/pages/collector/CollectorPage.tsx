import { useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { CollectorWebhooks } from './CollectorWebhooks'
import { apiGet } from '../../api/client'
import { listSources, updateSource, deleteSource, type SourceList, type PublicSource, collectorItems, collectorRecords, deleteCollectorRecord, importCollector, previewRule, retryDelivery, saveRule, scanTarget,
  type CollectorRule, type CollectorRun, type CollectorTarget, type Delivery, type WorkEvent, type WorkItem } from '../../api/collector'
import { usePerm } from '../../stores/permissions'
import { CollectorIdentity } from './CollectorIdentity'
import { CollectorTargetEditor, freshTarget, sourceLabels } from './CollectorTargetEditor'
import './collector.css'

const tabs = ['概览', '我的订阅', '我的匹配规则', '我的工作事项', '采集与变更历史', '接入与身份', '公共采集源', 'Webhook接入']
const date = (v?: string) => v && !v.startsWith('0001') ? new Date(v).toLocaleString() : '—'
const safeLink = (v: string) => /^https?:\/\//i.test(v) ? v : undefined
const collectionLabel = { source: '更新来源快照', reused: '复用来源快照', independent: '独立采集' }
function collectionMode(run?: CollectorRun) {
  if (run?.retry) return <small className="col-block">{run.retry.open ? '已熔断' : '退避中'} · 连续失败 {run.retry.failures} 次</small>
  return run?.collection_mode && <small className="col-block">{collectionLabel[run.collection_mode]}</small>
}
const statusLabel: Record<string, string> = { queued: '排队中', success: '成功', running: '运行中', failed: '失败', pending: '等待发送', retry: '等待重试', sent: '已发送', cancelled: '已取消' }
const emptyRule = (): CollectorRule => ({ id: '', name: '', enabled: true, priority: 10, source: '', target_id: '', match: 'all', conditions: [], action: 'instant', aggregate_minutes: 10 })

export function CollectorPage() {
  const { canAll, can, user, ready } = usePerm()
  const [params, setParams] = useSearchParams()
  const showWebhooks = params.get('tab') === 'webhooks'
  const [personalTab, setTab] = useState(0)
  const tab = showWebhooks ? 7 : personalTab
  function selectTab(i: number) {
    if (i !== 7) setTab(i)
    if (showWebhooks !== (i === 7)) {
      const next = new URLSearchParams(params)
      if (i === 7) next.set('tab', 'webhooks')
      else next.delete('tab')
      setParams(next)
    }
    setFilter('')
    setSource('')
  }
  const [owner, setOwner] = useState('')
  const currentOwner = useRef(owner)
  currentOwner.current = owner
  const generation = useRef(0)
  const [users, setUsers] = useState<{ id: string; username: string; display_name: string }[]>([])
  const [targets, setTargets] = useState<CollectorTarget[]>([])
  const [rules, setRules] = useState<CollectorRule[]>([])
  const [statuses,setStatuses]=useState<CollectorRun[]>([])
  const [runs, setRuns] = useState<CollectorRun[]>([])
  const [items, setItems] = useState<WorkItem[]>([])
  const [deliveries, setDeliveries] = useState<Delivery[]>([])
  const [loading, setLoading] = useState(false)
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  const [message, setMessage] = useState('')
  const [filter, setFilter] = useState('')
  const [source, setSource] = useState('')
  const [targetDraft, setTargetDraft] = useState<CollectorTarget | null>(null)
  const [ruleDraft, setRuleDraft] = useState<CollectorRule | null>(null)
  const [ruleResults, setRuleResults] = useState<WorkEvent[] | null>(null)
  const [selectedRun, setSelectedRun] = useState<CollectorRun | null>(null)
  const [showImport, setShowImport] = useState(false)
  const [importKind, setImportKind] = useState('sheets')
  const [importText, setImportText] = useState('')
  const [importResult, setImportResult] = useState<Awaited<ReturnType<typeof importCollector>> | null>(null)
  const [registry, setRegistry] = useState<SourceList>({items: []})
  const [sourceDraft, setSourceDraft] = useState<PublicSource | null>(null)
  const [events, setEvents] = useState<WorkEvent[]>([])
  const canManageUsers = canAll('collector.subscription.manage') && canAll('user.read')
  const permitted = (p: string) => owner ? canAll(p) : can(p)
  const canEdit = permitted('collector.subscription.manage')
  const canRule = permitted('collector.rule.manage')
  const canRead = permitted('collector.source.read')
  const canHistory = permitted('collector.history.read')
  const canRun = permitted('collector.source.run')
  const visibleTabs = [0,6,1,2,3,4,5,7].filter(i => [true, canEdit, canRule, canEdit, canHistory, true, canRead, true][i])
  async function load() {
    const requestedOwner = owner
    const request = ++generation.current
    if (requestedOwner !== currentOwner.current) return
    setLoading(true); setError('')
    try {
      const empty = {items: []}
      const [t, r, run, work, notifications, sources, changes, current] = await Promise.all([
        canEdit ? collectorRecords<CollectorTarget>('target', owner) : empty,
        canRule ? collectorRecords<CollectorRule>('rule', owner) : empty,
        canHistory ? collectorRecords<CollectorRun>('run', owner) : empty,
        canEdit ? collectorItems(owner) : empty,
        canHistory ? collectorRecords<Delivery>('delivery', owner) : empty,
        canRead ? listSources(owner) : empty,
        canHistory ? collectorRecords<WorkEvent>('event', owner) : empty,
        canHistory ? collectorRecords<CollectorRun>('run_status', owner) : empty,
      ])
      if (request !== generation.current || requestedOwner !== currentOwner.current) return
      setRegistry(sources); setEvents(changes.items); setTargets(t.items); setRules(r.items); setStatuses(current.items); setRuns(run.items); setItems(work.items); setDeliveries(notifications.items)
    } catch (e) { if (request === generation.current && requestedOwner === currentOwner.current) setError(e instanceof Error ? e.message : String(e)) }
    finally { if (request === generation.current && requestedOwner === currentOwner.current) setLoading(false) }
  }
  useEffect(() => {
    if (!visibleTabs.includes(tab)) setTab(0)
    setSourceDraft(null); setRegistry({items: []}); setEvents([]); setTargets([]); setRules([]); setRuns([]); setStatuses([]); setItems([]); setDeliveries([]); setMessage('')
    if (!showWebhooks) void load()
    setTargetDraft(null); setRuleDraft(null); setSelectedRun(null); setRuleResults(null)
    return () => { generation.current++ }
  }, [owner, ready, canEdit, canRule, canRead, canHistory, showWebhooks])
  useEffect(() => {
    if (showWebhooks || !statuses.some(r => r.status === 'queued' || r.status === 'running')) return
    const timer = window.setInterval(() => void load(), 5000)
    return () => window.clearInterval(timer)
  }, [owner, statuses, showWebhooks])
  useEffect(() => {
    if (canManageUsers && !showWebhooks) apiGet<{ items: typeof users }>('/users').then(r => setUsers(r.items || [])).catch(() => {})
  }, [canManageUsers, showWebhooks])
  async function perform(id: string, action: () => Promise<unknown>, success: string) {
    setBusy(id); setError(''); setMessage('')
    const requestedOwner = owner
    try { await action(); if (requestedOwner === currentOwner.current) { setMessage(success); await load() } }
    catch (e) { if (requestedOwner === currentOwner.current) setError(e instanceof Error ? e.message : String(e)) }
    finally { setBusy('') }
  }
  const latest = useMemo(() => {
    const map = new Map<string, CollectorRun>()
    for (const r of [...statuses,...runs]) if (!map.has(r.target_id)) map.set(r.target_id, r)
    return map
  }, [statuses,runs])
  const selectedEvents = selectedRun?.events ?? events.filter(e => selectedRun?.event_ids?.includes(e.id))
  const visibleTargets = targets.filter(t => (!source || t.source === source) && t.name.toLowerCase().includes(filter.toLowerCase()))
  const visibleItems = items.filter(i => (!source || i.source === source) && `${i.title} ${i.status}`.toLowerCase().includes(filter.toLowerCase()))
  const failed = [...latest.values()].filter(r => r.status === 'failed')
  const summary = registry.stats
  const stats = [
    ['公共采集源', registry.items.length, '当前可查看的范围'],
    ['订阅人数', summary?.users ?? (targets.some(t => t.enabled) ? 1 : 0), summary ? '按用户去重' : '当前账号'],
    ['今日变化', summary?.changes ?? events.filter(e => new Date(e.occurred_at).toDateString() === new Date().toDateString()).length, summary ? '按采集源统计' : '最近 500 条个人记录中'],
    ['运行中', registry.items.filter(s => s.status === '运行中').length, `${failed.length} 个订阅异常`],
    ...(summary?.bytes ? [['存储占用', (summary.bytes/1073741824).toFixed(2)+' GiB', '含索引及可重用空间']] : []),
  ]
  function toolbar() {
    return <div className="col-toolbar"><input aria-label="搜索采集内容" value={filter} onChange={e => setFilter(e.target.value)} placeholder="搜索名称、事项或状态…" />
      <select aria-label="筛选来源" value={source} onChange={e => setSource(e.target.value)}><option value="">全部来源</option>{Object.entries(sourceLabels).map(([k, v]) => <option key={k} value={k}>{v}</option>)}</select></div>
  }
  return <div className="collector-page">
    <div className="col-page-header"><div><span className="col-eyebrow">WORK COLLECTOR · 内置 MCP</span><h1>工作采集中心</h1><p>连接工作来源，让每次变化都有记录，让待办与提醒保持同步。</p></div>
      {!showWebhooks && <div className="col-actions">
        {canManageUsers && <select aria-label="采集配置所属用户" value={owner} disabled={!!busy} onChange={e => setOwner(e.target.value)}><option value="">我的工作来源</option>{users.filter(u => u.id !== user?.id).map(u => <option key={u.id} value={u.id}>{u.display_name || u.username}</option>)}</select>}
        <button type="button" className="btn-ghost" disabled={loading} onClick={() => void load()}>{loading ? '刷新中…' : '刷新'}</button>
        {canEdit && <button type="button" className="btn-primary" onClick={() => setTargetDraft(freshTarget())}>＋ 添加扫描目标</button>}
      </div>}
    </div>
    {!showWebhooks && error && <div className="col-alert error" role="alert">{error}</div>}
    {!showWebhooks && message && <div className="col-alert good" role="status">{message}</div>}
    <nav className="col-tabs" aria-label="工作采集管理">{visibleTabs.map(i => <button type="button" key={i} className={tab === i ? 'active' : ''} onClick={() => selectTab(i)}>{tabs[i]}</button>)}</nav>
    {tab === 0 && <>
      <div className="col-stats">{stats.map(([label, n, desc]) => <article key={label}><span>{label}</span><strong>{n}</strong><small>{desc}</small></article>)}</div>
      {canEdit && !targets.length && !loading ? <div className="col-empty col-welcome"><span className="col-empty-icon">↗</span><h2>从一个工作来源开始</h2><p>添加表格或 Wiki 文档。系统自动登记或复用公共源，授权后开始采集。</p>
        <div className="col-actions"><button className="btn-ghost" onClick={() => setTab(5)}>配置个人授权</button><button className="btn-primary" onClick={() => setTargetDraft(freshTarget())}>添加订阅</button></div></div> :
        <div className="col-overview-grid"><section className="col-card"><div className="col-card-title"><h2>来源运行状态</h2>{canEdit && <button className="btn-ghost btn-sm" onClick={() => setTab(1)}>管理订阅</button>}</div>
          {targets.map(t => { const r = latest.get(t.id); return <div className="col-source-row" key={t.id}><span className={`col-source-mark ${t.source}`}>{sourceLabels[t.source]?.slice(0, 1)}</span><div><strong>{t.name}</strong><p>{sourceLabels[t.source]} · {r ? `最近采集 ${date(r.finished_at)}` : '尚未采集'}</p></div><span className={`col-status ${r?.status === 'failed' ? 'bad' : t.enabled ? 'good' : ''}`}>{!t.enabled ? '已暂停' : r ? statusLabel[r.status] : '等待首轮'}</span></div> })}
        </section><section className="col-card"><h2>需要关注</h2>{failed.length ? failed.map(r => <div className="col-issue" key={r.id}><strong>{r.target_name}</strong><p>{r.error}</p><button className="btn-ghost btn-sm" onClick={() => setSelectedRun(r)}>查看详情</button></div>) : <div className="col-empty"><h3>暂未发现采集异常</h3><p>授权过期、字段缺失和连接失败会出现在这里。</p></div>}</section></div>}
    </>}
    {tab === 6 && canRead && <section className="col-card">
      <div className="col-card-title"><div><h2>公共采集源</h2><p className="col-muted">相同资源与读取范围只采集一次。最后一个订阅暂停后自动停采，重新启用订阅后恢复。</p></div></div>
      {toolbar()}
      <div className="table-wrapper"><table className="table"><thead><tr><th>资源与范围</th><th>采集周期</th><th>订阅人数</th><th>运行状态</th><th>操作</th></tr></thead><tbody>
        {registry.items.filter(s => (!source || s.source === source) && (s.name+s.url).toLowerCase().includes(filter.toLowerCase())).map(s =>
          <tr key={s.id}>
            <td><strong>{s.name}</strong><small className="col-block">{sourceLabels[s.source]} · <a href={safeLink(s.url)} target="_blank" rel="noreferrer">{s.url || '未配置站点'}</a></small>
              <small className="col-block">{s.config?.jql || s.config?.range}</small></td>
            <td>{s.cron || `每 ${s.interval_minutes} 分钟`}<small className="col-block">{s.timezone}</small></td>
            <td>{s.subscribers}</td>
            <td><span className={`col-status ${s.status === '运行中' ? 'good' : 'warn'}`}>{s.status}</span><small className="col-block">{date(s.last?.finished_at)}</small>
              {s.enabled && s.last?.retry && <small className="col-block">连续失败 {s.last.retry.failures} 次 · 下次尝试 {date(s.last.retry.next_at)}</small>}</td>
            <td><div className="col-actions">
              {s.mine && canEdit && <button className="btn-ghost btn-sm" onClick={() => {setFilter(targets.find(t => t.id === s.mine)?.name || ''); setSource(s.source); setTab(1)}}>查看订阅</button>}
              {!s.mine && canEdit && s.config && <button className="btn-ghost btn-sm" onClick={() => setTargetDraft({...freshTarget(),source:s.source,url:s.url,name:s.name,config:{...s.config,identity:'auto',only_mine:true} ,interval_minutes:s.interval_minutes,cron:s.cron,timezone:s.timezone,source_id:s.id})}>订阅</button>}
              {canAll('collector.source.update') && <button className="btn-ghost btn-sm" onClick={() => setSourceDraft(s)}>管理</button>}
              {canAll('collector.source.delete') && <button className="btn-ghost btn-sm" disabled={!!s.subscriptions || !!busy} onClick={() => {if (window.confirm(`删除无订阅的公共源“${s.name}”？`)) void perform(s.id, () => deleteSource(s.id),'公共源已删除')}}>删除</button>}
            </div></td>
          </tr>)}
      </tbody></table></div>
      {!registry.items.length && <p className="col-empty">暂无可查看的公共源。添加订阅时会自动登记。</p>}
    </section>}
    {sourceDraft && <div className="modal-backdrop"><div className="col-dialog" role="dialog" aria-modal="true" aria-label="管理公共源">
      <h2>管理公共源</h2><p className="col-muted">修改将影响该来源的全部订阅。地址或读取范围变更时，请另建订阅并重新授权。</p>
      <label className="col-field">名称<input value={sourceDraft.name} onChange={e => setSourceDraft({...sourceDraft,name:e.target.value})}/></label>
      <label className="col-field">间隔（分钟）<input type="number" min="1" max="10080" value={sourceDraft.interval_minutes} onChange={e => setSourceDraft({...sourceDraft,interval_minutes:Number(e.target.value)})}/></label>
      <label className="col-field">Cron 表达式（填写后优先）<input value={sourceDraft.cron} onChange={e => setSourceDraft({...sourceDraft,cron:e.target.value})}/></label>
      <label className="col-check"><input type="checkbox" checked={sourceDraft.enabled} onChange={e => setSourceDraft({...sourceDraft,enabled:e.target.checked})}/>启用公共源</label>
      {error && <p role="alert">{error}</p>}
      <div className="col-actions"><button className="btn-ghost" onClick={() => setSourceDraft(null)}>取消</button>
        <button className="btn-primary" disabled={!!busy} onClick={() => void perform(sourceDraft.id,async () => {await updateSource(sourceDraft);setSourceDraft(null)},'已更新公共源')}>保存</button></div>
    </div></div>}
    {tab === 1 && <section className="col-card">{toolbar()}
      <div className="table-wrapper"><table className="table"><thead><tr><th>扫描目标</th><th>身份与周期</th><th>最近结果</th><th>下次扫描</th><th>操作</th></tr></thead><tbody>
        {visibleTargets.map(t => { const run = latest.get(t.id); return <tr key={t.id}><td><strong>{t.name}</strong><small className="col-block">{sourceLabels[t.source]} · {t.enabled ? '已启用' : '已暂停'}</small></td><td>{['wiki','sheet','bitable'].includes(t.source) && !t.config.search_only ? (t.app_read_allowed ? '公共采集' : '待授权') : t.config.identity === 'auto' ? '自动选择身份' : t.config.identity === 'app' ? '应用身份' : '个人身份'}<small className="col-block">{t.cron || `每 ${t.interval_minutes} 分钟`}</small></td>
          <td><span className={`col-status ${run?.status === 'failed' ? 'bad' : run?.status === 'success' ? 'good' : ''}`}>{run ? `${statusLabel[run.status]} · ${run.count} 条` : '尚未采集'}</span>{collectionMode(run)}</td><td>{t.enabled ? date(run?.next_at) : '—'}</td><td><div className="col-actions">
            {canEdit && <><button className="btn-ghost btn-sm" onClick={() => setTargetDraft(t)}>配置</button><button className="btn-ghost btn-sm" disabled={!canRun || !!busy || (!!t.source_id && (!t.enabled || !t.app_read_allowed)) || !!t.config.search_only || ['queued', 'running'].includes(run?.status || '')} onClick={() => void perform(t.id, () => scanTarget(t.id, owner), '已加入扫描队列，运行结果会自动刷新。')}>{t.config.search_only ? '仅用于搜索' : busy === t.id ? '排队中…' : '立即扫描'}</button>
              <button className="btn-ghost btn-sm" disabled={!!busy} onClick={() => { if (window.confirm(`删除扫描目标“${t.name}”及其订阅？其他用户的订阅和已有运行记录会保留。`)) void perform(t.id, () => deleteCollectorRecord('target', t.id, owner), '扫描目标已删除。') }}>删除</button></>}</div></td></tr> })}
        {!visibleTargets.length && <tr><td colSpan={5}><div className="col-empty">没有符合条件的扫描目标</div></td></tr>}
      </tbody></table></div>
      {canEdit && can('collector.source.create') && !owner && <button className="btn-ghost" onClick={() => { setShowImport(true); setImportResult(null) }}>导入原采集器配置</button>}
    </section>}
    {tab === 2 && <section className="col-card"><div className="col-card-title"><div><h2>变更如何通知</h2><p className="col-muted">按优先级匹配第一条规则。未命中时只记录；首次扫描默认建立基线。</p></div>{canRule && <button className="btn-primary" onClick={() => { setRuleDraft(emptyRule()); setRuleResults(null) }}>＋ 新建规则</button>}</div>
      {!rules.length && <div className="col-empty"><h3>先定义一条关注规则</h3><p>例如：状态发生变化时通知我，或把 Wiki 更新合并发送。</p></div>}
      {rules.map(rule => <div className="col-rule-row" key={rule.id}><span className="col-rule-priority">{rule.priority}</span><div><strong>{rule.name}</strong><p>{sourceLabels[rule.source] || '全部来源'} · {rule.conditions.length} 个条件 · {rule.match === 'any' ? '任一满足' : '全部满足'}</p></div>
        <span className="col-status">{!rule.enabled ? '已停用' : rule.action === 'record' ? '仅记录' : rule.action === 'batched' ? `${rule.aggregate_minutes} 分钟合并` : '即时通知'}</span>{canRule && <button className="btn-ghost" onClick={() => { setRuleDraft(structuredClone(rule)); setRuleResults(null) }}>编辑</button>}</div>)}
    </section>}
    {tab === 3 && <section className="col-card">{toolbar()}<div className="table-wrapper"><table className="table"><thead><tr><th>工作事项</th><th>来源</th><th>负责人</th><th>状态</th><th>截止日期</th><th>更新时间</th></tr></thead><tbody>
      {visibleItems.map(item => <tr key={item.id}><td>{safeLink(item.url) ? <a href={safeLink(item.url)} target="_blank" rel="noreferrer">{item.title || item.id} ↗</a> : item.title || item.id}</td><td>{sourceLabels[item.source]}</td><td>{item.assignees?.filter(Boolean).join('、') || '—'}</td><td><span className={`col-status ${item.done ? 'good' : ''}`}>{item.status || '—'}</span></td><td>{item.due_date || '—'}</td><td>{date(item.updated_at)}</td></tr>)}
      {!visibleItems.length && <tr><td colSpan={6}><div className="col-empty">暂无事项。完成首次采集后，工作内容会出现在这里。</div></td></tr>}
    </tbody></table></div></section>}
    {tab === 4 && <>
      <p className="col-muted">仅保留最近 30 天有变化或失败的运行摘要。无变化时只更新最新状态。Jira 直转消息不留存。</p>
      <section className="col-card"><h2>变化与规则匹配</h2>
        {events.length ? events.map(e => <details key={e.id} className="col-event"><summary>{date(e.occurred_at)} · {e.item.title || e.item.external_id} · {e.rule_id ? rules.find(r => r.id === e.rule_id)?.name || '已命中规则' : '未命中'}</summary>
          <p>{e.changed_fields?.join('、')} · {e.reason}</p></details>) : <p className="col-muted">尚无变更。</p>}
      </section>
      <section className="col-card"><h2>采集记录</h2>
        <p className="col-muted">使用统一飞书应用时，相同来源、配置和可见范围的订阅可复用快照。每位用户的规则和通知独立处理。</p>
        <div className="table-wrapper"><table className="table"><thead><tr><th>时间</th><th>目标</th><th>结果</th><th>事项 / 变更</th><th>详情</th></tr></thead><tbody>
        {runs.map(run => <tr key={run.id}><td>{date(run.started_at)}</td><td>{run.target_name}{collectionMode(run)}</td><td><span className={`col-status ${run.status === 'failed' ? 'bad' : 'good'}`}>{statusLabel[run.status]}</span></td><td>{run.count} / {run.changes}</td><td><button className="btn-ghost btn-sm" onClick={() => setSelectedRun(run)}>查看过程</button></td></tr>)}
        {!runs.length && <tr><td colSpan={5}><div className="col-empty">暂无运行记录</div></td></tr>}
      </tbody></table></div></section>
      <section className="col-card"><h2>通知投递</h2>{deliveries.length ? deliveries.map(d => <div className="col-source-row" key={d.id}><div><strong>{d.events?.[0]?.item.title || '工作变更通知'}</strong><p>{d.events?.length || 0} 条事件 · 已尝试 {d.attempts} 次 {d.error && `· ${d.error}`}</p></div><span className={`col-status ${d.status === 'sent' ? 'good' : 'warn'}`}>{statusLabel[d.status]}</span>{canEdit && ['retry', 'failed'].includes(d.status) && <button className="btn-ghost btn-sm" disabled={!!busy} onClick={() => void perform(d.id, () => retryDelivery(d.id, owner), '已安排重新投递。')}>重试</button>}</div>) : <p className="col-muted">尚未生成通知。</p>}</section>
    </>}
    {tab === 5 && <><p className="col-muted">这里管理当前登录用户的个人凭证。管理员管理其他用户的扫描配置时，也不会看到对方的密钥。</p><CollectorIdentity /></>}
    {showWebhooks && <CollectorWebhooks />}
    {targetDraft && <CollectorTargetEditor initial={targetDraft} owner={owner} onClose={() => setTargetDraft(null)} onSaved={() => { setTargetDraft(null); setMessage('扫描目标已保存。'); void load() }} />}
    {ruleDraft && <div className="modal-backdrop"><div className="col-dialog" role="dialog" aria-modal="true" aria-label="编辑通知规则">
      <div className="col-card-title"><h2>{ruleDraft.id ? '编辑规则' : '新建关注规则'}</h2><button className="btn-ghost" onClick={() => setRuleDraft(null)}>关闭</button></div>
      {error && <div role="alert" className="col-alert error">{error}</div>}
      <div className="col-grid-2"><label className="col-field">名称<input value={ruleDraft.name} onChange={e => setRuleDraft({ ...ruleDraft, name: e.target.value })} /></label><label className="col-field">优先级（小值优先）<input type="number" value={ruleDraft.priority} onChange={e => setRuleDraft({ ...ruleDraft, priority: Number(e.target.value) })} /></label>
        <label className="col-field">来源<select value={ruleDraft.source} onChange={e => setRuleDraft({ ...ruleDraft, source: e.target.value })}><option value="">全部来源</option>{Object.entries(sourceLabels).map(([k, v]) => <option key={k} value={k}>{v}</option>)}</select></label>
        <label className="col-field">扫描目标<select value={ruleDraft.target_id} onChange={e => setRuleDraft({ ...ruleDraft, target_id: e.target.value })}><option value="">全部目标</option>{targets.map(t => <option key={t.id} value={t.id}>{t.name}</option>)}</select></label>
      </div>
      {ruleDraft.migration_note && <p className="col-alert warn">{ruleDraft.migration_note}</p>}
      {ruleDraft.legacy_when && <details><summary>保留的旧规则条件（同时生效）</summary><pre>{JSON.stringify(ruleDraft.legacy_when,null,2)}</pre></details>}
      <label className="col-field">匹配方式<select value={ruleDraft.match} onChange={e => setRuleDraft({ ...ruleDraft, match: e.target.value })}><option value="all">所有条件满足</option><option value="any">任一条件满足</option></select></label>
      {ruleDraft.conditions.map((cond, i) => <div className="col-condition" key={i}><input aria-label={`条件 ${i + 1} 字段`} list="col-condition-fields" value={cond.field} onChange={e => setRuleDraft({ ...ruleDraft, conditions: ruleDraft.conditions.map((v, n) => n === i ? { ...v, field: e.target.value } : v) })} placeholder="字段名，如 status 或 状态" />
        <select aria-label={`条件 ${i + 1} 运算符`} value={cond.operator} onChange={e => setRuleDraft({ ...ruleDraft, conditions: ruleDraft.conditions.map((v, n) => n === i ? { ...v, operator: e.target.value } : v) })}>{Object.entries({ equals: '等于', not_equals: '不等于', contains: '包含', changed: '发生变化', in: '属于列表', is_me: '是我', due_within: 'N 天内到期', exists: '有值' }).map(([v, label]) => <option key={v} value={v}>{label}</option>)}</select>
        <input aria-label={`条件 ${i + 1} 值`} disabled={['changed', 'is_me', 'exists'].includes(cond.operator)} value={cond.value} onChange={e => setRuleDraft({ ...ruleDraft, conditions: ruleDraft.conditions.map((v, n) => n === i ? { ...v, value: e.target.value } : v) })} placeholder="条件值" />
        <button className="btn-ghost" aria-label={`移除条件 ${i + 1}`} onClick={() => setRuleDraft({ ...ruleDraft, conditions: ruleDraft.conditions.filter((_, n) => n !== i) })}>×</button></div>)}
      <datalist id="col-condition-fields">{['source', 'event_kind', 'title', 'status', 'assignee', 'due_date', '状态', '开发人', '验收人'].map(f => <option key={f} value={f} />)}</datalist>
      <button className="btn-ghost" onClick={() => setRuleDraft({ ...ruleDraft, conditions: [...ruleDraft.conditions, { field: 'status', operator: 'changed', value: '' }] })}>＋ 添加条件</button>
      <div className="col-grid-2"><label className="col-field">命中后<select value={ruleDraft.action} onChange={e => setRuleDraft({ ...ruleDraft, action: e.target.value })}><option value="record">仅记录</option><option value="instant">即时通知</option><option value="batched">合并通知</option></select></label>{ruleDraft.action === 'batched' && <label className="col-field">合并窗口（分钟）<input type="number" min={1} max={1440} value={ruleDraft.aggregate_minutes} onChange={e => setRuleDraft({ ...ruleDraft, aggregate_minutes: Number(e.target.value) })} /></label>}</div>
      <label className="col-check"><input type="checkbox" checked={ruleDraft.enabled} onChange={e => setRuleDraft({ ...ruleDraft, enabled: e.target.checked })} />启用这条规则</label>
      {ruleResults && <div className="col-rule-preview"><strong>最近 {ruleResults.length} 条事件的匹配结果</strong>{ruleResults.slice(0, 15).map(e => <p key={e.id}>{e.item.title}：{e.reason}</p>)}{!ruleResults.length && <p>暂无历史事件，请先完成一次采集。</p>}</div>}
      <div className="col-actions">
        <button className="btn-ghost" disabled={!!busy} onClick={async () => { setBusy('rule-preview'); setError(''); try { setRuleResults((await previewRule(ruleDraft, owner)).items) } catch (e) { setError(String(e)) } finally { setBusy('') } }}>试运行规则</button>
        <button className="btn-primary" disabled={!!busy || !ruleDraft.name} onClick={() => void perform('rule-save', async () => { await saveRule(ruleDraft, owner); setRuleDraft(null) }, '规则已保存。')}>保存规则</button>
        {ruleDraft.id && <button className="btn-ghost" disabled={!!busy} onClick={() => { if (window.confirm('删除这条规则？')) void perform('rule-delete', async () => { await deleteCollectorRecord('rule', ruleDraft.id, owner); setRuleDraft(null) }, '规则已删除。') }}>删除规则</button>}
      </div>
    </div></div>}
    {selectedRun && <div className="modal-backdrop"><div className="col-dialog" role="dialog" aria-modal="true" aria-label="采集运行详情"><div className="col-card-title"><h2>{selectedRun.target_name}</h2><button className="btn-ghost" onClick={() => setSelectedRun(null)}>关闭</button></div><p>{date(selectedRun.started_at)} · {statusLabel[selectedRun.status]} · {selectedRun.count} 条记录 / {selectedRun.changes} 条变化</p>{selectedRun.read_identity && <p>读取身份：{selectedRun.read_identity === 'app' ? '统一飞书应用' : '个人飞书账号'}</p>}
        {selectedRun.collection_mode && <p>{collectionLabel[selectedRun.collection_mode]}{selectedRun.source_scanned_at && ` · 来源采集于 ${date(selectedRun.source_scanned_at)}`}</p>}
        {selectedRun.error && <div className="col-alert error">{selectedRun.error}</div>}
        {selectedRun.retry && <p className="col-muted">本次已连续失败 {selectedRun.retry.failures} 次，{selectedRun.retry.open ? '触发熔断' : '延长重试间隔'}，计划于 {date(selectedRun.retry.next_at)} 再尝试。修复配置后可手动扫描。</p>}
      {selectedEvents.map(e => <article className="col-event" key={e.id}><strong>{e.item.title || e.item.external_id}</strong><p>{({ created: '新增', updated: '更新', removed: '移出监听范围' } as Record<string, string>)[e.event_kind] || e.event_kind} · {e.changed_fields.map(field => e.item.field_names?.[field] ? `${e.item.field_names[field]}（${field}）` : field).join('、')}</p><small>{e.reason}</small></article>)}
      {!selectedEvents.length && <p className="col-muted">{selectedRun.changes ? '详情不在最近的变更列表内。' : '本轮没有记录变更。'}</p>}</div></div>}
    {showImport && <div className="modal-backdrop"><div className="col-dialog" role="dialog" aria-modal="true" aria-label="导入原采集器配置"><div className="col-card-title"><h2>导入原采集器配置</h2><button className="btn-ghost" onClick={() => { setShowImport(false); setImportText('') }}>关闭</button></div><p>先检查映射结果再导入。扫描目标和规则以停用状态保存，配置好个人身份后再启用。</p>
      <label className="col-field">配置类型<select value={importKind} onChange={e => { setImportKind(e.target.value); setImportResult(null) }}>{['sheets', 'wiki', 'rules', 'people'].map(k => <option key={k} value={k}>{k}.yaml</option>)}</select></label>
      <label className="col-field">YAML 内容<textarea rows={12} value={importText} onChange={e => { setImportText(e.target.value); setImportResult(null) }} /></label>
      {error && <div className="col-alert error">{error}</div>}
      {importResult && <div className="col-rule-preview"><p>{importResult.targets?.length || 0} 个扫描目标 · {importResult.rules?.length || 0} 条规则{importResult.person ? ' · 1 份个人配置' : ''}</p>{importResult.warnings?.map((w, i) => <p key={i}>{w}</p>)}<details><summary>查看映射结果</summary><pre>{JSON.stringify({ targets: importResult.targets, rules: importResult.rules, person: importResult.person }, null, 2)}</pre></details></div>}
      <div className="col-actions"><button className="btn-ghost" disabled={!!busy || !importText} onClick={async () => { setBusy('import-preview'); setError(''); try { setImportResult(await importCollector(importKind, importText, false)) } catch (e) { setError(String(e)) } finally { setBusy('') } }}>检查配置</button>
        <button className="btn-primary" disabled={!!busy || !importResult} onClick={() => void perform('import', async () => { await importCollector(importKind, importText, true); setImportText(''); setShowImport(false) }, '配置已导入，请复核后启用。')}>确认导入</button></div>
    </div></div>}
  </div>
}
