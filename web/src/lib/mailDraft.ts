import type { MailboxItem, MessageDetail, SentMessage } from '../api/types'

export function replyFields(detail: MessageDetail, mailbox: MailboxItem | undefined, fallbackTo: string) {
  const aliases = mailbox?.aliases?.filter(a => a.enabled).map(a => a.address) ?? []
  let fromAddress = mailbox?.address
  for (const recipients of [detail.deliveredTo ?? [], detail.toAddresses, detail.cc]) {
    const addressed = new Set(recipients.map(a => a.toLowerCase()))
    const match = [...aliases, mailbox?.address].find(a => a && addressed.has(a.toLowerCase()))
    if (match) { fromAddress = match; break }
  }
  const parents = detail.references.length ? detail.references : detail.inReplyTo
  const ids = [...new Set([...parents.filter(id => id !== detail.messageId), detail.messageId].filter(Boolean))].slice(-24)
  return { fromAddress, to: detail.replyTo.length ? detail.replyTo : [fallbackTo], inReplyTo: detail.messageId, references: ids.join(' ') }
}

export function retryRecipients(message: SentMessage) {
  const latest = message.retryableRecipients
  if (latest) return latest.to.length || latest.cc.length || latest.bcc.length ? latest : undefined
  const failed = new Set(message.deliveries.filter(d => d.status === 'failed').flatMap(d => d.recipients))
  if (!failed.size) return undefined
  return { to: message.to.filter(a => failed.has(a)), cc: message.cc.filter(a => failed.has(a)), bcc: message.bcc.filter(a => failed.has(a)) }
}

export function composeBody(htmlMode: boolean, text: string, html: string) {
  return { text: htmlMode ? '' : text, html: htmlMode ? html : '' }
}

function newClientKey() {
  return globalThis.crypto?.randomUUID?.() ?? `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}-${Math.random().toString(36).slice(2)}`
}

export function createDraftSubmission() {
  let key = newClientKey()
  let rejectedContent: string | undefined
  return {
    keyFor(content: string) {
      if (rejectedContent !== undefined && rejectedContent !== content) key = newClientKey()
      rejectedContent = undefined
      return key
    },
    validationFailed(content: string) { rejectedContent = content },
  }
}
