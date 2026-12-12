import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { Check, ChevronDown, Search } from 'lucide-react'
import { useMailboxes, useMailboxOptions } from '../../api/queries'
import type { MailboxItem } from '../../api/types'
import { cn } from '../../lib/cn'

interface Props {
  username: string
  value: string
  onChange: (address: string, box?: MailboxItem) => void
  label: string
  placeholder?: string
  clearLabel?: string
  domain?: string
  managed?: boolean
  disabled?: boolean
  knownMailbox?: MailboxItem
  onHydrate?: (box: MailboxItem) => void
}

export function MailboxPicker({ username, value, onChange, label, placeholder = '选择邮箱', clearLabel,
  domain, managed, disabled, knownMailbox, onHydrate }: Props) {
  const id = useId()
  const input = useRef<HTMLInputElement>(null)
  const menu = useRef<HTMLDivElement>(null)
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [term, setTerm] = useState('')
  const [active, setActive] = useState(-1)
  const [position, setPosition] = useState({ top: 0, left: 0, width: 0, maxHeight: 0 })
  const results = useMailboxOptions(username, open, { q: term, domain, managed })
  const boxes = results.data?.pages.flatMap(page => page.mailboxes) ?? []
  const current = boxes.find(b => b.address === value) ?? (knownMailbox?.address === value ? knownMailbox : undefined)
  const exact = useMailboxes(username, !!value && !current, { address: value, domain, managed, limit: 1 }, { refetchInterval: false })
  const selected = current ?? exact.data?.mailboxes?.find(b => b.address === value)
  const loading = results.isPending || query.trim() !== term
  const options: { address: string; box?: MailboxItem }[] = loading ? [] : boxes.map(box => ({ address: box.address, box }))
  if (clearLabel && !query) options.unshift({ address: '' })
  const more = !loading && results.hasNextPage
  const optionCount = options.length + Number(more)

  useEffect(() => { setActive(-1) }, [username, domain, managed])
  useEffect(() => { if (selected) onHydrate?.(selected) }, [selected, onHydrate])
  useEffect(() => {
    const timer = setTimeout(() => setTerm(query.trim()), 220)
    return () => clearTimeout(timer)
  }, [query])

  function close() {
    setOpen(false)
    setQuery('')
    setTerm('')
    setActive(-1)
  }

  // Drawers and tables clip overflowing menus. Anchor the portal to the field.
  useLayoutEffect(() => {
    if (!open) return
    function place() {
      const rect = input.current!.getBoundingClientRect()
      const below = window.innerHeight - rect.bottom
      const above = below < 220 && rect.top > below
      const maxHeight = Math.min(288, (above ? rect.top : below) - 12)
      const width = Math.min(Math.max(rect.width, 260), window.innerWidth - 16)
      setPosition({ left: Math.max(8, Math.min(rect.left, window.innerWidth - width - 8)), width, maxHeight,
        top: above ? rect.top - 4 : rect.bottom + 4 })
      if (menu.current) menu.current.style.transform = above ? 'translateY(-100%)' : ''
    }
    function outside(e: PointerEvent) {
      if (e.target !== input.current && !menu.current?.contains(e.target as Node)) close()
    }
    place()
    document.addEventListener('pointerdown', outside)
    window.addEventListener('resize', place)
    window.addEventListener('scroll', place, true)
    return () => {
      document.removeEventListener('pointerdown', outside)
      window.removeEventListener('resize', place)
      window.removeEventListener('scroll', place, true)
    }
  }, [open])
  useEffect(() => {
    if (active >= 0) document.getElementById(`${id}-${active}`)?.scrollIntoView?.({ block: 'nearest' })
  }, [active])

  function choose(i: number) {
    if (more && i === options.length) {
      if (!results.isFetchingNextPage) void results.fetchNextPage()
      return
    }
    const option = options[i]
    if (!option) return
    onChange(option.address, option.box)
    close()
  }

  return <div className="relative min-w-0 flex-1">
    <input ref={input} role="combobox" aria-label={label} aria-expanded={open} aria-autocomplete="list"
      aria-controls={open ? id : undefined} aria-activedescendant={open && active >= 0 && active < optionCount ? `${id}-${active}` : undefined}
      autoComplete="off" disabled={disabled} value={open ? query : selected?.address ?? value}
      placeholder={open ? '搜索邮箱、别名或描述' : clearLabel || placeholder}
      className="h-9 w-full truncate rounded-lg border border-zinc-200 bg-white pr-8 pl-3 font-mono text-xs text-zinc-900 outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/15 disabled:opacity-60 dark:border-white/10 dark:bg-[#101219] dark:text-zinc-100"
      onFocus={e => e.currentTarget.select()} onClick={() => setOpen(true)} onBlur={close}
      onChange={e => { setOpen(true); setQuery(e.target.value); setActive(-1) }}
      onKeyDown={e => {
        if (e.nativeEvent.isComposing) return
        if (e.key === 'Escape' && open) { e.preventDefault(); e.stopPropagation(); close(); return }
        if (e.key === 'Enter') {
          e.preventDefault()
          e.stopPropagation()
          if (!open) setOpen(true)
          else if (active >= 0) choose(active)
          else if (term.includes('@')) choose(options.findIndex(option => option.address.toLowerCase() === term.toLowerCase()))
          else if (term) choose(0)
        }
        if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
          e.preventDefault()
          e.stopPropagation()
          setOpen(true)
          if (optionCount) setActive(e.key === 'ArrowDown' ? (active + 1) % optionCount : active <= 0 ? optionCount - 1 : active - 1)
        }
      }} />
    {open ? <Search size={14} className="pointer-events-none absolute top-2.5 right-3 text-zinc-400" />
      : <ChevronDown size={14} className="pointer-events-none absolute top-2.5 right-3 text-zinc-400" />}
    {open && createPortal(<div ref={menu} id={id} role="listbox" aria-label={label} style={position}
      onMouseDown={e => e.preventDefault()}
      className="fixed z-[100] overflow-y-auto overscroll-contain rounded-lg border border-zinc-200 bg-white p-1 text-xs text-zinc-800 shadow-lg dark:border-white/10 dark:bg-[#171922] dark:text-zinc-100">
      {options.map(({ address, box }, i) => <div role="option" key={address} id={`${id}-${i}`} aria-selected={value === address}
        onClick={() => choose(i)}
        className={cn('flex cursor-pointer items-center gap-2 rounded-md px-2.5 py-2 hover:bg-indigo-500/10', active === i && 'bg-indigo-500/10 text-indigo-700 dark:text-indigo-300')}>
        <div className="min-w-0 flex-1"><div className="truncate font-mono" title={address}>{address || clearLabel}</div>
          {box?.description && <div className="mt-0.5 truncate text-zinc-500 dark:text-zinc-400">{box.description}</div>}
        </div>
        {address === value && <Check size={14} />}
      </div>)}
      {more && <button type="button" id={`${id}-${options.length}`} tabIndex={-1}
        className={cn('flex w-full items-center justify-center gap-1 rounded-md py-2 text-indigo-600 hover:bg-indigo-500/10 dark:text-indigo-300', active === options.length && 'bg-indigo-500/10')}
        disabled={results.isFetchingNextPage} onClick={() => choose(options.length)}>
        <ChevronDown size={14} />{results.isFetchingNextPage ? '加载中…' : '加载更多'}
      </button>}
      {(loading || results.isError || !boxes.length) && <div role="status" className="p-3 text-center text-zinc-500 dark:text-zinc-400">
        {loading ? '加载中…' : results.isError ? '无法加载邮箱' : '没有匹配的邮箱'}
      </div>}
    </div>, document.body)}
  </div>
}
