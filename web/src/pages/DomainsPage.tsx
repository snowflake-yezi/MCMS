import { candidateZones, toRelativeHost, parseMXValue, formatZoneRecords, type DNSHostMode } from '../lib/dnsZone'
import { lazy, Suspense, useEffect, useMemo, useState, type FormEvent } from 'react'
import { MailboxPicker } from '../components/ui/MailboxPicker'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate, useSearchParams } from 'react-router-dom'
import {
  AlertTriangle,
  BookOpen,
  CheckCircle2,
  Copy,
  ExternalLink,
  Globe,
  KeyRound,
  MailOpen,
  PauseCircle,
  PlayCircle,
  Plus,
  RefreshCw,
  Search,
  Settings,
  ShieldCheck,
  Users,
} from 'lucide-react'
import { TLSBadge } from './MXTLSPanel'
import { IngressModal, type IngressTab } from './IngressModal'
import { api } from '../api/client'
import {
  domainEndpoint,
  domainPath,
  useDomainDNS,
  useIngressSettings,
  useIngressTLS,
  useMailboxDefaults,
  useDomains,
  useMailboxes,
} from '../api/queries'
import type { DNSRecord, DNSView, Domain, RegistrationLookup } from '../api/types'
import { QuotaPicker, useQuotaChoice, quotaLabel } from '../components/ui/QuotaPicker'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '../components/ui/Card'
import { CopyButton } from '../components/ui/CopyButton'
import { EmptyState, Skeleton } from '../components/ui/EmptyState'
import { ConfirmDialog, Modal } from '../components/ui/Modal'
import { PageHeader } from '../components/ui/PageHeader'
import { useToast } from '../components/ui/Toast'
import { cn } from '../lib/cn'
import { copyToClipboard, formatFullDateTime } from '../lib/format'

const DomainDnsGuideDrawer = lazy(() => import('../components/DomainDnsGuideDrawer'))

type DomainTab = 'dns' | 'mailboxes' | 'settings'
function recordPurpose(record: DNSRecord): { label: string; variant: 'info' | 'violet' | 'success' | 'neutral' } {
  if (record.name.includes('._domainkey.')) return { label: 'DKIM', variant: 'violet' }
  if (record.name.startsWith('_dmarc.')) return { label: 'DMARC', variant: 'info' }
  if (record.value.startsWith('v=spf1')) return { label: 'SPF', variant: 'success' }
  if (record.type === 'MX') return { label: 'MX', variant: 'info' }
  return { label: record.type, variant: 'neutral' }
}

const checkStateMeta = {
  ok: { label: '已生效', variant: 'success' as const },
  missing: { label: '缺少记录', variant: 'warning' as const },
  mismatch: { label: '内容不符', variant: 'warning' as const },
  error: { label: '查询失败', variant: 'danger' as const },
}

function safeHttps(value?: string) {
  try {
    const url = new URL(value || '')
    return url.protocol === 'https:' && !url.username && !url.password ? url.href : undefined
  } catch {
    return undefined
  }
}

function ConnectDomainModal({
  open,
  onClose,
  username,
  initialName,
  onCreated,
}: {
  open: boolean
  onClose: () => void
  username: string
  initialName: string
  onCreated: (domain: Domain) => void
}) {
  const client = useQueryClient()
  const toast = useToast()
  const [name, setName] = useState(initialName)
  const [error, setError] = useState('')

  const connect = useMutation({
    mutationFn: (value: string) => api<{ domain: Domain }>(domainEndpoint, 'POST', { name: value }),
    onSuccess: async ({ domain }) => {
      await Promise.all([
        client.invalidateQueries({ queryKey: ['domains', username] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
      toast.success('域名已接入', `${domain.name} 已自动生成 DKIM 密钥`)
    },
    onError: (err) => setError(err instanceof Error ? err.message : '接入失败，请重试。'),
  })

  function handleSubmit(e: FormEvent) {
    e.preventDefault()
    const clean = name.trim().toLowerCase()
    if (!clean || connect.isPending) return
    setError('')
    // Per-call callbacks are dropped if this modal unmounts while creating.
    connect.mutate(clean, { onSuccess: ({ domain }) => onCreated(domain) })
  }

  return (
    <Modal
      open={open}
      onClose={() => { if (!connect.isPending) onClose() }}
      title="接入托管域名"
      description="输入你已持有的域名，MCMS 会自动在 Stalwart 创建域并生成 2048-bit RSA DKIM 密钥。"
      size="sm"
      footer={
        <>
          <Button variant="outline" size="sm" onClick={onClose} disabled={connect.isPending}>
            取消
          </Button>
          <Button
            type="submit"
            form="connect-domain-form"
            size="sm"
            loading={connect.isPending}
            disabled={!name.trim()}
          >
            确认接入
          </Button>
        </>
      }
    >
      <form id="connect-domain-form" onSubmit={handleSubmit} className="space-y-4">
        <div>
          <label
            htmlFor="connect-domain-input"
            className="mb-1.5 block text-xs font-semibold text-zinc-700 dark:text-zinc-300"
          >
            域名（无需前缀）
          </label>
          <input
            id="connect-domain-input"
            type="text"
            required
            disabled={connect.isPending}
            autoFocus
            maxLength={253}
            spellCheck={false}
            autoCapitalize="none"
            placeholder="example.com"
            value={name}
            onChange={(e) => setName(e.target.value)}
            className="h-10 w-full rounded-lg border border-zinc-200 bg-white px-3 font-mono text-sm text-zinc-900 placeholder:font-sans placeholder:text-zinc-400 focus:border-indigo-500 focus:outline-none focus:ring-2 focus:ring-indigo-500/20 dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
          />
          <p className="mt-1.5 text-[11px] text-zinc-500 dark:text-zinc-400">
            接入后立即可创建邮箱账号，并在右侧 DNS 面板一键复制 MX / SPF / DKIM / DMARC 记录。
          </p>
        </div>
        {error && (
          <div className="rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300">
            {error}
          </div>
        )}
      </form>
    </Modal>
  )
}

function DomainRegistrationModal({
  open,
  onClose,
  username,
  onUseDomain,
}: {
  open: boolean
  onClose: () => void
  username: string
  onUseDomain: (name: string) => void
}) {
  const [input, setInput] = useState('')
  const [searched, setSearched] = useState('')
  const lookup = useQuery({
    queryKey: ['domains', username, 'registration', searched],
    queryFn: ({ signal }) =>
      api<RegistrationLookup>(
        `/api/v1/admin/registration?${new URLSearchParams({ name: searched })}`,
        'GET',
        undefined,
        signal,
      ),
    enabled: !!searched,
    retry: false,
    refetchOnWindowFocus: false,
  })

  function handleSearch(e: FormEvent) {
    e.preventDefault()
    const clean = input.trim().toLowerCase()
    if (!clean) return
    if (clean === searched) void lookup.refetch()
    else setSearched(clean)
  }

  const registrar = safeHttps(lookup.data?.registrarUrl)
  const registry = safeHttps(lookup.data?.registryUrl)
  const desc = {
    registered: '注册局已收录该域名。若为你持有，可直接填入接入表单。',
    available: '注册局暂未收录该域名，可前往注册商查询可注册状态及价格。',
    unknown: '暂无法确认注册状态，请前往注册商核实。',
  }

  return (
    <Modal
      open={open}
      onClose={onClose}
      title="查询互联网域名注册状态"
      description="通过 RDAP 查询域名归属与可注册情况，取得域名后即可回 MCMS 接入。"
      size="md"
    >
      <div className="space-y-4">
        <form onSubmit={handleSearch} className="flex gap-2">
          <input
            type="text"
            required
            autoFocus
            maxLength={253}
            spellCheck={false}
            autoCapitalize="none"
            placeholder="输入想查询的域名，例如 acme.dev"
            value={input}
            onChange={(e) => setInput(e.target.value)}
            className="h-9 flex-1 rounded-lg border border-zinc-200 bg-white px-3 font-mono text-xs text-zinc-900 placeholder:font-sans placeholder:text-zinc-400 focus:border-indigo-500 focus:outline-none focus:ring-2 focus:ring-indigo-500/20 dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
          />
          <Button type="submit" size="sm" loading={lookup.isFetching}>
            <Search className="h-3.5 w-3.5" />
            查询
          </Button>
        </form>

        {lookup.isError && (
          <div className="rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300">
            {lookup.error.message}
          </div>
        )}

        {lookup.data && (
          <div className="rounded-xl border border-zinc-200 bg-zinc-50/80 p-4 dark:border-white/[0.08] dark:bg-white/[0.025]">
            <div className="flex items-center justify-between gap-2">
              <span className="font-mono text-sm font-bold text-zinc-900 dark:text-white">
                {lookup.data.name}
              </span>
              <Badge
                variant={
                  lookup.data.status === 'available'
                    ? 'success'
                    : lookup.data.status === 'registered'
                      ? 'info'
                      : 'neutral'
                }
              >
                {lookup.data.status === 'available'
                  ? '可能可注册'
                  : lookup.data.status === 'registered'
                    ? '已注册'
                    : '状态未知'}
              </Badge>
            </div>
            <p className="mt-1.5 text-xs text-zinc-600 dark:text-zinc-300">
              {desc[lookup.data.status]}
            </p>
            <div className="mt-3 flex flex-wrap items-center gap-2">
              <Button
                size="xs"
                onClick={() => {
                  onClose()
                  onUseDomain(lookup.data.name)
                }}
              >
                我已持有，立即接入
              </Button>
              {registrar && (
                <a
                  href={registrar}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex h-7 items-center gap-1 rounded-md border border-zinc-200 bg-white px-2.5 text-xs font-medium text-zinc-700 hover:bg-zinc-50 dark:border-white/[0.1] dark:bg-white/[0.06] dark:text-zinc-200 dark:hover:bg-zinc-700"
                >
                  前往注册商 <ExternalLink className="h-3 w-3" />
                </a>
              )}
              {registry && (
                <a
                  href={registry}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex h-7 items-center gap-1 rounded-md border border-zinc-200 bg-white px-2.5 text-xs font-medium text-zinc-700 hover:bg-zinc-50 dark:border-white/[0.1] dark:bg-white/[0.06] dark:text-zinc-200 dark:hover:bg-zinc-700"
                >
                  注册局信息 <ExternalLink className="h-3 w-3" />
                </a>
              )}
            </div>
          </div>
        )}

        <div className="flex flex-wrap items-center gap-3 border-t border-zinc-100 pt-3 text-xs text-zinc-500 dark:border-white/[0.08] dark:text-zinc-400">
          <span>常用注册商：</span>
          <a
            href="https://wanwang.aliyun.com/domain/"
            target="_blank"
            rel="noopener noreferrer"
            className="inline-flex items-center gap-1 font-medium text-indigo-600 hover:underline dark:text-indigo-400"
          >
            阿里云万网 <ExternalLink className="h-3 w-3" />
          </a>
          <a
            href="https://buy.cloud.tencent.com/domain"
            target="_blank"
            rel="noopener noreferrer"
            className="inline-flex items-center gap-1 font-medium text-indigo-600 hover:underline dark:text-indigo-400"
          >
            腾讯云域名 <ExternalLink className="h-3 w-3" />
          </a>
        </div>
      </div>
    </Modal>
  )
}

function useCheckDNS(username: string) {
  const client = useQueryClient()
  const toast = useToast()
  return useMutation({
    mutationFn: (domain: Domain) => api<DNSView>(`${domainPath(domain.id)}/dns/check`, 'POST', {}),
    onSuccess: (data, domain) => {
      client.setQueryData(['domains', username, domain.id, 'dns'], data)
      void client.invalidateQueries({ queryKey: ['domains', username, 'list'] })
      void client.invalidateQueries({ queryKey: ['overview', username] })
      const okCount = data.checks.filter((c) => c.status === 'ok').length
      if (okCount === data.checks.length && data.checks.length > 0) {
        toast.success('公网 DNS 检查全部通过', `${domain.name} 共 ${okCount} 条记录均已生效`)
      } else {
        toast.info('公网 DNS 检查完成', `已生效 ${okCount} / ${data.checks.length} 条记录`)
      }
    },
    onError: (err) => toast.error('DNS 检查失败', err instanceof Error ? err.message : '请稍后重试'),
  })
}

function DomainDNSTab({ domain, username, superAdmin, openTLS, openGuide, dns, check }: {
  domain: Domain
  username: string
  superAdmin: boolean
  openTLS: () => void
  openGuide: (zone: string) => void
  dns: ReturnType<typeof useDomainDNS>
  check: ReturnType<typeof useCheckDNS>
}) {
  const client = useQueryClient()
  const toast = useToast()
  const ingress = useIngressSettings(username).data
  const tls = useIngressTLS(username, ingress?.effectiveMxHost, !!ingress)
  const checking = check.isPending && check.variables.id === domain.id
  const [rotateConfirm, setRotateConfirm] = useState(false)
  const [hostMode, setHostMode] = useState<DNSHostMode>('relative')
  const candidates = useMemo(() => [...candidateZones(domain.name)].reverse(), [domain.name])
  const guessedZone = candidates[0]
  const [zoneRoot, setZoneRoot] = useState(guessedZone)
  const [customZone, setCustomZone] = useState<string | null>(null)
  const [hintExpanded, setHintExpanded] = useState(false)
  const effectiveZone = customZone?.trim().toLowerCase().replace(/\.$/, '') || zoneRoot
  const guideLink = (
    <button type="button" onClick={() => openGuide(effectiveZone)} className="shrink-0 cursor-pointer font-medium whitespace-nowrap text-indigo-700 hover:underline dark:text-indigo-300">
      新手教程
    </button>
  )

  function selectZone(zone: string) {
    setZoneRoot(zone)
    setCustomZone(null)
  }

  const rotate = useMutation({
    mutationFn: () => api(`${domainPath(domain.id)}/dkim/rotate`, 'POST', {}),
    onSuccess: async () => {
      setRotateConfirm(false)
      await Promise.all([
        client.invalidateQueries({ queryKey: ['domains', username, domain.id, 'dns'] }),
        client.invalidateQueries({ queryKey: ['domains', username, 'list'] }),
      ])
      toast.success('DKIM 轮换已执行', '请核对下方最新 TXT 记录并发布到 DNS 服务商')
    },
    onError: (err) => {
      setRotateConfirm(false)
      toast.error('DKIM 轮换未完成', err instanceof Error ? err.message : '请稍后重试')
    },
  })

  const records = dns.data?.records ?? []
  const checks = dns.data?.checks ?? []
  const matchesRecord = (c: DNSRecord, r: DNSRecord) => c.type === r.type && c.name === r.name && c.value === r.value
  const allVerified = records.length > 0 && records.every(r => checks.some(c => matchesRecord(c, r) && c.status === 'ok'))

  const inside = records.filter(r => !toRelativeHost(r.name, effectiveZone).external)
  const outside = records.filter(r => toRelativeHost(r.name, effectiveZone).external)

  async function copyAll() {
    const text = formatZoneRecords(inside, outside, hostMode, effectiveZone)
    const ok = await copyToClipboard(text)
    if (ok) toast.success(hostMode === 'relative' ? `已复制主机记录（按 ${effectiveZone} 解析页生成）` : '已复制完整 FQDN 记录')
    else toast.error('复制失败')
  }

  return (
    <div className="space-y-5">
      {ingress && <div className="flex flex-wrap items-center gap-2"><Badge variant="info">当前入口：{ingress.effectiveMxHost} → {ingress.effectiveAddresses || '未设置 IP'}（{({ detected: '自动探测', manual: '手动指定', env: '启动配置', none: '无地址' })[ingress.ipSource]}）</Badge>
        <button type="button" onClick={openTLS} className="cursor-pointer"><TLSBadge prefix="25 端口证书 · " status={tls.isError ? 'error' : tls.data?.status} suffix={superAdmin ? ' · 去配置' : ' · 查看'} /></button>
      </div>}
      {/* Toolbar */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="text-xs text-zinc-500 dark:text-zinc-400">
          {dns.data?.checkedAt
            ? `最近公网检测：${formatFullDateTime(dns.data.checkedAt)}`
            : '将下表推荐记录添加到你的 DNS 服务商后，点击右侧按钮进行公网验证。'}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <div className="inline-flex rounded-lg border border-zinc-200/90 bg-zinc-100/80 p-0.5 text-[11px] dark:border-white/[0.09] dark:bg-white/[0.04]">
            <button
              type="button"
              onClick={() => setHostMode('relative')}
              className={cn(
                'rounded-md px-2.5 py-1 font-medium transition-all cursor-pointer',
                hostMode === 'relative'
                  ? 'bg-white text-zinc-950 shadow-2xs dark:bg-white/[0.12] dark:text-white'
                  : 'text-zinc-500 hover:text-zinc-900 dark:text-zinc-400 dark:hover:text-zinc-200',
              )}
            >
              主机记录（阿里云/CF）
            </button>
            <button
              type="button"
              onClick={() => setHostMode('fqdn')}
              className={cn(
                'rounded-md px-2.5 py-1 font-medium transition-all cursor-pointer',
                hostMode === 'fqdn'
                  ? 'bg-white text-zinc-950 shadow-2xs dark:bg-white/[0.12] dark:text-white'
                  : 'text-zinc-500 hover:text-zinc-900 dark:text-zinc-400 dark:hover:text-zinc-200',
              )}
            >
              完整域名 (FQDN)
            </button>
          </div>
          {records.length > 0 && (
            <Button variant="outline" size="xs" onClick={() => void copyAll()}>
              <Copy className="h-3.5 w-3.5" />
              复制全部
            </Button>
          )}
          <Button
            size="xs"
            loading={checking}
            disabled={rotate.isPending}
            onClick={() => check.mutate(domain)}
          >
            <ShieldCheck className="h-3.5 w-3.5" />
            {checking ? '正在查询 DoH…' : '检查公网 DNS'}
          </Button>
        </div>
      </div>

      {/* DNS Provider Hint Bar */}
      {records.length > 0 && (
        <div className="rounded-xl border border-indigo-500/20 bg-indigo-500/[0.06] px-3.5 py-2.5 text-xs text-indigo-900 dark:border-indigo-400/20 dark:bg-indigo-500/[0.1] dark:text-indigo-200">
          {hostMode === 'fqdn' ? (
            <p>当前显示完整域名（含根域后缀），适用于要求填写完整 FQDN 的 DNS 服务商。 {guideLink}</p>
          ) : (
            <div className="flex items-start justify-between gap-3">
              {allVerified && !hintExpanded ? (
                <p className="truncate" title={effectiveZone}>按 {effectiveZone} 生成主机记录 · 全部记录已生效</p>
              ) : (
                <div className="min-w-0 space-y-2">
                  <div role="group" aria-label="解析页" className="flex flex-wrap items-center gap-1.5">
                    <span className="font-medium">你在服务商打开的解析页：</span>
                    {candidates.map(zone => (
                      <button
                        key={zone}
                        type="button"
                        aria-pressed={customZone === null && zoneRoot === zone}
                        onClick={() => selectZone(zone)}
                        className="cursor-pointer rounded-md border border-indigo-500/25 bg-white/70 px-2 py-1 font-mono text-[11.5px] font-medium break-all text-indigo-700 transition-colors hover:border-indigo-500 aria-pressed:border-indigo-600 aria-pressed:bg-indigo-600 aria-pressed:text-white dark:bg-white/[0.06] dark:text-indigo-200 dark:aria-pressed:border-indigo-500 dark:aria-pressed:bg-indigo-500 dark:aria-pressed:text-white"
                      >
                        {zone}
                      </button>
                    ))}
                    <button
                      type="button"
                      aria-expanded={customZone !== null}
                      onClick={() => setCustomZone(customZone === null ? '' : null)}
                      className="cursor-pointer rounded-md px-2 py-1 hover:bg-indigo-500/10 aria-expanded:bg-indigo-500/15"
                    >
                      其他
                    </button>
                    {customZone !== null && (
                      <div className="flex min-w-0 items-center gap-2">
                        <input
                          autoFocus
                          aria-label="自定义解析页"
                          placeholder={zoneRoot}
                          spellCheck={false}
                          value={customZone}
                          onChange={e => setCustomZone(e.target.value)}
                          className="h-7 w-44 min-w-0 rounded-md border border-indigo-200 bg-white px-2 font-mono text-zinc-950 placeholder:text-zinc-400 focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20 focus:outline-none dark:border-white/15 dark:bg-zinc-900 dark:text-white dark:placeholder:text-zinc-500 dark:focus:border-indigo-400"
                        />
                        <button type="button" onClick={() => selectZone(guessedZone)} className="shrink-0 cursor-pointer hover:underline">
                          重置
                        </button>
                      </div>
                    )}
                  </div>
                  <p className="text-[11.5px] leading-relaxed wrap-anywhere text-indigo-800 dark:text-indigo-200">
                    服务商保存时会自动补回末尾的 .{effectiveZone}，复制时只填前面的粗体部分即可。 {guideLink}
                  </p>
                </div>
              )}
              {allVerified && (
                <button
                  type="button"
                  aria-expanded={hintExpanded}
                  onClick={() => setHintExpanded(expanded => !expanded)}
                  className="shrink-0 cursor-pointer font-medium text-indigo-700 hover:underline dark:text-indigo-300"
                >
                  {hintExpanded ? '收起' : '切换解析页'}
                </button>
              )}
              {allVerified && !hintExpanded && guideLink}
            </div>
          )}
        </div>
      )}

      {/* DNS Table */}
      {dns.isPending ? (
        <div className="space-y-2">
          {[0, 1, 2, 3].map((i) => (
            <Skeleton key={i} className="h-12 w-full" />
          ))}
        </div>
      ) : dns.isError ? (
        <div className="rounded-lg border border-rose-200 bg-rose-50 p-4 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300">
          读取 DNS 推荐记录失败：{dns.error.message}
        </div>
      ) : records.length === 0 ? (
        <EmptyState
          icon={<Globe className="h-5 w-5" />}
          title="暂无推荐记录"
          description="内核尚未返回此域名的 DNS 推荐记录，可尝试在左上角同步内核目录。"
        />
      ) : (
        <div className="overflow-x-auto rounded-xl border border-zinc-200 dark:border-white/[0.08]">
          <table className="w-full min-w-[720px] text-left text-xs">
            <thead className="border-b border-zinc-200 bg-zinc-50/80 text-[11px] font-semibold text-zinc-500 uppercase dark:border-white/[0.08] dark:bg-white/[0.025] dark:text-zinc-400">
              <tr>
                <th className="w-20 px-3.5 py-2.5">用途</th>
                <th className="w-16 px-3 py-2.5">类型</th>
                <th className="w-72 min-w-[260px] px-3 py-2.5">
                  {hostMode === 'relative' ? '主机记录 (RR)' : '完整主机名 (FQDN)'}
                </th>
                <th className="px-3 py-2.5">推荐记录值 (Value)</th>
                <th className="w-28 px-3.5 py-2.5 text-right">公网状态</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
              {[...inside, ...outside].map((row) => {
                const purpose = recordPurpose(row)
                const result = checks.find(c => matchesRecord(c, row))
                const actual = Array.isArray(result?.actual)
                  ? result.actual.join('；')
                  : result?.actual
                const stateMeta = result ? checkStateMeta[result.status] : null
                const hasIssue = result && result.status !== 'ok'
                const rel = toRelativeHost(row.name, effectiveZone)
                const shared = rel.external && (row.type === 'A' || row.type === 'AAAA')
                const displayHost = hostMode === 'relative' ? rel.host : row.name
                const showSuffix = hostMode === 'relative' && !rel.external
                const mx = hostMode === 'relative' && row.type === 'MX' ? parseMXValue(row.value) : null
                const copyValue = mx ? mx.target : row.value

                return (
                  <tr
                    key={`${row.type}:${row.name}:${row.value}`}
                    className="align-top transition-colors hover:bg-zinc-50/60 dark:hover:bg-white/[0.03]"
                  >
                    <td className="px-3.5 py-3">
                      <Badge variant={purpose.variant}>{shared ? '邮局共享入口' : purpose.label}</Badge>
                      {rel.external && !shared && <p>外部域记录（需在对应根域中配置）</p>}
                    </td>
                    <td className="px-3 py-3 font-mono text-[11px] font-semibold text-zinc-600 dark:text-zinc-300">
                      {row.type}
                    </td>
                    <td className="px-3 py-3">
                      <div className="flex items-start gap-1.5">
                        <code className="min-w-0 rounded-md border border-zinc-200/80 bg-zinc-50 px-2 py-1 font-mono text-[11.5px] leading-relaxed break-all dark:border-white/10 dark:bg-white/[0.04]">
                          <span className="font-semibold text-zinc-950 dark:text-white">{displayHost}</span>
                          {showSuffix && (
                            <span className={cn('font-normal text-zinc-400 select-none dark:text-zinc-500', displayHost === '@' && 'ml-1.5')}>
                              {displayHost === '@' ? `(${effectiveZone})` : `.${effectiveZone}`}
                            </span>
                          )}
                        </code>
                        <CopyButton
                          key={displayHost}
                          value={displayHost}
                          label={`复制${showSuffix ? '主机记录' : '完整主机名'} ${displayHost}`}
                          toastLabel={showSuffix ? `主机记录（填在 ${effectiveZone} 下）` : '完整主机名'}
                          iconOnly
                          className="mt-0.5 h-6 w-6 shrink-0"
                        />
                      </div>
                      {hostMode === 'relative' && rel.external && (
                        <p className="mt-1 break-all font-mono text-[10px] text-zinc-400 dark:text-zinc-500">
                          外部域名：{row.name}
                        </p>
                      )}
                    </td>
                    <td className="px-3 py-3">
                      <div className="flex flex-wrap items-start gap-1.5">
                        <code className="max-w-md break-all rounded bg-zinc-100/80 px-2 py-1 font-mono text-[11px] leading-relaxed text-zinc-800 dark:bg-[#101219] dark:text-zinc-200">
                          {copyValue}
                        </code>
                        <CopyButton
                          value={copyValue}
                          label={mx ? '复制 MX 记录值' : '复制记录值'}
                          toastLabel={mx ? 'MX 记录值' : '记录值'}
                          iconOnly
                          className="mt-0.5 h-6 w-6 shrink-0"
                        />
                        {mx && (
                          <Badge variant="info" className="mt-0.5 font-mono text-[10.5px]">
                            优先级 {mx.priority}
                          </Badge>
                        )}
                      </div>
                      {shared && <p className="mt-2 text-xs text-zinc-500">{result?.status === 'ok'
                        ? '共享入口已生效 · 所有新域名共用此服务器 IP，在对应根域配置一次即可，无需在当前域名重复添加'
                        : '所有新域名共用的邮局服务器入口（需在对应根域配置一次）；' + (superAdmin ? '如需切换服务器 IP 可点击右上角「MX 与证书配置」' : '如需切换服务器 IP，请联系超级管理员')}</p>}
                      {hasIssue && (result.detail || actual) && (
                        <div className="mt-2 rounded-md border border-amber-200/80 bg-amber-50/70 px-2.5 py-1.5 text-[11px] text-amber-800 dark:border-amber-500/25 dark:bg-amber-500/10 dark:text-amber-300">
                          {result.detail && <p>{result.detail}</p>}
                          {actual && (
                            <p className="mt-0.5 break-all font-mono text-[10px] opacity-85">
                              公网实际返回：{actual}
                            </p>
                          )}
                        </div>
                      )}
                    </td>
                    <td className="px-3.5 py-3 text-right">
                      {stateMeta ? (
                        <Badge variant={stateMeta.variant} dot>
                          {stateMeta.label}
                        </Badge>
                      ) : (
                        <Badge variant="neutral">未检查</Badge>
                      )}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}

      {/* DKIM Key Rotation */}
      <div className="flex flex-wrap items-center justify-between gap-4 rounded-xl border border-zinc-200/90 bg-zinc-50/70 p-4 dark:border-white/[0.08] dark:bg-white/[0.025]">
        <div className="flex items-start gap-3">
          <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg bg-violet-100 text-violet-700 dark:bg-violet-500/15 dark:text-violet-300">
            <KeyRound className="h-4 w-4" />
          </div>
          <div>
            <h4 className="text-xs font-semibold text-zinc-900 dark:text-zinc-100">
              DKIM 签名密钥轮换（当前 {domain.dkimCount} 把密钥）
            </h4>
            <p className="mt-0.5 text-[11px] leading-relaxed text-zinc-500 dark:text-zinc-400">
              两阶段平滑轮换：首次执行生成待发布的新选择器，原签名保持生效；将新 TXT 发布到 DNS 后再次点击即可无缝切换激活。
            </p>
          </div>
        </div>
        {superAdmin && <Button variant="outline" size="xs" onClick={() => setRotateConfirm(true)}>
          轮换 DKIM 密钥
        </Button>}
      </div>

      <ConfirmDialog
        open={rotateConfirm}
        onClose={() => setRotateConfirm(false)}
        onConfirm={() => rotate.mutate()}
        loading={rotate.isPending}
        title={`轮换 ${domain.name} 的 DKIM 密钥？`}
        description="如果当前尚无待发布的新密钥，将生成一把新的 pending 密钥；如果已发布新密钥 TXT 到公网 DNS，本次操作会校验并正式切换激活新签名。"
        confirmLabel="确认执行轮换"
      />
    </div>
  )
}

function DomainMailboxesTab({ domain, username }: { domain: Domain; username: string }) {
  const navigate = useNavigate()
  const [offset, setOffset] = useState(0)
  const [search, setSearch] = useState('')
  const [q, setQuery] = useState('')
  useEffect(() => {
    const timer = setTimeout(() => { setQuery(search.trim()); setOffset(0) }, 220)
    return () => clearTimeout(timer)
  }, [search])
  const domainBoxes = useMailboxes(username, true, { domain: domain.name, managed: true, q, limit: 50, offset }, { refetchInterval: false })
  const list = domainBoxes.data?.mailboxes ?? []

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between gap-3">
        <p className="text-xs text-zinc-500 dark:text-zinc-400">
          {q ? '匹配' : '该域名下共有'} <strong className="text-zinc-900 dark:text-white">{domainBoxes.data?.total ?? list.length}</strong> 个纳管邮箱
        </p>
        {domain.enabled && domain.allocationEnabled !== false && (
          <Button
            size="xs"
            onClick={() => navigate(`/mailboxes?create=1&domain=${encodeURIComponent(domain.id)}`)}
          >
            <Plus className="h-3.5 w-3.5" />
            在此域名下创建邮箱
          </Button>
        )}
      </div>

      <div className="flex items-center gap-2">
        <input type="search" aria-label="搜索域内邮箱" value={search} onChange={e => setSearch(e.target.value)}
          placeholder="搜索邮箱、别名或描述" className="h-9 min-w-0 flex-1 rounded-lg border border-zinc-200 px-3 text-xs focus:border-indigo-500 dark:border-white/10 dark:bg-[#101219]" />
        <Button variant="outline" size="xs" disabled={!offset || domainBoxes.isFetching} onClick={() => setOffset(offset - 50)}>上一页</Button>
        <Button variant="outline" size="xs" disabled={!domainBoxes.data?.hasMore || domainBoxes.isFetching} onClick={() => setOffset(offset + 50)}>下一页</Button>
      </div>
      {domainBoxes.isError ? <p role="alert">无法加载域内邮箱</p> : domainBoxes.isPending ? (
        <Skeleton className="h-24 w-full" />
      ) : list.length === 0 ? (
        <EmptyState
          icon={<Users className="h-5 w-5" />}
          title={q ? '没有匹配的邮箱' : '此域名还没有邮箱账号'}
          description={q ? '请尝试其他关键词。' : domain.allocationEnabled === false ? '可在「路由与域名状态」中开启新邮箱分配。' : '创建邮箱后即可立即接收外网来信并在聚合收件箱中查看。'}
        />
      ) : (
        <div className="overflow-hidden rounded-xl border border-zinc-200 dark:border-white/[0.08]">
          <table className="w-full text-left text-xs">
            <thead className="border-b border-zinc-200 bg-zinc-50/80 text-[11px] font-semibold text-zinc-500 dark:border-white/[0.08] dark:bg-white/[0.025] dark:text-zinc-400">
              <tr>
                <th className="px-4 py-2.5">邮箱地址</th>
                <th className="px-4 py-2.5 text-right">邮件数</th>
                <th className="px-4 py-2.5 text-right">未读</th>
                <th className="px-4 py-2.5 text-right">操作</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
              {list.map((box) => {
                return (
                  <tr key={box.address} className="hover:bg-zinc-50/70 dark:hover:bg-white/[0.06]/30">
                    <td className="px-4 py-2.5">
                      <div className="flex items-center gap-1.5">
                        <span className="font-mono font-semibold text-zinc-900 dark:text-zinc-100">
                          {box.address}
                        </span>
                        <CopyButton value={box.address} toastLabel="邮箱地址" iconOnly className="h-6 w-6" />
                      </div>
                    </td>
                    <td className="px-4 py-2.5 text-right font-mono tabular-nums text-zinc-600 dark:text-zinc-300">
                      {box.messageCount ?? 0}
                    </td>
                    <td className="px-4 py-2.5 text-right tabular-nums">
                      {(box.unreadCount ?? 0) > 0 ? (
                        <Badge variant="info">{box.unreadCount}</Badge>
                      ) : (
                        <span className="text-zinc-400">0</span>
                      )}
                    </td>
                    <td className="px-4 py-2.5 text-right">
                      <Button
                        variant="outline"
                        size="xs"
                        onClick={() => navigate(`/mail?mailbox=${encodeURIComponent(box.address)}`)}
                      >
                        <MailOpen className="h-3 w-3" />
                        收件箱
                      </Button>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

function DomainSettingsTab({ domain, username }: { domain: Domain; username: string }) {
  const client = useQueryClient()
  const toast = useToast()
  const defaults = useMailboxDefaults(username, domain.effectiveDefaultQuotaBytes == null && domain.defaultQuotaBytes == null)
  const quota = useQuotaChoice(domain.defaultQuotaBytes ?? null)
  const effective = domain.effectiveDefaultQuotaBytes ?? domain.defaultQuotaBytes ?? defaults.data?.defaultQuotaBytes
  const currentQuota = effective == null ? '—' : quotaLabel(effective)
  const [target, setTarget] = useState(domain.catchAll || '')
  const [pauseModal, setPauseModal] = useState(false)
  const allocationEnabled = domain.allocationEnabled !== false

  const update = useMutation({
    mutationFn: (payload: { enabled: boolean } | { allocationEnabled: boolean } | { catchAll: string } | { defaultQuotaBytes: number | null }) =>
      api(domainPath(domain.id), 'PATCH', payload),
    onSuccess: async (_, vars) => {
      setPauseModal(false)
      await Promise.all([
        client.invalidateQueries({ queryKey: ['domains', username] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
      if ('defaultQuotaBytes' in vars) {
        await client.invalidateQueries({ queryKey: ['boxes', username] })
        toast.success('新建邮箱默认配额已更新', domain.name)
      } else if ('catchAll' in vars) {
        toast.success('泛收件路由已更新', vars.catchAll ? `未知地址将投递至 ${vars.catchAll}` : '已关闭 Catch-all 泛收件')
      } else if ('allocationEnabled' in vars) {
        toast.success(vars.allocationEnabled ? '已开启新邮箱分配' : '已关闭新邮箱分配', domain.name)
      } else {
        toast.success(vars.enabled ? '域名已恢复启用' : '域名已暂停收信', domain.name)
      }
    },
    onError: (err) => toast.error('保存设置失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  return (
    <div className="space-y-5">
      {/* Catch-all Card */}
      <div className="rounded-xl border border-zinc-200 p-4 dark:border-white/[0.08]">
        <h4 className="text-sm font-semibold text-zinc-900 dark:text-zinc-100">
          Catch-all 泛收件路由
        </h4>
        <p className="mt-1 text-xs text-zinc-500 dark:text-zinc-400">
          将发往 <code className="font-mono">*@{domain.name}</code> 未单独创建邮箱的地址自动归集到指定接收邮箱，非常适合项目注册与掩码地址管理。
        </p>
        <form
          onSubmit={(e) => {
            e.preventDefault()
            update.mutate({ catchAll: target })
          }}
          className="mt-4 flex flex-wrap items-center gap-2.5"
        >
          <MailboxPicker label="Catch-all 泛收件" username={username} value={target} onChange={setTarget}
            managed disabled={update.isPending} clearLabel="关闭 Catch-all 泛收件" />
          <Button
            type="submit"
            size="sm"
            loading={update.isPending}
            disabled={target === (domain.catchAll || '')}
          >
            保存路由
          </Button>
        </form>
      </div>

      <section className="flex flex-wrap items-center justify-between gap-4 rounded-xl border border-zinc-200 p-4 dark:border-white/[0.08]">
        <div>
          <h4 className="text-sm font-semibold">新邮箱分配</h4>
          <p id="allocation-hint" className="mt-1 text-xs text-zinc-500 dark:text-zinc-400">
            关闭后，管理后台和开放 API 均无法在此域名下创建邮箱。已有邮箱收信和授权不受影响。
          </p>
        </div>
        <button
          type="button"
          role="switch"
          aria-label="新邮箱分配"
          aria-describedby="allocation-hint"
          aria-checked={allocationEnabled}
          disabled={update.isPending}
          onClick={() => update.mutate({ allocationEnabled: !allocationEnabled })}
          className="inline-flex cursor-pointer items-center gap-2 rounded-full text-xs font-medium focus-visible:ring-2 focus-visible:ring-indigo-500 disabled:cursor-wait disabled:opacity-50"
        >
          {allocationEnabled ? '已开启' : '已关闭'}
          <span className={cn('flex h-5 w-9 items-center rounded-full p-0.5', allocationEnabled ? 'bg-indigo-600' : 'bg-zinc-400 dark:bg-zinc-600')}>
            <span className={cn('h-4 w-4 rounded-full bg-white shadow-sm transition-transform', allocationEnabled && 'translate-x-4')} />
          </span>
        </button>
      </section>

      <section className="space-y-3 rounded-xl border border-zinc-200/80 p-4 dark:border-white/[0.08]">
        <h4 className="text-sm font-semibold">新建邮箱默认配额</h4>
        <p className="text-xs text-zinc-500">{domain.defaultQuotaBytes == null ? `继承全站默认（${currentQuota}）` : domain.defaultQuotaBytes === 0 ? '本域不限制' : `本域独立设置（${currentQuota}）`}</p>
        <QuotaPicker label="配额策略" choice={quota} inheritLabel="继承全站默认" />
        <Button size="sm" loading={update.isPending} disabled={!quota.valid || quota.value === (domain.defaultQuotaBytes ?? null)}
          onClick={() => update.mutate({ defaultQuotaBytes: quota.value })}>保存域名默认配额</Button>
      </section>

      {/* Domain Status Card */}
      <div
        className={cn(
          'rounded-xl border p-4',
          domain.enabled
            ? 'border-zinc-200 dark:border-white/[0.08]'
            : 'border-amber-200 bg-amber-50/60 dark:border-amber-500/30 dark:bg-amber-500/10',
        )}
      >
        <div className="flex flex-wrap items-center justify-between gap-4">
          <div>
            <div className="flex items-center gap-2">
              <h4 className="text-sm font-semibold text-zinc-900 dark:text-zinc-100">
                域名收信状态
              </h4>
              <Badge variant={domain.enabled ? 'success' : 'warning'} dot>
                {domain.enabled ? '运行中' : '已暂停'}
              </Badge>
            </div>
            <p className="mt-1 text-xs text-zinc-500 dark:text-zinc-400">
              {domain.enabled
                ? '域名当前正常接收公网 SMTP 来信。'
                : '域名已暂停：SMTP 对新来信返回 451 临时延后重试，且暂不可新建邮箱，已有历史邮件完整保留。'}
            </p>
          </div>
          {domain.enabled ? (
            <Button variant="outline" size="sm" disabled={update.isPending} onClick={() => setPauseModal(true)}>
              <PauseCircle className="h-3.5 w-3.5 text-amber-600" />
              暂停域名
            </Button>
          ) : (
            <Button
              size="sm"
              loading={update.isPending}
              onClick={() => update.mutate({ enabled: true })}
            >
              <PlayCircle className="h-3.5 w-3.5" />
              恢复启用
            </Button>
          )}
        </div>
      </div>

      <ConfirmDialog
        open={pauseModal}
        onClose={() => setPauseModal(false)}
        onConfirm={() => update.mutate({ enabled: false })}
        loading={update.isPending}
        danger
        title={`确认暂停域名 ${domain.name}？`}
        description="暂停后，发往此域名的新邮件将由 SMTP 返回 451 暂缓投递，且暂停在此域名下新建邮箱。已有邮件会安全保留，你可以随时恢复启用。"
        confirmLabel="确认暂停域名"
      />
    </div>
  )
}

export function DomainsPage({ username, superAdmin }: { username: string; superAdmin: boolean }) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const toast = useToast()
  const [searchParams, setSearchParams] = useSearchParams()
  const domainsQuery = useDomains(username, true)

  const [tab, setTab] = useState<DomainTab>(() => searchParams.get('tab') === 'settings' ? 'settings' : 'dns')
  const [search, setSearch] = useState('')
  const [connectOpen, setConnectOpen] = useState(searchParams.has('add'))
  const [prefillDomain, setPrefillDomain] = useState('')
  const [ingressTab, setIngressTab] = useState<IngressTab | null>(null)
  const ingress = useIngressSettings(username).data
  const tls = useIngressTLS(username, ingress?.effectiveMxHost, !!ingress)
  const tlsStatus = tls.data?.status
  const [regModalOpen, setRegModalOpen] = useState(false)

  const list = domainsQuery.data?.domains ?? []
  const [deleteTarget, setDeleteTarget] = useState<Domain | null>(null)
  const removeDomain = useMutation({
    mutationFn: (id: string) => api(domainPath(id), 'DELETE'),
    onSuccess: async (_, deletedId) => {
      setDeleteTarget(null)
      if (searchParams.get('selected') === deletedId) {
        const next = new URLSearchParams(searchParams)
        next.delete('selected')
        setSearchParams(next, { replace: true })
      }
      await Promise.all([domainsQuery.refetch(), client.invalidateQueries({ queryKey: ['overview', username] })])
      toast.success('域名已删除')
    },
    onError: (err) => toast.error('删除失败', err.message),
  })
  const selectedId = searchParams.get('selected') || ''
  const active = list.find((d) => d.id === selectedId) || list[0]
  const [guide, setGuide] = useState<{ initialZone?: string } | null>(null)
  const guideOpen = guide !== null
  const dns = useDomainDNS(username, tab === 'dns' || guideOpen ? active?.id ?? '' : '')
  const check = useCheckDNS(username)

  function connectDomain() {
    setPrefillDomain('')
    setConnectOpen(true)
  }

  const filteredList = useMemo(() => {
    const q = search.trim().toLowerCase()
    if (!q) return list
    return list.filter((d) => d.name.toLowerCase().includes(q))
  }, [list, search])

  const reconcile = useMutation({
    mutationFn: () => api(`${domainEndpoint}/reconcile`, 'POST', {}),
    onSuccess: async () => {
      await Promise.all([
        client.invalidateQueries({ queryKey: ['domains', username] }),
        client.invalidateQueries({ queryKey: ['boxes', username] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
      toast.success('已与 Stalwart 内核完成同步')
    },
    onError: (err) => toast.error('同步失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  function selectDomain(id: string) {
    const next = new URLSearchParams(searchParams)
    next.set('selected', id)
    next.delete('add')
    setSearchParams(next, { replace: true })
  }

  return (
    <div className="animate-mcms-fade-up space-y-5">
      <PageHeader
        title="域名池管理"
        badge={
          <Badge variant="neutral" className="tabular-nums">
            {list.length} 个域名
          </Badge>
        }
        description="1 步接入托管域名，统一检查 MX / SPF / DKIM / DMARC 生效状态与泛收件路由。"
        actions={
          <>
            <Button variant="outline" size="sm" onClick={() => setGuide({})}>
              <BookOpen className="h-3.5 w-3.5" />新手教程
            </Button>
            {superAdmin && (
              <>
                {active && (
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={(active.mailboxCount ?? 0) > 0}
                    title={(active.mailboxCount ?? 0) > 0 ? '请先删除该域名下的全部邮箱后再删除域名' : '删除此空域名'}
                    onClick={() => setDeleteTarget(active)}
                  >
                    删除域名
                  </Button>
                )}
                <Button variant="outline" size="sm" onClick={() => setIngressTab('ingress')}>
                  <Settings className="h-3.5 w-3.5" />MX 与证书配置
                  {(tlsStatus === 'mismatch' || tlsStatus === 'expired' || tlsStatus === 'untrusted') && (
                    <span aria-hidden className={cn('h-2 w-2 rounded-full', tlsStatus === 'mismatch' ? 'bg-amber-500' : 'bg-rose-500')} />
                  )}
                </Button>
                <Button variant="outline" size="sm" onClick={() => setRegModalOpen(true)}>
                  <Search className="h-3.5 w-3.5" />查域名注册
                </Button>
                <Button variant="outline" size="sm" loading={reconcile.isPending} onClick={() => reconcile.mutate()}>
                  <RefreshCw className="h-3.5 w-3.5" />同步内核
                </Button>
                <Button size="sm" onClick={connectDomain}>
                  <Plus className="h-3.5 w-3.5" />接入域名
                </Button>
              </>
            )}
          </>
        }
      />

      {/* Master-Detail Split */}
      {domainsQuery.isPending ? (
        <div className="grid gap-5 lg:grid-cols-[290px_minmax(0,1fr)]">
          <Card className="space-y-2.5 p-4">
            <Skeleton className="h-9 w-full" />
            <Skeleton className="h-16 w-full" />
            <Skeleton className="h-16 w-full" />
          </Card>
          <Card className="p-5">
            <Skeleton className="h-6 w-48" />
            <Skeleton className="mt-4 h-48 w-full" />
          </Card>
        </div>
      ) : domainsQuery.isError ? (
        <Card className="p-6 text-center text-xs text-rose-600 dark:text-rose-400">
          读取域名列表失败：{domainsQuery.error.message}
        </Card>
      ) : list.length === 0 ? (
        <Card>
          <EmptyState
            icon={<Globe className="h-5 w-5" />}
            title="尚未接入任何邮件域名"
            description={superAdmin ? '点击下方按钮输入你持有的域名，系统将自动生成 DKIM 密钥并给出完整的 DNS 配置指引。' : '请联系超级管理员接入域名。你可以先了解如何配置 DNS。'}
            action={
              <div className="flex flex-wrap justify-center gap-2">
                {superAdmin && (
                  <Button size="sm" onClick={connectDomain}>
                    <Plus className="h-3.5 w-3.5" />接入第一个域名
                  </Button>
                )}
                <Button size="sm" variant="outline" onClick={() => setGuide({})}>看新手教程</Button>
              </div>
            }
          />
        </Card>
      ) : (
        <div className="grid items-start gap-5 lg:grid-cols-[288px_minmax(0,1fr)]">
          {/* Left Master List */}
          <Card className="overflow-hidden">
            <div className="border-b border-zinc-100 p-3 dark:border-white/[0.08]">
              <div className="relative">
                <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-zinc-400" />
                <input
                  type="search"
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                  placeholder="搜索已接入域名…"
                  className="h-8 w-full rounded-lg border border-zinc-200 bg-zinc-50 pr-2.5 pl-8 text-xs text-zinc-900 placeholder:text-zinc-400 focus:border-indigo-500 focus:bg-white focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
                />
              </div>
            </div>
            <div className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
              {filteredList.map((d) => {
                const isSelected = d.id === active?.id
                return (
                  <button
                    key={d.id}
                    type="button"
                    onClick={() => selectDomain(d.id)}
                    className={cn(
                      'flex w-full flex-col gap-1.5 px-4 py-3 text-left transition-colors cursor-pointer',
                      isSelected
                        ? 'bg-indigo-500/[0.08] shadow-[inset_3px_0_0_#6366f1] dark:bg-indigo-500/[0.13] dark:shadow-[inset_3px_0_0_#818cf8]'
                        : 'hover:bg-zinc-50 dark:hover:bg-white/[0.035]',
                    )}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="truncate font-mono text-xs font-bold text-zinc-900 dark:text-zinc-100">
                        {d.name}
                      </span>
                      {d.health === 'ok' ? (
                        <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-emerald-500" />
                      ) : d.health === 'attention' ? (
                        <AlertTriangle className="h-3.5 w-3.5 shrink-0 text-amber-500" />
                      ) : (
                        <span className="h-2 w-2 shrink-0 rounded-full bg-zinc-300 dark:bg-zinc-600" />
                      )}
                    </div>
                    <div className="flex flex-wrap items-center gap-2 text-[11px] text-zinc-500 dark:text-zinc-400">
                      <span className="mr-auto tabular-nums">
                        {d.mailboxCount ?? 0} 邮箱 · DKIM {d.dkimCount}
                      </span>
                      {d.allocationEnabled === false && <Badge variant="neutral" className="px-1.5 py-0 text-[10px]">停止分配</Badge>}
                      <Badge variant={d.enabled ? 'success' : 'warning'} className="px-1.5 py-0 text-[10px]">
                        {d.enabled ? '启用' : '暂停'}
                      </Badge>
                    </div>
                  </button>
                )
              })}
            </div>
          </Card>

          {/* Right Detail Workspace */}
          {active && (
            <Card key={active.id} className="overflow-hidden">
              <CardHeader className="bg-zinc-50/40 dark:bg-white/[0.02]">
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2.5">
                    <h2 className="truncate font-mono text-base font-bold text-zinc-900 dark:text-white">
                      {active.name}
                    </h2>
                    <Badge variant={active.enabled ? 'success' : 'warning'} dot>
                      {active.enabled ? '已启用' : '已暂停'}
                    </Badge>
                    <button
                      type="button"
                      onClick={() => setTab('settings')}
                      className="inline-flex items-center gap-1 rounded-md border border-zinc-200 px-2 py-1 text-xs font-medium text-indigo-700 hover:bg-indigo-50 dark:border-white/15 dark:text-indigo-300 dark:hover:bg-indigo-500/10"
                    >
                      <Settings className="h-3.5 w-3.5" />
                      {active.allocationEnabled === false ? '新邮箱分配已关闭' : '新邮箱分配已开启'}
                    </button>
                    <Badge
                      variant={
                        active.health === 'ok'
                          ? 'success'
                          : active.health === 'attention'
                            ? 'warning'
                            : 'neutral'
                      }
                    >
                      {active.health === 'ok'
                        ? 'DNS 全部生效'
                        : active.health === 'attention'
                          ? 'DNS 待处理'
                          : 'DNS 未检查'}
                    </Badge>
                  </div>
                  <CardDescription className="mt-1">
                    {active.catchAll
                      ? `Catch-all 泛收件已开启 → ${active.catchAll}`
                      : 'Catch-all 泛收件未开启 · 仅接收已创建邮箱地址的来信'}
                  </CardDescription>
                </div>

                {active.enabled && active.allocationEnabled !== false && (
                  <Button
                    size="xs"
                    onClick={() =>
                      navigate(`/mailboxes?create=1&domain=${encodeURIComponent(active.id)}`)
                    }
                  >
                    <Plus className="h-3.5 w-3.5" />
                    创建邮箱
                  </Button>
                )}
              </CardHeader>

              {/* Underline Tabs */}
              <div className="flex gap-1 border-b border-zinc-200 px-5 dark:border-white/[0.08]">
                {(
                  [
                    ['dns', 'DNS & DKIM 体检', ShieldCheck],
                    ['mailboxes', `域内邮箱 (${active.mailboxCount ?? 0})`, Users],
                    ['settings', '路由与域名状态', Settings],
                  ] as const
                ).map(([id, label, Icon]) => (
                  <button
                    key={id}
                    type="button"
                    onClick={() => setTab(id)}
                    className={cn(
                      'relative inline-flex items-center gap-1.5 px-3 py-3 text-xs font-semibold transition-colors cursor-pointer',
                      tab === id
                        ? 'text-indigo-600 after:absolute after:inset-x-0 after:bottom-0 after:h-0.5 after:bg-indigo-600 dark:text-indigo-400 dark:after:bg-indigo-400'
                        : 'text-zinc-500 hover:text-zinc-800 dark:text-zinc-400 dark:hover:text-zinc-200',
                    )}
                  >
                    <Icon className="h-3.5 w-3.5" />
                    {label}
                  </button>
                ))}
              </div>

              <CardContent>
                {tab === 'dns' && (
                  <DomainDNSTab
                    key={`${active.id}:${active.name}`}
                    openTLS={() => setIngressTab('tls')}
                    openGuide={initialZone => setGuide({ initialZone })}
                    superAdmin={superAdmin}
                    domain={active}
                    username={username}
                    dns={dns}
                    check={check}
                  />
                )}
                {tab === 'mailboxes' && <DomainMailboxesTab key={active.id} domain={active} username={username} />}
                {tab === 'settings' && (
                  <DomainSettingsTab
                    key={`${active.id}:${active.catchAll}:${active.enabled}:${active.defaultQuotaBytes}`}
                    domain={active}
                    username={username}
                  />
                )}
              </CardContent>
            </Card>
          )}
        </div>
      )}

      <ConfirmDialog open={!!deleteTarget && superAdmin} title="删除域名" description={`确认删除空域名 ${deleteTarget?.name ?? ''}？`} onClose={() => setDeleteTarget(null)} onConfirm={() => deleteTarget && removeDomain.mutate(deleteTarget.id)} danger loading={removeDomain.isPending} />
      {/* Modals */}
      {guideOpen && (
        <Suspense fallback={null}>
          <DomainDnsGuideDrawer
            open={guideOpen}
            onClose={() => setGuide(null)}
            domainName={active?.name}
            initialZone={guide.initialZone}
            records={dns.data?.records}
            checks={dns.data?.checks}
            domainHealth={active?.health}
            mxHost={ingress?.effectiveMxHost}
            mxAddresses={ingress?.effectiveAddresses}
            tlsStatus={tls.isError ? 'error' : tlsStatus}
            superAdmin={superAdmin}
            onOpenIngress={setIngressTab}
            onConnectDomain={connectDomain}
            onCheckDns={active && !check.isPending ? () => {
              setTab('dns')
              check.mutate(active)
            } : undefined}
          />
        </Suspense>
      )}
      {ingressTab && <IngressModal initialTab={ingressTab} readOnly={!superAdmin} username={username} onClose={() => setIngressTab(null)} />}
      <ConnectDomainModal
        key={`${connectOpen}-${prefillDomain}`}
        open={superAdmin && connectOpen}
        onClose={() => {
          setConnectOpen(false)
          if (searchParams.has('add')) {
            const next = new URLSearchParams(searchParams)
            next.delete('add')
            setSearchParams(next, { replace: true })
          }
        }}
        username={username}
        initialName={prefillDomain}
        onCreated={(domain) => {
          setConnectOpen(false)
          selectDomain(domain.id)
          setTab('dns')
        }}
      />

      <DomainRegistrationModal
        open={regModalOpen}
        onClose={() => setRegModalOpen(false)}
        username={username}
        onUseDomain={(name) => {
          setPrefillDomain(name)
          setConnectOpen(true)
        }}
      />
    </div>
  )
}
