import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { apiDelete, apiGet, apiPost, browserHeaders } from '../api/client'
import { IconPackage, IconRefresh } from '../components/Icons'
import { EntityName } from '../components/EntityName'
import { FileContent, previewLabel } from './DeliveryPage'
import { usePerm } from '../stores/permissions'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { formatDateTime } from '../lib/time'

type Artifact = {
  id: string
  job_id: string
  name: string
  type: string
  size_bytes: number
  sha256: string
  created_at: string
  workstation_id?: string
  delivery?: boolean
  unavailable?: boolean
  expires_at?: string
}

type JobItem = {
  id: string
  prompt: string
  employee_id?: string
}

function formatBytes(bytes: number) {
  if (bytes === 0) return '0 B'
  const k = 1024
  const sizes = ['B', 'KB', 'MB', 'GB']
  const i = Math.floor(Math.log(bytes) / Math.log(k))
  return `${parseFloat((bytes / Math.pow(k, i)).toFixed(2))} ${sizes[i]}`
}

function ArtifactPreview({ artifact, onClose }: { artifact: Artifact; onClose: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null)

  useLayoutEffect(() => {
    const el = dialog.current!
    el.showModal()
    return () => el.close()
  }, [])

  return (
    <dialog ref={dialog} className="modal-card artifact-preview" aria-labelledby="artifact-title" onCancel={onClose}>
      <div className="modal-header">
        <h3 id="artifact-title" title={artifact.name}>{artifact.name}</h3>
        <button type="button" className="btn-ghost" onClick={onClose}>关闭预览</button>
      </div>
      <div className="modal-body">
        <FileContent id={artifact.id} name={artifact.name} type={artifact.type} />
      </div>
    </dialog>
  )
}

export function ArtifactsPage() {
  const [items, setItems] = useState<Artifact[]>([])
  const [jobMap, setJobMap] = useState<Record<string, JobItem>>({})
  const { can } = usePerm()
  const canManage = can('job.write')
  const [onlyOutputs, setOnlyOutputs] = useState(false)
  const [days, setDays] = useState(7)
  const [selected, setSelected] = useState<string[]>([])
  const [removing, setRemoving] = useState<Artifact[]>([])
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const outputs = items.filter(a => a.delivery && !a.unavailable)
  const visible = onlyOutputs ? items.filter(a => a.delivery) : items
  const [err, setErr] = useState('')
  const [loading, setLoading] = useState(false)
  const [preview, setPreview] = useState<Artifact | null>(null)

  const reload = () => {
    setLoading(true)
    setSelected([])
    setErr('')
    setMessage('')
    Promise.all([
      apiGet<{ items: Artifact[] }>('/artifacts').catch((e: Error) => {
        setErr(e.message)
        return { items: [] as Artifact[] }
      }),
      apiGet<{ items: JobItem[] }>('/jobs').catch(() => ({ items: [] as JobItem[] })),
    ])
      .then(([artData, jobsData]) => {
        setItems(artData.items ?? [])
        setJobMap(Object.fromEntries((jobsData.items ?? []).map((j) => [j.id, j])))
      })
      .finally(() => setLoading(false))
  }

  useEffect(() => {
    reload()
  }, [])

  const openLink = async (a: Artifact) => {
    setErr('')
    setMessage('')
    // 在点击时打开标签页，避免等待分享接口后被浏览器拦截。
    const tab = window.open('about:blank', '_blank')
    if (!tab) {
      setErr('浏览器已拦截新标签页，请允许弹出窗口后重试')
      return
    }
    tab.opener = null
    try {
      const data = await apiPost<{ url: string; expires_at: string }>(`/artifacts/${a.id}/share?days=${days}`)
      if (tab.closed) return
      tab.location.replace(data.url)
      setMessage(`${a.name} 的链接已打开，${formatDateTime(data.expires_at)} 到期`)
    } catch (e) {
      tab.close()
      setErr((e as Error).message)
    }
  }

  const removeFiles = async () => {
    setBusy(true)
    const results = await Promise.allSettled(removing.map(a => apiDelete(`/artifacts/${a.id}`)))
    setBusy(false)
    setRemoving([])
    reload()
    const failed = results.filter(r => r.status === 'rejected')
    if (failed.length) setErr(`${failed.length} 个文件删除失败，请检查操作权限或文件状态`)
    else setMessage(`已删除 ${results.length} 个交付文件，原链接已失效`)
  }

  const download = (id: string, name: string) => {
    void fetch(`/api/artifacts/${id}/download`, {
      headers: browserHeaders(),
    })
      .then(async (res) => {
        if (!res.ok) throw new Error(`下载失败 (状态码: ${res.status})`)
        const blob = await res.blob()
        const url = URL.createObjectURL(blob)
        const a = document.createElement('a')
        a.href = url
        a.download = name
        a.click()
        URL.revokeObjectURL(url)
      })
      .catch((e: Error) => setErr(e.message))
  }

  return (
    <section>
      <header className="page-header">
        <div>
          <h1>任务制品产物中心 (Artifacts)</h1>
          <p>交付文件独立保存，不随系统备份。归档制品仍参与备份。</p>
        </div>
        <button type="button" className="btn-ghost" onClick={() => reload()} disabled={loading}>
          <IconRefresh size={15} />
          <span>刷新制品</span>
        </button>
      </header>

      <div className="panel">
        <div className="panel-header">
          <div>
            <h2>产物制品清单</h2>
            <p>当前列表共 {items.length} 项 · 有效交付文件 {outputs.length} 份 · 占用 {formatBytes(outputs.reduce((total, a) => total + a.size_bytes, 0))}</p>
          </div>
          <div className="delivery-actions">
            <label><input type="checkbox" checked={onlyOutputs} onChange={e => setOnlyOutputs(e.target.checked)} /> 只看交付文件</label>
            {canManage && <>
              <label>链接有效期 <select value={days} onChange={e => setDays(Number(e.target.value))}>
                {[1, 7, 30, 90].map(d => <option key={d} value={d}>{d} 天</option>)}
              </select></label>
              <button className="btn-ghost remove-output" disabled={!selected.length} onClick={() => setRemoving(outputs.filter(a => selected.includes(a.id)))}>批量删除 ({selected.length})</button>
            </>}
          </div>
        </div>

        {canManage && <p className="delivery-meta">持有链接的人可免登录查看该文件。链接最晚在文件到期时失效。</p>}
        {err && <div className="error" role="alert">{err}</div>}
        {message && <p role="status">{message}</p>}
        <div className="table-wrapper">
          <table className="table">
            <thead>
              <tr>
                <th>产物文件名</th>
                <th>关联任务需求</th>
                <th>SHA-256 内容校验哈希</th>
                <th>文件大小</th>
                <th>归档时间</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              {visible.map((a) => (
                <tr key={a.id}>
                  <td>
                    {canManage && a.delivery && !a.unavailable && <input type="checkbox" aria-label={'选择 ' + a.name} checked={selected.includes(a.id)} onChange={e => setSelected(e.target.checked ? [...selected, a.id] : selected.filter(id => id !== a.id))} />}
                    <EntityName
                      sub={a.delivery ? (a.unavailable ? '交付文件 · 已失效' : a.expires_at ? '交付 · ' + formatDateTime(a.expires_at) + ' 到期' : '交付 · 永久保存') : '归档制品'}
                      name={a.name}
                      id={a.id}
                      icon={<IconPackage size={16} style={{ color: 'var(--brand-600)' }} />}
                    />
                  </td>
                  <td style={{ maxWidth: '240px' }}>
                    <EntityName
                      sub={[jobMap[a.job_id]?.employee_id, a.workstation_id].filter(Boolean).join(' · ')}
                      name={jobMap[a.job_id]?.prompt || `任务 #${a.job_id.slice(0, 8)}`}
                      id={a.job_id}
                      to={`/jobs/${a.job_id}`}
                    />
                  </td>
                  <td>
                    <span className="mono" title={a.sha256}>
                      {a.sha256 ? `${a.sha256.slice(0, 16)}…` : '—'}
                    </span>
                  </td>
                  <td>{formatBytes(a.size_bytes)}</td>
                  <td style={{ fontSize: '0.82rem', color: 'var(--text-muted)' }}>
                    {a.created_at ? formatDateTime(a.created_at) : '—'}
                  </td>
                  <td>
                    {a.unavailable ? '文件已失效' : <div className="delivery-actions">
                      {previewLabel(a.name, a.type) && <button type="button" className="btn-ghost btn-sm" onClick={() => setPreview(a)}>
                        {previewLabel(a.name, a.type)}
                      </button>}
                      <button type="button" className="btn-ghost btn-sm" onClick={() => download(a.id, a.name)}>下载制品文件</button>
                      {canManage && a.delivery && <>
                        <button type="button" className="btn-ghost btn-sm" onClick={() => void openLink(a)}>打开链接</button>
                        <button className="btn-ghost btn-sm remove-output" onClick={() => setRemoving([a])}>删除</button>
                      </>}
                    </div>}
                  </td>
                </tr>
              ))}
              {visible.length === 0 ? (
                <tr>
                  <td colSpan={6} className="empty-tip">暂无匹配的制品</td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      </div>

      <ConfirmDialog open={!!removing.length} title="删除交付文件" targetLabel={removing.length === 1 ? removing[0].name : `已选 ${removing.length} 个文件`}
        description="服务器文件将被永久删除，所有分享链接立即失效。任务记录和工作站原文件保留。"
        confirmText="永久删除" busy={busy} onCancel={() => !busy && setRemoving([])} onConfirm={() => void removeFiles()} />
      {preview && <ArtifactPreview artifact={preview} onClose={() => setPreview(null)} />}
    </section>
  )
}
