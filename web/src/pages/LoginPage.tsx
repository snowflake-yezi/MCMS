import { useState, type FormEvent } from 'react'
import {
  AlertCircle,
  ArrowRight,
  CheckCircle2,
  Database,
  Eye,
  EyeOff,
  Globe,
  Inbox,
  KeyRound,
  Lock,
  Mail,
  Moon,
  Search,
  Server,
  ShieldCheck,
  Sparkles,
  Sun,
  User,
  Webhook,
} from 'lucide-react'
import { broadcastSession } from '../lib/sessionSync'
import type { User as SessionUser } from '../api/types'
import { api } from '../api/client'
import { Button } from '../components/ui/Button'
import { cn } from '../lib/cn'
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
      const { user } = await api<{ user: SessionUser }>('/api/v1/login', 'POST', { username: username.trim(), password })
      broadcastSession(user.sessionKey)
      await onSuccess()
    } catch (err) {
      setError(err instanceof Error ? err.message : '登录失败，请检查账号和密码。')
    } finally {
      setBusy(false)
    }
  }

  const alertText = error || notice

  return (
    <div className="relative flex min-h-screen w-full flex-col justify-between overflow-hidden bg-[#f6f7fb] text-zinc-900 dark:bg-[#05060a] dark:text-zinc-100">
      {/* ================= FULL-VIEWPORT AMBIENT CANVAS ================= */}
      <div className="pointer-events-none absolute inset-0 overflow-hidden" aria-hidden="true">
        {/* Fine architectural coordinate grid with smooth radial vignette */}
        <div
          className="mcms-grid-lines absolute inset-0 opacity-85 dark:opacity-100"
          style={{
            maskImage: 'radial-gradient(ellipse 88% 78% at 50% 48%, #000 35%, transparent 100%)',
            WebkitMaskImage: 'radial-gradient(ellipse 88% 78% at 50% 48%, #000 35%, transparent 100%)',
          }}
        />

        {/* Multi-layered atmospheric aurora glows */}
        <div className="animate-mcms-aurora absolute -top-36 left-1/2 h-[540px] w-[780px] -translate-x-1/2 rounded-full bg-indigo-500/14 blur-[130px] dark:bg-indigo-500/20" />
        <div className="animate-mcms-aurora-alt absolute top-1/3 -left-32 h-[420px] w-[480px] rounded-full bg-sky-400/14 blur-[120px] dark:bg-sky-500/12" />
        <div className="animate-mcms-aurora absolute -right-28 bottom-8 h-[420px] w-[480px] rounded-full bg-violet-500/12 blur-[125px] dark:bg-violet-500/14" />

        {/* Dynamic SVG mail routing topology spanning full viewport width */}
        <svg
          className="absolute inset-0 h-full w-full text-zinc-900 dark:text-white"
          viewBox="0 0 1600 900"
          preserveAspectRatio="xMidYMid slice"
          fill="none"
        >
          <defs>
            <linearGradient id="mcms-beam-indigo" x1="0%" y1="0%" x2="100%" y2="0%">
              <stop offset="0%" stopColor="#6366f1" stopOpacity="0" />
              <stop offset="50%" stopColor="#818cf8" stopOpacity="0.95" />
              <stop offset="100%" stopColor="#38bdf8" stopOpacity="0" />
            </linearGradient>
            <linearGradient id="mcms-beam-cyan" x1="100%" y1="0%" x2="0%" y2="0%">
              <stop offset="0%" stopColor="#38bdf8" stopOpacity="0" />
              <stop offset="50%" stopColor="#34d399" stopOpacity="0.85" />
              <stop offset="100%" stopColor="#818cf8" stopOpacity="0" />
            </linearGradient>
          </defs>

          {/* Subtle horizontal horizon rule & orbital arcs */}
          <line x1="0" y1="450" x2="1600" y2="450" stroke="currentColor" strokeOpacity="0.045" strokeDasharray="4 8" />
          <circle cx="800" cy="450" r="320" stroke="currentColor" strokeOpacity="0.045" />
          <circle cx="800" cy="450" r="490" stroke="currentColor" strokeOpacity="0.03" strokeDasharray="3 9" />

          {/* Left inbound SMTP/DNS topology paths */}
          <path
            d="M -40 230 C 190 230, 320 340, 620 390"
            stroke="currentColor"
            strokeOpacity="0.08"
            strokeWidth="1.2"
          />
          <path
            d="M -40 230 C 190 230, 320 340, 620 390"
            stroke="url(#mcms-beam-indigo)"
            strokeWidth="1.8"
            strokeLinecap="round"
            className="animate-mcms-beam"
          />

          <path
            d="M -40 670 C 210 670, 340 545, 620 510"
            stroke="currentColor"
            strokeOpacity="0.08"
            strokeWidth="1.2"
          />
          <path
            d="M -40 670 C 210 670, 340 545, 620 510"
            stroke="url(#mcms-beam-indigo)"
            strokeWidth="1.8"
            strokeLinecap="round"
            className="animate-mcms-beam-slow"
          />

          {/* Right JMAP/Index/Webhook topology paths */}
          <path
            d="M 1640 250 C 1400 250, 1280 350, 980 395"
            stroke="currentColor"
            strokeOpacity="0.08"
            strokeWidth="1.2"
          />
          <path
            d="M 1640 250 C 1400 250, 1280 350, 980 395"
            stroke="url(#mcms-beam-cyan)"
            strokeWidth="1.8"
            strokeLinecap="round"
            className="animate-mcms-beam-reverse"
          />

          <path
            d="M 1640 650 C 1390 650, 1270 545, 980 505"
            stroke="currentColor"
            strokeOpacity="0.08"
            strokeWidth="1.2"
          />
          <path
            d="M 1640 650 C 1390 650, 1270 545, 980 505"
            stroke="url(#mcms-beam-cyan)"
            strokeWidth="1.8"
            strokeLinecap="round"
            className="animate-mcms-beam-slow"
          />

          {/* Precision node anchor points */}
          <circle cx="235" cy="272" r="3" fill="#6366f1" fillOpacity="0.55" />
          <circle cx="265" cy="618" r="3" fill="#38bdf8" fillOpacity="0.55" />
          <circle cx="1360" cy="288" r="3" fill="#34d399" fillOpacity="0.55" />
          <circle cx="1335" cy="608" r="3" fill="#818cf8" fillOpacity="0.55" />
        </svg>
      </div>

      {/* ================= TOP STRUCTURAL BAR ================= */}
      <header className="relative z-20 flex h-16 w-full shrink-0 items-center justify-between gap-4 border-b border-zinc-200/70 bg-white/65 px-5 backdrop-blur-xl sm:px-8 lg:px-10 dark:border-white/[0.06] dark:bg-[#07080d]/65">
        <div className="flex items-center gap-3">
          <div className="flex h-9 w-9 items-center justify-center rounded-xl bg-gradient-to-br from-indigo-500 via-indigo-600 to-violet-600 text-white shadow-[0_4px_16px_rgba(79,70,229,0.35),inset_0_1px_0_rgba(255,255,255,0.3)]">
            <Mail className="h-4.5 w-4.5" />
          </div>
          <div className="flex items-center gap-2.5">
            <div className="leading-tight">
              <div className="flex items-center gap-2">
                <span className="text-sm font-bold tracking-tight text-zinc-950 dark:text-white">
                  MCMS
                </span>
                <span className="rounded-md border border-indigo-500/25 bg-indigo-500/10 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-indigo-600 dark:text-indigo-300">
                  v4
                </span>
              </div>
              <p className="text-[11px] font-medium text-zinc-500 dark:text-zinc-400">
                Mail Control Plane
              </p>
            </div>
          </div>
        </div>

        {/* Center protocol telemetry strip */}
        <div className="hidden items-center gap-2 rounded-full border border-zinc-200/80 bg-white/75 px-3.5 py-1.5 font-mono text-[11px] text-zinc-500 shadow-[0_1px_2px_rgba(0,0,0,0.03)] backdrop-blur-md lg:flex dark:border-white/[0.08] dark:bg-white/[0.03] dark:text-zinc-400">
          <span className="text-zinc-700 dark:text-zinc-200">SMTP · STARTTLS</span>
          <span className="text-zinc-300 dark:text-zinc-700">/</span>
          <span>JMAP Sync</span>
          <span className="text-zinc-300 dark:text-zinc-700">/</span>
          <span>DKIM 2048-bit</span>
          <span className="text-zinc-300 dark:text-zinc-700">/</span>
          <span>PG-17 FTS</span>
        </div>

        <div className="flex items-center gap-2.5">
          {/* Instance readiness indicator */}
          <div
            className={cn(
              'hidden items-center gap-2 rounded-full border px-3 py-1 text-[11px] font-medium sm:inline-flex',
              configured
                ? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                : 'border-amber-500/25 bg-amber-500/10 text-amber-700 dark:text-amber-300',
            )}
          >
            <span className="relative flex h-2 w-2">
              {configured && (
                <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-emerald-400 opacity-65" />
              )}
              <span
                className={cn(
                  'relative inline-flex h-2 w-2 rounded-full',
                  configured ? 'bg-emerald-500' : 'bg-amber-500',
                )}
              />
            </span>
            <span>{configured ? '控制面在线就绪' : '等待初始化配置'}</span>
          </div>

          {/* Theme switch */}
          <button
            type="button"
            onClick={toggle}
            aria-label={resolved === 'dark' ? '切换浅色外观' : '切换深色外观'}
            title={resolved === 'dark' ? '切换浅色外观' : '切换深色外观'}
            className="inline-flex h-9 items-center gap-1.5 rounded-lg border border-zinc-200/85 bg-white/85 px-2.5 text-xs font-medium text-zinc-600 shadow-[0_1px_2px_rgba(0,0,0,0.03)] backdrop-blur-md transition-all hover:border-zinc-300 hover:bg-white hover:text-zinc-950 dark:border-white/[0.1] dark:bg-white/[0.04] dark:text-zinc-300 dark:hover:border-white/[0.18] dark:hover:bg-white/[0.08] dark:hover:text-white cursor-pointer"
          >
            {resolved === 'dark' ? (
              <>
                <Sun className="h-3.5 w-3.5 text-amber-400" />
                <span className="hidden sm:inline">浅色</span>
              </>
            ) : (
              <>
                <Moon className="h-3.5 w-3.5 text-indigo-500" />
                <span className="hidden sm:inline">深色</span>
              </>
            )}
          </button>
        </div>
      </header>

      {/* ================= CENTER IMMERSIVE STAGE ================= */}
      <main className="relative z-10 flex flex-1 flex-col items-center justify-center px-4 py-8 sm:px-8 lg:px-10">
        <div className="mx-auto grid w-full max-w-[1340px] items-center gap-8 xl:grid-cols-[1fr_448px_1fr]">
          {/* LEFT AMBIENT TELEMETRY COLUMN (XL+) */}
          <div className="hidden flex-col items-end gap-4 pr-3 xl:flex">
            {/* Domain & DNS Card */}
            <div className="w-full max-w-[330px] rounded-2xl border border-zinc-200/80 bg-white/70 p-4.5 shadow-[0_8px_32px_-12px_rgba(15,23,42,0.08)] backdrop-blur-xl dark:border-white/[0.08] dark:bg-[#0c0e15]/68 dark:shadow-[0_16px_40px_-14px_rgba(0,0,0,0.6),inset_0_1px_0_rgba(255,255,255,0.04)]">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2 text-xs font-semibold text-zinc-900 dark:text-zinc-100">
                  <span className="flex h-7 w-7 items-center justify-center rounded-lg bg-indigo-500/12 text-indigo-600 dark:text-indigo-400">
                    <Globe className="h-3.5 w-3.5" />
                  </span>
                  多域名 DNS 合规托管
                </div>
                <span className="font-mono text-[10px] font-semibold text-emerald-600 dark:text-emerald-400">
                  AUTO DKIM
                </span>
              </div>
              <p className="mt-2.5 text-[11.5px] leading-relaxed text-zinc-500 dark:text-zinc-400">
                一键接入自有域名，自动签发 2048-bit RSA DKIM 并实时巡检公网解析记录。
              </p>
              <div className="mt-3.5 grid grid-cols-4 gap-1.5">
                {['MX', 'SPF', 'DKIM', 'DMARC'].map((record) => (
                  <div
                    key={record}
                    className="flex items-center justify-center gap-1 rounded-lg border border-emerald-500/20 bg-emerald-500/[0.07] py-1 font-mono text-[10px] font-semibold text-emerald-700 dark:text-emerald-300"
                  >
                    <CheckCircle2 className="h-2.5 w-2.5" />
                    {record}
                  </div>
                ))}
              </div>
            </div>

            {/* Full-Text Search Card */}
            <div className="w-full max-w-[300px] rounded-2xl border border-zinc-200/80 bg-white/65 p-4.5 shadow-[0_8px_32px_-12px_rgba(15,23,42,0.08)] backdrop-blur-xl dark:border-white/[0.08] dark:bg-[#0c0e15]/64 dark:shadow-[0_16px_40px_-14px_rgba(0,0,0,0.6),inset_0_1px_0_rgba(255,255,255,0.04)]">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2 text-xs font-semibold text-zinc-900 dark:text-zinc-100">
                  <span className="flex h-7 w-7 items-center justify-center rounded-lg bg-sky-500/12 text-sky-600 dark:text-sky-400">
                    <Search className="h-3.5 w-3.5" />
                  </span>
                  跨邮箱毫秒级全文检索
                </div>
              </div>
              <div className="mt-3 flex items-center justify-between rounded-lg border border-zinc-200/80 bg-zinc-50/90 px-2.5 py-1.5 font-mono text-[11px] text-zinc-500 dark:border-white/[0.07] dark:bg-black/30 dark:text-zinc-400">
                <span className="truncate">主题 · 正文 · 附件名</span>
                <span className="shrink-0 rounded bg-indigo-500/12 px-1.5 py-0.5 text-[10px] font-semibold text-indigo-600 dark:text-indigo-300">
                  128 KiB
                </span>
              </div>
              <p className="mt-2.5 text-[11px] leading-relaxed text-zinc-500 dark:text-zinc-400">
                支持中文预分词与跨多授权邮箱聚合过滤，新邮件自动增量索引。
              </p>
            </div>
          </div>

          {/* CENTER FLOATING GLASS LOGIN PANEL */}
          <div className="animate-mcms-fade-up mx-auto w-full max-w-[448px]">
            {/* Gradient hairline outer border */}
            <div className="relative rounded-2xl bg-gradient-to-b from-zinc-300/90 via-zinc-200/60 to-zinc-200/30 p-px shadow-[0_24px_80px_-24px_rgba(15,23,42,0.18)] dark:from-white/[0.2] dark:via-white/[0.08] dark:to-white/[0.02] dark:shadow-[0_32px_100px_-20px_rgba(0,0,0,0.85)]">
              {/* Top specular light accent */}
              <div
                className="pointer-events-none absolute -top-px left-1/2 h-px w-2/3 -translate-x-1/2 bg-gradient-to-r from-transparent via-indigo-500/80 to-transparent"
                aria-hidden="true"
              />

              <div className="relative overflow-hidden rounded-[15px] bg-white/88 p-7 backdrop-blur-2xl sm:p-8 dark:bg-[#0c0e15]/88">
                {/* Subtle internal top glow */}
                <div
                  className="pointer-events-none absolute -top-20 left-1/2 h-36 w-72 -translate-x-1/2 rounded-full bg-indigo-500/12 blur-3xl dark:bg-indigo-500/18"
                  aria-hidden="true"
                />

                <div className="relative">
                  {/* Eyebrow & Heading */}
                  <div className="mb-6 text-center">
                    <div className="mx-auto mb-4 inline-flex items-center gap-1.5 rounded-full border border-indigo-500/20 bg-indigo-500/[0.08] px-3 py-1 text-[11px] font-medium text-indigo-700 dark:border-indigo-400/20 dark:bg-indigo-500/12 dark:text-indigo-300">
                      <Sparkles className="h-3 w-3" />
                      <span>多域名邮件综合管理中枢</span>
                    </div>
                    <h1 className="text-[22px] font-bold tracking-tight text-zinc-950 dark:text-white">
                      登录 MCMS 控制台
                    </h1>
                    <p className="mt-1.5 text-xs leading-relaxed text-zinc-500 dark:text-zinc-400">
                      使用平台管理员账号，或已开通的完整邮箱地址与独立密码进入工作台
                    </p>
                  </div>

                  {/* Unified Role Portal Pills */}
                  <div className="mb-6 grid grid-cols-2 gap-2">
                    <div className="flex items-center gap-2 rounded-xl border border-zinc-200/80 bg-zinc-50/80 px-3 py-2 dark:border-white/[0.07] dark:bg-white/[0.025]">
                      <span className="flex h-6 w-6 shrink-0 items-center justify-center rounded-md bg-indigo-500/12 text-indigo-600 dark:text-indigo-400">
                        <ShieldCheck className="h-3.5 w-3.5" />
                      </span>
                      <div className="min-w-0">
                        <p className="truncate text-[11px] font-semibold text-zinc-800 dark:text-zinc-200">
                          管理员控制台
                        </p>
                        <p className="truncate text-[10px] text-zinc-500 dark:text-zinc-400">
                          域名 · 账号 · 运维
                        </p>
                      </div>
                    </div>
                    <div className="flex items-center gap-2 rounded-xl border border-zinc-200/80 bg-zinc-50/80 px-3 py-2 dark:border-white/[0.07] dark:bg-white/[0.025]">
                      <span className="flex h-6 w-6 shrink-0 items-center justify-center rounded-md bg-emerald-500/12 text-emerald-600 dark:text-emerald-400">
                        <Inbox className="h-3.5 w-3.5" />
                      </span>
                      <div className="min-w-0">
                        <p className="truncate text-[11px] font-semibold text-zinc-800 dark:text-zinc-200">
                          聚合收件工作台
                        </p>
                        <p className="truncate text-[10px] text-zinc-500 dark:text-zinc-400">
                          多邮箱安全收信
                        </p>
                      </div>
                    </div>
                  </div>

                  {!configured ? (
                    <div className="rounded-xl border border-amber-500/30 bg-amber-500/10 p-4 text-xs leading-relaxed text-amber-800 dark:text-amber-300">
                      <div className="flex items-start gap-2.5">
                        <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" />
                        <div>
                          <p className="font-semibold">控制面尚未完成初始化</p>
                          <p className="mt-1 opacity-90">
                            当前实例尚未配置管理员凭据或邮件目录参数，请检查服务器运行配置后再尝试登录。
                          </p>
                        </div>
                      </div>
                    </div>
                  ) : (
                    <form onSubmit={handleSubmit} className="space-y-4">
                      <div>
                        <label
                          htmlFor="login-username"
                          className="mb-1.5 block text-xs font-medium text-zinc-700 dark:text-zinc-300"
                        >
                          账号 / 邮箱地址
                        </label>
                        <div className="relative">
                          <User className="pointer-events-none absolute top-1/2 left-3.5 h-4 w-4 -translate-y-1/2 text-zinc-400 dark:text-zinc-500" />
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
                            className="h-11 w-full rounded-xl border border-zinc-200/90 bg-white pr-3.5 pl-10 text-sm text-zinc-950 placeholder:text-zinc-400 shadow-[0_1px_2px_rgba(0,0,0,0.03)] transition-all focus:border-indigo-500 focus:outline-none focus:ring-4 focus:ring-indigo-500/12 dark:border-white/[0.1] dark:bg-white/[0.035] dark:text-zinc-100 dark:placeholder:text-zinc-500 dark:focus:border-indigo-400/80 dark:focus:bg-white/[0.05] dark:focus:ring-indigo-500/15"
                          />
                        </div>
                      </div>

                      <div>
                        <label
                          htmlFor="login-password"
                          className="mb-1.5 block text-xs font-medium text-zinc-700 dark:text-zinc-300"
                        >
                          密码
                        </label>
                        <div className="relative">
                          <KeyRound className="pointer-events-none absolute top-1/2 left-3.5 h-4 w-4 -translate-y-1/2 text-zinc-400 dark:text-zinc-500" />
                          <input
                            id="login-password"
                            name="password"
                            type={showPassword ? 'text' : 'password'}
                            required
                            autoComplete="current-password"
                            value={password}
                            onChange={(e) => setPassword(e.target.value)}
                            placeholder="输入登录密码"
                            className="h-11 w-full rounded-xl border border-zinc-200/90 bg-white pr-11 pl-10 text-sm text-zinc-950 placeholder:text-zinc-400 shadow-[0_1px_2px_rgba(0,0,0,0.03)] transition-all focus:border-indigo-500 focus:outline-none focus:ring-4 focus:ring-indigo-500/12 dark:border-white/[0.1] dark:bg-white/[0.035] dark:text-zinc-100 dark:placeholder:text-zinc-500 dark:focus:border-indigo-400/80 dark:focus:bg-white/[0.05] dark:focus:ring-indigo-500/15"
                          />
                          <button
                            type="button"
                            onClick={() => setShowPassword((v) => !v)}
                            aria-label={showPassword ? '隐藏密码' : '显示密码'}
                            className="absolute top-1/2 right-2.5 -translate-y-1/2 rounded-lg p-1.5 text-zinc-400 transition-colors hover:bg-zinc-100 hover:text-zinc-700 dark:text-zinc-500 dark:hover:bg-white/[0.07] dark:hover:text-zinc-200 cursor-pointer"
                          >
                            {showPassword ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />}
                          </button>
                        </div>
                      </div>

                      {alertText && (
                        <div
                          role="alert"
                          className="flex items-start gap-2 rounded-xl border border-rose-500/25 bg-rose-500/10 px-3.5 py-2.5 text-xs font-medium text-rose-700 dark:text-rose-300"
                        >
                          <AlertCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
                          <span>{alertText}</span>
                        </div>
                      )}

                      <Button
                        type="submit"
                        loading={busy}
                        className="group mt-1 h-11 w-full rounded-xl text-[13.5px] font-semibold"
                      >
                        {!busy && <Lock className="h-3.5 w-3.5 opacity-85" />}
                        <span>{busy ? '正在验证身份…' : '登录工作台'}</span>
                        {!busy && (
                          <ArrowRight className="h-3.5 w-3.5 transition-transform duration-150 group-hover:translate-x-0.5" />
                        )}
                      </Button>
                    </form>
                  )}

                  {/* Bottom card security footnote */}
                  <div className="mt-6 flex items-center justify-center gap-2 border-t border-zinc-200/70 pt-4 text-[11px] text-zinc-400 dark:border-white/[0.06] dark:text-zinc-500">
                    <ShieldCheck className="h-3.5 w-3.5 text-emerald-500/80" />
                    <span>HttpOnly 安全会话 · CSP 隔离沙箱邮件预览</span>
                  </div>
                </div>
              </div>
            </div>
          </div>

          {/* RIGHT AMBIENT TELEMETRY COLUMN (XL+) */}
          <div className="hidden flex-col items-start gap-4 pl-3 xl:flex">
            {/* Architecture Stack Card */}
            <div className="w-full max-w-[330px] rounded-2xl border border-zinc-200/80 bg-white/70 p-4.5 shadow-[0_8px_32px_-12px_rgba(15,23,42,0.08)] backdrop-blur-xl dark:border-white/[0.08] dark:bg-[#0c0e15]/68 dark:shadow-[0_16px_40px_-14px_rgba(0,0,0,0.6),inset_0_1px_0_rgba(255,255,255,0.04)]">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2 text-xs font-semibold text-zinc-900 dark:text-zinc-100">
                  <span className="flex h-7 w-7 items-center justify-center rounded-lg bg-emerald-500/12 text-emerald-600 dark:text-emerald-400">
                    <Server className="h-3.5 w-3.5" />
                  </span>
                  轻量化双核隔离架构
                </div>
                <span className="h-2 w-2 rounded-full bg-emerald-500 shadow-[0_0_8px_rgba(16,185,129,0.7)]" />
              </div>
              <div className="mt-3 space-y-2">
                <div className="flex items-center justify-between rounded-lg border border-zinc-200/75 bg-zinc-50/85 px-3 py-2 dark:border-white/[0.06] dark:bg-white/[0.025]">
                  <div className="flex items-center gap-2 text-[11px] font-medium text-zinc-700 dark:text-zinc-200">
                    <Server className="h-3.5 w-3.5 text-indigo-500" />
                    <span>Stalwart Mail Core</span>
                  </div>
                  <span className="font-mono text-[10px] text-zinc-400">SMTP / JMAP</span>
                </div>
                <div className="flex items-center justify-between rounded-lg border border-zinc-200/75 bg-zinc-50/85 px-3 py-2 dark:border-white/[0.06] dark:bg-white/[0.025]">
                  <div className="flex items-center gap-2 text-[11px] font-medium text-zinc-700 dark:text-zinc-200">
                    <Database className="h-3.5 w-3.5 text-sky-500" />
                    <span>PostgreSQL 17</span>
                  </div>
                  <span className="font-mono text-[10px] text-zinc-400">FTS / Audit</span>
                </div>
              </div>
            </div>

            {/* Open API & Rules Card */}
            <div className="w-full max-w-[300px] rounded-2xl border border-zinc-200/80 bg-white/65 p-4.5 shadow-[0_8px_32px_-12px_rgba(15,23,42,0.08)] backdrop-blur-xl dark:border-white/[0.08] dark:bg-[#0c0e15]/64 dark:shadow-[0_16px_40px_-14px_rgba(0,0,0,0.6),inset_0_1px_0_rgba(255,255,255,0.04)]">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2 text-xs font-semibold text-zinc-900 dark:text-zinc-100">
                  <span className="flex h-7 w-7 items-center justify-center rounded-lg bg-violet-500/12 text-violet-600 dark:text-violet-400">
                    <Webhook className="h-3.5 w-3.5" />
                  </span>
                  开放集成与智能分拣
                </div>
              </div>
              <p className="mt-2.5 text-[11.5px] leading-relaxed text-zinc-500 dark:text-zinc-400">
                细粒度 Scoped API Key、HMAC 签名 Webhook 推送及入站自动过滤规则引擎。
              </p>
              <div className="mt-3 flex flex-wrap gap-1.5 font-mono text-[10px]">
                <span className="rounded-md border border-zinc-200/80 bg-zinc-100/80 px-2 py-0.5 text-zinc-600 dark:border-white/[0.08] dark:bg-white/[0.04] dark:text-zinc-300">
                  /open/v1
                </span>
                <span className="rounded-md border border-zinc-200/80 bg-zinc-100/80 px-2 py-0.5 text-zinc-600 dark:border-white/[0.08] dark:bg-white/[0.04] dark:text-zinc-300">
                  HMAC-SHA256
                </span>
                <span className="rounded-md border border-zinc-200/80 bg-zinc-100/80 px-2 py-0.5 text-zinc-600 dark:border-white/[0.08] dark:bg-white/[0.04] dark:text-zinc-300">
                  JSONL Sync
                </span>
              </div>
            </div>
          </div>
        </div>

        {/* COMPACT CAPABILITY STRIP FOR TABLET / LAPTOP (< XL) */}
        <div className="mt-7 grid w-full max-w-[780px] gap-3 sm:grid-cols-3 xl:hidden">
          {[
            {
              icon: Globe,
              tone: 'text-indigo-600 bg-indigo-500/10 dark:text-indigo-400',
              title: '多域名与自动 DKIM',
              desc: 'MX / SPF / DKIM / DMARC 实时巡检',
            },
            {
              icon: Search,
              tone: 'text-sky-600 bg-sky-500/10 dark:text-sky-400',
              title: '跨邮箱全文秒搜',
              desc: '中文正文、主题与附件名毫秒检索',
            },
            {
              icon: ShieldCheck,
              tone: 'text-emerald-600 bg-emerald-500/10 dark:text-emerald-400',
              title: 'Stalwart + PG-17',
              desc: '安全沙箱预览、隔离审计与 Open API',
            },
          ].map((item) => {
            const Icon = item.icon
            return (
              <div
                key={item.title}
                className="flex items-start gap-2.5 rounded-xl border border-zinc-200/80 bg-white/70 px-3.5 py-3 backdrop-blur-md dark:border-white/[0.07] dark:bg-[#0c0e15]/65"
              >
                <span className={cn('mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded-lg', item.tone)}>
                  <Icon className="h-3.5 w-3.5" />
                </span>
                <div className="min-w-0">
                  <p className="text-xs font-semibold text-zinc-900 dark:text-zinc-100">{item.title}</p>
                  <p className="mt-0.5 text-[11px] leading-snug text-zinc-500 dark:text-zinc-400">{item.desc}</p>
                </div>
              </div>
            )
          })}
        </div>
      </main>

      {/* ================= BOTTOM STRUCTURAL FOOTER STRIP ================= */}
      <footer className="relative z-20 flex w-full shrink-0 flex-wrap items-center justify-between gap-3 border-t border-zinc-200/70 bg-white/60 px-5 py-3.5 text-[11px] text-zinc-500 backdrop-blur-xl sm:px-8 lg:px-10 dark:border-white/[0.06] dark:bg-[#07080d]/60 dark:text-zinc-500">
        <div className="flex items-center gap-2 font-medium text-zinc-600 dark:text-zinc-400">
          <span>Mail Comprehensive Management System</span>
        </div>

        <div className="hidden items-center gap-3 md:flex">
          <span>多域名托管</span>
          <span className="text-zinc-300 dark:text-zinc-700">·</span>
          <span>隔离区审计</span>
          <span className="text-zinc-300 dark:text-zinc-700">·</span>
          <span>发信中继路由</span>
          <span className="text-zinc-300 dark:text-zinc-700">·</span>
          <span>Open API &amp; Webhook</span>
        </div>

        <div className="flex items-center gap-1.5 font-mono text-[10.5px] text-zinc-500 dark:text-zinc-400">
          <span className="h-1.5 w-1.5 rounded-full bg-indigo-500" />
          <span>Stalwart · PostgreSQL 17</span>
        </div>
      </footer>
    </div>
  )
}
