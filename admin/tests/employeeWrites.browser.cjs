// Exercise the built UI with local fixtures only.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || 'playwright')
const assert = require('node:assert/strict')
const path = require('node:path')
const { csp } = require('./browserSecurity.cjs')

;(async () => {
  const origin = 'http://127.0.0.1:5173'
  const browser = await chromium.launch({ channel: process.env.PLAYWRIGHT_CHANNEL || 'chrome', headless: true })
  try {
    const page = await browser.newPage({ viewport: { width: 1366, height: 900 } })
    page.setDefaultTimeout(6000)
    const user = { id: 'owner', username: 'alice', roles: ['USER'], permissions: [{ name: 'employee.read', scope: 'OWN' }] }
    const employee = { id: 'emp', name: '测试助理', owner_user_id: 'owner' }
    const binding = { employee_id: 'emp', id: 'binding', enabled: true, mcp_server_id: 'mcp-collector' }
    const tools = { create_feishu_docx: '创建文档', send_feishu_message: '发送私聊消息' }
    let policy = { modes: {}, binding_id: 'binding', revision: '' }
    let sender = { sender: 'bot', revision: '', name: '张伟', account_key: 'verified' }
    let decision
    page.on('pageerror', e => console.error(e.message))
    await page.addInitScript(() => localStorage.setItem('aie_browser_session', '1'))
    await page.route('**/*', route => {
      const url = new URL(route.request().url())
      if (url.origin !== origin) return route.abort()
      const p = url.pathname
      if (!p.startsWith('/api/')) {
        const file = /^\/assets\/[\w.-]+$/.test(p) ? p : '/index.html'
        return route.fulfill({ path: path.join(__dirname, '../dist', file), headers: { 'content-security-policy': csp } })
      }
      const json = body => route.fulfill({ json: body })
      if (p === '/api/auth/me' || p === '/api/users/owner') return json(user)
      if (p.endsWith('/overview')) return json({ employee, sessions: [], jobs: [], workflows: [], effective_skills: [] })
      if (p.endsWith('/mcp-bindings')) return json({ items: [binding, { ...binding, id: 'workflow', mcp_server_id: 'mcp-workflow' }] })
      if (p.endsWith('/job-sender')) {
        if (route.request().method() === 'PUT') {
          const body = route.request().postDataJSON()
          assert.deepEqual(body, { sender: 'owner', revision: '', account_key: 'verified' })
          sender = { ...sender, sender: body.sender, revision: 'saved' }
        }
        return json(sender)
      }
      if (p.endsWith('/collector-writes')) {
        if (route.request().method() === 'PUT') policy = route.request().postDataJSON()
        return json({ policy, tools })
      }
      if (p.endsWith('/pending-writes')) return json({ items: decision ? [] : [{
        id: 'request', employee_name: employee.name, job_id: 'job', label: '发送私聊消息',
        arguments: { text: '<b>测试</b>' }, expires_at: new Date(Date.now() + 300000).toISOString()
      }] })
      if (p.endsWith('/pending-writes/request')) decision = route.request().postDataJSON()
      return json({ items: [] })
    })
    await page.goto(origin + '/employees/emp?tab=mcp')
    const from = page.getByLabel('审核失败通知发件人')
    assert.equal(await from.inputValue(), 'bot')
    await from.selectOption('owner')
    page.once('dialog', d => d.dismiss())
    await page.getByText('保存发件人', { exact: true }).click()
    assert.equal(sender.sender, 'bot')
    page.once('dialog', d => d.accept())
    await page.getByText('保存发件人', { exact: true }).click()
    await page.getByText('已保存，新任务生效').waitFor()
    await page.reload()
    assert.equal(await from.inputValue(), 'owner')
    await page.getByText(/给你的副本及其他消息仍由平台机器人发送/).waitFor()
    assert.equal(await page.getByLabel('发送私聊消息').inputValue(), 'off')
    assert.equal(await page.getByLabel('创建文档', { exact: true }).inputValue(), 'off')
    await page.getByLabel('创建文档', { exact: true }).selectOption('direct')
    await page.getByLabel('发送私聊消息').selectOption('confirm')
    page.once('dialog', d => d.accept())
    await page.getByText('保存写权限', { exact: true }).click()
    await page.getByText('写权限已保存').waitFor()
    assert.deepEqual(policy.modes, { create_feishu_docx: 'direct', send_feishu_message: 'confirm' })
    await page.goto(origin + '/profile#pending-writes')
    await page.locator('.ew-request pre').waitFor()
    assert.equal(await page.locator('.ew-request pre b').count(), 0)
    await page.getByRole('button', { name: '确认执行', exact: true }).click()
    await page.getByText('发送私聊消息已执行').waitFor()
    assert.deepEqual(decision, { approve: true })
    console.log('Employee write policy and approval UI OK')
  } finally { await browser.close() }
})().catch(e => { console.error(e); process.exitCode = 1 })
