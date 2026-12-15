import type { ReactNode } from 'react'
import { cn } from '../../lib/cn'
import { Button } from './Button'

export function QueryError({ query }: { query: { error: Error; refetch: () => Promise<unknown> } }) {
  return (
    <div role="alert" className="m-4 flex items-center justify-between gap-3 rounded-lg border border-rose-500/25 bg-rose-500/10 p-4 text-sm text-rose-800 dark:text-rose-300">
      <span className="break-words">加载失败：{query.error.message}</span>
      <Button size="sm" variant="outline" onClick={() => void query.refetch()}>重试</Button>
    </div>
  )
}

export function Skeleton({ className }: { className?: string }) {
  return (
    <div
      className={cn('animate-pulse rounded-lg bg-zinc-200/75 dark:bg-white/[0.06]', className)}
      aria-hidden="true"
    />
  )
}

export function EmptyState({
  icon,
  title,
  description,
  action,
  className,
}: {
  icon: ReactNode
  title: string
  description?: string
  action?: ReactNode
  className?: string
}) {
  return (
    <div
      className={cn(
        'flex flex-col items-center justify-center px-6 py-12 text-center',
        className,
      )}
    >
      <div className="mb-3.5 flex h-12 w-12 items-center justify-center rounded-2xl border border-zinc-200/90 bg-zinc-50 text-zinc-400 shadow-[0_1px_2px_rgba(9,9,11,0.03)] dark:border-white/[0.08] dark:bg-white/[0.03] dark:text-zinc-500">
        {icon}
      </div>
      <p className="text-sm font-semibold tracking-tight text-zinc-900 dark:text-zinc-100">{title}</p>
      {description && (
        <p className="mt-1.5 max-w-sm text-xs leading-relaxed text-zinc-500 dark:text-zinc-400">
          {description}
        </p>
      )}
      {action && <div className="mt-4">{action}</div>}
    </div>
  )
}
