import type { DayVolume } from '../../api/types'
import { cn } from '../../lib/cn'

interface TrafficChartProps {
  data: DayVolume[]
  className?: string
}

export function TrafficChart({ data, className }: TrafficChartProps) {
  const max = Math.max(...data.map((d) => d.count), 1)
  const total = data.reduce((acc, d) => acc + d.count, 0)

  return (
    <div className={cn('flex flex-col', className)}>
      <div className="flex h-36 items-end gap-2 pt-3">
        {data.map((bucket) => {
          const ratio = bucket.count / max
          const barPct = bucket.count === 0 ? 4 : Math.max(12, Math.round(ratio * 100))
          const label = bucket.date.slice(5)
          return (
            <div key={bucket.date} className="group flex h-full flex-1 flex-col items-center justify-end gap-1.5">
              <span className="text-[11px] font-semibold text-slate-600 tabular-nums opacity-80 transition-opacity group-hover:opacity-100 dark:text-slate-300">
                {bucket.count}
              </span>
              <div className="relative flex w-full flex-1 items-end justify-center rounded-md bg-slate-100/70 px-1 pt-2 dark:bg-slate-800/40">
                <div
                  className={cn(
                    'w-full max-w-[34px] rounded-t-md transition-all duration-300',
                    bucket.count > 0
                      ? 'bg-gradient-to-t from-blue-600 to-cyan-400 group-hover:from-blue-500 group-hover:to-cyan-300 shadow-xs'
                      : 'bg-slate-200 dark:bg-slate-700/70',
                  )}
                  style={{ height: `${barPct}%` }}
                  title={`${bucket.date}: ${bucket.count} 封入站邮件`}
                />
              </div>
              <span className="font-mono text-[10px] text-slate-400 tabular-nums">{label}</span>
            </div>
          )
        })}
      </div>
      <div className="mt-3 flex items-center justify-between border-t border-slate-100 pt-2.5 text-[11px] text-slate-500 dark:border-slate-800 dark:text-slate-400">
        <span>近 {data.length} 日入站邮件趋势（UTC）</span>
        <span className="font-semibold text-slate-700 tabular-nums dark:text-slate-200">
          合计 {total} 封
        </span>
      </div>
    </div>
  )
}
