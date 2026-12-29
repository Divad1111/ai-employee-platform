// Run after npm run build.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || 'playwright')
const assert = require('node:assert/strict')
const path = require('node:path')
const { csp } = require('./browserSecurity.cjs')

;(async () => {
  const origin = process.env.ADMIN_TEST_ORIGIN || 'http://127.0.0.1:5173'
  const items = Array.from({ length: 50 }, (_, i) => ({
    id: String(i), name: `report-${i}.md`, type: 'report', job_id: 'demo', size_bytes: 128,
  }))
  items[0].delivery = true
  items[0].workstation_id = 'WS-01'
  items[1].delivery = true
  const browser = await chromium.launch({ channel: process.env.PLAYWRIGHT_CHANNEL || 'chrome', headless: true })
  try {
    const page = await browser.newPage()
    page.setDefaultTimeout(5000)
    const pending = Promise.withResolvers()
    await page.addInitScript(() => localStorage.setItem('aie_browser_session', '1'))
    const removed = []
    await page.context().route('**/*', async route => {
      const url = new URL(route.request().url())
      if (url.origin !== origin) return route.abort()
      const p = url.pathname
      if (!p.startsWith('/api/')) {
        if (process.env.ADMIN_TEST_ORIGIN) return route.continue()
        const file = /^\/assets\/[\w.-]+$/.test(p) ? p : '/index.html'
        return route.fulfill({ path: path.join(__dirname, '../dist', file), headers: { 'content-security-policy': csp } })
      }
      if (p === '/api/auth/me') return route.fulfill({ json: { username: 'test', roles: ['SUPER_ADMIN'], permissions: [{ name: '*', scope: 'ALL' }] } })
      if (p === '/api/artifacts') return route.fulfill({ json: { items } })
      if (p === '/api/artifacts/0/share') {
        assert.equal(url.searchParams.get('days'), '7')
        return route.fulfill({ json: { url: origin + '/delivery/0#123.test', expires_at: '2026-12-31T00:00:00Z' } })
      }
      if (route.request().method() === 'DELETE') {
        removed.push(p)
        return route.fulfill({ status: 204 })
      }
      if (p.startsWith('/api/deliveries/')) {
        if (route.request().headers()['x-aie-share'] !== '123.test') return route.fulfill({ status: 404 })
        return route.fulfill({ body: '# 交付成功', headers: { 'X-File-Name': encodeURIComponent('报告.md') } })
      }
      if (p === '/api/artifacts/0/download') {
        await pending.promise
        return route.fulfill({ body: '# 测试报告\n\n**通过**\n\n'.repeat(80) })
      }
      if (p === '/api/artifacts/1/download') return route.fulfill({ status: 404 })
      if (p === '/api/artifacts/2/download') return route.fulfill({ body: ' ' })
      return route.fulfill({ json: { items: [] } })
    })
    await page.goto(origin + '/artifacts')
    const buttons = page.getByRole('button', { name: '查看 Markdown' })
    const dialog = page.getByRole('dialog')
    await buttons.first().click()
    await dialog.getByRole('status').waitFor()
    await dialog.getByRole('button', { name: '关闭预览' }).click()
    await dialog.waitFor({ state: 'hidden' })
    assert.ok(await buttons.first().evaluate(el => document.activeElement === el))
    await buttons.first().click()
    await dialog.getByRole('status').waitFor()
    pending.resolve()
    assert.equal(await dialog.locator('strong').first().textContent(), '通过')
    for (const width of [1280, 390]) {
      await page.setViewportSize({ width, height: 720 })
      assert.ok(await dialog.evaluate(el => {
        const rect = el.getBoundingClientRect()
        return rect.top >= 0 && rect.bottom <= innerHeight && rect.left >= 0 && rect.right <= innerWidth
      }))
      assert.ok(await dialog.locator('.modal-body').evaluate(el => el.scrollHeight > el.clientHeight))
    }
    await page.keyboard.press('Escape')
    await dialog.waitFor({ state: 'hidden' })
    await buttons.nth(1).click()
    assert.match(await dialog.getByRole('alert').textContent(), /404/)
    await dialog.getByRole('button', { name: '关闭预览' }).click()
    await buttons.nth(2).click()
    await dialog.getByText('文件内容为空').waitFor()
    await page.keyboard.press('Escape')
    await page.getByLabel('只看交付文件').check()
    assert.equal(await buttons.count(), 2)
    const opened = page.context().waitForEvent('page')
    await page.getByRole('button', { name: '打开链接' }).first().click()
    const delivery = await opened
    await page.getByText(/链接已打开/).waitFor()
    await delivery.waitForURL(origin + '/delivery/0#123.test')
    await delivery.getByText('交付成功').waitFor()
    assert.equal(await delivery.getByRole('link', { name: '下载原文件' }).getAttribute('download'), '报告.md')
    await delivery.close()
    await page.getByLabel('选择 report-0.md').check()
    await page.getByLabel('选择 report-1.md').check()
    await page.getByRole('button', { name: /批量删除/ }).click()
    await dialog.getByRole('button', { name: '永久删除' }).click()
    await page.getByText(/已删除 2 个交付文件/).waitFor()
    assert.deepEqual(removed.sort(), ['/api/artifacts/0', '/api/artifacts/1'])
    await page.goto(origin + '/delivery/1#invalid')
    await page.getByText(/文件或链接已失效/).waitFor()
  } finally {
    await browser.close()
  }
})()
