import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate, useSearchParams } from 'react-router-dom'
import {
  AtSign,
  CheckCircle2,
  Eye,
  EyeOff,
  KeyRound,
  Mails,
  MailOpen,
  Palmtree,
  Plus,
  Power,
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
import { domainPath, useDomains, useMailboxDefaults, useMailboxes } from '../api/queries'
import type { Domain, MailboxSortKey, MailboxAlias, MailboxItem, VacationConfig } from '../api/types'
import { BatchCreateMailboxesModal } from '../components/BatchCreateMailboxesModal'
import { DeleteMailboxesModal } from '../components/DeleteMailboxesModal'
import { QuotaPicker, quotaLabel, useQuotaChoice } from '../components/ui/QuotaPicker'
import { RowActionMenu } from '../components/ui/RowActionMenu'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Card } from '../components/ui/Card'
import { CopyButton } from '../components/ui/CopyButton'
import { Drawer } from '../components/ui/Drawer'
import { EmptyState, Skeleton } from '../components/ui/EmptyState'
import { ConfirmDialog, Modal } from '../components/ui/Modal'
import { PageHeader } from '../components/ui/PageHeader'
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

function CreateMailboxModal({
  open,
  onClose,
  username,
  domains,
  initialDomainId,
  domainsLoading,
  globalQuota,
}: {
  globalQuota?: number
  open: boolean
  onClose: () => void
  username: string
  domains: Domain[]
  initialDomainId: string
  domainsLoading: boolean
}) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const toast = useToast()

  const activeDomains = useMemo(() => domains.filter((d) => d.enabled !== false && d.allocationEnabled !== false), [domains])
  const [selectedDomainId, setSelectedDomainId] = useState<string | null>(null)
  const [localPart, setLocalPart] = useState('')
  const [password, setPassword] = useState('')
  const [showPassword, setShowPassword] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [created, setCreated] = useState<MailboxItem | null>(null)
  const [description, setDescription] = useState('')
  const quota = useQuotaChoice(null)
  const prefix = localPart.trim().toLowerCase()
  const prefixValid = /^[a-z0-9][a-z0-9._+-]{0,63}$/.test(prefix) && !prefix.endsWith('.') && !prefix.includes('..')

  const requestedDomain = selectedDomainId !== null
    ? domains.find(d => d.id === selectedDomainId)
    : initialDomainId ? domains.find(d => d.id === initialDomainId || d.name === initialDomainId) : activeDomains[0]
  const selectedDomain = requestedDomain && activeDomains.includes(requestedDomain) ? requestedDomain : undefined
  const effective = selectedDomain?.effectiveDefaultQuotaBytes ?? selectedDomain?.defaultQuotaBytes ?? globalQuota
  const strength = evaluatePasswordStrength(password)

  function handleGenerate() {
    const next = generateSecurePassword(24)
    setPassword(next)
    setShowPassword(true)
    toast.info('已生成 24 位高强度随机密码')
  }

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (busy || !selectedDomain || !prefixValid || !quota.valid || password.length < 12 || password.length > 128) return
    setBusy(true)
    setError('')
    try {
      const result = await api<{ mailbox: MailboxItem }>(
        `${domainPath(selectedDomain.id)}/mailboxes`,
        'POST',
        { localPart: localPart.trim().toLowerCase(), password, ...(description.trim() && { description: description.trim() }),
          ...(quota.value !== null && { quotaBytes: quota.value }) },
      )
      setPassword(password)
      setCreated({ ...result.mailbox, description: result.mailbox.description ?? description.trim(), quotaBytes: result.mailbox.quotaBytes ?? quota.value ?? effective })
      setLocalPart('')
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
    <Modal size="md"
      open={open}
      onClose={onClose}
      title="创建邮箱账号"
      description="选择已启用且允许分配新邮箱的域名，开通独立邮箱。"
      footer={!created &&
        <>
          <Button variant="outline" size="sm" onClick={onClose} disabled={busy}>
            关闭
          </Button>
          <Button
            type="submit"
            form="create-mailbox-form"
            size="sm"
            loading={busy}
            disabled={!selectedDomain || !prefixValid || !quota.valid || password.length < 12}
          >
            确认创建邮箱
          </Button>
        </>
      }
    >
      {created ? <div className="space-y-4 text-sm">
        <p className="flex items-center gap-2 font-semibold text-emerald-600"><CheckCircle2 size={16} />邮箱已创建</p>
        <p className="break-all font-mono">{created.address}</p>
        <p className="text-xs text-zinc-500">已应用配额：{created.quotaBytes == null ? '—' : quotaLabel(created.quotaBytes)}</p>
        {created.description && <p className="break-words text-xs">{created.description}</p>}
        <div className="flex flex-wrap items-center gap-2">
          <CopyButton value={`${created.address}\n${password}`} label="复制账号与密码" />
          <Button variant="outline" size="xs" onClick={() => { setPassword(''); setCreated(null); setDescription(''); quota.setMode('inherit'); quota.setCustom('') }}>继续创建下一个</Button>
          <Button size="xs" onClick={() => { onClose(); navigate(`/mail?mailbox=${encodeURIComponent(created.id || created.address)}`) }}>进入收件箱 →</Button>
        </div>
      </div> : domainsLoading ? <div role="status" aria-label="正在加载域名"><Skeleton className="h-16 w-full" /></div> : activeDomains.length === 0 ? (
        <div className="rounded-xl border border-amber-200 bg-amber-50 p-4 text-xs text-amber-800 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-300">
          当前没有可分配新邮箱的域名。请前往「域名管理」启用域名并开启新邮箱分配。
          <div className="mt-3">
            <Button
              size="xs"
              onClick={() => {
                onClose()
                navigate(domains.length ? '/domains' : '/domains?add=1')
              }}
            >
              前往域名管理
            </Button>
          </div>
        </div>
      ) : (
        <form id="create-mailbox-form" onSubmit={handleSubmit} className="space-y-5">

          <div>
            <label
              htmlFor="mb-domain"
              className="mb-1.5 block text-xs font-semibold text-zinc-700 dark:text-zinc-300"
            >
              所属域名
            </label>
            <select
              id="mb-domain"
              value={selectedDomain?.id ?? ''}
              onChange={(e) => setSelectedDomainId(e.target.value)}
              className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 font-mono text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none focus:ring-2 focus:ring-indigo-500/20 dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            >
              {!selectedDomain && <option value="" disabled>请选择域名</option>}
              {activeDomains.map((d) => (
                <option key={d.id} value={d.id}>
                  {d.name}
                </option>
              ))}
            </select>
            {!selectedDomain && (
              <p role="alert" className="mt-1 text-xs text-amber-600">
                {requestedDomain?.allocationEnabled === false
                  ? '指定的域名已关闭新邮箱分配，请手动选择其他域名'
                  : '指定的域名不可用或已暂停，请手动选择一个启用中的域名'}
              </p>
            )}
            <p className="mt-1 text-xs text-zinc-500">本域默认配额：{effective == null ? '—' : quotaLabel(effective)}{effective ? (selectedDomain?.defaultQuotaBytes == null ? '（继承全站默认）' : '（本域自定义）') : ''}</p>
          </div>

          <div>
            <label
              htmlFor="mb-local"
              className="mb-1.5 block text-xs font-semibold text-zinc-700 dark:text-zinc-300"
            >
              邮箱地址
            </label>
            <div className="flex overflow-hidden rounded-lg border border-zinc-200 bg-white focus-within:border-indigo-500 focus-within:ring-2 focus-within:ring-indigo-500/20 dark:border-white/[0.1] dark:bg-[#101219]">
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
                className="h-9 min-w-0 flex-1 bg-transparent px-3 font-mono text-xs text-zinc-900 placeholder:font-sans placeholder:text-zinc-400 focus:outline-none dark:text-zinc-100"
              />
              <span title={selectedDomain?.name} className="max-w-[55%] truncate border-l border-zinc-200 bg-zinc-50 px-3 py-2 font-mono text-xs text-zinc-500 dark:border-white/[0.1] dark:bg-white/[0.06] dark:text-zinc-400">
                @{selectedDomain?.name}
              </span>
            </div>
            <p className="mt-1 text-[11px] text-zinc-500 dark:text-zinc-400">
              {localPart && (prefixValid ? '前缀有效。' : '前缀格式无效。')}支持字母、数字及 <code className="font-mono">. _ + -</code>，创建后即自动开启实时入站同步。
            </p>
          </div>

          <div>
            <div className="mb-1.5 flex items-center justify-between">
              <label
                htmlFor="mb-password"
                className="text-xs font-semibold text-zinc-700 dark:text-zinc-300"
              >
                独立邮箱密码（12–128 位）
              </label>
              <button
                type="button"
                onClick={handleGenerate}
                className="inline-flex items-center gap-1 text-[11px] font-medium text-indigo-600 hover:underline dark:text-indigo-400 cursor-pointer"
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
                className="h-9 w-full rounded-lg border border-zinc-200 bg-white pr-18 pl-3 font-mono text-xs text-zinc-900 placeholder:font-sans placeholder:text-zinc-400 focus:border-indigo-500 focus:outline-none focus:ring-2 focus:ring-indigo-500/20 dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
              />
              <div className="absolute top-1/2 right-1.5 flex -translate-y-1/2 items-center gap-0.5">
                {password && <CopyButton value={password} toastLabel="邮箱密码" iconOnly />}
                <button
                  type="button"
                  onClick={() => setShowPassword((v) => !v)}
                  aria-label={showPassword ? '隐藏密码' : '显示密码'}
                  className="flex h-7 w-7 items-center justify-center rounded-md text-zinc-400 hover:bg-zinc-100 hover:text-zinc-700 dark:hover:bg-white/[0.06] dark:hover:text-zinc-200 cursor-pointer"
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
                        : 'bg-zinc-200 dark:bg-white/[0.06]',
                    )}
                  />
                ))}
              </div>
              <span className="text-[11px] font-medium text-zinc-500 dark:text-zinc-400">
                {strength.label}
              </span>
            </div>
          </div>

          <QuotaPicker choice={quota} label="初始存储配额" inheritLabel={`遵循默认${effective == null ? '' : ` · ${quotaLabel(effective)}`}`} />
          <label className="block text-xs font-semibold">账号用途备注（可选）
            <input value={description} onChange={e => setDescription(e.target.value)} maxLength={120}
              placeholder="例如：客服工单 / 财务账单 / GitHub 注册" className={`${fieldClass} mt-1.5 w-full`} />
          </label>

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
    </Modal>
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
          className="space-y-3 rounded-xl border border-zinc-200/90 bg-zinc-50/70 p-4 dark:border-white/[0.08] dark:bg-white/[0.025]"
        >
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-semibold text-zinc-900 dark:text-zinc-100">
              新增别名地址
            </span>
            <button
              type="button"
              disabled={save.isPending || !activeDomain}
              onClick={generateMasked}
              className="inline-flex items-center gap-1 text-[11px] font-medium text-indigo-600 hover:underline dark:text-indigo-400 cursor-pointer disabled:opacity-50"
            >
              <Shield className="h-3 w-3" />
              一键生成随机掩码邮箱
            </button>
          </div>
          <div className="grid gap-2 sm:grid-cols-[1fr_auto]">
            <div className="flex overflow-hidden rounded-lg border border-zinc-200 bg-white focus-within:border-indigo-500 dark:border-white/[0.1] dark:bg-[#101219]">
              <input
                type="text"
                required
                spellCheck={false}
                autoCapitalize="none"
                placeholder="例如 sales / github"
                value={localPart}
                onChange={(e) => setLocalPart(e.target.value)}
                className="h-8.5 min-w-0 flex-1 bg-transparent px-2.5 font-mono text-xs text-zinc-900 placeholder:font-sans placeholder:text-zinc-400 focus:outline-none dark:text-zinc-100"
              />
              <select
                value={activeDomain?.id || ''}
                onChange={(e) => setDomainId(e.target.value)}
                className="border-l border-zinc-200 bg-zinc-50 px-2 font-mono text-[11px] text-zinc-600 focus:outline-none dark:border-white/[0.1] dark:bg-white/[0.06] dark:text-zinc-300"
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
            className="h-8 w-full rounded-lg border border-zinc-200 bg-white px-2.5 text-xs text-zinc-900 placeholder:text-zinc-400 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
          />
        </form>

        {/* Aliases List */}
        <div>
          <div className="mb-2 flex items-center justify-between text-xs">
            <span className="font-semibold text-zinc-900 dark:text-zinc-100">
              已配置别名（{items.length}）
            </span>
            <span className="text-[11px] text-zinc-400">可单条随时暂停拦截垃圾来信</span>
          </div>
          {items.length === 0 ? (
            <EmptyState
              icon={<AtSign className="h-5 w-5" />}
              title="尚未配置别名或掩码地址"
              description="通过别名可对外分发独立收件地址（支持跨托管域名），且不占用额外账号。"
            />
          ) : (
            <div className="divide-y divide-zinc-100 overflow-hidden rounded-xl border border-zinc-200 dark:divide-white/[0.06] dark:border-white/[0.08]">
              {items.map((item) => (
                <div
                  key={item.address}
                  className="flex items-center justify-between gap-3 bg-white px-3.5 py-2.5 dark:bg-white/[0.025]"
                >
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      <span
                        className={cn(
                          'truncate font-mono text-xs font-semibold',
                          item.enabled
                            ? 'text-zinc-900 dark:text-zinc-100'
                            : 'text-zinc-400 line-through',
                        )}
                      >
                        {item.address}
                      </span>
                      <CopyButton value={item.address} toastLabel="别名地址" iconOnly className="h-6 w-6" />
                    </div>
                    {item.description && (
                      <p className="mt-0.5 truncate text-[11px] text-zinc-500 dark:text-zinc-400">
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
                      className="text-zinc-400 hover:text-rose-600"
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
          <label className="text-xs font-semibold text-zinc-700 dark:text-zinc-300">
            新密码（12–128 位）
          </label>
          <button
            type="button"
            onClick={() => {
              setPassword(generateSecurePassword(24))
              setShow(true)
            }}
            className="inline-flex items-center gap-1 text-[11px] font-medium text-indigo-600 hover:underline dark:text-indigo-400 cursor-pointer"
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
            className="h-9 w-full rounded-lg border border-zinc-200 bg-white pr-18 pl-3 font-mono text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
          />
          <div className="absolute top-1/2 right-1.5 flex -translate-y-1/2 items-center gap-0.5">
            {password && <CopyButton value={password} toastLabel="新密码" iconOnly />}
            <button
              type="button"
              onClick={() => setShow((v) => !v)}
              className="flex h-7 w-7 items-center justify-center rounded-md text-zinc-400 hover:bg-zinc-100 hover:text-zinc-700 dark:hover:bg-white/[0.06] cursor-pointer"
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
                  strength.score >= seg ? strength.colorClass : 'bg-zinc-200 dark:bg-white/[0.06]',
                )}
              />
            ))}
          </div>
          <span className="text-[11px] text-zinc-500 dark:text-zinc-400">{strength.label}</span>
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
        <div className="flex items-center justify-between rounded-lg border border-zinc-200 bg-zinc-50 px-3.5 py-2.5 dark:border-white/[0.08] dark:bg-white/[0.025]">
          <div>
            <p className="text-[11px] text-zinc-500 dark:text-zinc-400">登录用户名（完整邮箱地址）</p>
            <p className="font-mono text-xs font-semibold text-zinc-900 dark:text-white">
              {mailbox.address}
            </p>
          </div>
          <CopyButton value={mailbox.address} toastLabel="邮箱地址" />
        </div>

        <div className="overflow-hidden rounded-lg border border-zinc-200 dark:border-white/[0.08]">
          <table className="w-full text-left text-xs">
            <thead className="bg-zinc-50 text-[11px] font-semibold text-zinc-500 dark:bg-[#101219] dark:text-zinc-400">
              <tr>
                <th className="px-3.5 py-2.5">协议</th>
                <th className="px-3.5 py-2.5">服务器地址</th>
                <th className="px-3.5 py-2.5">端口 / 加密</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
              {protocols.map((p) => (
                <tr key={p.name}>
                  <td className="px-3.5 py-2.5 font-medium text-zinc-800 dark:text-zinc-200">
                    {p.name}
                  </td>
                  <td className="px-3.5 py-2.5">
                    <div className="flex items-center gap-1 font-mono text-[11px] text-zinc-700 dark:text-zinc-300">
                      <span className="truncate">{p.host}</span>
                      <CopyButton value={p.host} toastLabel="服务器地址" iconOnly className="h-6 w-6" />
                    </div>
                  </td>
                  <td className="px-3.5 py-2.5 font-mono text-[11px] text-zinc-600 dark:text-zinc-400">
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
  const quota = useQuotaChoice(mailbox?.quotaBytes ?? 0)
  const [description, setDescription] = useState(mailbox?.description ?? '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  async function handleSave(e: FormEvent) {
    e.preventDefault()
    if (!mailbox || busy || !quota.valid) return
    setBusy(true)
    setError('')
    try {
      await api(`/api/v1/admin/mailboxes/${encodeURIComponent(mailbox.address)}/settings`, 'PATCH', {
        ...(quota.value !== (mailbox.quotaBytes ?? 0) && { quotaBytes: quota.value }),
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
          <Button type="submit" form="mb-settings-form" size="sm" disabled={!quota.valid} loading={busy}>
            保存至 Stalwart
          </Button>
        </>
      }
    >
      <form id="mb-settings-form" onSubmit={handleSave} className="space-y-4">
        <QuotaPicker label="磁盘空间配额" choice={quota} />

        <div>
          <label className="mb-1.5 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
            账号备注 / 显示说明
          </label>
          <input
            type="text"
            maxLength={120}
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            placeholder="例如：客服工单专用、财务发票归集、测试接收号"
            className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 text-xs text-zinc-900 placeholder:text-zinc-400 focus:border-indigo-500 focus:outline-none focus:ring-2 focus:ring-indigo-500/20 dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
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
          <label className="flex items-center justify-between rounded-xl border border-zinc-200 bg-zinc-50/80 px-4 py-3 dark:border-white/[0.08] dark:bg-white/[0.025] cursor-pointer">
            <div>
              <p className="text-xs font-semibold text-zinc-900 dark:text-zinc-100">
                启用自动回复（Out-of-Office）
              </p>
              <p className="mt-0.5 text-[11px] text-zinc-500 dark:text-zinc-400">
                收到新邮件时由 Stalwart 内核按设定时间自动回信
              </p>
            </div>
            <input
              type="checkbox"
              checked={isEnabled}
              onChange={(e) => setIsEnabled(e.target.checked)}
              className="h-4 w-4 rounded border-zinc-300 text-indigo-600 focus:ring-indigo-500"
            />
          </label>

          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="mb-1 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
                生效起始日（可选）
              </label>
              <input
                type="date"
                value={fromDate}
                onChange={(e) => setFromDate(e.target.value)}
                className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-2.5 text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
              />
            </div>
            <div>
              <label className="mb-1 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
                结束日期（可选）
              </label>
              <input
                type="date"
                value={toDate}
                onChange={(e) => setToDate(e.target.value)}
                className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-2.5 text-xs text-zinc-900 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
              />
            </div>
          </div>

          <div>
            <label className="mb-1 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
              自动回复主题
            </label>
            <input
              type="text"
              value={subject}
              onChange={(e) => setSubject(e.target.value)}
              placeholder="例如：自动回复：当前休假中，将于节后处理"
              className="h-9 w-full rounded-lg border border-zinc-200 bg-white px-3 text-xs text-zinc-900 placeholder:text-zinc-400 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            />
          </div>

          <div>
            <label className="mb-1 block text-xs font-semibold text-zinc-700 dark:text-zinc-300">
              自动回复正文
            </label>
            <textarea
              rows={6}
              value={textBody}
              onChange={(e) => setTextBody(e.target.value)}
              placeholder="您好，您的来信已收到。目前我不在办公室，返回后将尽快回复您。"
              className="w-full rounded-lg border border-zinc-200 bg-white p-3 text-xs text-zinc-900 placeholder:text-zinc-400 focus:border-indigo-500 focus:outline-none dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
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

const PAGE_SIZE = 50
type MailboxAccess = 'enabled' | 'disabled' | 'pending' | 'unmanaged'
type AccessChange = { address: string; mailboxUid: string; enabled: boolean }

function mailboxAccessLabel(access?: MailboxAccess) {
  switch (access) {
    case 'enabled': return '已启用'
    case 'disabled': return '已停用'
    case 'pending': return '状态不一致'
    case 'unmanaged': return '需核对权限'
    default: return '状态未知'
  }
}
const fieldClass = 'h-8 min-w-0 max-w-full rounded-lg border border-zinc-200/80 bg-white px-2.5 text-xs dark:border-white/[0.08] dark:bg-[#101219]'

function DefaultQuotaModal({ username, initial, onClose }: { username: string; initial: number; onClose: () => void }) {
  const quota = useQuotaChoice(initial, true)
  const client = useQueryClient()
  const toast = useToast()
  const save = useMutation({
    mutationFn: () => api('/api/v1/admin/mailbox-defaults', 'PUT', { defaultQuotaBytes: quota.value }),
    onSuccess: async () => {
      await Promise.all(['mailbox-defaults', 'boxes', 'domains'].map(key => client.invalidateQueries({ queryKey: [key, username] })))
      toast.success('全站默认配额已更新')
      onClose()
    },
    onError: err => toast.error('保存默认配额失败', err.message),
  })
  return <Modal open size="sm" title="默认配额策略" description="单邮箱自定义 > 单域名默认 > 全站默认" onClose={onClose}
    footer={<Button size="sm" loading={save.isPending} disabled={!quota.valid} onClick={() => save.mutate()}>保存策略</Button>}>
    <QuotaPicker label="全站默认配额" choice={quota} />
  </Modal>
}

export function MailboxesPage({ username, allowedDomains, superAdmin = false }: { username: string; allowedDomains?: string[]; superAdmin?: boolean }) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const toast = useToast()
  const [searchParams, setSearchParams] = useSearchParams()
  const [policyOpen, setPolicyOpen] = useState(false)
  const [batchOpen, setBatchOpen] = useState(false)
  const defaults = useMailboxDefaults(username, superAdmin)
  const domainsQuery = useDomains(username, true)

  const [domainFilter, setDomainFilter] = useState('')
  const [search, setSearch] = useState('')
  const [q, setQ] = useState('')
  const [unreadOnly, setUnreadOnly] = useState(false)
  const [sort, setSort] = useState<MailboxSortKey>('address')
  const [page, setPage] = useState(0)
  useEffect(() => {
    if (search.trim() === q) return
    const timer = window.setTimeout(() => { setQ(search.trim()); setPage(0) }, 250)
    return () => window.clearTimeout(timer)
  }, [search, q])
  const boxesQuery = useMailboxes(username, true, { managed: true, q, domain: domainFilter, sort, unreadOnly, limit: PAGE_SIZE, offset: page * PAGE_SIZE })
  const [configTarget, setConfigTarget] = useState<MailboxItem | null>(null)
  const [aliasTarget, setAliasTarget] = useState<MailboxItem | null>(null)
  const [settingsTarget, setSettingsTarget] = useState<MailboxItem | null>(null)
  const [vacationTarget, setVacationTarget] = useState<MailboxItem | null>(null)
  const [passwordTarget, setPasswordTarget] = useState<MailboxItem | null>(null)
  const [accessTarget, setAccessTarget] = useState<AccessChange | null>(null)
  const [deleteTargets, setDeleteTargets] = useState<MailboxItem[]>([])
  const [selected, setSelected] = useState<Set<string>>(() => new Set())
  useEffect(() => {
    setSelected(new Set())
  }, [username, domainFilter, search, q, unreadOnly, sort, page])

  const createOpen = searchParams.has('create')
  const initialDomain = searchParams.get('domain') || ''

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

  const allBoxes = (boxesQuery.data?.mailboxes ?? []).filter(b => !allowedDomains || allowedDomains.includes(b.domain || b.address.split('@').at(-1) || ''))
  const uids = allBoxes.flatMap(box => box.mailboxUid ? [box.mailboxUid] : [])
  const selectionLocked = boxesQuery.isPlaceholderData || boxesQuery.isError || search.trim() !== q
  const checkedBoxes = allBoxes.filter(box => box.mailboxUid && selected.has(box.mailboxUid))
  const allChecked = uids.length > 0 && checkedBoxes.length === uids.length
  const accessQuery = useQuery({
    queryKey: ['mailbox-access', username, uids],
    enabled: superAdmin && uids.length > 0 && !boxesQuery.isPlaceholderData,
    queryFn: ({ signal }) => api<{ access: Record<string, MailboxAccess> }>(
      `/api/v1/admin/mailboxes/access?${new URLSearchParams(uids.map(uid => ['uid', uid]))}`, 'GET', undefined, signal,
    ),
    retry: false,
    refetchInterval: 60_000,
  })
  const refreshAccess = () => client.invalidateQueries({ queryKey: ['mailbox-access', username] })
  const accessMutation = useMutation({
    mutationFn: async ({ address, mailboxUid, enabled }: AccessChange) => {
      const result = await api<{ mailboxUid: string; enabled: boolean }>(
        `/api/v1/admin/mailboxes/${encodeURIComponent(address)}/access`, 'PUT', { mailboxUid, enabled },
      )
      if (result.mailboxUid !== mailboxUid || result.enabled !== enabled) throw new Error('未能确认邮箱状态，请刷新核对')
    },
    onSuccess: (_, target) => toast.success(target.enabled ? '邮箱已启用' : '邮箱已停用，历史邮件已保留', target.address),
    onError: err => toast.error('邮箱状态变更未确认', err.message),
    onSettled: async () => {
      setAccessTarget(null)
      await refreshAccess()
    },
  })
  const domains = domainsQuery.data?.domains ?? []
  const domainMap = useMemo(() => new Map(domains.map((d) => [d.name, d])), [domains])

  const data = boxesQuery.data
  const total = data?.total ?? allBoxes.length
  const totalAll = data?.totalAll ?? total
  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE))
  const summary = data?.summary
  const globalQuota = defaults.data?.defaultQuotaBytes ?? data?.defaultQuotaBytes
  const facets = new Map(domains.map(domain => [domain.name, domain.mailboxCount ?? 0]))
  for (const facet of data?.domains ?? []) facets.set(facet.name, facet.count)
  useEffect(() => {
    if (data && !boxesQuery.isPlaceholderData && page >= totalPages) setPage(totalPages - 1)
  }, [page, totalPages, data, boxesQuery.isPlaceholderData])

  return (
    <div className="space-y-5">
      <PageHeader
        title="邮箱账号管理"
        badge={
          <Badge variant="neutral" className="tabular-nums">
            {totalAll} 个账号{(domainFilter || q || unreadOnly) && ` · 筛选 ${total}`}
          </Badge>
        }
        description="统一管理全站所有域名下的邮箱账号、别名/掩码地址、存储空间与客户端密码；也可通过开放 API 远程批量创建。"
        actions={
          <>
            {superAdmin ? <Button variant="outline" size="sm" disabled={globalQuota == null} onClick={() => setPolicyOpen(true)}>默认配额策略</Button>
              : globalQuota != null && <span className="text-xs text-zinc-500" title="在域名管理 → 域名设置中配置本域默认配额">全站默认配额：{quotaLabel(globalQuota)}</span>}
            <Button
              variant="outline"
              size="sm"
              loading={boxesQuery.isFetching || accessQuery.isFetching}
              onClick={() => { void boxesQuery.refetch(); void refreshAccess() }}
            >
              <RefreshCw className="h-3.5 w-3.5" />
              刷新
            </Button>
            <Button variant="outline" size="sm" aria-haspopup="dialog" disabled={allowedDomains?.length === 0}
              onClick={() => setBatchOpen(true)}>
              <Mails className="h-3.5 w-3.5" />
              批量创建
            </Button>
            <Button size="sm" onClick={() => openCreate()}>
              <Plus className="h-3.5 w-3.5" />
              创建邮箱
            </Button>
          </>
        }
      />

      {/* Filter Bar + Table Card */}
      <Card className="overflow-hidden">
        <dl className="grid grid-cols-2 gap-px border-b border-zinc-200/80 bg-zinc-200/80 dark:border-white/[0.08] dark:bg-white/[0.08] lg:grid-cols-4">
          {[
            ['账号与别名', `${summary?.mailboxCount ?? totalAll} 个账号 · ${summary?.aliasCount ?? '—'} 个别名`],
            ['邮件与未读', `${summary?.total ?? '—'} 封 · ${summary?.unread ?? '—'} 未读`],
            ['累计存储', `${formatBytes(summary?.usedBytes ?? 0)} / ${summary?.quotaBytes ? formatBytes(summary.quotaBytes) : '含不限额'}`],
            ['全站默认配额', globalQuota == null ? '—' : quotaLabel(globalQuota)],
          ].map(([name, value]) => <div key={name} className="bg-white px-4 py-3 dark:bg-[#101219]"><dt className="text-[11px] text-zinc-500">{name}</dt><dd className="mt-1 text-sm font-semibold tabular-nums">{value}</dd></div>)}
        </dl>
        <div className="flex flex-wrap items-center gap-2 border-b border-zinc-200/80 p-3 dark:border-white/[0.08]">
          <select aria-label="按域名筛选" className={fieldClass} value={domainFilter} onChange={e => { setDomainFilter(e.target.value); setPage(0) }}>
            <option value="">全部域名 ({totalAll})</option>
            {[...facets.keys()].sort().map(name => <option key={name} value={name}>{name} ({facets.get(name)})</option>)}
          </select>
          <div className="relative min-w-40 flex-1">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-zinc-400" />
            <input
              type="search"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              aria-label="搜索邮箱、备注或别名" placeholder="搜索邮箱、备注或别名…"
              className="h-8 w-full rounded-lg border border-zinc-200 bg-white pr-3 pl-8 text-xs text-zinc-900 placeholder:text-zinc-400 focus:border-indigo-500 focus:outline-none focus:ring-2 focus:ring-indigo-500/20 dark:border-white/[0.1] dark:bg-[#101219] dark:text-zinc-100"
            />
          </div>
          <Button size="xs" variant={unreadOnly ? 'secondary' : 'outline'} aria-pressed={unreadOnly} onClick={() => { setUnreadOnly(!unreadOnly); setPage(0) }}>仅看未读</Button>
          <select aria-label="排序方式" className={fieldClass} value={sort} onChange={e => { setSort(e.target.value as MailboxSortKey); setPage(0) }}>
            <option value="address">按地址 A–Z</option><option value="unread">未读最多</option><option value="usage">存储占比最高</option><option value="recent">最近收信</option>
          </select>
          <Button size="xs" variant="outline" className="text-red-600 dark:text-red-400"
            disabled={selectionLocked || checkedBoxes.length === 0} onClick={() => setDeleteTargets(checkedBoxes)}>
            <Trash2 className="h-3.5 w-3.5" />批量删除{checkedBoxes.length > 0 && `（${checkedBoxes.length}）`}
          </Button>
        </div>

        {superAdmin && accessQuery.isError && <p role="alert" className="px-5 py-3 text-xs text-amber-700 dark:text-amber-400">
          无法核实邮箱权限，已暂停状态切换。请刷新重试。
        </p>}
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
        ) : allBoxes.length === 0 ? (
          <EmptyState
            icon={<Users className="h-5 w-5" />}
            title={totalAll ? '没有符合筛选条件的邮箱' : '尚未创建任何邮箱账号'}
            description={
              totalAll
                ? '尝试清空搜索关键词或切换上方域名筛选。'
                : '点击右上角「创建邮箱」立即在已启用域名下开通第一个账号。'
            }
            action={
              !totalAll && (
                <Button size="sm" onClick={() => openCreate()}>
                  <Plus className="h-3.5 w-3.5" />
                  创建第一个邮箱
                </Button>
              )
            }
          />
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full min-w-[680px] text-left text-xs">
              <thead className="border-b border-zinc-200/80 bg-zinc-50/40 text-[11px] font-semibold tracking-wide text-zinc-500 uppercase dark:border-white/[0.08] dark:bg-white/[0.02] dark:text-zinc-400">
                <tr className="whitespace-nowrap">
                  <th className="w-9 py-3 pl-4">
                    <input type="checkbox" aria-label="全选本页邮箱" title="全选本页邮箱" checked={allChecked}
                      ref={el => { if (el) el.indeterminate = !allChecked && checkedBoxes.length > 0 }}
                      disabled={selectionLocked || !uids.length} className="accent-indigo-600"
                      onChange={e => setSelected(new Set(e.target.checked ? uids : []))} />
                  </th>
                  <th className="px-3 py-3">邮箱地址与别名</th>
                  <th className="px-3.5 py-3">状态</th>
                  <th className="px-3.5 py-3 text-right">邮件 / 未读</th>
                  <th className="px-3.5 py-3">存储配额</th>
                  <th className="px-3.5 py-3">最近收信</th>
                  <th className="px-5 py-3 text-right">操作</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-zinc-100 dark:divide-white/[0.06]">
                {allBoxes.map((box) => {
                  const domName = box.domain || box.address.split('@').at(-1) || ''
                  const dom = domainMap.get(domName)
                  const local = box.address.split('@')[0] || '?'
                  const aliases = box.aliases ?? []
                  const mailboxUid = box.mailboxUid
                  const access = superAdmin && mailboxUid && accessQuery.isSuccess ? accessQuery.data.access?.[mailboxUid] : undefined
                  const accessActions = !mailboxUid || accessMutation.isPending || boxesQuery.isPlaceholderData ? [] : [
                    ...(access === 'enabled' || access === 'pending' ? [{
                      label: access === 'pending' ? '重试停用' : '停用邮箱', icon: Power,
                      run: () => setAccessTarget({ address: box.address, mailboxUid, enabled: false }),
                    }] : []),
                    ...(access === 'disabled' || access === 'pending' ? [{
                      label: '启用邮箱', icon: Power, run: () => setAccessTarget({ address: box.address, mailboxUid, enabled: true }),
                    }] : []),
                  ]
                  return (
                    <tr
                      key={box.id}
                      className="group transition-colors hover:bg-zinc-50/80 dark:hover:bg-white/[0.035]"
                    >
                      <td className="py-3 pl-4">
                        <input type="checkbox" aria-label={`选择 ${box.address}`} className="accent-indigo-600"
                          checked={!!mailboxUid && selected.has(mailboxUid)} disabled={selectionLocked || !mailboxUid}
                          onChange={() => {
                            if (!mailboxUid) return
                            setSelected(prev => {
                              const next = new Set(prev)
                              if (next.has(mailboxUid)) next.delete(mailboxUid)
                              else next.add(mailboxUid)
                              return next
                            })
                          }} />
                      </td>
                      <td className="max-w-48 px-3 py-3">
                        <div className="flex items-center gap-2">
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
                              <span title={box.address} className="truncate font-mono text-[13px] font-semibold text-zinc-900 dark:text-zinc-100">
                                {box.address}
                              </span>
                              <CopyButton
                                value={box.address}
                                toastLabel="邮箱地址"
                                iconOnly
                                className="opacity-0 group-hover:opacity-100 focus:opacity-100"
                              />
                            </div>
                            {box.description && <p title={box.description} className="max-w-52 truncate text-[11px] text-zinc-500">{box.description}</p>}
                            {aliases.length > 0 && (
                              <div className="mt-1 flex flex-wrap items-center gap-1">
                                {aliases.slice(0, 3).map((al) => (
                                  <span
                                    key={al.address}
                                    className={cn(
                                      'max-w-full truncate rounded bg-zinc-100 px-1.5 py-0.5 font-mono text-[10px] dark:bg-white/[0.06]',
                                      al.enabled
                                        ? 'text-zinc-600 dark:text-zinc-300'
                                        : 'text-zinc-400 line-through',
                                    )}
                                  >
                                    {al.address}
                                  </span>
                                ))}
                                {aliases.length > 3 && (
                                  <span className="text-[10px] text-zinc-400">
                                    +{aliases.length - 3}
                                  </span>
                                )}
                              </div>
                            )}
                          </div>
                        </div>
                      </td>
                      <td className="px-3.5 py-3">
                        <div className="flex flex-wrap gap-1">
                          {superAdmin && <Badge variant={access === 'enabled' ? 'success' : access === 'disabled' ? 'danger' : 'warning'} dot>
                            {accessQuery.isLoading ? '核实中' : mailboxAccessLabel(access)}
                          </Badge>}
                          {dom?.enabled === false && <Badge variant="warning" dot>域暂停</Badge>}
                          {!superAdmin && dom?.enabled && <Badge variant="neutral">域已启用</Badge>}
                          {!dom && <span className="font-mono text-zinc-500">{domName}</span>}
                        </div>
                      </td>
                      <td className="px-3.5 py-3 text-right font-mono tabular-nums">
                        <span className="font-medium text-zinc-800 dark:text-zinc-200">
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
                          className="w-24 text-left transition-opacity hover:opacity-80 cursor-pointer"
                        >
                          <QuotaBar
                            usedBytes={box.usedBytes ?? 0}
                            quotaBytes={box.quotaBytes ?? 0}
                            compact
                          />
                        </button>
                      </td>
                      <td className="px-3.5 py-3 text-zinc-500 tabular-nums dark:text-zinc-400">
                        {formatRelativeTime(box.lastReceivedAt)}
                      </td>
                      <td className="px-5 py-3 text-right">
                        <div className="inline-flex items-center justify-end gap-1">
                          <Button
                            variant="primary"
                            size="xs"
                            onClick={() => navigate(`/mail?mailbox=${encodeURIComponent(box.id)}`)}
                          >
                            <MailOpen className="h-3 w-3" />
                            收件箱
                          </Button>
                          <RowActionMenu actions={[
                            { label: '存储配额与备注', icon: Sliders, run: () => setSettingsTarget(box) },
                            { label: '管理别名', icon: AtSign, count: aliases.length, run: () => setAliasTarget(box) },
                            { label: '假期自动回复', icon: Palmtree, run: () => setVacationTarget(box) },
                            { label: '重置密码', icon: KeyRound, run: () => setPasswordTarget(box) },
                            { label: '客户端配置', icon: Server, run: () => setConfigTarget(box) },
                            ...accessActions,
                          ]} />
                          <Button size="xs" variant="ghost" className="text-red-600 hover:bg-red-50 dark:text-red-400"
                            disabled={!mailboxUid || selectionLocked} aria-label={`删除 ${box.address}`}
                            onClick={() => setDeleteTargets([box])}>
                            <Trash2 className="h-3 w-3" />删除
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
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-zinc-200/80 p-3 text-xs text-zinc-500 tabular-nums dark:border-white/[0.08]">
          <span>显示第 {total ? page * PAGE_SIZE + 1 : 0}–{Math.min(total, (page + 1) * PAGE_SIZE)} 项，共 {total} 个邮箱</span>
          <div className="flex items-center gap-2"><Button size="xs" variant="outline" disabled={!page} onClick={() => setPage(page - 1)}>上一页</Button>
            第 {page + 1} / {totalPages} 页<Button size="xs" variant="outline" disabled={page + 1 >= totalPages} onClick={() => setPage(page + 1)}>下一页</Button></div>
        </div>
      </Card>

      {superAdmin && policyOpen && globalQuota != null && <DefaultQuotaModal username={username} initial={globalQuota} onClose={() => setPolicyOpen(false)} />}
      {/* Drawers & Modals */}
      {batchOpen && <BatchCreateMailboxesModal
        key={username}
        username={username}
        domains={domains.filter(d => d.enabled !== false && d.allocationEnabled !== false && (!allowedDomains || allowedDomains.includes(d.name)))}
        domainsLoading={domainsQuery.isPending}
        domainsError={domainsQuery.isError}
        initialDomain={domainFilter || initialDomain}
        onClose={() => setBatchOpen(false)}
      />}
      <CreateMailboxModal
        key={`${createOpen}-${initialDomain}`}
        open={createOpen}
        onClose={closeCreate}
        username={username}
        domains={domains}
        domainsLoading={domainsQuery.isPending}
        globalQuota={globalQuota}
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

      {accessTarget && <ConfirmDialog
        open
        onClose={() => { if (!accessMutation.isPending) setAccessTarget(null) }}
        onConfirm={() => accessMutation.mutate(accessTarget)}
        loading={accessMutation.isPending}
        title={`${accessTarget.enabled ? '启用' : '停用'}邮箱 ${accessTarget.address}？`}
        description={accessTarget.enabled
          ? '恢复此邮箱的默认权限，原密码、别名和历史邮件保持不变。域名暂停等限制仍然生效。'
          : '保留账号、密码、别名和历史邮件，禁止新登录、发信和本地投递，并使邮箱登录的 MCMS 会话失效。未配置收件策略时，SMTP 仍可能先接受来信再永久退回。已有客户端连接和已提交的发信可能继续。'}
        confirmLabel={accessTarget.enabled ? '确认启用' : '确认停用'}
        danger={!accessTarget.enabled}
      />}

      {deleteTargets.length > 0 && <DeleteMailboxesModal
        username={username}
        targets={deleteTargets}
        onClose={() => setDeleteTargets([])}
        onChanged={() => setSelected(new Set())}
      />}
    </div>
  )
}
