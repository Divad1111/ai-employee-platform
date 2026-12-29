import { useMemo, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import {
  type Automation, type AutomationRun, type WebhookDelivery,
  getAutomationRun, previewWebhook, reviewWebhook, testWebhook, updateAutomation, type WebhookSecurity,
} from '../api/automation'
import { policyOf, PolicyEditor, SecurityResult } from './WebhookSecurity'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { formatDateTime } from '../lib/time'

export const exampleBody = JSON.stringify({
  order_id: 'A-1001', user: { name: '张三' }, items: [{ name: '键盘', quantity: 2 }],
}, null, 2)
const examplePrompt = '请核对订单 {{payload.order_id}}，客户 {{payload.user.name}}，商品 {{payload.items[0].name}}，数量 {{payload.items[0].quantity}}。'

// Inspect only names here. Send the original text so integer IDs stay exact.
function samplePaths(body: string) {
  const paths: string[] = []
  function visit(value: unknown, path: string, depth: number) {
    if (!value || typeof value !== 'object' || depth >= 12) return
    for (const [key, child] of Object.entries(value)) {
      if (paths.length >= 80) break
      if (!/^[\p{L}\p{N}_-]+$/u.test(key)) continue
      const next = path + (Array.isArray(value) ? '[' + key + ']' : '.' + key)
      paths.push(next)
      visit(child, next, depth + 1)
    }
  }
  try {
    visit(JSON.parse(body), 'payload', 0)
  } catch {
    // Incomplete JSON while editing. Preview reports validation errors.
  }
  return paths
}

type EditorProps = {
  security: WebhookSecurity
  onSecurity: (policy: WebhookSecurity) => void
  prompt: string
  onChange: (value: string) => void
  body: string
  onBody: (value: string) => void
  rule?: Automation
  onReload?: () => Promise<void>
  onTest?: () => void
}

export function WebhookEditor({ prompt, onChange, body, onBody, rule, onReload, onTest, security, onSecurity }: EditorProps) {
  const input = useRef<HTMLTextAreaElement>(null)
  const [preview, setPreview] = useState<WebhookDelivery>()
  const [result, setResult] = useState<AutomationRun>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [confirm, setConfirm] = useState(false)
  const [expanded, setExpanded] = useState(!!rule)
  const paths = useMemo(() => samplePaths(body), [body])
  const policyChanged = !!rule && JSON.stringify(security) !== JSON.stringify(policyOf(rule))
  const dirty = rule && (prompt !== rule.prompt || policyChanged)

  function reset() {
    setPreview(undefined)
    setResult(undefined)
    setError('')
  }

  function insert(path: string) {
    const el = input.current
    if (!el || !path) return
    const start = el.selectionStart
    const variable = '{{' + path + '}}'
    const pos = start + variable.length
    reset()
    onChange(prompt.slice(0, start) + variable + prompt.slice(el.selectionEnd))
    requestAnimationFrame(() => {
      el.focus()
      el.setSelectionRange(pos, pos)
    })
  }

  async function perform(action: 'preview' | 'save' | 'test') {
    setBusy(true)
    setError('')
    setResult(undefined)
    try {
      if (action === 'preview') {
        setPreview(undefined)
        setPreview(await previewWebhook(prompt, body, security))
      } else if (rule && action === 'save') {
        const saved = await updateAutomation(rule.id, { prompt, ...(policyChanged ? { trigger_config: { security } } : {}) })
        if (policyChanged) onSecurity(policyOf(saved))
        await onReload?.()
      } else if (rule && action === 'test') {
        const run = await testWebhook(rule, prompt, body)
        setResult(run)
        onTest?.()
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : '请求失败')
    } finally {
      setBusy(false)
      setConfirm(false)
    }
  }

  return (
    <div className="auto-webhook-editor stack-form">
      <PolicyEditor value={security} busy={busy} onChange={p => { reset(); onSecurity(p) }} />
      <label>
        <span className="field-caption">Prompt <span className="req-star" aria-label="必填">*</span></span>
        <textarea ref={input} rows={4} required disabled={busy} value={prompt}
          placeholder="例如：请核对订单 {{payload.order_id}}"
          onChange={e => { reset(); onChange(e.target.value) }} />
      </label>
      <div className="auto-variable-actions">
        <select aria-label="插入变量" value="" disabled={busy} onChange={e => insert(e.target.value)}>
          <option value="">插入变量…</option>
          <option value="payload">完整 JSON · payload</option>
          <option value="trigger.ip">来源 IP · trigger.ip</option>
          <option value="trigger.time">触发时间 · trigger.time</option>
          {paths.length > 0 && <optgroup label="示例 JSON 字段">
            {paths.map(path => <option key={path} value={path}>{path}</option>)}
          </optgroup>}
        </select>
        {!prompt && (!body.trim() || body === exampleBody) && <button type="button" className="btn-ghost btn-sm" disabled={busy}
          onClick={() => { reset(); onChange(examplePrompt); onBody(exampleBody); setExpanded(true) }}>填入示例</button>}
        {dirty && <>
          <button type="button" className="btn-sm" disabled={busy || !prompt.trim() || !security.max_chars || !security.max_kb} onClick={() => void perform('save')}>{policyChanged ? '保存规则' : '保存 Prompt'}</button>
          <button type="button" className="btn-ghost btn-sm" disabled={busy} onClick={() => { reset(); onChange(rule.prompt); onSecurity(policyOf(rule)) }}>撤销</button>
        </>}
      </div>
      <small className="muted">用 <code>{'{{payload.items[0].name}}'}</code> 读取数组字段。缺少引用字段时不会创建任务。</small>
      <details open={expanded} onToggle={e => setExpanded(e.currentTarget.open)}>
        <summary>{rule ? '渲染预览与测试投递' : '示例 JSON 与渲染预览'}</summary>
        <label>请求体 JSON
          <textarea className="mono" spellCheck={false} rows={7} value={body} disabled={busy}
            onChange={e => { reset(); onBody(e.target.value) }} />
        </label>
        <small className="muted">预览不会创建任务。常见密码、Token 和密钥字段会替换为 ***。请勿输入真实凭据，外部数据应仅作为业务数据处理。</small>
        <div className="auto-variable-actions">
          <button type="button" className="btn-ghost btn-sm" disabled={busy || !prompt.trim()} onClick={() => void perform('preview')}>渲染预览</button>
          {rule && <button type="button" className="btn-sm" disabled={busy || dirty || !rule.enabled || !preview || preview.check?.decision === 'block'}
            onClick={() => setConfirm(true)}>测试投递</button>}
        </div>
        {rule && <small className="muted">{!rule.enabled ? '已停用，启用后可测试。' : dirty ? '请先保存规则再测试。' : !preview ? '请先预览，再确认投递。' : preview.check?.decision === 'block' ? '安全策略禁止此次投递。' : '测试遵循安全策略，放行后会创建真实任务。'}</small>}
        {preview && <div className="auto-webhook-output" role="status">
          <SecurityResult check={preview.check} />
          <strong>渲染结果</strong>{preview.redacted && <span className="auto-chip">已脱敏</span>}
          <pre className="mono">{preview.rendered_prompt}</pre>
        </div>}
        {result && <div className="ok-msg" role="status">{result.job_id ? <>测试任务已创建　<Link to={'/jobs/' + result.job_id}>查看任务</Link></> : result.status === 'pending_review' ? reviewNotice(result.payload) : '已被安全策略拦截。'}</div>}
      </details>
      {error && <div className="error" role="alert">{error}</div>}
      <ConfirmDialog open={confirm} title="确认测试投递？" danger={false} busy={busy}
        description="投递将按规则审核或执行。放行后创建真实任务、消耗配额并按规则发送通知。测试使用登录权限，不验证外部签名和 IP 白名单。"
        targetLabel={rule?.name} confirmText="确认投递" onConfirm={() => void perform('test')}
        onCancel={() => { if (!busy) setConfirm(false) }} />
    </div>
  )
}

export function SavedWebhookEditor({ rule, initialBody, onReload, onTest }: {
  rule: Automation; initialBody?: string; onReload: () => Promise<void>; onTest: () => void
}) {
  const [draft, setDraft] = useState(rule.prompt)
  const [security, setSecurity] = useState(() => policyOf(rule))
  const [body, setBody] = useState(initialBody ?? exampleBody)
  return <WebhookEditor rule={rule} prompt={draft} onChange={setDraft} body={body} onBody={setBody}
    security={security} onSecurity={setSecurity} onReload={onReload} onTest={onTest} />
}

function reviewNotice(payload?: AutomationRun['payload']) {
  switch (payload?.review_card?.status) {
    case 'sent': return '已向规则创建人发送飞书私聊审批，也可在此处理。'
    case 'unavailable': return '飞书审批不可用，请检查创建人的飞书绑定和权限。投递仍待审核，可在此处理。'
    case 'failed': return '飞书卡片发送失败，投递仍待审核，请在此处理。'
    case 'platform_only': return '内容过长，已发送飞书提醒，请在平台核对全文后审批。'
    default: return '已提交，请在记录中审核。'
  }
}

export function DeliveryDetails({ run, onReviewed }: { run: AutomationRun; onReviewed?: () => void }) {
  const [action, setAction] = useState<'approve' | 'reject'>()
  const [deciding, setDeciding] = useState(false)
  async function review() {
    if (!action || !onReviewed) return
    setDeciding(true)
    try {
      await reviewWebhook(run, action)
      onReviewed()
    } catch (err) {
      setError(err instanceof Error ? err.message : '审核失败')
    } finally {
      setDeciding(false)
      setAction(undefined)
    }
  }
  const [payload, setPayload] = useState<AutomationRun['payload']>()
  const [error, setError] = useState('')
  const [loading, setLoading] = useState(false)
  async function load() {
    if (payload || loading) return
    setError('')
    setLoading(true)
    try {
      const detail = await getAutomationRun(run.automation_id, run.id)
      setPayload(detail.payload ?? {})
    } catch (err) {
      setError(err instanceof Error ? err.message : '加载失败')
    } finally {
      setLoading(false)
    }
  }
  return (
    <details className="auto-delivery" onToggle={e => { if (e.currentTarget.open) void load() }}>
      <summary>投递内容</summary>
      {loading && '读取中…'}
      {error && <span className="auto-failure" role="alert">{error}</span>}
      {payload && <div className="auto-webhook-output">
        <SecurityResult check={payload.check} />
        {run.status === 'pending_review' && <div role="status">{reviewNotice(payload)}</div>}
        <div className="auto-meta"><span>来源 IP　{payload.ip || '—'}</span>
          {payload.time && <span>{formatDateTime(payload.time)}</span>}
          {payload.redacted && <span className="auto-chip">已脱敏</span>}
        </div>
        <strong>请求体 JSON</strong>
        <pre className="mono">{payload.body_json ?? '未保存请求体（历史记录、空请求或非 JSON）'}</pre>
        <strong>{run.job_id ? '实际 Prompt' : '待执行 Prompt'}</strong>
        <pre className="mono">{payload.rendered_prompt || '该记录未保存 Prompt'}</pre>
        {onReviewed && run.status === 'pending_review' && <div className="auto-variable-actions">
          <button type="button" className="btn-sm" onClick={() => setAction('approve')}>批准执行</button>
          <button type="button" className="btn-ghost btn-sm" onClick={() => setAction('reject')}>拒绝投递</button>
          <ConfirmDialog open={!!action} busy={deciding} title={action === 'approve' ? '批准并创建真实任务？' : '拒绝此投递？'}
            description={action === 'approve' ? (payload.check?.execution === 'review' || payload.check?.execution === 'trusted' ? '将按员工现有权限运行，可能执行命令、访问文件和外部工具。请核对数据和指令。' : '将使用独立的 Codex 只读会话执行。') : '拒绝后不会创建任务。'}
            onCancel={() => { if (!deciding) setAction(undefined) }} onConfirm={() => void review()} />
        </div>}
      </div>}
    </details>
  )
}
