import { useState, type FormEvent } from 'react'
import { broadcastSession } from '../lib/sessionSync'
import type { User } from '../api/types'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import { Button } from './ui/Button'
import { Modal } from './ui/Modal'
import { useToast } from './ui/Toast'

export function AccountSecurity() {
  const [open, setOpen] = useState(false)
  const toast = useToast()
  const cache = useQueryClient()
  const change = useMutation({
    mutationFn: (passwords: { currentPassword: string; newPassword: string } | null) =>
      passwords
        ? api<{ user: User }>('/api/v1/account/password', 'POST', passwords)
        : api<{ user: User }>('/api/v1/account/sessions/revoke-others', 'POST', {}),
    onSuccess: async ({ user }, passwords) => {
      broadcastSession(user.sessionKey)
      await cache.cancelQueries({ queryKey: ['session'] })
      cache.setQueryData(['session'], { user, configured: true })
      void cache.refetchQueries({ queryKey: ['session'] })
      setOpen(false)
      toast.success(passwords ? '密码已修改，其他设备已退出' : '其他设备已退出')
      change.reset()
    },
    onError: (err) => {
      toast.error('操作失败', err.message)
      change.reset()
    },
  })
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const data = new FormData(event.currentTarget)
    change.mutate({
      currentPassword: String(data.get('currentPassword')),
      newPassword: String(data.get('newPassword')),
    })
  }
  return (
    <>
      <Button size="xs" variant="ghost" onClick={() => setOpen(true)}>
        安全与改密
      </Button>
      <Modal open={open} onClose={() => setOpen(false)} title="账号安全" size="sm">
        <form className="grid gap-4 text-sm" onSubmit={submit}>
          <label>
            当前密码
            <input
              className={fieldClass}
              name="currentPassword"
              type="password"
              autoComplete="current-password"
              required
            />
          </label>
          <label>
            新密码（12–128 个字符）
            <input
              className={fieldClass}
              name="newPassword"
              type="password"
              autoComplete="new-password"
              minLength={12}
              maxLength={128}
              required
            />
          </label>
          <Button type="submit" loading={change.isPending}>
            修改密码并退出其他设备
          </Button>
          <Button variant="outline" disabled={change.isPending} onClick={() => change.mutate(null)}>
            仅撤销其他会话
          </Button>
        </form>
      </Modal>
    </>
  )
}
export const fieldClass =
  'mt-1 block w-full rounded-lg border border-zinc-200 bg-white px-3 py-2 text-sm focus:border-indigo-500 dark:border-white/10 dark:bg-zinc-900'
