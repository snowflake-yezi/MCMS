import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { MailWorkspacePage } from '../MailWorkspacePage'
import { box, message } from '../../test/fixtures'
import { mockApi, renderConsole } from '../../test/renderConsole'

const html = '<img src="https://cdn.example/pixel">'
const items = [{ ...message, id: 'msg-1', html }, { ...message, id: 'msg-2', subject: 'Project follow-up', html }]
const identities = items.map(({ mailboxId, mailboxUid, id }) => ({ mailboxId, mailboxUid, id }))
async function openWorkspace(path = '/mail', sync = (): unknown => ({ partial: false, synced: 1, total: 1 })) {
  const request = mockApi(url => {
    if (url.pathname.endsWith('/mailboxes/sync')) return sync()
    if (url.pathname.endsWith('/mailboxes')) return { mailboxes: [box] }
    if (url.pathname.endsWith('/bulk')) return { results: identities.map((item, i) => ({ ...item, status: i ? 'failed' : 'applied' })),
      appliedCount: 1, failedCount: 1, unattemptedCount: 0, refreshPendingCount: 0 }
    if (url.pathname.endsWith('/messages')) return { items: items.map(item => ({ ...item, folderRoles: [url.searchParams.get('folder')] })), hasMore: false }
    if (url.pathname.endsWith('/related')) return { items: [] }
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
  const consent = () => screen.getByRole('button', { name: '显示外部图片' })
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

it('uses the deep link UID on every detail request', async () => {
  const request = await openWorkspace(`/mail?mailbox=${box.id}&message=msg-1&mailboxUid=first%2Buid`)
  await screen.findByRole('heading', { name: items[0].subject })
  const detailReads = request.mock.calls.filter(([url]) => url.pathname.endsWith('/messages/msg-1'))
  expect(detailReads.map(([url]) => url.searchParams.get('mailboxUid'))).toEqual(['first+uid'])
})

it('resets all mailbox and message filters for a global search on the same route', async () => {
  const request = mockApi(url => url.pathname.endsWith('/mailboxes') ? { mailboxes: [box] } : { items, count: 0 })
  const { router } = renderConsole(workspace, `/mail?mailbox=${box.id}&folder=junk&unread=1`)
  await screen.findByLabelText('选择邮件 Project update')
  await userEvent.click(screen.getByText('筛选条件'))
  fireEvent.change(screen.getByLabelText('发件人'), { target: { value: 'alice' } })
  await userEvent.click(screen.getByLabelText('仅含附件'))
  await act(() => router.navigate('/mail?q=project&scope=all'))
  const latest = request.mock.calls.filter(([url]) => url.pathname.endsWith('/messages')).at(-1)![0]
  expect(Object.fromEntries(latest.searchParams)).toEqual({ mailbox: '', folder: 'all', q: 'project', sender: '', domain: '', after: '', before: '', offset: '0', limit: '30' })
})

it('toggles a focused star with Enter and Space without opening the reader', async () => {
  const request = await openWorkspace()
  screen.getAllByRole('button', { name: '加星标' })[0].focus()
  await userEvent.keyboard('{Enter} ')
  expect(request.mock.calls.filter(([, method]) => method === 'PATCH')).toHaveLength(2)
  expect(request.mock.calls.some(([url, method]) => method === 'GET' && url.pathname.endsWith('/messages/msg-1'))).toBe(false)
})

it('leaves the newly opened reader alone when an earlier archive finishes', async () => {
  const request = await openWorkspace()
  await userEvent.click(screen.getByText(items[0].subject))
  const reader = within(await screen.findByRole('article'))
  const archive = await reader.findByRole('button', { name: '归档' })
  let finish!: (value: object) => void
  request.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
  await userEvent.click(archive)
  await userEvent.click(screen.getByText(items[1].subject))
  await reader.findByRole('heading', { name: items[1].subject })
  finish({})
  await screen.findByText('已移至归档')
  expect(reader.getByRole('heading', { name: items[1].subject })).toBeVisible()
})

it('treats index_refresh_pending as applied, refreshes the list and closes the moved detail', async () => {
  const request = await openWorkspace()
  await userEvent.click(screen.getByText(items[0].subject))
  const reader = within(screen.getByRole('article'))
  const archive = await reader.findByRole('button', { name: '归档' })
  request.mockClear().mockReturnValueOnce(Response.json({ code: 'index_refresh_pending', applied: true, error: '邮件已更新，索引正在同步' }, { status: 503 }))
  await userEvent.click(archive)
  expect(await screen.findByText('邮件已更新，索引正在同步')).toBeVisible()
  expect(screen.queryByText('操作失败')).toBeNull()
  expect(reader.queryByRole('heading', { name: items[0].subject })).toBeNull()
  expect(request.mock.calls.some(([url]) => url.pathname.endsWith('/messages'))).toBe(true)
})

it.each([false, true])('preserves selections made during a bulk move (switch folder=%s)', async switchFolder => {
  const request = await openWorkspace()
  await userEvent.click(screen.getByLabelText('选择邮件 Project update'))
  let finish!: (value: object) => void
  request.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
  await userEvent.click(screen.getByRole('button', { name: '移至回收站' }))
  if (switchFolder) await userEvent.click(within(screen.getByRole('complementary')).getByText('归档'))
  const next = items[switchFolder ? 0 : 1]
  await userEvent.click(await screen.findByLabelText(`选择邮件 ${next.subject}`))
  await userEvent.click(screen.getByText(next.subject))
  await screen.findByRole('heading', { name: next.subject })
  finish({ results: [{ ...identities[0], status: 'applied_refresh_pending' }], appliedCount: 1, refreshPendingCount: 1, failedCount: 0, unattemptedCount: 0 })
  await screen.findByText(/已处理 1 封/)
  expect(screen.getByLabelText(`选择邮件 ${next.subject}`)).toBeChecked()
  expect(screen.getByRole('heading', { name: next.subject })).toBeVisible()
  if (!switchFolder) expect(screen.getByLabelText('选择邮件 Project update')).not.toBeChecked()
})

it('coalesces overflow resync events without announcing new mail', async () => {
  const events = new EventTarget()
  vi.stubGlobal('EventSource', class { addEventListener = events.addEventListener.bind(events); close() {} })
  const request = await openWorkspace()
  request.mockClear()
  for (let i = 0; i < 3; i++) events.dispatchEvent(new MessageEvent('resync', { data: '{"createdCount":1}' }))
  await waitFor(() => {
    expect(request.mock.calls.filter(([url]) => url.pathname.endsWith('/messages'))).toHaveLength(1)
    expect(request.mock.calls.some(([url]) => url.pathname.endsWith('/mailboxes'))).toBe(true)
  })
  expect(screen.queryByText(/收到新邮件/)).toBeNull()
})

it('refetches on pushes and visibility, and synchronizes on manual refresh', async () => {
  const events = new EventTarget()
  vi.stubGlobal('EventSource', class {
    constructor(url: string) { expect(url).toBe('/api/v1/events') }
    addEventListener = events.addEventListener.bind(events)
    close = vi.fn()
  })
  const request = await openWorkspace()
  await userEvent.click(screen.getByText(items[0].subject))
  await screen.findByRole('heading', { name: items[0].subject })
  const count = (path: string) => request.mock.calls.filter(([url]) => url.pathname.endsWith(path)).length
  for (const trigger of [
    () => events.dispatchEvent(new MessageEvent('mail', { data: JSON.stringify({ createdCount: 1, folders: ['junk'] }) })),
    () => fireEvent(document, new Event('visibilitychange')),
    () => fireEvent.focus(window),
    () => userEvent.click(screen.getByLabelText('刷新邮件列表')),
  ]) {
    const before = [count('/messages'), count('/mailboxes'), count('/messages/msg-1')]
    await trigger()
    await waitFor(() => {
      expect(count('/messages')).toBeGreaterThan(before[0])
      expect(count('/mailboxes')).toBeGreaterThan(before[1])
      expect(count('/messages/msg-1')).toBeGreaterThan(before[2])
    })
  }
  expect(screen.getByText('收到新邮件（已归入垃圾箱）')).toBeVisible()
  expect(request).toHaveBeenCalledWith(new URL('http://localhost/api/v1/mailboxes/sync'), 'POST', {})
})

it.each([
  [() => ({ partial: true, synced: 63, failed: 1, deferred: 1, total: 65 }), '已同步 63 个，1 个失败，其余 1 个已加入后台队列'],
  [() => ({ partial: true, synced: 10, deferred: 73, total: 83 }), '已优先同步前 10 个活跃邮箱，其余 73 个已加入后台调度队列'],
  [() => ({ partial: true, synced: 1, total: 2 }), '同步未完全成功（已同步 1/2 个邮箱），列表可能不是最新'],
  [() => Response.json({ error: '暂时无法同步邮箱，请稍后重试' }, { status: 502 }), '邮箱同步失败，列表可能不是最新'],
  [() => { throw new Error('offline') }, '邮箱同步失败，列表可能不是最新'],
] as const)('warns on incomplete refresh and rereads local mail', async (sync, warning) => {
  const request = await openWorkspace('/mail', sync)
  const reads = () => request.mock.calls.filter(([url]) => url.pathname.endsWith('/messages')).length
  const before = reads()
  await userEvent.click(screen.getByLabelText('刷新邮件列表'))
  expect(await screen.findByText(warning)).toBeVisible()
  await waitFor(() => expect(reads()).toBeGreaterThan(before))
})

it('loads and searches the mailbox rail independently of the active inbox', async () => {
  const other = { id: 'remote@other.net', address: 'remote@other.net', unreadCount: 4 }
  const request = mockApi(url => {
    if (url.pathname.endsWith('/mailboxes')) {
      const next = url.searchParams.get('offset') === '100'
      const search = url.searchParams.has('q')
      return { mailboxes: next ? [other] : search ? [box, other] : [box], totalAll: 2480, hasMore: !next && !search, summary: { unread: 19 } }
    }
    if (url.pathname.endsWith('/messages')) return { items, hasMore: false }
    return { count: 0, total: 0 }
  })
  renderConsole(<MailWorkspacePage user={{ name: 'owner', admin: false, sessionKey: '', principalKey: 'owner' }} />, `/mail?mailbox=${box.id}`)
  const rail = within(screen.getByRole('complementary'))
  await rail.findByText('邮箱范围 (2480)')
  const group = rail.getByRole('button', { name: /example.org 1/ })
  await userEvent.click(group)
  expect(group).toHaveAttribute('aria-expanded', 'false')
  expect(within(group).getByLabelText('当前邮箱所在域')).toBeVisible()
  expect(rail.queryByTitle(box.address)).toBeNull()
  await userEvent.click(group)
  await userEvent.click(rail.getByRole('button', { name: '加载更多邮箱' }))
  expect(await rail.findByTitle(other.address)).toBeVisible()
  expect(request.mock.calls.some(([url]) => url.searchParams.get('offset') === '100')).toBe(true)
  await userEvent.type(rail.getByLabelText('搜索邮箱范围'), 'remote')
  await userEvent.click(rail.getByRole('button', { name: '仅看未读' }))
  await waitFor(() => expect(request.mock.calls.some(([url]) => url.searchParams.get('q') === 'remote' && url.searchParams.get('unreadOnly') === 'true')).toBe(true))
  expect(await rail.findByTitle(other.address)).toBeVisible()
  expect(rail.queryByTitle(box.address)).toBeNull()
  expect(rail.getByRole('button', { name: box.id })).toHaveAttribute('aria-current', 'true')
  expect(screen.getByLabelText('选择邮件 Project update')).toBeVisible()
})

it('shows Cc and restores the selected junk message', async () => {
  const request = await openWorkspace('/mail?folder=junk')
  await userEvent.click(screen.getByText(items[0].subject))
  expect(await screen.findByText(/抄送 \(Cc\)：team@example.net/)).toBeVisible()
  expect(screen.getByText('此邮件位于垃圾箱')).toBeVisible()
  await userEvent.click(screen.getByRole('button', { name: '移回收件箱' }))
  expect(request).toHaveBeenCalledWith(new URL(`http://localhost/api/v1/mailboxes/${encodeURIComponent(box.id)}/messages/msg-1`), 'PATCH', { mailboxUid: message.mailboxUid, folder: 'inbox' })
})

const offPageAddress = 'mailbox-250@example.test'
const mask = 'masked@example.test'
const offPageBox = { ...box, id: offPageAddress, address: offPageAddress, inboxUnread: 6, unreadCount: 7,
  aliases: [{ ...box.aliases![0], address: mask }] }
const offPageMessage = { ...message, mailboxId: offPageAddress, address: offPageAddress, deliveredTo: [mask],
  toAddresses: [offPageAddress, mask], cc: [mask, offPageAddress, 'team@example.net'] }
const workspace = <MailWorkspacePage user={{ name: 'owner', admin: false, sessionKey: '', principalKey: 'owner' }} />

it.each(['archive', 'trash'])('opens related mail with its own actions and returns to %s', async folder => {
  const parent = { ...message, id: 'parent', subject: 'Earlier note', timestamp: message.receivedAt, folderRoles: ['inbox'] }
  const sent = { ...parent, id: 'sent-id', subject: 'My reply', status: 'sent', sentAt: message.receivedAt }
  const request = mockApi(url => {
    if (url.pathname.endsWith('/mailboxes')) return { mailboxes: [box] }
    if (url.pathname.endsWith('/messages')) return { items: [message], hasMore: true }
    if (url.pathname.endsWith('/one/related')) return { items: [{ ...parent, direction: 'inbound' }, { ...sent, direction: 'outbound' }] }
    if (url.pathname.endsWith('/related')) return { items: [] }
    if (url.pathname.endsWith('/sent/sent-id')) return { message: { ...sent, to: [box.address], bcc: [], deliveries: [], text: 'receipt body' } }
    if (url.pathname.includes('/messages/')) return url.pathname.endsWith('/parent') ? parent : message
    return { count: 0, total: 0 }
  })
  renderConsole(workspace, `/mail?folder=${folder}&mailbox=${box.id}`)
  await userEvent.click(await screen.findByText(message.subject))
  await userEvent.click(await screen.findByText('相关往来 (2)'))
  await userEvent.click(screen.getByText('已发'))
  expect(await screen.findByText('receipt body')).toBeVisible()
  await userEvent.keyboard('{Escape}')
  await userEvent.click(screen.getByText('收到'))
  expect(await screen.findByRole('heading', { name: parent.subject })).toBeVisible()
  const reader = within(screen.getByRole('article'))
  expect(reader.getByRole('button', { name: '删除' })).toBeVisible()
  expect(reader.getByRole('button', { name: '归档' })).toBeVisible()
  expect(reader.queryByRole('button', { name: '移回收件箱' })).toBeNull()
  expect(screen.queryByText(/相关往来/)).toBeNull()
  for (const suffix of ['/one/related', '/parent']) {
    expect(request.mock.calls.some(([url]) => url.pathname.endsWith(suffix) && url.searchParams.get('mailboxUid') === message.mailboxUid)).toBe(true)
  }
  await userEvent.click(screen.getByRole('button', { name: '返回列表' }))
  expect(screen.getByLabelText('选择邮箱范围')).toHaveValue(box.id)
  expect(screen.queryByRole('heading', { name: parent.subject })).toBeNull()
  expect(request.mock.calls.filter(([url]) => url.pathname.endsWith('/messages')).every(([url]) => url.searchParams.get('folder') === folder)).toBe(true)
})

it('fetches preview only on click and cleans it up on Escape', async () => {
  vi.stubGlobal('URL', class extends URL {
    static createObjectURL = vi.fn(() => 'blob:photo')
    static revokeObjectURL = vi.fn()
  })
  const request = mockApi(url => {
    if (url.pathname.endsWith('/mailboxes')) return { mailboxes: [box] }
    if (url.pathname.endsWith('/messages')) return { items: [message] }
    if (url.pathname.endsWith('/one')) return { ...message, attachments: [{ id: 'part', name: 'photo.jpg', size: 400 }] }
    if (url.pathname.endsWith('/preview')) return new Response('image')
    return { items: [] }
  })
  renderConsole(workspace)
  await userEvent.click(await screen.findByText(message.subject))
  const preview = await screen.findByRole('button', { name: '预览' })
  const requests = () => request.mock.calls.filter(([url]) => url.pathname.endsWith('/preview'))
  expect(requests()).toHaveLength(0)
  await userEvent.click(preview)
  expect(await screen.findByAltText('photo.jpg')).toHaveAttribute('src', 'blob:photo')
  expect(requests()).toHaveLength(1)
  expect(requests()[0][0].searchParams.get('mailboxUid')).toBe(message.mailboxUid)
  await userEvent.keyboard('x{Escape}')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.queryByText(/已选/)).toBeNull()
  expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:photo')
})

it('toggles a focused or active message with x and only this loaded page with Shift+A', async () => {
  await openWorkspace()
  const first = screen.getByLabelText('选择邮件 Project update')
  const second = screen.getByLabelText('选择邮件 Project follow-up')
  first.closest<HTMLElement>('[role=button]')!.focus()
  await userEvent.keyboard('x')
  expect(first).toBeChecked()
  expect(screen.getByText('已选 1 封')).toBeVisible()
  await userEvent.keyboard('{Shift>}A{/Shift}')
  expect(screen.getByText('已选 2 封')).toBeVisible()
  expect(second).toBeChecked()
  await userEvent.keyboard('{Shift>}A{/Shift}')
  expect(first).not.toBeChecked()
  expect(second).not.toBeChecked()
  await userEvent.keyboard('jjx')
  expect(second).toBeChecked()
  await userEvent.click(screen.getByText('清空选择'))
  await userEvent.type(screen.getByPlaceholderText(/搜主题/), 'x{Shift>}A{/Shift}')
  expect(screen.queryByText(/已选/)).toBeNull()
})

it('ignores Shift+A when the mobile reader hides the list', async () => {
  vi.stubGlobal('matchMedia', () => ({ matches: false }))
  await openWorkspace()
  await userEvent.click(screen.getByText(items[0].subject))
  await screen.findByRole('heading', { name: items[0].subject })
  await userEvent.keyboard('{Shift>}A{/Shift}')
  await userEvent.click(screen.getByRole('button', { name: '返回列表' }))
  expect(screen.getByLabelText('选择邮件 Project update')).not.toBeChecked()
})

it('ignores Shift+A after a refetch error leaves stale rows in the cache', async () => {
  let failed = false
  mockApi(url => {
    if (url.pathname.endsWith('/mailboxes')) return { mailboxes: [box] }
    if (url.pathname.endsWith('/messages')) return failed ? Response.json({ error: 'list offline' }, { status: 503 }) : { items }
    return { count: 0, total: 0 }
  })
  renderConsole(workspace)
  await screen.findByLabelText('选择邮件 Project update')
  failed = true
  fireEvent.focus(window)
  await screen.findByText('list offline')
  await userEvent.keyboard('{Shift>}A{/Shift}')
  failed = false
  fireEvent.focus(window)
  expect(await screen.findByLabelText('选择邮件 Project update')).not.toBeChecked()
})

it('suggests addresses from the current sender on To and Cc but never Bcc', async () => {
  const request = mockApi(url => {
    if (url.pathname.endsWith('/mailboxes')) return { mailboxes: [{ ...box, mailboxUid: 'uid1' }] }
    if (url.pathname.endsWith('/recipients')) return { items: ['friend@example.org'] }
    if (url.pathname.endsWith('/capabilities')) return { routes: {} }
    return { items: [], count: 0, total: 0 }
  })
  renderConsole(workspace)
  await screen.findByText('邮箱范围 (1)')
  await userEvent.keyboard('c')
  const drawer = within(screen.getByRole('dialog'))
  await userEvent.click(drawer.getByRole('button', { name: '抄送 Cc' }))
  await userEvent.click(drawer.getByRole('button', { name: '密送 Bcc' }))
  for (const label of ['收件人', '抄送 Cc']) {
    const input = drawer.getByLabelText(label) as HTMLInputElement
    await userEvent.type(input, 'fri')
    await waitFor(() => expect(input.list?.options[0]?.value).toBe('friend@example.org'))
  }
  expect(drawer.getByLabelText('密送 Bcc')).not.toHaveAttribute('list')
  const lookups = request.mock.calls.filter(([url]) => url.pathname.endsWith('/recipients'))
  expect(lookups).toHaveLength(2)
  for (const [url] of lookups) expect(Object.fromEntries(url.searchParams)).toEqual({ mailbox: box.id, mailboxUid: 'uid1', q: 'fri' })
})

function offPageWorkspace(path = '/mail', lookup = (): unknown => ({ mailboxes: [offPageBox] })) {
  const request = mockApi(url => {
    if (url.pathname.endsWith('/mailboxes')) return url.searchParams.has('address') ? lookup() : { mailboxes: [box] }
    if (url.pathname.endsWith('/messages')) return { items: [offPageMessage] }
    if (url.pathname.includes('/messages/')) return offPageMessage
    if (url.pathname.endsWith('/capabilities')) return { routes: {} }
    return { count: 0, total: 0 }
  })
  renderConsole(workspace, path)
  return request
}

it.each(['回复', '全部回复'])('resolves the masked off-page sender before opening %s', async action => {
  const request = offPageWorkspace()
  await userEvent.click(await screen.findByText(message.subject))
  await userEvent.click(await screen.findByRole('button', { name: action }))
  const drawer = within(await screen.findByRole('dialog'))
  expect(drawer.getByLabelText(/发件身份/)).toHaveValue(mask)
  expect(drawer.getByLabelText('发件邮箱')).toHaveValue(offPageAddress)
  expect(drawer.getByLabelText('移除 reply@example.net')).toBeVisible()
  expect(drawer.queryByLabelText(`移除 ${mask}`)).toBeNull()
  expect(drawer.queryByLabelText(`移除 ${offPageAddress}`)).toBeNull()
  expect(!!drawer.queryByLabelText('移除 team@example.net')).toBe(action === '全部回复')
  expect(request.mock.calls.some(([url]) => url.searchParams.get('address') === offPageAddress && url.searchParams.get('limit') === '1')).toBe(true)
})

it.each(['missing', 'error'])('keeps reply closed after a %s lookup and permits retry', async failure => {
  let retry = false
  offPageWorkspace('/mail', () => retry ? { mailboxes: [offPageBox] } : failure === 'missing' ? { mailboxes: [] } : new Response(null, { status: 503 }))
  await userEvent.click(await screen.findByText(message.subject))
  const reply = await screen.findByRole('button', { name: '回复' })
  await userEvent.click(reply)
  expect(await screen.findByText('无法加载该邮箱别名信息，请重试')).toBeVisible()
  expect(screen.queryByRole('dialog')).toBeNull()
  retry = true
  await userEvent.click(reply)
  expect(await screen.findByLabelText(/发件身份/)).toHaveValue(mask)
})

it('uses exact mailbox metadata in the pinned rail, folder counts, mobile option and new draft', async () => {
  offPageWorkspace(`/mail?mailbox=${offPageAddress}`)
  const rail = within(screen.getByRole('complementary'))
  expect(await rail.findByRole('button', { name: `${offPageAddress} · 7 未读` })).toHaveAttribute('aria-current', 'true')
  expect(rail.getByRole('button', { name: /收件箱 6/ })).toBeVisible()
  expect(screen.getByLabelText('选择邮箱范围')).toHaveDisplayValue(`${offPageAddress} · 7 未读`)
  await userEvent.click(rail.getByRole('button', { name: '写邮件' }))
  expect(screen.getByLabelText('发件邮箱')).toHaveValue(offPageAddress)
  expect(within(screen.getByLabelText(/发件身份/)).getByRole('option', { name: mask })).toBeVisible()
})

it('refreshes an open reader on each deadline during continuous mail events', async () => {
  const events = new EventTarget()
  vi.stubGlobal('EventSource', class { addEventListener = events.addEventListener.bind(events); close() {} })
  const request = await openWorkspace()
  await userEvent.click(screen.getByText(items[0].subject))
  await screen.findByRole('heading', { name: items[0].subject })
  request.mockClear()
  vi.useFakeTimers()
  try {
    for (let second = 1; second <= 2; second++) {
      for (let i = 0; i < 10; i++) {
        events.dispatchEvent(new MessageEvent('mail', { data: '{}' }))
        await act(() => vi.advanceTimersByTimeAsync(100))
      }
      expect(request.mock.calls.filter(([url]) => url.pathname.endsWith('/messages/msg-1'))).toHaveLength(second)
    }
  } finally { vi.useRealTimers() }
})

it('resync refreshes a deep unread rail and the open message on deadline despite continuous mail', async () => {
  const events = new EventTarget()
  vi.stubGlobal('EventSource', class { addEventListener = events.addEventListener.bind(events); close() {} })
  let refreshed = false
  const request = mockApi(url => {
    if (url.pathname.endsWith('/mailboxes')) {
      if (!url.searchParams.has('unreadOnly')) return { mailboxes: [box] }
      const offset = Number(url.searchParams.get('offset'))
      const address = `page-${offset}@example.org`
      const unreadCount = refreshed ? (offset === 0 ? 0 : 7) : 1
      return { mailboxes: [{ id: address, address, unreadCount }], hasMore: offset < 300 }
    }
    if (url.pathname.endsWith('/messages')) return { items: [{ ...message, subject: refreshed ? 'Updated list' : message.subject }] }
    if (url.pathname.endsWith('/messages/one')) return { ...message, subject: refreshed ? 'Updated detail' : message.subject }
    return { items: [], count: 0, total: 0 }
  })
  renderConsole(workspace)
  await userEvent.click(await screen.findByText(message.subject))
  await screen.findByRole('heading', { name: message.subject })
  const rail = within(screen.getByRole('complementary'))
  await userEvent.click(rail.getByText('仅看未读'))
  await rail.findByTitle('page-0@example.org')
  for (const offset of [100, 200, 300]) {
    await userEvent.click(rail.getByText('加载更多邮箱'))
    expect(await rail.findByTitle(`page-${offset}@example.org`)).toHaveTextContent('1')
  }
  request.mockClear()
  refreshed = true
  vi.useFakeTimers()
  try {
    events.dispatchEvent(new MessageEvent('resync', { data: '{"createdCount":1}' }))
    for (let i = 0; i < 3; i++) {
      events.dispatchEvent(new MessageEvent('mail', { data: '{"createdCount":0}' }))
      await act(() => vi.advanceTimersByTimeAsync(100))
    }
    expect(request.mock.calls.filter(([url]) => url.searchParams.has('unreadOnly')).map(([url]) => url.searchParams.get('offset')))
      .toEqual(['0', '100', '200'])
    expect(rail.queryByTitle('page-0@example.org')).toBeNull()
    expect(rail.getByTitle('page-100@example.org')).toHaveTextContent('7')
    expect(rail.getByText('加载更多邮箱')).toBeEnabled()
    expect(screen.getByLabelText('选择邮件 Updated list')).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Updated detail' })).toBeVisible()
    expect(screen.queryByText(/收到新邮件/)).toBeNull()
  } finally { vi.useRealTimers() }
})

it('coalesces 15 pushes into one refresh without replaying ten loaded rail pages', async () => {
  const events = new EventTarget()
  vi.stubGlobal('EventSource', class { addEventListener = events.addEventListener.bind(events); close() {} })
  const request = mockApi(url => {
    if (url.pathname.endsWith('/mailboxes')) {
      if (url.searchParams.get('limit') === '1') return { mailboxes: [offPageBox] }
      const offset = Number(url.searchParams.get('offset'))
      const address = `page-${offset}@example.org`
      return { mailboxes: [box, { id: address, address }], hasMore: offset < 900 }
    }
    if (url.pathname.endsWith('/messages')) return { items: [] }
    return { count: 0, total: 0 }
  })
  renderConsole(workspace, `/mail?mailbox=${offPageAddress}`)
  const rail = within(screen.getByRole('complementary'))
  for (let i = 1; i < 10; i++) {
    await userEvent.click(await rail.findByRole('button', { name: '加载更多邮箱' }))
    await rail.findByTitle(`page-${100 * i}@example.org`)
  }
  expect(rail.getAllByTitle(box.address)).toHaveLength(1)
  request.mockClear()
  for (let i = 0; i < 15; i++) events.dispatchEvent(new MessageEvent('mail', { data: '{}' }))
  expect(request).not.toHaveBeenCalled()
  await waitFor(() => expect(request.mock.calls).toHaveLength(3))
  expect(request.mock.calls.filter(([url]) => url.pathname.endsWith('/messages'))).toHaveLength(1)
  expect(request.mock.calls.filter(([url]) => url.pathname.endsWith('/mailboxes')).map(([url]) => Object.fromEntries(url.searchParams)))
    .toEqual(expect.arrayContaining([{ limit: '1' }, { limit: '1', address: offPageAddress }]))
})
