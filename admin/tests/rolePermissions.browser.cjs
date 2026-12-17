// Run after building admin. All requests are local fixtures.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || 'playwright')
const assert = require('node:assert/strict')
const path = require('node:path')
const { csp } = require('./browserSecurity.cjs')

;(async () => {
  const origin = 'http://127.0.0.1:5173'
  const browser = await chromium.launch({ channel: process.env.PLAYWRIGHT_CHANNEL || 'chrome', headless: true })
  try {
    const page = await browser.newPage()
    page.setDefaultTimeout(7000)
    const errors = []
    page.on('pageerror', err => errors.push(err.message))
    const permissions = [
      { name: 'role.read', scope: 'ALL' }, { name: 'role.update', scope: 'ALL' },
      { name: 'automation.read', scope: 'OWN' }, { name: 'automation.write', scope: 'NONE' },
    ]
    const target = { name: 'STAFF', description: '团队成员', grants: [] }
    const updates = []
    await page.addInitScript(() => localStorage.setItem('aie_browser_session', '1'))
    await page.route('**/*', route => {
      const req = route.request()
      const url = new URL(req.url())
      if (url.origin !== origin) return route.abort()
      const p = url.pathname
      if (!p.startsWith('/api/')) {
        const file = /^\/assets\/[\w.-]+$/.test(p) ? p : '/index.html'
        return route.fulfill({ path: path.join(__dirname, '../dist', file), headers: { 'content-security-policy': csp } })
      }
      const json = body => route.fulfill({ json: body })
      if (p === '/api/auth/me') return json({ id: 'alice', username: 'alice', roles: ['CUSTOM'], permissions })
      if (p === '/api/roles') return json({ items: [target] })
      if (p === '/api/permissions') return json({ items: [{ code: 'automation.write', description: '管理自动化' }] })
      if (p === '/api/roles/STAFF/permissions' && req.method() === 'PATCH') {
        const body = req.postDataJSON()
        updates.push(body)
        target.grants = [{ code: body.permission, scope: body.scope }]
        return json({ ok: true })
      }
      return json({ items: [] })
    })
    await page.goto(origin + '/automations')
    await page.getByText('当前账号仅可查看自动化任务。').waitFor()
    assert.equal(await page.getByRole('button', { name: '创建定时任务' }).count(), 0)
    permissions[3].scope = 'OWN'
    await page.reload()
    await page.getByRole('button', { name: '创建定时任务' }).waitFor()
    await page.goto(origin + '/roles')
    const expand = page.getByRole('button', { name: '展开', exact: true })
    await expand.click()
    assert.equal(await page.getByRole('link', { name: '新建角色' }).count(), 0)
    const row = page.getByRole('row').filter({ hasText: 'automation.write' })
    await row.getByRole('combobox').click()
    await row.getByRole('option', { name: /仅本人/ }).click()
    await row.getByText('仅本人', { exact: true }).waitFor()
    assert.deepEqual(updates, [{ permission: 'automation.write', scope: 'OWN' }])
    permissions[1].scope = 'NONE'
    await page.reload()
    await expand.click()
    assert.equal(await row.getByRole('combobox').isDisabled(), true)
    assert.deepEqual(errors, [])
    console.log('Role matrix, scope changes and automation buttons passed')
  } finally {
    await browser.close()
  }
})().catch(err => { console.error(err); process.exitCode = 1 })
