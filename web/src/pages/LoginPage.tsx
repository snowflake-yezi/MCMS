import { useState, type FormEvent } from 'react'
import { Eye, EyeOff, Globe, Lock, Mail, Moon, Search, ShieldCheck, Sun } from 'lucide-react'
import { api } from '../api/client'
import { Button } from '../components/ui/Button'
import { useTheme } from '../lib/theme'

interface LoginPageProps {
  configured: boolean
  notice: string
  onSuccess: () => Promise<void>
}

export function LoginPage({ configured, notice, onSuccess }: LoginPageProps) {
  const { resolved, toggle } = useTheme()
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [showPassword, setShowPassword] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await api('/api/v1/login', 'POST', { username: username.trim(), password })
      await onSuccess()
    } catch (err) {
      setError(err instanceof Error ? err.message : '登录失败，请检查账号和密码。')
    } finally {
      setBusy(false)
    }
  }

  const alertText = error || notice

  return (
    <div className="relative flex min-h-screen items-center justify-center overflow-hidden bg-slate-50 px-4 py-10 dark:bg-[#090d16]">
      {/* Subtle architectural dot grid */}
      <div
        className="pointer-events-none absolute inset-0 bg-[radial-gradient(#cbd5e1_1px,transparent_1px)] [background-size:24px_24px] opacity-60 dark:bg-[radial-gradient(#1e293b_1px,transparent_1px)] dark:opacity-50"
        aria-hidden="true"
      />

      {/* Theme switch */}
      <button
        type="button"
        onClick={toggle}
        aria-label="切换主题"
        className="fixed top-5 right-5 z-20 inline-flex h-9 w-9 items-center justify-center rounded-lg border border-slate-200 bg-white/90 text-slate-600 shadow-xs backdrop-blur hover:bg-white hover:text-slate-900 dark:border-slate-800 dark:bg-slate-900/90 dark:text-slate-300 dark:hover:bg-slate-800 dark:hover:text-white cursor-pointer"
      >
        {resolved === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
      </button>

      <div className="relative z-10 grid w-full max-w-4xl overflow-hidden rounded-2xl border border-slate-200/90 bg-white shadow-2xl shadow-slate-900/10 dark:border-slate-800 dark:bg-[#111827] dark:shadow-black/40 md:grid-cols-12">
        {/* Left architectural panel */}
        <div className="relative flex flex-col justify-between bg-[#0f172a] p-8 text-white md:col-span-5 md:p-10">
          <div
            className="pointer-events-none absolute inset-0 bg-[radial-gradient(circle_at_top_right,rgba(37,99,235,0.28),transparent_55%)]"
            aria-hidden="true"
          />
          <div className="relative">
            <div className="flex items-center gap-3">
              <div className="flex h-10 w-10 items-center justify-center rounded-xl bg-blue-600 shadow-lg shadow-blue-600/30">
                <Mail className="h-5 w-5 text-white" />
              </div>
              <div>
                <div className="text-base font-bold tracking-wider">MCMS</div>
                <div className="text-[11px] text-slate-400">Mail Control Plane</div>
              </div>
            </div>

            <h1 className="mt-8 text-2xl font-bold tracking-tight text-white">
              多域名邮件综合管理中枢
            </h1>
            <p className="mt-2.5 text-xs leading-relaxed text-slate-400">
              以管理者全局视角统一管理域名、DKIM/DNS、邮箱账号与跨邮箱全文检索。
            </p>

            <ul className="mt-8 space-y-3.5 text-xs text-slate-300">
              <li className="flex items-start gap-2.5">
                <Globe className="mt-0.5 h-4 w-4 shrink-0 text-blue-400" />
                <span>多域名极简接入、自动 DKIM 签名与实时公网 DNS 体检</span>
              </li>
              <li className="flex items-start gap-2.5">
                <Search className="mt-0.5 h-4 w-4 shrink-0 text-emerald-400" />
                <span>跨全站授权邮箱按中文正文、主题与附件毫秒级检索</span>
              </li>
              <li className="flex items-start gap-2.5">
                <ShieldCheck className="mt-0.5 h-4 w-4 shrink-0 text-violet-400" />
                <span>基于 Stalwart + PostgreSQL 轻量化隔离架构</span>
              </li>
            </ul>
          </div>

          <div className="relative mt-10 border-t border-slate-800 pt-4 text-[11px] text-slate-500">
            Mail Comprehensive Management System
          </div>
        </div>

        {/* Right sign-in panel */}
        <div className="flex flex-col justify-center p-8 md:col-span-7 md:p-11">
          <div className="mx-auto w-full max-w-sm">
            <div className="mb-6">
              <h2 className="text-xl font-bold tracking-tight text-slate-900 dark:text-slate-100">
                登录控制台
              </h2>
              <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
                请输入平台管理员账号，或已开通的完整邮箱地址与独立密码。
              </p>
            </div>

            {!configured ? (
              <div className="rounded-xl border border-amber-200 bg-amber-50 p-4 text-xs leading-relaxed text-amber-800 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-300">
                当前实例尚未完成初始化配置，请检查服务器运行配置后再尝试登录。
              </div>
            ) : (
              <form onSubmit={handleSubmit} className="space-y-4">
                <div>
                  <label
                    htmlFor="login-username"
                    className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300"
                  >
                    账号 / 邮箱地址
                  </label>
                  <input
                    id="login-username"
                    name="username"
                    type="text"
                    required
                    autoFocus
                    autoComplete="username"
                    value={username}
                    onChange={(e) => setUsername(e.target.value)}
                    placeholder="admin 或 user@domain.com"
                    className="h-10 w-full rounded-lg border border-slate-200 bg-white px-3 text-sm text-slate-900 placeholder:text-slate-400 transition-colors focus:border-blue-500 focus:outline-none focus:ring-2 focus:ring-blue-500/20 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
                  />
                </div>

                <div>
                  <label
                    htmlFor="login-password"
                    className="mb-1.5 block text-xs font-semibold text-slate-700 dark:text-slate-300"
                  >
                    密码
                  </label>
                  <div className="relative">
                    <input
                      id="login-password"
                      name="password"
                      type={showPassword ? 'text' : 'password'}
                      required
                      autoComplete="current-password"
                      value={password}
                      onChange={(e) => setPassword(e.target.value)}
                      placeholder="输入登录密码"
                      className="h-10 w-full rounded-lg border border-slate-200 bg-white pr-10 pl-3 text-sm text-slate-900 placeholder:text-slate-400 transition-colors focus:border-blue-500 focus:outline-none focus:ring-2 focus:ring-blue-500/20 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
                    />
                    <button
                      type="button"
                      onClick={() => setShowPassword((v) => !v)}
                      aria-label={showPassword ? '隐藏密码' : '显示密码'}
                      className="absolute top-1/2 right-2.5 -translate-y-1/2 rounded p-1 text-slate-400 hover:text-slate-600 dark:hover:text-slate-200 cursor-pointer"
                    >
                      {showPassword ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />}
                    </button>
                  </div>
                </div>

                {alertText && (
                  <div
                    role="alert"
                    className="rounded-lg border border-rose-200 bg-rose-50 px-3.5 py-2.5 text-xs font-medium text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300"
                  >
                    {alertText}
                  </div>
                )}

                <Button type="submit" loading={busy} className="h-10 w-full text-sm">
                  <Lock className="h-4 w-4" />
                  {busy ? '正在验证身份…' : '登录工作台'}
                </Button>
              </form>
            )}
          </div>
        </div>
      </div>
    </div>
  )
}
