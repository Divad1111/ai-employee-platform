// Offline model discovery, failure and cache recovery with the production bundle.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || 'playwright')
const assert = require('node:assert/strict')
const path = require('node:path')

;(async () => {
  const browser = await chromium.launch({ channel: process.env.PLAYWRIGHT_CHANNEL || 'chrome', headless: true })
  try {
    const page = await browser.newPage({ viewport: { width: 1366, height: 900 } })
    const errors = []
    page.on('pageerror', e => errors.push(e.message))
    page.setDefaultTimeout(6000)
    await page.addInitScript(() => localStorage.setItem('aie_browser_session', '1'))
    const employee = { id: 'emp', name: '测试助理', owner_user_id: 'owner', workstation_id: 'ws', default_provider: 'antigravity' }
    const node = { id: 'ws', name: 'test-pc', status: 'ONLINE', providers: ['antigravity'], version: '1.0.0' }
    let calls = 0
    await page.route('**/*', route => {
      const p = new URL(route.request().url()).pathname
      if (!p.startsWith('/api/')) {
        return route.fulfill({ path: path.join(__dirname, '../dist', p.startsWith('/assets/') ? p : '/index.html') })
      }
      const json = data => route.fulfill({ json: data })
      if (p === '/api/auth/me') return json({ id: 'owner', username: 'tester', roles: ['USER'], permissions: ['employee.read', 'employee.write'].map(name => ({ name, scope: 'OWN' })) })
      if (p.endsWith('/overview')) return json({ employee, sessions: [], jobs: [], workflows: [], effective_skills: [] })
      if (p === '/api/workstations') return json({ items: [node] })
      if (p.endsWith('/models/refresh')) {
        calls++
        return json({
          version: '1.0.1', providers: node.providers,
          model_errors: calls === 1 ? { antigravity: '请重新登录 agy' } : {},
          models: { antigravity: [{ id: calls === 1 ? 'cached-model' : 'new-model', label: 'Test Model' }] },
        })
      }
      return json({ items: [] })
    })
    await page.goto('http://127.0.0.1:5173/employees/emp')
    await page.getByText(/此工作站的 aew 1.0.0/).waitFor()
    const refresh = page.getByText('刷新模型列表', { exact: true })
    await refresh.click()
    await page.getByText('请重新登录 agy').waitFor()
    await page.getByText(/当前显示上次成功同步/).waitFor()
    const input = page.getByPlaceholder('选择模型或输入自定义模型名称…')
    await input.click()
    await page.getByText(/Test Model .*cached-model/).click()
    await refresh.click()
    await page.getByText('请重新登录 agy').waitFor({ state: 'hidden' })
    await input.click()
    await page.getByText(/Test Model .*new-model/).waitFor()
    assert.equal(calls, 2)
    assert.deepEqual(errors, [])
    console.log('Antigravity upgrade notice, cached models, refresh and recovery OK')
  } finally {
    await browser.close()
  }
})().catch(err => { console.error(err); process.exitCode = 1 })
