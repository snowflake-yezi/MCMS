import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { mockApi, renderConsole } from '../../test/renderConsole'
import { RelaysPage } from '../RelaysPage'

const relay = { id: 'primary', name: 'Primary', host: 'smtp.example.org', port: 465, security: 'tls', fromRewrite: 'sender@example.org' }

it.each([false, true])('preserves a relay rewrite unless explicitly cleared (clear=%s)', async clear => {
  const request = mockApi(() => ({ relays: [relay], routes: [], domains: [] }))
  renderConsole(<RelaysPage username="owner" />)
  await userEvent.click(await screen.findByTitle('编辑通道'))
  const rewrite = screen.getByLabelText('发件人地址改写 (可选)')
  expect(rewrite).toHaveValue(relay.fromRewrite)
  if (clear) await userEvent.clear(rewrite)
  await userEvent.click(screen.getByRole('button', { name: '保存配置' }))
  await waitFor(() => expect(request).toHaveBeenCalledWith(new URL('http://localhost/api/v1/admin/relays/primary'), 'PUT',
    expect.objectContaining({ fromRewrite: clear ? '' : relay.fromRewrite })))
})

it.each(['relays', 'domains'])('withholds route bindings until the failed %s request succeeds', async failed => {
  let offline = true
  const domain = { id: 'd', name: 'example.org' }
  mockApi(url => {
    if (offline && url.pathname.endsWith(`/${failed}`)) return Response.json({ error: `${failed} 读取失败` }, { status: 503 })
    if (url.pathname.endsWith('/domains')) return { domains: [domain] }
    return { relays: [relay], routes: [{ domainName: domain.name, mode: 'relay', relayId: relay.id }] }
  })
  renderConsole(<RelaysPage username="owner" />)
  expect(await screen.findByRole('alert')).toHaveTextContent(`${failed} 读取失败`)
  expect(screen.queryByRole('combobox')).toBeNull()
  expect(screen.queryByText('暂无托管域名')).toBeNull()
  expect(screen.queryByText('跟随全局默认通道')).toBeNull()
  expect(screen.queryByText('尚未添加发信通道')).toBeNull()
  offline = false
  await userEvent.click(screen.getByText('重试'))
  expect(await screen.findByTitle('编辑通道')).toBeVisible()
  const binding = await screen.findByRole('combobox')
  expect(binding).toBeEnabled()
  expect(binding).toHaveValue(relay.id)
})
