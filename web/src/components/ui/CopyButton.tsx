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
  iconOnly?: boolean
}

export function CopyButton({ value, label = '复制', toastLabel, className, iconOnly }: CopyButtonProps) {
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
      title={copied ? '已复制' : label}
      aria-label={label}
      className={cn(
        'inline-flex items-center gap-1 rounded-md border border-transparent text-xs font-medium transition-colors cursor-pointer',
        iconOnly
          ? 'h-7 w-7 justify-center text-slate-400 hover:bg-slate-100 hover:text-slate-700 dark:hover:bg-slate-800 dark:hover:text-slate-200'
          : 'h-7 px-2 text-slate-500 hover:border-slate-200 hover:bg-slate-50 hover:text-slate-800 dark:text-slate-400 dark:hover:border-slate-700 dark:hover:bg-slate-800 dark:hover:text-slate-100',
        copied && 'text-emerald-600 dark:text-emerald-400',
        className,
      )}
    >
      {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
      {!iconOnly && <span>{copied ? '已复制' : label}</span>}
    </button>
  )
}
