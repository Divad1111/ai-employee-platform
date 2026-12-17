const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || 'playwright')
const { createServer } = require('node:http')
const { readFile } = require('node:fs/promises')
const path = require('node:path')
const assert = require('node:assert/strict')
const { csp } = require('./browserSecurity.cjs')

;(async()=>{
  const user = {id:'tester',username:'tester',roles:['ADMIN'],status:'active'}
  const servers = ['jira','remote'].map(name=>({id:name,name,server_type:'custom',transport:'http',status:'active',can_export:true,can_manage:true,endpoint:'https://example.org/mcp'}))
  const creds = ['jira','remote'].map(provider=>({id:provider,provider,credential_name:provider+' existing',owner_id:user.id,owner_type:'USER',auth_type:'pat',status:'active'}))
  creds.push({...creds[0],id:'jira-2',owner_id:'someone',credential_name:'second credential'})
  let checks = 0
  const inputs = []
  let selected
  const root = path.resolve(__dirname,'../dist')
  const server=createServer(async(req,res)=>{
    const uri=new URL(req.url,'http://localhost').pathname
    res.setHeader('Content-Security-Policy', csp)
    const json=data=>{res.setHeader('Content-Type','application/json');res.end(JSON.stringify(data))}
    const body=async()=>{const chunks=[];for await(const chunk of req)chunks.push(chunk);return JSON.parse(Buffer.concat(chunks))}
    if(uri.startsWith('/api/')){
      switch(uri){
        case '/api/setup/status': return json({initialized:true,needs_setup:false})
        case '/api/auth/login': res.setHeader('Set-Cookie','aie_session=synthetic; HttpOnly; Path=/');return json({user})
        case '/api/auth/me': return json({...user,permissions:[{name:'*',scope:'ALL'}]})
        case '/api/me/mcp-policy': return json({can_write:true,collector_can_write:true})
        case '/api/users': return json({items:[user,{id:'someone',username:'second-user'}]})
        case '/api/credentials/duplicates':
          checks++
          return json({checked:3,unavailable:1,groups:checks === 1 ? [{provider:'jira',credential_ids:['jira','jira-2'],owner_ids:['tester','someone']}] : []})
        case '/api/mcp-servers': return json({items:servers})
        case '/api/credentials': return json({items:creds})
        case '/api/me/mcp-export-options': return json({servers,credentials:creds})
        case '/api/me/mcp-credentials': {
          const input=await body()
          inputs.push(input)
          const {provider,auth_type,credential_name}=input
          return json({credential:{provider,auth_type,credential_name,id:'saved-'+provider,status:'active'}})
        }
        case '/api/me/mcp-export': selected=await body();return json({server_count:2,filename:'synthetic.json',content:'{}'})
        default:return json({items:[]})
      }
    }
    const file=path.resolve(root,'.'+uri)
    if(!file.startsWith(root+path.sep)){res.writeHead(404);return res.end()}
    const ext=path.extname(file)
    res.setHeader('Content-Type',ext==='.js'?'text/javascript':ext==='.css'?'text/css':'text/html')
    try {res.end(await readFile(ext?file:path.join(root,'index.html')))}catch{res.writeHead(404);res.end()}
  })
  await new Promise(resolve=>server.listen(0,'127.0.0.1',resolve))
  let browser
  try{
    browser=await chromium.launch({channel:process.env.PLAYWRIGHT_CHANNEL||'chrome',headless:true})
    const page=await browser.newPage({acceptDownloads:true})
    page.setDefaultTimeout(8000)
    const errors=[]
    page.on('pageerror',err=>errors.push(err.message))
    const base='http://127.0.0.1:'+server.address().port
    await page.goto(base+'/login')
    await page.getByPlaceholder('请输入管理员账号').fill('tester')
    await page.getByPlaceholder('请输入管理员密码').fill('synthetic')
    const button=name=>page.getByRole('button',{name,exact:typeof name==='string'})
    await button('立即登录').click()
    await button('退出登录').waitFor()
    await page.goto(base+'/mcp-servers')
    await button('导出 MCP').click()
    const dialog=page.getByRole('dialog',{name:'导出我的 MCP 配置'})
    const jira=dialog.locator('fieldset').filter({hasText:'jira · HTTP'})
    await jira.getByRole('checkbox').check()
    assert.equal(await jira.locator('option[value=remote]').count(),0)
    await jira.getByLabel('我的访问凭证').selectOption('new')
    assert.equal(await jira.getByLabel('认证类型').inputValue(),'pat')
    assert.equal(await jira.getByLabel('认证类型').isDisabled(),true)
    assert.equal(await jira.getByLabel('认证前缀').count(),0)
    await jira.locator('input[type=password]').fill('Bearer synthetic')
    await button('下载配置').click()
    await dialog.locator('[role=alert],.error').first().waitFor()
    assert.equal(inputs.length,0)
    await jira.locator('input[type=password]').fill('synthetic-jira')
    const remote=dialog.locator('fieldset').filter({hasText:'remote · HTTP'})
    await remote.getByRole('checkbox').check()
    await remote.getByLabel('我的访问凭证').selectOption('new')
    await remote.getByLabel('认证类型').selectOption('token')
    assert.equal(await remote.getByLabel('认证前缀').inputValue(),'Token')
    await remote.getByLabel('访问 Key').fill('synthetic-other')
    await Promise.all([page.waitForEvent('download'),button('下载配置').click()])
    assert.deepEqual(inputs.map(c=>[c.provider,c.auth_type,c.metadata]),[['jira','pat',{}],['remote','token',{header_name:'Authorization',header_prefix:'Token'}]])
    assert.equal(selected.servers[0].credential_id,'saved-jira')
    await button(/身份凭证保管库/).click()
    assert.equal(checks, 0)
    await button('检测重复凭证').click()
    const report = page.getByRole('region',{name:'凭证重复检测结果'})
    await report.getByText('2 人共用 · 2 条凭证').waitFor()
    assert.match(await report.innerText(),/tester、second-user/)
    assert.match(await report.innerText(),/1 条凭证无法比对/)
    assert.equal(await page.getByText('重复 · 第 1 组').count(),2)
    await button('重新检测').click()
    await report.getByText(/0 组多人共用/).waitFor()
    assert.equal(await page.getByText('重复 · 第 1 组').count(),0)
    await button('收起结果').click()
    assert.equal(await report.count(),0)
    await page.getByRole('row').filter({hasText:'jira existing'}).getByRole('button',{name:'编辑'}).click()
    assert.equal(await page.getByLabel('认证方式',{exact:true}).isDisabled(),true)
    await page.getByLabel('服务提供方').selectOption('custom')
    assert.equal(await page.getByLabel('认证方式',{exact:true}).isEnabled(),true)
    await page.getByLabel('认证方式',{exact:true}).selectOption('basic')
    await page.getByLabel('服务提供方').selectOption('jira')
    assert.equal(await page.getByLabel('认证方式',{exact:true}).inputValue(),'pat')
    assert.deepEqual(errors,[])
    console.log('Jira PAT, invalid prefix, personal export, other providers, vault editing and duplicate detection passed')
  }finally{
    await browser?.close()
    await new Promise(resolve=>server.close(resolve))
  }
})().catch(e=>{console.error(e);process.exit(1)})
