// Run after npm run build. Both search inputs use isolated API fixtures.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || 'playwright')
const assert = require('node:assert/strict')
const path = require('node:path')
const { csp } = require('./browserSecurity.cjs')

;(async () => {
  const origin = 'http://127.0.0.1:5173'
  const doc = {
    id: 'project/sg/bug-patterns', path: 'project/sg/bug-patterns.md',
    title: 'SG 客户端 Bug 范式库（32 条）', namespace: 'project',
  }
  const other = { id: 'cases/index', title: '案例目录', path: 'cases/index.md', namespace: 'cases' }
  const browser = await chromium.launch({ channel: process.env.PLAYWRIGHT_CHANNEL || 'chrome', headless: true })
  try {
    const page = await browser.newPage()
    page.setDefaultTimeout(5000)
    const errors = []
    page.on('pageerror', err => errors.push(err.message))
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
      if (p === '/api/auth/me') return json({ username: 'test', roles: ['SUPER_ADMIN'], permissions: [{ name: '*', scope: 'ALL' }] })
      if (p === '/api/workflow-mcp/workflows') return json({ items: [{ id: 'triage', name: 'Bug 分析', description: '分析问题并生成报告。'.repeat(24) }] })
      if (p === '/api/workflow-mcp/skills') return json({ items: [{ id: 'report', name: '生成报告' }] })
      if (p === '/api/workflow-mcp/knowledge') return json({ items: [doc, other] })
      if (p === '/api/workflow-mcp/search' && url.searchParams.get('q') === 'Bug') {
        return json({ workflows: [{ id: 'triage', name: 'Bug 分析' }], knowledge: [doc] })
      }
      return json({ items: [] })
    })
    await page.goto(origin + '/mcp-servers/workflow-mcp')
    for (const tab of ['工作流', '技能包', '知识库']) {
      await page.locator('.tab-nav button').filter({ hasText: tab }).click()
      await page.locator('.wf-table tbody .table-actions').first().waitFor()
      const gaps = await page.locator('.wf-table').evaluate(table => {
        const right = table.getBoundingClientRect().right
        return Array.from(table.rows, row => right - row.lastElementChild.getBoundingClientRect().right)
      })
      assert.ok(gaps.every(gap => Math.abs(gap) < 1), `${tab}操作列未对齐表格右侧，偏差 ${gaps} px`)
    }
    const keyword = page.getByLabel('筛选知识文档')
    const ns = page.getByLabel('知识库命名空间')
    const rows = page.locator('.wf-table tbody tr')
    await page.getByText(other.title, { exact: true }).waitFor()
    for (const q of [' Bug ', 'BUG', 'sg/bug-patterns']) {
      await keyword.fill(q)
      assert.equal(await rows.count(), 1)
      assert.ok((await rows.innerText()).includes(doc.title))
    }
    await ns.selectOption('cases')
    await page.getByText(/没有匹配的文档/).waitFor()
    const search = page.getByPlaceholder(/统一搜索/)
    await search.fill('Bug')
    await search.press('Enter')
    await page.getByText(doc.title, { exact: true }).waitFor()
    await page.getByRole('button', { name: '清除筛选' }).click()
    await page.getByText(/没有匹配的文档/).waitFor()
    await keyword.fill('')
    assert.ok((await rows.innerText()).includes(other.title))
    await ns.selectOption('')
    assert.equal(await rows.count(), 2)
    assert.deepEqual(errors, [])
  } finally {
    await browser.close()
  }
})()
