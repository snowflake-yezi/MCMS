import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { UsersPage } from '../UsersPage'
import { mockApi, renderConsole } from '../../test/renderConsole'

async function openUsers() {
  const base = '/api/v1/admin/users'
  const request = mockApi((url, method) => {
    if (method !== 'GET') return { ok: true }
    if (url.pathname.endsWith('/domains')) return { domains: [{ name: 'example.net' }] }
    if (url.pathname.endsWith('/mailboxes')) return { mailboxes: [{ address: 'mail@example.net' }] }
    return { users: [
      { id: 'self', username: 'owner', role: 'super_admin', domainGrants: [], mailboxGrants: {}, enabled: true, activeSessions: 1 },
      { id: 'other', username: 'manager', role: 'domain_admin', enabled: true, activeSessions: 3,
        domainGrants: ['example.net'], mailboxGrants: { 'mail@example.net': 'uid' } },
    ] }
  })
  renderConsole(<UsersPage username="owner" userId="self" />)
  const self = within(await screen.findByRole('row', { name: /owner/ }))
  const other = within(screen.getByRole('row', { name: /manager/ }))
  return { request, self, other, base }
}
it('renders grants and session counts and protects the signed-in account', async () => {
  const { self, other } = await openUsers()
  expect(other.getByText('example.net')).toBeVisible()
  expect(other.getByText('mail@example.net')).toBeVisible()
  expect(other.getByText('3')).toBeVisible()
  expect(self.getByRole('button', { name: '停用' })).toBeDisabled()
  await userEvent.click(self.getByRole('button', { name: '编辑' }))
  expect(screen.getByLabelText('角色')).toBeDisabled()
})
it('creates a domain admin with the selected grant', async () => {
  const { request, base } = await openUsers()
  await userEvent.click(screen.getByRole('button', { name: '创建用户' }))
  await userEvent.type(screen.getByLabelText('用户名'), 'new-admin')
  await userEvent.type(screen.getByLabelText('初始密码'), 'test-only-password')
  await userEvent.selectOptions(screen.getByLabelText('角色'), 'domain_admin')
  await userEvent.click(screen.getByLabelText('example.net'))
  await userEvent.click(screen.getByRole('button', { name: '保存' }))
  expect(request).toHaveBeenCalledWith(new URL(base, 'http://localhost'), 'POST', expect.objectContaining({
    username: 'new-admin', role: 'domain_admin', domainGrants: ['example.net'], mailboxGrants: [],
  }))
})
it('revokes sessions after confirmation', async () => {
  const { request, other, base } = await openUsers()
  await userEvent.click(other.getByRole('button', { name: '撤销会话' }))
  await userEvent.click(screen.getByRole('button', { name: '确认' }))
  expect(request).toHaveBeenCalledWith(new URL(`${base}/other/revoke-sessions`, 'http://localhost'), 'POST', {})
})
