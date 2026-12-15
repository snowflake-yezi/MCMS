import { useState } from 'react'
import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { ComposeDrawer, type ComposeDraft } from '../ComposeDrawer'
import { box } from '../../test/fixtures'
import { mockApi, renderConsole } from '../../test/renderConsole'

const loaded = { id: 'draft', revision: 1, clientKey: 'original', fromMailbox: box.id, to: ['dest@example.org'], text: 'A & B' }

it('drops recent recipients immediately on same-address replacement or session change', async () => {
  let reads = 0
  mockApi(url => url.pathname.endsWith('/recipients')
    ? { items: [`${url.searchParams.get('mailboxUid')}-${++reads}@example.org`] }
    : { routes: {} })
  function Directory() {
    const [uid, setUid] = useState('old')
    const [scope, setScope] = useState('owner:1')
    return <><button onClick={() => setUid('new')}>Replace</button>
      <button onClick={() => setScope('owner:2')}>Session</button>
      <ComposeDrawer open username={scope} isAdmin={false} mailboxes={[{ ...box, mailboxUid: uid }]} sessionKey="" onClose={vi.fn()} /></>
  }
  renderConsole(<Directory />)
  const input = screen.getByLabelText('收件人') as HTMLInputElement
  await userEvent.click(input)
  await waitFor(() => expect(input.list?.options[0]?.value).toBe('old-1@example.org'))
  fireEvent.click(screen.getByText('Session'))
  expect(input.list?.options).toHaveLength(0)
  await waitFor(() => expect(input.list?.options[0]?.value).toBe('old-2@example.org'))
  fireEvent.click(screen.getByText('Replace'))
  expect(input.list).toBeNull()
})

it('keeps the opening UID through draft creation and send until the user picks another sender', async () => {
  const other = { id: 'other@example.org', address: 'other@example.org', mailboxUid: 'other-uid' }
  const close = vi.fn()
  const request = mockApi((url, method, body) => {
    if (url.pathname.endsWith('/capabilities')) return { routes: { 'example.org': { available: true } } }
    if (url.pathname.endsWith('/mailboxes')) return { mailboxes: [other] }
    if (url.pathname.endsWith('/send')) return body.mailboxUid === 'old'
      ? Response.json({ code: 'mailbox_changed' }, { status: 409 }) : { message: { status: 'sent' } }
    return { id: 'draft', revision: method === 'PUT' ? 2 : 1 }
  })
  function Directory() {
    const [uid, setUid] = useState('old')
    return <><button onClick={() => setUid('replacement')}>Replace</button>
      <ComposeDrawer open initialDraft={{ to: loaded.to, text: loaded.text }} sessionKey="" username="owner" isAdmin
        mailboxes={[{ ...box, mailboxUid: uid }]} onClose={close} /></>
  }
  renderConsole(<Directory />)
  const send = screen.getByRole('button', { name: '发送' })
  await waitFor(() => expect(send).toBeEnabled())
  fireEvent.click(screen.getByText('Replace'))
  await userEvent.click(send)
  expect(await screen.findByRole('alert')).toHaveTextContent('重新选择发件邮箱')
  expect(send).toBeDisabled()
  expect(close).not.toHaveBeenCalled()
  expect(screen.queryByText('作为新邮件重新发送')).toBeNull()
  expect(screen.getByLabelText('纯文本正文')).toHaveValue(loaded.text)
  await userEvent.click(screen.getByLabelText('发件邮箱'))
  await userEvent.click(await screen.findByRole('option', { name: other.address }))
  await userEvent.click(send)
  await waitFor(() => expect(close).toHaveBeenCalledOnce())
  expect(request.mock.calls.filter(([, method]) => method === 'POST' || method === 'PUT')
    .map(([url, method, body]) => [method, url.pathname, body.mailboxId ?? body.fromMailbox, body.mailboxUid])).toEqual([
      ['POST', '/api/v1/drafts', box.id, 'old'], ['POST', '/api/v1/messages/send', box.id, 'old'],
      ['PUT', '/api/v1/drafts/draft', other.id, other.mailboxUid], ['POST', '/api/v1/messages/send', other.id, other.mailboxUid],
    ])
})

it.each(['POST', 'PUT'])('keeps the pinned draft UID on %s and handles stale identity separately from revision conflicts', async method => {
  const request = mockApi(url => url.pathname.endsWith('/capabilities') ? { routes: { 'example.org': { available: true } } }
    : Response.json({ code: 'mailbox_changed', error: '邮箱身份已变更' }, { status: 409 }))
  const draft = { ...loaded, id: method === 'POST' ? undefined : loaded.id, mailboxUid: 'original' }
  renderConsole(<ComposeDrawer open initialDraft={draft} sessionKey="" username="owner" isAdmin
    mailboxes={[{ ...box, mailboxUid: 'replacement' }]} onClose={vi.fn()} />)
  const send = screen.getByRole('button', { name: '发送' })
  await waitFor(() => expect(send).toBeEnabled())
  fireEvent.change(screen.getByLabelText('纯文本正文'), { target: { value: 'local edit' } })
  await userEvent.click(send)
  expect(await screen.findByRole('alert')).toHaveTextContent('重新选择发件邮箱')
  expect(screen.queryByText('重新载入最新草稿')).toBeNull()
  expect(send).toBeDisabled()
  expect(request.mock.calls.find(([, verb]) => verb === method)?.[2]).toMatchObject({ mailboxUid: 'original', text: 'local edit' })
  expect(request.mock.calls.some(([url]) => url.pathname.endsWith('/send'))).toBe(false)
})

it('pins a late default sender across directory refreshes and respects prevented shortcuts', async () => {
  const other = { ...box, id: 'another@example.org', address: 'another@example.org' }
  mockApi(() => ({ routes: {}, mailboxes: [box] }))
  function Directory() {
    const [boxes, setBoxes] = useState<typeof box[]>([])
    return <><button onClick={() => setBoxes(boxes.length ? [other, box] : [box])}>Refresh</button>
      <ComposeDrawer open username="owner" isAdmin={false} mailboxes={boxes} sessionKey="" onClose={vi.fn()} /></>
  }
  renderConsole(<Directory />)
  const input = screen.getByRole('combobox', { name: '发件邮箱' })
  fireEvent.click(screen.getByText('Refresh'))
  expect(input).toHaveValue(box.address)
  fireEvent.click(screen.getByText('Refresh'))
  expect(input).toHaveValue(box.address)
  const submit = vi.spyOn(HTMLFormElement.prototype, 'requestSubmit').mockImplementation(() => {})
  try {
    const prevented = new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, cancelable: true })
    prevented.preventDefault()
    window.dispatchEvent(prevented)
    fireEvent.click(input)
    fireEvent.keyDown(input, { key: 'Enter', ctrlKey: true })
    expect(submit).not.toHaveBeenCalled()
    fireEvent.keyDown(window, { key: 'Enter', ctrlKey: true })
    expect(submit).toHaveBeenCalledOnce()
  } finally { submit.mockRestore() }
})

it('retries early edits once the sender hydrates even if the draft payload is unchanged', async () => {
  let resolve!: (value: unknown) => void
  const pending = new Promise(done => { resolve = done })
  const request = mockApi(url => url.pathname.endsWith('/mailboxes') ? pending : { routes: {}, id: 'draft', revision: 2 })
  renderConsole(<ComposeDrawer open initialDraft={loaded} username="owner" sessionKey="" isAdmin={false} mailboxes={[]} onClose={vi.fn()} />)
  vi.useFakeTimers()
  try {
    fireEvent.change(screen.getByLabelText('纯文本正文'), { target: { value: 'early edit' } })
    await act(() => vi.advanceTimersByTimeAsync(1500))
    expect(request.mock.calls.some(([, method]) => method === 'PUT')).toBe(false)
    await act(async () => { resolve({ mailboxes: [{ ...box, mailboxUid: 'late' }] }); await vi.advanceTimersByTimeAsync(20) })
    await act(() => vi.advanceTimersByTimeAsync(1500))
    expect(request).toHaveBeenCalledWith(new URL('http://localhost/api/v1/drafts/draft'), 'PUT', expect.objectContaining({ text: 'early edit', mailboxUid: 'late' }))
  } finally { vi.useRealTimers() }
})

async function open(draft: ComposeDraft, status = 'unknown', conflict = 0) {
  const close = vi.fn()
  const request = mockApi((url, method) => {
    if (url.pathname.endsWith('/capabilities')) return { routes: { 'example.org': { available: true, relayName: 'local' } } }
    if (url.pathname.endsWith('/send')) return Response.json({ message: { status, id: 'receipt' } }, { status: status === 'failed' ? 502 : 200 })
    if (method === 'PUT' && conflict) return Response.json({ error: 'stale draft' }, { status: conflict })
    return { id: 'draft', revision: 2 }
  })
  renderConsole(<ComposeDrawer open initialDraft={draft} sessionKey="" username="owner" isAdmin={false} mailboxes={[box]} onClose={close} />)
  await screen.findByText(/将通过「local」/)
  return { request, close, send: screen.getByRole('button', { name: '发送' }) }
}

it.each([true, false])('switches editor modes and sends only the active body (HTML=%s)', async html => {
  const { request, close, send } = await open(loaded, html ? 'unknown' : 'failed')
  await userEvent.selectOptions(screen.getByLabelText(/发件身份/), 'alias@example.org')
  await userEvent.click(screen.getByRole('button', { name: 'HTML 代码' }))
  expect(screen.getByRole('textbox', { name: 'HTML 代码' })).toHaveValue('A &amp; B')
  fireEvent.change(screen.getByLabelText('HTML 代码'), { target: { value: '<b>edited</b>' } })
  if (!html) await userEvent.click(screen.getByRole('button', { name: '纯文本' }))
  await userEvent.click(send)
  expect(request).toHaveBeenCalledWith(new URL('http://localhost/api/v1/messages/send'), 'POST', expect.objectContaining({
    text: html ? '' : 'edited', html: html ? '<b>edited</b>' : '', fromAddress: 'alias@example.org',
  }))
  expect(await screen.findByRole('alert')).toHaveTextContent(html ? 'unknown' : 'failed')
  expect(screen.getByText(/回执编号：receipt/)).toBeVisible()
  expect(close).not.toHaveBeenCalled()
})
it.each([[{ ...loaded, to: [] }, '请至少填写一个收件人。'], [{ ...loaded, text: '' }, '请填写主题或正文。']] as const)('blocks invalid drafts', async (draft, error) => {
  const { request, send } = await open({ ...draft, to: [...draft.to] })
  await userEvent.click(send)
  expect(screen.getByText(error)).toBeVisible()
  expect(request.mock.calls.some(([url]) => url.pathname.endsWith('/send'))).toBe(false)
})
it.each([[409, '重新载入最新草稿'], [404, '保存为新草稿']] as const)('offers recovery after autosave returns %i', async (status, action) => {
  const { request, send } = await open(loaded, 'sent', status)
  vi.useFakeTimers()
  try {
    fireEvent.change(screen.getByLabelText('纯文本正文'), { target: { value: 'local edit' } })
    await act(() => vi.advanceTimersByTimeAsync(1500))
    expect(request).toHaveBeenCalledWith(new URL('http://localhost/api/v1/drafts/draft'), 'PUT', expect.objectContaining({ revision: 1, text: 'local edit' }))
    expect(screen.getByRole('button', { name: action })).toBeEnabled()
    expect(screen.getByLabelText('纯文本正文')).toHaveValue('local edit')
    expect(send).toBeDisabled()
  } finally { vi.useRealTimers() }
})

async function openWithFailure(status: number, response: object, draft: ComposeDraft = { to: loaded.to, text: loaded.text }) {
  const close = vi.fn()
  const request = mockApi(url => {
    if (url.pathname.endsWith('/capabilities')) return { routes: { 'example.org': { available: true } } }
    if (!draft.id && url.pathname.endsWith('/send')) return { message: { status: 'sent' } }
    return Response.json(response, { status })
  })
  renderConsole(<ComposeDrawer open initialDraft={draft} sessionKey="" username="owner" isAdmin={false} mailboxes={[box]} onClose={close} />)
  const send = screen.getByRole('button', { name: '发送' })
  await waitFor(() => expect(send).toBeEnabled())
  return { request, close, send }
}

it('sends the unchanged opening revision and pauses on draft_conflict without rotating keys', async () => {
  const { request, close, send } = await openWithFailure(409, { code: 'draft_conflict', error: '草稿已在其他窗口更新或删除，请先刷新确认后再发送' }, loaded)
  await userEvent.click(send)
  expect(request).toHaveBeenCalledWith(new URL('http://localhost/api/v1/messages/send'), 'POST', expect.objectContaining({ draftId: loaded.id, draftRevision: 1, clientKey: loaded.clientKey }))
  expect(request.mock.calls.some(([, method]) => method === 'PUT')).toBe(false)
  expect(await screen.findByText('重新载入最新草稿')).toBeEnabled()
  expect(screen.queryByText('作为新邮件重新发送')).toBeNull()
  expect(send).toBeDisabled()
  expect(close).not.toHaveBeenCalled()
})

it('offers key rotation for a duplicate submission whose original record was deleted', async () => {
  const { send } = await openWithFailure(409, { error: '该发信草稿已提交过，原记录已删除，请新建草稿后再发' }, loaded)
  await userEvent.click(send)
  expect(await screen.findByText('作为新邮件重新发送')).toBeEnabled()
  expect(screen.queryByText('重新载入最新草稿')).toBeNull()
  expect(screen.queryByText(/自动保存已暂停/)).toBeNull()
  expect(send).toBeDisabled()
})

const quota = { error: '最多可保存 50 封草稿' }
it('sends directly with a client key when the draft quota is full', async () => {
  const { request, close, send } = await openWithFailure(409, quota)
  await userEvent.click(send)
  await waitFor(() => expect(close).toHaveBeenCalledOnce())
  const body = request.mock.calls.find(([url]) => url.pathname.endsWith('/send'))?.[2]
  expect(body?.clientKey).toBeTruthy()
  expect(body).not.toHaveProperty('draftId')
  expect(body).not.toHaveProperty('draftRevision')
  expect(screen.getByText(/无法自动保存，将直接发送/)).toBeVisible()
})

it.each([[409, quota], [413, { code: 'payload_too_large' }]] as const)('allows explicit dismissal when draft creation fails with %i', async (status, response) => {
  const { request, close, send } = await openWithFailure(status, response)
  if (status === 413) {
    await userEvent.click(send)
    expect(await screen.findByRole('alert')).toHaveTextContent('正文或附件过大，超过 16 MiB 限制')
  }
  await userEvent.click(screen.getByRole('button', { name: '关闭' }))
  expect(close).not.toHaveBeenCalled()
  await userEvent.click(await screen.findByText('放弃未保存内容并关闭'))
  expect(close).toHaveBeenCalledOnce()
  expect(request.mock.calls.some(([url]) => url.pathname.endsWith('/send'))).toBe(false)
})

it.each([
  ['查看已发送', `/mail?folder=sent&mailbox=${encodeURIComponent(box.id)}&message=receipt`],
  ['开始新草稿', '/mail?compose=1'],
  ['router', '/logs'],
])('continues %s after abandoning a quota-blocked close without saving again', async (action, destination) => {
  const close = vi.fn()
  const request = mockApi(url => {
    if (url.pathname.endsWith('/capabilities')) return { routes: { 'example.org': { available: true } } }
    if (url.pathname.endsWith('/send')) return { message: { status: 'unknown', id: 'receipt' } }
    return Response.json(quota, { status: 409 })
  })
  const { router } = renderConsole(<ComposeDrawer open initialDraft={{ to: loaded.to, text: loaded.text }}
    sessionKey="" username="owner" isAdmin={false} mailboxes={[box]} onClose={close} />)
  if (action === 'router') {
    await act(() => router.navigate(destination))
  } else {
    const send = screen.getByRole('button', { name: '发送' })
    await waitFor(() => expect(send).toBeEnabled())
    await userEvent.click(send)
    await userEvent.click(await screen.findByText(action))
  }
  const abandon = await screen.findByText('放弃未保存内容并关闭')
  expect(close).not.toHaveBeenCalled()
  expect(router.state.location).toMatchObject({ pathname: '/mail', search: '' })
  request.mockClear()
  await userEvent.click(abandon)
  await waitFor(() => expect(router.state.location.pathname + router.state.location.search).toBe(destination))
  expect(close).toHaveBeenCalledOnce()
  expect(request).not.toHaveBeenCalled()
})
