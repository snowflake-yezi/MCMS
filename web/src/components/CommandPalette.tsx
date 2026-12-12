import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  Activity,
  CornerDownLeft,
  Filter,
  Globe,
  Inbox,
  LayoutDashboard,
  ScrollText,
  Search,
  Send,
  ShieldAlert,
  Users,
  Webhook,
} from 'lucide-react'
import { useMailboxes } from '../api/queries'
import type { Domain } from '../api/types'
import { cn } from '../lib/cn'

interface CommandPaletteProps {
  open: boolean
  onClose: () => void
  isAdmin: boolean
  domains: Domain[]
  username: string
}

interface CommandItem {
  id: string
  group: string
  title: string
  subtitle?: string
  to: string
  icon: typeof LayoutDashboard
  keywords: string
}

export function CommandPalette({ open, onClose, isAdmin, domains, username }: CommandPaletteProps) {
  const navigate = useNavigate()
  const [query, setQuery] = useState('')
  const [activeIndex, setActiveIndex] = useState(0)

  useEffect(() => {
    if (open) {
      setQuery('')
      setActiveIndex(0)
    }
  }, [open])

  const [debouncedQuery, setDebouncedQuery] = useState('')
  useEffect(() => {
    const timer = window.setTimeout(() => setDebouncedQuery(query.trim()), 250)
    return () => window.clearTimeout(timer)
  }, [query])
  const { data } = useMailboxes(username, open, { q: debouncedQuery, limit: 20 }, { refetchInterval: false })

  const allItems = useMemo<CommandItem[]>(() => {
    const pages: CommandItem[] = isAdmin
      ? [
          { id: 'nav-overview', group: '导航页面', title: '邮局运行总览', subtitle: 'KPI 指标、入站趋势与节点监控', to: '/overview', icon: LayoutDashboard, keywords: 'overview dashboard 总览 监控' },
          { id: 'nav-domains', group: '导航页面', title: '域名与 DNS 管理', subtitle: '托管域名、DKIM 轮换、Catch-all 与 DNS 巡检', to: '/domains', icon: Globe, keywords: 'domains dns dkim spf dmarc 域名' },
          { id: 'nav-mailboxes', group: '导航页面', title: '邮箱账号与配额', subtitle: '配额进度条、隐私别名、改密与假期自动回复', to: '/mailboxes', icon: Users, keywords: 'mailboxes quota alias vacation 邮箱 配额 别名 自动回复' },
          { id: 'nav-rules', group: '导航页面', title: '入站分拣与过滤规则', subtitle: '自动分类、隔离、归档与规则测试模拟器', to: '/rules', icon: Filter, keywords: 'rules sieve filter 规则 过滤 分拣' },
          { id: 'nav-quarantine', group: '导航页面', title: '垃圾邮件隔离区', subtitle: '审查拦截邮件、释放到收件箱或永久销毁', to: '/quarantine', icon: ShieldAlert, keywords: 'quarantine spam junk 隔离 垃圾' },
          { id: 'nav-relays', group: '导航页面', title: '发信中继路由 [Beta]', subtitle: '多通道 SMTP Relay 配置、按域名路由与握手测试', to: '/relays', icon: Send, keywords: 'relay smarthost smtp beta 发信 中继 路由' },
          { id: 'nav-diagnostics', group: '导航页面', title: '邮局体检与诊断中心', subtitle: 'DNSBL 6大黑名单扫描、TLS 证书与端口矩阵', to: '/diagnostics', icon: Activity, keywords: 'diagnostics dnsbl rbl tls cert port 体检 诊断 黑名单 证书' },
          { id: 'nav-logs', group: '导航页面', title: '审计与投递日志', subtitle: '后台/Open API 操作审计与入站投递流水', to: '/logs', icon: ScrollText, keywords: 'logs audit delivery 日志 审计 流水' },
          { id: 'nav-integrations', group: '导航页面', title: '开放平台与第三方集成', subtitle: 'Scoped API Key、HMAC Webhook 与开发文档', to: '/integrations', icon: Webhook, keywords: 'integrations api webhook 开放 集成 密钥' },
          { id: 'nav-mail', group: '导航页面', title: '聚合收件箱工作台', subtitle: '全站三栏阅读器与中英文正文秒搜', to: '/mail', icon: Inbox, keywords: 'mail inbox webmail 收件箱 邮件' },
        ]
      : [
          { id: 'nav-mail', group: '导航页面', title: '聚合收件箱工作台', subtitle: '阅读与全文搜索邮件', to: '/mail', icon: Inbox, keywords: 'mail inbox 收件箱' },
        ]

    pages.unshift({
      id: 'compose', group: '快捷操作', title: '撰写并发送新邮件',
      to: '/mail?compose=1', icon: Send, keywords: 'compose write send mail 写信 发邮件 发送',
    })

    const domItems: CommandItem[] = isAdmin
      ? domains.map((d) => ({
          id: `dom-${d.id}`,
          group: '托管域名',
          title: d.name,
          subtitle: `${d.mailboxCount ?? 0} 个邮箱 · DNS ${d.health === 'ok' ? '正常' : d.health === 'attention' ? '待处理' : '未检查'}`,
          to: `/domains?selected=${encodeURIComponent(d.id)}`,
          icon: Globe,
          keywords: `domain ${d.name}`,
        }))
      : []

    const mbItems: CommandItem[] = (data?.mailboxes ?? []).map((m) => ({
      id: `mb-${m.address}`,
      group: '邮箱账号',
      title: m.address,
      subtitle: m.description ? `${m.description} · ${m.messageCount ?? 0} 封邮件` : `${m.messageCount ?? 0} 封邮件`,
      to: `/mail?mailbox=${encodeURIComponent(m.address)}`,
      icon: Inbox,
      keywords: `mailbox ${m.address} ${m.description ?? ''} ${(m.aliases ?? []).map(a => a.address).join(' ')}`,
    }))

    return [...pages, ...domItems, ...mbItems]
  }, [domains, isAdmin, data])

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return allItems.slice(0, 12)
    const matched = allItems.filter(
      (item) =>
        item.title.toLowerCase().includes(q) ||
        (item.subtitle?.toLowerCase().includes(q) ?? false) ||
        item.keywords.toLowerCase().includes(q),
    )
    return [
      ...matched,
      {
        id: 'search-mail-action',
        group: '全文搜信',
        title: `在全部邮箱中搜索 “${query.trim()}”`,
        subtitle: '跳转聚合收件箱检索主题、发件人与正文',
        to: `/mail?q=${encodeURIComponent(query.trim())}`,
        icon: Search,
        keywords: q,
      },
    ].slice(0, 12)
  }, [allItems, query])

  useEffect(() => {
    setActiveIndex(0)
  }, [query])

  useEffect(() => {
    if (!open) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.defaultPrevented || document.querySelector('[aria-modal="true"]:not([data-command-palette]), dialog[open]')) return
      if (e.key === 'Escape') {
        e.preventDefault()
        onClose()
      } else if (e.key === 'ArrowDown') {
        e.preventDefault()
        setActiveIndex((i) => (filtered.length > 0 ? (i + 1) % filtered.length : 0))
      } else if (e.key === 'ArrowUp') {
        e.preventDefault()
        setActiveIndex((i) => (filtered.length > 0 ? (i - 1 + filtered.length) % filtered.length : 0))
      } else if (e.key === 'Enter' && filtered[activeIndex]) {
        e.preventDefault()
        navigate(filtered[activeIndex].to)
        onClose()
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [activeIndex, filtered, navigate, onClose, open])

  if (!open) return null

  return (
    <div className="fixed inset-0 z-50 flex items-start justify-center p-4 pt-[12vh]" role="dialog" data-command-palette aria-modal="true" aria-label="快捷命令面板">
      <div className="fixed inset-0 bg-zinc-950/60 backdrop-blur-xs" onClick={onClose} aria-hidden="true" />
      <div className="animate-mcms-scale-in relative z-10 w-full max-w-xl overflow-hidden rounded-2xl border border-zinc-200/90 bg-white/95 shadow-[0_28px_80px_-16px_rgba(0,0,0,0.28)] backdrop-blur-2xl dark:border-white/[0.11] dark:bg-[#101219]/95 dark:shadow-[0_32px_90px_-16px_rgba(0,0,0,0.85),inset_0_1px_0_rgba(255,255,255,0.06)]">
        <div className="flex items-center gap-3 border-b border-zinc-100 px-4 py-3.5 dark:border-white/[0.07]">
          <Search className="h-4 w-4 shrink-0 text-indigo-500" />
          <input
            type="text"
            autoFocus
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="输入模块名、域名、邮箱地址，或直接搜索邮件内容…"
            className="w-full bg-transparent text-sm text-zinc-950 placeholder:text-zinc-400 focus:outline-none dark:text-zinc-100 dark:placeholder:text-zinc-500"
          />
          <kbd className="rounded-md border border-zinc-200 bg-zinc-100 px-1.5 py-0.5 font-mono text-[10px] text-zinc-500 dark:border-white/[0.1] dark:bg-white/[0.06] dark:text-zinc-400">
            ESC
          </kbd>
        </div>

        <div className="max-h-[55vh] overflow-y-auto p-2">
          {filtered.map((item, idx) => {
            const Icon = item.icon
            const active = idx === activeIndex
            return (
              <button
                key={item.id}
                type="button"
                onMouseEnter={() => setActiveIndex(idx)}
                onClick={() => {
                  navigate(item.to)
                  onClose()
                }}
                className={cn(
                  'flex w-full items-center gap-3 rounded-xl px-3 py-2.5 text-left transition-colors cursor-pointer',
                  active
                    ? 'bg-indigo-600 text-white shadow-[0_2px_10px_rgba(79,70,229,0.28)] dark:bg-indigo-500'
                    : 'text-zinc-700 hover:bg-zinc-100/80 dark:text-zinc-200 dark:hover:bg-white/[0.05]',
                )}
              >
                <span
                  className={cn(
                    'flex h-7 w-7 shrink-0 items-center justify-center rounded-lg',
                    active
                      ? 'bg-white/20 text-white'
                      : 'bg-zinc-100 text-zinc-500 dark:bg-white/[0.06] dark:text-zinc-400',
                  )}
                >
                  <Icon className="h-3.5 w-3.5" />
                </span>
                <div className="min-w-0 flex-1">
                  <p className="truncate text-xs font-semibold">{item.title}</p>
                  {item.subtitle && (
                    <p
                      className={cn(
                        'truncate text-[11px]',
                        active ? 'text-indigo-100' : 'text-zinc-500 dark:text-zinc-400',
                      )}
                    >
                      {item.subtitle}
                    </p>
                  )}
                </div>
                <span
                  className={cn(
                    'shrink-0 text-[10px] font-medium',
                    active ? 'text-indigo-100' : 'text-zinc-400 dark:text-zinc-500',
                  )}
                >
                  {item.group}
                </span>
                {active && <CornerDownLeft className="h-3.5 w-3.5 shrink-0 opacity-85" />}
              </button>
            )
          })}
        </div>

        <div className="flex items-center justify-between border-t border-zinc-100 bg-zinc-50/75 px-4 py-2 text-[11px] text-zinc-500 dark:border-white/[0.06] dark:bg-white/[0.02] dark:text-zinc-500">
          <span>↑↓ 切换 · Enter 确认跳转</span>
          <span className="font-mono text-[10.5px]">MCMS v4 Command</span>
        </div>
      </div>
    </div>
  )
}
