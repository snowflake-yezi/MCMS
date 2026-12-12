import { screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { mockApi, renderConsole } from '../../test/renderConsole'
import { DiagnosticsPage } from '../DiagnosticsPage'

it('shows certificate verification failures and warnings alongside CNs and accepts SAN-only certificates', async () => {
  const certificate = { target: 'mx.test', subject: 'mx.test', sans: ['mx.test'], daysRemaining: 30, latencyMs: 10, chainTrusted: true, hostnameMatches: true }
  mockApi(() => ({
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
