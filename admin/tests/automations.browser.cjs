const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || 'playwright')
const assert = require('node:assert/strict')
const path = require('node:path')
const { csp } = require('./browserSecurity.cjs')

;(async () => {
  const origin = 'http://127.0.0.1:5173'
  const employee = { id: 'emp1', owner_user_id: 'alice', name: '研发助手', status: 'ACTIVE' }
  const user = { id: 'alice', username: 'alice', roles: ['USER'], permissions: [
    { name: 'automation.read', scope: 'ALL' }, { name: 'automation.write', scope: 'OWN' },
  ] }
  const cron = {
    id: 'a1', name: '研发周报', prompt: '整理上周的研发进展和待解决问题。', employee_id: employee.id,
    created_by: user.id, enabled: false, timezone: 'UTC', notify_chat_id: 'oc_team', trigger_type: 'cron',
    trigger_config: { preset: 'weekly', expr: '0 0 * * 0', hour: 0, minute: 0, weekday: 0 },
  }
  const runs = []
  let binding = null
  const browser = await chromium.launch({ channel: process.env.PLAYWRIGHT_CHANNEL || 'chrome', headless: true })
  try {
    const page = await browser.newPage({ viewport: { width: 1366, height: 960 } })
    page.setDefaultTimeout(6000)
    const errors = []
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
      if (p === '/api/employees') return json({ items: [employee] })
      if (p === '/api/employees/emp1/overview') return json({ employee, feishu: binding, sessions: [], jobs: [] })
      if (p === '/api/automations') {
        const type = url.searchParams.get('type')
        if (type === 'cron') return json({ items: [cron, { ...cron, id: 'a2', created_by: 'bob', name: '月度汇总', enabled: true }] })
        if (type === 'calendar') return json({ items: [{ ...cron, trigger_type: type, name: '团队日历' }] })
        return json({ items: [{ ...cron, trigger_type: type, enabled: true, name: '代码合并通知',
          trigger_config: { path_token: 'demo', auth_modes: ['hmac', 'bearer'], security: cron.trigger_config.security } }] })
      }
      if (p === '/api/automations/a1' && req.method() === 'PATCH') return json(Object.assign(cron, req.postDataJSON()))
      if (p === '/api/automations/webhook-preview' || p === '/api/automations/a1/webhook-test') {
        const { prompt, body } = req.postDataJSON()
        if (body === '{}') return json({ error: '找不到字段 payload.order_id' }, 400)
        const data = JSON.parse(body)
        const rendered = prompt.replace('{{payload.order_id}}', data.order_id)
          .replace('{{payload.user.name}}', data.user?.name)
          .replace('{{payload.items[0].name}}', data.items?.[0].name)
          .replace('{{payload.items[0].quantity}}', data.items?.[0].quantity)
        const high = data.order_id === 'risk'
        const pending = cron.trigger_config.security?.execution === 'review'
        const payload = { ip: '127.0.0.1', body_json: body, rendered_prompt: rendered, check: {
          decision: high ? 'block' : pending ? 'review' : 'allow', risk: high ? 'high' : 'low', reasons: high ? ['覆盖任务指令'] : [],
          execution: pending ? 'review' : 'restricted', validation: 'passed', filtered: 0, on_risk: 'block',
        } }
        if (p.endsWith('preview')) return json(payload)
        const run = { id: 'r2', automation_id: 'a1', job_id: 'j2', trigger_source: 'webhook_test', status: 'job_created', created_at: new Date().toISOString(), payload }
        if (pending) {
          payload.review_card = { status: 'sent' }
          Object.assign(run, { id: 'r3', job_id: undefined, status: 'pending_review' })
        }
        runs.unshift(run)
        return json(run, 202)
      }
      if (p === '/api/automations/a1/runs/r3/review') {
        assert.equal(req.postDataJSON().action, 'approve')
        return json(Object.assign(runs[0], { status: 'job_created', job_id: 'j3' }))
      }
      if (p.startsWith('/api/automations/a1/runs/')) return json(runs.find(run => p.endsWith('/' + run.id)))
      if (p === '/api/automations/a1/run' && req.method() === 'POST') {
        runs.push({ id: 'r1', job_id: 'j1', trigger_source: 'manual', status: 'job_created', created_at: new Date().toISOString() })
        return json(runs[0], 202)
      }
      if (p === '/api/automations/a1/runs') return json({ items: runs })
      if (p === '/api/integrations/feishu/bindings') {
        if (req.method() === 'DELETE') binding = null
        else binding = { ...req.postDataJSON(), verified: true, owner_user_id: user.id }
        return json(binding || { status: 'deleted' })
      }
      return json({ items: [] })
    })

    const click = name => page.getByRole('button', { name, exact: true }).click()
    const tab = name => page.getByRole('tab', { name }).click()
    const snapshot = async name => {
      const panel = page.locator('.auto-page')
      assert.ok(await panel.evaluate(el => el.scrollWidth <= el.clientWidth + 1), name + ' overflows')
      if (process.env.AUTO_SHOTS) await panel.screenshot({ path: path.join(process.env.AUTO_SHOTS, name + '.png') })
    }

    await page.goto(origin + '/automations')
    await click('编辑')
    assert.equal(await page.getByLabel('星期').inputValue(), '0')
    assert.equal(await page.getByLabel('飞书通知 Chat ID').inputValue(), 'oc_team')
    await page.getByLabel('Prompt').fill('整理项目周报')
    await click('保存修改')
    await page.getByText('整理项目周报', { exact: true }).waitFor()
    assert.equal(cron.trigger_config.expr, '0 0 * * 0')
    assert.equal(cron.timezone, 'UTC')
    assert.equal(cron.enabled, false)
    await click('立即执行')
    await page.getByText('手动执行', { exact: true }).waitFor()
    assert.equal(runs.length, 1)
    await snapshot('cron')
    await tab('日历任务')
    await click('添加一步')
    await page.getByText('第 2 步').waitFor()
    await snapshot('calendar')
    await tab('Webhook')
    await click('填入示例')
    await click('渲染预览')
    await page.getByText(/请核对订单 A-1001/).waitFor()
    await click('详情')
    await page.getByText('调用示例').waitFor()
    const hook = page.locator('.auto-hook-detail')
    await hook.getByText(/安全策略 · 受限执行/).click()
    await hook.locator('.auto-policy fieldset > label select').first().selectOption('trusted')
    await hook.getByText(/仅用于可信来源/).waitFor()
    await hook.getByRole('button', { name: '添加字段' }).click()
    await hook.getByLabel('字段路径').fill('order_id')
    await hook.locator('.auto-policy-row select').selectOption('id')
    await hook.getByRole('button', { name: '撤销' }).click()
    await hook.getByText(/安全策略 · 受限执行/).click()
    const field = hook.getByLabel('Prompt')
    await field.fill('订单 ')
    await hook.getByLabel('插入变量').selectOption('payload.order_id')
    assert.equal(await field.inputValue(), '订单 {{payload.order_id}}')
    await click('保存 Prompt')
    await page.getByRole('button', { name: '保存 Prompt' }).waitFor({ state: 'hidden' })
    const preview = hook.getByRole('button', { name: '渲染预览' })
    await hook.getByLabel('请求体 JSON').fill('{}')
    await preview.click()
    await hook.getByText('找不到字段 payload.order_id').waitFor()
    await hook.getByLabel('请求体 JSON').fill('{"order_id":"risk"}')
    await preview.click()
    await hook.getByText('覆盖任务指令').waitFor()
    assert.ok(await hook.getByRole('button', { name: '测试投递' }).isDisabled())
    await hook.getByLabel('请求体 JSON').fill('{"order_id":"B-123"}')
    await preview.click()
    await hook.getByText('订单 B-123').waitFor()
    await click('测试投递')
    assert.equal(runs.length, 1)
    await click('确认投递')
    await page.locator('.auto-history').getByText('测试投递').waitFor()
    await page.getByText('投递内容', { exact: true }).click()
    await page.locator('.auto-delivery').getByText('订单 B-123').waitFor()
    assert.equal(runs.length, 2)
    await snapshot('webhook')
    await page.setViewportSize({ width: 760, height: 900 })
    await snapshot('narrow')
    await page.setViewportSize({ width: 1366, height: 960 })
    await hook.getByText(/安全策略 · 受限执行/).click()
    await hook.locator('.auto-policy fieldset > label select').first().selectOption('review')
    await click('保存规则')
    await page.getByRole('button', { name: '保存规则' }).waitFor({ state: 'hidden' })
    await preview.click()
    await hook.getByText('未命中风险规则 · 人工审核').waitFor()
    await click('测试投递')
    await click('确认投递')
    const waiting = page.locator('.auto-history > div').filter({ hasText: '待审核' })
    await waiting.locator('summary').click()
    await waiting.getByText(/已向规则创建人发送飞书私聊审批/).waitFor()
    await click('批准执行')
    await page.getByRole('dialog').getByRole('button', { name: '确认' }).click()
    await page.locator('.auto-history a[href="/jobs/j3"]').waitFor()
    await page.goto(origin + '/employees')
    await page.getByRole('link', { name: '飞书绑定', exact: true }).click()
    await page.locator('#feishu-bindings').waitFor()
    assert.ok(page.url().endsWith('/employees/emp1#feishu-bindings'))
    await click('绑定飞书')
    await page.getByLabel('机器人别名').fill('@小智')
    await page.getByLabel('飞书用户 OpenID').fill('ou_alice')
    if (process.env.AUTO_SHOTS) await page.locator('#feishu-bindings').screenshot({ path: path.join(process.env.AUTO_SHOTS, 'binding.png') })
    await click('保存绑定')
    await page.getByText('@小智', { exact: true }).waitFor()
    assert.equal(binding.employee_id, employee.id)
    await click('编辑绑定')
    await page.getByLabel('允许的群聊').fill('oc_team')
    await click('保存绑定')
    await page.getByText('oc_team', { exact: true }).waitFor()
    await click('解除绑定')
    await click('确认解除')
    await page.getByText('已解除飞书绑定').waitFor()
    assert.equal(binding, null)
    assert.deepEqual(errors, [])
    console.log('Automation tabs, run history, scoped controls and employee Feishu binding passed.')
  } finally {
    await browser.close()
  }
})().catch(err => { console.error(err); process.exitCode = 1 })
