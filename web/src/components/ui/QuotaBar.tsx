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
    ? 'bg-sky-500'
    : pct >= 90
      ? 'bg-rose-500'
      : pct >= 70
        ? 'bg-amber-500'
        : 'bg-emerald-500'

  const textColor = !hasLimit
    ? 'text-slate-600 dark:text-slate-300'
    : pct >= 90
      ? 'text-rose-600 dark:text-rose-400 font-semibold'
      : pct >= 70
        ? 'text-amber-600 dark:text-amber-400 font-semibold'
        : 'text-slate-700 dark:text-slate-200'

  return (
    <div className={cn('min-w-[120px]', className)}>
      <div className="flex items-baseline justify-between gap-2 text-[11px] tabular-nums">
        <span className={textColor}>{formatBytes(usedBytes)}</span>
        <span className="text-slate-400">
          {hasLimit ? `/ ${formatBytes(quotaBytes)}` : '不限额'}
        </span>
      </div>
      <div
        className={cn(
          'mt-1 w-full overflow-hidden rounded-full bg-slate-200/80 dark:bg-slate-800',
          compact ? 'h-1.5' : 'h-2',
        )}
      >
        <div
          className={cn('h-full rounded-full transition-all duration-300', barColor)}
          style={{ width: hasLimit ? `${Math.max(pct, usedBytes > 0 ? 3 : 0)}%` : usedBytes > 0 ? '14%' : '0%' }}
        />
      </div>
      {!compact && hasLimit && (
        <div className="mt-0.5 text-right text-[10px] text-slate-400 tabular-nums">{pct.toFixed(1)}%</div>
      )}
    </div>
  )
}
