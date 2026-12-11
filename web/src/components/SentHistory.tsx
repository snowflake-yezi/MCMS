import { retryRecipients } from '../lib/mailDraft'
import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { ArrowLeft, Paperclip, RefreshCw, Trash2 } from 'lucide-react'
import { api } from '../api/client'
import { sentPath, useSentDetail } from '../api/queries'
import type { SentMessageSummary } from '../api/types'
import { cn } from '../lib/cn'
import { formatBytes, formatFullDateTime, formatRelativeTime } from '../lib/format'
import type { ComposeDraft } from './ComposeDrawer'
import { MailHtmlPreview } from './MailHtmlPreview'
import { Badge } from './ui/Badge'
import { Button } from './ui/Button'
import { Skeleton } from './ui/EmptyState'
import { ConfirmDialog } from './ui/Modal'
import { useToast } from './ui/Toast'

function Status({ status }: Pick<SentMessageSummary, 'status'>) {
  const labels = { pending: '待确认', unknown: '结果未知', sent: '已发送', failed: '发送失败', partial: '部分送达' }
  return <Badge dot variant={status === 'failed' ? 'danger' : status === 'sent' ? 'success' : 'warning'}>{labels[status]}</Badge>
}

export function SentRow({ item, selected, onClick }: { item: SentMessageSummary; selected: boolean; onClick: () => void }) {
  return <button type="button" onClick={onClick} aria-pressed={selected} className={cn(
    'block w-full space-y-1 rounded-xl px-3 py-2.5 text-left text-xs hover:bg-zinc-50 dark:hover:bg-white/[0.03]',
    selected && 'bg-indigo-500/[0.09] ring-1 ring-indigo-500/25 dark:bg-indigo-500/15',
  )}>
    <span className="flex justify-between gap-3 text-zinc-500"><span className="truncate">收件至：{item.to.join('、')}</span><time className="shrink-0 text-[11px]">{formatRelativeTime(item.sentAt)}</time></span>
    <span className="block truncate text-[13px] font-semibold text-zinc-900 dark:text-zinc-100">{item.subject || '（无主题）'}</span>
    <span className="block truncate text-zinc-500">{item.snippet || '（无正文预览）'}</span>
    <span className="flex items-center gap-2 pt-1"><Status status={item.status} /><Badge className="max-w-36"><span className="truncate">{item.relayName}</span></Badge>{item.hasAttachments && <Paperclip size={13} aria-label="含附件" />}</span>
  </button>
}

const card = 'space-y-3 rounded-2xl border border-zinc-200 bg-white p-5 dark:border-white/[0.08] dark:bg-[#0d0f14]'

export function SentDetail({ username, id, onBack, onEdit, onDeleted }: {
  username: string; id: string; onBack: () => void; onEdit: (draft: ComposeDraft) => void; onDeleted: () => void
}) {
  const query = useSentDetail(username, id)
  const message = query.data?.message
  const retry = message && retryRecipients(message)
  const cache = useQueryClient()
  const toast = useToast()
  const [htmlMode, setHtmlMode] = useState(true)
  const [confirm, setConfirm] = useState(false)
  const [busy, setBusy] = useState(false)

  async function remove() {
    setBusy(true)
    try {
      await api(sentPath(id), 'DELETE')
      onDeleted()
      cache.removeQueries({ queryKey: ['sent-detail', username, id], exact: true })
      void cache.invalidateQueries({ queryKey: ['sent', username] })
      void cache.invalidateQueries({ queryKey: ['ops', username, 'audit-logs'] })
      toast.success('发信记录已删除')
    } catch (err) {
      toast.error('删除失败', err instanceof Error ? err.message : '请稍后重试')
    } finally {
      setBusy(false)
      setConfirm(false)
    }
  }

  return <>
    <div className="flex shrink-0 flex-wrap gap-2 border-b border-zinc-200 bg-white px-4 py-2.5 dark:border-white/[0.08] dark:bg-[#0d0f14]">
      <Button size="xs" variant="ghost" className="xl:hidden" onClick={onBack}><ArrowLeft size={14} />列表</Button>
      {message && <>
        {(retry || message.status === 'sent') && <Button size="xs" variant="outline" onClick={() => {
          onEdit({ retryOf: retry ? message.id : undefined, fromMailbox: message.mailboxId, fromAddress: message.fromAddress, fromName: message.fromName,
            ...(retry ?? { to: message.to, cc: message.cc, bcc: message.bcc }), subject: message.subject, text: message.text,
            html: message.html, inReplyTo: message.inReplyTo, references: message.references, modeLabel: '重新编辑发送' })
          if (message.attachments.length) toast.info('请重新添加附件', '已发送记录仅保留附件元信息。')
        }}><RefreshCw size={14} />{retry ? '仅重试失败收件人' : '编辑为新邮件'}</Button>}
        <Button size="xs" variant="ghost" onClick={() => setConfirm(true)}><Trash2 size={14} />删除记录</Button>
      </>}
    </div>
    <div className="min-h-0 flex-1 overflow-y-auto p-5 text-sm text-zinc-800 dark:text-zinc-200"><div className="mx-auto max-w-4xl space-y-4">
      {query.isPending ? <Skeleton className="h-40" /> : query.isError ? <p role="alert">无法读取发信记录：{query.error.message}</p> : message && <>
        <section className={card}>
          <h1 className="break-words text-lg font-bold tracking-tight">{message.subject || '（无主题）'}</h1>
          <div className="flex flex-wrap gap-2"><Status status={message.status} /><Badge>{message.relayName}</Badge></div>
          {(message.status === 'unknown' || message.status === 'pending') && <p>投递尚未确认，请先核实收件情况，避免重复发送。</p>}
          {message.deliveries.map(d => <div key={d.target} className="space-y-1 break-words text-xs">
            <Status status={d.status} /> {d.target} · {d.recipients.join('、')}
            {d.error && <p>{d.error}</p>}
          </div>)}
          <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5 border-t border-zinc-100 pt-3 text-xs dark:border-white/[0.08]">
            {[
              ['发件人', [message.fromName, message.fromAddress].filter(Boolean).join(' · ')], ['收件人', message.to.join('、')],
              ['抄送', message.cc.join('、')], ['密送', message.bcc.join('、')], ['发送时间', formatFullDateTime(message.sentAt)], ['Message-ID', message.messageId],
            ].filter(([, value]) => value).map(([label, value]) => <div className="contents" key={label}><dt className="text-zinc-500">{label}</dt><dd className="break-all">{value}</dd></div>)}
          </dl>
        </section>
        {message.status === 'failed' && message.errorMessage && <p className="break-words rounded-xl border border-rose-500/25 bg-rose-500/10 p-4 text-xs text-rose-700 dark:text-rose-300">{message.errorMessage}</p>}
        <section className={card}>
          {message.html && <div className="flex gap-1">{[true, false].map(mode => <Button key={String(mode)} variant={htmlMode === mode ? 'outline' : 'ghost'} size="xs" aria-pressed={htmlMode === mode} onClick={() => setHtmlMode(mode)}>{mode ? 'HTML' : '纯文本'}</Button>)}</div>}
          {message.html && htmlMode ? <div className="overflow-hidden rounded-xl border border-zinc-200/80 dark:border-white/[0.08]"><MailHtmlPreview sanitized={false} key={message.id} html={message.html} /></div> : <pre className="whitespace-pre-wrap break-words font-sans leading-7">{message.text || '（无文本正文）'}</pre>}
        </section>
        {message.attachments.length > 0 && <section className={card}>
          <h2 className="flex items-center gap-2 font-semibold"><Paperclip size={15} />附件</h2>
          {message.attachments.map((f, i) => <div key={i} className="flex justify-between gap-2 text-xs"><span className="break-all">{f.name}</span><span className="shrink-0 text-zinc-500">{formatBytes(f.size)}</span></div>)}
          <p className="text-xs text-zinc-500">已发送记录仅保留附件元信息</p>
        </section>}
      </>}
    </div></div>
    <ConfirmDialog open={confirm} title="删除发信记录？" description="记录删除后无法恢复，已投递的邮件不会被撤回。" confirmLabel="删除记录" danger loading={busy} onClose={() => { if (!busy) setConfirm(false) }} onConfirm={remove} />
  </>
}
