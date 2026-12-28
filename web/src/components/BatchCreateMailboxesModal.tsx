import { memo, useEffect, useLayoutEffect, useRef, useState, type FormEvent, type MouseEvent } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useBlocker } from 'react-router-dom'
import { Download, Eye, EyeOff, ShieldCheck } from 'lucide-react'
import { ApiError, getActiveSessionKey } from '../api/client'
import {
  batchKey, createMailboxBatch, watchMailboxBatchProgress, MAILBOX_BATCH_PAGE, MAX_MAILBOX_BATCH,
  type BatchProgress, type BatchResult, type MailboxBatch,
} from '../api/mailboxBatch'
import type { Domain } from '../api/types'
import {
  batchCredentials, downloadAccounts, safeForCsv, unsafeCsvCell, validImapHost, validImapPort, type ExportFormat,
} from '../lib/mailboxBatchExport'
import { Badge } from './ui/Badge'
import { MailboxNameImport, type NameSelection } from './MailboxNameImport'
import { Button } from './ui/Button'
import { Modal } from './ui/Modal'

const field = 'mt-1.5 h-9 w-full min-w-0 rounded-lg border border-zinc-200 bg-white px-3 font-mono text-xs font-normal outline-none placeholder:font-sans focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20 aria-invalid:border-rose-500 dark:border-white/10 dark:bg-[#101219]'
const hint = 'text-xs leading-5 text-zinc-500 dark:text-zinc-400'
const warning = 'text-xs leading-5 text-amber-800 dark:text-amber-300'
const invalid = 'text-xs leading-5 text-rose-700 dark:text-rose-400'

function ExportSettings({ result, accounts }: { result: BatchResult; accounts: ReturnType<typeof batchCredentials> }) {
  const [host, setHost] = useState(result.imapHost ?? '')
  const [port, setPort] = useState(String(result.imapPort ?? 993))
  const [error, setError] = useState('')
  const hostValid = typeof host === 'string' && validImapHost(host)
  const internal = hostValid && /\.internal$/i.test(host)
  const portValid = validImapPort(port)
  const csvSafe = safeForCsv(accounts)

  function download(format: ExportFormat) {
    setError('')
    try {
      downloadAccounts(accounts, host, port, format)
    } catch {
      setError('无法下载文件，请检查浏览器的下载权限后重试。')
    }
  }

  return (
    <section aria-label="导出设置" className="space-y-3 rounded-xl border border-zinc-200 p-3.5 dark:border-white/10">
      <div className="flex flex-wrap items-baseline gap-x-2">
        <h4 className="font-semibold">导出设置</h4>
        <span className={hint}>仅写入文件，不会修改服务器配置。</span>
      </div>
      <div className="grid grid-cols-[minmax(0,1fr)_5.75rem] gap-3 font-semibold">
        <label>IMAP 服务器
          <input className={field} value={host} onChange={e => setHost(e.target.value)}
            placeholder="imap.example.com" autoComplete="off" autoCapitalize="none" spellCheck={false}
            aria-invalid={!hostValid} aria-describedby="batch-host-hint" />
        </label>
        <label>IMAP 端口
          <input className={field} inputMode="numeric" autoComplete="off" value={port}
            onChange={e => setPort(e.target.value)} aria-invalid={!portValid} aria-describedby={!portValid ? 'batch-port-error' : undefined} />
        </label>
      </div>
      <div aria-live="polite">
        <p id="batch-host-hint" className={!hostValid ? invalid : !host || internal ? warning : hint}>
          {!hostValid ? '请输入有效的服务器域名或 IPv4 地址，不含协议、端口或路径。'
            : !host ? '未配置 IMAP，可留空导出。外部同步前必须填写可访问的 IMAP 服务器。'
            : internal ? '仅限内网访问。外部同步前请改用外部可访问的 IMAP 服务器。'
            : '请确认第三方可以访问该服务器。'}
        </p>
        {!portValid && <p id="batch-port-error" className={invalid}>端口须为 1–65535 的整数。</p>}
        {!csvSafe && <p className={warning}>部分字段可能被表格软件识别为公式或含控制字符，请改用 JSON 导出。</p>}
      </div>
      <div className="flex flex-wrap items-center gap-2">
        {(['csv', 'json'] as const).map(format => (
          <Button key={format} size="sm" variant={format === 'csv' && csvSafe ? 'primary' : 'outline'}
            disabled={!hostValid || !portValid || (format === 'csv' && !csvSafe)} onClick={() => download(format)}>
            <Download size={14} aria-hidden />导出 {format.toUpperCase()}
          </Button>
        ))}
        <span className={hint}>{result.passwordMode === 'shared'
          ? '仅导出成功的 ' + accounts.length + ' 个账号，使用本批填写的统一密码'
          : '仅导出本次返回密码的 ' + accounts.length + ' 个账号'}</span>
      </div>
      {error && <p role="alert" className={invalid}>{error}</p>}
    </section>
  )
}

const BatchResults = memo(function BatchResults({ result, busy }: { result: BatchResult; busy: boolean }) {
  const [visible, setVisible] = useState(false)
  const [start, setStart] = useState(0)
  const total = result.results.length
  const end = Math.min(start + MAILBOX_BATCH_PAGE, total)
  const accounts = batchCredentials(result)
  const available = accounts.length
  return (
    <div className="space-y-3">
      <div role="status" className="flex flex-wrap items-center gap-2">
        {busy && <span className={hint}>已返回结果</span>}
        <Badge variant="success" dot>成功 {result.created}</Badge>
        <Badge variant={result.failed ? 'danger' : 'neutral'} dot>失败 {result.failed}</Badge>
        {available > 0 && <Button className="ml-auto" size="xs" variant="ghost" aria-pressed={visible} onClick={() => setVisible(!visible)}>
          {visible ? <EyeOff size={14} aria-hidden /> : <Eye size={14} aria-hidden />}{visible ? '隐藏密码' : '显示密码'}
        </Button>}
      </div>
      {available > 0 && <p className={warning}>
        {result.passwordMode === 'shared' ? '本批成功创建的邮箱共用你填写的密码。' : '密码仅本次可见，关闭后无法再次查看。'}
        导出文件含明文密码，请妥善保管。
      </p>}
      {result.created > available && <p role="alert" className={warning}>
        本批次有 {result.created - available} 个邮箱已创建，重试不会再次返回密码。如未保存，请在邮箱列表中重置密码。
      </p>}
      <div tabIndex={0} role="region" aria-label="逐项创建结果" className="max-h-60 overflow-auto rounded-xl border border-zinc-200 dark:border-white/10">
        <table className="w-full table-fixed text-left">
          <thead className="sticky top-0 bg-zinc-50 text-zinc-500 dark:bg-zinc-900 dark:text-zinc-400">
            <tr><th scope="col" className="px-3 py-2">邮箱地址</th><th scope="col" className="px-3 py-2">密码或失败原因</th></tr>
          </thead>
          <tbody className="divide-y divide-zinc-100 dark:divide-white/10">
            {result.results.slice(start, end).map(({ address, password, error }, i) => (
              <tr key={start + i}>
                <td className="break-all px-3 py-2.5 font-mono">{address || '第 ' + (start + i + 1) + ' 项'}</td>
                <td className="break-all px-3 py-2.5">
                  {error ? <span className={invalid}>失败：{error}</span> : !password ? '已创建，密码未返回'
                    : visible ? <code className="select-all whitespace-pre-wrap">{password}</code> : <span aria-label="密码已隐藏">••••••••</span>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {total > MAILBOX_BATCH_PAGE && <div className="flex items-center justify-end gap-2">
        <span className={hint}>第 {start + 1}–{end} 项，共 {total} 项</span>
        <Button size="xs" variant="outline" disabled={!start} onClick={() => setStart(start - MAILBOX_BATCH_PAGE)}>上一页</Button>
        <Button size="xs" variant="outline" disabled={end >= total} onClick={() => setStart(end)}>下一页</Button>
      </div>}
      {available > 0 && <ExportSettings result={result} accounts={accounts} />}
    </div>
  )
})

type BatchJob = { batch: MailboxBatch; keys: string[]; started: number; elapsedMs: number }
type ProgressSnapshot = { elapsedMs: number; group?: BatchProgress }

function remainingTime(seconds: number) {
  if (seconds < 60) return seconds + ' 秒'
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return minutes + ' 分 ' + seconds % 60 + ' 秒'
  return Math.floor(minutes / 60) + ' 小时 ' + minutes % 60 + ' 分'
}

function BatchStatus({ total, created, failed, busy, more, snapshot }: {
  total: number; created: number; failed: number; busy: boolean; more: boolean; snapshot: ProgressSnapshot
}) {
  const returned = created + failed
  const group = snapshot.group
  const groupSize = Math.min(MAILBOX_BATCH_PAGE, total - returned)
  const processed = returned + (group?.processed ?? 0)
  const speed = snapshot.elapsedMs > 0 ? processed * 1000 / snapshot.elapsedMs : 0
  const status = busy ? '正在创建' : more ? '已暂停' : returned < total ? '已停止' : '已完成'
  return (
    <section aria-label="创建进度" className="mb-3 space-y-1.5 tabular-nums">
      <div className="flex flex-wrap items-baseline justify-between gap-x-3">
        <div role="status" className="font-semibold">{status} · 已处理 {processed} / {total}</div>
        {busy && <span className={hint}>本组 {group?.processed ?? 0} / {groupSize}</span>}
      </div>
      <progress className="block h-2 w-full accent-indigo-600" max={total} value={processed} aria-label="批量创建进度" />
      <div className="flex flex-wrap items-baseline gap-x-4 gap-y-1 leading-5">
        {busy && <span>后台已确认 · 成功 {created + (group?.created ?? 0)} · 失败 {failed + (group?.failed ?? 0)}</span>}
        <span>平均速度 {speed ? (speed < 0.1 ? '<0.1' : speed.toFixed(1)) + ' 个/秒' : '计算中'}</span>
        {busy && <span>预计剩余 {speed ? remainingTime(Math.ceil((total - processed) / speed)) : '计算中'}</span>}
      </div>
      {busy && <p className={hint}>{group?.processed === groupSize ? '正在等待本组结果。' : '请保持页面打开。'}仅可导出已返回的账号。</p>}
      {!busy && !more && returned < total && <p role="alert" className={warning}>剩余 {total - returned} 个未提交，请核对失败原因和邮箱状态。</p>}
    </section>
  )
}

function namedPage(batch: MailboxBatch, offset: number) {
  const localParts = batch.localParts!.slice(offset, offset + MAILBOX_BATCH_PAGE)
  return { ...batch, count: localParts.length, localParts }
}

// Preflight every group before creating any accounts if the secret and names share a request.
function checkPageSize(batch: MailboxBatch) {
  if (!batch.localParts || batch.sharedPassword === undefined) return
  const encoder = new TextEncoder()
  for (let offset = 0; offset < batch.count; offset += MAILBOX_BATCH_PAGE) {
    if (encoder.encode(JSON.stringify(namedPage(batch, offset))).length > 4096) {
      throw new ApiError('部分邮箱名和统一密码合计超过每组 4 KiB 限制，请缩短名称或减少本次数量后重试。', 413)
    }
  }
}

async function createPage(
  job: BatchJob, controller: AbortController, session: string, offset: number, update: (snapshot: ProgressSnapshot) => void,
) {
  const { batch, keys } = job
  // File groups are independent batches. Retries reuse the key for that exact payload.
  const group = batch.localParts ? namedPage(batch, offset) : batch
  const key = keys[batch.localParts ? offset / MAILBOX_BATCH_PAGE : 0] ??= batchKey()
  const requestOffset = batch.localParts ? 0 : offset
  const size = Math.min(group.count - requestOffset, MAILBOX_BATCH_PAGE)
  // Only time active requests. The 24-hour idempotency window still uses wall time.
  const start = performance.now()
  const stopPolling = watchMailboxBatchProgress(key, session, requestOffset, size, progress => {
    update({ group: progress, elapsedMs: job.elapsedMs + (performance.now() - start) })
  })
  const timer = window.setTimeout(() => controller.abort(), 120_000)
  function stop() {
    window.clearTimeout(timer)
    stopPolling()
    controller.signal.removeEventListener('abort', stop)
  }
  controller.signal.addEventListener('abort', stop)
  try {
    const page = await createMailboxBatch(group, key, controller.signal, session, requestOffset)
    const next = offset + size
    if (batch.localParts && page.canContinue && next < batch.count) page.nextOffset = next
    return page
  } finally {
    stop()
    job.elapsedMs += performance.now() - start
    update({ elapsedMs: job.elapsedMs })
  }
}

function validSharedPassword(value: string) {
  const length = Array.from(value).length
  return length >= 12 && length <= 128 && !!value.trim() && !/[\r\n\0]/.test(value)
}

function BatchPassword({ value, onChange }: { value?: string; onChange: (value?: string) => void }) {
  const [visible, setVisible] = useState(false)
  const shared = value !== undefined
  const valid = !shared || validSharedPassword(value)
  return (
    <div className="space-y-2">
      <div role="radiogroup" aria-label="密码设置" className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <span>密码设置</span>
        <label className="flex cursor-pointer items-center gap-1.5 font-normal">
          <input type="radio" name="batch-password-mode" className="accent-indigo-600" checked={!shared}
            onChange={() => { setVisible(false); onChange(undefined) }} />
          独立随机密码
        </label>
        <label className="flex cursor-pointer items-center gap-1.5 font-normal">
          <input type="radio" name="batch-password-mode" className="accent-indigo-600" checked={shared}
            onChange={() => onChange('')} />
          统一密码
        </label>
      </div>
      {shared && <>
        <div className="relative">
          <input type={visible ? 'text' : 'password'} required value={value} onChange={e => onChange(e.target.value)}
            className={field + ' pr-11'} aria-label="本批统一密码" aria-describedby="batch-password-hint"
            aria-invalid={!valid && !!value} placeholder="输入 12–128 个字符" autoComplete="new-password" spellCheck={false} autoCapitalize="none" />
          <Button size="icon" variant="ghost" className="absolute bottom-0.5 right-1"
            aria-label={visible ? '隐藏统一密码' : '显示统一密码'} aria-pressed={visible} onClick={() => setVisible(!visible)}>
            {visible ? <EyeOff size={15} aria-hidden /> : <Eye size={15} aria-hidden />}
          </Button>
        </div>
        <div id="batch-password-hint" className="font-normal">
          {!valid && !!value && <p className={invalid}>请输入 12–128 个字符，不能全为空白或含换行、空字符。</p>}
          {valid && unsafeCsvCell(value) && <p className={warning}>此密码可能被表格软件当作公式或含控制字符，只能导出 JSON。</p>}
          <p className={warning}>仅本批新建邮箱共用该密码。密码泄露会影响整批邮箱。</p>
        </div>
      </>}
    </div>
  )
}

interface BatchModalProps {
  username: string
  domains: Domain[]
  domainsLoading: boolean
  domainsError: boolean
  initialDomain: string
  onClose: () => void
}

export function BatchCreateMailboxesModal({ username, domains, domainsLoading, domainsError, initialDomain, onClose }: BatchModalProps) {
  const client = useQueryClient()
  const [sessionKey] = useState(getActiveSessionKey)
  const [selection, setSelection] = useState(initialDomain || domains[0]?.name)
  const [randomCount, setCount] = useState('10')
  const [importing, setImporting] = useState(false)
  const [slice, setSlice] = useState<NameSelection>()
  const count = importing ? String(slice?.names.length ?? 0) : randomCount
  const [prefix, setPrefix] = useState('')
  const [sharedPassword, setSharedPassword] = useState<string>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [uncertain, setUncertain] = useState(false)
  const [result, setResult] = useState<BatchResult>()
  const [progress, setProgress] = useState<ProgressSnapshot>({ elapsedMs: 0 })
  const [closing, setClosing] = useState<'close' | 'next' | false>(false)
  const attempt = useRef<BatchJob | null>(null)
  const pause = useRef(false)
  const [pausing, setPausing] = useState(false)
  const pending = useRef<AbortController | null>(null)
  const content = useRef<HTMLDivElement>(null)
  const domain = (selection ? domains.find(d => d.name === selection) : domains[0])?.name ?? ''
  const validCount = /^\d+$/.test(count) && Number(count) >= 1 && Number(count) <= MAX_MAILBOX_BATCH
  const validPrefix = /^[a-z0-9]{0,16}$/.test(prefix)
  const canSubmit = !domainsLoading && !domainsError && !!domain && validCount && (importing ? !!slice : validPrefix)
    && (sharedPassword === undefined || validSharedPassword(sharedPassword))
  const hasPasswords = !!result?.results.some(item => !item.error && item.password)
  const more = result?.nextOffset !== undefined
  const done = result?.results.length ?? 0
  const nextBatch = importing && slice && !busy && !more && done === Number(count) && slice.start + done <= slice.total
  const protect = busy || uncertain || hasPasswords || more
  const blocker = useBlocker(protect)
  const confirming = !!closing || (!busy && protect && blocker.state === 'blocked')

  useEffect(() => {
    if (busy && blocker.state === 'blocked') blocker.reset()
  }, [busy, blocker])
  useEffect(() => {
    if (!protect) return
    function beforeUnload(event: BeforeUnloadEvent) {
      event.preventDefault()
      event.returnValue = ''
    }
    window.addEventListener('beforeunload', beforeUnload)
    return () => window.removeEventListener('beforeunload', beforeUnload)
  }, [protect])

  useLayoutEffect(() => {
    const opener = document.activeElement
    const dialog = content.current!.closest<HTMLElement>('[role="dialog"]')!
    function trapTab(e: KeyboardEvent) {
      if (e.key !== 'Tab') return
      const items = dialog.querySelectorAll<HTMLElement>('button:enabled, input:enabled, select:enabled, [tabindex="0"]')
      const first = items[0], last = items[items.length - 1]
      if (!dialog.contains(document.activeElement) || document.activeElement === (e.shiftKey ? first : last)) {
        e.preventDefault()
        const next = e.shiftKey ? last : first
        next?.focus()
      }
    }
    document.addEventListener('keydown', trapTab)
    return () => {
      pending.current?.abort()
      document.removeEventListener('keydown', trapTab)
      if (opener instanceof HTMLElement) opener.focus()
    }
  }, [])
  useLayoutEffect(() => {
    const target = content.current
    if (target) (target.querySelector<HTMLSelectElement>('select:enabled') ?? target).focus()
  }, [domainsLoading, !!result, confirming])

  function keepOpen() {
    setClosing(false)
    if (blocker.state === 'blocked') blocker.reset()
  }

  function close() {
    if (blocker.state === 'blocked') blocker.proceed()
    onClose()
  }

  function requestClose() {
    if (pending.current) return
    if (confirming) keepOpen()
    else if (protect) setClosing('close')
    else close()
  }

  function prepareNext(event: MouseEvent<HTMLButtonElement>) {
    // This click opens a preview. Never let its default action submit the new form.
    event.preventDefault()
    if (!nextBatch || !slice) return
    slice.next()
    attempt.current = null
    setSharedPassword(prev => prev === undefined ? undefined : '')
    setResult(undefined)
    setError('')
    setUncertain(false)
    keepOpen()
  }

  async function submit(event?: FormEvent) {
    event?.preventDefault()
    if (pending.current || confirming || (result ? !more : !canSubmit)) return
    const controller = new AbortController()
    pending.current = controller
    pause.current = false
    setPausing(false)
    setSelection(domain)
    setBusy(true)
    setError('')
    try {
      const batch: MailboxBatch = { domain, count: Number(count), ...(importing ? { localParts: slice!.names } : prefix ? { prefix } : {}) }
      if (sharedPassword !== undefined) batch.sharedPassword = sharedPassword
      if (!attempt.current || (!result && !uncertain && JSON.stringify(batch) !== JSON.stringify(attempt.current.batch))) {
        checkPageSize(batch)
        attempt.current = { batch, keys: [batchKey()], started: Date.now(), elapsedMs: 0 }
      }
      const job = attempt.current
      setProgress({ elapsedMs: job.elapsedMs })
      let current = result
      do {
        if (Date.now() - job.started >= 24 * 60 * 60 * 1000) {
          throw new ApiError('批次已超过 24 小时，请导出已有结果并核对邮箱，切勿重新提交整批。', 409)
        }
        const page = await createPage(job, controller, sessionKey, current?.nextOffset ?? 0, setProgress)
        current = current ? {
          ...current, nextOffset: page.nextOffset,
          created: current.created + page.created, failed: current.failed + page.failed,
          results: current.results.concat(page.results),
        } : page
        setUncertain(false)
        setResult(current)
      } while (current.nextOffset !== undefined && !pause.current && !controller.signal.aborted)
    } catch (err) {
      if (err instanceof ApiError && err.code === 'session_changed') {
        onClose()
        return
      }
      setError(err instanceof ApiError ? err.message : '未收到完整的创建结果。')
      setUncertain(uncertain || !(err instanceof ApiError && [400, 401, 403, 404, 413, 422, 429].includes(err.status)))
    } finally {
      pending.current = null
      setBusy(false)
      setPausing(false)
      for (const name of ['boxes', 'domains', 'overview']) void client.invalidateQueries({ queryKey: [name, username] })
    }
  }

  return (
    <Modal open size={result || importing ? 'lg' : 'md'} onClose={requestClose} title={result ? '批量创建结果' : '批量创建邮箱'}
      description={busy || result ? undefined : importing ? '在浏览器内读取文件。确认后创建选中的邮箱，原文件不会上传。'
        : `每次可创建 1–${MAX_MAILBOX_BATCH} 个邮箱。邮箱名默认由 8 位随机小写字母和数字组成。`}
      footer={confirming ? <>
        <Button size="sm" variant="outline" onClick={keepOpen}>返回</Button>
        {closing === 'next' ? <Button size="sm" onClick={prepareNext}>确认进入下一批</Button>
          : <Button size="sm" variant="danger" onClick={close}>确认关闭</Button>}
      </> : busy && Number(count) > MAILBOX_BATCH_PAGE ? <>
        <Button size="sm" variant="outline" disabled={pausing} onClick={() => { pause.current = true; setPausing(true) }}>
          {pausing ? '正在等待本组完成…' : '本组完成后暂停'}
        </Button>
      </> : result ? <>
        <Button size="sm" variant={more || nextBatch ? 'outline' : 'primary'} onClick={requestClose}>{more ? '结束批次' : '完成'}</Button>
        {nextBatch && <Button size="sm" onClick={event => hasPasswords ? setClosing('next') : prepareNext(event)}>准备下一批</Button>}
        {more && <Button size="sm" onClick={() => void submit()}>{error ? '重试当前组' : '继续创建'}</Button>}
      </> : <>
        <Button size="sm" variant="outline" disabled={busy} onClick={requestClose}>取消</Button>
        <Button key="submit" size="sm" type="submit" form="batch-mailboxes" loading={busy} disabled={!canSubmit}>
          {busy ? '正在创建…' : uncertain ? '重试原批次' : '确认批量创建'}
        </Button>
      </>}>
      <div ref={content} tabIndex={-1} className="text-xs outline-none">
        {confirming && <p role="alert" className={warning}>
          {more && '关闭后剩余部分将不再自动创建。'}
          {closing === 'next' ? '请先保存本批账号和密码。进入下一批会清除本次密码，保留文件和生成设置，预览后需再次确认创建。'
            : hasPasswords ? '已保存账号和密码吗？关闭后将清除本次密码，无法再次导出。' : '创建结果尚未确认。关闭后将无法重试原批次，请先核对邮箱列表，避免重复创建。'}
        </p>}
        <div hidden={confirming} inert={confirming}>
          {(busy || result) && <BatchStatus total={Number(count)} created={result?.created ?? 0} failed={result?.failed ?? 0}
            busy={busy} more={more} snapshot={progress} />}
          {result && <>
            {nextBatch && slice &&
              <p className={hint}>本次处理到第 {slice.start + done - 1} 项。准备下一批时从第 {slice.start + done} 项继续。</p>}
            {error && <p role="alert" className={invalid}>{error} 已完成的结果已保留，重试时不会重复提交之前的组。</p>}
            <BatchResults result={result} busy={busy} />
          </>}
          {result && !importing ? null
            : domainsLoading ? <p role="status">正在加载域名…</p>
            : domainsError ? <p role="alert" className={invalid}>无法加载域名，请刷新页面后重试。</p>
            : !domains.length ? <p role="alert" className={warning}>当前没有可分配新邮箱的授权域名。请检查域名状态和分配权限。</p>
            : <form id="batch-mailboxes" hidden={busy || !!result} inert={busy || !!result} onSubmit={submit} autoComplete="off" className="space-y-4"
              onKeyDown={e => { if ((importing || sharedPassword !== undefined) && e.key === 'Enter' && e.target instanceof HTMLInputElement && e.target.type !== 'file') e.preventDefault() }}>
              <fieldset disabled={busy || uncertain || !!result} className="min-w-0 space-y-4 font-semibold">
                <label className="block">所属域名
                  <select className={field} value={domain} required onChange={e => setSelection(e.target.value)}>
                    {!domain && <option value="" disabled>请选择域名</option>}
                    {domains.map(d => <option key={d.id} value={d.name}>{d.name}</option>)}
                  </select>
                </label>
                {!domain && <p role="alert" className={warning}>指定域名不可用，请手动选择其他域名。</p>}
                <div role="group" aria-label="邮箱名来源" className="flex gap-2">
                  <Button size="sm" variant={importing ? 'outline' : 'primary'} aria-pressed={!importing}
                    onClick={() => { setImporting(false); setSlice(undefined) }}>随机生成</Button>
                  <Button size="sm" variant={importing ? 'primary' : 'outline'} aria-pressed={importing}
                    onClick={() => setImporting(true)}>文件导入</Button>
                </div>
                {importing ? <MailboxNameImport domain={domain} onChange={setSlice} /> :
                <div className="grid grid-cols-[6.5rem_minmax(0,1fr)] gap-3">
                  <label>创建数量
                    <input type="number" min={1} max={MAX_MAILBOX_BATCH} step={1} required className={field} value={count}
                      onChange={e => setCount(e.target.value)} aria-invalid={!validCount} aria-describedby="batch-count" />
                  </label>
                  <label>邮箱前缀（可选）
                    <input className={field} value={prefix} onChange={e => setPrefix(e.target.value)} maxLength={16}
                      spellCheck={false} autoCapitalize="none" placeholder="留空则不加前缀" aria-invalid={!validPrefix} aria-describedby="batch-prefix" />
                  </label>
                  <span id="batch-count" className={validCount ? hint : invalid}>1–{MAX_MAILBOX_BATCH} 的整数</span>
                  <span id="batch-prefix" className={validPrefix ? hint : invalid}>最多 16 位，仅限小写英文字母和数字</span>
                </div>}
                {!busy && !result && <BatchPassword value={sharedPassword} onChange={setSharedPassword} />}
              </fieldset>
              <div className="space-y-1.5 rounded-xl bg-indigo-50 p-3.5 text-indigo-900 dark:bg-indigo-500/10 dark:text-indigo-200">
                {!importing && domain && validPrefix && <p className="break-all">示例 <span className="font-mono">{prefix}<span className="text-indigo-600 dark:text-indigo-300">k7p3x9ma</span>@{domain}</span></p>}
                <p className="flex items-start gap-1.5 leading-5"><ShieldCheck size={15} className="mt-0.5 shrink-0" aria-hidden />
                  {sharedPassword === undefined ? '密码仅在首次创建成功时返回。请在关闭前导出 CSV 或 JSON。'
                    : '导出文件将包含你填写的统一密码，请在关闭前保存并妥善保管。'}
                </p>
              </div>
              {validCount && Number(count) > MAILBOX_BATCH_PAGE && !busy && <p className={hint}>每组最多 {MAILBOX_BATCH_PAGE} 个，共 {Math.ceil(Number(count) / MAILBOX_BATCH_PAGE)} 组。系统将逐组创建，请保持页面打开，完成后可统一导出。</p>}
              {!result && error && <p role="alert" className={invalid}>{error}{uncertain && ' 部分邮箱可能已创建，请重试原批次，避免重复创建。'}</p>}
            </form>}
        </div>
      </div>
    </Modal>
  )
}
