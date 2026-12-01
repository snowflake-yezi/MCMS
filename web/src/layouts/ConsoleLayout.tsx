import { useEffect, useState, type ReactNode } from 'react'
import { Link, NavLink, useLocation } from 'react-router-dom'
import {
  Activity,
  ChevronLeft,
  ChevronRight,
  Command,
  Filter,
  Globe,
  Inbox,
  LayoutDashboard,
  LogOut,
  Mail,
  Menu,
  Moon,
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
import { useDomains, useMailboxes, useOverview } from '../api/queries'
import type { User } from '../api/types'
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
  badgeTone?: 'neutral' | 'blue' | 'amber' | 'rose' | 'violet'
}

export function ConsoleLayout({ user, onLogout, fullBleed = false, children }: ConsoleLayoutProps) {
  const location = useLocation()
  const { resolved, toggle } = useTheme()
  const [collapsed, setCollapsed] = useState(false)
  const [mobileOpen, setMobileOpen] = useState(false)
  const [paletteOpen, setPaletteOpen] = useState(false)

  const boxesQuery = useMailboxes(user.name, true)
  const domainsQuery = useDomains(user.name, user.admin)
  const overviewQuery = useOverview(user.name, user.admin)

  const totalUnread = boxesQuery.data?.summary?.unread ?? 0
  const totalJunk = boxesQuery.data?.summary?.junk ?? 0
  const mailboxes = boxesQuery.data?.mailboxes ?? []
  const totalBoxes = mailboxes.length
  const domains = domainsQuery.data?.domains ?? []
  const attentionDomains = domains.filter((d) => d.health === 'attention' || !d.enabled).length
  const rulesEnabled = overviewQuery.data?.ops?.rulesEnabled ?? 0
  const mxHost = boxesQuery.data?.mxHost || overviewQuery.data?.mxHost || ''

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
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

  const navGroups: { heading: string; items: NavItem[] }[] = user.admin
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
              badgeTone: 'blue',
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
            { to: '/logs', label: '审计与日志', icon: ScrollText },
          ],
        },
        {
          heading: '开放与收件',
          items: [
            { to: '/integrations', label: '开放平台', icon: Webhook },
            {
              to: '/mail',
              label: '聚合收件箱',
              icon: Inbox,
              badge: totalUnread > 0 ? totalUnread : null,
              badgeTone: 'blue',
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
              badgeTone: 'blue',
            },
          ],
        },
      ]

  const badgeToneClass: Record<NonNullable<NavItem['badgeTone']>, string> = {
    neutral: 'bg-slate-800/90 text-slate-300',
    blue: 'bg-sky-500/20 text-sky-300',
    amber: 'bg-amber-500/20 text-amber-300',
    rose: 'bg-rose-500/25 text-rose-300',
    violet: 'bg-violet-500/25 text-violet-300 border border-violet-400/25',
  }

  const sidebarContent = (isMobile: boolean) => {
    const mini = !isMobile && collapsed
    return (
      <div className="flex h-full flex-col bg-[#0c1424] text-slate-300 select-none">
        {/* Brand */}
        <div
          className={cn(
            'flex h-14 items-center border-b border-slate-800/90 px-3.5',
            mini ? 'justify-center' : 'justify-between',
          )}
        >
          <Link
            to={user.admin ? '/overview' : '/mail'}
            onClick={() => setMobileOpen(false)}
            className="flex items-center gap-2.5 overflow-hidden"
          >
            <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-gradient-to-br from-sky-500 to-blue-600 text-white shadow-sm shadow-sky-500/25">
              <Mail className="h-4 w-4" />
            </div>
            {!mini && (
              <div className="min-w-0 leading-tight">
                <div className="flex items-center gap-1.5">
                  <span className="text-sm font-bold tracking-wide text-white">MCMS</span>
                  <span className="rounded bg-emerald-500/20 px-1.5 py-0.5 text-[10px] font-bold text-emerald-300">
                    v4
                  </span>
                </div>
                <p className="truncate text-[10px] font-medium tracking-wide text-slate-400">
                  Mail Control Plane
                </p>
              </div>
            )}
          </Link>
          {isMobile ? (
            <button
              type="button"
              onClick={() => setMobileOpen(false)}
              className="rounded-md p-1 text-slate-400 hover:bg-slate-800 hover:text-white cursor-pointer"
              aria-label="关闭导航"
            >
              <X className="h-4 w-4" />
            </button>
          ) : (
            !mini && (
              <button
                type="button"
                onClick={() => setCollapsed(true)}
                className="rounded-md p-1 text-slate-500 hover:bg-slate-800 hover:text-slate-200 cursor-pointer"
                title="收起侧栏"
                aria-label="收起侧栏"
              >
                <ChevronLeft className="h-4 w-4" />
              </button>
            )
          )}
        </div>

        {/* Quick Create Action */}
        {user.admin && (
          <div className={cn('px-3 pt-3', mini && 'px-2')}>
            <Link
              to="/mailboxes?create=1"
              onClick={() => setMobileOpen(false)}
              title="新建邮箱账号"
              className={cn(
                'flex h-8.5 items-center justify-center gap-2 rounded-lg bg-gradient-to-r from-blue-600 to-sky-600 text-xs font-semibold text-white shadow-sm shadow-blue-900/30 transition-all hover:from-blue-500 hover:to-sky-500',
                mini ? 'mx-auto w-9 px-0' : 'w-full px-3',
              )}
            >
              <Plus className="h-4 w-4 shrink-0" />
              {!mini && <span>创建邮箱账号</span>}
            </Link>
          </div>
        )}

        {/* Navigation Groups */}
        <nav className="flex-1 space-y-4 overflow-y-auto px-2.5 py-3.5" aria-label="主导航">
          {navGroups.map((group) => (
            <div key={group.heading}>
              {!mini && (
                <p className="mb-1.5 px-2.5 text-[10px] font-bold tracking-wider text-slate-500 uppercase">
                  {group.heading}
                </p>
              )}
              <div className="space-y-0.5">
                {group.items.map((item) => {
                  const Icon = item.icon
                  return (
                    <NavLink
                      key={item.to}
                      to={item.to}
                      onClick={() => setMobileOpen(false)}
                      title={mini ? item.label : undefined}
                      className={({ isActive }) =>
                        cn(
                          'group relative flex h-8.5 items-center rounded-lg text-[13px] font-medium transition-colors',
                          mini ? 'justify-center px-0' : 'gap-2.5 px-2.5',
                          isActive
                            ? 'bg-slate-800/95 text-white shadow-[inset_3px_0_0_#38bdf8]'
                            : 'text-slate-300/85 hover:bg-slate-800/55 hover:text-white',
                        )
                      }
                    >
                      <Icon className="h-4 w-4 shrink-0 opacity-85 group-hover:opacity-100" />
                      {!mini && <span className="flex-1 truncate">{item.label}</span>}
                      {!mini && item.badge !== null && item.badge !== undefined && (
                        <span
                          className={cn(
                            'rounded-full px-1.5 py-0.5 text-[10px] font-semibold leading-none tabular-nums',
                            badgeToneClass[item.badgeTone ?? 'neutral'],
                          )}
                        >
                          {item.badge}
                        </span>
                      )}
                    </NavLink>
                  )
                })}
              </div>
            </div>
          ))}
        </nav>

        {/* Expand button when collapsed */}
        {mini && (
          <div className="flex justify-center pb-2">
            <button
              type="button"
              onClick={() => setCollapsed(false)}
              className="rounded-md p-1.5 text-slate-400 hover:bg-slate-800 hover:text-white cursor-pointer"
              title="展开侧栏"
              aria-label="展开侧栏"
            >
              <ChevronRight className="h-4 w-4" />
            </button>
          </div>
        )}

        {/* User Footer */}
        <div
          className={cn(
            'border-t border-slate-800/90 bg-slate-950/35 p-3',
            mini ? 'flex flex-col items-center gap-2' : 'flex items-center justify-between gap-2',
          )}
        >
          <div className={cn('flex min-w-0 items-center gap-2.5', mini && 'justify-center')}>
            <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-slate-800 text-xs font-bold text-sky-300 ring-1 ring-slate-700">
              {avatarInitial(user.name)}
            </div>
            {!mini && (
              <div className="min-w-0">
                <p className="truncate text-xs font-semibold text-white">{user.name}</p>
                <p className="truncate text-[10px] text-slate-400">
                  {user.admin ? '邮局超级管理员' : '邮箱成员'}
                </p>
              </div>
            )}
          </div>
          <button
            type="button"
            onClick={onLogout}
            title="退出登录"
            aria-label="退出登录"
            className="rounded-md p-1.5 text-slate-400 transition-colors hover:bg-slate-800 hover:text-rose-300 cursor-pointer"
          >
            <LogOut className="h-4 w-4" />
          </button>
        </div>
      </div>
    )
  }

  return (
    <div className="flex h-screen w-full overflow-hidden bg-slate-100/90 dark:bg-[#080d17]">
      {/* Desktop Sidebar */}
      <aside
        className={cn(
          'hidden shrink-0 border-r border-slate-800/80 transition-[width] duration-200 lg:block',
          collapsed ? 'w-16' : 'w-60',
        )}
      >
        {sidebarContent(false)}
      </aside>

      {/* Mobile Drawer Sidebar */}
      {mobileOpen && (
        <div className="fixed inset-0 z-50 flex lg:hidden">
          <div
            className="fixed inset-0 bg-slate-950/60 backdrop-blur-[1px]"
            onClick={() => setMobileOpen(false)}
            aria-hidden="true"
          />
          <aside className="relative z-10 h-full w-64 shadow-2xl">{sidebarContent(true)}</aside>
        </div>
      )}

      {/* Main Column */}
      <div className="flex min-w-0 flex-1 flex-col overflow-hidden">
        {/* Top Control Status Bar */}
        <header className="flex h-14 shrink-0 items-center justify-between gap-3 border-b border-slate-200/90 bg-white px-4 shadow-[0_1px_2px_rgba(15,23,42,0.03)] dark:border-slate-800 dark:bg-[#0e1525]">
          <div className="flex min-w-0 items-center gap-3">
            <button
              type="button"
              onClick={() => setMobileOpen(true)}
              className="rounded-lg p-1.5 text-slate-500 hover:bg-slate-100 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white lg:hidden cursor-pointer"
              aria-label="打开导航菜单"
            >
              <Menu className="h-5 w-5" />
            </button>
            <div className="flex items-center gap-1.5 text-xs">
              <span className="hidden rounded bg-slate-100 px-1.5 py-0.5 text-[11px] font-medium text-slate-500 dark:bg-slate-800 dark:text-slate-400 sm:inline">
                {currentRoute.group}
              </span>
              <span className="hidden text-slate-300 dark:text-slate-700 sm:inline">/</span>
              <span className="font-semibold text-slate-900 dark:text-slate-100">
                {currentRoute.title}
              </span>
            </div>
            {mxHost && (
              <span className="hidden items-center gap-1.5 rounded-md border border-slate-200/90 bg-slate-50 px-2 py-0.5 font-mono text-[11px] text-slate-600 dark:border-slate-800 dark:bg-slate-900 dark:text-slate-400 xl:inline-flex">
                <span className="h-1.5 w-1.5 rounded-full bg-emerald-500" />
                {mxHost}
              </span>
            )}
          </div>

          <div className="flex items-center gap-2">
            {/* Command Palette Trigger */}
            <button
              type="button"
              onClick={() => setPaletteOpen(true)}
              className="hidden h-8 items-center gap-2 rounded-lg border border-slate-200 bg-slate-50/80 px-2.5 text-xs text-slate-500 transition-colors hover:border-slate-300 hover:bg-white hover:text-slate-800 dark:border-slate-700/80 dark:bg-slate-900 dark:text-slate-400 dark:hover:border-slate-600 dark:hover:bg-slate-800 dark:hover:text-slate-100 md:inline-flex cursor-pointer"
            >
              <Search className="h-3.5 w-3.5" />
              <span>快速跳转 / 全文搜信…</span>
              <kbd className="ml-2 inline-flex items-center gap-0.5 rounded border border-slate-200 bg-white px-1 py-0.5 font-mono text-[10px] text-slate-400 dark:border-slate-700 dark:bg-slate-800">
                <Command className="h-2.5 w-2.5" />K
              </kbd>
            </button>

            {user.admin && totalJunk > 0 && (
              <Link
                to="/quarantine"
                className="inline-flex h-8 items-center gap-1.5 rounded-lg border border-rose-200 bg-rose-50 px-2.5 text-xs font-semibold text-rose-700 transition-colors hover:bg-rose-100 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300"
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
              className="inline-flex h-8 w-8 items-center justify-center rounded-lg border border-slate-200 bg-white text-slate-600 transition-colors hover:bg-slate-50 hover:text-slate-900 dark:border-slate-700/80 dark:bg-slate-900 dark:text-slate-300 dark:hover:bg-slate-800 dark:hover:text-white cursor-pointer"
            >
              {resolved === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </button>
          </div>
        </header>

        {/* Page Body */}
        <main
          className={cn(
            'min-h-0 flex-1',
            fullBleed ? 'overflow-hidden' : 'overflow-y-auto px-4 py-5 sm:px-6 lg:px-7',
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
        mailboxes={mailboxes}
      />
    </div>
  )
}
