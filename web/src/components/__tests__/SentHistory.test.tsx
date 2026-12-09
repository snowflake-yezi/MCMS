import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import type { SentMessageSummary } from '../../api/types'
import { mockApi, renderConsole } from '../../test/renderConsole'
import { SentDetail, SentRow } from '../SentHistory'

const summary: SentMessageSummary = {
  id: 'receipt', mailboxId: 'me@example.org', fromAddress: 'me@example.org', fromName: '',
  to: ['ok@example.net'], cc: [], subject: 'Receipt', snippet: '', relayId: 'r', relayName: 'Local',
  status: 'partial', errorMessage: '', sizeBytes: 12, sentAt: '2026-04-10T12:00:00Z', hasAttachments: false, attachmentCount: 0,
  deliveries: [
    { target: 'first', recipients: ['ok@example.net'], status: 'sent', sentAt: null, error: '' },
    { target: 'second', recipients: ['bad@example.org'], status: 'failed', sentAt: null, error: 'mailbox unavailable' },
  ],
}
it.each([['sent', '已发送'], ['partial', '部分送达'], ['failed', '发送失败'], ['unknown', '结果未知']] as const)('labels %s receipts', (status, label) => {
  render(<SentRow item={{ ...summary, status }} selected={false} onClick={vi.fn()} />)
  expect(screen.getByText(label)).toBeVisible()
})
it('shows destination outcomes and retries only the failed Bcc recipient', async () => {
  const edit = vi.fn()
  mockApi(() => ({ message: { ...summary, bcc: ['bad@example.org'], attachments: [], text: 'body' } }))
  renderConsole(<SentDetail id={summary.id} username="owner" onBack={vi.fn()} onDeleted={vi.fn()} onEdit={edit} />)
  expect(await screen.findByText(/first · ok@example.net/)).toHaveTextContent('已发送')
  expect(screen.getByText(/second · bad@example.org/)).toHaveTextContent('发送失败')
  expect(screen.getByText('mailbox unavailable')).toBeVisible()
  await userEvent.click(screen.getByRole('button', { name: '仅重试失败收件人' }))
  expect(edit).toHaveBeenCalledWith(expect.objectContaining({ retryOf: 'receipt', to: [], cc: [], bcc: ['bad@example.org'] }))
})
