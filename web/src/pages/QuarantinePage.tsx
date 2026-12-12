import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import {
  CheckSquare,
  Inbox,
  MailOpen,
  Paperclip,
  RefreshCw,
  RotateCcw,
  Search,
  ShieldAlert,
  ShieldCheck,
  Square,
  Trash2,
} from 'lucide-react'
import { api } from '../api/client'
import { useMailboxes, useQuarantine } from '../api/queries'
import type { MessageItem } from '../api/types'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Card } from '../components/ui/Card'
import { EmptyState, Skeleton } from '../components/ui/EmptyState'
import { ConfirmDialog } from '../components/ui/Modal'
import { PageHeader } from '../components/ui/PageHeader'
import { useToast } from '../components/ui/Toast'
import { formatRelativeTime, parseSender } from '../lib/format'

type QuarantineResult = {
  released?: number
  deleted?: number
  skipped: number
  failed: number
  indexPending?: number
  failedItems: { mailboxId: string; emailId: string; reason: string }[]
}

function itemKey(m: MessageItem) {
  return JSON.stringify([m.mailboxId, m.mailboxUid, m.id])
}

export function QuarantinePage({ username, allowedDomains }: { username: string; allowedDomains?: string[] }) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const toast = useToast()
  const [mailboxFilter, setMailboxFilter] = useState('')
  const [search, setSearch] = useState('')
  const [selected, setSelected] = useState(new Set<string>())
  const [confirmPurge, setConfirmPurge] = useState<MessageItem[] | null>(null)

  const boxesQuery = useMailboxes(username, true)
  const qQuery = useQuarantine(username, mailboxFilter, search, true)

  const items = qQuery.isSuccess ? qQuery.data.items : []
  const filtered = Boolean(mailboxFilter || search.trim())
  const hasMore = qQuery.isSuccess && qQuery.data.hasMore
  const mailboxes = (boxesQuery.data?.mailboxes ?? []).filter(b => !allowedDomains || allowedDomains.includes(b.domain || b.address.split('@').at(-1) || ''))
  const selectedList = items.filter((m) => selected.has(itemKey(m)))
  const allChecked = items.length > 0 && items.length === selectedList.length

  function toggleOne(m: MessageItem) {
    const key = itemKey(m)
    setSelected((prev) => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }

  function toggleAll() {
    setSelected(new Set(allChecked ? [] : items.map(itemKey)))
  }

  const mutation = useMutation({
    mutationFn: ({ action, list }: { action: 'release' | 'delete'; list: MessageItem[] }) =>
      api<QuarantineResult>(`/api/v1/admin/quarantine/${action}`, 'POST', {
        items: list.map(({ mailboxId, mailboxUid, id }) => ({ mailboxId, mailboxUid, emailId: id })),
      }),
    onSuccess: async (res, { action, list }) => {
      const retry = list.filter((m) => res.failedItems.some((f) => f.mailboxId === m.mailboxId && f.emailId === m.id))
      setSelected(new Set(retry.map(itemKey)))
      setConfirmPurge(null)
      const summary = action === 'release' ? `已释放 ${res.released} 封` : `已永久销毁 ${res.deleted} 封`
      const incomplete = res.failed + res.skipped
      if (incomplete) toast.error(`${summary}，跳过/失败 ${incomplete} 封`, res.failedItems[0]?.reason)
      else toast.success(summary)
      if (res.indexPending) toast.info(`${res.indexPending} 封邮件的索引待同步`, '操作已生效，请稍后刷新，无需重复处理。')
      await Promise.all([
        client.invalidateQueries({ queryKey: ['ops', username, 'quarantine'] }),
        client.invalidateQueries({ queryKey: ['boxes', username] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
    },
    onError: (err, { action }) => toast.error(action === 'release' ? '释放失败' : '销毁失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  return (
    <div className="animate-mcms-fade-up space-y-5">
      <PageHeader
        title="垃圾邮件隔离区（Quarantine）"
        glow="amber"
        badge={
          qQuery.isSuccess && (!filtered || items.length > 0) && (
            <Badge variant={items.length > 0 ? 'danger' : 'success'} className="tabular-nums">
              {items.length}{hasMore ? '+' : ''} 封待审核
            </Badge>
          )
        }
        description="统一汇聚全站所有邮箱被拦截或规则移入垃圾箱的邮件，支持一键放行回收件箱或从内核彻底销毁。"
        actions={
          <>
            {selectedList.length > 0 && (
              <>
                <Button
                  variant="outline"
                  size="sm"
                  disabled={mutation.isPending}
                  onClick={() => mutation.mutate({ action: 'release', list: selectedList })}
                >
                  <RotateCcw className="h-3.5 w-3.5 text-emerald-500" />
                  批量释放 ({selectedList.length})
                </Button>
                <Button
                  variant="danger"
                  size="sm"
                  disabled={mutation.isPending}
                  onClick={() => setConfirmPurge(selectedList)}
                >
                  <Trash2 className="h-3.5 w-3.5" />
                  永久销毁 ({selectedList.length})
                </Button>
              </>
            )}
            <Button
              variant="outline"
              size="sm"
              loading={qQuery.isFetching}
              onClick={() => void qQuery.refetch()}
            >
              <RefreshCw className="h-3.5 w-3.5" />
              刷新
            </Button>
          </>
        }
      />

      <Card className="overflow-hidden">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-zinc-100 bg-zinc-50/70 px-4 py-3 dark:border-white/[0.08] dark:bg-white/[0.02]">
          <div className="flex flex-wrap items-center gap-2">
            <select
              value={mailboxFilter}
              onChange={(e) => { setMailboxFilter(e.target.value); setSelected(new Set()) }}
              className="h-8 rounded-lg border border-zinc-200 bg-white px-2.5 font-mono text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            >
              <option value="">全部纳管邮箱</option>
              {mailboxes.map((m) => (
                <option key={m.address} value={m.address}>
                  {m.address}
                </option>
              ))}
            </select>
          </div>
          <div className="relative w-full sm:w-64">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-zinc-400" />
            <input
              type="search"
              value={search}
              onChange={(e) => { setSearch(e.target.value); setSelected(new Set()) }}
              placeholder="搜索隔离邮件发件人 / 主题…"
              className="h-8 w-full rounded-lg border border-zinc-200 bg-white pr-3 pl-8 text-xs text-zinc-900 placeholder:text-zinc-400 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            />
          </div>
        </div>

        {hasMore && (
          <p role="status" className="border-b border-zinc-100 px-4 py-2 text-xs text-zinc-600 dark:border-white/[0.08] dark:text-zinc-300">
            当前展示前 50 封，处理后可刷新查看后续邮件
          </p>
        )}
        {qQuery.isError ? (
          <div role="alert" className="flex items-center gap-2 bg-rose-50 px-4 py-3 text-sm text-rose-700 dark:bg-rose-500/10 dark:text-rose-300">
            <ShieldAlert className="h-4 w-4 shrink-0" />
            隔离邮件加载失败，请刷新重试
          </div>
        ) : qQuery.isPending ? (
          <div className="space-y-2.5 p-5">
            {[0, 1, 2].map((i) => (
              <Skeleton key={i} className="h-12 w-full" />
            ))}
          </div>
        ) : items.length === 0 && filtered ? (
          <EmptyState icon={<Search className="h-5 w-5" />} title="没有符合筛选条件的隔离邮件" />
        ) : items.length === 0 ? (
          <EmptyState
            icon={<ShieldCheck className="h-5 w-5 text-emerald-500" />}
            title="隔离区非常干净"
            description="当前全站所有纳管邮箱的垃圾隔离区均为空。被反垃圾引擎拦截或命中「移入隔离区」规则的邮件会出现在这里。"
            action={
              <Button variant="outline" size="sm" onClick={() => navigate('/rules')}>
                配置入站分拣规则
              </Button>
            }
          />
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full min-w-[760px] text-left text-xs">
              <thead className="border-b border-zinc-200/80 bg-zinc-50/40 text-[11px] font-semibold text-zinc-500 uppercase dark:border-white/[0.08] dark:bg-white/[0.02] dark:text-zinc-400">
                <tr>
                  <th className="w-10 px-4 py-2.5">
                    <button
                      type="button"
                      onClick={toggleAll}
                      disabled={mutation.isPending}
                      aria-pressed={allChecked}
                      className="text-zinc-400 hover:text-zinc-700 dark:hover:text-zinc-200 cursor-pointer"
                      aria-label="全选"
                    >
                      {allChecked ? (
                        <CheckSquare className="h-4 w-4 text-indigo-600" />
                      ) : (
                        <Square className="h-4 w-4" />
                      )}
                    </button>
                  </th>
                  <th className="px-3 py-2.5">目标邮箱</th>
                  <th className="px-3 py-2.5">发件人 / 主题摘要</th>
                  <th className="px-3 py-2.5">拦截时间</th>
                  <th className="px-4 py-2.5 text-right">审核操作</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
                {items.map((msg) => {
                  const key = itemKey(msg)
                  const checked = selected.has(key)
                  const sender = parseSender(msg.from)
                  return (
                    <tr
                      key={key}
                      className="transition-colors hover:bg-zinc-50/80 dark:hover:bg-white/[0.035]"
                    >
                      <td className="px-4 py-3">
                        <button
                          type="button"
                          onClick={() => toggleOne(msg)}
                          aria-label={`选择 ${msg.subject || msg.id}`}
                          aria-pressed={checked}
                          disabled={mutation.isPending}
                          className="text-zinc-400 hover:text-zinc-700 dark:hover:text-zinc-200 cursor-pointer"
                        >
                          {checked ? (
                            <CheckSquare className="h-4 w-4 text-indigo-600" />
                          ) : (
                            <Square className="h-4 w-4" />
                          )}
                        </button>
                      </td>
                      <td className="px-3 py-3">
                        <span className="inline-flex items-center gap-1 rounded bg-rose-50 px-2 py-0.5 font-mono text-[11px] font-medium text-rose-700 dark:bg-rose-500/15 dark:text-rose-300">
                          <ShieldAlert className="h-3 w-3" />
                          {msg.mailboxId}
                        </span>
                      </td>
                      <td className="px-3 py-3 max-w-md">
                        <div className="flex items-center gap-1.5">
                          <span className="truncate font-semibold text-zinc-900 dark:text-zinc-100">
                            {msg.subject || '（无主题）'}
                          </span>
                          {msg.hasAttachments && (
                            <Paperclip className="h-3 w-3 shrink-0 text-zinc-400" />
                          )}
                        </div>
                        <div className="mt-0.5 truncate text-[11px] text-zinc-500 dark:text-zinc-400">
                          <span className="font-mono">{sender.email}</span>
                          {msg.snippet ? ` · ${msg.snippet}` : ''}
                        </div>
                      </td>
                      <td className="px-3 py-3 text-zinc-500 tabular-nums dark:text-zinc-400">
                        {formatRelativeTime(msg.receivedAt)}
                      </td>
                      <td className="px-4 py-3 text-right">
                        <div className="inline-flex items-center gap-1">
                          <Button
                            variant="outline"
                            size="xs"
                            disabled={mutation.isPending}
                            onClick={() => mutation.mutate({ action: 'release', list: [msg] })}
                          >
                            <Inbox className="h-3 w-3 text-emerald-500" />
                            释放
                          </Button>
                          <Button
                            variant="ghost"
                            size="icon"
                            title="在收件箱阅读全文"
                            onClick={() =>
                              navigate(
                                `/mail?mailbox=${encodeURIComponent(msg.mailboxId)}&message=${encodeURIComponent(msg.id)}&folder=junk`,
                              )
                            }
                          >
                            <MailOpen className="h-3.5 w-3.5" />
                          </Button>
                          <Button
                            variant="ghost"
                            size="icon"
                            title="从内核永久销毁"
                            disabled={mutation.isPending}
                            className="text-zinc-400 hover:text-rose-600 dark:hover:text-rose-400"
                            onClick={() => setConfirmPurge([msg])}
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                          </Button>
                        </div>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      <ConfirmDialog
        open={!!confirmPurge}
        onClose={() => setConfirmPurge(null)}
        onConfirm={() => confirmPurge && mutation.mutate({ action: 'delete', list: confirmPurge })}
        loading={mutation.isPending}
        danger
        title={`永久销毁选中的 ${confirmPurge?.length ?? 0} 封隔离邮件？`}
        description="销毁操作会通过 JMAP Email/set destroy 从 Stalwart 存储与检索索引中彻底清除邮件，无法找回。"
        confirmLabel="确认永久销毁"
      />
    </div>
  )
}
