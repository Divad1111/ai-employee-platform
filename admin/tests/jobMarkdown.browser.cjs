// Run after npm run build. Use the same reply for the result and both timeline events.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || 'playwright')
const assert = require('node:assert/strict')
const path = require('node:path')
const { csp } = require('./browserSecurity.cjs')

;(async () => {
  const origin = process.env.ADMIN_TEST_ORIGIN || 'http://127.0.0.1:5173'
  const reply = [
    '## 等待确认', '',
    '共检查 26 个修订。',
    '| Jira 单号 | 源修订 | test 提交 |',
    '|---|---|---|',
    '| SG-81226 | 232786、232790、232791 | `r232957` |',
    '| SG-81233 | 232792 | r232958 |',
    '- **合并方向**为 `develop → test`',
    '- [查看表格](https://example.com/sheet)', '',
    '单号 | 提交人 | 严重程度 | 原因',
    ':--- | --- | :---: | ---:',
    'SG-79992 | yuanhang | **中** | 文案缺失 \\| 异常',
    '以上暂缓合入。',
    '普通 | 文本', '--- | --- | ---', '',
    '```md', '| a | b |', '|---|---|', '```',
    '```text', 'x'.repeat(300), '```',
  ].join('\n')
  const events = [
    { event_type: 'AGENT_ACTIVITY', payload: { message: '正在检查 `test`' } },
    { event_type: 'STATUS', payload: {
      from: 'RUNNING', to: 'FAILED', error: '**等待授权**', message: '请查看 [说明](https://example.com/help)',
      evidence: '- 已检查 **工作副本**', session_id: 'session_01', total_tokens: '300', reply,
    } },
    { event_type: 'AGENT_REPLY', payload: { reply } },
    { event_type: 'INQUIRY_RESOLVED', payload: { option_name: '## 同意\n\n- 仅同步 `test`', via: 'web' } },
    { event_type: 'RECOVERY', payload: { reason: '**执行受阻**', message: '**执行受阻**' } },
  ].map((event, id) => ({ ...event, id, created_at: '2026-01-01T00:00:00Z' }))
  const browser = await chromium.launch({ channel: process.env.PLAYWRIGHT_CHANNEL || 'chrome', headless: true })
  try {
    const page = await browser.newPage()
    page.setDefaultTimeout(5000)
    await page.addInitScript(() => localStorage.setItem('aie_browser_session', '1'))
    await page.route('**/*', route => {
      const url = new URL(route.request().url())
      if (url.origin !== origin) return route.abort()
      const p = url.pathname
      if (!p.startsWith('/api/')) {
        if (process.env.ADMIN_TEST_ORIGIN) return route.continue()
        const file = /^\/assets\/[\w.-]+$/.test(p) ? p : '/index.html'
        return route.fulfill({ path: path.join(__dirname, '../dist', file), headers: { 'content-security-policy': csp } })
      }
      const json = body => route.fulfill({ json: body })
      if (p === '/api/auth/me') return json({ username: 'test', roles: ['SUPER_ADMIN'], permissions: [{ name: '*', scope: 'ALL' }] })
      if (p === '/api/jobs') return json({ items: [{
        id: 'demo', employee_id: 'agent', source: 'cron', status: 'RUNNING',
        prompt: '请检查各版本的合并记录并整理成表格。'.repeat(12),
      }] })
      if (p === '/api/jobs/demo') return json({ id: 'demo', employee_id: 'agent', prompt: '## 核验\n\n- **检查分支**', status: 'FAILED', result: reply })
      if (p === '/api/jobs/demo/events') return json({ items: events })
      if (p === '/api/jobs/demo/token-usage') return json({ summary: {} })
      return json({ items: [] })
    })
    await page.goto(origin + '/jobs')
    const row = page.getByRole('row').filter({ hasText: '定时任务' })
    await row.getByRole('button', { name: '取消', exact: true }).waitFor()
    for (const width of [1800, 1366, 760]) {
      await page.setViewportSize({ width, height: 900 })
      for (const label of ['定时任务', '时间线详情 →']) {
        const lines = await row.getByText(label, { exact: true }).evaluate(el => {
          const range = document.createRange()
          range.selectNodeContents(el)
          return new Set([...range.getClientRects()].map(rect => Math.round(rect.top))).size
        })
        assert.equal(lines, 1, label + ' at ' + width)
      }
    }
    await page.setViewportSize({ width: 1280, height: 720 })
    await page.goto(origin + '/jobs/demo')
    assert.equal(await page.locator('.job-prompt h4').textContent(), '核验')
    assert.equal(await page.locator('.job-prompt li strong').textContent(), '检查分支')
    assert.equal(await page.locator('.job-tl-item.is-neutral .job-tl-note code').textContent(), 'test')
    const failure = page.locator('.job-tl-item.is-danger')
    assert.equal(await failure.locator('.job-tl-error strong').textContent(), '等待授权')
    assert.equal(await failure.locator('.job-tl-note li strong').textContent(), '工作副本')
    assert.equal(await failure.locator('.job-tl-note a').getAttribute('href'), 'https://example.com/help')
    assert.equal(await failure.locator('.job-tl-meta').getByText('会话 session_01', { exact: true }).count(), 1)
    assert.equal(await failure.locator('.job-tl-note').filter({ hasText: '合计 300' }).textContent(), '输入 0 / 输出 0 / 合计 300')
    const answer = page.locator('.is-success .job-tl-labeled')
    assert.equal(await answer.getByRole('heading').textContent(), '同意')
    assert.equal(await answer.locator('li code').textContent(), 'test')
    assert.equal(await page.locator('.is-warning .job-tl-error strong').textContent(), '执行受阻')
    assert.equal(await page.getByText('执行受阻', { exact: true }).count(), 1)
    for (const selector of ['.job-result', '.is-danger .job-tl-reply', '.is-success .job-tl-reply']) {
      const body = page.locator(selector)
      assert.equal(await body.getByRole('heading').textContent(), '等待确认')
      assert.equal(await body.locator('li strong').textContent(), '合并方向')
      assert.equal(await body.locator('li code').textContent(), 'develop → test')
      assert.equal(await body.getByRole('link').getAttribute('href'), 'https://example.com/sheet')
      const tables = body.getByRole('table')
      assert.equal(await tables.count(), 2)
      assert.deepEqual(await tables.first().getByRole('columnheader').allTextContents(), ['Jira 单号', '源修订', 'test 提交'])
      assert.equal(await tables.first().locator('tbody tr').count(), 2)
      assert.equal(await tables.first().locator('td code').textContent(), 'r232957')
      assert.equal(await tables.last().locator('td strong').textContent(), '中')
      assert.equal(await tables.last().locator('td').last().textContent(), '文案缺失 | 异常')
      assert.equal(await tables.last().locator('td').last().evaluate(el => getComputedStyle(el).textAlign), 'right')
      assert.ok((await body.locator('p').last().textContent()).includes('以上暂缓合入。\n普通 | 文本'))
      assert.equal(await body.locator('pre code').first().textContent(), '| a | b |\n|---|---|')
      assert.equal(await body.locator('pre code').last().textContent(), 'x'.repeat(300))
      assert.ok(await body.evaluate(el => el.scrollWidth <= el.clientWidth))
    }
    await failure.getByRole('button', { name: '原始字段' }).click()
    assert.deepEqual(JSON.parse(await failure.locator('pre.job-tl-raw').textContent()), events[1].payload)
    await page.setViewportSize({ width: 390, height: 844 })
    for (const wrapper of await page.locator('.md-table').all()) {
      assert.ok(await wrapper.evaluate(el => el.offsetWidth <= el.parentElement.clientWidth))
    }
  } finally {
    await browser.close()
  }
})()
