import { useLayoutEffect, useMemo, useRef, useState } from 'react'
import { MAX_MAILBOX_BATCH } from '../api/mailboxBatch'
import type { NameSheet } from '../lib/mailboxImportFile'
import { detectHeader, generateNames, type ImportMode } from '../lib/mailboxNames'

const field = 'mt-1.5 h-9 w-full min-w-0 rounded-lg border border-zinc-200 bg-white px-2.5 font-normal outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20 aria-invalid:border-rose-500 dark:border-white/10 dark:bg-[#101219]'
const hint = 'font-normal leading-5 text-zinc-500 dark:text-zinc-400'
const invalid = 'font-normal leading-5 text-rose-700 dark:text-rose-400'
const number = new Intl.NumberFormat('zh-CN')

export type NameSelection = { names: string[]; start: number; total: number; next: () => void }

type Props = { domain: string; onChange: (value?: NameSelection) => void }

export function MailboxNameImport({ domain, onChange }: Props) {
  const request = useRef(0)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [sheets, setSheets] = useState<NameSheet[]>([])
  const [index, setIndex] = useState(0)
  const sheet = sheets[index]
  const [skipFirst, setSkipFirst] = useState(false)
  const [mode, setMode] = useState<ImportMode>('single')
  const [prefix, setPrefix] = useState('')
  const [separator, setSeparator] = useState('')
  const [from, setFrom] = useState('1')
  const [quantity, setQuantity] = useState<string>()

  function resetRange() {
    setFrom('1')
    setQuantity(undefined)
  }

  function selectSheet(book: NameSheet[], id: number) {
    const rows = book[id].rows
    setIndex(id)
    setSkipFirst(detectHeader(rows))
    setMode(rows.some(row => row.b) ? 'pairs' : 'single')
    resetRange()
  }

  async function read(file?: File) {
    const id = ++request.current
    setError('')
    setSheets([])
    setLoading(!!file)
    if (!file) return
    try {
      const { readNameFile } = await import('../lib/mailboxImportFile')
      const book = await readNameFile(file)
      if (request.current !== id) return
      setSheets(book)
      selectSheet(book, 0)
    } catch (err) {
      if (request.current === id) setError(err instanceof Error ? err.message : '文件读取失败。')
    } finally {
      if (request.current === id) setLoading(false)
    }
  }

  const preview = useMemo(() => {
    if (!sheet || sheet.error) return { error: sheet?.error }
    try {
      return { data: generateNames(sheet.rows, mode, skipFirst, prefix.trim().toLowerCase(), separator) }
    } catch (err) {
      return { error: err instanceof Error ? err.message : '请检查文件内容。' }
    }
  }, [sheet, mode, skipFirst, prefix, separator])
  const plan = preview.data
  const total = plan?.names.length ?? 0
  const start = Number(from)
  const validStart = /^\d+$/.test(from) && start > 0 && start <= total
  const limit = validStart ? Math.min(total - start + 1, MAX_MAILBOX_BATCH) : 0
  const count = quantity ?? (limit ? String(limit) : '')
  const validCount = /^\d+$/.test(count) && Number(count) >= 1 && Number(count) <= limit
  const end = start - 1 + Number(count)
  const selection = useMemo(() => {
    if (!plan || !validStart || !validCount) return
    return {
      names: plan.names.slice(start - 1, end), start, total,
      next() {
        setFrom(String(end + 1))
        setQuantity(String(Math.min(end - start + 1, total - end)))
      },
    }
  }, [plan, validStart, validCount, start, total, end])
  useLayoutEffect(() => onChange(selection), [selection, onChange])

  return (
    <div className="space-y-3">
      <div className="rounded-xl border border-dashed border-zinc-300 bg-zinc-50 px-3.5 py-3 dark:border-white/20 dark:bg-white/5">
        <input type="file" accept=".xlsx,.csv,.txt" aria-label="邮箱名文件"
          className="block w-full min-w-0 truncate font-normal file:mr-3 file:cursor-pointer file:rounded-lg file:border file:border-zinc-200 file:bg-white file:px-3 file:py-1.5 file:text-xs file:font-medium file:text-indigo-700 dark:file:border-white/10 dark:file:bg-zinc-800 dark:file:text-indigo-300"
          onChange={e => void read(e.target.files?.[0])} />
        <p className={hint + ' mt-2'}>支持 XLSX、CSV、TXT，最大 5 MB。每行填一个邮箱名（不含 @ 和域名），或分两列填英文名和数字。TXT 可用空格、制表符或逗号分列。</p>
      </div>
      {loading && <p role="status" className={hint}>正在读取文件…</p>}
      {sheet && <>
        <div className="flex flex-wrap items-end gap-x-4 gap-y-2">
          {sheets.length > 1 && <label className="min-w-0 flex-1">工作表
            <select className={field} value={index} onChange={e => selectSheet(sheets, Number(e.target.value))}>
              {sheets.map((s, i) => <option key={i} value={i}>{s.name}</option>)}
            </select>
          </label>}
          <label className="flex h-9 items-center gap-1.5 font-normal">
            <input type="checkbox" checked={skipFirst} onChange={e => { setSkipFirst(e.target.checked); resetRange() }} className="accent-indigo-600" />
            第一行是表头
          </label>
        </div>
        <div className="grid grid-cols-2 gap-3 sm:grid-cols-[1.5fr_1fr_1.25fr]">
          <label className="col-span-2 sm:col-span-1">生成方式
            <select className={field} value={mode} onChange={e => { setMode(e.target.value as ImportMode); resetRange() }}>
              <option value="single">直接使用 A 列</option>
              <option value="pairs">按行拼接 A + B</option>
              <option value="cross">交叉组合 A × B</option>
            </select>
          </label>
          <label>列间分隔符
            <select className={field + ' disabled:opacity-50'} disabled={mode === 'single'} value={mode === 'single' ? '' : separator}
              onChange={e => { setSeparator(e.target.value); resetRange() }}>
              <option value="">直接相连</option>
              <option value=".">点号 .</option>
              <option value="_">下划线 _</option>
              <option value="-">短横线 -</option>
            </select>
          </label>
          <label>公共前缀（可选）
            <input className={field + ' font-mono'} maxLength={16} value={prefix} autoCapitalize="none" spellCheck={false}
              placeholder="留空则不加前缀" onChange={e => { setPrefix(e.target.value); resetRange() }} />
          </label>
        </div>
      </>}
      {(error || preview.error) && <p role="alert" className={invalid}>{error || preview.error}</p>}
      {plan && <section aria-label="导入预览" className="space-y-2.5 rounded-xl border border-zinc-200 p-3.5 dark:border-white/10">
        <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1" aria-live="polite">
          <span>{mode === 'cross' && (plan.left + ' × ' + plan.right + ' · ')}去重后 {number.format(total)} 个</span>
          <span className={hint}>已忽略 {number.format(plan.repeated)} 个重复项，统一转为小写</span>
        </div>
        <div className="grid grid-cols-2 gap-3">
          <label>起始序号
            <input className={field} type="number" min={1} max={total} value={from} aria-invalid={!validStart}
              onChange={e => { setFrom(e.target.value); setQuantity(undefined) }} />
          </label>
          <label>本次数量
            <input className={field} type="number" min={1} max={limit} value={count} disabled={!validStart}
              aria-invalid={validStart && !validCount} onChange={e => setQuantity(e.target.value)} />
          </label>
        </div>
        {!selection ? <p role="alert" className={invalid}>{validStart ? '本次数量须为 1–' + limit : '起始序号须为 1–' + total} 的整数。</p>
          : <>
            <p className={hint}>本次第 {start}–{end} 项{end < total && '，下一批从第 ' + (end + 1) + ' 项开始'}。已有邮箱会标记失败，原账号不变。</p>
            {domain && <ul className="space-y-0.5 break-all font-mono font-normal text-indigo-700 dark:text-indigo-300">
              {selection.names.slice(0, 3).map(name => <li key={name}>{name}@{domain}</li>)}
            </ul>}
          </>}
      </section>}
    </div>
  )
}
