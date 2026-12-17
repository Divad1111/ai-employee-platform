import { useEffect, useState } from 'react'
import { getExternalMCPPolicy, setExternalMCPPolicy } from '../../api/mcp'
import { McpExportActions } from './McpExportActions'

export function McpUserAccess({ userId, isSelf, canManage }: {
  userId: string
  isSelf: boolean
  canManage: boolean
}) {
  const [canWrite, setCanWrite] = useState<boolean | null>(null)
  const [collectorWrite, setCollectorWrite] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [message, setMessage] = useState('')
  const [revision, setRevision] = useState(0)
  useEffect(() => {
    let active = true
    setCanWrite(null)
    setError('')
    setMessage('')
    getExternalMCPPolicy(userId).then(policy => {
      if (active) { setCanWrite(policy.can_write); setCollectorWrite(!!policy.collector_can_write) }
    }).catch(e => { if (active) setError(e instanceof Error ? e.message : String(e)) })
    return () => { active = false }
  }, [userId])

  async function toggleWrite(service = 'workflow-mcp') {
    if (canWrite === null || busy) return
    setBusy(true)
    setError('')
    try {
      const policy = await setExternalMCPPolicy(userId, service === 'workflow-mcp' ? !canWrite : !collectorWrite, service)
      setCanWrite(policy.can_write)
      setCollectorWrite(!!policy.collector_can_write)
      setRevision(value => value + 1)
      setMessage('外部 MCP 授权已更新；后续调用按当前策略校验。')
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally { setBusy(false) }
  }

  if (!isSelf && !canManage) return null
  return (
    <section className="panel" style={{ marginBottom: '1rem' }} aria-labelledby="external-mcp-title">
      <div className="panel-header">
        <div>
          <h2 id="external-mcp-title">外部 MCP 授权</h2>
          <p>导出内置及第三方 MCP。内置服务默认只读；拥有 mcp.grant 的人员可分别授予读写权限（不含删除），第三方服务使用本人的 Key。</p>
          <p>授予采集器写权限后，该用户也能管理全平台共享的 Webhook、轮换接入 Token 和调整 Jira 分发绑定。</p>
        </div>
      </div>
      <div style={{ padding: '0 1.1rem 1.1rem' }}>
        <p>工作流 MCP：{canWrite === null ? '加载中…' : canWrite ? '可创建读写凭证' : '只读'} · 工作采集器：{collectorWrite ? '可创建读写凭证' : '只读'}</p>
        {canManage && canWrite !== null && (
          <div style={{ display: 'flex', flexWrap: 'wrap', gap: '1rem' }}>
            <button type="button" className={canWrite ? 'btn-success' : 'btn-danger'} disabled={busy}
              onClick={() => void toggleWrite()}>
              {busy ? '保存中…' : canWrite ? '收回工作流写权限' : '授予工作流写权限'}
            </button>
            <button type="button" className={collectorWrite ? 'btn-success' : 'btn-danger'} disabled={busy}
              onClick={() => void toggleWrite('personal-work-collector')}>
              {collectorWrite ? '收回采集器写权限' : '授予采集器写权限'}
            </button>
          </div>
        )}
        {isSelf && <>
          <p className="form-hint">为每个客户端创建独立凭证，默认有效期 90 天，导出时可勾选长期凭证。配置下载后即可交给外部客户端，凭证明文仅在创建时返回。第三方服务的权限仍由对应服务管理。</p>
          <McpExportActions key={`${userId}-${revision}`} selfService disabled={busy}
            onMessage={setMessage} onError={setError} />
        </>}
        {error && <p className="error" role="alert">{error}</p>}
        {message && <p className="ok-msg" role="status">{message}</p>}
      </div>
    </section>
  )
}
