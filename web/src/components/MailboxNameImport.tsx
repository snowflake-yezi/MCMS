import { useLayoutEffect, useMemo, useRef, useState } from 'react'
import { ChevronDown, Download, Upload } from 'lucide-react'
import { MAX_MAILBOX_BATCH } from '../api/mailboxBatch'
import type { NameSheet } from '../lib/mailboxImportFile'
import { detectHeader, generateNames, type ImportMode } from '../lib/mailboxNames'

const field = 'mt-1.5 h-9 w-full min-w-0 rounded-lg border border-zinc-200 bg-white px-2.5 font-normal outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20 aria-invalid:border-rose-500 dark:border-white/10 dark:bg-[#101219]'
const hint = 'font-normal leading-5 text-zinc-500 dark:text-zinc-400'
const invalid = 'font-normal leading-5 text-rose-700 dark:text-rose-400'
const number = new Intl.NumberFormat('zh-CN')

export type NameSelection = { names: string[]; start: number; total: number; next: () => void }

type Props = { domain: string; onChange: (value?: NameSelection) => void }

const examples = [
  {
    id: 'single', label: '单列', title: '直接使用邮箱名',
    headers: ['邮箱名'], rows: [['alice01'], ['bob02']],
    note: '每行一个邮箱名。想统一加前缀，可以在选择文件后填写「公共前缀」。',
  },
  {
    id: 'double', label: '双列', title: '按行拼接或交叉组合',
    headers: ['英文名', '数字'], rows: [['alice', '01'], ['bob', '02']],
    note: '按行拼接得到 alice01、bob02。交叉组合还会生成 alice02、bob01。',
  },
]

function ImportExamples({ expanded }: { expanded: boolean }) {
  return (
    <details open={expanded} className="group rounded-xl border border-zinc-200 dark:border-white/10">
      <summary className="flex cursor-pointer list-none items-center justify-between gap-2 rounded-xl px-3.5 py-3 focus-visible:outline-indigo-500 [&::-webkit-details-marker]:hidden">
        填写示例与模板下载
        <ChevronDown size={15} className="text-zinc-500 group-open:rotate-180" aria-hidden />
      </summary>
      <div className="px-3.5 pb-3.5">
        <p className={hint}>保留模板表头，从第 2 行开始填写，保存后选择文件。要保留 01 这样的前导零，建议用 XLSX 模板。</p>
        <div className="mt-2.5 grid gap-3 sm:grid-cols-2">
          {examples.map(({ id, label, title, headers, rows, note }) => (
            <section key={id} aria-label={label + '示例'} className="flex min-w-0 flex-col gap-2">
              <h4>{label} · {title}</h4>
              <div className="overflow-hidden rounded-lg border border-zinc-200 dark:border-white/10">
                <table className="w-full table-fixed text-left">
                  <thead className="bg-zinc-50 text-zinc-600 dark:bg-white/5 dark:text-zinc-300">
                    <tr>{headers.map(header => <th key={header} scope="col" className="px-3 py-1.5 font-medium">{header}</th>)}</tr>
                  </thead>
                  <tbody className="font-mono font-normal">
                    {rows.map(row => <tr key={row[0]} className="border-t border-zinc-100 dark:border-white/10">
                      {row.map((value, i) => <td key={i} className="px-3 py-1">{value}</td>)}
                    </tr>)}
                  </tbody>
                </table>
              </div>
              <p className={hint}>{note}</p>
              <div className="mt-auto flex flex-wrap items-center gap-1.5">
                <span className="inline-flex items-center gap-1 font-normal text-zinc-500 dark:text-zinc-400">
                  <Download size={13} aria-hidden />下载模板
                </span>
                {['xlsx', 'csv', 'txt'].map(ext => (
                  <a key={ext} href={'/templates/mailbox-' + id + '.' + ext} download={'邮箱导入-' + label + '模板.' + ext}
                    aria-label={'下载' + label + ' ' + ext.toUpperCase() + ' 模板'}
                    className="rounded-md bg-indigo-50 px-2 py-1.5 text-indigo-700 hover:bg-indigo-100 focus-visible:outline-indigo-500 dark:bg-indigo-500/15 dark:text-indigo-300 dark:hover:bg-indigo-500/25">
                    {ext.toUpperCase()}
                  </a>
                ))}
              </div>
            </section>
          ))}
        </div>
      </div>
    </details>
  )
}

export function MailboxNameImport({ domain, onChange }: Props) {
  const request = useRef(0)
  const [fileName, setFileName] = useState('')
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

  async function read(file: File) {
    const id = ++request.current
    setFileName(file.name)
    setError('')
    setSheets([])
    setLoading(true)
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
        <div className="flex items-center gap-3">
          <label className="inline-flex shrink-0 cursor-pointer items-center gap-1.5 rounded-lg border border-zinc-200 bg-white px-3 py-2 font-medium text-indigo-700 hover:border-indigo-300 focus-within:ring-2 focus-within:ring-indigo-500 dark:border-white/10 dark:bg-zinc-800 dark:text-indigo-300">
            <Upload size={14} aria-hidden />{fileName ? '重新选择' : '选择文件'}
            <input className="sr-only" type="file" accept=".xlsx,.csv,.txt" aria-label="邮箱名文件" aria-describedby="mailbox-file-name"
              onChange={e => {
                const file = e.target.files?.[0]
                // Allow selecting the same file again after editing it in place.
                e.target.value = ''
                if (file) void read(file)
              }} />
          </label>
          <span id="mailbox-file-name" className="truncate font-normal" title={fileName}>{fileName || '支持 XLSX、CSV、TXT，最大 5 MB'}</span>
        </div>
        <p className={hint + ' mt-2'}>只填 @ 前的部分，不填域名和密码。TXT 双列可用空格、制表符或逗号分隔。</p>
      </div>
      {(error || preview.error) && <p role="alert" className={invalid}>{error || preview.error}</p>}
      <ImportExamples expanded={!plan} />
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
