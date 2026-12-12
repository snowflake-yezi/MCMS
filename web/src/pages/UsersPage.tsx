import { useState, type FormEvent } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import { useDomains, usePlatformUsers } from '../api/queries'
import { MailboxPicker } from '../components/ui/MailboxPicker'
import type { PlatformUser, Role } from '../api/types'
import { fieldClass } from '../components/AccountSecurity'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Card } from '../components/ui/Card'
import { Drawer } from '../components/ui/Drawer'
import { ConfirmDialog, Modal } from '../components/ui/Modal'
import { PageHeader } from '../components/ui/PageHeader'
import { useToast } from '../components/ui/Toast'

const roles = { super_admin: '超级管理员', domain_admin: '域管理员', member: '普通成员' }
const base = '/api/v1/admin/users'
type Action =
  | { kind: 'create' }
  | { kind: 'edit' | 'reset' | 'delete' | 'revoke'; user: PlatformUser }
type Change = { path: string; method: 'POST' | 'PATCH' | 'DELETE'; body?: object }

export function UsersPage({ username, userId }: { username: string; userId?: string }) {
  const users = usePlatformUsers(username)
  const domains = useDomains(username, true)
  const toast = useToast()
  const cache = useQueryClient()
  const [action, setAction] = useState<Action | null>(null)
  const [role, setRole] = useState<Role>('member')
  const [domainGrants, setDomains] = useState<string[]>([])
  const [mailboxGrants, setBoxes] = useState<string[]>([])
  const [dirty, setDirty] = useState({ domains: false, boxes: false })
  const edit = action?.kind === 'edit' ? action.user : undefined
  const selected = action && 'user' in action ? action.user : undefined
  const save = useMutation({
    mutationFn: ({ path, method, body }: Change) => api(path, method, body),
    onSuccess: async () => {
      setAction(null)
      save.reset()
      toast.success('用户设置已保存')
      await cache.invalidateQueries()
    },
    onError: (err) => {
      toast.error('操作失败', err.message)
      save.reset()
    },
  })
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const data = new FormData(event.currentTarget)
    const grants = {
      role,
      displayName: data.get('displayName'),
      ...(!edit || dirty.domains ? { domainGrants } : {}),
      ...(!edit || dirty.boxes ? { mailboxGrants } : {}),
    }
    if (edit) save.mutate({ path: `${base}/${edit.id}`, method: 'PATCH', body: grants })
    else
      save.mutate({
        path: base,
        method: 'POST',
        body: { ...grants, username: data.get('username'), password: data.get('password') },
      })
  }
  function start(a: Action) {
    setRole('user' in a ? a.user.role : 'member')
    setDomains(a.kind === 'edit' ? a.user.domainGrants : [])
    setBoxes(a.kind === 'edit' ? Object.keys(a.user.mailboxGrants) : [])
    setDirty({ domains: false, boxes: false })
    setAction(a)
  }
  const close = () => {
    if (!save.isPending) setAction(null)
  }
  return (
    <div className="space-y-5">
      <PageHeader
        title="用户与权限"
        description="管理平台账号、授权范围与登录会话。"
        actions={<Button onClick={() => start({ kind: 'create' })}>创建用户</Button>}
      />
      <Card className="overflow-x-auto">
        <table className="w-full text-left text-xs">
          <thead className="bg-zinc-50 text-zinc-500 dark:bg-white/5">
            <tr>
              {['用户', '角色', '授权范围', '会话', '最近登录', '状态', '操作'].map((label) => (
                <th className="p-3" key={label}>
                  {label}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {users.data?.users.map((u) => (
              <tr key={u.id} className="border-t border-zinc-100 dark:border-white/10">
                <td className="p-3">
                  <strong>{u.displayName || u.username}</strong>
                  {u.displayName && <div className="font-mono text-zinc-500">{u.username}</div>}
                </td>
                <td className="p-3">
                  <Badge variant="info">{roles[u.role]}</Badge>
                </td>
                <td className="max-w-xs p-3">
                  <div className="flex flex-wrap gap-1">
                    {u.role === 'super_admin'
                      ? '全部'
                      : [...u.domainGrants, ...Object.keys(u.mailboxGrants)].map((v) => (
                          <Badge key={v}>{v}</Badge>
                        ))}
                  </div>
                </td>
                <td className="p-3 tabular-nums">{u.activeSessions}</td>
                <td className="p-3">
                  {u.lastLoginAt ? new Date(u.lastLoginAt).toLocaleString() : '尚未登录'}
                </td>
                <td className="p-3">
                  <Badge variant={u.enabled ? 'success' : 'neutral'} dot>
                    {u.enabled ? '启用' : '停用'}
                  </Badge>
                </td>
                <td className="p-3">
                  <div className="flex flex-wrap gap-1">
                    {(['edit', 'reset', 'revoke', 'delete'] as const).map((kind, i) => (
                      <Button
                        key={kind}
                        disabled={kind === 'delete' && u.id === userId}
                        title={kind === 'delete' && u.id === userId ? '当前登录账号' : undefined}
                        size="xs"
                        variant="ghost"
                        onClick={() => start({ kind, user: u })}
                      >
                        {['编辑', '重置密码', '撤销会话', '删除'][i]}
                      </Button>
                    ))}
                    <Button
                      size="xs"
                      variant="outline"
                      disabled={save.isPending || u.id === userId}
                      title={u.id === userId ? '当前登录账号' : undefined}
                      onClick={() =>
                        save.mutate({
                          path: `${base}/${u.id}`,
                          method: 'PATCH',
                          body: { enabled: !u.enabled },
                        })
                      }
                    >
                      {u.enabled ? '停用' : '启用'}
                    </Button>
                  </div>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {!users.data?.users.length && (
          <p className="p-5 text-sm text-zinc-500">
            {users.isError ? users.error.message : users.isPending ? '正在加载…' : '暂无平台用户'}
          </p>
        )}
      </Card>
      <Drawer
        key={edit?.id ?? action?.kind}
        open={action?.kind === 'edit' || action?.kind === 'create'}
        onClose={close}
        title={edit ? '编辑用户与授权' : '创建平台用户'}
      >
        <form onSubmit={submit} className="grid gap-4 text-sm">
          <label>
            用户名
            <input
              className={fieldClass}
              name="username"
              defaultValue={edit?.username}
              disabled={!!edit}
              required
              pattern="[a-zA-Z0-9._\-]{2,64}"
            />
          </label>
          <label>
            显示名称
            <input className={fieldClass} name="displayName" defaultValue={edit?.displayName} />
          </label>
          {!edit && (
            <label>
              初始密码
              <input
                className={fieldClass}
                type="password"
                name="password"
                autoComplete="new-password"
                minLength={12}
                maxLength={128}
                required
              />
            </label>
          )}
          <label>
            角色
            <select
              className={fieldClass}
              value={role}
              disabled={!!edit && edit.id === userId}
              title={edit && edit.id === userId ? '当前登录账号' : undefined}
              onChange={(e) => setRole(e.target.value as Role)}
            >
              {Object.entries(roles).map(([v, label]) => (
                <option key={v} value={v}>
                  {label}
                </option>
              ))}
            </select>
          </label>
          {role === 'domain_admin' && (
            <GrantChoices
              label="管理域名"
              values={domainGrants}
              options={domains.data?.domains.map((d) => d.name) ?? []}
              change={(v) => {
                setDomains(v)
                setDirty((d) => ({ ...d, domains: true }))
              }}
            />
          )}
          {role !== 'super_admin' && (
            <GrantChoices
              label="授权邮箱"
              values={mailboxGrants}
              username={username}
              options={[]}
              change={(v) => {
                setBoxes(v)
                setDirty((d) => ({ ...d, boxes: true }))
              }}
            />
          )}
          <Button type="submit" loading={save.isPending}>
            保存
          </Button>
        </form>
      </Drawer>
      <Modal
        open={action?.kind === 'reset'}
        onClose={close}
        title={`重置 ${selected?.username ?? ''} 的密码`}
      >
        <form
          className="grid gap-4"
          onSubmit={(e) => {
            e.preventDefault()
            save.mutate({
              path: `${base}/${selected?.id}/password`,
              method: 'PATCH',
              body: { password: new FormData(e.currentTarget).get('password') },
            })
          }}
        >
          <label>
            新密码
            <input
              className={fieldClass}
              type="password"
              name="password"
              autoComplete="new-password"
              minLength={12}
              maxLength={128}
              required
            />
          </label>
          <Button type="submit" loading={save.isPending}>
            重置密码并撤销会话
          </Button>
        </form>
      </Modal>
      <ConfirmDialog
        open={action?.kind === 'delete' || action?.kind === 'revoke'}
        danger
        title={action?.kind === 'delete' ? '删除用户' : '撤销全部会话'}
        description={`${selected?.username ?? ''} 的现有会话将立即失效。`}
        onClose={close}
        loading={save.isPending}
        onConfirm={() => {
          if (selected)
            save.mutate(
              action?.kind === 'delete'
                ? { method: 'DELETE', path: `${base}/${selected.id}` }
                : { method: 'POST', path: `${base}/${selected.id}/revoke-sessions` },
            )
        }}
      />
    </div>
  )
}

function GrantChoices({
  label,
  username,
  values,
  options,
  change,
}: {
  label: string
  username?: string
  values: string[]
  options: string[]
  change: (values: string[]) => void
}) {
  return (
    <fieldset>
      <legend>{label}</legend>
      {username && <MailboxPicker username={username} label="添加授权邮箱" placeholder="搜索并添加邮箱" value=""
        onChange={address => { if (!values.includes(address)) change([...values, address]) }} />}
      <div className="flex flex-wrap gap-2">
        {Array.from(new Set([...options, ...values])).map((v) => (
          <label key={v} className="flex items-center gap-1">
            <input
              type="checkbox"
              checked={values.includes(v)}
              onChange={(e) =>
                change(e.target.checked ? [...values, v] : values.filter((x) => x !== v))
              }
            />
            {v}
          </label>
        ))}
      </div>
    </fieldset>
  )
}
