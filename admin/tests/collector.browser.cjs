const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || 'playwright')
const { createServer } = require('node:http')
const { readFile, mkdir } = require('node:fs/promises')
const path = require('node:path')
const assert = require('node:assert/strict')
const { csp } = require('./browserSecurity.cjs')

;(async () => {
  const root = path.join(__dirname, '../dist')
  const user = { id: 'alice', username: 'alice', display_name: '测试用户', roles: ['ADMIN'] }
  const targets = []
  const rules = []
  const runs = []
  let extra = []
  let writable = true
  let lastInput
  let forbiddenReads = 0
  let bindings = []
  let hook = { id:'jira', name:'Jira', path:'/api/collector/webhooks/jira', enabled:false, mode:'bearer', version:0, token_source:'none' }
  let savedProfile
  let profile = {
    display_name: '测试用户', aliases: ['Alice'], timezone: 'Asia/Shanghai',
    scopes: 'offline_access docx:document:readonly', granted_scopes: 'docx:document:readonly',
    authorized: true, needs_reauthorization: false, feishu_name: '测试用户', feishu_open_id: 'ou_test',
    has_refresh_token: true, platform_app_available: true, has_jira_token: true,
    redirect_uri: 'https://platform.example/api/collector/oauth/callback',
    capabilities: [{ name: '云文档读取', status: 'granted' }, { name: '云文档编辑', status: 'not_granted' }],
  }
  const server = createServer(async (req, res) => {
    res.setHeader('Content-Security-Policy', csp)
    const url = new URL(req.url, 'http://localhost')
    const json = (value, status = 200) => {
      res.writeHead(status, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify(value))
    }
    const body = async () => {
      const chunks = []
      for await (const chunk of req) chunks.push(chunk)
      return JSON.parse(Buffer.concat(chunks) || '{}')
    }
    if (url.pathname.startsWith('/api/')) {
      if (url.pathname === '/api/setup/status') return json({ initialized: true, needs_setup: false })
      if (url.pathname === '/api/auth/login') {
        res.setHeader('Set-Cookie', 'aie_session=synthetic; HttpOnly; SameSite=Strict; Path=/')
        return json({ token: '', user })
      }
      if (!req.headers.cookie?.includes('aie_session=synthetic')) return json({ error: '未登录' }, 401)
      if (url.pathname === '/api/auth/me') return json({ ...user, permissions: [{ name: '*', scope: 'ALL' }] })
      if (url.pathname === '/api/users') return json({ items: [user, { id: 'bob', username: 'bob', display_name: '另一位用户' }] })
      if (url.pathname === '/api/collector/profile') {
        if (req.method === 'PUT') {
          savedProfile = await body()
          assert.equal(savedProfile.granted_scopes, undefined)
          assert.equal(savedProfile.secret_ref, undefined)
          profile = { ...profile, ...savedProfile }
          delete profile.credentials
        }
        return json(profile)
      }
      if (url.pathname === '/api/collector/discover') return json({
        type: 'sheet', sheets: [{ sheet_id: 'tab1', title: '研发计划' }],
        sample_rows: [['单号', '标题', '开发人', '状态', '截止日期']],
      })
      if (url.pathname === '/api/collector/preview') return json({
        count: 2, changes: 2, status: 'success', preview: true, events: [],
        samples: [{ id: 'p1', title: '完善采集规则', status: '进行中', due_date: '2026-11-20' }],
      })
      if (url.pathname === '/api/collector/targets' && req.method === 'POST') {
        const target = await body()
        assert.equal(target.config.identity, 'auto')
        target.id = 'target-1'; target.version = 1
        targets.push(target)
        return json(target)
      }
      if (url.pathname === '/api/collector/targets/target-1/scan') {
        const run = { id: 'run1', target_id: 'target-1', target_name: targets[0].name, source: 'sheet', status: 'queued', count: 0, changes: 0, started_at: new Date().toISOString(), events: [], samples: [] }
        runs.unshift(run)
        return json(run, 202)
      }
      if (url.pathname === '/api/collector/rules' && req.method === 'POST') {
        const rule = await body(); rule.id = 'rule1'; rules.push(rule); return json(rule)
      }
      if (url.pathname === '/api/collector/rules/preview') return json({ items: [] })
      if (url.pathname === '/api/collector/webhooks') return json({can_write: writable, origin: 'https://platform.example', items: [hook, ...extra]})
      if (url.pathname === hook.path && req.method === 'PUT') {
        lastInput = await body()
        hook = {...hook, mode:lastInput.mode, enabled:lastInput.enabled, token_source:'vault', version:hook.version+1, updated_at:new Date().toISOString()}
        return json(hook)
      }
      if (url.pathname === hook.path+'/bindings') {
        if (!writable) forbiddenReads++
        return json({items:bindings})
      }
      if (url.pathname === '/api/collector/jira-route') {
        const route = await body()
        bindings = route.account ? [{...route, owner_id:'bob', username:url.searchParams.get('username')}] : []
        return json(route)
      }
      if (url.pathname === '/api/collector/sources') return json({items: targets.map(t => ({...t, mine:t.id, subscribers:1, subscriptions:1, status:'待授权'}))})
      if (url.pathname === '/api/collector/items') return json({ items: [] })
      if (url.pathname.startsWith('/api/collector/records/')) {
        const kind = url.pathname.split('/').pop()
        const rows = url.searchParams.get('owner_id') === 'bob' ? [] : ({ target: targets, rule: rules, run_status: runs, run: runs.filter(r=>r.status==='success'||r.status==='failed'), delivery: [] }[kind] || [])
        return json({ items: rows, total: rows.length })
      }
      return json({ items: [] })
    }
    try {
      const requested = path.resolve(root, '.' + url.pathname)
      const filename = requested.startsWith(root + path.sep) && path.extname(requested) ? requested : path.join(root, 'index.html')
      res.setHeader('Content-Type', { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css' }[path.extname(filename)] || 'application/octet-stream')
      res.end(await readFile(filename))
    } catch { res.writeHead(404); res.end() }
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  let browser
  try {
    browser = await chromium.launch({ channel: process.env.PLAYWRIGHT_CHANNEL || 'chrome', headless: true })
    const page = await browser.newPage({ viewport: { width: 1536, height: 1100 } })
    const errors = []
    page.setDefaultTimeout(10000)
    page.on('pageerror', e => errors.push(e.message))
    const base = `http://127.0.0.1:${server.address().port}`
    await page.goto(base + '/login')
    await page.getByPlaceholder('请输入管理员账号').fill('alice')
    await page.getByPlaceholder('请输入管理员密码').fill('synthetic')
    await page.getByRole('button', { name: '立即登录', exact: true }).click()
    await page.getByRole('button', { name: '退出登录', exact: true }).waitFor()
    await page.goto(base + '/mcp-servers/personal-work-collector')
    await page.getByRole('heading', { name: '工作采集中心', exact: true }).waitFor()
    await page.getByRole('button', { name: '接入与身份', exact: true }).click()
    await page.getByText('范围已授权', { exact: true }).waitFor()
    await page.getByRole('heading', {name:'我的 Jira 分发绑定'}).waitFor()
    const scopeHeader = page.locator('.col-scope-header')
    const selectAll = scopeHeader.getByRole('button', { name: '全选', exact: true })
    const clearAll = scopeHeader.getByRole('button', { name: '取消全选' })
    const scopeBoxes = page.locator('.col-scope-option input')
    const totalScopes = await scopeBoxes.count()
    assert.ok(totalScopes > 2)
    assert.equal(await scopeBoxes.filter({ visible: true }).count(), totalScopes)
    assert.equal(await page.locator('.col-scope-option input:checked').count(), 2)
    await clearAll.click()
    assert.ok(await clearAll.isDisabled())
    assert.ok(await page.getByRole('button', { name: '更新飞书授权' }).isDisabled())
    await page.getByText(/^高级授权设置与手动导入凭证/).click()
    const scopeInput = page.getByLabel(/权限 Scope/)
    await scopeInput.fill('custom:read  offline_access')
    await selectAll.click()
    assert.equal(await page.locator('.col-scope-option input:checked').count(), totalScopes)
    assert.ok(await selectAll.isDisabled())
    assert.equal((await scopeInput.inputValue()).split(' ').length, totalScopes + 1)
    await page.setViewportSize({ width: 390, height: 844 })
    assert.ok(await scopeHeader.evaluate(el => el.scrollWidth <= el.clientWidth))
    await clearAll.click()
    assert.equal(await scopeInput.inputValue(), 'custom:read')
    await page.getByRole('checkbox', { name: /云文档读取/ }).check()
    await scopeHeader.getByText(`已选 1 / ${totalScopes}`).waitFor()
    assert.equal(savedProfile, undefined)
    await page.setViewportSize({ width: 1536, height: 1100 })
    const secret = page.getByLabel(/飞书项目 Plugin Secret/)
    assert.equal(await secret.inputValue(), '')
    await secret.fill('synthetic-personal-secret')
    await page.getByRole('button', { name: '保存接入设置', exact: true }).click()
    await page.getByText('个人接入设置已保存。', { exact: true }).waitFor()
    assert.equal(savedProfile.credentials.meego_secret, 'synthetic-personal-secret')
    assert.equal(savedProfile.scopes, 'custom:read docx:document:readonly')
    assert.equal(await secret.inputValue(), '')
    await page.getByRole('button', { name: '＋ 添加扫描目标', exact: true }).click()
    const editor = page.getByRole('dialog', { name: '配置扫描目标' })
    await editor.getByLabel('名称', { exact: true }).fill('研发周计划')
    await editor.getByLabel('资源链接', { exact: true }).fill('https://test.feishu.cn/sheets/test')
    await editor.getByRole('button', { name: '读取资源结构', exact: true }).click()
    await editor.getByLabel('研发计划 tab1').check()
    await editor.getByRole('button', { name: '预览本次扫描', exact: true }).click()
    await editor.getByText('找到 2 条记录', { exact: true }).waitFor()
    assert.equal(targets.length, 0, 'Preview must not save a target')
    if (process.env.COLLECTOR_SCREENSHOT_DIR) {
      await mkdir(process.env.COLLECTOR_SCREENSHOT_DIR, { recursive: true })
      await page.screenshot({ path: path.join(process.env.COLLECTOR_SCREENSHOT_DIR, 'collector-target.png'), animations: 'disabled' })
    }
    await editor.getByRole('button', { name: '保存扫描目标', exact: true }).click()
    await editor.waitFor({ state: 'hidden' })
    assert.equal(targets[0].enabled, false)
    await page.getByRole('button', {name:'公共采集源', exact:true}).click()
    await page.getByRole('button', {name:'管理',exact:true}).click()
    await page.getByRole('dialog', {name:'管理公共源'}).getByRole('button',{name:'取消'}).click()
    await page.getByRole('button', { name: '我的订阅', exact: true }).click()
    await page.getByRole('button', { name: '立即扫描', exact: true }).click()
    await page.getByText('已加入扫描队列，运行结果会自动刷新。', { exact: true }).waitFor()
    await page.getByText('排队中 · 0 条', { exact: true }).waitFor()
    await page.getByRole('button', { name: '我的匹配规则', exact: true }).click()
    await page.getByRole('button', { name: '＋ 新建规则', exact: true }).click()
    const rule = page.getByRole('dialog', { name: '编辑通知规则' })
    await rule.getByLabel('名称', { exact: true }).fill('状态变化时提醒')
    await rule.getByRole('button', { name: '＋ 添加条件', exact: true }).click()
    await rule.getByLabel('命中后').selectOption('batched')
    await rule.getByRole('button', { name: '保存规则', exact: true }).click()
    await rule.waitFor({ state: 'hidden' })
    assert.equal(rules[0].conditions[0].field, 'status')
    assert.equal(rules[0].action, 'batched')
    await page.getByLabel('采集配置所属用户').selectOption('bob')
    await page.getByText('先定义一条关注规则', { exact: true }).waitFor()
    assert.equal(await page.getByText('状态变化时提醒', { exact: true }).count(), 0)
    await page.getByLabel('采集配置所属用户').selectOption('')
    await page.getByRole('button', { name: '概览', exact: true }).click()
    await page.getByText('研发周计划', { exact: true }).waitFor()
    assert.equal(await page.locator('.col-tabs .active').innerText(), '概览')
    if (process.env.COLLECTOR_SCREENSHOT_DIR) await page.screenshot({ path: path.join(process.env.COLLECTOR_SCREENSHOT_DIR, 'collector-overview.png'), fullPage: true, animations: 'disabled' })
    Object.assign(runs[0], { collection_mode: 'reused', source_scanned_at: new Date().toISOString(), status: 'success', read_identity: 'app' })
    await page.reload()
    await page.getByRole('button', { name: '采集与变更历史', exact: true }).click()
    await page.getByText('复用来源快照', { exact: true }).waitFor()
    await page.getByRole('button', { name: '查看过程' }).click()
    await page.getByText(/复用来源快照 · 来源采集于/).waitFor()
    await page.getByRole('button', { name: '关闭', exact: true }).click()
    await page.getByRole('button', { name: '概览', exact: true }).click()
    const button = name => page.getByRole('button', {name, exact:true})
    const probeTime = new Date(Date.now()+3600000).toISOString()
    Object.assign(runs[0], {status:'failed', retry:{failures:3,open:true,next_at:probeTime}, next_at:probeTime})
    await page.reload()
    await button('我的订阅').click()
    await page.getByText('已熔断 · 连续失败 3 次', {exact:true}).waitFor()
    await button('采集与变更历史').click()
    await button('查看过程').click()
    await page.getByText(/触发熔断，计划于/).waitFor()
    await button('关闭').click()
    await button('Webhook接入').click()
    await page.getByText('https://platform.example/api/collector/webhooks/jira').waitFor()
    if (process.env.COLLECTOR_SCREENSHOT_DIR) {
      await mkdir(process.env.COLLECTOR_SCREENSHOT_DIR, {recursive:true})
      await page.screenshot({ path:path.join(process.env.COLLECTOR_SCREENSHOT_DIR, 'collector-webhooks.png'), fullPage:true, animations:'disabled' })
    }
    await button('生成 Token').click()
    const token = page.getByLabel(/^接入 Token/)
    const generated = await token.inputValue()
    assert.match(generated, /^[a-f0-9]{64}$/)
    assert.equal(await token.getAttribute('type'), 'password')
    await page.getByLabel('启用接入').check()
    await button('保存配置').click()
    await page.getByText('接入配置已保存').waitFor()
    assert.deepEqual(lastInput, {enabled:true, mode:'bearer', version:0, token:generated})
    assert.equal(await token.inputValue(), '')
    assert.ok(!(await page.content()).includes(generated))
    await page.getByLabel('验证方式').selectOption('hmac')
    await page.getByLabel('启用接入').uncheck()
    await button('保存配置').click()
    await page.getByText('已停用', {exact:true}).waitFor()
    assert.deepEqual(lastInput, {enabled:false, mode:'hmac', version:1, token:''})
    await button('新增绑定').click()
    await page.getByLabel('平台用户名').fill('bob')
    await page.getByLabel('Jira 站点').fill('https://tracker.example')
    await page.getByLabel('负责人账号').fill('bob-jira')
    await button('保存绑定').click()
    await page.getByText('bob-jira', {exact:true}).waitFor()
    assert.equal(bindings[0].username, 'bob')
    extra = [{...hook, id:'example', name:'Example', path:'/api/collector/webhooks/example'}]
    await button('刷新').click()
    await page.getByLabel('接入来源').selectOption('example')
    await page.getByRole('heading', {name:'Example Webhook'}).waitFor()
    assert.equal(await button('新增绑定').count(), 0)
    await page.getByText('https://platform.example/api/collector/webhooks/example', {exact:true}).waitFor()
    writable = false
    assert.ok(page.url().endsWith('?tab=webhooks'))
    await page.reload()
    await page.getByText('只读', {exact:true}).waitFor()
    await page.getByText(/X-Hub-Signature: sha256=/).waitFor()
    assert.equal(await button('保存配置').count(), 0)
    assert.equal(await button('生成 Token').count(), 0)
    assert.equal(await button('新增绑定').count(), 0)
    assert.equal(await token.count(), 0)
    assert.equal(forbiddenReads, 0)
    await page.setViewportSize({ width: 390, height: 844 })
    assert.ok(await page.locator('.collector-page').evaluate(el => el.getBoundingClientRect().width) < 400)
    assert.ok(await page.locator('.col-hook').evaluate(el => el.scrollWidth <= el.clientWidth))
    await button('概览').click()
    assert.ok(!page.url().includes('tab=webhooks'))
    assert.deepEqual(errors, [])
    console.log('Collector browser tests passed: personal credentials, target discovery/preview/save, queued scans, rules, owner isolation, Webhook auth, bindings, read-only permissions, responsive layout.')
  } finally {
    if (browser) await browser.close()
    await new Promise(resolve => server.close(resolve))
  }
})().catch(err => { console.error(err); process.exit(1) })
