import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  CheckCircle2,
  MailOpen,
  Paperclip,
  RefreshCw,
  ScrollText,
  Search,
  Terminal,
  XCircle,
} from 'lucide-react'
import { useAuditLogs, useDeliveryLogs, useDomains } from '../api/queries'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Card } from '../components/ui/Card'
import { EmptyState, QueryError, Skeleton } from '../components/ui/EmptyState'
import { PageHeader } from '../components/ui/PageHeader'
import { cn } from '../lib/cn'
import { formatFullTime, parseSender } from '../lib/format'

const ACTOR_LABELS: Record<string, { label: string; tone: 'info' | 'success' | 'warning' | 'neutral' }> = {
  admin: { label: '管理员', tone: 'info' },
  open_api: { label: 'Open API', tone: 'success' },
  rule: { label: '分拣规则', tone: 'warning' },
  system: { label: '系统', tone: 'neutral' },
}

export function LogsPage({ username, superAdmin }: { username: string; superAdmin: boolean }) {
  const navigate = useNavigate()
  const [selectedTab, setTab] = useState<'audit' | 'deliveries'>('audit')
  const tab = superAdmin ? selectedTab : 'deliveries'
  const [actorType, setActorType] = useState('all')
  const [auditSearch, setAuditSearch] = useState('')
  const [direction, setDirection] = useState('all')
  const [deliveryDomain, setDeliveryDomain] = useState('')
  const [deliverySearch, setDeliverySearch] = useState('')

  const domainsQuery = useDomains(username, true)
  const auditQuery = useAuditLogs(username, actorType, auditSearch, tab === 'audit')
  const deliveryQuery = useDeliveryLogs(username, deliveryDomain, deliverySearch, tab === 'deliveries', direction)

  const domains = domainsQuery.data?.domains ?? []
  const auditEntries = auditQuery.data?.entries ?? []
  const deliveries = deliveryQuery.data?.pages.flatMap(p => p.entries) ?? []
  const hasRows = deliveries.length > 0

  return (
    <div className="animate-mcms-fade-up space-y-5">
      <PageHeader
        title="操作审计与投递日志"
        description="集中追溯管理员后台操作、第三方 Open API 调用、规则自动命中与收发邮件投递流水。"
        actions={
          <Button
            variant="outline"
            size="sm"
            loading={tab === 'audit' ? auditQuery.isFetching : deliveryQuery.isFetching}
            onClick={() => void (tab === 'audit' ? auditQuery.refetch() : deliveryQuery.refetch())}
          >
            <RefreshCw className="h-3.5 w-3.5" />
            刷新日志
          </Button>
        }
      />

      {/* Tabs */}
      <div className="flex items-center gap-1 border-b border-zinc-200 dark:border-white/[0.08]">
        {(
          [
            ['audit', '操作审计日志', ScrollText],
            ['deliveries', '投递流水', Terminal],
          ] as const
        ).filter(([key]) => superAdmin || key === 'deliveries').map(([key, label, Icon]) => {
          const active = tab === key
          return (
            <button
              key={key}
              type="button"
              onClick={() => setTab(key)}
              className={cn(
                'inline-flex items-center gap-2 border-b-2 px-4 py-2.5 text-xs font-semibold transition-colors cursor-pointer',
                active
                  ? 'border-indigo-600 text-indigo-600 dark:border-indigo-400 dark:text-indigo-400'
                  : 'border-transparent text-zinc-500 hover:text-zinc-900 dark:text-zinc-400 dark:hover:text-white',
              )}
            >
              <Icon className="h-3.5 w-3.5" />
              {label}
            </button>
          )
        })}
      </div>

      {tab === 'audit' ? (
        <Card className="overflow-hidden">
          <div className="flex flex-wrap items-center justify-between gap-3 border-b border-zinc-100 bg-zinc-50/70 px-4 py-3 dark:border-white/[0.08] dark:bg-white/[0.02]">
            <div className="flex flex-wrap items-center gap-1.5">
              {(
                [
                  ['all', '全部来源'],
                  ['admin', '控制台管理'],
                  ['open_api', 'Open API'],
                  ['rule', '分拣规则'],
                ] as const
              ).map(([val, label]) => (
                <button
                  key={val}
                  type="button"
                  onClick={() => setActorType(val)}
                  className={cn(
                    'h-7 rounded-lg px-2.5 text-xs font-medium transition-all cursor-pointer',
                    actorType === val
                      ? 'bg-indigo-600 text-white shadow-2xs dark:bg-indigo-500'
                      : 'bg-white text-zinc-600 ring-1 ring-zinc-200 hover:bg-zinc-100 dark:bg-white/[0.04] dark:text-zinc-300 dark:ring-white/[0.1] dark:hover:bg-white/[0.08]',
                  )}
                >
                  {label}
                </button>
              ))}
            </div>
            <div className="relative w-full sm:w-64">
              <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-zinc-400" />
              <input
                type="search"
                value={auditSearch}
                onChange={(e) => setAuditSearch(e.target.value)}
                placeholder="筛选操作者、动作或资源…"
                className="h-8 w-full rounded-lg border border-zinc-200 bg-white pr-3 pl-8 text-xs text-zinc-900 placeholder:text-zinc-400 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
              />
            </div>
          </div>

          {auditQuery.isPending ? (
            <div className="space-y-2 p-5">
              {[0, 1, 2, 3].map((i) => (
                <Skeleton key={i} className="h-10 w-full" />
              ))}
            </div>
          ) : auditQuery.isError ? <QueryError query={auditQuery} /> : auditEntries.length === 0 ? (
            <EmptyState
              icon={<ScrollText className="h-5 w-5" />}
              title="暂无审计日志记录"
              description="登录、创建/删除邮箱、配额调整、规则触发、Open API 调用和中继测试均会自动记录在此处。"
            />
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full min-w-[780px] text-left text-xs">
                <thead className="border-b border-zinc-200/80 bg-zinc-50/40 text-[11px] font-semibold text-zinc-500 uppercase dark:border-white/[0.08] dark:bg-white/[0.02] dark:text-zinc-400">
                  <tr>
                    <th className="px-4 py-2.5">时间</th>
                    <th className="px-3 py-2.5">来源 / 操作者</th>
                    <th className="px-3 py-2.5">动作编码</th>
                    <th className="px-3 py-2.5">目标资源与摘要</th>
                    <th className="px-3 py-2.5">来源 IP</th>
                    <th className="px-4 py-2.5 text-right">结果</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
                  {auditEntries.map((e) => {
                    const actorMeta = ACTOR_LABELS[e.actorType] ?? {
                      label: e.actorType,
                      tone: 'neutral' as const,
                    }
                    return (
                      <tr key={e.id} className="hover:bg-zinc-50/70 dark:hover:bg-white/[0.035]">
                        <td className="px-4 py-2.5 whitespace-nowrap font-mono text-[11px] text-zinc-500 tabular-nums dark:text-zinc-400">
                          {formatFullTime(e.createdAt)}
                        </td>
                        <td className="px-3 py-2.5">
                          <div className="flex items-center gap-1.5">
                            <Badge variant={actorMeta.tone}>{actorMeta.label}</Badge>
                            <span className="font-mono text-[11px] font-medium text-zinc-700 dark:text-zinc-200">
                              {e.actor}
                            </span>
                          </div>
                        </td>
                        <td className="px-3 py-2.5">
                          <code className="rounded bg-zinc-100 px-1.5 py-0.5 font-mono text-[11px] text-zinc-700 dark:bg-white/[0.06] dark:text-zinc-200">
                            {e.action}
                          </code>
                        </td>
                        <td className="px-3 py-2.5 max-w-md">
                          <p className="truncate font-medium text-zinc-800 dark:text-zinc-100">
                            {e.summary}
                          </p>
                          {e.resourceId && (
                            <p className="truncate font-mono text-[10px] text-zinc-400">
                              {e.resourceType}: {e.resourceId}
                            </p>
                          )}
                        </td>
                        <td className="px-3 py-2.5 font-mono text-[11px] text-zinc-400">
                          {e.ipAddress || '-'}
                        </td>
                        <td className="px-4 py-2.5 text-right">
                          {e.status === 'ok' ? (
                            <Badge variant="success">
                              <CheckCircle2 className="h-3 w-3" />
                              成功
                            </Badge>
                          ) : (
                            <Badge variant="danger">
                              <XCircle className="h-3 w-3" />
                              失败
                            </Badge>
                          )}
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      ) : (
        <Card className="overflow-hidden">
          <div className="flex flex-wrap items-center justify-between gap-3 border-b border-zinc-100 bg-zinc-50/70 px-4 py-3 dark:border-white/[0.08] dark:bg-white/[0.02]">
            <div className="flex gap-1">{[['all','全部'],['inbound','入站收信'],['outbound','出站发信']].map(([value,label]) => <Button key={value} size="xs" variant={direction === value ? 'primary' : 'outline'} onClick={() => setDirection(value)}>{label}</Button>)}</div>
            <select
              value={deliveryDomain}
              onChange={(e) => setDeliveryDomain(e.target.value)}
              className="h-8 rounded-lg border border-zinc-200 bg-white px-2.5 font-mono text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            >
              <option value="">全部托管域名</option>
              {domains.map((d) => (
                <option key={d.id} value={d.name}>
                  {d.name}
                </option>
              ))}
            </select>
            <div className="relative w-full sm:w-64">
              <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-zinc-400" />
              <input
                type="search"
                value={deliverySearch}
                onChange={(e) => setDeliverySearch(e.target.value)}
                placeholder="检索发件人、主题或关键词…"
                className="h-8 w-full rounded-lg border border-zinc-200 bg-white pr-3 pl-8 text-xs text-zinc-900 placeholder:text-zinc-400 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
              />
            </div>
          </div>

          {deliveryQuery.isPending ? (
            <div className="space-y-2 p-5">
              {[0, 1, 2, 3].map((i) => (
                <Skeleton key={i} className="h-10 w-full" />
              ))}
            </div>
          ) : !hasRows && deliveryQuery.isError ? <QueryError query={deliveryQuery} /> : !hasRows ? (
            <EmptyState
              icon={<Terminal className="h-5 w-5" />}
              title="暂无投递流水"
              description="当前筛选范围内没有投递记录。"
            />
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full min-w-[820px] text-left text-xs">
                <thead className="border-b border-zinc-200/80 bg-zinc-50/40 text-[11px] font-semibold text-zinc-500 uppercase dark:border-white/[0.08] dark:bg-white/[0.02] dark:text-zinc-400">
                  <tr>
                    <th className="px-4 py-2.5">投递时间</th>
                    <th className="px-3 py-2.5">收件箱 (RCPT)</th>
                    <th className="px-3 py-2.5">发件人 (FROM)</th>
                    <th className="px-3 py-2.5">主题</th>
                    <th className="px-3 py-2.5">状态 / 中继</th>
                    <th className="px-4 py-2.5 text-right">阅读</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
                  {deliveries.map((msg) => {
                    const sender = parseSender(msg.from)
                    return (
                      <tr
                        key={`${msg.direction}:${msg.mailbox}:${msg.id}`}
                        className="hover:bg-zinc-50/70 dark:hover:bg-white/[0.035]"
                      >
                        <td className="px-4 py-2.5 whitespace-nowrap font-mono text-[11px] text-zinc-500 tabular-nums dark:text-zinc-400">
                          {formatFullTime(msg.timestamp)}
                        </td>
                        <td className="px-3 py-2.5 font-mono text-[11px] font-semibold text-zinc-800 dark:text-zinc-200">
                          {msg.mailbox}
                        </td>
                        <td className="px-3 py-2.5 max-w-[200px] truncate font-mono text-[11px] text-zinc-600 dark:text-zinc-300">
                          {sender.email}
                        </td>
                        <td className="px-3 py-2.5 max-w-xs">
                          <div className="flex items-center gap-1.5">
                            <span className="truncate font-medium text-zinc-900 dark:text-zinc-100">
                              {msg.subject || '（无主题）'}
                            </span>
                            {msg.hasAttachments && (
                              <Paperclip className="h-3 w-3 shrink-0 text-zinc-400" />
                            )}
                          </div>
                        </td>
                        <td className="px-3 py-2.5">
                          <Badge variant={['sent', 'delivered'].includes(msg.status) ? 'success' : 'warning'}>{msg.direction === 'outbound' ? '出站' : '入站'} · {msg.status}</Badge>
                          <div>{msg.relayName}</div><div className="text-rose-600">{msg.errorMessage}</div>
                        </td>
                        <td className="px-4 py-2.5 text-right">
                          <Button
                            variant="ghost"
                            size="xs"
                            onClick={() =>
                              navigate(
                                `/mail?mailbox=${encodeURIComponent(msg.mailbox)}&message=${encodeURIComponent(msg.id)}&folder=${msg.direction === 'outbound' ? 'sent' : 'all'}`,
                              )
                            }
                          >
                            <MailOpen className="h-3 w-3" />
                            查看
                          </Button>
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          )}
          {hasRows && deliveryQuery.isError ? (
            <QueryError query={{
              error: deliveryQuery.error,
              refetch: deliveryQuery.isFetchNextPageError ? deliveryQuery.fetchNextPage : deliveryQuery.refetch,
            }} />
          ) : deliveryQuery.hasNextPage && (
            <Button disabled={deliveryQuery.isFetching} onClick={() => void deliveryQuery.fetchNextPage()}>加载更多</Button>
          )}
        </Card>
      )}
    </div>
  )
}
