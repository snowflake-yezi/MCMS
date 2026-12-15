import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { CommandPalette } from '../CommandPalette'
import { mockApi, renderConsole } from '../../test/renderConsole'

it('debounces a bounded server search for a mailbox outside the initial results', async () => {
  const address = 'mailbox-999@example.test'
  const request = mockApi(url => ({ mailboxes: url.searchParams.get('q') === '999' ? [{ id: address, address }] : [] }))
  renderConsole(<CommandPalette username="member" open isAdmin={false} domains={[]} onClose={() => {}} />)
  const dialog = within(screen.getByRole('dialog'))
  for (const value of ['9', '99', '999']) fireEvent.change(dialog.getByRole('textbox'), { target: { value } })
  expect(await dialog.findByText(address)).toBeVisible()
  expect(request.mock.calls.map(([url]) => Object.fromEntries(url.searchParams))).toEqual([{ limit: '20' }, { limit: '20', q: '999' }])
})

it('ignores IME candidate navigation and commits a global search only on a regular Enter', async () => {
  const close = vi.fn()
  mockApi(() => ({ mailboxes: [] }))
  const { router } = renderConsole(<CommandPalette username="member" open isAdmin={false} domains={[]} onClose={close} />)
  const input = screen.getByRole('textbox')
  fireEvent.change(input, { target: { value: '发票' } })
  expect(fireEvent.keyDown(input, { key: 'ArrowDown', isComposing: true })).toBe(true)
  fireEvent.keyDown(input, { key: 'Enter', isComposing: true })
  fireEvent.keyDown(input, { key: 'Enter', keyCode: 229 })
  expect(close).not.toHaveBeenCalled()
  fireEvent.keyDown(input, { key: 'Enter' })
  expect(close).toHaveBeenCalledOnce()
  await waitFor(() => expect(router.state.location.search).toBe(`?q=${encodeURIComponent('发票')}&scope=all`))
})

it('reserves the last result for global search with 15 matching mailboxes', async () => {
  const mailboxes = Array.from({ length: 15 }, (_, i) => ({ address: `team-${i}@example.org` }))
  mockApi(() => ({ mailboxes }))
  const { router } = renderConsole(<CommandPalette username="member" open isAdmin={false} domains={[]} onClose={vi.fn()} />)
  fireEvent.change(screen.getByRole('textbox'), { target: { value: 'team' } })
  expect(await screen.findAllByText(/^team-\d+@example.org$/)).toHaveLength(11)
  fireEvent.click(screen.getByText('在全部邮箱中搜索 “team”'))
  await waitFor(() => expect(router.state.location.search).toBe('?q=team&scope=all'))
})
