import { composeBody, createDraftSubmission } from '../lib/mailDraft'
import { useEffect, useRef, useState, type FormEvent } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useBlocker, useNavigate } from 'react-router-dom'
import { Paperclip, Send, X } from 'lucide-react'
import { api, ApiError } from '../api/client'
import { useSendCapabilities } from '../api/queries'
import type { MailboxItem, SavedDraft, SendAttachmentInput, SendMailPayload, SentMessage } from '../api/types'
import { cn } from '../lib/cn'
import { formatBytes } from '../lib/format'
import { MailHtmlPreview } from './MailHtmlPreview'
import { Badge } from './ui/Badge'
import { Button } from './ui/Button'
import { Drawer } from './ui/Drawer'
import { MailboxPicker } from './ui/MailboxPicker'
import { useToast } from './ui/Toast'

export interface ComposeDraft extends Partial<Omit<SendMailPayload, 'attachments'>> {
  id?: string
  revision?: number
  htmlMode?: boolean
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
  sessionKey: string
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
const mailboxChanged = (err: unknown) => err instanceof ApiError && err.status === 409 && err.data?.code === 'mailbox_changed'
const draftQuotaFull = (err: unknown) => err instanceof ApiError && err.status === 409 &&
  (err.code === 'draft_limit' || err.code === 'draft_quota_exceeded' || (!err.code && /50.*草稿|草稿.*50/.test(err.message)))
const composeError = (err: unknown) => err instanceof ApiError && err.status === 413
  ? '正文或附件过大，超过 16 MiB 限制' : err instanceof Error ? err.message : '请求失败，请稍后重试。'
const senderNotice = '发件邮箱身份已变更。请核实并重新选择发件邮箱，再保存或发送。'

function AddressInput({ name, value, onChange, scope, mailbox, mailboxUid }: {
  scope: string; mailbox?: string; mailboxUid?: string
  name: AddressField; value: AddressValue; onChange: (next: AddressValue) => void
}) {
  const [focused, setFocused] = useState(false)
  const [recent, setRecent] = useState<{ key: string; items: string[] }>()
  const list = mailbox && mailboxUid ? `compose-${name}-recent` : undefined
  const q = value.pending.trim()
  const queryKey = JSON.stringify([scope, mailbox, mailboxUid, q])
  useEffect(() => {
    setRecent(undefined)
    if (!mailbox || !mailboxUid || !focused) return
    const controller = new AbortController()
    const timer = window.setTimeout(() => {
      const params = new URLSearchParams({ mailbox, mailboxUid, q })
      void api<{ items: string[] }>(`/api/v1/send/recipients?${params}`, 'GET', undefined, controller.signal)
        .then(({ items }) => { if (!controller.signal.aborted) setRecent({ key: queryKey, items }) })
        .catch(() => { if (!controller.signal.aborted) setRecent(undefined) })
    }, 180)
    return () => { window.clearTimeout(timer); controller.abort() }
  }, [queryKey, mailbox, mailboxUid, focused, q])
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
        list={list} autoComplete="off" onFocus={() => setFocused(true)}
        onBlur={() => { setFocused(false); setRecent(undefined); if (value.pending.trim()) commit(value.pending) }}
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
    {list && <datalist id={list}>{focused && recent?.key === queryKey && recent.items.map(address =>
      !value.chips.includes(address) && <option key={address} value={address} />)}</datalist>}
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
  return props.open ? <OpenCompose {...props} /> : null
}
function OpenCompose(props: ComposeProps) {
  const [loaded, setLoaded] = useState(props.initialDraft)
  return <ComposeForm {...props} key={`${loaded?.id}:${loaded?.revision}`} initialDraft={loaded}
    onReload={d => setLoaded({...d, fromMailbox:d.mailboxId})} />
}

function ComposeForm({ open, initialDraft: draft = {}, defaultMailbox, mailboxes, isAdmin, username, sessionKey: openingKey, onClose, onSent, onReload }: ComposeProps & { onReload: (draft: SavedDraft) => void }) {
  const [sessionKey] = useState(openingKey)
  const cache = useQueryClient()
  const toast = useToast()
  const navigate = useNavigate()
  const capabilities = useSendCapabilities(username, open)
  const [mailboxId, setMailboxId] = useState(draft.fromMailbox || defaultMailbox || mailboxes[0]?.id || '')
  const firstMailbox = mailboxes[0]?.id
  useEffect(() => {
    if (!mailboxId && firstMailbox) setMailboxId(firstMailbox)
  }, [mailboxId, firstMailbox])
  const [alias, setAlias] = useState(draft.fromAddress || '')
  const [hydrated, setHydrated] = useState<MailboxItem>()
  const [pinnedUid, setPinnedUid] = useState(draft.mailboxUid)
  const [rejectedUid, setRejectedUid] = useState<string>()
  const mailbox = mailboxes.find(box => box.id === mailboxId) ?? (hydrated?.address === mailboxId ? hydrated : undefined)
  // Hydrate once, including off-page senders. Only a picker choice can replace the pin.
  const mailboxUid = pinnedUid ?? mailbox?.mailboxUid
  useEffect(() => {
    if (!pinnedUid && mailboxUid) setPinnedUid(mailboxUid)
  }, [pinnedUid, mailboxUid])
  const senderConflict = !!mailboxUid && rejectedUid === mailboxUid
  const aliases = mailbox?.aliases?.filter(a => a.enabled) ?? []
  const fromAddress = alias || mailbox?.address || mailboxId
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
  const [htmlMode, setHtmlMode] = useState(draft.htmlMode ?? !!draft.html)
  const [preview, setPreview] = useState(false)
  const [files, setFiles] = useState<File[]>([])
  const [busy, setBusy] = useState(false)
  const [submission] = useState(() => createDraftSubmission(draft.clientKey))
  const [warning, setWarning] = useState<{ status: string; id?: string; mailbox: string }>()
  const sending = useRef(false)
  const [error, setError] = useState('')
  const form = useRef<HTMLFormElement>(null)
  const canSubmit = !!(mailbox && aliasAllowed && route?.available && !senderConflict)

  const draftId = useRef(draft.id)
  const closing = useRef(false)
  const [retryOf, setRetryOf] = useState(draft.retryOf)
  const needsStoredKey = useRef(!!draft.id && !draft.clientKey)
  const revision = useRef(draft.revision ?? 0)
  const [createIdentity] = useState(() => createDraftSubmission())
  const everAmbiguousCreate = useRef(false)
  const [deleted, setDeleted] = useState(false)
  const pendingWrites = useRef(0)
  const firstCreate = useRef('')
  const paused = useRef(false)
  const [revisionConflict, setRevisionConflict] = useState(false)
  const [sendConflict, setSendConflict] = useState(false)
  const saveQueue = useRef(Promise.resolve())
  const deleting = useRef(false)
  const [saveStatus, setSaveStatus] = useState('')
  const [failedClose, setFailedClose] = useState<{ destination?: string; quotaSnapshot?: string }>()
  const abandoned = useRef(false)
  const snapshot = JSON.stringify({ mailboxId, mailboxUid, fromAddress, fromName, subject, text, html, htmlMode,
    to: allAddresses(addresses.to), cc: allAddresses(addresses.cc), bcc: allAddresses(addresses.bcc),
    inReplyTo: draft.inReplyTo, references: draft.references, retryOf, clientKey: submission.currentKey() })
  const savedSnapshot = useRef(draft.id ? snapshot : '')
  const hasContent = !!(subject || text || html || fromName || alias || htmlMode || addressFields.some(name => allAddresses(addresses[name]).length))

  // Serialize writes so overlapping debounces share a single backing row.
  function invalidateDrafts() {
    for (const key of ['drafts', 'draft-count']) void cache.invalidateQueries({queryKey:[key, username]})
  }
  function pause() {
    paused.current = true
    setRevisionConflict(true)
  }
  function save(target = snapshot, forSend = false, forceCreate = false) {
    pendingWrites.current++
    const task = saveQueue.current.then(async () => {
      if (paused.current) throw new Error('请先处理草稿版本冲突')
      const storeKey = forSend && needsStoredKey.current
      if (deleting.current || abandoned.current || (!storeKey && savedSnapshot.current === target)) return
      if (!forceCreate && !hasContent && !draftId.current && !everAmbiguousCreate.current) return
      if (senderConflict) throw new Error(senderNotice)
      if (!mailbox) throw new Error('请选择发件邮箱')
      setSaveStatus('正在保存草稿…')
      if (!draftId.current) {
        // A lost POST can be replayed after further edits. Reconcile those edits with a PUT.
        firstCreate.current ||= target
        let saved: SavedDraft
        try {
          saved = await api<SavedDraft>('/api/v1/drafts', 'POST', {...JSON.parse(firstCreate.current), createKey: createIdentity.currentKey()}, undefined, sessionKey)
        } catch (err) {
          if (err instanceof ApiError && err.status >= 400 && err.status < 500) {
            // Retry corrected fields, but this rejection cannot rule out an earlier commit.
            firstCreate.current = ''
          } else {
            everAmbiguousCreate.current = true
          }
          throw err
        }
        draftId.current = saved.id
        // A replay can return another tab's edits. We only authored revision 1.
        revision.current = 1
        if (saved.revision !== 1) { pause(); throw new Error('草稿已在其他窗口更新') }
        // A replay may return the original row even after a 4xx and a corrected POST.
        if (!everAmbiguousCreate.current) savedSnapshot.current = firstCreate.current
      }
      if (storeKey || savedSnapshot.current !== target) {
        try {
          const saved = await api<SavedDraft>(`/api/v1/drafts/${draftId.current}`, 'PUT', {...JSON.parse(target), revision:revision.current}, undefined, sessionKey)
          revision.current = saved.revision
        } catch (err) {
          if (err instanceof ApiError && err.status === 404) {
            paused.current = true
            setDeleted(true)
          } else if (err instanceof ApiError && err.status === 409 && !mailboxChanged(err)) pause()
          throw err
        }
        needsStoredKey.current = false
        savedSnapshot.current = target
      }
      setFailedClose(undefined)
      setSaveStatus('草稿已保存')
      invalidateDrafts()
    }).finally(() => { pendingWrites.current-- })
    saveQueue.current = task.catch((err: Error) => {
      if (mailboxChanged(err)) setRejectedUid(mailboxUid)
      setSaveStatus(`草稿未保存：${composeError(err)}`)
    })
    return task
  }
  useEffect(() => {
    if (senderConflict || failedClose?.quotaSnapshot === snapshot) return
    const timer = window.setTimeout(() => { if (!busy && !paused.current) void save().catch(() => {}) }, 1500)
    return () => window.clearTimeout(timer)
  }, [snapshot, busy, !!mailbox, senderConflict, failedClose?.quotaSnapshot])

  const unsaved = () => !abandoned.current && (pendingWrites.current > 0 ||
    ((hasContent || !!draftId.current || everAmbiguousCreate.current) && snapshot !== savedSnapshot.current))
  const blocker = useBlocker(unsaved)
  useEffect(() => {
    function beforeUnload(event: BeforeUnloadEvent) {
      if (unsaved()) { event.preventDefault(); event.returnValue = '' }
    }
    window.addEventListener('beforeunload', beforeUnload)
    return () => window.removeEventListener('beforeunload', beforeUnload)
  })
  useEffect(() => {
    if (blocker.state !== 'blocked') return
    let current = true
    void save().then(() => {
      if (current && !deleting.current) { blocker.proceed(); onClose() }
    }, err => {
      if (!current || deleting.current) return
      if (draftQuotaFull(err)) setFailedClose({ quotaSnapshot: snapshot })
      else blocker.reset()
      toast.error('保存草稿失败', composeError(err))
    })
    return () => { current = false }
  }, [blocker])

  async function saveAsNew() {
    setBusy(true)
    draftId.current = undefined
    revision.current = 0
    firstCreate.current = ''
    savedSnapshot.current = ''
    createIdentity.rotate()
    everAmbiguousCreate.current = false
    paused.current = false
    setDeleted(false)
    setSendConflict(false)
    setRetryOf(undefined)
    const clientKey = submission.rotate()
    try { await save(JSON.stringify({...JSON.parse(snapshot), retryOf: undefined, clientKey}), false, true) }
    catch (err) { toast.error('保存草稿失败', composeError(err)) }
    finally { setBusy(false) }
  }
  function finishClose(destination?: string) {
    if (blocker.state === 'blocked') blocker.proceed()
    else if (destination) void navigate(destination)
    onClose()
  }
  async function closeDraft(destination?: string) {
    if (sending.current || deleting.current || closing.current) return
    closing.current = true
    setBusy(true)
    try { await save(); finishClose(destination) }
    catch (err) {
      closing.current = false
      setBusy(false)
      setFailedClose({ destination, quotaSnapshot: draftQuotaFull(err) ? snapshot : undefined })
      toast.error('保存草稿失败', composeError(err))
    }
  }
  async function removeDraft() {
    deleting.current = true
    await saveQueue.current
    const path = draftId.current ? `/api/v1/drafts/${draftId.current}?revision=${revision.current}`
      : everAmbiguousCreate.current ? `/api/v1/drafts?createKey=${encodeURIComponent(createIdentity.currentKey())}` : null
    if (path) {
      try { await api(path, 'DELETE', undefined, undefined, sessionKey) }
      catch (err) { if (!(err instanceof ApiError && err.status === 404)) throw err }
    }
    invalidateDrafts()
  }
  async function discard() {
    if (busy || sending.current || deleting.current) return
    setBusy(true)
    try { await removeDraft(); if (blocker.state === 'blocked') blocker.proceed(); onClose() }
    catch (err) {
      if (blocker.state === 'blocked') blocker.reset()
      if (err instanceof ApiError && err.status === 409 && err.data?.code !== 'session_changed') pause()
      deleting.current = false
      setBusy(false)
      toast.error('丢弃草稿失败', String(err))
    }
  }
  async function reloadDraft() {
    setBusy(true)
    try { onReload(await api<SavedDraft>(`/api/v1/drafts/${draftId.current}`)) }
    catch (err) { toast.error('读取草稿失败', String(err)) }
    finally { setBusy(false) }
  }
  async function useNewKey() {
    setBusy(true)
    try {
      const clientKey = submission.rotate()
      setRetryOf(undefined)
      await save(JSON.stringify({...JSON.parse(snapshot), retryOf: undefined, clientKey}))
      setSendConflict(false); setError('')
    } catch (err) { toast.error('保存草稿失败', composeError(err)) }
    finally { setBusy(false) }
  }

  useEffect(() => {
    function shortcut(e: KeyboardEvent) {
      if (!e.defaultPrevented && (e.ctrlKey || e.metaKey) && e.key === 'Enter' && !e.isComposing) {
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
    if (busy || sendConflict || deleted || revisionConflict || warning || closing.current || deleting.current || sending.current || !canSubmit || !mailbox) return
    const to = allAddresses(addresses.to), cc = allAddresses(addresses.cc), bcc = allAddresses(addresses.bcc)
    setAddresses({ to: { chips: to, pending: '' }, cc: { chips: cc, pending: '' }, bcc: { chips: bcc, pending: '' } })
    if (!to.length && !cc.length && !bcc.length) { setError('请至少填写一个收件人。'); return }
    if (![...to, ...cc, ...bcc].every(validAddress)) { setError('请检查收件地址格式。'); return }
    if (!subject.trim() && !(htmlMode ? html : text).trim()) { setError('请填写主题或正文。'); return }
    sending.current = true
    setBusy(true)
    setError('')
    const content = JSON.stringify([to, cc, bcc, subject, composeBody(htmlMode, text, html)])
    const clientKey = submission.keyFor(content)
    let submitted = false
    try {
      const payload: SendMailPayload = { clientKey, retryOf, fromMailbox: mailbox.id, mailboxUid, fromAddress, fromName, to, cc, bcc, subject, ...composeBody(htmlMode, text, html),
        inReplyTo: draft.inReplyTo, references: draft.references,
        attachments: await Promise.all(files.map(encodeAttachment)) }
      try {
        await save(JSON.stringify({...JSON.parse(snapshot), clientKey}), true)
      } catch (err) {
        if (draftId.current || !draftQuotaFull(err)) throw err
        toast.info('已达 50 封草稿上限，无法自动保存，将直接发送。')
      }
      if (draftId.current) {
        payload.draftId = draftId.current
        payload.draftRevision = revision.current
      }
      submitted = true
      const res = await api<{ message: SentMessage }>('/api/v1/messages/send', 'POST', payload, undefined, sessionKey)
      void cache.invalidateQueries({ queryKey: ['overview', username] })
      void cache.invalidateQueries({ queryKey: ['ops', username, 'audit-logs'] })
      if (res.message.status !== 'sent') {
        setWarning({ status: res.message.status, id: res.message.id, mailbox: mailbox.id })
        return
      }
      try { await removeDraft() } catch (err) { toast.error('邮件已发送，草稿清理失败', String(err)) }
      toast.success('邮件已发送', '可在「已发送」查看投递记录。')
      onSent?.(res.message)
      onClose()
    } catch (err) {
      const reason = composeError(err)
      if (mailboxChanged(err)) {
        setRejectedUid(mailboxUid)
      } else if (submitted && err instanceof ApiError && err.status === 409) {
        if (err.code === 'draft_conflict') {
          pause()
          return
        }
        setSendConflict(true)
        setError('较早版本已提交或回执已变更。请先核实已发送记录，当前草稿已保留。')
      } else if (submitted && (!(err instanceof ApiError) || err.status >= 500)) {
        const receipt = err instanceof ApiError ? err.data?.message : undefined
        setWarning({ status: receipt?.status || 'unknown', id: receipt?.id, mailbox: mailbox.id })
      } else {
        if (err instanceof ApiError && err.status === 400) submission.validationFailed(content)
        setError(reason)
      }
    } finally {
      void cache.invalidateQueries({ queryKey: ['sent-detail', username] })
      void cache.invalidateQueries({ queryKey: ['sent', username] })
      void cache.invalidateQueries({ queryKey: ['related', username, mailbox.id] })
      sending.current = false
      setBusy(false)
    }
  }

  return <Drawer open={open} width="lg" onClose={() => void closeDraft()} title={draft.modeLabel || '写新邮件'} footer={<>
    <span className="mr-auto text-xs text-zinc-500">{saveStatus || 'Ctrl / ⌘ + Enter 发送'}{files.length > 0 && ' · 附件不会保存到草稿'}</span>
    <Button variant="outline" size="sm" disabled={busy} onClick={() => void discard()}>{deleted ? '放弃草稿' : '丢弃草稿'}</Button>
    <Button variant="outline" size="sm" disabled={busy} onClick={() => void closeDraft()}>关闭</Button>
    <Button size="sm" type="submit" form="mail-compose" loading={busy} disabled={!canSubmit || !!warning || sendConflict || deleted || revisionConflict}><Send size={14} />发送</Button>
  </>}>
    <form id="mail-compose" ref={form} onSubmit={send}>
      {senderConflict && <div role="alert" className="mb-4 rounded-lg bg-amber-500/10 p-3 text-sm text-amber-800 dark:text-amber-300">{senderNotice}</div>}
      {deleted && <div role="alert">该草稿已在其他窗口删除，自动保存已暂停。<Button type="button" disabled={busy} onClick={() => void saveAsNew()}>保存为新草稿</Button></div>}
      {revisionConflict && <div role="alert">草稿已在其他窗口更新或删除，自动保存已暂停。可以继续编辑，或放弃本地修改。
        {draftId.current && <Button type="button" disabled={busy} onClick={() => void reloadDraft()}>重新载入最新草稿</Button>}
        <Button type="button" disabled={busy} onClick={onClose}>放弃本地修改</Button>
      </div>}
      {failedClose && !revisionConflict && <div role="alert" className="mb-4 rounded-lg bg-amber-500/10 p-3 text-sm text-amber-800 dark:text-amber-300">
        未能保存草稿。<Button type="button" variant="outline" size="sm" disabled={busy} onClick={() => {
          abandoned.current = true
          finishClose(failedClose.destination)
        }}>放弃未保存内容并关闭</Button>
        {blocker.state === 'blocked' && <Button type="button" variant="ghost" size="sm" disabled={busy} onClick={() => {
          blocker.reset()
          setFailedClose(undefined)
        }}>继续编辑</Button>}
      </div>}
      {sendConflict && <Button disabled={busy || revisionConflict} onClick={() => void useNewKey()}>作为新邮件重新发送</Button>}
      {warning && <div role="alert" className="mb-4 rounded-lg bg-amber-500/10 p-3 text-sm text-amber-800 dark:text-amber-300">
        <p>投递回执状态：{warning.status}。请先核实已发送记录，以免重复投递。</p>
        {warning.id && <p>回执编号：{warning.id}</p>}
        <Button type="button" variant="outline" size="xs" onClick={() => {
          const params = new URLSearchParams({ folder: 'sent', mailbox: warning.mailbox })
          if (warning.id) params.set('message', warning.id)
          void closeDraft(`/mail?${params}`)
        }}>查看已发送</Button>
        <Button type="button" variant="ghost" size="xs" onClick={() => { void closeDraft('/mail?compose=1') }}>开始新草稿</Button>
      </div>}
      <fieldset disabled={busy || !!warning || blocker.state === 'blocked'} className="space-y-4 text-xs font-medium text-zinc-700 dark:text-zinc-300">
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div className="min-w-0 space-y-1.5"><span>发件邮箱</span>
            <MailboxPicker username={username} label="发件邮箱" placeholder="请选择授权邮箱" value={mailboxId}
              knownMailbox={mailbox} onHydrate={setHydrated}
              onChange={(address, box) => {
                setMailboxId(address); setPinnedUid(box?.mailboxUid); setHydrated(box); setAlias('')
                setRejectedUid(undefined); setSaveStatus('')
              }} />
          </div>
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
            {isAdmin && <Button size="xs" variant="outline" onClick={() => { void closeDraft('/relays') }}>前往配置发信中继</Button>}
          </div> : route && mailbox && <Badge dot variant="success">将通过「{route.relayName}」发信</Badge>}
        <div className="space-y-3 border-y border-zinc-200 py-4 dark:border-white/[0.08]">
          {addressFields.map(name => (name === 'to' || visible[name]) && <div className="space-y-1.5" key={name}>
            <div className="flex items-center justify-between"><label htmlFor={`compose-${name}`}>{labels[name]}</label>
              {name === 'to' && <div className="flex gap-1">{(['cc', 'bcc'] as const).map(k => <Button key={k} variant="ghost" size="xs" aria-expanded={visible[k]} disabled={!!(addresses[k].chips.length || addresses[k].pending)} onClick={() => setVisible({ ...visible, [k]: !visible[k] })}>{labels[k]}</Button>)}</div>}
            </div>
            <AddressInput name={name} scope={username} mailbox={name === 'bcc' ? undefined : mailbox?.id}
              mailboxUid={!senderConflict && mailbox?.mailboxUid === mailboxUid ? mailboxUid : undefined}
              value={addresses[name]} onChange={value => setAddresses(prev => ({ ...prev, [name]: value }))} />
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
          {htmlMode && preview && <div className="overflow-hidden rounded-xl border border-zinc-200/85 dark:border-white/[0.08]"><MailHtmlPreview sanitized={false} html={html} compact /></div>}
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
