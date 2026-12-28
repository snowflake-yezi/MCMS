import { useEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { api, getActiveSessionKey } from '../api/client'
import type { MailboxItem } from '../api/types'
import { Button } from './ui/Button'
import { Modal } from './ui/Modal'
import { useToast } from './ui/Toast'

type Props = {
  username: string
  targets: MailboxItem[]
  onClose: () => void
  onChanged: () => void
}

export function DeleteMailboxesModal({ username, targets, onClose, onChanged }: Props) {
  const client = useQueryClient()
  const toast = useToast()
  const [sessionKey] = useState(getActiveSessionKey)
  const [done, setDone] = useState(0)
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState('')
  const running = useRef<AbortController | null>(null)
  useEffect(() => () => running.current?.abort(), [])
  const single = targets.length === 1
  const remaining = targets.slice(done)

  async function confirm() {
    if (running.current || failure || !remaining.length) return
    const controller = new AbortController()
    running.current = controller
    setBusy(true)
    try {
      for (const [i, box] of targets.entries()) {
        if (!box.mailboxUid || controller.signal.aborted) throw new Error('未能核对邮箱身份，请刷新列表。')
        const path = `/api/v1/admin/mailboxes/${encodeURIComponent(box.address)}?mailboxUid=${encodeURIComponent(box.mailboxUid)}`
        const result = await api<{ address: string; deleted: boolean }>(path, 'DELETE', undefined, controller.signal, sessionKey)
        if (!result.deleted || result.address !== box.address) throw new Error('未能确认删除结果，请刷新列表。')
        setDone(i + 1)
      }
      toast.success('邮箱账号已删除', single ? targets[0].address : `共 ${targets.length} 个邮箱`)
      onClose()
    } catch (err) {
      if (!controller.signal.aborted) setFailure(err instanceof Error ? err.message : '请刷新列表后重新核对。')
    } finally {
      running.current = null
      setBusy(false)
      onChanged()
      for (const key of ['boxes', 'mailbox-access', 'domains', 'overview']) {
        void client.invalidateQueries({ queryKey: [key, username] })
      }
    }
  }

  return (
    <Modal open size="md" onClose={() => { if (!running.current) onClose() }}
      title={failure ? '删除已停止' : single ? `永久删除邮箱 ${targets[0].address}？` : `永久删除选中的 ${targets.length} 个邮箱？`}
      description={failure ? undefined : '将永久删除以下邮箱账号及其全部邮件和别名。已导出的密码也会失效，此操作无法撤销。'}
      footer={<>
        <Button variant="outline" disabled={busy} onClick={onClose}>{failure ? '关闭' : '取消'}</Button>
        {!failure && <Button variant="danger" loading={busy} onClick={confirm}>
          {busy ? `正在删除 ${done} / ${targets.length}` : single ? '确认永久删除' : `确认删除 ${targets.length} 个邮箱`}
        </Button>}
      </>}
    >
      {failure && <p role="alert" className="mb-3 text-sm text-red-600">
        已确认删除 {done} 个。{remaining[0]?.address} 删除未确认，后续账号未处理。{failure}
      </p>}
      <ul className="max-h-64 divide-y divide-zinc-200 overflow-y-auto text-xs dark:divide-white/10">
        {remaining.map(box => <li key={box.mailboxUid} className="flex items-center justify-between gap-3 py-2">
          <span className="break-all font-mono">{box.address}</span>
          <span className="shrink-0 text-zinc-500">{box.messageCount ?? '—'} 封邮件 · {box.aliases?.length ?? 0} 个别名</span>
        </li>)}
      </ul>
    </Modal>
  )
}
