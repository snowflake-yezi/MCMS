import { useState, type FormEvent } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Archive,
  CheckCircle2,
  Edit3,
  Eye,
  Filter,
  FlaskConical,
  Pause,
  Play,
  Plus,
  RefreshCw,
  ShieldAlert,
  Star,
  Trash2,
} from 'lucide-react'
import { api } from '../api/client'
import { useDomains, useMailRules, useMailboxes } from '../api/queries'
import type { MailRule } from '../api/types'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '../components/ui/Card'
import { Drawer } from '../components/ui/Drawer'
import { EmptyState, Skeleton } from '../components/ui/EmptyState'
import { ConfirmDialog } from '../components/ui/Modal'
import { useToast } from '../components/ui/Toast'
import { cn } from '../lib/cn'
import { formatRelativeTime } from '../lib/format'

const ACTION_META: Record<
  string,
  { label: string; tone: 'danger' | 'warning' | 'info' | 'success' | 'neutral'; icon: typeof Star }
> = {
  move_junk: { label: '移入垃圾隔离区', tone: 'danger', icon: ShieldAlert },
  move_archive: { label: '自动归档', tone: 'info', icon: Archive },
  move_trash: { label: '移入回收站', tone: 'warning', icon: Trash2 },
  mark_read: { label: '自动标记已读', tone: 'neutral', icon: Eye },
  star: { label: '自动加星标', tone: 'success', icon: Star },
}

function RuleEditorDrawer({
  open,
  editing,
  username,
  domains,
  mailboxes,
  onClose,
}: {
  open: boolean
  editing: MailRule | null
  username: string
  domains: string[]
  mailboxes: string[]
  onClose: () => void
}) {
  const client = useQueryClient()
  const toast = useToast()
  const [name, setName] = useState(editing?.name ?? '')
  const [priority, setPriority] = useState(String(editing?.priority ?? 100))
  const [enabled, setEnabled] = useState(editing?.enabled ?? true)
  const [domainFilter, setDomainFilter] = useState(editing?.domainFilter ?? '')
  const [mailboxFilter, setMailboxFilter] = useState(editing?.mailboxFilter ?? '')
  const [fromPattern, setFromPattern] = useState(editing?.fromPattern ?? '')
  const [subjectPattern, setSubjectPattern] = useState(editing?.subjectPattern ?? '')
  const [attMode, setAttMode] = useState<'any' | 'yes' | 'no'>(
    editing?.hasAttachments === true ? 'yes' : editing?.hasAttachments === false ? 'no' : 'any',
  )
  const [action, setAction] = useState(editing?.action ?? 'move_junk')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError('')
    try {
      const payload = {
        name: name.trim(),
        priority: Number(priority) || 100,
        enabled,
        domainFilter: domainFilter.trim(),
        mailboxFilter: mailboxFilter.trim(),
        fromPattern: fromPattern.trim(),
        subjectPattern: subjectPattern.trim(),
        hasAttachments: attMode === 'any' ? null : attMode === 'yes',
        action,
      }
      if (editing) {
        await api(`/api/v1/admin/rules/${encodeURIComponent(editing.id)}`, 'PUT', payload)
        toast.success('分拣规则已更新', payload.name)
      } else {
        await api('/api/v1/admin/rules', 'POST', payload)
        toast.success('分拣规则已创建', payload.name)
      }
      await Promise.all([
        client.invalidateQueries({ queryKey: ['ops', username, 'rules'] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
      onClose()
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存规则失败')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Drawer
      open={open}
      onClose={onClose}
      title={editing ? '编辑入站分拣规则' : '新建入站分拣规则'}
      description="新邮件入站同步后按优先级自动匹配，通过 JMAP 执行隔离、归档、标已读或加星标。"
      footer={
        <>
          <Button variant="outline" size="sm" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button type="submit" form="rule-editor-form" size="sm" loading={busy}>
            {editing ? '保存修改' : '创建规则'}
          </Button>
        </>
      }
    >
      <form id="rule-editor-form" onSubmit={handleSubmit} className="space-y-4">
        <div className="grid grid-cols-3 gap-3">
          <div className="col-span-2">
            <label className="mb-1 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              规则名称
            </label>
            <input
              type="text"
              required
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="例如：广告推广自动隔离"
              className="h-9 w-full rounded-lg border border-slate-200 bg-white px-3 text-xs text-slate-900 placeholder:text-slate-400 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
            />
          </div>
          <div>
            <label className="mb-1 block text-xs font-semibold text-slate-700 dark:text-slate-300">
              优先级（越小越先）
            </label>
            <input
              type="number"
              min={1}
              max={9999}
              value={priority}
              onChange={(e) => setPriority(e.target.value)}
              className="h-9 w-full rounded-lg border border-slate-200 bg-white px-3 font-mono text-xs text-slate-900 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
            />
          </div>
        </div>

        <div className="rounded-xl border border-slate-200 bg-slate-50/70 p-3.5 space-y-3 dark:border-slate-800 dark:bg-slate-900/50">
          <p className="text-[11px] font-bold tracking-wide text-slate-500 uppercase dark:text-slate-400">
            匹配条件（满足全部已填项即命中）
          </p>

          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="mb-1 block text-[11px] font-medium text-slate-600 dark:text-slate-300">
                限定域名（可选）
              </label>
              <select
                value={domainFilter}
                onChange={(e) => setDomainFilter(e.target.value)}
                className="h-8.5 w-full rounded-lg border border-slate-200 bg-white px-2.5 font-mono text-xs text-slate-900 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
              >
                <option value="">全部托管域名</option>
                {domains.map((d) => (
                  <option key={d} value={d}>
                    {d}
                  </option>
                ))}
              </select>
            </div>
            <div>
              <label className="mb-1 block text-[11px] font-medium text-slate-600 dark:text-slate-300">
                限定收件邮箱（可选）
              </label>
              <select
                value={mailboxFilter}
                onChange={(e) => setMailboxFilter(e.target.value)}
                className="h-8.5 w-full rounded-lg border border-slate-200 bg-white px-2.5 font-mono text-xs text-slate-900 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
              >
                <option value="">全部邮箱</option>
                {mailboxes.map((m) => (
                  <option key={m} value={m}>
                    {m}
                  </option>
                ))}
              </select>
            </div>
          </div>

          <div>
            <label className="mb-1 block text-[11px] font-medium text-slate-600 dark:text-slate-300">
              发件人包含关键词（不区分大小写）
            </label>
            <input
              type="text"
              value={fromPattern}
              onChange={(e) => setFromPattern(e.target.value)}
              placeholder="例如：noreply@ / @promo.example.com"
              className="h-8.5 w-full rounded-lg border border-slate-200 bg-white px-3 font-mono text-xs text-slate-900 placeholder:font-sans placeholder:text-slate-400 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
            />
          </div>

          <div>
            <label className="mb-1 block text-[11px] font-medium text-slate-600 dark:text-slate-300">
              邮件主题包含关键词
            </label>
            <input
              type="text"
              value={subjectPattern}
              onChange={(e) => setSubjectPattern(e.target.value)}
              placeholder="例如：发票 / 验证码 / 退订"
              className="h-8.5 w-full rounded-lg border border-slate-200 bg-white px-3 text-xs text-slate-900 placeholder:text-slate-400 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
            />
          </div>

          <div>
            <label className="mb-1 block text-[11px] font-medium text-slate-600 dark:text-slate-300">
              附件条件
            </label>
            <div className="flex gap-2">
              {(
                [
                  ['any', '不限制'],
                  ['yes', '必须含附件'],
                  ['no', '不含附件'],
                ] as const
              ).map(([val, label]) => (
                <button
                  key={val}
                  type="button"
                  onClick={() => setAttMode(val)}
                  className={cn(
                    'flex-1 rounded-lg border px-2.5 py-1.5 text-xs font-medium transition-colors cursor-pointer',
                    attMode === val
                      ? 'border-blue-500 bg-blue-50 text-blue-700 dark:bg-blue-500/15 dark:text-blue-300'
                      : 'border-slate-200 bg-white text-slate-600 hover:bg-slate-50 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-300',
                  )}
                >
                  {label}
                </button>
              ))}
            </div>
          </div>
        </div>

        <div>
          <label className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300">
            命中后执行动作
          </label>
          <div className="grid grid-cols-1 gap-1.5">
            {Object.entries(ACTION_META).map(([key, meta]) => {
              const Icon = meta.icon
              const active = action === key
              return (
                <button
                  key={key}
                  type="button"
                  onClick={() => setAction(key)}
                  className={cn(
                    'flex items-center gap-2.5 rounded-lg border px-3 py-2 text-left text-xs font-medium transition-colors cursor-pointer',
                    active
                      ? 'border-blue-500 bg-blue-50/80 text-blue-700 dark:bg-blue-500/15 dark:text-blue-300'
                      : 'border-slate-200 bg-white text-slate-700 hover:bg-slate-50 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200 dark:hover:bg-slate-800',
                  )}
                >
                  <Icon className="h-3.5 w-3.5 shrink-0" />
                  <span>{meta.label}</span>
                  <span className="ml-auto font-mono text-[10px] opacity-60">{key}</span>
                </button>
              )
            })}
          </div>
        </div>

        <label className="flex items-center justify-between rounded-lg border border-slate-200 px-3.5 py-2.5 text-xs dark:border-slate-800 cursor-pointer">
          <span className="font-medium text-slate-700 dark:text-slate-200">立即启用此规则</span>
          <input
            type="checkbox"
            checked={enabled}
            onChange={(e) => setEnabled(e.target.checked)}
            className="h-4 w-4 rounded border-slate-300 text-blue-600"
          />
        </label>

        {error && (
          <p className="rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300">
            {error}
          </p>
        )}
      </form>
    </Drawer>
  )
}

export function RulesPage({ username }: { username: string }) {
  const client = useQueryClient()
  const toast = useToast()
  const rulesQuery = useMailRules(username, true)
  const domainsQuery = useDomains(username, true)
  const boxesQuery = useMailboxes(username, true)

  const [drawerOpen, setDrawerOpen] = useState(false)
  const [editing, setEditing] = useState<MailRule | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<MailRule | null>(null)

  // Simulator state
  const [simMailbox, setSimMailbox] = useState('')
  const [simFrom, setSimFrom] = useState('billing@example.com')
  const [simSubject, setSimSubject] = useState('Monthly Invoice #2026')
  const [simHasAtt, setSimHasAtt] = useState(false)
  const [simResult, setSimResult] = useState<{ matched: MailRule[]; count: number } | null>(null)

  const rules = rulesQuery.data?.rules ?? []
  const domains = (domainsQuery.data?.domains ?? []).map((d) => d.name)
  const mailboxes = (boxesQuery.data?.mailboxes ?? []).map((b) => b.address)

  const toggleMutation = useMutation({
    mutationFn: (r: MailRule) =>
      api(`/api/v1/admin/rules/${encodeURIComponent(r.id)}`, 'PUT', {
        name: r.name,
        priority: r.priority,
        enabled: !r.enabled,
        domainFilter: r.domainFilter,
        mailboxFilter: r.mailboxFilter,
        fromPattern: r.fromPattern,
        subjectPattern: r.subjectPattern,
        hasAttachments: r.hasAttachments,
        action: r.action,
        actionValue: r.actionValue,
      }),
    onSuccess: async () => {
      await Promise.all([
        client.invalidateQueries({ queryKey: ['ops', username, 'rules'] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
    },
    onError: (err) => toast.error('切换状态失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: string) => api(`/api/v1/admin/rules/${encodeURIComponent(id)}`, 'DELETE'),
    onSuccess: async () => {
      setDeleteTarget(null)
      toast.success('分拣规则已删除')
      await Promise.all([
        client.invalidateQueries({ queryKey: ['ops', username, 'rules'] }),
        client.invalidateQueries({ queryKey: ['overview', username] }),
      ])
    },
    onError: (err) => toast.error('删除失败', err instanceof Error ? err.message : '请稍后重试'),
  })

  const simMutation = useMutation({
    mutationFn: () =>
      api<{ matched: MailRule[]; count: number }>('/api/v1/admin/rules/test', 'POST', {
        mailbox: simMailbox || mailboxes[0] || 'inbox@example.com',
        from: simFrom,
        subject: simSubject,
        hasAttachments: simHasAtt,
      }),
    onSuccess: (res) => setSimResult(res),
    onError: (err) => toast.error('模拟测试失败', err instanceof Error ? err.message : '请重试'),
  })

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <div className="flex items-center gap-2.5">
            <h1 className="text-xl font-bold tracking-tight text-slate-900 dark:text-slate-100">
              入站分拣与过滤规则
            </h1>
            <Badge variant="info" className="tabular-nums">
              {rules.filter((r) => r.enabled).length} / {rules.length} 启用
            </Badge>
          </div>
          <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
            参考 Mailcow / Poste.io 服务端过滤机制：按发件人、主题、域名、附件条件自动将入站邮件分拣至隔离区、归档、加星标或标为已读。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            variant="outline"
            size="sm"
            loading={rulesQuery.isFetching}
            onClick={() => void rulesQuery.refetch()}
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
            新建分拣规则
          </Button>
        </div>
      </div>

      <div className="grid gap-5 lg:grid-cols-12">
        {/* Rules Table */}
        <Card className="overflow-hidden lg:col-span-8">
          <CardHeader>
            <div>
              <CardTitle>规则执行链（按优先级升序执行）</CardTitle>
              <CardDescription>新邮件到达后实时触发并记录命中统计与操作审计</CardDescription>
            </div>
          </CardHeader>
          {rulesQuery.isPending ? (
            <div className="space-y-2.5 p-5">
              {[0, 1, 2].map((i) => (
                <Skeleton key={i} className="h-12 w-full" />
              ))}
            </div>
          ) : rules.length === 0 ? (
            <EmptyState
              icon={<Filter className="h-5 w-5" />}
              title="尚未配置入站分拣规则"
              description="例如：将含“退订/推广”的来信自动转入隔离区，或为“发票/告警”邮件自动加星标。"
              action={
                <Button
                  size="sm"
                  onClick={() => {
                    setEditing(null)
                    setDrawerOpen(true)
                  }}
                >
                  <Plus className="h-3.5 w-3.5" />
                  创建第一条规则
                </Button>
              }
            />
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full min-w-[680px] text-left text-xs">
                <thead className="border-b border-slate-200/80 bg-slate-50/50 text-[11px] font-semibold text-slate-500 uppercase dark:border-slate-800 dark:bg-slate-900/40 dark:text-slate-400">
                  <tr>
                    <th className="px-4 py-2.5">优先级 / 规则名</th>
                    <th className="px-3 py-2.5">匹配条件</th>
                    <th className="px-3 py-2.5">执行动作</th>
                    <th className="px-3 py-2.5 text-right">命中次数</th>
                    <th className="px-4 py-2.5 text-right">操作</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100 dark:divide-slate-800/80">
                  {rules.map((r) => {
                    const meta = ACTION_META[r.action] ?? {
                      label: r.action,
                      tone: 'neutral' as const,
                      icon: Filter,
                    }
                    const Icon = meta.icon
                    return (
                      <tr key={r.id} className="hover:bg-slate-50/70 dark:hover:bg-slate-800/40">
                        <td className="px-4 py-3">
                          <div className="flex items-center gap-2">
                            <span className="rounded bg-slate-100 px-1.5 py-0.5 font-mono text-[10px] font-bold text-slate-600 tabular-nums dark:bg-slate-800 dark:text-slate-300">
                              #{r.priority}
                            </span>
                            <span
                              className={cn(
                                'font-semibold',
                                r.enabled
                                  ? 'text-slate-900 dark:text-slate-100'
                                  : 'text-slate-400 line-through',
                              )}
                            >
                              {r.name}
                            </span>
                          </div>
                        </td>
                        <td className="px-3 py-3">
                          <div className="flex flex-wrap gap-1">
                            {r.domainFilter && (
                              <span className="rounded bg-slate-100 px-1.5 py-0.5 font-mono text-[10px] text-slate-600 dark:bg-slate-800 dark:text-slate-300">
                                域:{r.domainFilter}
                              </span>
                            )}
                            {r.mailboxFilter && (
                              <span className="rounded bg-slate-100 px-1.5 py-0.5 font-mono text-[10px] text-slate-600 dark:bg-slate-800 dark:text-slate-300">
                                箱:{r.mailboxFilter}
                              </span>
                            )}
                            {r.fromPattern && (
                              <span className="rounded bg-sky-50 px-1.5 py-0.5 font-mono text-[10px] text-sky-700 dark:bg-sky-500/15 dark:text-sky-300">
                                发件含:{r.fromPattern}
                              </span>
                            )}
                            {r.subjectPattern && (
                              <span className="rounded bg-indigo-50 px-1.5 py-0.5 text-[10px] text-indigo-700 dark:bg-indigo-500/15 dark:text-indigo-300">
                                主题含:{r.subjectPattern}
                              </span>
                            )}
                            {r.hasAttachments !== null && (
                              <span className="rounded bg-amber-50 px-1.5 py-0.5 text-[10px] text-amber-700 dark:bg-amber-500/15 dark:text-amber-300">
                                {r.hasAttachments ? '含附件' : '无附件'}
                              </span>
                            )}
                          </div>
                        </td>
                        <td className="px-3 py-3">
                          <Badge variant={meta.tone}>
                            <Icon className="h-3 w-3" />
                            {meta.label}
                          </Badge>
                        </td>
                        <td className="px-3 py-3 text-right font-mono tabular-nums">
                          <div className="font-semibold text-slate-800 dark:text-slate-200">
                            {r.matchCount}
                          </div>
                          {r.lastMatchedAt && (
                            <div className="text-[10px] text-slate-400">
                              {formatRelativeTime(r.lastMatchedAt)}
                            </div>
                          )}
                        </td>
                        <td className="px-4 py-3 text-right">
                          <div className="inline-flex items-center gap-1">
                            <Button
                              variant="ghost"
                              size="icon"
                              onClick={() => toggleMutation.mutate(r)}
                              title={r.enabled ? '暂停规则' : '启用规则'}
                            >
                              {r.enabled ? (
                                <Pause className="h-3.5 w-3.5 text-amber-500" />
                              ) : (
                                <Play className="h-3.5 w-3.5 text-emerald-500" />
                              )}
                            </Button>
                            <Button
                              variant="ghost"
                              size="icon"
                              onClick={() => {
                                setEditing(r)
                                setDrawerOpen(true)
                              }}
                              title="编辑规则"
                            >
                              <Edit3 className="h-3.5 w-3.5" />
                            </Button>
                            <Button
                              variant="ghost"
                              size="icon"
                              onClick={() => setDeleteTarget(r)}
                              title="删除规则"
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

        {/* Live Rule Simulator */}
        <Card className="lg:col-span-4">
          <CardHeader>
            <div>
              <CardTitle className="flex items-center gap-1.5">
                <FlaskConical className="h-4 w-4 text-sky-500" />
                规则匹配模拟器
              </CardTitle>
              <CardDescription>输入模拟邮件样本，即时测试会命中哪些生效规则</CardDescription>
            </div>
          </CardHeader>
          <CardContent className="space-y-3">
            <div>
              <label className="mb-1 block text-[11px] font-semibold text-slate-600 dark:text-slate-300">
                目标收件邮箱
              </label>
              <input
                type="text"
                value={simMailbox}
                onChange={(e) => setSimMailbox(e.target.value)}
                placeholder={mailboxes[0] || 'inbox@example.org'}
                className="h-8.5 w-full rounded-lg border border-slate-200 bg-white px-2.5 font-mono text-xs text-slate-900 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
              />
            </div>
            <div>
              <label className="mb-1 block text-[11px] font-semibold text-slate-600 dark:text-slate-300">
                模拟发件人 (From)
              </label>
              <input
                type="text"
                value={simFrom}
                onChange={(e) => setSimFrom(e.target.value)}
                className="h-8.5 w-full rounded-lg border border-slate-200 bg-white px-2.5 font-mono text-xs text-slate-900 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
              />
            </div>
            <div>
              <label className="mb-1 block text-[11px] font-semibold text-slate-600 dark:text-slate-300">
                模拟邮件主题 (Subject)
              </label>
              <input
                type="text"
                value={simSubject}
                onChange={(e) => setSimSubject(e.target.value)}
                className="h-8.5 w-full rounded-lg border border-slate-200 bg-white px-2.5 text-xs text-slate-900 focus:border-blue-500 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
              />
            </div>
            <label className="flex items-center gap-2 text-xs text-slate-600 dark:text-slate-300 cursor-pointer">
              <input
                type="checkbox"
                checked={simHasAtt}
                onChange={(e) => setSimHasAtt(e.target.checked)}
                className="h-3.5 w-3.5 rounded border-slate-300 text-blue-600"
              />
              样本邮件包含附件
            </label>
            <Button
              size="sm"
              className="w-full"
              loading={simMutation.isPending}
              onClick={() => simMutation.mutate()}
            >
              <FlaskConical className="h-3.5 w-3.5" />
              运行模拟检测
            </Button>

            {simResult && (
              <div className="rounded-lg border border-slate-200 bg-slate-50/80 p-3 text-xs dark:border-slate-800 dark:bg-slate-900/60">
                <div className="flex items-center justify-between font-semibold">
                  <span className="text-slate-700 dark:text-slate-200">测试结果</span>
                  <Badge variant={simResult.count > 0 ? 'success' : 'neutral'}>
                    命中 {simResult.count} 条
                  </Badge>
                </div>
                {simResult.count === 0 ? (
                  <p className="mt-1.5 text-[11px] text-slate-500 dark:text-slate-400">
                    未命中任何启用规则，邮件将正常投递至收件箱。
                  </p>
                ) : (
                  <ul className="mt-2 space-y-1.5">
                    {simResult.matched.map((m) => (
                      <li
                        key={m.id}
                        className="flex items-center justify-between gap-2 rounded bg-white px-2.5 py-1.5 text-[11px] shadow-2xs dark:bg-slate-800"
                      >
                        <span className="flex items-center gap-1.5 font-medium text-slate-800 dark:text-slate-100">
                          <CheckCircle2 className="h-3 w-3 text-emerald-500" />
                          {m.name}
                        </span>
                        <span className="font-mono text-[10px] text-slate-400">
                          {ACTION_META[m.action]?.label ?? m.action}
                        </span>
                      </li>
                    ))}
                  </ul>
                )}
              </div>
            )}
          </CardContent>
        </Card>
      </div>

      <RuleEditorDrawer
        key={editing ? `edit-${editing.id}` : `new-${drawerOpen}`}
        open={drawerOpen}
        editing={editing}
        username={username}
        domains={domains}
        mailboxes={mailboxes}
        onClose={() => setDrawerOpen(false)}
      />

      <ConfirmDialog
        open={!!deleteTarget}
        onClose={() => setDeleteTarget(null)}
        onConfirm={() => deleteTarget && deleteMutation.mutate(deleteTarget.id)}
        loading={deleteMutation.isPending}
        danger
        title={`删除规则「${deleteTarget?.name}」？`}
        description="删除后新到达的邮件将不再匹配此规则，已分拣的历史邮件不受影响。"
        confirmLabel="确认删除"
      />
    </div>
  )
}
