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
import { EmptyState, Skeleton } from '../components/ui/EmptyState'
import { cn } from '../lib/cn'
import { formatFullTime, parseSender } from '../lib/format'

const ACTOR_LABELS: Record<string, { label: string; tone: 'info' | 'success' | 'warning' | 'neutral' }> = {
  admin: { label: '管理员', tone: 'info' },
  open_api: { label: 'Open API', tone: 'success' },
  rule: { label: '分拣规则', tone: 'warning' },
  system: { label: '系统', tone: 'neutral' },
}

export function LogsPage({ username }: { username: string }) {
  const navigate = useNavigate()
  const [tab, setTab] = useState<'audit' | 'deliveries'>('audit')
  const [actorType, setActorType] = useState('all')
  const [auditSearch, setAuditSearch] = useState('')
  const [deliveryDomain, setDeliveryDomain] = useState('')
  const [deliverySearch, setDeliverySearch] = useState('')

  const domainsQuery = useDomains(username, true)
  const auditQuery = useAuditLogs(username, actorType, auditSearch, tab === 'audit')
  const deliveryQuery = useDeliveryLogs(username, deliveryDomain, deliverySearch, tab === 'deliveries')

  const domains = domainsQuery.data?.domains ?? []
  const auditEntries = auditQuery.data?.entries ?? []
  const deliveries = deliveryQuery.data?.items ?? []

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 className="text-xl font-bold tracking-tight text-slate-900 dark:text-slate-100">
            操作审计与入站投递日志
          </h1>
          <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
            参考 Mailcow / Poste.io 日志中心：集中追溯管理员后台操作、第三方 Open API 调用、规则自动命中与入站邮件投递流水。
          </p>
        </div>
        <Button
          variant="outline"
          size="sm"
          loading={tab === 'audit' ? auditQuery.isFetching : deliveryQuery.isFetching}
          onClick={() => void (tab === 'audit' ? auditQuery.refetch() : deliveryQuery.refetch())}
        >
          <RefreshCw className="h-3.5 w-3.5" />
          刷新日志
        </Button>
      </div>

      {/* Tabs */}
      <div className="flex items-center gap-1 border-b border-slate-200 dark:border-slate-800">
        {(
          [
            ['audit', '操作审计日志', ScrollText],
            ['deliveries', '入站投递流水', Terminal],
          ] as const
        ).map(([key, label, Icon]) => {
          const active = tab === key
          return (
            <button
              key={key}
              type="button"
              onClick={() => setTab(key)}
              className={cn(
                'inline-flex items-center gap-2 border-b-2 px-4 py-2.5 text-xs font-semibold transition-colors cursor-pointer',
                active
                  ? 'border-blue-600 text-blue-600 dark:border-sky-400 dark:text-sky-400'
                  : 'border-transparent text-slate-500 hover:text-slate-900 dark:text-slate-400 dark:hover:text-white',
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
          <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-100 bg-slate-50/70 px-4 py-3 dark:border-slate-800 dark:bg-slate-900/40">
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
                    'h-7 rounded-md px-2.5 text-xs font-medium transition-colors cursor-pointer',
                    actorType === val
                      ? 'bg-slate-900 text-white dark:bg-blue-600'
                      : 'bg-white text-slate-600 ring-1 ring-slate-200 hover:bg-slate-100 dark:bg-slate-900 dark:text-slate-300 dark:ring-slate-700 dark:hover:bg-slate-800',
                  )}
                >
                  {label}
                </button>
              ))}
            </div>
            <div className="relative w-full sm:w-64">
              <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-slate-400" />
              <input
                type="search"
                value={auditSearch}
                onChange={(e) => setAuditSearch(e.target.value)}
                placeholder="筛选操作者、动作或资源…"
                className="h-8 w-full rounded-lg border border-slate-200 bg-white pr-3 pl-8 text-xs text-slate-900 placeholder:text-slate-400 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
              />
            </div>
          </div>

          {auditQuery.isPending ? (
            <div className="space-y-2 p-5">
              {[0, 1, 2, 3].map((i) => (
                <Skeleton key={i} className="h-10 w-full" />
              ))}
            </div>
          ) : auditEntries.length === 0 ? (
            <EmptyState
              icon={<ScrollText className="h-5 w-5" />}
              title="暂无审计日志记录"
              description="登录、创建/删除邮箱、配额调整、规则触发、Open API 调用和中继测试均会自动记录在此处。"
            />
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full min-w-[780px] text-left text-xs">
                <thead className="border-b border-slate-200/80 bg-slate-50/40 text-[11px] font-semibold text-slate-500 uppercase dark:border-slate-800 dark:bg-slate-900/30 dark:text-slate-400">
                  <tr>
                    <th className="px-4 py-2.5">时间</th>
                    <th className="px-3 py-2.5">来源 / 操作者</th>
                    <th className="px-3 py-2.5">动作编码</th>
                    <th className="px-3 py-2.5">目标资源与摘要</th>
                    <th className="px-3 py-2.5">来源 IP</th>
                    <th className="px-4 py-2.5 text-right">结果</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100 dark:divide-slate-800/80">
                  {auditEntries.map((e) => {
                    const actorMeta = ACTOR_LABELS[e.actorType] ?? {
                      label: e.actorType,
                      tone: 'neutral' as const,
                    }
                    return (
                      <tr key={e.id} className="hover:bg-slate-50/70 dark:hover:bg-slate-800/40">
                        <td className="px-4 py-2.5 whitespace-nowrap font-mono text-[11px] text-slate-500 tabular-nums dark:text-slate-400">
                          {formatFullTime(e.createdAt)}
                        </td>
                        <td className="px-3 py-2.5">
                          <div className="flex items-center gap-1.5">
                            <Badge variant={actorMeta.tone}>{actorMeta.label}</Badge>
                            <span className="font-mono text-[11px] font-medium text-slate-700 dark:text-slate-200">
                              {e.actor}
                            </span>
                          </div>
                        </td>
                        <td className="px-3 py-2.5">
                          <code className="rounded bg-slate-100 px-1.5 py-0.5 font-mono text-[11px] text-slate-700 dark:bg-slate-800 dark:text-slate-200">
                            {e.action}
                          </code>
                        </td>
                        <td className="px-3 py-2.5 max-w-md">
                          <p className="truncate font-medium text-slate-800 dark:text-slate-100">
                            {e.summary}
                          </p>
                          {e.resourceId && (
                            <p className="truncate font-mono text-[10px] text-slate-400">
                              {e.resourceType}: {e.resourceId}
                            </p>
                          )}
                        </td>
                        <td className="px-3 py-2.5 font-mono text-[11px] text-slate-400">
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
          <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-100 bg-slate-50/70 px-4 py-3 dark:border-slate-800 dark:bg-slate-900/40">
            <select
              value={deliveryDomain}
              onChange={(e) => setDeliveryDomain(e.target.value)}
              className="h-8 rounded-lg border border-slate-200 bg-white px-2.5 font-mono text-xs text-slate-900 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
            >
              <option value="">全部托管域名</option>
              {domains.map((d) => (
                <option key={d.id} value={d.name}>
                  {d.name}
                </option>
              ))}
            </select>
            <div className="relative w-full sm:w-64">
              <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-slate-400" />
              <input
                type="search"
                value={deliverySearch}
                onChange={(e) => setDeliverySearch(e.target.value)}
                placeholder="检索发件人、主题或关键词…"
                className="h-8 w-full rounded-lg border border-slate-200 bg-white pr-3 pl-8 text-xs text-slate-900 placeholder:text-slate-400 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
              />
            </div>
          </div>

          {deliveryQuery.isPending ? (
            <div className="space-y-2 p-5">
              {[0, 1, 2, 3].map((i) => (
                <Skeleton key={i} className="h-10 w-full" />
              ))}
            </div>
          ) : deliveries.length === 0 ? (
            <EmptyState
              icon={<Terminal className="h-5 w-5" />}
              title="暂无入站投递流水"
              description="每封进入 Stalwart 并完成索引的邮件都会按时间倒序展示在此流水表中。"
            />
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full min-w-[820px] text-left text-xs">
                <thead className="border-b border-slate-200/80 bg-slate-50/40 text-[11px] font-semibold text-slate-500 uppercase dark:border-slate-800 dark:bg-slate-900/30 dark:text-slate-400">
                  <tr>
                    <th className="px-4 py-2.5">投递时间</th>
                    <th className="px-3 py-2.5">收件箱 (RCPT)</th>
                    <th className="px-3 py-2.5">发件人 (FROM)</th>
                    <th className="px-3 py-2.5">主题</th>
                    <th className="px-3 py-2.5">落点文件夹</th>
                    <th className="px-4 py-2.5 text-right">阅读</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100 dark:divide-slate-800/80">
                  {deliveries.map((msg) => {
                    const sender = parseSender(msg.from)
                    const folder = msg.folderRoles?.[0] || 'inbox'
                    return (
                      <tr
                        key={`${msg.mailboxId}:${msg.id}`}
                        className="hover:bg-slate-50/70 dark:hover:bg-slate-800/40"
                      >
                        <td className="px-4 py-2.5 whitespace-nowrap font-mono text-[11px] text-slate-500 tabular-nums dark:text-slate-400">
                          {formatFullTime(msg.receivedAt)}
                        </td>
                        <td className="px-3 py-2.5 font-mono text-[11px] font-semibold text-slate-800 dark:text-slate-200">
                          {msg.mailboxId}
                        </td>
                        <td className="px-3 py-2.5 max-w-[200px] truncate font-mono text-[11px] text-slate-600 dark:text-slate-300">
                          {sender.email}
                        </td>
                        <td className="px-3 py-2.5 max-w-xs">
                          <div className="flex items-center gap-1.5">
                            <span className="truncate font-medium text-slate-900 dark:text-slate-100">
                              {msg.subject || '（无主题）'}
                            </span>
                            {msg.hasAttachments && (
                              <Paperclip className="h-3 w-3 shrink-0 text-slate-400" />
                            )}
                          </div>
                        </td>
                        <td className="px-3 py-2.5">
                          <Badge
                            variant={
                              folder === 'junk'
                                ? 'danger'
                                : folder === 'trash'
                                  ? 'warning'
                                  : folder === 'archive'
                                    ? 'neutral'
                                    : 'success'
                            }
                          >
                            {folder}
                          </Badge>
                        </td>
                        <td className="px-4 py-2.5 text-right">
                          <Button
                            variant="ghost"
                            size="xs"
                            onClick={() =>
                              navigate(
                                `/mail?mailbox=${encodeURIComponent(msg.mailboxId)}&message=${encodeURIComponent(msg.id)}&folder=all`,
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
        </Card>
      )}
    </div>
  )
}
