import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate, useSearchParams } from 'react-router-dom'
import {
  AtSign,
  CheckCircle2,
  Eye,
  EyeOff,
  KeyRound,
  MailOpen,
  Palmtree,
  Plus,
  RefreshCw,
  Search,
  Server,
  Shield,
  Sliders,
  Sparkles,
  Trash2,
  Users,
} from 'lucide-react'
import { api } from '../api/client'
import { domainPath, useDomains, useMailboxes } from '../api/queries'
import type { Domain, MailboxAlias, MailboxItem, VacationConfig } from '../api/types'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Card } from '../components/ui/Card'
import { CopyButton } from '../components/ui/CopyButton'
import { Drawer } from '../components/ui/Drawer'
import { EmptyState, Skeleton } from '../components/ui/EmptyState'
import { ConfirmDialog, Modal } from '../components/ui/Modal'
import { QuotaBar } from '../components/ui/QuotaBar'
import { useToast } from '../components/ui/Toast'
import { cn } from '../lib/cn'
import {
  avatarStyle,
  evaluatePasswordStrength,
  formatBytes,
  formatRelativeTime,
  generateSecurePassword,
} from '../lib/format'

function CreateMailboxDrawer({
  open,
  onClose,
  username,
  domains,
  initialDomainId,
}: {
  open: boolean
  onClose: () => void
  username: string
  domains: Domain[]
  initialDomainId: string
}) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const toast = useToast()

  const activeDomains = useMemo(() => domains.filter((d) => d.enabled !== false), [domains])
  const [domainId, setDomainId] = useState(
    () =>
      initialDomainId && activeDomains.some((d) => d.id === initialDomainId)
        ? initialDomainId
        : activeDomains[0]?.id ?? '',
  )
  const [localPart, setLocalPart] = useState('')
  const [password, setPassword] = useState('')
  const [showPassword, setShowPassword] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [createdAddress, setCreatedAddress] = useState('')

  const effectiveDomainId = activeDomains.some((d) => d.id === domainId)
    ? domainId
    : activeDomains[0]?.id ?? ''
  const selectedDomain = activeDomains.find((d) => d.id === effectiveDomainId)
  const fullAddress =
    selectedDomain && localPart.trim()
      ? `${localPart.trim().toLowerCase()}@${selectedDomain.name}`
      : ''
  const strength = evaluatePasswordStrength(password)

  function handleGenerate() {
    const next = generateSecurePassword(24)
    setPassword(next)
    setShowPassword(true)
    toast.info('已生成 24 位高强度随机密码')
  }

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (busy || !selectedDomain || !fullAddress) return
    setBusy(true)
    setError('')
    try {
      const result = await api<{ mailbox: { address: string } }>(
        `${domainPath(selectedDomain.id)}/mailboxes`,
        'POST',
        { localPart: localPart.trim().toLowerCase(), password },
      )
      setCreatedAddress(result.mailbox.address)
      setLocalPart('')
      setPassword('')
      setShowPassword(false)
      toast.success('邮箱账号已创建', result.mailbox.address)
      await Promise.all([
        client.invalidateQueries({ queryKey: ['boxes', username] }),
        client.invalidateQueries({ queryKey: ['domains', username] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
    } catch (err) {
      setError(err instanceof Error ? err.message : '创建失败，请重试。')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Drawer
      open={open}
      onClose={onClose}
      title="创建邮箱账号"
      description="在已启用域名下开通独立邮箱，同时支持网页聚合访问与标准客户端认证。"
      footer={
        <>
          <Button variant="outline" size="sm" onClick={onClose} disabled={busy}>
            关闭
          </Button>
          <Button
            type="submit"
            form="create-mailbox-form"
            size="sm"
            loading={busy}
            disabled={!selectedDomain || !localPart.trim() || password.length < 12}
          >
            确认创建邮箱
          </Button>
        </>
      }
    >
      {activeDomains.length === 0 ? (
        <div className="rounded-xl border border-amber-200 bg-amber-50 p-4 text-xs text-amber-800 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-300">
          当前没有处于启用状态的域名。请先前往「域名管理」接入并启用一个域名。
          <div className="mt-3">
            <Button
              size="xs"
              onClick={() => {
                onClose()
                navigate('/domains?add=1')
              }}
            >
              前往域名管理
            </Button>
          </div>
        </div>
      ) : (
        <form id="create-mailbox-form" onSubmit={handleSubmit} className="space-y-5">
          {createdAddress && (
            <div className="rounded-xl border border-emerald-200 bg-emerald-50/80 p-3.5 dark:border-emerald-500/30 dark:bg-emerald-500/10">
              <div className="flex items-start gap-2.5">
                <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0 text-emerald-600 dark:text-emerald-400" />
                <div className="min-w-0 flex-1 text-xs">
                  <p className="font-semibold text-emerald-800 dark:text-emerald-300">
                    邮箱已创建并开始同步
                  </p>
                  <p className="mt-0.5 font-mono text-emerald-700 dark:text-emerald-200">
                    {createdAddress}
                  </p>
                  <div className="mt-2.5 flex items-center gap-2">
                    <Button
                      size="xs"
                      onClick={() => {
                        onClose()
                        navigate(`/mail?mailbox=${encodeURIComponent(createdAddress)}`)
                      }}
                    >
                      进入此邮箱收件箱 →
                    </Button>
                  </div>
                </div>
              </div>
            </div>
          )}

          <div>
            <label
              htmlFor="mb-domain"
              className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300"
            >
              所属域名
            </label>
            <select
              id="mb-domain"
              value={effectiveDomainId}
              onChange={(e) => setDomainId(e.target.value)}
              className="h-9 w-full rounded-lg border border-slate-200 bg-white px-3 font-mono text-xs text-slate-900 focus:border-blue-500 focus:outline-none focus:ring-2 focus:ring-blue-500/20 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
            >
              {activeDomains.map((d) => (
                <option key={d.id} value={d.id}>
                  {d.name}
                </option>
              ))}
            </select>
          </div>

          <div>
            <label
              htmlFor="mb-local"
              className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300"
            >
              邮箱前缀
            </label>
            <div className="flex overflow-hidden rounded-lg border border-slate-200 bg-white focus-within:border-blue-500 focus-within:ring-2 focus-within:ring-blue-500/20 dark:border-slate-700 dark:bg-slate-900">
              <input
                id="mb-local"
                type="text"
                required
                autoFocus
                maxLength={64}
                spellCheck={false}
                autoCapitalize="none"
                placeholder="例如 support / billing"
                value={localPart}
                onChange={(e) => setLocalPart(e.target.value)}
                className="h-9 min-w-0 flex-1 bg-transparent px-3 font-mono text-xs text-slate-900 placeholder:font-sans placeholder:text-slate-400 focus:outline-none dark:text-slate-100"
              />
              <span className="flex items-center border-l border-slate-200 bg-slate-50 px-3 font-mono text-xs text-slate-500 dark:border-slate-700 dark:bg-slate-800/80 dark:text-slate-400">
                @{selectedDomain?.name}
              </span>
            </div>
            <p className="mt-1 text-[11px] text-slate-500 dark:text-slate-400">
              支持字母、数字及 <code className="font-mono">. _ + -</code>，创建后即自动开启实时入站同步。
            </p>
          </div>

          <div>
            <div className="mb-1.5 flex items-center justify-between">
              <label
                htmlFor="mb-password"
                className="text-xs font-semibold text-slate-700 dark:text-slate-300"
              >
                独立邮箱密码（12–128 位）
              </label>
              <button
                type="button"
                onClick={handleGenerate}
                className="inline-flex items-center gap-1 text-[11px] font-medium text-blue-600 hover:underline dark:text-blue-400 cursor-pointer"
              >
                <Sparkles className="h-3 w-3" />
                生成高强度密码
              </button>
            </div>
            <div className="relative">
              <input
                id="mb-password"
                type={showPassword ? 'text' : 'password'}
                required
                minLength={12}
                maxLength={128}
                autoComplete="new-password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder="输入至少 12 位密码或点击右上角生成"
                className="h-9 w-full rounded-lg border border-slate-200 bg-white pr-18 pl-3 font-mono text-xs text-slate-900 placeholder:font-sans placeholder:text-slate-400 focus:border-blue-500 focus:outline-none focus:ring-2 focus:ring-blue-500/20 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
              />
              <div className="absolute top-1/2 right-1.5 flex -translate-y-1/2 items-center gap-0.5">
                {password && <CopyButton value={password} toastLabel="邮箱密码" iconOnly />}
                <button
                  type="button"
                  onClick={() => setShowPassword((v) => !v)}
                  aria-label={showPassword ? '隐藏密码' : '显示密码'}
                  className="flex h-7 w-7 items-center justify-center rounded-md text-slate-400 hover:bg-slate-100 hover:text-slate-700 dark:hover:bg-slate-800 dark:hover:text-slate-200 cursor-pointer"
                >
                  {showPassword ? <EyeOff className="h-3.5 w-3.5" /> : <Eye className="h-3.5 w-3.5" />}
                </button>
              </div>
            </div>
            <div className="mt-2 flex items-center gap-2">
              <div className="grid flex-1 grid-cols-4 gap-1">
                {[1, 2, 3, 4].map((seg) => (
                  <div
                    key={seg}
                    className={cn(
                      'h-1 rounded-full transition-colors',
                      strength.score >= seg
                        ? strength.colorClass
                        : 'bg-slate-200 dark:bg-slate-800',
                    )}
                  />
                ))}
              </div>
              <span className="text-[11px] font-medium text-slate-500 dark:text-slate-400">
                {strength.label}
              </span>
            </div>
          </div>

          <div className="rounded-xl border border-slate-200/80 bg-slate-50/80 p-3.5 dark:border-slate-800 dark:bg-slate-900/50">
            <p className="text-[11px] font-medium text-slate-500 dark:text-slate-400">
              即将创建的完整邮箱地址
            </p>
            <p className="mt-1 font-mono text-sm font-semibold text-slate-900 dark:text-white break-all">
              {fullAddress || `…@${selectedDomain?.name}`}
            </p>
          </div>

          {error && (
            <div
              role="alert"
              className="rounded-lg border border-rose-200 bg-rose-50 px-3.5 py-2.5 text-xs font-medium text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300"
            >
              {error}
            </div>
          )}
        </form>
      )}
    </Drawer>
  )
}

function AliasesDrawer({
  mailbox,
  domains,
  username,
  onClose,
}: {
  mailbox: MailboxItem | null
  domains: Domain[]
  username: string
  onClose: () => void
}) {
  const client = useQueryClient()
  const toast = useToast()
  const [items, setItems] = useState<MailboxAlias[]>(() => mailbox?.aliases ?? [])
  const [localPart, setLocalPart] = useState('')
  const [domainId, setDomainId] = useState(() => {
    const match = domains.find((d) => d.name === mailbox?.domain)
    return match?.id || domains[0]?.id || ''
  })
  const [note, setNote] = useState('')

  const save = useMutation({
    mutationFn: (nextList: MailboxAlias[]) =>
      api<{ address: string; aliases: MailboxAlias[] }>(
        `/api/v1/admin/mailboxes/${encodeURIComponent(mailbox!.address)}/aliases`,
        'PUT',
        {
          aliases: nextList.map((a) => ({
            localPart: a.localPart,
            domainId: a.domainId,
            enabled: a.enabled,
            description: a.description || '',
          })),
        },
      ),
    onSuccess: async (res) => {
      setItems(res.aliases)
      await client.invalidateQueries({ queryKey: ['boxes', username] })
      toast.success('别名配置已同步至 Stalwart')
    },
    onError: (err) => toast.error('保存别名失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  if (!mailbox) return null
  const activeDomain = domains.find((d) => d.id === domainId) || domains[0]

  function addAlias(e: FormEvent) {
    e.preventDefault()
    const clean = localPart.trim().toLowerCase()
    if (!clean || !activeDomain) return
    const addr = `${clean}@${activeDomain.name}`
    if (addr === mailbox!.address) {
      toast.error('别名不能与主邮箱地址相同')
      return
    }
    if (items.some((i) => i.address === addr)) {
      toast.error('该别名已存在于列表中')
      return
    }
    const next = [
      ...items,
      {
        address: addr,
        localPart: clean,
        domainId: activeDomain.id,
        domainName: activeDomain.name,
        enabled: true,
        description: note.trim(),
      },
    ]
    setLocalPart('')
    setNote('')
    save.mutate(next)
  }

  function generateMasked() {
    if (!activeDomain) return
    const rand = Array.from(crypto.getRandomValues(new Uint8Array(4)), (b) =>
      b.toString(16).padStart(2, '0'),
    ).join('')
    const local = `mask-${rand}`
    const addr = `${local}@${activeDomain.name}`
    const next = [
      ...items,
      {
        address: addr,
        localPart: local,
        domainId: activeDomain.id,
        domainName: activeDomain.name,
        enabled: true,
        description: '防垃圾掩码邮箱',
      },
    ]
    save.mutate(next)
  }

  function toggleItem(address: string) {
    const next = items.map((i) => (i.address === address ? { ...i, enabled: !i.enabled } : i))
    save.mutate(next)
  }

  function removeItem(address: string) {
    const next = items.filter((i) => i.address !== address)
    save.mutate(next)
  }

  return (
    <Drawer
      open={!!mailbox}
      onClose={onClose}
      width="lg"
      title="别名与掩码邮箱管理"
      description={`发往以下所有启用别名的邮件都会直接投递至 ${mailbox.address}`}
      footer={
        <Button variant="outline" size="sm" onClick={onClose}>
          完成
        </Button>
      }
    >
      <div className="space-y-5">
        {/* Add Alias Form */}
        <form
          onSubmit={addAlias}
          className="space-y-3 rounded-xl border border-slate-200/90 bg-slate-50/70 p-4 dark:border-slate-800 dark:bg-slate-900/50"
        >
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-semibold text-slate-900 dark:text-slate-100">
              新增别名地址
            </span>
            <button
              type="button"
              disabled={save.isPending || !activeDomain}
              onClick={generateMasked}
              className="inline-flex items-center gap-1 text-[11px] font-medium text-blue-600 hover:underline dark:text-blue-400 cursor-pointer disabled:opacity-50"
            >
              <Shield className="h-3 w-3" />
              一键生成随机掩码邮箱
            </button>
          </div>
          <div className="grid gap-2 sm:grid-cols-[1fr_auto]">
            <div className="flex overflow-hidden rounded-lg border border-slate-200 bg-white focus-within:border-blue-500 dark:border-slate-700 dark:bg-slate-900">
              <input
                type="text"
                required
                spellCheck={false}
                autoCapitalize="none"
                placeholder="例如 sales / github"
                value={localPart}
                onChange={(e) => setLocalPart(e.target.value)}
                className="h-8.5 min-w-0 flex-1 bg-transparent px-2.5 font-mono text-xs text-slate-900 placeholder:font-sans placeholder:text-slate-400 focus:outline-none dark:text-slate-100"
              />
              <select
                value={activeDomain?.id || ''}
                onChange={(e) => setDomainId(e.target.value)}
                className="border-l border-slate-200 bg-slate-50 px-2 font-mono text-[11px] text-slate-600 focus:outline-none dark:border-slate-700 dark:bg-slate-800 dark:text-slate-300"
              >
                {domains.map((d) => (
                  <option key={d.id} value={d.id}>
                    @{d.name}
                  </option>
                ))}
              </select>
            </div>
            <Button type="submit" size="sm" loading={save.isPending} disabled={!localPart.trim()}>
              <Plus className="h-3.5 w-3.5" />
              添加
            </Button>
          </div>
          <input
            type="text"
            maxLength={100}
            placeholder="备注（可选，例如：GitHub 账号注册专用）"
            value={note}
            onChange={(e) => setNote(e.target.value)}
            className="h-8 w-full rounded-lg border border-slate-200 bg-white px-2.5 text-xs text-slate-900 placeholder:text-slate-400 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
          />
        </form>

        {/* Aliases List */}
        <div>
          <div className="mb-2 flex items-center justify-between text-xs">
            <span className="font-semibold text-slate-900 dark:text-slate-100">
              已配置别名（{items.length}）
            </span>
            <span className="text-[11px] text-slate-400">可单条随时暂停拦截垃圾来信</span>
          </div>
          {items.length === 0 ? (
            <EmptyState
              icon={<AtSign className="h-5 w-5" />}
              title="尚未配置别名或掩码地址"
              description="通过别名可对外分发独立收件地址（支持跨托管域名），且不占用额外账号。"
            />
          ) : (
            <div className="divide-y divide-slate-100 overflow-hidden rounded-xl border border-slate-200 dark:divide-slate-800 dark:border-slate-800">
              {items.map((item) => (
                <div
                  key={item.address}
                  className="flex items-center justify-between gap-3 bg-white px-3.5 py-2.5 dark:bg-slate-900/50"
                >
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      <span
                        className={cn(
                          'truncate font-mono text-xs font-semibold',
                          item.enabled
                            ? 'text-slate-900 dark:text-slate-100'
                            : 'text-slate-400 line-through',
                        )}
                      >
                        {item.address}
                      </span>
                      <CopyButton value={item.address} toastLabel="别名地址" iconOnly className="h-6 w-6" />
                    </div>
                    {item.description && (
                      <p className="mt-0.5 truncate text-[11px] text-slate-500 dark:text-slate-400">
                        {item.description}
                      </p>
                    )}
                  </div>
                  <div className="flex items-center gap-1.5">
                    <Button
                      variant="outline"
                      size="xs"
                      disabled={save.isPending}
                      onClick={() => toggleItem(item.address)}
                    >
                      {item.enabled ? '暂停' : '启用'}
                    </Button>
                    <Button
                      variant="ghost"
                      size="icon"
                      disabled={save.isPending}
                      onClick={() => removeItem(item.address)}
                      aria-label="删除别名"
                      className="text-slate-400 hover:text-rose-600"
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>
    </Drawer>
  )
}

function ResetPasswordModal({
  mailbox,
  onClose,
}: {
  mailbox: MailboxItem | null
  onClose: () => void
}) {
  const toast = useToast()
  const [password, setPassword] = useState('')
  const [show, setShow] = useState(true)
  const strength = evaluatePasswordStrength(password)

  const reset = useMutation({
    mutationFn: () =>
      api(`/api/v1/admin/mailboxes/${encodeURIComponent(mailbox!.address)}/password`, 'PATCH', {
        password,
      }),
    onSuccess: () => {
      toast.success('邮箱独立密码已重置', mailbox!.address)
      onClose()
    },
    onError: (err) => toast.error('重置密码失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  if (!mailbox) return null

  return (
    <Modal
      open={!!mailbox}
      onClose={onClose}
      title="重置独立邮箱密码"
      description={`将立即更新 ${mailbox.address} 在 Stalwart 邮件内核中的登录与客户端认证密码。`}
      size="sm"
      footer={
        <>
          <Button variant="outline" size="sm" onClick={onClose} disabled={reset.isPending}>
            取消
          </Button>
          <Button
            size="sm"
            loading={reset.isPending}
            disabled={password.length < 12}
            onClick={() => reset.mutate()}
          >
            确认重置
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <div className="flex items-center justify-between">
          <label className="text-xs font-semibold text-slate-700 dark:text-slate-300">
            新密码（12–128 位）
          </label>
          <button
            type="button"
            onClick={() => {
              setPassword(generateSecurePassword(24))
              setShow(true)
            }}
            className="inline-flex items-center gap-1 text-[11px] font-medium text-blue-600 hover:underline dark:text-blue-400 cursor-pointer"
          >
            <Sparkles className="h-3 w-3" />
            随机生成
          </button>
        </div>
        <div className="relative">
          <input
            type={show ? 'text' : 'password'}
            autoFocus
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            placeholder="输入新密码或点击随机生成"
            className="h-9 w-full rounded-lg border border-slate-200 bg-white pr-18 pl-3 font-mono text-xs text-slate-900 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
          />
          <div className="absolute top-1/2 right-1.5 flex -translate-y-1/2 items-center gap-0.5">
            {password && <CopyButton value={password} toastLabel="新密码" iconOnly />}
            <button
              type="button"
              onClick={() => setShow((v) => !v)}
              className="flex h-7 w-7 items-center justify-center rounded-md text-slate-400 hover:bg-slate-100 hover:text-slate-700 dark:hover:bg-slate-800 cursor-pointer"
            >
              {show ? <EyeOff className="h-3.5 w-3.5" /> : <Eye className="h-3.5 w-3.5" />}
            </button>
          </div>
        </div>
        <div className="flex items-center gap-2">
          <div className="grid flex-1 grid-cols-4 gap-1">
            {[1, 2, 3, 4].map((seg) => (
              <div
                key={seg}
                className={cn(
                  'h-1 rounded-full',
                  strength.score >= seg ? strength.colorClass : 'bg-slate-200 dark:bg-slate-800',
                )}
              />
            ))}
          </div>
          <span className="text-[11px] text-slate-500 dark:text-slate-400">{strength.label}</span>
        </div>
      </div>
    </Modal>
  )
}

function ClientConfigModal({
  mailbox,
  mxHost,
  onClose,
}: {
  mailbox: MailboxItem | null
  mxHost: string
  onClose: () => void
}) {
  if (!mailbox) return null
  const host = mxHost || mailbox.domain || 'mail.example.com'
  const protocols = [
    { name: 'IMAP（收信 · 推荐）', host, port: '993', security: 'SSL / TLS' },
    { name: 'SMTP Submission（发信）', host, port: '465 / 587', security: 'SSL / STARTTLS' },
    { name: 'JMAP（现代协议）', host: `https://${host}/.well-known/jmap`, port: '443', security: 'HTTPS' },
  ]
  return (
    <Modal
      open={!!mailbox}
      onClose={onClose}
      title="标准邮件客户端连接配置"
      description={`用于 Thunderbird、Apple Mail、Outlook 等客户端接入 ${mailbox.address}`}
      size="md"
      footer={
        <Button variant="outline" size="sm" onClick={onClose}>
          完成
        </Button>
      }
    >
      <div className="space-y-4">
        <div className="flex items-center justify-between rounded-lg border border-slate-200 bg-slate-50 px-3.5 py-2.5 dark:border-slate-800 dark:bg-slate-900/60">
          <div>
            <p className="text-[11px] text-slate-500 dark:text-slate-400">登录用户名（完整邮箱地址）</p>
            <p className="font-mono text-xs font-semibold text-slate-900 dark:text-white">
              {mailbox.address}
            </p>
          </div>
          <CopyButton value={mailbox.address} toastLabel="邮箱地址" />
        </div>

        <div className="overflow-hidden rounded-lg border border-slate-200 dark:border-slate-800">
          <table className="w-full text-left text-xs">
            <thead className="bg-slate-50 text-[11px] font-semibold text-slate-500 dark:bg-slate-900 dark:text-slate-400">
              <tr>
                <th className="px-3.5 py-2.5">协议</th>
                <th className="px-3.5 py-2.5">服务器地址</th>
                <th className="px-3.5 py-2.5">端口 / 加密</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-slate-100 dark:divide-slate-800">
              {protocols.map((p) => (
                <tr key={p.name}>
                  <td className="px-3.5 py-2.5 font-medium text-slate-800 dark:text-slate-200">
                    {p.name}
                  </td>
                  <td className="px-3.5 py-2.5">
                    <div className="flex items-center gap-1 font-mono text-[11px] text-slate-700 dark:text-slate-300">
                      <span className="truncate">{p.host}</span>
                      <CopyButton value={p.host} toastLabel="服务器地址" iconOnly className="h-6 w-6" />
                    </div>
                  </td>
                  <td className="px-3.5 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-400">
                    {p.port} · {p.security}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </Modal>
  )
}

const QUOTA_PRESETS: { label: string; bytes: number }[] = [
  { label: '不限额', bytes: 0 },
  { label: '256 MB', bytes: 256 * 1024 * 1024 },
  { label: '512 MB', bytes: 512 * 1024 * 1024 },
  { label: '1 GB', bytes: 1024 * 1024 * 1024 },
  { label: '5 GB', bytes: 5 * 1024 * 1024 * 1024 },
  { label: '10 GB', bytes: 10 * 1024 * 1024 * 1024 },
]

function MailboxSettingsModal({
  mailbox,
  username,
  onClose,
}: {
  mailbox: MailboxItem | null
  username: string
  onClose: () => void
}) {
  const client = useQueryClient()
  const toast = useToast()
  const [quotaMB, setQuotaMB] = useState<string>(
    mailbox?.quotaBytes ? String(Math.round(mailbox.quotaBytes / (1024 * 1024))) : '0',
  )
  const [description, setDescription] = useState(mailbox?.description ?? '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  async function handleSave(e: FormEvent) {
    e.preventDefault()
    if (!mailbox || busy) return
    const mb = Number(quotaMB)
    if (Number.isNaN(mb) || mb < 0) {
      setError('配额必须是非负整数（0 表示不限额）')
      return
    }
    setBusy(true)
    setError('')
    try {
      await api(`/api/v1/admin/mailboxes/${encodeURIComponent(mailbox.address)}/settings`, 'PATCH', {
        quotaBytes: Math.round(mb) * 1024 * 1024,
        description: description.trim(),
      })
      toast.success('配额与备注已更新', mailbox.address)
      await Promise.all([
        client.invalidateQueries({ queryKey: ['boxes', username] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
      onClose()
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存失败')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal
      open={!!mailbox}
      onClose={onClose}
      title="邮箱配额与账号备注"
      description={mailbox ? `${mailbox.address} · 当前已用 ${formatBytes(mailbox.usedBytes ?? 0)}` : undefined}
      footer={
        <>
          <Button variant="outline" size="sm" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button type="submit" form="mb-settings-form" size="sm" loading={busy}>
            保存至 Stalwart
          </Button>
        </>
      }
    >
      <form id="mb-settings-form" onSubmit={handleSave} className="space-y-4">
        <div>
          <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
            磁盘空间配额（MB，0 为不限额）
          </label>
          <div className="mb-2 flex flex-wrap gap-1.5">
            {QUOTA_PRESETS.map((p) => {
              const mbVal = String(Math.round(p.bytes / (1024 * 1024)))
              const active = quotaMB === mbVal
              return (
                <button
                  key={p.label}
                  type="button"
                  onClick={() => setQuotaMB(mbVal)}
                  className={cn(
                    'rounded-md px-2.5 py-1 text-[11px] font-medium transition-colors cursor-pointer',
                    active
                      ? 'bg-blue-600 text-white'
                      : 'border border-slate-200 bg-slate-50 text-slate-700 hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-300 dark:hover:bg-slate-700',
                  )}
                >
                  {p.label}
                </button>
              )
            })}
          </div>
          <input
            type="number"
            min={0}
            step={64}
            value={quotaMB}
            onChange={(e) => setQuotaMB(e.target.value)}
            className="h-9 w-full rounded-lg border border-slate-200 bg-white px-3 font-mono text-xs text-slate-900 focus:border-blue-500 focus:outline-none focus:ring-2 focus:ring-blue-500/20 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
          />
        </div>

        <div>
          <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
            账号备注 / 显示说明
          </label>
          <input
            type="text"
            maxLength={120}
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            placeholder="例如：客服工单专用、财务发票归集、测试接收号"
            className="h-9 w-full rounded-lg border border-slate-200 bg-white px-3 text-xs text-slate-900 placeholder:text-slate-400 focus:border-blue-500 focus:outline-none focus:ring-2 focus:ring-blue-500/20 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
          />
        </div>

        {error && (
          <p className="rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300">
            {error}
          </p>
        )}
      </form>
    </Modal>
  )
}

function VacationDrawer({
  mailbox,
  onClose,
}: {
  mailbox: MailboxItem | null
  onClose: () => void
}) {
  const toast = useToast()
  const [loading, setLoading] = useState(false)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const [isEnabled, setIsEnabled] = useState(false)
  const [fromDate, setFromDate] = useState('')
  const [toDate, setToDate] = useState('')
  const [subject, setSubject] = useState('')
  const [textBody, setTextBody] = useState('')

  useEffect(() => {
    if (!mailbox) return
    let alive = true
    setLoading(true)
    setError('')
    api<{ vacation: VacationConfig }>(
      `/api/v1/admin/mailboxes/${encodeURIComponent(mailbox.address)}/vacation`,
      'GET',
    )
      .then((res) => {
        if (!alive) return
        const v = res.vacation
        setIsEnabled(!!v.isEnabled)
        setFromDate(v.fromDate ? v.fromDate.slice(0, 10) : '')
        setToDate(v.toDate ? v.toDate.slice(0, 10) : '')
        setSubject(v.subject ?? '')
        setTextBody(v.textBody ?? '')
      })
      .catch((err) => {
        if (alive) setError(err instanceof Error ? err.message : '读取自动回复配置失败')
      })
      .finally(() => {
        if (alive) setLoading(false)
      })
    return () => {
      alive = false
    }
  }, [mailbox])

  async function handleSave(e: FormEvent) {
    e.preventDefault()
    if (!mailbox || saving) return
    setSaving(true)
    setError('')
    try {
      await api(
        `/api/v1/admin/mailboxes/${encodeURIComponent(mailbox.address)}/vacation`,
        'PUT',
        {
          isEnabled,
          fromDate: fromDate ? `${fromDate}T00:00:00Z` : null,
          toDate: toDate ? `${toDate}T23:59:59Z` : null,
          subject: subject.trim() || null,
          textBody: textBody.trim() || null,
        },
      )
      toast.success('假期自动回复已保存', mailbox.address)
      onClose()
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存失败')
    } finally {
      setSaving(false)
    }
  }

  return (
    <Drawer
      open={!!mailbox}
      onClose={onClose}
      title="假期自动回复（JMAP Vacation）"
      description={mailbox ? `${mailbox.address} · 直连 Stalwart 原生自动答复引擎` : undefined}
      footer={
        <>
          <Button variant="outline" size="sm" onClick={onClose} disabled={saving}>
            取消
          </Button>
          <Button type="submit" form="vacation-form" size="sm" loading={saving} disabled={loading}>
            保存自动回复
          </Button>
        </>
      }
    >
      {loading ? (
        <div className="space-y-3">
          <Skeleton className="h-10 w-full" />
          <Skeleton className="h-24 w-full" />
        </div>
      ) : (
        <form id="vacation-form" onSubmit={handleSave} className="space-y-4">
          <label className="flex items-center justify-between rounded-xl border border-slate-200 bg-slate-50/80 px-4 py-3 dark:border-slate-800 dark:bg-slate-900/60 cursor-pointer">
            <div>
              <p className="text-xs font-semibold text-slate-900 dark:text-slate-100">
                启用自动回复（Out-of-Office）
              </p>
              <p className="mt-0.5 text-[11px] text-slate-500 dark:text-slate-400">
                收到新邮件时由 Stalwart 内核按设定时间自动回信
              </p>
            </div>
            <input
              type="checkbox"
              checked={isEnabled}
              onChange={(e) => setIsEnabled(e.target.checked)}
              className="h-4 w-4 rounded border-slate-300 text-blue-600 focus:ring-blue-500"
            />
          </label>

          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="mb-1 block text-xs font-semibold text-slate-700 dark:text-slate-300">
                生效起始日（可选）
              </label>
              <input
                type="date"
                value={fromDate}
                onChange={(e) => setFromDate(e.target.value)}
                className="h-9 w-full rounded-lg border border-slate-200 bg-white px-2.5 text-xs text-slate-900 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
              />
            </div>
            <div>
              <label className="mb-1 block text-xs font-semibold text-slate-700 dark:text-slate-300">
                结束日期（可选）
              </label>
              <input
                type="date"
                value={toDate}
                onChange={(e) => setToDate(e.target.value)}
                className="h-9 w-full rounded-lg border border-slate-200 bg-white px-2.5 text-xs text-slate-900 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
              />
            </div>
          </div>

          <div>
            <label className="mb-1 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              自动回复主题
            </label>
            <input
              type="text"
              value={subject}
              onChange={(e) => setSubject(e.target.value)}
              placeholder="例如：自动回复：当前休假中，将于节后处理"
              className="h-9 w-full rounded-lg border border-slate-200 bg-white px-3 text-xs text-slate-900 placeholder:text-slate-400 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
            />
          </div>

          <div>
            <label className="mb-1 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              自动回复正文
            </label>
            <textarea
              rows={6}
              value={textBody}
              onChange={(e) => setTextBody(e.target.value)}
              placeholder="您好，您的来信已收到。目前我不在办公室，返回后将尽快回复您。"
              className="w-full rounded-lg border border-slate-200 bg-white p-3 text-xs text-slate-900 placeholder:text-slate-400 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
            />
          </div>

          {error && (
            <p className="rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300">
              {error}
            </p>
          )}
        </form>
      )}
    </Drawer>
  )
}

export function MailboxesPage({ username }: { username: string }) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const toast = useToast()
  const [searchParams, setSearchParams] = useSearchParams()
  const boxesQuery = useMailboxes(username, true)
  const domainsQuery = useDomains(username, true)

  const [domainFilter, setDomainFilter] = useState('')
  const [search, setSearch] = useState('')
  const [configTarget, setConfigTarget] = useState<MailboxItem | null>(null)
  const [aliasTarget, setAliasTarget] = useState<MailboxItem | null>(null)
  const [settingsTarget, setSettingsTarget] = useState<MailboxItem | null>(null)
  const [vacationTarget, setVacationTarget] = useState<MailboxItem | null>(null)
  const [passwordTarget, setPasswordTarget] = useState<MailboxItem | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<MailboxItem | null>(null)

  const createOpen = searchParams.has('create')
  const initialDomain = searchParams.get('domain') || ''

  const deleteMutation = useMutation({
    mutationFn: (address: string) =>
      api(`/api/v1/admin/mailboxes/${encodeURIComponent(address)}`, 'DELETE'),
    onSuccess: async (_, address) => {
      setDeleteTarget(null)
      toast.success('邮箱账号已删除', address)
      await Promise.all([
        client.invalidateQueries({ queryKey: ['boxes', username] }),
        client.invalidateQueries({ queryKey: ['domains', username] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
    },
    onError: (err) => toast.error('删除失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  function openCreate(domain?: string) {
    const next = new URLSearchParams(searchParams)
    next.set('create', '1')
    if (domain) next.set('domain', domain)
    else next.delete('domain')
    setSearchParams(next)
  }

  function closeCreate() {
    const next = new URLSearchParams(searchParams)
    next.delete('create')
    next.delete('domain')
    setSearchParams(next, { replace: true })
  }

  const allBoxes = boxesQuery.data?.mailboxes ?? []
  const domains = domainsQuery.data?.domains ?? []
  const domainMap = useMemo(() => new Map(domains.map((d) => [d.name, d])), [domains])

  const domainNames = useMemo(() => {
    const set = new Set<string>()
    domains.forEach((d) => set.add(d.name))
    allBoxes.forEach((b) => {
      const dom = b.domain || b.address.split('@').at(-1)
      if (dom) set.add(dom)
    })
    return Array.from(set).sort()
  }, [domains, allBoxes])

  const filtered = useMemo(() => {
    const needle = search.trim().toLowerCase()
    return allBoxes.filter((b) => {
      const dom = b.domain || b.address.split('@').at(-1) || ''
      if (domainFilter && dom.toLowerCase() !== domainFilter.toLowerCase()) return false
      if (
        needle &&
        !b.address.toLowerCase().includes(needle) &&
        !(b.aliases ?? []).some((a) => a.address.toLowerCase().includes(needle))
      ) {
        return false
      }
      return true
    })
  }, [allBoxes, domainFilter, search])

  return (
    <div className="space-y-5">
      {/* Page Header */}
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <div className="flex items-center gap-2.5">
            <h1 className="text-xl font-bold tracking-tight text-slate-900 dark:text-slate-100">
              邮箱账号管理
            </h1>
            <Badge variant="neutral" className="tabular-nums">
              {allBoxes.length} 个账号
            </Badge>
          </div>
          <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
            统一管理全站所有域名下的邮箱账号、别名/掩码地址、存储空间与客户端密码；也可通过开放 API 远程批量创建。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            variant="outline"
            size="sm"
            loading={boxesQuery.isFetching}
            onClick={() => void boxesQuery.refetch()}
          >
            <RefreshCw className="h-3.5 w-3.5" />
            刷新
          </Button>
          <Button size="sm" onClick={() => openCreate()}>
            <Plus className="h-3.5 w-3.5" />
            创建邮箱
          </Button>
        </div>
      </div>

      {/* Filter Bar + Table Card */}
      <Card className="overflow-hidden">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-100 bg-slate-50/60 px-4 py-3 dark:border-slate-800 dark:bg-slate-900/40">
          <div className="flex flex-wrap items-center gap-1.5">
            <button
              type="button"
              onClick={() => setDomainFilter('')}
              className={cn(
                'h-7 rounded-md px-2.5 text-xs font-medium transition-colors cursor-pointer',
                domainFilter === ''
                  ? 'bg-slate-900 text-white dark:bg-blue-600'
                  : 'bg-white text-slate-600 ring-1 ring-slate-200 hover:bg-slate-100 dark:bg-slate-900 dark:text-slate-300 dark:ring-slate-700 dark:hover:bg-slate-800',
              )}
            >
              全部域名 ({allBoxes.length})
            </button>
            {domainNames.map((name) => {
              const count = allBoxes.filter(
                (b) => (b.domain || b.address.split('@').at(-1)) === name,
              ).length
              return (
                <button
                  key={name}
                  type="button"
                  onClick={() => setDomainFilter(name)}
                  className={cn(
                    'h-7 rounded-md px-2.5 font-mono text-[11px] font-medium transition-colors cursor-pointer',
                    domainFilter === name
                      ? 'bg-slate-900 text-white dark:bg-blue-600'
                      : 'bg-white text-slate-600 ring-1 ring-slate-200 hover:bg-slate-100 dark:bg-slate-900 dark:text-slate-300 dark:ring-slate-700 dark:hover:bg-slate-800',
                  )}
                >
                  {name} <span className="opacity-60">({count})</span>
                </button>
              )
            })}
          </div>

          <div className="relative w-full sm:w-64">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-slate-400" />
            <input
              type="search"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="过滤邮箱或别名地址…"
              className="h-8 w-full rounded-lg border border-slate-200 bg-white pr-3 pl-8 text-xs text-slate-900 placeholder:text-slate-400 focus:border-blue-500 focus:outline-none focus:ring-2 focus:ring-blue-500/20 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
            />
          </div>
        </div>

        {/* DataTable */}
        {boxesQuery.isPending ? (
          <div className="space-y-2.5 p-5">
            {[0, 1, 2, 3].map((i) => (
              <Skeleton key={i} className="h-12 w-full" />
            ))}
          </div>
        ) : boxesQuery.isError ? (
          <div className="p-6 text-center text-xs text-rose-600 dark:text-rose-400">
            读取邮箱列表失败：{boxesQuery.error.message}
          </div>
        ) : filtered.length === 0 ? (
          <EmptyState
            icon={<Users className="h-5 w-5" />}
            title={allBoxes.length ? '没有符合筛选条件的邮箱' : '尚未创建任何邮箱账号'}
            description={
              allBoxes.length
                ? '尝试清空搜索关键词或切换上方域名筛选。'
                : '点击右上角「创建邮箱」立即在已启用域名下开通第一个账号。'
            }
            action={
              !allBoxes.length && (
                <Button size="sm" onClick={() => openCreate()}>
                  <Plus className="h-3.5 w-3.5" />
                  创建第一个邮箱
                </Button>
              )
            }
          />
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full min-w-[820px] text-left text-xs">
              <thead className="border-b border-slate-200/80 bg-slate-50/40 text-[11px] font-semibold tracking-wide text-slate-500 uppercase dark:border-slate-800 dark:bg-slate-900/30 dark:text-slate-400">
                <tr className="whitespace-nowrap">
                  <th className="px-5 py-3">邮箱地址与别名</th>
                  <th className="px-3.5 py-3">状态</th>
                  <th className="px-3.5 py-3 text-right">邮件 / 未读</th>
                  <th className="px-3.5 py-3">存储配额</th>
                  <th className="px-3.5 py-3">最近收信</th>
                  <th className="px-5 py-3 text-right">管理操作</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-100 dark:divide-slate-800/80">
                {filtered.map((box) => {
                  const domName = box.domain || box.address.split('@').at(-1) || ''
                  const dom = domainMap.get(domName)
                  const local = box.address.split('@')[0] || '?'
                  const aliases = box.aliases ?? []
                  return (
                    <tr
                      key={box.id}
                      className="group transition-colors hover:bg-slate-50/80 dark:hover:bg-slate-800/40"
                    >
                      <td className="px-5 py-3">
                        <div className="flex items-center gap-3">
                          <div
                            className={cn(
                              'flex h-8 w-8 shrink-0 items-center justify-center rounded-lg font-mono text-xs font-bold',
                              avatarStyle(box.address),
                            )}
                          >
                            {local.slice(0, 2).toUpperCase()}
                          </div>
                          <div className="min-w-0">
                            <div className="flex items-center gap-1.5">
                              <span className="truncate font-mono text-[13px] font-semibold text-slate-900 dark:text-slate-100">
                                {box.address}
                              </span>
                              {box.description && (
                                <span className="hidden rounded bg-sky-50 px-1.5 py-0.5 text-[10px] font-medium text-sky-700 dark:bg-sky-500/15 dark:text-sky-300 xl:inline">
                                  {box.description}
                                </span>
                              )}
                              <CopyButton
                                value={box.address}
                                toastLabel="邮箱地址"
                                iconOnly
                                className="opacity-0 group-hover:opacity-100 focus:opacity-100"
                              />
                            </div>
                            {aliases.length > 0 && (
                              <div className="mt-1 flex flex-wrap items-center gap-1">
                                {aliases.slice(0, 3).map((al) => (
                                  <span
                                    key={al.address}
                                    className={cn(
                                      'rounded bg-slate-100 px-1.5 py-0.5 font-mono text-[10px] dark:bg-slate-800',
                                      al.enabled
                                        ? 'text-slate-600 dark:text-slate-300'
                                        : 'text-slate-400 line-through',
                                    )}
                                  >
                                    {al.address}
                                  </span>
                                ))}
                                {aliases.length > 3 && (
                                  <span className="text-[10px] text-slate-400">
                                    +{aliases.length - 3}
                                  </span>
                                )}
                              </div>
                            )}
                          </div>
                        </div>
                      </td>
                      <td className="px-3.5 py-3">
                        {dom ? (
                          <Badge variant={dom.enabled ? 'success' : 'warning'} dot>
                            {dom.enabled ? '收信中' : '域暂停'}
                          </Badge>
                        ) : (
                          <span className="font-mono text-slate-500">{domName}</span>
                        )}
                      </td>
                      <td className="px-3.5 py-3 text-right font-mono tabular-nums">
                        <span className="font-medium text-slate-800 dark:text-slate-200">
                          {(box.messageCount ?? 0).toLocaleString()}
                        </span>
                        {(box.unreadCount ?? 0) > 0 && (
                          <Badge variant="info" className="ml-1.5">
                            {box.unreadCount} 未读
                          </Badge>
                        )}
                      </td>
                      <td className="px-3.5 py-3">
                        <button
                          type="button"
                          onClick={() => setSettingsTarget(box)}
                          title="点击调整配额与账号备注"
                          className="w-36 text-left transition-opacity hover:opacity-80 cursor-pointer"
                        >
                          <QuotaBar
                            usedBytes={box.usedBytes ?? 0}
                            quotaBytes={box.quotaBytes ?? 0}
                            compact
                          />
                        </button>
                      </td>
                      <td className="px-3.5 py-3 text-slate-500 tabular-nums dark:text-slate-400">
                        {formatRelativeTime(box.lastReceivedAt)}
                      </td>
                      <td className="px-5 py-3 text-right">
                        <div className="inline-flex items-center justify-end gap-1">
                          <Button
                            variant="outline"
                            size="xs"
                            onClick={() => setSettingsTarget(box)}
                            title="设置存储配额与备注"
                          >
                            <Sliders className="h-3 w-3" />
                            配额
                          </Button>
                          <Button
                            variant="outline"
                            size="xs"
                            onClick={() => setAliasTarget(box)}
                            title="管理别名与掩码邮箱"
                          >
                            <AtSign className="h-3 w-3" />
                            别名{aliases.length > 0 ? ` (${aliases.length})` : ''}
                          </Button>
                          <Button
                            variant="outline"
                            size="xs"
                            onClick={() => setVacationTarget(box)}
                            title="配置假期自动回复（JMAP Vacation）"
                          >
                            <Palmtree className="h-3 w-3" />
                            休假
                          </Button>
                          <Button
                            variant="outline"
                            size="xs"
                            onClick={() => setPasswordTarget(box)}
                            title="重置独立密码"
                          >
                            <KeyRound className="h-3 w-3" />
                            改密
                          </Button>
                          <Button
                            variant="ghost"
                            size="icon"
                            onClick={() => setConfigTarget(box)}
                            title="标准客户端连接配置"
                            aria-label="客户端配置"
                          >
                            <Server className="h-3.5 w-3.5" />
                          </Button>
                          <Button
                            variant="primary"
                            size="xs"
                            onClick={() => navigate(`/mail?mailbox=${encodeURIComponent(box.id)}`)}
                          >
                            <MailOpen className="h-3 w-3" />
                            收件箱
                          </Button>
                          <Button
                            variant="ghost"
                            size="icon"
                            onClick={() => setDeleteTarget(box)}
                            title="删除邮箱账号"
                            aria-label="删除邮箱账号"
                            className="text-slate-400 hover:text-rose-600 dark:hover:text-rose-400"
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

      {/* Drawers & Modals */}
      <CreateMailboxDrawer
        key={`${createOpen}-${initialDomain}`}
        open={createOpen}
        onClose={closeCreate}
        username={username}
        domains={domains}
        initialDomainId={initialDomain}
      />

      <AliasesDrawer
        key={aliasTarget?.address || 'closed'}
        mailbox={aliasTarget}
        domains={domains}
        username={username}
        onClose={() => setAliasTarget(null)}
      />

      <MailboxSettingsModal
        key={settingsTarget ? `set-${settingsTarget.address}` : 'set-closed'}
        mailbox={settingsTarget}
        username={username}
        onClose={() => setSettingsTarget(null)}
      />

      <VacationDrawer
        key={vacationTarget ? `vac-${vacationTarget.address}` : 'vac-closed'}
        mailbox={vacationTarget}
        onClose={() => setVacationTarget(null)}
      />

      <ResetPasswordModal
        key={passwordTarget?.address || 'pw-closed'}
        mailbox={passwordTarget}
        onClose={() => setPasswordTarget(null)}
      />

      <ClientConfigModal
        mailbox={configTarget}
        mxHost={boxesQuery.data?.mxHost || ''}
        onClose={() => setConfigTarget(null)}
      />

      <ConfirmDialog
        open={!!deleteTarget}
        onClose={() => setDeleteTarget(null)}
        onConfirm={() => deleteTarget && deleteMutation.mutate(deleteTarget.address)}
        loading={deleteMutation.isPending}
        danger
        title={`永久删除邮箱 ${deleteTarget?.address}？`}
        description="此操作将从 Stalwart 邮件内核与本地检索索引中永久删除该邮箱账号及其全部历史邮件和别名，无法恢复。"
        confirmLabel="确认永久删除"
      />
    </div>
  )
}
