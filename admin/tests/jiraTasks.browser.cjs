const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || 'playwright')
const assert = require('node:assert/strict')
const path = require('node:path')
const { csp } = require('./browserSecurity.cjs')

;(async () => {
  const origin = 'http://127.0.0.1:5173'
  const user = { id: 'alice', username: 'alice', roles: ['USER'], permissions: [
    { name: 'automation.read', scope: 'ALL' }, { name: 'automation.write', scope: 'OWN' },
  ] }
  const site = 'https://jira.example'
  const hook = { id: 'a1', name: '分析问题', created_by: user.id, enabled: true, trigger_type: 'webhook',
    updated_at: '2026-12-20T00:00:00Z', trigger_config: {}, prompt: '分析 {{payload.jira_url}}' }
  const searches = [], deliveries = [], errors = []
  let configured = false
  let filterLoads = 0
  const browser = await chromium.launch({ channel: process.env.PLAYWRIGHT_CHANNEL || 'chrome', headless: true })
  try {
    const page = await browser.newPage({ viewport: { width: 1366, height: 900 } })
    page.setDefaultTimeout(8000)
    page.on('pageerror', err => errors.push(err.message))
    await page.addInitScript(() => localStorage.setItem('aie_browser_session', '1'))
    await page.route('**/*', async route => {
      const req = route.request()
      const url = new URL(req.url())
      if (url.origin !== origin) return route.abort()
      const p = url.pathname
      if (!p.startsWith('/api/')) {
        const file = /^\/assets\/[\w.-]+$/.test(p) ? p : '/index.html'
        return route.fulfill({ path: path.join(__dirname, '../dist', file), headers: { 'content-security-policy': csp } })
      }
      const json = (body, status = 200) => route.fulfill({ json: body, status })
      if (p === '/api/auth/me') return json(user)
      if (p === '/api/jira/settings') {
        if (req.method() === 'PUT') {
          assert.deepEqual(req.postDataJSON(), { site, token: 'synthetic-pat' })
          configured = true
        }
        return json({ site, configured })
      }
      if (p === '/api/jira/filters') {
        filterLoads++
        if (filterLoads === 3) return json({ error: '模拟网络故障' }, 503)
        const items = [{ id: '123', name: filterLoads > 1 ? '本周缺陷' : '我的缺陷' }, { id: '456', name: '待验收' }]
        if (filterLoads >= 2) items.push({ id: '789', name: '新增筛选器' })
        if (filterLoads >= 4) items.push({ id: '900', name: '切回后同步' })
        return json({ items })
      }
      if (p === '/api/automations') {
        assert.equal(url.searchParams.get('type'), 'webhook')
        return json({ items: [hook, { ...hook, id: 'a2', name: '修复缺陷' },
          { ...hook, id: 'a3', name: '已禁用', enabled: false }, { ...hook, id: 'a4', name: '他人的规则', created_by: 'bob' }] })
      }
      if (p === '/api/jira/search') {
        const query = req.postDataJSON()
        searches.push(query)
        if (query.jql === 'invalid') return json({ error: 'JQL 语法有误' }, 400)
        const key = 'APP-' + (query.start_at + 1)
        return json({ total: 2, items: [{ key, jira_url: site + '/browse/' + key, project: '产品研发',
          summary: query.jql.startsWith('filter = ') ? '筛选结果 ' + query.jql : query.jql ? '查询结果' : '修复登录时的提示信息', issue_type: 'Bug', priority: '高',
          status: '进行中', assignee: 'Alice', updated: '2026-12-12T00:00:00.000+0800' }] })
      }
      if (p.endsWith('/jira')) {
        deliveries.push([p, req.postDataJSON()])
        return json({ id: 'r1', status: 'pending_review' }, 202)
      }
      return json({ items: [] })
    })
    await page.goto(origin + '/jira-tasks')
    const click = name => page.getByRole('button', { name, exact: true }).click()
    await page.getByLabel('个人访问令牌（PAT）').fill('synthetic-pat')
    await click('保存并查询')
    await page.getByText('修复登录时的提示信息').waitFor()
    assert.deepEqual(searches.at(-1), { jql: '', start_at: 0 })
    const actions = page.getByRole('group', { name: 'APP-1 的 Webhook' })
    assert.deepEqual(await actions.getByRole('button').allTextContents(), ['分析问题', '修复缺陷'])
    await click('分析问题')
    await page.getByText('分析问题 · 等待审核').waitFor()
    assert.deepEqual(deliveries, [['/api/automations/a1/jira', { key: 'APP-1', jira_url: site + '/browse/APP-1', updated_at: hook.updated_at }]])
    const input = page.getByLabel('JQL', { exact: true })
    await click('我的缺陷')
    await page.getByText('筛选结果 filter = 123', { exact: true }).waitFor()
    assert.equal(await input.inputValue(), 'filter = 123')
    assert.equal(await page.getByRole('button', { name: '我的缺陷' }).getAttribute('aria-pressed'), 'true')
    await click('下一页')
    await page.getByRole('link', { name: 'APP-2' }).waitFor()
    assert.deepEqual(searches.at(-1), { jql: 'filter = 123', start_at: 1 })
    assert.equal(filterLoads, 1)
    const searchCount = searches.length
    await input.fill('project = SG AND priority = High')
    await click('刷新筛选器')
    await page.getByRole('button', { name: '新增筛选器' }).waitFor()
    await page.getByRole('heading', { name: /本周缺陷/ }).waitFor()
    assert.equal(await page.getByRole('button', { name: '本周缺陷' }).getAttribute('aria-pressed'), 'true')
    await click('刷新筛选器')
    await page.getByText(/模拟网络故障/).waitFor()
    assert.ok(await page.getByRole('button', { name: '新增筛选器' }).isVisible())
    await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await page.getByRole('button', { name: '切回后同步' }).waitFor()
    assert.equal(await input.inputValue(), 'project = SG AND priority = High')
    assert.ok(await page.getByRole('link', { name: 'APP-2' }).isVisible())
    assert.equal(searches.length, searchCount)
    assert.equal(deliveries.length, 1)
    await click('待验收')
    await page.getByText('筛选结果 filter = 456', { exact: true }).waitFor()
    assert.deepEqual(searches.at(-1), { jql: 'filter = 456', start_at: 0 })
    assert.equal(filterLoads, 4)
    await click('刷新')
    await page.getByRole('button', { name: '本周缺陷' }).waitFor()
    await page.getByRole('heading', { name: /待验收/ }).waitFor()
    await click('我的未完成事项')
    await page.getByText('修复登录时的提示信息').waitFor()
    assert.deepEqual(searches.at(-1), { jql: '', start_at: 0 })
    await input.fill('project = APP')
    await input.press('Enter')
    await page.getByText('查询结果', { exact: true }).waitFor()
    await click('下一页')
    await page.getByRole('link', { name: 'APP-2' }).waitFor()
    assert.deepEqual(searches.at(-1), { jql: 'project = APP', start_at: 1 })
    await input.fill('invalid')
    await click('查询')
    await page.getByText('JQL 语法有误').waitFor()
    await click('恢复默认')
    await page.getByText('修复登录时的提示信息').waitFor()
    assert.deepEqual(searches.at(-1), { jql: '', start_at: 0 })
    for (const width of [1366, 390]) {
      await page.setViewportSize({ width, height: 900 })
      const panel = page.locator('.jira-tasks')
      assert.ok(await panel.evaluate(el => el.scrollWidth <= el.clientWidth + 1), 'overflow at ' + width)
      if (process.env.JIRA_SHOTS) await page.screenshot({ path: path.join(process.env.JIRA_SHOTS, 'jira-' + width + '.png') })
    }
    await page.getByRole('link', { name: '管理 Webhook' }).click()
    await page.getByRole('tab', { name: /Webhook/, selected: true }).waitFor()
    assert.deepEqual(errors, [])
    console.log('Jira tasks browser tests passed')
  } finally {
    await browser.close()
  }
})().catch(err => { console.error(err); process.exitCode = 1 })
