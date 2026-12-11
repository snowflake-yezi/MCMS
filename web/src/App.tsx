import { Component, lazy, Suspense, useEffect, useLayoutEffect, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Navigate, Route, Routes, useLocation, useNavigate } from 'react-router-dom'
import { Loader2, Mail, ShieldAlert } from 'lucide-react'
import { broadcastSession, listenForSessionChange } from './lib/sessionSync'
import { api, getActiveSessionKey, setActiveSessionKey } from './api/client'
import { sessionScope, useSession } from './api/queries'
import { Button } from './components/ui/Button'
import { Card } from './components/ui/Card'
import { useToast } from './components/ui/Toast'
import { ConsoleLayout } from './layouts/ConsoleLayout'

const DashboardPage = lazy(() => import('./pages/DashboardPage').then(module => ({ default: module.DashboardPage })))
const DiagnosticsPage = lazy(() => import('./pages/DiagnosticsPage').then(module => ({ default: module.DiagnosticsPage })))
const DomainsPage = lazy(() => import('./pages/DomainsPage').then(module => ({ default: module.DomainsPage })))
const IntegrationsPage = lazy(() => import('./pages/IntegrationsPage').then(module => ({ default: module.IntegrationsPage })))
const LoginPage = lazy(() => import('./pages/LoginPage').then(module => ({ default: module.LoginPage })))
const LogsPage = lazy(() => import('./pages/LogsPage').then(module => ({ default: module.LogsPage })))
const MailboxesPage = lazy(() => import('./pages/MailboxesPage').then(module => ({ default: module.MailboxesPage })))
const MailWorkspacePage = lazy(() => import('./pages/MailWorkspacePage').then(module => ({ default: module.MailWorkspacePage })))
const QuarantinePage = lazy(() => import('./pages/QuarantinePage').then(module => ({ default: module.QuarantinePage })))
const RelaysPage = lazy(() => import('./pages/RelaysPage').then(module => ({ default: module.RelaysPage })))
const UsersPage = lazy(() => import('./pages/UsersPage').then(module => ({ default: module.UsersPage })))
const RulesPage = lazy(() => import('./pages/RulesPage').then(module => ({ default: module.RulesPage })))

function RouteFallback() {
  return <div role="status" className="flex items-center justify-center gap-2 p-12 text-sm text-zinc-500 dark:text-zinc-400">
    <Loader2 className="h-4 w-4 animate-spin text-indigo-500" />正在加载页面…
  </div>
}

class RouteErrorBoundary extends Component<{ children: React.ReactNode }, { failed: boolean }> {
  state = { failed: false }
  static getDerivedStateFromError() { return { failed: true } }
  render() {
    if (this.state.failed) return <Card className="mx-auto my-12 max-w-sm space-y-4 p-6 text-center">
      <p role="alert">页面加载失败，请重新加载后再试。</p>
      <Button onClick={() => window.location.reload()}>重新加载</Button>
    </Card>
    return this.props.children
  }
}

function RouteContent({ children }: { children: React.ReactNode }) {
  const { pathname } = useLocation()
  return <RouteErrorBoundary key={pathname}><Suspense fallback={<RouteFallback />}>{children}</Suspense></RouteErrorBoundary>
}

function PageLayout({ children, ...props }: React.ComponentProps<typeof ConsoleLayout>) {
  return <ConsoleLayout {...props}><RouteContent>{children}</RouteContent></ConsoleLayout>
}

// Supports legacy bookmarks & start-mcms.cmd links like /#mailboxes, /#domains, /#inbox?mailbox=...
function LegacyHashBridge() {
  const navigate = useNavigate()
  const location = useLocation()

  useEffect(() => {
    const raw = location.hash
    if (!raw || !raw.startsWith('#')) return
    const [fragment, query = ''] = raw.slice(1).split('?')
    const suffix = query ? `?${query}` : ''
    if (fragment === 'mailboxes') navigate(`/mailboxes${suffix}`, { replace: true })
    else if (fragment === 'domains') navigate(`/domains${suffix}`, { replace: true })
    else if (fragment === 'inbox') navigate(`/mail${suffix}`, { replace: true })
  }, [location.hash, navigate])

  return null
}

function AdminOnly({ admin, children }: { admin: boolean; children: React.ReactNode }) {
  const navigate = useNavigate()
  if (!admin) {
    return (
      <Card className="mx-auto mt-10 max-w-md p-8 text-center">
        <div className="mx-auto mb-3.5 flex h-12 w-12 items-center justify-center rounded-2xl border border-amber-500/25 bg-amber-500/10 text-amber-600 dark:text-amber-400">
          <ShieldAlert className="h-5 w-5" />
        </div>
        <h2 className="text-base font-semibold tracking-tight text-zinc-900 dark:text-zinc-100">
          需要平台管理员权限
        </h2>
        <p className="mt-1.5 text-xs leading-relaxed text-zinc-500 dark:text-zinc-400">
          当前账号属于普通邮箱成员，仅可访问已获授权的邮件工作台。
        </p>
        <Button size="sm" className="mt-5" onClick={() => navigate('/mail')}>
          前往聚合收件箱
        </Button>
      </Card>
    )
  }
  return <>{children}</>
}

export function App() {
  const cache = useQueryClient()
  const toast = useToast()
  const session = useSession()
  const [notice, setNotice] = useState('')

  const key = session.data?.user?.sessionKey || ''
  useLayoutEffect(() => { setActiveSessionKey(key) }, [key])

  useEffect(() => {
    function refresh() { void cache.refetchQueries({ queryKey: ['session'], exact: true }) }
    function visible() { if (document.visibilityState === 'visible') refresh() }
    function handleExpired() {
      setActiveSessionKey('')
      void cache.cancelQueries({ queryKey: ['session'] })
      cache.removeQueries({ predicate: q => q.queryKey[0] !== 'session' })
      cache.setQueryData(['session'], { user: null, configured: true })
      setNotice('登录会话已变更，请重新确认当前账号。')
      refresh()
    }
    window.addEventListener('mcms-session-expired', handleExpired)
    window.addEventListener('mcms-session-changed', handleExpired)
    window.addEventListener('focus', refresh)
    document.addEventListener('visibilitychange', visible)
    const stop = listenForSessionChange(next => {
      if (next !== (getActiveSessionKey() || 'logged-out')) handleExpired()
      else refresh()
    })
    return () => {
      stop()
      window.removeEventListener('mcms-session-expired', handleExpired)
      window.removeEventListener('mcms-session-changed', handleExpired)
      window.removeEventListener('focus', refresh)
      document.removeEventListener('visibilitychange', visible)
    }
  }, [cache])

  async function handleLogout() {
    try {
      await api('/api/v1/logout', 'POST', {})
      broadcastSession('logged-out')
      setActiveSessionKey('')
      await cache.cancelQueries({ queryKey: ['session'] })
      cache.setQueryData(['session'], { user: null, configured: true })
      cache.removeQueries({ predicate: q => q.queryKey[0] !== 'session' })
      setNotice('')
      toast.info('已安全退出登录')
    } catch (err) {
      toast.error('退出失败', err instanceof Error ? err.message : '请稍后重试')
    }
  }

  const scope = session.data?.user ? sessionScope(session.data.user) : null
  const [previous, setPrevious] = useState(scope)
  useLayoutEffect(() => {
    if (scope !== previous) {
      cache.removeQueries({ predicate: q => q.queryKey[0] !== 'session' })
      setPrevious(scope)
    }
  }, [cache, scope, previous])
  if (scope !== previous) return null
  if (session.isPending) {
    return (
      <div className="flex min-h-screen flex-col items-center justify-center gap-4 bg-[#fafafa] dark:bg-[#06070a]">
        <div className="flex h-11 w-11 items-center justify-center rounded-2xl bg-gradient-to-br from-indigo-500 via-indigo-600 to-violet-600 text-white shadow-[0_8px_24px_rgba(79,70,229,0.35)]">
          <Mail className="h-5 w-5" />
        </div>
        <div className="flex items-center gap-2 text-xs font-medium text-zinc-500 dark:text-zinc-400">
          <Loader2 className="h-3.5 w-3.5 animate-spin text-indigo-500" />
          正在连接 MCMS 控制面…
        </div>
      </div>
    )
  }

  if (session.isError && !session.data) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-[#fafafa] px-4 dark:bg-[#06070a]">
        <Card className="max-w-sm p-7 text-center">
          <div className="mx-auto mb-3.5 flex h-11 w-11 items-center justify-center rounded-2xl border border-rose-500/25 bg-rose-500/10 text-rose-600 dark:text-rose-400">
            <ShieldAlert className="h-5 w-5" />
          </div>
          <p className="text-sm font-semibold text-zinc-900 dark:text-zinc-100">
            无法连接 MCMS 控制面
          </p>
          <p className="mt-1.5 text-xs leading-relaxed text-zinc-500 dark:text-zinc-400">
            请确认后端服务与网络连接正常后重试。
          </p>
          <Button size="sm" className="mt-5" onClick={() => void session.refetch()}>
            重新连接
          </Button>
        </Card>
      </div>
    )
  }

  if (!session.data.user) {
    return (
      <RouteContent>
        <LoginPage
          configured={session.data.configured}
          notice={notice}
          onSuccess={async () => {
            setNotice('')
            await session.refetch()
          }}
        />
      </RouteContent>
    )
  }

  const user = session.data.user
  const managesDomains = user.admin || !!user.domainAdmin
  const defaultHome = managesDomains ? '/overview' : '/mail'

  return (
    <RouteContent>
      <LegacyHashBridge />
      <Routes>
        <Route
          path="/mail"
          element={
            <PageLayout user={user} onLogout={handleLogout} fullBleed>
              <MailWorkspacePage user={user} />
            </PageLayout>
          }
        />
        <Route
          path="/overview"
          element={
            <PageLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={managesDomains}>
                <DashboardPage superAdmin={user.admin} username={sessionScope(user)} />
              </AdminOnly>
            </PageLayout>
          }
        />
        <Route
          path="/domains"
          element={
            <PageLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={managesDomains}>
                <DomainsPage superAdmin={user.admin} username={sessionScope(user)} />
              </AdminOnly>
            </PageLayout>
          }
        />
        <Route
          path="/mailboxes"
          element={
            <PageLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={managesDomains}>
                <MailboxesPage superAdmin={user.admin} allowedDomains={user.domainAdmin ? user.allowedDomains ?? [] : undefined} username={sessionScope(user)} />
              </AdminOnly>
            </PageLayout>
          }
        />
        <Route
          path="/rules"
          element={
            <PageLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={user.admin}>
                <RulesPage username={sessionScope(user)} />
              </AdminOnly>
            </PageLayout>
          }
        />
        <Route
          path="/quarantine"
          element={
            <PageLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={managesDomains}>
                <QuarantinePage allowedDomains={user.domainAdmin ? user.allowedDomains ?? [] : undefined} username={sessionScope(user)} />
              </AdminOnly>
            </PageLayout>
          }
        />
        <Route
          path="/relays"
          element={
            <PageLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={user.admin}>
                <RelaysPage username={sessionScope(user)} />
              </AdminOnly>
            </PageLayout>
          }
        />
        <Route
          path="/diagnostics"
          element={
            <PageLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={user.admin}>
                <DiagnosticsPage username={sessionScope(user)} />
              </AdminOnly>
            </PageLayout>
          }
        />
        <Route
          path="/logs"
          element={
            <PageLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={managesDomains}>
                <LogsPage superAdmin={user.admin} username={sessionScope(user)} />
              </AdminOnly>
            </PageLayout>
          }
        />
        <Route
          path="/integrations"
          element={
            <PageLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={user.admin}>
                <IntegrationsPage username={sessionScope(user)} />
              </AdminOnly>
            </PageLayout>
          }
        />
        <Route path="/users" element={<PageLayout user={user} onLogout={handleLogout}><AdminOnly admin={user.admin}><UsersPage userId={user.id} username={sessionScope(user)} /></AdminOnly></PageLayout>} />
        <Route path="*" element={<Navigate to={defaultHome} replace />} />
      </Routes>
    </RouteContent>
  )
}
