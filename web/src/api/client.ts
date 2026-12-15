import type { SentMessage } from './types'

export class ApiError extends Error {
  status: number
  data?: { message?: SentMessage; [field: string]: unknown }
  get code() { return typeof this.data?.code === 'string' ? this.data.code : undefined }
  get body() { return this.data }
  constructor(message: string, status: number, data?: ApiError['data']) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.data = data
  }
}

let activeSessionKey = ''
export function setActiveSessionKey(key: string) { activeSessionKey = key }
export function getActiveSessionKey() { return activeSessionKey }

export async function api<Result>(
  path: string,
  method: 'GET' | 'POST' | 'PATCH' | 'PUT' | 'DELETE' = 'GET',
  value?: object,
  signal?: AbortSignal,
  sessionKey = activeSessionKey,
): Promise<Result> {
  const authenticatedWrite = method !== 'GET' && path.startsWith('/api/v1/') && path !== '/api/v1/login' && path !== '/api/v1/logout'
  if (authenticatedWrite && sessionKey !== activeSessionKey) throw new ApiError('登录会话已变更', 409, { code: 'session_changed' })
  const response = await fetch(path, {
    method,
    credentials: 'same-origin',
    cache: 'no-store',
    headers: { ...(value && { 'Content-Type': 'application/json' }), ...(authenticatedWrite && { 'X-MCMS-Session-Key': sessionKey }) },
    body: value ? JSON.stringify(value) : undefined,
    signal,
  })
  if (response.status === 401 && path !== '/api/v1/login') {
    window.dispatchEvent(new window.Event('mcms-session-expired'))
  }
  if (!response.ok) {
    const body = await response.json().catch(() => null)
    if (response.status === 409 && body?.code === 'session_changed') window.dispatchEvent(new window.Event('mcms-session-changed'))
    const msg =
      body?.error ||
      (response.status === 403
        ? '当前账号没有管理权限。'
        : response.status === 401
          ? '请先登录。'
          : '请求失败，请重试。')
    throw new ApiError(msg, response.status, body)
  }
  if (response.status === 204) return undefined as Result
  return response.json() as Promise<Result>
}
