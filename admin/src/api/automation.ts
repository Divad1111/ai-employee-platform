/**
 * 自动化任务 API 客户端。
 */
import { apiDelete, apiGet, apiPatch, apiPost, apiPut } from './client'

export type Automation = {
  id: string
  name: string
  trigger_type: 'cron' | 'calendar' | 'webhook'
  enabled: boolean
  employee_id: string
  prompt: string
  timezone: string
  notify_chat_id: string
  timeout_sec: number
  trigger_config: Record<string, unknown>
  last_fired_at?: string
  created_by?: string
  created_at?: string
  updated_at?: string
}

export type CalendarItem = {
  id: string
  automation_id: string
  run_date: string
  seq: number
  employee_id: string
  prompt: string
  run_clock?: string
}

export type AutomationRun = {
  id: string
  automation_id: string
  calendar_item_id?: string
  job_id?: string
  status: string
  trigger_source: string
  idempotency_key: string
  error?: string
  created_at: string
  finished_at?: string
  payload?: Partial<WebhookDelivery>
}

export type WebhookDelivery = {
  review_card?: { status: string }
  check?: {
    risk: string
    reasons?: string[]
    decision: string
    execution: string
    on_risk: string
    filtered: number
    validation: string
    reviewer?: string
  }
  ip: string
  time: string
  body_json?: string
  rendered_prompt: string
  redacted?: boolean
}

export type WebhookField = {
  path: string
  type: string
  required?: boolean
  limit?: number
  values?: string[]
}

export type WebhookSecurity = {
  execution: string
  on_risk: string
  max_kb: number
  max_chars: number
  fields: WebhookField[]
}

export function previewWebhook(prompt: string, body: string, security: WebhookSecurity) {
  return apiPost<WebhookDelivery>('/automations/webhook-preview', { prompt, body, security })
}

export function testWebhook(rule: Automation, prompt: string, body: string) {
  return apiPost<AutomationRun>(`/automations/${rule.id}/webhook-test`, { prompt, body, updated_at: rule.updated_at })
}

export function reviewWebhook(run: AutomationRun, action: 'approve' | 'reject') {
  return apiPost<AutomationRun>(`/automations/${run.automation_id}/runs/${run.id}/review`, { action })
}

export function getAutomationRun(id: string, runID: string) {
  return apiGet<AutomationRun>(`/automations/${id}/runs/${runID}`)
}

export function listAutomations(type?: string) {
  const q = type ? `?type=${encodeURIComponent(type)}` : ''
  return apiGet<{ items: Automation[] }>(`/automations${q}`)
}

export function createAutomation(body: Record<string, unknown>) {
  return apiPost<{ item: Automation; secrets?: Record<string, string> }>('/automations', body)
}

export function updateAutomation(id: string, body: Record<string, unknown>) {
  return apiPatch<Automation>(`/automations/${id}`, body)
}

export function runAutomation(id: string) {
  return apiPost<AutomationRun>(`/automations/${id}/run`)
}

export function deleteAutomation(id: string) {
  return apiDelete<{ status: string }>(`/automations/${id}`)
}

export function listCalendarItems(id: string, date?: string) {
  const q = date ? `?date=${encodeURIComponent(date)}` : ''
  return apiGet<{ items: CalendarItem[] }>(`/automations/${id}/calendar-items${q}`)
}

export function putCalendarItems(
  id: string,
  date: string,
  items: Array<{ employee_id: string; prompt: string; enabled?: boolean }>,
  runClock: string,
) {
  return apiPut<{ items: CalendarItem[] }>(`/automations/${id}/calendar-items`, {
    date,
    run_clock: runClock,
    items,
  })
}

export function listRuns(id: string, limit = 30) {
  return apiGet<{ items: AutomationRun[] }>(`/automations/${id}/runs?limit=${limit}`)
}

export function rotateSecrets(id: string) {
  return apiPost<{ secrets: Record<string, string> }>(`/automations/${id}/rotate-secrets`)
}
