import { useEffect, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Navigate, Route, Routes, useLocation, useNavigate } from 'react-router-dom'
import { Loader2, ShieldAlert } from 'lucide-react'
import { api } from './api/client'
import { useSession } from './api/queries'
import { Button } from './components/ui/Button'
import { Card } from './components/ui/Card'
import { useToast } from './components/ui/Toast'
import { ConsoleLayout } from './layouts/ConsoleLayout'
import { DashboardPage } from './pages/DashboardPage'
import { DiagnosticsPage } from './pages/DiagnosticsPage'
import { DomainsPage } from './pages/DomainsPage'
import { IntegrationsPage } from './pages/IntegrationsPage'
import { LoginPage } from './pages/LoginPage'
import { LogsPage } from './pages/LogsPage'
import { MailboxesPage } from './pages/MailboxesPage'
import { MailWorkspacePage } from './pages/MailWorkspacePage'
import { QuarantinePage } from './pages/QuarantinePage'
import { RelaysPage } from './pages/RelaysPage'
import { RulesPage } from './pages/RulesPage'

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
      <Card className="mx-auto max-w-md p-8 text-center">
        <div className="mx-auto mb-3 flex h-11 w-11 items-center justify-center rounded-xl bg-amber-50 text-amber-600 dark:bg-amber-500/15 dark:text-amber-400">
          <ShieldAlert className="h-5 w-5" />
        </div>
        <h2 className="text-base font-semibold text-slate-900 dark:text-slate-100">
          需要平台管理员权限
        </h2>
        <p className="mt-1.5 text-xs text-slate-500 dark:text-slate-400">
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

  useEffect(() => {
    function handleExpired() {
      for (const key of ['mail', 'messages', 'boxes', 'domains', 'overview', 'ops', 'integrations']) {
        cache.removeQueries({ queryKey: [key] })
      }
      cache.setQueryData(['session'], { user: null, configured: true })
      setNotice('登录会话已过期，请重新登录。')
    }
    window.addEventListener('mcms-session-expired', handleExpired)
    return () => window.removeEventListener('mcms-session-expired', handleExpired)
  }, [cache])

  async function handleLogout() {
    try {
      await api('/api/v1/logout', 'POST', {})
      cache.setQueryData(['session'], { user: null, configured: true })
      for (const key of ['mail', 'messages', 'boxes', 'domains', 'overview', 'ops', 'integrations']) {
        cache.removeQueries({ queryKey: [key] })
      }
      setNotice('')
      toast.info('已安全退出登录')
    } catch (err) {
      toast.error('退出失败', err instanceof Error ? err.message : '请稍后重试')
    }
  }

  if (session.isPending) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-slate-50 dark:bg-[#090d16]">
        <div className="flex items-center gap-2.5 text-xs font-medium text-slate-500 dark:text-slate-400">
          <Loader2 className="h-4 w-4 animate-spin text-blue-600" />
          正在连接 MCMS 控制面…
        </div>
      </div>
    )
  }

  if (session.isError) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-slate-50 px-4 dark:bg-[#090d16]">
        <Card className="max-w-sm p-6 text-center">
          <p className="text-sm font-semibold text-slate-900 dark:text-slate-100">
            无法连接 MCMS 控制面
          </p>
          <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
            请确认后端服务与网络连接正常后重试。
          </p>
          <Button size="sm" className="mt-4" onClick={() => void session.refetch()}>
            重新连接
          </Button>
        </Card>
      </div>
    )
  }

  if (!session.data.user) {
    return (
      <LoginPage
        configured={session.data.configured}
        notice={notice}
        onSuccess={async () => {
          setNotice('')
          await session.refetch()
        }}
      />
    )
  }

  const user = session.data.user
  const defaultHome = user.admin ? '/overview' : '/mail'

  return (
    <>
      <LegacyHashBridge />
      <Routes>
        <Route
          path="/mail"
          element={
            <ConsoleLayout user={user} onLogout={handleLogout} fullBleed>
              <MailWorkspacePage user={user} />
            </ConsoleLayout>
          }
        />
        <Route
          path="/overview"
          element={
            <ConsoleLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={user.admin}>
                <DashboardPage username={user.name} />
              </AdminOnly>
            </ConsoleLayout>
          }
        />
        <Route
          path="/domains"
          element={
            <ConsoleLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={user.admin}>
                <DomainsPage username={user.name} />
              </AdminOnly>
            </ConsoleLayout>
          }
        />
        <Route
          path="/mailboxes"
          element={
            <ConsoleLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={user.admin}>
                <MailboxesPage username={user.name} />
              </AdminOnly>
            </ConsoleLayout>
          }
        />
        <Route
          path="/rules"
          element={
            <ConsoleLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={user.admin}>
                <RulesPage username={user.name} />
              </AdminOnly>
            </ConsoleLayout>
          }
        />
        <Route
          path="/quarantine"
          element={
            <ConsoleLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={user.admin}>
                <QuarantinePage username={user.name} />
              </AdminOnly>
            </ConsoleLayout>
          }
        />
        <Route
          path="/relays"
          element={
            <ConsoleLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={user.admin}>
                <RelaysPage username={user.name} />
              </AdminOnly>
            </ConsoleLayout>
          }
        />
        <Route
          path="/diagnostics"
          element={
            <ConsoleLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={user.admin}>
                <DiagnosticsPage username={user.name} />
              </AdminOnly>
            </ConsoleLayout>
          }
        />
        <Route
          path="/logs"
          element={
            <ConsoleLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={user.admin}>
                <LogsPage username={user.name} />
              </AdminOnly>
            </ConsoleLayout>
          }
        />
        <Route
          path="/integrations"
          element={
            <ConsoleLayout user={user} onLogout={handleLogout}>
              <AdminOnly admin={user.admin}>
                <IntegrationsPage username={user.name} />
              </AdminOnly>
            </ConsoleLayout>
          }
        />
        <Route path="*" element={<Navigate to={defaultHome} replace />} />
      </Routes>
    </>
  )
}
