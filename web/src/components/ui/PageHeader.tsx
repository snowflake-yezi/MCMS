import type { ReactNode } from 'react'
import { cn } from '../../lib/cn'

interface PageHeaderProps {
  title: string
  badge?: ReactNode
  description?: ReactNode
  actions?: ReactNode
  glow?: 'indigo' | 'emerald' | 'amber' | 'violet'
  className?: string
}

const glowTone = {
  indigo: 'bg-indigo-500/10 dark:bg-indigo-500/15',
  emerald: 'bg-emerald-500/10 dark:bg-emerald-500/14',
  amber: 'bg-amber-500/10 dark:bg-amber-500/14',
  violet: 'bg-violet-500/10 dark:bg-violet-500/15',
}

export function PageHeader({
  title,
  badge,
  description,
  actions,
  glow = 'indigo',
  className,
}: PageHeaderProps) {
  return (
    <div
      className={cn(
        'relative overflow-hidden rounded-2xl border border-zinc-200/85 bg-white px-5 py-4 shadow-[0_1px_2px_rgba(9,9,11,0.04)]',
        'dark:border-white/[0.08] dark:bg-[#0d0f14] dark:shadow-[inset_0_1px_0_rgba(255,255,255,0.04)]',
        className,
      )}
    >
      <div
        className={cn(
          'pointer-events-none absolute -top-20 -right-10 h-44 w-64 rounded-full blur-3xl',
          glowTone[glow],
        )}
        aria-hidden="true"
      />
      <div className="relative flex flex-wrap items-center justify-between gap-4">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2.5">
            <h1 className="text-lg font-bold tracking-tight text-zinc-950 dark:text-white">
              {title}
            </h1>
            {badge}
          </div>
          {description && (
            <div className="mt-1 flex flex-wrap items-center gap-2 text-xs text-zinc-500 dark:text-zinc-400">
              {description}
            </div>
          )}
        </div>
        {actions && <div className="flex flex-wrap items-center gap-2">{actions}</div>}
      </div>
    </div>
  )
}
