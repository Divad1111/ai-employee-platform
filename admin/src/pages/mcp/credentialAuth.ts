import type { Credential } from '../../api/mcp'

export const authTypes: Record<Credential['auth_type'], string> = {
  pat: '个人访问令牌 (PAT)',
  api_key: 'API Key',
  bearer: 'Bearer Token',
  token: 'Token 请求头',
  oauth: 'OAuth 访问令牌（手动提供）',
  basic: 'Basic Auth',
}

export const isJira = (provider: string) => provider.trim().toLowerCase() === 'jira'
export const jiraHint = '只填写 Jira 个人访问令牌（PAT）。平台自动使用 Authorization: Bearer，无需输入前缀。'
export const invalidJiraPAT = (value: string) => /[^!-~]/.test(value.trim()) || /^bearer$/i.test(value.trim())
export function defaultPrefix(type: Credential['auth_type']) {
  return type === 'basic' ? 'Basic' : type === 'token' ? 'Token' : 'Bearer'
}
