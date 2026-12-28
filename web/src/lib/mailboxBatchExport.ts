import type { BatchResult } from '../api/mailboxBatch'

export type ExportFormat = 'csv' | 'json'
type Credential = { email: string; password: string }

export function batchCredentials({ results }: BatchResult): Credential[] {
  return results.flatMap(({ address, password, error }) =>
    password && !error ? [{ email: address, password }] : [],
  )
}

export function validImapHost(host: string) {
  if (host === '') return true
  if (host.length > 253) return false
  const parts = host.split('.')
  if (/^[\d.]+$/.test(host)) {
    return parts.length === 4 && parts.every(part => /^(0|[1-9]\d{0,2})$/.test(part) && Number(part) <= 255)
  }
  return parts.every(part => /^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$/.test(part))
}

export function validImapPort(port: string) {
  return /^\d{1,5}$/.test(port) && Number(port) >= 1 && Number(port) <= 65535
}

// Quoting alone won't prevent spreadsheet formulas. Never rewrite a password.
export function unsafeCsvCell(value: string) {
  return /[\u0000-\u001f\u007f]/.test(value) || /^[\s\p{Cf}]*[=+\-@＝＋－＠]/u.test(value)
}

export function safeForCsv(accounts: Credential[]) {
  return accounts.every(({ email, password }) => !unsafeCsvCell(email) && !unsafeCsvCell(password))
}

function csvCell(value: string) {
  return '"' + value.replaceAll('"', '""') + '"'
}

export function serializeAccounts(accounts: Credential[], host: string, port: string, format: ExportFormat) {
  if (!accounts.length || !validImapHost(host) || !validImapPort(port)) throw new Error('请核对导出设置。')
  const rows = accounts.map(({ email, password }) => ({ email, password, imap_host: host, imap_port: Number(port) }))
  if (format === 'json') return JSON.stringify(rows, null, 2)
  if (!safeForCsv(accounts)) throw new Error('存在不安全的 CSV 字段，请改用 JSON 导出。')
  return [
    'email,password,imap_host,imap_port',
    ...rows.map(row => [csvCell(row.email), csvCell(row.password), csvCell(row.imap_host), row.imap_port].join(',')),
    '',
  ].join('\r\n')
}

export function downloadAccounts(accounts: Credential[], host: string, port: string, format: ExportFormat) {
  const content = serializeAccounts(accounts, host, port, format)
  const type = format === 'csv' ? 'text/csv;charset=utf-8' : 'application/json'
  const link = document.createElement('a')
  const url = URL.createObjectURL(new Blob([content], { type }))
  try {
    link.href = url
    link.download = 'mailboxes-' + Date.now() + '.' + format
    link.click()
  } finally {
    window.setTimeout(() => URL.revokeObjectURL(url), 0)
  }
}
