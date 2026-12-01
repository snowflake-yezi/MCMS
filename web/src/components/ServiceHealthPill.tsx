import { useEffect, useRef, useState } from 'react'
import { Activity, Database, RefreshCw, Server } from 'lucide-react'
import { useServiceStatus } from '../api/queries'
import type { ComponentState } from '../api/types'
import { cn } from '../lib/cn'
import { Badge } from './ui/Badge'

const stateMeta: Record<ComponentState, { label: string; variant: 'success' | 'warning' | 'danger' }> = {
  ready: { label: '运行正常', variant: 'success' },
  unconfigured: { label: '未配置', variant: 'warning' },
  unavailable: { label: '连接异常', variant: 'danger' },
}

export function ServiceHealthPill() {
  const [open, setOpen] = useState(false)
  const ref = useRef<HTMLDivElement>(null)
  const status = useServiceStatus(true)

  useEffect(() => {
    if (!open) return
    const onOutside = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false)
    }
    window.addEventListener('mousedown', onOutside)
    return () => window.removeEventListener('mousedown', onOutside)
  }, [open])

  const ready = status.data?.ready
  const loading = status.isPending
  const dotClass = loading
    ? 'bg-slate-400'
    : status.isError || ready === false
      ? 'bg-rose-500'
      : 'bg-emerald-500'
  const label = loading
    ? '检测中'
    : status.isError
      ? '探针异常'
      : ready
        ? '核心服务正常'
        : '存在异常依赖'

  return (
    <div ref={ref} className="relative">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        className={cn(
          'inline-flex h-8 items-center gap-2 rounded-lg border px-2.5 text-xs font-medium transition-colors cursor-pointer',
          'border-slate-200 bg-white text-slate-700 hover:bg-slate-50',
          'dark:border-slate-700/80 dark:bg-slate-900 dark:text-slate-200 dark:hover:bg-slate-800',
        )}
      >
        <span className="relative flex h-2 w-2">
          {ready && (
            <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-emerald-400 opacity-60" />
          )}
          <span className={cn('relative inline-flex h-2 w-2 rounded-full', dotClass)} />
        </span>
        <span className="hidden sm:inline">{label}</span>
        <Activity className="h-3.5 w-3.5 text-slate-400 sm:hidden" />
      </button>

      {open && (
        <div className="absolute right-0 mt-2 w-72 rounded-xl border border-slate-200 bg-white p-3.5 shadow-xl dark:border-slate-700/80 dark:bg-[#111827] z-40">
          <div className="mb-3 flex items-center justify-between">
            <div className="flex items-center gap-1.5 text-xs font-semibold text-slate-900 dark:text-slate-100">
              <Activity className="h-3.5 w-3.5 text-blue-500" />
              基础设施实时探针
            </div>
            <button
              type="button"
              onClick={() => void status.refetch()}
              disabled={status.isFetching}
              className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] font-medium text-slate-500 hover:bg-slate-100 hover:text-slate-800 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-slate-200 cursor-pointer"
            >
              <RefreshCw className={cn('h-3 w-3', status.isFetching && 'animate-spin')} />
              刷新
            </button>
          </div>
          {status.isError ? (
            <p className="rounded-lg bg-rose-50 px-3 py-2 text-xs text-rose-700 dark:bg-rose-500/15 dark:text-rose-300">
              无法连接控制面状态探针。
            </p>
          ) : (
            <div className="space-y-2">
              {(
                [
                  ['postgres', 'PostgreSQL 索引库', Database],
                  ['stalwart', 'Stalwart 邮件内核', Server],
                ] as const
              ).map(([key, name, Icon]) => {
                const state = status.data?.components?.[key] ?? 'unconfigured'
                const meta = stateMeta[state] ?? stateMeta.unavailable
                return (
                  <div
                    key={key}
                    className="flex items-center justify-between rounded-lg border border-slate-100 bg-slate-50/70 px-3 py-2 dark:border-slate-800 dark:bg-slate-900/60"
                  >
                    <div className="flex items-center gap-2 text-xs font-medium text-slate-700 dark:text-slate-200">
                      <Icon className="h-3.5 w-3.5 text-slate-400" />
                      {name}
                    </div>
                    <Badge variant={meta.variant} dot>
                      {meta.label}
                    </Badge>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      )}
    </div>
  )
}
