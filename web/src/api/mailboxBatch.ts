import { ApiError, getActiveSessionKey } from './client'

export const MAX_MAILBOX_BATCH = 5000
export const MAILBOX_BATCH_PAGE = 50
const batchPath = '/api/v1/admin/mailboxes/batch'

export interface MailboxBatch {
  domain: string
  count: number
  prefix?: string
  localParts?: string[]
  sharedPassword?: string
}

export interface BatchResult {
  results: { address: string; password?: string; error?: string }[]
  created: number
  failed: number
  imapHost?: string
  imapPort?: number
  nextOffset?: number
  canContinue?: boolean
  passwordMode?: 'shared'
}

export interface BatchProgress {
  processed: number
  created: number
  failed: number
}

function batchHeaders(key: string, sessionKey: string) {
  return { 'X-MCMS-Session-Key': sessionKey, 'Idempotency-Key': key }
}

// Progress is advisory. A failed read must never trigger the POST's session or retry handling.
export function watchMailboxBatchProgress(
  key: string, sessionKey: string, offset: number, size: number,
  onProgress: (progress: BatchProgress) => void,
) {
  let last: BatchProgress = { processed: 0, created: 0, failed: 0 }
  let pending: AbortController | undefined

  async function poll() {
    if (sessionKey !== getActiveSessionKey()) return stop()
    // A slow GET expires at the next tick, independently of the POST.
    if (pending) {
      pending.abort()
      onProgress(last)
    }
    pending = new AbortController()
    const { signal } = pending
    let data: BatchProgress | undefined
    try {
      const response = await fetch(batchPath + '/progress?offset=' + offset, {
        method: 'GET',
        credentials: 'same-origin',
        cache: 'no-store',
        redirect: 'error',
        headers: batchHeaders(key, sessionKey),
        signal,
      })
      if (!signal.aborted && response.status === 200) data = await response.json()
    } catch {
      // Keep the last verified counts, including on malformed JSON or network errors.
    }
    if (signal.aborted) return
    if (sessionKey !== getActiveSessionKey()) return stop()
    pending = undefined
    if (data) {
      const { processed, created, failed } = data
      if (Number.isInteger(processed) && processed <= size &&
        Number.isInteger(created) && created >= last.created && Number.isInteger(failed) && failed >= last.failed &&
        processed === created + failed) {
        last = { processed, created, failed }
      }
    }
    onProgress(last)
  }

  const timer = window.setInterval(poll, 1500)
  function stop() {
    window.clearInterval(timer)
    pending?.abort()
  }
  return stop
}

export function batchKey() {
  if (crypto.randomUUID) return crypto.randomUUID()
  // randomUUID is unavailable on some private HTTP deployments.
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6] & 0x0f) | 0x40
  bytes[8] = (bytes[8] & 0x3f) | 0x80
  const hex = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
  return [hex.slice(0, 8), hex.slice(8, 12), hex.slice(12, 16), hex.slice(16, 20), hex.slice(20)].join('-')
}

function validResult(data: BatchResult & { total?: number; offset?: number }, batch: MailboxBatch, offset: number) {
  const size = Math.min(batch.count - offset, MAILBOX_BATCH_PAGE)
  if (!Array.isArray(data?.results) || data.results.length !== size) return false
  if (data.passwordMode !== (batch.sharedPassword === undefined ? undefined : 'shared')) return false
  if (batch.localParts && (typeof data.canContinue !== 'boolean' || data.nextOffset !== undefined)) return false
  if (batch.count > MAILBOX_BATCH_PAGE && (data.total !== batch.count || data.offset !== offset)) return false
  if (data.nextOffset !== undefined && (data.nextOffset !== offset + size || data.nextOffset >= batch.count)) return false
  let failed = 0
  const seen = new Set<string>()
  for (const [i, item] of data.results.entries()) {
    if (typeof item?.address !== 'string' || (item.error != null && typeof item.error !== 'string')) return false
    if (data.passwordMode === 'shared' && item.password !== undefined) return false
    if (batch.localParts && item.address !== batch.localParts[i] + '@' + batch.domain) return false
    if (item.error) {
      failed++
      continue
    }
    const [local, domain, extra] = item.address.split('@')
    if (!local || /\s/.test(local) || domain !== batch.domain || extra !== undefined || seen.has(local)) return false
    seen.add(local)
    if (item.password != null && typeof item.password !== 'string') return false
  }
  return data.failed === failed && data.created === size - failed
}

// The shared api() cannot attach the required Idempotency-Key header.
export async function createMailboxBatch(batch: MailboxBatch, key: string, signal: AbortSignal, sessionKey: string, offset = 0): Promise<BatchResult> {
  if (sessionKey !== getActiveSessionKey()) throw new ApiError('登录会话已变更', 409, { code: 'session_changed' })
  if (!Number.isInteger(batch.count) || batch.count < 1 || batch.count > MAX_MAILBOX_BATCH ||
    !Number.isInteger(offset) || offset < 0 || offset >= batch.count || offset % MAILBOX_BATCH_PAGE !== 0) {
    throw new ApiError('批量数量或进度不正确。', 400)
  }
  const response = await fetch(batchPath + (offset ? '?offset=' + offset : ''), {
    method: 'POST',
    credentials: 'same-origin',
    cache: 'no-store',
    redirect: 'error',
    headers: {
      'Content-Type': 'application/json',
      ...batchHeaders(key, sessionKey),
    },
    body: JSON.stringify(batch),
    signal,
  })
  const data = await response.json().catch(() => null)
  if (sessionKey !== getActiveSessionKey()) throw new ApiError('登录会话已变更', 409, { code: 'session_changed' })
  if (response.status === 401) window.dispatchEvent(new Event('mcms-session-expired'))
  if (response.status === 409 && data?.code === 'session_changed') window.dispatchEvent(new Event('mcms-session-changed'))
  if (!response.ok) {
    const fallback = response.status === 403 ? '当前账号没有管理权限。'
      : response.status === 401 ? '请先登录。' : '批量创建失败，请重试。'
    throw new ApiError(typeof data?.error === 'string' && data.error ? data.error : fallback, response.status, data)
  }
  if (response.status !== 200 || !validResult(data, batch, offset)) throw new ApiError('批量创建结果不完整，请核对邮箱列表。', 502)
  const replayed = response.headers.get('X-Idempotency-Replayed') === 'true'
  const { results, created, failed, imapHost, imapPort, nextOffset, canContinue, passwordMode } = data as BatchResult
  return {
    created, failed, imapHost, imapPort, nextOffset, canContinue, passwordMode,
    // A matching acknowledgement binds the user's local input to successful rows only.
    results: results.map(({ address, password, error }) => ({
      address, error, password: error ? undefined : batch.sharedPassword ?? (replayed ? undefined : password),
    })),
  }
}
