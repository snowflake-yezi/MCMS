import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { box } from '../../test/fixtures'
import { mockApi, renderConsole } from '../../test/renderConsole'
import { DomainsPage } from '../DomainsPage'
import { MailboxesPage } from '../MailboxesPage'

const domain = { id: 'd', name: 'example.org', enabled: true, allocationEnabled: true, mailboxCount: 1, effectiveDefaultQuotaBytes: 0 }

it('changes only allocation and keeps the domain and existing mailboxes available', async () => {
  const user = userEvent.setup()
  let current = domain
  const request = mockApi((url, method, body) => {
    if (method === 'PATCH') {
      current = { ...current, allocationEnabled: Boolean(body.allocationEnabled) }
      return { domain: current }
    }
    if (url.pathname.endsWith('/domains')) return { domains: [current] }
    if (url.pathname.endsWith('/mailboxes')) return { mailboxes: [box] }
    if (url.pathname.endsWith('/dns')) return { records: [], checks: [] }
    return {}
  })
  renderConsole(<DomainsPage username="scoped" superAdmin={false} />, '/domains?selected=d')
  const settings = await screen.findByRole('button', { name: '路由与域名状态' })
  expect(screen.getByRole('button', { name: '创建邮箱' })).toBeEnabled()
  await user.click(screen.getByRole('button', { name: '新邮箱分配已开启' }))
  await user.click(screen.getByRole('switch', { name: '新邮箱分配', checked: true }))
  expect(await screen.findByRole('switch', { name: '新邮箱分配', checked: false })).toBeEnabled()
  expect(screen.getByText('运行中')).toBeVisible()
  expect(screen.getByRole('button', { name: '新邮箱分配已关闭' })).toBeVisible()
  expect(screen.queryByRole('button', { name: '创建邮箱' })).toBeNull()
  await user.click(screen.getByRole('button', { name: /域内邮箱/ }))
  expect(await screen.findByText(box.address)).toBeVisible()
  expect(screen.queryByRole('button', { name: '在此域名下创建邮箱' })).toBeNull()
  await user.click(settings)
  await user.click(screen.getByRole('switch', { name: '新邮箱分配', checked: false }))
  expect(await screen.findByRole('button', { name: '创建邮箱' })).toBeEnabled()
  expect(request.mock.calls.filter(([, method]) => method === 'PATCH').map(([url, , body]) => [url.pathname, body])).toEqual([
    ['/api/v1/admin/domains/d', { allocationEnabled: false }],
    ['/api/v1/admin/domains/d', { allocationEnabled: true }],
  ])
})

it('requires a manual selection when a create link targets a closed domain', async () => {
  mockApi(url => url.pathname.endsWith('/domains') ? { domains: [
    { ...domain, allocationEnabled: false },
    { ...domain, id: 'paused', name: 'paused.test', enabled: false },
    { ...domain, id: 'other', name: 'other.test' },
  ] } : { mailboxes: [] })
  renderConsole(<MailboxesPage username="scoped" />, '/mailboxes?create=1&domain=example.org')
  const dialog = within(screen.getByRole('dialog', { name: '创建邮箱账号' }))
  const select = await dialog.findByLabelText('所属域名')
  expect(select).toHaveValue('')
  expect(dialog.getByRole('alert')).toHaveTextContent('指定的域名已关闭新邮箱分配')
  expect(dialog.getByRole('button', { name: '确认创建邮箱' })).toBeDisabled()
  expect(within(select).getAllByRole('option').map(option => option.textContent)).toEqual(['请选择域名', 'other.test'])
  await userEvent.selectOptions(select, 'other')
  expect(select).toHaveValue('other')
  expect(dialog.queryByRole('alert')).toBeNull()
})

it('points to domain settings when all domains are closed for allocation', async () => {
  mockApi(url => url.pathname.endsWith('/domains') ? { domains: [{ ...domain, allocationEnabled: false }] } : { mailboxes: [] })
  const { router } = renderConsole(<MailboxesPage username="scoped" />, '/mailboxes?create=1')
  expect(await screen.findByText(/当前没有可分配新邮箱的域名/)).toBeVisible()
  expect(screen.getByRole('button', { name: '确认创建邮箱' })).toBeDisabled()
  await userEvent.click(screen.getByRole('button', { name: '前往域名管理' }))
  expect(router.state.location.pathname).toBe('/domains')
  expect(router.state.location.search).toBe('')
})
