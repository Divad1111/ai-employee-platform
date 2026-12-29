// Exercise the compiled web UI with offline fixtures, without issuing any real tokens.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || 'playwright')
const assert = require('node:assert/strict')
const path = require('node:path')

;(async () => {
  const browser = await chromium.launch({ channel: process.env.PLAYWRIGHT_CHANNEL || 'chrome', headless: true })
  try {
    for (const role of ['ADMIN', 'SUPER_ADMIN']) {
      const page = await browser.newPage({ viewport: { width: 1280, height: 850 } })
      page.setDefaultTimeout(6000)
      const errors = [], writes = []
      page.on('pageerror', e => errors.push(e.message))
      await page.addInitScript(() => localStorage.setItem('aie_browser_session', '1'))
      const policy = { enabled: true, local_ip: '192.168.4.243', source_ip: '192.168.4.243', network: '192.168.4.0/24', items: [] }
      await page.route('**/*', route => {
        const request = route.request()
        const p = new URL(request.url()).pathname
        if (p === '/workstations') return route.fulfill({ path: path.join(__dirname, '../dist/index.html') })
        if (p.startsWith('/assets/')) return route.fulfill({ path: path.join(__dirname, '../dist', p) })
        if (p === '/api/auth/me') return route.fulfill({ json: { id: 'fixture', username: 'tester', roles: [role], permissions: [{ name: '*', scope: 'ALL' }] } })
        if (p === '/api/auth/totp') return route.fulfill({ json: { enabled: true } })
        if (request.method() !== 'GET') writes.push(request.method() + ' ' + p)
        if (p === '/api/enrollment/allowed-ips') {
          if (request.method() === 'PUT') policy.items = request.postDataJSON().items
          return route.fulfill({ json: policy })
        }
        return route.fulfill({ json: { items: [] } })
      })
      await page.goto('https://fixture.test/workstations')
      await page.getByText('刷新列表', { exact: true }).waitFor()
      const manage = page.getByRole('button', { name: '注册 IP 白名单', exact: true })
      if (role === 'ADMIN') {
        assert.equal(await manage.count(), 0)
      } else {
        await manage.click()
        await page.locator('#enrollment-ips').fill('192.168.4.25\n192.168.4.32/28')
        await page.getByLabel('超级管理员密码').fill('test-fixture')
        await page.getByLabel('动态验证码').fill('123456')
        await page.getByRole('button', { name: '保存白名单' }).click()
        await page.getByText(/已保存 2 条来源规则/).waitFor()
        assert.deepEqual(writes, ['POST /api/auth/step-up', 'PUT /api/enrollment/allowed-ips'])
        assert.deepEqual(policy.items, ['192.168.4.25', '192.168.4.32/28'])
        assert.equal(await page.getByLabel('超级管理员密码').inputValue(), '')
        await page.reload()
        await manage.click()
        await page.getByRole('button', { name: '保存白名单' }).waitFor()
        assert.equal(await page.locator('#enrollment-ips').inputValue(), policy.items.join('\n'))
      }
      assert.deepEqual(errors, [])
      await page.close()
      console.log(role, 'OK')
    }
  } finally {
    await browser.close()
  }
})().catch(err => { console.error(err); process.exitCode = 1 })
