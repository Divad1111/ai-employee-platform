import { useEffect, useState, type ReactNode } from 'react'
import { beginFeishuOAuth, getCollectorProfile, saveCollectorProfile, testCollectorNotification, type CollectorProfile } from '../../api/collector'
import { CollectorListField } from './CollectorListField'
import './collector.css'

const scopeGroups = [
  ['云文档读取', 'docx:document:readonly'], ['云文档编辑', 'docx:document'],
  ['云空间读取', 'drive:drive:readonly'], ['内容搜索', 'search:docs:read'],
  ['知识库读取', 'wiki:wiki:readonly'], ['电子表格读取', 'sheets:spreadsheet:readonly'], ['多维表格读取', 'bitable:app:readonly'],
  ['日历读取', 'calendar:calendar:readonly'], ['任务读取', 'task:task:readonly'], ['消息读取', 'im:message:readonly'],
  ['知识库读写', 'wiki:wiki'], ['电子表格读写', 'sheets:spreadsheet'], ['多维表格读写', 'bitable:app'],
  ['日历读写', 'calendar:calendar'], ['任务读写', 'task:task'], ['消息发送', 'im:message'],
  ['以本人身份发送消息', 'im:message.send_as_user'], ['通讯录查询', 'contact:user.id:readonly'], ['自动续期', 'offline_access'],
]
const listedScopes = scopeGroups.map(([, scope]) => scope)
const editableFields = ['display_name', 'aliases', 'timezone', 'jira_url', 'jira_account', 'jira_auth',
  'meego_user_key', 'meego_url', 'meego_plugin_id', 'feishu_app_id', 'scopes', 'notify_enabled', 'notify_chat_id'] as const

export function CollectorIdentity({ onSaved }: { onSaved?: () => void }) {
  const [profile, setProfile] = useState<CollectorProfile | null>(null)
  const [secrets, setSecrets] = useState<Record<string, string>>({})
  const [expires, setExpires] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [message, setMessage] = useState('')
  const [testing, setTesting] = useState(false)
  const [testError, setTestError] = useState('')
  const [testMessage, setTestMessage] = useState('')
  const [advanced, setAdvanced] = useState(false)
  useEffect(() => {
    getCollectorProfile().then(setProfile).catch(e => setError(e.message))
    const state = new URLSearchParams(window.location.search).get('feishu')
    if (state === 'authorized') setMessage('飞书个人身份已连接。后续检索与操作将默认使用这份用户授权。')
    if (state === 'cancelled') setMessage('本次授权已取消，可以重新发起。')
  }, [])
  function update<K extends keyof CollectorProfile>(key: K, value: CollectorProfile[K]) {
    setTestError(''); setTestMessage('')
    setProfile(p => p ? { ...p, [key]: value } : p)
  }
  const scopes = new Set((profile?.scopes || '').split(/\s+/).filter(Boolean))
  const selectedCount = listedScopes.filter(scope => scopes.has(scope)).length
  function selectScopes(values: string[], checked: boolean) {
    const next = new Set(scopes)
    for (const scope of values) {
      if (checked) next.add(scope)
      else next.delete(scope)
    }
    update('scopes', [...next].join(' '))
  }
  async function persist(clear: string[] = []) {
    if (!profile) return
    const body: Record<string, unknown> = {}
    for (const key of editableFields) body[key] = profile[key]
    body.feishu_app_id = ''
    body.credentials = secrets
    body.clear_credentials = clear
    if (secrets.access_token && expires) body.expires_at = new Date(expires).toISOString()
    const saved = await saveCollectorProfile(body)
    setProfile(saved); setSecrets({}); setExpires('')
    onSaved?.()
    return saved
  }
  async function act(action: 'save' | 'authorize' | 'disconnect' | 'remove_webhook') {
    setBusy(true); setError(''); setMessage(''); setTestError(''); setTestMessage('')
    try {
      await persist(action === 'disconnect' ? ['feishu'] : action === 'remove_webhook' ? ['bot_webhook'] : [])
      if (action === 'authorize') {
        const result = await beginFeishuOAuth()
        window.location.assign(result.authorize_url)
      } else setMessage(action === 'remove_webhook' ? '已移除已保存的群机器人 Webhook，后续通知将使用通知群 Chat ID。' : action === 'disconnect' ? '已移除平台保存的飞书用户凭证。如需撤销上游授权，请在飞书授权管理中取消。' : '个人接入设置已保存。')
    } catch (e) { setError(e instanceof Error ? e.message : String(e)) }
    finally { setBusy(false) }
  }
  async function sendTestNotification() {
    if (busy || !profile) return
    setBusy(true); setTesting(true); setTestError(''); setTestMessage('')
    try {
      await persist()
      const result = await testCollectorNotification()
      setTestMessage(`测试通知已发送（${result.channel === 'webhook' ? '群机器人 Webhook' : '通知群 Chat ID'}），请到对应飞书群查看。`)
    } catch (e) { setTestError(e instanceof Error ? e.message : String(e)) }
    finally { setTesting(false); setBusy(false) }
  }
  const secretInput = (key: string, label: string, configured?: boolean, hint?: ReactNode) => (
    <label className="col-field">{label}
      <input type="password" autoComplete="new-password" disabled={busy} value={secrets[key] || ''}
        aria-describedby={hint ? `collector-${key}-help` : undefined}
        placeholder={configured ? '已配置，留空保留' : '尚未配置'}
        onChange={e => { setTestError(''); setTestMessage(''); setSecrets(s => ({ ...s, [key]: e.target.value })) }} />
      {hint && <small id={`collector-${key}-help`}>{hint}</small>}
    </label>
  )
  return (
    <section className="collector-identity panel" aria-labelledby="collector-identity-title">
      <div className="panel-header">
        <div><h2 id="collector-identity-title">我的工作账号</h2><p>个人飞书授权用于检索、预览和通知。公共采集使用独立授权。</p></div>
        <span className={`col-status ${profile?.authorized && !profile.needs_reauthorization ? 'good' : 'warn'}`}>
          {profile?.authorized && !profile.needs_reauthorization ? '飞书用户已连接' : '待授权'}
        </span>
      </div>
      <div className="col-form-body">
        {error && <div className="col-alert error" role="alert">{error}</div>}
        {message && <div className="col-alert good" role="status">{message}</div>}
        {!profile ? <p>正在读取个人配置…</p> : <>
          <div className="col-identity-banner">
            <div className="col-avatar">{(profile.feishu_name || profile.display_name || '我').slice(0, 1)}</div>
            <div><strong>{profile.feishu_name || '尚未连接飞书个人账号'}</strong>
              <p>{profile.feishu_open_id || '完成授权后，文档、日历和任务默认使用用户身份访问。'}</p>
              {profile.expires_at && <small>访问凭证到期：{new Date(profile.expires_at).toLocaleString()} · {profile.has_refresh_token ? '已配置自动续期' : '到期后需重新授权'}</small>}
            </div>
          </div>
          {profile.capabilities && <div className="col-capabilities">
            <p className="col-muted">以下为飞书返回的授权范围；具体文档、群组和日历仍以飞书资源权限为准。</p>
            <div className="col-scope-grid">{profile.capabilities.map(cap => <div key={cap.name}><strong>{cap.name}</strong> <span className={`col-status ${cap.status === 'granted' ? 'good' : 'warn'}`}>{{ granted: '范围已授权', not_granted: '未返回所需范围', disconnected: '待连接', unknown: '范围待验证' }[cap.status] || cap.status}</span></div>)}</div>
          </div>}
          <div className="col-grid-2">
            <label className="col-field">姓名<input value={profile.display_name || ''} onChange={e => update('display_name', e.target.value)} placeholder="表格里的姓名" /></label>
            <CollectorListField label="别名" value={profile.aliases || []} onChange={values => update('aliases', values)} placeholder="英文名、表格使用的其他名字" />
            <label className="col-field">时区<input value={profile.timezone || 'Asia/Shanghai'} onChange={e => update('timezone', e.target.value)} /></label>
            <div className="col-field">统一飞书应用<strong>{profile.platform_app_available ? profile.platform_app_id : '尚未配置或未启用'}</strong><small>由管理员在“飞书应用协同”统一配置。每人只需授权自己的飞书账号，无需创建应用。</small></div>
            <label className="col-field">OAuth 回调地址<input readOnly value={profile.redirect_uri || ''} /><small>管理员需在上述应用的“安全设置 → 重定向 URL”登记此完整地址。错误 20029 表示该地址未匹配；WebSocket 连接不代替 OAuth 回调配置。</small></label>
          </div>
          <div className="col-divider" />
          {(profile.app_read_targets || 0) > 0 && <p className="col-alert good">已有 {profile.app_read_targets} 个资源获管理员授予 App 读取权限。未连接个人飞书时可读取这些资源；连接后优先使用个人授权。修改资源或筛选条件需重新获得授权，写入仍需单独授权。</p>}
          <div className="col-actions col-scope-header">
            <h3>需要使用的飞书能力</h3>
            <span className="col-muted" aria-live="polite">已选 {selectedCount} / {listedScopes.length}</span>
            <div className="col-actions">
              <button type="button" className="btn-ghost btn-sm" disabled={busy || selectedCount === listedScopes.length} onClick={() => selectScopes(listedScopes, true)}>全选</button>
              <button type="button" className="btn-ghost btn-sm" disabled={busy || selectedCount === 0} onClick={() => selectScopes(listedScopes, false)}>取消全选</button>
            </div>
          </div>
          <p className="col-muted">可勾选读取或编辑能力；平台应用须开通对应的用户身份权限，并由你在飞书授权页同意。新增写权限后需重新授权。外部 MCP 的读写范围在“外部 MCP 授权”中另行管理。</p>
          <div className="col-scope-grid">{scopeGroups.map(([label, scope]) => (
            <label key={scope} className="col-check col-scope-option">
              <input type="checkbox" disabled={busy} checked={scopes.has(scope)} onChange={e => selectScopes([scope], e.target.checked)} />
              <span className="col-scope-label">{label}<code>{scope}</code></span>
            </label>
          ))}</div>
          <div className="col-actions">
            <button type="button" className="btn-primary" disabled={busy || !profile.scopes || !profile.platform_app_available} onClick={() => void act('authorize')}>{busy ? '正在处理…' : profile.authorized ? '更新飞书授权' : '连接我的飞书账号'}</button>
            {profile.authorized && <button type="button" className="btn-ghost" disabled={busy} onClick={() => {
              if (window.confirm('移除平台保存的个人飞书授权？使用该身份的采集任务将等待重新授权。')) void act('disconnect')
            }}>断开个人授权</button>}
          </div>
          <details open={advanced} onToggle={e => setAdvanced(e.currentTarget.open)}>
            <summary>高级授权设置与手动导入凭证（正常连接后无需填写）</summary>
            <label className="col-field">权限 Scope（空格分隔）<textarea rows={3} disabled={busy} value={profile.scopes || ''} onChange={e => update('scopes', e.target.value)} /><small>全选和取消全选只影响上方列出的能力，保留手动添加的其他权限。</small></label>
            <p className="col-muted">点击“连接我的飞书账号”完成授权后，平台会自动保存 User Access Token、飞书返回的 Refresh Token 和到期时间。密钥不会回显明文，输入框留空不代表未连接；下方显示保存状态和到期时间。只有导入已有用户凭证时才需要手动填写。</p>
            <div className="col-grid-2">
              {secretInput('access_token', 'User Access Token', profile.authorized, <>
                代表你访问飞书资源的用户令牌。推荐通过上方账号连接自动获取，无需复制；手动接入时，由统一应用的 OAuth 授权码换取响应中的 access_token。请使用本人用户令牌，不能填应用 Token。
                {' '}<a href="https://open.feishu.cn/document/server-docs/api-call-guide/calling-process/get-access-token" target="_blank" rel="noreferrer">官方获取说明</a>
              </>)}
              {secretInput('refresh_token', 'Refresh Token', profile.has_refresh_token, <>
                用于更新到期的用户令牌。勾选“自动续期（offline_access）”，由管理员为统一应用开通此权限，再重新连接；飞书返回后平台会自动保存并在调用时续期。手动导入时需与 User Access Token 来自同一用户、同一应用的授权响应，并一起保存；没有有效刷新令牌时需重新授权。
                {' '}<a href="https://open.feishu.cn/document/uAjLw4CM/ukTMukTMukTM/authentication-management/access-token/refresh-user-access-token-v3" target="_blank" rel="noreferrer">官方续期说明</a>
              </>)}
              <label className="col-field">Access Token 到期时间
                {secrets.access_token
                  ? <input type="datetime-local" value={expires} onChange={e => setExpires(e.target.value)} aria-describedby="collector-expiry-help" />
                  : <input readOnly value={profile.expires_at ? new Date(profile.expires_at).toLocaleString() : '尚无已保存的到期时间'} aria-describedby="collector-expiry-help" />}
                <small id="collector-expiry-help">账号连接成功后，根据飞书响应的 expires_in 自动计算并显示；时间按当前浏览器时区展示。手动输入新 User Access Token 后，此处可编辑，请填写“取得令牌的时间 + expires_in 秒”，且必须尚未到期。</small>
              </label>
            </div>
          </details>
          <div className="col-divider" />
          <h3>我的 Jira 分发绑定</h3>
          <p className="col-muted">{profile.jira_route?.account ? `${profile.jira_route.site} / ${profile.jira_route.account}` : '我的账号尚未绑定'} · 有「个人工作采集」MCP 写权限的用户可在「Webhook接入」维护绑定。接收提醒还需开启下方通知并配置接收群。</p>
          <div className="col-divider" />
          <h3>飞书项目</h3>
          <p className="col-muted">飞书项目（Meego）用于采集项目工作项，与上面的飞书文档、日历用户授权分别配置。仅使用飞书文档等能力时，项目字段可留空。项目插件可由管理员统一创建、开通权限并安装到目标空间，再向获授权的接入人员提供配置，无需每人创建插件。</p>
          <div className="col-grid-2">
            <label className="col-field">飞书项目用户标识（User Key）
              <input value={profile.meego_user_key || ''} onChange={e => update('meego_user_key', e.target.value)} aria-describedby="collector-user-key-help" />
              <small id="collector-user-key-help">你在飞书项目中的人员标识，用于接口身份和“仅本人”工作项筛选。进入飞书项目，点击左下角头像，再双击弹窗中的头像复制 user_key；也可请管理员通过用户详情接口查询。填写本人的 User Key，并确保自己有目标空间权限；此值不是飞书 Open ID。 <a href="https://www.feishu.cn/content/60bl79n2" target="_blank" rel="noreferrer">官方获取说明</a></small>
            </label>
            <label className="col-field">飞书项目 Plugin ID
              <input value={profile.meego_plugin_id || ''} onChange={e => update('meego_plugin_id', e.target.value)} aria-describedby="collector-plugin-id-help" />
              <small id="collector-plugin-id-help">用于标识接入飞书项目的插件。由插件管理员进入 <a href="https://project.feishu.cn/openapp/home" target="_blank" rel="noreferrer">飞书项目开发者后台</a>，选择已创建的插件，复制 Plugin ID。它与“飞书应用协同”的 App ID 是不同的配置。</small>
            </label>
            {secretInput('meego_secret', '飞书项目 Plugin Secret（自动获取 Token）', profile.has_meego_secret, <>
              与 Plugin ID 配套的插件密钥，在同一插件的开发者后台获取，或向插件管理员申请。填入两者后，平台会在首次采集时自动获取 Plugin Token，并在后续调用时按有效期更新；无需再手填下方 Token。保存后不回显密钥。
              {' '}<a href="https://www.feishu.cn/content/852030409092" target="_blank" rel="noreferrer">官方插件凭证说明</a>
            </>)}
            {secretInput('meego_token', '飞书项目 Plugin Token（可选手动导入）', profile.has_meego_token, <>
              调用飞书项目接口的插件访问令牌。推荐使用上方 Plugin ID + Secret 自动获取；已有令牌时，可导入插件管理员调用 POST /open_api/authen/plugin_token 后返回的 data.token。手动导入的令牌优先使用，平台无法判断其有效期，失效后需手动更新；它不会在“连接我的飞书账号”后自动产生。
            </>)}
          </div>
          <div className="col-divider" />
          <h3>通知与事件接入</h3>
          <label className="col-check"><input type="checkbox" checked={profile.notify_enabled} onChange={e => update('notify_enabled', e.target.checked)} />允许采集规则和 Jira 直转发送提醒</label>
          <div className="col-grid-2">
            <label className="col-field">通知群 Chat ID
              <input disabled={busy} value={profile.notify_chat_id || ''} onChange={e => update('notify_chat_id', e.target.value)} placeholder="oc_…" aria-describedby="collector-notify-chat-help" />
              <small id="collector-notify-chat-help">打开飞书目标群 → 右上角菜单 → 群设置，复制以 <code>oc_</code> 开头的群 ID（客户端需 7.60 或以上版本）。也可在飞书 API 调试台的 chat_id 参数旁点击“选择群聊 → 复制群 ID”。填写群 ID，不是群名称或邀请链接。 <a href="https://open.feishu.cn/document/server-docs/group/chat/chat-id-description" target="_blank" rel="noreferrer">官方获取说明</a></small>
              <small>此通道使用本人的飞书授权，需同时开通并授权 <code>im:message</code> 和 <code>im:message.send_as_user</code>，通知应用机器人需在群内并允许发言。若无法申请用户身份发消息权限，可改用群机器人 Webhook。</small>
            </label>
            <div>
              {secretInput('bot_webhook', '或使用群机器人 Webhook', profile.has_bot_webhook, <>
                在飞书目标群的“群设置 → 群机器人”添加“自定义机器人”，复制 Webhook 地址。配置后优先使用 Webhook，可不填 Chat ID，也不依赖个人飞书消息授权；留空会保留已保存的 Webhook。
              </>)}
              {profile.has_bot_webhook && <button type="button" className="btn-ghost" disabled={busy} onClick={() => void act('remove_webhook')}>移除已保存的 Webhook</button>}
            </div>
            {secretInput('webhook_secret', '事件接入 HMAC 密钥（可选）', profile.has_webhook_secret, <>
              用于校验外部系统推送给采集器的事件是否来自可信发送方、内容是否被改动。由你或接入管理员使用密码管理器生成至少 32 字符的高强度随机密钥，并在此处和事件发送端配置相同的值。它不是飞书发放的 Token，也不是飞书 Encrypt Key；只用定时或手动扫描时可留空。保存后不回显，修改时需同步发送端。
            </>)}
          </div>
          <div className="col-actions"><button type="button" className="btn-ghost" disabled={busy} onClick={() => void sendTestNotification()}>{testing ? '正在发送测试通知…' : '发送测试通知'}</button></div>
          <p className="col-muted">点击测试会先保存当前接入设置，再发送一条“工作采集中心测试通知”。同时配置时优先发送到 Webhook 所在群；测试不受上方自动通知开关限制，也不会触发采集或重发历史提醒。</p>
          {testError && <div className="col-alert error" role="alert">{testError}</div>}
          {testMessage && <div className="col-alert good" role="status">{testMessage}</div>}
          <details>
            <summary>外部事件如何使用 HMAC 密钥</summary>
            <p className="col-muted">接入开发者向 <code>POST /api/collector/webhooks/用户ID/扫描目标ID</code> 发送事件。使用上方密钥对原始请求体字节计算 HMAC-SHA256，将十六进制结果放入 <code>X-Hub-Signature: sha256=签名值</code> 请求头；不要把密钥放进 URL 或请求体。目标需已启用，校验通过后平台安排该目标重新扫描。普通飞书账号授权和群机器人通知不需要配置这一项。</p>
          </details>
          <div className="col-actions"><button type="button" className="btn-primary" disabled={busy} onClick={() => void act('save')}>{busy ? '保存中…' : '保存接入设置'}</button></div>
        </>}
      </div>
    </section>
  )
}
