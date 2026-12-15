import { screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { message } from '../../test/fixtures'
import { mockApi, renderConsole } from '../../test/renderConsole'
import { DashboardPage } from '../DashboardPage'

it('links recent mail with the mailbox UID intact', async () => {
  const mailboxUid = 'original+uid&1'
  mockApi(() => ({ domains: {}, mailboxes: {}, messages: {}, recentMessages: [{ ...message, mailboxUid }] }))
  const { router } = renderConsole(<DashboardPage username="admin" superAdmin />, '/overview')
  await userEvent.click(await screen.findByText(message.subject))
  expect(Object.fromEntries(new URLSearchParams(router.state.location.search))).toEqual({ mailbox: message.mailboxId, mailboxUid, message: message.id, folder: 'all' })
})
