import { useState } from 'react'
import { Check, Copy } from 'lucide-react'
import { cn } from '../../lib/cn'
import { copyToClipboard } from '../../lib/format'
import { useToast } from './Toast'

interface CopyButtonProps {
  value: string
  label?: string
  toastLabel?: string
  className?: string
  disabledReason?: string
  iconOnly?: boolean
}

export function CopyButton({ value, label = '复制', toastLabel, className, iconOnly, disabledReason }: CopyButtonProps) {
  const [copied, setCopied] = useState(false)
  const toast = useToast()

  async function handleCopy() {
    const ok = await copyToClipboard(value)
    if (ok) {
      setCopied(true)
      if (toastLabel) toast.success(`已复制${toastLabel}`)
      window.setTimeout(() => setCopied(false), 1500)
    } else {
      toast.error('复制失败', '浏览器限制了剪贴板权限，请手动复制')
    }
  }

  return (
    <button
      type="button"
      onClick={(e) => {
        e.stopPropagation()
        void handleCopy()
      }}
      disabled={!!disabledReason}
      title={disabledReason || (copied ? '已复制' : label)}
      aria-label={disabledReason || label}
      className={cn(
        'inline-flex items-center gap-1 rounded-md border border-transparent text-xs font-medium transition-colors cursor-pointer disabled:cursor-not-allowed disabled:opacity-50',
        iconOnly
          ? 'h-7 w-7 justify-center text-zinc-400 hover:bg-zinc-100 hover:text-zinc-800 dark:hover:bg-white/[0.07] dark:hover:text-zinc-200'
          : 'h-7 px-2 text-zinc-500 hover:border-zinc-200 hover:bg-zinc-50 hover:text-zinc-900 dark:text-zinc-400 dark:hover:border-white/[0.1] dark:hover:bg-white/[0.06] dark:hover:text-zinc-100',
        copied && 'text-emerald-600 dark:text-emerald-400',
        className,
      )}
    >
      {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
      {!iconOnly && <span>{copied ? '已复制' : label}</span>}
    </button>
  )
}
