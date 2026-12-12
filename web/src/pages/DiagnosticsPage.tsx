import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  Cpu,
  Database,
  Globe,
  HardDrive,
  Lock,
  Network,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  XCircle,
} from 'lucide-react'
import { api } from '../api/client'
import { useDiagnostics, useRuntime } from '../api/queries'
import type { DiagnosticsReport, RuntimeReport } from '../api/types'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '../components/ui/Card'
import { Skeleton } from '../components/ui/EmptyState'
import { PageHeader } from '../components/ui/PageHeader'
import { QuotaBar } from '../components/ui/QuotaBar'
import { useToast } from '../components/ui/Toast'
import { cn } from '../lib/cn'
import { formatBytes, formatFullTime } from '../lib/format'

function formatUptime(sec: number): string {
  const days = Math.floor(sec / 86400)
  const hrs = Math.floor((sec % 86400) / 3600)
  const mins = Math.floor((sec % 3600) / 60)
  if (days > 0) return `${days}天 ${hrs}小时 ${mins}分`
  if (hrs > 0) return `${hrs}小时 ${mins}分`
  return `${Math.max(1, mins)}分钟`
}

function RuntimeHealth({ username }: { username: string }) {
  const runtime = useRuntime(username)
  return (
    <Card>
      <CardHeader className="flex-wrap gap-2">
        <div>
          <CardTitle className="flex items-center gap-1.5">
            <Activity className="h-4 w-4 text-emerald-500" />运行时健康与后台队列
          </CardTitle>
          <CardDescription>每 15 秒刷新 · {runtime.dataUpdatedAt ? formatFullTime(new Date(runtime.dataUpdatedAt).toISOString()) : '等待采样'}</CardDescription>
        </div>
        <Button size="sm" loading={runtime.isFetching} onClick={() => runtime.refetch()}>
          <RefreshCw className="h-3.5 w-3.5" />刷新运行状态
        </Button>
      </CardHeader>
      <CardContent>
        {runtime.isPending && <Skeleton className="h-32 w-full" />}
        {runtime.isError && <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">运行状态刷新失败：{runtime.error.message}</p>}
        {runtime.data && <RuntimeMetrics {...runtime.data} />}
      </CardContent>
    </Card>
  )
}

function RuntimeMetrics({ scheduler: s, webhooks: hooks, rules, usageRefresh: usage, sse, database: db }: RuntimeReport) {
  const percent = Math.round(100 * db.poolAcquired / Math.max(1, db.poolMax))
  return (
    <div className="grid gap-5 text-xs leading-6 text-zinc-600 tabular-nums dark:text-zinc-300 md:grid-cols-2 xl:grid-cols-3">
      <div className="space-y-3">
        <div>
          <div className="flex flex-wrap items-center justify-between gap-1">
            <strong>同步调度 · {s.total} 个邮箱</strong>
            {s.overdue > 0 ? <Badge variant="warning" dot>{s.overdue} 个逾期 · 最长 {s.oldestOverdueSec} 秒</Badge> : <Badge variant="success" dot>无逾期</Badge>}
          </div>
          <p className="font-mono">Hot {s.hot} / Warm {s.warm} / Cold {s.cold}</p>
          <p>运行 {s.running} · 排队 {s.queued} · 退避 {s.backoffCount}</p>
          <p>累计 {s.totalSyncs} · 错误 {s.errorSyncs} · 平均 {s.avgSyncMs.toFixed(1)} ms</p>
        </div>
        <div>
          <div className="flex flex-wrap items-center justify-between gap-1">
            <strong>Webhook</strong>
            <Badge variant={hooks.oldestDueSec > 0 ? 'warning' : 'success'} dot>
              {hooks.oldestDueSec > 0 ? `投递延迟 ${hooks.oldestDueSec} 秒` : '无投递延迟'}
            </Badge>
          </div>
          <p>待投递 {hooks.pending} · 重试 {hooks.retrying} · 投递中 {hooks.delivering}</p>
          <p>近 24 小时失败 {hooks.failed24h}</p>
        </div>
      </div>
      <dl className="space-y-3">
        <div><dt className="font-semibold">收件规则 · 排队 {rules.queued}</dt>
          <dd>执行 {rules.executed} · 错误 {rules.errors} · 丢弃 {rules.dropped}</dd></div>
        <div><dt className="font-semibold">用量刷新 · 排队 {usage.queued}</dt>
          <dd>运行 {usage.active} · 丢弃 {usage.dropped}</dd></div>
        <div><dt className="font-semibold">SSE 实时连接 {sse.activeConnections}</dt>
          <dd>丢弃事件 {sse.droppedEvents}</dd></div>
      </dl>
      <div className="min-w-0 md:col-span-2 xl:col-span-1">
        <div className="flex flex-wrap justify-between"><strong>PostgreSQL 连接池</strong><span>{db.poolAcquired} / {db.poolMax} · {percent}%</span></div>
        <div role="progressbar" aria-label="连接池使用率" aria-valuenow={percent} className="my-1 h-1.5 overflow-hidden rounded-full bg-zinc-200 dark:bg-white/10">
          <div className={cn('h-full', percent >= 85 ? 'bg-amber-500' : 'bg-emerald-500')} style={{ width: `${percent}%` }} />
        </div>
        <p>已建立 {db.poolTotal} · 空闲 {db.poolIdle}</p>
        <strong>占用空间最大的 5 张表</strong>
        {db.largestTables.slice(0, 5).map(({ name, bytes }) => (
          <div key={name} className="flex justify-between gap-2 font-mono text-[11px]">
            <span className="break-all">{name}</span><span className="shrink-0">{formatBytes(bytes)}</span>
          </div>
        ))}
      </div>
    </div>
  )
}

export function DiagnosticsPage({ username }: { username: string }) {
  const client = useQueryClient()
  const toast = useToast()
  const diagQuery = useDiagnostics(username, true)

  const runMutation = useMutation({
    mutationFn: () => api<DiagnosticsReport>('/api/v1/admin/diagnostics/run', 'POST', {}),
    onSuccess: (report) => {
      client.setQueryData(['ops', username, 'diagnostics'], report)
      toast.success('邮局全面体检完成', `已扫描 ${report.dnsbl.length} 个黑名单与 ${report.tlsChecks.length} 个 TLS 端点`)
    },
    onError: (err) => toast.error('体检执行失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  const report = diagQuery.data
  const rblClean = report?.dnsbl.filter((x) => x.status === 'clean').length ?? 0
  const rblListed = report?.dnsbl.filter((x) => x.status === 'listed').length ?? 0
  const tlsOk = report?.tlsChecks.filter((x) => x.status === 'ok').length ?? 0
  const portsOpen = report?.portChecks.filter((x) => x.status === 'open').length ?? 0

  return (
    <div className="animate-mcms-fade-up space-y-5">
      <PageHeader
        title="邮局体检与诊断中心"
        glow="emerald"
        badge={
          report ? (
            <Badge variant={rblListed === 0 ? 'success' : 'danger'} dot>
              {rblListed === 0 ? 'IP 声誉良好' : `命中 ${rblListed} 项黑名单`}
            </Badge>
          ) : undefined
        }
        description="实时执行 6 大国际 DNSBL 黑名单扫描、MX/PTR 反向解析、TLS 证书到期倒计时与内外网端口连通性探测。"
        actions={
          <>
            {report?.checkedAt && (
              <span className="hidden font-mono text-[11px] text-zinc-400 dark:text-zinc-500 sm:inline">
                上次体检：{formatFullTime(report.checkedAt)}
              </span>
            )}
            <Button
              size="sm"
              loading={runMutation.isPending || diagQuery.isFetching}
              onClick={() => runMutation.mutate()}
            >
              <RefreshCw className="h-3.5 w-3.5" />
              立即重新体检
            </Button>
          </>
        }
      />

      <RuntimeHealth username={username} />

      {diagQuery.isPending ? (
        <div className="grid gap-4 md:grid-cols-3">
          {[0, 1, 2].map((i) => (
            <Card key={i} className="p-5">
              <Skeleton className="h-5 w-32" />
              <Skeleton className="mt-3 h-16 w-full" />
            </Card>
          ))}
        </div>
      ) : diagQuery.isError ? (
        <Card className="border-rose-200 bg-rose-50/70 p-5 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300">
          无法获取体检数据：{diagQuery.error.message}
        </Card>
      ) : report ? (
        <>
          {/* Summary Strip */}
          <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
            <Card className="p-4.5 hover:border-zinc-300/90 dark:hover:border-white/[0.14]">
              <div className="flex items-center justify-between text-xs font-medium text-zinc-500 dark:text-zinc-400">
                <span>MX 主机与公网 IP</span>
                <span className="flex h-7 w-7 items-center justify-center rounded-lg border border-sky-500/20 bg-sky-500/10 text-sky-600 dark:text-sky-400">
                  <Globe className="h-3.5 w-3.5" />
                </span>
              </div>
              <p className="mt-2.5 truncate font-mono text-sm font-bold text-zinc-950 dark:text-white">
                {report.mxHost || '未配置'}
              </p>
              <p className="mt-1 truncate font-mono text-[11px] text-zinc-500 dark:text-zinc-400">
                A: {report.ipv4Addresses.join(', ') || '解析失败'}
              </p>
              <p className="mt-0.5 truncate font-mono text-[10px] text-zinc-400 dark:text-zinc-500">
                PTR: {report.ptrRecords.join(', ') || '未配置反向解析'}
              </p>
            </Card>

            <Card className="p-4.5 hover:border-zinc-300/90 dark:hover:border-white/[0.14]">
              <div className="flex items-center justify-between text-xs font-medium text-zinc-500 dark:text-zinc-400">
                <span>DNSBL 黑名单扫描</span>
                <span className="flex h-7 w-7 items-center justify-center rounded-lg border border-emerald-500/20 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400">
                  <ShieldCheck className="h-3.5 w-3.5" />
                </span>
              </div>
              <div className="mt-2.5 flex items-baseline gap-2">
                <span className="text-2xl font-bold tracking-tight text-zinc-950 tabular-nums dark:text-white">
                  {rblClean} / {report.dnsbl.length}
                </span>
                <span className="text-xs font-medium text-emerald-600 dark:text-emerald-400">未命中</span>
              </div>
              <p className="mt-1 text-[11px] text-zinc-500 dark:text-zinc-400">
                {rblListed > 0 ? `警告：命中 ${rblListed} 个 RBL` : 'Spamhaus / SpamCop / Barracuda 等'}
              </p>
            </Card>

            <Card className="p-4.5 hover:border-zinc-300/90 dark:hover:border-white/[0.14]">
              <div className="flex items-center justify-between text-xs font-medium text-zinc-500 dark:text-zinc-400">
                <span>TLS 证书健康</span>
                <span className="flex h-7 w-7 items-center justify-center rounded-lg border border-indigo-500/20 bg-indigo-500/10 text-indigo-600 dark:text-indigo-400">
                  <Lock className="h-3.5 w-3.5" />
                </span>
              </div>
              <div className="mt-2.5 flex items-baseline gap-2">
                <span className="text-2xl font-bold tracking-tight text-zinc-950 tabular-nums dark:text-white">
                  {tlsOk} / {report.tlsChecks.length}
                </span>
                <span className="text-xs text-zinc-500 dark:text-zinc-400">端口证书有效</span>
              </div>
              <p className="mt-1 text-[11px] text-zinc-500 dark:text-zinc-400">
                覆盖 HTTPS / SMTPS / IMAPS / STARTTLS
              </p>
            </Card>

            <Card className="p-4.5 hover:border-zinc-300/90 dark:hover:border-white/[0.14]">
              <div className="flex items-center justify-between text-xs font-medium text-zinc-500 dark:text-zinc-400">
                <span>服务端口与运行态</span>
                <span className="flex h-7 w-7 items-center justify-center rounded-lg border border-amber-500/20 bg-amber-500/10 text-amber-600 dark:text-amber-400">
                  <Cpu className="h-3.5 w-3.5" />
                </span>
              </div>
              <div className="mt-2.5 flex items-baseline gap-2">
                <span className="text-2xl font-bold tracking-tight text-zinc-950 tabular-nums dark:text-white">
                  {portsOpen} / {report.portChecks.length}
                </span>
                <span className="text-xs text-zinc-500 dark:text-zinc-400">端口开放</span>
              </div>
              <p className="mt-1 text-[11px] text-zinc-500 dark:text-zinc-400">
                已连续运行 {formatUptime(report.telemetry.uptimeSeconds)}
              </p>
            </Card>
          </div>

          <div className="grid gap-5 lg:grid-cols-12">
            {/* DNSBL Blacklist Table */}
            <Card className="overflow-hidden lg:col-span-6">
              <CardHeader>
                <div>
                  <CardTitle className="flex items-center gap-1.5">
                    <ShieldAlert className="h-4 w-4 text-emerald-500" />
                    DNSBL / RBL IP 声誉黑名单实时检测
                  </CardTitle>
                  <CardDescription>
                    检测目标 IP：{report.ipv4Addresses[0] || '无'}（影响发往 Gmail / Outlook / QQ 邮箱进箱率）
                  </CardDescription>
                </div>
              </CardHeader>
              <div className="overflow-x-auto">
                <table className="w-full text-left text-xs">
                  <thead className="border-b border-zinc-200/80 bg-zinc-50/50 text-[11px] font-semibold text-zinc-500 uppercase dark:border-white/[0.08] dark:bg-white/[0.02] dark:text-zinc-400">
                    <tr>
                      <th className="px-4 py-2.5">黑名单库</th>
                      <th className="px-3 py-2.5">状态</th>
                      <th className="px-3 py-2.5">说明</th>
                      <th className="px-4 py-2.5 text-right">耗时</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
                    {report.dnsbl.map((item) => (
                      <tr key={item.zone} className="hover:bg-zinc-50/70 dark:hover:bg-white/[0.035]">
                        <td className="px-4 py-2.5">
                          <div className="font-semibold text-zinc-800 dark:text-zinc-100">
                            {item.label}
                          </div>
                          <div className="font-mono text-[10px] text-zinc-400">{item.zone}</div>
                        </td>
                        <td className="px-3 py-2.5">
                          {item.status === 'clean' ? (
                            <Badge variant="success">
                              <CheckCircle2 className="h-3 w-3" />
                              正常
                            </Badge>
                          ) : item.status === 'listed' ? (
                            <Badge variant="danger">
                              <XCircle className="h-3 w-3" />
                              已拉黑
                            </Badge>
                          ) : (
                            <Badge variant="warning">
                              <AlertTriangle className="h-3 w-3" />
                              受限/超时
                            </Badge>
                          )}
                        </td>
                        <td className="px-3 py-2.5 text-[11px] text-zinc-600 dark:text-zinc-300">
                          {item.detail}
                        </td>
                        <td className="px-4 py-2.5 text-right font-mono text-[11px] text-zinc-400 tabular-nums">
                          {item.latencyMs}ms
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </Card>

            {/* TLS Certificate Inspector */}
            <Card className="lg:col-span-6">
              <CardHeader>
                <div>
                  <CardTitle className="flex items-center gap-1.5">
                    <Lock className="h-4 w-4 text-indigo-500" />
                    TLS 证书链与到期监控
                  </CardTitle>
                  <CardDescription>实时握手校验 Webmail / SMTPS / IMAPS / STARTTLS 证书</CardDescription>
                </div>
              </CardHeader>
              <CardContent className="space-y-3">
                {report.tlsChecks.map((t) => {
                  const pct =
                    t.status === 'ok' || t.status === 'warn'
                      ? Math.min(100, Math.max(4, Math.round((t.daysRemaining / 90) * 100)))
                      : 0
                  return (
                    <div
                      key={t.service}
                      className="rounded-xl border border-zinc-200/90 bg-zinc-50/50 p-3.5 dark:border-white/[0.08] dark:bg-white/[0.025]"
                    >
                      <div className="flex items-center justify-between gap-2">
                        <div>
                          <p className="text-xs font-bold text-zinc-900 dark:text-zinc-100">
                            {t.service}
                          </p>
                          <p className="font-mono text-[11px] text-zinc-500 dark:text-zinc-400">
                            {t.target} {t.tlsVersion ? `· ${t.tlsVersion}` : ''}
                          </p>
                        </div>
                        <Badge
                          variant={
                            t.status === 'ok'
                              ? 'success'
                              : t.status === 'warn'
                                ? 'warning'
                                : 'danger'
                          }
                          dot
                        >
                          {t.status === 'ok'
                            ? `剩余 ${t.daysRemaining} 天`
                            : t.status === 'warn'
                              ? `即将到期 (${t.daysRemaining}天)`
                              : '不可达/异常'}
                        </Badge>
                      </div>
                      {(t.subject || t.sans?.length > 0 || t.status === 'ok') && (
                        <>
                          <div className="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-zinc-200 dark:bg-white/[0.06]">
                            <div
                              className={cn(
                                'h-full rounded-full',
                                t.status === 'ok' ? 'bg-emerald-500' : 'bg-amber-500',
                              )}
                              style={{ width: `${pct}%` }}
                            />
                          </div>
                          <div className="mt-2 flex flex-wrap items-center justify-between gap-1 text-[11px] text-zinc-500 dark:text-zinc-400">
                            <span className="min-w-0 break-all">
                              {t.subject ? 'CN' : 'SAN'}: <strong className="font-mono text-zinc-700 dark:text-zinc-200">{t.subject || t.sans?.join(', ') || t.target}</strong> · 颁发者：{t.issuer || '-'}
                            </span>
                            {t.notAfter && (
                              <span className="font-mono text-[10px]">
                                到期：{t.notAfter.slice(0, 10)}
                              </span>
                            )}
                          </div>
                        </>
                      )}
                      {t.status !== 'ok' && (
                        <p className={cn('mt-1.5 text-[11px]', t.status === 'warn' ? 'text-amber-700 dark:text-amber-400' : 'text-rose-600 dark:text-rose-400')}>
                          {t.detail}（{t.latencyMs}ms）
                          <span className="block">
                            证书链：{t.chainTrusted ? '可信' : '未通过验证'} · 主机名：{t.hostnameMatches ? '匹配' : '未通过验证'}
                          </span>
                        </p>
                      )}
                    </div>
                  )
                })}
              </CardContent>
            </Card>
          </div>

          {/* Service Port Matrix + Runtime Telemetry */}
          <div className="grid gap-5 lg:grid-cols-12">
            <Card className="lg:col-span-7">
              <CardHeader>
                <div>
                  <CardTitle className="flex items-center gap-1.5">
                    <Network className="h-4 w-4 text-sky-500" />
                    服务端口连通性矩阵
                  </CardTitle>
                  <CardDescription>区分容器内网核心端口与公网暴露端口实时握手延迟</CardDescription>
                </div>
              </CardHeader>
              <CardContent className="grid gap-2.5 sm:grid-cols-2">
                {report.portChecks.map((p) => (
                  <div
                    key={`${p.scope}-${p.host}-${p.port}`}
                    className="flex items-center justify-between gap-2 rounded-lg border border-zinc-200/80 bg-zinc-50/50 px-3 py-2.5 text-xs dark:border-white/[0.08] dark:bg-white/[0.025]"
                  >
                    <div className="min-w-0">
                      <div className="flex items-center gap-1.5">
                        <span
                          className={cn(
                            'h-2 w-2 shrink-0 rounded-full',
                            p.status === 'open' ? 'bg-emerald-500' : 'bg-rose-500',
                          )}
                        />
                        <span className="truncate font-semibold text-zinc-800 dark:text-zinc-100">
                          {p.name}
                        </span>
                      </div>
                      <p className="mt-0.5 truncate font-mono text-[10px] text-zinc-400">
                        {p.host}:{p.port} · {p.scope === 'internal' ? '内网' : '公网'}
                      </p>
                    </div>
                    <Badge variant={p.status === 'open' ? 'success' : 'danger'}>
                      {p.status === 'open' ? `${p.latencyMs}ms` : '关闭'}
                    </Badge>
                  </div>
                ))}
              </CardContent>
            </Card>

            <Card className="lg:col-span-5">
              <CardHeader>
                <div>
                  <CardTitle className="flex items-center gap-1.5">
                    <Activity className="h-4 w-4 text-amber-500" />
                    内核与存储遥测
                  </CardTitle>
                  <CardDescription>MCMS 控制面单二进制运行指标与存储汇总</CardDescription>
                </div>
              </CardHeader>
              <CardContent className="space-y-3.5 text-xs">
                <div className="grid grid-cols-2 gap-2.5">
                  <div className="rounded-lg border border-zinc-100 bg-zinc-50/80 p-3 dark:border-white/[0.08] dark:bg-white/[0.025]">
                    <span className="text-[11px] text-zinc-400">Go 运行时 / 协程</span>
                    <p className="mt-1 font-mono font-bold text-zinc-900 dark:text-zinc-100">
                      {report.telemetry.goVersion} · {report.telemetry.goroutines}
                    </p>
                  </div>
                  <div className="rounded-lg border border-zinc-100 bg-zinc-50/80 p-3 dark:border-white/[0.08] dark:bg-white/[0.025]">
                    <span className="text-[11px] text-zinc-400">控制面堆内存 / Sys</span>
                    <p className="mt-1 font-mono font-bold text-zinc-900 dark:text-zinc-100">
                      {formatBytes(report.telemetry.memAllocBytes)} / {formatBytes(report.telemetry.memSysBytes)}
                    </p>
                  </div>
                </div>

                <div className="flex items-center justify-between rounded-lg border border-zinc-100 bg-zinc-50/80 px-3.5 py-2.5 dark:border-white/[0.08] dark:bg-white/[0.025]">
                  <span className="inline-flex items-center gap-1.5 text-zinc-600 dark:text-zinc-300">
                    <Database className="h-3.5 w-3.5 text-sky-500" />
                    PostgreSQL 17 数据库体积
                  </span>
                  <span className="font-mono font-bold text-zinc-900 dark:text-zinc-100">
                    {formatBytes(report.telemetry.postgresDbBytes)}
                  </span>
                </div>

                <div className="rounded-lg border border-zinc-100 bg-zinc-50/80 p-3.5 dark:border-white/[0.08] dark:bg-white/[0.025]">
                  <div className="mb-1.5 flex items-center gap-1.5 text-[11px] font-semibold text-zinc-600 dark:text-zinc-300">
                    <HardDrive className="h-3.5 w-3.5 text-indigo-500" />
                    全站邮箱总用量 / 已分配总配额
                  </div>
                  <QuotaBar
                    usedBytes={report.telemetry.mailboxUsedBytes}
                    quotaBytes={report.telemetry.mailboxQuotaBytes}
                  />
                </div>
              </CardContent>
            </Card>
          </div>
        </>
      ) : null}
    </div>
  )
}
