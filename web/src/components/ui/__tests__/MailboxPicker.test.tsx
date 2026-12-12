import { useState } from 'react'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { mockApi, renderConsole } from '../../../test/renderConsole'
import { MailboxPicker } from '../MailboxPicker'

const address = 'sales@example.net'
const box = { address, id: address, aliases: [{ address: 'team@example.net', enabled: true }] }

it('pages through all 31 matches and commits the exact address from a ranked search', async () => {
  const user = userEvent.setup()
  const change = vi.fn()
  const target = { address: 'sales@example.org' }
  const other = Array.from({ length: 30 }, (_, i) => ({ address: `${String(i + 1).padStart(2, '0')}${target.address}` }))
  const calls = mockApi(({ searchParams }) => {
    const rows = searchParams.get('q') === target.address ? [target, ...other] : [...other, target]
    const start = Number(searchParams.get('offset'))
    return { mailboxes: rows.slice(start, start + 30), hasMore: !start }
  })
  renderConsole(<MailboxPicker username="admin" label="邮箱" value="" onChange={change} />)
  const input = screen.getByRole('combobox')
  await user.click(input)
  fireEvent.change(input, { target: { value: 'sales' } })
  await user.click(await screen.findByRole('button', { name: '加载更多' }))
  await screen.findByRole('option', { name: target.address })
  expect(Object.fromEntries(calls.mock.calls.at(-1)![0].searchParams)).toEqual({ q: 'sales', limit: '30', offset: '30' })
  expect(screen.getAllByRole('option')).toHaveLength(31)
  await user.keyboard('{ArrowUp}{Enter}')
  expect(change).toHaveBeenCalledWith(target.address, target)
  await user.click(input)
  fireEvent.change(input, { target: { value: target.address } })
  await waitFor(() => expect(screen.getAllByRole('option')[0]).toHaveTextContent(/^sales@example.org$/))
  await user.keyboard('{Enter}')
  expect(change).toHaveBeenNthCalledWith(2, target.address, target)
})

it('does not commit a different address implicitly or propagate picker shortcuts', async () => {
  const change = vi.fn()
  const bubble = vi.fn()
  mockApi(() => ({ mailboxes: [box] }))
  renderConsole(<div onKeyDown={bubble}><MailboxPicker username="admin" label="邮箱" value="" onChange={change} /></div>)
  const input = screen.getByRole('combobox')
  fireEvent.change(input, { target: { value: 'ales@example.net' } })
  await screen.findByRole('option')
  fireEvent.keyDown(input, { key: 'Enter', ctrlKey: true })
  fireEvent.keyDown(input, { key: 'Enter', metaKey: true })
  expect(change).not.toHaveBeenCalled()
  fireEvent.keyDown(input, { key: 'ArrowDown' })
  fireEvent.keyDown(input, { key: 'ArrowUp' })
  fireEvent.keyDown(input, { key: 'Enter' })
  expect(change).toHaveBeenCalledWith(address, box)
  fireEvent.click(input)
  fireEvent.keyDown(input, { key: 'Escape' })
  expect(bubble).not.toHaveBeenCalled()
})

it('switches domains without keeping previous pages or highlights', async () => {
  const change = vi.fn()
  const calls = mockApi(({ searchParams }) => ({ mailboxes: [{ address: `box@${searchParams.get('domain')}` }] }))
  function Picker() {
    const [domain, setDomain] = useState('a.test')
    return <><button onClick={() => setDomain('b.test')}>Switch</button>
      <MailboxPicker username="admin" label="邮箱" value="" domain={domain} onChange={change} /></>
  }
  renderConsole(<Picker />)
  const input = screen.getByRole('combobox')
  fireEvent.click(input)
  await screen.findByText('box@a.test')
  fireEvent.keyDown(input, { key: 'ArrowDown' })
  fireEvent.click(screen.getByText('Switch'))
  await screen.findByText('box@b.test')
  expect(screen.queryByText('box@a.test')).toBeNull()
  expect(input).not.toHaveAttribute('aria-activedescendant')
  expect(calls.mock.calls.at(-1)![0].searchParams.get('domain')).toBe('b.test')
})

it('queries only while open, debounces scoped searches and selects with the keyboard', async () => {
  const user = userEvent.setup()
  const change = vi.fn()
  const calls = mockApi(url => ({ mailboxes: url.searchParams.get('q') === 'team' ? [box] : [] }))
  renderConsole(<MailboxPicker username="admin" label="发件邮箱" domain="example.net" managed value="" onChange={change} />)
  expect(calls).not.toHaveBeenCalled()
  const input = screen.getByRole('combobox', { name: '发件邮箱' })
  await user.click(input)
  expect(await screen.findByText('没有匹配的邮箱')).toBeVisible()
  await user.type(input, 'team')
  expect(await screen.findByRole('option', { name: address })).toBeVisible()
  expect(calls.mock.calls.map(([url]) => Object.fromEntries(url.searchParams))).toEqual([
    { domain: 'example.net', managed: 'true', limit: '30' },
    { q: 'team', domain: 'example.net', managed: 'true', limit: '30' },
  ])
  await user.keyboard('{ArrowDown}{Enter}')
  expect(change).toHaveBeenCalledWith(address, box)
  expect(input).toHaveAttribute('aria-expanded', 'false')
})

it('hydrates an off-page value with an exact lookup and supports clearing it', async () => {
  const user = userEvent.setup()
  const change = vi.fn()
  const hydrate = vi.fn()
  const calls = mockApi(url => ({ mailboxes: url.searchParams.has('address') ? [box] : [] }))
  renderConsole(<MailboxPicker username="admin" label="路由" clearLabel="关闭 Catch-all" value={address} onChange={change} onHydrate={hydrate} />)
  await waitFor(() => expect(hydrate).toHaveBeenCalledWith(box))
  expect(Object.fromEntries(calls.mock.calls[0][0].searchParams)).toEqual({ address, limit: '1' })
  const input = screen.getByRole('combobox')
  expect(input).toHaveValue(address)
  await user.click(input)
  await user.click(screen.getByRole('option', { name: '关闭 Catch-all' }))
  expect(change).toHaveBeenCalledWith('', undefined)
})

it('dismisses with Escape and outside clicks without committing a search', async () => {
  const user = userEvent.setup()
  const change = vi.fn()
  mockApi(() => ({ mailboxes: [box] }))
  renderConsole(<MailboxPicker username="admin" label="邮箱" value="" onChange={change} />)
  const input = screen.getByRole('combobox')
  await user.click(input)
  await screen.findByRole('option')
  await user.keyboard('{Escape}')
  expect(screen.queryByRole('listbox')).toBeNull()
  await user.click(input)
  await user.click(document.body)
  expect(screen.queryByRole('listbox')).toBeNull()
  expect(change).not.toHaveBeenCalled()
})
