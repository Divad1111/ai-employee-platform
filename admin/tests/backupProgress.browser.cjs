// Run after building admin. Network access is restricted to local fixtures.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || 'playwright')
const assert = require('node:assert/strict')
const path = require('node:path')
const { csp } = require('./browserSecurity.cjs')

;(async () => {
  const origin = 'http://127.0.0.1:5173'
  const browser = await chromium.launch({ channel: process.env.PLAYWRIGHT_CHANNEL || 'chrome', headless: true })
  try {
    const page = await browser.newPage()
    page.setDefaultTimeout(8000)
    const errors = []
    page.on('pageerror', err => errors.push(err.message))
    const permissions = ['backup.view', 'backup.create', 'backup.destination'].map(name => ({ name, scope: 'ALL' }))
    const dest = { id: 'test', name: '本地测试', enabled: false, type: 'LOCAL', config: { path: '/data/backups' } }
    let run
    let polls = 0
    let attempts = 0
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
      const json = (body, status = 200) => route.fulfill({ json: body, status })
      if (p === '/api/auth/me') return json({ id: 'staff', username: 'staff', roles: ['CUSTOM'], permissions })
      if (p === '/api/backups/destinations') return json({ items: [dest] })
      if (p === '/api/backups/destinations/test' && req.method() === 'PUT') {
        Object.assign(dest, req.postDataJSON())
        return json(dest)
      }
      if (p === '/api/backups/runs') return json({ items: run ? [run] : [] })
      if (p === '/api/backups/manual') {
        attempts++
        if (attempts === 1) return json({ error: '存储目标配置有误' }, 400)
        assert.deepEqual(req.postDataJSON(), { destination_ids: ['test'], encryption_enabled: true })
        const timestamp = new Date(Date.now() - 30000).toISOString()
        run = { id: 'run-1', created_at: timestamp, started_at: timestamp, status: 'RUNNING', backup_id: 'demo',
          progress: { stage: 'DATABASE', percent: 25, done: 100, total: 200 } }
        return json({ status: run.status, run_id: run.id }, 202)
      }
      if (p === '/api/backups/runs/run-1') {
        polls++
        return json(run)
      }
      return json({ items: [] })
    })
    const button = name => page.getByRole('button', { name, exact: true })
    const start = button('立即执行一次全量备份')
    await page.goto(origin + '/backups')
    await start.click()
    await button('前往存储目标').click()
    await button('启用').click()
    await button('停用').waitFor()
    await button('立即手动备份').click()
    await button('开始生成备份').click()
    await page.getByRole('alert').filter({ hasText: '存储目标配置有误' }).waitFor()
    await button('开始生成备份').click()
    await page.getByText('约 25%').waitFor()
    await page.getByText(/预计剩余/).waitFor()
    assert.equal(await button('立即手动备份').isDisabled(), true)
    await page.reload()
    await page.getByText('约 25%').waitFor()
    run.progress = { stage: 'PACKAGING', percent: 70, done: 600000, total: 1000000 }
    await page.getByText('约 70%').waitFor()
    Object.assign(run, { progress: null, status: 'FAILED', error_message: '磁盘空间不足' })
    await page.getByText('磁盘空间不足').first().waitFor()
    await page.getByRole('progressbar').waitFor({ state: 'hidden' })
    assert.equal(await start.isEnabled(), true)
    const stopped = polls
    await page.waitForTimeout(2250)
    assert.equal(polls, stopped)
    await start.click()
    await button('开始生成备份').click()
    await page.getByText('约 25%').waitFor()
    Object.assign(run, { status: 'SUCCESS', progress: null, artifact_size: 1048576 })
    await page.getByText(/全量备份已完成 · 100% · 1.00 MB/).waitFor()
    await page.getByRole('progressbar').waitFor({ state: 'hidden' })
    assert.deepEqual(errors, [])
    console.log('Destination, validation, progress, ETA, refresh, duplicate prevention and failure passed')
  } finally {
    await browser.close()
  }
})().catch(err => { console.error(err); process.exitCode = 1 })
