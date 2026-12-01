import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from 'react-router-dom'
import {
  Activity,
  AlertTriangle,
  ArrowRight,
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
import { QuotaBar } from '../components/ui/QuotaBar'
import { TrafficChart } from '../components/ui/TrafficChart'
import { useToast } from '../components/ui/Toast'
import { cn } from '../lib/cn'
import { avatarInitial, avatarStyle, formatBytes, formatRelativeTime, parseSender } from '../lib/format'

export function DashboardPage({ username }: { username: string }) {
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
    <div className="space-y-5">
      {/* Page Header */}
      <div className="flex flex-wrap items-center justify-between gap-4 rounded-xl border border-slate-200/90 bg-white px-5 py-4 shadow-2xs dark:border-slate-800 dark:bg-slate-900/90">
        <div>
          <div className="flex flex-wrap items-center gap-2.5">
            <h1 className="text-lg font-bold tracking-tight text-slate-900 dark:text-slate-100">
              邮局运行控制总览
            </h1>
            <Badge variant={status.data?.ready ? 'success' : 'warning'} dot>
              {status.data?.ready ? '核心引擎在线' : '内核状态检查中'}
            </Badge>
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2 text-xs text-slate-500 dark:text-slate-400">
            <span>全局掌控托管域名、配额用量、入站规则、隔离安全与开放集成状态</span>
            {data?.mxHost && (
              <>
                <span className="text-slate-300 dark:text-slate-700">·</span>
                <span className="inline-flex items-center gap-1 rounded border border-slate-200 bg-slate-50 px-2 py-0.5 font-mono text-[11px] text-slate-700 dark:border-slate-700 dark:bg-slate-800/80 dark:text-slate-300">
                  MX: {data.mxHost}
                  <CopyButton value={data.mxHost} toastLabel="MX 主机名" iconOnly className="h-4 w-4" />
                </span>
              </>
            )}
          </div>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button variant="outline" size="sm" onClick={() => navigate('/diagnostics')}>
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
          </Button>
          <Button size="sm" onClick={() => navigate('/mailboxes?create=1')}>
            <Plus className="h-3.5 w-3.5" />
            创建邮箱
          </Button>
        </div>
      </div>

      {/* Top 4 Mailcow/Poste.io Color-Accented KPI Cards */}
      {overview.isPending ? (
        <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
          {[0, 1, 2, 3].map((idx) => (
            <Card key={idx} className="p-5">
              <Skeleton className="h-4 w-24" />
              <Skeleton className="mt-3 h-8 w-20" />
              <Skeleton className="mt-2 h-3 w-32" />
            </Card>
          ))}
        </div>
      ) : overview.isError ? (
        <Card className="border-rose-200 bg-rose-50/70 p-5 dark:border-rose-500/30 dark:bg-rose-500/10">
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
          <Card className="border-t-2 border-t-sky-500 p-4.5">
            <div className="flex items-center justify-between">
              <span className="text-xs font-semibold text-slate-500 dark:text-slate-400">托管域名 / DNS 合规</span>
              <span className="flex h-8 w-8 items-center justify-center rounded-lg bg-sky-50 text-sky-600 dark:bg-sky-500/15 dark:text-sky-400">
                <Globe className="h-4 w-4" />
              </span>
            </div>
            <div className="mt-2.5 flex items-baseline justify-between gap-2">
              <div className="flex items-baseline gap-2">
                <span className="text-2xl font-bold tracking-tight text-slate-900 tabular-nums dark:text-white">
                  {dnsTotal}
                </span>
                <span className="text-xs text-slate-500 dark:text-slate-400">
                  {data?.domains.enabled ?? 0} 启用
                </span>
              </div>
              <Badge variant={dnsScore === 100 && dnsTotal > 0 ? 'success' : 'warning'}>
                DNS {dnsScore}%
              </Badge>
            </div>
            <div className="mt-3 flex items-center justify-between border-t border-slate-100 pt-2.5 text-[11px] dark:border-slate-800">
              <span className="text-slate-500 dark:text-slate-400">
                正常 {dnsOk} · 待处理 {data?.domains.dnsAttention ?? 0}
              </span>
              <Link to="/domains" className="font-semibold text-sky-600 hover:underline dark:text-sky-400">
                域名池 →
              </Link>
            </div>
          </Card>

          {/* KPI 2: Mailboxes & Quota Storage */}
          <Card className="border-t-2 border-t-indigo-500 p-4.5">
            <div className="flex items-center justify-between">
              <span className="text-xs font-semibold text-slate-500 dark:text-slate-400">邮箱账号 / 别名</span>
              <span className="flex h-8 w-8 items-center justify-center rounded-lg bg-indigo-50 text-indigo-600 dark:bg-indigo-500/15 dark:text-indigo-400">
                <Users className="h-4 w-4" />
              </span>
            </div>
            <div className="mt-2.5 flex items-baseline gap-2">
              <span className="text-2xl font-bold tracking-tight text-slate-900 tabular-nums dark:text-white">
                {data?.mailboxes.total ?? 0}
              </span>
              <span className="text-xs text-slate-500 dark:text-slate-400">
                + {data?.mailboxes.aliases ?? 0} 隐私别名
              </span>
            </div>
            <div className="mt-2.5">
              <QuotaBar
                usedBytes={data?.storage?.usedBytes ?? 0}
                quotaBytes={data?.storage?.quotaBytes ?? 0}
                compact
              />
            </div>
          </Card>

          {/* KPI 3: Indexed Messages & 24h Traffic */}
          <Card className="border-t-2 border-t-emerald-500 p-4.5">
            <div className="flex items-center justify-between">
              <span className="text-xs font-semibold text-slate-500 dark:text-slate-400">入站已索引邮件</span>
              <span className="flex h-8 w-8 items-center justify-center rounded-lg bg-emerald-50 text-emerald-600 dark:bg-emerald-500/15 dark:text-emerald-400">
                <Mail className="h-4 w-4" />
              </span>
            </div>
            <div className="mt-2.5 flex items-baseline gap-2">
              <span className="text-2xl font-bold tracking-tight text-slate-900 tabular-nums dark:text-white">
                {(data?.messages.total ?? 0).toLocaleString()}
              </span>
              <Badge variant={(data?.messages.last24h ?? 0) > 0 ? 'success' : 'neutral'}>
                24h +{data?.messages.last24h ?? 0}
              </Badge>
            </div>
            <div className="mt-3 flex items-center justify-between border-t border-slate-100 pt-2.5 text-[11px] dark:border-slate-800">
              <span className="inline-flex items-center gap-1 text-slate-500 dark:text-slate-400">
                <Star className="h-3 w-3 fill-amber-400 text-amber-400" />
                {data?.messages.starred ?? 0} 星标 · {data?.messages.unread ?? 0} 未读
              </span>
              <Link to="/mail" className="font-semibold text-emerald-600 hover:underline dark:text-emerald-400">
                收件箱 →
              </Link>
            </div>
          </Card>

          {/* KPI 4: Quarantine & Protection */}
          <Card className="border-t-2 border-t-amber-500 p-4.5">
            <div className="flex items-center justify-between">
              <span className="text-xs font-semibold text-slate-500 dark:text-slate-400">隔离区与自动规则</span>
              <span className="flex h-8 w-8 items-center justify-center rounded-lg bg-amber-50 text-amber-600 dark:bg-amber-500/15 dark:text-amber-400">
                <ShieldAlert className="h-4 w-4" />
              </span>
            </div>
            <div className="mt-2.5 flex items-baseline gap-2">
              <span className="text-2xl font-bold tracking-tight text-slate-900 tabular-nums dark:text-white">
                {data?.messages.junk ?? 0}
              </span>
              <span className="text-xs text-slate-500 dark:text-slate-400">封隔离待审</span>
            </div>
            <div className="mt-3 flex items-center justify-between border-t border-slate-100 pt-2.5 text-[11px] dark:border-slate-800">
              <span className="text-slate-500 dark:text-slate-400">
                已启用 {data?.ops?.rulesEnabled ?? 0} 条分拣规则
              </span>
              <Link to="/quarantine" className="font-semibold text-amber-600 hover:underline dark:text-amber-400">
                审核释放 →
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
              <div className="py-10 text-center text-xs text-slate-400">正在加载流量趋势…</div>
            )}
          </CardContent>
        </Card>

        <Card className="lg:col-span-5">
          <CardHeader>
            <div>
              <CardTitle>邮局模块运行态势</CardTitle>
              <CardDescription>Mailcow / Poste.io 风格全链路控台快速总览</CardDescription>
            </div>
            <span className="inline-flex items-center gap-1 font-mono text-[11px] text-slate-500 dark:text-slate-400">
              <HardDrive className="h-3.5 w-3.5" />
              DB {formatBytes(data?.storage?.dbBytes ?? 0)}
            </span>
          </CardHeader>
          <CardContent className="grid grid-cols-2 gap-2.5">
            {[
              {
                label: '入站分拣规则',
                value: `${data?.ops?.rulesEnabled ?? 0} 条启用`,
                icon: Filter,
                tone: 'text-sky-600 bg-sky-50 dark:bg-sky-500/15 dark:text-sky-400',
                to: '/rules',
              },
              {
                label: '发信中继 [Beta]',
                value: `${data?.ops?.relaysEnabled ?? 0} 条通道`,
                icon: Send,
                tone: 'text-violet-600 bg-violet-50 dark:bg-violet-500/15 dark:text-violet-400',
                to: '/relays',
              },
              {
                label: 'API 密钥',
                value: `${data?.ops?.apiKeysActive ?? 0} 个有效`,
                icon: KeyRound,
                tone: 'text-emerald-600 bg-emerald-50 dark:bg-emerald-500/15 dark:text-emerald-400',
                to: '/integrations',
              },
              {
                label: 'Webhook 订阅',
                value: `${data?.ops?.webhooksActive ?? 0} 个推送`,
                icon: Webhook,
                tone: 'text-amber-600 bg-amber-50 dark:bg-amber-500/15 dark:text-amber-400',
                to: '/integrations',
              },
            ].map((tile) => {
              const Icon = tile.icon
              return (
                <button
                  key={tile.label}
                  type="button"
                  onClick={() => navigate(tile.to)}
                  className="flex items-center gap-3 rounded-lg border border-slate-200/80 bg-slate-50/70 p-3 text-left transition-colors hover:border-slate-300 hover:bg-white dark:border-slate-800 dark:bg-slate-950/40 dark:hover:border-slate-700 dark:hover:bg-slate-800/60 cursor-pointer"
                >
                  <span className={cn('flex h-9 w-9 shrink-0 items-center justify-center rounded-lg', tile.tone)}>
                    <Icon className="h-4 w-4" />
                  </span>
                  <div className="min-w-0">
                    <p className="truncate text-[11px] font-medium text-slate-500 dark:text-slate-400">
                      {tile.label}
                    </p>
                    <p className="mt-0.5 truncate text-xs font-bold text-slate-900 dark:text-slate-100">
                      {tile.value}
                    </p>
                  </div>
                </button>
              )
            })}
          </CardContent>
        </Card>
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
          <div className="divide-y divide-slate-100 dark:divide-slate-800/80">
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
                        `/mail?mailbox=${encodeURIComponent(msg.mailboxId)}&message=${encodeURIComponent(msg.id)}&folder=all`,
                      )
                    }
                    className="flex w-full items-start gap-3.5 px-5 py-3.5 text-left transition-colors hover:bg-slate-50/90 dark:hover:bg-slate-800/50 cursor-pointer"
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
                            <span className="h-2 w-2 shrink-0 rounded-full bg-sky-500" />
                          )}
                          <span
                            className={cn(
                              'truncate text-xs',
                              msg.unread
                                ? 'font-semibold text-slate-900 dark:text-white'
                                : 'font-medium text-slate-700 dark:text-slate-300',
                            )}
                          >
                            {sender.name}
                          </span>
                          <span className="hidden truncate font-mono text-[11px] text-slate-400 sm:inline">
                            {sender.email}
                          </span>
                        </div>
                        <span className="shrink-0 text-[11px] text-slate-400 tabular-nums">
                          {formatRelativeTime(msg.receivedAt)}
                        </span>
                      </div>
                      <p
                        className={cn(
                          'mt-0.5 truncate text-sm',
                          msg.unread
                            ? 'font-semibold text-slate-900 dark:text-white'
                            : 'text-slate-700 dark:text-slate-200',
                        )}
                      >
                        {msg.subject || '（无主题）'}
                      </p>
                      <div className="mt-1 flex items-center gap-2">
                        <span className="inline-flex items-center rounded bg-slate-100 px-1.5 py-0.5 font-mono text-[10px] font-medium text-slate-600 dark:bg-slate-800 dark:text-slate-300">
                          {msg.address}
                        </span>
                        {msg.hasAttachments && (
                          <Paperclip className="h-3 w-3 shrink-0 text-slate-400" />
                        )}
                        <span className="truncate text-xs text-slate-400">{msg.snippet}</span>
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
                    className="flex items-center justify-between gap-3 rounded-lg border border-slate-100 bg-slate-50/70 px-3.5 py-2.5 dark:border-slate-800 dark:bg-slate-900/50"
                  >
                    <div className="flex min-w-0 items-center gap-2.5">
                      <Icon className="h-4 w-4 shrink-0 text-slate-500 dark:text-slate-400" />
                      <div className="min-w-0">
                        <p className="truncate text-xs font-semibold text-slate-800 dark:text-slate-100">
                          {title}
                        </p>
                        <p className="truncate text-[11px] text-slate-500 dark:text-slate-400">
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
                className="text-xs font-semibold text-sky-600 hover:underline dark:text-sky-400"
              >
                全部 →
              </Link>
            </CardHeader>
            <div className="divide-y divide-slate-100 dark:divide-slate-800/80">
              {domains.length === 0 ? (
                <div className="p-5 text-center text-xs text-slate-500 dark:text-slate-400">
                  尚未接入域名
                </div>
              ) : (
                domains.slice(0, 6).map((domain) => (
                  <button
                    key={domain.id}
                    type="button"
                    onClick={() => navigate(`/domains?selected=${encodeURIComponent(domain.id)}`)}
                    className="flex w-full items-center justify-between gap-2 px-5 py-3 text-left transition-colors hover:bg-slate-50 dark:hover:bg-slate-800/50 cursor-pointer"
                  >
                    <div className="min-w-0">
                      <p className="truncate font-mono text-xs font-semibold text-slate-900 dark:text-slate-100">
                        {domain.name}
                      </p>
                      <p className="mt-0.5 text-[11px] text-slate-500 dark:text-slate-400 tabular-nums">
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
