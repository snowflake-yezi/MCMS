import type { HTMLAttributes } from 'react'
import { cn } from '../../lib/cn'

export type BadgeVariant = 'neutral' | 'success' | 'warning' | 'danger' | 'info' | 'violet'

interface BadgeProps extends HTMLAttributes<HTMLSpanElement> {
  variant?: BadgeVariant
  dot?: boolean
}

const variants: Record<BadgeVariant, string> = {
  neutral:
    'bg-zinc-100/90 text-zinc-700 border-zinc-200/80 dark:bg-white/[0.06] dark:text-zinc-300 dark:border-white/[0.09]',
  success:
    'bg-emerald-500/10 text-emerald-700 border-emerald-500/25 dark:bg-emerald-500/12 dark:text-emerald-300 dark:border-emerald-500/25',
  warning:
    'bg-amber-500/10 text-amber-700 border-amber-500/25 dark:bg-amber-500/12 dark:text-amber-300 dark:border-amber-500/25',
  danger:
    'bg-rose-500/10 text-rose-700 border-rose-500/25 dark:bg-rose-500/12 dark:text-rose-300 dark:border-rose-500/25',
  info:
    'bg-indigo-500/10 text-indigo-700 border-indigo-500/25 dark:bg-indigo-500/15 dark:text-indigo-300 dark:border-indigo-400/25',
  violet:
    'bg-violet-500/10 text-violet-700 border-violet-500/25 dark:bg-violet-500/15 dark:text-violet-300 dark:border-violet-400/25',
}

const dotColors: Record<BadgeVariant, string> = {
  neutral: 'bg-zinc-400',
  success: 'bg-emerald-500 shadow-[0_0_6px_rgba(16,185,129,0.55)]',
  warning: 'bg-amber-500 shadow-[0_0_6px_rgba(245,158,11,0.5)]',
  danger: 'bg-rose-500 shadow-[0_0_6px_rgba(244,63,94,0.55)]',
  info: 'bg-indigo-500 shadow-[0_0_6px_rgba(99,102,241,0.55)]',
  violet: 'bg-violet-500 shadow-[0_0_6px_rgba(139,92,246,0.55)]',
}

export function Badge({ className, variant = 'neutral', dot, children, ...props }: BadgeProps) {
  return (
    <span
      className={cn(
        'inline-flex items-center gap-1.5 rounded-full border px-2 py-0.5 text-[11px] font-medium leading-4 whitespace-nowrap',
        variants[variant],
        className,
      )}
      {...props}
    >
      {dot && <span className={cn('h-1.5 w-1.5 rounded-full shrink-0', dotColors[variant])} />}
      {children}
    </span>
  )
}
