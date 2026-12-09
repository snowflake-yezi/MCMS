import { replyFields } from '../lib/mailDraft'
import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import {
  Archive,
  ArrowLeft,
  ChevronLeft,
  ChevronRight,
  Code2,
  Download,
  FileText,
  Globe,
  Inbox,
  Layers,
  Mail,
  MailOpen,
  Paperclip,
  RefreshCw,
  Reply,
  Forward,
  Send,
  PencilLine,
  Search,
  ShieldAlert,
  Star,
  Trash2,
  X,
} from 'lucide-react'
import { api } from '../api/client'
import { messagePath, useMailboxes, useSentCount, useSentMessages } from '../api/queries'
import type { FolderId, MailboxItem, MessageDetail, MessageItem, MessagesResponse, User } from '../api/types'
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
  formatBytes,
  formatFullDateTime,
  formatRelativeTime,
  parseSender,
} from '../lib/format'

const PAGE_SIZE = 30

const folderDefs: { id: FolderId; label: string; icon: typeof Inbox }[] = [
  { id: 'inbox', label: '收件箱', icon: Inbox },
  { id: 'sent', label: '已发送', icon: Send },
  { id: 'starred', label: '星标邮件', icon: Star },
  { id: 'archive', label: '归档', icon: Archive },
  { id: 'junk', label: '垃圾邮件', icon: ShieldAlert },
  { id: 'trash', label: '回收站', icon: Trash2 },
  { id: 'all', label: '所有邮件', icon: Layers },
]

function quotedDraft(detail: MessageDetail, reply: boolean, mailbox?: MailboxItem): ComposeDraft {
  const subject = detail.subject || ''
  const hasPrefix = (reply ? /^re:/i : /^fwd?:/i).test(subject)
  return {
    ...(reply ? replyFields(detail, mailbox, parseSender(detail.from).email) : { to: [] }),
    modeLabel: reply ? '回复邮件' : '转发邮件',
    fromMailbox: detail.mailboxId,
    subject: hasPrefix ? subject : `${reply ? 'Re' : 'Fwd'}: ${subject}`,
    text: `\n\n--- ${reply ? '原始邮件' : '转发邮件'} ---\n发件人：${detail.from}\n时间：${formatFullDateTime(detail.receivedAt)}\n主题：${subject}\n\n${detail.text || detail.snippet || ''}`,
  }
}

export function MailWorkspacePage({ user }: { user: User }) {
  const cache = useQueryClient()
  const toast = useToast()
  const [searchParams, setSearchParams] = useSearchParams()

  const [draft, setDraft] = useState<ComposeDraft | null>(null)
  const [selectedBox, setSelectedBox] = useState(() => searchParams.get('mailbox') || '')
  const [folder, setFolder] = useState<FolderId>(() => {
    const f = searchParams.get('folder') as FolderId | null
    return f && folderDefs.some((d) => d.id === f) ? f : 'inbox'
  })
  const [searchInput, setSearchInput] = useState(() => searchParams.get('q') || '')
  const [query, setQuery] = useState(() => searchParams.get('q') || '')
  const [unreadOnly, setUnreadOnly] = useState(() => searchParams.get('unread') === '1')
  const [attachmentsOnly, setAttachmentsOnly] = useState(false)
  const [offset, setOffset] = useState(0)

  const [selectedRef, setSelectedRef] = useState<{ mailboxId: string; id: string } | null>(() => {
    const m = searchParams.get('mailbox')
    const id = searchParams.get('message')
    return m && id ? { mailboxId: m, id } : null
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
      setSelectedRef({ mailboxId: paramBox, id: paramMsg })
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [searchParams])

  const boxesQuery = useMailboxes(user.name, true)
  const mailboxes = boxesQuery.data?.mailboxes ?? []
  const summary = boxesQuery.data?.summary

  // Group mailboxes by domain for clean tree in Pane 1
  const groupedMailboxes = useMemo(() => {
    const map = new Map<string, MailboxItem[]>()
    for (const box of mailboxes) {
      const dom = box.domain || box.address.split('@').at(-1) || '其他'
      const arr = map.get(dom) || []
      arr.push(box)
      map.set(dom, arr)
    }
    return Array.from(map.entries()).sort(([a], [b]) => a.localeCompare(b))
  }, [mailboxes])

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

  const isSent = folder === 'sent'
  const sentCountQuery = useSentCount(user.name, selectedBox, mailboxes.length > 0)
  const sentQuery = useSentMessages(user.name, selectedBox, query, offset, PAGE_SIZE, isSent && mailboxes.length > 0)
  const messagesQuery = useQuery({
    queryKey: [
      'messages',
      user.name,
      selectedBox,
      folder,
      query,
      unreadOnly,
      attachmentsOnly,
      offset,
    ],
    enabled: !isSent && mailboxes.length > 0,
    refetchInterval: 8_000,
    queryFn: ({ signal }) => {
      const params = new URLSearchParams({
        mailbox: selectedBox,
        folder,
        q: query,
        offset: String(offset),
        limit: String(PAGE_SIZE),
      })
      if (unreadOnly) params.set('unread', 'true')
      if (attachmentsOnly) params.set('attachments', 'true')
      return api<MessagesResponse>(`/api/v1/messages?${params}`, 'GET', undefined, signal)
    },
  })

  const detailQuery = useQuery({
    queryKey: ['mail', user.name, selectedRef?.mailboxId, selectedRef?.id],
    enabled: !isSent && !!selectedRef,
    queryFn: ({ signal }) =>
      api<MessageDetail>(
        messagePath(selectedRef!.mailboxId, selectedRef!.id),
        'GET',
        undefined,
        signal,
      ),
  })

  async function mutateMessage(
    mailboxId: string,
    id: string,
    payload: { unread?: boolean; starred?: boolean; folder?: string },
    toastMsg?: string,
  ) {
    setWorking(true)
    try {
      await api(messagePath(mailboxId, id), 'PATCH', payload)
      await Promise.all([
        cache.invalidateQueries({ queryKey: ['messages', user.name] }),
        cache.invalidateQueries({ queryKey: ['mail', user.name, mailboxId, id] }),
        cache.invalidateQueries({ queryKey: ['boxes', user.name] }),
        cache.invalidateQueries({ queryKey: ['overview', user.name] }),
      ])
      if ('folder' in payload && selectedRef?.id === id && selectedRef?.mailboxId === mailboxId) {
        setSelectedRef(null)
      }
      if (toastMsg) toast.success(toastMsg)
    } catch (err) {
      toast.error('操作失败', err instanceof Error ? err.message : '请稍后重试')
    } finally {
      setWorking(false)
    }
  }

  // Auto mark read when opened
  useEffect(() => {
    if (isSent || !selectedRef) {
      markedReadRef.current = ''
      return
    }
    if (!detailQuery.data || detailQuery.isError || detailQuery.isFetching) return
    const key = `${selectedRef.mailboxId}:${selectedRef.id}`
    if (markedReadRef.current === key) return
    markedReadRef.current = key
    if (detailQuery.data.unread) {
      void mutateMessage(selectedRef.mailboxId, selectedRef.id, { unread: false })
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
  const listQuery = isSent ? sentQuery : messagesQuery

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
              const count = f.id === 'sent' ? sentCountQuery.data?.total ?? 0 : activeCounts[f.id]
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
        <div className="flex-1 border-t border-zinc-200/80 p-3 dark:border-white/[0.06]">
          <p className="mb-1.5 px-2.5 text-[10.5px] font-semibold tracking-wider text-zinc-400 uppercase dark:text-zinc-500">
            邮箱范围 ({mailboxes.length})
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

          <div className="space-y-3">
            {groupedMailboxes.map(([domName, boxes]) => (
              <div key={domName}>
                <p className="mb-1 truncate px-2.5 font-mono text-[10px] font-semibold text-zinc-400 dark:text-zinc-500">
                  {domName}
                </p>
                <div className="space-y-0.5">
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
                </div>
              </div>
            ))}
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
              onChange={(e) => switchScope(e.target.value, folder)}
              className="h-8 min-w-0 flex-1 rounded-lg border border-zinc-200 bg-zinc-50 px-2 font-mono text-xs dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            >
              <option value="">全部邮箱</option>
              {mailboxes.map((b) => (
                <option key={b.id} value={b.id}>
                  {b.address}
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
              onClick={() => { void listQuery.refetch(); if (isSent) void sentCountQuery.refetch() }}
              title="刷新邮件列表"
              aria-label="刷新邮件列表"
              className="h-8.5 w-8.5"
            >
              <RefreshCw
                className={cn('h-3.5 w-3.5', listQuery.isFetching && 'animate-spin')}
              />
            </Button>
          </form>

          {/* Filter Chips */}
          <div className="flex items-center justify-between gap-2">
            {isSent ? <Badge>全部发信记录</Badge> : <div className="flex items-center gap-1.5">
              <button
                type="button"
                onClick={() => {
                  setUnreadOnly((v) => !v)
                  setOffset(0)
                }}
                className={cn(
                  'h-6 rounded-full border px-2.5 text-[11px] font-medium transition-all cursor-pointer',
                  unreadOnly
                    ? 'border-indigo-500/80 bg-indigo-600 text-white dark:bg-indigo-500'
                    : 'border-zinc-200/80 bg-zinc-50 text-zinc-600 hover:border-zinc-300 hover:bg-zinc-100 dark:border-white/[0.08] dark:bg-white/[0.03] dark:text-zinc-300 dark:hover:bg-white/[0.07]',
                )}
              >
                仅未读
              </button>
              <button
                type="button"
                onClick={() => {
                  setAttachmentsOnly((v) => !v)
                  setOffset(0)
                }}
                className={cn(
                  'inline-flex h-6 items-center gap-1 rounded-full border px-2.5 text-[11px] font-medium transition-all cursor-pointer',
                  attachmentsOnly
                    ? 'border-indigo-500/80 bg-indigo-600 text-white dark:bg-indigo-500'
                    : 'border-zinc-200/80 bg-zinc-50 text-zinc-600 hover:border-zinc-300 hover:bg-zinc-100 dark:border-white/[0.08] dark:bg-white/[0.03] dark:text-zinc-300 dark:hover:bg-white/[0.07]',
                )}
              >
                <Paperclip className="h-3 w-3" />
                含附件
              </button>
            </div>}
            <span className="truncate font-mono text-[10px] text-zinc-400 dark:text-zinc-500">
              {selectedBox || '全部邮箱'}
            </span>
          </div>
        </div>

        {/* Scrollable List */}
        <div className="min-h-0 flex-1 overflow-y-auto p-1.5">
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
                    key={`${item.mailboxId}:${item.id}`}
                    role="button"
                    tabIndex={0}
                    onClick={() => setSelectedRef({ mailboxId: item.mailboxId, id: item.id })}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter' || e.key === ' ') {
                        e.preventDefault()
                        setSelectedRef({ mailboxId: item.mailboxId, id: item.id })
                      }
                    }}
                    className={cn(
                      'group relative flex gap-3 rounded-xl px-3 py-2.5 transition-all cursor-pointer outline-none focus-visible:ring-2 focus-visible:ring-indigo-500/40',
                      isSelected
                        ? 'bg-indigo-500/[0.09] ring-1 ring-indigo-500/25 dark:bg-indigo-500/15 dark:ring-indigo-400/30'
                        : 'hover:bg-zinc-100/75 dark:hover:bg-white/[0.035]',
                    )}
                  >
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
                        {item.subject || '（无主题）'}
                      </p>
                      <p className="mt-0.5 truncate text-xs text-zinc-500 dark:text-zinc-400">
                        {item.snippet || '（无正文预览）'}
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
                          onClick={(e) => {
                            e.stopPropagation()
                            void mutateMessage(item.mailboxId, item.id, { starred: !item.starred })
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
            disabled={!listQuery.data?.hasMore}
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
          'flex h-full min-h-0 flex-col bg-[#f8f9fb] dark:bg-[#06070a]',
          selectedRef ? 'flex' : 'hidden xl:flex',
        )}
      >
        {!selectedRef ? (
          <div className="flex flex-1 items-center justify-center">
            <EmptyState
              icon={<MailOpen className="h-6 w-6" />}
              title="选择一封邮件开始阅读"
              description={isSent ? '选择一条发信记录，查看正文和投递结果。' : '支持跨多域名多邮箱按中文正文、主题、发件人与附件名检索，点击左侧列表即可安全阅读正文并导出附件或原始 .eml。'}
            />
          </div>
        ) : isSent ? (
          <SentDetail key={selectedRef.id} id={selectedRef.id} username={user.name} onBack={() => setSelectedRef(null)} onEdit={setDraft}
            onDeleted={() => { setSelectedRef(null); if (sentQuery.data?.items.length === 1) setOffset(Math.max(0, offset - PAGE_SIZE)) }} />
        ) : detailQuery.isPending ? (
          <div className="space-y-4 p-6">
            <Skeleton className="h-8 w-2/3" />
            <Skeleton className="h-14 w-full" />
            <Skeleton className="h-64 w-full" />
          </div>
        ) : detailQuery.isError || !detail ? (
          <div className="p-6">
            <Button variant="outline" size="xs" onClick={() => setSelectedRef(null)} className="mb-4">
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
                <Button
                  variant="ghost"
                  size="xs"
                  onClick={() => setSelectedRef(null)}
                  className="xl:hidden"
                >
                  <ArrowLeft className="h-3.5 w-3.5" />
                  列表
                </Button>
                <Button size="xs" variant="outline" onClick={() => setDraft(quotedDraft(detail, true, mailboxes.find(box => box.id === detail.mailboxId)))}><Reply size={14} />回复</Button>
                <Button size="xs" variant="outline" onClick={() => setDraft(quotedDraft(detail, false))}><Forward size={14} />转发</Button>
                <Button
                  variant="outline"
                  size="xs"
                  disabled={working}
                  onClick={() =>
                    void mutateMessage(
                      selectedRef.mailboxId,
                      selectedRef.id,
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
                    void mutateMessage(selectedRef.mailboxId, selectedRef.id, {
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

                {folder !== 'archive' && (
                  <Button
                    variant="ghost"
                    size="xs"
                    disabled={working}
                    onClick={() =>
                      void mutateMessage(
                        selectedRef.mailboxId,
                        selectedRef.id,
                        { folder: 'archive' },
                        '已移至归档',
                      )
                    }
                  >
                    <Archive className="h-3.5 w-3.5" />
                    归档
                  </Button>
                )}
                {folder !== 'junk' && (
                  <Button
                    variant="ghost"
                    size="xs"
                    disabled={working}
                    onClick={() =>
                      void mutateMessage(
                        selectedRef.mailboxId,
                        selectedRef.id,
                        { folder: 'junk' },
                        '已移至垃圾邮件',
                      )
                    }
                  >
                    <ShieldAlert className="h-3.5 w-3.5" />
                    垃圾
                  </Button>
                )}
                {folder !== 'trash' ? (
                  <Button
                    variant="ghost"
                    size="xs"
                    disabled={working}
                    onClick={() =>
                      void mutateMessage(
                        selectedRef.mailboxId,
                        selectedRef.id,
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
                      void mutateMessage(
                        selectedRef.mailboxId,
                        selectedRef.id,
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
                  href={`${messagePath(selectedRef.mailboxId, selectedRef.id)}/raw`}
                  download
                  className="inline-flex h-7 items-center gap-1 rounded-lg border border-zinc-200/90 bg-white px-2.5 text-xs font-medium text-zinc-700 transition-colors hover:border-zinc-300 hover:bg-zinc-50 dark:border-white/[0.1] dark:bg-white/[0.03] dark:text-zinc-200 dark:hover:bg-white/[0.07]"
                >
                  <Code2 className="h-3.5 w-3.5" />
                  .eml
                </a>
              </div>
            </div>

            {/* Scrollable Email Content */}
            <div className="min-h-0 flex-1 overflow-y-auto p-5 lg:p-6">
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
                    </div>
                  </div>
                </div>

                {/* Message Body */}
                <div className="overflow-hidden rounded-2xl border border-zinc-200/85 bg-white shadow-[0_1px_2px_rgba(9,9,11,0.04)] dark:border-white/[0.08] dark:bg-[#0d0f14]">
                  {richHtml && detail.html ? (
                    <MailHtmlPreview html={detail.html} />
                  ) : (
                    <pre className="whitespace-pre-wrap break-words p-5 font-sans text-sm leading-7 text-zinc-800 dark:text-zinc-200">
                      {detail.text || '（无文本正文）'}
                    </pre>
                  )}
                  {detail.truncated && (
                    <div className="flex items-center justify-between border-t border-amber-500/25 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-800 dark:text-amber-300">
                      <span>正文超过预览上限已截断，可下载原始 .eml 查看完整内容。</span>
                      <a
                        href={`${messagePath(selectedRef.mailboxId, selectedRef.id)}/raw`}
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
                    <div className="grid gap-2.5 sm:grid-cols-2">
                      {detail.attachments.map((file) => (
                        <a
                          key={file.id}
                          href={`${messagePath(selectedRef.mailboxId, selectedRef.id)}/attachments/${encodeURIComponent(file.id)}`}
                          download
                          className="group flex items-center gap-3 rounded-xl border border-zinc-200/80 bg-zinc-50/70 px-3.5 py-2.5 transition-all hover:border-indigo-500/40 hover:bg-indigo-500/[0.05] dark:border-white/[0.07] dark:bg-white/[0.02] dark:hover:border-indigo-400/40 dark:hover:bg-indigo-500/[0.08]"
                        >
                          <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-zinc-200/80 bg-white text-indigo-600 shadow-2xs dark:border-white/[0.09] dark:bg-white/[0.05] dark:text-indigo-400">
                            <FileText className="h-4 w-4" />
                          </div>
                          <div className="min-w-0 flex-1">
                            <p className="truncate text-xs font-semibold text-zinc-900 group-hover:text-indigo-700 dark:text-zinc-100 dark:group-hover:text-indigo-300">
                              {file.name || '未命名附件'}
                            </p>
                            <p className="font-mono text-[11px] text-zinc-400 tabular-nums dark:text-zinc-500">
                              {formatBytes(file.size)}
                            </p>
                          </div>
                          <Download className="h-4 w-4 shrink-0 text-zinc-400 transition-colors group-hover:text-indigo-600 dark:group-hover:text-indigo-400" />
                        </a>
                      ))}
                    </div>
                  </div>
                )}
              </div>
            </div>
          </>
        )}
      </article>
      <ComposeDrawer open={draft !== null} initialDraft={draft ?? undefined} onClose={() => setDraft(null)}
        defaultMailbox={selectedBox} mailboxes={mailboxes} isAdmin={user.admin} username={user.name} />
    </div>
  )
}
