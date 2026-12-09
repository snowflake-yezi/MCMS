import type { MailboxItem, MessageDetail } from '../api/types'

export const box: MailboxItem = {
  id: 'me@example.org', address: 'me@example.org',
  aliases: [{ address: 'alias@example.org', enabled: true, localPart: 'alias', domainName: 'example.org', domainId: 'd' }],
}
export const message: MessageDetail = {
  id: 'one', mailboxId: box.id, mailboxUid: 'box-uid', address: box.address,
  from: 'author@example.net', to: box.address, subject: 'Project update', receivedAt: '2026-03-10T12:00:00Z',
  snippet: 'preview', text: 'original body', unread: false, starred: false, hasAttachments: false,
  messageId: '<parent@example.net>', references: ['<root@example.net>'], inReplyTo: [],
  replyTo: ['reply@example.net'], deliveredTo: ['alias@example.org'], toAddresses: [box.address, 'team@EXAMPLE.net'],
  cc: ['team@example.net', 'reply@EXAMPLE.net', 'alias@example.org'], attachments: [], truncated: false,
}
