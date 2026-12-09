import type { MailboxItem, MessageDetail, SentMessage } from '../api/types'

export function replyFields(detail: MessageDetail, mailbox: MailboxItem | undefined, fallbackTo: string) {
  const aliases = mailbox?.aliases?.filter(a => a.enabled).map(a => a.address) ?? []
  let fromAddress = mailbox?.address
  for (const recipients of [detail.deliveredTo ?? [], detail.toAddresses, detail.cc]) {
    const addressed = new Set(recipients.map(a => a.toLowerCase()))
    const match = [...aliases, mailbox?.address].find(a => a && addressed.has(a.toLowerCase()))
    if (match) { fromAddress = match; break }
  }
  const parents = detail.references?.length ? detail.references : detail.inReplyTo ?? []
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

export function createDraftSubmission(initialKey?: string) {
  let key = initialKey || newClientKey()
  let rejectedContent: string | undefined
  return {
    currentKey: () => key,
    rotate: () => (key = newClientKey()),
    keyFor(content: string) {
      if (rejectedContent !== undefined && rejectedContent !== content) key = newClientKey()
      rejectedContent = undefined
      return key
    },
    validationFailed(content: string) { rejectedContent = content },
  }
}

export function replyAllFields(detail: MessageDetail, mailbox: MailboxItem | undefined, fallbackTo: string) {
  const fields = replyFields(detail, mailbox, fallbackTo)
  const key = (address: string) => address.replace(/@.*$/, domain => domain.toLowerCase())
  const own = [fields.fromAddress, mailbox?.address, ...(mailbox?.aliases ?? []).map(alias => alias.address)]
  const seen = new Set(own.filter((a): a is string => !!a).map(key))
  function unique(address: string) {
    const normalized = key(address)
    if (!address || seen.has(normalized)) return false
    seen.add(normalized)
    return true
  }
  return { ...fields, to: fields.to.filter(unique), cc: [...detail.toAddresses, ...detail.cc].filter(unique) }
}

export function hasRemoteImages(html: string) {
  const network = /^(?:https?:|\/\/)/i
  const css = /url\(\s*["']?\s*(?:https?:|\/\/)/i
  const srcset = (value: string) => value.split(',').some(candidate => network.test(candidate.trim()))
  if (typeof DOMParser !== 'undefined') {
    // Template contents have no browsing context, including during parsing.
    const doc = new DOMParser().parseFromString('', 'text/html')
    const template = doc.createElement('template')
    // Fragment parsing discards document-level tags. Preserve their image-bearing attributes.
    template.innerHTML = html.replace(/<(\/?)(?:html|body)(?=[\s>])/gi, '<$1div')
    return Array.from(template.content.querySelectorAll('*')).some(el => {
      const attr = (key: string) => el.getAttribute(key)?.trim() ?? ''
      return (el.matches('img,source,input[type="image" i]') && network.test(attr('src'))) ||
        (el.matches('img,source') && srcset(attr('srcset'))) ||
        (el.matches('video') && network.test(attr('poster'))) || network.test(attr('background')) ||
        css.test(attr('style')) || (el.matches('style') && css.test(el.textContent ?? ''))
    })
  }
  if (css.test(html)) return true
  for (const [, tag, attrs] of html.matchAll(/<([\w:-]+)\b([^>]*)>/gi)) {
    const attr = (key: string) => new RegExp(`\\s${key}\\s*=\\s*(?:"([^"]*)"|'([^']*)'|([^\\s>]+))`, 'i').exec(attrs)?.slice(1).find(v => v !== undefined)?.trim() ?? ''
    if (network.test(attr('background')) || (/^video$/i.test(tag) && network.test(attr('poster'))) ||
      (/^(img|source)$/i.test(tag) && (network.test(attr('src')) || srcset(attr('srcset')))) ||
      (/^input$/i.test(tag) && attr('type').toLowerCase() === 'image' && network.test(attr('src')))) return true
  }
  return false
}

export function localDayBound(value: string, next = false) {
  if (!value) return ''
  const [year, month, day] = value.split('-').map(Number)
  return new Date(year, month - 1, day + Number(next)).toISOString()
}
