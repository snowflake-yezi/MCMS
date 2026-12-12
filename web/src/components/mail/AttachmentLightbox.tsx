import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { ChevronLeft, ChevronRight, Download, Eye, X } from 'lucide-react'
import type { AttachmentItem } from '../../api/types'
import { formatBytes } from '../../lib/format'
import { Skeleton } from '../ui/EmptyState'

function isRaster(file: AttachmentItem) {
  const mime = file.type?.split(';')[0].trim().toLowerCase()
  if (/\.(svgz?|html?|xhtml|pdf|zip)$/i.test(file.name)) return false
  if (!mime || mime === 'application/octet-stream') return /\.(png|jpe?g|gif|webp)$/i.test(file.name)
  return /^image\/(png|jpeg|gif|webp)$/.test(mime)
}

export function AttachmentList({ files, base, query }: { files: AttachmentItem[]; base: string; query: string }) {
  const [active, setActive] = useState<string>()
  const opener = useRef<HTMLButtonElement | null>(null)
  const images = files.filter(isRaster)
  const index = images.findIndex(file => file.id === active)
  const path = (file: AttachmentItem) => `${base}/attachments/${encodeURIComponent(file.id)}`
  return <div className="grid gap-2.5 sm:grid-cols-2">
    {files.map(file => <div key={file.id} className="flex min-w-0 items-center gap-3 rounded-xl border border-zinc-200/80 bg-zinc-50/70 px-3 py-2.5 text-xs dark:border-white/[0.07] dark:bg-white/[0.02]">
      <div className="min-w-0 flex-1">
        <p className="truncate font-semibold" title={file.name}>{file.name || '未命名附件'}</p>
        <p className="font-mono text-[11px] text-zinc-500">{formatBytes(file.size)}</p>
      </div>
      {isRaster(file) && <button type="button" className="inline-flex shrink-0 cursor-pointer items-center gap-1 text-indigo-600 hover:underline dark:text-indigo-400"
        onClick={e => { opener.current = e.currentTarget; setActive(file.id) }}><Eye size={14} />预览</button>}
      <a className="inline-flex shrink-0 items-center gap-1 hover:underline" href={path(file) + query} download><Download size={14} />下载</a>
    </div>)}
    {index >= 0 && <AttachmentLightbox file={images[index]} base={path(images[index])} query={query} index={index} count={images.length}
      move={step => setActive(images[(index + step + images.length) % images.length].id)}
      close={() => { setActive(undefined); opener.current?.focus() }} />}
  </div>
}

export function AttachmentLightbox({ file, base, query, index, count, move, close }: {
  file: AttachmentItem; base: string; query: string; index: number; count: number
  move: (step: number) => void; close: () => void
}) {
  const dialog = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const el = dialog.current!
    el.querySelector('button')?.focus()
  }, [])
  useEffect(() => {
    function keyboard(event: KeyboardEvent) {
      if (event.defaultPrevented || Array.from(document.querySelectorAll('[aria-modal="true"], dialog[open]')).at(-1) !== dialog.current) return
      if (event.key === 'Escape') close()
      else if (event.key === 'ArrowLeft') move(-1)
      else if (event.key === 'ArrowRight') move(1)
      else if (event.key === 'Tab') {
        const controls = Array.from(dialog.current!.querySelectorAll<HTMLElement>('button, a[href]'))
        const current = controls.indexOf(document.activeElement as HTMLElement)
        controls[(current + (event.shiftKey ? -1 : 1) + controls.length) % controls.length].focus()
      } else return
      event.preventDefault()
      event.stopImmediatePropagation()
    }
    window.addEventListener('keydown', keyboard, true)
    return () => window.removeEventListener('keydown', keyboard, true)
  }, [close, move])
  return createPortal(<div ref={dialog} role="dialog" aria-modal="true" aria-label="附件预览"
    className="fixed inset-0 z-[70] flex flex-col bg-zinc-950/95 p-3 text-sm text-white sm:p-5">
    <div className="flex items-center gap-3 pb-3">
      <div className="min-w-0 flex-1"><p className="truncate" title={file.name}>{file.name || '未命名附件'}</p>
        <p className="text-xs text-zinc-300">{formatBytes(file.size)} · {index + 1} / {count}</p></div>
      <button type="button" className="cursor-pointer p-2" onClick={close} aria-label="关闭预览"><X size={20} /></button>
    </div>
    <RasterPreview key={base + query} src={`${base}/preview${query}`} download={base + query} name={file.name} />
    {count > 1 && <div className="flex justify-center gap-6 pt-2">
      <button type="button" className="cursor-pointer p-2" aria-label="上一张" onClick={() => move(-1)}><ChevronLeft /></button>
      <button type="button" className="cursor-pointer p-2" aria-label="下一张" onClick={() => move(1)}><ChevronRight /></button>
    </div>}
  </div>, document.body)
}

function RasterPreview({ src, download, name }: { src: string; download: string; name: string }) {
  const [url, setUrl] = useState('')
  const [error, setError] = useState('')
  const [zoom, setZoom] = useState(false)
  useEffect(() => {
    const controller = new AbortController()
    let objectUrl: string | undefined
    async function load() {
      // Let a synchronous unmount (including StrictMode replay) cancel before fetching.
      await Promise.resolve()
      if (controller.signal.aborted) return
      const response = await fetch(src, { signal: controller.signal, credentials: 'same-origin', cache: 'no-store' })
      if (!response.ok) throw new Error(response.status === 413 ? '附件过大，请直接下载查看' : response.status === 415 ? '不支持预览此附件' : '附件预览失败')
      const blob = await response.blob()
      if (!controller.signal.aborted) {
        objectUrl = URL.createObjectURL(blob)
        setUrl(objectUrl)
      }
    }
    void load().catch(err => { if (!controller.signal.aborted) setError(err.message || '附件预览失败') })
    return () => {
      controller.abort()
      if (objectUrl) URL.revokeObjectURL(objectUrl)
    }
  }, [src])
  if (error) return <div className="m-auto space-y-3 text-center"><p role="alert">{error}</p>
    <a className="inline-flex items-center gap-1 underline" href={download} download><Download size={15} />直接下载原文件</a></div>
  if (!url) return <div className="m-auto" role="status" aria-label="正在加载预览"><Skeleton className="h-48 w-64" /></div>
  return <>
    <div className="flex min-h-0 flex-1 overflow-auto">
      <img src={url} alt={name || '附件图片'} onError={() => setError('图片无法解码')}
        className={zoom ? 'm-auto max-w-none shrink-0' : 'm-auto max-h-full max-w-full object-contain'} />
    </div>
    <button type="button" onClick={() => setZoom(!zoom)} className="mt-2 cursor-pointer self-center rounded-lg bg-white/10 px-4 py-2">{zoom ? '适应窗口' : '100%'}</button>
  </>
}
