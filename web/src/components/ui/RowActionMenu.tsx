import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { ChevronDown, type LucideIcon } from 'lucide-react'
import { Button } from './Button'

interface Action { label: string; icon: LucideIcon; run: () => void; count?: number; danger?: boolean }

export function RowActionMenu({ actions }: { actions: Action[] }) {
  const trigger = useRef<HTMLButtonElement>(null)
  const menu = useRef<HTMLDivElement>(null)
  const [open, setOpen] = useState(false)
  const [position, setPosition] = useState({ left: 0, top: 0 })
  useLayoutEffect(() => {
    if (!open || !trigger.current || !menu.current) return
    const rect = trigger.current.getBoundingClientRect()
    const { width, height } = menu.current.getBoundingClientRect()
    setPosition({ left: Math.max(4, Math.min(rect.right - width, window.innerWidth - width - 4)),
      top: rect.bottom + height + 4 > window.innerHeight ? Math.max(4, rect.top - height - 4) : rect.bottom + 4 })
    menu.current.querySelector('button')?.focus({ preventScroll: true })
  }, [open])
  useEffect(() => {
    if (!open) return
    const close = () => setOpen(false)
    const outside = (event: MouseEvent) => {
      const node = event.target as Node
      if (!menu.current?.contains(node) && !trigger.current?.contains(node)) close()
    }
    const onScroll = (event: Event) => {
      if (event.target instanceof Node && menu.current?.contains(event.target)) return
      close()
    }
    const escape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return
      close()
      trigger.current?.focus()
    }
    document.addEventListener('keydown', escape)
    document.addEventListener('mousedown', outside)
    document.addEventListener('click', outside)
    window.addEventListener('scroll', onScroll, true)
    window.addEventListener('resize', close)
    return () => {
      document.removeEventListener('keydown', escape)
      document.removeEventListener('mousedown', outside)
      document.removeEventListener('click', outside)
      window.removeEventListener('scroll', onScroll, true)
      window.removeEventListener('resize', close)
    }
  }, [open])
  return <>
    <Button ref={trigger} size="xs" variant="outline" aria-haspopup="menu" aria-expanded={open}
      onClick={() => setOpen(v => !v)}>管理 <ChevronDown size={12} /></Button>
    {open && createPortal(<div role="menu" aria-label="邮箱管理" ref={menu} style={position}
      onBlur={e => { if (!e.currentTarget.contains(e.relatedTarget) && e.relatedTarget !== trigger.current) setOpen(false) }}
      onKeyDown={e => {
        if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return
        e.preventDefault()
        const items = Array.from(e.currentTarget.querySelectorAll('button'))
        const index = items.indexOf(document.activeElement as HTMLButtonElement)
        items[(index + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length]?.focus()
      }} className="fixed z-50 w-44 max-h-[95vh] overflow-auto rounded-xl border border-zinc-200/80 bg-white p-1 shadow-lg dark:border-white/[0.08] dark:bg-[#15171c]">
      {actions.map(({ label, icon: Icon, count, danger, run }) => <div key={label} className={danger ? 'mt-1 border-t border-zinc-200/80 pt-1 dark:border-white/[0.08]' : ''}>
        <button type="button" role="menuitem" className={`flex w-full items-center gap-2 rounded-lg px-2.5 py-2 text-xs hover:bg-zinc-100 focus-visible:bg-zinc-100 dark:hover:bg-white/[0.06] dark:focus-visible:bg-white/[0.06] ${danger ? 'text-rose-600 dark:text-rose-400' : ''}`}
          onClick={() => { setOpen(false); trigger.current?.focus(); run() }}><Icon size={14} />{label}
          {!!count && <span className="ml-auto rounded bg-zinc-100 px-1.5 tabular-nums dark:bg-white/10">{count}</span>}
        </button>
      </div>)}
    </div>, document.body)}
  </>
}
