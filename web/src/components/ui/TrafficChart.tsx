import type { DayVolume } from '../../api/types'
import { cn } from '../../lib/cn'

interface TrafficChartProps {
  data: DayVolume[]
  className?: string
}

export function TrafficChart({ data, className }: TrafficChartProps) {
  const max = Math.max(...data.map((d) => d.count), 1)
  const total = data.reduce((acc, d) => acc + d.count, 0)
  const peak = data.reduce((acc, d) => Math.max(acc, d.count), 0)

  return (
    <div className={cn('flex flex-col', className)}>
      <div className="relative flex h-40 items-end gap-2.5 pt-4">
        {/* Precision horizontal hairline guides */}
        <div className="pointer-events-none absolute inset-x-0 top-6 bottom-6 flex flex-col justify-between" aria-hidden="true">
          <div className="border-t border-dashed border-zinc-200/70 dark:border-white/[0.06]" />
          <div className="border-t border-dashed border-zinc-200/70 dark:border-white/[0.06]" />
          <div className="border-t border-zinc-200/80 dark:border-white/[0.08]" />
        </div>

        {data.map((bucket) => {
          const ratio = bucket.count / max
          const barPct = bucket.count === 0 ? 4 : Math.max(12, Math.round(ratio * 100))
          const label = bucket.date.slice(5)
          return (
            <div key={bucket.date} className="group relative z-10 flex h-full flex-1 flex-col items-center justify-end gap-1.5">
              <span className="font-mono text-[11px] font-semibold text-zinc-500 tabular-nums transition-colors group-hover:text-indigo-600 dark:text-zinc-400 dark:group-hover:text-indigo-300">
                {bucket.count}
              </span>
              <div className="relative flex w-full flex-1 items-end justify-center rounded-lg bg-zinc-100/60 px-1.5 pt-2 transition-colors group-hover:bg-indigo-500/[0.06] dark:bg-white/[0.025] dark:group-hover:bg-indigo-500/[0.08]">
                <div
                  className={cn(
                    'w-full max-w-[32px] rounded-t-md transition-all duration-300',
                    bucket.count > 0
                      ? 'bg-gradient-to-t from-indigo-600 via-indigo-500 to-sky-400 shadow-[0_0_16px_rgba(99,102,241,0.28)] group-hover:from-indigo-500 group-hover:to-cyan-300'
                      : 'bg-zinc-200/90 dark:bg-white/[0.08]',
                  )}
                  style={{ height: `${barPct}%` }}
                  title={`${bucket.date}: ${bucket.count} 封入站邮件`}
                />
              </div>
              <span className="font-mono text-[10px] text-zinc-400 tabular-nums dark:text-zinc-500">{label}</span>
            </div>
          )
        })}
      </div>
      <div className="mt-3.5 flex flex-wrap items-center justify-between gap-2 border-t border-zinc-100 pt-2.5 text-[11px] text-zinc-500 dark:border-white/[0.06] dark:text-zinc-400">
        <span>近 {data.length} 日入站邮件趋势（UTC）</span>
        <div className="flex items-center gap-3 tabular-nums">
          <span>
            峰值 <strong className="font-mono font-semibold text-zinc-800 dark:text-zinc-200">{peak}</strong>
          </span>
          <span className="text-zinc-300 dark:text-zinc-700">·</span>
          <span>
            合计 <strong className="font-mono font-semibold text-zinc-900 dark:text-white">{total}</strong> 封
          </span>
        </div>
      </div>
    </div>
  )
}
