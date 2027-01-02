import { apiGet, apiPost, apiPut, apiRequest } from './client'
import type { Automation, AutomationRun } from './automation'

export type JiraSettings = { site: string; configured: boolean }
export type JiraFilter = { id: string; name: string }
export type JiraIssue = {
  key: string
  jira_url: string
  summary: string
  issue_type: string
  status: string
  priority: string
  project: string
  assignee: string
  updated: string
}
export type JiraPage = { items: JiraIssue[]; total: number }

export const jiraSettings = () => apiGet<JiraSettings>('/jira/settings')
export const listJiraFilters = () => apiGet<{ items: JiraFilter[] }>('/jira/filters')
export const saveJiraSettings = (site: string, token: string) =>
  apiPut<JiraSettings>('/jira/settings', { site, token })
export const searchJira = (jql: string, start_at: number, signal?: AbortSignal) =>
  apiRequest<JiraPage>('/jira/search', { method: 'POST', json: { jql, start_at }, signal })
export const deliverJira = (rule: Automation, issue: JiraIssue) =>
  apiPost<Pick<AutomationRun, 'id' | 'status' | 'job_id'>>(`/automations/${rule.id}/jira`, {
    key: issue.key, jira_url: issue.jira_url, updated_at: rule.updated_at,
  })
