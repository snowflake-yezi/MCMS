import { useMemo, useState } from 'react'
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
import { useToast } from '../components/ui/Toast'
import { formatRelativeTime, parseSender } from '../lib/format'

export function QuarantinePage({ username }: { username: string }) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const toast = useToast()
  const [mailboxFilter, setMailboxFilter] = useState('')
  const [search, setSearch] = useState('')
  const [selected, setSelected] = useState<Record<string, MessageItem>>({})
  const [confirmPurge, setConfirmPurge] = useState<MessageItem[] | null>(null)

  const boxesQuery = useMailboxes(username, true)
  const qQuery = useQuarantine(username, mailboxFilter, search, true)

  const items = qQuery.data?.items ?? []
  const mailboxes = boxesQuery.data?.mailboxes ?? []
  const selectedList = useMemo(() => Object.values(selected), [selected])
  const allChecked = items.length > 0 && items.every((m) => !!selected[`${m.mailboxId}:${m.id}`])

  function toggleOne(m: MessageItem) {
    const key = `${m.mailboxId}:${m.id}`
    setSelected((prev) => {
      const next = { ...prev }
      if (next[key]) delete next[key]
      else next[key] = m
      return next
    })
  }

  function toggleAll() {
    if (allChecked) {
      setSelected({})
    } else {
      const next: Record<string, MessageItem> = {}
      items.forEach((m) => {
        next[`${m.mailboxId}:${m.id}`] = m
      })
      setSelected(next)
    }
  }

  const releaseMutation = useMutation({
    mutationFn: (list: MessageItem[]) =>
      api<{ released: number }>('/api/v1/admin/quarantine/release', 'POST', {
        items: list.map((m) => ({ mailboxId: m.mailboxId, id: m.id })),
      }),
    onSuccess: async (res) => {
      setSelected({})
      toast.success(`已释放 ${res.released} 封邮件至收件箱`)
      await Promise.all([
        client.invalidateQueries({ queryKey: ['ops', username, 'quarantine'] }),
        client.invalidateQueries({ queryKey: ['boxes', username] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
    },
    onError: (err) => toast.error('释放失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  const deleteMutation = useMutation({
    mutationFn: (list: MessageItem[]) =>
      api<{ deleted: number }>('/api/v1/admin/quarantine/delete', 'POST', {
        items: list.map((m) => ({ mailboxId: m.mailboxId, id: m.id })),
      }),
    onSuccess: async (res) => {
      setSelected({})
      setConfirmPurge(null)
      toast.success(`已永久销毁 ${res.deleted} 封隔离邮件`)
      await Promise.all([
        client.invalidateQueries({ queryKey: ['ops', username, 'quarantine'] }),
        client.invalidateQueries({ queryKey: ['boxes', username] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
    },
    onError: (err) => toast.error('销毁失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <div className="flex items-center gap-2.5">
            <h1 className="text-xl font-bold tracking-tight text-slate-900 dark:text-slate-100">
              垃圾邮件隔离区（Quarantine）
            </h1>
            <Badge variant={items.length > 0 ? 'danger' : 'success'} className="tabular-nums">
              {items.length} 封待审核
            </Badge>
          </div>
          <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
            参考 Mailcow Quarantine 集中审计视图：统一汇聚全站所有邮箱被拦截或规则移入垃圾箱的邮件，支持一键放行回收件箱或从内核彻底销毁。
          </p>
        </div>
        <div className="flex items-center gap-2">
          {selectedList.length > 0 && (
            <>
              <Button
                variant="outline"
                size="sm"
                loading={releaseMutation.isPending}
                onClick={() => releaseMutation.mutate(selectedList)}
              >
                <RotateCcw className="h-3.5 w-3.5 text-emerald-500" />
                批量释放 ({selectedList.length})
              </Button>
              <Button
                variant="danger"
                size="sm"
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
        </div>
      </div>

      <Card className="overflow-hidden">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-100 bg-slate-50/70 px-4 py-3 dark:border-slate-800 dark:bg-slate-900/40">
          <div className="flex flex-wrap items-center gap-2">
            <select
              value={mailboxFilter}
              onChange={(e) => setMailboxFilter(e.target.value)}
              className="h-8 rounded-lg border border-slate-200 bg-white px-2.5 font-mono text-xs text-slate-900 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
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
            <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-slate-400" />
            <input
              type="search"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="搜索隔离邮件发件人 / 主题…"
              className="h-8 w-full rounded-lg border border-slate-200 bg-white pr-3 pl-8 text-xs text-slate-900 placeholder:text-slate-400 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
            />
          </div>
        </div>

        {qQuery.isPending ? (
          <div className="space-y-2.5 p-5">
            {[0, 1, 2].map((i) => (
              <Skeleton key={i} className="h-12 w-full" />
            ))}
          </div>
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
              <thead className="border-b border-slate-200/80 bg-slate-50/40 text-[11px] font-semibold text-slate-500 uppercase dark:border-slate-800 dark:bg-slate-900/30 dark:text-slate-400">
                <tr>
                  <th className="w-10 px-4 py-2.5">
                    <button
                      type="button"
                      onClick={toggleAll}
                      className="text-slate-400 hover:text-slate-700 dark:hover:text-slate-200 cursor-pointer"
                      aria-label="全选"
                    >
                      {allChecked ? (
                        <CheckSquare className="h-4 w-4 text-blue-600" />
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
              <tbody className="divide-y divide-slate-100 dark:divide-slate-800/80">
                {items.map((msg) => {
                  const key = `${msg.mailboxId}:${msg.id}`
                  const checked = !!selected[key]
                  const sender = parseSender(msg.from)
                  return (
                    <tr
                      key={key}
                      className="transition-colors hover:bg-slate-50/80 dark:hover:bg-slate-800/40"
                    >
                      <td className="px-4 py-3">
                        <button
                          type="button"
                          onClick={() => toggleOne(msg)}
                          className="text-slate-400 hover:text-slate-700 dark:hover:text-slate-200 cursor-pointer"
                        >
                          {checked ? (
                            <CheckSquare className="h-4 w-4 text-blue-600" />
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
                          <span className="truncate font-semibold text-slate-900 dark:text-slate-100">
                            {msg.subject || '（无主题）'}
                          </span>
                          {msg.hasAttachments && (
                            <Paperclip className="h-3 w-3 shrink-0 text-slate-400" />
                          )}
                        </div>
                        <div className="mt-0.5 truncate text-[11px] text-slate-500 dark:text-slate-400">
                          <span className="font-mono">{sender.email}</span>
                          {msg.snippet ? ` · ${msg.snippet}` : ''}
                        </div>
                      </td>
                      <td className="px-3 py-3 text-slate-500 tabular-nums dark:text-slate-400">
                        {formatRelativeTime(msg.receivedAt)}
                      </td>
                      <td className="px-4 py-3 text-right">
                        <div className="inline-flex items-center gap-1">
                          <Button
                            variant="outline"
                            size="xs"
                            loading={releaseMutation.isPending}
                            onClick={() => releaseMutation.mutate([msg])}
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
                            className="text-slate-400 hover:text-rose-600 dark:hover:text-rose-400"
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
        onConfirm={() => confirmPurge && deleteMutation.mutate(confirmPurge)}
        loading={deleteMutation.isPending}
        danger
        title={`永久销毁选中的 ${confirmPurge?.length ?? 0} 封隔离邮件？`}
        description="销毁操作会通过 JMAP Email/set destroy 从 Stalwart 存储与检索索引中彻底清除邮件，无法找回。"
        confirmLabel="确认永久销毁"
      />
    </div>
  )
}
