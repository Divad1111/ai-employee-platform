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
    { event_type: 'CREATED', payload: { status: 'CREATED' } },
    { event_type: 'STATUS', payload: { from: 'CREATED', to: 'QUEUED' } },
    { event_type: 'STATUS', payload: { from: 'QUEUED', to: 'ASSIGNED', workstation_id: 'worker1' } },
    { event_type: 'SESSION', payload: { event: 'EVENT_TYPE_SESSION_READY', session_id: 'session_01' } },
    { event_type: 'STATUS', payload: { from: 'STARTING', to: 'RUNNING' } },
    { event_type: 'APPROVAL_REQUIRED', payload: { approval_id: 'a1' } },
    ...['当前计划：检查差异', '正在进行终端命令', '终端命令已完成', '工具调用已完成：read_file',
      '正在读取文件', '调用工具：read_file', '步骤 3 · 正在调用 read_file', '步骤 3 · read_file 完成 · 1.25 秒',
      '当前计划：检查差异', '工具调用失败：read_file', '完成核验：已检查差异', '  ']
      .map(message => ({ event_type: 'AGENT_ACTIVITY', payload: { message } })),
    { event_type: 'STATUS', payload: { from: 'RUNNING', to: 'SUCCESS', evidence: '已检查差异', message: 'Job executed successfully' } },
    { event_type: 'SESSION', payload: { event: 'EVENT_TYPE_SESSION_STOPPED' } },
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
    const compact = page.getByRole('checkbox', { name: '精简模式' })
    const timeline = page.locator('.job-timeline')
    assert.ok(await compact.isChecked())
    const header = page.locator('.panel-header').filter({ has: compact })
    const box = await header.boundingBox()
    const label = await header.locator('label').boundingBox()
    assert.ok(Math.abs(box.x + box.width - label.x - label.width) < 2 && Math.abs(box.y - label.y) < 2)
    assert.deepEqual(await timeline.locator('.job-tl-head strong').allTextContents(), [
      '执行过程', '运行中 → 执行失败', 'Agent 回复', '玩家已提交回答', '核实原任务',
      '任务已创建', '启动中 → 运行中', '等待操作审批', '执行过程', '执行过程', '运行中 → 执行成功',
    ])
    assert.equal(await timeline.locator('.job-tl-reply').count(), 1)
    assert.equal(await timeline.locator('.job-tl-meta, .job-tl-raw-btn').count(), 0)
    assert.equal(await timeline.getByText('当前计划：检查差异', { exact: true }).count(), 1)
    assert.equal(await timeline.getByText('工具调用失败：read_file', { exact: true }).count(), 1)
    assert.equal(await timeline.locator('.is-last .job-tl-labeled').getByText('已检查差异').count(), 1)
    assert.equal(await timeline.locator('.job-tl-error strong').first().textContent(), '等待授权')
    await compact.uncheck()
    assert.equal(await timeline.locator('.job-tl-item').count(), events.length)
    assert.equal(await timeline.locator('.is-last .job-tl-head strong').textContent(), '会话已停止')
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
    await compact.check()
    assert.equal(await timeline.locator('.job-tl-raw').count(), 0)
    assert.equal(await timeline.locator('.job-tl-reply').count(), 1)
    await page.setViewportSize({ width: 390, height: 844 })
    for (const wrapper of await page.locator('.md-table').all()) {
      assert.ok(await wrapper.evaluate(el => el.offsetWidth <= el.parentElement.clientWidth))
    }
  } finally {
    await browser.close()
  }
})()
