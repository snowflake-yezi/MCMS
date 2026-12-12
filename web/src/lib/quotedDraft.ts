import type { MailboxItem, MessageDetail } from '../api/types'
import type { ComposeDraft } from '../components/ComposeDrawer'
import { formatFullDateTime, parseSender } from './format'
import { replyFields } from './mailDraft'

export function quotedDraft(detail: MessageDetail, reply: boolean, mailbox?: MailboxItem): ComposeDraft {
  const subject = detail.subject || ''
  const hasPrefix = (reply ? /^re:/i : /^fwd?:/i).test(subject)
  return {
    ...(reply ? replyFields(detail, mailbox, parseSender(detail.from).email) : { to: [] }),
    modeLabel: reply ? '回复邮件' : '转发邮件',
    fromMailbox: detail.mailboxId,
    mailboxUid: detail.mailboxUid,
    subject: hasPrefix ? subject : `${reply ? 'Re' : 'Fwd'}: ${subject}`,
    text: `\n\n--- ${reply ? '原始邮件' : '转发邮件'} ---\n发件人：${detail.from}\n时间：${formatFullDateTime(detail.receivedAt)}\n主题：${subject}\n\n${detail.text || detail.snippet || ''}`,
  }
}
