import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { MailWorkspacePage } from '../MailWorkspacePage'
import { box, message } from '../../test/fixtures'
import { mockApi, renderConsole } from '../../test/renderConsole'

const html = '<img src="https://cdn.example/pixel">'
const items = [{ ...message, id: 'msg-1', html }, { ...message, id: 'msg-2', subject: 'Project follow-up', html }]
const identities = items.map(({ mailboxId, mailboxUid, id }) => ({ mailboxId, mailboxUid, id }))
async function openWorkspace(path = '/mail') {
  const request = mockApi(url => {
    if (url.pathname.endsWith('/mailboxes')) return { mailboxes: [box] }
    if (url.pathname.endsWith('/bulk')) return { results: identities.map((item, i) => ({ ...item, status: i ? 'failed' : 'applied' })),
      appliedCount: 1, failedCount: 1, unattemptedCount: 0, refreshPendingCount: 0 }
    if (url.pathname.endsWith('/messages')) return { items, hasMore: false }
    if (url.pathname.includes('/messages/')) return items.find(item => url.pathname.endsWith('/' + item.id))
    if (url.pathname.endsWith('/capabilities')) return { routes: { 'example.org': { available: true } } }
    return { count: 0, total: 0 }
  })
  renderConsole(<MailWorkspacePage user={{ name: 'owner', admin: false, sessionKey: '', principalKey: 'owner' }} />, path)
  await screen.findByLabelText('选择邮件 Project update')
  return request
}
it('requires fresh remote-image consent when switching messages with identical HTML', async () => {
  await openWorkspace()
  const frame = () => screen.getByTitle('安全沙箱邮件正文')
  const consent = () => screen.getByRole('button', { name: '显示远程图片' })
  for (const item of items) {
    await userEvent.click(screen.getByText(item.subject))
    expect(await screen.findByRole('heading', { name: item.subject })).toBeVisible()
    expect(frame()).toHaveAttribute('srcdoc', expect.stringContaining('img-src data: cid:;'))
    await userEvent.click(consent())
    expect(frame()).toHaveAttribute('srcdoc', expect.stringContaining('img-src data: cid: https: http:;'))
  }
})
it('highlights keywords and combines sender, domain, calendar and flag filters', async () => {
  const request = await openWorkspace('/mail?q=project')
  expect(screen.getAllByText('Project', { selector: 'mark' })).toHaveLength(2)
  await userEvent.click(screen.getByText('筛选条件'))
  for (const [label, value] of [['发件人', 'alice'], ['域名', 'example.net'], ['起始日期', '2026-03-08'], ['截止日期', '2026-03-08']]) {
    fireEvent.change(screen.getByLabelText(label), { target: { value } })
  }
  await userEvent.click(screen.getByLabelText('仅未读'))
  await userEvent.click(screen.getByLabelText('仅含附件'))
  const latest = request.mock.calls.filter(([url]) => url.pathname.endsWith('/messages')).at(-1)![0]
  expect(Object.fromEntries(latest.searchParams)).toMatchObject({ folder: 'inbox', q: 'project', sender: 'alice', domain: 'example.net',
    after: '2026-03-08T05:00:00.000Z', before: '2026-03-09T04:00:00.000Z', unread: 'true', attachments: 'true' })
})
it('toggles help and ignores shortcuts while typing', async () => {
  await openWorkspace()
  await userEvent.keyboard('?')
  expect(screen.getByRole('heading', { name: '键盘快捷键' })).toBeVisible()
  await userEvent.keyboard('?')
  expect(screen.queryByRole('dialog')).toBeNull()
  await userEvent.type(screen.getByPlaceholderText(/搜主题/), '?jrf')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.queryByRole('button', { name: '回复' })).toBeNull()
})
it.each([['r', '回复邮件', 'Re'], ['a', '全部回复', 'Re'], ['f', '转发邮件', 'Fwd']])('navigates with j/k and opens the correct draft with %s', async (key, title, prefix) => {
  await openWorkspace()
  for (const [nav, subject] of [['j', items[0].subject], ['j', items[1].subject], ['k', items[0].subject]]) {
    await userEvent.keyboard(nav)
    expect(await screen.findByRole('heading', { name: subject })).toBeVisible()
  }
  await userEvent.keyboard(key)
  const drawer = within(screen.getByRole('dialog'))
  expect(drawer.getByRole('heading', { name: title })).toBeVisible()
  expect(drawer.getByLabelText('主题')).toHaveValue(`${prefix}: Project update`)
  const body = drawer.getByLabelText('纯文本正文')
  expect((body as HTMLTextAreaElement).value).toContain('original body')
  expect(!!drawer.queryByLabelText('移除 reply@example.net')).toBe(key !== 'f')
  expect(!!drawer.queryByLabelText('移除 team@EXAMPLE.net')).toBe(key === 'a')
  await userEvent.type(body, '?')
  expect(screen.queryByText('键盘快捷键')).toBeNull()
})
it('submits mailbox UIDs in bulk and retains only failed selections', async () => {
  const request = await openWorkspace()
  const first = screen.getByLabelText('选择邮件 Project update')
  const second = screen.getByLabelText('选择邮件 Project follow-up')
  await userEvent.click(first)
  await userEvent.click(second)
  await userEvent.click(screen.getByRole('button', { name: '标为已读' }))
  expect(request).toHaveBeenCalledWith(new URL('http://localhost/api/v1/messages/bulk'), 'POST', { action: 'mark_read', items: identities })
  await waitFor(() => expect(first).not.toBeChecked())
  expect(second).toBeChecked()
})
