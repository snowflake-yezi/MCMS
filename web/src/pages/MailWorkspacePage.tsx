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
  Search,
  ShieldAlert,
  Star,
  Trash2,
  X,
} from 'lucide-react'
import { api } from '../api/client'
import { messagePath, useMailboxes } from '../api/queries'
import type { FolderId, MailboxItem, MessageDetail, MessageItem, MessagesResponse, User } from '../api/types'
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
  { id: 'starred', label: '星标邮件', icon: Star },
  { id: 'archive', label: '归档', icon: Archive },
  { id: 'junk', label: '垃圾邮件', icon: ShieldAlert },
  { id: 'trash', label: '回收站', icon: Trash2 },
  { id: 'all', label: '所有邮件', icon: Layers },
]

function buildSandboxedHtml(rawHtml: string): string {
  return (
    '<!doctype html><html><head><meta charset="utf-8">' +
    '<meta http-equiv="Content-Security-Policy" content="default-src \'none\'; style-src \'unsafe-inline\'; base-uri \'none\'; form-action \'none\'">' +
    '<style>html,body{margin:0;padding:16px;font-family:-apple-system,BlinkMacSystemFont,"PingFang SC","Microsoft YaHei UI",sans-serif;font-size:14px;line-height:1.65;color:#1e293b;background:#ffffff;word-break:break-word;}img{max-width:100%;height:auto;}a{color:#2563eb;}pre{white-space:pre-wrap;}</style>' +
    '</head><body>' +
    rawHtml +
    '</body></html>'
  )
}

export function MailWorkspacePage({ user }: { user: User }) {
  const cache = useQueryClient()
  const toast = useToast()
  const [searchParams, setSearchParams] = useSearchParams()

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
    const paramBox = searchParams.get('mailbox')
    const paramQ = searchParams.get('q')
    const paramMsg = searchParams.get('message')
    const paramFolder = searchParams.get('folder') as FolderId | null
    if (paramBox !== null && paramBox !== selectedBox) {
      setSelectedBox(paramBox)
      setOffset(0)
    }
    if (paramQ !== null && paramQ !== query) {
      setSearchInput(paramQ)
      setQuery(paramQ)
      setOffset(0)
    }
    if (paramFolder && folderDefs.some((d) => d.id === paramFolder) && paramFolder !== folder) {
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
    enabled: mailboxes.length > 0,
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
    enabled: !!selectedRef,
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
    if (!selectedRef) {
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
  }, [selectedRef, detailQuery.data, detailQuery.isError, detailQuery.isFetching])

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

  return (
    <div className="grid h-full min-h-0 grid-cols-1 md:grid-cols-[216px_minmax(0,1fr)] xl:grid-cols-[228px_360px_minmax(0,1fr)]">
      {/* PANE 1: Folders & Domain-Grouped Mailbox Rail */}
      <aside className="hidden h-full min-h-0 flex-col overflow-y-auto border-r border-slate-200/90 bg-slate-50/80 dark:border-slate-800 dark:bg-[#0c1220] md:flex">
        {/* Folders */}
        <div className="p-3">
          <p className="mb-1.5 px-2 text-[10px] font-semibold tracking-wider text-slate-400 uppercase">
            文件夹
          </p>
          <div className="space-y-0.5">
            {folderDefs.map((f) => {
              const Icon = f.icon
              const count = activeCounts[f.id]
              const active = folder === f.id
              return (
                <button
                  key={f.id}
                  type="button"
                  onClick={() => switchScope(selectedBox, f.id)}
                  className={cn(
                    'flex h-8 w-full items-center gap-2.5 rounded-lg px-2.5 text-xs font-medium transition-colors cursor-pointer',
                    active
                      ? 'bg-blue-600/10 text-blue-700 font-semibold dark:bg-blue-500/15 dark:text-blue-300'
                      : 'text-slate-600 hover:bg-slate-200/60 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800/70 dark:hover:text-slate-100',
                  )}
                >
                  <Icon className="h-3.5 w-3.5 shrink-0" />
                  <span className="flex-1 truncate text-left">{f.label}</span>
                  {count > 0 && (
                    <span
                      className={cn(
                        'rounded-full px-1.5 py-0.5 text-[10px] font-semibold tabular-nums',
                        f.id === 'inbox' && active
                          ? 'bg-blue-600 text-white'
                          : f.id === 'inbox'
                            ? 'bg-blue-100 text-blue-700 dark:bg-blue-500/20 dark:text-blue-300'
                            : 'text-slate-400',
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
        <div className="flex-1 border-t border-slate-200/80 p-3 dark:border-slate-800/80">
          <p className="mb-1.5 px-2 text-[10px] font-semibold tracking-wider text-slate-400 uppercase">
            邮箱范围 ({mailboxes.length})
          </p>
          <button
            type="button"
            onClick={() => switchScope('', folder)}
            className={cn(
              'mb-2 flex h-8 w-full items-center gap-2 rounded-lg px-2.5 text-xs font-medium transition-colors cursor-pointer',
              selectedBox === ''
                ? 'bg-slate-900 text-white dark:bg-slate-100 dark:text-slate-900'
                : 'text-slate-700 hover:bg-slate-200/60 dark:text-slate-300 dark:hover:bg-slate-800/70',
            )}
          >
            <Globe className="h-3.5 w-3.5 shrink-0" />
            <span className="flex-1 truncate text-left">全部已授权邮箱</span>
            {(summary?.unread ?? 0) > 0 && (
              <span className="rounded-full bg-blue-500/25 px-1.5 py-0.5 text-[10px] font-semibold tabular-nums">
                {summary?.unread}
              </span>
            )}
          </button>

          <div className="space-y-3">
            {groupedMailboxes.map(([domName, boxes]) => (
              <div key={domName}>
                <p className="mb-1 truncate px-2 font-mono text-[10px] font-semibold text-slate-400">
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
                          'flex h-7 w-full items-center gap-2 rounded-md px-2 text-xs transition-colors cursor-pointer',
                          active
                            ? 'bg-blue-600/12 font-semibold text-blue-700 dark:bg-blue-500/20 dark:text-blue-300'
                            : 'text-slate-600 hover:bg-slate-200/60 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800/60 dark:hover:text-slate-100',
                        )}
                      >
                        <Mail className="h-3 w-3 shrink-0 opacity-65" />
                        <span className="flex-1 truncate text-left font-mono text-[11px]">
                          {local}
                        </span>
                        {(box.unreadCount ?? 0) > 0 && (
                          <span className="rounded-full bg-blue-100 px-1.5 text-[10px] font-semibold text-blue-700 tabular-nums dark:bg-blue-500/20 dark:text-blue-300">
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
          'flex h-full min-h-0 flex-col border-r border-slate-200/90 bg-white dark:border-slate-800 dark:bg-[#111827]',
          selectedRef ? 'hidden xl:flex' : 'flex',
        )}
      >
        {/* Sticky Search & Filter Header */}
        <div className="space-y-2.5 border-b border-slate-200/80 p-3 dark:border-slate-800">
          {/* Mobile Mailbox & Folder selectors */}
          <div className="flex gap-2 md:hidden">
            <select
              value={selectedBox}
              onChange={(e) => switchScope(e.target.value, folder)}
              className="h-8 flex-1 rounded-lg border border-slate-200 bg-slate-50 px-2 font-mono text-xs dark:border-slate-700 dark:bg-slate-900"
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
              className="h-8 rounded-lg border border-slate-200 bg-slate-50 px-2 text-xs dark:border-slate-700 dark:bg-slate-900"
            >
              {folderDefs.map((f) => (
                <option key={f.id} value={f.id}>
                  {f.label}
                </option>
              ))}
            </select>
          </div>

          <form onSubmit={submitSearch} className="flex items-center gap-1.5">
            <div className="relative flex-1">
              <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-slate-400" />
              <input
                type="text"
                value={searchInput}
                onChange={(e) => setSearchInput(e.target.value)}
                placeholder="搜主题、正文、发件人或附件…"
                className="h-8 w-full rounded-lg border border-slate-200 bg-slate-50 pr-7 pl-8 text-xs text-slate-900 placeholder:text-slate-400 focus:border-blue-500 focus:bg-white focus:outline-none focus:ring-2 focus:ring-blue-500/20 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
              />
              {(searchInput || query) && (
                <button
                  type="button"
                  onClick={clearSearch}
                  aria-label="清空搜索"
                  className="absolute top-1/2 right-2 -translate-y-1/2 text-slate-400 hover:text-slate-700 dark:hover:text-slate-200 cursor-pointer"
                >
                  <X className="h-3.5 w-3.5" />
                </button>
              )}
            </div>
            <Button
              variant="outline"
              size="icon"
              onClick={() => void messagesQuery.refetch()}
              title="刷新邮件列表"
              aria-label="刷新邮件列表"
            >
              <RefreshCw
                className={cn('h-3.5 w-3.5', messagesQuery.isFetching && 'animate-spin')}
              />
            </Button>
          </form>

          {/* Filter Chips */}
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5">
              <button
                type="button"
                onClick={() => {
                  setUnreadOnly((v) => !v)
                  setOffset(0)
                }}
                className={cn(
                  'h-6 rounded-full px-2.5 text-[11px] font-medium transition-colors cursor-pointer',
                  unreadOnly
                    ? 'bg-blue-600 text-white'
                    : 'bg-slate-100 text-slate-600 hover:bg-slate-200/80 dark:bg-slate-800 dark:text-slate-300',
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
                  'inline-flex h-6 items-center gap-1 rounded-full px-2.5 text-[11px] font-medium transition-colors cursor-pointer',
                  attachmentsOnly
                    ? 'bg-blue-600 text-white'
                    : 'bg-slate-100 text-slate-600 hover:bg-slate-200/80 dark:bg-slate-800 dark:text-slate-300',
                )}
              >
                <Paperclip className="h-3 w-3" />
                含附件
              </button>
            </div>
            <span className="truncate font-mono text-[10px] text-slate-400">
              {selectedBox || '全部邮箱'}
            </span>
          </div>
        </div>

        {/* Scrollable List */}
        <div className="min-h-0 flex-1 overflow-y-auto divide-y divide-slate-100 dark:divide-slate-800/80">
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
          ) : messagesQuery.isPending ? (
            <div className="space-y-3 p-3.5">
              {[0, 1, 2, 3, 4, 5].map((i) => (
                <div key={i} className="space-y-1.5">
                  <Skeleton className="h-3.5 w-32" />
                  <Skeleton className="h-4 w-56" />
                  <Skeleton className="h-3 w-full" />
                </div>
              ))}
            </div>
          ) : messagesQuery.isError ? (
            <div className="p-5 text-center text-xs text-rose-600 dark:text-rose-400">
              {messagesQuery.error.message}
            </div>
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
            items.map((item: MessageItem) => {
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
                    'group relative flex gap-3 px-3.5 py-3 transition-colors cursor-pointer outline-none focus-visible:bg-blue-50/70',
                    isSelected
                      ? 'bg-blue-50/80 shadow-[inset_3px_0_0_#2563eb] dark:bg-blue-500/15'
                      : 'hover:bg-slate-50 dark:hover:bg-slate-800/40',
                  )}
                >
                  {item.unread && !isSelected && (
                    <span className="absolute top-3 bottom-3 left-0.5 w-1 rounded-r bg-blue-600" />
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
                            ? 'font-bold text-slate-900 dark:text-white'
                            : 'font-medium text-slate-700 dark:text-slate-300',
                        )}
                      >
                        {sender.name}
                      </span>
                      <span className="shrink-0 text-[11px] text-slate-400 tabular-nums">
                        {formatRelativeTime(item.receivedAt)}
                      </span>
                    </div>
                    <p
                      className={cn(
                        'mt-0.5 truncate text-[13px]',
                        item.unread
                          ? 'font-semibold text-slate-900 dark:text-white'
                          : 'text-slate-700 dark:text-slate-200',
                      )}
                    >
                      {item.subject || '（无主题）'}
                    </p>
                    <p className="mt-0.5 truncate text-xs text-slate-500 dark:text-slate-400">
                      {item.snippet || '（无正文预览）'}
                    </p>
                    <div className="mt-1.5 flex items-center justify-between gap-2">
                      <div className="flex min-w-0 items-center gap-1.5">
                        {!selectedBox && (
                          <span className="max-w-[180px] truncate rounded bg-slate-100 px-1.5 py-0.5 font-mono text-[10px] text-slate-600 dark:bg-slate-800 dark:text-slate-300">
                            {item.address}
                          </span>
                        )}
                        {item.hasAttachments && (
                          <Paperclip className="h-3 w-3 shrink-0 text-slate-400" />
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
                            : 'text-slate-300 opacity-0 hover:text-amber-400 group-hover:opacity-100 dark:text-slate-600',
                        )}
                      >
                        <Star className={cn('h-3.5 w-3.5', item.starred && 'fill-amber-400')} />
                      </button>
                    </div>
                  </div>
                </div>
              )
            })
          )}
        </div>

        {/* Sticky Pagination Footer */}
        <div className="flex items-center justify-between border-t border-slate-200/80 bg-slate-50/70 px-3.5 py-2 text-xs text-slate-500 dark:border-slate-800 dark:bg-slate-900/50 dark:text-slate-400">
          <Button
            variant="ghost"
            size="xs"
            disabled={offset === 0}
            onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))}
          >
            <ChevronLeft className="h-3.5 w-3.5" />
            上一页
          </Button>
          <span className="tabular-nums">第 {Math.floor(offset / PAGE_SIZE) + 1} 页</span>
          <Button
            variant="ghost"
            size="xs"
            disabled={!messagesQuery.data?.hasMore}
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
          'flex h-full min-h-0 flex-col bg-slate-50/40 dark:bg-[#0b101d]',
          selectedRef ? 'flex' : 'hidden xl:flex',
        )}
      >
        {!selectedRef ? (
          <div className="flex flex-1 items-center justify-center">
            <EmptyState
              icon={<MailOpen className="h-6 w-6" />}
              title="选择一封邮件开始阅读"
              description="支持跨多域名多邮箱按中文正文、主题、发件人与附件名检索，点击左侧列表即可安全阅读正文并导出附件或原始 .eml。"
            />
          </div>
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
            <div className="rounded-xl border border-rose-200 bg-rose-50 p-4 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300">
              无法读取邮件正文：{detailQuery.error?.message || '请稍后重试'}
            </div>
          </div>
        ) : (
          <>
            {/* Sticky Action Toolbar */}
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-200/90 bg-white px-4 py-2.5 dark:border-slate-800 dark:bg-[#111827]">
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

                <span className="mx-1 h-4 w-px bg-slate-200 dark:bg-slate-700" />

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
                  <div className="inline-flex rounded-lg border border-slate-200 bg-slate-100 p-0.5 text-[11px] dark:border-slate-700 dark:bg-slate-800">
                    <button
                      type="button"
                      onClick={() => setRichHtml(true)}
                      className={cn(
                        'rounded-md px-2 py-0.5 font-medium transition-colors cursor-pointer',
                        richHtml
                          ? 'bg-white text-slate-900 shadow-2xs dark:bg-slate-700 dark:text-white'
                          : 'text-slate-500 dark:text-slate-400',
                      )}
                    >
                      HTML
                    </button>
                    <button
                      type="button"
                      onClick={() => setRichHtml(false)}
                      className={cn(
                        'rounded-md px-2 py-0.5 font-medium transition-colors cursor-pointer',
                        !richHtml
                          ? 'bg-white text-slate-900 shadow-2xs dark:bg-slate-700 dark:text-white'
                          : 'text-slate-500 dark:text-slate-400',
                      )}
                    >
                      纯文本
                    </button>
                  </div>
                )}
                <a
                  href={`${messagePath(selectedRef.mailboxId, selectedRef.id)}/raw`}
                  download
                  className="inline-flex h-7 items-center gap-1 rounded-md border border-slate-200 bg-white px-2.5 text-xs font-medium text-slate-700 transition-colors hover:bg-slate-50 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200 dark:hover:bg-slate-800"
                >
                  <Code2 className="h-3.5 w-3.5" />
                  .eml
                </a>
              </div>
            </div>

            {/* Scrollable Email Content */}
            <div className="min-h-0 flex-1 overflow-y-auto p-5 lg:p-6">
              <div className="mx-auto max-w-4xl space-y-5">
                {/* Subject & Envelope Header Card */}
                <div className="rounded-xl border border-slate-200/90 bg-white p-5 shadow-2xs dark:border-slate-800 dark:bg-[#111827]">
                  <div className="flex flex-wrap items-start justify-between gap-3">
                    <h1 className="text-lg font-bold leading-snug text-slate-900 dark:text-white">
                      {detail.subject || '（无主题）'}
                    </h1>
                    <Badge variant="info" className="font-mono text-[11px]">
                      {detail.address}
                    </Badge>
                  </div>

                  <div className="mt-4 flex items-start gap-3 border-t border-slate-100 pt-4 dark:border-slate-800">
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
                          <span className="font-semibold text-slate-900 dark:text-slate-100">
                            {parseSender(detail.from).name}
                          </span>
                          <span className="font-mono text-[11px] text-slate-500 dark:text-slate-400">
                            &lt;{parseSender(detail.from).email}&gt;
                          </span>
                        </div>
                        <span className="font-mono text-[11px] text-slate-400 tabular-nums">
                          {formatFullDateTime(detail.receivedAt)}
                        </span>
                      </div>
                      <p className="text-slate-500 dark:text-slate-400">
                        <span className="mr-1.5 text-slate-400">收件人：</span>
                        <span className="font-mono text-[11px] text-slate-700 dark:text-slate-300 break-all">
                          {detail.to || detail.address}
                        </span>
                      </p>
                    </div>
                  </div>
                </div>

                {/* Message Body */}
                <div className="overflow-hidden rounded-xl border border-slate-200/90 bg-white shadow-2xs dark:border-slate-800 dark:bg-[#111827]">
                  {richHtml && detail.html ? (
                    <iframe
                      title="安全沙箱邮件正文"
                      sandbox=""
                      referrerPolicy="no-referrer"
                      srcDoc={buildSandboxedHtml(detail.html)}
                      className="block h-[540px] w-full border-0 bg-white"
                    />
                  ) : (
                    <pre className="whitespace-pre-wrap break-words p-5 font-sans text-sm leading-7 text-slate-800 dark:text-slate-200">
                      {detail.text || '（无文本正文）'}
                    </pre>
                  )}
                  {detail.truncated && (
                    <div className="flex items-center justify-between border-t border-amber-200/80 bg-amber-50/70 px-4 py-2.5 text-xs text-amber-800 dark:border-amber-500/25 dark:bg-amber-500/10 dark:text-amber-300">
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
                  <div className="rounded-xl border border-slate-200/90 bg-white p-4 shadow-2xs dark:border-slate-800 dark:bg-[#111827]">
                    <div className="mb-3 flex items-center gap-1.5 text-xs font-semibold text-slate-800 dark:text-slate-200">
                      <Paperclip className="h-3.5 w-3.5 text-slate-400" />
                      附件（{detail.attachments.length}）
                    </div>
                    <div className="grid gap-2.5 sm:grid-cols-2">
                      {detail.attachments.map((file) => (
                        <a
                          key={file.id}
                          href={`${messagePath(selectedRef.mailboxId, selectedRef.id)}/attachments/${encodeURIComponent(file.id)}`}
                          download
                          className="group flex items-center gap-3 rounded-lg border border-slate-200/80 bg-slate-50/70 px-3.5 py-2.5 transition-colors hover:border-blue-300 hover:bg-blue-50/50 dark:border-slate-800 dark:bg-slate-900/50 dark:hover:border-blue-500/40"
                        >
                          <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-white text-blue-600 shadow-2xs ring-1 ring-slate-200/80 dark:bg-slate-800 dark:text-blue-400 dark:ring-slate-700">
                            <FileText className="h-4 w-4" />
                          </div>
                          <div className="min-w-0 flex-1">
                            <p className="truncate text-xs font-semibold text-slate-900 group-hover:text-blue-700 dark:text-slate-100 dark:group-hover:text-blue-300">
                              {file.name || '未命名附件'}
                            </p>
                            <p className="font-mono text-[11px] text-slate-400 tabular-nums">
                              {formatBytes(file.size)}
                            </p>
                          </div>
                          <Download className="h-4 w-4 shrink-0 text-slate-400 group-hover:text-blue-600" />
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
    </div>
  )
}
