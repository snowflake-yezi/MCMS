export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  let value = bytes
  let idx = 0
  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024
    idx++
  }
  return `${value >= 100 || idx === 0 ? Math.round(value) : value.toFixed(1)} ${units[idx]}`
}

export function formatRelativeTime(iso?: string | null): string {
  if (!iso) return '—'
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return '—'
  const now = new Date()
  const diffSec = Math.floor((now.getTime() - date.getTime()) / 1000)
  if (diffSec < 45 && diffSec >= -60) return '刚刚'
  if (diffSec < 3600 && diffSec >= 0) return `${Math.floor(diffSec / 60)} 分钟前`

  const pad = (n: number) => String(n).padStart(2, '0')
  const hhmm = `${pad(date.getHours())}:${pad(date.getMinutes())}`
  const isSameDay =
    date.getFullYear() === now.getFullYear() &&
    date.getMonth() === now.getMonth() &&
    date.getDate() === now.getDate()
  if (isSameDay) return hhmm

  const yesterday = new Date(now)
  yesterday.setDate(now.getDate() - 1)
  const isYesterday =
    date.getFullYear() === yesterday.getFullYear() &&
    date.getMonth() === yesterday.getMonth() &&
    date.getDate() === yesterday.getDate()
  if (isYesterday) return `昨天 ${hhmm}`

  if (date.getFullYear() === now.getFullYear()) {
    return `${pad(date.getMonth() + 1)}-${pad(date.getDate())}`
  }
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`
}

export function formatFullDateTime(iso?: string | null): string {
  if (!iso) return '—'
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return '—'
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`
}

export const formatFullTime = formatFullDateTime

export function parseSender(raw: string): { name: string; email: string } {
  const trimmed = (raw || '').trim()
  const match = trimmed.match(/^"?([^"<]+?)"?\s*<([^>]+)>$/)
  if (match) {
    return { name: match[1].trim(), email: match[2].trim() }
  }
  const emailOnly = trimmed.replace(/^<|>$/g, '')
  const local = emailOnly.split('@')[0] || emailOnly
  return { name: local || '未知发件人', email: emailOnly }
}

const avatarPalettes = [
  'bg-indigo-500/12 text-indigo-700 ring-1 ring-indigo-500/20 dark:bg-indigo-500/20 dark:text-indigo-300 dark:ring-indigo-400/25',
  'bg-emerald-500/12 text-emerald-700 ring-1 ring-emerald-500/20 dark:bg-emerald-500/20 dark:text-emerald-300 dark:ring-emerald-400/25',
  'bg-violet-500/12 text-violet-700 ring-1 ring-violet-500/20 dark:bg-violet-500/20 dark:text-violet-300 dark:ring-violet-400/25',
  'bg-amber-500/12 text-amber-700 ring-1 ring-amber-500/20 dark:bg-amber-500/20 dark:text-amber-300 dark:ring-amber-400/25',
  'bg-sky-500/12 text-sky-700 ring-1 ring-sky-500/20 dark:bg-sky-500/20 dark:text-sky-300 dark:ring-sky-400/25',
  'bg-rose-500/12 text-rose-700 ring-1 ring-rose-500/20 dark:bg-rose-500/20 dark:text-rose-300 dark:ring-rose-400/25',
  'bg-cyan-500/12 text-cyan-700 ring-1 ring-cyan-500/20 dark:bg-cyan-500/20 dark:text-cyan-300 dark:ring-cyan-400/25',
]

export function avatarStyle(seed: string): string {
  let hash = 0
  for (let i = 0; i < seed.length; i++) {
    hash = (hash * 31 + seed.charCodeAt(i)) | 0
  }
  return avatarPalettes[Math.abs(hash) % avatarPalettes.length]
}

export function avatarInitial(raw: string): string {
  const { name, email } = parseSender(raw)
  const source = name || email || '?'
  const first = Array.from(source.trim())[0] || '?'
  return first.toUpperCase()
}

export function evaluatePasswordStrength(password: string): {
  score: number
  label: string
  colorClass: string
} {
  if (!password) return { score: 0, label: '未输入', colorClass: 'bg-zinc-200 dark:bg-white/[0.1]' }
  let score = 0
  if (password.length >= 12) score++
  if (password.length >= 18) score++
  if (/[a-z]/.test(password) && /[A-Z]/.test(password)) score++
  if (/\d/.test(password) && /[^A-Za-z0-9]/.test(password)) score++
  if (password.length < 12) {
    return { score: 1, label: '过短（需 12 位以上）', colorClass: 'bg-rose-500' }
  }
  if (score <= 2) return { score: 2, label: '中等', colorClass: 'bg-amber-500' }
  if (score === 3) return { score: 3, label: '较强', colorClass: 'bg-indigo-500' }
  return { score: 4, label: '高强度', colorClass: 'bg-emerald-500' }
}

export async function copyToClipboard(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    try {
      const textarea = document.createElement('textarea')
      textarea.value = text
      textarea.style.position = 'fixed'
      textarea.style.opacity = '0'
      document.body.appendChild(textarea)
      textarea.select()
      const ok = document.execCommand('copy')
      document.body.removeChild(textarea)
      return ok
    } catch {
      return false
    }
  }
}

export function generateSecurePassword(length = 24): string {
  const alphabet = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789-_!@#'
  const bytes = crypto.getRandomValues(new Uint8Array(length))
  return Array.from(bytes, (b) => alphabet[b % alphabet.length]).join('')
}
