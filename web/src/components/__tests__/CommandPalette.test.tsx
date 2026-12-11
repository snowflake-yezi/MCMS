import { fireEvent, screen, within } from '@testing-library/react'
import { expect, it } from 'vitest'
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
