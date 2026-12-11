import { fireEvent, screen, waitFor, within } from '@testing-library/react'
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

it('refetches on pushes and visibility, and synchronizes on manual refresh', async () => {
  const events = new EventTarget()
  vi.stubGlobal('EventSource', class {
    constructor(url: string) { expect(url).toBe('/api/v1/events') }
    addEventListener = events.addEventListener.bind(events)
    close = vi.fn()
  })
  const request = await openWorkspace()
  const count = (path: string) => request.mock.calls.filter(([url]) => url.pathname.endsWith(path)).length
  for (const trigger of [
    () => events.dispatchEvent(new MessageEvent('mail', { data: JSON.stringify({ createdCount: 1, folders: ['junk'] }) })),
    () => fireEvent(document, new Event('visibilitychange')),
    () => fireEvent.focus(window),
    () => userEvent.click(screen.getByLabelText('刷新邮件列表')),
  ]) {
    const before = [count('/messages'), count('/mailboxes')]
    await trigger()
    await waitFor(() => {
      expect(count('/messages')).toBeGreaterThan(before[0])
      expect(count('/mailboxes')).toBeGreaterThan(before[1])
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
