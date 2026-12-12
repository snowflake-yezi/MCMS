import { fireEvent, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { mockApi, renderConsole } from '../../test/renderConsole'
import { DiagnosticsPage } from '../DiagnosticsPage'

const idle = {
  scheduler: { total: 100, hot: 1, warm: 9, cold: 90, running: 0, queued: 100, overdue: 0, oldestOverdueSec: 0, totalSyncs: 10, errorSyncs: 0, avgSyncMs: 3, backoffCount: 0 },
  usageRefresh: { queued: 0, active: 0, dropped: 0 },
  rules: { queued: 0, executed: 8, errors: 0, dropped: 0 },
  sse: { activeConnections: 3, droppedEvents: 0 },
  webhooks: { pending: 0, retrying: 0, delivering: 0, failed24h: 0, oldestDueSec: 0 },
  database: { poolTotal: 6, poolIdle: 4, poolAcquired: 2, poolMax: 10, largestTables: [{ name: 'mcms_inbox_message', bytes: 1024 }] },
}

it.each([false, true])('shows independent runtime health with queue lag: %s', async (lag) => {
  mockApi((url) => url.pathname === '/api/v1/admin/runtime' ? {
    ...idle,
    scheduler: { ...idle.scheduler, overdue: lag ? 7 : 0, oldestOverdueSec: lag ? 32 : 0 },
    webhooks: { ...idle.webhooks, oldestDueSec: lag ? 45 : 0 },
  } : new Response('{}', { status: 503 }))
  renderConsole(<DiagnosticsPage username="admin" />)
  expect(await screen.findByText('Hot 1 / Warm 9 / Cold 90')).toBeVisible()
  expect(screen.getByText(lag ? '7 个逾期 · 最长 32 秒' : '无逾期')).toBeVisible()
  expect(screen.getByText(lag ? '投递延迟 45 秒' : '无投递延迟')).toBeVisible()
  expect(screen.getByText('SSE 实时连接 3')).toBeVisible()
  expect(screen.getByText('mcms_inbox_message')).toBeVisible()
  expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '20')
})

it('recovers from a runtime error without repeating DNS or TLS probes', async () => {
  let probes = 0
  let samples = 0
  mockApi((url) => {
    if (url.pathname === '/api/v1/admin/diagnostics') {
      probes++
      return { ipv4Addresses: [], ptrRecords: [], dnsbl: [], portChecks: [], tlsChecks: [], telemetry: { uptimeSeconds: 1 } }
    }
    if (url.pathname !== '/api/v1/admin/runtime') throw new Error(url.pathname)
    return ++samples === 1 ? new Response('{"error":"暂时不可用"}', { status: 503 }) : idle
  })
  renderConsole(<DiagnosticsPage username="admin" />)
  const error = await screen.findByRole('alert')
  expect(error).toHaveTextContent('运行状态刷新失败')
  expect(error).toHaveClass('dark:text-rose-400')
  expect(probes).toBe(1)
  fireEvent.click(screen.getByRole('button', { name: '刷新运行状态' }))
  const pool = await screen.findByRole('progressbar')
  expect(pool).toHaveClass('dark:bg-white/10')
  expect(pool.closest('.grid')).toHaveClass('dark:text-zinc-300')
  expect(screen.queryByRole('alert')).toBeNull()
  expect(samples).toBe(2)
  expect(probes).toBe(1)
})

it('shows certificate verification failures and warnings alongside CNs and accepts SAN-only certificates', async () => {
  const certificate = { target: 'mx.test', subject: 'mx.test', sans: ['mx.test'], daysRemaining: 30, latencyMs: 10, chainTrusted: true, hostnameMatches: true }
  mockApi((url) => url.pathname === '/api/v1/admin/runtime' ? idle : ({
    ipv4Addresses: [], ptrRecords: [], dnsbl: [], portChecks: [], telemetry: { uptimeSeconds: 1 },
    tlsChecks: [
      { ...certificate, service: 'SMTP', status: 'warn', detail: '即将过期', daysRemaining: 3 },
      { ...certificate, service: 'HTTPS', status: 'error', detail: '证书主机名错误', hostnameMatches: false },
      { ...certificate, service: 'IMAP', status: 'ok', subject: '', sans: ['imap.test'], detail: '有效' },
    ],
  }))
  renderConsole(<DiagnosticsPage username="admin" />)
  expect(await screen.findByText(/即将过期/)).toBeVisible()
  expect(screen.getByText('证书链：可信 · 主机名：匹配')).toBeVisible()
  expect(screen.getByText(/证书主机名错误/)).toBeVisible()
  expect(screen.getByText('证书链：可信 · 主机名：未通过验证')).toBeVisible()
  expect(screen.getByText('imap.test')).toBeVisible()
  expect(screen.getByText('剩余 30 天')).toBeVisible()
  expect(screen.queryByText(/有效（10ms）/)).toBeNull()
})
