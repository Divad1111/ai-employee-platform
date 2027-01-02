/**
 * 自动化任务：定时 / 日历链 / Webhook。
 * - 定时：周期类型 + 自选时刻（非写死 09:00）
 * - 日历：月视图带任务数圆点，年月切换
 * - Webhook：创建后密钥卡片；列表展示鉴权/限流等
 */
import { FormEvent, type ReactNode, useEffect, useMemo, useRef, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import './automations.css'
import { DeliveryDetails, exampleBody, SavedWebhookEditor, WebhookEditor } from './WebhookEditor'
import { policyOf } from './WebhookSecurity'
import { apiGet } from '../api/client'
import {
  Automation,
  AutomationRun,
  CalendarItem,
  createAutomation,
  deleteAutomation,
  listAutomations,
  listCalendarItems,
  listRuns,
  putCalendarItems,
  rotateSecrets,
  runAutomation,
  updateAutomation,
} from '../api/automation'
import { IconClock, IconMaximize, IconMinimize, IconPlus, IconRefresh, IconTrash, IconPlug } from '../components/Icons'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { formatJobLimit, JobTimeoutField } from '../components/JobTimeoutField'
import { SearchableSelect } from '../components/SearchableSelect'
import { usePerm } from '../stores/permissions'
import { copyToClipboard } from '../lib/clipboard'
import { formatDateTime, localTimeZone, timeZoneLabel, zonedYMD } from '../lib/time'

type Tab = 'cron' | 'calendar' | 'webhook'

/** 必填标签：文字与红星同一行 */
function FieldLabel(props: { children: ReactNode; required?: boolean }) {
  return (
    <span className="field-caption">
      {props.children}
      {props.required ? (
        <span className="req-star" title="必填" aria-label="必填">
          *
        </span>
      ) : null}
    </span>
  )
}

type DeleteTarget = { id: string; name: string }

const tabs = [
  { key: 'cron', hint: '按周期执行，也可手动触发', icon: <IconClock size={20} /> },
  { key: 'calendar', hint: '按日期安排多步任务', icon: (
    <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round">
      <rect x="3" y="5" width="18" height="16" rx="3" />
      <path d="M7 3v4M17 3v4M3 10h18M8 15h2m4 0h2" />
    </svg>
  ) },
  { key: 'webhook', hint: '接收外部请求并触发任务', icon: <IconPlug size={20} /> },
] as const

const TAB_LABEL: Record<Tab, string> = {
  cron: '定时任务',
  calendar: '日历任务',
  webhook: 'Webhook',
}

const WEEKDAYS = [
  { v: 1, label: '周一' },
  { v: 2, label: '周二' },
  { v: 3, label: '周三' },
  { v: 4, label: '周四' },
  { v: 5, label: '周五' },
  { v: 6, label: '周六' },
  { v: 0, label: '周日' },
]

const MONTHS = Array.from({ length: 12 }, (_, i) => ({ v: i + 1, label: `${i + 1} 月` }))

/** 常用时刻快捷选项（仅填入时/分，不强制 09:00） */
const TIME_QUICK = [
  { h: 0, m: 0, label: '00:00' },
  { h: 8, m: 0, label: '08:00' },
  { h: 9, m: 0, label: '09:00' },
  { h: 12, m: 0, label: '12:00' },
  { h: 14, m: 30, label: '14:30' },
  { h: 18, m: 0, label: '18:00' },
  { h: 22, m: 0, label: '22:00' },
]

function daysInMonth(year: number, month: number) {
  return new Date(year, month + 1, 0).getDate()
}

function pad2(n: number) {
  return n < 10 ? `0${n}` : String(n)
}

function formatDate(y: number, m: number, d: number) {
  return `${y}-${pad2(m + 1)}-${pad2(d)}`
}

/** 统一为 YYYY-MM-DD，兼容后端偶发带时间的返回 */
function normalizeRunDate(raw: string | undefined | null): string {
  if (!raw) return ''
  const s = String(raw).trim()
  if (/^\d{4}-\d{2}-\d{2}/.test(s)) return s.slice(0, 10)
  const d = new Date(s)
  if (Number.isNaN(d.getTime())) return s.slice(0, 10)
  return formatDate(d.getFullYear(), d.getMonth(), d.getDate())
}

function buildCronExpr(opts: {
  preset: string
  hour: number
  minute: number
  weekday: number
  day: number
  month: number
  customExpr: string
}): string {
  if (opts.preset === 'custom') return opts.customExpr.trim()
  const h = Math.min(23, Math.max(0, opts.hour))
  const m = Math.min(59, Math.max(0, opts.minute))
  switch (opts.preset) {
    case 'daily':
      return `${m} ${h} * * *`
    case 'weekly':
      return `${m} ${h} * * ${opts.weekday}`
    case 'monthly':
      return `${m} ${h} ${opts.day} * *`
    case 'yearly':
      return `${m} ${h} ${opts.day} ${opts.month} *`
    default:
      return `${m} ${h} * * *`
  }
}

function describeCron(cfg: Record<string, unknown>): string {
  const expr = String(cfg.expr || '')
  const preset = String(cfg.preset || '')
  const hour = cfg.hour != null ? Number(cfg.hour) : null
  const minute = cfg.minute != null ? Number(cfg.minute) : null
  const timeStr =
    hour != null && minute != null
      ? `${pad2(hour)}:${pad2(minute)}`
      : expr
        ? (() => {
            const p = expr.split(/\s+/)
            return p.length >= 2 ? `${pad2(Number(p[1]) || 0)}:${pad2(Number(p[0]) || 0)}` : ''
          })()
        : ''

  const wd = WEEKDAYS.find((w) => w.v === Number(cfg.weekday))?.label
  switch (preset) {
    case 'daily':
      return `每日 ${timeStr || '—'}`.trim()
    case 'weekly':
      return `每${wd || '周'} ${timeStr || '—'}`.trim()
    case 'monthly':
      return `每月 ${cfg.day || 1} 日 ${timeStr || '—'}`.trim()
    case 'yearly':
      return `每年 ${cfg.month || 1} 月 ${cfg.day || 1} 日 ${timeStr || '—'}`.trim()
    case 'custom':
      return expr || '自定义'
    default:
      return expr || preset || '—'
  }
}

export function AutomationsPage() {
  const [params] = useSearchParams()
  const [tab, setTab] = useState<Tab>(params.get('tab') === 'webhook' ? 'webhook' : 'cron')
  return (
    <div className="page auto-page">
      <AutomationPanel key={tab} tab={tab} onSelect={setTab} />
    </div>
  )
}

function AutomationPanel({ tab, onSelect }: { tab: Tab; onSelect: (tab: Tab) => void }) {
  const { user, ready, can, canAll } = usePerm()
  const writable = can('automation.write')
  const canEdit = (item: Automation) => writable && (canAll('automation.write') || (!!user?.id && item.created_by === user.id))
  const [items, setItems] = useState<Automation[]>([])
  const [employees, setEmployees] = useState<Array<{ id: string; name: string }>>([])
  const [error, setError] = useState('')
  const [msg, setMsg] = useState('')
  const [loading, setLoading] = useState(true)
  const request = useRef(0)

  async function load() {
    const current = ++request.current
    setLoading(true)
    setError('')
    try {
      const [autoData, empData] = await Promise.all([
        listAutomations(tab),
        apiGet<{ items: Array<{ id: string; name: string }> }>('/employees'),
      ])
      if (request.current !== current) return
      setItems(autoData.items ?? [])
      setEmployees(empData.items ?? [])
    } catch (e) {
      if (request.current === current) setError(e instanceof Error ? e.message : '加载失败')
    } finally {
      if (request.current === current) setLoading(false)
    }
  }

  useEffect(() => { void load() }, [])
  const empMap = useMemo(() => Object.fromEntries(employees.map((e) => [e.id, e.name])), [employees])
  const Content = { cron: CronTab, calendar: CalendarTab, webhook: WebhookTab }[tab]

  return (
    <>
      <div className="page-header">
        <h1>自动化任务</h1>
        <button type="button" className="btn-ghost" onClick={() => void load()} disabled={loading}>
          <IconRefresh size={16} /> 刷新
        </button>
      </div>
      <div className="auto-tabs" role="tablist" aria-label="自动化任务类型">
        {tabs.map(({ key, hint, icon }, index) => (
          <button
            key={key}
            id={`auto-${key}`}
            type="button"
            role="tab"
            aria-controls="auto-content"
            aria-selected={tab === key}
            tabIndex={tab === key ? 0 : -1}
            onKeyDown={(event) => {
              const position = { ArrowRight: index + 1, ArrowLeft: index - 1, Home: 0, End: tabs.length - 1 }[event.key]
              if (position == null) return
              event.preventDefault()
              const next = tabs[(position + tabs.length) % tabs.length].key
              onSelect(next)
              requestAnimationFrame(() => document.getElementById(`auto-${next}`)?.focus())
            }}
            onClick={() => onSelect(key)}
          >
            <span aria-hidden="true">{icon}</span>
            <strong>{TAB_LABEL[key]}</strong>
            <small>{hint}</small>
          </button>
        ))}
      </div>
      <div id="auto-content" role="tabpanel" aria-labelledby={`auto-${tab}`}>
        {error && <div className="error" role="alert">{error}</div>}
        {msg && !error && <div className="ok-msg" role="status">{msg}</div>}
        {ready && !writable && <p className="muted">当前账号仅可查看自动化任务。</p>}
        <Content items={items} employees={employees} empMap={empMap} writable={writable} canEdit={canEdit}
          onReload={load} onMsg={setMsg} onError={setError} loading={loading} />
      </div>
    </>
  )
}

type TabProps = {
  items: Automation[]
  employees: Array<{ id: string; name: string }>
  empMap: Record<string, string>
  writable: boolean
  loading: boolean
  canEdit: (item: Automation) => boolean
  onReload: () => Promise<void>
  onMsg: (s: string) => void
  onError: (s: string) => void
}

function RuleTimeoutEditor({ rule, tab }: { rule: Automation; tab: TabProps }) {
  const [draft, setDraft] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)

  async function save(event: FormEvent) {
    event.preventDefault()
    setSaving(true)
    try {
      await updateAutomation(rule.id, { timeout_sec: Number(draft) })
      await tab.onReload()
      setDraft(null)
      tab.onMsg('执行时限已更新，下次创建任务时生效')
    } catch (err) {
      tab.onError(err instanceof Error ? err.message : '保存执行时限失败')
    } finally {
      setSaving(false)
    }
  }

  if (draft === null || !tab.canEdit(rule)) {
    return (
      <div className="table-actions">
        <span>单次任务 · {formatJobLimit(rule.timeout_sec)}</span>
        {tab.canEdit(rule) && <button type="button" className="btn-ghost btn-sm" onClick={() => setDraft(String(rule.timeout_sec || ''))}>调整时限</button>}
      </div>
    )
  }
  return (
    <form className="stack-form" onSubmit={save}>
      <JobTimeoutField value={draft} onChange={setDraft} />
      <div className="table-actions">
        <button type="submit" className="btn-sm" disabled={saving}>保存时限</button>
        <button type="button" className="btn-ghost btn-sm" disabled={saving} onClick={() => setDraft(null)}>取消</button>
      </div>
    </form>
  )
}

const RUN_LABEL: Record<string, string> = {
  security_blocked: '安全拦截', pending_review: '待审核', rejected: '审核拒绝',
  triggered: '已触发', job_created: '已创建任务', success: '成功', failed: '失败', blocked: '任务受阻', timeout: '已超时', skipped: '已跳过',
}

const RUN_SOURCE: Record<string, string> = {
  manual: '手动执行', cron: '定时执行', webhook: 'Webhook', webhook_test: '测试投递',
}

function RunHistory({ id, version = 0, onReviewed }: { id: string; version?: number; onReviewed?: () => void }) {
  const [runs, setRuns] = useState<AutomationRun[]>([])
  const [error, setError] = useState('')
  useEffect(() => {
    let active = true
    setError('')
    void listRuns(id).then((r) => {
      if (active) setRuns(r.items ?? [])
    }).catch((err) => {
      if (active) setError(err instanceof Error ? err.message : '读取记录失败')
    })
    return () => { active = false }
  }, [id, version])
  return (
    <div className="auto-history">
      {error || (!runs.length && '暂无执行记录')}
      {runs.map((run) => (
        <div key={run.id}>
          <time>{formatDateTime(run.created_at)}</time>
          <span>{RUN_SOURCE[run.trigger_source] || run.trigger_source}</span>
          <strong>{RUN_LABEL[run.status] || run.status}</strong>
          {run.job_id && <Link to={`/jobs/${run.job_id}`}>查看任务</Link>}
          {run.error && <span className="auto-failure">{run.error}</span>}
          {(run.trigger_source === 'webhook' || run.trigger_source === 'webhook_test') && <DeliveryDetails key={run.status} run={run} onReviewed={onReviewed} />}
        </div>
      ))}
    </div>
  )
}

function CronTab(props: TabProps) {
  const [name, setName] = useState('')
  const [employeeId, setEmployeeId] = useState('')
  const [prompt, setPrompt] = useState('')
  const [preset, setPreset] = useState('daily')
  const [hour, setHour] = useState(9)
  const [minute, setMinute] = useState(0)
  const [weekday, setWeekday] = useState(1)
  const [day, setDay] = useState(1)
  const [month, setMonth] = useState(1)
  const [expr, setExpr] = useState('0 9 * * *')
  const [chatId, setChatId] = useState('')
  const [timeoutSec, setTimeoutSec] = useState('')
  const [runsOf, setRunsOf] = useState<string | null>(null)
  const [editing, setEditing] = useState<Automation | null>(null)
  const [saving, setSaving] = useState(false)
  const [running, setRunning] = useState('')
  const [historyVersion, setHistoryVersion] = useState(0)
  useEffect(() => setHistoryVersion((v) => v + 1), [props.items])
  const editor = useRef<HTMLDivElement>(null)
  const timezone = editing?.timezone || localTimeZone()
  const [deleteTarget, setDeleteTarget] = useState<DeleteTarget | null>(null)
  const [deleting, setDeleting] = useState(false)

  const previewExpr = buildCronExpr({ preset, hour, minute, weekday, day, month, customExpr: expr })

  function fillForm(item: Automation | null) {
    const cfg = item?.trigger_config ?? {}
    const cron = String(cfg.expr || '').trim()
    const parts = cron.split(/\s+/)
    const values = {
      preset: String(cfg.preset || (cron ? 'custom' : 'daily')),
      hour: Number(cfg.hour ?? parts[1]) || 0,
      minute: Number(cfg.minute ?? parts[0]) || 0,
      weekday: Number(cfg.weekday ?? parts[4] ?? 1),
      day: Number(cfg.day ?? parts[2]) || 1,
      month: Number(cfg.month ?? parts[3]) || 1,
      customExpr: cron,
    }
    if (!cron && cfg.hour == null) values.hour = 9
    if (!Number.isFinite(values.weekday)) values.weekday = 1
    // Older rules can store only an expression, or a preset that disagrees with it.
    const useExpr = cron && buildCronExpr(values) !== cron
    setEditing(item)
    setName(item?.name ?? '')
    setEmployeeId(item?.employee_id ?? '')
    setPrompt(item?.prompt ?? '')
    setChatId(item?.notify_chat_id ?? '')
    setTimeoutSec(String(item?.timeout_sec || ''))
    setPreset(useExpr ? 'custom' : values.preset)
    setHour(values.hour)
    setMinute(values.minute)
    setWeekday(values.weekday % 7)
    setDay(values.day)
    setMonth(values.month)
    setExpr(cron || '0 9 * * *')
    if (item) {
      props.onError('')
      props.onMsg('')
      editor.current?.scrollIntoView({ block: 'start' })
      editor.current?.querySelector('input')?.focus()
    }
  }

  async function onSave(e: FormEvent) {
    e.preventDefault()
    if (saving) return
    props.onError('')
    props.onMsg('')
    if (!previewExpr || !employeeId || !name.trim() || !prompt.trim()) {
      props.onError('请填写名称、数字员工、任务内容和有效的调度表达式')
      return
    }
    setSaving(true)
    try {
      const body = {
        name: name.trim(),
        employee_id: employeeId,
        prompt,
        notify_chat_id: chatId.trim(),
        timeout_sec: Number(timeoutSec),
        trigger_config: {
          preset, expr: previewExpr,
          hour: preset !== 'custom' ? hour : undefined,
          minute: preset !== 'custom' ? minute : undefined,
          weekday: preset === 'weekly' ? weekday : undefined,
          day: preset === 'monthly' || preset === 'yearly' ? day : undefined,
          month: preset === 'yearly' ? month : undefined,
        },
      }
      if (editing) await updateAutomation(editing.id, body)
      else await createAutomation({ ...body, trigger_type: 'cron', timezone })
      props.onMsg(`定时任务「${body.name}」已${editing ? '更新' : '创建'}`)
      fillForm(null)
      await props.onReload()
    } catch (err) {
      props.onError(err instanceof Error ? err.message : '保存失败')
    } finally {
      setSaving(false)
    }
  }

  async function runNow(item: Automation) {
    if (running) return
    props.onError('')
    props.onMsg('')
    setRunning(item.id)
    try {
      const run = await runAutomation(item.id)
      props.onMsg(`「${item.name}」已提交执行，任务编号 ${run.job_id}`)
    } catch (err) {
      props.onError(err instanceof Error ? err.message : '立即执行失败')
    } finally {
      setRunning('')
      setRunsOf(item.id)
      setHistoryVersion((value) => value + 1)
    }
  }

  return (
    <div className="detail-grid auto-layout">
      {props.writable && (
        <div ref={editor} className="panel auto-editor">
          <div className="panel-header">
            <div>
              <h2>{editing ? '编辑定时任务' : '新建定时任务'}</h2>
              <p>{editing ? `正在编辑「${editing.name}」` : '选择执行周期和时间，或填写 Cron 表达式。'}</p>
            </div>
            {editing && <button type="button" className="btn-ghost btn-sm" disabled={saving} onClick={() => fillForm(null)}>取消编辑</button>}
          </div>
          <form onSubmit={onSave} className="stack-form">
            <label>
              <FieldLabel required>名称</FieldLabel>
              <input value={name} onChange={(e) => setName(e.target.value)} required />
            </label>
            <label>
              <FieldLabel required>数字员工</FieldLabel>
              <SearchableSelect
                value={employeeId}
                onChange={setEmployeeId}
                options={props.employees.map((em) => ({
                  value: em.id,
                  label: em.name,
                  keywords: em.id,
                }))}
                placeholder="选择或搜索员工…"
                required
              />
            </label>
            <label>
              <FieldLabel required>Prompt</FieldLabel>
              <textarea value={prompt} onChange={(e) => setPrompt(e.target.value)} rows={3} required />
            </label>

            <label>
              <FieldLabel required>周期类型</FieldLabel>
              <select value={preset} onChange={(e) => setPreset(e.target.value)}>
                <option value="daily">每日</option>
                <option value="weekly">每周</option>
                <option value="monthly">每月</option>
                <option value="yearly">每年</option>
                <option value="custom">自定义 cron</option>
              </select>
            </label>

            {preset !== 'custom' && (
              <>
                <div>
                  <div className="muted" style={{ fontSize: 12, marginBottom: 6 }}>
                    常用时刻
                  </div>
                  <div className="auto-chip-row">
                    {TIME_QUICK.map((t) => {
                      const active = hour === t.h && minute === t.m
                      return (
                        <button
                          key={t.label}
                          type="button"
                          className={active ? 'auto-chip is-active' : 'auto-chip'}
                          onClick={() => {
                            setHour(t.h)
                            setMinute(t.m)
                          }}
                        >
                          {t.label}
                        </button>
                      )
                    })}
                  </div>
                </div>
                <div className="auto-time-row">
                  <label>
                    时
                    <select value={hour} onChange={(e) => setHour(Number(e.target.value))}>
                      {Array.from({ length: 24 }, (_, i) => (
                        <option key={i} value={i}>
                          {pad2(i)}
                        </option>
                      ))}
                    </select>
                  </label>
                  <label>
                    分
                    <select value={minute} onChange={(e) => setMinute(Number(e.target.value))}>
                      {Array.from({ length: 60 }, (_, i) => (
                        <option key={i} value={i}>
                          {pad2(i)}
                        </option>
                      ))}
                    </select>
                  </label>
                </div>
              </>
            )}

            {preset === 'weekly' && (
              <label>
                星期
                <select value={weekday} onChange={(e) => setWeekday(Number(e.target.value))}>
                  {WEEKDAYS.map((w) => (
                    <option key={w.v} value={w.v}>
                      {w.label}
                    </option>
                  ))}
                </select>
              </label>
            )}
            {preset === 'monthly' && (
              <label>
                每月几号
                <select value={day} onChange={(e) => setDay(Number(e.target.value))}>
                  {Array.from({ length: 31 }, (_, i) => (
                    <option key={i + 1} value={i + 1}>
                      {i + 1} 日
                    </option>
                  ))}
                </select>
              </label>
            )}
            {preset === 'yearly' && (
              <div className="auto-time-row">
                <label>
                  月份
                  <select value={month} onChange={(e) => setMonth(Number(e.target.value))}>
                    {MONTHS.map((m) => (
                      <option key={m.v} value={m.v}>
                        {m.label}
                      </option>
                    ))}
                  </select>
                </label>
                <label>
                  日期
                  <select value={day} onChange={(e) => setDay(Number(e.target.value))}>
                    {Array.from({ length: 31 }, (_, i) => (
                      <option key={i + 1} value={i + 1}>
                        {i + 1} 日
                      </option>
                    ))}
                  </select>
                </label>
              </div>
            )}
            {preset === 'custom' && (
              <label>
                <FieldLabel required>Cron（分 时 日 月 周）</FieldLabel>
                <input value={expr} onChange={(e) => setExpr(e.target.value)} placeholder="30 14 * * 1" required />
              </label>
            )}

            <div className="auto-cron-preview">
              {timeZoneLabel(timezone)} · <strong>{describeCron({ preset, hour, minute, weekday, day, month, expr: previewExpr })}</strong>
              {preset !== 'custom' && <code>{previewExpr}</code>}
            </div>

            <label>
              飞书通知 Chat ID
              <input value={chatId} onChange={(e) => setChatId(e.target.value)} placeholder="oc_xxx，留空使用员工的飞书绑定" />
            </label>
            <JobTimeoutField value={timeoutSec} onChange={setTimeoutSec} />
            <button type="submit" disabled={saving}>{saving ? '保存中…' : editing ? '保存修改' : '创建定时任务'}</button>
          </form>
        </div>
      )}

      <div className="panel" style={props.writable ? undefined : { gridColumn: '1 / -1' }}>
        <div className="panel-header">
          <div>
            <h2>定时任务 <span className="auto-total">{props.items.length}</span></h2>
            <p>立即执行使用已保存的配置，单次运行不改变定时计划。</p>
          </div>
        </div>
        {props.items.map((a) => (
          <article key={a.id} className={editing?.id === a.id ? 'auto-rule is-editing' : 'auto-rule'}>
            <div className="auto-rule-title">
              <strong>{a.name}</strong>
              <span className={a.enabled ? 'auto-status is-on' : 'auto-status is-off'}>{a.enabled ? '启用中' : '已停用'}</span>
            </div>
            <div className="auto-meta">
              <span>{props.empMap[a.employee_id] || a.employee_id}</span>
              <span><IconClock size={14} /> {describeCron(a.trigger_config)}</span>
              <span>{timeZoneLabel(a.timezone || localTimeZone())}</span>
              <span>{formatJobLimit(a.timeout_sec)}</span>
            </div>
            <p className="auto-prompt">{a.prompt}</p>
            <div className="table-actions">
              {props.canEdit(a) && (
                <>
                  <button type="button" className="btn-sm" disabled={!!running || saving} onClick={() => void runNow(a)}>
                    <svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true"><path d="M4 2l10 6-10 6z" fill="currentColor" /></svg>
                    {running === a.id ? '提交中…' : '立即执行'}
                  </button>
                  <button type="button" className="btn-ghost btn-sm" disabled={saving} onClick={() => fillForm(a)}>编辑</button>
                </>
              )}
              <button type="button" className="btn-ghost btn-sm" aria-expanded={runsOf === a.id}
                onClick={() => setRunsOf(runsOf === a.id ? null : a.id)}>{runsOf === a.id ? '收起记录' : '记录'}</button>
              {props.canEdit(a) && (
                <>
                  <button type="button" className="btn-ghost btn-sm" disabled={saving || running === a.id}
                    onClick={() => void updateAutomation(a.id, { enabled: !a.enabled })
                      .then(props.onReload).catch((e) => props.onError(e instanceof Error ? e.message : '更新失败'))}>
                    {a.enabled ? '停用' : '启用'}
                  </button>
                  <button type="button" className="auto-remove btn-sm" aria-label={`删除定时任务 ${a.name}`} disabled={saving || running === a.id}
                    onClick={() => setDeleteTarget({ id: a.id, name: a.name })}>
                    <IconTrash size={15} />
                  </button>
                </>
              )}
            </div>
            {runsOf === a.id && <RunHistory id={a.id} version={historyVersion} />}
          </article>
        ))}
        {!props.items.length && <div className="auto-empty"><IconClock size={28} />{props.loading ? '加载中…' : '暂无定时任务'}</div>}
      </div>
      {deleteTarget && (
        <ConfirmDialog
          open
          title="确认删除定时任务？"
          description="删除后将停止调度，并移除关联的执行记录。"
          targetLabel={deleteTarget.name}
          confirmText="确认删除"
          busy={deleting}
          onCancel={() => setDeleteTarget(null)}
          onConfirm={() => {
            setDeleting(true)
            void deleteAutomation(deleteTarget.id)
              .then(() => {
                if (editing?.id === deleteTarget.id) fillForm(null)
                setDeleteTarget(null)
                props.onReload()
              })
              .catch((e) => props.onError(e instanceof Error ? e.message : '删除失败'))
              .finally(() => setDeleting(false))
          }}
        />
      )}
    </div>
  )
}

function CalendarTab(props: TabProps) {
  const today = zonedYMD()
  const [year, setYear] = useState(today.year)
  const [month, setMonth] = useState(today.month)
  const [selected, setSelected] = useState(formatDate(today.year, today.month, today.day))
  const [chosenId, setChosenId] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const [loadedDay, setLoadedDay] = useState('')
  const [dayItems, setDayItems] = useState<CalendarItem[]>([])
  const [monthCounts, setMonthCounts] = useState<Record<string, number>>({})
  const [drafts, setDrafts] = useState<Array<{ employee_id: string; prompt: string }>>([{ employee_id: '', prompt: '' }])
  const [runClock, setRunClock] = useState('09:00')
  const [newName, setNewName] = useState('默认日历')
  const [chatId, setChatId] = useState('')
  const [timeoutSec, setTimeoutSec] = useState('')

  // 只认日历类型，避免切 Tab 瞬间复用定时/Webhook 列表 ID
  const calendarAutos = useMemo(
    () => props.items.filter((a) => a.trigger_type === 'calendar'),
    [props.items],
  )
  const dim = daysInMonth(year, month)
  const firstDow = new Date(year, month, 1).getDay()
  const todayParts = zonedYMD()
  const todayStr = formatDate(todayParts.year, todayParts.month, todayParts.day)

  const autoId = chosenId ?? calendarAutos[0]?.id ?? ''
  const current = calendarAutos.find((a) => a.id === autoId)
  const zone = timeZoneLabel(current?.timezone || localTimeZone())
  const dayKey = `${autoId}:${selected}`
  const writable = !props.loading && !saving && loadedDay === dayKey && (current ? props.canEdit(current) : props.writable && !autoId)

  useEffect(() => {
    let active = true
    setMonthCounts({})
    if (!autoId) return
    void listCalendarItems(autoId).then((r) => {
      if (!active) return
      const counts: Record<string, number> = {}
      for (const it of r.items ?? []) {
        const date = normalizeRunDate(it.run_date)
        counts[date] = (counts[date] || 0) + 1
      }
      setMonthCounts(counts)
    }).catch(() => { if (active) setMonthCounts({}) })
    return () => { active = false }
  }, [autoId, props.items])

  useEffect(() => {
    let active = true
    setLoadedDay('')
    setDayItems([])
    setDrafts([{ employee_id: '', prompt: '' }])
    setRunClock('09:00')
    if (!autoId) {
      setLoadedDay(dayKey)
      return
    }
    void listCalendarItems(autoId, selected)
      .then((r) => {
        if (!active) return
        const list = r.items ?? []
        setDayItems(list)
        setRunClock(list[0]?.run_clock || '09:00')
        if (list.length) setDrafts(list.map((i) => ({ employee_id: i.employee_id, prompt: i.prompt })))
        setLoadedDay(dayKey)
      })
      .catch((e) => { if (active) props.onError(e instanceof Error ? e.message : '加载日历失败') })
    return () => { active = false }
  }, [autoId, selected, props.items])

  function shiftMonth(delta: number) {
    const d = new Date(year, month + delta, 1)
    setYear(d.getFullYear())
    setMonth(d.getMonth())
  }

  async function ensureCalendar() {
    const hit = calendarAutos.find((a) => a.id === autoId)
    if (hit) return hit.id
    const res = await createAutomation({
      name: newName || '默认日历',
      trigger_type: 'calendar',
      timeout_sec: Number(timeoutSec),
      notify_chat_id: chatId,
      timezone: localTimeZone(),
      trigger_config: {},
    })
    return res.item.id
  }

  async function saveDay() {
    if (!writable) return
    props.onError('')
    let id = autoId
    try {
      const clean = drafts.filter((d) => d.employee_id || d.prompt.trim())
      if (!clean.length || clean.some((d) => !d.employee_id || !d.prompt.trim())) {
        props.onError('请为每一步选择数字员工并填写任务内容')
        return
      }
      if (!/^\d{2}:\d{2}$/.test(runClock)) {
        props.onError('请填写当天执行时间，格式 HH:MM')
        return
      }
      setSaving(true)
      id = await ensureCalendar()
      const result = await putCalendarItems(id, selected, clean, runClock)
      props.onMsg(`${selected} ${runClock} 已保存 ${clean.length} 步`)
      setDayItems(result.items ?? [])
      setMonthCounts((counts) => ({ ...counts, [selected]: clean.length }))
    } catch (e) {
      if (!autoId && id) {
        setChosenId(id)
        await props.onReload()
      }
      props.onError(e instanceof Error ? e.message : '保存失败')
      return
    } finally {
      setSaving(false)
    }
    if (!autoId) {
      setChosenId(id)
      await props.onReload()
    }
  }

  return (
    <div className="detail-grid auto-calendar">
      <div className="panel">
        <div className="panel-header">
          <h2>任务日历</h2>
          <span className="muted">{Object.keys(monthCounts).filter((d) => d.startsWith(`${year}-${pad2(month + 1)}-`)).length} 天有任务</span>
        </div>
        <div className="auto-cal-nav">
          <button type="button" className="btn-ghost btn-sm" onClick={() => shiftMonth(-1)} aria-label="上一月">
            ‹
          </button>
          <div className="auto-cal-nav-title">
            <select
              value={year}
              onChange={(e) => setYear(Number(e.target.value))}
              aria-label="年份"
            >
              {Array.from({ length: 11 }, (_, i) => zonedYMD().year - 5 + i).map((y) => (
                <option key={y} value={y}>
                  {y} 年
                </option>
              ))}
            </select>
            <select value={month} onChange={(e) => setMonth(Number(e.target.value))} aria-label="月份">
              {MONTHS.map((m) => (
                <option key={m.v} value={m.v - 1}>
                  {m.label}
                </option>
              ))}
            </select>
          </div>
          <button type="button" className="btn-ghost btn-sm" onClick={() => shiftMonth(1)} aria-label="下一月">
            ›
          </button>
          <button
            type="button"
            className="btn-ghost btn-sm"
            disabled={saving}
            onClick={() => {
              const t = zonedYMD()
              setYear(t.year)
              setMonth(t.month)
              setSelected(formatDate(t.year, t.month, t.day))
            }}
          >
            今天
          </button>
        </div>

        <div className="stack-form" style={{ marginBottom: '0.75rem' }}>
          <label>
            日历规则
            <SearchableSelect
              value={autoId}
              onChange={setChosenId}
              disabled={saving}
              options={[
                ...(props.writable ? [{ value: '', label: '＋ 新建日历' }] : []),
                ...calendarAutos.map((a) => ({
                  value: a.id,
                  label: a.name,
                  keywords: a.id,
                })),
              ]}
              placeholder="选择日历规则…"
            />
          </label>
          {!autoId && props.writable && (
            <>
              <label>
                新日历名称
                <input value={newName} onChange={(e) => setNewName(e.target.value)} placeholder="默认日历" />
              </label>
              <JobTimeoutField value={timeoutSec} onChange={setTimeoutSec} />
              <label>
                飞书 Chat ID
                <input value={chatId} onChange={(e) => setChatId(e.target.value)} placeholder="oc_xxx，留空使用员工的飞书绑定" />
              </label>
            </>
          )}
        </div>

        {current && <RuleTimeoutEditor key={current.id} rule={current} tab={props} />}
        <div className="auto-cal-grid">
          {['日', '一', '二', '三', '四', '五', '六'].map((d) => (
            <div key={d} className="auto-cal-dow">
              {d}
            </div>
          ))}
          {Array.from({ length: firstDow }).map((_, i) => (
            <div key={`e${i}`} className="auto-cal-pad" />
          ))}
          {Array.from({ length: dim }).map((_, i) => {
            const dayNum = i + 1
            const ds = formatDate(year, month, dayNum)
            const active = ds === selected
            const isToday = ds === todayStr
            const count = monthCounts[ds] || 0
            return (
              <button
                key={ds}
                type="button"
                disabled={saving}
                aria-label={`${ds}，${count} 步任务`}
                aria-pressed={active}
                className={[
                  'auto-cal-cell',
                  active ? 'is-selected' : '',
                  isToday ? 'is-today' : '',
                  count > 0 ? 'has-tasks' : '',
                ]
                  .filter(Boolean)
                  .join(' ')}
                onClick={() => setSelected(ds)}
              >
                <span className="auto-cal-num">{dayNum}</span>
                {count > 0 ? (
                  <span className="auto-cal-dots" title={`${count} 条任务`}>
                    {count > 3 ? (
                      <span className="auto-cal-count">{count}</span>
                    ) : (
                      Array.from({ length: Math.min(count, 3) }).map((_, di) => (
                        <i key={di} className="auto-cal-dot" />
                      ))
                    )}
                  </span>
                ) : (
                  <span className="auto-cal-dots muted-slot" />
                )}
              </button>
            )
          })}
        </div>
        <p className="muted" style={{ marginTop: 10, marginBottom: 0, fontSize: 12 }}>
          圆点或数字代表任务步数。选择日期查看当日安排。
        </p>
      </div>

      <div className="panel">
        <div className="panel-header">
          <div>
            <h2>{selected} 任务链</h2>
            <p>已保存 {dayItems.length} 步 · 每一步成功后执行下一步</p>
          </div>
        </div>
        <div className="auto-time-row" style={{ marginBottom: '0.75rem' }}>
          <label>
            开始时间（{zone}）
            <input type="time" disabled={!writable} value={runClock} onChange={(e) => setRunClock(e.target.value)} required />
          </label>
        </div>

        {drafts.map((d, idx) => (
          <div key={idx} className="stack-form auto-step-block">
            <div className="auto-step-label">
              第 {idx + 1} 步
            </div>
            <label>
              <FieldLabel required>数字员工</FieldLabel>
              <SearchableSelect
                value={d.employee_id}
                onChange={(val) => {
                  const next = [...drafts]
                  next[idx] = { ...next[idx], employee_id: val }
                  setDrafts(next)
                }}
                options={props.employees.map((em) => ({
                  value: em.id,
                  label: em.name,
                  keywords: em.id,
                }))}
                placeholder="选择员工…"
                disabled={!writable}
                required
              />
            </label>
            <label>
              <FieldLabel required>Prompt</FieldLabel>
              <textarea
                rows={2}
                value={d.prompt}
                disabled={!writable}
                onChange={(e) => {
                  const next = [...drafts]
                  next[idx] = { ...next[idx], prompt: e.target.value }
                  setDrafts(next)
                }}
                placeholder="Prompt"
              />
            </label>
            {writable && drafts.length > 1 && (
              <button type="button" className="btn-ghost btn-sm" onClick={() => setDrafts(drafts.filter((_, i) => i !== idx))}>
                移除此步
              </button>
            )}
          </div>
        ))}

        {writable && (
          <div className="table-actions" style={{ marginTop: '0.75rem', justifyContent: 'flex-start' }}>
            <button type="button" className="btn-ghost btn-sm" onClick={() => setDrafts([...drafts, { employee_id: '', prompt: '' }])}>
              <IconPlus size={14} /> 添加一步
            </button>
            <button type="button" className="btn-sm" onClick={() => void saveDay()}>
              保存任务链
            </button>
          </div>
        )}
      </div>
    </div>
  )
}

function WebhookTab(props: TabProps) {
  const [security, setSecurity] = useState(() => policyOf())
  const [body, setBody] = useState(exampleBody)
  const [createdSample, setCreatedSample] = useState<{ id: string; body: string }>()
  const [historyVersion, setHistoryVersion] = useState(0)
  useEffect(() => { setHistoryVersion(v => v + 1) }, [props.items])
  const [name, setName] = useState('')
  const [employeeId, setEmployeeId] = useState('')
  const [prompt, setPrompt] = useState('')
  const [chatId, setChatId] = useState('')
  const [timeoutSec, setTimeoutSec] = useState('')
  const [ipList, setIpList] = useState('')
  const [rate, setRate] = useState(60)
  const [secretBanner, setSecretBanner] = useState<{
    id: string
    name: string
    pathToken: string
    secrets: Record<string, string>
  } | null>(null)
  const [expandedId, setExpandedId] = useState<string | null>(null)
  const [runsOf, setRunsOf] = useState<string | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<DeleteTarget | null>(null)
  const [deleting, setDeleting] = useState(false)
  const [listExpanded, setListExpanded] = useState(false)
  const secretPanelRef = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (secretBanner) secretPanelRef.current?.scrollIntoView({ block: 'center' })
  }, [secretBanner])

  async function onCreate(e: FormEvent) {
    e.preventDefault()
    props.onError('')
    try {
      const res = await createAutomation({
        name,
        trigger_type: 'webhook',
        timeout_sec: Number(timeoutSec),
        employee_id: employeeId,
        prompt,
        notify_chat_id: chatId,
        timezone: localTimeZone(),
        trigger_config: {
          auth_modes: ['hmac', 'bearer'],
          security,
          ip_allowlist: ipList
            .split(/[\s,]+/)
            .map((s) => s.trim())
            .filter(Boolean),
          rate_limit_per_min: rate,
        },
      })
      const cfg = (res.item.trigger_config || {}) as Record<string, unknown>
      setSecretBanner({
        id: res.item.id,
        name: res.item.name,
        pathToken: String(cfg.path_token || ''),
        secrets: res.secrets ?? {},
      })
      setExpandedId(res.item.id)
      setCreatedSample({ id: res.item.id, body })
      setSecurity(policyOf())
      setBody(exampleBody)
      props.onMsg('Webhook 已创建，请立即复制下方密钥（刷新后不可再查看明文）')
      setName('')
      setPrompt('')
      setTimeoutSec('')
      props.onReload()
    } catch (err) {
      props.onError(err instanceof Error ? err.message : '创建失败')
    }
  }

  async function copyValue(text: string, label: string) {
    props.onError('')
    if (await copyToClipboard(text)) props.onMsg(`已复制 ${label}`)
    else props.onError('复制失败，请手动复制')
  }

  const endpointOf = (pathToken: string) => `${window.location.origin}/api/integrations/automation/hooks/${pathToken}`

  const secretPanel = secretBanner ? (
    <div ref={secretPanelRef} className="auto-secret-banner" role="status">
      <div className="auto-secret-banner-head">
        <strong>密钥（仅此一次）· {secretBanner.name}</strong>
        <button type="button" className="btn-ghost btn-sm" onClick={() => setSecretBanner(null)}>
          关闭
        </button>
      </div>
      <p className="muted" style={{ margin: '0 0 0.75rem', fontSize: 12 }}>
        明文只在此刻可见。请立刻复制 HMAC / Bearer；关闭或刷新后只能点「轮换密钥」重新生成。列表里只会长期显示 Endpoint 与鉴权方式。
      </p>
      <div className="stack-form">
        <label>
          Endpoint
          <div className="auto-copy-row">
            <code className="mono">{endpointOf(secretBanner.pathToken)}</code>
            <button
              type="button"
              className="btn-ghost btn-sm"
              onClick={() => {
                void copyValue(endpointOf(secretBanner.pathToken), 'Endpoint')
              }}
            >
              复制
            </button>
          </div>
        </label>
        {secretBanner.secrets.hmac_secret && (
          <label>
            HMAC Secret（签名密钥）
            <div className="auto-copy-row">
              <code className="mono">{secretBanner.secrets.hmac_secret}</code>
              <button
                type="button"
                className="btn-ghost btn-sm"
                onClick={() => {
                  void copyValue(secretBanner.secrets.hmac_secret, 'HMAC')
                }}
              >
                复制
              </button>
            </div>
          </label>
        )}
        {secretBanner.secrets.bearer_token && (
          <label>
            Bearer Token
            <div className="auto-copy-row">
              <code className="mono">{secretBanner.secrets.bearer_token}</code>
              <button
                type="button"
                className="btn-ghost btn-sm"
                onClick={() => {
                  void copyValue(secretBanner.secrets.bearer_token, 'Bearer')
                }}
              >
                复制
              </button>
            </div>
          </label>
        )}
      </div>
    </div>
  ) : null

  return (
    <div className="auto-webhook-wrap">
      {secretPanel}
      <div className={listExpanded ? 'detail-grid is-list-expanded' : 'detail-grid auto-layout'}>
      {props.writable && !listExpanded && (
        <div className="panel">
          <div className="panel-header">
            <div>
              <h2>
                <IconPlus size={16} /> 新建 Webhook
              </h2>
              <p>创建后请立即复制 HMAC 和 Bearer 密钥。</p>
            </div>
          </div>
          <form onSubmit={(e) => void onCreate(e)} className="stack-form">
            <label>
              <FieldLabel required>名称</FieldLabel>
              <input value={name} onChange={(e) => setName(e.target.value)} required />
            </label>
            <label>
              <FieldLabel required>数字员工</FieldLabel>
              <SearchableSelect
                value={employeeId}
                onChange={setEmployeeId}
                options={props.employees.map((em) => ({
                  value: em.id,
                  label: em.name,
                  keywords: em.id,
                }))}
                placeholder="选择或搜索员工…"
                required
              />
            </label>
            <WebhookEditor key={createdSample?.id} prompt={prompt} onChange={setPrompt} body={body} onBody={setBody}
              security={security} onSecurity={setSecurity} />
            <label>
              飞书 Chat ID
              <input value={chatId} onChange={(e) => setChatId(e.target.value)} placeholder="oc_xxx，留空使用员工的飞书绑定" />
            </label>
            <JobTimeoutField value={timeoutSec} onChange={setTimeoutSec} />
            <label>
              IP 白名单（逗号分隔，可留空）
              <input value={ipList} onChange={(e) => setIpList(e.target.value)} placeholder="203.0.113.0/24" />
            </label>
            <label>
              每分钟限流
              <input type="number" value={rate} onChange={(e) => setRate(Number(e.target.value) || 60)} min={1} />
            </label>
            <button type="submit">创建（HMAC + Bearer）</button>
          </form>
        </div>
      )}

      <div className="panel" style={props.writable && !listExpanded ? undefined : { gridColumn: '1 / -1' }}>
        <div className="panel-header">
          <div>
            <h2>Webhook <span className="auto-total">{props.items.length}</span></h2>
            <p>查看接收地址、鉴权方式与调用记录。</p>
          </div>
          {props.writable && (
            <button
              type="button"
              className="btn-ghost btn-sm auto-expand-btn"
              title={listExpanded ? '缩小列表' : '放大列表'}
              aria-label={listExpanded ? '缩小列表' : '放大列表'}
              onClick={() => setListExpanded((v) => !v)}
            >
              {listExpanded ? <IconMinimize size={16} /> : <IconMaximize size={16} />}
            </button>
          )}
        </div>
        {props.items.map((a) => {
          const cfg = a.trigger_config || {}
          const token = String(cfg.path_token || '')
          const modes = Array.isArray(cfg.auth_modes) ? cfg.auth_modes as string[] : []
          const allow = Array.isArray(cfg.ip_allowlist) ? cfg.ip_allowlist as string[] : []
          const url = endpointOf(token)
          const open = expandedId === a.id
          return (
            <article key={a.id} className="auto-rule">
              <div className="auto-rule-title">
                <strong>{a.name}</strong>
                <span className={a.enabled ? 'auto-status is-on' : 'auto-status is-off'}>{a.enabled ? '启用中' : '已停用'}</span>
              </div>
              <div className="auto-meta">
                <span>{props.empMap[a.employee_id] || a.employee_id}</span>
                {modes.map((m) => <span key={m} className="auto-chip">{m.toUpperCase()}</span>)}
                <span>每分钟 {Number(cfg.rate_limit_per_min || 60)} 次</span>
                {allow.length > 0 && <span>IP 白名单　{allow.join(', ')}</span>}
              </div>
              <div className="auto-endpoint">
                <code>{url}</code>
                <button type="button" className="btn-ghost btn-sm"
                  onClick={() => void copyValue(url, 'URL')}>
                  复制 URL
                </button>
              </div>
              <div className="table-actions">
                {props.canEdit(a) && (
                  <button
                    type="button"
                    className="btn-ghost btn-sm"
                    onClick={() => {
                      void updateAutomation(a.id, { enabled: !a.enabled })
                        .then(() => props.onReload())
                        .catch((e) => props.onError(e instanceof Error ? e.message : '更新失败'))
                    }}
                  >
                    {a.enabled ? '停用' : '启用'}
                  </button>
                )}
                <button type="button" className="btn-ghost btn-sm" onClick={() => setExpandedId(open ? null : a.id)}>
                  {open ? '收起' : '详情'}
                </button>
                <button
                  type="button"
                  className="btn-ghost btn-sm"
                  aria-expanded={runsOf === a.id}
                  onClick={() => setRunsOf(runsOf === a.id ? null : a.id)}
                >
                  {runsOf === a.id ? '收起记录' : '记录'}
                </button>
                {props.canEdit(a) && (
                  <>
                    <button
                      type="button"
                      className="btn-ghost btn-sm"
                      onClick={() => {
                        void rotateSecrets(a.id)
                          .then((r) => {
                            setSecretBanner({
                              id: a.id,
                              name: a.name,
                              pathToken: token,
                              secrets: r.secrets,
                            })
                            props.onMsg('密钥已轮换，请立即保存上方明文')
                          })
                          .catch((e) => props.onError(e instanceof Error ? e.message : '轮换失败'))
                      }}
                    >
                      轮换密钥
                    </button>
                    <button
                      type="button"
                      className="auto-remove btn-sm" aria-label={`删除 Webhook ${a.name}`}
                      onClick={() => setDeleteTarget({ id: a.id, name: a.name })}
                    >
                      <IconTrash size={14} />
                    </button>
                  </>
                )}
              </div>
              {open && (
                <div className="auto-hook-detail">
                  <RuleTimeoutEditor rule={a} tab={props} />
                  {props.canEdit(a) ? (
                    <SavedWebhookEditor rule={a} initialBody={createdSample?.id === a.id ? createdSample.body : undefined}
                      onReload={props.onReload} onTest={() => { setRunsOf(a.id); setHistoryVersion(v => v + 1) }} />
                  ) : <div>
                    <strong>Prompt</strong>
                    <pre className="mono">{a.prompt || '—'}</pre>
                  </div>}
                  <div>
                    <strong>飞书 Chat</strong> <span className="mono">{a.notify_chat_id || '默认使用关联员工 (OpenID / 群聊)'}</span>
                  </div>
                  <div>
                    <strong>调用示例</strong>
                    <pre className="mono">{`# Bearer
curl -X POST '${url}' \\
  -H 'Authorization: Bearer <token>' \\
  -H 'X-Idempotency-Key: unique-1' \\
  -H 'Content-Type: application/json' \\
  -d '{"order_id":"A-1001","user":{"name":"张三"},"items":[{"name":"键盘","quantity":2}]}'

# HMAC：Signature = hex(hmac_sha256(secret, timestamp + "." + body))
BODY='{"order_id":"A-1001","user":{"name":"张三"},"items":[{"name":"键盘","quantity":2}]}'
TS=$(date -u +%Y-%m-%dT%H:%M:%SZ)
SIG=$(printf '%s' "$TS.$BODY" | openssl dgst -sha256 -hmac '<hmac_secret>' | awk '{print $2}')
curl -X POST '${url}' \\
  -H "X-AIE-Timestamp: $TS" \\
  -H "X-AIE-Signature: $SIG" \\
  -H 'X-Idempotency-Key: unique-1' \\
  -H 'Content-Type: application/json' \\
  -d "$BODY"`}</pre>
                  </div>
                </div>
              )}
              {runsOf === a.id && <RunHistory id={a.id} version={historyVersion}
                onReviewed={props.canEdit(a) ? () => setHistoryVersion(v => v + 1) : undefined} />}
            </article>
          )
        })}
        {!props.items.length && <div className="auto-empty"><IconPlug size={28} />{props.loading ? '加载中…' : '暂无 Webhook'}</div>}
      </div>
      </div>
      {deleteTarget && (
        <ConfirmDialog
          open
          title="确认删除 Webhook？"
          description="删除后接收地址将立即失效，并移除关联的投递记录。"
          targetLabel={deleteTarget.name}
          confirmText="确认删除"
          busy={deleting}
          onCancel={() => setDeleteTarget(null)}
          onConfirm={() => {
            setDeleting(true)
            void deleteAutomation(deleteTarget.id)
              .then(() => {
                if (secretBanner?.id === deleteTarget.id) setSecretBanner(null)
                setDeleteTarget(null)
                props.onReload()
              })
              .catch((e) => props.onError(e instanceof Error ? e.message : '删除失败'))
              .finally(() => setDeleting(false))
          }}
        />
      )}
    </div>
  )
}
