// Isolated browser regression for every backup timestamp surface, including
// UTC-to-local conversion across midnight. No business data is modified.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || 'playwright')
const assert = require('node:assert/strict')
const path = require('node:path')
const { spawn } = require('node:child_process')

;(async () => {
  let server
  const base = process.env.BACKUP_UI_URL || 'http://127.0.0.1:19092'
  let browser
  try {
    if (!process.env.BACKUP_UI_URL) {
      server = spawn(process.execPath, [path.join(__dirname, '../node_modules/vite/bin/vite.js'), 'preview', '--host', '127.0.0.1', '--port', '19092', '--strictPort'], { cwd: path.join(__dirname, '..'), windowsHide: true, stdio: 'ignore' })
      for (let i = 0; i < 100; i++) {
        if (await fetch(base).then(r => r.ok).catch(() => false)) break
        await new Promise(resolve => setTimeout(resolve, 100))
      }
    }
    browser = await chromium.launch({ channel: process.env.PLAYWRIGHT_CHANNEL || 'chrome', headless: true })
    const page = await browser.newPage({ viewport: { width: 1440, height: 1050 }, timezoneId: 'Asia/Shanghai' })
    const errors = []
    await require('./browserSecurity.cjs').enforceCSP(page, errors)
    page.on('pageerror', error => errors.push(error.message))
    const stamp = '2026-10-23T16:30:45Z'
    const shown = '2026/10/24 00:30:45'
    let savedPolicy
    const run = { id: 'run-1', backup_id: 'snapshot-1', scope: 'FULL', status: 'SUCCESS', trigger_type: 'MANUAL', created_at: stamp, updated_at: stamp, duration_ms: 1000, artifact_size: 1024, file_count: 3, checksum: 'abc', destinations: [], manifest: {} }
    await page.addInitScript(() => localStorage.setItem('aie_browser_session', '1'))
    await page.route(url => url.pathname.startsWith('/api/'), route => {
      const suffix = new URL(route.request().url()).pathname.replace(/^\/api/, '')
      if (suffix === '/backups/policies' && route.request().method() === 'POST') {
        savedPolicy = { ...route.request().postDataJSON(), id: 'policy-2' }
        return route.fulfill({ json: savedPolicy })
      }
      if (suffix === '/backups/policies/policy-2' && route.request().method() === 'PUT') {
        savedPolicy = { ...route.request().postDataJSON(), id: 'policy-2' }
        return route.fulfill({ json: savedPolicy })
      }
      const fixtures = {
        '/auth/me': { roles: ['SUPER_ADMIN'], permissions: [{ name: '*', scope: 'ALL' }], username: 'ui-test' },
        '/backups/overview': { total_runs: 1, success_runs: 1, failed_runs: 0, partial_runs: 0, total_policies: 1, active_policies: 1, total_destinations: 1, total_artifact_size: 1024, last_success_run_at: stamp, next_scheduled_at: stamp },
        '/backups/runs': { items: [run], total: 1 },
        '/backups/policies': { items: [{ id: 'policy-1', name: '每日备份', enabled: true, scope: 'FULL', schedule_type: 'CRON', cron_expression: '0 2 * * *', timezone: 'Asia/Shanghai', retention_keep_last: 7, compression_algorithm: 'zstd', compression_level: 3, encryption_enabled: false, destination_ids: [], last_run_at: stamp, next_run_at: stamp, last_run_status: 'SUCCESS' }] },
        '/backups/destinations': { items: [{ id: 'dest-1', name: '本地', type: 'LOCAL', enabled: true, config: { path: '/data/backups' }, last_test_at: stamp, last_test_status: 'SUCCESS' }] },
        '/backups/restore-jobs': { items: [{ id: 'restore-1', backup_run_id: run.id, status: 'SUCCESS', started_at: stamp, completed_at: stamp }] },
      }
      if (savedPolicy) fixtures['/backups/policies'].items.push({ ...savedPolicy, enabled: true })
      return route.fulfill({ json: fixtures[suffix] || { items: [] } })
    })
    const tab = name => page.locator('.tab-nav button').filter({ hasText: name }).click()
    const expectStamp = async locator => {
      await locator.waitFor()
      assert.ok((await locator.innerText()).includes(shown), await locator.innerText())
    }
    await page.goto(base + '/backups')
    // Summary and recent history contain a full date; midnight stays on Oct 24.
    await page.getByText(`最近一次成功备份生成于 ${shown}`, { exact: false }).waitFor()
    await expectStamp(page.locator('tbody tr').first())
    await page.getByRole('button', { name: '详情', exact: true }).first().click()
    await expectStamp(page.locator('.modal-body'))
    await page.getByRole('button', { name: '关闭', exact: true }).click()
    await tab('备份策略')
    await expectStamp(page.locator('tbody tr').first())
    assert.equal((await page.locator('tbody tr').first().innerText()).split(shown).length - 1, 2)

    // Create weekly, then edit the enabled policy and reopen its monthly schedule.
    const preset = page.getByLabel('执行计划 (Schedule)')
    const time = page.getByLabel('执行时间', { exact: true })
    const row = page.locator('tbody tr').filter({ hasText: '周期测试' })
    const edit = row.getByRole('button', { name: '编辑' })
    await page.getByRole('button', { name: /新建备份策略/ }).click()
    await page.getByPlaceholder(/每日全量核心备份/).fill('周期测试')
    await preset.selectOption('weekly')
    assert.equal(await page.getByLabel('星期').inputValue(), '0')
    assert.equal(await time.inputValue(), '03:00')
    await page.getByLabel('星期').selectOption('3')
    await time.fill('04:07')
    await page.getByRole('button', { name: '创建策略', exact: true }).click()
    await row.getByText('7 4 * * 3', { exact: true }).waitFor()
    assert.equal(savedPolicy.schedule_type, 'CRON')
    assert.equal(savedPolicy.enabled, false)
    await edit.click()
    assert.equal(await preset.inputValue(), 'weekly')
    assert.equal(await page.getByLabel('星期').inputValue(), '3')
    assert.equal(await time.inputValue(), '04:07')
    await preset.selectOption('monthly')
    await page.getByLabel('每月日期').selectOption('31')
    await page.getByText(/将跳过该月的备份/).waitFor()
    await time.fill('23:59')
    await page.getByRole('button', { name: '保存策略修改' }).click()
    await row.getByText('59 23 31 * *', { exact: true }).waitFor()
    assert.equal(savedPolicy.enabled, true)
    await edit.click()
    assert.equal(await preset.inputValue(), 'monthly')
    assert.equal(await page.getByLabel('每月日期').inputValue(), '31')
    assert.equal(await time.inputValue(), '23:59')
    await preset.selectOption('custom')
    assert.equal(await page.getByLabel('Cron 表达式', { exact: true }).inputValue(), '59 23 31 * *')
    await page.getByRole('button', { name: '取消', exact: true }).click()

    await tab('存储目标')
    await expectStamp(page.getByText('最后连通测试:', { exact: false }))
    await tab('备份历史记录')
    await expectStamp(page.locator('tbody tr').first())
    await page.getByRole('button', { name: '详情', exact: true }).click()
    await expectStamp(page.locator('.modal-body'))
    await page.getByRole('button', { name: '关闭', exact: true }).click()
    await page.getByRole('button', { name: '恢复', exact: true }).click()
    await expectStamp(page.locator('.modal-body'))
    await page.locator('.modal-close-btn').click()
    await page.getByRole('button', { name: '删除', exact: true }).click()
    await expectStamp(page.getByRole('dialog'))
    await page.getByRole('button', { name: '取消', exact: true }).click()
    await tab('容灾恢复任务')
    await expectStamp(page.locator('tbody tr').first())
    assert.equal((await page.locator('tbody tr').first().innerText()).split(shown).length - 1, 2)
    assert.deepEqual(errors, [])
    console.log('PASS: full backup dates in summary, recent/history lists, details, policies, destinations, restore/delete confirmations and restore jobs; local midnight conversion')
  } finally {
    await browser?.close()
    server?.kill()
  }
})().catch(error => { console.error(error); process.exitCode = 1 })
