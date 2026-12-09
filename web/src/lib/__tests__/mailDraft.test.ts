import { expect, it } from 'vitest'
import { quotedDraft } from '../quotedDraft'
import { box, message } from '../../test/fixtures'
import { composeBody, hasRemoteImages, localDayBound, replyAllFields, replyFields } from '../mailDraft'

it('uses Reply-To and the authorized delivery alias while preserving ancestry', () => {
  expect(replyFields(message, box, message.from)).toEqual({ fromAddress: 'alias@example.org', to: ['reply@example.net'],
    inReplyTo: message.messageId, references: '<root@example.net> <parent@example.net>' })
  expect(replyFields({ ...message, deliveredTo: ['other@example.org'], replyTo: [], cc: [] }, box, message.from))
    .toMatchObject({ fromAddress: box.address, to: [message.from] })
})
it('excludes self, aliases and duplicate domains across To and Cc on reply-all', () => {
  expect(replyAllFields(message, box, message.from)).toMatchObject({ to: ['reply@example.net'], cc: ['team@EXAMPLE.net'] })
})
it('forwards a quote without inheriting the recipients or thread headers', () => {
  const draft = quotedDraft({ ...message, subject: 'Fwd: agenda' }, false)
  expect(draft).toMatchObject({ fromMailbox: box.id, subject: 'Fwd: agenda', to: [], text: expect.stringContaining(message.text) })
  expect(draft.inReplyTo).toBeUndefined()
  expect(draft.references).toBeUndefined()
})
it('submits only the active body', () => {
  expect(composeBody(true, 'plain', '<b>rich</b>')).toEqual({ text: '', html: '<b>rich</b>' })
  expect(composeBody(false, 'plain', '<b>rich</b>')).toEqual({ text: 'plain', html: '' })
})
it.each([
  ['2026-03-08', '2026-03-08T05:00:00.000Z', '2026-03-09T04:00:00.000Z'],
  ['2026-11-01', '2026-11-01T04:00:00.000Z', '2026-11-02T05:00:00.000Z'],
])('bounds %s at local midnight and the exclusive next midnight', (day, start, end) => {
  expect(localDayBound(day)).toBe(start)
  expect(localDayBound(day, true)).toBe(end)
})
it.each([
  '<img src="http://cdn.example/a">', '<img src="https://cdn.example/b">', '<img src="//cdn.example/c">',
  '<picture><source srcset="cid:a 1x, //cdn.example/b 2x"></picture>', '<style>body{background:url(https://cdn.example/d)}</style>',
])('detects remote images in inert markup %s', html => { expect(hasRemoteImages(html)).toBe(true) })
it('ignores local images and navigation links', () => {
  expect(hasRemoteImages('<a href="https://example.org"><img src="cid:a"><img src="data:image/png;base64,YQ=="></a>')).toBe(false)
})
