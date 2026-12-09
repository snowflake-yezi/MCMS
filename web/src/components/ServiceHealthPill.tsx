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
    ? 'bg-zinc-400'
    : status.isError || ready === false
      ? 'bg-rose-500 shadow-[0_0_6px_rgba(244,63,94,0.65)]'
      : 'bg-emerald-500 shadow-[0_0_6px_rgba(16,185,129,0.65)]'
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
          'inline-flex h-8 items-center gap-2 rounded-lg border px-2.5 text-xs font-medium transition-all cursor-pointer',
          'border-zinc-200/90 bg-white text-zinc-700 hover:border-zinc-300 hover:bg-zinc-50',
          'dark:border-white/[0.09] dark:bg-white/[0.03] dark:text-zinc-200 dark:hover:border-white/[0.16] dark:hover:bg-white/[0.07]',
        )}
      >
        <span className="relative flex h-2 w-2">
          {ready && (
            <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-emerald-400 opacity-60" />
          )}
          <span className={cn('relative inline-flex h-2 w-2 rounded-full', dotClass)} />
        </span>
        <span className="hidden sm:inline">{label}</span>
        <Activity className="h-3.5 w-3.5 text-zinc-400 sm:hidden" />
      </button>

      {open && (
        <div className="animate-mcms-scale-in absolute right-0 z-40 mt-2 w-72 rounded-2xl border border-zinc-200/90 bg-white/95 p-3.5 shadow-[0_20px_50px_-14px_rgba(0,0,0,0.2)] backdrop-blur-2xl dark:border-white/[0.1] dark:bg-[#101219]/95 dark:shadow-[0_24px_60px_-14px_rgba(0,0,0,0.8)]">
          <div className="mb-3 flex items-center justify-between">
            <div className="flex items-center gap-1.5 text-xs font-semibold text-zinc-900 dark:text-zinc-100">
              <Activity className="h-3.5 w-3.5 text-indigo-500" />
              基础设施实时探针
            </div>
            <button
              type="button"
              onClick={() => void status.refetch()}
              disabled={status.isFetching}
              className="inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] font-medium text-zinc-500 hover:bg-zinc-100 hover:text-zinc-900 dark:text-zinc-400 dark:hover:bg-white/[0.07] dark:hover:text-zinc-200 cursor-pointer"
            >
              <RefreshCw className={cn('h-3 w-3', status.isFetching && 'animate-spin')} />
              刷新
            </button>
          </div>
          {status.isError ? (
            <p className="rounded-xl border border-rose-500/20 bg-rose-500/10 px-3 py-2 text-xs text-rose-700 dark:text-rose-300">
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
                    className="flex items-center justify-between rounded-xl border border-zinc-200/75 bg-zinc-50/80 px-3 py-2.5 dark:border-white/[0.06] dark:bg-white/[0.025]"
                  >
                    <div className="flex items-center gap-2 text-xs font-medium text-zinc-700 dark:text-zinc-200">
                      <Icon className="h-3.5 w-3.5 text-zinc-400 dark:text-zinc-500" />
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
