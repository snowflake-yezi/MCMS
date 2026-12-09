import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { mockApi, renderConsole } from '../../test/renderConsole'
import { DomainsPage } from '../DomainsPage'

it('refreshes detection, then applies a manual shared entry to the DNS table', async () => {
  const base = '/api/v1/admin/ingress'
  const settings = { updatedAt: '2025-03-01T12:00:00Z', mxHost: '', envMxHost: 'mx.other.test', effectiveMxHost: 'mx.other.test', ipMode: 'auto',
    manualAddresses: '', envAddresses: '1.1.1.1', detectedAddresses: '', effectiveAddresses: '1.1.1.1', ipSource: 'env' }
  const request = mockApi((url, method, body) => {
    if (url.pathname.endsWith('/domains')) return { domains: [{ id: 'd', name: 'mail.example.net', enabled: true }] }
    if (url.pathname.endsWith('/dns')) {
      const row = { type: 'A', name: settings.effectiveMxHost, value: settings.effectiveAddresses }
      return { records: [row], checks: settings.ipMode === 'auto' ? [{ ...row, status: 'ok' }] : [] }
    }
    if (url.pathname.endsWith('/detect')) Object.assign(settings, { manualAddresses: '1.0.0.1', updatedAt: '2025-03-02T12:00:00Z', detectedAddresses: '9.9.9.9', effectiveAddresses: '9.9.9.9', ipSource: 'detected' })
    if (method === 'PUT') Object.assign(settings, body, { effectiveAddresses: body.manualAddresses, ipSource: 'manual' })
    return settings
  })
  renderConsole(<DomainsPage username="owner" superAdmin />)
  expect(await screen.findByText(/共享入口已生效/)).toBeVisible()
  settings.mxHost = 'fresh.example.org'
  await userEvent.click(screen.getByRole('button', { name: '邮局入口设置' }))
  const modal = within(screen.getByRole('dialog'))
  const mx = modal.getByLabelText('MX 收信主机名')
  await waitFor(() => expect(mx).toHaveValue('fresh.example.org'))
  await userEvent.clear(mx)
  await userEvent.type(mx, 'edited.example.org')
  expect(modal.getByText(/25 端口 STARTTLS/)).toBeVisible()
  await userEvent.click(modal.getByRole('button', { name: '立即重新探测' }))
  expect(await modal.findByText('最近探测：9.9.9.9')).toBeVisible()
  expect(request).toHaveBeenCalledWith(new URL(`${base}/detect`, 'http://localhost'), 'POST', {})
  await userEvent.click(modal.getByLabelText('手动指定 IPv4 / IPv6'))
  expect(mx).toHaveValue('edited.example.org')
  expect(modal.getByPlaceholderText('例如 8.163.44.53')).toHaveValue('1.0.0.1')
  await userEvent.clear(modal.getByPlaceholderText('例如 8.163.44.53'))
  await userEvent.type(modal.getByPlaceholderText('例如 8.163.44.53'), '8.8.8.8')
  await userEvent.click(modal.getByRole('button', { name: '保存' }))
  expect(request).toHaveBeenCalledWith(new URL(base, 'http://localhost'), 'PUT', { expectedUpdatedAt: '2025-03-02T12:00:00Z', mxHost: 'edited.example.org', ipMode: 'manual', manualAddresses: '8.8.8.8' })
  const row = within(await screen.findByRole('row', { name: /8\.8\.8\.8/ }))
  expect(row.getByText('邮局共享入口')).toBeVisible()
  expect(row.getByText(/需在对应根域配置一次/)).toBeVisible()
})
