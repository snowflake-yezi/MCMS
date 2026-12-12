import { screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { mockApi, renderConsole } from '../../test/renderConsole'
import { RulesPage } from '../RulesPage'

it('keeps a matching rule mailbox but clears it on a switch to another domain', async () => {
  const user = userEvent.setup()
  mockApi(() => ({ rules: [], domains: [{ name: 'a.test' }, { name: 'b.test' }], mailboxes: [{ address: 'box@a.test' }] }))
  renderConsole(<RulesPage username="admin" />)
  await user.click(screen.getByRole('button', { name: '新建分拣规则' }))
  const mailbox = screen.getByRole('combobox', { name: '限定收件邮箱' })
  const domain = screen.getByRole('combobox', { name: '限定域名' })
  await user.click(mailbox)
  await user.click(await screen.findByRole('option', { name: 'box@a.test' }))
  await user.selectOptions(domain, 'a.test')
  expect(mailbox).toHaveValue('box@a.test')
  await user.selectOptions(domain, 'b.test')
  expect(mailbox).toHaveValue('')
})
