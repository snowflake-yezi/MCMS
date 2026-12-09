import { cn } from '../../lib/cn'
import { formatBytes } from '../../lib/format'

interface QuotaBarProps {
  usedBytes: number
  quotaBytes: number
  compact?: boolean
  className?: string
}

export function QuotaBar({ usedBytes, quotaBytes, compact = false, className }: QuotaBarProps) {
  const hasLimit = quotaBytes > 0
  const pct = hasLimit ? Math.min(100, Math.round((usedBytes / quotaBytes) * 1000) / 10) : 0
  const barColor = !hasLimit
    ? 'bg-gradient-to-r from-indigo-500 to-sky-400'
    : pct >= 90
      ? 'bg-gradient-to-r from-rose-500 to-rose-400'
      : pct >= 70
        ? 'bg-gradient-to-r from-amber-500 to-amber-400'
        : 'bg-gradient-to-r from-emerald-500 to-teal-400'

  const textColor = !hasLimit
    ? 'text-zinc-700 dark:text-zinc-300'
    : pct >= 90
      ? 'text-rose-600 dark:text-rose-400 font-semibold'
      : pct >= 70
        ? 'text-amber-600 dark:text-amber-400 font-semibold'
        : 'text-zinc-700 dark:text-zinc-200'

  return (
    <div className={cn('min-w-[120px]', className)}>
      <div className="flex items-baseline justify-between gap-2 text-[11px] tabular-nums">
        <span className={cn('font-medium', textColor)}>{formatBytes(usedBytes)}</span>
        <span className="text-zinc-400 dark:text-zinc-500">
          {hasLimit ? `/ ${formatBytes(quotaBytes)}` : '不限额'}
        </span>
      </div>
      <div
        className={cn(
          'mt-1.5 w-full overflow-hidden rounded-full bg-zinc-200/80 dark:bg-white/[0.07]',
          compact ? 'h-1.5' : 'h-2',
        )}
      >
        <div
          className={cn('h-full rounded-full transition-all duration-300', barColor)}
          style={{ width: hasLimit ? `${Math.max(pct, usedBytes > 0 ? 3 : 0)}%` : usedBytes > 0 ? '14%' : '0%' }}
        />
      </div>
      {!compact && hasLimit && (
        <div className="mt-1 text-right font-mono text-[10px] text-zinc-400 tabular-nums">{pct.toFixed(1)}%</div>
      )}
    </div>
  )
}
