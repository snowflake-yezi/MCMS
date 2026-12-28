import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { MailboxesPage } from '../MailboxesPage'
import { box } from '../../test/fixtures'
import { mockApi, renderConsole } from '../../test/renderConsole'

const GB = 1024 ** 3
const button = (name: string) => screen.getByRole('button', { name })

function openPage(superAdmin = false, path = '/mailboxes', mailbox = box, allowedDomains?: string[]) {
  const request = mockApi((url, method, body) => {
    if (url.pathname.endsWith('/domains')) return { domains: [{ id: 'd', name: 'example.org', enabled: true, effectiveDefaultQuotaBytes: GB }] }
    if (url.pathname.endsWith('/mailbox-defaults')) return { defaultQuotaBytes: GB }
    if (method === 'POST') return { mailbox: { address: 'new@example.org', quotaBytes: body.quotaBytes ?? GB, description: body.description } }
    const second = url.searchParams.get('offset') === '50'
    return { mailboxes: [second ? { ...box, address: 'later@example.org' } : mailbox], total: 60, totalAll: 75, hasMore: !second,
      defaultQuotaBytes: GB, domains: [{ name: 'example.org', count: 75, unreadCount: 12 }],
      summary: { total: 300, unread: 12, mailboxCount: 75, aliasCount: 40, usedBytes: GB, quotaBytes: 8 * GB } }
  })
  renderConsole(<MailboxesPage username="owner" superAdmin={superAdmin} allowedDomains={allowedDomains} />, path)
  return request
}

it.each([false, true])('creates a mailbox with inherited or explicit quota (explicit=%s)', async explicit => {
  const request = openPage(false, '/mailboxes?create=1')
  const dialog = within(screen.getByRole('dialog', { name: '创建邮箱账号' }))
  expect(await dialog.findByText('本域默认配额：1 GB（继承全站默认）')).toBeVisible()
  expect(dialog.getByRole('button', { name: '遵循默认 · 1 GB' })).toHaveAttribute('aria-pressed', 'true')
  await userEvent.type(dialog.getByLabelText('邮箱地址'), 'New')
  const password = 'Unique-password-123'
  await userEvent.type(dialog.getByLabelText(/独立邮箱密码/), password)
  if (explicit) {
    await userEvent.click(dialog.getByRole('button', { name: '1 GB' }))
    await userEvent.type(dialog.getByLabelText(/账号用途备注/), 'Billing')
  }
  await userEvent.click(button('确认创建邮箱'))
  expect(request).toHaveBeenCalledWith(new URL('http://localhost/api/v1/admin/domains/d/mailboxes'), 'POST', {
    localPart: 'new', password, ...(explicit && { quotaBytes: GB, description: 'Billing' }),
  })
  expect(await dialog.findByText('new@example.org')).toBeVisible()
  expect(dialog.getByText('已应用配额：1 GB')).toBeVisible()
  if (explicit) expect(dialog.getByText('Billing')).toBeVisible()
  expect(button('复制账号与密码')).toBeVisible()
  expect(button('进入收件箱 →')).toBeVisible()
  await userEvent.click(button('继续创建下一个'))
  expect(dialog.getByLabelText(/独立邮箱密码/)).toHaveValue('')
})

it('paginates and sends the current filter and sort while preserving global totals', async () => {
  const request = openPage()
  const latest = () => Object.fromEntries(request.mock.calls.filter(([url]) => url.pathname === '/api/v1/mailboxes').at(-1)![0].searchParams)
  await screen.findByText('75 个账号 · 40 个别名')
  await userEvent.click(button('下一页'))
  expect(await screen.findByText('later@example.org')).toBeVisible()
  expect(latest()).toMatchObject({ offset: '50', limit: '50' })
  expect(screen.getByText('300 封 · 12 未读')).toBeVisible()
  expect(screen.getByText('显示第 51–60 项，共 60 个邮箱')).toBeVisible()
  await userEvent.selectOptions(screen.getByLabelText('按域名筛选'), 'example.org')
  expect(latest()).toMatchObject({ offset: '0', domain: 'example.org' })
  await userEvent.click(button('仅看未读'))
  for (const sort of ['usage', 'unread']) {
    await userEvent.selectOptions(screen.getByLabelText('排序方式'), sort)
    expect(latest()).toMatchObject({ sort, unreadOnly: 'true' })
  }
  fireEvent.change(screen.getByPlaceholderText('搜索邮箱、备注或别名…'), { target: { value: 'billing' } })
  await waitFor(() => expect(latest()).toMatchObject({ q: 'billing', domain: 'example.org', sort: 'unread', unreadOnly: 'true' }))
})

it('opens row actions in a portal, dismisses them, and routes settings to a dialog', async () => {
  openPage()
  const manage = await screen.findByRole('button', { name: '管理' })
  await userEvent.click(manage)
  const menu = screen.getByRole('menu')
  fireEvent.scroll(menu)
  expect(menu).toBeVisible()
  fireEvent.scroll(window)
  expect(screen.queryByRole('menu')).toBeNull()
  await userEvent.click(manage)
  const reopened = screen.getByRole('menu')
  expect(reopened.parentElement).toBe(document.body)
  expect(within(reopened).getAllByRole('menuitem').map(item => item.textContent)).toEqual([
    '存储配额与备注', '管理别名1', '假期自动回复', '重置密码', '客户端配置',
  ])
  await userEvent.keyboard('{Escape}')
  expect(screen.queryByRole('menu')).toBeNull()
  expect(manage).toHaveFocus()
  await userEvent.click(manage)
  fireEvent.mouseDown(document.body)
  expect(screen.queryByRole('menu')).toBeNull()
  await userEvent.click(manage)
  await userEvent.click(screen.getByRole('menuitem', { name: '存储配额与备注' }))
  expect(screen.getByRole('dialog', { name: '邮箱配额与账号备注' })).toBeVisible()
  await userEvent.keyboard('{Escape}')
})

function openDeletePage(failSecond = false) {
  const rows = ['first', 'second', 'third'].map(id => ({ id, address: id + '@example.org', mailboxUid: 'uid-' + id }))
  const calls: string[] = []
  mockApi((url, method) => {
    if (url.pathname.endsWith('/domains')) return { domains: [] }
    if (method === 'DELETE') {
      const name = decodeURIComponent(url.pathname.split('/').at(-1)!)
      calls.push(name + ':' + url.searchParams.get('mailboxUid'))
      if (failSecond && calls.length === 2) return Response.json({ error: '邮箱已变更' }, { status: 409 })
      rows.splice(rows.findIndex(row => row.address === name), 1)
      return { deleted: true, address: name }
    }
    return { mailboxes: [...rows], total: rows.length }
  })
  renderConsole(<MailboxesPage username="owner" />, '/mailboxes')
  return calls
}

it('exposes single deletion and submits the selected identity only after confirmation', async () => {
  const calls = openDeletePage()
  const remove = await screen.findByRole('button', { name: '删除 first@example.org' })
  await userEvent.click(remove)
  await userEvent.click(button('取消'))
  expect(calls).toEqual([])
  await userEvent.click(remove)
  await userEvent.click(button('确认永久删除'))
  await waitFor(() => expect(remove).not.toBeInTheDocument())
  expect(calls).toEqual(['first@example.org:uid-first'])
})

it('limits bulk deletion to the checked rows and clears the selection when filters change', async () => {
  const calls = openDeletePage()
  const all = await screen.findByLabelText('全选本页邮箱')
  await userEvent.click(all)
  await userEvent.click(button('仅看未读'))
  expect(button('批量删除')).toBeDisabled()
  await userEvent.click(all)
  await userEvent.click(screen.getByLabelText('选择 second@example.org'))
  expect(all).toBePartiallyChecked()
  await userEvent.click(button('批量删除（2）'))
  const dialog = within(screen.getByRole('dialog'))
  expect(dialog.queryByText('second@example.org')).toBeNull()
  expect(calls).toEqual([])
  await userEvent.click(dialog.getByRole('button', { name: '确认删除 2 个邮箱' }))
  await waitFor(() => expect(calls).toHaveLength(2))
  expect(calls).toEqual(['first@example.org:uid-first', 'third@example.org:uid-third'])
  expect(await screen.findByText('second@example.org')).toBeVisible()
})

it('stops after a failed deletion and reports the confirmed count without retrying', async () => {
  const calls = openDeletePage(true)
  await userEvent.click(await screen.findByLabelText('全选本页邮箱'))
  await userEvent.click(button('批量删除（3）'))
  await userEvent.click(button('确认删除 3 个邮箱'))
  expect(await screen.findByRole('alert')).toHaveTextContent('已确认删除 1 个')
  expect(screen.getByRole('alert')).toHaveTextContent('邮箱已变更')
  expect(calls).toEqual(['first@example.org:uid-first', 'second@example.org:uid-second'])
})

it('saves the super admin default policy', async () => {
  const request = openPage(true)
  await waitFor(() => expect(button('默认配额策略')).toBeEnabled())
  await userEvent.click(button('默认配额策略'))
  await userEvent.click(button('2 GB'))
  await userEvent.click(button('保存策略'))
  expect(request).toHaveBeenCalledWith(new URL('http://localhost/api/v1/admin/mailbox-defaults'), 'PUT', { defaultQuotaBytes: 2 * GB })
})

it('shows a read-only global default to domain admins', async () => {
  const request = openPage(false, '/mailboxes', { ...box, id: 'm@managed.test', address: 'm@managed.test' }, ['managed.test'])
  expect(await screen.findByText('全站默认配额：1 GB')).toBeVisible()
  expect(screen.getByText('m@managed.test')).toBeVisible()
  expect(request.mock.calls.find(([url]) => url.pathname === '/api/v1/mailboxes')?.[0].searchParams.get('managed')).toBe('true')
  expect(screen.queryByRole('button', { name: '默认配额策略' })).toBeNull()
})

it.each([262144, 500 * 1024 ** 2])('preserves a %i-byte quota on description-only edits', async quotaBytes => {
  const request = openPage(false, '/mailboxes', { ...box, quotaBytes })
  await userEvent.click(await screen.findByRole('button', { name: '管理' }))
  await userEvent.click(screen.getByRole('menuitem', { name: '存储配额与备注' }))
  await userEvent.type(screen.getByPlaceholderText(/客服工单专用/), 'Support')
  await userEvent.click(button('保存至 Stalwart'))
  expect(request).toHaveBeenCalledWith(new URL(`http://localhost/api/v1/admin/mailboxes/${encodeURIComponent(box.id)}/settings`), 'PATCH', { description: 'Support' })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

it.each(['dom-b', 'b.test', 'missing'])('resolves a cold create link for %s before provisioning', async requested => {
  let resolveDomains!: (value: unknown) => void
  const domains = new Promise(resolve => { resolveDomains = resolve })
  const request = mockApi((url, method) => {
    if (url.pathname.endsWith('/domains')) return domains
    if (method === 'POST') return { mailbox: { id: 'sales@b.test', address: 'sales@b.test' } }
    return { mailboxes: [] }
  })
  renderConsole(<MailboxesPage username="owner" />, `/mailboxes?create=1&domain=${requested}`)
  const dialog = within(screen.getByRole('dialog'))
  expect(dialog.getByRole('status', { name: '正在加载域名' })).toBeVisible()
  expect(button('确认创建邮箱')).toBeDisabled()
  resolveDomains({ domains: [{ id: 'dom-a', name: 'a.test' }, { id: 'dom-b', name: 'b.test' }] })
  const select = await dialog.findByLabelText('所属域名')
  fireEvent.change(dialog.getByLabelText('邮箱地址'), { target: { value: 'sales' } })
  fireEvent.change(dialog.getByLabelText(/独立邮箱密码/), { target: { value: 'Unique-password-123' } })
  if (requested === 'missing') {
    expect(select).toHaveValue('')
    expect(dialog.getByRole('alert')).toHaveTextContent('指定的域名不可用或已暂停，请手动选择一个启用中的域名')
    expect(button('确认创建邮箱')).toBeDisabled()
    await userEvent.selectOptions(select, 'dom-b')
  }
  expect(select).toHaveValue('dom-b')
  await userEvent.click(button('确认创建邮箱'))
  expect(request.mock.calls.filter(([,method]) => method === 'POST').map(([url]) => url.pathname)).toEqual(['/api/v1/admin/domains/dom-b/mailboxes'])
})

it('validates prefixes and the rounded custom quota before enabling create', async () => {
  openPage(false, '/mailboxes?create=1')
  const dialog = within(screen.getByRole('dialog'))
  const prefix = await dialog.findByLabelText('邮箱地址')
  fireEvent.change(dialog.getByLabelText(/独立邮箱密码/), { target: { value: 'Unique-password-123' } })
  for (const value of ['_sales', 'sales!', 'a..b', 'sales.']) {
    fireEvent.change(prefix, { target: { value } })
    expect(dialog.getByText(/前缀格式无效/)).toBeVisible()
    expect(button('确认创建邮箱')).toBeDisabled()
  }
  fireEvent.change(prefix, { target: { value: 'sales+1' } })
  await userEvent.click(button('自定义'))
  const mb = dialog.getByRole('spinbutton')
  expect(mb).toHaveAccessibleName(/上限 10 TB/)
  for (const value of ['', '-1', '0', '10485761', '10485760.000001']) {
    fireEvent.change(mb, { target: { value } })
    expect(button('确认创建邮箱')).toBeDisabled()
  }
  fireEvent.change(mb, { target: { value: '10485760' } })
  expect(button('确认创建邮箱')).toBeEnabled()
})
