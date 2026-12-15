import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from 'react-router-dom'
import {
  Activity,
  AlertTriangle,
  ArrowRight,
  ArrowUpRight,
  CheckCircle2,
  Database,
  Filter,
  Globe,
  HardDrive,
  Inbox,
  KeyRound,
  Mail,
  Paperclip,
  Plus,
  RefreshCw,
  Send,
  Server,
  ShieldAlert,
  Star,
  Users,
  Webhook,
} from 'lucide-react'
import { api } from '../api/client'
import { domainEndpoint, useOverview, useServiceStatus } from '../api/queries'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '../components/ui/Card'
import { CopyButton } from '../components/ui/CopyButton'
import { EmptyState, Skeleton } from '../components/ui/EmptyState'
import { PageHeader } from '../components/ui/PageHeader'
import { QuotaBar } from '../components/ui/QuotaBar'
import { TrafficChart } from '../components/ui/TrafficChart'
import { useToast } from '../components/ui/Toast'
import { cn } from '../lib/cn'
import { avatarInitial, avatarStyle, formatBytes, formatRelativeTime, parseSender } from '../lib/format'

export function DashboardPage({ username, superAdmin }: { username: string; superAdmin: boolean }) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const toast = useToast()
  const overview = useOverview(username, true)
  const status = useServiceStatus(true)

  const reconcile = useMutation({
    mutationFn: () => api(`${domainEndpoint}/reconcile`, 'POST', {}),
    onSuccess: async () => {
      await Promise.all([
        client.invalidateQueries({ queryKey: ['overview', username] }),
        client.invalidateQueries({ queryKey: ['domains', username] }),
        client.invalidateQueries({ queryKey: ['boxes', username] }),
      ])
      toast.success('目录同步完成', '已从 Stalwart 内核刷新全部域名、配额与别名状态')
    },
    onError: (err) => toast.error('同步失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  const data = overview.data
  const domains = data?.domainList ?? []
  const recentMessages = data?.recentMessages ?? []
  const dailyVolume = data?.dailyVolume ?? []
  const dnsTotal = data?.domains.total ?? 0
  const dnsOk = data?.domains.dnsOk ?? 0
  const dnsScore = dnsTotal > 0 ? Math.round((dnsOk / dnsTotal) * 100) : 0

  return (
    <div className="animate-mcms-fade-up space-y-5">
      <PageHeader
        title="邮局运行控制总览"
        badge={
          <Badge variant={status.data?.ready ? 'success' : 'warning'} dot>
            {status.data?.ready ? '核心引擎在线' : '内核状态检查中'}
          </Badge>
        }
        description={
          <>
            <span>全局掌控托管域名、配额用量、入站规则、隔离安全与开放集成状态</span>
            {data?.mxHost && (
              <>
                <span className="text-zinc-300 dark:text-zinc-700">·</span>
                <span className="inline-flex items-center gap-1 rounded-md border border-zinc-200/85 bg-zinc-50 px-2 py-0.5 font-mono text-[11px] text-zinc-700 dark:border-white/[0.08] dark:bg-white/[0.03] dark:text-zinc-300">
                  MX: {data.mxHost}
                  <CopyButton value={data.mxHost} toastLabel="MX 主机名" iconOnly className="h-4 w-4" />
                </span>
              </>
            )}
          </>
        }
        actions={
          <>
            {superAdmin && <><Button variant="outline" size="sm" onClick={() => navigate('/diagnostics')}>
              <Activity className="h-3.5 w-3.5 text-emerald-500" />
              邮局体检
            </Button>
            <Button
              variant="outline"
              size="sm"
              loading={reconcile.isPending}
              onClick={() => reconcile.mutate()}
            >
              <RefreshCw className="h-3.5 w-3.5" />
              同步内核
            </Button></>}
            <Button size="sm" onClick={() => navigate('/mailboxes?create=1')}>
              <Plus className="h-3.5 w-3.5" />
              创建邮箱
            </Button>
          </>
        }
      />

      {/* Top 4 Precision Telemetry KPI Cards */}
      {overview.isPending ? (
        <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
          {[0, 1, 2, 3].map((idx) => (
            <Card key={idx} className="p-5">
              <Skeleton className="h-4 w-24" />
              <Skeleton className="mt-3 h-8 w-20" />
              <Skeleton className="mt-3 h-3 w-32" />
            </Card>
          ))}
        </div>
      ) : overview.isError ? (
        <Card className="border-rose-500/25 bg-rose-500/10 p-5">
          <div className="flex items-center justify-between gap-3">
            <p className="text-sm font-medium text-rose-700 dark:text-rose-300">
              无法加载系统总览：{overview.error.message}
            </p>
            <Button variant="outline" size="sm" onClick={() => void overview.refetch()}>
              重试
            </Button>
          </div>
        </Card>
      ) : (
        <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
          {/* KPI 1: Domains & DNS */}
          <Card className="group p-4.5 hover:border-zinc-300/90 dark:hover:border-white/[0.14]">
            <div className="flex items-center justify-between">
              <span className="text-xs font-medium text-zinc-500 dark:text-zinc-400">
                托管域名 / DNS 合规
              </span>
              <span className="flex h-8 w-8 items-center justify-center rounded-lg border border-indigo-500/20 bg-indigo-500/10 text-indigo-600 dark:text-indigo-400">
                <Globe className="h-4 w-4" />
              </span>
            </div>
            <div className="mt-3 flex items-baseline justify-between gap-2">
              <div className="flex items-baseline gap-2">
                <span className="text-2xl font-bold tracking-tight text-zinc-950 tabular-nums dark:text-white">
                  {dnsTotal}
                </span>
                <span className="text-xs text-zinc-500 dark:text-zinc-400">
                  {data?.domains.enabled ?? 0} 启用
                </span>
              </div>
              <Badge variant={dnsScore === 100 && dnsTotal > 0 ? 'success' : 'warning'}>
                DNS {dnsScore}%
              </Badge>
            </div>
            <div className="mt-3.5 flex items-center justify-between border-t border-zinc-100 pt-2.5 text-[11px] dark:border-white/[0.06]">
              <span className="text-zinc-500 dark:text-zinc-400">
                正常 {dnsOk} · 待处理 {data?.domains.dnsAttention ?? 0}
              </span>
              <Link
                to="/domains"
                className="inline-flex items-center gap-0.5 font-medium text-indigo-600 transition-colors hover:text-indigo-500 dark:text-indigo-400 dark:hover:text-indigo-300"
              >
                域名池
                <ArrowUpRight className="h-3 w-3" />
              </Link>
            </div>
          </Card>

          {/* KPI 2: Mailboxes & Quota Storage */}
          <Card className="group p-4.5 hover:border-zinc-300/90 dark:hover:border-white/[0.14]">
            <div className="flex items-center justify-between">
              <span className="text-xs font-medium text-zinc-500 dark:text-zinc-400">
                邮箱账号 / 别名
              </span>
              <span className="flex h-8 w-8 items-center justify-center rounded-lg border border-violet-500/20 bg-violet-500/10 text-violet-600 dark:text-violet-400">
                <Users className="h-4 w-4" />
              </span>
            </div>
            <div className="mt-3 flex items-baseline gap-2">
              <span className="text-2xl font-bold tracking-tight text-zinc-950 tabular-nums dark:text-white">
                {data?.mailboxes.total ?? 0}
              </span>
              <span className="text-xs text-zinc-500 dark:text-zinc-400">
                + {data?.mailboxes.aliases ?? 0} 隐私别名
              </span>
            </div>
            <div className="mt-3">
              <QuotaBar
                usedBytes={data?.storage?.usedBytes ?? 0}
                quotaBytes={data?.storage?.quotaBytes ?? 0}
                compact
              />
            </div>
          </Card>

          {/* KPI 3: Indexed Messages & 24h Traffic */}
          <Card className="group p-4.5 hover:border-zinc-300/90 dark:hover:border-white/[0.14]">
            <div className="flex items-center justify-between">
              <span className="text-xs font-medium text-zinc-500 dark:text-zinc-400">
                入站已索引邮件
              </span>
              <span className="flex h-8 w-8 items-center justify-center rounded-lg border border-emerald-500/20 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400">
                <Mail className="h-4 w-4" />
              </span>
            </div>
            <div className="mt-3 flex items-baseline justify-between gap-2">
              <span className="text-2xl font-bold tracking-tight text-zinc-950 tabular-nums dark:text-white">
                {(data?.messages.total ?? 0).toLocaleString()}
              </span>
              <Badge variant={(data?.messages.last24h ?? 0) > 0 ? 'success' : 'neutral'}>
                24h +{data?.messages.last24h ?? 0}
              </Badge>
            </div>
            <div className="mt-3.5 flex items-center justify-between border-t border-zinc-100 pt-2.5 text-[11px] dark:border-white/[0.06]">
              <span className="inline-flex items-center gap-1 text-zinc-500 dark:text-zinc-400">
                <Star className="h-3 w-3 fill-amber-400 text-amber-400" />
                {data?.messages.starred ?? 0} 星标 · {data?.messages.unread ?? 0} 未读
              </span>
              <Link
                to="/mail"
                className="inline-flex items-center gap-0.5 font-medium text-emerald-600 transition-colors hover:text-emerald-500 dark:text-emerald-400 dark:hover:text-emerald-300"
              >
                收件箱
                <ArrowUpRight className="h-3 w-3" />
              </Link>
            </div>
          </Card>

          {/* KPI 4: Quarantine & Protection */}
          <Card className="group p-4.5 hover:border-zinc-300/90 dark:hover:border-white/[0.14]">
            <div className="flex items-center justify-between">
              <span className="text-xs font-medium text-zinc-500 dark:text-zinc-400">
                隔离区与自动规则
              </span>
              <span className="flex h-8 w-8 items-center justify-center rounded-lg border border-amber-500/20 bg-amber-500/10 text-amber-600 dark:text-amber-400">
                <ShieldAlert className="h-4 w-4" />
              </span>
            </div>
            <div className="mt-3 flex items-baseline gap-2">
              <span className="text-2xl font-bold tracking-tight text-zinc-950 tabular-nums dark:text-white">
                {data?.messages.junk ?? 0}
              </span>
              <span className="text-xs text-zinc-500 dark:text-zinc-400">封隔离待审</span>
            </div>
            <div className="mt-3.5 flex items-center justify-between border-t border-zinc-100 pt-2.5 text-[11px] dark:border-white/[0.06]">
              <span className="text-zinc-500 dark:text-zinc-400">
                已启用 {data?.ops?.rulesEnabled ?? 0} 条分拣规则
              </span>
              <Link
                to="/quarantine"
                className="inline-flex items-center gap-0.5 font-medium text-amber-600 transition-colors hover:text-amber-500 dark:text-amber-400 dark:hover:text-amber-300"
              >
                审核释放
                <ArrowUpRight className="h-3 w-3" />
              </Link>
            </div>
          </Card>
        </div>
      )}

      {/* Middle Row: 7-Day Traffic Chart + Operations Control Plane Summary */}
      <div className="grid gap-5 lg:grid-cols-12">
        <Card className="lg:col-span-7">
          <CardHeader>
            <div>
              <CardTitle>7 日入站收件流量趋势</CardTitle>
              <CardDescription>基于 PostgreSQL 实时索引统计的全站入站投递量</CardDescription>
            </div>
            <Button variant="outline" size="xs" onClick={() => navigate('/logs')}>
              投递流水
              <ArrowRight className="h-3 w-3" />
            </Button>
          </CardHeader>
          <CardContent>
            {dailyVolume.length > 0 ? (
              <TrafficChart data={dailyVolume} />
            ) : (
              <div className="py-12 text-center text-xs text-zinc-400 dark:text-zinc-500">
                正在加载流量趋势…
              </div>
            )}
          </CardContent>
        </Card>

        {superAdmin && <Card className="lg:col-span-5">
          <CardHeader>
            <div>
              <CardTitle>邮局模块运行态势</CardTitle>
              <CardDescription>核心分拣、中继与开放集成实时状态入口</CardDescription>
            </div>
            <span className="inline-flex items-center gap-1.5 rounded-md border border-zinc-200/80 bg-zinc-50 px-2 py-0.5 font-mono text-[11px] text-zinc-600 dark:border-white/[0.08] dark:bg-white/[0.03] dark:text-zinc-400">
              <HardDrive className="h-3 w-3 text-zinc-400" />
              DB {formatBytes(data?.storage?.dbBytes ?? 0)}
            </span>
          </CardHeader>
          <CardContent className="grid grid-cols-2 gap-2.5">
            {[
              {
                label: '入站分拣规则',
                value: `${data?.ops?.rulesEnabled ?? 0} 条启用`,
                icon: Filter,
                tone: 'border-indigo-500/20 bg-indigo-500/10 text-indigo-600 dark:text-indigo-400',
                to: '/rules',
              },
              {
                label: '发信中继 [Beta]',
                value: `${data?.ops?.relaysEnabled ?? 0} 条通道`,
                icon: Send,
                tone: 'border-violet-500/20 bg-violet-500/10 text-violet-600 dark:text-violet-400',
                to: '/relays',
              },
              {
                label: 'API 密钥',
                value: `${data?.ops?.apiKeysActive ?? 0} 个有效`,
                icon: KeyRound,
                tone: 'border-emerald-500/20 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400',
                to: '/integrations',
              },
              {
                label: 'Webhook 订阅',
                value: `${data?.ops?.webhooksActive ?? 0} 个推送`,
                icon: Webhook,
                tone: 'border-amber-500/20 bg-amber-500/10 text-amber-600 dark:text-amber-400',
                to: '/integrations',
              },
            ].map((tile) => {
              const Icon = tile.icon
              return (
                <button
                  key={tile.label}
                  type="button"
                  onClick={() => navigate(tile.to)}
                  className="group flex items-center gap-3 rounded-xl border border-zinc-200/80 bg-zinc-50/70 p-3 text-left transition-all hover:border-zinc-300 hover:bg-white hover:shadow-[0_2px_10px_rgba(0,0,0,0.04)] dark:border-white/[0.07] dark:bg-white/[0.02] dark:hover:border-white/[0.15] dark:hover:bg-white/[0.045] cursor-pointer"
                >
                  <span
                    className={cn(
                      'flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border',
                      tile.tone,
                    )}
                  >
                    <Icon className="h-4 w-4" />
                  </span>
                  <div className="min-w-0 flex-1">
                    <p className="truncate text-[11px] font-medium text-zinc-500 dark:text-zinc-400">
                      {tile.label}
                    </p>
                    <p className="mt-0.5 truncate text-xs font-semibold text-zinc-900 dark:text-zinc-100">
                      {tile.value}
                    </p>
                  </div>
                  <ArrowUpRight className="h-3.5 w-3.5 shrink-0 text-zinc-300 transition-all group-hover:translate-x-0.5 group-hover:-translate-y-0.5 group-hover:text-zinc-500 dark:text-zinc-700 dark:group-hover:text-zinc-400" />
                </button>
              )
            })}
          </CardContent>
        </Card>}
      </div>

      {/* Bottom Row: Recent Mail Stream + Core Services & DNS Watchlist */}
      <div className="grid gap-5 lg:grid-cols-12">
        <Card className="lg:col-span-8">
          <CardHeader>
            <div>
              <CardTitle>最近全站来信</CardTitle>
              <CardDescription>实时汇聚所有纳管邮箱的入站邮件，点击直达正文阅读</CardDescription>
            </div>
            <Button variant="outline" size="xs" onClick={() => navigate('/mail')}>
              全部邮件
              <ArrowRight className="h-3 w-3" />
            </Button>
          </CardHeader>
          <div className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
            {overview.isPending ? (
              <div className="space-y-3 p-5">
                {[0, 1, 2].map((i) => (
                  <Skeleton key={i} className="h-14 w-full" />
                ))}
              </div>
            ) : recentMessages.length === 0 ? (
              <EmptyState
                icon={<Inbox className="h-5 w-5" />}
                title="暂无已索引邮件"
                description="向任意已启用域名的邮箱发送测试邮件后，来信会自动同步并展示在此处。"
                action={
                  <Button variant="outline" size="sm" onClick={() => navigate('/domains')}>
                    检查域名 MX 配置
                  </Button>
                }
              />
            ) : (
              recentMessages.map((msg) => {
                const sender = parseSender(msg.from)
                return (
                  <button
                    key={`${msg.mailboxId}:${msg.id}`}
                    type="button"
                    onClick={() =>
                      navigate(
                        `/mail?mailbox=${encodeURIComponent(msg.mailboxId)}&message=${encodeURIComponent(msg.id)}&folder=all${msg.mailboxUid ? `&mailboxUid=${encodeURIComponent(msg.mailboxUid)}` : ''}`,
                      )
                    }
                    className="group flex w-full items-start gap-3.5 px-5 py-3.5 text-left transition-colors hover:bg-zinc-50/90 dark:hover:bg-white/[0.025] cursor-pointer"
                  >
                    <div
                      className={cn(
                        'mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-full text-xs font-semibold',
                        avatarStyle(sender.email),
                      )}
                    >
                      {avatarInitial(msg.from)}
                    </div>
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center justify-between gap-2">
                        <div className="flex min-w-0 items-center gap-2">
                          {msg.unread && (
                            <span className="h-2 w-2 shrink-0 rounded-full bg-indigo-500 shadow-[0_0_6px_rgba(99,102,241,0.65)]" />
                          )}
                          <span
                            className={cn(
                              'truncate text-xs',
                              msg.unread
                                ? 'font-semibold text-zinc-950 dark:text-white'
                                : 'font-medium text-zinc-700 dark:text-zinc-300',
                            )}
                          >
                            {sender.name}
                          </span>
                          <span className="hidden truncate font-mono text-[11px] text-zinc-400 dark:text-zinc-500 sm:inline">
                            {sender.email}
                          </span>
                        </div>
                        <span className="shrink-0 font-mono text-[11px] text-zinc-400 tabular-nums dark:text-zinc-500">
                          {formatRelativeTime(msg.receivedAt)}
                        </span>
                      </div>
                      <p
                        className={cn(
                          'mt-0.5 truncate text-[13.5px]',
                          msg.unread
                            ? 'font-semibold text-zinc-950 dark:text-white'
                            : 'text-zinc-700 dark:text-zinc-200',
                        )}
                      >
                        {msg.subject || '（无主题）'}
                      </p>
                      <div className="mt-1.5 flex items-center gap-2">
                        <span className="inline-flex items-center rounded-md border border-zinc-200/80 bg-zinc-100/80 px-1.5 py-0.5 font-mono text-[10px] font-medium text-zinc-600 dark:border-white/[0.07] dark:bg-white/[0.04] dark:text-zinc-300">
                          {msg.address}
                        </span>
                        {msg.hasAttachments && (
                          <Paperclip className="h-3 w-3 shrink-0 text-zinc-400" />
                        )}
                        <span className="truncate text-xs text-zinc-400 dark:text-zinc-500">
                          {msg.snippet}
                        </span>
                      </div>
                    </div>
                  </button>
                )
              })
            )}
          </div>
        </Card>

        {/* Right Column: Core Infrastructure + Domain DNS Watchlist */}
        <div className="space-y-5 lg:col-span-4">
          <Card>
            <CardHeader>
              <div>
                <CardTitle>核心组件健康</CardTitle>
                <CardDescription>实时探针每 30 秒自动检测</CardDescription>
              </div>
              <Button
                variant="ghost"
                size="icon"
                onClick={() => void status.refetch()}
                aria-label="刷新探针"
              >
                <RefreshCw className={cn('h-3.5 w-3.5', status.isFetching && 'animate-spin')} />
              </Button>
            </CardHeader>
            <CardContent className="space-y-2.5">
              {(
                [
                  ['postgres', 'PostgreSQL 17 索引库', '全文检索、审计与配置元数据', Database],
                  ['stalwart', 'Stalwart 邮件内核', 'SMTP / IMAP / JMAP / DKIM / Quota', Server],
                ] as const
              ).map(([key, title, desc, Icon]) => {
                const state = status.data?.components?.[key]
                const isReady = state === 'ready'
                return (
                  <div
                    key={key}
                    className="flex items-center justify-between gap-3 rounded-xl border border-zinc-200/75 bg-zinc-50/75 px-3.5 py-2.5 dark:border-white/[0.06] dark:bg-white/[0.02]"
                  >
                    <div className="flex min-w-0 items-center gap-2.5">
                      <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-zinc-200/80 bg-white text-zinc-500 dark:border-white/[0.08] dark:bg-white/[0.04] dark:text-zinc-400">
                        <Icon className="h-3.5 w-3.5" />
                      </span>
                      <div className="min-w-0">
                        <p className="truncate text-xs font-semibold text-zinc-900 dark:text-zinc-100">
                          {title}
                        </p>
                        <p className="truncate text-[11px] text-zinc-500 dark:text-zinc-400">
                          {desc}
                        </p>
                      </div>
                    </div>
                    <Badge
                      variant={
                        status.isPending
                          ? 'neutral'
                          : isReady
                            ? 'success'
                            : state === 'unconfigured'
                              ? 'warning'
                              : 'danger'
                      }
                      dot
                    >
                      {status.isPending
                        ? '检测中'
                        : isReady
                          ? '正常'
                          : state === 'unconfigured'
                            ? '未配置'
                            : '异常'}
                    </Badge>
                  </div>
                )
              })}
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <div>
                <CardTitle>域名 DNS 巡检</CardTitle>
                <CardDescription>MX / SPF / DKIM / DMARC 生效概览</CardDescription>
              </div>
              <Link
                to="/domains"
                className="inline-flex items-center gap-0.5 text-xs font-medium text-indigo-600 transition-colors hover:text-indigo-500 dark:text-indigo-400 dark:hover:text-indigo-300"
              >
                全部
                <ArrowUpRight className="h-3 w-3" />
              </Link>
            </CardHeader>
            <div className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
              {domains.length === 0 ? (
                <div className="p-6 text-center text-xs text-zinc-500 dark:text-zinc-400">
                  尚未接入域名
                </div>
              ) : (
                domains.slice(0, 6).map((domain) => (
                  <button
                    key={domain.id}
                    type="button"
                    onClick={() => navigate(`/domains?selected=${encodeURIComponent(domain.id)}`)}
                    className="flex w-full items-center justify-between gap-2 px-5 py-3 text-left transition-colors hover:bg-zinc-50/90 dark:hover:bg-white/[0.025] cursor-pointer"
                  >
                    <div className="min-w-0">
                      <p className="truncate font-mono text-xs font-semibold text-zinc-900 dark:text-zinc-100">
                        {domain.name}
                      </p>
                      <p className="mt-0.5 text-[11px] text-zinc-500 tabular-nums dark:text-zinc-400">
                        {domain.mailboxCount ?? 0} 邮箱 · DKIM {domain.dkimCount}
                      </p>
                    </div>
                    {domain.health === 'ok' ? (
                      <Badge variant="success">
                        <CheckCircle2 className="h-3 w-3" />
                        正常
                      </Badge>
                    ) : domain.health === 'attention' ? (
                      <Badge variant="warning">
                        <AlertTriangle className="h-3 w-3" />
                        待处理
                      </Badge>
                    ) : (
                      <Badge variant="neutral">未检查</Badge>
                    )}
                  </button>
                ))
              )}
            </div>
          </Card>
        </div>
      </div>
    </div>
  )
}
