import { useNavigate } from 'react-router-dom'
import { useState, type FormEvent } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  CheckCircle2,
  Edit3,
  FlaskConical,
  Globe,
  PlugZap,
  Plus,
  RefreshCw,
  Send,
  Star,
  Trash2,
  XCircle,
} from 'lucide-react'
import { api } from '../api/client'
import { useDomains, useRelays } from '../api/queries'
import { MailboxPicker } from '../components/ui/MailboxPicker'
import type { OutboundRelay, RelayTestResult, SentMessage } from '../api/types'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '../components/ui/Card'
import { Drawer } from '../components/ui/Drawer'
import { EmptyState, QueryError, Skeleton } from '../components/ui/EmptyState'
import { Modal, ConfirmDialog } from '../components/ui/Modal'
import { PageHeader } from '../components/ui/PageHeader'
import { useToast } from '../components/ui/Toast'
import { cn } from '../lib/cn'
import { formatRelativeTime } from '../lib/format'

const PROVIDER_PRESETS: Record<
  string,
  { label: string; host: string; port: number; security: string; hint: string }
> = {
  direct: {
    label: '25 端口直连 (Direct MX)',
    host: 'direct-mx',
    port: 25,
    security: 'starttls',
    hint: '适用于已放行 TCP 25 出站的独立邮局服务器',
  },
  aliyun: {
    label: '阿里云邮件推送 (DirectMail)',
    host: 'smtpdm.aliyun.com',
    port: 465,
    security: 'tls',
    hint: '国内合规发信通道，支持 465 SSL / 80 端口',
  },
  resend: {
    label: 'Resend SMTP',
    host: 'smtp.resend.com',
    port: 465,
    security: 'tls',
    hint: 'Username 固定填 resend，Password 填 re_ 开头的 API Key',
  },
  ses: {
    label: 'Amazon SES SMTP',
    host: 'email-smtp.us-east-1.amazonaws.com',
    port: 587,
    security: 'starttls',
    hint: '请按实际 AWS 区域调整 host 与 IAM SMTP 凭证',
  },
  mailgun: {
    label: 'Mailgun SMTP',
    host: 'smtp.mailgun.org',
    port: 587,
    security: 'starttls',
    hint: '使用 Mailgun Domain SMTP 账号密码',
  },
  smtp_custom: {
    label: '自定义 SMTP Smarthost',
    host: '',
    port: 587,
    security: 'starttls',
    hint: '自建海外中继机或企业已有网关',
  },
}

function RelayEditorDrawer({
  open,
  editing,
  username,
  onClose,
}: {
  open: boolean
  editing: OutboundRelay | null
  username: string
  onClose: () => void
}) {
  const client = useQueryClient()
  const toast = useToast()
  const [provider, setProvider] = useState(editing?.provider ?? 'resend')
  const [name, setName] = useState(editing?.name ?? '')
  const [host, setHost] = useState(editing?.host ?? PROVIDER_PRESETS.resend.host)
  const [port, setPort] = useState(String(editing?.port ?? 465))
  const [security, setSecurity] = useState(editing?.security ?? 'tls')
  const [usernameField, setUsernameField] = useState(editing?.username ?? '')
  const [password, setPassword] = useState('')
  const [fromRewrite, setFromRewrite] = useState(editing?.fromRewrite ?? '')
  const [dailyLimit, setDailyLimit] = useState(String(editing?.dailyLimit ?? 0))
  const [isDefault, setIsDefault] = useState(editing?.isDefault ?? false)
  const [enabled, setEnabled] = useState(editing?.enabled ?? true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  function applyPreset(key: string) {
    setProvider(key)
    const p = PROVIDER_PRESETS[key]
    if (p) {
      if (!editing) {
        setHost(p.host)
        setPort(String(p.port))
        setSecurity(p.security)
        if (!name.trim()) setName(p.label)
      }
    }
  }

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError('')
    try {
      const payload = {
        name: name.trim(),
        provider,
        host: host.trim(),
        port: Number(port) || 587,
        security,
        username: usernameField.trim(),
        password,
        fromRewrite: fromRewrite.trim(),
        dailyLimit: Number(dailyLimit) || 0,
        enabled,
        isDefault,
      }
      if (editing) {
        await api(`/api/v1/admin/relays/${encodeURIComponent(editing.id)}`, 'PUT', payload)
        toast.success('发信中继通道已更新', payload.name)
      } else {
        await api('/api/v1/admin/relays', 'POST', payload)
        toast.success('发信中继通道已创建', payload.name)
      }
      await Promise.all([
        client.invalidateQueries({ queryKey: ['ops', username, 'relays'] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
      onClose()
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存中继通道失败')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Drawer
      open={open}
      onClose={onClose}
      title={editing ? '编辑发信中继通道 [Beta]' : '新增发信中继通道 [Beta]'}
      description="配置第三方 SMTP Relay 或 25 端口直连节点，保存后可直接执行 SMTP/TLS 实时握手测试。"
      footer={
        <>
          <Button variant="outline" size="sm" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button type="submit" form="relay-form" size="sm" loading={busy}>
            {editing ? '保存配置' : '添加通道'}
          </Button>
        </>
      }
    >
      <form id="relay-form" onSubmit={handleSubmit} className="space-y-4">
        <div>
          <label className="mb-1.5 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
            通道类型模板
          </label>
          <div className="grid grid-cols-2 gap-1.5">
            {Object.entries(PROVIDER_PRESETS).map(([k, p]) => (
              <button
                key={k}
                type="button"
                onClick={() => applyPreset(k)}
                className={cn(
                  'rounded-lg border px-2.5 py-2 text-left text-[11px] font-medium transition-colors cursor-pointer',
                  provider === k
                    ? 'border-violet-500 bg-violet-50 text-violet-700 dark:bg-violet-500/15 dark:text-violet-300'
                    : 'border-zinc-200 bg-white text-zinc-700 hover:bg-zinc-50 dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-300',
                )}
              >
                {p.label}
              </button>
            ))}
          </div>
          {PROVIDER_PRESETS[provider] && (
            <p className="mt-1.5 text-[11px] text-zinc-500 dark:text-zinc-400">
              {PROVIDER_PRESETS[provider].hint}
            </p>
          )}
        </div>

        <div>
          <label className="mb-1 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
            通道显示名称
          </label>
          <input
            type="text"
            required
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="例如：Resend 主发信通道 / 海外 25 端口直连"
            className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
          />
        </div>

        <div className="grid grid-cols-3 gap-2.5">
          <div className="col-span-2">
            <label className="mb-1 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
              SMTP 主机
            </label>
            <input
              type="text"
              required
              value={host}
              onChange={(e) => setHost(e.target.value)}
              placeholder="smtp.example.com"
              className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 font-mono text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            />
          </div>
          <div>
            <label className="mb-1 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
              端口
            </label>
            <input
              type="number"
              required
              min={1}
              max={65535}
              value={port}
              onChange={(e) => setPort(e.target.value)}
              className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 font-mono text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            />
          </div>
        </div>

        <div className="grid grid-cols-2 gap-3">
          <div>
            <label className="mb-1 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
              加密协议
            </label>
            <select
              value={security}
              onChange={(e) => setSecurity(e.target.value)}
              className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-2.5 text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            >
              <option value="tls">SMTPS / 隐式 TLS (465)</option>
              <option value="starttls">STARTTLS 升级 (587/25)</option>
              <option value="plain">无加密（仅限内网）</option>
            </select>
          </div>
          <div>
            <label className="mb-1 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
              日发信上限（0=不限）
            </label>
            <input
              type="number"
              min={0}
              value={dailyLimit}
              onChange={(e) => setDailyLimit(e.target.value)}
              className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 font-mono text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            />
          </div>
        </div>

        <div className="grid grid-cols-2 gap-3">
          <div>
            <label className="mb-1 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
              SMTP 用户名（可选）
            </label>
            <input
              type="text"
              value={usernameField}
              onChange={(e) => setUsernameField(e.target.value)}
              placeholder="resend / SMTP 账号"
              className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 font-mono text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            />
          </div>
          <div>
            <label className="mb-1 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
              SMTP 密码 / Key
            </label>
            <input
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              placeholder={editing?.hasPassword ? '留空表示保持原密码' : '输入认证密码'}
              className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 font-mono text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            />
          </div>
        </div>

        <div>
          <label htmlFor="relay-from-rewrite" className="mb-1 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">发件人地址改写 (可选)</label>
          <input id="relay-from-rewrite" type="email" value={fromRewrite} onChange={e => setFromRewrite(e.target.value)}
            placeholder="noreply@yourdomain.com" aria-describedby="relay-from-help"
            className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100" />
          <p id="relay-from-help" className="mt-1 text-xs text-zinc-500 dark:text-zinc-400">留空时使用发件邮箱自身的地址。</p>
        </div>

        <div className="flex flex-col gap-2 rounded-lg border border-zinc-200 p-3 text-xs dark:border-white/[0.08]">
          <label className="flex items-center justify-between cursor-pointer">
            <span className="font-medium text-zinc-700 dark:text-zinc-200">设为全站默认发信通道</span>
            <input
              type="checkbox"
              checked={isDefault}
              onChange={(e) => setIsDefault(e.target.checked)}
              className="h-4 w-4 rounded border-zinc-300 text-indigo-600"
            />
          </label>
          <label className="flex items-center justify-between cursor-pointer">
            <span className="font-medium text-zinc-700 dark:text-zinc-200">启用此通道</span>
            <input
              type="checkbox"
              checked={enabled}
              onChange={(e) => setEnabled(e.target.checked)}
              className="h-4 w-4 rounded border-zinc-300 text-indigo-600"
            />
          </label>
        </div>

        {error && (
          <p className="rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300">
            {error}
          </p>
        )}
      </form>
    </Drawer>
  )
}

export function RelaysPage({ username }: { username: string }) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const toast = useToast()
  const relaysQuery = useRelays(username, true)
  const domainsQuery = useDomains(username, true)

  const [drawerOpen, setDrawerOpen] = useState(false)
  const [editing, setEditing] = useState<OutboundRelay | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<OutboundRelay | null>(null)
  const [testRelay, setTestRelay] = useState<OutboundRelay | null>(null)
  const [sender, setSender] = useState('')
  const [target, setTarget] = useState('')
  const testSend = useMutation({
    mutationFn: () => api<{ message: SentMessage }>(`/api/v1/admin/relays/${encodeURIComponent(testRelay!.id)}/test-send`, 'POST', { fromMailbox: sender, to: target }),
    onSuccess: ({ message }) => { toast.success('测试邮件已发送', `${message.relayName} · ${message.id}`); void client.invalidateQueries({queryKey:['sent',username]}) },
    onError: (error: Error) => toast.error('测试投递失败', error.message),
  })
  const [testingId, setTestingId] = useState<string | null>(null)

  const relays = relaysQuery.data?.relays ?? []
  const routes = relaysQuery.data?.routes ?? []
  const domains = domainsQuery.data?.domains ?? []
  const routeMap = new Map(routes.map((r) => [r.domainName, r]))

  const testMutation = useMutation({
    mutationFn: (id: string) =>
      api<{ result: RelayTestResult }>(`/api/v1/admin/relays/${encodeURIComponent(id)}/test`, 'POST', {}),
    onMutate: (id) => setTestingId(id),
    onSuccess: async (data) => {
      if (data.result.ok) {
        toast.success('SMTP 握手测试成功', `${data.result.message} (${data.result.latencyMs}ms)`)
      } else {
        toast.error('SMTP 握手未通过', data.result.message)
      }
      await client.invalidateQueries({ queryKey: ['ops', username, 'relays'] })
    },
    onError: (err) => toast.error('测试失败', err instanceof Error ? err.message : '请稍后重试'),
    onSettled: () => setTestingId(null),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => api(`/api/v1/admin/relays/${encodeURIComponent(id)}`, 'DELETE'),
    onSuccess: async () => {
      setDeleteTarget(null)
      toast.success('发信通道已删除')
      await Promise.all([
        client.invalidateQueries({ queryKey: ['ops', username, 'relays'] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
    },
    onError: (err) => toast.error('删除失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  const bindMutation = useMutation({
    mutationFn: ({ domain, value }: { domain: string; value: string }) => {
      if (value === '__default__') {
        return api(`/api/v1/admin/relay-routes/${encodeURIComponent(domain)}`, 'DELETE')
      }
      if (value === '__direct__') {
        return api(`/api/v1/admin/relay-routes/${encodeURIComponent(domain)}`, 'PUT', {
          mode: 'direct',
          relayId: '',
        })
      }
      return api(`/api/v1/admin/relay-routes/${encodeURIComponent(domain)}`, 'PUT', {
        mode: 'relay',
        relayId: value,
      })
    },
    onSuccess: async () => {
      toast.success('域名发信路由已更新')
      await client.invalidateQueries({ queryKey: ['ops', username, 'relays'] })
    },
    onError: (err) => toast.error('绑定路由失败', err instanceof Error ? err.message : '请重试'),
  })

  return (
    <div className="animate-mcms-fade-up space-y-5">
      <PageHeader
        title="发信中继路由控制面"
        glow="violet"
        badge={<Badge variant="violet">Beta</Badge>}
        description="集中配置多通道外部 SMTP 中继与 25 端口直连节点，并按发件域名独立绑定出站路由。"
        actions={
          <>
            <Button variant="outline" size="sm" onClick={() => navigate('/mail?compose=1')}>
              <Send className="h-3.5 w-3.5" /> 写信测试
            </Button>
            <Button
              variant="outline"
              size="sm"
              loading={relaysQuery.isFetching}
              onClick={() => void relaysQuery.refetch()}
            >
              <RefreshCw className="h-3.5 w-3.5" />
              刷新
            </Button>
            <Button
              size="sm"
              onClick={() => {
                setEditing(null)
                setDrawerOpen(true)
              }}
            >
              <Plus className="h-3.5 w-3.5" />
              新增中继通道
            </Button>
          </>
        }
      />

      {/* Beta Callout */}
      <div className="flex items-start gap-3 rounded-xl border border-violet-200/80 bg-violet-50/70 px-4 py-3 text-xs text-violet-900 dark:border-violet-500/30 dark:bg-violet-500/10 dark:text-violet-200">
        <FlaskConical className="mt-0.5 h-4 w-4 shrink-0 text-violet-600 dark:text-violet-400" />
        <div className="leading-relaxed">
          <span className="font-semibold">Beta 阶段说明：</span>
          已启用的 SMTP 中继和域名路由将用于实际投递。在「聚合收件箱 → 写邮件」发送测试邮件，即可在「已发送」查看投递结果。
        </div>
      </div>

      {/* Relay Channels Grid */}
      <Card>
        <CardHeader>
          <div>
            <CardTitle>已配置的发信中继通道 ({relays.length})</CardTitle>
            <CardDescription>支持一键探测目标 SMTP 主机的端口可达性、TLS 协议版本与认证状态</CardDescription>
          </div>
        </CardHeader>
        <CardContent>
          {relaysQuery.isPending ? (
            <div className="grid gap-3 md:grid-cols-2">
              <Skeleton className="h-28 w-full" />
              <Skeleton className="h-28 w-full" />
            </div>
          ) : relaysQuery.isError ? <QueryError query={relaysQuery} /> : relays.length === 0 ? (
            <EmptyState
              icon={<Send className="h-5 w-5" />}
              title="尚未添加发信通道"
              description="你可以添加一个「25 端口直连」节点测试当前主机 25 端口出站，或接入 Resend / 阿里云 / SES 等外部 SMTP Relay。"
              action={
                <Button
                  size="sm"
                  onClick={() => {
                    setEditing(null)
                    setDrawerOpen(true)
                  }}
                >
                  <Plus className="h-3.5 w-3.5" />
                  新增第一个通道
                </Button>
              }
            />
          ) : (
            <div className="grid gap-3.5 md:grid-cols-2">
              {relays.map((r) => (
                <div
                  key={r.id}
                  className="flex flex-col justify-between rounded-xl border border-zinc-200 bg-zinc-50/50 p-4 dark:border-white/[0.08] dark:bg-white/[0.025]"
                >
                  <div>
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="truncate text-sm font-bold text-zinc-900 dark:text-zinc-100">
                            {r.name}
                          </span>
                          {r.isDefault && (
                            <Badge variant="info">
                              <Star className="h-2.5 w-2.5" />
                              默认
                            </Badge>
                          )}
                          <Badge variant={r.enabled ? 'success' : 'neutral'} dot>
                            {r.enabled ? '启用' : '停用'}
                          </Badge>
                        </div>
                        <p className="mt-1 font-mono text-xs text-zinc-500 dark:text-zinc-400">
                          {r.host}:{r.port} · {r.security.toUpperCase()}
                          {r.username ? ` · ${r.username}` : ''}
                        </p>
                      </div>
                      <div className="flex items-center gap-0.5">
                        <Button
                          variant="ghost"
                          size="icon"
                          onClick={() => {
                            setEditing(r)
                            setDrawerOpen(true)
                          }}
                          title="编辑通道"
                        >
                          <Edit3 className="h-3.5 w-3.5" />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon"
                          className="text-zinc-400 hover:text-rose-600 dark:hover:text-rose-400"
                          onClick={() => setDeleteTarget(r)}
                          title="删除通道"
                        >
                          <Trash2 className="h-3.5 w-3.5" />
                        </Button>
                      </div>
                    </div>

                    {r.lastTestMessage && (
                      <div
                        className={cn(
                          'mt-3 flex items-start gap-2 rounded-lg border px-2.5 py-2 text-[11px]',
                          r.lastTestOk
                            ? 'border-emerald-200 bg-emerald-50/70 text-emerald-800 dark:border-emerald-500/30 dark:bg-emerald-500/10 dark:text-emerald-300'
                            : 'border-amber-200 bg-amber-50/70 text-amber-800 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-300',
                        )}
                      >
                        {r.lastTestOk ? (
                          <CheckCircle2 className="mt-0.5 h-3.5 w-3.5 shrink-0" />
                        ) : (
                          <XCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
                        )}
                        <div className="min-w-0 flex-1">
                          <p className="break-all">{r.lastTestMessage}</p>
                          {r.lastTestAt && (
                            <p className="mt-0.5 text-[10px] opacity-70">
                              上次探测：{formatRelativeTime(r.lastTestAt)}
                            </p>
                          )}
                        </div>
                      </div>
                    )}
                  </div>

                  <div className="mt-3.5 flex items-center justify-between border-t border-zinc-200/70 pt-3 dark:border-white/[0.08]">
                    <span className="text-[11px] text-zinc-400">
                      {r.dailyLimit > 0 ? `日上限 ${r.dailyLimit} 封` : '无日发信限制'}
                    </span>
                    {r.enabled && <Button size="xs" variant="outline" onClick={() => {testSend.reset(); setTarget(''); setSender(''); setTestRelay(r)}}>发信实测</Button>}
                    <Button
                      variant="outline"
                      size="xs"
                      loading={testingId === r.id}
                      onClick={() => testMutation.mutate(r.id)}
                    >
                      <PlugZap className="h-3 w-3 text-sky-500" />
                      握手连通性测试
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </CardContent>
      </Card>

      {/* Per-Domain Outbound Routing Table */}
      <Card className="overflow-hidden">
        <CardHeader>
          <div>
            <CardTitle>按域名绑定发信路由（Sender-Dependent Routing）</CardTitle>
            <CardDescription>为不同发件域名指定专属中继通道或 25 端口直连策略</CardDescription>
          </div>
        </CardHeader>
        <div className="overflow-x-auto">
          <table className="w-full min-w-[640px] text-left text-xs">
            <thead className="border-b border-zinc-200/80 bg-zinc-50/50 text-[11px] font-semibold text-zinc-500 uppercase dark:border-white/[0.08] dark:bg-white/[0.02] dark:text-zinc-400">
              <tr>
                <th className="px-5 py-2.5">托管域名</th>
                <th className="px-4 py-2.5">当前路由策略</th>
                <th className="px-5 py-2.5 text-right">绑定目标通道</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
              {domainsQuery.isError ? (
                <tr><td colSpan={3}><QueryError query={domainsQuery} /></td></tr>
              ) : relaysQuery.isError ? (
                <tr><td colSpan={3} className="p-5 text-zinc-500">无法读取发信路由，请在上方重试加载中继通道。</td></tr>
              ) : domainsQuery.isPending || relaysQuery.isPending ? (
                <tr><td colSpan={3} className="p-5"><Skeleton className="h-12" /></td></tr>
              ) : domains.length === 0 ? (
                <tr>
                  <td colSpan={3} className="px-5 py-8 text-center text-zinc-400">
                    暂无托管域名
                  </td>
                </tr>
              ) : (
                domains.map((d) => {
                  const bound = routeMap.get(d.name)
                  const currentVal = !bound
                    ? '__default__'
                    : bound.mode === 'direct'
                      ? '__direct__'
                      : bound.relayId || '__default__'
                  return (
                    <tr key={d.id} className="hover:bg-zinc-50/70 dark:hover:bg-white/[0.035]">
                      <td className="px-5 py-3">
                        <div className="flex items-center gap-2">
                          <Globe className="h-3.5 w-3.5 text-sky-500" />
                          <span className="font-mono font-semibold text-zinc-900 dark:text-zinc-100">
                            {d.name}
                          </span>
                        </div>
                      </td>
                      <td className="px-4 py-3">
                        {!bound ? (
                          <Badge variant="neutral">跟随全局默认通道</Badge>
                        ) : bound.mode === 'direct' ? (
                          <Badge variant="warning">25 端口直连 (Direct)</Badge>
                        ) : (
                          <Badge variant="info">{bound.relayName || bound.relayId}</Badge>
                        )}
                      </td>
                      <td className="px-5 py-3 text-right">
                        <select
                          value={currentVal}
                          disabled={bindMutation.isPending}
                          onChange={(e) =>
                            bindMutation.mutate({ domain: d.name, value: e.target.value })
                          }
                          className="h-8 rounded-lg border border-zinc-200 bg-white px-2.5 text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
                        >
                          <option value="__default__">跟随全局默认通道</option>
                          <option value="__direct__">强制 25 端口直连 (Direct MX)</option>
                          {relays.map((r) => (
                            <option key={r.id} value={r.id}>
                              中继：{r.name} ({r.host}:{r.port})
                            </option>
                          ))}
                        </select>
                      </td>
                    </tr>
                  )
                })
              )}
            </tbody>
          </table>
        </div>
      </Card>

      <Modal open={!!testRelay} onClose={() => {if (!testSend.isPending) setTestRelay(null)}} size="sm" title={`发信实测 · ${testRelay?.name ?? ''}`}>
        <form className="grid gap-3 text-sm" onSubmit={e => {e.preventDefault(); testSend.mutate()}}>
          <div>发件邮箱<MailboxPicker label="发件邮箱" username={username} managed value={sender} onChange={setSender} /></div>
          <label>收件邮箱<input required type="email" className="block w-full border p-2" value={target} onChange={e => setTarget(e.target.value)} /></label>
          <Button type="submit" disabled={!sender} loading={testSend.isPending}>发送测试邮件</Button>
          {testSend.data && <p>{testSend.data.message.status} · {testSend.data.message.id}</p>}{testSend.error && <p role="alert">{testSend.error.message}</p>}
        </form>
      </Modal>
      <RelayEditorDrawer
        key={`${editing?.id ?? 'new'}-${drawerOpen}`}
        open={drawerOpen}
        editing={editing}
        username={username}
        onClose={() => setDrawerOpen(false)}
      />

      <ConfirmDialog
        open={!!deleteTarget}
        onClose={() => setDeleteTarget(null)}
        onConfirm={() => deleteTarget && deleteMutation.mutate(deleteTarget.id)}
        loading={deleteMutation.isPending}
        danger
        title={`删除发信通道「${deleteTarget?.name}」？`}
        description="已绑定此通道的域名路由将自动解除绑定。"
        confirmLabel="确认删除"
      />
    </div>
  )
}
