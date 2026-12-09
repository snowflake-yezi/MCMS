import { composeBody, createDraftSubmission } from '../lib/mailDraft'
import { useEffect, useRef, useState, type FormEvent } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { Paperclip, Send, X } from 'lucide-react'
import { api, ApiError } from '../api/client'
import { useSendCapabilities } from '../api/queries'
import type { MailboxItem, SendAttachmentInput, SendMailPayload, SentMessage } from '../api/types'
import { cn } from '../lib/cn'
import { formatBytes } from '../lib/format'
import { MailHtmlPreview } from './MailHtmlPreview'
import { Badge } from './ui/Badge'
import { Button } from './ui/Button'
import { Drawer } from './ui/Drawer'
import { useToast } from './ui/Toast'

export interface ComposeDraft extends Partial<Omit<SendMailPayload, 'attachments'>> {
  modeLabel?: string
}

interface ComposeProps {
  open: boolean
  onClose: () => void
  mailboxes: MailboxItem[]
  defaultMailbox?: string
  initialDraft?: ComposeDraft
  isAdmin: boolean
  username: string
  onSent?: (message: SentMessage) => void
}

const field = 'w-full rounded-lg border border-zinc-200 bg-white px-3 py-2 text-sm outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/15 dark:border-white/[0.08] dark:bg-[#101219] dark:text-zinc-100'
const labels = { to: '收件人', cc: '抄送 Cc', bcc: '密送 Bcc' }
const addressFields = ['to', 'cc', 'bcc'] as const
type AddressField = typeof addressFields[number]
const splitAddresses = (value: string) => value.split(/[\s,;]+/).filter(Boolean)
const validAddress = (address: string) => /^[^\s@,;<>]+@[^\s@,;<>]+\.[^\s@,;<>]+$/.test(address)
interface AddressValue { chips: string[]; pending: string }
const allAddresses = ({ chips, pending }: AddressValue) => [...new Set([...chips, ...splitAddresses(pending)])]

function AddressInput({ name, value, onChange }: {
  name: AddressField; value: AddressValue; onChange: (next: AddressValue) => void
}) {
  const invalid = value.chips.some(address => !validAddress(address))
  function commit(pending: string) {
    onChange({ chips: allAddresses({ ...value, pending }), pending: '' })
  }
  return <>
    <div className={cn(field, 'flex flex-wrap items-center gap-1.5 px-2 py-1.5 focus-within:border-indigo-500', invalid && 'ring-1 ring-rose-500')}>
      {value.chips.map(address => <span key={address} className={cn('inline-flex max-w-full items-center gap-1 rounded-md bg-indigo-500/10 px-2 py-1 text-xs text-indigo-700 dark:text-indigo-300', !validAddress(address) && 'bg-rose-500/10 text-rose-700 dark:text-rose-300')}>
        <span className="truncate">{address}</span>
        <button type="button" aria-label={`移除 ${address}`} onClick={() => onChange({ ...value, chips: value.chips.filter(a => a !== address) })}><X size={12} /></button>
      </span>)}
      <input id={`compose-${name}`} value={value.pending} aria-invalid={invalid} placeholder="输入邮箱地址后按回车" className="min-w-28 flex-1 bg-transparent px-1 py-1 text-xs placeholder:text-zinc-400 outline-none dark:placeholder:text-zinc-500"
        onChange={e => onChange({ ...value, pending: e.target.value })}
        onBlur={() => { if (value.pending.trim()) commit(value.pending) }}
        onPaste={e => {
          const pasted = e.clipboardData.getData('text')
          if (!/[\s,;]/.test(pasted)) return
          e.preventDefault()
          const { selectionStart, selectionEnd } = e.currentTarget
          commit(value.pending.slice(0, selectionStart ?? 0) + pasted + value.pending.slice(selectionEnd ?? value.pending.length))
        }}
        onKeyDown={e => {
          if (e.nativeEvent.isComposing || e.ctrlKey || e.metaKey) return
          if (['Enter', ',', ';', ' '].includes(e.key)) { e.preventDefault(); commit(value.pending) }
          if (e.key === 'Backspace' && !value.pending) onChange({ ...value, chips: value.chips.slice(0, -1) })
        }} />
    </div>
    {invalid && <p className="text-xs text-rose-600 dark:text-rose-400">请移除格式有误的地址并重新输入。</p>}
  </>
}

function encodeAttachment(file: File): Promise<SendAttachmentInput> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onerror = () => reject(new Error(`无法读取附件「${file.name}」`))
    reader.onload = () => resolve({ name: file.name, type: file.type || 'application/octet-stream', contentBase64: String(reader.result).split(',')[1] })
    reader.readAsDataURL(file)
  })
}

export function ComposeDrawer(props: ComposeProps) {
  return props.open ? <ComposeForm {...props} /> : null
}

function ComposeForm({ open, initialDraft: draft = {}, defaultMailbox, mailboxes, isAdmin, username, onClose, onSent }: ComposeProps) {
  const cache = useQueryClient()
  const toast = useToast()
  const navigate = useNavigate()
  const capabilities = useSendCapabilities(username, open)
  const [mailboxId, setMailboxId] = useState(draft.fromMailbox || defaultMailbox || '')
  const [alias, setAlias] = useState(draft.fromAddress || '')
  const mailbox = mailboxId ? mailboxes.find(box => box.id === mailboxId) : mailboxes[0]
  const aliases = mailbox?.aliases?.filter(a => a.enabled) ?? []
  const fromAddress = alias || mailbox?.address || ''
  const aliasAllowed = fromAddress === mailbox?.address || aliases.some(a => a.address === fromAddress)
  const route = capabilities.data?.routes[fromAddress.split('@')[1]?.toLowerCase()]
  const [fromName, setFromName] = useState(draft.fromName || '')
  const [addresses, setAddresses] = useState({
    to: { chips: draft.to ?? [], pending: '' }, cc: { chips: draft.cc ?? [], pending: '' }, bcc: { chips: draft.bcc ?? [], pending: '' },
  })
  const [visible, setVisible] = useState({ cc: !!draft.cc?.length, bcc: !!draft.bcc?.length })
  const [subject, setSubject] = useState(draft.subject || '')
  const [text, setText] = useState(draft.text || '')
  const [html, setHtml] = useState(draft.html || '')
  const [htmlMode, setHtmlMode] = useState(!!draft.html)
  const [preview, setPreview] = useState(false)
  const [files, setFiles] = useState<File[]>([])
  const [busy, setBusy] = useState(false)
  const [submission] = useState(createDraftSubmission)
  const [warning, setWarning] = useState<{ status: string; id?: string; mailbox: string }>()
  const sending = useRef(false)
  const [error, setError] = useState('')
  const form = useRef<HTMLFormElement>(null)
  const canSubmit = !!(mailbox && aliasAllowed && route?.available)

  useEffect(() => {
    function shortcut(e: KeyboardEvent) {
      if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && !e.isComposing) {
        e.preventDefault()
        form.current?.requestSubmit()
      }
    }
    window.addEventListener('keydown', shortcut)
    return () => window.removeEventListener('keydown', shortcut)
  }, [])

  function addFiles(incoming: FileList) {
    if (sending.current) return
    const next = [...files, ...Array.from(incoming)]
    if (next.length > 5 || next.reduce((total, f) => total + f.size, 0) > 10 * 1024 * 1024) {
      toast.error('附件超出限制', '最多可添加 5 个文件，总大小不超过 10 MiB。')
      return
    }
    setFiles(next)
  }

  async function send(event: FormEvent) {
    event.preventDefault()
    if (warning || sending.current || !canSubmit || !mailbox) return
    const to = allAddresses(addresses.to), cc = allAddresses(addresses.cc), bcc = allAddresses(addresses.bcc)
    setAddresses({ to: { chips: to, pending: '' }, cc: { chips: cc, pending: '' }, bcc: { chips: bcc, pending: '' } })
    if (!to.length && !cc.length && !bcc.length) { setError('请至少填写一个收件人。'); return }
    if (![...to, ...cc, ...bcc].every(validAddress)) { setError('请检查收件地址格式。'); return }
    sending.current = true
    setBusy(true)
    setError('')
    const content = JSON.stringify([to, cc, bcc, subject, composeBody(htmlMode, text, html)])
    const clientKey = submission.keyFor(content)
    let submitted = false
    try {
      const payload: SendMailPayload = { clientKey, retryOf: draft.retryOf, fromMailbox: mailbox.id, fromAddress, fromName, to, cc, bcc, subject, ...composeBody(htmlMode, text, html),
        inReplyTo: draft.inReplyTo, references: draft.references,
        attachments: await Promise.all(files.map(encodeAttachment)) }
      submitted = true
      const res = await api<{ message: SentMessage }>('/api/v1/messages/send', 'POST', payload)
      void cache.invalidateQueries({ queryKey: ['overview', username] })
      void cache.invalidateQueries({ queryKey: ['ops', username, 'audit-logs'] })
      if (res.message.status !== 'sent') {
        setWarning({ status: res.message.status, id: res.message.id, mailbox: mailbox.id })
        return
      }
      toast.success('邮件已发送', '可在「已发送」查看投递记录。')
      onSent?.(res.message)
      onClose()
    } catch (err) {
      const reason = err instanceof Error ? err.message : '发送失败，请稍后重试。'
      if (submitted && (!(err instanceof ApiError) || err.status >= 500)) {
        const receipt = err instanceof ApiError ? err.data?.message : undefined
        setWarning({ status: receipt?.status || 'unknown', id: receipt?.id, mailbox: mailbox.id })
      } else {
        if (err instanceof ApiError && err.status === 400) submission.validationFailed(content)
        setError(reason)
      }
    } finally {
      void cache.invalidateQueries({ queryKey: ['sent-detail', username] })
      void cache.invalidateQueries({ queryKey: ['sent', username] })
      sending.current = false
      setBusy(false)
    }
  }

  return <Drawer open={open} width="lg" onClose={() => { if (!sending.current) onClose() }} title={draft.modeLabel || '写新邮件'} footer={<>
    <span className="mr-auto text-xs text-zinc-500">Ctrl / ⌘ + Enter 发送</span>
    <Button variant="outline" size="sm" disabled={busy} onClick={onClose}>取消</Button>
    <Button size="sm" type="submit" form="mail-compose" loading={busy} disabled={!canSubmit || !!warning}><Send size={14} />发送</Button>
  </>}>
    <form id="mail-compose" ref={form} onSubmit={send}>
      {warning && <div role="alert" className="mb-4 rounded-lg bg-amber-500/10 p-3 text-sm text-amber-800 dark:text-amber-300">
        <p>投递回执状态：{warning.status}。请先核实已发送记录，以免重复投递。</p>
        {warning.id && <p>回执编号：{warning.id}</p>}
        <Button type="button" variant="outline" size="xs" onClick={() => {
          const params = new URLSearchParams({ folder: 'sent', mailbox: warning.mailbox })
          if (warning.id) params.set('message', warning.id)
          onClose(); navigate(`/mail?${params}`)
        }}>查看已发送</Button>
        <Button type="button" variant="ghost" size="xs" onClick={() => { onClose(); navigate('/mail?compose=1') }}>开始新草稿</Button>
      </div>}
      <fieldset disabled={busy || !!warning} className="space-y-4 text-xs font-medium text-zinc-700 dark:text-zinc-300">
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <label className="space-y-1.5"><span>发件邮箱</span>
            <select className={field} value={mailbox?.id ?? ''} onChange={e => { setMailboxId(e.target.value); setAlias('') }}>
              {!mailbox && <option value="">请选择授权邮箱</option>}
              {mailboxes.map(box => <option key={box.id} value={box.id}>{box.address}</option>)}
            </select></label>
          <label className="space-y-1.5"><span>发件人显示名</span><input className={field} value={fromName} onChange={e => setFromName(e.target.value)} placeholder="选填" /></label>
        </div>
        {(aliases.length > 0 || (mailbox && !aliasAllowed)) && <label className="block space-y-1.5"><span>发件身份（主邮箱或已启用别名）</span>
          <select className={field} value={fromAddress} onChange={e => setAlias(e.target.value)}>
            {!aliasAllowed && <option disabled value={alias}>{alias}（不可用）</option>}
            <option value={mailbox?.address}>{mailbox?.address}</option>
            {aliases.map(a => <option key={a.address}>{a.address}</option>)}
          </select></label>}
        {capabilities.isError ? <div role="alert">读取发信配置失败。<Button variant="ghost" size="xs" onClick={() => void capabilities.refetch()}>重试</Button></div>
          : capabilities.data && !route?.available ? <div className="space-y-2 rounded-lg border border-amber-500/25 bg-amber-500/10 p-3 text-amber-800 dark:text-amber-300">
            <p>{route?.reason || '当前发件域名没有可用路由。'}</p>
            {isAdmin && <Button size="xs" variant="outline" onClick={() => { onClose(); navigate('/relays') }}>前往配置发信中继</Button>}
          </div> : route && mailbox && <Badge dot variant="success">将通过「{route.relayName}」发信</Badge>}
        <div className="space-y-3 border-y border-zinc-200 py-4 dark:border-white/[0.08]">
          {addressFields.map(name => (name === 'to' || visible[name]) && <div className="space-y-1.5" key={name}>
            <div className="flex items-center justify-between"><label htmlFor={`compose-${name}`}>{labels[name]}</label>
              {name === 'to' && <div className="flex gap-1">{(['cc', 'bcc'] as const).map(k => <Button key={k} variant="ghost" size="xs" aria-expanded={visible[k]} disabled={!!(addresses[k].chips.length || addresses[k].pending)} onClick={() => setVisible({ ...visible, [k]: !visible[k] })}>{labels[k]}</Button>)}</div>}
            </div>
            <AddressInput name={name} value={addresses[name]} onChange={value => setAddresses(prev => ({ ...prev, [name]: value }))} />
          </div>)}
        </div>
        <label className="block space-y-1.5"><span>主题</span><input className={field} value={subject} onChange={e => setSubject(e.target.value)} placeholder="邮件主题" /></label>
        <div className="space-y-2"><div className="flex items-center justify-between"><span>正文</span>
          <div className="flex rounded-lg bg-zinc-100 p-0.5 dark:bg-white/[0.03]">{[false, true].map(mode => <Button key={String(mode)} size="xs" variant={htmlMode === mode ? 'outline' : 'ghost'} aria-pressed={htmlMode === mode} onClick={() => {
            if (mode === htmlMode) return
            if (mode) {
              setHtml(text.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replace(/\n/g, '<br>'))
              setText('')
            } else {
              const template = document.createElement('template')
              template.innerHTML = html
              template.content.querySelectorAll('script,style,head').forEach(node => node.remove())
              template.content.querySelectorAll('br,p,div,li,tr').forEach(node => node.after('\n'))
              setText(template.content.textContent || '')
              setHtml('')
            }
            setHtmlMode(mode)
          }}>{mode ? 'HTML 代码' : '纯文本'}</Button>)}</div></div>
          <textarea aria-label={htmlMode ? 'HTML 代码' : '纯文本正文'} className={cn(field, 'min-h-44 resize-y leading-relaxed', htmlMode && 'font-mono')} value={htmlMode ? html : text} onChange={e => (htmlMode ? setHtml : setText)(e.target.value)} />
          {htmlMode && <label className="flex items-center gap-2"><input type="checkbox" checked={preview} onChange={e => setPreview(e.target.checked)} />实时预览</label>}
          {htmlMode && preview && <div className="overflow-hidden rounded-xl border border-zinc-200/85 dark:border-white/[0.08]"><MailHtmlPreview html={html} compact /></div>}
        </div>
        <label className="flex cursor-pointer flex-wrap items-center gap-2 rounded-xl border border-dashed border-zinc-300 px-4 py-3 focus-within:ring-2 focus-within:ring-indigo-500 dark:border-white/[0.15]" onDragOver={e => e.preventDefault()} onDrop={e => { e.preventDefault(); addFiles(e.dataTransfer.files) }}>
          <Paperclip size={15} />选择或拖入附件<span className="ml-auto text-zinc-500">最多 5 个，共 10 MiB</span>
          <input type="file" multiple className="sr-only" onChange={e => { if (e.target.files) addFiles(e.target.files); e.target.value = '' }} />
        </label>
        {files.length > 0 && <div className="flex flex-wrap gap-2">{files.map((f, i) => <Badge key={`${f.name}-${i}`} className="max-w-full"><span className="truncate">{f.name}</span>{formatBytes(f.size)}<button type="button" aria-label={`移除 ${f.name}`} onClick={() => setFiles(files.filter((_, j) => j !== i))}><X size={12} /></button></Badge>)}</div>}
      </fieldset>
    </form>
    {error && <div role="alert" className="mt-4 rounded-lg border border-rose-500/25 bg-rose-500/10 p-3 text-xs text-rose-700 dark:text-rose-300">{error}</div>}
  </Drawer>
}
