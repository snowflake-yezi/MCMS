import { sessionScope } from '../api/queries'
import { useEffect, useState, type ReactNode } from 'react'
import { Link, NavLink, useLocation } from 'react-router-dom'
import {
  Activity,
  Command,
  Filter,
  Globe,
  Inbox,
  LayoutDashboard,
  LogOut,
  Mail,
  Menu,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Plus,
  ScrollText,
  Search,
  Send,
  ShieldAlert,
  Sun,
  Users,
  Webhook,
  X,
} from 'lucide-react'
import { useDomains, useMailboxSummary, useOverview } from '../api/queries'
import type { User } from '../api/types'
import { Badge } from '../components/ui/Badge'
import { AccountSecurity } from '../components/AccountSecurity'
import { CommandPalette } from '../components/CommandPalette'
import { ServiceHealthPill } from '../components/ServiceHealthPill'
import { cn } from '../lib/cn'
import { avatarInitial } from '../lib/format'
import { useTheme } from '../lib/theme'

interface ConsoleLayoutProps {
  user: User
  onLogout: () => void
  fullBleed?: boolean
  children: ReactNode
}

const routeTitles: Record<string, { title: string; group: string }> = {
  '/users': { title: '用户与权限', group: '邮局配置' },
  '/overview': { title: '控制总览', group: '运行监控' },
  '/domains': { title: '域名与 DNS', group: '邮局配置' },
  '/mailboxes': { title: '邮箱与配额', group: '邮局配置' },
  '/rules': { title: '分拣规则', group: '邮局配置' },
  '/quarantine': { title: '垃圾隔离区', group: '邮局配置' },
  '/relays': { title: '发信中继', group: '投递与运维' },
  '/diagnostics': { title: '邮局体检', group: '投递与运维' },
  '/logs': { title: '审计与日志', group: '投递与运维' },
  '/integrations': { title: '开放平台与集成', group: '开放与收件' },
  '/mail': { title: '聚合收件箱', group: '开放与收件' },
}

interface NavItem {
  to: string
  label: string
  icon: typeof LayoutDashboard
  badge?: string | number | null
  badgeTone?: 'neutral' | 'indigo' | 'amber' | 'rose' | 'violet'
}

export function ConsoleLayout({ user, onLogout, fullBleed = false, children }: ConsoleLayoutProps) {
  const location = useLocation()
  const { resolved, toggle } = useTheme()
  const [collapsed, setCollapsed] = useState(false)
  const [mobileOpen, setMobileOpen] = useState(false)
  const [paletteOpen, setPaletteOpen] = useState(false)

  const managesDomains = user.admin || !!user.domainAdmin
  const boxesQuery = useMailboxSummary(sessionScope(user))
  const domainsQuery = useDomains(sessionScope(user), managesDomains)
  const overviewQuery = useOverview(sessionScope(user), managesDomains)

  const totalUnread = boxesQuery.data?.summary?.unread ?? 0
  const totalJunk = boxesQuery.data?.summary?.junk ?? 0
  const totalBoxes = boxesQuery.data?.totalAll ?? boxesQuery.data?.mailboxes.length ?? 0
  const domains = domainsQuery.data?.domains ?? []
  const attentionDomains = domains.filter((d) => d.health === 'attention' || !d.enabled).length
  const rulesEnabled = overviewQuery.data?.ops?.rulesEnabled ?? 0
  const mxHost = boxesQuery.data?.mxHost || overviewQuery.data?.mxHost || ''

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (!e.defaultPrevented && (e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        if (document.querySelector('[aria-modal="true"]:not([data-command-palette]), dialog[open]')) return
        setPaletteOpen((v) => !v)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [])

  const currentRoute =
    Object.entries(routeTitles).find(([prefix]) => location.pathname.startsWith(prefix))?.[1] ?? {
      title: '工作台',
      group: 'MCMS',
    }

  const navGroups: { heading: string; items: NavItem[] }[] = managesDomains
    ? [
        {
          heading: '运行监控',
          items: [{ to: '/overview', label: '控制总览', icon: LayoutDashboard }],
        },
        {
          heading: '邮局配置',
          items: [
            {
              to: '/domains',
              label: '域名与 DNS',
              icon: Globe,
              badge: domains.length > 0 ? domains.length : null,
              badgeTone: attentionDomains > 0 ? 'amber' : 'neutral',
            },
            {
              to: '/mailboxes',
              label: '邮箱与配额',
              icon: Users,
              badge: totalBoxes > 0 ? totalBoxes : null,
              badgeTone: 'neutral',
            },
            {
              to: '/rules',
              label: '分拣规则',
              icon: Filter,
              badge: rulesEnabled > 0 ? rulesEnabled : null,
              badgeTone: 'indigo',
            },
            {
              to: '/quarantine',
              label: '垃圾隔离区',
              icon: ShieldAlert,
              badge: totalJunk > 0 ? totalJunk : null,
              badgeTone: totalJunk > 0 ? 'rose' : 'neutral',
            },
          ],
        },
        {
          heading: '投递与运维',
          items: [
            {
              to: '/relays',
              label: '发信中继',
              icon: Send,
              badge: 'Beta',
              badgeTone: 'violet',
            },
            { to: '/diagnostics', label: '邮局体检', icon: Activity },
            { to: '/logs', label: user.domainAdmin ? '投递流水' : '审计与日志', icon: ScrollText },
          ],
        },
        {
          heading: '开放与收件',
          items: [
            { to: '/users', label: '用户与权限', icon: Users },
            { to: '/integrations', label: 'API 密钥与集成', icon: Webhook },
            {
              to: '/mail',
              label: '聚合收件箱',
              icon: Inbox,
              badge: totalUnread > 0 ? totalUnread : null,
              badgeTone: 'indigo',
            },
          ],
        },
      ]
    : [
        {
          heading: '邮件工作台',
          items: [
            {
              to: '/mail',
              label: '聚合收件箱',
              icon: Inbox,
              badge: totalUnread > 0 ? totalUnread : null,
              badgeTone: 'indigo',
            },
          ],
        },
      ]

  const badgeToneClass: Record<NonNullable<NavItem['badgeTone']>, string> = {
    neutral:
      'bg-zinc-200/75 text-zinc-600 dark:bg-white/[0.07] dark:text-zinc-400',
    indigo:
      'bg-indigo-500/12 text-indigo-700 dark:bg-indigo-500/20 dark:text-indigo-300',
    amber:
      'bg-amber-500/15 text-amber-700 dark:bg-amber-500/20 dark:text-amber-300',
    rose:
      'bg-rose-500/15 text-rose-700 dark:bg-rose-500/20 dark:text-rose-300',
    violet:
      'bg-violet-500/12 text-violet-700 border border-violet-500/20 dark:bg-violet-500/18 dark:text-violet-300 dark:border-violet-400/25',
  }

  const sidebarContent = (isMobile: boolean) => {
    const mini = !isMobile && collapsed
    return (
      <div className="flex h-full flex-col bg-[#f5f6f9] text-zinc-600 select-none dark:bg-[#090a0e] dark:text-zinc-400">
        {/* Brand Left + Collapse/Expand Toggle Right */}
        <div
          className={cn(
            'flex h-14 items-center overflow-hidden border-b border-zinc-200/80 dark:border-white/[0.06]',
            isMobile ? 'justify-between px-3.5' : mini ? 'justify-center px-2' : 'justify-between pl-4 pr-3',
          )}
        >
          <Link
            to={managesDomains ? '/overview' : '/mail'}
            onClick={() => setMobileOpen(false)}
            aria-hidden={mini}
            tabIndex={mini ? -1 : undefined}
            className={cn(
              'flex min-w-0 items-center gap-2.5 overflow-hidden transition-all duration-200',
              mini ? 'pointer-events-none w-0 opacity-0' : 'flex-1 opacity-100',
            )}
          >
            <div className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg bg-gradient-to-br from-indigo-500 via-indigo-600 to-violet-600 text-white shadow-[0_2px_8px_rgba(79,70,229,0.32),inset_0_1px_0_rgba(255,255,255,0.28)]">
              <Mail className="h-3.5 w-3.5" />
            </div>
            <div className="min-w-0 leading-tight">
              <div className="flex items-center gap-1.5">
                <span className="text-[13.5px] font-bold tracking-tight text-zinc-950 dark:text-white">
                  MCMS
                </span>
                <span className="rounded border border-indigo-500/25 bg-indigo-500/10 px-1.5 py-0.5 font-mono text-[9.5px] font-semibold text-indigo-600 dark:text-indigo-300">
                  v4
                </span>
              </div>
              <p className="truncate text-[10px] font-medium text-zinc-500 dark:text-zinc-500">
                Mail Control Plane
              </p>
            </div>
          </Link>

          {isMobile ? (
            <button
              type="button"
              onClick={() => setMobileOpen(false)}
              className="rounded-lg p-1 text-zinc-400 hover:bg-zinc-200/70 hover:text-zinc-900 dark:hover:bg-white/[0.07] dark:hover:text-white cursor-pointer"
              aria-label="关闭导航"
            >
              <X className="h-4 w-4" />
            </button>
          ) : (
            <button
              type="button"
              onClick={() => setCollapsed((v) => !v)}
              title={mini ? '展开侧栏' : '收起侧栏'}
              aria-label={mini ? '展开侧栏' : '收起侧栏'}
              aria-expanded={!mini}
              className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-zinc-200/85 bg-white/85 text-zinc-500 shadow-[0_1px_2px_rgba(9,9,11,0.04)] transition-all duration-150 hover:border-indigo-400/60 hover:bg-white hover:text-indigo-600 active:scale-95 dark:border-white/[0.09] dark:bg-white/[0.04] dark:text-zinc-400 dark:shadow-none dark:hover:border-indigo-400/50 dark:hover:bg-indigo-500/15 dark:hover:text-indigo-300 cursor-pointer"
            >
              {mini ? (
                <PanelLeftOpen className="h-4 w-4" />
              ) : (
                <PanelLeftClose className="h-4 w-4" />
              )}
            </button>
          )}
        </div>

        {/* Refined Quick Create Action */}
        <div className={cn('px-3 pt-3.5', mini && 'px-2')}>
            <Link
              to={managesDomains ? '/mailboxes?create=1' : '/mail?compose=1'}
              onClick={() => setMobileOpen(false)}
              title={managesDomains ? '创建邮箱账号' : '写邮件'}
              className={cn(
                'group flex h-8.5 items-center rounded-lg border text-xs font-semibold transition-all duration-150 active:scale-[0.985]',
                'border-indigo-500/25 bg-white text-indigo-700 shadow-[0_1px_2px_rgba(79,70,229,0.08)] hover:border-indigo-500/45 hover:bg-indigo-50/70',
                'dark:border-indigo-400/25 dark:bg-indigo-500/[0.12] dark:text-indigo-200 dark:shadow-none dark:hover:border-indigo-400/45 dark:hover:bg-indigo-500/[0.2]',
                mini ? 'mx-auto w-9 justify-center px-0' : 'w-full justify-between px-2.5',
              )}
            >
              <span className="flex items-center gap-2">
                <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-md bg-indigo-600 text-white shadow-2xs transition-transform duration-150 group-hover:scale-105 dark:bg-indigo-500">
                  {managesDomains ? <Plus className="h-3.5 w-3.5" /> : <Send className="h-3.5 w-3.5" />}
                </span>
                {!mini && <span>{managesDomains ? '创建邮箱账号' : '写邮件'}</span>}
              </span>
              {!mini && (
                <span className="font-mono text-[10px] font-medium text-indigo-400 transition-transform duration-150 group-hover:translate-x-0.5 dark:text-indigo-300/70">
                  +
                </span>
              )}
            </Link>
        </div>

        {/* Navigation Groups */}
        <nav className="flex-1 space-y-5 overflow-y-auto px-2.5 py-4" aria-label="主导航">
          {navGroups.map((group) => (
            <div key={group.heading}>
              {!mini && (
                <p className="mb-1.5 px-2.5 text-[10.5px] font-semibold tracking-wider text-zinc-400 uppercase dark:text-zinc-500">
                  {group.heading}
                </p>
              )}
              <div className="space-y-0.5">
                {group.items.filter(item => !user.domainAdmin || ['/overview','/mail','/mailboxes','/domains','/quarantine','/logs'].includes(item.to)).map((item) => {
                  const Icon = item.icon
                  return (
                    <NavLink
                      key={item.to}
                      to={item.to}
                      onClick={() => setMobileOpen(false)}
                      title={mini ? item.label : undefined}
                      className={({ isActive }) =>
                        cn(
                          'group relative flex h-8.5 items-center rounded-lg text-[13px] font-medium transition-all duration-150',
                          mini ? 'justify-center px-0' : 'gap-2.5 px-2.5',
                          isActive
                            ? 'bg-white text-zinc-950 shadow-[0_1px_2px_rgba(9,9,11,0.06)] ring-1 ring-zinc-200/90 dark:bg-white/[0.075] dark:text-white dark:shadow-none dark:ring-1 dark:ring-white/[0.09]'
                            : 'text-zinc-600 hover:bg-zinc-200/55 hover:text-zinc-950 dark:text-zinc-400 dark:hover:bg-white/[0.045] dark:hover:text-zinc-100',
                        )
                      }
                    >
                      {({ isActive }) => (
                        <>
                          {isActive && !mini && (
                            <span
                              className="absolute left-1 top-2 bottom-2 w-[3px] rounded-full bg-gradient-to-b from-indigo-500 to-violet-500 dark:from-indigo-400 dark:to-violet-400"
                              aria-hidden="true"
                            />
                          )}
                          <Icon
                            className={cn(
                              'h-4 w-4 shrink-0 transition-colors',
                              isActive
                                ? 'text-indigo-600 dark:text-indigo-400'
                                : 'text-zinc-400 group-hover:text-zinc-700 dark:text-zinc-500 dark:group-hover:text-zinc-200',
                            )}
                          />
                          {!mini && <span className="flex-1 truncate">{item.label}</span>}
                          {!mini && item.badge !== null && item.badge !== undefined && (
                            <span
                              className={cn(
                                'rounded-full px-1.5 py-0.5 font-mono text-[10px] font-semibold leading-none tabular-nums',
                                badgeToneClass[item.badgeTone ?? 'neutral'],
                              )}
                            >
                              {item.badge}
                            </span>
                          )}
                        </>
                      )}
                    </NavLink>
                  )
                })}
              </div>
            </div>
          ))}
        </nav>

        {user.authSource === 'db_user' && <AccountSecurity />}
        {/* User Account Footer */}
        <div
          className={cn(
            'border-t border-zinc-200/80 bg-zinc-100/60 p-3 dark:border-white/[0.06] dark:bg-white/[0.015]',
            mini ? 'flex flex-col items-center gap-2' : 'flex items-center justify-between gap-2',
          )}
        >
          <div className={cn('flex min-w-0 items-center gap-2.5', mini && 'justify-center')}>
            <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-gradient-to-br from-indigo-500/15 to-violet-500/20 text-xs font-bold text-indigo-700 ring-1 ring-indigo-500/25 dark:from-indigo-500/25 dark:to-violet-500/25 dark:text-indigo-200 dark:ring-indigo-400/30">
              {avatarInitial(user.name)}
            </div>
            {!mini && (
              <div className="min-w-0">
                <p className="truncate text-xs font-semibold text-zinc-900 dark:text-zinc-100">
                  {user.name}
                </p>
                <Badge className="text-[10px]" variant={managesDomains ? 'info' : 'neutral'}>
                  {user.admin ? '超级管理员' : user.domainAdmin ? '域管理员' : '成员'}
                </Badge>
              </div>
            )}
          </div>
          <button
            type="button"
            onClick={onLogout}
            title="退出登录"
            aria-label="退出登录"
            className="rounded-lg p-1.5 text-zinc-400 transition-colors hover:bg-rose-500/10 hover:text-rose-600 dark:text-zinc-500 dark:hover:bg-rose-500/15 dark:hover:text-rose-400 cursor-pointer"
          >
            <LogOut className="h-4 w-4" />
          </button>
        </div>
      </div>
    )
  }

  return (
    <div className="flex h-screen w-full overflow-hidden bg-[#fafafa] dark:bg-[#06070a]">
      {/* Desktop Sidebar */}
      <aside
        className={cn(
          'hidden shrink-0 border-r border-zinc-200/80 transition-[width] duration-200 ease-out dark:border-white/[0.07] lg:block',
          collapsed ? 'w-16' : 'w-60',
        )}
      >
        {sidebarContent(false)}
      </aside>

      {/* Mobile Drawer Sidebar */}
      {mobileOpen && (
        <div className="fixed inset-0 z-50 flex lg:hidden">
          <div
            className="fixed inset-0 bg-zinc-950/60 backdrop-blur-xs"
            onClick={() => setMobileOpen(false)}
            aria-hidden="true"
          />
          <aside className="relative z-10 h-full w-64 shadow-2xl">{sidebarContent(true)}</aside>
        </div>
      )}

      {/* Main Column */}
      <div className="relative flex min-w-0 flex-1 flex-col overflow-hidden">
        {/* Whisper-soft top ambient depth wash */}
        <div
          className="pointer-events-none absolute top-0 left-1/2 -z-0 h-56 w-[760px] -translate-x-1/2 rounded-full bg-indigo-500/[0.045] blur-3xl dark:bg-indigo-500/[0.07]"
          aria-hidden="true"
        />

        {/* Top Control Status Bar */}
        <header className="relative z-20 flex h-14 shrink-0 items-center justify-between gap-3 border-b border-zinc-200/80 bg-white/80 px-4 backdrop-blur-xl sm:px-5 dark:border-white/[0.07] dark:bg-[#090a0e]/80">
          <div className="flex min-w-0 items-center gap-3">
            <button
              type="button"
              onClick={() => setMobileOpen(true)}
              className="rounded-lg p-1.5 text-zinc-500 hover:bg-zinc-100 hover:text-zinc-950 dark:text-zinc-400 dark:hover:bg-white/[0.07] dark:hover:text-white lg:hidden cursor-pointer"
              aria-label="打开导航菜单"
            >
              <Menu className="h-5 w-5" />
            </button>
            <div className="flex items-center gap-2 text-xs">
              <span className="hidden rounded-md bg-zinc-100 px-2 py-0.5 text-[11px] font-medium text-zinc-500 dark:bg-white/[0.06] dark:text-zinc-400 sm:inline">
                {currentRoute.group}
              </span>
              <span className="hidden text-zinc-300 dark:text-zinc-700 sm:inline">/</span>
              <span className="font-semibold tracking-tight text-zinc-950 dark:text-zinc-100">
                {currentRoute.title}
              </span>
            </div>
            {mxHost && (
              <span className="hidden items-center gap-1.5 rounded-full border border-zinc-200/85 bg-zinc-50/90 px-2.5 py-0.5 font-mono text-[11px] text-zinc-600 dark:border-white/[0.08] dark:bg-white/[0.03] dark:text-zinc-400 xl:inline-flex">
                <span className="h-1.5 w-1.5 rounded-full bg-emerald-500 shadow-[0_0_6px_rgba(16,185,129,0.65)]" />
                {mxHost}
              </span>
            )}
          </div>

          <div className="flex items-center gap-2">
            {/* Command Palette Trigger */}
            <button
              type="button"
              onClick={() => setPaletteOpen(true)}
              className="hidden h-8 min-w-[216px] items-center justify-between gap-3 rounded-lg border border-zinc-200/90 bg-zinc-50/80 px-2.5 text-xs text-zinc-500 transition-all hover:border-zinc-300 hover:bg-white hover:text-zinc-900 dark:border-white/[0.09] dark:bg-white/[0.03] dark:text-zinc-400 dark:hover:border-white/[0.16] dark:hover:bg-white/[0.06] dark:hover:text-zinc-100 md:inline-flex cursor-pointer"
            >
              <span className="flex items-center gap-2">
                <Search className="h-3.5 w-3.5 opacity-75" />
                <span>快速跳转 / 全文搜信…</span>
              </span>
              <kbd className="inline-flex items-center gap-0.5 rounded border border-zinc-200/90 bg-white px-1.5 py-0.5 font-mono text-[10px] text-zinc-400 shadow-[0_1px_0_rgba(0,0,0,0.03)] dark:border-white/[0.1] dark:bg-white/[0.05] dark:text-zinc-400">
                <Command className="h-2.5 w-2.5" />K
              </kbd>
            </button>

            {user.admin && totalJunk > 0 && (
              <Link
                to="/quarantine"
                className="inline-flex h-8 items-center gap-1.5 rounded-lg border border-rose-500/25 bg-rose-500/10 px-2.5 text-xs font-semibold text-rose-700 transition-colors hover:bg-rose-500/15 dark:text-rose-300"
              >
                <ShieldAlert className="h-3.5 w-3.5" />
                <span>隔离 {totalJunk}</span>
              </Link>
            )}

            <ServiceHealthPill />

            <button
              type="button"
              onClick={toggle}
              title={resolved === 'dark' ? '切换浅色外观' : '切换深色外观'}
              aria-label="切换主题"
              className="inline-flex h-8 w-8 items-center justify-center rounded-lg border border-zinc-200/90 bg-white text-zinc-600 transition-all hover:border-zinc-300 hover:bg-zinc-50 hover:text-zinc-950 dark:border-white/[0.09] dark:bg-white/[0.03] dark:text-zinc-300 dark:hover:border-white/[0.16] dark:hover:bg-white/[0.07] dark:hover:text-white cursor-pointer"
            >
              {resolved === 'dark' ? (
                <Sun className="h-3.5 w-3.5 text-amber-400" />
              ) : (
                <Moon className="h-3.5 w-3.5 text-indigo-500" />
              )}
            </button>
          </div>
        </header>

        {/* Page Body */}
        <main
          className={cn(
            'relative z-10 min-h-0 flex-1',
            fullBleed ? 'overflow-hidden' : 'overflow-y-auto px-4 py-5 sm:px-6 lg:px-8',
          )}
        >
          {fullBleed ? (
            children
          ) : (
            <div className="mx-auto w-full max-w-[1440px]">{children}</div>
          )}
        </main>
      </div>

      <CommandPalette
        open={paletteOpen}
        onClose={() => setPaletteOpen(false)}
        isAdmin={user.admin}
        domains={domains}
        username={sessionScope(user)}
      />
    </div>
  )
}
