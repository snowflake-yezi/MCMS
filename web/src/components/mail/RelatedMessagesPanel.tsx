import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { api } from '../../api/client'
import { messagePath } from '../../api/queries'
import type { MessageDetail, SentMessageSummary } from '../../api/types'
import { formatRelativeTime } from '../../lib/format'
import type { ComposeDraft } from '../ComposeDrawer'
import { SentDetail } from '../SentHistory'
import { Drawer } from '../ui/Drawer'

interface RelatedItem {
  direction: 'inbound' | 'outbound'
  id: string
  mailboxId: string
  mailboxUid: string
  subject: string
  from: string
  to: string
  snippet: string
  timestamp: string
  unread?: boolean
  status?: SentMessageSummary['status']
}

const deliveryLabels = { sent: '已发', pending: '待确认', unknown: '结果未知', failed: '发送失败', partial: '部分送达' }

export function RelatedMessagesPanel({ message, scope, onOpen, onEdit }: {
  message: MessageDetail
  scope: string
  onOpen: (item: RelatedItem) => void
  onEdit: (draft: ComposeDraft) => void
}) {
  const [receipt, setReceipt] = useState('')
  const { mailboxId, mailboxUid, id } = message
  const related = useQuery({
    queryKey: ['related', scope, mailboxId, mailboxUid, id],
    enabled: !!message.messageId,
    retry: false,
    gcTime: 0,
    queryFn: ({ signal }) => api<{ items: RelatedItem[]; hasMore: boolean }>(
      `${messagePath(mailboxId, id)}/related?${new URLSearchParams({ mailboxUid: mailboxUid ?? '' })}`, 'GET', undefined, signal),
  })
  const items = related.data?.items
  if (related.isError || !items?.length) return null
  const close = () => setReceipt('')
  return <>
    <details className="rounded-xl border border-zinc-200/85 bg-white text-xs dark:border-white/[0.08] dark:bg-[#0d0f14]">
      <summary className="cursor-pointer px-4 py-3 font-semibold text-zinc-700 dark:text-zinc-200">
        相关往来 ({items.length}{related.data?.hasMore && '+'})
      </summary>
      <div className="max-h-72 overflow-y-auto">
        {items.map(item => {
          const sent = item.direction === 'outbound'
          return <button type="button" key={`${item.direction}:${item.id}`} onClick={() => sent ? setReceipt(item.id) : onOpen(item)}
            className="block w-full cursor-pointer space-y-1 border-t border-zinc-100 px-4 py-2 text-left hover:bg-indigo-500/5 dark:border-white/[0.06]">
            <span className="flex items-center gap-2">
              <span className={sent ? 'shrink-0 text-indigo-600 dark:text-indigo-400' : 'shrink-0 text-emerald-700 dark:text-emerald-400'}>
                {sent ? deliveryLabels[item.status ?? 'sent'] : '收到'}
              </span>
              <span className="min-w-0 flex-1 truncate">{sent ? item.to || '（未列出收件人）' : item.from}</span>
              <time className="shrink-0 text-zinc-500" dateTime={item.timestamp}>{formatRelativeTime(item.timestamp)}</time>
            </span>
            <span className="block truncate text-zinc-500"><span className={item.unread ? 'font-bold' : 'font-medium'}>{item.subject || '（无主题）'}</span> · {item.snippet}</span>
          </button>
        })}
      </div>
    </details>
    <Drawer title="发信记录" width="lg" open={!!receipt} onClose={close}>
      <SentDetail id={receipt} username={scope} onBack={close} onEdit={draft => { close(); onEdit(draft) }}
        onDeleted={() => { close(); void related.refetch() }} />
    </Drawer>
  </>
}
