import { Modal } from '../components/ui/Modal'
import { AttachmentList } from '../components/mail/AttachmentLightbox'
import { RelatedMessagesPanel } from '../components/mail/RelatedMessagesPanel'
import { quotedDraft } from '../lib/quotedDraft'
import { localDayBound, replyAllFields } from '../lib/mailDraft'
import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import { useQuery, useQueryClient, type InfiniteData } from '@tanstack/react-query'
import { useLocation, useSearchParams } from 'react-router-dom'
import {
  Archive,
  ArrowLeft,
  ChevronLeft,
  ChevronRight,
  Code2,
  Globe,
  Inbox,
  Layers,
  Mail,
  MailOpen,
  Paperclip,
  RefreshCw,
  Reply, ReplyAll, FileEdit,
  Forward,
  Send,
  PencilLine,
  Search,
  ShieldAlert,
  Star,
  Trash2,
  X,
} from 'lucide-react'
import { api, ApiError } from '../api/client'
import { messagePath, sessionScope, useDrafts, useDraftCountQuery, useMailboxes, useMailboxSummary, useMailboxRail, useSentCount, useSentMessages } from '../api/queries'
import type { FolderId, MailboxItem, MailboxesResponse, MessageDetail, MessageItem, MessagesResponse, SavedDraft, User } from '../api/types'
import { ComposeDrawer, type ComposeDraft } from '../components/ComposeDrawer'
import { SentDetail, SentRow } from '../components/SentHistory'
import { MailHtmlPreview } from '../components/MailHtmlPreview'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { EmptyState, Skeleton } from '../components/ui/EmptyState'
import { useToast } from '../components/ui/Toast'
import { cn } from '../lib/cn'
import {
  avatarInitial,
  avatarStyle,
  formatFullDateTime,
  formatRelativeTime,
  parseSender,
} from '../lib/format'

const emptyFilters = { sender: '', domain: '', after: '', before: '' }
const PAGE_SIZE = 30
const RESYNC_RAIL_PAGES = 3

const folderDefs: { id: FolderId; label: string; icon: typeof Inbox }[] = [
  { id: 'inbox', label: '收件箱', icon: Inbox },
  { id: 'drafts', label: '草稿箱', icon: FileEdit },
  { id: 'sent', label: '已发送', icon: Send },
  { id: 'starred', label: '星标邮件', icon: Star },
  { id: 'archive', label: '归档', icon: Archive },
  { id: 'junk', label: '垃圾邮件', icon: ShieldAlert },
  { id: 'trash', label: '回收站', icon: Trash2 },
  { id: 'all', label: '所有邮件', icon: Layers },
]

function highlighted(text: string, query: string) {
  const words = query.trim().split(/\s+/).filter(Boolean).map(w => w.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'))
  if (!words.length) return text
  return text.split(new RegExp(`(${words.join('|')})`, 'ig')).map((part, i) => i % 2 ? <mark key={i} className="rounded bg-amber-200 text-zinc-900">{part}</mark> : part)
}

export function MailWorkspacePage({ user }: { user: User }) {
  const scope = sessionScope(user)
  const cache = useQueryClient()
  const toast = useToast()
  const [searchParams, setSearchParams] = useSearchParams()
  const location = useLocation()
  const globalSearch = searchParams.get('scope') === 'all'

  const [draft, setDraft] = useState<(ComposeDraft & { senderMailbox?: MailboxItem }) | null>(null)
  const [selectedBox, setSelectedBox] = useState(() => searchParams.get('mailbox') || '')
  const [folder, setFolder] = useState<FolderId>(() => {
    if (globalSearch) return 'all'
    const f = searchParams.get('folder') as FolderId | null
    return f && folderDefs.some((d) => d.id === f) ? f : 'inbox'
  })
  const [searchInput, setSearchInput] = useState(() => searchParams.get('q') || '')
  const [query, setQuery] = useState(() => searchParams.get('q') || '')
  const [unreadOnly, setUnreadOnly] = useState(() => searchParams.get('unread') === '1')
  const [attachmentsOnly, setAttachmentsOnly] = useState(false)
  const [offset, setOffset] = useState(0)

  const [selectedRef, setSelectedRef] = useState<Pick<MessageItem, 'mailboxId' | 'mailboxUid' | 'id'> | null>(() => {
    const m = searchParams.get('mailbox')
    const id = searchParams.get('message')
    return m && id ? { mailboxId: m, id, mailboxUid: searchParams.get('mailboxUid') || undefined } : null
  })
  const [richHtml, setRichHtml] = useState(true)
  const [working, setWorking] = useState(false)
  const markedReadRef = useRef('')

  // Keep synced if URL params change externally (e.g. clicking global search or dashboard row)
  useEffect(() => {
    if (searchParams.get('compose') === '1') {
      const next = new URLSearchParams(searchParams)
      setDraft({ to: next.getAll('to').flatMap(v => v.split(/[\s,;]+/).filter(Boolean)), subject: next.get('subject') || '' })
      for (const key of ['compose', 'to', 'subject']) next.delete(key)
      setSearchParams(next, { replace: true })
    }
    const paramBox = searchParams.get('mailbox')
    const paramQ = searchParams.get('q')
    if (globalSearch) {
      setSelectedBox('')
      setFolder('all')
      setSearchInput(paramQ ?? '')
      setQuery(paramQ ?? '')
      setFilters(emptyFilters)
      setUnreadOnly(false)
      setAttachmentsOnly(false)
      setOffset(0)
      setSelectedRef(null)
      return
    }
    const paramMsg = searchParams.get('message')
    const paramFolder = searchParams.get('folder') as FolderId | null
    if (paramBox !== null && paramBox !== selectedBox) {
      setSelectedRef(null)
      setSelectedBox(paramBox)
      setOffset(0)
    }
    if (paramQ !== null && paramQ !== query) {
      setSearchInput(paramQ)
      setQuery(paramQ)
      setOffset(0)
    }
    if (paramFolder && folderDefs.some((d) => d.id === paramFolder) && paramFolder !== folder) {
      setSelectedRef(null)
      setFolder(paramFolder)
      setOffset(0)
    }
    if (paramBox && paramMsg) {
      setSelectedRef({ mailboxId: paramBox, id: paramMsg, mailboxUid: searchParams.get('mailboxUid') || undefined })
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [searchParams, location.key])

  const [railSearch, setRailSearch] = useState('')
  const [railTerm, setRailTerm] = useState('')
  const [railUnreadOnly, setRailUnreadOnly] = useState(false)
  const [expandedDomains, setExpandedDomains] = useState<Record<string, boolean>>({})
  useEffect(() => {
    const timer = window.setTimeout(() => setRailTerm(railSearch.trim()), 250)
    return () => window.clearTimeout(timer)
  }, [railSearch])
  const boxesQuery = useMailboxRail(scope, '', false)
  const rail = useMailboxRail(scope, railTerm, railUnreadOnly)
  const { data: base } = useMailboxSummary(scope)
  const summary = base?.summary
  const totalAll = base?.totalAll ?? base?.mailboxes.length ?? 0
  const loadedBoxes = useMemo(() => {
    const byId = new Map<string, MailboxItem>()
    for (const data of [boxesQuery.data, rail.data]) {
      for (const page of data?.pages ?? []) for (const box of page.mailboxes) byId.set(box.id, box)
    }
    return byId
  }, [boxesQuery.data, rail.data])
  const multiPage = (rail.data?.pages.length ?? 0) > 1 || (boxesQuery.data?.pages.length ?? 0) > 1
  const selectedQuery = useMailboxes(scope, !!selectedBox && (!loadedBoxes.has(selectedBox) || multiPage),
    { address: selectedBox, limit: 1 }, { refetchInterval: false })
  const selectedMailbox = selectedQuery.isEnabled && selectedQuery.data?.mailboxes.find(b => b.id === selectedBox) || loadedBoxes.get(selectedBox)
  const mailboxes = useMemo(() => {
    const boxes = new Map(loadedBoxes)
    if (selectedMailbox) boxes.set(selectedMailbox.id, selectedMailbox)
    return [...boxes.values()]
  }, [loadedBoxes, selectedMailbox])
  const senderBoxes = draft?.senderMailbox && !mailboxes.some(b => b.id === draft.senderMailbox?.id)
    ? [...mailboxes, draft.senderMailbox] : mailboxes
  const facets = useMemo(() => new Map(base?.domains?.map(d => [d.name, d])), [base])

  // Group mailboxes by domain for clean tree in Pane 1
  const groupedMailboxes = useMemo(() => {
    const map = new Map<string, MailboxItem[]>()
    const term = railSearch.trim().toLowerCase()
    const unique = new Map(rail.data?.pages.flatMap(page => page.mailboxes.map(box => [box.id, box] as const)))
    if (selectedMailbox && unique.has(selectedMailbox.id)) unique.set(selectedMailbox.id, selectedMailbox)
    for (const box of unique.values()) {
      if (railUnreadOnly && !box.unreadCount) continue
      if (term && ![box.address, box.description, ...(box.aliases ?? []).map(a => a.address)].some(s => s?.toLowerCase().includes(term))) continue
      const dom = box.domain || box.address.split('@').at(-1) || '其他'
      const arr = map.get(dom) || []
      arr.push(box)
      map.set(dom, arr)
    }
    return Array.from(map.entries()).sort(([a], [b]) => a.localeCompare(b))
  }, [rail.data, railSearch, railUnreadOnly, selectedMailbox])
  const pinSelected = selectedBox && !groupedMailboxes.some(([, boxes]) => boxes.some(box => box.id === selectedBox))

  // Compute live folder counts scoped to active mailbox or all
  const activeCounts = useMemo(() => {
    if (selectedBox) {
      const box = mailboxes.find((b) => b.id === selectedBox)
      return {
        inbox: box?.inboxUnread ?? 0,
        starred: box?.starredCount ?? 0,
        archive: box?.archiveCount ?? 0,
        junk: box?.junkCount ?? 0,
        trash: box?.trashCount ?? 0,
        all: box?.messageCount ?? 0,
      }
    }
    return {
      inbox: summary?.inboxUnread ?? 0,
      starred: summary?.starred ?? 0,
      archive: summary?.archive ?? 0,
      junk: summary?.junk ?? 0,
      trash: summary?.trash ?? 0,
      all: summary?.total ?? 0,
    }
  }, [selectedBox, mailboxes, summary])

  const [help, setHelp] = useState(false)
  const [filters, setFilters] = useState(emptyFilters)
  const [checked, setChecked] = useState<string[]>([])
  const isDrafts = folder === 'drafts'
  const draftsQuery = useDrafts(scope, selectedBox, isDrafts)
  const draftCount = useDraftCountQuery(scope, selectedBox)
  const isSent = folder === 'sent'
  const sentCountQuery = useSentCount(scope, selectedBox, mailboxes.length > 0)
  const sentQuery = useSentMessages(scope, selectedBox, query, offset, PAGE_SIZE, isSent && mailboxes.length > 0)
  const messagesQuery = useQuery({
    queryKey: [
      'messages',
      scope,
      selectedBox,
      folder,
      query,
      unreadOnly,
      attachmentsOnly, filters,
      offset,
    ],
    enabled: !isDrafts && !isSent && mailboxes.length > 0,
    refetchInterval: 10_000,
    queryFn: ({ signal }) => {
      const params = new URLSearchParams({
        mailbox: selectedBox,
        folder,
        q: query, sender: filters.sender, domain: filters.domain, after: localDayBound(filters.after), before: localDayBound(filters.before, true),
        offset: String(offset),
        limit: String(PAGE_SIZE),
      })
      if (unreadOnly) params.set('unread', 'true')
      if (attachmentsOnly) params.set('attachments', 'true')
      return api<MessagesResponse>(`/api/v1/messages?${params}`, 'GET', undefined, signal)
    },
  })

  const notify = toast.push
  useEffect(() => {
    const refetch = () => {
      for (const key of ['messages', 'mail', 'boxes']) void cache.refetchQueries({ queryKey: [key, scope], type: 'active' })
    }
    const visible = () => { if (document.visibilityState === 'visible') refetch() }
    window.addEventListener('focus', refetch)
    document.addEventListener('visibilitychange', visible)
    const stream = typeof EventSource !== 'undefined' ? new EventSource('/api/v1/events') : null
    let refreshTimer: number | undefined
    let refreshDeadline: number | undefined
    let resyncTimer: number | undefined
    let nextToast = 0
    const refreshMessagesAndCounts = () => {
      void cache.invalidateQueries({ queryKey: ['messages', scope] })
      void cache.invalidateQueries({ queryKey: ['boxes', scope, { limit: 1 }] })
    }
    const rails = { queryKey: ['boxes', scope, 'rail'], type: 'active' } as const
    const scheduleRefresh = () => {
      if (resyncTimer !== undefined) return
      // Debounce short bursts, but refresh the open reader at least once per second.
      const now = Date.now()
      refreshDeadline ??= now + 1000
      if (now >= refreshDeadline) return
      window.clearTimeout(refreshTimer)
      refreshTimer = window.setTimeout(() => {
        refreshDeadline = undefined
        refreshMessagesAndCounts()
        void cache.invalidateQueries({ queryKey: ['mail', scope], type: 'active' })
        void cache.invalidateQueries({ ...rails,
          predicate: query => ((query.state.data as { pages: unknown[] } | undefined)?.pages.length ?? 0) <= 1 })
      }, Math.min(250, refreshDeadline - now))
    }
    stream?.addEventListener('resync', () => {
      // Overflow supersedes a pending mail debounce and has a fixed deadline.
      if (resyncTimer !== undefined) return
      window.clearTimeout(refreshTimer)
      refreshDeadline = undefined
      resyncTimer = window.setTimeout(() => {
        resyncTimer = undefined
        refreshMessagesAndCounts()
        void cache.invalidateQueries({ queryKey: ['mail', scope] })
        // Infinite queries replay every loaded page. Trim deep rails before refetching.
        cache.setQueriesData<InfiniteData<MailboxesResponse>>(rails, data => {
          if (!data || data.pages.length <= RESYNC_RAIL_PAGES) return undefined
          return { pages: data.pages.slice(0, RESYNC_RAIL_PAGES), pageParams: data.pageParams.slice(0, RESYNC_RAIL_PAGES) }
        })
        void cache.invalidateQueries(rails)
      }, 250)
    })
    stream?.addEventListener('mail', (event: MessageEvent<string>) => {
      scheduleRefresh()
      try {
        const data = JSON.parse(event.data)
        if (data.createdCount > 0 && Date.now() >= nextToast) {
          nextToast = Date.now() + 3000
          notify('info', data.folders?.includes('junk') ? '收到新邮件（已归入垃圾箱）' : '收到新邮件')
        }
      } catch { /* A malformed notification still invalidates the list. */ }
    })
    return () => {
      window.clearTimeout(refreshTimer)
      window.clearTimeout(resyncTimer)
      stream?.close()
      window.removeEventListener('focus', refetch)
      document.removeEventListener('visibilitychange', visible)
    }
  }, [cache, scope, notify])

  async function refreshMail() {
    try {
      const result = await api<{ partial: boolean; synced: number; total: number; failed?: number; deferred?: number }>(`/api/v1/mailboxes/sync${selectedBox ? `?${new URLSearchParams({ mailbox: selectedBox })}` : ''}`, 'POST', undefined, undefined, user.sessionKey)
      if (result.failed && result.deferred) toast.error(`已同步 ${result.synced} 个，${result.failed} 个失败，其余 ${result.deferred} 个已加入后台队列`)
      else if (result.deferred && result.deferred > 0) toast.info(`已优先同步前 ${result.synced} 个活跃邮箱，其余 ${result.deferred} 个已加入后台调度队列`)
      else if (result.partial) toast.error(`同步未完全成功（已同步 ${result.synced}/${result.total} 个邮箱），列表可能不是最新`)
    } catch (err) {
      toast.error('邮箱同步失败，列表可能不是最新', String(err))
    }
    await Promise.all(['messages', 'mail', 'boxes', 'draft-count', 'sent', 'drafts'].map(key =>
      cache.refetchQueries({ queryKey: [key, scope], type: 'active' })))
  }

  const detailQuery = useQuery({
    queryKey: ['mail', scope, selectedRef?.mailboxId, selectedRef?.id, selectedRef?.mailboxUid],
    enabled: !isDrafts && !isSent && !!selectedRef,
    queryFn: ({ signal }) =>
      api<MessageDetail>(
        messagePath(selectedRef!.mailboxId, selectedRef!.id, selectedRef!.mailboxUid),
        'GET',
        undefined,
        signal,
      ),
  })

  async function mutateMessage(
    { mailboxId, id, mailboxUid }: Pick<MessageItem, 'mailboxId' | 'mailboxUid' | 'id'>,
    payload: { unread?: boolean; starred?: boolean; folder?: string },
    toastMsg?: string,
  ) {
    setWorking(true)
    try {
      if (!mailboxUid) throw new Error('请刷新邮箱身份后重试')
      let refreshPending = false
      try {
        await api(messagePath(mailboxId, id), 'PATCH', { ...payload, mailboxUid })
      } catch (err) {
        if (!(err instanceof ApiError && err.status === 503 &&
          (err.code === 'index_refresh_pending' || err.message.includes('索引正在同步')))) throw err
        refreshPending = true
      }
      await Promise.all([
        cache.invalidateQueries({ queryKey: ['messages', scope] }),
        cache.invalidateQueries({ queryKey: ['mail', scope, mailboxId, id] }),
        cache.invalidateQueries({ queryKey: ['boxes', scope] }),
        cache.invalidateQueries({ queryKey: ['overview', scope] }),
      ])
      if ('folder' in payload) {
        setSelectedRef(cur => cur?.id === id && cur.mailboxId === mailboxId && (!cur.mailboxUid || cur.mailboxUid === mailboxUid) ? null : cur)
      }
      if (refreshPending) toast.info('邮件已更新，索引正在同步')
      else if (toastMsg) toast.success(toastMsg)
    } catch (err) {
      toast.error('操作失败', err instanceof Error ? err.message : '请稍后重试')
    } finally {
      setWorking(false)
    }
  }

  // Auto mark read when opened
  useEffect(() => {
    if (isSent || isDrafts || !selectedRef) {
      markedReadRef.current = ''
      return
    }
    if (!detailQuery.data || detailQuery.isError || detailQuery.isFetching) return
    const key = JSON.stringify([selectedRef.mailboxId, detailQuery.data.mailboxUid, selectedRef.id])
    if (markedReadRef.current === key) return
    markedReadRef.current = key
    if (detailQuery.data.unread) {
      void mutateMessage(detailQuery.data, { unread: false })
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [isSent, selectedRef, detailQuery.data, detailQuery.isError, detailQuery.isFetching])

  function switchScope(nextBox: string, nextFolder: FolderId) {
    setSelectedBox(nextBox)
    setFolder(nextFolder)
    setOffset(0)
    setSelectedRef(null)
    const next = new URLSearchParams()
    if (nextBox) next.set('mailbox', nextBox)
    if (nextFolder !== 'inbox') next.set('folder', nextFolder)
    if (query) next.set('q', query)
    setSearchParams(next, { replace: true })
  }

  function submitSearch(e: FormEvent) {
    e.preventDefault()
    const clean = searchInput.trim()
    setQuery(clean)
    setOffset(0)
    setSelectedRef(null)
  }

  function clearSearch() {
    setSearchInput('')
    setQuery('')
    setOffset(0)
  }

  const items = messagesQuery.data?.items ?? []
  const detail = detailQuery.data
  const downloadQuery = detail?.mailboxUid ? `?mailboxUid=${encodeURIComponent(detail.mailboxUid)}` : ''
  const listQuery = isDrafts ? draftsQuery : isSent ? sentQuery : messagesQuery

  const keyOf = (m: { mailboxId: string; mailboxUid?: string; id: string }) => JSON.stringify([m.mailboxId, m.mailboxUid, m.id])
  const readerRoles = detail?.folderRoles ?? (detail && items.find(item => keyOf(item) === keyOf(detail))?.folderRoles) ?? []
  const draftItems = draftsQuery.data?.items.filter(d => [d.subject, d.snippet, ...d.to].join(' ').toLowerCase().includes(query.toLowerCase())) ?? []
  const selectedItems = items.filter(m => checked.includes(keyOf(m)))
  const listRef = useRef<HTMLDivElement>(null)
  const scrollTop = useRef(0)
  function backToList() {
    setSelectedRef(null)
    if (searchParams.has('message')) {
      const next = new URLSearchParams(searchParams)
      next.delete('message')
      if (query) next.set('q', query)
      else next.delete('q')
      setSearchParams(next, { replace: true })
    }
    const top = scrollTop.current
    requestAnimationFrame(() => { if (listRef.current) listRef.current.scrollTop = top })
  }
  function toggleItem(item: MessageItem) {
    const key = keyOf(item)
    setChecked(prev => prev.includes(key) ? prev.filter(k => k !== key) : [...prev, key])
  }
  function togglePage() {
    setChecked(selectedItems.length === items.length ? [] : items.map(keyOf))
  }
  const selectionVersion = useRef(0)
  useEffect(() => {
    selectionVersion.current++
    setChecked([])
  }, [scope, folder, selectedBox, offset, query, filters, unreadOnly, attachmentsOnly])
  async function openReply(message: MessageDetail, all = false) {
    let box = mailboxes.find(b => b.id === message.mailboxId)
    if (!box) {
      const params = new URLSearchParams({ address: message.mailboxId, limit: '1' })
      try {
        const response = await api<MailboxesResponse>(`/api/v1/mailboxes?${params}`)
        box = response.mailboxes.find(b => b.id === message.mailboxId)
      } catch { /* A failed lookup must leave the draft closed. */ }
      if (!box) {
        toast.error('无法加载该邮箱别名信息，请重试')
        return
      }
    }
    const reply = quotedDraft(message, true, box)
    setDraft({ ...reply, senderMailbox: box, ...(all && {
      ...replyAllFields(message, box, parseSender(message.from).email), modeLabel: '全部回复',
    }) })
  }
  async function bulk(action: string) {
    const version = selectionVersion.current
    const batch = selectedItems.map(({ mailboxId, mailboxUid, id }) => ({ mailboxId, mailboxUid, id }))
    const submitted = new Set(batch.map(keyOf))
    setWorking(true)
    try {
      const result = await api<{
        appliedCount: number; refreshPendingCount: number; failedCount: number; unattemptedCount: number
        results: { mailboxId: string; mailboxUid: string; id: string; status: string }[]
      }>('/api/v1/messages/bulk', 'POST', { action, items: batch })
      if (selectionVersion.current === version) {
        const applied = result.results.filter(item => submitted.has(keyOf(item)) &&
          (item.status === 'applied' || item.status === 'applied_refresh_pending'))
        const keys = new Set(applied.map(keyOf))
        setChecked(current => current.filter(key => !keys.has(key)))
        if (['archive', 'junk', 'trash', 'delete'].includes(action)) {
          setSelectedRef(cur => cur && applied.some(item => item.id === cur.id && item.mailboxId === cur.mailboxId &&
            (!cur.mailboxUid || cur.mailboxUid === item.mailboxUid)) ? null : cur)
        }
      }
      toast.info(`已处理 ${result.appliedCount} 封，${result.refreshPendingCount} 封索引同步中，${result.failedCount} 封失败，${result.unattemptedCount} 封未尝试`)
    } catch (err) { toast.error('批量操作失败', String(err)) }
    finally {
      for (const key of ['messages','mail','boxes','overview']) void cache.invalidateQueries({queryKey:[key,scope]})
      setWorking(false)
    }
  }
  useEffect(() => {
    function shortcut(e: KeyboardEvent) {
      const target = document.activeElement
      if (e.defaultPrevented || e.isComposing || e.repeat || e.ctrlKey || e.altKey || e.metaKey || draft || target?.closest('input, textarea, select, [contenteditable]:not([contenteditable="false"])')) return
      if (help) { if (e.key === '?') setHelp(false); return }
      if (document.querySelector('[aria-modal="true"], dialog[open]')) return
      if (e.key === '?') setHelp(true)
      else if (e.key === 'c') setDraft({})
      else if (isDrafts) return
      else if (!isSent && e.shiftKey && e.key.toLowerCase() === 'a') {
        // The list pane is hidden below xl while the reader is open.
        if (!boxesQuery.isSuccess || !mailboxes.length || !messagesQuery.isSuccess || !items.length ||
          (selectedRef && !window.matchMedia?.('(min-width: 80rem)').matches)) return
        togglePage()
      }
      else if (!isSent && e.key === 'x') {
        const focused = target?.closest<HTMLElement>('[data-mail-key]')?.dataset.mailKey
        const item = items.find(m => focused ? keyOf(m) === focused : selectedRef?.id === m.id && selectedRef.mailboxId === m.mailboxId && (!selectedRef.mailboxUid || selectedRef.mailboxUid === m.mailboxUid))
        if (!item) return
        toggleItem(item)
      }
      else if (working) return
      else if (['j','k'].includes(e.key)) {
        const rows = isSent ? sentQuery.data?.items ?? [] : items
        const current = selectedRef ? rows.findIndex(m => m.id === selectedRef.id && m.mailboxId === selectedRef.mailboxId) : -1
        const next = rows[Math.min(rows.length-1, Math.max(0, current + (e.key === 'j' ? 1 : -1)))]
        if (next) {
          if (target instanceof HTMLElement && target.closest('[data-mail-key]')) target.blur()
          setSelectedRef({id:next.id, mailboxId:next.mailboxId, mailboxUid:'mailboxUid' in next ? next.mailboxUid : undefined})
        }
      } else if (!isSent && selectedRef && detail) {
        switch (e.key) {
          case 'a': case 'r': void openReply(detail, e.key === 'a'); break
          case 'f': setDraft(quotedDraft(detail, false)); break
          case 'e': case '#': void mutateMessage(detail,{folder:e.key==='e'?'archive':'trash'}); break
          case 's': void mutateMessage(detail,{starred:!detail.starred}); break
          case 'u': void mutateMessage(detail,{unread:!detail.unread}); break
          default: return
        }
      } else return
      e.preventDefault()
    }
    window.addEventListener('keydown',shortcut)
    return () => window.removeEventListener('keydown',shortcut)
  })

  return (
    <div className="grid h-full min-h-0 grid-cols-1 md:grid-cols-[224px_minmax(0,1fr)] xl:grid-cols-[232px_372px_minmax(0,1fr)]">
      {/* PANE 1: Folders & Domain-Grouped Mailbox Rail */}
      <aside className="hidden h-full min-h-0 flex-col overflow-y-auto border-r border-zinc-200/80 bg-[#f6f7fa] dark:border-white/[0.07] dark:bg-[#08090d] md:flex">
        {/* Folders */}
        <div className="p-3">
          <Button size="sm" className="mb-4 w-full" onClick={() => setDraft({})}><PencilLine size={15} />写邮件</Button>
          <p className="mb-1.5 px-2.5 text-[10.5px] font-semibold tracking-wider text-zinc-400 uppercase dark:text-zinc-500">
            文件夹
          </p>
          <div className="space-y-0.5">
            {folderDefs.map((f) => {
              const Icon = f.icon
              const count = f.id === 'drafts' ? draftCount.data?.count ?? 0 : f.id === 'sent' ? sentCountQuery.data?.total ?? 0 : activeCounts[f.id]
              const active = folder === f.id
              return (
                <button
                  key={f.id}
                  type="button"
                  onClick={() => switchScope(selectedBox, f.id)}
                  className={cn(
                    'flex h-8.5 w-full items-center gap-2.5 rounded-lg px-2.5 text-xs font-medium transition-all cursor-pointer',
                    active
                      ? 'bg-white text-zinc-950 font-semibold shadow-[0_1px_2px_rgba(9,9,11,0.06)] ring-1 ring-zinc-200/85 dark:bg-white/[0.08] dark:text-white dark:shadow-none dark:ring-white/[0.09]'
                      : 'text-zinc-600 hover:bg-zinc-200/55 hover:text-zinc-950 dark:text-zinc-400 dark:hover:bg-white/[0.045] dark:hover:text-zinc-100',
                  )}
                >
                  <Icon
                    className={cn(
                      'h-3.5 w-3.5 shrink-0',
                      active ? 'text-indigo-600 dark:text-indigo-400' : 'opacity-75',
                    )}
                  />
                  <span className="flex-1 truncate text-left">{f.label}</span>
                  {count > 0 && (
                    <span
                      className={cn(
                        'rounded-full px-1.5 py-0.5 font-mono text-[10px] font-semibold leading-none tabular-nums',
                        f.id === 'inbox' && active
                          ? 'bg-indigo-600 text-white dark:bg-indigo-500'
                          : f.id === 'inbox'
                            ? 'bg-indigo-500/12 text-indigo-700 dark:bg-indigo-500/20 dark:text-indigo-300'
                            : 'text-zinc-400 dark:text-zinc-500',
                      )}
                    >
                      {count}
                    </span>
                  )}
                </button>
              )
            })}
          </div>
        </div>

        {/* Mailboxes Scope Tree */}
        <div className="flex min-h-36 flex-1 flex-col border-t border-zinc-200/80 p-3 dark:border-white/[0.06]">
          <p className="mb-1.5 px-2.5 text-[10.5px] font-semibold tracking-wider text-zinc-400 uppercase dark:text-zinc-500">
            邮箱范围 ({totalAll})
          </p>
          <button
            type="button"
            onClick={() => switchScope('', folder)}
            className={cn(
              'mb-2.5 flex h-8.5 w-full items-center gap-2 rounded-lg px-2.5 text-xs font-medium transition-all cursor-pointer',
              selectedBox === ''
                ? 'bg-zinc-900 text-white shadow-xs dark:bg-zinc-100 dark:text-zinc-950'
                : 'text-zinc-700 hover:bg-zinc-200/60 dark:text-zinc-300 dark:hover:bg-white/[0.05]',
            )}
          >
            <Globe className="h-3.5 w-3.5 shrink-0" />
            <span className="flex-1 truncate text-left">全部已授权邮箱</span>
            {(summary?.unread ?? 0) > 0 && (
              <span
                className={cn(
                  'rounded-full px-1.5 py-0.5 font-mono text-[10px] font-semibold leading-none tabular-nums',
                  selectedBox === ''
                    ? 'bg-white/20 text-white dark:bg-zinc-950/15 dark:text-zinc-950'
                    : 'bg-indigo-500/15 text-indigo-600 dark:text-indigo-300',
                )}
              >
                {summary?.unread}
              </span>
            )}
          </button>

          <div className="mb-2 flex items-center gap-1">
            <input type="search" aria-label="搜索邮箱范围" placeholder="搜索邮箱…" value={railSearch} onChange={e => { setRailSearch(e.target.value); setExpandedDomains({}) }}
              className="h-7 min-w-0 flex-1 rounded-lg border border-zinc-200/80 bg-white px-2 text-xs dark:border-white/[0.08] dark:bg-[#101219]" />
            <Button size="xs" variant={railUnreadOnly ? 'secondary' : 'outline'} aria-pressed={railUnreadOnly} onClick={() => setRailUnreadOnly(!railUnreadOnly)}>仅看未读</Button>
          </div>
          {pinSelected && <button aria-current="true" onClick={() => switchScope(selectedBox, folder)} className="mb-2 truncate rounded-lg bg-indigo-500/10 p-2 text-left font-mono text-xs text-indigo-600 dark:text-indigo-300">{selectedBox}{!!selectedMailbox?.unreadCount && ` · ${selectedMailbox.unreadCount} 未读`}</button>}
          <div className="min-h-0 space-y-1 overflow-y-auto">
            {groupedMailboxes.map(([domName, boxes], i) => {
              const expanded = expandedDomains[domName] ?? (Boolean(railSearch.trim()) || (base?.domains?.length ?? groupedMailboxes.length) <= 5 || i < 3 || boxes.some(box => box.id === selectedBox))
              const facet = facets.get(domName)
              const unread = facet?.unreadCount ?? boxes.reduce((sum, box) => sum + (box.unreadCount ?? 0), 0)
              return (
              <div key={domName}>
                <button type="button" aria-expanded={expanded} onClick={() => setExpandedDomains(prev => ({ ...prev, [domName]: !expanded }))}
                  className="flex w-full items-center gap-1 rounded px-1.5 py-1.5 text-xs text-zinc-500 hover:bg-zinc-200/60 dark:hover:bg-white/[0.05]">
                  {!expanded && domName === selectedBox.split('@')[1] && <span aria-label="当前邮箱所在域" className="h-2 w-2 shrink-0 rounded-full bg-indigo-500" />}
                  <ChevronRight size={12} className={expanded ? 'shrink-0 rotate-90' : 'shrink-0'} />
                  <span className="flex-1 truncate text-left font-mono">{domName}</span><span className="tabular-nums">{facet?.count ?? boxes.length}</span>
                  {unread > 0 && <span className="rounded bg-indigo-500/10 px-1.5 text-indigo-600 tabular-nums dark:text-indigo-300">{unread} 未读</span>}
                </button>
                {expanded && <div className="space-y-0.5">
                  {boxes.map((box) => {
                    const active = selectedBox === box.id
                    const local = box.address.split('@')[0]
                    return (
                      <button
                        key={box.id}
                        type="button"
                        onClick={() => switchScope(box.id, folder)}
                        title={box.address}
                        className={cn(
                          'flex h-7.5 w-full items-center gap-2 rounded-lg px-2.5 text-xs transition-all cursor-pointer',
                          active
                            ? 'bg-indigo-500/12 font-semibold text-indigo-700 ring-1 ring-indigo-500/20 dark:bg-indigo-500/18 dark:text-indigo-300 dark:ring-indigo-400/25'
                            : 'text-zinc-600 hover:bg-zinc-200/55 hover:text-zinc-950 dark:text-zinc-400 dark:hover:bg-white/[0.045] dark:hover:text-zinc-100',
                        )}
                      >
                        <Mail className="h-3 w-3 shrink-0 opacity-65" />
                        <span className="flex-1 truncate text-left font-mono text-[11px]">
                          {local}
                        </span>
                        {(box.unreadCount ?? 0) > 0 && (
                          <span className="rounded-full bg-indigo-500/15 px-1.5 font-mono text-[10px] font-semibold text-indigo-700 tabular-nums dark:bg-indigo-500/20 dark:text-indigo-300">
                            {box.unreadCount}
                          </span>
                        )}
                      </button>
                    )
                  })}
                </div>}
              </div>
            )})}
            {rail.isError && <Button size="xs" variant="ghost" onClick={() => void rail.refetch()}>重试加载邮箱</Button>}
            {rail.hasNextPage && <Button size="xs" variant="outline" loading={rail.isFetchingNextPage} onClick={() => void rail.fetchNextPage()}>加载更多邮箱</Button>}
          </div>
        </div>
      </aside>

      {/* PANE 2: Message List */}
      <section
        className={cn(
          'flex h-full min-h-0 flex-col border-r border-zinc-200/80 bg-white dark:border-white/[0.07] dark:bg-[#0b0d12]',
          selectedRef ? 'hidden xl:flex' : 'flex',
        )}
      >
        {/* Sticky Search & Filter Header */}
        <div className="space-y-2.5 border-b border-zinc-200/75 bg-white/85 p-3 backdrop-blur-md dark:border-white/[0.07] dark:bg-[#0b0d12]/85">
          {/* Mobile Mailbox & Folder selectors */}
          <div className="flex gap-2 md:hidden">
            <select
              value={selectedBox}
              aria-label="选择邮箱范围"
              onChange={e => { if (e.target.value === 'load-more') void boxesQuery.fetchNextPage(); else switchScope(e.target.value, folder) }}
              className="h-8 min-w-0 flex-1 rounded-lg border border-zinc-200 bg-zinc-50 px-2 font-mono text-xs dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            >
              <option value="">全部邮箱</option>
              {selectedBox && !mailboxes.some(b => b.id === selectedBox) && <option value={selectedBox}>{selectedBox}</option>}
              {boxesQuery.hasNextPage && <option value="load-more">加载更多邮箱</option>}
              {mailboxes.map((b) => (
                <option key={b.id} value={b.id}>
                  {b.address}{!!b.unreadCount && ` · ${b.unreadCount} 未读`}
                </option>
              ))}
            </select>
            <select
              value={folder}
              onChange={(e) => switchScope(selectedBox, e.target.value as FolderId)}
              className="h-8 rounded-lg border border-zinc-200 bg-zinc-50 px-2 text-xs dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            >
              {folderDefs.map((f) => (
                <option key={f.id} value={f.id}>
                  {f.label}
                </option>
              ))}
            </select>
          </div>

          <form onSubmit={submitSearch} className="flex items-center gap-1.5">
            <Button size="sm" className="md:hidden" onClick={() => setDraft({})}><PencilLine size={14} />写邮件</Button>
            <div className="relative flex-1">
              <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-zinc-400" />
              <input
                type="text"
                value={searchInput}
                onChange={(e) => setSearchInput(e.target.value)}
                placeholder={isSent ? '搜主题、正文或收发件人…' : '搜主题、正文、发件人或附件…'}
                className="h-8.5 w-full rounded-lg border border-zinc-200/90 bg-zinc-50/90 pr-7 pl-8 text-xs text-zinc-900 placeholder:text-zinc-400 transition-all focus:border-indigo-500 focus:bg-white focus:outline-none focus:ring-3 focus:ring-indigo-500/12 dark:border-white/[0.09] dark:bg-white/[0.035] dark:text-zinc-100 dark:placeholder:text-zinc-500 dark:focus:border-indigo-400/70 dark:focus:bg-white/[0.05]"
              />
              {(searchInput || query) && (
                <button
                  type="button"
                  onClick={clearSearch}
                  aria-label="清空搜索"
                  className="absolute top-1/2 right-2 -translate-y-1/2 text-zinc-400 hover:text-zinc-700 dark:hover:text-zinc-200 cursor-pointer"
                >
                  <X className="h-3.5 w-3.5" />
                </button>
              )}
            </div>
            <Button
              variant="outline"
              size="icon"
              onClick={() => void refreshMail()}
              title="刷新邮件列表"
              aria-label="刷新邮件列表"
              className="h-8.5 w-8.5"
            >
              <RefreshCw
                className={cn('h-3.5 w-3.5', listQuery.isFetching && 'animate-spin')}
              />
            </Button>
          </form>

          {!isDrafts && !isSent && <details className="space-y-2 text-xs"><summary className="cursor-pointer font-semibold text-zinc-500">筛选条件</summary>
            <div className="grid grid-cols-2 gap-2">{(['sender','domain','after','before'] as const).map((field,i) => <label key={field} className={i===0?'col-span-2':''}>{['发件人','域名','起始日期','截止日期'][i]}
              <input className="block w-full rounded border p-1" type={i<2?'text':'date'} value={filters[field]} onChange={e=>{setFilters({...filters,[field]:e.target.value});setOffset(0)}} /></label>)}
              <label><input type="checkbox" checked={unreadOnly} onChange={e=>{setUnreadOnly(e.target.checked);setOffset(0)}} /> 仅未读</label>
              <label><input type="checkbox" checked={attachmentsOnly} onChange={e=>{setAttachmentsOnly(e.target.checked);setOffset(0)}} /> 仅含附件</label>
              <Button size="xs" variant="ghost" onClick={()=>{setFilters({sender:'',domain:'',after:'',before:''});setUnreadOnly(false);setAttachmentsOnly(false);clearSearch()}}>重置</Button>
            </div></details>}
          {selectedItems.length>0 && !isDrafts && !isSent && <div className="flex flex-wrap items-center gap-1 rounded-lg bg-indigo-500/10 p-2 text-xs">
            <strong aria-live="polite">已选 {selectedItems.length} 封</strong>
            <label><input type="checkbox" checked={selectedItems.length===items.length} onChange={togglePage} /> 全选本页</label>
            <Button size="xs" variant="ghost" onClick={() => setChecked([])}><X size={13} />清空选择</Button>
            {Object.entries({mark_read:'标为已读',mark_unread:'标为未读',star:'星标',archive:'归档',trash:'移至回收站'}).map(([action,label])=><Button key={action} disabled={working} size="xs" variant="ghost" onClick={()=>void bulk(action)}>{label}</Button>)}
          </div>}
        </div>

        {/* Scrollable List */}
        <div ref={listRef} onScroll={e => { scrollTop.current = e.currentTarget.scrollTop }} className="min-h-0 flex-1 overflow-y-auto p-1.5">
          {boxesQuery.isError ? (
            <EmptyState
              icon={<Mail className="h-5 w-5" />}
              title="无法加载邮箱列表"
              description={boxesQuery.error.message}
              action={
                <Button variant="outline" size="xs" onClick={() => void boxesQuery.refetch()}>
                  重试
                </Button>
              }
            />
          ) : boxesQuery.data && mailboxes.length === 0 ? (
            <EmptyState
              icon={<Inbox className="h-5 w-5" />}
              title="暂无授权邮箱"
              description="请先在「邮箱账号」创建邮箱，或联系管理员分配邮箱访问权限。"
            />
          ) : listQuery.isPending ? (
            <div className="space-y-3 p-3">
              {[0, 1, 2, 3, 4, 5].map((i) => (
                <div key={i} className="space-y-1.5">
                  <Skeleton className="h-3.5 w-32" />
                  <Skeleton className="h-4 w-56" />
                  <Skeleton className="h-3 w-full" />
                </div>
              ))}
            </div>
          ) : listQuery.isError ? (
            <div className="p-5 text-center text-xs text-rose-600 dark:text-rose-400">
              {listQuery.error.message}
            </div>
          ) : isDrafts ? (
            draftItems.length ? draftItems.map(d => <div key={d.id} className="flex items-center gap-2 rounded-lg p-3 hover:bg-indigo-500/5">
              <button className="min-w-0 flex-1 text-left" disabled={working} onClick={async () => {
                setWorking(true)
                try {
                  const full = await cache.fetchQuery({ queryKey: ['draft', scope, d.id], staleTime: 0,
                    queryFn: ({signal}) => api<SavedDraft>(`/api/v1/drafts/${d.id}`, 'GET', undefined, signal) })
                  setDraft({...full, fromMailbox: full.mailboxId})
                } catch (err) { toast.error('读取草稿失败', String(err)); void draftsQuery.refetch() }
                finally { setWorking(false) }
              }}><strong className="block truncate text-sm">{d.subject || '（无主题）'}</strong><span className="block truncate text-xs text-zinc-500">{d.to.join(', ')} · {formatRelativeTime(d.updatedAt)}</span></button>
              <Button variant="ghost" size="xs" onClick={async()=>{try{await api(`/api/v1/drafts/${d.id}?revision=${d.revision}`,'DELETE');void cache.invalidateQueries({queryKey:['drafts',scope]});void cache.invalidateQueries({queryKey:['draft-count',scope]})}catch(err){toast.error('删除失败',String(err))}}}>丢弃草稿</Button>
            </div>) : <EmptyState icon={<FileEdit size={20}/>} title="暂无匹配草稿" />
          ) : isSent ? (
            sentQuery.data?.items.length ? sentQuery.data.items.map(item => (
              <SentRow key={item.id} item={item} selected={selectedRef?.id === item.id}
                onClick={() => setSelectedRef({ mailboxId: item.mailboxId, id: item.id })} />
            )) : <EmptyState icon={<Send size={20} />} title={query ? '没有匹配的发信记录' : '暂无发信记录'}
              description={query ? '试试其他主题或收件地址。' : '邮件发送后，可在这里查看投递结果。'} />
          ) : items.length === 0 ? (
            <EmptyState
              icon={<Inbox className="h-5 w-5" />}
              title={query || unreadOnly || attachmentsOnly ? '没有匹配的邮件' : '此文件夹暂无邮件'}
              description={
                query
                  ? `未找到包含「${query}」的邮件，可切换「所有邮件」扩大范围。`
                  : '新邮件送达后每 8 秒自动同步展示。'
              }
            />
          ) : (
            <div className="space-y-0.5">
              {items.map((item: MessageItem) => {
                const isSelected =
                  selectedRef?.id === item.id && selectedRef?.mailboxId === item.mailboxId
                const sender = parseSender(item.from)
                return (
                  <div
                    key={keyOf(item)}
                    data-mail-key={keyOf(item)}
                    role="button"
                    tabIndex={0}
                    onClick={() => setSelectedRef({ mailboxId: item.mailboxId, mailboxUid: item.mailboxUid, id: item.id })}
                    onKeyDown={(e) => {
                      if (e.target !== e.currentTarget) return
                      if (e.key === 'Enter' || e.key === ' ') {
                        e.preventDefault()
                        setSelectedRef({ mailboxId: item.mailboxId, mailboxUid: item.mailboxUid, id: item.id })
                      }
                    }}
                    className={cn(
                      'group relative flex gap-3 rounded-xl px-3 py-2.5 transition-all cursor-pointer outline-none focus-visible:ring-2 focus-visible:ring-indigo-500/40',
                      isSelected
                        ? 'bg-indigo-500/[0.09] ring-1 ring-indigo-500/25 dark:bg-indigo-500/15 dark:ring-indigo-400/30'
                        : 'hover:bg-zinc-100/75 dark:hover:bg-white/[0.035]',
                    )}
                  >
                    <input aria-label={`选择邮件 ${item.subject}`} type="checkbox" checked={checked.includes(keyOf(item))} onClick={e=>e.stopPropagation()} onKeyDown={e=>e.stopPropagation()} onChange={() => toggleItem(item)} />
                    {item.unread && !isSelected && (
                      <span className="absolute top-3.5 left-1 h-1.5 w-1.5 rounded-full bg-indigo-500 shadow-[0_0_6px_rgba(99,102,241,0.7)]" />
                    )}
                    <div
                      className={cn(
                        'mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-full text-xs font-semibold',
                        avatarStyle(sender.email),
                      )}
                    >
                      {avatarInitial(item.from)}
                    </div>
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center justify-between gap-2">
                        <span
                          className={cn(
                            'truncate text-xs',
                            item.unread
                              ? 'font-bold text-zinc-950 dark:text-white'
                              : 'font-medium text-zinc-700 dark:text-zinc-300',
                          )}
                        >
                          {sender.name}
                        </span>
                        <span className="shrink-0 font-mono text-[10.5px] text-zinc-400 tabular-nums dark:text-zinc-500">
                          {formatRelativeTime(item.receivedAt)}
                        </span>
                      </div>
                      <p
                        className={cn(
                          'mt-0.5 truncate text-[13px]',
                          item.unread
                            ? 'font-semibold text-zinc-950 dark:text-white'
                            : 'text-zinc-700 dark:text-zinc-200',
                        )}
                      >
                        {highlighted(item.subject || '（无主题）',query)}
                      </p>
                      <p className="mt-0.5 truncate text-xs text-zinc-500 dark:text-zinc-400">
                        {highlighted(item.snippet || '（无正文预览）',query)}
                      </p>
                      <div className="mt-1.5 flex items-center justify-between gap-2">
                        <div className="flex min-w-0 items-center gap-1.5">
                          {!selectedBox && (
                            <span className="max-w-[180px] truncate rounded-md border border-zinc-200/80 bg-zinc-100/80 px-1.5 py-0.5 font-mono text-[10px] text-zinc-600 dark:border-white/[0.07] dark:bg-white/[0.04] dark:text-zinc-300">
                              {item.address}
                            </span>
                          )}
                          {item.hasAttachments && (
                            <Paperclip className="h-3 w-3 shrink-0 text-zinc-400" />
                          )}
                        </div>
                        <button
                          type="button"
                          title={item.starred ? '取消星标' : '加星标'}
                          aria-label={item.starred ? '取消星标' : '加星标'}
                          onKeyDown={e => e.stopPropagation()}
                          onClick={(e) => {
                            e.stopPropagation()
                            void mutateMessage(item, { starred: !item.starred })
                          }}
                          className={cn(
                            'rounded p-0.5 transition-opacity cursor-pointer',
                            item.starred
                              ? 'text-amber-400 opacity-100'
                              : 'text-zinc-300 opacity-0 hover:text-amber-400 group-hover:opacity-100 dark:text-zinc-600',
                          )}
                        >
                          <Star className={cn('h-3.5 w-3.5', item.starred && 'fill-amber-400')} />
                        </button>
                      </div>
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </div>

        {/* Sticky Pagination Footer */}
        <div className="flex items-center justify-between border-t border-zinc-200/75 bg-zinc-50/75 px-3 py-2 text-xs text-zinc-500 dark:border-white/[0.07] dark:bg-white/[0.015] dark:text-zinc-400">
          <Button
            variant="ghost"
            size="xs"
            disabled={offset === 0}
            onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))}
          >
            <ChevronLeft className="h-3.5 w-3.5" />
            上一页
          </Button>
          <span className="font-mono text-[11px] tabular-nums">第 {Math.floor(offset / PAGE_SIZE) + 1} 页</span>
          <Button
            variant="ghost"
            size="xs"
            disabled={isDrafts || !(isSent ? sentQuery : messagesQuery).data?.hasMore}
            onClick={() => setOffset(offset + PAGE_SIZE)}
          >
            下一页
            <ChevronRight className="h-3.5 w-3.5" />
          </Button>
        </div>
      </section>

      {/* PANE 3: Reading Viewport */}
      <article
        className={cn(
          'flex h-full min-h-0 min-w-0 flex-col bg-[#f8f9fb] dark:bg-[#06070a]',
          selectedRef ? 'flex' : 'hidden xl:flex',
        )}
      >
        {selectedRef && !isSent && <div className="flex shrink-0 items-center justify-between gap-2 border-b border-zinc-200 bg-white px-3 py-1.5 dark:border-white/[0.07] dark:bg-[#0c0e14] xl:hidden">
          <Button variant="ghost" size="sm" onClick={backToList}><ArrowLeft size={16} />返回列表</Button>
          <span className="truncate text-xs text-zinc-500">{selectedRef.mailboxId}</span>
        </div>}
        {!selectedRef ? (
          <div className="flex flex-1 items-center justify-center">
            <EmptyState
              icon={<MailOpen className="h-6 w-6" />}
              title="选择一封邮件开始阅读"
              description={isSent ? '选择一条发信记录，查看正文和投递结果。' : '支持跨多域名多邮箱按中文正文、主题、发件人与附件名检索，点击左侧列表即可安全阅读正文并导出附件或原始 .eml。'}
            />
          </div>
        ) : isSent ? (
          <SentDetail key={selectedRef.id} id={selectedRef.id} username={scope} onBack={backToList} onEdit={setDraft}
            onDeleted={() => { setSelectedRef(null); if (sentQuery.data?.items.length === 1) setOffset(Math.max(0, offset - PAGE_SIZE)) }} />
        ) : detailQuery.isPending ? (
          <div className="space-y-4 p-6">
            <Skeleton className="h-8 w-2/3" />
            <Skeleton className="h-14 w-full" />
            <Skeleton className="h-64 w-full" />
          </div>
        ) : detailQuery.isError || !detail ? (
          <div className="p-6">
            <Button variant="outline" size="xs" onClick={backToList} className="mb-4 hidden xl:inline-flex">
              <ArrowLeft className="h-3.5 w-3.5" />
              返回列表
            </Button>
            <div className="rounded-xl border border-rose-500/25 bg-rose-500/10 p-4 text-xs text-rose-700 dark:text-rose-300">
              无法读取邮件正文：{detailQuery.error?.message || '请稍后重试'}
            </div>
          </div>
        ) : (
          <>
            {/* Sticky Action Toolbar */}
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-zinc-200/80 bg-white/85 px-4 py-2.5 backdrop-blur-md dark:border-white/[0.07] dark:bg-[#0c0e14]/85">
              <div className="flex flex-wrap items-center gap-1.5">
                <Button size="xs" variant="outline" onClick={() => void openReply(detail)}><Reply size={14} />回复</Button>
                {(detail.toAddresses.length > 1 || detail.cc.length > 0) && <Button size="xs" variant="outline" onClick={() => void openReply(detail, true)}><ReplyAll size={14}/>全部回复</Button>}
                <Button size="xs" variant="outline" onClick={() => setDraft(quotedDraft(detail, false))}><Forward size={14} />转发</Button>
                <Button
                  variant="outline"
                  size="xs"
                  disabled={working}
                  onClick={() =>
                    void mutateMessage(detail,
                      { unread: !detail.unread },
                      detail.unread ? '已标为已读' : '已标为未读',
                    )
                  }
                >
                  {detail.unread ? <MailOpen className="h-3.5 w-3.5" /> : <Mail className="h-3.5 w-3.5" />}
                  {detail.unread ? '标为已读' : '标为未读'}
                </Button>
                <Button
                  variant="outline"
                  size="xs"
                  disabled={working}
                  onClick={() =>
                    void mutateMessage(detail, {
                      starred: !detail.starred,
                    })
                  }
                >
                  <Star
                    className={cn(
                      'h-3.5 w-3.5',
                      detail.starred && 'fill-amber-400 text-amber-400',
                    )}
                  />
                  {detail.starred ? '取消星标' : '加星标'}
                </Button>

                <span className="mx-1 h-4 w-px bg-zinc-200 dark:bg-white/[0.1]" />

                {!readerRoles.includes('archive') && (
                  <Button
                    variant="ghost"
                    size="xs"
                    disabled={working}
                    onClick={() =>
                      void mutateMessage(detail,
                        { folder: 'archive' },
                        '已移至归档',
                      )
                    }
                  >
                    <Archive className="h-3.5 w-3.5" />
                    归档
                  </Button>
                )}
                {!readerRoles.includes('junk') && (
                  <Button
                    variant="ghost"
                    size="xs"
                    disabled={working}
                    onClick={() =>
                      void mutateMessage(detail,
                        { folder: 'junk' },
                        '已移至垃圾邮件',
                      )
                    }
                  >
                    <ShieldAlert className="h-3.5 w-3.5" />
                    垃圾
                  </Button>
                )}
                {!readerRoles.includes('trash') ? (
                  <Button
                    variant="ghost"
                    size="xs"
                    disabled={working}
                    onClick={() =>
                      void mutateMessage(detail,
                        { folder: 'trash' },
                        '已移入回收站',
                      )
                    }
                    className="hover:text-rose-600 dark:hover:text-rose-400"
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                    删除
                  </Button>
                ) : (
                  <Button
                    variant="ghost"
                    size="xs"
                    disabled={working}
                    onClick={() =>
                      void mutateMessage(detail,
                        { folder: 'inbox' },
                        '已恢复到收件箱',
                      )
                    }
                  >
                    <Inbox className="h-3.5 w-3.5" />
                    移回收件箱
                  </Button>
                )}
              </div>

              <div className="flex items-center gap-1.5">
                {detail.html && (
                  <div className="inline-flex rounded-lg border border-zinc-200/85 bg-zinc-100/80 p-0.5 text-[11px] dark:border-white/[0.09] dark:bg-white/[0.04]">
                    <button
                      type="button"
                      onClick={() => setRichHtml(true)}
                      className={cn(
                        'rounded-md px-2 py-0.5 font-medium transition-all cursor-pointer',
                        richHtml
                          ? 'bg-white text-zinc-950 shadow-2xs dark:bg-white/[0.12] dark:text-white'
                          : 'text-zinc-500 dark:text-zinc-400',
                      )}
                    >
                      HTML
                    </button>
                    <button
                      type="button"
                      onClick={() => setRichHtml(false)}
                      className={cn(
                        'rounded-md px-2 py-0.5 font-medium transition-all cursor-pointer',
                        !richHtml
                          ? 'bg-white text-zinc-950 shadow-2xs dark:bg-white/[0.12] dark:text-white'
                          : 'text-zinc-500 dark:text-zinc-400',
                      )}
                    >
                      纯文本
                    </button>
                  </div>
                )}
                <a
                  href={`${messagePath(selectedRef.mailboxId, selectedRef.id)}/raw${downloadQuery}`}
                  download
                  className="inline-flex h-7 items-center gap-1 rounded-lg border border-zinc-200/90 bg-white px-2.5 text-xs font-medium text-zinc-700 transition-colors hover:border-zinc-300 hover:bg-zinc-50 dark:border-white/[0.1] dark:bg-white/[0.03] dark:text-zinc-200 dark:hover:bg-white/[0.07]"
                >
                  <Code2 className="h-3.5 w-3.5" />
                  .eml
                </a>
              </div>
            </div>

            {/* Scrollable Email Content */}
            <div key={keyOf(detail)} className="min-h-0 flex-1 overflow-y-auto p-5 lg:p-6">
              <div className="mx-auto max-w-4xl space-y-4">
                {/* Subject & Envelope Header Card */}
                <div className="rounded-2xl border border-zinc-200/85 bg-white p-5 shadow-[0_1px_2px_rgba(9,9,11,0.04)] dark:border-white/[0.08] dark:bg-[#0d0f14] dark:shadow-[inset_0_1px_0_rgba(255,255,255,0.03)]">
                  <div className="flex flex-wrap items-start justify-between gap-3">
                    <h1 className="text-lg font-bold leading-snug tracking-tight text-zinc-950 dark:text-white">
                      {detail.subject || '（无主题）'}
                    </h1>
                    <Badge variant="info" className="font-mono text-[11px]">
                      {detail.address}
                    </Badge>
                  </div>

                  <div className="mt-4 flex items-start gap-3 border-t border-zinc-100 pt-4 dark:border-white/[0.06]">
                    <div
                      className={cn(
                        'flex h-9 w-9 shrink-0 items-center justify-center rounded-full text-xs font-bold',
                        avatarStyle(parseSender(detail.from).email),
                      )}
                    >
                      {avatarInitial(detail.from)}
                    </div>
                    <div className="min-w-0 flex-1 space-y-1 text-xs">
                      <div className="flex flex-wrap items-baseline justify-between gap-2">
                        <div className="flex flex-wrap items-baseline gap-1.5">
                          <span className="font-semibold text-zinc-950 dark:text-zinc-100">
                            {parseSender(detail.from).name}
                          </span>
                          <span className="font-mono text-[11px] text-zinc-500 dark:text-zinc-400">
                            &lt;{parseSender(detail.from).email}&gt;
                          </span>
                        </div>
                        <span className="font-mono text-[11px] text-zinc-400 tabular-nums dark:text-zinc-500">
                          {formatFullDateTime(detail.receivedAt)}
                        </span>
                      </div>
                      <p className="text-zinc-500 dark:text-zinc-400">
                        <span className="mr-1.5 text-zinc-400 dark:text-zinc-500">收件人：</span>
                        <span className="font-mono text-[11px] text-zinc-700 break-all dark:text-zinc-300">
                          {detail.to || detail.address}
                        </span>
                      </p>
                      {!!detail.cc?.length && <p className="break-all text-zinc-500 dark:text-zinc-400">抄送 (Cc)：{detail.cc.join('、')}</p>}
                    </div>
                  </div>
                </div>

                {readerRoles.includes('junk') &&
                  <div className="flex items-center justify-between rounded-xl bg-amber-50 px-4 py-2 text-sm text-amber-900 dark:bg-amber-950 dark:text-amber-200">
                    此邮件位于垃圾箱
                    <Button size="xs" variant="outline" disabled={working} onClick={() => void mutateMessage(detail, { folder: 'inbox' }, '已移回收件箱')}>移回收件箱</Button>
                  </div>}
                <RelatedMessagesPanel message={detail} scope={scope} onEdit={setDraft}
                  onOpen={({ mailboxId, mailboxUid, id }) => setSelectedRef({ mailboxId, mailboxUid, id })} />
                {/* Message Body */}
                <div className="overflow-hidden rounded-2xl border border-zinc-200/85 bg-white shadow-[0_1px_2px_rgba(9,9,11,0.04)] dark:border-white/[0.08] dark:bg-[#0d0f14]">
                  {richHtml && detail.html ? (
                    <MailHtmlPreview key={keyOf(detail)} html={detail.html} />
                  ) : (
                    <pre className="whitespace-pre-wrap break-words p-5 font-sans text-sm leading-7 text-zinc-800 dark:text-zinc-200">
                      {detail.text || '（无文本正文）'}
                    </pre>
                  )}
                  {detail.truncated && (
                    <div className="flex items-center justify-between border-t border-amber-500/25 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-800 dark:text-amber-300">
                      <span>正文超过预览上限已截断，可下载原始 .eml 查看完整内容。</span>
                      <a
                        href={`${messagePath(selectedRef.mailboxId, selectedRef.id)}/raw${downloadQuery}`}
                        download
                        className="font-semibold underline"
                      >
                        下载 .eml
                      </a>
                    </div>
                  )}
                </div>

                {/* Attachments */}
                {detail.attachments && detail.attachments.length > 0 && (
                  <div className="rounded-2xl border border-zinc-200/85 bg-white p-4.5 shadow-[0_1px_2px_rgba(9,9,11,0.04)] dark:border-white/[0.08] dark:bg-[#0d0f14]">
                    <div className="mb-3 flex items-center gap-1.5 text-xs font-semibold text-zinc-800 dark:text-zinc-200">
                      <Paperclip className="h-3.5 w-3.5 text-zinc-400" />
                      附件（{detail.attachments.length}）
                    </div>
                    <AttachmentList files={detail.attachments} base={messagePath(detail.mailboxId, detail.id)} query={downloadQuery} />
                  </div>
                )}
              </div>
            </div>
          </>
        )}
      </article>
      <Modal open={help} onClose={()=>setHelp(false)} size="sm" title="键盘快捷键"><dl className="grid grid-cols-2 gap-2 text-sm">{Object.entries({'j / k':'下一封 / 上一封',x:'切换选择','Shift+A':'全选 / 取消本页',c:'写邮件',r:'回复',a:'全部回复',f:'转发',e:'归档','#':'移至回收站',s:'切换星标',u:'切换已读状态','?':'快捷键帮助'}).map(([key,label])=><div className="flex items-center gap-2" key={key}><dt><kbd className="rounded border px-1.5">{key}</kbd></dt><dd>{label}</dd></div>)}</dl></Modal>
      <ComposeDrawer sessionKey={user.sessionKey} open={draft !== null} initialDraft={draft ?? undefined} onClose={() => setDraft(null)}
        defaultMailbox={selectedBox} mailboxes={senderBoxes} isAdmin={user.admin} username={scope} />
    </div>
  )
}
