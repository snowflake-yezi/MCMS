import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from 'react'
import { AlertCircle, CheckCircle2, Info, X } from 'lucide-react'
import { cn } from '../../lib/cn'

type ToastKind = 'success' | 'error' | 'info'

interface ToastItem {
  id: number
  kind: ToastKind
  title: string
  description?: string
}

interface ToastContextValue {
  push: (kind: ToastKind, title: string, description?: string) => void
  success: (title: string, description?: string) => void
  error: (title: string, description?: string) => void
  info: (title: string, description?: string) => void
}

const ToastContext = createContext<ToastContextValue | null>(null)
let nextId = 1

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ToastItem[]>([])

  const timers = useRef(new Map<number, number>())
  useEffect(() => {
    const pending = timers.current
    return () => {
      for (const timer of pending.values()) window.clearTimeout(timer)
      pending.clear()
    }
  }, [])

  const dismiss = useCallback((id: number) => {
    window.clearTimeout(timers.current.get(id))
    timers.current.delete(id)
    setItems((prev) => prev.filter((item) => item.id !== id))
  }, [])

  const push = useCallback(
    (kind: ToastKind, title: string, description?: string) => {
      const id = nextId++
      setItems((prev) => [...prev.slice(-4), { id, kind, title, description }])
      timers.current.set(id, window.setTimeout(() => dismiss(id), kind === 'error' ? 5000 : 3200))
    },
    [dismiss],
  )

  const value: ToastContextValue = {
    push,
    success: (title, desc) => push('success', title, desc),
    error: (title, desc) => push('error', title, desc),
    info: (title, desc) => push('info', title, desc),
  }

  return (
    <ToastContext.Provider value={value}>
      {children}
      <div
        aria-live="polite"
        className="pointer-events-none fixed right-4 top-16 z-[60] flex w-full max-w-sm flex-col gap-2"
      >
        {items.map((item) => (
          <div
            key={item.id}
            className={cn(
              'animate-mcms-scale-in pointer-events-auto flex items-start gap-2.5 rounded-xl border px-3.5 py-3 shadow-[0_12px_36px_-10px_rgba(0,0,0,0.2)] backdrop-blur-xl transition-all',
              'border-zinc-200/90 bg-white/92 text-zinc-900 dark:border-white/[0.1] dark:bg-[#12141c]/92 dark:text-zinc-100',
            )}
          >
            {item.kind === 'success' && <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0 text-emerald-500" />}
            {item.kind === 'error' && <AlertCircle className="mt-0.5 h-4 w-4 shrink-0 text-rose-500" />}
            {item.kind === 'info' && <Info className="mt-0.5 h-4 w-4 shrink-0 text-indigo-500" />}
            <div className="min-w-0 flex-1">
              <p className="text-xs font-semibold leading-5">{item.title}</p>
              {item.description && (
                <p className="mt-0.5 text-xs leading-4 text-zinc-500 dark:text-zinc-400">
                  {item.description}
                </p>
              )}
            </div>
            <button
              type="button"
              onClick={() => dismiss(item.id)}
              className="rounded-md p-0.5 text-zinc-400 hover:bg-zinc-100 hover:text-zinc-700 dark:hover:bg-white/[0.07] dark:hover:text-zinc-200 cursor-pointer"
              aria-label="关闭通知"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          </div>
        ))}
      </div>
    </ToastContext.Provider>
  )
}

export function useToast() {
  const ctx = useContext(ToastContext)
  if (!ctx) throw new Error('useToast must be used within ToastProvider')
  return ctx
}
