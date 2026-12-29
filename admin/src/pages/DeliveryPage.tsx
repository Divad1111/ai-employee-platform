import { useEffect, useState } from 'react'
import { useParams } from 'react-router-dom'
import { MarkdownView } from '../components/MarkdownView'
import { browserHeaders } from '../api/client'

const media: Record<string, string> = {
  png: 'image/png', jpg: 'image/jpeg', jpeg: 'image/jpeg', gif: 'image/gif', webp: 'image/webp', pdf: 'application/pdf',
}

function mediaType(name: string) {
  return media[name.split('.').pop()?.toLowerCase() || ''] || ''
}

export function previewLabel(name: string, type = '') {
  if (mediaType(name)) return '在线预览'
  if (/\.(md|markdown|txt|log)$/i.test(name) || ['md', 'markdown', 'txt', 'log', 'result', 'report'].includes(type.toLowerCase())) return '查看 Markdown'
  return ''
}

type FileView = { name: string; url: string; mime: string; text?: string; large: boolean }

export function FileContent({ id, name, type, token }: { id: string; name?: string; type?: string; token?: string }) {
  const [file, setFile] = useState<FileView>()
  const [error, setError] = useState('')
  const shared = token !== undefined
  useEffect(() => {
    const controller = new AbortController()
    let url = ''
    const load = async () => {
      const path = shared ? `/api/deliveries/${id}` : `/api/artifacts/${id}/download`
      const res = await fetch(path, {
        headers: shared ? { 'X-AIE-Share': token } : browserHeaders(),
        signal: controller.signal,
        credentials: shared ? 'omit' : 'same-origin',
        redirect: 'error',
      })
      if (!res.ok) throw new Error(shared && res.status === 404 ? '文件或链接已失效，请联系发送人。' : `读取失败 (状态码: ${res.status})`)
      const filename = name || decodeURIComponent(res.headers.get('X-File-Name') || '下载文件')
      const mime = mediaType(filename)
      const blob = await res.blob()
      const large = !mime && blob.size > 2 * 1024 * 1024
      const text = !large && !mime && previewLabel(filename, type) ? await blob.text() : undefined
      if (controller.signal.aborted) return
      url = URL.createObjectURL(blob.slice(0, blob.size, mime || 'application/octet-stream'))
      setFile({ name: filename, url, mime, text, large })
    }
    void load().catch((e: Error) => { if (!controller.signal.aborted) setError(e.message) })
    return () => {
      controller.abort()
      if (url) URL.revokeObjectURL(url)
    }
  }, [id, name, type, token, shared])

  if (error) return <div className="error" role="alert">{error}</div>
  if (!file) return <div className="empty-tip" role="status">正在加载预览…</div>
  return <>
    {(shared || file.text === undefined) && <div className="delivery-heading">
      {shared && <h2>{file.name}</h2>}
      <a className="btn-primary" href={file.url} download={file.name}>下载原文件</a>
    </div>}
    {file.mime === 'application/pdf' ? <iframe title={file.name} src={file.url} className="delivery-pdf" />
      : file.mime ? <img src={file.url} alt={file.name} className="delivery-image" />
      : file.text === undefined ? <div className="empty-tip">{file.large ? '文件较大，请下载查看' : '此格式请下载查看'}</div>
      : file.text.trim() ? <MarkdownView text={file.text} />
      : <div className="empty-tip">文件内容为空</div>}
  </>
}

export function DeliveryPage() {
  const { id = '' } = useParams()
  const token = window.location.hash.slice(1)
  return <main className="delivery-page">
    <h1>任务交付文件</h1>
    <section className="panel">
      <FileContent key={id + token} id={id} token={token} />
    </section>
  </main>
}
